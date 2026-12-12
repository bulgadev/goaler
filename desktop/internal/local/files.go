// Package local keeps the desktop app's files: settings, the last server
// copies (cache) and unsent note edits (drafts).
package local

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Files is a folder of JSON files, written atomically and readable only by
// the user (they hold decrypted notes).
type Files struct {
	Dir string
}

func (f Files) Read(name string, v any) bool {
	data, err := os.ReadFile(filepath.Join(f.Dir, name))
	if err != nil {
		return false
	}
	return json.Unmarshal(data, v) == nil
}

func (f Files) Write(name string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(f.Dir, name), data)
}

func (f Files) Delete(name string) {
	_ = os.Remove(filepath.Join(f.Dir, name))
}

// Names lists the files, without temporaries.
func (f Files) Names() []string {
	ents, err := os.ReadDir(f.Dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if e.Type().IsRegular() && !strings.HasSuffix(e.Name(), ".tmp") {
			out = append(out, e.Name())
		}
	}
	return out
}

// Clear deletes every file in the folder.
func (f Files) Clear() {
	ents, err := os.ReadDir(f.Dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if e.Type().IsRegular() {
			_ = os.Remove(filepath.Join(f.Dir, e.Name()))
		}
	}
}

// writeAtomic writes a unique temp file and renames it over path, so a crash
// or a parallel writer never leaves half a file.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(data)
	if werr == nil {
		werr = tmp.Sync()
	}
	cerr := tmp.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(name, 0o600)
	}
	if werr == nil {
		werr = os.Rename(name, path)
	}
	if werr != nil {
		_ = os.Remove(name)
	}
	return werr
}

// ConfigDir holds settings.json.
func ConfigDir() string {
	if p := os.Getenv("GOALER_DESKTOP_HOME"); p != "" {
		return filepath.Join(p, "config")
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "goaler")
}

// CacheDir holds copies of server data; safe to delete.
func CacheDir() string {
	if p := os.Getenv("GOALER_DESKTOP_HOME"); p != "" {
		return filepath.Join(p, "cache")
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		return filepath.Join(ConfigDir(), "cache")
	}
	return filepath.Join(dir, "goaler")
}

// DataDir holds drafts: edits the server doesn't have yet.
func DataDir() string {
	if p := os.Getenv("GOALER_DESKTOP_HOME"); p != "" {
		return filepath.Join(p, "data")
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "freebsd" || runtime.GOOS == "openbsd" {
		if x := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(x) {
			return filepath.Join(x, "goaler")
		}
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, ".local", "share", "goaler")
		}
	}
	return filepath.Join(ConfigDir(), "data")
}
