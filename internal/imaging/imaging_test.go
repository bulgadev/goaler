package imaging

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
)

var (
	red  = color.RGBA{220, 30, 30, 255}
	blue = color.RGBA{30, 30, 220, 255}
)

// halves is a w x h image, red above and blue below.
func halves(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			if y < h/2 {
				img.Set(x, y, red)
			} else {
				img.Set(x, y, blue)
			}
		}
	}
	return img
}

func jpegBytes(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func pngBytes(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// tiff is an EXIF body with an orientation tag and some private text.
func tiff(o uint16) []byte {
	b := []byte("MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01")
	b = binary.BigEndian.AppendUint16(b, o)
	return append(b, "\x00\x00\x00\x00\x00\x00GPS-SECRET"...)
}

// withEXIF inserts an APP1 segment right after the JPEG's start marker.
func withEXIF(j []byte, o uint16) []byte {
	body := append([]byte("Exif\x00\x00"), tiff(o)...)
	seg := binary.BigEndian.AppendUint16([]byte{0xFF, 0xE1}, uint16(len(body)+2))
	return append(append(append([]byte{0xFF, 0xD8}, seg...), body...), j[2:]...)
}

func mustProcess(t *testing.T, raw []byte) *Result {
	t.Helper()
	res, err := Process(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func isRed(c color.Color) bool  { r, _, b, _ := c.RGBA(); return r > 2*b }
func isBlue(c color.Color) bool { r, _, b, _ := c.RGBA(); return b > 2*r }

func TestOrientationAppliedAndMetadataStripped(t *testing.T) {
	// The corners (top left, top right, bottom left, bottom right) of each
	// result, from a source with red on top.
	want := map[uint16]string{1: "rrbb", 2: "rrbb", 3: "bbrr", 4: "bbrr", 5: "rbrb", 6: "brbr", 7: "brbr", 8: "rbrb"}
	src := jpegBytes(t, halves(80, 40))
	for o, corners := range want {
		raw := withEXIF(src, o)
		if !bytes.Contains(raw, []byte("GPS-SECRET")) {
			t.Fatal("test image has no metadata")
		}
		res := mustProcess(t, raw)
		if res.Full.Mime != "image/jpeg" || bytes.Contains(res.Full.Data, []byte("GPS-SECRET")) || bytes.Contains(res.Full.Data, []byte("Exif")) {
			t.Fatalf("orientation %d: metadata survived (%s)", o, res.Full.Mime)
		}
		w, h := 80, 40
		if o >= 5 {
			w, h = 40, 80
		}
		if res.Full.Width != w || res.Full.Height != h {
			t.Fatalf("orientation %d: %dx%d", o, res.Full.Width, res.Full.Height)
		}
		img, err := jpeg.Decode(bytes.NewReader(res.Full.Data))
		if err != nil {
			t.Fatal(err)
		}
		for i, p := range []image.Point{{3, 3}, {w - 4, 3}, {3, h - 4}, {w - 4, h - 4}} {
			c := img.At(p.X, p.Y)
			if corners[i] == 'r' && !isRed(c) || corners[i] == 'b' && !isBlue(c) {
				t.Errorf("orientation %d corner %d = %v, want %c", o, i, c, corners[i])
			}
		}
	}
}

// Every orientation moves a distinct pixel where the EXIF table says.
func TestOrientMirrors(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 3, 2))
	src.Set(0, 0, red) // the first pixel stored
	at := map[int]image.Point{1: {0, 0}, 2: {2, 0}, 3: {2, 1}, 4: {0, 1}, 5: {0, 0}, 6: {1, 0}, 7: {1, 2}, 8: {0, 2}}
	for o, p := range at {
		if got := orient(src, o); got.RGBAAt(p.X, p.Y) != red {
			t.Errorf("orientation %d: first pixel is not at %v", o, p)
		}
	}
}

func TestDownscaleAndThumbnail(t *testing.T) {
	res := mustProcess(t, jpegBytes(t, halves(3000, 1500)))
	if res.Full.Width != 2048 || res.Full.Height != 1024 {
		t.Fatalf("full = %dx%d", res.Full.Width, res.Full.Height)
	}
	if res.Thumb == nil || res.Thumb.Width != 480 || res.Thumb.Height != 240 || res.Thumb.Mime != "image/jpeg" {
		t.Fatalf("thumb = %+v", res.Thumb)
	}
	small := mustProcess(t, jpegBytes(t, halves(100, 60)))
	if small.Full.Width != 100 || small.Thumb != nil {
		t.Fatalf("small image was resized or got a thumbnail: %+v", small)
	}
	tall := mustProcess(t, pngBytes(t, halves(300, 5000)))
	if tall.Full.Height != 2048 || tall.Thumb == nil || tall.Thumb.Height != 960 {
		t.Fatalf("tall = %+v", tall)
	}
}

func TestTransparencyStaysPNG(t *testing.T) {
	img := halves(600, 40)
	img.Set(0, 0, color.RGBA{})
	res := mustProcess(t, pngBytes(t, img))
	if res.Full.Mime != "image/png" || res.Thumb == nil || res.Thumb.Mime != "image/png" {
		t.Fatalf("transparent image became %s / %+v", res.Full.Mime, res.Thumb)
	}
	out, err := png.Decode(bytes.NewReader(res.Full.Data))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, a := out.At(0, 0).RGBA(); a != 0 {
		t.Fatal("transparency lost")
	}
	if res := mustProcess(t, pngBytes(t, halves(40, 40))); res.Full.Mime != "image/jpeg" {
		t.Fatalf("opaque PNG became %s", res.Full.Mime)
	}
}

func TestRejectsNonImages(t *testing.T) {
	valid := pngBytes(t, halves(40, 40))
	for name, raw := range map[string][]byte{
		"empty":     nil,
		"text":      []byte("hello there"),
		"html":      []byte("<!doctype html><script>alert(1)</script>"),
		"svg":       []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		"svg xml":   []byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg"/>`),
		"pdf":       []byte("%PDF-1.4\n"),
		"bmp":       append([]byte("BM"), make([]byte, 100)...),
		"truncated": valid[:len(valid)/2],
		"header":    []byte("\x89PNG\r\n\x1a\n"),
	} {
		if _, err := Process(context.Background(), raw); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Process(context.Background(), make([]byte, MaxUpload+1)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("oversized: %v", err)
	}
}

// pngClaiming is a small file whose header claims w x h pixels.
func pngClaiming(t *testing.T, w, h uint32) []byte {
	b := pngBytes(t, halves(4, 4))
	binary.BigEndian.PutUint32(b[16:], w)
	binary.BigEndian.PutUint32(b[20:], h)
	binary.BigEndian.PutUint32(b[29:], crc32.ChecksumIEEE(b[12:29]))
	return b
}

func TestRejectsDecompressionBombs(t *testing.T) {
	for _, d := range [][2]uint32{{60000, 60000}, {8193, 1}, {6000, 5000}} {
		if _, err := Process(context.Background(), pngClaiming(t, d[0], d[1])); !errors.Is(err, ErrDimensions) {
			t.Errorf("%v: %v", d, err)
		}
	}

	// A WebP whose canvas is tiny but whose frame is not.
	w := webpSample(t)
	if mustProcess(t, w).Full.Width != 1 {
		t.Fatal("sample WebP does not decode")
	}
	frame := w[12:]
	vp8x := append([]byte("VP8X\x0a\x00\x00\x00"), 0, 0, 0, 0, 9, 0, 0, 9, 0, 0) // 10 x 10 canvas
	body := append(append([]byte("WEBP"), vp8x...), frame...)
	bomb := append(binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(len(body))), body...)
	if _, err := Process(context.Background(), bomb); !errors.Is(err, ErrUnsupported) {
		t.Errorf("WebP with two sizes: %v", err)
	}
}

// webpSample is a 1x1 lossy WebP.
func webpSample(t *testing.T) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString("UklGRiIAAABXRUJQVlA4IBYAAAAwAQCdASoBAAEADsD+JaQAA3AAAAAA")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestWebPOrientation(t *testing.T) {
	b := webpSample(t)
	exif := tiff(6)
	if len(exif)%2 == 1 {
		exif = append(exif, 0)
	}
	b = append(b, "EXIF"...)
	b = append(binary.LittleEndian.AppendUint32(b, uint32(len(exif))), exif...)
	if o := orientation("image/webp", b); o != 6 {
		t.Fatalf("orientation = %d", o)
	}
	for i := range b { // never panics on cut files
		orientation("image/webp", b[:i])
	}
	j := withEXIF(jpegBytes(t, halves(8, 8)), 6)
	for i := range 60 {
		orientation("image/jpeg", j[:i])
	}
}

func animation(t *testing.T, w, h, frames int) []byte {
	t.Helper()
	g := &gif.GIF{}
	pal := color.Palette{color.Transparent, red, blue}
	for i := range frames {
		p := image.NewPaletted(image.Rect(0, 0, w, h), pal)
		for j := range p.Pix {
			p.Pix[j] = uint8(1 + i%2)
		}
		g.Image = append(g.Image, p)
		g.Delay = append(g.Delay, 7)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, g); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestAnimatedGIF(t *testing.T) {
	raw := animation(t, 600, 300, 3)
	comment := "\x21\xFE\x0ASECRETNOTE\x00"
	at := 13 + 3<<(raw[10]&7+1)
	if raw[10]&0x80 == 0 {
		at = 13
	}
	dirty := append(append(append([]byte{}, raw[:at]...), comment...), raw[at:]...)
	dirty = append(dirty, "TRAILINGDATA"...)
	res := mustProcess(t, dirty)
	if res.Full.Mime != "image/gif" || res.Full.Width != 600 {
		t.Fatalf("animation became %s %d", res.Full.Mime, res.Full.Width)
	}
	if bytes.Contains(res.Full.Data, []byte("SECRETNOTE")) || bytes.Contains(res.Full.Data, []byte("TRAILING")) {
		t.Fatal("GIF metadata survived")
	}
	g, err := gif.DecodeAll(bytes.NewReader(res.Full.Data))
	if err != nil || len(g.Image) != 3 || g.Delay[0] != 7 || g.LoopCount != 0 {
		t.Fatalf("clean GIF: %v, %+v", err, g)
	}
	if res.Thumb == nil || res.Thumb.Mime != "image/jpeg" || res.Thumb.Width != 480 {
		t.Fatalf("thumb = %+v", res.Thumb)
	}

	if one := mustProcess(t, animation(t, 20, 20, 1)); one.Full.Mime == "image/gif" {
		t.Fatal("a still GIF should be converted")
	}
	// Few bytes, billions of pixels.
	if _, err := Process(context.Background(), animation(t, 4000, 4000, 16)); !errors.Is(err, ErrAnimatedTooLarge) {
		t.Fatalf("GIF bomb: %v", err)
	}
	if _, err := Process(context.Background(), raw[:len(raw)/2]); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("cut GIF: %v", err)
	}
	for i := range min(len(raw), 900) {
		_, _ = Process(context.Background(), raw[:i])
	}
}

func TestProcessHonorsContext(t *testing.T) {
	for range cap(slots) {
		slots <- struct{}{}
	}
	defer func() {
		for range cap(slots) {
			<-slots
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Process(ctx, []byte(strings.Repeat("x", 10))); !errors.Is(err, context.Canceled) {
		t.Fatalf("busy with a finished request: %v", err)
	}
}
