package router

import (
	"errors"
	"strings"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The shape of an agent token, from contracts section 10: "tb_" and 32 random
// bytes in base64url, 46 characters in all.
const (
	agentTokenPrefix = "tb_"
	agentTokenLen    = 46
)

// resolve finds the agent for a bearer token. Unknown or revoked: ok is false.
func (r *Router) resolve(token string) (a agent, ok bool, err error) {
	// A string that cannot be a token never reaches the database: the shape is
	// checked first, so that a stranger's request costs no query.
	if !validTokenShape(token) {
		return agent{}, false, nil
	}
	return r.agentByHash(tara.HashAgentToken(token))
}

// reload reads the agent's token and grants again by hash. A revoked or
// deleted token: ok is false.
func (r *Router) reload(a agent) (fresh agent, ok bool, err error) {
	return r.agentByHash(a.hash)
}

// validTokenShape reports whether token could be an agent token at all.
func validTokenShape(token string) bool {
	return len(token) == agentTokenLen && strings.HasPrefix(token, agentTokenPrefix)
}

// agentByHash reads the token with this hash, which the store returns only
// while it is not revoked, and its grants.
func (r *Router) agentByHash(hash []byte) (agent, bool, error) {
	tok, err := r.opt.Store.FindToken(hash)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return agent{}, false, nil
		}
		return agent{}, false, err
	}
	grants, err := r.opt.Store.GrantsOf(tok.ID)
	if err != nil {
		return agent{}, false, err
	}
	return agent{tokenID: tok.ID, label: tok.Label, hash: hash, grants: grants}, true, nil
}
