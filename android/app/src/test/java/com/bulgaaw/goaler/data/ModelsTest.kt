package com.bulgaaw.goaler.data

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class ModelsTest {
    @Test
    fun sessionWithRecoveryKey() {
        val s = json.decodeFromString<Session>(
            """{"token":"t","user":{"username":"a","recovery_key_pending":true},
               "recovery_key":"7QXK-3M9V","recovery_key_id":"0123abcd"}""",
        )
        assertTrue(s.user.recoveryKeyPending)
        assertEquals(IssuedRecoveryKey("7QXK-3M9V", "0123abcd"), s.issuedRecoveryKey())
    }

    @Test
    fun sessionWithoutRecoveryKey() {
        // An ordinary login, or a server from before recovery keys.
        val s = json.decodeFromString<Session>("""{"token":"t","user":{"username":"a","email":"","timezone":"UTC","passcode":false}}""")
        assertFalse(s.user.recoveryKeyPending)
        assertNull(s.issuedRecoveryKey())
    }

    @Test
    fun blankKeyIsIgnoredAndMissingIdAcknowledgesAny() {
        assertNull(Session("t", User("a"), recoveryKey = "  ").issuedRecoveryKey())
        assertEquals(IssuedRecoveryKey("K", null), Session("t", User("a"), recoveryKey = "K", recoveryKeyId = "").issuedRecoveryKey())
    }

    @Test
    fun storedUserRoundTrips() {
        // Prefs keeps the user as JSON; older stored copies lack the new field.
        val u = json.decodeFromString<User>(json.encodeToString(User.serializer(), User("a", recoveryKeyPending = true)))
        assertTrue(u.recoveryKeyPending)
        assertFalse(json.decodeFromString<User>("""{"username":"a"}""").recoveryKeyPending)
        assertEquals("next_day", json.decodeFromString<User>("""{"username":"a"}""").onceClear)
        assertFalse(json.decodeFromString<User>("""{"username":"a"}""").hideDoneRecurring)
    }

    @Test
    fun freshDropsExpiredOnceGoalsAndTracksNextReset() {
        val t = Today(
            points = Points(total = 100, today = 30),
            dayEnd = 1000,
            hideDoneRecurring = true,
            goals = listOf(
                Goal(1, "Once done", "once", 10, done = true, expiresAt = 1000),
                Goal(2, "Once never", "once", 10, done = true, expiresAt = 0),
                Goal(3, "Daily done", "daily", 10, done = true, periodEnd = 1000),
                Goal(4, "Once 3d", "once", 10, done = true, expiresAt = 3000),
            ),
        )
        assertEquals(1000L, t.nextReset(500))
        val f = t.fresh(1000)
        assertEquals(0, f.points.today)
        assertEquals(100, f.points.total)
        assertTrue(f.hideDoneRecurring)
        assertEquals(listOf(2L, 3L, 4L), f.goals.map { it.id })
        assertFalse(f.goals.first { it.id == 3L }.done)
        assertEquals(3000L, t.nextReset(1000))
    }
}
