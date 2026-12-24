package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/services/health"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// Synthetic people and care fixtures of the end-to-end care tests. None is a
// real person, doctor, clinic or platform, and no failure message prints a
// personal code.
const (
	careOwnerCode = "60001019906"
	careOwnerName = "Mari Tamm"
	careChildCode = "51203011234"
	careChildName = "Jaan Tamm"

	careSecondChildCode = "49001010001"
	careSecondChildName = "Kadi Tamm"
	careThirdChildCode  = "39001010002"
	careThirdChildName  = "Peeter Tamm"

	careAdultGP       = "GA1"
	careAdultGPName   = "Doctor Adult"
	careAdultGPList   = "Adult List"
	careAdultPractice = "00111111"
	careAdultClinic   = "Adult Clinic"
	careAdultPlatform = "PA"
	careAdultPlatName = "Adult Platform"
	careAdultHost     = "adult.clinic.example"

	careChildGP1      = "G1"
	careChildGPName1  = "Doctor Child One"
	careChildGPList1  = "Child List One"
	careChildGP2      = "G2"
	careChildGPName2  = "Doctor Child Two"
	careChildGPList2  = "Child List Two"
	carePracticeOld   = "00123456"
	carePracticeNew   = "00123457"
	carePracticeNone  = "00999999"
	careClinicOld     = "Care Clinic"
	careClinicNew     = "Care Clinic Two"
	carePlatformCode1 = "PC1"
	carePlatformName1 = "Branch One"
	carePlatformCode2 = "PC2"
	carePlatformName2 = "Branch Two"
	careHostBranchOne = "branch1.clinic.example"
	careHostBranchTwo = "branch2.clinic.example"
	publicClinicTitle = "Public Clinic Name"
)

// careTargetPlugin is one fake target portal: the health plugin's endpoints
// and portal identity methods under its own service name and platform claims,
// plus a small fixture tool list. The embedded zero-valued ReadCare field
// hides the promoted method so this wrapper is not a second CareSource.
type careTargetPlugin struct {
	*health.Service
	ReadCare struct{}
	name     string
	title    string
	claims   tara.PlatformClaims
	tools    []service.Tool
}

func newCareTargetPlugin(inner *health.Service, name, title string, claims tara.PlatformClaims, tools ...service.Tool) *careTargetPlugin {
	return &careTargetPlugin{
		Service: inner,
		name:    name,
		title:   title,
		claims:  claims,
		tools:   tools,
	}
}

func (p *careTargetPlugin) Name() string  { return p.name }
func (p *careTargetPlugin) Title() string { return p.title }

// Endpoints leaves out the health endpoints that belong to one named tool: this
// plugin has its own tool list, and such an endpoint must name a declared tool.
func (p *careTargetPlugin) Endpoints() []tara.Endpoint {
	return slices.DeleteFunc(p.Service.Endpoints(), func(ep tara.Endpoint) bool {
		return ep.OnlyTool != "" || ep.AgentWriteTool != ""
	})
}

func (p *careTargetPlugin) Tools() []service.Tool {
	return append([]service.Tool(nil), p.tools...)
}
func (p *careTargetPlugin) Manifest() service.Manifest {
	m := p.Service.Manifest()
	m.Category = "health/providers"
	m.Icon = "cross"
	m.Policy.Platforms = p.claims
	return m
}

// uncappedTargetPlugin is a care target plugin whose synthetic policy has no
// binding lifetime cap; only the fixture crossing 12 h uses it.
type uncappedTargetPlugin struct{ *careTargetPlugin }

func (p *uncappedTargetPlugin) Manifest() service.Manifest {
	m := p.careTargetPlugin.Manifest()
	m.Policy = uncappedCarePolicy(m.Policy)
	return m
}

// uncappedCarePolicy returns a copy of p whose login bindings declare no
// lifetime cap: the synthetic daemon care fixtures keep sessions alive past
// the production GovSSO 12 h bound to exercise the 24 h care schedule.
func uncappedCarePolicy(p tara.Policy) tara.Policy {
	bindings := make([]authn.Binding, len(p.Login.Bindings))
	copy(bindings, p.Login.Bindings)
	for i := range bindings {
		bindings[i].MaxAge = 0
	}
	p.Login.Bindings = bindings
	return p
}

// uncappedHealth is the health plugin as the synthetic care fixtures use it:
// the same plugin with the uncapped test policy.
type uncappedHealth struct{ *health.Service }

func newUncappedHealth(p *fakeportal.Portal) *uncappedHealth {
	return &uncappedHealth{Service: health.New(health.Options{Origin: p.URL})}
}

func (p *uncappedHealth) Manifest() service.Manifest {
	m := p.Service.Manifest()
	m.Policy = uncappedCarePolicy(m.Policy)
	return m
}

// careTargetTool builds one closed, no-argument fixture tool. calls counts
// every handler invocation so a test can prove a read started no target
// operation at all.
func careTargetTool(name string, write bool, calls *atomic.Int64, fn func(*tara.Op) error) service.Tool {
	return service.Tool{
		Name:        name,
		Description: "fixture target tool " + name,
		InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		Write:       write,
		Handler: func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
			var in struct{}
			if err := service.DecodeArgs(args, &in); err != nil {
				return nil, err
			}
			if calls != nil {
				calls.Add(1)
			}
			if op == nil || op.Client == nil {
				return nil, tara.Errf(tara.CodeBadRequest, "no operation")
			}
			if fn != nil {
				if err := fn(op); err != nil {
					return nil, err
				}
			}
			return map[string]any{"tool": name}, nil
		},
	}
}

// carePractitionerBody builds one synthetic health practitioner answer. An
// empty platform URL leaves the normalized host empty.
func carePractitionerBody(gpCode, gpName, gpList, practiceReg, practiceName,
	platformCode, platformName, platformURL string) string {
	platform := ""
	if platformCode != "" || platformName != "" || platformURL != "" {
		parts := make([]string, 0, 3)
		if platformCode != "" {
			parts = append(parts, `"code":"`+platformCode+`"`)
		}
		if platformName != "" {
			parts = append(parts, `"name":"`+platformName+`"`)
		}
		if platformURL != "" {
			parts = append(parts, `"url":"`+platformURL+`"`)
		}
		platform = `,"platform":{` + strings.Join(parts, ",") + `}`
	}
	return `{"result":{"insured":true,"insuredUntil":"2027-01-01",` +
		`"practitionerCode":"` + gpCode + `",` +
		`"practitionerName":"` + gpName + `",` +
		`"practitionerListName":"` + gpList + `",` +
		`"organizationName":"` + practiceName + `",` +
		`"organizationRegCode":"` + practiceReg + `"` + platform +
		`,"contacts":[{"phone":"555"}]}}`
}

