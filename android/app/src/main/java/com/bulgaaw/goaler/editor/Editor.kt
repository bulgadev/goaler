package com.bulgaaw.goaler.editor

import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.text.TextRange
import androidx.compose.ui.text.input.TextFieldValue
import com.bulgaaw.goaler.data.Block
import com.bulgaaw.goaler.data.Span

/** Inline formatting of one character. */
data class Style(
    val b: Boolean = false,
    val i: Boolean = false,
    val u: Boolean = false,
    val s: Boolean = false,
    val code: Boolean = false,
    val mark: Boolean = false,
    val href: String = "",
    val size: Int = 0,
    /** Hidden until the caret is in it (active recall). */
    val spoiler: Boolean = false,
) {
    fun has(a: Attr) = when (a) {
        Attr.B -> b
        Attr.I -> i
        Attr.U -> u
        Attr.S -> s
        Attr.Code -> code
        Attr.Spoiler -> spoiler
    }

    fun with(a: Attr, on: Boolean) = when (a) {
        Attr.B -> copy(b = on)
        Attr.I -> copy(i = on)
        Attr.U -> copy(u = on)
        Attr.S -> copy(s = on)
        Attr.Code -> copy(code = on)
        Attr.Spoiler -> copy(spoiler = on)
    }

    companion object {
        val None = Style()
    }
}

enum class Attr { B, I, U, S, Code, Spoiler }

val LIST_TYPES = setOf("bullet", "number")

/** Blocks without text: the cursor skips them. */
val ATOMIC_TYPES = setOf("hr", "image")

/**
 * Zero-width space kept at index 0 of every field. Soft keyboards report
 * nothing for backspace in an empty field or at its start; deleting this
 * character is how we see it (to merge with the block above).
 */
const val SENT = "​"

private var nextKey = 0L

class EBlock(
    type: String,
    indent: Int,
    text: String,
    styles: List<Style>,
    /** The wire block of an image, kept as it is. */
    val image: Block? = null,
) {
    val key = nextKey++
    var type by mutableStateOf(type)
    var indent by mutableIntStateOf(indent)
    var value by mutableStateOf(TextFieldValue(SENT + text, TextRange(1)))
    /** One entry per UTF-16 unit of [text]. */
    var styles by mutableStateOf(styles)
    val focus = FocusRequester()
    val atomic: Boolean get() = type in ATOMIC_TYPES
    val text: String get() = value.text.removePrefix(SENT)

    /** Cursor/selection in text coordinates (without the sentinel). */
    val sel: TextRange get() = TextRange(maxOf(value.selection.start - 1, 0), maxOf(value.selection.end - 1, 0))

    fun set(text: String, styles: List<Style>, cursor: Int) {
        this.styles = styles
        value = TextFieldValue(SENT + text, TextRange(cursor.coerceIn(0, text.length) + 1))
    }
}

/** Editor state for one note: title + blocks, all edits go through here. */
class Editor {
    val blocks = mutableStateListOf<EBlock>()
    var title by mutableStateOf("")
    /** Bumped on every content change; the saver watches it. */
    var rev by mutableIntStateOf(0)
        private set
    var focused by mutableStateOf<EBlock?>(null)
    /** Block + cursor to focus once it is composed. */
    var focusTarget by mutableStateOf<Pair<Long, Int>?>(null)
    /** Formatting for the next typed characters (set by the toolbar with no selection). */
    var typing by mutableStateOf<Style?>(null)
    /** Key of the image marked by a tap or a backspace after it; another backspace removes it. */
    var selected by mutableStateOf<Long?>(null)

    fun load(title: String, src: List<Block>) {
        this.title = title
        blocks.clear()
        for (b in src) blocks += when (b.type) {
            "hr" -> EBlock("hr", 0, "", emptyList())
            "image" -> EBlock("image", 0, "", emptyList(), b)
            else -> EBlock(b.type, b.indent, b.text, stylesFromSpans(b.text, b.spans, b.type))
        }
        endWithText()
        focused = null
        selected = null
        typing = null
    }

