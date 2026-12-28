package rahvastikuregister

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

func openRRCoreAt(t *testing.T, f *rrFake, svc *Service, dir string) (*tara.Core, *store.Store) {
	t.Helper()
	if f == nil || svc == nil || dir == "" {
		t.Fatal("openRRCoreAt needs a fake, the service and a state directory")
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open returned an error: %v", err)
	}
	c, err := tara.New(tara.Options{
		Store:      st,
		Services:   []tara.Service{svc},
		Clock:      f.clock,
		Transport:  f.Transport(),
		TARABase:   fakeRRTARAOrigin,
		GovSSOHost: fakeRRGovSSOHost,
		Policies:   map[string]tara.Policy{svc.Name(): svc.Manifest().Policy},
	})
	if err != nil {
		_ = st.Close()
		t.Fatalf("tara.New returned an error with code %q", tara.CodeOf(err))
	}
	if err := c.Start(); err != nil {
		c.Close()
		_ = st.Close()
		t.Fatalf("Start returned an error with code %q", tara.CodeOf(err))
	}
	if err := c.Enable(svc.Name(), "admin"); err != nil {
		c.Close()
		_ = st.Close()
		t.Fatalf("Enable returned an error with code %q", tara.CodeOf(err))
	}
	return c, st
}

func storedRRRow(t *testing.T, st *store.Store) store.Session {
	t.Helper()
	row, err := st.LoadSession("rahvastikuregister")
	if err != nil {
		t.Fatalf("LoadSession returned an error: %v", err)
	}
	return row
}

func requireRRStoredCookie(t *testing.T, what string, st *store.Store, want string) {
	t.Helper()
	row := storedRRRow(t, st)
	if len(row.Cookies) != 1 {
		t.Fatalf("%s: stored session holds %d cookie(s), want exactly __Host-sessionHandle", what, len(row.Cookies))
	}
	c := row.Cookies[0]
	if c.Name != fakeRRSessionCookie || c.Path != "/" || c.Value != want || !c.Secure || !c.HostOnly {
		t.Fatalf("%s: stored cookie is not the measured host-only Secure __Host-sessionHandle on /", what)
	}
}

func requireRRStoredLanding(t *testing.T, what string, st *store.Store, landing string) {
	t.Helper()
	row := storedRRRow(t, st)
	if row.LandingValue == "" || row.LandingValue != landing {
		t.Fatalf("%s: stored landing value is missing or changed", what)
	}
	if row.LandingOrigin != fakeRROrigin {
		t.Fatalf("%s: stored landing origin is %q, want %q", what, row.LandingOrigin, fakeRROrigin)
	}
}

func rrStatusAt(t *testing.T, broker tara.Broker) tara.Status {
	t.Helper()
	st, err := broker.Status("rahvastikuregister")
	if err != nil {
		t.Fatalf("Status returned an error with code %q", tara.CodeOf(err))
	}
	return st
}

func runUsableAccount(t *testing.T, broker tara.Broker, svc *Service) (any, tara.Actor, error, bool) {
	t.Helper()
	ran := false
	result, subject, err := broker.Run(context.Background(), svc.Name(), "",
		tara.RunHooks{ToolName: "whoami"},
		func(ctx context.Context, op *tara.Op) (any, error) {
			ran = true
			acc, err := svc.usableAccount(ctx, op.Client)
			if err != nil {
				return nil, err
			}
			return acc.Code, nil
		})
	return result, subject, err, ran
}

