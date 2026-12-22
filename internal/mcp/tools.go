package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"goaler/internal/store"
)

func boolPtr(v bool) *bool { return &v }

var (
	annReadOnly = &sdkmcp.ToolAnnotations{
		ReadOnlyHint:  true,
		OpenWorldHint: boolPtr(false),
	}
	annWriteAdd = &sdkmcp.ToolAnnotations{
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  false,
		OpenWorldHint:   boolPtr(false),
	}
	annWriteIdem = &sdkmcp.ToolAnnotations{
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}
	annDestructive = &sdkmcp.ToolAnnotations{
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(true),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}
)

// maxImageContent bounds the image get_image returns, before base64. Models
// and MCP clients cap messages at a few MB.
const maxImageContent = 3 << 20

// ---- wire output structs ----

type goalOut struct {
	ID         int64      `json:"id"`
	Title      string     `json:"title"`
	Kind       store.Kind `json:"kind"`
	Points     int        `json:"points"`
	Done       bool       `json:"done"`
	CountToday int        `json:"count_today"`
	PeriodEnd  string     `json:"period_end,omitempty"`
}

type pointsOut struct {
	Total int `json:"total"`
	Today int `json:"today"`
}

type noteOut struct {
	ID        int64      `json:"id"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	Color     string     `json:"color"`
	Pinned    bool       `json:"pinned"`
	UpdatedAt string     `json:"updated_at"`
	Images    []imageOut `json:"images,omitempty"`
}

type imageOut struct {
	ID     string `json:"id"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Mime   string `json:"mime"`
}

type folderOut struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	ParentID *int64 `json:"parent_id,omitempty"`
}

type docSummaryOut struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	FolderID  *int64 `json:"folder_id,omitempty"`
	Version   int64  `json:"version"`
	UpdatedAt string `json:"updated_at"`
	Preview   string `json:"preview,omitempty"`
}

type docOut struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	FolderID  *int64 `json:"folder_id,omitempty"`
	Version   int64  `json:"version"`
	UpdatedAt string `json:"updated_at"`
	Markdown  string `json:"markdown"`
}

type deletedOut struct {
	Deleted bool  `json:"deleted"`
	ID      int64 `json:"id"`
}

func toGoalOut(us *store.UserStore, g *store.Goal) goalOut {
	out := goalOut{
		ID:         g.ID,
		Title:      g.Title,
		Kind:       g.Kind,
		Points:     g.Points,
		Done:       g.Done,
		CountToday: g.CountToday,
	}
	if end := us.PeriodEnd(g.Kind); !end.IsZero() {
		out.PeriodEnd = end.Format(time.RFC3339)
	}
	return out
}

