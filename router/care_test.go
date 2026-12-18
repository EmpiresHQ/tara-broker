package router

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/services/health"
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

// --- Stored care_team read tests (E19-T10j) ---

// careEntryJSON is the stored care route shape of contracts section 11 as the
// tests decode it from the call answer. It is local to the tests so the tests
// assert the wire shape rather than a private implementation struct.
type careEntryJSON struct {
	Source string `json:"source"`
	GP     struct {
		Code string `json:"code"`
		Name string `json:"name"`
		List string `json:"list"`
	} `json:"gp"`
	Practice struct {
		RegCode string `json:"reg_code"`
		Name    string `json:"name"`
	} `json:"practice"`
	Platform struct {
		Code string `json:"code"`
		Name string `json:"name"`
		Host string `json:"host"`
	} `json:"platform"`
	ValidFrom    int64      `json:"valid_from"`
	ValidTo      *int64     `json:"valid_to"`
	FirstSeen    int64      `json:"first_seen"`
	LastSeen     int64      `json:"last_seen"`
	Match        string     `json:"match"`
	MatchedBy    string     `json:"matched_by"`
	PluginID     string     `json:"plugin_id"`
	Enabled      *bool      `json:"enabled"`
	Connected    *bool      `json:"connected"`
	Message      string     `json:"message"`
	GrantedTools []careTool `json:"granted_tools"`
}

// careTeamJSON is the stored care_team result shape of contracts section 11.
type careTeamJSON struct {
	Current       *careEntryJSON  `json:"current"`
	LastCheckedAt *int64          `json:"last_checked_at"`
	ChangedAt     *int64          `json:"changed_at"`
	StaleHint     bool            `json:"stale_hint"`
	Previous      []careEntryJSON `json:"previous"`
	Complete      bool            `json:"complete"`
	NextBefore    *int64          `json:"next_before"`
}

// careTeamActors is the cached source roster of the stored care tests: the
// principal and one represented child.
func careTeamActors() []tara.KnownActor {
	return []tara.KnownActor{
		{Actor: tara.Actor{ID: careParentCode, Name: "Care Person", Kind: "person", Relation: "SELF"}, Switchable: tara.SwitchYes},
		{Actor: tara.Actor{ID: careChildCode, Name: "Child", Kind: "person", Relation: "CHILD1"}, Switchable: tara.SwitchYes},
	}
}

// newCareTeamBroker builds the fake broker of the stored care tests for the
// health service in the given state.
func newCareTeamBroker(state tara.State) *taratest.FakeBroker {
	return taratest.NewFakeBroker(taratest.FakeService{
		Name:      "health",
		Title:     "Terviseportaal",
		State:     state,
		Principal: &tara.Actor{ID: careParentCode, Name: "Care Person", Kind: "person", Relation: "SELF"},
		Actors:    careTeamActors(),
	})
}

// recordCareForTest records one verified care observation and fails on error
// without printing identity values.
func recordCareForTest(t *testing.T, s *store.Store, actorID, gp, gpName, gpList, reg, practiceName, pCode, pName, pHost string, at int64) {
	t.Helper()
	err := s.RecordCare("health", careParentCode, actorID, store.CareRecord{
		GPCode:       gp,
		GPName:       gpName,
		GPList:       gpList,
		PracticeReg:  reg,
		PracticeName: practiceName,
		PlatformCode: pCode,
		PlatformName: pName,
		PlatformHost: pHost,
	}, at)
	if err != nil {
		t.Fatalf("RecordCare failed: %v", err)
	}
}

