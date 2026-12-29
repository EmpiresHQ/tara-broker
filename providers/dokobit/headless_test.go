package dokobit

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"log"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/authn/authntest"
)

// Synthetic headless test material. None of it is real, and no failure message
// prints a token, a control code, a personal code, a phone number or a whole
// struct.
const (
	testHeadlessBindingKey = "dokobit-headless"
	testHeadlessCode       = "60001019906"
	testHeadlessMessage    = "SYNTH-PORTAL-MESSAGE-MARKER"
)

// syntheticConfigHTML builds the measured form config HTML with HTML-escaped
// JSON data-* attributes, as the fake Dokobit host answers it.
func syntheticConfigHTML(token string, methods []string, action, statusURL string) string {
	objs := make([]map[string]any, 0, len(methods))
	for _, m := range methods {
		objs = append(objs, map[string]any{"id": m, "attributes": []any{}, "isTabEnabled": true})
	}
	methodsJSON, _ := json.Marshal(objs)
	form, _ := json.Marshal(map[string]any{
		"fields": map[string]any{
			"codeSmartid":    map[string]any{},
			"countrySmartid": map[string]any{"value": "ee"},
		},
		"method": "POST",
		"action": action,
	})
	return `<div id="dokobit-identity-config"` +
		` data-supported-methods="` + html.EscapeString(string(methodsJSON)) + `"` +
		` data-smart-id-form="` + html.EscapeString(string(form)) + `"` +
		` data-smart-id-status-url="` + html.EscapeString(statusURL) + `"></div>`
}

// headlessHost is a synthetic fake Dokobit host (E22-T1 addendum shapes). It
// answers only the three declared templated routes of the headless binding.
type headlessHost struct {
	token         string
	methods       []string
	action        string
	statusURL     string
	configHTML    string
	configStatus  int
	startAnswer   string
	startStatus   int
	statusAnswers []string
	statusHTTP    int
	statusCalls   int
}

func newHeadlessHost(token string) *headlessHost {
	return &headlessHost{
		token:        token,
		methods:      []string{"mobile", "smartid", "smartcard"},
		action:       "/api/authentication/" + token + "/smartid",
		statusURL:    "/api/authentication/" + token + "/smartid/status",
		configStatus: 200,
		startAnswer:  `{"status":"ok","control_code":"1234"}`,
		startStatus:  200,
		statusAnswers: []string{
			`{"status":"waiting"}`,
			`{"status":"waiting"}`,
			`{"status":"ok","secretToken":"` + testReturnToken + `"}`,
		},
		statusHTTP: 200,
	}
}

func (h *headlessHost) request(q authn.Request) (authn.Reply, error) {
	switch q.Route {
	case headlessConfigRoute:
		body := h.configHTML
		if body == "" {
			body = syntheticConfigHTML(h.token, h.methods, h.action, h.statusURL)
		}
		return authn.Reply{Status: h.configStatus, Body: []byte(body)}, nil
	case headlessStartRoute:
		return authn.Reply{Status: h.startStatus, Body: []byte(h.startAnswer)}, nil
	case headlessStatusRoute:
		i := h.statusCalls
		h.statusCalls++
		if i >= len(h.statusAnswers) {
			return authn.Reply{}, errors.New("test: unexpected extra status poll")
		}
		return authn.Reply{Status: h.statusHTTP, Body: []byte(h.statusAnswers[i])}, nil
	default:
		return authn.Reply{}, errors.New("test: unexpected provider route key")
	}
}

// newHeadlessRuntime builds the scripted attempt runtime against the fake
// Dokobit host. A JSON operation, browser launch or card proof would fail as
// unscripted: the headless binding uses none of them.
func newHeadlessRuntime(at time.Time, h *headlessHost) *authntest.Runtime {
	rt := &authntest.Runtime{
		At:    at,
		Input: authn.Input{IDCode: testHeadlessCode, Phone: testPhone},
	}
	rt.OnRequest = h.request
	rt.OnJSON = func(string, any, any) error {
		return errors.New("test: unexpected portal JSON on the attempt runtime")
	}
	return rt
}

// headlessTimeoutRuntime simulates the attempt deadline passing on a wait.
type headlessTimeoutRuntime struct {
	*authntest.Runtime
}

func (r *headlessTimeoutRuntime) Wait(context.Context, time.Duration) error {
	return context.DeadlineExceeded
}

// headlessSetup builds one headless binding over a fresh fake portal. The
// returned counter counts the portal config checks.
func headlessSetup(t *testing.T) (*fakePortalIO, authn.Binding, authn.Offer, *int) {
	t.Helper()
	f := newTestPortalIO(t, testMintKey, testSessionToken)
	checks := 0
	cfg := Portal{
		Mint:        testMintKey,
		Finish:      testFinishKey,
		ReturnField: testReturnField,
		Locale:      testLocale,
		Methods:     []authn.Method{authn.MethodSmartIDCode},
		Check:       checkFunc(f, testConfigKey, &checks),
	}
	b := Headless(testHeadlessBindingKey, cfg)
	requireBinding(t, b, "Headless")
	offers := b.Provider.Offers()
	if len(offers) != 1 {
		t.Fatalf("Headless offers = %d, want exactly one classic Smart-ID offer", len(offers))
	}
	return f, b, offers[0], &checks
}