// careSetObjectFixtures gives one subject minimal valid object answers for
// the other read parts of the overview and profile tools, so those tools can
// exercise the practitioner observation without unrelated unreadable parts.
func careSetObjectFixtures(p *fakeportal.Portal, subject string) {
	p.SetData("/api/benefits/dental-benefit", subject, `{"result":{}}`)
	p.SetData("/api/settings/european-health-insurance-card", subject, `{"result":{}}`)
}

// careActorRows builds the verified actor cache rows of one principal.
func careActorRows(at int64, ownerCode, ownerName string, children ...[2]string) []store.ActorRow {
	rows := []store.ActorRow{{
		ID: ownerCode, Name: ownerName, Kind: "person", Relation: "SELF",
		Switchable: "yes", CheckedAt: at,
	}}
	for i, child := range children {
		rows = append(rows, store.ActorRow{
			ID: child[0], Name: child[1], Kind: "person",
			Relation: "CHILD" + string(rune('1'+i)), Switchable: "yes", CheckedAt: at,
		})
	}
	return rows
}

// careSeedConnected stores what an earlier run leaves behind for one service:
// the enabled flag, a verified login with its principal source and the actor
// cache of that principal.
func careSeedConnected(t *testing.T, p *fakeportal.Portal, st *store.Store,
	serviceName, ownerCode, ownerName string, children ...[2]string) {
	t.Helper()
	now := p.Clock.Now()
	if err := st.SetServiceEnabled(serviceName, true, nil); err != nil {
		t.Fatalf("enabling the %q service: %v", serviceName, err)
	}
	cookie := store.Cookie{
		Name: "__Host-SESSION", Value: p.NewSession(ownerCode), Domain: "portal.test",
		HostOnly: true, Path: "/", Secure: true, HTTPOnly: true,
		Expires: now.Add(72 * time.Hour).Unix(),
	}
	// The seeded session names the govsso binding of the care fixtures' uncapped
	// test policy: these synthetic sessions outlive the production 12 h GovSSO
	// cap on purpose so the 24 h care schedule can be exercised.
	if err := st.SaveLogin(store.Principal{ID: ownerCode, Name: ownerName}, store.Session{
		Service: serviceName, UserAgent: tara.DefaultUserAgent,
		Cookies:     []store.Cookie{cookie},
		ExpiresAt:   now.Add(72 * time.Hour).Unix(),
		RefreshedAt: now.Unix(),
		CreatedAt:   now.Unix(),
		Binding:     "govsso",
		LoginPerson: true,
	}); err != nil {
		t.Fatalf("storing the login of %q: %v", serviceName, err)
	}
	if err := st.ReplaceActors(serviceName, ownerCode, careActorRows(now.Unix(), ownerCode, ownerName, children...)); err != nil {
		t.Fatalf("storing the actor cache of %q: %v", serviceName, err)
	}
}

// careSeedToken creates one agent token with the given grants and returns the
// token string, which only the fake MCP client uses. The token is never
// printed.
func careSeedToken(t *testing.T, p *fakeportal.Portal, st *store.Store, label string, grants []store.Grant) string {
	t.Helper()
	token, hash, err := tara.NewAgentToken()
	if err != nil {
		t.Fatalf("NewAgentToken: %v", err)
	}
	if _, err := st.CreateToken(label, hash, grants, p.Clock.Now().Unix(), nil); err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	return token
}

// startCareDaemon starts one daemon over the providers, the fake portal and
// the state directory, capturing the daemon and core logs when logs is not
// nil. It returns the handle, the ready info and the store the daemon opened.
func startCareDaemon(t *testing.T, dir string, p *fakeportal.Portal,
	providers []service.Provider, logs *ctlLogCapture) (*runHandle, Info, *store.Store) {
	t.Helper()
	var logger *slog.Logger
	if logs != nil {
		logger = slog.New(slog.NewTextHandler(logs, nil))
	} else {
		logger = discardLogger()
	}
	stores := make(chan *store.Store, 1)
	d := testDepsWith(p, func(st *store.Store) { stores <- st })
	baseCore := d.core
	d.services = func() []service.Provider { return providers }
	d.policies = service.Compile
	d.logger = logger
	d.core = func(o *tara.Options) {
		baseCore(o)
		o.Logger = logger
	}
	h := startRun(t, testConfig(dir), d)
	info := h.waitReady(t)
	st := <-stores
	return h, info, st
}

// careRequestCount counts recorded fake portal requests with one method and
// decoded path.
func careRequestCount(p *fakeportal.Portal, method, path string) int {
	n := 0
	for _, rec := range p.Requests() {
		if rec.Method == method && rec.Path == path {
			n++
		}
	}
	return n
}

// carePersonID resolves the registry reference of an expected person.
func carePersonID(t *testing.T, st *store.Store, code string) int64 {
	t.Helper()
	id, err := st.KnownIdentity(code)
	if err != nil {
		t.Fatalf("the registry does not know an expected person")
	}
	return id.PersonID
}

// careHistory reads one care history page and fails with a fixed message.
func careHistory(t *testing.T, st *store.Store, personID int64, what string) store.CarePage {
	t.Helper()
	page, err := st.CareHistory(personID, "health", 0, 5)
	if err != nil {
		t.Fatalf("%s: CareHistory failed", what)
	}
	return page
}

// careWaitCurrent waits until the current stored route of one person matches
// cond and returns it.
func careWaitCurrent(t *testing.T, st *store.Store, personID int64, what string, cond func(store.CareRecord) bool) store.CareRecord {
	t.Helper()
	var record store.CareRecord
	fakeportal.Eventually(t, func() bool {
		page, err := st.CareHistory(personID, "health", 0, 5)
		if err != nil || page.Current == nil {
			return false
		}
		record = *page.Current
		return cond(record)
	})
	return record
}

// careAuditCount counts the fixed background care-check rows in the audit.
func careAuditCount(t *testing.T, st *store.Store) int {
	t.Helper()
	rows, err := st.AuditList(0, 200)
	if err != nil {
		t.Fatalf("AuditList failed")
	}
	n := 0
	for _, row := range rows {
		if row.Tool == "care-check" {
			n++
		}
	}
	return n
}

// careCall calls one provider tool through the MCP call tool.
func careCall(t *testing.T, sess *mcp.ClientSession, serviceName, tool, as string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	payload := map[string]any{"service": serviceName, "tool": tool}
	if as != "" {
		payload["as"] = as
	}
	if args != nil {
		payload["args"] = args
	}
	return callTool(t, sess, "call", payload)
}

// careCallOK requires a successful provider tool call and returns its answer.
func careCallOK(t *testing.T, sess *mcp.ClientSession, serviceName, tool, as string, args map[string]any) string {
	t.Helper()
	res := careCall(t, sess, serviceName, tool, as, args)
	if res == nil {
		t.Fatalf("%s/%s returned no result", serviceName, tool)
	}
	if res.IsError {
		msg := "no message"
		if len(res.Content) == 1 {
			if tc, ok := res.Content[0].(*mcp.TextContent); ok {
				msg = tc.Text
			}
		}
		t.Fatalf("%s/%s returned a tool error: %s", serviceName, tool, msg)
	}
	return toolText(t, res)
}

