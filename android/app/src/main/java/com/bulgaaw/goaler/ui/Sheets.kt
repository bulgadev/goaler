package com.bulgaaw.goaler.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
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
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardCapitalization
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.bulgaaw.goaler.data.AppState
import com.bulgaaw.goaler.data.Goal
import com.bulgaaw.goaler.data.newTagColor
import kotlinx.coroutines.launch

private val kinds = listOf("once" to "Once", "daily" to "Daily", "weekly" to "Weekly", "repeat" to "Repeat")

/** Create (goal == null) or edit a goal: the web's goal popup as a bottom sheet. */
@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
fun GoalSheet(state: AppState, goal: Goal?, close: () -> Unit) {
    val sheet = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    val scope = rememberCoroutineScope()
    var title by rememberSaveable { mutableStateOf(goal?.title ?: "") }
    var kind by rememberSaveable { mutableStateOf(goal?.kind ?: "once") }
    var points by rememberSaveable { mutableStateOf((goal?.points ?: 10).toString()) }
    // The picked flag: an existing one, or a new name created on save (like the web popup).
    var tagId by rememberSaveable { mutableStateOf(goal?.tagId) }
    var newTag by rememberSaveable { mutableStateOf<String?>(null) }
    var flagMenu by rememberSaveable { mutableStateOf(false) }
    val tags = state.today.collectAsState().value?.tags.orEmpty()
    val picked = tags.firstOrNull { it.id == tagId }
    var busy by remember { mutableStateOf(false) }
    val focus = remember { FocusRequester() }
    LaunchedEffect(Unit) { if (goal == null) focus.requestFocus() }

    fun dismiss() = scope.launch { sheet.hide() }.invokeOnCompletion { close() }
    fun save() {
        if (busy || title.isBlank()) return
        busy = true
        scope.launch {
            val flag = newTag?.let { name ->
                state.createTag(name)?.id ?: run { busy = false; return@launch }
            } ?: picked?.id
            val ok = state.saveGoal(goal?.id, title.trim(), kind, points.toIntOrNull()?.coerceIn(0, 10000) ?: 10, flag)
            busy = false
            if (ok) dismiss()
        }
    }

    ModalBottomSheet(
        onDismissRequest = close,
        sheetState = sheet,
        containerColor = C.bg,
        shape = RoundedCornerShape(topStart = 16.dp, topEnd = 16.dp),
        dragHandle = null,
    ) {
        Column(
            Modifier.fillMaxWidth().navigationBarsPadding().imePadding().padding(start = 20.dp, end = 12.dp, top = 20.dp, bottom = 8.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            Bare(
                title, { title = it }, "Goal",
                style = TextStyle(fontSize = 22.sp, fontWeight = FontWeight.Medium, color = C.ink),
                singleLine = true,
                keyboard = KeyboardOptions(capitalization = KeyboardCapitalization.Sentences, imeAction = ImeAction.Done),
                actions = KeyboardActions(onDone = { save() }),
                modifier = Modifier.fillMaxWidth().padding(end = 8.dp).focusRequester(focus),
            )
            FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                for ((k, label) in kinds) Chip(label, kind == k) { kind = k }
            }
            Row(
                Modifier
                    .border(1.dp, C.line, RoundedCornerShape(8.dp))
                    .heightIn(min = 44.dp)
                    .padding(horizontal = 12.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                GIcon(Ic.star, tint = C.accent, size = 20.dp)
                Spacer(Modifier.width(8.dp))
                BasicTextField(
                    points,
                    { v -> points = v.filter(Char::isDigit).take(5) },
                    singleLine = true,
                    textStyle = TextStyle(fontSize = 16.sp, color = C.ink),
                    cursorBrush = SolidColor(C.ink),
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number, imeAction = ImeAction.Done),
                    keyboardActions = KeyboardActions(onDone = { save() }),
                    modifier = Modifier.width(64.dp),
                )
            }
            Column {
                FlagMenu(
                    flagMenu,
                    tags,
                    picked?.id,
                    newTag,
                    pick = { t -> tagId = t?.id; newTag = null; flagMenu = false },
                    create = { name -> newTag = name; tagId = null; flagMenu = false },
                )
                Row(verticalAlignment = Alignment.CenterVertically, modifier = Modifier.padding(top = if (flagMenu) 8.dp else 0.dp)) {
                    if (goal != null) {
                        IconBtn(Ic.trash, "Delete", {
                            scope.launch { if (state.deleteGoal(goal.id)) dismiss() }
                        })
                    }
                    FlagToggle(
                        newTag ?: picked?.name,
                        if (newTag != null) newTagColor(tags) else picked?.color,
                        flagMenu,
                    ) { flagMenu = !flagMenu }
                    Spacer(Modifier.weight(1f))
                    TextBtn("Save", ::save, enabled = !busy && title.isNotBlank())
                }
            }
        }
    }
}

