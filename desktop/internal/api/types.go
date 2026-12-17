// Package api is the client for the Goaler server's JSON API (/api/v1, see
// internal/web/api.go). The wire types mirror the server's exactly.
package api

// User is the signed-in account.
type User struct {
	Username string `json:"username"`
	Email    string `json:"email"`
	Timezone string `json:"timezone"`
	Passcode bool   `json:"passcode"`
	// RecoveryKeyPending: the account's recovery key was never confirmed saved.
	RecoveryKeyPending bool `json:"recovery_key_pending"`
}

// Session is a new sign-in. RecoveryKey is set only when the server just
// issued one: show it once, never store it, then acknowledge RecoveryKeyID.
type Session struct {
	Token         string `json:"token"`
	User          User   `json:"user"`
	RecoveryKey   string `json:"recovery_key,omitempty"`
	RecoveryKeyID string `json:"recovery_key_id,omitempty"`
}

type ServerInfo struct {
	Signup bool `json:"signup"`
}

type Points struct {
	Total int `json:"total"`
	Today int `json:"today"`
}

// Goal kinds.
const (
	KindOnce   = "once"
	KindDaily  = "daily"
	KindWeekly = "weekly"
	KindRepeat = "repeat"
)

type Goal struct {
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Kind   string `json:"kind"`
	Points int    `json:"points"`
	Done   bool   `json:"done"`
	Count  int    `json:"count"`
	// PeriodEnd is when Done/Count reset (unix seconds), 0 = never.
	PeriodEnd int64 `json:"period_end"`
}

// Note is a sticky note.
type Note struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	Color     string `json:"color"`
	Pinned    bool   `json:"pinned"`
	UpdatedAt int64  `json:"updated_at"`
}

type Today struct {
	Points Points `json:"points"`
	// DayEnd is the next local midnight (unix seconds), when Points.Today resets.
	DayEnd int64  `json:"day_end"`
	Goals  []Goal `json:"goals"`
	Notes  []Note `json:"notes"`
}

type GoalResult struct {
	Goal   Goal   `json:"goal"`
	Points Points `json:"points"`
}

type Folder struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	ParentID *int64 `json:"parent_id"`
}

type DocSummary struct {
	ID        int64  `json:"id"`
	FolderID  *int64 `json:"folder_id"`
	Title     string `json:"title"`
	Snippet   string `json:"snippet"`
	Version   int64  `json:"version"`
	UpdatedAt int64  `json:"updated_at"`
}

type DocTree struct {
	Folders []Folder     `json:"folders"`
	Docs    []DocSummary `json:"docs"`
}

// Doc is a long-form note with its body as blocks.
type Doc struct {
	DocSummary
	Blocks []Block `json:"blocks"`
}

// Block is one paragraph-level unit of a note. Text uses "\n" for line
// breaks inside a block. Span offsets count UTF-16 code units.
type Block struct {
	Type   string `json:"type"` // p h1 h2 h3 bullet number quote code hr
	Text   string `json:"text"`
	Indent int    `json:"indent,omitempty"`
	Spans  []Span `json:"spans,omitempty"`
}

// Span formats Text[Start:End] (UTF-16 offsets).
type Span struct {
	Start     int    `json:"start"`
	End       int    `json:"end"`
	Bold      bool   `json:"b,omitempty"`
	Italic    bool   `json:"i,omitempty"`
	Underline bool   `json:"u,omitempty"`
	Strike    bool   `json:"s,omitempty"`
	Code      bool   `json:"code,omitempty"`
	Mark      bool   `json:"mark,omitempty"`
	Spoiler   bool   `json:"spoiler,omitempty"` // hidden until revealed
	Href      string `json:"href,omitempty"`
	Size      int    `json:"size,omitempty"`
}

// Fresh drops done/count (and today's points) whose period ended before
// now (unix seconds), so a cached copy never shows yesterday's state.
func (t Today) Fresh(now int64) Today {
	stale := t.DayEnd > 0 && t.DayEnd <= now
	for _, g := range t.Goals {
		if g.PeriodEnd > 0 && g.PeriodEnd <= now {
			stale = true
		}
	}
	if !stale {
		return t
	}
	out := t
	if t.DayEnd > 0 && t.DayEnd <= now {
		out.Points.Today = 0
	}
	out.Goals = make([]Goal, len(t.Goals))
	for i, g := range t.Goals {
		if g.PeriodEnd > 0 && g.PeriodEnd <= now {
			g.Done, g.Count = false, 0
		}
		out.Goals[i] = g
	}
	return out
}

// NextReset is the next instant after now when Fresh would change
// something, or 0.
func (t Today) NextReset(now int64) int64 {
	var next int64
	consider := func(v int64) {
		if v > now && (next == 0 || v < next) {
			next = v
		}
	}
	consider(t.DayEnd)
	for _, g := range t.Goals {
		consider(g.PeriodEnd)
	}
	return next
}
