package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Error is a non-2xx answer from the server.
type Error struct {
	Status  int
	Code    string
	Message string
	Body    []byte
	// Token is the session token the request was sent with.
	Token string
}

func (e *Error) Error() string { return e.Message }

// IsUnauthorized: the token is gone (signed out elsewhere, password changed,
// too many wrong passcodes).
func IsUnauthorized(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusUnauthorized
}

// StatusOf is the HTTP status of a server answer, or 0 for anything else.
func StatusOf(err error) int {
	var e *Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// IsOffline: network trouble rather than a server answer.
func IsOffline(err error) bool {
	if err == nil {
		return false
	}
	var e *Error
	return !errors.As(err, &e) && !errors.Is(err, context.Canceled)
}

// Message is a short user-facing text for err.
func Message(err error) string {
	var e *Error
	switch {
	case errors.As(err, &e) && e.Message != "":
		return e.Message
	case IsOffline(err):
		return "No connection"
	default:
		return "Something went wrong."
	}
}

// Client talks to one server. Base and Token are read on every request, so
// they can change underneath (sign-in, server switch).
type Client struct {
	Base  func() string
	Token func() string
	http  *http.Client
}

func New(base, token func() string) *Client {
	return &Client{Base: base, Token: token, http: &http.Client{}} // every call has its own deadline
}

const (
	callTimeout   = 30 * time.Second
	uploadTimeout = 3 * time.Minute
)

// rawBody is a request body that is not JSON.
type rawBody struct {
	contentType string
	data        []byte
}

func (c *Client) do(ctx context.Context, method, path string, body any, idemKey string, out any) error {
	var rd io.Reader
	contentType := "application/json"
	switch b := body.(type) {
	case nil:
	case rawBody:
		contentType = b.contentType
		rd = bytes.NewReader(b.data)
	default:
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.Base(), "/")+"/api/v1"+path, rd)
	if err != nil {
		return err
	}
	used := ""
	if c.Token != nil {
		used = c.Token()
	}
	if used != "" {
		req.Header.Set("Authorization", "Bearer "+used)
	}
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Goaler-Features", "images")
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if err != nil {
		return err
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		var eb struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &eb)
		msg := eb.Message
		if msg == "" {
			msg = "Something went wrong."
		}
		return &Error{Status: res.StatusCode, Code: eb.Error, Message: msg, Body: data, Token: used}
	}
	switch o := out.(type) {
	case nil:
		return nil
	case *[]byte:
		*o = data
		return nil
	case *string:
		*o = string(data)
		return nil
	default:
		if len(bytes.TrimSpace(data)) == 0 {
			return nil
		}
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("bad server answer: %w", err)
		}
		return nil
	}
}

func (c *Client) call(method, path string, body, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	return c.do(ctx, method, path, body, "", out)
}

// create retries a POST with one Idempotency-Key, so a lost response can't
// create a duplicate.
func (c *Client) create(path string, body, out any) error {
	return c.createWithin(callTimeout, path, body, out)
}

func (c *Client) createWithin(timeout time.Duration, path string, body, out any) error {
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	key := hex.EncodeToString(raw[:])
	for attempt := 1; ; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		err := c.do(ctx, http.MethodPost, path, body, key, out)
		cancel()
		if err == nil || !IsOffline(err) || attempt >= 3 {
			return err
		}
		time.Sleep(time.Duration(attempt) * 600 * time.Millisecond)
	}
}

// ---- server & auth ----

func (c *Client) Server() (ServerInfo, error) {
	var v ServerInfo
	return v, c.call(http.MethodGet, "/server", nil, &v)
}

func (c *Client) Login(username, password, tz string) (Session, error) {
	var v Session
	return v, c.call(http.MethodPost, "/login", map[string]string{"username": username, "password": password, "timezone": tz}, &v)
}

func (c *Client) Signup(username, password, email, tz string) (Session, error) {
	var v Session
	return v, c.call(http.MethodPost, "/signup", map[string]string{"username": username, "password": password, "email": email, "timezone": tz}, &v)
}

func (c *Client) Recover(username, key, newPassword string) (Session, error) {
	var v Session
	return v, c.call(http.MethodPost, "/recover", map[string]string{"username": username, "recovery_key": key, "new_password": newPassword}, &v)
}