func toNoteOut(n *store.Note) noteOut {
	var images []imageOut
	for _, i := range n.Images {
		images = append(images, imageOut{ID: i.ID, Width: i.Width, Height: i.Height, Mime: i.Mime})
	}
	return noteOut{
		Images:    images,
		ID:        n.ID,
		Title:     n.Title,
		Body:      n.Body,
		Color:     n.Color,
		Pinned:    n.Pinned,
		UpdatedAt: n.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

func toFolderOut(f *store.Folder) folderOut {
	return folderOut{ID: f.ID, Name: f.Name, ParentID: f.ParentID}
}

func toDocSummaryOut(d *store.Doc) docSummaryOut {
	preview := store.PreviewText(d.Content)
	if len(preview) > 160 {
		preview = preview[:160] + "…"
	}
	return docSummaryOut{
		ID:        d.ID,
		Title:     d.Title,
		FolderID:  d.FolderID,
		Version:   d.Version,
		UpdatedAt: d.UpdatedAt.UTC().Format(time.RFC3339),
		Preview:   preview,
	}
}

func toDocOut(d *store.Doc) docOut {
	return docOut{
		ID:        d.ID,
		Title:     d.Title,
		FolderID:  d.FolderID,
		Version:   d.Version,
		UpdatedAt: d.UpdatedAt.UTC().Format(time.RFC3339),
		Markdown:  strings.TrimRight(store.HTMLToMarkdown("", d.Content), "\n"),
	}
}

func optFolderID(id *int64) *int64 {
	if id == nil || *id <= 0 {
		return nil
	}
	v := *id
	return &v
}

// ---- read tools ----

func (svc *Service) registerReadTools(s *sdkmcp.Server) {
	type emptyIn struct{}

	type todayOut struct {
		Username    string    `json:"username"`
		Timezone    string    `json:"timezone"`
		Points      pointsOut `json:"points"`
		Goals       []goalOut `json:"goals"`
		PinnedNotes []noteOut `json:"pinned_notes"`
	}
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "get_today",
		Description: "Get today's Goaler overview: total and today's points, all goals with their completion status for the current period, and pinned sticky notes (use list_notes for all sticky notes).",
		Annotations: annReadOnly,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, _ emptyIn) (*sdkmcp.CallToolResult, todayOut, error) {
		us, p, err := svc.userStore(ctx)
		if err != nil {
			return nil, todayOut{}, err
		}
		pts, err := us.Points()
		if err != nil {
			return nil, todayOut{}, err
		}
		goals, err := us.Goals()
		if err != nil {
			return nil, todayOut{}, err
		}
		notes, err := us.Notes()
		if err != nil {
			return nil, todayOut{}, err
		}
		out := todayOut{
			Username:    p.User.Username,
			Timezone:    p.User.Timezone,
			Points:      pointsOut{Total: pts.Total, Today: pts.Today},
			Goals:       make([]goalOut, 0, len(goals)),
			PinnedNotes: []noteOut{},
		}
		for _, g := range goals {
			out.Goals = append(out.Goals, toGoalOut(us, g))
		}
		for _, n := range notes {
			if n.Pinned {
				out.PinnedNotes = append(out.PinnedNotes, toNoteOut(n))
			}
		}
		return nil, out, nil
	})

	type listNotesOut struct {
		Notes []noteOut `json:"notes"`
	}
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "list_notes",
		Description: "List all sticky notes (pinned first, then most recently updated).",
		Annotations: annReadOnly,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, _ emptyIn) (*sdkmcp.CallToolResult, listNotesOut, error) {
		us, _, err := svc.userStore(ctx)
		if err != nil {
			return nil, listNotesOut{}, err
		}
		notes, err := us.Notes()
		if err != nil {
			return nil, listNotesOut{}, err
		}
		out := listNotesOut{Notes: make([]noteOut, 0, len(notes))}
		for _, n := range notes {
			out.Notes = append(out.Notes, toNoteOut(n))
		}
		return nil, out, nil
	})

	type listDocsOut struct {
		Folders []folderOut     `json:"folders"`
		Docs    []docSummaryOut `json:"docs"`
	}
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "list_docs",
		Description: "List all folders and long-form document summaries (id, title, folder_id, version, updated_at, preview). Use get_doc to read full Markdown content.",
		Annotations: annReadOnly,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, _ emptyIn) (*sdkmcp.CallToolResult, listDocsOut, error) {
		us, _, err := svc.userStore(ctx)
		if err != nil {
			return nil, listDocsOut{}, err
		}
		folders, err := us.Folders()
		if err != nil {
			return nil, listDocsOut{}, err
		}
		docs, err := us.Docs()
		if err != nil {
			return nil, listDocsOut{}, err
		}
		out := listDocsOut{
			Folders: make([]folderOut, 0, len(folders)),
			Docs:    make([]docSummaryOut, 0, len(docs)),
		}
		for _, f := range folders {
			out.Folders = append(out.Folders, toFolderOut(f))
		}
		for _, d := range docs {
			out.Docs = append(out.Docs, toDocSummaryOut(d))
		}
		return nil, out, nil
	})

	type getDocIn struct {
		ID int64 `json:"id" jsonschema:"Document ID from list_docs or search."`
	}
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "get_doc",
		Description: "Read a single long-form document by ID, returning its Markdown content and current version. Images appear as ![alt](/images/ID); use get_image to look at one.",
		Annotations: annReadOnly,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in getDocIn) (*sdkmcp.CallToolResult, docOut, error) {
		us, _, err := svc.userStore(ctx)
		if err != nil {
			return nil, docOut{}, err
		}
		d, err := us.Doc(in.ID)
		if err != nil {
			return nil, docOut{}, mapStoreErr(err)
		}
		return nil, toDocOut(d), nil
	})

	type getImageIn struct {
		ID   string `json:"id" jsonschema:"Image ID: from a sticky note's images, or the last part of /images/ID in a document's Markdown."`
		Size string `json:"size,omitempty" jsonschema:"thumb (default, up to 480 px wide) or full (up to 2048 px)."`
	}
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "get_image",
		Description: "Look at an image attached to a sticky note or embedded in a document.",
		Annotations: annReadOnly,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in getImageIn) (*sdkmcp.CallToolResult, any, error) {
		us, _, err := svc.userStore(ctx)
		if err != nil {
			return nil, nil, err
		}
		if in.Size != "" && in.Size != "thumb" && in.Size != "full" {
			return nil, nil, errors.New("size must be thumb or full")
		}
		id := strings.TrimPrefix(strings.TrimSpace(in.ID), "/images/")
		data, mime, err := us.ImageData(id, in.Size != "full")
		if err != nil {
			return nil, nil, mapStoreErr(err)
		}
		note := ""
		if len(data) > maxImageContent && in.Size == "full" {
			if data, mime, err = us.ImageData(id, true); err != nil {
				return nil, nil, mapStoreErr(err)
			}
			note = "The full image is too large to return; this is its thumbnail."
		}
		if len(data) > maxImageContent {
			return nil, nil, errors.New("image is too large to return")
		}
		res := &sdkmcp.CallToolResult{Content: []sdkmcp.Content{&sdkmcp.ImageContent{Data: data, MIMEType: mime}}}
		if note != "" {
			res.Content = append(res.Content, &sdkmcp.TextContent{Text: note})
		}
		return res, nil, nil
	})

	type searchIn struct {
		Query string `json:"query" jsonschema:"Case-insensitive search text to match across goal titles, sticky notes, folders, and docs."`
		Limit int    `json:"limit,omitempty" jsonschema:"Maximum total results to return (default 25, max 100)."`
	}
	type searchHit struct {
		Type    string `json:"type"` // goal | note | doc | folder
		ID      int64  `json:"id"`
		Title   string `json:"title"`
		Snippet string `json:"snippet,omitempty"`
	}
	type searchOut struct {
		Query string      `json:"query"`
		Hits  []searchHit `json:"hits"`
	}
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "search",
		Description: "Search across all goals, sticky notes, folders, and documents in Goaler.",
		Annotations: annReadOnly,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in searchIn) (*sdkmcp.CallToolResult, searchOut, error) {
		us, _, err := svc.userStore(ctx)
		if err != nil {
			return nil, searchOut{}, err
		}
		q := strings.TrimSpace(in.Query)
		if q == "" {
			return nil, searchOut{}, errors.New("query must not be empty")
		}
		limit := in.Limit
		if limit <= 0 {
			limit = 25
		}
		if limit > 100 {
			limit = 100
		}
		terms := strings.Fields(strings.ToLower(q))
		matches := func(haystack string) bool {
			low := strings.ToLower(haystack)
			for _, t := range terms {
				if !strings.Contains(low, t) {
					return false
				}
			}
			return true
		}

		out := searchOut{Query: q, Hits: []searchHit{}}
		addHit := func(h searchHit) bool {
			out.Hits = append(out.Hits, h)
			return len(out.Hits) < limit
		}

		if goals, err := us.Goals(); err == nil {
			for _, g := range goals {
				if matches(g.Title) {
					status := "pending"
					if g.Done {
						status = "done"
					} else if g.Kind == store.KindRepeat && g.CountToday > 0 {
						status = fmt.Sprintf("%dx today", g.CountToday)
					}
					if !addHit(searchHit{Type: "goal", ID: g.ID, Title: g.Title, Snippet: fmt.Sprintf("%s · %d pts · %s", g.Kind, g.Points, status)}) {
						return nil, out, nil
					}
				}
			}
		}
		if notes, err := us.Notes(); err == nil {
			for _, n := range notes {
				if matches(n.Title + "\n" + n.Body) {
					snip := makeSnippet(n.Body, terms[0])
					if snip == "" || !strings.Contains(snip, "**") {
						if ts := makeSnippet(n.Title, terms[0]); strings.Contains(ts, "**") {
							snip = ts
						}
					}
					if !addHit(searchHit{Type: "note", ID: n.ID, Title: n.Title, Snippet: snip}) {
						return nil, out, nil
					}
				}
			}
		}
		if folders, err := us.Folders(); err == nil {
			for _, f := range folders {
				if matches(f.Name) {
					if !addHit(searchHit{Type: "folder", ID: f.ID, Title: f.Name}) {
						return nil, out, nil
					}
				}
			}
		}
		if docs, err := us.Docs(); err == nil {
			for _, d := range docs {
				plain := store.PlainText(d.Content)
				if matches(d.Title + "\n" + plain) {
					snip := makeSnippet(plain, terms[0])
					if snip == "" || !strings.Contains(snip, "**") {
						if ts := makeSnippet(d.Title, terms[0]); strings.Contains(ts, "**") {
							snip = ts
						}
					}
					if !addHit(searchHit{Type: "doc", ID: d.ID, Title: d.Title, Snippet: snip}) {
						return nil, out, nil
					}
				}
			}
		}
		return nil, out, nil
	})
}

