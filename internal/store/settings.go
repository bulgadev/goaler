package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// Setting returns the value for key, or "" if unset.
func (u *UserStore) Setting(key string) (string, error) {
	var v string
	err := u.s.db.QueryRow(`SELECT value FROM settings WHERE user_id=? AND key=?`, u.userID, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get setting %s: %w", key, err)
	}
	return v, nil
}

func (u *UserStore) SetSetting(key, value string) error {
	_, err := u.s.db.Exec(`INSERT INTO settings(user_id, key, value) VALUES (?,?,?)
		ON CONFLICT(user_id, key) DO UPDATE SET value=excluded.value`, u.userID, key, value)
	if err != nil {
		return fmt.Errorf("set setting %s: %w", key, err)
	}
	return nil
}

func (u *UserStore) DeleteSetting(key string) error {
	_, err := u.s.db.Exec(`DELETE FROM settings WHERE user_id=? AND key=?`, u.userID, key)
	return err
}
