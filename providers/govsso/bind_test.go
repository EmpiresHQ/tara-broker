package govsso

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// The synthetic material of these tests. None of it is real, and no failure
// message may echo it: tokens and links are compared, never printed.
const (
	testPortal  = "https://minu.terviseportaal.ee"
	testStart   = testPortal + "/sso/login?redirect_uri=%2Ftoolaud%2Fet%2F&ui_locales=et"
	testCSRF    = "CSRF-MARKER-9f3a"
	testLinkOne = "https://play.smartid.ee/?sessionToken=TOKEN-ONE-MARKER"
	testLinkTwo = "https://play.smartid.ee/?sessionToken=TOKEN-TWO-MARKER"
	testToken1  = "TOKEN-ONE-MARKER"
	testToken2  = "TOKEN-TWO-MARKER"
)

func testConfig() Config {
	return Config{
		Start:      func() string { return testStart },
		ExtraHosts: []string{"other.example"},
		ViaGovSSO:  true,
	}
}

// TestBindingValidates checks that Bind produces a binding that passes
// authn.ValidateBinding as written, with the exact declarations E18-T3 makes:
// the key follows ViaGovSSO, only Smart-ID QR is allowed, the TARA rule owns
// the two QR routes, GovSSO appears only on the GovSSO route, and every extra
// host is declared as its own https origin.
func TestBindingValidates(t *testing.T) {
	t.Run("govsso", func(t *testing.T) {
		b := Bind(testConfig())
		if err := authn.ValidateBinding(b, testPortal); err != nil {
			t.Fatalf("ValidateBinding: unexpected error %v", err)
		}
		if b.Key != "govsso" {
			t.Errorf("binding key = %q, want %q", b.Key, "govsso")
		}
		if b.Provider.ID() != "govsso" {
			t.Errorf("provider ID = %q, want %q", b.Provider.ID(), "govsso")
		}
		if want := []authn.Method{authn.MethodSmartIDQR, authn.MethodMobileID, authn.MethodIDCard}; !reflect.DeepEqual(b.Allowed, want) {
			t.Errorf("allowed methods = %v, want exactly %v", b.Allowed, want)
		}
		if b.MaxAge != 12*time.Hour {
			t.Errorf("MaxAge = %v, want the GovSSO cap of twelve hours", b.MaxAge)
		}
		wantRules := []authn.OriginRule{
			{
				Origin: "https://tara.ria.ee",
				Routes: []authn.Route{
					{Key: "qr-init", Method: "POST", Path: "/auth/sid/qr-code/init", HTML: true},
					{Key: "qr-poll", Method: "GET", Path: "/auth/sid/qr-code/poll"},
					{Key: "mid-init", Method: "POST", Path: "/auth/mid/init", HTML: true},
					{Key: "mid-poll", Method: "GET", Path: "/auth/mid/poll"},
					{Key: "accept", Method: "POST", Path: "/auth/accept", HTML: true},
				},
				AllowRedirectGET: true,
			},
			{Origin: "https://govsso.ria.ee", AllowRedirectGET: true},
			{Origin: "https://other.example", AllowRedirectGET: true},
		}
		if !reflect.DeepEqual(b.ProviderRoutes, wantRules) {
			t.Errorf("provider routes differ from the declared chain")
		}
		if b.Prepare == nil || b.Finalize == nil {
			t.Error("Bind must produce Prepare and Finalize")
		}
		// E18-T4: the provider offers exactly the two real TARA forms, each
		// in its fixed shape, and every offer carries this binding's key.
		offers := b.Provider.Offers()
		wantOffers := []authn.Offer{
			{Binding: "govsso", Provider: "govsso", Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRLink},
			{Binding: "govsso", Provider: "govsso", Method: authn.MethodMobileID, Input: authn.InputPhoneAndCode, Surface: authn.SurfaceCompare, StoredPush: true},
			{Binding: "govsso", Provider: "govsso", Method: authn.MethodIDCard, Input: authn.InputNone, Surface: authn.SurfaceNone, LocalCard: true},
		}
		if !reflect.DeepEqual(offers, wantOffers) {
			t.Errorf("the offer list is not the two fixed TARA forms")
		}
	})

	t.Run("smit", func(t *testing.T) {
		c := testConfig()
		c.ViaGovSSO = false
		c.ExtraHosts = nil
		b := Bind(c)
		if err := authn.ValidateBinding(b, "https://hoiatustrahv.politsei.ee"); err != nil {
			t.Fatalf("ValidateBinding: unexpected error %v", err)
		}
		if b.Key != "smit" {
			t.Errorf("binding key = %q, want %q", b.Key, "smit")
		}
		if b.MaxAge != 0 {
			t.Error("the SMIT route carries the GovSSO cap; it must not")
		}
		for _, rule := range b.ProviderRoutes {
			if rule.Origin == govSSOOrigin {
				t.Error("the SMIT route declares the GovSSO origin; it must not")
			}
			if strings.Contains(rule.Origin, "MARKER") {
				t.Errorf("a rule origin echoes test material: %s", rule.Origin)
			}
		}
		if len(b.ProviderRoutes) != 1 {
			t.Errorf("SMIT binding has %d provider rules, want only the TARA one", len(b.ProviderRoutes))
		}
		// Offers carry the binding's own key, never the other one.
		for _, o := range b.Provider.Offers() {
			if o.Binding != "smit" {
				t.Errorf("offer binding = %q, want %q", o.Binding, "smit")
			}
		}
	})
}

