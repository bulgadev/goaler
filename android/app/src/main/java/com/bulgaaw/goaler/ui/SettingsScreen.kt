package com.bulgaaw.goaler.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Switch
import androidx.compose.material3.SwitchDefaults
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties
import com.bulgaaw.goaler.data.ApiException
import com.bulgaaw.goaler.data.AppState
import com.bulgaaw.goaler.data.onceClearLabel
import com.bulgaaw.goaler.data.onceClearOptions
import kotlinx.coroutines.launch
import java.time.ZoneId

private enum class PinFlow { On, Change, Off }

@Composable
fun SettingsScreen(state: AppState, nav: Nav) {
    val user by state.user.collectAsState()
    val u = user ?: return
    val scope = rememberCoroutineScope()
    var email by rememberSaveable { mutableStateOf(u.email) }
    var tz by rememberSaveable { mutableStateOf(u.timezone) }
    var onceClear by rememberSaveable { mutableStateOf(u.onceClear.ifBlank { "next_day" }) }
    var pickTz by remember { mutableStateOf(false) }
    var pickOnceClear by remember { mutableStateOf(false) }
    var savingProfile by remember { mutableStateOf(false) }
    var pinFlow by remember { mutableStateOf<PinFlow?>(null) }
    var current by remember { mutableStateOf("") }
    var new by remember { mutableStateOf("") }
    var confirm by remember { mutableStateOf("") }
    var pwError by remember { mutableStateOf<String?>(null) }
    var savingPw by remember { mutableStateOf(false) }
    var confirmSignOut by remember { mutableStateOf(false) }

    Column(Modifier.fillMaxSize().statusBarsPadding().navigationBarsPadding().imePadding()) {
        Row(Modifier.fillMaxWidth().padding(4.dp), verticalAlignment = Alignment.CenterVertically) {
            IconBtn(Ic.back, "Back", nav::back)
            Text("Settings", fontSize = 22.sp, color = C.muted, modifier = Modifier.padding(start = 4.dp))
        }
        HorizontalDivider(color = C.line)
        Column(
            Modifier.weight(1f).verticalScroll(rememberScrollState()).padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            Card {
                Row(Modifier.fillMaxWidth().padding(bottom = 4.dp), verticalAlignment = Alignment.CenterVertically) {
                    Text("Username", color = C.muted, fontSize = 15.sp, modifier = Modifier.weight(1f))
                    Text(u.username, fontSize = 15.sp, fontWeight = FontWeight.Medium)
                }
                HorizontalDivider(color = C.line)
                Labeled("Email") {
                    Input(email, { email = it }, "Not set", keyboard = KeyboardOptions(keyboardType = KeyboardType.Email, imeAction = ImeAction.Done))
                }
                Labeled("Timezone") {
                    Box(
                        Modifier
                            .fillMaxWidth()
                            .heightIn(min = 52.dp)
                            .border(1.dp, C.line, RoundedCornerShape(10.dp))
                            .clickable { pickTz = true }
                            .padding(horizontal = 16.dp),
                        contentAlignment = Alignment.CenterStart,
                    ) { Text(tz, fontSize = 16.sp) }
                }
                Labeled("Clear completed one-time goals") {
                    Box(
                        Modifier
                            .fillMaxWidth()
                            .heightIn(min = 52.dp)
                            .border(1.dp, C.line, RoundedCornerShape(10.dp))
                            .clickable { pickOnceClear = true }
                            .padding(horizontal = 16.dp),
                        contentAlignment = Alignment.CenterStart,
                    ) { Text(onceClearLabel(onceClear), fontSize = 16.sp) }
                }
                Text(
                    "Completed one-time goals keep their points and calendar history after leaving the list.",
                    color = C.muted,
                    fontSize = 13.sp,
                )
                Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.End) {
                    val currentOnceClear = u.onceClear.ifBlank { "next_day" }
                    PrimaryBtn(
                        "Save changes",
                        {
                            savingProfile = true
                            scope.launch {
                                state.call { updateMe(email.trim(), tz, onceClear) }?.let { state.setUser(it); state.refreshToday(quiet = true) }
                                savingProfile = false
                            }
                        },
                        enabled = !savingProfile && (email.trim() != u.email || tz != u.timezone || onceClear != currentOnceClear),
                    )
                }
            }

            Card {
                Row(
                    Modifier
                        .fillMaxWidth()
                        .clickable(enabled = u.passcode) { pinFlow = PinFlow.Change }
                        .heightIn(min = 44.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    GIcon(Ic.lock, size = 22.dp)
                    Spacer(Modifier.width(16.dp))
                    Text("4-digit Passcode", fontSize = 16.sp, modifier = Modifier.weight(1f))
                    Switch(
                        checked = u.passcode,
                        onCheckedChange = { pinFlow = if (it) PinFlow.On else PinFlow.Off },
                        colors = SwitchDefaults.colors(
                            checkedTrackColor = C.accent,
                            checkedThumbColor = C.bg,
                            checkedBorderColor = C.accent,
                            uncheckedTrackColor = C.hover,
                            uncheckedThumbColor = C.bg,
                            uncheckedBorderColor = C.line,
                        ),
                    )
                }
            }

            Card {
                pwError?.let { Text(it, color = C.danger, fontSize = 14.sp) }
                Labeled("Current password") {
                    Input(current, { current = it }, "", visual = PasswordVisualTransformation(), keyboard = KeyboardOptions(keyboardType = KeyboardType.Password, imeAction = ImeAction.Next))
                }
                Labeled("New password") {
                    Input(new, { new = it }, "", visual = PasswordVisualTransformation(), keyboard = KeyboardOptions(keyboardType = KeyboardType.Password, imeAction = ImeAction.Next))
                }
                Labeled("Confirm new password") {
                    Input(confirm, { confirm = it }, "", visual = PasswordVisualTransformation(), keyboard = KeyboardOptions(keyboardType = KeyboardType.Password, imeAction = ImeAction.Done))
                }
                Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.End) {
                    SecondaryBtn(
                        "Update password",
                        {
                            if (new != confirm) { pwError = "Passwords don't match."; return@SecondaryBtn }
                            pwError = null
                            savingPw = true
                            scope.launch {
                                try {
                                    state.replaceToken(state.api.changePassword(current, new))
                                    current = ""; new = ""; confirm = ""
                                    state.messages.tryEmit("Password updated")
                                } catch (e: ApiException) {
                                    if (e.status == 401) state.call<Unit> { throw e } else pwError = e.message
                                } catch (e: Exception) {
                                    pwError = "No connection."
                                }
                                savingPw = false
                            }
                        },
                        enabled = !savingPw && current.isNotEmpty() && new.isNotEmpty() && confirm.isNotEmpty(),
                    )
                }
            }

            Card {
                Box(
                    Modifier.fillMaxWidth().heightIn(min = 44.dp).clickable { confirmSignOut = true },
                    contentAlignment = Alignment.CenterStart,
                ) { Text("Sign out", color = C.danger, fontSize = 16.sp, fontWeight = FontWeight.Medium) }
            }
        }
    }

    if (pickTz) TimezonePicker(tz) { picked -> pickTz = false; if (picked != null) tz = picked }
    if (pickOnceClear) OnceClearPicker(onceClear) { picked -> pickOnceClear = false; if (picked != null) onceClear = picked }
    if (confirmSignOut) {
        ConfirmDialog("Sign out of Goaler on this device?", "Sign out", danger = true) { yes ->
            confirmSignOut = false
            if (yes == true) state.signOut()
        }
    }
    pinFlow?.let { flow -> PasscodeFlow(state, flow) { pinFlow = null } }
}

