package views

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"strings"

	"goaler/internal/store"
)

var staticHashes = map[string]string{}

// RegisterStaticHashes computes short content hashes for embedded static files
// so HTML links include ?v=<hash>, busting CDN and browser caches on deploy.
func RegisterStaticHashes(fsys fs.FS) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			continue
		}
		sum := sha256.Sum256(b)
		staticHashes[e.Name()] = hex.EncodeToString(sum[:4])
	}
}

func assetURL(name string) string {
	if h := staticHashes[name]; h != "" {
		return "/static/" + name + "?v=" + h
	}
	return "/static/" + name
}

func goalURL(g *store.Goal, suffix string) string { return fmt.Sprintf("/goals/%d%s", g.ID, suffix) }
func tagURL(t *store.Tag, suffix string) string   { return fmt.Sprintf("/tags/%d%s", t.ID, suffix) }
func noteURL(n *store.Note, suffix string) string { return fmt.Sprintf("/notes/%d%s", n.ID, suffix) }
func docURL(d *store.Doc, suffix string) string   { return fmt.Sprintf("/docs/%d%s", d.ID, suffix) }
func itoa(i int) string                           { return fmt.Sprint(i) }
func i64toa(i int64) string                       { return fmt.Sprint(i) }

func docTitle(d *store.Doc) string {
	if d == nil || strings.TrimSpace(d.Title) == "" {
		return "Untitled"
	}
	return d.Title
}

func docSnippet(d *store.Doc) string {
	if d == nil {
		return ""
	}
	plain := store.PreviewText(d.Content)
	runes := []rune(plain)
	if len(runes) > 72 {
		return string(runes[:72]) + "…"
	}
	return plain
}

func docInFolder(d *store.Doc, folderID int64) bool {
	return d != nil && d.FolderID != nil && *d.FolderID == folderID
}

func activeDocID(d *store.Doc) int64 {
	if d == nil {
		return 0
	}
	return d.ID
}

func depthStyle(depth int) string {
	return fmt.Sprintf("--depth:%d", depth)
}

func docFilename(d *store.Doc) string {
	if d == nil {
		return "untitled.md"
	}
	return store.DocFilename(d.Title)
}

// splitDone separates open goals from those done in the current period.
func splitDone(goals []*store.Goal) (open, done []*store.Goal) {
	for _, g := range goals {
		if g.Done {
			done = append(done, g)
		} else {
			open = append(open, g)
		}
	}
	return
}

func open(goals []*store.Goal) []*store.Goal { o, _ := splitDone(goals); return o }
func done(goals []*store.Goal) []*store.Goal { _, d := splitDone(goals); return d }

// doneRecurringCount counts completed non-once (daily/weekly) goals in goals.
func doneRecurringCount(goals []*store.Goal) int {
	n := 0
	for _, g := range goals {
		if g.Done && g.Kind != store.KindOnce {
			n++
		}
	}
	return n
}

// pickedTag is goal g's flag among tags, or nil.
func pickedTag(g *store.Goal, tags []*store.Tag) *store.Tag {
	if g == nil {
		return nil
	}
	return GoalsData{Tags: tags}.tag(g.TagID)
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// maxCardImages is how many of a sticky note's images its card shows.
const maxCardImages = 4

func noteBody(n *store.Note) string {
	if n == nil {
		return ""
	}
	return n.Body
}

// pinKeys is the phone keypad layout: digit and the letters under it.
var pinKeys = []struct{ D, L string }{
	{"1", ""}, {"2", "ABC"}, {"3", "DEF"},
	{"4", "GHI"}, {"5", "JKL"}, {"6", "MNO"},
	{"7", "PQRS"}, {"8", "TUV"}, {"9", "WXYZ"},
}
