package eesti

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

// conformanceCases has one case per tool. Every task that adds a tool adds its
// cases here.
func conformanceCases(t *testing.T) []taratest.ToolCase {
	return []taratest.ToolCase{
		{
			Name: "whoami",
			Tool: "whoami",
			Responses: map[string]string{
				"userinfo": taratest.Testdata(t, "userinfo.json"),
			},
		},
		{
			Name: "registers",
			Tool: "registers",
			Responses: map[string]string{
				"userinfo":     taratest.Testdata(t, "userinfo.json"),
				"data_systems": taratest.Testdata(t, "data_systems.json"),
			},
		},
		{
			Name: "data-use",
			Tool: "data_use",
			Responses: map[string]string{
				"userinfo":     taratest.Testdata(t, "userinfo.json"),
				"data_systems": taratest.Testdata(t, "data_systems.json"),
				"usages":       taratest.Testdata(t, "usages.json"),
			},
		},
		{
			Name: "person",
			Tool: "person",
			Responses: map[string]string{
				"userinfo": taratest.Testdata(t, "userinfo.json"),
				"person":   taratest.Testdata(t, "person.json"),
			},
		},
		{
			Name: "documents",
			Tool: "documents",
			Responses: map[string]string{
				"userinfo":  taratest.Testdata(t, "userinfo.json"),
				"documents": taratest.Testdata(t, "documents.json"),
				"licences":  taratest.Testdata(t, "licences.json"),
			},
		},
		{
			Name: "vehicles",
			Tool: "vehicles",
			Responses: map[string]string{
				"userinfo": taratest.Testdata(t, "userinfo.json"),
				"vehicles": taratest.Testdata(t, "vehicles.json"),
			},
		},
		{
			Name: "real-estate",
			Tool: "real_estate",
			Responses: map[string]string{
				"userinfo":   taratest.Testdata(t, "userinfo.json"),
				"properties": taratest.Testdata(t, "properties.json"),
			},
		},
		{
			Name: "health-insurance",
			Tool: "health_insurance",
			Responses: map[string]string{
				"userinfo":            taratest.Testdata(t, "userinfo.json"),
				"insurance":           taratest.Testdata(t, "insurance.json"),
				"ehic":                taratest.Testdata(t, "ehic.json"),
				"dental":              taratest.Testdata(t, "dental.json"),
				"prosthetics":         taratest.Testdata(t, "prosthetics.json"),
				"payout_account":      taratest.Testdata(t, "payout_account.json"),
				"health_certificates": taratest.Testdata(t, "health_certificates.json"),
				"work_ability":        taratest.Testdata(t, "work_ability.json"),
			},
		},
		{
			Name: "notary",
			Tool: "notary",
			Responses: map[string]string{
				"userinfo": taratest.Testdata(t, "userinfo.json"),
				"notary":   taratest.Testdata(t, "notary.json"),
			},
		},
		{
			Name: "sick-leave",
			Tool: "sick_leave",
			Responses: map[string]string{
				"userinfo":   taratest.Testdata(t, "userinfo.json"),
				"sick_leave": taratest.Testdata(t, "sick_leave.json"),
			},
		},
		{
			Name: "tax-debt",
			Tool: "tax_debt",
			Responses: map[string]string{
				"userinfo": taratest.Testdata(t, "userinfo.json"),
				"tax_debt": taratest.Testdata(t, "tax_debt.json"),
			},
		},
	}
}

// conformanceIdentity is the session the suite runs the service methods on.
func conformanceIdentity(t *testing.T) taratest.IdentityCase {
	return taratest.IdentityCase{
		PrincipalID: testSubjectCode,
		Responses: map[string]string{
			"userinfo": taratest.Testdata(t, "userinfo.json"),
			"extend":   "",
		},
	}
}

// TestPortalLifecycle runs the eesti.ee portal on the shared offline lifecycle
// harness: the GovSSO/TARA chain and the portal answer on their exact origins,
// both measured cookies are set and used, the extension rotates the JWT cookie
// and advances the bound, restart recovers with the rotated cookies and the
// citizen guard refuses a company session after restart without reading any
// portal data route.
func TestPortalLifecycle(t *testing.T) {
	taratest.CheckPortal(t, eestiPortalCase)
}

