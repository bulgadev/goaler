package local

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"

	"goaler/desktop/internal/api"
)

const DefaultServer = "https://goaler.bulgaaw.com"

// Config is settings.json. The session token sits here in a file only the
// user can read, like the browser keeps its cookie.
type Config struct {
	Server string    `json:"server"`
	Token  string    `json:"token,omitempty"`
	User   *api.User `json:"user,omitempty"`
	// Local passcode verifier so the lock works offline: set after any
	// passcode the server accepted.
	PinSalt  string `json:"pin_salt,omitempty"`
	PinHash  string `json:"pin_hash,omitempty"`
	PinFails int    `json:"pin_fails,omitempty"`
	// Zoom multiplies the UI scale; 0 = default.
	Zoom float32 `json:"zoom,omitempty"`
	// Window size in dp, restored on start.
	Width  int `json:"width,omitempty"`
	Height int `json:"height,omitempty"`
	// Notes: the last open note and the collapsed folders.
	LastDoc   int64   `json:"last_doc,omitempty"`
	Collapsed []int64 `json:"collapsed,omitempty"`

	path string
}

func LoadConfig() *Config {
	c := &Config{path: filepath.Join(ConfigDir(), "settings.json")}
	if data, err := os.ReadFile(c.path); err == nil {
		_ = json.Unmarshal(data, c)
	} else if data, err := os.ReadFile(filepath.Join(ConfigDir(), "client.json")); err == nil {
		// The old web-view client: keep its server. Its session was a browser
		// cookie, which the API refuses, so that one needs a new sign-in.
		var old struct {
			Server string `json:"server_url"`
		}
		if json.Unmarshal(data, &old) == nil {
			c.Server = old.Server
		}
	}
	if c.Server == "" {
		c.Server = DefaultServer
	}
	return c
}

func (c *Config) Save() error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(c.path, data)
}

// ClearAccount forgets the session, the account and the passcode verifier.
func (c *Config) ClearAccount() {
	c.Token = ""
	c.User = nil
	c.LastDoc = 0
	c.Collapsed = nil
	c.ClearPin()
}

func (c *Config) ClearPin() {
	c.PinSalt, c.PinHash, c.PinFails = "", "", 0
}

func pinKey(pin string, salt []byte) []byte {
	k, _ := pbkdf2.Key(sha256.New, pin, salt, 120_000, 32)
	return k
}

// SetPin stores a verifier for a passcode the server accepted.
func (c *Config) SetPin(pin string) {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	c.PinSalt = base64.StdEncoding.EncodeToString(salt)
	c.PinHash = base64.StdEncoding.EncodeToString(pinKey(pin, salt))
	c.PinFails = 0
}

// CheckPinLocally: true/false, or ok=false when there is no verifier (or
// after 5 local misses) and the server has to decide.
func (c *Config) CheckPinLocally(pin string) (match, ok bool) {
	salt, err1 := base64.StdEncoding.DecodeString(c.PinSalt)
	hash, err2 := base64.StdEncoding.DecodeString(c.PinHash)
	if c.PinSalt == "" || err1 != nil || err2 != nil || c.PinFails >= 5 {
		return false, false
	}
	match = hmac.Equal(hash, pinKey(pin, salt))
	if match {
		c.PinFails = 0
	} else {
		c.PinFails++
	}
	_ = c.Save() // a restart right after a miss must not undo the count
	return match, true
}
