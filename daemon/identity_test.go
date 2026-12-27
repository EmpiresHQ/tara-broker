package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/dashboard"
	"github.com/EmpiresHQ/tara-broker/providers/govsso"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/services/health"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The synthetic values of the identity end-to-end tests. None of them is ever
// printed in a failure message: personal codes, phone numbers, tokens and
// cookies are secrets even when the portal is a fake.
const (
	// idOwnerPhone is the Mobile-ID phone the owner confirms for the known
	// owner.
	idOwnerPhone = "+37250000011"
	// idNamesakeCode is a different person with the same name as the owner.
	idNamesakeCode = "39001020000"

	// The distinguishable names the second portal reports for the same two
	// personal codes as the first portal.
	idSecondOwnerName = "Mari Teine"
	idSecondChildName = "Jaan Teine"
	idSecondProvider  = "identity-test-provider"
	idSecondBinding   = "second-local"

	// The labels of the tokens the tests issue.
	idSelfTokenLabel     = "identity-self"
	idChildTokenLabel    = "identity-child"
	idSecondChildLabel   = "identity-second-child"
	idSelfOnlyChildLabel = "identity-selfonly-child"
	idSelfOnlySelfLabel  = "identity-selfonly-self"
)

// idRevisionField reads the hidden revision input of the login-details page.
var idRevisionField = regexp.MustCompile(`name="revision" value="([0-9]+)"`)

// identityCaptureTransport records the form bodies of Mobile-ID init requests
// before handing them to the fake portal. It lets a test assert that the broker
// sent the stored personal code and the confirmed phone without ever printing
// either value.
type identityCaptureTransport struct {
	base http.RoundTripper
	mu   sync.Mutex
	mids []url.Values
}

func (c *identityCaptureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req != nil && req.Method == http.MethodPost && req.URL != nil &&
		req.URL.Path == "/auth/mid/init" && req.Body != nil {
		raw, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err == nil {
			if form, perr := url.ParseQuery(string(raw)); perr == nil {
				c.mu.Lock()
				c.mids = append(c.mids, form)
				c.mu.Unlock()
			}
		}
		req.Body = io.NopCloser(bytes.NewReader(raw))
	}
	return c.base.RoundTrip(req)
}

// midForms returns copies of the recorded Mobile-ID init forms.
func (c *identityCaptureTransport) midForms() []url.Values {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]url.Values, len(c.mids))
	for i, form := range c.mids {
		copied := make(url.Values, len(form))
		for k, v := range form {
			copied[k] = append([]string(nil), v...)
		}
		out[i] = copied
	}
	return out
}

// reset forgets the recorded forms.
func (c *identityCaptureTransport) reset() {
	c.mu.Lock()
	c.mids = nil
	c.mu.Unlock()
}

// identityURLRecorder records every dashboard request URL and redirect target,
// so a test can scan the browser's URLs for values that must not be there.
type identityURLRecorder struct {
	base http.RoundTripper
	mu   sync.Mutex
	seen []string
}

func (r *identityURLRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := r.base.RoundTrip(req)
	r.mu.Lock()
	if req != nil && req.URL != nil {
		r.seen = append(r.seen, req.URL.String())
	}
	if resp != nil {
		if loc := resp.Header.Get("Location"); loc != "" {
			r.seen = append(r.seen, loc)
		}
	}
	r.mu.Unlock()
	return resp, err
}

// texts returns copies of the recorded URLs and redirect targets.
func (r *identityURLRecorder) texts() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.seen...)
}

// identitySelfOnly is a portal plugin that implements tara.Service and Tools
// but not tara.IdentityService: it can only act as the principal and never
// discovers represented people. It stands for a self-only portal of the
// catalog.
type identitySelfOnly struct {
	inner *health.Service
	name  string
	title string
}

func (s identitySelfOnly) Name() string  { return s.name }
func (s identitySelfOnly) Title() string { return s.title }
func (s identitySelfOnly) Origin() string {
	return s.inner.Origin()
}
func (s identitySelfOnly) Endpoints() []tara.Endpoint { return s.inner.Endpoints() }
func (s identitySelfOnly) CompleteLogin(ctx context.Context, c tara.Client) (tara.Actor, time.Time, error) {
	return s.inner.CompleteLogin(ctx, c)
}
func (s identitySelfOnly) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	return s.inner.Liveness(ctx, c)
}
func (s identitySelfOnly) Refresh(ctx context.Context, c tara.Client) (time.Time, error) {
	return s.inner.Refresh(ctx, c)
}

// Tools leaves stored-read tools out: identitySelfOnly is not a tara.CareSource.
func (s identitySelfOnly) Tools() []service.Tool { return withoutStoredReadTools(s.inner.Tools()) }
func (s identitySelfOnly) Manifest() service.Manifest {
	return s.inner.Manifest()
}

// identityTestProvider is a distinct authn.Provider for the second portal. The
// core and the manifest see a provider of its own; it records the inputs the
// broker hands to it and then delegates the fake portal's protocol to the
// GovSSO provider.
type identityTestProvider struct {
	id         string
	bindingKey string
	inner      authn.Provider
	innerKey   string

	mu       sync.Mutex
	received []identityProviderInput
}

// identityProviderInput is one Inputs call the test provider received.
type identityProviderInput struct {
	method authn.Method
	input  authn.Input
}

func (p *identityTestProvider) ID() string { return p.id }

func (p *identityTestProvider) Offers() []authn.Offer {
	return []authn.Offer{
		{
			Binding: p.bindingKey, Provider: p.id, Method: authn.MethodSmartIDQR,
			Input: authn.InputNone, Surface: authn.SurfaceQRLink,
		},
		{
			Binding: p.bindingKey, Provider: p.id, Method: authn.MethodMobileID,
			Input: authn.InputPhoneAndCode, Surface: authn.SurfaceCompare, StoredPush: true,
		},
		{
			Binding: p.bindingKey, Provider: p.id, Method: authn.MethodIDCard,
			Input: authn.InputNone, Surface: authn.SurfaceNone, LocalCard: true,
		},
	}
}

func (p *identityTestProvider) Run(ctx context.Context, rt authn.Runtime, offer authn.Offer, start authn.Start) (authn.Proof, error) {
	if offer.Provider != p.id || offer.Binding != p.bindingKey {
		return authn.Proof{}, errors.New("identity test provider: foreign offer")
	}
	if rt == nil {
		return authn.Proof{}, errors.New("identity test provider: no runtime")
	}
	wrapped := &identityInputRuntime{Runtime: rt, provider: p, method: offer.Method}
	delegated := offer
	delegated.Provider = p.inner.ID()
	delegated.Binding = p.innerKey
	return p.inner.Run(ctx, wrapped, delegated, start)
}

func (p *identityTestProvider) record(method authn.Method, in authn.Input) {
	p.mu.Lock()
	p.received = append(p.received, identityProviderInput{method: method, input: in})
	p.mu.Unlock()
}

func (p *identityTestProvider) inputs() []identityProviderInput {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]identityProviderInput(nil), p.received...)
}

func (p *identityTestProvider) reset() {
	p.mu.Lock()
	p.received = nil
	p.mu.Unlock()
}

// identityInputRuntime records the Inputs the delegated provider asks for.
type identityInputRuntime struct {
	authn.Runtime
	provider *identityTestProvider
	method   authn.Method
}

func (r *identityInputRuntime) Inputs(ctx context.Context) (authn.Input, error) {
	in, err := r.Runtime.Inputs(ctx)
	if err != nil {
		return in, err
	}
	r.provider.record(r.method, in)
	return in, nil
}

// identitySecondPortal is the second fake portal: the health plugin under its
// own name and title, with a manifest that declares the distinct test-local
// provider and with distinguishable names for the same personal codes.
type identitySecondPortal struct {
	*health.Service
	// ReadCare shadows the promoted method so this injected wrapper is not a
	// second tara.CareSource.
	ReadCare struct{}
	provider *identityTestProvider
	binding  authn.Binding
}

func newIdentitySecondPortal(inner *health.Service) *identitySecondPortal {
	base := govsso.Bind(govsso.Config{
		Start:      inner.LoginStart,
		ExtraHosts: inner.LoginHosts(),
		ViaGovSSO:  true,
	})
	prov := &identityTestProvider{
		id:         idSecondProvider,
		bindingKey: idSecondBinding,
		inner:      base.Provider,
		innerKey:   base.Key,
	}
	binding := base
	binding.Key = idSecondBinding
	binding.Provider = prov
	return &identitySecondPortal{Service: inner, provider: prov, binding: binding}
}

func (s *identitySecondPortal) Name() string  { return "second" }
func (s *identitySecondPortal) Title() string { return "Second portal" }

// Tools leaves stored-read tools out: this wrapper is not a tara.CareSource.
func (s *identitySecondPortal) Tools() []service.Tool {
	return withoutStoredReadTools(s.Service.Tools())
}

func (s *identitySecondPortal) Manifest() service.Manifest {
	m := s.Service.Manifest()
	m.Policy.Login.Bindings = []authn.Binding{s.binding}
	return m
}

