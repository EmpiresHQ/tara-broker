package tara

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/providers/govsso"
	"github.com/EmpiresHQ/tara-broker/store"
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

// TestJSONStatusOnlyFinish checks the senior-approved status-only PortalIO.JSON
// form: a nil output sends the declared request, accepts an empty 200 answer
// without decoding it, and preserves status, body-limit and transport errors.
// A typed output still refuses an empty answer.
func TestJSONStatusOnlyFinish(t *testing.T) {
	clock := fakeportal.NewFakeClock(runtimeBaseTime)
	big := bytes.Repeat([]byte("x"), loginSmallJSONBodyLimit+1)
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/portal/empty":
			return runtimeReply(http.StatusOK, "application/json", nil, nil), nil
		case "/portal/json":
			return runtimeReply(http.StatusOK, "application/json", []byte(`{"ok":true}`), nil), nil
		case "/portal/denied":
			return runtimeReply(http.StatusUnauthorized, "application/json", nil, nil), nil
		case "/portal/over":
			return runtimeReply(http.StatusOK, "application/json", big, nil), nil
		case "/portal/fail":
			return nil, errors.New("scriptedTransport: connection refused")
		default:
			return nil, errors.New("scriptedTransport: unexpected path")
		}
	}}
	routes := []authn.Route{
		{Key: "empty", Method: "POST", Path: "/portal/empty"},
		{Key: "json", Method: "POST", Path: "/portal/json"},
		{Key: "denied", Method: "POST", Path: "/portal/denied"},
		{Key: "over", Method: "POST", Path: "/portal/over"},
		{Key: "fail", Method: "POST", Path: "/portal/fail"},
	}
	rt := newRuntimeForTest(t, clock, tr, routes, taraRule())
	ctx := context.Background()

	if err := rt.JSON(ctx, "empty", map[string]string{"locale": "et"}, nil); err != nil {
		t.Fatalf("a status-only empty 200 answer returned an error: %v", err)
	}
	hops := tr.recorded()
	if len(hops) != 1 || hops[0].method != http.MethodPost ||
		!strings.HasSuffix(hops[0].url, "/portal/empty") {
		t.Fatalf("a status-only empty 200 answer sent %d requests, want one POST to the declared route", len(hops))
	}
	if err := rt.JSON(ctx, "json", nil, nil); err != nil {
		t.Fatalf("a status-only JSON 200 answer returned an error: %v", err)
	}
	var out struct{}
	if err := rt.JSON(ctx, "empty", nil, &out); !errors.Is(err, errLoginRuntimeDecode) {
		t.Fatalf("an empty body decoded into a typed output returned %v, want %v", err, errLoginRuntimeDecode)
	}
	if err := rt.JSON(ctx, "denied", nil, nil); !errors.Is(err, errLoginRuntimeStatus) {
		t.Fatalf("a status-only 401 answer returned %v, want %v", err, errLoginRuntimeStatus)
	}
	if err := rt.JSON(ctx, "over", nil, nil); !errors.Is(err, errLoginRuntimeBody) {
		t.Fatalf("a status-only oversized answer returned %v, want %v", err, errLoginRuntimeBody)
	}
	if err := rt.JSON(ctx, "fail", nil, nil); !errors.Is(err, errLoginRuntimeTransport) {
		t.Fatalf("a status-only transport failure returned %v, want %v", err, errLoginRuntimeTransport)
	}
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
	canceled := make(chan struct{})
	cancelErr := make(chan error, 1)
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		entered <- struct{}{}
		<-r.Context().Done()
		cancelErr <- r.Context().Err()
		close(canceled)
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
	case <-time.After(fakeportal.WaitLimit):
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
		if err := <-cancelErr; !errors.Is(err, context.Canceled) {
			t.Fatalf("the attempt deadline ended the blocked RoundTrip with %v, want context.Canceled", err)
		}
	case <-time.After(fakeportal.WaitLimit):
		t.Fatal("the attempt deadline did not cancel the blocked RoundTrip")
	}
	select {
	case got := <-done:
		if !errors.Is(got.err, errLoginRuntimeExpired) {
			t.Fatalf("a blocked request cancelled by the deadline returned %v, want %v", got.err, errLoginRuntimeExpired)
		}
	case <-time.After(fakeportal.WaitLimit):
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
	case <-time.After(fakeportal.WaitLimit):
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
		canceled := make(chan struct{})
		cancelErr := make(chan error, 1)
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			entered <- struct{}{}
			<-r.Context().Done()
			cancelErr <- r.Context().Err()
			close(canceled)
			return nil, r.Context().Err()
		}}
		rt := newRuntimeForTest(t, clock, tr,
			[]authn.Route{{Key: "slow", Method: "GET", Path: "/slow"}}, nil)
		select {
		case <-clock.registered:
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("the runtime never registered its deadline timer")
		}
		go func() {
			var out json.RawMessage
			_ = rt.JSON(context.Background(), "slow", nil, &out)
		}()
		select {
		case <-entered:
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("the runtime never handed the request to its transport")
		}
		// The clock is now 30 s past its start; the rest of the five minutes
		// must cancel the blocked request exactly at the deadline.
		clock.Advance(LoginTimeout - step)
		select {
		case <-canceled:
			if err := <-cancelErr; !errors.Is(err, context.Canceled) {
				t.Fatalf("the deadline watcher ended the blocked RoundTrip with %v, want context.Canceled", err)
			}
		case <-time.After(fakeportal.WaitLimit):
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
		case <-time.After(fakeportal.WaitLimit):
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

// testFrameImage builds one tiny synthetic PNG with dark and light pixels,
// returning its strict data URI and its standard Base64 payload. No failing
// assertion prints it.
func testFrameImage(t *testing.T, invert bool) (dataURI, base64PNG string) {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	dark := color.NRGBA{R: 0, G: 0, B: 0, A: 255}
	light := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			if ((x+y)%2 == 0) != invert {
				img.SetNRGBA(x, y, dark)
			} else {
				img.SetNRGBA(x, y, light)
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode returned an error: %v", err)
	}
	base64PNG = base64.StdEncoding.EncodeToString(buf.Bytes())
	return "data:image/png;base64," + base64PNG, base64PNG
}

// assertFramePixels checks that a stored Base64 PNG is standard Base64 (never
// a data URI) and still carries the dark and light 2x2 pattern testFrameImage
// built. No failing assertion prints the picture.
func assertFramePixels(t *testing.T, base64PNG string, invert bool) {
	t.Helper()
	if base64PNG == "" {
		t.Fatal("no Base64 PNG was delivered")
	}
	if strings.HasPrefix(base64PNG, "data:") {
		t.Fatal("a data URI was delivered, want standard Base64")
	}
	raw, err := base64.StdEncoding.DecodeString(base64PNG)
	if err != nil {
		t.Fatalf("the delivered image is not standard Base64: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("the delivered Base64 is not a PNG image: %v", err)
	}
	b := img.Bounds()
	if b.Dx() != 2 || b.Dy() != 2 {
		t.Fatalf("the delivered PNG is %dx%d, want 2x2", b.Dx(), b.Dy())
	}
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			r, g, bl, a := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			if a != 0xffff {
				t.Fatalf("pixel (%d,%d) became transparent", x, y)
			}
			want := uint32(0)
			if ((x+y)%2 == 0) == invert {
				want = 0xffff
			}
			if r != want || g != want || bl != want {
				t.Fatalf("pixel (%d,%d) changed between dark and light", x, y)
			}
		}
	}
}

// promptRecorder is a runtime Show sink that records every prompt delivered
// to the core.
type promptRecorder struct {
	mu      sync.Mutex
	prompts []authn.Prompt
}

func (r *promptRecorder) show(p authn.Prompt) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prompts = append(r.prompts, p)
	return nil
}

func (r *promptRecorder) snapshot() []authn.Prompt {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]authn.Prompt(nil), r.prompts...)
}

func (r *promptRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.prompts)
}

// frameRegistrationClock moves the fake clock forward once, inside the first
// short After registration (the frame watcher's timer, not the five-minute
// deadline watcher), so a test can reproduce a clock advance that slips
// between the watcher's Now read and its timer registration.
type frameRegistrationClock struct {
	*fakeportal.FakeClock
	mu      sync.Mutex
	step    time.Duration
	applied chan struct{}
	once    sync.Once
}

func newFrameRegistrationClock(step time.Duration) *frameRegistrationClock {
	return &frameRegistrationClock{
		FakeClock: fakeportal.NewFakeClock(runtimeBaseTime),
		step:      step,
		applied:   make(chan struct{}),
	}
}

func (c *frameRegistrationClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	advance := c.step > 0 && d < time.Minute
	step := c.step
	if advance {
		c.step = 0
		c.FakeClock.Advance(step)
	}
	c.mu.Unlock()
	ch := c.FakeClock.After(d)
	if advance {
		c.once.Do(func() { close(c.applied) })
	}
	return ch
}

// newShowRuntime builds an attempt runtime with the given Show sink.
func newShowRuntime(t *testing.T, clock Clock, tr http.RoundTripper, show func(authn.Prompt) error) *loginRuntime {
	t.Helper()
	if tr == nil {
		tr = &scriptedTransport{}
	}
	rt, err := newLoginRuntime(context.Background(), loginRuntimeConfig{
		Clock:        clock,
		Jar:          NewJar(clock.Now, false),
		Transport:    tr,
		PortalOrigin: "https://portal.test",
		Show:         show,
	})
	if err != nil {
		t.Fatalf("newLoginRuntime returned an error: %v", err)
	}
	t.Cleanup(rt.Close)
	return rt
}

