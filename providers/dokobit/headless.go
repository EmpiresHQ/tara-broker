package dokobit

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// The headless Dokobit binding's fixed declarations.
const (
	headlessOrigin              = "https://id.dokobit.com"
	headlessConfigRoute         = "dokobit-headless-config"
	headlessStartRoute          = "dokobit-headless-start"
	headlessStatusRoute         = "dokobit-headless-status"
	headlessCardChallengeRoute  = "dokobit-headless-card-challenge"
	headlessCardLoginRoute      = "dokobit-headless-card-login"
	headlessPollEvery           = 3 * time.Second
	maxHeadlessHTML             = 1 << 20
	maxHeadlessArgBytes         = 256
	maxHeadlessCardTokenBytes   = 64 << 10
	headlessCardSecretLength    = 64
	headlessCardAttributeName   = "data-web-e-id-config"
	headlessCardChallengeSuffix = "/web-eid/challenge"
	headlessCardLoginSuffix     = "/web-eid/login"
)

// The fixed failures of the headless Dokobit binding. Every message is
// written here: no token, session, control code, personal code, nonce,
// certificate, signature or portal text ever stands in one.
var (
	errHeadlessNoContext      = errors.New("dokobit: operation without a context")
	errHeadlessNoRuntime      = errors.New("dokobit: the attempt has no runtime")
	errHeadlessNoPortalIO     = errors.New("dokobit: the portal has no portal IO")
	errHeadlessForeignOffer   = errors.New("dokobit: the offer is not this binding's")
	errHeadlessBadOffer       = errors.New("dokobit: the offer is not a verified headless Dokobit method")
	errHeadlessBadConfig      = errors.New("dokobit: the portal configuration is incomplete")
	errHeadlessNoSessionToken = errors.New("dokobit: the mint answer has no session token")
	errHeadlessBadStart       = errors.New("dokobit: the start is not for the headless Dokobit binding")
	errHeadlessNoInput        = errors.New("dokobit: the saved personal code is missing or malformed")
	errHeadlessConfigDiv      = errors.New("dokobit: the form config has no identity config div")
	errHeadlessConfigShape    = errors.New("dokobit: the form config is not the measured shape")
	errHeadlessControlCode    = errors.New("dokobit: the start answer has no valid control code")
	errHeadlessBadAnswer      = errors.New("dokobit: the Dokobit answer was not understood")
	errHeadlessRejected       = errors.New("dokobit: the login was refused")
	errHeadlessExpired        = errors.New("dokobit: the login timed out")
	errHeadlessNoSecret       = errors.New("dokobit: the status answer has no opaque secret token")
	errHeadlessBadProof       = errors.New("dokobit: the proof is not one return token")
	errHeadlessCardNonce      = errors.New("dokobit: the card challenge answer has no usable nonce")
	errHeadlessCardProof      = errors.New("dokobit: the ID card proof was not accepted")
	errHeadlessCardSecret     = errors.New("dokobit: the card login answer has no opaque secret token")
	errHeadlessCardFinish     = errors.New("dokobit: the card finish answer was not accepted")
)

func headlessSupports(methods []authn.Method, want authn.Method) bool {
	for _, m := range methods {
		if m == want {
			return true
		}
	}
	return false
}

// headlessConfigFieldsValid checks the portal-supplied route keys, finish
// field, locale and config check of the headless binding. The widget frame
// fields are not used by this binding. A local card needs a canonical portal
// origin and its own finish route key.
func headlessConfigFieldsValid(key string, cfg Portal) bool {
	if !validRouteKey(key) || !validRouteKey(cfg.Mint) || !validRouteKey(cfg.Finish) || cfg.Mint == cfg.Finish {
		return false
	}
	if !validFieldName(cfg.ReturnField) || !validLocale(cfg.Locale) || cfg.Check == nil {
		return false
	}
	if !headlessSupports(cfg.Methods, authn.MethodSmartIDCode) {
		return false
	}
	if headlessSupports(cfg.Methods, authn.MethodIDCard) {
		if !validRouteKey(cfg.CardFinish) || cfg.CardFinish == cfg.Mint || cfg.CardFinish == cfg.Finish {
			return false
		}
		origin, ok := canonicalFrameOrigin(cfg.Origin)
		if !ok || origin == headlessOrigin {
			return false
		}
	}
	return true
}

// headlessProvider is one portal's immutable headless Dokobit binding. It
// holds no state between attempts.
type headlessProvider struct {
	key   string
	cfg   Portal
	valid bool
	card  bool
}