// decodeCareAnswer decodes the standard subject/data envelope of a successful
// stored care_team call. It never reports an identity value.
func decodeCareAnswer(t *testing.T, res *mcp.CallToolResult) (subjectID, subjectName string, data careTeamJSON) {
	t.Helper()
	if res.IsError {
		t.Fatalf("the stored care_team call answered an error: %s", resultText(t, res))
	}
	var env struct {
		Subject struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"subject"`
		Data careTeamJSON `json:"data"`
	}
	if err := json.Unmarshal([]byte(resultText(t, res)), &env); err != nil {
		t.Fatalf("the call answer is not the subject/data envelope: %v", err)
	}
	return env.Subject.ID, env.Subject.Name, env.Data
}

// requireCareCallError checks a refused stored care_team call by code and a
// fixed message suffix without printing any identity value.
func requireCareCallError(t *testing.T, res *mcp.CallToolResult, code tara.Code, message string) {
	t.Helper()
	if !res.IsError {
		t.Fatalf("the call answered data, want code %q", code)
	}
	text := resultText(t, res)
	if want := string(code) + ": " + message; text != want {
		t.Errorf("the refusal is %q, want %q", text, want)
	}
}

// requireNoBrokerRuns fails when the broker was asked to run any operation or
// start any login.
func requireNoBrokerRuns(t *testing.T, b *taratest.FakeBroker) {
	t.Helper()
	for _, c := range b.Calls() {
		switch c.Method {
		case "Run", "BeginLogin", "Rediscover", "CancelLogin", "CancelAttempt", "ClaimBrowser", "SubmitBrowser":
			t.Errorf("the stored read called broker method %q, want none", c.Method)
		}
	}
}

func sameInt64PtrValue(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func sameBoolPtrValue(a, b *bool) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// expectCareEntry compares every field of one projected care entry. Failure
// messages name fields and values only, never a whole struct or an identity.
func expectCareEntry(t *testing.T, what string, got, want careEntryJSON) {
	t.Helper()
	if got.Source != want.Source {
		t.Errorf("%s: source = %q, want %q", what, got.Source, want.Source)
	}
	if got.GP.Code != want.GP.Code {
		t.Errorf("%s: gp.code = %q, want %q", what, got.GP.Code, want.GP.Code)
	}
	if got.GP.Name != want.GP.Name {
		t.Errorf("%s: gp.name = %q, want %q", what, got.GP.Name, want.GP.Name)
	}
	if got.GP.List != want.GP.List {
		t.Errorf("%s: gp.list = %q, want %q", what, got.GP.List, want.GP.List)
	}
	if got.Practice.RegCode != want.Practice.RegCode {
		t.Errorf("%s: practice.reg_code = %q, want %q", what, got.Practice.RegCode, want.Practice.RegCode)
	}
	if got.Practice.Name != want.Practice.Name {
		t.Errorf("%s: practice.name = %q, want %q", what, got.Practice.Name, want.Practice.Name)
	}
	if got.Platform.Code != want.Platform.Code {
		t.Errorf("%s: platform.code = %q, want %q", what, got.Platform.Code, want.Platform.Code)
	}
	if got.Platform.Name != want.Platform.Name {
		t.Errorf("%s: platform.name = %q, want %q", what, got.Platform.Name, want.Platform.Name)
	}
	if got.Platform.Host != want.Platform.Host {
		t.Errorf("%s: platform.host = %q, want %q", what, got.Platform.Host, want.Platform.Host)
	}
	if got.ValidFrom != want.ValidFrom {
		t.Errorf("%s: valid_from = %d, want %d", what, got.ValidFrom, want.ValidFrom)
	}
	if !sameInt64PtrValue(got.ValidTo, want.ValidTo) {
		t.Errorf("%s: valid_to differs from the expected value", what)
	}
	if got.FirstSeen != want.FirstSeen {
		t.Errorf("%s: first_seen = %d, want %d", what, got.FirstSeen, want.FirstSeen)
	}
	if got.LastSeen != want.LastSeen {
		t.Errorf("%s: last_seen = %d, want %d", what, got.LastSeen, want.LastSeen)
	}
	if got.Match != want.Match {
		t.Errorf("%s: match = %q, want %q", what, got.Match, want.Match)
	}
	if got.MatchedBy != want.MatchedBy {
		t.Errorf("%s: matched_by = %q, want %q", what, got.MatchedBy, want.MatchedBy)
	}
	if got.PluginID != want.PluginID {
		t.Errorf("%s: plugin_id = %q, want %q", what, got.PluginID, want.PluginID)
	}
	if !sameBoolPtrValue(got.Enabled, want.Enabled) {
		t.Errorf("%s: enabled differs from the expected value", what)
	}
	if !sameBoolPtrValue(got.Connected, want.Connected) {
		t.Errorf("%s: connected differs from the expected value", what)
	}
	if got.Message != want.Message {
		t.Errorf("%s: message = %q, want %q", what, got.Message, want.Message)
	}
	expectCareTools(t, what, got.GrantedTools, want.GrantedTools...)
}

func careBoolPtr(v bool) *bool { return &v }

func careInt64Ptr(v int64) *int64 { return &v }

// TestCareTeamHistory: stored history pages old routes with the exact
// assignment and route timestamps, the current route on every page, and the
// target platform projection for each route.
func TestCareTeamHistory(t *testing.T) {
	base := tokenTestNow.Unix() - 60*24*3600
	t1 := base
	t2 := base + 3600
	t3 := base + 7200
	t4 := base + 10800

	clinic := carePlugin{
		name:   "clinic",
		title:  "Clinic",
		claims: tara.PlatformClaims{Hosts: []string{"clinic.example"}},
		tools:  careToolDefs(careTool{Name: "conversations"}),
	}
	broker := taratest.NewFakeBroker(
		taratest.FakeService{
			Name:      "health",
			Title:     "Terviseportaal",
			State:     tara.StateConnected,
			Principal: &tara.Actor{ID: careParentCode, Name: "Care Person", Kind: "person", Relation: "SELF"},
			Actors:    careTeamActors(),
		},
		taratest.FakeService{
			Name:      "clinic",
			Title:     "Clinic",
			State:     tara.StateConnected,
			Principal: &tara.Actor{ID: careParentCode, Name: "Care Person", Kind: "person", Relation: "SELF"},
			Actors: []tara.KnownActor{{
				Actor:      tara.Actor{ID: careParentCode, Name: "Care Person", Kind: "person", Relation: "SELF"},
				Switchable: tara.SwitchYes,
			}},
		},
	)
	providers := []service.Provider{health.New(health.Options{}), clinic}
	f := newMetaFixtureWithSetup(t, broker, providers, func(s *store.Store) []store.Grant {
		seedCareService(t, s, "health", careParentCode, careChildCode)
		seedCareService(t, s, "clinic", careParentCode)
		recordCareForTest(t, s, careParentCode,
			"GP-H1", "Doctor One", "List One", "00000001", "Clinic One",
			"PC1", "Platform One", "clinic.example", t1)
		recordCareForTest(t, s, careParentCode,
			"GP-H1", "Doctor One", "List One", "00000002", "Clinic Two",
			"PC2", "Platform Two", "other.example", t2)
		recordCareForTest(t, s, careParentCode,
			"GP-H2", "Doctor Two", "List Two", "00000003", "Clinic Three",
			"PC3", "Platform Three", "clinic.example", t3)
		recordCareForTest(t, s, careParentCode,
			"GP-H2", "Doctor Two", "List Two", "00000004", "Clinic Four",
			"PC4", "Platform Four", "clinic.example", t4)
		return []store.Grant{
			{Service: "health", PrincipalID: careParentCode, ActorID: careParentCode},
			{Service: "clinic", PrincipalID: careParentCode, ActorID: careParentCode,
				Tools: []store.ToolAccess{{Name: "conversations"}}},
		}
	})

	// Current route projection and the first page of previous routes.
	res := f.call(toolCall, callPayload("health", "care_team", map[string]any{"limit": 2}, ""))
	subjID, subjName, page := decodeCareAnswer(t, res)
	if subjID != careParentCode {
		t.Errorf("the subject is not the logged-in principal")
	}
	if subjName != "Care Person" {
		t.Errorf("subject name = %q, want %q", subjName, "Care Person")
	}
	if page.Current == nil {
		t.Fatal("current is null, want the latest care route")
	}
	wantCurrent := careEntryJSON{
		Source: "health",
		Match:  "matched", MatchedBy: "host", PluginID: "clinic",
		Enabled: careBoolPtr(true), Connected: careBoolPtr(true),
		ValidFrom: t3, ValidTo: nil, FirstSeen: t4, LastSeen: t4,
		GrantedTools: []careTool{{Name: "conversations"}},
	}
	wantCurrent.GP.Code, wantCurrent.GP.Name, wantCurrent.GP.List = "GP-H2", "Doctor Two", "List Two"
	wantCurrent.Practice.RegCode, wantCurrent.Practice.Name = "00000004", "Clinic Four"
	wantCurrent.Platform.Code, wantCurrent.Platform.Name, wantCurrent.Platform.Host = "PC4", "Platform Four", "clinic.example"
	expectCareEntry(t, "current route", *page.Current, wantCurrent)
	if !sameInt64PtrValue(page.LastCheckedAt, careInt64Ptr(t4)) {
		t.Errorf("last_checked_at is not the latest check time")
	}
	if !sameInt64PtrValue(page.ChangedAt, careInt64Ptr(t3)) {
		t.Errorf("changed_at is not the GP change detection time")
	}
	if page.StaleHint {
		t.Error("stale_hint = true, want false")
	}
	if len(page.Previous) != 2 {
		t.Fatalf("the first page has %d previous routes, want 2", len(page.Previous))
	}
	wantPrev0 := careEntryJSON{
		Source: "health",
		Match:  "matched", MatchedBy: "host", PluginID: "clinic",
		Enabled: careBoolPtr(true), Connected: careBoolPtr(true),
		ValidFrom: t3, ValidTo: nil, FirstSeen: t3, LastSeen: t3,
		GrantedTools: []careTool{{Name: "conversations"}},
	}
	wantPrev0.GP.Code, wantPrev0.GP.Name, wantPrev0.GP.List = "GP-H2", "Doctor Two", "List Two"
	wantPrev0.Practice.RegCode, wantPrev0.Practice.Name = "00000003", "Clinic Three"
	wantPrev0.Platform.Code, wantPrev0.Platform.Name, wantPrev0.Platform.Host = "PC3", "Platform Three", "clinic.example"
	expectCareEntry(t, "previous route 0", page.Previous[0], wantPrev0)

	wantPrev1 := careEntryJSON{
		Source: "health",
		Match:  "unknown", MatchedBy: "none", PluginID: "",
		Message:   "platform unknown to the broker",
		ValidFrom: t1, ValidTo: careInt64Ptr(t2), FirstSeen: t2, LastSeen: t2,
		GrantedTools: nil,
	}
	wantPrev1.GP.Code, wantPrev1.GP.Name, wantPrev1.GP.List = "GP-H1", "Doctor One", "List One"
	wantPrev1.Practice.RegCode, wantPrev1.Practice.Name = "00000002", "Clinic Two"
	wantPrev1.Platform.Code, wantPrev1.Platform.Name, wantPrev1.Platform.Host = "PC2", "Platform Two", "other.example"
	expectCareEntry(t, "previous route 1", page.Previous[1], wantPrev1)

	if page.Complete {
		t.Error("complete = true, want false while older history exists")
	}
	if page.NextBefore == nil || *page.NextBefore <= 0 {
		t.Fatal("next_before is missing, want the cursor of the older history")
	}
	cursor := *page.NextBefore

	// The second page repeats the current route and returns the last old route.
	res = f.call(toolCall, callPayload("health", "care_team",
		map[string]any{"before": cursor, "limit": 2}, ""))
	_, _, page2 := decodeCareAnswer(t, res)
	if page2.Current == nil {
		t.Fatal("the second page dropped the current route")
	}
	expectCareEntry(t, "current route on the second page", *page2.Current, wantCurrent)
	if !sameInt64PtrValue(page2.LastCheckedAt, careInt64Ptr(t4)) {
		t.Errorf("the second page lost last_checked_at")
	}
	if len(page2.Previous) != 1 {
		t.Fatalf("the second page has %d previous routes, want 1", len(page2.Previous))
	}
	wantOldest := careEntryJSON{
		Source: "health",
		Match:  "matched", MatchedBy: "host", PluginID: "clinic",
		Enabled: careBoolPtr(true), Connected: careBoolPtr(true),
		ValidFrom: t1, ValidTo: careInt64Ptr(t2), FirstSeen: t1, LastSeen: t1,
		GrantedTools: []careTool{{Name: "conversations"}},
	}
	wantOldest.GP.Code, wantOldest.GP.Name, wantOldest.GP.List = "GP-H1", "Doctor One", "List One"
	wantOldest.Practice.RegCode, wantOldest.Practice.Name = "00000001", "Clinic One"
	wantOldest.Platform.Code, wantOldest.Platform.Name, wantOldest.Platform.Host = "PC1", "Platform One", "clinic.example"
	expectCareEntry(t, "oldest previous route", page2.Previous[0], wantOldest)
	if !page2.Complete {
		t.Error("complete on the last page = false, want true")
	}
	if page2.NextBefore != nil {
		t.Error("next_before on the last page is present, want omitted")
	}

	// A stale hint is advisory only: it is reported without changing the GP,
	// route or check time and without any portal operation.
	personID, err := f.s.LoginPerson("health", careParentCode)
	if err != nil {
		t.Fatalf("LoginPerson failed: %v", err)
	}
	stored, err := f.s.CareHistory(personID, "health", 0, 5)
	if err != nil || stored.Current == nil {
		t.Fatalf("CareHistory did not return the current stored route")
	}
	if err := f.s.ApplyPracticeEvidence(store.PracticeCheck{
		PersonID: personID, AssignmentID: stored.Current.AssignmentID,
		RouteID: stored.Current.RouteID, CheckSeq: stored.Current.CheckSeq,
		Service: "clinic", LocalPractice: "L-CLINIC", PracticeReg: "99999999",
	}); err != nil {
		t.Fatalf("ApplyPracticeEvidence failed: %v", err)
	}
	res = f.call(toolCall, callPayload("health", "care_team", map[string]any{"limit": 1}, ""))
	_, _, hinted := decodeCareAnswer(t, res)
	if !hinted.StaleHint {
		t.Error("stale_hint = false, want true for the flagged route")
	}
	if hinted.Current == nil || hinted.Current.GP.Code != "GP-H2" {
		t.Error("the stale hint changed the current GP")
	}
	if !sameInt64PtrValue(hinted.LastCheckedAt, careInt64Ptr(t4)) {
		t.Error("the stale hint changed last_checked_at")
	}
	requireNoBrokerRuns(t, broker)
}

// revokeOnStatusBroker wraps the fake broker and revokes one token on the
// N-th Status call. The stored read must reload the token before delivery, so
// a revocation after admission cannot leak data.
type revokeOnStatusBroker struct {
	*taratest.FakeBroker
	mu       sync.Mutex
	s        *store.Store
	tokenID  int64
	at       int64
	revokeAt int
	statuses int
	armed    bool
	revoked  bool
}

func (b *revokeOnStatusBroker) Status(service string) (tara.Status, error) {
	st, err := b.FakeBroker.Status(service)
	b.mu.Lock()
	var revoke bool
	if b.armed {
		b.statuses++
		if !b.revoked && b.statuses == b.revokeAt {
			revoke = true
			b.revoked = true
		}
	}
	s, id, at := b.s, b.tokenID, b.at
	b.mu.Unlock()
	if revoke {
		_ = s.RevokeToken(id, at, nil)
	}
	return st, err
}

func (b *revokeOnStatusBroker) arm(s *store.Store, tokenID, at int64, revokeAt int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.s, b.tokenID, b.at = s, tokenID, at
	b.revokeAt = revokeAt
	b.statuses = 0
	b.revoked = false
	b.armed = true
}

// TestCareTeamGrantIsolation: only an independently granted read of care_team
// under the current verified source principal and actor reaches the stored
// history. Profile-only, stale principal, self under a child-only grant, a
// revoked token and a write-only sibling tool are all refused, and a child-only
// grant reads only the child.
func TestCareTeamGrantIsolation(t *testing.T) {
	providers := []service.Provider{health.New(health.Options{})}
	atParent := tokenTestNow.Unix() - 7200
	atChild := tokenTestNow.Unix() - 3600

	t.Run("profile only", func(t *testing.T) {
		broker := newCareTeamBroker(tara.StateConnected)
		f := newMetaFixtureWithSetup(t, broker, providers, func(s *store.Store) []store.Grant {
			seedCareService(t, s, "health", careParentCode, careChildCode)
			recordCareForTest(t, s, careParentCode, "GP-P", "GP Parent", "List", "00000001", "Clinic", "PC", "Platform", "clinic.example", atParent)
			return []store.Grant{{
				Service: "health", PrincipalID: careParentCode, ActorID: careParentCode,
				Tools: []store.ToolAccess{{Name: "profile"}},
			}}
		})
		res := f.call(toolCall, callPayload("health", "care_team", nil, ""))
		requireCareCallError(t, res, tara.CodeDenied, "this token may not use this tool")
		requireNoBrokerRuns(t, broker)
	})

	t.Run("stale principal", func(t *testing.T) {
		broker := taratest.NewFakeBroker(taratest.FakeService{
			Name:      "health",
			Title:     "Terviseportaal",
			State:     tara.StateConnected,
			Principal: &tara.Actor{ID: careOtherCode, Name: "Other", Kind: "person", Relation: "SELF"},
			Actors: []tara.KnownActor{{
				Actor:      tara.Actor{ID: careOtherCode, Name: "Other", Kind: "person", Relation: "SELF"},
				Switchable: tara.SwitchYes,
			}},
		})
		f := newMetaFixtureWithSetup(t, broker, providers, func(s *store.Store) []store.Grant {
			seedCareService(t, s, "health", careParentCode, careChildCode)
			recordCareForTest(t, s, careParentCode, "GP-P", "GP Parent", "List", "00000001", "Clinic", "PC", "Platform", "clinic.example", atParent)
			return []store.Grant{{
				Service: "health", PrincipalID: careOtherCode, ActorID: careOtherCode,
			}}
		})
		res := f.call(toolCall, callPayload("health", "care_team", nil, ""))
		requireCareCallError(t, res, tara.CodeDenied, "not allowed to act as this identity")
		requireNoBrokerRuns(t, broker)
	})

	t.Run("child only", func(t *testing.T) {
		broker := newCareTeamBroker(tara.StateConnected)
		f := newMetaFixtureWithSetup(t, broker, providers, func(s *store.Store) []store.Grant {
			seedCareService(t, s, "health", careParentCode, careChildCode)
			recordCareForTest(t, s, careParentCode, "GP-PARENT", "GP Parent", "List", "00000001", "Clinic", "PC", "Platform", "clinic.example", atParent)
			recordCareForTest(t, s, careChildCode, "GP-CHILD", "GP Child", "Child List", "00000002", "Child Clinic", "PCC", "Child Platform", "child.example", atChild)
			return []store.Grant{{
				Service: "health", PrincipalID: careParentCode, ActorID: careChildCode,
			}}
		})
		// The child-only token cannot read the principal's own history.
		res := f.call(toolCall, callPayload("health", "care_team", nil, ""))
		requireCareCallError(t, res, tara.CodeDenied, "not allowed to act as this identity")

		// It can read the child's own history, and no one else's.
		res = f.call(toolCall, callPayload("health", "care_team", nil, careChildCode))
		subjID, subjName, page := decodeCareAnswer(t, res)
		if subjID != careChildCode {
			t.Errorf("the subject is not the granted child")
		}
		if subjName != "Child" {
			t.Errorf("subject name = %q, want %q", subjName, "Child")
		}
		if page.Current == nil {
			t.Fatal("current is null, want the child's stored route")
		}
		if page.Current.GP.Code != "GP-CHILD" {
			t.Errorf("current gp.code = %q, want %q", page.Current.GP.Code, "GP-CHILD")
		}
		if !sameInt64PtrValue(page.LastCheckedAt, careInt64Ptr(atChild)) {
			t.Errorf("last_checked_at is not the child's check time")
		}
		requireNoBrokerRuns(t, broker)
	})

	t.Run("revocation", func(t *testing.T) {
		base := newCareTeamBroker(tara.StateConnected)
		broker := &revokeOnStatusBroker{FakeBroker: base}
		f := newMetaFixtureWithSetup(t, broker, providers, func(s *store.Store) []store.Grant {
			seedCareService(t, s, "health", careParentCode, careChildCode)
			recordCareForTest(t, s, careParentCode, "GP-P", "GP Parent", "List", "00000001", "Clinic", "PC", "Platform", "clinic.example", atParent)
			return []store.Grant{{
				Service: "health", PrincipalID: careParentCode, ActorID: careParentCode,
			}}
		})
		tok, err := f.s.FindToken(tara.HashAgentToken(f.token))
		if err != nil {
			t.Fatalf("FindToken of the fixture token failed")
		}
		// The second Status read is inside the stored read's source snapshot,
		// after authentication and the normal source checks.
		broker.arm(f.s, tok.ID, tokenTestNow.Unix(), 2)
		res := f.call(toolCall, callPayload("health", "care_team", nil, ""))
		requireCareCallError(t, res, tara.CodeDenied, "not allowed to use this token")
		broker.mu.Lock()
		revoked := broker.revoked
		broker.mu.Unlock()
		if !revoked {
			t.Fatal("the test never revoked the token during the call")
		}
		requireNoBrokerRuns(t, base)
	})

	t.Run("revocation during final snapshot", func(t *testing.T) {
		base := newCareTeamBroker(tara.StateConnected)
		broker := &revokeOnStatusBroker{FakeBroker: base}
		f := newMetaFixtureWithSetup(t, broker, providers, func(s *store.Store) []store.Grant {
			seedCareService(t, s, "health", careParentCode, careChildCode)
			recordCareForTest(t, s, careParentCode, "GP-P", "GP Parent", "List", "00000001", "Clinic", "PC", "Platform", "clinic.example", atParent)
			return []store.Grant{{
				Service: "health", PrincipalID: careParentCode, ActorID: careParentCode,
			}}
		})
		tok, err := f.s.FindToken(tara.HashAgentToken(f.token))
		if err != nil {
			t.Fatalf("FindToken of the fixture token failed")
		}
		// The sixth Status read is the final source snapshot before delivery.
		broker.arm(f.s, tok.ID, tokenTestNow.Unix(), 6)
		res := f.call(toolCall, callPayload("health", "care_team", nil, ""))
		requireCareCallError(t, res, tara.CodeDenied, "not allowed to use this token")
		broker.mu.Lock()
		revoked := broker.revoked
		broker.mu.Unlock()
		if !revoked {
			t.Fatal("the test never revoked the token on the sixth status read")
		}
		requireNoBrokerRuns(t, base)
	})

	t.Run("write-only sibling", func(t *testing.T) {
		broker := newCareTeamBroker(tara.StateConnected)
		f := newMetaFixtureWithSetup(t, broker, providers, func(s *store.Store) []store.Grant {
			seedCareService(t, s, "health", careParentCode, careChildCode)
			recordCareForTest(t, s, careParentCode, "GP-P", "GP Parent", "List", "00000001", "Clinic", "PC", "Platform", "clinic.example", atParent)
			return []store.Grant{{
				Service: "health", PrincipalID: careParentCode, ActorID: careParentCode,
				Tools: []store.ToolAccess{{Name: "send", Write: true}},
			}}
		})
		res := f.call(toolCall, callPayload("health", "care_team", nil, ""))
		requireCareCallError(t, res, tara.CodeDenied, "this token may not use this tool")
		requireNoBrokerRuns(t, broker)
	})
}

// TestCareTeamAudit: a stored care_team call writes one complete call row with
// opaque person references and no care body, GP, practice, platform or raw
// personal code in any audit column.
func TestCareTeamAudit(t *testing.T) {
	marker := "AUDIT-CARE-MARKER-7f3a"
	atParent := tokenTestNow.Unix() - 1800
	atChild := tokenTestNow.Unix() - 900
	broker := newCareTeamBroker(tara.StateConnected)
	f := newMetaFixtureWithSetup(t, broker, []service.Provider{health.New(health.Options{})}, func(s *store.Store) []store.Grant {
		seedCareService(t, s, "health", careParentCode, careChildCode)
		recordCareForTest(t, s, careParentCode,
			"GP-"+marker, "GP "+marker, "List "+marker, "00000007", "Practice "+marker,
			"PC-"+marker, "Platform "+marker, "audit.example", atParent)
		recordCareForTest(t, s, careChildCode,
			"GC-"+marker, "GP Child "+marker, "List "+marker, "00000008", "Child Practice "+marker,
			"PC2-"+marker, "Child Platform "+marker, "child-audit.example", atChild)
		return []store.Grant{
			{Service: "health", PrincipalID: careParentCode, ActorID: careParentCode},
			{Service: "health", PrincipalID: careParentCode, ActorID: careChildCode},
		}
	})

	// The principal's implicit self call delivers the stored body.
	res := f.call(toolCall, callPayload("health", "care_team", map[string]any{"limit": 1}, ""))
	_, _, data := decodeCareAnswer(t, res)
	if data.Current == nil {
		t.Fatal("current is null, want the stored care body delivered")
	}
	if data.Current.GP.Name != "GP "+marker {
		t.Errorf("delivered gp.name does not carry the stored body marker")
	}

	// A call as the child carries an explicit requested actor that must be
	// audited as an opaque reference too.
	res = f.call(toolCall, callPayload("health", "care_team", map[string]any{"limit": 1}, careChildCode))
	_, _, childData := decodeCareAnswer(t, res)
	if childData.Current == nil {
		t.Fatal("the child call delivered no current care body")
	}
	if childData.Current.GP.Name != "GP Child "+marker {
		t.Errorf("the child call delivered gp.name %q, want the child's stored name", childData.Current.GP.Name)
	}

	rows := f.auditRows()
	if len(rows) != 2 {
		t.Fatalf("the audit has %d rows after two calls, want exactly 2", len(rows))
	}
	for i, row := range rows {
		if row.Kind != "call" {
			t.Errorf("row %d kind = %q, want %q", i, row.Kind, "call")
		}
		if row.Agent != "laptop" {
			t.Errorf("row %d agent = %q, want %q", i, row.Agent, "laptop")
		}
		if row.Service != "health" {
			t.Errorf("row %d service = %q, want %q", i, row.Service, "health")
		}
		if row.Tool != "care_team" {
			t.Errorf("row %d tool = %q, want %q", i, row.Tool, "care_team")
		}
		if row.Outcome != "ok" {
			t.Errorf("row %d outcome = %q, want %q", i, row.Outcome, "ok")
		}
		if row.At != tokenTestNow.Unix() || row.FinishedAt != tokenTestNow.Unix() {
			t.Errorf("row %d is not finished at the injected clock time", i)
		}
		if !strings.HasPrefix(row.VerifiedActor, "person:") {
			t.Errorf("row %d verified actor is not an opaque person reference", i)
		}
		// The newest row is the explicit child call; the older one was the
		// implicit self call whose requested actor stays empty.
		if i == 0 {
			if !strings.HasPrefix(row.RequestedActor, "person:") {
				t.Errorf("row 0 requested actor is not an opaque person reference")
			}
		} else if row.RequestedActor != "" {
			t.Errorf("row 1 requested actor = %q, want empty for an implicit self call", row.RequestedActor)
		}
		joined := strings.Join([]string{
			row.Kind, row.Agent, row.Service, row.Tool,
			row.RequestedActor, row.VerifiedActor, row.Outcome,
		}, "|")
		for _, forbidden := range []string{marker, careParentCode, careChildCode} {
			if strings.Contains(joined, forbidden) {
				t.Errorf("row %d carries a body or raw identity value in an audit column", i)
			}
		}
	}
	requireNoBrokerRuns(t, broker)
}

// targetSwitchBroker changes a target service's principal right after its
// second Status read, which is the end of the initial target projection.
type targetSwitchBroker struct {
	*taratest.FakeBroker
	mu       sync.Mutex
	service  string
	switchAt int
	calls    int
	next     tara.Status
	switched bool
}

func (b *targetSwitchBroker) Status(service string) (tara.Status, error) {
	st, err := b.FakeBroker.Status(service)
	b.mu.Lock()
	doSwitch := false
	if err == nil && service == b.service {
		b.calls++
		if !b.switched && b.calls == b.switchAt {
			b.switched = true
			doSwitch = true
		}
	}
	next := b.next
	b.mu.Unlock()
	if doSwitch {
		b.FakeBroker.SetStatus(next)
	}
	return st, err
}

// TestCareTeamTargetChangeAfterProjection: a target principal change after the
// initial capability projection must not deliver stale granted tools.
func TestCareTeamTargetChangeAfterProjection(t *testing.T) {
	atOld := tokenTestNow.Unix() - 8*24*3600
	clinic := carePlugin{
		name:   "clinic",
		title:  "Clinic",
		claims: tara.PlatformClaims{Hosts: []string{"clinic.example"}},
		tools:  careToolDefs(careTool{Name: "conversations"}),
	}
	base := taratest.NewFakeBroker(
		taratest.FakeService{
			Name:      "health",
			Title:     "Terviseportaal",
			State:     tara.StateConnected,
			Principal: &tara.Actor{ID: careParentCode, Name: "Care Person", Kind: "person", Relation: "SELF"},
			Actors:    careTeamActors(),
		},
		taratest.FakeService{
			Name:      "clinic",
			Title:     "Clinic",
			State:     tara.StateConnected,
			Principal: &tara.Actor{ID: careParentCode, Name: "Care Person", Kind: "person", Relation: "SELF"},
			Actors: []tara.KnownActor{{
				Actor:      tara.Actor{ID: careParentCode, Name: "Care Person", Kind: "person", Relation: "SELF"},
				Switchable: tara.SwitchYes,
			}},
		},
	)
	broker := &targetSwitchBroker{
		FakeBroker: base,
		service:    "clinic",
		switchAt:   2,
		next: tara.Status{
			Service:   "clinic",
			Title:     "Clinic",
			State:     tara.StateConnected,
			Principal: &tara.Actor{ID: careOtherCode, Name: "Other", Kind: "person", Relation: "SELF"},
		},
	}
	providers := []service.Provider{health.New(health.Options{}), clinic}
	f := newMetaFixtureWithSetup(t, broker, providers, func(s *store.Store) []store.Grant {
		seedCareService(t, s, "health", careParentCode, careChildCode)
		seedCareService(t, s, "clinic", careParentCode)
		recordCareForTest(t, s, careParentCode, "GP-T", "GP Target", "Target List", "00000001", "Target Clinic", "PCT", "Target Platform", "clinic.example", atOld)
		return []store.Grant{
			{Service: "health", PrincipalID: careParentCode, ActorID: careParentCode},
			{Service: "clinic", PrincipalID: careParentCode, ActorID: careParentCode,
				Tools: []store.ToolAccess{{Name: "conversations"}}},
		}
	})
	res := f.call(toolCall, callPayload("health", "care_team", nil, ""))
	if !res.IsError {
		_, _, data := decodeCareAnswer(t, res)
		if data.Current == nil {
			t.Fatal("current is null, want the route or a refusal")
		}
		for _, tool := range data.Current.GrantedTools {
			if tool.Name == "conversations" {
				t.Error("the response delivered stale granted tools for the old target principal")
			}
		}
	}
	requireNoBrokerRuns(t, base)
}

// TestCareTeamBudget: the stored page respects the 2 KiB headroom under
// ResultLimit by dropping whole older routes and offering a usable next_before.
func TestCareTeamBudget(t *testing.T) {
	at := tokenTestNow.Unix() - 20*24*3600
	bigName := strings.Repeat("N", 4000)
	bigPractice := strings.Repeat("P", 2200)
	bigPlatform := strings.Repeat("Q", 2200)
	broker := newCareTeamBroker(tara.StateConnected)
	f := newMetaFixtureWithSetup(t, broker, []service.Provider{health.New(health.Options{})}, func(s *store.Store) []store.Grant {
		seedCareService(t, s, "health", careParentCode, careChildCode)
		for i := 0; i < 5; i++ {
			recordCareForTest(t, s, careParentCode,
				"GP-BIG", bigName, bigName,
				"0000001"+string(rune('0'+i)), bigPractice,
				"PC", bigPlatform, "clinic.example", at+int64(i))
		}
		return []store.Grant{{
			Service: "health", PrincipalID: careParentCode, ActorID: careParentCode,
		}}
	})
	res := f.call(toolCall, callPayload("health", "care_team", nil, ""))
	text := resultText(t, res)
	if res.IsError {
		t.Fatalf("care_team refused the large page: %s", text)
	}
	if budget := tara.ResultLimit - 2048; len(text) > budget {
		t.Errorf("the stored page is %d bytes, want at most %d", len(text), budget)
	}
	_, _, page := decodeCareAnswer(t, res)
	if page.Current == nil {
		t.Fatal("the large page dropped the current route")
	}
	if len(page.Previous) != 3 {
		t.Fatalf("the large page has %d previous routes, want 3 whole older records", len(page.Previous))
	}
	if page.Complete {
		t.Error("complete = true, want false when older records were dropped")
	}
	if page.NextBefore == nil || *page.NextBefore <= 0 {
		t.Fatal("next_before is missing after dropping older records")
	}
	cursor := *page.NextBefore
	res = f.call(toolCall, callPayload("health", "care_team", map[string]any{"before": cursor}, ""))
	_, _, nextPage := decodeCareAnswer(t, res)
	if nextPage.Current == nil {
		t.Fatal("the next page lost the current route")
	}
	if len(nextPage.Previous) != 1 {
		t.Fatalf("the next page has %d previous routes, want the one dropped route", len(nextPage.Previous))
	}
	if nextPage.Previous[0].Practice.RegCode != "00000010" {
		t.Errorf("the next page starts at the wrong old route")
	}
	if !nextPage.Complete {
		t.Error("complete on the next page = false, want true")
	}
	requireNoBrokerRuns(t, broker)
}

// --- Owner care fallback tests (E19-T10m) ---

// careEntryWire is the stored care route shape with nullable dates and the
// optional owner recorded_at field, so tests can assert exact null versus
// present values without printing identities.
type careEntryWire struct {
	Source string `json:"source"`
	GP     struct {
		Code string `json:"code"`
		Name string `json:"name"`
		List string `json:"list"`
	} `json:"gp"`
	Practice struct {
		RegCode string `json:"reg_code"`
		Name    string `json:"name"`
	} `json:"practice"`
	Platform struct {
		Code string `json:"code"`
		Name string `json:"name"`
		Host string `json:"host"`
	} `json:"platform"`
	ValidFrom    *int64     `json:"valid_from"`
	ValidTo      *int64     `json:"valid_to"`
	FirstSeen    *int64     `json:"first_seen"`
	LastSeen     *int64     `json:"last_seen"`
	RecordedAt   *int64     `json:"recorded_at"`
	Match        string     `json:"match"`
	MatchedBy    string     `json:"matched_by"`
	PluginID     string     `json:"plugin_id"`
	Enabled      *bool      `json:"enabled"`
	Connected    *bool      `json:"connected"`
	Message      string     `json:"message"`
	GrantedTools []careTool `json:"granted_tools"`
}

type careTeamWire struct {
	Current       *careEntryWire  `json:"current"`
	LastCheckedAt *int64          `json:"last_checked_at"`
	ChangedAt     *int64          `json:"changed_at"`
	StaleHint     bool            `json:"stale_hint"`
	Previous      []careEntryWire `json:"previous"`
	Complete      bool            `json:"complete"`
	NextBefore    *int64          `json:"next_before"`
}

// decodeCareWire decodes the standard subject/data envelope with nullable
// dates and never prints identity values in a failure message.
func decodeCareWire(t *testing.T, res *mcp.CallToolResult) (subjectID, subjectName string, data careTeamWire) {
	t.Helper()
	if res.IsError {
		t.Fatalf("the stored care_team call answered an error: %s", resultText(t, res))
	}
	var env struct {
		Subject struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"subject"`
		Data careTeamWire `json:"data"`
	}
	if err := json.Unmarshal([]byte(resultText(t, res)), &env); err != nil {
		t.Fatalf("the call answer is not the subject/data envelope: %v", err)
	}
	return env.Subject.ID, env.Subject.Name, env.Data
}

