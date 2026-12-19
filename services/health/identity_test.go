package health

import (
	"context"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// findKnown returns the known identity of code from a registry snapshot.
func findKnown(ids []store.KnownIdentity, code string) (store.KnownIdentity, bool) {
	for _, id := range ids {
		if id.IDCode == code {
			return id, true
		}
	}
	return store.KnownIdentity{}, false
}

func TestHealthRegistryActors(t *testing.T) {
	t.Run("CompleteLogin resolves the authenticated principal", func(t *testing.T) {
		fc := newTestClient(t)
		fc.On("current-user", 200,
			`{"idCode":"`+testPrincipal+`","name":"Mari Tamm","representationTypes":["SELF"]}`)
		fc.On("token-info", 200, `{"expiresAt":1766000000}`)

		principal, expiresAt, err := newTestService().CompleteLogin(context.Background(), fc)
		if err != nil {
			t.Fatalf("CompleteLogin() error code %q, want nil", tara.CodeOf(err))
		}
		taratest.RequireActor(t, "CompleteLogin()", principal, tara.Actor{
			ID: testPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF",
		})
		if want := time.Unix(1766000000, 0); !expiresAt.Equal(want) {
			t.Errorf("CompleteLogin() expiry = %v, want %v", expiresAt.UTC(), want.UTC())
		}
		reqs := fc.Requests()
		if len(reqs) != 2 {
			t.Fatalf("CompleteLogin() made %d request(s), want 2", len(reqs))
		}
		if reqs[0].Endpoint != "current-user" || reqs[1].Endpoint != "token-info" {
			t.Errorf("CompleteLogin() asked for %q then %q, want current-user then token-info",
				reqs[0].Endpoint, reqs[1].Endpoint)
		}
	})

	t.Run("Current resolves the represented person without reporting self", func(t *testing.T) {
		fc := newTestClient(t)
		fc.On("current-user", 200,
			`{"idCode":"`+testPrincipal+`","name":"Mari Tamm","representationTypes":["SELF"]}`)

		got, err := newTestService().Current(context.Background(), fc)
		if err != nil {
			t.Fatalf("Current() error code %q, want nil", tara.CodeOf(err))
		}
		want := tara.Actor{ID: testPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"}
		taratest.RequireActor(t, "Current()", got, want)
		if reqs := fc.Requests(); len(reqs) != 1 || reqs[0].Endpoint != "current-user" {
			t.Errorf("Current() made %d request(s), want one current-user request", len(reqs))
		}
	})

	t.Run("ListActors keeps the verified person OID", func(t *testing.T) {
		fc := newTestClient(t)
		fc.On("current-user", 200,
			`{"idCode":"`+testPrincipal+`","name":"Mari Tamm","representationTypes":["SELF"]}`)
		fc.On("representatives", 200, `{"result":[`+
			`{"id":{"root":"`+representativeRoot+`","extension":"`+testChildTwo+`"},`+
			`"givenName":"Kati","familyName":"Tamm","types":["CHILD2"]},`+
			`{"id":{"root":"1.3.6.1.4.1.9999.1","extension":"`+testChildExtension+`"},`+
			`"givenName":"Foreign","familyName":"Person","types":["CHILD1"]}]}`)

		got, err := newTestService().ListActors(context.Background(), fc)
		if err != nil {
			t.Fatalf("ListActors() error code %q, want nil", tara.CodeOf(err))
		}
		want := []tara.Actor{
			{ID: testPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
			{ID: testChildTwo, Name: "Kati Tamm", Kind: "person", Relation: "CHILD2"},
		}
		if len(got) != len(want) {
			t.Fatalf("ListActors() returned %d actors, want %d", len(got), len(want))
		}
		for i := range want {
			taratest.RequireActor(t, "ListActors()", got[i], want[i])
		}
		reqs := fc.Requests()
		if len(reqs) != 2 {
			t.Fatalf("ListActors() made %d request(s), want 2", len(reqs))
		}
		if reqs[0].Endpoint != "current-user" || reqs[1].Endpoint != "representatives" {
			t.Errorf("ListActors() asked for %q then %q, want current-user then representatives",
				reqs[0].Endpoint, reqs[1].Endpoint)
		}
	})

	for _, tc := range []struct {
		name         string
		fields       string
		wantRelation string
	}{
		{
			name:         "child labelled SELF",
			fields:       `,"representationTypes":["SELF"]`,
			wantRelation: "SELF",
		},
		{
			name:         "child with empty relation",
			fields:       ``,
			wantRelation: "",
		},
	} {
		t.Run("switch read-back accepts "+tc.name, func(t *testing.T) {
			fc := newTestClient(t)
			calls := 0
			fc.OnFunc("current-user", func(tara.Request) (*tara.Response, error) {
				calls++
				if calls == 1 {
					return &tara.Response{
						Status: 200,
						Body: []byte(`{"idCode":"` + testPrincipal +
							`","name":"Mari Tamm","representationTypes":["SELF"]}`),
					}, nil
				}
				return &tara.Response{
					Status: 200,
					Body: []byte(`{"idCode":"` + testChild +
						`","name":"Jaan Tamm"` + tc.fields + `}`),
				}, nil
			})
			svc := newTestService()

			first, err := svc.Current(context.Background(), fc)
			if err != nil {
				t.Fatalf("initial Current() error code %q, want nil", tara.CodeOf(err))
			}
			taratest.RequireActor(t, "initial Current()", first, tara.Actor{
				ID: testPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF",
			})
			second, err := svc.Current(context.Background(), fc)
			if err != nil {
				t.Fatalf("switch read-back Current() error code %q, want nil", tara.CodeOf(err))
			}
			taratest.RequireActor(t, "switch read-back Current()", second, tara.Actor{
				ID: testChild, Name: "Jaan Tamm", Kind: "person", Relation: tc.wantRelation,
			})
			if calls != 2 {
				t.Errorf("Current() made %d current-user call(s), want 2", calls)
			}
		})
	}

	t.Run("login and discovery record self and child once each", func(t *testing.T) {
		c, p, _, st := newRegistryIntegrationCore(t)
		completeRegistryLogin(t, c, p)
		fakeportal.Eventually(t, func() bool {
			actors, err := c.Actors(integrationService)
			return err == nil && len(actors) == 2
		})
		ids, err := st.KnownIdentities()
		if err != nil {
			t.Fatalf("KnownIdentities returned an error")
		}
		if len(ids) != 2 {
			t.Fatalf("the registry holds %d identities, want 2", len(ids))
		}
		now := p.Clock.Now().Unix()
		principal, ok := findKnown(ids, integrationRegistryPrincipalID)
		if !ok {
			t.Fatalf("the registry holds no identity for the authenticated principal")
		}
		if principal.Name != integrationRegistryPrincipalName {
			t.Errorf("principal display name does not match the expected value")
		}
		if principal.FirstSeen != now || principal.LastSeen != now {
			t.Errorf("principal first/last seen = %d/%d, want %d/%d",
				principal.FirstSeen, principal.LastSeen, now, now)
		}
		if len(principal.Sources) != 1 {
			t.Fatalf("principal has %d source(s), want 1", len(principal.Sources))
		}
		ps := principal.Sources[0]
		if ps.Service != "health" || ps.Role != "principal" || ps.Name != integrationRegistryPrincipalName {
			t.Errorf("principal source fields do not match health/principal with the expected name")
		}
		if ps.FirstSeen != now || ps.LastSeen != now {
			t.Errorf("principal source first/last seen = %d/%d, want %d/%d",
				ps.FirstSeen, ps.LastSeen, now, now)
		}
		child, ok := findKnown(ids, integrationRegistryChildID)
		if !ok {
			t.Fatalf("the registry holds no identity for the represented child")
		}
		if child.Name != integrationRegistryChildName {
			t.Errorf("child display name does not match the expected value")
		}
		if len(child.Sources) != 1 {
			t.Fatalf("child has %d source(s), want 1", len(child.Sources))
		}
		cs := child.Sources[0]
		if cs.Service != "health" || cs.Role != "represented" || cs.Name != integrationRegistryChildName {
			t.Errorf("child source fields do not match health/represented with the expected name")
		}
		if cs.FirstSeen != now || cs.LastSeen != now {
			t.Errorf("child source first/last seen = %d/%d, want %d/%d",
				cs.FirstSeen, cs.LastSeen, now, now)
		}
	})
}
