package eperearstikeskus

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

func eperRunTool(t *testing.T, broker tara.Broker, svc *Service, tool, args string) (any, tara.Actor, error, bool) {
	t.Helper()
	if broker == nil || svc == nil {
		t.Fatal("eperRunTool needs a broker and the service")
	}
	var handler service.Handler
	for _, candidate := range svc.Tools() {
		if candidate.Name == tool {
			handler = candidate.Handler
			break
		}
	}
	if handler == nil {
		t.Fatalf("the service has no tool %q", tool)
	}
	ran := false
	wrapped := func(ctx context.Context, op *tara.Op) (any, error) {
		ran = true
		return handler(ctx, op, json.RawMessage(args))
	}
	result, subject, err := broker.Run(context.Background(), svc.Name(), "",
		tara.RunHooks{ToolName: tool}, wrapped)
	return result, subject, err, ran
}

func requireEperOnlyRequests(t *testing.T, f *fakePortal) {
	t.Helper()
	for _, rec := range f.Requests() {
		switch rec.Path {
		case qrInitPath, qrRefreshPath, qrStatusPath:
			if rec.Method != http.MethodPost {
				t.Fatalf("the lifecycle sent %s %s, want POST", rec.Method, rec.Path)
			}
			if string(rec.Body) != fakeQRBody {
				t.Fatal("a QR request did not send the measured init body")
			}
		case contextPath:
			if rec.Method != http.MethodGet {
				t.Fatalf("the lifecycle sent %s %s, want GET", rec.Method, rec.Path)
			}
		default:
			t.Fatalf("the lifecycle sent an undeclared portal request %s %s", rec.Method, rec.Path)
		}
		for _, name := range headerCookieNames(rec.Header.Get("Cookie")) {
			if name != jsessionCookie {
				t.Fatalf("the lifecycle carried an undeclared cookie %q", name)
			}
		}
	}
}

// TestPortalLifecycle runs the full offline lifecycle of the registered
// portal: Smart-ID QR through the local fake, cookie promotion, a verified
// doctor call, restart over the saved host-only cookie, passive expiry,
// re-login, upstream revocation and disable.
func TestPortalLifecycle(t *testing.T) {
	m := Plugin().Manifest()
	if len(m.Policy.Login.Bindings) == 0 {
		t.Fatal("the portal manifest declares no login binding")
	}
	taratest.CheckPortal(t, eperPortalCase)
}

