package tara

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// runtimeBaseTime is the instant the attempt-runtime tests start their fake
// clock on.
var runtimeBaseTime = time.Date(2026, 2, 2, 9, 0, 0, 0, time.UTC)

// runtimeHop is one request as it reached a scripted attempt transport.
type runtimeHop struct {
	method string
	url    string
}

// scriptedTransport answers the attempt runtime's requests from handle and
// records every request that reached it.
type scriptedTransport struct {
	mu     sync.Mutex
	hops   []runtimeHop
	handle func(*http.Request) (*http.Response, error)
}

func (s *scriptedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	s.hops = append(s.hops, runtimeHop{method: r.Method, url: r.URL.String()})
	handle := s.handle
	s.mu.Unlock()
	if handle == nil {
		return nil, errors.New("scriptedTransport: unexpected request")
	}
	return handle(r)
}

func (s *scriptedTransport) recorded() []runtimeHop {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]runtimeHop(nil), s.hops...)
}

// racingClock moves the fake clock forward once, inside the first After call,
// to simulate a clock advance that slips between a Now read and registering the
// wait. registered is closed once the first timer is registered.
type racingClock struct {
	*fakeportal.FakeClock
	mu         sync.Mutex
	step       time.Duration
	registered chan struct{}
	signalled  bool
}

func newRacingClock(step time.Duration) *racingClock {
	return &racingClock{
		FakeClock:  fakeportal.NewFakeClock(runtimeBaseTime),
		step:       step,
		registered: make(chan struct{}),
	}
}

func (c *racingClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	if c.step > 0 {
		step := c.step
		c.step = 0
		c.FakeClock.Advance(step)
	}
	c.mu.Unlock()
	ch := c.FakeClock.After(d)
	c.mu.Lock()
	if !c.signalled {
		c.signalled = true
		close(c.registered)
	}
	c.mu.Unlock()
	return ch
}

