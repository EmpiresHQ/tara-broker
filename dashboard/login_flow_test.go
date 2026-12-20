package dashboard

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The login flow: the offers of the connect page, the POSTs that start and
// cancel an attempt, and the JSON the progress area polls. Every value comes
// from the FakeBroker; nothing here reaches a portal.

// The two things the owner saves for Mobile-ID in these tests. They are fake
// values of the right shape, and no failure message of this file prints them:
// a test log is not the place for an owner's login details.
const (
	testPhone     = "+37255500000"
	testIDCode    = "38812345678"
	testQRToken   = "seventeen-secret-characters"
	testQRDevice  = "https://tara.ria.ee/login/device?token=" + testQRToken
	testQRDeviceB = "https://tara.ria.ee/login/device?token=another-device-link"
)

// loginStatusJSON is the body of GET /services/{name}/login/status as the
// script reads it. It is declared here and not taken from the package: the
// test must fail when a field is renamed, not follow the rename.
type loginStatusJSON struct {
	AttemptID           string `json:"attempt_id"`
	State               string `json:"state"`
	QR                  string `json:"qr"`
	ControlCode         string `json:"control_code"`
	Error               string `json:"error"`
	FrameRemainingMS    int64  `json:"frame_remaining_ms"`
	DeadlineRemainingMS int64  `json:"deadline_remaining_ms"`
}

// loginOffers are the offers a dashboard login fixture advertises: a QR link
// and the two stored pushes.
func loginOffers() []authn.Offer {
	return []authn.Offer{
		{
			Binding: "govsso", Provider: "govsso",
			Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRLink,
		},
		{
			Binding: "govsso", Provider: "govsso",
			Method: authn.MethodSmartIDCode, Input: authn.InputPersonalCode, Surface: authn.SurfaceCompare,
			StoredPush: true,
		},
		{
			Binding: "govsso", Provider: "govsso",
			Method: authn.MethodMobileID, Input: authn.InputPhoneAndCode, Surface: authn.SurfaceCompare,
			StoredPush: true,
		},
	}
}

// loginService is the health service with the offers the dashboard renders.
func loginService(offers ...authn.Offer) taratest.FakeService {
	if offers == nil {
		offers = loginOffers()
	}
	return taratest.FakeService{
		Name:   "health",
		Title:  "Terviseportaal",
		State:  tara.StateNotConnected,
		Offers: offers,
	}
}

// newLoginLifetimeFixture builds a login fixture whose broker and dashboard
// share the same fake clock, so a Deadline or FrameUntil is read against the
// injected time rather than the real clock.
func newLoginLifetimeFixture(t *testing.T) *servicesFixture {
	t.Helper()
	clock := fakeportal.NewFakeClock(testStart)
	svc := loginService()
	svc.Clock = clock
	fake := taratest.NewFakeBroker(svc)
	s := openStore(t)
	if err := s.SetAdminHash(testAdminHash, testStart.Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash returned an error: %v", err)
	}
	d, err := New(Options{
		Broker: fake,
		Store:  s,
		Clock:  clock,
		Hosts:  []string{testHost},
	})
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	d.SetPasswordCheck(func(hash, password string) bool { return password == testPassword })
	fx := &servicesFixture{d: d, store: s, clock: clock, broker: fake}
	fx.cookie = fx.login(t)
	return fx
}

// saveLoginContact stores a saved owner contact in the fixture's store. Its
// failure messages never carry the values.
func saveLoginContact(t *testing.T, fx *servicesFixture, code, phone string) {
	t.Helper()
	current, err := fx.store.OwnerContact()
	if err != nil {
		t.Fatal("the store did not return the owner contact")
	}
	contact := store.OwnerContact{
		IDCode:   code,
		Phone:    phone,
		Revision: current.Revision,
	}
	if err := fx.store.SaveOwnerContact(contact, fx.clock.Now().Unix()); err != nil {
		t.Fatal("the store refused the saved owner contact")
	}
}

// rawStatusBroker serves a status whose offers bypass the fake's own visible
// offer filter, so the dashboard's offer matrix can be checked on its own.
type rawStatusBroker struct {
	*taratest.FakeBroker
	status tara.Status
}

func (b *rawStatusBroker) Status(service string) (tara.Status, error) {
	if b.status.Service == service {
		return b.status, nil
	}
	return b.FakeBroker.Status(service)
}

// pushBroker stands in for the core's resolution of the saved owner contact:
// the dashboard must send only the selector, and the fake needs the inputs to
// accept a Mobile-ID attempt.
type pushBroker struct {
	*taratest.FakeBroker
	store     *store.Store
	selectors []tara.LoginOptions
}

func (b *pushBroker) BeginLogin(service string, opt tara.LoginOptions) (string, error) {
	b.selectors = append(b.selectors, opt)
	if opt.Phone == "" && opt.IDCode == "" {
		if contact, err := b.store.OwnerContact(); err == nil {
			switch opt.Method {
			case tara.LoginSmartIDCode:
				opt.IDCode = contact.IDCode
			case tara.LoginMobileID:
				opt.IDCode = contact.IDCode
				opt.Phone = contact.Phone
			}
		}
	}
	return b.FakeBroker.BeginLogin(service, opt)
}

// loginStatusFor fetches the status of one exact attempt and decodes it. The
// raw body comes back too, for the tests that must see what the JSON does not
// carry.
func (fx *servicesFixture) loginStatusFor(t *testing.T, attemptID string) (loginStatusJSON, string) {
	t.Helper()
	target := "/services/health/login/status?attempt_id=" + url.QueryEscape(attemptID)
	rec := fx.send(t, http.MethodGet, target, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET the login status: status %d, want 200", rec.Code)
	}
	if got := rec.Result().Header.Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Errorf("GET the login status: Content-Type %q, want application/json; charset=utf-8", got)
	}
	raw := body(t, rec)
	var st loginStatusJSON
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatalf("GET the login status: the body is not one JSON object: %v", err)
	}
	return st, raw
}

// loginPage fetches the connect page of the health service.
func (fx *servicesFixture) loginPage(t *testing.T) string {
	t.Helper()
	rec := fx.send(t, http.MethodGet, "/services/health/login", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /services/health/login: status %d, want 200", rec.Code)
	}
	return body(t, rec)
}

// beginSmartID starts one Smart-ID QR login and returns the answer.
func (fx *servicesFixture) beginSmartID(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	csrf := fx.csrfToken(t)
	return fx.send(t, http.MethodPost, "/services/health/login",
		url.Values{"csrf": {csrf}, "binding": {"govsso"}, "method": {string(tara.LoginSmartIDQR)}})
}