func TestLoginSessionRenewalAndRestart(t *testing.T) {
	f := newRRFake(t)
	svc := New(Options{Origin: f.origin})
	dir := filepath.Join(t.TempDir(), "state")

	var c *tara.Core
	var st *store.Store
	closeAll := func() {
		if c != nil {
			c.Close()
			c = nil
		}
		if st != nil {
			_ = st.Close()
			st = nil
		}
		f.clock.ClearWaiters()
	}
	t.Cleanup(closeAll)

	c, st = openRRCoreAt(t, f, svc, dir)
	rrLogin(t, f, c, rrOffer(t, c, tara.LoginSmartIDQR))

	loginStatus := rrStatusAt(t, c)
	requireRRIdentity(t, "after login", loginStatus, "SELF")
	if loginStatus.ExpiryBasis != "estimated" {
		t.Fatalf("login expiry basis = %q, want estimated", loginStatus.ExpiryBasis)
	}
	if !loginStatus.ExpiresAt.Equal(loginStatus.RefreshedAt.Add(renewEvery)) {
		t.Fatal("login expiry is not eight minutes from the login time")
	}
	cookie := f.latestCookieValue()
	landing := f.latestLandingValue()
	if cookie == "" || landing == "" {
		t.Fatal("login did not issue the session cookie and landing value")
	}
	requireRRStoredCookie(t, "after login", st, cookie)
	requireRRStoredLanding(t, "after login", st, landing)

	proof := f.requestsTo(f.origin, http.MethodGet, fakeRRAccountPath)
	if len(proof) != 1 {
		t.Fatalf("login made %d account request(s), want 1", len(proof))
	}
	requireRRPortalCookie(t, "the login proof request", proof[0], cookie)
	requireRRPortalHeaders(t, "the login proof request", proof[0], landing)
	landingReqs := f.requestsTo(f.origin, http.MethodGet, fakeRRLandingPath)
	if len(landingReqs) != 1 || landingReqs[0].Query != "TabId="+landing {
		t.Fatal("the login landing did not carry the captured TabId value")
	}

	// A whoami read is an account probe: it does not advance the renewal
	// baseline or push the expiry back.
	requestsBeforeWhoami := len(f.Requests())
	result, _, err, ran := rrRunTool(t, c, svc, "whoami", `{}`)
	if err != nil || !ran {
		t.Fatalf("whoami returned error code %q, ran=%v", tara.CodeOf(err), ran)
	}
	if got, ok := result.(whoamiResult); !ok || got.PersonalCode != testSubjectCode || got.Name != testSubjectName {
		t.Fatal("whoami returned a different identity")
	}
	postWhoami := f.Requests()[requestsBeforeWhoami:]
	if len(postWhoami) != 1 || postWhoami[0].Method != http.MethodGet || postWhoami[0].Path != fakeRRAccountPath {
		t.Fatal("whoami did not make exactly one account request")
	}
	requireRRPortalCookie(t, "the whoami account request", postWhoami[0], cookie)
	requireRRPortalHeaders(t, "the whoami account request", postWhoami[0], landing)
	afterWhoami := rrStatusAt(t, c)
	if !afterWhoami.ExpiresAt.Equal(loginStatus.ExpiresAt) || !afterWhoami.RefreshedAt.Equal(loginStatus.RefreshedAt) {
		t.Fatal("the whoami account probe moved the expiry or renewal baseline")
	}
	if got := f.renewalCount(); got != 0 {
		t.Fatalf("the account probe sent %d renewal(s), want 0", got)
	}

	// The scheduled renewal falls exactly eight minutes after the login.
	due := loginStatus.ExpiresAt
	requireRRPending(t, f.clock, due)
	f.clock.Advance(due.Sub(f.clock.Now()))
	fakeportal.Eventually(t, func() bool {
		return f.renewalCount() == 1
	})
	fakeportal.Eventually(t, func() bool {
		s, err := c.Status("rahvastikuregister")
		return err == nil && s.RefreshedAt.Equal(due) && s.ExpiresAt.Equal(due.Add(renewEvery))
	})
	renewed := rrStatusAt(t, c)
	requireRRIdentity(t, "after the scheduled renewal", renewed, "SELF")
	if renewed.ExpiryBasis != "estimated" || renewed.LastError != "" {
		t.Fatalf("scheduled renewal basis/error = %q/%q, want estimated/none", renewed.ExpiryBasis, renewed.LastError)
	}
	renewReqs := f.requestsTo(f.origin, http.MethodPost, fakeRRRenewPath)
	if len(renewReqs) != 1 {
		t.Fatalf("scheduled renewal made %d renew request(s), want 1", len(renewReqs))
	}
	if !renewReqs[0].At.Equal(due) {
		t.Fatal("the scheduled renewal did not run at the eight minute deadline")
	}
	requireRRPortalCookie(t, "the scheduled renewal", renewReqs[0], cookie)
	requireRRPortalHeaders(t, "the scheduled renewal", renewReqs[0], landing)
	requireRRPending(t, f.clock, renewed.ExpiresAt)

	// Restart at the frozen renewal instant: recovery probes the account,
	// which keeps the saved expiry, then renews at once. The equal expiry is
	// accepted without a retry loop and the next renewal stays scheduled
	// eight minutes later.
	expiryBeforeRestart := renewed.ExpiresAt
	refreshedBeforeRestart := renewed.RefreshedAt
	mark := len(f.Requests())
	renewMark := f.renewalCount()
	closeAll()
	c, st = openRRCoreAt(t, f, svc, dir)
	fakeportal.Eventually(t, func() bool {
		return rrStatusAt(t, c).State == tara.StateConnected &&
			f.renewalCount() == renewMark+1
	})
	requireRRPending(t, f.clock, expiryBeforeRestart)
	recovered := rrStatusAt(t, c)
	requireRRIdentity(t, "after restart", recovered, "")
	if recovered.ExpiryBasis != "estimated" || recovered.LastError != "" {
		t.Fatalf("recovered basis/error = %q/%q, want estimated/none", recovered.ExpiryBasis, recovered.LastError)
	}
	if !recovered.ExpiresAt.Equal(expiryBeforeRestart) || !recovered.RefreshedAt.Equal(refreshedBeforeRestart) {
		t.Fatal("the frozen-clock restart changed the saved expiry or renewal time")
	}
	post := f.Requests()[mark:]
	if len(post) != 2 {
		t.Fatalf("the restart made %d portal request(s), want the account probe and the immediate renewal", len(post))
	}
	if post[0].Origin != f.origin || post[0].Method != http.MethodGet || post[0].Path != fakeRRAccountPath {
		t.Fatal("the restart did not probe /api/account first")
	}
	if post[1].Origin != f.origin || post[1].Method != http.MethodPost || post[1].Path != fakeRRRenewPath {
		t.Fatal("the restart did not renew at once after the account probe")
	}
	if !post[0].At.Equal(f.clock.Now()) || !post[1].At.Equal(f.clock.Now()) {
		t.Fatal("the restart probe or immediate renewal ran at another clock instant")
	}
	for _, rec := range post {
		requireRRPortalCookie(t, "a restart request", rec, cookie)
		requireRRPortalHeaders(t, "a restart request", rec, landing)
	}
	requireRRStoredCookie(t, "after restart", st, cookie)
	requireRRStoredLanding(t, "after restart", st, landing)
	fakeportal.Never(t, func() bool { return f.renewalCount() > renewMark+1 })

	f.clock.Advance(renewEvery)
	fakeportal.Eventually(t, func() bool { return f.renewalCount() == renewMark+2 })
	fakeportal.Eventually(t, func() bool {
		s, err := c.Status("rahvastikuregister")
		return err == nil && s.RefreshedAt.Equal(expiryBeforeRestart) &&
			s.ExpiresAt.Equal(expiryBeforeRestart.Add(renewEvery))
	})
	if got := f.renewalCount(); got != renewMark+2 {
		t.Fatalf("the next eight minute renewal made %d renewals in total, want %d", got, renewMark+2)
	}
}