// storedLoginView reads a copy of the attempt view the core keeps, bypassing
// the snapshot expiry of Core.Login, under the service mutex.
func storedLoginView(t *testing.T, c *Core) LoginView {
	t.Helper()
	s := testSvc(t, c)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.login == nil {
		return LoginView{}
	}
	return s.login.view
}

// frameScriptProvider runs one scripted prompt sequence and then waits for
// cancellation.
type frameScriptProvider struct {
	offers []authn.Offer
	script func(context.Context, authn.Runtime) error
}

func (p frameScriptProvider) ID() string            { return "frame" }
func (p frameScriptProvider) Offers() []authn.Offer { return p.offers }
func (p frameScriptProvider) Run(ctx context.Context, rt authn.Runtime, offer authn.Offer, start authn.Start) (authn.Proof, error) {
	if p.script != nil {
		if err := p.script(ctx, rt); err != nil {
			return authn.Proof{}, err
		}
	}
	<-ctx.Done()
	return authn.Proof{}, ctx.Err()
}

// frameLoginBinding builds the one explicit binding the frame tests declare.
func frameLoginBinding(prov frameScriptProvider, rules []authn.OriginRule) authn.Binding {
	return authn.Binding{
		Key:            "govsso",
		Provider:       prov,
		Allowed:        []authn.Method{authn.MethodSmartIDQR},
		ProviderRoutes: rules,
		Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
			return authn.Start{}, nil
		},
		Finalize: func(context.Context, authn.PortalIO, authn.Proof) error { return nil },
	}
}

// newFrameCore starts an enabled core whose service carries the given frame
// binding on the supplied transport.
func newFrameCore(t *testing.T, p *fakeportal.Portal, def Service, binding authn.Binding, tr http.RoundTripper) *Core {
	t.Helper()
	opts := testCoreOptions(testStore(t), p, def)
	if tr != nil {
		opts.Transport = tr
	}
	opts.Policies = map[string]Policy{def.Name(): testLoginPolicy(binding)}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	return c
}

// refreshBlockTransport lets every ordinary fake-portal request through but
// holds a refresh.test request until it is released or cancelled.
type refreshBlockTransport struct {
	base    http.RoundTripper
	blocked chan struct{}
	release chan struct{}
	once    sync.Once
}

func (t *refreshBlockTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() == "refresh.test" {
		t.once.Do(func() { close(t.blocked) })
		select {
		case <-t.release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	return t.base.RoundTrip(r)
}

// TestStaleFrame covers E19-T5a: a frame is stored as standard Base64 and
// cleared on the runtime clock when its FrameUntil expires, even while the
// provider is blocked waiting for the next portal response; a stale timer
// cannot clear a newer frame; a missing first image leaves the attempt
// pending; and a terminal state clears the image and cannot revive it.
func TestStaleFrame(t *testing.T) {
	t.Run("expired image is cleared while the next response is blocked", func(t *testing.T) {
		p := fakeportal.New(t)
		def := newTestService(p)
		dataURI, _ := testFrameImage(t, false)
		blocked := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
		defer releaseNow()
		tr := &refreshBlockTransport{base: p.Transport(), blocked: blocked, release: release}

		shown := make(chan error, 1)
		prov := frameScriptProvider{
			offers: []authn.Offer{{
				Binding: "govsso", Provider: "frame",
				Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRPNG,
			}},
			script: func(ctx context.Context, rt authn.Runtime) error {
				err := rt.Show(authn.Prompt{
					Surface:    authn.SurfaceQRPNG,
					PNGDataURI: dataURI,
					FrameUntil: rt.Now().Add(2 * time.Second),
				})
				shown <- err
				if err != nil {
					return err
				}
				_, rerr := rt.Request(ctx, authn.Request{Route: "refresh", URL: "https://refresh.test/refresh"})
				return rerr
			},
		}
		rule := []authn.OriginRule{{
			Origin:           "https://refresh.test",
			Routes:           []authn.Route{{Key: "refresh", Method: http.MethodGet, Path: "/refresh"}},
			AllowRedirectGET: true,
		}}
		c := newFrameCore(t, p, def, frameLoginBinding(prov, rule), tr)
		if _, err := c.BeginLogin(runService, qrLogin); err != nil {
			t.Fatalf("BeginLogin returned an error: %v", err)
		}
		select {
		case err := <-shown:
			if err != nil {
				t.Fatalf("Show refused a valid PNG frame: %v", err)
			}
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("the provider never showed its first frame")
		}
		view := storedLoginView(t, c)
		if view.State != loginStatePending || view.Revision != 1 {
			t.Fatalf("the first frame left state %q revision %d, want pending revision 1",
				view.State, view.Revision)
		}
		assertFramePixels(t, view.QRPNG, false)
		select {
		case <-blocked:
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("the refresh request never reached the blocked transport")
		}
		p.Clock.WaitWaiters(t, 2) // the deadline watcher and the frame watcher

		p.Clock.Advance(3 * time.Second)
		fakeportal.Eventually(t, func() bool { return storedLoginView(t, c).QRPNG == "" })
		view = storedLoginView(t, c)
		if view.State != loginStatePending || view.Error != "" {
			t.Fatalf("clearing an expired frame changed the attempt to state %q", view.State)
		}
		if view.Revision != 1 {
			t.Fatalf("clearing an expired frame advanced the stage revision to %d, want 1", view.Revision)
		}
		if got := loginOf(c).QRPNG; got != "" {
			t.Fatal("the login view still returned the expired image")
		}
		releaseNow()
	})

	t.Run("a stale fire does not clear a newer frame", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		rec := &promptRecorder{}
		rt := newShowRuntime(t, clock, nil, rec.show)
		data1, _ := testFrameImage(t, false)
		data2, _ := testFrameImage(t, true)
		if err := rt.Show(authn.Prompt{
			Surface:    authn.SurfaceQRPNG,
			PNGDataURI: data1,
			FrameUntil: clock.Now().Add(2 * time.Second),
		}); err != nil {
			t.Fatalf("Show refused the first PNG frame: %v", err)
		}
		prompts := rec.snapshot()
		if len(prompts) != 1 {
			t.Fatal("the first frame was not delivered")
		}
		assertFramePixels(t, prompts[0].PNGDataURI, false)
		clock.WaitWaiters(t, 2) // the deadline watcher and the first frame watcher
		clock.Advance(time.Second)
		if err := rt.Show(authn.Prompt{
			Surface:    authn.SurfaceQRPNG,
			PNGDataURI: data2,
			FrameUntil: clock.Now().Add(4 * time.Second),
		}); err != nil {
			t.Fatalf("Show refused the second PNG frame: %v", err)
		}
		prompts = rec.snapshot()
		if len(prompts) != 2 {
			t.Fatal("the second frame was not delivered")
		}
		assertFramePixels(t, prompts[1].PNGDataURI, true)
		// The first frame's FrameUntil (2s) passes while the second frame
		// (5s) is still fresh: its stale timer must do nothing.
		clock.WaitWaiters(t, 3) // the deadline watcher and both frame watchers
		clock.Advance(2 * time.Second)
		fakeportal.Never(t, func() bool { return rec.count() > 2 })
		// Passing the second FrameUntil clears it exactly once.
		clock.Advance(3 * time.Second)
		fakeportal.Eventually(t, func() bool { return rec.count() == 3 })
		cleared := rec.snapshot()[2]
		if cleared.Surface != authn.SurfaceQRPNG || cleared.PNGDataURI != "" ||
			cleared.DeviceLink != "" || cleared.ControlCode != "" {
			t.Fatal("the expired frame was not retired by a clearing prompt")
		}
	})

	t.Run("a missing first image remains pending", func(t *testing.T) {
		p := fakeportal.New(t)
		def := newTestService(p)
		shown := make(chan error, 1)
		prov := frameScriptProvider{
			offers: []authn.Offer{{
				Binding: "govsso", Provider: "frame",
				Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRPNG,
			}},
			script: func(ctx context.Context, rt authn.Runtime) error {
				err := rt.Show(authn.Prompt{Surface: authn.SurfaceQRPNG})
				shown <- err
				return err
			},
		}
		c := newFrameCore(t, p, def, frameLoginBinding(prov, nil), nil)
		if _, err := c.BeginLogin(runService, qrLogin); err != nil {
			t.Fatalf("BeginLogin returned an error: %v", err)
		}
		select {
		case err := <-shown:
			if err != nil {
				t.Fatalf("Show refused a missing first image: %v", err)
			}
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("the provider never reported its missing first image")
		}
		view := storedLoginView(t, c)
		if view.State != loginStatePending || view.Error != "" || view.QRPNG != "" {
			t.Fatalf("a missing first image left state %q error %q, want pending with no image",
				view.State, view.Error)
		}
		if view.Revision != 1 {
			t.Fatalf("a missing first image moved the attempt to revision %d, want 1", view.Revision)
		}
	})

	t.Run("terminal state clears the frame", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		rec := &promptRecorder{}
		rt := newShowRuntime(t, clock, nil, rec.show)
		data, _ := testFrameImage(t, false)
		if err := rt.Show(authn.Prompt{
			Surface:    authn.SurfaceQRPNG,
			PNGDataURI: data,
			FrameUntil: clock.Now().Add(2 * time.Minute),
		}); err != nil {
			t.Fatalf("Show refused a valid PNG frame: %v", err)
		}
		prompts := rec.snapshot()
		if len(prompts) != 1 {
			t.Fatal("the frame was not delivered")
		}
		assertFramePixels(t, prompts[0].PNGDataURI, false)
		rt.Close()
		prompts = rec.snapshot()
		if len(prompts) != 2 {
			t.Fatalf("closing the runtime delivered %d prompt(s), want the frame and its clearing", len(prompts))
		}
		if prompts[1].PNGDataURI != "" || prompts[1].DeviceLink != "" || prompts[1].ControlCode != "" {
			t.Fatal("closing the runtime did not clear the frame")
		}
		if err := rt.Show(authn.Prompt{
			Surface:    authn.SurfaceQRPNG,
			PNGDataURI: data,
			FrameUntil: clock.Now().Add(time.Minute),
		}); !errors.Is(err, errLoginRuntimeOver) {
			t.Fatalf("Show after close returned %v, want %v", err, errLoginRuntimeOver)
		}
		if rec.count() != 2 {
			t.Fatal("a prompt after close revived the image")
		}
	})

	t.Run("an advance during timer registration does not postpone expiry", func(t *testing.T) {
		cases := []struct {
			name    string
			advance time.Duration
			later   time.Duration
		}{
			{"immediate expiry", 2 * time.Second, 0},
			{"partial advance", time.Second, time.Second},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				clock := newFrameRegistrationClock(tc.advance)
				rec := &promptRecorder{}
				rt := newShowRuntime(t, clock, nil, rec.show)
				data, _ := testFrameImage(t, false)
				if err := rt.Show(authn.Prompt{
					Surface:    authn.SurfaceQRPNG,
					PNGDataURI: data,
					FrameUntil: clock.Now().Add(2 * time.Second),
				}); err != nil {
					t.Fatalf("Show refused a valid PNG frame: %v", err)
				}
				select {
				case <-clock.applied:
				case <-time.After(fakeportal.WaitLimit):
					t.Fatal("the frame watcher never registered its timer")
				}
				if tc.later > 0 {
					clock.Advance(tc.later)
				}
				fakeportal.Eventually(t, func() bool { return rec.count() >= 2 })
				prompts := rec.snapshot()
				if len(prompts) != 2 {
					t.Fatalf("delivered %d prompt(s), want the frame and its clearing", len(prompts))
				}
				assertFramePixels(t, prompts[0].PNGDataURI, false)
				cleared := prompts[1]
				if cleared.PNGDataURI != "" || cleared.DeviceLink != "" || cleared.ControlCode != "" {
					t.Fatal("the expired frame was not cleared")
				}
			})
		}
	})
}

