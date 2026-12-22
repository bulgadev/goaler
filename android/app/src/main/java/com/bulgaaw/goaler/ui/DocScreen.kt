package com.bulgaaw.goaler.ui

import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.PickVisualMediaRequest
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.foundation.border
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshotFlow
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.focus.onFocusChanged
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.TextRange
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardCapitalization
import androidx.compose.ui.text.input.OffsetMapping
import androidx.compose.ui.text.input.TransformedText
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.bulgaaw.goaler.data.ApiException
import com.bulgaaw.goaler.data.AppState
import com.bulgaaw.goaler.data.Block
import com.bulgaaw.goaler.data.Doc
import com.bulgaaw.goaler.data.Draft
import com.bulgaaw.goaler.data.NoteImage
import com.bulgaaw.goaler.data.block
import com.bulgaaw.goaler.data.isOffline
import com.bulgaaw.goaler.editor.Attr
import com.bulgaaw.goaler.editor.EBlock
import com.bulgaaw.goaler.editor.Editor
import com.bulgaaw.goaler.editor.LIST_TYPES
import com.bulgaaw.goaler.editor.Style
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Job
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.withContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.drop
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.withLock

/**
 * Saves a note in the background, 800 ms after the last edit, always over the
 * version this copy is based on (409 = changed elsewhere). Every save first
 * writes a draft file, removed once the server has the text, so edits survive
 * crashes, sign-outs and lost connections.
 */
class DocSaver(private val state: AppState, private val id: Long, private val editor: Editor) {
    var status by mutableStateOf("")
    /** The server copy after a 409, until the user picks a version. */
    var conflict by mutableStateOf<Doc?>(null)
    /** The note was deleted elsewhere (404); the text is still in the draft. */
    var gone by mutableStateOf(false)
    private var base: Long? = null
    private var sent: Pair<String, List<Block>>? = null
    private var timer: Job? = null
    private var closed = false
    private val drafts get() = state.drafts

    /** Content now in the editor is version [base]; [fromDraft] = not on the server yet. */
    fun loaded(base: Long?, fromDraft: Boolean) {
        this.base = base
        sent = if (fromDraft) null else snapshot()
    }

    private fun snapshot() = editor.title.trim() to editor.snapshot()

    fun edited() {
        if (closed) return
        timer?.cancel()
        timer = state.scope.launch {
            delay(800)
            save()
        }
    }

    /** Leaving the screen: one last save in the app scope, no retries after it. */
    fun close() {
        if (closed) return
        closed = true
        timer?.cancel()
        state.scope.launch { save() }
    }

    fun keepMine() {
        val theirs = conflict ?: return
        base = theirs.version
        sent = null
        conflict = null
        state.scope.launch { save() }
    }

    fun useTheirs() {
        val theirs = conflict ?: return
        editor.load(theirs.title, theirs.blocks)
        loaded(theirs.version, fromDraft = false)
        conflict = null
        status = ""
        state.scope.launch {
            state.docLock(id).withLock {
                state.storeDoc(theirs)
                drafts.delete(draftName)
            }
        }
    }

    /** Not cancellable: a request the server may already have applied must update [base]. */
    suspend fun save() = withContext(NonCancellable) { state.docLock(id).withLock { saveLocked() } }

    /** Holds off pending saves (while a delete runs) without closing the saver. */
    fun pause() { timer?.cancel() }

    private suspend fun saveLocked() {
        val b = base ?: return // not loaded yet: never save an empty editor over the note
        if (conflict != null || gone) return
        val snap = snapshot()
        if (snap == sent) return
        status = "Saving…"
        try {
            drafts.write(draftName, Draft.serializer(), Draft(snap.first, snap.second, b))
            val d = state.api.saveDoc(id, snap.first, snap.second, b)
            base = d.version
            sent = snap
            state.storeDoc(d.copy(title = snap.first))
            val now = snapshot()
            if (now == snap) {
                drafts.delete(draftName)
                status = "Saved"
            } else {
                drafts.write(draftName, Draft.serializer(), Draft(now.first, now.second, d.version))
                status = ""
            }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            when {
                e is ApiException && e.status == 409 -> {
                    conflict = state.api.conflictDoc(e)
                    status = ""
                }
                e is ApiException && e.status == 404 -> {
                    gone = true
                    status = ""
                }
                state.sessionRejected(e) -> status = "Not saved"
                e.isOffline() || (e is ApiException && (e.status >= 500 || e.status == 429)) -> {
                    status = if (e.isOffline()) "Offline" else "Not saved"
                    if (!closed) retry()
                }
                else -> {
                    // 400/413: retrying the same text can't help.
                    status = "Not saved"
                    state.messages.tryEmit(e.message ?: "Something went wrong.")
                }
            }
        }
    }

