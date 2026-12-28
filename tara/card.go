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
	case "wrong_pin", "locked_by_us", "pin_tries_low", "pin_file", "pin_missing",
		"pin_unreadable", "unsupported_card", "ambiguous_proof":
		return true
	}
	return false
}

// validCardResult reports a fixed card login result accepted by the store and
// the dashboard. No arbitrary text is ever recorded.
func validCardResult(result string) bool {
	switch result {
	case "ok", "failed", "timeout", "cancelled", "owner_changed", "unreadable",
		"wrong_pin", "locked_by_us", "pin_tries_low", "pin_file", "pin_missing",
		"pin_unreadable", "unsupported_card",
		"no_reader", "no_card", "card_busy", "card_removed", "bad_request", "internal",
		"ambiguous_proof":
		return true
	}
	return false
}

// cardResultCodeOf reads the fixed result a signer attaches to its error. A
// signer without that interface, or with an unknown code, maps to failed.
func cardResultCodeOf(err error) string {
	if err == nil {
		return "ok"
	}
	var coder interface{ CardResultCode() string }
	if errors.As(err, &coder) {
		if code := coder.CardResultCode(); code != "" && code != "ok" && validCardResult(code) {
			return code
		}
	}
	return "failed"
}

// cardFailureResult chooses the fixed result of a failed card attempt: the
// signer's own code when it has one that is not a success, otherwise the
// fixed failure word.
func cardFailureResult(a *loginAttempt, msg string) string {
	if a != nil && a.cardResult != "" && a.cardResult != "ok" && validCardResult(a.cardResult) {
		return a.cardResult
	}
	if msg == loginMsgTimedOut {
		return "timeout"
	}
	return "failed"
}

// cardCancellationResult preserves a known failure code when a cancellation
// races the attempt's own failure, otherwise records cancelled.
func cardCancellationResult(a *loginAttempt) string {
	if a != nil && a.cardResult != "" && a.cardResult != "ok" && validCardResult(a.cardResult) {
		return a.cardResult
	}
	return "cancelled"
}

// recordCardCancellationLocked records a cancellation of one card attempt
// through the shared result path, preserving any known terminal failure.
func (c *Core) recordCardCancellationLocked(s *svc, a *loginAttempt) {
	if a == nil {
		return
	}
	c.recordCardResultLocked(s, a, cardCancellationResult(a))
}

// recordCardResultLocked stores the last fixed result and time of one card
// login. It runs under the service mutex for owner and background attempts
// alike, so a newer failure is never replaced by an older success.
func (c *Core) recordCardResultLocked(s *svc, a *loginAttempt, result string) {
	if c == nil || s == nil || s.def == nil || a == nil || c.opts.Store == nil {
		return
	}
	if !a.offer.LocalCard || (a.view.Source != Owner && a.view.Source != AutomaticCard) {
		return
	}
	if result == "" || !validCardResult(result) {
		result = "failed"
	}
	name := s.def.Name()
	if err := c.opts.Store.RecordCardResult(name, result, c.clock.Now().Unix()); err != nil {
		if c.opts.Logger != nil {
			c.opts.Logger.Error("card result not saved", "service", name)
		}
	}
}

// validCardPINBytes reports whether pin has the PIN1 shape: 4 to 12 digits.
func validCardPINBytes(pin []byte) bool {
	if len(pin) < 4 || len(pin) > 12 {
		return false
	}
	for _, b := range pin {
		if b < '0' || b > '9' {
			return false
		}
	}
	return true
}

// clearCardPIN zeroes and drops an attempt's newly entered PIN.
func clearCardPIN(a *loginAttempt) {
	if a == nil {
		return
	}
	for i := range a.cardPIN {
		a.cardPIN[i] = 0
	}
	a.cardPIN = nil
}

// cardPINSaver is the optional signer capability that stores the PIN of a
// successful owner card login. It is invoked only after the session published.
type cardPINSaver interface {
	CardPINLoginSucceeded(context.Context) error
}

// saveOwnerCardPINLocked asks the signer to store the newly entered PIN after
// a successful owner card login. Call it with the service mutex held.
func (c *Core) saveOwnerCardPINLocked(s *svc, a *loginAttempt) {
	if c == nil || c.opts.Card == nil || s == nil || s.def == nil || a == nil {
		return
	}
	if a.view.Source != Owner || !a.offer.LocalCard || len(a.cardPIN) == 0 {
		return
	}
	saver, ok := c.opts.Card.(cardPINSaver)
	if !ok {
		return
	}
	ctx := context.WithValue(context.Background(), cardAttemptContextKey{}, CardAttempt{
		Service: s.def.Name(), AttemptID: a.id, Source: a.view.Source, PIN: string(a.cardPIN),
	})
	if err := saver.CardPINLoginSucceeded(ctx); err != nil && c.opts.Logger != nil {
		c.opts.Logger.Error("card PIN not stored", "service", s.def.Name())
	}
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
// local-card attempt. The selected card adapter pins the origin, TARA being
// the GovSSO case; the nonce is validated, generation and deadline are
// rechecked immediately before the single signer call, and only fixed errors
// leave this method.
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
