package maanteeamet

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// TestPortalLifecycle runs the Maanteeamet portal on the shared offline
// lifecycle harness: the GovSSO/TARA chain, the four exact session cookies,
// Passive maintenance with no keepalive, restart recovery, passive expiry and
// disable.
func TestPortalLifecycle(t *testing.T) {
	taratest.CheckPortal(t, mntPortalCase)
}

func mntPortalCase(t *testing.T) taratest.PortalCase {
	t.Helper()
	f := newMntFake(t)
	svc := New(Options{Origin: f.origin})

	var (
		loginStatus       tara.Status
		initialCookies    mntCookieValues
		requestsAtCallEnd int
	)

	return taratest.PortalCase{
		Plugin: svc,
		Options: tara.Options{
			Clock:      f.clock,
			Transport:  f.Transport(),
			TARABase:   fakeMntTARAOrigin,
			GovSSOHost: fakeMntGovSSOHost,
		},
		Login: func(t *testing.T, broker tara.Broker, offer authn.Offer) {
			t.Helper()
			mntLogin(t, f, broker, offer)
			initialCookies = f.latestCookies()
			if initialCookies.JSessionID == "" || initialCookies.ClientID == "" ||
				initialCookies.RouteID == "" || initialCookies.CFBM == "" {
				t.Fatal("the login did not issue the four declared cookies")
			}
		},
		Call: func(t *testing.T, broker tara.Broker) {
			t.Helper()
			_, _, _, _ = mntRunTool(t, broker, svc, "whoami", `{}`)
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
			requireMntOnlyOrigins(t, f, f.Requests())
			switch label {
			case "login":
				st := mntStatusNow(t, broker, label)
				requireMntIdentity(t, label, st, "SELF")
				if st.ExpiryBasis != "estimated" {
					t.Fatalf("the login expiry basis is %q, want estimated", st.ExpiryBasis)
				}
				if !st.ExpiresAt.Equal(st.RefreshedAt.Add(sessionEstimate)) {
					t.Fatal("the login expiry is not the 15-minute Passive estimate")
				}
				loginStatus = st
				proof := f.requestsTo(f.origin, http.MethodGet, fakeMntPagePath)
				if len(proof) != 2 {
					t.Fatalf("login made %d main page request(s), want CompleteLogin and VerifySelf", len(proof))
				}
				for i, rec := range proof {
					requireMntOnlySessionCookies(t, "a login proof request", rec, initialCookies)
					if i == 0 && rec.Query != "" {
						t.Fatal("the login proof carried a query")
					}
				}
				if got := f.countOriginMethodPath(f.origin, http.MethodGet, fakeMntMainPath); got != 0 {
					t.Fatalf("the plugin called /main.jsf %d time(s), want 0", got)
				}
				if got := f.countOriginMethodPath(f.origin, http.MethodGet, fakeMntLoginStartPath); got != 1 {
					t.Fatalf("the login chain requested the portal start %d time(s), want 1", got)
				}
				if got := f.countOriginMethodPath(fakeMntGovSSOOrigin, http.MethodGet, "/oauth2/auth"); got != 1 {
					t.Fatalf("the login chain reached GovSSO %d time(s), want 1", got)
				}
				if got := f.countOriginMethodPath(fakeMntTARAOrigin, http.MethodGet, "/auth/init"); got != 1 {
					t.Fatalf("the login chain reached TARA %d time(s), want 1", got)
				}
				if got := f.countOriginMethodPath(f.origin, http.MethodGet, fakeMntAuthenticatePath); got != 1 {
					t.Fatalf("the login chain returned to the portal %d time(s), want 1", got)
				}

			case "call":
				st := mntStatusNow(t, broker, label)
				requireMntIdentity(t, label, st, "SELF")
				if !st.ExpiresAt.Equal(loginStatus.ExpiresAt) || !st.RefreshedAt.Equal(loginStatus.RefreshedAt) {
					t.Fatal("a verified call changed the Passive expiry or refresh time")
				}
				before := len(f.requestsTo(f.origin, http.MethodGet, fakeMntPagePath))
				result, subject, err, ran := mntRunTool(t, broker, svc, "whoami", `{}`)
				if err != nil {
					t.Fatalf("whoami returned an error with code %q", tara.CodeOf(err))
				}
				if !ran || subject.ID != testSubjectCode {
					t.Fatal("whoami did not run for the verified subject")
				}
				got, ok := result.(whoamiResult)
				if !ok || got.PersonalCode != testSubjectCode || got.Name != testSubjectName {
					t.Fatal("whoami returned a different identity")
				}
				pages := f.requestsTo(f.origin, http.MethodGet, fakeMntPagePath)
				if len(pages)-before != 2 {
					t.Fatalf("whoami made %d page request(s), want VerifySelf and handler", len(pages)-before)
				}
				requireMntOnlySessionCookies(t, "the call request", pages[len(pages)-1], initialCookies)
				requestsAtCallEnd = len(f.Requests())

			case "recovery":
				st := mntStatusNow(t, broker, label)
				requireMntIdentity(t, label, st, "")
				if st.ExpiryBasis != "estimated" || !st.ExpiresAt.Equal(loginStatus.ExpiresAt) {
					t.Fatal("Passive recovery changed the bounded expiry")
				}
				if st.LastError != "" {
					t.Fatalf("recovery left error %q, want none", st.LastError)
				}
				if got := f.countOriginMethodPath(f.origin, http.MethodGet, fakeMntLoginStartPath); got != 1 {
					t.Fatalf("restart started a new login (%d start requests)", got)
				}
				post := f.Requests()[requestsAtCallEnd:]
				if len(post) < 2 {
					t.Fatalf("recovery made %d request(s), want Liveness and VerifySelf", len(post))
				}
				for _, rec := range post {
					if rec.Origin != f.origin || rec.Method != http.MethodGet || rec.Path != fakeMntPagePath {
						t.Fatalf("recovery sent an undeclared request %s %s", rec.Method, rec.Path)
					}
					requireMntOnlySessionCookies(t, "a recovery request", rec, initialCookies)
				}

			case "expiry":
				st := mntStatusNow(t, broker, label)
				if st.State != tara.StateNotConnected || st.Reason != "expired" {
					t.Fatalf("state after the estimate = %q with reason %q, want not_connected/expired", st.State, st.Reason)
				}
				if !st.ExpiresAt.IsZero() {
					t.Fatal("an expired Passive session still reports an expiry")
				}

			case "disable":
				st := mntStatusNow(t, broker, label)
				if st.State != tara.StateDisabled {
					t.Fatalf("state after disable is %q, want disabled", st.State)
				}

			default:
				t.Fatalf("unknown lifecycle check label %q", label)
			}
		},
	}
}