@Composable
private fun Card(content: @Composable ColumnScope.() -> Unit) {
    Column(
        Modifier
            .widthIn(max = 640.dp)
            .fillMaxWidth()
            .border(1.dp, C.line, RoundedCornerShape(12.dp))
            .padding(20.dp),
        verticalArrangement = Arrangement.spacedBy(16.dp),
        content = content,
    )
}

/** Turn on, change or turn off the account passcode, one keypad screen per step. */
@Composable
private fun PasscodeFlow(state: AppState, flow: PinFlow, done: () -> Unit) {
    // Steps: current (change/off), new + confirm (on/change).
    var step by remember { mutableStateOf(if (flow == PinFlow.On) 1 else 0) }
    var currentPin by remember { mutableStateOf("") }
    var fresh by remember { mutableStateOf("") }
    Dialog(onDismissRequest = done, properties = DialogProperties(usePlatformDefaultWidth = false, decorFitsSystemWindows = false)) {
        val title = when (step) {
            0 -> "Enter passcode"
            1 -> "New passcode"
            else -> "Confirm passcode"
        }
        PinPad(
            title = title,
            resetKey = step,
            onCancel = done,
            onEntered = { pin ->
                when (step) {
                    0 -> {
                        if (flow == PinFlow.Off) {
                            try {
                                state.setUser(state.api.disablePasscode(pin))
                                state.prefs.clearPinVerifier()
                                done(); null
                            } catch (e: ApiException) {
                                when {
                                    state.sessionRejected(e) -> { done(); null }
                                    e.status == 403 -> ""
                                    else -> e.message
                                }
                            } catch (e: Exception) { "No connection" }
                        } else {
                            // Checked for real when the new one is saved.
                            currentPin = pin; step = 1; null
                        }
                    }
                    1 -> { fresh = pin; step = 2; null }
                    else -> if (pin != fresh) {
                        step = 1; "Passcodes did not match. Try again."
                    } else {
                        try {
                            state.setUser(state.api.setPasscode(pin, currentPin))
                            state.prefs.setPinVerifier(pin)
                            done(); null
                        } catch (e: ApiException) {
                            when {
                                state.sessionRejected(e) -> { done(); null }
                                e.status == 403 -> { step = 0; "Wrong passcode." }
                                else -> e.message
                            }
                        } catch (e: Exception) { "No connection" }
                    }
                }
            },
        )
    }
}

