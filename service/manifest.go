package service

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// Plugin is a Provider that also declares its catalog entry and its policy.
// A portal package hands exactly one of these to the generated catalog; the
// concrete service value keeps its type through registration, so optional
// interfaces (identity, representation, settings) survive it.
type Plugin interface {
	Provider
	Manifest() Manifest
}

// Manifest is what a portal declares for the catalog: where it is shown and
// how it is kept alive. See docs/plan/contracts.md section 6.
type Manifest struct {
	Category string // "state", "health/providers", "health/labs"
	Icon     string // embedded glyph key
	Order    int    // 0 sorts after explicit order
	Policy   tara.Policy
}

// Compile validates every provider's declarations — the service itself with
// tara.ValidateService, its tools, and its manifest — and returns the policy
// of each service keyed by the existing service name. The returned policy is
// frozen at this boundary: every nested slice is copied, so later changes to
// a plugin's own slices cannot move the compiled result. Providers and
// functions are immutable declarations and are kept as they are. The portal
// providers themselves are never wrapped: a concrete service value keeps its
// type where it was declared. Endpoint-level cross-checks of tools come with
// E20.
func Compile(providers []Provider) (map[string]tara.Policy, error) {
	if len(providers) == 0 {
		return nil, tara.Errf(tara.CodeBadRequest, "no providers to compile")
	}
	policies := make(map[string]tara.Policy, len(providers))
	careSource := ""
	for _, p := range providers {
		if p == nil {
			return nil, tara.Errf(tara.CodeBadRequest, "the providers hold a nil provider")
		}
		if err := tara.ValidateService(p, false); err != nil {
			return nil, err
		}
		name := p.Name()
		if name == "" {
			return nil, tara.Errf(tara.CodeBadRequest, "a service has no name")
		}
		if _, duplicate := policies[name]; duplicate {
			return nil, tara.Errf(tara.CodeBadRequest, "duplicate service %q", name)
		}
		_, isCareSource := p.(tara.CareSource)
		if isCareSource {
			if careSource != "" {
				return nil, tara.Errf(tara.CodeBadRequest, "service %s: a competing care source", name)
			}
			careSource = name
		}
		tools := p.Tools()
		if err := checkTools(name, tools, isCareSource); err != nil {
			return nil, err
		}
		if err := checkEndpointTools(name, p.Endpoints(), tools); err != nil {
			return nil, err
		}
		plugin, ok := p.(Plugin)
		if !ok {
			return nil, tara.Errf(tara.CodeBadRequest, "service %q declares no manifest", name)
		}
		// Snapshot the policy before validating it: the checks below and
		// the value stored here must stand on exactly the same data, read
		// from the plugin once.
		manifest := plugin.Manifest()
		manifest.Policy = copyPolicy(manifest.Policy)
		if err := checkManifest(name, manifest, p.Origin()); err != nil {
			return nil, err
		}
		policies[name] = manifest.Policy
	}
	claims := make(map[string]tara.PlatformClaims, len(policies))
	for name, policy := range policies {
		claims[name] = policy.Platforms
	}
	if _, err := tara.NewPlatformIndex(claims); err != nil {
		return nil, err
	}
	return policies, nil
}

// checkTools requires of a service's tools what an agent call needs to make
// sense: unique non-empty names, a description, a handler, and an input
// schema that closes its object. The declared Write of a tool is carried
// through untouched. A stored read belongs only to the registered care source
// and must be the one closed care_team query descriptor.
func checkTools(service string, tools []Tool, careSource bool) error {
	names := make(map[string]bool, len(tools))
	for _, tl := range tools {
		if tl.Name == "" {
			return tara.Errf(tara.CodeBadRequest, "service %s: a tool has no name", service)
		}
		if names[tl.Name] {
			return tara.Errf(tara.CodeBadRequest, "service %s: duplicate tool %q", service, tl.Name)
		}
		names[tl.Name] = true
		if tl.Description == "" {
			return tara.Errf(tara.CodeBadRequest, "service %s: tool %q has no description", service, tl.Name)
		}
		if tl.Handler == nil {
			return tara.Errf(tara.CodeBadRequest, "service %s: tool %q has no handler", service, tl.Name)
		}
		if err := checkClosedSchema(tl.InputSchema); err != nil {
			return tara.Errf(tara.CodeBadRequest, "service %s: tool %q: %s", service, tl.Name, err)
		}
		if err := checkStoredRead(service, tl, careSource); err != nil {
			return err
		}
		if err := checkToolActions(service, tl); err != nil {
			return err
		}
		if tl.Confirmed {
			if !tl.Write {
				return tara.Errf(tara.CodeBadRequest, "service %s: tool %q: a confirmed tool must write", service, tl.Name)
			}
			if tl.Dispatch == nil {
				return tara.Errf(tara.CodeBadRequest, "service %s: tool %q: a confirmed tool has no dispatch", service, tl.Name)
			}
		} else if tl.Dispatch != nil {
			return tara.Errf(tara.CodeBadRequest, "service %s: tool %q: a dispatch requires a confirmed tool", service, tl.Name)
		}
	}
	return nil
}

