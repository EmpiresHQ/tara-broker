package dashboard

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/EmpiresHQ/tara-broker/store"
)

// Texts the dashboard writes itself. They never carry storage or portal text:
// the owner gets a sentence we wrote, and the log gets the code.
const (
	// noPasswordText tells the owner the one step that has to happen before
	// the dashboard can do anything at all. The API routes answer with it; the
	// pages send the owner to the setup page instead.
	noPasswordText = "No admin password is set. Open the dashboard in a browser to set one."
	// storageFailureText is the line every page shows while the store cannot
	// be used.
	storageFailureText = "Storage failure: the daemon cannot save its state. Agents are not being served."
	// forbiddenText is the body of every refusal of this package.
	forbiddenText = "Forbidden"
	// contentSecurityPolicy allows only the dashboard's own files: no script
	// from anywhere else, images from itself or from a data: URL (the QR code
	// of E6-T5), and no frames.
	contentSecurityPolicy = "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'"
)

// withSecurityHeaders puts the headers of the epic on every response,
// including the errors and the 404s: it is the outermost layer, and the
// headers are set before anything else runs.
func (d *Dashboard) withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		next.ServeHTTP(w, r)
	})
}

// withHostCheck answers only to the Host headers the daemon was configured
// with. The comparison ignores case: Host header names are case-insensitive,
// the port is not.
func (d *Dashboard) withHostCheck(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !d.knowsHost(r.Host) {
			writeText(w, http.StatusForbidden, forbiddenText)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// knowsHost reports whether host is one of the configured Host headers,
// ignoring case. The port is part of the comparison: another port is another
// origin.
func (d *Dashboard) knowsHost(host string) bool {
	if host == "" {
		return false
	}
	for _, allowed := range d.hosts {
		if strings.EqualFold(allowed, host) {
			return true
		}
	}
	return false
}

// withOriginCheck refuses a POST whose Origin is not this very dashboard. A
// browser sends one Origin header and cannot forge its value; requiring
// exactly one and that value keeps a page of another site from posting here.
func (d *Dashboard) withOriginCheck(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			origins := r.Header.Values("Origin")
			if len(origins) != 1 || origins[0] != "http://"+r.Host {
				writeText(w, http.StatusForbidden, forbiddenText)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// withSetup sends the owner to the first-run setup page until an admin password
// is stored: without one there is nothing the dashboard could check a login
// against. The setup page and the static files reach the mux, and the JSON
// routes of the installer answer with the sentence that says what to do.
func (d *Dashboard) withSetup(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := d.store.AdminHash()
		switch {
		case err == nil:
			next.ServeHTTP(w, r)
		case errors.Is(err, store.ErrNotFound):
			switch {
			case strings.HasPrefix(r.URL.Path, "/api/"):
				writeText(w, http.StatusServiceUnavailable, noPasswordText)
			case setupReachable(r):
				next.ServeHTTP(w, r)
			default:
				redirect(w, "/setup")
			}
		default:
			// A store that cannot be read is not a missing password: sending
			// the owner to set one that may already exist would be a lie.
			d.logger.Error("dashboard: cannot read the admin password", "error", err)
			writeText(w, http.StatusServiceUnavailable, storageFailureText)
		}
	})
}

// setupReachable reports whether a request may reach the mux while no admin
// password is stored: the setup page itself and the static files.
func setupReachable(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet:
		return r.URL.Path == "/setup" || strings.HasPrefix(r.URL.Path, "/static/")
	case http.MethodPost:
		return r.URL.Path == "/setup"
	default:
		return false
	}
}

// writeText answers with plain text, for the responses this package writes
// itself rather than through a template.
func writeText(w http.ResponseWriter, status int, text string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	// The client may be gone; there is nothing left to tell it then.
	_, _ = io.WriteString(w, text+"\n")
}