// TestFirstHop403RetriedOnce checks the one retry of an attempt's first
// request: a first-hop answer of 403 with text/html is repeated once after a
// second on the injected clock, and a second 403 ends the step with no third
// request.
func TestFirstHop403RetriedOnce(t *testing.T) {
	t.Run("403 then 302 goes on", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		var startRequests atomic.Int32
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/start":
				if startRequests.Add(1) == 1 {
					return runtimeReply(http.StatusForbidden, "text/html; charset=utf-8",
						[]byte("<html>denied</html>"), nil), nil
				}
				return runtimeReply(http.StatusFound, "text/html", nil,
					http.Header{"Location": []string{"/landed"}}), nil
			case "/landed":
				return runtimeReply(http.StatusOK, "text/html", []byte("<html>ok</html>"), nil), nil
			}
			return nil, errors.New("scriptedTransport: unexpected path")
		}}
		rt := newRuntimeForTest(t, clock, tr, nil, nil)
		if err := rt.approveStart("https://portal.test/start"); err != nil {
			t.Fatalf("approveStart returned an error: %v", err)
		}

		type answer struct {
			reply authn.Reply
			err   error
		}
		done := make(chan answer, 1)
		go func() {
			reply, err := rt.Request(context.Background(), authn.Request{
				URL:    "https://portal.test/start",
				Follow: true,
			})
			done <- answer{reply: reply, err: err}
		}()

		select {
		case res := <-done:
			t.Fatalf("the first 403 was not retried: the call ended with status %d and error %v", res.reply.Status, res.err)
		case <-time.After(50 * time.Millisecond):
		}
		clock.WaitWaiters(t, 2) // the attempt deadline and the one-second retry
		clock.Advance(999 * time.Millisecond)
		fakeportal.Never(t, func() bool { return len(tr.recorded()) > 1 })
		if got := len(tr.recorded()); got != 1 {
			t.Fatalf("the runtime retried after 999 ms: %d request(s), want 1", got)
		}
		clock.Advance(time.Millisecond)

		var res answer
		select {
		case res = <-done:
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("the retried request did not finish after the clock advanced")
		}
		if res.err != nil {
			t.Fatalf("the retried attempt failed: %v", res.err)
		}
		if res.reply.Status != http.StatusOK {
			t.Fatalf("the retried chain ended with status %d, want 200", res.reply.Status)
		}
		if res.reply.URL != "https://portal.test/landed" {
			t.Fatalf("the retried chain ended at %q, want the landing URL", res.reply.URL)
		}
		if got := startRequests.Load(); got != 2 {
			t.Fatalf("the first hop was sent %d time(s), want 2", got)
		}
		if got := len(tr.recorded()); got != 3 {
			t.Fatalf("the chain sent %d request(s), want the retry and the landing", got)
		}
	})

	t.Run("403 twice fails", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		var requests atomic.Int32
		tr := &scriptedTransport{handle: func(*http.Request) (*http.Response, error) {
			requests.Add(1)
			return runtimeReply(http.StatusForbidden, "text/html; charset=utf-8",
				[]byte("<html>denied</html>"), nil), nil
		}}
		routes := []authn.Route{{Key: "hop", Method: http.MethodGet, Path: "/auth/hop"}}
		rt := newRuntimeForTest(t, clock, tr, routes, nil)

		done := make(chan error, 1)
		go func() {
			var out map[string]string
			done <- rt.JSON(context.Background(), "hop", nil, &out)
		}()

		select {
		case err := <-done:
			t.Fatalf("the first 403 was not retried: the call ended after %d request(s) with error %v", requests.Load(), err)
		case <-time.After(50 * time.Millisecond):
		}
		clock.WaitWaiters(t, 2) // the attempt deadline and the one-second retry
		clock.Advance(999 * time.Millisecond)
		fakeportal.Never(t, func() bool { return requests.Load() > 1 })
		if got := requests.Load(); got != 1 {
			t.Fatalf("the runtime retried after 999 ms: %d request(s), want 1", got)
		}
		clock.Advance(time.Millisecond)

		var err error
		select {
		case err = <-done:
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("the retried request did not finish after the clock advanced")
		}
		if !errors.Is(err, errLoginRuntimeStatus) {
			t.Fatalf("two 403 answers returned %v, want the fixed status failure", err)
		}
		if got := requests.Load(); got != 2 {
			t.Fatalf("two 403 answers sent %d request(s), want exactly 2", got)
		}
	})
}

// TestLaterHop403NotRetried checks that the retry belongs to the first request
// of an attempt only: a control runtime retries a first-hop 403 text/html
// answer, and a 403 text/html answer on a later hop of another runtime is not
// repeated and waits on no clock.
func TestLaterHop403NotRetried(t *testing.T) {
	controlClock := fakeportal.NewFakeClock(runtimeBaseTime)
	var controlCount atomic.Int32
	control := &scriptedTransport{handle: func(*http.Request) (*http.Response, error) {
		if controlCount.Add(1) == 1 {
			return runtimeReply(http.StatusForbidden, "text/html", []byte("<html>denied</html>"), nil), nil
		}
		return runtimeReply(http.StatusOK, "text/html", []byte("<html>ok</html>"), nil), nil
	}}
	crt := newRuntimeForTest(t, controlClock, control, nil, nil)
	if err := crt.approveStart("https://portal.test/start"); err != nil {
		t.Fatalf("approveStart returned an error: %v", err)
	}
	cdone := make(chan error, 1)
	go func() {
		_, err := crt.Request(context.Background(), authn.Request{
			URL:    "https://portal.test/start",
			Follow: true,
		})
		cdone <- err
	}()
	select {
	case err := <-cdone:
		t.Fatalf("the first-hop control was not retried: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	controlClock.WaitWaiters(t, 2) // the attempt deadline and the one-second retry
	controlClock.Advance(999 * time.Millisecond)
	fakeportal.Never(t, func() bool { return controlCount.Load() > 1 })
	if got := controlCount.Load(); got != 1 {
		t.Fatalf("the control retried after 999 ms: %d request(s), want 1", got)
	}
	controlClock.Advance(time.Millisecond)
	select {
	case err := <-cdone:
		if err != nil {
			t.Fatalf("the first-hop control failed: %v", err)
		}
	case <-time.After(fakeportal.WaitLimit):
		t.Fatal("the first-hop control did not finish after the clock advanced")
	}
	if got := controlCount.Load(); got != 2 {
		t.Fatalf("a first-hop 403 HTML answer sent %d request(s), want 2", got)
	}

	clock := fakeportal.NewFakeClock(runtimeBaseTime)
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/start":
			return runtimeReply(http.StatusFound, "text/html", nil,
				http.Header{"Location": []string{"/second"}}), nil
		case "/second":
			return runtimeReply(http.StatusForbidden, "text/html", []byte("<html>denied</html>"), nil), nil
		}
		return nil, errors.New("scriptedTransport: unexpected path")
	}}
	rt := newRuntimeForTest(t, clock, tr, nil, nil)
	if err := rt.approveStart("https://portal.test/start"); err != nil {
		t.Fatalf("approveStart returned an error: %v", err)
	}
	type answer struct {
		reply authn.Reply
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		reply, err := rt.Request(context.Background(), authn.Request{
			URL:    "https://portal.test/start",
			Follow: true,
		})
		done <- answer{reply: reply, err: err}
	}()
	fakeportal.Eventually(t, func() bool { return len(tr.recorded()) == 2 })
	select {
	case res := <-done:
		if res.err != nil {
			t.Fatalf("the later-hop request failed: %v", res.err)
		}
		if res.reply.Status != http.StatusForbidden {
			t.Fatalf("the later hop answered %d, want 403", res.reply.Status)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("the runtime waited after a later hop's 403 HTML answer; only the first request is retried")
	}
	if got := len(tr.recorded()); got != 2 {
		t.Fatalf("a later-hop 403 HTML answer sent %d request(s), want 2", got)
	}
}