    /** There is always a line to type on after a rule or image. */
    private fun endWithText() {
        if (blocks.isEmpty() || blocks.last().atomic) blocks += EBlock("p", 0, "", emptyList())
    }

    /** The first block that can take the cursor. */
    fun firstText(): EBlock? = blocks.firstOrNull { !it.atomic }

    fun editTitle(t: String) {
        if (t == title) return
        title = t
        rev++
    }

    fun snapshot(): List<Block> = blocks.map { b ->
        if (b.type == "hr") Block(type = "hr") else b.image ?: Block(b.type, b.text, if (b.type in LIST_TYPES) b.indent else 0, spansFromStyles(b.styles))
    }

    private fun index(b: EBlock) = blocks.indexOfFirst { it.key == b.key }

    private fun changed() {
        clampIndents()
        selected = null
        rev++
    }

    /**
     * Same rule as the server: a list item nests at most one level below the
     * block before it (0 after a non-list block), so nothing jumps on reload.
     */
    private fun clampIndents() {
        var prev: EBlock? = null
        for (b in blocks) {
            val limit = if (prev != null && prev.type in LIST_TYPES) prev.indent + 1 else 0
            val n = if (b.type in LIST_TYPES) b.indent.coerceIn(0, minOf(limit, 8)) else 0
            if (n != b.indent) b.indent = n
            prev = b
        }
    }

    // ---- typing ----

    fun onValue(b: EBlock, v: TextFieldValue) {
        if (!v.text.startsWith(SENT)) {
            // The sentinel went: backspace at the start of the block.
            if (v.text == b.text) {
                backspaceAtStart(b)
                return
            }
            onValue(b, v.copy(text = SENT + v.text, selection = TextRange(v.selection.start + 1, v.selection.end + 1)))
            return
        }
        val fixed = if (v.selection.min < 1) v.copy(selection = TextRange(maxOf(v.selection.start, 1), maxOf(v.selection.end, 1))) else v
        val old = b.text
        val new = fixed.text.substring(1)
        if (old == new) {
            if (fixed.selection != b.value.selection) {
                typing = null
                selected = null
            }
            b.value = fixed
            return
        }
        // Diff: common prefix and suffix; the middle was replaced.
        var p = 0
        val maxP = minOf(old.length, new.length)
        while (p < maxP && old[p] == new[p]) p++
        var s = 0
        while (s < minOf(old.length, new.length) - p && old[old.length - 1 - s] == new[new.length - 1 - s]) s++
        val inserted = new.substring(p, new.length - s)
        val st = b.styles
        val ins = insertStyle(st, p, old.length - s)
        val styles = st.subList(0, p) + List(inserted.length) { ins } + st.subList(old.length - s, old.length)

        if ('\n' in inserted && b.type != "code") {
            enter(b, new, styles, fixed.selection.start - 1)
            return
        }
        if (b.type == "code" && inserted == "\n" && p == old.length && old.endsWith("\n")) {
            // Enter on an empty last line leaves the code block.
            b.set(old.dropLast(1), st.dropLast(1), old.length - 1)
            insertAfter(b, EBlock("p", 0, "", emptyList()), 0)
            changed()
            return
        }
        b.value = fixed
        b.styles = styles
        if (inserted.endsWith(" ") && b.type == "p") shortcut(b, p + inserted.length)
        if (inserted.endsWith("`") && b.type == "p" && new == "```") {
            b.type = "code"
            b.set("", emptyList(), 0)
        }
        changed()
    }

    /** Style for inserted text: the toolbar's pending style, else the previous character's. */
    private fun insertStyle(st: List<Style>, at: Int, after: Int): Style {
        typing?.let { return it }
        val prev = if (at > 0) st[at - 1] else if (after < st.size) st[after] else Style.None
        // Typing right after a link doesn't extend it.
        val next = if (after < st.size) st[after] else null
        return if (prev.href.isNotEmpty() && next?.href != prev.href) prev.copy(href = "") else prev
    }