// TestTARANoClassic refuses smartid-code before I/O: TARA production answers
// the notification-based Smart-ID route with 404 (docs/tara-login.md), so the
// provider never advertises it and a Run that names it fails without one
// request.
func TestTARANoClassic(t *testing.T) {
	p := Bind(testConfig()).Provider

	for _, o := range p.Offers() {
		if o.Method == authn.MethodSmartIDCode {
			t.Error("the provider advertises classic Smart-ID; TARA has none")
		}
	}

	// A hand-made classic offer, shaped like the provider's own so only the
	// method is wrong.
	classic := authn.Offer{
		Binding:  "govsso",
		Provider: "govsso",
		Method:   authn.MethodSmartIDCode,
		Input:    authn.InputPersonalCode,
		Surface:  authn.SurfaceCompare,
	}
	rt := &guardedRuntime{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	proof, err := p.Run(ctx, rt, classic, authn.Start{Redirect: testStart})
	if err == nil {
		t.Fatal("Run accepted a classic Smart-ID offer, want a refusal")
	}
	if proof != (authn.Proof{}) {
		t.Error("a refused Run still returned a proof")
	}
	if rt.ops != 0 {
		t.Errorf("the classic refusal happened after %d runtime operations; it must precede all I/O", rt.ops)
	}
}

// guardedRuntime counts every operation of an attempt. It answers nothing:
// any operation is a failure the test reports by count, never by payload.
type guardedRuntime struct {
	ops int
}

func (g *guardedRuntime) Now() time.Time { g.ops++; return time.Time{} }

func (g *guardedRuntime) Wait(context.Context, time.Duration) error { g.ops++; return nil }

func (g *guardedRuntime) JSON(context.Context, string, any, any) error { g.ops++; return nil }

func (g *guardedRuntime) Inputs(context.Context) (authn.Input, error) {
	g.ops++
	return authn.Input{}, nil
}

func (g *guardedRuntime) Show(authn.Prompt) error { g.ops++; return nil }

func (g *guardedRuntime) Browser(context.Context, authn.BrowserLaunch) (authn.BrowserResult, error) {
	g.ops++
	return authn.BrowserResult{}, nil
}

func (g *guardedRuntime) Request(context.Context, authn.Request) (authn.Reply, error) {
	g.ops++
	return authn.Reply{}, nil
}

func (g *guardedRuntime) CardProof(context.Context, string) (authn.WebEIDToken, error) {
	g.ops++
	return authn.WebEIDToken{}, nil
}

// TestPrepareLanding checks the preparation the binding runs before the
// provider: it hands out the start URL and nothing else — no portal
// operation, no network, one answer.
func TestPrepareRunsNoIO(t *testing.T) {
	b := Bind(testConfig())
	io := &recordingPortalIO{}
	start, err := b.Prepare(context.Background(), io, authn.Offer{Binding: "govsso", Provider: "govsso"})
	if err != nil {
		t.Fatalf("Prepare: unexpected error %v", err)
	}
	if start.Redirect != testStart {
		t.Error("Prepare did not hand out the configured start URL")
	}
	if start.SessionToken != "" || start.State != "" {
		t.Error("the GovSSO start carries no session token and no state")
	}
	if io.calls != 0 {
		t.Errorf("Prepare performed %d portal operations, want none", io.calls)
	}
}

func TestPrepareRefusesBadStarts(t *testing.T) {
	cases := []struct {
		label  string
		start  func() string
		wanted string // the Redirect after preparation; "" when refused
	}{
		{"https passes through", func() string { return testStart }, testStart},
		{"http is upgraded to https", func() string { return "http://hoiatustrahv.politsei.ee/auth" }, "https://hoiatustrahv.politsei.ee/auth"},
		{"an empty start is refused", func() string { return "" }, ""},
		{"a missing start function is refused", nil, ""},
		{"a URL without a host is refused", func() string { return "/just/a/path" }, ""},
		{"another scheme is refused", func() string { return "ftp://tara.ria.ee/auth/init" }, ""},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			b := Bind(Config{Start: tc.start, ViaGovSSO: true})
			io := &recordingPortalIO{}
			start, err := b.Prepare(context.Background(), io, authn.Offer{})
			if tc.wanted == "" {
				if err == nil {
					t.Fatal("Prepare accepted a start it must refuse")
				}
				if strings.Contains(err.Error(), "MARKER") || strings.Contains(err.Error(), "TOKEN") {
					t.Errorf("the refusal echoes material: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Prepare: unexpected error %v", err)
			}
			if start.Redirect != tc.wanted {
				t.Errorf("Redirect = %q, want %q", start.Redirect, tc.wanted)
			}
			if io.calls != 0 {
				t.Errorf("Prepare performed %d portal operations, want none", io.calls)
			}
		})
	}
}