// runtimeReply builds one scripted HTTP answer.
func runtimeReply(status int, contentType string, body []byte, header http.Header) *http.Response {
	h := http.Header{}
	for name, values := range header {
		h[name] = append([]string(nil), values...)
	}
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	return &http.Response{
		StatusCode:    status,
		Header:        h,
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

// gzipped returns raw compressed with gzip, so that a test can hand the
// runtime an answer that still needs decompressing.
func gzipped(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

// newRuntimeForTest builds an attempt runtime on the fake clock with the given
// transport and declarations. The runtime is closed when the test ends.
func newRuntimeForTest(t *testing.T, clock Clock, transport http.RoundTripper,
	routes []authn.Route, rules []authn.OriginRule, frameRoutes ...string) *loginRuntime {
	t.Helper()
	rt, err := newLoginRuntime(context.Background(), loginRuntimeConfig{
		Clock:          clock,
		Jar:            NewJar(clock.Now, false),
		Transport:      transport,
		PortalOrigin:   "https://portal.test",
		Routes:         routes,
		ProviderRoutes: rules,
		FrameRoutes:    frameRoutes,
	})
	if err != nil {
		t.Fatalf("newLoginRuntime returned an error: %v", err)
	}
	if rt == nil {
		t.Fatalf("newLoginRuntime returned no runtime")
	}
	t.Cleanup(rt.Close)
	return rt
}

// newRuntimeForLanding builds an attempt runtime that allows the measured
// fines/SMIT http landing redirect back to the portal root.
func newRuntimeForLanding(t *testing.T, clock Clock, transport http.RoundTripper, rules []authn.OriginRule) *loginRuntime {
	t.Helper()
	rt, err := newLoginRuntime(context.Background(), loginRuntimeConfig{
		Clock:            clock,
		Jar:              NewJar(clock.Now, false),
		Transport:        transport,
		PortalOrigin:     "https://portal.test",
		ProviderRoutes:   rules,
		AllowHTTPLanding: true,
	})
	if err != nil {
		t.Fatalf("newLoginRuntime returned an error: %v", err)
	}
	if rt == nil {
		t.Fatalf("newLoginRuntime returned no runtime")
	}
	t.Cleanup(rt.Close)
	return rt
}

// taraRule builds one provider origin rule on the test issuer host.
func taraRule(routes ...authn.Route) []authn.OriginRule {
	return []authn.OriginRule{{Origin: "https://tara.test", Routes: routes, AllowRedirectGET: true}}
}

// TestLoginBodyLimit checks that the attempt transport bounds what a portal or
// issuer answer may decode to: compressed answers are bounded after
// decompression, error answers are bounded and never echoed, ordinary
// authentication replies keep the 64 KiB limit regardless of their content
// type, frame replies keep 256 KiB, and other image types are refused.
func TestLoginBodyLimit(t *testing.T) {
	t.Run("decompression", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		// The page chain is an HTML operation, so a page above 64 KiB but
		// under the 1 MiB HTML limit is still accepted after decompression.
		under := append([]byte("<html>"), bytes.Repeat([]byte("a"), 200<<10)...)
		under = append(under, []byte("</html>")...)
		over := bytes.Repeat([]byte("a"), loginHTMLBodyLimit+1)
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/auth/ok":
				return runtimeReply(http.StatusOK, "text/html", gzipped(t, under),
					http.Header{"Content-Encoding": []string{"gzip"}}), nil
			case "/auth/over":
				return runtimeReply(http.StatusOK, "text/html", gzipped(t, over),
					http.Header{"Content-Encoding": []string{"gzip"}}), nil
			default:
				return nil, errors.New("scriptedTransport: unexpected path")
			}
		}}
		rt := newRuntimeForTest(t, clock, tr, nil, taraRule())
		if err := rt.approveStart("https://portal.test/auth/ok"); err != nil {
			t.Fatalf("approving the page start returned an error: %v", err)
		}

		reply, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/auth/ok"})
		if err != nil {
			t.Fatalf("a gzip page under the HTML limit returned an error: %v", err)
		}
		if string(reply.Body) != string(under) {
			t.Fatalf("the decompressed body has %d bytes, want the %d bytes that were compressed", len(reply.Body), len(under))
		}
		if reply.Status != http.StatusOK {
			t.Fatalf("a gzip page under the limit reports status %d, want %d", reply.Status, http.StatusOK)
		}

		if err := rt.approveStart("https://portal.test/auth/over"); err != nil {
			t.Fatalf("approving the over-limit page start returned an error: %v", err)
		}
		_, err = rt.Request(context.Background(), authn.Request{URL: "https://portal.test/auth/over"})
		if !errors.Is(err, errLoginRuntimeBody) {
			t.Fatalf("a gzip page expanding past the HTML limit returned %v, want %v", err, errLoginRuntimeBody)
		}
	})

	t.Run("errorbody", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		const marker = "SECRET-BODY-MARKER"
		small := []byte("the portal said " + marker)
		over := bytes.Repeat([]byte("e"), loginHTMLBodyLimit+1)
		overJSON := []byte(`{"error":"` + strings.Repeat("j", loginSmallJSONBodyLimit+1) + `"}`)
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/err/small":
				return runtimeReply(http.StatusInternalServerError, "text/html", small, nil), nil
			case "/err/over":
				return runtimeReply(http.StatusInternalServerError, "text/html", over, nil), nil
			case "/portal/fail":
				return runtimeReply(http.StatusInternalServerError, "application/json", overJSON, nil), nil
			default:
				return nil, errors.New("scriptedTransport: unexpected path")
			}
		}}
		rt := newRuntimeForTest(t, clock, tr,
			[]authn.Route{{Key: "portal-fail", Method: "GET", Path: "/portal/fail"}},
			taraRule(
				authn.Route{Key: "err-small", Method: "GET", Path: "/err/small"},
				authn.Route{Key: "err-over", Method: "GET", Path: "/err/over"},
			))

		reply, err := rt.Request(context.Background(), authn.Request{Route: "err-small", URL: "https://tara.test/err/small"})
		if err != nil {
			t.Fatalf("a small error answer returned an error: %v", err)
		}
		if reply.Status != http.StatusInternalServerError {
			t.Fatalf("a small error answer reports status %d, want %d", reply.Status, http.StatusInternalServerError)
		}
		if string(reply.Body) != string(small) {
			t.Fatalf("a small error answer returned %d body bytes, want %d", len(reply.Body), len(small))
		}

		_, err = rt.Request(context.Background(), authn.Request{Route: "err-over", URL: "https://tara.test/err/over"})
		if !errors.Is(err, errLoginRuntimeBody) {
			t.Fatalf("an error answer past the HTML limit returned %v, want %v", err, errLoginRuntimeBody)
		}

		var out struct {
			Error string `json:"error"`
		}
		err = rt.JSON(context.Background(), "portal-fail", nil, &out)
		if !errors.Is(err, errLoginRuntimeBody) {
			t.Fatalf("a portal error answer past the JSON limit returned %v, want %v", err, errLoginRuntimeBody)
		}
		if out.Error != "" {
			t.Fatalf("a refused portal error answer decoded %d bytes into the output", len(out.Error))
		}
		if strings.Contains(err.Error(), marker) {
			t.Fatal("the error of a refused portal answer repeated body text")
		}
	})

	t.Run("jsonlimits", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		small := paddedJSON(loginSmallJSONBodyLimit)
		smallOver := paddedJSON(loginSmallJSONBodyLimit + 1)
		frame := paddedJSON(loginFrameJSONBodyLimit)
		frameOver := paddedJSON(loginFrameJSONBodyLimit + 1)
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/portal/small":
				return runtimeReply(http.StatusOK, "application/json", small, nil), nil
			case "/portal/small-over":
				return runtimeReply(http.StatusOK, "application/json", smallOver, nil), nil
			case "/auth/exact":
				return runtimeReply(http.StatusOK, "application/json", small, nil), nil
			case "/auth/json-over":
				return runtimeReply(http.StatusOK, "application/json", smallOver, nil), nil
			case "/auth/plain-over":
				return runtimeReply(http.StatusOK, "text/plain", smallOver, nil), nil
			case "/auth/html-over":
				return runtimeReply(http.StatusOK, "text/html", smallOver, nil), nil
			case "/auth/png-over":
				return runtimeReply(http.StatusOK, "image/png", smallOver, nil), nil
			case "/frame/ok":
				return runtimeReply(http.StatusOK, "application/json", frame, nil), nil
			case "/frame/over":
				return runtimeReply(http.StatusOK, "application/json", frameOver, nil), nil
			default:
				return nil, errors.New("scriptedTransport: unexpected path")
			}
		}}
		rt := newRuntimeForTest(t, clock, tr,
			[]authn.Route{
				{Key: "portal-small", Method: "GET", Path: "/portal/small"},
				{Key: "portal-small-over", Method: "GET", Path: "/portal/small-over"},
			},
			taraRule(
				authn.Route{Key: "auth-exact", Method: "GET", Path: "/auth/exact"},
				authn.Route{Key: "auth-json-over", Method: "GET", Path: "/auth/json-over"},
				authn.Route{Key: "auth-plain-over", Method: "GET", Path: "/auth/plain-over"},
				authn.Route{Key: "auth-html-over", Method: "GET", Path: "/auth/html-over"},
				authn.Route{Key: "auth-png-over", Method: "GET", Path: "/auth/png-over"},
				authn.Route{Key: "frame-ok", Method: "GET", Path: "/frame/ok"},
				authn.Route{Key: "frame-over", Method: "GET", Path: "/frame/over"},
			),
			"frame-ok", "frame-over",
		)

		var out struct {
			Pad string `json:"pad"`
		}
		if err := rt.JSON(context.Background(), "portal-small", nil, &out); err != nil {
			t.Fatalf("a JSON answer inside the small limit returned an error: %v", err)
		}
		if len(out.Pad) != len(small)-10 {
			t.Fatalf("the decoded JSON answer holds %d pad bytes, want %d", len(out.Pad), len(small)-10)
		}
		if err := rt.JSON(context.Background(), "portal-small-over", nil, &out); !errors.Is(err, errLoginRuntimeBody) {
			t.Fatalf("a JSON answer one byte past the small limit returned %v, want %v", err, errLoginRuntimeBody)
		}

		// Ordinary authentication replies keep the 64 KiB limit whatever
		// their content type says.
		reply, err := rt.Request(context.Background(), authn.Request{Route: "auth-exact", URL: "https://tara.test/auth/exact"})
		if err != nil {
			t.Fatalf("an ordinary auth answer exactly at the small limit returned an error: %v", err)
		}
		if len(reply.Body) != len(small) {
			t.Fatalf("the ordinary auth answer has %d bytes, want %d", len(reply.Body), len(small))
		}
		if _, err := rt.Request(context.Background(), authn.Request{Route: "auth-json-over", URL: "https://tara.test/auth/json-over"}); !errors.Is(err, errLoginRuntimeBody) {
			t.Fatalf("an ordinary auth JSON answer one byte past 64 KiB returned %v, want %v", err, errLoginRuntimeBody)
		}
		if _, err := rt.Request(context.Background(), authn.Request{Route: "auth-plain-over", URL: "https://tara.test/auth/plain-over"}); !errors.Is(err, errLoginRuntimeBody) {
			t.Fatalf("an ordinary auth answer one byte past 64 KiB with a plain content type returned %v, want %v", err, errLoginRuntimeBody)
		}
		if _, err := rt.Request(context.Background(), authn.Request{Route: "auth-html-over", URL: "https://tara.test/auth/html-over"}); !errors.Is(err, errLoginRuntimeBody) {
			t.Fatalf("an ordinary auth answer one byte past 64 KiB labelled text/html returned %v, want %v", err, errLoginRuntimeBody)
		}
		if _, err := rt.Request(context.Background(), authn.Request{Route: "auth-png-over", URL: "https://tara.test/auth/png-over"}); !errors.Is(err, errLoginRuntimeBody) {
			t.Fatalf("an ordinary auth answer one byte past 64 KiB labelled image/png returned %v, want %v", err, errLoginRuntimeBody)
		}

		// Only a declared frame operation gets the 256 KiB allowance.
		reply, err = rt.Request(context.Background(), authn.Request{Route: "frame-ok", URL: "https://tara.test/frame/ok"})
		if err != nil {
			t.Fatalf("a frame JSON answer inside the frame limit returned an error: %v", err)
		}
		if len(reply.Body) != len(frame) {
			t.Fatalf("the frame JSON answer has %d bytes, want %d", len(reply.Body), len(frame))
		}
		if _, err := rt.Request(context.Background(), authn.Request{Route: "frame-over", URL: "https://tara.test/frame/over"}); !errors.Is(err, errLoginRuntimeBody) {
			t.Fatalf("a frame JSON answer one byte past the limit returned %v, want %v", err, errLoginRuntimeBody)
		}
	})

	t.Run("images", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		png := bytes.Repeat([]byte{0x89, 'P', 'N', 'G'}, loginPNGBodyLimit/4)
		pngOver := append(append([]byte(nil), png...), 'x')
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/img/ok":
				return runtimeReply(http.StatusOK, "image/png", png, nil), nil
			case "/img/over":
				return runtimeReply(http.StatusOK, "image/png", pngOver, nil), nil
			case "/img/other":
				return runtimeReply(http.StatusOK, "image/svg+xml", []byte("<svg/>"), nil), nil
			case "/img/auth":
				return runtimeReply(http.StatusOK, "image/png", png, nil), nil
			default:
				return nil, errors.New("scriptedTransport: unexpected path")
			}
		}}
		rt := newRuntimeForTest(t, clock, tr, nil, taraRule(
			authn.Route{Key: "img-ok", Method: "GET", Path: "/img/ok"},
			authn.Route{Key: "img-over", Method: "GET", Path: "/img/over"},
			authn.Route{Key: "img-other", Method: "GET", Path: "/img/other"},
			authn.Route{Key: "img-auth", Method: "GET", Path: "/img/auth"},
		), "img-ok", "img-over", "img-other")

		reply, err := rt.Request(context.Background(), authn.Request{Route: "img-ok", URL: "https://tara.test/img/ok"})
		if err != nil {
			t.Fatalf("a PNG answer inside the limit returned an error: %v", err)
		}
		if len(reply.Body) != loginPNGBodyLimit {
			t.Fatalf("the PNG answer has %d bytes, want %d", len(reply.Body), loginPNGBodyLimit)
		}
		if _, err := rt.Request(context.Background(), authn.Request{Route: "img-over", URL: "https://tara.test/img/over"}); !errors.Is(err, errLoginRuntimeBody) {
			t.Fatalf("a PNG answer one byte past the limit returned %v, want %v", err, errLoginRuntimeBody)
		}
		if _, err := rt.Request(context.Background(), authn.Request{Route: "img-other", URL: "https://tara.test/img/other"}); !errors.Is(err, errLoginRuntimeImage) {
			t.Fatalf("an SVG answer returned %v, want %v", err, errLoginRuntimeImage)
		}
		// An ordinary authentication operation that is not declared as a
		// frame operation gets no PNG allowance: it stays at 64 KiB.
		if _, err := rt.Request(context.Background(), authn.Request{Route: "img-auth", URL: "https://tara.test/img/auth"}); !errors.Is(err, errLoginRuntimeBody) {
			t.Fatalf("a PNG answer past 64 KiB on an ordinary operation returned %v, want %v", err, errLoginRuntimeBody)
		}
	})
}

