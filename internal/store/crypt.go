package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"goaler/internal/vault"
)

// ErrLocked is returned when an operation needs to read or write encrypted
// columns but the UserStore was built without the user's data key (DEK).
var ErrLocked = errors.New("store: user data key required")

// encryptedTables lists every column holding personal content, per table.
// users.email is handled separately (its "row" is the user itself). Every
// value in these columns, including the empty string, is stored as a
// vault envelope bound to (owner, table, column, row id); there is no
// plaintext fallback on read.
var encryptedTables = []struct {
	table string
	cols  []string
}{
	{"goals", []string{"title"}},
	{"notes", []string{"title", "body"}},
	{"folders", []string{"name"}},
	{"docs", []string{"title", "content"}},
}

// The events table (title, day, time_of_day) and tags.name are encrypted the
// same way but are not listed above: both were added after encryption at
// rest, so they never hold legacy plaintext rows for the upgrade and claim
// paths to seal. The same goes for images, whose files and metadata are bound
// to their random id instead (vault.ImageAAD).

// validDEK reports whether dek is usable: the right length and not
// all-zero. A DEK that was zeroed after its request ended must never be used
// to encrypt, so a zeroed key counts as "no key".
func validDEK(dek []byte) bool {
	if len(dek) != vault.KeySize {
		return false
	}
	var acc byte
	for _, b := range dek {
		acc |= b
	}
	return acc != 0
}

func sealField(dek []byte, userID int64, table, col string, rowID int64, v string) (string, error) {
	if !validDEK(dek) {
		return "", ErrLocked
	}
	env, err := vault.SealString(dek, v, vault.FieldAAD(userID, table, col, rowID))
	if err != nil {
		return "", fmt.Errorf("encrypt %s.%s: %w", table, col, err)
	}
	return env, nil
}

func openField(dek []byte, userID int64, table, col string, rowID int64, stored string) (string, error) {
	if !validDEK(dek) {
		return "", ErrLocked
	}
	v, err := vault.OpenString(dek, stored, vault.FieldAAD(userID, table, col, rowID))
	if err != nil {
		return "", fmt.Errorf("decrypt %s.%s row %d: %w", table, col, rowID, err)
	}
	return v, nil
}

// key returns the DEK or ErrLocked.
func (u *UserStore) key() ([]byte, error) {
	if !validDEK(u.dek) {
		return nil, ErrLocked
	}
	return u.dek, nil
}

func (u *UserStore) seal(table, col string, rowID int64, v string) (string, error) {
	return sealField(u.dek, u.userID, table, col, rowID, v)
}

func (u *UserStore) open(table, col string, rowID int64, stored string) (string, error) {
	return openField(u.dek, u.userID, table, col, rowID, stored)
}

// sealColumns encrypts vals (one per col) for row rowID of table and writes
// them, all inside tx. Used right after an INSERT, so the auto-increment id
// is part of the associated data from the very first write.
func (u *UserStore) sealColumns(tx *sql.Tx, table string, rowID int64, cols []string, vals []string) error {
	set := make([]string, len(cols))
	args := make([]any, 0, len(cols)+2)
	for i, c := range cols {
		env, err := u.seal(table, c, rowID, vals[i])
		if err != nil {
			return err
		}
		set[i] = c + "=?"
		args = append(args, env)
	}
	args = append(args, rowID, u.userID)
	_, err := tx.Exec(`UPDATE `+table+` SET `+strings.Join(set, ", ")+` WHERE id=? AND user_id=?`, args...)
	return err
}

// sealTableRows encrypts every row of table owned by fromUser for toUser
// (re-owning it when they differ) inside tx. Rows are read first and written
// afterwards, since one connection cannot interleave a cursor with writes.
// It is only ever run over plaintext rows: legacy accounts being upgraded,
// or pre-multiuser rows being claimed.
func sealTableRows(tx *sql.Tx, dek []byte, table string, cols []string, fromUser, toUser int64) (int64, error) {
	rows, err := tx.Query(`SELECT id, `+strings.Join(cols, ", ")+` FROM `+table+` WHERE user_id=?`, fromUser)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", table, err)
	}
	type row struct {
		id   int64
		vals []string
	}
	var all []row
	for rows.Next() {
		r := row{vals: make([]string, len(cols))}
		dst := []any{&r.id}
		for i := range r.vals {
			dst = append(dst, &r.vals[i])
		}
		if err := rows.Scan(dst...); err != nil {
			rows.Close()
			return 0, err
		}
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	set := make([]string, len(cols))
	for i, c := range cols {
		set[i] = c + "=?"
	}
	q := `UPDATE ` + table + ` SET ` + strings.Join(set, ", ") + `, user_id=? WHERE id=? AND user_id=?`
	for _, r := range all {
		args := make([]any, 0, len(cols)+3)
		for i, c := range cols {
			env, err := sealField(dek, toUser, table, c, r.id, r.vals[i])
			if err != nil {
				return 0, err
			}
			args = append(args, env)
		}
		args = append(args, toUser, r.id, fromUser)
		if _, err := tx.Exec(q, args...); err != nil {
			return 0, fmt.Errorf("encrypt %s row %d: %w", table, r.id, err)
		}
	}
	return int64(len(all)), nil
}
