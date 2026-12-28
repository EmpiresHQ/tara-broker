package direct

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// CardFlow is one native portal's local ID-card exchange. Challenge and Submit
// name portal routes declared in Config.Endpoints; the provider only drives
// the declared operations and never signs anything itself.
type CardFlow struct {
	Challenge     string
	Submit        string
	ChallengeBody func() any
	Nonce         func([]byte) (string, error)
	SubmitBody    func(authn.WebEIDToken) (any, error)
	Completed     func([]byte) error
}

// The fixed card failures of the direct provider. Every message is written
// here: no nonce, certificate, signature or portal text ever enters one.
var (
	errCardNonce  = errors.New("direct: the challenge carried no usable nonce")
	errCardProof  = errors.New("direct: the ID card proof was not accepted")
	errCardSubmit = errors.New("direct: the ID card submit was not accepted")
)

// cloneCardFlow copies one declared flow so later caller changes cannot alter
// a binding after Bind.
func cloneCardFlow(in *CardFlow) *CardFlow {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

// usable reports whether the flow declares both routes and the codecs that
// make a challenge-submit exchange possible.
func (c *CardFlow) usable() bool {
	return c != nil && c.Challenge != "" && c.Submit != "" && c.Challenge != c.Submit &&
		c.Nonce != nil && c.SubmitBody != nil && c.Completed != nil
}

// cardRoutesFor returns the declared portal routes of the challenge and submit
// operations, in that order. A missing route yields nil.
func cardRoutesFor(declared []authn.Route, flow *CardFlow) []authn.Route {
	if flow == nil || flow.Challenge == "" || flow.Submit == "" || flow.Challenge == flow.Submit {
		return nil
	}
	var out []authn.Route
	for _, key := range []string{flow.Challenge, flow.Submit} {
		found := false
		for _, r := range declared {
			if r.Key == key {
				out = append(out, r)
				found = true
				break
			}
		}
		if !found {
			return nil
		}
	}
	return out
}

// LocalCardOffer is the adapter the core asks for the local-card offer when
// the portal configured a card flow.
func (p provider) LocalCardOffer() (authn.Offer, bool) {
	if p.card == nil {
		return authn.Offer{}, false
	}
	return authn.Offer{
		Binding:   p.key,
		Provider:  providerID,
		Method:    authn.MethodIDCard,
		Input:     authn.InputNone,
		Surface:   authn.SurfaceNone,
		LocalCard: true,
	}, true
}

// LocalCardOrigin is the portal origin the native card proof is bound to.
func (p provider) LocalCardOrigin() string { return p.origin }

// LocalCardRoutes are the declared portal routes of the card operations.
func (p provider) LocalCardRoutes() []authn.Route {
	if len(p.cardRoutes) == 0 {
		return nil
	}
	return append([]authn.Route(nil), p.cardRoutes...)
}

// runCard drives one native card attempt: GET or POST the declared challenge,
// validate the nonce, request exactly one origin-bound proof, submit the
// declared body once, and require the portal's completion check. The session
// proof itself is the core's context read after Run returns.
func (p provider) runCard(ctx context.Context, rt authn.Runtime) (authn.Proof, error) {
	if err := ctx.Err(); err != nil {
		return authn.Proof{}, err
	}
	flow := p.card
	if flow == nil {
		return authn.Proof{}, errBadMethod
	}
	var challengeIn any
	if flow.ChallengeBody != nil {
		challengeIn = flow.ChallengeBody()
	}
	var challengeRaw json.RawMessage
	if err := rt.JSON(ctx, flow.Challenge, challengeIn, &challengeRaw); err != nil {
		return authn.Proof{}, err
	}
	nonce, err := flow.Nonce([]byte(challengeRaw))
	if err != nil || !authn.ValidCardNonce(nonce) {
		return authn.Proof{}, errCardNonce
	}
	token, err := rt.CardProof(ctx, nonce)
	if err != nil {
		if ctx.Err() != nil {
			return authn.Proof{}, ctx.Err()
		}
		return authn.Proof{}, errCardProof
	}
	if err := authn.ValidateWebEIDToken(token); err != nil {
		return authn.Proof{}, errCardProof
	}
	submitIn, err := flow.SubmitBody(token)
	if err != nil || submitIn == nil {
		return authn.Proof{}, errCardSubmit
	}
	body, err := json.Marshal(submitIn)
	if err != nil || len(body) > 64<<10 {
		return authn.Proof{}, errCardSubmit
	}
	var submitRaw json.RawMessage
	if err := rt.JSON(ctx, flow.Submit, submitIn, &submitRaw); err != nil {
		return authn.Proof{}, err
	}
	if err := flow.Completed([]byte(submitRaw)); err != nil {
		return authn.Proof{}, errCardSubmit
	}
	return authn.Proof{Kind: authn.SessionInJar}, nil
}