// paddedJSON returns a valid JSON object of exactly size bytes.
func paddedJSON(size int) []byte {
	pad := strings.Repeat("p", size-len(`{"pad":""}`))
	return []byte(`{"pad":"` + pad + `"}`)
}

// TestPortMismatch checks that the attempt transport stays on the exact
// declared origins, ports included, that portal and issuer route keys are
// disjoint, that unkeyed requests need an approved start or a recorded
// redirect target, and that a redirect to a foreign port never reaches the
// transport.
func TestPortMismatch(t *testing.T) {
	rules := taraRule(
		authn.Route{Key: "issuer-get", Method: "GET", Path: "/auth/init"},
		authn.Route{Key: "issuer-post", Method: "POST", Path: "/auth/accept"},
	)
	portalRoutes := []authn.Route{{Key: "portal-get", Method: "GET", Path: "/portal/start"}}

	t.Run("keyedforeignport", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			return runtimeReply(http.StatusOK, "application/json", []byte(`{"ok":true}`), nil), nil
		}}
		rt := newRuntimeForTest(t, clock, tr, portalRoutes, rules)

		for _, target := range []string{
			"https://tara.test:8443/auth/init",
			"https://tara.test:444/auth/init",
		} {
			if _, err := rt.Request(context.Background(), authn.Request{
				Route: "issuer-get", URL: target,
			}); !errors.Is(err, errLoginRuntimeURL) {
				t.Fatalf("a keyed request to a foreign port returned %v, want %v", err, errLoginRuntimeURL)
			}
		}
		if _, err := rt.Request(context.Background(), authn.Request{
			URL: "https://portal.test:8443/portal/start",
		}); !errors.Is(err, errLoginRuntimeURL) {
			t.Fatalf("a URL on a foreign portal port returned %v, want %v", err, errLoginRuntimeURL)
		}
		if hops := tr.recorded(); len(hops) != 0 {
			t.Fatalf("%d requests reached the transport for foreign ports, want none", len(hops))
		}
	})

	t.Run("redirectforeignport", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		var starts int
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			switch r.URL.String() {
			case "https://portal.test/sso/login":
				starts++
				location := "https://tara.test/auth/init"
				if starts == 1 {
					location = "https://tara.test:8443/auth/init"
				}
				return runtimeReply(http.StatusFound, "", nil,
					http.Header{"Location": []string{location}}), nil
			case "https://tara.test/auth/init":
				return runtimeReply(http.StatusOK, "text/html", []byte("landed"), nil), nil
			default:
				return nil, errors.New("scriptedTransport: unexpected url")
			}
		}}
		rt := newRuntimeForTest(t, clock, tr, portalRoutes, rules)
		if err := rt.approveStart("https://portal.test/sso/login"); err != nil {
			t.Fatalf("approving the attempt start returned an error: %v", err)
		}

		_, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/sso/login", Follow: true})
		if !errors.Is(err, errLoginRuntimeURL) {
			t.Fatalf("a redirect to a foreign port returned %v, want %v", err, errLoginRuntimeURL)
		}
		hops := tr.recorded()
		if len(hops) != 1 {
			t.Fatalf("%d requests reached the transport, want only the starting request", len(hops))
		}
		if hops[0].url != "https://portal.test/sso/login" {
			t.Fatalf("the request that reached the transport was not the declared start")
		}

		// The approved chain is still followed to its end.
		reply, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/sso/login", Follow: true})
		if err != nil {
			t.Fatalf("a chain on the declared origins returned an error: %v", err)
		}
		if reply.URL != "https://tara.test/auth/init" {
			t.Fatalf("the followed chain ended at %q, want %q", reply.URL, "https://tara.test/auth/init")
		}
		if reply.Status != http.StatusOK || string(reply.Body) != "landed" {
			t.Fatalf("the followed chain returned status %d with %d body bytes, want 200 and the landed page", reply.Status, len(reply.Body))
		}
		if got := tr.recorded(); len(got) != 3 {
			t.Fatalf("the two chains sent %d requests in total, want 3", len(got))
		}
	})

	t.Run("keyedrequest", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			switch {
			case r.Method == http.MethodGet && r.URL.String() == "https://tara.test/auth/init?x=1":
				return runtimeReply(http.StatusOK, "application/json", []byte(`{"status":"PENDING"}`), nil), nil
			case r.Method == http.MethodPost && r.URL.String() == "https://tara.test/auth/accept":
				return runtimeReply(http.StatusFound, "text/html", nil,
					http.Header{"Location": []string{"https://portal.test/sso/callback"}}), nil
			case r.Method == http.MethodGet && r.URL.String() == "https://portal.test/sso/callback":
				return runtimeReply(http.StatusOK, "text/html", []byte("landed"), nil), nil
			default:
				return nil, errors.New("scriptedTransport: unexpected request")
			}
		}}
		rt := newRuntimeForTest(t, clock, tr, portalRoutes, rules)

		reply, err := rt.Request(context.Background(), authn.Request{
			Route: "issuer-get", URL: "https://tara.test/auth/init?x=1",
		})
		if err != nil {
			t.Fatalf("a declared keyed route returned an error: %v", err)
		}
		if reply.URL != "https://tara.test/auth/init?x=1" {
			t.Fatalf("the keyed request reports url %q, want the declared route with its query", reply.URL)
		}
		if reply.Status != http.StatusOK || string(reply.Body) != `{"status":"PENDING"}` {
			t.Fatalf("the keyed request returned status %d with %d body bytes, want the portal answer", reply.Status, len(reply.Body))
		}
		// A path outside the declared route is refused before transport, and a
		// posted redirect is returned without being repeated as a GET.
		if _, err := rt.Request(context.Background(), authn.Request{
			Route: "issuer-get", URL: "https://tara.test/auth/other",
		}); !errors.Is(err, errLoginRuntimeRoute) {
			t.Fatalf("a keyed request off its declared path returned %v, want %v", err, errLoginRuntimeRoute)
		}
		posted, err := rt.Request(context.Background(), authn.Request{
			Route: "issuer-post", URL: "https://tara.test/auth/accept", Follow: true,
		})
		if err != nil {
			t.Fatalf("a declared POST route returned an error: %v", err)
		}
		if posted.Status != http.StatusFound || posted.Location != "https://portal.test/sso/callback" {
			t.Fatalf("a posted redirect returned status %d with %d location bytes, want 302 and the portal callback", posted.Status, len(posted.Location))
		}
		if got := tr.recorded(); len(got) != 2 {
			t.Fatalf("the two keyed requests made %d transport requests, want 2 (no repost of the form)", len(got))
		}

		// The redirect target the runtime authorised may be requested once...
		landing, err := rt.Request(context.Background(), authn.Request{URL: posted.Location, Follow: true})
		if err != nil {
			t.Fatalf("a recorded redirect target returned an error: %v", err)
		}
		if landing.Status != http.StatusOK || string(landing.Body) != "landed" {
			t.Fatalf("the recorded redirect target returned status %d, want the landing page", landing.Status)
		}
		// ...and a second time it is refused before transport.
		before := len(tr.recorded())
		if _, err := rt.Request(context.Background(), authn.Request{URL: posted.Location}); !errors.Is(err, errLoginRuntimeURL) {
			t.Fatalf("a reused redirect target returned %v, want %v", err, errLoginRuntimeURL)
		}
		if got := len(tr.recorded()); got != before {
			t.Fatalf("a reused redirect target sent %d request(s), want none", got-before)
		}
	})

	t.Run("unkeyedrefused", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			switch r.URL.String() {
			case "https://portal.test/sso/login":
				return runtimeReply(http.StatusOK, "text/html", []byte("start page"), nil), nil
			case "https://tara.test/auth/init":
				return runtimeReply(http.StatusOK, "application/json", []byte(`{"status":"PENDING"}`), nil), nil
			default:
				return nil, errors.New("scriptedTransport: unexpected url")
			}
		}}
		rt := newRuntimeForTest(t, clock, tr, portalRoutes, rules)

		// A keyed-only issuer origin refuses an unkeyed GET to the very path
		// its declared route names.
		if _, err := rt.Request(context.Background(), authn.Request{URL: "https://tara.test/auth/init"}); !errors.Is(err, errLoginRuntimeURL) {
			t.Fatalf("an unkeyed GET on a keyed-only issuer origin returned %v, want %v", err, errLoginRuntimeURL)
		}
		// The portal origin refuses an unkeyed GET that is not the approved
		// start either.
		if _, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/sso/login"}); !errors.Is(err, errLoginRuntimeURL) {
			t.Fatalf("an unapproved unkeyed GET on the portal origin returned %v, want %v", err, errLoginRuntimeURL)
		}
		if hops := tr.recorded(); len(hops) != 0 {
			t.Fatalf("%d unkeyed requests reached the transport, want none", len(hops))
		}

		if err := rt.approveStart("https://portal.test/sso/login"); err != nil {
			t.Fatalf("approving the attempt start returned an error: %v", err)
		}
		start, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/sso/login"})
		if err != nil {
			t.Fatalf("the approved start returned an error: %v", err)
		}
		if string(start.Body) != "start page" {
			t.Fatalf("the approved start returned %d body bytes, want the start page", len(start.Body))
		}
		if _, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/other"}); !errors.Is(err, errLoginRuntimeURL) {
			t.Fatalf("an unkeyed GET beside the approved start returned %v, want %v", err, errLoginRuntimeURL)
		}
		if _, err := rt.Request(context.Background(), authn.Request{Route: "issuer-get", URL: "https://tara.test/auth/init"}); err != nil {
			t.Fatalf("a keyed GET on the keyed-only issuer origin returned an error: %v", err)
		}
		if got := tr.recorded(); len(got) != 2 {
			t.Fatalf("%d requests reached the transport, want the approved start and the keyed GET", len(got))
		}
	})

	t.Run("disjointkeys", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		cases := []struct {
			name   string
			portal []authn.Route
			rules  []authn.OriginRule
			frames []string
		}{
			{
				name:   "shared key",
				portal: []authn.Route{{Key: "same", Method: "GET", Path: "/portal"}},
				rules: []authn.OriginRule{{
					Origin: "https://tara.test",
					Routes: []authn.Route{{Key: "same", Method: "GET", Path: "/auth"}},
				}},
			},
			{
				name:   "duplicate portal key",
				portal: []authn.Route{{Key: "k", Method: "GET", Path: "/a"}, {Key: "k", Method: "GET", Path: "/b"}},
			},
			{
				name:  "provider rule on portal origin",
				rules: []authn.OriginRule{{Origin: "https://portal.test", Routes: []authn.Route{{Key: "k", Method: "GET", Path: "/x"}}}},
			},
			{
				name:   "unknown frame route",
				portal: []authn.Route{{Key: "k", Method: "GET", Path: "/a"}},
				frames: []string{"nope"},
			},
		}
		for _, tc := range cases {
			rt, err := newLoginRuntime(context.Background(), loginRuntimeConfig{
				Clock: clock, Jar: NewJar(clock.Now, false),
				Transport:      &scriptedTransport{},
				PortalOrigin:   "https://portal.test",
				Routes:         tc.portal,
				ProviderRoutes: tc.rules,
				FrameRoutes:    tc.frames,
			})
			if err == nil {
				if rt != nil {
					rt.Close()
				}
				t.Fatalf("%s: newLoginRuntime accepted a broken declaration", tc.name)
			}
		}
	})
}