@Composable
fun Chip(label: String, selected: Boolean, onClick: () -> Unit) {
    Box(
        Modifier
            .clip(RoundedCornerShape(8.dp))
            .background(if (selected) Color(0xFFFEEFC3) else C.bg)
            .border(1.dp, if (selected) Color(0xFFFEEFC3) else C.line, RoundedCornerShape(8.dp))
            .clickable(role = Role.RadioButton, onClick = onClick)
            .heightIn(min = 40.dp)
            .padding(horizontal = 16.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(label, fontSize = 15.sp, color = if (selected) C.ink else C.muted)
    }
}

/** One text field and a button. onDone(null) = cancelled. */
@Composable
fun NameDialog(placeholder: String, initial: String, action: String, onDone: (String?) -> Unit) {
    var name by rememberSaveable { mutableStateOf(initial) }
    val focus = remember { FocusRequester() }
    LaunchedEffect(Unit) { focus.requestFocus() }
    AlertDialog(
        onDismissRequest = { onDone(null) },
        containerColor = C.bg,
        shape = RoundedCornerShape(16.dp),
        text = {
            Input(
                name, { name = it }, placeholder,
                keyboard = KeyboardOptions(capitalization = KeyboardCapitalization.Sentences, imeAction = ImeAction.Done),
                actions = KeyboardActions(onDone = { if (name.isNotBlank()) onDone(name.trim()) }),
                modifier = Modifier.fillMaxWidth().focusRequester(focus),
            )
        },
        confirmButton = { TextBtn(action, { onDone(name.trim()) }, enabled = name.isNotBlank()) },
        dismissButton = { TextBtn("Cancel", { onDone(null) }, color = C.muted) },
    )
}

/** Yes/no question for destructive or conflicting actions. */
@Composable
fun ConfirmDialog(text: String, yes: String, no: String = "Cancel", danger: Boolean = false, onResult: (Boolean?) -> Unit) {
    AlertDialog(
        onDismissRequest = { onResult(null) },
        containerColor = C.bg,
        shape = RoundedCornerShape(16.dp),
        text = { Text(text, fontSize = 16.sp, color = C.ink) },
        confirmButton = { TextBtn(yes, { onResult(true) }, color = if (danger) C.danger else C.ink) },
        dismissButton = { TextBtn(no, { onResult(false) }, color = C.muted) },
    )
}

@Composable
fun Swatches(selected: String, onPick: (String) -> Unit) {
    Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceBetween) {
        for ((name, color) in C.notes) {
            val on = name == selected
            Box(
                Modifier
                    .size(32.dp)
                    .clip(androidx.compose.foundation.shape.CircleShape)
                    .background(color)
                    .border(if (on) 2.dp else 1.dp, if (on) C.ink else C.line, androidx.compose.foundation.shape.CircleShape)
                    .clickable(role = Role.RadioButton, onClickLabel = name) { onPick(name) },
            )
        }
    }
}
