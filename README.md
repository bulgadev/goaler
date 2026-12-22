# Goaler

Self-hosted goals with points, Keep-style sticky notes, and a folder-based rich-text note editor. Built in Go with templ, htmx, and SQLite. Ships with a web server and a native desktop client (Go + Gio) that syncs with any Goaler server.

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

Everything is stored in `/data`: one SQLite file (`goaler.db`) and the encrypted image files (`blobs/`). Back up both together. No external database, cache, or mail server is required.

## Run from source

Requires Go 1.26 or newer. `templ` is pinned in `go.mod` and runs via `go tool templ`.

```sh
make web            # http://localhost:8080, data in ./goaler.db and ./blobs
make test           # go tool templ generate, go vet, go test
make desktop         # run the desktop client
make desktop-build   # -> desktop/build/bin/goaler
```

The desktop client needs cgo and, on Linux, the Wayland, X11, EGL and xkbcommon development headers (Arch: `wayland libx11 libxkbcommon-x11 libxcursor libxfixes mesa`; Debian/Ubuntu: `libwayland-dev libx11-dev libx11-xcb-dev libxkbcommon-x11-dev libxcursor-dev libxfixes-dev libegl1-mesa-dev libgles2-mesa-dev`). It builds with `-tags novulkan`, so the Vulkan headers are optional.

## Configuration

Server flags and environment variables:

| Flag | Env var | Default | Purpose |
|---|---|---|---|
| `-addr` | `GOALER_ADDR` | `:8080` | Listen address |
| `-db` | `GOALER_DB` | `goaler.db` | SQLite database path |
| `-blob-dir` | `GOALER_BLOB_DIR` | `blobs` beside the database | Directory for encrypted image files |
| `-max-user-storage` | `GOALER_MAX_USER_STORAGE` | `500M` | Image storage per user, in bytes or with a `K`, `M`, `G` or `T` suffix |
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

This prints the account's recovery key once. Store it somewhere safe; it is not kept anywhere. The key stays marked unconfirmed, so the web app asks the user to confirm it (or issue their own) after they sign in.

To migrate a pre-multiuser `goaler.db` file into an existing user account:

```sh
GOALER_USER_PASSWORD='alice-password' go run ./cmd/web -db /data/goaler.db -claim-legacy-to alice
```

The password is needed when the target account is encrypted, so the claimed rows can be encrypted with its key. Accounts from before encryption, which have not signed in since, do not need it.

To rebuild the database file without free pages (for example after removing dormant accounts), so deleted or pre-encryption plaintext can't linger there:

```sh
go run ./cmd/web -db /data/goaler.db -vacuum
```

This runs `VACUUM` plus a write-ahead-log truncate. The server also does this once on first start after upgrading, and again after each legacy account is encrypted. It needs about the database's size in free RAM; it never writes temp files, so it works in a read-only container.

## How it works

### Goals and points

| Type | Behaviour |
|---|---|
| One-time | Check it once, done forever |
| Daily | Resets at midnight in the user's timezone |
| Weekly | Resets Monday 00:00 in the user's timezone |
| Repeatable | Press `+` as many times as you want; each completion pays out |

Each completion records its own point snapshot, so editing a goal's point value later does not change past totals. Unchecking removes the completion from the current period. Deleting a goal removes its completion history.

A goal can carry one colored flag: the flag button at the bottom of the goal popup opens a short list where you pick a flag or type a new name to create one. The flags show in a row above the list: tap one to hide its goals, tap again to bring them back. The pencil at the end of that row renames, recolors (tap the flag) or deletes flags. Hiding only filters the list; hidden goals still pay out and still count toward points. Flag names are encrypted like goal titles.

### Sticky notes and long-form notes

- The Todo view keeps colored quick notes below the goal checklist. Clicking outside a popup saves it; Escape discards; clearing a note deletes it.
- The Notes tab (`/docs`) provides a rich-text editor with nested folders, drag-and-drop moving, inline Markdown shortcuts (`**bold**`, `*italic*`, `` `code` ``, `||spoiler||`, `---`), spoilers for active recall (hidden until clicked, click again or Esc to hide; Ctrl+Shift+H), autosave, and `.md` export. HTML is sanitized server-side on save.
- Both take images: pick, paste or drop them (up to 10 per sticky note). JPEG, PNG, GIF and WebP up to 10 MB are accepted, turned upright, scaled down to 2048 px and stripped of metadata such as the GPS position. Animated GIFs up to 5 MB stay animated. A removed image is deleted from the server after a day, and until then still counts toward the storage limit.

### Calendar

