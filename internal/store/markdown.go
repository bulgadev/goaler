package store

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// mdAltEscaper keeps an image description from ending its Markdown early.
var mdAltEscaper = strings.NewReplacer(`\`, `\\`, "[", `\[`, "]", `\]`)

var multiBlankRe = regexp.MustCompile(`\n{3,}`)

// HTMLToMarkdown converts a doc's title and sanitized HTML content into clean Markdown.
func HTMLToMarkdown(title, rawHTML string) string {
	var parts []string
	title = strings.TrimSpace(title)
	if title != "" {
		parts = append(parts, "# "+title)
	}

	cleaned := strings.ReplaceAll(rawHTML, "\u200B", "")
	if strings.TrimSpace(cleaned) != "" {
		ctx := &html.Node{Type: html.ElementNode, DataAtom: atom.Body, Data: "body"}
		nodes, err := html.ParseFragment(strings.NewReader(cleaned), ctx)
		if err != nil {
			parts = append(parts, strings.TrimSpace(cleaned))
		} else {
			var b strings.Builder
			for _, n := range nodes {
				renderMD(&b, n, mdCtx{})
			}
			body := cleanMarkdown(b.String())
			if body != "" {
				parts = append(parts, body)
			}
		}
	}

	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "\n\n") + "\n"
}

type mdCtx struct {
	listDepth int
	inPre     bool
}

func renderMD(b *strings.Builder, n *html.Node, ctx mdCtx) {
	switch n.Type {
	case html.TextNode:
		if ctx.inPre {
			b.WriteString(n.Data)
			return
		}
		// Collapse runs of HTML source whitespace to single spaces while preserving
		// intentional spacing between inline elements.
		s := strings.ReplaceAll(n.Data, "\r\n", "\n")
		s = strings.ReplaceAll(s, "\u00A0", " ")
		b.WriteString(s)

	case html.ElementNode:
		if droppedSubtreeTags[n.DataAtom] {
			return
		}
		switch n.DataAtom {
		case atom.H1, atom.H2, atom.H3:
			level := 1
			if n.DataAtom == atom.H2 {
				level = 2
			} else if n.DataAtom == atom.H3 {
				level = 3
			}
			inner := strings.TrimSpace(renderChildrenMD(n, ctx))
			if inner != "" {
				ensureBlankLine(b)
				b.WriteString(strings.Repeat("#", level))
				b.WriteByte(' ')
				b.WriteString(strings.ReplaceAll(inner, "\n", " "))
				b.WriteString("\n\n")
			}

		case atom.P, atom.Div:
			// Check if this div/p wraps block elements directly.
			if hasBlockChild(n) {
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					renderMD(b, c, ctx)
				}
				return
			}
			inner := trimInlineEdges(renderChildrenMD(n, ctx))
			if inner != "" {
				ensureBlankLine(b)
				b.WriteString(inner)
				b.WriteString("\n\n")
			}

		case atom.Figure:
			if inner := strings.TrimSpace(renderChildrenMD(n, ctx)); inner != "" {
				ensureBlankLine(b)
				b.WriteString(inner)
				b.WriteString("\n\n")
			}

		case atom.Img:
			if id, alt, _, _ := htmlImage(n); id != "" {
				b.WriteString("![" + mdAltEscaper.Replace(alt) + "](" + imagePath + id + ")")
			}

		case atom.Br:
			b.WriteByte('\n')

		case atom.Hr:
			ensureBlankLine(b)
			b.WriteString("---\n\n")

		case atom.B, atom.Strong:
			wrapInline(b, renderChildrenMD(n, ctx), "**")

		case atom.I, atom.Em:
			wrapInline(b, renderChildrenMD(n, ctx), "*")

		case atom.S, atom.Strike, atom.Del:
			wrapInline(b, renderChildrenMD(n, ctx), "~~")

		case atom.Code:
			if ctx.inPre {
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					renderMD(b, c, ctx)
				}
				return
			}
			text := collectText(n)
			if text == "" {
				return
			}
			fence := "`"
			for strings.Contains(text, fence) {
				fence += "`"
			}
			b.WriteString(fence)
			if strings.HasPrefix(text, "`") || strings.HasSuffix(text, "`") {
				b.WriteByte(' ')
				b.WriteString(text)
				b.WriteByte(' ')
			} else {
				b.WriteString(text)
			}
			b.WriteString(fence)

		case atom.Pre:
			raw := collectPreText(n)
			raw = strings.TrimRight(raw, "\n")
			fence := "```"
			for strings.Contains(raw, fence) {
				fence += "`"
			}
			ensureBlankLine(b)
			b.WriteString(fence)
			b.WriteByte('\n')
			b.WriteString(raw)
			b.WriteByte('\n')
			b.WriteString(fence)
			b.WriteString("\n\n")

		case atom.A:
			href := ""
			for _, a := range n.Attr {
				if strings.EqualFold(a.Key, "href") {
					href = strings.TrimSpace(a.Val)
					break
				}
			}
			label := strings.TrimSpace(renderChildrenMD(n, ctx))
			if href == "" {
				b.WriteString(label)
				return
			}
			if label == "" {
				label = href
			}
			b.WriteByte('[')
			b.WriteString(label)
			b.WriteString("](")
			b.WriteString(markdownLinkDest(href))
			b.WriteByte(')')

		case atom.Blockquote:
			inner := cleanMarkdown(renderChildrenMD(n, ctx))
			if inner == "" {
				return
			}
			ensureBlankLine(b)
			for _, line := range strings.Split(inner, "\n") {
				if strings.TrimSpace(line) == "" {
					b.WriteString(">\n")
				} else {
					b.WriteString("> ")
					b.WriteString(line)
					b.WriteByte('\n')
				}
			}
			b.WriteByte('\n')

		case atom.Ul, atom.Ol:
			if ctx.listDepth == 0 {
				ensureBlankLine(b)
			} else if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
				b.WriteByte('\n')
			}
			ordered := n.DataAtom == atom.Ol
			idx := 1
			childCtx := mdCtx{listDepth: ctx.listDepth + 1}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				if c.Type != html.ElementNode || c.DataAtom != atom.Li {
					continue
				}
				indent := strings.Repeat("  ", ctx.listDepth)
				marker := "- "
				if ordered {
					marker = strconv.Itoa(idx) + ". "
					idx++
				}
				renderListItem(b, c, indent, marker, childCtx)
			}
			if ctx.listDepth == 0 {
				b.WriteByte('\n')
			}

		case atom.Span:
			if isSpoiler(n) {
				wrapInline(b, renderChildrenMD(n, ctx), "||")
				return
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				renderMD(b, c, ctx)
			}

		default:
			// font-size span, u, mark, unknown wrappers: emit clean children.
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				renderMD(b, c, ctx)
			}
		}
	}
}

