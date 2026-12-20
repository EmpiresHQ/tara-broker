package dokobit

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/authn/authntest"
)

// Synthetic test material. None of it is real, and no failure message prints
// a token, a code, a phone number or a whole struct.
const (
	testBindingKey    = "dokobit-embedded"
	testBindingKeyB   = "dokobit-other"
	testPortalOrigin  = "https://www.perearst24.ee"
	testPortalOriginB = "https://portal-b.example"
	testFrameOrigin   = "https://widget.example"
	testFrameOriginA  = "https://widget-a.example"
	testFrameOriginB  = "https://widget-b.example"
	testFramePath     = "/dokobit/index.html"
	testFramePathB    = "/widget-b/index.html"
	testMintKey       = "dokobit-mint"
	testFinishKey     = "dokobit-finish"
	testConfigKey     = "dokobit-config"
	testMintKeyB      = "dokobit-mint-b"
	testFinishKeyB    = "dokobit-finish-b"
	testConfigKeyB    = "dokobit-config-b"
	testReturnField   = "dokobitReturnToken"
	testReturnFieldB  = "returnTokenB"
	testLocale        = "et"
	testLocaleB       = "lv"

	testSessionToken  = "SYNTH-SESSION-TOKEN-MARKER"
	testSessionTokenB = "SYNTH-SESSION-TOKEN-B-MARKER"
	testReturnToken   = "SYNTH-RETURN-TOKEN-MARKER"
	testReturnTokenB  = "SYNTH-RETURN-TOKEN-B-MARKER"
	testChallenge     = "SYNTH-CHALLENGE-MARKER"
	testPhone         = "SYNTH-PHONE-MARKER"
	testPersonalCode  = "SYNTH-CODE-MARKER"

	// T1 measured a Smart-ID timeout of about 90 seconds.
	testWidgetTimeout = 90 * time.Second
)

var testNow = time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

var (
	errTestPortalKey       = errors.New("test portal: unexpected route key")
	errTestPortalDecode    = errors.New("test portal: answer does not fit")
	errTestPortalStatus    = errors.New("test portal: unexpected status")
	errTestPortalTransport = errors.New("test portal: transport failed")
	errTestBrowser         = errors.New("test browser: refused")
)

func requireNoError(t *testing.T, label string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: unexpected error (%T)", label, err)
	}
}

func requireQuietError(t *testing.T, label string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: want an error, got nil", label)
	}
	msg := err.Error()
	for _, marker := range []string{testSessionToken, testSessionTokenB, testReturnToken,
		testReturnTokenB, testChallenge, testPhone, testPersonalCode} {
		if strings.Contains(msg, marker) {
			t.Errorf("%s: the failure echoes secret test material", label)
			return
		}
	}
}

func requireBinding(t *testing.T, b authn.Binding, label string) {
	t.Helper()
	if b.Provider == nil || b.Prepare == nil || b.Finalize == nil {
		t.Fatalf("%s: Embedded returned an incomplete binding", label)
	}
}

func onlyOffer(t *testing.T, b authn.Binding) authn.Offer {
	t.Helper()
	requireBinding(t, b, "offers")
	offers := b.Provider.Offers()
	if len(offers) != 1 {
		t.Fatalf("offers = %d, want exactly one verified classic widget offer", len(offers))
	}
	return offers[0]
}

func jsonAnswer(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("test answer does not marshal: %T", err)
	}
	return string(raw)
}

// fakePortalIO is one scripted PortalIO of a portal: every key it answers is
// declared in its answer map, and every call is recorded in order.
type fakePortalIO struct {
	answer map[string]string
	errs   map[string]error
	calls  []portalCall
}

type portalCall struct {
	key string
	in  any
	out any
}

