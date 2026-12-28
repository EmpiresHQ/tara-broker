package tara

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

const (
	landingTestSecret = "SYNTHETIC-LANDING-SECRET-0001"
	landingOtherValue = "SYNTHETIC-LANDING-OTHER-0002"
	landingTestQuery  = LandingQueryTabID + "=" + landingTestSecret
)

func testLandingRule() LandingRule {
	return LandingRule{Path: LandingPathAuth, Query: LandingQueryTabID, Header: LandingHeaderTabID}
}

// newLandingRuntime builds a runtime with the landing declaration for the
// scripted tests. It is closed when the test ends.
func newLandingRuntime(t *testing.T, tr http.RoundTripper, landing LandingRule, constants []ConstantHeader) *loginRuntime {
	t.Helper()
	clock := fakeportal.NewFakeClock(runtimeBaseTime)
	rt, err := newLoginRuntime(context.Background(), loginRuntimeConfig{
		Clock:           clock,
		Jar:             NewJar(clock.Now, false),
		Transport:       tr,
		PortalOrigin:    "https://portal.test",
		Routes:          []authn.Route{{Key: "data", Method: http.MethodGet, Path: "/api/data"}},
		ProviderRoutes:  []authn.OriginRule{{Origin: "https://tara.test", AllowRedirectGET: true}},
		Landing:         landing,
		ConstantHeaders: constants,
	})
	if err != nil {
		t.Fatalf("newLoginRuntime returned an error: %v", err)
	}
	t.Cleanup(rt.Close)
	return rt
}

// TestLandingRuntimeCaptureHeadersAndOrigin checks capture from the final
// portal landing, injection of the declared headers only on the portal origin
// and stripping of the secret from every URL handed to a callback.
func TestLandingRuntimeCaptureHeadersAndOrigin(t *testing.T) {
	const constant = CurrentLanguageET
	tr := &scriptedTransport{}
	headers := make(map[string]http.Header)
	queries := make(map[string]string)
	tr.handle = func(r *http.Request) (*http.Response, error) {
		key := r.URL.Hostname() + r.URL.EscapedPath()
		headers[key] = r.Header.Clone()
		queries[key] = r.URL.RawQuery
		switch {
		case r.URL.Hostname() == "portal.test" && r.URL.Path == "/auth":
			return runtimeReply(http.StatusOK, "text/html", []byte("<html>landing</html>"), nil), nil
		case r.URL.Hostname() == "portal.test" && r.URL.Path == "/api/data":
			return runtimeReply(http.StatusOK, "application/json", []byte(`{}`), nil), nil
		case r.URL.Hostname() == "portal.test" && r.URL.Path == "/followup":
			return runtimeReply(http.StatusOK, "text/html", []byte("<html>followup</html>"), nil), nil
		case r.URL.Hostname() == "portal.test" && r.URL.Path == "/go":
			return runtimeReply(http.StatusFound, "", nil,
				http.Header{"Location": {"https://tara.test/next"}}), nil
		case r.URL.Hostname() == "tara.test" && r.URL.Path == "/next":
			return runtimeReply(http.StatusOK, "text/html", []byte("<html>issuer</html>"), nil), nil
		default:
			return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
		}
	}
	rt := newLandingRuntime(t, tr,
		testLandingRule(),
		[]ConstantHeader{{Name: CurrentLanguageName, Value: constant}})

	landingURL := "https://portal.test/auth?TabId=" + landingTestSecret + "&keep=1"
	if err := rt.approveStart(landingURL); err != nil {
		t.Fatalf("approveStart returned an error: %v", err)
	}
	reply, err := rt.Request(context.Background(), authn.Request{URL: landingURL})
	if err != nil {
		t.Fatalf("Request landing returned an error: %v", err)
	}
	if strings.Contains(reply.URL, landingTestSecret) || strings.Contains(reply.URL, LandingQueryTabID) {
		t.Fatalf("the landing reply URL exposes the secret parameter")
	}
	if u, perr := url.Parse(reply.URL); perr != nil || u.RawQuery != "" {
		t.Fatalf("the landing reply URL exposed a query: %q", reply.URL)
	}
	if got := headers["portal.test/auth"]; got.Get(CurrentLanguageName) != constant {
		t.Fatalf("the portal landing request did not carry the declared constant header")
	}
	if got := headers["portal.test/auth"].Get(LandingHeaderTabID); got != "" {
		t.Fatalf("the landing request carried a landing header before capture")
	}
	if q := queries["portal.test/auth"]; !strings.Contains(q, LandingQueryTabID+"="+landingTestSecret) || !strings.Contains(q, "keep=1") {
		t.Fatalf("the authorized landing request lost its original query: %q", q)
	}
	secret, ok := rt.capturedLanding()
	if !ok || secret != landingTestSecret {
		t.Fatalf("capturedLanding did not return the landing value")
	}

	// The next portal operation carries both headers.
	if err := rt.JSON(context.Background(), "data", nil, nil); err != nil {
		t.Fatalf("JSON data returned an error: %v", err)
	}
	dataHeaders := headers["portal.test/api/data"]
	if dataHeaders.Get(LandingHeaderTabID) != landingTestSecret {
		t.Fatalf("the portal request did not carry the captured landing header")
	}
	if dataHeaders.Get(CurrentLanguageName) != constant {
		t.Fatalf("the portal request did not carry the declared constant header")
	}

	// A later portal response without the declared parameter does not erase the
	// captured final landing value.
	if err := rt.approveStart("https://portal.test/followup"); err != nil {
		t.Fatalf("approveStart follow-up returned an error: %v", err)
	}
	if _, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/followup"}); err != nil {
		t.Fatalf("follow-up Request returned an error: %v", err)
	}
	if got, ok := rt.capturedLanding(); !ok || got != landingTestSecret {
		t.Fatal("a later portal response without the parameter erased the captured landing value")
	}

	// Across a redirect to another origin only the portal hop carries them.
	if err := rt.approveStart("https://portal.test/go"); err != nil {
		t.Fatalf("approveStart redirect returned an error: %v", err)
	}
	if _, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/go", Follow: true}); err != nil {
		t.Fatalf("redirect Request returned an error: %v", err)
	}
	if got := headers["portal.test/go"].Get(LandingHeaderTabID); got != landingTestSecret {
		t.Fatalf("the portal redirect hop did not carry the landing header")
	}
	if got := headers["portal.test/go"].Get(CurrentLanguageName); got != constant {
		t.Fatalf("the portal redirect hop did not carry the constant header")
	}
	if got := headers["tara.test/next"].Get(LandingHeaderTabID); got != "" {
		t.Fatalf("the issuer hop carried the landing header")
	}
	if got := headers["tara.test/next"].Get(CurrentLanguageName); got != "" {
		t.Fatalf("the issuer hop carried the constant header")
	}
}

// TestLandingRuntimeStripsExposedRedirect checks that a redirect Location
// returned to a callback never carries the landing value.
func TestLandingRuntimeStripsExposedRedirect(t *testing.T) {
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() != "portal.test" || r.URL.Path != "/go" {
			return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
		}
		return runtimeReply(http.StatusFound, "", nil, http.Header{"Location": {
			"https://portal.test/auth?TabId=" + landingTestSecret + "&keep=1",
		}}), nil
	}}
	rt := newLandingRuntime(t, tr, testLandingRule(), nil)
	if err := rt.approveStart("https://portal.test/go"); err != nil {
		t.Fatalf("approveStart returned an error: %v", err)
	}
	reply, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/go"})
	if err != nil {
		t.Fatalf("Request returned an error: %v", err)
	}
	if strings.Contains(reply.Location, landingTestSecret) || strings.Contains(reply.Location, LandingQueryTabID) {
		t.Fatalf("the redirect Location exposed the landing secret")
	}
	if u, perr := url.Parse(reply.Location); perr != nil || u.RawQuery != "" {
		t.Fatalf("the redirect Location exposed a query: %q", reply.Location)
	}
}

// TestLandingRuntimeSanitizedRedirectAliasFollows checks that a provider can
// follow the sanitized Location it was handed and the runtime still reaches
// the portal with the real secret parameter.
func TestLandingRuntimeSanitizedRedirectAliasFollows(t *testing.T) {
	var landingQuery string
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Hostname() == "portal.test" && r.URL.Path == "/start":
			return runtimeReply(http.StatusFound, "", nil, http.Header{"Location": {
				"https://portal.test/auth?TabId=" + landingTestSecret + "&keep=1",
			}}), nil
		case r.URL.Hostname() == "portal.test" && r.URL.Path == "/auth":
			landingQuery = r.URL.RawQuery
			return runtimeReply(http.StatusOK, "text/html", []byte("<html>landing</html>"), nil), nil
		default:
			return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
		}
	}}
	rt := newLandingRuntime(t, tr, testLandingRule(), nil)
	if err := rt.approveStart("https://portal.test/start"); err != nil {
		t.Fatalf("approveStart returned an error: %v", err)
	}
	first, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/start"})
	if err != nil {
		t.Fatalf("redirect Request returned an error: %v", err)
	}
	if first.Location == "" || strings.Contains(first.Location, landingTestSecret) {
		t.Fatalf("the redirect Location was empty or exposed the secret")
	}
	second, err := rt.Request(context.Background(), authn.Request{URL: first.Location, Follow: true})
	if err != nil {
		t.Fatalf("following the sanitized Location returned an error: %v", err)
	}
	if strings.Contains(second.URL, landingTestSecret) {
		t.Fatal("the final reply URL exposed the secret")
	}
	if !strings.Contains(landingQuery, LandingQueryTabID+"="+landingTestSecret) {
		t.Fatal("the portal did not receive the real landing query")
	}
	if !strings.Contains(landingQuery, "keep=1") {
		t.Fatal("the harmless landing query parameter was lost")
	}
	if got, ok := rt.capturedLanding(); !ok || got != landingTestSecret {
		t.Fatal("the value was not captured after following the sanitized Location")
	}
}

// TestLandingRuntimeMalformedLocationFailsClosed checks that an unparsable
// redirect Location is never handed back with the declared secret in it.
func TestLandingRuntimeMalformedLocationFailsClosed(t *testing.T) {
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() != "portal.test" || r.URL.Path != "/start" {
			return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
		}
		return runtimeReply(http.StatusFound, "", nil, http.Header{"Location": {
			"https://portal.test/%zz?TabId=" + landingTestSecret,
		}}), nil
	}}
	rt := newLandingRuntime(t, tr, testLandingRule(), nil)
	if err := rt.approveStart("https://portal.test/start"); err != nil {
		t.Fatalf("approveStart returned an error: %v", err)
	}
	if got := stripQueryParameter("https://portal.test/%zz?TabId="+landingTestSecret, LandingQueryTabID); got != "" {
		t.Fatalf("stripQueryParameter did not fail closed on a malformed URL")
	}
	reply, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/start"})
	if err == nil {
		if strings.Contains(reply.Location, landingTestSecret) || strings.Contains(reply.Location, LandingQueryTabID) {
			t.Fatal("a malformed redirect Location exposed the landing secret")
		}
		if reply.Location != "" {
			t.Fatalf("a malformed redirect Location was returned instead of failing closed")
		}
	} else if strings.Contains(err.Error(), landingTestSecret) {
		t.Fatal("the malformed redirect error exposed the landing secret")
	}
}