// requireHeadlessQuietError checks that an error is non-nil and never repeats
// personal codes, tokens, phone numbers or portal text.
func requireHeadlessQuietError(t *testing.T, label string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: want an error, got nil", label)
	}
	msg := err.Error()
	for _, marker := range []string{
		testSessionToken, testSessionTokenB, testReturnToken, testReturnTokenB,
		testHeadlessCode, testPhone, testChallenge, testHeadlessMessage,
	} {
		if strings.Contains(msg, marker) {
			t.Errorf("%s: the failure echoes secret test material", label)
			return
		}
	}
}

// headlessFixedMessage reports whether msg is one of the provider's fixed
// failure messages: a fixed message carries no dynamic value at all.
func headlessFixedMessage(msg string) bool {
	for _, e := range []error{
		errHeadlessNoContext, errHeadlessNoRuntime, errHeadlessNoPortalIO,
		errHeadlessForeignOffer, errHeadlessBadOffer, errHeadlessBadConfig,
		errHeadlessNoSessionToken, errHeadlessBadStart, errHeadlessNoInput,
		errHeadlessConfigDiv, errHeadlessConfigShape, errHeadlessControlCode,
		errHeadlessBadAnswer, errHeadlessRejected, errHeadlessExpired,
		errHeadlessNoSecret, errHeadlessBadProof, errHeadlessCardNonce,
		errHeadlessCardProof, errHeadlessCardSecret, errHeadlessCardFinish,
	} {
		if msg == e.Error() {
			return true
		}
	}
	return false
}

// requestCount counts recorded requests with the given route key.
func requestCount(reqs []authn.Request, route string) int {
	n := 0
	for _, q := range reqs {
		if q.Route == route {
			n++
		}
	}
	return n
}

