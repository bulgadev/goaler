package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"goaler/internal/auth"
	"goaler/internal/imaging"
	"goaler/internal/store"
)

func pngUpload(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = byte(i)
	}
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255
	}
	img.Set(0, 0, color.NRGBA{255, 0, 0, 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func uploadRequest(t *testing.T, path, field string, data []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("other", "ignored")
	fw, err := mw.CreateFormFile(field, "photo.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(data)
	mw.Close()
	req := httptest.NewRequest("POST", path, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

func serve(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func webUpload(t *testing.T, h http.Handler, c *http.Cookie, w, ht int) apiImage {
	t.Helper()
	req := uploadRequest(t, "/images", "file", pngUpload(t, w, ht))
	req.AddCookie(c)
	rec := serve(h, req)
	var img apiImage
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &img) != nil {
		t.Fatalf("upload = %d %s", rec.Code, rec.Body)
	}
	return img
}

func TestWebImageUploadAndServe(t *testing.T) {
	s, h := newTestServer(t)
	alice := signUpAndCookie(t, h, "alice", "alice-password-1")
	bob := signUpAndCookie(t, h, "bob", "bob-password-123")

	img := webUpload(t, h, alice, 800, 400)
	if !store.ValidImageID(img.ID) || img.URL != "/images/"+img.ID || img.ThumbURL != img.URL+"?size=thumb" ||
		img.Width != 800 || img.Height != 400 || img.Mime != "image/jpeg" || img.SizeBytes == 0 {
		t.Fatalf("upload = %+v", img)
	}

	rec := get(t, h, img.URL, alice)
	hd := rec.Header()
	if rec.Code != http.StatusOK || !bytes.HasPrefix(rec.Body.Bytes(), []byte{0xFF, 0xD8}) {
		t.Fatalf("GET image = %d", rec.Code)
	}
	for k, want := range map[string]string{
		"Content-Type":                 "image/jpeg",
		"X-Content-Type-Options":       "nosniff",
		"Content-Security-Policy":      "default-src 'none'; sandbox",
		"Cross-Origin-Resource-Policy": "same-origin",
		"Content-Disposition":          "inline",
		"Cache-Control":                "private, max-age=86400, immutable",
		"Vary":                         "Cookie",
	} {
		if got := hd.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	thumb := get(t, h, img.ThumbURL, alice)
	if thumb.Code != http.StatusOK || thumb.Body.Len() >= rec.Body.Len() {
		t.Fatalf("thumbnail = %d, %d bytes of %d", thumb.Code, thumb.Body.Len(), rec.Body.Len())
	}

	// Others see nothing, signed in or not.
	if rec := get(t, h, img.URL, bob); rec.Code != http.StatusNotFound || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("bob = %d, cache %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	if rec := get(t, h, img.URL); rec.Code != http.StatusSeeOther {
		t.Fatalf("anonymous = %d", rec.Code)
	}
	if rec := serve(h, uploadRequest(t, "/images", "file", pngUpload(t, 5, 5))); rec.Code != http.StatusSeeOther {
		t.Fatalf("anonymous upload = %d", rec.Code)
	}
	cross := uploadRequest(t, "/images", "file", pngUpload(t, 5, 5))
	cross.AddCookie(alice)
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	if rec := serve(h, cross); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site upload = %d", rec.Code)
	}

	// With a passcode nothing is cached, and a locked session gets no image.
	u, _ := userStoreFor(t, s, alice)
	if err := auth.New(s).SetPIN(u.ID, "1234"); err != nil {
		t.Fatal(err)
	}
	if rec := get(t, h, img.URL, alice); strings.Contains(rec.Header().Get("Content-Type"), "image/") {
		t.Fatal("locked session got the image")
	}
	unlock := postForm(t, h, "/lock", url.Values{"pin": {"1234"}}, alice)
	var pin *http.Cookie
	for _, c := range unlock.Result().Cookies() {
		if c.Name == pinCookie {
			pin = c
		}
	}
	if pin == nil {
		t.Fatalf("no passcode cookie: %d %s", unlock.Code, unlock.Body)
	}
	if rec := get(t, h, img.URL, alice, pin); rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("with passcode = %d, cache %q", rec.Code, rec.Header().Get("Cache-Control"))
	}

	if csp := get(t, h, "/home").Header().Get("Content-Security-Policy"); !strings.Contains(csp, "img-src 'self' data: blob:;") {
		t.Fatalf("page CSP = %q", csp)
	}
}

func TestImageUploadErrors(t *testing.T) {
	s, h := newTestServer(t)
	cookie := signUpAndCookie(t, h, "alice", "alice-password-1")
	upload := func(field string, data []byte) *httptest.ResponseRecorder {
		req := uploadRequest(t, "/images", field, data)
		req.AddCookie(cookie)
		return serve(h, req)
	}
	for name, tc := range map[string]struct {
		rec  *httptest.ResponseRecorder
		want int
	}{
		"svg":          {upload("file", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)), http.StatusUnsupportedMediaType},
		"text":         {upload("file", []byte("hi")), http.StatusUnsupportedMediaType},
		"wrong field":  {upload("nope", pngUpload(t, 4, 4)), http.StatusBadRequest},
		"file too big": {upload("file", make([]byte, imaging.MaxUpload+1)), http.StatusRequestEntityTooLarge},
		"body too big": {upload("file", make([]byte, maxImageBody+1000)), http.StatusRequestEntityTooLarge},
		"over 2 MiB":   {upload("file", append(pngUpload(t, 20, 20), make([]byte, 3<<20)...)), http.StatusCreated},
	} {
		if tc.rec.Code != tc.want {
			t.Errorf("%s = %d %s, want %d", name, tc.rec.Code, tc.rec.Body, tc.want)
		}
	}
	if rec := postForm(t, h, "/images", url.Values{"file": {"x"}}, cookie); rec.Code != http.StatusBadRequest {
		t.Errorf("urlencoded = %d", rec.Code)
	}
	// Everything else keeps the small limit.
	if rec := postForm(t, h, "/notes", url.Values{"body": {strings.Repeat("x", 3<<20)}}, cookie); rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "xxxx") {
		t.Error("the note limit grew")
	}
	s.SetMaxUserStorage(10)
	if rec := upload("file", pngUpload(t, 4, 4)); rec.Code != http.StatusInsufficientStorage || !strings.Contains(rec.Body.String(), "storage is full") {
		t.Errorf("quota = %d %s", rec.Code, rec.Body)
	}
}

func TestWebStickyNoteImages(t *testing.T) {
	s, h := newTestServer(t)
	alice := signUpAndCookie(t, h, "alice", "alice-password-1")
	bob := signUpAndCookie(t, h, "bob", "bob-password-123")
	theirs := webUpload(t, h, bob, 10, 10)
	var ids []string
	for range 11 {
		ids = append(ids, webUpload(t, h, alice, 10, 10).ID)
	}

	// Only images: a real note. The foreign one is skipped.
	rec := postForm(t, h, "/notes", url.Values{"title": {""}, "body": {" "}, "image_ids": append([]string{theirs.ID}, ids[:6]...)}, alice)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || strings.Contains(body, theirs.ID) || !strings.Contains(body, "/images/"+ids[0]+"?size=thumb") {
		t.Fatalf("image-only note = %d %s", rec.Code, body)
	}
	if !strings.Contains(body, "+2") {
		t.Fatalf("no count of the hidden images: %s", body)
	}
	_, us := userStoreFor(t, s, alice)
	notes, _ := us.Notes()
	if len(notes) != 1 || len(notes[0].Images) != 6 {
		t.Fatalf("notes = %+v", notes)
	}
	path := "/notes/" + itoa64(notes[0].ID)
	dialog := get(t, h, path+"/edit", alice).Body.String()
	if strings.Count(dialog, `name="image_ids"`) != 6 {
		t.Fatalf("dialog = %s", dialog)
	}

	put := func(v url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest("PUT", path, strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(alice)
		return serve(h, req)
	}
	if rec := put(url.Values{"image_ids": ids}); rec.Code != http.StatusBadRequest {
		t.Fatalf("11 images = %d", rec.Code)
	}
	if rec := put(url.Values{"image_ids": {ids[3], ids[1]}}); rec.Code != http.StatusOK {
		t.Fatalf("reorder = %d", rec.Code)
	}
	if n, err := us.Note(notes[0].ID); err != nil || len(n.Images) != 2 || n.Images[0].ID != ids[3] {
		t.Fatalf("after reorder: %+v %v", n, err)
	}
	// No text and no images left: gone, as before.
	if rec := put(url.Values{"title": {""}}); rec.Code != http.StatusOK {
		t.Fatalf("empty = %d", rec.Code)
	}
	if _, err := us.Note(notes[0].ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("emptied note: %v", err)
	}
}

func TestWebDocImages(t *testing.T) {
	s, h := newTestServer(t)
	alice := signUpAndCookie(t, h, "alice", "alice-password-1")
	bob := signUpAndCookie(t, h, "bob", "bob-password-123")
	mine, theirs := webUpload(t, h, alice, 30, 20), webUpload(t, h, bob, 30, 20)
	if rec := postForm(t, h, "/docs", url.Values{"title": {"D"}, "content": {`<img src="` + mine.URL + `"><img src="` + theirs.URL + `"><img src="https://evil.example/x.png">`}}, alice); rec.Code != http.StatusOK {
		t.Fatalf("create = %d", rec.Code)
	}
	_, us := userStoreFor(t, s, alice)
	docs, _ := us.Docs()
	page := get(t, h, "/docs/"+itoa64(docs[0].ID), alice).Body.String()
	if !strings.Contains(page, `<figure class="doc-img" data-image-id="`+mine.ID+`"><img src="`+mine.URL+`" alt="" width="30" height="20" loading="lazy">`) {
		t.Fatal("image missing from the page")
	}
	if strings.Contains(page, theirs.ID) || strings.Contains(page, "evil.example") {
		t.Fatal("foreign image on the page")
	}
	if !strings.Contains(page, `<span class="doc-item-preview">[Image]</span>`) {
		t.Fatal("no preview for an image-only doc")
	}
	md := get(t, h, "/docs/"+itoa64(docs[0].ID)+"/export.md", alice).Body.String()
	if md != "# D\n\n![]("+mine.URL+")\n" {
		t.Fatalf("export = %q", md)
	}
}

func (c *apiClient) upload(data []byte, key string) *httptest.ResponseRecorder {
	c.t.Helper()
	req := uploadRequest(c.t, "/api/v1/images", "file", data)
	req.Header.Set("Authorization", "Bearer "+c.token)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	return serve(c.h, req)
}

func (c *apiClient) mustUpload(w, h int) apiImage {
	c.t.Helper()
	rec := c.upload(pngUpload(c.t, w, h), "")
	var img apiImage
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &img) != nil {
		c.t.Fatalf("api upload = %d %s", rec.Code, rec.Body)
	}
	return img
}

func TestAPIImages(t *testing.T) {
	_, h := newTestServer(t)
	c, bob := newAPIUser(t, h, "alice"), newAPIUser(t, h, "bobby")

	img := c.mustUpload(700, 350)
	if img.URL != "/api/v1/images/"+img.ID || img.Width != 700 {
		t.Fatalf("image = %+v", img)
	}
	rec := c.do("GET", "/images/"+img.ID, nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/jpeg" || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("GET = %d %v", rec.Code, rec.Header())
	}
	if th := c.do("GET", "/images/"+img.ID+"?size=thumb", nil); th.Code != http.StatusOK || th.Body.Len() >= rec.Body.Len() {
		t.Fatalf("thumb = %d", th.Code)
	}
	bob.json("GET", "/images/"+img.ID, nil, http.StatusNotFound, nil)
	c.json("GET", "/images/nope", nil, http.StatusNotFound, nil)
	(&apiClient{t: t, h: h}).json("GET", "/images/"+img.ID, nil, http.StatusUnauthorized, nil)
	if rec := (&apiClient{t: t, h: h}).upload(pngUpload(t, 4, 4), ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous upload = %d", rec.Code)
	}
	if rec := c.upload([]byte("<svg/>"), ""); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("svg = %d", rec.Code)
	}

	// Retries with one key store one image.
	first, again := c.upload(pngUpload(t, 9, 9), "k1"), c.upload(pngUpload(t, 9, 9), "k1")
	if first.Code != http.StatusCreated || again.Body.String() != first.Body.String() || again.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("retry = %d %s", again.Code, again.Body)
	}
	// An upload that broke off is not an answer to replay.
	cut := uploadRequest(t, "/api/v1/images", "file", pngUpload(t, 50, 50))
	all, _ := io.ReadAll(cut.Body)
	cut.Body = io.NopCloser(bytes.NewReader(all[:len(all)/2]))
	cut.Header.Set("Authorization", "Bearer "+c.token)
	cut.Header.Set("Idempotency-Key", "k2")
	if rec := serve(h, cut); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("cut upload = %d %s", rec.Code, rec.Body)
	}
	if rec := c.upload(pngUpload(t, 50, 50), "k2"); rec.Code != http.StatusCreated {
		t.Fatalf("retry after a cut upload = %d %s", rec.Code, rec.Body)
	}

	// Multipart is for images only.
	req := uploadRequest(t, "/api/v1/notes", "file", nil)
	req.Header.Set("Authorization", "Bearer "+c.token)
	if rec := serve(h, req); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("multipart note = %d", rec.Code)
	}
}