// TestLandingRuntimeScrubsEchoedData checks that echoed landing URLs in a
// callback body or JSON answer are scrubbed, and an unremovable secret echo
// fails closed with a fixed error.
func TestLandingRuntimeScrubsEchoedData(t *testing.T) {
	t.Run("landing body echo", func(t *testing.T) {
		landingQuery := ""
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			switch {
			case r.URL.Hostname() == "portal.test" && r.URL.Path == "/auth":
				landingQuery = r.URL.RawQuery
				body := `<a href="https://portal.test/auth?TabId=` + landingTestSecret + `&keep=1">x</a>`
				return runtimeReply(http.StatusOK, "text/html", []byte(body), nil), nil
			case r.URL.Hostname() == "portal.test" && r.URL.Path == "/api/data":
				return runtimeReply(http.StatusOK, "application/json", []byte(`{"ok":true}`), nil), nil
			default:
				return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
			}
		}}
		rt := newLandingRuntime(t, tr, testLandingRule(), nil)
		landingURL := "https://portal.test/auth?TabId=" + landingTestSecret
		if err := rt.approveStart(landingURL); err != nil {
			t.Fatalf("approveStart returned an error: %v", err)
		}
		reply, err := rt.Request(context.Background(), authn.Request{URL: landingURL})
		if err != nil {
			t.Fatalf("Request returned an error: %v", err)
		}
		if strings.Contains(string(reply.Body), landingTestSecret) || strings.Contains(string(reply.Body), LandingQueryTabID) {
			t.Fatal("the landing body exposed the secret or its parameter")
		}
		if strings.Contains(string(reply.Body), "keep=1") || strings.Contains(reply.URL, "keep=1") {
			t.Fatal("the callback landing URL exposed a query")
		}
		if landingQuery != LandingQueryTabID+"="+landingTestSecret {
			t.Fatalf("the authorized landing request carried query %q", landingQuery)
		}
		var out struct {
			URL string `json:"url"`
		}
		tr.handle = func(r *http.Request) (*http.Response, error) {
			if r.URL.Hostname() != "portal.test" || r.URL.Path != "/api/data" {
				return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
			}
			body := `{"url":"https://portal.test/auth?TabId=` + landingTestSecret + `&keep=1"}`
			return runtimeReply(http.StatusOK, "application/json", []byte(body), nil), nil
		}
		if err := rt.JSON(context.Background(), "data", nil, &out); err != nil {
			t.Fatalf("JSON returned an error: %v", err)
		}
		if strings.Contains(out.URL, landingTestSecret) || strings.Contains(out.URL, LandingQueryTabID) {
			t.Fatal("the decoded JSON answer exposed the landing secret")
		}
		if u, perr := url.Parse(out.URL); perr != nil || u.RawQuery != "" {
			t.Fatalf("the decoded JSON answer exposed a query: %q", out.URL)
		}
	})

	t.Run("unremovable landing body echo fails closed", func(t *testing.T) {
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			if r.URL.Hostname() != "portal.test" || r.URL.Path != "/auth" {
				return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
			}
			return runtimeReply(http.StatusOK, "text/html", []byte("secret echo "+landingTestSecret), nil), nil
		}}
		rt := newLandingRuntime(t, tr, testLandingRule(), nil)
		landingURL := "https://portal.test/auth?TabId=" + landingTestSecret
		if err := rt.approveStart(landingURL); err != nil {
			t.Fatalf("approveStart returned an error: %v", err)
		}
		_, err := rt.Request(context.Background(), authn.Request{URL: landingURL})
		if !errors.Is(err, errLoginRuntimeSecret) {
			t.Fatalf("Request error = %v, want the fixed protected-value error", err)
		}
		if strings.Contains(err.Error(), landingTestSecret) {
			t.Fatal("the fixed error exposed the secret")
		}
	})

	t.Run("unremovable JSON echo fails closed", func(t *testing.T) {
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/auth":
				return runtimeReply(http.StatusOK, "text/html", []byte("landing"), nil), nil
			case "/api/data":
				return runtimeReply(http.StatusOK, "application/json", []byte(`{"value":"`+landingTestSecret+`"}`), nil), nil
			default:
				return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
			}
		}}
		rt := newLandingRuntime(t, tr, testLandingRule(), nil)
		landingURL := "https://portal.test/auth?TabId=" + landingTestSecret
		if err := rt.approveStart(landingURL); err != nil {
			t.Fatalf("approveStart returned an error: %v", err)
		}
		if _, err := rt.Request(context.Background(), authn.Request{URL: landingURL}); err != nil {
			t.Fatalf("Request returned an error: %v", err)
		}
		var out map[string]any
		err := rt.JSON(context.Background(), "data", nil, &out)
		if !errors.Is(err, errLoginRuntimeSecret) {
			t.Fatalf("JSON error = %v, want the fixed protected-value error", err)
		}
		if strings.Contains(err.Error(), landingTestSecret) {
			t.Fatal("the fixed JSON error exposed the secret")
		}
	})
}

// TestLandingRuntimeRejectsProviderHeader checks that a provider cannot set
// the landing header or override a declared constant header.
func TestLandingRuntimeRejectsProviderHeader(t *testing.T) {
	var sent atomic.Int32
	tr := &scriptedTransport{handle: func(*http.Request) (*http.Response, error) {
		sent.Add(1)
		return runtimeReply(http.StatusOK, "text/html", []byte("ok"), nil), nil
	}}
	rt := newLandingRuntime(t, tr,
		testLandingRule(),
		[]ConstantHeader{{Name: CurrentLanguageName, Value: CurrentLanguageET}})
	if err := rt.approveStart("https://portal.test/auth"); err != nil {
		t.Fatalf("approveStart returned an error: %v", err)
	}
	cases := []map[string]string{
		{"tabId": "attacker"},
		{"TABID": "attacker"},
		{"currentLanguage": "de"},
	}
	for _, header := range cases {
		_, err := rt.Request(context.Background(), authn.Request{
			URL:    "https://portal.test/auth",
			Header: header,
		})
		if !errors.Is(err, errLoginRuntimeRequest) {
			t.Fatalf("a provider header %v gave %v, want the fixed request error", header, err)
		}
	}
	if sent.Load() != 0 {
		t.Fatalf("a refused provider header still sent %d request(s)", sent.Load())
	}
}

// TestLandingRuntimeForeignLandingNotCaptured checks that a value on another
// origin is neither captured nor exposed.
func TestLandingRuntimeForeignLandingNotCaptured(t *testing.T) {
	receivedQuery := ""
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Hostname() == "portal.test" && r.URL.Path == "/go":
			return runtimeReply(http.StatusFound, "", nil, http.Header{"Location": {
				"https://tara.test/auth?TabId=" + landingTestSecret + "&keep=1",
			}}), nil
		case r.URL.Hostname() == "tara.test" && r.URL.Path == "/auth":
			receivedQuery = r.URL.RawQuery
			return runtimeReply(http.StatusOK, "text/html", []byte("issuer"), nil), nil
		default:
			return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
		}
	}}
	rt := newLandingRuntime(t, tr, testLandingRule(), nil)
	if err := rt.approveStart("https://portal.test/go"); err != nil {
		t.Fatalf("approveStart returned an error: %v", err)
	}
	reply, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/go", Follow: true})
	if err != nil {
		t.Fatalf("Request returned an error: %v", err)
	}
	if _, ok := rt.capturedLanding(); ok {
		t.Fatal("a value on a foreign origin was captured")
	}
	if rt.landedOnPortal() {
		t.Fatal("a foreign landing counted as a portal landing")
	}
	if strings.Contains(reply.URL, landingTestSecret) {
		t.Fatal("the foreign landing reply URL exposed the value")
	}
	if strings.Contains(receivedQuery, LandingQueryTabID) || strings.Contains(receivedQuery, landingTestSecret) {
		t.Fatal("the issuer received the declared landing query parameter")
	}
	if receivedQuery != "keep=1" {
		t.Fatalf("the issuer received query %q, want keep=1", receivedQuery)
	}
}

// TestLandingRuntimeForeignNonFollowDropsQuery checks that a non-follow
// redirect to an issuer strips the declared parameter before the Location is
// authorized and before the issuer is called.
func TestLandingRuntimeForeignNonFollowDropsQuery(t *testing.T) {
	receivedQuery := ""
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Hostname() == "portal.test" && r.URL.Path == "/go":
			return runtimeReply(http.StatusFound, "", nil, http.Header{"Location": {
				"https://tara.test/auth?TabId=" + landingTestSecret + "&keep=1",
			}}), nil
		case r.URL.Hostname() == "tara.test" && r.URL.Path == "/auth":
			receivedQuery = r.URL.RawQuery
			return runtimeReply(http.StatusOK, "text/html", []byte("issuer"), nil), nil
		default:
			return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
		}
	}}
	rt := newLandingRuntime(t, tr, testLandingRule(), nil)
	if err := rt.approveStart("https://portal.test/go"); err != nil {
		t.Fatalf("approveStart returned an error: %v", err)
	}
	first, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/go"})
	if err != nil {
		t.Fatalf("non-follow Request returned an error: %v", err)
	}
	if strings.Contains(first.Location, landingTestSecret) || strings.Contains(first.Location, LandingQueryTabID) {
		t.Fatal("the non-follow Location exposed the landing parameter")
	}
	if receivedQuery != "" {
		t.Fatal("the issuer was called during the non-follow redirect")
	}
	if _, err := rt.Request(context.Background(), authn.Request{URL: first.Location, Follow: true}); err != nil {
		t.Fatalf("following the issuer Location returned an error: %v", err)
	}
	if strings.Contains(receivedQuery, LandingQueryTabID) || strings.Contains(receivedQuery, landingTestSecret) {
		t.Fatal("the issuer received the declared landing query parameter")
	}
	if receivedQuery != "keep=1" {
		t.Fatalf("the issuer received query %q, want keep=1", receivedQuery)
	}
}

// TestLandingRuntimeFinalLandingReplacesEarlier checks that an earlier page
// never binds or stands in for the explicit landing path.
func TestLandingRuntimeFinalLandingReplacesEarlier(t *testing.T) {
	cases := []struct {
		name        string
		finalQuery  string
		expectValid bool
		expectValue string
	}{
		{"missing", "", false, ""},
		{"malformed parse", "TabId=%zz", false, ""},
		{"invalid character", "TabId=bad%20value", false, ""},
		{"repeated", "TabId=one&TabId=two", false, ""},
		{"valid final", "TabId=" + landingOtherValue, true, landingOtherValue},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Hostname() == "portal.test" && r.URL.Path == "/page":
					body := `<a href="https://portal.test/page?TabId=` + landingTestSecret + `&keep=1">page</a>`
					return runtimeReply(http.StatusOK, "text/html", []byte(body), nil), nil
				case r.URL.Hostname() == "portal.test" && r.URL.Path == "/auth":
					if r.URL.RawQuery != tc.finalQuery {
						return nil, fmt.Errorf("unexpected final query %q", r.URL.RawQuery)
					}
					return runtimeReply(http.StatusOK, "text/html", []byte("landing"), nil), nil
				default:
					return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
				}
			}}
			rt := newLandingRuntime(t, tr, testLandingRule(), nil)
			pageURL := "https://portal.test/page?TabId=" + landingTestSecret + "&keep=1"
			if err := rt.approveStart(pageURL); err != nil {
				t.Fatalf("approveStart page returned an error: %v", err)
			}
			pageReply, err := rt.Request(context.Background(), authn.Request{URL: pageURL})
			if err != nil {
				t.Fatalf("earlier page Request returned an error: %v", err)
			}
			if _, ok := rt.capturedLanding(); ok {
				t.Fatal("the earlier page bound a landing value")
			}
			if strings.Contains(string(pageReply.Body), landingTestSecret) || strings.Contains(pageReply.URL, "keep=1") {
				t.Fatal("the earlier page reply exposed the value or query")
			}
			finalURL := "https://portal.test/auth"
			if tc.finalQuery != "" {
				finalURL += "?" + tc.finalQuery
			}
			if err := rt.approveStart(finalURL); err != nil {
				t.Fatalf("approveStart final returned an error: %v", err)
			}
			if _, err := rt.Request(context.Background(), authn.Request{URL: finalURL}); err != nil {
				t.Fatalf("final landing Request returned an error: %v", err)
			}
			got, ok := rt.capturedLanding()
			if ok != tc.expectValid {
				t.Fatalf("capturedLanding valid = %v, want %v", ok, tc.expectValid)
			}
			if tc.expectValid && got != tc.expectValue {
				t.Fatalf("the valid final landing value was not bound to the new value")
			}
			if !tc.expectValid && got != "" {
				t.Fatal("an invalid final landing still carried a captured value")
			}
		})
	}
}

