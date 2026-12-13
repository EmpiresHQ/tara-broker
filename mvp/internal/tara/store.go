package tara

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Session is a persisted, authenticated portal session.
type Session struct {
	Service   string            `json:"service"`
	Mode      string            `json:"mode"`
	UA        string            `json:"ua"`
	Cookies   []Cookie          `json:"cookies"`
	Extra     map[string]string `json:"extra,omitempty"`
	FinalURL  string            `json:"final_url"`
	SavedAt   time.Time         `json:"saved_at"`
	LastCheck time.Time         `json:"last_check,omitempty"`
	Alive     bool              `json:"alive"`
	LastError string            `json:"last_error,omitempty"`
}

// Home returns the state directory (0600 inside), creating it if needed.
func Home() string {
	if v := os.Getenv("TARA_BROKER_HOME"); v != "" {
		return v
	}
	base, err := os.UserHomeDir()
	if err != nil {
		base = "."
	}
	return filepath.Join(base, ".local", "state", "tara-broker")
}

func ensureHome() (string, error) {
	dir := Home()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func sessionPath(service string) (string, error) {
	dir, err := ensureHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "session-"+strings.ToLower(service)+".json"), nil
}

// SaveSession writes a session with 0600 permissions.
func SaveSession(s *Session) error {
	path, err := sessionPath(s.Service)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// LoadSession reads one service's session.
func LoadSession(service string) (*Session, error) {
	path, err := sessionPath(service)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s Session
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// ListSessions returns every stored session, newest first.
func ListSessions() ([]*Session, error) {
	dir, err := ensureHome()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []*Session
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "session-") {
			continue
		}
		s, err := LoadSession(strings.TrimSuffix(strings.TrimPrefix(e.Name(), "session-"), ".json"))
		if err == nil && s != nil {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].SavedAt.After(out[b].SavedAt) })
	return out, nil
}

// Client rebuilds an HTTP client from a stored session.
func (s *Session) Client() *Client {
	jar := NewJar()
	jar.Load(s.Cookies)
	return NewClient(s.UA, jar)
}

// Check pings the service with the stored cookies and reports whether the
// session still authenticates. Expired sessions land back on TARA or on the
// portal's own login page — or, for SPA backends, answer 401 in place.
func (s *Session) Check(ctx context.Context) (bool, string, error) {
	svc, err := Lookup(s.Service)
	if err != nil {
		return false, "", err
	}
	c := s.Client()
	status, _, finalURL, err := c.Probe(ctx, svc.Ping)
	if err != nil {
		return false, "", err
	}
	s.LastCheck = time.Now()
	s.LastError = ""
	alive := aliveFrom(status, finalURL)
	switch {
	case alive:
	case strings.Contains(finalURL, "tara.ria.ee") || strings.Contains(finalURL, "/login"):
		s.LastError = "redirected to login: " + finalURL
	case status >= 400:
		s.LastError = fmt.Sprintf("HTTP %d from %s", status, finalURL)
	}
	// Persist rotated cookies and the new verdict.
	s.Cookies = c.Jar.Snapshot()
	s.Alive = alive
	_ = SaveSession(s)
	return alive, finalURL, nil
}

// aliveFrom reports whether a probe means "still logged in": any 4xx/5xx or a
// redirect to a login page is dead. SPAs answer 401/403 in place with no
// redirect, so the status has to be part of the verdict.
func aliveFrom(status int, finalURL string) bool {
	return status < 400 &&
		!strings.Contains(finalURL, "tara.ria.ee") &&
		!strings.Contains(finalURL, "/v1/login") &&
		!strings.Contains(finalURL, "/sso/login")
}

// Probe fetches a URL with the session's cookies and reports the HTTP status.
func (s *Session) Probe(ctx context.Context, rawURL string) (int, []byte, string, error) {
	return s.ProbeH(ctx, rawURL, nil)
}

// Do performs a request with the session's cookies (any method).
func (s *Session) Do(ctx context.Context, method, rawURL string, hdr map[string]string, payload []byte) (int, []byte, string, error) {
	c := s.Client()
	status, body, finalURL, err := c.Do(ctx, method, rawURL, hdr, payload)
	if err != nil {
		return status, nil, finalURL, err
	}
	s.Cookies = c.Jar.Snapshot()
	return status, body, finalURL, nil
}

// ProbeH is Probe with extra request headers.
func (s *Session) ProbeH(ctx context.Context, rawURL string, hdr map[string]string) (int, []byte, string, error) {
	c := s.Client()
	status, body, finalURL, err := c.ProbeH(ctx, rawURL, hdr)
	if err != nil {
		return status, nil, finalURL, err
	}
	s.Cookies = c.Jar.Snapshot()
	return status, body, finalURL, nil
}

// Get fetches a path on an authenticated service, e.g. Get(ctx, "health", "/toolaud/et/").
func (s *Session) Get(ctx context.Context, rawURL string) ([]byte, string, error) {
	_, body, finalURL, err := s.Probe(ctx, rawURL)
	if err != nil {
		return nil, finalURL, err
	}
	return body, finalURL, nil
}

// ---- pending logins (the interactive half of the MCP flow) ----

func pendingPath(service string) (string, error) {
	dir, err := ensureHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "pending-"+strings.ToLower(service)+".json"), nil
}

// SavePending remembers a half-finished login between tool calls.
func SavePending(p *Pending) error {
	path, err := pendingPath(p.Service)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// LoadPending reads a half-finished login.
func LoadPending(service string) (*Pending, error) {
	path, err := pendingPath(service)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var p Pending
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// ClearPending drops a half-finished login.
func ClearPending(service string) error {
	path, err := pendingPath(service)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Resume rebuilds a Flow around a stored pending login (same jar contents are
// not needed: TARA traces the login by its own session cookie, which we store
// with the pending record).
func Resume(ctx context.Context, p *Pending, jar *Jar) (*Flow, error) {
	svc, err := Lookup(p.Service)
	if err != nil {
		return nil, err
	}
	ua := p.UA
	if ua == "" {
		ua = DefaultUA
	}
	f := &Flow{svc: svc, client: NewClient(ua, jar), pending: p}
	if f.pending.CSRF == "" {
		// Re-read TARA's page to refresh the CSRF/session pair.
		body, finalURL, err := f.client.Get(ctx, taraInitPage)
		if err != nil {
			return nil, err
		}
		if strings.Contains(finalURL, "tara.ria.ee") {
			f.pending.CSRF = extractCSRF(body)
		}
	}
	return f, nil
}

// Describe renders a session as one human-readable line.
func (s *Session) Describe() string {
	extra := ""
	if len(s.Extra) > 0 {
		keys := make([]string, 0, len(s.Extra))
		for k := range s.Extra {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		extra = " extra=" + strings.Join(keys, ",")
	}
	return fmt.Sprintf("%-7s alive=%-5t saved=%s checked=%s cookies=%d%s",
		s.Service, s.Alive, s.SavedAt.Format("2006-01-02 15:04"), stamp(s.LastCheck), len(s.Cookies), extra)
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Format("2006-01-02 15:04")
}