// encodeTestFrame returns a small non-QR provider frame as standard Base64.
func encodeTestFrame(t *testing.T) string {
	t.Helper()
	frame := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			frame.SetNRGBA(x, y, color.NRGBA{
				R: uint8(30 + 40*x),
				G: uint8(50 + 30*y),
				B: uint8(70 + 20*(x+y)),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, frame); err != nil {
		t.Fatalf("png.Encode returned an error: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func decodeBase64(t *testing.T, s string) []byte {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatal("the fixture is not valid Base64")
	}
	return raw
}

func decodeTestImage(t *testing.T, raw []byte) image.Image {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal("the fixture is not a PNG image")
	}
	return img
}

// decodeQR checks that qr is a data: URL holding a PNG image and returns the
// decoded picture.
func decodeQR(t *testing.T, qr string) ([]byte, int, int) {
	t.Helper()
	const prefix = "data:image/png;base64,"
	if !strings.HasPrefix(qr, prefix) {
		t.Fatalf("the qr field is not a PNG data URI")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(qr, prefix))
	if err != nil {
		t.Fatalf("the qr field is not base64: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("the qr field does not hold a PNG image: %v", err)
	}
	bounds := img.Bounds()
	return raw, bounds.Dx(), bounds.Dy()
}

// shortText keeps a failure message readable and keeps a long value out of the
// log.
func shortText(s string) string {
	if len(s) <= 32 {
		return s
	}
	return s[:32] + "..."
}

// methodField reads the hidden method input of a rendered offer form.
var methodField = regexp.MustCompile(`name="method" value="([^"]*)"`)

// methodValues returns every method hidden input value of page in order.
func methodValues(page string) []string {
	all := methodField.FindAllStringSubmatch(page, -1)
	out := make([]string, 0, len(all))
	for _, m := range all {
		out = append(out, m[1])
	}
	return out
}

// offerForm finds every begin form of the connect page.
var offerForm = regexp.MustCompile(`(?s)<form method="post" action="/services/health/login">.*?</form>`)

// browserOfferBroker exposes one browser-required offer and starts a matching
// owner attempt without the fake's visible-offer filter.
type browserOfferBroker struct {
	*taratest.FakeBroker
	status tara.Status
	view   tara.LoginView
	begins int
}

func (b *browserOfferBroker) Status(service string) (tara.Status, error) {
	if service != "health" {
		return b.FakeBroker.Status(service)
	}
	return b.status, nil
}

func (b *browserOfferBroker) BeginLogin(service string, opt tara.LoginOptions) (string, error) {
	b.begins++
	if service != "health" {
		return "", tara.Errf(tara.CodeBadRequest, "unknown service")
	}
	const id = "attempt-1"
	b.view = tara.LoginView{
		AttemptID: id, Binding: opt.Binding, Provider: "dokobit", Method: opt.Method,
		State: "pending", Surface: authn.SurfaceWidget, Need: authn.InputWidget,
		Revision: 1, Deadline: testStart.Add(tara.LoginTimeout), Source: tara.Owner,
	}
	return id, nil
}

func (b *browserOfferBroker) Login(service string) tara.LoginView {
	if service != "health" {
		return tara.LoginView{}
	}
	return b.view
}

// ownerIssueFake records the owner live URLs the dashboard mints.
type ownerIssueFake struct {
	*fakeLive
	issued []string
	err    error
}

func (o *ownerIssueFake) IssueOwner(service, attemptID string) (string, error) {
	if o.err != nil {
		return "", o.err
	}
	u := o.base + "/live/ticket-dashboard-owner"
	o.issued = append(o.issued, service+":"+attemptID)
	return u, nil
}

// TestDashboardBrowserHandoff covers E22-T3's dashboard consumer: a
// browser-required owner offer is rendered, starting it mints one scoped owner
// URL and redirects to the shared live page, and repeated page snapshots do
// not mint another URL or draw a fake QR code.
func TestDashboardBrowserHandoff(t *testing.T) {
	widget := authn.Offer{
		Binding: "dokobit", Provider: "dokobit",
		Method: authn.MethodSmartIDCode, Input: authn.InputWidget, Surface: authn.SurfaceWidget,
	}
	offers := []authn.Offer{widget}
	base := taratest.NewFakeBroker(loginService(offers...))
	broker := &browserOfferBroker{
		FakeBroker: base,
		status: tara.Status{
			Service: "health", Title: "Terviseportaal",
			State: tara.StateNotConnected, Offers: offers,
		},
	}
	fx := newServicesFixtureOver(t, broker, base)
	live := &ownerIssueFake{fakeLive: newFakeLive()}
	live.base = "http://canonical.example:8788"
	fx.d.live = live
	if err := fx.d.ConfigureLiveFrame("https://approved.example", "/bridge"); err != nil {
		t.Fatalf("ConfigureLiveFrame rejected an approved widget origin: %v", err)
	}

	page := fx.loginPage(t)
	for _, want := range []string{"Smart-ID in browser", `value="dokobit"`, `value="smartid-code"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the connect page does not offer the browser login form with %q", want)
		}
	}
	csrf := csrfOfPage(t, page)
	rec := fx.send(t, http.MethodPost, "/services/health/login", url.Values{
		"csrf":    {csrf},
		"binding": {"dokobit"},
		"method":  {string(tara.LoginSmartIDCode)},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the browser login: status %d, want 303", rec.Code)
	}
	if got := rec.Result().Header.Get("Location"); got != "http://canonical.example:8788/live/ticket-dashboard-owner" {
		t.Errorf("POST the browser login: Location %q, want the issued canonical live URL", got)
	}
	if len(live.issued) != 1 || live.issued[0] != "health:attempt-1" {
		t.Errorf("IssueOwner calls = %d, want one for health/attempt-1", len(live.issued))
	}

	page = fx.loginPage(t)
	if len(live.issued) != 1 {
		t.Errorf("a repeated page snapshot minted %d owner URLs, want still 1", len(live.issued))
	}
	if strings.Contains(page, `<img class="qr"`) {
		t.Error("a browser-required attempt page drew a QR picture")
	}
}

// TestBeginSmartID: POST of a rendered offer starts exactly that attempt
func TestBeginSmartID(t *testing.T) {
	fx := newServicesFixture(t, loginService())

	rec := fx.beginSmartID(t)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the Smart-ID login: status %d, want 303", rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/services/health/login" {
		t.Errorf("POST the Smart-ID login: Location %q, want /services/health/login", loc)
	}

	begins := 0
	for _, c := range fx.broker.Calls() {
		if c.Method != "BeginLogin" {
			continue
		}
		begins++
		if c.Service != "health" {
			t.Errorf("the BeginLogin call names service %q, want health", c.Service)
		}
		if c.Login.Method != tara.LoginSmartIDQR {
			t.Errorf("the BeginLogin call has method %q, want %q", string(c.Login.Method), string(tara.LoginSmartIDQR))
		}
		if c.Login.Binding != "govsso" {
			t.Errorf("the BeginLogin call has binding %q, want %q", c.Login.Binding, "govsso")
		}
		if c.Login.Phone != "" {
			t.Error("the Smart-ID login carries a phone number")
		}
		if c.Login.IDCode != "" {
			t.Error("the Smart-ID login carries an identity code")
		}
	}
	if begins != 1 {
		t.Fatalf("the broker recorded %d BeginLogin calls, want 1", begins)
	}

	// The attempt is under way, so the page shows progress from now on.
	if state := fx.broker.Login("health").State; state != "pending" {
		t.Errorf("the login view after BeginLogin has state %q, want %q", state, "pending")
	}
}

// TestBeginPushSelectorOnly: a stored push is started by its method and
// binding alone; the saved contact stays in the store and never travels in the
// form.
func TestBeginPushSelectorOnly(t *testing.T) {
	base := taratest.NewFakeBroker(loginService())
	broker := &pushBroker{FakeBroker: base}
	fx := newServicesFixtureOver(t, broker, base)
	saveLoginContact(t, fx, testIDCode, testPhone)
	broker.store = fx.store

	csrf := fx.csrfToken(t)
	rec := fx.send(t, http.MethodPost, "/services/health/login", url.Values{
		"csrf":    {csrf},
		"binding": {"govsso"},
		"method":  {string(tara.LoginMobileID)},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the Mobile-ID push: status %d, want 303", rec.Code)
	}
	if len(broker.selectors) != 1 {
		t.Fatalf("the dashboard called BeginLogin %d time(s), want 1", len(broker.selectors))
	}
	got := broker.selectors[0]
	if got.Method != tara.LoginMobileID {
		t.Errorf("the BeginLogin call has method %q, want %q", string(got.Method), string(tara.LoginMobileID))
	}
	if got.Binding != "govsso" {
		t.Errorf("the BeginLogin call has binding %q, want %q", got.Binding, "govsso")
	}
	if got.Phone != "" {
		t.Error("the dashboard sent the saved phone number with the selector")
	}
	if got.IDCode != "" {
		t.Error("the dashboard sent the saved identity code with the selector")
	}
	if state := base.Login("health").State; state != "pending" {
		t.Errorf("the login view after the push has state %q, want %q", state, "pending")
	}
}

// TestBeginRejectsBadForm: a POST that does not name a supported offer, or
// carries the removed contact fields, is the caller's fault and never reaches
// the broker.
func TestBeginRejectsBadForm(t *testing.T) {
	fx := newServicesFixture(t, loginService())

	cases := []struct {
		name string
		form url.Values
	}{
		{"no method", url.Values{}},
		{"unknown method", url.Values{"method": {"password"}}},
		{"unsupported method", url.Values{"method": {string(tara.LoginIDCard)}}},
		{"binding not offered", url.Values{"method": {string(tara.LoginSmartIDQR)}, "binding": {"other"}}},
		{"phone field", url.Values{"method": {string(tara.LoginSmartIDQR)}, "phone": {testPhone}}},
		{"empty code field", url.Values{"method": {string(tara.LoginSmartIDQR)}, "id_code": {""}}},
	}
	for _, tc := range cases {
		csrf := fx.csrfToken(t)
		form := url.Values{"csrf": {csrf}}
		for k, v := range tc.form {
			form[k] = v
		}
		rec := fx.send(t, http.MethodPost, "/services/health/login", form)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", tc.name, rec.Code)
		}
		if raw := body(t, rec); strings.Contains(raw, testPhone) || strings.Contains(raw, testIDCode) {
			t.Errorf("%s: the refusal echoes a contact value", tc.name)
		}
	}
	if n := fx.called("BeginLogin", "health"); n != 0 {
		t.Errorf("the broker recorded %d BeginLogin calls for a refused form, want none", n)
	}
	if rows := auditRows(t, fx.store); len(rows) != 1 {
		t.Errorf("the audit holds %d rows after refused forms, want only the login row", len(rows))
	}
}

// TestStatusRequiresAttemptID covers the rework of E19-T6: the status route
// answers only requests that name exactly one nonempty attempt id.
func TestStatusRequiresAttemptID(t *testing.T) {
	fx := newServicesFixture(t, loginService())
	fx.broker.SetLogin("health", tara.LoginView{
		AttemptID:  "attempt-1",
		Method:     tara.LoginSmartIDQR,
		State:      "pending",
		DeviceLink: testQRDevice,
	})
	for _, target := range []string{
		"/services/health/login/status",
		"/services/health/login/status?attempt_id=",
		"/services/health/login/status?attempt_id=attempt-1&attempt_id=attempt-2",
	} {
		rec := fx.send(t, http.MethodGet, target, nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("GET %s: status %d, want 400", target, rec.Code)
		}
		raw := body(t, rec)
		if strings.Contains(raw, testQRToken) || strings.Contains(raw, "data:image/png") {
			t.Errorf("GET %s: the refusal carries a credential", target)
		}
	}
}

// TestLoginLifetimesInPageAndStatus covers the rework of E19-T6: the page and
// the status response carry the remaining frame and attempt lifetimes, and an
// expired frame is not reported as current credentials.
func TestLoginLifetimesInPageAndStatus(t *testing.T) {
	fx := newLoginLifetimeFixture(t)
	deadline := testStart.Add(2 * time.Minute)
	frameUntil := testStart.Add(30 * time.Second)
	fx.broker.SetLogin("health", tara.LoginView{
		AttemptID:  "attempt-1",
		Method:     tara.LoginSmartIDQR,
		State:      "pending",
		DeviceLink: testQRDevice,
		Deadline:   deadline,
		FrameUntil: frameUntil,
	})

	page := fx.loginPage(t)
	for _, want := range []string{
		`data-deadline-remaining-ms="120000"`,
		`data-frame-remaining-ms="30000"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the progress page does not carry %q", want)
		}
	}

	st, raw := fx.loginStatusFor(t, "attempt-1")
	if st.DeadlineRemainingMS != 120000 {
		t.Errorf("the status deadline remaining is %d ms, want 120000", st.DeadlineRemainingMS)
	}
	if st.FrameRemainingMS != 30000 {
		t.Errorf("the status frame remaining is %d ms, want 30000", st.FrameRemainingMS)
	}
	if !strings.Contains(raw, `"deadline_remaining_ms":120000`) ||
		!strings.Contains(raw, `"frame_remaining_ms":30000`) {
		t.Error("the status JSON does not carry both remaining lifetimes")
	}

	fx.clock.Advance(10 * time.Second)
	st, _ = fx.loginStatusFor(t, "attempt-1")
	if st.DeadlineRemainingMS != 110000 || st.FrameRemainingMS != 20000 {
		t.Error("the status remaining lifetimes did not shrink with the clock")
	}

	fx.clock.Advance(25 * time.Second)
	st, _ = fx.loginStatusFor(t, "attempt-1")
	if st.FrameRemainingMS != 0 {
		t.Errorf("the status frame remaining after expiry is %d ms, want 0", st.FrameRemainingMS)
	}
	if st.QR != "" {
		t.Error("the status still returns an expired QR image")
	}
	if st.DeadlineRemainingMS != 85000 {
		t.Errorf("the status deadline remaining is %d ms, want 85000", st.DeadlineRemainingMS)
	}

	// A comparison code belongs to the same frame lifetime and vanishes with it.
	t.Run("comparison code", func(t *testing.T) {
		fx := newLoginLifetimeFixture(t)
		fx.broker.SetLogin("health", tara.LoginView{
			AttemptID:   "attempt-1",
			Method:      tara.LoginMobileID,
			State:       "pending",
			ControlCode: "4821",
			Deadline:    testStart.Add(2 * time.Minute),
			FrameUntil:  testStart.Add(30 * time.Second),
		})
		st, _ := fx.loginStatusFor(t, "attempt-1")
		if st.ControlCode != "4821" || st.FrameRemainingMS != 30000 {
			t.Error("the current comparison code does not carry its frame lifetime")
		}
		fx.clock.Advance(31 * time.Second)
		st, _ = fx.loginStatusFor(t, "attempt-1")
		if st.ControlCode != "" {
			t.Error("the status still returns an expired comparison code")
		}
		if st.FrameRemainingMS != 0 {
			t.Errorf("the expired comparison code reports %d remaining ms, want 0", st.FrameRemainingMS)
		}
		if st.DeadlineRemainingMS != 89000 {
			t.Errorf("the deadline remaining is %d ms, want 89000", st.DeadlineRemainingMS)
		}
	})
}

func TestStatusPendingWithoutLink(t *testing.T) {
	fx := newServicesFixture(t, loginService())
	fx.broker.SetLogin("health", tara.LoginView{
		AttemptID: "attempt-1",
		Method:    tara.LoginSmartIDQR,
		State:     "pending",
	})

	st, _ := fx.loginStatusFor(t, "attempt-1")
	if st.AttemptID != "attempt-1" {
		t.Error("the status does not carry the exact attempt id")
	}
	if st.State != "pending" {
		t.Errorf("the status has state %q, want %q", st.State, "pending")
	}
	if st.QR != "" {
		t.Errorf("the status of an attempt without a device link has qr %q, want it empty", shortText(st.QR))
	}
	if st.ControlCode != "" {
		t.Errorf("a Smart-ID status has control_code %q, want it empty", st.ControlCode)
	}
	if st.Error != "" {
		t.Errorf("a pending status has error %q, want it empty", st.Error)
	}
}

func TestStatusHasQR(t *testing.T) {
	fx := newServicesFixture(t, loginService())
	fx.broker.SetLogin("health", tara.LoginView{
		AttemptID:  "attempt-1",
		Method:     tara.LoginSmartIDQR,
		State:      "pending",
		DeviceLink: testQRDevice,
	})

	st, _ := fx.loginStatusFor(t, "attempt-1")
	if st.AttemptID != "attempt-1" {
		t.Error("the status does not carry the exact attempt id")
	}
	_, width, height := decodeQR(t, st.QR)
	if width != 320 || height != 320 {
		t.Errorf("the QR image is %dx%d pixels, want 320x320", width, height)
	}
}

func TestStatusQRChangesWithLink(t *testing.T) {
	fx := newServicesFixture(t, loginService())

	qrOf := func(link string) string {
		t.Helper()
		fx.broker.SetLogin("health", tara.LoginView{
			AttemptID:  "attempt-1",
			Method:     tara.LoginSmartIDQR,
			State:      "pending",
			DeviceLink: link,
		})
		st, _ := fx.loginStatusFor(t, "attempt-1")
		decodeQR(t, st.QR)
		return st.QR
	}

	first := qrOf(testQRDevice)
	second := qrOf(testQRDeviceB)
	if first == second {
		t.Error("two different device links render the same QR image")
	}
	if again := qrOf(testQRDevice); again != first {
		t.Error("the same device link renders a different QR image the second time")
	}
}

func TestStatusUsesProviderFrame(t *testing.T) {
	fx := newServicesFixture(t, loginService())
	frame := encodeTestFrame(t)
	fx.broker.SetLogin("health", tara.LoginView{
		AttemptID:  "attempt-1",
		Method:     tara.LoginSmartIDQR,
		State:      "pending",
		DeviceLink: testQRDevice,
		QRPNG:      frame,
	})
	st, _ := fx.loginStatusFor(t, "attempt-1")
	raw, _, _ := decodeQR(t, st.QR)
	if string(raw) == frame {
		return
	}
	// A validated frame may be re-encoded, so compare decoded pixels instead.
	got := decodeTestImage(t, raw)
	want := decodeTestImage(t, decodeBase64(t, frame))
	if got.Bounds() != want.Bounds() {
		t.Fatal("the status drew the device link instead of the provider frame")
	}
	for y := 0; y < got.Bounds().Dy(); y++ {
		for x := 0; x < got.Bounds().Dx(); x++ {
			if got.At(x, y) != want.At(x, y) {
				t.Fatalf("the status changed the provider frame's pixel at (%d,%d)", x, y)
			}
		}
	}
}

func TestStatusDone(t *testing.T) {
	fx := newServicesFixture(t, loginService())
	if rec := fx.beginSmartID(t); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the Smart-ID login: status %d, want 303", rec.Code)
	}
	attemptID := fx.broker.Login("health").AttemptID
	fx.broker.FinishLogin("health", tara.Actor{ID: "actor-mari", Name: "Mari Tamm", Kind: "person", Relation: "SELF"})

	st, _ := fx.loginStatusFor(t, attemptID)
	if st.AttemptID != attemptID {
		t.Error("the status does not carry the exact attempt id")
	}
	if st.State != "done" {
		t.Errorf("the status of a finished login has state %q, want %q", st.State, "done")
	}
	if st.Error != "" {
		t.Errorf("the status of a finished login has error %q, want it empty", st.Error)
	}
	// The attempt is over: there is nothing left to scan or to compare.
	if st.QR != "" {
		t.Errorf("the status of a finished login has qr %q, want it empty", shortText(st.QR))
	}
	if st.ControlCode != "" {
		t.Errorf("the status of a finished login has control_code %q, want it empty", st.ControlCode)
	}

	// The attempt is over, so the page offers the forms again.
	page := fx.loginPage(t)
	if strings.Contains(page, "data-status-url") {
		t.Error("the connect page still shows the progress area after the login finished")
	}
	if !strings.Contains(page, `value="smartid-qr"`) {
		t.Error("the connect page does not offer the Smart-ID form again after the login finished")
	}
}

