package dashboard

import (
	"errors"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/EmpiresHQ/tara-broker/store"
)

// The first-run setup page and the change-password page. Both write the admin
// password hash through the store, which writes the audit row in the same
// transaction. No password, old or new, appears in a log line, an error text or
// a rendered page.

// Texts these pages write themselves. They never quote what the owner typed.
const (
	// setPasswordTool is the audit tool of every row these pages write.
	setPasswordTool = "set-password"
	// mismatchText is shown when the two password fields differ.
	mismatchText = "The passwords do not match"
	// passwordShortText is shown when a password is shorter than the minimum.
	passwordShortText = "The password must be at least 12 characters"
	// wrongCurrentText is shown when the current password is wrong.
	wrongCurrentText = "Wrong current password"
	// passwordChangedText is the notice of a successful change.
	passwordChangedText = "Password changed."
	// keyRewrapFailedText is shown when the existing data key cannot be wrapped
	// again with the new password; the password is not changed then.
	keyRewrapFailedText = "The data key could not be wrapped again. The password was not changed."
)

// setupPage is what setup.html renders.
type setupPage struct {
	// Error is the sentence shown above the form. It is written by us and never
	// quotes a password.
	Error string
}

// passwordPage is what password.html renders. Error and Notice are never both
// set; both are written by us and never quote a password.
type passwordPage struct {
	Error  string
	Notice string
}

// getSetup shows the first-run form while no admin password is stored. Once a
// password exists the page is closed and sends the owner to the login page.
func (d *Dashboard) getSetup(w http.ResponseWriter, r *http.Request) {
	if !d.setupOpen(w) {
		return
	}
	d.render(w, r, http.StatusOK, "setup", setupPage{})
}

// setupOpen reports whether the setup page may still be used. It answers the
// request itself (a redirect when a password exists, a 503 when the store
// cannot be read) and returns false in those cases.
func (d *Dashboard) setupOpen(w http.ResponseWriter) bool {
	_, err := d.store.AdminHash()
	switch {
	case err == nil:
		redirect(w, "/login")
		return false
	case errors.Is(err, store.ErrNotFound):
		return true
	default:
		d.logger.Error("dashboard: cannot read the admin password", "error", err)
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return false
	}
}

