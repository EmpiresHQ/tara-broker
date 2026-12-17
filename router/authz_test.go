package router

import (
	"context"
	"encoding/json"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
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

// The selector-rule fixtures use synthetic, valid-shaped Estonian person codes.
// They are compared but never printed by a failure message.
const (
	ruleOwnerCode = "60001019906"
	ruleChildCode = "51203011234"
)

// expectIdentityMatch compares two identity keys without printing either.
func expectIdentityMatch(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s does not match the expected identity", what)
	}
}

// expectResolvedGrant checks one exact grant the router resolved from effective
// grants. Failure messages name fields only and never print identity values.
func expectResolvedGrant(t *testing.T, what string, g store.Grant, actorID string, write bool, tools []store.ToolAccess) {
	t.Helper()
	if g.Service != testProviderName {
		t.Errorf("%s: service does not match the expected service", what)
	}
	expectIdentityMatch(t, what+" principal", g.PrincipalID, ruleOwnerCode)
	expectIdentityMatch(t, what+" actor", g.ActorID, actorID)
	if g.Write != write {
		t.Errorf("%s: Write = %v, want %v", what, g.Write, write)
	}
	if g.Selector != "" || g.PersonID != 0 || g.OwnerID != 0 {
		t.Errorf("%s: unexpanded selector configuration leaked into agent data", what)
	}
	if tools == nil {
		if g.Tools != nil {
			t.Errorf("%s: Tools has %d entries, want the nil all-tools list", what, len(g.Tools))
		}
		return
	}
	if len(g.Tools) != len(tools) {
		t.Fatalf("%s: Tools has %d entries, want %d", what, len(g.Tools), len(tools))
	}
	for i, want := range tools {
		if g.Tools[i] != want {
			t.Errorf("%s: Tools[%d] = {%q, %v}, want {%q, %v}", what, i,
				g.Tools[i].Name, g.Tools[i].Write, want.Name, want.Write)
		}
	}
}

// ruleBroker is the fake broker whose connected principal and actor list match
// the verified login and roster the selector-rule fixtures seed in the store.
func ruleBroker() *taratest.FakeBroker {
	return taratest.NewFakeBroker(taratest.FakeService{
		Name:      testProviderName,
		Title:     "Terviseportaal",
		State:     tara.StateConnected,
		Principal: &tara.Actor{ID: ruleOwnerCode, Name: "Mari", Kind: "person", Relation: "SELF"},
		Actors: []tara.KnownActor{
			{Actor: tara.Actor{ID: ruleOwnerCode, Name: "Mari", Kind: "person", Relation: "SELF"}, Switchable: tara.SwitchYes},
			{Actor: tara.Actor{ID: ruleChildCode, Name: "Jaan", Kind: "person", Relation: "CHILD1"}, Switchable: tara.SwitchYes},
		},
	})
}

// seedRuleLogin enables the test service and stores one verified owner login,
// which merges the owner identity and confirms the owner scope. It returns the
// owner's registry reference.
func seedRuleLogin(t *testing.T, s *store.Store) int64 {
	t.Helper()
	if err := s.SetServiceEnabled(testProviderName, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	at := tokenTestNow.Unix()
	err := s.SaveLogin(store.Principal{ID: ruleOwnerCode, Name: "Mari"}, store.Session{
		Service:     testProviderName,
		UserAgent:   "router-test",
		ExpiresAt:   at + 3600,
		RefreshedAt: at,
		CreatedAt:   at,
		LoginPerson: true,
	})
	if err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}
	return rulePersonID(t, s, ruleOwnerCode)
}

// ruleOwnerRow is the cached roster row of the owner alone.
func ruleOwnerRow() store.ActorRow {
	return store.ActorRow{
		ID: ruleOwnerCode, Name: "Mari", Kind: "person", Relation: "SELF",
		Switchable: "yes", CheckedAt: tokenTestNow.Unix(),
	}
}

// ruleActorRows is the accepted roster of the owner and one represented child.
func ruleActorRows() []store.ActorRow {
	child := store.ActorRow{
		ID: ruleChildCode, Name: "Jaan", Kind: "person", Relation: "CHILD1",
		Switchable: "yes", CheckedAt: tokenTestNow.Unix(),
	}
	return []store.ActorRow{ruleOwnerRow(), child}
}

// seedRuleRoster replaces the cached roster of the owner.
func seedRuleRoster(t *testing.T, s *store.Store, rows []store.ActorRow) {
	t.Helper()
	if err := s.ReplaceActors(testProviderName, ruleOwnerCode, rows); err != nil {
		t.Fatalf("ReplaceActors: %v", err)
	}
}

