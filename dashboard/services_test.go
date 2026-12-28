package dashboard

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// servicesFixture is a dashboard with a logged-in owner over a FakeBroker that
// has the services a test asked for.
type servicesFixture struct {
	d      *Dashboard
	store  *store.Store
	clock  *fakeportal.FakeClock
	broker *taratest.FakeBroker
	cookie string // the session cookie of the logged-in owner
}

// newServicesFixture builds the fixture over a FakeBroker with the given
// services and logs the owner in.
func newServicesFixture(t *testing.T, services ...taratest.FakeService) *servicesFixture {
	t.Helper()
	fake := taratest.NewFakeBroker(services...)
	return newServicesFixtureOver(t, fake, fake)
}

// newServicesFixtureOver builds the fixture over a broker the test made itself.
// fake is the FakeBroker underneath it: the controls of the tests drive that.
func newServicesFixtureOver(t *testing.T, broker tara.Broker, fake *taratest.FakeBroker) *servicesFixture {
	t.Helper()
	s := openStore(t)
	if err := s.SetAdminHash(testAdminHash, testStart.Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash returned an error: %v", err)
	}
	clock := fakeportal.NewFakeClock(testStart)
	d, err := New(Options{
		Broker:             broker,
		Store:              s,
		Clock:              clock,
		Hosts:              []string{testHost},
		PasswordIterations: testPasswordIterations,
	})
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	// These tests are about services, not about deriving a password key.
	d.SetPasswordCheck(func(hash, password string) bool { return password == testPassword })

	fx := &servicesFixture{d: d, store: s, clock: clock, broker: fake}
	fx.cookie = fx.login(t)
	return fx
}

// login logs in with testPassword and returns the value of the session cookie.
// No failure message of this file prints it.
func (fx *servicesFixture) login(t *testing.T) string {
	t.Helper()
	rec := fx.send(t, http.MethodPost, "/login", url.Values{"password": {testPassword}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /login with the admin password: status %d, want 303", rec.Code)
	}
	c, ok := cookieNamed(rec, adminCookieName)
	if !ok {
		t.Fatal("POST /login with the admin password: the response carries no session cookie")
	}
	return c.Value
}

// send puts one request through the whole dashboard: the owner's cookie, the
// dashboard's own Host and, on a POST, the dashboard's own Origin.
func (fx *servicesFixture) send(t *testing.T, method, target string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	var payload io.Reader
	if form != nil {
		payload = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, target, payload)
	req.Host = testHost
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if method == http.MethodPost {
		req.Header.Set("Origin", "http://"+testHost)
	}
	if fx.cookie != "" {
		req.AddCookie(&http.Cookie{Name: adminCookieName, Value: fx.cookie})
	}
	rec := httptest.NewRecorder()
	fx.d.Handler().ServeHTTP(rec, req)
	return rec
}

// getServicesPage fetches the services page and returns its text. The body of a
// recorder is read once, so everything a test needs is taken from here.
func (fx *servicesFixture) getServicesPage(t *testing.T) string {
	t.Helper()
	rec := fx.send(t, http.MethodGet, "/", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /: status %d, want 200", rec.Code)
	}
	return body(t, rec)
}

// csrfToken returns the CSRF token of a freshly fetched services page.
func (fx *servicesFixture) csrfToken(t *testing.T) string {
	t.Helper()
	return csrfOfPage(t, fx.getServicesPage(t))
}

// csrfOfPage returns the CSRF token of a page whose text is already in hand.
func csrfOfPage(t *testing.T, page string) string {
	t.Helper()
	m := csrfField.FindStringSubmatch(page)
	if m == nil || m[1] == "" {
		t.Fatal("the page carries no CSRF token")
	}
	return m[1]
}

// principalSwapBroker changes a service's principal while a page is read: the
// status list still names the first one when the identities of the second one
// arrive. That is what a session replaced in the middle of a request looks
// like to the page.
type principalSwapBroker struct {
	*taratest.FakeBroker
	after tara.Status // the status the service has once its identities were read
}

func (b *principalSwapBroker) Actors(service string) ([]tara.KnownActor, error) {
	actors, err := b.FakeBroker.Actors(service)
	b.FakeBroker.SetStatus(b.after)
	return actors, err
}

// healthService is the one service most tests of this file use.
func healthService(state tara.State) taratest.FakeService {
	return taratest.FakeService{Name: "health", Title: "Terviseportaal", State: state}
}

// catalogProvider is a test portal with a manifest, used by the grouping tests.
type catalogProvider struct {
	tokensToolProvider
	title    string
	manifest service.Manifest
}

func (p catalogProvider) Title() string {
	if p.title != "" {
		return p.title
	}
	return p.tokensToolProvider.Title()
}

func (p catalogProvider) Manifest() service.Manifest { return p.manifest }

// newCatalogServicesFixture builds a logged-in dashboard over a fake broker
// with the given statuses and the given manifest-bearing providers.
func newCatalogServicesFixture(t *testing.T, providers []service.Provider, statuses []tara.Status, update *UpdateStatus) *servicesFixture {
	t.Helper()
	fakeServices := make([]taratest.FakeService, 0, len(statuses))
	for _, st := range statuses {
		fakeServices = append(fakeServices, taratest.FakeService{
			Name: st.Service, Title: st.Title, State: st.State, Principal: st.Principal,
		})
	}
	fake := taratest.NewFakeBroker(fakeServices...)
	for _, st := range statuses {
		fake.SetStatus(st)
	}
	s := openStore(t)
	if err := s.SetAdminHash(testAdminHash, testStart.Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash returned an error: %v", err)
	}
	clock := fakeportal.NewFakeClock(testStart)
	opt := Options{
		Broker:   fake,
		Store:    s,
		Services: providers,
		Clock:    clock,
		Hosts:    []string{testHost},
	}
	if update != nil {
		opt.Update = func() UpdateStatus { return *update }
	}
	d, err := New(opt)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	d.SetPasswordCheck(func(hash, password string) bool { return password == testPassword })
	fx := &servicesFixture{d: d, store: s, clock: clock, broker: fake}
	fx.cookie = fx.login(t)
	return fx
}

// TestFiftyPortals covers E19-T9: enabled services stay first with their
// update, pending and expiry details, while disabled portals live in one
// searchable Add a portal area grouped by category and stable order with safe
// local icons, text fallbacks and escaped titles.
func TestFiftyPortals(t *testing.T) {
	type portalSpec struct {
		name, title, category, icon string
		order                       int
		state                       tara.State
		reason                      string
		principal                   *tara.Actor
		expiresAt                   time.Time
	}
	enabled := []portalSpec{
		{name: "beta", title: "Beta Portal", category: "state", icon: "cross", order: 10,
			state: tara.StateConnected, principal: &tara.Actor{ID: "p", Name: "Mari Tamm"},
			expiresAt: testStart.Add(-time.Minute)},
		{name: "alpha", title: "Alpha Portal", category: "state", icon: "car", order: 20,
			state: tara.StateLoggingIn},
		{name: "gamma", title: "Gamma Portal", category: "state", icon: "flag", order: 0,
			state: tara.StateNotConnected, reason: "expired"},
	}
	var disabled []portalSpec
	for i := 0; i < 15; i++ {
		spec := portalSpec{
			name: fmt.Sprintf("lab%02d", i), title: fmt.Sprintf("Lab %02d", i),
			category: "health/labs", icon: "cross", order: 100 + i, state: tara.StateDisabled,
		}
		switch i {
		case 0:
			spec.icon = "cross"
		case 1:
			spec.title, spec.icon = "Fallback Lab", "mystery"
		case 2:
			spec.title, spec.icon = "Zeta Fallback", "bad<icon>"
		}
		disabled = append(disabled, spec)
	}
	for i := 0; i < 15; i++ {
		disabled = append(disabled, portalSpec{
			name: fmt.Sprintf("prov%02d", i), title: fmt.Sprintf("Provider %02d", i),
			category: "health/providers", icon: "flag", order: 200 + i, state: tara.StateDisabled,
		})
	}
	for i := 0; i < 17; i++ {
		spec := portalSpec{
			name: fmt.Sprintf("state%02d", i), title: fmt.Sprintf("State %02d", i),
			category: "state", icon: "car", order: 300 + i, state: tara.StateDisabled,
		}
		if i == 5 {
			spec.title = "State <script>alert(1)</script>"
		}
		disabled = append(disabled, spec)
	}

	var providers []service.Provider
	var statuses []tara.Status
	// Add enabled portals in a deliberately scrambled order: the page has to
	// show them in stable catalog order.
	for _, spec := range []portalSpec{enabled[2], enabled[1], enabled[0]} {
		providers = append(providers, catalogProvider{
			tokensToolProvider: tokensToolProvider{name: spec.name},
			title:              spec.title,
			manifest:           service.Manifest{Category: spec.category, Icon: spec.icon, Order: spec.order},
		})
		statuses = append(statuses, tara.Status{
			Service: spec.name, Title: spec.title, State: spec.state, Reason: spec.reason,
			Principal: spec.principal, ExpiresAt: spec.expiresAt,
		})
	}
	// Add disabled portals in reverse order too.
	for i := len(disabled) - 1; i >= 0; i-- {
		spec := disabled[i]
		providers = append(providers, catalogProvider{
			tokensToolProvider: tokensToolProvider{name: spec.name},
			title:              spec.title,
			manifest:           service.Manifest{Category: spec.category, Icon: spec.icon, Order: spec.order},
		})
		statuses = append(statuses, tara.Status{
			Service: spec.name, Title: spec.title, State: spec.state,
		})
	}

	update := &UpdateStatus{Current: "v1.2.3", Error: "the last check failed"}
	fx := newCatalogServicesFixture(t, providers, statuses, update)
	fx.broker.ResetCalls()
	page := fx.getServicesPage(t)

	for _, want := range []string{
		`id="catalog-search"`,
		`type="search"`,
		`data-catalog-search`,
		`<script src="/static/catalog.js" defer></script>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the services page does not contain the catalog search markup %q", want)
		}
	}
	if got := strings.Count(page, `/static/catalog.js`); got != 1 {
		t.Errorf("the services page loads catalog.js %d times, want once", got)
	}
	script := fx.send(t, http.MethodGet, "/static/catalog.js", nil)
	if script.Code != http.StatusOK {
		t.Fatalf("GET /static/catalog.js: status %d, want 200", script.Code)
	}
	scriptBody := body(t, script)
	for _, want := range []string{"data-catalog-search", "data-catalog-entry"} {
		if !strings.Contains(scriptBody, want) {
			t.Errorf("catalog.js does not handle %q", want)
		}
	}

	if !strings.Contains(page, "The last update check failed: the last check failed") {
		t.Error("the services page lost the update warning")
	}
	if !strings.Contains(page, `data-state="expired"`) || !strings.Contains(page, ">Expired<") {
		t.Error("the services page lost the expired service detail")
	}
	if !strings.Contains(page, "Login in progress") {
		t.Error("the services page lost the pending login detail")
	}

	at := func(what, needle string) int {
		t.Helper()
		i := strings.Index(page, needle)
		if i < 0 {
			t.Fatalf("%s: the page does not contain %q", what, needle)
		}
		return i
	}
	addPortal := at("catalog", "Add a portal")
	if at("update warning", "The last update check failed") > addPortal {
		t.Error("the update warning is not above the Add a portal area")
	}
	beta := at("beta", `action="/services/beta/disable"`)
	alpha := at("alpha", `action="/services/alpha/disable"`)
	gamma := at("gamma", `action="/services/gamma/disable"`)
	if !(beta < alpha && alpha < gamma && gamma < addPortal) {
		t.Error("the enabled services are not first and in stable catalog order")
	}
	for _, name := range []string{"beta", "alpha", "gamma"} {
		if strings.Contains(page[addPortal:], `action="/services/`+name+`/enable"`) {
			t.Errorf("the enabled service %q also appears in the Add a portal area", name)
		}
	}

	if got := strings.Count(page, "data-catalog-entry"); got != len(disabled) {
		t.Errorf("the catalog lists %d entries, want %d", got, len(disabled))
	}
	labsHeading := at("labs heading", "<h3>Health / Labs</h3>")
	providersHeading := at("providers heading", "<h3>Health / Providers</h3>")
	stateHeading := at("state heading", "<h3>State</h3>")
	if !(addPortal < labsHeading && labsHeading < providersHeading && providersHeading < stateHeading) {
		t.Error("the Add a portal groups are not in stable category order")
	}
	for _, spec := range disabled {
		action := `action="/services/` + spec.name + `/enable"`
		if got := strings.Count(page, action); got != 1 {
			t.Errorf("the disabled service %q has %d enable controls, want 1", spec.name, got)
		}
	}
	prev := labsHeading
	for i := 0; i < 15; i++ {
		idx := at("labs order", fmt.Sprintf(`action="/services/lab%02d/enable"`, i))
		if idx <= prev {
			t.Errorf("the labs group is not in ascending catalog order at entry %d", i)
		}
		prev = idx
	}
	if prev >= providersHeading {
		t.Error("a labs entry is outside its category group")
	}
	prev = providersHeading
	for i := 0; i < 15; i++ {
		idx := at("providers order", fmt.Sprintf(`action="/services/prov%02d/enable"`, i))
		if idx <= prev {
			t.Errorf("the providers group is not in ascending catalog order at entry %d", i)
		}
		prev = idx
	}
	if prev >= stateHeading {
		t.Error("a providers entry is outside its category group")
	}
	prev = stateHeading
	for i := 0; i < 17; i++ {
		idx := at("state order", fmt.Sprintf(`action="/services/state%02d/enable"`, i))
		if idx <= prev {
			t.Errorf("the state group is not in ascending catalog order at entry %d", i)
		}
		prev = idx
	}

	if !strings.Contains(page, "State &lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Error("the catalog does not escape a service title")
	}
	if strings.Contains(page, "State <script>alert(1)</script>") {
		t.Error("the catalog contains a service title as raw markup")
	}
	if strings.Contains(page, "mystery") || strings.Contains(page, "<img") {
		t.Error("the catalog renders an unknown or unsafe icon key")
	}
	if !strings.Contains(page, `class="service-icon"`) {
		t.Error("a known local icon is not rendered")
	}
	if !strings.Contains(page, `class="icon-text"`) || !strings.Contains(page, ">Z</span>") {
		t.Error("an unknown icon does not fall back to text")
	}

	for _, call := range fx.broker.Calls() {
		if call.Service == "" || !strings.HasPrefix(call.Service, "lab") &&
			!strings.HasPrefix(call.Service, "prov") && !strings.HasPrefix(call.Service, "state") {
			continue
		}
		t.Errorf("rendering the services page called %s on the disabled service %q", call.Method, call.Service)
	}
}

// setHealthStatus replaces the status of the fixture's health service.
func (fx *servicesFixture) setHealthStatus(state tara.State, mutate func(*tara.Status)) {
	st := tara.Status{Service: "health", Title: "Terviseportaal", State: state}
	if mutate != nil {
		mutate(&st)
	}
	fx.broker.SetStatus(st)
}

// called reports how often the broker recorded the named method for service.
func (fx *servicesFixture) called(method, service string) int {
	n := 0
	for _, c := range fx.broker.Calls() {
		if c.Method == method && c.Service == service {
			n++
		}
	}
	return n
}

func TestServicesPageShowsEachState(t *testing.T) {
	cases := []struct {
		name    string
		status  tara.Status
		want    []string
		notWant []string
	}{
		{
			name:   "disabled",
			status: tara.Status{State: tara.StateDisabled},
			want: []string{
				"Disabled",
				`action="/services/health/enable"`,
				">Enable<",
			},
			notWant: []string{
				`action="/services/health/disable"`,
				"/services/health/login",
				`action="/services/health/rediscover"`,
			},
		},
		{
			name:   "not connected, never",
			status: tara.Status{State: tara.StateNotConnected, Reason: "never"},
			want: []string{
				"Not connected",
				"never connected",
				`action="/services/health/disable"`,
				`href="/services/health/login"`,
			},
			notWant: []string{
				`action="/services/health/enable"`,
				`action="/services/health/rediscover"`,
			},
		},
		{
			name:    "not connected, expired",
			status:  tara.Status{State: tara.StateNotConnected, Reason: "expired"},
			want:    []string{"Not connected", "session expired"},
			notWant: []string{"never connected", "stored session unreadable"},
		},
		{
			name:    "not connected, unreadable",
			status:  tara.Status{State: tara.StateNotConnected, Reason: "unreadable"},
			want:    []string{"Not connected", "stored session unreadable"},
			notWant: []string{"never connected", "session expired"},
		},
		{
			name:    "recovering",
			status:  tara.Status{State: tara.StateRecovering},
			want:    []string{"Recovering", `action="/services/health/disable"`},
			notWant: []string{"Not connected", "Login in progress", "Connected", `action="/services/health/enable"`},
		},
		{
			name:    "logging in",
			status:  tara.Status{State: tara.StateLoggingIn},
			want:    []string{"Login in progress"},
			notWant: []string{"Not connected", "Recovering", "Connected"},
		},
		{
			name: "connected",
			status: tara.Status{
				State:     tara.StateConnected,
				Principal: &tara.Actor{ID: "actor-principal", Name: "Mari Tamm"},
				ExpiresAt: testStart.Add(time.Hour),
			},
			want: []string{
				"Connected",
				"Mari Tamm",
				`action="/services/health/rediscover"`,
				`action="/services/health/disable"`,
			},
			notWant: []string{`action="/services/health/enable"`, "/services/health/login"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newServicesFixture(t, healthService(tc.status.State))
			st := tc.status
			st.Service = "health"
			st.Title = "Terviseportaal"
			fx.broker.SetStatus(st)

			page := fx.getServicesPage(t)

			// Every block names the service, whatever its state.
			for _, want := range append([]string{"Terviseportaal", "health"}, tc.want...) {
				if !strings.Contains(page, want) {
					t.Errorf("the page of the %s service does not contain %q", tc.name, want)
				}
			}
			for _, notWant := range tc.notWant {
				if strings.Contains(page, notWant) {
					t.Errorf("the page of the %s service contains %q", tc.name, notWant)
				}
			}
		})
	}
}

func TestConnectedShowsDetails(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateConnected))

	expires := testStart.Add(35 * time.Minute)
	refreshed := testStart.Add(-5 * time.Minute)
	fx.setHealthStatus(tara.StateConnected, func(st *tara.Status) {
		st.Principal = &tara.Actor{ID: "actor-principal", Name: "Mari Tamm", Kind: "person", Relation: "SELF"}
		st.ExpiresAt = expires
		st.RefreshedAt = refreshed
	})
	fx.broker.SetActors("health", []tara.KnownActor{
		{Actor: tara.Actor{ID: "actor-principal", Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
			Switchable: tara.SwitchYes},
		{Actor: tara.Actor{ID: "actor-child", Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1"},
			Switchable: tara.SwitchNo},
		{Actor: tara.Actor{ID: "actor-mother", Name: "Kadri Tamm", Kind: "person", Relation: "MOTHER1"},
			Switchable: tara.SwitchUnknown},
	})

	page := fx.getServicesPage(t)

	// The two moments are shown as local times, to the minute.
	for _, want := range []string{
		"Valid until",
		expires.Local().Format("2006-01-02 15:04"),
		"Last refresh",
		refreshed.Local().Format("2006-01-02 15:04"),
		"Mari Tamm",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page of a connected service does not contain %q", want)
		}
	}

	// Every identity of the service, with its relation and whether the session
	// may act as it.
	for _, want := range []string{
		"Jaan Tamm", "CHILD1", `<td class="switch">no</td>`,
		"Kadri Tamm", "MOTHER1", `<td class="switch">unknown</td>`,
		"Mari Tamm", "SELF", `<td class="switch">yes</td>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the identity table does not contain %q", want)
		}
	}

	// Nothing is pending and the last step succeeded.
	for _, notWant := range []string{"Identity check pending", "Last error"} {
		if strings.Contains(page, notWant) {
			t.Errorf("the page of a healthy connected service contains %q", notWant)
		}
	}
}

