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

    @Test
    fun flags() {
        val t = json.decodeFromString<Today>(
            """{"goals":[{"id":1,"title":"a","kind":"once","points":1,"tag_id":7},
              {"id":2,"title":"b","kind":"once","points":1,"tag_id":null},
              {"id":3,"title":"c","kind":"once","points":1,"tag_id":8}],
              "tags":[{"id":7,"name":"Work","color":"red","hidden":true},{"id":8,"name":"Home","color":"blue","hidden":false}]}""",
        )
        assertEquals(7L, t.goals[0].tagId)
        assertNull(t.goals[1].tagId)
        assertEquals(listOf(2L, 3L), t.visibleGoals().map { it.id })
        assertEquals("Home", t.tag(8)?.name)
        assertNull(t.tag(null))

        assertEquals("green", newTagColor(t.tags))
        assertEquals("orange", nextTagColor("red"))
        assertEquals("red", nextTagColor("pink"))
        assertEquals("Deep work", cleanTagName("  Deep \t  work "))
        assertEquals(40, cleanTagName("x".repeat(60)).length)
    }

    @Test fun imagesOnTheWire() {
        val n = json.decodeFromString<Note>(
            """{"id":1,"images":[{"id":"a","width":640,"height":480,"mime":"image/jpeg"}]}""",
        )
        assertEquals(listOf(NoteImage("a", 640, 480)), n.images)
        assertEquals(emptyList<NoteImage>(), json.decodeFromString<Note>("""{"id":1}""").images)
        val b = n.images[0].block()
        assertEquals("""{"type":"image","image_id":"a","width":640,"height":480}""", json.encodeToString(Block.serializer(), b))
        assertEquals(b, json.decodeFromString<Block>("""{"type":"image","text":"","image_id":"a","width":640,"height":480}"""))
    }

    @Test fun imagesShrinkToTheServerSize() {
        assertEquals(2048 to 1536, fitWithin(4000, 3000, 2048))
        assertEquals(100 to 50, fitWithin(100, 50, 2048))
        assertEquals(1 to 2048, fitWithin(1, 100_000, 2048))
        assertEquals(1, sampleSize(2048, 10, 2048))
        assertEquals(2, sampleSize(4000, 3000, 2048))
    }
}
