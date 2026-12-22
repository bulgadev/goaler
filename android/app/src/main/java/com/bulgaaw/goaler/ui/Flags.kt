package com.bulgaaw.goaler.ui

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.core.tween
import androidx.compose.animation.expandVertically
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.shrinkVertically
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.focus.onFocusChanged
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardCapitalization
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.bulgaaw.goaler.data.AppState
import com.bulgaaw.goaler.data.Tag
import com.bulgaaw.goaler.data.cleanTagName
import com.bulgaaw.goaler.data.nextTagColor
import kotlinx.coroutines.launch

private const val MAX_TAG_NAME = 40

/** Above the goal list: tap a flag to hide or show its goals; the pencil edits flags. */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun FlagBar(tags: List<Tag>, toggle: (Tag) -> Unit, edit: () -> Unit) {
    FlowRow(
        Modifier.widthIn(max = 600.dp).fillMaxWidth(),
        horizontalArrangement = Arrangement.spacedBy(2.dp),
        itemVerticalAlignment = Alignment.CenterVertically,
    ) {
        for (t in tags) {
            Row(
                Modifier
                    .heightIn(min = 34.dp)
                    .clip(RoundedCornerShape(17.dp))
                    .clickable(role = Role.Switch, onClickLabel = if (t.hidden) "Show" else "Hide") { toggle(t) }
                    .padding(start = 8.dp, end = 10.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(5.dp),
            ) {
                GIcon(if (t.hidden) Ic.flag else Ic.flagFilled, tint = C.flag(t.color), size = 14.dp)
                Text(t.name, fontSize = 13.sp, color = if (t.hidden) C.faint else C.muted, maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
        }
        Box(
            Modifier
                .size(34.dp)
                .clip(CircleShape)
                .clickable(role = Role.Button, onClickLabel = "Edit flags", onClick = edit),
            contentAlignment = Alignment.Center,
        ) { GIcon(Ic.edit, tint = C.faint, size = 15.dp) }
    }
}

/** The small flag at the end of a goal row. */
@Composable
fun GoalFlag(tag: Tag, done: Boolean) {
    Box(Modifier.size(22.dp).alpha(if (done) 0.45f else 1f), contentAlignment = Alignment.Center) {
        GIcon(Ic.flagFilled, tint = C.flag(tag.color), size = 15.dp)
    }
}

/** The goal sheet's flag button: the picked flag in color with its name, or a bare outline. */
@Composable
fun FlagToggle(name: String?, color: String?, open: Boolean, onClick: () -> Unit) {
    Row(
        Modifier
            .heightIn(min = 44.dp)
            .widthIn(min = 44.dp)
            .clip(RoundedCornerShape(22.dp))
            .clickable(role = Role.Button, onClickLabel = "Flag", onClick = onClick)
            .padding(start = 12.dp, end = if (name != null) 14.dp else 12.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        if (name != null && color != null) {
            GIcon(Ic.flagFilled, tint = C.flag(color), size = 20.dp)
            Text(name, fontSize = 14.sp, color = C.muted, maxLines = 1, overflow = TextOverflow.Ellipsis, modifier = Modifier.widthIn(max = 160.dp))
        } else {
            GIcon(Ic.flag, tint = if (open) C.ink else C.muted, size = 20.dp)
        }
    }
}

/**
 * Keep's "Label note" menu inside the goal sheet: type to filter or to offer
 * a new flag, tap a row to pick it (tap the picked one again to clear).
 */
@Composable
fun FlagMenu(
    visible: Boolean,
    tags: List<Tag>,
    pickedId: Long?,
    pickedNew: String?,
    pick: (Tag?) -> Unit,
    create: (String) -> Unit,
) {
    AnimatedVisibility(
        visible,
        enter = fadeIn(tween(140)) + expandVertically(tween(160)),
        exit = fadeOut(tween(100)) + shrinkVertically(tween(120)),
    ) {
        var find by remember { mutableStateOf("") }
        val focus = remember { FocusRequester() }
        LaunchedEffect(Unit) { focus.requestFocus() }
        val q = find.trim()
        val lq = q.lowercase()
        val shown = if (lq.isEmpty()) tags else tags.filter { it.name.lowercase().contains(lq) }
        val exact = tags.any { it.name.equals(q, ignoreCase = true) }
        Column(Modifier.fillMaxWidth()) {
            HorizontalDivider(color = C.line)
            Bare(
                find, { find = it.take(MAX_TAG_NAME) }, "Flag name",
                style = TextStyle(fontSize = 16.sp, color = C.ink),
                singleLine = true,
                keyboard = KeyboardOptions(capitalization = KeyboardCapitalization.Sentences, imeAction = ImeAction.Done),
                actions = KeyboardActions(onDone = {
                    when {
                        q.isEmpty() -> Unit
                        exact -> pick(tags.first { it.name.equals(q, ignoreCase = true) })
                        else -> create(cleanTagName(q))
                    }
                }),
                modifier = Modifier.fillMaxWidth().padding(start = 2.dp, end = 8.dp, top = 12.dp, bottom = 8.dp).focusRequester(focus),
            )
            Column(Modifier.heightIn(max = 220.dp).verticalScroll(rememberScrollState())) {
                for (t in shown) {
                    val on = pickedNew == null && t.id == pickedId
                    FlagOption(
                        { GIcon(Ic.flagFilled, tint = C.flag(t.color), size = 16.dp) },
                        t.name,
                        on,
                    ) { pick(if (on) null else t) }
                }
                if (q.isNotEmpty() && !exact) {
                    FlagOption({ GIcon(Ic.plus, tint = C.muted, size = 16.dp) }, "Create \"$q\"", false, muted = true) {
                        create(cleanTagName(q))
                    }
                }
            }
            HorizontalDivider(color = C.line)
        }
    }
}

@Composable
private fun FlagOption(icon: @Composable () -> Unit, label: String, selected: Boolean, muted: Boolean = false, onClick: () -> Unit) {
    Row(
        Modifier
            .fillMaxWidth()
            .heightIn(min = 44.dp)
            .clip(RoundedCornerShape(8.dp))
            .clickable(role = Role.RadioButton, onClick = onClick)
            .padding(horizontal = 4.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(14.dp),
    ) {
        icon()
        Text(
            label,
            fontSize = 15.sp,
            color = if (muted) C.muted else C.ink,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f),
        )
        if (selected) GIcon(Ic.check, tint = C.ink, size = 16.dp) else Spacer(Modifier.size(16.dp))
    }
}

/** Edits flags: tap a flag to change its color, rename in place, trash to delete. Saves as you go. */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun FlagsSheet(state: AppState, tags: List<Tag>, close: () -> Unit) {
    val sheet = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    val scope = rememberCoroutineScope()
    var newName by remember { mutableStateOf("") }
    val latestNew by rememberUpdatedState(newName)

    fun addNew() {
        val name = cleanTagName(newName)
        if (name.isEmpty()) return
        newName = ""
        state.scope.launch { state.createTag(name) }
    }
    // A new flag typed but not entered is still created when the sheet closes.
    DisposableEffect(Unit) {
        onDispose {
            val name = cleanTagName(latestNew)
            if (name.isNotEmpty()) state.scope.launch { state.createTag(name) }
        }
    }
    fun dismiss() = scope.launch { sheet.hide() }.invokeOnCompletion { close() }

    ModalBottomSheet(
        onDismissRequest = close,
        sheetState = sheet,
        containerColor = C.bg,
        shape = RoundedCornerShape(topStart = 16.dp, topEnd = 16.dp),
        dragHandle = null,
    ) {
        Column(
            Modifier.fillMaxWidth().navigationBarsPadding().imePadding().padding(start = 12.dp, end = 12.dp, top = 12.dp, bottom = 8.dp),
        ) {
            Column(Modifier.heightIn(max = 420.dp).verticalScroll(rememberScrollState())) {
                for (t in tags) {
                    androidx.compose.runtime.key(t.id) { TagRow(state, t) }
                }
                Row(Modifier.fillMaxWidth().heightIn(min = 52.dp), verticalAlignment = Alignment.CenterVertically) {
                    Box(Modifier.size(44.dp), contentAlignment = Alignment.Center) { GIcon(Ic.plus, tint = C.muted, size = 20.dp) }
                    Bare(
                        newName, { newName = it.take(MAX_TAG_NAME) }, "New flag",
                        style = TextStyle(fontSize = 16.sp, color = C.ink),
                        singleLine = true,
                        keyboard = KeyboardOptions(capitalization = KeyboardCapitalization.Sentences, imeAction = ImeAction.Done),
                        actions = KeyboardActions(onDone = { addNew() }),
                        modifier = Modifier.weight(1f).padding(start = 8.dp, end = 52.dp),
                    )
                }
            }
            Row(verticalAlignment = Alignment.CenterVertically) {
                Spacer(Modifier.weight(1f))
                TextBtn("Done", { dismiss() })
            }
        }
    }
}

@Composable
private fun TagRow(state: AppState, t: Tag) {
    var name by remember { mutableStateOf(t.name) }
    var deleted by remember { mutableStateOf(false) }
    val latest by rememberUpdatedState(name)
    val tag by rememberUpdatedState(t)
    val scope = rememberCoroutineScope()

    fun commit() {
        if (deleted) return
        val clean = cleanTagName(latest)
        if (clean.isNotEmpty() && clean != tag.name) state.updateTag(tag, name = clean)
    }
    DisposableEffect(Unit) { onDispose { commit() } }

    Row(Modifier.fillMaxWidth().heightIn(min = 52.dp), verticalAlignment = Alignment.CenterVertically) {
        Box(
            Modifier
                .size(44.dp)
                .clip(CircleShape)
                .clickable(role = Role.Button, onClickLabel = "Change color") { state.updateTag(t, color = nextTagColor(t.color)) },
            contentAlignment = Alignment.Center,
        ) { GIcon(Ic.flagFilled, tint = C.flag(t.color), size = 20.dp) }
        Bare(
            name, { name = it.take(MAX_TAG_NAME) }, "Flag name",
            style = TextStyle(fontSize = 16.sp, color = C.ink),
            singleLine = true,
            keyboard = KeyboardOptions(capitalization = KeyboardCapitalization.Sentences, imeAction = ImeAction.Done),
            actions = KeyboardActions(onDone = { commit() }),
            modifier = Modifier
                .weight(1f)
                .padding(horizontal = 8.dp)
                .onFocusChanged { if (!it.isFocused) commit() },
        )
        IconBtn(Ic.trash, "Delete", {
            deleted = true
            scope.launch { if (!state.deleteTag(t.id)) deleted = false }
        })
    }
}
