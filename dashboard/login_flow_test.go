package dashboard

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
)

// The login flow: the two forms of the connect page, the POSTs that start and
// cancel an attempt, and the JSON the progress area polls. Every value comes
// from the FakeBroker; nothing here reaches a portal.

// The two things the owner types for Mobile-ID in these tests. They are fake
// values of the right shape, and no failure message of this file prints them:
// a test log is not the place for what an owner types at a login.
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
	State       string `json:"state"`
	QR          string `json:"qr"`
	ControlCode string `json:"control_code"`
	Error       string `json:"error"`
}

// loginStatus fetches the status of the health service's login and decodes it.
// The raw body comes back too, for the tests that must see what the JSON does
// not carry.
func (fx *servicesFixture) loginStatus(t *testing.T) (loginStatusJSON, string) {
	t.Helper()
	rec := fx.send(t, http.MethodGet, "/services/health/login/status", nil)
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

// beginSmartID starts one Smart-ID login and returns the answer.
func (fx *servicesFixture) beginSmartID(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	csrf := fx.csrfToken(t)
	return fx.send(t, http.MethodPost, "/services/health/login",
		url.Values{"csrf": {csrf}, "method": {string(tara.LoginSmartIDQR)}})
}

// decodeQR checks that qr is a data: URL holding a PNG image and returns the
// image's size in pixels.
func decodeQR(t *testing.T, qr string) (width, height int) {
	t.Helper()
	const prefix = "data:image/png;base64,"
	if !strings.HasPrefix(qr, prefix) {
		t.Fatalf("the qr field is %q, want a data:image/png;base64, URL", shortText(qr))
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
	return bounds.Dx(), bounds.Dy()
}

// shortText keeps a failure message readable and keeps a long value out of the
// log.
func shortText(s string) string {
	if len(s) <= 32 {
		return s
	}
	return s[:32] + "..."
}

// attrOf returns the attributes of the element that carries name="field", so
// that a test can read what a form field really renders.
var attrOf = func(field string) *regexp.Regexp {
	return regexp.MustCompile(`name="` + regexp.QuoteMeta(field) + `"([^>]*)>`)
}

func TestBeginSmartID(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))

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

func TestBeginMobileIDPassesPhoneAndCode(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))
	csrf := fx.csrfToken(t)

	rec := fx.send(t, http.MethodPost, "/services/health/login", url.Values{
		"csrf":    {csrf},
		"method":  {string(tara.LoginMobileID)},
		"phone":   {testPhone},
		"id_code": {testIDCode},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the Mobile-ID login: status %d, want 303", rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/services/health/login" {
		t.Errorf("POST the Mobile-ID login: Location %q, want /services/health/login", loc)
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
		if c.Login.Method != tara.LoginMobileID {
			t.Errorf("the BeginLogin call has method %q, want %q", string(c.Login.Method), string(tara.LoginMobileID))
		}
		if c.Login.Phone != testPhone {
			t.Error("the BeginLogin call does not carry the phone number the form held")
		}
		if c.Login.IDCode != testIDCode {
			t.Error("the BeginLogin call does not carry the identity code the form held")
		}
	}
	if begins != 1 {
		t.Fatalf("the broker recorded %d BeginLogin calls, want 1", begins)
	}
}

// TestBeginRejectsBadForm: a POST that does not name a method the broker can
// start, or a Mobile-ID attempt without what Mobile-ID needs, is the caller's
// fault and never reaches the broker.
func TestBeginRejectsBadForm(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))

	cases := []struct {
		name string
		form url.Values
	}{
		{"no method", url.Values{}},
		{"unknown method", url.Values{"method": {"password"}}},
		{"mobile-id without a phone", url.Values{"method": {string(tara.LoginMobileID)}, "id_code": {testIDCode}}},
		{"mobile-id without a code", url.Values{"method": {string(tara.LoginMobileID)}, "phone": {testPhone}}},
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
	}
	if n := fx.called("BeginLogin", "health"); n != 0 {
		t.Errorf("the broker recorded %d BeginLogin calls for a refused form, want none", n)
	}
	if rows := auditRows(t, fx.store); len(rows) != 1 {
		t.Errorf("the audit holds %d rows after a refused form, want only the login row", len(rows))
	}
}