// TestLandingRuntimeStartCollisionConsumesRedirect checks that a pending
// sanitized redirect alias wins over the identical start URL and sends the
// query exactly once.
func TestLandingRuntimeStartCollisionConsumesRedirect(t *testing.T) {
	withQuery := 0
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() != "portal.test" || r.URL.Path != "/auth" {
			return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
		}
		if r.URL.RawQuery == "" {
			return runtimeReply(http.StatusFound, "", nil, http.Header{"Location": {
				"https://portal.test/auth?TabId=" + landingTestSecret,
			}}), nil
		}
		withQuery++
		return runtimeReply(http.StatusOK, "text/html", []byte("landing"), nil), nil
	}}
	rt := newLandingRuntime(t, tr, testLandingRule(), nil)
	start := "https://portal.test/auth"
	if err := rt.approveStart(start); err != nil {
		t.Fatalf("approveStart returned an error: %v", err)
	}
	first, err := rt.Request(context.Background(), authn.Request{URL: start})
	if err != nil {
		t.Fatalf("first Request returned an error: %v", err)
	}
	if first.Location != start {
		t.Fatalf("sanitized Location = %q, want the start URL %q", first.Location, start)
	}
	second, err := rt.Request(context.Background(), authn.Request{URL: first.Location, Follow: true})
	if err != nil {
		t.Fatalf("following the colliding Location returned an error: %v", err)
	}
	if strings.Contains(second.URL, landingTestSecret) {
		t.Fatal("the final reply URL exposed the landing value")
	}
	if withQuery != 1 {
		t.Fatalf("the query was sent %d time(s), want exactly once", withQuery)
	}
	if got, ok := rt.capturedLanding(); !ok || got != landingTestSecret {
		t.Fatal("the colliding redirect did not capture the landing value")
	}
}

// TestLandingRuntimeRedirectBodyAndSecondKey checks redirect-body echo and a
// foreign redirect that still carries the value under another query key.
func TestLandingRuntimeRedirectBodyAndSecondKey(t *testing.T) {
	t.Run("non-follow redirect body echo fails closed", func(t *testing.T) {
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			if r.URL.Hostname() != "portal.test" || r.URL.Path != "/start" {
				return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
			}
			return runtimeReply(http.StatusFound, "text/html",
				[]byte("echo "+landingTestSecret), http.Header{"Location": {
					"https://portal.test/auth?TabId=" + landingTestSecret,
				}}), nil
		}}
		rt := newLandingRuntime(t, tr, testLandingRule(), nil)
		start := "https://portal.test/start"
		if err := rt.approveStart(start); err != nil {
			t.Fatalf("approveStart returned an error: %v", err)
		}
		reply, err := rt.Request(context.Background(), authn.Request{URL: start})
		if !errors.Is(err, errLoginRuntimeSecret) {
			t.Fatalf("Request error = %v, want the fixed protected-value error", err)
		}
		if strings.Contains(reply.Location, landingTestSecret) || strings.Contains(string(reply.Body), landingTestSecret) {
			t.Fatal("the redirect reply exposed the secret")
		}
	})

	for _, follow := range []bool{false, true} {
		name := "non-follow"
		if follow {
			name = "follow"
		}
		t.Run("foreign redirect with second key refused "+name, func(t *testing.T) {
			issuerCalls := 0
			tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Hostname() == "portal.test" && r.URL.Path == "/start":
					return runtimeReply(http.StatusFound, "", nil, http.Header{"Location": {
						"https://tara.test/auth?TabId=" + landingTestSecret + "&alias=" + landingTestSecret,
					}}), nil
				case r.URL.Hostname() == "tara.test":
					issuerCalls++
					return runtimeReply(http.StatusOK, "text/html", []byte("issuer"), nil), nil
				default:
					return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
				}
			}}
			rt := newLandingRuntime(t, tr, testLandingRule(), nil)
			start := "https://portal.test/start"
			if err := rt.approveStart(start); err != nil {
				t.Fatalf("approveStart returned an error: %v", err)
			}
			_, err := rt.Request(context.Background(), authn.Request{URL: start, Follow: follow})
			if !errors.Is(err, errLoginRuntimeSecret) {
				t.Fatalf("Request error = %v, want the fixed protected-value error", err)
			}
			if issuerCalls != 0 {
				t.Fatalf("the refused foreign redirect called the issuer %d time(s)", issuerCalls)
			}
		})
	}
}

// TestLandingJSONEscapesFiltered checks that JSON string escapes and keys
// cannot carry the secret through the login or data client.
func TestLandingJSONEscapesFiltered(t *testing.T) {
	escaped := strings.ReplaceAll(landingTestSecret, "-", `\u002d`)
	urlEcho := `{"url":"https://portal.test/auth?TabId=` + escaped + `&keep=1"}`
	if !strings.Contains(urlEcho, `\u002d`) {
		t.Fatal("the escaped test fixture did not contain a JSON escape")
	}

	t.Run("login escaped string in URL is scrubbed", func(t *testing.T) {
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/auth":
				return runtimeReply(http.StatusOK, "text/html", []byte("landing"), nil), nil
			case "/api/data":
				return runtimeReply(http.StatusOK, "application/json", []byte(urlEcho), nil), nil
			default:
				return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
			}
		}}
		rt := newLandingRuntime(t, tr, testLandingRule(), nil)
		landingURL := "https://portal.test/auth?TabId=" + landingTestSecret
		if err := rt.approveStart(landingURL); err != nil {
			t.Fatalf("approveStart returned an error: %v", err)
		}
		if _, err := rt.Request(context.Background(), authn.Request{URL: landingURL}); err != nil {
			t.Fatalf("Request returned an error: %v", err)
		}
		var out struct {
			URL string `json:"url"`
		}
		if err := rt.JSON(context.Background(), "data", nil, &out); err != nil {
			t.Fatalf("JSON returned an error: %v", err)
		}
		if u, err := url.Parse(out.URL); err != nil || u.RawQuery != "" {
			t.Fatalf("escaped JSON URL exposed a query: %q", out.URL)
		}
	})

	for _, tc := range []struct {
		name string
		body string
	}{
		{"escaped string", `{"value":"` + escaped + `"}`},
		{"escaped key", `{"` + escaped + `":"synthetic"}`},
	} {
		t.Run("login "+tc.name+" fails closed", func(t *testing.T) {
			tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/auth":
					return runtimeReply(http.StatusOK, "text/html", []byte("landing"), nil), nil
				case "/api/data":
					return runtimeReply(http.StatusOK, "application/json", []byte(tc.body), nil), nil
				default:
					return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
				}
			}}
			rt := newLandingRuntime(t, tr, testLandingRule(), nil)
			landingURL := "https://portal.test/auth?TabId=" + landingTestSecret
			if err := rt.approveStart(landingURL); err != nil {
				t.Fatalf("approveStart returned an error: %v", err)
			}
			if _, err := rt.Request(context.Background(), authn.Request{URL: landingURL}); err != nil {
				t.Fatalf("Request returned an error: %v", err)
			}
			var out map[string]any
			err := rt.JSON(context.Background(), "data", nil, &out)
			if !errors.Is(err, errLoginRuntimeSecret) {
				t.Fatalf("JSON error = %v, want the fixed protected-value error", err)
			}
			if strings.Contains(err.Error(), landingTestSecret) {
				t.Fatal("the fixed error exposed the secret")
			}
		})
	}

	t.Run("data client escaped string in URL is scrubbed", func(t *testing.T) {
		p := fakeportal.New(t)
		sess := clientSecretSession(t, p)
		sess.httpc.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(bytes.NewReader([]byte(urlEcho))),
			}, nil
		})
		cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
		resp, err := cl.Do(context.Background(), dataRequest())
		if err != nil {
			t.Fatalf("Do returned an error: %v", err)
		}
		var out struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(bytes.NewReader(resp.Body)).Decode(&out); err != nil {
			t.Fatalf("decoded response body: %v", err)
		}
		if u, err := url.Parse(out.URL); err != nil || u.RawQuery != "" {
			t.Fatalf("data response JSON URL exposed a query: %q", out.URL)
		}
	})

	for _, tc := range []struct {
		name string
		body string
	}{
		{"escaped string", `{"value":"` + escaped + `"}`},
		{"escaped key", `{"` + escaped + `":"synthetic"}`},
	} {
		t.Run("data client "+tc.name+" fails closed", func(t *testing.T) {
			p := fakeportal.New(t)
			sess := clientSecretSession(t, p)
			sess.httpc.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(bytes.NewReader([]byte(tc.body))),
				}, nil
			})
			cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
			resp, err := cl.Do(context.Background(), dataRequest())
			if resp != nil {
				t.Fatal("a response with an escaped secret echo was returned")
			}
			if err == nil || err.Error() != "upstream_failure: response carried a protected value" {
				t.Fatalf("error = %v, want the fixed protected-value error", err)
			}
		})
	}
}

// TestBlockedCFRayLogNeverEchoesSecret checks both block-log paths.
func TestBlockedCFRayLogNeverEchoesSecret(t *testing.T) {
	t.Run("data client", func(t *testing.T) {
		p := fakeportal.New(t)
		sess := clientSecretSession(t, p)
		var logs bytes.Buffer
		sess.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		sess.httpc.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			h := http.Header{}
			h.Set("Cf-Mitigated", "challenge")
			h.Set("Cf-Ray", landingTestSecret)
			return &http.Response{
				StatusCode: http.StatusForbidden,
				Header:     h,
				Body:       io.NopCloser(bytes.NewReader([]byte("<html>cf-error-details</html>"))),
			}, nil
		})
		cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
		_, err := cl.Do(context.Background(), dataRequest())
		if err == nil || CodeOf(err) != CodeBlocked {
			t.Fatalf("error = %v, want blocked", err)
		}
		if strings.Contains(logs.String(), landingTestSecret) {
			t.Fatal("the block log echoed the secret from Cf-Ray")
		}
		if !strings.Contains(logs.String(), "cf_ray=present") {
			t.Fatalf("the block log did not record cf_ray presence: %s", logs.String())
		}
	})

	t.Run("login runtime", func(t *testing.T) {
		var logs bytes.Buffer
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			h := http.Header{}
			h.Set("Cf-Mitigated", "challenge")
			h.Set("Cf-Ray", landingTestSecret)
			return runtimeReply(http.StatusForbidden, "text/plain",
				[]byte("blocked"), h), nil
		}}
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		rt, err := newLoginRuntime(context.Background(), loginRuntimeConfig{
			Clock:            clock,
			Logger:           slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
			Service:          "test",
			Jar:              NewJar(clock.Now, false),
			Transport:        tr,
			PortalOrigin:     "https://portal.test",
			Landing:          testLandingRule(),
			AllowHTTPLanding: true,
		})
		if err != nil {
			t.Fatalf("newLoginRuntime returned an error: %v", err)
		}
		t.Cleanup(rt.Close)
		start := "https://portal.test/auth?TabId=" + landingTestSecret
		if err := rt.approveStart(start); err != nil {
			t.Fatalf("approveStart returned an error: %v", err)
		}
		_, err = rt.Request(context.Background(), authn.Request{URL: start})
		if !errors.Is(err, errLoginRuntimeBlocked) {
			t.Fatalf("Request error = %v, want blocked", err)
		}
		if strings.Contains(logs.String(), landingTestSecret) {
			t.Fatal("the login block log echoed the secret from Cf-Ray")
		}
		if !strings.Contains(logs.String(), "cf_ray=present") {
			t.Fatalf("the login block log did not record cf_ray presence: %s", logs.String())
		}
	})

	t.Run("login location supplies strict cf-ray value", func(t *testing.T) {
		const strictValue = "8a1b2c3d4e5f6789-FRA"
		var logs bytes.Buffer
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			h := http.Header{}
			h.Set("Cf-Mitigated", "challenge")
			h.Set("Cf-Ray", strictValue)
			h.Set("Location", "https://portal.test/auth?TabId="+strictValue)
			return runtimeReply(http.StatusForbidden, "text/plain",
				[]byte("blocked"), h), nil
		}}
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		rt, err := newLoginRuntime(context.Background(), loginRuntimeConfig{
			Clock:        clock,
			Logger:       slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
			Service:      "test",
			Jar:          NewJar(clock.Now, false),
			Transport:    tr,
			PortalOrigin: "https://portal.test",
			Landing:      testLandingRule(),
		})
		if err != nil {
			t.Fatalf("newLoginRuntime returned an error: %v", err)
		}
		t.Cleanup(rt.Close)
		start := "https://portal.test/start"
		if err := rt.approveStart(start); err != nil {
			t.Fatalf("approveStart returned an error: %v", err)
		}
		if _, err := rt.Request(context.Background(), authn.Request{URL: start}); !errors.Is(err, errLoginRuntimeBlocked) {
			t.Fatalf("Request error = %v, want blocked", err)
		}
		if strings.Contains(logs.String(), strictValue) {
			t.Fatalf("the block log echoed the strict value: %s", logs.String())
		}
		if !strings.Contains(logs.String(), "cf_ray=present") {
			t.Fatalf("the block log did not record cf_ray presence: %s", logs.String())
		}
	})
}

