package dokobit

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// widgetTimeout is the browser interaction deadline from the attempt's clock:
// T1 measured about 90 seconds for a Smart-ID push. The login runtime still
// clamps every launch to the attempt's five-minute deadline.
const widgetTimeout = 90 * time.Second

// Portal is the configuration one portal supplies for a Dokobit binding: the
// declared mint and finish route keys, the finish token field and locale, the
// separately approved wrapper origin and path for the embedded binding, the
// portal origin and checked card finish route for the local card, the methods
// the portal supports and the portal's own config check.
type Portal struct {
	Mint, Finish, ReturnField, Locale, FrameOrigin, FramePath string
	Origin, CardFinish                                        string
	Methods                                                   []authn.Method
	Check                                                     func(context.Context, authn.PortalIO) error
}

// Embedded returns the embedded Dokobit browser binding for one portal. It
// copies the portal configuration, offers only the verified classic widget and
// declares the separate wrapper origin so the binding cannot point a launch at
// the portal itself. Invalid configuration keeps every operation refusing and
// offers nothing, so authn.ValidateBinding refuses the binding.
func Embedded(key string, cfg Portal) authn.Binding {
	copied := cfg
	copied.Methods = append([]authn.Method(nil), cfg.Methods...)
	origin, ok := canonicalFrameOrigin(cfg.FrameOrigin)
	methods := verifiedMethods(copied.Methods)
	valid := ok && configFieldsValid(key, copied) && len(methods) > 0
	p := provider{
		key:         key,
		cfg:         copied,
		frameOrigin: origin,
		methods:     methods,
		valid:       valid,
	}
	ruleOrigin := cfg.FrameOrigin
	if ok {
		ruleOrigin = origin
	}
	return authn.Binding{
		Key:            key,
		Provider:       p,
		Allowed:        append([]authn.Method(nil), methods...),
		ProviderRoutes: []authn.OriginRule{{Origin: ruleOrigin}},
		Prepare:        p.prepare,
		Finalize:       p.finalize,
	}
}

// prepare runs the portal's own config check and then its declared mint
// operation with no body, returning the minted session token and a fresh
// opaque browser state.
func (p provider) prepare(ctx context.Context, pio authn.PortalIO, offer authn.Offer) (authn.Start, error) {
	if ctx == nil {
		return authn.Start{}, errNoContext
	}
	if err := ctx.Err(); err != nil {
		return authn.Start{}, err
	}
	if pio == nil {
		return authn.Start{}, errNoPortalIO
	}
	if err := p.offerError(offer); err != nil {
		return authn.Start{}, err
	}
	if err := p.configError(); err != nil {
		return authn.Start{}, err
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
	if !validOpaque(mint.SessionToken) {
		return authn.Start{}, errNoSessionToken
	}
	state, err := freshState()
	if err != nil {
		return authn.Start{}, errNoEntropy
	}
	return authn.Start{SessionToken: mint.SessionToken, State: state}, nil
}

// Run drives one embedded attempt. It uses Runtime.Browser alone, exactly
// once, and returns only the single opaque return token. It never asks for
// saved inputs, shows a broker comparison prompt, calls the card helper or
// retries a launch.
func (p provider) Run(ctx context.Context, rt authn.Runtime, offer authn.Offer, start authn.Start) (authn.Proof, error) {
	if ctx == nil {
		return authn.Proof{}, errNoContext
	}
	if err := ctx.Err(); err != nil {
		return authn.Proof{}, err
	}
	if rt == nil {
		return authn.Proof{}, errNoRuntime
	}
	if err := p.offerError(offer); err != nil {
		return authn.Proof{}, err
	}
	if err := p.configError(); err != nil {
		return authn.Proof{}, err
	}
	if start.Redirect != "" {
		return authn.Proof{}, errBadStart
	}
	if !validOpaque(start.SessionToken) {
		return authn.Proof{}, errNoSessionToken
	}
	if !validOpaque(start.State) {
		return authn.Proof{}, errNoState
	}
	launch := authn.BrowserLaunch{
		Origin:       p.frameOrigin,
		Path:         p.cfg.FramePath,
		SessionToken: start.SessionToken,
		State:        start.State,
		Method:       offer.Method,
		Until:        rt.Now().Add(widgetTimeout),
	}
	result, err := rt.Browser(ctx, launch)
	if err != nil {
		return authn.Proof{}, err
	}
	if err := ctx.Err(); err != nil {
		return authn.Proof{}, err
	}
	if !validOpaque(result.Challenge) || !validOpaque(result.ReturnToken) {
		return authn.Proof{}, errBadBrowserResult
	}
	if result.State != start.State {
		return authn.Proof{}, errBadBrowserResult
	}
	if result.ReturnToken == start.SessionToken {
		return authn.Proof{}, errBadBrowserResult
	}
	return authn.Proof{Kind: authn.ReturnToken, ReturnToken: result.ReturnToken}, nil
}

// finalize submits the one opaque return token to the portal's declared finish
// route on the same attempt jar, with the declared field and locale. The
// finish answer is status-only: the runtime accepts its empty 200 body without
// decoding it, while transport and status failures are preserved.
func (p provider) finalize(ctx context.Context, pio authn.PortalIO, proof authn.Proof) error {
	if ctx == nil {
		return errNoContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if pio == nil {
		return errNoPortalIO
	}
	if err := p.configError(); err != nil {
		return err
	}
	if proof.Kind != authn.ReturnToken {
		return errBadProof
	}
	if err := authn.ValidateProof(proof); err != nil {
		return errBadProof
	}
	if !validOpaque(proof.ReturnToken) {
		return errBadProof
	}
	body := map[string]string{
		p.cfg.ReturnField: proof.ReturnToken,
		"locale":          p.cfg.Locale,
	}
	return pio.JSON(ctx, p.cfg.Finish, body, nil)
}

// freshState returns one fresh opaque state binding the minted attempt to the
// one browser launch and its result.
func freshState() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf[:]), nil
}