// eestiPortalCase builds one eesti lifecycle fixture on the offline fake. No
// failure message prints a personal code, cookie value or whole struct.
func eestiPortalCase(t *testing.T) taratest.PortalCase {
	t.Helper()
	f := newEestiFake(t)
	svc := New(Options{Origin: f.origin})

	var initialJWT, initialTimur string

	return taratest.PortalCase{
		Plugin: svc,
		Options: tara.Options{
			Clock:      f.clock,
			Transport:  f.Transport(),
			TARABase:   fakeEestiTARAOrigin,
			GovSSOHost: fakeEestiGovSSOHost,
		},
		Login: func(t *testing.T, broker tara.Broker, offer authn.Offer) {
			t.Helper()
			if f == nil || broker == nil {
				t.Fatal("the lifecycle login needs a fixture and a broker")
			}
			eestiLogin(t, f, broker, offer)
			initialJWT = f.latestJWTValue()
			initialTimur = f.latestTimurValue()
			if initialJWT == "" || initialTimur == "" {
				t.Fatal("the login did not issue both declared session cookies")
			}
		},
		Call: func(t *testing.T, broker tara.Broker) {
			t.Helper()
			if f == nil || broker == nil || svc == nil {
				t.Fatal("the lifecycle call needs the fixture, broker and service")
			}
			// The kit judges this result: after login it must succeed, past
			// expiry it may renew or refuse, after revocation it must refuse.
			_, _, _, _ = eestiRunTool(t, broker, svc, "whoami", `{}`)
		},
		Advance: func(t *testing.T, d time.Duration) {
			t.Helper()
			if f == nil {
				t.Fatal("the lifecycle advance needs a fixture")
			}
			if d < 0 {
				t.Fatal("the lifecycle advanced the injected clock backwards")
			}
			f.clock.Advance(d)
		},
		Check: func(t *testing.T, label string, broker tara.Broker) {
			t.Helper()
			if f == nil || broker == nil || svc == nil {
				t.Fatal("the lifecycle check needs the fixture, broker and service")
			}
			requireEestiOnlyOrigins(t, f, f.Requests())
			switch label {
			case "login":
				st := eestiStatusNow(t, broker, label)
				requireEestiIdentity(t, label, st, "SELF")
				if st.ExpiryBasis != "reported" {
					t.Fatalf("the login expiry basis is %q, want reported", st.ExpiryBasis)
				}
				if fakeEestiGovssoTTL >= fakeEestiLoginTTL {
					t.Fatal("the fixture does not make the GovSSO expiry the earlier bound")
				}
				if !st.ExpiresAt.Equal(st.RefreshedAt.Add(fakeEestiGovssoTTL)) {
					t.Fatal("the login expiry is not the earlier of the two userinfo expiries")
				}
				proof := f.requestsTo(f.origin, http.MethodGet, fakeEestiUserinfoPath)
				if len(proof) != 1 {
					t.Fatalf("login made %d userinfo request(s), want 1", len(proof))
				}
				requireEestiBothCookies(t, "the login proof request", proof[0], initialJWT, initialTimur)
				if got := f.countOriginMethodPath(f.origin, http.MethodGet, fakeEestiLoginStartPath); got != 1 {
					t.Fatalf("the login chain requested the portal start %d time(s), want 1", got)
				}
				if got := f.countOriginMethodPath(fakeEestiGovSSOOrigin, http.MethodGet, "/oauth2/auth"); got != 1 {
					t.Fatalf("the login chain reached GovSSO %d time(s), want 1", got)
				}
				if got := f.countOriginMethodPath(fakeEestiTARAOrigin, http.MethodGet, "/auth/init"); got != 1 {
					t.Fatalf("the login chain landed on TARA %d time(s), want 1", got)
				}
				if got := f.countOriginMethodPath(f.origin, http.MethodGet, fakeEestiAuthenticatePath); got != 1 {
					t.Fatalf("the login chain returned to the portal %d time(s), want 1", got)
				}

			case "call":
				st := eestiStatusNow(t, broker, label)
				requireEestiIdentity(t, label, st, "SELF")
				if !st.ExpiresAt.Equal(st.RefreshedAt.Add(fakeEestiGovssoTTL)) {
					t.Fatal("the verified call changed the earlier session bound")
				}
				result, subject, err, ran := eestiRunTool(t, broker, svc, "whoami", `{}`)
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
				if got.PersonalCode != testSubjectCode {
					t.Fatal("whoami returned a different personal code")
				}
				if got.Name != testSubjectName {
					t.Fatalf("whoami name = %q, want %q", got.Name, testSubjectName)
				}

				// A company session is refused by a data tool before any data
				// route is requested, and the session stays connected.
				f.SetUserinfoMode(t, "business")
				guardMark := len(f.Requests())
				result, subject, err, ran = eestiRunTool(t, broker, svc, "person", `{}`)
				if err == nil {
					t.Fatal("the person tool accepted a company session")
				}
				if tara.CodeOf(err) != tara.CodeBadRequest {
					t.Fatalf("the company refusal gave code %q, want %q",
						tara.CodeOf(err), tara.CodeBadRequest)
				}
				if err.Error() != eestiCompanyRefusalText {
					t.Fatal("the company refusal did not give the fixed refusal message")
				}
				if result != nil {
					t.Fatal("the company refusal returned a result")
				}
				if !ran {
					t.Fatal("the company refusal did not reach the guarded handler")
				}
				if subject.ID != testSubjectCode {
					t.Fatal("the company refusal was not for the verified identity")
				}
				guardReqs := f.Requests()[guardMark:]
				if len(guardReqs) != 1 {
					t.Fatalf("the company refusal made %d portal request(s), want 1", len(guardReqs))
				}
				if guardReqs[0].Origin != f.origin || guardReqs[0].Method != http.MethodGet ||
					guardReqs[0].Path != fakeEestiUserinfoPath {
					t.Fatal("the company session read a portal route other than userinfo")
				}
				requireEestiBothCookies(t, "the company refusal request", guardReqs[0], initialJWT, initialTimur)
				if s := eestiStatusNow(t, broker, "after the company refusal"); s.State != tara.StateConnected {
					t.Fatalf("the company refusal left the service in state %q, want connected", s.State)
				}
				f.SetUserinfoMode(t, "citizen")

			case "recovery":
				st := eestiStatusNow(t, broker, label)
				requireEestiIdentity(t, label, st, "")
				if st.ExpiryBasis != "reported" {
					t.Fatalf("the recovered expiry basis is %q, want reported", st.ExpiryBasis)
				}
				if !st.ExpiresAt.Equal(st.RefreshedAt.Add(fakeEestiGovssoTTL)) {
					t.Fatal("the recovered expiry is not the earlier userinfo bound")
				}
				rotatedJWT := f.latestJWTValue()
				if rotatedJWT == "" || rotatedJWT == initialJWT {
					t.Fatal("the Renew maintenance did not rotate the JWTTOKEN cookie")
				}
				if got := f.latestTimurValue(); got != initialTimur {
					t.Fatal("the Renew maintenance did not keep the /timur SESSION cookie")
				}
				all := f.Requests()
				extendIndex := -1
				for i, rec := range all {
					if rec.Origin == f.origin && rec.Method == http.MethodGet && rec.Path == fakeEestiExtendPath {
						if extendIndex != -1 {
							t.Fatal("the Renew maintenance sent more than one extend request")
						}
						extendIndex = i
					}
				}
				if extendIndex == -1 {
					t.Fatal("the Renew maintenance sent no extend request")
				}
				for _, rec := range all[extendIndex+1:] {
					if rec.Origin != f.origin {
						continue
					}
					if val, ok := eestiCookieValues(rec)[jwtCookie]; ok && val != rotatedJWT {
						t.Fatal("a request after rotation carried a stale JWTTOKEN cookie")
					}
				}
				userinfos := f.requestsTo(f.origin, http.MethodGet, fakeEestiUserinfoPath)
				if len(userinfos) < 2 {
					t.Fatal("recovery made no userinfo session check")
				}
				last := userinfos[len(userinfos)-1]
				if !last.At.Equal(f.clock.Now()) {
					t.Fatal("the recovered session was not checked at the recovery instant")
				}
				requireEestiBothCookies(t, "the recovery session check", last, rotatedJWT, initialTimur)

				// After restart the citizen guard still refuses a company
				// session before reading any portal data route.
				f.SetUserinfoMode(t, "business")
				guardMark := len(f.Requests())
				result, subject, err, ran := eestiRunTool(t, broker, svc, "person", `{}`)
				if err == nil {
					t.Fatal("the person tool accepted a company session after restart")
				}
				if tara.CodeOf(err) != tara.CodeBadRequest {
					t.Fatalf("the company refusal after restart gave code %q, want %q",
						tara.CodeOf(err), tara.CodeBadRequest)
				}
				if err.Error() != eestiCompanyRefusalText {
					t.Fatal("the company refusal after restart did not give the fixed refusal message")
				}
				if result != nil {
					t.Fatal("the company refusal after restart returned a result")
				}
				if !ran {
					t.Fatal("the company refusal after restart did not reach the guarded handler")
				}
				if subject.ID != testSubjectCode {
					t.Fatal("the company refusal after restart was not for the verified identity")
				}
				guardReqs := f.Requests()[guardMark:]
				if len(guardReqs) != 1 {
					t.Fatalf("the company refusal after restart made %d portal request(s), want 1", len(guardReqs))
				}
				if guardReqs[0].Origin != f.origin || guardReqs[0].Method != http.MethodGet ||
					guardReqs[0].Path != fakeEestiUserinfoPath {
					t.Fatal("the company session after restart read a portal route other than userinfo")
				}
				requireEestiBothCookies(t, "the post-restart company refusal request", guardReqs[0], rotatedJWT, initialTimur)
				if s := eestiStatusNow(t, broker, "after the post-restart company refusal"); s.State != tara.StateConnected {
					t.Fatalf("the company refusal after restart left the service in state %q, want connected", s.State)
				}
				f.SetUserinfoMode(t, "citizen")

			case "expiry":
				st := eestiStatusNow(t, broker, label)
				requireEestiIdentity(t, label, st, "")
				if !st.ExpiresAt.After(f.clock.Now()) {
					t.Fatal("the expiry phase left no future bound")
				}
				if !st.ExpiresAt.Equal(st.RefreshedAt.Add(fakeEestiGovssoTTL)) {
					t.Fatal("the expiry phase lost the earlier userinfo bound")
				}

			case "disable":
				st := eestiStatusNow(t, broker, label)
				if st.State != tara.StateDisabled {
					t.Fatalf("state after disable is %q, want disabled", st.State)
				}

			default:
				t.Fatalf("unknown lifecycle check label %q", label)
			}
		},
	}
}
