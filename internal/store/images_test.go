package store

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"goaler/internal/imaging"
)

var testCtx = context.Background()

func testPNG(t testing.TB, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 0xFF
	}
	img.Set(0, 0, color.RGBA{200, 0, 0, 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func addImage(t *testing.T, us *UserStore, w, h int) *Image {
	t.Helper()
	img, err := us.AddImage(testCtx, testPNG(t, w, h))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func blobFiles(t *testing.T, s *Store) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(s.blobDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, p)
		}
		return nil
	})
	return out
}

func orphaned(t *testing.T, s *Store, id string) bool {
	t.Helper()
	var o bool
	if err := s.db.QueryRow(`SELECT orphaned_at IS NOT NULL FROM images WHERE id=?`, id).Scan(&o); err != nil {
		t.Fatalf("image %s: %v", id, err)
	}
	return o
}

func figure(id string) string {
	return `<figure class="doc-img" data-image-id="` + id + `"><img src="/images/` + id + `" alt="" width="60" height="40" loading="lazy"></figure>`
}

func TestImageStoredEncryptedAndScoped(t *testing.T) {
	s, us, _ := newTestStore(t)
	_, bob := newEncryptedUser(t, s, "bob", "", "UTC")

	img := addImage(t, us, 900, 300)
	if !ValidImageID(img.ID) || img.Mime != "image/jpeg" || img.Width != 900 || !img.HasThumb || img.ThumbW != 480 || img.ThumbH != 160 {
		t.Fatalf("image = %+v", img)
	}
	got, err := us.Image(img.ID)
	if err != nil || !reflect.DeepEqual(got, img) {
		t.Fatalf("Image = %+v, %v, want %+v", got, err, img)
	}

	files := blobFiles(t, s)
	if len(files) != 2 {
		t.Fatalf("files = %v", files)
	}
	var onDisk int64
	for _, f := range files {
		b, _ := os.ReadFile(f)
		onDisk += int64(len(b))
		if bytes.Contains(b, []byte("JFIF")) || bytes.HasPrefix(b, []byte{0xFF, 0xD8}) {
			t.Fatalf("%s is not encrypted", f)
		}
		if info, _ := os.Stat(f); info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %v", f, info.Mode())
		}
	}
	if used, err := us.ImageStorage(); err != nil || used != onDisk || img.SizeBytes != onDisk {
		t.Fatalf("storage = %d, size %d, on disk %d (%v)", used, img.SizeBytes, onDisk, err)
	}
	var meta string
	if err := s.db.QueryRow(`SELECT meta FROM images`).Scan(&meta); err != nil || !strings.HasPrefix(meta, "enc:v1:") {
		t.Fatalf("meta = %q, %v", meta, err)
	}

	full, mime, err := us.ImageData(img.ID, false)
	if err != nil || mime != "image/jpeg" || !bytes.HasPrefix(full, []byte{0xFF, 0xD8}) {
		t.Fatalf("ImageData: %s, %v", mime, err)
	}
	thumb, _, err := us.ImageData(img.ID, true)
	if err != nil || bytes.Equal(thumb, full) {
		t.Fatalf("thumbnail: %v", err)
	}

	// Not Bob's, not without the key, and not under a made-up path.
	if _, _, err := bob.ImageData(img.ID, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob reads alice's image: %v", err)
	}
	if _, _, err := s.ForUser(us.userID, "UTC", nil).ImageData(img.ID, false); !errors.Is(err, ErrLocked) {
		t.Fatalf("read without the key: %v", err)
	}
	if _, err := s.ForUser(us.userID, "UTC", nil).AddImage(testCtx, testPNG(t, 4, 4)); !errors.Is(err, ErrLocked) {
		t.Fatalf("upload without the key: %v", err)
	}
	for _, id := range []string{"", "x", "../../../../etc/passwd", "..%2f..%2f..%2f..%2fetc%2f", strings.Repeat("A", 22)} {
		if _, _, err := us.ImageData(id, false); !errors.Is(err, ErrNotFound) {
			t.Fatalf("ImageData(%q): %v", id, err)
		}
	}
	// Swapping the files of one image fails authentication.
	if err := os.Rename(s.blobPath(img.ID, "thumb"), s.blobPath(img.ID, "blob")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := us.ImageData(img.ID, false); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("swapped file: %v", err)
	}
}

