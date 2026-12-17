package router

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// The synthetic personal codes seeded into the registry by this file. They are
// never printed in a failure message.
const (
	auditPrincipalCode = "60001019906"
	auditChildCode     = "51203011234"
	auditThirdCode     = "40102030405"
)

// seedAuditRegistry creates the registry and actor cache rows for the synthetic
// people of this file. It returns each person's internal person id keyed by the
// code that was seeded.
func seedAuditRegistry(t *testing.T, s *store.Store, principalCode string, others ...string) map[string]int64 {
	t.Helper()
	login := store.Session{
		Service:     "health",
		UserAgent:   "router-audit-test",
		ExpiresAt:   1767225600,
		RefreshedAt: 1767222000,
		CreatedAt:   1767139200,
		LoginPerson: true,
	}
	if err := s.SaveLogin(store.Principal{ID: principalCode, Name: "Mari Tamm"}, login); err != nil {
		t.Fatalf("seeding the synthetic principal: %v", err)
	}
	rows := []store.ActorRow{{
		ID: principalCode, Name: "Mari Tamm", Kind: "person", Relation: "SELF",
		Switchable: "yes", CheckedAt: 1767139200,
	}}
	for i, code := range others {
		rows = append(rows, store.ActorRow{
			ID: code, Name: "Child", Kind: "person", Relation: "CHILD1",
			Switchable: "yes", CheckedAt: 1767139200 + int64(i),
		})
	}
	if err := s.ReplaceActors("health", principalCode, rows); err != nil {
		t.Fatalf("ReplaceActors for the synthetic people: %v", err)
	}
	ids, err := s.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities: %v", err)
	}
	refs := make(map[string]int64, len(ids))
	for _, id := range ids {
		refs[id.IDCode] = id.PersonID
	}
	for _, code := range append([]string{principalCode}, others...) {
		if _, ok := refs[code]; !ok {
			t.Fatal("a seeded synthetic person is missing from the registry")
		}
	}
	return refs
}

