package router

import (
	"reflect"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The identities and services the authorisation tables use. The ids are
// fixtures, not real personal codes, and the grants name the principal they
// were made for and the actor the token may act as.
const (
	authzService      = "health"
	authzOtherService = "emta"

	authzPrincipal    = "actor-mari"
	authzOldPrincipal = "actor-mari-old"
	authzChildA       = "actor-jaan"
	authzChildB       = "actor-peeter"
)

// grant is one stored grant, for the tables below.
func grant(service, principalID, actorID string) store.Grant {
	return store.Grant{Service: service, PrincipalID: principalID, ActorID: actorID}
}

// writeGrant is one stored grant with write access, for the tables below.
func writeGrant(service, principalID, actorID string) store.Grant {
	g := grant(service, principalID, actorID)
	g.Write = true
	return g
}

// agentWithGrants is an agent carrying exactly the grants given. Nothing but
// the grants matters to the authorisation rules.
func agentWithGrants(grants ...store.Grant) agent {
	return agent{tokenID: 1, label: "laptop", hash: []byte{0x01}, grants: grants}
}

// grantedPrincipal is the single grant a token for the principal only carries:
// a grant for the principal itself.
func grantedPrincipal() []store.Grant {
	return []store.Grant{grant(authzService, authzPrincipal, authzPrincipal)}
}

// grantedChildA is a token that may act as one child under the principal and
// as nobody else.
func grantedChildA() []store.Grant {
	return []store.Grant{grant(authzService, authzPrincipal, authzChildA)}
}

// grantedBoth is a token for the principal and the first child.
func grantedBoth() []store.Grant {
	return []store.Grant{
		grant(authzService, authzPrincipal, authzChildA),
		grant(authzService, authzPrincipal, authzPrincipal),
	}
}

// grantedOldPrincipal is a token made for the principal before it changed: the
// grants name a principal id that the service no longer resolves to.
func grantedOldPrincipal() []store.Grant {
	return []store.Grant{grant(authzService, authzOldPrincipal, authzChildA)}
}

// TestMayUse: mayUse is true exactly when at least one grant of the agent
// belongs to this service under the service's current principal. A grant for
// one child is enough (it is the child that is granted, not the principal),
// while a grant under another principal or for another service is not, and an
// empty principal matches nothing at all.
func TestMayUse(t *testing.T) {
	cases := []struct {
		name        string
		grants      []store.Grant
		service     string
		principalID string
		want        bool
	}{
		{
			name:        "no grants",
			grants:      nil,
			service:     authzService,
			principalID: authzPrincipal,
			want:        false,
		},
		{
			name:        "grant for the principal only, the principal asks",
			grants:      grantedPrincipal(),
			service:     authzService,
			principalID: authzPrincipal,
			want:        true,
		},
		{
			name:        "grant for the principal only, another principal asks",
			grants:      grantedPrincipal(),
			service:     authzService,
			principalID: authzChildA,
			want:        false,
		},
		{
			name:        "grant for one child only still lets the agent use the service",
			grants:      grantedChildA(),
			service:     authzService,
			principalID: authzPrincipal,
			want:        true,
		},
		{
			name:        "grant for another service",
			grants:      []store.Grant{grant(authzOtherService, authzPrincipal, authzPrincipal)},
			service:     authzService,
			principalID: authzPrincipal,
			want:        false,
		},
		{
			name:        "grants under an old principal do not match the new one",
			grants:      grantedOldPrincipal(),
			service:     authzService,
			principalID: authzPrincipal,
			want:        false,
		},
		{
			name:        "grants under an old principal still match that principal",
			grants:      grantedOldPrincipal(),
			service:     authzService,
			principalID: authzOldPrincipal,
			want:        true,
		},
		{
			name:        "empty principal matches nothing",
			grants:      append(grantedBoth(), grantedOldPrincipal()...),
			service:     authzService,
			principalID: "",
			want:        false,
		},
		{
			name:        "a grant with an empty principal matches an empty principal",
			grants:      []store.Grant{grant(authzService, "", authzChildA)},
			service:     authzService,
			principalID: "",
			want:        false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := agentWithGrants(c.grants...).mayUse(c.service, c.principalID)
			if got != c.want {
				t.Errorf("mayUse(%q, %q) = %v, want %v", c.service, c.principalID, got, c.want)
			}
		})
	}
}