func TestStatusPendingWithoutLink(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))
	fx.broker.SetLogin("health", tara.LoginView{
		AttemptID: "attempt-1",
		Method:    tara.LoginSmartIDQR,
		State:     "pending",
	})

	st, _ := fx.loginStatus(t)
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
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))
	fx.broker.SetLogin("health", tara.LoginView{
		Method:     tara.LoginSmartIDQR,
		State:      "pending",
		DeviceLink: testQRDevice,
	})

	st, _ := fx.loginStatus(t)
	width, height := decodeQR(t, st.QR)
	if width != 320 || height != 320 {
		t.Errorf("the QR image is %dx%d pixels, want 320x320", width, height)
	}
}

func TestStatusQRChangesWithLink(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))

	qrOf := func(link string) string {
		t.Helper()
		fx.broker.SetLogin("health", tara.LoginView{
			Method:     tara.LoginSmartIDQR,
			State:      "pending",
			DeviceLink: link,
		})
		st, _ := fx.loginStatus(t)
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

func TestStatusDone(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))
	if rec := fx.beginSmartID(t); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the Smart-ID login: status %d, want 303", rec.Code)
	}
	fx.broker.FinishLogin("health", tara.Actor{ID: "actor-mari", Name: "Mari Tamm", Kind: "person", Relation: "SELF"})

	st, _ := fx.loginStatus(t)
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

	fx := newServicesFixture(t, healthService(tara.StateNotConnected))
	if rec := fx.beginSmartID(t); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the Smart-ID login: status %d, want 303", rec.Code)
	}
	fx.broker.FailLogin("health", ourText)

	st, _ := fx.loginStatus(t)
	if st.State != "failed" {
		t.Errorf("the status of a failed login has state %q, want %q", st.State, "failed")
	}
	if st.Error != ourText {
		t.Errorf("the status of a failed login has error %q, want the text the broker gave us", st.Error)
	}
}

func TestMobileIDControlCode(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))
	fx.broker.SetLogin("health", tara.LoginView{
		Method:      tara.LoginMobileID,
		State:       "pending",
		ControlCode: "4821",
		DeviceLink:  "",
	})

	st, _ := fx.loginStatus(t)
	if st.ControlCode != "4821" {
		t.Errorf("the status of a Mobile-ID login has control_code %q, want %q", st.ControlCode, "4821")
	}
	if st.QR != "" {
		t.Errorf("a Mobile-ID status has qr %q, want it empty", shortText(st.QR))
	}

	// The page shows the code before the script runs, and from then on the
	// script only keeps it up to date.
	page := fx.loginPage(t)
	if !strings.Contains(page, "4821") {
		t.Error("the progress area of a Mobile-ID login does not show the control code")
	}
}

func TestCancel(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))
	if rec := fx.beginSmartID(t); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the Smart-ID login: status %d, want 303", rec.Code)
	}

	csrf := fx.csrfToken(t)
	rec := fx.send(t, http.MethodPost, "/services/health/login/cancel", url.Values{"csrf": {csrf}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the cancel: status %d, want 303", rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/" {
		t.Errorf("POST the cancel: Location %q, want /", loc)
	}
	if n := fx.called("CancelLogin", "health"); n != 1 {
		t.Fatalf("the broker recorded %d CancelLogin calls, want 1", n)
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
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))
	fx.broker.SetLogin("health", tara.LoginView{Method: tara.LoginSmartIDQR, State: "pending"})
	fx.cookie = ""

	for _, path := range []string{
		"/services/health/login/status",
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

func TestPhoneAndCodeNotAudited(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))
	csrf := fx.csrfToken(t)

	rec := fx.send(t, http.MethodPost, "/services/health/login", url.Values{
		"csrf":    {csrf},
		"method":  {string(tara.LoginMobileID)},
		"phone":   {testPhone},
		"id_code": {testIDCode},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the Mobile-ID login: status %d, want 303", rec.Code)
	}

	rows := auditRows(t, fx.store)
	if len(rows) != 2 {
		t.Fatalf("the audit holds %d rows after one login and one attempt, want 2", len(rows))
	}
	got := rows[0]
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

	// What the owner typed belongs to the broker and nowhere else. The
	// messages name the column, never the value.
	for _, row := range rows {
		columns := []struct {
			name, value string
		}{
			{"kind", row.Kind},
			{"agent", row.Agent},
			{"service", row.Service},
			{"tool", row.Tool},
			{"requested_actor", row.RequestedActor},
			{"verified_actor", row.VerifiedActor},
			{"outcome", row.Outcome},
		}
		for _, col := range columns {
			if strings.Contains(col.value, testPhone) {
				t.Errorf("the audit's %s column carries the phone number the owner typed", col.name)
			}
			if strings.Contains(col.value, testIDCode) {
				t.Errorf("the audit's %s column carries the identity code the owner typed", col.name)
			}
		}
	}

	// The page the owner lands on is empty: nothing is stored or pre-filled.
	if page := fx.loginPage(t); strings.Contains(page, testPhone) || strings.Contains(page, testIDCode) {
		t.Error("the connect page carries what the owner typed at the last login")
	}
}

func TestGetDoesNotStartLogin(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))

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
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))
	fx.broker.SetLogin("health", tara.LoginView{
		Method:     tara.LoginSmartIDQR,
		State:      "pending",
		DeviceLink: testQRDevice,
	})

	_, raw := fx.loginStatus(t)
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

