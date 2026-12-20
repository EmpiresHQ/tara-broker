package perearst24

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// selfSighting is one staged verified-self observation a scripted client
// received from the plugin.
type selfSighting struct {
	actor tara.Actor
	phone string
}

// scriptedClient is the service-mode client the plugin methods receive in
// these tests: it answers one scripted status and body and records every
// request and every staged self report.
type scriptedClient struct {
	status   int
	body     string
	err      error
	requests []tara.Request
	reports  []selfSighting
}

func (c *scriptedClient) Do(ctx context.Context, req tara.Request) (*tara.Response, error) {
	c.requests = append(c.requests, req)
	if c.err != nil {
		return nil, c.err
	}
	return &tara.Response{Status: c.status, Body: []byte(c.body)}, nil
}

func (c *scriptedClient) ReportSelf(actor tara.Actor, phoneHint string) error {
	c.reports = append(c.reports, selfSighting{actor: actor, phone: phoneHint})
	return nil
}

// configFixture returns the status and body of one entry of testdata/config.json.
func configFixture(t *testing.T, name string) (int, string) {
	t.Helper()
	var all map[string]json.RawMessage
	fakeLoadJSON(t, "config.json", &all)
	raw, ok := all[name]
	if !ok {
		t.Fatalf("testdata/config.json has no %s fixture", name)
	}
	var fixture struct {
		Status int             `json:"status"`
		Body   json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || fixture.Status == 0 || len(fixture.Body) == 0 {
		t.Fatalf("testdata/config.json %s fixture is malformed", name)
	}
	return fixture.Status, string(fixture.Body)
}

// selfConfigWith returns the self config fixture after mutate edits its
// loggedInUser object.
func selfConfigWith(t *testing.T, mutate func(user map[string]json.RawMessage)) string {
	t.Helper()
	_, body := configFixture(t, "self")
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &top); err != nil || top == nil {
		t.Fatal("self config fixture is malformed")
	}
	var user map[string]json.RawMessage
	if err := json.Unmarshal(top["loggedInUser"], &user); err != nil || user == nil {
		t.Fatal("self config loggedInUser fixture is malformed")
	}
	mutate(user)
	updated, err := json.Marshal(user)
	if err != nil {
		t.Fatal("could not build the synthetic loggedInUser")
	}
	top["loggedInUser"] = updated
	out, err := json.Marshal(top)
	if err != nil {
		t.Fatal("could not build the synthetic config")
	}
	return string(out)
}

// requireTestActor compares two actors without printing an identity value.
func requireTestActor(t *testing.T, what string, got, want tara.Actor) {
	t.Helper()
	if got.ID != want.ID {
		t.Errorf("%s reported a different actor id", what)
	}
	if got.Name != want.Name {
		t.Errorf("%s reported a different actor name", what)
	}
	if got.Kind != want.Kind {
		t.Errorf("%s reported a different actor kind", what)
	}
	if got.Relation != want.Relation {
		t.Errorf("%s reported a different actor relation", what)
	}
}

// requireConfigRequest checks the one declared GET /api/config request.
func requireConfigRequest(t *testing.T, what string, c *scriptedClient) {
	t.Helper()
	if len(c.requests) != 1 {
		t.Fatalf("%s made %d request(s), want exactly one config read", what, len(c.requests))
	}
	req := c.requests[0]
	if req.Endpoint != "config" {
		t.Errorf("%s requested endpoint %q, want config", what, req.Endpoint)
	}
	if got := req.Header.Get("Accept"); got != "application/json" {
		t.Errorf("%s Accept = %q, want application/json", what, got)
	}
	if got := req.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("%s Content-Type = %q, want application/json", what, got)
	}
	if got := req.Header.Get("Origin"); got != "" {
		t.Errorf("%s set Origin itself, want the core to derive it", what)
	}
	if len(req.Query) != 0 {
		t.Errorf("%s sent a query, want none", what)
	}
	if len(req.PathArgs) != 0 {
		t.Errorf("%s sent path arguments, want none", what)
	}
	if len(req.Body) != 0 {
		t.Errorf("%s sent a request body, want none", what)
	}
}

