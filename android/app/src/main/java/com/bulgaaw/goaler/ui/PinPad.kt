package com.bulgaaw.goaler.ui

import androidx.compose.animation.core.Animatable
import androidx.compose.animation.core.keyframes
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.systemBarsPadding
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.hapticfeedback.HapticFeedbackType
import androidx.compose.ui.platform.LocalHapticFeedback
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.unit.IntOffset
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp

private val keys = listOf(
    "1" to "", "2" to "ABC", "3" to "DEF",
    "4" to "GHI", "5" to "JKL", "6" to "MNO",
    "7" to "PQRS", "8" to "TUV", "9" to "WXYZ",
)

/**
 * The web lock screen's keypad. [onEntered] gets 4 digits and returns null on
 * success, or an error to show (empty string = just shake).
 */
@Composable
fun PinPad(
    title: String,
    onEntered: suspend (String) -> String?,
    onCancel: (() -> Unit)? = null,
    extra: Pair<ImageVector, () -> Unit>? = null,
    resetKey: Any? = null,
) {
    var entry by remember(resetKey) { mutableStateOf("") }
    var busy by remember { mutableStateOf(false) }
    // Not reset with [resetKey]: a step change can come with a message for the next step.
    var error by remember { mutableStateOf("") }
    var shakeTick by remember { mutableIntStateOf(0) }
    val shake = remember { Animatable(0f) }
    val haptic = LocalHapticFeedback.current

    LaunchedEffect(shakeTick) {
        if (shakeTick == 0) return@LaunchedEffect
        shake.animateTo(0f, keyframes {
            durationMillis = 360
            -14f at 60; 12f at 120; -8f at 180; 6f at 240; -2f at 300
        })
    }
    LaunchedEffect(entry) {
        if (entry.length < 4 || busy) return@LaunchedEffect
        busy = true
        kotlinx.coroutines.delay(120) // let the last dot fill
        val err = onEntered(entry)
        busy = false
        error = err ?: ""
        if (err != null) {
            shakeTick++
            haptic.performHapticFeedback(HapticFeedbackType.LongPress)
            entry = ""
        }
    }

    Column(
        Modifier.fillMaxSize().background(C.bg).systemBarsPadding().padding(24.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.Center,
    ) {
        Text(title, fontSize = 20.sp, color = C.ink)
        Spacer(Modifier.height(20.dp))
        Row(
            Modifier.offset { IntOffset(shake.value.dp.roundToPx(), 0) },
            horizontalArrangement = Arrangement.spacedBy(18.dp),
        ) {
            repeat(4) { i ->
                val on = i < entry.length
                Box(
                    Modifier
                        .size(14.dp)
                        .clip(CircleShape)
                        .background(if (on) C.ink else C.bg)
                        .border(1.5.dp, if (on) C.ink else C.muted, CircleShape),
                )
            }
        }
        Box(Modifier.height(36.dp), contentAlignment = Alignment.Center) {
            if (error.isNotEmpty()) Text(error, fontSize = 14.sp, color = C.muted)
        }
        Column(verticalArrangement = Arrangement.spacedBy(14.dp)) {
            for (row in keys.chunked(3)) {
                Row(horizontalArrangement = Arrangement.spacedBy(22.dp)) {
                    for ((d, l) in row) Key(d, l, enabled = !busy) { if (entry.length < 4) entry += d }
                }
            }
            Row(horizontalArrangement = Arrangement.spacedBy(22.dp), verticalAlignment = Alignment.CenterVertically) {
                Box(Modifier.size(76.dp), contentAlignment = Alignment.Center) {
                    extra?.let { (icon, action) -> IconBtn(icon, "Unlock", action, Modifier.size(64.dp)) }
                }
                Key("0", "", enabled = !busy) { if (entry.length < 4) entry += "0" }
                Box(Modifier.size(76.dp), contentAlignment = Alignment.Center) {
                    when {
                        entry.isNotEmpty() -> TextBtn("Delete", { entry = entry.dropLast(1) }, color = C.muted)
                        onCancel != null -> TextBtn("Cancel", onCancel, color = C.muted)
                    }
                }
            }
        }
    }
}

@Composable
private fun Key(d: String, letters: String, enabled: Boolean, onClick: () -> Unit) {
    Column(
        Modifier
            .size(76.dp)
            .clip(CircleShape)
            .background(C.hover)
            .clickable(enabled = enabled, role = Role.Button, onClick = onClick),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.Center,
    ) {
        Text(d, fontSize = 28.sp, color = C.ink)
        if (letters.isNotEmpty()) Text(letters, fontSize = 10.sp, color = C.muted, letterSpacing = 1.5.sp)
    }
}
