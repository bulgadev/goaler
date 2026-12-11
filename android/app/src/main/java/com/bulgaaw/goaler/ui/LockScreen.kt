package com.bulgaaw.goaler.ui

import androidx.biometric.BiometricManager
import androidx.biometric.BiometricManager.Authenticators.BIOMETRIC_STRONG
import androidx.biometric.BiometricManager.Authenticators.BIOMETRIC_WEAK
import androidx.biometric.BiometricManager.Authenticators.DEVICE_CREDENTIAL
import androidx.biometric.BiometricPrompt
import androidx.compose.foundation.clickable
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalFocusManager
import androidx.core.content.ContextCompat
import androidx.fragment.app.FragmentActivity
import com.bulgaaw.goaler.data.ApiException
import com.bulgaaw.goaler.data.AppState
import com.bulgaaw.goaler.data.isOffline
import android.os.Build

private val authenticators =
    if (Build.VERSION.SDK_INT >= 30) BIOMETRIC_STRONG or DEVICE_CREDENTIAL else BIOMETRIC_WEAK

fun canUseBiometric(activity: FragmentActivity) =
    BiometricManager.from(activity).canAuthenticate(authenticators) == BiometricManager.BIOMETRIC_SUCCESS

fun promptBiometric(activity: FragmentActivity, onSuccess: () -> Unit) {
    val prompt = BiometricPrompt(
        activity,
        ContextCompat.getMainExecutor(activity),
        object : BiometricPrompt.AuthenticationCallback() {
            override fun onAuthenticationSucceeded(result: BiometricPrompt.AuthenticationResult) = onSuccess()
        },
    )
    val info = BiometricPrompt.PromptInfo.Builder()
        .setTitle("Unlock Goaler")
        .setAllowedAuthenticators(authenticators)
        .apply { if (Build.VERSION.SDK_INT < 30) setNegativeButtonText("Use passcode") }
        .build()
    prompt.authenticate(info)
}

/**
 * Account passcode lock. Unlocks with the device's biometrics / screen lock,
 * or the passcode: checked by the server, or offline against a local hash of
 * the last passcode the server accepted.
 */
@Composable
fun LockScreen(state: AppState, activity: FragmentActivity) {
    val focus = LocalFocusManager.current
    val bio = remember { canUseBiometric(activity) }
    LaunchedEffect(Unit) {
        focus.clearFocus(force = true)
        if (bio) promptBiometric(activity) { state.unlocked() }
    }
    Box(
        Modifier
            .fillMaxSize()
            .clickable(interactionSource = remember { MutableInteractionSource() }, indication = null) {},
    ) {
        PinPad(
            title = "Enter passcode",
            onEntered = { pin -> verifyPin(state, pin).also { if (it == null) state.unlocked() } },
            extra = if (bio) Ic.fingerprint to { promptBiometric(activity) { state.unlocked() } } else null,
        )
    }
}

/** null = right passcode; otherwise the message to show. */
suspend fun verifyPin(state: AppState, pin: String): String? {
    return try {
        state.api.checkPasscode(pin)
        state.prefs.setPinVerifier(pin)
        null
    } catch (e: ApiException) {
        when (e.status) {
            403 -> ""
            429 -> e.message
            401 -> { state.sessionRejected(e); "" }
            else -> e.message
        }
    } catch (e: Exception) {
        if (!e.isOffline()) return "Something went wrong."
        when (state.prefs.checkPinLocally(pin)) {
            true -> null
            false -> ""
            null -> "No connection"
        }
    }
}
