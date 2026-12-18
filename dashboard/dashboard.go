package dashboard

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/internal/liveqr"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The dashboard's own files are embedded, so the daemon is one binary and the
// pages need no network at all.
//
//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

const (
	// layoutFile is the one layout every page hangs on.
	layoutFile = "layout.html"
	// pageSuffix is the ending of a page template in dashboard/templates.
	pageSuffix = ".html"
	// livePageTemplate is the one standalone template: it never inherits the
	// admin layout, its navigation, CSRF field or identity data.
	livePageTemplate = "login_live.html"

	// flashMarkup is the line every page shows for a failed state change. It
	// belongs to the layout and not to a page: any page may be the next one the
	// owner opens, and a code only one page displays is a code the others
	// silently lose.
	flashMarkup = `{{if .Flash}}<p class="failure" role="alert">Error: {{.Flash}}</p>
{{end}}`
	// layoutAnchor is the line of layout.html the flash markup goes in front
	// of: the first line of the page body.
	layoutAnchor = `<header class="bar">`

	// footerMarkup is the running version every page shows at the bottom. It is
	// injected into the layout like the flash line so that no page template has
	// to repeat it.
	footerMarkup = `{{if .Version}}<footer class="footer">tara-brokerd {{.Version}}</footer>
{{end}}`
	// footerAnchor is where the footer goes in layout.html.
	footerAnchor = `</body>`
)

// Options is what the daemon hands the dashboard: the broker for everything
// that changes state, the store for tokens and the audit, the clock for
// anything that waits, and the Host headers the dashboard answers to.
type Options struct {
	Broker   tara.Broker
	Store    *store.Store
	Services []service.Provider // nil: no tool rows in the grant forms
	Clock    tara.Clock
	Hosts    []string // Host header values the dashboard answers to
	MCPURL   string   // the address agents connect to, as daemon.Info reports it; "" is allowed
	Logger   *slog.Logger
	Update   func() UpdateStatus // nil: no update status to show
	Live     *liveqr.Manager     // nil: no live viewer routes

	// PasswordIterations is the PBKDF2 iteration count the setup and
	// password-change handlers use. Zero means the production count. Tests
	// pass 1000; values below 1000 are refused by New.
	PasswordIterations int
}

// UpdateStatus is the update state the dashboard shows, ready to print: the
// daemon has already formatted the version texts and decided Newer — whether
// the latest release it last saw is newer than the running version. The
// dashboard parses no versions itself.
type UpdateStatus struct {
	Current string
	Latest  string
	Newer   bool
	Checked time.Time
	Mode    string
	Pending string
	Error   string
	GOOS    string
}

// Dashboard is the owner's web interface. Every value it shows comes from the
// broker or the store; it never talks to a portal.
type Dashboard struct {
	broker             tara.Broker
	store              *store.Store
	clock              tara.Clock
	passwordIterations int
	hosts              []string // lower case, for the host check
	mcpURL             string   // the address agents connect to, as the daemon reports it
	logger             *slog.Logger
	update             func() UpdateStatus // nil: no update status to show
	live               liveViewer
	livePage           *template.Template

	// services holds the providers by Name(), so a grant form can offer the
	// tools of the service of each identity. A service without a provider
	// offers no tool rows.
	services map[string]service.Provider

	pages  map[string]*template.Template // by page name, without the suffix
	static fs.FS
	auth   *adminAuth
	mux    *http.ServeMux

	// flash keeps one code per admin session until the next page of that
	// session renders it: a state change answers with a redirect, and the page
	// the owner lands on is where a failure is read. It is guarded by auth.mu
	// and pruned against the sessions themselves, because a code that outlives
	// its session is garbage and no session may lose one to another.
	flash map[string]tara.Code

	// apiPrincipals keeps, per admin session, the principal every service was
	// connected as when GET /api/grants last answered. POST /api/tokens
	// validates its grants against these, so a session that switched principal
	// after the owner read the list cannot grant under the new identity. It is
	// guarded by auth.mu and pruned against the sessions, like flash.
	apiPrincipals map[string]map[string]string

	// afterTokenCreate is a test-only pause point after the token creation
	// transaction commits and before the confirmation page reads its summary.
	afterTokenCreate func()
}

