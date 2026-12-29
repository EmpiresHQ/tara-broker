package govsso

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha512"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/authn/authntest"
)

const (
	cardTestNonce      = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=" // 44 chars with padding
	cardTestOrigin     = "https://tara.ria.ee"
	cardTestAppVersion = "https://github.com/EmpiresHQ/tara-broker"
)

// cardTestKey builds one synthetic P-384 certificate and key for the scripted
// card proof. It never represents a real card.
func cardTestKey(t *testing.T) (*ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generating synthetic P-384 key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "synthetic card"},
		NotBefore:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("creating synthetic certificate: %v", err)
	}
	return key, der
}

// cardTestDigest is an independent implementation of the Web eID digest used
// only to build a valid scripted proof for the header test.
func cardTestDigest(origin, nonce string) [48]byte {
	o := sha512.Sum384([]byte(origin))
	n := sha512.Sum384([]byte(nonce))
	buf := make([]byte, 0, 96)
	buf = append(buf, o[:]...)
	buf = append(buf, n[:]...)
	return sha512.Sum384(buf)
}

func cardTestToken(t *testing.T, key *ecdsa.PrivateKey, certDER []byte, nonce string) authn.WebEIDToken {
	t.Helper()
	digest := cardTestDigest(cardTestOrigin, nonce)
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatalf("signing synthetic card proof: %v", err)
	}
	raw := make([]byte, 96)
	rb := r.Bytes()
	sb := s.Bytes()
	if len(rb) > 48 || len(sb) > 48 {
		t.Fatal("synthetic ECDSA signature exceeds P-384 width")
	}
	copy(raw[48-len(rb):48], rb)
	copy(raw[96-len(sb):], sb)
	return authn.WebEIDToken{
		UnverifiedCertificate: base64.StdEncoding.EncodeToString(certDER),
		Algorithm:             "ES384",
		Signature:             base64.StdEncoding.EncodeToString(raw),
		Format:                "web-eid:1.0",
		AppVersion:            cardTestAppVersion,
	}
}

func cardTestOffer(binding string) authn.Offer {
	return authn.Offer{
		Binding:   binding,
		Provider:  providerID,
		Method:    authn.MethodIDCard,
		Input:     authn.InputNone,
		Surface:   authn.SurfaceNone,
		LocalCard: true,
	}
}

// cardLoginPage renders a TARA init page with both login forms; the card form
// carries the token for the card flow.
func cardLoginPage(csrf string) []byte {
	return []byte(`<!doctype html><html><body>` +
		`<form id="sidQrCodeForm" method="post"><input type="hidden" name="_csrf" value="decoy-token"></form>` +
		`<form id="idCardForm" method="post"><input type="hidden" name="_csrf" value="` + csrf + `"></form>` +
		`</body></html>`)
}

type cardScript struct {
	t          *testing.T
	rt         *authntest.Runtime
	startURL   string
	landing    authn.Reply
	cardInit   authn.Reply
	cardLogin  authn.Reply
	accept     authn.Reply
	home       authn.Reply
	nonce      string
	proof      authn.WebEIDToken
	proofErr   error
	proofCalls int
	lastNonce  string
}

func newCardScript(t *testing.T) *cardScript {
	s := &cardScript{t: t, startURL: testStart}
	s.rt = &authntest.Runtime{At: testNow}
	s.rt.OnRequest = s.answer
	s.rt.OnCard = s.cardProof
	return s
}

func (s *cardScript) cardProof(nonce string) (authn.WebEIDToken, error) {
	s.proofCalls++
	s.lastNonce = nonce
	if s.proofErr != nil {
		return authn.WebEIDToken{}, s.proofErr
	}
	return s.proof, nil
}

