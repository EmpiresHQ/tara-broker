package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// StoreCardPIN returns the stored encrypted ID card PIN1 row. It returns the
// ciphertext only; the caller decrypts it with the open data key.
func (s *Store) CardPIN() (string, bool, error) {
	var ciphertext string
	err := s.read(func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT ciphertext FROM card_pin WHERE id = 1`).Scan(&ciphertext)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return ciphertext, true, nil
}

// SetCardPIN replaces the one encrypted ID card PIN1 row.
func (s *Store) SetCardPIN(ciphertext string, at int64) error {
	if ciphertext == "" || !strings.HasPrefix(ciphertext, encryptedPrefix) {
		return userError(errors.New("card PIN must be encrypted"))
	}
	if at < 0 {
		return userError(errors.New("card PIN time is invalid"))
	}
	return s.write(func(tx *sql.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO card_pin(id, ciphertext, updated_at) VALUES(1, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET ciphertext = excluded.ciphertext, updated_at = excluded.updated_at`,
			ciphertext, at)
		return err
	})
}

// DeleteCardPIN removes the stored encrypted ID card PIN1 row.
func (s *Store) DeleteCardPIN() error {
	return s.write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM card_pin WHERE id = 1`)
		return err
	})
}

// DeleteCardPINIfMatch removes the stored ID card PIN1 row only while it is
// still the exact ciphertext the caller used.
func (s *Store) DeleteCardPINIfMatch(ciphertext string) (bool, error) {
	if ciphertext == "" {
		return false, nil
	}
	deleted := false
	err := s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM card_pin WHERE id = 1 AND ciphertext = ?`, ciphertext)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		deleted = n == 1
		return nil
	})
	if err != nil {
		return false, err
	}
	return deleted, nil
}

// LegacyCardPINPresent reports whether an old card.pin file exists in the
// state directory. It never reads the file.
func (s *Store) LegacyCardPINPresent() (bool, error) {
	if s == nil || s.stateDir == "" {
		return false, nil
	}
	_, err := os.Lstat(filepath.Join(s.stateDir, "card.pin"))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}