func TestUnsettledShown(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateConnected))
	fx.setHealthStatus(tara.StateConnected, func(st *tara.Status) {
		st.Principal = &tara.Actor{ID: "actor-principal", Name: "Mari Tamm"}
		st.ExpiresAt = testStart.Add(time.Hour)
		st.Unsettled = true
		st.LastError = tara.CodeUpstream
	})

	page := fx.getServicesPage(t)
	if !strings.Contains(page, "Identity check pending") {
		t.Error("the page of an unsettled service does not say the identity check is pending")
	}
	// The last failure is shown as its code, which is all an owner may see.
	if !strings.Contains(page, "Last error: "+string(tara.CodeUpstream)) {
		t.Errorf("the page does not show the last error as its code %q", string(tara.CodeUpstream))
	}

	// A settled service shows neither line.
	fx.setHealthStatus(tara.StateConnected, func(st *tara.Status) {
		st.ExpiresAt = testStart.Add(time.Hour)
	})
	page = fx.getServicesPage(t)
	for _, notWant := range []string{"Identity check pending", "Last error"} {
		if strings.Contains(page, notWant) {
			t.Errorf("the page of a settled service contains %q", notWant)
		}
	}
}

func TestEnableCallsBroker(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateDisabled))

	csrf := fx.csrfToken(t)
	rec := fx.send(t, http.MethodPost, "/services/health/enable", url.Values{"csrf": {csrf}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /services/health/enable: status %d, want 303", rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/" {
		t.Errorf("POST /services/health/enable: Location %q, want /", loc)
	}

	if n := fx.called("Enable", "health"); n != 1 {
		t.Fatalf("the broker recorded %d Enable calls for health, want 1", n)
	}
	for _, c := range fx.broker.Calls() {
		if c.Method != "Enable" {
			continue
		}
		if c.Service != "health" {
			t.Errorf("the Enable call names service %q, want health", c.Service)
		}
		if c.By != "admin" {
			t.Errorf("the Enable call was made by %q, want admin", c.By)
		}
	}

	// The broker writes the audit row in the same transaction; the dashboard
	// writes none of its own.
	if rows := auditRows(t, fx.store); len(rows) != 1 {
		t.Errorf("the audit holds %d rows after an enable, want only the login row", len(rows))
	}

	// The new state is on the page the owner lands on.
	page := fx.getServicesPage(t)
	if !strings.Contains(page, "Not connected") {
		t.Error("the page after enabling does not show the enabled service as not connected")
	}
}

func TestDisableCallsBroker(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))
	fx.setHealthStatus(tara.StateNotConnected, func(st *tara.Status) { st.Reason = "expired" })

	csrf := fx.csrfToken(t)
	rec := fx.send(t, http.MethodPost, "/services/health/disable", url.Values{"csrf": {csrf}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /services/health/disable: status %d, want 303", rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/" {
		t.Errorf("POST /services/health/disable: Location %q, want /", loc)
	}

	if n := fx.called("Disable", "health"); n != 1 {
		t.Fatalf("the broker recorded %d Disable calls for health, want 1", n)
	}
	for _, c := range fx.broker.Calls() {
		if c.Method == "Disable" && c.By != "admin" {
			t.Errorf("the Disable call was made by %q, want admin", c.By)
		}
	}
	if rows := auditRows(t, fx.store); len(rows) != 1 {
		t.Errorf("the audit holds %d rows after a disable, want only the login row", len(rows))
	}
}

func TestRediscoverWritesAudit(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateConnected))
	fx.setHealthStatus(tara.StateConnected, nil)

	csrf := fx.csrfToken(t)
	rec := fx.send(t, http.MethodPost, "/services/health/rediscover", url.Values{"csrf": {csrf}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /services/health/rediscover: status %d, want 303", rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/" {
		t.Errorf("POST /services/health/rediscover: Location %q, want /", loc)
	}
	if n := fx.called("Rediscover", "health"); n != 1 {
		t.Fatalf("the broker recorded %d Rediscover calls for health, want 1", n)
	}

	// The login row and the rediscovery row, newest first.
	rows := auditRows(t, fx.store)
	if len(rows) != 2 {
		t.Fatalf("the audit holds %d rows after a rediscovery, want 2", len(rows))
	}
	got := rows[0]
	if got.Kind != "admin" {
		t.Errorf("the rediscovery audit row's kind is not %q", "admin")
	}
	if got.Agent != "admin" {
		t.Errorf("the rediscovery audit row's agent is not %q", "admin")
	}
	if got.Tool != "rediscover" {
		t.Errorf("the rediscovery audit row's tool is not %q", "rediscover")
	}
	if got.Service != "health" {
		t.Errorf("the rediscovery audit row's service is not %q", "health")
	}
	if got.Outcome != "ok" {
		t.Errorf("the rediscovery audit row's outcome is not %q", "ok")
	}
	if want := testStart.Unix(); got.At != want {
		t.Errorf("the rediscovery audit row's at is not the clock's time %d", want)
	}
}

func TestBrokerErrorShownAsCode(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateDisabled))

	// The broker's own message is text an owner must not see: only its code
	// reaches the page.
	const brokerText = "the disk made a noise"
	fx.broker.FailNext("Enable", tara.Errf(tara.CodeStorage, brokerText))

	csrf := fx.csrfToken(t)
	rec := fx.send(t, http.MethodPost, "/services/health/enable", url.Values{"csrf": {csrf}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /services/health/enable after a broker failure: status %d, want 303", rec.Code)
	}

	page := fx.getServicesPage(t)
	if !strings.Contains(page, string(tara.CodeStorage)) {
		t.Errorf("the page after a failed enable does not show the code %q", string(tara.CodeStorage))
	}
	if strings.Contains(page, brokerText) {
		t.Error("the page after a failed enable shows the broker's own message")
	}

	// The code is shown once: the next page has forgotten it.
	page = fx.getServicesPage(t)
	if strings.Contains(page, string(tara.CodeStorage)) {
		t.Errorf("the page shows the code %q a second time", string(tara.CodeStorage))
	}
}

