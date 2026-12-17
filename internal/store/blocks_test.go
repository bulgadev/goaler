package store

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func blocksJSON(t *testing.T, b []Block) string {
	t.Helper()
	out, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestDocBlocksStructure(t *testing.T) {
	cases := []struct {
		name string
		html string
		want []Block
	}{
		{"empty", "", []Block{}},
		{"loose text", "hello <b>world</b>", []Block{{Type: "p", Text: "hello world", Spans: []Span{{Start: 6, End: 11, Bold: true}}}}},
		{"divs from contenteditable", "<div>one</div><div><br></div><div>two</div>", []Block{
			{Type: "p", Text: "one"}, {Type: "p", Text: ""}, {Type: "p", Text: "two"},
		}},
		{"headings", "<h1>A</h1><h2>B</h2><h3>C</h3>", []Block{{Type: "h1", Text: "A"}, {Type: "h2", Text: "B"}, {Type: "h3", Text: "C"}}},
		{"line break in paragraph", "<p>a<br>b</p>", []Block{{Type: "p", Text: "a\nb"}}},
		{"trailing br dropped", "<p>a<br></p>", []Block{{Type: "p", Text: "a"}}},
		{"nested lists", "<ul><li>a<ul><li>b</li></ul></li><li>c</li></ul><ol><li>d</li></ol>", []Block{
			{Type: "bullet", Text: "a"}, {Type: "bullet", Text: "b", Indent: 1}, {Type: "bullet", Text: "c"}, {Type: "number", Text: "d"},
		}},
		{"paragraphs inside li", "<ul><li><p>a</p><p>b</p></li></ul>", []Block{{Type: "bullet", Text: "a\nb"}}},
		{"quote", "<blockquote>q</blockquote><blockquote><p>x</p><p>y</p></blockquote>", []Block{
			{Type: "quote", Text: "q"}, {Type: "quote", Text: "x"}, {Type: "quote", Text: "y"},
		}},
		{"code block keeps whitespace", "<pre><code>a  b\n  c\n</code></pre>", []Block{{Type: "code", Text: "a  b\n  c\n"}}},
		{"hr", "<p>a</p><hr><p>b</p>", []Block{{Type: "p", Text: "a"}, {Type: "hr"}, {Type: "p", Text: "b"}}},
		{"whitespace collapses", "<p>  a \n   b  </p>", []Block{{Type: "p", Text: "a b"}}},
		{"nbsp is a space", "<p>a&nbsp; b</p>", []Block{{Type: "p", Text: "a  b"}}},
		{"zero width space dropped", "<p>a​b</p>", []Block{{Type: "p", Text: "ab"}}},
		{"wrapper div", "<div><p>a</p><p>b</p></div>", []Block{{Type: "p", Text: "a"}, {Type: "p", Text: "b"}}},
		{"all inline styles", `<p><strong>b</strong><em>i</em><u>u</u><del>s</del><code>c</code><mark>m</mark><a href="https://x.y">l</a><span style="font-size:20px">z</span></p>`,
			[]Block{{Type: "p", Text: "biuscmlz", Spans: []Span{
				{Start: 0, End: 1, Bold: true}, {Start: 1, End: 2, Italic: true}, {Start: 2, End: 3, Underline: true},
				{Start: 3, End: 4, Strike: true}, {Start: 4, End: 5, Code: true}, {Start: 5, End: 6, Mark: true},
				{Start: 6, End: 7, Href: "https://x.y"}, {Start: 7, End: 8, Size: 20},
			}}}},
		{"nested styles", "<p><b>a<i>b</i></b></p>", []Block{{Type: "p", Text: "ab", Spans: []Span{
			{Start: 0, End: 1, Bold: true}, {Start: 1, End: 2, Bold: true, Italic: true},
		}}}},
		{"adjacent same style merges", "<p><b>a</b><b>b</b></p>", []Block{{Type: "p", Text: "ab", Spans: []Span{{Start: 0, End: 2, Bold: true}}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DocBlocks(tc.html)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("DocBlocks(%q)\n got %s\nwant %s", tc.html, blocksJSON(t, got), blocksJSON(t, tc.want))
			}
		})
	}
}

// Offsets are UTF-16 code units: "ç" is 1, an emoji outside the BMP is 2.
func TestDocBlocksUTF16Offsets(t *testing.T) {
	got := DocBlocks("<p>ação 😀 <b>ok</b></p>")
	want := []Block{{Type: "p", Text: "ação 😀 ok", Spans: []Span{{Start: 8, End: 10, Bold: true}}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %s want %s", blocksJSON(t, got), blocksJSON(t, want))
	}
	html := mustHTML(t, got)
	if html != "<p>ação 😀 <b>ok</b></p>" {
		t.Fatalf("BlocksHTML = %q", html)
	}
}

// Any stored HTML survives HTML -> blocks -> HTML -> blocks unchanged, and the
// canonical HTML is a fixed point.
func TestBlocksRoundTrip(t *testing.T) {
	inputs := []string{
		"<h1>Trip</h1><p>Book <b>train</b> tickets. <i>Check</i> <a href=\"https://example.com\">hours</a>.</p>",
		"<div>one</div><div><br></div><div>two <span style=\"font-size:22px\">big</span></div>",
		"<ul><li>a<ul><li>b<ol><li>c</li></ol></li></ul></li><li>d</li></ul><p>after</p>",
		"<blockquote>q1</blockquote><p>mid</p><blockquote><p>x</p><p>y</p></blockquote>",
		"<pre>func main() {\n\tprintln(\"hi\")\n}</pre><hr><p>  spaced  out  </p>",
		"<p>a&nbsp;&nbsp;&nbsp;b</p><p><code>x</code> and <mark>m</mark> and <s>gone</s> and <u>u</u></p>",
		"<p>emoji 😀😀 <b>bold 😀</b> ção</p>",
		"<ol><li></li><li>second</li></ol>",
		"plain loose text<br>second line",
		"<p>Capital of France: <span class=\"spoiler\">Paris</span>, <span class=\"spoiler\"><b>big</b> one</span></p>",
	}
	for _, in := range inputs {
		b1 := DocBlocks(in)
		h1 := mustHTML(t, b1)
		b2 := DocBlocks(h1)
		if !reflect.DeepEqual(b1, b2) {
			t.Errorf("round trip changed blocks for %q\n  b1 %s\n  html %s\n  b2 %s", in, blocksJSON(t, b1), h1, blocksJSON(t, b2))
			continue
		}
		if h2 := mustHTML(t, b2); h2 != h1 {
			t.Errorf("canonical HTML not stable for %q\n  %s\n  %s", in, h1, h2)
		}
		if SanitizeHTML(h1) != h1 {
			t.Errorf("canonical HTML changes under the sanitizer:\n  %s\n  %s", h1, SanitizeHTML(h1))
		}
	}
}

func TestBlocksHTMLSpacesAndValidation(t *testing.T) {
	got := mustHTML(t, []Block{
		{Type: "p", Text: " a  b "},
		{Type: "weird", Text: "x<y>&"},
		{Type: "bullet", Text: "deep", Indent: 5},
		{Type: "hr", Text: "ignored"},
		{Type: "p", Text: "😀x", Spans: []Span{{Start: 1, End: 3, Bold: true}, {Start: -4, End: 99, Italic: true}, {Start: 2, End: 2, Bold: true}}},
	})
	want := "<p> a  b </p><p>x&lt;y&gt;&amp;</p><ul><li>deep</li></ul><hr><p><i>😀</i><b><i>x</i></b></p>"
	if got != want {
		t.Fatalf("BlocksHTML\n got %q\nwant %q", got, want)
	}
	back := DocBlocks(got)
	if back[0].Text != " a  b" && back[0].Text != " a  b " {
		t.Fatalf("spaces not preserved: %q", back[0].Text)
	}
}

func TestBlocksHTMLRejectsUnsafeLinks(t *testing.T) {
	h := SanitizeHTML(mustHTML(t, []Block{{Type: "p", Text: "x", Spans: []Span{{Start: 0, End: 1, Href: "javascript:alert(1)"}}}}))
	if h != "<p><a>x</a></p>" && h != "<p>x</p>" {
		t.Fatalf("unsafe link survived: %q", h)
	}
}

func mustHTML(t *testing.T, b []Block) string {
	t.Helper()
	h, err := BlocksHTML(b)
	if err != nil {
		t.Fatalf("BlocksHTML: %v", err)
	}
	return h
}

// Edge cases from review: each must survive blocks -> HTML -> blocks.
func TestBlocksRoundTripEdgeCases(t *testing.T) {
	cases := [][]Block{
		{{Type: "quote", Text: "line one\nline two"}},
		{{Type: "p", Text: "ends with a break\n"}},
		{{Type: "p", Text: "two\n\nbreaks"}},
		{{Type: "code", Text: "\nleading and trailing\n"}},
		{{Type: "code", Text: "\n\n"}},
		{{Type: "bullet", Text: "a"}, {Type: "bullet", Text: "b", Indent: 1}, {Type: "bullet", Text: "c"}},
		{{Type: "number", Text: "x"}, {Type: "number", Text: "y", Indent: 2}, {Type: "p", Text: "after"}},
		{{Type: "p", Text: "bold run", Spans: []Span{{Start: 0, End: 4, Bold: true}, {Start: 4, End: 8, Bold: true}}}},
	}
	for _, in := range cases {
		h := mustHTML(t, in)
		got := DocBlocks(h)
		if !reflect.DeepEqual(ValidateBlocks(in), got) && !sameIgnoringSpanSplits(ValidateBlocks(in), got) {
			t.Errorf("round trip\n  in   %s\n  html %s\n  out  %s", blocksJSON(t, in), h, blocksJSON(t, got))
		}
		if SanitizeHTML(h) != h {
			t.Errorf("sanitizer changes %q to %q", h, SanitizeHTML(h))
		}
	}
}

// sameIgnoringSpanSplits compares text and per-unit formatting, so adjacent
// equal spans that the HTML merges into one still count as equal.
func sameIgnoringSpanSplits(a, b []Block) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Type != b[i].Type || a[i].Text != b[i].Text || a[i].Indent != b[i].Indent {
			return false
		}
		n := len16(a[i].Text)
		for k := range n {
			var sa, sb style
			for _, sp := range a[i].Spans {
				if sp.Start <= k && k < sp.End {
					sa = mergeStyle(sa, sp.style())
				}
			}
			for _, sp := range b[i].Spans {
				if sp.Start <= k && k < sp.End {
					sb = mergeStyle(sb, sp.style())
				}
			}
			if sa != sb {
				return false
			}
		}
	}
	return true
}