    /** Markdown shortcuts at the start of a paragraph: "# ", "- ", "1. ", "> ". */
    private fun shortcut(b: EBlock, cursor: Int) {
        val head = b.text.substring(0, cursor)
        val type = when (head) {
            "# " -> "h1"
            "## " -> "h2"
            "### " -> "h3"
            "- ", "* " -> "bullet"
            "1. " -> "number"
            "> " -> "quote"
            else -> return
        }
        b.type = type
        b.indent = 0
        b.set(b.text.substring(cursor), b.styles.subList(cursor, b.styles.size), 0)
    }

    /** Text with newline(s) typed or pasted: split into blocks. */
    private fun enter(b: EBlock, text: String, styles: List<Style>, cursor: Int) {
        // Enter in an empty list item or quote leaves it.
        if (text == "\n" && b.type in LIST_TYPES + "quote") {
            if (b.type in LIST_TYPES && b.indent > 0) b.indent-- else { b.type = "p"; b.indent = 0 }
            b.set("", emptyList(), 0)
            changed()
            return
        }
        val parts = mutableListOf<Pair<String, List<Style>>>()
        var start = 0
        for (k in text.indices) if (text[k] == '\n') {
            parts += text.substring(start, k) to styles.subList(start, k)
            start = k + 1
        }
        parts += text.substring(start) to styles.subList(start, text.length)

        // Which part holds the cursor, and where in it.
        var rest = cursor
        var target = 0
        for ((k, part) in parts.withIndex()) {
            if (rest <= part.first.length) { target = k; break }
            rest -= part.first.length + 1
        }

        val nextType = when (b.type) {
            "bullet", "number", "quote" -> b.type
            else -> "p"
        }
        val (firstText, firstStyles) = parts[0]
        if (b.type == "p" && firstText == "---") {
            b.type = "hr"
            b.set("", emptyList(), 0)
        } else {
            b.set(firstText, firstStyles, firstText.length)
        }
        var at = index(b)
        var focusKey = b.key
        for ((k, part) in parts.withIndex()) {
            if (k == 0) continue
            // A heading's text moved down by Enter stays a heading only if it had text before.
            val type = if (k == parts.lastIndex && firstText.isEmpty() && b.type.startsWith("h")) b.type else nextType
            val nb = EBlock(type, if (type in LIST_TYPES) b.indent else 0, part.first, part.second)
            blocks.add(++at, nb)
            if (k == target) focusKey = nb.key
        }
        if (b.type.startsWith("h") && firstText.isEmpty() && parts.size > 1) b.type = "p"
        focusTarget = focusKey to rest.coerceAtLeast(0)
        endWithText()
        typing = null
        changed()
    }

    private fun insertAfter(b: EBlock, nb: EBlock, cursor: Int) {
        blocks.add(index(b) + 1, nb)
        focusTarget = nb.key to cursor
    }

    /** Backspace with the cursor at the very start of [b]. */
    private fun backspaceAtStart(b: EBlock) {
        b.value = TextFieldValue(SENT + b.text, TextRange(1))
        when {
            b.type in LIST_TYPES && b.indent > 0 -> b.indent--
            b.type != "p" -> { b.type = "p"; b.indent = 0 }
            else -> {
                val i = index(b)
                if (i <= 0) return
                val prev = blocks[i - 1]
                if (prev.type == "image" && selected != prev.key) {
                    selected = prev.key
                    return
                }
                if (prev.atomic) {
                    blocks.removeAt(i - 1)
                } else {
                    val at = prev.text.length
                    prev.set(prev.text + b.text, prev.styles + b.styles, at)
                    blocks.removeAt(i)
                    focusTarget = prev.key to at
                }
            }
        }
        typing = null
        changed()
    }

    // ---- images ----

    /** The cursor as a block key and offset, for [insertImage] later. */
    fun cursor(): Pair<Long, Int>? = focused?.let { it.key to it.sel.max }

