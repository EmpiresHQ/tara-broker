package router

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// Synthetic identities for the care projection tests. They are fixtures only
// and never appear in a failure message.
const (
	careParentCode = "60001019906"
	careChildCode  = "51203011234"
	careOtherCode  = "60001019908"
)

// carePlugin is a service plugin declaring platform claims and a fixed tool
// list for the care projection tests.
type carePlugin struct {
	testProvider
	name   string
	title  string
	claims tara.PlatformClaims
	tools  []service.Tool
}

func (p carePlugin) Name() string  { return p.name }
func (p carePlugin) Title() string { return p.title }
func (p carePlugin) Origin() string {
	return "https://" + p.name + ".example"
}
func (p carePlugin) Tools() []service.Tool { return p.tools }
func (p carePlugin) Manifest() service.Manifest {
	return service.Manifest{
		Category: "health/providers",
		Icon:     "generic",
		Policy:   tara.Policy{Platforms: p.claims},
	}
}

// careToolDefs turns the expected tool descriptions into declared tools with
// no-op handlers.
func careToolDefs(tools ...careTool) []service.Tool {
	out := make([]service.Tool, 0, len(tools))
	for _, tl := range tools {
		tl := tl
		out = append(out, service.Tool{
			Name:        tl.Name,
			Description: "fixture tool " + tl.Name,
			InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
			Write:       tl.Write,
			Handler: func(context.Context, *tara.Op, json.RawMessage) (any, error) {
				return map[string]any{}, nil
			},
		})
	}
	return out
}

// seedCareService enables one fixture service, stores a verified login for its
// principal and replaces its cached actor list with the principal and the
// given represented children.
func seedCareService(t *testing.T, s *store.Store, serviceName, principalCode string, childCodes ...string) {
	t.Helper()
	at := tokenTestNow.Unix()
	if err := s.SetServiceEnabled(serviceName, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	err := s.SaveLogin(store.Principal{ID: principalCode, Name: "Care Person"}, store.Session{
		Service:     serviceName,
		UserAgent:   "router-care-test",
		ExpiresAt:   at + 3600,
		RefreshedAt: at,
		CreatedAt:   at,
		LoginPerson: true,
	})
	if err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}
	rows := []store.ActorRow{{
		ID: principalCode, Name: "Care Person", Kind: "person", Relation: "SELF",
		Switchable: "yes", CheckedAt: at,
	}}
	for i, code := range childCodes {
		rows = append(rows, store.ActorRow{
			ID: code, Name: "Child", Kind: "person", Relation: "CHILD" + string(rune('1'+i)),
			Switchable: "yes", CheckedAt: at,
		})
	}
	if err := s.ReplaceActors(serviceName, principalCode, rows); err != nil {
		t.Fatalf("ReplaceActors: %v", err)
	}
}

// newCareRouter builds a router over the given broker, store and providers.
func newCareRouter(t *testing.T, broker tara.Broker, s *store.Store, providers ...service.Provider) *Router {
	t.Helper()
	r, err := New(Options{
		Broker:   broker,
		Store:    s,
		Services: providers,
		Clock:    fakeportal.NewFakeClock(tokenTestNow),
		Hosts:    []string{"127.0.0.1:8787"},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return r
}

// expectCareTools checks the exact sorted granted tool list. It never prints
// an identity value, only tool names and flags.
func expectCareTools(t *testing.T, what string, got []careTool, want ...careTool) {
	t.Helper()
	if got == nil {
		t.Errorf("%s: GrantedTools is nil, want a list", what)
		return
	}
	if len(got) != len(want) {
		t.Errorf("%s: got %d granted tools, want %d", what, len(got), len(want))
		return
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%s: granted tool %d is name=%q write=%v, want name=%q write=%v",
				what, i, got[i].Name, got[i].Write, want[i].Name, want[i].Write)
		}
	}
}

// careBool reads a required availability flag, reporting when it is absent.
func careBool(t *testing.T, what string, p *bool) bool {
	t.Helper()
	if p == nil {
		t.Errorf("%s is absent, want present", what)
		return false
	}
	return *p
}