// ---- write tools ----

func (svc *Service) registerWriteTools(s *sdkmcp.Server) {
	// -- Goals --
	type createGoalIn struct {
		Title  string `json:"title" jsonschema:"Goal title."`
		Kind   string `json:"kind" jsonschema:"Goal cadence: once, daily, weekly, or repeat."`
		Points int    `json:"points,omitempty" jsonschema:"Points awarded on completion (default 10, must be >= 0)."`
	}
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "create_goal",
		Description: "Create a new goal (kind: once, daily, weekly, or repeat).",
		Annotations: annWriteAdd,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in createGoalIn) (*sdkmcp.CallToolResult, goalOut, error) {
		us, err := svc.writeStore(ctx)
		if err != nil {
			return nil, goalOut{}, err
		}
		title := strings.TrimSpace(in.Title)
		if title == "" {
			return nil, goalOut{}, errors.New("title is required")
		}
		kind := store.Kind(strings.ToLower(strings.TrimSpace(in.Kind)))
		if !kind.Valid() {
			return nil, goalOut{}, errors.New("kind must be one of: once, daily, weekly, repeat")
		}
		pts := in.Points
		if pts == 0 {
			pts = 10
		}
		if pts < 0 || pts > 100000 {
			return nil, goalOut{}, errors.New("points must be between 0 and 100000")
		}
		g, err := us.CreateGoal(title, kind, pts)
		if err != nil {
			return nil, goalOut{}, mapStoreErr(err)
		}
		return nil, toGoalOut(us, g), nil
	})

	type updateGoalIn struct {
		ID     int64   `json:"id" jsonschema:"Goal ID."`
		Title  *string `json:"title,omitempty" jsonschema:"New goal title (optional; keeps existing if omitted)."`
		Kind   *string `json:"kind,omitempty" jsonschema:"New kind: once, daily, weekly, or repeat (optional)."`
		Points *int    `json:"points,omitempty" jsonschema:"New points value (optional)."`
	}
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "update_goal",
		Description: "Update an existing goal's title, kind, or points.",
		Annotations: annWriteIdem,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in updateGoalIn) (*sdkmcp.CallToolResult, goalOut, error) {
		us, err := svc.writeStore(ctx)
		if err != nil {
			return nil, goalOut{}, err
		}
		cur, err := us.Goal(in.ID)
		if err != nil {
			return nil, goalOut{}, mapStoreErr(err)
		}
		title := cur.Title
		if in.Title != nil {
			title = strings.TrimSpace(*in.Title)
			if title == "" {
				return nil, goalOut{}, errors.New("title must not be empty")
			}
		}
		kind := cur.Kind
		if in.Kind != nil {
			kind = store.Kind(strings.ToLower(strings.TrimSpace(*in.Kind)))
			if !kind.Valid() {
				return nil, goalOut{}, errors.New("kind must be one of: once, daily, weekly, repeat")
			}
		}
		pts := cur.Points
		if in.Points != nil {
			if *in.Points < 0 || *in.Points > 100000 {
				return nil, goalOut{}, errors.New("points must be between 0 and 100000")
			}
			pts = *in.Points
		}
		g, err := us.UpdateGoal(in.ID, title, kind, pts)
		if err != nil {
			return nil, goalOut{}, mapStoreErr(err)
		}
		return nil, toGoalOut(us, g), nil
	})

	type goalIDIn struct {
		ID int64 `json:"id" jsonschema:"Goal ID."`
	}
	type goalActionOut struct {
		Goal   goalOut   `json:"goal"`
		Points pointsOut `json:"points"`
	}
	addGoalAction := func(name, desc string, ann *sdkmcp.ToolAnnotations, fn func(*store.UserStore, int64) (*store.Goal, error)) {
		sdkmcp.AddTool(s, &sdkmcp.Tool{
			Name:        name,
			Description: desc,
			Annotations: ann,
		}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in goalIDIn) (*sdkmcp.CallToolResult, goalActionOut, error) {
			us, err := svc.writeStore(ctx)
			if err != nil {
				return nil, goalActionOut{}, err
			}
			g, err := fn(us, in.ID)
			if err != nil {
				return nil, goalActionOut{}, mapStoreErr(err)
			}
			pts, err := us.Points()
			if err != nil {
				return nil, goalActionOut{}, err
			}
			return nil, goalActionOut{
				Goal:   toGoalOut(us, g),
				Points: pointsOut{Total: pts.Total, Today: pts.Today},
			}, nil
		})
	}
	addGoalAction("complete_goal", "Mark a goal completed (for repeat goals, adds another completion today).", annWriteAdd, (*store.UserStore).Complete)
	addGoalAction("toggle_goal", "Toggle a goal's completion for the current period.", annWriteAdd, (*store.UserStore).Toggle)
	addGoalAction("undo_goal", "Undo the most recent completion of a goal in the current period.", annWriteAdd, (*store.UserStore).Undo)

	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "delete_goal",
		Description: "Permanently delete a goal and its completion history.",
		Annotations: annDestructive,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in goalIDIn) (*sdkmcp.CallToolResult, deletedOut, error) {
		us, err := svc.writeStore(ctx)
		if err != nil {
			return nil, deletedOut{}, err
		}
		if _, err := us.Goal(in.ID); err != nil {
			return nil, deletedOut{}, mapStoreErr(err)
		}
		if err := us.DeleteGoal(in.ID); err != nil {
			return nil, deletedOut{}, mapStoreErr(err)
		}
		return nil, deletedOut{Deleted: true, ID: in.ID}, nil
	})

	// -- Sticky Notes --
	type createNoteIn struct {
		Title  string `json:"title,omitempty" jsonschema:"Sticky note title."`
		Body   string `json:"body,omitempty" jsonschema:"Sticky note plain-text body."`
		Color  string `json:"color,omitempty" jsonschema:"Color: default, red, orange, yellow, green, teal, blue, purple, or pink."`
		Pinned bool   `json:"pinned,omitempty" jsonschema:"Pin the note to the top."`
	}
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "create_note",
		Description: "Create a new sticky note.",
		Annotations: annWriteAdd,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in createNoteIn) (*sdkmcp.CallToolResult, noteOut, error) {
		us, err := svc.writeStore(ctx)
		if err != nil {
			return nil, noteOut{}, err
		}
		if strings.TrimSpace(in.Title) == "" && strings.TrimSpace(in.Body) == "" {
			return nil, noteOut{}, errors.New("title or body is required")
		}
		n, err := us.CreateNote(in.Title, in.Body, strings.ToLower(strings.TrimSpace(in.Color)))
		if err != nil {
			return nil, noteOut{}, mapStoreErr(err)
		}
		if in.Pinned && !n.Pinned {
			if n, err = us.TogglePin(n.ID); err != nil {
				return nil, noteOut{}, mapStoreErr(err)
			}
		}
		return nil, toNoteOut(n), nil
	})

	type updateNoteIn struct {
		ID     int64   `json:"id" jsonschema:"Sticky note ID."`
		Title  *string `json:"title,omitempty" jsonschema:"New title (optional)."`
		Body   *string `json:"body,omitempty" jsonschema:"New plain-text body (optional)."`
		Color  *string `json:"color,omitempty" jsonschema:"New color (optional): default, red, orange, yellow, green, teal, blue, purple, or pink."`
		Pinned *bool   `json:"pinned,omitempty" jsonschema:"Set pinned state (optional)."`
	}
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "update_note",
		Description: "Update an existing sticky note's title, body, color, or pinned state.",
		Annotations: annWriteIdem,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in updateNoteIn) (*sdkmcp.CallToolResult, noteOut, error) {
		us, err := svc.writeStore(ctx)
		if err != nil {
			return nil, noteOut{}, err
		}
		cur, err := us.Note(in.ID)
		if err != nil {
			return nil, noteOut{}, mapStoreErr(err)
		}
		title, body, color := cur.Title, cur.Body, cur.Color // images stay as they are
		if in.Title != nil {
			title = *in.Title
		}
		if in.Body != nil {
			body = *in.Body
		}
		if in.Color != nil {
			color = strings.ToLower(strings.TrimSpace(*in.Color))
		}
		n, err := us.UpdateNote(in.ID, title, body, color)
		if err != nil {
			return nil, noteOut{}, mapStoreErr(err)
		}
		if in.Pinned != nil && n.Pinned != *in.Pinned {
			if n, err = us.TogglePin(n.ID); err != nil {
				return nil, noteOut{}, mapStoreErr(err)
			}
		}
		return nil, toNoteOut(n), nil
	})

	type noteIDIn struct {
		ID int64 `json:"id" jsonschema:"Sticky note ID."`
	}
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "delete_note",
		Description: "Permanently delete a sticky note.",
		Annotations: annDestructive,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in noteIDIn) (*sdkmcp.CallToolResult, deletedOut, error) {
		us, err := svc.writeStore(ctx)
		if err != nil {
			return nil, deletedOut{}, err
		}
		if _, err := us.Note(in.ID); err != nil {
			return nil, deletedOut{}, mapStoreErr(err)
		}
		if err := us.DeleteNote(in.ID); err != nil {
			return nil, deletedOut{}, mapStoreErr(err)
		}
		return nil, deletedOut{Deleted: true, ID: in.ID}, nil
	})

	// -- Docs --
	type createDocIn struct {
		Title    string `json:"title" jsonschema:"Document title."`
		Markdown string `json:"markdown,omitempty" jsonschema:"Document body in Markdown. ||text|| hides text as a spoiler."`
		FolderID *int64 `json:"folder_id,omitempty" jsonschema:"Optional folder ID (omit or 0 for root)."`
	}
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "create_doc",
		Description: "Create a new long-form document from Markdown, optionally inside a folder.",
		Annotations: annWriteAdd,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in createDocIn) (*sdkmcp.CallToolResult, docOut, error) {
		us, err := svc.writeStore(ctx)
		if err != nil {
			return nil, docOut{}, err
		}
		htmlBody, err := MarkdownToHTML(in.Markdown)
		if err != nil {
			return nil, docOut{}, mapStoreErr(err)
		}
		d, err := us.CreateDocInFolder(strings.TrimSpace(in.Title), htmlBody, optFolderID(in.FolderID))
		if err != nil {
			return nil, docOut{}, mapStoreErr(err)
		}
		return nil, toDocOut(d), nil
	})

	type updateDocIn struct {
		ID          int64   `json:"id" jsonschema:"Document ID."`
		Title       *string `json:"title,omitempty" jsonschema:"New document title (optional; keeps existing if omitted)."`
		Markdown    *string `json:"markdown,omitempty" jsonschema:"New document body in Markdown (optional; keeps existing if omitted). ||text|| hides text as a spoiler."`
		BaseVersion *int64  `json:"base_version,omitempty" jsonschema:"Optional optimistic-concurrency version from get_doc; fails with conflict if the doc changed elsewhere."`
	}
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "update_doc",
		Description: "Update a document's title and/or Markdown body. Pass base_version from get_doc to prevent overwriting concurrent edits. Keep ![alt](/images/ID) lines from get_doc: leaving one out removes that image.",
		Annotations: annWriteIdem,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in updateDocIn) (*sdkmcp.CallToolResult, docOut, error) {
		us, err := svc.writeStore(ctx)
		if err != nil {
			return nil, docOut{}, err
		}
		cur, err := us.Doc(in.ID)
		if err != nil {
			return nil, docOut{}, mapStoreErr(err)
		}
		title := cur.Title
		if in.Title != nil {
			title = strings.TrimSpace(*in.Title)
		}
		content := cur.Content
		if in.Markdown != nil {
			content, err = MarkdownToHTML(*in.Markdown)
			if err != nil {
				return nil, docOut{}, mapStoreErr(err)
			}
		}
		var d *store.Doc
		if in.BaseVersion != nil {
			d, err = us.UpdateDocIfVersion(in.ID, title, content, *in.BaseVersion)
		} else {
			d, err = us.UpdateDoc(in.ID, title, content)
		}
		if err != nil {
			return nil, docOut{}, mapStoreErr(err)
		}
		return nil, toDocOut(d), nil
	})

	type moveDocIn struct {
		ID       int64  `json:"id" jsonschema:"Document ID."`
		FolderID *int64 `json:"folder_id,omitempty" jsonschema:"Destination folder ID (omit or 0 to move to root)."`
	}
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "move_doc",
		Description: "Move a document into a folder (or to root when folder_id is omitted or 0).",
		Annotations: annWriteIdem,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in moveDocIn) (*sdkmcp.CallToolResult, docSummaryOut, error) {
		us, err := svc.writeStore(ctx)
		if err != nil {
			return nil, docSummaryOut{}, err
		}
		d, err := us.MoveDoc(in.ID, optFolderID(in.FolderID))
		if err != nil {
			return nil, docSummaryOut{}, mapStoreErr(err)
		}
		return nil, toDocSummaryOut(d), nil
	})

	type docIDIn struct {
		ID int64 `json:"id" jsonschema:"Document ID."`
	}
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "delete_doc",
		Description: "Permanently delete a document.",
		Annotations: annDestructive,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in docIDIn) (*sdkmcp.CallToolResult, deletedOut, error) {
		us, err := svc.writeStore(ctx)
		if err != nil {
			return nil, deletedOut{}, err
		}
		if _, err := us.Doc(in.ID); err != nil {
			return nil, deletedOut{}, mapStoreErr(err)
		}
		if err := us.DeleteDoc(in.ID); err != nil {
			return nil, deletedOut{}, mapStoreErr(err)
		}
		return nil, deletedOut{Deleted: true, ID: in.ID}, nil
	})

	// -- Folders --
	type createFolderIn struct {
		Name     string `json:"name" jsonschema:"Folder name."`
		ParentID *int64 `json:"parent_id,omitempty" jsonschema:"Optional parent folder ID (omit or 0 for root)."`
	}
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "create_folder",
		Description: "Create a new folder for organizing documents.",
		Annotations: annWriteAdd,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in createFolderIn) (*sdkmcp.CallToolResult, folderOut, error) {
		us, err := svc.writeStore(ctx)
		if err != nil {
			return nil, folderOut{}, err
		}
		f, err := us.CreateFolder(strings.TrimSpace(in.Name), optFolderID(in.ParentID))
		if err != nil {
			return nil, folderOut{}, mapStoreErr(err)
		}
		return nil, toFolderOut(f), nil
	})

	type renameFolderIn struct {
		ID   int64  `json:"id" jsonschema:"Folder ID."`
		Name string `json:"name" jsonschema:"New folder name."`
	}
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "rename_folder",
		Description: "Rename an existing folder.",
		Annotations: annWriteIdem,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in renameFolderIn) (*sdkmcp.CallToolResult, folderOut, error) {
		us, err := svc.writeStore(ctx)
		if err != nil {
			return nil, folderOut{}, err
		}
		f, err := us.RenameFolder(in.ID, strings.TrimSpace(in.Name))
		if err != nil {
			return nil, folderOut{}, mapStoreErr(err)
		}
		return nil, toFolderOut(f), nil
	})

	type moveFolderIn struct {
		ID       int64  `json:"id" jsonschema:"Folder ID."`
		ParentID *int64 `json:"parent_id,omitempty" jsonschema:"New parent folder ID (omit or 0 to move to root)."`
	}
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "move_folder",
		Description: "Move a folder under another folder (or to root when parent_id is omitted or 0).",
		Annotations: annWriteIdem,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in moveFolderIn) (*sdkmcp.CallToolResult, folderOut, error) {
		us, err := svc.writeStore(ctx)
		if err != nil {
			return nil, folderOut{}, err
		}
		f, err := us.MoveFolder(in.ID, optFolderID(in.ParentID))
		if err != nil {
			return nil, folderOut{}, mapStoreErr(err)
		}
		return nil, toFolderOut(f), nil
	})

	type folderIDIn struct {
		ID int64 `json:"id" jsonschema:"Folder ID."`
	}
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "delete_folder",
		Description: "Delete a folder (docs and subfolders inside are moved up to its parent).",
		Annotations: annDestructive,
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, in folderIDIn) (*sdkmcp.CallToolResult, deletedOut, error) {
		us, err := svc.writeStore(ctx)
		if err != nil {
			return nil, deletedOut{}, err
		}
		if _, err := us.Folder(in.ID); err != nil {
			return nil, deletedOut{}, mapStoreErr(err)
		}
		if err := us.DeleteFolder(in.ID); err != nil {
			return nil, deletedOut{}, mapStoreErr(err)
		}
		return nil, deletedOut{Deleted: true, ID: in.ID}, nil
	})
}