// TestHeadlessClassicLogin checks the whole headless classic Smart-ID flow
// against a synthetic fake Dokobit host and fake portal: mint, form config,
// form-urlencoded start with the stored personal code, the control code on the
// owner's compare surface, waiting, waiting, ok with the secret token, and the
// portal finish with the exact field and locale.
func TestHeadlessClassicLogin(t *testing.T) {
	f, b, offer, checks := headlessSetup(t)
	if got := b.Provider.ID(); got != "dokobit" {
		t.Fatalf("provider ID = %q, want %q", got, "dokobit")
	}
	if b.Key != testHeadlessBindingKey {
		t.Error("the binding key is not the headless binding key")
	}
	if err := authn.ValidateBinding(b, testPortalOrigin); err != nil {
		t.Errorf("ValidateBinding(headless binding) = %v, want nil", err)
	}
	if offer.Binding != testHeadlessBindingKey || offer.Provider != "dokobit" {
		t.Error("the offer does not belong to this headless binding and provider")
	}
	if offer.Method != authn.MethodSmartIDCode {
		t.Error("the headless offer is not classic Smart-ID")
	}
	if offer.Input != authn.InputPersonalCode {
		t.Error("the headless classic offer does not take the stored personal code")
	}
	if offer.Surface != authn.SurfaceCompare {
		t.Error("the headless classic offer does not show the compare surface")
	}
	if !offer.StoredPush {
		t.Error("the verified headless classic push is not advertised as a stored push")
	}
	if offer.LocalCard {
		t.Error("the headless classic offer must not advertise the local card helper")
	}
	if len(offer.Choices) != 0 {
		t.Error("the headless classic offer must not advertise unverified choices")
	}
	if again := b.Provider.Offers(); len(again) != 1 || !reflect.DeepEqual(again[0], offer) {
		t.Error("the offer list is not stable between calls")
	}

	wantRoutes := map[string]authn.Route{
		headlessConfigRoute:        {Key: headlessConfigRoute, Method: "GET", Path: "/auth/{token}", HTML: true},
		headlessStartRoute:         {Key: headlessStartRoute, Method: "POST", Path: "/api/authentication/{token}/smartid"},
		headlessStatusRoute:        {Key: headlessStatusRoute, Method: "GET", Path: "/api/authentication/{token}/smartid/status"},
		headlessCardChallengeRoute: {Key: headlessCardChallengeRoute, Method: "GET", Path: "/api/authentication/{token}/web-eid/challenge"},
		headlessCardLoginRoute:     {Key: headlessCardLoginRoute, Method: "POST", Path: "/api/authentication/{token}/web-eid/login"},
	}
	if len(b.ProviderRoutes) != 1 {
		t.Fatalf("the headless binding declared %d provider origin rule(s), want one", len(b.ProviderRoutes))
	}
	rule := b.ProviderRoutes[0]
	if rule.Origin != headlessOrigin {
		t.Error("the headless provider origin rule is not the exact Dokobit origin")
	}
	if rule.AllowRedirectGET {
		t.Error("the headless Dokobit route rule permits redirects")
	}
	if len(rule.Routes) != len(wantRoutes) {
		t.Fatalf("the headless binding declared %d provider route(s), want %d", len(rule.Routes), len(wantRoutes))
	}
	for _, r := range rule.Routes {
		if want, ok := wantRoutes[r.Key]; !ok || r != want {
			t.Error("a declared headless provider route does not match the measured templated route")
		}
	}

	ctx := context.Background()
	start, err := b.Prepare(ctx, f, offer)
	requireNoError(t, "Prepare", err)
	if start.SessionToken != testSessionToken {
		t.Error("Prepare did not carry the minted session token into the start")
	}
	if start.Redirect != "" || start.State != "" {
		t.Error("a headless start must carry no redirect or browser state")
	}
	if *checks != 1 {
		t.Errorf("the portal config check ran %d times, want once", *checks)
	}
	if got := f.keys(); len(got) != 2 || got[0] != testConfigKey || got[1] != testMintKey {
		t.Error("Prepare did not validate config before minting on the declared routes")
	}
	if f.calls[1].in != nil {
		t.Error("the mint request carries a body")
	}

	host := newHeadlessHost(testSessionToken)
	rt := newHeadlessRuntime(testNow, host)
	proof, err := b.Provider.Run(ctx, rt, offer, start)
	requireNoError(t, "Run", err)
	if proof.Kind != authn.ReturnToken || proof.ReturnToken != testReturnToken || proof.State != "" {
		t.Error("Run did not return exactly one opaque return token proof")
	}
	if err := authn.ValidateProof(proof); err != nil {
		t.Errorf("the proof does not validate: %T", err)
	}
	if !rt.At.Equal(testNow.Add(3 * headlessPollEvery)) {
		t.Error("the attempt did not wait one poll interval before each of three status polls")
	}
	if len(rt.Prompts) != 1 {
		t.Fatalf("the attempt showed %d prompt(s), want one comparison prompt", len(rt.Prompts))
	}
	p := rt.Prompts[0]
	if p.Surface != authn.SurfaceCompare || p.ControlCode != "1234" {
		t.Error("the attempt did not publish the four-digit control code on the compare surface")
	}
	if p.DeviceLink != "" || p.PNGDataURI != "" || !p.FrameUntil.IsZero() || p.Verifying {
		t.Error("the comparison prompt carries a payload or expiry from another surface")
	}

	reqs := rt.Requests
	wantKeys := []string{
		headlessConfigRoute, headlessStartRoute, headlessStatusRoute,
		headlessStatusRoute, headlessStatusRoute,
	}
	if len(reqs) != len(wantKeys) {
		t.Fatalf("the attempt sent %d provider request(s), want %d", len(reqs), len(wantKeys))
	}
	for i, key := range wantKeys {
		if reqs[i].Route != key {
			t.Errorf("provider request %d did not use the declared route key", i)
		}
		if reqs[i].URL != headlessOrigin {
			t.Errorf("provider request %d did not name the exact Dokobit origin", i)
		}
		if !reflect.DeepEqual(reqs[i].PathArgs, map[string]string{"token": testSessionToken}) {
			t.Errorf("provider request %d did not pass the minted token as its one path argument", i)
		}
		if reqs[i].Follow {
			t.Errorf("provider request %d asked to follow redirects", i)
		}
		if got := reqs[i].Header["X-Requested-With"]; got != "XMLHttpRequest" {
			t.Errorf("provider request %d did not send the measured X-Requested-With header", i)
		}
	}
	if len(reqs[0].Query) != 2 || reqs[0].Query.Get("locale") != "et" || reqs[0].Query.Get("version") != "2" {
		t.Error("the form config request does not carry the exact locale and version query")
	}
	if len(reqs[0].Body) != 0 || reqs[0].Header["Content-Type"] != "" {
		t.Error("the form config request carries a body or a content type")
	}
	if got := reqs[1].Header["Content-Type"]; got != "application/x-www-form-urlencoded" {
		t.Error("the start request does not carry the form content type")
	}
	if got := string(reqs[1].Body); got != "codeSmartid="+testHeadlessCode+"&countrySmartid=ee" {
		t.Error("the start request does not carry the exact form-urlencoded personal code and country")
	}
	for i := 2; i < len(reqs); i++ {
		if len(reqs[i].Query) != 0 || len(reqs[i].Body) != 0 {
			t.Errorf("status request %d carries a query or a body", i)
		}
	}

	requireNoError(t, "Finalize", b.Finalize(ctx, f, proof))
	if f.count(testFinishKey) != 1 {
		t.Fatalf("finish calls = %d, want exactly one", f.count(testFinishKey))
	}
	if f.count(testConfigKey) != 1 || f.count(testMintKey) != 1 {
		t.Error("the full flow did not use the config and mint routes exactly once each")
	}
	body := lastFinishInput(t, f, testFinishKey)
	if len(body) != 2 {
		t.Error("the finish body does not have exactly the token field and the locale")
	}
	if body[testReturnField] != testReturnToken {
		t.Error("the finish body does not carry the secret token in the declared field")
	}
	if body["locale"] != testLocale {
		t.Error("the finish body does not carry the configured locale")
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

	// Missing personal code and invalid config are refused before any request.
	badRT := newHeadlessRuntime(testNow, newHeadlessHost(testSessionToken))
	badRT.Input = authn.Input{IDCode: "", Phone: testPhone}
	if _, err := b.Provider.Run(ctx, badRT, offer, start); !errors.Is(err, errHeadlessNoInput) {
		t.Error("a headless run without a saved personal code was not refused")
	}
	if len(badRT.Requests) != 0 {
		t.Error("a headless run without a saved personal code touched the Dokobit host")
	}

	badConfig := Headless(testHeadlessBindingKey, Portal{Mint: testMintKey, Finish: testFinishKey})
	if err := authn.ValidateBinding(badConfig, testPortalOrigin); err == nil {
		t.Error("ValidateBinding accepted an incomplete headless portal configuration")
	}
	if len(badConfig.Provider.Offers()) != 0 {
		t.Error("an incomplete headless portal configuration advertised an offer")
	}
}

// TestHeadlessControlCodeLeadingZero checks that a four-digit control code
// with a leading zero is published verbatim, and that missing or malformed
// control codes stop the attempt before any status poll or finish request.
func TestHeadlessControlCodeLeadingZero(t *testing.T) {
	ctx := context.Background()

	f, b, offer, _ := headlessSetup(t)
	start, err := b.Prepare(ctx, f, offer)
	requireNoError(t, "Prepare", err)
	host := newHeadlessHost(testSessionToken)
	host.startAnswer = `{"status":"ok","control_code":"0439"}`
	rt := newHeadlessRuntime(testNow, host)
	proof, err := b.Provider.Run(ctx, rt, offer, start)
	requireNoError(t, "Run with leading-zero code", err)
	if proof.Kind != authn.ReturnToken || proof.ReturnToken != testReturnToken {
		t.Error("the leading-zero attempt did not end on the return token proof")
	}
	if len(rt.Prompts) != 1 {
		t.Fatalf("the leading-zero attempt showed %d prompt(s), want one", len(rt.Prompts))
	}
	if rt.Prompts[0].Surface != authn.SurfaceCompare || rt.Prompts[0].ControlCode != "0439" {
		t.Error("the leading zero of the control code was not preserved on the compare surface")
	}

	malformed := []struct {
		label  string
		answer string
		want   error
	}{
		{"missing", `{"status":"ok"}`, errHeadlessControlCode},
		{"three digits", `{"status":"ok","control_code":"439"}`, errHeadlessControlCode},
		{"five digits", `{"status":"ok","control_code":"04390"}`, errHeadlessControlCode},
		{"not digits", `{"status":"ok","control_code":"04a9"}`, errHeadlessControlCode},
		{"number", `{"status":"ok","control_code":439}`, errHeadlessBadAnswer},
		{"error status", `{"status":"error","control_code":"0439"}`, errHeadlessBadAnswer},
	}
	for _, tc := range malformed {
		t.Run(tc.label, func(t *testing.T) {
			f2, b2, offer2, _ := headlessSetup(t)
			start2, perr := b2.Prepare(ctx, f2, offer2)
			requireNoError(t, "Prepare", perr)
			host2 := newHeadlessHost(testSessionToken)
			host2.startAnswer = tc.answer
			rt2 := newHeadlessRuntime(testNow, host2)
			badProof, rerr := b2.Provider.Run(ctx, rt2, offer2, start2)
			if !errors.Is(rerr, tc.want) {
				t.Errorf("a malformed start answer returned %v, want %v", rerr, tc.want)
			}
			requireHeadlessQuietError(t, "malformed start answer", rerr)
			if badProof != (authn.Proof{}) {
				t.Error("a malformed start answer produced a proof")
			}
			if len(rt2.Prompts) != 0 {
				t.Error("a malformed start answer published a comparison prompt")
			}
			if len(rt2.Requests) != 2 || requestCount(rt2.Requests, headlessStartRoute) != 1 ||
				requestCount(rt2.Requests, headlessStatusRoute) != 0 {
				t.Error("a malformed start answer did not stop after config and one start")
			}
			if f2.count(testFinishKey) != 0 {
				t.Error("a malformed start answer made a finish request")
			}
		})
	}
}

// TestHeadlessRefusal checks that Dokobit's error status, unknown statuses,
// missing or non-opaque secrets and the attempt timeout all map to fixed
// local failures without any finish request or retry.
func TestHeadlessRefusal(t *testing.T) {
	ctx := context.Background()

	t.Run("error status", func(t *testing.T) {
		f, b, offer, _ := headlessSetup(t)
		start, err := b.Prepare(ctx, f, offer)
		requireNoError(t, "Prepare", err)
		host := newHeadlessHost(testSessionToken)
		host.statusAnswers = []string{`{"status":"error","message":"` + testHeadlessMessage + `"}`}
		rt := newHeadlessRuntime(testNow, host)
		proof, err := b.Provider.Run(ctx, rt, offer, start)
		if !errors.Is(err, errHeadlessRejected) {
			t.Fatalf("an error status returned %v, want %v", err, errHeadlessRejected)
		}
		requireHeadlessQuietError(t, "error status", err)
		if proof != (authn.Proof{}) {
			t.Error("an error status produced a proof")
		}
		if len(rt.Prompts) != 1 {
			t.Error("an error status did not leave the one control code already shown")
		}
		if requestCount(rt.Requests, headlessStartRoute) != 1 {
			t.Error("an error status sent more than one start")
		}
		if requestCount(rt.Requests, headlessStatusRoute) != 1 {
			t.Error("an error status did not stop on the first terminal status answer")
		}
		if f.count(testFinishKey) != 0 {
			t.Error("an error status made a finish request")
		}
	})

	t.Run("timeout", func(t *testing.T) {
		f, b, offer, _ := headlessSetup(t)
		start, err := b.Prepare(ctx, f, offer)
		requireNoError(t, "Prepare", err)
		base := newHeadlessRuntime(testNow, newHeadlessHost(testSessionToken))
		rt := &headlessTimeoutRuntime{Runtime: base}
		proof, err := b.Provider.Run(ctx, rt, offer, start)
		if !errors.Is(err, errHeadlessExpired) {
			t.Fatalf("an attempt timeout returned %v, want %v", err, errHeadlessExpired)
		}
		requireHeadlessQuietError(t, "attempt timeout", err)
		if err.Error() != errHeadlessExpired.Error() {
			t.Error("the timeout was not mapped to its fixed message")
		}
		if proof != (authn.Proof{}) {
			t.Error("an attempt timeout produced a proof")
		}
		if requestCount(base.Requests, headlessStartRoute) != 1 {
			t.Error("an attempt timeout sent more than one start")
		}
		if f.count(testFinishKey) != 0 {
			t.Error("an attempt timeout made a finish request")
		}
	})

	other := []struct {
		label  string
		answer string
		want   error
	}{
		{"unknown status", `{"status":"mystery"}`, errHeadlessBadAnswer},
		{"missing secret", `{"status":"ok"}`, errHeadlessNoSecret},
		{"malformed secret", `{"status":"ok","secretToken":"has space"}`, errHeadlessNoSecret},
		{"session token as secret", `{"status":"ok","secretToken":"` + testSessionToken + `"}`, errHeadlessNoSecret},
	}
	for _, tc := range other {
		t.Run(tc.label, func(t *testing.T) {
			f, b, offer, _ := headlessSetup(t)
			start, err := b.Prepare(ctx, f, offer)
			requireNoError(t, "Prepare", err)
			host := newHeadlessHost(testSessionToken)
			host.statusAnswers = []string{tc.answer}
			rt := newHeadlessRuntime(testNow, host)
			proof, rerr := b.Provider.Run(ctx, rt, offer, start)
			if !errors.Is(rerr, tc.want) {
				t.Errorf("the status answer returned %v, want %v", rerr, tc.want)
			}
			requireHeadlessQuietError(t, tc.label, rerr)
			if proof != (authn.Proof{}) {
				t.Error("a refused status answer produced a proof")
			}
			if f.count(testFinishKey) != 0 {
				t.Error("a refused status answer made a finish request")
			}
			if len(rt.Requests) != 3 || requestCount(rt.Requests, headlessStatusRoute) != 1 {
				t.Error("a refused status answer did not stop after config, one start and one status poll")
			}
		})
	}
}

// TestHeadlessConfigShape checks that a missing config div, a config without
// the smartid method, and a config naming a foreign action or status path are
// refused before any start, status poll or finish request.
func TestHeadlessConfigShape(t *testing.T) {
	ctx := context.Background()
	base := newHeadlessHost(testSessionToken)

	cases := []struct {
		label string
		edit  func(*headlessHost)
		want  error
	}{
		{"missing config div", func(h *headlessHost) {
			h.configHTML = `<html><body><div id="other" data-smart-id-form="{}"></div></body></html>`
		}, errHeadlessConfigDiv},
		{"no smartid method", func(h *headlessHost) {
			h.methods = []string{"mobile", "smartcard"}
		}, errHeadlessConfigShape},
		{"foreign action path", func(h *headlessHost) {
			h.action = "/api/authentication/" + testSessionToken + "/mobile"
		}, errHeadlessConfigShape},
		{"absolute action URL", func(h *headlessHost) {
			h.action = "https://id.dokobit.com/api/authentication/" + testSessionToken + "/smartid"
		}, errHeadlessConfigShape},
		{"action for another token", func(h *headlessHost) {
			h.action = "/api/authentication/" + testSessionTokenB + "/smartid"
		}, errHeadlessConfigShape},
		{"foreign status path", func(h *headlessHost) {
			h.statusURL = "/api/authentication/" + testSessionToken + "/mobile/status"
		}, errHeadlessConfigShape},
		{"status path for another token", func(h *headlessHost) {
			h.statusURL = "/api/authentication/" + testSessionTokenB + "/smartid/status"
		}, errHeadlessConfigShape},
		{"missing attributes", func(h *headlessHost) {
			h.configHTML = `<div id="dokobit-identity-config"></div>`
		}, errHeadlessConfigShape},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			f, b, offer, _ := headlessSetup(t)
			start, err := b.Prepare(ctx, f, offer)
			requireNoError(t, "Prepare", err)
			host := newHeadlessHost(testSessionToken)
			tc.edit(host)
			if host.methods == nil {
				host.methods = append([]string(nil), base.methods...)
			}
			rt := newHeadlessRuntime(testNow, host)
			proof, rerr := b.Provider.Run(ctx, rt, offer, start)
			if !errors.Is(rerr, tc.want) {
				t.Errorf("the malformed config returned %v, want %v", rerr, tc.want)
			}
			requireHeadlessQuietError(t, tc.label, rerr)
			if proof != (authn.Proof{}) {
				t.Error("a malformed config produced a proof")
			}
			if len(rt.Prompts) != 0 {
				t.Error("a malformed config published a prompt")
			}
			if len(rt.Requests) != 1 || rt.Requests[0].Route != headlessConfigRoute {
				t.Errorf("a malformed config sent %d request(s), want only the form config request", len(rt.Requests))
			}
			if f.count(testFinishKey) != 0 {
				t.Error("a malformed config made a finish request")
			}
		})
	}
}

