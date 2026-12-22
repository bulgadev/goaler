package com.bulgaaw.goaler.editor

import androidx.compose.ui.text.TextRange
import androidx.compose.ui.text.input.TextFieldValue
import com.bulgaaw.goaler.data.Block
import com.bulgaaw.goaler.data.Span
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class EditorTest {
    private fun ed(vararg blocks: Block) = Editor().apply { load("T", blocks.toList()) }

    /** Simulates the IME: the field now holds [text] with the cursor at [cursor]. */
    private fun Editor.type(i: Int, text: String, cursor: Int = text.length) {
        val b = blocks[i]
        focused = b
        onValue(b, TextFieldValue(SENT + text, TextRange(cursor + 1)))
    }

    private fun Editor.backspaceAtStart(i: Int) {
        val b = blocks[i]
        onValue(b, TextFieldValue(b.text, TextRange(0)))
    }

    private fun Editor.shape() = snapshot().map { "${it.type}${if (it.indent > 0) it.indent else ""}:${it.text}" }

    @Test fun typingInheritsPreviousStyle() {
        val e = ed(Block("p", "ab", spans = listOf(Span(0, 2, b = true))))
        e.type(0, "abc")
        assertEquals(listOf(Span(0, 3, b = true)), e.snapshot()[0].spans)
    }

    @Test fun spoilerSurvivesLoadAndToggles() {
        val spans = listOf(Span(4, 9, spoiler = true), Span(9, 13, b = true, spoiler = true))
        val e = ed(Block("p", "Ans Paris bold", spans = spans))
        assertEquals(spans, e.snapshot()[0].spans)
        e.focused = e.blocks[0]
        e.blocks[0].value = TextFieldValue(SENT + "Ans Paris bold", TextRange(1, 4))
        e.toggle(Attr.Spoiler)
        assertEquals(listOf(Span(0, 9, spoiler = true), Span(9, 13, b = true, spoiler = true)), e.snapshot()[0].spans)
    }

    @Test fun typingAfterLinkDoesNotExtendIt() {
        val e = ed(Block("p", "go", spans = listOf(Span(0, 2, href = "https://x.y"))))
        e.type(0, "go!")
        assertEquals(listOf(Span(0, 2, href = "https://x.y")), e.snapshot()[0].spans)
    }

    @Test fun enterSplitsAndKeepsStyles() {
        val e = ed(Block("p", "hello world", spans = listOf(Span(6, 11, i = true))))
        e.type(0, "hello\n world", cursor = 6)
        assertEquals(listOf("p:hello", "p: world"), e.shape())
        assertEquals(listOf(Span(1, 6, i = true)), e.snapshot()[1].spans)
        assertEquals(e.blocks[1].key to 0, e.focusTarget)
    }

    @Test fun listContinuesAndEmptyItemLeaves() {
        val e = ed(Block("bullet", "a"))
        e.type(0, "a\n")
        assertEquals(listOf("bullet:a", "bullet:"), e.shape())
        e.type(1, "\n")
        assertEquals(listOf("bullet:a", "p:"), e.shape())
    }

    @Test fun enterInNestedEmptyItemOutdents() {
        val e = ed(Block("bullet", "a"), Block("bullet", "", indent = 1))
        e.type(1, "\n")
        assertEquals(listOf("bullet:a", "bullet:"), e.shape())
    }

    @Test fun headingEnterGivesParagraph() {
        val e = ed(Block("h1", "Title"))
        e.type(0, "Title\n")
        assertEquals(listOf("h1:Title", "p:"), e.shape())
    }

    @Test fun enterAtStartOfHeadingKeepsHeadingBelow() {
        val e = ed(Block("h2", "Title"))
        e.type(0, "\nTitle", cursor = 1)
        assertEquals(listOf("p:", "h2:Title"), e.shape())
    }

    @Test fun pasteManyLines() {
        val e = ed(Block("p", ""))
        e.type(0, "one\ntwo\nthree")
        assertEquals(listOf("p:one", "p:two", "p:three"), e.shape())
        assertEquals(e.blocks[2].key to 5, e.focusTarget)
    }

    @Test fun codeKeepsNewlinesAndDoubleEnterLeaves() {
        val e = ed(Block("code", "x"))
        e.type(0, "x\n")
        assertEquals(listOf("code:x\n"), e.shape())
        e.type(0, "x\n\n")
        assertEquals(listOf("code:x", "p:"), e.shape())
    }

    @Test fun backspaceAtStartMergesAndUnformats() {
        val e = ed(Block("p", "ab", spans = listOf(Span(0, 1, b = true))), Block("p", "cd", spans = listOf(Span(1, 2, u = true))))
        e.backspaceAtStart(1)
        assertEquals(listOf("p:abcd"), e.shape())
        assertEquals(listOf(Span(0, 1, b = true), Span(3, 4, u = true)), e.snapshot()[0].spans)
        assertEquals(e.blocks[0].key to 2, e.focusTarget)

        val l = ed(Block("p", "x"), Block("bullet", "y", indent = 1))
        l.backspaceAtStart(1)
        assertEquals(listOf("p:x", "bullet:y"), l.shape())
        l.backspaceAtStart(1)
        assertEquals(listOf("p:x", "p:y"), l.shape())
        l.backspaceAtStart(1)
        assertEquals(listOf("p:xy"), l.shape())
    }

    @Test fun backspaceAfterRuleRemovesIt() {
        val e = ed(Block("p", "a"), Block("hr"), Block("p", "b"))
        e.backspaceAtStart(2)
        assertEquals(listOf("p:a", "p:b"), e.shape())
    }

    @Test fun markdownShortcuts() {
        for ((typed, type) in listOf("# " to "h1", "## " to "h2", "- " to "bullet", "1. " to "number", "> " to "quote")) {
            val e = ed(Block("p", ""))
            e.type(0, typed)
            assertEquals(listOf("$type:"), e.shape())
        }
        val c = ed(Block("p", ""))
        c.type(0, "```")
        assertEquals(listOf("code:"), c.shape())
        val hr = ed(Block("p", ""))
        hr.type(0, "---\n")
        assertEquals(listOf("hr:", "p:"), hr.shape())
    }

    @Test fun toggleBoldOnSelectionAndTypingStyle() {
        val e = ed(Block("p", "hello"))
        val b = e.blocks[0]
        e.focused = b
        b.value = b.value.copy(selection = TextRange(2, 4)) // "el"
        e.toggle(Attr.B)
        assertEquals(listOf(Span(1, 3, b = true)), e.snapshot()[0].spans)
        e.toggle(Attr.B)
        assertEquals(emptyList<Span>(), e.snapshot()[0].spans)

        b.value = b.value.copy(selection = TextRange(6))
        e.toggle(Attr.I)
        e.type(0, "hello!")
        assertEquals(listOf(Span(5, 6, i = true)), e.snapshot()[0].spans)
    }

    @Test fun selectionChangeClearsTypingStyle() {
        val e = ed(Block("p", "ab"))
        val b = e.blocks[0]
        e.focused = b
        e.toggle(Attr.B)
        e.onValue(b, b.value.copy(selection = TextRange(2)))
        assertNull(e.typing)
    }

    @Test fun cursorNeverBeforeSentinel() {
        val e = ed(Block("p", "ab"))
        val b = e.blocks[0]
        e.onValue(b, b.value.copy(selection = TextRange(0, 2)))
        assertEquals(TextRange(1, 2), b.value.selection)
    }

    @Test fun numbering() {
        val e = ed(
            Block("number", "a"), Block("number", "b"), Block("bullet", "x", indent = 1),
            Block("number", "c"), Block("p", "break"), Block("number", "d"),
        )
        assertEquals(listOf(1, 2, 3, 1), listOf(0, 1, 3, 5).map { e.number(it) })
    }

    @Test fun spansRoundTripUtf16() {
        val text = "ação 😀 ok"
        val spans = listOf(Span(5, 7, b = true), Span(6, 10, i = true, href = "https://a.b"))
        val st = stylesFromSpans(text, spans, "p")
        assertEquals(
            listOf(Span(5, 6, b = true), Span(6, 7, b = true, i = true, href = "https://a.b"), Span(7, 10, i = true, href = "https://a.b")),
            spansFromStyles(st),
        )
    }

    @Test fun loadKeepsTrailingEditableBlock() {
        assertEquals(listOf("p:"), Editor().apply { load("", emptyList()) }.shape())
        assertEquals(listOf("p:a", "hr:", "p:"), Editor().apply { load("", listOf(Block("p", "a"), Block("hr"))) }.shape())
    }

    @Test fun childrenFollowParentOutOfList() {
        val e = ed(Block("bullet", "a"), Block("bullet", "b", indent = 1), Block("bullet", "c", indent = 2))
        e.focused = e.blocks[0]
        e.toggleType("bullet") // parent becomes a paragraph
        assertEquals(listOf(0, 0, 1), e.blocks.map { it.indent })
    }

    private val pic = Block(type = "image", imageId = "abcdefghijklmnopqrstuv", alt = "cat", width = 640, height = 480)

    @Test fun imageSurvivesLoadAndLeavesALineToType() {
        val e = ed(pic)
        assertEquals(listOf(pic, Block("p")), e.snapshot())
        assertEquals(e.blocks[1].key, e.firstText()?.key)
    }

    @Test fun insertImageSplitsTheParagraph() {
        val e = ed(Block("p", "hello world", spans = listOf(Span(6, 11, i = true))))
        e.insertImage(e.blocks[0].key to 6, pic)
        assertEquals(listOf("p:hello ", "image:", "p:world"), e.shape())
        assertEquals(listOf(Span(0, 5, i = true)), e.snapshot()[2].spans)
        assertEquals(e.blocks[2].key to 0, e.focusTarget)
        assertEquals(1, e.rev)
    }

    @Test fun insertImageAtTheEdges() {
        val e = ed(Block("h1", "a"))
        e.insertImage(e.blocks[0].key to 0, pic)
        assertEquals(listOf("image:", "h1:a"), e.shape())
        e.insertImage(null, pic) // the cursor is gone: at the end
        assertEquals(listOf("image:", "h1:a", "image:", "p:"), e.shape())
        val list = ed(Block("bullet", "a"))
        list.insertImage(list.blocks[0].key to 1, pic)
        assertEquals(listOf("bullet:a", "image:", "bullet:"), list.shape())
    }

    @Test fun backspaceSelectsAnImageThenRemovesIt() {
        val e = ed(Block("p", "a"), pic, Block("p", "b"))
        e.backspaceAtStart(2)
        assertEquals(e.blocks[1].key, e.selected)
        assertEquals(0, e.rev)
        e.backspaceAtStart(2)
        assertEquals(listOf("p:a", "p:b"), e.shape())
        assertNull(e.selected)
    }

    @Test fun removeImageKeepsTheRest() {
        val e = ed(Block("p", "a"), pic, pic)
        e.removeImage(e.blocks[1])
        assertEquals(listOf("p:a", "image:", "p:"), e.shape())
        e.removeImage(e.blocks[0]) // not an image
        assertEquals(3, e.blocks.size)
    }
}