func (f *fakePortalIO) JSON(ctx context.Context, key string, in, out any) error {
	if ctx == nil {
		return errors.New("test portal: nil context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f.calls = append(f.calls, portalCall{key: key, in: in, out: out})
	if err := f.errs[key]; err != nil {
		return err
	}
	answer, ok := f.answer[key]
	if !ok {
		return errTestPortalKey
	}
	if out == nil {
		// Status-only: the HTTP status was checked by the runtime and the
		// answer body, empty or not, is never decoded.
		return nil
	}
	if answer == "" {
		return errTestPortalDecode
	}
	if err := json.Unmarshal([]byte(answer), out); err != nil {
		return errTestPortalDecode
	}
	return nil
}

func (f *fakePortalIO) keys() []string {
	keys := make([]string, len(f.calls))
	for i, c := range f.calls {
		keys[i] = c.key
	}
	return keys
}

func (f *fakePortalIO) count(key string) int {
	n := 0
	for _, c := range f.calls {
		if c.key == key {
			n++
		}
	}
	return n
}

// checkFunc is one portal's config validation: it runs one declared config
// route through the same PortalIO and counts its calls.
func checkFunc(f *fakePortalIO, key string, calls *int) func(context.Context, authn.PortalIO) error {
	return func(ctx context.Context, pio authn.PortalIO) error {
		if calls != nil {
			*calls = *calls + 1
		}
		var ignored struct{}
		return pio.JSON(ctx, key, nil, &ignored)
	}
}

func testPortalConfig(f *fakePortalIO, checks *int) Portal {
	return Portal{
		Mint:        testMintKey,
		Finish:      testFinishKey,
		ReturnField: testReturnField,
		Locale:      testLocale,
		FrameOrigin: testFrameOrigin,
		FramePath:   testFramePath,
		Methods: []authn.Method{
			authn.MethodSmartIDQR, authn.MethodSmartIDCode,
			authn.MethodMobileID, authn.MethodIDCard,
		},
		Check: checkFunc(f, testConfigKey, checks),
	}
}

func newTestPortalIO(t *testing.T, mintKey, mintToken string) *fakePortalIO {
	t.Helper()
	return &fakePortalIO{answer: map[string]string{
		testConfigKey: `{}`,
		testFinishKey: "",
		mintKey:       jsonAnswer(t, map[string]string{"sessionToken": mintToken}),
	}}
}

// countingRuntime wraps the shared scripted runtime and counts every method
// call, so a provider attempt can prove it touched nothing it must not.
type countingRuntime struct {
	base     *authntest.Runtime
	waits    int
	jsons    int
	inputs   int
	prompts  int
	browsers int
	requests int
	cards    int
	launches []authn.BrowserLaunch
}

func newCountingRuntime(at time.Time) *countingRuntime {
	return &countingRuntime{base: &authntest.Runtime{
		At:    at,
		Input: authn.Input{IDCode: testPersonalCode, Phone: testPhone},
	}}
}

func (r *countingRuntime) Now() time.Time { return r.base.Now() }

func (r *countingRuntime) Wait(ctx context.Context, d time.Duration) error {
	r.waits++
	return r.base.Wait(ctx, d)
}

func (r *countingRuntime) JSON(ctx context.Context, key string, in, out any) error {
	r.jsons++
	return r.base.JSON(ctx, key, in, out)
}

func (r *countingRuntime) Inputs(ctx context.Context) (authn.Input, error) {
	r.inputs++
	return r.base.Inputs(ctx)
}

func (r *countingRuntime) Show(p authn.Prompt) error {
	r.prompts++
	return r.base.Show(p)
}

func (r *countingRuntime) Browser(ctx context.Context, launch authn.BrowserLaunch) (authn.BrowserResult, error) {
	r.browsers++
	r.launches = append(r.launches, launch)
	return r.base.Browser(ctx, launch)
}

func (r *countingRuntime) Request(ctx context.Context, q authn.Request) (authn.Reply, error) {
	r.requests++
	return r.base.Request(ctx, q)
}

func (r *countingRuntime) CardProof(ctx context.Context, nonce string) (authn.WebEIDToken, error) {
	r.cards++
	return r.base.CardProof(ctx, nonce)
}

var _ authn.Runtime = (*countingRuntime)(nil)

func (r *countingRuntime) quiet(t *testing.T, label string) {
	t.Helper()
	if r.waits != 0 {
		t.Errorf("%s: the provider waited %d times", label, r.waits)
	}
	if r.jsons != 0 {
		t.Errorf("%s: the provider made %d portal JSON calls on the runtime", label, r.jsons)
	}
	if r.inputs != 0 {
		t.Errorf("%s: the provider asked for saved inputs %d times", label, r.inputs)
	}
	if r.prompts != 0 {
		t.Errorf("%s: the provider showed %d broker prompts", label, r.prompts)
	}
	if r.requests != 0 {
		t.Errorf("%s: the provider made %d runtime requests", label, r.requests)
	}
	if r.cards != 0 {
		t.Errorf("%s: the provider requested %d card proofs", label, r.cards)
	}
}

func echoBrowser(token string) func(authn.BrowserLaunch) (authn.BrowserResult, error) {
	return func(launch authn.BrowserLaunch) (authn.BrowserResult, error) {
		return authn.BrowserResult{
			Challenge:   testChallenge,
			ReturnToken: token,
			State:       launch.State,
		}, nil
	}
}

func readAsset(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("asset %s is missing: %T", path, err)
	}
	return string(raw)
}

// bridgeBehaviorScript executes the real widget/bridge.js in a Node VM with a
// minimal synthetic parent, document and SDK. Assertions run inside Node and
// its output is discarded, so no synthetic token reaches a failure message.
const bridgeBehaviorScript = `
const fs = require("node:fs");
const vm = require("node:vm");
const assert = require("node:assert/strict");
const source = fs.readFileSync(process.argv[1], "utf8");
const scenario = process.argv[2];
const parentOrigin = "https://broker.example";
const posted = [];
const launched = [];
const listeners = [];
const container = { textContent: "" };
const meta = { getAttribute: (name) => name === "content" ? parentOrigin : "" };
let timers = [];
let nextTimer = 1;
const windowObj = {};
const parent = { postMessage: (data, target) => {
  posted.push({ data: JSON.parse(JSON.stringify(data)), target: target });
} };
windowObj.parent = parent;
windowObj.addEventListener = (type, fn) => { if (type === "message") { listeners.push(fn); } };
windowObj.removeEventListener = (type, fn) => {
  const i = listeners.indexOf(fn);
  if (i >= 0) { listeners.splice(i, 1); }
};
windowObj.DokobitIdentity = function (options) {
  launched.push(options);
  options.container.textContent = "Comparison code: 1234";
};
const documentObj = {
  querySelector: (sel) => sel === 'meta[name="tara-widget-parent"]' ? meta : null,
  getElementById: (id) => id === "dokobit-identity" ? container : null
};
const sandbox = {
  window: windowObj,
  document: documentObj,
  URL: URL,
  isFinite: isFinite,
  setTimeout: (fn) => { const id = nextTimer++; timers.push({ id: id, fn: fn }); return id; },
  clearTimeout: (id) => { timers = timers.filter((t) => t.id !== id); }
};
vm.createContext(sandbox);
vm.runInContext(source, sandbox, { filename: "bridge.js" });
function send(origin, sourceWindow, data) {
  for (const fn of listeners.slice()) {
    fn({ origin: origin, source: sourceWindow, data: data });
  }
}
function launch(challenge, until) {
  return {
    type: "tara-widget-launch", version: 1,
    session_token: "synthetic-session-token", state: "synthetic-state",
    challenge: challenge, method: "smartid-code", until: until
  };
}
const future = Math.floor(Date.now() / 1000) + 60;
assert.equal(posted.length, 1, "ready count");
assert.deepEqual(posted[0], { data: { type: "tara-widget-ready", version: 1 }, target: parentOrigin });
assert.equal(launched.length, 0, "early launch");

if (scenario === "wrong-source") {
  const hostile = launch("hostile-challenge", future);
  hostile.session_token = "hostile-session-token";
  send(parentOrigin, {}, hostile);
  assert.equal(launched.length, 0, "wrong source accepted");
  assert.equal(posted.length, 1, "wrong source posted");
  send("https://evil.example", parent, launch("alien-challenge", future));
  assert.equal(launched.length, 0, "wrong origin accepted");
  assert.equal(posted.length, 1, "wrong origin posted");
  send(parentOrigin, parent, launch("first-challenge", future));
  assert.equal(launched.length, 1, "valid launch count");
  assert.equal(launched[0].sessionToken, "synthetic-session-token");
  assert.equal(launched[0].container, container);
  assert.equal(typeof launched[0].callback, "function");
  launched[0].callback("synthetic-return-token");
  assert.equal(posted.length, 2, "result count");
  assert.deepEqual(posted[1], { data: {
    type: "tara-widget-result", version: 1,
    challenge: "first-challenge", return_token: "synthetic-return-token",
    state: "synthetic-state"
  }, target: parentOrigin });
  assert.equal(listeners.length, 0, "listener teardown");
} else if (scenario === "replay-challenge") {
  send(parentOrigin, parent, launch("first-challenge", future));
  assert.equal(launched.length, 1, "first launch count");
  const second = launch("wrong-challenge", future);
  second.session_token = "second-session-token";
  send(parentOrigin, parent, second);
  assert.equal(launched.length, 1, "second launch accepted");
  launched[0].callback("first-return-token");
  launched[0].callback("second-return-token");
  assert.equal(posted.length, 2, "duplicate result posted");
  assert.equal(posted[1].data.challenge, "first-challenge", "challenge not the launch challenge");
  assert.equal(posted[1].data.return_token, "first-return-token", "wrong return token posted");
  send(parentOrigin, parent, second);
  assert.equal(posted.length, 2, "replay after teardown posted");
  assert.equal(listeners.length, 0, "listener teardown after result");
} else {
  throw new Error("unknown scenario");
}
`

// harnessStartScript executes the harness inline script from bridge_test.html
// in a Node VM with a synthetic DOM to prove the top frame starts its cases.
const harnessStartScript = `
const fs = require("node:fs");
const vm = require("node:vm");
const assert = require("node:assert/strict");
const html = fs.readFileSync("widget/bridge_test.html", "utf8");
const start = html.lastIndexOf("<script>");
const end = html.lastIndexOf("</script>");
assert.ok(start >= 0 && end > start, "harness script missing");
const code = html.slice(start + "<script>".length, end);
const iframes = [];
function element(tag) {
  return {
    tagName: tag, children: [], attrs: {}, textContent: "",
    setAttribute: function (k, v) { this.attrs[k] = v; },
    appendChild: function (child) { this.children.push(child); return child; }
  };
}
const root = element("div");
const windowObj = {
  location: { pathname: "/bridge_test.html", origin: "https://wrapper.example", search: "" },
  addEventListener: function () {},
  removeEventListener: function () {}
};
const documentObj = {
  getElementById: function (id) { return id === "root" ? root : null; },
  createElement: function (tag) { const node = element(tag); if (tag === "iframe") { iframes.push(node); } return node; },
  body: element("body"),
  head: element("head")
};
const sandbox = {
  window: windowObj, document: documentObj, URLSearchParams: URLSearchParams,
  setTimeout: function () { return 1; }, clearTimeout: function () {}
};
vm.createContext(sandbox);
vm.runInContext(code, sandbox, { filename: "bridge_test.html" });
assert.equal(iframes.length, 5, "harness case count");
for (const frame of iframes) {
  assert.ok(String(frame.src).indexOf("?role=widget&case=") >= 0, "harness frame source");
}
`

func runBridgeBehavior(t *testing.T, scenario string) {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "node", "-e", bridgeBehaviorScript, "widget/bridge.js", scenario)
	if err := cmd.Run(); err != nil {
		t.Fatalf("the real bridge.js did not satisfy the %s behavior check", scenario)
	}
}