// TestRuntimeHTTPUpgrade checks that the attempt transport upgrades only the
// approved http landing redirect on the portal origin, and refuses every other
// http target before transport.
func TestRuntimeHTTPUpgrade(t *testing.T) {
	rules := taraRule(authn.Route{Key: "issuer-get", Method: "GET", Path: "/auth/init"})

	t.Run("keyedhttp", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		tr := &scriptedTransport{}
		rt := newRuntimeForTest(t, clock, tr, nil, rules)
		if _, err := rt.Request(context.Background(), authn.Request{
			Route: "issuer-get", URL: "http://tara.test/auth/init",
		}); !errors.Is(err, errLoginRuntimeURL) {
			t.Fatalf("a keyed http request returned %v, want %v", err, errLoginRuntimeURL)
		}
		if got := len(tr.recorded()); got != 0 {
			t.Fatalf("a keyed http request sent %d request(s), want none", got)
		}
	})

	t.Run("starthttp", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		tr := &scriptedTransport{}
		rt := newRuntimeForTest(t, clock, tr, nil, rules)
		if err := rt.approveStart("http://portal.test/sso/login"); err == nil {
			t.Fatal("approveStart accepted a plain http start")
		}
		if got := len(tr.recorded()); got != 0 {
			t.Fatalf("an http start sent %d request(s), want none", got)
		}
	})

	t.Run("landingredirect", func(t *testing.T) {
		for _, location := range []string{"http://portal.test/", "http://portal.test:80/"} {
			clock := fakeportal.NewFakeClock(runtimeBaseTime)
			tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
				switch r.URL.String() {
				case "https://portal.test/sso/login":
					return runtimeReply(http.StatusFound, "", nil,
						http.Header{"Location": []string{location}}), nil
				case "https://portal.test/":
					return runtimeReply(http.StatusOK, "text/html", []byte("landing"), nil), nil
				default:
					return nil, errors.New("scriptedTransport: unexpected url")
				}
			}}
			rt := newRuntimeForLanding(t, clock, tr, rules)
			if err := rt.approveStart("https://portal.test/sso/login"); err != nil {
				t.Fatalf("approving the attempt start returned an error: %v", err)
			}
			reply, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/sso/login", Follow: true})
			if err != nil {
				t.Fatalf("the approved http landing redirect returned an error: %v", err)
			}
			if reply.URL != "https://portal.test/" {
				t.Fatalf("the http landing ended at %q, want it upgraded to https", reply.URL)
			}
			hops := tr.recorded()
			if len(hops) != 2 {
				t.Fatalf("%d requests reached the transport, want the start and the upgraded landing", len(hops))
			}
			if hops[1].url != "https://portal.test/" {
				t.Fatalf("the landing hop reached the transport as %q, want the https landing", hops[1].url)
			}
		}
	})

	t.Run("otherhttp", func(t *testing.T) {
		for _, location := range []string{
			"http://portal.test/toolaud/et/",
			"http://portal.test/?step=2",
			"http://tara.test/auth/init",
		} {
			clock := fakeportal.NewFakeClock(runtimeBaseTime)
			tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
				switch r.URL.String() {
				case "https://portal.test/sso/login":
					return runtimeReply(http.StatusFound, "", nil,
						http.Header{"Location": []string{location}}), nil
				default:
					return nil, errors.New("scriptedTransport: unexpected url")
				}
			}}
			rt := newRuntimeForLanding(t, clock, tr, rules)
			if err := rt.approveStart("https://portal.test/sso/login"); err != nil {
				t.Fatalf("approving the attempt start returned an error: %v", err)
			}
			if _, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/sso/login", Follow: true}); !errors.Is(err, errLoginRuntimeURL) {
				t.Fatalf("an http redirect off the approved landing returned %v, want %v", err, errLoginRuntimeURL)
			}
			if got := tr.recorded(); len(got) != 1 {
				t.Fatalf("%d requests reached the transport, want only the starting request", len(got))
			}
		}
	})

	t.Run("landingdisabled", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			switch r.URL.String() {
			case "https://portal.test/sso/login":
				return runtimeReply(http.StatusFound, "", nil,
					http.Header{"Location": []string{"http://portal.test/"}}), nil
			case "https://portal.test/":
				return runtimeReply(http.StatusOK, "text/html", []byte("landing"), nil), nil
			default:
				return nil, errors.New("scriptedTransport: unexpected url")
			}
		}}
		rt := newRuntimeForTest(t, clock, tr, nil, rules)
		if err := rt.approveStart("https://portal.test/sso/login"); err != nil {
			t.Fatalf("approving the attempt start returned an error: %v", err)
		}
		if _, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/sso/login", Follow: true}); !errors.Is(err, errLoginRuntimeURL) {
			t.Fatalf("an http root redirect without the landing setting returned %v, want %v", err, errLoginRuntimeURL)
		}
		if got := tr.recorded(); len(got) != 1 {
			t.Fatalf("%d requests reached the transport, want only the starting request", len(got))
		}
	})
}