type originRequestRecord struct {
	Host   string
	Path   string
	Header http.Header
}

type recordingTransport struct {
	base http.RoundTripper
	mu   sync.Mutex
	reqs []originRequestRecord
}

func (t *recordingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.reqs = append(t.reqs, originRequestRecord{
		Host: r.URL.Host, Path: r.URL.Path, Header: r.Header.Clone(),
	})
	t.mu.Unlock()
	return t.base.RoundTrip(r)
}

func (t *recordingTransport) records() []originRequestRecord {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]originRequestRecord(nil), t.reqs...)
}

type changingOriginProvider struct {
	inner  authn.Provider
	change func()
}

func (p *changingOriginProvider) ID() string { return p.inner.ID() }
func (p *changingOriginProvider) Offers() []authn.Offer {
	return p.inner.Offers()
}
func (p *changingOriginProvider) Run(ctx context.Context, rt authn.Runtime, offer authn.Offer, start authn.Start) (authn.Proof, error) {
	proof, err := p.inner.Run(ctx, rt, offer, start)
	if err == nil && p.change != nil {
		p.change()
	}
	return proof, err
}

type switchingCompleteService struct {
	*originChangingService
	change string
}

func (s *switchingCompleteService) CompleteLogin(ctx context.Context, c Client) (Actor, time.Time, error) {
	s.origin = s.change
	return s.testService.CompleteLogin(ctx, c)
}

func landingPolicyFor(def Service) (Policy, bool) {
	binding, ok := testGovssoBinding(def, true)
	if !ok {
		return Policy{}, false
	}
	policy := testLoginPolicy(binding)
	policy.Landing = testLandingRule()
	policy.ConstantHeaders = []ConstantHeader{{Name: CurrentLanguageName, Value: CurrentLanguageET}}
	return policy, true
}

// TestLandingOriginBoundOnceAtCompletion checks that a changed origin at
// completion means a new login and the secret is not sent there.
func TestLandingOriginBoundOnceAtCompletion(t *testing.T) {
	t.Run("origin changes before completion", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		st := testStore(t)
		def := &originChangingService{testService: newTestService(p), origin: p.URL}
		policy, ok := landingPolicyFor(def)
		if !ok {
			t.Fatal("no GovSSO binding")
		}
		for i := range policy.Login.Bindings {
			inner := policy.Login.Bindings[i].Provider
			policy.Login.Bindings[i].Provider = &changingOriginProvider{
				inner:  inner,
				change: func() { def.origin = "https://portal.test:8443" },
			}
		}
		p.SetLoginRoutes("", "", LandingPathAuth)
		rec := &recordingTransport{base: &landingRedirectTransport{
			base: p.Transport(), landingPath: LandingPathAuth, query: landingTestQuery,
		}}
		opts := testCoreOptions(st, p, def)
		opts.Policies = map[string]Policy{def.Name(): policy}
		opts.Transport = rec
		c, err := New(opts)
		if err != nil {
			t.Fatalf("New returned an error: %v", err)
		}
		t.Cleanup(c.Close)
		if err := c.Start(); err != nil {
			t.Fatalf("Start returned an error: %v", err)
		}
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("Enable returned an error: %v", err)
		}
		view := finishLandingLogin(t, c, p)
		if view.State != loginStateFailed || view.Error != loginMsgNotCompleted {
			t.Fatalf("login ended in state %q with error %q, want %q", view.State, view.Error, loginMsgNotCompleted)
		}
		if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a changed-origin completion stored a session (error %v)", err)
		}
		for _, r := range rec.records() {
			if r.Host == "portal.test:8443" {
				t.Fatalf("the changed origin received a request")
			}
			if r.Header.Get(LandingHeaderTabID) != "" && r.Host != "portal.test" {
				t.Fatalf("a non-portal host %s received the landing header", r.Host)
			}
		}
	})

	t.Run("origin changes during CompleteLogin", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		st := testStore(t)
		baseSvc := &originChangingService{testService: newTestService(p), origin: p.URL}
		def := &switchingCompleteService{originChangingService: baseSvc, change: "https://portal.test:8443"}
		policy, ok := landingPolicyFor(def)
		if !ok {
			t.Fatal("no GovSSO binding")
		}
		p.SetLoginRoutes("", "", LandingPathAuth)
		rec := &recordingTransport{base: &landingRedirectTransport{
			base: p.Transport(), landingPath: LandingPathAuth, query: landingTestQuery,
		}}
		opts := testCoreOptions(st, p, def)
		opts.Policies = map[string]Policy{def.Name(): policy}
		opts.Transport = rec
		c, err := New(opts)
		if err != nil {
			t.Fatalf("New returned an error: %v", err)
		}
		t.Cleanup(c.Close)
		if err := c.Start(); err != nil {
			t.Fatalf("Start returned an error: %v", err)
		}
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("Enable returned an error: %v", err)
		}
		view := finishLandingLogin(t, c, p)
		if view.State != loginStateFailed {
			t.Fatalf("login ended in state %q with error %q, want failed", view.State, view.Error)
		}
		if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a session was stored after an origin change (error %v)", err)
		}
		for _, r := range rec.records() {
			if r.Host == "portal.test:8443" {
				if r.Header.Get(LandingHeaderTabID) != "" || r.Header.Get(CurrentLanguageName) != "" {
					t.Fatalf("the changed origin %s received declared headers", r.Host)
				}
			}
		}
	})
}

// TestLandingRecoveryChecksStoredOrigin checks that a changed origin at
// recovery drops the session before any request, including with no cookies.
func TestLandingRecoveryChecksStoredOrigin(t *testing.T) {
	t.Run("changed origin after restart", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		dir := filepath.Join(t.TempDir(), "state")
		st, err := store.Open(dir)
		if err != nil {
			t.Fatalf("store.Open returned an error: %v", err)
		}
		var logs bytes.Buffer
		c := landingLoginCore(t, st, p, landingTestQuery, &logs)
		view := finishLandingLogin(t, c, p)
		if view.State != loginStateDone {
			c.Close()
			st.Close()
			t.Fatalf("initial login ended in state %q with error %q", view.State, view.Error)
		}
		row, err := st.LoadSession(runService)
		if err != nil || row.LandingOrigin != "https://portal.test" || row.LandingValue != landingTestSecret {
			c.Close()
			st.Close()
			t.Fatal("initial login did not store the landing origin and secret")
		}
		c.Close()
		if err := st.Close(); err != nil {
			t.Fatalf("closing store: %v", err)
		}

		st2, err := store.Open(dir)
		if err != nil {
			t.Fatalf("reopening store: %v", err)
		}
		t.Cleanup(func() { st2.Close() })
		def := &originChangingService{testService: newTestService(p), origin: p.URL}
		policy, ok := landingPolicyFor(def)
		if !ok {
			t.Fatal("no GovSSO binding")
		}
		rec := &recordingTransport{base: p.Transport()}
		opts := testCoreOptions(st2, p, def)
		opts.Policies = map[string]Policy{def.Name(): policy}
		opts.Transport = rec
		c2, err := New(opts)
		if err != nil {
			t.Fatalf("New after restart returned an error: %v", err)
		}
		t.Cleanup(c2.Close)
		def.origin = "https://portal.test:8443"
		if err := c2.Start(); err != nil {
			t.Fatalf("Start after restart returned an error: %v", err)
		}
		if _, err := st2.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a changed-origin session survived recovery (error %v)", err)
		}
		status, err := c2.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		if status.State != StateNotConnected || status.Reason != "unreadable" {
			t.Fatalf("recovered state = %q reason %q, want not connected unreadable", status.State, status.Reason)
		}
		if len(rec.records()) != 0 {
			t.Fatalf("recovery sent %d request(s) with a changed origin", len(rec.records()))
		}
	})

	t.Run("optional cookies and none stored", func(t *testing.T) {
		p := fakeportal.New(t)
		dir := filepath.Join(t.TempDir(), "state")
		st, err := store.Open(dir)
		if err != nil {
			t.Fatalf("store.Open returned an error: %v", err)
		}
		now := p.Clock.Now()
		if err := st.SetServiceEnabled(runService, true, nil); err != nil {
			t.Fatalf("SetServiceEnabled: %v", err)
		}
		if err := st.SaveLogin(store.Principal{ID: testPrincipalID, Name: runPrincipalName}, store.Session{
			Service: runService, UserAgent: DefaultUserAgent, Cookies: nil,
			ExpiresAt: now.Add(2 * time.Hour).Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(),
			Binding: "govsso", AuthAt: now.Unix(),
			LandingValue: landingTestSecret, LandingOrigin: "https://portal.test",
		}); err != nil {
			st.Close()
			t.Fatalf("SaveLogin: %v", err)
		}
		if err := st.Close(); err != nil {
			t.Fatalf("closing store: %v", err)
		}
		st2, err := store.Open(dir)
		if err != nil {
			t.Fatalf("reopening store: %v", err)
		}
		t.Cleanup(func() { st2.Close() })
		def := &originChangingService{testService: newTestService(p), origin: p.URL}
		policy, ok := landingPolicyFor(def)
		if !ok {
			t.Fatal("no GovSSO binding")
		}
		policy.Cookies = []CookieRule{{Name: "__Host-SESSION", Path: "/"}}
		rec := &recordingTransport{base: p.Transport()}
		opts := testCoreOptions(st2, p, def)
		opts.Policies = map[string]Policy{def.Name(): policy}
		opts.Transport = rec
		c2, err := New(opts)
		if err != nil {
			t.Fatalf("New returned an error: %v", err)
		}
		t.Cleanup(c2.Close)
		def.origin = "https://portal.test:8443"
		if err := c2.Start(); err != nil {
			t.Fatalf("Start returned an error: %v", err)
		}
		if _, err := st2.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("changed-origin session with optional cookies survived (error %v)", err)
		}
		if len(rec.records()) != 0 {
			t.Fatalf("recovery sent %d request(s) with optional cookies", len(rec.records()))
		}
	})
}

