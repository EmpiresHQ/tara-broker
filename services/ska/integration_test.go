package ska

import (
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// TestPortalLifecycle runs the SKA portal on the shared offline lifecycle
// harness: the GovSSO/TARA chain and the portal on their exact origins, the
// single SESSION cookie, Renew maintenance through userActive=true, restart
// and disable.
func TestPortalLifecycle(t *testing.T) {
	taratest.CheckPortal(t, skaPortalCase)
}

func skaPortalCase(t *testing.T) taratest.PortalCase {
	t.Helper()
	f := newSkaFake(t)
	svc := New(Options{Origin: f.origin})

	var (
		initialSession string
		initialCSRF    string
		loginStatus    tara.Status
		firstRenewalAt time.Time
	)
	return taratest.PortalCase{
		Plugin: svc,
		Options: tara.Options{
			Clock:      f.clock,
			Transport:  f.Transport(),
			TARABase:   fakeSKATARAOrigin,
			GovSSOHost: fakeSKAGovSSOHost,
		},
		Login: func(t *testing.T, broker tara.Broker, offer authn.Offer) {
			t.Helper()
			skaLogin(t, f, broker, offer)
			initialSession = f.latestSessionValue()
			if initialSession == "" {
				t.Fatal("the login did not issue the declared SESSION cookie")
			}
			initialCSRF = f.latestCSRFValue()
			if initialCSRF == "" {
				t.Fatal("the login did not issue the optional XSRF-TOKEN cookie")
			}
		},
		Call: func(t *testing.T, broker tara.Broker) {
			t.Helper()
			_, _, _, _ = skaRunTool(t, broker, svc, "whoami", `{}`)
		},
		Advance: func(t *testing.T, d time.Duration) {
			t.Helper()
			if d < 0 {
				t.Fatal("the lifecycle advanced the injected clock backwards")
			}
			f.clock.Advance(d)
		},
		Check: func(t *testing.T, label string, broker tara.Broker) {
			t.Helper()
			requireSKAOnlyOrigins(t, f, f.Requests())
			switch label {
			case "login":
				st := skaStatusNow(t, broker, label)
				requireSKAIdentity(t, label, st, "SELF")
				if st.ExpiryBasis != "reported" {
					t.Fatalf("the login expiry basis is %q, want reported", st.ExpiryBasis)
				}
				if !st.ExpiresAt.Equal(st.RefreshedAt.Add(fakeSKASessionTTL)) {
					t.Fatal("the login expiry is not the reported ten minute sessionExpiry")
				}
				loginStatus = st
				proof := f.requestsToQuery(f.origin, http.MethodGet, fakeSKAUserinfoPath, "")
				if len(proof) != 1 {
					t.Fatalf("login made %d plain userinfo request(s), want 1", len(proof))
				}
				requireSKASessionCookies(t, "the login proof request", proof[0], initialSession, initialCSRF)
				if got := f.countOriginMethodPath(f.origin, http.MethodGet, fakeSKALoginStartPath); got != 1 {
					t.Fatalf("the login chain requested the portal start %d time(s), want 1", got)
				}
				if got := f.countOriginMethodPath(fakeSKAGovSSOOrigin, http.MethodGet, "/oauth2/auth"); got != 1 {
					t.Fatalf("the login chain reached GovSSO %d time(s), want 1", got)
				}
				if got := f.countOriginMethodPath(fakeSKATARAOrigin, http.MethodGet, "/auth/init"); got != 1 {
					t.Fatalf("the login chain landed on TARA %d time(s), want 1", got)
				}
				if got := f.countOriginMethodPath(f.origin, http.MethodGet, fakeSKAAuthenticatePath); got != 1 {
					t.Fatalf("the login chain returned to the portal %d time(s), want 1", got)
				}

			case "call":
				st := skaStatusNow(t, broker, label)
				requireSKAIdentity(t, label, st, "SELF")
				if !st.ExpiresAt.Equal(loginStatus.ExpiresAt) {
					t.Fatal("the verified call changed the reported session expiry")
				}
				result, subject, err, ran := skaRunTool(t, broker, svc, "whoami", `{}`)
				if err != nil {
					t.Fatalf("whoami returned an error with code %q", tara.CodeOf(err))
				}
				if !ran {
					t.Fatal("whoami succeeded without running its handler")
				}
				if subject.ID != testSubjectCode {
					t.Fatal("whoami acted as a different subject")
				}
				got, ok := result.(whoamiResult)
				if !ok {
					t.Fatal("whoami did not return its fixed result type")
				}
				if got.PersonalCode != testSubjectCode || got.Name != testSubjectName {
					t.Fatal("whoami returned a different identity")
				}
				userinfos := f.requestsToQuery(f.origin, http.MethodGet, fakeSKAUserinfoPath, "")
				if len(userinfos) < 2 {
					t.Fatal("the call made no plain userinfo request")
				}
				requireSKASessionCookies(t, "the call request", userinfos[len(userinfos)-1], initialSession, initialCSRF)

			case "recovery":
				st := skaStatusNow(t, broker, label)
				requireSKAIdentity(t, label, st, "")
				if st.ExpiryBasis != "reported" {
					t.Fatalf("the recovered expiry basis is %q, want reported", st.ExpiryBasis)
				}
				extended := f.requestsToQuery(f.origin, http.MethodGet, fakeSKAUserinfoPath, "userActive=true")
				if len(extended) != 1 {
					t.Fatalf("the Renew maintenance sent %d extend request(s), want 1", len(extended))
				}
				firstRenewalAt = extended[0].At
				if got := f.latestSessionValue(); got != initialSession {
					t.Fatal("the renewal changed the portal SESSION cookie")
				}
				if !st.ExpiresAt.Equal(firstRenewalAt.Add(fakeSKASessionTTL)) {
					t.Fatal("the renewed expiry is not ten minutes from the extend request")
				}
				requireSKASessionCookies(t, "the extend request", extended[0], initialSession, initialCSRF)
				userinfos := f.requestsToQuery(f.origin, http.MethodGet, fakeSKAUserinfoPath, "")
				if len(userinfos) < 3 {
					t.Fatal("recovery made no plain userinfo session check")
				}
				last := userinfos[len(userinfos)-1]
				if !last.At.Equal(f.clock.Now()) {
					t.Fatal("the recovered session was not checked at the recovery instant")
				}
				requireSKASessionCookies(t, "the recovery session check", last, initialSession, initialCSRF)

			case "expiry":
				st := skaStatusNow(t, broker, label)
				requireSKAIdentity(t, label, st, "")
				if !st.ExpiresAt.After(f.clock.Now()) {
					t.Fatal("the expiry phase left no future bound")
				}
				if !firstRenewalAt.IsZero() && st.RefreshedAt.Before(firstRenewalAt) {
					t.Fatal("the expiry phase lost the renewal success time")
				}
				result, _, err, _ := skaRunTool(t, broker, svc, "whoami", `{}`)
				if err != nil {
					t.Fatalf("whoami after renewal returned an error with code %q", tara.CodeOf(err))
				}
				if got, ok := result.(whoamiResult); !ok || got.PersonalCode != testSubjectCode {
					t.Fatal("whoami after renewal returned a different identity")
				}

			case "disable":
				st := skaStatusNow(t, broker, label)
				if st.State != tara.StateDisabled {
					t.Fatalf("state after disable is %q, want disabled", st.State)
				}

			default:
				t.Fatalf("unknown lifecycle check label %q", label)
			}
		},
	}
}

func openSkaCoreAt(t *testing.T, f *skaFake, svc *Service, dir string) (*tara.Core, *store.Store) {
	t.Helper()
	if f == nil || svc == nil || dir == "" {
		t.Fatal("openSkaCoreAt needs a fake, a service and a state directory")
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
		TARABase:   fakeSKATARAOrigin,
		GovSSOHost: fakeSKAGovSSOHost,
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

func storedSkaCookies(t *testing.T, st *store.Store) []store.Cookie {
	t.Helper()
	row, err := st.LoadSession("ska")
	if err != nil {
		t.Fatalf("LoadSession returned an error: %v", err)
	}
	return row.Cookies
}

func requirePendingAt(t *testing.T, clock *fakeportal.FakeClock, due time.Time) {
	t.Helper()
	fakeportal.Eventually(t, func() bool {
		for _, at := range clock.PendingDeadlines() {
			if at.Equal(due) {
				return true
			}
		}
		return false
	})
}

func TestSessionCookieRenewalRestartAndExpiry(t *testing.T) {
	f := newSkaFake(t)
	svc := New(Options{Origin: f.origin})
	dir := filepath.Join(t.TempDir(), "state")

	c, st := openSkaCoreAt(t, f, svc, dir)
	var closeAll = func() {
		if c != nil {
			c.Close()
			c = nil
		}
		if st != nil {
			_ = st.Close()
			st = nil
		}
	}
	t.Cleanup(closeAll)

	skaLogin(t, f, c, skaOffer(t, c, tara.LoginSmartIDQR))
	initial := f.latestSessionValue()
	if initial == "" {
		t.Fatal("the login did not set the SESSION cookie")
	}
	initialCSRF := f.latestCSRFValue()
	if initialCSRF == "" {
		t.Fatal("the login did not set the XSRF-TOKEN cookie")
	}

	// SESSION and XSRF-TOKEN are persisted, both on the exact root path.
	cookies := storedSkaCookies(t, st)
	if len(cookies) != 2 {
		t.Fatalf("stored session holds %d cookie(s), want SESSION and XSRF-TOKEN", len(cookies))
	}
	var gotSession, gotCSRF *store.Cookie
	for i := range cookies {
		switch cookies[i].Name {
		case sessionCookie:
			gotSession = &cookies[i]
		case csrfCookie:
			gotCSRF = &cookies[i]
		}
	}
	if gotSession == nil || gotSession.Path != "/" || gotSession.Value != initial || !gotSession.Secure {
		t.Fatal("stored session cookie is not the measured SESSION cookie on /")
	}
	if gotCSRF == nil || gotCSRF.Path != "/" || gotCSRF.Value != initialCSRF || !gotCSRF.Secure {
		t.Fatal("stored session cookie is not the measured XSRF-TOKEN cookie on /")
	}
	userinfos := f.requestsToQuery(f.origin, http.MethodGet, fakeSKAUserinfoPath, "")
	if len(userinfos) != 1 {
		t.Fatalf("login made %d plain userinfo request(s), want 1", len(userinfos))
	}
	requireSKASessionCookies(t, "the login proof", userinfos[0], initial, initialCSRF)

	loginStatus := skaStatusNow(t, c, "after login")
	requireSKAIdentity(t, "after login", loginStatus, "SELF")
	if !loginStatus.ExpiresAt.Equal(loginStatus.RefreshedAt.Add(fakeSKASessionTTL)) {
		t.Fatal("the login expiry is not the reported ten minute expiry")
	}

	// Advance to the Renew moment and verify the extension query.
	due := loginStatus.ExpiresAt.Add(-tara.RefreshMargin)
	requirePendingAt(t, f.clock, due)
	f.clock.Advance(due.Sub(f.clock.Now()))
	fakeportal.Eventually(t, func() bool {
		return len(f.requestsToQuery(f.origin, http.MethodGet, fakeSKAUserinfoPath, "userActive=true")) == 1
	})
	extended := f.requestsToQuery(f.origin, http.MethodGet, fakeSKAUserinfoPath, "userActive=true")
	if len(extended) != 1 {
		t.Fatalf("the renewal sent %d extend request(s), want 1", len(extended))
	}
	fakeportal.Eventually(t, func() bool {
		s, err := c.Status("ska")
		return err == nil && s.ExpiresAt.After(loginStatus.ExpiresAt)
	})
	renewed := skaStatusNow(t, c, "after renewal")
	requireSKAIdentity(t, "after renewal", renewed, "SELF")
	if !renewed.RefreshedAt.After(loginStatus.RefreshedAt) {
		t.Fatal("the renewal did not advance the success time")
	}
	if !renewed.ExpiresAt.Equal(extended[0].At.Add(fakeSKASessionTTL)) {
		t.Fatal("the renewed expiry is not ten minutes from the extension")
	}
	requireSKASessionCookies(t, "the extend request", extended[0], initial, initialCSRF)
	if extended[0].Header.Get(csrfHeader) != "" {
		t.Fatal("the renewal sent X-XSRF-TOKEN, want none")
	}
	if got := storedSkaCookies(t, st); len(got) != 2 {
		t.Fatal("the renewal changed the stored session cookies")
	} else {
		seen := map[string]string{}
		for _, cookie := range got {
			seen[cookie.Name] = cookie.Value
		}
		if seen[sessionCookie] != initial || seen[csrfCookie] != initialCSRF {
			t.Fatal("the renewal changed a stored session cookie value")
		}
	}

	// Restart: recovery uses the same SESSION cookie and keeps the identity.
	closeAll()
	mark := len(f.Requests())
	c, st = openSkaCoreAt(t, f, svc, dir)
	fakeportal.Eventually(t, func() bool {
		s, err := c.Status("ska")
		return err == nil && s.State == tara.StateConnected
	})
	recovered := skaStatusNow(t, c, "after restart")
	requireSKAIdentity(t, "after restart", recovered, "")
	if !recovered.ExpiresAt.After(f.clock.Now()) {
		t.Fatal("the recovered session has no future expiry")
	}
	post := f.Requests()[mark:]
	requireSKAOnlyOrigins(t, f, post)
	requireSKANoForbiddenHeaders(t, post)
	var check *skaRecordedRequest
	for i := range post {
		if post[i].Origin == f.origin && post[i].Method == http.MethodGet &&
			post[i].Path == fakeSKAUserinfoPath && post[i].Query == "" {
			copied := post[i]
			check = &copied
		}
	}
	if check == nil {
		t.Fatal("recovery made no plain userinfo session check")
	}
	requireSKASessionCookies(t, "the recovery session check", *check, initial, initialCSRF)

	// The portal says the session is dead: the next tool check expires it.
	f.SetUserinfoMode(t, "expired")
	expiredMark := len(f.Requests())
	result, subject, err, ran := skaRunTool(t, c, svc, "whoami", `{}`)
	if err == nil {
		t.Fatal("whoami accepted an expired session")
	}
	if tara.CodeOf(err) != tara.CodeNotConnected {
		t.Fatalf("the expired tool call gave code %q, want %q", tara.CodeOf(err), tara.CodeNotConnected)
	}
	if err.Error() != "not_connected: session expired" {
		t.Fatal("the expired tool call did not give the fixed expired message")
	}
	if result != nil || !ran || subject.ID != testSubjectCode {
		t.Fatal("the expired tool call returned a result or lost the verified subject")
	}
	expiredReqs := f.Requests()[expiredMark:]
	if len(expiredReqs) != 2 {
		t.Fatalf("the expired tool call made %d portal request(s), want the tool check and one liveness check", len(expiredReqs))
	}
	for _, rec := range expiredReqs {
		if rec.Origin != f.origin || rec.Method != http.MethodGet ||
			rec.Path != fakeSKAUserinfoPath || rec.Query != "" {
			t.Fatal("the expired tool call read an undeclared portal route")
		}
		requireSKASessionCookies(t, "the expired session check", rec, initial, initialCSRF)
	}
	after := skaStatusNow(t, c, "after expiry")
	if after.State != tara.StateNotConnected || after.Reason != "expired" {
		t.Fatalf("state after expiry is %q with reason %q, want not_connected/expired", after.State, after.Reason)
	}
	if _, err := st.LoadSession("ska"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("the expired session was not removed from the store")
	}
}

func TestHTML200AnswerRefused(t *testing.T) {
	t.Run("login refuses a 200 HTML userinfo answer", func(t *testing.T) {
		f := newSkaFake(t)
		svc := New(Options{Origin: f.origin})
		c, st := openSkaCoreAt(t, f, svc, filepath.Join(t.TempDir(), "state"))
		defer func() { c.Close(); _ = st.Close() }()

		f.SetUserinfoMode(t, "html")
		view := skaAttempt(t, f, c, skaOffer(t, c, tara.LoginSmartIDQR))
		if view.State != "failed" {
			t.Fatalf("login state after a 200 HTML answer = %q, want failed", view.State)
		}
		if view.Error != "the login could not be completed" {
			t.Fatal("login error is not the fixed completion message")
		}
		status := skaStatusNow(t, c, "after the HTML login")
		if status.State != tara.StateNotConnected || status.Principal != nil {
			t.Fatal("a 200 HTML login answer published a session or principal")
		}
		if _, err := st.LoadSession("ska"); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("a 200 HTML login answer saved a session")
		}
	})

	t.Run("whoami refuses a 200 HTML userinfo answer", func(t *testing.T) {
		f := newSkaFake(t)
		svc := New(Options{Origin: f.origin})
		c, st := openSkaCoreAt(t, f, svc, filepath.Join(t.TempDir(), "state"))
		defer func() { c.Close(); _ = st.Close() }()

		skaLogin(t, f, c, skaOffer(t, c, tara.LoginSmartIDQR))
		f.SetUserinfoMode(t, "html")
		got, _, err, ran := skaRunTool(t, c, svc, "whoami", `{}`)
		if err == nil {
			t.Fatal("whoami accepted a 200 HTML answer")
		}
		if tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("whoami error code = %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
		}
		if err.Error() != "upstream_failure: unreadable answer" {
			t.Fatal("whoami did not give the fixed unreadable answer message")
		}
		if got != nil || !ran {
			t.Fatal("whoami returned a result or never ran its handler")
		}
		if status := skaStatusNow(t, c, "after the HTML tool answer"); status.State != tara.StateConnected {
			t.Fatalf("state after a malformed tool answer is %q, want connected", status.State)
		}
	})
}