func TestUnknownServiceIs404(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))

	csrf := fx.csrfToken(t)
	for _, path := range []string{
		"/services/nope/enable",
		"/services/nope/disable",
		"/services/nope/rediscover",
	} {
		rec := fx.send(t, http.MethodPost, path, url.Values{"csrf": {csrf}})
		if rec.Code != http.StatusNotFound {
			t.Errorf("POST %s for an unknown service: status %d, want 404", path, rec.Code)
		}
	}

	// Nothing was attempted on a service that does not exist.
	for _, method := range []string{"Enable", "Disable", "Rediscover"} {
		if n := fx.called(method, "nope"); n != 0 {
			t.Errorf("the broker recorded %d %s calls for the unknown service, want none", n, method)
		}
	}
}

func TestPageEscapesNames(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateConnected))
	fx.setHealthStatus(tara.StateConnected, func(st *tara.Status) {
		st.Principal = &tara.Actor{ID: "actor-principal", Name: `Mari <script>alert(1)</script>`}
		st.ExpiresAt = testStart.Add(time.Hour)
	})
	fx.broker.SetActors("health", []tara.KnownActor{
		{Actor: tara.Actor{ID: "actor-child", Name: `Jaan <b>bold</b>`, Relation: "CHILD1"},
			Switchable: tara.SwitchYes},
	})

	page := fx.getServicesPage(t)
	if strings.Contains(page, "<script>alert(1)</script>") {
		t.Error("the page contains the principal name as markup")
	}
	if !strings.Contains(page, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Error("the page does not contain the escaped principal name")
	}
	if strings.Contains(page, "<b>bold</b>") {
		t.Error("the page contains an identity name as markup")
	}
	if !strings.Contains(page, "&lt;b&gt;bold&lt;/b&gt;") {
		t.Error("the page does not contain the escaped identity name")
	}
}

func TestStorageFailureBanner(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateDisabled))

	// A store that cannot be used: the daemon refuses every request and says
	// what the owner has to fix.
	if err := fx.store.Close(); err != nil {
		t.Fatalf("Close returned an error: %v", err)
	}
	rec := fx.send(t, http.MethodGet, "/", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET / with an unusable store: status %d, want 503", rec.Code)
	}
	if page := body(t, rec); !strings.Contains(page, storageFailureText) {
		t.Error("the answer of an unusable store does not carry the storage-failure line")
	}

	// A page that renders while the store is unhealthy carries the line at the
	// top, above the services. The setup guard answers before any page can
	// render while the store is down, so the page is rendered here directly.
	page := fx.d.servicesPage()
	rendered := httptest.NewRecorder()
	fx.d.render(rendered, httptest.NewRequest(http.MethodGet, "/", nil), http.StatusOK, "services", page)
	pageText := body(t, rendered)

	at := strings.Index(pageText, storageFailureText)
	if at < 0 {
		t.Fatal("the rendered page does not carry the storage-failure line")
	}
	if main := strings.Index(pageText, "<main"); main < 0 || at > main {
		t.Error("the storage-failure line is not at the top of the page")
	}
	if !strings.Contains(pageText, "Terviseportaal") {
		t.Error("the rendered page does not carry the service it was given")
	}
}

// TestConfirmedActorsOutcomes: the shared identity read returns the identities
// of the principal the caller named, or says that the principal changed, that
// the service is not connected, or that a read failed with its code.
func TestConfirmedActorsOutcomes(t *testing.T) {
	mari := tara.Actor{ID: "actor-mari", Name: "Mari Tamm", Kind: "person", Relation: "SELF"}
	jaan := tara.KnownActor{
		Actor:      tara.Actor{ID: "actor-jaan", Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1"},
		Switchable: tara.SwitchYes,
	}
	connectedHealth := func(principal tara.Actor, actors ...tara.KnownActor) taratest.FakeService {
		return taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &principal, Actors: actors,
		}
	}

	t.Run("confirmed", func(t *testing.T) {
		fx := newServicesFixture(t, connectedHealth(mari, jaan))
		res := fx.d.confirmedActors("health", true)
		if res.Outcome != identitiesOK {
			t.Errorf("confirmedActors ended in outcome %d, want identitiesOK", res.Outcome)
		}
		if res.Principal != mari.ID {
			t.Errorf("confirmedActors confirmed principal %q, want %q", res.Principal, mari.ID)
		}
		if len(res.Actors) != 1 || res.Actors[0].ID != jaan.ID ||
			res.Actors[0].Name != jaan.Name || res.Actors[0].Relation != jaan.Relation {
			t.Errorf("confirmedActors returned %d actors, want the one identity the broker lists", len(res.Actors))
		}
		if res.Code != "" {
			t.Errorf("confirmedActors code = %q, want none", string(res.Code))
		}
	})

	t.Run("reports the broker's current principal", func(t *testing.T) {
		fx := newServicesFixture(t, connectedHealth(mari, jaan))
		fx.broker.SetStatus(otherPrincipal())
		res := fx.d.confirmedActors("health", true)
		if res.Outcome != identitiesOK {
			t.Errorf("confirmedActors after a session switch ended in outcome %d, want identitiesOK for the current principal", res.Outcome)
		}
		if res.Principal != "actor-kadri" {
			t.Errorf("confirmedActors confirmed principal %q, want the broker's current principal %q", res.Principal, "actor-kadri")
		}
	})

	t.Run("changed during read", func(t *testing.T) {
		fake := taratest.NewFakeBroker(connectedHealth(mari, jaan))
		broker := &swappingBroker{FakeBroker: fake, after: otherPrincipal(), swaps: 1}
		fx := newServicesFixtureOver(t, broker, fake)
		res := fx.d.confirmedActors("health", true)
		if res.Outcome != identitiesChanged {
			t.Errorf("confirmedActors after a switch during the read ended in outcome %d, want identitiesChanged", res.Outcome)
		}
		if len(res.Actors) != 0 {
			t.Errorf("confirmedActors returned %d actors for a principal that changed during the read, want none", len(res.Actors))
		}
	})

	t.Run("not connected", func(t *testing.T) {
		fake := taratest.NewFakeBroker(connectedHealth(mari, jaan))
		fake.SetStatus(tara.Status{
			Service: "health", Title: "Terviseportaal", State: tara.StateNotConnected,
			Reason: "expired", Principal: &mari,
		})
		fx := newServicesFixtureOver(t, fake, fake)
		res := fx.d.confirmedActors("health", true)
		if res.Outcome != identitiesOffline {
			t.Errorf("confirmedActors of a service that is not connected ended in outcome %d, want identitiesOffline", res.Outcome)
		}
		if res.Principal != mari.ID {
			t.Errorf("confirmedActors of an offline service confirmed principal %q, want %q", res.Principal, mari.ID)
		}
		if len(res.Actors) != 1 || res.Actors[0].ID != jaan.ID {
			t.Errorf("confirmedActors of an offline service returned %d actors, want the identity the broker still lists", len(res.Actors))
		}

		// For validation, a disconnected service is refused before its
		// identities are read.
		fake.ResetCalls()
		res = fx.d.confirmedActors("health", false)
		if res.Outcome != identitiesOffline {
			t.Errorf("confirmedActors without offline identities ended in outcome %d, want identitiesOffline", res.Outcome)
		}
		if len(res.Actors) != 0 {
			t.Errorf("confirmedActors without offline identities returned %d actors, want none", len(res.Actors))
		}
		assertServiceReads(t, fake, "health", 0, 1)
	})

	t.Run("not connected without a principal", func(t *testing.T) {
		fake := taratest.NewFakeBroker(connectedHealth(mari, jaan))
		fake.SetStatus(tara.Status{
			Service: "health", Title: "Terviseportaal", State: tara.StateNotConnected, Reason: "expired",
		})
		fx := newServicesFixtureOver(t, fake, fake)
		fake.ResetCalls()
		res := fx.d.confirmedActors("health", false)
		if res.Outcome != identitiesOffline {
			t.Errorf("confirmedActors of a disconnected service ended in outcome %d, want identitiesOffline", res.Outcome)
		}
		if res.Principal != "" {
			t.Errorf("confirmedActors of a disconnected service confirmed principal %q, want none", res.Principal)
		}
		if len(res.Actors) != 0 {
			t.Errorf("confirmedActors of a disconnected service returned %d actors, want none", len(res.Actors))
		}
		assertServiceReads(t, fake, "health", 0, 1)
	})

	t.Run("identity read fails", func(t *testing.T) {
		fx := newServicesFixture(t, connectedHealth(mari, jaan))
		fx.broker.FailNext("Actors", tara.Errf(tara.CodeUpstream, "the portal said no"))
		res := fx.d.confirmedActors("health", true)
		if res.Outcome != identitiesFailed {
			t.Errorf("confirmedActors after a failed identity read ended in outcome %d, want identitiesFailed", res.Outcome)
		}
		if res.Code != tara.CodeUpstream {
			t.Errorf("confirmedActors code = %q, want %q", string(res.Code), string(tara.CodeUpstream))
		}
		if res.Stage != identitiesStageActors {
			t.Errorf("confirmedActors stage = %d, want the identity-read stage", res.Stage)
		}
		if len(res.Actors) != 0 {
			t.Errorf("confirmedActors returned %d actors after a failed read, want none", len(res.Actors))
		}
	})

	t.Run("status read fails", func(t *testing.T) {
		fx := newServicesFixture(t, connectedHealth(mari, jaan))
		fx.broker.FailNext("Status", tara.Errf(tara.CodeStorage, "the disk made a noise"))
		res := fx.d.confirmedActors("health", true)
		if res.Outcome != identitiesFailed {
			t.Errorf("confirmedActors after a failed status read ended in outcome %d, want identitiesFailed", res.Outcome)
		}
		if res.Code != tara.CodeStorage {
			t.Errorf("confirmedActors code = %q, want %q", string(res.Code), string(tara.CodeStorage))
		}
		if res.Stage != identitiesStageStatusBefore {
			t.Errorf("confirmedActors stage = %d, want the initial-status stage", res.Stage)
		}
	})

	t.Run("unknown service", func(t *testing.T) {
		fx := newServicesFixture(t, connectedHealth(mari, jaan))
		res := fx.d.confirmedActors("nosuch", true)
		if res.Outcome != identitiesFailed {
			t.Errorf("confirmedActors of an unknown service ended in outcome %d, want identitiesFailed", res.Outcome)
		}
		if res.Code != tara.CodeBadRequest {
			t.Errorf("confirmedActors code = %q, want %q", string(res.Code), string(tara.CodeBadRequest))
		}
		if res.Stage != identitiesStageStatusBefore {
			t.Errorf("confirmedActors stage = %d, want the initial-status stage", res.Stage)
		}
	})
}

