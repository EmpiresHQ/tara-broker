package fakeportal

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	portalHost = "portal.test"
	taraHost   = "tara.test"
	govssoHost = "govsso.test"

	// sessionCookieName is the only cookie the portal authenticates with.
	sessionCookieName = "__Host-SESSION"
	// personalCodeHeader is the header every /api/ call must carry.
	personalCodeHeader = "x-upp-personal-code"
	// personalCodeRoot is the OID root of a personal code.
	personalCodeRoot = "1.3.6.1.4.1.28284.6.2.2.1"
	// switchContentType is the only content type a switch may be sent with.
	switchContentType = "application/vnd.health-portal.current-user.put-request+json;version=1.0;charset=utf-8"

	// defaultTTL is how long a session lives without a refresh.
	defaultTTL = 15 * time.Minute
	// maxSwitchBody is the largest body a switch may send.
	maxSwitchBody = 1 << 20
)

// Portal is an in-process stand-in for a state portal with a server-side
// subject. A request is served by calling the handler directly, through the
// transport of Portal.Transport; nothing listens on a port and no request
// leaves the process. Every method is safe for concurrent use.
type Portal struct {
	URL       string     // "https://portal.test"
	TARAURL   string     // "https://tara.test"
	GovSSOURL string     // "https://govsso.test"
	Clock     *FakeClock // starts at 2026-01-01T12:00:00Z

	mu       sync.Mutex // guards every field below
	ttl      time.Duration
	people   map[string]string   // id -> name
	order    []string            // ids in the order they were added
	children map[string][]string // parent id -> child ids
	sessions map[string]*portalSession
	data     map[dataKey]string
	accept   map[string]string // path -> required Accept
	strict   bool
	requests []Recorded
	nextID   int
}

// portalSession is one authenticated session and the subject it resolves to.
type portalSession struct {
	principal string
	subject   string
	expires   time.Time
}

// dataKey names one stored answer: a path for one subject.
type dataKey struct {
	path    string
	subject string
}

// Recorded is one request the fake received.
type Recorded struct {
	Host        string
	Method      string
	Path        string // decoded: r.URL.Path
	EscapedPath string // as sent: r.URL.EscapedPath()
	RawQuery    string
	Header      http.Header
}

// idRef is the OID-and-extension id object the portal uses for a person.
type idRef struct {
	Root      string `json:"root"`
	Extension string `json:"extension"`
}

// repEntry is one entry of a representatives answer.
type repEntry struct {
	ID         idRef    `json:"id"`
	GivenName  string   `json:"givenName"`
	FamilyName string   `json:"familyName"`
	Types      []string `json:"types"`
}

// New returns a portal whose clock starts at 2026-01-01T12:00:00Z.
func New(t testing.TB) *Portal {
	t.Helper()
	return &Portal{
		URL:       "https://" + portalHost,
		TARAURL:   "https://" + taraHost,
		GovSSOURL: "https://" + govssoHost,
		Clock:     NewFakeClock(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)),
		ttl:       defaultTTL,
		people:    make(map[string]string),
		children:  make(map[string][]string),
		sessions:  make(map[string]*portalSession),
		data:      make(map[dataKey]string),
		accept:    make(map[string]string),
	}
}

// Transport returns the in-memory RoundTripper that serves the fake's hosts. A
// request to any other host fails instead of reaching a network.
func (p *Portal) Transport() http.RoundTripper { return portalTransport{p} }

// portalTransport serves a request by calling the handler for its host.
type portalTransport struct {
	p *Portal
}

func (t portalTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r == nil || r.URL == nil {
		return nil, errors.New("fakeportal: request without a URL")
	}
	t.p.record(r)
	if r.Body != nil {
		defer r.Body.Close()
	}

	var handler http.HandlerFunc
	switch r.URL.Hostname() {
	case portalHost:
		handler = t.p.servePortal
	case taraHost, govssoHost:
		handler = serveNotFound
	default:
		return nil, fmt.Errorf("fakeportal: no route to host %q", r.URL.Hostname())
	}

	rec := httptest.NewRecorder()
	handler(rec, r)
	resp := rec.Result()
	resp.Request = r
	return resp, nil
}