// TestBlockedLoginDeadline checks that the attempt runtime's injected-clock
// five-minute watcher cancels a RoundTrip that is blocked on the network, that
// the blocked call returns, and that Close joins the watcher.
func TestBlockedLoginDeadline(t *testing.T) {
	clock := fakeportal.NewFakeClock(runtimeBaseTime)
	entered := make(chan struct{}, 1)
	canceled := make(chan struct{}, 1)
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		entered <- struct{}{}
		<-r.Context().Done()
		canceled <- struct{}{}
		return nil, r.Context().Err()
	}}
	rt := newRuntimeForTest(t, clock, tr,
		[]authn.Route{{Key: "slow", Method: "GET", Path: "/slow"}}, nil)

	type answer struct{ err error }
	done := make(chan answer, 1)
	go func() {
		var out json.RawMessage
		done <- answer{err: rt.JSON(context.Background(), "slow", nil, &out)}
	}()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the runtime never handed the request to its transport")
	}
	blocked := func() bool {
		select {
		case <-canceled:
			return true
		default:
			return false
		}
	}
	fakeportal.Never(t, blocked)
	clock.Advance(LoginTimeout - time.Second)
	fakeportal.Never(t, blocked)
	clock.Advance(time.Second)
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("the attempt deadline did not cancel the blocked RoundTrip")
	}
	select {
	case got := <-done:
		if !errors.Is(got.err, errLoginRuntimeExpired) {
			t.Fatalf("a blocked request cancelled by the deadline returned %v, want %v", got.err, errLoginRuntimeExpired)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the blocked call did not return after the deadline cancelled it")
	}

	// Nothing is sent on an expired runtime.
	hops := len(tr.recorded())
	var out json.RawMessage
	if err := rt.JSON(context.Background(), "slow", nil, &out); !errors.Is(err, errLoginRuntimeExpired) {
		t.Fatalf("a call after the deadline returned %v, want %v", err, errLoginRuntimeExpired)
	}
	if got := len(tr.recorded()); got != hops {
		t.Fatalf("a call after the deadline sent %d request(s), want none", got-hops)
	}

	closed := make(chan struct{})
	go func() {
		rt.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not return")
	}
	select {
	case <-rt.watchDone:
	default:
		t.Fatal("Close returned without joining the deadline watcher")
	}
	rt.Close() // a second close changes nothing
}

