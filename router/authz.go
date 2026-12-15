package router

import "github.com/EmpiresHQ/tara-broker/tara"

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

// hasGrant reports whether the agent has a matching grant, optionally one that
// carries write access.
func (a agent) hasGrant(service, principalID, actorID string, needWrite bool) bool {
	if principalID == "" {
		return false
	}
	if actorID == "" {
		actorID = principalID
	}
	for _, g := range a.grants {
		if g.Service == service && g.PrincipalID == principalID && g.ActorID == actorID && (!needWrite || g.Write) {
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