    private fun retry() {
        timer?.cancel()
        timer = state.scope.launch {
            delay(15_000)
            save()
        }
    }

    fun stop() {
        closed = true
        timer?.cancel()
    }

    private val draftName = "doc-$id.json"
}

@Composable
fun DocScreen(state: AppState, nav: Nav, id: Long, fresh: Boolean) {
    val editor = remember(id) { Editor() }
    val saver = remember(id) { DocSaver(state, id, editor) }
    var ready by remember { mutableStateOf(false) }
    var confirmDelete by remember { mutableStateOf(false) }
    val titleFocus = remember { FocusRequester() }
    val scope = rememberCoroutineScope()
    val clipboard = LocalClipboardManager.current
    var uploading by remember { mutableIntStateOf(0) }
    var openImage by remember { mutableStateOf<String?>(null) }
    // Where the picked images go: the cursor when the picker opened.
    var imageAt by remember { mutableStateOf<Pair<Long, Int>?>(null) }
    val picker = rememberLauncherForActivityResult(ActivityResultContracts.PickMultipleVisualMedia()) { uris ->
        if (uris.isEmpty()) return@rememberLauncherForActivityResult
        uploading++
        state.addDocImages(id, uris) { uploading-- }
    }

    LaunchedEffect(id) {
        // Unsent draft > cached copy > server. Waits for any save still running for this note.
        val (draft, cached) = state.docLock(id).withLock {
            state.drafts.read("doc-$id.json", Draft.serializer()) to state.cachedDoc(id)
        }
        if (draft != null) {
            editor.load(draft.title, draft.blocks)
            saver.loaded(draft.base ?: cached?.version, fromDraft = true)
            ready = true
        } else if (cached != null) {
            editor.load(cached.title, cached.blocks)
            saver.loaded(cached.version, fromDraft = false)
            ready = true
        }
        val loadedRev = editor.rev
        // Listen before the network round trip so early typing is saved too.
        launch { snapshotFlow { editor.rev }.drop(1).collect { saver.edited() } }
        if (draft != null && draft.base != null) {
            saver.edited()
        } else {
            val d = state.call(quiet = cached != null || draft != null) { doc(id) }
            when {
                d == null && !ready -> { nav.back(); return@LaunchedEffect }
                d == null -> {}
                draft != null -> { saver.loaded(d.version, fromDraft = true); saver.edited() }
                cached == null || (d.version != cached.version && editor.rev == loadedRev) -> {
                    // Fresh server copy, unless someone is already typing over the cached one.
                    editor.load(d.title, d.blocks)
                    saver.loaded(d.version, fromDraft = false)
                    state.storeDoc(d)
                }
            }
            ready = true
        }
        if (fresh) titleFocus.requestFocus()
    }
    DisposableEffect(id) {
        state.openDocs += id
        val sink = { img: NoteImage ->
            editor.insertImage(imageAt, img.block())
            imageAt = editor.focusTarget // the next one goes after it
        }
        state.imageSinks[id] = sink
        onDispose {
            if (state.imageSinks[id] === sink) state.imageSinks -= id
            saver.close()
            state.openDocs -= id
        }
    }

    fun leave() {
        nav.back()
    }
    BackHandler { leave() }

    Column(Modifier.fillMaxSize().statusBarsPadding().navigationBarsPadding().imePadding()) {
        Row(Modifier.fillMaxWidth().padding(4.dp), verticalAlignment = Alignment.CenterVertically) {
            IconBtn(Ic.back, "Back", ::leave)
            Spacer(Modifier.weight(1f))
            Text(if (uploading > 0) "Uploading…" else saver.status, fontSize = 13.sp, color = C.faint, modifier = Modifier.padding(end = 8.dp))
            IconBtn(Ic.copy, "Copy as Markdown", {
                scope.launch { state.call { docMarkdown(id) }?.let { clipboard.setText(AnnotatedString(it)) } }
            })
            IconBtn(Ic.trash, "Delete", { confirmDelete = true })
        }
        if (!ready) {
            Spacer(Modifier.weight(1f))
        } else {
            Column(
                Modifier
                    .weight(1f)
                    .fillMaxWidth()
                    .verticalScroll(rememberScrollState())
                    .padding(horizontal = 20.dp),
            ) {
                BasicTextField(
                    value = editor.title,
                    onValueChange = { v ->
                        editor.editTitle(v.replace("\n", ""))
                        // Enter (hardware keys too) moves on to the body.
                        if ('\n' in v) editor.firstText()?.let { editor.focusTarget = it.key to 0 }
                    },
                    textStyle = TextStyle(fontSize = 28.sp, lineHeight = 36.sp, fontWeight = FontWeight.Bold, color = C.ink),
                    cursorBrush = SolidColor(C.ink),
                    keyboardOptions = KeyboardOptions(capitalization = KeyboardCapitalization.Sentences, imeAction = ImeAction.Next),
                    keyboardActions = KeyboardActions(onNext = { editor.firstText()?.let { editor.focusTarget = it.key to 0 } }),
                    modifier = Modifier.fillMaxWidth().padding(top = 8.dp, bottom = 12.dp).focusRequester(titleFocus),
                    decorationBox = { inner ->
                        Box {
                            if (editor.title.isEmpty()) Text("Title", fontSize = 28.sp, lineHeight = 36.sp, fontWeight = FontWeight.Bold, color = C.faint)
                            inner()
                        }
                    },
                )
                editor.blocks.forEachIndexed { i, b ->
                    androidx.compose.runtime.key(b.key) { BlockView(state, editor, b, i) { openImage = it } }
                }
                // Tapping below the last block puts the cursor at its end.
                Box(
                    Modifier
                        .fillMaxWidth()
                        .heightIn(min = 240.dp)
                        .clickable(interactionSource = remember { MutableInteractionSource() }, indication = null) {
                            editor.blocks.lastOrNull()?.let { editor.focusTarget = it.key to it.text.length }
                        },
                )
            }
            if (editor.focused != null) Toolbar(editor) {
                imageAt = editor.cursor()
                picker.launch(PickVisualMediaRequest(ActivityResultContracts.PickVisualMedia.ImageOnly))
            }
        }
    }

    openImage?.let { ImageViewer(state, it) { openImage = null } }
    val locked by state.locked.collectAsState()
    if (saver.conflict != null && !locked) {
        AlertDialog(
            onDismissRequest = {},
            containerColor = C.bg,
            shape = RoundedCornerShape(16.dp),
            text = { Text("This note changed somewhere else.", fontSize = 16.sp) },
            confirmButton = { TextBtn("Keep mine", saver::keepMine) },
            dismissButton = { TextBtn("Use theirs", saver::useTheirs, color = C.muted) },
        )
    }
    if (saver.gone && !locked) {
        AlertDialog(
            onDismissRequest = {},
            containerColor = C.bg,
            shape = RoundedCornerShape(16.dp),
            text = { Text("This note was deleted somewhere else.", fontSize = 16.sp) },
            confirmButton = {
                TextBtn("Keep a copy", {
                    scope.launch {
                        val folder = state.tree.value?.docs?.find { it.id == id }?.folderId
                        val copy = state.createDoc(folder, editor.title.trim(), editor.snapshot()) ?: return@launch
                        saver.stop()
                        state.forgetDoc(id)
                        nav.replace(Screen.Doc(copy.id, fresh = false))
                    }
                })
            },
            dismissButton = {
                TextBtn("Discard", {
                    saver.stop()
                    state.scope.launch { state.forgetDoc(id) }
                    nav.back()
                }, color = C.muted)
            },
        )
    }
    if (confirmDelete) {
        ConfirmDialog("Delete this note?", "Delete", danger = true) { yes ->
            confirmDelete = false
            if (yes == true) scope.launch {
                saver.pause()
                if (state.deleteDoc(id)) {
                    saver.stop()
                    nav.back()
                } else {
                    saver.edited() // still here: keep saving
                }
            }
        }
    }
}

