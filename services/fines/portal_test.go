package fines

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// countingPortalIO records whether a binding preparation touched the portal:
// the SMIT chain needs no portal operation before the provider runs.
type countingPortalIO struct{ calls int }

func (io *countingPortalIO) JSON(context.Context, string, any, any) error {
	io.calls++
	return nil
}

// ruleOrigins collects the origins of a binding's provider rules.
func ruleOrigins(b authn.Binding) []string {
	out := make([]string, 0, len(b.ProviderRoutes))
	for _, r := range b.ProviderRoutes {
		out = append(out, r.Origin)
	}
	return out
}

// TestFinesManifest checks the catalog entry of the warning fines portal:
// category state at order 20, the SMIT binding that declares its extra host
// (autentimine.smit.ee) and carries no GovSSO twelve-hour cap, Probe
// maintenance every nine minutes with the measured fourteen-minute estimate,
// and the SESSION cookie declared on the exact fines host. The policy must
// pass tara.ValidatePolicy and the whole plugin must pass service.Compile.
func TestFinesManifest(t *testing.T) {
	plug := Plugin()
	if plug == nil {
		t.Fatal("fines: Plugin returned nil")
	}
	svc, ok := plug.(*Service)
	if !ok {
		t.Fatalf("fines: Plugin returned %T, want the concrete *Service", plug)
	}
	if got := plug.Name(); got != "fines" {
		t.Errorf("Name = %q, want %q", got, "fines")
	}
	if got := plug.Title(); got != "Hoiatustrahvid" {
		t.Errorf("Title = %q, want %q", got, "Hoiatustrahvid")
	}

	m := plug.Manifest()
	if m.Category != "state" {
		t.Errorf("Category = %q, want %q", m.Category, "state")
	}
	if m.Order != 20 {
		t.Errorf("Order = %d, want 20", m.Order)
	}
	if m.Icon != "car" {
		t.Errorf("Icon = %q, want %q", m.Icon, "car")
	}

	sess := m.Policy.Session
	if sess.Mode != tara.Probe {
		t.Errorf("Session.Mode = %d, want tara.Probe", sess.Mode)
	}
	if sess.Every != 9*time.Minute {
		t.Errorf("Session.Every = %v, want 9m", sess.Every)
	}
	if sess.Estimate != 14*time.Minute {
		t.Errorf("Session.Estimate = %v, want the measured 14m session lifetime", sess.Estimate)
	}
	if sess.Margin != 0 {
		t.Errorf("Session.Margin = %v, want 0 (Probe never refreshes)", sess.Margin)
	}
	if sess.MaxAge != 0 {
		t.Errorf("Session.MaxAge = %v, want 0 (the SMIT route has no cap)", sess.MaxAge)
	}

	cookies := m.Policy.Cookies
	if len(cookies) != 1 {
		t.Fatalf("Cookies has %d rules, want exactly 1", len(cookies))
	}
	c := cookies[0]
	if c.Name != "SESSION" || c.Path != "/" || c.Domain != "hoiatustrahv.politsei.ee" || !c.Required {
		t.Errorf("cookie rule = {Name:%q Path:%q Domain:%q Required:%v}, want SESSION at / on the exact fines host, required",
			c.Name, c.Path, c.Domain, c.Required)
	}

	bindings := m.Policy.Login.Bindings
	if len(bindings) != 1 {
		t.Fatalf("Login.Bindings has %d entries, want exactly 1", len(bindings))
	}
	b := bindings[0]
	if b.Key != "smit" {
		t.Errorf("binding Key = %q, want %q", b.Key, "smit")
	}
	if b.Provider == nil {
		t.Fatal("binding has no provider")
	}
	if got := b.Provider.ID(); got != "govsso" {
		t.Errorf("provider ID = %q, want %q", got, "govsso")
	}
	if b.MaxAge != 0 {
		t.Errorf("binding MaxAge = %v, want 0: the SMIT route never passes through GovSSO", b.MaxAge)
	}
	if want := []authn.Method{authn.MethodSmartIDQR, authn.MethodMobileID, authn.MethodIDCard}; !reflect.DeepEqual(b.Allowed, want) {
		t.Errorf("binding Allowed = %v, want %v", b.Allowed, want)
	}

	// The SMIT route declares only its own extra host besides TARA, and never
	// the GovSSO host.
	wantRules := []string{"https://tara.ria.ee", "https://autentimine.smit.ee"}
	if got := ruleOrigins(b); !reflect.DeepEqual(got, wantRules) {
		t.Errorf("provider rule origins = %v, want %v", got, wantRules)
	}

	// The start of the chain is the service's own LoginStart, handed out by
	// Prepare without a single portal operation.
	if b.Prepare == nil {
		t.Fatal("binding has no Prepare")
	}
	io := &countingPortalIO{}
	start, err := b.Prepare(context.Background(), io, authn.Offer{
		Binding: b.Key, Provider: b.Provider.ID(), Method: authn.MethodSmartIDQR,
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if io.calls != 0 {
		t.Errorf("Prepare made %d portal calls, want 0", io.calls)
	}
	if start.Redirect != svc.LoginStart() {
		t.Errorf("start Redirect = %q, want the service LoginStart %q", start.Redirect, svc.LoginStart())
	}

	if err := tara.ValidatePolicy(m.Policy, svc.Origin()); err != nil {
		t.Errorf("ValidatePolicy: %v", err)
	}
	if _, err := service.Compile([]service.Provider{plug}); err != nil {
		t.Errorf("service.Compile: %v", err)
	}
}

// TestFinesCookieFollowsOrigin checks that the cookie domain is derived from
// the concrete service, not hard-coded: a service built on another host
// declares SESSION on that host instead, and the policy still validates.
func TestFinesCookieFollowsOrigin(t *testing.T) {
	svc := New(Options{Origin: "https://fines.example"})
	m := svc.Manifest()
	if len(m.Policy.Cookies) != 1 {
		t.Fatalf("Cookies has %d rules, want exactly 1", len(m.Policy.Cookies))
	}
	if got := m.Policy.Cookies[0].Domain; got != "fines.example" {
		t.Errorf("cookie Domain = %q, want %q", got, "fines.example")
	}
	if err := tara.ValidatePolicy(m.Policy, svc.Origin()); err != nil {
		t.Errorf("ValidatePolicy on the custom origin: %v", err)
	}
}

// finesTransport answers the portal's user check in memory, so the real core
// runs against the injected clock without a listener or network request. Every
// request is counted; an unexpected request is refused instead of forwarded.
type finesTransport struct {
	requests atomic.Int64
}

func (tr *finesTransport) count() int64 { return tr.requests.Load() }

func (tr *finesTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r == nil || r.URL == nil {
		return nil, fmt.Errorf("unexpected empty request")
	}
	if r.Method != http.MethodGet || r.URL.Hostname() != "hoiatustrahv.politsei.ee" || r.URL.Path != "/api/user" {
		return nil, fmt.Errorf("unexpected request method or path")
	}
	tr.requests.Add(1)
	body := `{"valid":true,"msg":null,"data":{"personalCode":"` + testSubjectCode + `","name":"` + testSubjectName + `"}}`
	return &http.Response{
		Status:        "200 OK",
		StatusCode:    http.StatusOK,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"Content-Type": []string{"application/json"}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       r,
	}, nil
}

// TestFinesEstimatedExpiry checks that the real fines plugin reports no expiry
// on a live check, so the core estimates fourteen minutes from its injected
// clock, and that Probe checks liveness every nine minutes without claiming a
// renewal.
func TestFinesEstimatedExpiry(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	clock := fakeportal.NewFakeClock(start)
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("store.Open returned an error: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	svc := New(Options{})
	tr := &finesTransport{}
	if err := st.SetServiceEnabled(svc.Name(), true, nil); err != nil {
		t.Fatalf("SetServiceEnabled returned an error: %v", err)
	}
	err = st.SaveLogin(store.Principal{ID: testSubjectCode, Name: testSubjectName}, store.Session{
		Service:   svc.Name(),
		UserAgent: tara.DefaultUserAgent,
		Cookies: []store.Cookie{{
			Name:     sessionCookie,
			Value:    "synthetic-session",
			Domain:   "hoiatustrahv.politsei.ee",
			HostOnly: true,
			Path:     sessionPath,
			Secure:   true,
			HTTPOnly: true,
			Expires:  start.Add(48 * time.Hour).Unix(),
		}},
		ExpiresAt:   start.Add(15 * time.Minute).Unix(),
		RefreshedAt: start.Unix(),
		CreatedAt:   start.Unix(),
	})
	if err != nil {
		t.Fatalf("SaveLogin returned an error: %v", err)
	}

	c, err := tara.New(tara.Options{
		Store:     st,
		Services:  []tara.Service{svc},
		Clock:     clock,
		Transport: tr,
		Policies:  map[string]tara.Policy{svc.Name(): svc.Manifest().Policy},
	})
	if err != nil {
		t.Fatalf("tara.New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)

	fakeportal.Eventually(t, func() bool {
		status, err := c.Status(svc.Name())
		return err == nil && status.State == tara.StateConnected
	})
	status, err := c.Status(svc.Name())
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	wantFirst := start.Add(14 * time.Minute)
	if !status.ExpiresAt.Equal(wantFirst) {
		t.Fatalf("recovered expiry is %v after the start, want the 14 minute estimate", status.ExpiresAt.Sub(start))
	}
	if status.ExpiryBasis != "estimated" {
		t.Fatalf("recovered expiry basis = %q, want %q", status.ExpiryBasis, "estimated")
	}
	if !status.RefreshedAt.Equal(start) {
		t.Fatalf("recovery moved the success time to %v after the start", status.RefreshedAt.Sub(start))
	}
	if got := tr.count(); got != 1 {
		t.Fatalf("recovery sent %d live check(s), want 1", got)
	}
	// StateConnected can be visible before the worker has entered its wait and
	// registered the nine-minute Probe timer on the fake clock: wait for the
	// timer registration before moving the clock.
	clock.WaitWaiters(t, 1)

	clock.Advance(9*time.Minute - time.Second)
	fakeportal.Never(t, func() bool { return tr.count() != 1 })
	clock.Advance(time.Second)
	probeAt := clock.Now()
	fakeportal.Eventually(t, func() bool { return tr.count() == 2 })
	wantSecond := probeAt.Add(14 * time.Minute)
	fakeportal.Eventually(t, func() bool {
		status, err := c.Status(svc.Name())
		return err == nil && status.ExpiresAt.Equal(wantSecond)
	})
	status, err = c.Status(svc.Name())
	if err != nil {
		t.Fatalf("Status after the probe returned an error: %v", err)
	}
	if status.ExpiryBasis != "estimated" {
		t.Fatalf("probed expiry basis = %q, want %q", status.ExpiryBasis, "estimated")
	}
	if !status.RefreshedAt.Equal(start) {
		t.Fatalf("a probe moved the success time to %v after the start", status.RefreshedAt.Sub(start))
	}
	if got := tr.count(); got != 2 {
		t.Fatalf("the first probe sent %d live check(s), want 2 in total", got)
	}
}

// sanitizedCookieEvidence is the senior-confirmed Set-Cookie shape of the
// warning fines session cookie from docs/plan/E11-fines.md and sanitized
// capture evidence: SESSION on the exact portal host
// hoiatustrahv.politsei.ee, Secure, Path /. No real value is recorded.
var sanitizedCookieEvidence = struct {
	Name, Host, Domain, Path string
	Secure                   bool
}{
	Name: "SESSION", Host: "hoiatustrahv.politsei.ee",
	Domain: "hoiatustrahv.politsei.ee", Path: "/", Secure: true,
}

// TestFinesCookieEvidence checks that the manifest's declared cookie rule
// matches the sanitized portal evidence.
func TestFinesCookieEvidence(t *testing.T) {
	svc := New(Options{})
	m := svc.Manifest()
	if len(m.Policy.Cookies) != 1 {
		t.Fatalf("Cookies has %d rules, want exactly 1", len(m.Policy.Cookies))
	}
	rule := m.Policy.Cookies[0]
	if rule.Name != sanitizedCookieEvidence.Name ||
		rule.Path != sanitizedCookieEvidence.Path ||
		rule.Domain != sanitizedCookieEvidence.Domain ||
		!rule.Required {
		t.Fatalf("cookie rule does not match the sanitized evidence")
	}
	if !sanitizedCookieEvidence.Secure {
		t.Fatal("sanitized fines cookie evidence lost its Secure flag")
	}
	if svc.Origin() != "https://"+sanitizedCookieEvidence.Host {
		t.Fatalf("service origin %q does not match the sanitized evidence host", svc.Origin())
	}
}
