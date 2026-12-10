package views

import (
	"encoding/json"

	"goaler/internal/store"
)

type HomeData struct {
	PublicURL   string
	GitHubURL   string
	AllowSignup bool
	SignedIn    bool
}

type AuthPageData struct {
	Mode        string // "login" or "signup"
	AllowSignup bool
	Username    string
	Email       string
	Error       string
	Desktop     bool
	ServerURL   string
}

type SettingsData struct {
	User      *store.User
	Passcode  bool
	Notice    string
	Error     string
	Desktop   bool
	ServerURL string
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