func TestRestartJustBeforeRenewal(t *testing.T) {
	f := newRRFake(t)
	svc := New(Options{Origin: f.origin})
	dir := filepath.Join(t.TempDir(), "state")
	c, st := openRRCoreAt(t, f, svc, dir)
	var closeAll = func() {
		if c != nil {
			c.Close()
			c = nil
		}
		if st != nil {
			_ = st.Close()
			st = nil
		}
		f.clock.ClearWaiters()
	}
	t.Cleanup(closeAll)

	rrLogin(t, f, c, rrOffer(t, c, tara.LoginSmartIDQR))
	loginStatus := rrStatusAt(t, c)
	due := loginStatus.ExpiresAt
	requireRRPending(t, f.clock, due)
	f.clock.Advance(due.Sub(f.clock.Now()) - time.Second)
	justBefore := f.clock.Now()
	if justBefore.Before(due) == false {
		t.Fatal("the fixture is not just before the eight minute deadline")
	}

	mark := len(f.Requests())
	closeAll()
	c, st = openRRCoreAt(t, f, svc, dir)
	fakeportal.Eventually(t, func() bool {
		return rrStatusAt(t, c).State == tara.StateConnected &&
			f.renewalCount() == 1 && rrStatusAt(t, c).RefreshedAt.Equal(justBefore)
	})
	requireRRPending(t, f.clock, justBefore.Add(renewEvery))
	recovered := rrStatusAt(t, c)
	if !recovered.RefreshedAt.Equal(justBefore) || !recovered.ExpiresAt.Equal(justBefore.Add(renewEvery)) {
		t.Fatal("the just-before-renewal restart did not renew from the restart instant")
	}
	if recovered.LastError != "" {
		t.Fatalf("the just-before-renewal restart left error %q", recovered.LastError)
	}
	post := f.Requests()[mark:]
	if len(post) != 2 || post[0].Path != fakeRRAccountPath || post[1].Path != fakeRRRenewPath {
		t.Fatal("the just-before-renewal restart did not probe and then renew once")
	}
	// The account probe alone must not have moved the stored deadline; the
	// immediate renewal moved it only after its success.
	if got := f.renewalCount(); got != 1 {
		t.Fatalf("the just-before-renewal restart made %d renewal(s), want 1", got)
	}
}