// TestConfigIdentity checks the explicit anonymous versus missing semantics of
// the three session reads and the identity they report.
func TestConfigIdentity(t *testing.T) {
	svc := newService(fakePortalOrigin)
	owner := tara.Actor{ID: fakeOwnerCode, Name: "Testi Omanik", Kind: "person", Relation: "SELF"}
	other := tara.Actor{ID: fakeOtherCode, Name: "Vooras Patsient", Kind: "person", Relation: "SELF"}

	anonymousBody := configFixtureBody(t, "anonymous")
	missingUserBody := configFixtureBody(t, "missing_logged_in_user")
	missingPersonBody := configFixtureBody(t, "missing_person_id")
	otherBody := configFixtureBody(t, "other_person")
	selfBody := configFixtureBody(t, "self")
	missingCodeBody := selfConfigWith(t, func(user map[string]json.RawMessage) {
		delete(user, "personalCode")
	})

	type expectation struct {
		expired   bool
		malformed bool
		actor     *tara.Actor
		phone     string
	}
	cases := []struct {
		name string
		body string
		want expectation
	}{
		{name: "null is explicit anonymous", body: anonymousBody, want: expectation{expired: true}},
		{name: "missing loggedInUser is anonymous", body: missingUserBody, want: expectation{expired: true}},
		{name: "empty object is malformed", body: "{}", want: expectation{malformed: true}},
		{name: "error page is malformed", body: `{"error":"unavailable"}`, want: expectation{malformed: true}},
		{name: "missing personId is incomplete", body: missingPersonBody, want: expectation{malformed: true}},
		{name: "missing personalCode is incomplete", body: missingCodeBody, want: expectation{malformed: true}},
		{name: "changed person is reported as that person", body: otherBody, want: expectation{actor: &other, phone: "+3720000001"}},
		{name: "self is the owner", body: selfBody, want: expectation{actor: &owner, phone: "+3720000000"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// CompleteLogin
			cl := &scriptedClient{status: http.StatusOK, body: tc.body}
			actor, expiresAt, err := svc.CompleteLogin(context.Background(), cl)
			switch {
			case tc.want.expired:
				if !errors.Is(err, tara.ErrExpired) {
					t.Fatalf("CompleteLogin() error is not tara.ErrExpired on explicit anonymous config")
				}
				if actor != (tara.Actor{}) || !expiresAt.IsZero() {
					t.Error("CompleteLogin() returned an actor or expiry together with the expiry error")
				}
				requireNoTestReports(t, "CompleteLogin", cl)
			case tc.want.malformed:
				requireMalformedError(t, "CompleteLogin", err)
				if actor != (tara.Actor{}) || !expiresAt.IsZero() {
					t.Error("CompleteLogin() returned an actor or expiry together with the malformed answer")
				}
				requireNoTestReports(t, "CompleteLogin", cl)
			default:
				if err != nil {
					t.Fatalf("CompleteLogin() returned error code %q, want nil", tara.CodeOf(err))
				}
				requireTestActor(t, "CompleteLogin", actor, *tc.want.actor)
				if !expiresAt.IsZero() {
					t.Error("CompleteLogin() returned a non-zero expiry; the core applies the T1 estimate")
				}
				requireTestReport(t, "CompleteLogin", cl, *tc.want.actor, tc.want.phone)
			}
			requireConfigRequest(t, "CompleteLogin", cl)

			// Liveness
			live := &scriptedClient{status: http.StatusOK, body: tc.body}
			expiresAt, err = svc.Liveness(context.Background(), live)
			switch {
			case tc.want.expired:
				if !errors.Is(err, tara.ErrExpired) {
					t.Fatal("Liveness() error is not tara.ErrExpired on explicit anonymous config")
				}
				if !expiresAt.IsZero() {
					t.Error("Liveness() returned an expiry together with the expiry error")
				}
				requireNoTestReports(t, "Liveness", live)
			case tc.want.malformed:
				requireMalformedError(t, "Liveness", err)
				if !expiresAt.IsZero() {
					t.Error("Liveness() returned an expiry together with the malformed answer")
				}
				requireNoTestReports(t, "Liveness", live)
			default:
				if err != nil {
					t.Fatalf("Liveness() returned error code %q, want nil", tara.CodeOf(err))
				}
				if !expiresAt.IsZero() {
					t.Error("Liveness() returned a non-zero expiry; the core applies the T1 estimate")
				}
				requireTestReport(t, "Liveness", live, *tc.want.actor, tc.want.phone)
			}
			requireConfigRequest(t, "Liveness", live)

			// VerifySelf
			verify := &scriptedClient{status: http.StatusOK, body: tc.body}
			actor, err = svc.VerifySelf(context.Background(), verify)
			switch {
			case tc.want.expired:
				if !errors.Is(err, tara.ErrExpired) {
					t.Fatal("VerifySelf() error is not tara.ErrExpired on explicit anonymous config")
				}
				if actor != (tara.Actor{}) {
					t.Error("VerifySelf() returned an actor together with the expiry error")
				}
				requireNoTestReports(t, "VerifySelf", verify)
			case tc.want.malformed:
				requireMalformedError(t, "VerifySelf", err)
				if actor != (tara.Actor{}) {
					t.Error("VerifySelf() returned an actor together with the malformed answer")
				}
				requireNoTestReports(t, "VerifySelf", verify)
			default:
				if err != nil {
					t.Fatalf("VerifySelf() returned error code %q, want nil", tara.CodeOf(err))
				}
				requireTestActor(t, "VerifySelf", actor, *tc.want.actor)
				if actor.ID == owner.ID && tc.want.actor.ID != owner.ID {
					t.Error("VerifySelf() named the owner although config names a different person")
				}
				requireTestReport(t, "VerifySelf", verify, *tc.want.actor, tc.want.phone)
			}
			requireConfigRequest(t, "VerifySelf", verify)
		})
	}
}