// requireUnknownCare checks the exact unknown-care projection of section 11.
func requireUnknownCare(t *testing.T, what string, data careTeamWire) {
	t.Helper()
	if data.Current != nil {
		t.Errorf("%s: current is present, want null", what)
	}
	if data.LastCheckedAt != nil {
		t.Errorf("%s: last_checked_at is present, want null", what)
	}
	if data.ChangedAt != nil {
		t.Errorf("%s: changed_at is present, want null", what)
	}
	if data.StaleHint {
		t.Errorf("%s: stale_hint = true, want false", what)
	}
	if len(data.Previous) != 0 {
		t.Errorf("%s: previous has %d entries, want empty", what, len(data.Previous))
	}
	if !data.Complete {
		t.Errorf("%s: complete = false, want true", what)
	}
	if data.NextBefore != nil {
		t.Errorf("%s: next_before is present, want omitted", what)
	}
}

// TestCareUnknownBeforeStatement: with no stored evidence the stored read is
// unknown and performs zero portal operations; the same holds with a confirmed
// refusal but no statement, and after a cleared tombstone. A saved statement
// makes the owner entry appear, proving the transition is real.
func TestCareUnknownBeforeStatement(t *testing.T) {
	broker := newCareTeamBroker(tara.StateConnected)
	f := newMetaFixtureWithSetup(t, broker, []service.Provider{health.New(health.Options{})},
		func(s *store.Store) []store.Grant {
			seedCareService(t, s, "health", careParentCode, careChildCode)
			return []store.Grant{{
				Service: "health", PrincipalID: careParentCode, ActorID: careParentCode,
			}}
		})

	res := f.call(toolCall, callPayload("health", "care_team", nil, ""))
	subjID, subjName, data := decodeCareWire(t, res)
	if subjID != careParentCode {
		t.Error("the subject is not the logged-in principal")
	}
	if subjName != "Care Person" {
		t.Errorf("subject name = %q, want %q", subjName, "Care Person")
	}
	requireUnknownCare(t, "no evidence", data)
	requireNoBrokerRuns(t, broker)

	ownerID, err := f.s.LoginPerson("health", careParentCode)
	if err != nil {
		t.Fatalf("LoginPerson: %v", err)
	}
	if err := f.s.RecordPractitionerRefusal(careParentCode, careParentCode, tokenTestNow.Unix()-120); err != nil {
		t.Fatalf("RecordPractitionerRefusal: %v", err)
	}
	res = f.call(toolCall, callPayload("health", "care_team", nil, ""))
	_, _, data = decodeCareWire(t, res)
	requireUnknownCare(t, "refusal before any statement", data)
	requireNoBrokerRuns(t, broker)

	if err := f.s.SaveOwnerCare(ownerID, ownerID, 0, store.CareStatement{
		GPName: "Manual GP", PracticeName: "Manual Practice",
		PlatformHost: "manual.example", RecordedAt: tokenTestNow.Unix() - 60,
	}); err != nil {
		t.Fatalf("SaveOwnerCare: %v", err)
	}
	res = f.call(toolCall, callPayload("health", "care_team", nil, ""))
	_, _, data = decodeCareWire(t, res)
	if data.Current == nil {
		t.Fatal("current is null after an owner statement, want the owner entry")
	}
	if data.Current.Source != "owner" {
		t.Errorf("source = %q, want %q", data.Current.Source, "owner")
	}
	if data.Current.GP.Name != "Manual GP" {
		t.Errorf("gp.name = %q, want %q", data.Current.GP.Name, "Manual GP")
	}
	requireNoBrokerRuns(t, broker)

	if err := f.s.SaveOwnerCare(ownerID, ownerID, 1, store.CareStatement{
		RecordedAt: tokenTestNow.Unix() - 30, Cleared: true,
	}); err != nil {
		t.Fatalf("SaveOwnerCare clear: %v", err)
	}
	res = f.call(toolCall, callPayload("health", "care_team", nil, ""))
	_, _, data = decodeCareWire(t, res)
	requireUnknownCare(t, "after a clear tombstone", data)
	requireNoBrokerRuns(t, broker)
}