func runHarnessStarts(t *testing.T) {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "node", "-e", harnessStartScript)
	if err := cmd.Run(); err != nil {
		t.Fatal("the synthetic bridge harness did not start its cases")
	}
}

func TestClassicPersonalCodeOnly(t *testing.T) {
	f := newTestPortalIO(t, testMintKey, testSessionToken)
	checks := 0
	b := Embedded(testBindingKey, testPortalConfig(f, &checks))
	requireBinding(t, b, "classic")

	authntest.CheckProvider(t, b.Provider, nil)

	if got := b.Provider.ID(); got != "dokobit" {
		t.Errorf("provider ID = %q, want %q", got, "dokobit")
	}
	requireNoError(t, "ValidateBinding", authn.ValidateBinding(b, testPortalOrigin))

	offer := onlyOffer(t, b)
	if offer.Binding != testBindingKey || offer.Provider != "dokobit" {
		t.Error("the offer does not belong to this binding and provider")
	}
	if offer.Method != authn.MethodSmartIDCode {
		t.Error("the only verified offer is not classic Smart-ID")
	}
	if offer.Input != authn.InputWidget {
		t.Error("classic Smart-ID does not model provider-owned widget input")
	}
	if offer.Surface != authn.SurfaceWidget {
		t.Error("classic Smart-ID is not a widget surface")
	}
	if offer.StoredPush {
		t.Error("a browser-only widget must not advertise a stored push")
	}
	if offer.LocalCard {
		t.Error("the widget must not advertise the local card helper")
	}
	if len(offer.Choices) != 0 {
		t.Error("the classic widget must not advertise unverified choices")
	}
	if again := b.Provider.Offers(); !reflect.DeepEqual(offer, again[0]) || len(again) != 1 {
		t.Error("the offer list is not stable between calls")
	}

	ctx := context.Background()
	start, err := b.Prepare(ctx, f, offer)
	requireNoError(t, "Prepare", err)
	if start.SessionToken != testSessionToken {
		t.Error("Prepare did not carry the minted session token into the start")
	}
	if start.State == "" || len(start.State) > 4096 {
		t.Error("Prepare did not generate a bounded opaque state")
	}
	if start.Redirect != "" {
		t.Error("a widget start must not carry a redirect URL")
	}
	if checks != 1 {
		t.Errorf("the portal config check ran %d times, want once", checks)
	}
	if got := f.keys(); len(got) != 2 || got[0] != testConfigKey || got[1] != testMintKey {
		t.Error("Prepare did not validate config before minting on the declared routes")
	}
	if f.calls[1].in != nil {
		t.Error("the mint request carries a body")
	}

	rt := newCountingRuntime(testNow)
	rt.base.OnBrowser = echoBrowser(testReturnToken)
	proof, err := b.Provider.Run(ctx, rt, offer, start)
	requireNoError(t, "Run", err)
	if proof.Kind != authn.ReturnToken || proof.ReturnToken != testReturnToken {
		t.Error("Run did not return the one opaque return token")
	}
	rt.quiet(t, "classic run")
	if rt.browsers != 1 || len(rt.launches) != 1 {
		t.Fatalf("launches = %d, want exactly one browser launch", rt.browsers)
	}
	launch := rt.launches[0]
	if launch.Origin != testFrameOrigin || launch.Path != testFramePath {
		t.Error("the launch does not use the configured frame origin and path")
	}
	if launch.Method != authn.MethodSmartIDCode {
		t.Error("the launch method is not classic Smart-ID")
	}
	if launch.SessionToken != start.SessionToken || launch.State != start.State {
		t.Error("the launch does not carry the prepared session token and state")
	}
	if launch.Challenge != "" {
		t.Error("the provider must leave the one-time challenge to the controller")
	}
	if !launch.Until.Equal(testNow.Add(testWidgetTimeout)) {
		t.Error("the launch deadline is not the measured Smart-ID timeout from now")
	}

	bridge := readAsset(t, "widget/bridge.js")
	if !strings.Contains(bridge, `"smartid-code"`) {
		t.Error("the bridge does not model classic Smart-ID")
	}
	lowered := strings.ToLower(bridge)
	if strings.Contains(lowered, "mobile-id") || strings.Contains(lowered, "phone") {
		t.Error("the bridge models an unverified method or collects a phone number")
	}
	index := readAsset(t, "widget/index.html")
	if !strings.Contains(index, "https://id.dokobit.com/js/dokobit-integration.min.js") {
		t.Error("the wrapper does not load the approved Dokobit SDK")
	}
}