func mapStoreErr(err error) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return errors.New("not found")
	case errors.Is(err, store.ErrInvalidParent):
		return errors.New("invalid folder")
	case errors.Is(err, store.ErrConflict):
		return errors.New("conflict: document was modified elsewhere; call get_doc again to inspect the latest version")
	case errors.Is(err, store.ErrDocTooLarge):
		return errors.New("document is too large")
	default:
		return err
	}
}

func makeSnippet(text, term string) string {
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return ""
	}
	low := strings.ToLower(text)
	idx := strings.Index(low, term)
	if idx < 0 {
		if len(text) > 140 {
			return text[:140] + "…"
		}
		return text
	}
	if idx+len(term) > len(text) {
		if len(text) > 140 {
			return text[:140] + "…"
		}
		return text
	}
	// Work on rune boundaries around idx so UTF-8 is never split.
	start := max(idx-45, 0)
	for start > 0 && (text[start]&0xc0) == 0x80 {
		start--
	}
	end := min(idx+len(term)+95, len(text))
	for end < len(text) && (text[end]&0xc0) == 0x80 {
		end++
	}
	matchEnd := idx + len(term)
	var s string
	if strings.EqualFold(text[idx:matchEnd], term) {
		s = text[start:idx] + "**" + text[idx:matchEnd] + "**" + text[matchEnd:end]
	} else {
		s = text[start:end]
	}
	if start > 0 {
		s = "…" + s
	}
	if end < len(text) {
		s += "…"
	}
	return s
}
