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
// while it is not revoked, and its effective grants. Effective grants carry
// only exact local triples the token may use right now: selector rules that are
// dormant or unconfirmed are absent, and an expansion is recomputed on every
// resolution and reload.
func (r *Router) agentByHash(hash []byte) (agent, bool, error) {
	return agentByHashWith(hash, r.opt.Store.FindToken, r.opt.Store.EffectiveGrants)
}

// agentByHashWith is agentByHash over the two store lookups. Keeping the
// lookups injectable lets a test interleave a revocation between them.
func agentByHashWith(hash []byte,
	findToken func([]byte) (store.Token, error),
	effectiveGrants func(int64) ([]store.Grant, error),
) (agent, bool, error) {
	tok, err := findToken(hash)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return agent{}, false, nil
		}
		return agent{}, false, err
	}
	grants, err := effectiveGrants(tok.ID)
	if err != nil {
		return agent{}, false, err
	}
	// The token read and the grants read are separate store transactions. A
	// revocation, or a roster change for a revoked token, between them must not
	// let the caller keep the grants that were just expanded: read the token
	// again and reject it unless the same live token is still there.
	current, err := findToken(hash)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return agent{}, false, nil
		}
		return agent{}, false, err
	}
	if current.ID != tok.ID {
		return agent{}, false, nil
	}
	return agent{
		tokenID: tok.ID, label: tok.Label, hash: hash,
		grants: grants, mayLogin: current.MayLogin,
	}, true, nil
}