var _ authn.Provider = headlessProvider{}

func (p headlessProvider) ID() string { return providerID }

// Offers lists what this tenant has verified for the headless path: classic
// Smart-ID with the stored personal code on the compare surface, and, when
// configured, the local ID card with no input and no surface.
func (p headlessProvider) Offers() []authn.Offer {
	if !p.valid {
		return nil
	}
	offers := []authn.Offer{{
		Binding:    p.key,
		Provider:   providerID,
		Method:     authn.MethodSmartIDCode,
		Input:      authn.InputPersonalCode,
		Surface:    authn.SurfaceCompare,
		StoredPush: true,
	}}
	if p.card {
		offers = append(offers, p.cardOffer())
	}
	return offers
}

func (p headlessProvider) cardOffer() authn.Offer {
	return authn.Offer{
		Binding:   p.key,
		Provider:  providerID,
		Method:    authn.MethodIDCard,
		Input:     authn.InputNone,
		Surface:   authn.SurfaceNone,
		LocalCard: true,
	}
}

func (p headlessProvider) offerError(o authn.Offer) error {
	if o.Binding != p.key || o.Provider != providerID {
		return errHeadlessForeignOffer
	}
	switch o.Method {
	case authn.MethodSmartIDCode:
		if o.Input != authn.InputPersonalCode || o.Surface != authn.SurfaceCompare ||
			!o.StoredPush || o.LocalCard || len(o.Choices) != 0 {
			return errHeadlessBadOffer
		}
	case authn.MethodIDCard:
		if !p.card || o.Input != authn.InputNone || o.Surface != authn.SurfaceNone ||
			o.StoredPush || !o.LocalCard || len(o.Choices) != 0 {
			return errHeadlessBadOffer
		}
	default:
		return errHeadlessBadOffer
	}
	return nil
}

// LocalCardOffer exposes the local ID card to the core adapter when the
// portal configured it.
func (p headlessProvider) LocalCardOffer() (authn.Offer, bool) {
	if !p.valid || !p.card {
		return authn.Offer{}, false
	}
	return p.cardOffer(), true
}

// LocalCardOrigin is the portal origin the card proof signs over.
func (p headlessProvider) LocalCardOrigin() string {
	if !p.valid || !p.card {
		return ""
	}
	return p.cfg.Origin
}

// LocalCardRouteOrigin is the Dokobit origin that hosts the card routes.
func (p headlessProvider) LocalCardRouteOrigin() string {
	if !p.valid || !p.card {
		return ""
	}
	return headlessOrigin
}

// LocalCardRoutes are the two measured Web eID routes on the Dokobit origin.
func (p headlessProvider) LocalCardRoutes() []authn.Route {
	if !p.valid || !p.card {
		return nil
	}
	return []authn.Route{
		{Key: headlessCardChallengeRoute, Method: "GET", Path: "/api/authentication/{token}" + headlessCardChallengeSuffix},
		{Key: headlessCardLoginRoute, Method: "POST", Path: "/api/authentication/{token}" + headlessCardLoginSuffix},
	}
}

// Headless returns the headless Dokobit binding for one portal (contracts
// section 6, binding key dokobit-headless): plain HTTP on the attempt's jar,
// no browser and no widget. It declares the measured templated provider routes
// on the exact Dokobit origin, with the local card routes present beside the
// classic Smart-ID ones.
func Headless(key string, cfg Portal) authn.Binding {
	copied := cfg
	copied.Methods = append([]authn.Method(nil), cfg.Methods...)
	if origin, ok := canonicalFrameOrigin(copied.Origin); ok {
		copied.Origin = origin
	}
	valid := headlessConfigFieldsValid(key, copied)
	card := valid && headlessSupports(copied.Methods, authn.MethodIDCard)
	p := headlessProvider{
		key:   key,
		cfg:   copied,
		valid: valid,
		card:  card,
	}
	allowed := []authn.Method{authn.MethodSmartIDCode}
	if card {
		allowed = append(allowed, authn.MethodIDCard)
	}
	return authn.Binding{
		Key:      key,
		Provider: p,
		Allowed:  allowed,
		ProviderRoutes: []authn.OriginRule{{Origin: headlessOrigin, Routes: []authn.Route{
			{Key: headlessConfigRoute, Method: "GET", Path: "/auth/{token}", HTML: true},
			{Key: headlessStartRoute, Method: "POST", Path: "/api/authentication/{token}/smartid"},
			{Key: headlessStatusRoute, Method: "GET", Path: "/api/authentication/{token}/smartid/status"},
			{Key: headlessCardChallengeRoute, Method: "GET", Path: "/api/authentication/{token}" + headlessCardChallengeSuffix},
			{Key: headlessCardLoginRoute, Method: "POST", Path: "/api/authentication/{token}" + headlessCardLoginSuffix},
		}}},
		Prepare:  p.prepare,
		Finalize: p.finalize,
	}
}

