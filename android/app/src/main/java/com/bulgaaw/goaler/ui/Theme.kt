package com.bulgaaw.goaler.ui

import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Typography
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.sp

// Same tokens as the web app (app.css): white ground, grey ink, one accent.
object C {
    val bg = Color(0xFFFFFFFF)
    val ink = Color(0xFF202124)
    val muted = Color(0xFF5F6368)
    val faint = Color(0xFF80868B)
    val line = Color(0xFFE0E0E0)
    val hover = Color(0xFFF1F3F4)
    val accent = Color(0xFFFBBC04)
    val accentSoft = Color(0xFFFEF7E0)
    val danger = Color(0xFFC5221F)
    val link = Color(0xFF1A73E8)
    val mark = Color(0xFFFFF59D)
    val spoiler = Color(0xFFDADCE0)

    val notes = mapOf(
        "default" to Color(0xFFFFFFFF),
        "red" to Color(0xFFFAAFA8),
        "orange" to Color(0xFFF39F76),
        "yellow" to Color(0xFFFFF8B8),
        "green" to Color(0xFFE2F6D3),
        "teal" to Color(0xFFB4DDD3),
        "blue" to Color(0xFFD4E4ED),
        "purple" to Color(0xFFD3BFDB),
        "pink" to Color(0xFFF6E2DD),
    )

    fun note(name: String) = notes[name] ?: bg

    // Goal flag colors (app.css .f-*).
    val flags = mapOf(
        "red" to Color(0xFFD93025),
        "orange" to Color(0xFFE8710A),
        "yellow" to Color(0xFFF2A600),
        "green" to Color(0xFF1E8E3E),
        "teal" to Color(0xFF129EAF),
        "blue" to Color(0xFF1A73E8),
        "purple" to Color(0xFF9334E6),
        "pink" to Color(0xFFD01884),
    )

    fun flag(name: String) = flags[name] ?: muted
}

private val scheme = lightColorScheme(
    primary = C.ink,
    onPrimary = C.bg,
    primaryContainer = C.accent,
    onPrimaryContainer = C.ink,
    secondary = C.muted,
    onSecondary = C.bg,
    secondaryContainer = C.accentSoft,
    onSecondaryContainer = C.ink,
    tertiary = C.accent,
    background = C.bg,
    onBackground = C.ink,
    surface = C.bg,
    onSurface = C.ink,
    surfaceVariant = C.hover,
    onSurfaceVariant = C.muted,
    surfaceContainerLowest = C.bg,
    surfaceContainerLow = C.bg,
    surfaceContainer = C.bg,
    surfaceContainerHigh = C.bg,
    surfaceContainerHighest = C.hover,
    surfaceTint = C.bg,
    outline = C.line,
    outlineVariant = C.line,
    error = C.danger,
    inverseSurface = C.ink,
    inverseOnSurface = C.bg,
    scrim = Color(0x66202124),
)

private val base = TextStyle(color = C.ink, letterSpacing = 0.sp)

private val type = Typography(
    bodyLarge = base.copy(fontSize = 16.sp, lineHeight = 24.sp),
    bodyMedium = base.copy(fontSize = 14.sp, lineHeight = 20.sp),
    bodySmall = base.copy(fontSize = 13.sp, lineHeight = 18.sp, color = C.muted),
    titleLarge = base.copy(fontSize = 22.sp, lineHeight = 28.sp),
    titleMedium = base.copy(fontSize = 18.sp, lineHeight = 24.sp, fontWeight = FontWeight.Medium),
    labelLarge = base.copy(fontSize = 15.sp, fontWeight = FontWeight.Medium),
    labelMedium = base.copy(fontSize = 14.sp, fontWeight = FontWeight.Medium),
)

@Composable
fun GoalerTheme(content: @Composable () -> Unit) {
    MaterialTheme(colorScheme = scheme, typography = type, content = content)
}