func TestImageRejectionsLeaveNothing(t *testing.T) {
	s, us, _ := newTestStore(t)
	for _, raw := range [][]byte{[]byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), []byte("text"), nil} {
		if _, err := us.AddImage(testCtx, raw); !errors.Is(err, imaging.ErrUnsupported) {
			t.Fatalf("%q: %v", raw, err)
		}
	}
	first := addImage(t, us, 50, 50)
	s.SetMaxUserStorage(first.SizeBytes + 10)
	if _, err := us.AddImage(testCtx, testPNG(t, 50, 50)); !errors.Is(err, ErrQuota) {
		t.Fatalf("over quota: %v", err)
	}
	s.SetMaxUserStorage(first.SizeBytes)
	if _, err := us.AddImage(testCtx, testPNG(t, 50, 50)); !errors.Is(err, ErrQuota) {
		t.Fatalf("quota used up: %v", err)
	}
	if f := blobFiles(t, s); len(f) != 1 {
		t.Fatalf("files after rejected uploads: %v", f)
	}
	// The quota is per user.
	_, bob := newEncryptedUser(t, s, "bob", "", "UTC")
	addImage(t, bob, 20, 20)
}

func TestNoteImages(t *testing.T) {
	s, us, _ := newTestStore(t)
	_, bob := newEncryptedUser(t, s, "bob", "", "UTC")
	a, b, c := addImage(t, us, 10, 10), addImage(t, us, 11, 11), addImage(t, us, 12, 12)
	ids := func(n *Note) (out []string) {
		for _, i := range n.Images {
			out = append(out, i.ID)
		}
		return
	}

	// An image-only note, in the order given, duplicates ignored.
	n, err := us.CreateNoteWithImages("", "", "blue", []string{b.ID, a.ID, b.ID})
	if err != nil || !reflect.DeepEqual(ids(n), []string{b.ID, a.ID}) {
		t.Fatalf("create: %v %v", ids(n), err)
	}
	if orphaned(t, s, a.ID) || !orphaned(t, s, c.ID) {
		t.Fatal("orphan marks wrong after create")
	}
	plain, _ := us.CreateNote("plain", "", "")
	list, err := us.Notes()
	if err != nil || len(list) != 2 {
		t.Fatalf("Notes: %d %v", len(list), err)
	}
	for _, l := range list {
		if l.ID == plain.ID && len(l.Images) != 0 || l.ID == n.ID && !reflect.DeepEqual(ids(l), []string{b.ID, a.ID}) {
			t.Fatalf("listed note %d has %v", l.ID, ids(l))
		}
	}

	// Text edits and pins keep the images; a list replaces them.
	if n, err = us.UpdateNote(n.ID, "t", "", "red"); err != nil || len(n.Images) != 2 {
		t.Fatalf("text update: %v %v", ids(n), err)
	}
	if n, err = us.TogglePin(n.ID); err != nil || len(n.Images) != 2 {
		t.Fatalf("pin: %v %v", ids(n), err)
	}
	if n, err = us.UpdateNoteWithImages(n.ID, "t", "", "", &[]string{a.ID, c.ID}); err != nil || !reflect.DeepEqual(ids(n), []string{a.ID, c.ID}) {
		t.Fatalf("replace: %v %v", ids(n), err)
	}
	if !orphaned(t, s, b.ID) || orphaned(t, s, c.ID) {
		t.Fatal("orphan marks wrong after replace")
	}

	// Limits and ownership; a refused save changes nothing.
	theirs := addImage(t, bob, 10, 10)
	for _, bad := range []string{theirs.ID, strings.Repeat("A", 22), "nope"} {
		if _, err := us.UpdateNoteWithImages(n.ID, "hacked", "", "", &[]string{a.ID, bad}); !errors.Is(err, ErrUnknownImage) {
			t.Fatalf("foreign image %q: %v", bad, err)
		}
	}
	var many []string
	for range MaxNoteImages + 1 {
		many = append(many, addImage(t, us, 5, 5).ID)
	}
	if _, err := us.UpdateNoteWithImages(n.ID, "hacked", "", "", &many); !errors.Is(err, ErrTooManyImages) {
		t.Fatalf("11 images: %v", err)
	}
	if n, _ = us.Note(n.ID); n.Title != "t" || !reflect.DeepEqual(ids(n), []string{a.ID, c.ID}) {
		t.Fatalf("refused save changed the note: %+v", n)
	}
	tenth := many[:MaxNoteImages]
	if n, err = us.UpdateNoteWithImages(n.ID, "", "", "", &tenth); err != nil || len(n.Images) != 10 {
		t.Fatalf("10 images: %v", err)
	}
	if n, err = us.UpdateNoteWithImages(n.ID, "", "x", "", &[]string{}); err != nil || len(n.Images) != 0 {
		t.Fatalf("clear: %v", err)
	}
	if !orphaned(t, s, tenth[0]) {
		t.Fatal("cleared image not orphaned")
	}

	// Bob can't touch Alice's note or its images by deleting "his" note 1.
	n, _ = us.UpdateNoteWithImages(n.ID, "", "x", "", &[]string{a.ID})
	if err := bob.DeleteNote(n.ID); err != nil {
		t.Fatal(err)
	}
	if orphaned(t, s, a.ID) {
		t.Fatal("bob orphaned alice's image")
	}
	if err := us.DeleteNote(n.ID); err != nil || !orphaned(t, s, a.ID) {
		t.Fatalf("delete note: %v", err)
	}
}

