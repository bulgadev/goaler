// Package ui is the desktop app's interface, drawn with Gio. It follows the
// web app's look (internal/web/static/app.css): white ground, grey ink, one
// yellow accent, Roboto.
package ui

import (
	_ "embed"
	"image/color"

	"gioui.org/font"
	"gioui.org/font/opentype"
	"gioui.org/text"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/gomonobold"
	"golang.org/x/image/font/gofont/gomonoitalic"
)

func rgb(v uint32) color.NRGBA {
	return color.NRGBA{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v), A: 0xff}
}

func argb(v uint32) color.NRGBA {
	return color.NRGBA{A: uint8(v >> 24), R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v)}
}

// The web app's tokens.
var (
	cBg         = rgb(0xffffff)
	cInk        = rgb(0x202124)
	cMuted      = rgb(0x5f6368)
	cFaint      = rgb(0x80868b)
	cLine       = rgb(0xe0e0e0)
	cHover      = rgb(0xf1f3f4)
	cAccent     = rgb(0xfbbc04)
	cAccentSoft = rgb(0xfef7e0)
	cChip       = rgb(0xfeefc3)
	cChipLine   = rgb(0xf6d57a)
	cDanger     = rgb(0xc5221f)
	cDangerSoft = rgb(0xfce8e6)
	cLink       = rgb(0x1a73e8)
	cMark       = rgb(0xfff59d)
	cSpoiler    = rgb(0xdadce0)
	cSidebar    = rgb(0xfafafa)
	cPlace      = rgb(0xbdc1c6)
	cPage       = rgb(0xf8f9fa)
	cKeyBg      = argb(0x143c3c43)
	cKeyDown    = argb(0x473c3c43)
	cIconHover  = argb(0x1f5f6368)
	cScrim      = argb(0x8c202124)
	cSelection  = argb(0x66fbbc04)
	cSelBlur    = argb(0x40bdc1c6)
	cOkBg       = rgb(0xe6f4ea)
	cOkInk      = rgb(0x137333)
	cErrInk     = rgb(0xa50e0e)
	cWarnInk    = rgb(0x7a4f01)
)

// NoteColors are the sticky note colors, in the web's order.
var NoteColors = []struct {
	Name string
	C    color.NRGBA
}{
	{"default", rgb(0xffffff)},
	{"red", rgb(0xfaafa8)},
	{"orange", rgb(0xf39f76)},
	{"yellow", rgb(0xfff8b8)},
	{"green", rgb(0xe2f6d3)},
	{"teal", rgb(0xb4ddd3)},
	{"blue", rgb(0xd4e4ed)},
	{"purple", rgb(0xd3bfdb)},
	{"pink", rgb(0xf6e2dd)},
}

func noteColor(name string) color.NRGBA {
	for _, c := range NoteColors {
		if c.Name == name {
			return c.C
		}
	}
	return cBg
}

// Static Roboto instances cut from the web app's variable font (Gio can't
// select weights inside a variable font), plus Go Mono for code. System
// fonts stay on as a fallback for emoji and other scripts.
var (
	//go:embed fonts/Roboto-Regular.ttf
	robotoRegular []byte
	//go:embed fonts/Roboto-Medium.ttf
	robotoMedium []byte
	//go:embed fonts/Roboto-SemiBold.ttf
	robotoSemiBold []byte
	//go:embed fonts/Roboto-Bold.ttf
	robotoBold []byte
)

const (
	sans font.Typeface = "Roboto"
	mono font.Typeface = "Go Mono"
)

func collection() []font.FontFace {
	var out []font.FontFace
	add := func(data []byte, f font.Font) {
		face, err := opentype.Parse(data)
		if err != nil {
			return
		}
		out = append(out, font.FontFace{Font: f, Face: face})
	}
	add(robotoRegular, font.Font{Typeface: sans, Weight: font.Normal})
	add(robotoMedium, font.Font{Typeface: sans, Weight: font.Medium})
	add(robotoSemiBold, font.Font{Typeface: sans, Weight: font.SemiBold})
	add(robotoBold, font.Font{Typeface: sans, Weight: font.Bold})
	add(gomono.TTF, font.Font{Typeface: mono})
	add(gomonobold.TTF, font.Font{Typeface: mono, Weight: font.Bold})
	add(gomonoitalic.TTF, font.Font{Typeface: mono, Style: font.Italic})
	return out
}

// NewShaper is the app's text shaper (one per window).
func NewShaper() *text.Shaper {
	return text.NewShaper(text.WithCollection(collection()))
}
