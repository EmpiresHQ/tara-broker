package fakeportal

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"
)

// Transport returns a RoundTripper that serves exact origins from routes and
// fails closed for every other origin. Keys of routes are exact origins
// ("https://portal.test" or "http://127.0.0.1:8080"); an entry that is not an
// exact origin or has no handler is never registered. There is no default or
// fallback transport: an unmatched origin makes no request at all.
func Transport(routes map[string]http.Handler) http.RoundTripper {
	registered := make(map[string]http.Handler, len(routes))
	for key, handler := range routes {
		if handler == nil {
			continue
		}
		origin, ok := exactOriginKey(key)
		if !ok {
			continue
		}
		if _, dup := registered[origin]; dup {
			continue
		}
		registered[origin] = handler
	}
	return &originTransport{routes: registered}
}

// originTransport serves exact origins from a fixed table. It never holds a
// default transport.
type originTransport struct {
	routes map[string]http.Handler
}

// RoundTrip serves r through the handler of its exact origin. Any request
// that does not name an exact origin of the table is refused.
func (t *originTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r == nil || r.URL == nil {
		return nil, fmt.Errorf("fakeportal: request without a URL")
	}
	if r.Body != nil {
		defer r.Body.Close()
	}
	origin, ok := requestOrigin(r.URL)
	if !ok {
		return nil, fmt.Errorf("fakeportal: request has no exact origin")
	}
	handler, registered := t.routes[origin]
	if !registered || handler == nil {
		return nil, fmt.Errorf("fakeportal: no route to origin %q", origin)
	}
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, r)
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	resp := recorder.Result()
	resp.Request = r
	return resp, nil
}

// exactOriginKey canonicalizes a route table key. It accepts only an exact
// http or https origin: no userinfo, path, query or fragment. A trailing
// slash is tolerated; every other path is refused.
func exactOriginKey(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	if u.Path != "" && u.Path != "/" {
		return "", false
	}
	return originOfURL(u)
}

// requestOrigin canonicalizes the origin of a request URL.
func requestOrigin(u *url.URL) (string, bool) {
	if u == nil || u.User != nil {
		return "", false
	}
	return originOfURL(u)
}

// originOfURL builds "scheme://host[:port]" in lower case. The scheme must be
// http or https and the host non-empty.
func originOfURL(u *url.URL) (string, bool) {
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	host := strings.ToLower(u.Host)
	if host == "" {
		return "", false
	}
	return scheme + "://" + host, true
}

// PendingDeadlines returns the due times of the timers currently waiting on
// the clock, in registration order.
func (c *FakeClock) PendingDeadlines() []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]time.Time, 0, len(c.waiters))
	for _, w := range c.waiters {
		out = append(out, w.at)
	}
	return out
}

// ClearWaiters forgets every timer waiting on the clock. It is for test
// helpers that closed the worker which owned those timers.
func (c *FakeClock) ClearWaiters() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waiters = nil
}

// NextWaiterSignal returns a channel that is closed when the clock next gains
// a pending timer.
func (c *FakeClock) NextWaiterSignal() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.changed == nil {
		c.changed = make(chan struct{})
	}
	return c.changed
}
