package dashboard

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

func cardPINTestOffer() authn.Offer {
	return authn.Offer{
		Binding: "card", Provider: "direct",
		Method: authn.MethodIDCard, Input: authn.InputNone,
		Surface: authn.SurfaceNone, LocalCard: true,
	}
}

func newCardPINUIFixtureAt(t *testing.T, dir string) (*servicesFixture, *cardStatusBroker) {
	t.Helper()
	s, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.SetAdminHash(testAdminHash, testStart.Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash: %v", err)
	}
	base := taratest.NewFakeBroker(loginService(cardPINTestOffer()))
	broker := &cardStatusBroker{
		FakeBroker: base,
		status: tara.Status{
			Service: "health", Title: "Terviseportaal",
			State: tara.StateNotConnected, Reason: "expired",
			CardAvailable: true, CardOn: true,
			Offers: []authn.Offer{cardPINTestOffer()},
		},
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
		t.Fatalf("New: %v", err)
	}
	d.SetPasswordCheck(func(hash, password string) bool { return password == testPassword })
	fx := &servicesFixture{d: d, store: s, clock: clock, broker: base}
	fx.cookie = fx.login(t)
	return fx, broker
}

func newCardPINUIFixture(t *testing.T) (*servicesFixture, *cardStatusBroker) {
	t.Helper()
	return newCardPINUIFixtureAt(t, filepath.Join(t.TempDir(), "state"))
}

func seedUIPIN(t *testing.T, fx *servicesFixture, pin string) string {
	t.Helper()
	cipher, err := fx.d.localKeys.EncryptCardPIN([]byte(pin))
	if err != nil {
		t.Fatalf("EncryptCardPIN: %v", err)
	}
	if err := fx.store.SetCardPIN(cipher, testStart.Unix()); err != nil {
		t.Fatalf("SetCardPIN: %v", err)
	}
	return cipher
}