func TestWidgetOwnsCode(t *testing.T) {
	f := newTestPortalIO(t, testMintKey, testSessionToken)
	checks := 0
	b := Embedded(testBindingKey, testPortalConfig(f, &checks))
	requireBinding(t, b, "widget")
	offer := onlyOffer(t, b)

	ctx := context.Background()
	start, err := b.Prepare(ctx, f, offer)
	requireNoError(t, "Prepare", err)

	rt := newCountingRuntime(testNow)
	rt.base.OnBrowser = echoBrowser(testReturnToken)
	proof, err := b.Provider.Run(ctx, rt, offer, start)
	requireNoError(t, "Run", err)
	if proof.Kind != authn.ReturnToken {
		t.Error("the widget did not end on the single return token proof")
	}
	if rt.prompts != 0 {
		t.Errorf("the broker comparison surface received %d prompts, want none", rt.prompts)
	}
	rt.quiet(t, "widget run")

	bridge := readAsset(t, "widget/bridge.js")
	if strings.Contains(bridge, "control_code") {
		t.Error("the bridge carries a broker-owned comparison code")
	}
	index := readAsset(t, "widget/index.html")
	if !strings.Contains(index, `id="dokobit-identity"`) {
		t.Error("the wrapper has no container where the widget displays its own comparison code")
	}
}

