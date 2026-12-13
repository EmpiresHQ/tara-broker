package tara

import (
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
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
