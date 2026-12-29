package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/internal/liveqr"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/update"
)

const (
	// controlSocketName is the file name of the daemon's control socket inside
	// the state directory.
	controlSocketName = "control.sock"
	// controlBodyLimit is the most a request body on the control socket may
	// hold.
	controlBodyLimit = 4 << 10
	// controlPollInterval is how often the events stream reads the login view.
	controlPollInterval = 250 * time.Millisecond
	// controlEventLimit is the most one NDJSON events line may hold.
	controlEventLimit = 256 << 10

	// The fixed refusals of the control socket. They quote nothing the caller
	// sent and carry no contact value.
	controlErrBadBody     = "bad request body"
	controlErrBadQuery    = "bad request query"
	controlErrAttemptID   = "attempt_id is required"
	controlErrUnknown     = "unknown service"
	controlErrCannotRead  = "cannot read the service"
	controlErrCannotStart = "the login could not start"
	controlErrNoStream    = "streaming is not available"

	// controlLoginBeginTool and controlAdminAgent are the audit row's tool and
	// agent, the same ones the dashboard's login begin writes.
	controlLoginBeginTool = "login-begin"
	controlAdminAgent     = "admin"
)

// ControlSocketPath is the path of the daemon's control socket in stateDir.
func ControlSocketPath(stateDir string) string {
	return filepath.Join(stateDir, controlSocketName)
}

// controlSocketPathLimit is the longest socket path the platform's unix socket
// address holds, including the terminating NUL.
func controlSocketPathLimit() int {
	if runtime.GOOS == "darwin" {
		return 104
	}
	return 108
}

// listenControlSocket opens the control socket in stateDir with mode 0600. A
// stale socket file left by a dead daemon is removed. When the path is too
// long for a unix socket, it logs a warning and returns a nil listener, so the
// daemon runs without the control socket.
func listenControlSocket(stateDir string, logger *slog.Logger) (net.Listener, error) {
	path := ControlSocketPath(stateDir)
	if limit := controlSocketPathLimit(); len(path) >= limit {
		logger.Warn("control socket path is too long; running without the control socket",
			"bytes", len(path), "limit", limit)
		return nil, nil
	}

	fi, err := os.Lstat(path)
	switch {
	case err == nil:
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("control socket path is occupied by a file that is not a socket")
		}
		if rerr := os.Remove(path); rerr != nil {
			return nil, rerr
		}
	case errors.Is(err, os.ErrNotExist):
	default:
		return nil, err
	}

	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(path)
		return nil, err
	}
	return ln, nil
}

// controlSettings are the daemon facts GET /v1/about, GET /v1/services and
// POST /v1/unlock use.
type controlSettings struct {
	update        func() UpdateStatus
	dashboardAddr string
	locked        func() bool
	unlock        func(string) store.UnlockResult
}

// control is the handler of the control socket's six routes. It shares the
// daemon's one live viewer manager with the router and dashboard.
type control struct {
	broker        tara.Broker
	store         *store.Store
	clock         tara.Clock
	live          *liveqr.Manager
	logger        *slog.Logger
	update        func() UpdateStatus
	dashboardAddr string
	locked        func() bool
	unlock        func(string) store.UnlockResult
}

// newControl returns the HTTP handler of the daemon's control socket. It
// offers login, status and owner unlock only.
func newControl(b tara.Broker, st *store.Store, clock tara.Clock, live *liveqr.Manager, logger *slog.Logger) http.Handler {
	return newControlWith(b, st, clock, live, logger, controlSettings{})
}

// newControlWith is newControl with the daemon facts GET /v1/about reports.
func newControlWith(b tara.Broker, st *store.Store, clock tara.Clock, live *liveqr.Manager, logger *slog.Logger, settings controlSettings) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	c := &control{
		broker: b, store: st, clock: clock, live: live, logger: logger,
		update: settings.update, dashboardAddr: settings.dashboardAddr,
		locked: settings.locked, unlock: settings.unlock,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/services", c.getServices)
	mux.HandleFunc("GET /v1/about", c.getAbout)
	mux.HandleFunc("POST /v1/unlock", c.postUnlock)
	mux.HandleFunc("POST /v1/login/{service}", c.postLogin)
	mux.HandleFunc("GET /v1/login/{service}/events", c.getLoginEvents)
	mux.HandleFunc("DELETE /v1/login/{service}", c.deleteLogin)
	return mux
}

