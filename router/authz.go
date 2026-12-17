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
	if principalID == "" {
		return false
	}
	if actorID == "" {
		actorID = principalID
	}
	for _, g := range a.grants {
		if g.Service == service && g.PrincipalID == principalID && g.ActorID == actorID {
			return true
		}
	}
	return false
}

// mayWriteAs reports whether the agent may act as actorID with write access:
// at least one matching grant must independently carry it. actorID "" means
// the principal, so it needs a grant whose actor is the principal itself.
func (a agent) mayWriteAs(service, principalID, actorID string) bool {
	if principalID == "" {
		return false
	}
	if actorID == "" {
		actorID = principalID
	}
	for _, g := range a.grants {
		if g.Service != service || g.PrincipalID != principalID || g.ActorID != actorID {
			continue
		}
		if g.Write {
			return true
		}
	}
	return false
}

// mayCall reports whether the agent may call tool as actorID under principalID.
// Every exact grant for this service, principal and actor is considered on its
// own: a tool is permitted when at least one matching grant permits it, so a
// broad read grant and a narrow write grant combine to allow the read and that
// one named write, never a broad write. A grant without a tool list allows
// every read tool and a write tool only when it carries write access. A
// limited grant allows only the named tools, and a write tool only when its
// entry carries write access.
func (a agent) mayCall(serviceName, principalID, actorID string, tool service.Tool) bool {
	if principalID == "" {
		return false
	}
	if actorID == "" {
		actorID = principalID
	}
	for _, g := range a.grants {
		if g.Service != serviceName || g.PrincipalID != principalID || g.ActorID != actorID {
			continue
		}
		if grantAllowsTool(g, tool) {
			return true
		}
	}
	return false
}

// grantAllowsTool reports whether one grant independently permits tool.
func grantAllowsTool(g store.Grant, tool service.Tool) bool {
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

// grantReadsTool reports whether one grant would let the agent read a tool of
// this name, ignoring any write permission.
func grantReadsTool(g store.Grant, name string) bool {
	if g.Tools == nil {
		return true
	}
	for _, entry := range g.Tools {
		if entry.Name == name {
			return true
		}
	}
	return false
}

// toolDenial explains a mayCall refusal: a tool missing from a limited list,
// or a write refused for lack of write access. It is called only after mayCall
// returned false, so it checks every matching grant to see whether the refusal
// is only the write permission.
func toolDenial(a agent, serviceName, principalID, actorID string, tool service.Tool) string {
	if principalID == "" {
		return "this token may not use this tool"
	}
	if actorID == "" {
		actorID = principalID
	}
	matched := false
	readable := false
	for _, g := range a.grants {
		if g.Service != serviceName || g.PrincipalID != principalID || g.ActorID != actorID {
			continue
		}
		matched = true
		if grantReadsTool(g, tool.Name) {
			readable = true
		}
	}
	if !matched {
		return "this token may not use this tool"
	}
	if readable {
		return "this token may only read here"
	}
	return "this token may not use this tool"
}

// anyGrantMayCall reports whether at least one identity the token is granted
// under this principal may call tool. It walks only the exact effective grants
// the agent carries; a dormant selector is not among them and cannot grant a
// service-wide permission.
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
