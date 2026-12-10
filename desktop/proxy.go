package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	defaultServerURL = "https://goaler.bulgaaw.com"
	sessionCookie    = "goaler_session"
	pinCookie        = "goaler_pin"
)

type clientConfig struct {
	ServerURL    string `json:"server_url"`
	SessionToken string `json:"session_token,omitempty"`
}

type desktopProxy struct {
	cfgPath    string
	client     *http.Client
	csrf       *http.CrossOriginProtection
	saveDialog func(filename string, data []byte) (saved bool, err error)

	mu           sync.RWMutex
	serverURL    string
	sessionToken string
	pinToken     string // in-memory only: closing the app always re-locks the PIN
}

func newDesktopProxy(cfgPath string, envServer string, saveDialog func(string, []byte) (bool, error)) (*desktopProxy, error) {
	p := &desktopProxy{
		cfgPath: cfgPath,
		client: &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		csrf:       newDesktopCSRF(),
		saveDialog: saveDialog,
		serverURL:  defaultServerURL,
	}
	if err := p.loadConfig(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if u, err := normalizeServerURL(envServer); err == nil && u != "" {
		if u != p.serverURL {
			p.serverURL = u
			p.sessionToken = ""
		}
	}
	return p, nil
}

func normalizeServerURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("server URL required")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("invalid URL")
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("URL must use http:// or https:// with a host")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

func (p *desktopProxy) loadConfig() error {
	data, err := os.ReadFile(p.cfgPath)
	if err != nil {
		return err
	}
	var cfg clientConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return err
	}
	if u, err := normalizeServerURL(cfg.ServerURL); err == nil {
		p.serverURL = u
	}
	p.sessionToken = cfg.SessionToken
	return nil
}

func (p *desktopProxy) saveConfigLocked() error {
	if p.cfgPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p.cfgPath), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(clientConfig{
		ServerURL:    p.serverURL,
		SessionToken: p.sessionToken,
	}, "", "  ")
	if err != nil {
		return err
	}
	tmp := p.cfgPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p.cfgPath)
}

// newDesktopCSRF rejects cross-site browser requests to the proxy. Under
// `wails dev` the proxy is also reachable at http://localhost:34115, where any
// website could otherwise POST through it with the stored session (the proxy
// rewrites Origin / Sec-Fetch-Site upstream, so the server cannot tell).
func newDesktopCSRF() *http.CrossOriginProtection {
	c := http.NewCrossOriginProtection()
	for _, o := range []string{"wails://wails", "http://wails.localhost", "https://wails.localhost"} {
		_ = c.AddTrustedOrigin(o)
	}
	return c
}

func (p *desktopProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := p.csrf.Check(r); err != nil {
		http.Error(w, "cross-origin request rejected", http.StatusForbidden)
		return
	}
	if r.URL.Path == "/_desktop/server" {
		if r.Method == http.MethodPost {
			p.handleServerSave(w, r)
		} else {
			p.handleServerPage(w, r, "")
		}
		return
	}
	if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/docs/") && strings.HasSuffix(r.URL.Path, "/export.md") {
		p.handleNativeExport(w, r)
		return
	}
	p.forward(w, r)
}

func (p *desktopProxy) buildUpstreamRequest(r *http.Request, method, path, rawQuery string, body io.Reader) (*http.Request, string, error) {
	p.mu.RLock()
	base := p.serverURL
	sess := p.sessionToken
	pin := p.pinToken
	p.mu.RUnlock()

	target := base + path
	if rawQuery != "" {
		target += "?" + rawQuery
	}
	req, err := http.NewRequestWithContext(r.Context(), method, target, body)
	if err != nil {
		return nil, base, err
	}

	for k, vals := range r.Header {
		switch strings.ToLower(k) {
		case "host", "cookie", "origin", "referer", "connection", "content-length", "accept-encoding":
			continue
		}
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}

	var cookies []string
	if sess != "" {
		cookies = append(cookies, sessionCookie+"="+sess)
	}
	if pin != "" {
		cookies = append(cookies, pinCookie+"="+pin)
	}
	if len(cookies) > 0 {
		req.Header.Set("Cookie", strings.Join(cookies, "; "))
	}

	if u, err := url.Parse(base); err == nil {
		origin := u.Scheme + "://" + u.Host
		req.Header.Set("Origin", origin)
		req.Header.Set("Referer", origin+path)
	}
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("X-Goaler-Desktop", "1")
	req.Header.Set("X-Goaler-Server", base)
	return req, base, nil
}