// controlService is one service in the answer of GET /v1/services.
type controlService struct {
	Service       string         `json:"service"`
	Title         string         `json:"title"`
	State         string         `json:"state"`
	Reason        string         `json:"reason"`
	ExpiresAt     string         `json:"expires_at"`
	LastError     string         `json:"last_error"`
	Offers        []controlOffer `json:"offers"`
	Locked        bool           `json:"locked,omitempty"`
	LockedMessage string         `json:"locked_message,omitempty"`
}

// controlAbout is the answer of GET /v1/about.
type controlAbout struct {
	Version      string `json:"version"`
	Latest       string `json:"latest"`
	Newer        bool   `json:"newer"`
	DashboardURL string `json:"dashboard_url"`
}

// controlUnlockRequest is the body of POST /v1/unlock. The password is never
// logged, audited or echoed back.
type controlUnlockRequest struct {
	Password string
}

// controlUnlockAnswer is one fixed answer of POST /v1/unlock. WaitSeconds is
// set only when the shared password throttle asks the caller to wait.
type controlUnlockAnswer struct {
	Status      string `json:"status"`
	WaitSeconds int    `json:"wait_seconds,omitempty"`
}

// dashboardURL formats a dashboard listener address as an http URL. An
// unspecified host (0.0.0.0 or ::) is reported as loopback on the same port.
func dashboardURL(addr string) string {
	if addr == "" {
		return ""
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "http://" + addr + "/"
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if ip.IsUnspecified() {
			if ip.Is4() {
				host = "127.0.0.1"
			} else {
				host = "::1"
			}
		}
	}
	return "http://" + net.JoinHostPort(host, port) + "/"
}

// controlOffer is one effective login offer of a service. It names only the
// selector and rendering shape: no contact value and no credential.
type controlOffer struct {
	Binding    string `json:"binding"`
	Provider   string `json:"provider"`
	Method     string `json:"method"`
	Input      string `json:"input"`
	Surface    string `json:"surface"`
	StoredPush bool   `json:"stored_push,omitempty"`
}

// controlTime formats a status time as RFC 3339 in UTC, or the empty string
// when it is the zero time.
func controlTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// controlNoQuery refuses any query parameter on a route that takes none.
func controlNoQuery(r *http.Request) error {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return err
	}
	if len(query) != 0 {
		return errors.New("unexpected query parameter")
	}
	return nil
}

// controlQueryAttemptID reads the optional attempt_id query parameter. It
// refuses repeated, empty, malformed or unknown query parameters explicitly.
func controlQueryAttemptID(r *http.Request) (id string, present bool, err error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return "", false, err
	}
	for key, values := range query {
		if key != "attempt_id" {
			return "", false, errors.New("unexpected query parameter")
		}
		if len(values) != 1 || values[0] == "" {
			return "", false, errors.New("empty or repeated attempt_id")
		}
	}
	values, ok := query["attempt_id"]
	if !ok {
		return "", false, nil
	}
	return values[0], true, nil
}

func (c *control) getServices(w http.ResponseWriter, r *http.Request) {
	if err := controlNoQuery(r); err != nil {
		c.writeError(w, http.StatusBadRequest, controlErrBadQuery)
		return
	}
	statuses := c.broker.Statuses()
	out := make([]controlService, 0, len(statuses))
	for _, st := range statuses {
		offers := make([]controlOffer, 0, len(st.Offers))
		for _, offer := range st.Offers {
			offers = append(offers, controlOffer{
				Binding:    offer.Binding,
				Provider:   offer.Provider,
				Method:     string(offer.Method),
				Input:      string(offer.Input),
				Surface:    string(offer.Surface),
				StoredPush: offer.StoredPush,
			})
		}
		locked := c.locked != nil && c.locked()
		item := controlService{
			Service:   st.Service,
			Title:     st.Title,
			State:     string(st.State),
			Reason:    st.Reason,
			ExpiresAt: controlTime(st.ExpiresAt),
			LastError: string(st.LastError),
			Offers:    offers,
		}
		if locked {
			item.Locked = true
			item.LockedMessage = store.LockedMessage
		}
		out = append(out, item)
	}
	c.writeJSON(w, http.StatusOK, out)
}

