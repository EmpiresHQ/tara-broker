package eperearstikeskus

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
// so the adapter below maps it to a second synthetic code with a matching
// context fixture.
const conformanceKitOtherSubject = "SUBJ-e5a20b17"

const conformanceOtherCode = "00000000002"

// conformanceCurrent carries the mapped subject from the handler wrapper to
// the scripted context answer. CheckProvider runs its subtests sequentially;
// the mutex keeps the mapping race-free all the same.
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

// conformanceProvider is the real plugin with a test-only handler adapter for
// the kit's fixed synthetic second subject. Every real tool handler runs
// unchanged; only that non-Estonian subject is mapped to the synthetic code
// with the matching context fixture.
type conformanceProvider struct {
	*Service
	current *conformanceCurrent
}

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
					copied.Subject.ID = conformanceOtherCode
					copied.Subject.Name = "Other Person"
				}
				if copied.Principal.ID == conformanceKitOtherSubject {
					copied.Principal.ID = conformanceOtherCode
					copied.Principal.Name = "Other Person"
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

func conformanceOtherContext(t *testing.T) string {
	t.Helper()
	top := contextFixtureTop(t, "self")
	top["personalCode"] = json.RawMessage(`"` + conformanceOtherCode + `"`)
	for _, key := range []string{"principal", "representerPerson"} {
		var person map[string]json.RawMessage
		if err := json.Unmarshal(top[key], &person); err != nil {
			t.Fatalf("%s fixture is malformed", key)
		}
		person["id"] = json.RawMessage("500002")
		person["personalCode"] = json.RawMessage(`"` + conformanceOtherCode + `"`)
		if key == "principal" {
			person["firstName"] = json.RawMessage(`"Other"`)
			person["lastName"] = json.RawMessage(`"Person"`)
		}
		top[key] = marshalJSON(t, person)
	}
	return string(marshalJSON(t, top))
}

// TestConformance runs the shared provider suite on the real plugin. It
// covers the typed doctor tool and the fixed refusals.
func TestConformance(t *testing.T) {
	cur := &conformanceCurrent{}
	p := conformanceProvider{Service: newService(fakePortalOrigin), current: cur}
	taratest.CheckProvider(t, p, conformanceCases(t, cur), conformanceIdentity(t))
}

func conformanceCases(t *testing.T, cur *conformanceCurrent) []taratest.ToolCase {
	t.Helper()
	ownerBody := string(contextFixture(t, "self"))
	otherBody := conformanceOtherContext(t)
	classBody := string(fixtureBody(t, "fetch.json", "classificators_session_a"))
	emptyBody := string(fixtureBody(t, "fetch.json", "accepted_empty"))
	questionBody := `{"acknowledgment":{"responseCode":"ACC","acknowledgmentDetailList":null},"items":[{"id":880001}]}`
	script := func(c *taratest.FakeClient) {
		c.OnFunc(contextEndpoint, func(tara.Request) (*tara.Response, error) {
			switch cur.get() {
			case testOwnerCode:
				return &tara.Response{Status: http.StatusOK, Body: []byte(ownerBody)}, nil
			case conformanceOtherCode:
				return &tara.Response{Status: http.StatusOK, Body: []byte(otherBody)}, nil
			default:
				return &tara.Response{Status: http.StatusUnauthorized}, nil
			}
		})
	}
	conversationScript := func(c *taratest.FakeClient) {
		script(c)
		c.OnFunc(fetchEndpoint, func(req tara.Request) (*tara.Response, error) {
			personID := testOwnerPersonID
			if cur.get() != testOwnerCode {
				personID = int64(500002)
			}
			rootID := int64(910001)
			root := makeRow(t, codesA, rowSpec{
				id: 910001, at: "2026-03-01T09:00:00.000+0000",
				subject: "Synthetic subject A", content: "Synthetic question text one.",
				outbound: true, status: codesA.statusDone, sentBy: personID, sentTo: 500101,
			})
			reply := makeRow(t, codesA, rowSpec{
				id: 910004, at: "2026-03-02T09:00:00.000+0000",
				subject: "Synthetic subject A", content: "Synthetic answer text two.",
				status: codesA.statusIn, master: &rootID, threadTop: true,
				sentBy: 500101, sentTo: personID,
			})
			kind, limit, offset := parseFetchForTest(t, req.Body)
			switch kind {
			case fetchInbound:
				return &tara.Response{Status: http.StatusOK, Body: pageRows(t, []map[string]any{reply}, limit, offset)}, nil
			case fetchOutbound:
				return &tara.Response{Status: http.StatusOK, Body: pageRows(t, []map[string]any{root}, limit, offset)}, nil
			case fetchDetail:
				return &tara.Response{Status: http.StatusOK, Body: acceptedItemsBody(t, limit, offset, []map[string]any{reply})}, nil
			default:
				t.Fatalf("conversation conformance sent fetch kind %d", kind)
				return nil, nil
			}
		})
	}
	return []taratest.ToolCase{
		{
			Name:      "doctor",
			Tool:      "doctor",
			Args:      `{}`,
			Responses: map[string]string{contextEndpoint: ownerBody},
			Script:    script,
			SubjectID: testOwnerCode,
		},
		{
			Name: "conversations",
			Tool: "conversations",
			Args: `{}`,
			Responses: map[string]string{
				contextEndpoint:        ownerBody,
				classificatorsEndpoint: classBody,
				fetchEndpoint:          emptyBody,
			},
			Script:    script,
			SubjectID: testOwnerCode,
		},
		{
			Name: "conversation",
			Tool: "conversation",
			Args: `{"thread_id":"910001"}`,
			Responses: map[string]string{
				contextEndpoint:        ownerBody,
				classificatorsEndpoint: classBody,
				fetchEndpoint:          emptyBody,
			},
			Script:    conversationScript,
			SubjectID: testOwnerCode,
		},
		{
			Name: "send_question",
			Tool: "send_question",
			Args: `{"gp_id":"600001","register_id":"700001","subject":"Synthetic subject","text":"Synthetic question."}`,
			Responses: map[string]string{
				contextEndpoint:        ownerBody,
				classificatorsEndpoint: classBody,
				questionEndpoint:       questionBody,
			},
			Script:    script,
			SubjectID: testOwnerCode,
		},
	}
}

func conformanceIdentity(t *testing.T) taratest.IdentityCase {
	t.Helper()
	return taratest.IdentityCase{
		PrincipalID: testOwnerCode,
		Responses: map[string]string{
			contextEndpoint: string(contextFixture(t, "self")),
		},
	}
}

// namedClaimPlugin is a collision fixture: a second plugin declaring the same
// platform host as eperearstikeskus.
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

// TestPlatformClaims checks the declarative platform host of the plugin:
// exact normalized matches for eperearstikeskus.ee, no sibling brand or suffix
// matches, empty unmeasured Codes and PracticeRegCodes, catalog collision
// rejection, host precedence over a practice registration and the exact
// practice secondary match only when no host matches. Claims never add HTTP
// origins.
func TestPlatformClaims(t *testing.T) {
	plug := Plugin()
	m := plug.Manifest()
	claims := m.Policy.Platforms
	wantHosts := []string{"eperearstikeskus.ee"}
	if !reflect.DeepEqual(claims.Hosts, wantHosts) {
		t.Fatal("platform hosts do not match the one measured exact host")
	}
	if len(claims.Codes) != 0 {
		t.Error("unmeasured platform Codes are declared")
	}
	if len(claims.PracticeRegCodes) != 0 {
		t.Error("unmeasured PracticeRegCodes are declared")
	}
	if plug.Origin() != "https://eperearstikeskus.ee" {
		t.Error("the portal origin is not the one production host")
	}
	if !validPortalOrigin("https://eperearstikeskus.ee") {
		t.Error("the production portal origin was refused")
	}
	for _, origin := range []string{
		"http://eperearstikeskus.ee",
		"https://www.eperearstikeskus.ee",
		"https://eperearstikeskus.ee.",
		"https://eperearstikeskus.lv",
		"https://sub.eperearstikeskus.ee",
		"https://perearstikeskus.ee",
	} {
		if validPortalOrigin(origin) {
			t.Errorf("origin %q was accepted as a portal HTTP origin", origin)
		}
	}

	if _, err := service.Compile([]service.Provider{plug}); err != nil {
		t.Fatalf("service.Compile refused the plugin policy: code %q", tara.CodeOf(err))
	}
	policies, err := service.Compile([]service.Provider{plug})
	if err != nil {
		t.Fatalf("service.Compile returned an error with code %q", tara.CodeOf(err))
	}
	if !reflect.DeepEqual(policies["eperearstikeskus"].Platforms.Hosts, wantHosts) {
		t.Error("the compiled policy did not preserve the exact platform host")
	}

	idx, err := tara.NewPlatformIndex(map[string]tara.PlatformClaims{
		"eperearstikeskus": claims,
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
		{"eperearstikeskus.ee", "", "eperearstikeskus", "host"},
		{"EPEREARSTIKESKUS.EE", "", "eperearstikeskus", "host"},
		{"https://eperearstikeskus.ee/egp_core", "", "eperearstikeskus", "host"},
		{"eperearstikeskus.ee", "00000001", "eperearstikeskus", "host"},
		{"eperearstikeskus.ee", "12345678", "eperearstikeskus", "host"},
		{"www.eperearstikeskus.ee", "", "", "none"},
		{"eperearstikeskus.lv", "", "", "none"},
		{"perearstikeskus.ee", "", "", "none"},
		{"sub.eperearstikeskus.ee", "", "", "none"},
		{"eperearstikeskus.ee.example", "", "", "none"},
		{"eperearstikeskus.ee.evil.test", "", "", "none"},
		{"eperearstikeskus.ee.", "", "", "none"},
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
		namedClaimPlugin{Plugin: plug, name: "collision", hosts: []string{"eperearstikeskus.ee"}},
	})
	if err == nil {
		t.Fatal("service.Compile accepted a duplicate platform host in the catalog")
	}
	if tara.CodeOf(err) != tara.CodeBadRequest {
		t.Errorf("catalog collision error code = %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
	}

	// The claims do not add any HTTP origin to the binding rules.
	for _, binding := range m.Policy.Login.Bindings {
		if strings.Contains(binding.Key, "eperearstikeskus.ee") {
			t.Error("a binding key embeds a platform host")
		}
		for _, rule := range binding.ProviderRoutes {
			if strings.Contains(rule.Origin, "eperearstikeskus.ee") {
				t.Error("the platform host became an approved provider origin")
			}
		}
	}
}