// prepare runs the portal's config check and then its declared mint operation
// with no body, returning the minted session token with no browser state.
func (p headlessProvider) prepare(ctx context.Context, pio authn.PortalIO, offer authn.Offer) (authn.Start, error) {
	if ctx == nil {
		return authn.Start{}, errHeadlessNoContext
	}
	if err := ctx.Err(); err != nil {
		return authn.Start{}, err
	}
	if pio == nil {
		return authn.Start{}, errHeadlessNoPortalIO
	}
	if err := p.offerError(offer); err != nil {
		return authn.Start{}, err
	}
	if !p.valid {
		return authn.Start{}, errHeadlessBadConfig
	}
	if err := p.cfg.Check(ctx, pio); err != nil {
		return authn.Start{}, err
	}
	if err := ctx.Err(); err != nil {
		return authn.Start{}, err
	}
	var mint struct {
		SessionToken string `json:"sessionToken"`
	}
	if err := pio.JSON(ctx, p.cfg.Mint, nil, &mint); err != nil {
		return authn.Start{}, err
	}
	if !validRouteToken(mint.SessionToken) {
		return authn.Start{}, errHeadlessNoSessionToken
	}
	return authn.Start{SessionToken: mint.SessionToken}, nil
}

// Run drives one headless classic Smart-ID attempt on the attempt's jar with
// no browser: form config, one form-urlencoded start with the stored personal
// code, the four-digit control code on the compare surface, then status polls
// on the injected clock until approval or a fixed refusal. It never asks for
// the card helper, launches a browser or retries the start.
func (p headlessProvider) Run(ctx context.Context, rt authn.Runtime, offer authn.Offer, start authn.Start) (authn.Proof, error) {
	if ctx == nil {
		return authn.Proof{}, errHeadlessNoContext
	}
	if err := ctx.Err(); err != nil {
		return authn.Proof{}, err
	}
	if rt == nil {
		return authn.Proof{}, errHeadlessNoRuntime
	}
	if err := p.offerError(offer); err != nil {
		return authn.Proof{}, err
	}
	if !p.valid {
		return authn.Proof{}, errHeadlessBadConfig
	}
	if start.Redirect != "" || start.State != "" {
		return authn.Proof{}, errHeadlessBadStart
	}
	if !validRouteToken(start.SessionToken) {
		return authn.Proof{}, errHeadlessNoSessionToken
	}
	token := start.SessionToken
	if offer.Method == authn.MethodIDCard {
		return p.runCard(ctx, rt, start)
	}

	in, err := rt.Inputs(ctx)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return authn.Proof{}, errHeadlessExpired
		}
		return authn.Proof{}, err
	}
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return authn.Proof{}, errHeadlessExpired
		}
		return authn.Proof{}, err
	}
	if !validPersonalCode(in.IDCode) {
		return authn.Proof{}, errHeadlessNoInput
	}

	if err := p.fetchFormConfig(ctx, rt, token); err != nil {
		return authn.Proof{}, err
	}
	code, err := p.startSmartID(ctx, rt, token, in.IDCode)
	if err != nil {
		return authn.Proof{}, err
	}
	if err := rt.Show(authn.Prompt{Surface: authn.SurfaceCompare, ControlCode: code}); err != nil {
		return authn.Proof{}, err
	}
	secret, err := p.pollStatus(ctx, rt, token)
	if err != nil {
		return authn.Proof{}, err
	}
	return authn.Proof{Kind: authn.ReturnToken, ReturnToken: secret}, nil
}

