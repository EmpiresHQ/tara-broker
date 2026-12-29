package tara

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// snapshotCookieDiff names the cookie fields where got differs from want. It
// never prints cookie values.
func snapshotCookieDiff(got, want []store.Cookie) []string {
	if len(got) != len(want) {
		return []string{"cookie count"}
	}
	var diff []string
	for i := range want {
		add := func(name string, differs bool) {
			if differs {
				diff = append(diff, name)
			}
		}
		add("cookie name", got[i].Name != want[i].Name)
		add("cookie value", got[i].Value != want[i].Value)
		add("cookie domain", got[i].Domain != want[i].Domain)
		add("cookie host-only", got[i].HostOnly != want[i].HostOnly)
		add("cookie path", got[i].Path != want[i].Path)
		add("cookie secure", got[i].Secure != want[i].Secure)
		add("cookie http-only", got[i].HTTPOnly != want[i].HTTPOnly)
		add("cookie expiry", got[i].Expires != want[i].Expires)
	}
	return diff
}

// TestDirtyRetry checks that a failed snapshot keeps every dirty flag, blocks
// tool operations with a storage failure, changes nothing partially in the
// store, and never inserts a new row for a deleted session.
func TestDirtyRetry(t *testing.T) {
	t.Run("failed snapshot blocks tools and changes nothing", func(t *testing.T) {
		p := fakeportal.New(t)
		rs := openRecoveryStore(t)
		// Block only a statement that sets the unsettled column, so that a
		// non-atomic implementation would already have saved the new cookie
		// and expiry before the unsettled write failed.
		rs.rawSQL(t, `CREATE TRIGGER block_unsettled BEFORE UPDATE ON sessions
			WHEN NEW.unsettled_since IS NOT NULL
			BEGIN SELECT RAISE(ABORT, 'blocked'); END`)
		c := newTestCore(t, rs.Store, p, newTestService(p))
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service returned an error")
		}
		connectSession(t, c, p)

		before, err := rs.Store.LoadSession(runService)
		if err != nil {
			t.Fatalf("LoadSession before the failed write returned an error")
		}
		portalURL, err := url.Parse(p.URL)
		if err != nil {
			t.Fatalf("parsing the portal URL returned an error")
		}

		s := testSvc(t, c)
		now := p.Clock.Now()
		s.mu.Lock()
		sess := s.sess
		if sess == nil {
			s.mu.Unlock()
			t.Fatal("the connected service has no live session")
		}
		sess.jar.SetCookies(portalURL, []*http.Cookie{{
			Name: "__Host-SESSION", Value: "rotated-session-value", Path: "/", Secure: true,
		}})
		sess.setExpiry(now.Add(30*time.Minute), now)
		sess.refreshedAt = now.Add(10 * time.Second)
		sess.unsettledSince = now.Add(20 * time.Second)
		s.cookiesDirty = true
		s.expiryDirty = true
		s.unsettledDirty = true
		s.mu.Unlock()

		var ran atomic.Bool
		result, subject, err := c.Run(context.Background(), runService, "", RunHooks{},
			func(context.Context, *Op) (any, error) {
				ran.Store(true)
				return "ok", nil
			})
		if CodeOf(err) != CodeStorage {
			t.Fatalf("an operation with an unsaved snapshot gave code %q, want %q", CodeOf(err), CodeStorage)
		}
		if err == nil || err.Error() != "storage_failed: could not save state" {
			t.Fatalf("the blocked operation returned %v, want the storage failure", err)
		}
		if ran.Load() {
			t.Fatal("the handler ran although the session snapshot could not be saved")
		}
		if result != nil || subject != (Actor{}) {
			t.Fatal("the blocked operation returned a result or subject")
		}

		s.mu.Lock()
		cookiesDirty, expiryDirty, unsettledDirty := s.cookiesDirty, s.expiryDirty, s.unsettledDirty
		jarDirty := sess.jar.Dirty()
		retryAt := s.persistRetryAt
		s.mu.Unlock()
		if !expiryDirty || !unsettledDirty || !(cookiesDirty || jarDirty) {
			t.Fatal("a failed snapshot did not retain every dirty flag")
		}
		if want := now.Add(RetryMin); !retryAt.Equal(want) {
			t.Fatalf("the retry of the failed snapshot is at %v, want %v", retryAt, want)
		}

		after, err := rs.Store.LoadSession(runService)
		if err != nil {
			t.Fatalf("LoadSession after the failed write returned an error")
		}
		if diff := snapshotCookieDiff(after.Cookies, before.Cookies); len(diff) > 0 {
			t.Fatalf("a failed snapshot still changed the stored %s", strings.Join(diff, ", "))
		}
		if after.ExpiresAt != before.ExpiresAt || after.RefreshedAt != before.RefreshedAt ||
			after.UnsettledSince != before.UnsettledSince {
			t.Fatal("a failed snapshot still changed the stored timing fields")
		}
		if after.CreatedAt != before.CreatedAt || after.Binding != before.Binding || after.AuthAt != before.AuthAt {
			t.Fatal("a failed snapshot still changed the stored creation, binding or anchor")
		}
	})

	t.Run("cannot resurrect a deleted row", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		c := newTestCore(t, st, p, newTestService(p))
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service returned an error")
		}
		connectSession(t, c, p)
		if err := st.DeleteSession(runService); err != nil {
			t.Fatalf("deleting the stored session returned an error")
		}

		s := testSvc(t, c)
		now := p.Clock.Now()
		s.mu.Lock()
		sess := s.sess
		if sess == nil {
			s.mu.Unlock()
			t.Fatal("the connected service has no live session")
		}
		sess.setExpiry(now.Add(30*time.Minute), now)
		s.expiryDirty = true
		s.mu.Unlock()

		var ran atomic.Bool
		_, _, err := c.Run(context.Background(), runService, "", RunHooks{},
			func(context.Context, *Op) (any, error) {
				ran.Store(true)
				return "ok", nil
			})
		if CodeOf(err) != CodeStorage {
			t.Fatalf("an operation on a deleted session row gave code %q, want %q", CodeOf(err), CodeStorage)
		}
		if ran.Load() {
			t.Fatal("the handler ran although the session row was gone")
		}
		if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a failed snapshot resurrected the deleted session row (LoadSession error: %v)", err)
		}
		s.mu.Lock()
		dirty, retryAt := s.expiryDirty, s.persistRetryAt
		s.mu.Unlock()
		if !dirty {
			t.Fatal("a failed write to a deleted row cleared the dirty flag")
		}
		if retryAt.IsZero() {
			t.Fatal("a failed write to a deleted row has no bounded retry time")
		}
	})
}

