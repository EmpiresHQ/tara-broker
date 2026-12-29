package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// ErrSecretUnreadable is returned when a stored session secret cannot be
// decrypted. The row is kept: a later successful login replaces it.
var ErrSecretUnreadable = errors.New("stored secret cannot be decrypted")

const (
	// sessionEncryptionMetaKey records whether the one-time encryption of
	// plaintext session columns has completed. It starts pending in schema v16
	// and becomes done in the takeover transaction.
	sessionEncryptionMetaKey = "session_encryption"
	sessionEncryptionPending = "pending"
	sessionEncryptionDone    = "done"
)

func sessionCookiesAAD(service string) string {
	return "tara-broker:session:cookies:v1:" + service
}

func sessionLandingAAD(service string) string {
	return "tara-broker:session:landing:v1:" + service
}

// setCipher publishes or clears the immutable cipher key the store uses.
func (s *Store) setCipher(key []byte) {
	if s == nil {
		return
	}
	if len(key) == 0 {
		s.cipher.Store(nil)
		return
	}
	s.cipher.Store(&storeCipher{key: append([]byte(nil), key...)})
}

func (s *Store) cipherKey() []byte {
	if s == nil {
		return nil
	}
	state := s.cipher.Load()
	if state == nil {
		return nil
	}
	return state.key
}

func (s *Store) encryptSecret(plain []byte, aad string) (string, error) {
	key := s.cipherKey()
	if len(key) == 0 {
		return "", ErrKeyLocked
	}
	return encryptWithKey(key, plain, aad)
}

func (s *Store) decryptSecret(payload, aad string) ([]byte, error) {
	key := s.cipherKey()
	if len(key) == 0 {
		return nil, ErrKeyLocked
	}
	return decryptWithKey(key, payload, aad)
}

func (s *Store) encryptSessionCookies(service, encoded string) (string, error) {
	return s.encryptSecret([]byte(encoded), sessionCookiesAAD(service))
}