// TestLoginBlockedOversizedChallenge checks that the attempt runtime checks
// cf-mitigated immediately and classifies the bounded decoded body prefix
// before returning a body-limit or image validation error.
func TestLoginBlockedOversizedChallenge(t *testing.T) {
	t.Run("portal json header before body limit", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		h := http.Header{}
		h.Set("Cf-Mitigated", "challenge")
		h.Set("Cf-Ray", "ray-runtime-json-header")
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			return runtimeReply(http.StatusTooManyRequests, "application/json",
				bytes.Repeat([]byte("j"), loginSmallJSONBodyLimit+1), h), nil
		}}
		rt := newRuntimeForTest(t, clock, tr,
			[]authn.Route{{Key: "big", Method: http.MethodGet, Path: "/portal/big"}}, nil)
		var out map[string]any
		err := rt.JSON(context.Background(), "big", nil, &out)
		if !errors.Is(err, errLoginRuntimeBlocked) {
			t.Fatalf("an oversized cf-mitigated JSON answer returned %v, want the blocked error", err)
		}
	})

	t.Run("portal json oversized page", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		body := append([]byte(blockChallengePage), bytes.Repeat([]byte("j"), loginSmallJSONBodyLimit)...)
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			return runtimeReply(http.StatusTooManyRequests, "text/html; charset=utf-8", body, nil), nil
		}}
		rt := newRuntimeForTest(t, clock, tr,
			[]authn.Route{{Key: "big", Method: http.MethodGet, Path: "/portal/big"}}, nil)
		var out map[string]any
		err := rt.JSON(context.Background(), "big", nil, &out)
		if !errors.Is(err, errLoginRuntimeBlocked) {
			t.Fatalf("an oversized challenge JSON answer returned %v, want the blocked error", err)
		}
	})

	t.Run("auth oversized page before html limit", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		body := append([]byte(blockChallengePage), bytes.Repeat([]byte("h"), loginHTMLBodyLimit)...)
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			return runtimeReply(http.StatusTooManyRequests, "text/html; charset=utf-8", body, nil), nil
		}}
		rt := newRuntimeForTest(t, clock, tr, nil,
			taraRule(authn.Route{Key: "big", Method: http.MethodGet, Path: "/auth/big"}))
		_, err := rt.Request(context.Background(), authn.Request{Route: "big", URL: "https://tara.test/auth/big"})
		if !errors.Is(err, errLoginRuntimeBlocked) {
			t.Fatalf("an oversized auth challenge page returned %v, want the blocked error", err)
		}
	})

	t.Run("auth header before image validation", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		h := http.Header{}
		h.Set("Cf-Mitigated", "challenge")
		h.Set("Cf-Ray", "ray-runtime-image-header")
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			return runtimeReply(http.StatusForbidden, "image/svg+xml", []byte("<svg/>"), h), nil
		}}
		rt := newRuntimeForTest(t, clock, tr, nil,
			taraRule(authn.Route{Key: "svg", Method: http.MethodGet, Path: "/auth/svg"}))
		_, err := rt.Request(context.Background(), authn.Request{Route: "svg", URL: "https://tara.test/auth/svg"})
		if !errors.Is(err, errLoginRuntimeBlocked) {
			t.Fatalf("a cf-mitigated image answer returned %v, want the blocked error", err)
		}
	})
}

// TestFirstHopGzipBlockLoggedOnce checks that the first-hop retry scans the
// bounded decoded prefix of a gzip-encoded challenge page without
// cf-mitigated, still retries once, and logs that block exactly once.
func TestFirstHopGzipBlockLoggedOnce(t *testing.T) {
	clock := fakeportal.NewFakeClock(runtimeBaseTime)
	sink := &logSink{}
	gzipPage := gzipped(t, []byte(blockChallengePage))
	var starts atomic.Int32
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/start":
			if starts.Add(1) == 1 {
				h := http.Header{}
				h.Set("Content-Encoding", "gzip")
				h.Set("Cf-Ray", "ray-gzip-first")
				return runtimeReply(http.StatusForbidden, "text/html; charset=utf-8", gzipPage, h), nil
			}
			return runtimeReply(http.StatusFound, "text/html", nil,
				http.Header{"Location": []string{"/landed"}}), nil
		case "/landed":
			return runtimeReply(http.StatusOK, "text/html", []byte("<html>ok</html>"), nil), nil
		default:
			return nil, errors.New("scriptedTransport: unexpected path")
		}
	}}
	rt, err := newLoginRuntime(context.Background(), loginRuntimeConfig{
		Clock:        clock,
		Logger:       slog.New(sink),
		Service:      "test",
		Jar:          NewJar(clock.Now, false),
		Transport:    tr,
		PortalOrigin: "https://portal.test",
	})
	if err != nil {
		t.Fatalf("newLoginRuntime returned an error: %v", err)
	}
	t.Cleanup(rt.Close)
	if err := rt.approveStart("https://portal.test/start"); err != nil {
		t.Fatalf("approveStart returned an error: %v", err)
	}

	type answer struct {
		reply authn.Reply
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		reply, err := rt.Request(context.Background(), authn.Request{
			URL:    "https://portal.test/start",
			Follow: true,
		})
		done <- answer{reply: reply, err: err}
	}()
	select {
	case res := <-done:
		t.Fatalf("the first-hop gzip challenge was not retried: status %d, error %v", res.reply.Status, res.err)
	case <-time.After(50 * time.Millisecond):
	}
	clock.WaitWaiters(t, 2)
	clock.Advance(time.Second)

	var res answer
	select {
	case res = <-done:
	case <-time.After(fakeportal.WaitLimit):
		t.Fatal("the retried request did not finish after the clock advanced")
	}
	if res.err != nil {
		t.Fatalf("a first-hop gzip challenge whose retry succeeded failed: %v", res.err)
	}
	if res.reply.Status != http.StatusOK {
		t.Fatalf("the retried chain ended with status %d, want %d", res.reply.Status, http.StatusOK)
	}
	if got := starts.Load(); got != 2 {
		t.Fatalf("the first hop was sent %d time(s), want the retry once", got)
	}
	recs := sink.withMessage(wantBlockLogMessage)
	if len(recs) != 1 {
		t.Fatalf("the gzip challenge was logged %d time(s), want exactly 1", len(recs))
	}
	assertBlockLogRecord(t, recs[0], "test", "portal.test", "/redacted", http.StatusForbidden, "present")
}

// TestProviderRouteTemplateSubstitution checks that a keyed provider route
// template receives each PathArg in exactly one whole segment, that the
// runtime encodes the keyed Query, that the method comes only from the
// declared route, and that a request body reaches a POST route unchanged.
func TestProviderRouteTemplateSubstitution(t *testing.T) {
	clock := fakeportal.NewFakeClock(runtimeBaseTime)
	var gotMethod, gotURL, gotBody, gotHeader string
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		gotMethod = r.Method
		gotURL = r.URL.String()
		gotHeader = r.Header.Get("X-Requested-With")
		gotBody = ""
		if r.Body != nil {
			b, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, errors.New("scriptedTransport: unreadable body")
			}
			gotBody = string(b)
		}
		return runtimeReply(http.StatusOK, "application/json", []byte(`{"ok":true}`), nil), nil
	}}
	rules := taraRule(
		authn.Route{Key: "config", Method: "GET", Path: "/auth/{token}"},
		authn.Route{Key: "start", Method: "POST", Path: "/api/authentication/{token}/smartid"},
		authn.Route{Key: "start-html", Method: "POST", Path: "/api/authentication/{token}/smartid-html"},
		authn.Route{Key: "status", Method: "GET", Path: "/api/authentication/{token}/smartid/status"},
		authn.Route{Key: "status-html", Method: "GET", Path: "/api/authentication/{token}/smartid-status-html"},
	)
	rt := newRuntimeForTest(t, clock, tr, nil, rules)
	ctx := context.Background()

	reply, err := rt.Request(ctx, authn.Request{
		Route:    "config",
		URL:      "https://tara.test",
		PathArgs: map[string]string{"token": "aZ09._~-"},
		Query:    url.Values{"locale": {"et"}, "version": {"2"}},
		Header:   map[string]string{"X-Requested-With": "XMLHttpRequest"},
	})
	if err != nil {
		t.Fatalf("a templated GET route returned an error: %v", err)
	}
	if reply.Status != http.StatusOK {
		t.Fatalf("a templated GET route reported status %d, want %d", reply.Status, http.StatusOK)
	}
	if gotMethod != http.MethodGet {
		t.Errorf("the templated GET route sent method %q, want GET", gotMethod)
	}
	if gotURL != "https://tara.test/auth/aZ09._~-?locale=et&version=2" {
		t.Error("the templated GET route did not substitute the path argument and encode the query")
	}
	if gotHeader != "XMLHttpRequest" {
		t.Error("the templated GET route lost the declared header")
	}

	bodyText := "codeSmartid=60001019906&countrySmartid=ee"
	_, err = rt.Request(ctx, authn.Request{
		Route:    "start",
		URL:      "https://tara.test",
		PathArgs: map[string]string{"token": "tok-123"},
		Header:   map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
		Body:     []byte(bodyText),
	})
	if err != nil {
		t.Fatalf("a templated POST route returned an error: %v", err)
	}
	if gotMethod != http.MethodPost {
		t.Errorf("the templated POST route sent method %q, want POST", gotMethod)
	}
	if gotURL != "https://tara.test/api/authentication/tok-123/smartid" {
		t.Error("the templated POST route did not substitute its path argument")
	}
	if gotBody != bodyText {
		t.Error("the templated POST route did not forward its body unchanged")
	}

	_, err = rt.Request(ctx, authn.Request{
		Route:    "status",
		URL:      "https://tara.test",
		PathArgs: map[string]string{"token": "tok-123"},
	})
	if err != nil {
		t.Fatalf("a templated status route returned an error: %v", err)
	}
	if gotMethod != http.MethodGet {
		t.Errorf("the templated status route sent method %q, want GET", gotMethod)
	}
	if gotURL != "https://tara.test/api/authentication/tok-123/smartid/status" {
		t.Error("the templated status route did not substitute its path argument")
	}

	// A value in a template segment is always redacted from the loggable step,
	// even when it happens to equal a literal segment of the route.
	if _, err := rt.Request(ctx, authn.Request{
		Route:    "config",
		URL:      "https://tara.test",
		PathArgs: map[string]string{"token": "auth"},
	}); err != nil {
		t.Fatalf("a templated route with a literal-looking value returned an error: %v", err)
	}
	step, _ := rt.lastHTTPStep()
	if step != "tara.test/auth/redacted" {
		t.Error("the loggable step did not redact the templated path segment")
	}
}

