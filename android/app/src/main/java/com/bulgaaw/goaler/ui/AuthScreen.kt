package com.bulgaaw.goaler.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.systemBarsPadding
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.bulgaaw.goaler.data.ApiException
import com.bulgaaw.goaler.data.AppState
import com.bulgaaw.goaler.data.DEFAULT_SERVER
import com.bulgaaw.goaler.data.isOffline
import kotlinx.coroutines.launch

@Composable
fun Logo(size: Int = 36) {
    Box(
        Modifier
            .size(size.dp)
            .clip(RoundedCornerShape((size / 4).dp))
            .background(C.accent),
        contentAlignment = Alignment.Center,
    ) {
        GIcon(Ic.check, tint = C.ink, size = (size * 0.62f).dp)
    }
}

@Composable
fun AuthScreen(state: AppState) {
    var signup by rememberSaveable { mutableStateOf(false) }
    var username by rememberSaveable { mutableStateOf("") }
    var password by remember { mutableStateOf("") }
    var email by rememberSaveable { mutableStateOf("") }
    var error by remember { mutableStateOf<String?>(null) }
    var busy by remember { mutableStateOf(false) }
    var signupOpen by remember { mutableStateOf(false) }
    var server by rememberSaveable { mutableStateOf(state.prefs.server) }
    var editServer by rememberSaveable { mutableStateOf(false) }
    val scope = rememberCoroutineScope()

    LaunchedEffect(server) {
        // Retries quietly: the server may be unreachable for a moment.
        while (true) {
            val info = runCatching { state.api.server() }.getOrNull()
            if (info != null) {
                signupOpen = info.signup
                if (!signupOpen) signup = false
                break
            }
            kotlinx.coroutines.delay(5_000)
        }
    }

    fun submit() {
        if (busy || username.isBlank() || password.isEmpty()) return
        busy = true
        error = null
        scope.launch {
            try {
                val tz = AppState.deviceTimezone()
                val s = if (signup) state.api.signup(username.trim(), password, email.trim(), tz)
                else state.api.login(username.trim(), password, tz)
                state.signedIn(s)
            } catch (e: Exception) {
                error = when {
                    e is ApiException -> e.message
                    e.isOffline() -> "Can't reach the server."
                    else -> "Something went wrong."
                }
            } finally {
                busy = false
            }
        }
    }

    Box(
        Modifier
            .fillMaxSize()
            .systemBarsPadding()
            .imePadding()
            .verticalScroll(rememberScrollState()),
        contentAlignment = Alignment.Center,
    ) {
        Column(
            Modifier
                .widthIn(max = 420.dp)
                .fillMaxWidth()
                .padding(horizontal = 24.dp, vertical = 32.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Logo()
                Spacer(Modifier.size(10.dp))
                Text("Goaler", fontSize = 22.sp, color = C.muted)
            }
            Text(
                if (signup) "Create account" else "Sign in",
                fontSize = 26.sp,
                fontWeight = FontWeight.Medium,
                modifier = Modifier.padding(top = 8.dp),
            )
            error?.let { Text(it, color = C.danger, fontSize = 14.sp) }
            Labeled("Username") {
                Input(
                    username, { username = it }, "",
                    keyboard = KeyboardOptions(keyboardType = KeyboardType.Ascii, imeAction = ImeAction.Next, autoCorrectEnabled = false),
                )
            }
            Labeled("Password") {
                Input(
                    password, { password = it }, "",
                    visual = PasswordVisualTransformation(),
                    keyboard = KeyboardOptions(
                        keyboardType = KeyboardType.Password,
                        imeAction = if (signup) ImeAction.Next else ImeAction.Go,
                    ),
                    actions = KeyboardActions(onGo = { submit() }),
                )
            }
            if (signup) {
                Labeled("Email") {
                    Input(
                        email, { email = it }, "Optional",
                        keyboard = KeyboardOptions(keyboardType = KeyboardType.Email, imeAction = ImeAction.Go),
                        actions = KeyboardActions(onGo = { submit() }),
                    )
                }
            }
            PrimaryBtn(
                if (signup) "Create account" else "Sign in",
                ::submit,
                Modifier.fillMaxWidth().padding(top = 4.dp),
                enabled = !busy && username.isNotBlank() && password.isNotEmpty(),
            )
            if (signupOpen) {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Text(if (signup) "Already have an account?" else "No account yet?", color = C.muted, fontSize = 14.sp)
                    TextBtn(if (signup) "Sign in" else "Create one", { signup = !signup; error = null })
                }
            }
            Spacer(Modifier.height(8.dp))
            if (editServer) {
                var draft by rememberSaveable { mutableStateOf(server) }
                val focus = remember { androidx.compose.ui.focus.FocusRequester() }
                LaunchedEffect(Unit) { focus.requestFocus() }
                Labeled("Server") {
                    Input(
                        draft, { draft = it }, DEFAULT_SERVER,
                        modifier = Modifier.fillMaxWidth().focusRequester(focus),
                        keyboard = KeyboardOptions(keyboardType = KeyboardType.Uri, imeAction = ImeAction.Done, autoCorrectEnabled = false),
                        actions = KeyboardActions(onDone = {
                            server = normalizeServer(draft)
                            state.prefs.server = server
                            editServer = false
                        }),
                    )
                }
            } else {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Text(server.removePrefix("https://"), color = C.faint, fontSize = 13.sp, modifier = Modifier.weight(1f))
                    TextBtn("Change", { editServer = true }, color = C.muted)
                }
            }
        }
    }
}

private fun normalizeServer(s: String): String {
    val t = s.trim().trimEnd('/')
    if (t.isEmpty()) return DEFAULT_SERVER
    return if (t.startsWith("http://") || t.startsWith("https://")) t else "https://$t"
}

@Composable
fun Labeled(label: String, content: @Composable () -> Unit) {
    Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
        Text(label, fontSize = 14.sp, fontWeight = FontWeight.Medium)
        content()
    }
}
