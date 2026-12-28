package govsso

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// TARA's Mobile-ID endpoints, ported from the current login chain
// (tara/login_mid.go). The init request sends the prompt to the phone; the
// poll asks what became of it. The status of a Mobile-ID poll arrives under
// "name", not "status".
const (
	midInitPath = "/auth/mid/init"
	midPollPath = "/auth/mid/poll"

	// midStatusRefused is the answer TARA reports when the person refuses
	// the prompt on the phone. It is mapped to the local, fixed refusal.
	midStatusRefused = "USER_REFUSED"
)

// errNoInput is the local, fixed refusal of a Mobile-ID attempt that has no
// phone number or no personal code: TARA cannot start such an exchange, and
// neither can we. The message never echoes the inputs.
var errNoInput = errors.New("govsso: the attempt has no phone number and personal code")

// midInitRoute and midPollRoute are the keys the attempt addresses the two
// Mobile-ID operations by, disjoint with every other route of the binding.
const (
	midInitRoute = "mid-init"
	midPollRoute = "mid-poll"
)

// controlCodeRe finds the four-digit control code TARA renders on its
// Mobile-ID page, beside a word for "code" in either language (ported from
// tara/login_chain.go).
var controlCodeRe = regexp.MustCompile(`(?i)(?:control[-_ ]?code|kood)[^0-9]{0,40}?(\d{4})`)

// midRoutes declares the two Mobile-ID operations on TARA. The init answers
// with a page and the poll is a GET like the QR one, and it names no session:
// the exchange belongs to the attempt's TARA session alone.
func midRoutes() []authn.Route {
	return []authn.Route{
		{Key: midInitRoute, Method: "POST", Path: midInitPath, HTML: true},
		{Key: midPollRoute, Method: "GET", Path: midPollPath},
	}
}

// midAnswer is what the Mobile-ID poll answers: the status under "name", the
// error of a refused or failed exchange. A device link it may carry anyway
// is none of this exchange's to show, so the type does not even look for
// one. The message of an error is never used.
type midAnswer struct {
	Status string `json:"status"`
	Name   string `json:"name"`
	Error  string `json:"error"`
}

// statusOf returns the status this answer reports: the name field decides,
// and only an empty one falls back to the status field (the current chain's
// nameStatus exchange, tara/login.go).
func (a midAnswer) statusOf() string {
	if a.Name != "" {
		return a.Name
	}
	return a.Status
}

// runMobile drives one Mobile-ID attempt: the landing on TARA's login page,
// the phone's prompt, the polls, and the accept chain back to the portal.
// The phone number and the personal code are read from the runtime exactly
// once, written into this one form, and never kept, shown or echoed
// anywhere else.
func runMobile(ctx context.Context, rt authn.Runtime, start authn.Start) (authn.Proof, error) {
	if start.Redirect == "" {
		return authn.Proof{}, errStart
	}
	in, err := rt.Inputs(ctx)
	if err != nil {
		return authn.Proof{}, err
	}
	if in.Phone == "" || in.IDCode == "" {
		// TARA cannot start this exchange without both, and neither can
		// we: the attempt ends here, before its first request.
		return authn.Proof{}, errNoInput
	}
	// The login page of the Mobile-ID route is the page the QR route lands
	// on, checked and parsed the same tested way.
	page := &qrAttempt{rt: rt}
	csrf, err := page.land(ctx, start.Redirect)
	if err != nil {
		return authn.Proof{}, err
	}
	csrf, err = initMID(ctx, rt, csrf, in)
	if err != nil {
		return authn.Proof{}, err
	}
	if err := pollMID(ctx, rt); err != nil {
		return authn.Proof{}, err
	}
	return acceptHome(ctx, rt, start.Redirect, csrf)
}

