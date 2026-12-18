package router

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// careTool is one declared tool of a matched target portal that a token may
// call for the care route's person.
type careTool struct {
	Name  string `json:"name"`
	Write bool   `json:"write"`
}

// careRoute is the platform identity of one stored care route: the normalized
// platform host, when known, and the eight-digit practice registration.
type careRoute struct {
	Host        string
	PracticeReg string
}

// careTarget is the projection of one care route onto a target portal for one
// token and one registry person: the matched plugin, its availability and the
// tools the token may use for this particular person. Only the plugin ID, the
// two availability flags and the granted tools are exposed; no other patient,
// principal, contact, grant or session data is carried here.
type careTarget struct {
	Match        string     `json:"match"`
	MatchedBy    string     `json:"matched_by"`
	PluginID     string     `json:"plugin_id,omitempty"`
	Enabled      *bool      `json:"enabled,omitempty"`
	Connected    *bool      `json:"connected,omitempty"`
	Message      string     `json:"message,omitempty"`
	GrantedTools []careTool `json:"granted_tools"`
}

// buildPlatformIndex derives the immutable validated platform index from the
// services the router knows. A bare test fixture without a manifest declares no
// claims; a manifest declaring invalid or duplicate claims is refused by the
// shared constructor. The router never consults the catalog implementation.
func buildPlatformIndex(services []service.Provider) (*tara.PlatformIndex, error) {
	claims := make(map[string]tara.PlatformClaims)
	for _, p := range services {
		if p == nil {
			continue
		}
		plugin, ok := p.(service.Plugin)
		if !ok {
			continue
		}
		claims[p.Name()] = plugin.Manifest().Policy.Platforms
	}
	return tara.NewPlatformIndex(claims)
}

// careTargets resolves each distinct route once for one agent and one registry
// person, keeping the input order. Distinct previous plugin matches therefore
// stay independently projected for care history.
func (r *Router) careTargets(a agent, personID int64, routes []careRoute) ([]careTarget, error) {
	out := make([]careTarget, len(routes))
	resolved := make(map[careRoute]careTarget)
	for i, route := range routes {
		target, cached := resolved[route]
		if !cached {
			var err error
			target, err = r.careTarget(a, personID, route)
			if err != nil {
				return nil, err
			}
			resolved[route] = target
		}
		out[i] = cloneCareTarget(target)
	}
	return out, nil
}

// cloneCareTarget copies the granted tool list so one route's result cannot be
// changed through another.
func cloneCareTarget(t careTarget) careTarget {
	tools := make([]careTool, len(t.GrantedTools))
	copy(tools, t.GrantedTools)
	t.GrantedTools = tools
	return t
}

// careTarget resolves one care route for one agent and one registry person.
func (r *Router) careTarget(a agent, personID int64, route careRoute) (careTarget, error) {
	target := careTarget{
		Match:        "unknown",
		MatchedBy:    "none",
		Message:      careUnknownPlatformMessage,
		GrantedTools: make([]careTool, 0),
	}
	if r.platforms == nil {
		return target, nil
	}
	pluginID, matchedBy := r.platforms.Match(route.Host, route.PracticeReg)
	if pluginID == "" {
		return target, nil
	}
	p, found := r.careProvider(pluginID)
	if !found {
		return target, nil
	}

	st, err := r.opt.Broker.Status(pluginID)
	if err != nil {
		return careTarget{}, err
	}
	target.Match = "matched"
	target.MatchedBy = matchedBy
	target.PluginID = pluginID
	target.Message = ""
	target.setAvailability(st)

	principalID := st.PrincipalID()
	if principalID == "" {
		return target, nil
	}

	// Resolve the one local actor of the target principal that is exactly the
	// route's registry person. An unenrolled principal, an unsupported child
	// and an ambiguous match all leave no actor.
	actorID, err := r.careLocalActor(pluginID, principalID, personID)
	if err != nil {
		return careTarget{}, err
	}

	// The status, the cached roster and the registry reads are separate: the
	// principal must still be the same after the snapshot, or no permission is
	// reported under either principal.
	after, err := r.opt.Broker.Status(pluginID)
	if err != nil {
		return careTarget{}, err
	}
	target.setAvailability(after)
	if after.PrincipalID() != principalID || actorID == "" {
		return target, nil
	}

	target.GrantedTools = r.careGrantedTools(a, p, pluginID, principalID, actorID)
	return target, nil
}