func (s *cardScript) answer(q authn.Request) (authn.Reply, error) {
	switch q.Route {
	case cardInitRoute:
		if s.cardInit.Status == 0 {
			s.t.Error("the card init request was not scripted")
			return authn.Reply{}, errors.New("script: unscripted card init")
		}
		return s.cardInit, nil
	case cardLoginRoute:
		if s.cardLogin.Status == 0 {
			s.t.Error("the card login request was not scripted")
			return authn.Reply{}, errors.New("script: unscripted card login")
		}
		return s.cardLogin, nil
	case acceptRoute:
		if s.accept.Status == 0 {
			s.t.Error("the accept request was not scripted")
			return authn.Reply{}, errors.New("script: unscripted accept")
		}
		return s.accept, nil
	case "":
		u, err := url.Parse(q.URL)
		if err != nil {
			s.t.Error("the provider requested an unparseable URL")
			return authn.Reply{}, errors.New("script: unparseable URL")
		}
		start, _ := url.Parse(s.startURL)
		if start != nil && u.Host == start.Host && u.Path == start.Path {
			if s.landing.Status == 0 {
				s.t.Error("the landing request was not scripted")
				return authn.Reply{}, errors.New("script: unscripted landing")
			}
			return s.landing, nil
		}
		if s.home.Status == 0 {
			s.t.Error("the home chain request was not scripted")
			return authn.Reply{}, errors.New("script: unscripted home")
		}
		return s.home, nil
	default:
		s.t.Error("the provider requested an undeclared route")
		return authn.Reply{}, errors.New("script: unscripted route")
	}
}

func runCardTest(t *testing.T, s *cardScript) (authn.Proof, error) {
	t.Helper()
	b := Bind(testConfig())
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return b.Provider.Run(ctx, s.rt, cardTestOffer(b.Key), authn.Start{Redirect: s.startURL})
}

