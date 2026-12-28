package rahvastikuregister

import (
	"net/http"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// TestPortalLifecycle runs the population register portal on the shared
// offline lifecycle harness: the GovSSO/TARA chain, the landing TabId kept and
// sent as a header with the language constant, the session cookie, Renew
// maintenance at eight minutes, immediate renewal after restart and disable.
func TestPortalLifecycle(t *testing.T) {
	taratest.CheckPortal(t, rrPortalCase)
}

func rrPortalCase(t *testing.T) taratest.PortalCase {
	t.Helper()
	f := newRRFake(t)
	svc := New(Options{Origin: f.origin})

	var (
		loginStatus       tara.Status
		initialCookie     string
		initialLanding    string
		requestsAtCallEnd int
		renewalsAtCallEnd int
	)

	return taratest.PortalCase{
		Plugin: svc,
		Options: tara.Options{
			Clock:      f.clock,
			Transport:  f.Transport(),
			TARABase:   fakeRRTARAOrigin,
			GovSSOHost: fakeRRGovSSOHost,
		},
		Login: func(t *testing.T, broker tara.Broker, offer authn.Offer) {
			t.Helper()
			rrLogin(t, f, broker, offer)
			initialCookie = f.latestCookieValue()
			initialLanding = f.latestLandingValue()
			if initialCookie == "" || initialLanding == "" {
				t.Fatal("the login did not issue the session cookie and landing value")
			}
		},
		Call: func(t *testing.T, broker tara.Broker) {
			t.Helper()
			_, _, _, _ = rrRunTool(t, broker, svc, "whoami", `{}`)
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
			switch label {
			case "login":
				st := rrStatusNow(t, broker, label)
				requireRRIdentity(t, label, st, "SELF")
				if st.ExpiryBasis != "estimated" {
					t.Fatalf("the login expiry basis is %q, want estimated", st.ExpiryBasis)
				}
				if !st.ExpiresAt.Equal(st.RefreshedAt.Add(renewEvery)) {
					t.Fatal("the login expiry is not eight minutes from the recorded login time")
				}
				loginStatus = st
				proof := f.requestsTo(f.origin, http.MethodGet, fakeRRAccountPath)
				if len(proof) != 1 {
					t.Fatalf("login made %d account request(s), want 1", len(proof))
				}
				requireRRPortalCookie(t, "the login proof request", proof[0], initialCookie)
				requireRRPortalHeaders(t, "the login proof request", proof[0], initialLanding)
				if got := f.countOriginMethodPath(f.origin, http.MethodGet, fakeRRLoginStartPath); got != 1 {
					t.Fatalf("the login chain requested the portal start %d time(s), want 1", got)
				}
				if got := f.countOriginMethodPath(fakeRRGovSSOOrigin, http.MethodGet, "/oauth2/auth"); got != 1 {
					t.Fatalf("the login chain reached GovSSO %d time(s), want 1", got)
				}
				if got := f.countOriginMethodPath(fakeRRTARAOrigin, http.MethodGet, "/auth/init"); got != 1 {
					t.Fatalf("the login chain reached TARA %d time(s), want 1", got)
				}
				if got := f.countOriginMethodPath(f.origin, http.MethodGet, fakeRRLandingPath); got != 1 {
					t.Fatalf("the login chain landed on the portal %d time(s), want 1", got)
				}
				if got := f.renewalCount(); got != 0 {
					t.Fatalf("login made %d renewal request(s), want 0", got)
				}

			case "call":
				st := rrStatusNow(t, broker, label)
				requireRRIdentity(t, label, st, "SELF")
				if !st.ExpiresAt.Equal(loginStatus.ExpiresAt) || !st.RefreshedAt.Equal(loginStatus.RefreshedAt) {
					t.Fatal("the verified account read changed the renewal baseline or expiry")
				}
				result, subject, err, ran := rrRunTool(t, broker, svc, "whoami", `{}`)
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
				requestsAtCallEnd = len(f.Requests())
				renewalsAtCallEnd = f.renewalCount()

			case "recovery":
				expectedExpiry := loginStatus.ExpiresAt.Add(renewEvery)
				expectedRefreshed := loginStatus.ExpiresAt
				fakeportal.Eventually(t, func() bool {
					return len(f.Requests()) >= requestsAtCallEnd+3 &&
						f.renewalCount() >= renewalsAtCallEnd+2
				})
				requireRRPending(t, f.clock, expectedExpiry)
				st := rrStatusNow(t, broker, label)
				requireRRIdentity(t, label, st, "")
				if st.ExpiryBasis != "estimated" {
					t.Fatalf("the recovered expiry basis is %q, want estimated", st.ExpiryBasis)
				}
				if !st.ExpiresAt.Equal(expectedExpiry) {
					t.Fatal("the restart changed the scheduled expiry")
				}
				if !st.RefreshedAt.Equal(expectedRefreshed) {
					t.Fatal("the restart renewal at the frozen clock changed the recorded renewal time")
				}
				if st.LastError != "" {
					t.Fatalf("the restart left error %q, want none", st.LastError)
				}
				post := f.Requests()[requestsAtCallEnd:]
				if len(post) != 3 {
					t.Fatalf("the maintenance and recovery made %d request(s), want 3", len(post))
				}
				want := []struct{ method, path string }{
					{http.MethodPost, fakeRRRenewPath},
					{http.MethodGet, fakeRRAccountPath},
					{http.MethodPost, fakeRRRenewPath},
				}
				for i, rec := range post {
					if rec.Origin != f.origin || rec.Method != want[i].method || rec.Path != want[i].path {
						t.Fatalf("request %d of maintenance/recovery was %s %s, want %s %s",
							i, rec.Method, rec.Path, want[i].method, want[i].path)
					}
					requireRRPortalCookie(t, "a maintenance or recovery request", rec, initialCookie)
					requireRRPortalHeaders(t, "a maintenance or recovery request", rec, initialLanding)
				}
				if got := f.renewalCount(); got != renewalsAtCallEnd+2 {
					t.Fatalf("maintenance and recovery made %d renewals in total, want 2", got)
				}

			case "expiry":
				st := rrStatusNow(t, broker, label)
				requireRRIdentity(t, label, st, "")
				if !st.ExpiresAt.After(f.clock.Now()) {
					t.Fatal("the expiry phase left no future bound")
				}
				if !st.ExpiresAt.Equal(loginStatus.ExpiresAt.Add(renewEvery)) {
					t.Fatal("the expiry phase lost the scheduled expiry")
				}
				result, _, err, _ := rrRunTool(t, broker, svc, "whoami", `{}`)
				if err != nil {
					t.Fatalf("whoami after renewal returned an error with code %q", tara.CodeOf(err))
				}
				if got, ok := result.(whoamiResult); !ok || got.PersonalCode != testSubjectCode {
					t.Fatal("whoami after renewal returned a different identity")
				}

			case "disable":
				st := rrStatusNow(t, broker, label)
				if st.State != tara.StateDisabled {
					t.Fatalf("state after disable is %q, want disabled", st.State)
				}

			default:
				t.Fatalf("unknown lifecycle check label %q", label)
			}
		},
	}
}

func requireRRPending(t *testing.T, clock *fakeportal.FakeClock, due time.Time) {
	t.Helper()
	if due.IsZero() {
		t.Fatal("requireRRPending needs a due instant")
	}
	fakeportal.Eventually(t, func() bool {
		for _, at := range clock.PendingDeadlines() {
			if at.Equal(due) {
				return true
			}
		}
		return false
	})
}

func requireRRIdentity(t *testing.T, what string, st tara.Status, wantRelation string) {
	t.Helper()
	if st.State != tara.StateConnected {
		t.Fatalf("%s: state is %q, want connected", what, st.State)
	}
	if st.Principal == nil {
		t.Fatalf("%s: the connected service reports no principal", what)
	}
	if st.Principal.ID != testSubjectCode || st.Principal.Name != testSubjectName {
		t.Fatalf("%s: the principal is not the logged-in synthetic person", what)
	}
	if st.Principal.Kind != "person" {
		t.Fatalf("%s: principal kind is %q, want person", what, st.Principal.Kind)
	}
	if wantRelation != "" && st.Principal.Relation != wantRelation {
		t.Fatalf("%s: principal relation is %q, want %q", what, st.Principal.Relation, wantRelation)
	}
}

func rrStatusNow(t *testing.T, broker tara.Broker, what string) tara.Status {
	t.Helper()
	st, err := broker.Status("rahvastikuregister")
	if err != nil {
		t.Fatalf("%s: Status returned an error with code %q", what, tara.CodeOf(err))
	}
	return st
}

func rrOffer(t *testing.T, broker tara.Broker, method tara.LoginMethod) authn.Offer {
	t.Helper()
	st := rrStatusNow(t, broker, "offer lookup")
	for _, offer := range st.Offers {
		if offer.Binding == "govsso" && offer.Method == method {
			return offer
		}
	}
	t.Fatalf("the population register does not offer login method %q", method)
	return authn.Offer{}
}
