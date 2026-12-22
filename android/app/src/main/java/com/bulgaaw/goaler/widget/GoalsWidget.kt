package com.bulgaaw.goaler.widget

import android.content.Context
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.glance.GlanceId
import androidx.glance.GlanceModifier
import androidx.glance.Image
import androidx.glance.ImageProvider
import androidx.glance.action.ActionParameters
import androidx.glance.action.actionParametersOf
import androidx.glance.action.actionStartActivity
import androidx.glance.action.clickable
import androidx.glance.appwidget.GlanceAppWidget
import androidx.glance.appwidget.GlanceAppWidgetReceiver
import androidx.glance.appwidget.action.ActionCallback
import androidx.glance.appwidget.action.actionRunCallback
import androidx.glance.appwidget.appWidgetBackground
import androidx.glance.appwidget.cornerRadius
import androidx.glance.appwidget.lazy.LazyColumn
import androidx.glance.appwidget.lazy.items
import androidx.glance.appwidget.provideContent
import androidx.glance.background
import androidx.glance.layout.Alignment
import androidx.glance.layout.Box
import androidx.glance.layout.Column
import androidx.glance.layout.Row
import androidx.glance.layout.Spacer
import androidx.glance.layout.fillMaxSize
import androidx.glance.layout.fillMaxWidth
import androidx.glance.layout.height
import androidx.glance.layout.padding
import androidx.glance.layout.size
import androidx.glance.layout.width
import androidx.glance.text.FontWeight
import androidx.glance.text.Text
import androidx.glance.text.TextDecoration
import androidx.glance.text.TextStyle
import androidx.glance.unit.ColorProvider
import com.bulgaaw.goaler.GoalerApp
import com.bulgaaw.goaler.MainActivity
import com.bulgaaw.goaler.R
import com.bulgaaw.goaler.data.Goal
import com.bulgaaw.goaler.data.fresh

private val ink = ColorProvider(Color(0xFF202124))
private val faint = ColorProvider(Color(0xFF80868B))
private val goalId = ActionParameters.Key<Long>("goal")

private fun nowSec() = System.currentTimeMillis() / 1000

/**
 * Today's goals on the home screen, checked off in place. Shows nothing but
 * the logo when signed out or while a passcode guards the account.
 */
class GoalsWidget : GlanceAppWidget() {
    override suspend fun provideGlance(context: Context, id: GlanceId) {
        val state = (context.applicationContext as GoalerApp).state
        state.loadCached()
        provideContent {
            val user by state.user.collectAsState()
            val today by state.today.collectAsState()
            val open = actionStartActivity<MainActivity>()
            Box(
                GlanceModifier
                    .fillMaxSize()
                    .appWidgetBackground()
                    .cornerRadius(16.dp)
                    .background(Color.White)
                    .clickable(open),
            ) {
                val t = today?.fresh(nowSec())
                if (user == null || user?.passcode == true || t == null) {
                    Box(GlanceModifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                        Image(ImageProvider(R.mipmap.ic_launcher), "Goaler", GlanceModifier.size(40.dp))
                    }
                } else {
                    // Open goals first, like the app's card; respect hidden flags and hide-done-recurring.
                    val goals = t.visibleGoals()
                        .filterNot { t.hideDoneRecurring && it.done && it.kind != "once" }
                        .sortedBy { it.done && it.kind != "repeat" }
                    Column(GlanceModifier.fillMaxSize().padding(horizontal = 12.dp, vertical = 10.dp)) {
                        Row(GlanceModifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
                            Spacer(GlanceModifier.defaultWeight())
                            Image(ImageProvider(R.drawable.w_star), null, GlanceModifier.size(16.dp))
                            Spacer(GlanceModifier.width(4.dp))
                            Text("${t.points.total}", style = TextStyle(color = ink, fontSize = 14.sp, fontWeight = FontWeight.Medium))
                        }
                        LazyColumn(GlanceModifier.fillMaxSize()) {
                            items(goals, itemId = { it.id }) { g -> GoalRow(g) }
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun GoalRow(g: Goal) {
    val repeat = g.kind == "repeat"
    val done = g.done && !repeat
    Row(
        GlanceModifier.fillMaxWidth().padding(vertical = 5.dp).clickable(actionStartActivity<MainActivity>()),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Image(
            ImageProvider(if (done) R.drawable.w_done else if (repeat) R.drawable.w_plus else R.drawable.w_circle),
            if (repeat) "Add one" else if (done) "Undo" else "Done",
            GlanceModifier.size(26.dp).clickable(actionRunCallback<GoalTap>(actionParametersOf(goalId to g.id))),
        )
        Spacer(GlanceModifier.width(10.dp))
        Text(
            g.title,
            maxLines = 1,
            style = TextStyle(
                color = if (done) faint else ink,
                fontSize = 14.sp,
                textDecoration = if (done) TextDecoration.LineThrough else null,
            ),
            modifier = GlanceModifier.defaultWeight(),
        )
        if (repeat && g.count > 0) {
            Text("×${g.count}", style = TextStyle(color = faint, fontSize = 13.sp))
        }
    }
}

/** Tick, untick or +1, with the same optimistic update as the app. */
class GoalTap : ActionCallback {
    override suspend fun onAction(context: Context, glanceId: GlanceId, parameters: ActionParameters) {
        val id = parameters[goalId] ?: return
        val state = (context.applicationContext as GoalerApp).state
        state.loadCached()
        val u = state.user.value ?: return
        if (u.passcode) return
        val g = state.today.value?.fresh(nowSec())?.goals?.find { it.id == id } ?: return
        if (g.kind == "repeat") state.addOne(g, true) else state.setDone(g, !g.done)
    }
}

class GoalsWidgetReceiver : GlanceAppWidgetReceiver() {
    override val glanceAppWidget = GoalsWidget()
}
