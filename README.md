# Goaler

Self-hosted goals with points, Keep-style sticky notes, and a folder-based rich-text note editor. Built in Go with templ, htmx, and SQLite. Ships with a web server and a Wails desktop client that syncs with any Goaler server.

## Run with Docker

```sh
docker compose up -d
```

Or run the container directly:

```sh
docker build -t goaler:local .
docker run -d --name goaler \
  -p 127.0.0.1:8080:8080 \
  -v goaler-data:/data \
  -e GOALER_ALLOW_SIGNUP=true \
  -e GOALER_TRUST_PROXY=true \
  -e GOALER_PUBLIC_URL=https://goaler.example.com \
  goaler:local
```

Everything is stored in one SQLite file (`/data/goaler.db`). No external database, cache, or mail server is required.

## Run from source

Requires Go 1.26 or newer. `templ` is pinned in `go.mod` and runs via `go tool templ`.

```sh
make web            # http://localhost:8080, data in ./goaler.db
make test           # go tool templ generate, go vet, go test
make desktop-build  # -> desktop/build/bin/goaler
make desktop-dev    # wails dev mode
```

Building the desktop client also requires `go install github.com/wailsapp/wails/v2/cmd/wails@latest` and `webkit2gtk-4.1` on Linux.

## Configuration

Server flags and environment variables:

| Flag | Env var | Default | Purpose |
|---|---|---|---|
| `-addr` | `GOALER_ADDR` | `:8080` | Listen address |
| `-db` | `GOALER_DB` | `goaler.db` | SQLite database path |
| `-allow-signup` | `GOALER_ALLOW_SIGNUP` | `true` | Allow account registration at `/signup` |
| `-public-url` | `GOALER_PUBLIC_URL` | `""` | Canonical base URL for SEO tags and Secure cookies |
| `-trust-proxy` | `GOALER_TRUST_PROXY` | `false` | Behind a reverse proxy or Cloudflare Tunnel: trust `X-Forwarded-Proto` and use the rightmost `X-Forwarded-For` hop as the client IP (`CF-Connecting-IP` only when there is no `X-Forwarded-For`) |
| `-github-url` | `GOALER_GITHUB_URL` | repo URL | GitHub link shown on the homepage |

### Admin commands

When sign-ups are closed (`GOALER_ALLOW_SIGNUP=false`), you can create an account from the command line:

```sh
GOALER_USER_PASSWORD='your-password' go run ./cmd/web \
  -db /data/goaler.db \
  -create-user alice \
  -user-tz America/Sao_Paulo
```

To migrate a pre-multiuser `goaler.db` file into an existing user account:

```sh
go run ./cmd/web -db /data/goaler.db -claim-legacy-to alice
```

## How it works

### Goals and points

| Type | Behaviour |
|---|---|
| One-time | Check it once, done forever |
| Daily | Resets at midnight in the user's timezone |
| Weekly | Resets Monday 00:00 in the user's timezone |
| Repeatable | Press `+` as many times as you want; each completion pays out |

Each completion records its own point snapshot, so editing a goal's point value later does not change past totals. Unchecking removes the completion from the current period. Deleting a goal removes its completion history.

### Sticky notes and long-form notes

- The Todo view keeps colored quick notes below the goal checklist. Clicking outside a popup saves it; Escape discards; clearing a note deletes it.
- The Notes tab (`/docs`) provides a rich-text editor with nested folders, drag-and-drop moving, inline Markdown shortcuts (`**bold**`, `*italic*`, `` `code` ``, `---`), autosave, and `.md` export. HTML is sanitized server-side on save.

### Accounts and passcode lock

- Accounts use username + password (bcrypt-hashed). Email is optional and can be added later in Settings.
- Login sessions are stored hashed in SQLite (`HttpOnly` cookie, 30 days) so restarts and deploys do not sign users out.
- Each user can also turn on an optional 4-digit passcode in Settings. Unlike login, the passcode unlock state is kept only in memory and in a browser session cookie. Closing the browser or desktop window locks the screen again without signing out of the account.
- Failed logins and failed passcodes use exponential backoff (5 misses -> 1 min, 6 -> 5 min, 7 -> 15 min, 8+ -> 1 h).
- Cross-site state-changing requests are rejected via Go's `http.CrossOriginProtection`.

### Desktop client

`desktop/` is a thin Wails client that connects to a Goaler server (default `https://goaler.bulgaaw.com`, or any self-hosted server URL via Settings or `GOALER_SERVER`). It stores the server URL and login session token in `~/.config/goaler/client.json` (`0600`), keeps any 4-digit passcode unlock strictly in memory, and uses the native OS Save dialog when exporting Markdown.

## Limitations

- Single-file SQLite storage (`SetMaxOpenConns(1)` in WAL mode). Fine for personal use and small instances, not meant for horizontal multi-node scaling.
- No SMTP integration or automated password reset emails yet; password recovery on a self-hosted instance is done directly on the server.
- No offline write queue in the desktop client; it requires network access to the configured Goaler server.

## License

Apache 2.0. See [LICENSE](LICENSE).
