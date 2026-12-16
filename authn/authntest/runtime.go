// Package authntest holds the scripted world an authentication provider
// runs against in tests: a Runtime whose every operation is either scripted
// by the test or refused, and the shared conformance suite CheckProvider.
// It is a test helper (docs/plan/contracts.md section 1): no production file
// may import it, and it never reaches the network, the real clock or the
// filesystem.
package authntest

import (
	"context"
	"errors"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// Runtime is a scripted authn.Runtime. Answers come from the On… callbacks a
// test sets; an operation with no callback fails without performing it. Wait
// advances At by exactly the requested duration, so every wait of an attempt
// is deterministic and none is real. Failure messages name the operation but
// never repeat a payload: an unscripted request may carry anything.
type Runtime struct {
	// At is the fake now: Now answers with it, Wait moves it.
	At time.Time
	// Input is what Inputs hands back.
	Input authn.Input
	// Requests records every well-formed request the provider attempted,
	// in order, whether or not a callback answered it.
	Requests []authn.Request
	// Prompts records the prompts Show accepted, in order, up to a bound.
	Prompts []authn.Prompt

	OnRequest func(authn.Request) (authn.Reply, error)
	OnJSON    func(string, any, any) error
	OnBrowser func(authn.BrowserLaunch) (authn.BrowserResult, error)
	OnCard    func(string) (authn.WebEIDToken, error)
}

var _ authn.Runtime = (*Runtime)(nil)

// maxPrompts bounds the prompt recorder: an attempt that shows more prompts
// than this has lost the plot, and remembering them all helps no one. The
// bound is generous for the stage changes of a legitimate run.
const maxPrompts = 64

// errNoContext is what every method answers when handed no context at all:
// nothing may be scripted, recorded or advanced behind a missing attempt.
var errNoContext = errors.New("authntest: operation without a context")

// attempted checks the context before anything is recorded or answered: a
// cancelled or missing attempt touches nothing.
func attempted(ctx context.Context) error {
	if ctx == nil {
		return errNoContext
	}
	return ctx.Err()
}

// unscripted names an operation no callback answers. The message never
// repeats a payload.
func unscripted(what string) error {
	return errors.New("authntest: unscripted " + what)
}

func (r *Runtime) Now() time.Time { return r.At }

// Wait moves the fake clock by exactly d and never by less or more: a test
// asserts the provider's waits by reading At.
func (r *Runtime) Wait(ctx context.Context, d time.Duration) error {
	if err := attempted(ctx); err != nil {
		return err
	}
	if d < 0 {
		return errors.New("authntest: negative wait")
	}
	r.At = r.At.Add(d)
	return nil
}

// JSON forwards a declared portal operation to OnJSON. The route key must be
// there; the input and output shapes are the test's business.
func (r *Runtime) JSON(ctx context.Context, key string, in, out any) error {
	if err := attempted(ctx); err != nil {
		return err
	}
	if key == "" {
		return errors.New("authntest: portal operation without a route key")
	}
	if r.OnJSON == nil {
		return unscripted("portal operation")
	}
	return r.OnJSON(key, in, out)
}

// Inputs hands back the scripted Input.
func (r *Runtime) Inputs(ctx context.Context) (authn.Input, error) {
	if err := attempted(ctx); err != nil {
		return authn.Input{}, err
	}
	return r.Input, nil
}

// Show records a well-formed prompt, up to the bound. It is the only
// recorder with a bound on purpose: a provider that nags is a bug the test
// must see as an error, not absorb.
func (r *Runtime) Show(p authn.Prompt) error {
	if err := validPrompt(p); err != nil {
		return err
	}
	if len(r.Prompts) >= maxPrompts {
		return errors.New("authntest: too many prompts in one attempt")
	}
	r.Prompts = append(r.Prompts, p)
	return nil
}

// validPrompt checks what a scripted Show accepts: a surface the broker
// really draws for a provider (the QR and comparison surfaces; the browser
// surfaces are launched, not shown), one payload per surface, and never both
// a link and a picture (authn.Prompt's own invariant).
func validPrompt(p authn.Prompt) error {
	switch p.Surface {
	case authn.SurfaceQRLink:
		if p.DeviceLink == "" {
			return errors.New("authntest: a qr-link prompt without its link")
		}
	case authn.SurfaceQRPNG:
		if p.PNGDataURI == "" {
			return errors.New("authntest: a qr-png prompt without its picture")
		}
	case authn.SurfaceCompare:
		if p.ControlCode == "" {
			return errors.New("authntest: a comparison prompt without its code")
		}
	case authn.SurfaceWidget, authn.SurfaceRedirect, authn.SurfaceNone:
		return errors.New("authntest: a prompt on a surface Show does not draw")
	default:
		return errors.New("authntest: a prompt on an unknown surface")
	}
	if p.DeviceLink != "" && p.PNGDataURI != "" {
		return errors.New("authntest: a prompt with both a link and a picture")
	}
	return nil
}

// Browser forwards a launch to OnBrowser.
func (r *Runtime) Browser(ctx context.Context, launch authn.BrowserLaunch) (authn.BrowserResult, error) {
	if err := attempted(ctx); err != nil {
		return authn.BrowserResult{}, err
	}
	if launch.Origin == "" {
		return authn.BrowserResult{}, errors.New("authntest: browser launch without an origin")
	}
	if r.OnBrowser == nil {
		return authn.BrowserResult{}, unscripted("browser launch")
	}
	return r.OnBrowser(launch)
}

// Request records the request and forwards it to OnRequest. A request
// without a route and without a URL names nothing to ask for and is refused
// before anything is recorded.
func (r *Runtime) Request(ctx context.Context, q authn.Request) (authn.Reply, error) {
	if err := attempted(ctx); err != nil {
		return authn.Reply{}, err
	}
	if q.Route == "" && q.URL == "" {
		return authn.Reply{}, errors.New("authntest: request without a route or a URL")
	}
	r.Requests = append(r.Requests, q)
	if r.OnRequest == nil {
		return authn.Reply{}, unscripted("request")
	}
	return r.OnRequest(q)
}

// CardProof forwards a nonce to OnCard. The nonce is authentication
// material: it is never repeated in an error.
func (r *Runtime) CardProof(ctx context.Context, nonce string) (authn.WebEIDToken, error) {
	if err := attempted(ctx); err != nil {
		return authn.WebEIDToken{}, err
	}
	if nonce == "" {
		return authn.WebEIDToken{}, errors.New("authntest: card proof without a nonce")
	}
	if r.OnCard == nil {
		return authn.WebEIDToken{}, unscripted("card proof")
	}
	return r.OnCard(nonce)
}
