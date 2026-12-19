package govsso

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// TARA's ID-card exchange, ported from TARA-Login v1.12.1. The provider owns
// the challenge and proof wire format; the signer itself lives behind the
// attempt runtime.
const (
	cardInitPath  = "/auth/id/init"
	cardLoginPath = "/auth/id/login"

	cardInitRoute  = "card-init"
	cardLoginRoute = "card-login"

	cardAlgorithm     = "ES384"
	cardFormat        = "web-eid:1.0"
	cardAppVersion    = "https://github.com/EmpiresHQ/tara-broker"
	cardExtension     = "none"
	cardNativeVersion = "tara-cardsign 1"
	cardStatusMs      = "0"
)

// Fixed card failures. Every message is written here: no nonce, certificate,
// signature or portal text ever enters one.
var (
	errCardPage  = errors.New("govsso: TARA's login page does not offer the ID card")
	errCardNonce = errors.New("govsso: TARA answered no usable ID card nonce")
	errCardProof = errors.New("govsso: the ID card proof was not accepted")
	errCardLogin = errors.New("govsso: the ID card login was not completed")
)

// The card page and its CSRF token. The form id must really be idCardForm and
// the token must be inside that form.
var (
	idCardFormRe = regexp.MustCompile(`(?s)<form\b[^>]*\s+id\s*=\s*["']idCardForm["'][^>]*>.*?</form>`)
	cardCSRFRe   = regexp.MustCompile(`(?is)name=["']_csrf["'][^>]*value=["']([^"']+)["']`)
)

// cardRoutes declares the two TARA ID-card operations of the binding.
func cardRoutes() []authn.Route {
	return []authn.Route{
		{Key: cardInitRoute, Method: "POST", Path: cardInitPath},
		{Key: cardLoginRoute, Method: "POST", Path: cardLoginPath},
	}
}

// LocalCardOffer is the adapter the core asks for the local-card offer when
// the service is opted in with a configured signer.
func (p provider) LocalCardOffer() (authn.Offer, bool) {
	return authn.Offer{
		Binding:   p.key,
		Provider:  providerID,
		Method:    authn.MethodIDCard,
		Input:     authn.InputNone,
		Surface:   authn.SurfaceNone,
		LocalCard: true,
	}, true
}

// LocalCardOrigin is the issuer origin the card routes belong to.
func (p provider) LocalCardOrigin() string { return taraOrigin }

// LocalCardRoutes are the card operations merged into the runtime rules when
// a local-card attempt is selected.
func (p provider) LocalCardRoutes() []authn.Route { return cardRoutes() }

// runCard drives one local-card attempt: walk the binding's start chain to
// TARA's init page, require form#idCardForm, obtain a single-use nonce, ask
// the runtime for one proof, post the proof once, and finish through the
// shared accept boundary.
func runCard(ctx context.Context, rt authn.Runtime, start authn.Start) (authn.Proof, error) {
	if start.Redirect == "" {
		return authn.Proof{}, errStart
	}
	landing, err := rt.Request(ctx, authn.Request{URL: start.Redirect, Follow: true})
	if err != nil {
		return authn.Proof{}, err
	}
	at, perr := url.Parse(landing.URL)
	if perr != nil || landing.Status != 200 || !exactTaraLanding(at) || !cardLandingChallenge(at) {
		return authn.Proof{}, errLanding
	}
	csrf, ok := extractIDCardCSRF(landing.Body)
	if !ok {
		return authn.Proof{}, errCardPage
	}

	nonce, err := cardInit(ctx, rt, csrf, landing.URL)
	if err != nil {
		return authn.Proof{}, err
	}
	token, err := rt.CardProof(ctx, nonce)
	if err != nil {
		return authn.Proof{}, errCardProof
	}
	if err := validateCardToken(token); err != nil {
		return authn.Proof{}, errCardProof
	}
	if err := cardLogin(ctx, rt, csrf, landing.URL, token); err != nil {
		return authn.Proof{}, err
	}
	return acceptHome(ctx, rt, start.Redirect, csrf)
}

