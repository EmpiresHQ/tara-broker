package authn

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// fakeProvider is a Provider of fixed data: it lets a test hand an arbitrary
// offer list to ValidateBinding without a protocol behind it.
type fakeProvider struct {
	id     string
	offers []Offer
}

func (p fakeProvider) ID() string      { return p.id }
func (p fakeProvider) Offers() []Offer { return p.offers }
func (p fakeProvider) Run(context.Context, Runtime, Offer, Start) (Proof, error) {
	return Proof{}, nil
}

// qrOffer is the one offer every goodBinding has: Smart-ID over a QR link.
// Tests replace whole fields, never alias into the binding.
func qrOffer() Offer {
	return Offer{
		Binding:  "govsso",
		Provider: "govsso",
		Method:   MethodSmartIDQR,
		Input:    InputNone,
		Surface:  SurfaceQRLink,
	}
}

// goodBinding is a valid binding: one key, one provider, the QR method
// allowed, one portal route, and one provider origin whose request keys are
// disjoint from it. Every test breaks exactly one rule at a time.
func goodBinding() Binding {
	return Binding{
		Key:      "govsso",
		Provider: fakeProvider{id: "govsso", offers: []Offer{qrOffer()}},
		Allowed:  []Method{MethodSmartIDQR},
		Routes:   []Route{{Key: "landing", Method: "GET", Path: "/toolaud/et/"}},
		ProviderRoutes: []OriginRule{{
			Origin: "https://govsso.example",
			Routes: []Route{{Key: "accept", Method: "POST", Path: "/accept"}},
		}},
		Prepare:  func(context.Context, PortalIO, Offer) (Start, error) { return Start{}, nil },
		Finalize: func(context.Context, PortalIO, Proof) error { return nil },
	}
}

// validProofs are the four kind and payload combinations a provider may
// return: Landed and SessionInJar prove without a payload of their own,
// ReturnToken carries one opaque token, RedirectResult the token and the
// state that was sent out.
func validProofs() []Proof {
	return []Proof{
		{Kind: Landed},
		{Kind: SessionInJar},
		{Kind: ReturnToken, ReturnToken: "tok-77"},
		{Kind: RedirectResult, ReturnToken: "tok-77", State: "state-77"},
	}
}

// TestProofVariant accepts exactly the four valid kind and payload
// combinations and rejects the empty proof, a payload the kind does not use,
// a required payload that is missing, and an unknown kind. An error never
// repeats the token or the state.
func TestProofVariant(t *testing.T) {
	for _, p := range validProofs() {
		if err := ValidateProof(p); err != nil {
			t.Errorf("ValidateProof(kind %d) = %v, want nil", p.Kind, err)
		}
	}

	const token = "secret-token-9f3a"
	const state = "secret-state-4b2c"
	cases := []struct {
		name string
		p    Proof
	}{
		{"no kind", Proof{}},
		{"unknown kind", Proof{Kind: ProofKind(200)}},
		{"landed carries a token", Proof{Kind: Landed, ReturnToken: token}},
		{"landed carries a state", Proof{Kind: Landed, State: state}},
		{"session in jar carries a token", Proof{Kind: SessionInJar, ReturnToken: token}},
		{"session in jar carries a state", Proof{Kind: SessionInJar, State: state}},
		{"return token without its token", Proof{Kind: ReturnToken}},
		{"return token with a state", Proof{Kind: ReturnToken, ReturnToken: token, State: state}},
		{"redirect result without its token", Proof{Kind: RedirectResult, State: state}},
		{"redirect result without its state", Proof{Kind: RedirectResult, ReturnToken: token}},
	}
	for _, c := range cases {
		err := ValidateProof(c.p)
		if err == nil {
			t.Errorf("ValidateProof(%s) = nil, want an error", c.name)
			continue
		}
		if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), state) {
			t.Errorf("ValidateProof(%s) = %q, want no echo of the payload", c.name, err)
		}
	}
}

