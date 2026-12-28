package dokobit

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html"
	"reflect"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/authn/authntest"
)

const (
	testCardFinishKey = "dokobit-card-finish"
	testCardNonce     = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="
	testCardSecret    = "SYNTHETIC-CARD-SECRET-000000000000000000000000000000000000000000"
)

func syntheticCardToken(t *testing.T) authn.WebEIDToken {
	t.Helper()
	return authn.WebEIDToken{
		UnverifiedCertificate: base64.StdEncoding.EncodeToString([]byte("SYNTHETIC-CARD-CERT")),
		Algorithm:             "ES384",
		Signature:             base64.StdEncoding.EncodeToString(make([]byte, 96)),
		Format:                "web-eid:1.0",
		AppVersion:            "synthetic-web-eid-1",
	}
}

func syntheticCardConfigHTML(token string, methods []string, challengeURL, loginURL string) string {
	objs := make([]map[string]any, 0, len(methods))
	for _, m := range methods {
		objs = append(objs, map[string]any{"id": m})
	}
	methodsJSON, _ := json.Marshal(objs)
	webEID, _ := json.Marshal(map[string]string{
		"loginUrl":       loginURL,
		"challengeUrl":   challengeURL,
		"mobileLoginUrl": "/api/authentication/" + token + "/mobile/login",
	})
	return `<div id="dokobit-identity-config"` +
		` data-supported-methods="` + html.EscapeString(string(methodsJSON)) + `"` +
		` data-web-e-id-config="` + html.EscapeString(string(webEID)) + `"></div>`
}

// cardHost is a synthetic Dokobit host for the Web eID card exchange.
type cardHost struct {
	token        string
	methods      []string
	challengeURL string
	loginURL     string
	configHTML   string
	configStatus int

	challengeAnswer string
	challengeStatus int
	loginAnswer     string
	loginStatus     int

	finishAnswer string
	finishStatus int
	finishErr    error
	finishCalls  int
	finishKey    string
	finishIn     any
	finishDecode bool
}

func newCardHost(token string) *cardHost {
	return &cardHost{
		token:           token,
		methods:         []string{"mobile", "smartid", "smartcard"},
		challengeURL:    "/api/authentication/" + token + "/web-eid/challenge",
		loginURL:        "/api/authentication/" + token + "/web-eid/login",
		configStatus:    200,
		challengeAnswer: `{"status":"ok","nonce":"` + testCardNonce + `"}`,
		challengeStatus: 200,
		loginAnswer:     `{"status":"ok","secretToken":"` + testCardSecret + `"}`,
		loginStatus:     200,
		finishAnswer:    `{"expiration":"SYNTHETIC","subject":"SYNTHETIC","userClaim":"SYNTHETIC"}`,
		finishStatus:    200,
	}
}

func (h *cardHost) request(q authn.Request) (authn.Reply, error) {
	switch q.Route {
	case headlessConfigRoute:
		body := h.configHTML
		if body == "" {
			body = syntheticCardConfigHTML(h.token, h.methods, h.challengeURL, h.loginURL)
		}
		return authn.Reply{Status: h.configStatus, Body: []byte(body)}, nil
	case headlessCardChallengeRoute:
		return authn.Reply{Status: h.challengeStatus, Body: []byte(h.challengeAnswer)}, nil
	case headlessCardLoginRoute:
		return authn.Reply{Status: h.loginStatus, Body: []byte(h.loginAnswer)}, nil
	default:
		return authn.Reply{}, errors.New("test: unexpected provider route key")
	}
}