func (p *desktopProxy) captureCookies(resp *http.Response) {
	var saveDisk bool
	p.mu.Lock()
	for _, c := range resp.Cookies() {
		switch c.Name {
		case sessionCookie:
			if c.MaxAge < 0 || c.Value == "" {
				if p.sessionToken != "" {
					p.sessionToken = ""
					saveDisk = true
				}
			} else if p.sessionToken != c.Value {
				p.sessionToken = c.Value
				saveDisk = true
			}
		case pinCookie:
			if c.MaxAge < 0 || c.Value == "" {
				p.pinToken = ""
			} else {
				p.pinToken = c.Value
			}
		}
	}
	if saveDisk {
		_ = p.saveConfigLocked()
	}
	p.mu.Unlock()
}

func (p *desktopProxy) forward(w http.ResponseWriter, r *http.Request) {
	var body io.Reader
	if r.Body != nil {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read body failed", http.StatusBadRequest)
			return
		}
		if len(b) > 0 {
			body = bytes.NewReader(b)
		}
	}

	upReq, base, err := p.buildUpstreamRequest(r, r.Method, r.URL.Path, r.URL.RawQuery, body)
	if err != nil {
		p.renderOffline(w, base, err.Error())
		return
	}

	resp, err := p.client.Do(upReq)
	if err != nil {
		p.renderOffline(w, base, err.Error())
		return
	}
	defer resp.Body.Close()

	p.captureCookies(resp)

	// Translate HTTP redirects into client-side navigation because wails:// webviews
	// do not follow 3xx responses reliably.
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc := resp.Header.Get("Location")
		if loc != "" {
			if strings.HasPrefix(loc, base) {
				loc = strings.TrimPrefix(loc, base)
				if loc == "" {
					loc = "/"
				}
			}
			if r.Header.Get("HX-Request") != "" {
				w.Header().Set("HX-Redirect", loc)
				w.WriteHeader(http.StatusOK)
				return
			}
			writeJSRedirect(w, loc)
			return
		}
	}

	for k, vals := range resp.Header {
		switch strings.ToLower(k) {
		case "set-cookie", "connection", "transfer-encoding", "content-length":
			continue
		}
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (p *desktopProxy) handleNativeExport(w http.ResponseWriter, r *http.Request) {
	if p.saveDialog == nil {
		http.Error(w, "native save unavailable", http.StatusNotImplemented)
		return
	}
	upReq, base, err := p.buildUpstreamRequest(r, http.MethodGet, r.URL.Path, r.URL.RawQuery, nil)
	if err != nil {
		p.renderOffline(w, base, err.Error())
		return
	}
	resp, err := p.client.Do(upReq)
	if err != nil {
		http.Error(w, "server unreachable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	p.captureCookies(resp)

	if resp.StatusCode == http.StatusUnauthorized || (resp.StatusCode >= 300 && resp.StatusCode < 400) {
		redir := resp.Header.Get("HX-Redirect")
		if redir == "" {
			redir = resp.Header.Get("Location")
		}
		if redir == "" {
			redir = "/login"
		}
		w.Header().Set("HX-Redirect", redir)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if resp.StatusCode != http.StatusOK {
		http.Error(w, "export failed", resp.StatusCode)
		return
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		http.Error(w, "read export failed", http.StatusBadGateway)
		return
	}
	filename := "untitled.md"
	if cd := resp.Header.Get("Content-Disposition"); cd != "" {
		if _, params, err := mime.ParseMediaType(cd); err == nil && params["filename"] != "" {
			filename = params["filename"]
		}
	}
	saved, err := p.saveDialog(filename, data)
	if err != nil {
		http.Error(w, "save failed", http.StatusInternalServerError)
		return
	}
	if saved {
		w.Header().Set("X-Export-Status", "saved")
	} else {
		w.Header().Set("X-Export-Status", "cancelled")
	}
	w.WriteHeader(http.StatusNoContent)
}

func (p *desktopProxy) handleServerPage(w http.ResponseWriter, r *http.Request, errMsg string) {
	p.mu.RLock()
	cur := p.serverURL
	p.mu.RUnlock()

	errBlock := ""
	if errMsg != "" {
		errBlock = fmt.Sprintf(`<p class="err">%s</p>`, html.EscapeString(errMsg))
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8"/>
<meta name="viewport" content="width=device-width, initial-scale=1"/>
<title>Server · Goaler</title>
<style>
  * { box-sizing: border-box; }
  body { margin: 0; min-height: 100vh; display: grid; place-items: center; padding: 24px; background: #f8f9fa; color: #202124; font: 15px/1.45 system-ui, sans-serif; }
  .card { width: 100%%; max-width: 400px; background: #fff; border: 1px solid #e0e0e0; border-radius: 12px; padding: 26px; box-shadow: 0 2px 10px rgba(60,64,67,.08); }
  h1 { margin: 0 0 8px; font-size: 21px; }
  p { margin: 0 0 16px; color: #5f6368; font-size: 14px; }
  label { display: block; font-weight: 500; margin-bottom: 6px; font-size: 14px; }
  input { width: 100%%; padding: 10px 12px; border: 1px solid #e0e0e0; border-radius: 8px; font: inherit; }
  input:focus { outline: none; border-color: #202124; box-shadow: 0 0 0 2px rgba(251,188,4,.35); }
  .err { background: #fce8e6; color: #a50e0e; padding: 10px 12px; border-radius: 8px; }
  .actions { display: flex; gap: 10px; margin-top: 16px; }
  button, a.btn { flex: 1; text-align: center; padding: 10px 14px; border-radius: 8px; font: inherit; font-weight: 500; text-decoration: none; cursor: pointer; }
  button { background: #fbbc04; color: #202124; border: 1px solid rgba(32,33,36,.08); }
  a.btn { background: #fff; color: #202124; border: 1px solid #e0e0e0; }
</style>
</head>
<body>
  <div class="card">
    <h1>Goaler server</h1>
    <p>Choose the Goaler server this desktop app syncs with.</p>
    %s
    <form method="post" action="/_desktop/server">
      <label for="server_url">Server URL</label>
      <input id="server_url" name="server_url" type="url" required autofocus value="%s" placeholder="https://goaler.bulgaaw.com"/>
      <div class="actions">
        <a class="btn" href="/">Cancel</a>
        <button type="submit">Connect</button>
      </div>
    </form>
  </div>
</body>
</html>`, errBlock, html.EscapeString(cur))
}

func (p *desktopProxy) handleServerSave(w http.ResponseWriter, r *http.Request) {
	u, err := normalizeServerURL(r.FormValue("server_url"))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		p.handleServerPage(w, r, err.Error())
		return
	}

	// Quick reachability check against /healthz.
	checkClient := &http.Client{Timeout: 6 * time.Second}
	resp, err := checkClient.Get(u + "/healthz")
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		p.handleServerPage(w, r, fmt.Sprintf("Could not reach %s (%v)", u, err))
		return
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		w.WriteHeader(http.StatusBadGateway)
		p.handleServerPage(w, r, fmt.Sprintf("Server at %s returned status %d on /healthz", u, resp.StatusCode))
		return
	}

	p.mu.Lock()
	if p.serverURL != u {
		p.serverURL = u
		p.sessionToken = ""
		p.pinToken = ""
	}
	_ = p.saveConfigLocked()
	p.mu.Unlock()

	writeJSRedirect(w, "/login")
}

func (p *desktopProxy) renderOffline(w http.ResponseWriter, base, detail string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusBadGateway)
	fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8"/>
<meta name="viewport" content="width=device-width, initial-scale=1"/>
<title>Cannot connect · Goaler</title>
<style>
  * { box-sizing: border-box; }
  body { margin: 0; min-height: 100vh; display: grid; place-items: center; padding: 24px; background: #f8f9fa; color: #202124; font: 15px/1.5 system-ui, sans-serif; }
  .card { width: 100%%; max-width: 420px; background: #fff; border: 1px solid #e0e0e0; border-radius: 12px; padding: 26px; }
  h1 { margin: 0 0 8px; font-size: 20px; }
  p { margin: 0 0 12px; color: #5f6368; font-size: 14px; }
  code { font-family: ui-monospace, monospace; font-size: 13px; color: #202124; word-break: break-all; }
  .actions { display: flex; gap: 10px; margin-top: 18px; }
  a { flex: 1; text-align: center; padding: 10px 14px; border-radius: 8px; font-weight: 500; text-decoration: none; }
  .pri { background: #fbbc04; color: #202124; }
  .sec { background: #fff; color: #202124; border: 1px solid #e0e0e0; }
</style>
</head>
<body>
  <div class="card">
    <h1>Could not reach Goaler server</h1>
    <p>Server: <code>%s</code></p>
    <p><code>%s</code></p>
    <div class="actions">
      <a class="pri" href="/">Retry</a>
      <a class="sec" href="/_desktop/server">Change server</a>
    </div>
  </div>
</body>
</html>`, html.EscapeString(base), html.EscapeString(detail))
}

func writeJSRedirect(w http.ResponseWriter, loc string) {
	b, _ := json.Marshal(loc)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, `<!DOCTYPE html><meta charset="utf-8"><script>location.replace(%s);</script><noscript><meta http-equiv="refresh" content="0;url=%s"></noscript>`,
		string(b), html.EscapeString(loc))
}