// TestCareTargetPermissions: limited reads and named writes filter the
// declared tools independently, and a missing or mismatched grant yields an
// empty list.
func TestCareTargetPermissions(t *testing.T) {
	s := openTestStore(t)
	seedCareService(t, s, "health", careParentCode, careChildCode)
	childID := rulePersonID(t, s, careChildCode)
	seedCareService(t, s, "clinic", careParentCode, careChildCode)

	plugin := carePlugin{
		name:   "clinic",
		title:  "Clinic",
		claims: tara.PlatformClaims{Hosts: []string{"clinic.example"}},
		tools: careToolDefs(
			careTool{Name: "conversations"},
			careTool{Name: "messages"},
			careTool{Name: "send", Write: true},
			careTool{Name: "delete", Write: true},
			careTool{Name: "secret"},
		),
	}
	broker := taratest.NewFakeBroker(taratest.FakeService{
		Name:      "clinic",
		Title:     "Clinic",
		State:     tara.StateConnected,
		Principal: &tara.Actor{ID: careParentCode, Name: "Parent", Kind: "person", Relation: "SELF"},
		Actors: []tara.KnownActor{
			{Actor: tara.Actor{ID: careParentCode, Name: "Parent", Kind: "person", Relation: "SELF"}, Switchable: tara.SwitchYes},
			{Actor: tara.Actor{ID: careChildCode, Name: "Child", Kind: "person", Relation: "CHILD1"}, Switchable: tara.SwitchYes},
		},
	})
	r := newCareRouter(t, broker, s, plugin)
	route := []careRoute{{Host: "clinic.example", PracticeReg: "00000001"}}

	cases := []struct {
		name   string
		grants []store.Grant
		want   []careTool
	}{
		{
			name: "limited reads and one named write",
			grants: []store.Grant{
				{Service: "clinic", PrincipalID: careParentCode, ActorID: careChildCode,
					Tools: []store.ToolAccess{{Name: "conversations"}, {Name: "messages"}}},
				{Service: "clinic", PrincipalID: careParentCode, ActorID: careChildCode,
					Tools: []store.ToolAccess{{Name: "send", Write: true}}},
			},
			want: []careTool{{Name: "conversations"}, {Name: "messages"}, {Name: "send", Write: true}},
		},
		{
			name: "all tools with write access",
			grants: []store.Grant{
				{Service: "clinic", PrincipalID: careParentCode, ActorID: careChildCode, Write: true},
			},
			want: []careTool{
				{Name: "conversations"}, {Name: "delete", Write: true}, {Name: "messages"},
				{Name: "secret"}, {Name: "send", Write: true},
			},
		},
		{
			name: "all tools without write access",
			grants: []store.Grant{
				{Service: "clinic", PrincipalID: careParentCode, ActorID: careChildCode},
			},
			want: []careTool{{Name: "conversations"}, {Name: "messages"}, {Name: "secret"}},
		},
		{
			name:   "no grants",
			grants: nil,
			want:   nil,
		},
		{
			name: "grant for the parent actor only",
			grants: []store.Grant{
				{Service: "clinic", PrincipalID: careParentCode, ActorID: careParentCode, Write: true},
			},
			want: nil,
		},
	}

	for _, tc := range cases {
		targets, err := r.careTargets(agentWithGrants(tc.grants...), childID, route)
		if err != nil {
			t.Fatalf("%s: careTargets: %v", tc.name, err)
		}
		if len(targets) != 1 {
			t.Fatalf("%s: careTargets returned %d targets, want 1", tc.name, len(targets))
		}
		if targets[0].Match != "matched" || targets[0].PluginID != "clinic" {
			t.Errorf("%s: got match=%q plugin=%q, want matched clinic",
				tc.name, targets[0].Match, targets[0].PluginID)
		}
		expectCareTools(t, tc.name, targets[0].GrantedTools, tc.want...)
	}
}