func TestCardPINPageAndLoginForm(t *testing.T) {
	const pin = "482913"
	fx, broker := newCardPINUIFixture(t)

	page := fx.getServicesPage(t)
	for _, want := range []string{
		"PIN stored: no",
		`action="/card/pin/replace"`,
		`action="/card/pin/delete"`,
		`name="card_pin"`,
		`autocomplete="off"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("services page with no PIN does not contain %q", want)
		}
	}
	if strings.Contains(page, pin) {
		t.Fatal("services page contains a PIN value")
	}

	loginPage := fx.loginPage(t)
	for _, want := range []string{
		"PIN stored: no",
		`name="card_pin"`,
		`autocomplete="off"`,
	} {
		if !strings.Contains(loginPage, want) {
			t.Errorf("connect page with no PIN does not contain %q", want)
		}
	}

	csrf := fx.csrfToken(t)
	rec := fx.send(t, http.MethodPost, "/services/health/login", url.Values{
		"csrf": {csrf}, "binding": {"card"}, "method": {string(tara.LoginIDCard)},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("ID card login without a PIN: status %d, want 400", rec.Code)
	}
	if len(broker.recordedBegins()) != 0 {
		t.Fatal("ID card login without a PIN started an attempt")
	}

	for _, bad := range []string{"12ab", "123", "1234567890123"} {
		rec = fx.send(t, http.MethodPost, "/services/health/login", url.Values{
			"csrf": {csrf}, "binding": {"card"}, "method": {string(tara.LoginIDCard)}, "card_pin": {bad},
		})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("ID card login with an invalid PIN: status %d, want 400", rec.Code)
		}
		if strings.Contains(body(t, rec), bad) {
			t.Fatal("the refusal echoed the submitted PIN")
		}
		if len(broker.recordedBegins()) != 0 {
			t.Fatal("an invalid PIN started a login attempt")
		}
	}

	rec = fx.send(t, http.MethodPost, "/services/health/login", url.Values{
		"csrf": {csrf}, "binding": {"card"}, "method": {string(tara.LoginIDCard)}, "card_pin": {pin},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("ID card login with a PIN: status %d, want 303", rec.Code)
	}
	if strings.Contains(body(t, rec), pin) {
		t.Fatal("the login answer echoed the PIN")
	}
	begins := broker.recordedBegins()
	if len(begins) != 1 || begins[0].CardPIN != pin {
		t.Fatal("the login did not pass the newly entered PIN for this attempt")
	}
	if _, present, err := fx.store.CardPIN(); err != nil || present {
		t.Fatalf("the dashboard stored the PIN before the login succeeded: present=%v err=%v", present, err)
	}

	// Replace also starts a login with the new PIN and stores nothing itself.
	rec = fx.send(t, http.MethodPost, "/card/pin/replace", url.Values{
		"csrf": {csrf}, "service": {"health"}, "card_pin": {pin},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("replace PIN route: status %d, want 303", rec.Code)
	}
	begins = broker.recordedBegins()
	if len(begins) != 2 || begins[1].CardPIN != pin {
		t.Fatal("replace PIN did not start a login with the new PIN")
	}
	if _, present, err := fx.store.CardPIN(); err != nil || present {
		t.Fatalf("replace PIN stored the PIN before a successful login: present=%v err=%v", present, err)
	}
}

func TestCardPINStoredUseDeleteAndSecurity(t *testing.T) {
	const pin = "482913"
	const newPIN = "135790"
	fx, broker := newCardPINUIFixture(t)
	seedUIPIN(t, fx, pin)

	page := fx.getServicesPage(t)
	loginPage := fx.loginPage(t)
	for name, text := range map[string]string{"services": page, "connect": loginPage} {
		for _, want := range []string{"PIN stored: yes", `action="/card/pin/delete"`} {
			if !strings.Contains(text, want) {
				t.Errorf("%s page with a stored PIN does not contain %q", name, want)
			}
		}
		if strings.Contains(text, pin) {
			t.Errorf("%s page contains the stored PIN value", name)
		}
	}
	if !strings.Contains(loginPage, "Replace PIN and log in") || !strings.Contains(loginPage, ">Logs in by ID card<") {
		t.Error("the connect page does not offer stored-PIN login and replacement")
	}

	csrf := fx.csrfToken(t)
	// Stored PIN login works without sending a PIN.
	rec := fx.send(t, http.MethodPost, "/services/health/login", url.Values{
		"csrf": {csrf}, "binding": {"card"}, "method": {string(tara.LoginIDCard)},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("stored-PIN ID card login: status %d, want 303", rec.Code)
	}
	begins := broker.recordedBegins()
	if len(begins) != 1 || begins[0].CardPIN != "" {
		t.Fatal("stored-PIN login sent a candidate PIN")
	}

	// A replacement candidate is passed only for this attempt.
	rec = fx.send(t, http.MethodPost, "/services/health/login", url.Values{
		"csrf": {csrf}, "binding": {"card"}, "method": {string(tara.LoginIDCard)}, "card_pin": {newPIN},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("replacement login: status %d, want 303", rec.Code)
	}
	begins = broker.recordedBegins()
	if len(begins) != 2 || begins[1].CardPIN != newPIN {
		t.Fatal("replacement login did not carry the new candidate PIN")
	}
	before, _, _ := fx.store.CardPIN()
	assertStoredPINValue(t, fx, pin)

	// Owner session and CSRF are required; errors never echo the PIN.
	rec = fx.send(t, http.MethodPost, "/card/pin/delete", url.Values{"csrf": {"forged"}})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("delete without a valid CSRF: status %d, want 403", rec.Code)
	}
	rec = fx.send(t, http.MethodPost, "/card/pin/replace", url.Values{
		"csrf": {"forged"}, "service": {"health"}, "card_pin": {newPIN},
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("replace without a valid CSRF: status %d, want 403", rec.Code)
	}
	rec = fx.send(t, http.MethodPost, "/services/health/login", url.Values{
		"csrf": {csrf}, "binding": {"card"}, "method": {string(tara.LoginIDCard)}, "card_pin": {"12ab"},
	})
	if rec.Code != http.StatusBadRequest || strings.Contains(body(t, rec), "12ab") {
		t.Fatal("an invalid replacement PIN was accepted or echoed")
	}

	rec = fx.send(t, http.MethodPost, "/card/pin/delete", url.Values{"csrf": {csrf}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("delete stored PIN: status %d, want 303", rec.Code)
	}
	if _, present, err := fx.store.CardPIN(); err != nil || present {
		t.Fatalf("delete left the PIN row: present=%v err=%v", present, err)
	}
	if after := fx.getServicesPage(t); !strings.Contains(after, "PIN stored: no") {
		t.Error("the services page still shows a stored PIN after delete")
	}
	_ = before
}

func assertStoredPINValue(t *testing.T, fx *servicesFixture, want string) {
	t.Helper()
	cipher, present, err := fx.store.CardPIN()
	if err != nil || !present {
		t.Fatalf("stored PIN present=%v err=%v", present, err)
	}
	plain, err := fx.d.localKeys.DecryptCardPIN(cipher)
	if err != nil || string(plain) != want {
		t.Fatalf("stored PIN does not decrypt to the unchanged stored PIN: %v", err)
	}
}

func TestCardPINUnreadableRowAndOldFileOnPages(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	fx, broker := newCardPINUIFixtureAt(t, dir)
	damaged := "tbenc:v1:AAAA"
	if err := fx.store.SetCardPIN(damaged, testStart.Unix()); err != nil {
		t.Fatalf("SetCardPIN damaged: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "card.pin"), []byte("1111"), 0o600); err != nil {
		t.Fatalf("writing old card.pin: %v", err)
	}
	page := fx.getServicesPage(t)
	loginPage := fx.loginPage(t)
	for name, text := range map[string]string{"services": page, "connect": loginPage} {
		for _, want := range []string{
			"PIN stored: yes",
			"The stored PIN1 cannot be read",
			"old card.pin file is not read",
			"the old file can be deleted",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s page does not contain %q", name, want)
			}
		}
		if strings.Contains(text, "1111") || strings.Contains(text, damaged) {
			t.Errorf("%s page shows the old file content or ciphertext", name)
		}
		if !strings.Contains(text, `name="card_pin"`) || !strings.Contains(text, `autocomplete="off"`) {
			t.Errorf("%s page does not ask for a replacement PIN with autocomplete off", name)
		}
	}

	csrf := fx.csrfToken(t)
	rec := fx.send(t, http.MethodPost, "/services/health/login", url.Values{
		"csrf": {csrf}, "binding": {"card"}, "method": {string(tara.LoginIDCard)},
	})
	if rec.Code != http.StatusBadRequest || len(broker.recordedBegins()) != 0 {
		t.Fatal("an unreadable stored PIN started a login without a new PIN")
	}

	// The row of another key is also unreadable and asks for a new PIN.
	fx2, _ := newCardPINUIFixture(t)
	seedUIPIN(t, fx2, "482913")
	if err := fx2.d.localKeys.CreateNewKey(testPassword); err != nil {
		t.Fatalf("CreateNewKey: %v", err)
	}
	if page := fx2.loginPage(t); !strings.Contains(page, "The stored PIN1 cannot be read") {
		t.Error("a row of another key is not shown as unreadable")
	}
}

func TestCardPINDeleteNeedsOwnerSession(t *testing.T) {
	fx, _ := newCardPINUIFixture(t)
	seedUIPIN(t, fx, "482913")
	rec := fx.send(t, http.MethodPost, "/card/pin/delete", url.Values{"csrf": {fx.csrfToken(t)}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("delete with session: status %d, want 303", rec.Code)
	}
	// Without the session cookie the route redirects to login and deletes nothing.
	seedUIPIN(t, fx, "482913")
	noSess := &servicesFixture{d: fx.d, store: fx.store, clock: fx.clock, broker: fx.broker, cookie: ""}
	rec = noSess.send(t, http.MethodPost, "/card/pin/delete", url.Values{"csrf": {"x"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("delete without a session: status %d location %q, want login redirect", rec.Code, rec.Header().Get("Location"))
	}
	if _, present, _ := fx.store.CardPIN(); !present {
		t.Fatal("delete without a session removed the PIN row")
	}
}

type multiCardPINBroker struct {
	*taratest.FakeBroker
	mu       sync.Mutex
	statuses []tara.Status
	begins   []tara.LoginOptions
}

func (b *multiCardPINBroker) Status(service string) (tara.Status, error) {
	for _, st := range b.statuses {
		if st.Service == service {
			return st, nil
		}
	}
	return b.FakeBroker.Status(service)
}

func (b *multiCardPINBroker) Statuses() []tara.Status {
	return append([]tara.Status(nil), b.statuses...)
}

func (b *multiCardPINBroker) BeginLogin(service string, opt tara.LoginOptions) (string, error) {
	b.mu.Lock()
	b.begins = append(b.begins, opt)
	b.mu.Unlock()
	return "card-pin-attempt", nil
}

func (b *multiCardPINBroker) recorded() []tara.LoginOptions {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]tara.LoginOptions(nil), b.begins...)
}

func newCardPINMultiFixture(t *testing.T, statuses []tara.Status) (*servicesFixture, *multiCardPINBroker) {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.SetAdminHash(testAdminHash, testStart.Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash: %v", err)
	}
	fakes := make([]taratest.FakeService, 0, len(statuses))
	for _, st := range statuses {
		fakes = append(fakes, taratest.FakeService{Name: st.Service, Title: st.Title, State: st.State})
	}
	base := taratest.NewFakeBroker(fakes...)
	broker := &multiCardPINBroker{FakeBroker: base, statuses: statuses}
	clock := fakeportal.NewFakeClock(testStart)
	d, err := New(Options{
		Broker:             broker,
		Store:              s,
		Clock:              clock,
		Hosts:              []string{testHost},
		PasswordIterations: testPasswordIterations,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	d.SetPasswordCheck(func(hash, password string) bool { return password == testPassword })
	fx := &servicesFixture{d: d, store: s, clock: clock, broker: base}
	fx.cookie = fx.login(t)
	return fx, broker
}

func TestCardPINReplaceOnlyWaitingPortals(t *testing.T) {
	const pin = "482913"
	const newPIN = "246810"
	cardOffer := authn.Offer{
		Binding: "card", Provider: "direct", Method: authn.MethodIDCard,
		Input: authn.InputNone, Surface: authn.SurfaceNone, LocalCard: true,
	}

	t.Run("connected-only portal is not offered", func(t *testing.T) {
		fx, broker := newCardPINMultiFixture(t, []tara.Status{{
			Service: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Offers: []authn.Offer{cardOffer},
		}})
		seedUIPIN(t, fx, pin)
		page := fx.getServicesPage(t)
		if strings.Contains(page, `action="/card/pin/replace"`) {
			t.Error("the services page offers a replace form with only a connected portal")
		}
		if !strings.Contains(page, "No portal is waiting for a login now") ||
			!strings.Contains(page, "Replacing the PIN starts a new ID card login") {
			t.Error("the services page does not explain how to replace the PIN when no portal is waiting")
		}
		csrf := fx.csrfToken(t)
		rec := fx.send(t, http.MethodPost, "/card/pin/replace", url.Values{
			"csrf": {csrf}, "service": {"health"}, "card_pin": {newPIN},
		})
		if rec.Code != http.StatusConflict {
			t.Fatalf("replace via a connected portal: status %d, want 409", rec.Code)
		}
		if calls := broker.recorded(); len(calls) != 0 {
			t.Fatalf("replace via a connected portal started %d login attempt(s), want 0", len(calls))
		}
		assertStoredPINValue(t, fx, pin)
	})

	t.Run("mixed list offers only the waiting portal", func(t *testing.T) {
		fx, broker := newCardPINMultiFixture(t, []tara.Status{
			{
				Service: "health", Title: "Terviseportaal", State: tara.StateNotConnected,
				Offers: []authn.Offer{cardOffer},
			},
			{
				Service: "fines", Title: "Traffic fines", State: tara.StateConnected,
				Offers: []authn.Offer{cardOffer},
			},
		})
		seedUIPIN(t, fx, pin)
		page := fx.getServicesPage(t)
		if !strings.Contains(page, `action="/card/pin/replace"`) ||
			!strings.Contains(page, `<option value="health">health</option>`) {
			t.Error("the services page does not offer the waiting portal for PIN replacement")
		}
		if strings.Contains(page, `<option value="fines">`) {
			t.Error("the services page offers a connected portal for PIN replacement")
		}
		if !strings.Contains(page, "Replacing the PIN starts a new ID card login on the selected portal.") {
			t.Error("the services page does not explain that replacement starts a login")
		}
		csrf := fx.csrfToken(t)
		rec := fx.send(t, http.MethodPost, "/card/pin/replace", url.Values{
			"csrf": {csrf}, "service": {"fines"}, "card_pin": {newPIN},
		})
		if rec.Code != http.StatusConflict {
			t.Fatalf("replace named a connected portal: status %d, want 409", rec.Code)
		}
		if calls := broker.recorded(); len(calls) != 0 {
			t.Fatal("replace named a connected portal and still started a login")
		}
		rec = fx.send(t, http.MethodPost, "/card/pin/replace", url.Values{
			"csrf": {csrf}, "service": {"health"}, "card_pin": {newPIN},
		})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("replace via the waiting portal: status %d, want 303", rec.Code)
		}
		calls := broker.recorded()
		want := tara.LoginOptions{Binding: "card", Method: tara.LoginIDCard, CardPIN: newPIN}
		if len(calls) != 1 || calls[0] != want {
			t.Fatal("replace via the waiting portal did not start the expected card login")
		}
		assertStoredPINValue(t, fx, pin)
	})
}