func TestStatusFailedShowsOurText(t *testing.T) {
	const ourText = "The portal refused the login. Try again."

	fx := newServicesFixture(t, loginService())
	if rec := fx.beginSmartID(t); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the Smart-ID login: status %d, want 303", rec.Code)
	}
	attemptID := fx.broker.Login("health").AttemptID
	fx.broker.FailLogin("health", ourText)

	st, _ := fx.loginStatusFor(t, attemptID)
	if st.State != "failed" {
		t.Errorf("the status of a failed login has state %q, want %q", st.State, "failed")
	}
	if st.Error != ourText {
		t.Errorf("the status of a failed login has error %q, want the text the broker gave us", st.Error)
	}
}

func TestMobileIDControlCode(t *testing.T) {
	fx := newServicesFixture(t, loginService())
	fx.broker.SetLogin("health", tara.LoginView{
		AttemptID:   "attempt-1",
		Method:      tara.LoginMobileID,
		State:       "pending",
		ControlCode: "4821",
		DeviceLink:  "",
	})

	st, _ := fx.loginStatusFor(t, "attempt-1")
	if st.ControlCode != "4821" {
		t.Error("the status of a Mobile-ID login does not carry the comparison code")
	}
	if st.QR != "" {
		t.Errorf("a Mobile-ID status has qr %q, want it empty", shortText(st.QR))
	}

	// The page shows the code before the script runs, and from then on the
	// script only keeps it up to date.
	page := fx.loginPage(t)
	if !strings.Contains(page, `<span class="code">4821</span>`) {
		t.Error("the progress area of a Mobile-ID login does not show the control code")
	}
	if strings.Contains(page, `class="qr"`) {
		t.Error("the progress area of a Mobile-ID login still shows a QR element")
	}
}

