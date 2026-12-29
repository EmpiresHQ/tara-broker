package daemon

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// TestConfiguredBase proves the one-time viewer origin comes from the first
// configured dashboard Host or the actual dashboard listener, retains its
// port and IPv6 brackets, rejects path/userinfo/fragment and unapproved host
// forms, and is never taken from an inbound Host or forwarding header.
func TestConfiguredBase(t *testing.T) {
	t.Run("actual listener and configured hosts", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal("listening on a loopback address failed")
		}
		defer ln.Close()
		actual := "http://" + ln.Addr().String()

		got, err := dashboardLiveBase(nil, ln)
		if err != nil {
			t.Fatalf("dashboardLiveBase for the actual listener returned an error: %v", err)
		}
		if got != actual {
			t.Errorf("dashboardLiveBase for the actual listener = %q, want its actual port origin %q", got, actual)
		}

		got, err = dashboardLiveBase([]string{"box.tailnet.ts.net:8788", "other.tailnet.ts.net:9999"}, ln)
		if err != nil {
			t.Fatalf("dashboardLiveBase for the first configured host returned an error: %v", err)
		}
		if got != "http://box.tailnet.ts.net:8788" {
			t.Errorf("dashboardLiveBase for the first configured host = %q, want the first host and its port", got)
		}

		got, err = dashboardLiveBase([]string{"[fd7a:115c:a1e0::1]:8788"}, ln)
		if err != nil {
			t.Fatalf("dashboardLiveBase for a bracketed IPv6 host returned an error: %v", err)
		}
		if got != "http://[fd7a:115c:a1e0::1]:8788" {
			t.Errorf("dashboardLiveBase for a bracketed IPv6 host = %q, want the brackets and port retained", got)
		}

		ln6, err := net.Listen("tcp6", "[::1]:0")
		if err != nil {
			t.Skip("IPv6 loopback is unavailable")
		}
		defer ln6.Close()
		want6 := "http://" + ln6.Addr().String()
		if !strings.HasPrefix(want6, "http://[::1]:") {
			t.Fatalf("the IPv6 listener bound an unexpected address form %q", want6)
		}
		got, err = dashboardLiveBase(nil, ln6)
		if err != nil {
			t.Fatalf("dashboardLiveBase for the IPv6 listener returned an error: %v", err)
		}
		if got != want6 {
			t.Errorf("dashboardLiveBase for the IPv6 listener = %q, want its bracketed address and port %q", got, want6)
		}

		got, err = dashboardLiveBase(nil, nil)
		if err == nil || got != "" {
			t.Errorf("dashboardLiveBase accepted a nil listener and returned %q", got)
		}
	})

	t.Run("hostile configured hosts are rejected", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal("listening on a loopback address failed")
		}
		defer ln.Close()
		cases := []struct {
			name string
			host string
		}{
			{"empty", ""},
			{"missing port", "box.tailnet.ts.net"},
			{"path", "box.tailnet.ts.net:8788/path"},
			{"query", "box.tailnet.ts.net:8788?x=1"},
			{"fragment", "box.tailnet.ts.net:8788#fragment"},
			{"userinfo", "user@box.tailnet.ts.net:8788"},
			{"http scheme", "http://box.tailnet.ts.net:8788"},
			{"https scheme", "https://box.tailnet.ts.net:8788"},
			{"zero port", "box.tailnet.ts.net:0"},
			{"large port", "box.tailnet.ts.net:99999"},
			{"non-numeric port", "box.tailnet.ts.net:notaport"},
			{"unbracketed IPv6", "::1:8788"},
			{"missing colon between bracket and port", "[::1]8788"},
			{"empty IPv6 literal", "[]:8788"},
			{"IPv6 zone", "[fe80::1%eth0]:8788"},
			{"wildcard label", "*.tailnet.ts.net:8788"},
			{"empty label", "box..tailnet.ts.net:8788"},
			{"leading hyphen", "-box.tailnet.ts.net:8788"},
			{"trailing space", "box.tailnet.ts.net:8788 "},
			{"private LAN IP", "192.168.1.5:8788"},
			{"public IP", "8.8.8.8:8788"},
			{"hex IPv4 spelling", "0x08080808:8788"},
			{"leading-zero decimal IPv4 spelling", "8.8.8.010:8788"},
			{"short IPv4 spelling", "127.1:8788"},
			{"octal IPv4 spelling", "0177.0.0.1:8788"},
			{"mixed hex IPv4 spelling", "0x7f.0.0.1:8788"},
			{"bare hex 0x IPv4 label", "8.8.0x.8:8788"},
			{"bare hex 0X IPv4 label", "192.168.0X.1:8788"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, err := dashboardLiveBase([]string{tc.host}, ln)
				if err == nil {
					t.Errorf("dashboardLiveBase accepted the %s configured host", tc.name)
				}
				if got != "" {
					t.Errorf("dashboardLiveBase returned %q for the %s configured host, want no base", got, tc.name)
				}
			})
		}
	})

	t.Run("hostile configured host stops the daemon", func(t *testing.T) {
		p := newFakePortalForT3H(t)
		dir, _, _ := t3hSeedState(t, p, e2eService, false)
		cfg := testConfig(dir)
		cfg.ExtraHosts = []string{"user@evil.test:8788"}
		logs := &ctlLogCapture{}
		h := startRun(t, cfg, t3hDeps(p, t3hHealth(p), logs, nil))
		select {
		case <-h.ready:
			_ = h.stop(t)
			t.Fatal("the daemon started with a hostile configured dashboard host")
		case err := <-h.done:
			h.finished = true
			if err == nil {
				t.Fatal("the daemon stopped without an error for a hostile configured dashboard host")
			}
		case <-time.After(fakeportal.WaitLimit):
			_ = h.stop(t)
			t.Fatal("the daemon neither failed nor reported ready with a hostile configured dashboard host")
		}
		h.requireNeverReady(t)
		st, err := store.Open(dir)
		if err != nil {
			t.Fatalf("the failed start left the store locked: %v", err)
		}
		if err := st.Close(); err != nil {
			t.Errorf("closing the reopened store: %v", err)
		}
	})

	t.Run("configured host ignores forwarded headers", func(t *testing.T) {
		p := newFakePortalForT3H(t)
		dir, token, _ := t3hSeedState(t, p, e2eService, false)
		cfg := testConfig(dir)
		cfg.ExtraHosts = []string{"box.tailnet.ts.net:8788"}
		logs := &ctlLogCapture{}
		h, info, _ := t3hStart(t, cfg, p, t3hHealth(p), logs)

		sess := t3hConnectMCPForwarded(t, info.MCPURL, token)
		ans := t3hCallLogin(t, sess, map[string]any{
			"service": e2eService,
			"method":  string(tara.LoginSmartIDQR),
			"binding": "govsso",
		})
		if !strings.HasPrefix(ans.URL, "http://box.tailnet.ts.net:8788/live/") {
			t.Error("the issued viewer URL did not use the first configured dashboard host and port")
		}
		if strings.Contains(ans.URL, "evil.test") || strings.HasPrefix(ans.URL, "https://") {
			t.Error("the issued viewer URL followed a forwarded header or invented TLS")
		}

		req, err := http.NewRequest(http.MethodPost, info.MCPURL, strings.NewReader(`{}`))
		if err != nil {
			t.Fatal("building the hostile Host request failed")
		}
		req.Host = "evil.test"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal("the hostile Host request failed")
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("POST /mcp with a hostile Host = %d, want 403", resp.StatusCode)
		}

		if err := h.stop(t); err != nil {
			t.Errorf("the daemon stopped with error %v, want nil", err)
		}
	})

	t.Run("expanded IPv6 configured host redeems its ticket", func(t *testing.T) {
		p := newFakePortalForT3H(t)
		dir, token, _ := t3hSeedState(t, p, e2eService, false)
		cfg := testConfig(dir)
		cfg.ExtraHosts = []string{"[0:0:0:0:0:0:0:1]:8788"}
		logs := &ctlLogCapture{}
		h, info, _ := t3hStart(t, cfg, p, t3hHealth(p), logs)

		sess := connectMCP(t, info.MCPURL, token)
		ans := t3hCallLogin(t, sess, map[string]any{
			"service": e2eService,
			"method":  string(tara.LoginSmartIDQR),
			"binding": "govsso",
		})
		if !strings.HasPrefix(ans.URL, "http://[::1]:8788/live/") {
			t.Error("the issued viewer URL did not use the canonical expanded IPv6 authority")
		}
		dashURL, err := url.Parse(info.DashboardURL)
		if err != nil || dashURL == nil || dashURL.Host == "" {
			t.Fatal("the daemon reported an unparseable dashboard URL")
		}
		live := t3hOpenLiveAt(t, ans.URL, dashURL.Host)
		if _, code := live.readStatus(t); code != http.StatusOK {
			t.Errorf("GET the live status through the canonical IPv6 authority = %d, want 200", code)
		}
		if err := h.stop(t); err != nil {
			t.Errorf("the daemon stopped with error %v, want nil", err)
		}
	})
}
