package ui

import (
	"bytes"
	"image"
	"image/color"
	_ "image/gif" // the server sends JPEG, PNG and GIF
	_ "image/jpeg"
	_ "image/png"
	"io"
	"time"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/x/explorer"
	"golang.org/x/image/draw"

	"goaler/desktop/internal/api"
	"goaler/desktop/internal/doc"
)

// ---- cache ----

// imageCache downloads and decodes images when they are first drawn, and
// keeps the recently drawn ones ready for the GPU. Memory only: image files
// never touch this computer's disk.
type imageCache struct {
	u     *UI
	m     map[imageKey]*cachedImage
	bytes int
	slots chan struct{} // limits parallel downloads
}

type imageKey struct {
	id    string
	thumb bool
}

type cachedImage struct {
	op    paint.ImageOp
	size  image.Point
	ready bool
	used  time.Time
	retry time.Time // after a failed download
}

const (
	imageCacheBytes = 160 << 20
	maxTexture      = 4096
)

func newImageCache(u *UI) *imageCache {
	return &imageCache{u: u, m: map[imageKey]*cachedImage{}, slots: make(chan struct{}, 4)}
}

// get is the image if it is ready; otherwise it starts loading, and a new
// frame comes once it is.
func (c *imageCache) get(gtx C, k imageKey) *cachedImage {
	e := c.m[k]
	if e != nil {
		e.used = gtx.Now
		if e.ready {
			return e
		}
		if e.retry.IsZero() {
			return nil
		}
		if gtx.Now.Before(e.retry) {
			gtx.Execute(op.InvalidateCmd{At: e.retry})
			return nil
		}
		e.retry = time.Time{}
	} else {
		e = &cachedImage{used: gtx.Now}
		c.m[k] = e
	}
	a := c.u.A
	go func() {
		c.slots <- struct{}{}
		img, err := func() (*image.RGBA, error) {
			defer func() { <-c.slots }()
			data, err := a.API.Image(k.id, k.thumb)
			if err != nil {
				return nil, err
			}
			return decodeImage(data)
		}()
		a.Post(func() {
			if err != nil {
				a.SessionRejected(err)
				wait := 15 * time.Second
				if !api.IsOffline(err) {
					wait = 5 * time.Minute // gone or broken: hardly worth asking
				}
				e.retry = time.Now().Add(wait)
				return
			}
			c.add(e, img)
		})
	}()
	return nil
}

func (c *imageCache) add(e *cachedImage, img *image.RGBA) {
	e.op, e.size, e.ready = paint.NewImageOp(img), img.Bounds().Size(), true
	c.bytes += 4 * e.size.X * e.size.Y
	// Drop the longest unseen, but nothing on screen: it would come right back.
	for c.bytes > imageCacheBytes {
		var key imageKey
		var old *cachedImage
		for k, x := range c.m {
			if x != e && x.ready && (old == nil || x.used.Before(old.used)) {
				key, old = k, x
			}
		}
		if old == nil || e.used.Sub(old.used) < 2*time.Second {
			return
		}
		c.bytes -= 4 * old.size.X * old.size.Y
		delete(c.m, key)
	}
}

// decodeImage decodes an image file (the first frame of an animation) into
// a size any GPU takes.
func decodeImage(data []byte) (*image.RGBA, error) {
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if m := max(w, h); m > maxTexture {
		w, h = max(1, w*maxTexture/m), max(1, h*maxTexture/m)
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	if w == b.Dx() && h == b.Dy() {
		draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	} else {
		draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)
	}
	return dst, nil
}

// draw fills r with an image, cropping what doesn't fit; gray until it loads.
func (c *imageCache) draw(gtx C, r image.Rectangle, rad int, id string, thumb bool) {
	if r.Empty() {
		return
	}
	defer clipRRect(gtx, r, rad).Pop()
	e := c.get(gtx, imageKey{id, thumb})
	if e == nil && !thumb {
		e = c.m[imageKey{id, true}] // the thumbnail, if a card already has it
		if e != nil && !e.ready {
			e = nil
		}
	}
	if e == nil {
		fill(gtx, r, argb(0x145f6368))
		return
	}
	s := max(float32(r.Dx())/float32(e.size.X), float32(r.Dy())/float32(e.size.Y))
	off := f32.Pt(
		float32(r.Min.X)+(float32(r.Dx())-s*float32(e.size.X))/2,
		float32(r.Min.Y)+(float32(r.Dy())-s*float32(e.size.Y))/2,
	)
	defer op.Affine(f32.Affine2D{}.Scale(f32.Point{}, f32.Pt(s, s)).Offset(off)).Push(gtx.Ops).Pop()
	defer clip.Rect{Max: e.size}.Push(gtx.Ops).Pop()
	e.op.Add(gtx.Ops)
	paint.PaintOp{}.Add(gtx.Ops)
}

