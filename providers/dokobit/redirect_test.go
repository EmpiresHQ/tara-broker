package dokobit

import (
	"errors"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// Synthetic hosted-return test material. None of it is real, and no failure
// message prints a token, a state or a whole candidate.
const (
	testRedirectMintPath     = "/api/dokobit-session/redirect"
	testRedirectSpaPath      = "/login/dokobit/redirect"
	testRedirectProviderURL  = "https://id.dokobit.com/synthetic-redirect-path"
	testRedirectBridgeMarker = "SYNTH-BRIDGE-MARKER"
)

func redirectQuery(state string) string {
	return "session_token=" + testSessionToken + "&state=" + state
}

func syntheticPortalRedirectDestination(state string) string {
	return testRedirectSpaPath + "?" + redirectQuery(state)
}

func observedHostedReturnCandidate(state string) hostedReturnCandidate {
	return hostedReturnCandidate{
		PortalOrigin: testPortalOrigin,
		HTTPMethod:   "POST",
		Path:         testRedirectMintPath,
		State:        state,
		ProviderURL:  testRedirectProviderURL,
		Destination:  syntheticPortalRedirectDestination(state),
		AuthMethod:   authn.MethodSmartIDCode,
		PreAuthJar:   true,
	}
}

// TestWrongState checks the one-use state guard and the candidate state
// validation: a mismatched state is refused without consuming the fresh one, a
// replay is refused, and a candidate without a state is refused explicitly.
func TestWrongState(t *testing.T) {
	guard, err := newRedirectState()
	requireNoError(t, "fresh redirect state", err)
	if guard == nil {
		t.Fatal("newRedirectState returned no guard")
	}
	fresh := guard.state()
	if !validOpaque(fresh) {
		t.Error("a fresh hosted-return state is not a bounded printable opaque value")
	}
	second, err := newRedirectState()
	requireNoError(t, "second redirect state", err)
	if second == nil {
		t.Fatal("newRedirectState returned no second guard")
	}
	if second.state() == fresh {
		t.Error("two hosted-return attempts share the same state")
	}

	if err := guard.accept(second.state()); !errors.Is(err, errRedirectStateMismatch) {
		t.Error("a mismatched hosted-return state was not refused as a mismatch")
	}
	if err := guard.accept(""); !errors.Is(err, errRedirectStateMismatch) {
		t.Error("an empty hosted-return state was not refused as a mismatch")
	}
	if err := guard.accept(fresh); err != nil {
		t.Error("the exact fresh hosted-return state was refused")
	}
	if err := guard.accept(fresh); !errors.Is(err, errRedirectStateUsed) {
		t.Error("a replayed hosted-return state was not refused as already used")
	}

	base := observedHostedReturnCandidate(fresh)
	mixed := base
	mixed.Destination = syntheticPortalRedirectDestination(second.state())
	if err := validateHostedReturn(mixed); !errors.Is(err, errRedirectStateMismatch) {
		t.Error("a hosted-return URL carrying another state was not refused as a mismatch")
	}
	noState := base
	noState.State = ""
	if err := validateHostedReturn(noState); !errors.Is(err, errRedirectStateMissing) {
		t.Error("a hosted-return candidate without a state was not refused")
	}
	for _, e := range []error{errRedirectStateMismatch, errRedirectStateUsed, errRedirectStateMissing} {
		msg := e.Error()
		if fresh != "" && strings.Contains(msg, fresh) {
			t.Error("a state error echoes secret state material")
		}
		if second.state() != "" && strings.Contains(msg, second.state()) {
			t.Error("a state error echoes secret state material")
		}
	}
}

// TestPortalOnlyReturnUnavailable checks the observed hosted-return candidate:
// its only landing is the portal SPA, so validation refuses it and no offer is
// produced. Every candidate argument is validated explicitly before use.
func TestPortalOnlyReturnUnavailable(t *testing.T) {
	guard, err := newRedirectState()
	requireNoError(t, "fresh redirect state", err)
	if guard == nil {
		t.Fatal("newRedirectState returned no guard")
	}
	candidate := observedHostedReturnCandidate(guard.state())

	if err := validateHostedReturn(candidate); !errors.Is(err, errHostedReturnPortalOnly) {
		t.Error("the observed portal-SPA hosted return was not refused as portal-only")
	}
	absolute := candidate
	absolute.Destination = testPortalOrigin + candidate.Destination
	if err := validateHostedReturn(absolute); !errors.Is(err, errHostedReturnPortalOnly) {
		t.Error("an absolute portal-SPA hosted return was not refused as portal-only")
	}

	edits := []struct {
		label string
		edit  func(*hostedReturnCandidate)
		want  error
	}{
		{"wrong portal origin", func(c *hostedReturnCandidate) {
			c.PortalOrigin = "http://www.perearst24.ee"
		}, errHostedReturnCandidate},
		{"wrong mint method", func(c *hostedReturnCandidate) {
			c.HTTPMethod = "GET"
		}, errHostedReturnCandidate},
		{"wrong mint path", func(c *hostedReturnCandidate) {
			c.Path = "/api/dokobit-session"
		}, errHostedReturnCandidate},
		{"foreign provider URL", func(c *hostedReturnCandidate) {
			c.ProviderURL = "https://id.dokobit.com.evil.example/redirect"
		}, errHostedReturnProvider},
		{"provider URL with userinfo", func(c *hostedReturnCandidate) {
			c.ProviderURL = "https://user@id.dokobit.com/redirect"
		}, errHostedReturnProvider},
		{"provider URL not https", func(c *hostedReturnCandidate) {
			c.ProviderURL = "http://id.dokobit.com/redirect"
		}, errHostedReturnProvider},
		{"no pre-auth jar", func(c *hostedReturnCandidate) {
			c.PreAuthJar = false
		}, errHostedReturnNoJar},
		{"unsupported method", func(c *hostedReturnCandidate) {
			c.AuthMethod = authn.MethodMobileID
		}, errHostedReturnMethodUnsupported},
		{"other portal path", func(c *hostedReturnCandidate) {
			c.Destination = "/login/dokobit/other?" + redirectQuery(c.State)
		}, errHostedReturnDestination},
		{"extra return parameter", func(c *hostedReturnCandidate) {
			c.Destination = testRedirectSpaPath + "?" + redirectQuery(c.State) + "&extra=1"
		}, errHostedReturnDestination},
		{"missing session token", func(c *hostedReturnCandidate) {
			c.Destination = testRedirectSpaPath + "?state=" + c.State
		}, errHostedReturnDestination},
		{"fragment on destination", func(c *hostedReturnCandidate) {
			c.Destination = syntheticPortalRedirectDestination(c.State) + "#frag"
		}, errHostedReturnDestination},
		{"http destination", func(c *hostedReturnCandidate) {
			c.Destination = "http://www.perearst24.ee" + syntheticPortalRedirectDestination(c.State)
		}, errHostedReturnDestination},
	}
	for _, tc := range edits {
		c := candidate
		tc.edit(&c)
		if err := validateHostedReturn(c); !errors.Is(err, tc.want) {
			t.Errorf("%s: the candidate was not refused with its fixed reason", tc.label)
		}
	}

	if _, ok := hostedReturnOffer(testBindingKey, candidate); ok {
		t.Error("a portal-only hosted return produced an offer")
	}

	f := newTestPortalIO(t, testMintKey, testSessionToken)
	b := Embedded(testBindingKey, testPortalConfig(f, nil))
	for _, o := range b.Provider.Offers() {
		if o.Surface == authn.SurfaceRedirect {
			t.Error("the provider advertises a redirect offer without a supported return")
		}
	}

	for _, e := range []error{
		errHostedReturnPortalOnly, errHostedReturnDestination,
		errHostedReturnProvider, errRedirectStateMismatch,
	} {
		msg := e.Error()
		if strings.Contains(msg, testSessionToken) {
			t.Error("a hosted-return error echoes secret token material")
		}
		if guard.state() != "" && strings.Contains(msg, guard.state()) {
			t.Error("a hosted-return error echoes secret state material")
		}
	}
}

// TestSmartIDPlusRedirect checks that a Smart-ID hosted redirect requires a
// documented bridge, that an arbitrary bridge label does not activate one, and
// that no Smart-ID QR surface is invented anywhere.
func TestSmartIDPlusRedirect(t *testing.T) {
	guard, err := newRedirectState()
	requireNoError(t, "fresh redirect state", err)
	if guard == nil {
		t.Fatal("newRedirectState returned no guard")
	}
	base := observedHostedReturnCandidate(guard.state())

	if err := validateHostedReturn(base); !errors.Is(err, errHostedReturnPortalOnly) {
		t.Error("the observed portal-only Smart-ID candidate was not refused as portal-only")
	}

	external := base
	external.Destination = "https://return.example/dokobit/callback?" + redirectQuery(base.State)
	if err := validateHostedReturn(external); !errors.Is(err, errHostedReturnNoBridge) {
		t.Error("a Smart-ID redirect without a documented bridge was not refused")
	}
	claimed := external
	claimed.Bridge = testRedirectBridgeMarker
	if err := validateHostedReturn(claimed); !errors.Is(err, errHostedReturnNoBridge) {
		t.Error("an undocumented bridge label was treated as a documented bridge")
	}
	if redirectBridgeDocumented(authn.MethodSmartIDCode) {
		t.Error("a Smart-ID hosted-return bridge is claimed without T1 evidence")
	}
	for _, m := range []authn.Method{authn.MethodSmartIDQR, authn.MethodMobileID, authn.MethodIDCard} {
		if redirectBridgeDocumented(m) {
			t.Error("an undocumented hosted-return bridge is claimed")
		}
	}

	qr := base
	qr.AuthMethod = authn.MethodSmartIDQR
	if err := validateHostedReturn(qr); !errors.Is(err, errHostedReturnMethodUnsupported) {
		t.Error("a Smart-ID QR redirect candidate was not refused as unsupported")
	}

	for _, c := range []hostedReturnCandidate{base, external, claimed, qr} {
		if _, ok := hostedReturnOffer(testBindingKey, c); ok {
			t.Error("a hosted-return candidate produced an offer without a documented bridge")
		}
	}
	f := newTestPortalIO(t, testMintKey, testSessionToken)
	b := Embedded(testBindingKey, testPortalConfig(f, nil))
	for _, o := range b.Provider.Offers() {
		if o.Method == authn.MethodSmartIDQR || o.Surface == authn.SurfaceQRLink || o.Surface == authn.SurfaceQRPNG {
			t.Error("the provider invents a Smart-ID QR offer")
		}
	}
}
