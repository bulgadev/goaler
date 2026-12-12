package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const settingMCPEnabled = "mcp_enabled"

// OAuthClient is a dynamically registered OAuth 2.1 client (RFC 7591).
type OAuthClient struct {
	ClientID     string
	ClientName   string
	RedirectURIs []string
	CreatedAt    time.Time
	LastUsedAt   time.Time
}

// OAuthGrant is an active user-approved connection to an OAuth client.
type OAuthGrant struct {
	ID         int64
	UserID     int64
	ClientID   string
	ClientName string
	Scope      string
	CreatedAt  time.Time
	LastUsedAt time.Time
}

// OAuthCode is a short-lived, single-use authorization code carrying a
// code-wrapped copy of the user's DEK.
type OAuthCode struct {
	CodeID        string
	UserID        int64
	ClientID      string
	ClientName    string
	RedirectURI   string
	CodeChallenge string
	Resource      string
	Scope         string
	WrappedDEK    string
	ExpiresAt     time.Time
	CreatedAt     time.Time
}

// NewOAuthToken describes an access or refresh token row to insert.
type NewOAuthToken struct {
	TokenID    string
	Kind       string // "access" | "refresh"
	Scope      string
	WrappedDEK string
	ExpiresAt  time.Time
}

// OAuthRefreshRecord is the database state of a refresh token.
type OAuthRefreshRecord struct {
	TokenID    string
	GrantID    int64
	User       *User
	ClientID   string
	Scope      string
	WrappedDEK string
	UsedAt     time.Time // non-zero means already rotated (reuse detection)
	ExpiresAt  time.Time
}

// MCPPAT is a user-created personal access token for MCP clients.
type MCPPAT struct {
	ID         int64
	TokenID    string
	UserID     int64
	Name       string
	Scope      string
	ExpiresAt  time.Time // zero means no expiry
	CreatedAt  time.Time
	LastUsedAt time.Time // zero means never used
}

// deleteUserMCPTx removes all MCP/OAuth authorization codes, grants (cascading
// to access & refresh tokens), and personal access tokens for userID.
func deleteUserMCPTx(tx *sql.Tx, userID int64) error {
	for _, q := range []string{
		`DELETE FROM oauth_codes WHERE user_id=?`,
		`DELETE FROM oauth_grants WHERE user_id=?`,
		`DELETE FROM mcp_pats WHERE user_id=?`,
	} {
		if _, err := tx.Exec(q, userID); err != nil {
			return err
		}
	}
	return nil
}

// MCPEnabled reports whether the user has opted in to MCP access. Defaults to false.
func (s *Store) MCPEnabled(userID int64) (bool, error) {
	v, err := s.Settings(userID).Get(settingMCPEnabled)
	if err != nil {
		return false, err
	}
	return v == "1", nil
}

// SetMCPEnabled turns MCP access on or off for userID. Disabling MCP atomically
// revokes and deletes all OAuth grants, codes, tokens, and personal access tokens
// for that user so no MCP-wrapped DEK remains on disk.
func (s *Store) SetMCPEnabled(userID int64, enabled bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if enabled {
		if _, err := tx.Exec(`INSERT INTO settings(user_id, key, value) VALUES (?,?,?)
			ON CONFLICT(user_id, key) DO UPDATE SET value=excluded.value`,
			userID, settingMCPEnabled, "1"); err != nil {
			return fmt.Errorf("enable mcp: %w", err)
		}
	} else {
		if _, err := tx.Exec(`DELETE FROM settings WHERE user_id=? AND key=?`, userID, settingMCPEnabled); err != nil {
			return fmt.Errorf("disable mcp: %w", err)
		}
		if err := deleteUserMCPTx(tx, userID); err != nil {
			return fmt.Errorf("revoke mcp on disable: %w", err)
		}
	}
	return tx.Commit()
}

// ---- OAuth clients ----

func (s *Store) CreateOAuthClient(c OAuthClient) error {
	uris, err := json.Marshal(c.RedirectURIs)
	if err != nil {
		return fmt.Errorf("marshal redirect uris: %w", err)
	}
	now := s.now().Unix()
	_, err = s.db.Exec(
		`INSERT INTO oauth_clients(client_id, client_name, redirect_uris, created_at, last_used_at) VALUES (?,?,?,?,?)`,
		c.ClientID, c.ClientName, string(uris), now, now,
	)
	if err != nil {
		return fmt.Errorf("create oauth client: %w", err)
	}
	return nil
}