// imageSize is an image's size in a note: its own, shrunk to fit the width.
func imageSize(gtx C, ref *doc.ImageRef, width int) image.Point {
	if ref == nil || ref.W <= 0 || ref.H <= 0 {
		return image.Pt(width, gtx.Dp(200))
	}
	w := gtx.Metric.PxPerDp * float32(ref.W)
	s := min(1, float32(width)/w)
	return image.Pt(max(1, int(w*s)), max(1, int(gtx.Metric.PxPerDp*float32(ref.H)*s)))
}

// ---- picking files ----

// pickImages asks for image files; got runs on the UI goroutine.
func (u *UI) pickImages(got func([][]byte)) {
	if u.Exp == nil {
		return
	}
	go func() {
		files, err := u.Exp.ChooseFiles(".jpg", ".jpeg", ".png", ".gif", ".webp")
		var out [][]byte
		for _, f := range files {
			if f == nil {
				continue
			}
			data, rerr := io.ReadAll(io.LimitReader(f, api.MaxImageUpload+1))
			f.Close()
			if rerr != nil {
				err = rerr
				continue
			}
			out = append(out, data)
		}
		u.A.Post(func() {
			if err != nil && err != explorer.ErrUserDecline {
				u.A.Say("Could not open the image.")
			}
			if len(out) > 0 {
				got(out)
			}
		})
	}()
}

// ---- full size view ----

func (u *UI) openImage(id string) {
	var btn Btn
	var dlg *Dialog
	size := image.Pt(0, 0)
	dlg = u.OpenDialog(&Dialog{Width: 4096, Dismiss: func() { u.CloseDialog(dlg) }, Content: func(gtx C) D {
		if btn.Clicked(gtx) {
			u.CloseDialog(dlg)
		}
		if e := u.images.get(gtx, imageKey{id, false}); e != nil {
			size = e.size
		}
		area := gtx.Constraints.Max
		show := image.Pt(gtx.Dp(120), gtx.Dp(120))
		if size.X > 0 {
			s := min(gtx.Metric.PxPerDp, float32(area.X)/float32(size.X), float32(area.Y)/float32(size.Y))
			show = image.Pt(max(1, int(s*float32(size.X))), max(1, int(s*float32(size.Y))))
		}
		return btn.layout(gtx, 0, func(gtx C, _, _ float32) D {
			u.images.draw(gtx, image.Rectangle{Max: show}, 0, id, false)
			return D{Size: show}
		})
	}})
}

// ---- sticky notes ----

// maxCardImages is how many of a note's images its card shows.
const maxCardImages = 4

// noteImages is the strip on top of a card, laid out like the web's.
func (u *UI) noteImages(gtx C, images []api.Image) D {
	n := min(len(images), maxCardImages)
	if n == 0 {
		return D{}
	}
	w := gtx.Constraints.Max.X
	g := gtx.Dp(2)
	l, r := (w-g)/2, (w-g)/2+g // left cells end at l, right ones start at r
	var cells []image.Rectangle
	switch n {
	case 1:
		h := w
		if i := images[0]; i.Width > 0 && i.Height > 0 {
			h = max(1, w*i.Height/i.Width)
		}
		cells = []image.Rectangle{image.Rect(0, 0, w, min(h, gtx.Dp(360)))}
	case 2:
		h := l * 5 / 4
		cells = []image.Rectangle{image.Rect(0, 0, l, h), image.Rect(r, 0, w, h)}
	case 3:
		h := w * 10 / 16
		cells = []image.Rectangle{image.Rect(0, 0, w, h), image.Rect(0, h+g, l, h+g+l), image.Rect(r, h+g, w, h+g+l)}
	default:
		cells = []image.Rectangle{image.Rect(0, 0, l, l), image.Rect(r, 0, w, l), image.Rect(0, r, l, r+l), image.Rect(r, r, w, r+l)}
	}
	for i, c := range cells {
		u.images.draw(gtx, c, 0, images[i].ID, true)
	}
	last := cells[n-1]
	if more := len(images) - n; more > 0 {
		fill(gtx, last, color.NRGBA{R: 32, G: 33, B: 36, A: 128})
		c, d := rec(gtx, func(gtx C) D { return txt(20, font.Medium, cBg).Layout(gtx, "+"+itoa(more)) })
		at(gtx, last.Min.Add(last.Size().Sub(d.Size).Div(2)), c)
	}
	return D{Size: image.Pt(w, last.Max.Y)}
}