// setAvailability records the two readiness flags of a matched plugin.
func (t *careTarget) setAvailability(st tara.Status) {
	t.Enabled = careFlag(st.State != tara.StateDisabled)
	t.Connected = careFlag(st.State == tara.StateConnected)
}

// careLocalActor maps the route's registry person to the target principal
// itself or to one independently verified represented actor of it.
func (r *Router) careLocalActor(serviceName, principalID string, personID int64) (string, error) {
	principalPerson, err := r.opt.Store.LoginPerson(serviceName, principalID)
	switch {
	case err == nil && principalPerson == personID:
		return principalID, nil
	case err == nil:
		actors, err := r.opt.Broker.Actors(serviceName)
		if err != nil {
			return "", err
		}
		if !careRosterHasPrincipal(actors, principalID) {
			return "", nil
		}
		return r.careRepresentedActor(serviceName, principalID, personID, actors)
	case errors.Is(err, store.ErrNotFound):
		return "", nil
	default:
		return "", err
	}
}

// careProvider returns the declared provider of one matched plugin.
func (r *Router) careProvider(name string) (service.Provider, bool) {
	for _, p := range r.opt.Services {
		if p != nil && p.Name() == name {
			return p, true
		}
	}
	return nil, false
}

// careRosterHasPrincipal reports whether the cached actor snapshot belongs to
// this principal: it must carry exactly one SELF row naming the principal. A
// snapshot taken while another principal's roster was cached is refused even
// when the status reads the original principal again around it.
func careRosterHasPrincipal(actors []tara.KnownActor, principalID string) bool {
	selfRows := 0
	for _, actor := range actors {
		if actor.Relation != "SELF" {
			continue
		}
		if actor.ID != principalID {
			return false
		}
		selfRows++
	}
	return selfRows == 1
}

// careRepresentedActor finds the single cached actor of the target principal
// that is an independently verified represented person for this registry
// person. A refused, company, non-person or ambiguous row is never selected.
func (r *Router) careRepresentedActor(serviceName, principalID string, personID int64, actors []tara.KnownActor) (string, error) {
	found := ""
	for _, actor := range actors {
		if actor.ID == "" || actor.ID == principalID {
			continue
		}
		if actor.Kind != "person" {
			continue
		}
		if actor.Switchable != tara.SwitchYes && actor.Switchable != tara.SwitchUnknown {
			continue
		}
		code, ok := careActorCode(serviceName, actor.ID)
		if !ok {
			continue
		}
		identity, err := r.opt.Store.KnownIdentity(code)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return "", err
		}
		if identity.PersonID != personID {
			continue
		}
		if !careHasSource(identity, serviceName, "represented") {
			continue
		}
		if found != "" {
			// Two local actors claiming the same registry person is not
			// evidence for either of them.
			return "", nil
		}
		found = actor.ID
	}
	return found, nil
}

// careActorCode applies the documented portal decoding to one local actor id
// and returns the canonical eleven-digit Estonian personal code, if any.
func careActorCode(serviceName, actorID string) (string, bool) {
	code := actorID
	if serviceName == "eesti" && strings.HasPrefix(code, "EE") {
		code = code[len("EE"):]
	}
	if len(code) != 11 {
		return "", false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return "", false
		}
	}
	return code, true
}

// careHasSource reports whether the registry identity carries evidence from
// this service in exactly this role.
func careHasSource(identity store.KnownIdentity, serviceName, role string) bool {
	for _, source := range identity.Sources {
		if source.Service == serviceName && source.Role == role {
			return true
		}
	}
	return false
}