// runCard drives one local ID card attempt: card form config, challenge,
// exactly one portal-origin proof through the runtime signer, the base64
// Web eID token login and the checked portal finish.
func (p headlessProvider) runCard(ctx context.Context, rt authn.Runtime, start authn.Start) (authn.Proof, error) {
	token := start.SessionToken
	if err := p.fetchCardFormConfig(ctx, rt, token); err != nil {
		return authn.Proof{}, err
	}
	nonce, err := p.fetchCardChallenge(ctx, rt, token)
	if err != nil {
		return authn.Proof{}, err
	}
	cardProof, err := rt.CardProof(ctx, nonce)
	if err != nil {
		if ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return authn.Proof{}, errHeadlessExpired
			}
			return authn.Proof{}, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return authn.Proof{}, errHeadlessExpired
		}
		return authn.Proof{}, errHeadlessCardProof
	}
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return authn.Proof{}, errHeadlessExpired
		}
		return authn.Proof{}, err
	}
	if err := authn.ValidateWebEIDToken(cardProof); err != nil {
		return authn.Proof{}, errHeadlessCardProof
	}
	secret, err := p.cardLogin(ctx, rt, token, cardProof)
	if err != nil {
		return authn.Proof{}, err
	}
	if err := p.cardFinish(ctx, rt, secret); err != nil {
		return authn.Proof{}, err
	}
	return authn.Proof{Kind: authn.SessionInJar}, nil
}

// fetchCardFormConfig reads the Dokobit form config for the card and validates
// the measured shape: smartcard is supported and the Web eID attribute names
// exactly the challenge and login paths for the minted token.
func (p headlessProvider) fetchCardFormConfig(ctx context.Context, rt authn.Runtime, token string) error {
	reply, err := rt.Request(ctx, authn.Request{
		Route:    headlessConfigRoute,
		URL:      headlessOrigin,
		PathArgs: map[string]string{"token": token},
		Query:    url.Values{"locale": {"et"}, "version": {"2"}},
		Header: map[string]string{
			"X-Requested-With": "XMLHttpRequest",
			"Origin":           p.cfg.Origin,
		},
	})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return errHeadlessExpired
		}
		return err
	}
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return errHeadlessExpired
		}
		return err
	}
	if reply.Status != 200 {
		return errHeadlessBadAnswer
	}
	if len(reply.Body) == 0 || len(reply.Body) > maxHeadlessHTML {
		return errHeadlessConfigShape
	}
	attrs, err := parseIdentityConfigDiv(reply.Body)
	if err != nil {
		return err
	}
	rawMethods, ok := attrs["data-supported-methods"]
	if !ok {
		return errHeadlessConfigShape
	}
	var methods []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(rawMethods), &methods); err != nil {
		return errHeadlessConfigShape
	}
	supported := false
	for _, m := range methods {
		if m.ID == "smartcard" {
			supported = true
			break
		}
	}
	if !supported {
		return errHeadlessConfigShape
	}
	rawWebEID, ok := attrs[headlessCardAttributeName]
	if !ok {
		return errHeadlessConfigShape
	}
	var webEID struct {
		LoginURL     string `json:"loginUrl"`
		ChallengeURL string `json:"challengeUrl"`
	}
	if err := json.Unmarshal([]byte(rawWebEID), &webEID); err != nil {
		return errHeadlessConfigShape
	}
	if webEID.ChallengeURL != "/api/authentication/"+token+headlessCardChallengeSuffix ||
		webEID.LoginURL != "/api/authentication/"+token+headlessCardLoginSuffix {
		return errHeadlessConfigShape
	}
	return nil
}

// fetchCardChallenge reads the one Web eID challenge nonce, validating the
// measured answer before the signer can receive it.
func (p headlessProvider) fetchCardChallenge(ctx context.Context, rt authn.Runtime, token string) (string, error) {
	reply, err := rt.Request(ctx, authn.Request{
		Route:    headlessCardChallengeRoute,
		URL:      headlessOrigin,
		PathArgs: map[string]string{"token": token},
		Query:    url.Values{"locale": {"et"}},
		Header: map[string]string{
			"X-Requested-With": "XMLHttpRequest",
			"Origin":           p.cfg.Origin,
		},
	})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return "", errHeadlessExpired
		}
		return "", err
	}
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return "", errHeadlessExpired
		}
		return "", err
	}
	if reply.Status != 200 {
		return "", errHeadlessBadAnswer
	}
	var answer struct {
		Status string `json:"status"`
		Nonce  string `json:"nonce"`
	}
	if err := json.Unmarshal(reply.Body, &answer); err != nil {
		return "", errHeadlessBadAnswer
	}
	if answer.Status == "error" {
		return "", errHeadlessRejected
	}
	if answer.Status != "ok" {
		return "", errHeadlessBadAnswer
	}
	if !authn.ValidCardNonce(answer.Nonce) {
		return "", errHeadlessCardNonce
	}
	return answer.Nonce, nil
}