// decodeControlUnlock reads the one-field unlock body: only password is
// allowed, it must be a JSON string and may appear once, with no trailing
// data. The body shares the control socket's 4 KiB bound.
func decodeControlUnlock(w http.ResponseWriter, r *http.Request) (controlUnlockRequest, error) {
	r.Body = http.MaxBytesReader(w, r.Body, controlBodyLimit)
	dec := json.NewDecoder(r.Body)
	tok, err := dec.Token()
	if err != nil {
		return controlUnlockRequest{}, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return controlUnlockRequest{}, errors.New("the unlock body is not a JSON object")
	}
	var password string
	found := false
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return controlUnlockRequest{}, err
		}
		key, ok := keyTok.(string)
		if !ok || key != "password" {
			return controlUnlockRequest{}, errors.New("the unlock body carries an unknown field")
		}
		if found {
			return controlUnlockRequest{}, errors.New("the unlock body repeats a field")
		}
		found = true
		valueTok, err := dec.Token()
		if err != nil {
			return controlUnlockRequest{}, err
		}
		value, ok := valueTok.(string)
		if !ok {
			return controlUnlockRequest{}, errors.New("the unlock password is not a string")
		}
		password = value
	}
	endTok, err := dec.Token()
	if err != nil {
		return controlUnlockRequest{}, err
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return controlUnlockRequest{}, errors.New("the unlock body is not closed")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return controlUnlockRequest{}, errors.New("trailing data after the unlock body")
	}
	if !found {
		return controlUnlockRequest{}, errors.New("the unlock body has no password")
	}
	return controlUnlockRequest{Password: password}, nil
}

// postUnlock calls the daemon's one unlock function with the shared password
// throttle and answers one fixed result. It starts no dashboard session and
// never logs, audits or echoes the password.
func (c *control) postUnlock(w http.ResponseWriter, r *http.Request) {
	if err := controlNoQuery(r); err != nil {
		c.writeError(w, http.StatusBadRequest, controlErrBadQuery)
		return
	}
	req, err := decodeControlUnlock(w, r)
	if err != nil {
		c.writeError(w, http.StatusBadRequest, controlErrBadBody)
		return
	}
	if c.unlock == nil {
		c.writeJSON(w, http.StatusServiceUnavailable, controlUnlockAnswer{
			Status: string(store.UnlockRecoveryNeeded),
		})
		return
	}
	res := c.unlock(req.Password)
	answer := controlUnlockAnswer{Status: string(res.Status)}
	switch res.Status {
	case store.UnlockUnlocked:
		c.writeJSON(w, http.StatusOK, answer)
	case store.UnlockWrongPassword:
		c.writeJSON(w, http.StatusUnauthorized, answer)
	case store.UnlockWait:
		wait := res.WaitSeconds
		if wait < 1 {
			wait = 1
		}
		answer.WaitSeconds = wait
		w.Header().Set("Retry-After", strconv.Itoa(wait))
		c.writeJSON(w, http.StatusTooManyRequests, answer)
	case store.UnlockNoPassword:
		c.writeJSON(w, http.StatusConflict, answer)
	case store.UnlockRecoveryNeeded:
		c.writeJSON(w, http.StatusConflict, answer)
	default:
		c.writeJSON(w, http.StatusConflict, controlUnlockAnswer{
			Status: string(store.UnlockRecoveryNeeded),
		})
	}
}

func (c *control) getAbout(w http.ResponseWriter, r *http.Request) {
	if err := controlNoQuery(r); err != nil {
		c.writeError(w, http.StatusBadRequest, controlErrBadQuery)
		return
	}
	st := UpdateStatus{}
	if c.update != nil {
		st = c.update()
	}
	c.writeJSON(w, http.StatusOK, controlAbout{
		Version:      displayVersion(st.Current),
		Latest:       displayVersion(st.Latest),
		Newer:        update.Newer(st.Current, st.Latest),
		DashboardURL: dashboardURL(c.dashboardAddr),
	})
}

// controlLoginRequest is the selector-only body of POST /v1/login/{service}.
type controlLoginRequest struct {
	Method  string `json:"method"`
	Binding string `json:"binding"`
}

// validControlMethod reports whether m is one of the declared method names; an
// empty string lets the core resolve an unambiguous offered method.
func validControlMethod(m string) bool {
	switch tara.LoginMethod(m) {
	case "", tara.LoginSmartIDQR, tara.LoginSmartIDCode, tara.LoginMobileID, tara.LoginIDCard:
		return true
	}
	return false
}

