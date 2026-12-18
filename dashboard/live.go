package dashboard

import (
	"bytes"
	"html"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/EmpiresHQ/tara-broker/internal/liveqr"
)

const (
	// liveCookieName is the browser credential of one live view. It is scoped
	// to that view's own path and never grants any admin authority.
	liveCookieName = "tb_live"
	// liveCSP is the restrictive policy of the standalone viewer: only the
	// dashboard's own stylesheet, script and data-URI pictures.
	liveCSP = "default-src 'none'; connect-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
)

// liveViewer is what the dashboard needs from the one-time viewer manager.
type liveViewer interface {
	Redeem(ticket string) (liveqr.Viewer, error)
	View(id, secret string) (liveqr.View, error)
}

// liveStatus is the small projection the standalone viewer may see. It never
// carries the internal View: no nonce, surface, service, attempt or device link.
type liveStatus struct {
	State       string `json:"state"`
	QR          string `json:"qr,omitempty"`
	ControlCode string `json:"control_code,omitempty"`
}

// livePageData is what the standalone login_live.html template executes with.
type livePageData struct {
	StatusURL   string
	State       string
	StateText   string
	QR          template.URL
	ControlCode string
}

type liveRouteKind uint8

const (
	liveRouteNone liveRouteKind = iota
	liveRouteTicket
	liveRoutePage
	liveRouteStatus
)

// isLivePath reports whether a request is an attempt at a live route. Any
// malformed or non-GET attempt under this prefix goes to serveLive, which
// answers the uniform 404 instead of falling into the admin routes.
func isLivePath(r *http.Request) bool {
	p := r.URL.Path
	for strings.HasPrefix(p, "//") {
		p = p[1:]
	}
	return p == "/live" || strings.HasPrefix(p, "/live/")
}

// serveLive dispatches the three exact viewer routes and refuses everything
// else under /live with the same 404. It never logs a request or a credential.
func (d *Dashboard) serveLive(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", liveCSP)

	kind, id, ticket, ok := matchLivePath(r)
	if !ok || d.live == nil {
		writeText(w, http.StatusNotFound, notFoundText)
		return
	}
	switch kind {
	case liveRouteTicket:
		if crossSiteTicketNavigation(r) {
			d.renderLiveLanding(w, ticket)
			return
		}
		viewer, err := d.live.Redeem(ticket)
		if err != nil || viewer.ID == "" || viewer.Secret == "" || !validLiveSegment(viewer.ID) {
			writeText(w, http.StatusNotFound, notFoundText)
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name:     liveCookieName,
			Value:    viewer.Secret,
			Path:     liveViewPath(viewer.ID),
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
			Secure:   r.TLS != nil,
		})
		redirect(w, liveViewPath(viewer.ID))
	case liveRoutePage:
		secret, ok := liveSecret(r)
		if !ok {
			writeText(w, http.StatusNotFound, notFoundText)
			return
		}
		view, err := d.live.View(id, secret)
		if err != nil {
			writeText(w, http.StatusNotFound, notFoundText)
			return
		}
		d.renderLivePage(w, id, view)
	case liveRouteStatus:
		secret, ok := liveSecret(r)
		if !ok {
			writeText(w, http.StatusNotFound, notFoundText)
			return
		}
		view, err := d.live.View(id, secret)
		if err != nil {
			writeText(w, http.StatusNotFound, notFoundText)
			return
		}
		d.writeJSON(w, http.StatusOK, projectLive(view))
	default:
		writeText(w, http.StatusNotFound, notFoundText)
	}
}

// crossSiteTicketNavigation reports whether a browser followed the ticket link
// from another site. A Strict cookie is withheld during that navigation, so
// redemption waits for the same-origin landing first.
func crossSiteTicketNavigation(r *http.Request) bool {
	values := r.Header.Values("Sec-Fetch-Site")
	return len(values) == 1 && strings.EqualFold(strings.TrimSpace(values[0]), "cross-site")
}

