package direct

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/authn/authntest"
)

const (
	directCardNonce  = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="
	directCardOrigin = "https://eperearstikeskus.test"
)

func directCardToken() authn.WebEIDToken {
	return authn.WebEIDToken{
		UnverifiedCertificate: base64.StdEncoding.EncodeToString([]byte("SYNTHETIC-CARD-CERT")),
		Algorithm:             "ES384",
		Signature:             base64.StdEncoding.EncodeToString(make([]byte, 96)),
		Format:                "web-eid:1.0",
		AppVersion:            "https://github.com/EmpiresHQ/tara-broker",
	}
}

func directCardConfig(nonceFn func([]byte) (string, error), submitFn func(authn.WebEIDToken) (any, error), done func([]byte) error) Config {
	return Config{
		Origin: directCardOrigin,
		Endpoints: []authn.Route{
			{Key: "card-challenge", Method: "GET", Path: "/egp_core/rest/authenticate/id-card/challenge"},
			{Key: "card-submit", Method: "POST", Path: "/egp_core/rest/authenticate/id-card/auth", Require200: true},
		},
		QR: qrExchange,
		Card: &CardFlow{
			Challenge:  "card-challenge",
			Submit:     "card-submit",
			Nonce:      nonceFn,
			SubmitBody: submitFn,
			Completed:  done,
		},
	}
}

func cardAnswer(out any, payload []byte) error {
	dst, ok := out.(*json.RawMessage)
	if !ok {
		return errors.New("test runtime: unexpected answer destination")
	}
	*dst = append([]byte(nil), payload...)
	return nil
}

func TestDirectCardNotOfferedWithoutProof(t *testing.T) {
	b := bindOrFail(t, "native", qrConfig())
	if got := offerMethods(b, authn.MethodIDCard); got {
		t.Fatal("a direct binding without a card flow offers the ID card")
	}
	if len(b.Provider.Offers()) != 1 || b.Provider.Offers()[0].Method != authn.MethodSmartIDQR {
		t.Fatal("a direct binding without a card flow changed its QR offer")
	}
	adapter, ok := b.Provider.(interface {
		LocalCardOffer() (authn.Offer, bool)
		LocalCardOrigin() string
		LocalCardRoutes() []authn.Route
	})
	if !ok {
		t.Fatal("the direct provider does not expose the local-card adapter")
	}
	if _, offered := adapter.LocalCardOffer(); offered {
		t.Fatal("a direct binding without a card flow exposes a local-card adapter offer")
	}
	if adapter.LocalCardOrigin() != "" || len(adapter.LocalCardRoutes()) != 0 {
		t.Fatal("a direct binding without a card flow exposes card origin or routes")
	}
}

func offerMethods(b authn.Binding, method authn.Method) bool {
	for _, o := range b.Provider.Offers() {
		if o.Method == method {
			return true
		}
	}
	return false
}