// cardLogin posts the one Web eID token as a standard-base64 JSON string and
// returns the opaque secret token only when the measured answer carries it.
func (p headlessProvider) cardLogin(ctx context.Context, rt authn.Runtime, token string, proof authn.WebEIDToken) (string, error) {
	rawToken, err := json.Marshal(proof)
	if err != nil || len(rawToken) == 0 {
		return "", errHeadlessCardProof
	}
	body, err := json.Marshal(struct {
		AuthToken string `json:"authToken"`
	}{AuthToken: base64.StdEncoding.EncodeToString(rawToken)})
	if err != nil || len(body) > maxHeadlessCardTokenBytes {
		return "", errHeadlessCardProof
	}
	reply, err := rt.Request(ctx, authn.Request{
		Route:    headlessCardLoginRoute,
		URL:      headlessOrigin,
		PathArgs: map[string]string{"token": token},
		Query:    url.Values{"locale": {"et"}},
		Header: map[string]string{
			"X-Requested-With": "XMLHttpRequest",
			"Origin":           p.cfg.Origin,
			"Content-Type":     "application/json",
		},
		Body: body,
	})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return "", errHeadlessExpired
		}
		return "", err
	}
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return "", errHeadlessExpired
		}
		return "", err
	}
	if reply.Status != 200 {
		return "", errHeadlessBadAnswer
	}
	var answer struct {
		Status      string `json:"status"`
		SecretToken string `json:"secretToken"`
	}
	if err := json.Unmarshal(reply.Body, &answer); err != nil {
		return "", errHeadlessBadAnswer
	}
	if answer.Status == "error" {
		return "", errHeadlessRejected
	}
	if answer.Status != "ok" {
		return "", errHeadlessBadAnswer
	}
	if !validCardSecret(answer.SecretToken) || answer.SecretToken == token {
		return "", errHeadlessCardSecret
	}
	return answer.SecretToken, nil
}

// cardFinish submits the secret token to the card's own finish route and
// requires the measured JSON object with all three card keys.
func (p headlessProvider) cardFinish(ctx context.Context, rt authn.Runtime, secret string) error {
	body := map[string]string{
		p.cfg.ReturnField: secret,
		"locale":          p.cfg.Locale,
	}
	var raw map[string]json.RawMessage
	if err := rt.JSON(ctx, p.cfg.CardFinish, body, &raw); err != nil {
		if ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return errHeadlessExpired
			}
			return ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return errHeadlessExpired
		}
		return errHeadlessCardFinish
	}
	if raw == nil {
		return errHeadlessCardFinish
	}
	for _, key := range []string{"expiration", "subject", "userClaim"} {
		value, ok := raw[key]
		if !ok || len(value) == 0 || string(value) == "null" {
			return errHeadlessCardFinish
		}
	}
	return nil
}

// fetchFormConfig reads the Dokobit form config and validates the measured
// shape before any start: the smartid method is supported, the form action is
// exactly the declared start path for this token, and the status URL is
// exactly the declared status path for this token.
func (p headlessProvider) fetchFormConfig(ctx context.Context, rt authn.Runtime, token string) error {
	reply, err := rt.Request(ctx, authn.Request{
		Route:    headlessConfigRoute,
		URL:      headlessOrigin,
		PathArgs: map[string]string{"token": token},
		Query:    url.Values{"locale": {"et"}, "version": {"2"}},
		Header:   map[string]string{"X-Requested-With": "XMLHttpRequest"},
	})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return errHeadlessExpired
		}
		return err
	}
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return errHeadlessExpired
		}
		return err
	}
	if reply.Status < 200 || reply.Status >= 300 {
		return errHeadlessBadAnswer
	}
	if len(reply.Body) == 0 || len(reply.Body) > maxHeadlessHTML {
		return errHeadlessConfigShape
	}
	attrs, err := parseIdentityConfigDiv(reply.Body)
	if err != nil {
		return err
	}
	rawMethods, ok := attrs["data-supported-methods"]
	if !ok {
		return errHeadlessConfigShape
	}
	// Live shape (owner login 2026-12-20): objects with an id, not strings.
	var methods []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(rawMethods), &methods); err != nil {
		return errHeadlessConfigShape
	}
	supported := false
	for _, m := range methods {
		if m.ID == "smartid" {
			supported = true
			break
		}
	}
	if !supported {
		return errHeadlessConfigShape
	}
	rawForm, ok := attrs["data-smart-id-form"]
	if !ok {
		return errHeadlessConfigShape
	}
	var form struct {
		Fields map[string]json.RawMessage `json:"fields"`
		Method string                     `json:"method"`
		Action string                     `json:"action"`
	}
	if err := json.Unmarshal([]byte(rawForm), &form); err != nil {
		return errHeadlessConfigShape
	}
	if form.Method != "POST" {
		return errHeadlessConfigShape
	}
	if _, ok := form.Fields["codeSmartid"]; !ok {
		return errHeadlessConfigShape
	}
	if _, ok := form.Fields["countrySmartid"]; !ok {
		return errHeadlessConfigShape
	}
	if form.Action != "/api/authentication/"+token+"/smartid" {
		return errHeadlessConfigShape
	}
	statusURL, ok := attrs["data-smart-id-status-url"]
	if !ok || statusURL != "/api/authentication/"+token+"/smartid/status" {
		return errHeadlessConfigShape
	}
	return nil
}

