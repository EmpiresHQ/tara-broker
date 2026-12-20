package dokobit

import (
	"context"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// TestWrongFrameSource checks the synthetic bridge boundary: the real
// bridge.js accepts only the exact configured parent origin and source, and
// the wrapper and harness contain no remote host, portal asset or wildcard.
// The binding also refuses a frame origin that is not a separate https origin.
func TestWrongFrameSource(t *testing.T) {
	runBridgeBehavior(t, "wrong-source")

	bridge := readAsset(t, "widget/bridge.js")
	for _, forbidden := range []string{
		`"*"`, `'*'`, "document.cookie", "localStorage", "sessionStorage",
		"document.referrer", "eval(", "id.dokobit.com", "mobile-id", "phone",
		"control_code", "CardProof", "innerHTML",
	} {
		if strings.Contains(bridge, forbidden) {
			t.Errorf("the bridge contains forbidden marker %q", forbidden)
		}
	}

	harness := readAsset(t, "widget/bridge_test.html")
	for _, forbidden := range []string{
		"id.dokobit.com", "perearst24", "document.cookie", "localStorage",
		"sessionStorage", "eval(", `"*"`, `'*'`, "http://", "https://",
	} {
		if strings.Contains(harness, forbidden) {
			t.Errorf("the bridge harness contains remote or wildcard marker %q", forbidden)
		}
	}

	index := readAsset(t, "widget/index.html")
	for _, want := range []string{
		"https://id.dokobit.com/js/dokobit-integration.min.js",
		"bridge.js", "tara-widget-parent", `id="dokobit-identity"`, "no-referrer",
	} {
		if !strings.Contains(index, want) {
			t.Errorf("the wrapper does not contain %q", want)
		}
	}
	for _, forbidden := range []string{
		"perearst24", "document.cookie", "localStorage", "sessionStorage",
		"eval(", `"*"`, `'*'`, "http://",
	} {
		if strings.Contains(index, forbidden) {
			t.Errorf("the wrapper contains forbidden marker %q", forbidden)
		}
	}
	// The harness must start all five cases without a runtime error.
	runHarnessStarts(t)

	// A frame origin must be a separate exact https origin: the portal itself,
	// another scheme and a URL with a path are refused before any login.
	for _, bad := range []string{"", "http://widget.example", testPortalOrigin,
		"https://widget.example/index.html", "https://widget.example:8443"} {
		f := newTestPortalIO(t, testMintKey, testSessionToken)
		cfg := testPortalConfig(f, nil)
		cfg.FrameOrigin = bad
		b := Embedded(testBindingKey, cfg)
		if err := authn.ValidateBinding(b, testPortalOrigin); err == nil {
			t.Error("ValidateBinding accepted a frame origin that is not a separate exact https origin")
		}
	}

	// An invalid frame path is refused in Prepare before any portal operation.
	for _, bad := range []string{"", "relative/index.html", "//evil.example/index.html",
		"/widget/../admin", "/widget/index.html?x=1", "/widget/index.html#frag"} {
		f := newTestPortalIO(t, testMintKey, testSessionToken)
		cfg := testPortalConfig(f, nil)
		cfg.FramePath = bad
		b := Embedded(testBindingKey, cfg)
		requireBinding(t, b, "frame path")
		offer := authn.Offer{
			Binding: testBindingKey, Provider: "dokobit",
			Method: authn.MethodSmartIDCode, Input: authn.InputWidget, Surface: authn.SurfaceWidget,
		}
		_, err := b.Prepare(context.Background(), f, offer)
		requireQuietError(t, "Prepare with a bad frame path", err)
		if len(f.calls) != 0 {
			t.Error("Prepare touched the portal before refusing a bad frame path")
		}
	}
}