// TestPrincipalChangeDropsActors: the identities of one principal must never be
// shown under another. The status list and the identity lists are two reads,
// and a session can be replaced between them.
func TestPrincipalChangeDropsActors(t *testing.T) {
	fake := taratest.NewFakeBroker(taratest.FakeService{Name: "health", Title: "Terviseportaal"})
	fake.SetStatus(tara.Status{
		Service: "health", Title: "Terviseportaal", State: tara.StateConnected,
		Principal: &tara.Actor{ID: "actor-mari", Name: "Mari Tamm"},
		ExpiresAt: testStart.Add(time.Hour),
	})
	// The identities belong to the principal the session resolves to now.
	fake.SetActors("health", []tara.KnownActor{{
		Actor:      tara.Actor{ID: "actor-jaan", Name: "Jaan Tamm", Relation: "CHILD1"},
		Switchable: tara.SwitchYes,
	}})
	broker := &principalSwapBroker{
		FakeBroker: fake,
		after: tara.Status{
			Service: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: "actor-jaan", Name: "Jaan Tamm"},
			ExpiresAt: testStart.Add(time.Hour),
		},
	}
	fx := newServicesFixtureOver(t, broker, fake)

	page := fx.getServicesPage(t)
	if strings.Contains(page, "Jaan Tamm") {
		t.Error("the page shows the identities of a principal the status list did not name")
	}
	if !strings.Contains(page, "Mari Tamm") {
		t.Error("the page does not name the principal the status list named")
	}
}

// TestActorFailureKeepsThePage: one service whose identities cannot be read
// must not cost the owner the whole page.
func TestActorFailureKeepsThePage(t *testing.T) {
	fake := taratest.NewFakeBroker(
		taratest.FakeService{Name: "health", Title: "Terviseportaal", State: tara.StateConnected},
		taratest.FakeService{Name: "emta", Title: "e-MTA", State: tara.StateConnected},
	)
	fake.SetActors("emta", []tara.KnownActor{{
		Actor:      tara.Actor{ID: "actor-kadri", Name: "Kadri Tamm", Relation: "SELF"},
		Switchable: tara.SwitchYes,
	}})
	fx := newServicesFixtureOver(t, fake, fake)

	// The identities of the first service in the list cannot be read.
	const brokerText = "the portal said no"
	fake.FailNext("Actors", tara.Errf(tara.CodeUpstream, brokerText))

	page := fx.getServicesPage(t)
	for _, want := range []string{
		"Terviseportaal",
		"e-MTA",
		"Kadri Tamm",
		"Identities unavailable: " + string(tara.CodeUpstream),
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page after a failed identity list does not contain %q", want)
		}
	}
	if strings.Contains(page, brokerText) {
		t.Error("the page after a failed identity list shows the broker's own message")
	}
}

// TestKnownServiceBadRequestIsNot404: a 404 says the name is not a service of
// this daemon. An action on a known service that fails with bad_request is a
// failure of that action, and is shown like every other code.
func TestKnownServiceBadRequestIsNot404(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateDisabled))

	const brokerText = "the session cannot do this"
	fx.broker.FailNext("Enable", tara.Errf(tara.CodeBadRequest, brokerText))

	csrf := fx.csrfToken(t)
	rec := fx.send(t, http.MethodPost, "/services/health/enable", url.Values{"csrf": {csrf}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /services/health/enable on a known service: status %d, want 303", rec.Code)
	}

	page := fx.getServicesPage(t)
	if !strings.Contains(page, string(tara.CodeBadRequest)) {
		t.Errorf("the page after a failed action does not show the code %q", string(tara.CodeBadRequest))
	}
	if strings.Contains(page, brokerText) {
		t.Error("the page after a failed action shows the broker's own message")
	}
}

// TestFlashShownOnAnyPage: the error of a state change belongs to the session,
// not to one page. An owner who lands on the login page must not lose it.
func TestFlashShownOnAnyPage(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateDisabled))

	fx.broker.FailNext("Enable", tara.Errf(tara.CodeStorage, "the disk made a noise"))
	csrf := fx.csrfToken(t)
	if rec := fx.send(t, http.MethodPost, "/services/health/enable", url.Values{"csrf": {csrf}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /services/health/enable after a broker failure: status %d, want 303", rec.Code)
	}

	rec := fx.send(t, http.MethodGet, "/login", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /login with a session: status %d, want 200", rec.Code)
	}
	if page := body(t, rec); !strings.Contains(page, string(tara.CodeStorage)) {
		t.Errorf("the login page does not show the pending code %q", string(tara.CodeStorage))
	}

	// Shown once, on whichever page came next.
	if page := fx.getServicesPage(t); strings.Contains(page, string(tara.CodeStorage)) {
		t.Errorf("the page shows the code %q a second time", string(tara.CodeStorage))
	}
}

// TestFlashSurvivesManySessions: an unread error belongs to its session until
// that session reads it. Other sessions failing must not erase it.
func TestFlashSurvivesManySessions(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateDisabled))

	// The first session's unread failure.
	first := fx.cookie
	fx.broker.FailNext("Enable", tara.Errf(tara.CodeStorage, "the disk made a noise"))
	csrf := fx.csrfToken(t)
	if rec := fx.send(t, http.MethodPost, "/services/health/enable", url.Values{"csrf": {csrf}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /services/health/enable after a broker failure: status %d, want 303", rec.Code)
	}

	// Many more sessions, each with a failure of its own.
	for i := 0; i < 300; i++ {
		fx.cookie = fx.login(t)
		fx.broker.FailNext("Enable", tara.Errf(tara.CodeStorage, "the disk made a noise"))
		csrf := fx.csrfToken(t)
		if rec := fx.send(t, http.MethodPost, "/services/health/enable", url.Values{"csrf": {csrf}}); rec.Code != http.StatusSeeOther {
			t.Fatalf("enable %d: status %d, want 303", i, rec.Code)
		}
	}

	fx.cookie = first
	if page := fx.getServicesPage(t); !strings.Contains(page, string(tara.CodeStorage)) {
		t.Errorf("the error of the first session was lost among the errors of other sessions (page does not show %q)", string(tara.CodeStorage))
	}
}

// TestFlashPrunedWithItsSession: a code belongs to the session that made it.
// Once that session is gone the code is garbage and must not be kept.
func TestFlashPrunedWithItsSession(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateDisabled))

	// Two sessions, each with an unread error.
	for i := 0; i < 2; i++ {
		fx.cookie = fx.login(t)
		fx.broker.FailNext("Enable", tara.Errf(tara.CodeStorage, "the disk made a noise"))
		csrf := fx.csrfToken(t)
		if rec := fx.send(t, http.MethodPost, "/services/health/enable", url.Values{"csrf": {csrf}}); rec.Code != http.StatusSeeOther {
			t.Fatalf("enable %d: status %d, want 303", i, rec.Code)
		}
	}
	if n := fx.d.FlashCount(); n != 2 {
		t.Fatalf("the dashboard keeps %d unread codes, want 2", n)
	}

	// Both sessions idle out; a third one fails and is the only one left.
	fx.clock.Advance(31 * time.Minute)
	fx.cookie = fx.login(t)
	fx.broker.FailNext("Enable", tara.Errf(tara.CodeStorage, "the disk made a noise"))
	csrf := fx.csrfToken(t)
	if rec := fx.send(t, http.MethodPost, "/services/health/enable", url.Values{"csrf": {csrf}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("the enable of the new session: status %d, want 303", rec.Code)
	}

	if n := fx.d.FlashCount(); n != 1 {
		t.Errorf("the dashboard keeps %d unread codes, want 1: the codes of the sessions that are gone must be dropped", n)
	}
}

// TestServicesShowsNextStep: once a service is connected and no live agent
// token exists, the services page shows the one command the owner runs next,
// above the service list. The box runs nothing and writes nothing.
func TestServicesShowsNextStep(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateConnected))

	auditBefore, err := fx.store.AuditList(0, 200)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	page := fx.getServicesPage(t)

	for _, want := range []string{
		"Next: connect an agent",
		"Run this in a terminal on this computer:",
		"<code>tara-brokerd agents install</code>",
		`id="copy-token"`,
		`/static/copy.js`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the services page with a connected service and no token does not contain %q", want)
		}
	}
	box := strings.Index(page, "Next: connect an agent")
	list := strings.Index(page, `class="service"`)
	if box < 0 || list < 0 || box > list {
		t.Errorf("the next-step box is not above the service list (box at %d, list at %d)", box, list)
	}
	auditAfter, err := fx.store.AuditList(0, 200)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	if len(auditAfter) != len(auditBefore) {
		t.Errorf("reading the services page wrote %d audit rows, want 0", len(auditAfter)-len(auditBefore))
	}

	// A revoked token is not a token an agent can use: the box stays.
	tok, _ := seedToken(t, fx.store, "old")
	if err := fx.store.RevokeToken(tok.ID, testStart.Unix(), nil); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	page = fx.getServicesPage(t)
	if !strings.Contains(page, "Next: connect an agent") {
		t.Error("the services page with only a revoked token does not show the next step")
	}
}

