package tara

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return u
}

func TestCSRFExtraction(t *testing.T) {
	cases := map[string]string{
		`<form id="sidQrCodeForm" method="POST" action="/auth/sid/qr-code/init"><input type="hidden" name="_csrf" value="abc-123"/></form>`: "abc-123",
		`<meta name="_csrf" content="meta-456"/>`: "meta-456",
		`<input name="_csrf" value="input-789">`:  "input-789",
		`<p>no token here</p>`:                    "",
	}
	for body, want := range cases {
		if got := extractCSRF([]byte(body)); got != want {
			t.Errorf("extractCSRF(%q) = %q, want %q", body, got, want)
		}
	}
}

func TestLinkParam(t *testing.T) {
	link := "https://smart-id.com/device-link?deviceLinkType=Web2App&sessionToken=tok123&authCode=code456"
	if got := linkParam(link, "sessionToken"); got != "tok123" {
		t.Errorf("sessionToken = %q", got)
	}
	if got := linkParam(link, "authCode"); got != "code456" {
		t.Errorf("authCode = %q", got)
	}
	if got := linkParam("not a url", "x"); got != "" {
		t.Errorf("bad url should give empty, got %q", got)
	}
}

func TestDeviceLinkFromHTML(t *testing.T) {
	body := []byte(`<a href="https://smart-id.com/device-link?deviceLinkType=QR&sessionToken=abc">open</a>`)
	want := "https://smart-id.com/device-link?deviceLinkType=QR&sessionToken=abc"
	if got := deviceLinkFromHTML(body); got != want {
		t.Errorf("deviceLinkFromHTML = %q, want %q", got, want)
	}
	if got := deviceLinkFromHTML([]byte("<p>nothing</p>")); got != "" {
		t.Errorf("expected empty, got %q", got)
	}
}

func TestJarSnapshotLoad(t *testing.T) {
	jar := NewJar()
	u, _ := url.Parse("https://minu.terviseportaal.ee/toolaud/et/")
	jar.SetCookies(u, []*http.Cookie{{Name: "__Host-SESSION", Value: "v1", Path: "/", Secure: true}})
	got := jar.Cookies(u)
	if len(got) != 1 || got[0].Value != "v1" {
		t.Fatalf("cookies = %+v", got)
	}
	if got := jar.Cookies(mustURL(t, "https://other.example/")); len(got) != 0 {
		t.Errorf("cookie leaked to another host: %+v", got)
	}

	snap := jar.Snapshot()
	other := NewJar()
	other.Load(snap)
	if got := other.Cookies(u); len(got) != 1 || got[0].Value != "v1" {
		t.Errorf("round-trip lost the cookie: %+v", got)
	}
}

func TestSessionDescribe(t *testing.T) {
	s := &Session{Service: "health", Alive: true, SavedAt: time.Now(), Cookies: []Cookie{{Name: "a"}}}
	if got := s.Describe(); got == "" {
		t.Fatal("empty description")
	}
}

// A dead SPA session answers 401/403 in place, with no redirect to a login
// page. Liveness must not be decided on the redirect target alone: the health
// dashboard shell is served with 200 even when logged out.
func TestAliveFrom(t *testing.T) {
	cases := []struct {
		status   int
		finalURL string
		want     bool
	}{
		{200, "https://minu.terviseportaal.ee/api/auth/current-user", true},
		{401, "https://minu.terviseportaal.ee/sso/token-info", false},
		{403, "https://minu.terviseportaal.ee/api/auth/current-user", false},
		{200, "https://tara.ria.ee/auth/init?login_challenge=x", false},
		{200, "https://minu.terviseportaal.ee/sso/login?redirect_uri=x", false},
		{500, "https://minu.terviseportaal.ee/api/appointments", false},
	}
	for _, c := range cases {
		if got := aliveFrom(c.status, c.finalURL); got != c.want {
			t.Errorf("aliveFrom(%d, %q) = %t, want %t", c.status, c.finalURL, got, c.want)
		}
	}
}

func TestProbeReportsStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dead" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	c := NewClient("test-agent", nil)
	status, body, _, err := c.Probe(context.Background(), srv.URL+"/alive")
	if err != nil || status != 200 || string(body) != `{"ok":true}` {
		t.Fatalf("alive probe: status=%d body=%q err=%v", status, body, err)
	}
	status, _, _, err = c.Probe(context.Background(), srv.URL+"/dead")
	if err != nil || status != http.StatusForbidden {
		t.Fatalf("dead probe: status=%d err=%v", status, err)
	}
}