// startSmartID sends the one form-urlencoded classic Smart-ID start with the
// stored personal code and returns the four-digit control code, keeping a
// leading zero. It never retries and never reads portal text beyond the code.
func (p headlessProvider) startSmartID(ctx context.Context, rt authn.Runtime, token, personalCode string) (string, error) {
	form := url.Values{"codeSmartid": {personalCode}, "countrySmartid": {"ee"}}
	reply, err := rt.Request(ctx, authn.Request{
		Route:    headlessStartRoute,
		URL:      headlessOrigin,
		PathArgs: map[string]string{"token": token},
		Header: map[string]string{
			"X-Requested-With": "XMLHttpRequest",
			"Content-Type":     "application/x-www-form-urlencoded",
		},
		Body: []byte(form.Encode()),
	})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return "", errHeadlessExpired
		}
		return "", err
	}
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return "", errHeadlessExpired
		}
		return "", err
	}
	if reply.Status < 200 || reply.Status >= 300 {
		return "", errHeadlessBadAnswer
	}
	var answer struct {
		Status      string `json:"status"`
		ControlCode string `json:"control_code"`
	}
	if err := json.Unmarshal(reply.Body, &answer); err != nil {
		return "", errHeadlessBadAnswer
	}
	if answer.Status != "ok" {
		return "", errHeadlessBadAnswer
	}
	if !validComparisonCode(answer.ControlCode) {
		return "", errHeadlessControlCode
	}
	return answer.ControlCode, nil
}

// pollStatus waits one poll interval on the injected clock and then reads the
// declared status URL until approval, refusal or a fixed failure. A refusal
// message is never read or surfaced.
func (p headlessProvider) pollStatus(ctx context.Context, rt authn.Runtime, token string) (string, error) {
	for {
		if err := rt.Wait(ctx, headlessPollEvery); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return "", errHeadlessExpired
			}
			return "", err
		}
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return "", errHeadlessExpired
			}
			return "", err
		}
		reply, err := rt.Request(ctx, authn.Request{
			Route:    headlessStatusRoute,
			URL:      headlessOrigin,
			PathArgs: map[string]string{"token": token},
			Header:   map[string]string{"X-Requested-With": "XMLHttpRequest"},
		})
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return "", errHeadlessExpired
			}
			return "", err
		}
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return "", errHeadlessExpired
			}
			return "", err
		}
		if reply.Status < 200 || reply.Status >= 300 {
			return "", errHeadlessBadAnswer
		}
		var answer struct {
			Status      string `json:"status"`
			SecretToken string `json:"secretToken"`
		}
		if err := json.Unmarshal(reply.Body, &answer); err != nil {
			return "", errHeadlessBadAnswer
		}
		switch answer.Status {
		case "waiting":
			continue
		case "ok":
			if !validOpaque(answer.SecretToken) || answer.SecretToken == token {
				return "", errHeadlessNoSecret
			}
			return answer.SecretToken, nil
		case "error":
			return "", errHeadlessRejected
		default:
			return "", errHeadlessBadAnswer
		}
	}
}