// TestUnknownOrigin checks the origins of a whole binding through
// ValidateBinding: the portal origin and the origin of every provider rule
// must be an origin alone - scheme, host and the effective port of that
// scheme - with no userinfo, path, query or fragment.
func TestUnknownOrigin(t *testing.T) {
	const portal = "https://minu.terviseportaal.example"

	badOrigins := []struct {
		name string
		raw  string
	}{
		{"userinfo", "https://someone@govsso.example"},
		{"path", "https://govsso.example/accept"},
		{"bare slash", "https://govsso.example/"},
		{"query", "https://govsso.example?next=1"},
		{"fragment", "https://govsso.example#x"},
		{"wrong scheme", "http://govsso.example"},
		{"no scheme", "govsso.example"},
		{"empty host", "https://"},
		{"undeclared port", "https://govsso.example:8443"},
		{"zero port", "https://govsso.example:0"},
		{"empty", ""},
	}
	for _, c := range badOrigins {
		b := goodBinding()
		b.ProviderRoutes[0].Origin = c.raw
		if err := ValidateBinding(b, portal); err == nil {
			t.Errorf("ValidateBinding(provider origin %q (%s)) = nil, want an error", c.raw, c.name)
		}

		b = goodBinding()
		if err := ValidateBinding(b, c.raw); err == nil {
			t.Errorf("ValidateBinding(portal origin %q (%s)) = nil, want an error", c.raw, c.name)
		}
	}

	// The other direction, which a check that rejects everything cannot pass:
	// the good binding passes, and so does the same origin with the effective
	// port of its scheme written out.
	b := goodBinding()
	if err := ValidateBinding(b, portal); err != nil {
		t.Errorf("ValidateBinding(good binding) = %v, want nil", err)
	}
	b = goodBinding()
	b.ProviderRoutes[0].Origin = "https://govsso.example:443"
	if err := ValidateBinding(b, portal); err != nil {
		t.Errorf("ValidateBinding(origin https://govsso.example:443) = %v, want nil", err)
	}

	// Two spellings of one effective origin are one origin: a second rule on
	// the host of the first, and a rule on the portal's own host, are both
	// rejected.
	b = goodBinding()
	b.ProviderRoutes = append(b.ProviderRoutes, OriginRule{
		Origin: "https://govsso.example:443",
		Routes: []Route{{Key: "finish", Method: "GET", Path: "/finish"}},
	})
	if err := ValidateBinding(b, portal); err == nil {
		t.Errorf("ValidateBinding(two rules for one effective origin) = nil, want an error")
	}
	b = goodBinding()
	b.ProviderRoutes[0].Origin = portal
	if err := ValidateBinding(b, portal); err == nil {
		t.Errorf("ValidateBinding(provider rule on the portal origin) = nil, want an error")
	}
}