private fun blockStyle(type: String): TextStyle = when (type) {
    "h1" -> TextStyle(fontSize = 26.sp, lineHeight = 34.sp, fontWeight = FontWeight.Bold, color = C.ink)
    "h2" -> TextStyle(fontSize = 21.sp, lineHeight = 29.sp, fontWeight = FontWeight.SemiBold, color = C.ink)
    "h3" -> TextStyle(fontSize = 18.sp, lineHeight = 26.sp, fontWeight = FontWeight.SemiBold, color = C.ink)
    "quote" -> TextStyle(fontSize = 16.sp, lineHeight = 24.sp, color = C.muted)
    "code" -> TextStyle(fontSize = 14.sp, lineHeight = 21.sp, fontFamily = FontFamily.Monospace, color = C.ink)
    else -> TextStyle(fontSize = 16.sp, lineHeight = 24.sp, color = C.ink)
}

private fun spanStyle(st: Style): SpanStyle {
    val deco = listOfNotNull(
        TextDecoration.Underline.takeIf { st.u || st.href.isNotEmpty() },
        TextDecoration.LineThrough.takeIf { st.s },
    )
    return SpanStyle(
        fontWeight = if (st.b) FontWeight.Bold else null,
        fontStyle = if (st.i) FontStyle.Italic else null,
        textDecoration = if (deco.isEmpty()) null else TextDecoration.combine(deco),
        fontFamily = if (st.code) FontFamily.Monospace else null,
        background = when {
            st.mark -> C.mark
            st.code -> C.hover
            else -> androidx.compose.ui.graphics.Color.Unspecified
        },
        color = if (st.href.isNotEmpty()) C.link else androidx.compose.ui.graphics.Color.Unspecified,
        fontSize = if (st.size in 8..72) st.size.sp else androidx.compose.ui.unit.TextUnit.Unspecified,
    )
}