func (s *Store) decryptSessionCookies(service, payload string) (string, error) {
	plain, err := s.decryptSecret(payload, sessionCookiesAAD(service))
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func (s *Store) encryptSessionLanding(service, value string) (string, error) {
	return s.encryptSecret([]byte(value), sessionLandingAAD(service))
}

func (s *Store) decryptSessionLanding(service, payload string) (string, error) {
	plain, err := s.decryptSecret(payload, sessionLandingAAD(service))
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func sessionSecretError(service, field string, err error) error {
	if errors.Is(err, ErrKeyLocked) {
		return fmt.Errorf("unreadable session for service %q: %s: %w", service, field, ErrKeyLocked)
	}
	return fmt.Errorf("unreadable session for service %q: %s cannot be decrypted: %w",
		service, field, ErrSecretUnreadable)
}

// sessionSecretsReadableTx reports whether an existing session row for
// service (when present) has secrets that decrypt with the open key. A locked
// key or a damaged/old-key value counts as unreadable, so a card stop keeps
// the row instead of deleting it.
func (s *Store) sessionSecretsReadableTx(tx *sql.Tx, service string) (bool, error) {
	var cookies, landing any
	err := tx.QueryRow(`SELECT cookies, landing_value FROM sessions WHERE service = ?`, service).
		Scan(&cookies, &landing)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if cookieText, ok := cookies.(string); ok {
		if _, derr := s.decryptSessionCookies(service, cookieText); derr != nil {
			return false, nil
		}
	}
	if landing != nil {
		if landingText, ok := landing.(string); ok {
			if _, derr := s.decryptSessionLanding(service, landingText); derr != nil {
				return false, nil
			}
		}
	}
	return true, nil
}

// TakeoverSessions encrypts every legacy plaintext session secret once and
// records the takeover durably in the same transaction. It is idempotent once
// the marker is done, and a failure leaves the old state untouched.
func (s *Store) TakeoverSessions() error {
	return s.write(func(tx *sql.Tx) error {
		var marker string
		err := tx.QueryRow(`SELECT value FROM meta WHERE key = ?`, sessionEncryptionMetaKey).Scan(&marker)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			// A v16 database always has a marker; a missing one after damage is
			// never treated as legacy plaintext.
			return nil
		case err != nil:
			return err
		case marker == sessionEncryptionDone:
			return nil
		case marker != sessionEncryptionPending:
			// An unknown or damaged marker is handled without rewriting rows.
			return nil
		}

		type row struct {
			service       string
			cookies       any
			landing       any
			newCookie     any
			newLand       any
			plainCookie   string
			plainLanding  string
			hasCookie     bool
			hasLanding    bool
			sealedCookie  bool
			sealedLanding bool
		}
		var rows []row
		res, err := tx.Query(`SELECT service, cookies, landing_value FROM sessions ORDER BY service`)
		if err != nil {
			return err
		}
		for res.Next() {
			var r row
			if err := res.Scan(&r.service, &r.cookies, &r.landing); err != nil {
				res.Close()
				return err
			}
			rows = append(rows, r)
		}
		if err := res.Err(); err != nil {
			res.Close()
			return err
		}
		res.Close()

		for i := range rows {
			r := &rows[i]
			cookieText, ok := r.cookies.(string)
			if ok {
				r.hasCookie = true
				if strings.HasPrefix(cookieText, encryptedPrefix) {
					r.newCookie = cookieText
				} else {
					sealed, eerr := s.encryptSessionCookies(r.service, cookieText)
					if eerr != nil {
						return eerr
					}
					if plain, derr := s.decryptSessionCookies(r.service, sealed); derr != nil || plain != cookieText {
						if derr != nil {
							return userError(errors.New("encrypted session value cannot be verified"))
						}
						return userError(errors.New("encrypted session value changed on verification"))
					}
					r.plainCookie = cookieText
					r.newCookie = sealed
					r.sealedCookie = true
				}
			} else {
				r.newCookie = r.cookies
			}
			switch v := r.landing.(type) {
			case nil:
				r.newLand = nil
			case string:
				if strings.HasPrefix(v, encryptedPrefix) {
					r.newLand = v
				} else {
					sealed, eerr := s.encryptSessionLanding(r.service, v)
					if eerr != nil {
						return eerr
					}
					if plain, derr := s.decryptSessionLanding(r.service, sealed); derr != nil || plain != v {
						if derr != nil {
							return userError(errors.New("encrypted session value cannot be verified"))
						}
						return userError(errors.New("encrypted session value changed on verification"))
					}
					r.hasLanding = true
					r.plainLanding = v
					r.newLand = sealed
					r.sealedLanding = true
				}
			default:
				r.newLand = r.landing
			}
		}

		for i := range rows {
			r := &rows[i]
			if _, err := tx.Exec(
				`UPDATE sessions SET cookies = ?, landing_value = ? WHERE service = ?`,
				r.newCookie, r.newLand, r.service); err != nil {
				return err
			}
		}

		// Read every replaced row back in the same transaction before it commits.
		for i := range rows {
			r := &rows[i]
			var gotCookies, gotLanding any
			if err := tx.QueryRow(
				`SELECT cookies, landing_value FROM sessions WHERE service = ?`, r.service).
				Scan(&gotCookies, &gotLanding); err != nil {
				return err
			}
			if r.sealedCookie {
				got, ok := gotCookies.(string)
				if !ok {
					return userError(errors.New("encrypted session value was not readable after replacement"))
				}
				plain, derr := s.decryptSessionCookies(r.service, got)
				if derr != nil || plain != r.plainCookie {
					return userError(errors.New("encrypted session value was not readable after replacement"))
				}
			}
			if r.sealedLanding {
				got, ok := gotLanding.(string)
				if !ok {
					return userError(errors.New("encrypted session value was not readable after replacement"))
				}
				plain, derr := s.decryptSessionLanding(r.service, got)
				if derr != nil || plain != r.plainLanding {
					return userError(errors.New("encrypted session value was not readable after replacement"))
				}
			}
		}

		_, err = tx.Exec(
			`INSERT INTO meta(key, value) VALUES(?, ?)
			 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
			sessionEncryptionMetaKey, sessionEncryptionDone)
		return err
	})
}