func TestDocImagesSyncAndForeignReferences(t *testing.T) {
	s, us, _ := newTestStore(t)
	_, bob := newEncryptedUser(t, s, "bob", "", "UTC")
	mine, theirs := addImage(t, us, 60, 40), addImage(t, bob, 60, 40)

	// Sizes claimed by the client are replaced by the real ones.
	d, err := us.CreateDoc("d", `<p>a</p>`+strings.Replace(figure(mine.ID), `width="60"`, `width="9"`, 1)+figure(theirs.ID)+`<p>b</p>`)
	if err != nil {
		t.Fatal(err)
	}
	if want := `<p>a</p>` + figure(mine.ID) + `<p>b</p>`; d.Content != want {
		t.Fatalf("content = %s\nwant      %s", d.Content, want)
	}
	if orphaned(t, s, mine.ID) || !orphaned(t, s, theirs.ID) {
		t.Fatal("orphan marks wrong after create")
	}
	if has, err := us.DocHasImages(d.ID); err != nil || !has {
		t.Fatalf("DocHasImages = %v, %v", has, err)
	}
	if has, _ := bob.DocHasImages(d.ID); has {
		t.Fatal("bob sees alice's doc")
	}
	// Saving the same content again is not a change.
	if same, err := us.UpdateDoc(d.ID, "d", d.Content); err != nil || same.Version != d.Version {
		t.Fatalf("unchanged save bumped the version: %v", err)
	}

	// One image in two places is kept until both let go.
	n, err := us.CreateNoteWithImages("n", "", "", []string{mine.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := us.UpdateDoc(d.ID, "d", "<p>a</p>"); err != nil || orphaned(t, s, mine.ID) {
		t.Fatalf("still on the note, but orphaned (%v)", err)
	}
	if err := us.DeleteNote(n.ID); err != nil || !orphaned(t, s, mine.ID) {
		t.Fatalf("nothing shows it, but not orphaned (%v)", err)
	}

	// A refused save must not touch the links.
	d, _ = us.UpdateDoc(d.ID, "d", figure(mine.ID))
	if _, err := us.UpdateDocIfVersion(d.ID, "d", "<p>gone</p>", d.Version-1); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale save: %v", err)
	}
	if orphaned(t, s, mine.ID) {
		t.Fatal("conflicting save unlinked the image")
	}
	if err := bob.DeleteDoc(d.ID); err != nil || orphaned(t, s, mine.ID) {
		t.Fatalf("bob orphaned alice's image (%v)", err)
	}
	if err := us.DeleteDoc(d.ID); err != nil || !orphaned(t, s, mine.ID) {
		t.Fatalf("delete doc: %v", err)
	}
}

func TestCollectImages(t *testing.T) {
	s, us, c := newTestStore(t)
	collect := func(wantImages, wantFiles int) {
		t.Helper()
		i, f, err := s.CollectImages()
		if err != nil || i != wantImages || f != wantFiles {
			t.Fatalf("CollectImages = %d, %d, %v, want %d, %d", i, f, err, wantImages, wantFiles)
		}
	}
	collect(0, 0) // before any upload

	kept, undone, dropped := addImage(t, us, 600, 40), addImage(t, us, 60, 40), addImage(t, us, 600, 40)
	d, err := us.CreateDoc("d", figure(kept.ID)+figure(undone.ID)+figure(dropped.ID))
	if err != nil {
		t.Fatal(err)
	}
	with := d.Content
	if _, err := us.UpdateDoc(d.ID, "d", figure(kept.ID)); err != nil {
		t.Fatal(err)
	}
	// Undone within the day: the image is still there.
	c.t = c.t.Add(23 * time.Hour)
	collect(0, 0)
	d, err = us.UpdateDoc(d.ID, "d", with)
	if err != nil || d.Content != with {
		t.Fatalf("undo lost images: %v %s", err, d.Content)
	}
	if _, err := us.UpdateDoc(d.ID, "d", figure(kept.ID)+figure(undone.ID)); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(25 * time.Hour)
	collect(1, 0)
	if _, err := us.Image(dropped.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("collected image: %v", err)
	}
	for _, id := range []string{kept.ID, undone.ID} {
		if _, _, err := us.ImageData(id, true); err != nil {
			t.Fatalf("kept image: %v", err)
		}
	}
	if n := len(blobFiles(t, s)); n != 3 {
		t.Fatalf("%d files left", n)
	}

	// Files without a row go once they are old enough, others are spared.
	old := time.Now().Add(-2 * time.Hour)
	stray := func(age time.Time, elem ...string) string {
		p := filepath.Join(append([]string{s.blobDir}, elem...)...)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, age, age)
		return p
	}
	id := strings.Repeat("A", 22)
	stray(old, "AA", id+".enc")
	stray(old, "AA", id+".thumb.enc")
	stray(old, ".tmp", "up-1")
	running := stray(time.Now(), "BB", strings.Repeat("B", 22)+".enc")
	foreign := []string{stray(old, "README"), stray(old, "AA", "notes.txt"), stray(old, "BB", id+".enc")}
	for _, img := range []*Image{kept, undone} {
		_ = os.Chtimes(s.blobPath(img.ID, "blob"), old, old)
	}
	collect(0, 3)
	for _, p := range append(foreign, running, s.blobPath(kept.ID, "blob"), s.blobPath(undone.ID, "blob")) {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("removed %s", p)
		}
	}

	// A deleted user's files go too, with no key around.
	if _, err := s.db.Exec(`DELETE FROM users WHERE id=?`, us.userID); err != nil {
		t.Fatal(err)
	}
	for _, p := range blobFiles(t, s) {
		_ = os.Chtimes(p, old, old)
	}
	collect(0, 4)
}