// record appends the request to the log. It happens before the request is
// handled, so a request the fake refuses is still one it received.
func (p *Portal) record(r *http.Request) {
	host := r.URL.Hostname()
	if host == "" {
		host = r.Host
	}
	var header http.Header
	if r.Header != nil {
		header = r.Header.Clone()
	}

	p.mu.Lock()
	p.requests = append(p.requests, Recorded{
		Host:        host,
		Method:      r.Method,
		Path:        r.URL.Path,
		EscapedPath: r.URL.EscapedPath(),
		RawQuery:    r.URL.RawQuery,
		Header:      header,
	})
	p.mu.Unlock()
}

// AddPerson records a person the portal knows by name.
func (p *Portal) AddPerson(id, name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, known := p.people[id]; !known {
		p.order = append(p.order, id)
	}
	p.people[id] = name
}

// AddChild records that parentID may act for childID.
func (p *Portal) AddChild(parentID, childID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.isChildLocked(parentID, childID) {
		p.children[parentID] = append(p.children[parentID], childID)
	}
}

// isChildLocked reports whether child is one of parent's children. Call it with
// p.mu held.
func (p *Portal) isChildLocked(parent, child string) bool {
	for _, id := range p.children[parent] {
		if id == child {
			return true
		}
	}
	return false
}

// NewSession creates an authenticated session for principalID without the
// login flow and returns the cookie value.
func (p *Portal) NewSession(principalID string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.nextID++
	value := p.newSessionValueLocked()
	p.sessions[value] = &portalSession{
		principal: principalID,
		subject:   principalID,
		expires:   p.Clock.Now().Add(p.ttl),
	}
	return value
}

// newSessionValueLocked returns a cookie value that is not in use. Call it with
// p.mu held.
func (p *Portal) newSessionValueLocked() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	// crypto/rand failing is not something a test can provoke; fall back to a
	// counter so that the portal still has a distinct value per session.
	return fmt.Sprintf("session-%d", p.nextID)
}

// Subject returns the id the session currently resolves to.
func (p *Portal) Subject(session string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s := p.sessions[session]; s != nil {
		return s.subject
	}
	return ""
}

// SetSubject changes the subject as if the portal changed it by itself.
func (p *Portal) SetSubject(session, id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s := p.sessions[session]; s != nil {
		s.subject = id
	}
}

// Expire makes the session dead at once.
func (p *Portal) Expire(session string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s := p.sessions[session]; s != nil {
		s.expires = p.Clock.Now()
	}
}

// SetTTL sets the lifetime a new or refreshed session gets.
func (p *Portal) SetTTL(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ttl = d
}

// SetData stores the answer for one path and subject.
func (p *Portal) SetData(path, subjectID, body string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.data[dataKey{path: path, subject: subjectID}] = body
}

// RequireAccept makes one path answer 406 unless Accept is exactly accept.
func (p *Portal) RequireAccept(path, accept string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.accept[path] = accept
}

// SetStrictPersonalCode makes the generic data routes refuse a personal-code
// header that is not the subject.
func (p *Portal) SetStrictPersonalCode(b bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.strict = b
}

// Requests returns every request the fake received, in order. Every header is
// a copy, so a caller cannot change the log through a returned record.
func (p *Portal) Requests() []Recorded {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]Recorded, len(p.requests))
	for i, rec := range p.requests {
		if rec.Header != nil {
			rec.Header = rec.Header.Clone()
		}
		out[i] = rec
	}
	return out
}

// ResetRequests empties the request log.
func (p *Portal) ResetRequests() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = nil
}

// cookieValue returns the session cookie the request carries.
func cookieValue(r *http.Request) (string, bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return "", false
	}
	return c.Value, true
}

// sessionLocked returns the live session with this cookie value, or nil. Call
// it with p.mu held.
func (p *Portal) sessionLocked(value string, now time.Time) *portalSession {
	s := p.sessions[value]
	if s == nil || !now.Before(s.expires) {
		return nil
	}
	return s
}