func TestRepeatedRestartsKeepOneScheduledRenewal(t *testing.T) {
	f := newRRFake(t)
	svc := New(Options{Origin: f.origin})
	dir := filepath.Join(t.TempDir(), "state")
	c, st := openRRCoreAt(t, f, svc, dir)
	var closeAll = func() {
		if c != nil {
			c.Close()
			c = nil
		}
		if st != nil {
			_ = st.Close()
			st = nil
		}
		f.clock.ClearWaiters()
	}
	t.Cleanup(closeAll)

	rrLogin(t, f, c, rrOffer(t, c, tara.LoginSmartIDQR))
	loginStatus := rrStatusAt(t, c)
	expiry := loginStatus.ExpiresAt
	refreshed := loginStatus.RefreshedAt
	for i := 1; i <= 3; i++ {
		mark := len(f.Requests())
		renewMark := f.renewalCount()
		closeAll()
		c, st = openRRCoreAt(t, f, svc, dir)
		fakeportal.Eventually(t, func() bool {
			return rrStatusAt(t, c).State == tara.StateConnected &&
				f.renewalCount() == renewMark+1
		})
		requireRRPending(t, f.clock, expiry)
		status := rrStatusAt(t, c)
		if !status.ExpiresAt.Equal(expiry) || !status.RefreshedAt.Equal(refreshed) {
			t.Fatalf("restart %d moved the frozen expiry or renewal time", i)
		}
		if status.LastError != "" {
			t.Fatalf("restart %d left error %q", i, status.LastError)
		}
		post := f.Requests()[mark:]
		if len(post) != 2 || post[0].Path != fakeRRAccountPath || post[1].Path != fakeRRRenewPath {
			t.Fatalf("restart %d did not make exactly the account probe and one immediate renewal", i)
		}
		fakeportal.Never(t, func() bool { return f.renewalCount() > renewMark+1 })
	}
	closeAll()
	// Reopen once more and let the single scheduled renewal fire at the
	// unchanged deadline.
	mark := len(f.Requests())
	renewMark := f.renewalCount()
	c, st = openRRCoreAt(t, f, svc, dir)
	fakeportal.Eventually(t, func() bool {
		return rrStatusAt(t, c).State == tara.StateConnected &&
			f.renewalCount() == renewMark+1
	})
	requireRRPending(t, f.clock, expiry)
	f.clock.Advance(renewEvery)
	fakeportal.Eventually(t, func() bool { return f.renewalCount() == renewMark+2 })
	status := rrStatusAt(t, c)
	if !status.RefreshedAt.Equal(expiry) || !status.ExpiresAt.Equal(expiry.Add(renewEvery)) {
		t.Fatal("the single scheduled renewal after repeated restarts did not advance from the deadline")
	}
	if got := len(f.Requests()); got != mark+3 {
		t.Fatalf("the final restart and scheduled renewal made %d request(s), want 3", got-mark)
	}
}

