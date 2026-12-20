package tara

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// jarBaseTime is the moment every jar test starts from.
var jarBaseTime = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

// jarClock is the injected time of the jar tests.
type jarClock struct{ t time.Time }

func (c *jarClock) Now() time.Time { return c.t }

func (c *jarClock) Advance(d time.Duration) { c.t = c.t.Add(d) }

func newJar(t *testing.T, allowInsecure bool) (*Jar, *jarClock) {
	t.Helper()
	clk := &jarClock{t: jarBaseTime}
	return NewJar(clk.Now, allowInsecure), clk
}

func jarURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("bad URL in the test itself: %q: %v", raw, err)
	}
	return u
}

// onlyCookie fails the test unless cs holds exactly one cookie, and returns it.
func onlyCookie(t *testing.T, cs []*http.Cookie, want string) *http.Cookie {
	t.Helper()
	if len(cs) != 1 {
		t.Fatalf("got %d cookies, want exactly 1 named %q", len(cs), want)
	}
	if cs[0].Name != want {
		t.Fatalf("got cookie %q, want %q", cs[0].Name, want)
	}
	return cs[0]
}

// wantNames fails the test unless cs holds exactly these names, in this order.
func wantNames(t *testing.T, cs []*http.Cookie, want ...string) {
	t.Helper()
	if len(cs) != len(want) {
		t.Fatalf("got %d cookies, want %d", len(cs), len(want))
	}
	for i, name := range want {
		if cs[i].Name != name {
			t.Fatalf("cookie %d is %q, want %q", i, cs[i].Name, name)
		}
	}
}

func TestHostOnlyNotSentToSubdomain(t *testing.T) {
	j, _ := newJar(t, false)
	j.SetCookies(jarURL(t, "https://portal.test/api/x"),
		[]*http.Cookie{{Name: "sid", Value: "v1"}})

	snap := j.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("snapshot holds %d cookies, want 1", len(snap))
	}
	got := snap[0]
	if got.Name != "sid" || got.Domain != "portal.test" || !got.HostOnly || got.Path != "/api" {
		t.Fatalf("stored cookie: name=%q domain=%q hostOnly=%v path=%q, want sid/portal.test/true//api",
			got.Name, got.Domain, got.HostOnly, got.Path)
	}

	if n := len(j.Cookies(jarURL(t, "https://sub.portal.test/api/x"))); n != 0 {
		t.Fatalf("host-only cookie sent to a subdomain: %d cookies, want 0", n)
	}
	c := onlyCookie(t, j.Cookies(jarURL(t, "https://portal.test/api/x")), "sid")
	if c.Value != "v1" {
		t.Fatalf("cookie %q carries the wrong value", c.Name)
	}
	if c.Domain != "" || c.Path != "" || c.Secure || c.HttpOnly {
		t.Fatalf("returned cookie carries attributes: domain=%q path=%q secure=%v httpOnly=%v, want only name and value",
			c.Domain, c.Path, c.Secure, c.HttpOnly)
	}
}

func TestDomainCookieSentToSubdomain(t *testing.T) {
	j, _ := newJar(t, false)
	j.SetCookies(jarURL(t, "https://portal.test/"),
		[]*http.Cookie{{Name: "dom", Value: "v1", Domain: ".Portal.TEST"}})

	snap := j.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("snapshot holds %d cookies, want 1", len(snap))
	}
	got := snap[0]
	if got.Name != "dom" || got.Domain != "portal.test" || got.HostOnly {
		t.Fatalf("stored cookie: name=%q domain=%q hostOnly=%v, want dom/portal.test/false",
			got.Name, got.Domain, got.HostOnly)
	}

	wantNames(t, j.Cookies(jarURL(t, "https://sub.portal.test/")), "dom")
	wantNames(t, j.Cookies(jarURL(t, "https://portal.test/")), "dom")
	wantNames(t, j.Cookies(jarURL(t, "https://deep.sub.portal.test/")), "dom")
	if n := len(j.Cookies(jarURL(t, "https://portal.test.evil.test/"))); n != 0 {
		t.Fatalf("domain cookie sent to a look-alike host: %d cookies, want 0", n)
	}
	if n := len(j.Cookies(jarURL(t, "https://other.test/"))); n != 0 {
		t.Fatalf("domain cookie sent to a foreign host: %d cookies, want 0", n)
	}
}

func TestForeignDomainRejected(t *testing.T) {
	j, _ := newJar(t, false)
	j.SetCookies(jarURL(t, "https://portal.test/"), []*http.Cookie{
		{Name: "evil", Value: "v1", Domain: "evil.test"},
		{Name: "lookalike", Value: "v1", Domain: "portal.test"},
		{Name: "empty", Value: "v1", Domain: "."},
		{Name: "", Value: "v1"},
		nil,
	})

	// Only "lookalike" survives: the request host portal.test is neither
	// evil.test nor something ending in ".evil.test"; a "." domain has nothing
	// left after the leading dot and a nameless cookie is not stored.
	snap := j.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("snapshot holds %d cookies, want 1", len(snap))
	}
	if snap[0].Name != "lookalike" || snap[0].Domain != "portal.test" || snap[0].HostOnly {
		t.Fatalf("stored cookie: name=%q domain=%q hostOnly=%v, want lookalike/portal.test/false",
			snap[0].Name, snap[0].Domain, snap[0].HostOnly)
	}
	if n := len(j.Cookies(jarURL(t, "https://evil.test/"))); n != 0 {
		t.Fatalf("cookie stored for a foreign domain: %d cookies, want 0", n)
	}
	// Setting on a host name that merely ends with the cookie domain is a
	// foreign domain too: the request host must equal it or end with "."+domain.
	j.SetCookies(jarURL(t, "https://notportal.test/"),
		[]*http.Cookie{{Name: "sneaky", Value: "v1", Domain: "portal.test"}})
	if n := len(j.Snapshot()); n != 1 {
		t.Fatalf("snapshot holds %d cookies after a look-alike set, want 1", n)
	}
}

