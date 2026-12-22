# Goaler Security Design: Encryption at Rest

This document describes how Goaler protects user data stored on the server, what that protection does and does not cover, and why the design looks the way it does. It is written against the code in `internal/vault`, `internal/store`, `internal/imaging`, `internal/auth` and `internal/web`; where this document and the code disagree, the code is authoritative and this document has a bug.

To report a vulnerability, open a private security advisory on the GitHub repository rather than a public issue.

---

## 1. Overview and key hierarchy

Goaler uses **session-wrapped per-user encryption at rest**. Every account has its own random 256-bit **data-encryption key (DEK)**. All personal content (goal titles, sticky notes, folder names, rich-text docs, images, calendar events, email address) is encrypted under that DEK before it reaches SQLite or, for image files, the disk. The DEK itself is never stored in the clear. It is stored only *wrapped* (encrypted) under key-encryption keys (KEKs) that come from secrets the server does not keep: the user's password, the user's recovery key, and each live session's bearer token.

```
                        ┌───────────────────────────── stored in users.password_hash ─────────┐
                        │                                                                     │
 password ──Argon2id(salt, m=64 MiB, t=3, p=1)──▶ master (32 B)                               │
                                                   ├─HKDF-SHA256(salt, "goaler-v1-auth")──────▶ auth verifier ──SHA-256──┘
                                                   └─HKDF-SHA256(salt, "goaler-v1-kek-pw")────▶ KEK_pw ───────────┐
                                                                                                                   │
 recovery key (256 bit, shown once) ──HKDF-SHA256("goaler-v1-kek-recovery")─────────────────▶ KEK_recovery ──────┤  XChaCha20-Poly1305
                                                                                                                   ├─ key wrap ─▶ DEK (32 B, per user)
 session token (256 bit, cookie/Bearer)                                                                            │                 │
     ├─HKDF-SHA256("goaler-v1-session-key")────────────────────────────────────────────────▶ KEK_sess ───────────┘                 │
     └─HKDF-SHA256("goaler-v1-session-id")─────▶ session id (stored as sessions.token_hash)                                       │
                                                                                                                                     ▼
                                                                         XChaCha20-Poly1305, AAD = goaler:v1:user:<uid>:<table>:<column>:<row>
                                                                                                                                     │
                                                       users.email · goals.title · notes.title/body · folders.name · docs.title/content
                                                       images.meta · image files (blobs/)
```

What is on disk per user:

| Stored value | Column | Unlocks |
|---|---|---|
| `argon2id$v=19$m=65536,t=3,p=1$<salt>$<SHA-256(auth verifier)>` | `users.password_hash` | Nothing. Only lets the server check a password. |
| `enc:v1:…` = Wrap(KEK_pw, DEK) | `users.wrapped_dek_pw` | The DEK, given the password |
| `enc:v1:…` = Wrap(KEK_recovery, DEK) | `users.wrapped_dek_recovery` | The DEK, given the recovery key |
| hex(HKDF(token, "session-id")) | `sessions.token_hash` | Nothing. Lookup key only. |
| `enc:v1:…` = Wrap(KEK_sess, DEK) | `sessions.wrapped_dek` | The DEK, given that session's token |

None of the three KEKs, the DEK, the password, the recovery key or any session token is ever written to disk.

### Request lifecycle

1. The browser sends its `HttpOnly` session cookie (or the app sends `Authorization: Bearer <token>`).
2. `vault.SplitSessionToken` derives the session id and `KEK_sess` from the token.
3. The session row is looked up by id. `KEK_sess` unwraps the session's copy of the DEK, with the user id and session id bound as associated data.
4. The DEK is attached to the request context. Every `store.UserStore` built for the request encrypts and decrypts with it.
5. When the handler returns, the middleware zeroes the DEK (`defer vault.Zero(dek)`).

Plaintext and the DEK exist only in process memory, only for the duration of a request.

---

## 2. Cryptographic primitives and design rationale

### Argon2id + HKDF domain separation (instead of bcrypt)

- **Argon2id** (`golang.org/x/crypto/argon2`) with the OWASP Password Storage Cheat Sheet parameters for a single-core budget: 64 MiB memory, 3 passes, 1 lane, a 16-byte random salt, and 32 bytes of output. Argon2id is memory-hard, which raises the cost of GPU/ASIC guessing far more than bcrypt's fixed 4 KiB state does. bcrypt also truncates passwords at 72 bytes and only produces a hash, while Goaler needs *key material*.
- One Argon2id run produces a 32-byte **master secret**. **HKDF-SHA256** (`crypto/hkdf`, salted with the same salt) then derives two independent outputs with distinct `info` labels:
  - `goaler-v1-auth` → the *auth verifier*. Only `SHA-256(verifier)` is stored, and it is compared with `crypto/subtle.ConstantTimeCompare`.
  - `goaler-v1-kek-pw` → `KEK_pw`, which wraps the DEK and is never stored.

  Because HKDF outputs under different labels are computationally independent, a stolen password hash yields neither `KEK_pw` nor any shortcut to it. An attacker who has the database still has to guess the password through Argon2id, and must do so separately for every user.