// initMID starts the Mobile-ID exchange on TARA's login page: TARA sends the
// prompt to the phone and renders the control code the phone's SIM shows as
// well. It returns the CSRF token to use from now on, which is a fresh one
// when the answer rendered one: from here on that is the token TARA's
// accept endpoint will believe.
func initMID(ctx context.Context, rt authn.Runtime, csrf string, in authn.Input) (string, error) {
	form := url.Values{
		"_csrf":            {csrf},
		"telephone_number": {in.Phone},
		"id_code":          {in.IDCode},
	}
	reply, err := rt.Request(ctx, authn.Request{
		Route:  midInitRoute,
		URL:    taraOrigin + midInitPath,
		Header: ajaxHeaders(taraOrigin+taraInitPath, "application/x-www-form-urlencoded"),
		Body:   []byte(form.Encode()),
	})
	if err != nil {
		return "", err
	}
	if !successful(reply.Status) {
		// A refused answer is not believed, whatever page stands under
		// it; a wrong number or code is exactly one such answer.
		return "", errNotUnderstood
	}

	// The control code is the only part of the answer the human needs, and
	// an exchange without one is not one a human can compare with the
	// phone. It is shown verbatim: a four-digit code with a leading zero
	// stays that string.
	code := controlCode(reply.Body)
	if code == "" {
		return "", errNotUnderstood
	}
	if err := rt.Show(authn.Prompt{Surface: authn.SurfaceCompare, ControlCode: code}); err != nil {
		return "", err
	}
	// The page may render a fresh token; from here on it is the one.
	if fresh := extractCSRF(reply.Body); fresh != "" {
		csrf = fresh
	}
	return csrf, nil
}

// pollMID asks TARA what became of the Mobile-ID prompt until the exchange
// ends. The waits belong to the supplied clock, so a cancelled attempt
// stops inside one; the push is never repeated (the init request runs
// exactly once, above).
func pollMID(ctx context.Context, rt authn.Runtime) error {
	for {
		if err := rt.Wait(ctx, qrPollEvery); err != nil {
			return err
		}
		reply, err := rt.Request(ctx, authn.Request{
			Route:  midPollRoute,
			URL:    taraOrigin + midPollPath,
			Header: ajaxHeaders(taraOrigin+midInitPath, ""),
		})
		if err != nil {
			return err
		}
		if !successful(reply.Status) {
			return errNotUnderstood
		}
		var ans midAnswer
		if err := decodeMID(reply.Body, &ans); err != nil {
			return err
		}
		// TARA's own words are ours to ignore: they may hold anything.
		if ans.Error != "" {
			return errRejected
		}
		switch ans.statusOf() {
		case statusPending, "":
			// The person has not answered yet.
		case statusCompleted:
			return nil
		case midStatusRefused:
			// The refusal is mapped to the local, fixed failure.
			return errRejected
		default:
			return errNotUnderstood
		}
	}
}

// controlCode returns the four-digit control code TARA renders on its
// Mobile-ID page, or "" when the page shows none. A capture that continues
// in another digit belongs to a longer number, not to a control code: the
// page may name the personal code before the control code, and a word the
// pattern matches may be part of a longer word. Such a capture is skipped
// (ported verbatim from tara/login_mid.go).
func controlCode(body []byte) string {
	for _, m := range controlCodeRe.FindAllSubmatchIndex(body, -1) {
		if len(m) < 4 || m[2] < 0 || m[3] < 0 {
			continue
		}
		if end := m[3]; end < len(body) && body[end] >= '0' && body[end] <= '9' {
			continue
		}
		return string(body[m[2]:m[3]])
	}
	return ""
}

// decodeMID reads one Mobile-ID poll answer. A page where JSON was expected
// means the login session died on TARA's side; anything else unparseable is
// nothing we can act on.
func decodeMID(body []byte, ans *midAnswer) error {
	if strings.HasPrefix(strings.TrimSpace(string(body)), "<") {
		return errSessionGone
	}
	if err := json.Unmarshal(body, ans); err != nil {
		return errNotUnderstood
	}
	return nil
}
