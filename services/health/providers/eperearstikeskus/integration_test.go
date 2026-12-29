package eperearstikeskus

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
	"github.com/EmpiresHQ/tara-broker/testutil/writecheck"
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

func eperLoginAttemptEnd(recs []fakeRequest, start int) int {
	end := start
	for end < len(recs) {
		switch recs[end].Path {
		case qrInitPath, qrRefreshPath, qrStatusPath:
			end++
		default:
			return end
		}
	}
	return end
}

func requireEperOnlyRequests(t *testing.T, f *fakePortal, loginAttempts [][2]int) {
	t.Helper()
	inLoginAttempt := func(index int) bool {
		for _, span := range loginAttempts {
			if index >= span[0] && index < span[1] {
				return true
			}
		}
		return false
	}
	for index, rec := range f.Requests() {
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
			if name == jsessionCookie || name == fakeALBCookie {
				continue
			}
			if name == fakeALBCORSCookie && inLoginAttempt(index) {
				continue
			}
			t.Fatalf("the lifecycle carried an undeclared cookie %q", name)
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
	f.SetNow(clock.Now)
	svc := newService(f.Origin())

	var (
		loginCookie           string
		loginExpiry           time.Time
		loginAttempts         [][2]int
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
			loginStart := len(f.Requests())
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
			end := eperLoginAttemptEnd(f.Requests(), loginStart)
			if end == loginStart {
				t.Fatal("the login made no unscoped QR attempt requests")
			}
			loginAttempts = append(loginAttempts, [2]int{loginStart, end})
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
			requireEperOnlyRequests(t, f, loginAttempts)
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
	var sawQR bool
	for _, offer := range b.Provider.Offers() {
		if offer.Method == authn.MethodSmartIDQR && offer.Surface == authn.SurfaceQRPNG &&
			offer.Input == authn.InputNone {
			sawQR = true
		}
	}
	if !sawQR {
		t.Fatal("the binding does not offer the direct Smart-ID QR picture")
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

type questionEnv struct {
	f     *fakePortal
	clock *fakeportal.FakeClock
	svc   *Service
	core  *tara.Core
	st    *store.Store
}

func newQuestionEnv(t *testing.T) *questionEnv {
	t.Helper()
	f := newFakePortal(t)
	clock := fakeportal.NewFakeClock(time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC))
	f.SetNow(clock.Now)
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("store.Open returned an error: %v", err)
	}
	svc := newService(f.Origin())
	policy := tara.Policy{
		Session: sessionPolicy(),
		Cookies: sessionCookies(),
		Login:   tara.LoginPlan{Bindings: []authn.Binding{svc.loginBinding()}},
	}
	core, err := tara.New(tara.Options{
		Store:     st,
		Services:  []tara.Service{svc},
		Policies:  map[string]tara.Policy{svc.Name(): policy},
		Clock:     clock,
		Transport: f.Transport(),
	})
	if err != nil {
		st.Close()
		t.Fatalf("tara.New returned an error with code %q", tara.CodeOf(err))
	}
	if err := core.Start(); err != nil {
		core.Close()
		st.Close()
		t.Fatalf("Start returned an error with code %q", tara.CodeOf(err))
	}
	if err := core.Enable(portalName, "admin"); err != nil {
		core.Close()
		st.Close()
		t.Fatalf("Enable returned an error with code %q", tara.CodeOf(err))
	}
	t.Cleanup(func() {
		core.Close()
		st.Close()
	})
	beginQRLogin(t, core)
	waitFirstFrame(t, f, core)
	f.Approve()
	clock.AdvanceUntil(t, time.Second, func() bool { return loginOver(loginView(core)) })
	if v := loginView(core); v.State != "done" {
		t.Fatalf("login ended in state %q with code %q, want done", v.State, v.Code)
	}
	fakeportal.Eventually(t, func() bool {
		status, serr := core.Status(portalName)
		return serr == nil && status.State == tara.StateConnected &&
			status.Principal != nil && status.Principal.ID == testOwnerCode
	})
	return &questionEnv{f: f, clock: clock, svc: svc, core: core, st: st}
}

// TestQuestionGrantAudit checks the send_question named write through the real
// router with real grants and audit rows: read-only and sibling tool grants
// dispatch nothing, the matching named write dispatches exactly one SAVE POST
// to general-request separately from the code table POST, and no audit row,
// log or response repeats the synthetic subject or body marker.
func TestQuestionGrantAudit(t *testing.T) {
	env := newQuestionEnv(t)
	const marker = "SYNTHETIC-QUESTION-MARKER-7f3a"
	subject := "Synthetic subject " + marker
	text := "Synthetic question body " + marker
	args := validQuestionArgs("600001", "700001", subject, text)
	writecheck.Check(t, writecheck.Case{
		Plugin:        env.svc,
		Broker:        env.core,
		Store:         env.st,
		Clock:         env.clock,
		PrincipalID:   testOwnerCode,
		Tool:          questionToolName,
		OtherTool:     "doctor",
		Args:          args,
		Outcome:       "ok",
		Marker:        marker,
		Mutations:     func() int { return env.f.Count(opSave) },
		WantMutations: 1,
	})

	if got := env.f.Count(opSave); got != 1 {
		t.Fatalf("the named write made %d SAVE attempt(s), want exactly one", got)
	}
	if got := env.f.Count(opClassificators); got != 1 {
		t.Fatalf("the named write made %d code table POST(s), want exactly one", got)
	}
	var saves []fakeRequest
	classifications := 0
	for _, rec := range env.f.Requests() {
		if rec.Method != http.MethodPost {
			continue
		}
		switch rec.Path {
		case classificatorsPath:
			classifications++
		case qrInitPath, qrRefreshPath, qrStatusPath:
			continue
		case generalRequestPath:
			saves = append(saves, rec)
		default:
			t.Fatalf("the named write sent an unexpected POST to %s", rec.Path)
		}
	}
	if classifications != 1 {
		t.Fatalf("code table POST count = %d, want 1", classifications)
	}
	if len(saves) != 1 {
		t.Fatalf("SAVE POST count = %d, want exactly one separate from the code table POST", len(saves))
	}
	save := saves[0]
	if err := validateQuestionBody(save.Body); err != nil {
		t.Fatalf("the SAVE body is not the exact new-question shape: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(save.Body, &doc); err != nil {
		t.Fatal("the SAVE body is not JSON")
	}
	item := doc["items"].([]any)[0].(map[string]any)
	if doc["mode"] != "SAVE" || item["type"] != "message" || item["typeCodeId"] != float64(101) ||
		item["subject"] != subject || item["content"] != text {
		t.Fatal("the SAVE body did not carry the exact question values")
	}
	if _, ok := item["attachmentList"].([]any); !ok || len(item["attachmentList"].([]any)) != 0 {
		t.Fatal("the SAVE body did not carry an empty attachmentList")
	}

	rows, err := env.st.AuditList(0, 50)
	if err != nil {
		t.Fatal("the audit rows could not be read")
	}
	if len(rows) < 3 {
		t.Fatalf("audit rows = %d, want two denied rows and one authorized call", len(rows))
	}
	if rows[0].Kind != "call" || rows[0].Tool != questionToolName || rows[0].Outcome != "ok" {
		t.Fatal("the newest audit row is not the finished authorized send_question call")
	}
	calls, denied := 0, 0
	for _, row := range rows {
		if row.Service == portalName && row.Tool == questionToolName {
			switch row.Kind {
			case "call":
				calls++
			case "denied":
				denied++
			}
		}
		for _, field := range []string{
			row.Kind, row.Agent, row.Service, row.Tool,
			row.RequestedActor, row.VerifiedActor, row.Outcome,
		} {
			if strings.Contains(field, marker) {
				t.Fatal("an audit field contains the synthetic subject or body marker")
			}
		}
	}
	if calls != 1 || denied != 2 {
		t.Fatalf("question audit rows = %d call(s) and %d denied, want one and two", calls, denied)
	}
}