    /** Puts an image at [at] (the end of the note if that is gone), on its own between paragraphs. */
    fun insertImage(at: Pair<Long, Int>?, image: Block) {
        val nb = EBlock("image", 0, "", emptyList(), image)
        val b = at?.let { blocks.firstOrNull { x -> x.key == at.first && !x.atomic } } ?: blocks.last()
        val o = if (b.key == at?.first) at.second.coerceIn(0, b.text.length) else b.text.length
        val i = index(b)
        val after = if (o == 0) {
            blocks.add(i, nb)
            b
        } else {
            val type = when {
                b.type in LIST_TYPES || b.type == "quote" -> b.type
                b.type == "code" && o < b.text.length -> "code"
                else -> "p"
            }
            val tail = EBlock(type, if (type in LIST_TYPES) b.indent else 0, b.text.substring(o), b.styles.subList(o, b.styles.size).toList())
            b.set(b.text.substring(0, o), b.styles.subList(0, o).toList(), o)
            blocks.add(i + 1, nb)
            blocks.add(i + 2, tail)
            tail
        }
        focusTarget = after.key to 0
        typing = null
        changed()
    }

    fun removeImage(b: EBlock) {
        if (b.type != "image" || !blocks.remove(b)) return
        endWithText()
        changed()
    }

    // ---- toolbar ----

    fun attrActive(a: Attr): Boolean {
        val b = focused ?: return false
        val sel = b.sel
        if (sel.collapsed) return (typing ?: b.styles.getOrNull(sel.start - 1) ?: Style.None).has(a)
        return (sel.min until sel.max).all { b.styles.getOrNull(it)?.has(a) == true }
    }

    fun toggle(a: Attr) {
        val b = focused ?: return
        if (b.type == "code" || b.type == "hr") return
        val sel = b.sel
        if (sel.collapsed) {
            val cur = typing ?: b.styles.getOrNull(sel.start - 1) ?: Style.None
            typing = cur.with(a, !cur.has(a))
            return
        }
        val on = !attrActive(a)
        b.styles = b.styles.mapIndexed { k, st -> if (k in sel.min until sel.max) st.with(a, on) else st }
        changed()
    }

    fun toggleType(t: String) {
        val b = focused ?: return
        if (b.type == "hr") return
        val next = if (b.type == t) "p" else t
        if (next == "code") {
            // Code has no inline formatting.
            b.styles = List(b.text.length) { Style.None }
        }
        b.type = next
        if (next !in LIST_TYPES) b.indent = 0
        changed()
    }

    fun indent(delta: Int) {
        val b = focused ?: return
        if (b.type !in LIST_TYPES) return
        val i = index(b)
        val prev = blocks.getOrNull(i - 1)
        val max = if (prev != null && prev.type in LIST_TYPES) prev.indent + 1 else 0
        val n = (b.indent + delta).coerceIn(0, minOf(max, 8))
        if (n != b.indent) { b.indent = n; changed() }
    }

    /** Ordinal shown for a numbered item. */
    fun number(i: Int): Int {
        val b = blocks[i]
        var n = 1
        var k = i - 1
        while (k >= 0) {
            val o = blocks[k]
            if (o.type !in LIST_TYPES || o.indent < b.indent) break
            if (o.indent == b.indent) {
                if (o.type != "number") break
                n++
            }
            k--
        }
        return n
    }
}

fun stylesFromSpans(text: String, spans: List<Span>, type: String): List<Style> {
    val out = MutableList(text.length) { Style.None }
    if (type == "code") return out
    for (sp in spans) {
        val a = sp.start.coerceIn(0, text.length)
        val z = sp.end.coerceIn(0, text.length)
        for (k in a until z) {
            val o = out[k]
            out[k] = Style(
                b = o.b || sp.b, i = o.i || sp.i, u = o.u || sp.u, s = o.s || sp.s,
                code = o.code || sp.code, mark = o.mark || sp.mark,
                href = sp.href.ifEmpty { o.href }, size = if (sp.size > 0) sp.size else o.size,
                spoiler = o.spoiler || sp.spoiler,
            )
        }
    }
    return out
}

fun spansFromStyles(styles: List<Style>): List<Span> {
    val out = mutableListOf<Span>()
    var k = 0
    while (k < styles.size) {
        val st = styles[k]
        var e = k + 1
        while (e < styles.size && styles[e] == st) e++
        if (st != Style.None) out += Span(k, e, st.b, st.i, st.u, st.s, st.code, st.mark, st.href, st.size, st.spoiler)
        k = e
    }
    return out
}
