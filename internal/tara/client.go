package tara

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Jar is a minimal, serialisable cookie jar. net/http/cookiejar deliberately
// hides its contents, and we need to persist and re-inject cookies across
// process restarts, so we keep our own map keyed by cookie domain.
type Jar struct {
	mu      sync.Mutex
	cookies map[string]map[string]Cookie
}

// Cookie is the on-disk representation of one cookie.
type Cookie struct {
	Name     string    `json:"name"`
	Value    string    `json:"value"`
	Domain   string    `json:"domain"`
	Path     string    `json:"path"`
	Secure   bool      `json:"secure"`
	HTTPOnly bool      `json:"http_only"`
	Expires  time.Time `json:"expires,omitempty"`
}

// NewJar returns an empty jar.
func NewJar() *Jar { return &Jar{cookies: map[string]map[string]Cookie{}} }

// SetCookies implements http.CookieJar.
func (j *Jar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, c := range cookies {
		domain := c.Domain
		if domain == "" {
			domain = u.Hostname()
		}
		domain = strings.TrimPrefix(domain, ".")
		bucket, ok := j.cookies[domain]
		if !ok {
			bucket = map[string]Cookie{}
			j.cookies[domain] = bucket
		}
		path := c.Path
		if path == "" {
			path = "/"
		}
		if c.MaxAge < 0 || (!c.Expires.IsZero() && c.Expires.Before(time.Now())) {
			delete(bucket, c.Name)
			continue
		}
		bucket[c.Name] = Cookie{
			Name: c.Name, Value: c.Value, Domain: domain, Path: path,
			Secure: c.Secure, HTTPOnly: c.HttpOnly, Expires: c.Expires,
		}
	}
}