func TestSanitizeImages(t *testing.T) {
	id := "AbCdEfGhIjKlMnOpQrSt_-"
	fig := func(alt, size string) string {
		return `<figure class="doc-img" data-image-id="` + id + `"><img src="/images/` + id + `" alt="` + alt + `"` + size + ` loading="lazy"></figure>`
	}
	img := `<img src="/images/` + id + `">`
	bare := fig("", "")
	for _, tc := range []struct{ in, want string }{
		{fig("A &#34;cat&#34;", ` width="20" height="10"`), fig("A &#34;cat&#34;", ` width="20" height="10"`)},
		{img, bare},
		{`<figure contenteditable="false" class="x" onclick="evil()">` + img + `</figure>`, bare},
		{`<img src="/images/` + id + `" onerror="evil()" style="x" srcset="https://evil/x" width="-1" height="9">`, bare},
		{`<img src="/images/` + id + `" width="99999" height="9">`, bare},
		{`<img alt=" a
 b " src="/images/` + id + `">`, fig("a b", "")},
		{`<figure>` + img + img + `<figcaption>cap</figcaption></figure>`, bare + bare + "cap"},
		// Lifted out of the text around it, which stays formatted.
		{`<p>` + img + `</p>`, bare},
		{`<p>one <b>two ` + img + ` three</b> four</p>`, `<p>one <b>two </b></p>` + bare + `<p><b> three</b> four</p>`},
		{`<p><font>` + img + `</font></p>`, bare},
		{`<ul><li>a` + img + `</li></ul>`, `<ul><li>a` + bare + `</li></ul>`},
		{`<h1>` + img + `t</h1>`, bare + `<h1>t</h1>`},
		// Anything that isn't an upload.
		{`<p>x<img src="https://evil.example/track.gif">y</p>`, `<p>xy</p>`},
		{`<img src="data:image/png;base64,AAAA"><img src="blob:x"><img>`, ``},
		{`<img src="//evil/images/` + id + `">`, ``},
		{`<img src="/images/` + id + `/../../settings">`, ``},
		{`<img src="/images/` + id + `?x">`, ``},
		{`<img src="/images/short">`, ``},
		{`<figure class="doc-img" data-image-id="` + id + `"></figure>`, ``},
		{`<svg><image href="/images/` + id + `"/></svg>`, ``},
	} {
		got := SanitizeHTML(tc.in)
		if got != tc.want {
			t.Errorf("SanitizeHTML(%s)\n got %s\nwant %s", tc.in, got, tc.want)
		}
		if again := SanitizeHTML(got); again != got {
			t.Errorf("not stable: %s -> %s", got, again)
		}
	}
}