// finalize submits the one opaque secret token to the portal's declared finish
// route on the same attempt jar, with the declared field and locale. The
// finish answer is status-only: the runtime accepts its empty 200 body without
// decoding it, while transport and status failures are preserved.
func (p headlessProvider) finalize(ctx context.Context, pio authn.PortalIO, proof authn.Proof) error {
	if ctx == nil {
		return errHeadlessNoContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if pio == nil {
		return errHeadlessNoPortalIO
	}
	if !p.valid {
		return errHeadlessBadConfig
	}
	if proof.Kind == authn.SessionInJar && p.card {
		if err := authn.ValidateProof(proof); err != nil {
			return errHeadlessBadProof
		}
		return nil
	}
	if proof.Kind != authn.ReturnToken {
		return errHeadlessBadProof
	}
	if err := authn.ValidateProof(proof); err != nil {
		return errHeadlessBadProof
	}
	if !validOpaque(proof.ReturnToken) {
		return errHeadlessBadProof
	}
	body := map[string]string{
		p.cfg.ReturnField: proof.ReturnToken,
		"locale":          p.cfg.Locale,
	}
	return pio.JSON(ctx, p.cfg.Finish, body, nil)
}

// validRouteToken reports whether s may stand as the session token of a
// templated Dokobit route segment: bounded, unreserved characters only, and
// no dot or embedded dot-dot.
func validRouteToken(s string) bool {
	if s == "" || len(s) > maxHeadlessArgBytes || s == "." || s == ".." || strings.Contains(s, "..") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '.', c == '_', c == '~', c == '-':
		default:
			return false
		}
	}
	return true
}

// validCardSecret reports whether s is the measured 64-character opaque
// secret token.
func validCardSecret(s string) bool {
	return len(s) == headlessCardSecretLength && validOpaque(s)
}

