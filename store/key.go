package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The data key is wrapped with AES-256-GCM under a PBKDF2-SHA256 key derived
// from the owner's password. The wrapper row carries its own salt, iteration
// count and key identifier; the initialization marker in meta survives a
// missing wrapper row and tells a never-initialized store apart from one whose
// wrapped key is gone. Encrypted values everywhere start with encryptedPrefix.
const (
	keyMarkerName        = "data_key_initialized"
	keyDefaultIterations = 600000
	keyMinIterations     = 1000
	keySaltLen           = 16
	keyNonceLen          = 12
	keyLen               = 32
	encryptedPrefix      = "tbenc:v1:"

	unlockWindow = 60 * time.Second
	unlockLimit  = 5
)

// LockedMessage is the fixed sentence shown on the dashboard, the control
// socket and MCP answers while the data key is locked.
const LockedMessage = "the broker is locked, the owner must enter the password"

// encryptedColumns is the one list of table and column pairs that hold
// encrypted values. A new table or column with encrypted data must be added
// here; TestEncryptedColumnsRegistryCoversSchema fails otherwise.
var encryptedColumns = []struct {
	table, column string
}{
	{"sessions", "cookies"},
	{"sessions", "landing_value"},
	{"card_pin", "ciphertext"},
}

// KeyStatus tells the owner why the broker is still locked.
type KeyStatus string

const (
	KeyStatusReady      KeyStatus = "ready"
	KeyStatusMissing    KeyStatus = "missing"
	KeyStatusDamaged    KeyStatus = "damaged"
	KeyStatusUnopenable KeyStatus = "unopenable"
	KeyStatusStepFailed KeyStatus = "step_failed"
)

// UnlockStatus is the fixed result of an unlock attempt.
type UnlockStatus string

const (
	UnlockUnlocked       UnlockStatus = "unlocked"
	UnlockWrongPassword  UnlockStatus = "wrong_password"
	UnlockWait           UnlockStatus = "wait"
	UnlockNoPassword     UnlockStatus = "no_password"
	UnlockRecoveryNeeded UnlockStatus = "recovery_needed"
)

// UnlockResult is one fixed unlock answer. At is the moment the decision was
// taken, for the audit row and the session. WaitSeconds is set for UnlockWait.
type UnlockResult struct {
	Status      UnlockStatus
	WaitSeconds int
	At          time.Time
	Err         error
	// Verified is true only when the password itself matched the stored hash.
	// RecoveryNeeded without Verified is an internal failure, not a login.
	Verified bool
}

var (
	// ErrKeyLocked is returned by Encrypt and Decrypt while no key is open.
	ErrKeyLocked = errors.New("the data key is locked")
	// ErrKeyMissing is returned when the initialized store has no wrapper row.
	ErrKeyMissing = errors.New("the data key is missing")
	// ErrKeyDamaged is returned when the wrapper row is malformed.
	ErrKeyDamaged = errors.New("the data key wrapper is damaged")
	// ErrKeyDoesNotMatch is returned when a password does not open the wrapper.
	ErrKeyDoesNotMatch = errors.New("the password does not open the data key")
	// ErrKeyAlreadyExists is returned by automatic creation when a key exists.
	ErrKeyAlreadyExists = errors.New("the data key already exists")
	// ErrEncryptedValuesExist is returned by automatic creation when encrypted
	// rows already exist somewhere.
	ErrEncryptedValuesExist = errors.New("encrypted values already exist")
	// ErrTooManyAttempts is returned when the shared password throttle refuses
	// another try.
	ErrTooManyAttempts = errors.New("too many password attempts")
)

type wrappedKey struct {
	keyID      string
	iterations int
	salt       []byte
	nonce      []byte
	wrapped    []byte
}

