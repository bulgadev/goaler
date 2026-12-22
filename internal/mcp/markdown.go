package mcp

import (
	"bytes"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"

	"goaler/internal/store"
)

var mdParser = goldmark.New(
	goldmark.WithExtensions(extension.Strikethrough, spoilerExt{}),
)

// MarkdownToHTML converts CommonMark + GFM strikethrough + ||spoiler||
// Markdown into Goaler's sanitized rich-text HTML. Raw HTML inside the
// Markdown is escaped by goldmark and the rendered output is passed through
// store.SanitizeHTML. ![alt](/images/ID) keeps an uploaded image (saving the
// doc drops ids that aren't the user's); images from elsewhere are left out.
func MarkdownToHTML(md string) (string, error) {
	md = strings.ReplaceAll(md, "\r\n", "\n")
	if strings.TrimSpace(md) == "" {
		return "", nil
	}
	var buf bytes.Buffer
	if err := mdParser.Convert([]byte(md), &buf); err != nil {
		return "", err
	}
	// Goaler's rich-text editor supports h1..h3; map h4..h6 down to h3 so
	// headings are preserved instead of unwrapped into plain text.
	raw := buf.String()
	for _, h := range []string{"h4", "h5", "h6"} {
		raw = strings.ReplaceAll(raw, "<"+h+">", "<h3>")
		raw = strings.ReplaceAll(raw, "</"+h+">", "</h3>")
	}
	clean := store.SanitizeHTML(raw)
	if len(clean) > store.MaxDocHTML {
		return "", store.ErrDocTooLarge
	}
	return clean, nil
}