func TestReturnTokenOnce(t *testing.T) {
	f := newTestPortalIO(t, testMintKey, testSessionToken)
	checks := 0
	b := Embedded(testBindingKey, testPortalConfig(f, &checks))
	requireBinding(t, b, "once")
	offer := onlyOffer(t, b)

	ctx := context.Background()
	start, err := b.Prepare(ctx, f, offer)
	requireNoError(t, "Prepare", err)
	if checks != 1 {
		t.Error("Prepare did not run the config check")
	}

	rt := newCountingRuntime(testNow)
	rt.base.OnBrowser = echoBrowser(testReturnToken)
	proof, err := b.Provider.Run(ctx, rt, offer, start)
	requireNoError(t, "Run", err)
	if rt.browsers != 1 {
		t.Fatalf("launches = %d, want exactly one", rt.browsers)
	}
	if proof.Kind != authn.ReturnToken || proof.ReturnToken != testReturnToken || proof.State != "" {
		t.Error("Run did not return exactly one opaque return token proof")
	}
	requireNoError(t, "ValidateProof", authn.ValidateProof(proof))

	requireNoError(t, "Finalize empty 200", b.Finalize(ctx, f, proof))
	if f.count(testFinishKey) != 1 {
		t.Fatalf("finish calls = %d, want exactly one", f.count(testFinishKey))
	}
	var finish portalCall
	for _, c := range f.calls {
		if c.key == testFinishKey {
			finish = c
		}
	}
	if finish.out != nil {
		t.Error("Finalize did not ask for status-only finish handling")
	}
	body, ok := finish.in.(map[string]string)
	if !ok {
		t.Fatal("Finalize did not send the declared finish object")
	}
	if len(body) != 2 {
		t.Error("the finish body does not have exactly the token field and the locale")
	}
	if body[testReturnField] != testReturnToken {
		t.Error("the finish body does not carry the return token in the declared field")
	}
	if body["locale"] != testLocale {
		t.Error("the finish body does not carry the configured locale")
	}

	for _, sentinel := range []error{errTestPortalStatus, errTestPortalTransport} {
		failIO := &fakePortalIO{
			answer: map[string]string{testFinishKey: ""},
			errs:   map[string]error{testFinishKey: sentinel},
		}
		err := b.Finalize(ctx, failIO, proof)
		if !errors.Is(err, sentinel) {
			t.Errorf("Finalize did not preserve the portal error %T", sentinel)
		}
	}

	// Every malformed browser result is refused without a second launch and
	// without leaking the token into the error.
	cases := []struct {
		label string
		edit  func(*authn.BrowserResult)
		fail  bool
	}{
		{"wrong state", func(r *authn.BrowserResult) { r.State = "other-" + start.State }, false},
		{"empty return token", func(r *authn.BrowserResult) { r.ReturnToken = "" }, false},
		{"empty challenge", func(r *authn.BrowserResult) { r.Challenge = "" }, false},
		{"session token reused as return token", func(r *authn.BrowserResult) { r.ReturnToken = start.SessionToken }, false},
		{"browser failure", func(r *authn.BrowserResult) {}, true},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			badRT := newCountingRuntime(testNow)
			badRT.base.OnBrowser = func(launch authn.BrowserLaunch) (authn.BrowserResult, error) {
				result := authn.BrowserResult{
					Challenge:   testChallenge,
					ReturnToken: testReturnToken,
					State:       launch.State,
				}
				tc.edit(&result)
				if tc.fail {
					return authn.BrowserResult{}, errTestBrowser
				}
				return result, nil
			}
			badProof, err := b.Provider.Run(ctx, badRT, offer, start)
			requireQuietError(t, "Run "+tc.label, err)
			if badProof != (authn.Proof{}) {
				t.Error("a refused browser result still produced a proof")
			}
			if badRT.browsers != 1 {
				t.Errorf("browser launches = %d, want one without retry", badRT.browsers)
			}
			badRT.quiet(t, "refused browser result")
		})
	}

	// Missing session token: the mint answer without a token is refused.
	emptyMint := &fakePortalIO{answer: map[string]string{
		testConfigKey: `{}`,
		testMintKey:   `{}`,
	}}
	b2 := Embedded(testBindingKey, testPortalConfig(emptyMint, nil))
	requireBinding(t, b2, "empty mint")
	offer2 := onlyOffer(t, b2)
	_, err = b2.Prepare(ctx, emptyMint, offer2)
	requireQuietError(t, "Prepare without session token", err)

	// A hand-made start without a session token is refused before any runtime
	// operation.
	noTokenRT := newCountingRuntime(testNow)
	noTokenProof, err := b.Provider.Run(ctx, noTokenRT, offer, authn.Start{State: start.State})
	requireQuietError(t, "Run without session token", err)
	if noTokenProof != (authn.Proof{}) {
		t.Error("Run without a session token returned a proof")
	}
	noTokenRT.quiet(t, "no session token")
	if noTokenRT.browsers != 0 {
		t.Error("Run without a session token launched a browser")
	}

	// The real bridge script posts one result for the launch challenge and
	// ignores a replayed result or a second launch with another challenge.
	runBridgeBehavior(t, "replay-challenge")
}