func TestCancel(t *testing.T) {
	fx := newServicesFixture(t, loginService())
	if rec := fx.beginSmartID(t); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the Smart-ID login: status %d, want 303", rec.Code)
	}
	attemptID := fx.broker.Login("health").AttemptID

	csrf := fx.csrfToken(t)
	rec := fx.send(t, http.MethodPost, "/services/health/login/cancel", url.Values{
		"csrf":       {csrf},
		"attempt_id": {attemptID},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the cancel: status %d, want 303", rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/" {
		t.Errorf("POST the cancel: Location %q, want /", loc)
	}
	if n := fx.called("CancelAttempt", "health"); n != 1 {
		t.Fatalf("the broker recorded %d CancelAttempt calls, want 1", n)
	}
	for _, c := range fx.broker.Calls() {
		if c.Method == "CancelAttempt" && c.AttemptID != attemptID {
			t.Error("the cancel named a different attempt id")
		}
	}

	st, err := fx.broker.Status("health")
	if err != nil {
		t.Fatalf("Status after a cancel returned an error: %v", err)
	}
	if st.State != tara.StateNotConnected {
		t.Errorf("the service is in state %q after a cancel, want %q", string(st.State), string(tara.StateNotConnected))
	}
}

func TestStatusNeedsSession(t *testing.T) {
	fx := newServicesFixture(t, loginService())
	fx.broker.SetLogin("health", tara.LoginView{AttemptID: "attempt-1", Method: tara.LoginSmartIDQR, State: "pending"})
	fx.cookie = ""

	for _, path := range []string{
		"/services/health/login/status?attempt_id=attempt-1",
		"/services/health/login",
	} {
		rec := fx.send(t, http.MethodGet, path, nil)
		if rec.Code != http.StatusSeeOther {
			t.Errorf("GET %s without a session: status %d, want 303", path, rec.Code)
			continue
		}
		if loc := rec.Result().Header.Get("Location"); loc != "/login" {
			t.Errorf("GET %s without a session: Location %q, want /login", path, loc)
		}
	}
}

func TestLoginBeginAuditNoContact(t *testing.T) {
	base := taratest.NewFakeBroker(loginService())
	broker := &pushBroker{FakeBroker: base}
	fx := newServicesFixtureOver(t, broker, base)
	saveLoginContact(t, fx, testIDCode, testPhone)
	broker.store = fx.store

	csrf := fx.csrfToken(t)
	rec := fx.send(t, http.MethodPost, "/services/health/login", url.Values{
		"csrf":    {csrf},
		"binding": {"govsso"},
		"method":  {string(tara.LoginMobileID)},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the Mobile-ID push: status %d, want 303", rec.Code)
	}

	rows := auditRows(t, fx.store)
	var begins []store.AuditRow
	for _, row := range rows {
		if row.Tool == loginBeginTool {
			begins = append(begins, row)
		}
	}
	if len(begins) != 1 {
		t.Fatalf("the audit holds %d login-begin rows after one attempt, want 1", len(begins))
	}
	got := begins[0]
	if got.Kind != "admin" {
		t.Errorf("the login-begin audit row's kind is not %q", "admin")
	}
	if got.Agent != "admin" {
		t.Errorf("the login-begin audit row's agent is not %q", "admin")
	}
	if got.Service != "health" {
		t.Errorf("the login-begin audit row's service is not %q", "health")
	}
	if got.Tool != "login-begin" {
		t.Errorf("the login-begin audit row's tool is not %q", "login-begin")
	}
	if got.Outcome != "ok" {
		t.Errorf("the login-begin audit row's outcome is not %q", "ok")
	}
	if want := testStart.Unix(); got.At != want {
		t.Errorf("the login-begin audit row's at is not the clock's time %d", want)
	}

	// The saved contact belongs to the broker and nowhere else.
	for _, row := range rows {
		for _, col := range []string{
			row.Kind, row.Agent, row.Service, row.Tool,
			row.RequestedActor, row.VerifiedActor, row.Outcome,
		} {
			if strings.Contains(col, testPhone) {
				t.Error("an audit column carries the saved phone number")
			}
			if strings.Contains(col, testIDCode) {
				t.Error("an audit column carries the saved identity code")
			}
		}
	}

	// The progress page and its status never show the contact either.
	page := fx.loginPage(t)
	for _, pageText := range []string{page} {
		if strings.Contains(pageText, testPhone) || strings.Contains(pageText, testIDCode) {
			t.Error("the connect page echoes a saved contact value")
		}
	}
	attemptID := base.Login("health").AttemptID
	_, raw := fx.loginStatusFor(t, attemptID)
	if strings.Contains(raw, testPhone) || strings.Contains(raw, testIDCode) {
		t.Error("the status JSON echoes a saved contact value")
	}
}

func TestGetDoesNotStartLogin(t *testing.T) {
	fx := newServicesFixture(t, loginService())

	for i := 0; i < 10; i++ {
		if page := fx.loginPage(t); !strings.Contains(page, `value="smartid-qr"`) {
			t.Fatalf("GET /services/health/login %d: the page does not offer the Smart-ID form", i+1)
		}
	}
	if n := fx.called("BeginLogin", "health"); n != 0 {
		t.Errorf("the broker recorded %d BeginLogin calls from ten page loads, want none", n)
	}
	if rows := auditRows(t, fx.store); len(rows) != 1 {
		t.Errorf("the audit holds %d rows after ten page loads, want only the login row", len(rows))
	}
}

func TestDeviceLinkNotInJSON(t *testing.T) {
	fx := newServicesFixture(t, loginService())
	fx.broker.SetLogin("health", tara.LoginView{
		AttemptID:  "attempt-1",
		Method:     tara.LoginSmartIDQR,
		State:      "pending",
		DeviceLink: testQRDevice,
	})

	st, raw := fx.loginStatusFor(t, "attempt-1")
	if st.AttemptID != "attempt-1" {
		t.Error("the status does not carry the exact attempt id")
	}
	if !strings.Contains(raw, `"attempt_id":"attempt-1"`) {
		t.Error("the status JSON carries no attempt id")
	}
	if strings.Contains(raw, testQRToken) {
		t.Error("the status JSON carries the token of the device link")
	}
	if strings.Contains(raw, testQRDevice) {
		t.Error("the status JSON carries the device link")
	}
	if strings.Contains(raw, "https://") {
		t.Error("the status JSON carries a URL; the device link is rendered into an image, never handed out")
	}
	if !strings.Contains(raw, `"qr":"data:image/png;base64,`) {
		t.Error("the status JSON carries no QR image")
	}
}

func TestLoginPageOffersFromStatus(t *testing.T) {
	fx := newServicesFixture(t, loginService())
	saveLoginContact(t, fx, testIDCode, testPhone)
	page := fx.loginPage(t)

	for _, want := range []string{
		"Terviseportaal",
		"health",
		`action="/services/health/login"`,
		"Smart-ID (QR code)",
		"Smart-ID (code)",
		"Mobile-ID",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the connect page does not contain %q", want)
		}
	}
	gotMethods := methodValues(page)
	wantMethods := []string{
		string(tara.LoginSmartIDQR),
		string(tara.LoginSmartIDCode),
		string(tara.LoginMobileID),
	}
	if len(gotMethods) != len(wantMethods) {
		t.Fatalf("the connect page offers %d method form(s), want %d", len(gotMethods), len(wantMethods))
	}
	for i, want := range wantMethods {
		if gotMethods[i] != want {
			t.Errorf("offer form %d has method %q, want %q", i, gotMethods[i], want)
		}
	}
	forms := offerForm.FindAllString(page, -1)
	if len(forms) != len(wantMethods) {
		t.Fatalf("the connect page has %d begin form(s), want %d", len(forms), len(wantMethods))
	}
	for _, form := range forms {
		if !strings.Contains(form, `name="csrf"`) {
			t.Error("a login form carries no CSRF token")
		}
		if !strings.Contains(form, `name="binding"`) {
			t.Error("a login form carries no binding selector")
		}
	}
	// Nothing is stored or pre-filled in the page, and the removed raw input
	// fields are gone for good.
	for _, field := range []string{"phone", "id_code"} {
		if strings.Contains(page, `name="`+field+`"`) {
			t.Errorf("the connect page still renders an input named %q", field)
		}
	}
	if strings.Contains(page, testPhone) || strings.Contains(page, testIDCode) {
		t.Error("the connect page echoes a saved contact value")
	}
	// No attempt is under way, so there is nothing to poll and nothing to read
	// out to the owner.
	for _, notWant := range []string{"data-status-url", "Scan with the Smart-ID app"} {
		if strings.Contains(page, notWant) {
			t.Errorf("the connect page before a login contains %q", notWant)
		}
	}
}

// TestDashboardOfferMatrix covers E19-T6: only the offers the dashboard can
// render appear, the stored pushes become buttons when their saved details
// exist and point to the setup page when they are missing, and no contact
// input field is ever rendered.
func TestDashboardOfferMatrix(t *testing.T) {
	offers := append(loginOffers(),
		authn.Offer{
			Binding: "direct", Provider: "direct",
			Method: authn.MethodSmartIDCode, Input: authn.InputPersonalCode, Surface: authn.SurfaceCompare,
		},
		authn.Offer{
			Binding: "card", Provider: "direct",
			Method: authn.MethodIDCard, Input: authn.InputNone, Surface: authn.SurfaceNone, LocalCard: true,
		},
		authn.Offer{
			Binding: "card-plain", Provider: "direct",
			Method: authn.MethodIDCard, Input: authn.InputNone, Surface: authn.SurfaceNone,
		},
		authn.Offer{
			Binding: "widget", Provider: "dokobit",
			Method: authn.MethodSmartIDCode, Input: authn.InputWidget, Surface: authn.SurfaceWidget,
		},
		authn.Offer{
			Binding: "redirect", Provider: "dokobit",
			Method: authn.MethodMobileID, Input: authn.InputPhoneAndCode, Surface: authn.SurfaceRedirect,
		},
	)
	base := taratest.NewFakeBroker(loginService())
	broker := &rawStatusBroker{
		FakeBroker: base,
		status: tara.Status{
			Service: "health", Title: "Terviseportaal",
			State: tara.StateNotConnected, Offers: offers,
		},
	}
	fx := newServicesFixtureOver(t, broker, base)

	// No saved details: QR, the owner-only local card and the browser-required
	// offers are buttons; the stored pushes link to setup.
	page := fx.loginPage(t)
	got := methodValues(page)
	wantMethodsNoSetup := []string{
		string(tara.LoginSmartIDQR),
		string(tara.LoginIDCard),
		string(tara.LoginSmartIDCode),
		string(tara.LoginMobileID),
	}
	if len(got) != len(wantMethodsNoSetup) {
		t.Fatalf("the page without saved details offers %d form(s), want %d", len(got), len(wantMethodsNoSetup))
	}
	for i, want := range wantMethodsNoSetup {
		if got[i] != want {
			t.Errorf("offer form %d has method %q, want %q", i, got[i], want)
		}
	}
	for _, want := range []string{
		"Smart-ID (code)", "Mobile-ID", "Logs in by ID card",
		"Smart-ID in browser", "Mobile-ID in browser", `href="/login-details"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page without saved details does not contain %q", want)
		}
	}
	for _, notWant := range []string{
		"card-plain", "Dokobit", `name="phone"`, `name="id_code"`,
	} {
		if strings.Contains(page, notWant) {
			t.Errorf("the page without saved details contains %q", notWant)
		}
	}
	if strings.Contains(page, `class="offer setup"`) == false {
		t.Error("the page without saved details has no setup link for a stored push")
	}

	// Code only: classic is a push button, Mobile-ID still needs the phone,
	// and the browser-required offers stay buttons.
	saveLoginContact(t, fx, testIDCode, "")
	page = fx.loginPage(t)
	got = methodValues(page)
	wantEarly := []string{
		string(tara.LoginSmartIDQR),
		string(tara.LoginSmartIDCode),
		string(tara.LoginIDCard),
		string(tara.LoginSmartIDCode),
		string(tara.LoginMobileID),
	}
	if len(got) != len(wantEarly) {
		t.Fatalf("the page with only a code offers %d form(s), want %d", len(got), len(wantEarly))
	}
	for i := range wantEarly {
		if got[i] != wantEarly[i] {
			t.Errorf("offer form %d has method %q, want %q", i, got[i], wantEarly[i])
		}
	}
	if !strings.Contains(page, "Mobile-ID") || !strings.Contains(page, `class="offer setup"`) {
		t.Error("the page with only a code does not link Mobile-ID to setup")
	}
	if strings.Contains(page, testIDCode) {
		t.Error("the page shows the saved personal code")
	}

	// Code and phone: every stored push, the ID card and the browser offers
	// are buttons.
	saveLoginContact(t, fx, testIDCode, testPhone)
	page = fx.loginPage(t)
	got = methodValues(page)
	want := []string{
		string(tara.LoginSmartIDQR),
		string(tara.LoginSmartIDCode),
		string(tara.LoginMobileID),
		string(tara.LoginIDCard),
		string(tara.LoginSmartIDCode),
		string(tara.LoginMobileID),
	}
	if len(got) != len(want) {
		t.Fatalf("the page with full saved details offers %d form(s), want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("offer form %d has method %q, want %q", i, got[i], want[i])
		}
	}
	if strings.Contains(page, `class="offer setup"`) {
		t.Error("the page with full saved details still shows a setup link")
	}
	for _, notWant := range []string{"card-plain", "Dokobit", `name="phone"`, `name="id_code"`} {
		if strings.Contains(page, notWant) {
			t.Errorf("the page with full saved details contains %q", notWant)
		}
	}
	if strings.Contains(page, testPhone) || strings.Contains(page, testIDCode) {
		t.Error("the page with full saved details echoes a contact value")
	}
}

func TestLoginPageShowsProgress(t *testing.T) {
	fx := newServicesFixture(t, loginService())

	// A Smart-ID attempt in flight: the progress area instead of the forms.
	fx.broker.SetLogin("health", tara.LoginView{
		AttemptID: "attempt-1",
		Method:    tara.LoginSmartIDQR,
		State:     "pending",
	})
	page := fx.loginPage(t)
	for _, want := range []string{
		`data-status-url="/services/health/login/status?attempt_id=attempt-1"`,
		`data-attempt-id="attempt-1"`,
		`src="/static/login.js"`,
		`action="/services/health/login/cancel"`,
		`name="attempt_id" value="attempt-1"`,
		`class="qr"`,
		"Scan with the Smart-ID app and confirm with PIN1",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the progress area of a Smart-ID login does not contain %q", want)
		}
	}
	for _, notWant := range []string{`value="smartid-qr"`, `value="mobile-id"`, `name="phone"`} {
		if strings.Contains(page, notWant) {
			t.Errorf("the connect page of a running login still contains %q", notWant)
		}
	}

	// The verifying step is the same page with another state.
	fx.broker.SetLogin("health", tara.LoginView{AttemptID: "attempt-1", Method: tara.LoginSmartIDQR, State: "verifying"})
	if page := fx.loginPage(t); !strings.Contains(page, "data-status-url") {
		t.Error("the connect page of a verifying login does not show the progress area")
	}

	// A Mobile-ID attempt tells the owner to compare the code on the phone.
	fx.broker.SetLogin("health", tara.LoginView{
		AttemptID:   "attempt-2",
		Method:      tara.LoginMobileID,
		State:       "pending",
		ControlCode: "4821",
	})
	page = fx.loginPage(t)
	for _, want := range []string{
		"Check that your phone shows the same code, then enter PIN1",
		`<span class="code">4821</span>`,
		`data-status-url="/services/health/login/status?attempt_id=attempt-2"`,
		`name="attempt_id" value="attempt-2"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the progress area of a Mobile-ID login does not contain %q", want)
		}
	}
}

