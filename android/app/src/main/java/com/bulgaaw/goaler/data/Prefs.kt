package com.bulgaaw.goaler.data

import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Base64
import java.security.KeyStore
import java.security.MessageDigest
import java.security.SecureRandom
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.SecretKeyFactory
import javax.crypto.spec.GCMParameterSpec
import javax.crypto.spec.PBEKeySpec

const val DEFAULT_SERVER = "https://goaler.bulgaaw.com"

/** Small settings store. The session token is encrypted with a Keystore key. */
class Prefs(context: Context) {
    private val sp = context.getSharedPreferences("goaler", Context.MODE_PRIVATE)

    var server: String
        get() = sp.getString("server", null) ?: DEFAULT_SERVER
        set(v) = sp.edit().putString("server", v).apply()

    var token: String?
        get() = sp.getString("token", null)?.let { Crypto.decrypt(it) }
        set(v) {
            sp.edit().apply { if (v == null) remove("token") else putString("token", Crypto.encrypt(v)) }.apply()
        }

    var user: User?
        get() = sp.getString("user", null)?.let { runCatching { json.decodeFromString<User>(it) }.getOrNull() }
        set(v) {
            sp.edit().apply { if (v == null) remove("user") else putString("user", json.encodeToString(User.serializer(), v)) }.apply()
        }

    // Local passcode verifier so the lock works offline. Set after any
    // passcode the server accepted.
    fun setPinVerifier(pin: String) {
        val salt = ByteArray(16).also { SecureRandom().nextBytes(it) }
        sp.edit()
            .putString("pin_salt", b64(salt))
            .putString("pin_hash", b64(pbkdf2(pin, salt)))
            .putInt("pin_local_fails", 0)
            .apply()
    }

    fun clearPinVerifier() = sp.edit().remove("pin_salt").remove("pin_hash").remove("pin_local_fails").apply()

    /** null = no verifier stored (or too many local misses): ask the server. */
    fun checkPinLocally(pin: String): Boolean? {
        val salt = sp.getString("pin_salt", null)?.let(::unb64) ?: return null
        val hash = sp.getString("pin_hash", null)?.let(::unb64) ?: return null
        val fails = sp.getInt("pin_local_fails", 0)
        if (fails >= 5) return null
        val ok = MessageDigest.isEqual(hash, pbkdf2(pin, salt))
        // commit(): a kill right after a miss must not undo the count.
        sp.edit().putInt("pin_local_fails", if (ok) 0 else fails + 1).commit()
        return ok
    }

    fun clearAccount() {
        sp.edit().remove("token").remove("user").apply()
        clearPinVerifier()
    }

    private fun pbkdf2(pin: String, salt: ByteArray): ByteArray =
        SecretKeyFactory.getInstance("PBKDF2WithHmacSHA256")
            .generateSecret(PBEKeySpec(pin.toCharArray(), salt, 120_000, 256)).encoded
}

private fun b64(b: ByteArray) = Base64.encodeToString(b, Base64.NO_WRAP)
private fun unb64(s: String) = Base64.decode(s, Base64.NO_WRAP)

private object Crypto {
    private const val ALIAS = "goaler-session"

    private fun key(): SecretKey {
        val ks = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
        (ks.getKey(ALIAS, null) as? SecretKey)?.let { return it }
        val gen = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore")
        gen.init(
            KeyGenParameterSpec.Builder(ALIAS, KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT)
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                .setKeySize(256)
                .build(),
        )
        return gen.generateKey()
    }

    fun encrypt(plain: String): String {
        val c = Cipher.getInstance("AES/GCM/NoPadding")
        c.init(Cipher.ENCRYPT_MODE, key())
        return b64(c.iv) + ":" + b64(c.doFinal(plain.toByteArray()))
    }

    fun decrypt(s: String): String? = runCatching {
        val (iv, ct) = s.split(":", limit = 2)
        val c = Cipher.getInstance("AES/GCM/NoPadding")
        c.init(Cipher.DECRYPT_MODE, key(), GCMParameterSpec(128, unb64(iv)))
        String(c.doFinal(unb64(ct)))
    }.getOrNull()
}