func TestPathMatch(t *testing.T) {
	const (
		yes = true
		no  = false
	)
	cases := []struct {
		cookiePath  string
		requestPath string
		sent        bool
	}{
		{"/", "/api", yes},
		{"/", "/api/x", yes},
		{"/", "/apix", yes},
		{"/api", "/api", yes},
		{"/api", "/api/x", yes},
		{"/api", "/apix", no},
		{"/api", "/", no},
		{"/api/", "/api", no},
		{"/api/", "/api/x", yes},
		{"/api/", "/apix", no},
		{"/api/x", "/api/x", yes},
		{"/api/x", "/api/xy", no},
	}
	for _, tc := range cases {
		j, _ := newJar(t, false)
		j.SetCookies(jarURL(t, "https://portal.test/"),
			[]*http.Cookie{{Name: "c", Value: "v1", Path: tc.cookiePath}})
		got := len(j.Cookies(jarURL(t, "https://portal.test"+tc.requestPath))) == 1
		if got != tc.sent {
			t.Errorf("cookie path %q with request path %q: sent=%v, want %v",
				tc.cookiePath, tc.requestPath, got, tc.sent)
		}
	}
}

func TestDefaultPath(t *testing.T) {
	cases := []struct {
		requestURL string
		cookiePath string // as sent by the portal; "" and "api" have no path
		want       string
	}{
		{"https://portal.test/a/b/c", "", "/a/b"},
		{"https://portal.test/a/b/c", "api", "/a/b"},
		{"https://portal.test/a/b/c?q=1", "", "/a/b"},
		{"https://portal.test/a", "", "/"},
		{"https://portal.test/", "", "/"},
		{"https://portal.test", "", "/"},
		{"https://portal.test/", "/explicit", "/explicit"},
	}
	for _, tc := range cases {
		j, _ := newJar(t, false)
		u := jarURL(t, tc.requestURL)
		j.SetCookies(u, []*http.Cookie{{Name: "c", Value: "v1", Path: tc.cookiePath}})
		snap := j.Snapshot()
		if len(snap) != 1 {
			t.Fatalf("%q: snapshot holds %d cookies, want 1", tc.requestURL, len(snap))
		}
		if snap[0].Path != tc.want {
			t.Errorf("%q with cookie path %q: stored path %q, want %q",
				tc.requestURL, tc.cookiePath, snap[0].Path, tc.want)
		}
		// The stored path is a real path: a request below it gets the cookie.
		probe := jarURL(t, "https://portal.test"+strings.TrimSuffix(tc.want, "/")+"/x")
		if n := len(j.Cookies(probe)); n != 1 {
			t.Errorf("%q with cookie path %q: %d cookies sent to %q, want 1",
				tc.requestURL, tc.want, n, probe.Path)
		}
	}

	// The default path is a real restriction, not "/".
	j, _ := newJar(t, false)
	j.SetCookies(jarURL(t, "https://portal.test/a/b/c"), []*http.Cookie{{Name: "c", Value: "v1"}})
	if n := len(j.Cookies(jarURL(t, "https://portal.test/a/x"))); n != 0 {
		t.Fatalf("cookie of /a/b/ sent to /a/x: %d cookies, want 0", n)
	}
}

func TestMaxAgeBeatsExpires(t *testing.T) {
	j, clk := newJar(t, false)
	u := jarURL(t, "https://portal.test/")

	j.SetCookies(u, []*http.Cookie{{
		Name:    "m",
		Value:   "v1",
		MaxAge:  100,
		Expires: jarBaseTime.Add(-time.Hour),
	}})
	snap := j.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("snapshot holds %d cookies, want 1: MaxAge must beat an expiry in the past", len(snap))
	}
	if want := jarBaseTime.Unix() + 100; snap[0].Expires != want {
		t.Fatalf("stored expiry %d, want %d (now + MaxAge)", snap[0].Expires, want)
	}
	wantNames(t, j.Cookies(u), "m")

	clk.Advance(101 * time.Second)
	if n := len(j.Cookies(u)); n != 0 {
		t.Fatalf("%d cookies still sent after MaxAge ran out, want 0", n)
	}
}

func TestSecureNeedsHTTPS(t *testing.T) {
	j, _ := newJar(t, false)
	j.SetCookies(jarURL(t, "https://portal.test/"), []*http.Cookie{
		{Name: "plain", Value: "v1"},
		{Name: "sec", Value: "v1", Secure: true},
	})

	wantNames(t, j.Cookies(jarURL(t, "https://portal.test/")), "plain", "sec")
	wantNames(t, j.Cookies(jarURL(t, "http://portal.test/")), "plain")
}

func TestSecureOverHTTPWhenAllowed(t *testing.T) {
	j, _ := newJar(t, true)
	j.SetCookies(jarURL(t, "https://portal.test/"), []*http.Cookie{
		{Name: "plain", Value: "v1"},
		{Name: "sec", Value: "v1", Secure: true},
	})

	wantNames(t, j.Cookies(jarURL(t, "http://portal.test/")), "plain", "sec")
	wantNames(t, j.Cookies(jarURL(t, "https://portal.test/")), "plain", "sec")
}