func openMntCoreWith(t *testing.T, f *mntFake, svc *Service, dir string, tweak func(*tara.Options)) (*tara.Core, *store.Store) {
	t.Helper()
	if f == nil || svc == nil || dir == "" {
		t.Fatal("openMntCoreWith needs a fake, a service and a state directory")
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open returned an error: %v", err)
	}
	opts := tara.Options{
		Store:      st,
		Services:   []tara.Service{svc},
		Clock:      f.clock,
		Transport:  f.Transport(),
		TARABase:   fakeMntTARAOrigin,
		GovSSOHost: fakeMntGovSSOHost,
		Policies:   map[string]tara.Policy{svc.Name(): svc.Manifest().Policy},
	}
	if tweak != nil {
		tweak(&opts)
	}
	c, err := tara.New(opts)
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

func openMntCoreAt(t *testing.T, f *mntFake, svc *Service, dir string) (*tara.Core, *store.Store) {
	t.Helper()
	return openMntCoreWith(t, f, svc, dir, nil)
}

func TestStoredCookiesAreExact(t *testing.T) {
	f := newMntFake(t)
	svc := New(Options{Origin: f.origin})
	dir := filepath.Join(t.TempDir(), "state")
	c, st := openMntCoreAt(t, f, svc, dir)
	defer func() { c.Close(); _ = st.Close() }()

	mntLogin(t, f, c, mntOffer(t, c, tara.LoginSmartIDQR))
	row, err := st.LoadSession("maanteeamet")
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if len(row.Cookies) != 4 {
		t.Fatalf("stored session holds %d cookie(s), want exactly 4", len(row.Cookies))
	}
	want := map[string]bool{
		"JSESSIONID":  true,
		"mntClientId": true,
		"ROUTEID":     true,
		"__cf_bm":     true,
	}
	zeros := f.latestCookies()
	for _, ck := range row.Cookies {
		if !want[ck.Name] {
			t.Fatalf("stored an undeclared cookie %q", ck.Name)
		}
		delete(want, ck.Name)
		if ck.Issuer != f.origin || ck.Path != "/" || !ck.Secure || ck.Domain != fakeMntHost {
			t.Fatalf("cookie %q is not scoped to the exact portal origin and root path", ck.Name)
		}
		if ck.Name == "__cf_bm" {
			if ck.HostOnly {
				t.Fatal("__cf_bm is stored host-only, want domain-scoped")
			}
		} else if !ck.HostOnly {
			t.Fatalf("cookie %q is not host-only", ck.Name)
		}
	}
	if len(want) != 0 {
		t.Fatalf("stored session is missing declared cookies: %v", want)
	}
	pages := f.requestsTo(f.origin, http.MethodGet, fakeMntPagePath)
	if len(pages) == 0 {
		t.Fatal("login made no page request")
	}
	requireMntOnlySessionCookies(t, "the login proof", pages[0], zeros)
	if got := f.countOriginMethodPath(f.origin, http.MethodGet, fakeMntMainPath); got != 0 {
		t.Fatal("the plugin called /main.jsf instead of /pages/main.jsf")
	}
}

func TestRestartRecoveryUsesStoredCookies(t *testing.T) {
	f := newMntFake(t)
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

	c, st = openMntCoreAt(t, f, svc, dir)
	mntLogin(t, f, c, mntOffer(t, c, tara.LoginSmartIDQR))
	before := mntStatusNow(t, c, "after login")
	cookies := f.latestCookies()
	mark := len(f.Requests())
	closeAll()

	c, st = openMntCoreAt(t, f, svc, dir)
	fakeportal.Eventually(t, func() bool {
		s, err := c.Status("maanteeamet")
		return err == nil && s.State == tara.StateConnected
	})
	after := mntStatusNow(t, c, "after restart")
	requireMntIdentity(t, "after restart", after, "")
	if !after.ExpiresAt.Equal(before.ExpiresAt) || after.ExpiryBasis != "estimated" {
		t.Fatal("restart recovery changed the Passive estimate")
	}
	post := f.Requests()[mark:]
	if len(post) == 0 {
		t.Fatal("restart recovery made no portal request")
	}
	for _, rec := range post {
		if rec.Origin != f.origin || rec.Method != http.MethodGet || rec.Path != fakeMntPagePath {
			t.Fatalf("recovery sent an undeclared request %s %s", rec.Method, rec.Path)
		}
		requireMntOnlySessionCookies(t, "a recovery request", rec, cookies)
	}
	if got := f.countOriginMethodPath(f.origin, http.MethodGet, fakeMntLoginStartPath); got != 1 {
		t.Fatalf("restart started a new login (%d starts)", got)
	}
}

func TestConfirmedLogoutEndsSession(t *testing.T) {
	f := newMntFake(t)
	svc := New(Options{Origin: f.origin})
	c, st := openMntCoreAt(t, f, svc, filepath.Join(t.TempDir(), "state"))
	defer func() { c.Close(); _ = st.Close() }()
	mntLogin(t, f, c, mntOffer(t, c, tara.LoginSmartIDQR))

	f.SetPageMode(t, "logged_out")
	result, subject, err, ran := mntRunTool(t, c, svc, "whoami", `{}`)
	if err == nil {
		t.Fatal("whoami accepted a clearly logged-out page")
	}
	if tara.CodeOf(err) != tara.CodeNotConnected || err.Error() != "not_connected: session expired" {
		t.Fatalf("logged-out tool error = %v, want fixed session expired", err)
	}
	if result != nil || ran {
		t.Fatal("a logged-out page returned a result or reached the handler")
	}
	if subject != (tara.Actor{}) {
		t.Fatal("a logged-out page reported a subject")
	}
	stNow := mntStatusNow(t, c, "after confirmed logout")
	if stNow.State != tara.StateNotConnected || stNow.Reason != "expired" {
		t.Fatalf("state after logout = %q/%q, want not_connected/expired", stNow.State, stNow.Reason)
	}
	if _, err := st.LoadSession("maanteeamet"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("a confirmed logout left the session row in the store")
	}
}

func Test404AndUnreadablePageKeepSession(t *testing.T) {
	f := newMntFake(t)
	svc := New(Options{Origin: f.origin})
	c, st := openMntCoreAt(t, f, svc, filepath.Join(t.TempDir(), "state"))
	defer func() { c.Close(); _ = st.Close() }()
	mntLogin(t, f, c, mntOffer(t, c, tara.LoginSmartIDQR))
	login := mntStatusNow(t, c, "after login")

	for _, tc := range []struct {
		mode string
		code tara.Code
	}{
		{"notfound", tara.CodeResourceDenied},
		{"missing_role", tara.CodeUpstream},
		{"garbage", tara.CodeUpstream},
		{"hidden_login_input", tara.CodeUpstream},
		{"title_login", tara.CodeUpstream},
		{"hidden_logout", tara.CodeUpstream},
		{"hidden_ancestor_login", tara.CodeUpstream},
		{"partial_login", tara.CodeUpstream},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f.SetPageMode(t, tc.mode)
			result, subject, err, ran := mntRunTool(t, c, svc, "whoami", `{}`)
			if err == nil || tara.CodeOf(err) != tc.code {
				t.Fatalf("whoami on %s page gave code %q, want %q", tc.mode, tara.CodeOf(err), tc.code)
			}
			if result != nil || ran {
				t.Fatal("a wrong canonical page returned data or reached the handler")
			}
			if subject != (tara.Actor{}) {
				t.Fatal("a wrong canonical page reported a subject")
			}
			now := mntStatusNow(t, c, "after "+tc.mode)
			if now.State != tara.StateConnected || !now.ExpiresAt.Equal(login.ExpiresAt) {
				t.Fatalf("page mode %s ended or changed the session", tc.mode)
			}
			if _, err := st.LoadSession("maanteeamet"); err != nil {
				t.Fatalf("page mode %s removed the stored session", tc.mode)
			}
			if stringsContains(errString(err), testMarker) {
				t.Fatal("the error repeated the page body marker")
			}
		})
	}

	f.SetPageMode(t, "person")
	result, subject, err, ran := mntRunTool(t, c, svc, "whoami", `{}`)
	if err != nil || !ran || subject.ID != testSubjectCode {
		t.Fatalf("whoami after restoring the page failed with code %q", tara.CodeOf(err))
	}
	got, ok := result.(whoamiResult)
	if !ok || got.PersonalCode != testSubjectCode || got.Name != testSubjectName {
		t.Fatal("whoami after restoring the page returned a different identity")
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func stringsContains(s, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestCompanyRoleRefused(t *testing.T) {
	t.Run("connected session refuses the company role", func(t *testing.T) {
		f := newMntFake(t)
		svc := New(Options{Origin: f.origin})
		c, st := openMntCoreAt(t, f, svc, filepath.Join(t.TempDir(), "state"))
		defer func() { c.Close(); _ = st.Close() }()
		mntLogin(t, f, c, mntOffer(t, c, tara.LoginSmartIDQR))

		f.SetPageMode(t, "company")
		result, subject, err, ran := mntRunTool(t, c, svc, "whoami", `{}`)
		if err == nil {
			t.Fatal("whoami accepted a company role")
		}
		if result != nil || ran {
			t.Fatal("a company role returned data or reached the handler")
		}
		if subject != (tara.Actor{}) {
			t.Fatal("a company role reported a subject")
		}
		if now := mntStatusNow(t, c, "after company refusal"); now.State != tara.StateConnected {
			t.Fatalf("state after company refusal = %q, want connected", now.State)
		}
		if _, err := st.LoadSession("maanteeamet"); err != nil {
			t.Fatal("company refusal removed the stored session")
		}
		f.SetPageMode(t, "person")
		if _, _, err, _ := mntRunTool(t, c, svc, "whoami", `{}`); err != nil {
			t.Fatalf("whoami after switching back failed with code %q", tara.CodeOf(err))
		}
	})

	t.Run("login refuses a company role", func(t *testing.T) {
		f := newMntFake(t)
		f.SetPageMode(t, "company")
		svc := New(Options{Origin: f.origin})
		c, st := openMntCoreAt(t, f, svc, filepath.Join(t.TempDir(), "state"))
		defer func() { c.Close(); _ = st.Close() }()
		view := mntAttempt(t, f, c, mntOffer(t, c, tara.LoginSmartIDQR))
		if view.State != "failed" {
			t.Fatalf("company role login state = %q, want failed", view.State)
		}
		if stNow := mntStatusNow(t, c, "after refused login"); stNow.State != tara.StateNotConnected || stNow.Principal != nil {
			t.Fatal("a company role login published a session or principal")
		}
		if _, err := st.LoadSession("maanteeamet"); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("a company role login stored a session")
		}
	})

	t.Run("login refuses a page with a missing label", func(t *testing.T) {
		f := newMntFake(t)
		f.SetPageMode(t, "missing_role")
		svc := New(Options{Origin: f.origin})
		c, st := openMntCoreAt(t, f, svc, filepath.Join(t.TempDir(), "state"))
		defer func() { c.Close(); _ = st.Close() }()
		view := mntAttempt(t, f, c, mntOffer(t, c, tara.LoginSmartIDQR))
		if view.State != "failed" {
			t.Fatalf("missing label login state = %q, want failed", view.State)
		}
		if stNow := mntStatusNow(t, c, "after missing label login"); stNow.State != tara.StateNotConnected || stNow.Principal != nil {
			t.Fatal("a missing-label login published a session or principal")
		}
		if _, err := st.LoadSession("maanteeamet"); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("a missing-label login stored a session")
		}
	})
}