type careToolJSON struct {
	Name  string `json:"name"`
	Write bool   `json:"write"`
}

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
	ValidFrom    int64          `json:"valid_from"`
	ValidTo      *int64         `json:"valid_to"`
	FirstSeen    int64          `json:"first_seen"`
	LastSeen     int64          `json:"last_seen"`
	Match        string         `json:"match"`
	MatchedBy    string         `json:"matched_by"`
	PluginID     string         `json:"plugin_id"`
	Enabled      *bool          `json:"enabled"`
	Connected    *bool          `json:"connected"`
	Message      string         `json:"message"`
	GrantedTools []careToolJSON `json:"granted_tools"`
}

type careAnswerJSON struct {
	Current       *careEntryJSON  `json:"current"`
	LastCheckedAt *int64          `json:"last_checked_at"`
	ChangedAt     *int64          `json:"changed_at"`
	StaleHint     bool            `json:"stale_hint"`
	Previous      []careEntryJSON `json:"previous"`
	Complete      bool            `json:"complete"`
	NextBefore    *int64          `json:"next_before"`
}

// careDecodeAnswer decodes one successful care_team answer.
func careDecodeAnswer(t *testing.T, res *mcp.CallToolResult) (subjectID string, data careAnswerJSON) {
	t.Helper()
	if res == nil || res.IsError {
		t.Fatalf("the care_team call returned a tool error")
	}
	var env struct {
		Subject struct {
			ID string `json:"id"`
		} `json:"subject"`
		Data careAnswerJSON `json:"data"`
	}
	if err := json.Unmarshal([]byte(toolText(t, res)), &env); err != nil {
		t.Fatalf("the care_team answer is not the subject/data envelope: %v", err)
	}
	return env.Subject.ID, env.Data
}

// careExpectTools compares a granted tool list by name and write flag without
// printing any identity value.
func careExpectTools(t *testing.T, what string, got []careToolJSON, want ...careToolJSON) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s has %d granted tools, want %d", what, len(got), len(want))
	}
	for i := range want {
		if got[i].Name != want[i].Name || got[i].Write != want[i].Write {
			t.Errorf("%s tool %d = {%q, write=%v}, want {%q, write=%v}",
				what, i, got[i].Name, got[i].Write, want[i].Name, want[i].Write)
		}
	}
}

// careBoolValue returns one required availability flag.
func careBoolValue(t *testing.T, what string, p *bool) bool {
	t.Helper()
	if p == nil {
		t.Fatalf("%s is absent, want present", what)
	}
	return *p
}