// careGrantedTools filters the declared tools of the matched plugin through
// mayCall for this exact target principal and actor, and returns the sorted
// names with their read or write indication.
func (r *Router) careGrantedTools(a agent, p service.Provider, serviceName, principalID, actorID string) []careTool {
	out := make([]careTool, 0)
	for _, tool := range p.Tools() {
		if !a.mayCall(serviceName, principalID, actorID, tool) {
			continue
		}
		out = append(out, careTool{Name: tool.Name, Write: tool.Write})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// careFlag returns a pointer to one availability flag so that an unknown
// platform can omit both flags while a matched one always carries them.
func careFlag(v bool) *bool {
	return &v
}

// The stored care_team read of contracts section 11: one independently
// grantable read descriptor, served from stored evidence without any portal
// operation.
const (
	careTeamToolName           = "care_team"
	careUnknownPlatformMessage = "platform unknown to the broker"
	// careResultBudget keeps the 2 KiB headroom of contracts section 7 under
	// the agent result limit for the stored care page.
	careResultBudget = tara.ResultLimit - 2048
)

// careTeamEntry is one stored care route projected into the answer of
// contracts section 11.
type careTeamEntry struct {
	Source       string           `json:"source"`
	GP           careTeamGP       `json:"gp"`
	Practice     careTeamPractice `json:"practice"`
	Platform     careTeamPlatform `json:"platform"`
	ValidFrom    *int64           `json:"valid_from"`
	ValidTo      *int64           `json:"valid_to"`
	FirstSeen    *int64           `json:"first_seen"`
	LastSeen     *int64           `json:"last_seen"`
	RecordedAt   *int64           `json:"recorded_at,omitempty"`
	Match        string           `json:"match"`
	MatchedBy    string           `json:"matched_by"`
	PluginID     string           `json:"plugin_id,omitempty"`
	Enabled      *bool            `json:"enabled,omitempty"`
	Connected    *bool            `json:"connected,omitempty"`
	Message      string           `json:"message,omitempty"`
	GrantedTools []careTool       `json:"granted_tools"`
}

type careTeamGP struct {
	Code string `json:"code"`
	Name string `json:"name"`
	List string `json:"list"`
}

type careTeamPractice struct {
	RegCode string `json:"reg_code"`
	Name    string `json:"name"`
}

type careTeamPlatform struct {
	Code string `json:"code"`
	Name string `json:"name"`
	Host string `json:"host"`
}

// careTeamAnswer is the data object of the stored care_team read.
type careTeamAnswer struct {
	Current       *careTeamEntry  `json:"current"`
	LastCheckedAt *int64          `json:"last_checked_at"`
	ChangedAt     *int64          `json:"changed_at"`
	StaleHint     bool            `json:"stale_hint"`
	Previous      []careTeamEntry `json:"previous"`
	Complete      bool            `json:"complete"`
	NextBefore    *int64          `json:"next_before,omitempty"`
}

// careSourceSnapshot is the verified source scope of one stored read: the
// enrolled source principal, the current cached subject and their registry
// person reference.
type careSourceSnapshot struct {
	principal tara.Actor
	subject   tara.Actor
	personID  int64
	ownerID   int64
}

func careNoAccessError() error {
	return tara.Errf(tara.CodeDenied, "no access to this service")
}

func careNotAllowedActorError() error {
	return tara.Errf(tara.CodeDenied, "not allowed to act as this identity")
}

func careDisabledError() error {
	return tara.Errf(tara.CodeNotConnected, "service disabled")
}

func careStateError() error {
	return tara.Errf(tara.CodeStorage, "could not read state")
}

// isStoredCareTool reports whether tool is the one compiled stored care_team
// descriptor of the registered care source.
func isStoredCareTool(p service.Provider, tool service.Tool) bool {
	if p == nil || tool.Handler == nil {
		return false
	}
	if _, ok := p.(tara.CareSource); !ok {
		return false
	}
	return tool.Name == careTeamToolName && tool.StoredRead == careTeamToolName &&
		!tool.Write && tool.Effect == ""
}

// snapshotCareSource reads the enabled source state and the current cached
// actor evidence in a consistent status/actor/status snapshot. It allows any
// enabled state, including disconnected, and resolves the registry person of
// the principal itself or one cached represented person.
func (r *Router) snapshotCareSource(serviceName, as string) (careSourceSnapshot, error) {
	before, err := r.opt.Broker.Status(serviceName)
	if err != nil {
		return careSourceSnapshot{}, careStateError()
	}
	if before.State == tara.StateDisabled {
		return careSourceSnapshot{}, careDisabledError()
	}
	principalID := before.PrincipalID()
	if before.Principal == nil || principalID == "" {
		return careSourceSnapshot{}, careNotAllowedActorError()
	}
	principal := *before.Principal
	actors, err := r.opt.Broker.Actors(serviceName)
	if err != nil {
		return careSourceSnapshot{}, careStateError()
	}
	after, err := r.opt.Broker.Status(serviceName)
	if err != nil {
		return careSourceSnapshot{}, careStateError()
	}
	if after.State == tara.StateDisabled {
		return careSourceSnapshot{}, careDisabledError()
	}
	if after.Principal == nil || after.Principal.ID != principalID {
		return careSourceSnapshot{}, careNotAllowedActorError()
	}

	if as == "" || as == principalID {
		personID, err := r.opt.Store.LoginPerson(serviceName, principalID)
		if errors.Is(err, store.ErrNotFound) {
			return careSourceSnapshot{}, careNotAllowedActorError()
		}
		if err != nil {
			return careSourceSnapshot{}, careStateError()
		}
		if personID <= 0 {
			return careSourceSnapshot{}, careNotAllowedActorError()
		}
		return careSourceSnapshot{principal: principal, subject: principal, personID: personID, ownerID: personID}, nil
	}

	if !careRosterHasPrincipal(actors, principalID) {
		return careSourceSnapshot{}, careNotAllowedActorError()
	}
	var actor tara.KnownActor
	found := false
	for _, candidate := range actors {
		if candidate.ID == as {
			actor = candidate
			found = true
			break
		}
	}
	if !found || actor.ID == "" || actor.Kind != "person" || actor.Switchable == tara.SwitchNo {
		return careSourceSnapshot{}, careNotAllowedActorError()
	}
	code, ok := careActorCode(serviceName, actor.ID)
	if !ok {
		return careSourceSnapshot{}, careNotAllowedActorError()
	}
	ownerID, err := r.opt.Store.LoginPerson(serviceName, principalID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return careSourceSnapshot{}, careNotAllowedActorError()
		}
		return careSourceSnapshot{}, careStateError()
	}
	if ownerID <= 0 {
		return careSourceSnapshot{}, careNotAllowedActorError()
	}
	identity, err := r.opt.Store.KnownIdentity(code)
	if errors.Is(err, store.ErrNotFound) {
		return careSourceSnapshot{}, careNotAllowedActorError()
	}
	if err != nil {
		return careSourceSnapshot{}, careStateError()
	}
	if identity.PersonID <= 0 || !careHasSource(identity, serviceName, "represented") {
		return careSourceSnapshot{}, careNotAllowedActorError()
	}
	subject := tara.Actor{ID: actor.ID, Name: actor.Name, Kind: actor.Kind, Relation: actor.Relation}
	return careSourceSnapshot{principal: principal, subject: subject, personID: identity.PersonID, ownerID: ownerID}, nil
}

// handleStoredCare serves the one stored care_team descriptor without
// Broker.Run, network, switch, login, refresh or any care write. It opens the
// audit row before reading, finishes it before delivery and rechecks the stored
// principal, actor and fresh token grants before returning the projection.
func (r *Router) handleStoredCare(ctx context.Context, a agent, in callArgs,
	args json.RawMessage, p service.Provider, tool service.Tool,
	initialPrincipal string) (*mcp.CallToolResult, error) {

	denied := func(err error) (*mcp.CallToolResult, error) {
		return r.failAudited(a, "denied", in.Service, in.Tool, in.As, err)
	}
	snap, err := r.snapshotCareSource(in.Service, in.As)
	if err != nil {
		return denied(err)
	}
	if snap.principal.ID != initialPrincipal {
		return denied(careNotAllowedActorError())
	}
	if !a.mayUse(in.Service, snap.principal.ID) {
		return denied(careNoAccessError())
	}
	if !a.mayActAs(in.Service, snap.principal.ID, in.As) {
		return denied(careNotAllowedActorError())
	}
	if !a.mayCall(in.Service, snap.principal.ID, in.As, tool) {
		return denied(tara.Errf(tara.CodeDenied, "%s", toolDenial(a, in.Service, snap.principal.ID, in.As, tool)))
	}

	auditID, err := r.opt.Store.AuditBegin(store.AuditRow{
		At:             r.opt.Clock.Now().Unix(),
		Agent:          a.label,
		Service:        in.Service,
		Tool:           in.Tool,
		RequestedActor: in.As,
	})
	if err != nil {
		r.logError("router: cannot open the audit row of a call", err)
		return auditRefusal()
	}
	refuse := func(err error) (*mcp.CallToolResult, error) {
		if ferr := r.finishStoredAudit(auditID, snap.subject.ID, err); ferr != nil {
			return auditRefusal()
		}
		return errResult(err)
	}

	query, qerr := runStoredCareQuery(ctx, tool, args)
	if qerr != nil {
		return refuse(qerr)
	}
	if query.Before < 0 || query.Limit < 1 || query.Limit > 20 {
		return refuse(tara.Errf(tara.CodeBadRequest, "invalid arguments"))
	}

	view, err := r.loadCareView(in.Service, snap, query.Before, query.Limit)
	if err != nil {
		return refuse(tara.Errf(tara.CodeStorage, "could not read care history"))
	}

	// Reload the token and re-check the source scope before projecting target
	// capabilities, so a revoked token or changed grant cannot leak data.
	fresh, ok, err := r.reload(a)
	if err != nil {
		return refuse(tara.Errf(tara.CodeStorage, "could not check the token"))
	}
	if !ok {
		return refuse(tara.Errf(tara.CodeDenied, "not allowed to use this token"))
	}
	if !fresh.mayUse(in.Service, snap.principal.ID) {
		return refuse(careNoAccessError())
	}
	if !fresh.mayActAs(in.Service, snap.principal.ID, in.As) {
		return refuse(careNotAllowedActorError())
	}
	if !fresh.mayCall(in.Service, snap.principal.ID, in.As, tool) {
		return refuse(tara.Errf(tara.CodeDenied, "%s", toolDenial(fresh, in.Service, snap.principal.ID, in.As, tool)))
	}
	mid, err := r.snapshotCareSource(in.Service, in.As)
	if err != nil {
		return refuse(err)
	}
	if mid.principal.ID != snap.principal.ID || mid.subject.ID != snap.subject.ID || mid.personID != snap.personID {
		return refuse(careNotAllowedActorError())
	}

	for attempt := 0; ; attempt++ {
		routes := view.routes()
		targets, err := r.careTargets(fresh, snap.personID, routes)
		if err != nil {
			return refuse(careStateError())
		}
		answer, previous, previousIDs, moreBefore := careAnswerFromView(view, targets)
		body, err := r.encodeCarePage(snap.subject, answer, previous, previousIDs, moreBefore)
		if err != nil {
			return refuse(err)
		}

		// Final source snapshot first, then the target capability recheck, then
		// the care view recheck so a Health result committed during the target
		// recheck still wins, and the token/grant reload last immediately before
		// audit completion.
		finalSnap, err := r.snapshotCareSource(in.Service, in.As)
		if err != nil {
			return refuse(err)
		}
		if finalSnap.principal.ID != snap.principal.ID ||
			finalSnap.subject.ID != snap.subject.ID ||
			finalSnap.personID != snap.personID {
			return refuse(careNotAllowedActorError())
		}
		rechecked, err := r.careTargets(fresh, snap.personID, routes)
		if err != nil {
			return refuse(careStateError())
		}
		if !reflect.DeepEqual(targets, rechecked) {
			return refuse(careNotAllowedActorError())
		}
		finalView, err := r.loadCareView(in.Service, snap, query.Before, query.Limit)
		if err != nil {
			return refuse(tara.Errf(tara.CodeStorage, "could not read care history"))
		}
		if !reflect.DeepEqual(view, finalView) {
			if attempt < 2 {
				view = finalView
				continue
			}
			return refuse(careStateError())
		}
		latest, ok, err := r.reload(fresh)
		if err != nil {
			return refuse(tara.Errf(tara.CodeStorage, "could not check the token"))
		}
		if !ok {
			return refuse(tara.Errf(tara.CodeDenied, "not allowed to use this token"))
		}
		if latest.tokenID != fresh.tokenID || !reflect.DeepEqual(latest.grants, fresh.grants) {
			return refuse(tara.Errf(tara.CodeDenied, "not allowed to use this tool"))
		}
		if !latest.mayUse(in.Service, snap.principal.ID) ||
			!latest.mayActAs(in.Service, snap.principal.ID, in.As) ||
			!latest.mayCall(in.Service, snap.principal.ID, in.As, tool) {
			return refuse(tara.Errf(tara.CodeDenied, "%s", toolDenial(latest, in.Service, snap.principal.ID, in.As, tool)))
		}
		if ferr := r.finishStoredAudit(auditID, snap.subject.ID, nil); ferr != nil {
			return auditRefusal()
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: string(body)}},
		}, nil
	}
}