type mntCardSigner struct {
	mu    sync.Mutex
	calls int
}

func (s *mntCardSigner) Sign(context.Context, string, string) ([]byte, []byte, error) {
	s.mu.Lock()
	s.calls++
	s.mu.Unlock()
	return nil, nil, errors.New("synthetic signer must not be called")
}

func (s *mntCardSigner) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func TestEstimateExpiryNeverStartsAutomaticCard(t *testing.T) {
	f := newMntFake(t)
	svc := New(Options{Origin: f.origin})
	signer := &mntCardSigner{}
	c, st := openMntCoreWith(t, f, svc, filepath.Join(t.TempDir(), "state"), func(o *tara.Options) {
		o.Card = signer
		o.CardServices = []string{"maanteeamet"}
	})
	defer func() { c.Close(); _ = st.Close() }()

	mntLogin(t, f, c, mntOffer(t, c, tara.LoginSmartIDQR))
	card, err := st.CardState("maanteeamet")
	if err != nil {
		t.Fatalf("CardState: %v", err)
	}
	if card.Owner != testSubjectCode || card.State != "enrolled" || card.Stop != "" {
		t.Fatalf("card state after owner login = owner %q state %q stop %q, want enrolled", card.Owner, card.State, card.Stop)
	}
	requestsAtExpiry := len(f.Requests())
	f.clock.Advance(sessionEstimate + time.Second)
	fakeportal.Eventually(t, func() bool {
		s, err := c.Status("maanteeamet")
		return err == nil && s.State == tara.StateNotConnected
	})
	status, err := c.Status("maanteeamet")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.Reason != "expired" || status.CardEligible || status.CardStop != "" {
		t.Fatalf("after estimate expiry reason=%q eligible=%v stop=%q, want expired and not eligible",
			status.Reason, status.CardEligible, status.CardStop)
	}
	card, err = st.CardState("maanteeamet")
	if err != nil {
		t.Fatalf("CardState after expiry: %v", err)
	}
	if card.Owner != testSubjectCode || card.State != "enrolled" || card.Stop != "" {
		t.Fatalf("estimate expiry changed card state to %q/%q/%q, want enrolled", card.Owner, card.State, card.Stop)
	}
	if _, err := st.LoadSession("maanteeamet"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("estimate expiry left a session row")
	}
	if got := len(f.Requests()); got != requestsAtExpiry {
		t.Fatalf("estimate expiry sent %d portal request(s), want none", got-requestsAtExpiry)
	}
	if id, err := c.BeginLogin("maanteeamet", tara.LoginOptions{Source: tara.AutomaticCard}); err == nil || id != "" {
		t.Fatal("automatic card login was admitted after estimate exhaustion")
	}
	if signer.count() != 0 {
		t.Fatalf("automatic card login called the signer %d time(s), want 0", signer.count())
	}
	if got := len(f.Requests()); got != requestsAtExpiry {
		t.Fatal("attempted automatic card login sent portal requests")
	}
}
