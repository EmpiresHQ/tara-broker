package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/tara"
)

func TestQuickQRVisibility(t *testing.T) {
	qr := loginOffers()[0]
	png, malformed := qr, qr
	png.Surface = authn.SurfaceQRPNG
	malformed.Input = authn.InputPersonalCode
	for _, tc := range []struct {
		name  string
		state tara.State
		offer authn.Offer
		want  bool
	}{
		{"link", tara.StateNotConnected, qr, true},
		{"png", tara.StateNotConnected, png, true},
		{"code only", tara.StateNotConnected, loginOffers()[1], false},
		{"requires input", tara.StateNotConnected, malformed, false},
		{"disabled", tara.StateDisabled, qr, false},
		{"logging in", tara.StateLoggingIn, qr, false},
		{"connected", tara.StateConnected, qr, false},
		{"expired", tara.StateConnected, qr, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newServicesFixture(t, loginService(tc.offer))
			fx.setHealthStatus(tc.state, func(st *tara.Status) {
				st.Offers = []authn.Offer{tc.offer}
				if tc.name == "connected" {
					st.ExpiresAt = testStart.Add(time.Hour)
				}
			})
			page := fx.getServicesPage(t)
			if strings.Contains(page, `class="quick-qr"`) != tc.want ||
				strings.Contains(page, `class="qr-dialog"`) != tc.want {
				t.Error("unexpected QR shortcut visibility")
			}
			if fx.called("BeginLogin", "health") != 0 {
				t.Error("loading Services started a login")
			}
		})
	}
}