// TestMayActAs: mayActAs is true only for an actor the agent has a grant for,
// under the service's current principal. The empty actor id means the
// principal itself, so it needs a grant whose actor is the principal: a grant
// for a child alone does not let the token act as the principal.
func TestMayActAs(t *testing.T) {
	cases := []struct {
		name        string
		grants      []store.Grant
		service     string
		principalID string
		actorID     string
		want        bool
	}{
		{
			name:        "no grants, the principal",
			grants:      nil,
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     "",
			want:        false,
		},
		{
			name:        "no grants, a child",
			grants:      nil,
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     authzChildA,
			want:        false,
		},
		{
			name:        "principal granted, empty actor id means the principal",
			grants:      grantedPrincipal(),
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     "",
			want:        true,
		},
		{
			name:        "principal granted, the principal named explicitly",
			grants:      grantedPrincipal(),
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     authzPrincipal,
			want:        true,
		},
		{
			name:        "principal granted, a child asked for",
			grants:      grantedPrincipal(),
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     authzChildA,
			want:        false,
		},
		{
			name:        "one child granted, that child",
			grants:      grantedChildA(),
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     authzChildA,
			want:        true,
		},
		{
			name:        "one child granted, the principal",
			grants:      grantedChildA(),
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     "",
			want:        false,
		},
		{
			name:        "one child granted, the principal named explicitly",
			grants:      grantedChildA(),
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     authzPrincipal,
			want:        false,
		},
		{
			name:        "one child granted, the other child",
			grants:      grantedChildA(),
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     authzChildB,
			want:        false,
		},
		{
			name:        "both granted, the second child",
			grants:      grantedBoth(),
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     authzChildB,
			want:        false,
		},
		{
			name:        "grant for another service",
			grants:      []store.Grant{grant(authzOtherService, authzPrincipal, authzChildA)},
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     authzChildA,
			want:        false,
		},
		{
			name:        "grants under an old principal, that actor under the new principal",
			grants:      grantedOldPrincipal(),
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     authzChildA,
			want:        false,
		},
		{
			name:        "grants under an old principal, the old principal itself",
			grants:      grantedOldPrincipal(),
			service:     authzService,
			principalID: authzOldPrincipal,
			actorID:     authzChildA,
			want:        true,
		},
		{
			name:        "empty principal matches nothing",
			grants:      grantedBoth(),
			service:     authzService,
			principalID: "",
			actorID:     "",
			want:        false,
		},
		{
			name:        "a grant with an empty principal matches an empty principal",
			grants:      []store.Grant{grant(authzService, "", "")},
			service:     authzService,
			principalID: "",
			actorID:     "",
			want:        false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := agentWithGrants(c.grants...).mayActAs(c.service, c.principalID, c.actorID)
			if got != c.want {
				t.Errorf("mayActAs(%q, %q, %q) = %v, want %v",
					c.service, c.principalID, c.actorID, got, c.want)
			}
		})
	}
}

// TestMayWriteAs: mayWriteAs is true only for an actor the agent has a grant
// with write access for, under the service's current principal. The empty
// actor id means the principal itself.
func TestMayWriteAs(t *testing.T) {
	cases := []struct {
		name        string
		grants      []store.Grant
		service     string
		principalID string
		actorID     string
		want        bool
	}{
		{
			name:        "no grants, the principal",
			grants:      nil,
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     "",
			want:        false,
		},
		{
			name:        "read grant for the principal, empty actor id means the principal",
			grants:      grantedPrincipal(),
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     "",
			want:        false,
		},
		{
			name:        "write grant for the principal, empty actor id means the principal",
			grants:      []store.Grant{writeGrant(authzService, authzPrincipal, authzPrincipal)},
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     "",
			want:        true,
		},
		{
			name:        "write grant for the principal, the principal named explicitly",
			grants:      []store.Grant{writeGrant(authzService, authzPrincipal, authzPrincipal)},
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     authzPrincipal,
			want:        true,
		},
		{
			name:        "write grant for the principal, a child asked for",
			grants:      []store.Grant{writeGrant(authzService, authzPrincipal, authzPrincipal)},
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     authzChildA,
			want:        false,
		},
		{
			name:        "write grant for one child, that child",
			grants:      []store.Grant{writeGrant(authzService, authzPrincipal, authzChildA)},
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     authzChildA,
			want:        true,
		},
		{
			name:        "write grant for one child, the other child",
			grants:      []store.Grant{writeGrant(authzService, authzPrincipal, authzChildA)},
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     authzChildB,
			want:        false,
		},
		{
			name:        "write grant for one child, the principal",
			grants:      []store.Grant{writeGrant(authzService, authzPrincipal, authzChildA)},
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     "",
			want:        false,
		},
		{
			name:        "write grant for another service",
			grants:      []store.Grant{writeGrant(authzOtherService, authzPrincipal, authzPrincipal)},
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     authzPrincipal,
			want:        false,
		},
		{
			name:        "write grant under an old principal",
			grants:      []store.Grant{writeGrant(authzService, authzOldPrincipal, authzChildA)},
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     authzChildA,
			want:        false,
		},
		{
			name:        "empty principal matches nothing",
			grants:      []store.Grant{writeGrant(authzService, authzPrincipal, authzPrincipal)},
			service:     authzService,
			principalID: "",
			actorID:     "",
			want:        false,
		},
		{
			name:        "a write grant with an empty principal matches an empty principal",
			grants:      []store.Grant{writeGrant(authzService, "", "")},
			service:     authzService,
			principalID: "",
			actorID:     "",
			want:        false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := agentWithGrants(c.grants...).mayWriteAs(c.service, c.principalID, c.actorID)
			if got != c.want {
				t.Errorf("mayWriteAs(%q, %q, %q) = %v, want %v",
					c.service, c.principalID, c.actorID, got, c.want)
			}
		})
	}
}

