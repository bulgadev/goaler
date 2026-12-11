package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// Settings is a user's plaintext key/value metadata (passcode hash, passcode
// miss counter). It is deliberately separate from the encrypted content: the
// server must check a passcode before any data key is in play, and a hash of
// a 4-digit code gains nothing from encryption (see SECURITY.md).
type Settings struct {
	s      *Store
	userID int64
}

// Settings returns the metadata view for userID. It needs no key.
func (s *Store) Settings(userID int64) *Settings { return &Settings{s: s, userID: userID} }

// Get returns the value for key, or "" if unset.
func (st *Settings) Get(key string) (string, error) {
	var v string
	err := st.s.db.QueryRow(`SELECT value FROM settings WHERE user_id=? AND key=?`, st.userID, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get setting %s: %w", key, err)
	}
	return v, nil
}

func (st *Settings) Set(key, value string) error {
	_, err := st.s.db.Exec(`INSERT INTO settings(user_id, key, value) VALUES (?,?,?)
		ON CONFLICT(user_id, key) DO UPDATE SET value=excluded.value`, st.userID, key, value)
	if err != nil {
		return fmt.Errorf("set setting %s: %w", key, err)
	}
	return nil
}

func (st *Settings) Delete(key string) error {
	_, err := st.s.db.Exec(`DELETE FROM settings WHERE user_id=? AND key=?`, st.userID, key)
	return err
}

// Setting, SetSetting and DeleteSetting expose the same metadata on a
// UserStore; they work whether or not it holds the DEK.
func (u *UserStore) Setting(key string) (string, error) { return u.s.Settings(u.userID).Get(key) }
func (u *UserStore) SetSetting(key, value string) error {
	return u.s.Settings(u.userID).Set(key, value)
}
func (u *UserStore) DeleteSetting(key string) error { return u.s.Settings(u.userID).Delete(key) }
