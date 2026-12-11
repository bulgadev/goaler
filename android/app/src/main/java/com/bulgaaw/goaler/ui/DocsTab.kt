package com.bulgaaw.goaler.ui

import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.DropdownMenu
import androidx.compose.ui.unit.DpOffset
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Text
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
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
import androidx.compose.ui.draw.rotate
import androidx.compose.ui.hapticfeedback.HapticFeedbackType
import androidx.compose.ui.platform.LocalHapticFeedback
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.bulgaaw.goaler.data.AppState
import com.bulgaaw.goaler.data.DocSummary
import com.bulgaaw.goaler.data.DocTree
import com.bulgaaw.goaler.data.Folder
import kotlinx.coroutines.launch

private sealed interface Row {
    val depth: Int
    data class F(val f: Folder, override val depth: Int, val open: Boolean) : Row
    data class D(val d: DocSummary, override val depth: Int) : Row
}

/** Folders first (by name, as the server sends them), then notes by last edit. */
private fun flatten(t: DocTree, open: Set<Long>): List<Row> {
    val ids = t.folders.map { it.id }.toSet()
    val kids = t.folders.groupBy { f -> f.parentId?.takeIf { it in ids } }
    val docs = t.docs.groupBy { d -> d.folderId?.takeIf { it in ids } }
    val out = mutableListOf<Row>()
    fun walk(parent: Long?, depth: Int) {
        for (f in kids[parent].orEmpty()) {
            val isOpen = f.id in open
            out += Row.F(f, depth, isOpen)
            if (isOpen) walk(f.id, depth + 1)
        }
        for (d in docs[parent].orEmpty()) out += Row.D(d, depth)
    }
    walk(null, 0)
    return out
}

/** f and every folder under it. */
private fun subtree(t: DocTree, id: Long): Set<Long> {
    val out = mutableSetOf(id)
    var grew = true
    while (grew) {
        grew = false
        for (f in t.folders) if (f.parentId in out && out.add(f.id)) grew = true
    }
    return out
}