func (s *identitySecondPortal) rename(actor tara.Actor) tara.Actor {
	switch actor.ID {
	case e2eOwnerCode:
		actor.Name = idSecondOwnerName
	case e2eChildCode:
		actor.Name = idSecondChildName
	}
	return actor
}

func (s *identitySecondPortal) CompleteLogin(ctx context.Context, c tara.Client) (tara.Actor, time.Time, error) {
	actor, expires, err := s.Service.CompleteLogin(ctx, c)
	if err != nil {
		return actor, expires, err
	}
	return s.rename(actor), expires, nil
}

func (s *identitySecondPortal) Current(ctx context.Context, c tara.Client) (tara.Actor, error) {
	actor, err := s.Service.Current(ctx, c)
	if err != nil {
		return actor, err
	}
	return s.rename(actor), nil
}

func (s *identitySecondPortal) ListActors(ctx context.Context, c tara.Client) ([]tara.Actor, error) {
	actors, err := s.Service.ListActors(ctx, c)
	if err != nil {
		return actors, err
	}
	for i := range actors {
		actors[i] = s.rename(actors[i])
	}
	return actors, nil
}

func (s *identitySecondPortal) Switch(ctx context.Context, c tara.Client, id string) (tara.SwitchResult, error) {
	return s.Service.Switch(ctx, c, id)
}

// identityEnv is one running daemon over the fake portal with an admin
// dashboard session, a capture of Mobile-ID init forms, the daemon's logs and
// a recorder of dashboard URLs.
type identityEnv struct {
	t         *testing.T
	p         *fakeportal.Portal
	dir       string
	h         *runHandle
	info      Info
	st        *store.Store
	d         *e2eDashboard
	logs      *ctlLogCapture
	capture   *identityCaptureTransport
	urls      *identityURLRecorder
	providers []service.Provider
}

// identityFakePortal builds the fake portal of the identity tests: the owner
// and one child the owner may represent.
func identityFakePortal(t *testing.T) *fakeportal.Portal {
	t.Helper()
	p := fakeportal.New(t)
	p.AddPerson(e2eOwnerCode, e2ePrincipal)
	p.AddPerson(e2eChildCode, e2eChild)
	p.AddChild(e2eOwnerCode, e2eChildCode)
	return p
}

// identitySeedDir creates a state directory with the admin password stored, so
// the dashboard can be logged in to.
func identitySeedDir(t *testing.T, p *fakeportal.Portal) string {
	t.Helper()
	return seedDir(t, func(st *store.Store) {
		hash, err := dashboard.HashPassword(e2eAdminPassword)
		if err != nil {
			t.Fatalf("hashing the test admin password: %v", err)
		}
		if err := st.SetAdminHash(hash, p.Clock.Now().Unix(), nil); err != nil {
			t.Fatalf("storing the test admin hash: %v", err)
		}
	})
}

// startIdentityRun starts one daemon on dir with the given providers, the fake
// portal's clock and transport, and returns the handle, the ready info and the
// store the daemon opened.
func startIdentityRun(t *testing.T, dir string, p *fakeportal.Portal,
	providers []service.Provider, capture *identityCaptureTransport, logs *ctlLogCapture) (*runHandle, Info, *store.Store) {
	t.Helper()
	stores := make(chan *store.Store, 1)
	d := testDepsWith(p, func(st *store.Store) { stores <- st })
	baseCore := d.core
	logger := slog.New(slog.NewTextHandler(logs, nil))
	d.logger = logger
	d.services = func() []service.Provider { return providers }
	d.policies = service.Compile
	d.core = func(o *tara.Options) {
		baseCore(o)
		o.Logger = logger
		if capture != nil {
			o.Transport = capture
		}
	}
	h := startRun(t, testConfig(dir), d)
	info := h.waitReady(t)
	st := <-stores
	return h, info, st
}

// startIdentityEnv builds the whole stack: a fake portal, a seeded state
// directory, one daemon over the providers, and a logged-in admin dashboard.
func startIdentityEnv(t *testing.T, p *fakeportal.Portal,
	providers func(*fakeportal.Portal) []service.Provider) *identityEnv {
	t.Helper()
	dir := identitySeedDir(t, p)
	list := providers(p)
	capture := &identityCaptureTransport{base: p.Transport()}
	logs := &ctlLogCapture{}
	h, info, st := startIdentityRun(t, dir, p, list, capture, logs)
	urls := &identityURLRecorder{base: http.DefaultTransport}
	d := newE2EDashboard(t, info.DashboardURL)
	d.http.Transport = urls
	d.login()
	return &identityEnv{
		t: t, p: p, dir: dir, h: h, info: info, st: st, d: d,
		logs: logs, capture: capture, urls: urls, providers: list,
	}
}

// enable turns one service on through the dashboard form.
func (e *identityEnv) enable(service string) {
	e.t.Helper()
	status, _ := e.d.postForm("/services/"+service+"/enable", nil)
	if status != http.StatusSeeOther {
		e.t.Fatalf("POST the enable form of %q = %d, want %d", service, status, http.StatusSeeOther)
	}
}

// beginLogin starts one attempt of a service with a selector alone and clears
// the portal's request log, so the attempt's own requests are easy to inspect.
func (e *identityEnv) beginLogin(service string, method tara.LoginMethod) int {
	e.t.Helper()
	e.d.attemptID = ""
	e.p.ResetRequests()
	status, _ := e.d.postForm("/services/"+service+"/login", url.Values{
		"method": {string(method)},
	})
	return status
}

// loginQR starts a Smart-ID QR login, lets the fake confirm it as code, and
// waits until the dashboard reports the attempt done.
func (e *identityEnv) loginQR(service, code string) {
	e.t.Helper()
	if status := e.beginLogin(service, tara.LoginSmartIDQR); status != http.StatusSeeOther {
		e.t.Fatalf("POST the QR login form of %q = %d, want %d", service, status, http.StatusSeeOther)
	}
	e.p.WaitRequest(e.t, http.MethodPost, "/auth/sid/qr-code/init")
	e.p.Clock.AdvanceUntil(e.t, tara.LoginPoll, func() bool {
		return e.d.loginStatusFor(service).QR != ""
	})
	e.p.LoginAs(code)
	e.p.Confirm()
	e.p.Clock.AdvanceUntil(e.t, tara.LoginPoll, func() bool {
		return e.d.loginStatusFor(service).State == e2eStateDone
	})
}

// loginMobile starts a Mobile-ID login from the stored owner details, lets the
// fake confirm it as code, and waits until the dashboard reports it done.
func (e *identityEnv) loginMobile(service, code string) {
	e.t.Helper()
	if status := e.beginLogin(service, tara.LoginMobileID); status != http.StatusSeeOther {
		e.t.Fatalf("POST the Mobile-ID login form of %q = %d, want %d", service, status, http.StatusSeeOther)
	}
	e.p.WaitRequest(e.t, http.MethodPost, "/auth/mid/init")
	e.p.Clock.AdvanceUntil(e.t, tara.LoginPoll, func() bool {
		return e.d.loginStatusFor(service).ControlCode != ""
	})
	e.p.LoginAs(code)
	e.p.Confirm()
	e.p.Clock.AdvanceUntil(e.t, tara.LoginPoll, func() bool {
		return e.d.loginStatusFor(service).State == e2eStateDone
	})
}

// loginMobileRejected starts a Mobile-ID login, lets the fake confirm it as
// code, and requires the attempt to fail with the exact fixed message.
func (e *identityEnv) loginMobileRejected(service, code, wantError string) {
	e.t.Helper()
	if status := e.beginLogin(service, tara.LoginMobileID); status != http.StatusSeeOther {
		e.t.Fatalf("POST the Mobile-ID login form of %q = %d, want %d", service, status, http.StatusSeeOther)
	}
	e.p.WaitRequest(e.t, http.MethodPost, "/auth/mid/init")
	e.p.Clock.AdvanceUntil(e.t, tara.LoginPoll, func() bool {
		return e.d.loginStatusFor(service).ControlCode != ""
	})
	e.p.LoginAs(code)
	e.p.Confirm()
	e.p.Clock.AdvanceUntil(e.t, tara.LoginPoll, func() bool {
		return e.d.loginStatusFor(service).State == "failed"
	})
	if got := e.d.loginStatusFor(service).Error; got != wantError {
		e.t.Errorf("the failed login reports %q, want %q", got, wantError)
	}
}

// startMobile begins a Mobile-ID login and stops while its prompt is pending.
func (e *identityEnv) startMobile(service string) {
	e.t.Helper()
	if status := e.beginLogin(service, tara.LoginMobileID); status != http.StatusSeeOther {
		e.t.Fatalf("POST the Mobile-ID login form of %q = %d, want %d", service, status, http.StatusSeeOther)
	}
	e.p.WaitRequest(e.t, http.MethodPost, "/auth/mid/init")
	e.p.Clock.AdvanceUntil(e.t, tara.LoginPoll, func() bool {
		return e.d.loginStatusFor(service).ControlCode != ""
	})
}

