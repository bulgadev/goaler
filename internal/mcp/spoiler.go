package mcp

import (
	"github.com/yuin/goldmark"
	gast "github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Spoilers use Discord's ||hidden text|| syntax, the form HTMLToMarkdown
// writes, so a note survives a get_doc / update_doc round trip.

var kindSpoiler = gast.NewNodeKind("Spoiler")

type spoilerNode struct{ gast.BaseInline }

func (n *spoilerNode) Kind() gast.NodeKind { return kindSpoiler }

func (n *spoilerNode) Dump(source []byte, level int) { gast.DumpHelper(n, source, level, nil, nil) }

type spoilerDelims struct{}

func (spoilerDelims) IsDelimiter(b byte) bool { return b == '|' }

func (spoilerDelims) CanOpenCloser(opener, closer *parser.Delimiter) bool {
	return opener.Char == closer.Char
}

func (spoilerDelims) OnMatch(consumes int) gast.Node { return &spoilerNode{} }

type spoilerParser struct{}

func (spoilerParser) Trigger() []byte { return []byte{'|'} }

func (spoilerParser) Parse(parent gast.Node, block text.Reader, pc parser.Context) gast.Node {
	before := block.PrecendingCharacter()
	line, segment := block.PeekLine()
	node := parser.ScanDelimiter(line, before, 1, spoilerDelims{})
	// Exactly two pipes: a lone | stays literal text.
	if node == nil || node.OriginalLength != 2 || before == '|' {
		return nil
	}
	node.Segment = segment.WithStop(segment.Start + node.OriginalLength)
	block.Advance(node.OriginalLength)
	pc.PushDelimiter(node)
	return node
}

func (spoilerParser) CloseBlock(parent gast.Node, pc parser.Context) {}

type spoilerRenderer struct{}

func (spoilerRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(kindSpoiler, func(w util.BufWriter, _ []byte, _ gast.Node, entering bool) (gast.WalkStatus, error) {
		if entering {
			_, _ = w.WriteString(`<span class="spoiler">`)
		} else {
			_, _ = w.WriteString("</span>")
		}
		return gast.WalkContinue, nil
	})
}

type spoilerExt struct{}

func (spoilerExt) Extend(m goldmark.Markdown) {
	m.Parser().AddOptions(parser.WithInlineParsers(util.Prioritized(spoilerParser{}, 500)))
	m.Renderer().AddOptions(renderer.WithNodeRenderers(util.Prioritized(spoilerRenderer{}, 500)))
}