// decodeControlLogin reads the 4 KiB bounded selector object explicitly: only
// method and binding are allowed, each a single JSON string, duplicates are
// refused and the removed phone and id_code keys are refused even when empty.
func decodeControlLogin(w http.ResponseWriter, r *http.Request) (controlLoginRequest, error) {
	r.Body = http.MaxBytesReader(w, r.Body, controlBodyLimit)
	dec := json.NewDecoder(r.Body)
	tok, err := dec.Token()
	if err != nil {
		return controlLoginRequest{}, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return controlLoginRequest{}, errors.New("the login body is not a JSON object")
	}
	var req controlLoginRequest
	seen := make(map[string]bool, 2)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return controlLoginRequest{}, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return controlLoginRequest{}, errors.New("the login body has a non-string key")
		}
		// The selector allowlist also rejects the removed phone and id_code
		// keys, even when their value is empty.
		if key != "method" && key != "binding" {
			return controlLoginRequest{}, errors.New("the login body carries an unknown field")
		}
		if seen[key] {
			return controlLoginRequest{}, errors.New("the login body repeats a field")
		}
		seen[key] = true
		valueTok, err := dec.Token()
		if err != nil {
			return controlLoginRequest{}, err
		}
		value, ok := valueTok.(string)
		if !ok {
			return controlLoginRequest{}, errors.New("the login selector value is not a string")
		}
		if key == "method" {
			req.Method = value
		} else {
			req.Binding = value
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return controlLoginRequest{}, err
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return controlLoginRequest{}, errors.New("the login body is not closed")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return controlLoginRequest{}, errors.New("trailing data after the login body")
	}
	return req, nil
}

func (c *control) postLogin(w http.ResponseWriter, r *http.Request) {
	if err := controlNoQuery(r); err != nil {
		c.writeError(w, http.StatusBadRequest, controlErrBadQuery)
		return
	}
	name := r.PathValue("service")
	status, err := c.broker.Status(name)
	if err != nil {
		if tara.CodeOf(err) == tara.CodeBadRequest {
			c.writeError(w, http.StatusNotFound, controlErrUnknown)
			return
		}
		c.logger.Error("control socket: cannot read a service status",
			"service", name, "code", string(tara.CodeOf(err)))
		c.writeError(w, http.StatusInternalServerError, controlErrCannotRead)
		return
	}

	req, err := decodeControlLogin(w, r)
	if err != nil || !validControlMethod(req.Method) {
		c.writeError(w, http.StatusBadRequest, controlErrBadBody)
		return
	}
	// Only the selector reaches the core: the saved push details are resolved
	// there and never travel over the socket.
	opt := tara.LoginOptions{Binding: req.Binding, Method: tara.LoginMethod(req.Method)}
	if c.locked != nil && c.locked() {
		c.writeError(w, http.StatusConflict, store.LockedMessage)
		return
	}

	attemptID, beginErr := c.broker.BeginLogin(name, opt)
	c.auditLoginBegin(name, beginErr)
	if beginErr != nil {
		msg := controlBrokerMessage(beginErr)
		switch {
		case status.State == tara.StateDisabled:
			c.writeError(w, http.StatusNotFound, msg)
		case status.State == tara.StateConnected || tara.CodeOf(beginErr) == tara.CodeBadRequest:
			c.writeError(w, http.StatusConflict, msg)
		default:
			c.writeError(w, http.StatusInternalServerError, msg)
		}
		return
	}
	c.writeJSON(w, http.StatusAccepted, struct {
		AttemptID string `json:"attempt_id"`
	}{AttemptID: attemptID})
}

// controlSelectsCard reports whether a control-socket login selector would
// choose the local ID card offer.
func controlSelectsCard(st tara.Status, method, binding string) bool {
	if method == string(tara.LoginIDCard) {
		return true
	}
	if method != "" {
		return false
	}
	var candidates []authn.Offer
	for _, offer := range st.Offers {
		if binding != "" && offer.Binding != binding {
			continue
		}
		candidates = append(candidates, offer)
	}
	var qrs []authn.Offer
	for _, offer := range candidates {
		if offer.Method == authn.MethodSmartIDQR {
			qrs = append(qrs, offer)
		}
	}
	switch {
	case len(qrs) == 1:
		return false
	case len(qrs) > 1:
		return false
	case len(candidates) == 1:
		return candidates[0].LocalCard || candidates[0].Method == authn.MethodIDCard
	default:
		return false
	}
}

// controlBrokerMessage returns the broker's own message, which is written by
// us and holds nothing the owner typed.
func controlBrokerMessage(err error) string {
	var te *tara.Error
	if errors.As(err, &te) && te.Msg != "" {
		return te.Msg
	}
	return controlErrCannotStart
}