/**
 * Draws inline formatting over the plain field text (offsets shift by the
 * sentinel). A spoiler is a flat grey bar unless [sel], the focused field's
 * selection in style offsets, touches it.
 */
private class Formatting(private val styles: List<Style>, private val sel: TextRange?) : VisualTransformation {
    override fun filter(text: AnnotatedString): TransformedText {
        val b = AnnotatedString.Builder(text)
        var k = 0
        while (k < styles.size) {
            val st = styles[k]
            var e = k + 1
            while (e < styles.size && styles[e] == st) e++
            if (st != Style.None && e + 1 <= text.length) b.addStyle(spanStyle(st), k + 1, e + 1)
            k = e
        }
        // Added last so a hidden spoiler's colours win over links, marks and code.
        k = 0
        while (k < styles.size) {
            if (!styles[k].spoiler) {
                k++
                continue
            }
            var e = k + 1
            while (e < styles.size && styles[e].spoiler) e++
            val shown = sel != null && sel.min <= e && sel.max >= k
            val style = if (shown) SpanStyle(background = C.hover)
            else SpanStyle(color = androidx.compose.ui.graphics.Color.Transparent, background = C.spoiler)
            if (e + 1 <= text.length) b.addStyle(style, k + 1, e + 1)
            k = e
        }
        return TransformedText(b.toAnnotatedString(), OffsetMapping.Identity)
    }

    override fun equals(other: Any?) = other is Formatting && other.styles == styles && other.sel == sel
    override fun hashCode() = 31 * styles.hashCode() + sel.hashCode()
}

@Composable
private fun BlockView(state: AppState, editor: Editor, b: EBlock, index: Int, openImage: (String) -> Unit) {
    if (b.type == "hr") {
        Box(Modifier.fillMaxWidth().height(28.dp), contentAlignment = Alignment.Center) {
            HorizontalDivider(color = C.line)
        }
        return
    }
    val image = b.image
    if (image != null) {
        val selected = editor.selected == b.key
        DocImage(
            state, image, selected,
            onClick = { if (selected) openImage(image.imageId) else editor.selected = b.key },
            onRemove = { editor.removeImage(b) },
        )
        return
    }
    LaunchedEffect(editor.focusTarget) {
        val t = editor.focusTarget ?: return@LaunchedEffect
        if (t.first != b.key) return@LaunchedEffect
        b.value = b.value.copy(selection = TextRange(t.second.coerceIn(0, b.text.length) + 1))
        b.focus.requestFocus()
        editor.focusTarget = null
    }
    val list = b.type in LIST_TYPES
    val top = when (b.type) {
        "h1" -> 14.dp
        "h2" -> 12.dp
        "h3" -> 8.dp
        "code", "quote" -> 6.dp
        else -> 2.dp
    }
    Row(
        Modifier
            .fillMaxWidth()
            .padding(top = top, bottom = if (b.type == "code" || b.type == "quote") 6.dp else 2.dp)
            .padding(start = if (list) (24 * b.indent).dp else 0.dp),
    ) {
        when (b.type) {
            "bullet" -> Box(Modifier.width(22.dp).height(with(LocalDensity.current) { 24.sp.toDp() }), contentAlignment = Alignment.CenterStart) {
                val dot = Modifier.padding(start = 6.dp).size(6.dp).clip(CircleShape)
                Box(if (b.indent % 2 == 0) dot.background(C.ink) else dot.border(1.5.dp, C.ink, CircleShape))
            }
            "number" -> Text("${editor.number(index)}.", fontSize = 16.sp, lineHeight = 24.sp, color = C.ink, modifier = Modifier.widthIn(min = 22.dp).padding(end = 4.dp))
            "quote" -> Box(Modifier.width(3.dp).height(24.dp).background(C.line))
        }
        if (b.type == "quote") Spacer(Modifier.width(12.dp))
        val fieldMod = Modifier
            .weight(1f)
            .focusRequester(b.focus)
            .onFocusChanged { f ->
                if (f.isFocused) editor.focused = b
                else if (editor.focused?.key == b.key) editor.focused = null
            }
            .then(
                if (b.type == "code") Modifier.clip(RoundedCornerShape(6.dp)).background(C.hover).padding(12.dp)
                else Modifier,
            )
        BasicTextField(
            value = b.value,
            onValueChange = { editor.onValue(b, it) },
            textStyle = blockStyle(b.type),
            cursorBrush = SolidColor(C.ink),
            visualTransformation = Formatting(b.styles, b.sel.takeIf { editor.focused?.key == b.key }),
            keyboardOptions = KeyboardOptions(
                capitalization = if (b.type == "code") KeyboardCapitalization.None else KeyboardCapitalization.Sentences,
                autoCorrectEnabled = b.type != "code",
            ),
            modifier = fieldMod,
        )
    }
}