func TestPrepareHonoursCancellation(t *testing.T) {
	b := Bind(testConfig())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := b.Prepare(ctx, &recordingPortalIO{}, authn.Offer{})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Prepare with a cancelled context: err = %v, want context.Canceled", err)
	}
}

// TestFinalizeStagedBoundary checks the proof boundary: Finalize accepts a
// well-shaped proof — the QR session of E18-T3 and the landed proof of
// E18-T4 alike — without any portal operation (the broker proves the session
// on the portal itself), and refuses every malformed proof.
func TestFinalizeStagedBoundary(t *testing.T) {
	b := Bind(testConfig())

	io := &recordingPortalIO{}
	for _, proof := range []authn.Proof{{Kind: authn.SessionInJar}, {Kind: authn.Landed}} {
		if err := b.Finalize(context.Background(), io, proof); err != nil {
			t.Errorf("Finalize of a sound proof: unexpected error %v", err)
		}
	}
	if io.calls != 0 {
		t.Errorf("the boundary performed %d portal operations, want none", io.calls)
	}

	bad := []authn.Proof{
		{}, // no kind at all
		{Kind: authn.Landed, ReturnToken: "tok-" + testToken1}, // payload the kind forbids
		{Kind: authn.ReturnToken},                              // no token
		{Kind: authn.ProofKind(200)},                           // unknown kind
	}
	for i, p := range bad {
		err := b.Finalize(context.Background(), &recordingPortalIO{}, p)
		if err == nil {
			t.Errorf("Finalize %d accepted a malformed proof", i)
			continue
		}
		if strings.Contains(err.Error(), testToken1) {
			t.Errorf("Finalize %d echoed the proof payload", i)
		}
	}
}

// recordingPortalIO counts JSON calls and never answers one.
type recordingPortalIO struct{ calls int }

func (r *recordingPortalIO) JSON(context.Context, string, any, any) error {
	r.calls++
	return errors.New("govsso test: the portal must not be touched here")
}