func TestLoginPageOffersBothForms(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))
	page := fx.loginPage(t)

	for _, want := range []string{
		"Terviseportaal",
		"health",
		`action="/services/health/login"`,
		`value="smartid-qr"`,
		`value="mobile-id"`,
		"Smart-ID",
		"Mobile-ID",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the connect page does not contain %q", want)
		}
	}
	// Nothing is stored or pre-filled in the two Mobile-ID fields, and neither
	// may the browser remember a value for them.
	for _, field := range []string{"phone", "id_code"} {
		m := attrOf(field).FindStringSubmatch(page)
		if m == nil {
			t.Errorf("the connect page has no %q field", field)
			continue
		}
		attrs := m[1]
		if !strings.Contains(attrs, `autocomplete="off"`) {
			t.Errorf("the %q field does not say autocomplete=\"off\"", field)
		}
		if strings.Contains(attrs, "value=") {
			t.Errorf("the %q field carries a value", field)
		}
	}
	// No attempt is under way, so there is nothing to poll and nothing to read
	// out to the owner.
	for _, notWant := range []string{"data-status-url", "Scan with the Smart-ID app"} {
		if strings.Contains(page, notWant) {
			t.Errorf("the connect page before a login contains %q", notWant)
		}
	}
}

func TestLoginPageShowsProgress(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))

	// A Smart-ID attempt in flight: the progress area instead of the forms.
	fx.broker.SetLogin("health", tara.LoginView{
		AttemptID: "attempt-1",
		Method:    tara.LoginSmartIDQR,
		State:     "pending",
	})
	page := fx.loginPage(t)
	for _, want := range []string{
		`data-status-url="/services/health/login/status"`,
		`src="/static/login.js"`,
		`action="/services/health/login/cancel"`,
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
	fx.broker.SetLogin("health", tara.LoginView{Method: tara.LoginSmartIDQR, State: "verifying"})
	if page := fx.loginPage(t); !strings.Contains(page, "data-status-url") {
		t.Error("the connect page of a verifying login does not show the progress area")
	}

	// A Mobile-ID attempt tells the owner to compare the code on the phone.
	fx.broker.SetLogin("health", tara.LoginView{
		Method:      tara.LoginMobileID,
		State:       "pending",
		ControlCode: "4821",
	})
	page = fx.loginPage(t)
	for _, want := range []string{
		"Check that your phone shows the same code, then enter PIN1",
		"4821",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the progress area of a Mobile-ID login does not contain %q", want)
		}
	}
}

func TestLoginUnknownServiceIs404(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))
	csrf := fx.csrfToken(t)

	for _, path := range []string{
		"/services/nope/login",
		"/services/nope/login/status",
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
	if n := fx.called("CancelLogin", "nope"); n != 0 {
		t.Errorf("the broker recorded %d CancelLogin calls for the unknown service, want none", n)
	}
}