func TestLoginUnknownServiceIs404(t *testing.T) {
	fx := newServicesFixture(t, loginService())
	csrf := fx.csrfToken(t)

	for _, path := range []string{
		"/services/nope/login",
		"/services/nope/login/status?attempt_id=attempt-1",
	} {
		rec := fx.send(t, http.MethodGet, path, nil)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s for an unknown service: status %d, want 404", path, rec.Code)
		}
	}
	for _, path := range []string{
		"/services/nope/login",
		"/services/nope/login/cancel",
	} {
		rec := fx.send(t, http.MethodPost, path, url.Values{"csrf": {csrf}})
		if rec.Code != http.StatusNotFound {
			t.Errorf("POST %s for an unknown service: status %d, want 404", path, rec.Code)
		}
	}
	if n := fx.called("BeginLogin", "nope"); n != 0 {
		t.Errorf("the broker recorded %d BeginLogin calls for the unknown service, want none", n)
	}
	if n := fx.called("CancelAttempt", "nope"); n != 0 {
		t.Errorf("the broker recorded %d CancelAttempt calls for the unknown service, want none", n)
	}
}

// TestStatusQRFailureIsFailed: a device link that cannot be drawn is not a
// pending login with an empty picture. The owner would wait for a code that
// never appears, so the status says the attempt failed, in a sentence of ours,
// and the script stops polling on it.
func TestStatusQRFailureIsFailed(t *testing.T) {
	const wantText = "The QR code could not be drawn. Start the login again."

	fx := newServicesFixture(t, loginService())
	long := "https://tara.ria.ee/login/device?token=" + strings.Repeat("a", 5000)
	fx.broker.SetLogin("health", tara.LoginView{
		AttemptID:  "attempt-1",
		Method:     tara.LoginSmartIDQR,
		State:      "pending",
		DeviceLink: long,
	})

	st, raw := fx.loginStatusFor(t, "attempt-1")
	if st.AttemptID != "attempt-1" {
		t.Error("the status does not carry the exact attempt id")
	}
	if st.State != "failed" {
		t.Errorf("the status of an undrawable device link has state %q, want %q", st.State, "failed")
	}
	if st.Error != wantText {
		t.Errorf("the status of an undrawable device link has error %q, want our own sentence", shortText(st.Error))
	}
	if st.QR != "" {
		t.Errorf("the status of an undrawable device link has qr %q, want it empty", shortText(st.QR))
	}
	if strings.Contains(raw, strings.Repeat("a", 64)) {
		t.Error("the status JSON carries the device link")
	}
}