// recordCareOnStatusBroker inserts one Health care observation when the
// configured service Status call occurs, simulating a concurrent Health result
// during a stored care_team read.
type recordCareOnStatusBroker struct {
	*taratest.FakeBroker
	mu             sync.Mutex
	s              *store.Store
	at             int64
	triggerService string
	triggerAt      int
	calls          int
	fired          bool
	err            error
}

func (b *recordCareOnStatusBroker) arm(s *store.Store, at int64, triggerService string, triggerAt int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.s, b.at, b.triggerService, b.triggerAt = s, at, triggerService, triggerAt
	b.calls, b.fired, b.err = 0, false, nil
}

func (b *recordCareOnStatusBroker) Status(service string) (tara.Status, error) {
	st, err := b.FakeBroker.Status(service)
	b.mu.Lock()
	fire := false
	if service == b.triggerService {
		b.calls++
		if !b.fired && b.calls == b.triggerAt {
			b.fired = true
			fire = true
		}
	}
	s, at := b.s, b.at
	b.mu.Unlock()
	if fire && s != nil {
		rerr := s.RecordCare("health", careParentCode, careParentCode, store.CareRecord{
			GPCode: "GP-RACE", GPName: "Race GP", GPList: "Race List",
			PracticeReg: "00000009", PracticeName: "Race Clinic",
			PlatformCode: "PCR", PlatformName: "Race Platform", PlatformHost: "clinic.example",
		}, at)
		b.mu.Lock()
		b.err = rerr
		b.mu.Unlock()
	}
	return st, err
}