func headerValue(h map[string]string, name string) string {
	for k, v := range h {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

func TestIDCardDigest(t *testing.T) {
	digest := cardDigest(cardTestOrigin, cardTestNonce)
	got := hex.EncodeToString(digest[:])
	const want = "fc909005ac06e74b735cb8399d79380f3ae837f0f6bc5f83ef47fd90296af36cee1ad98159ca232a220ab368f7df6c7e"
	if got != want {
		t.Fatal("cardDigest does not match the fixed Web eID digest vector for the padded nonce")
	}
}

func TestIDCardHeaders(t *testing.T) {
	key, certDER := cardTestKey(t)
	s := newCardScript(t)
	landingURL := cardTestOrigin + taraInitPath + "?login_challenge=CHAL-SYNTH"
	s.landing = authn.Reply{Status: 200, URL: landingURL, Body: cardLoginPage(testCSRF)}
	s.nonce = cardTestNonce
	s.proof = cardTestToken(t, key, certDER, cardTestNonce)
	s.cardInit = authn.Reply{Status: 200, Body: []byte(`{"nonce":"` + cardTestNonce + `"}`)}
	s.cardLogin = authn.Reply{Status: 200, Body: []byte(`{"status":"COMPLETED"}`)}
	s.accept = authn.Reply{Status: 302, Location: testPortal + "/sso/callback"}
	s.home = authn.Reply{Status: 200, URL: testPortal + "/toolaud/et/"}

	proof, err := runCardTest(t, s)
	if err != nil {
		t.Fatalf("the card login failed: %v", err)
	}
	wantProofLanded(t, proof)
	if s.proofCalls != 1 || s.lastNonce != cardTestNonce {
		t.Fatal("the card login did not ask for exactly one proof with the served nonce")
	}
	if len(s.rt.Requests) != 5 {
		t.Fatalf("the card login sent %d requests, want landing, init, login, accept, home", len(s.rt.Requests))
	}
	landing, initReq, loginReq, acceptReq, homeReq := s.rt.Requests[0], s.rt.Requests[1], s.rt.Requests[2], s.rt.Requests[3], s.rt.Requests[4]
	if landing.Route != "" || !landing.Follow {
		t.Fatal("the card login did not walk the start chain")
	}
	if initReq.Route != cardInitRoute {
		t.Fatal("the card init did not use its declared route key")
	}
	if initReq.URL != cardTestOrigin+"/auth/id/init" {
		t.Fatal("the card init URL is not TARA's /auth/id/init")
	}
	if len(initReq.Body) != 0 {
		t.Fatal("the card init carried a body")
	}
	for _, c := range []struct {
		name  string
		value string
		want  string
	}{
		{"Accept", headerValue(initReq.Header, "Accept"), "application/json"},
		{"X-CSRF-TOKEN", headerValue(initReq.Header, "X-CSRF-TOKEN"), testCSRF},
		{"Origin", headerValue(initReq.Header, "Origin"), cardTestOrigin},
		{"Referer", headerValue(initReq.Header, "Referer"), landingURL},
		{"Content-Type", headerValue(initReq.Header, "Content-Type"), ""},
	} {
		if c.value != c.want {
			t.Fatalf("the card init header %s has the wrong value", c.name)
		}
	}

	if loginReq.Route != cardLoginRoute {
		t.Fatal("the card login did not use its declared route key")
	}
	if loginReq.URL != cardTestOrigin+"/auth/id/login" {
		t.Fatal("the card login URL is not TARA's /auth/id/login")
	}
	for _, c := range []struct {
		name  string
		value string
		want  string
	}{
		{"Accept", headerValue(loginReq.Header, "Accept"), "application/json"},
		{"X-CSRF-TOKEN", headerValue(loginReq.Header, "X-CSRF-TOKEN"), testCSRF},
		{"Origin", headerValue(loginReq.Header, "Origin"), cardTestOrigin},
		{"Referer", headerValue(loginReq.Header, "Referer"), landingURL},
		{"Content-Type", headerValue(loginReq.Header, "Content-Type"), "application/json"},
	} {
		if c.value != c.want {
			t.Fatalf("the card login header %s has the wrong value", c.name)
		}
	}
	var body struct {
		AuthToken struct {
			UnverifiedCertificate string `json:"unverifiedCertificate"`
			Algorithm             string `json:"algorithm"`
			Signature             string `json:"signature"`
			Format                string `json:"format"`
			AppVersion            string `json:"appVersion"`
		} `json:"authToken"`
		ExtensionVersion string `json:"extensionVersion"`
		NativeAppVersion string `json:"nativeAppVersion"`
		StatusDurationMs string `json:"statusDurationMs"`
	}
	if err := json.Unmarshal(loginReq.Body, &body); err != nil {
		t.Fatal("the card login body is not the declared JSON object")
	}
	if body.AuthToken.UnverifiedCertificate != s.proof.UnverifiedCertificate ||
		body.AuthToken.Algorithm != "ES384" ||
		body.AuthToken.Signature != s.proof.Signature ||
		body.AuthToken.Format != "web-eid:1.0" ||
		body.AuthToken.AppVersion != cardTestAppVersion ||
		body.ExtensionVersion != "none" ||
		body.NativeAppVersion != "tara-cardsign 1" ||
		body.StatusDurationMs != "0" {
		t.Fatal("the card login body does not carry the exact Web eID proof fields")
	}

	if acceptReq.Route != acceptRoute {
		t.Fatal("the card login did not post the accept step on its declared route")
	}
	form, err := url.ParseQuery(string(acceptReq.Body))
	if err != nil || form.Get("_csrf") != testCSRF {
		t.Fatal("the accept step did not carry the page CSRF token")
	}
	if homeReq.Route != "" || !homeReq.Follow {
		t.Fatal("the card login did not follow the accept chain home")
	}
}

func TestIDCardLandingRequirements(t *testing.T) {
	t.Run("no card form", func(t *testing.T) {
		s := newCardScript(t)
		s.landing = authn.Reply{
			Status: 200,
			URL:    cardTestOrigin + taraInitPath + "?login_challenge=CHAL-SYNTH",
			Body:   loginPageHTML(testCSRF),
		}
		proof, err := runCardTest(t, s)
		if !errors.Is(err, errCardPage) {
			t.Fatal("a page without form#idCardForm was not refused with the fixed card-page error")
		}
		if proof != (authn.Proof{}) {
			t.Fatal("a page without form#idCardForm still returned a proof")
		}
		if s.proofCalls != 0 {
			t.Fatalf("a page without form#idCardForm asked for %d card proof(s), want 0", s.proofCalls)
		}
		if len(s.rt.Requests) != 1 {
			t.Fatalf("a page without form#idCardForm sent %d request(s), want only the landing", len(s.rt.Requests))
		}
	})

	t.Run("missing login_challenge", func(t *testing.T) {
		s := newCardScript(t)
		s.landing = authn.Reply{
			Status: 200,
			URL:    cardTestOrigin + taraInitPath,
			Body:   cardLoginPage(testCSRF),
		}
		s.nonce = cardTestNonce
		proof, err := runCardTest(t, s)
		if !errors.Is(err, errLanding) {
			t.Fatal("a card landing without login_challenge was not refused as a wrong landing")
		}
		if proof != (authn.Proof{}) {
			t.Fatal("a card landing without login_challenge returned a proof")
		}
		if s.proofCalls != 0 {
			t.Fatalf("a card landing without login_challenge asked for %d proof(s), want 0", s.proofCalls)
		}
		if len(s.rt.Requests) != 1 {
			t.Fatalf("a card landing without login_challenge sent %d request(s), want only the landing", len(s.rt.Requests))
		}
	})

	t.Run("commented-out form gets no signature", func(t *testing.T) {
		key, certDER := cardTestKey(t)
		s := newCardScript(t)
		form := string(cardLoginPage(testCSRF))
		s.landing = authn.Reply{
			Status: 200,
			URL:    cardTestOrigin + taraInitPath + "?login_challenge=CHAL-SYNTH",
			Body:   []byte("<!--" + form + "-->"),
		}
		s.nonce = cardTestNonce
		s.proof = cardTestToken(t, key, certDER, cardTestNonce)
		s.cardInit = authn.Reply{Status: 200, Body: []byte(`{"nonce":"` + cardTestNonce + `"}`)}
		s.cardLogin = authn.Reply{Status: 200, Body: []byte(`{"status":"COMPLETED"}`)}
		s.accept = authn.Reply{Status: 302, Location: testPortal + "/sso/callback"}
		s.home = authn.Reply{Status: 200, URL: testPortal + "/toolaud/et/"}
		proof, err := runCardTest(t, s)
		if !errors.Is(err, errCardPage) {
			t.Fatal("an HTML-commented card form was not refused as missing the form")
		}
		if proof != (authn.Proof{}) {
			t.Fatal("an HTML-commented card form returned a proof")
		}
		if s.proofCalls != 0 {
			t.Fatalf("an HTML-commented card form asked for %d proof(s), want 0", s.proofCalls)
		}
		if len(s.rt.Requests) != 1 {
			t.Fatalf("an HTML-commented card form sent %d request(s), want only the landing", len(s.rt.Requests))
		}
	})

	t.Run("data-id is not the form id", func(t *testing.T) {
		s := newCardScript(t)
		page := []byte(`<html><body><form data-id="idCardForm" method="post">` +
			`<input type="hidden" name="_csrf" value="` + testCSRF + `"></form></body></html>`)
		s.landing = authn.Reply{
			Status: 200,
			URL:    cardTestOrigin + taraInitPath + "?login_challenge=CHAL-SYNTH",
			Body:   page,
		}
		s.nonce = cardTestNonce
		proof, err := runCardTest(t, s)
		if !errors.Is(err, errCardPage) {
			t.Fatal("a page whose form only has data-id=idCardForm was not refused as missing the form")
		}
		if proof != (authn.Proof{}) {
			t.Fatal("a page without the actual idCardForm returned a proof")
		}
		if s.proofCalls != 0 {
			t.Fatalf("a page without the actual idCardForm asked for %d proof(s), want 0", s.proofCalls)
		}
		if len(s.rt.Requests) != 1 {
			t.Fatalf("a page without the actual idCardForm sent %d request(s), want only the landing", len(s.rt.Requests))
		}
	})
}

func TestIDCardBodyLimit(t *testing.T) {
	s := newCardScript(t)
	s.landing = authn.Reply{
		Status: 200,
		URL:    cardTestOrigin + taraInitPath + "?login_challenge=CHAL-SYNTH",
		Body:   cardLoginPage(testCSRF),
	}
	s.nonce = cardTestNonce
	s.proof = authn.WebEIDToken{
		UnverifiedCertificate: base64.StdEncoding.EncodeToString(make([]byte, 70<<10)),
		Algorithm:             "ES384",
		Signature:             base64.StdEncoding.EncodeToString(make([]byte, 96)),
		Format:                "web-eid:1.0",
		AppVersion:            cardTestAppVersion,
	}
	s.cardInit = authn.Reply{Status: 200, Body: []byte(`{"nonce":"` + cardTestNonce + `"}`)}
	s.cardLogin = authn.Reply{Status: 200, Body: []byte(`{"status":"COMPLETED"}`)}
	proof, err := runCardTest(t, s)
	if !errors.Is(err, errCardLogin) {
		t.Fatal("an oversized card login JSON body was not refused before dispatch")
	}
	if proof != (authn.Proof{}) {
		t.Fatal("an oversized card login JSON body returned a proof")
	}
	if len(s.rt.Requests) != 2 {
		t.Fatalf("an oversized card login JSON sent %d request(s), want only landing and init", len(s.rt.Requests))
	}
}