// TestValidateBinding checks the declaration rules around the origins: the
// binding, its provider, the allowed subset of methods, duplicates, the
// routes and the disjointness of all request keys.
func TestValidateBinding(t *testing.T) {
	const portal = "https://minu.terviseportaal.example"

	if err := ValidateBinding(goodBinding(), portal); err != nil {
		t.Fatalf("ValidateBinding(good binding) = %v, want nil", err)
	}

	cases := []struct {
		name string
		fix  func(b *Binding)
	}{
		{"no key", func(b *Binding) { b.Key = "" }},
		{"no provider", func(b *Binding) { b.Provider = nil }},
		{"provider without an ID", func(b *Binding) { b.Provider = fakeProvider{id: ""} }},
		{"no allowed method", func(b *Binding) { b.Allowed = nil }},
		{"duplicate allowed method", func(b *Binding) {
			b.Allowed = []Method{MethodSmartIDQR, MethodSmartIDQR}
		}},
		{"allowed method is no variant", func(b *Binding) { b.Allowed = []Method{"sms"} }},
		{"allowed method the provider does not offer", func(b *Binding) {
			// The portal may narrow what a provider can do, never add to it.
			b.Allowed = []Method{MethodSmartIDQR, MethodMobileID}
		}},
		{"chooser lists a method outside the allowed subset", func(b *Binding) {
			b.Allowed = []Method{MethodSmartIDCode}
			b.Provider = fakeProvider{id: "govsso", offers: []Offer{
				mobileOffer(),
				{
					Binding: "govsso", Provider: "govsso",
					Method: MethodSmartIDCode, Input: InputWidget, Surface: SurfaceWidget,
					Choices: []Method{MethodSmartIDCode, MethodMobileID},
				},
			}}
		}},
		{"offer of another binding", func(b *Binding) {
			o := qrOffer()
			o.Binding = "smit"
			b.Provider = fakeProvider{id: "govsso", offers: []Offer{o}}
		}},
		{"offer of another provider", func(b *Binding) {
			o := qrOffer()
			o.Provider = "direct"
			b.Provider = fakeProvider{id: "govsso", offers: []Offer{o}}
		}},
		{"no offers", func(b *Binding) { b.Provider = fakeProvider{id: "govsso"} }},
		{"route without a key", func(b *Binding) { b.Routes[0].Key = "" }},
		{"route with a duplicate key", func(b *Binding) {
			b.Routes = append(b.Routes, Route{Key: "landing", Method: "POST", Path: "/other"})
		}},
		{"route key reused by a provider rule", func(b *Binding) {
			b.ProviderRoutes[0].Routes[0].Key = "landing"
		}},
		{"route with an unknown method", func(b *Binding) { b.Routes[0].Method = "HEAD" }},
		{"route path does not start with a slash", func(b *Binding) { b.Routes[0].Path = "toolaud" }},
		{"route path carries a query", func(b *Binding) { b.Routes[0].Path = "/toolaud?x=1" }},
		{"route path carries a template", func(b *Binding) { b.Routes[0].Path = "/toolaud/{id}" }},
		{"portal route marked HTML", func(b *Binding) { b.Routes[0].HTML = true }},
		{"provider POST route marked HTML", func(b *Binding) {
			b.ProviderRoutes[0].Routes[0].HTML = true
			b.ProviderRoutes[0].Routes[0].Method = "POST"
		}},
		{"provider POST HTML on another origin", func(b *Binding) {
			b.ProviderRoutes[0].Origin = "https://tara.example"
			b.ProviderRoutes[0].Routes[0] = Route{Key: "accept", Method: "POST", Path: "/auth/accept", HTML: true}
		}},
		{"provider POST HTML with a wrong TARA path", func(b *Binding) {
			b.ProviderRoutes[0].Origin = "https://tara.ria.ee"
			b.ProviderRoutes[0].Routes[0] = Route{Key: "accept", Method: "POST", Path: "/auth/other", HTML: true}
		}},
		{"provider POST HTML with a mismatched TARA key and path", func(b *Binding) {
			b.ProviderRoutes[0].Origin = "https://tara.ria.ee"
			b.ProviderRoutes[0].Routes[0] = Route{Key: "qr-init", Method: "POST", Path: "/auth/accept", HTML: true}
		}},
		{"provider PUT route marked HTML", func(b *Binding) {
			b.ProviderRoutes[0].Routes[0].HTML = true
			b.ProviderRoutes[0].Routes[0].Method = "PUT"
		}},
		{"route path has a partial template", func(b *Binding) { b.Routes[0].Path = "/toolaud/x{id}" }},
		{"route path has a template beside a literal", func(b *Binding) { b.Routes[0].Path = "/toolaud/{id}x" }},
		{"route path has an empty template name", func(b *Binding) { b.Routes[0].Path = "/toolaud/{}" }},
		{"route path has braces in a template name", func(b *Binding) { b.Routes[0].Path = "/toolaud/{{id}}" }},
		{"route path repeats a template name", func(b *Binding) { b.Routes[0].Path = "/toolaud/{id}/{id}" }},
		{"route path escapes badly", func(b *Binding) { b.Routes[0].Path = "/toolaud/%zz" }},
		{"route path cuts an escape short", func(b *Binding) { b.Routes[0].Path = "/toolaud/%2" }},
		{"route path traverses", func(b *Binding) { b.Routes[0].Path = "/sso/../admin" }},
		{"route path has a dot segment", func(b *Binding) { b.Routes[0].Path = "/sso/./resume" }},
		{"route path has an encoded dot segment", func(b *Binding) { b.Routes[0].Path = "/sso/%2e%2e/admin" }},
		{"route path has an encoded slash", func(b *Binding) { b.Routes[0].Path = "/sso/re%2fsume" }},
		{"route path carries a NUL", func(b *Binding) { b.Routes[0].Path = "/sso/\x00resume" }},
		{"route path carries a control byte", func(b *Binding) { b.Routes[0].Path = "/sso/\x01resume" }},
		{"route path carries a space", func(b *Binding) { b.Routes[0].Path = "/sso/re sume" }},
		{"negative MaxAge", func(b *Binding) { b.MaxAge = -1 }},
		{"no Prepare", func(b *Binding) { b.Prepare = nil }},
		{"no Finalize", func(b *Binding) { b.Finalize = nil }},
	}
	for _, c := range cases {
		b := goodBinding()
		c.fix(&b)
		if err := ValidateBinding(b, portal); err == nil {
			t.Errorf("ValidateBinding(%s) = nil, want an error", c.name)
		}
	}

	// The other direction for the narrowed rules: a provider may list methods
	// the portal does not allow (the broker intersects), an unlisted provider
	// method may serve another binding, and a path may carry a well-formed
	// escape, a doubled slash inside a segment and a hash-free exact route.
	// A double-encoded slash is a legal escape that decodes once to no slash.
	b := goodBinding()
	b.Provider = fakeProvider{id: "govsso", offers: []Offer{qrOffer(), mobileOffer()}}
	if err := ValidateBinding(b, portal); err != nil {
		t.Errorf("ValidateBinding(provider lists an unallowed method) = %v, want nil", err)
	}
	b = goodBinding()
	b.Routes[0].Path = "/sso/re%252Fsume"
	if err := ValidateBinding(b, portal); err != nil {
		t.Errorf("ValidateBinding(route path /sso/re%%252Fsume) = %v, want nil", err)
	}
	for _, r := range []Route{
		{Key: "qr-init", Method: "POST", Path: "/auth/sid/qr-code/init", HTML: true},
		{Key: "mid-init", Method: "POST", Path: "/auth/mid/init", HTML: true},
		{Key: "accept", Method: "POST", Path: "/auth/accept", HTML: true},
	} {
		b = goodBinding()
		b.ProviderRoutes[0].Origin = "https://tara.ria.ee"
		b.ProviderRoutes[0].Routes[0] = r
		if err := ValidateBinding(b, portal); err != nil {
			t.Errorf("ValidateBinding(approved TARA HTML POST route %q) = %v, want nil", r.Key, err)
		}
	}
}