// TestLandingDuplicateAndNumericJSON checks duplicate keys and numeric echoes
// cannot bypass the JSON filter.
func TestLandingDuplicateAndNumericJSON(t *testing.T) {
	dupBody := `{"url":"https://portal.test/auth?TabId=` + landingTestSecret + `&keep=1","url":"safe"}`
	t.Run("login duplicate key", func(t *testing.T) {
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/auth":
				return runtimeReply(http.StatusOK, "text/html", []byte("landing"), nil), nil
			case "/api/data":
				return runtimeReply(http.StatusOK, "application/json", []byte(dupBody), nil), nil
			default:
				return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
			}
		}}
		rt := newLandingRuntime(t, tr, testLandingRule(), nil)
		landingURL := "https://portal.test/auth?TabId=" + landingTestSecret
		if err := rt.approveStart(landingURL); err != nil {
			t.Fatalf("approveStart returned an error: %v", err)
		}
		if _, err := rt.Request(context.Background(), authn.Request{URL: landingURL}); err != nil {
			t.Fatalf("Request returned an error: %v", err)
		}
		var raw json.RawMessage
		if err := rt.JSON(context.Background(), "data", nil, &raw); err != nil {
			t.Fatalf("JSON returned an error: %v", err)
		}
		if strings.Contains(string(raw), landingTestSecret) || strings.Contains(string(raw), LandingQueryTabID) || strings.Contains(string(raw), "keep=1") {
			t.Fatalf("duplicate-key JSON kept a protected value or query: %s", raw)
		}
	})

	t.Run("data client duplicate key", func(t *testing.T) {
		p := fakeportal.New(t)
		sess := clientSecretSession(t, p)
		sess.httpc.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(bytes.NewReader([]byte(dupBody))),
			}, nil
		})
		cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
		resp, err := cl.Do(context.Background(), dataRequest())
		if err != nil {
			t.Fatalf("Do returned an error: %v", err)
		}
		if strings.Contains(string(resp.Body), landingTestSecret) || strings.Contains(string(resp.Body), LandingQueryTabID) || strings.Contains(string(resp.Body), "keep=1") {
			t.Fatalf("duplicate-key response kept a protected value or query: %s", resp.Body)
		}
	})

	t.Run("duplicate earlier bare secret fails closed", func(t *testing.T) {
		body := `{"value":"` + landingTestSecret + `","value":"safe"}`
		p := fakeportal.New(t)
		sess := clientSecretSession(t, p)
		sess.httpc.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(bytes.NewReader([]byte(body))),
			}, nil
		})
		cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
		resp, err := cl.Do(context.Background(), dataRequest())
		if resp != nil || err == nil || err.Error() != "upstream_failure: response carried a protected value" {
			t.Fatalf("duplicate bare secret gave response=%v err=%v, want fixed protected-value error", resp, err)
		}
	})

	t.Run("numeric echo fails closed", func(t *testing.T) {
		const digits = "1234567890"
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/auth":
				return runtimeReply(http.StatusOK, "text/html", []byte("landing"), nil), nil
			case "/api/data":
				return runtimeReply(http.StatusOK, "application/json", []byte(`{"id":`+digits+`}`), nil), nil
			default:
				return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
			}
		}}
		rt := newLandingRuntime(t, tr, testLandingRule(), nil)
		landingURL := "https://portal.test/auth?TabId=" + digits
		if err := rt.approveStart(landingURL); err != nil {
			t.Fatalf("approveStart returned an error: %v", err)
		}
		if _, err := rt.Request(context.Background(), authn.Request{URL: landingURL}); err != nil {
			t.Fatalf("Request returned an error: %v", err)
		}
		var out map[string]any
		err := rt.JSON(context.Background(), "data", nil, &out)
		if !errors.Is(err, errLoginRuntimeSecret) {
			t.Fatalf("numeric JSON echo error = %v, want fixed protected-value error", err)
		}

		p := fakeportal.New(t)
		sess := clientSecretSession(t, p)
		sess.landingValue = digits
		sess.httpc.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(bytes.NewReader([]byte(`{"id":` + digits + `}`))),
			}, nil
		})
		cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
		resp, err := cl.Do(context.Background(), dataRequest())
		if resp != nil || err == nil || err.Error() != "upstream_failure: response carried a protected value" {
			t.Fatalf("numeric data echo gave response=%v err=%v, want fixed protected-value error", resp, err)
		}
	})
}

// TestLandingCallbackURLUnremovableEcho checks that path and userinfo echoes
// fail closed in callback URLs and Locations.
func TestLandingCallbackURLUnremovableEcho(t *testing.T) {
	if got := callbackURL("https://portal.test/"+landingTestSecret+"?keep=1", LandingQueryTabID, []string{landingTestSecret}); got != "" {
		t.Fatalf("path echo callback URL = %q, want empty", got)
	}
	if got := callbackURL("https://user:"+landingTestSecret+"@portal.test/x", LandingQueryTabID, []string{landingTestSecret}); got != "" {
		t.Fatalf("userinfo echo callback URL = %q, want empty", got)
	}

	t.Run("reply URL path echo", func(t *testing.T) {
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			if r.URL.Hostname() != "portal.test" {
				return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
			}
			return runtimeReply(http.StatusOK, "text/html", []byte("ok"), nil), nil
		}}
		rt := newLandingRuntime(t, tr, testLandingRule(), nil)
		landingURL := "https://portal.test/auth?TabId=" + landingTestSecret
		if err := rt.approveStart(landingURL); err != nil {
			t.Fatalf("approveStart landing returned an error: %v", err)
		}
		if _, err := rt.Request(context.Background(), authn.Request{URL: landingURL}); err != nil {
			t.Fatalf("landing Request returned an error: %v", err)
		}
		echoURL := "https://portal.test/echo/" + landingTestSecret + "?keep=1"
		if err := rt.approveStart(echoURL); err != nil {
			t.Fatalf("approveStart echo returned an error: %v", err)
		}
		reply, err := rt.Request(context.Background(), authn.Request{URL: echoURL})
		if err != nil {
			t.Fatalf("echo Request returned an error: %v", err)
		}
		if reply.URL != "" {
			t.Fatalf("path echo reply URL = %q, want empty", reply.URL)
		}
	})

	t.Run("reply Location path echo", func(t *testing.T) {
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			switch {
			case r.URL.Hostname() == "portal.test" && r.URL.Path == "/auth":
				return runtimeReply(http.StatusOK, "text/html", []byte("landing"), nil), nil
			case r.URL.Hostname() == "portal.test" && r.URL.Path == "/go":
				return runtimeReply(http.StatusFound, "", nil, http.Header{"Location": {
					"https://portal.test/echo/" + landingTestSecret + "?keep=1",
				}}), nil
			default:
				return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
			}
		}}
		rt := newLandingRuntime(t, tr, testLandingRule(), nil)
		landingURL := "https://portal.test/auth?TabId=" + landingTestSecret
		if err := rt.approveStart(landingURL); err != nil {
			t.Fatalf("approveStart landing returned an error: %v", err)
		}
		if _, err := rt.Request(context.Background(), authn.Request{URL: landingURL}); err != nil {
			t.Fatalf("landing Request returned an error: %v", err)
		}
		if err := rt.approveStart("https://portal.test/go"); err != nil {
			t.Fatalf("approveStart go returned an error: %v", err)
		}
		reply, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/go"})
		if err != nil {
			t.Fatalf("redirect Request returned an error: %v", err)
		}
		if reply.Location != "" {
			t.Fatalf("path echo reply Location = %q, want empty", reply.Location)
		}
	})
}

// TestLandingMalformedLocationBodyEcho checks that a malformed Location still
// teaches the scrubber its query value before the redirect body is returned.
func TestLandingMalformedLocationBodyEcho(t *testing.T) {
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() != "portal.test" || r.URL.Path != "/start" {
			return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
		}
		return runtimeReply(http.StatusMultipleChoices, "text/html",
			[]byte("echo "+landingTestSecret), http.Header{"Location": {
				"https://portal.test/%zz?TabId=" + landingTestSecret,
			}}), nil
	}}
	rt := newLandingRuntime(t, tr, testLandingRule(), nil)
	start := "https://portal.test/start"
	if err := rt.approveStart(start); err != nil {
		t.Fatalf("approveStart returned an error: %v", err)
	}
	reply, err := rt.Request(context.Background(), authn.Request{URL: start})
	if !errors.Is(err, errLoginRuntimeSecret) {
		t.Fatalf("Request error = %v, want fixed protected-value error", err)
	}
	if strings.Contains(reply.Location, landingTestSecret) || strings.Contains(string(reply.Body), landingTestSecret) {
		t.Fatal("malformed Location redirect reply exposed the secret")
	}
}

// TestLandingLoosePercentEchoes checks valid percent escapes beside invalid
// percent signs, invalid JSON and encoded foreign second copies.
func TestLandingLoosePercentEchoes(t *testing.T) {
	const alpha = "alpha-beta"
	if !containsProtectedValue("100% complete alpha%2Dbeta", []string{alpha}) {
		t.Fatal("loose percent decoding missed a valid escape beside an invalid percent sign")
	}

	t.Run("client mixed text and invalid JSON", func(t *testing.T) {
		p := fakeportal.New(t)
		for _, body := range []string{
			"100% complete alpha%2Dbeta",
			`{"x":"100% complete alpha%2Dbeta"`,
		} {
			sess := clientSecretSession(t, p)
			sess.landingValue = alpha
			sess.httpc.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(bytes.NewReader([]byte(body))),
				}, nil
			})
			cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
			resp, err := cl.Do(context.Background(), dataRequest())
			if resp != nil || err == nil || err.Error() != "upstream_failure: response carried a protected value" {
				t.Fatalf("body %q gave response=%v err=%v, want fixed protected-value error", body, resp, err)
			}
		}
	})

	for _, follow := range []bool{false, true} {
		t.Run("foreign encoded second copy with malformed unrelated field", func(t *testing.T) {
			issuerCalls := 0
			tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Hostname() == "portal.test" && r.URL.Path == "/start":
					return runtimeReply(http.StatusFound, "", nil, http.Header{"Location": {
						"https://tara.test/cb?TabId=" + alpha + "&copy=" + alpha[:5] + "%2D" + alpha[6:] + "&bad=%zz",
					}}), nil
				case r.URL.Hostname() == "tara.test":
					issuerCalls++
					return runtimeReply(http.StatusOK, "text/html", []byte("issuer"), nil), nil
				default:
					return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
				}
			}}
			rt := newLandingRuntime(t, tr, testLandingRule(), nil)
			start := "https://portal.test/start"
			if err := rt.approveStart(start); err != nil {
				t.Fatalf("approveStart returned an error: %v", err)
			}
			_, err := rt.Request(context.Background(), authn.Request{URL: start, Follow: follow})
			if !errors.Is(err, errLoginRuntimeSecret) {
				t.Fatalf("Request error = %v, want fixed protected-value error", err)
			}
			if issuerCalls != 0 {
				t.Fatalf("the refused foreign redirect called the issuer %d time(s)", issuerCalls)
			}
		})
	}
}