func renderListItem(b *strings.Builder, li *html.Node, indent, marker string, childCtx mdCtx) {
	var inlineBuf strings.Builder
	var nested []*html.Node
	for c := li.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && (c.DataAtom == atom.Ul || c.DataAtom == atom.Ol) {
			nested = append(nested, c)
			continue
		}
		renderMD(&inlineBuf, c, childCtx)
	}
	text := cleanMarkdown(inlineBuf.String())
	lines := strings.Split(text, "\n")
	b.WriteString(indent)
	b.WriteString(marker)
	if len(lines) > 0 {
		b.WriteString(lines[0])
		contIndent := indent + strings.Repeat(" ", len(marker))
		for _, line := range lines[1:] {
			b.WriteByte('\n')
			if strings.TrimSpace(line) != "" {
				b.WriteString(contIndent)
				b.WriteString(line)
			}
		}
	}
	b.WriteByte('\n')
	for _, sub := range nested {
		renderMD(b, sub, childCtx)
	}
}

func renderChildrenMD(n *html.Node, ctx mdCtx) string {
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		renderMD(&b, c, ctx)
	}
	return b.String()
}

func wrapInline(b *strings.Builder, inner, delim string) {
	if strings.TrimSpace(inner) == "" {
		b.WriteString(inner)
		return
	}
	// Keep leading/trailing spaces outside delimiters so **bold** is valid Markdown.
	leadLen := len(inner) - len(strings.TrimLeft(inner, " \t\n"))
	trailLen := len(inner) - len(strings.TrimRight(inner, " \t\n"))
	lead := inner[:leadLen]
	trail := inner[len(inner)-trailLen:]
	core := inner[leadLen : len(inner)-trailLen]
	b.WriteString(lead)
	b.WriteString(delim)
	b.WriteString(core)
	b.WriteString(delim)
	b.WriteString(trail)
}

func hasBlockChild(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			switch c.DataAtom {
			case atom.P, atom.Div, atom.H1, atom.H2, atom.H3, atom.Ul, atom.Ol, atom.Blockquote, atom.Pre, atom.Hr, atom.Figure:
				return true
			}
		}
	}
	return false
}

func collectText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur.Type == html.TextNode {
			b.WriteString(cur.Data)
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func collectPreText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur.Type == html.TextNode {
			b.WriteString(strings.ReplaceAll(cur.Data, "\r\n", "\n"))
		} else if cur.Type == html.ElementNode && cur.DataAtom == atom.Br {
			b.WriteByte('\n')
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

// markdownLinkDest wraps a link destination in <...> when spaces or
// parentheses would otherwise end it early (CommonMark link destinations).
func markdownLinkDest(href string) string {
	if !strings.ContainsAny(href, " ()") {
		return href
	}
	r := strings.NewReplacer("<", "%3C", ">", "%3E", "\n", "%0A")
	return "<" + r.Replace(href) + ">"
}

func ensureBlankLine(b *strings.Builder) {
	if b.Len() == 0 {
		return
	}
	s := b.String()
	if strings.HasSuffix(s, "\n\n") {
		return
	}
	if strings.HasSuffix(s, "\n") {
		b.WriteByte('\n')
		return
	}
	b.WriteString("\n\n")
}

func trimInlineEdges(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n ")
}

func cleanMarkdown(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	out := strings.Join(lines, "\n")
	out = multiBlankRe.ReplaceAllString(out, "\n\n")
	return strings.TrimSpace(out)
}

// DocFilename turns a note title into a safe .md filename.
func DocFilename(title string) string {
	title = strings.TrimSpace(title)
	if title == "" {
		return "untitled.md"
	}
	var b strings.Builder
	prevSep := false
	for _, r := range title {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(unicode.ToLower(r))
			prevSep = false
		case r == '-' || r == '_' || unicode.IsSpace(r):
			if !prevSep && b.Len() > 0 {
				b.WriteByte('-')
				prevSep = true
			}
		}
		if b.Len() >= 64 {
			break
		}
	}
	slug := strings.Trim(b.String(), "-_")
	if slug == "" {
		return "untitled.md"
	}
	return slug + ".md"
}