// rulePersonID returns the registry reference of one known fixture code.
func rulePersonID(t *testing.T, s *store.Store, code string) int64 {
	t.Helper()
	id, err := s.KnownIdentity(code)
	if err != nil {
		t.Fatalf("KnownIdentity: %v", err)
	}
	if id.PersonID <= 0 {
		t.Fatal("KnownIdentity returned a non-positive person reference")
	}
	return id.PersonID
}

// overlapProvider has one read tool and two write tools, so that an overlapping
// grant can be shown to allow only the named write and not its sibling.
type overlapProvider struct {
	testProvider
	reads, writes, destroys atomic.Int64
}

func (p *overlapProvider) Tools() []service.Tool {
	schema := json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)
	return []service.Tool{
		{
			Name:        "read",
			Description: "reads nothing",
			InputSchema: schema,
			Handler: func(context.Context, *tara.Op, json.RawMessage) (any, error) {
				p.reads.Add(1)
				return map[string]any{"kind": "read"}, nil
			},
		},
		{
			Name:        "write",
			Description: "writes nothing",
			InputSchema: schema,
			Write:       true,
			Handler: func(context.Context, *tara.Op, json.RawMessage) (any, error) {
				p.writes.Add(1)
				return map[string]any{"kind": "write"}, nil
			},
		},
		{
			Name:        "destroy",
			Description: "destroys nothing",
			InputSchema: schema,
			Write:       true,
			Handler: func(context.Context, *tara.Op, json.RawMessage) (any, error) {
				p.destroys.Add(1)
				return map[string]any{"kind": "destroy"}, nil
			},
		},
	}
}

