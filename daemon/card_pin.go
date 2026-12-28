package daemon

import (
	"context"
	"errors"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

var (
	errCardPINMissing    = &cardResultError{err: errors.New("no ID card PIN1 is stored; enter it on the dashboard"), code: "pin_missing"}
	errCardPINUnreadable = &cardResultError{err: errors.New("the stored ID card PIN1 cannot be read; enter it on the dashboard"), code: "pin_unreadable"}
	errCardPINInvalid    = &cardResultError{err: errors.New("the ID card PIN1 is invalid"), code: "bad_request"}
	errCardBrokerLocked  = errors.New(store.LockedMessage)
)

func validCardPIN(pin []byte) bool {
	if len(pin) < 4 || len(pin) > 12 {
		return false
	}
	for _, b := range pin {
		if b < '0' || b > '9' {
			return false
		}
	}
	return true
}

func clearCardPIN(pin []byte) {
	for i := range pin {
		pin[i] = 0
	}
}

// resolveCardPIN picks the PIN for one signing attempt: a newly entered owner
// PIN carried by the attempt, otherwise the stored encrypted row. It returns
// the ciphertext row used when the PIN came from storage.
func (s *cardSigner) resolveCardPIN(ctx context.Context) (pin []byte, usedCipher string, err error) {
	if attempt, ok := tara.CardAttemptFromContext(ctx); ok && attempt.PIN != "" {
		if attempt.Source != tara.Owner {
			return nil, "", errCardPINInvalid
		}
		pin = []byte(attempt.PIN)
		if !validCardPIN(pin) {
			clearCardPIN(pin)
			return nil, "", errCardPINInvalid
		}
		if s == nil || s.keys == nil || s.keys.Locked() {
			clearCardPIN(pin)
			return nil, "", errCardBrokerLocked
		}
		return pin, "", nil
	}
	if s == nil || s.store == nil || s.keys == nil {
		return nil, "", errCardPINMissing
	}
	ciphertext, present, err := s.store.CardPIN()
	if err != nil {
		return nil, "", errCardPINUnreadable
	}
	if !present {
		return nil, "", errCardPINMissing
	}
	plain, err := s.keys.DecryptCardPIN(ciphertext)
	if err != nil {
		if errors.Is(err, store.ErrKeyLocked) {
			return nil, "", errCardBrokerLocked
		}
		return nil, "", errCardPINUnreadable
	}
	if !validCardPIN(plain) {
		clearCardPIN(plain)
		return nil, "", errCardPINUnreadable
	}
	return plain, ciphertext, nil
}

// CardPINLoginSucceeded stores a newly entered owner PIN only after the whole
// login published its session.
func (s *cardSigner) CardPINLoginSucceeded(ctx context.Context) error {
	attempt, ok := tara.CardAttemptFromContext(ctx)
	if !ok || attempt.Source != tara.Owner || attempt.PIN == "" {
		return errCardPINInvalid
	}
	pin := []byte(attempt.PIN)
	defer clearCardPIN(pin)
	if !validCardPIN(pin) {
		return errCardPINInvalid
	}
	if s == nil || s.store == nil || s.keys == nil {
		return errCardPINMissing
	}
	if s.keys.Locked() {
		return store.ErrKeyLocked
	}
	ciphertext, err := s.keys.EncryptCardPIN(pin)
	if err != nil {
		return err
	}
	if s.now == nil {
		return errors.New("card clock is unavailable")
	}
	return s.store.SetCardPIN(ciphertext, s.now().Unix())
}

// cardPINReady reports whether an automatic card login can use a stored PIN.
// It never touches the card or records anything.
func (s *cardSigner) cardPINReady() (bool, string) {
	if s == nil || s.store == nil || s.keys == nil || s.keys.Locked() {
		return false, ""
	}
	ciphertext, present, err := s.store.CardPIN()
	if err != nil {
		return false, string(tara.CodeStorage)
	}
	if !present {
		return false, "pin_missing"
	}
	plain, err := s.keys.DecryptCardPIN(ciphertext)
	if err != nil {
		return false, "pin_unreadable"
	}
	ok := validCardPIN(plain)
	clearCardPIN(plain)
	if !ok {
		return false, "pin_unreadable"
	}
	return true, ""
}
