package com.bulgaaw.goaler.ui

import androidx.activity.compose.BackHandler
import androidx.compose.animation.AnimatedContent
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.togetherWith
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Snackbar
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.Saver
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.saveable.rememberSaveableStateHolder
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.runtime.SideEffect
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogWindowProvider
import androidx.core.view.WindowCompat
import androidx.compose.ui.window.DialogProperties
import android.os.Build
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import androidx.fragment.app.FragmentActivity
import com.bulgaaw.goaler.data.AppState

sealed interface Screen {
    data object Home : Screen
    data class Doc(val id: Long, val fresh: Boolean = false) : Screen
    data class Note(val id: Long?) : Screen
    data object Settings : Screen
}

class Nav(initial: List<Screen> = listOf(Screen.Home)) {
    val stack = mutableStateListOf<Screen>().apply { addAll(initial) }
    var onDrop: (Screen) -> Unit = {}
    fun go(s: Screen) { stack.add(s) }
    fun back() { if (stack.size > 1) drop(stack.removeAt(stack.lastIndex)) }
    fun replace(s: Screen) { val old = stack[stack.lastIndex]; stack[stack.lastIndex] = s; drop(old) }

    // A screen that left the stack starts fresh next time, without stale unsaved input.
    private fun drop(s: Screen) { if (s !in stack) onDrop(s) }

    companion object {
        /** Survives rotation and process death as plain strings. */
        val Saver: Saver<Nav, List<String>> = Saver(
            save = { nav -> nav.stack.map(::encode) },
            restore = { saved -> Nav(saved.mapNotNull(::decode).ifEmpty { listOf(Screen.Home) }) },
        )

        private fun encode(s: Screen): String = when (s) {
            Screen.Home -> "home"
            Screen.Settings -> "settings"
            is Screen.Doc -> "doc:${s.id}"
            is Screen.Note -> "note:${s.id ?: ""}"
        }

        private fun decode(v: String): Screen? = when {
            v == "home" -> Screen.Home
            v == "settings" -> Screen.Settings
            v.startsWith("doc:") -> v.removePrefix("doc:").toLongOrNull()?.let { Screen.Doc(it) }
            v.startsWith("note:") -> Screen.Note(v.removePrefix("note:").toLongOrNull())
            else -> null
        }
    }
}

@Composable
fun Root(state: AppState, activity: FragmentActivity) {
    val user by state.user.collectAsState()
    val locked by state.locked.collectAsState()
    val recoveryKey by state.recoveryKey.collectAsState()
    Surface(color = C.bg, modifier = Modifier.fillMaxSize()) {
        if (user == null) {
            AuthScreen(state)
        } else {
            val focus = LocalFocusManager.current
            LaunchedEffect(locked) {
                // Drop the editor's focus (and keyboard) behind the lock.
                if (locked) focus.clearFocus(force = true)
            }
            LaunchedEffect(user?.passcode) {
                // No note contents in the app switcher while a passcode is on.
                if (Build.VERSION.SDK_INT >= 33) activity.setRecentsScreenshotEnabled(user?.passcode != true)
            }
            // The app stays composed under the lock so an open editor keeps its state,
            // hidden from accessibility. The lock is its own window, above any open popup.
            Box(Modifier.fillMaxSize().then(if (locked) Modifier.clearAndSetSemantics {} else Modifier)) {
                Main(state)
            }
            if (locked) {
                Dialog(
                    onDismissRequest = { activity.moveTaskToBack(true) },
                    properties = DialogProperties(
                        dismissOnClickOutside = false,
                        usePlatformDefaultWidth = false,
                        decorFitsSystemWindows = false,
                    ),
                ) {
                    val view = LocalView.current
                    SideEffect {
                        (view.parent as? DialogWindowProvider)?.window?.let { w ->
                            WindowCompat.getInsetsController(w, view).apply {
                                isAppearanceLightStatusBars = true
                                isAppearanceLightNavigationBars = true
                            }
                        }
                    }
                    Surface(color = C.bg, modifier = Modifier.fillMaxSize()) { LockScreen(state, activity) }
                }
            } else {
                recoveryKey?.let { RecoveryKeyDialog(state, it) }
            }
        }
    }
}

@Composable
private fun Main(state: AppState) {
    val nav = rememberSaveable(saver = Nav.Saver) { Nav() }
    val holder = rememberSaveableStateHolder()
    nav.onDrop = { holder.removeState(it.toString()) }
    val snack = remember { SnackbarHostState() }
    LaunchedEffect(Unit) {
        state.messages.collect { snack.currentSnackbarData?.dismiss(); snack.showSnackbar(it) }
    }
    BackHandler(enabled = nav.stack.size > 1) { nav.back() }
    Box(Modifier.fillMaxSize()) {
        AnimatedContent(
            targetState = nav.stack.last(),
            transitionSpec = { fadeIn(tween(140)) togetherWith fadeOut(tween(90)) },
            label = "screen",
        ) { screen ->
            holder.SaveableStateProvider(screen.toString()) {
                when (screen) {
                    Screen.Home -> HomeScreen(state, nav)
                    is Screen.Doc -> DocScreen(state, nav, screen.id, screen.fresh)
                    is Screen.Note -> NoteScreen(state, nav, screen.id)
                    Screen.Settings -> SettingsScreen(state, nav)
                }
            }
        }
        SnackbarHost(
            snack,
            Modifier
                .align(Alignment.BottomCenter)
                .navigationBarsPadding()
                .imePadding()
                .padding(start = 16.dp, end = 16.dp, bottom = 80.dp),
        ) { data ->
            Snackbar(containerColor = C.ink, contentColor = C.bg, shape = androidx.compose.foundation.shape.RoundedCornerShape(10.dp)) {
                Text(data.visuals.message, color = C.bg)
            }
        }
    }
}