// TestHeadlessOneStart checks that one attempt sends exactly one start
// request: the push is never retried while status polls repeat.
func TestHeadlessOneStart(t *testing.T) {
	ctx := context.Background()
	f, b, offer, _ := headlessSetup(t)
	start, err := b.Prepare(ctx, f, offer)
	requireNoError(t, "Prepare", err)
	host := newHeadlessHost(testSessionToken)
	host.statusAnswers = []string{
		`{"status":"waiting"}`,
		`{"status":"waiting"}`,
		`{"status":"waiting"}`,
		`{"status":"ok","secretToken":"` + testReturnToken + `"}`,
	}
	rt := newHeadlessRuntime(testNow, host)
	proof, err := b.Provider.Run(ctx, rt, offer, start)
	requireNoError(t, "Run", err)
	if proof.Kind != authn.ReturnToken || proof.ReturnToken != testReturnToken {
		t.Error("the attempt did not end on the return token proof")
	}
	if got := requestCount(rt.Requests, headlessStartRoute); got != 1 {
		t.Errorf("the attempt sent %d start request(s), want exactly one", got)
	}
	if got := requestCount(rt.Requests, headlessStatusRoute); got != 4 {
		t.Errorf("the attempt sent %d status polls, want one per wait until approval", got)
	}
	var starts []authn.Request
	for _, q := range rt.Requests {
		if q.Route == headlessStartRoute {
			starts = append(starts, q)
		}
	}
	if len(starts) != 1 {
		t.Fatalf("recorded %d start requests, want one", len(starts))
	}
	if !reflect.DeepEqual(starts[0].PathArgs, map[string]string{"token": testSessionToken}) {
		t.Error("the one start does not carry the minted token")
	}
	if strings.Contains(string(starts[0].Body), testPhone) {
		t.Error("the start form carries a phone number")
	}
	if got := string(starts[0].Body); got != "codeSmartid="+testHeadlessCode+"&countrySmartid=ee" {
		t.Error("the one start form does not carry only the personal code and country")
	}
}

