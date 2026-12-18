package dashboard

import (
	"bytes"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// testPassword is long enough for HashPassword and is never printed in a
// failure message: a test that leaks it into the log would teach the reader a
// password, not a bug.
const testPassword = "correct horse battery"

// testPasswordIterations is the cheap iteration count every test hash uses.
// Production uses passwordIterations (600000); only TestProductionIterations
// pays that cost.
const testPasswordIterations = 1000

// passwordHashPrefix returns the algorithm and iteration fields of a stored
// hash, or "" when the hash does not have the four fields HashPassword writes.
// It never returns the salt or key, so failure messages never print them.
func passwordHashPrefix(hash string) string {
	parts := strings.Split(hash, "$")
	if len(parts) != 4 {
		return ""
	}
	return parts[0] + "$" + parts[1] + "$"
}

func TestHashAndCheck(t *testing.T) {
	hash, err := hashPassword(testPassword, testPasswordIterations)
	if err != nil {
		t.Fatalf("hashPassword returned an error: %v", err)
	}

	parts := strings.Split(hash, "$")
	if len(parts) != 4 {
		t.Fatalf("stored hash has %d fields, want 4", len(parts))
	}
	if parts[0] != "pbkdf2-sha256" {
		t.Fatalf("stored algorithm %q, want pbkdf2-sha256", parts[0])
	}
	if parts[1] != "1000" {
		t.Fatalf("stored iteration count %q, want 1000", parts[1])
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("stored salt is not base64: %v", err)
	}
	if len(salt) != 16 {
		t.Fatalf("stored salt is %d bytes, want 16", len(salt))
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil {
		t.Fatalf("stored key is not base64: %v", err)
	}
	if len(key) != 32 {
		t.Fatalf("stored key is %d bytes, want 32", len(key))
	}

	want, err := pbkdf2.Key(sha256.New, testPassword, salt, testPasswordIterations, 32)
	if err != nil {
		t.Fatalf("reference pbkdf2 failed: %v", err)
	}
	if !bytes.Equal(want, key) {
		t.Fatal("stored key is not PBKDF2-HMAC-SHA256 of the password with the stored salt")
	}
	if !CheckPassword(hash, testPassword) {
		t.Fatal("CheckPassword refused the password that was hashed")
	}
}

func TestProductionIterations(t *testing.T) {
	hash, err := HashPassword(testPassword)
	if err != nil {
		t.Fatalf("HashPassword returned an error: %v", err)
	}
	if got := passwordHashPrefix(hash); got != "pbkdf2-sha256$600000$" {
		t.Fatalf("HashPassword stored prefix %q, want pbkdf2-sha256$600000$", got)
	}

	// A dashboard built with the zero value uses the production iteration count
	// for its setup handler.
	s := openStore(t)
	broker := taratest.NewFakeBroker()
	clock := fakeportal.NewFakeClock(testStart)
	d, err := New(Options{
		Broker: broker,
		Store:  s,
		Clock:  clock,
		Hosts:  []string{testHost},
	})
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	fx := &authFixture{d: d, store: s, clock: clock, broker: broker}
	rec := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/setup",
		form:   url.Values{"password": {newSetupPassword}, "repeat": {newSetupPassword}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /setup with default iterations: status %d, want 303", rec.Code)
	}
	stored, err := s.AdminHash()
	if err != nil {
		t.Fatalf("AdminHash after setup: %v", err)
	}
	if got := passwordHashPrefix(stored); got != "pbkdf2-sha256$600000$" {
		t.Fatalf("dashboard with zero PasswordIterations stored prefix %q, want pbkdf2-sha256$600000$", got)
	}
}

func TestPasswordIterationsOption(t *testing.T) {
	s := openStore(t)
	base := Options{
		Broker: taratest.NewFakeBroker(),
		Store:  s,
		Clock:  fakeportal.NewFakeClock(testStart),
		Hosts:  []string{testHost},
	}
	cases := []struct {
		name       string
		iterations int
		wantErr    bool
	}{
		{"zero defaults to production", 0, false},
		{"minimum", 1000, false},
		{"one", 1, true},
		{"below minimum", 999, true},
		{"negative", -1, true},
	}
	for _, tc := range cases {
		opt := base
		opt.PasswordIterations = tc.iterations
		_, err := New(opt)
		switch {
		case tc.wantErr && err == nil:
			t.Errorf("%s: New accepted PasswordIterations %d", tc.name, tc.iterations)
		case !tc.wantErr && err != nil:
			t.Errorf("%s: New refused PasswordIterations %d: %v", tc.name, tc.iterations, err)
		}
	}
}

func TestWrongPassword(t *testing.T) {
	hash, err := hashPassword(testPassword, testPasswordIterations)
	if err != nil {
		t.Fatalf("hashPassword returned an error: %v", err)
	}
	if !CheckPassword(hash, testPassword) {
		t.Fatal("CheckPassword refused the right password")
	}
	wrong := []string{
		"correct horse batterY",
		"correct horse battery ",
		"Correct horse battery",
		"correct horse batter",
		"",
	}
	for i, password := range wrong {
		if CheckPassword(hash, password) {
			t.Errorf("wrong password %d was accepted", i)
		}
	}
}

func TestShortPasswordRejected(t *testing.T) {
	cases := []struct {
		name               string
		unit               string
		tooShort, accepted []int
	}{
		// "a" is one byte and one character.
		{"ascii", "a", []int{0, 1, 11}, []int{12, 13, 40}},
		// "õ" is two bytes and one character: six of them are twelve bytes
		// but only six characters.
		{"multibyte", "õ", []int{6, 11}, []int{12, 13}},
	}
	for _, tc := range cases {
		for _, n := range tc.tooShort {
			if _, err := hashPassword(strings.Repeat(tc.unit, n), testPasswordIterations); err == nil {
				t.Errorf("%s: hashPassword accepted a password of %d characters", tc.name, n)
			}
		}
		for _, n := range tc.accepted {
			password := strings.Repeat(tc.unit, n)
			hash, err := hashPassword(password, testPasswordIterations)
			if err != nil {
				t.Fatalf("%s: hashPassword refused a password of %d characters: %v", tc.name, n, err)
			}
			if !CheckPassword(hash, password) {
				t.Errorf("%s: CheckPassword refused the password of %d characters that was hashed", tc.name, n)
			}
		}
	}
}

func TestHashesDiffer(t *testing.T) {
	first, err := hashPassword(testPassword, testPasswordIterations)
	if err != nil {
		t.Fatalf("first hashPassword returned an error: %v", err)
	}
	second, err := hashPassword(testPassword, testPasswordIterations)
	if err != nil {
		t.Fatalf("second hashPassword returned an error: %v", err)
	}
	if first == second {
		t.Fatal("two hashes of the same password are identical; the salt is not random")
	}
	firstSalt := strings.Split(first, "$")[2]
	secondSalt := strings.Split(second, "$")[2]
	if firstSalt == secondSalt {
		t.Fatal("two hashes of the same password share a salt")
	}
	if !CheckPassword(first, testPassword) {
		t.Fatal("CheckPassword refused the first hash")
	}
	if !CheckPassword(second, testPassword) {
		t.Fatal("CheckPassword refused the second hash")
	}
}

func TestMalformedHash(t *testing.T) {
	valid, err := hashPassword(testPassword, testPasswordIterations)
	if err != nil {
		t.Fatalf("hashPassword returned an error: %v", err)
	}
	if !CheckPassword(valid, testPassword) {
		t.Fatal("CheckPassword refused a valid hash")
	}

	malformed := []string{
		"",
		"not-a-hash",
		"pbkdf2-sha256",
		"pbkdf2-sha256$600000",
		"pbkdf2-sha256$600000$c2FsdA",
		"pbkdf2-sha256$600000$c2FsdA$",
		"pbkdf2-sha256$$c2FsdA$a2V5",
		"pbkdf2-sha256$abc$c2FsdA$a2V5",
		"pbkdf2-sha256$-1$c2FsdA$a2V5",
		"pbkdf2-sha256$0$c2FsdA$a2V5",
		"pbkdf2-sha256$600000$$a2V5",
		"pbkdf2-sha256$600000$***$a2V5",
		"pbkdf2-sha256$600000$c2FsdA$***",
		"pbkdf2-sha256$600000$c2FsdA$a2V5$extra",
		"md5$600000$c2FsdA$a2V5",
		"pbkdf2-sha256$600000$c2FsdA$a2V5$a2V5",
	}
	for i, hash := range malformed {
		// A malformed hash must not panic and must not let anyone in, even
		// with a password that some other field of it pretends to belong to.
		if CheckPassword(hash, testPassword) {
			t.Errorf("malformed hash %d was accepted", i)
		}
		if CheckPassword(hash, "") {
			t.Errorf("malformed hash %d was accepted for the empty password", i)
		}
	}
}
