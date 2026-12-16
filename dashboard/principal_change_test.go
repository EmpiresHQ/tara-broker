package dashboard

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// swappedStatusesBroker is a FakeBroker whose session is replaced in the one
// window a page does not cover with its before/after reads: between the status
// list and the identities. Every Statuses returns the old principal, and as it
// returns the broker holds the new principal and the new principal's
// identities. The shared identity read is then self-consistent for the new
// principal, so only the comparison of that read's principal with the one the
// status list named keeps another person's identities off the page. That is
// the check /, /tokens and GET /api/grants each have to keep.
type swappedStatusesBroker struct {
	*taratest.FakeBroker
	old      tara.Status
	oldIds   []tara.KnownActor
	fresh    tara.Status
	freshIds []tara.KnownActor
}

func (b *swappedStatusesBroker) Statuses() []tara.Status {
	b.FakeBroker.SetStatus(b.old)
	b.FakeBroker.SetActors(b.old.Service, b.oldIds)
	statuses := b.FakeBroker.Statuses()
	b.FakeBroker.SetStatus(b.fresh)
	b.FakeBroker.SetActors(b.fresh.Service, b.freshIds)
	return statuses
}

// TestPrincipalSwitchAfterStatusesDropsTheFreshIdentities: the page reads the
// status list and the identities as separate calls, and a login for somebody
// else can land between them. None of the three pages that pair a status list
// with identity reads may then show the new principal's identities, and the
// Tokens page must not offer them as a grant.
func TestPrincipalSwitchAfterStatusesDropsTheFreshIdentities(t *testing.T) {
	fake := taratest.NewFakeBroker(taratest.FakeService{
		Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
	})
	broker := &swappedStatusesBroker{
		FakeBroker: fake,
		old: tara.Status{
			Service: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: "actor-mari", Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
			ExpiresAt: testStart.Add(time.Hour),
		},
		oldIds: []tara.KnownActor{{
			Actor:      tara.Actor{ID: "actor-jaan", Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1"},
			Switchable: tara.SwitchYes,
		}},
		fresh: tara.Status{
			Service: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: "actor-kadri", Name: "Kadri Kask", Kind: "person", Relation: "SELF"},
			ExpiresAt: testStart.Add(time.Hour),
		},
		freshIds: []tara.KnownActor{{
			Actor:      tara.Actor{ID: "actor-piret", Name: "Piret Kask", Kind: "person", Relation: "CHILD1"},
			Switchable: tara.SwitchYes,
		}},
	}
	fx := newServicesFixtureOver(t, broker, fake)

	// GET /: the status list names Mari, so the block may only speak of Mari.
	page := fx.getServicesPage(t)
	if strings.Contains(page, "Piret Kask") || strings.Contains(page, "actor-piret") {
		t.Error("the services page shows identities of a principal the status list did not name")
	}
	if !strings.Contains(page, "Mari Tamm") {
		t.Error("the services page does not name the principal the status list named")
	}

	// GET /tokens: the creation form must offer no grant for the other
	// principal's identities and must say that the principal changed.
	tokens := fx.getTokens(t)
	if strings.Contains(tokens, "Piret Kask") || strings.Contains(tokens, "actor-piret") {
		t.Error("the tokens page offers identities of a principal the status list did not name")
	}
	if !strings.Contains(tokens, "The service was connected as someone else meanwhile.") {
		t.Error("the tokens page does not tell the owner the service changed principal meanwhile")
	}

	// GET /api/grants: the same identities must not be reachable as JSON.
	rec := fx.send(t, http.MethodGet, "/api/grants", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/grants: status %d, want 200", rec.Code)
	}
	var got apiGrantsResponse
	decodeAPIAnswer(t, rec, &got)
	if len(got.Services) != 1 {
		t.Fatalf("GET /api/grants returned %d services, want 1", len(got.Services))
	}
	svc := got.Services[0]
	if svc.Name != "health" || !svc.Connected {
		t.Errorf("GET /api/grants returned service %q connected=%v, want health connected", svc.Name, svc.Connected)
	}
	if len(svc.Actors) != 0 {
		t.Errorf("GET /api/grants offers %d identities of a principal the status list did not name, want 0", len(svc.Actors))
	}
}
