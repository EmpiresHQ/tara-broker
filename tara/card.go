package tara

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// The fixed Web eID wire fields the runtime puts into a card proof. The
// provider validates the same wire shape before it sends the proof on.
const (
	cardAlgorithm  = "ES384"
	cardFormat     = "web-eid:1.0"
	cardAppVersion = "https://github.com/EmpiresHQ/tara-broker"
)

// The fixed failures of the local-card proof.
var (
	errLoginRuntimeCard     = errors.New("login runtime: the card proof failed")
	errLoginRuntimeCardUsed = errors.New("login runtime: the card proof was already requested")
)

// GuardAutomaticCardStop suspends the stored card state for one exact automatic
// card attempt and its pinned owner. The attempt must still be the service's
// own automatic attempt of the current generation; a newer owner login or
// session leaves the stored state alone.
func (c *Core) GuardAutomaticCardStop(service, attemptID, stop string) (bool, error) {
	if c == nil || c.opts.Store == nil {
		return false, Errf(CodeStorage, "could not save the card stop")
	}
	if service == "" || strings.TrimSpace(service) != service || attemptID == "" {
		return false, Errf(CodeBadRequest, "invalid card stop")
	}
	if !validCardTerminalStop(stop) {
		return false, Errf(CodeBadRequest, "invalid card stop")
	}
	s, ok := c.svcs[service]
	if !ok || s == nil {
		return false, Errf(CodeBadRequest, "unknown service")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || s.login == nil || s.login.id != attemptID || s.login.gen != s.gen ||
		s.login.view.Source != AutomaticCard || s.login.pin == nil ||
		s.login.pin.principalID == "" {
		return false, nil
	}
	applied, err := c.opts.Store.GuardCardStop(service, s.login.pin.principalID, stop)
	if err != nil {
		return false, Errf(CodeStorage, "could not save the card stop")
	}
	return applied, nil
}

func validCardTerminalStop(stop string) bool {
	switch stop {
	case "wrong_pin", "locked_by_us", "pin_tries_low", "pin_file", "unsupported_card", "ambiguous_proof":
		return true
	}
	return false
}

// localCardAttempt reports whether the selected offer and source may ask the
// local card helper for one proof.
func localCardAttempt(offer authn.Offer, source LoginSource) bool {
	return offer.LocalCard && offer.Method == authn.MethodIDCard &&
		offer.Input == authn.InputNone && offer.Surface == authn.SurfaceNone &&
		(source == Owner || source == AutomaticCard)
}

// cardProviderRoutes merges the adapter's card routes into a copy of the
// binding's provider rules, on the card origin's existing rule when present.
func cardProviderRoutes(base []authn.OriginRule, origin string, routes []authn.Route) []authn.OriginRule {
	out := make([]authn.OriginRule, len(base))
	for i, rule := range base {
		out[i] = rule
		if rule.Routes != nil {
			out[i].Routes = append([]authn.Route(nil), rule.Routes...)
		}
	}
	if origin == "" || len(routes) == 0 {
		return out
	}
	for i := range out {
		if out[i].Origin == origin {
			out[i].Routes = append(out[i].Routes, routes...)
			return out
		}
	}
	out = append(out, authn.OriginRule{
		Origin:           origin,
		Routes:           append([]authn.Route(nil), routes...),
		AllowRedirectGET: true,
	})
	return out
}

// validCardNonce enforces the nonce length and printable-ASCII shape before a
// proof can be requested for it.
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

// cardBeforeSign rechecks the attempt generation, deadline and cancellation
// immediately before the one signer call and moves the view to verifying.
func (c *Core) cardBeforeSign(s *svc, a *loginAttempt) func(context.Context) error {
	return func(ctx context.Context) error {
		if ctx == nil {
			return errLoginRuntimeContext
		}
		if err := ctx.Err(); err != nil {
			return errLoginRuntimeOver
		}
		if c == nil || c.clock == nil {
			return errLoginRuntimeArgs
		}
		now := c.clock.Now()
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closing || s.state != StateLoggingIn || s.login != a || s.gen != a.gen || a.gen != s.gen {
			return errLoginRuntimeOver
		}
		if !now.Before(a.view.Deadline) {
			return errLoginRuntimeExpired
		}
		if a.view.State != loginStateVerifying {
			before := a.view
			a.view.State = loginStateVerifying
			clearLoginFrame(&a.view)
			a.view.Revision = before.Revision + 1
		}
		return nil
	}
}

// CardProof obtains exactly one issuer-bound card proof for the selected
// local-card attempt. The origin is pinned to the configured TARA base, the
// nonce is validated, generation and deadline are rechecked immediately before
// the single signer call, and only fixed errors leave this method.
func (rt *loginRuntime) CardProof(ctx context.Context, nonce string) (authn.WebEIDToken, error) {
	if rt == nil {
		return authn.WebEIDToken{}, errLoginRuntimeArgs
	}
	if ctx == nil {
		return authn.WebEIDToken{}, errLoginRuntimeContext
	}
	if rt.closed.Load() || rt.ctx == nil || rt.ctx.Err() != nil {
		if rt.clock != nil && !rt.clock.Now().Before(rt.deadline) {
			return authn.WebEIDToken{}, errLoginRuntimeExpired
		}
		return authn.WebEIDToken{}, errLoginRuntimeOver
	}
	if !rt.cardAllowed || rt.card == nil || rt.cardOrigin == "" {
		return authn.WebEIDToken{}, errLoginRuntimeNoCard
	}
	if !validCardNonce(nonce) {
		return authn.WebEIDToken{}, errLoginRuntimeCard
	}
	opCtx, closeScope, err := rt.scope(ctx)
	if err != nil {
		return authn.WebEIDToken{}, err
	}
	defer closeScope()

	rt.mu.Lock()
	if rt.cardUsed {
		rt.mu.Unlock()
		return authn.WebEIDToken{}, errLoginRuntimeCardUsed
	}
	rt.cardUsed = true
	rt.mu.Unlock()

	check := func() error {
		if !rt.clock.Now().Before(rt.deadline) {
			return errLoginRuntimeExpired
		}
		if ctx.Err() != nil || opCtx.Err() != nil {
			return errLoginRuntimeOver
		}
		if rt.closed.Load() || rt.ctx == nil || rt.ctx.Err() != nil {
			return errLoginRuntimeOver
		}
		return nil
	}
	if err := check(); err != nil {
		return authn.WebEIDToken{}, err
	}
	if rt.beforeCard != nil {
		if err := rt.beforeCard(opCtx); err != nil {
			switch {
			case errors.Is(err, errLoginRuntimeExpired), errors.Is(err, errLoginRuntimeOver),
				errors.Is(err, errLoginRuntimeNoCard), errors.Is(err, errLoginRuntimeCard):
				return authn.WebEIDToken{}, err
			default:
				return authn.WebEIDToken{}, errLoginRuntimeOver
			}
		}
	}
	// Recheck cancellation, deadline and generation immediately before the
	// single signer call.
	if err := check(); err != nil {
		return authn.WebEIDToken{}, err
	}
	cert, sig, err := rt.card.Sign(opCtx, rt.cardOrigin, nonce)
	if err != nil {
		if !rt.clock.Now().Before(rt.deadline) {
			return authn.WebEIDToken{}, errLoginRuntimeExpired
		}
		if ctx.Err() != nil || opCtx.Err() != nil || rt.closed.Load() || rt.ctx == nil || rt.ctx.Err() != nil {
			return authn.WebEIDToken{}, errLoginRuntimeOver
		}
		return authn.WebEIDToken{}, errLoginRuntimeCard
	}
	if err := check(); err != nil {
		return authn.WebEIDToken{}, err
	}
	if len(cert) == 0 || len(sig) != 96 {
		return authn.WebEIDToken{}, errLoginRuntimeCard
	}
	return authn.WebEIDToken{
		UnverifiedCertificate: base64.StdEncoding.EncodeToString(cert),
		Algorithm:             cardAlgorithm,
		Signature:             base64.StdEncoding.EncodeToString(sig),
		Format:                cardFormat,
		AppVersion:            cardAppVersion,
	}, nil
}