// TestProviderRouteTemplateRefusedValues checks that every unacceptable path
// argument value, and every missing or extra argument name, is refused before
// transport with a fixed error that never echoes the value. It also checks
// that malformed route templates are refused at declaration time.
func TestProviderRouteTemplateRefusedValues(t *testing.T) {
	clock := fakeportal.NewFakeClock(runtimeBaseTime)
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		return runtimeReply(http.StatusOK, "application/json", []byte(`{}`), nil), nil
	}}
	rules := taraRule(authn.Route{Key: "config", Method: "GET", Path: "/auth/{token}"})
	rt := newRuntimeForTest(t, clock, tr, nil, rules)
	ctx := context.Background()

	badValues := []struct {
		label string
		value string
	}{
		{"empty", ""},
		{"slash", "a/b"},
		{"backslash", `a\b`},
		{"percent", "a%2F"},
		{"question", "a?x"},
		{"hash", "a#y"},
		{"dot dot", ".."},
		{"embedded dot dot", "a..b"},
		{"dot", "."},
		{"space", "a b"},
		{"newline", "a\nb"},
		{"colon", "a:b"},
		{"plus", "a+b"},
		{"non ascii", "ä"},
		{"oversized", strings.Repeat("a", 257)},
	}
	for _, tc := range badValues {
		t.Run(tc.label, func(t *testing.T) {
			before := len(tr.recorded())
			_, err := rt.Request(ctx, authn.Request{
				Route:    "config",
				URL:      "https://tara.test",
				PathArgs: map[string]string{"token": tc.value},
			})
			if !errors.Is(err, errLoginRuntimeRoute) {
				t.Fatalf("a bad path argument value returned %v, want %v", err, errLoginRuntimeRoute)
			}
			if msg := err.Error(); strings.Contains(msg, tc.value) && tc.value != "" {
				t.Error("a refused path argument error echoed the value")
			}
			if got := len(tr.recorded()); got != before {
				t.Errorf("a refused path argument sent %d request(s), want none", got-before)
			}
		})
	}

	argCases := []struct {
		label string
		args  map[string]string
	}{
		{"missing name", nil},
		{"wrong name", map[string]string{"tok": "abc"}},
		{"extra name", map[string]string{"token": "abc", "extra": "x"}},
	}
	for _, tc := range argCases {
		t.Run(tc.label, func(t *testing.T) {
			before := len(tr.recorded())
			_, err := rt.Request(ctx, authn.Request{
				Route:    "config",
				URL:      "https://tara.test",
				PathArgs: tc.args,
			})
			if !errors.Is(err, errLoginRuntimeRoute) {
				t.Fatalf("mismatched path arguments returned %v, want %v", err, errLoginRuntimeRoute)
			}
			if got := len(tr.recorded()); got != before {
				t.Errorf("mismatched path arguments sent %d request(s), want none", got-before)
			}
		})
	}

	// The maximum accepted value size is 256 bytes.
	before := len(tr.recorded())
	if _, err := rt.Request(ctx, authn.Request{
		Route:    "config",
		URL:      "https://tara.test",
		PathArgs: map[string]string{"token": strings.Repeat("a", 256)},
	}); err != nil {
		t.Fatalf("a 256-byte path argument was refused: %v", err)
	}
	if got := len(tr.recorded()); got != before+1 {
		t.Error("a 256-byte path argument did not reach transport once")
	}

	// Malformed templates are refused when the runtime is built.
	for _, path := range []string{"/auth/{token", "/auth/x{token}", "/auth/{}", "/auth/{a}/{a}"} {
		rtBad, err := newLoginRuntime(context.Background(), loginRuntimeConfig{
			Clock: clock, Jar: NewJar(clock.Now, false),
			Transport:      &scriptedTransport{},
			PortalOrigin:   "https://portal.test",
			ProviderRoutes: taraRule(authn.Route{Key: "bad", Method: "GET", Path: path}),
		})
		if err == nil {
			if rtBad != nil {
				rtBad.Close()
			}
			t.Errorf("newLoginRuntime accepted the malformed template path %q", path)
		}
	}
}

// TestProviderRouteTemplateMethodFromRoute checks that a keyed templated
// request takes its method only from the declared route, that a body is
// refused on a GET route before transport, and that a PUT route carries its
// body.
func TestProviderRouteTemplateMethodFromRoute(t *testing.T) {
	clock := fakeportal.NewFakeClock(runtimeBaseTime)
	var gotMethod, gotURL, gotBody string
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		gotMethod = r.Method
		gotURL = r.URL.String()
		gotBody = ""
		if r.Body != nil {
			b, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, errors.New("scriptedTransport: unreadable body")
			}
			gotBody = string(b)
		}
		return runtimeReply(http.StatusOK, "application/json", []byte(`{}`), nil), nil
	}}
	rules := taraRule(
		authn.Route{Key: "config", Method: "GET", Path: "/auth/{token}"},
		authn.Route{Key: "start", Method: "POST", Path: "/api/authentication/{token}/smartid"},
		authn.Route{Key: "put", Method: "PUT", Path: "/api/authentication/{token}/extra"},
	)
	rt := newRuntimeForTest(t, clock, tr, nil, rules)
	ctx := context.Background()

	if _, err := rt.Request(ctx, authn.Request{
		Route: "start", URL: "https://tara.test",
		PathArgs: map[string]string{"token": "tok"},
		Body:     []byte(`{"a":1}`),
	}); err != nil {
		t.Fatalf("a templated POST route returned an error: %v", err)
	}
	if gotMethod != http.MethodPost || gotURL != "https://tara.test/api/authentication/tok/smartid" || gotBody != `{"a":1}` {
		t.Error("the templated POST route did not use the declared method, path and body")
	}

	if _, err := rt.Request(ctx, authn.Request{
		Route: "put", URL: "https://tara.test",
		PathArgs: map[string]string{"token": "tok"},
		Body:     []byte(`{"b":2}`),
	}); err != nil {
		t.Fatalf("a templated PUT route returned an error: %v", err)
	}
	if gotMethod != http.MethodPut || gotURL != "https://tara.test/api/authentication/tok/extra" || gotBody != `{"b":2}` {
		t.Error("the templated PUT route did not use the declared method, path and body")
	}

	before := len(tr.recorded())
	if _, err := rt.Request(ctx, authn.Request{
		Route: "config", URL: "https://tara.test",
		PathArgs: map[string]string{"token": "tok"},
		Body:     []byte("not allowed"),
	}); !errors.Is(err, errLoginRuntimeRequest) {
		t.Fatalf("a body on a templated GET route returned %v, want %v", err, errLoginRuntimeRequest)
	}
	if got := len(tr.recorded()); got != before {
		t.Errorf("a body on a templated GET route reached transport %d time(s)", got-before)
	}
}