// waitCachedActor waits until the actor cache of a principal holds actorID.
func waitCachedActor(t *testing.T, st *store.Store, service, principalID, actorID string) {
	t.Helper()
	fakeportal.Eventually(t, func() bool {
		rows, err := st.ListActors(service, principalID)
		if err != nil {
			return false
		}
		for _, row := range rows {
			if row.ID == actorID {
				return true
			}
		}
		return false
	})
}

// waitKnownSources waits until the registry knows code with exactly want
// sources and returns the identity.
func waitKnownSources(t *testing.T, st *store.Store, code string, want int) store.KnownIdentity {
	t.Helper()
	var got store.KnownIdentity
	fakeportal.Eventually(t, func() bool {
		id, err := st.KnownIdentity(code)
		if err != nil || len(id.Sources) != want {
			return false
		}
		got = id
		return true
	})
	return got
}

// identityRequireSources compares the sources of one identity exactly, without
// printing any name or code.
func identityRequireSources(t *testing.T, id store.KnownIdentity, want []store.IdentitySource) {
	t.Helper()
	if len(id.Sources) != len(want) {
		t.Fatalf("the identity has %d portal sources, want %d", len(id.Sources), len(want))
	}
	for i, w := range want {
		got := id.Sources[i]
		if got.Service != w.Service || got.Role != w.Role {
			t.Errorf("source %d is %s/%s, want %s/%s", i, got.Service, got.Role, w.Service, w.Role)
		}
		if got.Name != w.Name {
			t.Errorf("source %d does not carry the portal's own name", i)
		}
		if got.FirstSeen <= 0 || got.LastSeen < got.FirstSeen {
			t.Errorf("source %d has invalid first/last seen bounds", i)
		}
	}
}

// identityEqual reports whether two registry snapshots are exactly equal.
func identityEqual(a, b []store.KnownIdentity) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].PersonID != b[i].PersonID || a[i].IDCode != b[i].IDCode ||
			a[i].Name != b[i].Name || a[i].FirstSeen != b[i].FirstSeen ||
			a[i].LastSeen != b[i].LastSeen || len(a[i].Sources) != len(b[i].Sources) {
			return false
		}
		for j := range a[i].Sources {
			if a[i].Sources[j] != b[i].Sources[j] {
				return false
			}
		}
	}
	return true
}

// identityRevision reads the revision hidden input of the login-details page.
func identityRevision(t *testing.T, page string) int64 {
	t.Helper()
	m := idRevisionField.FindStringSubmatch(page)
	if m == nil {
		t.Fatal("the login details page carries no revision field")
	}
	rev, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || rev <= 0 {
		t.Fatal("the login details revision is not a positive integer")
	}
	return rev
}

// identityRequireContact compares the resolved owner contact field by field
// without printing a code, phone number or whole struct.
func identityRequireContact(t *testing.T, st *store.Store, want store.OwnerContact) {
	t.Helper()
	got, err := st.OwnerContact()
	if err != nil {
		t.Fatalf("reading the owner contact: %v", err)
	}
	if got.Mode != want.Mode {
		t.Errorf("owner contact mode is %q, want %q", got.Mode, want.Mode)
	}
	if got.IDCode != want.IDCode {
		t.Error("owner contact resolved personal code does not match")
	}
	if got.Phone != want.Phone {
		t.Error("owner contact phone does not match")
	}
	if got.PersonID != want.PersonID {
		t.Errorf("owner contact person reference is %d, want %d", got.PersonID, want.PersonID)
	}
	if got.Revision != want.Revision {
		t.Errorf("owner contact revision is %d, want %d", got.Revision, want.Revision)
	}
}

// savePhone saves the confirmed Mobile-ID phone for the known owner through
// the dashboard form, using the candidate the page renders.
func (e *identityEnv) savePhone(personID int64, phone string) {
	e.t.Helper()
	page := e.d.page("/login-details")
	rev := identityRevision(e.t, page)
	if !strings.Contains(page, `name="person_id" value="`+strconv.FormatInt(personID, 10)+`"`) {
		e.t.Fatal("the login details page does not offer the learned owner as a candidate")
	}
	if !strings.Contains(page, `name="id_code" value=""`) {
		e.t.Fatal("the login details page prefilled the manual personal code field")
	}
	if !strings.Contains(page, e2eOwnerCode) {
		e.t.Fatal("the login details page does not show the learned owner code")
	}
	status, _ := e.d.postForm("/login-details", url.Values{
		"action":    {"save"},
		"revision":  {strconv.FormatInt(rev, 10)},
		"person_id": {strconv.FormatInt(personID, 10)},
		"phone":     {phone},
	})
	if status != http.StatusSeeOther {
		e.t.Fatalf("POST the login details form = %d, want %d", status, http.StatusSeeOther)
	}
}

// clearContact clears the owner contact through the dashboard form.
func (e *identityEnv) clearContact() {
	e.t.Helper()
	page := e.d.page("/login-details")
	rev := identityRevision(e.t, page)
	status, _ := e.d.postForm("/login-details", url.Values{
		"action":   {"clear"},
		"revision": {strconv.FormatInt(rev, 10)},
	})
	if status != http.StatusSeeOther {
		e.t.Fatalf("POST the clear login details form = %d, want %d", status, http.StatusSeeOther)
	}
}

// identityRequireMidForm asserts that one Mobile-ID init form carried the
// stored personal code, the confirmed phone and a CSRF token.
func identityRequireMidForm(t *testing.T, form url.Values, code, phone string) {
	t.Helper()
	if form.Get("id_code") != code {
		t.Error("the Mobile-ID init form did not carry the stored personal code")
	}
	if form.Get("telephone_number") != phone {
		t.Error("the Mobile-ID init form did not carry the confirmed phone")
	}
	if form.Get("_csrf") == "" {
		t.Error("the Mobile-ID init form carried no CSRF token")
	}
}

// identityRequireProviderInput asserts that the distinct test provider
// received exactly one Mobile-ID input carrying the stored code and confirmed
// phone.
func identityRequireProviderInput(t *testing.T, inputs []identityProviderInput, code, phone string) {
	t.Helper()
	if len(inputs) != 1 {
		t.Fatalf("the second provider received %d input(s), want 1", len(inputs))
	}
	if inputs[0].method != authn.MethodMobileID {
		t.Errorf("the second provider received inputs for method %q, want %q", inputs[0].method, authn.MethodMobileID)
	}
	if inputs[0].input.IDCode != code {
		t.Error("the second provider did not receive the stored personal code")
	}
	if inputs[0].input.Phone != phone {
		t.Error("the second provider did not receive the confirmed phone")
	}
}

// grantChoiceForPerson returns the form value of the named person's scope on
// one service, matched by the internal person reference the value carries.
func grantChoiceForPerson(t *testing.T, page, service string, personID int64) string {
	t.Helper()
	want := service + "|person|" + strconv.FormatInt(personID, 10)
	for _, m := range grantChoiceField.FindAllStringSubmatch(page, -1) {
		if m[1] == want {
			return m[1]
		}
	}
	t.Fatalf("the tokens page offers no named-person choice for the person on %q", service)
	return ""
}

// identityCountRequests counts the portal requests of one method and path.
func identityCountRequests(p *fakeportal.Portal, method, path string) int {
	n := 0
	for _, rec := range p.Requests() {
		if rec.Method == method && rec.Path == path {
			n++
		}
	}
	return n
}

// identityRequireKeys fails when an object carries any key outside allowed.
func identityRequireKeys(t *testing.T, what string, obj map[string]json.RawMessage, allowed ...string) {
	t.Helper()
	set := make(map[string]bool, len(allowed))
	for _, key := range allowed {
		set[key] = true
	}
	for key := range obj {
		if !set[key] {
			t.Errorf("%s carries an unexpected field %q", what, key)
		}
	}
}

// identityNoSecrets fails without printing the value when text carries any of
// the secret strings.
func identityNoSecrets(t *testing.T, what, text string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if secret != "" && strings.Contains(text, secret) {
			t.Errorf("%s contains a secret value", what)
			return
		}
	}
}

// identityWithSecrets returns a new slice with base followed by extra, so a
// caller never mutates a shared secrets slice.
func identityWithSecrets(base []string, extra ...string) []string {
	out := make([]string, 0, len(base)+len(extra))
	out = append(out, base...)
	out = append(out, extra...)
	return out
}