@Composable
private fun Toolbar(editor: Editor, addImage: () -> Unit) {
    val b = editor.focused ?: return
    Column {
        HorizontalDivider(color = C.line)
        Row(
            Modifier.fillMaxWidth().background(C.bg).horizontalScroll(rememberScrollState()).padding(horizontal = 4.dp, vertical = 4.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            val inline = b.type != "code"
            TB("B", editor.attrActive(Attr.B), inline, weight = FontWeight.Bold) { editor.toggle(Attr.B) }
            TB("I", editor.attrActive(Attr.I), inline, italic = true) { editor.toggle(Attr.I) }
            TB("U", editor.attrActive(Attr.U), inline, deco = TextDecoration.Underline) { editor.toggle(Attr.U) }
            TB("S", editor.attrActive(Attr.S), inline, deco = TextDecoration.LineThrough) { editor.toggle(Attr.S) }
            TB("H1", b.type == "h1", true, weight = FontWeight.Bold) { editor.toggleType("h1") }
            TB("H2", b.type == "h2", true, weight = FontWeight.Bold) { editor.toggleType("h2") }
            TI(Ic.listUl, "Bulleted list", b.type == "bullet") { editor.toggleType("bullet") }
            TI(Ic.listOl, "Numbered list", b.type == "number") { editor.toggleType("number") }
            if (b.type in LIST_TYPES) {
                TI(Ic.outdent, "Outdent", false) { editor.indent(-1) }
                TI(Ic.indent, "Indent", false) { editor.indent(1) }
            }
            TI(Ic.quote, "Quote", b.type == "quote") { editor.toggleType("quote") }
            TI(Ic.code, "Code", b.type == "code") { editor.toggleType("code") }
            if (inline) TI(Ic.eyeOff, "Spoiler", editor.attrActive(Attr.Spoiler)) { editor.toggle(Attr.Spoiler) }
            TI(Ic.image, "Add image", false, addImage)
        }
    }
}

@Composable
private fun TB(
    label: String,
    on: Boolean,
    enabled: Boolean,
    weight: FontWeight = FontWeight.Medium,
    italic: Boolean = false,
    deco: TextDecoration? = null,
    onClick: () -> Unit,
) {
    Box(
        Modifier
            .size(44.dp)
            .clip(RoundedCornerShape(8.dp))
            .background(if (on) C.hover else C.bg)
            .clickable(enabled = enabled, role = Role.Button, onClick = onClick),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            label,
            fontSize = 17.sp,
            fontWeight = weight,
            fontStyle = if (italic) FontStyle.Italic else null,
            textDecoration = deco,
            color = when {
                !enabled -> C.line
                on -> C.ink
                else -> C.muted
            },
        )
    }
}

@Composable
private fun TI(icon: androidx.compose.ui.graphics.vector.ImageVector, label: String, on: Boolean, onClick: () -> Unit) {
    Box(
        Modifier
            .size(44.dp)
            .clip(RoundedCornerShape(8.dp))
            .background(if (on) C.hover else C.bg)
            .clickable(role = Role.Button, onClickLabel = label, onClick = onClick),
        contentAlignment = Alignment.Center,
    ) {
        GIcon(icon, tint = if (on) C.ink else C.muted, size = 22.dp)
    }
}
