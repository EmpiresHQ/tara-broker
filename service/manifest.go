package service

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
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
// frozen at this boundary: every nested slice and map is copied, and every
// binding's authentication provider is replaced by a snapshot of its ID and
// offers, so later changes to a plugin's data cannot move the compiled
// result. The portal providers themselves are never wrapped: a concrete
// service value keeps its type where it was declared. Endpoint-level
// cross-checks of tools come with E20.
func Compile(providers []Provider) (map[string]tara.Policy, error) {
	if len(providers) == 0 {
		return nil, tara.Errf(tara.CodeBadRequest, "no providers to compile")
	}
	policies := make(map[string]tara.Policy, len(providers))
	for _, p := range providers {
		// A typed nil pointer inside the interface passes a plain == nil
		// check and panics on the first method call below.
		if isNilValue(p) {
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
		if err := checkTools(name, p.Tools()); err != nil {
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
	return policies, nil
}

// isNilValue reports whether v carries nothing: a nil interface, or a nil
// pointer, map, slice, function, channel or interface inside a non-nil
// interface. A plain v == nil lets a typed nil through, and the call after
// it panics.
func isNilValue(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan, reflect.Interface:
		return rv.IsNil()
	}
	return false
}

// checkTools requires of a service's tools what an agent call needs to make
// sense: unique non-empty names, a description, a handler, and an input
// schema that closes its object. The declared Write of a tool is carried
// through untouched.
func checkTools(service string, tools []Tool) error {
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
// however deep, becomes a new one, and every binding's authentication
// provider becomes a snapshot of itself. Functions are immutable
// declarations and are carried as they are.
func copyPolicy(p tara.Policy) tara.Policy {
	out := p
	if p.Cookies != nil {
		out.Cookies = append([]tara.CookieRule(nil), p.Cookies...)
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
	// A nil or typed-nil provider is left alone: tara.ValidatePolicy
	// refuses the binding, and nothing here may call a nil receiver.
	if !isNilValue(out.Provider) {
		out.Provider = snapshotProvider{
			id:     b.Provider.ID(),
			offers: copyOffers(b.Provider.Offers()),
			orig:   b.Provider,
		}
	}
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

// snapshotProvider is the frozen form of one authentication provider that
// the compiled policy carries instead of the plugin's own: ID and Offers
// answer from the snapshot taken before validation — Offers returns a fresh
// deep copy every time — and Run delegates to the original provider.
type snapshotProvider struct {
	id     string
	offers []authn.Offer
	orig   authn.Provider
}

func (s snapshotProvider) ID() string { return s.id }

func (s snapshotProvider) Offers() []authn.Offer { return copyOffers(s.offers) }

func (s snapshotProvider) Run(ctx context.Context, rt authn.Runtime, o authn.Offer, start authn.Start) (authn.Proof, error) {
	return s.orig.Run(ctx, rt, o, start)
}

// copyOffers snapshots an offer list: a new slice, and a new slice for the
// nested Choices of every offer.
func copyOffers(offers []authn.Offer) []authn.Offer {
	if offers == nil {
		return nil
	}
	out := make([]authn.Offer, len(offers))
	for i, o := range offers {
		if o.Choices != nil {
			o.Choices = append([]authn.Method(nil), o.Choices...)
		}
		out[i] = o
	}
	return out
}