// postSetup stores the first admin password and logs the owner in. A password
// stored meanwhile by another request wins: the init stores nothing and the
// owner is sent to the login page.
func (d *Dashboard) postSetup(w http.ResponseWriter, r *http.Request) {
	if !d.setupOpen(w) {
		return
	}
	password := r.PostFormValue("password")
	repeat := r.PostFormValue("repeat")
	if password != repeat {
		d.render(w, r, http.StatusBadRequest, "setup", setupPage{Error: mismatchText})
		return
	}
	hash, err := hashPassword(password, d.passwordIterations)
	if err != nil {
		// hashPassword refuses only a password that is too short here; New
		// already validated the iteration count. The message is ours and the
		// password is not in it.
		d.render(w, r, http.StatusBadRequest, "setup", setupPage{Error: passwordShortText})
		return
	}

	d.auth.cred.Lock()
	defer d.auth.cred.Unlock()

	now := d.clock.Now()
	inserted, err := d.store.InitAdminHashWithKey(hash, password, d.passwordIterations, now.Unix(), &store.AuditRow{
		At:      now.Unix(),
		Kind:    "admin",
		Agent:   adminAgent,
		Tool:    setPasswordTool,
		Outcome: "ok",
	})
	if err != nil {
		d.logger.Error("dashboard: cannot store the admin password", "error", err)
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	if !inserted {
		// Somebody set the password between the check and the insert.
		redirect(w, "/login")
		return
	}
	res := d.lock.Unlock(password)
	if res.Err != nil {
		d.logger.Error("dashboard: cannot unlock the new data key")
	}
	if (res.Status != store.UnlockUnlocked && res.Status != store.UnlockRecoveryNeeded) || !res.Verified {
		d.logger.Error("dashboard: the new data key is not open")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	sess, _, err := d.auth.openAt(res.At)
	if err != nil {
		d.logger.Error("dashboard: cannot start an admin session", "error", err)
		writeText(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	setSessionCookie(w, sess.id)
	redirect(w, "/")
}

// getPassword shows the change-password form. The session guard in front of
// the mux has already refused a request without a session.
func (d *Dashboard) getPassword(w http.ResponseWriter, r *http.Request) {
	d.render(w, r, http.StatusOK, "password", passwordPage{})
}

// postPassword changes the admin password. The current password is verified
// through the same throttle as a login; other sessions are ended on success so
// that a session opened with the old password does not outlive it.
func (d *Dashboard) postPassword(w http.ResponseWriter, r *http.Request) {
	password := r.PostFormValue("password")
	repeat := r.PostFormValue("repeat")
	current := r.PostFormValue("current")

	// Everything from here through ChangeAdminPassword and removeOthers runs under
	// the credential mutex. The session is checked again after taking it: a
	// concurrent password change may have ended this session while this
	// request waited.
	sess, hasSess := sessionFrom(r.Context())
	d.auth.cred.Lock()
	defer d.auth.cred.Unlock()
	if !hasSess {
		redirect(w, "/login")
		return
	}
	if _, ok := d.auth.touch(d.clock.Now(), sess.id); !ok {
		redirect(w, "/login")
		return
	}

	if password != repeat {
		d.render(w, r, http.StatusBadRequest, "password", passwordPage{Error: mismatchText})
		return
	}
	if utf8.RuneCountInString(password) < passwordMinLen {
		d.render(w, r, http.StatusBadRequest, "password", passwordPage{Error: passwordShortText})
		return
	}

	if _, err := d.store.AdminHash(); err != nil {
		d.logger.Error("dashboard: cannot read the admin password", "error", err)
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	result := d.lock.VerifyPassword(current)
	switch result.Status {
	case store.UnlockWait:
		d.render(w, r, http.StatusTooManyRequests, "password", passwordPage{Error: tooManyText})
		return
	case store.UnlockWrongPassword:
		d.auditPassword(result.At, "denied")
		d.render(w, r, http.StatusUnauthorized, "password", passwordPage{Error: wrongCurrentText})
		return
	case store.UnlockNoPassword:
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	case store.UnlockUnlocked:
	default:
		d.logger.Error("dashboard: cannot check the current password")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}

	hash, err := hashPassword(password, d.passwordIterations)
	if err != nil {
		d.logger.Error("dashboard: cannot hash the admin password")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	now := d.clock.Now()
	err = d.store.ChangeAdminPassword(hash, current, password, d.passwordIterations, now.Unix(), &store.AuditRow{
		At:      now.Unix(),
		Kind:    "admin",
		Agent:   adminAgent,
		Tool:    setPasswordTool,
		Outcome: "ok",
	})
	if err != nil {
		if errors.Is(err, store.ErrKeyDoesNotMatch) || errors.Is(err, store.ErrKeyDamaged) {
			d.render(w, r, http.StatusConflict, "password", passwordPage{Error: keyRewrapFailedText})
			return
		}
		d.logger.Error("dashboard: cannot store the admin password", "error", err)
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}

	d.auth.removeOthers(sess.id)
	d.render(w, r, http.StatusOK, "password", passwordPage{Notice: passwordChangedText})
}

// auditPassword records one refused current password. A store that cannot take
// the row is logged: the refusal stands regardless.
func (d *Dashboard) auditPassword(at time.Time, outcome string) {
	err := d.store.AuditEvent(store.AuditRow{
		At:      at.Unix(),
		Kind:    "admin",
		Agent:   adminAgent,
		Tool:    setPasswordTool,
		Outcome: outcome,
	})
	if err != nil {
		d.logger.Error("dashboard: cannot write the audit row", "tool", setPasswordTool, "error", err)
	}
}