// TestStatusQRFailureIsFailed: a device link that cannot be drawn is not a
// pending login with an empty picture. The owner would wait for a code that
// never appears, so the status says the attempt failed, in a sentence of ours,
// and the script stops polling on it.
func TestStatusQRFailureIsFailed(t *testing.T) {
	const wantText = "The QR code could not be drawn. Start the login again."

	fx := newServicesFixture(t, healthService(tara.StateNotConnected))
	long := "https://tara.ria.ee/login/device?token=" + strings.Repeat("a", 5000)
	fx.broker.SetLogin("health", tara.LoginView{
		Method:     tara.LoginSmartIDQR,
		State:      "pending",
		DeviceLink: long,
	})

	st, raw := fx.loginStatus(t)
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

// TestTerminalStatusKeepsNoCredentials: a login that is over — done or failed —
// is not waiting for a phone any more. Whatever the attempt left behind must not
// come back as a QR image or a control code, and a stale device link that cannot
// even be drawn must not turn a finished login into a failed one.
func TestTerminalStatusKeepsNoCredentials(t *testing.T) {
	const refuseText = "The portal refused the login. Try again."

	t.Run("done", func(t *testing.T) {
		fx := newServicesFixture(t, healthService(tara.StateNotConnected))
		fx.broker.SetLogin("health", tara.LoginView{
			Method:      tara.LoginSmartIDQR,
			State:       "pending",
			DeviceLink:  testQRDevice,
			ControlCode: "4821",
		})
		fx.broker.FinishLogin("health", tara.Actor{ID: "actor-mari", Name: "Mari Tamm"})

		st, _ := fx.loginStatus(t)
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
		fx := newServicesFixture(t, healthService(tara.StateNotConnected))
		fx.broker.SetLogin("health", tara.LoginView{
			Method:     tara.LoginSmartIDQR,
			State:      "pending",
			DeviceLink: "https://tara.ria.ee/login/device?token=" + strings.Repeat("a", 5000),
		})
		fx.broker.FinishLogin("health", tara.Actor{ID: "actor-mari", Name: "Mari Tamm"})

		st, _ := fx.loginStatus(t)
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
		fx := newServicesFixture(t, healthService(tara.StateNotConnected))
		fx.broker.SetLogin("health", tara.LoginView{
			Method:      tara.LoginMobileID,
			State:       "pending",
			ControlCode: "4821",
			DeviceLink:  testQRDevice,
		})
		fx.broker.FailLogin("health", refuseText)

		st, _ := fx.loginStatus(t)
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

	fx := newServicesFixture(t, healthService(tara.StateNotConnected))
	if rec := fx.beginSmartID(t); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the Smart-ID login: status %d, want 303", rec.Code)
	}
	fx.broker.FailLogin("health", ourText)

	page := fx.loginPage(t)
	if !strings.Contains(page, ourText) {
		t.Error("the connect page of a failed login does not show the text the broker gave us")
	}
	for _, want := range []string{`value="smartid-qr"`, `value="mobile-id"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the connect page of a failed login does not offer the forms again (no %q)", want)
		}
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

// TestLoginJSScriptGuards checks the three guards of the progress script that
// keep a stale progress area from lying. There is no browser in these tests, so
// what is checked is that the script carries them.
func TestLoginJSScriptGuards(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))

	rec := fx.send(t, http.MethodGet, "/static/login.js", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /static/login.js: status %d, want 200", rec.Code)
	}
	script := body(t, rec)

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

func TestLoginJSIsServed(t *testing.T) {
	fx := newServicesFixture(t, healthService(tara.StateNotConnected))

	rec := fx.send(t, http.MethodGet, "/static/login.js", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /static/login.js: status %d, want 200", rec.Code)
	}
	if got := rec.Result().Header.Get("Content-Type"); !strings.Contains(got, "javascript") {
		t.Errorf("GET /static/login.js: Content-Type %q, want a javascript type", got)
	}
	script := body(t, rec)
	for _, want := range []string{"data-status-url", "1000", "control_code", "qr"} {
		if !strings.Contains(script, want) {
			t.Errorf("GET /static/login.js: the script does not mention %q", want)
		}
	}
}