// Cookies implements http.CookieJar.
func (j *Jar) Cookies(u *url.URL) []*http.Cookie {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []*http.Cookie
	host := u.Hostname()
	for domain, bucket := range j.cookies {
		if host != domain && !strings.HasSuffix(host, "."+domain) {
			continue
		}
		for _, c := range bucket {
			if !c.Expires.IsZero() && c.Expires.Before(time.Now()) {
				continue
			}
			out = append(out, &http.Cookie{Name: c.Name, Value: c.Value, Path: c.Path, Domain: c.Domain})
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

// Snapshot returns every stored cookie, for persistence.
func (j *Jar) Snapshot() []Cookie {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []Cookie
	for _, bucket := range j.cookies {
		for _, c := range bucket {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Domain != out[b].Domain {
			return out[a].Domain < out[b].Domain
		}
		return out[a].Name < out[b].Name
	})
	return out
}

// Load rehydrates a jar from persisted cookies.
func (j *Jar) Load(cookies []Cookie) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, c := range cookies {
		bucket, ok := j.cookies[c.Domain]
		if !ok {
			bucket = map[string]Cookie{}
			j.cookies[c.Domain] = bucket
		}
		bucket[c.Name] = c
	}
}

// Client is a cookie-preserving HTTP client with a stable User-Agent.
type Client struct {
	HTTP *http.Client
	Jar  *Jar
	UA   string
}

// NewClient builds a client with the given user agent and existing jar.
func NewClient(ua string, jar *Jar) *Client {
	if jar == nil {
		jar = NewJar()
	}
	if ua == "" {
		ua = DefaultUA
	}
	return &Client{
		Jar: jar,
		UA:  ua,
		HTTP: &http.Client{
			Jar:     jar,
			Timeout: 45 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				req.Header.Set("User-Agent", ua)
				if len(via) >= 20 {
					return errors.New("too many redirects")
				}
				return nil
			},
		},
	}
}

// DefaultUA is a plain desktop browser UA; TARA and the portals keep sessions
// bound to it, so it must not change between requests.
const DefaultUA = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"

// MobileUA is used for the Web2App (phone) flow.
const MobileUA = "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Mobile Safari/537.36"

// Get fetches a URL and returns the body plus the final URL after redirects.
func (c *Client) Get(ctx context.Context, raw string) ([]byte, string, error) {
	_, body, finalURL, err := c.Probe(ctx, raw)
	return body, finalURL, err
}

// Probe is Get with the HTTP status code. Session liveness must be decided on
// the status: SPA backends answer 401 for an expired session without
// redirecting, so "no redirect to /login" alone proves nothing.
func (c *Client) Probe(ctx context.Context, raw string) (int, []byte, string, error) {
	return c.ProbeH(ctx, raw, nil)
}

// ProbeH is Probe with extra request headers: the health portal rejects every
// /api call that lacks x-upp-personal-code.
func (c *Client) ProbeH(ctx context.Context, raw string, hdr map[string]string) (int, []byte, string, error) {
	return c.Do(ctx, http.MethodGet, raw, hdr, nil)
}

// Do performs one request with the session cookies and returns the status,
// body and final URL. extra headers win over the defaults.
func (c *Client) Do(ctx context.Context, method, raw string, hdr map[string]string, payload []byte) (int, []byte, string, error) {
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, raw, body)
	if err != nil {
		return 0, nil, "", err
	}
	req.Header.Set("User-Agent", c.UA)
	req.Header.Set("Accept-Language", "et,en;q=0.8")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/json;q=0.9,*/*;q=0.8")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, nil, "", err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, "", err
	}
	return resp.StatusCode, out, resp.Request.URL.String(), nil
}

// GetJSON fetches a URL expecting JSON, with the headers TARA's AJAX
// endpoints require (a bare Get gets the HTML login page instead).
func (c *Client) GetJSON(ctx context.Context, raw, referer string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", c.UA)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Accept-Language", "et,en;q=0.8")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", err
	}
	return body, resp.Request.URL.String(), nil
}

// PostForm submits an application/x-www-form-urlencoded body.
func (c *Client) PostForm(ctx context.Context, raw string, form url.Values, referer string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, raw, bytes.NewBufferString(form.Encode()))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", c.UA)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Accept-Language", "et,en;q=0.8")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode >= 400 {
		return body, resp.Request.URL.String(), fmt.Errorf("POST %s: %s: %s", raw, resp.Status, truncate(string(body), 200))
	}
	return body, resp.Request.URL.String(), nil
}

// PostFormCookies is PostForm with an explicit cookie header, used right after
// a flow step where the jar may lag behind.
func (c *Client) PostFormCookies(ctx context.Context, raw string, form url.Values, referer string) ([]byte, string, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, raw, bytes.NewBufferString(form.Encode()))
	if err != nil {
		return nil, "", 0, err
	}
	req.Header.Set("User-Agent", c.UA)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Origin", originOf(raw))
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, "", 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return body, resp.Request.URL.String(), resp.StatusCode, nil
}

func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

var (
	formCSRFRe = regexp.MustCompile(`id="sidQrCodeForm"[\s\S]*?name="_csrf"\s+value="([^"]+)"`)
	metaCSRFRe = regexp.MustCompile(`name="_csrf"\s+content="([^"]+)"`)
	anyCSRFRe  = regexp.MustCompile(`name="_csrf"\s+value="([^"]+)"`)
	authCodeRe = regexp.MustCompile(`[?&]authCode=([A-Za-z0-9_-]+)`)
)

// extractCSRF pulls the CSRF token TARA renders into its login page.
func extractCSRF(body []byte) string {
	for _, re := range []*regexp.Regexp{formCSRFRe, metaCSRFRe, anyCSRFRe} {
		if m := re.FindSubmatch(body); m != nil {
			return string(m[1])
		}
	}
	return ""
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

var (
	jsonMessageRe = regexp.MustCompile(`"message"\s*:\s*"([^"]+)"`)
	controlCodeRe = regexp.MustCompile(`(?i)(?:control[-_ ]?code|kood)[^0-9]{0,40}?(\d{4})`)
)

// taraMessage pulls the human-readable message out of TARA's JSON error body.
func taraMessage(body []byte) string {
	if m := jsonMessageRe.FindSubmatch(body); m != nil {
		return string(m[1])
	}
	return truncate(strings.TrimSpace(string(body)), 160)
}

// controlCodeFromHTML reads the 4-digit Mobile-ID control code TARA shows to
// the user (the phone's SIM displays the same number).
func controlCodeFromHTML(body []byte) string {
	if m := controlCodeRe.FindSubmatch(body); m != nil {
		return string(m[1])
	}
	return ""
}