func eperPortalCase(t *testing.T) taratest.PortalCase {
	t.Helper()
	f := newFakePortal(t)
	clock := fakeportal.NewFakeClock(time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC))
	svc := newService(f.Origin())

	var (
		loginCookie           string
		loginExpiry           time.Time
		requestsBeforeRestart int
		requestsAfterRecovery int
	)

	statusNow := func(t *testing.T, broker tara.Broker, what string) tara.Status {
		t.Helper()
		st, err := broker.Status(portalName)
		if err != nil {
			t.Fatalf("%s: Status returned an error with code %q", what, tara.CodeOf(err))
		}
		return st
	}

	return taratest.PortalCase{
		Plugin: svc,
		Options: tara.Options{
			Clock:     clock,
			Transport: f.Transport(),
		},
		Login: func(t *testing.T, broker tara.Broker, offer authn.Offer) {
			t.Helper()
			if offer.Binding != bindingKey || offer.Provider != "direct" ||
				offer.Method != authn.MethodSmartIDQR || offer.Input != authn.InputNone ||
				offer.Surface != authn.SurfaceQRPNG {
				t.Fatal("the lifecycle offer is not the direct Smart-ID QR picture")
			}
			id, err := broker.BeginLogin(portalName, tara.LoginOptions{
				Binding: offer.Binding,
				Method:  offer.Method,
			})
			if err != nil {
				t.Fatalf("BeginLogin returned an error with code %q", tara.CodeOf(err))
			}
			if id == "" {
				t.Fatal("BeginLogin returned an empty attempt id")
			}
			fakeportal.Eventually(t, func() bool {
				v := broker.Login(portalName)
				return f.Count(opInit) >= 1 && v.State == "pending" && v.QRPNG != ""
			})
			f.Approve()
			clock.AdvanceUntil(t, time.Second, func() bool {
				v := broker.Login(portalName)
				return v.State == "done" || v.State == "failed"
			})
			if v := broker.Login(portalName); v.State != "done" {
				t.Fatalf("the login ended in state %q with code %q, want done", v.State, v.Code)
			}
			fakeportal.Eventually(t, func() bool {
				st, serr := broker.Status(portalName)
				return serr == nil && st.State == tara.StateConnected &&
					st.Principal != nil && st.Principal.ID == testOwnerCode && !st.ExpiresAt.IsZero()
			})
		},
		Call: func(t *testing.T, broker tara.Broker) {
			t.Helper()
			// The kit judges this result: after login it must succeed, past
			// the passive expiry and after revocation it must be refused as
			// not_connected.
			_, _, _, _ = eperRunTool(t, broker, svc, "doctor", `{}`)
		},
		Advance: func(t *testing.T, d time.Duration) {
			t.Helper()
			if d < 0 {
				t.Fatal("the lifecycle advanced the injected clock backwards")
			}
			clock.Advance(d)
			requestsBeforeRestart = len(f.Requests())
		},
		Check: func(t *testing.T, label string, broker tara.Broker) {
			t.Helper()
			requireEperOnlyRequests(t, f)
			switch label {
			case "login":
				st := statusNow(t, broker, label)
				if st.State != tara.StateConnected {
					t.Fatalf("state at login is %q, want connected", st.State)
				}
				if st.Principal == nil || st.Principal.ID != testOwnerCode ||
					st.Principal.Kind != "person" || st.Principal.Relation != "SELF" {
					t.Fatal("the connected service does not report the verified self principal")
				}
				if st.ExpiryBasis != "estimated" ||
					!st.ExpiresAt.Equal(clock.Now().Add(sessionEstimate)) {
					t.Fatal("the connected expiry is not the local four-minute Passive estimate")
				}
				loginExpiry = st.ExpiresAt
				if f.Count(opInit) != 1 {
					t.Fatalf("login made %d init request(s), want 1", f.Count(opInit))
				}
				if f.Count(opContext) < 2 {
					t.Fatal("login did not prove the session context twice")
				}
				recs := f.Requests()
				if len(recs) == 0 || recs[0].Path != qrInitPath ||
					recs[0].Method != http.MethodPost || string(recs[0].Body) != fakeQRBody {
					t.Fatal("the login did not start with the measured QR init")
				}
				sawInit := false
				for _, rec := range recs {
					if rec.Path == qrInitPath {
						sawInit = true
						continue
					}
					if !sawInit {
						continue
					}
					value, ok := headerCookie(rec.Header.Get("Cookie"), jsessionCookie)
					if !ok || value == "" {
						t.Fatalf("login request %s did not carry the promoted JSESSIONID", rec.Path)
					}
					if loginCookie == "" {
						loginCookie = value
					} else if value != loginCookie {
						t.Fatal("the session cookie changed during login")
					}
				}
				if loginCookie == "" {
					t.Fatal("login never used the promoted JSESSIONID")
				}

			case "call":
				st := statusNow(t, broker, label)
				if st.State != tara.StateConnected || st.Principal == nil || st.Principal.ID != testOwnerCode {
					t.Fatal("the service is not connected to the verified owner during the call")
				}
				if !st.ExpiresAt.Equal(loginExpiry) {
					t.Fatal("the Passive session expiry moved during a verified call")
				}
				callStart := len(f.Requests())
				result, subject, err, ran := eperRunTool(t, broker, svc, "doctor", `{}`)
				if err != nil {
					t.Fatalf("doctor returned an error with code %q", tara.CodeOf(err))
				}
				if !ran || subject.ID != testOwnerCode {
					t.Fatal("doctor did not run for the verified owner")
				}
				taratest.RequireJSON(t, "the doctor result", result,
					`{"gpId":"600001","name":"Test Doctor","profession":"Test profession",`+
						`"speciality":"Test speciality","registerId":"700001","registerCode":"TST001"}`)
				recs := f.Requests()
				if callStart < 0 || callStart >= len(recs) {
					t.Fatal("doctor made no session context request")
				}
				foundContext := false
				for _, rec := range recs[callStart:] {
					if rec.Path != contextPath {
						continue
					}
					value, ok := headerCookie(rec.Header.Get("Cookie"), jsessionCookie)
					if !ok || value != loginCookie {
						t.Fatal("the doctor context check did not carry the promoted JSESSIONID")
					}
					foundContext = true
				}
				if !foundContext {
					t.Fatal("doctor made no session context request")
				}

			case "recovery":
				st := statusNow(t, broker, label)
				if st.State != tara.StateConnected ||
					st.Principal == nil || st.Principal.ID != testOwnerCode {
					t.Fatal("the service did not recover as the verified owner")
				}
				if !st.ExpiresAt.Equal(loginExpiry) {
					t.Fatal("Passive recovery changed the bounded expiry")
				}
				if f.Count(opInit) != 1 {
					t.Fatal("restart started a new login")
				}
				recs := f.Requests()
				if requestsBeforeRestart < 0 || requestsBeforeRestart > len(recs) {
					t.Fatal("the pre-restart request boundary is outside the recorded requests")
				}
				foundContext := false
				for _, rec := range recs[requestsBeforeRestart:] {
					if rec.Path != contextPath {
						continue
					}
					value, ok := headerCookie(rec.Header.Get("Cookie"), jsessionCookie)
					if !ok || value != loginCookie {
						t.Fatal("a recovery context check did not carry the persisted JSESSIONID")
					}
					foundContext = true
				}
				if !foundContext {
					t.Fatal("recovery made no session context check")
				}

				result, subject, err, ran := eperRunTool(t, broker, svc, "doctor", `{}`)
				if err != nil {
					t.Fatalf("recovery doctor returned an error with code %q", tara.CodeOf(err))
				}
				if !ran || subject.ID != testOwnerCode || result == nil {
					t.Fatal("recovery doctor did not run for the verified owner")
				}
				taratest.RequireJSON(t, "the recovery doctor result", result,
					`{"gpId":"600001","name":"Test Doctor","profession":"Test profession",`+
						`"speciality":"Test speciality","registerId":"700001","registerCode":"TST001"}`)
				requestsAfterRecovery = len(f.Requests())

			case "expiry":
				st := statusNow(t, broker, label)
				if st.State != tara.StateNotConnected {
					t.Fatalf("state after the passive budget is %q, want not_connected", st.State)
				}
				if st.Reason != "expired" {
					t.Fatalf("expiry reason is %q, want expired", st.Reason)
				}
				if !st.ExpiresAt.IsZero() {
					t.Fatal("the expired session kept a future expiry")
				}
				if got := len(f.Requests()); got != requestsAfterRecovery {
					t.Fatalf("the passive expiry made %d further portal request(s), want none",
						got-requestsAfterRecovery)
				}

			case "disable":
				st := statusNow(t, broker, label)
				if st.State != tara.StateDisabled {
					t.Fatalf("state after disable is %q, want disabled", st.State)
				}
			}
		},
	}
}

