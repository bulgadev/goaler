package com.bulgaaw.goaler.ui

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.scaleIn
import androidx.compose.animation.scaleOut
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.staggeredgrid.LazyVerticalStaggeredGrid
import androidx.compose.foundation.lazy.staggeredgrid.StaggeredGridCells
import androidx.compose.foundation.lazy.staggeredgrid.StaggeredGridItemSpan
import androidx.compose.foundation.lazy.staggeredgrid.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.rotate
import androidx.compose.ui.draw.shadow
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.bulgaaw.goaler.data.AppState
import com.bulgaaw.goaler.data.Goal
import com.bulgaaw.goaler.data.Note
import com.bulgaaw.goaler.data.Tag
import com.bulgaaw.goaler.data.fresh
import com.bulgaaw.goaler.data.nextReset
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

@Composable
fun HomeScreen(state: AppState, nav: Nav) {
    var tab by rememberSaveable { mutableIntStateOf(0) }
    var menu by remember { mutableStateOf(false) }
    var goalSheet by remember { mutableStateOf<GoalSheetTarget?>(null) }
    var folderDialog by remember { mutableStateOf(false) }
    var flagsSheet by remember { mutableStateOf(false) }
    val raw by state.today.collectAsState()

    // Show yesterday's cached state as reset once midnight (or Monday) passes.
    var now by remember { mutableLongStateOf(System.currentTimeMillis() / 1000) }
    LaunchedEffect(raw) {
        while (true) {
            now = System.currentTimeMillis() / 1000
            val next = raw?.nextReset(now) ?: break
            delay((next - now) * 1000 + 500)
            now = System.currentTimeMillis() / 1000
            state.refreshToday(quiet = true)
        }
    }
    val today = raw?.fresh(now)

    Column(Modifier.fillMaxSize().statusBarsPadding()) {
        Box(Modifier.fillMaxWidth().height(64.dp).padding(horizontal = 16.dp)) {
            Text("Goaler", fontSize = 22.sp, color = C.muted, modifier = Modifier.align(Alignment.CenterStart))
            Box(Modifier.align(Alignment.Center)) {
                Segmented(listOf("Todo", "Notes"), tab) { tab = it; menu = false }
            }
            Row(
                Modifier.align(Alignment.CenterEnd),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                GIcon(Ic.star, tint = C.accent, size = 22.dp)
                Text("${today?.points?.total ?: 0}", fontSize = 18.sp, fontWeight = FontWeight.Medium)
            }
        }
        HorizontalDivider(color = C.line)
        Box(Modifier.weight(1f).fillMaxWidth()) {
            if (tab == 0) {
                TodoTab(
                    state,
                    nav,
                    today?.visibleGoals().orEmpty(),
                    today?.tags.orEmpty(),
                    today?.notes.orEmpty(),
                    today?.hideDoneRecurring == true,
                    editFlags = { flagsSheet = true },
                ) { goalSheet = GoalSheetTarget(it) }
            } else {
                DocsTab(state, nav)
            }

            if (menu) {
                Box(
                    Modifier.fillMaxSize().clickable(
                        interactionSource = remember { MutableInteractionSource() },
                        indication = null,
                    ) { menu = false },
                )
            }
            IconBtn(
                Ic.gear, "Settings", { menu = false; nav.go(Screen.Settings) },
                Modifier.align(Alignment.BottomStart).navigationBarsPadding().padding(start = 12.dp, bottom = 14.dp),
            )
            Column(
                Modifier.align(Alignment.BottomEnd).navigationBarsPadding().padding(end = 16.dp, bottom = 16.dp),
                horizontalAlignment = Alignment.End,
                verticalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                val scope = rememberCoroutineScope()
                AnimatedVisibility(
                    menu,
                    enter = fadeIn(tween(120)) + scaleIn(tween(160), initialScale = 0.92f, transformOrigin = androidx.compose.ui.graphics.TransformOrigin(1f, 1f)),
                    exit = fadeOut(tween(90)) + scaleOut(tween(90), targetScale = 0.96f, transformOrigin = androidx.compose.ui.graphics.TransformOrigin(1f, 1f)),
                ) {
                    FabMenu(
                        if (tab == 0) listOf(
                            MenuItem(Ic.note, "Note") { nav.go(Screen.Note(null)) },
                            MenuItem(Ic.goal, "Goal") { goalSheet = GoalSheetTarget(null) },
                        ) else listOf(
                            MenuItem(Ic.note, "Note") {
                                scope.launch { state.createDoc(null)?.let { nav.go(Screen.Doc(it.id, fresh = true)) } }
                            },
                            MenuItem(Ic.folder, "Folder") { folderDialog = true },
                        ),
                    ) { menu = false }
                }
                val turn by animateFloatAsState(if (menu) 45f else 0f, tween(180), label = "fab")
                Fab(Ic.plus, if (menu) "Close" else "New", { menu = !menu }, Modifier.rotate(turn))
            }
        }
    }

    goalSheet?.let { target ->
        GoalSheet(state, target.goal) { goalSheet = null }
    }
    if (flagsSheet) {
        FlagsSheet(state, today?.tags.orEmpty()) { flagsSheet = false }
    }
    if (folderDialog) {
        NameDialog("Folder", "", "Create") { name ->
            folderDialog = false
            if (name != null) state.scope.launch { state.createFolder(name, null) }
        }
    }
}

