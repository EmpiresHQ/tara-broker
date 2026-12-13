package tara

import (
	"net/http"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
)

// DefaultUserAgent is the browser every request to a portal claims to be. A
// portal session belongs to a browser, so the core always sends one.
const DefaultUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"

// session is one portal session: the cookies, the HTTP client that carries
// them, and the times we know about it. Every field is guarded by the state
// mutex of the service the session belongs to (svc.mu from E3-T7 on).
type session struct {
	gen       uint64 // the service generation this session belongs to
	jar       *Jar
	httpc     *http.Client
	userAgent string
	expiresAt time.Time
	// refreshedAt is when the portal last extended the session; it is not the
	// same as expiresAt moving, which liveness also does.
	refreshedAt time.Time
	// unsettledSince is when an identity switch became ambiguous; zero when the
	// session is not flagged.
	unsettledSince time.Time
}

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
