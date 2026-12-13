package tara

import (
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
)

// Jar is a cookie jar whose whole content can be saved and restored, so that a
// portal session survives a restart. It implements http.CookieJar.
//
// A stored cookie is identified by its domain, its path and its name. The jar
// never reads the real time: it asks the function NewJar was given.
type Jar struct {
	mu            sync.Mutex
	cookies       map[cookieKey]store.Cookie
	dirty         bool
	now           func() time.Time
	allowInsecure bool
}

var _ http.CookieJar = (*Jar)(nil)

// cookieKey is one stored cookie: the tuple of RFC 6265, section 5.3.
type cookieKey struct {
	domain string
	path   string
	name   string
}

// NewJar returns an empty jar. now supplies the current time; allowInsecure
// lets Secure cookies travel over http (tests). A nil now means the zero time,
// which keeps every stored cookie valid.
func NewJar(now func() time.Time, allowInsecure bool) *Jar {
	if now == nil {
		now = func() time.Time { return time.Time{} }
	}
	return &Jar{
		cookies:       make(map[cookieKey]store.Cookie),
		now:           now,
		allowInsecure: allowInsecure,
	}
}

// SetCookies stores the cookies the portal sent in answer to a request to u.
// A nil u, a nil cookie and a cookie without a name are ignored.
func (j *Jar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	if u == nil || len(cookies) == 0 {
		return
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return
	}

	j.mu.Lock()
	defer j.mu.Unlock()
	now := j.now()

	for _, c := range cookies {
		if c == nil || c.Name == "" {
			continue
		}
		domain, hostOnly, ok := cookieDomain(host, c.Domain)
		if !ok {
			continue
		}
		path := c.Path
		if path == "" || !strings.HasPrefix(path, "/") {
			path = defaultPath(u)
		}
		key := cookieKey{domain: domain, path: path, name: c.Name}

		if c.MaxAge < 0 {
			j.remove(key)
			continue
		}
		expires := c.Expires
		if c.MaxAge > 0 {
			expires = now.Add(time.Duration(c.MaxAge) * time.Second)
		} else if !c.Expires.IsZero() && !c.Expires.After(now) {
			j.remove(key)
			continue
		}

		stored := store.Cookie{
			Name:     c.Name,
			Value:    c.Value,
			Domain:   domain,
			HostOnly: hostOnly,
			Path:     path,
			Secure:   c.Secure,
			HTTPOnly: c.HttpOnly,
			Expires:  unixSeconds(expires),
		}
		if old, found := j.cookies[key]; found && old == stored {
			continue
		}
		j.cookies[key] = stored
		j.dirty = true
	}
}

// Cookies returns the cookies to send with a request to u, sorted by name.
// Only the name and the value are set on the returned cookies. The path is
// compared as it travels on the wire (EscapedPath), so a %2F inside a segment
// is not mistaken for a separator.
func (j *Jar) Cookies(u *url.URL) []*http.Cookie {
	if u == nil {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return nil
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	https := u.Scheme == "https"

	j.mu.Lock()
	defer j.mu.Unlock()
	now := j.now()

	var out []*http.Cookie
	for _, c := range j.cookies {
		if c.Expires != 0 && c.Expires <= now.Unix() {
			continue
		}
		if !hostMatches(host, c) {
			continue
		}
		if !pathMatches(path, c.Path) {
			continue
		}
		if c.Secure && !https && !j.allowInsecure {
			continue
		}
		out = append(out, &http.Cookie{Name: c.Name, Value: c.Value})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

// Snapshot returns the content, sorted by domain, path and name, so that two
// snapshots of the same content are identical.
func (j *Jar) Snapshot() []store.Cookie {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := make([]store.Cookie, 0, len(j.cookies))
	for _, c := range j.cookies {
		out = append(out, c)
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Domain != out[b].Domain {
			return out[a].Domain < out[b].Domain
		}
		if out[a].Path != out[b].Path {
			return out[a].Path < out[b].Path
		}
		return out[a].Name < out[b].Name
	})
	return out
}

// Load replaces the content with cookies and clears the dirty flag.
func (j *Jar) Load(cookies []store.Cookie) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.cookies = make(map[cookieKey]store.Cookie, len(cookies))
	for _, c := range cookies {
		j.cookies[cookieKey{domain: c.Domain, path: c.Path, name: c.Name}] = c
	}
	j.dirty = false
}

// Dirty reports whether the content changed since the last Load or ClearDirty.
func (j *Jar) Dirty() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.dirty
}

// ClearDirty marks the content as saved.
func (j *Jar) ClearDirty() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.dirty = false
}

// KeepOnly drops every cookie whose domain is not host, compared lower-cased
// and exactly: cookies of a subdomain go too.
func (j *Jar) KeepOnly(host string) {
	host = strings.ToLower(host)
	j.mu.Lock()
	defer j.mu.Unlock()
	for key := range j.cookies {
		if key.domain != host {
			j.remove(key)
		}
	}
}

// remove deletes one stored cookie and sets the dirty flag if it was there.
// Call it with the mutex held.
func (j *Jar) remove(key cookieKey) {
	if _, found := j.cookies[key]; !found {
		return
	}
	delete(j.cookies, key)
	j.dirty = true
}

// cookieDomain works out the domain and host-only flag of a cookie sent in
// answer to a request to host, and reports whether the request host may store
// it at all.
func cookieDomain(host, attr string) (domain string, hostOnly bool, ok bool) {
	if attr == "" {
		return host, true, true
	}
	domain = strings.ToLower(strings.TrimPrefix(attr, "."))
	if domain == "" {
		return "", false, false
	}
	if host != domain && !strings.HasSuffix(host, "."+domain) {
		return "", false, false
	}
	return domain, false, true
}

// hostMatches reports whether the stored cookie may be sent to host.
func hostMatches(host string, c store.Cookie) bool {
	if c.HostOnly {
		return host == c.Domain
	}
	return host == c.Domain || strings.HasSuffix(host, "."+c.Domain)
}

// defaultPath is the default-path of RFC 6265, section 5.1.4, for a request
// to u. It reads the path as it travels on the wire (EscapedPath): the decoded
// path would turn a %2F inside a segment into a separator that is not there.
func defaultPath(u *url.URL) string {
	path := u.EscapedPath()
	if path == "" || !strings.HasPrefix(path, "/") {
		return "/"
	}
	if i := strings.LastIndexByte(path, '/'); i > 0 {
		return path[:i]
	}
	return "/"
}

// pathMatches is the path-match of RFC 6265, section 5.1.4.
func pathMatches(requestPath, cookiePath string) bool {
	if requestPath == cookiePath {
		return true
	}
	if !strings.HasPrefix(requestPath, cookiePath) {
		return false
	}
	if strings.HasSuffix(cookiePath, "/") {
		return true
	}
	return requestPath[len(cookiePath)] == '/'
}

// unixSeconds turns an expiry into the Unix seconds of store.Cookie; the zero
// time means a session cookie.
func unixSeconds(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}
