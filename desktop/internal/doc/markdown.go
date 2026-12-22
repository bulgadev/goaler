package doc

import (
	"strconv"
	"strings"
)

// Markdown renders a note like the server's export (store.HTMLToMarkdown):
// the title as "# title", then the blocks. Underline, highlight and font
// sizes have no Markdown form and come out as plain text.
func Markdown(title string, blocks []*Block) string {
	var parts []string
	if t := strings.TrimSpace(title); t != "" {
		parts = append(parts, "# "+t)
	}
	var b strings.Builder
	num := map[int]int{} // running number per indent level
	prevList := false
	for _, bl := range blocks {
		if !IsList(bl.Type) {
			num = map[int]int{}
		}
		switch {
		case IsList(bl.Type):
			if !prevList && b.Len() > 0 {
				b.WriteString("\n")
			}
			for k := range num {
				if k > bl.Indent {
					delete(num, k)
				}
			}
			marker := "- "
			if bl.Type == Number {
				num[bl.Indent]++
				marker = strconv.Itoa(num[bl.Indent]) + ". "
			} else {
				delete(num, bl.Indent)
			}
			indent := strings.Repeat("  ", bl.Indent)
			text := inlineMD(bl)
			lines := strings.Split(text, "\n")
			b.WriteString(indent + marker + lines[0] + "\n")
			for _, l := range lines[1:] {
				b.WriteString(indent + strings.Repeat(" ", len(marker)) + l + "\n")
			}
		default:
			s := blockMD(bl)
			if s == "" {
				break
			}
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(s)
			b.WriteString("\n")
		}
		prevList = IsList(bl.Type)
	}
	if body := strings.TrimSpace(b.String()); body != "" {
		parts = append(parts, body)
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "\n\n") + "\n"
}

// mdAltEscaper keeps an image description from ending its Markdown early.
var mdAltEscaper = strings.NewReplacer(`\`, `\\`, "[", `\[`, "]", `\]`, "\n", " ")

func blockMD(bl *Block) string {
	switch bl.Type {
	case HR:
		return "---"
	case Image:
		if bl.Image == nil {
			return ""
		}
		return "![" + mdAltEscaper.Replace(bl.Image.Alt) + "](/images/" + bl.Image.ID + ")"
	case Code:
		raw := strings.TrimRight(string(bl.Text), "\n")
		if raw == "" {
			return ""
		}
		fence := "```"
		for strings.Contains(raw, fence) {
			fence += "`"
		}
		return fence + "\n" + raw + "\n" + fence
	}
	text := strings.TrimSpace(inlineMD(bl))
	if text == "" {
		return ""
	}
	switch bl.Type {
	case H1, H2, H3:
		level := int(bl.Type[1] - '0')
		return strings.Repeat("#", level) + " " + strings.ReplaceAll(text, "\n", " ")
	case Quote:
		var out []string
		for _, l := range strings.Split(text, "\n") {
			if strings.TrimSpace(l) == "" {
				out = append(out, ">")
			} else {
				out = append(out, "> "+l)
			}
		}
		return strings.Join(out, "\n")
	}
	return text
}

type mdStyle struct {
	b, i, s, code bool
	href          string
}

// inlineMD writes a block's text with **bold**, *italic*, ~~strike~~,
// `code`, [links](href) and ||spoilers||. A spoiler wraps whole runs, so
// formatting inside one stays inside its pipes.
func inlineMD(bl *Block) string {
	var out strings.Builder
	n := bl.Len()
	for i := 0; i < n; {
		j := i + 1
		for j < n && bl.Styles[j].Spoiler == bl.Styles[i].Spoiler {
			j++
		}
		s := runsMD(bl, i, j)
		if bl.Styles[i].Spoiler && strings.TrimSpace(s) != "" {
			lead := s[:len(s)-len(strings.TrimLeft(s, " \t"))]
			trail := s[len(strings.TrimRight(s, " \t")):]
			s = lead + "||" + strings.TrimSpace(s) + "||" + trail
		}
		out.WriteString(s)
		i = j
	}
	return out.String()
}

// runsMD writes runes [from, to) of a block as Markdown runs.
func runsMD(bl *Block, from, n int) string {
	var out strings.Builder
	for i := from; i < n; {
		st := bl.Styles[i]
		key := mdStyle{st.B, st.I, st.S, st.Code, st.Href}
		j := i + 1
		for j < n {
			s2 := bl.Styles[j]
			if (mdStyle{s2.B, s2.I, s2.S, s2.Code, s2.Href}) != key {
				break
			}
			j++
		}
		out.WriteString(runMD(string(bl.Text[i:j]), key))
		i = j
	}
	return out.String()
}

func runMD(text string, st mdStyle) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	// Markers hug the text; surrounding spaces stay outside.
	lead := text[:len(text)-len(strings.TrimLeft(text, " \t"))]
	trail := text[len(strings.TrimRight(text, " \t")):]
	core := strings.TrimSpace(text)
	if st.code {
		fence := "`"
		for strings.Contains(core, fence) {
			fence += "`"
		}
		if strings.HasPrefix(core, "`") || strings.HasSuffix(core, "`") {
			core = " " + core + " "
		}
		core = fence + core + fence
	}
	if st.s {
		core = "~~" + core + "~~"
	}
	if st.i {
		core = "*" + core + "*"
	}
	if st.b {
		core = "**" + core + "**"
	}
	if st.href != "" {
		core = "[" + core + "](" + linkDest(st.href) + ")"
	}
	return lead + core + trail
}

func linkDest(href string) string {
	if strings.ContainsAny(href, " ()<>") {
		return "<" + strings.NewReplacer("<", "%3C", ">", "%3E").Replace(href) + ">"
	}
	return href
}