// TestStaleTab covers E19-T6: a tab left on an old attempt cannot display or
// cancel a replacement attempt that is now the service's own.
func TestStaleTab(t *testing.T) {
	fx := newServicesFixture(t, loginService())
	csrf := fx.csrfToken(t)
	if rec := fx.beginSmartID(t); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the first Smart-ID login: status %d, want 303", rec.Code)
	}
	old := fx.broker.Login("health").AttemptID
	if old == "" {
		t.Fatal("the first login has no attempt id")
	}
	fx.broker.SetLogin("health", tara.LoginView{
		AttemptID: old, Method: tara.LoginSmartIDQR, State: "pending", DeviceLink: testQRDevice,
	})
	fx.broker.SetLogin("health", tara.LoginView{
		AttemptID: "attempt-2", Method: tara.LoginMobileID, State: "pending", ControlCode: "9753",
	})

	// The old tab asks for its own attempt id, not for whatever is current.
	st, raw := fx.loginStatusFor(t, old)
	if st.State != "" {
		t.Error("the stale status reports a state for a replaced attempt")
	}
	if st.QR != "" || st.ControlCode != "" {
		t.Error("the stale status displays the replacement attempt's credentials")
	}
	if strings.Contains(raw, "9753") || strings.Contains(raw, testQRToken) {
		t.Error("the stale status leaks a credential of an attempt that is not its own")
	}

	// The current attempt still sees its own state and comparison code.
	current, curRaw := fx.loginStatusFor(t, "attempt-2")
	if current.State != "pending" {
		t.Error("the current attempt is not visible under its own id")
	}
	if current.ControlCode != "9753" {
		t.Error("the current attempt does not show its own comparison code")
	}
	if strings.Contains(curRaw, testQRToken) {
		t.Error("the current attempt's status carries the stale attempt's link")
	}

	// Cancelling with the old attempt id must leave the replacement alive.
	rec := fx.send(t, http.MethodPost, "/services/health/login/cancel", url.Values{
		"csrf":       {csrf},
		"attempt_id": {old},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the stale cancel: status %d, want 303", rec.Code)
	}
	view := fx.broker.Login("health")
	if view.AttemptID != "attempt-2" || view.State != "pending" {
		t.Fatal("a stale cancel removed or changed the replacement attempt")
	}

	// A cancel with no attempt id is refused and changes nothing either.
	rec = fx.send(t, http.MethodPost, "/services/health/login/cancel", url.Values{"csrf": {csrf}})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("POST a cancel without an attempt id: status %d, want 400", rec.Code)
	}
	if view := fx.broker.Login("health"); view.AttemptID != "attempt-2" || view.State != "pending" {
		t.Fatal("a cancel without an attempt id changed the live attempt")
	}
}