// TestCareChildNeverUsesParentTools: a child route yields no tools on a
// self-only plugin nor for a refused represented child, while the same token
// keeps the tools it has for the parent.
func TestCareChildNeverUsesParentTools(t *testing.T) {
	s := openTestStore(t)
	seedCareService(t, s, "health", careParentCode, careChildCode)
	parentID := rulePersonID(t, s, careParentCode)
	childID := rulePersonID(t, s, careChildCode)
	seedCareService(t, s, "selfonly", careParentCode)
	seedCareService(t, s, "refusing", careParentCode, careChildCode)
	at := tokenTestNow.Unix()
	if err := s.ReplaceActors("refusing", careParentCode, []store.ActorRow{
		{ID: careParentCode, Name: "Parent", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: at},
		{ID: careChildCode, Name: "Child", Kind: "person", Relation: "CHILD1", Switchable: "no", CheckedAt: at},
	}); err != nil {
		t.Fatalf("ReplaceActors: %v", err)
	}

	selfOnly := carePlugin{
		name:   "selfonly",
		title:  "Self Only",
		claims: tara.PlatformClaims{Hosts: []string{"selfonly.example"}},
		tools: careToolDefs(
			careTool{Name: "conversations"},
			careTool{Name: "send", Write: true},
		),
	}
	refusing := carePlugin{
		name:   "refusing",
		title:  "Refusing",
		claims: tara.PlatformClaims{Hosts: []string{"refusing.example"}},
		tools:  careToolDefs(careTool{Name: "conversations"}),
	}
	broker := taratest.NewFakeBroker(
		taratest.FakeService{
			Name:      "selfonly",
			Title:     "Self Only",
			State:     tara.StateConnected,
			Principal: &tara.Actor{ID: careParentCode, Name: "Parent", Kind: "person", Relation: "SELF"},
			Actors: []tara.KnownActor{
				{Actor: tara.Actor{ID: careParentCode, Name: "Parent", Kind: "person", Relation: "SELF"}, Switchable: tara.SwitchYes},
			},
		},
		taratest.FakeService{
			Name:      "refusing",
			Title:     "Refusing",
			State:     tara.StateConnected,
			Principal: &tara.Actor{ID: careParentCode, Name: "Parent", Kind: "person", Relation: "SELF"},
			Actors: []tara.KnownActor{
				{Actor: tara.Actor{ID: careParentCode, Name: "Parent", Kind: "person", Relation: "SELF"}, Switchable: tara.SwitchYes},
				{Actor: tara.Actor{ID: careChildCode, Name: "Child", Kind: "person", Relation: "CHILD1"}, Switchable: tara.SwitchNo},
			},
		},
	)
	r := newCareRouter(t, broker, s, selfOnly, refusing)

	// The parent's own grant is valid and yields both tools for the parent.
	parentTargets, err := r.careTargets(agentWithGrants(
		store.Grant{Service: "selfonly", PrincipalID: careParentCode, ActorID: careParentCode, Write: true},
	), parentID, []careRoute{{Host: "selfonly.example"}})
	if err != nil {
		t.Fatalf("parent route: careTargets: %v", err)
	}
	if len(parentTargets) != 1 {
		t.Fatalf("parent route: careTargets returned %d targets, want 1", len(parentTargets))
	}
	expectCareTools(t, "parent on self-only", parentTargets[0].GrantedTools,
		careTool{Name: "conversations"}, careTool{Name: "send", Write: true})

	agent := agentWithGrants(
		store.Grant{Service: "selfonly", PrincipalID: careParentCode, ActorID: careParentCode, Write: true},
		store.Grant{Service: "refusing", PrincipalID: careParentCode, ActorID: careChildCode, Write: true},
	)
	targets, err := r.careTargets(agent, childID, []careRoute{
		{Host: "selfonly.example"},
		{Host: "refusing.example"},
	})
	if err != nil {
		t.Fatalf("child routes: careTargets: %v", err)
	}
	if len(targets) != 2 {
		t.Fatalf("child routes: careTargets returned %d targets, want 2", len(targets))
	}
	if targets[0].Match != "matched" || targets[0].PluginID != "selfonly" {
		t.Errorf("self-only child: got match=%q plugin=%q, want matched selfonly",
			targets[0].Match, targets[0].PluginID)
	}
	expectCareTools(t, "child on self-only plugin", targets[0].GrantedTools)
	if targets[1].Match != "matched" || targets[1].PluginID != "refusing" {
		t.Errorf("refusing child: got match=%q plugin=%q, want matched refusing",
			targets[1].Match, targets[1].PluginID)
	}
	expectCareTools(t, "refused child on target plugin", targets[1].GrantedTools)
}