// TestTemplatedRoutePath checks the templated provider route form: a whole
// {name} segment is accepted in portal and provider routes, and malformed or
// repeated names are still refused.
func TestTemplatedRoutePath(t *testing.T) {
	const portal = "https://minu.terviseportaal.example"

	b := goodBinding()
	b.Routes = []Route{{Key: "landing", Method: "GET", Path: "/auth/token"}}
	b.ProviderRoutes[0].Routes = []Route{
		{Key: "accept", Method: "POST", Path: "/api/authentication/{token}/smartid"},
		{Key: "status", Method: "GET", Path: "/api/authentication/{token}/smartid/status"},
		{Key: "config", Method: "GET", Path: "/auth/{token}", HTML: true},
	}
	if err := ValidateBinding(b, portal); err != nil {
		t.Errorf("ValidateBinding(templated provider routes) = %v, want nil", err)
	}

	// Portal routes stay exact: PortalIO.JSON cannot substitute arguments.
	b = goodBinding()
	b.Routes = []Route{{Key: "landing", Method: "GET", Path: "/auth/{token}"}}
	if err := ValidateBinding(b, portal); err == nil {
		t.Error("ValidateBinding accepted a templated portal route")
	}
}

// TestWebEIDTokenJSON pins the exact web-eid wire field names on WebEIDToken.
func TestWebEIDTokenJSON(t *testing.T) {
	tok := WebEIDToken{
		UnverifiedCertificate: "cert-marker",
		Algorithm:             "ES384",
		Signature:             "sig-marker",
		Format:                "web-eid:1.0",
		AppVersion:            "app-marker",
	}
	raw, err := json.Marshal(tok)
	if err != nil {
		t.Fatalf("marshalling WebEIDToken: %v", err)
	}
	var fields map[string]string
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal("WebEIDToken did not marshal as a JSON object with string fields")
	}
	want := map[string]string{
		"unverifiedCertificate": "cert-marker",
		"algorithm":             "ES384",
		"signature":             "sig-marker",
		"format":                "web-eid:1.0",
		"appVersion":            "app-marker",
	}
	if !reflect.DeepEqual(fields, want) {
		t.Fatal("WebEIDToken JSON field names differ from the web-eid wire names")
	}
	var round WebEIDToken
	if err := json.Unmarshal(raw, &round); err != nil {
		t.Fatal("WebEIDToken could not be decoded from its wire form")
	}
	if round != tok {
		t.Fatal("WebEIDToken did not survive a JSON round trip")
	}
}