// runStoredCareQuery calls the pure stored query decoder with no operation and
// contains a plugin panic as one fixed upstream error.
func runStoredCareQuery(ctx context.Context, tool service.Tool, args json.RawMessage) (query service.CareQuery, err error) {
	defer func() {
		if recover() != nil {
			query, err = service.CareQuery{}, tara.Errf(tara.CodeUpstream, "internal error")
		}
	}()
	result, err := tool.Handler(ctx, nil, args)
	if err != nil {
		return service.CareQuery{}, err
	}
	q, ok := result.(service.CareQuery)
	if !ok {
		return service.CareQuery{}, tara.Errf(tara.CodeUpstream, "invalid stored query")
	}
	return q, nil
}

// careView is one consistent stored care view of the source: either Health
// history, the qualifying uncleared owner statement, or unknown care.
type careView struct {
	page  store.CarePage
	owner *store.CareStatement
}

// routes returns the distinct care routes in projection order.
func (v careView) routes() []careRoute {
	if v.owner != nil {
		return []careRoute{{Host: v.owner.PlatformHost}}
	}
	if v.page.Current == nil {
		return nil
	}
	routes := make([]careRoute, 0, 1+len(v.page.Previous))
	routes = append(routes, careRoute{
		Host: v.page.Current.PlatformHost, PracticeReg: v.page.Current.PracticeReg,
	})
	for _, record := range v.page.Previous {
		routes = append(routes, careRoute{Host: record.PlatformHost, PracticeReg: record.PracticeReg})
	}
	return routes
}