// renderLiveLanding answers a cross-site ticket link with a same-origin page
// that continues to the exact ticket path. The ticket is not consumed here;
// the same-origin GET redeems it once, sets the Strict scoped cookie and
// redirects to the clean view URL.
func (d *Dashboard) renderLiveLanding(w http.ResponseWriter, ticket string) {
	target := html.EscapeString("/live/" + url.PathEscape(ticket))
	page := `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="referrer" content="no-referrer">
<meta http-equiv="refresh" content="0; url=` + target + `">
<title>Login</title>
<link rel="stylesheet" href="/static/style.css">
</head>
<body class="live">
<main class="content">
<section class="panel live-panel">
<h1>Login</h1>
<p class="state">Continue to the login page</p>
<p><a class="continue" href="` + target + `">Continue</a></p>
</section>
</main>
</body>
</html>
`
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(page))
}

func liveSecret(r *http.Request) (string, bool) {
	c, err := r.Cookie(liveCookieName)
	if err != nil || c.Value == "" {
		return "", false
	}
	return c.Value, true
}

func liveViewPath(id string) string {
	return "/live/view/" + url.PathEscape(id) + "/"
}

func liveStatusPath(id string) string {
	return liveViewPath(id) + "status"
}

// matchLivePath accepts only the exact canonical GET paths of contracts
// section 11. Encoded paths, queries, HEAD, POST and every nested or aliased
// path are refused before any credential is looked at.
func matchLivePath(r *http.Request) (kind liveRouteKind, id, ticket string, ok bool) {
	if r.Method != http.MethodGet {
		return liveRouteNone, "", "", false
	}
	if r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery ||
		r.URL.Fragment != "" || r.URL.Opaque != "" {
		return liveRouteNone, "", "", false
	}
	p := r.URL.Path
	if !strings.HasPrefix(p, "/live/") {
		return liveRouteNone, "", "", false
	}
	rest := strings.TrimPrefix(p, "/live/")
	if rest == "" {
		return liveRouteNone, "", "", false
	}
	if !strings.Contains(rest, "/") {
		if !validLiveSegment(rest) {
			return liveRouteNone, "", "", false
		}
		return liveRouteTicket, "", rest, true
	}
	if !strings.HasPrefix(rest, "view/") {
		return liveRouteNone, "", "", false
	}
	tail := strings.TrimPrefix(rest, "view/")
	if strings.HasSuffix(tail, "/status") {
		id = strings.TrimSuffix(tail, "/status")
		if !validLiveSegment(id) {
			return liveRouteNone, "", "", false
		}
		return liveRouteStatus, id, "", true
	}
	if strings.HasSuffix(tail, "/") {
		id = strings.TrimSuffix(tail, "/")
		if !validLiveSegment(id) {
			return liveRouteNone, "", "", false
		}
		return liveRoutePage, id, "", true
	}
	return liveRouteNone, "", "", false
}

// validLiveSegment accepts one canonical base64url segment and nothing else.
func validLiveSegment(s string) bool {
	if s == "" || len(s) > 512 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// projectLive turns the internal viewer view into the only fields a viewer
// may receive: a whitelisted state and either the freshly rendered picture or
// the comparison code.
func projectLive(view liveqr.View) liveStatus {
	st := liveStatus{State: liveState(view.State)}
	if st.State == "" || st.State == loginDone || st.State == loginStateFailed {
		return st
	}
	if view.DeviceLink != "" || view.QRPNG != "" {
		qr, err := renderLoginPicture(view.DeviceLink, view.QRPNG)
		if err != nil {
			st.State = loginStateFailed
			return st
		}
		st.QR = qr
	} else if view.ControlCode != "" {
		st.ControlCode = view.ControlCode
	}
	return st
}

func liveState(state string) string {
	switch state {
	case loginPending, loginVerifying, loginDone, loginStateFailed:
		return state
	default:
		return ""
	}
}

func liveStateText(state string) string {
	switch state {
	case loginPending:
		return "Waiting for approval"
	case loginVerifying:
		return "Checking your approval"
	case loginDone:
		return "Login complete"
	case loginStateFailed:
		return "The login is not available"
	default:
		return "Waiting for the login"
	}
}

func (d *Dashboard) renderLivePage(w http.ResponseWriter, id string, view liveqr.View) {
	if d.livePage == nil {
		writeText(w, http.StatusNotFound, notFoundText)
		return
	}
	st := projectLive(view)
	data := livePageData{
		StatusURL:   liveStatusPath(id),
		State:       st.State,
		StateText:   liveStateText(st.State),
		QR:          template.URL(st.QR),
		ControlCode: st.ControlCode,
	}
	var buf bytes.Buffer
	if err := d.livePage.Execute(&buf, data); err != nil {
		writeText(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = buf.WriteTo(w)
}