// TestLoginStatusExpiredClearsCredentials covers E19-T6: once the attempt's
// deadline has passed the status clears the picture and comparison code and
// stops the page on a terminal state.
func TestLoginStatusExpiredClearsCredentials(t *testing.T) {
	const wantText = "The login timed out. Start it again."

	fx := newServicesFixture(t, loginService())
	fx.broker.SetLogin("health", tara.LoginView{
		AttemptID:   "attempt-1",
		Method:      tara.LoginSmartIDQR,
		State:       "pending",
		DeviceLink:  testQRDevice,
		ControlCode: "4821",
		Deadline:    testStart.Add(time.Minute),
	})
	fx.clock.Advance(2 * time.Minute)

	st, raw := fx.loginStatusFor(t, "attempt-1")
	if st.AttemptID != "attempt-1" {
		t.Error("the expired status does not carry the exact attempt id")
	}
	if st.State != "failed" {
		t.Errorf("the expired status has state %q, want %q", st.State, "failed")
	}
	if st.Error != wantText {
		t.Error("the expired status does not show our own expiry sentence")
	}
	if st.QR != "" || st.ControlCode != "" {
		t.Error("the expired status still shows a QR image or comparison code")
	}
	if strings.Contains(raw, testQRToken) || strings.Contains(raw, "4821") {
		t.Error("the expired status leaks a credential")
	}

	page := fx.loginPage(t)
	if strings.Contains(page, "data-status-url") {
		t.Error("the expired attempt still shows the progress area")
	}
	if !strings.Contains(page, wantText) {
		t.Error("the expired page does not show the expiry sentence")
	}
	if !strings.Contains(page, `value="smartid-qr"`) {
		t.Error("the expired page does not offer the login forms again")
	}
}

