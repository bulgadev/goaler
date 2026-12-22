package store

import (
	"bytes"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Images in docs. Whatever markup a client sends, a stored doc has every
// image as a block of its own, in exactly this form:
//
//	<figure class="doc-img" data-image-id="ID"><img src="/images/ID" alt="" width="W" height="H" loading="lazy"></figure>
//
// Only uploaded images can appear: an <img> pointing anywhere else is dropped,
// so opening a note never loads anything from another site.

const (
	maxAltLen   = 500 // runes
	maxImageDim = 8192
)

// imageFigure renders the canonical markup above. Unknown sizes (0) are left
// out.
func imageFigure(b *bytes.Buffer, id, alt string, w, h int) {
	b.WriteString(`<figure class="doc-img" data-image-id="` + id + `"><img src="` + imagePath + id + `" alt="` + html.EscapeString(alt) + `"`)
	if w > 0 && h > 0 {
		b.WriteString(` width="` + strconv.Itoa(w) + `" height="` + strconv.Itoa(h) + `"`)
	}
	b.WriteString(` loading="lazy"></figure>`)
}

// cleanAlt makes an image description one bounded line.
func cleanAlt(s string) string {
	s = strings.Join(strings.Fields(strings.ReplaceAll(s, "\u200B", "")), " ")
	if r := []rune(s); len(r) > maxAltLen {
		s = string(r[:maxAltLen])
	}
	return s
}

// imageSize returns the pair if it is usable, else zeros.
func imageSize(w, h int) (int, int) {
	if w <= 0 || h <= 0 || w > maxImageDim || h > maxImageDim {
		return 0, 0
	}
	return w, h
}

// htmlImage reads an <img> of ours: "" for any other source.
func htmlImage(n *html.Node) (id, alt string, w, h int) {
	m := imageSrcRe.FindStringSubmatch(attr(n, "src"))
	if m == nil {
		return "", "", 0, 0
	}
	w, _ = strconv.Atoi(attr(n, "width"))
	h, _ = strconv.Atoi(attr(n, "height"))
	w, h = imageSize(w, h)
	return m[1], cleanAlt(attr(n, "alt")), w, h
}

// parseBody parses an HTML fragment into one <body> node.
func parseBody(raw string) (*html.Node, error) {
	body := &html.Node{Type: html.ElementNode, DataAtom: atom.Body, Data: "body"}
	nodes, err := html.ParseFragment(strings.NewReader(raw), body)
	if err != nil {
		return nil, err
	}
	for _, n := range nodes {
		body.AppendChild(n)
	}
	return body, nil
}

func eachImage(n *html.Node, f func(*html.Node)) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == html.ElementNode && c.DataAtom == atom.Img {
			f(c)
		} else if !droppedSubtreeTags[c.DataAtom] {
			eachImage(c, f)
		}
		c = next
	}
}

// HTMLImageIDs lists the uploaded images doc HTML shows, each once.
func HTMLImageIDs(raw string) []string {
	if !strings.Contains(raw, imagePath) {
		return nil
	}
	body, err := parseBody(raw)
	if err != nil {
		return nil
	}
	var ids []string
	seen := map[string]bool{}
	eachImage(body, func(n *html.Node) {
		if id, _, _, _ := htmlImage(n); id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	})
	return ids
}

// figureNode marks a figure made by liftImages; writeSanitized renders those
// and unwraps any other figure.
const figureNode = "goaler-figure"

// liftImages replaces each image of ours with a figure of its own, splitting
// the paragraph or formatting around it, and drops all other images. lookup
// returns a known image by id, or nil to drop it; a nil lookup accepts all.
func liftImages(body *html.Node, lookup func(id string) *Image) {
	var imgs []*html.Node
	eachImage(body, func(n *html.Node) { imgs = append(imgs, n) })
	for _, n := range imgs {
		id, alt, w, h := htmlImage(n)
		if id != "" && lookup != nil {
			if img := lookup(id); img != nil {
				w, h = img.Width, img.Height
			} else {
				id = ""
			}
		}
		if id == "" {
			n.Parent.RemoveChild(n)
			continue
		}
		n.Data = figureNode
		n.DataAtom = 0
		n.Attr = []html.Attribute{{Key: "id", Val: id}, {Key: "alt", Val: alt},
			{Key: "width", Val: strconv.Itoa(w)}, {Key: "height", Val: strconv.Itoa(h)}}

		// The highest ancestor that can't hold a figure, if any.
		var top *html.Node
	climb:
		for p := n.Parent; p != body; p = p.Parent {
			switch p.DataAtom {
			case atom.Div, atom.Li, atom.Ul, atom.Ol, atom.Blockquote:
				break climb
			}
			if allowedTags[p.DataAtom] {
				top = p
			}
		}
		for top != nil && n.Parent != nil {
			p := n.Parent
			splitAround(p, n)
			if p == top {
				break
			}
		}
	}
}

// splitAround moves n out of its parent p to beside it: what came before n
// stays in p, what came after goes to a copy of p behind n. Halves with
// nothing in them are dropped.
func splitAround(p, n *html.Node) {
	after := &html.Node{Type: p.Type, Data: p.Data, DataAtom: p.DataAtom, Attr: p.Attr}
	for n.NextSibling != nil {
		c := n.NextSibling
		p.RemoveChild(c)
		after.AppendChild(c)
	}
	p.RemoveChild(n)
	outer := p.Parent
	outer.InsertBefore(n, p.NextSibling)
	if !blankNode(after) {
		outer.InsertBefore(after, n.NextSibling)
	}
	if blankNode(p) {
		outer.RemoveChild(p)
	}
}

// blankNode reports whether n holds nothing visible.
func blankNode(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		switch {
		case c.Type == html.TextNode:
			if strings.TrimSpace(c.Data) != "" {
				return false
			}
		case c.Data == figureNode, c.DataAtom == atom.Br, c.DataAtom == atom.Hr, c.DataAtom == atom.Img, !blankNode(c):
			return false
		}
	}
	return true
}
