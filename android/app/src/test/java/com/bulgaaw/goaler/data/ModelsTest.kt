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
    }
}