// TestFullDirectLogin completes the QR login on the local fake and checks the
// manifest and wire requests: one direct QR binding with no provider origin,
// and only the native portal routes on the portal origin.
func TestFullDirectLogin(t *testing.T) {
	f := newFakePortal(t)
	c, clock, _ := newLoginCoreStore(t, f)
	beginQRLogin(t, c)
	waitFirstFrame(t, f, c)
	f.Approve()
	clock.AdvanceUntil(t, time.Second, func() bool { return loginOver(loginView(c)) })
	if v := loginView(c); v.State != "done" {
		t.Fatalf("login ended in state %q with code %q, want done", v.State, v.Code)
	}

	m := Plugin().Manifest()
	if len(m.Policy.Login.Bindings) != 1 {
		t.Fatalf("manifest has %d binding(s), want 1", len(m.Policy.Login.Bindings))
	}
	b := m.Policy.Login.Bindings[0]
	if b.Provider == nil || b.Provider.ID() != "direct" {
		t.Fatal("the binding is not the direct provider")
	}
	if len(b.ProviderRoutes) != 0 {
		t.Fatal("the direct binding declares a non-native provider origin")
	}
	offers := b.Provider.Offers()
	if len(offers) != 1 || offers[0].Method != authn.MethodSmartIDQR ||
		offers[0].Surface != authn.SurfaceQRPNG || offers[0].Input != authn.InputNone {
		t.Fatal("the binding does not offer only the direct Smart-ID QR picture")
	}

	recs := f.Requests()
	if len(recs) == 0 || recs[0].Path != qrInitPath {
		t.Fatal("the login did not start on the native portal QR init route")
	}
	sawInit := false
	for _, rec := range recs {
		switch rec.Path {
		case qrInitPath:
			sawInit = true
		case qrRefreshPath, qrStatusPath:
			if !sawInit {
				t.Fatal("a QR call ran before the native init")
			}
		case contextPath:
			if len(rec.Body) != 0 {
				t.Fatal("the session context read sent a body")
			}
		default:
			t.Fatalf("the login sent an undeclared request %s", rec.Path)
		}
		if strings.Contains(rec.Path, "://") {
			t.Fatal("a request path carried an origin")
		}
	}
	if f.Count(opInit) != 1 || f.Count(opContext) < 2 || f.DataCalls() != 0 {
		t.Fatal("the direct login did not use only the portal login and context routes")
	}
	status, err := c.Status(portalName)
	if err != nil || status.State != tara.StateConnected ||
		status.Principal == nil || status.Principal.ID != testOwnerCode {
		t.Fatal("the direct login did not connect the verified owner")
	}
}