// cardLandingChallenge requires exactly one nonempty login_challenge query
// value on TARA's init URL.
func cardLandingChallenge(at *url.URL) bool {
	if at == nil {
		return false
	}
	values, ok := at.Query()["login_challenge"]
	return ok && len(values) == 1 && values[0] != ""
}

// stripHTMLComments removes commented-out markup so that a form inside an
// HTML comment is not treated as a rendered form.
func stripHTMLComments(body []byte) []byte {
	var out []byte
	for len(body) > 0 {
		i := bytes.Index(body, []byte("<!--"))
		if i < 0 {
			out = append(out, body...)
			return out
		}
		out = append(out, body[:i]...)
		body = body[i+4:]
		j := bytes.Index(body, []byte("-->"))
		if j < 0 {
			return out
		}
		out = append(out, ' ')
		body = body[j+3:]
	}
	return out
}

// extractIDCardCSRF returns the CSRF token from inside form#idCardForm. ok is
// false when the page has no such rendered form or the form carries no token.
func extractIDCardCSRF(body []byte) (string, bool) {
	form := idCardFormRe.Find(stripHTMLComments(body))
	if form == nil {
		return "", false
	}
	m := cardCSRFRe.FindSubmatch(form)
	if m == nil || len(m[1]) == 0 {
		return "", false
	}
	return string(m[1]), true
}

// cardHeaders builds the exact headers of the card operations. The init has
// no body and no content type; the login body is JSON.
func cardHeaders(csrf, referer string, jsonBody bool) map[string]string {
	h := map[string]string{
		"Accept":       "application/json",
		"X-CSRF-TOKEN": csrf,
		"Origin":       taraOrigin,
		"Referer":      referer,
	}
	if jsonBody {
		h["Content-Type"] = "application/json"
	}
	return h
}

func validCardNonce(nonce string) bool {
	if len(nonce) < 44 || len(nonce) > 128 {
		return false
	}
	for i := 0; i < len(nonce); i++ {
		if nonce[i] < 0x21 || nonce[i] > 0x7e {
			return false
		}
	}
	return true
}

func cardInit(ctx context.Context, rt authn.Runtime, csrf, referer string) (string, error) {
	reply, err := rt.Request(ctx, authn.Request{
		Route:  cardInitRoute,
		URL:    taraOrigin + cardInitPath,
		Header: cardHeaders(csrf, referer, false),
	})
	if err != nil {
		return "", err
	}
	if reply.Status != 200 {
		return "", errCardNonce
	}
	var answer struct {
		Nonce string `json:"nonce"`
	}
	if err := json.Unmarshal(reply.Body, &answer); err != nil {
		return "", errCardNonce
	}
	if !validCardNonce(answer.Nonce) {
		return "", errCardNonce
	}
	return answer.Nonce, nil
}

