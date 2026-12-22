package web

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"goaler/internal/imaging"
	"goaler/internal/store"
	"goaler/internal/vault"
)

// Image upload and download, for the web app (/images, cookie and passcode)
// and the native apps (/api/v1/images, Bearer token).

// maxImageBody leaves room for the multipart framing around the file.
const maxImageBody = imaging.MaxUpload + 64<<10

func (h *handler) routesImages(mux *http.ServeMux) {
	mux.HandleFunc("POST /images", h.uploadImage)
	mux.HandleFunc("GET /images/{id}", h.serveImage)
}

func isImageUpload(r *http.Request) bool {
	return r.Method == http.MethodPost && (r.URL.Path == "/images" || r.URL.Path == apiPrefix+"/images")
}

// clientFeature reports whether a client declared a feature in its
// X-Goaler-Features header (comma separated).
func clientFeature(r *http.Request, name string) bool {
	for _, v := range r.Header.Values("X-Goaler-Features") {
		if slices.ContainsFunc(strings.Split(v, ","), func(f string) bool { return strings.TrimSpace(f) == name }) {
			return true
		}
	}
	return false
}

// slowTransfer gives a signed-in client on a slow network more time than the
// server's timeouts, which are meant for small pages.
func slowTransfer(w http.ResponseWriter) {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(3 * time.Minute))
	_ = rc.SetWriteDeadline(time.Now().Add(4 * time.Minute))
}

var (
	errNoFile = errors.New("no image in the request")
	errCutOff = errors.New("upload interrupted")
)

// uploadReadError tells a body over the limit from one that broke off. The
// latter must not look like a final answer: a retry with the same
// Idempotency-Key has to run again.
func uploadReadError(err error) error {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		return imaging.ErrTooLarge
	}
	return errCutOff
}

// receiveImage stores the "file" part of a multipart upload. It reads the
// parts itself: ParseMultipartForm could spill private pictures to /tmp.
func (h *handler) receiveImage(w http.ResponseWriter, r *http.Request) (*store.Image, error) {
	slowTransfer(w)
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, errNoFile
	}
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			return nil, errNoFile
		}
		if err != nil {
			return nil, uploadReadError(err)
		}
		if part.FormName() != "file" {
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(part, imaging.MaxUpload+1))
		defer func() { vault.Zero(raw) }()
		if err != nil {
			return nil, uploadReadError(err)
		}
		return h.userStore(r).AddImage(r.Context(), raw)
	}
}

// imageProblem describes an upload error for the user. ok is false for
// unexpected ones.
func imageProblem(err error) (status int, code, msg string, ok bool) {
	switch {
	case errors.Is(err, errNoFile):
		return http.StatusBadRequest, "bad_request", "No image received.", true
	case errors.Is(err, imaging.ErrUnsupported):
		return http.StatusUnsupportedMediaType, "unsupported_media_type", "Use a JPEG, PNG, GIF or WebP image.", true
	case errors.Is(err, imaging.ErrTooLarge):
		return http.StatusRequestEntityTooLarge, "too_large", "Images can be up to 10 MB.", true
	case errors.Is(err, imaging.ErrAnimatedTooLarge):
		return http.StatusRequestEntityTooLarge, "too_large", "Animated GIFs can be up to 5 MB.", true
	case errors.Is(err, imaging.ErrDimensions):
		return http.StatusRequestEntityTooLarge, "too_large", "This image has too many pixels (the limit is 25 megapixels).", true
	case errors.Is(err, store.ErrQuota):
		return http.StatusInsufficientStorage, "storage_full", "Your image storage is full.", true
	case errors.Is(err, errCutOff), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return http.StatusServiceUnavailable, "busy", "Try again.", true
	}
	return 0, "", "", false
}

type apiImage struct {
	ID        string `json:"id"`
	URL       string `json:"url"`
	ThumbURL  string `json:"thumb_url"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	Mime      string `json:"mime"`
	SizeBytes int64  `json:"size_bytes"`
}

func toAPIImage(i *store.Image, prefix string) apiImage {
	return apiImage{ID: i.ID, URL: prefix + i.URL(), ThumbURL: prefix + i.ThumbURL(),
		Width: i.Width, Height: i.Height, Mime: i.Mime, SizeBytes: i.SizeBytes}
}

// respondUpload answers both upload endpoints, whose URLs differ by prefix.
func (h *handler) respondUpload(w http.ResponseWriter, r *http.Request, prefix string) {
	img, err := h.receiveImage(w, r)
	if err != nil {
		if status, code, msg, ok := imageProblem(err); ok {
			apiError(w, status, code, msg)
		} else {
			apiFail(w, r, err)
		}
		return
	}
	writeJSON(w, http.StatusCreated, toAPIImage(img, prefix))
}

func (h *handler) uploadImage(w http.ResponseWriter, r *http.Request) { h.respondUpload(w, r, "") }

func (h *handler) apiUploadImage(w http.ResponseWriter, r *http.Request) {
	h.respondUpload(w, r, apiPrefix)
}

// writeImage sends a decrypted image. The headers keep a browser from ever
// treating it as a page or letting another site embed it.
func (h *handler) writeImage(w http.ResponseWriter, r *http.Request, data []byte, mime string) {
	defer vault.Zero(data)
	slowTransfer(w)
	hd := w.Header()
	hd.Set("Content-Type", mime)
	hd.Set("Content-Length", strconv.Itoa(len(data)))
	hd.Set("Content-Disposition", "inline")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	hd.Set("Cross-Origin-Resource-Policy", "same-origin")
	if _, err := w.Write(data); err != nil && r.Context().Err() == nil {
		log.Printf("%s /images: %v", r.Method, err)
	}
}

func (h *handler) serveImage(w http.ResponseWriter, r *http.Request) {
	data, mime, err := h.userStore(r).ImageData(r.PathValue("id"), r.URL.Query().Get("size") == "thumb")
	if err != nil {
		fail(w, r, err)
		return
	}
	if h.auth.PINEnabled(currentUser(r).ID) {
		// A locked screen must not leave pictures in the browser's cache.
		w.Header().Set("Cache-Control", "private, no-store")
	} else {
		// An id never changes its content. Vary ties the cached copy to this
		// sign-in: after signing out, or once a passcode is set, the cookies
		// differ and the browser has to ask again.
		w.Header().Set("Cache-Control", "private, max-age=86400, immutable")
		w.Header().Add("Vary", "Cookie")
	}
	h.writeImage(w, r, data, mime)
}

func (h *handler) apiImage(w http.ResponseWriter, r *http.Request) {
	data, mime, err := h.userStore(r).ImageData(r.PathValue("id"), r.URL.Query().Get("size") == "thumb")
	if err != nil {
		apiFail(w, r, err)
		return
	}
	h.writeImage(w, r, data, mime)
}