// TestPersistRetryGate checks that a dirty session is not written again before
// its scheduled retry, that a queued operation does not move that retry
// deadline, and that the operation gets a storage failure while the snapshot
// remains unsaved.
func TestPersistRetryGate(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	c := newTestCore(t, st, p, newTestService(p))
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service returned an error")
	}
	connectSession(t, c, p)
	before, err := st.LoadSession(runService)
	if err != nil {
		t.Fatalf("LoadSession before the test returned an error")
	}
	if err := st.DeleteSession(runService); err != nil {
		t.Fatalf("deleting the stored session returned an error")
	}

	s := testSvc(t, c)
	now := p.Clock.Now()
	s.mu.Lock()
	sess := s.sess
	if sess == nil {
		s.mu.Unlock()
		t.Fatal("the connected service has no live session")
	}
	sess.setExpiry(now.Add(30*time.Minute), now)
	s.expiryDirty = true
	s.mu.Unlock()

	var ran atomic.Bool
	handler := func(context.Context, *Op) (any, error) {
		ran.Store(true)
		return "ok", nil
	}
	_, _, err = c.Run(context.Background(), runService, "", RunHooks{}, handler)
	if CodeOf(err) != CodeStorage {
		t.Fatalf("the first failed snapshot gave code %q, want %q", CodeOf(err), CodeStorage)
	}
	if ran.Load() {
		t.Fatal("the handler ran while the first snapshot was unsaved")
	}
	s.mu.Lock()
	firstRetry := s.persistRetryAt
	s.mu.Unlock()
	if want := now.Add(RetryMin); !firstRetry.Equal(want) {
		t.Fatalf("the first retry is scheduled at %v, want %v", firstRetry, want)
	}

	// One second before the retry deadline the clock stays frozen and a queued
	// operation must not retry the write or postpone the deadline.
	p.Clock.Advance(RetryMin - time.Second)
	ran.Store(false)
	_, _, err = c.Run(context.Background(), runService, "", RunHooks{}, handler)
	if CodeOf(err) != CodeStorage {
		t.Fatalf("an operation before the retry deadline gave code %q, want %q", CodeOf(err), CodeStorage)
	}
	if ran.Load() {
		t.Fatal("the handler ran before the snapshot retry was due")
	}
	s.mu.Lock()
	secondRetry, dirty := s.persistRetryAt, s.expiryDirty
	s.mu.Unlock()
	if !secondRetry.Equal(firstRetry) {
		t.Fatalf("a queued operation before RetryMin moved the retry deadline to %v, want %v", secondRetry, firstRetry)
	}
	if !dirty {
		t.Fatal("an operation before the retry cleared the dirty snapshot")
	}

	// Put the row back and let the scheduled retry succeed; only then may the
	// operation run again.
	if err := st.SaveLogin(store.Principal{ID: testPrincipalID, Name: runPrincipalName}, before); err != nil {
		t.Fatalf("restoring the session row returned an error: %v", err)
	}
	p.Clock.Advance(time.Second)
	ran.Store(false)
	result, _, err := c.Run(context.Background(), runService, "", RunHooks{}, handler)
	if err != nil {
		t.Fatalf("an operation at the retry deadline returned code %q, want none", CodeOf(err))
	}
	if !ran.Load() || result != "ok" {
		t.Fatal("the operation at the retry deadline did not run after the snapshot retry succeeded")
	}
	stored, err := st.LoadSession(runService)
	if err != nil {
		t.Fatalf("LoadSession after the successful retry returned an error")
	}
	if stored.ExpiresAt != now.Add(30*time.Minute).Unix() {
		t.Fatalf("the retried snapshot stored expiry %d, want %d", stored.ExpiresAt, now.Add(30*time.Minute).Unix())
	}
}