// TestProviderRouteTemplateUnkeyedRequestUnchanged checks that unkeyed
// requests on a runtime declaring templated routes keep their exact URL,
// query and approved-start behaviour, refuse the keyed-only fields, and that
// an exact-path keyed route behaves as before.
func TestProviderRouteTemplateUnkeyedRequestUnchanged(t *testing.T) {
	clock := fakeportal.NewFakeClock(runtimeBaseTime)
	var gotMethod, gotURL string
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		gotMethod = r.Method
		gotURL = r.URL.String()
		return runtimeReply(http.StatusOK, "text/html", []byte("<html>ok</html>"), nil), nil
	}}
	rules := taraRule(
		authn.Route{Key: "config", Method: "GET", Path: "/auth/{token}"},
		authn.Route{Key: "exact", Method: "GET", Path: "/auth/exact"},
	)
	rt := newRuntimeForTest(t, clock, tr, nil, rules)
	ctx := context.Background()

	startURL := "https://portal.test/auth/plain?x=1"
	if err := rt.approveStart(startURL); err != nil {
		t.Fatalf("approving the unkeyed start returned an error: %v", err)
	}
	if _, err := rt.Request(ctx, authn.Request{URL: startURL, Follow: true}); err != nil {
		t.Fatalf("the approved unkeyed start returned an error: %v", err)
	}
	if gotMethod != http.MethodGet || gotURL != startURL {
		t.Error("an unkeyed request did not keep its exact URL, query and GET method")
	}

	before := len(tr.recorded())
	if _, err := rt.Request(ctx, authn.Request{
		URL:      startURL,
		PathArgs: map[string]string{"token": "abc"},
	}); !errors.Is(err, errLoginRuntimeURL) {
		t.Fatalf("an unkeyed request with path arguments returned %v, want %v", err, errLoginRuntimeURL)
	}
	if _, err := rt.Request(ctx, authn.Request{
		URL:   startURL,
		Query: url.Values{"a": {"b"}},
	}); !errors.Is(err, errLoginRuntimeURL) {
		t.Fatalf("an unkeyed request with a keyed query returned %v, want %v", err, errLoginRuntimeURL)
	}
	if got := len(tr.recorded()); got != before {
		t.Errorf("refused unkeyed requests reached transport %d time(s)", got-before)
	}

	exactURL := "https://tara.test/auth/exact?keep=1"
	if _, err := rt.Request(ctx, authn.Request{Route: "exact", URL: exactURL}); err != nil {
		t.Fatalf("an exact-path keyed route returned an error: %v", err)
	}
	if gotMethod != http.MethodGet || gotURL != exactURL {
		t.Error("an exact-path keyed route did not keep its exact URL and query")
	}

	before = len(tr.recorded())
	if _, err := rt.Request(ctx, authn.Request{
		Route:    "exact",
		URL:      exactURL,
		PathArgs: map[string]string{"token": "abc"},
	}); !errors.Is(err, errLoginRuntimeRoute) {
		t.Fatalf("an exact-path keyed route with path arguments returned %v, want %v", err, errLoginRuntimeRoute)
	}
	if got := len(tr.recorded()); got != before {
		t.Errorf("an exact-path keyed route with path arguments reached transport %d time(s)", got-before)
	}
}

// TestProviderRouteHTMLBodyLimit checks that only a provider GET route
// declared HTML gets the 1 MiB HTML limit (the Dokobit form config route),
// while the JSON limits of the start and status routes remain 64 KiB even
// when their oversized answers are labelled text/html. Unrelated HTML POST
// declarations are refused by the runtime.
func TestProviderRouteHTMLBodyLimit(t *testing.T) {
	clock := fakeportal.NewFakeClock(runtimeBaseTime)
	htmlUnder := bytes.Repeat([]byte("h"), 100<<10)
	htmlOver := bytes.Repeat([]byte("h"), loginHTMLBodyLimit+1)
	jsonOver := bytes.Repeat([]byte("j"), loginSmallJSONBodyLimit+1)
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/auth/tok":
			return runtimeReply(http.StatusOK, "text/html; charset=utf-8", htmlUnder, nil), nil
		case "/auth/tok-over":
			return runtimeReply(http.StatusOK, "text/html", htmlOver, nil), nil
		case "/api/authentication/tok/smartid":
			return runtimeReply(http.StatusOK, "application/json", jsonOver, nil), nil
		case "/api/authentication/tok/smartid-html":
			return runtimeReply(http.StatusOK, "text/html", htmlUnder, nil), nil
		case "/api/authentication/tok/smartid/status":
			return runtimeReply(http.StatusOK, "application/json", jsonOver, nil), nil
		case "/api/authentication/tok/smartid-status-html":
			return runtimeReply(http.StatusOK, "text/html", htmlUnder, nil), nil
		default:
			return nil, errors.New("scriptedTransport: unexpected path")
		}
	}}
	rules := taraRule(
		authn.Route{Key: "config", Method: "GET", Path: "/auth/{token}", HTML: true},
		authn.Route{Key: "start", Method: "POST", Path: "/api/authentication/{token}/smartid"},
		authn.Route{Key: "start-html", Method: "POST", Path: "/api/authentication/{token}/smartid-html"},
		authn.Route{Key: "status", Method: "GET", Path: "/api/authentication/{token}/smartid/status"},
		authn.Route{Key: "status-html", Method: "GET", Path: "/api/authentication/{token}/smartid-status-html"},
	)
	rt := newRuntimeForTest(t, clock, tr, nil, rules)
	ctx := context.Background()

	reply, err := rt.Request(ctx, authn.Request{
		Route: "config", URL: "https://tara.test",
		PathArgs: map[string]string{"token": "tok"},
	})
	if err != nil {
		t.Fatalf("a declared HTML config reply past the small JSON limit returned an error: %v", err)
	}
	if len(reply.Body) != len(htmlUnder) {
		t.Errorf("the declared HTML config reply has %d bytes, want %d", len(reply.Body), len(htmlUnder))
	}
	if _, err := rt.Request(ctx, authn.Request{
		Route: "config", URL: "https://tara.test",
		PathArgs: map[string]string{"token": "tok-over"},
	}); !errors.Is(err, errLoginRuntimeBody) {
		t.Fatalf("a declared HTML config reply past the HTML limit returned %v, want %v", err, errLoginRuntimeBody)
	}
	if _, err := rt.Request(ctx, authn.Request{
		Route: "start", URL: "https://tara.test",
		PathArgs: map[string]string{"token": "tok"},
		Body:     []byte("codeSmartid=60001019906&countrySmartid=ee"),
	}); !errors.Is(err, errLoginRuntimeBody) {
		t.Fatalf("a keyed start JSON reply past the small JSON limit returned %v, want %v", err, errLoginRuntimeBody)
	}
	if _, err := rt.Request(ctx, authn.Request{
		Route: "start-html", URL: "https://tara.test",
		PathArgs: map[string]string{"token": "tok"},
		Body:     []byte("codeSmartid=60001019906&countrySmartid=ee"),
	}); !errors.Is(err, errLoginRuntimeBody) {
		t.Fatalf("a keyed POST text/html reply past the small JSON limit returned %v, want %v", err, errLoginRuntimeBody)
	}
	if _, err := rt.Request(ctx, authn.Request{
		Route: "status", URL: "https://tara.test",
		PathArgs: map[string]string{"token": "tok"},
	}); !errors.Is(err, errLoginRuntimeBody) {
		t.Fatalf("a keyed status JSON reply past the small JSON limit returned %v, want %v", err, errLoginRuntimeBody)
	}
	if _, err := rt.Request(ctx, authn.Request{
		Route: "status-html", URL: "https://tara.test",
		PathArgs: map[string]string{"token": "tok"},
	}); !errors.Is(err, errLoginRuntimeBody) {
		t.Fatalf("a keyed GET text/html reply past the small JSON limit returned %v, want %v", err, errLoginRuntimeBody)
	}
	rejected := []struct {
		name   string
		origin string
		route  authn.Route
	}{
		{"an unrelated POST HTML origin", "https://tara.test", authn.Route{Key: "init", Method: http.MethodPost, Path: "/auth/init", HTML: true}},
		{"an approved TARA path on another origin", "https://tara.test", authn.Route{Key: "accept", Method: http.MethodPost, Path: "/auth/accept", HTML: true}},
		{"an approved TARA origin with a wrong path", "https://tara.ria.ee", authn.Route{Key: "accept", Method: http.MethodPost, Path: "/auth/other", HTML: true}},
		{"an approved TARA origin with a wrong key", "https://tara.ria.ee", authn.Route{Key: "other", Method: http.MethodPost, Path: "/auth/accept", HTML: true}},
		{"an approved TARA origin with a mismatched key and path", "https://tara.ria.ee", authn.Route{Key: "qr-init", Method: http.MethodPost, Path: "/auth/accept", HTML: true}},
		{"an HTML PUT route", "https://tara.ria.ee", authn.Route{Key: "accept", Method: http.MethodPut, Path: "/auth/accept", HTML: true}},
	}
	for _, tc := range rejected {
		rtBad, err := newLoginRuntime(context.Background(), loginRuntimeConfig{
			Clock: clock, Jar: NewJar(clock.Now, false),
			Transport:    &scriptedTransport{},
			PortalOrigin: "https://portal.test",
			ProviderRoutes: []authn.OriginRule{{
				Origin: tc.origin, Routes: []authn.Route{tc.route}, AllowRedirectGET: true,
			}},
		})
		if err == nil {
			if rtBad != nil {
				rtBad.Close()
			}
			t.Errorf("newLoginRuntime accepted %s", tc.name)
		}
	}
}