func TestExpiryAndMaxAge(t *testing.T) {
	u := jarURL(t, "https://portal.test/")

	// An Expires in the future is stored and sent until it passes; at the
	// moment itself it is already gone.
	j, clk := newJar(t, false)
	j.SetCookies(u, []*http.Cookie{{
		Name:    "e",
		Value:   "v1",
		Expires: jarBaseTime.Add(60 * time.Second),
	}})
	snap := j.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("snapshot holds %d cookies, want 1", len(snap))
	}
	if want := jarBaseTime.Unix() + 60; snap[0].Expires != want {
		t.Fatalf("stored expiry %d, want %d", snap[0].Expires, want)
	}
	wantNames(t, j.Cookies(u), "e")
	clk.Advance(59 * time.Second)
	wantNames(t, j.Cookies(u), "e")
	clk.Advance(1 * time.Second)
	if n := len(j.Cookies(u)); n != 0 {
		t.Fatalf("%d cookies sent at the moment of expiry, want 0", n)
	}

	// MaxAge counts from the moment the cookie was stored.
	j, clk = newJar(t, false)
	j.SetCookies(u, []*http.Cookie{{Name: "a", Value: "v1", MaxAge: 30}})
	wantNames(t, j.Cookies(u), "a")
	clk.Advance(31 * time.Second)
	if n := len(j.Cookies(u)); n != 0 {
		t.Fatalf("%d cookies sent after MaxAge ran out, want 0", n)
	}

	// MaxAge == 0: Expires decides. A past Expires is not stored at all.
	j, _ = newJar(t, false)
	j.SetCookies(u, []*http.Cookie{{
		Name:    "p",
		Value:   "v1",
		Expires: jarBaseTime.Add(-time.Second),
	}})
	if n := len(j.Snapshot()); n != 0 {
		t.Fatalf("snapshot holds %d cookies, want 0: an expiry in the past must not be stored", n)
	}

	// A session cookie (no expiry) stays until it is deleted.
	j, clk = newJar(t, false)
	j.SetCookies(u, []*http.Cookie{{Name: "s", Value: "v1"}})
	clk.Advance(24 * time.Hour)
	snap = j.Snapshot()
	if len(snap) != 1 || snap[0].Expires != 0 {
		t.Fatalf("session cookie: %d cookies stored, expiry %d, want 1 cookie with expiry 0", len(snap), snapExpiry(snap))
	}
	wantNames(t, j.Cookies(u), "s")
}

// snapExpiry reports the expiry of the first cookie of a snapshot, or -1.
func snapExpiry(snap []store.Cookie) int64 {
	if len(snap) == 0 {
		return -1
	}
	return snap[0].Expires
}

func TestDeleteByMaxAge(t *testing.T) {
	j, _ := newJar(t, false)
	u := jarURL(t, "https://portal.test/p")

	j.SetCookies(u, []*http.Cookie{{Name: "d", Value: "v1"}})
	if n := len(j.Snapshot()); n != 1 {
		t.Fatalf("snapshot holds %d cookies, want 1", n)
	}
	j.ClearDirty()
	if j.Dirty() {
		t.Fatalf("jar still dirty after ClearDirty")
	}

	j.SetCookies(u, []*http.Cookie{{Name: "d", MaxAge: -1}})
	if n := len(j.Snapshot()); n != 0 {
		t.Fatalf("snapshot holds %d cookies after a negative MaxAge, want 0", n)
	}
	if !j.Dirty() {
		t.Fatalf("deleting a stored cookie left the jar clean")
	}
	if n := len(j.Cookies(u)); n != 0 {
		t.Fatalf("%d cookies sent after a negative MaxAge, want 0", n)
	}

	// Deleting a cookie that was never stored is not a change.
	j.ClearDirty()
	j.SetCookies(u, []*http.Cookie{{Name: "missing", MaxAge: -1}})
	if j.Dirty() {
		t.Fatalf("deleting an unknown cookie marked the jar dirty")
	}
}

func TestSnapshotLoadRoundTrip(t *testing.T) {
	j, _ := newJar(t, false)
	j.SetCookies(jarURL(t, "https://portal.test/"), []*http.Cookie{
		{Name: "b", Value: "v2", Domain: "portal.test", Expires: jarBaseTime.Add(time.Hour)},
		{Name: "a", Value: "v1", HttpOnly: true, Secure: true},
	})

	snap := j.Snapshot()
	if len(snap) != 2 {
		t.Fatalf("snapshot holds %d cookies, want 2", len(snap))
	}
	if snap[0].Name != "a" || snap[1].Name != "b" {
		t.Fatalf("snapshot not sorted by domain, path and name: got %q then %q", snap[0].Name, snap[1].Name)
	}
	if !snap[0].HostOnly || snap[0].Expires != 0 {
		t.Fatalf("first cookie: hostOnly=%v expires=%d, want true/0", snap[0].HostOnly, snap[0].Expires)
	}
	if !snap[0].HTTPOnly || !snap[0].Secure {
		t.Fatalf("first cookie lost its attributes: httpOnly=%v secure=%v, want both true",
			snap[0].HTTPOnly, snap[0].Secure)
	}
	if want := jarBaseTime.Unix() + 3600; snap[1].Expires != want {
		t.Fatalf("second cookie expiry %d, want %d", snap[1].Expires, want)
	}
	if snap[1].HostOnly {
		t.Fatalf("second cookie is hostOnly, want a domain cookie")
	}

	restored, _ := newJar(t, false)
	restored.Load(snap)
	if got := restored.Snapshot(); !reflect.DeepEqual(got, snap) {
		t.Fatalf("snapshot after Load differs from the one loaded")
	}
	if restored.Dirty() {
		t.Fatalf("jar is dirty after Load")
	}
	// The restored jar behaves exactly as the original did.
	wantNames(t, restored.Cookies(jarURL(t, "https://portal.test/")), "a", "b")
	wantNames(t, restored.Cookies(jarURL(t, "https://sub.portal.test/")), "b")
}