- The hash string records its parameters (`m=…,t=…,p=…`). Verification always uses the recorded parameters. A successful login with outdated parameters transparently re-derives the hash and re-wraps the DEK (`auth.Service.rehash`), so the cost can be raised later without a migration. Parsed parameters are bounded (≤ 1 GiB, ≤ 64 passes), so a corrupted or hostile row cannot turn a login into a resource bomb.
- **Concurrency bound.** Each Argon2id run allocates 64 MiB. `auth.Service` allows at most `min(max(GOMAXPROCS, 2), 4)` derivations at once. Without that limit, a burst of parallel login attempts (each for a different username, which slips past per-username throttles) would be a cheap way to exhaust memory.
- **Timing.** A login for an unknown username still runs one Argon2id derivation (`vault.BurnPassword`), so response time does not reveal which usernames exist. One exception during the transition from the pre-encryption release: a wrong password for a legacy account that has not signed in since the upgrade is checked with bcrypt, which is faster than Argon2id. Until that account's first successful login, response timing can tell an attacker that the username exists and is not yet upgraded. Rate limits still apply. The difference disappears once the account is upgraded or removed.

### XChaCha20-Poly1305 (instead of AES-GCM)

- All encryption (field ciphertexts and key wrapping) uses `chacha20poly1305.NewX`: a 256-bit key and a fresh **192-bit random nonce** for every encryption.
- With AES-GCM's 96-bit nonces, random nonces carry a real collision risk after about 2³² messages under one key, and a GCM nonce collision is catastrophic: it leaks the authentication key and the XOR of the plaintexts. A per-user DEK encrypts every save of every note for the life of the account, so nonces would have to be counted or keys rotated. XChaCha20's 192-bit nonce makes random nonces safe for any realistic volume, so there is no nonce state to persist.
- It is constant-time in pure Go on every platform (no dependence on AES-NI), and it is the same construction libsodium uses for `secretbox`-style storage.

### Row-bound associated data (AAD)

Every ciphertext is authenticated together with a context string it does not contain:

| Purpose | AAD |
|---|---|
| Field value | `goaler:v1:user:<user_id>:<table>:<column>:<row_id>` |
| Image file, thumbnail file, image metadata | `goaler:v1:user:<user_id>:images:<blob\|thumb\|meta>:<image_id>` |
| DEK wrapped by password | `goaler:v1:dek:pw:user:<user_id>` |
| DEK wrapped by recovery key | `goaler:v1:dek:recovery:user:<user_id>` |
| DEK wrapped by a session | `goaler:v1:dek:sess:user:<user_id>:<session_id>` |
| Idempotency-replay cache (memory only) | `goaler:v1:idem:<user_id> <method> <path> <key>` |

AEAD encryption alone gives confidentiality and integrity *of each blob*. Without AAD, someone with write access to the database could still move valid ciphertexts around: copy note 12's body into note 7, swap a doc's title and content, re-point a row's `user_id`, or graft one session's wrapped key onto another session. With the AAD bound to (owner, table, column, row), every one of those moves fails authentication. The tests in `internal/store/crypt_test.go` (`TestCiphertextSwapsAreRejected`) and `internal/auth/keys_test.go` (`TestTamperedSessionWrapIsRejected`) exercise exactly these attacks.

New rows get their row id from SQLite's `AUTOINCREMENT`, which only exists after the `INSERT`. Creates therefore run `INSERT` (placeholder) followed by `UPDATE` (ciphertext bound to the new id) inside **one transaction**. No row is ever committed unencrypted, and no ciphertext is ever bound to the wrong id. Images need no such step: their id is 128 random bits chosen before anything is written, so the files and the metadata are bound to it from the first write.

### Versioned envelopes

Ciphertexts are stored as `enc:v1:<base64url(nonce ‖ ciphertext ‖ tag)>`. The prefix names the format, so a future change (a new cipher, key rotation metadata, compression) can introduce `enc:v2:` and migrate row by row while `v1` rows stay readable. The prefix is **never trusted for decisions**: reads always decrypt and authenticate, and there is no "looks like plaintext, return as-is" fallback. A plaintext value injected into an encrypted column, or a field blanked to `''`, fails loudly instead of being displayed. For the same reason, empty strings are encrypted too: "this note has no title" is authenticated like any other value, and the read path has no plaintext branch.

### Binary envelopes (image files)

Image files use the same cipher through `vault.SealBytes` and `vault.OpenBytes`, but are stored as raw bytes instead of base64 text, which would add a third to their size:

```
0x01 ‖ nonce (24 B) ‖ ciphertext ‖ tag (16 B)
```

The first byte is the format version, the counterpart of `enc:v1:`. As with strings, there is no plaintext fallback: a file with another first byte, a truncated file, or one that fails authentication is an error. The all-zero key check applies too. The AAD names the owner, the image id and the part, so a file renamed to another image's name, copied to another user, or a thumbnail put in place of the full image fails to decrypt.

### Recovery keys

- 256 random bits plus a 24-bit checksum (`SHA-256("goaler-v1-recovery-check" ‖ key)[:3]`), written in **Crockford base32** as 14 groups of 4 characters (`7QXK-3M9V-…`). The alphabet has no `I`, `L`, `O` or `U`. Input is normalized forgivingly: case, whitespace and hyphens are ignored, and `O→0`, `I/L→1`.
- The checksum catches typos *before* any lookup or rate-limit accounting happens. It is a public function of the key and adds no secrecy.
- `KEK_recovery = HKDF-SHA256(key, "goaler-v1-kek-recovery")`. Stretching is unnecessary: the key already has 256 bits of entropy, so brute force is infeasible regardless of KDF cost. The user binding comes from the wrap's AAD.
- The key is shown once, in a response sent with `Cache-Control: no-store` and `Referrer-Policy: no-referrer`, and is never persisted or logged.
- **Acknowledgement.** Every newly issued key (sign-up, legacy upgrade, recovery, regeneration) also sets the per-user setting `recovery_key_pending`, in the same transaction that stores its wrap. The setting's value is the key's ID: the first 8 bytes of `SHA-256("goaler-v1-recovery-key-id\0" ‖ wrapped_dek_recovery)`. That is a hash of ciphertext already in the database, so it reveals nothing about the key. The flag is cleared only when the user confirms they saved *that* key (see §5, "Recovery-key acknowledgement"). A key that was never seen therefore keeps the account flagged: the tab was closed, the response was lost, or an older app build ignored the field.