// Keyring is the in-memory holder of the open data key and the narrow cipher
// interface of tasks 059 and 060: Encrypt, Decrypt and Locked. The key exists
// only in memory; a restart starts locked.
type Keyring struct {
	st           *Store
	now          func() time.Time
	iterations   int
	defaultCheck func(hash, password string) bool

	mu       sync.Mutex
	check    func(hash, password string) bool
	key      []byte
	failures []time.Time
	status   KeyStatus
}

// NewKeyring builds a locked key holder over st. now is the injected clock,
// iterations is the fallback PBKDF2 count when no stored hash names one, and
// check verifies the owner's password against the stored admin hash.
func NewKeyring(st *Store, now func() time.Time, iterations int, check func(hash, password string) bool) *Keyring {
	if st == nil {
		return nil
	}
	if now == nil {
		now = func() time.Time { return time.Time{} }
	}
	if iterations <= 0 {
		iterations = keyDefaultIterations
	}
	if iterations < keyMinIterations {
		iterations = keyMinIterations
	}
	if check == nil {
		check = func(string, string) bool { return false }
	}
	st.setCipher(nil)
	return &Keyring{
		st:           st,
		now:          now,
		iterations:   iterations,
		defaultCheck: check,
		check:        check,
	}
}

// SetPasswordCheck replaces the password check; nil restores the original.
// Tests use it to count checks without deriving a PBKDF2 key every time.
func (k *Keyring) SetPasswordCheck(fn func(hash, password string) bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if fn == nil {
		k.check = k.defaultCheck
		return
	}
	k.check = fn
}

// Locked reports whether no data key is open.
func (k *Keyring) Locked() bool {
	if k == nil {
		return true
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.key) == 0
}

// Lock forgets the open key in memory.
func (k *Keyring) Lock() {
	if k == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.clearKeyLocked()
	k.status = ""
}

// SetKeyStatus records the locked reason after an unlock step failed.
func (k *Keyring) SetKeyStatus(status KeyStatus) {
	if k == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.status = status
}

// Encrypt seals plaintext with the open key and a random nonce. aad names the
// purpose and row, for example "session:health"; it is authenticated but not
// stored in the result.
func (k *Keyring) Encrypt(plaintext []byte, aad string) (string, error) {
	if k == nil {
		return "", ErrKeyLocked
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.key) == 0 {
		return "", ErrKeyLocked
	}
	return encryptWithKey(k.key, plaintext, aad)
}

// Decrypt opens one value written by Encrypt with the same associated data.
func (k *Keyring) Decrypt(payload, aad string) ([]byte, error) {
	if k == nil {
		return nil, ErrKeyLocked
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.key) == 0 {
		return nil, ErrKeyLocked
	}
	return decryptWithKey(k.key, payload, aad)
}

func encryptWithKey(key, plaintext []byte, aad string) (string, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, keyNonceLen)
	if _, err := rand.Read(nonce); err != nil {
		return "", errors.New("cannot read random bytes for the nonce")
	}
	sealed := gcm.Seal(nil, nonce, plaintext, []byte(aad))
	out := make([]byte, 0, len(nonce)+len(sealed))
	out = append(out, nonce...)
	out = append(out, sealed...)
	return encryptedPrefix + base64.RawStdEncoding.EncodeToString(out), nil
}

func decryptWithKey(key []byte, payload, aad string) ([]byte, error) {
	if !strings.HasPrefix(payload, encryptedPrefix) {
		return nil, errors.New("value is not encrypted")
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(payload, encryptedPrefix))
	if err != nil || len(raw) < keyNonceLen+16 {
		return nil, errors.New("encrypted value is malformed")
	}
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, raw[:keyNonceLen], raw[keyNonceLen:], []byte(aad))
	if err != nil {
		return nil, errors.New("encrypted value cannot be opened")
	}
	return plain, nil
}