// TestCarePluginAvailability: granted tools stay visible independently of the
// target's enabled and connected flags, and a missing enrollment yields none.
func TestCarePluginAvailability(t *testing.T) {
	s := openTestStore(t)
	seedCareService(t, s, "health", careParentCode, careChildCode)
	childID := rulePersonID(t, s, careChildCode)
	seedCareService(t, s, "clinic", careParentCode, careChildCode)

	plugin := carePlugin{
		name:   "clinic",
		title:  "Clinic",
		claims: tara.PlatformClaims{Hosts: []string{"clinic.example"}},
		tools: careToolDefs(
			careTool{Name: "conversations"},
			careTool{Name: "send", Write: true},
		),
	}
	broker := taratest.NewFakeBroker(taratest.FakeService{
		Name:      "clinic",
		Title:     "Clinic",
		State:     tara.StateConnected,
		Principal: &tara.Actor{ID: careParentCode, Name: "Parent", Kind: "person", Relation: "SELF"},
		Actors: []tara.KnownActor{
			{Actor: tara.Actor{ID: careParentCode, Name: "Parent", Kind: "person", Relation: "SELF"}, Switchable: tara.SwitchYes},
			{Actor: tara.Actor{ID: careChildCode, Name: "Child", Kind: "person", Relation: "CHILD1"}, Switchable: tara.SwitchYes},
		},
	})
	r := newCareRouter(t, broker, s, plugin)
	agent := agentWithGrants(store.Grant{
		Service: "clinic", PrincipalID: careParentCode, ActorID: careChildCode,
		Tools: []store.ToolAccess{{Name: "conversations"}, {Name: "send", Write: true}},
	})
	route := []careRoute{{Host: "clinic.example", PracticeReg: "00000001"}}
	wantTools := []careTool{{Name: "conversations"}, {Name: "send", Write: true}}

	cases := []struct {
		name          string
		state         tara.State
		wantEnabled   bool
		wantConnected bool
	}{
		{"connected", tara.StateConnected, true, true},
		{"disconnected", tara.StateNotConnected, true, false},
		{"disabled", tara.StateDisabled, false, false},
	}
	for _, tc := range cases {
		broker.SetStatus(tara.Status{
			Service:   "clinic",
			State:     tc.state,
			Principal: &tara.Actor{ID: careParentCode, Name: "Parent", Kind: "person", Relation: "SELF"},
		})
		targets, err := r.careTargets(agent, childID, route)
		if err != nil {
			t.Fatalf("%s: careTargets: %v", tc.name, err)
		}
		if len(targets) != 1 {
			t.Fatalf("%s: careTargets returned %d targets, want 1", tc.name, len(targets))
		}
		if targets[0].Match != "matched" || targets[0].PluginID != "clinic" {
			t.Errorf("%s: got match=%q plugin=%q, want matched clinic",
				tc.name, targets[0].Match, targets[0].PluginID)
		}
		if got := careBool(t, tc.name+" enabled", targets[0].Enabled); got != tc.wantEnabled {
			t.Errorf("%s: enabled = %v, want %v", tc.name, got, tc.wantEnabled)
		}
		if got := careBool(t, tc.name+" connected", targets[0].Connected); got != tc.wantConnected {
			t.Errorf("%s: connected = %v, want %v", tc.name, got, tc.wantConnected)
		}
		expectCareTools(t, tc.name, targets[0].GrantedTools, wantTools...)
	}

	// A service without an enrolled principal has no local patient identity,
	// so it keeps its availability flags but grants no tools.
	broker.SetStatus(tara.Status{Service: "clinic", State: tara.StateNotConnected})
	targets, err := r.careTargets(agent, childID, route)
	if err != nil {
		t.Fatalf("missing enrollment: careTargets: %v", err)
	}
	if len(targets) != 1 {
		t.Fatalf("missing enrollment: careTargets returned %d targets, want 1", len(targets))
	}
	if targets[0].Match != "matched" || targets[0].PluginID != "clinic" {
		t.Errorf("missing enrollment: got match=%q plugin=%q, want matched clinic",
			targets[0].Match, targets[0].PluginID)
	}
	if got := careBool(t, "missing enrollment enabled", targets[0].Enabled); !got {
		t.Error("missing enrollment: enabled = false, want true")
	}
	if got := careBool(t, "missing enrollment connected", targets[0].Connected); got {
		t.Error("missing enrollment: connected = true, want false")
	}
	expectCareTools(t, "missing enrollment", targets[0].GrantedTools)
}