### Session token splitting

The bearer token is 32 random bytes, base64url-encoded. The server derives two values from it with HKDF under different labels: the **session id** (stored as the lookup key) and **KEK_sess** (never stored). The lookup key and the decryption key are therefore independent. Reading the `sessions` table gives an attacker ids and wrapped DEKs, but nothing that unwraps them. A malformed token (wrong length or alphabet) is rejected before any database access.

### Memory hygiene

`vault.Zero` (`clear(b)`) is deferred on every master secret, KEK, raw recovery key and per-request DEK. The `UserStore` borrows the request's DEK rather than copying it, and treats an all-zero key as "no key" (`store.ErrLocked`), so a store handle that outlives its request fails closed instead of encrypting under zeros. `vault` enforces the same rule at the lowest level: `Seal`, `Open`, `WrapKey`, `UnwrapKey` and `RecoveryKEK` reject an all-zero 32-byte key with `vault.ErrZeroKey` (which wraps `ErrKeySize`), checked in constant time. Any other caller that holds a zeroed DEK, such as the idempotency replay cache in `internal/web/idem.go`, also fails closed. `ParseRecoveryKey` zeroes its decode buffer on every error path and rejects an all-zero key.

This is best-effort: Go's garbage collector can copy heap objects, and strings built from secrets (decrypted text, the displayed recovery key) cannot be wiped. Zeroing shrinks the window in which a core dump or swap page holds key material. It does not defend against an attacker who can read the memory of the running process.

---

## 3. Data classification

The columns in `goaler.db`:

| Table | Column | Stored as | Why |
|---|---|---|---|
| `users` | `id`, `created_at` | plaintext | Structural |
| | `username` | plaintext | Login looks it up (`UNIQUE COLLATE NOCASE`) before any key is available |
| | `email` | **encrypted** | Personal data. Never needed without the user present |
| | `password_hash` | Argon2id verifier digest | Verifies passwords. Reveals nothing about `KEK_pw` |
| | `timezone` | plaintext | Needed to compute "today" and weekly resets. Low sensitivity |
| | `wrapped_dek_pw`, `wrapped_dek_recovery` | wrapped key | Ciphertext of the DEK |
| `sessions` | `token_hash` (session id), `user_id`, `kind`, `expires_at`, `created_at` | plaintext | Lookup and expiry. The id is an HKDF output, not the token |
| | `wrapped_dek` | wrapped key | Ciphertext of the DEK under that session's KEK |
| `goals` | `id`, `user_id`, `kind`, `points`, `created_at` | plaintext | Scheduling and points arithmetic run in SQL |
| | `title` | **encrypted** | Content |
| `completions` | `id`, `goal_id`, `points`, `completed_at` | plaintext | `SUM()` / period queries for points. Reveals activity timing, not content |
| `notes` | `id`, `user_id`, `color`, `pinned`, `created_at`, `updated_at` | plaintext | UI ordering (`ORDER BY pinned, updated_at`) |
| | `title`, `body` | **encrypted** | Content |
| `folders` | `id`, `user_id`, `parent_id`, `created_at` | plaintext | Tree structure and cycle checks run in SQL |
| | `name` | **encrypted** | Content. Sorted in Go after decryption |
| `docs` | `id`, `user_id`, `folder_id`, `version`, `created_at`, `updated_at` | plaintext | Ordering and optimistic concurrency (`version`) |
| | `title`, `content` | **encrypted** | Content. HTML is sanitized *before* encryption |
| `images` | `id`, `user_id`, `size_bytes`, `has_thumb`, `created_at`, `orphaned_at` | plaintext | Quota sums and cleanup run in SQL without a key. The id is random |
| | `meta` (type, width and height of the image and its thumbnail) | **encrypted** | Describes content. Only needed with the user present |
| `note_images` | `note_id`, `image_id`, `position` | plaintext | Which sticky note shows which images, in which order. Lets cleanup find unused images without a key |
| `doc_images` | `doc_id`, `image_id` | plaintext | The same for docs. Rebuilt from the sanitized HTML on every save |
| `events` | `id`, `user_id`, `color`, `recur`, `created_at`, `updated_at` | plaintext | Display only. `recur` (weekly, monthly, yearly) says how often, not when |
| | `title`, `day`, `time_of_day` | **encrypted** | Content. A schedule is personal, so the date and time are sealed too; the month view decrypts the user's events and filters them in Go |
| `settings` | `user_id`, `key` | plaintext | |
| | `value` (`pin_hash`, `pin_fails`, `recovery_key_pending`, `calendar_enabled`) | bcrypt hash / counter / key ID / on-off flag | See below and §2 "Recovery keys" |

Outside `goaler.db`, in the blob directory (`-blob-dir`, by default `blobs/` beside the database):

