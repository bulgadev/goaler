package com.bulgaaw.goaler

import android.app.Application
import androidx.glance.appwidget.updateAll
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import androidx.lifecycle.ProcessLifecycleOwner
import com.bulgaaw.goaler.data.AppState
import com.bulgaaw.goaler.widget.GoalsWidget
import kotlinx.coroutines.FlowPreview
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.debounce
import kotlinx.coroutines.flow.drop
import kotlinx.coroutines.launch

class GoalerApp : Application() {
    lateinit var state: AppState
        private set

    @OptIn(FlowPreview::class)
    override fun onCreate() {
        super.onCreate()
        state = AppState(this)
        ProcessLifecycleOwner.get().lifecycle.addObserver(object : DefaultLifecycleObserver {
            override fun onStart(owner: LifecycleOwner) = state.onForeground()
            override fun onStop(owner: LifecycleOwner) = state.onBackground()
        })
        // Home-screen widgets follow every change to goals, points and the session.
        state.scope.launch {
            combine(state.today, state.user) { t, u -> t to u?.passcode }
                .drop(1)
                .debounce(300)
                .collect { runCatching { GoalsWidget().updateAll(this@GoalerApp) } }
        }
    }
}
