package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"goaler/internal/store"
)

func TestImagesOverMCP(t *testing.T) {
	s, authSvc, mcpSvc, un, srv := newTestEnv(t)
	if err := s.SetMCPEnabled(un.User.ID, true); err != nil {
		t.Fatal(err)
	}
	pat, _, err := mcpSvc.CreatePAT(un.User.ID, un.DEK, "ai", "write", 0)
	if err != nil {
		t.Fatal(err)
	}
	reader, _, err := mcpSvc.CreatePAT(un.User.ID, un.DEK, "reader", "read", 0)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := authSvc.Register("bobby", "bob-password-1", "", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bob.Close)

	upload := func(us *store.UserStore) *store.Image {
		m := image.NewGray(image.Rect(0, 0, 900, 300))
		m.Set(1, 1, color.White)
		var b bytes.Buffer
		_ = png.Encode(&b, m)
		img, err := us.AddImage(context.Background(), b.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		return img
	}
	us := s.ForUser(un.User.ID, "UTC", un.DEK)
	mine, theirs := upload(us), upload(s.ForUser(bob.User.ID, "UTC", bob.DEK))
	n, err := us.CreateNoteWithImages("n", "", "", []string{mine.ID})
	if err != nil {
		t.Fatal(err)
	}

	cs, ro := connectMCPClient(t, srv.URL+"/mcp", pat), connectMCPClient(t, srv.URL+"/mcp", reader)
	call := func(cs *sdkmcp.ClientSession, name string, args map[string]any) *sdkmcp.CallToolResult {
		t.Helper()
		res, err := cs.CallTool(context.Background(), &sdkmcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res
	}
	out := func(res *sdkmcp.CallToolResult) map[string]any {
		t.Helper()
		if res.IsError {
			t.Fatalf("tool error: %+v", res.Content[0])
		}
		raw, _ := json.Marshal(res.StructuredContent)
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}

	// Sticky notes list their images and keep them through text edits.
	upd := out(call(cs, "update_note", map[string]any{"id": n.ID, "body": "edited"}))
	images := upd["images"].([]any)
	if len(images) != 1 || images[0].(map[string]any)["id"] != mine.ID || images[0].(map[string]any)["width"] != 900.0 {
		t.Fatalf("note images = %v, want %s", images, mine.ID)
	}

	// A get_doc / update_doc round trip keeps images, but only the user's.
	md := "before\n\n![a cat](/images/" + mine.ID + ")\n\nafter"
	d := out(call(cs, "create_doc", map[string]any{"title": "D", "markdown": md +
		"\n\n![x](/images/" + theirs.ID + ") ![y](https://evil.example/y.png)"}))
	if d["markdown"] != md {
		t.Fatalf("markdown = %q", d["markdown"])
	}
	d = out(call(cs, "update_doc", map[string]any{"id": d["id"], "markdown": strings.Replace(md, "after", "later", 1)}))
	if d["markdown"] != strings.Replace(md, "after", "later", 1) {
		t.Fatalf("updated markdown = %q", d["markdown"])
	}
	doc, _ := us.Doc(int64(d["id"].(float64)))
	if !strings.Contains(doc.Content, `<figure class="doc-img" data-image-id="`+mine.ID+`"><img src="/images/`+mine.ID+`" alt="a cat" width="900" height="300"`) {
		t.Fatalf("stored = %s", doc.Content)
	}

	// Looking at one needs only read access.
	size := map[string]int{}
	for _, sz := range []string{"thumb", "full"} {
		res := call(ro, "get_image", map[string]any{"id": mine.ID, "size": sz})
		if res.IsError || len(res.Content) != 1 {
			t.Fatalf("get_image = %+v", res)
		}
		img, ok := res.Content[0].(*sdkmcp.ImageContent)
		if !ok || img.MIMEType != "image/jpeg" || !bytes.HasPrefix(img.Data, []byte{0xFF, 0xD8}) {
			t.Fatalf("content = %+v", res.Content[0])
		}
		cfg, _, err := image.DecodeConfig(bytes.NewReader(img.Data))
		if err != nil {
			t.Fatal(err)
		}
		size[sz] = cfg.Width
	}
	if size["thumb"] != 480 || size["full"] != 900 {
		t.Fatalf("sizes = %v", size)
	}
	for _, args := range []map[string]any{{"id": theirs.ID}, {"id": "../x"}, {"id": mine.ID, "size": "huge"}} {
		if res := call(ro, "get_image", args); !res.IsError {
			t.Fatalf("get_image %v succeeded", args)
		}
	}
}