// auditLoginBegin records one attempted login begin, with the same kind, agent,
// tool and outcome as the dashboard's begin. What the owner typed is never
// part of the row.
func (c *control) auditLoginBegin(service string, beginErr error) {
	outcome := "ok"
	if beginErr != nil {
		outcome = string(tara.CodeOf(beginErr))
	}
	err := c.store.AuditEvent(store.AuditRow{
		At:      c.clock.Now().Unix(),
		Kind:    "admin",
		Agent:   controlAdminAgent,
		Service: service,
		Tool:    controlLoginBeginTool,
		Outcome: outcome,
	})
	if err != nil {
		c.logger.Error("control socket: cannot write the audit row",
			"tool", controlLoginBeginTool, "error", err)
	}
}

// controlEvent is one line of the events stream. Every field but state is
// omitted when empty; state is always present, so that no attempt is exactly
// {"state":""}.
type controlEvent struct {
	AttemptID       string `json:"attempt_id,omitempty"`
	Binding         string `json:"binding,omitempty"`
	Provider        string `json:"provider,omitempty"`
	Method          string `json:"method,omitempty"`
	State           string `json:"state"`
	Surface         string `json:"surface,omitempty"`
	Revision        uint64 `json:"revision,omitempty"`
	Deadline        string `json:"deadline,omitempty"`
	FrameUntil      string `json:"frame_until,omitempty"`
	DeviceLink      string `json:"device_link,omitempty"`
	QRPNG           string `json:"qr_png,omitempty"`
	ControlCode     string `json:"control_code,omitempty"`
	BrowserRequired bool   `json:"browser_required,omitempty"`
	BrowserURL      string `json:"browser_url,omitempty"`
	Code            string `json:"code,omitempty"`
	Error           string `json:"error,omitempty"`
}

// controlEventBrowserRequired reports whether one owner attempt needs the
// shared live page in a browser. Agent attempts never receive an owner URL.
func controlEventBrowserRequired(view tara.LoginView) bool {
	if view.Source != tara.Owner {
		return false
	}
	return view.Surface == authn.SurfaceWidget || view.Surface == authn.SurfaceRedirect ||
		view.Need == authn.InputWidget
}

// controlEventFromView turns one broker view into its additive event line.
// Terminal states and expired frames carry no prompt credentials, and only the
// field the offer's surface renders is included. A browser-required owner
// attempt carries browser_required and its scoped browser_url, never a widget
// code, fake QR field or raw browser launch value.
func controlEventFromView(view tara.LoginView, now time.Time, browserURL string) controlEvent {
	ev := controlEvent{
		AttemptID:  view.AttemptID,
		Binding:    view.Binding,
		Provider:   view.Provider,
		Method:     string(view.Method),
		State:      view.State,
		Surface:    string(view.Surface),
		Revision:   view.Revision,
		Deadline:   controlTime(view.Deadline),
		FrameUntil: controlTime(view.FrameUntil),
		Code:       view.Code,
		Error:      view.Error,
	}
	if view.State == "" || view.State == "done" || view.State == "failed" {
		return ev
	}
	if !view.Deadline.IsZero() && !now.Before(view.Deadline) {
		return ev
	}
	if !view.FrameUntil.IsZero() && !now.Before(view.FrameUntil) {
		return ev
	}
	if controlEventBrowserRequired(view) {
		if browserURL != "" {
			ev.BrowserRequired = true
			ev.BrowserURL = browserURL
		}
		return ev
	}
	switch view.Surface {
	case authn.SurfaceQRLink:
		ev.DeviceLink = view.DeviceLink
	case authn.SurfaceQRPNG:
		ev.QRPNG = view.QRPNG
	case authn.SurfaceCompare:
		ev.ControlCode = view.ControlCode
	case authn.SurfaceWidget, authn.SurfaceRedirect, authn.SurfaceNone:
		// A widget or redirect owns its prompt and comparison; nothing from
		// the broker is forwarded.
	default:
		// Older fixtures from before the surface field carry the prompt value
		// directly. At most one of them is ever forwarded.
		switch {
		case view.QRPNG != "":
			ev.QRPNG = view.QRPNG
		case view.DeviceLink != "":
			ev.DeviceLink = view.DeviceLink
		case view.ControlCode != "":
			ev.ControlCode = view.ControlCode
		}
	}
	return ev
}

