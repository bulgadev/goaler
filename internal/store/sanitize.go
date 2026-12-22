package store

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var allowedTags = map[atom.Atom]bool{
	atom.P:          true,
	atom.Div:        true,
	atom.Br:         true,
	atom.H1:         true,
	atom.H2:         true,
	atom.H3:         true,
	atom.Ul:         true,
	atom.Ol:         true,
	atom.Li:         true,
	atom.Blockquote: true,
	atom.Pre:        true,
	atom.Hr:         true,
	atom.B:          true,
	atom.Strong:     true,
	atom.I:          true,
	atom.Em:         true,
	atom.U:          true,
	atom.S:          true,
	atom.Strike:     true,
	atom.Del:        true,
	atom.Code:       true,
	atom.Span:       true,
	atom.A:          true,
	atom.Mark:       true,
}

var droppedSubtreeTags = map[atom.Atom]bool{
	atom.Script:   true,
	atom.Style:    true,
	atom.Iframe:   true,
	atom.Object:   true,
	atom.Embed:    true,
	atom.Svg:      true,
	atom.Math:     true,
	atom.Noscript: true,
	atom.Template: true,
	atom.Head:     true,
	atom.Title:    true,
}

var fontSizeRe = regexp.MustCompile(`(?i)(?:^|;)\s*font-size\s*:\s*(\d{1,3})(?:\.\d+)?\s*px\b`)

const (
	minFontSizePx = 10
	maxFontSizePx = 72
)

// SanitizeHTML keeps a safe subset of rich-text HTML tags and attributes.
// Images survive only as references to uploaded ones (see docimages.go);
// whether they belong to the user is checked when the doc is saved.
func SanitizeHTML(raw string) string { return sanitizeHTML(raw, nil) }

// sanitizeHTML is SanitizeHTML keeping only the images lookup knows.
func sanitizeHTML(raw string, lookup func(id string) *Image) string {
	// Strip zero-width space placeholders inserted by the editor for empty inline spans.
	cleaned := strings.ReplaceAll(raw, "\u200B", "")
	if strings.TrimSpace(cleaned) == "" {
		return ""
	}
	body, err := parseBody(cleaned)
	if err != nil {
		return html.EscapeString(cleaned)
	}
	liftImages(body, lookup)
	var buf bytes.Buffer
	for n := body.FirstChild; n != nil; n = n.NextSibling {
		writeSanitized(&buf, n)
	}
	return buf.String()
}

func writeSanitized(buf *bytes.Buffer, n *html.Node) {
	switch n.Type {
	case html.TextNode:
		buf.WriteString(html.EscapeString(n.Data))
	case html.ElementNode:
		if droppedSubtreeTags[n.DataAtom] {
			return
		}
		if n.Data == figureNode {
			w, _ := strconv.Atoi(attr(n, "width"))
			h, _ := strconv.Atoi(attr(n, "height"))
			imageFigure(buf, attr(n, "id"), attr(n, "alt"), w, h)
			return
		}
		if !allowedTags[n.DataAtom] {
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				writeSanitized(buf, c)
			}
			return
		}
		tag := n.DataAtom.String()
		attrs := sanitizeAttrs(n)
		buf.WriteByte('<')
		buf.WriteString(tag)
		for _, a := range attrs {
			buf.WriteByte(' ')
			buf.WriteString(a.Key)
			buf.WriteString(`="`)
			buf.WriteString(html.EscapeString(a.Val))
			buf.WriteByte('"')
		}
		buf.WriteByte('>')
		if n.DataAtom == atom.Br || n.DataAtom == atom.Hr {
			return
		}
		if n.DataAtom == atom.Pre {
			// Parsers drop one newline right after <pre>; writing one keeps a
			// leading newline in the content from being eaten on every save.
			buf.WriteByte('\n')
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			writeSanitized(buf, c)
		}
		buf.WriteString("</")
		buf.WriteString(tag)
		buf.WriteByte('>')
	}
}

func sanitizeAttrs(n *html.Node) []html.Attribute {
	var out []html.Attribute
	switch n.DataAtom {
	case atom.Span:
		if isSpoiler(n) {
			out = append(out, html.Attribute{Key: "class", Val: "spoiler"})
		}
		for _, a := range n.Attr {
			if strings.EqualFold(a.Key, "style") {
				if m := fontSizeRe.FindStringSubmatch(a.Val); len(m) == 2 {
					if px, err := strconv.Atoi(m[1]); err == nil {
						px = min(max(px, minFontSizePx), maxFontSizePx)
						out = append(out, html.Attribute{
							Key: "style",
							Val: fmt.Sprintf("font-size:%dpx", px),
						})
					}
				}
				break
			}
		}
	case atom.A:
		for _, a := range n.Attr {
			if strings.EqualFold(a.Key, "href") {
				href := strings.TrimSpace(a.Val)
				lower := strings.ToLower(href)
				if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "mailto:") {
					out = append(out,
						html.Attribute{Key: "href", Val: href},
						html.Attribute{Key: "target", Val: "_blank"},
						html.Attribute{Key: "rel", Val: "noopener noreferrer"},
					)
				}
				break
			}
		}
	}
	return out
}

// isSpoiler reports whether n is a <span class="spoiler">: text hidden until
// the reader reveals it.
func isSpoiler(n *html.Node) bool {
	if n.Type != html.ElementNode || n.DataAtom != atom.Span {
		return false
	}
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, "class") {
			for _, c := range strings.Fields(a.Val) {
				if c == "spoiler" {
					return true
				}
			}
		}
	}
	return false
}

// SpoilerMask stands in for hidden text in previews.
const SpoilerMask = "[...]"

// ImagePreview stands in for a doc's text when it only has images.
const ImagePreview = "[Image]"

// PlainText extracts collapsed plain text from HTML, spoilers and image
// descriptions included (for search).
func PlainText(raw string) string {
	return plainText(raw, false)
}

// PreviewText is the text of a doc with each spoiler replaced by SpoilerMask,
// for note list previews that must not give the answer away. Images show only
// when there is no text.
func PreviewText(raw string) string {
	s := plainText(raw, true)
	if s == "" && len(HTMLImageIDs(raw)) > 0 {
		return ImagePreview
	}
	return s
}

func plainText(raw string, preview bool) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	ctx := &html.Node{Type: html.ElementNode, DataAtom: atom.Body, Data: "body"}
	nodes, err := html.ParseFragment(strings.NewReader(raw), ctx)
	if err != nil {
		return strings.TrimSpace(raw)
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.TextNode:
			b.WriteString(n.Data)
		case html.ElementNode:
			if droppedSubtreeTags[n.DataAtom] {
				return
			}
			if preview && isSpoiler(n) {
				b.WriteString(SpoilerMask)
				return
			}
			switch n.DataAtom {
			case atom.P, atom.Div, atom.Br, atom.H1, atom.H2, atom.H3, atom.Li, atom.Blockquote, atom.Pre, atom.Hr, atom.Figure:
				b.WriteByte(' ')
			case atom.Img:
				if id, alt, _, _ := htmlImage(n); id != "" && !preview {
					b.WriteString(alt)
				}
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}
