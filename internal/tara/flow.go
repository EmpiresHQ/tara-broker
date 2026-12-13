package tara

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Mode selects how the Smart-ID confirmation reaches the user.
type Mode string

const (
	// ModeLink returns a Web2App universal link that opens the Smart-ID app.
	ModeLink Mode = "link"
	// ModeQR returns a device link that is meant to be rendered as a QR code.
	ModeQR Mode = "qr"
	// ModeMID uses Mobile-ID: TARA asks the phone's SIM to confirm with PIN1.
	// No app, no QR, no second screen — the phone-only path.
	ModeMID Mode = "mid"
)

const taraBase = "https://tara.ria.ee"
const taraInitPage = taraBase + "/auth/init"

// Pending is a Smart-ID login waiting for the human to confirm on the phone.
type Pending struct {
	Service    string `json:"service"`
	Mode       Mode   `json:"mode"`
	DeviceLink string `json:"device_link"`
	AuthCode   string `json:"auth_code"`
	CSRF       string `json:"csrf"`
	// SessionToken identifies the Smart-ID session to TARA's poll endpoint.
	SessionToken string    `json:"session_token,omitempty"`
	StartedAt    time.Time `json:"started_at"`
	UA           string    `json:"ua"`
	// Cookies carries TARA's own login session between processes: the poll
	// endpoint only answers the client that started the flow.
	Cookies []Cookie `json:"cookies,omitempty"`
	// Mobile-ID only: the phone number and personal code used for init, plus
	// the control code TARA shows and the phone's SIM displays as well.
	Phone       string `json:"phone,omitempty"`
	IDCode      string `json:"id_code,omitempty"`
	ControlCode string `json:"control_code,omitempty"`
}

// Flow drives one login: service -> TARA -> Smart-ID -> back to the service.
type Flow struct {
	svc     Service
	client  *Client
	pending *Pending
}

// Options configures a login attempt.
type Options struct {
	Mode Mode
	// Phone and IDCode are required for ModeMID (Mobile-ID: confirmation
	// happens on the phone's SIM, no app and no screen scanning involved).
	Phone  string
	IDCode string
}

// Begin walks the service's redirect chain until TARA's login page and starts
// the chosen Smart-ID / Mobile-ID exchange. It returns everything the user has
// to confirm; nothing is authenticated yet.
func Begin(ctx context.Context, serviceName string, mode Mode) (*Flow, *Pending, error) {
	return BeginWith(ctx, serviceName, Options{Mode: mode})
}

