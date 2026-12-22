//go:build shots

package ui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"goaler/desktop/internal/api"
)

// imageServer answers image downloads with a gradient, and takes uploads.
func imageServer(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/images/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Goaler-Features") != "images" {
			t.Error("no X-Goaler-Features header")
		}
		m := image.NewRGBA(image.Rect(0, 0, 480, 320))
		for y := range 320 {
			for x := range 480 {
				m.Set(x, y, color.RGBA{uint8(x / 2), uint8(y / 2), r.PathValue("id")[0] * 2, 255})
			}
		}
		_ = png.Encode(w, m)
	})
	mux.HandleFunc("POST /api/v1/images", func(w http.ResponseWriter, r *http.Request) {
		f, _, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		data, _ := io.ReadAll(f)
		if !bytes.Equal(data, []byte("raw")) {
			t.Errorf("uploaded %q", data)
		}
		_, _ = io.WriteString(w, `{"id":"new","width":480,"height":320,"mime":"image/png"}`)
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func (r *shotRig) settle() {
	for range 6 {
		r.frame(1)
		time.Sleep(50 * time.Millisecond)
	}
}

func TestImageShots(t *testing.T) {
	r := newRig(t, 1000, 720)
	r.u.A.SetServer(imageServer(t).URL)
	r.signIn()
	img := func(id string, w, h int) api.Image { return api.Image{ID: id, Width: w, Height: h} }
	a, b, c := img("a", 480, 320), img("k", 480, 320), img("z", 480, 320)
	n := r.u.A.Today.Notes
	n[0].Images = []api.Image{a}
	n[1].Images = []api.Image{a, b}
	n[2].Images = []api.Image{a, b, c}
	n[3].Images = []api.Image{a, b, c, a, b, c}
	n[4] = api.Note{ID: 5, Color: "default", Images: []api.Image{c}}
	r.settle()
	r.shot("30-image-cards")

	r.u.openNoteDialog(&n[3])
	r.settle()
	r.shot("31-image-dialog")
	r.u.openImage("a")
	r.settle()
	r.shot("32-image-open")
	r.u.dialogs = nil

	r.u.tab = tabNotes
	d := sampleDoc()
	d.Blocks = append([]api.Block{d.Blocks[0], {Type: "image", ImageID: "a", Width: 480, Height: 320}}, d.Blocks[1:]...)
	r.u.notes.open(100, d)
	r.settle()
	r.click(560, 400)
	if i := r.u.notes.cur.d.SelectedImage(); i != 1 {
		t.Fatalf("click selected %d, want the image", i)
	}
	r.shot("33-image-doc")
	r.click(560, 400)
	if len(r.u.dialogs) != 1 {
		t.Fatal("a second click did not open the image")
	}
	r.u.dialogs = nil

	// Upload into the note at the caret, and into one that was closed.
	var got *api.Image
	r.u.A.UploadImage([]byte("raw"), func(i *api.Image) { got = i })
	r.settle()
	if got == nil || got.ID != "new" || got.Width != 480 {
		t.Fatalf("upload gave %+v", got)
	}
	r.u.A.UploadImage([]byte(strings.Repeat("x", api.MaxImageUpload+1)), func(i *api.Image) { got = i })
	if got != nil {
		t.Fatal("an oversized file was sent")
	}
}