// configFixtureBody returns the synthetic body of a testdata/config.json entry.
func configFixtureBody(t *testing.T, name string) string {
	t.Helper()
	status, body := configFixture(t, name)
	if status != http.StatusOK {
		t.Fatalf("testdata/config.json %s fixture status = %d, want 200", name, status)
	}
	return body
}

func requireMalformedError(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s() accepted a malformed config answer", what)
	}
	if errors.Is(err, tara.ErrExpired) {
		t.Errorf("%s() treated a malformed config answer as tara.ErrExpired", what)
	}
	if tara.CodeOf(err) != tara.CodeUpstream {
		t.Errorf("%s() error code = %q, want %q", what, tara.CodeOf(err), tara.CodeUpstream)
	}
	if err.Error() != "upstream_failure: unreadable answer" {
		t.Errorf("%s() error message = %q, want the fixed unreadable answer", what, err.Error())
	}
}

func requireNoTestReports(t *testing.T, what string, c *scriptedClient) {
	t.Helper()
	if len(c.reports) != 0 {
		t.Errorf("%s staged %d self report(s), want none", what, len(c.reports))
	}
}

func requireTestReport(t *testing.T, what string, c *scriptedClient, want tara.Actor, wantPhone string) {
	t.Helper()
	if len(c.reports) != 1 {
		t.Fatalf("%s staged %d self report(s), want exactly one", what, len(c.reports))
	}
	requireTestActor(t, what+" report", c.reports[0].actor, want)
	if c.reports[0].phone != wantPhone {
		t.Errorf("%s phone hint mismatch: got %t, want %t", what, c.reports[0].phone != "", wantPhone != "")
	}
}