// KeyStatus reports the reason the key cannot be opened after an unlock
// attempt.
func (k *Keyring) KeyStatus() KeyStatus {
	if k == nil {
		return KeyStatusMissing
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.key) > 0 {
		return KeyStatusReady
	}
	if k.status != "" {
		return k.status
	}
	snap, err := k.st.keySnapshot()
	if err != nil {
		return KeyStatusDamaged
	}
	if snap.wrapper != nil {
		return KeyStatusUnopenable
	}
	if snap.marker || snap.encrypted {
		return KeyStatusMissing
	}
	return KeyStatusReady
}

// VerifyPassword checks the owner's password with the shared throttle without
// touching the key. Unlocked in the result means the password matched.
func (k *Keyring) VerifyPassword(password string) UnlockResult {
	if k == nil {
		return UnlockResult{Status: UnlockRecoveryNeeded, At: time.Time{}, Err: ErrKeyLocked}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	now := k.now()
	k.pruneLocked(now)
	if len(k.failures) >= unlockLimit {
		return k.waitLocked(now)
	}
	hash, err := k.st.AdminHash()
	if errors.Is(err, ErrNotFound) {
		return UnlockResult{Status: UnlockNoPassword, At: now}
	}
	if err != nil {
		return UnlockResult{Status: UnlockRecoveryNeeded, At: now, Err: err}
	}
	if !k.check(hash, password) {
		at := k.now()
		k.failures = append(k.failures, at)
		return UnlockResult{Status: UnlockWrongPassword, At: at}
	}
	return UnlockResult{Status: UnlockUnlocked, At: k.now(), Verified: true}
}

// Unlock verifies the owner's password and opens the data key. It is the one
// unlock implementation; the daemon wraps it with the unlock steps and hooks.
func (k *Keyring) Unlock(password string) UnlockResult {
	if k == nil {
		return UnlockResult{Status: UnlockRecoveryNeeded, At: time.Time{}, Err: ErrKeyLocked}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	now := k.now()
	k.pruneLocked(now)
	if len(k.failures) >= unlockLimit {
		return k.waitLocked(now)
	}
	hash, err := k.st.AdminHash()
	if errors.Is(err, ErrNotFound) {
		return UnlockResult{Status: UnlockNoPassword, At: now}
	}
	if err != nil {
		return UnlockResult{Status: UnlockRecoveryNeeded, At: now, Err: err}
	}
	if !k.check(hash, password) {
		at := k.now()
		k.failures = append(k.failures, at)
		return UnlockResult{Status: UnlockWrongPassword, At: at}
	}
	at := k.now()
	snap, err := k.st.keySnapshot()
	if err != nil {
		return UnlockResult{Status: UnlockRecoveryNeeded, At: at, Err: err, Verified: true}
	}
	if snap.wrapper != nil {
		key, openErr := openWrappedKey(password, snap.wrapper)
		if openErr == nil {
			k.setKeyLocked(key)
			k.status = KeyStatusReady
			return UnlockResult{Status: UnlockUnlocked, At: at, Verified: true}
		}
		k.clearKeyLocked()
		if errors.Is(openErr, ErrKeyDamaged) {
			k.status = KeyStatusDamaged
		} else {
			k.status = KeyStatusUnopenable
		}
		return UnlockResult{Status: UnlockRecoveryNeeded, At: at, Verified: true}
	}
	if snap.marker || snap.encrypted {
		k.clearKeyLocked()
		k.status = KeyStatusMissing
		return UnlockResult{Status: UnlockRecoveryNeeded, At: at, Verified: true}
	}
	key, err := k.st.createDataKey(password, iterationsFromHash(hash, k.iterations))
	if err != nil {
		if errors.Is(err, ErrKeyAlreadyExists) || errors.Is(err, ErrEncryptedValuesExist) {
			k.clearKeyLocked()
			k.status = KeyStatusMissing
			return UnlockResult{Status: UnlockRecoveryNeeded, At: at, Verified: true}
		}
		return UnlockResult{Status: UnlockRecoveryNeeded, At: at, Err: err, Verified: true}
	}
	k.setKeyLocked(key)
	k.status = KeyStatusReady
	return UnlockResult{Status: UnlockUnlocked, At: at, Verified: true}
}

// RewrapWithPreviousPassword opens the existing data key with the password it
// was wrapped with and wraps the same key again with the current admin
// password. Nothing is lost.
func (k *Keyring) RewrapWithPreviousPassword(previous, current string) error {
	if k == nil {
		return ErrKeyLocked
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	now := k.now()
	k.pruneLocked(now)
	if len(k.failures) >= unlockLimit {
		return ErrTooManyAttempts
	}
	if current == "" {
		return errors.New("current password is required")
	}
	snap, err := k.st.keySnapshot()
	if err != nil {
		return err
	}
	if snap.wrapper == nil {
		k.status = KeyStatusMissing
		return ErrKeyMissing
	}
	key, err := openWrappedKey(previous, snap.wrapper)
	if err != nil {
		if errors.Is(err, ErrKeyDamaged) {
			k.status = KeyStatusDamaged
			return ErrKeyDamaged
		}
		now := k.now()
		k.failures = append(k.failures, now)
		k.status = KeyStatusUnopenable
		return ErrKeyDoesNotMatch
	}
	hash, err := k.st.AdminHash()
	if err != nil {
		return err
	}
	wrapped, err := wrapKey(key, current, iterationsFromHash(hash, k.iterations), snap.wrapper.keyID)
	if err != nil {
		return err
	}
	if err := k.st.replaceDataKey(wrapped, true); err != nil {
		return err
	}
	k.setKeyLocked(key)
	k.status = KeyStatusReady
	return nil
}

// CreateNewKey replaces any wrapped key with a new random data key wrapped
// with the current admin password. It deletes no rows and creates no audit
// value of its own.
func (k *Keyring) CreateNewKey(current string) error {
	if k == nil {
		return ErrKeyLocked
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if current == "" {
		return errors.New("current password is required")
	}
	hash, err := k.st.AdminHash()
	if errors.Is(err, ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	key, keyID, err := newDataKey()
	if err != nil {
		return err
	}
	wrapped, err := wrapKey(key, current, iterationsFromHash(hash, k.iterations), keyID)
	if err != nil {
		return err
	}
	if err := k.st.replaceDataKey(wrapped, true); err != nil {
		return err
	}
	k.setKeyLocked(key)
	k.status = KeyStatusReady
	return nil
}

func (k *Keyring) setKeyLocked(key []byte) {
	for i := range k.key {
		k.key[i] = 0
	}
	k.key = append([]byte(nil), key...)
	if k.st != nil {
		k.st.setCipher(k.key)
	}
}

func (k *Keyring) clearKeyLocked() {
	for i := range k.key {
		k.key[i] = 0
	}
	k.key = nil
	if k.st != nil {
		k.st.setCipher(nil)
	}
}

func (k *Keyring) pruneLocked(now time.Time) {
	kept := k.failures[:0]
	for _, at := range k.failures {
		if now.Sub(at) <= unlockWindow {
			kept = append(kept, at)
		}
	}
	k.failures = kept
}

func (k *Keyring) waitLocked(now time.Time) UnlockResult {
	secs := 1
	if len(k.failures) >= unlockLimit {
		oldest := k.failures[len(k.failures)-unlockLimit]
		left := oldest.Add(unlockWindow).Sub(now)
		if left > 0 {
			secs = int((left + time.Second - 1) / time.Second)
		}
	}
	return UnlockResult{Status: UnlockWait, WaitSeconds: secs, At: now}
}

// keySnapshot is one consistent read of the key wrapper, the marker and
// whether any registered column holds an encrypted value.
type keySnapshot struct {
	wrapper   *wrappedKey
	marker    bool
	encrypted bool
}

func (s *Store) keySnapshot() (keySnapshot, error) {
	var snap keySnapshot
	err := s.read(func(tx *sql.Tx) error {
		var err error
		snap, err = s.keySnapshotTx(tx)
		return err
	})
	return snap, err
}

func (s *Store) keySnapshotTx(tx *sql.Tx) (keySnapshot, error) {
	var snap keySnapshot
	var marker string
	err := tx.QueryRow(`SELECT value FROM meta WHERE key = ?`, keyMarkerName).Scan(&marker)
	switch {
	case err == nil:
		snap.marker = marker != ""
	case errors.Is(err, sql.ErrNoRows):
	default:
		return snap, err
	}

	var w wrappedKey
	err = tx.QueryRow(
		`SELECT key_id, iterations, salt, nonce, wrapped FROM data_key WHERE id = 1`).
		Scan(&w.keyID, &w.iterations, &w.salt, &w.nonce, &w.wrapped)
	switch {
	case err == nil:
		snap.wrapper = &w
	case errors.Is(err, sql.ErrNoRows):
	default:
		return snap, err
	}

	encrypted, err := s.hasEncryptedValuesTx(tx)
	if err != nil {
		return snap, err
	}
	snap.encrypted = encrypted
	return snap, nil
}

// KeyInitialized reports whether the store was initialized: the marker exists,
// a wrapper row exists, or encrypted values exist anywhere. Existing encrypted
// data counts as initialized even when the marker is gone.
func (s *Store) KeyInitialized() (bool, error) {
	snap, err := s.keySnapshot()
	if err != nil {
		return false, err
	}
	return snap.marker || snap.wrapper != nil || snap.encrypted, nil
}

// WrappedKeyPresent reports whether the data_key wrapper row exists.
func (s *Store) WrappedKeyPresent() (bool, error) {
	snap, err := s.keySnapshot()
	if err != nil {
		return false, err
	}
	return snap.wrapper != nil, nil
}

// HasEncryptedValues reports whether any registered table and column holds a
// value in the encrypted format. It looks at the rows themselves, never at the
// marker.
func (s *Store) HasEncryptedValues() (bool, error) {
	var found bool
	err := s.read(func(tx *sql.Tx) error {
		var err error
		found, err = s.hasEncryptedValuesTx(tx)
		return err
	})
	return found, err
}

func (s *Store) hasEncryptedValuesTx(tx *sql.Tx) (bool, error) {
	for _, ref := range encryptedColumns {
		var one int64
		query := fmt.Sprintf(
			`SELECT 1 FROM "%s" WHERE typeof("%s") IN ('text','blob') AND CAST("%s" AS TEXT) LIKE ? LIMIT 1`,
			ref.table, ref.column, ref.column)
		err := tx.QueryRow(query, encryptedPrefix+"%").Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

// InitAdminHashWithKey stores the first admin password, the wrapped data key
// and the initialization marker in one transaction, with the audit row. It
// reports whether the row was inserted: false means an admin row already
// existed and nothing changed. Automatic key creation is refused when the
// store is already initialized or holds any encrypted value.
func (s *Store) InitAdminHashWithKey(hash, password string, iterations int, at int64, audit *AuditRow) (bool, error) {
	if iterations < keyMinIterations {
		return false, userError(fmt.Errorf("key iterations %d are below the minimum %d", iterations, keyMinIterations))
	}
	key, keyID, err := newDataKey()
	if err != nil {
		return false, err
	}
	wrapped, err := wrapKey(key, password, iterations, keyID)
	if err != nil {
		return false, err
	}
	inserted := false
	err = s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec(
			`INSERT INTO admin(id, password_hash, updated_at) VALUES(1, ?, ?)
			 ON CONFLICT(id) DO NOTHING`,
			hash, at)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		snap, err := s.keySnapshotTx(tx)
		if err != nil {
			return err
		}
		if snap.marker || snap.wrapper != nil {
			return userError(ErrKeyAlreadyExists)
		}
		if snap.encrypted {
			return userError(ErrEncryptedValuesExist)
		}
		if err := insertDataKeyTx(tx, wrapped); err != nil {
			return err
		}
		if err := markKeyInitializedTx(tx); err != nil {
			return err
		}
		if err := insertAudit(tx, audit); err != nil {
			return err
		}
		inserted = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return inserted, nil
}

// ChangeAdminPassword updates the admin password hash and re-wraps the existing
// data key with the new password in the same transaction, with its audit row.
// If no wrapper row exists no key is created. A wrapper that the old password
// cannot open leaves everything unchanged.
func (s *Store) ChangeAdminPassword(newHash, oldPassword, newPassword string, iterations int, at int64, audit *AuditRow) error {
	err := s.write(func(tx *sql.Tx) error {
		var w wrappedKey
		err := tx.QueryRow(
			`SELECT key_id, iterations, salt, nonce, wrapped FROM data_key WHERE id = 1`).
			Scan(&w.keyID, &w.iterations, &w.salt, &w.nonce, &w.wrapped)
		switch {
		case err == nil:
			key, openErr := openWrappedKey(oldPassword, &w)
			if openErr != nil {
				return userError(openErr)
			}
			iters := iterationsFromHash(newHash, iterations)
			if iters < keyMinIterations {
				iters = keyMinIterations
			}
			nw, wrapErr := wrapKey(key, newPassword, iters, w.keyID)
			if wrapErr != nil {
				return wrapErr
			}
			if _, err := tx.Exec(
				`UPDATE data_key SET iterations = ?, salt = ?, nonce = ?, wrapped = ? WHERE id = 1`,
				nw.iterations, nw.salt, nw.nonce, nw.wrapped); err != nil {
				return err
			}
		case errors.Is(err, sql.ErrNoRows):
		default:
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO admin(id, password_hash, updated_at) VALUES(1, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET password_hash = excluded.password_hash, updated_at = excluded.updated_at`,
			newHash, at); err != nil {
			return err
		}
		return insertAudit(tx, audit)
	})
	return err
}

func (s *Store) createDataKey(password string, iterations int) ([]byte, error) {
	if iterations < keyMinIterations {
		iterations = keyMinIterations
	}
	key, keyID, err := newDataKey()
	if err != nil {
		return nil, err
	}
	wrapped, err := wrapKey(key, password, iterations, keyID)
	if err != nil {
		return nil, err
	}
	err = s.write(func(tx *sql.Tx) error {
		snap, err := s.keySnapshotTx(tx)
		if err != nil {
			return err
		}
		if snap.wrapper != nil || snap.marker {
			return userError(ErrKeyAlreadyExists)
		}
		if snap.encrypted {
			return userError(ErrEncryptedValuesExist)
		}
		if err := insertDataKeyTx(tx, wrapped); err != nil {
			return err
		}
		return markKeyInitializedTx(tx)
	})
	if err != nil {
		zeroBytes(key)
		return nil, err
	}
	return key, nil
}

func (s *Store) replaceDataKey(w wrappedKey, mark bool) error {
	return s.write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(
			`INSERT INTO data_key(id, key_id, iterations, salt, nonce, wrapped) VALUES(1, ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET key_id = excluded.key_id, iterations = excluded.iterations,
			   salt = excluded.salt, nonce = excluded.nonce, wrapped = excluded.wrapped`,
			w.keyID, w.iterations, w.salt, w.nonce, w.wrapped); err != nil {
			return err
		}
		if mark {
			return markKeyInitializedTx(tx)
		}
		return nil
	})
}

func insertDataKeyTx(tx *sql.Tx, w wrappedKey) error {
	_, err := tx.Exec(
		`INSERT INTO data_key(id, key_id, iterations, salt, nonce, wrapped) VALUES(1, ?, ?, ?, ?, ?)`,
		w.keyID, w.iterations, w.salt, w.nonce, w.wrapped)
	return err
}

func markKeyInitializedTx(tx *sql.Tx) error {
	_, err := tx.Exec(
		`INSERT INTO meta(key, value) VALUES(?, '1')
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, keyMarkerName)
	return err
}

func newDataKey() (key []byte, keyID string, err error) {
	key = make([]byte, keyLen)
	if _, err := rand.Read(key); err != nil {
		return nil, "", errors.New("cannot read random bytes for the data key")
	}
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		zeroBytes(key)
		return nil, "", errors.New("cannot read random bytes for the key identifier")
	}
	return key, base64.RawURLEncoding.EncodeToString(idBytes), nil
}

func wrapKey(key []byte, password string, iterations int, keyID string) (wrappedKey, error) {
	if iterations < keyMinIterations {
		iterations = keyMinIterations
	}
	if keyID == "" {
		return wrappedKey{}, errors.New("key identifier is empty")
	}
	salt := make([]byte, keySaltLen)
	if _, err := rand.Read(salt); err != nil {
		return wrappedKey{}, errors.New("cannot read random bytes for the key salt")
	}
	nonce := make([]byte, keyNonceLen)
	if _, err := rand.Read(nonce); err != nil {
		return wrappedKey{}, errors.New("cannot read random bytes for the key nonce")
	}
	derived, err := pbkdf2.Key(sha256.New, password, salt, iterations, keyLen)
	if err != nil {
		return wrappedKey{}, errors.New("cannot derive the key wrapping key")
	}
	defer zeroBytes(derived)
	gcm, err := newGCM(derived)
	if err != nil {
		return wrappedKey{}, err
	}
	sealed := gcm.Seal(nil, nonce, key, []byte(keyWrapAAD(keyID)))
	return wrappedKey{
		keyID:      keyID,
		iterations: iterations,
		salt:       salt,
		nonce:      nonce,
		wrapped:    sealed,
	}, nil
}

func openWrappedKey(password string, w *wrappedKey) ([]byte, error) {
	if w == nil {
		return nil, ErrKeyMissing
	}
	if w.keyID == "" || w.iterations < keyMinIterations || len(w.salt) != keySaltLen ||
		len(w.nonce) != keyNonceLen || len(w.wrapped) != keyLen+16 {
		return nil, ErrKeyDamaged
	}
	derived, err := pbkdf2.Key(sha256.New, password, w.salt, w.iterations, keyLen)
	if err != nil {
		return nil, errors.New("cannot derive the key wrapping key")
	}
	defer zeroBytes(derived)
	gcm, err := newGCM(derived)
	if err != nil {
		return nil, ErrKeyDamaged
	}
	key, err := gcm.Open(nil, w.nonce, w.wrapped, []byte(keyWrapAAD(w.keyID)))
	if err != nil {
		return nil, ErrKeyDoesNotMatch
	}
	if len(key) != keyLen {
		return nil, ErrKeyDamaged
	}
	return key, nil
}

func keyWrapAAD(keyID string) string {
	return "tara-broker:data-key:v1:" + keyID
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// iterationsFromHash returns the configured iteration floor, raised to the
// stored hash count when that is higher.
func iterationsFromHash(hash string, floor int) int {
	if floor < keyMinIterations {
		floor = keyMinIterations
	}
	parts := strings.Split(hash, "$")
	if len(parts) == 4 && parts[0] == "pbkdf2-sha256" {
		if n, err := strconv.Atoi(parts[1]); err == nil && n > floor {
			return n
		}
	}
	return floor
}

// cardPINAAD names the purpose and format version of the encrypted ID card
// PIN1 row.
const cardPINAAD = "tara-broker:card-pin:v1"

// EncryptCardPIN seals PIN1 with the open data key under the card PIN purpose.
func (k *Keyring) EncryptCardPIN(pin []byte) (string, error) {
	return k.Encrypt(pin, cardPINAAD)
}

// DecryptCardPIN opens the encrypted ID card PIN1 row.
func (k *Keyring) DecryptCardPIN(ciphertext string) ([]byte, error) {
	return k.Decrypt(ciphertext, cardPINAAD)
}

func zeroBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