func (h *cardHost) json(key string, in, out any) error {
	h.finishCalls++
	h.finishKey = key
	h.finishIn = in
	if h.finishErr != nil {
		return h.finishErr
	}
	if h.finishStatus < 200 || h.finishStatus >= 300 {
		return errors.New("test: finish status")
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal([]byte(h.finishAnswer), out); err != nil {
		return err
	}
	h.finishDecode = true
	return nil
}

func newCardBinding(t *testing.T, methods []authn.Method) (*fakePortalIO, authn.Binding, authn.Offer, authn.Offer) {
	t.Helper()
	f := newTestPortalIO(t, testMintKey, testSessionToken)
	f.answer[testCardFinishKey] = `{"expiration":"SYNTHETIC","subject":"SYNTHETIC","userClaim":"SYNTHETIC"}`
	cfg := Portal{
		Mint:        testMintKey,
		Finish:      testFinishKey,
		CardFinish:  testCardFinishKey,
		Origin:      testPortalOrigin,
		ReturnField: testReturnField,
		Locale:      testLocale,
		Methods:     methods,
		Check:       checkFunc(f, testConfigKey, nil),
	}
	b := Headless(testHeadlessBindingKey, cfg)
	requireBinding(t, b, "Headless card")
	var classic, card authn.Offer
	var hasClassic, hasCard bool
	for _, o := range b.Provider.Offers() {
		switch o.Method {
		case authn.MethodSmartIDCode:
			classic, hasClassic = o, true
		case authn.MethodIDCard:
			card, hasCard = o, true
		}
	}
	if !hasClassic || !hasCard {
		t.Fatalf("headless card binding offers classic=%v card=%v, want both", hasClassic, hasCard)
	}
	return f, b, classic, card
}

func newCardRuntime(h *cardHost, onCard func(string) (authn.WebEIDToken, error)) *countingRuntime {
	base := &authntest.Runtime{At: testNow}
	base.OnRequest = h.request
	base.OnJSON = h.json
	base.OnCard = onCard
	return &countingRuntime{base: base}
}

func requireCardQuietError(t *testing.T, label string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: want an error, got nil", label)
	}
	msg := err.Error()
	for _, marker := range []string{
		testSessionToken, testSessionTokenB, testReturnToken, testReturnTokenB,
		testCardSecret, testCardNonce, testHeadlessCode, testPhone,
		testChallenge, testHeadlessMessage,
	} {
		if strings.Contains(msg, marker) {
			t.Errorf("%s: the failure echoes secret test material", label)
			return
		}
	}
}