// TestLandingOversizedValueFailsClosed checks values too large to track fail
// closed instead of being ignored.
func TestLandingOversizedValueFailsClosed(t *testing.T) {
	huge := strings.Repeat("a", maxProtectedValues+50)
	t.Run("non-follow redirect echo", func(t *testing.T) {
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			if r.URL.Hostname() != "portal.test" || r.URL.Path != "/start" {
				return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
			}
			return runtimeReply(http.StatusFound, "text/html",
				[]byte("echo "+huge), http.Header{"Location": {
					"https://portal.test/auth?TabId=" + huge,
				}}), nil
		}}
		rt := newLandingRuntime(t, tr, testLandingRule(), nil)
		start := "https://portal.test/start"
		if err := rt.approveStart(start); err != nil {
			t.Fatalf("approveStart returned an error: %v", err)
		}
		reply, err := rt.Request(context.Background(), authn.Request{URL: start})
		if !errors.Is(err, errLoginRuntimeSecret) {
			t.Fatalf("Request error = %v, want fixed protected-value error", err)
		}
		if strings.Contains(reply.Location, huge) || strings.Contains(string(reply.Body), huge) {
			t.Fatal("an oversized redirect reply exposed the value")
		}
	})

	t.Run("foreign second copy", func(t *testing.T) {
		issuerCalls := 0
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			switch {
			case r.URL.Hostname() == "portal.test" && r.URL.Path == "/start":
				return runtimeReply(http.StatusFound, "", nil, http.Header{"Location": {
					"https://tara.test/cb?TabId=" + huge + "&copy=" + huge,
				}}), nil
			case r.URL.Hostname() == "tara.test":
				issuerCalls++
				return runtimeReply(http.StatusOK, "text/html", []byte("issuer"), nil), nil
			default:
				return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
			}
		}}
		rt := newLandingRuntime(t, tr, testLandingRule(), nil)
		start := "https://portal.test/start"
		if err := rt.approveStart(start); err != nil {
			t.Fatalf("approveStart returned an error: %v", err)
		}
		if _, err := rt.Request(context.Background(), authn.Request{URL: start, Follow: true}); !errors.Is(err, errLoginRuntimeSecret) {
			t.Fatalf("Request error = %v, want fixed protected-value error", err)
		}
		if issuerCalls != 0 {
			t.Fatalf("the refused foreign redirect called the issuer %d time(s)", issuerCalls)
		}
	})
}

// TestLandingCallbackQueryWithoutParameter checks that the declaring portal's
// callback URLs drop their whole query even without TabId, while the
// authorized internal request keeps it.
func TestLandingCallbackQueryWithoutParameter(t *testing.T) {
	internalQuery := ""
	tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Hostname() == "portal.test" && r.URL.Path == "/start":
			return runtimeReply(http.StatusFound, "", nil, http.Header{"Location": {
				"https://portal.test/auth?keep=1",
			}}), nil
		case r.URL.Hostname() == "portal.test" && r.URL.Path == "/auth":
			internalQuery = r.URL.RawQuery
			return runtimeReply(http.StatusOK, "text/html", []byte("landing"), nil), nil
		default:
			return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
		}
	}}
	rt := newLandingRuntime(t, tr, testLandingRule(), nil)
	start := "https://portal.test/start"
	if err := rt.approveStart(start); err != nil {
		t.Fatalf("approveStart returned an error: %v", err)
	}
	first, err := rt.Request(context.Background(), authn.Request{URL: start})
	if err != nil {
		t.Fatalf("redirect Request returned an error: %v", err)
	}
	if first.Location != "https://portal.test/auth" {
		t.Fatalf("portal callback Location = %q, want the query dropped", first.Location)
	}
	second, err := rt.Request(context.Background(), authn.Request{URL: first.Location, Follow: true})
	if err != nil {
		t.Fatalf("following the internal target returned an error: %v", err)
	}
	if internalQuery != "keep=1" {
		t.Fatalf("authorized internal request carried query %q, want keep=1", internalQuery)
	}
	if second.URL != "https://portal.test/auth" {
		t.Fatalf("portal callback reply URL = %q, want query dropped", second.URL)
	}
	if got := callbackURL("https://tara.test/auth?login_challenge=x", LandingQueryTabID, nil, "https://portal.test"); got != "https://tara.test/auth?login_challenge=x" {
		t.Fatalf("issuer callback URL lost protocol query: %q", got)
	}

	cases := []struct {
		name      string
		location  string
		callback  string
		wantQuery string
	}{
		{
			name:      "relative",
			location:  "/auth?keep=1",
			callback:  "https://portal.test/auth",
			wantQuery: "keep=1",
		},
		{
			name:      "relative declared parameter",
			location:  "/auth?" + LandingQueryTabID + "=" + landingTestSecret + "&keep=1",
			callback:  "https://portal.test/auth",
			wantQuery: LandingQueryTabID + "=" + landingTestSecret + "&keep=1",
		},
		{
			name:      "scheme relative",
			location:  "//portal.test/auth?keep=1",
			callback:  "https://portal.test/auth",
			wantQuery: "keep=1",
		},
		{
			name:      "query only",
			location:  "?keep=1",
			callback:  "https://portal.test/start",
			wantQuery: "keep=1",
		},
		{
			name:      "query only declared parameter",
			location:  "?" + LandingQueryTabID + "=" + landingTestSecret + "&keep=1",
			callback:  "https://portal.test/start",
			wantQuery: LandingQueryTabID + "=" + landingTestSecret + "&keep=1",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			internalQuery := ""
			tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
				if r.URL.Hostname() != "portal.test" ||
					(r.URL.Path != "/start" && r.URL.Path != "/auth") {
					return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
				}
				if r.URL.RawQuery == "" {
					return runtimeReply(http.StatusFound, "", nil, http.Header{"Location": {tc.location}}), nil
				}
				internalQuery = r.URL.RawQuery
				return runtimeReply(http.StatusOK, "text/html", []byte("landing"), nil), nil
			}}
			rt := newLandingRuntime(t, tr, testLandingRule(), nil)
			start := "https://portal.test/start"
			if err := rt.approveStart(start); err != nil {
				t.Fatalf("approveStart returned an error: %v", err)
			}
			first, err := rt.Request(context.Background(), authn.Request{URL: start})
			if err != nil {
				t.Fatalf("redirect Request returned an error: %v", err)
			}
			if first.Location != tc.callback {
				t.Fatalf("portal callback Location = %q, want %q", first.Location, tc.callback)
			}
			second, err := rt.Request(context.Background(), authn.Request{URL: first.Location, Follow: true})
			if err != nil {
				t.Fatalf("following the internal target returned an error: %v", err)
			}
			if internalQuery != tc.wantQuery {
				t.Fatalf("authorized internal request carried query %q, want %q", internalQuery, tc.wantQuery)
			}
			if second.URL != tc.callback {
				t.Fatalf("portal callback reply URL = %q, want %q", second.URL, tc.callback)
			}
		})
	}
}

// TestLandingJSONFilterLimits checks the parser budgets and the undeclared skip.
func TestLandingJSONFilterLimits(t *testing.T) {
	if got, ok := scrubProtectedJSON([]byte("{broken"), "", nil); !ok || string(got) != "{broken" {
		t.Fatal("scrubProtectedJSON did not skip an undeclared malformed answer")
	}
	deep := strings.Repeat("[", maxJSONDepth+2) + strings.Repeat("]", maxJSONDepth+2)
	if _, ok := scrubProtectedJSON([]byte(deep), LandingQueryTabID, nil); ok {
		t.Fatal("scrubProtectedJSON accepted JSON over the depth budget")
	}
	wide := "[" + strings.Repeat("0,", maxJSONNodes) + "0]"
	if _, ok := scrubProtectedJSON([]byte(wide), LandingQueryTabID, nil); ok {
		t.Fatal("scrubProtectedJSON accepted JSON over the node budget")
	}
}

// TestLandingSeenValuesFilterDuringCompleteLogin checks that earlier values
// are still filtered during CompleteLogin when a different value is bound.
func TestLandingSeenValuesFilterDuringCompleteLogin(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(testPrincipalID, runPrincipalName)
	p.SetLoginRoutes("", "", LandingPathAuth)
	st := testStore(t)
	svc := &echoCompleteService{testService: newTestService(p)}
	policy, ok := landingPolicyFor(svc)
	if !ok {
		t.Fatal("no GovSSO binding")
	}
	base := &landingRedirectTransport{base: p.Transport(), landingPath: LandingPathAuth, query: landingTestQuery}
	tr := &earlierPageTransport{base: base, earlier: landingOtherValue}
	opts := testCoreOptions(st, p, svc)
	opts.Policies = map[string]Policy{svc.Name(): policy}
	opts.Transport = tr
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("Enable returned an error: %v", err)
	}
	view := finishLandingLogin(t, c, p)
	if view.State != loginStateDone || view.Error != "" {
		t.Fatalf("login ended in state %q with error %q", view.State, view.Error)
	}
	if strings.Contains(svc.observed, landingOtherValue) {
		t.Fatalf("CompleteLogin saw an earlier protected value: %q", svc.observed)
	}
	row, err := st.LoadSession(runService)
	if err != nil || row.LandingValue != landingTestSecret {
		t.Fatalf("stored binding is wrong after full login: %v", err)
	}
}

type echoCompleteService struct {
	*testService
	observed string
}

func (s *echoCompleteService) CompleteLogin(ctx context.Context, c Client) (Actor, time.Time, error) {
	resp, err := c.Do(ctx, Request{Endpoint: "current-user"})
	if err == nil && resp != nil {
		s.observed = resp.Header.Get("X-Echo") + "|" + string(resp.Body)
	}
	return s.testService.CompleteLogin(ctx, c)
}

type earlierPageTransport struct {
	base    http.RoundTripper
	earlier string
	mu      sync.Mutex
	saved   string
}

func (t *earlierPageTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() == "portal.test" && r.URL.Path == "/sso/login" {
		resp, err := t.base.RoundTrip(r)
		if err == nil && resp != nil && resp.StatusCode >= 300 && resp.StatusCode < 400 {
			t.mu.Lock()
			t.saved = resp.Header.Get("Location")
			t.mu.Unlock()
			resp.Header.Set("Location", "https://portal.test/page?TabId="+t.earlier)
		}
		return resp, err
	}
	if r.URL.Hostname() == "portal.test" && r.URL.Path == "/page" {
		t.mu.Lock()
		target := t.saved
		t.mu.Unlock()
		h := http.Header{}
		h.Set("Location", target)
		return &http.Response{
			StatusCode: http.StatusFound, Header: h,
			Body: io.NopCloser(strings.NewReader("")), ContentLength: 0,
		}, nil
	}
	resp, err := t.base.RoundTrip(r)
	if r.URL.Hostname() == "portal.test" && r.URL.Path == "/api/auth/current-user" && err == nil && resp != nil {
		resp.Header.Set("X-Echo", t.earlier)
	}
	return resp, err
}

// TestLandingValueBounds checks the accepted size and characters of a landing
// value.
func TestLandingValueBounds(t *testing.T) {
	okValue := strings.Repeat("a", maxLandingValueBytes)
	if !validLandingValue(okValue) {
		t.Fatal("a value of the maximum length was refused")
	}
	bad := []string{
		"",
		strings.Repeat("a", maxLandingValueBytes+1),
		"has space",
		"line\nbreak",
		"tab\tvalue",
		"nonascii-\u00e4",
		"plus+value",
		"slash/value",
	}
	for _, v := range bad {
		if validLandingValue(v) {
			t.Fatalf("an unusable landing value was accepted")
		}
	}
	u, err := url.Parse("https://portal.test/auth?TabId=" + url.QueryEscape("has space"))
	if err != nil {
		t.Fatalf("parsing the test URL: %v", err)
	}
	if _, ok := landingQueryValue(u, LandingQueryTabID); ok {
		t.Fatal("a landing value with a space was accepted")
	}
	dup, err := url.Parse("https://portal.test/auth?TabId=one&TabId=two")
	if err != nil {
		t.Fatalf("parsing the duplicate test URL: %v", err)
	}
	if _, ok := landingQueryValue(dup, LandingQueryTabID); ok {
		t.Fatal("a repeated landing parameter was accepted")
	}
}

// landingRedirectTransport adds the landing query to the fake portal's
// callback redirect, so the final landing URL has the measured shape.
type landingRedirectTransport struct {
	base        http.RoundTripper
	landingPath string
	query       string
}

