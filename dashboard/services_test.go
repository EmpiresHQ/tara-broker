package dashboard

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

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
		Broker: broker,
		Store:  s,
		Clock:  clock,
		Hosts:  []string{testHost},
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
	fx.setHealthStatus(tara.StateConnected, nil)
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

// TestPrincipalChangeDropsActors: the identities of one principal must never be
// shown under another. The status list and the identity lists are two reads,
// and a session can be replaced between them.
func TestPrincipalChangeDropsActors(t *testing.T) {
	fake := taratest.NewFakeBroker(taratest.FakeService{Name: "health", Title: "Terviseportaal"})
	fake.SetStatus(tara.Status{
		Service: "health", Title: "Terviseportaal", State: tara.StateConnected,
		Principal: &tara.Actor{ID: "actor-mari", Name: "Mari Tamm"},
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