// TestDiscoveryBlockedWhileDirty checks that a failed recovery snapshot blocks
// discovery against unsaved session state under a frozen clock, while the
// session's expiry still runs and ends the session when its time comes.
func TestDiscoveryBlockedWhileDirty(t *testing.T) {
	p := fakeportal.New(t)
	now := p.Clock.Now()
	rs := openRecoveryStore(t)
	recoverySession(t, rs.Store, p, now.Add(time.Hour), time.Time{})
	rs.rawSQL(t, `CREATE TRIGGER block_sessions BEFORE UPDATE ON sessions
		BEGIN SELECT RAISE(ABORT, 'blocked'); END`)
	p.ResetRequests()

	c := newTestCore(t, rs.Store, p, newTestService(p))
	s := testSvc(t, c)
	fakeportal.Eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.state == StateConnected && s.dirtyLocked() && !s.persistRetryAt.IsZero()
	})

	// With the clock frozen, the worker must not send discovery or any other
	// portal request while the recovered snapshot is unsaved.
	fakeportal.Never(t, func() bool {
		for _, rec := range p.Requests() {
			if rec.Path == "/api/auth/representatives" ||
				(rec.Method == http.MethodGet && rec.Path == "/api/auth/current-user") {
				return true
			}
		}
		return false
	})

	// Expiry still wins over the pending persistence retry.
	s.mu.Lock()
	sess := s.sess
	if sess == nil {
		s.mu.Unlock()
		t.Fatal("the recovered service lost its session")
	}
	sess.expiresAt = now.Add(time.Minute)
	sess.nextRefreshAt = now.Add(time.Hour)
	s.mu.Unlock()
	s.signal()
	// The worker may arm its timer only after the clock moved, so keep moving it.
	p.Clock.AdvanceUntil(t, time.Minute+time.Second, func() bool { return stateOf(s) == StateNotConnected })
}