// TestCareMatchOrder: an exact declared host wins over a practice claim, an
// exact practice registration is the fallback only without a host match, and
// a name, substring or unclaimed host stays unknown.
func TestCareMatchOrder(t *testing.T) {
	s := openTestStore(t)
	seedCareService(t, s, "health", careParentCode, careChildCode)
	childID := rulePersonID(t, s, careChildCode)

	alpha := carePlugin{
		name:   "alpha-clinic",
		title:  "Alpha",
		claims: tara.PlatformClaims{Hosts: []string{"clinic.example"}, PracticeRegCodes: []string{"00000001"}},
		tools:  careToolDefs(careTool{Name: "conversations"}),
	}
	beta := carePlugin{
		name:   "beta-clinic",
		title:  "Beta",
		claims: tara.PlatformClaims{Hosts: []string{"beta.example"}, PracticeRegCodes: []string{"00000002"}},
		tools:  careToolDefs(careTool{Name: "conversations"}),
	}
	gamma := carePlugin{
		name:   "gamma-clinic",
		title:  "Gamma",
		claims: tara.PlatformClaims{Hosts: []string{"gamma.example"}, PracticeRegCodes: []string{"00000003"}},
		tools:  careToolDefs(careTool{Name: "conversations"}),
	}
	broker := taratest.NewFakeBroker(
		taratest.FakeService{Name: "alpha-clinic", Title: "Alpha", State: tara.StateConnected},
		taratest.FakeService{Name: "beta-clinic", Title: "Beta", State: tara.StateConnected},
		taratest.FakeService{Name: "gamma-clinic", Title: "Gamma", State: tara.StateConnected},
	)
	r := newCareRouter(t, broker, s, alpha, beta, gamma)

	routes := []careRoute{
		{Host: "clinic.example", PracticeReg: "00000002"},
		{Host: "unknown.example", PracticeReg: "00000002"},
		{Host: "beta.example", PracticeReg: "00000001"},
		{Host: "alpha-clinic"},
		{Host: "unknown.example", PracticeReg: "99999999"},
		{Host: "", PracticeReg: "00000003"},
	}
	want := []struct {
		match  string
		by     string
		plugin string
	}{
		{"matched", "host", "alpha-clinic"},
		{"matched", "organization_reg_code", "beta-clinic"},
		{"matched", "host", "beta-clinic"},
		{"unknown", "none", ""},
		{"unknown", "none", ""},
		{"matched", "organization_reg_code", "gamma-clinic"},
	}
	targets, err := r.careTargets(agentWithGrants(), childID, routes)
	if err != nil {
		t.Fatalf("careTargets: %v", err)
	}
	if len(targets) != len(routes) {
		t.Fatalf("careTargets returned %d targets, want %d", len(targets), len(routes))
	}
	for i, tc := range want {
		got := targets[i]
		if got.Match != tc.match || got.MatchedBy != tc.by || got.PluginID != tc.plugin {
			t.Errorf("route %d: got match=%q by=%q plugin=%q, want match=%q by=%q plugin=%q",
				i, got.Match, got.MatchedBy, got.PluginID, tc.match, tc.by, tc.plugin)
		}
		if tc.plugin == "" {
			if got.Enabled != nil || got.Connected != nil {
				t.Errorf("route %d: an unknown route carries availability flags", i)
			}
			expectCareTools(t, "unknown route", got.GrantedTools)
			continue
		}
		if !careBool(t, "route availability", got.Enabled) {
			t.Errorf("route %d: enabled = false, want true", i)
		}
		if !careBool(t, "route availability", got.Connected) {
			t.Errorf("route %d: connected = false, want true", i)
		}
	}

	// The router builds the same validated index with the shared constructor:
	// a duplicate host claim across plugins is refused when the router is made.
	duplicate := carePlugin{
		name:   "delta-clinic",
		title:  "Delta",
		claims: tara.PlatformClaims{Hosts: []string{"clinic.example"}},
	}
	_, err = New(Options{
		Broker:   broker,
		Store:    s,
		Services: []service.Provider{alpha, duplicate},
		Clock:    fakeportal.NewFakeClock(tokenTestNow),
		Hosts:    []string{"127.0.0.1:8787"},
	})
	if err == nil {
		t.Error("New accepted duplicate platform host claims")
	}
}