func TestAPINoteImages(t *testing.T) {
	_, h := newTestServer(t)
	c, bob := newAPIUser(t, h, "alice"), newAPIUser(t, h, "bobby")
	a, b := c.mustUpload(10, 10), c.mustUpload(20, 10)

	var n apiNote
	c.json("POST", "/notes", map[string]any{"image_ids": []string{b.ID, a.ID}}, http.StatusCreated, &n)
	if len(n.Images) != 2 || n.Images[0] != (apiImageRef{ID: b.ID, Width: 20, Height: 10, Mime: "image/jpeg"}) {
		t.Fatalf("note = %+v", n)
	}
	path := "/notes/" + itoa64(n.ID)
	// Clients that don't know images keep them, even with no text left.
	c.json("PUT", path, map[string]any{"title": "", "body": ""}, http.StatusOK, &n)
	if len(n.Images) != 2 {
		t.Fatalf("omitted image_ids: %+v", n)
	}
	var today struct{ Notes []apiNote }
	c.json("GET", "/today", nil, http.StatusOK, &today)
	if len(today.Notes) != 1 || len(today.Notes[0].Images) != 2 {
		t.Fatalf("today = %+v", today)
	}
	c.json("PUT", path, map[string]any{"image_ids": []string{bob.mustUpload(5, 5).ID}}, http.StatusBadRequest, nil)
	var many []string
	for range 11 {
		many = append(many, c.mustUpload(3, 3).ID)
	}
	c.json("PUT", path, map[string]any{"image_ids": many}, http.StatusBadRequest, nil)
	c.json("PUT", path, map[string]any{"title": "T", "image_ids": []string{}}, http.StatusOK, &n)
	if len(n.Images) != 0 {
		t.Fatalf("cleared: %+v", n)
	}
	if raw := c.do("PUT", path, map[string]any{"title": "T"}).Body.String(); !strings.Contains(raw, `"images":[]`) {
		t.Fatalf("no images should be [], got %s", raw)
	}
	c.json("PUT", path, map[string]any{"title": "", "image_ids": []string{a.ID}}, http.StatusOK, &n)
	c.json("PUT", path, map[string]any{"image_ids": []string{}}, http.StatusNoContent, nil)
	c.json("POST", "/notes", map[string]any{"image_ids": []string{}}, http.StatusBadRequest, nil)
}