func TestDirtyFlag(t *testing.T) {
	j, _ := newJar(t, false)
	u := jarURL(t, "https://portal.test/")

	if j.Dirty() {
		t.Fatalf("a new jar is dirty")
	}
	j.SetCookies(u, []*http.Cookie{{Name: "a", Value: "v1"}})
	if !j.Dirty() {
		t.Fatalf("storing a cookie left the jar clean")
	}
	j.ClearDirty()
	if j.Dirty() {
		t.Fatalf("ClearDirty left the jar dirty")
	}
	j.SetCookies(u, []*http.Cookie{{Name: "a", Value: "v1"}})
	if j.Dirty() {
		t.Fatalf("storing the same cookie again marked the jar dirty")
	}
	j.SetCookies(u, []*http.Cookie{{Name: "a", Value: "v2"}})
	if !j.Dirty() {
		t.Fatalf("changing a value left the jar clean")
	}
	j.ClearDirty()
	j.SetCookies(u, []*http.Cookie{{Name: "a", Value: "v2", Path: "/api"}})
	if !j.Dirty() {
		t.Fatalf("changing the path left the jar clean")
	}
	j.ClearDirty()
	j.SetCookies(u, []*http.Cookie{{Name: "a", Value: "v2", Domain: "x.test"}})
	if j.Dirty() {
		t.Fatalf("a cookie for a foreign domain marked the jar dirty")
	}
	j.Load(nil)
	if j.Dirty() {
		t.Fatalf("Load left the jar dirty")
	}
	if n := len(j.Snapshot()); n != 0 {
		t.Fatalf("snapshot holds %d cookies after Load(nil), want 0", n)
	}
}

func TestKeepOnly(t *testing.T) {
	j, _ := newJar(t, false)
	j.SetCookies(jarURL(t, "https://portal.test/"), []*http.Cookie{
		{Name: "host", Value: "v1"},
		{Name: "dom", Value: "v2", Domain: "portal.test"},
	})
	j.SetCookies(jarURL(t, "https://sub.portal.test/"), []*http.Cookie{{Name: "sub", Value: "v3"}})
	j.SetCookies(jarURL(t, "https://tara.test/auth"), []*http.Cookie{{Name: "tara", Value: "v4"}})
	if n := len(j.Snapshot()); n != 4 {
		t.Fatalf("snapshot holds %d cookies, want 4", n)
	}

	j.ClearDirty()
	j.KeepOnly("PORTAL.TEST")
	snap := j.Snapshot()
	if len(snap) != 2 {
		t.Fatalf("snapshot holds %d cookies after KeepOnly, want 2", len(snap))
	}
	for _, c := range snap {
		if c.Domain != "portal.test" {
			t.Fatalf("cookie %q survived with domain %q, want portal.test", c.Name, c.Domain)
		}
	}
	if snap[0].Name != "dom" || snap[1].Name != "host" {
		t.Fatalf("kept cookies %q and %q, want dom and host", snap[0].Name, snap[1].Name)
	}
	if !j.Dirty() {
		t.Fatalf("KeepOnly that dropped cookies left the jar clean")
	}

	j.ClearDirty()
	j.KeepOnly("portal.test")
	if n := len(j.Snapshot()); n != 2 {
		t.Fatalf("a second KeepOnly changed the content: %d cookies, want 2", n)
	}
	if j.Dirty() {
		t.Fatalf("KeepOnly that dropped nothing marked the jar dirty")
	}
}

func TestNilArgumentsDoNotPanic(t *testing.T) {
	j, _ := newJar(t, false)
	j.SetCookies(nil, []*http.Cookie{{Name: "a", Value: "v1"}})
	j.SetCookies(jarURL(t, "https://portal.test/"), nil)
	j.Load(nil)
	j.KeepOnly("")
	if n := len(j.Snapshot()); n != 0 {
		t.Fatalf("snapshot holds %d cookies, want 0", n)
	}
	if cs := j.Cookies(nil); len(cs) != 0 {
		t.Fatalf("%d cookies returned for a nil URL, want 0", len(cs))
	}

	// A jar built without a clock still works: it reads the zero time.
	bare := NewJar(nil, false)
	bare.SetCookies(jarURL(t, "https://portal.test/"), []*http.Cookie{
		{Name: "now", Value: "v1"},
		{Name: "later", Value: "v1", Expires: jarBaseTime},
	})
	wantNames(t, bare.Cookies(jarURL(t, "https://portal.test/")), "later", "now")
}

func TestDefaultPathOfEscapedSeparator(t *testing.T) {
	j, _ := newJar(t, false)
	u := jarURL(t, "https://portal.test/api/a%2Fb")
	if u.Path != "/api/a/b" {
		t.Fatalf("the test URL should decode to a longer path, got %q", u.Path)
	}

	j.SetCookies(u, []*http.Cookie{{Name: "c", Value: "v1"}})
	snap := j.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("snapshot holds %d cookies, want 1", len(snap))
	}
	if snap[0].Path != "/api" {
		t.Fatalf("stored path %q, want %q: an escaped separator is not a path separator",
			snap[0].Path, "/api")
	}
	wantNames(t, j.Cookies(u), "c")
}

func TestEscapedPathScopesCookies(t *testing.T) {
	j, _ := newJar(t, false)
	j.SetCookies(jarURL(t, "https://portal.test/"), []*http.Cookie{
		{Name: "narrow", Value: "v1", Path: "/api/a"},
		{Name: "wide", Value: "v2", Path: "/api"},
	})

	// The request path is /api/a%2Fb, not /api/a/b: a cookie of /api/a does
	// not reach a child path, because there is no child path here.
	wantNames(t, j.Cookies(jarURL(t, "https://portal.test/api/a%2Fb")), "wide")
	// An unescaped separator is a real one, so the narrow cookie still works.
	wantNames(t, j.Cookies(jarURL(t, "https://portal.test/api/a/b")), "narrow", "wide")
}

