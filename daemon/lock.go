package daemon

import (
	"sync"

	"github.com/EmpiresHQ/tara-broker/store"
)

// Locker is the daemon's one unlock function. It verifies the owner's password
// and opens the data key through store.Keyring, then runs every step
// registered on unlock. The public lock stays closed while the steps run; it
// opens only after the last step succeeds.
type Locker struct {
	keys *store.Keyring

	opMu        sync.Mutex // serializes unlock and recovery operations
	mu          sync.Mutex // guards steps, afterUnlock and published
	steps       []func() error
	afterUnlock []func()
	published   bool
}

// NewLocker wraps the daemon's keyring with the unlock steps.
func NewLocker(keys *store.Keyring) *Locker {
	return &Locker{keys: keys}
}

// AddUnlockStep registers one step that runs after the key is opened. Tasks
// 059 and 060 use it to take over encrypted state on unlock. A step that
// returns an error leaves the broker locked.
func (l *Locker) AddUnlockStep(fn func() error) {
	if l == nil || fn == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.steps = append(l.steps, fn)
}

// AddAfterUnlock registers a callback that runs after the public lock opens.
func (l *Locker) AddAfterUnlock(fn func()) {
	if l == nil || fn == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.afterUnlock = append(l.afterUnlock, fn)
}

// Unlock is the one unlock function with fixed results: unlocked, wrong
// password, wait N seconds, no password set or recovery needed. Unlocked is
// returned only after every registered step succeeded.
func (l *Locker) Unlock(password string) store.UnlockResult {
	if l == nil || l.keys == nil {
		return store.UnlockResult{Status: store.UnlockRecoveryNeeded, Err: store.ErrKeyLocked}
	}
	l.opMu.Lock()
	defer l.opMu.Unlock()

	res := l.keys.Unlock(password)
	switch res.Status {
	case store.UnlockRecoveryNeeded:
		l.setPublished(false)
	case store.UnlockUnlocked:
		l.setPublished(false)
		if err := l.runSteps(); err != nil {
			l.keys.Lock()
			l.keys.SetKeyStatus(store.KeyStatusStepFailed)
			res.Status = store.UnlockRecoveryNeeded
			res.Err = err
			return res
		}
		l.setPublished(true)
		l.runAfterUnlock()
	}
	return res
}

// VerifyPassword checks the owner's password with the shared throttle without
// opening or closing the key.
func (l *Locker) VerifyPassword(password string) store.UnlockResult {
	if l == nil || l.keys == nil {
		return store.UnlockResult{Status: store.UnlockRecoveryNeeded, Err: store.ErrKeyLocked}
	}
	return l.keys.VerifyPassword(password)
}

// Locked reports whether the broker is locked. The public lock stays closed
// while unlock steps run.
func (l *Locker) Locked() bool {
	if l == nil || l.keys == nil || l.keys.Locked() {
		return true
	}
	l.mu.Lock()
	published := l.published
	l.mu.Unlock()
	return !published
}

// KeyStatus reports why the broker is locked.
func (l *Locker) KeyStatus() store.KeyStatus {
	if l == nil || l.keys == nil {
		return store.KeyStatusMissing
	}
	return l.keys.KeyStatus()
}

// EncryptCardPIN seals the ID card PIN1 with the open data key.
func (l *Locker) EncryptCardPIN(pin []byte) (string, error) {
	if l == nil || l.keys == nil {
		return "", store.ErrKeyLocked
	}
	return l.keys.EncryptCardPIN(pin)
}

// DecryptCardPIN opens the stored encrypted ID card PIN1.
func (l *Locker) DecryptCardPIN(ciphertext string) ([]byte, error) {
	if l == nil || l.keys == nil {
		return nil, store.ErrKeyLocked
	}
	return l.keys.DecryptCardPIN(ciphertext)
}

// RewrapWithPreviousPassword opens the existing key with the password it was
// wrapped with and wraps the same key again with the current password.
func (l *Locker) RewrapWithPreviousPassword(previous, current string) error {
	if l == nil || l.keys == nil {
		return store.ErrKeyLocked
	}
	l.opMu.Lock()
	defer l.opMu.Unlock()
	l.setPublished(false)
	if err := l.keys.RewrapWithPreviousPassword(previous, current); err != nil {
		return err
	}
	if err := l.runSteps(); err != nil {
		l.keys.Lock()
		l.keys.SetKeyStatus(store.KeyStatusStepFailed)
		return err
	}
	l.setPublished(true)
	l.runAfterUnlock()
	return nil
}

// CreateNewKey replaces the wrapped key with a new data key wrapped with the
// current password and unlocks it. It deletes nothing.
func (l *Locker) CreateNewKey(current string) error {
	if l == nil || l.keys == nil {
		return store.ErrKeyLocked
	}
	l.opMu.Lock()
	defer l.opMu.Unlock()
	l.setPublished(false)
	if err := l.keys.CreateNewKey(current); err != nil {
		return err
	}
	if err := l.runSteps(); err != nil {
		l.keys.Lock()
		l.keys.SetKeyStatus(store.KeyStatusStepFailed)
		return err
	}
	l.setPublished(true)
	l.runAfterUnlock()
	return nil
}

func (l *Locker) runAfterUnlock() {
	l.mu.Lock()
	hooks := append([]func(){}, l.afterUnlock...)
	l.mu.Unlock()
	for _, fn := range hooks {
		fn()
	}
}

func (l *Locker) runSteps() error {
	l.mu.Lock()
	steps := append([]func() error(nil), l.steps...)
	l.mu.Unlock()
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

func (l *Locker) setPublished(open bool) {
	l.mu.Lock()
	l.published = open
	l.mu.Unlock()
}