// TestServicesHidesNextStepWithToken: a live token already connects an agent,
// so the services page offers no next step.
func TestServicesHidesNextStepWithToken(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateConnected))
	if page := fx.getServicesPage(t); !strings.Contains(page, "Next: connect an agent") {
		t.Fatal("the services page with a connected service and no token does not show the next step")
	}
	seedToken(t, fx.store, "laptop")

	page := fx.getServicesPage(t)
	for _, notWant := range []string{
		"Next: connect an agent",
		"Run this in a terminal on this computer:",
		"tara-brokerd agents install",
	} {
		if strings.Contains(page, notWant) {
			t.Errorf("the services page with a live token contains %q", notWant)
		}
	}
	if !strings.Contains(page, "Terviseportaal") {
		t.Error("the services page does not show the connected service")
	}
}

// TestServicesHidesNextStepNotConnected: nothing is connected yet, so the next
// step is to connect a service, not to connect an agent.
func TestServicesHidesNextStepNotConnected(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateConnected))
	if page := fx.getServicesPage(t); !strings.Contains(page, "Next: connect an agent") {
		t.Fatal("the services page with a connected service and no token does not show the next step")
	}
	fx.setHealthStatus(tara.StateNotConnected, nil)

	page := fx.getServicesPage(t)
	for _, notWant := range []string{
		"Next: connect an agent",
		"Run this in a terminal on this computer:",
		"tara-brokerd agents install",
	} {
		if strings.Contains(page, notWant) {
			t.Errorf("the services page with no connected service contains %q", notWant)
		}
	}
	if !strings.Contains(page, "Terviseportaal") {
		t.Error("the services page does not show the service")
	}
}

// newUpdateFixture builds a logged-in dashboard whose update accessor returns
// the status the test controls.
func newUpdateFixture(t *testing.T, status *UpdateStatus, services ...taratest.FakeService) *servicesFixture {
	t.Helper()
	fake := taratest.NewFakeBroker(services...)
	s := openStore(t)
	if err := s.SetAdminHash(testAdminHash, testStart.Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash returned an error: %v", err)
	}
	clock := fakeportal.NewFakeClock(testStart)
	d, err := New(Options{
		Broker:             fake,
		Store:              s,
		Clock:              clock,
		Hosts:              []string{testHost},
		Update:             func() UpdateStatus { return *status },
		PasswordIterations: testPasswordIterations,
	})
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	d.SetPasswordCheck(func(hash, password string) bool { return password == testPassword })
	fx := &servicesFixture{d: d, store: s, clock: clock, broker: fake}
	fx.cookie = fx.login(t)
	return fx
}

// TestUpdateBoxAuto: a newer release in auto mode with a pending tag is shown
// at the top of the services page with the quiet-hour sentence.
func TestUpdateBoxAuto(t *testing.T) {
	status := &UpdateStatus{
		Current: "v1.2.3",
		Latest:  "v1.2.4",
		Newer:   true,
		Mode:    "auto",
		Pending: "v1.2.4",
		GOOS:    "linux",
	}
	fx := newUpdateFixture(t, status, healthService(tara.StateDisabled))

	page := fx.getServicesPage(t)
	for _, want := range []string{
		"Version v1.2.4 is available (you run v1.2.3).",
		"It installs itself tonight at 04:00.",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the services page with an auto update does not contain %q", want)
		}
	}
	box := strings.Index(page, "Version v1.2.4 is available")
	list := strings.Index(page, `class="service"`)
	if box < 0 || list < 0 || box > list {
		t.Errorf("the update box is not above the service list (box at %d, list at %d)", box, list)
	}
	for _, notWant := range []string{
		"brew upgrade tara-broker",
		"tara-brokerd update",
		"The last update check failed",
	} {
		if strings.Contains(page, notWant) {
			t.Errorf("the services page with an auto update contains %q", notWant)
		}
	}
}

// TestUpdateBoxMacOS: in report mode on macOS the box shows the brew command
// in code with the existing copy button.
func TestUpdateBoxMacOS(t *testing.T) {
	status := &UpdateStatus{
		Current: "v1.2.3",
		Latest:  "v1.2.4",
		Newer:   true,
		Mode:    "report",
		GOOS:    "darwin",
	}
	fx := newUpdateFixture(t, status, healthService(tara.StateDisabled))

	page := fx.getServicesPage(t)
	for _, want := range []string{
		"Version v1.2.4 is available (you run v1.2.3).",
		"<code>brew upgrade tara-broker &amp;&amp; brew services restart tara-broker</code>",
		`id="copy-update"`,
		"/static/copy.js",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the services page with a macOS update does not contain %q", want)
		}
	}
	for _, notWant := range []string{
		"It installs itself tonight at 04:00.",
		"tara-brokerd update",
		"The last update check failed",
	} {
		if strings.Contains(page, notWant) {
			t.Errorf("the services page with a macOS update contains %q", notWant)
		}
	}
}

// TestUpdateBoxHiddenWhenCurrent: the box shows what the daemon decided. The
// version texts are not compared here (the comparison cases live in the
// daemon's TestDashboardUpdateStatus); Newer alone opens and closes the box.
func TestUpdateBoxHiddenWhenCurrent(t *testing.T) {
	cases := []struct {
		name    string
		status  UpdateStatus
		wantBox bool
	}{
		{
			// The control row makes this test fail if the box never shows at
			// all, so the hidden rows below prove the condition, not absence.
			name:    "the daemon says newer (control)",
			status:  UpdateStatus{Current: "v1.2.3", Latest: "v1.2.4", Newer: true, Mode: "auto", Pending: "v1.2.4", GOOS: "linux"},
			wantBox: true,
		},
		{
			name:   "the daemon says not newer, whatever the texts look like",
			status: UpdateStatus{Current: "v1.2.3", Latest: "v1.2.4", Newer: false, Mode: "auto", GOOS: "linux"},
		},
		{
			name:   "no latest yet",
			status: UpdateStatus{Current: "v1.2.3", Mode: "report", GOOS: "linux"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status := tc.status
			fx := newUpdateFixture(t, &status, healthService(tara.StateDisabled))
			page := fx.getServicesPage(t)
			if tc.wantBox {
				if !strings.Contains(page, "Version v1.2.4 is available (you run v1.2.3).") {
					t.Fatal("the control row with a newer release has no update box")
				}
				return
			}
			for _, notWant := range []string{
				"is available",
				"It installs itself tonight at 04:00.",
				"tara-brokerd update",
				"The last update check failed",
			} {
				if strings.Contains(page, notWant) {
					t.Errorf("the services page for %s contains %q", tc.name, notWant)
				}
			}
		})
	}
}

// TestUpdateBoxShowsTheGivenTexts: the box prints the daemon's version texts
// exactly as they arrive. The dashboard parses no versions: the daemon formats
// the texts and decides Newer.
func TestUpdateBoxShowsTheGivenTexts(t *testing.T) {
	status := &UpdateStatus{
		Current: "1.2.3-rc1",
		Latest:  "next-release",
		Newer:   true,
		Mode:    "report",
		GOOS:    "linux",
	}
	fx := newUpdateFixture(t, status, healthService(tara.StateDisabled))

	page := fx.getServicesPage(t)
	const want = "Version next-release is available (you run 1.2.3-rc1)."
	if !strings.Contains(page, want) {
		t.Errorf("the services page with the daemon's texts does not contain %q", want)
	}
}

// TestUpdateBoxError: a failed last update check is shown in the warning style;
// a newer release in report mode on Linux is shown with the update command.
func TestUpdateBoxError(t *testing.T) {
	const checkErr = "the release check got an unexpected status code"
	status := &UpdateStatus{
		Current: "v1.2.3",
		Latest:  "v1.2.4",
		Newer:   true,
		Mode:    "report",
		GOOS:    "linux",
		Error:   checkErr,
	}
	fx := newUpdateFixture(t, status, healthService(tara.StateDisabled))
	page := fx.getServicesPage(t)
	for _, want := range []string{
		"Version v1.2.4 is available (you run v1.2.3).",
		"tara-brokerd update",
		`class="warning"`,
		"The last update check failed: " + checkErr,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the services page with a failed update check does not contain %q", want)
		}
	}

	// A failure is shown even when the daemon knows no newer release.
	status.Latest = ""
	status.Newer = false
	page = fx.getServicesPage(t)
	for _, want := range []string{
		`class="warning"`,
		"The last update check failed: " + checkErr,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the services page with only a failed update check does not contain %q", want)
		}
	}
	if strings.Contains(page, "is available") {
		t.Error("the services page with only a failed update check claims a release is available")
	}
}

// TestFooterShowsVersion: every page shows the running version in its footer.
func TestFooterShowsVersion(t *testing.T) {
	status := &UpdateStatus{Current: "v1.2.3", Latest: "v1.2.3", Mode: "report", GOOS: "linux"}
	fx := newUpdateFixture(t, status, healthService(tara.StateDisabled))

	for _, path := range []string{"/", "/tokens", "/audit", "/password"} {
		rec := fx.send(t, http.MethodGet, path, nil)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s: status %d, want 200", path, rec.Code)
			continue
		}
		page := body(t, rec)
		if !strings.Contains(page, "tara-brokerd v1.2.3") {
			t.Errorf("GET %s: the page does not show the running version in its footer", path)
		}
		if !strings.Contains(page, "<footer") {
			t.Errorf("GET %s: the page has no footer", path)
		}
	}
}