// TestSameNameDifferentIssuers checks that two portals issuing a cookie with
// the same name, domain and path do not overwrite each other, and that each
// request only receives the cookie of the issuer that set it.
func TestSameNameDifferentIssuers(t *testing.T) {
	j, _ := newJar(t, false)
	issuerA := jarURL(t, "https://alpha.shared.test/")
	issuerB := jarURL(t, "https://beta.shared.test/")

	j.SetCookies(issuerA, []*http.Cookie{{Name: "sid", Value: "from-alpha", Domain: ".shared.test"}})
	j.SetCookies(issuerB, []*http.Cookie{{Name: "sid", Value: "from-beta", Domain: ".shared.test"}})

	snap := j.Snapshot()
	if len(snap) != 2 {
		t.Fatalf("snapshot holds %d cookies, want both issuers' cookies", len(snap))
	}
	var gotA, gotB bool
	for _, c := range snap {
		if c.Name != "sid" {
			t.Fatalf("snapshot holds an unexpected cookie name %q", c.Name)
		}
		switch c.Issuer {
		case "https://alpha.shared.test":
			gotA = true
			if c.Value != "from-alpha" {
				t.Fatal("the cookie of the first issuer was overwritten")
			}
		case "https://beta.shared.test":
			gotB = true
			if c.Value != "from-beta" {
				t.Fatal("the cookie of the second issuer has the wrong value")
			}
		default:
			t.Fatalf("a stored cookie carries an unexpected issuer %q", c.Issuer)
		}
	}
	if !gotA || !gotB {
		t.Fatal("one issuer's cookie is missing: the other issuer overwrote it")
	}

	csA := j.Cookies(issuerA)
	if len(csA) != 1 || csA[0].Value != "from-alpha" {
		t.Fatal("the request to the first issuer did not carry only its own cookie")
	}
	csB := j.Cookies(issuerB)
	if len(csB) != 1 || csB[0].Value != "from-beta" {
		t.Fatal("the request to the second issuer did not carry only its own cookie")
	}
}

// TestParentCookieRejected checks that a portal scoped to its own host
// refuses a cookie whose domain is a shared parent, so that a sibling origin
// can never receive an injected session cookie.
func TestParentCookieRejected(t *testing.T) {
	policy := &Policy{Cookies: []CookieRule{{Name: "SESSION", Path: "/", Required: true}}}
	clk := &jarClock{t: jarBaseTime}
	alphaURL := jarURL(t, "https://alpha.shared.test/")
	siblingURL := jarURL(t, "https://beta.shared.test/")

	j := newScopedJar(clk.Now, false, "https://alpha.shared.test", policy)
	j.SetCookies(alphaURL, []*http.Cookie{{
		Name: "SESSION", Value: "injected", Domain: ".shared.test", Path: "/", Secure: true,
	}})
	if n := len(j.Snapshot()); n != 0 {
		t.Fatalf("snapshot holds %d cookies after a parent-domain injection, want 0", n)
	}
	if !j.RequiredMissing() {
		t.Fatal("the required cookie is not reported missing after the only cookie was rejected")
	}
	if cs := j.Cookies(alphaURL); len(cs) != 0 {
		t.Fatalf("the portal received %d cookies after a rejected injection, want 0", len(cs))
	}

	sibling := newScopedJar(clk.Now, false, "https://beta.shared.test",
		&Policy{Cookies: []CookieRule{{Name: "SESSION", Path: "/", Required: true}}})
	if cs := sibling.Cookies(siblingURL); len(cs) != 0 {
		t.Fatalf("the sibling origin received %d injected cookies, want 0", len(cs))
	}

	j.SetCookies(alphaURL, []*http.Cookie{{Name: "SESSION", Value: "good", Path: "/", Secure: true}})
	cs := j.Cookies(alphaURL)
	if len(cs) != 1 || cs[0].Name != "SESSION" || cs[0].Value != "good" {
		t.Fatal("a host-only cookie at the declared path was not accepted")
	}
	if j.RequiredMissing() {
		t.Fatal("the required cookie is reported missing even though the exact host cookie was stored")
	}
	if cs := sibling.Cookies(siblingURL); len(cs) != 0 {
		t.Fatalf("the sibling origin received %d cookies from another portal, want 0", len(cs))
	}
}