func TestFalseAndMalformedRenewalReplies(t *testing.T) {
	t.Run("false ends the session without retry", func(t *testing.T) {
		f := newRRFake(t)
		svc := New(Options{Origin: f.origin})
		dir := filepath.Join(t.TempDir(), "state")
		c, st := openRRCoreAt(t, f, svc, dir)
		t.Cleanup(func() { c.Close(); _ = st.Close() })
		rrLogin(t, f, c, rrOffer(t, c, tara.LoginSmartIDQR))
		loginStatus := rrStatusAt(t, c)
		f.SetRenewMode(t, "false")
		requireRRPending(t, f.clock, loginStatus.ExpiresAt)
		f.clock.Advance(loginStatus.ExpiresAt.Sub(f.clock.Now()))
		fakeportal.Eventually(t, func() bool {
			return rrStatusAt(t, c).State == tara.StateNotConnected
		})
		status := rrStatusAt(t, c)
		if status.Reason != "expired" {
			t.Fatalf("false renewal left reason %q, want expired", status.Reason)
		}
		if got := f.renewalCount(); got != 1 {
			t.Fatalf("false renewal sent %d renewal request(s), want 1", got)
		}
		if _, err := st.LoadSession("rahvastikuregister"); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("false renewal kept the stored session")
		}
		fakeportal.Never(t, func() bool { return f.renewalCount() > 1 })
	})

	t.Run("malformed before the deadline keeps the bound and recovers", func(t *testing.T) {
		f := newRRFake(t)
		svc := New(Options{Origin: f.origin})
		dir := filepath.Join(t.TempDir(), "state")
		var c *tara.Core
		var st *store.Store
		closeAll := func() {
			if c != nil {
				c.Close()
				c = nil
			}
			if st != nil {
				_ = st.Close()
				st = nil
			}
			f.clock.ClearWaiters()
		}
		t.Cleanup(closeAll)
		c, st = openRRCoreAt(t, f, svc, dir)
		rrLogin(t, f, c, rrOffer(t, c, tara.LoginSmartIDQR))
		loginStatus := rrStatusAt(t, c)
		expiry := loginStatus.ExpiresAt
		refreshed := loginStatus.RefreshedAt
		f.clock.Advance(3 * time.Minute)
		restartAt := f.clock.Now()
		f.SetRenewMode(t, "malformed")
		closeAll()
		mark := len(f.Requests())
		c, st = openRRCoreAt(t, f, svc, dir)
		fakeportal.Eventually(t, func() bool {
			s, err := c.Status("rahvastikuregister")
			return err == nil && s.State == tara.StateConnected && s.LastError == tara.CodeUpstream
		})
		status := rrStatusAt(t, c)
		if !status.ExpiresAt.Equal(expiry) || !status.RefreshedAt.Equal(refreshed) {
			t.Fatal("a malformed renewal moved the saved expiry or renewal baseline")
		}
		if got := f.renewalCount(); got != 1 {
			t.Fatalf("malformed renewal sent %d renewal request(s), want 1", got)
		}
		retryAt := restartAt.Add(tara.RetryMin)
		fakeportal.Eventually(t, func() bool { return f.clock.HasWaiter(retryAt) })
		// The malformed answer did not end the session before its bound.
		if status.State != tara.StateConnected {
			t.Fatalf("malformed renewal before the deadline left state %q", status.State)
		}
		// The confirming account probe did not count as a renewal.
		post := f.Requests()[mark:]
		if len(post) != 3 {
			t.Fatalf("malformed restart made %d requests, want account, malformed renewal and confirm account", len(post))
		}
		if post[0].Path != fakeRRAccountPath || post[1].Path != fakeRRRenewPath || post[2].Path != fakeRRAccountPath {
			t.Fatal("malformed restart made requests other than account/renew/account")
		}
		f.SetRenewMode(t, "true")
		f.clock.Advance(tara.RetryMin)
		fakeportal.Eventually(t, func() bool {
			s, err := c.Status("rahvastikuregister")
			return err == nil && s.LastError == "" && s.RefreshedAt.Equal(retryAt)
		})
		recovered := rrStatusAt(t, c)
		if !recovered.ExpiresAt.Equal(retryAt.Add(renewEvery)) {
			t.Fatal("the successful retry did not set the expiry eight minutes from the retry")
		}
	})

	t.Run("malformed at the deadline expires", func(t *testing.T) {
		f := newRRFake(t)
		svc := New(Options{Origin: f.origin})
		dir := filepath.Join(t.TempDir(), "state")
		c, st := openRRCoreAt(t, f, svc, dir)
		t.Cleanup(func() { c.Close(); _ = st.Close() })
		rrLogin(t, f, c, rrOffer(t, c, tara.LoginSmartIDQR))
		loginStatus := rrStatusAt(t, c)
		f.SetRenewMode(t, "malformed")
		requireRRPending(t, f.clock, loginStatus.ExpiresAt)
		f.clock.Advance(loginStatus.ExpiresAt.Sub(f.clock.Now()))
		fakeportal.Eventually(t, func() bool {
			return rrStatusAt(t, c).State == tara.StateNotConnected
		})
		status := rrStatusAt(t, c)
		if status.Reason != "expired" {
			t.Fatalf("malformed renewal at the deadline left reason %q, want expired", status.Reason)
		}
		if got := f.renewalCount(); got != 1 {
			t.Fatalf("malformed deadline renewal sent %d renewal request(s), want 1", got)
		}
	})
}