// TestServicesBothCopyPrompts: when both the next-step prompt and the macOS
// update prompt appear, copy.js is loaded once, every control has a unique id,
// and each button is bound to its own command and feedback.
func TestServicesBothCopyPrompts(t *testing.T) {
	status := &UpdateStatus{
		Current: "v1.2.3",
		Latest:  "v1.2.4",
		Newer:   true,
		Mode:    "report",
		GOOS:    "darwin",
	}
	fx := newUpdateFixture(t, status, healthService(tara.StateConnected))

	page := fx.getServicesPage(t)
	for _, want := range []string{
		"Next: connect an agent",
		"Version v1.2.4 is available (you run v1.2.3).",
		"<code>brew upgrade tara-broker &amp;&amp; brew services restart tara-broker</code>",
		"<code>tara-brokerd agents install</code>",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the services page with both prompts does not contain %q", want)
		}
	}
	if got := strings.Count(page, "/static/copy.js"); got != 1 {
		t.Errorf("the services page loads copy.js %d times, want 1", got)
	}

	seen := make(map[string]int)
	for _, m := range regexp.MustCompile(`\bid="([^"]+)"`).FindAllStringSubmatch(page, -1) {
		seen[m[1]]++
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("the services page repeats id %q %d times, want once", id, n)
		}
	}
	for _, id := range []string{"copy-token", "copy-update", "copy-status", "copy-update-status"} {
		if seen[id] != 1 {
			t.Errorf("the services page has id %q %d times, want once", id, seen[id])
		}
	}
	for _, want := range []string{
		`id="copy-token" data-copy-source="next-step-command" data-copy-status="copy-status"`,
		`id="copy-update" data-copy-source="update-command" data-copy-status="copy-update-status"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the services page does not bind the copy button as %q", want)
		}
	}
}

// TestServiceConnectedIsGreen: a service that is connected, last refreshed
// without error and whose session has not expired is shown as green.
func TestServiceConnectedIsGreen(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateConnected))
	expires := testStart.Add(30 * time.Minute)
	refreshed := testStart.Add(-5 * time.Minute)
	fx.setHealthStatus(tara.StateConnected, func(st *tara.Status) {
		st.Principal = &tara.Actor{ID: "actor-principal", Name: "Mari Tamm"}
		st.ExpiresAt = expires
		st.RefreshedAt = refreshed
	})

	page := fx.getServicesPage(t)
	for _, want := range []string{
		`data-state="connected"`,
		">Connected<",
		expires.Local().Format("2006-01-02 15:04"),
		refreshed.Local().Format("2006-01-02 15:04"),
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page of a healthy connected service does not contain %q", want)
		}
	}
	for _, notWant := range []string{
		`data-state="degraded"`,
		`data-state="expired"`,
		"Connected, refresh failing",
		"Expired",
		"The last refresh that worked was at",
		"Last error",
	} {
		if strings.Contains(page, notWant) {
			t.Errorf("the page of a healthy connected service contains %q", notWant)
		}
	}
}

// TestServiceDegradedWhenRefreshFails: a connected service whose last refresh
// failed is shown as degraded, in the warning colour, with the two moments
// that say how long the session still works.
func TestServiceDegradedWhenRefreshFails(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateConnected))
	expires := testStart.Add(30 * time.Minute)
	refreshed := testStart.Add(-10 * time.Minute)
	fx.setHealthStatus(tara.StateConnected, func(st *tara.Status) {
		st.Principal = &tara.Actor{ID: "actor-principal", Name: "Mari Tamm"}
		st.ExpiresAt = expires
		st.RefreshedAt = refreshed
		st.LastError = tara.CodeUpstream
	})

	page := fx.getServicesPage(t)
	sentence := "The last refresh that worked was at " + refreshed.Local().Format("2006-01-02 15:04") +
		". The session ends at " + expires.Local().Format("2006-01-02 15:04") +
		" unless a refresh works before then."
	for _, want := range []string{
		`data-state="degraded"`,
		"Connected, refresh failing",
		sentence,
		"Last error: " + string(tara.CodeUpstream),
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page of a degrading service does not contain %q", want)
		}
	}
	for _, notWant := range []string{
		`data-state="connected"`,
		`data-state="expired"`,
		">Connected<",
	} {
		if strings.Contains(page, notWant) {
			t.Errorf("the page of a degrading service contains %q", notWant)
		}
	}

	rec := fx.send(t, http.MethodGet, "/static/style.css", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /static/style.css: status %d, want 200", rec.Code)
	}
	css := body(t, rec)
	if !strings.Contains(css, `[data-state="degraded"]`) {
		t.Error("the stylesheet has no amber rule for a degraded service")
	}
}

// TestServicePastExpiryNotGreen: a connected service whose session is past its
// expiry is shown as Expired in the danger colour with the Connect link, not as
// connected.
func TestServicePastExpiryNotGreen(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateConnected))
	fx.setHealthStatus(tara.StateConnected, func(st *tara.Status) {
		st.Principal = &tara.Actor{ID: "actor-principal", Name: "Mari Tamm"}
		st.ExpiresAt = testStart.Add(-1 * time.Minute)
		st.RefreshedAt = testStart.Add(-30 * time.Minute)
	})

	page := fx.getServicesPage(t)
	for _, want := range []string{
		`data-state="expired"`,
		">Expired<",
		`href="/services/health/login"`,
		">Connect<",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page of a service past its expiry does not contain %q", want)
		}
	}
	for _, notWant := range []string{
		`data-state="connected"`,
		`data-state="degraded"`,
		">Connected<",
		`action="/services/health/rediscover"`,
	} {
		if strings.Contains(page, notWant) {
			t.Errorf("the page of a service past its expiry contains %q", notWant)
		}
	}
}

// TestCatalogHidesFilteredSibling covers the REWORK regression: two disabled
// portals in the same category are separate filterable entries with distinct
// search text, and the stylesheet has a rule strong enough to hide a filtered
// entry despite the .service grid display rule.
func TestCatalogHidesFilteredSibling(t *testing.T) {
	providers := []service.Provider{
		catalogProvider{
			tokensToolProvider: tokensToolProvider{name: "fines"},
			title:              "Trahvid",
			manifest:           service.Manifest{Category: "state", Icon: "car", Order: 10},
		},
		catalogProvider{
			tokensToolProvider: tokensToolProvider{name: "eesti"},
			title:              "eesti.ee",
			manifest:           service.Manifest{Category: "state", Icon: "flag", Order: 20},
		},
	}
	statuses := []tara.Status{
		{Service: "fines", Title: "Trahvid", State: tara.StateDisabled},
		{Service: "eesti", Title: "eesti.ee", State: tara.StateDisabled},
	}
	fx := newCatalogServicesFixture(t, providers, statuses, nil)
	page := fx.getServicesPage(t)

	if got := strings.Count(page, "<h3>State</h3>"); got != 1 {
		t.Errorf("the page has %d State category headings, want 1", got)
	}
	if got := strings.Count(page, "data-catalog-entry"); got != 2 {
		t.Errorf("the catalog lists %d entries in the same category, want 2", got)
	}
	for _, want := range []string{
		`data-search="Trahvid fines State"`,
		`data-search="eesti.ee eesti State"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the same-category catalog entries lack their own search text %q", want)
		}
	}

	rec := fx.send(t, http.MethodGet, "/static/style.css", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /static/style.css: status %d, want 200", rec.Code)
	}
	css := body(t, rec)
	serviceRule := strings.Index(css, ".service {")
	hiddenRule := strings.Index(css, ".catalog .service[hidden]")
	if hiddenRule < 0 {
		t.Fatal("the stylesheet has no .catalog .service[hidden] rule to hide a filtered entry")
	}
	if serviceRule < 0 || hiddenRule < serviceRule {
		t.Error("the .catalog .service[hidden] rule does not come after .service to win the cascade")
	}
	end := strings.Index(css[hiddenRule:], "}")
	if end < 0 || !strings.Contains(css[hiddenRule:hiddenRule+end], "display: none") {
		t.Error("the .catalog .service[hidden] rule does not set display: none")
	}

	script := fx.send(t, http.MethodGet, "/static/catalog.js", nil)
	if script.Code != http.StatusOK {
		t.Fatalf("GET /static/catalog.js: status %d, want 200", script.Code)
	}
	js := body(t, script)
	for _, want := range []string{"entries[i].hidden = !match;", "groups[g].hidden = !any;"} {
		if !strings.Contains(js, want) {
			t.Errorf("catalog.js does not filter individual entries and empty groups: missing %q", want)
		}
	}
}

// TestServiceActorBlankNameFromRegistry resolves blank actor and principal
// names on the services page from the shared registry.
func TestServiceActorBlankNameFromRegistry(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateConnected))
	if err := fx.store.ReplaceActors("eesti", "actor-parent", []store.ActorRow{
		{ID: "EE" + grantFormOwnerCode, Name: "Mari Tamm", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: testStart.Unix()},
		{ID: "EE" + grantFormChildCode, Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: testStart.Unix()},
	}); err != nil {
		t.Fatalf("ReplaceActors: %v", err)
	}
	fx.setHealthStatus(tara.StateConnected, func(st *tara.Status) {
		st.Principal = &tara.Actor{ID: grantFormOwnerCode, Name: "", Kind: "person", Relation: "SELF"}
		st.ExpiresAt = testStart.Add(time.Hour)
	})
	fx.broker.SetActors("health", []tara.KnownActor{
		{Actor: tara.Actor{ID: grantFormOwnerCode, Name: "", Kind: "person", Relation: "SELF"}, Switchable: tara.SwitchYes},
		{Actor: tara.Actor{ID: grantFormChildCode, Name: "", Kind: "person", Relation: "CHILD1"}, Switchable: tara.SwitchYes},
	})

	page := fx.getServicesPage(t)
	for _, want := range []string{"Mari Tamm", "Jaan Tamm"} {
		if !strings.Contains(page, want) {
			t.Error("the services page does not resolve a blank actor name from the registry")
		}
	}
}

// careNoticeFixtureProvider is the registered care source of the services page
// notice tests. The page itself only needs the provider's optional ReadCare
// witness to know which enabled service owns the care history.
type careNoticeFixtureProvider struct{ tokensToolProvider }

var _ tara.CareSource = careNoticeFixtureProvider{}

func (careNoticeFixtureProvider) ReadCare(context.Context, *tara.Op) (tara.CareData, error) {
	return tara.CareData{}, nil
}

// newCareNoticeFixture builds a logged-in dashboard with one enabled care
// source ("health") and seeds the same principal and actor cache in the store,
// so that care observations can be recorded for those actors.
func newCareNoticeFixture(t *testing.T, ownerCode, ownerName string, actors []tara.KnownActor) *servicesFixture {
	t.Helper()
	providers := []service.Provider{careNoticeFixtureProvider{tokensToolProvider{name: "health"}}}
	statuses := []tara.Status{{
		Service:   "health",
		Title:     "Terviseportaal",
		State:     tara.StateConnected,
		Principal: &tara.Actor{ID: ownerCode, Name: ownerName, Kind: "person", Relation: "SELF"},
		ExpiresAt: testStart.Add(time.Hour),
	}}
	fx := newCatalogServicesFixture(t, providers, statuses, nil)
	fx.broker.SetActors("health", actors)

	at := testStart.Unix()
	if err := fx.store.SetServiceEnabled("health", true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	if err := fx.store.SaveLogin(store.Principal{ID: ownerCode, Name: ownerName}, store.Session{
		Service:     "health",
		UserAgent:   tara.DefaultUserAgent,
		ExpiresAt:   at + 3600,
		RefreshedAt: at,
		CreatedAt:   at,
		LoginPerson: true,
	}); err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}
	rows := make([]store.ActorRow, 0, len(actors))
	for _, a := range actors {
		rows = append(rows, store.ActorRow{
			ID: a.ID, Name: a.Name, Kind: a.Kind, Relation: a.Relation,
			Switchable: string(a.Switchable), CheckedAt: at,
		})
	}
	if err := fx.store.ReplaceActors("health", ownerCode, rows); err != nil {
		t.Fatalf("ReplaceActors: %v", err)
	}
	return fx
}

// careNoticeRecord is one synthetic care observation of the notice tests.
func careNoticeRecord(gp, gpName, list, reg, practiceName, platformCode, platformName, host string) store.CareRecord {
	return store.CareRecord{
		GPCode: gp, GPName: gpName, GPList: list,
		PracticeReg: reg, PracticeName: practiceName,
		PlatformCode: platformCode, PlatformName: platformName, PlatformHost: host,
	}
}

