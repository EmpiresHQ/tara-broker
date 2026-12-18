package router

import (
	"errors"
	"sort"
	"strings"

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
