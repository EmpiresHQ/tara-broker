package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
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
	// controlDialTimeout bounds the probe that tells a stale socket from a live
	// one.
	controlDialTimeout = 200 * time.Millisecond

	// controlLoginBeginTool and controlAdminAgent are the audit row's tool and
	// agent, the same ones the dashboard's login begin writes.
	controlLoginBeginTool = "login-begin"
	controlAdminAgent     = "admin"
)

// controlSocketPath is the path of the control socket in stateDir.
func controlSocketPath(stateDir string) string {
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
// stale socket file left by a dead daemon is removed; a live one is an error.
// When the path is too long for a unix socket, it logs a warning and returns a
// nil listener, so the daemon runs without the control socket.
func listenControlSocket(stateDir string, logger *slog.Logger) (net.Listener, error) {
	return listenControlSocketWithDial(stateDir, logger, func(path string) (net.Conn, error) {
		return net.DialTimeout("unix", path, controlDialTimeout)
	})
}

// listenControlSocketWithDial is listenControlSocket with the stale-socket
// probe injected, so that tests can present a dial failure that is not a
// refused connection.
func listenControlSocketWithDial(stateDir string, logger *slog.Logger, dial func(string) (net.Conn, error)) (net.Listener, error) {
	path := controlSocketPath(stateDir)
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
		conn, derr := dial(path)
		if derr == nil {
			_ = conn.Close()
			return nil, errors.New("control socket is already in use by another daemon")
		}
		// Only a refused connection proves the file stale. Any other dial
		// failure, such as a full connection queue on a live socket, leaves
		// the socket file for its owner and is reported as it is.
		if !errors.Is(derr, syscall.ECONNREFUSED) {
			return nil, derr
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

// control is the handler of the control socket's four routes.
type control struct {
	broker tara.Broker
	store  *store.Store
	clock  tara.Clock
	logger *slog.Logger
}

// newControl returns the HTTP handler of the daemon's control socket. It
// offers login and status only.
func newControl(b tara.Broker, st *store.Store, clock tara.Clock, logger *slog.Logger) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	c := &control{broker: b, store: st, clock: clock, logger: logger}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/services", c.getServices)
	mux.HandleFunc("POST /v1/login/{service}", c.postLogin)
	mux.HandleFunc("GET /v1/login/{service}/events", c.getLoginEvents)
	mux.HandleFunc("DELETE /v1/login/{service}", c.deleteLogin)
	return mux
}

// controlService is one service in the answer of GET /v1/services.
type controlService struct {
	Service   string `json:"service"`
	Title     string `json:"title"`
	State     string `json:"state"`
	ExpiresAt string `json:"expires_at"`
	LastError string `json:"last_error"`
}

// controlTime formats a status time as RFC 3339 in UTC, or the empty string
// when it is the zero time.
func controlTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func (c *control) getServices(w http.ResponseWriter, r *http.Request) {
	statuses := c.broker.Statuses()
	out := make([]controlService, 0, len(statuses))
	for _, st := range statuses {
		out = append(out, controlService{
			Service:   st.Service,
			Title:     st.Title,
			State:     string(st.State),
			ExpiresAt: controlTime(st.ExpiresAt),
			LastError: string(st.LastError),
		})
	}
	c.writeJSON(w, http.StatusOK, out)
}

// controlLoginRequest is the body of POST /v1/login/{service}.
type controlLoginRequest struct {
	Method string `json:"method"`
	Phone  string `json:"phone"`
	IDCode string `json:"id_code"`
}

// controlLoginOptions validates the login request and turns it into the
// broker's options. It rejects a missing method, a wrong method, and Mobile-ID
// without both a phone number and an identity code.
func controlLoginOptions(req controlLoginRequest) (tara.LoginOptions, bool) {
	switch tara.LoginMethod(req.Method) {
	case tara.LoginSmartIDQR:
		if req.Phone != "" || req.IDCode != "" {
			return tara.LoginOptions{}, false
		}
		return tara.LoginOptions{Method: tara.LoginSmartIDQR}, true
	case tara.LoginMobileID:
		if req.Phone == "" || req.IDCode == "" {
			return tara.LoginOptions{}, false
		}
		return tara.LoginOptions{
			Method: tara.LoginMobileID,
			Phone:  req.Phone,
			IDCode: req.IDCode,
		}, true
	default:
		return tara.LoginOptions{}, false
	}
}

func (c *control) postLogin(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("service")
	status, err := c.broker.Status(name)
	if err != nil {
		if tara.CodeOf(err) == tara.CodeBadRequest {
			c.writeError(w, http.StatusNotFound, "unknown service")
			return
		}
		c.logger.Error("control socket: cannot read a service status",
			"service", name, "code", string(tara.CodeOf(err)))
		c.writeError(w, http.StatusInternalServerError, "cannot read the service")
		return
	}

	var req controlLoginRequest
	if err := decodeControlBody(w, r, &req); err != nil {
		c.writeError(w, http.StatusBadRequest, "bad request body")
		return
	}
	opt, ok := controlLoginOptions(req)
	if !ok {
		c.writeError(w, http.StatusBadRequest, "bad request body")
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

// controlBrokerMessage returns the broker's own message, which is written by
// us and holds nothing the owner typed.
func controlBrokerMessage(err error) string {
	var te *tara.Error
	if errors.As(err, &te) && te.Msg != "" {
		return te.Msg
	}
	return "the login could not start"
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

// decodeControlBody reads at most 4 KiB of JSON from r into v, rejecting
// unknown fields and anything after the one JSON value.
func decodeControlBody(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, controlBodyLimit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after the JSON body")
	}
	return nil
}

// controlEvent is one line of the events stream. Every field but state is
// omitted when empty; state is always present, so that no attempt is exactly
// {"state":""}.
type controlEvent struct {
	AttemptID   string `json:"attempt_id,omitempty"`
	Method      string `json:"method,omitempty"`
	State       string `json:"state"`
	DeviceLink  string `json:"device_link,omitempty"`
	ControlCode string `json:"control_code,omitempty"`
	Error       string `json:"error,omitempty"`
}

func (c *control) getLoginEvents(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("service")
	flusher, ok := w.(http.Flusher)
	if !ok {
		c.writeError(w, http.StatusInternalServerError, "streaming is not available")
		return
	}

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)

	var prev tara.LoginView
	sent := false
	for {
		view := c.broker.Login(name)
		if view.State == "done" || view.State == "failed" {
			view.DeviceLink = ""
			view.ControlCode = ""
		}
		if !sent || view != prev {
			line, err := json.Marshal(controlEvent{
				AttemptID:   view.AttemptID,
				Method:      string(view.Method),
				State:       view.State,
				DeviceLink:  view.DeviceLink,
				ControlCode: view.ControlCode,
				Error:       view.Error,
			})
			if err != nil {
				c.logger.Error("control socket: cannot encode a login event", "service", name)
				return
			}
			line = append(line, '\n')
			if _, err := w.Write(line); err != nil {
				return
			}
			flusher.Flush()
			sent = true
			prev = view
			if view.State == "" || view.State == "done" || view.State == "failed" {
				return
			}
		}

		select {
		case <-r.Context().Done():
			return
		case <-c.clock.After(controlPollInterval):
		}
	}
}

func (c *control) deleteLogin(w http.ResponseWriter, r *http.Request) {
	c.broker.CancelLogin(r.PathValue("service"))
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