// TestSwitchUnsettledPersistence checks the durable pre-switch marker: the
// unsettled snapshot is stored before the switch request leaves, a failed write
// refuses the switch without sending it, and a confirmed outcome restores the
// prior flag.
func TestSwitchUnsettledPersistence(t *testing.T) {
	t.Run("stored before dispatch and restored after confirmation", func(t *testing.T) {
		f := newIdentityTest(t)
		release := f.p.Hold(http.MethodPut, "/api/auth/current-user")
		defer release()
		done := make(chan identityRun, 1)
		go func() { done <- runAsIdentity(t, f, identityChildA, false) }()
		f.p.WaitRequest(t, http.MethodPut, "/api/auth/current-user")

		if !unsettledOf(t, f) {
			t.Fatal("the session was not flagged in memory while the switch was in flight")
		}
		if got := storedUnsettled(t, f); got == 0 {
			t.Fatal("the unsettled snapshot was not stored before the switch request was dispatched")
		}

		release()
		var run identityRun
		select {
		case run = <-done:
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("the switch did not return within the real-time wait limit after release")
		}
		if run.err != nil {
			t.Fatalf("the confirmed switch returned code %q, want none", CodeOf(run.err))
		}
		if !run.fnRan {
			t.Fatal("the handler did not run after the confirmed switch")
		}
		if unsettledOf(t, f) {
			t.Fatal("the session stayed flagged in memory after the confirmed switch")
		}
		if got := storedUnsettled(t, f); got != 0 {
			t.Fatalf("the stored unsettled flag is %d after the confirmed switch, want 0", got)
		}
	})

	t.Run("refused when the marker cannot be stored", func(t *testing.T) {
		p := fakeportal.New(t)
		now := p.Clock.Now()
		rs := openRecoveryStore(t)
		rs.rawSQL(t, `CREATE TRIGGER block_sessions BEFORE UPDATE ON sessions
			BEGIN SELECT RAISE(ABORT, 'blocked'); END`)
		c := newTestCore(t, rs.Store, p, newTestService(p))
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service returned an error")
		}
		connectSession(t, c, p)
		seedIdentityCache(t, rs.Store, p)
		f := &execTest{c: c, p: p, st: rs.Store, s: testSvc(t, c), now: now}
		f.p.ResetRequests()

		run := runAsIdentity(t, f, identityChildA, false)
		if CodeOf(run.err) != CodeStorage {
			t.Fatalf("a switch whose unsettled marker could not be stored gave code %q, want %q", CodeOf(run.err), CodeStorage)
		}
		if run.fnRan {
			t.Fatal("the handler ran although the pre-switch marker could not be stored")
		}
		for _, rec := range f.p.Requests() {
			if rec.Method == http.MethodPut && rec.Path == "/api/auth/current-user" {
				t.Fatal("the switch request was sent although its unsettled marker could not be stored")
			}
		}
	})

	t.Run("refused when the restored flag cannot be stored", func(t *testing.T) {
		p := fakeportal.New(t)
		now := p.Clock.Now()
		rs := openRecoveryStore(t)
		rs.rawSQL(t, `CREATE TRIGGER block_restore BEFORE UPDATE ON sessions
			WHEN NEW.unsettled_since IS NULL
			BEGIN SELECT RAISE(ABORT, 'blocked'); END`)
		c := newTestCore(t, rs.Store, p, newTestService(p))
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service returned an error")
		}
		connectSession(t, c, p)
		seedIdentityCache(t, rs.Store, p)
		f := &execTest{c: c, p: p, st: rs.Store, s: testSvc(t, c), now: now}
		f.p.ResetRequests()

		run := runAsIdentity(t, f, identityChildA, false)
		if CodeOf(run.err) != CodeStorage {
			t.Fatalf("a successful switch whose restored flag could not be stored gave code %q, want %q", CodeOf(run.err), CodeStorage)
		}
		if run.fnRan {
			t.Fatal("the handler ran while the restored unsettled snapshot was dirty and pending retry")
		}
	})

	t.Run("restores a prior flag value", func(t *testing.T) {
		f := newIdentityTest(t)
		sess, gen := identitySession(t, f)
		prior := f.p.Clock.Now().Add(-time.Minute)
		f.s.mu.Lock()
		sess.unsettledSince = prior
		f.s.mu.Unlock()

		if _, err := f.c.ensureSubject(context.Background(), f.s, sess, gen, wantPrincipal, identityChildA); err != nil {
			t.Fatalf("the confirmed switch returned code %q, want none", CodeOf(err))
		}
		f.s.mu.Lock()
		got := sess.unsettledSince
		f.s.mu.Unlock()
		if !got.Equal(prior) {
			t.Fatalf("the session's prior unsettled time changed from %v to %v after a confirmed switch", prior, got)
		}
		row, err := f.st.LoadSession(runService)
		if err != nil {
			t.Fatalf("LoadSession returned an error: %v", err)
		}
		if row.UnsettledSince != prior.Unix() {
			t.Fatalf("the stored prior unsettled time is %d, want %d", row.UnsettledSince, prior.Unix())
		}
	})
}