// knownActors is the list of identities a portal reports for the principal's
// family, in the order the portal gave them, with their own relation words and
// switchable verdicts. visibleActors must never rewrite those fields.
//
// The last entry is a representative the portal listed without an id. No grant
// can name an empty actor id (the empty id that mayActAs accepts means "the
// principal"), so that entry is never granted and must never be visible.
func knownActors() []tara.KnownActor {
	return []tara.KnownActor{
		{
			Actor:      tara.Actor{ID: authzPrincipal, Name: "Mari", Kind: "person", Relation: "SELF"},
			Switchable: tara.SwitchYes,
		},
		{
			Actor:      tara.Actor{ID: authzChildA, Name: "Jaan", Kind: "person", Relation: "CHILD1"},
			Switchable: tara.SwitchUnknown,
		},
		{
			Actor:      tara.Actor{ID: authzChildB, Name: "Peeter", Kind: "person", Relation: "CHILD2"},
			Switchable: tara.SwitchYes,
		},
		{
			Actor:      tara.Actor{ID: "", Name: "Mari", Kind: "person", Relation: "REPRESENTATIVE"},
			Switchable: tara.SwitchUnknown,
		},
	}
}

// actorIDs lists the ids of the actors, so that a failure names the identities
// without printing whole structs.
func actorIDs(actors []tara.KnownActor) []string {
	ids := make([]string, len(actors))
	for i, a := range actors {
		ids[i] = a.ID
	}
	return ids
}

// TestNilListBehavesAsBefore: a grant with a nil tool list allows every read
// tool, and a write tool exactly when the grant carries write access.
func TestNilListBehavesAsBefore(t *testing.T) {
	readTool := service.Tool{Name: "read"}
	writeTool := service.Tool{Name: "write", Write: true}
	cases := []struct {
		name        string
		grants      []store.Grant
		service     string
		principalID string
		actorID     string
		tool        service.Tool
		want        bool
	}{
		{
			name:        "read tool with a read grant",
			grants:      grantedPrincipal(),
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     "",
			tool:        readTool,
			want:        true,
		},
		{
			name:        "write tool with a read grant",
			grants:      grantedPrincipal(),
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     "",
			tool:        writeTool,
			want:        false,
		},
		{
			name:        "write tool with a write grant",
			grants:      []store.Grant{writeGrant(authzService, authzPrincipal, authzPrincipal)},
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     "",
			tool:        writeTool,
			want:        true,
		},
		{
			name:        "read tool with a write grant",
			grants:      []store.Grant{writeGrant(authzService, authzPrincipal, authzPrincipal)},
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     "",
			tool:        readTool,
			want:        true,
		},
		{
			name:        "write tool as a granted child",
			grants:      []store.Grant{writeGrant(authzService, authzPrincipal, authzChildA)},
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     authzChildA,
			tool:        writeTool,
			want:        true,
		},
		{
			name:        "another service",
			grants:      []store.Grant{writeGrant(authzOtherService, authzPrincipal, authzPrincipal)},
			service:     authzService,
			principalID: authzPrincipal,
			actorID:     "",
			tool:        readTool,
			want:        false,
		},
		{
			name:        "empty principal",
			grants:      []store.Grant{writeGrant(authzService, authzPrincipal, authzPrincipal)},
			service:     authzService,
			principalID: "",
			actorID:     "",
			tool:        readTool,
			want:        false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := agentWithGrants(c.grants...).mayCall(c.service, c.principalID, c.actorID, c.tool)
			if got != c.want {
				t.Errorf("mayCall(%q, %q, %q, tool %q write=%v) = %v, want %v",
					c.service, c.principalID, c.actorID, c.tool.Name, c.tool.Write, got, c.want)
			}
		})
	}
}