// liveSession returns a copy of the live session the request names.
func (p *Portal) liveSession(r *http.Request) (portalSession, bool) {
	value, ok := cookieValue(r)
	if !ok {
		return portalSession{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.sessionLocked(value, p.Clock.Now())
	if s == nil {
		return portalSession{}, false
	}
	return *s, true
}

// serveNotFound answers the routes later tasks will add.
func serveNotFound(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNotFound)
}

// servePortal routes a request on portal.test.
func (p *Portal) servePortal(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/sso/token-info":
		p.serveTokenInfo(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/sso/refresh":
		p.serveRefresh(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/api/auth/current-user":
		p.serveCurrentUser(w, r)
	case r.Method == http.MethodPut && r.URL.Path == "/api/auth/current-user":
		p.serveSwitch(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/api/auth/representatives":
		p.serveRepresentatives(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/"):
		p.serveData(w, r)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// serveTokenInfo answers GET /sso/token-info.
func (p *Portal) serveTokenInfo(w http.ResponseWriter, r *http.Request) {
	sess, ok := p.liveSession(r)
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		ExpiresAt int64  `json:"expiresAt"`
		AMR       string `json:"amr"`
	}{ExpiresAt: sess.expires.Unix(), AMR: "smartid"})
}

// serveRefresh answers GET /sso/refresh: it slides the expiry and sets no
// cookie, because the cookie does not change.
func (p *Portal) serveRefresh(w http.ResponseWriter, r *http.Request) {
	value, ok := cookieValue(r)
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	// The clock is read inside the lock: an expiry that lands between the two
	// must not be overwritten by a reading taken before it.
	p.mu.Lock()
	now := p.Clock.Now()
	s := p.sessionLocked(value, now)
	if s == nil {
		p.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	s.expires = now.Add(p.ttl)
	p.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

// serveCurrentUser answers GET /api/auth/current-user. It needs no
// personal-code header: the subject comes from the session.
func (p *Portal) serveCurrentUser(w http.ResponseWriter, r *http.Request) {
	sess, ok := p.liveSession(r)
	if !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	p.mu.Lock()
	name := p.people[sess.subject]
	p.mu.Unlock()

	representationTypes := []string{"SELF"}
	if sess.subject != sess.principal {
		representationTypes = []string{"CHILD1"}
	}
	writeJSON(w, http.StatusOK, struct {
		IDCode              string   `json:"idCode"`
		Name                string   `json:"name"`
		RepresentationTypes []string `json:"representationTypes"`
	}{
		IDCode:              sess.subject,
		Name:                name,
		RepresentationTypes: representationTypes,
	})
}

// serveSwitch answers PUT /api/auth/current-user and moves the session's
// subject.
func (p *Portal) serveSwitch(w http.ResponseWriter, r *http.Request) {
	value, ok := cookieValue(r)
	if !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	now := p.Clock.Now()
	p.mu.Lock()
	live := p.sessionLocked(value, now)
	p.mu.Unlock()
	if live == nil {
		w.WriteHeader(http.StatusForbidden)
		return
	}

	if r.Header.Get("Content-Type") != switchContentType {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	if r.Body == nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	// Read one byte past the limit, so that a body that does not fit is
	// refused instead of being cut into a valid prefix.
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxSwitchBody+1))
	if err != nil || len(raw) > maxSwitchBody {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	target, ok := decodeSwitchID(raw)
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	s := p.sessionLocked(value, p.Clock.Now())
	if s == nil {
		p.mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
		return
	}
	allowed := target == s.principal || p.isChildLocked(s.principal, target)
	if allowed {
		s.subject = target
	}
	p.mu.Unlock()

	if !allowed {
		writeJSON(w, http.StatusNotFound, struct {
			Code   string            `json:"code"`
			Params map[string]string `json:"params"`
		}{Params: map[string]string{}})
		return
	}
	w.WriteHeader(http.StatusOK)
}

// serveRepresentatives answers GET /api/auth/representatives. The
// personal-code header must be there but its value is ignored, as on the real
// portal.
func (p *Portal) serveRepresentatives(w http.ResponseWriter, r *http.Request) {
	value, ok := cookieValue(r)
	if !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	p.mu.Lock()
	s := p.sessionLocked(value, p.Clock.Now())
	if s == nil {
		p.mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Header.Get(personalCodeHeader) == "" {
		p.mu.Unlock()
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	entries := make([]repEntry, 0)
	if s.subject == s.principal {
		for _, child := range p.children[s.principal] {
			entries = append(entries, p.repEntryLocked(child, "CHILD1"))
		}
	} else {
		for _, id := range p.order {
			if p.isChildLocked(id, s.subject) {
				entries = append(entries, p.repEntryLocked(id, "MOTHER1"))
			}
		}
	}
	p.mu.Unlock()

	writeJSON(w, http.StatusOK, struct {
		Result []repEntry `json:"result"`
	}{Result: entries})
}

// repEntryLocked builds one representatives entry. Call it with p.mu held.
func (p *Portal) repEntryLocked(id, kind string) repEntry {
	givenName, familyName := splitName(p.people[id])
	return repEntry{
		ID:         idRef{Root: personalCodeRoot, Extension: id},
		GivenName:  givenName,
		FamilyName: familyName,
		Types:      []string{kind},
	}
}

// splitName splits a full name into its first word and the rest.
func splitName(name string) (givenName, familyName string) {
	name = strings.TrimSpace(name)
	if i := strings.IndexByte(name, ' '); i >= 0 {
		return name[:i], strings.TrimSpace(name[i+1:])
	}
	return name, ""
}

// decodeSwitchID validates the complete body of a switch and returns its
// target. The body must be exactly
// {"id":{"root":"<personalCodeRoot>","extension":"<id>"}}: keys are matched
// case-sensitively, unknown and repeated keys are refused, and nothing may
// follow the object.
func decodeSwitchID(raw []byte) (string, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))

	if !expectDelim(dec, '{') || !expectKey(dec, "id") || !expectDelim(dec, '{') {
		return "", false
	}
	root, extension := "", ""
	seenRoot, seenExtension := false, false
	for dec.More() {
		key, ok := expectString(dec)
		if !ok {
			return "", false
		}
		value, ok := expectString(dec)
		if !ok {
			return "", false
		}
		switch key {
		case "root":
			if seenRoot {
				return "", false
			}
			seenRoot, root = true, value
		case "extension":
			if seenExtension {
				return "", false
			}
			seenExtension, extension = true, value
		default:
			return "", false
		}
	}
	// Close the id object and then the top-level one; a second top-level key
	// would not be a closing delimiter.
	if !expectDelim(dec, '}') || !expectDelim(dec, '}') {
		return "", false
	}
	// Nothing at all may follow the object.
	if _, err := dec.Token(); err != io.EOF {
		return "", false
	}
	if !seenRoot || !seenExtension || root != personalCodeRoot || extension == "" {
		return "", false
	}
	return extension, true
}

// expectDelim reads one token and requires this delimiter.
func expectDelim(dec *json.Decoder, want json.Delim) bool {
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	got, ok := tok.(json.Delim)
	return ok && got == want
}

// expectKey reads one token and requires this exact object key.
func expectKey(dec *json.Decoder, want string) bool {
	got, ok := expectString(dec)
	return ok && got == want
}

// expectString reads one token and requires a string.
func expectString(dec *json.Decoder) (string, bool) {
	tok, err := dec.Token()
	if err != nil {
		return "", false
	}
	s, ok := tok.(string)
	return s, ok
}

// serveData answers every other GET under /api/.
func (p *Portal) serveData(w http.ResponseWriter, r *http.Request) {
	value, ok := cookieValue(r)
	if !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	p.mu.Lock()
	s := p.sessionLocked(value, p.Clock.Now())
	if s == nil {
		p.mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
		return
	}
	subject := s.subject
	code := r.Header.Get(personalCodeHeader)
	if code == "" {
		p.mu.Unlock()
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if p.strict && code != subject {
		p.mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
		return
	}
	requiredAccept, hasAccept := p.accept[r.URL.Path]
	body, hasBody := p.data[dataKey{path: r.URL.Path, subject: subject}]
	p.mu.Unlock()

	if hasAccept && r.Header.Get("Accept") != requiredAccept {
		w.WriteHeader(http.StatusNotAcceptable)
		return
	}
	if hasBody {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Result  []any  `json:"result"`
		Subject string `json:"subject"`
	}{Result: []any{}, Subject: subject})
}

// writeJSON writes v as the response body.
func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}