func TestHeadlessCardLogin(t *testing.T) {
	ctx := context.Background()
	f, b, _, cardOffer := newCardBinding(t, []authn.Method{authn.MethodSmartIDCode, authn.MethodIDCard})
	if err := authn.ValidateBinding(b, testPortalOrigin); err != nil {
		t.Fatalf("ValidateBinding(headless card) = %v, want nil", err)
	}
	if want := []authn.Method{authn.MethodSmartIDCode, authn.MethodIDCard}; !reflect.DeepEqual(b.Allowed, want) {
		t.Error("the headless card binding does not allow classic Smart-ID and ID card")
	}
	if cardOffer.Binding != testHeadlessBindingKey || cardOffer.Provider != "dokobit" ||
		cardOffer.Input != authn.InputNone || cardOffer.Surface != authn.SurfaceNone ||
		cardOffer.StoredPush || !cardOffer.LocalCard || len(cardOffer.Choices) != 0 {
		t.Error("the card offer is not the input-free local ID card")
	}
	adapter, ok := b.Provider.(interface {
		LocalCardOffer() (authn.Offer, bool)
		LocalCardOrigin() string
		LocalCardRouteOrigin() string
		LocalCardRoutes() []authn.Route
	})
	if !ok {
		t.Fatal("the headless provider does not expose the local-card adapter")
	}
	adapterOffer, offered := adapter.LocalCardOffer()
	if !offered || !reflect.DeepEqual(adapterOffer, cardOffer) {
		t.Error("the local-card adapter offer differs from the provider's card offer")
	}
	if adapter.LocalCardOrigin() != testPortalOrigin {
		t.Error("the local-card proof origin is not the portal origin")
	}
	if adapter.LocalCardRouteOrigin() != headlessOrigin {
		t.Error("the local-card route origin is not the exact Dokobit origin")
	}
	wantCardRoutes := []authn.Route{
		{Key: headlessCardChallengeRoute, Method: "GET", Path: "/api/authentication/{token}/web-eid/challenge"},
		{Key: headlessCardLoginRoute, Method: "POST", Path: "/api/authentication/{token}/web-eid/login"},
	}
	if !reflect.DeepEqual(adapter.LocalCardRoutes(), wantCardRoutes) {
		t.Error("the local-card routes are not the two measured templated Web eID routes")
	}

	start, err := b.Prepare(ctx, f, cardOffer)
	requireNoError(t, "Prepare card", err)
	if start.SessionToken != testSessionToken {
		t.Error("Prepare did not carry the minted session token into the card start")
	}
	if got := f.keys(); len(got) != 2 || got[0] != testConfigKey || got[1] != testMintKey {
		t.Error("Prepare did not validate config before minting on the declared routes")
	}

	host := newCardHost(testSessionToken)
	cardToken := syntheticCardToken(t)
	var cardCalls int
	var cardNonce string
	rt := newCardRuntime(host, func(nonce string) (authn.WebEIDToken, error) {
		cardCalls++
		cardNonce = nonce
		return cardToken, nil
	})
	proof, err := b.Provider.Run(ctx, rt, cardOffer, start)
	requireNoError(t, "Run card", err)
	if proof != (authn.Proof{Kind: authn.SessionInJar}) {
		t.Error("the card attempt did not end with a session-in-jar proof")
	}
	if err := authn.ValidateProof(proof); err != nil {
		t.Errorf("the card proof does not validate: %T", err)
	}
	if cardCalls != 1 || cardNonce != testCardNonce {
		t.Fatalf("card proof calls = %d, want one for the challenge nonce", cardCalls)
	}
	if rt.waits != 0 || rt.inputs != 0 || rt.prompts != 0 || rt.jsons != 1 ||
		rt.requests != 3 || rt.cards != 1 {
		t.Fatalf("card runtime calls: waits=%d inputs=%d prompts=%d jsons=%d requests=%d cards=%d",
			rt.waits, rt.inputs, rt.prompts, rt.jsons, rt.requests, rt.cards)
	}
	reqs := rt.base.Requests
	if len(reqs) != 3 {
		t.Fatalf("card attempt sent %d provider requests, want 3", len(reqs))
	}
	wantRoutes := []string{headlessConfigRoute, headlessCardChallengeRoute, headlessCardLoginRoute}
	for i, key := range wantRoutes {
		if reqs[i].Route != key || reqs[i].URL != headlessOrigin || reqs[i].Follow {
			t.Errorf("card provider request %d is not the measured route on the exact origin", i)
		}
		if !reflect.DeepEqual(reqs[i].PathArgs, map[string]string{"token": testSessionToken}) {
			t.Errorf("card provider request %d did not pass the minted token", i)
		}
		if reqs[i].Header["X-Requested-With"] != "XMLHttpRequest" ||
			reqs[i].Header["Origin"] != testPortalOrigin {
			t.Errorf("card provider request %d did not send X-Requested-With and the portal Origin", i)
		}
	}
	if len(reqs[0].Query) != 2 || reqs[0].Query.Get("locale") != "et" || reqs[0].Query.Get("version") != "2" {
		t.Error("the card form config request does not carry locale and version")
	}
	if len(reqs[1].Query) != 1 || reqs[1].Query.Get("locale") != "et" {
		t.Error("the card challenge request does not carry exactly locale=et")
	}
	if len(reqs[2].Query) != 1 || reqs[2].Query.Get("locale") != "et" {
		t.Error("the card login request does not carry exactly locale=et")
	}
	if reqs[2].Header["Content-Type"] != "application/json" {
		t.Error("the card login request does not carry the JSON content type")
	}
	rawToken, err := json.Marshal(cardToken)
	if err != nil {
		t.Fatalf("marshalling the synthetic card token failed: %v", err)
	}
	wantBody := `{"authToken":"` + base64.StdEncoding.EncodeToString(rawToken) + `"}`
	if got := string(reqs[2].Body); got != wantBody {
		t.Error("the card login body is not the exact base64 authToken object")
	}
	if host.finishCalls != 1 || host.finishKey != testCardFinishKey || !host.finishDecode {
		t.Fatal("the card finish did not make one checked finish call")
	}
	finishIn, ok := host.finishIn.(map[string]string)
	if !ok || len(finishIn) != 2 ||
		finishIn[testReturnField] != testCardSecret || finishIn["locale"] != testLocale {
		t.Error("the card finish body is not the exact return token and locale")
	}
	before := len(f.calls)
	if err := b.Finalize(ctx, f, proof); err != nil {
		t.Fatalf("Finalize card proof returned an error: %T", err)
	}
	if len(f.calls) != before {
		t.Error("Finalize repeated the finish for a card proof that already finished")
	}
}