// captureLogOutput runs fn while capturing process stdout and stderr together
// with the standard log and slog default outputs. It returns everything that
// was written, so a test can assert no secret reaches any log sink.
func captureLogOutput(t *testing.T, fn func()) string {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "captured-log-output")
	if err != nil {
		t.Fatal("could not create the captured output file")
	}
	name := file.Name()
	oldOut, oldErr := os.Stdout, os.Stderr
	oldLogOut := log.Writer()
	oldSlog := slog.Default()
	restored := false
	restore := func() {
		if restored {
			return
		}
		os.Stdout, os.Stderr = oldOut, oldErr
		log.SetOutput(oldLogOut)
		slog.SetDefault(oldSlog)
		restored = true
	}
	os.Stdout, os.Stderr = file, file
	log.SetOutput(file)
	slog.SetDefault(slog.New(slog.NewTextHandler(file, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer restore()
	fn()
	restore()
	if err := file.Sync(); err != nil {
		t.Fatal("could not flush the captured output file")
	}
	if err := file.Close(); err != nil {
		t.Fatal("could not close the captured output file")
	}
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal("could not read the captured output file")
	}
	return string(data)
}

// TestHeadlessNoSecretsLogged checks that no token, session, control code,
// personal code, phone number or portal text reaches captured log output
// during the provider's synthetic login flows and that every returned failure
// is a fixed message with no secret material. The end-to-end core login audit
// rows for success and failure are checked by the core test.
func TestHeadlessNoSecretsLogged(t *testing.T) {
	ctx := context.Background()

	// The full success flow: every request, prompt and finish body is checked
	// so no secret reaches an unauthorised place.
	f, b, offer, _ := headlessSetup(t)
	host := newHeadlessHost(testSessionToken)
	rt := newHeadlessRuntime(testNow, host)
	var (
		start                         authn.Start
		proof                         authn.Proof
		errPrepare, errRun, errFinish error
	)
	successLogs := captureLogOutput(t, func() {
		start, errPrepare = b.Prepare(ctx, f, offer)
		if errPrepare == nil {
			proof, errRun = b.Provider.Run(ctx, rt, offer, start)
			if errRun == nil {
				errFinish = b.Finalize(ctx, f, proof)
			}
		}
	})
	requireNoError(t, "Prepare", errPrepare)
	requireNoError(t, "Run", errRun)
	requireNoError(t, "Finalize", errFinish)

	for i, q := range rt.Requests {
		if q.URL != headlessOrigin {
			t.Errorf("provider request %d carries something besides the exact Dokobit origin in its URL", i)
		}
		if len(q.PathArgs) != 1 || q.PathArgs["token"] != testSessionToken {
			t.Errorf("provider request %d carries an unexpected path argument", i)
		}
		if len(q.Query) > 0 && (q.Query.Get("locale") != "et" || q.Query.Get("version") != "2") {
			t.Errorf("provider request %d carries an unexpected query", i)
		}
		for name, value := range q.Header {
			for _, marker := range []string{testSessionToken, testReturnToken, testHeadlessCode, testPhone} {
				if strings.Contains(value, marker) {
					t.Errorf("provider request %d header %s carries secret material", i, name)
				}
			}
		}
		body := string(q.Body)
		for _, marker := range []string{testSessionToken, testReturnToken, testPhone, testHeadlessMessage} {
			if strings.Contains(body, marker) {
				t.Errorf("provider request %d body carries secret material", i)
			}
		}
	}
	for i, p := range rt.Prompts {
		for _, marker := range []string{testSessionToken, testReturnToken, testHeadlessCode, testPhone} {
			if strings.Contains(p.DeviceLink, marker) || strings.Contains(p.PNGDataURI, marker) ||
				strings.Contains(p.ControlCode, marker) {
				t.Errorf("prompt %d carries secret material", i)
			}
		}
	}
	for _, c := range f.calls {
		if c.key == testMintKey && c.in != nil {
			t.Error("the mint request carries a body")
		}
		if c.key == testFinishKey {
			body, ok := c.in.(map[string]string)
			if !ok {
				t.Fatal("the finish request body is not the declared map")
			}
			for gotKey, value := range body {
				if gotKey != testReturnField && gotKey != "locale" {
					t.Error("the finish body carries an undeclared field")
				}
				for _, marker := range []string{testSessionToken, testHeadlessCode, testPhone, testHeadlessMessage} {
					if strings.Contains(value, marker) {
						t.Error("the finish body carries secret material beyond the return token")
					}
				}
			}
		}
	}

	// Every failure path returns a fixed local message and writes nothing to
	// any captured log sink: no portal text, token, session, control code,
	// personal code or phone number is ever attached or printed.
	type failureCase struct {
		label string
		b     authn.Binding
		f     *fakePortalIO
		offer authn.Offer
		start authn.Start
		rt    authn.Runtime
	}
	buildFailure := func(label string, edit func(*headlessHost)) failureCase {
		f2, b2, offer2, _ := headlessSetup(t)
		start2, perr := b2.Prepare(ctx, f2, offer2)
		requireNoError(t, "Prepare "+label, perr)
		host2 := newHeadlessHost(testSessionToken)
		edit(host2)
		return failureCase{label: label, b: b2, f: f2, offer: offer2, start: start2, rt: newHeadlessRuntime(testNow, host2)}
	}
	failures := []failureCase{
		buildFailure("malformed config", func(h *headlessHost) {
			h.configHTML = `<div id="other"></div>`
		}),
		buildFailure("start malformed", func(h *headlessHost) {
			h.startAnswer = `{"status":"ok","control_code":"` + testSessionToken + `"}`
		}),
		buildFailure("status error", func(h *headlessHost) {
			h.statusAnswers = []string{`{"status":"error","message":"` + testHeadlessMessage + `"}`, `{"status":"error"}`}
		}),
	}
	failureErrors := make([]error, len(failures))
	failureProofs := make([]authn.Proof, len(failures))
	failureLogs := captureLogOutput(t, func() {
		for i, tc := range failures {
			failureProofs[i], failureErrors[i] = tc.b.Provider.Run(ctx, tc.rt, tc.offer, tc.start)
		}
	})
	for i, tc := range failures {
		rerr := failureErrors[i]
		requireHeadlessQuietError(t, tc.label, rerr)
		if !headlessFixedMessage(rerr.Error()) {
			t.Errorf("%s: the failure is not one of the fixed local messages", tc.label)
		}
		if failureProofs[i] != (authn.Proof{}) {
			t.Errorf("%s: a failed attempt produced a proof", tc.label)
		}
		if tc.f.count(testFinishKey) != 0 {
			t.Errorf("%s: a failed attempt made a finish request", tc.label)
		}
	}

	secretMarkers := map[string]string{
		"session token":  testSessionToken,
		"secret token":   testReturnToken,
		"personal code":  testHeadlessCode,
		"phone number":   testPhone,
		"challenge":      testChallenge,
		"portal message": testHeadlessMessage,
	}
	for label, output := range map[string]string{
		"the successful login flow": successLogs,
		"the failing login flows":   failureLogs,
	} {
		for name, marker := range secretMarkers {
			if strings.Contains(output, marker) {
				t.Errorf("captured log output during %s carried the %s marker", label, name)
			}
		}
	}

}

// TestHeadlessClassicMethodRequired checks the capability intersection: the
// portal configuration must declare classic Smart-ID before the headless
// binding advertises or accepts a stored push. A Mobile-ID-only or empty
// method list enables nothing.
func TestHeadlessClassicMethodRequired(t *testing.T) {
	ctx := context.Background()
	makeBinding := func(t *testing.T, methods []authn.Method) (authn.Binding, *fakePortalIO) {
		t.Helper()
		f := newTestPortalIO(t, testMintKey, testSessionToken)
		cfg := Portal{
			Mint:        testMintKey,
			Finish:      testFinishKey,
			ReturnField: testReturnField,
			Locale:      testLocale,
			Methods:     methods,
			Check:       checkFunc(f, testConfigKey, nil),
		}
		b := Headless(testHeadlessBindingKey, cfg)
		requireBinding(t, b, "Headless")
		return b, f
	}
	classicOffer := authn.Offer{
		Binding:    testHeadlessBindingKey,
		Provider:   "dokobit",
		Method:     authn.MethodSmartIDCode,
		Input:      authn.InputPersonalCode,
		Surface:    authn.SurfaceCompare,
		StoredPush: true,
	}

	for _, tc := range []struct {
		label   string
		methods []authn.Method
	}{
		{"mobile only", []authn.Method{authn.MethodMobileID}},
		{"no methods", nil},
		{"classic absent", []authn.Method{authn.MethodSmartIDQR, authn.MethodMobileID, authn.MethodIDCard}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			b, f := makeBinding(t, tc.methods)
			if offers := b.Provider.Offers(); len(offers) != 0 {
				t.Errorf("%s: the headless binding offered %d method(s), want none", tc.label, len(offers))
			}
			if err := authn.ValidateBinding(b, testPortalOrigin); err == nil {
				t.Errorf("%s: ValidateBinding accepted the binding without classic Smart-ID", tc.label)
			}
			_, err := b.Prepare(ctx, f, classicOffer)
			requireHeadlessQuietError(t, tc.label+" Prepare", err)
			if len(f.calls) != 0 {
				t.Errorf("%s: Prepare touched the portal without an offered method", tc.label)
			}
		})
	}

	t.Run("classic present", func(t *testing.T) {
		b, f := makeBinding(t, []authn.Method{authn.MethodMobileID, authn.MethodSmartIDCode})
		offers := b.Provider.Offers()
		if len(offers) != 1 || !reflect.DeepEqual(offers[0], classicOffer) {
			t.Error("a configuration declaring classic Smart-ID among others did not offer exactly the classic stored push")
		}
		if err := authn.ValidateBinding(b, testPortalOrigin); err != nil {
			t.Errorf("ValidateBinding(classic configuration) = %v, want nil", err)
		}
		if _, err := b.Prepare(ctx, f, classicOffer); err != nil {
			t.Fatalf("Prepare(classic configuration) returned an error: %T", err)
		}
	})
}

