// Package router is the MCP transport, the meta-tools, agent tokens and
// grants, and the audit log.
package router

import (
	"errors"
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
	// Live issues and invalidates the one-time browser viewer URL of an
	// agent login attempt. Nil means the login tools are not offered.
	Live interface {
		IssueAgent(service, attemptID string, tokenID int64) (string, error)
		Invalidate(issuedURL string)
	}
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
	// that serves them. T3f stages the login handler internally and leaves
	// discovery of the login tools off until T3g, so both variants currently
	// carry only the three base tools.
	server      *mcp.Server
	loginServer *mcp.Server
	mcpHTTP     http.Handler

	// loginLimitMu guards the per-service admission times of the login tool.
	// It is never held across broker, store or issuer calls.
	loginLimitMu  sync.Mutex
	loginAdmitted map[string][]time.Time

	// unauthenticated counts the requests refused for their bearer token. It
	// is a counter and not a log line, so that a stranger cannot fill the log.
	unauthenticated atomic.Int64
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

	r := &Router{opt: opt, platforms: platforms, loginAdmitted: make(map[string][]time.Time)}
	r.server = r.newMCPServer()
	r.loginServer = r.newMCPServer()
	r.mcpHTTP = mcp.NewStreamableHTTPHandler(
		r.serverForRequest,
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true},
	)
	return r, nil
}

// newMCPServer builds one immutable stateless MCP server with the tools this
// package registers on it.
func (r *Router) newMCPServer() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "tara-broker", Version: "1"}, nil)
	r.registerToolsOn(s)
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