func TestHeadlessCardConfigRefusals(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		label string
		edit  func(*cardHost)
	}{
		{"no smartcard", func(h *cardHost) { h.methods = []string{"mobile", "smartid"} }},
		{"missing web eid attribute", func(h *cardHost) {
			h.configHTML = `<div id="dokobit-identity-config" data-supported-methods="[{&quot;id&quot;:&quot;smartcard&quot;}]"></div>`
		}},
		{"foreign challenge path", func(h *cardHost) {
			h.challengeURL = "/api/authentication/" + testSessionToken + "/web-eid/other"
		}},
		{"foreign login path", func(h *cardHost) {
			h.loginURL = "/api/authentication/" + testSessionTokenB + "/web-eid/login"
		}},
		{"absolute challenge URL", func(h *cardHost) {
			h.challengeURL = "https://id.dokobit.com/api/authentication/" + testSessionToken + "/web-eid/challenge"
		}},
		{"malformed web eid json", func(h *cardHost) {
			h.configHTML = `<div id="dokobit-identity-config" data-supported-methods="[{&quot;id&quot;:&quot;smartcard&quot;}]" data-web-e-id-config="{">&lt;/div&gt;`
		}},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			f, b, _, cardOffer := newCardBinding(t, []authn.Method{authn.MethodSmartIDCode, authn.MethodIDCard})
			start, err := b.Prepare(ctx, f, cardOffer)
			requireNoError(t, "Prepare", err)
			host := newCardHost(testSessionToken)
			tc.edit(host)
			cardCalls := 0
			rt := newCardRuntime(host, func(string) (authn.WebEIDToken, error) {
				cardCalls++
				return syntheticCardToken(t), nil
			})
			proof, rerr := b.Provider.Run(ctx, rt, cardOffer, start)
			if !errors.Is(rerr, errHeadlessConfigShape) {
				t.Errorf("config refusal returned %v, want %v", rerr, errHeadlessConfigShape)
			}
			requireCardQuietError(t, tc.label, rerr)
			if proof != (authn.Proof{}) || cardCalls != 0 || len(rt.base.Requests) != 1 {
				t.Error("a refused card config called the signer or continued past the config")
			}
			if host.finishCalls != 0 {
				t.Error("a refused card config made a finish call")
			}
		})
	}
}

func TestHeadlessCardChallengeRefusals(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		label string
		edit  func(*cardHost)
		want  error
	}{
		{"status error", func(h *cardHost) {
			h.challengeAnswer = `{"status":"error","message":"` + testHeadlessMessage + `"}`
		}, errHeadlessRejected},
		{"201 answer", func(h *cardHost) { h.challengeStatus = 201 }, errHeadlessBadAnswer},
		{"500 answer", func(h *cardHost) { h.challengeStatus = 500 }, errHeadlessBadAnswer},
		{"malformed json", func(h *cardHost) { h.challengeAnswer = `{"status":` }, errHeadlessBadAnswer},
		{"unknown status", func(h *cardHost) { h.challengeAnswer = `{"status":"waiting"}` }, errHeadlessBadAnswer},
		{"missing nonce", func(h *cardHost) { h.challengeAnswer = `{"status":"ok"}` }, errHeadlessCardNonce},
		{"short nonce", func(h *cardHost) { h.challengeAnswer = `{"status":"ok","nonce":"short"}` }, errHeadlessCardNonce},
		{"long nonce", func(h *cardHost) {
			h.challengeAnswer = `{"status":"ok","nonce":"` + strings.Repeat("N", 129) + `"}`
		}, errHeadlessCardNonce},
		{"space nonce", func(h *cardHost) {
			h.challengeAnswer = `{"status":"ok","nonce":"` + strings.Repeat("N", 44) + ` "}`
		}, errHeadlessCardNonce},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			f, b, _, cardOffer := newCardBinding(t, []authn.Method{authn.MethodSmartIDCode, authn.MethodIDCard})
			start, err := b.Prepare(ctx, f, cardOffer)
			requireNoError(t, "Prepare", err)
			host := newCardHost(testSessionToken)
			tc.edit(host)
			cardCalls := 0
			rt := newCardRuntime(host, func(string) (authn.WebEIDToken, error) {
				cardCalls++
				return syntheticCardToken(t), nil
			})
			proof, rerr := b.Provider.Run(ctx, rt, cardOffer, start)
			if !errors.Is(rerr, tc.want) {
				t.Errorf("challenge refusal returned %v, want %v", rerr, tc.want)
			}
			requireCardQuietError(t, tc.label, rerr)
			if proof != (authn.Proof{}) || cardCalls != 0 {
				t.Error("a bad challenge called the signer or produced a proof")
			}
			if len(rt.base.Requests) != 2 {
				t.Errorf("a bad challenge sent %d Dokobit requests, want config and challenge only", len(rt.base.Requests))
			}
			if host.finishCalls != 0 {
				t.Error("a bad challenge made a finish call")
			}
		})
	}
}