func TestQuickQRStartsFirstBinding(t *testing.T) {
	first, second := loginOffers()[0], loginOffers()[0]
	first.Binding, second.Binding = "smit", "govsso"
	first.Surface = authn.SurfaceQRPNG
	fx := newServicesFixture(t, loginService(loginOffers()[1], first, second))
	seedContactLogin(t, fx.store, contactSeed{Service: "one", Code: contactOwnerCodeA}, testStart.Unix())
	seedContactLogin(t, fx.store, contactSeed{Service: "two", Code: contactOwnerCodeB}, testStart.Unix())
	page := fx.getServicesPage(t)
	_, rest, found := strings.Cut(page, `<form class="quick-qr" method="post" action="/services/health/login"`)
	if !found || !strings.Contains(page, `class="connect" href="/services/health/login"`) {
		t.Fatal("expected the QR form next to Connect")
	}
	form, _, _ := strings.Cut(rest, "</form>")
	values := url.Values{}
	for _, key := range []string{"csrf", "method", "binding"} {
		values.Set(key, inputValue(t, form, key))
	}
	req := httptest.NewRequest(http.MethodPost, "/services/health/login", strings.NewReader(values.Encode()))
	req.Host = testHost
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://"+testHost)
	req.Header.Set("Accept", "application/json")
	req.AddCookie(&http.Cookie{Name: adminCookieName, Value: fx.cookie})
	rec := httptest.NewRecorder()
	fx.d.Handler().ServeHTTP(rec, req)
	var start struct {
		AttemptID string `json:"attempt_id"`
		StatusURL string `json:"status_url"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &start) != nil {
		t.Fatal("shortcut did not return a login attempt")
	}
	if fx.called("BeginLogin", "health") != 1 {
		t.Fatal("expected exactly one login")
	}
	view := fx.broker.Login("health")
	if view.Method != tara.LoginSmartIDQR || view.Source != tara.Owner || view.Binding != first.Binding {
		t.Error("shortcut did not start owner QR using the first QR binding")
	}
	if start.AttemptID == "" || start.AttemptID != view.AttemptID || start.StatusURL != loginStatusPath("health", view.AttemptID) {
		t.Fatal("shortcut polling is not scoped to the started attempt")
	}
}

// Run with TARA_TEST_BROWSER=1 and Playwright's Chromium installed for Node.
// The browser talks only to the loopback dashboard over a synthetic broker.
func TestQuickQRDialogSuccess(t *testing.T) {
	if os.Getenv("TARA_TEST_BROWSER") != "1" {
		t.Skip("set TARA_TEST_BROWSER=1 for the Chromium check")
	}
	fx := newLoginLifetimeFixture(t)
	handler := fx.d.Handler()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/services/health/login/status" {
			v := fx.broker.Login("health")
			switch {
			case fx.called("BeginLogin", "health") == 1:
				fx.broker.FailLogin("health", "Test failure")
			case v.DeviceLink == "":
				v.DeviceLink = "synthetic first frame"
				fx.broker.SetLogin("health", v)
			case v.DeviceLink == "synthetic first frame":
				v.DeviceLink = "synthetic next frame"
				fx.broker.SetLogin("health", v)
			default:
				fx.broker.FinishLogin("health", tara.Actor{ID: "owner", Name: "Test Owner"})
				st, _ := fx.broker.Status("health")
				st.ExpiresAt = testStart.Add(time.Hour)
				fx.broker.SetStatus(st)
			}
		}
		r.AddCookie(&http.Cookie{Name: adminCookieName, Value: fx.cookie})
		handler.ServeHTTP(w, r)
	}))
	fx.d.hosts = []string{server.Listener.Addr().String()}
	server.Start()
	defer server.Close()
	const script = `
		const { chromium } = require("playwright");
		(async () => {
			const browser = await chromium.launch();
			try {
				const page = await browser.newPage();
				page.setDefaultTimeout(5000);
				await page.goto(process.argv[1]);
				await page.click(".quick-qr button");
				await page.waitForSelector('dialog[open] [role=alert]:text("Login failed.")');
				await page.click(".qr-retry button");
				await page.waitForSelector("dialog[open] img.qr[src]");
				await page.locator("dialog img").evaluate(image => new Promise(resolve => {
					const first = image.src;
					image.onload = () => { if (image.src !== first) resolve(); };
				}));
				await page.evaluate(() => {
					window.addEventListener("pagehide", () => {
						sessionStorage.closed = !document.querySelector("dialog").open;
					});
				});
				await page.waitForSelector('.service[data-state="connected"]');
				if (!await page.evaluate(() => sessionStorage.closed === "true" && !document.querySelector("dialog[open]"))) {
					process.exitCode = 1;
				}
			} finally {
				await browser.close();
			}
		})().catch(() => { process.exitCode = 1; });`
	if err := exec.CommandContext(t.Context(), "node", "-e", script, server.URL).Run(); err != nil {
		t.Fatal("browser did not show the QR, close the dialog and refresh the connected card")
	}
}

// TestQuickCodeVisibility checks that a service whose only quick offer is a
// stored Smart-ID push gets the comparison-code button, and that a QR offer
// takes precedence over it.
func TestQuickCodeVisibility(t *testing.T) {
	code := loginOffers()[1]
	for _, tc := range []struct {
		name   string
		state  tara.State
		offers []authn.Offer
		want   bool
	}{
		{"stored push", tara.StateNotConnected, []authn.Offer{code}, true},
		{"qr wins", tara.StateNotConnected, []authn.Offer{loginOffers()[0], code}, false},
		{"mobile-id only", tara.StateNotConnected, []authn.Offer{loginOffers()[2]}, false},
		{"connected", tara.StateConnected, []authn.Offer{code}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newServicesFixture(t, loginService(tc.offers...))
			fx.setHealthStatus(tc.state, func(st *tara.Status) {
				st.Offers = tc.offers
				if tc.state == tara.StateConnected {
					st.ExpiresAt = testStart.Add(time.Hour)
				}
			})
			page := fx.getServicesPage(t)
			if strings.Contains(page, `class="quick-code"`) != tc.want ||
				strings.Contains(page, `/static/quick-code.js`) != tc.want {
				t.Error("unexpected push code shortcut visibility")
			}
			if fx.called("BeginLogin", "health") != 0 {
				t.Error("loading Services started a login")
			}
		})
	}
}