@Composable
private fun OnceClearPicker(current: String, onPick: (String?) -> Unit) {
    Dialog(onDismissRequest = { onPick(null) }) {
        Column(
            Modifier
                .fillMaxWidth()
                .background(C.bg, RoundedCornerShape(12.dp))
                .padding(vertical = 8.dp),
        ) {
            Text(
                "Clear completed one-time goals",
                fontSize = 16.sp,
                fontWeight = FontWeight.Medium,
                modifier = Modifier.padding(horizontal = 20.dp, vertical = 12.dp),
            )
            HorizontalDivider(color = C.line)
            for ((value, label) in onceClearOptions) {
                Row(
                    Modifier
                        .fillMaxWidth()
                        .clickable { onPick(value) }
                        .heightIn(min = 48.dp)
                        .padding(horizontal = 20.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Text(
                        label,
                        fontSize = 16.sp,
                        color = if (value == current) C.ink else C.muted,
                        fontWeight = if (value == current) FontWeight.Medium else null,
                        modifier = Modifier.weight(1f),
                    )
                    if (value == current) {
                        GIcon(Ic.check, tint = C.ink, size = 18.dp)
                    }
                }
            }
        }
    }
}

@Composable
private fun TimezonePicker(current: String, onPick: (String?) -> Unit) {
    var q by remember { mutableStateOf("") }
    val all = remember { ZoneId.getAvailableZoneIds().filter { '/' in it && !it.startsWith("Etc/") && !it.startsWith("SystemV/") }.sorted() }
    val shown = remember(q) { if (q.isBlank()) all else all.filter { it.contains(q.trim().replace(' ', '_'), ignoreCase = true) } }
    Dialog(onDismissRequest = { onPick(null) }, properties = DialogProperties(usePlatformDefaultWidth = false, decorFitsSystemWindows = false)) {
        Column(Modifier.fillMaxSize().background(C.bg).statusBarsPadding().navigationBarsPadding().imePadding()) {
            Row(Modifier.fillMaxWidth().padding(4.dp), verticalAlignment = Alignment.CenterVertically) {
                IconBtn(Ic.back, "Back", { onPick(null) })
                Input(q, { q = it }, "Search", modifier = Modifier.weight(1f).padding(end = 12.dp))
            }
            LazyColumn(Modifier.weight(1f)) {
                items(shown, key = { it }) { z ->
                    Box(
                        Modifier.fillMaxWidth().clickable { onPick(z) }.heightIn(min = 48.dp).padding(horizontal = 20.dp),
                        contentAlignment = Alignment.CenterStart,
                    ) {
                        Text(z.replace('_', ' '), fontSize = 16.sp, color = if (z == current) C.ink else C.muted, fontWeight = if (z == current) FontWeight.Medium else null)
                    }
                }
            }
        }
    }
}

