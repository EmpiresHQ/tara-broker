// Package router is the MCP transport, the meta-tools, agent tokens and
// grants, and the audit log.
package router

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// Options is what the daemon hands the router: the broker for everything that
// touches a session, the store for tokens, grants and the audit, the service
// providers whose tools agents call, the clock for anything that waits, the
// Host headers this endpoint answers to, and a logger.
type Options struct {
	Broker   tara.Broker
	Store    *store.Store
	Services []service.Provider
	Clock    tara.Clock
	Hosts    []string // Host header values this endpoint answers to
	Logger   *slog.Logger
	// Locked reports whether the broker's data key is closed. Nil means
	// unlocked. Agents can never unlock it.
	Locked func() bool
	// Live issues and invalidates the one-time browser viewer URL of an
	// agent login attempt. Nil means the login tools are not offered.
	Live interface {
		IssueAgent(service, attemptID string, tokenID int64) (string, error)
		Invalidate(issuedURL string)
	}
	// Card is the daemon's compatible card helper state. Nil means the
	// login_with_card tool is not offered.
	Card CardLogin
}

// CardLogin is what the assistant card tool needs to know about the daemon's
// compatible local ID-card helper without touching the card itself.
type CardLogin interface {
	// Ready reports whether a usable stored PIN1 exists, with the fixed
	// reason when it does not.
	Ready() (bool, string)
	// Locked reports the durable card lock or a suspended signer.
	Locked() bool
	// Busy reports another card operation holds the shared host guard.
	Busy() bool
}

// Router serves the MCP endpoint. It never talks to a portal and never touches
// a session: everything goes through tara.Broker.
type Router struct {
	opt Options

	// platforms is the immutable validated index of the patient platform
	// claims declared by the services this router knows. It routes care
	// evidence to a plugin and never grants any authority by itself.
	platforms *tara.PlatformIndex

	// server and loginServer are the two immutable stateless MCP server
	// variants selected per authenticated request; mcpHTTP is the transport
	// that serves them. The login variant carries the login pair only when a
	// Live viewer issuer is configured; the base variant always carries only
	// the three base tools.
	server      *mcp.Server
	loginServer *mcp.Server
	mcpHTTP     http.Handler

	// loginLimitMu guards the per-service admission times of the login tool.
	// It is never held across broker, store or issuer calls.
	loginLimitMu  sync.Mutex
	loginAdmitted map[string][]time.Time

	// cardMu guards the last failed assistant card attempt per service. It
	// is never held across broker, store or helper calls.
	cardMu       sync.Mutex
	cardFailedAt map[string]time.Time

	// unauthenticated counts the requests refused for their bearer token. It
	// is a counter and not a log line, so that a stranger cannot fill the log.
	unauthenticated atomic.Int64

	// confirmations holds the one-time confirmation ids in memory only. Each
	// entry binds the public preview's private state to the token, tool,
	// normalized arguments, actor selection, active session and principal.
	confirmMu     sync.Mutex
	confirmations map[string]confirmationRecord
}

// New checks the options the router cannot work without and returns it. A
// missing option is refused here rather than on the first request, where it
// would read as a failure of the store or of the broker.
func New(opt Options) (*Router, error) {
	switch {
	case opt.Broker == nil:
		return nil, errors.New("router.New: no broker")
	case opt.Store == nil:
		return nil, errors.New("router.New: no store")
	case opt.Clock == nil:
		return nil, errors.New("router.New: no clock")
	case len(opt.Hosts) == 0:
		return nil, errors.New("router.New: no hosts; the endpoint answers no Host header")
	}

	platforms, err := buildPlatformIndex(opt.Services)
	if err != nil {
		return nil, err
	}

	r := &Router{
		opt:           opt,
		platforms:     platforms,
		loginAdmitted: make(map[string][]time.Time),
		cardFailedAt:  make(map[string]time.Time),
		confirmations: make(map[string]confirmationRecord),
	}
	r.server = r.newMCPServer(false)
	if r.opt.Live != nil {
		r.loginServer = r.newMCPServer(true)
	} else {
		r.loginServer = r.server
	}
	mcpHandler := mcp.NewStreamableHTTPHandler(
		r.serverForRequest,
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true},
	)
	r.mcpHTTP = r.auditHiddenLoginTools(mcpHandler)
	return r, nil
}

// auditHiddenLoginTools records one denied audit row for an authenticated
// tools/call naming a login tool that the selected server variant does not
// register. The call still reaches the MCP handler and is refused there, so
// the tools stay absent from discovery while their refusal is audited.
func (r *Router) auditHiddenLoginTools(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.Body == nil {
			next.ServeHTTP(w, req)
			return
		}
		body, readErr := io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(body))
		if readErr != nil {
			next.ServeHTTP(w, req)
			return
		}
		srv := r.serverForRequest(req)
		names := hiddenLoginToolsIn(body)
		hidden := make([]string, 0, len(names))
		for _, name := range names {
			switch name {
			case toolLogin, toolLoginStatus:
				if srv == r.server {
					hidden = append(hidden, name)
				}
			case toolLoginWithCard:
				if r.opt.Card == nil {
					hidden = append(hidden, name)
				}
			}
		}
		if len(hidden) == 0 {
			next.ServeHTTP(w, req)
			return
		}
		a, ok := req.Context().Value(agentKey{}).(agent)
		if !ok {
			next.ServeHTTP(w, req)
			return
		}
		for _, name := range hidden {
			if err := r.auditEvent(a, "denied", "", name, "", string(tara.CodeDenied)); err != nil {
				r.logError("router: cannot write the audit row of a hidden login tool call", err)
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		next.ServeHTTP(w, req)
	})
}

// hiddenLoginToolsIn returns the hidden login tool names a JSON-RPC request
// body calls, in order. Malformed or other requests yield nothing.
func hiddenLoginToolsIn(body []byte) []string {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil
	}
	messages := []json.RawMessage{trimmed}
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &messages); err != nil {
			return nil
		}
	}
	var names []string
	for _, raw := range messages {
		var rpc struct {
			Method string `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		if err := json.Unmarshal(raw, &rpc); err != nil {
			continue
		}
		if rpc.Method != "tools/call" {
			continue
		}
		if rpc.Params.Name == toolLogin || rpc.Params.Name == toolLoginStatus ||
			rpc.Params.Name == toolLoginWithCard {
			names = append(names, rpc.Params.Name)
		}
	}
	return names
}

// newMCPServer builds one immutable stateless MCP server with the tools this
// package registers on it: the three base tools, and withLogin adds the login
// pair only on the server selected for MayLogin tokens while Live is set.
func (r *Router) newMCPServer(withLogin bool) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "tara-broker", Version: "1"}, nil)
	r.registerToolsOn(s)
	if r.opt.Card != nil {
		r.registerLoginWithCardOn(s)
	}
	if withLogin {
		r.registerLoginToolsOn(s)
	}
	return s
}

// serverForRequest selects the immutable MCP server variant for one
// authenticated request: the login variant only for a freshly resolved
// MayLogin token while Live is configured, the base variant otherwise.
func (r *Router) serverForRequest(req *http.Request) *mcp.Server {
	if req != nil {
		if a, ok := req.Context().Value(agentKey{}).(agent); ok && a.mayLogin && r.opt.Live != nil {
			return r.loginServer
		}
	}
	return r.server
}

// agent is who a request comes from, resolved from its token.
type agent struct {
	tokenID  int64
	label    string
	hash     []byte
	grants   []store.Grant
	mayLogin bool
}