// TestWatcherRegistration checks that the deadline timer is registered before
// newLoginRuntime returns and that the expiry is checked again after
// registration, so a clock advance at that moment can neither postpone the
// cancellation nor leave an expired runtime running.
func TestWatcherRegistration(t *testing.T) {
	t.Run("partialadvance", func(t *testing.T) {
		const step = 30 * time.Second
		clock := newRacingClock(step)
		entered := make(chan struct{}, 1)
		canceled := make(chan struct{}, 1)
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			entered <- struct{}{}
			<-r.Context().Done()
			canceled <- struct{}{}
			return nil, r.Context().Err()
		}}
		rt := newRuntimeForTest(t, clock, tr,
			[]authn.Route{{Key: "slow", Method: "GET", Path: "/slow"}}, nil)
		select {
		case <-clock.registered:
		case <-time.After(2 * time.Second):
			t.Fatal("the runtime never registered its deadline timer")
		}
		go func() {
			var out json.RawMessage
			_ = rt.JSON(context.Background(), "slow", nil, &out)
		}()
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("the runtime never handed the request to its transport")
		}
		// The clock is now 30 s past its start; the rest of the five minutes
		// must cancel the blocked request exactly at the deadline.
		clock.Advance(LoginTimeout - step)
		select {
		case <-canceled:
		case <-time.After(2 * time.Second):
			t.Fatal("the deadline watcher was postponed past the attempt deadline")
		}
	})

	t.Run("immediateadvance", func(t *testing.T) {
		clock := newRacingClock(LoginTimeout)
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			return nil, errors.New("scriptedTransport: unexpected request")
		}}
		rt := newRuntimeForTest(t, clock, tr,
			[]authn.Route{{Key: "op", Method: "GET", Path: "/op"}}, nil)
		select {
		case <-clock.registered:
		case <-time.After(2 * time.Second):
			t.Fatal("the runtime never registered its deadline timer")
		}
		// The clock reached the deadline during registration: the attempt
		// scope is already cancelled.
		select {
		case <-rt.ctx.Done():
		default:
			t.Fatal("a clock advance to the deadline during registration did not cancel the attempt")
		}
		var out json.RawMessage
		if err := rt.JSON(context.Background(), "op", nil, &out); !errors.Is(err, errLoginRuntimeExpired) {
			t.Fatalf("a call after the immediate advance returned %v, want %v", err, errLoginRuntimeExpired)
		}
		if got := len(tr.recorded()); got != 0 {
			t.Fatalf("%d request(s) reached the transport after the deadline, want none", got)
		}
	})

	t.Run("realclockreturns", func(t *testing.T) {
		tr := &scriptedTransport{}
		now := RealClock{}.Now
		type build struct {
			rt  *loginRuntime
			err error
		}
		done := make(chan build, 1)
		go func() {
			rt, err := newLoginRuntime(context.Background(), loginRuntimeConfig{
				Clock:        RealClock{},
				Jar:          NewJar(now, false),
				Transport:    tr,
				PortalOrigin: "https://portal.test",
				Routes:       []authn.Route{{Key: "op", Method: "GET", Path: "/op"}},
			})
			done <- build{rt: rt, err: err}
		}()
		select {
		case got := <-done:
			if got.err != nil {
				t.Fatalf("newLoginRuntime with the real clock returned an error: %v", got.err)
			}
			if got.rt == nil {
				t.Fatal("newLoginRuntime with the real clock returned no runtime")
			}
			got.rt.Close()
		case <-time.After(2 * time.Second):
			t.Fatal("newLoginRuntime with the real clock did not return promptly")
		}
	})
}