// checkToolActions requires every declared action word to be a fixed
// lower-case word without duplicates, and refuses actions on a non-confirmed
// write tool: its word could not be stored before the mutation.
func checkToolActions(service string, tl Tool) error {
	if len(tl.Actions) == 0 {
		return nil
	}
	if tl.Write && !tl.Confirmed {
		return tara.Errf(tara.CodeBadRequest,
			"service %s: tool %q: a non-confirmed write tool cannot declare actions", service, tl.Name)
	}
	seen := make(map[string]bool, len(tl.Actions))
	for _, word := range tl.Actions {
		if !validActionWord(word) {
			return tara.Errf(tara.CodeBadRequest,
				"service %s: tool %q: an action is not a fixed word", service, tl.Name)
		}
		if seen[word] {
			return tara.Errf(tara.CodeBadRequest,
				"service %s: tool %q: duplicate action %q", service, tl.Name, word)
		}
		seen[word] = true
	}
	return nil
}

// validActionWord reports whether word is lower-case ASCII letters with single
// underscores between parts, at most 32 bytes.
func validActionWord(word string) bool {
	if len(word) < 1 || len(word) > 32 || word[len(word)-1] == '_' {
		return false
	}
	for i := 0; i < len(word); i++ {
		c := word[i]
		if c >= 'a' && c <= 'z' {
			continue
		}
		if c == '_' && i > 0 && word[i-1] != '_' {
			continue
		}
		return false
	}
	return true
}

// checkEndpointTools binds endpoint tool references to exact declared tools:
// AgentWriteTool must name a declared write tool and OnlyTool must name a
// declared tool. Names are compared exactly, including case.
func checkEndpointTools(service string, endpoints []tara.Endpoint, tools []Tool) error {
	byName := make(map[string]Tool, len(tools))
	for _, tool := range tools {
		byName[tool.Name] = tool
	}
	for _, ep := range endpoints {
		if ep.AgentWriteTool != "" {
			tool, ok := byName[ep.AgentWriteTool]
			if !ok || !tool.Write {
				return tara.Errf(tara.CodeBadRequest,
					"service %s: endpoint %q names tool %q, which is not a declared write tool",
					service, ep.Name, ep.AgentWriteTool)
			}
		}
		if ep.OnlyTool != "" {
			if _, ok := byName[ep.OnlyTool]; !ok {
				return tara.Errf(tara.CodeBadRequest,
					"service %s: endpoint %q names only tool %q, which is not declared",
					service, ep.Name, ep.OnlyTool)
			}
		}
	}
	return nil
}

// checkStoredRead accepts only the one stored care_team read of the single
// care source: exact source, name, no write and no effect.
func checkStoredRead(service string, tl Tool, careSource bool) error {
	if tl.StoredRead == "" {
		return nil
	}
	if !careSource {
		return tara.Errf(tara.CodeBadRequest, "service %s: tool %q: a stored read requires the care source", service, tl.Name)
	}
	if tl.Name != "care_team" || tl.StoredRead != "care_team" {
		return tara.Errf(tara.CodeBadRequest, "service %s: tool %q: a stored read must be named care_team", service, tl.Name)
	}
	if tl.Write {
		return tara.Errf(tara.CodeBadRequest, "service %s: tool %q: a stored read must not write", service, tl.Name)
	}
	if tl.Effect != "" {
		return tara.Errf(tara.CodeBadRequest, "service %s: tool %q: a stored read must have no effect", service, tl.Name)
	}
	return nil
}