// applyCareNoticeHint applies one differing target observation so that the
// stored current route carries a stale hint without changing GP or route.
func applyCareNoticeHint(t *testing.T, fx *servicesFixture, ownerCode, actorCode string) {
	t.Helper()
	person, err := fx.store.KnownIdentity(actorCode)
	if err != nil {
		t.Fatalf("KnownIdentity: %v", err)
	}
	page, err := fx.store.CareHistory(person.PersonID, "health", 0, 1)
	if err != nil || page.Current == nil {
		t.Fatalf("CareHistory did not return the child's current route")
	}
	cur := *page.Current
	if err := fx.store.ApplyPracticeEvidence(store.PracticeCheck{
		PersonID: cur.PersonID, AssignmentID: cur.AssignmentID,
		RouteID: cur.RouteID, CheckSeq: cur.CheckSeq,
		Service: "target-a", PracticeReg: "99999999",
	}); err != nil {
		t.Fatalf("ApplyPracticeEvidence: %v", err)
	}
}

// TestCareChangeNotice covers E19-T10k: the authenticated services page shows
// "Family doctor changed for <person>" with the most recent changed_at only
// after a verified GP transition. Initial assignment, a practice move, a
// stale hint and a repeat check produce no notice; an existing notice keeps
// its original transition time across a repeat check; names are escaped; and
// an unauthenticated page never renders the notice.
func TestCareChangeNotice(t *testing.T) {
	const (
		ownerCode = "60001019906"
		childCode = "51203011234"
	)
	actors := []tara.KnownActor{
		{Actor: tara.Actor{ID: ownerCode, Name: "Mari Tamm", Kind: "person", Relation: "SELF"}, Switchable: tara.SwitchYes},
		{Actor: tara.Actor{ID: childCode, Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1"}, Switchable: tara.SwitchYes},
	}
	fx := newCareNoticeFixture(t, ownerCode, "Mari Tamm", actors)
	child, err := fx.store.KnownIdentity(childCode)
	if err != nil {
		t.Fatalf("KnownIdentity: %v", err)
	}
	base := testStart.Unix()
	record := func(gp, gpName, reg, practiceName, host string, at int64) {
		t.Helper()
		if err := fx.store.RecordCare("health", ownerCode, childCode,
			careNoticeRecord(gp, gpName, "List One", reg, practiceName, "PC1", "Platform One", host), at); err != nil {
			t.Fatalf("RecordCare: %v", err)
		}
	}

	record("G1", "Doctor One", "00000001", "Clinic One", "clinic.example", base)
	if page := fx.getServicesPage(t); strings.Contains(page, "Family doctor changed for") {
		t.Fatal("an initial care assignment produced a change notice")
	}

	record("G1", "Doctor One", "00000003", "Clinic Two", "other.example", base+60)
	if page := fx.getServicesPage(t); strings.Contains(page, "Family doctor changed for") {
		t.Fatal("a practice move under the same GP produced a change notice")
	}

	applyCareNoticeHint(t, fx, ownerCode, childCode)
	hinted, err := fx.store.CareHistory(child.PersonID, "health", 0, 1)
	if err != nil || hinted.Current == nil || !hinted.Current.StaleHint {
		t.Fatal("the stale hint fixture did not reach the stored current route")
	}
	if page := fx.getServicesPage(t); strings.Contains(page, "Family doctor changed for") {
		t.Fatal("a stale hint produced a change notice")
	}

	record("G1", "Doctor One", "00000003", "Clinic Two", "other.example", base+120)
	repeated, err := fx.store.CareHistory(child.PersonID, "health", 0, 1)
	if err != nil || repeated.Current == nil || repeated.Current.StaleHint {
		t.Fatal("the repeat check did not clear the stale hint")
	}
	if page := fx.getServicesPage(t); strings.Contains(page, "Family doctor changed for") {
		t.Fatal("a repeat check before any GP transition produced a change notice")
	}

	changedAt := base + 180
	record("G2", "Doctor Two", "00000003", "Clinic Two", "other.example", changedAt)
	changed, err := fx.store.CareHistory(child.PersonID, "health", 0, 1)
	if err != nil || changed.Current == nil || changed.Current.ChangedAt == nil || *changed.Current.ChangedAt != changedAt {
		t.Fatal("the GP transition fixture did not record the expected changed_at")
	}
	page := fx.getServicesPage(t)
	wantNotice := "Family doctor changed for Jaan Tamm"
	if !strings.Contains(page, wantNotice) {
		t.Fatalf("the services page does not contain the change notice %q", wantNotice)
	}
	if want := localTimeText(time.Unix(changedAt, 0)); !strings.Contains(page, want) {
		t.Errorf("the services page does not show the transition time %q", want)
	}
	if strings.Contains(page, "Family doctor changed for Mari Tamm") {
		t.Error("the services page produced a change notice for the person without a transition")
	}

	record("G2", "Doctor Two", "00000003", "Clinic Two", "other.example", base+240)
	repeated, err = fx.store.CareHistory(child.PersonID, "health", 0, 1)
	if err != nil || repeated.Current == nil || repeated.Current.ChangedAt == nil || *repeated.Current.ChangedAt != changedAt {
		t.Fatal("the repeat check changed the stored transition time")
	}
	page = fx.getServicesPage(t)
	if !strings.Contains(page, wantNotice) || !strings.Contains(page, localTimeText(time.Unix(changedAt, 0))) {
		t.Error("the notice lost its transition time across a repeat check")
	}
	if strings.Contains(page, localTimeText(time.Unix(base+240, 0))) {
		t.Error("the notice shows the repeat check time instead of the transition time")
	}

	t.Run("escapes name", func(t *testing.T) {
		actors := []tara.KnownActor{
			{Actor: tara.Actor{ID: ownerCode, Name: "Mari Tamm", Kind: "person", Relation: "SELF"}, Switchable: tara.SwitchYes},
			{Actor: tara.Actor{ID: childCode, Name: `Jaan <b>Care</b>`, Kind: "person", Relation: "CHILD1"}, Switchable: tara.SwitchYes},
		}
		fx := newCareNoticeFixture(t, ownerCode, "Mari Tamm", actors)
		at := testStart.Unix()
		if err := fx.store.RecordCare("health", ownerCode, childCode,
			careNoticeRecord("G1", "Doctor One", "List One", "00000001", "Clinic One", "PC1", "Platform One", "clinic.example"), at); err != nil {
			t.Fatalf("RecordCare: %v", err)
		}
		if err := fx.store.RecordCare("health", ownerCode, childCode,
			careNoticeRecord("G2", "Doctor Two", "List One", "00000001", "Clinic One", "PC1", "Platform One", "clinic.example"), at+60); err != nil {
			t.Fatalf("RecordCare: %v", err)
		}
		page := fx.getServicesPage(t)
		if !strings.Contains(page, "Family doctor changed for Jaan &lt;b&gt;Care&lt;/b&gt;") {
			t.Error("the services page does not escape the changed person's name")
		}
		if strings.Contains(page, "<b>Care</b>") {
			t.Error("the services page rendered the changed person's name as raw markup")
		}
	})

	t.Run("requires authentication", func(t *testing.T) {
		fx.cookie = ""
		rec := fx.send(t, http.MethodGet, "/", nil)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("GET / without a session: status %d, want 303", rec.Code)
		}
		if loc := rec.Result().Header.Get("Location"); loc != "/login" {
			t.Errorf("GET / without a session: Location %q, want /login", loc)
		}
		if strings.Contains(body(t, rec), "Family doctor changed for") {
			t.Error("the unauthenticated redirect body contains a change notice")
		}
	})
}

// TestExpiryBasis checks that the services page shows whether the displayed
// expiry was reported, estimated or capped, using the existing muted and
// degraded warning colours, and keeps the degraded warning sentence together
// with the basis.
func TestExpiryBasis(t *testing.T) {
	bases := []struct {
		basis string
		text  string
		class string
	}{
		{basis: "reported", text: "reported", class: "meta"},
		{basis: "estimated", text: "estimated", class: "stale"},
		{basis: "capped", text: "capped", class: "stale"},
	}
	for _, tc := range bases {
		t.Run(tc.basis, func(t *testing.T) {
			fx := newServicesFixture(t, healthService(tara.StateConnected))
			expires := testStart.Add(30 * time.Minute)
			fx.setHealthStatus(tara.StateConnected, func(st *tara.Status) {
				st.Principal = &tara.Actor{ID: "actor-principal", Name: "Mari Tamm"}
				st.ExpiresAt = expires
				st.RefreshedAt = testStart
				st.ExpiryBasis = tc.basis
			})
			page := fx.getServicesPage(t)
			want := `<span class="` + tc.class + `">` + tc.text + `</span>`
			if !strings.Contains(page, want) {
				t.Errorf("the services page does not show the %s expiry basis as %q", tc.basis, want)
			}
		})
	}

	t.Run("degraded warning and basis together", func(t *testing.T) {
		fx := newServicesFixture(t, healthService(tara.StateConnected))
		expires := testStart.Add(30 * time.Minute)
		refreshed := testStart.Add(-10 * time.Minute)
		fx.setHealthStatus(tara.StateConnected, func(st *tara.Status) {
			st.Principal = &tara.Actor{ID: "actor-principal", Name: "Mari Tamm"}
			st.ExpiresAt = expires
			st.RefreshedAt = refreshed
			st.LastError = tara.CodeUpstream
			st.ExpiryBasis = "estimated"
		})
		page := fx.getServicesPage(t)
		sentence := "The last refresh that worked was at " + refreshed.Local().Format("2006-01-02 15:04") +
			". The session ends at " + expires.Local().Format("2006-01-02 15:04") +
			" (estimated) unless a refresh works before then."
		for _, want := range []string{
			`data-state="degraded"`,
			"Connected, refresh failing",
			`<span class="stale">estimated</span>`,
			sentence,
		} {
			if !strings.Contains(page, want) {
				t.Errorf("the degraded service page does not contain %q", want)
			}
		}
	})
}

// cardStatusBroker serves one fixed status (including its local-card offer)
// and records the BeginLogin selectors the dashboard sends for it.
type cardStatusBroker struct {
	*taratest.FakeBroker
	status tara.Status

	mu     sync.Mutex
	begins []tara.LoginOptions
}

func (b *cardStatusBroker) Status(service string) (tara.Status, error) {
	if service == b.status.Service {
		return b.status, nil
	}
	return b.FakeBroker.Status(service)
}

func (b *cardStatusBroker) Statuses() []tara.Status {
	return []tara.Status{b.status}
}

func (b *cardStatusBroker) BeginLogin(service string, opt tara.LoginOptions) (string, error) {
	b.mu.Lock()
	b.begins = append(b.begins, opt)
	b.mu.Unlock()
	if service != b.status.Service {
		return "", tara.Errf(tara.CodeBadRequest, "unknown service")
	}
	return "card-attempt", nil
}

func (b *cardStatusBroker) recordedBegins() []tara.LoginOptions {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]tara.LoginOptions(nil), b.begins...)
}

