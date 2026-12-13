package tara

import (
	"net/http"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
)

// DefaultUserAgent is the browser every request to a portal claims to be. A
// portal session belongs to a browser, so the core always sends one.
const DefaultUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"

// session is declared in svc.go: it belongs to the service state, whose
// fields E3-T7 fixed there.

// newSession builds a session from stored cookies: a jar holding them, and an
// HTTP client that carries that jar, follows no redirect, and gives up after
// one request timeout.
func newSession(gen uint64, userAgent string, cookies []store.Cookie, transport http.RoundTripper, now func() time.Time, allowInsecure bool) *session {
	jar := NewJar(now, allowInsecure)
	jar.Load(cookies)
	return &session{
		gen:       gen,
		jar:       jar,
		userAgent: userAgent,
		httpc: &http.Client{
			Transport:     transport,
			Jar:           jar,
			Timeout:       RequestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}