// TestHeadlessConfigHTMLParsing checks that the form config parser reads the
// real HTML element with id dokobit-identity-config: comments and script text
// are ignored, and unrelated Unicode content before the element never shifts
// byte offsets or panics.
func TestHeadlessConfigHTMLParsing(t *testing.T) {
	ctx := context.Background()
	token := testSessionToken
	validHTML := syntheticConfigHTML(token,
		[]string{"mobile", "smartid", "smartcard"},
		"/api/authentication/"+token+"/smartid",
		"/api/authentication/"+token+"/smartid/status")
	foreignHTML := syntheticConfigHTML(token,
		[]string{"mobile", "smartid", "smartcard"},
		"/api/authentication/"+token+"/mobile",
		"/api/authentication/"+token+"/mobile/status")

	run := func(t *testing.T, body string) (authn.Proof, error, *authntest.Runtime) {
		t.Helper()
		f, b, offer, _ := headlessSetup(t)
		start, err := b.Prepare(ctx, f, offer)
		requireNoError(t, "Prepare", err)
		host := newHeadlessHost(token)
		host.configHTML = body
		rt := newHeadlessRuntime(testNow, host)
		proof, rerr := b.Provider.Run(ctx, rt, offer, start)
		return proof, rerr, rt
	}

	t.Run("unicode before the config div", func(t *testing.T) {
		body := `<p>Привет — İstanbul ẞ 😀</p>` + validHTML
		var proof authn.Proof
		var err error
		var rt *authntest.Runtime
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Error("the form config parser panicked on unrelated Unicode content")
				}
			}()
			proof, err, rt = run(t, body)
		}()
		requireNoError(t, "Run with Unicode content", err)
		if proof.Kind != authn.ReturnToken || proof.ReturnToken != testReturnToken {
			t.Error("the Unicode content prevented the valid config div from being read")
		}
		if rt != nil && len(rt.Requests) != 5 {
			t.Errorf("the Unicode attempt sent %d request(s), want the full five", len(rt.Requests))
		}
	})

	t.Run("commented out config is ignored", func(t *testing.T) {
		body := `<!-- ` + validHTML + ` --><p>no live config</p>`
		proof, err, rt := run(t, body)
		if !errors.Is(err, errHeadlessConfigDiv) {
			t.Fatalf("a commented-out config div returned %v, want %v", err, errHeadlessConfigDiv)
		}
		requireHeadlessQuietError(t, "commented-out config", err)
		if proof != (authn.Proof{}) {
			t.Error("a commented-out config div produced a proof")
		}
		if len(rt.Requests) != 1 || rt.Requests[0].Route != headlessConfigRoute {
			t.Error("a commented-out config div triggered a start or status request")
		}
	})

	t.Run("comment decoy before live config", func(t *testing.T) {
		body := `<!-- ` + foreignHTML + ` -->` + validHTML
		proof, err, rt := run(t, body)
		requireNoError(t, "Run with comment decoy", err)
		if proof.Kind != authn.ReturnToken || proof.ReturnToken != testReturnToken {
			t.Error("the commented-out config decoy prevented the live config from being used")
		}
		if len(rt.Requests) != 5 {
			t.Errorf("the comment-decoy attempt sent %d request(s), want the full five", len(rt.Requests))
		}
	})

	t.Run("script text is ignored", func(t *testing.T) {
		body := `<script>var decoy = "` + validHTML + `";</script><p>no live config</p>`
		proof, err, rt := run(t, body)
		if !errors.Is(err, errHeadlessConfigDiv) {
			t.Fatalf("a config div in script text returned %v, want %v", err, errHeadlessConfigDiv)
		}
		requireHeadlessQuietError(t, "script config", err)
		if proof != (authn.Proof{}) {
			t.Error("a config div in script text produced a proof")
		}
		if len(rt.Requests) != 1 || rt.Requests[0].Route != headlessConfigRoute {
			t.Error("a config div in script text triggered a start or status request")
		}
	})

	t.Run("script decoy before live config", func(t *testing.T) {
		body := `<script>var decoy = "` + foreignHTML + `";</script>` + validHTML
		proof, err, rt := run(t, body)
		requireNoError(t, "Run with script decoy", err)
		if proof.Kind != authn.ReturnToken || proof.ReturnToken != testReturnToken {
			t.Error("the config decoy in script text prevented the live config from being used")
		}
		if len(rt.Requests) != 5 {
			t.Errorf("the script-decoy attempt sent %d request(s), want the full five", len(rt.Requests))
		}
	})
}