func (s *Store) OAuthClient(clientID string) (*OAuthClient, error) {
	var c OAuthClient
	var urisJSON string
	var created, lastUsed int64
	err := s.db.QueryRow(
		`SELECT client_id, client_name, redirect_uris, created_at, last_used_at FROM oauth_clients WHERE client_id=?`,
		clientID,
	).Scan(&c.ClientID, &c.ClientName, &urisJSON, &created, &lastUsed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get oauth client: %w", err)
	}
	if err := json.Unmarshal([]byte(urisJSON), &c.RedirectURIs); err != nil {
		return nil, fmt.Errorf("parse oauth client redirect_uris: %w", err)
	}
	c.CreatedAt = time.Unix(created, 0)
	c.LastUsedAt = time.Unix(lastUsed, 0)
	return &c, nil
}

// ---- OAuth authorization codes ----

func (s *Store) CreateOAuthCode(c OAuthCode) error {
	if c.CodeID == "" || c.WrappedDEK == "" {
		return errors.New("create oauth code: missing id or wrapped key")
	}
	now := s.now().Unix()
	_, err := s.db.Exec(
		`INSERT INTO oauth_codes(code_id, user_id, client_id, client_name, redirect_uri, code_challenge, resource, scope, wrapped_dek, expires_at, created_at)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		c.CodeID, c.UserID, c.ClientID, c.ClientName, c.RedirectURI, c.CodeChallenge, c.Resource, c.Scope, c.WrappedDEK, c.ExpiresAt.Unix(), now,
	)
	if err != nil {
		return fmt.Errorf("create oauth code: %w", err)
	}
	return nil
}

// ConsumeOAuthCode atomically reads and deletes an authorization code.
// It returns ErrNotFound if the code does not exist or has expired.
func (s *Store) ConsumeOAuthCode(codeID string) (*OAuthCode, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var c OAuthCode
	var expires, created int64
	err = tx.QueryRow(
		`SELECT code_id, user_id, client_id, client_name, redirect_uri, code_challenge, resource, scope, wrapped_dek, expires_at, created_at
		 FROM oauth_codes WHERE code_id=?`, codeID,
	).Scan(&c.CodeID, &c.UserID, &c.ClientID, &c.ClientName, &c.RedirectURI, &c.CodeChallenge, &c.Resource, &c.Scope, &c.WrappedDEK, &expires, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("lookup oauth code: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM oauth_codes WHERE code_id=?`, codeID); err != nil {
		return nil, fmt.Errorf("consume oauth code: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	c.ExpiresAt = time.Unix(expires, 0)
	c.CreatedAt = time.Unix(created, 0)
	if !c.ExpiresAt.After(s.now()) {
		return nil, ErrNotFound
	}
	return &c, nil
}

// ---- OAuth grants & tokens ----

// CreateOAuthGrantAndTokens creates a grant and its initial access + refresh tokens atomically.
func (s *Store) CreateOAuthGrantAndTokens(userID int64, clientID, clientName, scope string, access, refresh NewOAuthToken) (int64, error) {
	if access.TokenID == "" || access.WrappedDEK == "" || refresh.TokenID == "" || refresh.WrappedDEK == "" {
		return 0, errors.New("create oauth grant: missing token or wrapped key")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	now := s.now().Unix()
	res, err := tx.Exec(
		`INSERT INTO oauth_grants(user_id, client_id, client_name, scope, created_at, last_used_at) VALUES (?,?,?,?,?,?)`,
		userID, clientID, clientName, scope, now, now,
	)
	if err != nil {
		return 0, fmt.Errorf("insert oauth grant: %w", err)
	}
	grantID, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	for _, tok := range []NewOAuthToken{access, refresh} {
		if _, err := tx.Exec(
			`INSERT INTO oauth_tokens(token_id, grant_id, user_id, kind, scope, wrapped_dek, used_at, expires_at, created_at)
			 VALUES (?,?,?,?,?,?,0,?,?)`,
			tok.TokenID, grantID, userID, tok.Kind, tok.Scope, tok.WrappedDEK, tok.ExpiresAt.Unix(), now,
		); err != nil {
			return 0, fmt.Errorf("insert oauth %s token: %w", tok.Kind, err)
		}
	}
	if _, err := tx.Exec(`UPDATE oauth_clients SET last_used_at=? WHERE client_id=?`, now, clientID); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return grantID, nil
}

// OAuthAccessTokenUser resolves a live OAuth access token. It requires the
// account to have MCP enabled and to be encrypted.
func (s *Store) OAuthAccessTokenUser(tokenID string) (u *User, grantID int64, scope, wrappedDEK string, err error) {
	now := s.now().Unix()
	row := s.db.QueryRow(
		`SELECT u.id, u.username, u.email, u.password_hash, u.timezone, u.created_at,
		        u.wrapped_dek_pw, u.wrapped_dek_recovery, t.grant_id, t.scope, t.wrapped_dek
		 FROM oauth_tokens t
		 JOIN users u ON u.id = t.user_id
		 JOIN settings st ON st.user_id = u.id AND st.key = ? AND st.value = '1'
		 WHERE t.token_id=? AND t.kind='access' AND t.used_at=0 AND t.expires_at>? AND t.wrapped_dek<>'' AND u.wrapped_dek_pw<>''`,
		settingMCPEnabled, tokenID, now,
	)
	u = &User{}
	var created int64
	err = row.Scan(&u.ID, &u.Username, &u.sealedEmail, &u.PasswordHash, &u.Timezone, &created,
		&u.WrappedDEKPw, &u.WrappedDEKRecovery, &grantID, &scope, &wrappedDEK)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, "", "", ErrNotFound
	}
	if err != nil {
		return nil, 0, "", "", fmt.Errorf("lookup oauth access token: %w", err)
	}
	u.CreatedAt = time.Unix(created, 0)
	return u, grantID, scope, wrappedDEK, nil
}

func (s *Store) TouchOAuthGrant(grantID int64) {
	_, _ = s.db.Exec(`UPDATE oauth_grants SET last_used_at=? WHERE id=?`, s.now().Unix(), grantID)
}

// LookupOAuthRefreshToken returns a refresh token record, including already-used
// rows (so callers can detect refresh token replay and revoke the grant).
func (s *Store) LookupOAuthRefreshToken(tokenID string) (*OAuthRefreshRecord, error) {
	row := s.db.QueryRow(
		`SELECT u.id, u.username, u.email, u.password_hash, u.timezone, u.created_at,
		        u.wrapped_dek_pw, u.wrapped_dek_recovery,
		        t.token_id, t.grant_id, g.client_id, t.scope, t.wrapped_dek, t.used_at, t.expires_at
		 FROM oauth_tokens t
		 JOIN oauth_grants g ON g.id = t.grant_id
		 JOIN users u ON u.id = t.user_id
		 WHERE t.token_id=? AND t.kind='refresh' AND u.wrapped_dek_pw<>''`,
		tokenID,
	)
	rec := &OAuthRefreshRecord{User: &User{}}
	var created, usedAt, expiresAt int64
	err := row.Scan(
		&rec.User.ID, &rec.User.Username, &rec.User.sealedEmail, &rec.User.PasswordHash,
		&rec.User.Timezone, &created, &rec.User.WrappedDEKPw, &rec.User.WrappedDEKRecovery,
		&rec.TokenID, &rec.GrantID, &rec.ClientID, &rec.Scope, &rec.WrappedDEK, &usedAt, &expiresAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("lookup oauth refresh token: %w", err)
	}
	rec.User.CreatedAt = time.Unix(created, 0)
	if usedAt > 0 {
		rec.UsedAt = time.Unix(usedAt, 0)
	}
	rec.ExpiresAt = time.Unix(expiresAt, 0)
	return rec, nil
}

// RotateOAuthRefreshToken atomically marks oldTokenID as spent (wiping its
// wrapped_dek so it can never unwrap again) and inserts a fresh access+refresh
// pair on the same grant. Returns ErrConflict if oldTokenID was already used.
func (s *Store) RotateOAuthRefreshToken(oldTokenID string, grantID, userID int64, access, refresh NewOAuthToken) error {
	if access.TokenID == "" || access.WrappedDEK == "" || refresh.TokenID == "" || refresh.WrappedDEK == "" {
		return errors.New("rotate refresh token: missing token or wrapped key")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := s.now().Unix()
	res, err := tx.Exec(
		`UPDATE oauth_tokens SET used_at=?, wrapped_dek='' WHERE token_id=? AND grant_id=? AND kind='refresh' AND used_at=0`,
		now, oldTokenID, grantID,
	)
	if err != nil {
		return fmt.Errorf("spend refresh token: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConflict
	}
	// Drop old access tokens on this grant so only the freshly minted one stays active.
	if _, err := tx.Exec(`DELETE FROM oauth_tokens WHERE grant_id=? AND kind='access'`, grantID); err != nil {
		return err
	}
	for _, tok := range []NewOAuthToken{access, refresh} {
		if _, err := tx.Exec(
			`INSERT INTO oauth_tokens(token_id, grant_id, user_id, kind, scope, wrapped_dek, used_at, expires_at, created_at)
			 VALUES (?,?,?,?,?,?,0,?,?)`,
			tok.TokenID, grantID, userID, tok.Kind, tok.Scope, tok.WrappedDEK, tok.ExpiresAt.Unix(), now,
		); err != nil {
			return fmt.Errorf("insert rotated oauth %s token: %w", tok.Kind, err)
		}
	}
	if _, err := tx.Exec(`UPDATE oauth_grants SET last_used_at=? WHERE id=?`, now, grantID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ListOAuthGrants(userID int64) ([]*OAuthGrant, error) {
	rows, err := s.db.Query(
		`SELECT id, user_id, client_id, client_name, scope, created_at, last_used_at
		 FROM oauth_grants WHERE user_id=? ORDER BY last_used_at DESC, id DESC`, userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list oauth grants: %w", err)
	}
	defer rows.Close()
	var out []*OAuthGrant
	for rows.Next() {
		g := &OAuthGrant{}
		var created, lastUsed int64
		if err := rows.Scan(&g.ID, &g.UserID, &g.ClientID, &g.ClientName, &g.Scope, &created, &lastUsed); err != nil {
			return nil, err
		}
		g.CreatedAt = time.Unix(created, 0)
		g.LastUsedAt = time.Unix(lastUsed, 0)
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) RevokeOAuthGrant(userID, grantID int64) error {
	_, err := s.db.Exec(`DELETE FROM oauth_grants WHERE id=? AND user_id=?`, grantID, userID)
	return err
}

func (s *Store) RevokeOAuthGrantByID(grantID int64) error {
	_, err := s.db.Exec(`DELETE FROM oauth_grants WHERE id=?`, grantID)
	return err
}

// RevokeOAuthToken revokes an access token, or revokes the entire grant if tokenID
// belongs to a refresh token.
func (s *Store) RevokeOAuthToken(tokenID string) error {
	var grantID int64
	var kind string
	err := s.db.QueryRow(`SELECT grant_id, kind FROM oauth_tokens WHERE token_id=?`, tokenID).Scan(&grantID, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if kind == "refresh" {
		return s.RevokeOAuthGrantByID(grantID)
	}
	_, err = s.db.Exec(`DELETE FROM oauth_tokens WHERE token_id=?`, tokenID)
	return err
}

// ---- Personal Access Tokens ----

func (s *Store) CreateMCPPAT(userID int64, tokenID, name, scope, wrappedDEK string, expiresAt time.Time) (*MCPPAT, error) {
	if tokenID == "" || wrappedDEK == "" {
		return nil, errors.New("create pat: missing id or wrapped key")
	}
	now := s.now().Unix()
	var exp int64
	if !expiresAt.IsZero() {
		exp = expiresAt.Unix()
	}
	res, err := s.db.Exec(
		`INSERT INTO mcp_pats(token_id, user_id, name, scope, wrapped_dek, expires_at, created_at, last_used_at)
		 VALUES (?,?,?,?,?,?,?,0)`,
		tokenID, userID, name, scope, wrappedDEK, exp, now,
	)
	if err != nil {
		return nil, fmt.Errorf("create pat: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	p := &MCPPAT{
		ID:        id,
		TokenID:   tokenID,
		UserID:    userID,
		Name:      name,
		Scope:     scope,
		CreatedAt: time.Unix(now, 0),
	}
	if exp > 0 {
		p.ExpiresAt = time.Unix(exp, 0)
	}
	return p, nil
}

func (s *Store) ListMCPPATS(userID int64) ([]*MCPPAT, error) {
	rows, err := s.db.Query(
		`SELECT id, token_id, user_id, name, scope, expires_at, created_at, last_used_at
		 FROM mcp_pats WHERE user_id=? ORDER BY created_at DESC, id DESC`, userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list pats: %w", err)
	}
	defer rows.Close()
	var out []*MCPPAT
	for rows.Next() {
		p := &MCPPAT{}
		var exp, created, lastUsed int64
		if err := rows.Scan(&p.ID, &p.TokenID, &p.UserID, &p.Name, &p.Scope, &exp, &created, &lastUsed); err != nil {
			return nil, err
		}
		if exp > 0 {
			p.ExpiresAt = time.Unix(exp, 0)
		}
		p.CreatedAt = time.Unix(created, 0)
		if lastUsed > 0 {
			p.LastUsedAt = time.Unix(lastUsed, 0)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) DeleteMCPPAT(userID, patID int64) error {
	_, err := s.db.Exec(`DELETE FROM mcp_pats WHERE id=? AND user_id=?`, patID, userID)
	return err
}

// MCPPATUser resolves a live Personal Access Token. It requires MCP to be
// enabled for the owning account and the account to be encrypted.
func (s *Store) MCPPATUser(tokenID string) (u *User, patID int64, scope, wrappedDEK string, err error) {
	now := s.now().Unix()
	row := s.db.QueryRow(
		`SELECT u.id, u.username, u.email, u.password_hash, u.timezone, u.created_at,
		        u.wrapped_dek_pw, u.wrapped_dek_recovery, p.id, p.scope, p.wrapped_dek
		 FROM mcp_pats p
		 JOIN users u ON u.id = p.user_id
		 JOIN settings st ON st.user_id = u.id AND st.key = ? AND st.value = '1'
		 WHERE p.token_id=? AND (p.expires_at=0 OR p.expires_at>?) AND p.wrapped_dek<>'' AND u.wrapped_dek_pw<>''`,
		settingMCPEnabled, tokenID, now,
	)
	u = &User{}
	var created int64
	err = row.Scan(&u.ID, &u.Username, &u.sealedEmail, &u.PasswordHash, &u.Timezone, &created,
		&u.WrappedDEKPw, &u.WrappedDEKRecovery, &patID, &scope, &wrappedDEK)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, "", "", ErrNotFound
	}
	if err != nil {
		return nil, 0, "", "", fmt.Errorf("lookup pat: %w", err)
	}
	u.CreatedAt = time.Unix(created, 0)
	return u, patID, scope, wrappedDEK, nil
}

func (s *Store) TouchMCPPAT(patID int64) {
	_, _ = s.db.Exec(`UPDATE mcp_pats SET last_used_at=? WHERE id=?`, s.now().Unix(), patID)
}

// PruneExpiredMCP deletes expired OAuth codes, tokens, PATs, empty grants, and
// stale unused dynamically registered clients.
func (s *Store) PruneExpiredMCP() error {
	now := s.now().Unix()
	staleClient := s.now().Add(-30 * 24 * time.Hour).Unix()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`DELETE FROM oauth_codes WHERE expires_at<=?`, []any{now}},
		{`DELETE FROM oauth_tokens WHERE expires_at<=?`, []any{now}},
		{`DELETE FROM mcp_pats WHERE expires_at>0 AND expires_at<=?`, []any{now}},
		{`DELETE FROM oauth_grants WHERE NOT EXISTS (SELECT 1 FROM oauth_tokens t WHERE t.grant_id=oauth_grants.id)`, nil},
		{`DELETE FROM oauth_clients WHERE last_used_at<=? AND NOT EXISTS (SELECT 1 FROM oauth_grants g WHERE g.client_id=oauth_clients.client_id) AND NOT EXISTS (SELECT 1 FROM oauth_codes c WHERE c.client_id=oauth_clients.client_id)`, []any{staleClient}},
	} {
		if _, err := s.db.Exec(q.sql, q.args...); err != nil {
			return err
		}
	}
	return nil
}