// TestNoCrossPortalJar checks that two portals whose origins share a parent
// domain keep isolated jars: a cookie permitted on the shared parent is stored
// only under the issuer that set it, and neither jar sends or accepts the
// other portal's session.
func TestNoCrossPortalJar(t *testing.T) {
	clk := &jarClock{t: jarBaseTime}
	policy := &Policy{Cookies: []CookieRule{{
		Name: "SESSION", Path: "/", Domain: "shared.test", Required: true,
	}}}
	alphaURL := jarURL(t, "https://alpha.shared.test/")
	betaURL := jarURL(t, "https://beta.shared.test/")

	alpha := newScopedJar(clk.Now, false, "https://alpha.shared.test", policy)
	beta := newScopedJar(clk.Now, false, "https://beta.shared.test", policy)

	alpha.SetCookies(alphaURL, []*http.Cookie{{Name: "SESSION", Value: "alpha", Domain: ".shared.test", Path: "/", Secure: true}})
	beta.SetCookies(betaURL, []*http.Cookie{{Name: "SESSION", Value: "beta", Domain: ".shared.test", Path: "/", Secure: true}})
	// The other origin cannot overwrite the first portal's cookie.
	alpha.SetCookies(betaURL, []*http.Cookie{{Name: "SESSION", Value: "evil", Domain: ".shared.test", Path: "/", Secure: true}})

	snapA := alpha.Snapshot()
	if len(snapA) != 1 {
		t.Fatalf("the first portal jar holds %d cookies, want 1", len(snapA))
	}
	if snapA[0].Issuer != "https://alpha.shared.test" || snapA[0].Value != "alpha" {
		t.Fatal("the first portal jar accepted a cookie from the other issuer")
	}
	snapB := beta.Snapshot()
	if len(snapB) != 1 {
		t.Fatalf("the second portal jar holds %d cookies, want 1", len(snapB))
	}
	if snapB[0].Issuer != "https://beta.shared.test" || snapB[0].Value != "beta" {
		t.Fatal("the second portal jar accepted a cookie from the other issuer")
	}
	if cs := alpha.Cookies(betaURL); len(cs) != 0 {
		t.Fatalf("the first portal jar sent %d cookies to the second origin, want 0", len(cs))
	}
	if cs := beta.Cookies(alphaURL); len(cs) != 0 {
		t.Fatalf("the second portal jar sent %d cookies to the first origin, want 0", len(cs))
	}
	if cs := alpha.Cookies(alphaURL); len(cs) != 1 || cs[0].Value != "alpha" {
		t.Fatal("the first portal jar did not send its own cookie to its own origin")
	}

	// Two plugins sharing the same host and cookie keys through the core must
	// keep independent session values: rotation and deletion in one service
	// never touch the other.
	p := fakeportal.New(t)
	st := testStore(t)
	p.AddPerson(testPrincipalID, runPrincipalName)
	one := namedService{testService: newTestService(p), name: "one"}
	two := namedService{testService: newTestService(p), name: "two"}
	sameHost := Policy{
		Login:   LoginPlan{Bindings: []authn.Binding{policyBinding("govsso")}},
		Session: SessionPolicy{Mode: Passive},
		Cookies: []CookieRule{{Name: "__Host-SESSION", Path: "/", Required: true}},
	}
	opts := testCoreOptions(st, p, one, two)
	opts.Policies = map[string]Policy{"one": sameHost, "two": sameHost}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	if err := c.Enable("one", "admin"); err != nil {
		t.Fatalf("enabling the first service returned an error: %v", err)
	}
	if err := c.Enable("two", "admin"); err != nil {
		t.Fatalf("enabling the second service returned an error: %v", err)
	}
	now := p.Clock.Now()
	valOne := p.NewSession(testPrincipalID)
	valTwo := p.NewSession(testPrincipalID)
	actor := Actor{ID: testPrincipalID, Name: runPrincipalName, Kind: "person", Relation: "SELF"}
	seed := func(service, value string) {
		err := c.adoptSession(service, actor, store.Session{
			Cookies: []store.Cookie{{
				Issuer: "https://portal.test", Name: "__Host-SESSION", Value: value,
				Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true,
				Expires: now.Add(2 * time.Hour).Unix(),
			}},
			ExpiresAt: now.Add(time.Hour).Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(), Binding: "govsso",
		})
		if err != nil {
			t.Fatalf("adopting the session of %q returned an error: %v", service, err)
		}
	}
	seed("one", valOne)
	seed("two", valTwo)
	p.ResetRequests()

	runData := func(service string) error {
		_, _, err := c.Run(context.Background(), service, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				resp, err := op.Client.Do(ctx, Request{
					Endpoint: "data",
					Header:   http.Header{"x-upp-personal-code": []string{testPrincipalID}},
				})
				if err != nil {
					return nil, err
				}
				if resp.Status != http.StatusOK {
					return nil, Errf(CodeUpstream, "the data route answered an unexpected status")
				}
				return "ok", nil
			})
		return err
	}
	lastCookie := func(service string) string {
		reqs := p.Requests()
		for i := len(reqs) - 1; i >= 0; i-- {
			if reqs[i].Host == "portal.test" && reqs[i].Path == "/api/data" {
				sent := cookieHeaderValues(reqs[i].Header.Get("Cookie"))
				return sent["__Host-SESSION"]
			}
		}
		return ""
	}
	if err := runData("one"); err != nil {
		t.Fatalf("the first service's operation returned an error: %v", err)
	}
	if got := lastCookie("one"); got != valOne || got == valTwo {
		t.Fatal("the first service sent the wrong session cookie")
	}
	if err := runData("two"); err != nil {
		t.Fatalf("the second service's operation returned an error: %v", err)
	}
	if got := lastCookie("two"); got != valTwo || got == valOne {
		t.Fatal("the second service sent the wrong session cookie")
	}

	// Rotation in the first service does not move the second service's cookie.
	rotated := p.NewSession(testPrincipalID)
	p.SetCookieNext("GET", "/api/data", &http.Cookie{
		Name: "__Host-SESSION", Value: rotated, Path: "/", Secure: true, HttpOnly: true,
	})
	if err := runData("one"); err != nil {
		t.Fatalf("the first service's rotation operation returned an error: %v", err)
	}
	rowOne, err := st.LoadSession("one")
	if err != nil {
		t.Fatalf("loading the first stored session returned an error: %v", err)
	}
	if len(rowOne.Cookies) != 1 || rowOne.Cookies[0].Value != rotated {
		t.Fatal("the first service's stored cookie did not rotate")
	}
	rowTwo, err := st.LoadSession("two")
	if err != nil {
		t.Fatalf("loading the second stored session returned an error: %v", err)
	}
	if len(rowTwo.Cookies) != 1 || rowTwo.Cookies[0].Value != valTwo {
		t.Fatal("rotating the first service changed the second service's stored cookie")
	}
	if err := runData("two"); err != nil {
		t.Fatalf("the second service's operation after rotation returned an error: %v", err)
	}
	if got := lastCookie("two"); got != valTwo {
		t.Fatal("the second service sent the wrong cookie after the first service rotated")
	}

	// Deleting the required cookie in the first service invalidates only it.
	p.SetCookieNext("GET", "/api/data", &http.Cookie{
		Name: "__Host-SESSION", Path: "/", Secure: true, MaxAge: -1,
	})
	if err := runData("one"); err == nil || CodeOf(err) != CodeNotConnected {
		t.Fatalf("the operation whose response deleted the required cookie gave code %q, want %q", CodeOf(err), CodeNotConnected)
	}
	if _, err := st.LoadSession("one"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("the first service's stored session survived the required cookie deletion")
	}
	statusOne, err := c.Status("one")
	if err != nil {
		t.Fatalf("Status of the first service returned an error: %v", err)
	}
	if statusOne.State != StateNotConnected {
		t.Fatalf("the first service state after required deletion = %q, want %q", statusOne.State, StateNotConnected)
	}
	statusTwo, err := c.Status("two")
	if err != nil {
		t.Fatalf("Status of the second service returned an error: %v", err)
	}
	if statusTwo.State != StateConnected {
		t.Fatalf("the second service state after the first service's deletion = %q, want %q", statusTwo.State, StateConnected)
	}
	if err := runData("two"); err != nil {
		t.Fatalf("the second service's operation after the first service's deletion returned an error: %v", err)
	}
	if got := lastCookie("two"); got != valTwo {
		t.Fatal("the second service lost its cookie after the first service's deletion")
	}
}