// loadCareView reads the stored care view of one authorized source snapshot.
// Health evidence always wins; only when it has no current assignment is the
// qualifying owner fallback read, and Health is read again right after so a
// concurrent Health result cannot be hidden behind an owner statement.
func (r *Router) loadCareView(serviceName string, snap careSourceSnapshot,
	before int64, limit int) (careView, error) {
	page, err := r.opt.Store.CareHistory(snap.personID, serviceName, before, limit)
	if err != nil {
		return careView{}, err
	}
	view := careView{page: page}
	if page.Current != nil {
		return view, nil
	}
	if snap.ownerID > 0 {
		stmt, eligible, err := r.opt.Store.OwnerCare(snap.ownerID, snap.personID)
		if err != nil {
			return careView{}, err
		}
		if eligible && stmt.Revision > 0 && !stmt.Cleared {
			view.owner = &stmt
		}
		again, err := r.opt.Store.CareHistory(snap.personID, serviceName, before, limit)
		if err != nil {
			return careView{}, err
		}
		if again.Current != nil {
			return careView{page: again}, nil
		}
		view.page = again
	}
	return view, nil
}

// careAnswerFromView projects one care view and its resolved target
// properties into the answer shape and the paging inputs.
func careAnswerFromView(view careView, targets []careTarget) (careTeamAnswer, []careTeamEntry, []int64, int64) {
	answer := careTeamAnswer{Previous: make([]careTeamEntry, 0)}
	if view.owner != nil {
		target := careTarget{}
		if len(targets) > 0 {
			target = targets[0]
		}
		entry := careTeamEntryFromOwner(*view.owner, target)
		answer.Current = &entry
		return answer, make([]careTeamEntry, 0), nil, 0
	}
	if view.page.Current == nil {
		return answer, make([]careTeamEntry, 0), nil, 0
	}
	entry := careTeamEntryFromRecord(*view.page.Current, targets[0])
	answer.Current = &entry
	lastChecked := view.page.Current.LastCheckedAt
	answer.LastCheckedAt = &lastChecked
	if view.page.Current.ChangedAt != nil {
		changed := *view.page.Current.ChangedAt
		answer.ChangedAt = &changed
	}
	answer.StaleHint = view.page.Current.StaleHint
	previous := make([]careTeamEntry, len(view.page.Previous))
	previousIDs := make([]int64, len(view.page.Previous))
	for i := range view.page.Previous {
		previous[i] = careTeamEntryFromRecord(view.page.Previous[i], targets[1+i])
		previousIDs[i] = view.page.Previous[i].RouteID
	}
	return answer, previous, previousIDs, view.page.NextBefore
}