// identityCallAnswer is the envelope of contracts section 11 with the raw
// objects kept, so a test can inspect the exact fields.
type identityCallAnswer struct {
	Subject struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"subject"`
	Data struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Relation string `json:"relation"`
	} `json:"data"`
}

// identityListing is the list_services answer.
type identityListing struct {
	Services []struct {
		Name   string `json:"name"`
		Title  string `json:"title"`
		State  string `json:"state"`
		Actors []struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Relation string `json:"relation"`
			Write    bool   `json:"write"`
		} `json:"actors"`
	} `json:"services"`
}

// identityListServices calls list_services and returns the decoded answer and
// its raw text.
func identityListServices(t *testing.T, sess *mcp.ClientSession) (identityListing, string) {
	t.Helper()
	text := toolText(t, callTool(t, sess, "list_services", nil))
	var listing identityListing
	if err := json.Unmarshal([]byte(text), &listing); err != nil {
		t.Fatalf("list_services answered something that is not the JSON of contracts section 11: %v", err)
	}
	return listing, text
}

// identityControlStatus is one service of the control socket's status answer.
type identityControlStatus struct {
	Service   string `json:"service"`
	Title     string `json:"title"`
	State     string `json:"state"`
	ExpiresAt string `json:"expires_at"`
	LastError string `json:"last_error"`
}

// identityControlServices reads GET /v1/services over the control socket.
func identityControlServices(t *testing.T, dir string) ([]identityControlStatus, string) {
	t.Helper()
	sock := ControlSocketPath(dir)
	resp, body := ctlDo(t, ctlUnixClient(sock), http.MethodGet, "/v1/services", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/services over the control socket = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	var statuses []identityControlStatus
	if err := json.Unmarshal(body, &statuses); err != nil {
		t.Fatalf("GET /v1/services did not answer a JSON array: %v", err)
	}
	return statuses, string(body)
}

// identityControlWaitConnected waits until the control socket reports the named
// service connected.
func identityControlWaitConnected(t *testing.T, dir, service string) []identityControlStatus {
	t.Helper()
	var statuses []identityControlStatus
	fakeportal.Eventually(t, func() bool {
		sock := ControlSocketPath(dir)
		req, err := http.NewRequest(http.MethodGet, "http://control/v1/services", nil)
		if err != nil {
			return false
		}
		resp, err := ctlUnixClient(sock).Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return false
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return false
		}
		var now []identityControlStatus
		if json.Unmarshal(body, &now) != nil {
			return false
		}
		statuses = now
		for _, st := range now {
			if st.Service == service && st.State == string(tara.StateConnected) {
				return true
			}
		}
		return false
	})
	return statuses
}

// TestOwnerReuseSecondProvider proves that one successful login supplies a
// second portal without the owner entering the personal code again: the first
// portal enrolls the owner and the child, the second portal uses the learned
// code from the store and needs only the confirmed Mobile-ID phone. A namesake
// with the same name and a different code is rejected, and the registry holds
// one identity per code with one source per portal.
func TestOwnerReuseSecondProvider(t *testing.T) {
	p := identityFakePortal(t)
	var secondProv *identityTestProvider
	providers := func(p *fakeportal.Portal) []service.Provider {
		second := newIdentitySecondPortal(health.New(health.Options{Origin: p.URL}))
		secondProv = second.provider
		return []service.Provider{
			health.New(health.Options{Origin: p.URL}),
			second,
		}
	}
	e := startIdentityEnv(t, p, providers)
	if secondProv == nil {
		t.Fatal("the second portal did not declare its test provider")
	}

	// 1. The owner enrolls on the first portal with Smart-ID QR. Discovery
	// learns the owner and the represented child.
	e.enable(e2eService)
	firstBefore := p.Clock.Now().Unix()
	e.loginQR(e2eService, e2eOwnerCode)
	waitCachedActor(t, e.st, e2eService, e2eOwnerCode, e2eChildCode)
	// The first portal is the registered CareSource. Its connect-time
	// background care pass legitimately records fresh verified subjects for
	// the owner and the child, so let both checks finish before taking the
	// baseline source rows. Otherwise a late care check can advance the first
	// portal's source while the second portal's login moves the fake clock.
	fakeportal.Eventually(t, func() bool { return careAuditCount(t, e.st) >= 2 })
	owner := waitKnownSources(t, e.st, e2eOwnerCode, 1)
	child := waitKnownSources(t, e.st, e2eChildCode, 1)
	firstAfter := p.Clock.Now().Unix()
	identityRequireSources(t, owner, []store.IdentitySource{
		{Service: e2eService, Role: "principal", Name: e2ePrincipal},
	})
	identityRequireSources(t, child, []store.IdentitySource{
		{Service: e2eService, Role: "represented", Name: e2eChild},
	})
	if owner.FirstSeen < firstBefore || owner.FirstSeen > firstAfter {
		t.Error("the owner's first seen time is outside the first login")
	}
	if child.FirstSeen < firstBefore || child.FirstSeen > firstAfter {
		t.Error("the child's first seen time is outside the first login")
	}
	ids, err := e.st.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities: %v", err)
	}
	if len(ids) != 2 {
		t.Fatalf("the registry holds %d identities after one owner and one child, want 2", len(ids))
	}

	// 2. Auto mode resolves the single proven owner's code immediately, so no
	// code has to be entered again.
	identityRequireContact(t, e.st, store.OwnerContact{
		Mode: "auto", IDCode: e2eOwnerCode, Phone: "", PersonID: owner.PersonID, Revision: 2,
	})

	// 3. The second portal offers Mobile-ID only as a setup link: the code is
	// known, but no phone is confirmed yet.
	e.enable("second")
	page := e.d.page("/services/second/login")
	if !strings.Contains(page, `data-method="mobile-id"`) ||
		!strings.Contains(page, "Add the Mobile-ID phone") {
		t.Error("the second portal does not ask for the missing Mobile-ID phone")
	}
	if strings.Contains(page, `name="method" value="mobile-id"`) {
		t.Error("the second portal offers Mobile-ID before a phone is confirmed")
	}
	status, _ := e.d.postForm("/services/second/login", url.Values{
		"method": {string(tara.LoginMobileID)},
	})
	if status != http.StatusBadRequest {
		t.Fatalf("POST the Mobile-ID login form without a phone = %d, want %d", status, http.StatusBadRequest)
	}
	if forms := e.capture.midForms(); len(forms) != 0 {
		t.Fatalf("the refused Mobile-ID login sent %d init request(s), want none", len(forms))
	}
	if inputs := secondProv.inputs(); len(inputs) != 0 {
		t.Fatalf("the second provider received %d input(s) before a phone was confirmed, want none", len(inputs))
	}

	// 4. Only the phone has to be confirmed for the known owner.
	e.capture.reset()
	secondProv.reset()
	e.savePhone(owner.PersonID, idOwnerPhone)
	identityRequireContact(t, e.st, store.OwnerContact{
		Mode: "selected", IDCode: e2eOwnerCode, Phone: idOwnerPhone,
		PersonID: owner.PersonID, Revision: 3,
	})
	page = e.d.page("/services/second/login")
	if !strings.Contains(page, `name="method" value="mobile-id"`) {
		t.Error("the second portal does not offer Mobile-ID after the phone was confirmed")
	}
	if strings.Contains(page, "Add the Mobile-ID phone") {
		t.Error("the second portal still asks for the phone after it was confirmed")
	}
	page = e.d.page("/login-details")
	if got := strings.Count(page, `name="person_id" value="`+strconv.FormatInt(owner.PersonID, 10)+`"`); got != 1 {
		t.Errorf("the login details page offers the known owner %d times, want once", got)
	}

	// 5. A person with the same name but a different code cannot pass the
	// stored-push login, and nothing is learned or stored.
	p.AddPerson(idNamesakeCode, e2ePrincipal)
	idsBefore, err := e.st.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities: %v", err)
	}
	contactBefore := store.OwnerContact{
		Mode: "selected", IDCode: e2eOwnerCode, Phone: idOwnerPhone,
		PersonID: owner.PersonID, Revision: 3,
	}
	e.capture.reset()
	e.loginMobileRejected("second", idNamesakeCode, "the login was confirmed by a different person")
	if _, err := e.st.LoadSession("second"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the rejected namesake login stored a session (err %v)", err)
	}
	if _, err := e.st.LoadPrincipal("second"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the rejected namesake login stored a principal (err %v)", err)
	}
	idsAfter, err := e.st.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities after the rejected login: %v", err)
	}
	if !identityEqual(idsBefore, idsAfter) {
		t.Error("the rejected namesake login changed the learned identities")
	}
	if _, err := e.st.KnownIdentity(idNamesakeCode); !errors.Is(err, store.ErrNotFound) {
		t.Error("the rejected namesake was added to the registry")
	}
	identityRequireContact(t, e.st, contactBefore)
	if forms := e.capture.midForms(); len(forms) != 1 {
		t.Fatalf("the rejected Mobile-ID login sent %d init requests, want 1", len(forms))
	} else {
		identityRequireMidForm(t, forms[0], e2eOwnerCode, idOwnerPhone)
	}
	identityRequireProviderInput(t, secondProv.inputs(), e2eOwnerCode, idOwnerPhone)

	// 6. The second portal logs in as the owner with the stored code and the
	// confirmed phone. The registry keeps one identity per code and records a
	// second principal source for the owner and a second represented source for
	// the child.
	e.capture.reset()
	secondProv.reset()
	secondBefore := p.Clock.Now().Unix()
	e.loginMobile("second", e2eOwnerCode)
	waitCachedActor(t, e.st, "second", e2eOwnerCode, e2eChildCode)
	owner2 := waitKnownSources(t, e.st, e2eOwnerCode, 2)
	child2 := waitKnownSources(t, e.st, e2eChildCode, 2)
	secondAfter := p.Clock.Now().Unix()
	identityRequireSources(t, owner2, []store.IdentitySource{
		{Service: e2eService, Role: "principal", Name: e2ePrincipal},
		{Service: "second", Role: "principal", Name: idSecondOwnerName},
	})
	identityRequireSources(t, child2, []store.IdentitySource{
		{Service: e2eService, Role: "represented", Name: e2eChild},
		{Service: "second", Role: "represented", Name: idSecondChildName},
	})
	if owner2.Name != idSecondOwnerName {
		t.Error("the registry display name is not the newest portal's spelling for the owner")
	}
	if child2.Name != idSecondChildName {
		t.Error("the registry display name is not the newest portal's spelling for the child")
	}
	if owner2.PersonID != owner.PersonID || child2.PersonID != child.PersonID {
		t.Error("the same personal code received a second registry reference")
	}
	if owner2.FirstSeen != owner.FirstSeen {
		t.Errorf("the owner's first seen time changed from %d to %d", owner.FirstSeen, owner2.FirstSeen)
	}
	if owner2.LastSeen < secondBefore || owner2.LastSeen > secondAfter {
		t.Error("the owner's last seen time is outside the second login")
	}
	if owner2.Sources[0].LastSeen != owner.Sources[0].LastSeen {
		t.Error("the second portal login advanced the first portal's source time")
	}
	ids, err = e.st.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities after the second login: %v", err)
	}
	if len(ids) != 2 {
		t.Fatalf("the registry holds %d identities after two portals, want 2", len(ids))
	}
	for i, id := range ids {
		if i > 0 && ids[i-1].PersonID == id.PersonID {
			t.Error("the registry repeats one person reference")
		}
	}
	identityRequireContact(t, e.st, store.OwnerContact{
		Mode: "selected", IDCode: e2eOwnerCode, Phone: idOwnerPhone,
		PersonID: owner.PersonID, Revision: 3,
	})
	if forms := e.capture.midForms(); len(forms) != 1 {
		t.Fatalf("the successful Mobile-ID login sent %d init requests, want 1", len(forms))
	} else {
		identityRequireMidForm(t, forms[0], e2eOwnerCode, idOwnerPhone)
	}
	identityRequireProviderInput(t, secondProv.inputs(), e2eOwnerCode, idOwnerPhone)
	principal, err := e.st.LoadPrincipal("second")
	if err != nil {
		t.Fatalf("LoadPrincipal(second): %v", err)
	}
	if principal.ID != e2eOwnerCode || principal.Name != idSecondOwnerName {
		t.Error("the second portal did not store the owner as its principal")
	}
	if _, err := e.st.LoadSession("second"); err != nil {
		t.Errorf("the second portal stored no session: %v", err)
	}

	if err := e.h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

// TestRepresentedMatchNeedsLocalGrant proves that matching a child across
// portals grants nothing by itself: a child-only token needs a local grant on
// each portal, and a portal without an identity interface cannot act as a
// represented child even with a grant.
func TestRepresentedMatchNeedsLocalGrant(t *testing.T) {
	p := identityFakePortal(t)
	providers := func(p *fakeportal.Portal) []service.Provider {
		return []service.Provider{
			health.New(health.Options{Origin: p.URL}),
			newIdentitySecondPortal(health.New(health.Options{Origin: p.URL})),
			identitySelfOnly{
				inner: health.New(health.Options{Origin: p.URL}),
				name:  "selfonly",
				title: "Self only portal",
			},
		}
	}
	e := startIdentityEnv(t, p, providers)

	// Connect all three portals as the owner. The first two discover the same
	// child; the self-only portal has no identity interface and discovers
	// nothing.
	e.enable(e2eService)
	e.loginQR(e2eService, e2eOwnerCode)
	waitCachedActor(t, e.st, e2eService, e2eOwnerCode, e2eChildCode)
	waitKnownSources(t, e.st, e2eChildCode, 1)

	e.enable("second")
	e.loginQR("second", e2eOwnerCode)
	waitCachedActor(t, e.st, "second", e2eOwnerCode, e2eChildCode)
	child := waitKnownSources(t, e.st, e2eChildCode, 2)

	e.enable("selfonly")
	e.loginQR("selfonly", e2eOwnerCode)
	waitKnownSources(t, e.st, e2eOwnerCode, 3)
	rows, err := e.st.ListActors("selfonly", e2eOwnerCode)
	if err != nil {
		t.Fatalf("ListActors(selfonly): %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("the self-only portal cached %d actor rows, want none", len(rows))
	}

	// A child-only token for the first portal.
	tokensPage := e.d.page("/tokens")
	healthChild := grantChoiceForPerson(t, tokensPage, e2eService, child.PersonID)
	healthChildToken := e.d.createToken(idChildTokenLabel, healthChild)
	healthChildMCP := connectMCP(t, e.info.MCPURL, healthChildToken)

	listing, text := identityListServices(t, healthChildMCP)
	if len(listing.Services) != 1 || listing.Services[0].Name != e2eService {
		t.Fatalf("the child-only token lists %d services, want only %q", len(listing.Services), e2eService)
	}
	if len(listing.Services[0].Actors) != 1 || listing.Services[0].Actors[0].ID != e2eChildCode {
		t.Error("the child-only token does not list exactly the granted child")
	}
	if listing.Services[0].Actors[0].Name != e2eChild || listing.Services[0].Actors[0].Relation != "CHILD1" {
		t.Error("the child-only token lists the wrong child name or relation")
	}
	if strings.Contains(text, e2eOwnerCode) {
		t.Error("the child-only token's service list carries the principal")
	}
	if answer := e2eAnswer(t, e2eCallServiceAs(t, healthChildMCP, e2eService, "whoami", e2eChildCode)); answer.Subject.ID != e2eChildCode {
		t.Error("the local child grant does not let the token act as the child")
	}
	e2eRequireCode(t, e2eCallServiceAs(t, healthChildMCP, e2eService, "whoami", ""), tara.CodeDenied)
	e2eRequireCode(t, e2eCallServiceAs(t, healthChildMCP, "second", "whoami", e2eChildCode), tara.CodeDenied)
	e2eRequireCode(t, e2eCallServiceAs(t, healthChildMCP, "selfonly", "whoami", e2eChildCode), tara.CodeDenied)
	e2eRequireCode(t, callTool(t, healthChildMCP, "describe_service", map[string]any{"service": "second"}), tara.CodeDenied)

	// A local grant on the second portal, which supports represented people,
	// works for the same child.
	tokensPage = e.d.page("/tokens")
	secondChild := grantChoiceForPerson(t, tokensPage, "second", child.PersonID)
	secondChildToken := e.d.createToken(idSecondChildLabel, secondChild)
	secondChildMCP := connectMCP(t, e.info.MCPURL, secondChildToken)
	listing, _ = identityListServices(t, secondChildMCP)
	if len(listing.Services) != 1 || listing.Services[0].Name != "second" {
		t.Fatalf("the second-portal child token lists %d services, want only the second portal", len(listing.Services))
	}
	answer := e2eAnswer(t, e2eCallServiceAs(t, secondChildMCP, "second", "whoami", e2eChildCode))
	if answer.Subject.ID != e2eChildCode || answer.Data.ID != e2eChildCode {
		t.Error("the local child grant on the second portal does not resolve to the child")
	}
	if answer.Subject.Name != idSecondChildName || answer.Data.Name != idSecondChildName {
		t.Error("the second portal's child call does not use the second portal's own name")
	}

	// A local grant on the self-only portal cannot activate a represented
	// child: the portal has no way to act as one.
	tokensPage = e.d.page("/tokens")
	selfOnlyChild := grantChoiceForPerson(t, tokensPage, "selfonly", child.PersonID)
	selfOnlyChildToken := e.d.createToken(idSelfOnlyChildLabel, selfOnlyChild)
	selfOnlyChildMCP := connectMCP(t, e.info.MCPURL, selfOnlyChildToken)
	listing, text = identityListServices(t, selfOnlyChildMCP)
	if len(listing.Services) != 0 {
		t.Fatalf("the self-only child token lists %d services, want none", len(listing.Services))
	}
	identityNoSecrets(t, "the self-only child token's service list", text, e2eChildCode, e2eOwnerCode)
	e2eRequireCode(t, callTool(t, selfOnlyChildMCP, "describe_service",
		map[string]any{"service": "selfonly"}), tara.CodeDenied)
	e2eRequireCode(t, e2eCallServiceAs(t, selfOnlyChildMCP, "selfonly", "whoami", e2eChildCode), tara.CodeDenied)

	// The same self-only portal does serve its own principal, so the denial is
	// the unsupported represented child and not a broken portal.
	tokensPage = e.d.page("/tokens")
	selfOnlySelfToken := e.d.createToken(idSelfOnlySelfLabel, "selfonly|"+store.GrantSelf)
	selfOnlySelfMCP := connectMCP(t, e.info.MCPURL, selfOnlySelfToken)
	listing, _ = identityListServices(t, selfOnlySelfMCP)
	if len(listing.Services) != 1 || listing.Services[0].Name != "selfonly" {
		t.Fatalf("the self-only self token lists %d services, want only the self-only portal", len(listing.Services))
	}
	if len(listing.Services[0].Actors) != 1 || listing.Services[0].Actors[0].ID != e2eOwnerCode {
		t.Error("the self-only self token does not list exactly the principal")
	}
	if answer := e2eAnswer(t, e2eCallServiceAs(t, selfOnlySelfMCP, "selfonly", "whoami", "")); answer.Subject.ID != e2eOwnerCode {
		t.Error("the self-only portal does not serve its own principal")
	}

	if err := e.h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

// TestIdentityBoundaries checks that identity data stays inside its grant and
// that credentials never reach the audit storage, the daemon logs, URLs, the
// control socket or the pages that have no business showing them.
func TestIdentityBoundaries(t *testing.T) {
	p := identityFakePortal(t)
	var secondProv *identityTestProvider
	providers := func(p *fakeportal.Portal) []service.Provider {
		second := newIdentitySecondPortal(health.New(health.Options{Origin: p.URL}))
		secondProv = second.provider
		return []service.Provider{
			health.New(health.Options{Origin: p.URL}),
			second,
		}
	}
	e := startIdentityEnv(t, p, providers)
	if secondProv == nil {
		t.Fatal("the second portal did not declare its test provider")
	}

	// Connect both portals as the owner: the first by QR, the second by the
	// stored Mobile-ID push after the phone is confirmed. The second portal
	// reports distinguishable names for the same codes.
	e.enable(e2eService)
	e.loginQR(e2eService, e2eOwnerCode)
	waitCachedActor(t, e.st, e2eService, e2eOwnerCode, e2eChildCode)
	owner := waitKnownSources(t, e.st, e2eOwnerCode, 1)
	e.enable("second")
	e.savePhone(owner.PersonID, idOwnerPhone)
	e.loginMobile("second", e2eOwnerCode)
	waitCachedActor(t, e.st, "second", e2eOwnerCode, e2eChildCode)
	owner = waitKnownSources(t, e.st, e2eOwnerCode, 2)
	child := waitKnownSources(t, e.st, e2eChildCode, 2)
	identityRequireProviderInput(t, secondProv.inputs(), e2eOwnerCode, idOwnerPhone)

	// Collect the session cookie values before any response is checked. A
	// session that cannot be loaded is a failure, never a silently skipped
	// cookie check.
	var cookieValues []string
	for _, svc := range []string{e2eService, "second"} {
		sess, err := e.st.LoadSession(svc)
		if err != nil {
			t.Fatalf("LoadSession(%s): %v", svc, err)
		}
		if len(sess.Cookies) == 0 {
			t.Fatalf("the stored session of %s carries no cookie", svc)
		}
		for _, cookie := range sess.Cookies {
			if cookie.Value == "" {
				t.Errorf("the stored session of %s carries an empty cookie value", svc)
				continue
			}
			cookieValues = append(cookieValues, cookie.Value)
		}
	}
	if len(cookieValues) == 0 {
		t.Fatal("no session cookie values were collected")
	}

	// One self token and one child-only token, both scoped to the first portal
	// only. The second portal is connected as the same owner and knows the same
	// child, which must not widen either token.
	tokensPage := e.d.page("/tokens")
	selfToken := e.d.createToken(idSelfTokenLabel, e2eService+"|"+store.GrantSelf)
	childGrant := grantChoiceForPerson(t, tokensPage, e2eService, child.PersonID)
	childToken := e.d.createToken(idChildTokenLabel, childGrant)
	credentials := identityWithSecrets([]string{selfToken, childToken, e2eAdminPassword}, cookieValues...)
	selfMCP := connectMCP(t, e.info.MCPURL, selfToken)
	childMCP := connectMCP(t, e.info.MCPURL, childToken)

	// The self token sees only its granted portal and the principal itself.
	listing, text := identityListServices(t, selfMCP)
	if len(listing.Services) != 1 || listing.Services[0].Name != e2eService {
		t.Fatalf("the self token lists %d services, want only %q", len(listing.Services), e2eService)
	}
	svc := listing.Services[0]
	if svc.Title != "Terviseportaal" || svc.State != string(tara.StateConnected) {
		t.Errorf("list_services reports title %q and state %q, want the connected health portal", svc.Title, svc.State)
	}
	if len(svc.Actors) != 1 || svc.Actors[0].ID != e2eOwnerCode ||
		svc.Actors[0].Name != e2ePrincipal || svc.Actors[0].Relation != "SELF" || svc.Actors[0].Write {
		t.Error("the self token does not list exactly the granted principal")
	}
	identityNoSecrets(t, "the self token's service list", text,
		identityWithSecrets(credentials, e2eChildCode, e2eChild, idSecondOwnerName, idSecondChildName, idOwnerPhone, "person:", "Second portal")...)

	// The exact JSON fields of the list answer carry no registry or contact data.
	var rawList map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &rawList); err != nil {
		t.Fatalf("list_services answer is not JSON: %v", err)
	}
	identityRequireKeys(t, "the list_services answer", rawList, "services")
	var rawServices []map[string]json.RawMessage
	if err := json.Unmarshal(rawList["services"], &rawServices); err != nil || len(rawServices) != 1 {
		t.Fatalf("the list_services services array is not one object: %v", err)
	}
	identityRequireKeys(t, "a list_services service", rawServices[0], "name", "title", "state", "actors")
	var rawActors []map[string]json.RawMessage
	if err := json.Unmarshal(rawServices[0]["actors"], &rawActors); err != nil || len(rawActors) != 1 {
		t.Fatalf("the list_services actors array is not one object: %v", err)
	}
	identityRequireKeys(t, "a list_services actor", rawActors[0], "id", "name", "relation", "write")

	// describe_service names the provider's tools and refuses an ungranted
	// portal.
	var described struct {
		Name  string `json:"name"`
		Title string `json:"title"`
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	describeText := toolText(t, callTool(t, selfMCP, "describe_service", map[string]any{"service": e2eService}))
	if err := json.Unmarshal([]byte(describeText), &described); err != nil {
		t.Fatalf("describe_service answered something that is not JSON: %v", err)
	}
	wantTools := e2eReadTools(t, e.providers, e2eService)
	if described.Name != e2eService || described.Title != "Terviseportaal" {
		t.Error("describe_service does not name the health portal")
	}
	if len(described.Tools) != len(wantTools) {
		t.Fatalf("describe_service lists %d tools, want %d", len(described.Tools), len(wantTools))
	}
	for i, want := range wantTools {
		if described.Tools[i].Name != want {
			t.Errorf("describe_service lists tool %d as %q, want %q", i, described.Tools[i].Name, want)
		}
	}
	identityNoSecrets(t, "the describe_service answer", describeText,
		identityWithSecrets(credentials, e2eOwnerCode, e2ePrincipal, e2eChildCode, e2eChild, idSecondOwnerName, idSecondChildName, idOwnerPhone, "person:", "Second portal")...)
	e2eRequireCode(t, callTool(t, selfMCP, "describe_service", map[string]any{"service": "second"}), tara.CodeDenied)

	// The self token's call returns the granted principal and its portal data,
	// with the exact envelope fields and nothing from the other portal.
	selfText := toolText(t, callTool(t, selfMCP, "call", map[string]any{
		"service": e2eService, "tool": "whoami",
	}))
	var selfAnswer identityCallAnswer
	if err := json.Unmarshal([]byte(selfText), &selfAnswer); err != nil {
		t.Fatalf("the whoami answer is not the envelope of contracts section 11: %v", err)
	}
	if selfAnswer.Subject.ID != e2eOwnerCode || selfAnswer.Subject.Name != e2ePrincipal {
		t.Error("the self call's subject is not the granted principal")
	}
	if selfAnswer.Data.ID != e2eOwnerCode || selfAnswer.Data.Name != e2ePrincipal || selfAnswer.Data.Relation != "SELF" {
		t.Error("the self call's data is not the principal's own identity")
	}
	identityNoSecrets(t, "the self call answer", selfText,
		identityWithSecrets(credentials, e2eChildCode, e2eChild, idSecondOwnerName, idSecondChildName, idOwnerPhone, "person:", "Second portal")...)
	var rawSelf map[string]json.RawMessage
	if err := json.Unmarshal([]byte(selfText), &rawSelf); err != nil {
		t.Fatalf("the whoami answer is not JSON: %v", err)
	}
	identityRequireKeys(t, "the call answer", rawSelf, "subject", "data")
	var rawSelfSubject map[string]json.RawMessage
	if err := json.Unmarshal(rawSelf["subject"], &rawSelfSubject); err != nil {
		t.Fatalf("the call subject is not JSON: %v", err)
	}
	identityRequireKeys(t, "the call subject", rawSelfSubject, "id", "name")
	e2eRequireCode(t, e2eCallServiceAs(t, selfMCP, e2eService, "whoami", e2eChildCode), tara.CodeDenied)

	// The child-only token sees only the child on the first portal, and its
	// describe_service names the permitted tools without identity data. The
	// child is known on the second portal too, yet no grant there exists.
	listing, text = identityListServices(t, childMCP)
	if len(listing.Services) != 1 || listing.Services[0].Name != e2eService {
		t.Fatalf("the child token lists %d services, want only %q", len(listing.Services), e2eService)
	}
	if len(listing.Services[0].Actors) != 1 || listing.Services[0].Actors[0].ID != e2eChildCode ||
		listing.Services[0].Actors[0].Name != e2eChild || listing.Services[0].Actors[0].Relation != "CHILD1" {
		t.Error("the child token does not list exactly the granted child")
	}
	identityNoSecrets(t, "the child token's service list", text,
		identityWithSecrets(credentials, e2eOwnerCode, e2ePrincipal, idSecondOwnerName, idSecondChildName, idOwnerPhone, "person:", "Second portal")...)

	childDescribeText := toolText(t, callTool(t, childMCP, "describe_service", map[string]any{"service": e2eService}))
	var childDescribed struct {
		Name  string `json:"name"`
		Title string `json:"title"`
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(childDescribeText), &childDescribed); err != nil {
		t.Fatalf("the child token's describe_service answered something that is not JSON: %v", err)
	}
	if childDescribed.Name != e2eService || childDescribed.Title != "Terviseportaal" {
		t.Error("the child token's describe_service does not name the health portal")
	}
	if len(childDescribed.Tools) != len(wantTools) {
		t.Fatalf("the child token's describe_service lists %d tools, want %d", len(childDescribed.Tools), len(wantTools))
	}
	for i, want := range wantTools {
		if childDescribed.Tools[i].Name != want {
			t.Errorf("the child token's describe_service lists tool %d as %q, want %q", i, childDescribed.Tools[i].Name, want)
		}
	}
	identityNoSecrets(t, "the child token's describe_service answer", childDescribeText,
		identityWithSecrets(credentials, e2eOwnerCode, e2ePrincipal, e2eChildCode, e2eChild, idSecondOwnerName, idSecondChildName, idOwnerPhone, "person:", "Second portal")...)

	childText := toolText(t, callTool(t, childMCP, "call", map[string]any{
		"service": e2eService, "tool": "whoami", "as": e2eChildCode,
	}))
	var childAnswer identityCallAnswer
	if err := json.Unmarshal([]byte(childText), &childAnswer); err != nil {
		t.Fatalf("the child whoami answer is not the envelope of contracts section 11: %v", err)
	}
	if childAnswer.Subject.ID != e2eChildCode || childAnswer.Subject.Name != e2eChild ||
		childAnswer.Data.ID != e2eChildCode || childAnswer.Data.Name != e2eChild ||
		childAnswer.Data.Relation != "CHILD1" {
		t.Error("the child call's subject ID, subject name or portal data changed")
	}
	identityNoSecrets(t, "the child call answer", childText,
		identityWithSecrets(credentials, e2eOwnerCode, e2ePrincipal, idSecondOwnerName, idSecondChildName, idOwnerPhone, "person:", "Second portal")...)
	e2eRequireCode(t, e2eCallServiceAs(t, childMCP, e2eService, "whoami", ""), tara.CodeDenied)
	e2eRequireCode(t, e2eCallServiceAs(t, childMCP, "second", "whoami", e2eChildCode), tara.CodeDenied)

	// 1. Audit storage: actor columns are opaque person references, never raw
	// codes, and no contact value or token string is stored anywhere.
	rows, err := e.st.AuditList(0, 200)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	ownerRef := "person:" + strconv.FormatInt(owner.PersonID, 10)
	childRef := "person:" + strconv.FormatInt(child.PersonID, 10)
	auditSecrets := identityWithSecrets(credentials,
		e2eOwnerCode, e2eChildCode, e2ePrincipal, e2eChild,
		idSecondOwnerName, idSecondChildName, idOwnerPhone)
	foundChildCall, foundSelfCall, foundDenied := false, false, false
	for _, row := range rows {
		identityNoSecrets(t, "an audit row", strings.Join([]string{
			row.Agent, row.Service, row.Tool, row.RequestedActor, row.VerifiedActor, row.Outcome,
		}, "\x00"), auditSecrets...)
		if row.Kind == "call" || row.Kind == "denied" {
			for _, actor := range []string{row.RequestedActor, row.VerifiedActor} {
				if actor == "" || actor == "unresolved" {
					continue
				}
				if !strings.HasPrefix(actor, "person:") {
					t.Errorf("an audit actor column is neither empty nor an opaque person reference")
				}
			}
		}
		if row.Kind == "call" && row.Tool == "whoami" && row.Agent == idChildTokenLabel && row.Outcome == "ok" {
			foundChildCall = true
			if row.RequestedActor != childRef || row.VerifiedActor != childRef {
				t.Errorf("the child call audit row uses the wrong opaque references")
			}
		}
		if row.Kind == "call" && row.Tool == "whoami" && row.Agent == idSelfTokenLabel && row.Outcome == "ok" {
			foundSelfCall = true
			if row.RequestedActor != "" || row.VerifiedActor != ownerRef {
				t.Errorf("the self call audit row uses the wrong opaque references")
			}
		}
		if row.Kind == "denied" && row.Tool == "whoami" && row.Agent == idChildTokenLabel {
			foundDenied = true
			if row.RequestedActor != childRef && row.RequestedActor != "" {
				t.Errorf("the denied call audit row uses the wrong opaque reference")
			}
		}
	}
	if !foundChildCall || !foundSelfCall || !foundDenied {
		t.Error("the audit does not hold the expected call and denied rows")
	}

	// 2. The daemon logs carry no personal code, name, phone, token, cookie or
	// password.
	identityNoSecrets(t, "the daemon log", e.logs.String(), auditSecrets...)

	// 3. Every URL the dashboard browser visited or was redirected to carries
	// no secret.
	for _, raw := range e.urls.texts() {
		identityNoSecrets(t, "a dashboard URL or redirect", raw, auditSecrets...)
	}

	// 4. The control socket status answer carries no registry or contact value
	// and only its declared fields.
	statuses, controlText := identityControlServices(t, e.dir)
	if len(statuses) != 2 {
		t.Fatalf("the control socket reports %d services, want 2", len(statuses))
	}
	identityNoSecrets(t, "the control socket answer", controlText,
		identityWithSecrets(credentials, e2eOwnerCode, e2eChildCode, e2ePrincipal, e2eChild,
			idSecondOwnerName, idSecondChildName, idOwnerPhone, "person:")...)
	var rawControl []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(controlText), &rawControl); err != nil {
		t.Fatalf("the control socket answer is not JSON: %v", err)
	}
	for _, entry := range rawControl {
		identityRequireKeys(t, "a control status entry", entry,
			"service", "title", "state", "reason", "expires_at", "last_error", "offers")
	}

	// 5. Browser responses that have no business showing identity or contact
	// data carry none: the services page, the connect page and the pages of the
	// admin that must not surface push details. The login-details page itself
	// may show the owner's code and phone, but never a token or cookie.
	identityNoSecrets(t, "the services page", e.d.page("/"),
		identityWithSecrets(credentials, e2eOwnerCode, e2eChildCode, idOwnerPhone)...)
	identityNoSecrets(t, "the connect page", e.d.page("/services/second/login"),
		identityWithSecrets(credentials, e2eOwnerCode, e2eChildCode, idOwnerPhone)...)
	identityNoSecrets(t, "the login details page", e.d.page("/login-details"), credentials...)
	identityNoSecrets(t, "the tokens page", e.d.page("/tokens"),
		identityWithSecrets(credentials, idOwnerPhone)...)
	identityNoSecrets(t, "the audit page", e.d.page("/audit"),
		identityWithSecrets(credentials, idOwnerPhone)...)

	if err := e.h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

// TestReopenClearAndRestore proves that learned identities survive a restart
// and a contact clear, that a cleared push stops and is never restarted, and
// that the owner can restore the known owner from the registry and log in to
// the second portal again with only the phone confirmed.
func TestReopenClearAndRestore(t *testing.T) {
	p := identityFakePortal(t)
	providers := func(p *fakeportal.Portal) []service.Provider {
		return []service.Provider{
			health.New(health.Options{Origin: p.URL}),
			newIdentitySecondPortal(health.New(health.Options{Origin: p.URL})),
		}
	}
	e := startIdentityEnv(t, p, providers)

	// Enroll the owner on the first portal and confirm the phone.
	e.enable(e2eService)
	e.loginQR(e2eService, e2eOwnerCode)
	waitCachedActor(t, e.st, e2eService, e2eOwnerCode, e2eChildCode)
	// The connect-time care pass records both people again; let it finish, so
	// that it cannot change the learned identities compared around the clear.
	fakeportal.Eventually(t, func() bool { return careAuditCount(t, e.st) >= 2 })
	owner := waitKnownSources(t, e.st, e2eOwnerCode, 1)
	waitKnownSources(t, e.st, e2eChildCode, 1)
	e.enable("second")
	e.savePhone(owner.PersonID, idOwnerPhone)
	contactSaved, err := e.st.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact: %v", err)
	}
	learned, err := e.st.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities: %v", err)
	}
	if len(learned) != 2 {
		t.Fatalf("the registry holds %d identities, want 2", len(learned))
	}

	// Start a Mobile-ID push on the second portal, then clear the owner
	// details while it is pending: the push must end with the fixed details
	// changed message and send no further request. A poll sent before the clear
	// cannot be taken back, so one is held at the portal across the clear: it
	// is logged before the reset, and every poll logged later is a new one.
	releasePoll := p.Hold(http.MethodGet, "/auth/mid/poll")
	defer releasePoll()
	e.startMobile("second")
	p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool {
		return identityCountRequests(p, http.MethodGet, "/auth/mid/poll") > 0
	})
	beforeClear, err := e.st.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities before clear: %v", err)
	}
	p.ResetRequests()
	e.clearContact()
	releasePoll()
	p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool {
		return e.d.loginStatusFor("second").State == "failed"
	})
	if got := e.d.loginStatusFor("second").Error; got != "the owner login details changed" {
		t.Errorf("the cleared push reports %q, want the fixed details changed message", got)
	}
	if n := identityCountRequests(p, http.MethodGet, "/auth/mid/poll"); n != 0 {
		t.Errorf("the cleared push sent %d poll request(s), want none", n)
	}
	if n := identityCountRequests(p, http.MethodPost, "/auth/mid/init"); n != 0 {
		t.Errorf("the cleared push sent %d init request(s), want none", n)
	}
	if _, err := e.st.LoadSession("second"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the cleared push stored a session (err %v)", err)
	}
	if _, err := e.st.LoadPrincipal("second"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the cleared push stored a principal (err %v)", err)
	}

	// Clearing removes the push details but not the learned identities.
	identityRequireContact(t, e.st, store.OwnerContact{
		Mode: "cleared", IDCode: "", Phone: "", PersonID: 0, Revision: contactSaved.Revision + 1,
	})
	cleared, err := e.st.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities after clear: %v", err)
	}
	if !identityEqual(beforeClear, cleared) {
		t.Error("clearing the owner contact changed the learned identities")
	}
	clearedRevision := contactSaved.Revision + 1

	// Reopen the daemon on the same state directory: the learned identities and
	// the cleared contact survive, and no push is restarted by the restart.
	if err := e.h.stop(t); err != nil {
		t.Fatalf("the first daemon returned %v after its context ended", err)
	}
	p.ResetRequests()
	e.capture.reset()
	h2, info2, st2 := startIdentityRun(t, e.dir, p, e.providers, e.capture, e.logs)
	urls2 := &identityURLRecorder{base: http.DefaultTransport}
	d2 := newE2EDashboard(t, info2.DashboardURL)
	d2.http.Transport = urls2
	d2.login()
	e2 := &identityEnv{
		t: t, p: p, dir: e.dir, h: h2, info: info2, st: st2, d: d2,
		logs: e.logs, capture: e.capture, urls: urls2, providers: e.providers,
	}

	statuses := identityControlWaitConnected(t, e2.dir, e2eService)
	for _, st := range statuses {
		if st.Service == "second" && st.State != string(tara.StateNotConnected) {
			t.Errorf("the second portal recovered to state %q without a login, want %q", st.State, tara.StateNotConnected)
		}
	}
	// Recovery proves the stored session on the portal again, so the learned
	// identities keep their rows, codes, names, first seen times and sources
	// while the verified recovery observation advances last seen to now.
	now := p.Clock.Now().Unix()
	fakeportal.Eventually(t, func() bool {
		for _, code := range []string{e2eOwnerCode, e2eChildCode} {
			id, err := e2.st.KnownIdentity(code)
			if err != nil || id.LastSeen != now || len(id.Sources) != 1 || id.Sources[0].LastSeen != now {
				return false
			}
		}
		return true
	})
	reopened, err := e2.st.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities after the reopen: %v", err)
	}
	if len(reopened) != len(cleared) {
		t.Fatalf("reopening the daemon left %d learned identities, want %d", len(reopened), len(cleared))
	}
	for i := range cleared {
		a, b := cleared[i], reopened[i]
		if a.PersonID != b.PersonID || a.IDCode != b.IDCode || a.Name != b.Name ||
			a.FirstSeen != b.FirstSeen {
			t.Errorf("identity %d changed its person, code, name or first seen time on reopen", i)
		}
		if b.LastSeen != now {
			t.Errorf("identity %d last seen is %d, want the recovery observation time %d", i, b.LastSeen, now)
		}
		if len(a.Sources) != len(b.Sources) {
			t.Errorf("identity %d has %d sources after reopen, want %d", i, len(b.Sources), len(a.Sources))
			continue
		}
		for j := range a.Sources {
			x, y := a.Sources[j], b.Sources[j]
			if x.Service != y.Service || x.Role != y.Role || x.Name != y.Name ||
				x.FirstSeen != y.FirstSeen {
				t.Errorf("identity %d source %d changed its portal, role, name or first seen time on reopen", i, j)
			}
			if y.LastSeen != now {
				t.Errorf("identity %d source %d last seen is %d, want %d", i, j, y.LastSeen, now)
			}
		}
	}
	identityRequireContact(t, e2.st, store.OwnerContact{
		Mode: "cleared", IDCode: "", Phone: "", PersonID: 0, Revision: clearedRevision,
	})
	for _, rec := range p.Requests() {
		if strings.HasPrefix(rec.Path, "/auth/") || rec.Path == "/sso/login" || rec.Path == "/sso/callback" {
			t.Errorf("the restart sent a login request to %s", rec.Path)
			break
		}
	}
	if forms := e2.capture.midForms(); len(forms) != 0 {
		t.Fatalf("the restart sent %d Mobile-ID init request(s), want none", len(forms))
	}

	// With cleared details the second portal again only links to setup and
	// refuses a stored push before any request.
	page := e2.d.page("/services/second/login")
	if !strings.Contains(page, `data-method="mobile-id"`) || !strings.Contains(page, "Set up login details") {
		t.Error("the cleared contact does not point the second portal to login details setup")
	}
	if strings.Contains(page, `name="method" value="mobile-id"`) {
		t.Error("the cleared contact still offers the Mobile-ID button")
	}
	status, _ := e2.d.postForm("/services/second/login", url.Values{
		"method": {string(tara.LoginMobileID)},
	})
	if status != http.StatusBadRequest {
		t.Fatalf("POST the Mobile-ID login form with cleared details = %d, want %d", status, http.StatusBadRequest)
	}

	// Restore from the known identities: the registry still offers the owner,
	// and only the phone is supplied again.
	page = e2.d.page("/login-details")
	if !strings.Contains(page, "Cleared. No push details are stored.") {
		t.Error("the cleared login details page does not say the details are cleared")
	}
	if !strings.Contains(page, "Restore from known identities") {
		t.Error("the cleared login details page offers no restore from known identities")
	}
	if !strings.Contains(page, `name="person_id" value="`+strconv.FormatInt(owner.PersonID, 10)+`"`) {
		t.Error("the cleared login details page does not offer the learned owner")
	}
	e2.capture.reset()
	e2.savePhone(owner.PersonID, idOwnerPhone)
	identityRequireContact(t, e2.st, store.OwnerContact{
		Mode: "selected", IDCode: e2eOwnerCode, Phone: idOwnerPhone,
		PersonID: owner.PersonID, Revision: clearedRevision + 1,
	})
	restored, err := e2.st.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities after the restore: %v", err)
	}
	if !identityEqual(reopened, restored) {
		t.Error("restoring the owner contact changed the learned identities")
	}

	// The restored details drive a successful Mobile-ID login on the second
	// portal with the stored code and the confirmed phone.
	e2.loginMobile("second", e2eOwnerCode)
	waitCachedActor(t, e2.st, "second", e2eOwnerCode, e2eChildCode)
	owner2 := waitKnownSources(t, e2.st, e2eOwnerCode, 2)
	child2 := waitKnownSources(t, e2.st, e2eChildCode, 2)
	identityRequireSources(t, owner2, []store.IdentitySource{
		{Service: e2eService, Role: "principal", Name: e2ePrincipal},
		{Service: "second", Role: "principal", Name: idSecondOwnerName},
	})
	identityRequireSources(t, child2, []store.IdentitySource{
		{Service: e2eService, Role: "represented", Name: e2eChild},
		{Service: "second", Role: "represented", Name: idSecondChildName},
	})
	if forms := e2.capture.midForms(); len(forms) != 1 {
		t.Fatalf("the restored Mobile-ID login sent %d init requests, want 1", len(forms))
	} else {
		identityRequireMidForm(t, forms[0], e2eOwnerCode, idOwnerPhone)
	}
	final, err := e2.st.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities after the restored login: %v", err)
	}
	if len(final) != 2 {
		t.Fatalf("the registry holds %d identities after the restored login, want 2", len(final))
	}

	if err := e2.h.stop(t); err != nil {
		t.Errorf("the second run returned %v after its context ended, want nil", err)
	}
}
