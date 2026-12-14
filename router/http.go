package router

import (
	"context"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/tara"
)

// agentKey is the type of the request context key under which the HTTP layer
// hands the resolved agent to the MCP handler. The type is private and empty,
// so no package outside this one can write or read the value.
type agentKey struct{}

// Handler serves the MCP endpoint, ready to be mounted at "/mcp". The layers
// are added innermost first, so that the request meets them in this order:
// Host, Origin, method, bearer token, MCP.
func (r *Router) Handler() http.Handler {
	var h http.Handler = r.mcpHTTP
	h = r.withBearer(h)
	h = r.withMethod(h)
	h = r.withOrigin(h)
	h = r.withHost(h)
	return h
}

// withHost answers only to the Host headers this endpoint was configured with.
// The comparison ignores case, which is all a host name allows: the port is
// part of the comparison, because another port is another origin.
func (r *Router) withHost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !r.knowsHost(req.Host) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, req)
	})
}

// knowsHost reports whether host is one of the configured Host headers.
func (r *Router) knowsHost(host string) bool {
	if host == "" {
		return false
	}
	for _, allowed := range r.opt.Hosts {
		if strings.EqualFold(allowed, host) {
			return true
		}
	}
	return false
}

// withOrigin refuses a request that names an Origin other than this endpoint's
// own. A browser sends the Origin and cannot forge it; a client that sends none
// is not a browser and is judged by its token alone.
func (r *Router) withOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		origins := req.Header.Values("Origin")
		if len(origins) > 1 || (len(origins) == 1 && origins[0] != "http://"+req.Host) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, req)
	})
}

// withMethod accepts POST only: the MCP endpoint reads a request body and
// keeps no session of its own, so there is nothing a GET could return.
func (r *Router) withMethod(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		next.ServeHTTP(w, req)
	})
}

// withBearer authenticates the request and puts the agent into its context,
// where agentFrom reads it. A request that cannot name exactly one live token
// is refused here: the MCP handler never sees it, and nothing about it reaches
// the store.
func (r *Router) withBearer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		token, ok := singleBearer(req.Header)
		if !ok {
			r.refuseUnauthenticated(w)
			return
		}
		a, ok, err := r.resolve(token)
		switch {
		case err != nil:
			// The token may well be fine; the store is not. Saying so keeps a
			// broken database from looking like a bad token to every agent.
			r.logError("router: cannot read the token", err)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case !ok:
			r.refuseUnauthenticated(w)
			return
		}
		next.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), agentKey{}, a)))
	})
}

// refuseUnauthenticated turns a request away without telling its sender
// anything: no body, the scheme's challenge, and one more for the counter.
func (r *Router) refuseUnauthenticated(w http.ResponseWriter) {
	r.unauthenticated.Add(1)
	w.Header().Set("WWW-Authenticate", "Bearer")
	w.WriteHeader(http.StatusUnauthorized)
}

// singleBearer reads the one token a request may name. Exactly one
// Authorization header must be present: a second one is refused even when the
// first carries a live token, so that neither a proxy nor a page can add a
// token of its own to a request that already has one.
func singleBearer(h http.Header) (string, bool) {
	values := h.Values("Authorization")
	if len(values) != 1 {
		return "", false
	}
	return bearerToken(values[0])
}

// bearerToken reads the token out of an Authorization header value. The scheme
// is case-insensitive and must be Bearer.
func bearerToken(header string) (string, bool) {
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return "", false
	}
	return token, true
}

// agentFrom returns the agent of the request a tool call belongs to. The HTTP
// layer puts it into the context; a call that arrives without one carries its
// token in the request's headers, and is resolved from there. A token that
// cannot be confirmed there - missing, repeated, malformed, revoked, unknown,
// or unreadable because the store failed - leaves the caller unauthenticated:
// a tool call has no other way to say who it comes from.
func (r *Router) agentFrom(ctx context.Context, req *mcp.CallToolRequest) (agent, error) {
	if a, ok := ctx.Value(agentKey{}).(agent); ok {
		return a, nil
	}
	if req != nil && req.Extra != nil {
		if token, ok := singleBearer(req.Extra.Header); ok {
			a, ok, err := r.resolve(token)
			switch {
			case err != nil:
				// The answer is the one a bad token gets, but the log has to show
				// the difference: this one is the store's fault.
				r.logError("router: cannot check the token", err)
			case ok:
				return a, nil
			}
		}
	}
	return agent{}, tara.Errf(tara.CodeDenied, "unauthenticated")
}

// logError writes one line about a failure of the router itself. The message
// is ours; the error is never a portal body, a cookie or a token.
func (r *Router) logError(msg string, err error) {
	if r.opt.Logger == nil {
		return
	}
	r.opt.Logger.Error(msg, "error", err)
}