// BeginWith is Begin with full control over the login method.
func BeginWith(ctx context.Context, serviceName string, opt Options) (*Flow, *Pending, error) {
	svc, err := Lookup(serviceName)
	if err != nil {
		return nil, nil, err
	}
	mode := opt.Mode
	if mode == "" {
		mode = ModeLink
	}
	ua := DefaultUA
	if mode == ModeLink {
		ua = MobileUA
	}
	c := NewClient(ua, nil)

	body, finalURL, err := c.Get(ctx, svc.Start)
	if err != nil {
		return nil, nil, fmt.Errorf("opening %s: %w", svc.Start, err)
	}
	if svc.ReachTARA != nil {
		body, finalURL, err = svc.ReachTARA(ctx, c, body, finalURL)
		if err != nil {
			return nil, nil, err
		}
	}
	if !strings.Contains(finalURL, "tara.ria.ee") {
		return nil, nil, fmt.Errorf("redirect chain ended at %s, not at TARA (service flow changed?)", finalURL)
	}

	csrf := extractCSRF(body)
	if csrf == "" {
		return nil, nil, fmt.Errorf("TARA login page: no CSRF token found")
	}

	p := &Pending{Service: svc.Name, Mode: mode, CSRF: csrf, StartedAt: time.Now(), UA: ua}

	if mode == ModeMID {
		if opt.Phone == "" || opt.IDCode == "" {
			return nil, nil, fmt.Errorf("mobile-id needs both the phone number and the Estonian personal code (isikukood)")
		}
		respBody, _, status, err := c.PostFormCookies(ctx, taraBase+"/auth/mid/init", map[string][]string{
			"_csrf":            {csrf},
			"telephone_number": {opt.Phone},
			"id_code":          {opt.IDCode},
		}, taraInitPage)
		if err != nil {
			return nil, nil, err
		}
		if status >= 400 {
			return nil, nil, fmt.Errorf("mobile-id init: HTTP %d: %s", status, taraMessage(respBody))
		}
		p.Phone = opt.Phone
		p.IDCode = opt.IDCode
		p.ControlCode = controlCodeFromHTML(respBody)
		if csrf2 := extractCSRF(respBody); csrf2 != "" {
			p.CSRF = csrf2
		}
		p.Cookies = c.Jar.Snapshot()
		return &Flow{svc: svc, client: c, pending: p}, p, nil
	}

	endpoint := taraBase + "/auth/sid/qr-code/init"
	if mode == ModeLink {
		endpoint = taraBase + "/auth/sid/web2app/init"
	}
	respBody, _, status, err := c.PostFormCookies(ctx, endpoint, map[string][]string{"_csrf": {csrf}, "remember": {"on"}}, taraInitPage)
	if err != nil {
		return nil, nil, err
	}
	if status >= 400 {
		return nil, nil, fmt.Errorf("Smart-ID init %s: HTTP %d: %s", mode, status, truncate(string(respBody), 200))
	}

	p = &Pending{Service: svc.Name, Mode: mode, CSRF: csrf, StartedAt: time.Now(), UA: ua}
	// Web2App init answers with JSON; the QR flow only reveals the link on poll.
	var init struct {
		DeviceLink string `json:"deviceLink"`
	}
	if json.Unmarshal(respBody, &init) == nil && init.DeviceLink != "" {
		p.DeviceLink = init.DeviceLink
	} else if m := authCodeRe.FindSubmatch(respBody); m != nil {
		// Some variants embed the link in HTML.
		if lm := deviceLinkFromHTML(respBody); lm != "" {
			p.DeviceLink = lm
		}
	}
	if p.DeviceLink != "" {
		p.AuthCode = linkParam(p.DeviceLink, "authCode")
		p.SessionToken = linkParam(p.DeviceLink, "sessionToken")
	}
	f := &Flow{svc: svc, client: c, pending: p}
	p.Cookies = c.Jar.Snapshot()
	// The QR flow only reveals its device link on a later poll (the first one
	// comes back with deviceLink:null), so poke it a few times before showing
	// the code to the user.
	if p.DeviceLink == "" {
		for i := 0; i < 3 && p.DeviceLink == ""; i++ {
			_, _, _ = f.PollOnce(ctx)
			if p.DeviceLink != "" {
				break
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
		p.Cookies = c.Jar.Snapshot()
	}
	return f, p, nil
}

// linkParam pulls one query parameter out of a Smart-ID device link.
func linkParam(link, key string) string {
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	return u.Query().Get(key)
}

// deviceLinkFromHTML digs the device link out of TARA's HTML answers.
func deviceLinkFromHTML(body []byte) string {
	s := string(body)
	i := strings.Index(s, "https://smart-id.com/device-link")
	if i < 0 {
		return ""
	}
	rest := s[i:]
	if j := strings.IndexAny(rest, `"'<> `); j > 0 {
		return rest[:j]
	}
	return rest
}

// Pending returns the login data to show the user (device link + verify code).
func (f *Flow) Pending() *Pending { return f.pending }

// PollOnce asks TARA for the Smart-ID status. It returns the status string
// ("PENDING", "COMPLETED", ...), a possibly rotated device link, and an error
// when the Smart-ID side reported one.
//
// TARA only accepts GET here: a POST is treated as a duplicate request and the
// whole login session is invalidated with 403 "Keelatud päring".
func (f *Flow) PollOnce(ctx context.Context) (string, string, error) {
	if f.pending.Mode == ModeMID {
		body, _, err := f.client.GetJSON(ctx, taraBase+"/auth/mid/poll", taraBase+"/auth/mid/init")
		if err != nil {
			return "", "", err
		}
		var mid struct {
			Name    string `json:"name"` // TARA answers {"name":"PENDING"|"COMPLETED"}
			Status  string `json:"status"`
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(body, &mid); err != nil {
			return "", "", fmt.Errorf("mobile-id poll: %w (body: %s)", err, truncate(string(body), 160))
		}
		status := mid.Name
		if status == "" {
			status = mid.Status
		}
		if mid.Error != "" {
			return status, "", fmt.Errorf("mobile-id: %s: %s", mid.Error, taraMessage(body))
		}
		return status, "", nil
	}
	endpoint := taraBase + "/auth/sid/qr-code/poll"
	if f.pending.Mode == ModeLink {
		endpoint = taraBase + "/auth/sid/web2app/poll"
	}
	pollURL := endpoint
	if f.pending.SessionToken != "" {
		pollURL += "?sessionToken=" + url.QueryEscape(f.pending.SessionToken)
	}
	// TARA only reveals the QR device link when the poll carries the init
	// page as Referer; with a bare /auth/init Referer the link comes back null.
	referer := taraInitPage
	if f.pending.Mode == ModeQR {
		referer = taraBase + "/auth/sid/qr-code/init"
	} else {
		referer = taraBase + "/auth/sid/web2app/init"
	}
	body, _, err := f.client.GetJSON(ctx, pollURL, referer)
	if err != nil {
		return "", "", err
	}
	if trimmed := strings.TrimSpace(string(body)); strings.HasPrefix(trimmed, "<") {
		return "", "", fmt.Errorf("poll returned HTML instead of JSON — the TARA session expired (start a new login)")
	}
	var resp struct {
		Status     string `json:"status"`
		DeviceLink string `json:"deviceLink"`
		Error      string `json:"error"`
		Message    string `json:"message"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return "", "", fmt.Errorf("poll: %w (body: %s)", err, truncate(string(body), 160))
	}
	if resp.DeviceLink != "" && resp.DeviceLink != f.pending.DeviceLink {
		f.pending.DeviceLink = resp.DeviceLink
		f.pending.AuthCode = linkParam(resp.DeviceLink, "authCode")
		if tok := linkParam(resp.DeviceLink, "sessionToken"); tok != "" {
			f.pending.SessionToken = tok
		}
	}
	if resp.Error != "" {
		return resp.Status, resp.DeviceLink, fmt.Errorf("smart-id: %s: %s", resp.Error, resp.Message)
	}
	return resp.Status, resp.DeviceLink, nil
}

// Wait polls until the user confirms, the timeout expires or TARA errors.
func (f *Flow) Wait(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		status, _, err := f.PollOnce(ctx)
		if err != nil {
			return err
		}
		switch status {
		case "COMPLETED":
			return nil
		case "PENDING", "":
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		default:
			return fmt.Errorf("unexpected Smart-ID status %q", status)
		}
	}
	return fmt.Errorf("timed out after %s waiting for Smart-ID confirmation", timeout)
}

// Accept finishes the TARA flow: it accepts the OIDC request, follows the
// redirect chain back to the service and keeps every cookie it collects.
func (f *Flow) Accept(ctx context.Context) (*Session, error) {
	body, finalURL, status, err := f.client.PostFormCookies(ctx, taraBase+"/auth/accept",
		map[string][]string{"_csrf": {f.pending.CSRF}}, taraInitPage)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("TARA accept: HTTP %d: %s", status, truncate(string(body), 200))
	}
	// TARA may hand over an updated CSRF mid-flow.
	if csrf := extractCSRF(body); csrf != "" && csrf != f.pending.CSRF {
		f.pending.CSRF = csrf
		_, finalURL, status, _ = f.client.PostFormCookies(ctx, taraBase+"/auth/accept",
			map[string][]string{"_csrf": {csrf}}, taraInitPage)
		if status >= 400 {
			return nil, fmt.Errorf("TARA accept (retry): HTTP %d", status)
		}
	}

	sess := &Session{
		Service:  f.svc.Name,
		UA:       f.pending.UA,
		Cookies:  f.client.Jar.Snapshot(),
		SavedAt:  time.Now(),
		FinalURL: finalURL,
		Mode:     string(f.pending.Mode),
	}
	if f.svc.AfterAccept != nil {
		extra, err := f.svc.AfterAccept(ctx, f.client)
		if err == nil {
			sess.Extra = extra
			sess.Cookies = f.client.Jar.Snapshot()
		}
	}
	if len(sess.Cookies) == 0 {
		return nil, fmt.Errorf("login finished but no cookies were obtained (final URL %s)", finalURL)
	}
	return sess, nil
}
