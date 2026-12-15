package router

import (
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// mayUse reports whether the agent has at least one grant for the service under
// this principal. A grant names the principal it was made for: a grant for one
// child is enough to use the service, but only while that principal is the one
// the session resolves to. An empty principal (never logged in) matches
// nothing.
func (a agent) mayUse(service, principalID string) bool {
	if principalID == "" {
		return false
	}
	for _, g := range a.grants {
		if g.Service == service && g.PrincipalID == principalID {
			return true
		}
	}
	return false
}

// mayActAs reports whether the agent may act as actorID. actorID "" means the
// principal, so it needs a grant whose actor is the principal itself.
func (a agent) mayActAs(service, principalID, actorID string) bool {
	return a.hasGrant(service, principalID, actorID, false)
}

// mayWriteAs reports whether the agent may act as actorID with write access.
// actorID "" means the principal, so it needs a grant whose actor is the
// principal itself.
func (a agent) mayWriteAs(service, principalID, actorID string) bool {
	return a.hasGrant(service, principalID, actorID, true)
}

// mayCall reports whether the agent may call tool as actorID under principalID.
// A grant without a tool list allows every read tool and a write tool only
// when it carries write access. A limited grant allows only the named tools,
// and a write tool only when its entry carries write access.
func (a agent) mayCall(serviceName, principalID, actorID string, tool service.Tool) bool {
	g, ok := matchingGrant(a, serviceName, principalID, actorID)
	if !ok {
		return false
	}
	if g.Tools == nil {
		if tool.Write {
			return g.Write
		}
		return true
	}
	for _, entry := range g.Tools {
		if entry.Name != tool.Name {
			continue
		}
		if tool.Write {
			return entry.Write
		}
		return true
	}
	return false
}

// matchingGrant finds the grant for this service, principal and actor. actorID
// "" means the principal, as it does for mayActAs. An empty principal matches
// nothing.
func matchingGrant(a agent, serviceName, principalID, actorID string) (store.Grant, bool) {
	if principalID == "" {
		return store.Grant{}, false
	}
	if actorID == "" {
		actorID = principalID
	}
	for _, g := range a.grants {
		if g.Service == serviceName && g.PrincipalID == principalID && g.ActorID == actorID {
			return g, true
		}
	}
	return store.Grant{}, false
}

// toolDenial explains a mayCall refusal: a tool missing from a limited list,
// or a write refused for lack of write access. It is called only after mayCall
// returned false.
func toolDenial(a agent, serviceName, principalID, actorID string, tool service.Tool) string {
	g, ok := matchingGrant(a, serviceName, principalID, actorID)
	if !ok {
		return "this token may not use this tool"
	}
	if g.Tools == nil {
		return "this token may only read here"
	}
	for _, entry := range g.Tools {
		if entry.Name == tool.Name {
			return "this token may only read here"
		}
	}
	return "this token may not use this tool"
}

// anyGrantMayCall reports whether at least one identity the token is granted
// under this principal may call tool.
func anyGrantMayCall(a agent, serviceName, principalID string, tool service.Tool) bool {
	if principalID == "" {
		return false
	}
	for _, g := range a.grants {
		if g.Service != serviceName || g.PrincipalID != principalID {
			continue
		}
		if a.mayCall(serviceName, principalID, g.ActorID, tool) {
			return true
		}
	}
	return false
}

// hasGrant reports whether the agent has a matching grant, optionally one that
// carries write access.
func (a agent) hasGrant(service, principalID, actorID string, needWrite bool) bool {
	g, ok := matchingGrant(a, service, principalID, actorID)
	return ok && (!needWrite || g.Write)
}

// visibleActors filters all down to the ones the agent is granted, keeping the
// portal's order and each actor's own fields. An actor without an id is never
// granted: the empty actor id means "the principal" to mayActAs, a reading that
// only the caller's own argument may use, so such a row is skipped here.
func (a agent) visibleActors(service, principalID string, all []tara.KnownActor) []tara.KnownActor {
	if !a.mayUse(service, principalID) {
		return nil
	}
	var visible []tara.KnownActor
	for _, actor := range all {
		if actor.ID != "" && a.mayActAs(service, principalID, actor.ID) {
			visible = append(visible, actor)
		}
	}
	return visible
}