// careRaceBroker wraps a broker and lets a test change the target principal at
// a chosen point of the status and actor snapshot reads.
type careRaceBroker struct {
	tara.Broker
	mu          sync.Mutex
	statusCalls int
	onStatus    func(call int)
	onActors    func()
}

func (b *careRaceBroker) Status(service string) (tara.Status, error) {
	st, err := b.Broker.Status(service)
	b.mu.Lock()
	b.statusCalls++
	call := b.statusCalls
	b.mu.Unlock()
	if b.onStatus != nil {
		b.onStatus(call)
	}
	return st, err
}

func (b *careRaceBroker) Actors(service string) ([]tara.KnownActor, error) {
	actors, err := b.Broker.Actors(service)
	if b.onActors != nil {
		b.onActors()
	}
	return actors, err
}

// TestCareTargetPrincipalRace: a principal change during the cached actor
// snapshot yields no granted tools, so one person's roster is never reported
// under another principal.
func TestCareTargetPrincipalRace(t *testing.T) {
	s := openTestStore(t)
	seedCareService(t, s, "health", careParentCode, careChildCode)
	parentID := rulePersonID(t, s, careParentCode)
	childID := rulePersonID(t, s, careChildCode)
	seedCareService(t, s, "clinic", careParentCode, careChildCode)

	plugin := carePlugin{
		name:   "clinic",
		title:  "Clinic",
		claims: tara.PlatformClaims{Hosts: []string{"clinic.example"}},
		tools:  careToolDefs(careTool{Name: "conversations"}),
	}
	route := []careRoute{{Host: "clinic.example"}}
	childAgent := agentWithGrants(store.Grant{
		Service: "clinic", PrincipalID: careParentCode, ActorID: careChildCode,
	})
	parentAgent := agentWithGrants(store.Grant{
		Service: "clinic", PrincipalID: careParentCode, ActorID: careParentCode,
	})
	parentActor := &tara.Actor{ID: careParentCode, Name: "Parent", Kind: "person", Relation: "SELF"}
	otherActor := &tara.Actor{ID: careOtherCode, Name: "Other", Kind: "person", Relation: "SELF"}
	actors := []tara.KnownActor{
		{Actor: tara.Actor{ID: careParentCode, Name: "Parent", Kind: "person", Relation: "SELF"}, Switchable: tara.SwitchYes},
		{Actor: tara.Actor{ID: careChildCode, Name: "Child", Kind: "person", Relation: "CHILD1"}, Switchable: tara.SwitchYes},
	}

	// Baseline: without a race both fixtures do grant their tools.
	plain := taratest.NewFakeBroker(taratest.FakeService{
		Name: "clinic", Title: "Clinic", State: tara.StateConnected,
		Principal: parentActor, Actors: actors,
	})
	plainRouter := newCareRouter(t, plain, s, plugin)
	baseline, err := plainRouter.careTargets(childAgent, childID, route)
	if err != nil {
		t.Fatalf("baseline child: careTargets: %v", err)
	}
	if len(baseline) != 1 {
		t.Fatalf("baseline child: careTargets returned %d targets, want 1", len(baseline))
	}
	expectCareTools(t, "baseline child", baseline[0].GrantedTools, careTool{Name: "conversations"})
	baselineSelf, err := plainRouter.careTargets(parentAgent, parentID, route)
	if err != nil {
		t.Fatalf("baseline self: careTargets: %v", err)
	}
	if len(baselineSelf) != 1 {
		t.Fatalf("baseline self: careTargets returned %d targets, want 1", len(baselineSelf))
	}
	expectCareTools(t, "baseline self", baselineSelf[0].GrantedTools, careTool{Name: "conversations"})

	// Race one: the principal changes right after the actor snapshot was read.
	baseChild := taratest.NewFakeBroker(taratest.FakeService{
		Name: "clinic", Title: "Clinic", State: tara.StateConnected,
		Principal: parentActor, Actors: actors,
	})
	raceChild := &careRaceBroker{
		Broker: baseChild,
		onActors: func() {
			baseChild.SetStatus(tara.Status{
				Service: "clinic", State: tara.StateConnected, Principal: otherActor,
			})
			baseChild.SetActors("clinic", []tara.KnownActor{
				{Actor: tara.Actor{ID: careOtherCode, Name: "Other", Kind: "person", Relation: "SELF"}, Switchable: tara.SwitchYes},
			})
		},
	}
	childRouter := newCareRouter(t, raceChild, s, plugin)
	afterChild, err := childRouter.careTargets(childAgent, childID, route)
	if err != nil {
		t.Fatalf("race child: careTargets: %v", err)
	}
	if len(afterChild) != 1 {
		t.Fatalf("race child: careTargets returned %d targets, want 1", len(afterChild))
	}
	if afterChild[0].Match != "matched" || afterChild[0].PluginID != "clinic" {
		t.Errorf("race child: got match=%q plugin=%q, want matched clinic",
			afterChild[0].Match, afterChild[0].PluginID)
	}
	expectCareTools(t, "principal changed after actor snapshot", afterChild[0].GrantedTools)

	// Race two: the principal changes right after the first status read.
	baseSelf := taratest.NewFakeBroker(taratest.FakeService{
		Name: "clinic", Title: "Clinic", State: tara.StateConnected,
		Principal: parentActor, Actors: actors,
	})
	raceSelf := &careRaceBroker{
		Broker: baseSelf,
		onStatus: func(call int) {
			if call == 1 {
				baseSelf.SetStatus(tara.Status{
					Service: "clinic", State: tara.StateConnected, Principal: otherActor,
				})
			}
		},
	}
	selfRouter := newCareRouter(t, raceSelf, s, plugin)
	afterSelf, err := selfRouter.careTargets(parentAgent, parentID, route)
	if err != nil {
		t.Fatalf("race self: careTargets: %v", err)
	}
	if len(afterSelf) != 1 {
		t.Fatalf("race self: careTargets returned %d targets, want 1", len(afterSelf))
	}
	if afterSelf[0].Match != "matched" || afterSelf[0].PluginID != "clinic" {
		t.Errorf("race self: got match=%q plugin=%q, want matched clinic",
			afterSelf[0].Match, afterSelf[0].PluginID)
	}
	expectCareTools(t, "principal changed after first status", afterSelf[0].GrantedTools)

	// Race three: an A -> B -> A transition around the actor snapshot must not
	// accept B's cached roster under principal A, even though the status
	// principal reads A again before the recheck.
	baseABA := taratest.NewFakeBroker(taratest.FakeService{
		Name: "clinic", Title: "Clinic", State: tara.StateConnected,
		Principal: parentActor, Actors: actors,
	})
	otherActors := []tara.KnownActor{
		{Actor: tara.Actor{ID: careOtherCode, Name: "Other", Kind: "person", Relation: "SELF"}, Switchable: tara.SwitchYes},
		{Actor: tara.Actor{ID: careChildCode, Name: "Child", Kind: "person", Relation: "CHILD1"}, Switchable: tara.SwitchYes},
	}
	raceABA := &careRaceBroker{
		Broker: baseABA,
		onStatus: func(call int) {
			if call == 1 {
				baseABA.SetStatus(tara.Status{
					Service: "clinic", State: tara.StateConnected, Principal: otherActor,
				})
				baseABA.SetActors("clinic", otherActors)
			}
		},
		onActors: func() {
			baseABA.SetStatus(tara.Status{
				Service: "clinic", State: tara.StateConnected, Principal: parentActor,
			})
			baseABA.SetActors("clinic", actors)
		},
	}
	abaRouter := newCareRouter(t, raceABA, s, plugin)
	afterABA, err := abaRouter.careTargets(childAgent, childID, route)
	if err != nil {
		t.Fatalf("race A-B-A: careTargets: %v", err)
	}
	if len(afterABA) != 1 {
		t.Fatalf("race A-B-A: careTargets returned %d targets, want 1", len(afterABA))
	}
	if afterABA[0].Match != "matched" || afterABA[0].PluginID != "clinic" {
		t.Errorf("race A-B-A: got match=%q plugin=%q, want matched clinic",
			afterABA[0].Match, afterABA[0].PluginID)
	}
	expectCareTools(t, "foreign roster during A-B-A transition", afterABA[0].GrantedTools)
}