func TestDirectCardExchange(t *testing.T) {
	cfg := directCardConfig(func(raw []byte) (string, error) {
		return directCardNonce, nil
	}, func(tok authn.WebEIDToken) (any, error) {
		raw, err := json.Marshal(tok)
		if err != nil {
			return nil, err
		}
		return map[string]string{
			"application": "PATIENT",
			"uiModule":    "DESKTOP",
			"authToken":   string(raw),
		}, nil
	}, func(raw []byte) error {
		var got struct {
			Acknowledgment struct {
				ResponseCode string `json:"responseCode"`
			} `json:"acknowledgment"`
		}
		if err := json.Unmarshal(raw, &got); err != nil || got.Acknowledgment.ResponseCode != "ACC" {
			return errors.New("test: completion was not ACC")
		}
		return nil
	})
	b := bindOrFail(t, "native", cfg)
	if !offerMethods(b, authn.MethodIDCard) {
		t.Fatal("a configured direct card flow does not offer the ID card")
	}
	adapter := b.Provider.(interface {
		LocalCardOffer() (authn.Offer, bool)
		LocalCardOrigin() string
		LocalCardRoutes() []authn.Route
	})
	offer, ok := adapter.LocalCardOffer()
	if !ok || offer.Method != authn.MethodIDCard || offer.Input != authn.InputNone ||
		offer.Surface != authn.SurfaceNone || !offer.LocalCard {
		t.Fatal("the direct card adapter offer is not the input-free local ID card")
	}
	if adapter.LocalCardOrigin() != directCardOrigin {
		t.Fatal("the direct card adapter origin is not the configured portal origin")
	}
	routes := adapter.LocalCardRoutes()
	if len(routes) != 2 || routes[0].Key != "card-challenge" || routes[1].Key != "card-submit" || !routes[1].Require200 {
		t.Fatal("the direct card adapter routes are not the declared challenge and submit")
	}

	rt := &authntest.Runtime{At: testBase(t)}
	token := directCardToken()
	var keys []string
	var proofNonce string
	var submitJSONCalled bool
	rt.OnJSON = func(key string, in any, out any) error {
		keys = append(keys, key)
		switch key {
		case "card-challenge":
			if in != nil {
				t.Fatal("the challenge GET carried a request body")
			}
			return cardAnswer(out, []byte(`{"nonce":"`+directCardNonce+`"}`))
		case "card-submit":
			submitJSONCalled = true
			body, ok := in.(map[string]string)
			if !ok || body["application"] != "PATIENT" || body["uiModule"] != "DESKTOP" {
				t.Fatal("the submit did not send the exact portal fields")
			}
			var inner authn.WebEIDToken
			if err := json.Unmarshal([]byte(body["authToken"]), &inner); err != nil {
				t.Fatal("the submit authToken is not a JSON string carrying the token")
			}
			if inner.Signature != token.Signature || inner.Format != token.Format {
				t.Fatal("the submit authToken string does not carry the proof token")
			}
			return cardAnswer(out, []byte(`{"acknowledgment":{"responseCode":"ACC"}}`))
		default:
			return errors.New("test: unexpected route key")
		}
	}
	rt.OnCard = func(nonce string) (authn.WebEIDToken, error) {
		proofNonce = nonce
		return token, nil
	}
	offer = offerFor(t, b, authn.MethodIDCard)
	proof, err := b.Provider.Run(context.Background(), rt, offer, authn.Start{})
	if err != nil {
		t.Fatalf("the native card attempt failed: %v", err)
	}
	if proof != (authn.Proof{Kind: authn.SessionInJar}) {
		t.Fatal("the native card attempt did not return SessionInJar")
	}
	if len(keys) != 2 || keys[0] != "card-challenge" || keys[1] != "card-submit" || !submitJSONCalled {
		t.Fatalf("portal calls = %v, want challenge then submit", keys)
	}
	if proofNonce != directCardNonce {
		t.Fatal("the signer did not receive the challenge nonce")
	}
	if len(rt.Requests) != 0 {
		t.Fatal("the native card flow used issuer Request instead of portal JSON")
	}
}

func TestDirectCardBadNonceNoSigner(t *testing.T) {
	longNonce := strings.Repeat("N", 129)
	spaceNonce := strings.Repeat("N", 44) + " "
	cases := []struct {
		name    string
		body    string
		nonceFn func([]byte) (string, error)
	}{
		{"missing nonce", `{}`, func([]byte) (string, error) { return "", errors.New("missing") }},
		{"short nonce", `{"nonce":"short"}`, func([]byte) (string, error) { return "short", nil }},
		{"long nonce", `{"nonce":"` + longNonce + `"}`, func([]byte) (string, error) { return longNonce, nil }},
		{"space nonce", `{"nonce":"` + spaceNonce + `"}`, func([]byte) (string, error) { return spaceNonce, nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := directCardConfig(tc.nonceFn, func(authn.WebEIDToken) (any, error) {
				t.Error("a bad nonce built a submit body")
				return map[string]string{}, nil
			}, func([]byte) error {
				t.Error("a bad nonce reached completion")
				return nil
			})
			b := bindOrFail(t, "native", cfg)
			rt := &authntest.Runtime{At: testBase(t)}
			cardCalls := 0
			rt.OnJSON = func(key string, in any, out any) error {
				return cardAnswer(out, []byte(tc.body))
			}
			rt.OnCard = func(string) (authn.WebEIDToken, error) {
				cardCalls++
				return directCardToken(), nil
			}
			proof, err := runAttempt(t, b, authn.MethodIDCard, rt)
			if err == nil {
				t.Fatal("a bad challenge nonce was accepted")
			}
			if proof != (authn.Proof{}) {
				t.Fatal("a bad challenge nonce returned a proof")
			}
			if cardCalls != 0 {
				t.Fatalf("a bad challenge nonce called the signer %d time(s), want 0", cardCalls)
			}
		})
	}
}