// TestCareRouteEndToEnd covers E19-T10k with the real daemon: two fake target
// portals and the health fake with different adult and child fixtures. It
// drives connect, one daily pass, ordinary overview and profile, a stale hint,
// a platform move, a real GP change and a restart. The stored care answers
// retain previous plugin matches and the exact per-person target tool grants.
func TestCareRouteEndToEnd(t *testing.T) {
	p := fakeportal.New(t)
	p.SetTTL(72 * time.Hour)
	p.AddPerson(careOwnerCode, careOwnerName)
	p.AddPerson(careChildCode, careChildName)
	p.AddChild(careOwnerCode, careChildCode)
	p.SetData("/api/settings/practitioner", careOwnerCode, carePractitionerBody(
		careAdultGP, careAdultGPName, careAdultGPList, careAdultPractice, careAdultClinic,
		careAdultPlatform, careAdultPlatName, "https://"+careAdultHost+"/adult"))
	p.SetData("/api/settings/practitioner", careChildCode, carePractitionerBody(
		careChildGP1, careChildGPName1, careChildGPList1, carePracticeOld, careClinicOld,
		carePlatformCode1, carePlatformName1, "https://"+careHostBranchOne+"/one?x=1"))
	careSetObjectFixtures(p, careOwnerCode)
	careSetObjectFixtures(p, careChildCode)

	var clinicCalls, clinic2Calls atomic.Int64
	clinic := newCareTargetPlugin(health.New(health.Options{Origin: p.URL}), "clinic", "Clinic One",
		tara.PlatformClaims{
			Hosts:            []string{careAdultHost, careHostBranchOne},
			PracticeRegCodes: []string{careAdultPractice, carePracticeOld},
		},
		careTargetTool("conversations", false, &clinicCalls, nil),
		careTargetTool("bind_practice", false, &clinicCalls, func(op *tara.Op) error {
			return tara.ReportPractice(op.Client, tara.PracticeEvidence{
				GPCode: careChildGP1, PracticeReg: carePracticeOld,
				LocalPractice: "local-clinic-a", LocalGP: "local-gp-a", Membership: "member",
			})
		}),
		careTargetTool("leave_practice", false, &clinicCalls, func(op *tara.Op) error {
			return tara.ReportPractice(op.Client, tara.PracticeEvidence{
				LocalPractice: "local-clinic-a", Membership: "former",
			})
		}),
	)
	clinic2 := newCareTargetPlugin(health.New(health.Options{Origin: p.URL}), "clinic2", publicClinicTitle,
		tara.PlatformClaims{
			Hosts:            []string{careHostBranchTwo},
			PracticeRegCodes: []string{carePracticeNew},
		},
		careTargetTool("conversations", false, &clinic2Calls, nil),
		careTargetTool("send", true, &clinic2Calls, nil),
	)
	providers := []service.Provider{newUncappedHealth(p), &uncappedTargetPlugin{careTargetPlugin: clinic}, &uncappedTargetPlugin{careTargetPlugin: clinic2}}

	var driverToken, probeToken string
	dir := seedDir(t, func(st *store.Store) {
		if err := st.SetAdminHash(e2eAdminHash, p.Clock.Now().Unix(), nil); err != nil {
			t.Fatalf("SetAdminHash: %v", err)
		}
		if err := st.SetServiceEnabled("health", true, nil); err != nil {
			t.Fatalf("enabling health: %v", err)
		}
		careSeedConnected(t, p, st, "clinic", careOwnerCode, careOwnerName,
			[2]string{careChildCode, careChildName})
		careSeedConnected(t, p, st, "clinic2", careOwnerCode, careOwnerName,
			[2]string{careChildCode, careChildName})
		driverToken = careSeedToken(t, p, st, "care-driver", []store.Grant{
			{Service: "health", PrincipalID: careOwnerCode, ActorID: careChildCode},
			{Service: "clinic", PrincipalID: careOwnerCode, ActorID: careChildCode},
		})
		probeToken = careSeedToken(t, p, st, "care-probe", []store.Grant{
			{Service: "health", PrincipalID: careOwnerCode, ActorID: careOwnerCode},
			{Service: "health", PrincipalID: careOwnerCode, ActorID: careChildCode},
			{Service: "clinic", PrincipalID: careOwnerCode, ActorID: careOwnerCode},
			{Service: "clinic", PrincipalID: careOwnerCode, ActorID: careChildCode,
				Tools: []store.ToolAccess{{Name: "conversations"}}},
			{Service: "clinic2", PrincipalID: careOwnerCode, ActorID: careOwnerCode,
				Tools: []store.ToolAccess{{Name: "conversations"}}},
			{Service: "clinic2", PrincipalID: careOwnerCode, ActorID: careChildCode,
				Tools: []store.ToolAccess{{Name: "conversations"}, {Name: "send", Write: true}}},
		})
	})

	h, info, st := startCareDaemon(t, dir, p, providers, nil)
	identityControlWaitConnected(t, dir, "clinic")
	identityControlWaitConnected(t, dir, "clinic2")

	d := newE2EDashboard(t, info.DashboardURL)
	d.login()
	p.ResetRequests()
	if status, _ := d.postForm("/services/health/login", url.Values{
		"method": {string(tara.LoginSmartIDQR)},
	}); status != http.StatusSeeOther {
		t.Fatalf("POST the health login form = %d, want %d", status, http.StatusSeeOther)
	}
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool { return d.loginStatus().QR != "" })
	// The connect pass starts as soon as the login is stored, while the loop
	// below may still move the clock. Hold its reads until the clock stands
	// still, so that both people are checked at the same time.
	releaseCare := p.Hold(http.MethodGet, "/api/settings/practitioner")
	defer releaseCare()
	confirmedAt := p.Clock.Now()
	p.LoginAs(careOwnerCode)
	p.Confirm()
	p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool { return d.loginStatus().State == e2eStateDone })
	releaseCare()

	ownerPerson := carePersonID(t, st, careOwnerCode)
	childPerson := carePersonID(t, st, careChildCode)
	ownerRec := careWaitCurrent(t, st, ownerPerson, "owner connect", func(rec store.CareRecord) bool {
		return rec.CheckSeq == 1 && rec.GPCode == careAdultGP
	})
	childRec := careWaitCurrent(t, st, childPerson, "child connect", func(rec store.CareRecord) bool {
		return rec.CheckSeq == 1 && rec.GPCode == careChildGP1
	})
	if got := careRequestCount(p, http.MethodGet, "/api/settings/practitioner"); got != 2 {
		t.Fatalf("the connect pass made %d practitioner GET(s), want 2", got)
	}
	if ownerRec.GPName != careAdultGPName || ownerRec.PracticeReg != careAdultPractice ||
		ownerRec.PlatformHost != careAdultHost {
		t.Error("the adult connect observation does not hold the adult fixture")
	}
	if childRec.GPName != careChildGPName1 || childRec.PracticeReg != carePracticeOld ||
		childRec.PlatformHost != careHostBranchOne {
		t.Error("the child connect observation does not hold the child fixture")
	}
	if childRec.ChangedAt != nil {
		t.Error("the first child observation set changed_at")
	}

	// One daily pass at the 24 h anchored due time reads each eligible person
	// once and leaves the child's transition fields untouched.
	passAt := ownerRec.LastCheckedAt
	if childRec.LastCheckedAt != passAt {
		t.Fatal("the connect pass stored different check times for the adult and child")
	}
	// The pass is anchored at its start, which lies between the confirmation and
	// the reads. Its timer must be set before the clock jumps close to it.
	due := p.Clock.WaitTimer(t, confirmedAt.Add(24*time.Hour), time.Unix(passAt, 0).Add(24*time.Hour))
	if target := due.Add(-10 * time.Second); target.After(p.Clock.Now()) {
		p.Clock.Advance(target.Sub(p.Clock.Now()))
	}
	fakeportal.Never(t, func() bool {
		return careRequestCount(p, http.MethodGet, "/api/settings/practitioner") != 2
	})
	p.Clock.AdvanceUntil(t, time.Second, func() bool {
		return careRequestCount(p, http.MethodGet, "/api/settings/practitioner") >= 4
	})
	careWaitCurrent(t, st, ownerPerson, "owner daily pass", func(rec store.CareRecord) bool {
		return rec.CheckSeq == 2
	})
	childRec = careWaitCurrent(t, st, childPerson, "child daily pass", func(rec store.CareRecord) bool {
		return rec.CheckSeq == 2
	})
	if childRec.LastCheckedAt < due.Unix() || childRec.LastCheckedAt > p.Clock.Now().Unix() {
		t.Error("the daily pass stored a check time outside the due window")
	}
	if childRec.ChangedAt != nil || childRec.PracticeReg != carePracticeOld {
		t.Error("the daily pass changed the child's first assignment")
	}

	// Ordinary overview and profile as the child record verified observations
	// under the child only.
	driver := connectMCP(t, info.MCPURL, driverToken)
	careCallOK(t, driver, "health", "overview", careChildCode, map[string]any{})
	childRec = careWaitCurrent(t, st, childPerson, "child overview", func(rec store.CareRecord) bool {
		return rec.CheckSeq == 3 && rec.GPCode == careChildGP1
	})
	careCallOK(t, driver, "health", "profile", careChildCode, map[string]any{})
	childRec = careWaitCurrent(t, st, childPerson, "child profile", func(rec store.CareRecord) bool {
		return rec.CheckSeq == 4 && rec.GPCode == careChildGP1
	})
	ownerAfterReads := careWaitCurrent(t, st, ownerPerson, "owner unchanged by child reads", func(rec store.CareRecord) bool {
		return true
	})
	if ownerAfterReads.CheckSeq != 2 || ownerAfterReads.GPCode != careAdultGP {
		t.Error("the child overview or profile changed the adult's stored care")
	}
	oldValidFrom := childRec.ValidFrom
	oldAssignment := childRec.AssignmentID

	// A target portal's matched operation binds local practice evidence and
	// then reports former membership: only the advisory stale hint changes.
	careCallOK(t, driver, "clinic", "bind_practice", careChildCode, map[string]any{})
	careCallOK(t, driver, "clinic", "leave_practice", careChildCode, map[string]any{})
	hinted := careWaitCurrent(t, st, childPerson, "child stale hint", func(rec store.CareRecord) bool {
		return rec.StaleHint
	})
	if hinted.GPCode != careChildGP1 || hinted.PracticeReg != carePracticeOld ||
		hinted.PlatformHost != careHostBranchOne || hinted.AssignmentID != oldAssignment ||
		hinted.ValidFrom != oldValidFrom || hinted.CheckSeq != 4 || hinted.ChangedAt != nil {
		t.Error("the stale hint changed the stored assignment, route or check sequence")
	}
	probe := connectMCP(t, info.MCPURL, probeToken)
	hintText := careCallOK(t, probe, "health", "care_team", careChildCode, map[string]any{"limit": 5})
	var hintedAnswer struct {
		Data careAnswerJSON `json:"data"`
	}
	if err := json.Unmarshal([]byte(hintText), &hintedAnswer); err != nil {
		t.Fatalf("the hinted care_team answer is not JSON: %v", err)
	}
	if !hintedAnswer.Data.StaleHint || hintedAnswer.Data.Current == nil ||
		hintedAnswer.Data.Current.PluginID != "clinic" || hintedAnswer.Data.ChangedAt != nil {
		t.Error("the hinted care_team answer does not show only the advisory stale hint")
	}

	// Platform move under the same GP appends a route inside the assignment.
	p.SetData("/api/settings/practitioner", careChildCode, carePractitionerBody(
		careChildGP1, careChildGPName1, careChildGPList1, carePracticeNew, careClinicNew,
		carePlatformCode2, carePlatformName2, "https://"+careHostBranchTwo+"/two"))
	careCallOK(t, driver, "health", "overview", careChildCode, map[string]any{})
	moved := careWaitCurrent(t, st, childPerson, "child platform move", func(rec store.CareRecord) bool {
		return rec.CheckSeq == 5 && rec.PracticeReg == carePracticeNew
	})
	if moved.GPCode != careChildGP1 || moved.PlatformHost != careHostBranchTwo ||
		moved.AssignmentID != oldAssignment || moved.ValidFrom != oldValidFrom ||
		moved.ChangedAt != nil || moved.StaleHint {
		t.Error("the platform move did not append a route inside the same open assignment")
	}
	movedPage := careHistory(t, st, childPerson, "after platform move")
	if len(movedPage.Previous) < 1 || movedPage.Previous[0].PracticeReg != carePracticeOld ||
		movedPage.Previous[0].PlatformHost != careHostBranchOne {
		t.Error("the platform move lost the previous route")
	}

	// A real GP change closes the old interval at its last positive check and
	// opens a new assignment with its own changed_at.
	p.SetData("/api/settings/practitioner", careChildCode, carePractitionerBody(
		careChildGP2, careChildGPName2, careChildGPList2, carePracticeNew, careClinicNew,
		carePlatformCode2, carePlatformName2, "https://"+careHostBranchTwo+"/two"))
	careCallOK(t, driver, "health", "profile", careChildCode, map[string]any{})
	changed := careWaitCurrent(t, st, childPerson, "child GP change", func(rec store.CareRecord) bool {
		return rec.GPCode == careChildGP2 && rec.PracticeReg == carePracticeNew
	})
	if changed.AssignmentID == oldAssignment || changed.CheckSeq != 1 {
		t.Error("the GP change did not open a new assignment")
	}
	if changed.ChangedAt == nil || *changed.ChangedAt != changed.ValidFrom {
		t.Error("the GP change did not record its detection time as changed_at")
	}
	if changed.GPName != careChildGPName2 || changed.GPList != careChildGPList2 {
		t.Error("the GP change did not store the new GP fields")
	}
	changedAt := *changed.ChangedAt
	changedPage := careHistory(t, st, childPerson, "after GP change")
	if len(changedPage.Previous) < 2 {
		t.Fatalf("the GP change kept %d previous routes, want both old routes", len(changedPage.Previous))
	}
	if changedPage.Previous[0].PracticeReg != carePracticeNew ||
		changedPage.Previous[1].PracticeReg != carePracticeOld ||
		changedPage.Previous[1].ValidTo == nil {
		t.Error("the closed assignment or its previous routes were not retained")
	}

	// The stored care read returns the new target plugin plus the previous
	// plugin, each projected with that person's own current tool grant.
	childText := careCallOK(t, probe, "health", "care_team", careChildCode, map[string]any{"limit": 5})
	var childAnswer struct {
		Data careAnswerJSON `json:"data"`
	}
	if err := json.Unmarshal([]byte(childText), &childAnswer); err != nil {
		t.Fatalf("the child care_team answer is not JSON: %v", err)
	}
	current := childAnswer.Data.Current
	if current == nil || current.Match != "matched" || current.MatchedBy != "host" ||
		current.PluginID != "clinic2" || !careBoolValue(t, "child current enabled", current.Enabled) ||
		!careBoolValue(t, "child current connected", current.Connected) {
		t.Fatal("the child's current route is not the new clinic2 plugin matched by host")
	}
	if current.GP.Code != careChildGP2 || current.Practice.RegCode != carePracticeNew ||
		current.Platform.Host != careHostBranchTwo ||
		childAnswer.Data.ChangedAt == nil || *childAnswer.Data.ChangedAt != changedAt {
		t.Error("the child's current care projection does not carry the new route and transition time")
	}
	careExpectTools(t, "child clinic2 current", current.GrantedTools,
		careToolJSON{Name: "conversations"}, careToolJSON{Name: "send", Write: true})
	if len(childAnswer.Data.Previous) < 2 {
		t.Fatalf("the child care_team answer has %d previous routes, want both old routes", len(childAnswer.Data.Previous))
	}
	oldRoute := childAnswer.Data.Previous[1]
	if oldRoute.Match != "matched" || oldRoute.PluginID != "clinic" ||
		oldRoute.MatchedBy != "host" || oldRoute.Practice.RegCode != carePracticeOld {
		t.Error("the child's previous route is not matched to the previous clinic plugin")
	}
	careExpectTools(t, "child clinic previous", oldRoute.GrantedTools,
		careToolJSON{Name: "conversations"})
	if oldRoute.ValidTo == nil {
		t.Error("the previous route of the closed assignment has no valid_to")
	}

	ownerText := careCallOK(t, probe, "health", "care_team", "", map[string]any{"limit": 5})
	var ownerAnswer struct {
		Data careAnswerJSON `json:"data"`
	}
	if err := json.Unmarshal([]byte(ownerText), &ownerAnswer); err != nil {
		t.Fatalf("the owner care_team answer is not JSON: %v", err)
	}
	if ownerAnswer.Data.Current == nil || ownerAnswer.Data.Current.PluginID != "clinic" ||
		ownerAnswer.Data.Current.GP.Code != careAdultGP || ownerAnswer.Data.ChangedAt != nil {
		t.Error("the owner's care answer does not retain the adult's own route")
	}
	careExpectTools(t, "owner clinic", ownerAnswer.Data.Current.GrantedTools,
		careToolJSON{Name: "bind_practice"}, careToolJSON{Name: "conversations"},
		careToolJSON{Name: "leave_practice"})
	if clinic2Calls.Load() != 0 {
		t.Error("the stored care read called the clinic2 target tools")
	}

	// The displayed grants match execution: the probe token as the child may
	// run clinic.conversations, while clinic.bind_practice is denied before
	// its handler runs.
	beforeAllowed := clinicCalls.Load()
	careCallOK(t, probe, "clinic", "conversations", careChildCode, map[string]any{})
	if got := clinicCalls.Load(); got != beforeAllowed+1 {
		t.Error("the authorized clinic.conversations call did not invoke its handler exactly once")
	}
	beforeDenied := clinicCalls.Load()
	denied := careCall(t, probe, "clinic", "bind_practice", careChildCode, map[string]any{})
	e2eRequireCode(t, denied, tara.CodeDenied)
	if got := clinicCalls.Load(); got != beforeDenied {
		t.Error("the denied clinic.bind_practice call invoked its handler")
	}

	// The services page shows the observed change with its time. The admin
	// session idled past its limit during the simulated day, so sign in again.
	d.login()
	page := d.page("/")
	if !strings.Contains(page, "Family doctor changed for "+careChildName) {
		t.Error("the services page does not show the child's family doctor change")
	}
	if !strings.Contains(page, time.Unix(changedAt, 0).Local().Format(timeLayoutDaemon)) {
		t.Error("the services page does not show the child's transition time")
	}

	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}

	// A restart recovers the stored session and keeps the notice and history.
	h2, info2, st2 := startCareDaemon(t, dir, p, providers, nil)
	identityControlWaitConnected(t, dir, "clinic")
	identityControlWaitConnected(t, dir, "clinic2")
	d2 := newE2EDashboard(t, info2.DashboardURL)
	d2.login()
	page2 := d2.page("/")
	if !strings.Contains(page2, "Family doctor changed for "+careChildName) ||
		!strings.Contains(page2, time.Unix(changedAt, 0).Local().Format(timeLayoutDaemon)) {
		t.Error("the family doctor change notice was lost after a restart")
	}
	probe2 := connectMCP(t, info2.MCPURL, probeToken)
	restartedText := careCallOK(t, probe2, "health", "care_team", careChildCode, map[string]any{"limit": 5})
	var restarted struct {
		Data careAnswerJSON `json:"data"`
	}
	if err := json.Unmarshal([]byte(restartedText), &restarted); err != nil {
		t.Fatalf("the restarted care_team answer is not JSON: %v", err)
	}
	if restarted.Data.Current == nil || restarted.Data.Current.GP.Code != careChildGP2 ||
		restarted.Data.Current.Practice.RegCode != carePracticeNew ||
		restarted.Data.Current.PluginID != "clinic2" ||
		restarted.Data.ChangedAt == nil || *restarted.Data.ChangedAt != changedAt ||
		len(restarted.Data.Previous) < 2 {
		t.Error("the care history or notice time changed across a restart")
	}
	careExpectTools(t, "restarted child clinic2", restarted.Data.Current.GrantedTools,
		careToolJSON{Name: "conversations"}, careToolJSON{Name: "send", Write: true})
	_ = st2
	if err := h2.stop(t); err != nil {
		t.Errorf("the second run returned %v after its context ended, want nil", err)
	}
}