// New builds a Dashboard. It refuses options that would leave a page without
// what it needs, and it parses the templates once: a broken template is a
// start-up error, not a surprise on the first request.
func New(opt Options) (*Dashboard, error) {
	if opt.Broker == nil {
		return nil, errors.New("dashboard: Broker is required")
	}
	if opt.Store == nil {
		return nil, errors.New("dashboard: Store is required")
	}
	if opt.Clock == nil {
		return nil, errors.New("dashboard: Clock is required")
	}
	if len(opt.Hosts) == 0 {
		return nil, errors.New("dashboard: Hosts must name at least one host")
	}
	hosts := make([]string, 0, len(opt.Hosts))
	for i, host := range opt.Hosts {
		if strings.TrimSpace(host) == "" {
			return nil, fmt.Errorf("dashboard: Hosts[%d] is empty", i)
		}
		hosts = append(hosts, strings.ToLower(host))
	}
	iterations := opt.PasswordIterations
	if iterations == 0 {
		iterations = passwordIterations
	}
	if iterations < passwordMinIterations {
		return nil, fmt.Errorf("dashboard: PasswordIterations %d must be 0 or at least %d", opt.PasswordIterations, passwordMinIterations)
	}

	pages, err := parsePages(templateFS)
	if err != nil {
		return nil, err
	}
	livePage, err := parseLivePage(templateFS)
	if err != nil {
		return nil, err
	}
	static, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, fmt.Errorf("dashboard: static files: %w", err)
	}

	services := make(map[string]service.Provider, len(opt.Services))
	for i, provider := range opt.Services {
		if provider == nil {
			return nil, fmt.Errorf("dashboard: Services[%d] is nil", i)
		}
		name := provider.Name()
		if name == "" {
			return nil, fmt.Errorf("dashboard: Services[%d] has no name", i)
		}
		if _, duplicate := services[name]; duplicate {
			return nil, fmt.Errorf("dashboard: Services[%d] repeats the service %q", i, name)
		}
		services[name] = provider
	}

	logger := opt.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	d := &Dashboard{
		broker:             opt.Broker,
		store:              opt.Store,
		clock:              opt.Clock,
		passwordIterations: iterations,
		hosts:              hosts,
		mcpURL:             opt.MCPURL,
		logger:             logger,
		update:             opt.Update,
		services:           services,
		pages:              pages,
		livePage:           livePage,
		static:             static,
		auth:               newAdminAuth(opt.Clock),
		flash:              make(map[string]tara.Code),
		apiPrincipals:      make(map[string]map[string]string),
	}
	if opt.Live != nil {
		d.live = opt.Live
	}
	d.mux = http.NewServeMux()
	d.routes()
	return d, nil
}

// Handler returns the dashboard with its middleware, ready to mount at "/".
func (d *Dashboard) Handler() http.Handler {
	return d.handler(d.mux)
}

// handler wraps inner with the guards of the dashboard. The layers are wrapped
// innermost first: the security headers are added last so that they are on the
// outside of the chain and cover every response, including the refusals of the
// layers below. The JSON routes of the installer share the outer guards but
// answer in JSON where the pages redirect or render: they have their own
// session and CSRF layers, built on the same session store and cookie.
func (d *Dashboard) handler(inner http.Handler) http.Handler {
	var pages http.Handler = inner
	pages = d.withCSRF(pages)
	pages = d.withLoginDetailsFormGuard(pages)
	pages = d.withCareFormGuard(pages)
	pages = d.withPageFormLimit(pages)
	pages = d.withSession(pages)

	var api http.Handler = inner
	api = d.withAPICSRF(api)
	api = d.withAPISession(api)

	var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isLivePath(r) {
			d.serveLive(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			api.ServeHTTP(w, r)
			return
		}
		pages.ServeHTTP(w, r)
	})
	h = d.withSetup(h)
	h = d.withOriginCheck(h)
	h = d.withHostCheck(h)
	h = d.withSecurityHeaders(h)
	return h
}