// TestIssuerPortIsolation checks that a login-attempt jar never sends a cookie
// issued by a non-default port to the default port of the same host.
func TestIssuerPortIsolation(t *testing.T) {
	j, _ := newJar(t, false)
	issuer := jarURL(t, "https://portal.test:8443/")
	j.SetCookies(issuer, []*http.Cookie{{Name: "sid", Value: "from-port", Path: "/", Secure: true}})
	if cs := j.Cookies(jarURL(t, "https://portal.test/")); len(cs) != 0 {
		t.Fatalf("a cookie issued by a non-default port reached the default port: %d cookies", len(cs))
	}
	if cs := j.Cookies(jarURL(t, "https://portal.test:8443/")); len(cs) != 1 || cs[0].Value != "from-port" {
		t.Fatal("the cookie issued by the non-default port was not sent back to its issuer")
	}
	if cs := j.Cookies(jarURL(t, "https://portal.test:9443/")); len(cs) != 0 {
		t.Fatalf("a cookie issued by one non-default port reached another port: %d cookies", len(cs))
	}
}

// TestSecureRotationPreserved checks that a Secure session cookie is never
// downgraded by rotation, is refused when non-Secure at receipt, and is
// validated as Secure during promotion and reload.
func TestSecureRotationPreserved(t *testing.T) {
	clk := &jarClock{t: jarBaseTime}
	policy := &Policy{Cookies: []CookieRule{{Name: "SESSION", Path: "/", Required: true}}}
	u := jarURL(t, "https://portal.test/")

	j := newScopedJar(clk.Now, false, "https://portal.test", policy)
	j.SetCookies(u, []*http.Cookie{{Name: "SESSION", Value: "secure-one", Path: "/", Secure: true}})
	j.SetCookies(u, []*http.Cookie{{Name: "SESSION", Value: "insecure-two", Path: "/"}})
	snap := j.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("snapshot holds %d cookies after a downgrade attempt, want 1", len(snap))
	}
	if !snap[0].Secure || snap[0].Value != "secure-one" {
		t.Fatal("a rotation replaced the Secure session cookie with a non-Secure value")
	}

	fresh := newScopedJar(clk.Now, false, "https://portal.test", policy)
	fresh.SetCookies(u, []*http.Cookie{{Name: "SESSION", Value: "insecure", Path: "/"}})
	if n := len(fresh.Snapshot()); n != 0 {
		t.Fatalf("a non-Secure declared cookie was stored from an HTTPS portal: %d cookies", n)
	}

	stored := []store.Cookie{{
		Issuer: "https://portal.test", Name: "SESSION", Value: "stored",
		Domain: "portal.test", HostOnly: true, Path: "/", Secure: false,
	}}
	if _, ok := admitStoredCookies(policy, stored, clk.Now()); ok {
		t.Fatal("reload accepted a non-Secure declared cookie for an HTTPS portal")
	}
	if _, ok := promoteCookies("https://portal.test", policy, stored, clk.Now()); ok {
		t.Fatal("promotion accepted a non-Secure required cookie for an HTTPS portal")
	}
}