// TestCertificOwnerAndPhoneHint checks the owner actor built from the Certific
// config (personalCode, firstName and surname) and that only a valid self
// phoneNumber is offered as an unconfirmed suggestion.
func TestCertificOwnerAndPhoneHint(t *testing.T) {
	svc := newService(fakePortalOrigin)
	owner := tara.Actor{ID: fakeOwnerCode, Name: "Testi Omanik", Kind: "person", Relation: "SELF"}
	_, selfBody := configFixture(t, "self")

	for _, method := range []string{"CompleteLogin", "Liveness", "VerifySelf"} {
		t.Run(method+" valid phone", func(t *testing.T) {
			c := &scriptedClient{status: http.StatusOK, body: selfBody}
			switch method {
			case "CompleteLogin":
				actor, _, err := svc.CompleteLogin(context.Background(), c)
				if err != nil {
					t.Fatalf("CompleteLogin() error code %q, want nil", tara.CodeOf(err))
				}
				requireTestActor(t, "CompleteLogin", actor, owner)
			case "Liveness":
				if _, err := svc.Liveness(context.Background(), c); err != nil {
					t.Fatalf("Liveness() error code %q, want nil", tara.CodeOf(err))
				}
			case "VerifySelf":
				actor, err := svc.VerifySelf(context.Background(), c)
				if err != nil {
					t.Fatalf("VerifySelf() error code %q, want nil", tara.CodeOf(err))
				}
				requireTestActor(t, "VerifySelf", actor, owner)
			}
			requireTestReport(t, method, c, owner, "+3720000000")
			if strings.Contains(c.reports[0].actor.Name, "+") || strings.Contains(c.reports[0].actor.Name, "372") {
				t.Error("the phone number leaked into the actor name")
			}
		})
	}

	// Invalid or absent phone numbers never become a hint and never fail a read.
	for _, tc := range []struct {
		name  string
		value string
	}{
		{name: "no plus", value: `"3720000000"`},
		{name: "leading zero", value: `"+03720000000"`},
		{name: "too short", value: `"+3720000"`},
		{name: "spaces", value: `"+372 000 0000"`},
		{name: "letters", value: `"+372abc00000"`},
		{name: "empty", value: `""`},
		{name: "null", value: `null`},
	} {
		t.Run("invalid phone "+tc.name, func(t *testing.T) {
			body := selfConfigWith(t, func(user map[string]json.RawMessage) {
				user["phoneNumber"] = json.RawMessage(tc.value)
			})
			c := &scriptedClient{status: http.StatusOK, body: body}
			actor, err := svc.VerifySelf(context.Background(), c)
			if err != nil {
				t.Fatalf("VerifySelf() rejected an invalid phone suggestion: code %q", tara.CodeOf(err))
			}
			requireTestActor(t, "VerifySelf", actor, owner)
			requireTestReport(t, "VerifySelf", c, owner, "")
		})
	}
}

