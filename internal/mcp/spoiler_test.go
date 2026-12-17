package mcp

import (
	"strings"
	"testing"

	"goaler/internal/store"
)

func TestMarkdownSpoilers(t *testing.T) {
	cases := map[string]string{
		"Capital: ||Paris||":       `<p>Capital: <span class="spoiler">Paris</span></p>`,
		"||**bold** answer|| tail": `<p><span class="spoiler"><strong>bold</strong> answer</span> tail</p>`,
		"a | b || c":               `<p>a | b || c</p>`,
		"|single|":                 `<p>|single|</p>`,
		"`||code||`":               `<p><code>||code||</code></p>`,
	}
	for in, want := range cases {
		got, err := MarkdownToHTML(in)
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(got) != want {
			t.Errorf("MarkdownToHTML(%q)\n got %s\nwant %s", in, got, want)
		}
	}
}

func TestMarkdownSpoilerRoundTrip(t *testing.T) {
	const md = "Q1: ||answer one||\n\n- item ||hidden *it*||\n"
	h, err := MarkdownToHTML(md)
	if err != nil {
		t.Fatal(err)
	}
	if got := store.HTMLToMarkdown("", h); got != md {
		t.Fatalf("round trip\n got %q\nwant %q", got, md)
	}
}