// encodeControlEvent encodes one event line within the 256 KiB NDJSON bound.
// When the prompt payload alone would exceed the bound, the payload fields are
// dropped rather than streaming an oversized or truncated value.
func encodeControlEvent(ev controlEvent) ([]byte, error) {
	line, err := json.Marshal(ev)
	if err != nil {
		return nil, err
	}
	if len(line)+1 <= controlEventLimit {
		return line, nil
	}
	ev.DeviceLink = ""
	ev.QRPNG = ""
	ev.ControlCode = ""
	line, err = json.Marshal(ev)
	if err != nil {
		return nil, err
	}
	if len(line)+1 <= controlEventLimit {
		return line, nil
	}
	return json.Marshal(controlEvent{State: ev.State})
}

func (c *control) getLoginEvents(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("service")
	scopedID, scoped, err := controlQueryAttemptID(r)
	if err != nil {
		c.writeError(w, http.StatusBadRequest, controlErrBadQuery)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		c.writeError(w, http.StatusInternalServerError, controlErrNoStream)
		return
	}

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)

	writeLine := func(line []byte) bool {
		out := make([]byte, 0, len(line)+1)
		out = append(out, line...)
		out = append(out, '\n')
		if _, err := w.Write(out); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	sendEmpty := func() {
		if line, err := encodeControlEvent(controlEvent{}); err == nil {
			writeLine(line)
		}
	}

	bound := ""
	boundSet := false
	browserURL := ""
	browserEmitted := false
	lastKey := ""
	for {
		view := c.broker.Login(name)
		if !boundSet {
			if scoped {
				if view.AttemptID != scopedID {
					sendEmpty()
					return
				}
			} else if view.AttemptID == "" {
				sendEmpty()
				return
			}
			bound = view.AttemptID
			boundSet = true
		}
		if view.AttemptID != bound {
			// The stream belongs to its initial attempt; never stream the
			// replacement attempt's fields.
			sendEmpty()
			return
		}
		now := c.clock.Now()
		if browserURL == "" && c.live != nil && controlEventBrowserRequired(view) &&
			view.State != "" && view.State != "done" && view.State != "failed" &&
			(view.Deadline.IsZero() || now.Before(view.Deadline)) {
			// One scoped owner URL per stream consumer and attempt; repeated
			// snapshots reuse it, and only the ticket URL crosses the socket.
			url, ierr := c.live.IssueOwner(name, view.AttemptID)
			if ierr != nil {
				c.logger.Warn("control socket: cannot issue the owner browser URL", "service", name)
			} else {
				browserURL = url
			}
		}
		handoffURL := ""
		if !browserEmitted {
			handoffURL = browserURL
		}
		ev := controlEventFromView(view, now, handoffURL)
		// The one-time browser handoff fields do not change the snapshot
		// identity, so an unchanged view emits no extra line when they drop.
		keyEvent := ev
		keyEvent.BrowserRequired = false
		keyEvent.BrowserURL = ""
		key, kerr := encodeControlEvent(keyEvent)
		if kerr != nil {
			c.logger.Error("control socket: cannot encode a login event", "service", name)
			return
		}
		if string(key) != lastKey || (ev.BrowserURL != "" && !browserEmitted) {
			line, lerr := encodeControlEvent(ev)
			if lerr != nil {
				c.logger.Error("control socket: cannot encode a login event", "service", name)
				return
			}
			if !writeLine(line) {
				return
			}
			lastKey = string(key)
			if ev.BrowserURL != "" {
				browserEmitted = true
			}
		}
		if view.State == "" || view.State == "done" || view.State == "failed" {
			return
		}

		select {
		case <-r.Context().Done():
			return
		case <-c.clock.After(controlPollInterval):
		}
	}
}

func (c *control) deleteLogin(w http.ResponseWriter, r *http.Request) {
	attemptID, present, err := controlQueryAttemptID(r)
	if err != nil || !present {
		c.writeError(w, http.StatusBadRequest, controlErrAttemptID)
		return
	}
	c.broker.CancelAttempt(r.PathValue("service"), attemptID)
	w.WriteHeader(http.StatusNoContent)
}

// controlError is the JSON body of a refused request. The message is written
// by us or comes from the broker's own safe Error.Msg.
type controlError struct {
	Error string `json:"error"`
}

func (c *control) writeError(w http.ResponseWriter, status int, msg string) {
	c.writeJSON(w, status, controlError{Error: msg})
}

// writeJSON answers one JSON value with Content-Type application/json.
func (c *control) writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		c.logger.Error("control socket: cannot encode a JSON answer")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"internal error"}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(body); err != nil {
		c.logger.Error("control socket: cannot write a JSON answer")
	}
}
