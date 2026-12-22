// Package imaging turns untrusted image uploads into the files Goaler keeps:
// a bounded, upright, metadata-free image and a small thumbnail.
//
// Everything is decoded and encoded again in pure Go, so nothing of the
// upload but its pixels survives (no EXIF, GPS position, comments, color
// profiles or trailing data). Animated GIFs are the one exception: their
// frames are checked one by one and copied, without any metadata blocks.
package imaging

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"runtime"

	"golang.org/x/image/draw"
	"golang.org/x/image/webp"
)

const (
	// MaxUpload is the largest accepted upload.
	MaxUpload = 10 << 20
	// MaxAnimated is the largest animated GIF kept as is.
	MaxAnimated = 5 << 20

	// MaxEdge is the longest edge of a stored image, in pixels.
	MaxEdge = 2048

	// Input bounds, checked before any pixel is decoded.
	maxSourceEdge   = 8192
	maxSourcePixels = 25_000_000

	thumbMaxW = 480
	thumbMaxH = 960

	jpegQuality      = 85
	thumbJPEGQuality = 80
)

var (
	// ErrUnsupported means the data is not a JPEG, PNG, GIF or WebP image,
	// or is a broken one.
	ErrUnsupported = errors.New("unsupported or broken image")
	// ErrTooLarge means the upload has too many bytes.
	ErrTooLarge = errors.New("image too large")
	// ErrDimensions means the image has too many pixels.
	ErrDimensions = errors.New("image has too many pixels")
	// ErrAnimatedTooLarge means an animated GIF is over MaxAnimated or has
	// too many frames.
	ErrAnimatedTooLarge = errors.New("animated GIF too large")
)

// Encoded is one encoded image.
type Encoded struct {
	Data          []byte
	Mime          string
	Width, Height int
}

// Result is a processed upload. Thumb is nil when the full image is already
// small enough to be its own thumbnail.
type Result struct {
	Full  Encoded
	Thumb *Encoded
}

// A decoded 25 MP image takes around 100 MB, so only a few run at a time.
var slots = make(chan struct{}, min(max(runtime.GOMAXPROCS(0), 2), 4))

// Process validates and converts an upload. It waits for a free slot and
// gives up when ctx ends first.
func Process(ctx context.Context, raw []byte) (res *Result, err error) {
	if len(raw) > MaxUpload {
		return nil, ErrTooLarge
	}
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	// A decoder tripping over a crafted file must not take the request's
	// goroutine with it.
	defer func() {
		if p := recover(); p != nil {
			res, err = nil, fmt.Errorf("%w: decoder panic: %v", ErrUnsupported, p)
		}
	}()

	// The type comes from the bytes, never from the client's claim.
	mime := http.DetectContentType(raw)
	var (
		config func([]byte) (image.Config, error)
		decode func([]byte) (image.Image, error)
	)
	switch mime {
	case "image/jpeg":
		config = func(b []byte) (image.Config, error) { return jpeg.DecodeConfig(bytes.NewReader(b)) }
		decode = func(b []byte) (image.Image, error) { return jpeg.Decode(bytes.NewReader(b)) }
	case "image/png":
		config = func(b []byte) (image.Config, error) { return png.DecodeConfig(bytes.NewReader(b)) }
		decode = func(b []byte) (image.Image, error) { return png.Decode(bytes.NewReader(b)) }
	case "image/gif":
		config = func(b []byte) (image.Config, error) { return gif.DecodeConfig(bytes.NewReader(b)) }
		decode = func(b []byte) (image.Image, error) { return gif.Decode(bytes.NewReader(b)) }
	case "image/webp":
		config = webpConfig
		decode = func(b []byte) (image.Image, error) { return webp.Decode(bytes.NewReader(b)) }
	default:
		return nil, ErrUnsupported
	}

	cfg, err := config(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	if err := checkSize(cfg.Width, cfg.Height); err != nil {
		return nil, err
	}

	if mime == "image/gif" {
		clean, frames, err := cleanGIF(raw)
		if err != nil {
			return nil, err
		}
		if frames > 1 {
			return animated(clean, cfg)
		}
		raw = clean
	}

	src, err := decode(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	opaque := isOpaque(src)
	img := orient(fit(src, MaxEdge, MaxEdge), orientation(mime, raw))

	full, err := encode(img, opaque, jpegQuality)
	if err != nil {
		return nil, err
	}
	res = &Result{Full: *full}
	if full.Width > thumbMaxW || full.Height > thumbMaxH {
		if res.Thumb, err = encode(fit(img, thumbMaxW, thumbMaxH), opaque, thumbJPEGQuality); err != nil {
			return nil, err
		}
	}
	return res, nil
}

func checkSize(w, h int) error {
	if w <= 0 || h <= 0 {
		return ErrUnsupported
	}
	if w > maxSourceEdge || h > maxSourceEdge || w*h > maxSourcePixels {
		return ErrDimensions
	}
	return nil
}

func isOpaque(img image.Image) bool {
	o, ok := img.(interface{ Opaque() bool })
	return ok && o.Opaque()
}

// fit copies img, scaled down to fit maxW x maxH when it is larger.
func fit(img image.Image, maxW, maxH int) *image.RGBA {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w > maxW || h > maxH {
		if w*maxH > h*maxW {
			w, h = maxW, max((h*maxW+w/2)/w, 1)
		} else {
			w, h = max((w*maxH+h/2)/h, 1), maxH
		}
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	if w == b.Dx() && h == b.Dy() {
		draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Src)
	} else {
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
	}
	return dst
}

func encode(img *image.RGBA, opaque bool, quality int) (*Encoded, error) {
	out := &Encoded{Mime: "image/png", Width: img.Bounds().Dx(), Height: img.Bounds().Dy()}
	var buf bytes.Buffer
	var err error
	if opaque {
		out.Mime = "image/jpeg"
		err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality})
	} else {
		err = png.Encode(&buf, img)
	}
	if err != nil {
		return nil, fmt.Errorf("encode image: %w", err)
	}
	out.Data = buf.Bytes()
	return out, nil
}

// animated keeps a checked GIF, with its first frame as the thumbnail.
func animated(clean []byte, cfg image.Config) (*Result, error) {
	if len(clean) > MaxAnimated {
		return nil, ErrAnimatedTooLarge
	}
	first, err := gif.Decode(bytes.NewReader(clean))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	// A frame can cover less than the whole canvas.
	canvas := image.NewRGBA(image.Rect(0, 0, cfg.Width, cfg.Height))
	draw.Draw(canvas, first.Bounds(), first, first.Bounds().Min, draw.Src)
	thumb, err := encode(fit(canvas, thumbMaxW, thumbMaxH), canvas.Opaque(), thumbJPEGQuality)
	if err != nil {
		return nil, err
	}
	return &Result{
		Full:  Encoded{Data: clean, Mime: "image/gif", Width: cfg.Width, Height: cfg.Height},
		Thumb: thumb,
	}, nil
}