| File | Stored as | Why |
|---|---|---|
| `<first 2 characters of id>/<id>.enc` | **encrypted** (`SealBytes`) | The image |
| `<first 2 characters of id>/<id>.thumb.enc` | **encrypted** (`SealBytes`) | Its thumbnail. Absent when the image is small enough to be its own |
| `.tmp/up-*` | **encrypted** | A file being written. It is sealed before it is written, then renamed into place |

Directories are created `0700` and files `0600`. Images live outside SQLite because the database has a single connection and runs `VACUUM` in memory, so large blobs would stall and bloat it. No plaintext image is ever written to disk, including during an upload (see §5, "Images").

**Why the passcode is not encrypted or part of the key hierarchy.** The optional 4-digit passcode has about 13 bits of entropy. No KDF can make that into a meaningful key, and its bcrypt hash can be brute-forced offline in seconds by anyone holding the database. It is therefore deliberately an *access gate* in front of an already-unlocked session, not a secret protecting data. Its strength comes from three things: unlock state lives only in server memory and a browser-session cookie; misses are throttled; and the 10th consecutive miss deletes every session row, which destroys every session-wrapped copy of the DEK (see §5). Knowing the passcode gives an attacker nothing without a session token.

---

## 4. Threat model and deliberate trade-offs

### The two candidate architectures

| | **Session-wrapped per-user encryption at rest (implemented)** | Full client-side zero-knowledge E2EE |
|---|---|---|
| Where plaintext exists | Server memory, during a request, for an authenticated user | Only on user devices |
| Server-rendered UI (templ + htmx) | Works unchanged | Impossible: the server cannot render what it cannot read. Needs a client-side SPA crypto layer |
| Server-side HTML sanitization (`SanitizeHTML`) | Enforced on every write and every render | The server cannot sanitize ciphertext. XSS defense moves entirely to every client |
| Markdown export, HTML⇄blocks conversion for the Android app | Server-side, one implementation | Must be reimplemented in every client (web JS, Kotlin, desktop) |
| Wails desktop client (thin proxy) | Works unchanged | Needs its own key management and crypto |
| Android `/api/v1` compatibility | 100% backward compatible: additive fields only (`recovery_key`, `recovery_key_id`, `user.recovery_key_pending`) plus one new endpoint (`POST /me/recovery-key/ack`) | Breaking API redesign |
| Stay signed in across reloads / restarts | Yes: the `HttpOnly` cookie *is* the session key | Needs the key re-derived from the password on every load, or kept in JS-accessible storage (XSS-exposed) |
| Live malicious server | Not protected | Protected (if the client code itself is trustworthy) |

For a self-hosted product whose clients are a server-rendered web UI, a thin desktop proxy and a native app built on a server-side format conversion, full E2EE would mean rewriting every client and moving the security-critical HTML sanitizer onto untrusted devices. It also wouldn't protect web users anyway, because a compromised server can serve malicious JavaScript to the very page doing the decryption. That is the well-known limit of browser E2EE without code signing. Goaler instead protects against the threats that actually dominate self-hosting: lost or leaked database files, backups and disk snapshots, and query-level bugs. It does this while keeping the architecture, the sanitizer and the clients intact.

### Protected against

- **Leaked `goaler.db`, image files, backups, disk snapshots, decommissioned disks.** Content columns and image files are ciphertext. Unwrapping any DEK requires a user's password (Argon2id-hardened, per-user salt), their 256-bit recovery key, or a live session token, and none of these is on disk.
- **SQL injection / query-level data exfiltration.** An injected `SELECT` returns ciphertext. DEKs exist only in request memory, never in the database.
- **Offline server or host compromise.** An attacker who images a powered-off server, or reads the volume without running Goaler, gets the same result as with a leaked file.
- **Administrator snooping on offline accounts.** An operator browsing the database (or running an altered binary) cannot read the data of users who have no live session. Signed-out users, users whose sessions expired, and users locked out by the 10-miss passcode rule have no unwrappable copy of their DEK on the server.
- **Ciphertext tampering and substitution.** Bit flips, truncation, plaintext injection, blanking, and cross-user, cross-table, cross-column or cross-row swaps are all detected by AEAD authentication with row-bound AAD, and reads fail closed.
- **Session table theft.** Session ids are HKDF outputs and the wrapped DEKs need the token itself. Stolen session rows can neither be replayed as cookies nor unwrapped.

### Not protected against (by design)

- **A live, compromised server or malicious operator.** Code running on the server while users are active sees the DEKs and plaintext of every request it serves. It can also capture passwords at login or recovery keys at recovery, and with them unwrap DEKs at will. Defending against the server is what E2EE does, and it is the explicit trade-off above. Mitigations here are operational: hardened host, read-only container, reviewed deploys.
- **A compromised client holding a valid session token.** The token *is* a key. Malware that reads a browser's cookies, the desktop client's `client.json` (`0600`), or the Android keystore can act as that user and read their data through the server until the session is revoked (sign out, password change, recovery, or 10 wrong passcodes).
- **Metadata and traffic analysis.** Usernames, timezones, row counts, timestamps (`created_at`, `updated_at`, `completed_at`), goal kinds and point values, note colors and pins, folder tree shape, doc versions, how many images a user has, their file sizes and which note or doc shows them, and **ciphertext lengths** (which reveal approximate content lengths) are all visible. Padding was not added. A one-word note and a 10 KB doc remain distinguishable.
- **Deleted or rolled-back files.** Someone with write access to the disk can delete an image file, or put back an older copy of the whole data directory. A missing file shows as a missing image. Tampering with a file's contents is detected.
- **Pre-upgrade copies.** Backups, snapshots or replicas taken before an account's first post-upgrade login hold that account's plaintext. Rotate them. Inside the live file, both the upgrade and the first start of this release scrub old plaintext, including records deleted or edited before the upgrade (see §5, "Plaintext scrubbing"). The filesystem or SSD underneath may still hold old blocks. That is outside SQLite's reach. Use full-disk encryption on the host.
- **Username enumeration through not-yet-upgraded accounts.** See §2 "Timing". This applies only to legacy accounts that have not signed in since the upgrade.
- **Weak passwords.** Argon2id raises the cost of offline guessing; it cannot make a dictionary password strong. The minimum length is 8.
- **Forgotten password *and* lost recovery key.** The data is unrecoverable. That is the point, and the UI says so when it shows the key.

