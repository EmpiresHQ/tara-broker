package perearst24

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// conformanceKitOtherSubject is the fixed synthetic second subject the
// conformance suite's stateless row uses. It is not an Estonian personal code,
// so perearst24's self-only handler cannot match it to its canned config
// answer; the test-only adapter below maps it to a second synthetic Estonian
// code that Script supplies a matching config for.
const conformanceKitOtherSubject = "SUBJ-e5a20b17"

// conformanceCurrent carries the currently mapped subject from the handler
// wrapper to the scripted config answer. CheckProvider runs its subtests
// sequentially, and the mutex keeps the mapping race-free all the same.
type conformanceCurrent struct {
	mu   sync.Mutex
	code string
}

func (c *conformanceCurrent) set(code string) {
	c.mu.Lock()
	c.code = code
	c.mu.Unlock()
}

func (c *conformanceCurrent) get() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.code
}

// conformanceProvider is the real perearst24 plugin with a test-only handler
// adapter for the conformance kit's fixed synthetic subjects. Every real tool
// handler still runs unchanged; only the kit's non-Estonian second subject is
// mapped to the synthetic Estonian code of the matching fixture.
type conformanceProvider struct {
	*Service
	current *conformanceCurrent
}

// Tools returns the portal's tools with the conformance subject mapping.
func (p conformanceProvider) Tools() []service.Tool {
	tools := p.Service.Tools()
	out := make([]service.Tool, len(tools))
	for i, tool := range tools {
		orig := tool.Handler
		tool.Handler = func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
			mapped := op
			if op != nil {
				copied := *op
				if copied.Subject.ID == conformanceKitOtherSubject {
					copied.Subject.ID = fakeOtherCode
					copied.Subject.Name = "Vooras Patsient"
				}
				if copied.Principal.ID == conformanceKitOtherSubject {
					copied.Principal.ID = fakeOtherCode
					copied.Principal.Name = "Vooras Patsient"
				}
				mapped = &copied
			}
			if mapped != nil {
				p.current.set(mapped.Subject.ID)
			} else {
				p.current.set("")
			}
			return orig(ctx, mapped, args)
		}
		out[i] = tool
	}
	return out
}

// TestConformance runs the shared provider suite on the real plugin. It
// covers the conversations list and the fixed refusals (unknown argument,
// 401/403, 500, transport, garbage, liveness, complete login and self
// verification).
func TestConformance(t *testing.T) {
	cur := &conformanceCurrent{}
	p := conformanceProvider{Service: newService(fakePortalOrigin), current: cur}
	taratest.CheckProvider(t, p, conformanceCases(t, cur), conformanceIdentity(t))
}

func conformanceCases(t *testing.T, cur *conformanceCurrent) []taratest.ToolCase {
	t.Helper()
	ownerBody := configFixtureBody(t, "self")
	otherBody := selfConfigWith(t, func(user map[string]json.RawMessage) {
		user["personalCode"] = json.RawMessage(`"` + fakeOtherCode + `"`)
	})
	script := func(c *taratest.FakeClient) {
		c.OnFunc("config", func(tara.Request) (*tara.Response, error) {
			switch cur.get() {
			case fakeOwnerCode:
				return &tara.Response{Status: http.StatusOK, Body: []byte(ownerBody)}, nil
			case fakeOtherCode:
				return &tara.Response{Status: http.StatusOK, Body: []byte(otherBody)}, nil
			default:
				return &tara.Response{Status: http.StatusUnauthorized}, nil
			}
		})
	}
	return []taratest.ToolCase{
		{
			Name:      "list conversations",
			Tool:      "conversations",
			Args:      `{}`,
			Responses: map[string]string{"e-contacts": fixtureContacts(t, "self_page")},
			Script:    script,
			SubjectID: fakeOwnerCode,
		},
		{
			Name: "read conversation",
			Tool: "conversation",
			Args: `{"conversation_id":"5002"}`,
			Responses: map[string]string{
				"e-contacts": fixtureContacts(t, "self_page"),
				"timeline":   fakeTimelineFixture(t, "waiting_inquiry"),
			},
			Script:    script,
			SubjectID: fakeOwnerCode,
		},
		{
			Name: "list clinics and types",
			Tool: "clinics",
			Args: `{}`,
			Responses: map[string]string{
				"clinics":         fakeClinicsFixture(t, "clinics"),
				"e-contact-types": fakeClinicsFixture(t, "types"),
			},
			Script:    script,
			SubjectID: fakeOwnerCode,
		},
		{
			Name: "send message",
			Tool: "send_message",
			Args: `{"conversation_id":"5003","text":"SYNTHETIC-BODY-MARKER-CONFORMANCE"}`,
			Responses: map[string]string{
				"e-contacts": fixtureContacts(t, "self_page"),
				"timeline":   fakeTimelineFixture(t, "not_waiting"),
				"info":       `{}`,
			},
			Script:    script,
			SubjectID: fakeOwnerCode,
		},
		{
			Name: "new conversation",
			Tool: "new_conversation",
			Args: `{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":"SYNTHETIC-BODY-MARKER-CONFORMANCE-NEW"}`,
			Responses: map[string]string{
				"clinics":         fakeClinicsFixture(t, "clinics"),
				"e-contact-types": fakeClinicsFixture(t, "types"),
				"fallback":        `{}`,
			},
			Script:    script,
			SubjectID: fakeOwnerCode,
		},
		{
			Name: "answer question",
			Tool: "answer_question",
			Args: `{"conversation_id":"5002","action_id":"6004","text":"SYNTHETIC-BODY-MARKER-CONFORMANCE-ANSWER"}`,
			Responses: map[string]string{
				"e-contacts":       fixtureContacts(t, "self_page"),
				"timeline":         fakeTimelineFixture(t, "waiting_inquiry"),
				"inquiry-complete": `{}`,
			},
			Script:    script,
			SubjectID: fakeOwnerCode,
		},
	}
}