func TestAPIDocImagesAndLegacyClients(t *testing.T) {
	_, h := newTestServer(t)
	c := newAPIUser(t, h, "alice")
	img := c.mustUpload(30, 20)
	block := func(b store.Block) []store.Block { return []store.Block{{Type: "p", Text: "x"}, b} }
	put := func(features, path string, body any, want int, out any) {
		t.Helper()
		b, _ := json.Marshal(body)
		req := httptest.NewRequest("PUT", "/api/v1"+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+c.token)
		if features != "" {
			req.Header.Set("X-Goaler-Features", features)
		}
		rec := serve(h, req)
		if rec.Code != want {
			t.Fatalf("PUT %s as %q = %d %s, want %d", path, features, rec.Code, rec.Body, want)
		}
		if out != nil {
			_ = json.Unmarshal(rec.Body.Bytes(), out)
		}
	}

	var d apiDoc
	c.json("POST", "/docs", map[string]any{"title": "D", "blocks": block(store.Block{Type: "image", ImageID: img.ID, Alt: "cat"})}, http.StatusCreated, &d)
	want := store.Block{Type: "image", ImageID: img.ID, Alt: "cat", Width: 30, Height: 20}
	if len(d.Blocks) != 2 || !equalBlock(d.Blocks[1], want) {
		t.Fatalf("blocks = %+v", d.Blocks)
	}
	path := "/docs/" + itoa64(d.ID)

	// An app from before images would send the note back without them.
	text := map[string]any{"blocks": []store.Block{{Type: "p", Text: "y"}}, "base_version": d.Version}
	put("", path, text, http.StatusUnprocessableEntity, nil)
	put("other, things", path, text, http.StatusUnprocessableEntity, nil)
	delete(text, "base_version")
	put("", path, text, http.StatusUnprocessableEntity, nil)
	c.json("GET", path, nil, http.StatusOK, &d)
	if len(d.Blocks) != 2 {
		t.Fatalf("a refused save changed the note: %+v", d.Blocks)
	}

	put("images", path, map[string]any{"blocks": d.Blocks, "title": "E"}, http.StatusOK, &d)
	if len(d.Blocks) != 2 || !equalBlock(d.Blocks[1], want) {
		t.Fatalf("round trip = %+v", d.Blocks)
	}
	put("other, images", path, text, http.StatusOK, &d)
	if len(d.Blocks) != 1 {
		t.Fatalf("image not removed: %+v", d.Blocks)
	}
	put("", path, text, http.StatusOK, nil) // no images left: any client may save
}

func equalBlock(a, b store.Block) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}