func TestDirectCardFailures(t *testing.T) {
	t.Run("proof failure does not submit", func(t *testing.T) {
		cfg := directCardConfig(func([]byte) (string, error) { return directCardNonce, nil },
			func(authn.WebEIDToken) (any, error) {
				t.Error("a failed proof built a submit body")
				return nil, nil
			}, func([]byte) error { return nil })
		b := bindOrFail(t, "native", cfg)
		rt := &authntest.Runtime{At: testBase(t)}
		rt.OnJSON = func(key string, in any, out any) error {
			if key != "card-challenge" {
				t.Errorf("a failed proof sent unexpected route %q", key)
			}
			return cardAnswer(out, []byte(`{"nonce":"`+directCardNonce+`"}`))
		}
		rt.OnCard = func(string) (authn.WebEIDToken, error) { return authn.WebEIDToken{}, errors.New("no card") }
		if _, err := runAttempt(t, b, authn.MethodIDCard, rt); err == nil {
			t.Fatal("a failed card proof was accepted")
		}
	})

	t.Run("invalid token does not submit", func(t *testing.T) {
		cfg := directCardConfig(func([]byte) (string, error) { return directCardNonce, nil },
			func(authn.WebEIDToken) (any, error) {
				t.Error("an invalid token built a submit body")
				return nil, nil
			}, func([]byte) error { return nil })
		b := bindOrFail(t, "native", cfg)
		rt := &authntest.Runtime{At: testBase(t)}
		rt.OnJSON = func(key string, in any, out any) error {
			return cardAnswer(out, []byte(`{"nonce":"`+directCardNonce+`"}`))
		}
		bad := directCardToken()
		bad.Algorithm = "ES256"
		rt.OnCard = func(string) (authn.WebEIDToken, error) { return bad, nil }
		if _, err := runAttempt(t, b, authn.MethodIDCard, rt); err == nil {
			t.Fatal("an invalid Web eID token was accepted")
		}
	})

	t.Run("submit failure does not replay", func(t *testing.T) {
		cfg := directCardConfig(func([]byte) (string, error) { return directCardNonce, nil },
			func(authn.WebEIDToken) (any, error) { return map[string]string{"authToken": "SYNTH"}, nil },
			func([]byte) error {
				t.Error("a failed submit reached completion")
				return nil
			})
		b := bindOrFail(t, "native", cfg)
		rt := &authntest.Runtime{At: testBase(t)}
		challenges, submits, proofs := 0, 0, 0
		rt.OnJSON = func(key string, in any, out any) error {
			switch key {
			case "card-challenge":
				challenges++
				return cardAnswer(out, []byte(`{"nonce":"`+directCardNonce+`"}`))
			case "card-submit":
				submits++
				return errors.New("submit failed")
			default:
				return errors.New("unexpected")
			}
		}
		rt.OnCard = func(string) (authn.WebEIDToken, error) {
			proofs++
			return directCardToken(), nil
		}
		if _, err := runAttempt(t, b, authn.MethodIDCard, rt); err == nil {
			t.Fatal("a failed submit was accepted")
		}
		if challenges != 1 || proofs != 1 || submits != 1 {
			t.Fatalf("failed submit counts = challenge %d proof %d submit %d, want 1 each", challenges, proofs, submits)
		}
	})

	t.Run("completion error returns no proof", func(t *testing.T) {
		cfg := directCardConfig(func([]byte) (string, error) { return directCardNonce, nil },
			func(authn.WebEIDToken) (any, error) { return map[string]string{"authToken": "SYNTH"}, nil },
			func([]byte) error { return errors.New("not ACC") })
		b := bindOrFail(t, "native", cfg)
		rt := &authntest.Runtime{At: testBase(t)}
		rt.OnJSON = func(key string, in any, out any) error {
			if key == "card-challenge" {
				return cardAnswer(out, []byte(`{"nonce":"`+directCardNonce+`"}`))
			}
			return cardAnswer(out, []byte(`{"acknowledgment":{"responseCode":"REJ"}}`))
		}
		rt.OnCard = func(string) (authn.WebEIDToken, error) { return directCardToken(), nil }
		proof, err := runAttempt(t, b, authn.MethodIDCard, rt)
		if err == nil || proof != (authn.Proof{}) {
			t.Fatal("a refused completion returned a proof or no error")
		}
	})
}

