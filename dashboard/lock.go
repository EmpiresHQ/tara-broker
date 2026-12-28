package dashboard

import (
	"errors"
	"net/http"

	"github.com/EmpiresHQ/tara-broker/store"
)

// Unlocker is the daemon's unlock function as the dashboard sees it. Agents
// and the control socket have no route to recover a key.
type Unlocker interface {
	Unlock(password string) store.UnlockResult
	VerifyPassword(password string) store.UnlockResult
	Locked() bool
	KeyStatus() store.KeyStatus
	RewrapWithPreviousPassword(previous, current string) error
	CreateNewKey(current string) error
}

const (
	recoveryPreviousFailedText  = "The previous password does not open the data key."
	recoveryMissingKeyText      = "The data key is missing."
	recoveryDamagedKeyText      = "The data key is damaged."
	recoveryConfirmText         = "Confirm the new key first."
	recoveryStepFailedText      = "The broker could not be unlocked; the key is still locked."
	recoveryCurrentRequiredText = "The current password is required."
)

// verifyRecoveryCurrent checks the current admin password with the shared
// throttle. A failed check writes the refusal and returns false.
func (d *Dashboard) verifyRecoveryCurrent(w http.ResponseWriter, r *http.Request, current string) bool {
	if current == "" {
		page := d.servicesPage()
		page.Error = recoveryCurrentRequiredText
		d.render(w, r, http.StatusBadRequest, "services", page)
		return false
	}
	res := d.lock.VerifyPassword(current)
	switch res.Status {
	case store.UnlockWait:
		page := d.servicesPage()
		page.Error = tooManyText
		d.render(w, r, http.StatusTooManyRequests, "services", page)
		return false
	case store.UnlockWrongPassword:
		page := d.servicesPage()
		page.Error = wrongCurrentText
		d.render(w, r, http.StatusUnauthorized, "services", page)
		return false
	case store.UnlockUnlocked:
		if res.Verified {
			return true
		}
	}
	page := d.servicesPage()
	page.Error = recoveryStepFailedText
	d.render(w, r, http.StatusServiceUnavailable, "services", page)
	return false
}

// postRecoveryPrevious wraps the existing data key again with the current
// admin password after the owner enters the previous password and confirms
// the current one.
func (d *Dashboard) postRecoveryPrevious(w http.ResponseWriter, r *http.Request) {
	if d.lock == nil || !d.lock.Locked() {
		redirect(w, "/")
		return
	}
	current := r.PostFormValue("current")
	if !d.verifyRecoveryCurrent(w, r, current) {
		return
	}
	previous := r.PostFormValue("password")
	err := d.lock.RewrapWithPreviousPassword(previous, current)
	if err != nil {
		status := http.StatusUnauthorized
		msg := recoveryPreviousFailedText
		switch {
		case errors.Is(err, store.ErrTooManyAttempts):
			status, msg = http.StatusTooManyRequests, tooManyText
		case errors.Is(err, store.ErrKeyMissing):
			status, msg = http.StatusConflict, recoveryMissingKeyText
		case errors.Is(err, store.ErrKeyDamaged):
			status, msg = http.StatusConflict, recoveryDamagedKeyText
		case errors.Is(err, store.ErrKeyDoesNotMatch):
			status, msg = http.StatusUnauthorized, recoveryPreviousFailedText
		default:
			status, msg = http.StatusConflict, recoveryStepFailedText
		}
		page := d.servicesPage()
		page.Error = msg
		d.render(w, r, status, "services", page)
		return
	}
	redirect(w, "/")
}

// postRecoveryNewKey creates a new data key for an explicit owner recovery. It
// deletes nothing; rows encrypted with the old key stay until their own
// successful replacement.
func (d *Dashboard) postRecoveryNewKey(w http.ResponseWriter, r *http.Request) {
	if d.lock == nil || !d.lock.Locked() {
		redirect(w, "/")
		return
	}
	if r.PostFormValue("confirm") != "yes" {
		page := d.servicesPage()
		page.Error = recoveryConfirmText
		d.render(w, r, http.StatusBadRequest, "services", page)
		return
	}
	current := r.PostFormValue("current")
	if !d.verifyRecoveryCurrent(w, r, current) {
		return
	}
	if err := d.lock.CreateNewKey(current); err != nil {
		page := d.servicesPage()
		page.Error = recoveryStepFailedText
		d.render(w, r, http.StatusConflict, "services", page)
		return
	}
	redirect(w, "/")
}
