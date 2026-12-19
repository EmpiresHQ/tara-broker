package fakeportal

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// transportRequest builds a request to rawURL.
func transportRequest(t *testing.T, method, rawURL, body string) *http.Request {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, rawURL, r)
	if err != nil {
		t.Fatalf("building a request to a test origin: %v", err)
	}
	return req
}

// newAnswerHandler returns a handler that records its calls and answers the
// exact status, header and body.
func newAnswerHandler(hits *int, status int, header, body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*hits++
		if header != "" {
			w.Header().Set("X-Test-Answer", header)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
}

// TestUnmatchedOriginDenied proves the exact-origin transport fails closed:
// unmatched origins (another host, another scheme, a foreign port, a suffix
// lookalike, a path-keyed route and an empty table) get no answer and reach no
// handler. The matched origin still gets the exact handler answer.
func TestUnmatchedOriginDenied(t *testing.T) {
	hits := 0
	routes := map[string]http.Handler{
		"https://portal.test": newAnswerHandler(&hits, http.StatusCreated, "matched", "answer-body"),
	}
	rt := Transport(routes)
	if rt == nil {
		t.Fatal("Transport returned nil")
	}

	req := transportRequest(t, http.MethodPost, "https://portal.test/api/data?x=1", "request-body")
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("the matched origin was not served: %v", err)
	}
	if resp == nil {
		t.Fatal("the matched origin got no response")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("matched status = %d, want %d", resp.StatusCode, http.StatusCreated)
	}
	if got := resp.Header.Get("X-Test-Answer"); got != "matched" {
		t.Fatalf("matched header = %q, want %q", got, "matched")
	}
	body, rerr := io.ReadAll(resp.Body)
	if rerr != nil {
		t.Fatalf("reading the matched answer: %v", rerr)
	}
	if string(body) != "answer-body" {
		t.Fatalf("matched body = %q, want %q", string(body), "answer-body")
	}
	if resp.Request != req {
		t.Fatal("the response does not carry the request")
	}
	if hits != 1 {
		t.Fatalf("handler hits = %d after the matched request, want 1", hits)
	}

	unmatched := []string{
		"https://other.test/api/data",
		"http://portal.test/api/data",
		"https://portal.test:8443/api/data",
		"https://portal.test.other/api/data",
	}
	for _, target := range unmatched {
		req := transportRequest(t, http.MethodGet, target, "")
		resp, err := rt.RoundTrip(req)
		if err == nil {
			if resp != nil {
				_ = resp.Body.Close()
			}
			t.Fatalf("unmatched request was answered instead of denied")
		}
		if resp != nil {
			t.Fatalf("unmatched request returned a response together with an error")
		}
	}
	if hits != 1 {
		t.Fatalf("handler hits = %d after unmatched requests, want 1", hits)
	}

	// A route key with a path is not an exact origin: it registers nothing.
	pathHits := 0
	pathRT := Transport(map[string]http.Handler{
		"https://portal.test/api": newAnswerHandler(&pathHits, http.StatusOK, "", "prefix"),
	})
	if resp, err := pathRT.RoundTrip(transportRequest(t, http.MethodGet, "https://portal.test/api/data", "")); err == nil {
		if resp != nil {
			_ = resp.Body.Close()
		}
		t.Fatal("a path-keyed route answered a request")
	}
	if pathHits != 0 {
		t.Fatalf("a path-keyed route reached its handler %d time(s), want 0", pathHits)
	}

	// An empty or nil table denies everything.
	for _, empty := range []map[string]http.Handler{nil, {}} {
		emptyRT := Transport(empty)
		if resp, err := emptyRT.RoundTrip(transportRequest(t, http.MethodGet, "https://portal.test/", "")); err == nil {
			if resp != nil {
				_ = resp.Body.Close()
			}
			t.Fatal("an empty route table answered a request")
		}
	}
}

// TestTransportServesRequestShape checks the served request reaches the
// handler with its method, path, query, header and body intact.
func TestTransportServesRequestShape(t *testing.T) {
	var gotMethod, gotPath, gotQuery, gotHeader, gotBody string
	rt := Transport(map[string]http.Handler{
		"https://portal.test/": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			gotMethod, gotPath, gotQuery = r.Method, r.URL.Path, r.URL.RawQuery
			gotHeader, gotBody = r.Header.Get("X-Test-Header"), string(raw)
			w.WriteHeader(http.StatusOK)
		}),
	})
	req := transportRequest(t, http.MethodPost, "https://portal.test/a/b?q=1", "payload")
	req.Header.Set("X-Test-Header", "value")
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("the matched origin was not served: %v", err)
	}
	defer resp.Body.Close()
	if gotMethod != http.MethodPost || gotPath != "/a/b" || gotQuery != "q=1" {
		t.Fatalf("handler saw %s path %q query %q, want POST /a/b q=1", gotMethod, gotPath, gotQuery)
	}
	if gotHeader != "value" || gotBody != "payload" {
		t.Fatalf("handler saw header %q body %q, want value/payload", gotHeader, gotBody)
	}
}