func TestDataCheckRoleAcrossRestartAndSessionReplacement(t *testing.T) {
	f := newRRFake(t)
	svc := New(Options{Origin: f.origin})
	dir := filepath.Join(t.TempDir(), "state")
	var c *tara.Core
	var st *store.Store
	closeAll := func() {
		if c != nil {
			c.Close()
			c = nil
		}
		if st != nil {
			_ = st.Close()
			st = nil
		}
		f.clock.ClearWaiters()
	}
	t.Cleanup(closeAll)

	f.SetRole(t, fakeRRRoleCheck)
	c, st = openRRCoreAt(t, f, svc, dir)
	rrLogin(t, f, c, rrOffer(t, c, tara.LoginSmartIDQR))
	loginStatus := rrStatusAt(t, c)
	requireRRIdentity(t, "restricted login", loginStatus, "SELF")

	// whoami still works with the data-check role.
	result, _, err, ran := rrRunTool(t, c, svc, "whoami", `{}`)
	if err != nil || !ran {
		t.Fatalf("restricted whoami returned error code %q, ran=%v", tara.CodeOf(err), ran)
	}
	if got, ok := result.(whoamiResult); !ok || got.PersonalCode != testSubjectCode {
		t.Fatal("restricted whoami returned a different identity")
	}

	assertRestrictedHelper := func(what string) {
		t.Helper()
		mark := len(f.Requests())
		renewMark := f.renewalCount()
		result, subject, err, ran := runUsableAccount(t, c, svc)
		if err == nil {
			t.Fatalf("%s: the shared account check accepted a data-check role", what)
		}
		if tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("%s: the data-check refusal gave code %q, want bad_request", what, tara.CodeOf(err))
		}
		if err.Error() != errDataCheckRequired.Error() {
			t.Fatalf("%s: the data-check refusal did not give the fixed message", what)
		}
		if result != nil || !ran || subject.ID != testSubjectCode {
			t.Fatalf("%s: the refusal returned a result or lost the verified subject", what)
		}
		post := f.Requests()[mark:]
		if len(post) != 1 {
			t.Fatalf("%s: the restricted helper made %d portal request(s), want only the account check", what, len(post))
		}
		if post[0].Origin != f.origin || post[0].Method != http.MethodGet || post[0].Path != fakeRRAccountPath {
			t.Fatalf("%s: the restricted helper read a protected route", what)
		}
		if f.renewalCount() != renewMark {
			t.Fatalf("%s: the restricted helper triggered a renewal", what)
		}
		requireRRPortalCookie(t, what, post[0], f.latestCookieValue())
		requireRRPortalHeaders(t, what, post[0], f.latestLandingValue())
	}

	assertRestrictedHelper("restricted before restart")

	// Restart keeps the restricted role; recovery probes and renews once, and
	// the helper still makes no protected read.
	closeAll()
	renewMark := f.renewalCount()
	c, st = openRRCoreAt(t, f, svc, dir)
	fakeportal.Eventually(t, func() bool {
		return rrStatusAt(t, c).State == tara.StateConnected &&
			f.renewalCount() == renewMark+1
	})
	requireRRPending(t, f.clock, loginStatus.ExpiresAt)
	assertRestrictedHelper("restricted after restart")

	// A session replacement with a normal role is read freshly: the helper
	// reads the new account and does not remember the old restricted role.
	f.SetAccountMode(t, "unauthorized")
	if _, _, err, _ := rrRunTool(t, c, svc, "whoami", `{}`); err == nil {
		t.Fatal("whoami accepted an unauthorized account")
	}
	fakeportal.Eventually(t, func() bool {
		return rrStatusAt(t, c).State == tara.StateNotConnected
	})
	f.SetAccountMode(t, "ok")
	f.SetRole(t, fakeRRRoleUser)
	rrLogin(t, f, c, rrOffer(t, c, tara.LoginSmartIDQR))
	normal := rrStatusAt(t, c)
	requireRRIdentity(t, "normal replacement login", normal, "SELF")
	f.clock.ClearWaiters()

	mark := len(f.Requests())
	renewMark = f.renewalCount()
	result, subject, err, ran := runUsableAccount(t, c, svc)
	if err != nil || !ran {
		t.Fatalf("the shared account check on a normal session returned error code %q, ran=%v", tara.CodeOf(err), ran)
	}
	if subject.ID != testSubjectCode || result != testSubjectCode {
		t.Fatal("the normal session helper returned a different identity")
	}
	post := f.Requests()[mark:]
	if len(post) != 1 || post[0].Path != fakeRRAccountPath {
		t.Fatal("the normal session helper did not make exactly one account read")
	}
	if f.renewalCount() != renewMark {
		t.Fatal("the normal session helper triggered a renewal")
	}
}