func (c *Client) Logout() error { return c.call(http.MethodPost, "/logout", nil, nil) }

func (c *Client) Me() (User, error) {
	var v User
	return v, c.call(http.MethodGet, "/me", nil, &v)
}

func (c *Client) UpdateMe(email, timezone, onceClear string) (User, error) {
	var v User
	body := map[string]any{"email": email, "timezone": timezone}
	if onceClear != "" {
		body["once_clear"] = onceClear
	}
	return v, c.call(http.MethodPatch, "/me", body, &v)
}

func (c *Client) SetHideDoneRecurring(hide bool) (User, error) {
	var v User
	return v, c.call(http.MethodPatch, "/me", map[string]any{"hide_done_recurring": hide}, &v)
}

// ChangePassword revokes every session and returns a fresh one.
func (c *Client) ChangePassword(current, newPassword string) (Session, error) {
	var v Session
	return v, c.call(http.MethodPost, "/me/password", map[string]string{"current": current, "new": newPassword}, &v)
}

// RegenerateRecoveryKey replaces the recovery key after checking the password.
func (c *Client) RegenerateRecoveryKey(currentPassword string) (key, id string, err error) {
	var v struct {
		Key string `json:"recovery_key"`
		ID  string `json:"recovery_key_id"`
	}
	err = c.call(http.MethodPost, "/me/recovery-key", map[string]string{"current_password": currentPassword}, &v)
	return v.Key, v.ID, err
}

// AckRecoveryKey confirms the user saved recovery key id ("" = whichever is pending).
func (c *Client) AckRecoveryKey(id string) error {
	var body any
	if id != "" {
		body = map[string]string{"recovery_key_id": id}
	}
	return c.call(http.MethodPost, "/me/recovery-key/ack", body, nil)
}

func (c *Client) CheckPasscode(pin string) error {
	return c.call(http.MethodPost, "/passcode/check", map[string]string{"pin": pin}, nil)
}

func (c *Client) SetPasscode(pin, current string) (User, error) {
	var v User
	return v, c.call(http.MethodPut, "/passcode", map[string]string{"pin": pin, "current": current}, &v)
}

func (c *Client) DisablePasscode(pin string) (User, error) {
	var v User
	return v, c.call(http.MethodDelete, "/passcode", map[string]string{"pin": pin}, &v)
}

// ---- goals & sticky notes ----

func (c *Client) Today() (Today, error) {
	var v Today
	return v, c.call(http.MethodGet, "/today", nil, &v)
}

func (c *Client) CreateGoal(title, kind string, points int) (Goal, error) {
	var v Goal
	return v, c.create("/goals", map[string]any{"title": title, "kind": kind, "points": points}, &v)
}

func (c *Client) UpdateGoal(id int64, title, kind string, points int) (GoalResult, error) {
	var v GoalResult
	return v, c.call(http.MethodPut, fmt.Sprintf("/goals/%d", id), map[string]any{"title": title, "kind": kind, "points": points}, &v)
}

func (c *Client) DeleteGoal(id int64) (Points, error) {
	var v struct {
		Points Points `json:"points"`
	}
	err := c.call(http.MethodDelete, fmt.Sprintf("/goals/%d", id), nil, &v)
	return v.Points, err
}

// CompleteGoal and UndoGoal are idempotent per period for once/daily/weekly goals.
func (c *Client) CompleteGoal(id int64) (GoalResult, error) {
	var v GoalResult
	return v, c.call(http.MethodPost, fmt.Sprintf("/goals/%d/complete", id), nil, &v)
}

func (c *Client) UndoGoal(id int64) (GoalResult, error) {
	var v GoalResult
	return v, c.call(http.MethodPost, fmt.Sprintf("/goals/%d/undo", id), nil, &v)
}

func (c *Client) CreateNote(title, body, color string, pinned bool, imageIDs []string) (Note, error) {
	var v Note
	return v, c.create("/notes", map[string]any{"title": title, "body": body, "color": color, "pinned": pinned, "image_ids": orEmpty(imageIDs)}, &v)
}

func orEmpty(ids []string) []string {
	if ids == nil {
		return []string{}
	}
	return ids
}