// TestHealthBeatsManual: an eligible owner statement supplies only the
// explicitly stated names and host with a recorded_at; a later verified Health
// observation always wins with its own source and dates, creates no fabricated
// GP change and expands no privilege. A concurrent Health result wins too.
func TestHealthBeatsManual(t *testing.T) {
	clinic := carePlugin{
		name:   "clinic",
		title:  "Clinic",
		claims: tara.PlatformClaims{Hosts: []string{"clinic.example"}},
		tools:  careToolDefs(careTool{Name: "conversations"}),
	}
	providers := []service.Provider{health.New(health.Options{}), clinic}
	manualAt := tokenTestNow.Unix() - 3600
	healthAt := tokenTestNow.Unix() - 600

	setup := func(s *store.Store) []store.Grant {
		seedCareService(t, s, "health", careParentCode, careChildCode)
		seedCareService(t, s, "clinic", careParentCode, careChildCode)
		ownerID, err := s.LoginPerson("health", careParentCode)
		if err != nil {
			t.Fatalf("LoginPerson: %v", err)
		}
		if err := s.RecordPractitionerRefusal(careParentCode, careParentCode, manualAt-10); err != nil {
			t.Fatalf("RecordPractitionerRefusal: %v", err)
		}
		if err := s.SaveOwnerCare(ownerID, ownerID, 0, store.CareStatement{
			GPName: "Manual GP", PracticeName: "Manual Clinic",
			PlatformHost: "clinic.example", RecordedAt: manualAt,
		}); err != nil {
			t.Fatalf("SaveOwnerCare: %v", err)
		}
		return []store.Grant{
			{Service: "health", PrincipalID: careParentCode, ActorID: careParentCode},
			{Service: "clinic", PrincipalID: careParentCode, ActorID: careChildCode,
				Tools: []store.ToolAccess{{Name: "conversations"}}},
		}
	}

	broker := taratest.NewFakeBroker(
		taratest.FakeService{
			Name:      "health",
			Title:     "Terviseportaal",
			State:     tara.StateConnected,
			Principal: &tara.Actor{ID: careParentCode, Name: "Care Person", Kind: "person", Relation: "SELF"},
			Actors:    careTeamActors(),
		},
		taratest.FakeService{
			Name:      "clinic",
			Title:     "Clinic",
			State:     tara.StateConnected,
			Principal: &tara.Actor{ID: careParentCode, Name: "Care Person", Kind: "person", Relation: "SELF"},
			Actors:    careTeamActors(),
		},
	)
	f := newMetaFixtureWithSetup(t, broker, providers, setup)

	res := f.call(toolCall, callPayload("health", "care_team", nil, ""))
	_, _, data := decodeCareWire(t, res)
	if data.Current == nil {
		t.Fatal("manual fallback returned no current entry")
	}
	entry := data.Current
	if entry.Source != "owner" {
		t.Errorf("manual source = %q, want %q", entry.Source, "owner")
	}
	if entry.GP.Code != "" || entry.GP.Name != "Manual GP" || entry.GP.List != "" {
		t.Error("manual GP carries an inferred code or list or the wrong supplied name")
	}
	if entry.Practice.RegCode != "" || entry.Practice.Name != "Manual Clinic" {
		t.Error("manual practice carries an inferred code or the wrong supplied name")
	}
	if entry.Platform.Code != "" || entry.Platform.Name != "" || entry.Platform.Host != "clinic.example" {
		t.Error("manual platform carries inferred metadata or the wrong supplied host")
	}
	if entry.ValidFrom != nil || entry.ValidTo != nil || entry.FirstSeen != nil || entry.LastSeen != nil {
		t.Error("manual entry carries validity dates, want null")
	}
	if !sameInt64PtrValue(entry.RecordedAt, careInt64Ptr(manualAt)) {
		t.Error("manual entry does not carry recorded_at from the injected time")
	}
	if data.LastCheckedAt != nil || data.ChangedAt != nil || data.StaleHint {
		t.Error("manual fallback carries a Health check, change or hint date")
	}
	if entry.Match != "matched" || entry.MatchedBy != "host" || entry.PluginID != "clinic" {
		t.Error("manual host was not matched to the declared clinic host")
	}
	if !sameBoolPtrValue(entry.Enabled, careBoolPtr(true)) ||
		!sameBoolPtrValue(entry.Connected, careBoolPtr(true)) {
		t.Error("manual target availability is not the connected enabled clinic")
	}
	if len(entry.GrantedTools) != 0 {
		t.Error("manual fallback expanded a child grant to the parent")
	}
	if len(data.Previous) != 0 || !data.Complete || data.NextBefore != nil {
		t.Error("manual fallback has previous routes or is incomplete, want empty and complete")
	}
	ownerID, err := f.s.LoginPerson("health", careParentCode)
	if err != nil {
		t.Fatalf("LoginPerson: %v", err)
	}
	if page, err := f.s.CareHistory(ownerID, "health", 0, 5); err != nil {
		t.Fatalf("CareHistory after manual statement: %v", err)
	} else if page.Current != nil {
		t.Error("an owner statement created a verified care assignment")
	}
	requireNoBrokerRuns(t, broker)

	recordCareForTest(t, f.s, careParentCode,
		"GP-H", "Health GP", "List H", "00000001", "Health Clinic",
		"PC1", "Health Platform", "clinic.example", healthAt)
	res = f.call(toolCall, callPayload("health", "care_team", nil, ""))
	_, _, data = decodeCareWire(t, res)
	if data.Current == nil {
		t.Fatal("Health observation did not produce a current entry")
	}
	entry = data.Current
	if entry.Source != "health" {
		t.Errorf("source = %q, want %q when Health evidence exists", entry.Source, "health")
	}
	if entry.GP.Code != "GP-H" || entry.GP.Name != "Health GP" || entry.GP.List != "List H" {
		t.Error("Health GP fields do not match the verified observation")
	}
	if entry.Practice.RegCode != "00000001" || entry.Practice.Name != "Health Clinic" {
		t.Error("Health practice fields do not match the verified observation")
	}
	if entry.Platform.Code != "PC1" || entry.Platform.Name != "Health Platform" || entry.Platform.Host != "clinic.example" {
		t.Error("Health platform fields do not match the verified observation")
	}
	if !sameInt64PtrValue(entry.ValidFrom, careInt64Ptr(healthAt)) || entry.ValidTo != nil ||
		!sameInt64PtrValue(entry.FirstSeen, careInt64Ptr(healthAt)) ||
		!sameInt64PtrValue(entry.LastSeen, careInt64Ptr(healthAt)) {
		t.Error("Health validity and route dates are not the verified observation time")
	}
	if entry.RecordedAt != nil {
		t.Error("a Health entry carries recorded_at, want it absent")
	}
	if !sameInt64PtrValue(data.LastCheckedAt, careInt64Ptr(healthAt)) || data.ChangedAt != nil {
		t.Error("first Health observation has wrong last_checked_at or a fabricated GP change")
	}
	if data.StaleHint || len(data.Previous) != 0 || !data.Complete || data.NextBefore != nil {
		t.Error("Health answer has a hint, previous history or incomplete flag, want clean")
	}
	if entry.Match != "matched" || entry.MatchedBy != "host" || entry.PluginID != "clinic" ||
		len(entry.GrantedTools) != 0 {
		t.Error("Health entry changed target matching or expanded a privilege")
	}
	latest, eligible, err := f.s.OwnerCare(ownerID, ownerID)
	if err != nil {
		t.Fatalf("OwnerCare after Health observation: %v", err)
	}
	if eligible || latest.Revision != 1 || latest.Cleared {
		t.Error("the manual statement changed or stayed eligible after Health evidence")
	}
	callRows, adminRows := 0, 0
	for _, row := range f.auditRows() {
		switch row.Kind {
		case "call":
			if row.Tool == "care_team" && row.Outcome == "ok" {
				callRows++
			}
		case "admin":
			if row.Tool == "owner-care-save" {
				adminRows++
			}
		}
	}
	if callRows != 2 {
		t.Errorf("the audit has %d completed care_team calls, want 2", callRows)
	}
	if adminRows != 1 {
		t.Errorf("the audit has %d owner care admin rows, want 1", adminRows)
	}
	requireNoBrokerRuns(t, broker)

	t.Run("concurrent Health result wins", func(t *testing.T) {
		base := taratest.NewFakeBroker(
			taratest.FakeService{
				Name:      "health",
				Title:     "Terviseportaal",
				State:     tara.StateConnected,
				Principal: &tara.Actor{ID: careParentCode, Name: "Care Person", Kind: "person", Relation: "SELF"},
				Actors:    careTeamActors(),
			},
			taratest.FakeService{
				Name:      "clinic",
				Title:     "Clinic",
				State:     tara.StateConnected,
				Principal: &tara.Actor{ID: careParentCode, Name: "Care Person", Kind: "person", Relation: "SELF"},
				Actors:    careTeamActors(),
			},
		)
		race := &recordCareOnStatusBroker{FakeBroker: base}
		raceAt := tokenTestNow.Unix() - 300
		rf := newMetaFixtureWithSetup(t, race, providers, func(s *store.Store) []store.Grant {
			race.arm(s, raceAt, "health", 6)
			return setup(s)
		})
		res := rf.call(toolCall, callPayload("health", "care_team", nil, ""))
		_, _, raced := decodeCareWire(t, res)
		if raced.Current == nil {
			t.Fatal("concurrent Health result returned no current entry")
		}
		if raced.Current.Source != "health" || raced.Current.GP.Code != "GP-RACE" ||
			raced.Current.GP.Name != "Race GP" {
			t.Error("concurrent Health result did not beat the owner statement")
		}
		if !sameInt64PtrValue(raced.Current.ValidFrom, careInt64Ptr(raceAt)) ||
			!sameInt64PtrValue(raced.LastCheckedAt, careInt64Ptr(raceAt)) {
			t.Error("concurrent Health entry has the wrong dates")
		}
		race.mu.Lock()
		fired, rerr := race.fired, race.err
		race.mu.Unlock()
		if !fired {
			t.Fatal("the test never inserted the concurrent Health observation")
		}
		if rerr != nil {
			t.Fatalf("inserting the concurrent Health observation: %v", rerr)
		}
		requireNoBrokerRuns(t, base)
	})

	t.Run("Health during target capability recheck wins", func(t *testing.T) {
		base := taratest.NewFakeBroker(
			taratest.FakeService{
				Name:      "health",
				Title:     "Terviseportaal",
				State:     tara.StateConnected,
				Principal: &tara.Actor{ID: careParentCode, Name: "Care Person", Kind: "person", Relation: "SELF"},
				Actors:    careTeamActors(),
			},
			taratest.FakeService{
				Name:      "clinic",
				Title:     "Clinic",
				State:     tara.StateConnected,
				Principal: &tara.Actor{ID: careParentCode, Name: "Care Person", Kind: "person", Relation: "SELF"},
				Actors:    careTeamActors(),
			},
		)
		race := &recordCareOnStatusBroker{FakeBroker: base}
		raceAt := tokenTestNow.Unix() - 200
		rf := newMetaFixtureWithSetup(t, race, providers, func(s *store.Store) []store.Grant {
			race.arm(s, raceAt, "clinic", 3)
			return setup(s)
		})
		res := rf.call(toolCall, callPayload("health", "care_team", nil, ""))
		_, _, raced := decodeCareWire(t, res)
		if raced.Current == nil {
			t.Fatal("Health during the target recheck returned no current entry")
		}
		if raced.Current.Source != "health" || raced.Current.GP.Code != "GP-RACE" ||
			raced.Current.GP.Name != "Race GP" {
			t.Error("Health committed during the target recheck still returned the owner statement")
		}
		if !sameInt64PtrValue(raced.Current.ValidFrom, careInt64Ptr(raceAt)) ||
			!sameInt64PtrValue(raced.LastCheckedAt, careInt64Ptr(raceAt)) {
			t.Error("Health entry committed during the target recheck has the wrong dates")
		}
		race.mu.Lock()
		fired, rerr := race.fired, race.err
		race.mu.Unlock()
		if !fired {
			t.Fatal("the test never inserted the Health observation on the third clinic status call")
		}
		if rerr != nil {
			t.Fatalf("inserting the Health observation during the target recheck: %v", rerr)
		}
		requireNoBrokerRuns(t, base)
	})
}
