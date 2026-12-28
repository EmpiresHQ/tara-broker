// Package dashboard is the owner's web interface.
package dashboard

// HashPassword and CheckPassword implement contracts section 10: PBKDF2-HMAC-
// SHA256 with 600000 iterations, a 16-byte random salt and a 32-byte key,
// stored as "pbkdf2-sha256$<iterations>$<salt>$<key>" in raw standard base64.

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	passwordAlgorithm     = "pbkdf2-sha256"
	passwordIterations    = 600000
	passwordMinIterations = 1000
	passwordSaltLen       = 16
	passwordKeyLen        = 32
	passwordMinLen        = 12
)

// DefaultPasswordIterations is the production PBKDF2 count the dashboard uses
// and the data-key wrapper uses by default.
func DefaultPasswordIterations() int { return passwordIterations }

// HashPassword returns the stored form of password. A password shorter than
// passwordMinLen is refused; the message never contains the password.
func HashPassword(password string) (string, error) {
	return hashPassword(password, passwordIterations)
}

// hashPassword is the split-out derivation with an explicit iteration count.
// A password shorter than passwordMinLen and a count below the minimum are
// refused; neither message contains the password.
func hashPassword(password string, iterations int) (string, error) {
	if utf8.RuneCountInString(password) < passwordMinLen {
		return "", errors.New("password must be at least 12 characters")
	}
	if iterations < passwordMinIterations {
		return "", errors.New("password iterations are below the minimum")
	}
	salt := make([]byte, passwordSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", errors.New("cannot read random bytes for the salt")
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, iterations, passwordKeyLen)
	if err != nil {
		return "", errors.New("cannot derive the password key")
	}
	return passwordAlgorithm + "$" + strconv.Itoa(iterations) + "$" +
		base64.RawStdEncoding.EncodeToString(salt) + "$" +
		base64.RawStdEncoding.EncodeToString(key), nil
}

// CheckPassword reports whether password matches the stored hash. Any
// malformed hash is simply a mismatch: parsing never panics and never prints
// the hash.
func CheckPassword(hash, password string) bool {
	iterations, salt, key, ok := parsePasswordHash(hash)
	if !ok {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iterations, len(key))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, key) == 1
}

// parsePasswordHash splits a stored hash into its parameters. It reports false
// for anything that is not exactly what HashPassword writes, so that a short
// or empty key can never be compared as a match.
func parsePasswordHash(hash string) (iterations int, salt, key []byte, ok bool) {
	parts := strings.Split(hash, "$")
	if len(parts) != 4 || parts[0] != passwordAlgorithm {
		return 0, nil, nil, false
	}
	iterations, err := strconv.Atoi(parts[1])
	if err != nil || iterations <= 0 {
		return 0, nil, nil, false
	}
	salt, err = base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) != passwordSaltLen {
		return 0, nil, nil, false
	}
	key, err = base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(key) != passwordKeyLen {
		return 0, nil, nil, false
	}
	return iterations, salt, key, true
}