// TestRuleOverlapNoWriteEscalation combines an all-read rule with one named
// write rule for the same exact actor. The union permits the read and the named
// write independently, never escalates the broad read into a broad write, and
// keeps the same answer for discovery and execution.
func TestRuleOverlapNoWriteEscalation(t *testing.T) {
	allRead := store.Grant{Service: authzService, PrincipalID: authzPrincipal, ActorID: authzPrincipal}
	namedWrite := store.Grant{
		Service: authzService, PrincipalID: authzPrincipal, ActorID: authzPrincipal,
		Write: true, Tools: []store.ToolAccess{{Name: "write", Write: true}},
	}
	readTool := service.Tool{Name: "read"}
	writeTool := service.Tool{Name: "write", Write: true}
	otherTool := service.Tool{Name: "destroy", Write: true}

	for _, order := range []struct {
		name   string
		grants []store.Grant
	}{
		{"broad read first", []store.Grant{allRead, namedWrite}},
		{"named write first", []store.Grant{namedWrite, allRead}},
	} {
		t.Run(order.name, func(t *testing.T) {
			a := agentWithGrants(order.grants...)
			if !a.mayCall(authzService, authzPrincipal, "", readTool) {
				t.Error("mayCall refused a read allowed by the all-read rule")
			}
			if !a.mayCall(authzService, authzPrincipal, "", writeTool) {
				t.Error("mayCall refused the named write independently allowed by one matching rule")
			}
			if a.mayCall(authzService, authzPrincipal, "", otherTool) {
				t.Error("mayCall let the broad read and narrow write combine into broad write")
			}
			if !a.mayWriteAs(authzService, authzPrincipal, "") {
				t.Error("mayWriteAs refused write access carried by one matching rule")
			}
			if !anyGrantMayCall(a, authzService, authzPrincipal, writeTool) {
				t.Error("anyGrantMayCall refused the independently allowed named write")
			}
			if got := toolDenial(a, authzService, authzPrincipal, "", otherTool); got != "this token may only read here" {
				t.Errorf("toolDenial for an unpermitted write = %q, want the read-only message", got)
			}
		})
	}

	t.Run("through MCP with stored selector rules", func(t *testing.T) {
		p := &overlapProvider{}
		setup := func(s *store.Store) []store.Grant {
			seedRuleLogin(t, s)
			seedRuleRoster(t, s, ruleActorRows())
			ownerID := rulePersonID(t, s, ruleOwnerCode)
			return []store.Grant{
				{Service: testProviderName, Selector: store.GrantSelf},
				{
					Service: testProviderName, Selector: store.GrantPerson, PersonID: ownerID,
					Tools: []store.ToolAccess{{Name: "write", Write: true}},
				},
			}
		}
		f := newCallFixtureWithSetup(t, ruleBroker(), []service.Provider{p}, setup)

		a, ok, err := f.r.resolve(f.token)
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if !ok {
			t.Fatal("resolve returned no agent for a live token")
		}
		if len(a.grants) != 2 {
			t.Fatalf("resolved agent has %d grants, want both overlapping exact grants", len(a.grants))
		}
		var broad, narrow bool
		for _, g := range a.grants {
			switch {
			case g.Tools == nil && !g.Write:
				broad = true
				expectResolvedGrant(t, "all-read grant", g, ruleOwnerCode, false, nil)
			case len(g.Tools) == 1 && g.Tools[0] == (store.ToolAccess{Name: "write", Write: true}) && g.Write:
				narrow = true
				expectResolvedGrant(t, "named write grant", g, ruleOwnerCode, true,
					[]store.ToolAccess{{Name: "write", Write: true}})
			default:
				t.Error("effective grants returned an unexpected grant shape")
			}
		}
		if !broad || !narrow {
			t.Fatalf("effective grants kept broad=%v narrow=%v of the overlapping rules, want both", broad, narrow)
		}

		res := f.call(toolListServices, nil)
		if res.IsError {
			t.Fatal("list_services answered an error")
		}
		var listed struct {
			Services []struct {
				Name   string `json:"name"`
				Actors []struct {
					ID       string `json:"id"`
					Name     string `json:"name"`
					Relation string `json:"relation"`
					Write    bool   `json:"write"`
				} `json:"actors"`
			} `json:"services"`
		}
		if err := json.Unmarshal([]byte(resultText(t, res)), &listed); err != nil {
			t.Fatalf("list_services answer is not JSON: %v", err)
		}
		if len(listed.Services) != 1 || listed.Services[0].Name != testProviderName {
			t.Fatalf("list_services returned %d services, want the granted one", len(listed.Services))
		}
		if len(listed.Services[0].Actors) != 1 {
			t.Fatalf("list_services returned %d actors, want 1", len(listed.Services[0].Actors))
		}
		actor := listed.Services[0].Actors[0]
		expectIdentityMatch(t, "listed actor", actor.ID, ruleOwnerCode)
		if actor.Name != "Mari" || actor.Relation != "SELF" || !actor.Write {
			t.Errorf("listed actor fields = {%q, %q, %v}, want {Mari, SELF, true}",
				actor.Name, actor.Relation, actor.Write)
		}

		res = f.call(toolDescribeService, map[string]any{"service": testProviderName})
		if res.IsError {
			t.Fatal("describe_service answered an error")
		}
		var described struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		if err := json.Unmarshal([]byte(resultText(t, res)), &described); err != nil {
			t.Fatalf("describe_service answer is not JSON: %v", err)
		}
		toolNames := make([]string, 0, len(described.Tools))
		for _, tool := range described.Tools {
			toolNames = append(toolNames, tool.Name)
		}
		if want := []string{"read", "write"}; !reflect.DeepEqual(toolNames, want) {
			t.Errorf("describe_service tools = %v, want %v", toolNames, want)
		}

		res = f.call(toolCall, callPayload(testProviderName, "read", nil, ""))
		if res.IsError {
			t.Fatal("read was refused although the all-read rule grants it")
		}
		if p.reads.Load() != 1 || p.writes.Load() != 0 || p.destroys.Load() != 0 {
			t.Errorf("handler counts after read = %d/%d/%d, want 1/0/0",
				p.reads.Load(), p.writes.Load(), p.destroys.Load())
		}

		res = f.call(toolCall, callPayload(testProviderName, "write", nil, ""))
		if res.IsError {
			t.Fatal("the named write was refused although one rule allows exactly that tool")
		}
		var out struct {
			Subject struct {
				ID string `json:"id"`
			} `json:"subject"`
			Data struct {
				Kind string `json:"kind"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
			t.Fatalf("the write answer is not JSON: %v", err)
		}
		expectIdentityMatch(t, "write subject", out.Subject.ID, ruleOwnerCode)
		if out.Data.Kind != "write" {
			t.Errorf("write data.kind = %q, want %q", out.Data.Kind, "write")
		}
		if p.writes.Load() != 1 || p.destroys.Load() != 0 {
			t.Errorf("handler counts after write = %d/%d, want 1/0", p.writes.Load(), p.destroys.Load())
		}

		res = f.call(toolCall, callPayload(testProviderName, "destroy", nil, ""))
		if !res.IsError {
			t.Fatal("the destroy write ran although no matching rule permits it")
		}
		if got, want := resultText(t, res), "denied: this token may only read here"; got != want {
			t.Errorf("destroy answer = %q, want %q", got, want)
		}
		if p.destroys.Load() != 0 {
			t.Error("the destroy handler ran although no matching rule permits it")
		}
	})
}
