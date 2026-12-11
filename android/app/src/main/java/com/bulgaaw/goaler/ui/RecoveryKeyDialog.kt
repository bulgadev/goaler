package com.bulgaaw.goaler.ui

import android.content.ClipData
import android.content.ClipDescription
import android.content.ClipboardManager
import android.content.Context
import android.os.Build
import android.os.PersistableBundle
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Checkbox
import androidx.compose.material3.CheckboxDefaults
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties
import com.bulgaaw.goaler.data.AppState
import com.bulgaaw.goaler.data.IssuedRecoveryKey
import com.bulgaaw.goaler.data.isOffline
import kotlinx.coroutines.launch

/**
 * Shows a just-issued recovery key once. It can't be dismissed until the
 * user confirms saving it and the server records that; until then the
 * account stays flagged and the web app keeps warning.
 */
@Composable
fun RecoveryKeyDialog(state: AppState, issued: IssuedRecoveryKey) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    var saved by remember(issued) { mutableStateOf(false) }
    var copied by remember(issued) { mutableStateOf(false) }
    var busy by remember(issued) { mutableStateOf(false) }
    var error by remember(issued) { mutableStateOf<String?>(null) }

    fun confirm() {
        if (!saved || busy) return
        busy = true
        error = null
        scope.launch {
            try {
                state.acknowledgeRecoveryKey()
            } catch (e: kotlinx.coroutines.CancellationException) {
                throw e
            } catch (e: Exception) {
                if (!state.sessionRejected(e)) {
                    error = if (e.isOffline()) "No connection. Try again." else e.message ?: "Something went wrong."
                }
            } finally {
                busy = false
            }
        }
    }

    Dialog(
        onDismissRequest = {},
        properties = DialogProperties(dismissOnBackPress = false, dismissOnClickOutside = false),
    ) {
        Surface(color = C.bg, shape = RoundedCornerShape(16.dp), modifier = Modifier.widthIn(max = 420.dp)) {
            Column(
                Modifier
                    .verticalScroll(rememberScrollState())
                    .padding(24.dp),
                verticalArrangement = Arrangement.spacedBy(14.dp),
            ) {
                Text("Save your recovery key", fontSize = 20.sp, fontWeight = FontWeight.Medium, color = C.ink)
                Text(
                    "If you forget your password, this key is the only way back into your notes. It won't be shown again.",
                    fontSize = 15.sp,
                    color = C.muted,
                )
                SelectionContainer {
                    Text(
                        issued.key,
                        fontFamily = FontFamily.Monospace,
                        fontSize = 15.sp,
                        color = C.ink,
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(RoundedCornerShape(10.dp))
                            .background(C.accentSoft)
                            .padding(14.dp),
                    )
                }
                SecondaryBtn(
                    if (copied) "Copied" else "Copy",
                    {
                        copyRecoveryKey(context, issued.key)
                        copied = true
                    },
                    Modifier.fillMaxWidth(),
                )
                Row(
                    Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(8.dp))
                        .clickable(role = Role.Checkbox) { saved = !saved },
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Checkbox(
                        checked = saved,
                        onCheckedChange = null,
                        colors = CheckboxDefaults.colors(checkedColor = C.ink, uncheckedColor = C.muted),
                    )
                    Text("I saved my recovery key", fontSize = 15.sp, color = C.ink)
                }
                error?.let { Text(it, color = C.danger, fontSize = 14.sp) }
                PrimaryBtn("Continue", ::confirm, Modifier.fillMaxWidth(), enabled = saved && !busy)
            }
        }
    }
}

/** Copies the key, flagged sensitive so Android 13+ hides it from clipboard previews. */
private fun copyRecoveryKey(context: Context, key: String) {
    val clip = ClipData.newPlainText("Goaler recovery key", key)
    clip.description.extras = PersistableBundle().apply {
        val flag = if (Build.VERSION.SDK_INT >= 33) ClipDescription.EXTRA_IS_SENSITIVE else "android.content.extra.IS_SENSITIVE"
        putBoolean(flag, true)
    }
    context.getSystemService(ClipboardManager::class.java)?.setPrimaryClip(clip)
}
