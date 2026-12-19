package fines

import (
	"net/http"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// TestConformance runs the suite every service plugin must pass.
func TestConformance(t *testing.T) {
	taratest.CheckProvider(t, New(Options{}), conformanceCases(t), conformanceIdentity(t))
}

// conformanceCases has one case per tool and one for the confirmation path.
func conformanceCases(t *testing.T) []taratest.ToolCase {
	return []taratest.ToolCase{
		{
			Name: "whoami",
			Tool: "whoami",
			Responses: map[string]string{
				"fines": taratest.Testdata(t, "fines.empty.json"),
			},
		},
		{
			Name: "fines",
			Tool: "fines",
			Responses: map[string]string{
				"fines": taratest.Testdata(t, "fines.json"),
			},
		},
		{
			Name: "fine-opened",
			Tool: "fine",
			Args: `{"number":"1234567890"}`,
			Responses: map[string]string{
				"fine": taratest.Testdata(t, "fine.json"),
			},
		},
		{
			Name: "fine-confirms-received",
			Tool: "fine",
			Args: `{"number":"3234567890"}`,
			Responses: map[string]string{
				"fine": taratest.Testdata(t, "fine.unopened.json"),
				"received": `{"valid":true,"msg":null,"data":{` +
					`"trahviteateNr":"3234567890","trahvStaatusEnum":"TASUMATA"}}`,
			},
		},
	}
}

// conformanceIdentity is the session the suite runs the service methods on.
func conformanceIdentity(t *testing.T) taratest.IdentityCase {
	return taratest.IdentityCase{
		PrincipalID: testSubjectCode,
		Responses: map[string]string{
			"user": taratest.Testdata(t, "user.json"),
		},
	}
}

// TestPortalLifecycle runs the warning fines portal on the shared offline
// lifecycle harness: SMIT, TARA and the portal answer on their exact origins,
// the measured SMIT landing is the one plain http hop upgraded to https, and
// only the declared portal SESSION cookie is published. The lifecycle drives
// Probe maintenance, the labelled acknowledgement, restart and disable, and
// asserts that neither a GovSSO origin nor a payment route is ever called.
func TestPortalLifecycle(t *testing.T) {
	taratest.CheckPortal(t, finesPortalCase)
}

// finesPortalCase builds one fines lifecycle fixture on the offline fake. No
// failure message prints a personal code, cookie value or whole struct.
func finesPortalCase(t *testing.T) taratest.PortalCase {
	t.Helper()
	f := newFinesFake(t)
	svc := New(Options{Origin: f.origin})

	var (
		offer         authn.Offer
		loginProofAt  time.Time
		refreshedAt   time.Time
		portalSession string
		acked         bool
		markAfterCall int
		requestsAtExp int
	)
	requireStable := func(t *testing.T, what string, st tara.Status) {
		t.Helper()
		if st.State != tara.StateConnected {
			t.Fatalf("%s: state is %q, want connected", what, st.State)
		}
		if st.Principal == nil || st.Principal.ID != testSubjectCode {
			t.Fatalf("%s: the connected service does not report the logged-in principal", what)
		}
		if st.ExpiryBasis != "estimated" {
			t.Fatalf("%s: expiry basis is %q, want estimated", what, st.ExpiryBasis)
		}
		if !st.RefreshedAt.Equal(refreshedAt) {
			t.Fatalf("%s: the Probe maintenance moved the success time", what)
		}
	}
	requireWhoami := func(t *testing.T, what string, broker tara.Broker) {
		t.Helper()
		result, subject, err, ran := finesRunTool(t, broker, svc, "whoami", `{}`)
		if err != nil {
			t.Fatalf("%s: whoami returned an error with code %q", what, tara.CodeOf(err))
		}
		if !ran {
			t.Fatalf("%s: whoami succeeded without running its handler", what)
		}
		if subject.ID != testSubjectCode {
			t.Fatalf("%s: whoami acted as a different subject", what)
		}
		got, ok := result.(whoamiResult)
		if !ok {
			t.Fatalf("%s: whoami did not return its fixed result type", what)
		}
		if got.PersonalCode != testSubjectCode {
			t.Fatalf("%s: whoami returned a different personal code", what)
		}
		if got.Name != testSubjectName {
			t.Fatalf("%s: whoami name = %q, want %q", what, got.Name, testSubjectName)
		}
	}

	return taratest.PortalCase{
		Plugin: svc,
		Options: tara.Options{
			Clock:     f.clock,
			Transport: f.Transport(),
		},
		Login: func(t *testing.T, broker tara.Broker, o authn.Offer) {
			t.Helper()
			offer = o
			finesLogin(t, f, broker, o)
		},
		Call: func(t *testing.T, broker tara.Broker) {
			t.Helper()
			// The kit judges this result: after login it must succeed, past the
			// estimate it must live on through Probe, after revocation it must
			// be refused as not_connected. The acknowledgement mutation is
			// exercised once in Check("call") only.
			_, _, _, _ = finesRunTool(t, broker, svc, "whoami", `{}`)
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
			requireFinesOnlyOrigins(t, f, f.Requests())
			switch label {
			case "login":
				st := finesStatusNow(t, broker, label)
				if st.State != tara.StateConnected {
					t.Fatalf("state at login is %q, want connected", st.State)
				}
				if st.Principal == nil || st.Principal.ID != testSubjectCode {
					t.Fatal("the connected service does not report the logged-in principal")
				}
				if st.ExpiryBasis != "estimated" {
					t.Fatalf("expiry basis at login is %q, want estimated", st.ExpiryBasis)
				}
				proof := f.requestsTo(f.origin, http.MethodGet, "/api/user")
				if len(proof) != 1 {
					t.Fatalf("login made %d session proof request(s), want 1", len(proof))
				}
				refreshedAt = st.RefreshedAt
				if !st.ExpiresAt.Equal(refreshedAt.Add(sessionLife)) {
					t.Fatal("the connected expiry is not the measured 14 minute estimate from the login success time")
				}
				if !proof[0].At.Equal(refreshedAt) {
					t.Fatal("the login proof request and the recorded success time are at different clock instants")
				}
				loginProofAt = refreshedAt
				portalSession = f.portalSessionValue()
				requireFinesIsolatedSessions(t, f)
				requireFinesPortalSessionCookie(t, "the login proof request", proof[0], portalSession)
				requireFinesLoginChain(t, f, offer)

			case "call":
				requireStable(t, label, finesStatusNow(t, broker, label))
				requireWhoami(t, label, broker)
				if acked {
					t.Fatal("the acknowledgement check ran more than once")
				}
				result, subject, err, ran := finesRunTool(t, broker, svc, "fine",
					`{"number":"`+fakeFinesAckNumber+`"}`)
				if err != nil {
					t.Fatalf("the acknowledgement call returned an error with code %q", tara.CodeOf(err))
				}
				if !ran {
					t.Fatal("the acknowledgement call succeeded without running its handler")
				}
				if subject.ID != testSubjectCode {
					t.Fatal("the acknowledgement call acted as a different subject")
				}
				taratest.RequireJSON(t, "the acknowledgement result", result,
					`{"confirmed":"received","fine":{"trahviteateNr":"`+fakeFinesAckNumber+
						`","trahvStaatusEnum":"TASUMATA"}}`)
				acks := f.acknowledgements()
				if len(acks) != 1 {
					t.Fatalf("the portal received %d acknowledgement(s), want 1", len(acks))
				}
				if acks[0].Path != fakeFinesReceivedPath || acks[0].Number != fakeFinesAckNumber {
					t.Fatal("the acknowledgement did not go to received with the fine number")
				}
				if n := f.countOriginMethodPath(f.origin, http.MethodPut, fakeFinesNotedPath); n != 0 {
					t.Fatalf("the lifecycle sent %d note request(s), want 0", n)
				}
				puts := f.requestsTo(f.origin, http.MethodPut, fakeFinesReceivedPath)
				if len(puts) != 1 {
					t.Fatalf("the portal received %d received requests, want 1", len(puts))
				}
				if puts[0].Header.Get("Content-Type") != acceptJSON || puts[0].Header.Get("Accept") != acceptJSON {
					t.Fatal("the acknowledgement request did not carry the portal's JSON headers")
				}
				requireFinesPortalSessionCookie(t, "the acknowledgement request", puts[0], portalSession)
				acked = true
				markAfterCall = len(f.Requests())

			case "recovery":
				st := finesStatusNow(t, broker, label)
				requireStable(t, label, st)
				recs := f.Requests()[markAfterCall:]
				if len(recs) != 2 {
					t.Fatalf("between the call and recovery the run made %d request(s), want the probe and the recovery check", len(recs))
				}
				for _, rec := range recs {
					if rec.Origin != f.origin || rec.Method != http.MethodGet || rec.Path != "/api/user" {
						t.Fatal("the probe or recovery step made a request other than the portal session check")
					}
				}
				if want := loginProofAt.Add(probeEvery); !recs[0].At.Equal(want) {
					t.Fatal("the Probe maintenance check did not run one nine minute interval after login")
				}
				if recs[1].At.Before(recs[0].At) {
					t.Fatal("the recovery session check ran before the probe")
				}
				if !st.ExpiresAt.Equal(recs[1].At.Add(sessionLife)) {
					t.Fatal("the recovered expiry is not the measured 14 minute estimate from its check")
				}
				for _, rec := range recs {
					requireFinesPortalSessionCookie(t, "a session check", rec, portalSession)
				}
				if f.portalSessionValue() != portalSession {
					t.Fatal("the restart changed the portal session cookie")
				}
				requireWhoami(t, "recovery", broker)

			case "expiry":
				st := finesStatusNow(t, broker, label)
				requireStable(t, label, st)
				if !st.ExpiresAt.After(f.clock.Now()) {
					t.Fatal("the expiry phase left no future bound")
				}
				requireWhoami(t, "expiry", broker)
				requestsAtExp = len(f.Requests())

			case "disable":
				st := finesStatusNow(t, broker, label)
				if st.State != tara.StateDisabled {
					t.Fatalf("state after disable is %q, want disabled", st.State)
				}
				if !acked {
					t.Fatal("the acknowledgement was never exercised before disable")
				}
				if got := len(f.Requests()); got != requestsAtExp {
					t.Fatalf("after the expiry check the run made %d further portal request(s), want none", got-requestsAtExp)
				}
			}
		},
	}
}