// TestGrantAndMCPIDsStayRaw: audit rows carry stable opaque references while
// grants, cached actors and every granted MCP projection keep the exact raw
// actor ids unchanged.
func TestGrantAndMCPIDsStayRaw(t *testing.T) {
	broker := taratest.NewFakeBroker(taratest.FakeService{
		Name:      testProviderName,
		Title:     "Terviseportaal",
		State:     tara.StateConnected,
		Principal: &tara.Actor{ID: auditPrincipalCode, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
		Actors: []tara.KnownActor{
			{Actor: tara.Actor{ID: auditPrincipalCode, Name: "Mari Tamm", Kind: "person", Relation: "SELF"}, Switchable: tara.SwitchYes},
			{Actor: tara.Actor{ID: auditChildCode, Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1"}, Switchable: tara.SwitchYes},
			{Actor: tara.Actor{ID: auditThirdCode, Name: "Kadi Tamm", Kind: "person", Relation: "CHILD2"}, Switchable: tara.SwitchYes},
		},
	})
	grants := []store.Grant{
		{Service: testProviderName, PrincipalID: auditPrincipalCode, ActorID: auditPrincipalCode},
		{Service: testProviderName, PrincipalID: auditPrincipalCode, ActorID: auditChildCode},
	}
	f := newCallFixtureWith(t, broker, []service.Provider{testProvider{}}, grants)
	refs := seedAuditRegistry(t, f.s, auditPrincipalCode, auditChildCode, auditThirdCode)
	refOf := func(code string) string {
		return "person:" + strconv.FormatInt(refs[code], 10)
	}

	// list_services keeps the exact raw granted actor ids.
	res := f.call(toolListServices, nil)
	if res.IsError {
		t.Fatal("list_services answered an error")
	}
	var listed struct {
		Services []struct {
			Actors []struct {
				ID string `json:"id"`
			} `json:"actors"`
		} `json:"services"`
	}
	if err := json.Unmarshal([]byte(resultText(t, res)), &listed); err != nil {
		t.Fatalf("list_services answer is not the contract shape: %v", err)
	}
	if len(listed.Services) != 1 {
		t.Fatalf("list_services returned %d services, want 1", len(listed.Services))
	}
	if n := len(listed.Services[0].Actors); n != 2 {
		t.Fatalf("list_services returned %d actors, want 2", n)
	}
	if listed.Services[0].Actors[0].ID != auditPrincipalCode || listed.Services[0].Actors[1].ID != auditChildCode {
		t.Error("list_services did not keep the exact raw granted actor ids")
	}

	// A successful call as the child keeps the raw subject id in the answer.
	child := f.call(toolCall, callPayload(testProviderName, "echo", map[string]any{"text": "hi"}, auditChildCode))
	if child.IsError {
		t.Fatal("the call as the granted child answered an error")
	}
	var childOut callAnswerJSON
	if err := json.Unmarshal([]byte(resultText(t, child)), &childOut); err != nil {
		t.Fatalf("the child's answer is not the contract shape: %v", err)
	}
	if childOut.Subject.ID != auditChildCode || childOut.Data.As != auditChildCode {
		t.Error("the successful call did not keep the raw granted child id in its projection")
	}

	// An implicit-self call keeps its empty requested field.
	principal := f.call(toolCall, callPayload(testProviderName, "echo", map[string]any{"text": "hi"}, ""))
	if principal.IsError {
		t.Fatal("the implicit-self call answered an error")
	}

	// An authenticated denial as a known but ungranted person is still audited
	// with that person's opaque reference.
	denied := f.call(toolCall, callPayload(testProviderName, "echo", map[string]any{"text": "hi"}, auditThirdCode))
	if !denied.IsError {
		t.Fatal("a call as an ungranted known person succeeded")
	}
	if got, want := resultText(t, denied), "denied: not allowed to act as this identity"; got != want {
		t.Errorf("the denial answer = %q, want %q", got, want)
	}

	rows := f.auditRows()
	if len(rows) != 4 {
		t.Fatalf("the audit holds %d rows, want 4 (one meta, two calls, one denial)", len(rows))
	}
	// Rows are newest first: denial, implicit-self call, child call, meta call.
	if rows[0].Kind != "denied" || rows[0].RequestedActor != refOf(auditThirdCode) || rows[0].VerifiedActor != "" {
		t.Errorf("denial audit row = kind %q, want denied with the third person's opaque reference and empty verified", rows[0].Kind)
	}
	if rows[1].Kind != "call" || rows[1].RequestedActor != "" || rows[1].VerifiedActor != refOf(auditPrincipalCode) {
		t.Errorf("implicit-self audit row = kind %q, want call with empty requested and the principal's opaque reference", rows[1].Kind)
	}
	if rows[2].Kind != "call" || rows[2].RequestedActor != refOf(auditChildCode) || rows[2].VerifiedActor != refOf(auditChildCode) {
		t.Errorf("child audit row = kind %q, want both actor columns as the child's opaque reference", rows[2].Kind)
	}
	for _, row := range rows {
		for _, value := range []string{row.Kind, row.Agent, row.Service, row.Tool,
			row.RequestedActor, row.VerifiedActor, row.Outcome} {
			for _, raw := range []string{auditPrincipalCode, auditChildCode, auditThirdCode} {
				if strings.Contains(value, raw) {
					t.Error("an audit column carries a raw personal code")
				}
			}
		}
	}

	// The token's grant keys and the cached actor ids stay raw.
	tok := f.tokenRow()
	stored, err := f.s.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	if len(stored) != 2 {
		t.Fatalf("the token has %d grants, want 2", len(stored))
	}
	for _, g := range stored {
		if g.PrincipalID != auditPrincipalCode {
			t.Error("a stored grant principal key was rewritten")
		}
		if g.ActorID != auditPrincipalCode && g.ActorID != auditChildCode {
			t.Error("a stored grant actor key was rewritten")
		}
	}
	actors, err := f.s.ListActors(testProviderName, auditPrincipalCode)
	if err != nil {
		t.Fatalf("ListActors: %v", err)
	}
	if len(actors) != 3 {
		t.Fatalf("the actor cache holds %d rows, want 3", len(actors))
	}
	for _, a := range actors {
		if a.ID != auditPrincipalCode && a.ID != auditChildCode && a.ID != auditThirdCode {
			t.Error("a cached actor id was rewritten")
		}
	}

	// The registry gained no row from the denials or calls.
	ids, err := f.s.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities after calls: %v", err)
	}
	if len(ids) != 3 {
		t.Fatalf("the registry holds %d people after the calls, want the 3 seeded people", len(ids))
	}
}