// TestPersonIDNeverMatchesCode checks that the actor identity is always the
// exact personalCode, never loggedInUser.id or loggedInUser.personId, and that
// a config missing the code or the patient id is malformed rather than read
// from another field.
func TestPersonIDNeverMatchesCode(t *testing.T) {
	svc := newService(fakePortalOrigin)
	owner := tara.Actor{ID: fakeOwnerCode, Name: "Testi Omanik", Kind: "person", Relation: "SELF"}
	other := tara.Actor{ID: fakeOtherCode, Name: "Vooras Patsient", Kind: "person", Relation: "SELF"}

	checkNeverLocalID := func(t *testing.T, label string, actor tara.Actor) {
		t.Helper()
		for _, id := range []int64{fakeOwnerID, fakeOwnerPersonID, fakeOtherID, fakeOtherPersonID} {
			if actor.ID == strconv.FormatInt(id, 10) {
				t.Errorf("%s used a local user or patient id as the personal code", label)
			}
		}
	}

	t.Run("self fixture", func(t *testing.T) {
		c := &scriptedClient{status: http.StatusOK, body: configFixtureBody(t, "self")}
		actor, err := svc.VerifySelf(context.Background(), c)
		if err != nil {
			t.Fatalf("VerifySelf() error code %q, want nil", tara.CodeOf(err))
		}
		requireTestActor(t, "VerifySelf", actor, owner)
		checkNeverLocalID(t, "VerifySelf", actor)
		requireTestReport(t, "VerifySelf", c, owner, "+3720000000")
	})

	t.Run("other person fixture", func(t *testing.T) {
		c := &scriptedClient{status: http.StatusOK, body: configFixtureBody(t, "other_person")}
		actor, _, err := svc.CompleteLogin(context.Background(), c)
		if err != nil {
			t.Fatalf("CompleteLogin() error code %q, want nil", tara.CodeOf(err))
		}
		requireTestActor(t, "CompleteLogin", actor, other)
		checkNeverLocalID(t, "CompleteLogin", actor)
	})

	t.Run("owner local ids with another personalCode stay another person", func(t *testing.T) {
		body := selfConfigWith(t, func(user map[string]json.RawMessage) {
			user["personalCode"] = json.RawMessage(`"` + fakeOtherCode + `"`)
		})
		c := &scriptedClient{status: http.StatusOK, body: body}
		actor, err := svc.VerifySelf(context.Background(), c)
		if err != nil {
			t.Fatalf("VerifySelf() error code %q, want nil", tara.CodeOf(err))
		}
		if actor.ID != fakeOtherCode {
			t.Error("VerifySelf() reported the owner for a config whose personalCode is another person")
		}
		if actor.ID == owner.ID {
			t.Error("VerifySelf() reused the owner id despite a different personalCode")
		}
	})

	missingCases := []struct {
		name string
		body string
	}{
		{
			name: "personalCode absent with personId present",
			body: selfConfigWith(t, func(user map[string]json.RawMessage) {
				delete(user, "personalCode")
			}),
		},
		{
			name: "personalCode null with personId present",
			body: selfConfigWith(t, func(user map[string]json.RawMessage) {
				user["personalCode"] = json.RawMessage(`null`)
			}),
		},
		{
			name: "personalCode empty with personId present",
			body: selfConfigWith(t, func(user map[string]json.RawMessage) {
				user["personalCode"] = json.RawMessage(`""`)
			}),
		},
		{
			name: "personalCode is the personId digits",
			body: selfConfigWith(t, func(user map[string]json.RawMessage) {
				user["personalCode"] = json.RawMessage(`"` + strconv.Itoa(fakeOwnerPersonID) + `"`)
			}),
		},
		{
			name: "personalCode has the wrong JSON type",
			body: selfConfigWith(t, func(user map[string]json.RawMessage) {
				user["personalCode"] = json.RawMessage(strconv.Itoa(fakeOwnerPersonID) + "000")
			}),
		},
		{
			name: "personId absent with personalCode present",
			body: selfConfigWith(t, func(user map[string]json.RawMessage) {
				delete(user, "personId")
			}),
		},
		{
			name: "personId has the wrong JSON type",
			body: selfConfigWith(t, func(user map[string]json.RawMessage) {
				user["personId"] = json.RawMessage(`"` + strconv.Itoa(fakeOwnerPersonID) + `"`)
			}),
		},
	}
	for _, tc := range missingCases {
		t.Run(tc.name, func(t *testing.T) {
			c := &scriptedClient{status: http.StatusOK, body: tc.body}
			actor, err := svc.VerifySelf(context.Background(), c)
			requireMalformedError(t, "VerifySelf", err)
			if actor != (tara.Actor{}) {
				t.Error("VerifySelf() returned an actor for an incomplete config")
			}
			requireNoTestReports(t, "VerifySelf", c)

			c2 := &scriptedClient{status: http.StatusOK, body: tc.body}
			if _, _, err := svc.CompleteLogin(context.Background(), c2); err == nil || errors.Is(err, tara.ErrExpired) {
				t.Error("CompleteLogin() did not treat the incomplete config as malformed")
			}
			c3 := &scriptedClient{status: http.StatusOK, body: tc.body}
			if _, err := svc.Liveness(context.Background(), c3); err == nil || errors.Is(err, tara.ErrExpired) {
				t.Error("Liveness() did not treat the incomplete config as malformed")
			}
		})
	}
}

// TestSessionPolicy checks the declared lifetime: Passive with the T1
// conservative nine-hour estimate, no Refresher, and no extend endpoint.
func TestSessionPolicy(t *testing.T) {
	p := sessionPolicy()
	if p.Mode != tara.Passive {
		t.Error("session policy mode is not Passive")
	}
	if p.Estimate != 9*time.Hour {
		t.Errorf("session estimate = %v, want the T1 conservative 9h", p.Estimate)
	}
	if p.Margin != 0 || p.Every != 0 {
		t.Error("Passive policy declares a maintenance interval")
	}
	if p.MaxAge != 9*time.Hour {
		t.Errorf("session MaxAge = %v, want the T1 conservative 9h cap", p.MaxAge)
	}
	svc := newService(fakePortalOrigin)
	if _, ok := any(svc).(tara.Refresher); ok {
		t.Error("the service implements Refresher although extend is unmeasured")
	}
	for _, ep := range svc.Endpoints() {
		if strings.Contains(ep.Path, "extend") {
			t.Errorf("endpoint %q calls the unmeasured extend route", ep.Name)
		}
	}
	policy := tara.Policy{
		Login:   tara.LoginPlan{Bindings: []authn.Binding{svc.loginBinding()}},
		Session: p,
	}
	if err := tara.ValidatePolicy(policy, svc.Origin()); err != nil {
		t.Errorf("ValidatePolicy() rejected the portal policy: %v", err)
	}
}