private sealed interface Action {
    data class Rename(val f: Folder) : Action
    data class NewFolder(val parent: Folder) : Action
    data class MoveFolder(val f: Folder) : Action
    data class MoveDoc(val d: DocSummary) : Action
    data class DeleteFolder(val f: Folder) : Action
    data class DeleteDoc(val d: DocSummary) : Action
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun DocsTab(state: AppState, nav: Nav) {
    val tree by state.tree.collectAsState()
    var open by rememberSaveable { mutableStateOf(listOf<Long>()) }
    var action by remember { mutableStateOf<Action?>(null) }
    var refreshing by remember { mutableStateOf(false) }
    val scope = rememberCoroutineScope()
    val t = tree ?: DocTree()
    val rows = remember(t, open) { flatten(t, open.toSet()) }

    PullToRefreshBox(
        isRefreshing = refreshing,
        onRefresh = { scope.launch { refreshing = true; state.refreshDocs(); refreshing = false } },
        modifier = Modifier.fillMaxSize(),
    ) {
        LazyColumn(Modifier.fillMaxSize(), contentPadding = PaddingValues(bottom = 120.dp)) {
            items(rows, key = { if (it is Row.F) "f${it.f.id}" else "d${(it as Row.D).d.id}" }) { r ->
                when (r) {
                    is Row.F -> FolderRow(
                        r,
                        toggle = { open = if (r.open) open - r.f.id else open + r.f.id },
                        newNote = {
                            scope.launch {
                                state.createDoc(r.f.id)?.let {
                                    if (!r.open) open = open + r.f.id
                                    nav.go(Screen.Doc(it.id, fresh = true))
                                }
                            }
                        },
                        act = { action = it },
                    )
                    is Row.D -> DocRow(r, open = { nav.go(Screen.Doc(r.d.id)) }, act = { action = it })
                }
                HorizontalDivider(color = C.line)
            }
        }
    }

    when (val a = action) {
        null -> {}
        is Action.Rename -> NameDialog("Folder", a.f.name, "Rename") { name ->
            action = null
            if (name != null && name != a.f.name) scope.launch { state.renameFolder(a.f.id, name) }
        }
        is Action.NewFolder -> NameDialog("Folder", "", "Create") { name ->
            action = null
            if (name != null) scope.launch { if (state.createFolder(name, a.parent.id) && a.parent.id !in open) open = open + a.parent.id }
        }
        is Action.MoveFolder -> MoveDialog(t, exclude = subtree(t, a.f.id), current = a.f.parentId) { dest ->
            action = null
            if (dest != null) scope.launch { state.moveFolder(a.f.id, dest.id) }
        }
        is Action.MoveDoc -> MoveDialog(t, exclude = emptySet(), current = a.d.folderId) { dest ->
            action = null
            if (dest != null) scope.launch { state.moveDoc(a.d.id, dest.id) }
        }
        is Action.DeleteFolder -> ConfirmDialog("Delete \"${a.f.name}\"? Its notes move up a level.", "Delete", danger = true) { yes ->
            action = null
            if (yes == true) scope.launch { state.deleteFolder(a.f.id) }
        }
        is Action.DeleteDoc -> ConfirmDialog("Delete \"${a.d.title.ifBlank { "Untitled" }}\"?", "Delete", danger = true) { yes ->
            action = null
            if (yes == true) scope.launch { state.deleteDoc(a.d.id) }
        }
    }
}

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun FolderRow(r: Row.F, toggle: () -> Unit, newNote: () -> Unit, act: (Action) -> Unit) {
    var menu by remember { mutableStateOf(false) }
    val haptic = LocalHapticFeedback.current
    val turn by animateFloatAsState(if (r.open) 90f else 0f, label = "chevron")
    Box {
        Row(
            Modifier
                .fillMaxWidth()
                .combinedClickable(onClick = toggle, onLongClick = { haptic.performHapticFeedback(HapticFeedbackType.LongPress); menu = true })
                .heightIn(min = 52.dp)
                .padding(start = (8 + 20 * r.depth).dp, end = 16.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            GIcon(Ic.chevron, tint = C.faint, size = 18.dp, modifier = Modifier.rotate(turn))
            Spacer(Modifier.width(6.dp))
            GIcon(Ic.folder, size = 20.dp)
            Spacer(Modifier.width(12.dp))
            Text(r.f.name, fontSize = 16.sp, maxLines = 1, overflow = TextOverflow.Ellipsis, modifier = Modifier.weight(1f))
        }
        RowMenu(menu, { menu = false }, Modifier.align(Alignment.TopEnd)) {
            item("New note") { newNote() }
            item("New folder") { act(Action.NewFolder(r.f)) }
            item("Rename") { act(Action.Rename(r.f)) }
            item("Move") { act(Action.MoveFolder(r.f)) }
            item("Delete", danger = true) { act(Action.DeleteFolder(r.f)) }
        }
    }
}

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun DocRow(r: Row.D, open: () -> Unit, act: (Action) -> Unit) {
    var menu by remember { mutableStateOf(false) }
    val haptic = LocalHapticFeedback.current
    Box {
        Column(
            Modifier
                .fillMaxWidth()
                .combinedClickable(onClick = open, onLongClick = { haptic.performHapticFeedback(HapticFeedbackType.LongPress); menu = true })
                .heightIn(min = 52.dp)
                .padding(start = (16 + 20 * r.depth).dp, end = 16.dp, top = 12.dp, bottom = 12.dp),
            verticalArrangement = Arrangement.spacedBy(2.dp),
        ) {
            Text(
                r.d.title.ifBlank { "Untitled" },
                fontSize = 16.sp,
                fontWeight = FontWeight.Medium,
                color = if (r.d.title.isBlank()) C.faint else C.ink,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            if (r.d.snippet.isNotBlank()) {
                Text(r.d.snippet, fontSize = 14.sp, color = C.muted, maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
        }
        RowMenu(menu, { menu = false }, Modifier.align(Alignment.TopEnd)) {
            item("Move") { act(Action.MoveDoc(r.d)) }
            item("Delete", danger = true) { act(Action.DeleteDoc(r.d)) }
        }
    }
}

private class MenuScope(val close: () -> Unit) {
    val entries = mutableListOf<Triple<String, Boolean, () -> Unit>>()
    fun item(label: String, danger: Boolean = false, onClick: () -> Unit) { entries += Triple(label, danger, onClick) }
}

@Composable
private fun RowMenu(expanded: Boolean, close: () -> Unit, modifier: Modifier, build: MenuScope.() -> Unit) {
    val scope = MenuScope(close).apply(build)
    Box(modifier) {
        DropdownMenu(
            expanded = expanded,
            onDismissRequest = close,
            offset = DpOffset((-16).dp, 0.dp),
            containerColor = C.bg,
            shape = RoundedCornerShape(12.dp),
        ) {
            for ((label, danger, onClick) in scope.entries) {
                DropdownMenuItem(
                    text = { Text(label, fontSize = 15.sp, color = if (danger) C.danger else C.ink) },
                    onClick = { close(); onClick() },
                )
            }
        }
    }
}

/** Pick a destination folder; "Notes" is the top level. onPick(null) = cancelled. */
@Composable
private fun MoveDialog(t: DocTree, exclude: Set<Long>, current: Long?, onPick: (Dest?) -> Unit) {
    val all = remember(t) { flatten(t, t.folders.map { it.id }.toSet()).filterIsInstance<Row.F>() }
    AlertDialog(
        onDismissRequest = { onPick(null) },
        containerColor = C.bg,
        shape = RoundedCornerShape(16.dp),
        confirmButton = { TextBtn("Cancel", { onPick(null) }, color = C.muted) },
        text = {
            LazyColumn(Modifier.heightIn(max = 420.dp)) {
                item { DestRow("Notes", 0, current == null) { onPick(Dest(null)) } }
                items(all.filter { it.f.id !in exclude }, key = { it.f.id }) { r ->
                    DestRow(r.f.name, r.depth + 1, current == r.f.id) { onPick(Dest(r.f.id)) }
                }
            }
        },
    )
}

private class Dest(val id: Long?)

@Composable
private fun DestRow(name: String, depth: Int, current: Boolean, onClick: () -> Unit) {
    Row(
        Modifier
            .fillMaxWidth()
            .clickable(enabled = !current, onClick = onClick)
            .then(if (current) Modifier.background(C.hover) else Modifier)
            .heightIn(min = 48.dp)
            .padding(start = (8 + 20 * depth).dp, end = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        GIcon(Ic.folder, size = 20.dp, tint = if (current) C.faint else C.muted)
        Spacer(Modifier.width(12.dp))
        Text(name, fontSize = 16.sp, color = if (current) C.faint else C.ink, maxLines = 1, overflow = TextOverflow.Ellipsis)
    }
}
