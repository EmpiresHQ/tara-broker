package govsso

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// TARA's accept endpoint and the route key it is declared under, ported
// from the current login chain (tara/login_finish.go).
const (
	acceptPath  = "/auth/accept"
	acceptRoute = "accept"
)

// govSSOCap is the lifetime upper bound the GovSSO route adds to a session
// (owner decision, docs/plan/E18-catalog.md): twelve hours from the
// authentication anchor, beside whatever the portal itself reports. The SMIT
// route carries no such cap.
const govSSOCap = 12 * time.Hour

// The fixed failures of the accept boundary. Every message is written here:
// no token, no portal text and no personal data ever stand in one.
var (
	errNoRuntime   = errors.New("govsso: the attempt has no runtime")
	errNoContext   = errors.New("govsso: the attempt has no context")
	errNoCSRF      = errors.New("govsso: the accept boundary has no CSRF token")
	errWrongReturn = errors.New("govsso: the login did not return to the portal")
	errNoHome      = errors.New("govsso: the accept answer has no redirect target")
)

// acceptRoutes declares the accept operation on TARA. Its answer is either a
// redirect or a page carrying a fresh CSRF token.
func acceptRoutes() []authn.Route {
	return []authn.Route{
		{Key: acceptRoute, Method: "POST", Path: acceptPath, HTML: true},
	}
}

// freshCSRF returns the token a successful accept answer renders, when it is
// not the one that was sent: TARA answers a spent token with a fresh page
// instead of a redirect, and that one page is the only case that earns a
// second post (ported from tara/login_finish.go).
func freshCSRF(reply authn.Reply, sent string) string {
	if !successful(reply.Status) {
		return ""
	}
	fresh := extractCSRF(reply.Body)
	if fresh == "" || fresh == sent {
		return ""
	}
	return fresh
}

// acceptHome completes a confirmed login: it posts the accept on TARA's
// side, retries it exactly once when the answer is the known fresh-token
// page, and then lets the runtime walk the redirect chain back. The attempt
// must end on the actual portal it started from — a chain that lands on the
// issuer, on another host, on a plain http, failing or still-redirecting
// page, or that never leaves TARA is refused here, and no proof stands at
// the end of one.
//
// The returned proof names the verified landing; the broker still proves
// the session on the portal before anything is published.
func acceptHome(ctx context.Context, rt authn.Runtime, redirect, csrf string) (authn.Proof, error) {
	if rt == nil {
		return authn.Proof{}, errNoRuntime
	}
	if ctx == nil {
		return authn.Proof{}, errNoContext
	}
	if err := ctx.Err(); err != nil {
		return authn.Proof{}, err
	}
	if csrf == "" {
		return authn.Proof{}, errNoCSRF
	}
	home, err := url.Parse(redirect)
	if err != nil || home.Hostname() == "" || home.Scheme != "https" || home.User != nil {
		return authn.Proof{}, errBadStart
	}

	target := taraOrigin + acceptPath
	reply, err := postAccept(ctx, rt, target, csrf)
	if err != nil {
		return authn.Proof{}, err
	}
	if reply.Status >= 400 {
		return authn.Proof{}, errNotUnderstood
	}
	if fresh := freshCSRF(reply, csrf); fresh != "" {
		// The one bound retry: a second fresh-token page gets no third
		// post, and no redirect after it is followed from a page that
		// was never accepted.
		reply, err = postAccept(ctx, rt, target, fresh)
		if err != nil {
			return authn.Proof{}, err
		}
		if reply.Status >= 400 {
			return authn.Proof{}, errNotUnderstood
		}
	}

	// Only a redirect starts the way home; a page left standing on TARA
	// means the chain never returned.
	if !isRedirect(reply.Status) {
		return authn.Proof{}, errWrongReturn
	}
	if strings.TrimSpace(reply.Location) == "" {
		return authn.Proof{}, errNoHome
	}
	base, err := url.Parse(target)
	if err != nil {
		return authn.Proof{}, errNoHome
	}
	next, err := base.Parse(reply.Location)
	if err != nil || next.Host == "" {
		return authn.Proof{}, errNoHome
	}
	// The runtime follows the approved chain (contracts section 6: GET
	// only, bounded, on the declared origins); the provider never walks
	// it hop by hop itself.
	landed, err := rt.Request(ctx, authn.Request{URL: next.String(), Follow: true})
	if err != nil {
		return authn.Proof{}, err
	}
	if !returnedHome(landed, home.Hostname()) {
		return authn.Proof{}, errWrongReturn
	}
	return authn.Proof{Kind: authn.Landed}, nil
}

// postAccept sends one accept request, a form post with the headers TARA's
// AJAX endpoints require. It never follows redirects: the redirect is the
// first hop of the chain home, asked for on its own.
func postAccept(ctx context.Context, rt authn.Runtime, target, csrf string) (authn.Reply, error) {
	form := url.Values{"_csrf": {csrf}}
	return rt.Request(ctx, authn.Request{
		Route:  acceptRoute,
		URL:    target,
		Header: ajaxHeaders(taraOrigin+taraInitPath, "application/x-www-form-urlencoded"),
		Body:   []byte(form.Encode()),
	})
}

// returnedHome reports whether the followed chain ended on the portal the
// attempt started from with an answer that stands: the https scheme on that
// host at its effective port, without userinfo, and a successful answer.
// Any other end — the issuer itself, another host, another port, plain
// http, a failure, or a redirect the chain never resolved — is not the way
// home, and an unresolved redirect is no landing.
func returnedHome(landed authn.Reply, portalHost string) bool {
	at, err := url.Parse(landed.URL)
	if err != nil || at.Scheme != "https" || at.User != nil {
		return false
	}
	if !strings.EqualFold(at.Hostname(), portalHost) {
		return false
	}
	if port := at.Port(); port != "" && port != "443" {
		return false
	}
	return successful(landed.Status)
}

// isRedirect reports whether an answer starts a redirect chain.
func isRedirect(status int) bool { return status >= 300 && status < 400 }