func TestHeadlessCardLoginRefusals(t *testing.T) {
	ctx := context.Background()
	secret63 := testCardSecret[:63]
	secret65 := testCardSecret + "A"
	secretSpace := testCardSecret[:63] + " "
	cases := []struct {
		label string
		edit  func(*cardHost)
		want  error
	}{
		{"status error", func(h *cardHost) {
			h.loginAnswer = `{"status":"error","message":"` + testHeadlessMessage + `"}`
		}, errHeadlessRejected},
		{"201 answer", func(h *cardHost) { h.loginStatus = 201 }, errHeadlessBadAnswer},
		{"500 answer", func(h *cardHost) { h.loginStatus = 500 }, errHeadlessBadAnswer},
		{"malformed json", func(h *cardHost) { h.loginAnswer = `{"status":` }, errHeadlessBadAnswer},
		{"unknown status", func(h *cardHost) { h.loginAnswer = `{"status":"waiting"}` }, errHeadlessBadAnswer},
		{"missing secret", func(h *cardHost) { h.loginAnswer = `{"status":"ok"}` }, errHeadlessCardSecret},
		{"short secret", func(h *cardHost) {
			h.loginAnswer = `{"status":"ok","secretToken":"` + secret63 + `"}`
		}, errHeadlessCardSecret},
		{"long secret", func(h *cardHost) {
			h.loginAnswer = `{"status":"ok","secretToken":"` + secret65 + `"}`
		}, errHeadlessCardSecret},
		{"space secret", func(h *cardHost) {
			h.loginAnswer = `{"status":"ok","secretToken":"` + secretSpace + `"}`
		}, errHeadlessCardSecret},
		{"session token as secret", func(h *cardHost) {
			h.loginAnswer = `{"status":"ok","secretToken":"` + testSessionToken + `"}`
		}, errHeadlessCardSecret},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			f, b, _, cardOffer := newCardBinding(t, []authn.Method{authn.MethodSmartIDCode, authn.MethodIDCard})
			start, err := b.Prepare(ctx, f, cardOffer)
			requireNoError(t, "Prepare", err)
			host := newCardHost(testSessionToken)
			tc.edit(host)
			rt := newCardRuntime(host, func(string) (authn.WebEIDToken, error) {
				return syntheticCardToken(t), nil
			})
			proof, rerr := b.Provider.Run(ctx, rt, cardOffer, start)
			if !errors.Is(rerr, tc.want) {
				t.Errorf("login refusal returned %v, want %v", rerr, tc.want)
			}
			requireCardQuietError(t, tc.label, rerr)
			if proof != (authn.Proof{}) {
				t.Error("a refused card login produced a proof")
			}
			if rt.cards != 1 || len(rt.base.Requests) != 3 {
				t.Error("a refused card login did not use one proof and the three measured requests")
			}
			if host.finishCalls != 0 {
				t.Error("a refused card login made a finish call")
			}
		})
	}
}