// validPersonalCode reports whether s is one Estonian personal code: eleven
// ASCII digits, leading zeroes preserved.
func validPersonalCode(s string) bool {
	if len(s) != 11 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// validComparisonCode reports whether code is exactly four ASCII digits. A
// leading zero is preserved: "0439" is a valid comparison code.
func validComparisonCode(code string) bool {
	if len(code) != 4 {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}

// parseIdentityConfigDiv finds the single div with id dokobit-identity-config
// and returns its unescaped attributes. It scans real HTML elements only:
// comments, declarations and raw text elements such as script and style are
// skipped, and every byte offset refers to the original body, so unrelated
// Unicode content never shifts a match. Only that div is read; the rest of
// the page is ignored. The attribute parser handles double, single and
// unquoted values and rejects malformed tags.
func parseIdentityConfigDiv(body []byte) (map[string]string, error) {
	n := len(body)
	for i := 0; i < n; {
		rel := bytes.IndexByte(body[i:], '<')
		if rel < 0 {
			break
		}
		pos := i + rel
		if bytes.HasPrefix(body[pos:], []byte("<!--")) {
			end := bytes.Index(body[pos+4:], []byte("-->"))
			if end < 0 {
				return nil, errHeadlessConfigDiv
			}
			i = pos + 4 + end + 3
			continue
		}
		if pos+1 < n && (body[pos+1] == '!' || body[pos+1] == '?') {
			gt := bytes.IndexByte(body[pos:], '>')
			if gt < 0 {
				return nil, errHeadlessConfigDiv
			}
			i = pos + gt + 1
			continue
		}
		if pos+1 >= n || !isTagNameByte(body[pos+1]) {
			i = pos + 1
			continue
		}
		nameStart := pos + 1
		j := nameStart
		for j < n && isTagNameByte(body[j]) {
			j++
		}
		if j < n && !isHTMLSpace(body[j]) && body[j] != '/' && body[j] != '>' {
			i = pos + 1
			continue
		}
		name := strings.ToLower(string(body[nameStart:j]))
		attrs, next, ok := parseHTMLAttributes(body, j)
		if !ok {
			return nil, errHeadlessConfigShape
		}
		switch name {
		case "script", "style", "textarea", "title":
			closePos := indexClosingTagFold(body, next, name)
			if closePos < 0 {
				return nil, errHeadlessConfigDiv
			}
			gt := bytes.IndexByte(body[closePos:], '>')
			if gt < 0 {
				return nil, errHeadlessConfigDiv
			}
			i = closePos + gt + 1
			continue
		case "div":
			if id, has := attrs["id"]; has && id == "dokobit-identity-config" {
				return attrs, nil
			}
		}
		i = next
	}
	return nil, errHeadlessConfigDiv
}

// isTagNameByte reports whether c may stand in an element name.
func isTagNameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-'
}

// indexClosingTagFold finds the closing tag </name followed by space, '/' or
// '>' at or after start, comparing the element name ASCII case-insensitively.
func indexClosingTagFold(body []byte, start int, name string) int {
	needleLen := 2 + len(name)
	for i := start; i+needleLen <= len(body); i++ {
		if body[i] != '<' || body[i+1] != '/' {
			continue
		}
		match := true
		for k := 0; k < len(name); k++ {
			if lowerASCII(body[i+2+k]) != name[k] {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		if i+needleLen == len(body) {
			return i
		}
		c := body[i+needleLen]
		if isHTMLSpace(c) || c == '>' || c == '/' {
			return i
		}
	}
	return -1
}

func lowerASCII(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

func isHTMLSpace(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\f':
		return true
	}
	return false
}

// unescapeAttribute resolves the HTML entities a quoted attribute value may
// carry. Unknown or malformed entities stay literal: the attribute is then
// refused by the JSON shape check rather than guessed at.
func unescapeAttribute(s string) string {
	if !strings.Contains(s, "&") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] != '&' {
			b.WriteByte(s[i])
			i++
			continue
		}
		end := strings.IndexByte(s[i:], ';')
		if end <= 0 || end > 12 {
			b.WriteByte(s[i])
			i++
			continue
		}
		entity := s[i+1 : i+end]
		if decoded, ok := decodeEntity(entity); ok {
			b.WriteString(decoded)
			i += end + 1
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// decodeEntity decodes one named or numeric HTML entity body without its
// surrounding ampersand and semicolon.
func decodeEntity(entity string) (string, bool) {
	switch entity {
	case "quot":
		return `"`, true
	case "apos", "#39":
		return `'`, true
	case "amp":
		return "&", true
	case "lt":
		return "<", true
	case "gt":
		return ">", true
	}
	base := 0
	digits := ""
	switch {
	case strings.HasPrefix(entity, "#x"), strings.HasPrefix(entity, "#X"):
		base = 16
		digits = entity[2:]
	case strings.HasPrefix(entity, "#"):
		base = 10
		digits = entity[1:]
	default:
		return "", false
	}
	if digits == "" || len(digits) > 8 {
		return "", false
	}
	var r rune
	for i := 0; i < len(digits); i++ {
		c := digits[i]
		var d int
		switch {
		case c >= '0' && c <= '9':
			d = int(c - '0')
		case base == 16 && c >= 'a' && c <= 'f':
			d = int(c-'a') + 10
		case base == 16 && c >= 'A' && c <= 'F':
			d = int(c-'A') + 10
		default:
			return "", false
		}
		r = r*rune(base) + rune(d)
	}
	if r <= 0 || r > 0x10ffff {
		return "", false
	}
	return string(r), true
}

// parseHTMLAttributes parses attributes from i up to the closing '>' of one
// tag and returns them lower-cased with unescaped values, plus the index
// after the closing '>'.
func parseHTMLAttributes(body []byte, i int) (map[string]string, int, bool) {
	attrs := make(map[string]string)
	n := len(body)
	for {
		for i < n && isHTMLSpace(body[i]) {
			i++
		}
		if i >= n {
			return nil, 0, false
		}
		if body[i] == '>' {
			return attrs, i + 1, true
		}
		if body[i] == '/' {
			i++
			continue
		}
		start := i
		for i < n {
			c := body[i]
			if isHTMLSpace(c) || c == '=' || c == '>' || c == '/' {
				break
			}
			i++
		}
		if i == start {
			return nil, 0, false
		}
		name := strings.ToLower(string(body[start:i]))
		for i < n && isHTMLSpace(body[i]) {
			i++
		}
		value := ""
		if i < n && body[i] == '=' {
			i++
			for i < n && isHTMLSpace(body[i]) {
				i++
			}
			if i >= n {
				return nil, 0, false
			}
			if body[i] == '"' || body[i] == '\'' {
				quote := body[i]
				i++
				vstart := i
				for i < n && body[i] != quote {
					i++
				}
				if i >= n {
					return nil, 0, false
				}
				value = string(body[vstart:i])
				i++
			} else {
				vstart := i
				for i < n && !isHTMLSpace(body[i]) && body[i] != '>' {
					i++
				}
				value = string(body[vstart:i])
			}
		}
		if _, dup := attrs[name]; dup {
			return nil, 0, false
		}
		attrs[name] = unescapeAttribute(value)
	}
}
