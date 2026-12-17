package dashboard

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// TestCompareLeadingZero covers E19-T6: the four-digit comparison code is text
// everywhere, so a leading zero survives the page and the status JSON.
func TestCompareLeadingZero(t *testing.T) {
	for _, tc := range []struct {
		name   string
		method tara.LoginMethod
		code   string
	}{
		{"mobile-id", tara.LoginMobileID, "0123"},
		{"classic", tara.LoginSmartIDCode, "0007"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newServicesFixture(t, loginService())
			fx.broker.SetLogin("health", tara.LoginView{
				AttemptID:   "attempt-1",
				Method:      tc.method,
				State:       "pending",
				ControlCode: tc.code,
			})

			st, raw := fx.loginStatusFor(t, "attempt-1")
			if st.AttemptID != "attempt-1" {
				t.Error("the status does not carry the exact attempt id")
			}
			if st.ControlCode != tc.code {
				t.Error("the status changed the comparison code")
			}
			if !strings.Contains(raw, `"control_code":"`+tc.code+`"`) {
				t.Error("the status JSON does not keep the comparison code's leading zero")
			}

			page := fx.loginPage(t)
			if !strings.Contains(page, `<span class="code">`+tc.code+`</span>`) {
				t.Error("the progress page does not keep the comparison code's leading zero")
			}
		})
	}
}

// TestLoginNoContactEcho covers E19-T6: saved contact values are used by the
// broker's stored push and never appear in the page, the status, a refusal or
// the audit.
func TestLoginNoContactEcho(t *testing.T) {
	base := taratest.NewFakeBroker(loginService())
	broker := &pushBroker{FakeBroker: base}
	fx := newServicesFixtureOver(t, broker, base)
	saveLoginContact(t, fx, testIDCode, testPhone)
	broker.store = fx.store

	// The page offers the push without echoing or rendering the saved values.
	page := fx.loginPage(t)
	if strings.Contains(page, testPhone) || strings.Contains(page, testIDCode) {
		t.Error("the connect page echoes a saved contact value")
	}
	for _, field := range []string{`name="phone"`, `name="id_code"`} {
		if strings.Contains(page, field) {
			t.Errorf("the connect page renders the removed field %q", field)
		}
	}

	// The dashboard sends only the selector; the saved contact stays in the
	// store and the broker resolves it.
	csrf := fx.csrfToken(t)
	rec := fx.send(t, http.MethodPost, "/services/health/login", url.Values{
		"csrf":    {csrf},
		"binding": {"govsso"},
		"method":  {string(tara.LoginMobileID)},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST the Mobile-ID push: status %d, want 303", rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/services/health/login" {
		t.Errorf("POST the Mobile-ID push: Location %q, want /services/health/login", loc)
	}
	if raw := body(t, rec); strings.Contains(raw, testPhone) || strings.Contains(raw, testIDCode) {
		t.Error("the push response carries a saved contact value")
	}
	if len(broker.selectors) != 1 {
		t.Fatalf("the broker recorded %d BeginLogin calls, want 1", len(broker.selectors))
	}
	if got := broker.selectors[0]; got.Phone != "" || got.IDCode != "" {
		t.Error("the dashboard sent a saved contact value with the selector")
	}
	attemptID := base.Login("health").AttemptID
	if attemptID == "" {
		t.Fatal("the push did not create an attempt")
	}
	base.SetLogin("health", tara.LoginView{
		AttemptID:   attemptID,
		Method:      tara.LoginMobileID,
		State:       "pending",
		ControlCode: "0420",
	})

	// Neither the page nor the status carries the saved contact.
	page = fx.loginPage(t)
	if strings.Contains(page, testPhone) || strings.Contains(page, testIDCode) {
		t.Error("the progress page echoes a saved contact value")
	}
	_, rawStatus := fx.loginStatusFor(t, attemptID)
	if strings.Contains(rawStatus, testPhone) || strings.Contains(rawStatus, testIDCode) {
		t.Error("the status JSON echoes a saved contact value")
	}
	if strings.Contains(rawStatus, "0420") == false {
		t.Error("the status JSON does not carry the comparison code")
	}

	// The removed raw fields are refused, echoed nowhere and never reach the
	// broker, even on a method that needs no contact.
	rec = fx.send(t, http.MethodPost, "/services/health/login", url.Values{
		"csrf":    {csrf},
		"method":  {string(tara.LoginSmartIDQR)},
		"phone":   {testPhone},
		"id_code": {testIDCode},
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("POST with the removed contact fields: status %d, want 400", rec.Code)
	}
	if raw := body(t, rec); strings.Contains(raw, testPhone) || strings.Contains(raw, testIDCode) {
		t.Error("the refusal echoes a contact value")
	}
	if len(broker.selectors) != 1 {
		t.Error("a POST with contact fields reached the broker")
	}

	// The audit carries none of the values either.
	for _, row := range auditRows(t, fx.store) {
		for _, col := range []string{
			row.Kind, row.Agent, row.Service, row.Tool,
			row.RequestedActor, row.VerifiedActor, row.Outcome,
		} {
			if strings.Contains(col, testPhone) || strings.Contains(col, testIDCode) {
				t.Error("an audit column carries a saved contact value")
			}
		}
	}
}