class GoalSheetTarget(val goal: Goal?)

class MenuItem(val icon: ImageVector, val label: String, val onClick: () -> Unit)

@Composable
fun FabMenu(items: List<MenuItem>, dismiss: () -> Unit) {
    Surface(shape = RoundedCornerShape(12.dp), shadowElevation = 6.dp, color = C.bg, border = androidx.compose.foundation.BorderStroke(1.dp, C.line)) {
        Column(Modifier.width(184.dp).padding(vertical = 6.dp)) {
            for (it in items) {
                Row(
                    Modifier
                        .fillMaxWidth()
                        .heightIn(min = 48.dp)
                        .clickable(role = Role.Button) { dismiss(); it.onClick() }
                        .padding(horizontal = 18.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(14.dp),
                ) {
                    GIcon(it.icon)
                    Text(it.label, fontSize = 15.sp)
                }
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun TodoTab(
    state: AppState,
    nav: Nav,
    goals: List<Goal>,
    tags: List<Tag>,
    notes: List<Note>,
    hideDoneRecurring: Boolean,
    editFlags: () -> Unit,
    editGoal: (Goal) -> Unit,
) {
    var refreshing by remember { mutableStateOf(false) }
    val scope = rememberCoroutineScope()
    PullToRefreshBox(
        isRefreshing = refreshing,
        onRefresh = { scope.launch { refreshing = true; state.refreshToday(); refreshing = false } },
        modifier = Modifier.fillMaxSize(),
    ) {
        LazyVerticalStaggeredGrid(
            columns = StaggeredGridCells.Adaptive(160.dp),
            contentPadding = PaddingValues(start = 16.dp, end = 16.dp, top = 20.dp, bottom = 120.dp),
            horizontalArrangement = Arrangement.spacedBy(12.dp),
            verticalItemSpacing = 12.dp,
            modifier = Modifier.fillMaxSize(),
        ) {
            if (goals.isNotEmpty() || tags.isNotEmpty()) {
                item(key = "goals", span = StaggeredGridItemSpan.FullLine) {
                    Column(
                        Modifier.fillMaxWidth().padding(bottom = 16.dp),
                        horizontalAlignment = Alignment.CenterHorizontally,
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        if (tags.isNotEmpty()) {
                            FlagBar(tags, { state.setTagHidden(it, !it.hidden) }, editFlags)
                        }
                        if (goals.isNotEmpty()) {
                            GoalsCard(state, goals, tags.associateBy { it.id }, hideDoneRecurring, editGoal)
                        }
                    }
                }
            }
            items(notes, key = { "n${it.id}" }) { n ->
                NoteCard(state, n) { nav.go(Screen.Note(n.id)) }
            }
        }
    }
}

@Composable
private fun GoalsCard(state: AppState, goals: List<Goal>, tags: Map<Long, Tag>, hideDoneRecurring: Boolean, edit: (Goal) -> Unit) {
    val open = goals.filter { !it.done }
    val done = goals.filter { it.done }
    val doneRecurring = done.count { it.kind != "once" }
    val visibleDone = if (hideDoneRecurring) done.filter { it.kind == "once" } else done
    Column(
        Modifier
            .widthIn(max = 600.dp)
            .fillMaxWidth()
            .shadow(3.dp, RoundedCornerShape(8.dp))
            .background(C.bg, RoundedCornerShape(8.dp))
            .border(1.dp, C.line, RoundedCornerShape(8.dp))
            .padding(vertical = 6.dp),
    ) {
        open.forEach { GoalRow(state, it, tags[it.tagId], edit) }
        if (open.isNotEmpty() && done.isNotEmpty()) HorizontalDivider(color = C.line, modifier = Modifier.padding(vertical = 6.dp))
        if (doneRecurring > 0) {
            DoneRecurringToggle(hideDoneRecurring, doneRecurring) {
                state.setHideDoneRecurring(!hideDoneRecurring)
            }
        }
        visibleDone.forEach { GoalRow(state, it, tags[it.tagId], edit) }
    }
}

@Composable
private fun DoneRecurringToggle(hidden: Boolean, count: Int, onClick: () -> Unit) {
    Row(Modifier.fillMaxWidth().padding(horizontal = 10.dp, vertical = 2.dp)) {
        Row(
            Modifier
                .clip(RoundedCornerShape(14.dp))
                .clickable(role = Role.Button, onClick = onClick)
                .padding(start = 8.dp, end = 10.dp, top = 5.dp, bottom = 5.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            val col = if (hidden) C.muted else C.faint
            GIcon(if (hidden) Ic.eye else Ic.eyeOff, tint = col, size = 14.dp)
            Text(
                if (hidden) "Show recurring ($count)" else "Hide recurring",
                fontSize = 12.sp,
                color = col,
            )
        }
    }
}

@Composable
private fun GoalRow(state: AppState, g: Goal, tag: Tag?, edit: (Goal) -> Unit) {
    Row(
        Modifier
            .fillMaxWidth()
            .heightIn(min = 48.dp)
            .clickable { edit(g) }
            .padding(start = 6.dp, end = 16.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        val repeat = g.kind == "repeat"
        Box(
            Modifier
                .size(44.dp)
                .clip(CircleShape)
                .clickable(role = Role.Checkbox, onClickLabel = if (repeat) "Add one" else "Done") {
                    if (repeat) state.addOne(g, true) else state.setDone(g, !g.done)
                },
            contentAlignment = Alignment.Center,
        ) {
            val on = g.done && !repeat
            Box(
                Modifier
                    .size(22.dp)
                    .clip(CircleShape)
                    .background(if (on) C.accent else C.bg)
                    .border(2.dp, if (on) C.accent else C.muted, CircleShape),
                contentAlignment = Alignment.Center,
            ) {
                if (repeat) GIcon(Ic.plus, tint = C.muted, size = 14.dp)
                else if (on) GIcon(Ic.check, tint = C.ink, size = 14.dp)
            }
        }
        Text(
            g.title,
            fontSize = 16.sp,
            color = if (g.done) C.faint else C.ink,
            textDecoration = if (g.done) TextDecoration.LineThrough else null,
            modifier = Modifier.weight(1f).padding(horizontal = 8.dp, vertical = 10.dp),
        )
        when (g.kind) {
            "daily" -> Meta("daily")
            "weekly" -> Meta("weekly")
            "repeat" -> if (g.count > 0) {
                Box(
                    Modifier.size(36.dp).clip(CircleShape).clickable(onClickLabel = "Remove one") { state.addOne(g, false) },
                    contentAlignment = Alignment.Center,
                ) { GIcon(Ic.minus, tint = C.faint, size = 16.dp) }
                Text("×${g.count}", fontSize = 13.sp, color = C.muted)
            }
        }
        if (tag != null) {
            Spacer(Modifier.width(8.dp))
            GoalFlag(tag, g.done)
        }
        Text("+${g.points}", fontSize = 13.sp, color = C.faint, modifier = Modifier.widthIn(min = 40.dp).padding(start = 12.dp), textAlign = androidx.compose.ui.text.style.TextAlign.End)
    }
}

@Composable
private fun Meta(text: String) {
    Text(text, fontSize = 13.sp, color = C.faint)
}

@Composable
private fun NoteCard(state: AppState, n: Note, open: () -> Unit) {
    val bg = C.note(n.color)
    Box(
        Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(8.dp))
            .background(bg)
            .then(if (n.color == "default" || n.color.isEmpty()) Modifier.border(1.dp, C.line, RoundedCornerShape(8.dp)) else Modifier)
            .clickable(onClick = open),
    ) {
        val hasImages = n.images.isNotEmpty()
        Column {
            if (hasImages) CardImages(state, n.images)
            if (!hasImages || n.title.isNotBlank() || n.body.isNotBlank()) {
                Column(
                    Modifier
                        .heightIn(min = if (hasImages) 0.dp else 64.dp)
                        .padding(horizontal = 16.dp, vertical = 12.dp)
                        .padding(end = if (n.pinned && !hasImages) 22.dp else 0.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    if (n.title.isNotBlank()) Text(n.title, fontSize = 16.sp, fontWeight = FontWeight.Medium)
                    if (n.body.isNotBlank()) Text(n.body, fontSize = 14.sp, lineHeight = 20.sp, maxLines = 15, overflow = TextOverflow.Ellipsis)
                }
            }
        }
        if (n.pinned) {
            if (hasImages) {
                Box(
                    Modifier.align(Alignment.TopEnd).padding(6.dp).size(28.dp).background(C.bg.copy(alpha = .85f), CircleShape),
                    contentAlignment = Alignment.Center,
                ) { GIcon(Ic.pinFilled, tint = C.ink, size = 16.dp) }
            } else {
                GIcon(Ic.pinFilled, tint = C.muted, size = 18.dp, modifier = Modifier.align(Alignment.TopEnd).padding(top = 12.dp, end = 16.dp))
            }
        }
    }
}

@Composable
fun Gap(h: Int) = Spacer(Modifier.height(h.dp))