// TestUpgradeSecureRule checks that a rule with UpgradeSecure keeps a non-Secure
// cookie from an HTTPS portal as Secure at receipt and at promotion, so it never
// travels over plain http, while a rule without it still refuses the cookie.
func TestUpgradeSecureRule(t *testing.T) {
	clk := &jarClock{t: jarBaseTime}
	u, _ := url.Parse("https://portal.test/api/config")
	policy := &Policy{Cookies: []CookieRule{{Name: "SESSION", Path: "/api", Required: true, UpgradeSecure: true}}}
	jar := newScopedJar(clk.Now, false, "https://portal.test", policy)
	jar.SetCookies(u, []*http.Cookie{{Name: "SESSION", Value: "v"}})
	snap := jar.Snapshot()
	if len(snap) != 1 || !snap[0].Secure || snap[0].Path != "/api" {
		t.Fatal("UpgradeSecure did not store the non-Secure cookie as Secure at its default path")
	}
	plain, _ := url.Parse("http://portal.test/api/x")
	if got := jar.Cookies(plain); len(got) != 0 {
		t.Fatal("an upgraded cookie was offered over plain http")
	}
	stored := []store.Cookie{{Issuer: "https://portal.test", Name: "SESSION", Value: "v",
		Domain: "portal.test", HostOnly: true, Path: "/api"}}
	promoted, ok := promoteCookies("https://portal.test", policy, stored, clk.Now())
	if !ok || len(promoted) != 1 || !promoted[0].Secure {
		t.Fatal("promotion did not upgrade the non-Secure cookie")
	}
	policy.Cookies[0].UpgradeSecure = false
	if _, ok := promoteCookies("https://portal.test", policy, stored, clk.Now()); ok {
		t.Fatal("promotion without UpgradeSecure accepted a non-Secure cookie")
	}
	// The permission belongs to the exact rule: a same-name cookie on another
	// declared path without UpgradeSecure stays refused.
	mixed := &Policy{Cookies: []CookieRule{
		{Name: "SESSION", Path: "/api", UpgradeSecure: true},
		{Name: "SESSION", Path: "/", Required: true},
	}}
	root, _ := url.Parse("https://portal.test/")
	strict := newScopedJar(clk.Now, false, "https://portal.test", mixed)
	strict.SetCookies(root, []*http.Cookie{{Name: "SESSION", Value: "v", Path: "/"}})
	if n := len(strict.Snapshot()); n != 0 {
		t.Fatal("UpgradeSecure on /api upgraded a same-name cookie at /")
	}
	atRoot := []store.Cookie{{Issuer: "https://portal.test", Name: "SESSION", Value: "v",
		Domain: "portal.test", HostOnly: true, Path: "/"}}
	if _, ok := promoteCookies("https://portal.test", mixed, atRoot, clk.Now()); ok {
		t.Fatal("promotion upgraded a same-name cookie on a path without UpgradeSecure")
	}
}

// TestExplicitZeroRulesRejectUndeclared checks that a non-nil policy with no
// cookie rules is not unrestricted: undeclared cookies are refused at receipt,
// promotion and reload (the bare nil policy remains the test fixture exception).
func TestExplicitZeroRulesRejectUndeclared(t *testing.T) {
	for _, policy := range []*Policy{{}, {Cookies: []CookieRule{}}} {
		clk := &jarClock{t: jarBaseTime}
		u := jarURL(t, "https://portal.test/")
		j := newScopedJar(clk.Now, false, "https://portal.test", policy)
		j.SetCookies(u, []*http.Cookie{{Name: "SESSION", Value: "undeclared", Path: "/", Secure: true}})
		if n := len(j.Snapshot()); n != 0 {
			t.Fatalf("an explicit zero-rule policy stored %d undeclared cookies, want 0", n)
		}
		cookie := store.Cookie{
			Issuer: "https://portal.test", Name: "SESSION", Value: "undeclared",
			Domain: "portal.test", HostOnly: true, Path: "/", Secure: true,
		}
		if _, ok := admitStoredCookies(policy, []store.Cookie{cookie}, clk.Now()); ok {
			t.Fatal("reload accepted a cookie under an explicit zero-rule policy")
		}
		promoted, _ := promoteCookies("https://portal.test", policy, []store.Cookie{cookie}, clk.Now())
		if len(promoted) != 0 {
			t.Fatalf("promotion kept %d undeclared cookies under an explicit zero-rule policy, want 0", len(promoted))
		}
	}
}

// TestLoginAttemptExactIssuerIsolation checks that a login-attempt jar sends a
// cookie only to its exact canonical issuer: a parent issuer's domain cookie
// must not reach a portal subdomain, and a cookie must not cross schemes on
// default ports.
func TestLoginAttemptExactIssuerIsolation(t *testing.T) {
	j, _ := newJar(t, false)
	j.requireExactIssuer()
	parent := jarURL(t, "https://portal.test/")
	j.SetCookies(parent, []*http.Cookie{{Name: "dom", Value: "v1", Domain: ".portal.test", Path: "/"}})
	if cs := j.Cookies(jarURL(t, "https://sub.portal.test/")); len(cs) != 0 {
		t.Fatalf("a parent issuer's domain cookie reached a subdomain: %d cookies", len(cs))
	}
	if cs := j.Cookies(parent); len(cs) != 1 {
		t.Fatalf("a cookie was not sent to its exact issuer: %d cookies", len(cs))
	}

	other, _ := newJar(t, false)
	other.requireExactIssuer()
	other.SetCookies(jarURL(t, "https://portal.test/"), []*http.Cookie{{Name: "plain", Value: "v1", Path: "/"}})
	if cs := other.Cookies(jarURL(t, "http://portal.test/")); len(cs) != 0 {
		t.Fatalf("a cookie crossed schemes on default ports: %d cookies", len(cs))
	}
}

// TestLoginRuntimeEnforcesExactIssuer checks that the login runtime marks the
// attempt jar for exact canonical issuer matching.
func TestLoginRuntimeEnforcesExactIssuer(t *testing.T) {
	clock := fakeportal.NewFakeClock(jarBaseTime)
	jar := NewJar(clock.Now, false)
	rt, err := newLoginRuntime(context.Background(), loginRuntimeConfig{
		Clock: clock, Jar: jar, Service: "test", PortalOrigin: "https://portal.test",
	})
	if err != nil {
		t.Fatalf("newLoginRuntime returned an error: %v", err)
	}
	defer rt.Close()
	parent := jarURL(t, "https://portal.test/")
	jar.SetCookies(parent, []*http.Cookie{{Name: "dom", Value: "v1", Domain: ".portal.test", Path: "/"}})
	if cs := jar.Cookies(jarURL(t, "https://sub.portal.test/")); len(cs) != 0 {
		t.Fatalf("the login runtime allowed a parent issuer's cookie on a subdomain: %d cookies", len(cs))
	}
}