func TestTwoPortalMints(t *testing.T) {
	ioA := &fakePortalIO{answer: map[string]string{
		testConfigKey: `{}`,
		testFinishKey: "",
		testMintKey:   jsonAnswer(t, map[string]string{"sessionToken": testSessionToken}),
	}}
	ioB := &fakePortalIO{answer: map[string]string{
		testConfigKeyB: `{}`,
		testFinishKeyB: "",
		testMintKeyB:   jsonAnswer(t, map[string]string{"sessionToken": testSessionTokenB}),
	}}
	checksA, checksB := 0, 0
	cfgA := testPortalConfig(ioA, &checksA)
	cfgB := testPortalConfig(ioB, &checksB)
	cfgB.Mint = testMintKeyB
	cfgB.Finish = testFinishKeyB
	cfgB.ReturnField = testReturnFieldB
	cfgB.Locale = testLocaleB
	cfgB.FrameOrigin = testFrameOriginB
	cfgB.FramePath = testFramePathB
	cfgB.Check = checkFunc(ioB, testConfigKeyB, &checksB)

	bA := Embedded(testBindingKey, cfgA)
	bB := Embedded(testBindingKeyB, cfgB)
	requireBinding(t, bA, "portal A")
	requireBinding(t, bB, "portal B")
	requireNoError(t, "ValidateBinding A", authn.ValidateBinding(bA, testPortalOrigin))
	requireNoError(t, "ValidateBinding B", authn.ValidateBinding(bB, testPortalOriginB))

	offerA := onlyOffer(t, bA)
	offerB := onlyOffer(t, bB)
	if offerA.Binding != testBindingKey || offerB.Binding != testBindingKeyB {
		t.Error("the two bindings do not keep their own offer keys")
	}

	ctx := context.Background()
	startA, err := bA.Prepare(ctx, ioA, offerA)
	requireNoError(t, "Prepare A", err)
	if len(ioB.calls) != 0 {
		t.Errorf("portal A's Prepare touched portal B %d times", len(ioB.calls))
	}
	if startA.SessionToken != testSessionToken {
		t.Error("portal A's start does not carry portal A's minted session")
	}
	startB, err := bB.Prepare(ctx, ioB, offerB)
	requireNoError(t, "Prepare B", err)
	if startB.SessionToken != testSessionTokenB {
		t.Error("portal B's start does not carry portal B's minted session")
	}
	if checksA != 1 || checksB != 1 {
		t.Errorf("portal config checks = %d and %d, want one each", checksA, checksB)
	}
	if got := ioA.keys(); len(got) != 2 || got[0] != testConfigKey || got[1] != testMintKey {
		t.Error("portal A used another portal's config or mint route")
	}
	if got := ioB.keys(); len(got) != 2 || got[0] != testConfigKeyB || got[1] != testMintKeyB {
		t.Error("portal B used another portal's config or mint route")
	}

	rtA := newCountingRuntime(testNow)
	rtA.base.OnBrowser = echoBrowser(testReturnToken)
	proofA, err := bA.Provider.Run(ctx, rtA, offerA, startA)
	requireNoError(t, "Run A", err)
	rtB := newCountingRuntime(testNow)
	rtB.base.OnBrowser = echoBrowser(testReturnTokenB)
	proofB, err := bB.Provider.Run(ctx, rtB, offerB, startB)
	requireNoError(t, "Run B", err)

	if len(rtA.launches) != 1 || rtA.launches[0].Origin != testFrameOrigin ||
		rtA.launches[0].Path != testFramePath || rtA.launches[0].SessionToken != startA.SessionToken {
		t.Error("portal A's launch is not on portal A's frame and session")
	}
	if len(rtB.launches) != 1 || rtB.launches[0].Origin != testFrameOriginB ||
		rtB.launches[0].Path != testFramePathB || rtB.launches[0].SessionToken != startB.SessionToken {
		t.Error("portal B's launch is not on portal B's frame and session")
	}
	if proofA.ReturnToken != testReturnToken || proofB.ReturnToken != testReturnTokenB {
		t.Error("the two portals' return tokens were mixed")
	}

	// A binding refuses the other portal's offer before touching a runtime.
	for _, tc := range []struct {
		label string
		b     authn.Binding
		offer authn.Offer
		start authn.Start
	}{
		{"A with B's offer", bA, offerB, startB},
		{"B with A's offer", bB, offerA, startA},
	} {
		rt := newCountingRuntime(testNow)
		proof, err := tc.b.Provider.Run(ctx, rt, tc.offer, tc.start)
		requireQuietError(t, tc.label, err)
		if proof != (authn.Proof{}) {
			t.Errorf("%s: a foreign offer produced a proof", tc.label)
		}
		rt.quiet(t, tc.label)
		if rt.browsers != 0 {
			t.Errorf("%s: a foreign offer launched a browser", tc.label)
		}
	}

	// Each portal finalizes on its own route with its own field and locale.
	requireNoError(t, "Finalize A", bA.Finalize(ctx, ioA, proofA))
	requireNoError(t, "Finalize B", bB.Finalize(ctx, ioB, proofB))
	if ioA.count(testFinishKey) != 1 || ioA.count(testFinishKeyB) != 0 {
		t.Error("portal A did not finalize exactly once on its own route")
	}
	if ioB.count(testFinishKeyB) != 1 || ioB.count(testFinishKey) != 0 {
		t.Error("portal B did not finalize exactly once on its own route")
	}
	bodyA := lastFinishInput(t, ioA, testFinishKey)
	bodyB := lastFinishInput(t, ioB, testFinishKeyB)
	if bodyA[testReturnField] != testReturnToken || bodyA["locale"] != testLocale {
		t.Error("portal A's finish body is not portal A's declared shape")
	}
	if bodyB[testReturnFieldB] != testReturnTokenB || bodyB["locale"] != testLocaleB {
		t.Error("portal B's finish body is not portal B's declared shape")
	}
}

func lastFinishInput(t *testing.T, f *fakePortalIO, key string) map[string]string {
	t.Helper()
	var in any
	for _, c := range f.calls {
		if c.key == key {
			in = c.in
		}
	}
	body, ok := in.(map[string]string)
	if !ok {
		t.Fatalf("the finish call on %s sent no field map", key)
	}
	return body
}