Off by default; turn it on in Settings and a Calendar tab appears. It shows a month (weeks start on Monday, like weekly goals) and, beside it, the selected day: its events and the goals completed that day with the points they paid. Tap a day to select it, tap it again (or `+`) to add an event. Events have a title, a date, an optional start time (empty means all day), a color, and can repeat weekly, monthly or yearly. A monthly event on the 31st skips shorter months; a yearly one on Feb 29 only shows in leap years. Turning the calendar off hides it and keeps the events.

### Accounts and passcode lock

- Accounts use username + password (Argon2id). Email is optional and can be added later in Settings.
- Sign-up shows a one-time recovery key. With it, `/recover` sets a new password without losing data. Settings can issue a new key (needs the current password).
- A new recovery key counts as saved only after the user ticks "I saved my recovery key" and continues. Until then, every signed-in page shows a banner linking to Settings → Recovery key. That also covers a closed tab, a lost response, and older Android builds that don't display the key.
- Login sessions are stored in SQLite as a derived id plus an encrypted copy of the account key (`HttpOnly` cookie, 30 days), so restarts and deploys do not sign users out.
- Each user can also turn on an optional 4-digit passcode in Settings. Unlike login, the passcode unlock state is kept only in memory and in a browser session cookie. Closing the browser or desktop window locks the screen again without signing out of the account.
- Failed logins, recovery attempts and failed passcodes use exponential backoff (5 misses -> 1 min, 6 -> 5 min, 7 -> 15 min, 8+ -> 1 h). Ten passcode misses in a row on the web lock screen or `POST /api/v1/passcode/check` sign the account out everywhere. The Android app checks its passcode on the device when offline (see [SECURITY.md](SECURITY.md) §5).
- Cross-site state-changing requests are rejected via Go's `http.CrossOriginProtection`.

### Desktop client