func conformanceIdentity(t *testing.T) taratest.IdentityCase {
	t.Helper()
	return taratest.IdentityCase{
		PrincipalID: fakeOwnerCode,
		Responses: map[string]string{
			"config": configFixtureBody(t, "self"),
		},
	}
}

// namedClaimPlugin is a collision fixture: a second plugin declaring the same
// platform host as perearst24.
type namedClaimPlugin struct {
	service.Plugin
	name  string
	hosts []string
}

func (p namedClaimPlugin) Name() string { return p.name }

func (p namedClaimPlugin) Manifest() service.Manifest {
	m := p.Plugin.Manifest()
	m.Policy.Platforms = tara.PlatformClaims{Hosts: p.hosts}
	return m
}

// TestPlatformClaims checks the declarative platform hosts of the plugin:
// exact normalized matches for www.perearst24.ee and the bare alias
// perearst24.ee, no sibling brand or suffix matches, empty unmeasured Codes
// and PracticeRegCodes, catalog collision rejection, host precedence over a
// practice registration and the exact practice secondary match only when no
// host matches. Claims never add HTTP origins.
func TestPlatformClaims(t *testing.T) {
	plug := Plugin()
	m := plug.Manifest()
	claims := m.Policy.Platforms
	wantHosts := []string{"www.perearst24.ee", "perearst24.ee"}
	if !reflect.DeepEqual(claims.Hosts, wantHosts) {
		t.Fatalf("platform hosts do not match the two measured exact hosts")
	}
	if len(claims.Codes) != 0 {
		t.Error("unmeasured platform Codes are declared")
	}
	if len(claims.PracticeRegCodes) != 0 {
		t.Error("unmeasured PracticeRegCodes are declared")
	}
	if plug.Origin() != "https://www.perearst24.ee" {
		t.Error("the portal origin is not the one production host")
	}
	if validPortalOrigin("https://perearst24.ee") {
		t.Error("the bare matching alias was accepted as a portal HTTP origin")
	}
	if !validPortalOrigin("https://www.perearst24.ee") {
		t.Error("the production portal origin was refused")
	}

	if _, err := service.Compile([]service.Provider{plug}); err != nil {
		t.Fatalf("service.Compile refused the plugin policy: code %q", tara.CodeOf(err))
	}

	policies, err := service.Compile([]service.Provider{plug})
	if err != nil {
		t.Fatalf("service.Compile returned an error with code %q", tara.CodeOf(err))
	}
	if !reflect.DeepEqual(policies["perearst24"].Platforms.Hosts, wantHosts) {
		t.Error("the compiled policy did not preserve the exact platform hosts")
	}

	idx, err := tara.NewPlatformIndex(map[string]tara.PlatformClaims{
		"perearst24": claims,
		"other": {
			Hosts:            []string{"other.example"},
			PracticeRegCodes: []string{"00000001"},
		},
	})
	if err != nil {
		t.Fatalf("NewPlatformIndex returned an error with code %q", tara.CodeOf(err))
	}
	cases := []struct {
		host, practice string
		wantService    string
		wantBy         string
	}{
		{"www.perearst24.ee", "", "perearst24", "host"},
		{"perearst24.ee", "", "perearst24", "host"},
		{"WWW.PEREARST24.EE", "", "perearst24", "host"},
		{"https://www.perearst24.ee/api/config", "", "perearst24", "host"},
		{"www.perearst24.ee", "00000001", "perearst24", "host"},
		{"www.perearst24.ee", "12345678", "perearst24", "host"},
		{"emo24.ee", "", "", "none"},
		{"www.emo24.ee", "", "", "none"},
		{"earsts.lv", "", "", "none"},
		{"sub.www.perearst24.ee", "", "", "none"},
		{"perearst24.ee.example", "", "", "none"},
		{"www.perearst24.ee.", "", "", "none"},
		{"perearst24.ee.evil.test", "", "", "none"},
		{"unknown.example", "00000001", "other", "organization_reg_code"},
		{"unknown.example", "1", "", "none"},
		{"unknown.example", "00000002", "", "none"},
		{"", "00000001", "other", "organization_reg_code"},
		{"other.example", "00000001", "other", "host"},
	}
	for _, tc := range cases {
		gotService, gotBy := idx.Match(tc.host, tc.practice)
		if gotService != tc.wantService || gotBy != tc.wantBy {
			t.Errorf("Match(%q, %q) = (%q, %q), want (%q, %q)",
				tc.host, tc.practice, gotService, gotBy, tc.wantService, tc.wantBy)
		}
	}

	// A second plugin claiming the same platform host is a catalog collision.
	_, err = service.Compile([]service.Provider{
		plug,
		namedClaimPlugin{Plugin: plug, name: "collision", hosts: []string{"perearst24.ee"}},
	})
	if err == nil {
		t.Fatal("service.Compile accepted a duplicate platform host in the catalog")
	}
	if tara.CodeOf(err) != tara.CodeBadRequest {
		t.Errorf("catalog collision error code = %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
	}

	// The claims do not add any HTTP origin to the binding rules.
	for _, binding := range m.Policy.Login.Bindings {
		if strings.Contains(binding.Key, "perearst24.ee") {
			t.Error("a binding key embeds a platform host")
		}
		for _, rule := range binding.ProviderRoutes {
			if rule.Origin == "https://perearst24.ee" {
				t.Error("the bare platform alias became an approved provider origin")
			}
		}
	}
}