func TestImageTextAndMarkdown(t *testing.T) {
	id := strings.Repeat("a", 22)
	fig := `<figure><img src="/images/` + id + `" alt="A [red] cat"></figure>`
	if got := PreviewText(fig + "<p><br></p>"); got != "[Image]" {
		t.Errorf("image-only preview = %q", got)
	}
	if got := PreviewText("<p>Text</p>" + fig + "<p>more</p>"); got != "Text more" {
		t.Errorf("preview = %q", got)
	}
	if got := PreviewText(`<img src="https://evil/x">`); got != "" {
		t.Errorf("foreign image preview = %q", got)
	}
	if got := PlainText("<p>Text</p>" + fig); got != "Text A [red] cat" {
		t.Errorf("search text = %q", got)
	}
	want := "# T\n\nbefore\n\n![A \\[red\\] cat](/images/" + id + ")\n\nafter\n"
	if got := HTMLToMarkdown("T", "<p>before</p>"+fig+"<p>after</p>"); got != want {
		t.Errorf("markdown = %q", got)
	}
}

func TestImageBlocksRoundTrip(t *testing.T) {
	id := strings.Repeat("b", 22)
	blocks := []Block{
		{Type: "p", Text: "a"},
		{Type: "image", ImageID: id, Alt: `<"x">`, Width: 30, Height: 20},
		{Type: "bullet", Text: "b"},
		{Type: "image", ImageID: id},
		{Type: "image", ImageID: id},
	}
	h, err := BlocksHTML(blocks)
	if err != nil {
		t.Fatal(err)
	}
	if clean := SanitizeHTML(h); clean != h {
		t.Fatalf("not canonical:\n%s\n%s", h, clean)
	}
	if got := DocBlocks(h); !reflect.DeepEqual(got, blocks) {
		t.Fatalf("round trip = %+v", got)
	}
	got := ValidateBlocks([]Block{
		{Type: "image", ImageID: "../x"},
		{Type: "image", ImageID: id, Text: "t", Indent: 2, Spans: []Span{{End: 1, Bold: true}}, Width: 5, Height: -5},
		{Type: "p", Text: "t", ImageID: id, Alt: "x", Width: 1, Height: 1},
	})
	if want := []Block{{Type: "image", ImageID: id}, {Type: "p", Text: "t"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("validated = %+v", got)
	}
	in := DocBlocks(`<ul><li>a<img src="/images/` + id + `">b</li><li><img src="/images/` + id + `"></li></ul>`)
	want := []Block{{Type: "bullet", Text: "a"}, {Type: "image", ImageID: id}, {Type: "bullet", Text: "b"}, {Type: "image", ImageID: id}}
	if !reflect.DeepEqual(in, want) {
		t.Fatalf("images in lists = %+v", in)
	}
}