---

## 5. Key lifecycle and operational security

### Sign-up (`auth.Register`)
1. Argon2id derives `KEK_pw` and the verifier digest. A fresh random DEK and a fresh recovery key are generated.
2. In **one transaction**, `store.CreateUser` inserts the user, wraps the DEK under `KEK_pw` and `KEK_recovery` (AAD bound to the new user id), and encrypts the email under the DEK.
3. A session is created holding its own wrap of the DEK. The recovery key is shown once: on the web, a dedicated page with a copy button and a required "I saved my recovery key" checkbox; in the API, `recovery_key` and `recovery_key_id` in the `201` response; from the CLI, printed to stdout with a warning. The same transaction marks the key unacknowledged (`recovery_key_pending`).

### Recovery-key acknowledgement
A one-time key can be lost before the user ever sees it. If the user later forgets their password, the data is gone for good. So the server tracks whether the current key was ever confirmed:

- **Set** (to the key's ID, inside the issuing transaction) by `CreateUser`, `UpgradeLegacyUser`, recovery (`ChangeCredentials` with a new recovery wrap) and `SetRecoveryWrap` (regeneration). Password changes keep the existing key and leave the flag unchanged.
- **Cleared only by an explicit confirmation of that key ID:**
  - *Web:* the one-time page's **Continue** button posts `next`, `key_id` and the ticked `saved=1` checkbox to `POST /recovery-key/ack`. Like every cookie-authenticated form, this route sits behind Go's `http.CrossOriginProtection` (CSRF) and the passcode gate. `next` is accepted only as a local path (`/…`; scheme-relative, absolute, backslash and control-character targets fall back to `/`). Without the ticked box nothing is cleared.
  - *API:* `POST /api/v1/me/recovery-key/ack` with `{"recovery_key_id": "…"}` returns `204`. An empty body acknowledges whichever key is pending.
  - Acknowledging a superseded key ID (for example, an old tab confirmed after a newer key was issued in another window) does not clear the newer key.
- **Warning:** while the flag is set, every signed-in web page (Todo, Notes, Settings) shows a banner saying the recovery key isn't confirmed saved, linking to `/settings#recovery-key` to issue a new one. `GET /api/v1/me` and the user object in login and sign-up responses report `"recovery_key_pending": true`.
- **Android:** the current app build shows `recovery_key` from login or sign-up in a dialog that can't be dismissed. It has copy-to-clipboard (marked sensitive) and a required "I saved my recovery key" checkbox, and it calls the ack endpoint before closing. The key is held in memory only. Older app builds ignore the new fields. Their users still get the persistent web banner, because the flag stays set.

### Active sessions
- Each login creates a new 256-bit token and a session row holding `Wrap(KEK_sess, DEK)`. Logging in again revokes the session the request arrived with (no session fixation).
- Web sessions last 30 days and app sessions 365 days. Expired rows are pruned every 6 hours, taking their wrapped DEKs with them.
- Browser cookies and app tokens are separate session kinds and are not interchangeable.

### Logout and passcode lockout: cryptographic locking
- **Logout** deletes the session row. That session's wrapped DEK is gone, and the token that could have unwrapped it is useless.
- **Ten consecutive wrong passcodes checked by the server** delete *every* session of the user. That covers the web lock screen (`POST /lock`, and the passcode prompts in Settings) and the API's `POST /api/v1/passcode/check`. The server is then left with only the password and recovery wraps, so the account's data is cryptographically locked until someone presents the password or recovery key. A thief holding an unlocked-but-passcode-protected browser cannot keep guessing.
- **The Android app's lock is enforced on the device.** It unlocks with the device's biometrics or screen lock, or with the passcode. Online, the passcode goes to `POST /api/v1/passcode/check` and counts toward the server's 10-miss lockout. Offline, it is checked locally against a PBKDF2 verifier of the last passcode the server accepted. After 5 local misses the app stops checking locally and requires the server. Offline misses and biometric unlocks never reach the server, so they cannot trigger the server-side lockout. The app's session token (in the Android keystore-encrypted prefs) remains valid until it is revoked.

### Password change (`auth.ChangePassword`)
1. The current password is verified (with per-user backoff). `KEK_pw` unwraps the DEK.
2. A new Argon2id hash and `KEK_pw'` are derived, and the **same DEK** is re-wrapped. Content rows are untouched: no re-encryption, constant time regardless of data size.
3. In **one transaction**: the hash and wrap are replaced (guarded by "password hash unchanged", optimistic concurrency), every session is revoked, and one fresh session is created for the caller.

The recovery key keeps working across password changes.

### Recovery (`/recover`, `POST /api/v1/recover`)
1. Input is normalized and checksum-verified. Typos are rejected before any lookup and are not counted as attempts.
2. Attempts are throttled exactly like login: per `ip:username` (5 → 1 min, 6 → 5 min, 7 → 15 min, 8+ → 1 h) and per username across all IPs (20 → 1 min, 30+ → 5 min). The limiters are separate from login's, so failed recovery guesses don't lock out password login, and vice versa. Wrong key and unknown user give the same answer.
3. `KEK_recovery` unwraps the DEK. A new password wrap **and a new recovery key** are created, and in **one transaction** (guarded by "recovery wrap unchanged", so two concurrent recoveries with the same key cannot both win) every session is revoked and a new one is started.
4. The **rotated** recovery key is displayed once. The key just used no longer works.

### Recovery-key regeneration (Settings → Recovery key, `POST /api/v1/me/recovery-key`)
The user confirms their current password (same per-user backoff as password change). The DEK is re-wrapped under a brand-new recovery key. In one transaction, guarded against concurrent regeneration, the old key is invalidated and the new one is marked pending acknowledgement. Sessions are unaffected. The API response carries `recovery_key` and `recovery_key_id`.

### Legacy account migration (zero data loss)
Databases from before this feature have bcrypt hashes, no wrapped keys, plaintext rows and old-style sessions.

1. **On startup** the schema migration adds the new columns and deletes every session that has no wrapped DEK. Such sessions can never unlock data, so every existing user signs in once. The first start of this release also scrubs the file's free pages (step 4).
2. **On that first password login**, `auth.Login` verifies the password with bcrypt. Then, in **one SQLite transaction** (`store.UpgradeLegacyUser`, guarded by "still the same bcrypt hash and still unencrypted"):
   1. the password hash is upgraded to Argon2id;
   2. a fresh DEK and a one-time recovery key are generated, and the DEK is wrapped under both KEKs;
   3. every plaintext row the user owns (email, goals, notes, folders, docs) is encrypted with row-bound AAD;
   4. any leftover legacy sessions for the user are deleted.

   If anything fails, the transaction rolls back and the account stays exactly as it was (`TestUpgradeLegacyUserIsAtomic`). If two devices sign in at once, exactly one upgrade wins and the other login unlocks the winner's key (`TestConcurrentLegacyLoginsUpgradeOnce`).
3. The recovery key is shown once: on a web page explaining that notes are now encrypted, or in the API login response's `recovery_key`. It stays pending until acknowledged, so an upgrade through an older app build that drops the field is caught by the web banner.
4. **Plaintext scrubbing.**
   - `PRAGMA secure_delete=ON` zeroes the space of records deleted or overwritten *while it is on*, which covers the rows the upgrade rewrites.
   - It does not reach records that were deleted or shortened *before* this release, while secure_delete was off. Those stay in SQLite free pages until the file is rebuilt. `store.ScrubFreePages` runs `VACUUM`, which rebuilds the file without free pages, followed by `PRAGMA wal_checkpoint(TRUNCATE)`, which moves the result out of the write-ahead log and truncates it. It runs:
     - once when a database is first opened by this release (recorded as `PRAGMA user_version = 1`), so pre-upgrade deleted or edited plaintext is gone at startup;
     - after every `UpgradeLegacyUser`;
     - after every encrypted `ClaimLegacyData`;
     - on demand with the `-vacuum` CLI flag.
   - Scrubs after an upgrade or claim run outside the write transaction, after it commits. If one fails, the error is logged and the operator can rerun it with `-vacuum`.
   - The connection runs with `PRAGMA temp_store=MEMORY`, so `VACUUM` builds its temporary copy in RAM. It works in the production container (`read_only: true`, no writable `/tmp`) and never spills database pages to a temp directory.
   - `TestLegacyUpgradeLeavesNoPlaintextBytesOnDisk` builds a legacy database with secure_delete off, writes and deletes a 16 KB doc and shortens a note, checks those bytes really are on disk, then upgrades. It asserts that none of the live plaintext and none of the deleted or overwritten markers remain anywhere in `goaler.db`, `goaler.db-wal` or `goaler.db-shm`.
   - Copies made before the upgrade are outside the server's reach (see §4).

Accounts that never sign in again stay plaintext until they do. Operators who want everything encrypted immediately should ask those users to sign in, or remove dormant accounts.

### Operator CLI
- `-create-user` creates a fully encrypted account and prints its recovery key once.
- `-create-user` leaves the key pending, so the user is asked to confirm it (or issue their own) on first sign-in.
- `-claim-legacy-to <user>` moves pre-multi-user rows (`user_id = 0`) into an account. For an encrypted account it requires `GOALER_USER_PASSWORD`, unwraps the DEK, and encrypts the claimed rows in the same transaction. For a not-yet-upgraded account the rows stay plaintext and are encrypted with the rest on its first login. Inside its transaction the claim re-reads the account's encryption state. If the account was upgraded after the lookup, it returns `ErrConflict` rather than attaching plaintext rows to an encrypted account.
- `-vacuum` runs `store.ScrubFreePages` (VACUUM + WAL truncate) and exits. Run it after removing dormant accounts, or any time you want the file rebuilt without free pages.

### Images (`internal/imaging`, `internal/store/images.go`)

**Upload** (`POST /images` on the web, `POST /api/v1/images` for the apps):

1. The multipart body is read into memory only, up to 10 MiB. `ParseMultipartForm` is not used, because it can spill uploads to a temp directory in plaintext.
2. The type is detected from the bytes; the client's file name and content type are ignored. Only JPEG, PNG, GIF and WebP pass. SVG, HTML and everything else is refused.
3. Dimensions are checked before any pixel is decoded (at most 8192 px per edge and 25 megapixels, and for GIFs at most 1000 frames and 250 megapixels over all frames), so a small file cannot expand into gigabytes. At most 4 images are processed at once, and a decoder panic is caught and treated as a broken image.
4. **Metadata is stripped.** The image is decoded, turned upright from its EXIF orientation, scaled down to at most 2048 px, and encoded again as JPEG (quality 85) or, with transparency, PNG. Only pixels survive: EXIF (including GPS position, camera and time), XMP, comments, color profiles, embedded thumbnails and trailing data are gone. Animated GIFs up to 5 MiB are the one exception to re-encoding: their frames are checked and copied block by block, leaving out comments, application data and anything after the trailer.
5. The image and its thumbnail are sealed with the request's DEK, written to `.tmp/`, synced and renamed into place. Then the `images` row is inserted, in a transaction that also checks the per-user quota (`-max-user-storage`, 500 MiB by default).

**Reading.** `GET /images/{id}` (session cookie, passcode gate) and `GET /api/v1/images/{id}` (Bearer token) look the image up by id *and* owner, so another user's id answers `404`. Responses carry the stored type, `X-Content-Type-Options: nosniff`, `Content-Security-Policy: default-src 'none'; sandbox` and `Cross-Origin-Resource-Policy: same-origin`. The web response is cached privately by the browser for a day and varies on the cookie. With a passcode set it is `no-store`, so a locked screen leaves no pictures in the browser cache.

**In docs.** The sanitizer keeps an `<img>` only if its source is exactly `/images/<id>` and the image belongs to the user, and rewrites it to one fixed form. External images, `data:` URLs and other users' ids are dropped, so opening a note never contacts another site.

**Cleanup without a key.** An image that no note or doc refers to any more, or was uploaded and never saved, gets a time in `orphaned_at`. `store.CollectImages` runs at startup and every 6 hours. It deletes images unreferenced for over 24 hours, and files that belong to no `images` row and are over an hour old (left by a crash mid-upload or a deleted user). It works from the plaintext link tables, ids and timestamps, so it needs no DEK and covers users who are signed out. The delay leaves room to undo a deletion. Until then the image stays on disk, encrypted, and counts toward the quota.

**On devices.** The Android app keeps images it has shown in its app-private storage (up to 200 MB), unencrypted apart from the device's own storage encryption, and clears them on sign-in and sign-out. The desktop client keeps them in memory only.

**Backups** need the blob directory as well as `goaler.db`. Files without the database cannot be decrypted; a database without the files shows its notes with missing images.

### Remote MCP, OAuth 2.1, and Personal Access Tokens (`internal/mcp`)
Remote MCP access is **off by default per account** (enabled explicitly in Settings → MCP & AI Agents) and can also be disabled server-wide with `-enable-mcp=false` / `GOALER_ENABLE_MCP=false` (which removes `/mcp`, `/oauth/*`, and `/.well-known/oauth-*` completely).

- **Same zero-plaintext-DEK-at-rest hierarchy:** OAuth authorization codes (`oauth-code`, 2-minute single-use), OAuth access tokens (`oauth-access`, 1-hour), OAuth refresh tokens (`oauth-refresh`, 90-day rotating), and Personal Access Tokens (`mcp-pat`, prefixed `glr_pat_`) each derive their database lookup ID and KEK through `vault.SplitToken` with distinct HKDF labels (`goaler-v1-<domain>-id` / `goaler-v1-<domain>-key`) and bind their wrapped DEK with `goaler:v1:dek:<domain>:user:<user_id>:<token_id>`. Tokens from one domain cannot unwrap keys in another domain or impersonate browser/app sessions.
- **PKCE & rotation:** OAuth 2.1 requires PKCE `S256` and exact redirect URI matching (`https://` or loopback `http://` only). Refresh tokens rotate on every use and wipe their `wrapped_dek` on spend; presenting an already-used refresh token immediately revokes the entire grant.
- **Defense-in-depth opt-out & revocation:** Both `OAuthAccessTokenUser` and `MCPPATUser` require `settings(mcp_enabled='1')` in SQL. Turning MCP off in Settings, changing password, recovering the account, or triggering the 10-miss passcode lockout atomically deletes all OAuth codes, grants (cascading to access/refresh tokens), and PATs for the user, scrubbing every MCP-wrapped DEK via `secure_delete`.
- **Least privilege:** Every OAuth grant and PAT carries either `read` (read-only; write/delete tools are omitted from `tools/list` and rejected by the dispatcher) or `read write`. Users can downgrade a client's requested write scope to read-only on the consent screen.

### Deployment notes
- Run behind TLS (Cloudflare Tunnel or a reverse proxy, with `GOALER_TRUST_PROXY=true` and an `https://` `GOALER_PUBLIC_URL` so cookies are `Secure`). Passwords, recovery keys and session tokens cross the wire on every request that needs them.
- Budget memory for Argon2id: up to 4 concurrent derivations × 64 MiB. Each `VACUUM` also needs roughly the database's size in RAM (`temp_store=MEMORY`), and it blocks other requests while it runs. That takes milliseconds for a typical Goaler database.
- Keep backups encrypted at the storage layer anyway. Defense in depth also covers the metadata listed in §4.

---

## 6. Verification

| Property | Test |
|---|---|
| HKDF domain separation (verifier ≠ KEK ≠ master, label uniqueness) | `internal/vault: TestDomainSeparation` |
| Argon2id hash format, verification, parameter bounds | `TestPasswordHashFormatAndVerify`, `TestVerifyPasswordRejectsBadHashes` |
| AEAD round-trips, wrong key, AAD mismatch, nonce/ciphertext/tag tampering | `TestSealOpenRoundTrip`, `TestOpenRejections`, `TestWrapUnwrap` |
| Session token splitting, recovery key format, normalization and checksum | `TestSessionTokenSplit`, `TestRecoveryKeyFormatAndParse` |
| All-zero keys rejected by every primitive | `TestZeroKeysAreRejected` |
| Encrypted CRUD for every table, sorted folders, sanitize-then-encrypt, raw `enc:v1:` on disk | `internal/store: TestEncryptedCRUDRoundTrip` |
| Locked store (no DEK / zeroed DEK) fails closed | `TestLockedUserStore` |
| Cross-row / cross-column / cross-table / cross-user swaps, plaintext injection, blanking | `TestCiphertextSwapsAreRejected` |
| Atomic legacy upgrade, rollback on failure | `TestUpgradeLegacyUser`, `TestUpgradeLegacyUserIsAtomic` |
| `temp_store=MEMORY` + `secure_delete`, one-time startup scrub, VACUUM with no usable `TMPDIR` | `TestOpenUsesMemoryTempStoreAndScrubsOnce` |
| Free pages from before the upgrade scrubbed by the upgrade and by an encrypted claim | `TestUpgradeLegacyUserScrubsOlderFreePages`, `TestEncryptedClaimScrubsFreePages` |
| Claim re-checks encryption state inside its transaction | `TestClaimLegacyDataRechecksEncryptionInTransaction` |
| `recovery_key_pending` set by every key issue, cleared only by that key's ID | `TestRecoveryKeyPendingLifecycle`, `TestLegacyUpgradeMarksRecoveryKeyPending` |
| Password change re-wraps without re-encrypting, revokes sessions | `internal/auth: TestChangePasswordRewrapsWithoutReencrypting` |
| Recovery: valid, invalid, typo, rate limiting, rotation | `TestRecoverAccount`, `TestRecoverAccountRateLimited`, `TestRegenerateRecoveryKey` |
| Legacy bcrypt upgrade, legacy session rejection, no plaintext left (SQL and raw bytes, including pre-upgrade deleted/edited records) | `TestLegacyAccountUpgradesOnLogin`, `TestConcurrentLegacyLoginsUpgradeOnce`, `TestLegacyUpgradeLeavesNoPlaintextBytesOnDisk` |
| Pending recovery key through sign-up, regeneration, recovery and concurrent legacy upgrade | `TestRecoveryKeyPendingUntilAcknowledged`, `TestLegacyUpgradeMarksRecoveryKeyPendingOnce` |
| Grafted / re-owned session wraps rejected | `TestTamperedSessionWrapIsRejected` |
| Web + API end-to-end (signup key page, `/recover`, settings regeneration, legacy upgrade, `no-store`) | `internal/web/crypto_test.go`: `TestSignupShowsRecoveryKeyAndEncryptsData`, `TestRecoverWithKeyWeb`, `TestSettingsRegenerateRecoveryKey`, `TestLegacyLoginUpgradesAndShowsRecoveryKey`, `TestAPIRecoveryKeyFlows`, `TestAPILegacyLoginReturnsRecoveryKey` |
| Acknowledgement form, banner, CSRF, local-only `next`, stale key IDs, API ack, older app caught by the web banner | `TestRecoveryKeyAckAndBanner`, `TestAckRedirectStaysOnSite`, `TestAPIRecoveryKeyAck`, `TestOldAppLegacyLoginIsCaughtByWebBanner` |
| Server-side passcode lockout (web and API) | `internal/auth: TestPINSignOutAfterTooManyMisses`, `TestConcurrentPINGuessesCannotBypassLockout`; `internal/web: TestAPIPasscodeCheck` |
| `SealBytes` / `OpenBytes`: format, round trip, wrong key, wrong AAD, tampering | `internal/vault: TestSealBytes` |
| Image files and metadata encrypted on disk, scoped to owner, swaps rejected | `internal/store: TestImageStoredEncryptedAndScoped` |
| EXIF orientation applied, metadata stripped (also from animated GIFs) | `internal/imaging: TestOrientationAppliedAndMetadataStripped`, `TestWebPOrientation`, `TestAnimatedGIF` |
| SVG and other non-images, decompression bombs refused; failed uploads leave no files | `TestRejectsNonImages`, `TestRejectsDecompressionBombs`, `internal/store: TestImageRejectionsLeaveNothing` |
| Docs show only the user's own uploaded images | `TestDocImagesSyncAndForeignReferences`, `TestSanitizeImages` |
| Cleanup of unused images and stray files without a key | `TestCollectImages` |
| Image endpoints: access control, headers, errors | `internal/web: TestWebImageUploadAndServe`, `TestImageUploadErrors`, `TestAPIImages` |
| Idempotency cache holds only ciphertext | `TestIdempotencyCacheHoldsOnlyCiphertext` |

Run everything with `make test` (`templ generate`, `go vet`, `go test`) and `go test -race ./...`. The Android client's wire-model tests are in `android/app/src/test/.../data/ModelsTest.kt` (`./gradlew testDebugUnitTest`).