func TestDirectCardCancellation(t *testing.T) {
	t.Run("before run", func(t *testing.T) {
		cfg := directCardConfig(func([]byte) (string, error) { return directCardNonce, nil },
			func(authn.WebEIDToken) (any, error) { return map[string]string{}, nil },
			func([]byte) error { return nil })
		b := bindOrFail(t, "native", cfg)
		rt := &authntest.Runtime{At: testBase(t)}
		jsonCalls, cardCalls := 0, 0
		rt.OnJSON = func(string, any, any) error { jsonCalls++; return nil }
		rt.OnCard = func(string) (authn.WebEIDToken, error) { cardCalls++; return directCardToken(), nil }
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		offer := offerFor(t, b, authn.MethodIDCard)
		if _, err := b.Provider.Run(ctx, rt, offer, authn.Start{}); err == nil {
			t.Fatal("a cancelled card attempt ran")
		}
		if jsonCalls != 0 || cardCalls != 0 {
			t.Fatal("a cancelled card attempt touched the portal or signer")
		}
	})

	t.Run("during challenge", func(t *testing.T) {
		cfg := directCardConfig(func([]byte) (string, error) { return directCardNonce, nil },
			func(authn.WebEIDToken) (any, error) { return map[string]string{}, nil },
			func([]byte) error { return nil })
		b := bindOrFail(t, "native", cfg)
		rt := &authntest.Runtime{At: testBase(t)}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		cardCalls := 0
		rt.OnJSON = func(key string, in any, out any) error {
			cancel()
			return cardAnswer(out, []byte(`{"nonce":"`+directCardNonce+`"}`))
		}
		rt.OnCard = func(string) (authn.WebEIDToken, error) {
			cardCalls++
			return directCardToken(), nil
		}
		offer := offerFor(t, b, authn.MethodIDCard)
		if _, err := b.Provider.Run(ctx, rt, offer, authn.Start{}); err == nil {
			t.Fatal("a card attempt cancelled during challenge continued")
		}
		if cardCalls != 0 {
			t.Fatalf("a cancelled card attempt called the signer %d time(s), want 0", cardCalls)
		}
	})
}

// TestNativeNonceSingleUse checks that one native attempt asks for its proof
// once and never replays a failed submit with the same challenge nonce.
func TestNativeNonceSingleUse(t *testing.T) {
	cfg := directCardConfig(func([]byte) (string, error) { return directCardNonce, nil },
		func(authn.WebEIDToken) (any, error) { return map[string]string{"authToken": "SYNTH"}, nil },
		func([]byte) error { return errors.New("refused") })
	b := bindOrFail(t, "native", cfg)
	rt := &authntest.Runtime{At: testBase(t)}
	var order []string
	rt.OnJSON = func(key string, in any, out any) error {
		order = append(order, key)
		if key == "card-challenge" {
			return cardAnswer(out, []byte(`{"nonce":"`+directCardNonce+`"}`))
		}
		return cardAnswer(out, []byte(`{"acknowledgment":{"responseCode":"REJ"}}`))
	}
	rt.OnCard = func(nonce string) (authn.WebEIDToken, error) {
		order = append(order, "proof")
		if nonce != directCardNonce {
			t.Fatal("provider did not use the challenge nonce")
		}
		return directCardToken(), nil
	}
	if _, err := runAttempt(t, b, authn.MethodIDCard, rt); err == nil {
		t.Fatal("replayed nonce attempt succeeded")
	}
	want := []string{"card-challenge", "proof", "card-submit"}
	if len(order) != len(want) {
		t.Fatalf("nonce attempt order = %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("nonce attempt order = %v, want %v", order, want)
		}
	}
}