// errOpenSchema stands for every way an input schema fails to be a closed
// object schema; Compile turns it into a bad_request naming the tool.
var errOpenSchema = errors.New("input schema is not a closed object schema")

// checkClosedSchema requires the input schema to be a JSON object declaring
// "type":"object" and "additionalProperties":false. Anything else — absent,
// unparseable, open, or of another type — could let an agent send members the
// handler never agreed to read.
func checkClosedSchema(schema json.RawMessage) error {
	if len(schema) == 0 {
		return errOpenSchema
	}
	var doc map[string]any
	if err := json.Unmarshal(schema, &doc); err != nil || doc == nil {
		return errOpenSchema
	}
	if doc["type"] != "object" {
		return errOpenSchema
	}
	if closed, ok := doc["additionalProperties"].(bool); !ok || closed {
		return errOpenSchema
	}
	return nil
}

// checkManifest validates one catalog entry against the origin of its own
// service; the policy itself is checked by tara.ValidatePolicy.
func checkManifest(service string, m Manifest, origin string) error {
	if !validCategory(m.Category) {
		return tara.Errf(tara.CodeBadRequest, "service %s: category is not a path of plain segments", service)
	}
	if !validKey(m.Icon) {
		return tara.Errf(tara.CodeBadRequest, "service %s: icon is not a plain key", service)
	}
	if m.Order < 0 {
		return tara.Errf(tara.CodeBadRequest, "service %s: order is negative", service)
	}
	if err := tara.ValidatePolicy(m.Policy, origin); err != nil {
		return tara.Errf(tara.CodeBadRequest, "service %s: policy: %s", service, err)
	}
	return nil
}

// validKey reports a plain segment: lower-case letters, digits, hyphens and
// underscores, starting with a letter or digit. Category segments and icon
// keys are written by portal authors, never by a portal.
func validKey(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			continue
		}
		// Only after the first character may a hyphen or an underscore
		// appear; no other character may appear at all.
		if i == 0 || c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// validCategory reports a non-empty '/'-separated path whose every segment
// is a plain key: "state", "health/providers", "health/labs".
func validCategory(category string) bool {
	if category == "" {
		return false
	}
	for _, segment := range strings.Split(category, "/") {
		if !validKey(segment) {
			return false
		}
	}
	return true
}

// copyPolicy takes the policy out of the plugin's own memory: every slice,
// however deep, becomes a new one. Providers and functions are immutable
// declarations and are carried as they are.
func copyPolicy(p tara.Policy) tara.Policy {
	out := p
	if p.Cookies != nil {
		out.Cookies = append([]tara.CookieRule(nil), p.Cookies...)
	}
	if p.ConstantHeaders != nil {
		out.ConstantHeaders = append([]tara.ConstantHeader(nil), p.ConstantHeaders...)
	}
	if p.Platforms.Hosts != nil {
		out.Platforms.Hosts = append([]string(nil), p.Platforms.Hosts...)
	}
	if p.Platforms.Codes != nil {
		out.Platforms.Codes = append([]string(nil), p.Platforms.Codes...)
	}
	if p.Platforms.PracticeRegCodes != nil {
		out.Platforms.PracticeRegCodes = append([]string(nil), p.Platforms.PracticeRegCodes...)
	}
	if p.Login.Bindings != nil {
		out.Login.Bindings = make([]authn.Binding, len(p.Login.Bindings))
		for i, b := range p.Login.Bindings {
			out.Login.Bindings[i] = copyBinding(b)
		}
	}
	return out
}

func copyBinding(b authn.Binding) authn.Binding {
	out := b
	if b.Allowed != nil {
		out.Allowed = append([]authn.Method(nil), b.Allowed...)
	}
	if b.Routes != nil {
		out.Routes = append([]authn.Route(nil), b.Routes...)
	}
	if b.ProviderRoutes != nil {
		out.ProviderRoutes = make([]authn.OriginRule, len(b.ProviderRoutes))
		for i, rule := range b.ProviderRoutes {
			if rule.Routes != nil {
				rule.Routes = append([]authn.Route(nil), rule.Routes...)
			}
			out.ProviderRoutes[i] = rule
		}
	}
	return out
}