func TestHeadlessCardFinishRefusals(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		label string
		edit  func(*cardHost)
	}{
		{"empty answer", func(h *cardHost) { h.finishAnswer = "" }},
		{"malformed json", func(h *cardHost) { h.finishAnswer = `{"expiration":` }},
		{"missing key", func(h *cardHost) {
			h.finishAnswer = `{"expiration":"SYNTHETIC","subject":"SYNTHETIC"}`
		}},
		{"null key", func(h *cardHost) {
			h.finishAnswer = `{"expiration":"SYNTHETIC","subject":null,"userClaim":"SYNTHETIC"}`
		}},
		{"finish error", func(h *cardHost) { h.finishStatus = 500 }},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			f, b, _, cardOffer := newCardBinding(t, []authn.Method{authn.MethodSmartIDCode, authn.MethodIDCard})
			start, err := b.Prepare(ctx, f, cardOffer)
			requireNoError(t, "Prepare", err)
			host := newCardHost(testSessionToken)
			tc.edit(host)
			rt := newCardRuntime(host, func(string) (authn.WebEIDToken, error) {
				return syntheticCardToken(t), nil
			})
			proof, rerr := b.Provider.Run(ctx, rt, cardOffer, start)
			if !errors.Is(rerr, errHeadlessCardFinish) {
				t.Errorf("finish refusal returned %v, want %v", rerr, errHeadlessCardFinish)
			}
			requireCardQuietError(t, tc.label, rerr)
			if proof != (authn.Proof{}) || host.finishCalls != 1 {
				t.Error("a refused card finish produced a proof or missed its finish call")
			}
		})
	}
}

func TestHeadlessCardCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f, b, _, cardOffer := newCardBinding(t, []authn.Method{authn.MethodSmartIDCode, authn.MethodIDCard})
	start, err := b.Prepare(ctx, f, cardOffer)
	requireNoError(t, "Prepare", err)
	host := newCardHost(testSessionToken)
	cardCalls := 0
	rt := newCardRuntime(host, func(string) (authn.WebEIDToken, error) {
		cardCalls++
		cancel()
		return syntheticCardToken(t), nil
	})
	cancel()
	proof, rerr := b.Provider.Run(ctx, rt, cardOffer, start)
	requireCardQuietError(t, "cancelled card", rerr)
	if !errors.Is(rerr, context.Canceled) {
		t.Errorf("cancelled card returned %v, want context.Canceled", rerr)
	}
	if proof != (authn.Proof{}) || cardCalls != 0 || len(rt.base.Requests) != 0 || host.finishCalls != 0 {
		t.Error("a cancelled card attempt continued to sign or reach the portal")
	}
}

func TestHeadlessClassicWithoutCardAttributes(t *testing.T) {
	ctx := context.Background()
	f, b, offer, _ := headlessSetup(t)
	start, err := b.Prepare(ctx, f, offer)
	requireNoError(t, "Prepare", err)
	host := newHeadlessHost(testSessionToken)
	host.methods = []string{"mobile", "smartid"}
	rt := newHeadlessRuntime(testNow, host)
	proof, err := b.Provider.Run(ctx, rt, offer, start)
	requireNoError(t, "Run classic without smartcard or web eid attribute", err)
	if proof.Kind != authn.ReturnToken || proof.ReturnToken != testReturnToken {
		t.Error("classic Smart-ID did not succeed without the card config attributes")
	}
}

func TestHeadlessCardRejectsIssuerAsSigningOrigin(t *testing.T) {
	for _, origin := range []string{headlessOrigin, "https://id.dokobit.com:443", "HTTPS://ID.DOKOBIT.COM"} {
		t.Run(origin, func(t *testing.T) {
			f := newTestPortalIO(t, testMintKey, testSessionToken)
			cfg := Portal{
				Mint:        testMintKey,
				Finish:      testFinishKey,
				CardFinish:  testCardFinishKey,
				Origin:      origin,
				ReturnField: testReturnField,
				Locale:      testLocale,
				Methods:     []authn.Method{authn.MethodSmartIDCode, authn.MethodIDCard},
				Check:       checkFunc(f, testConfigKey, nil),
			}
			b := Headless(testHeadlessBindingKey, cfg)
			if err := authn.ValidateBinding(b, testPortalOrigin); err == nil {
				t.Error("ValidateBinding accepted the Dokobit issuer as the card signing origin")
			}
			if len(b.Provider.Offers()) != 0 {
				t.Error("a binding with the Dokobit issuer as card signing origin advertised an offer")
			}
			adapter, ok := b.Provider.(interface {
				LocalCardOffer() (authn.Offer, bool)
				LocalCardOrigin() string
			})
			if !ok {
				t.Fatal("the headless provider does not expose the local-card adapter")
			}
			if _, offered := adapter.LocalCardOffer(); offered || adapter.LocalCardOrigin() != "" {
				t.Error("a binding with the Dokobit issuer as card signing origin exposed the local card")
			}
		})
	}
}
