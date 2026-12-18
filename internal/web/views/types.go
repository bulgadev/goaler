package views

import (
	"context"
	"encoding/json"

	"goaler/internal/store"
)

type ctxKey int

const recoveryPendingKey ctxKey = iota + 1

// WithRecoveryPending marks the request's user as having a recovery key that
// was never confirmed saved; signed-in pages then show recoveryBanner.
func WithRecoveryPending(ctx context.Context, pending bool) context.Context {
	return context.WithValue(ctx, recoveryPendingKey, pending)
}

func recoveryPending(ctx context.Context) bool {
	v, _ := ctx.Value(recoveryPendingKey).(bool)
	return v
}

// GoalsData is the Todo list: goals plus the user's flags and view preferences.
type GoalsData struct {
	Goals             []*store.Goal
	Tags              []*store.Tag
	HideDoneRecurring bool
}

func (d GoalsData) tag(id int64) *store.Tag {
	if id == 0 {
		return nil
	}
	for _, t := range d.Tags {
		if t.ID == id {
			return t
		}
	}
	return nil
}

// visible drops the goals whose flag is hidden.
func (d GoalsData) visible() []*store.Goal {
	out := make([]*store.Goal, 0, len(d.Goals))
	for _, g := range d.Goals {
		if t := d.tag(g.TagID); t == nil || !t.Hidden {
			out = append(out, g)
		}
	}
	return out
}

// visibleDone returns done goals from goals, omitting completed recurring
// (non-once) goals when HideDoneRecurring is on.
func (d GoalsData) visibleDone(goals []*store.Goal) []*store.Goal {
	all := done(goals)
	if !d.HideDoneRecurring {
		return all
	}
	out := make([]*store.Goal, 0, len(all))
	for _, g := range all {
		if g.Kind == store.KindOnce {
			out = append(out, g)
		}
	}
	return out
}

type HomeData struct {
	PublicURL   string
	GitHubURL   string
	AllowSignup bool
	SignedIn    bool
}

type AuthPageData struct {
	Mode        string // "login", "signup" or "recover"
	AllowSignup bool
	Username    string
	Email       string
	Next        string
	Error       string
	Desktop     bool
	ServerURL   string
}

// RecoveryKeyData is a recovery key shown exactly once.
type RecoveryKeyData struct {
	Key    string
	KeyID  string // acknowledges this key (POST /recovery-key/ack)
	Reason string // signup | upgrade | rotated
	Next   string // where Continue goes, a local path
}

func (d RecoveryKeyData) title() string {
	if d.Reason == "rotated" {
		return "Your new recovery key"
	}
	return "Save your recovery key"
}

func (d RecoveryKeyData) message() string {
	switch d.Reason {
	case "upgrade":
		return "Your notes are now encrypted. If you forget your password, this key is the only way back in."
	case "rotated":
		return "Your previous recovery key no longer works. If you forget your password, this key is the only way back in."
	}
	return "If you forget your password, this key is the only way back into your notes."
}

type SettingsData struct {
	User         *store.User
	Passcode     bool
	Notice       string
	Error        string
	Desktop      bool
	ServerURL    string
	MCPAvailable bool
	MCPEnabled   bool
	MCPURL       string
	MCPGrants    []*store.OAuthGrant
	MCPPATS      []*store.MCPPAT
	Calendar     bool
	OnceClear    store.OnceClear
}

type OAuthConsentData struct {
	Username       string
	ClientID       string
	ClientName     string
	RedirectURI    string
	RedirectOrigin string
	CodeChallenge  string
	State          string
	Resource       string
	RequestedScope string
	CanWrite       bool
	MCPDisabled    bool
	Error          string
}

type PATCreatedData struct {
	Name   string
	Scope  string
	Token  string
	MCPURL string
}

func scopeLabel(scope string) string {
	for _, s := range []string{"write"} {
		if scope == s || scope == "read write" {
			return "Read & write"
		}
	}
	return "Read-only"
}

func formatDate(t interface{ IsZero() bool; Format(string) string }) string {
	if t.IsZero() {
		return "Never"
	}
	return t.Format("Jan 2, 2006")
}

var commonTimezones = []string{
	"UTC",
	"America/Sao_Paulo",
	"America/New_York",
	"America/Chicago",
	"America/Denver",
	"America/Los_Angeles",
	"America/Toronto",
	"America/Mexico_City",
	"America/Argentina/Buenos_Aires",
	"Europe/London",
	"Europe/Lisbon",
	"Europe/Paris",
	"Europe/Berlin",
	"Europe/Madrid",
	"Europe/Amsterdam",
	"Asia/Tokyo",
	"Asia/Seoul",
	"Asia/Singapore",
	"Asia/Kolkata",
	"Australia/Sydney",
}

func timezoneOptions(current string) []string {
	if current == "" {
		return commonTimezones
	}
	for _, tz := range commonTimezones {
		if tz == current {
			return commonTimezones
		}
	}
	out := make([]string, 0, len(commonTimezones)+1)
	out = append(out, current)
	out = append(out, commonTimezones...)
	return out
}

func homeJSONLD(d HomeData) string {
	obj := map[string]any{
		"@context":            "https://schema.org",
		"@type":               "SoftwareApplication",
		"name":                "Goaler",
		"applicationCategory": "ProductivityApplication",
		"operatingSystem":     "Web, Linux, macOS, Windows",
		"description":         "Goals that pay out points, quick colored notes, and a folder-based rich-text editor with Markdown export.",
		"license":             "https://www.apache.org/licenses/LICENSE-2.0",
		"offers": map[string]any{
			"@type":         "Offer",
			"price":         "0",
			"priceCurrency": "USD",
		},
	}
	if d.PublicURL != "" {
		obj["url"] = d.PublicURL + "/"
	}
	b, _ := json.Marshal(obj)
	return `<script type="application/ld+json">` + string(b) + `</script>`
}

const calendarKey ctxKey = recoveryPendingKey + 1

// WithCalendar records whether the signed-in user turned the calendar on, so
// the top bar can show its tab.
func WithCalendar(ctx context.Context, on bool) context.Context {
	return context.WithValue(ctx, calendarKey, on)
}

// CalendarOn reports what WithCalendar recorded for the request.
func CalendarOn(ctx context.Context) bool {
	v, _ := ctx.Value(calendarKey).(bool)
	return v
}
