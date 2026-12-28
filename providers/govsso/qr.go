package govsso

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// The stable identifiers: one provider, two binding keys. A portal selects
// which key its binding carries; the provider answers offers of its own key
// only. The keys are the stable names of docs/plan/contracts.md section 6.
const (
	providerID    = "govsso"
	bindingGovSSO = "govsso"
	bindingSMIT   = "smit"
)

// The fixed shape of TARA's login chain, measured (docs/tara-login.md) and
// ported from the current login chain (tara/login.go, tara/login_chain.go).
// The broker enforces these origins; the provider builds its requests on
// them.
const (
	taraOrigin   = "https://tara.ria.ee"
	taraHost     = "tara.ria.ee"
	govSSOOrigin = "https://govsso.ria.ee"

	taraInitPath = "/auth/init"
	qrInitPath   = "/auth/sid/qr-code/init"
	qrPollPath   = "/auth/sid/qr-code/poll"

	// loginAccept is the Accept header TARA's AJAX endpoints require: a
	// bare request without it gets the HTML page instead of an answer.
	loginAccept = "application/json, text/plain, */*"

	// qrPollEvery is how often the QR exchange asks TARA for an update.
	// It mirrors tara.LoginPoll; this package may not import tara.
	qrPollEvery = time.Second

	// statusPending and statusCompleted are the answers TARA's QR poll
	// reports.
	statusPending   = "PENDING"
	statusCompleted = "COMPLETED"
)

// The failures of one attempt. Every message is a fixed string written
// here: nothing TARA answers, no token, no link and no personal code ever
// enters an error (contracts section 3).
var (
	errNoStart       = errors.New("govsso: the portal declares no login start")
	errBadStart      = errors.New("govsso: the login start is not a usable URL")
	errStart         = errors.New("govsso: the login start is missing")
	errLanding       = errors.New("govsso: the login chain did not land on TARA")
	errLoginPage     = errors.New("govsso: the login page was not understood")
	errNotUnderstood = errors.New("govsso: the login answer was not understood")
	errRejected      = errors.New("govsso: the login was rejected")
	errSessionGone   = errors.New("govsso: the TARA session expired")
	errForeignOffer  = errors.New("govsso: the offer is not this binding's")
	errBadMethod     = errors.New("govsso: the method is not supported on TARA")
)

// The shapes TARA's login pages use, ported from the current login chain:
// the login page renders its CSRF token into the sidQrCodeForm, or into a
// meta tag, or into a bare input.
var (
	formCSRFRe = regexp.MustCompile(`id="sidQrCodeForm"[\s\S]*?name="_csrf"\s+value="([^"]+)"`)
	metaCSRFRe = regexp.MustCompile(`name="_csrf"\s+content="([^"]+)"`)
	anyCSRFRe  = regexp.MustCompile(`name="_csrf"\s+value="([^"]+)"`)
)

// qrRoutes declares the two TARA operations of the QR exchange. The init
// answers with TARA's login page, and the poll is a GET: TARA treats a POST
// poll as a duplicate request and ends the whole login session
// (docs/tara-login.md).
func qrRoutes() []authn.Route {
	return []authn.Route{
		{Key: "qr-init", Method: "POST", Path: qrInitPath, HTML: true},
		{Key: "qr-poll", Method: "GET", Path: qrPollPath},
	}
}

// qrAnswer is what one answer of TARA's QR exchange holds: a status and the
// device link, if TARA has handed one out. The message that comes with an
// error is never used.
type qrAnswer struct {
	Status     string `json:"status"`
	DeviceLink string `json:"deviceLink"`
	Error      string `json:"error"`
}

// qrAttempt is one running QR exchange: the session token last rotated from
// a device link and the link last shown. Both live only inside one Run and
// never leave it.
type qrAttempt struct {
	rt    authn.Runtime
	token string
	shown string
}

