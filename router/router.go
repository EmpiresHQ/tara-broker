// Package router is the MCP transport, the meta-tools, agent tokens and
// grants, and the audit log.
package router

import (
	"errors"
	"log/slog"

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
}

// Router serves the MCP endpoint. It never talks to a portal and never touches
// a session: everything goes through tara.Broker.
type Router struct {
	opt Options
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
	return &Router{opt: opt}, nil
}

// agent is who a request comes from, resolved from its token.
type agent struct {
	tokenID int64
	label   string
	hash    []byte
	grants  []store.Grant
}