// careTeamEntryFromRecord projects one stored care record and its resolved
// target capability projection into the answer shape.
func careTeamEntryFromRecord(record store.CareRecord, target careTarget) careTeamEntry {
	tools := target.GrantedTools
	if tools == nil {
		tools = make([]careTool, 0)
	}
	validFrom, firstSeen, lastSeen := record.ValidFrom, record.FirstSeen, record.LastSeen
	var validTo *int64
	if record.ValidTo != nil {
		v := *record.ValidTo
		validTo = &v
	}
	return careTeamEntry{
		Source: record.Source,
		GP: careTeamGP{
			Code: record.GPCode,
			Name: record.GPName,
			List: record.GPList,
		},
		Practice: careTeamPractice{
			RegCode: record.PracticeReg,
			Name:    record.PracticeName,
		},
		Platform: careTeamPlatform{
			Code: record.PlatformCode,
			Name: record.PlatformName,
			Host: record.PlatformHost,
		},
		ValidFrom:    &validFrom,
		ValidTo:      validTo,
		FirstSeen:    &firstSeen,
		LastSeen:     &lastSeen,
		Match:        target.Match,
		MatchedBy:    target.MatchedBy,
		PluginID:     target.PluginID,
		Enabled:      target.Enabled,
		Connected:    target.Connected,
		Message:      target.Message,
		GrantedTools: tools,
	}
}

