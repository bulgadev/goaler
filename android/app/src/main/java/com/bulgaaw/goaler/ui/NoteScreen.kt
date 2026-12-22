package com.bulgaaw.goaler.ui

import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.PickVisualMediaRequest
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.animation.animateColorAsState
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardCapitalization
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.bulgaaw.goaler.data.AppState
import com.bulgaaw.goaler.data.MAX_NOTE_IMAGES
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Job
import kotlinx.coroutines.joinAll
import kotlinx.coroutines.launch

/** Full-screen sticky note, like Keep. Saved when leaving; empty = deleted. */
@Composable
fun NoteScreen(state: AppState, nav: Nav, id: Long?) {
    val existing = remember(id) { id?.let { i -> state.today.value?.notes?.firstOrNull { it.id == i } } }
    var title by rememberSaveable { mutableStateOf(existing?.title ?: "") }
    var body by rememberSaveable { mutableStateOf(existing?.body ?: "") }
    var color by rememberSaveable { mutableStateOf(existing?.color ?: "default") }
    var pinned by rememberSaveable { mutableStateOf(existing?.pinned ?: false) }
    var images by rememberSaveable(stateSaver = NoteImagesSaver) { mutableStateOf(existing?.images ?: emptyList()) }
    val uploads = remember { mutableStateListOf<Job>() }
    var open by remember { mutableStateOf<String?>(null) }
    var busy by remember { mutableStateOf(false) }
    var confirmDelete by remember { mutableStateOf(false) }
    val bodyFocus = remember { FocusRequester() }
    LaunchedEffect(Unit) { if (id == null) bodyFocus.requestFocus() }

    val picker = rememberLauncherForActivityResult(ActivityResultContracts.PickMultipleVisualMedia(MAX_NOTE_IMAGES)) { uris ->
        val room = MAX_NOTE_IMAGES - images.size - uploads.size
        if (uris.size > room) state.messages.tryEmit("A note can hold up to $MAX_NOTE_IMAGES images.")
        for (uri in uris.take(maxOf(room, 0))) {
            val job = state.scope.launch(start = CoroutineStart.LAZY) {
                state.uploadImage(uri)?.let { images = images + it }
            }
            uploads += job
            job.invokeOnCompletion { uploads -= job }
            job.start()
        }
    }

    fun changed() = existing == null && (title.isNotBlank() || body.isNotBlank() || images.isNotEmpty()) ||
        existing != null && (existing.images.map { it.id } != images.map { it.id } || existing.title != title || existing.body != body || existing.color != color || existing.pinned != pinned)

    fun leave() {
        if (busy) return
        if (!changed() && uploads.isEmpty()) { nav.back(); return }
        busy = true
        state.scope.launch {
            uploads.toList().joinAll()
            // On failure the note stays open (a message says why) so nothing is lost.
            if (state.saveNote(id, title.trim(), body.trimEnd(), color, pinned, images)) nav.back()
            busy = false
        }
    }

    BackHandler { leave() }
    val bg by animateColorAsState(C.note(color), label = "note")

    Column(Modifier.fillMaxSize().background(bg).statusBarsPadding().navigationBarsPadding().imePadding()) {
        Row(Modifier.fillMaxWidth().padding(horizontal = 4.dp, vertical = 4.dp), verticalAlignment = Alignment.CenterVertically) {
            IconBtn(Ic.back, "Back", ::leave)
            Spacer(Modifier.weight(1f))
            IconBtn(Ic.image, "Add image", { picker.launch(PickVisualMediaRequest(ActivityResultContracts.PickVisualMedia.ImageOnly)) }, enabled = !busy)
            IconBtn(if (pinned) Ic.pinFilled else Ic.pin, if (pinned) "Unpin" else "Pin", { pinned = !pinned }, tint = if (pinned) C.ink else C.muted)
            if (existing != null) IconBtn(Ic.trash, "Delete", { confirmDelete = true })
        }
        Column(
            Modifier.weight(1f).fillMaxWidth().verticalScroll(rememberScrollState()).padding(horizontal = 20.dp),
        ) {
            NoteImages(state, images, uploads.size, { open = it.id }) { images = images - it }
            Bare(
                title, { title = it }, "Title",
                style = TextStyle(fontSize = 22.sp, fontWeight = FontWeight.Medium, color = C.ink, lineHeight = 30.sp),
                keyboard = KeyboardOptions(capitalization = KeyboardCapitalization.Sentences),
                modifier = Modifier.fillMaxWidth().padding(vertical = 8.dp),
            )
            Bare(
                body, { body = it }, "Note",
                style = TextStyle(fontSize = 17.sp, color = C.ink, lineHeight = 26.sp),
                keyboard = KeyboardOptions(capitalization = KeyboardCapitalization.Sentences),
                modifier = Modifier.fillMaxWidth().padding(vertical = 8.dp).focusRequester(bodyFocus),
            )
            Spacer(Modifier.height(120.dp))
        }
        Column(Modifier.padding(horizontal = 16.dp, vertical = 12.dp)) {
            Swatches(color) { color = it }
        }
    }

    open?.let { ImageViewer(state, it) { open = null } }
    if (confirmDelete) {
        ConfirmDialog("Delete this note?", "Delete", danger = true) { yes ->
            confirmDelete = false
            if (yes == true && id != null) state.scope.launch { if (state.deleteNote(id)) nav.back() }
        }
    }
}