// TestGovSSORouteHTMLBodyLimit checks the declared GovSSO routes through the
// real attempt runtime: the QR init, Mobile-ID init and shared accept pages
// may pass 64 KiB up to the 1 MiB HTML limit and refuse a byte more, while
// the JSON polls and ID-card steps keep the 64 KiB limit.
func TestGovSSORouteHTMLBodyLimit(t *testing.T) {
	clock := fakeportal.NewFakeClock(runtimeBaseTime)
	htmlUnder := bytes.Repeat([]byte("h"), 100<<10)
	htmlOver := bytes.Repeat([]byte("h"), loginHTMLBodyLimit+1)
	jsonOver := bytes.Repeat([]byte("j"), loginSmallJSONBodyLimit+1)
	var overHTML bool
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/auth/sid/qr-code/init", "/auth/mid/init", "/auth/accept":
			body := htmlUnder
			if overHTML {
				body = htmlOver
			}
			return runtimeReply(http.StatusOK, "text/html; charset=utf-8", body, nil), nil
		case "/auth/sid/qr-code/poll", "/auth/mid/poll", "/auth/id/init", "/auth/id/login":
			return runtimeReply(http.StatusOK, "application/json", jsonOver, nil), nil
		default:
			return nil, errors.New("scriptedTransport: unexpected path")
		}
	}}
	b := govsso.Bind(govsso.Config{
		Start:     func() string { return "https://portal.test/login" },
		ViaGovSSO: true,
	})
	cardRoutes, ok := b.Provider.(interface{ LocalCardRoutes() []authn.Route })
	if !ok {
		t.Fatal("the GovSSO provider does not expose its ID-card routes")
	}
	originRule := b.ProviderRoutes[0]
	routes := append([]authn.Route(nil), originRule.Routes...)
	routes = append(routes, cardRoutes.LocalCardRoutes()...)
	rules := []authn.OriginRule{{Origin: originRule.Origin, Routes: routes, AllowRedirectGET: originRule.AllowRedirectGET}}
	rt := newRuntimeForTest(t, clock, tr, nil, rules)
	ctx := context.Background()

	pageRequests := []struct{ route, method, path string }{
		{"qr-init", http.MethodPost, "/auth/sid/qr-code/init"},
		{"mid-init", http.MethodPost, "/auth/mid/init"},
		{"accept", http.MethodPost, "/auth/accept"},
	}
	for _, req := range pageRequests {
		q := authn.Request{Route: req.route, URL: "https://tara.ria.ee" + req.path}
		if req.method == http.MethodPost {
			q.Body = []byte("_csrf=SYNTH")
		}
		reply, err := rt.Request(ctx, q)
		if err != nil {
			t.Fatalf("the %s route refused a %d-byte HTML page: %v", req.route, len(htmlUnder), err)
		}
		if len(reply.Body) != len(htmlUnder) {
			t.Errorf("the %s route returned %d bytes, want %d", req.route, len(reply.Body), len(htmlUnder))
		}
	}
	overHTML = true
	for _, req := range pageRequests {
		q := authn.Request{Route: req.route, URL: "https://tara.ria.ee" + req.path}
		if req.method == http.MethodPost {
			q.Body = []byte("_csrf=SYNTH")
		}
		if _, err := rt.Request(ctx, q); !errors.Is(err, errLoginRuntimeBody) {
			t.Errorf("the %s route returned %v for an HTML page past 1 MiB, want %v", req.route, err, errLoginRuntimeBody)
		}
	}

	jsonRequests := []struct{ route, method, path string }{
		{"qr-poll", http.MethodGet, "/auth/sid/qr-code/poll"},
		{"mid-poll", http.MethodGet, "/auth/mid/poll"},
		{"card-init", http.MethodPost, "/auth/id/init"},
		{"card-login", http.MethodPost, "/auth/id/login"},
	}
	for _, req := range jsonRequests {
		q := authn.Request{Route: req.route, URL: "https://tara.ria.ee" + req.path}
		if req.method == http.MethodPost {
			q.Body = []byte("{}")
		}
		if _, err := rt.Request(ctx, q); !errors.Is(err, errLoginRuntimeBody) {
			t.Errorf("the %s JSON route returned %v for a reply past 64 KiB, want %v", req.route, err, errLoginRuntimeBody)
		}
	}
}

// TestPortalRouteTemplateRejected checks that only provider routes may be
// templated: a portal route (addressed by PortalIO.JSON) must be exact.
func TestPortalRouteTemplateRejected(t *testing.T) {
	clock := fakeportal.NewFakeClock(runtimeBaseTime)
	rt, err := newLoginRuntime(context.Background(), loginRuntimeConfig{
		Clock: clock, Jar: NewJar(clock.Now, false),
		Transport:    &scriptedTransport{},
		PortalOrigin: "https://portal.test",
		Routes:       []authn.Route{{Key: "portal", Method: "GET", Path: "/portal/{id}"}},
	})
	if err == nil {
		if rt != nil {
			rt.Close()
		}
		t.Fatal("newLoginRuntime accepted a templated portal route")
	}
}

// The synthetic markers of the core headless-shaped synthetic agent login.
// None is a real value and no failure message prints one.
const (
	coreHeadlessKey            = "dokobit-headless-core"
	coreHeadlessSessionToken   = "SYNTH-CORE-SESSION-TOKEN-MARKER"
	coreHeadlessSecretToken    = "SYNTH-CORE-SECRET-TOKEN-MARKER"
	coreHeadlessControlCode    = "0439"
	coreHeadlessPortalMessage  = "SYNTH-CORE-PORTAL-MESSAGE-MARKER"
	coreHeadlessConfigRoute    = "core-headless-config"
	coreHeadlessStartRoute     = "core-headless-start"
	coreHeadlessStatusRoute    = "core-headless-status"
	coreHeadlessPortalCfgKey   = "core-headless-portal-config"
	coreHeadlessPortalMintKey  = "core-headless-portal-mint"
	coreHeadlessPortalFinKey   = "core-headless-portal-finish"
	coreHeadlessPortalFinish   = "/api/login/dokobit"
	coreHeadlessPortalMintPath = "/api/dokobit-session"
)

// coreHeadlessMarkerProvider is a synthetic headless-shaped classic Smart-ID
// provider: portal mint and finish through PortalIO, templated Dokobit routes
// on the exact issuer origin with the session token in the path, a stored
// personal code in the start form and the control code on the compare surface.
type coreHeadlessMarkerProvider struct {
	fail bool
}

func (p coreHeadlessMarkerProvider) ID() string { return "dokobit" }

func (p coreHeadlessMarkerProvider) Offers() []authn.Offer {
	return []authn.Offer{{
		Binding:    coreHeadlessKey,
		Provider:   "dokobit",
		Method:     authn.MethodSmartIDCode,
		Input:      authn.InputPersonalCode,
		Surface:    authn.SurfaceCompare,
		StoredPush: true,
	}}
}

func (p coreHeadlessMarkerProvider) Prepare(ctx context.Context, pio authn.PortalIO, offer authn.Offer) (authn.Start, error) {
	if ctx == nil || pio == nil {
		return authn.Start{}, errors.New("core-headless: invalid arguments")
	}
	var cfg struct{}
	if err := pio.JSON(ctx, coreHeadlessPortalCfgKey, nil, &cfg); err != nil {
		return authn.Start{}, err
	}
	var mint struct {
		SessionToken string `json:"sessionToken"`
	}
	if err := pio.JSON(ctx, coreHeadlessPortalMintKey, nil, &mint); err != nil {
		return authn.Start{}, err
	}
	if mint.SessionToken == "" {
		return authn.Start{}, errors.New("core-headless: no session token")
	}
	return authn.Start{SessionToken: mint.SessionToken}, nil
}

func (p coreHeadlessMarkerProvider) Run(ctx context.Context, rt authn.Runtime, offer authn.Offer, start authn.Start) (authn.Proof, error) {
	if ctx == nil || rt == nil || start.SessionToken == "" {
		return authn.Proof{}, errors.New("core-headless: invalid attempt")
	}
	in, err := rt.Inputs(ctx)
	if err != nil {
		return authn.Proof{}, err
	}
	if in.IDCode == "" {
		return authn.Proof{}, errors.New("core-headless: no personal code")
	}
	fixed := errors.New("core-headless: fixed failure")
	reply, err := rt.Request(ctx, authn.Request{
		Route:    coreHeadlessConfigRoute,
		URL:      "https://id.dokobit.com",
		PathArgs: map[string]string{"token": start.SessionToken},
		Query:    url.Values{"locale": {"et"}, "version": {"2"}},
		Header:   map[string]string{"X-Requested-With": "XMLHttpRequest"},
	})
	if err != nil || reply.Status < 200 || reply.Status >= 300 {
		return authn.Proof{}, fixed
	}
	form := url.Values{"codeSmartid": {in.IDCode}, "countrySmartid": {"ee"}}
	reply, err = rt.Request(ctx, authn.Request{
		Route:    coreHeadlessStartRoute,
		URL:      "https://id.dokobit.com",
		PathArgs: map[string]string{"token": start.SessionToken},
		Header: map[string]string{
			"X-Requested-With": "XMLHttpRequest",
			"Content-Type":     "application/x-www-form-urlencoded",
		},
		Body: []byte(form.Encode()),
	})
	if err != nil || reply.Status < 200 || reply.Status >= 300 {
		return authn.Proof{}, fixed
	}
	if err := rt.Show(authn.Prompt{Surface: authn.SurfaceCompare, ControlCode: coreHeadlessControlCode}); err != nil {
		return authn.Proof{}, err
	}
	if err := rt.Wait(ctx, time.Second); err != nil {
		return authn.Proof{}, err
	}
	reply, err = rt.Request(ctx, authn.Request{
		Route:    coreHeadlessStatusRoute,
		URL:      "https://id.dokobit.com",
		PathArgs: map[string]string{"token": start.SessionToken},
		Header:   map[string]string{"X-Requested-With": "XMLHttpRequest"},
	})
	if err != nil || reply.Status < 200 || reply.Status >= 300 {
		return authn.Proof{}, fixed
	}
	if p.fail {
		return authn.Proof{}, fixed
	}
	return authn.Proof{Kind: authn.ReturnToken, ReturnToken: coreHeadlessSecretToken}, nil
}

func (p coreHeadlessMarkerProvider) Finalize(ctx context.Context, pio authn.PortalIO, proof authn.Proof) error {
	if ctx == nil || pio == nil || proof.Kind != authn.ReturnToken {
		return errors.New("core-headless: invalid proof")
	}
	return pio.JSON(ctx, coreHeadlessPortalFinKey, map[string]string{
		"dokobitReturnToken": proof.ReturnToken,
		"locale":             "et",
	}, nil)
}