// careTeamEntryFromOwner projects one qualifying owner statement: supplied
// names and host only, no inferred codes, null validity dates, and the
// statement's recorded_at.
func careTeamEntryFromOwner(stmt store.CareStatement, target careTarget) careTeamEntry {
	tools := target.GrantedTools
	if tools == nil {
		tools = make([]careTool, 0)
	}
	recordedAt := stmt.RecordedAt
	return careTeamEntry{
		Source: "owner",
		GP: careTeamGP{
			Name: stmt.GPName,
		},
		Practice: careTeamPractice{
			Name: stmt.PracticeName,
		},
		Platform: careTeamPlatform{
			Host: stmt.PlatformHost,
		},
		RecordedAt:   &recordedAt,
		Match:        target.Match,
		MatchedBy:    target.MatchedBy,
		PluginID:     target.PluginID,
		Enabled:      target.Enabled,
		Connected:    target.Connected,
		Message:      target.Message,
		GrantedTools: tools,
	}
}

// encodeCarePage encodes the stored answer under ResultLimit, dropping whole
// older previous routes from the end when needed and setting a cursor to the
// last delivered route so the next page continues with whole records. The
// current route stays on every page.
func (r *Router) encodeCarePage(subject tara.Actor, base careTeamAnswer,
	previous []careTeamEntry, previousIDs []int64, moreBefore int64) (json.RawMessage, error) {

	included := len(previous)
	for {
		shrunk := included < len(previous)
		answer := base
		answer.Previous = previous[:included]
		answer.Complete = moreBefore == 0 && !shrunk
		switch {
		case shrunk && included > 0:
			cursor := previousIDs[included-1]
			answer.NextBefore = &cursor
		case !shrunk && moreBefore > 0:
			cursor := moreBefore
			answer.NextBefore = &cursor
		default:
			answer.NextBefore = nil
		}
		encoded, err := json.Marshal(callAnswer{
			Subject: callSubject{ID: subject.ID, Name: subject.Name},
			Data:    answer,
		})
		if err != nil {
			return nil, tara.Errf(tara.CodeUpstream, "result could not be encoded")
		}
		if len(encoded) <= careResultBudget {
			return json.RawMessage(encoded), nil
		}
		if included <= 1 {
			return nil, tara.Errf(tara.CodeUpstream, "result too large")
		}
		included--
	}
}

// finishStoredAudit closes the open call row before the data is delivered.
func (r *Router) finishStoredAudit(auditID int64, verified string, callErr error) error {
	outcome := "ok"
	if callErr != nil {
		outcome = string(tara.CodeOf(callErr))
		if outcome == "" || outcome == "pending" {
			outcome = string(tara.CodeUpstream)
		}
	}
	if err := r.opt.Store.AuditFinish(auditID, outcome, verified, r.opt.Clock.Now().Unix()); err != nil {
		r.logError("router: cannot finish the audit row of a call", err)
		return tara.Errf(tara.CodeStorage, "audit unavailable")
	}
	return nil
}