// routes registers every path of the dashboard. Each task adds its lines here;
// nothing is registered anywhere else.
func (d *Dashboard) routes() {
	d.mux.Handle("GET /static/", d.staticFiles())
	d.mux.HandleFunc("GET /static/grant.js", d.getGrantScript)

	d.mux.HandleFunc("GET /login", d.getLogin)
	d.mux.HandleFunc("POST /login", d.postLogin)
	d.mux.HandleFunc("POST /logout", d.postLogout)

	d.mux.HandleFunc("GET /setup", d.getSetup)
	d.mux.HandleFunc("POST /setup", d.postSetup)
	d.mux.HandleFunc("GET /password", d.getPassword)
	d.mux.HandleFunc("POST /password", d.postPassword)
	d.mux.HandleFunc("GET /login-details", d.getLoginDetails)
	d.mux.HandleFunc("POST /login-details", d.postLoginDetails)

	// The root page: the pattern is "/{$}" and not "/", which would match
	// every unknown path and leave no 404.
	d.mux.HandleFunc("GET /{$}", d.getServices)
	d.mux.HandleFunc("POST /services/sort", d.postServiceSort)
	d.mux.HandleFunc("POST /services/{name}/favorite", d.postFavorite)
	d.mux.HandleFunc("POST /services/{name}/enable", d.postEnable)
	d.mux.HandleFunc("POST /services/{name}/disable", d.postDisable)
	d.mux.HandleFunc("POST /services/{name}/rediscover", d.postRediscover)
	d.mux.HandleFunc("POST /care", d.postCare)

	d.mux.HandleFunc("GET /services/{name}/login", d.getServiceLogin)
	d.mux.HandleFunc("POST /services/{name}/login", d.postServiceLogin)
	d.mux.HandleFunc("POST /services/{name}/login/cancel", d.postServiceLoginCancel)
	d.mux.HandleFunc("GET /services/{name}/login/status", d.getServiceLoginStatus)

	d.mux.HandleFunc("GET /tokens", d.getTokens)
	d.mux.HandleFunc("POST /tokens", d.postTokens)
	d.mux.HandleFunc("POST /tokens/{id}/revoke", d.postRevokeToken)
	d.mux.HandleFunc("GET /tokens/{id}/edit", d.getTokenEdit)
	d.mux.HandleFunc("POST /tokens/{id}/edit", d.postTokenEdit)

	d.mux.HandleFunc("GET /audit", d.getAudit)

	// The JSON routes of the agents installer.
	d.mux.HandleFunc("POST /api/login", d.postAPILogin)
	d.mux.HandleFunc("GET /api/grants", d.getAPIGrants)
	d.mux.HandleFunc("POST /api/tokens", d.postAPITokens)
}

// staticFiles serves the embedded stylesheet and, later, the login script.
func (d *Dashboard) staticFiles() http.Handler {
	return &noStoreHandler{
		next: http.StripPrefix("/static/", http.FileServerFS(d.static)),
	}
}

// noStoreHandler puts Cache-Control: no-store back on every response of next,
// whatever status it chose: the file server of net/http deletes the header
// from its own 404 and 416 answers, and a browser that caches one of those
// keeps the error after the file is there.
type noStoreHandler struct {
	next http.Handler
}

func (h *noStoreHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.next.ServeHTTP(&noStoreWriter{ResponseWriter: w}, r)
}

// noStoreWriter restores the header just before the status line goes out.
type noStoreWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *noStoreWriter) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.Header().Set("Cache-Control", "no-store")
	w.ResponseWriter.WriteHeader(status)
}