func (t *landingRedirectTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(r)
	if err != nil || resp == nil {
		return resp, err
	}
	if t.query != "" && resp.StatusCode >= 300 && resp.StatusCode < 400 &&
		resp.Header.Get("Location") == t.landingPath {
		resp.Header.Set("Location", t.landingPath+"?"+t.query)
	}
	return resp, nil
}

// landingLoginCore builds a core whose test service declares the landing
// secret and the constant language header. The caller closes it.
func landingLoginCore(t *testing.T, st *store.Store, p *fakeportal.Portal, query string, logs *bytes.Buffer) *Core {
	t.Helper()
	p.SetLoginRoutes("", "", LandingPathAuth)
	def := newTestService(p)
	binding, ok := testGovssoBinding(def, true)
	if !ok {
		t.Fatal("the test service has no GovSSO binding")
	}
	policy := testLoginPolicy(binding)
	policy.Landing = testLandingRule()
	policy.ConstantHeaders = []ConstantHeader{{Name: CurrentLanguageName, Value: CurrentLanguageET}}
	opts := testCoreOptions(st, p, def)
	opts.Policies = map[string]Policy{def.Name(): policy}
	opts.Transport = &landingRedirectTransport{base: p.Transport(), landingPath: LandingPathAuth, query: query}
	if logs != nil {
		opts.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		c.Close()
		t.Fatalf("Start returned an error: %v", err)
	}
	if err := c.Enable(runService, "admin"); err != nil {
		c.Close()
		t.Fatalf("Enable returned an error: %v", err)
	}
	return c
}

func finishLandingLogin(t *testing.T, c *Core, p *fakeportal.Portal) LoginView {
	t.Helper()
	p.LoginAs(testPrincipalID)
	p.ResetRequests()
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })
	return loginOf(c)
}

func runLandingData(t *testing.T, c *Core) *Response {
	t.Helper()
	var got *Response
	_, _, err := c.Run(context.Background(), runService, "", RunHooks{},
		func(ctx context.Context, op *Op) (any, error) {
			resp, err := op.Client.Do(ctx, execDataRequest(op.Subject.ID))
			if err != nil {
				return nil, err
			}
			if resp.Status != http.StatusOK {
				return nil, Errf(CodeUpstream, "data answered %d", resp.Status)
			}
			got = resp
			return "ok", nil
		})
	if err != nil {
		t.Fatalf("Run returned an error: %v", err)
	}
	return got
}

func landingHeadersPresent(t *testing.T, rec fakeportal.Recorded, wantSecret bool) {
	t.Helper()
	if wantSecret {
		if got := rec.Header.Get(LandingHeaderTabID); got != landingTestSecret {
			t.Fatalf("%s %s did not carry the landing secret header", rec.Method, rec.Path)
		}
	} else if got := rec.Header.Get(LandingHeaderTabID); got != "" {
		t.Fatalf("%s %s carried a landing secret header", rec.Method, rec.Path)
	}
	if got := rec.Header.Get(CurrentLanguageName); got != CurrentLanguageET {
		t.Fatalf("%s %s did not carry the constant header", rec.Method, rec.Path)
	}
}

// TestLandingLoginEndToEnd checks the whole login path: the value is captured,
// sent on login and later requests only to the portal origin, stored with the
// session, and absent from logs, audit, status and errors.
func TestLandingLoginEndToEnd(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(testPrincipalID, runPrincipalName)
	st := testStore(t)
	var logs bytes.Buffer
	c := landingLoginCore(t, st, p, landingTestQuery, &logs)
	t.Cleanup(c.Close)

	view := finishLandingLogin(t, c, p)
	if view.State != loginStateDone || view.Error != "" {
		t.Fatalf("the login ended in state %q with error %q, want done", view.State, view.Error)
	}
	row, err := st.LoadSession(runService)
	if err != nil {
		t.Fatalf("LoadSession returned an error: %v", err)
	}
	if row.LandingValue != landingTestSecret {
		t.Fatal("the stored session did not keep the landing value")
	}
	if row.LandingOrigin != "https://portal.test" {
		t.Fatalf("the stored session landing origin = %q, want https://portal.test", row.LandingOrigin)
	}

	// CompleteLogin's portal calls carry both headers; issuer hosts carry
	// neither.
	sawPortalAPI := false
	for _, rec := range p.Requests() {
		if rec.Host == "portal.test" && strings.HasPrefix(rec.Path, "/api/") {
			landingHeadersPresent(t, rec, true)
			sawPortalAPI = true
			continue
		}
		if rec.Host != "portal.test" {
			if rec.Header.Get(LandingHeaderTabID) != "" {
				t.Fatalf("issuer host %s received the landing secret", rec.Host)
			}
			if rec.Header.Get(CurrentLanguageName) != "" {
				t.Fatalf("issuer host %s received the constant header", rec.Host)
			}
		}
	}
	if !sawPortalAPI {
		t.Fatal("the login made no portal API request")
	}

	p.ResetRequests()
	resp := runLandingData(t, c)
	if resp.Header.Get(LandingHeaderTabID) != "" {
		t.Fatal("a response echo of the landing header reached the plugin")
	}
	reqs := p.Requests()
	if len(reqs) == 0 {
		t.Fatal("the post-login operation made no request")
	}
	for _, rec := range reqs {
		if rec.Host == "portal.test" && rec.Path == "/api/data" {
			landingHeadersPresent(t, rec, true)
		}
		if rec.Host != "portal.test" {
			if rec.Header.Get(LandingHeaderTabID) != "" || rec.Header.Get(CurrentLanguageName) != "" {
				t.Fatalf("another host %s received declared portal headers", rec.Host)
			}
		}
	}

	// The secret never reaches a log, an audit row, a status or a view.
	if strings.Contains(logs.String(), landingTestSecret) {
		t.Fatal("the log contains the landing secret")
	}
	rows, err := st.AuditList(0, 200)
	if err != nil {
		t.Fatalf("AuditList returned an error: %v", err)
	}
	for _, r := range rows {
		if strings.Contains(fmt.Sprintf("%+v", r), landingTestSecret) {
			t.Fatal("an audit row contains the landing secret")
		}
	}
	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if strings.Contains(fmt.Sprintf("%+v", status), landingTestSecret) ||
		strings.Contains(fmt.Sprintf("%+v", c.Login(runService)), landingTestSecret) {
		t.Fatal("a status or login view contains the landing secret")
	}
}

// TestLandingLoginMissingOrInvalidFails checks that a declared landing
// parameter that is missing, malformed or oversized fails the login with a
// fixed message and stores nothing.
func TestLandingLoginMissingOrInvalidFails(t *testing.T) {
	long := "LOCAL-SECRET-MARKER-" + strings.Repeat("x", maxLandingValueBytes)
	cases := []struct {
		name  string
		query string
		mark  string
	}{
		{"missing", "", ""},
		{"bad character", "TabId=LOCAL-SECRET-MARKER%20extra", "LOCAL-SECRET-MARKER"},
		{"too long", "TabId=" + long, "LOCAL-SECRET-MARKER"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := fakeportal.New(t)
			p.AddPerson(testPrincipalID, runPrincipalName)
			st := testStore(t)
			var logs bytes.Buffer
			c := landingLoginCore(t, st, p, tc.query, &logs)
			t.Cleanup(c.Close)

			view := finishLandingLogin(t, c, p)
			if view.State != loginStateFailed || view.Error != loginMsgLandingMissing {
				t.Fatalf("the login ended in state %q with error %q, want %q", view.State, view.Error, loginMsgLandingMissing)
			}
			if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("a failed landing login stored a session (LoadSession error %v)", err)
			}
			status, err := c.Status(runService)
			if err != nil {
				t.Fatalf("Status returned an error: %v", err)
			}
			if status.State != StateNotConnected {
				t.Fatalf("state after failed landing login = %q, want %q", status.State, StateNotConnected)
			}
			for _, rec := range p.Requests() {
				if rec.Path == "/api/auth/current-user" {
					t.Fatal("CompleteLogin ran although the declared landing value was missing")
				}
			}
			if tc.mark != "" {
				if strings.Contains(view.Error, tc.mark) || strings.Contains(logs.String(), tc.mark) {
					t.Fatal("the fixed failure or log contains the invalid landing value")
				}
			}
		})
	}
}

// TestLandingSurvivesRotationRestartAndEndsWithSession checks persistence
// across cookie rotation, a restart and session end.
func TestLandingSurvivesRotationRestartAndEndsWithSession(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(testPrincipalID, runPrincipalName)
	dir := filepath.Join(t.TempDir(), "state")
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open returned an error: %v", err)
	}
	var logs bytes.Buffer
	c := landingLoginCore(t, st, p, landingTestQuery, &logs)
	view := finishLandingLogin(t, c, p)
	if view.State != loginStateDone {
		c.Close()
		st.Close()
		t.Fatalf("the initial login ended in state %q with error %q", view.State, view.Error)
	}

	// Rotate the session cookie during an operation and check the secret stays.
	rotated := p.NewSession(testPrincipalID)
	p.SetCookieNext(http.MethodGet, "/api/data", &http.Cookie{
		Name: "__Host-SESSION", Value: rotated, Path: "/", Secure: true, HttpOnly: true,
	})
	p.ResetRequests()
	runLandingData(t, c)
	row, err := st.LoadSession(runService)
	if err != nil {
		t.Fatalf("LoadSession after rotation: %v", err)
	}
	if len(row.Cookies) != 1 || row.Cookies[0].Value != rotated {
		t.Fatal("the rotated cookie was not stored")
	}
	if row.LandingValue != landingTestSecret {
		t.Fatal("cookie rotation lost the landing value")
	}
	p.ResetRequests()
	runLandingData(t, c)
	reqs := p.Requests()
	if len(reqs) == 0 {
		t.Fatal("the post-rotation operation made no request")
	}
	dataRec := reqs[len(reqs)-1]
	if dataRec.Header.Get("Cookie") == "" || !strings.Contains(dataRec.Header.Get("Cookie"), rotated) {
		t.Fatal("the post-rotation operation did not send the rotated cookie")
	}
	landingHeadersPresent(t, dataRec, true)

	c.Close()
	if err := st.Close(); err != nil {
		t.Fatalf("closing the first store: %v", err)
	}

	st2, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopening the store: %v", err)
	}
	t.Cleanup(func() { st2.Close() })
	c2 := landingLoginCore(t, st2, p, landingTestQuery, &logs)
	t.Cleanup(c2.Close)
	fakeportal.Eventually(t, func() bool {
		status, err := c2.Status(runService)
		return err == nil && status.State == StateConnected
	})

	// Recovery and a later operation both send the stored secret.
	p.ResetRequests()
	runLandingData(t, c2)
	sawSecret := false
	for _, rec := range p.Requests() {
		if rec.Host == "portal.test" {
			landingHeadersPresent(t, rec, true)
			sawSecret = true
		}
	}
	if !sawSecret {
		t.Fatal("no portal request carried the recovered headers")
	}
	row2, err := st2.LoadSession(runService)
	if err != nil {
		t.Fatalf("LoadSession after restart: %v", err)
	}
	if row2.LandingValue != landingTestSecret || row2.LandingOrigin != "https://portal.test" {
		t.Fatal("restart lost the landing value or its origin")
	}

	// Ending the session removes the stored secret with it.
	if err := c2.Disable(runService, "admin"); err != nil {
		t.Fatalf("Disable returned an error: %v", err)
	}
	if _, err := st2.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the session row survived Disable (LoadSession error %v)", err)
	}
}

