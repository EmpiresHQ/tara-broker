package dashboard

// SetPasswordCheck replaces the password check the dashboard uses, so that a
// test can count the checks (or spare itself the seconds of a PBKDF2
// derivation) without touching the production path. Passing nil restores
// CheckPassword.
func (d *Dashboard) SetPasswordCheck(fn func(hash, password string) bool) {
	d.auth.setPasswordCheck(fn)
	if d.localKeys != nil {
		d.localKeys.SetPasswordCheck(fn)
	}
}

// SessionCount reports how many admin sessions the dashboard keeps in memory,
// so that a test can see that an abandoned one is dropped. It takes the same
// mutex the sessions live under.
func (d *Dashboard) SessionCount() int {
	d.auth.mu.Lock()
	defer d.auth.mu.Unlock()
	return len(d.auth.sessions)
}

// FlashCount reports how many pending error codes the dashboard keeps, so that
// a test can see that the ones of sessions which are gone are dropped.
func (d *Dashboard) FlashCount() int {
	d.auth.mu.Lock()
	defer d.auth.mu.Unlock()
	return len(d.flash)
}

// SetAfterHashRead installs a hook the login paths call after reading the
// stored admin hash and before starting the attempt. Passing nil removes it.
func (d *Dashboard) SetAfterHashRead(fn func()) {
	d.auth.setAfterHashRead(fn)
}

// SetAfterTokenCreate installs a hook the creation route calls after the token
// creation transaction commits and before the confirmation summary is read.
// Passing nil removes it.
func (d *Dashboard) SetAfterTokenCreate(fn func()) {
	d.afterTokenCreate = fn
}