func TestDocBlocksNestedListTailAndPreInItem(t *testing.T) {
	got := DocBlocks("<ul><li>a<ul><li>b</li></ul>tail</li></ul><ol><li><pre>code</pre></li></ol>")
	want := []Block{
		{Type: "bullet", Text: "a"},
		{Type: "bullet", Text: "b", Indent: 1},
		{Type: "bullet", Text: "tail"},
		{Type: "code", Text: "code"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %s\nwant %s", blocksJSON(t, got), blocksJSON(t, want))
	}
}

func TestValidateBlocksCRLFMovesSpans(t *testing.T) {
	got := ValidateBlocks([]Block{{Type: "p", Text: "a\r\nb\rc", Spans: []Span{{Start: 3, End: 6, Bold: true}}}})
	want := []Block{{Type: "p", Text: "a\nb\nc", Spans: []Span{{Start: 2, End: 5, Bold: true}}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %s want %s", blocksJSON(t, got), blocksJSON(t, want))
	}
}

func TestBlocksCaps(t *testing.T) {
	long := strings.Repeat("x", 3000)
	spans := make([]Span, 5000)
	for i := range spans {
		spans[i] = Span{Start: i % 3000, End: i%3000 + 1, Href: "https://e.com/" + strings.Repeat("a", 3000)}
	}
	got := ValidateBlocks([]Block{{Type: "p", Text: long, Spans: spans}})
	if n := len(got[0].Spans); n > maxSpansPerBlock {
		t.Fatalf("%d spans kept, cap %d", n, maxSpansPerBlock)
	}
	for _, sp := range got[0].Spans {
		if len(sp.Href) > maxHrefLen {
			t.Fatal("overlong href kept")
		}
	}
	big := make([]Block, 0, 3000)
	for range 3000 {
		big = append(big, Block{Type: "p", Text: strings.Repeat("y", 2000)})
	}
	if _, err := BlocksHTML(big); !errors.Is(err, ErrDocTooLarge) {
		t.Fatalf("err %v, want ErrDocTooLarge", err)
	}
}