// TestVisibleActors: visibleActors keeps exactly the identities the agent holds
// a grant for, under the service's current principal, and keeps the portal's
// order and each actor's own fields.
func TestVisibleActors(t *testing.T) {
	all := knownActors()

	cases := []struct {
		name        string
		grants      []store.Grant
		service     string
		principalID string
		want        []string // the ids the answer must hold, in order
	}{
		{
			name:        "no grants sees nobody",
			grants:      nil,
			service:     authzService,
			principalID: authzPrincipal,
			want:        nil,
		},
		{
			name:        "grant for the principal only sees the principal",
			grants:      grantedPrincipal(),
			service:     authzService,
			principalID: authzPrincipal,
			want:        []string{authzPrincipal},
		},
		{
			name:        "grant for one child only sees that child",
			grants:      grantedChildA(),
			service:     authzService,
			principalID: authzPrincipal,
			want:        []string{authzChildA},
		},
		{
			name:        "grants for the principal and one child keep the portal's order",
			grants:      grantedBoth(),
			service:     authzService,
			principalID: authzPrincipal,
			want:        []string{authzPrincipal, authzChildA},
		},
		{
			name: "all three granted keeps the portal's order",
			grants: []store.Grant{
				grant(authzService, authzPrincipal, authzChildB),
				grant(authzService, authzPrincipal, authzPrincipal),
				grant(authzService, authzPrincipal, authzChildA),
			},
			service:     authzService,
			principalID: authzPrincipal,
			want:        []string{authzPrincipal, authzChildA, authzChildB},
		},
		{
			name: "the order is the portal's, not the grants'",
			grants: []store.Grant{
				grant(authzService, authzPrincipal, authzChildB),
				grant(authzService, authzPrincipal, authzChildA),
			},
			service:     authzService,
			principalID: authzPrincipal,
			want:        []string{authzChildA, authzChildB},
		},
		{
			name:        "grant for another service sees nobody",
			grants:      []store.Grant{grant(authzOtherService, authzPrincipal, authzPrincipal)},
			service:     authzService,
			principalID: authzPrincipal,
			want:        nil,
		},
		{
			name:        "grants under an old principal see nobody",
			grants:      grantedOldPrincipal(),
			service:     authzService,
			principalID: authzPrincipal,
			want:        nil,
		},
		{
			name:        "empty principal sees nobody",
			grants:      grantedBoth(),
			service:     authzService,
			principalID: "",
			want:        nil,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := agentWithGrants(c.grants...).visibleActors(c.service, c.principalID, all)
			gotIDs := actorIDs(got)
			if len(got) != len(c.want) || (len(c.want) > 0 && !reflect.DeepEqual(gotIDs, c.want)) {
				t.Fatalf("visibleActors ids = %v, want %v", gotIDs, c.want)
			}
			// The actors must be the portal's own rows, unchanged.
			for _, a := range got {
				want, ok := findActor(all, a.ID)
				if !ok {
					t.Fatalf("visibleActors invented actor %q", a.ID)
				}
				if a != want {
					t.Errorf("visibleActors rewrote actor %q", a.ID)
				}
			}
		})
	}
}

// findActor looks an identity up in the portal's list.
func findActor(all []tara.KnownActor, id string) (tara.KnownActor, bool) {
	for _, a := range all {
		if a.ID == id {
			return a, true
		}
	}
	return tara.KnownActor{}, false
}

// TestVisibleActorsEmptyInput: an empty portal list stays empty whatever the
// grants say, and a nil list is not turned into something else.
func TestVisibleActorsEmptyInput(t *testing.T) {
	for _, all := range [][]tara.KnownActor{nil, {}} {
		got := agentWithGrants(grantedBoth()...).visibleActors(authzService, authzPrincipal, all)
		if len(got) != 0 {
			t.Errorf("visibleActors of an empty list returned %v, want nothing", actorIDs(got))
		}
	}
}