// TestCardWarning covers E17-T3c: both the services page and the connect page
// show the ID card method, eligibility, owner-only method and a stopped-card
// warning with the unlock or set-pin instruction.
func TestCardWarning(t *testing.T) {
	offers := append(loginOffers(), authn.Offer{
		Binding: "card", Provider: "direct",
		Method: authn.MethodIDCard, Input: authn.InputNone, Surface: authn.SurfaceNone,
		LocalCard: true,
	})
	cases := []struct {
		name    string
		stop    string
		want    []string
		notWant []string
	}{
		{"locked", "locked_by_us", []string{
			"tara-brokerd card unlock", "log in by ID card as the owner",
			"turn the portal switch off and on", "clear the portal stop",
		}, nil},
		{"ambiguous proof", "ambiguous_proof", []string{
			"tara-brokerd card unlock", "log in by ID card as the owner",
			"turn the portal switch off and on", "clear the portal stop",
		}, nil},
		{"pin file", "pin_file", []string{
			"Enter PIN1", "log in by ID card as the owner",
			"turn the portal switch off and on", "clear the portal stop",
		}, []string{"card unlock"}},
		{"wrong pin", "wrong_pin", []string{
			"Enter PIN1", "if the shared card lock is present",
			"log in by ID card as the owner", "turn the portal switch off and on",
		}, nil},
		{"pin tries low", "pin_tries_low", []string{
			"PIN1 retry counter", "log in by ID card as the owner",
			"turn the portal switch off and on", "clear the portal stop",
		}, []string{"card unlock"}},
		{"unsupported card", "unsupported_card", []string{
			"Use a supported ID card", "log in by ID card as the owner",
			"turn the portal switch off and on", "clear the portal stop",
		}, []string{"card unlock"}},
		{"no reader", "no_reader", []string{
			"Connect the card reader", "log in by ID card as the owner",
			"turn the portal switch off and on",
		}, []string{"card unlock"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := taratest.NewFakeBroker(loginService())
			broker := &cardStatusBroker{
				FakeBroker: base,
				status: tara.Status{
					Service: "health", Title: "Terviseportaal",
					State: tara.StateNotConnected, Reason: "expired",
					CardEligible: true, CardStop: tc.stop, Offers: offers,
				},
			}
			fx := newServicesFixtureOver(t, broker, base)

			servicesPage := fx.getServicesPage(t)
			for _, want := range append([]string{
				"Logs in by ID card",
				"ID card reconnect is eligible",
				"ID card login is stopped",
			}, tc.want...) {
				if !strings.Contains(servicesPage, want) {
					t.Errorf("the services page does not contain %q", want)
				}
			}
			for _, notWant := range tc.notWant {
				if strings.Contains(servicesPage, notWant) {
					t.Errorf("the services page contains misleading text %q", notWant)
				}
			}

			loginPage := fx.loginPage(t)
			for _, want := range append([]string{
				"Logs in by ID card",
				"ID card reconnect is eligible",
				"Only the owner can start an ID card login from this page.",
				"ID card login is stopped",
			}, tc.want...) {
				if !strings.Contains(loginPage, want) {
					t.Errorf("the connect page does not contain %q", want)
				}
			}
			for _, notWant := range tc.notWant {
				if strings.Contains(loginPage, notWant) {
					t.Errorf("the connect page contains misleading text %q", notWant)
				}
			}
			methods := methodValues(loginPage)
			hasCard := false
			for _, m := range methods {
				if m == string(tara.LoginIDCard) {
					hasCard = true
				}
			}
			if !hasCard {
				t.Error("the connect page does not offer the owner-only ID card form")
			}

			csrf := fx.csrfToken(t)
			rec := fx.send(t, http.MethodPost, "/services/health/login", url.Values{
				"csrf":     {csrf},
				"binding":  {"card"},
				"method":   {string(tara.LoginIDCard)},
				"card_pin": {"482913"},
			})
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("POST the ID card login: status %d, want 303", rec.Code)
			}
			begins := broker.recordedBegins()
			if len(begins) != 1 {
				t.Fatalf("the dashboard sent %d BeginLogin call(s), want 1", len(begins))
			}
			want := tara.LoginOptions{Binding: "card", Method: tara.LoginIDCard, CardPIN: "482913"}
			if begins[0] != want {
				t.Error("the ID card login form did not start an owner-source ID card attempt with the entered PIN")
			}
		})
	}
}

type cardSwitchCall struct {
	service string
	by      string
	enabled bool
}

// cardSwitchBroker serves one status and records the dashboard switch calls.
type cardSwitchBroker struct {
	*taratest.FakeBroker
	status tara.Status

	mu    sync.Mutex
	calls []cardSwitchCall
}

func (b *cardSwitchBroker) Status(service string) (tara.Status, error) {
	if service == b.status.Service {
		return b.status, nil
	}
	return b.FakeBroker.Status(service)
}

func (b *cardSwitchBroker) Statuses() []tara.Status {
	return []tara.Status{b.status}
}

func (b *cardSwitchBroker) SetCardEnabled(service, by string, enabled bool) error {
	b.mu.Lock()
	b.calls = append(b.calls, cardSwitchCall{service: service, by: by, enabled: enabled})
	b.mu.Unlock()
	b.status.CardOn = enabled
	return nil
}

func (b *cardSwitchBroker) switchCalls() []cardSwitchCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]cardSwitchCall(nil), b.calls...)
}

func TestCardSwitchOnServicesPage(t *testing.T) {
	makeBroker := func(st tara.Status) (*cardSwitchBroker, *servicesFixture) {
		base := taratest.NewFakeBroker(loginService())
		st.Service = "health"
		st.Title = "Terviseportaal"
		if st.State == "" {
			st.State = tara.StateNotConnected
		}
		broker := &cardSwitchBroker{FakeBroker: base, status: st}
		return broker, newServicesFixtureOver(t, broker, base)
	}

	t.Run("available switch turns on and says it enrolls nobody", func(t *testing.T) {
		broker, fx := makeBroker(tara.Status{CardAvailable: true})
		page := fx.getServicesPage(t)
		for _, want := range []string{
			`action="/services/health/card"`,
			"Log in by ID card",
			"Turn on",
			"Turning this on enrols nobody.",
			"The next successful owner login enrols this portal",
		} {
			if !strings.Contains(page, want) {
				t.Errorf("services page does not contain %q", want)
			}
		}
		csrf := csrfOfPage(t, page)
		rec := fx.send(t, http.MethodPost, "/services/health/card", url.Values{
			"csrf": {csrf}, "switch": {"on"},
		})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("POST card switch on: status %d, want 303", rec.Code)
		}
		calls := broker.switchCalls()
		if len(calls) != 1 || calls[0].service != "health" || calls[0].by != "admin" || !calls[0].enabled {
			t.Fatal("the dashboard did not send the owner's card switch on action")
		}
	})

	t.Run("no switch without helper or card binding", func(t *testing.T) {
		_, fx := makeBroker(tara.Status{})
		page := fx.getServicesPage(t)
		if strings.Contains(page, `action="/services/health/card"`) ||
			strings.Contains(page, "Log in by ID card") {
			t.Fatal("the card switch appeared without a compatible helper and card binding")
		}
	})

	t.Run("flag set portal is forced and has no off form", func(t *testing.T) {
		_, fx := makeBroker(tara.Status{CardAvailable: true, CardOn: true, CardForced: true})
		page := fx.getServicesPage(t)
		if !strings.Contains(page, "set by -card-services") {
			t.Error("the forced -card-services portal does not say set by -card-services")
		}
		if strings.Contains(page, `action="/services/health/card"`) || strings.Contains(page, "Turn off") {
			t.Error("the forced -card-services portal offers a dashboard off control")
		}
	})

	t.Run("post is protected like other owner actions", func(t *testing.T) {
		_, fx := makeBroker(tara.Status{CardAvailable: true})
		rec := fx.send(t, http.MethodPost, "/services/health/card", url.Values{"switch": {"on"}})
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST card switch without CSRF: status %d, want 403", rec.Code)
		}
		rec = fx.send(t, http.MethodPost, "/services/health/card", url.Values{
			"csrf": {fx.csrfToken(t)}, "switch": {"maybe"},
		})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST card switch with an invalid value: status %d, want 400", rec.Code)
		}
	})
}

func TestCardLastResultAndGlobalLockTexts(t *testing.T) {
	for _, result := range []string{
		"ok", "failed", "timeout", "cancelled", "owner_changed", "unreadable",
		"wrong_pin", "locked_by_us", "pin_tries_low", "pin_file", "pin_missing",
		"pin_unreadable", "unsupported_card",
		"no_reader", "no_card", "card_busy", "card_removed", "bad_request", "internal",
		"ambiguous_proof",
	} {
		if got := cardLastResultText(result); got == "" || got == "an unknown result" {
			t.Errorf("cardLastResultText(%q) = %q, want a fixed phrase", result, got)
		}
	}
	if got := cardLastResultText("not-a-code"); got != "an unknown result" {
		t.Errorf("unknown card result = %q, want the generic phrase", got)
	}
	for _, stop := range []string{
		"wrong_pin", "locked_by_us", "pin_tries_low", "pin_file", "pin_missing",
		"pin_unreadable", "unsupported_card",
		"no_reader", "no_card", "card_busy", "card_removed", "bad_request", "internal",
		"ambiguous_proof", "cancelled", "owner_changed", "unreadable",
	} {
		text, hint := cardStopWarning(stop)
		if text == "" || hint == "" || text == "the card login is unavailable" {
			t.Errorf("cardStopWarning(%q) gave generic text %q or hint %q", stop, text, hint)
		}
	}

	offers := append(loginOffers(), authn.Offer{
		Binding: "card", Provider: "direct",
		Method: authn.MethodIDCard, Input: authn.InputNone, Surface: authn.SurfaceNone,
		LocalCard: true,
	})
	base := taratest.NewFakeBroker(loginService())
	broker := &cardStatusBroker{
		FakeBroker: base,
		status: tara.Status{
			Service: "health", Title: "Terviseportaal",
			State: tara.StateNotConnected, Reason: "expired",
			CardAvailable: true, CardOn: true,
			CardLastAt: testStart, CardLastResult: "wrong_pin",
			CardLocked: true, CardStop: "", Offers: offers,
		},
	}
	fx := newServicesFixtureOver(t, broker, base)
	page := fx.getServicesPage(t)
	for _, want := range []string{
		"Last card login:",
		testStart.Local().Format(timeLayout),
		"the PIN1 was wrong",
		"ID card login is locked for all portals:",
		"the shared card lock is in place",
		"tara-brokerd card unlock",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the services page does not contain %q", want)
		}
	}
	if strings.Contains(page, "succeeded") {
		t.Error("the services page still shows an older success after a newer failure")
	}
	loginPage := fx.loginPage(t)
	for _, want := range []string{
		"Last card login:",
		"the PIN1 was wrong",
		"ID card login is locked for all portals:",
		"tara-brokerd card unlock",
	} {
		if !strings.Contains(loginPage, want) {
			t.Errorf("the connect page does not contain %q", want)
		}
	}
}

func TestCardGlobalLockHiddenWithoutCardBinding(t *testing.T) {
	base := taratest.NewFakeBroker(loginService())
	broker := &cardStatusBroker{
		FakeBroker: base,
		status: tara.Status{
			Service: "health", Title: "Terviseportaal",
			State: tara.StateNotConnected, Reason: "expired",
			CardAvailable: false, CardLocked: true, Offers: loginOffers(),
		},
	}
	fx := newServicesFixtureOver(t, broker, base)
	for name, page := range map[string]string{
		"services": fx.getServicesPage(t),
		"connect":  fx.loginPage(t),
	} {
		if strings.Contains(page, "locked for all portals") || strings.Contains(page, "the shared card lock") {
			t.Errorf("%s page shows the global card lock on a portal without card login", name)
		}
	}
}