// TestTerminalStatusKeepsNoCredentials: a login that is over — done or failed —
// is not waiting for a phone any more. Whatever the attempt left behind must not
// come back as a QR image or a control code, and a stale device link that cannot
// even be drawn must not turn a finished login into a failed one.
func TestTerminalStatusKeepsNoCredentials(t *testing.T) {
	const refuseText = "The portal refused the login. Try again."

	t.Run("done", func(t *testing.T) {
		fx := newServicesFixture(t, loginService())
		fx.broker.SetLogin("health", tara.LoginView{
			AttemptID:   "attempt-1",
			Method:      tara.LoginSmartIDQR,
			State:       "pending",
			DeviceLink:  testQRDevice,
			ControlCode: "4821",
		})
		fx.broker.FinishLogin("health", tara.Actor{ID: "actor-mari", Name: "Mari Tamm"})

		st, _ := fx.loginStatusFor(t, "attempt-1")
		if st.AttemptID != "attempt-1" {
			t.Error("the finished status does not carry the exact attempt id")
		}
		if st.State != "done" {
			t.Fatalf("the status of a finished login has state %q, want %q", st.State, "done")
		}
		if st.QR != "" {
			t.Errorf("the status of a finished login has qr %q, want it empty", shortText(st.QR))
		}
		if st.ControlCode != "" {
			t.Errorf("the status of a finished login has control_code %q, want it empty", st.ControlCode)
		}
	})

	t.Run("done with an undrawable link", func(t *testing.T) {
		fx := newServicesFixture(t, loginService())
		fx.broker.SetLogin("health", tara.LoginView{
			AttemptID:  "attempt-1",
			Method:     tara.LoginSmartIDQR,
			State:      "pending",
			DeviceLink: "https://tara.ria.ee/login/device?token=" + strings.Repeat("a", 5000),
		})
		fx.broker.FinishLogin("health", tara.Actor{ID: "actor-mari", Name: "Mari Tamm"})

		st, _ := fx.loginStatusFor(t, "attempt-1")
		if st.State != "done" {
			t.Errorf("the status of a finished login has state %q, want %q: a stale link must not turn it into a failure", st.State, "done")
		}
		if st.Error != "" {
			t.Errorf("the status of a finished login has error %q, want it empty", st.Error)
		}
		if st.QR != "" {
			t.Errorf("the status of a finished login has qr %q, want it empty", shortText(st.QR))
		}
	})

	t.Run("failed", func(t *testing.T) {
		fx := newServicesFixture(t, loginService())
		fx.broker.SetLogin("health", tara.LoginView{
			AttemptID:   "attempt-1",
			Method:      tara.LoginMobileID,
			State:       "pending",
			ControlCode: "4821",
			DeviceLink:  testQRDevice,
		})
		fx.broker.FailLogin("health", refuseText)

		st, _ := fx.loginStatusFor(t, "attempt-1")
		if st.State != "failed" {
			t.Fatalf("the status of a failed login has state %q, want %q", st.State, "failed")
		}
		if st.Error != refuseText {
			t.Errorf("the status of a failed login has error %q, want the text the broker gave us", st.Error)
		}
		if st.QR != "" {
			t.Errorf("the status of a failed login has qr %q, want it empty", shortText(st.QR))
		}
		if st.ControlCode != "" {
			t.Errorf("the status of a failed login has control_code %q, want it empty", st.ControlCode)
		}
	})
}

// TestLoginPageShowsFailure: the attempt ended while the progress page was
// polling. The owner lands on the forms again and has to read why the attempt
// stopped, or the failure is invisible.
func TestLoginPageShowsFailure(t *testing.T) {
	const ourText = "The portal refused the login. Try again."

	fx := newServicesFixture(t, loginService())
	if rec := fx.beginSmartID(t); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the Smart-ID login: status %d, want 303", rec.Code)
	}
	fx.broker.FailLogin("health", ourText)

	page := fx.loginPage(t)
	if !strings.Contains(page, ourText) {
		t.Error("the connect page of a failed login does not show the text the broker gave us")
	}
	if !strings.Contains(page, `value="smartid-qr"`) {
		t.Error("the connect page of a failed login does not offer the QR form again")
	}
	if !strings.Contains(page, `href="/login-details"`) {
		t.Error("the connect page of a failed login does not point missing push details to setup")
	}
	if strings.Contains(page, `name="phone"`) || strings.Contains(page, `name="id_code"`) {
		t.Error("the connect page of a failed login renders a contact input field")
	}
	if strings.Contains(page, "data-status-url") {
		t.Error("the connect page of a failed login still shows the progress area")
	}

	// The sentence is text, not markup, like everything else a page shows.
	fx.broker.FailLogin("health", `Refused <script>alert(1)</script>`)
	page = fx.loginPage(t)
	if strings.Contains(page, "<script>alert(1)</script>") {
		t.Error("the failure text is rendered as markup")
	}
	if !strings.Contains(page, "&lt;script&gt;") {
		t.Error("the failure text is not rendered escaped")
	}
}

// TestLoginJSScriptGuards checks the guards of the progress script that keep a
// stale progress area from lying. There is no browser in these tests, so what
// is checked is that the script carries them.
func TestLoginJSScriptGuards(t *testing.T) {
	fx := newServicesFixture(t, loginService())

	rec := fx.send(t, http.MethodGet, "/static/login.js", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /static/login.js: status %d, want 200", rec.Code)
	}
	script := body(t, rec)

	// The page names its exact attempt, and the script compares what the
	// status reports with it so a replacement cannot paint over it.
	if !strings.Contains(script, "data-attempt-id") || !strings.Contains(script, "attempt_id") {
		t.Error("the script does not bind polling to the exact attempt id")
	}
	// Remaining lifetimes come from the page and the status, and independent
	// timers clear frames and stop at the attempt deadline even when polling
	// stalls or fails.
	for _, want := range []string{
		"data-attempt-id",
		"data-frame-remaining-ms",
		"data-deadline-remaining-ms",
		"frame_remaining_ms",
		"deadline_remaining_ms",
		"frameTimer",
		"deadlineTimer",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("the script does not use %q for expiry and attempt scoping", want)
		}
	}
	// A value the portal no longer reports must not stay on the screen.
	if !strings.Contains(script, `removeAttribute("src")`) {
		t.Error("the script does not clear the QR image, so the previous attempt's code stays visible")
	}
	// An attempt that was cancelled or disabled somewhere else reports no state:
	// polling must stop and the owner must land on the services page, or the
	// poll renews the admin session for nobody.
	if !strings.Contains(script, `window.location.assign("/")`) {
		t.Error("the script does not return to the services page when the attempt is gone")
	}
	// A replacement attempt of the other method has no element to show its value
	// in: the page was rendered for the method of the first attempt.
	if !strings.Contains(script, "window.location.reload()") {
		t.Error("the script does not reload the page when a replacement attempt switches methods")
	}
	// The status request of a session that ended is answered with the login page,
	// which fetch follows: parsing that as JSON throws, and a poll that keeps
	// retrying leaves the dead session's credentials on the screen.
	if !strings.Contains(script, "response.redirected") {
		t.Error("the script does not notice that the status answer is the login page instead of a status")
	}
	if !strings.Contains(script, `window.location.assign("/login")`) {
		t.Error("the script does not send the owner to the login page when the admin session ended")
	}
}

// TestLoginJSLateResponseGuards covers the second rework of E19-T6: a status
// response that spent time in transit must have that elapsed time subtracted
// from its remaining lifetimes, so an expired frame is discarded and an
// existing attempt deadline is never extended.
func TestLoginJSLateResponseGuards(t *testing.T) {
	fx := newServicesFixture(t, loginService())

	rec := fx.send(t, http.MethodGet, "/static/login.js", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /static/login.js: status %d, want 200", rec.Code)
	}
	script := body(t, rec)
	for _, want := range []string{
		"requestStarted",
		"Date.now() - requestStarted",
		"candidateDeadline",
		"deadlineAt === 0 || candidateDeadline < deadlineAt",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("the script does not account for elapsed request time and deadline monotonicity (%q)", want)
		}
	}
}

func TestLoginJSIsServed(t *testing.T) {
	fx := newServicesFixture(t, loginService())

	rec := fx.send(t, http.MethodGet, "/static/login.js", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /static/login.js: status %d, want 200", rec.Code)
	}
	if got := rec.Result().Header.Get("Content-Type"); !strings.Contains(got, "javascript") {
		t.Errorf("GET /static/login.js: Content-Type %q, want a javascript type", got)
	}
	script := body(t, rec)
	for _, want := range []string{"data-status-url", "1000", "control_code", "qr", "attempt_id"} {
		if !strings.Contains(script, want) {
			t.Errorf("GET /static/login.js: the script does not mention %q", want)
		}
	}
}