func coreHeadlessMarkerBinding(fail bool) authn.Binding {
	p := coreHeadlessMarkerProvider{fail: fail}
	return authn.Binding{
		Key:      coreHeadlessKey,
		Provider: p,
		Allowed:  []authn.Method{authn.MethodSmartIDCode},
		Routes: []authn.Route{
			{Key: coreHeadlessPortalCfgKey, Method: "GET", Path: "/api/config"},
			{Key: coreHeadlessPortalMintKey, Method: "POST", Path: coreHeadlessPortalMintPath},
			{Key: coreHeadlessPortalFinKey, Method: "POST", Path: coreHeadlessPortalFinish},
		},
		ProviderRoutes: []authn.OriginRule{{Origin: "https://id.dokobit.com", Routes: []authn.Route{
			{Key: coreHeadlessConfigRoute, Method: "GET", Path: "/auth/{token}", HTML: true},
			{Key: coreHeadlessStartRoute, Method: "POST", Path: "/api/authentication/{token}/smartid"},
			{Key: coreHeadlessStatusRoute, Method: "GET", Path: "/api/authentication/{token}/smartid/status"},
		}}},
		Prepare:  p.Prepare,
		Finalize: p.Finalize,
	}
}

// coreHeadlessTransport answers the synthetic portal login routes and the
// Dokobit issuer routes; every other request reaches the fake portal's own
// endpoints, including the session proof after the login.
type coreHeadlessTransport struct {
	base http.RoundTripper
	p    *fakeportal.Portal
	fail bool
}

func (t *coreHeadlessTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r == nil || r.URL == nil {
		return nil, errors.New("coreHeadlessTransport: request without a URL")
	}
	if r.URL.Hostname() == "id.dokobit.com" {
		switch r.URL.Path {
		case "/auth/" + coreHeadlessSessionToken:
			return runtimeReply(http.StatusOK, "text/html; charset=utf-8", []byte("<html></html>"), nil), nil
		case "/api/authentication/" + coreHeadlessSessionToken + "/smartid":
			return runtimeReply(http.StatusOK, "application/json",
				[]byte(`{"status":"ok","control_code":"`+coreHeadlessControlCode+`"}`), nil), nil
		case "/api/authentication/" + coreHeadlessSessionToken + "/smartid/status":
			if t.fail {
				return runtimeReply(http.StatusOK, "application/json",
					[]byte(`{"status":"error","message":"`+coreHeadlessPortalMessage+`"}`), nil), nil
			}
			return runtimeReply(http.StatusOK, "application/json",
				[]byte(`{"status":"ok","secretToken":"`+coreHeadlessSecretToken+`"}`), nil), nil
		default:
			return nil, errors.New("coreHeadlessTransport: unexpected issuer path")
		}
	}
	if r.URL.Hostname() == "portal.test" {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/config":
			return runtimeReply(http.StatusOK, "application/json", []byte(`{}`), nil), nil
		case r.Method == http.MethodPost && r.URL.Path == coreHeadlessPortalMintPath:
			return runtimeReply(http.StatusOK, "application/json",
				[]byte(`{"sessionToken":"`+coreHeadlessSessionToken+`"}`), nil), nil
		case r.Method == http.MethodPost && r.URL.Path == coreHeadlessPortalFinish:
			h := http.Header{}
			h.Set("Set-Cookie", "__Host-SESSION="+t.p.NewSession(registryOwnerCode)+"; Path=/; Secure; HttpOnly")
			return runtimeReply(http.StatusOK, "application/json", nil, h), nil
		}
	}
	return t.base.RoundTrip(r)
}

// TestHeadlessNoSecretsLoggedThroughCore runs synthetic agent logins through
// the real core using a headless-shaped provider binding: one success and one
// failure. It asserts that neither the captured core log output nor the actual
// login-complete audit row carries the session token, secret token, personal
// code, phone number or portal message, that the success and failure rows close
// with the right outcomes, and that the failure log line redacts the templated
// token path segment.
func TestHeadlessNoSecretsLoggedThroughCore(t *testing.T) {
	cases := []struct {
		label       string
		fail        bool
		wantOutcome string
		wantState   string
	}{
		{"success", false, "ok", loginStateDone},
		{"failure", true, "failed", loginStateFailed},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			p := fakeportal.New(t)
			p.AddPerson(registryOwnerCode, registryOwnerName)
			setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, true)
			sink := &logSink{}
			binding := coreHeadlessMarkerBinding(tc.fail)
			tr := &coreHeadlessTransport{base: p.Transport(), p: p, fail: tc.fail}
			opts := testCoreOptions(setup.st, p, newTestService(p))
			opts.Transport = tr
			opts.Logger = slog.New(sink)
			opts.Policies = map[string]Policy{runService: testLoginPolicy(binding)}
			c, err := New(opts)
			if err != nil {
				t.Fatalf("New returned an error: %v", err)
			}
			if err := c.Start(); err != nil {
				t.Fatalf("Start returned an error: %v", err)
			}
			t.Cleanup(c.Close)
			if err := c.Enable(runService, "admin"); err != nil {
				t.Fatalf("enabling the service: %v", err)
			}

			if _, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, LoginSmartIDCode)); err != nil {
				t.Fatalf("agent BeginLogin returned an error: %v", err)
			}
			p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })
			view := loginOf(c)
			if view.State != tc.wantState {
				t.Fatalf("the agent login ended in state %q, want %q", view.State, tc.wantState)
			}
			if tc.fail {
				if view.Error == "" {
					t.Fatal("the failed agent login carries no fixed error")
				}
			} else if view.Error != "" {
				t.Fatal("the successful agent login carries an error")
			}

			if tc.fail {
				fakeportal.Eventually(t, func() bool { return len(sink.withMessage("login failed")) >= 1 })
				if len(sink.withMessage("login failed")) != 1 {
					t.Fatalf("the failed agent login logged %d failure line(s), want 1", len(sink.withMessage("login failed")))
				}
			}

			rows, err := setup.st.AuditList(0, 200)
			if err != nil {
				t.Fatal("AuditList returned an error")
			}
			var completions []store.AuditRow
			for _, row := range rows {
				if row.Tool == "login-complete" {
					completions = append(completions, row)
				}
			}
			if len(completions) != 1 {
				t.Fatalf("the agent login wrote %d login-complete audit row(s), want 1", len(completions))
			}
			row := completions[0]
			if row.Kind != "call" || row.Agent != agentLoginLabel || row.Service != runService || row.Tool != "login-complete" {
				t.Error("the login-complete audit row does not carry the fixed audit fields")
			}
			if row.Outcome != tc.wantOutcome {
				t.Errorf("the login-complete audit outcome is %q, want %q", row.Outcome, tc.wantOutcome)
			}
			if row.FinishedAt == 0 {
				t.Error("the login-complete audit row was left open")
			}

			markers := map[string]string{
				"session token":  coreHeadlessSessionToken,
				"secret token":   coreHeadlessSecretToken,
				"personal code":  registryOwnerCode,
				"phone number":   taraPushPhone,
				"portal message": coreHeadlessPortalMessage,
			}
			logText := sink.allText()
			for name, marker := range markers {
				if strings.Contains(logText, marker) {
					t.Errorf("captured core log output carried the %s marker", name)
				}
				for _, value := range []string{
					row.Kind, row.Agent, row.Service, row.Tool,
					row.RequestedActor, row.VerifiedActor, row.Outcome,
				} {
					if strings.Contains(value, marker) {
						t.Errorf("a login-complete audit row field carried the %s marker", name)
					}
				}
			}
		})
	}
}

// TestStrict200Routes checks the opt-in strict HTTP status of selected portal
// routes: only exactly 200 is accepted when Require200 is set, while other
// routes keep accepting any 2xx answer.
func TestStrict200Routes(t *testing.T) {
	clock := fakeportal.NewFakeClock(runtimeBaseTime)
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/portal/strict":
			return runtimeReply(http.StatusCreated, "application/json", []byte(`{"acknowledgment":{"responseCode":"ACC"}}`), nil), nil
		case "/portal/strict204":
			return runtimeReply(http.StatusNoContent, "application/json", nil, nil), nil
		case "/portal/strict200":
			return runtimeReply(http.StatusOK, "application/json", []byte(`{"acknowledgment":{"responseCode":"ACC"}}`), nil), nil
		case "/portal/loose":
			return runtimeReply(http.StatusCreated, "application/json", []byte(`{"acknowledgment":{"responseCode":"ACC"}}`), nil), nil
		default:
			return nil, errors.New("scriptedTransport: unexpected path")
		}
	}}
	routes := []authn.Route{
		{Key: "strict", Method: "POST", Path: "/portal/strict", Require200: true},
		{Key: "strict204", Method: "POST", Path: "/portal/strict204", Require200: true},
		{Key: "strict200", Method: "POST", Path: "/portal/strict200", Require200: true},
		{Key: "loose", Method: "POST", Path: "/portal/loose"},
	}
	rt := newRuntimeForTest(t, clock, tr, routes, taraRule())
	ctx := context.Background()
	var out struct {
		Acknowledgment struct {
			ResponseCode string `json:"responseCode"`
		} `json:"acknowledgment"`
	}
	if err := rt.JSON(ctx, "strict", nil, &out); !errors.Is(err, errLoginRuntimeStatus) {
		t.Fatalf("strict route accepted 201 with %v, want %v", err, errLoginRuntimeStatus)
	}
	if err := rt.JSON(ctx, "strict204", nil, &out); !errors.Is(err, errLoginRuntimeStatus) {
		t.Fatalf("strict route accepted 204 with %v, want %v", err, errLoginRuntimeStatus)
	}
	if err := rt.JSON(ctx, "strict200", nil, &out); err != nil {
		t.Fatalf("strict route refused 200: %v", err)
	}
	if err := rt.JSON(ctx, "loose", nil, &out); err != nil {
		t.Fatalf("other routes stopped accepting 2xx: %v", err)
	}
}