// TestDeclaredNothingUnchanged checks that a portal with no declarations gets
// none of the new headers and is not required to carry a landing value.
func TestDeclaredNothingUnchanged(t *testing.T) {
	c, p, st := newFinishTest(t)
	view := finishLandingLogin(t, c, p)
	if view.State != loginStateDone {
		t.Fatalf("the plain login ended in state %q with error %q", view.State, view.Error)
	}
	row, err := st.LoadSession(runService)
	if err != nil {
		t.Fatalf("LoadSession returned an error: %v", err)
	}
	if row.LandingValue != "" {
		t.Fatal("a portal declaring no landing rule stored a landing value")
	}
	for _, rec := range p.Requests() {
		if rec.Header.Get(LandingHeaderTabID) != "" || rec.Header.Get(CurrentLanguageName) != "" {
			t.Fatalf("a portal declaring nothing received declared headers on %s %s", rec.Method, rec.Path)
		}
	}
}

// TestLandingClientBoundaries checks response-header stripping, plugin refusal
// and the narrow constant-header allowlist on the data client.
type originChangingService struct {
	*testService
	origin string
}

func (s *originChangingService) Origin() string { return s.origin }

func clientSecretSession(t *testing.T, p *fakeportal.Portal) *session {
	t.Helper()
	sess := testSession(t, p, testPrincipalID)
	policy := Policy{
		Landing:         testLandingRule(),
		ConstantHeaders: []ConstantHeader{{Name: CurrentLanguageName, Value: CurrentLanguageET}},
	}
	applySessionPolicyHeaders(sess, &policy)
	sess.portalOrigin = "https://portal.test"
	sess.landingValue = landingTestSecret
	return sess
}

func TestLandingClientBoundaries(t *testing.T) {
	p := fakeportal.New(t)
	secretSession := func() *session {
		return clientSecretSession(t, p)
	}

	t.Run("echoed response header is stripped in mixed casing", func(t *testing.T) {
		h := http.Header{
			"tAbId":  {"echoed-secret"},
			"TABID":  {"second-echo"},
			"X-Keep": {"keep-me"},
		}
		cleaned := cleanResponseHeader(h, LandingHeaderTabID)
		for name := range cleaned {
			if strings.EqualFold(name, LandingHeaderTabID) {
				t.Fatalf("cleanResponseHeader kept response header %q", name)
			}
		}
		if got := http.Header(cleaned).Get("X-Keep"); got != "keep-me" {
			t.Fatal("cleanResponseHeader dropped a harmless header")
		}

		var sentSecret, sentLanguage string
		sess := secretSession()
		sess.httpc.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			sentSecret = r.Header.Get(LandingHeaderTabID)
			sentLanguage = r.Header.Get(CurrentLanguageName)
			echoURL := "https://portal.test/auth?TabId=" + landingTestSecret + "&keep=1"
			return &http.Response{
				StatusCode: http.StatusOK,
				Header: http.Header{
					"tAbId":            {"echoed-secret"},
					"Location":         {echoURL},
					"Content-Location": {echoURL},
					"X-Echo":           {echoURL},
					"X-Keep":           {"keep-me"},
				},
				Body: io.NopCloser(bytes.NewReader([]byte(`{"url":"` + echoURL + `"}`))),
			}, nil
		})
		cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
		resp, err := cl.Do(context.Background(), dataRequest())
		if err != nil {
			t.Fatalf("Do returned an error: %v", err)
		}
		if sentSecret != landingTestSecret || sentLanguage != CurrentLanguageET {
			t.Fatal("the client did not send the declared headers")
		}
		for name := range resp.Header {
			if strings.EqualFold(name, LandingHeaderTabID) {
				t.Fatalf("the plugin response exposed %q", name)
			}
		}
		for name, values := range resp.Header {
			for _, value := range values {
				if strings.Contains(value, landingTestSecret) || strings.Contains(value, LandingQueryTabID) {
					t.Fatalf("response header %q exposed the landing parameter", name)
				}
			}
		}
		if strings.Contains(string(resp.Body), landingTestSecret) || strings.Contains(string(resp.Body), LandingQueryTabID) {
			t.Fatal("the plugin response body exposed the landing parameter")
		}
		if resp.Header.Get("X-Keep") != "keep-me" {
			t.Fatal("the plugin response lost a harmless header")
		}
	})

	t.Run("unremovable response echo fails closed", func(t *testing.T) {
		sess := secretSession()
		sess.httpc.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"X-Echo": {landingTestSecret}},
				Body:       io.NopCloser(bytes.NewReader([]byte("echo " + landingTestSecret))),
			}, nil
		})
		cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
		resp, err := cl.Do(context.Background(), dataRequest())
		if resp != nil {
			t.Fatal("a response with an unremovable echo was returned")
		}
		if err == nil || err.Error() != "upstream_failure: response carried a protected value" {
			t.Fatalf("error = %v, want the fixed protected-value error", err)
		}
		if strings.Contains(err.Error(), landingTestSecret) {
			t.Fatal("the fixed error exposed the landing secret")
		}
	})

	t.Run("undeclared portal response headers stay unchanged", func(t *testing.T) {
		sess := testSession(t, p, testPrincipalID)
		sess.httpc.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			header := http.Header{"X-Keep": {"keep-me"}}
			header.Set("TabId", "portal-value")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     header,
				Body:       io.NopCloser(bytes.NewReader([]byte(`{"ok":true}`))),
			}, nil
		})
		cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
		resp, err := cl.Do(context.Background(), dataRequest())
		if err != nil {
			t.Fatalf("Do returned an error: %v", err)
		}
		if resp.Header.Get("TabId") != "portal-value" {
			t.Fatal("an undeclared portal lost its own response header")
		}
	})

	t.Run("declared headers never follow a changed origin", func(t *testing.T) {
		svc := &originChangingService{testService: newTestService(p), origin: p.URL}
		var gotSecret, gotLanguage string
		sess := secretSession()
		sess.httpc.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotSecret = r.Header.Get(LandingHeaderTabID)
			gotLanguage = r.Header.Get(CurrentLanguageName)
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader([]byte(`{}`)))}, nil
		})
		cl := &client{sess: sess, def: svc, agent: true, closed: &atomic.Bool{}}
		if _, err := cl.Do(context.Background(), dataRequest()); err != nil {
			t.Fatalf("same-origin request returned an error: %v", err)
		}
		if gotSecret != landingTestSecret || gotLanguage != CurrentLanguageET {
			t.Fatal("the bound portal origin did not receive the declared headers")
		}
		for _, changed := range []string{"https://portal.test:8443", "https://other.test"} {
			svc.origin = changed
			gotSecret, gotLanguage = "sentinel", "sentinel"
			req := dataRequest()
			req.Header[CurrentLanguageName] = []string{CurrentLanguageET}
			if _, err := cl.Do(context.Background(), req); err != nil {
				t.Fatalf("changed-origin request returned an error: %v", err)
			}
			if gotSecret != "" || gotLanguage != "" {
				t.Fatalf("changed origin %s received declared portal headers", changed)
			}
		}
	})

	t.Run("plugin cannot set the landing header", func(t *testing.T) {
		var hits atomic.Int32
		sess := secretSession()
		sess.httpc.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			hits.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader([]byte(`{}`)))}, nil
		})
		cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
		for _, header := range []http.Header{
			{LandingHeaderTabID: {"attacker"}},
			{"TABID": {"attacker"}},
		} {
			req := dataRequest()
			for name, values := range header {
				req.Header[name] = values
			}
			_, err := cl.Do(context.Background(), req)
			if err == nil || err.Error() != "bad_request: header not allowed" {
				t.Fatalf("plugin header %v gave %v, want header not allowed", header, err)
			}
		}
		if hits.Load() != 0 {
			t.Fatalf("a refused plugin header sent %d request(s)", hits.Load())
		}
	})

	t.Run("constant header allowlist is exact and declarative", func(t *testing.T) {
		var gotLanguage string
		sess := secretSession()
		sess.httpc.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotLanguage = r.Header.Get(CurrentLanguageName)
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader([]byte(`{}`)))}, nil
		})
		cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
		req := dataRequest()
		req.Header[CurrentLanguageName] = []string{CurrentLanguageET}
		if _, err := cl.Do(context.Background(), req); err != nil {
			t.Fatalf("the declared constant header was refused: %v", err)
		}
		if gotLanguage != CurrentLanguageET {
			t.Fatal("the declared constant header was not sent")
		}
		bad := dataRequest()
		bad.Header.Set(CurrentLanguageName, "de")
		if _, err := cl.Do(context.Background(), bad); err == nil || err.Error() != "bad_request: header not allowed" {
			t.Fatalf("a wrong constant value gave %v, want header not allowed", err)
		}
		undeclared := testSession(t, p, testPrincipalID)
		undeclared.httpc.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader([]byte(`{}`)))}, nil
		})
		clUndeclared := &client{sess: undeclared, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
		reqUndeclared := dataRequest()
		reqUndeclared.Header.Set(CurrentLanguageName, CurrentLanguageET)
		if _, err := clUndeclared.Do(context.Background(), reqUndeclared); err == nil || err.Error() != "bad_request: header not allowed" {
			t.Fatalf("an undeclared portal accepted currentLanguage: %v", err)
		}
	})
}

// TestPolicyLandingAndConstantValidation checks the declaration rules.
func TestPolicyLandingAndConstantValidation(t *testing.T) {
	base := goodPolicy()
	ok := base
	ok.Landing = testLandingRule()
	ok.ConstantHeaders = []ConstantHeader{{Name: CurrentLanguageName, Value: CurrentLanguageET}}
	if err := ValidatePolicy(ok, policyOrigin); err != nil {
		t.Fatalf("ValidatePolicy of valid landing declarations returned an error: %v", err)
	}
	cases := []struct {
		name string
		mut  func(*Policy)
	}{
		{"missing landing path", func(p *Policy) { p.Landing = LandingRule{Query: LandingQueryTabID, Header: LandingHeaderTabID} }},
		{"wrong landing path", func(p *Policy) {
			p.Landing = LandingRule{Path: "/login", Query: LandingQueryTabID, Header: LandingHeaderTabID}
		}},
		{"unsafe query name", func(p *Policy) {
			p.Landing = LandingRule{Path: LandingPathAuth, Query: "Tab=Id", Header: LandingHeaderTabID}
		}},
		{"reserved landing header", func(p *Policy) {
			p.Landing = LandingRule{Path: LandingPathAuth, Query: LandingQueryTabID, Header: "Cookie"}
		}},
		{"currentLanguage landing header", func(p *Policy) {
			p.Landing = LandingRule{Path: LandingPathAuth, Query: LandingQueryTabID, Header: CurrentLanguageName}
		}},
		{"Cf-Ray landing header", func(p *Policy) {
			p.Landing = LandingRule{Path: LandingPathAuth, Query: LandingQueryTabID, Header: "Cf-Ray"}
		}},
		{"unsupported constant", func(p *Policy) {
			p.ConstantHeaders = []ConstantHeader{{Name: "X-Other", Value: "et"}}
		}},
		{"wrong currentLanguage value", func(p *Policy) {
			p.ConstantHeaders = []ConstantHeader{{Name: CurrentLanguageName, Value: "en"}}
		}},
		{"duplicate constant", func(p *Policy) {
			p.ConstantHeaders = []ConstantHeader{
				{Name: CurrentLanguageName, Value: CurrentLanguageET},
				{Name: CurrentLanguageName, Value: CurrentLanguageET},
			}
		}},
		{"constant collides with landing", func(p *Policy) {
			p.Landing = LandingRule{Path: LandingPathAuth, Query: LandingQueryTabID, Header: CurrentLanguageName}
			p.ConstantHeaders = []ConstantHeader{{Name: CurrentLanguageName, Value: CurrentLanguageET}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := ok
			tc.mut(&p)
			if err := ValidatePolicy(p, policyOrigin); err == nil {
				t.Fatal("ValidatePolicy accepted an invalid declaration")
			}
		})
	}
}