// UpdateNote returns nil when the emptied note was deleted.
func (c *Client) UpdateNote(id int64, title, body, color string, pinned bool, imageIDs []string) (*Note, error) {
	var raw []byte
	if err := c.call(http.MethodPut, fmt.Sprintf("/notes/%d", id), map[string]any{"title": title, "body": body, "color": color, "pinned": pinned, "image_ids": orEmpty(imageIDs)}, &raw); err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	var n Note
	if err := json.Unmarshal(raw, &n); err != nil {
		return nil, fmt.Errorf("bad server answer: %w", err)
	}
	return &n, nil
}

func (c *Client) DeleteNote(id int64) error {
	return c.call(http.MethodDelete, fmt.Sprintf("/notes/%d", id), nil, nil)
}

// ---- images ----

// UploadImage stores an image file. It belongs to nothing until a note is
// saved with its id.
func (c *Client) UploadImage(data []byte) (Image, error) {
	var v Image
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("file", "image")
	if err != nil {
		return v, err
	}
	if _, err := part.Write(data); err != nil {
		return v, err
	}
	if err := w.Close(); err != nil {
		return v, err
	}
	return v, c.createWithin(uploadTimeout, "/images", rawBody{w.FormDataContentType(), buf.Bytes()}, &v)
}

// Image downloads an image file, or its thumbnail.
func (c *Client) Image(id string, thumb bool) ([]byte, error) {
	path := "/images/" + url.PathEscape(id)
	if thumb {
		path += "?size=thumb"
	}
	var data []byte
	return data, c.call(http.MethodGet, path, nil, &data)
}

// ---- docs & folders ----

func (c *Client) Docs() (DocTree, error) {
	var v DocTree
	return v, c.call(http.MethodGet, "/docs", nil, &v)
}

func (c *Client) Doc(id int64) (Doc, error) {
	var v Doc
	return v, c.call(http.MethodGet, fmt.Sprintf("/docs/%d", id), nil, &v)
}

func (c *Client) CreateDoc(folderID *int64, title string, blocks []Block) (Doc, error) {
	if blocks == nil {
		blocks = []Block{}
	}
	var v Doc
	return v, c.create("/docs", map[string]any{"title": title, "folder_id": folderID, "blocks": blocks}, &v)
}

// SaveDoc saves over version base; a 409 (code "conflict") means it changed
// elsewhere, and ConflictDoc has the server's copy.
func (c *Client) SaveDoc(id int64, title string, blocks []Block, base int64) (Doc, error) {
	if blocks == nil {
		blocks = []Block{}
	}
	var v Doc
	return v, c.call(http.MethodPut, fmt.Sprintf("/docs/%d", id), map[string]any{"title": title, "blocks": blocks, "base_version": base}, &v)
}

func (c *Client) DocMarkdown(id int64) (string, error) {
	var s string
	return s, c.call(http.MethodGet, fmt.Sprintf("/docs/%d/markdown", id), nil, &s)
}

func (c *Client) MoveDoc(id int64, folderID *int64) error {
	return c.call(http.MethodPut, fmt.Sprintf("/docs/%d/folder", id), map[string]any{"folder_id": folderID}, nil)
}

func (c *Client) DeleteDoc(id int64) error {
	return c.call(http.MethodDelete, fmt.Sprintf("/docs/%d", id), nil, nil)
}

func (c *Client) CreateFolder(name string, parentID *int64) (Folder, error) {
	var v Folder
	return v, c.create("/folders", map[string]any{"name": name, "parent_id": parentID}, &v)
}

func (c *Client) RenameFolder(id int64, name string) (Folder, error) {
	var v Folder
	return v, c.call(http.MethodPatch, fmt.Sprintf("/folders/%d", id), map[string]string{"name": name}, &v)
}

func (c *Client) MoveFolder(id int64, parentID *int64) error {
	return c.call(http.MethodPut, fmt.Sprintf("/folders/%d/parent", id), map[string]any{"parent_id": parentID}, nil)
}

func (c *Client) DeleteFolder(id int64) error {
	return c.call(http.MethodDelete, fmt.Sprintf("/folders/%d", id), nil, nil)
}

// ConflictDoc is the server's copy carried by a 409 from SaveDoc.
func ConflictDoc(err error) *Doc {
	var e *Error
	if !errors.As(err, &e) {
		return nil
	}
	var v struct {
		Doc *Doc `json:"doc"`
	}
	if json.Unmarshal(e.Body, &v) != nil {
		return nil
	}
	return v.Doc
}