// cardLoginRequest is the exact wire body of TARA's ID-card login step.
type cardLoginRequest struct {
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

// validateCardToken enforces the fixed Web eID token shape without echoing any
// field value.
func validateCardToken(tok authn.WebEIDToken) error {
	if tok.Algorithm != cardAlgorithm || tok.Format != cardFormat {
		return errCardProof
	}
	if len(tok.AppVersion) == 0 || len(tok.AppVersion) > 128 {
		return errCardProof
	}
	for i := 0; i < len(tok.AppVersion); i++ {
		if tok.AppVersion[i] < 0x21 || tok.AppVersion[i] > 0x7e {
			return errCardProof
		}
	}
	cert, err := base64.StdEncoding.Strict().DecodeString(tok.UnverifiedCertificate)
	if err != nil || len(cert) == 0 {
		return errCardProof
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(tok.Signature)
	if err != nil || len(sig) != 96 {
		return errCardProof
	}
	return nil
}

func cardLogin(ctx context.Context, rt authn.Runtime, csrf, referer string, tok authn.WebEIDToken) error {
	var body cardLoginRequest
	body.AuthToken.UnverifiedCertificate = tok.UnverifiedCertificate
	body.AuthToken.Algorithm = tok.Algorithm
	body.AuthToken.Signature = tok.Signature
	body.AuthToken.Format = tok.Format
	body.AuthToken.AppVersion = tok.AppVersion
	body.ExtensionVersion = cardExtension
	body.NativeAppVersion = cardNativeVersion
	body.StatusDurationMs = cardStatusMs
	raw, err := json.Marshal(body)
	if err != nil {
		return errCardLogin
	}
	if len(raw) > 64<<10 {
		return errCardLogin
	}
	reply, err := rt.Request(ctx, authn.Request{
		Route:  cardLoginRoute,
		URL:    taraOrigin + cardLoginPath,
		Header: cardHeaders(csrf, referer, true),
		Body:   raw,
	})
	if err != nil {
		return err
	}
	if reply.Status != 200 {
		return errCardLogin
	}
	var answer struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(reply.Body, &answer); err != nil {
		return errCardLogin
	}
	if answer.Status != statusCompleted {
		return errCardLogin
	}
	return nil
}

// cardDigest is the fixed Web eID authentication digest:
// SHA-384( SHA-384(origin) || SHA-384(nonce as sent) ).
func cardDigest(origin, nonce string) [48]byte {
	originHash := sha384Sum([]byte(origin))
	nonceHash := sha384Sum([]byte(nonce))
	joined := make([]byte, 0, 96)
	joined = append(joined, originHash[:]...)
	joined = append(joined, nonceHash[:]...)
	return sha384Sum(joined)
}

// sha384Sum is a local SHA-384 implementation for the provider's allowed
// standard-library subset. It is pure and holds no state between calls.
func sha384Sum(msg []byte) [48]byte {
	var k = [80]uint64{
		0x428a2f98d728ae22, 0x7137449123ef65cd, 0xb5c0fbcfec4d3b2f, 0xe9b5dba58189dbbc,
		0x3956c25bf348b538, 0x59f111f1b605d019, 0x923f82a4af194f9b, 0xab1c5ed5da6d8118,
		0xd807aa98a3030242, 0x12835b0145706fbe, 0x243185be4ee4b28c, 0x550c7dc3d5ffb4e2,
		0x72be5d74f27b896f, 0x80deb1fe3b1696b1, 0x9bdc06a725c71235, 0xc19bf174cf692694,
		0xe49b69c19ef14ad2, 0xefbe4786384f25e3, 0x0fc19dc68b8cd5b5, 0x240ca1cc77ac9c65,
		0x2de92c6f592b0275, 0x4a7484aa6ea6e483, 0x5cb0a9dcbd41fbd4, 0x76f988da831153b5,
		0x983e5152ee66dfab, 0xa831c66d2db43210, 0xb00327c898fb213f, 0xbf597fc7beef0ee4,
		0xc6e00bf33da88fc2, 0xd5a79147930aa725, 0x06ca6351e003826f, 0x142929670a0e6e70,
		0x27b70a8546d22ffc, 0x2e1b21385c26c926, 0x4d2c6dfc5ac42aed, 0x53380d139d95b3df,
		0x650a73548baf63de, 0x766a0abb3c77b2a8, 0x81c2c92e47edaee6, 0x92722c851482353b,
		0xa2bfe8a14cf10364, 0xa81a664bbc423001, 0xc24b8b70d0f89791, 0xc76c51a30654be30,
		0xd192e819d6ef5218, 0xd69906245565a910, 0xf40e35855771202a, 0x106aa07032bbd1b8,
		0x19a4c116b8d2d0c8, 0x1e376c085141ab53, 0x2748774cdf8eeb99, 0x34b0bcb5e19b48a8,
		0x391c0cb3c5c95a63, 0x4ed8aa4ae3418acb, 0x5b9cca4f7763e373, 0x682e6ff3d6b2b8a3,
		0x748f82ee5defb2fc, 0x78a5636f43172f60, 0x84c87814a1f0ab72, 0x8cc702081a6439ec,
		0x90befffa23631e28, 0xa4506cebde82bde9, 0xbef9a3f7b2c67915, 0xc67178f2e372532b,
		0xca273eceea26619c, 0xd186b8c721c0c207, 0xeada7dd6cde0eb1e, 0xf57d4f7fee6ed178,
		0x06f067aa72176fba, 0x0a637dc5a2c898a6, 0x113f9804bef90dae, 0x1b710b35131c471b,
		0x28db77f523047d84, 0x32caab7b40c72493, 0x3c9ebe0a15c9bebc, 0x431d67c49c100d4c,
		0x4cc5d4becb3e42b6, 0x597f299cfc657e2a, 0x5fcb6fab3ad6faec, 0x6c44198c4a475817,
	}
	h0 := uint64(0xcbbb9d5dc1059ed8)
	h1 := uint64(0x629a292a367cd507)
	h2 := uint64(0x9159015a3070dd17)
	h3 := uint64(0x152fecd8f70e5939)
	h4 := uint64(0x67332667ffc00b31)
	h5 := uint64(0x8eb44a8768581511)
	h6 := uint64(0xdb0c2e0d64f98fa7)
	h7 := uint64(0x47b5481dbefa4fa4)

	padded := make([]byte, 0, len(msg)+144)
	padded = append(padded, msg...)
	padded = append(padded, 0x80)
	for len(padded)%128 != 112 {
		padded = append(padded, 0)
	}
	bits := uint64(len(msg)) * 8
	var length [16]byte
	for i := 0; i < 8; i++ {
		length[15-i] = byte(bits >> (8 * i))
	}
	padded = append(padded, length[:]...)

	rotr := func(x uint64, n uint) uint64 { return (x >> n) | (x << (64 - n)) }
	for off := 0; off < len(padded); off += 128 {
		block := padded[off : off+128]
		var w [80]uint64
		for i := 0; i < 16; i++ {
			p := block[i*8 : i*8+8]
			w[i] = uint64(p[0])<<56 | uint64(p[1])<<48 | uint64(p[2])<<40 | uint64(p[3])<<32 |
				uint64(p[4])<<24 | uint64(p[5])<<16 | uint64(p[6])<<8 | uint64(p[7])
		}
		for i := 16; i < 80; i++ {
			x := w[i-15]
			s0 := rotr(x, 1) ^ rotr(x, 8) ^ (x >> 7)
			y := w[i-2]
			s1 := rotr(y, 19) ^ rotr(y, 61) ^ (y >> 6)
			w[i] = w[i-16] + s0 + w[i-7] + s1
		}
		a, b, c, d, e, f, g, h := h0, h1, h2, h3, h4, h5, h6, h7
		for i := 0; i < 80; i++ {
			s1 := rotr(e, 14) ^ rotr(e, 18) ^ rotr(e, 41)
			ch := (e & f) ^ (^e & g)
			t1 := h + s1 + ch + k[i] + w[i]
			s0 := rotr(a, 28) ^ rotr(a, 34) ^ rotr(a, 39)
			maj := (a & b) ^ (a & c) ^ (b & c)
			t2 := s0 + maj
			h = g
			g = f
			f = e
			e = d + t1
			d = c
			c = b
			b = a
			a = t1 + t2
		}
		h0 += a
		h1 += b
		h2 += c
		h3 += d
		h4 += e
		h5 += f
		h6 += g
		h7 += h
	}
	words := [8]uint64{h0, h1, h2, h3, h4, h5, h6, h7}
	var out [48]byte
	for i := 0; i < 6; i++ {
		for j := 0; j < 8; j++ {
			out[i*8+j] = byte(words[i] >> uint(56-8*j))
		}
	}
	return out
}