// timeLayoutDaemon mirrors the dashboard's minute display for the end-to-end
// notice assertion.
const timeLayoutDaemon = "2006-01-02 15:04"

// TestThreeChildOverviewRoutes covers E19-T10k: three synthetic child
// observations through the ordinary overview tool. Two children are at
// branches of one practice (one exact host, one missing host with the verified
// practice registration claim); the third carries only a public name and must
// stay unmatched.
func TestThreeChildOverviewRoutes(t *testing.T) {
	p := fakeportal.New(t)
	p.SetTTL(72 * time.Hour)
	children := [][2]string{
		{careChildCode, careChildName},
		{careSecondChildCode, careSecondChildName},
		{careThirdChildCode, careThirdChildName},
	}
	p.AddPerson(careOwnerCode, careOwnerName)
	for _, child := range children {
		p.AddPerson(child[0], child[1])
		p.AddChild(careOwnerCode, child[0])
	}

	clinic := newCareTargetPlugin(health.New(health.Options{Origin: p.URL}), "clinic", "Clinic One",
		tara.PlatformClaims{
			Hosts:            []string{careHostBranchOne},
			PracticeRegCodes: []string{carePracticeOld},
		})
	clinic2 := newCareTargetPlugin(health.New(health.Options{Origin: p.URL}), "clinic2", publicClinicTitle,
		tara.PlatformClaims{
			Hosts:            []string{careHostBranchTwo},
			PracticeRegCodes: []string{carePracticeNew},
		})
	providers := []service.Provider{health.New(health.Options{Origin: p.URL}), clinic, clinic2}

	var token string
	dir := seedDir(t, func(st *store.Store) {
		if err := st.SetAdminHash(e2eAdminHash, p.Clock.Now().Unix(), nil); err != nil {
			t.Fatalf("SetAdminHash: %v", err)
		}
		careSeedConnected(t, p, st, "clinic", careOwnerCode, careOwnerName, children...)
		careSeedConnected(t, p, st, "clinic2", careOwnerCode, careOwnerName, children...)
		careSeedConnected(t, p, st, "health", careOwnerCode, careOwnerName, children...)
		grants := []store.Grant{{Service: "health", PrincipalID: careOwnerCode, ActorID: careOwnerCode}}
		for _, child := range children {
			grants = append(grants, store.Grant{Service: "health", PrincipalID: careOwnerCode, ActorID: child[0]})
		}
		token = careSeedToken(t, p, st, "care-three", grants)
	})

	h, info, st := startCareDaemon(t, dir, p, providers, nil)
	identityControlWaitConnected(t, dir, "clinic")
	identityControlWaitConnected(t, dir, "clinic2")
	// The recovery connect pass has no practitioner fixtures yet and finishes
	// with four fixed audit rows, one per eligible actor.
	fakeportal.Eventually(t, func() bool { return careAuditCount(t, st) >= 4 })
	identityControlWaitConnected(t, dir, "health")

	// Now give each child its own synthetic observation and record it through
	// the ordinary overview tool.
	type fixture struct {
		child       [2]string
		gp, reg     string
		platformURL string
		platformNam string
		practiceNam string
	}
	fixtures := []fixture{
		{children[0], careChildGP1, carePracticeOld, "https://" + careHostBranchOne + "/branch", carePlatformName1, careClinicOld},
		{children[1], careChildGP1, carePracticeOld, "", carePlatformName2, careClinicOld},
		{children[2], careChildGP1, carePracticeNone, "", publicClinicTitle, publicClinicTitle},
	}
	for _, f := range fixtures {
		p.SetData("/api/settings/practitioner", f.child[0], carePractitionerBody(
			f.gp, careChildGPName1, careChildGPList1, f.reg, f.practiceNam,
			"", f.platformNam, f.platformURL))
		careSetObjectFixtures(p, f.child[0])
	}
	sess := connectMCP(t, info.MCPURL, token)
	for _, f := range fixtures {
		careCallOK(t, sess, "health", "overview", f.child[0], map[string]any{})
		person := carePersonID(t, st, f.child[0])
		rec := careWaitCurrent(t, st, person, "child overview", func(rec store.CareRecord) bool {
			return rec.CheckSeq == 1 && rec.PracticeReg == f.reg
		})
		if rec.GPCode != f.gp || rec.GPName != careChildGPName1 {
			t.Error("an overview observation did not store the child's synthetic practitioner")
		}
	}
	if got := careRequestCount(p, http.MethodGet, "/api/settings/practitioner"); got != 7 {
		t.Fatalf("the three overview reads made %d practitioner GET(s) in total, want 7 (4 failed connect + 3 overview)", got)
	}

	checkRoute := func(childCode, wantMatch, wantBy, wantPlugin string) {
		t.Helper()
		text := careCallOK(t, sess, "health", "care_team", childCode, map[string]any{"limit": 5})
		var answer struct {
			Data careAnswerJSON `json:"data"`
		}
		if err := json.Unmarshal([]byte(text), &answer); err != nil {
			t.Fatalf("the care_team answer is not JSON: %v", err)
		}
		if answer.Data.Current == nil {
			t.Fatal("the care_team answer has no current route")
		}
		cur := answer.Data.Current
		if cur.Match != wantMatch || cur.MatchedBy != wantBy || cur.PluginID != wantPlugin {
			t.Errorf("route match = {%q, %q, %q}, want {%q, %q, %q}",
				cur.Match, cur.MatchedBy, cur.PluginID, wantMatch, wantBy, wantPlugin)
		}
		if len(answer.Data.Previous) != 0 || !answer.Data.Complete {
			t.Error("a first observation unexpectedly produced history or an incomplete page")
		}
	}
	checkRoute(children[0][0], "matched", "host", "clinic")
	checkRoute(children[1][0], "matched", "organization_reg_code", "clinic")
	checkRoute(children[2][0], "unknown", "none", "")

	// The two branch children share one verified practice registration while
	// keeping their distinct hosts (exact and absent).
	first := careHistory(t, st, carePersonID(t, st, children[0][0]), "first child")
	second := careHistory(t, st, carePersonID(t, st, children[1][0]), "second child")
	if first.Current == nil || second.Current == nil ||
		first.Current.PracticeReg != carePracticeOld || second.Current.PracticeReg != carePracticeOld ||
		first.Current.PlatformHost != careHostBranchOne || second.Current.PlatformHost != "" {
		t.Error("the two branch children did not keep the shared practice and distinct hosts")
	}

	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

// TestCareNoImplicitAction covers E19-T10k: the stored care_team read and the
// services page proving it cause no target tool call, portal request, login,
// switch, refresh or send.
func TestCareNoImplicitAction(t *testing.T) {
	p := fakeportal.New(t)
	p.SetTTL(72 * time.Hour)
	p.AddPerson(careOwnerCode, careOwnerName)
	p.AddPerson(careChildCode, careChildName)
	p.AddChild(careOwnerCode, careChildCode)
	p.SetData("/api/settings/practitioner", careOwnerCode, carePractitionerBody(
		careAdultGP, careAdultGPName, careAdultGPList, careAdultPractice, careAdultClinic,
		careAdultPlatform, careAdultPlatName, "https://"+careAdultHost))
	p.SetData("/api/settings/practitioner", careChildCode, carePractitionerBody(
		careChildGP1, careChildGPName1, careChildGPList1, carePracticeOld, careClinicOld,
		carePlatformCode1, carePlatformName1, "https://"+careHostBranchOne))

	var clinicCalls, clinic2Calls atomic.Int64
	clinic := newCareTargetPlugin(health.New(health.Options{Origin: p.URL}), "clinic", "Clinic One",
		tara.PlatformClaims{Hosts: []string{careHostBranchOne}, PracticeRegCodes: []string{carePracticeOld}},
		careTargetTool("conversations", false, &clinicCalls, nil),
		careTargetTool("send", true, &clinicCalls, nil),
	)
	clinic2 := newCareTargetPlugin(health.New(health.Options{Origin: p.URL}), "clinic2", "Clinic Two",
		tara.PlatformClaims{Hosts: []string{careHostBranchTwo}, PracticeRegCodes: []string{carePracticeNew}},
		careTargetTool("messages", false, &clinic2Calls, nil),
	)
	providers := []service.Provider{health.New(health.Options{Origin: p.URL}), clinic, clinic2}

	var token string
	dir := seedDir(t, func(st *store.Store) {
		if err := st.SetAdminHash(e2eAdminHash, p.Clock.Now().Unix(), nil); err != nil {
			t.Fatalf("SetAdminHash: %v", err)
		}
		careSeedConnected(t, p, st, "health", careOwnerCode, careOwnerName,
			[2]string{careChildCode, careChildName})
		careSeedConnected(t, p, st, "clinic", careOwnerCode, careOwnerName,
			[2]string{careChildCode, careChildName})
		careSeedConnected(t, p, st, "clinic2", careOwnerCode, careOwnerName,
			[2]string{careChildCode, careChildName})
		at := p.Clock.Now().Unix()
		for _, item := range []struct {
			actor, gp, reg, host string
		}{
			{careOwnerCode, careAdultGP, careAdultPractice, careAdultHost},
			{careChildCode, careChildGP1, carePracticeOld, careHostBranchOne},
		} {
			if err := st.RecordCare("health", careOwnerCode, item.actor, store.CareRecord{
				GPCode: item.gp, GPName: "Doctor", GPList: "List",
				PracticeReg: item.reg, PracticeName: "Clinic",
				PlatformCode: "PC", PlatformName: "Platform", PlatformHost: item.host,
			}, at); err != nil {
				t.Fatalf("record care for the no-action fixture: %v", err)
			}
		}
		token = careSeedToken(t, p, st, "care-noaction", []store.Grant{
			{Service: "health", PrincipalID: careOwnerCode, ActorID: careOwnerCode},
			{Service: "health", PrincipalID: careOwnerCode, ActorID: careChildCode},
			{Service: "clinic", PrincipalID: careOwnerCode, ActorID: careChildCode, Write: true},
			{Service: "clinic2", PrincipalID: careOwnerCode, ActorID: careChildCode},
		})
	})

	h, info, st := startCareDaemon(t, dir, p, providers, nil)
	identityControlWaitConnected(t, dir, "clinic")
	identityControlWaitConnected(t, dir, "clinic2")
	identityControlWaitConnected(t, dir, "health")
	fakeportal.Eventually(t, func() bool { return careAuditCount(t, st) >= 2 })
	baselineAudit := len(func() []store.AuditRow {
		rows, err := st.AuditList(0, 200)
		if err != nil {
			t.Fatalf("AuditList failed")
		}
		return rows
	}())
	clinicCalls.Store(0)
	clinic2Calls.Store(0)
	p.ResetRequests()

	d := newE2EDashboard(t, info.DashboardURL)
	d.login()
	sess := connectMCP(t, info.MCPURL, token)
	text := careCallOK(t, sess, "health", "care_team", careChildCode, map[string]any{"limit": 5})
	var answer struct {
		Data careAnswerJSON `json:"data"`
	}
	if err := json.Unmarshal([]byte(text), &answer); err != nil {
		t.Fatalf("the care_team answer is not JSON: %v", err)
	}
	if answer.Data.Current == nil || answer.Data.Current.PluginID != "clinic" {
		t.Fatal("the care_team answer did not match the stored clinic route")
	}
	careExpectTools(t, "no-action child clinic", answer.Data.Current.GrantedTools,
		careToolJSON{Name: "conversations"}, careToolJSON{Name: "send", Write: true})
	page := d.page("/")
	if strings.Contains(page, "Family doctor changed for") {
		t.Error("the initial no-action fixture produced a change notice")
	}

	if reqs := p.Requests(); len(reqs) != 0 {
		t.Errorf("the stored read or services page sent %d portal request(s), want 0", len(reqs))
	}
	if got := clinicCalls.Load(); got != 0 {
		t.Errorf("the stored read called clinic tools %d time(s), want 0", got)
	}
	if got := clinic2Calls.Load(); got != 0 {
		t.Errorf("the stored read called clinic2 tools %d time(s), want 0", got)
	}
	rows, err := st.AuditList(0, 200)
	if err != nil {
		t.Fatalf("AuditList failed")
	}
	foundCareCall := false
	for _, row := range rows {
		if row.Service == "clinic" || row.Service == "clinic2" ||
			row.Tool == "send" || row.Tool == "messages" || row.Tool == "conversations" {
			t.Errorf("an unexpected target or message audit row was written")
		}
		if row.Kind == "call" && row.Service == "health" && row.Tool == "care_team" && row.Outcome == "ok" {
			foundCareCall = true
		}
	}
	if !foundCareCall {
		t.Error("the care_team call was not audited")
	}
	if len(rows) < baselineAudit+1 {
		t.Error("the audit did not grow by the one care_team call row")
	}
	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

// TestCarePrivacy covers E19-T10k: personal and care markers never reach the
// daemon logs, raw audit storage, dashboard URLs and redirects, the control
// socket or the pages that have no business showing them. The authenticated
// audit page may resolve the person's own name, but not care details.
func TestCarePrivacy(t *testing.T) {
	const (
		personMarker  = "PrivPersonMarker"
		careMarker    = "PrivCareMarker"
		ownerName     = "Mari " + personMarker
		childName     = "Jaan " + personMarker
		privacyGP     = "GP-" + careMarker
		privacyGPName = "Doctor " + careMarker
		privacyClinic = "Clinic " + careMarker
		privacyHost   = "privcare.example"
	)
	p := fakeportal.New(t)
	p.SetTTL(72 * time.Hour)
	p.AddPerson(careOwnerCode, ownerName)
	p.AddPerson(careChildCode, childName)
	p.AddChild(careOwnerCode, careChildCode)
	p.SetData("/api/settings/practitioner", careOwnerCode, carePractitionerBody(
		"GA1", "Doctor Adult", "Adult List", careAdultPractice, "Adult Clinic",
		"PA", "Adult Platform", "https://"+careAdultHost))
	p.SetData("/api/settings/practitioner", careChildCode, carePractitionerBody(
		privacyGP, privacyGPName, "Private List", carePracticeOld, privacyClinic,
		"PC-"+careMarker, "Platform "+careMarker, "https://"+privacyHost+"/care"))

	providers := []service.Provider{health.New(health.Options{Origin: p.URL})}
	var token string
	var changedAt int64
	dir := seedDir(t, func(st *store.Store) {
		if err := st.SetAdminHash(e2eAdminHash, p.Clock.Now().Unix(), nil); err != nil {
			t.Fatalf("SetAdminHash: %v", err)
		}
		careSeedConnected(t, p, st, "health", careOwnerCode, ownerName,
			[2]string{careChildCode, childName})
		base := p.Clock.Now().Unix()
		if err := st.RecordCare("health", careOwnerCode, careChildCode, store.CareRecord{
			GPCode: "GOLD", GPName: "Old Doctor", GPList: "Old List",
			PracticeReg: "00000001", PracticeName: "Old Clinic",
			PlatformCode: "POLD", PlatformName: "Old Platform", PlatformHost: "old.example",
		}, base); err != nil {
			t.Fatalf("recording the initial privacy fixture: %v", err)
		}
		changedAt = base + 600
		if err := st.RecordCare("health", careOwnerCode, careChildCode, store.CareRecord{
			GPCode: privacyGP, GPName: privacyGPName, GPList: "Private List",
			PracticeReg: carePracticeOld, PracticeName: privacyClinic,
			PlatformCode: "PC-" + careMarker, PlatformName: "Platform " + careMarker,
			PlatformHost: privacyHost,
		}, changedAt); err != nil {
			t.Fatalf("recording the changed privacy fixture: %v", err)
		}
		token = careSeedToken(t, p, st, "care-privacy", []store.Grant{
			{Service: "health", PrincipalID: careOwnerCode, ActorID: careOwnerCode},
			{Service: "health", PrincipalID: careOwnerCode, ActorID: careChildCode},
		})
	})

	logs := &ctlLogCapture{}
	h, info, st := startCareDaemon(t, dir, p, providers, logs)
	identityControlWaitConnected(t, dir, "health")
	fakeportal.Eventually(t, func() bool { return careAuditCount(t, st) >= 2 })

	d := newE2EDashboard(t, info.DashboardURL)
	urls := &identityURLRecorder{base: http.DefaultTransport}
	d.http.Transport = urls
	d.login()
	sess := connectMCP(t, info.MCPURL, token)
	careCallOK(t, sess, "health", "care_team", careChildCode, map[string]any{"limit": 5})

	servicesPage := d.page("/")
	if !strings.Contains(servicesPage, "Family doctor changed for "+childName) {
		t.Error("the services page does not show the changed person's notice")
	}
	secrets := []string{
		careOwnerCode, careChildCode, personMarker, careMarker,
		privacyGP, privacyGPName, privacyClinic, privacyHost,
	}
	pageSecrets := []string{
		careOwnerCode, careChildCode, careMarker,
		privacyGP, privacyGPName, privacyClinic, privacyHost,
	}
	identityNoSecrets(t, "the services page", servicesPage, pageSecrets...)

	rows, err := st.AuditList(0, 200)
	if err != nil {
		t.Fatalf("AuditList failed")
	}
	if len(rows) == 0 {
		t.Fatal("the audit holds no rows")
	}
	for _, row := range rows {
		identityNoSecrets(t, "an audit row", strings.Join([]string{
			row.Kind, row.Agent, row.Service, row.Tool,
			row.RequestedActor, row.VerifiedActor, row.Outcome,
		}, "\x00"), secrets...)
	}
	identityNoSecrets(t, "the daemon log", logs.String(), secrets...)
	for _, raw := range urls.texts() {
		identityNoSecrets(t, "a dashboard URL or redirect", raw, secrets...)
	}
	statuses, controlText := identityControlServices(t, dir)
	if len(statuses) == 0 {
		t.Fatal("the control socket reported no services")
	}
	identityNoSecrets(t, "the control socket answer", controlText, secrets...)

	auditPage := d.page("/audit")
	identityNoSecrets(t, "the audit page", auditPage,
		careMarker, privacyGP, privacyGPName, privacyClinic, privacyHost)

	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}