func (w *noStoreWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

// pageData is what a page template executes with: the fields the layout needs
// and, in Data, the page's own value.
type pageData struct {
	Data any
	// StorageFailure is the line the layout shows at the top of the page. It
	// is empty when the store is healthy.
	StorageFailure string
	// CSRF is the token every form of the page carries, taken from the session
	// behind the request. It is empty on the login page, which has no session
	// yet and whose POST is exempt from the CSRF check.
	CSRF string
	// Flash is the code of a failed state change, shown by the next page this
	// session renders and by no page after it. It is empty when nothing failed.
	Flash tara.Code
	// NoChrome omits the navigation and the logout form from the layout. The
	// setup page has no session and must offer no way into the dashboard.
	NoChrome bool
	// Version is the running version shown in the footer of every page. It is
	// empty when no update accessor was given.
	Version string
}

// render writes one page through its template. The page is executed into a
// buffer first, so that a template failure becomes an empty 500 instead of a
// half-written page.
func (d *Dashboard) render(w http.ResponseWriter, r *http.Request, status int, page string, data any) {
	tmpl, ok := d.pages[page]
	if !ok {
		d.logger.Error("dashboard: no such page", "page", page)
		writeText(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}

	pd := pageData{Data: data, NoChrome: page == "setup"}
	if d.update != nil {
		pd.Version = d.update().Current
	}
	if sess, ok := sessionFrom(r.Context()); ok {
		pd.CSRF = sess.csrf
		pd.Flash = d.takeFlash(sess.id)
	}
	if !d.store.Healthy() {
		pd.StorageFailure = storageFailureText
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, pd); err != nil {
		// The template error may quote page data; neither the page nor the log
		// gets it.
		d.logger.Error("dashboard: cannot render page", "page", page)
		writeText(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if _, err := buf.WriteTo(w); err != nil {
		d.logger.Error("dashboard: cannot write page", "page", page)
	}
}

// parsePages parses layout.html once and gives every page of
// dashboard/templates its own clone of the layout with the page parsed into
// it, so that every page has its own content block.
func parsePages(fsys fs.FS) (map[string]*template.Template, error) {
	layout, err := fs.ReadFile(fsys, "templates/"+layoutFile)
	if err != nil {
		return nil, fmt.Errorf("dashboard: reading %s: %w", layoutFile, err)
	}
	text, err := withFlashMarkup(string(layout))
	if err != nil {
		return nil, err
	}
	text, err = withFooterMarkup(text)
	if err != nil {
		return nil, err
	}
	base, err := template.New("layout").Funcs(pageFuncs).Parse(text)
	if err != nil {
		return nil, fmt.Errorf("dashboard: parsing %s: %w", layoutFile, err)
	}

	sources, err := pageSources(fsys)
	if err != nil {
		return nil, err
	}

	pages := make(map[string]*template.Template, len(sources))
	for name, text := range sources {
		page, err := base.Clone()
		if err != nil {
			return nil, fmt.Errorf("dashboard: cloning %s for page %q: %w", layoutFile, name, err)
		}
		if _, err := page.Parse(text); err != nil {
			return nil, fmt.Errorf("dashboard: parsing page %q: %w", name, err)
		}
		pages[name] = page
	}
	return pages, nil
}

// parseLivePage parses the standalone viewer template on its own, without the
// admin layout.
func parseLivePage(fsys fs.FS) (*template.Template, error) {
	text, err := fs.ReadFile(fsys, "templates/"+livePageTemplate)
	if err != nil {
		return nil, fmt.Errorf("dashboard: reading %s: %w", livePageTemplate, err)
	}
	page, err := template.New(livePageTemplate).Parse(string(text))
	if err != nil {
		return nil, fmt.Errorf("dashboard: parsing %s: %w", livePageTemplate, err)
	}
	return page, nil
}

// withFlashMarkup puts the flash line into the layout source, in front of the
// navigation bar. A layout without the anchor is a broken file and therefore a
// start-up error, like every other template fault.
func withFlashMarkup(layout string) (string, error) {
	if !strings.Contains(layout, layoutAnchor) {
		return "", fmt.Errorf("dashboard: %s has no %q to put the flash line in front of", layoutFile, layoutAnchor)
	}
	return strings.Replace(layout, layoutAnchor, flashMarkup+layoutAnchor, 1), nil
}

// withFooterMarkup puts the version footer into the layout source in front of
// the closing body tag.
func withFooterMarkup(layout string) (string, error) {
	if !strings.Contains(layout, footerAnchor) {
		return "", fmt.Errorf("dashboard: %s has no %q to put the footer in front of", layoutFile, footerAnchor)
	}
	return strings.Replace(layout, footerAnchor, footerMarkup+footerAnchor, 1), nil
}

// pageSources reads the text of every page template, keyed by page name.
func pageSources(fsys fs.FS) (map[string]string, error) {
	sources := make(map[string]string)
	entries, err := fs.ReadDir(fsys, "templates")
	if err != nil {
		return nil, fmt.Errorf("dashboard: reading templates: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, pageSuffix) || name == layoutFile || name == livePageTemplate {
			continue
		}
		text, err := fs.ReadFile(fsys, "templates/"+name)
		if err != nil {
			return nil, fmt.Errorf("dashboard: reading %s: %w", name, err)
		}
		sources[strings.TrimSuffix(name, pageSuffix)] = string(text)
	}
	return sources, nil
}

// grantFormScript is the dashboard's own small script for the selector grant
// form: it keeps nested tool controls disabled while their scope is not
// chosen, so a browser submits only the chosen scopes' default controls.
const grantFormScript = `(function () {
	"use strict";
	function sync(pick) {
		var box = pick.querySelector('input[type="checkbox"][name="grant"]');
		var on = !!(box && box.checked);
		var fields = pick.querySelectorAll('input[type="checkbox"]');
		for (var i = 0; i < fields.length; i++) {
			if (fields[i].name === "grant") {
				continue;
			}
			fields[i].disabled = !on;
		}
	}
	var picks = document.querySelectorAll(".pick[data-grant-pick]");
	for (var i = 0; i < picks.length; i++) {
		(function (pick) {
			var box = pick.querySelector('input[type="checkbox"][name="grant"]');
			if (box) {
				box.addEventListener("change", function () { sync(pick); });
			}
			sync(pick);
		})(picks[i]);
	}
})();
`

// getGrantScript serves the selector grant form's own script from the same
// origin, so the page CSP allows no inline code.
func (d *Dashboard) getGrantScript(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	_, _ = io.WriteString(w, grantFormScript)
}