// sheetImage is an image in the note popup.
type sheetImage struct {
	img     api.Image
	busy    bool // still uploading
	open    Btn
	removeB Btn
}

func (d *noteDialog) uploading() bool {
	for _, si := range d.images {
		if si.busy {
			return true
		}
	}
	return false
}

func (d *noteDialog) drop(si *sheetImage) {
	kept := make([]*sheetImage, 0, len(d.images))
	for _, x := range d.images {
		if x != si {
			kept = append(kept, x)
		}
	}
	d.images = kept
}

func (d *noteDialog) addImages() {
	d.u.pickImages(func(files [][]byte) {
		if d.done {
			return
		}
		if room := api.MaxNoteImages - len(d.images); len(files) > room {
			d.u.A.Say("A note can hold up to " + itoa(api.MaxNoteImages) + " images.")
			files = files[:max(room, 0)]
		}
		for _, data := range files {
			si := &sheetImage{busy: true}
			d.images = append(d.images, si)
			d.u.A.UploadImage(data, func(img *api.Image) {
				si.busy = false
				if img == nil {
					d.drop(si)
				} else {
					si.img = *img
				}
				if d.done && !d.deleted && !d.uploading() {
					d.save()
				}
			})
		}
	})
}

// imageList shows the attached images in rows; a click opens one.
func (d *noteDialog) imageList(gtx C) D {
	for _, si := range d.images {
		if si.removeB.Clicked(gtx) {
			d.drop(si)
			break
		}
		if si.open.Clicked(gtx) && !si.busy {
			d.u.openImage(si.img.ID)
		}
	}
	if len(d.images) == 0 {
		return D{}
	}
	w := gtx.Constraints.Max.X
	h, g := gtx.Dp(120), gtx.Dp(8)
	type tile struct {
		si *sheetImage
		r  image.Rectangle
	}
	var tiles []tile
	x, y := 0, 0
	for _, si := range d.images {
		tw := h
		if si.img.Height > 0 {
			tw = min(max(h*si.img.Width/si.img.Height, gtx.Dp(72)), w)
		}
		if x > 0 && x+tw > w {
			x, y = 0, y+h+g
		}
		tiles = append(tiles, tile{si, image.Rect(x, y, x+tw, y+h)})
		x += tw + g
	}
	total := image.Pt(w, y+h)
	return layout.Inset{Top: 4, Bottom: 8}.Layout(gtx, func(gtx C) D {
		gtx.Constraints = layout.Exact(image.Pt(w, min(total.Y, d.u.win.Y*2/5)))
		return d.imgView.Layout(gtx, func(gtx C) D {
			for _, t := range tiles {
				size := t.r.Size()
				at(gtx, t.r.Min, recOnly(gtx, func(gtx C) D { return d.tile(gtx, t.si, size) }))
			}
			return D{Size: total}
		})
	})
}

func (d *noteDialog) tile(gtx C, si *sheetImage, size image.Point) D {
	r := image.Rectangle{Max: size}
	if si.busy {
		rrect(gtx, r, gtx.Dp(8), argb(0x145f6368))
		centerIn(gtx, size, func(gtx C) D { return Spinner(gtx, 24, cFaint) })
	} else {
		si.open.layout(gtx, 0, func(gtx C, _, _ float32) D {
			d.u.images.draw(gtx, r, gtx.Dp(8), si.img.ID, true)
			return D{Size: size}
		})
	}
	c, cd := rec(gtx, func(gtx C) D {
		return IconButton(gtx, &si.removeB, icClose, IconStyle{Size: 28, Icon: 16, Color: cBg, Hover: cBg, Bg: color.NRGBA{R: 32, G: 33, B: 36, A: 166}})
	})
	at(gtx, image.Pt(size.X-cd.Size.X-gtx.Dp(6), gtx.Dp(6)), c)
	return D{Size: size}
}