// runQR walks the chain from the prepared start to TARA's login page,
// starts the QR exchange, polls it to its end and then finishes through the
// same accept boundary as Mobile-ID: the page's CSRF token is kept for the
// accept post, the chain is followed home and only the exact starting portal
// yields a landed proof.
func runQR(ctx context.Context, rt authn.Runtime, start authn.Start) (authn.Proof, error) {
	if start.Redirect == "" {
		return authn.Proof{}, errStart
	}
	a := &qrAttempt{rt: rt}
	csrf, err := a.land(ctx, start.Redirect)
	if err != nil {
		return authn.Proof{}, err
	}
	if err := a.init(ctx, csrf); err != nil {
		return authn.Proof{}, err
	}
	return a.poll(ctx, start.Redirect, csrf)
}

// land walks the start chain (the runtime follows the approved redirects;
// this provider never does) and checks that it ended exactly on TARA's own
// login page: the https scheme on the TARA host at its effective port 443,
// no userinfo, the exact /auth/init path — the challenge query may be
// anything — and a 200 page that renders the CSRF token. A landing at any
// other return host, scheme, port or path is refused here, before a token
// could be posted anywhere.
func (a *qrAttempt) land(ctx context.Context, target string) (string, error) {
	reply, err := a.rt.Request(ctx, authn.Request{URL: target, Follow: true})
	if err != nil {
		return "", err
	}
	at, perr := url.Parse(reply.URL)
	if perr != nil || reply.Status != 200 || !exactTaraLanding(at) {
		return "", errLanding
	}
	csrf := extractCSRF(reply.Body)
	if csrf == "" {
		return "", errLoginPage
	}
	return csrf, nil
}

// exactTaraLanding reports whether the chain ended on the TARA origin at
// its login page: https, the TARA host alone and without userinfo, the
// effective port 443 (written out or left out), and the exact init path
// with no fragment. The query of the page — the login challenge — belongs
// to TARA and is not narrowed here.
func exactTaraLanding(at *url.URL) bool {
	if at == nil || at.Scheme != "https" || at.User != nil {
		return false
	}
	if !strings.EqualFold(at.Hostname(), taraHost) {
		return false
	}
	if port := at.Port(); port != "" && port != "443" {
		return false
	}
	if at.Fragment != "" {
		return false
	}
	return at.Path == taraInitPath
}

// init starts the QR exchange on TARA's login page: the same form post the
// page's own script sends, with the CSRF token read from the page. The
// answer may already name a device link — or not: the link is handed out
// lazily (docs/tara-login.md), so a missing one is the normal case and the
// polls decide the rest.
func (a *qrAttempt) init(ctx context.Context, csrf string) error {
	form := url.Values{"_csrf": {csrf}, "remember": {"on"}}
	reply, err := a.rt.Request(ctx, authn.Request{
		Route:  "qr-init",
		URL:    taraOrigin + qrInitPath,
		Header: ajaxHeaders(taraOrigin+taraInitPath, "application/x-www-form-urlencoded"),
		Body:   []byte(form.Encode()),
	})
	if err != nil {
		return err
	}
	if !successful(reply.Status) {
		return errNotUnderstood
	}
	// Live TARA answers the init with its login page, not JSON (as v0.2.0
	// assumed); the link then comes from the polls.
	if isPage(reply.Body) {
		return nil
	}
	var ans qrAnswer
	if err := decodeAnswer(reply.Body, &ans); err != nil {
		return err
	}
	if ans.Error != "" {
		// TARA's own words are ours to ignore: they may hold anything.
		return errRejected
	}
	return a.takeLink(ans)
}