`desktop/` is a native client drawn on the GPU with [Gio](https://gioui.org) (no web view). Like the Android app it talks to `/api/v1`, against `https://goaler.bulgaaw.com` by default or any self-hosted server (Settings, or `GOALER_SERVER` while signed out). It has the web app's screens: goals and sticky notes, the notes workspace with folders and a rich-text editor, settings, the passcode lock and the recovery key flow.

- Note edits save 800 ms after typing stops, over the version they were based on. If the note changed elsewhere, it asks which copy to keep; if it was deleted elsewhere, it offers to keep the text as a new note.
- Every save first writes a draft, removed once the server has the text, so edits survive crashes and lost connections. Drafts are sent when the app is next online. Goals and sticky notes still need a connection to change.
- Files (Linux paths): `~/.config/goaler/settings.json` (`0600`: server, session token, passcode verifier, window size, zoom), drafts in `~/.local/share/goaler`, cached server data in `~/.cache/goaler` (safe to delete). `GOALER_DESKTOP_HOME` puts all three under one directory.
- The passcode is checked by the server, or offline against a salted PBKDF2 verifier in `settings.json`; the unlocked state lives in memory only, so closing the window locks it again.
- Ctrl+= / Ctrl+- / Ctrl+0 zoom (default from `GOALER_SCALE` or the desktop's text scaling factor), Ctrl+L locks. In the editor: Ctrl+B/I/U, Ctrl+Shift+H spoiler, Ctrl+K link, Ctrl+Z / Ctrl+Shift+Z, Ctrl+Shift+V pastes plain text, Ctrl+click opens a link, Markdown shortcuts (`# `, `- `, `1. `, `> `, ```` ``` ````, `---`).
- Markdown copy and export are generated on the device from what is on screen; export uses the desktop's Save dialog (xdg portal).
- Upgrading from the old web-view client keeps the server URL, but needs one new sign-in: its session was a browser cookie, which the API does not accept.

### Phones

The web app works on phones and installs as a PWA (Add to Home Screen on iOS, Install app on Android). On Android there is also a native app.

### Android app

`android/` is a native Kotlin + Jetpack Compose client (no WebView). It talks to `/api/v1`, caches the last loaded data for reading offline, and keeps unsaved note edits as a local draft until the server accepts them. When sign-up or a first login returns a recovery key, it shows the key once with a copy button and a required confirmation. It keeps the key in memory only. A home-screen widget lists today's goals and checks them off in place; it shows only the logo while a passcode is on. The editor is native; the server converts note HTML to and from a block/span JSON format (`internal/store/blocks.go`).

Build (JDK 21, Android SDK with platform `android-37.2`):

```sh
cd android
./gradlew assembleDebug      # app/build/outputs/apk/debug/app-debug.apk
./gradlew testDebugUnitTest
./gradlew assembleRelease    # signed only when android/keystore.properties exists
```

`android/keystore.properties` (git-ignored) holds `storeFile`, `storePassword`, `keyAlias` and `keyPassword`. Create an upload key once with `keytool -genkeypair -v -keystore goaler-upload.jks -keyalg RSA -keysize 4096 -validity 10000 -alias upload` and keep it backed up outside the repo.

Debug builds may reach `http://10.0.2.2` (the host machine from the emulator); release builds require HTTPS.

### JSON API

`/api/v1` serves the mobile app. Clients sign in with `POST /api/v1/login` and send `Authorization: Bearer <token>`; app sessions last a year. Sign-up (and a first login on an account that predates encryption) returns a one-time `recovery_key` and its `recovery_key_id`. Once the user has saved it, confirm with `POST /api/v1/me/recovery-key/ack` and `{"recovery_key_id": "..."}`, which returns `204`. Until then, the user object (`GET /api/v1/me`) reports `"recovery_key_pending": true`. `POST /api/v1/recover` takes `username`, `recovery_key` and `new_password`; `POST /api/v1/me/recovery-key` takes `current_password` and returns a new key. All of these fields are additive: older clients ignore them. Goals also carry a `tag_id` (their flag, or `null`), `GET /api/v1/today` lists the flags under `tags` (`id`, `name`, `color`, `hidden`), and goal create and update accept `tag_id` (`0` clears it; setting a hidden flag shows it again). `POST /api/v1/tags` creates a flag from `name` and an optional `color` (an existing flag with the same name is returned instead), `PATCH /api/v1/tags/{id}` changes any of `name`, `color` and `hidden`, and `DELETE /api/v1/tags/{id}` removes it, leaving its goals unflagged. Write bodies must be `application/json`. `POST` creates accept an `Idempotency-Key` header so retries do not duplicate items. Notes carry a `version`; a stale `PUT /api/v1/docs/{id}` returns `409` with the current note. `POST /api/v1/images` uploads an image (multipart field `file`) and returns its `id`, size, `url` and `thumb_url`; `GET /api/v1/images/{id}` returns it, or its thumbnail with `?size=thumb`. Sticky notes list theirs under `images` and accept `image_ids`; docs carry them as `image` blocks. Clients that can edit notes with images send `X-Goaler-Features: images`; without it, saving a doc that has images is refused with `422 client_outdated`, so older apps can't delete them by accident. Errors look like `{"error":"code","message":"..."}`; see the comment at the top of `internal/web/api.go` for the codes.

### Security & encryption

Each account's content is encrypted at rest with its own key: goal titles, sticky notes, folder names, notes, images, calendar events (title, date and time) and email (XChaCha20-Poly1305, bound to owner, table, column and row). The key is stored only wrapped under the password (Argon2id + HKDF), the recovery key, and each live session token, none of which is written to disk. A copied database or backup holds ciphertext for content. Timestamps, points, colors and folder structure stay readable so the server can sort and total them.

This is not end-to-end encryption: a compromised running server can read data for signed-in users. [SECURITY.md](SECURITY.md) has the key hierarchy, threat model, data classification and key lifecycle.

Upgrading from a pre-encryption version signs everyone out once. On first start the server also rebuilds the database file (`VACUUM`), so notes deleted or edited before the upgrade don't linger in its free space. Each account is encrypted on its next password login, which shows a recovery key. Until that login, a wrong password for that account is checked with the old bcrypt hash, which answers faster than Argon2id. Backups taken before the upgrade still hold plaintext.

## Limitations

- Single-file SQLite storage (`SetMaxOpenConns(1)` in WAL mode). Fine for personal use and small instances, not meant for horizontal multi-node scaling.
- No SMTP integration or password reset by email. A forgotten password needs the recovery key; losing both the password and the recovery key means the account's data cannot be recovered, by the user or the server operator.
- Not end-to-end encrypted; see [SECURITY.md](SECURITY.md) for what is and is not protected.
- The desktop and Android apps save note drafts offline, but goals and sticky notes still need a connection to change.
- The desktop client has no drag and drop in the notes tree (use right-click, Move to) and no spell checking.
- Images: `.md` export links to them but does not include the files. The desktop client adds them only through the file picker (no paste or drop) and shows them only while online. Animated GIFs play on the web only.
- The calendar is web only for now (not in `/api/v1`, the Android or desktop apps, or MCP). Editing or deleting a repeating event changes the whole series; there are no per-occurrence exceptions, reminders or calendar import/export.

## License

Apache 2.0. See [LICENSE](LICENSE).
