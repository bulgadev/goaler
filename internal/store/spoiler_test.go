package store

import (
	"strings"
	"testing"
)

func TestSanitizeKeepsOnlySpoilerClass(t *testing.T) {
	cases := map[string]string{
		`<span class="spoiler">x</span>`:                                   `<span class="spoiler">x</span>`,
		`<span class="evil spoiler" data-shown="1" onclick="a()">x</span>`: `<span class="spoiler">x</span>`,
		`<span class="other">x</span>`:                                     `<span>x</span>`,
		`<span class="spoiler" style="font-size:20px">x</span>`:            `<span class="spoiler" style="font-size:20px">x</span>`,
		`<p class="spoiler">x</p>`:                                         `<p>x</p>`,
	}
	for in, want := range cases {
		if got := SanitizeHTML(in); got != want {
			t.Errorf("SanitizeHTML(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSpoilerBlocks(t *testing.T) {
	b := DocBlocks(`<p>Q: <span class="spoiler">A <b>bold</b></span> end</p>`)
	if len(b) != 1 || b[0].Text != "Q: A bold end" {
		t.Fatalf("blocks %s", blocksJSON(t, b))
	}
	var hidden string
	for _, sp := range b[0].Spans {
		if sp.Spoiler {
			hidden += b[0].Text[sp.Start:sp.End]
		}
	}
	if hidden != "A bold" {
		t.Fatalf("spoiler spans cover %q, want %q (%s)", hidden, "A bold", blocksJSON(t, b))
	}
	if h := mustHTML(t, b); !strings.Contains(h, `<span class="spoiler">A </span>`) {
		t.Fatalf("html lost spoiler: %s", h)
	}
}

func TestSpoilerMarkdownAndPreview(t *testing.T) {
	const in = `<p>Capital of France: <span class="spoiler">Paris</span></p>`
	if got := HTMLToMarkdown("", in); got != "Capital of France: ||Paris||\n" {
		t.Fatalf("markdown %q", got)
	}
	if got := PreviewText(in); got != "Capital of France: "+SpoilerMask {
		t.Fatalf("preview %q", got)
	}
	if got := PlainText(in); got != "Capital of France: Paris" {
		t.Fatalf("plain %q", got)
	}
}