// poll asks TARA what became of the QR code until the person confirms or the
// attempt is over. Every poll is a GET. The waits are the runtime's, so a
// cancelled attempt stops inside one and the script goes no further.
func (a *qrAttempt) poll(ctx context.Context, redirect, csrf string) (authn.Proof, error) {
	for {
		if err := a.rt.Wait(ctx, qrPollEvery); err != nil {
			return authn.Proof{}, err
		}
		target := taraOrigin + qrPollPath
		if a.token != "" {
			target += "?sessionToken=" + url.QueryEscape(a.token)
		}
		reply, err := a.rt.Request(ctx, authn.Request{
			Route:  "qr-poll",
			URL:    target,
			Header: ajaxHeaders(taraOrigin+qrInitPath, ""),
		})
		if err != nil {
			return authn.Proof{}, err
		}
		if !successful(reply.Status) {
			// A refused or failing HTTP answer is not believed, whatever
			// body stands under it.
			return authn.Proof{}, errNotUnderstood
		}
		var ans qrAnswer
		if err := decodeAnswer(reply.Body, &ans); err != nil {
			return authn.Proof{}, err
		}
		if ans.Error != "" {
			// TARA's own words are ours to ignore: they may hold anything.
			// An errored answer never completes and never publishes a QR.
			return authn.Proof{}, errRejected
		}
		switch ans.Status {
		case statusPending, "":
			// The person has not confirmed yet: only a live pending answer
			// may rotate the token and show its link.
			if err := a.takeLink(ans); err != nil {
				return authn.Proof{}, err
			}
		case statusCompleted:
			return acceptHome(ctx, a.rt, redirect, csrf)
		default:
			return authn.Proof{}, errNotUnderstood
		}
	}
}

// takeLink exposes a device link only when the answer holds one that is
// present and fresh: the link of this very answer, not one repeated from the
// stage before. A new link rotates the session token the next GET carries.
func (a *qrAttempt) takeLink(ans qrAnswer) error {
	if ans.DeviceLink == "" || ans.DeviceLink == a.shown {
		return nil
	}
	if token := linkParam(ans.DeviceLink, "sessionToken"); token != "" {
		a.token = token
	}
	a.shown = ans.DeviceLink
	return a.rt.Show(authn.Prompt{
		Surface:    authn.SurfaceQRLink,
		DeviceLink: ans.DeviceLink,
	})
}

// isPage reports whether an answer is an HTML page rather than JSON.
func isPage(body []byte) bool {
	return strings.HasPrefix(strings.TrimSpace(string(body)), "<")
}

// decodeAnswer reads one AJAX answer. A page where JSON was expected means
// the login session died on TARA's side; anything else unparseable is
// nothing we can act on.
func decodeAnswer(body []byte, ans *qrAnswer) error {
	if isPage(body) {
		return errSessionGone
	}
	if err := json.Unmarshal(body, ans); err != nil {
		return errNotUnderstood
	}
	return nil
}

// successful reports an HTTP answer the exchange may read: only 2xx. A
// redirect, a refusal or a server failure is never believed, whatever body
// stands under it.
func successful(status int) bool { return status >= 200 && status < 300 }

// ajaxHeaders builds the headers TARA's AJAX endpoints demand. Referer names
// the page the exchange belongs to — the login page for the init, the QR
// init page for the polls, as in the current chain; Origin is the broker's
// to derive from the declared issuer, and the user agent is its own.
func ajaxHeaders(referer, contentType string) map[string]string {
	h := map[string]string{
		"Accept":           loginAccept,
		"X-Requested-With": "XMLHttpRequest",
		"Referer":          referer,
	}
	if contentType != "" {
		h["Content-Type"] = contentType
	}
	return h
}

// extractCSRF pulls the CSRF token TARA renders into its login page: the
// one inside the sidQrCodeForm wins, then a meta tag, then any input.
func extractCSRF(body []byte) string {
	for _, re := range []*regexp.Regexp{formCSRFRe, metaCSRFRe, anyCSRFRe} {
		if m := re.FindSubmatch(body); m != nil {
			return string(m[1])
		}
	}
	return ""
}

// linkParam pulls one query parameter out of a Smart-ID device link.
func linkParam(link, key string) string {
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	return u.Query().Get(key)
}
