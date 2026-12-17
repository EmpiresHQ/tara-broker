package govsso

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/authn/authntest"
)

// qrScript scripts one QR attempt on an authntest.Runtime: a fixed landing
// answer, a fixed init answer, and the successive answers of the polls. The
// scripted replies are synthetic; no failure message may echo their tokens
// or links, so assertions compare and classify, never print.
type qrScript struct {
	t        *testing.T
	rt       *authntest.Runtime
	landing  authn.Reply
	init     authn.Reply
	polls    []authn.Reply
	accept   authn.Reply
	home     authn.Reply
	served   []string // request kinds, in the order the script answered them
	onPoll   []func(authn.Request)
	seenPoll int
	accepts  int
	homes    int
	lastHome authn.Request
}

func newQRScript(t *testing.T, base time.Time) *qrScript {
	s := &qrScript{t: t}
	s.rt = &authntest.Runtime{At: base}
	s.rt.OnRequest = s.answer
	return s
}

// loginPageHTML is the shape of TARA's init page: the CSRF token inside the
// sidQrCodeForm (and a decoy in a meta tag first, to pin the precedence).
func loginPageHTML(csrf string) []byte {
	return []byte(`<!doctype html><html><head><meta name="_csrf" content="` + csrf + `-meta">` +
		`</head><body><form id="sidQrCodeForm" method="post">` +
		`<input type="hidden" name="_csrf" value="` + csrf + `"></form></body></html>`)
}

func (s *qrScript) answer(q authn.Request) (authn.Reply, error) {
	u, err := url.Parse(q.URL)
	if err != nil {
		s.t.Errorf("the provider sent a request whose URL does not parse")
		return authn.Reply{}, errors.New("script: unparseable URL")
	}
	switch u.Path {
	case "/sso/login":
		if s.landing.Status == 0 {
			s.t.Errorf("the script received a landing request it did not script")
			return authn.Reply{}, errors.New("script: unscripted landing")
		}
		s.served = append(s.served, "landing")
		return s.landing, nil
	case qrInitPath:
		if s.init.Status == 0 {
			s.t.Errorf("the script received an init request it did not script")
			return authn.Reply{}, errors.New("script: unscripted init")
		}
		s.served = append(s.served, "init")
		return s.init, nil
	case qrPollPath:
		if s.seenPoll >= len(s.polls) {
			s.t.Errorf("the provider sent more polls than the script holds")
			return authn.Reply{}, errors.New("script: polls exhausted")
		}
		if s.seenPoll < len(s.onPoll) {
			s.onPoll[s.seenPoll](q)
		}
		s.seenPoll++
		s.served = append(s.served, "poll")
		return s.polls[s.seenPoll-1], nil
	case acceptPath:
		if s.accept.Status == 0 {
			s.t.Errorf("the script received an accept request it did not script")
			return authn.Reply{}, errors.New("script: unscripted accept")
		}
		s.accepts++
		s.served = append(s.served, "accept")
		return s.accept, nil
	default:
		if s.home.Status == 0 {
			s.t.Errorf("the provider requested an undeclared path")
			return authn.Reply{}, errors.New("script: unscripted path")
		}
		s.homes++
		s.lastHome = q
		s.served = append(s.served, "home")
		return s.home, nil
	}
}

func pending(body string) authn.Reply {
	return authn.Reply{Status: 200, Body: []byte(body)}
}

func qrOffer() authn.Offer {
	return authn.Offer{
		Binding:  "govsso",
		Provider: "govsso",
		Method:   authn.MethodSmartIDQR,
		Input:    authn.InputNone,
		Surface:  authn.SurfaceQRLink,
	}
}

// goodLanding scripts the exact TARA init landing: the chain ends on TARA's
// host and the page renders the CSRF token.
// goodAcceptAndHome scripts the accept redirect and the portal landing that
// follow a completed QR exchange.
func goodAcceptAndHome() (authn.Reply, authn.Reply) {
	return authn.Reply{Status: 302, Location: testPortal + "/sso/callback"},
		authn.Reply{Status: 200, URL: testPortal + "/toolaud/et/"}
}

func goodLanding() authn.Reply {
	return authn.Reply{
		Status: 200,
		URL:    taraOrigin + taraInitPath + "?login_challenge=CHAL-SYNTH",
		Body:   loginPageHTML(testCSRF),
	}
}

func runQRTest(t *testing.T, s *qrScript) (authn.Proof, error) {
	t.Helper()
	p := Bind(testConfig()).Provider
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return p.Run(ctx, s.rt, qrOffer(), authn.Start{Redirect: testStart})
}

// requestAt returns the recorded request with that index, or fails.
func requestAt(t *testing.T, s *qrScript, i int) authn.Request {
	t.Helper()
	if i >= len(s.rt.Requests) {
		t.Fatalf("the provider sent %d requests, want at least %d", len(s.rt.Requests), i+1)
	}
	return s.rt.Requests[i]
}

// wantPollToken asserts that one poll carried exactly the wanted session
// token, without printing the token itself.
func wantPollToken(t *testing.T, q authn.Request, want, label string) {
	t.Helper()
	u, err := url.Parse(q.URL)
	if err != nil {
		t.Errorf("%s: the poll URL does not parse", label)
		return
	}
	got := u.Query().Get("sessionToken")
	switch {
	case want == "" && got != "":
		t.Errorf("%s: the poll sent a session token where none was expected", label)
	case want != "" && got == "":
		t.Errorf("%s: the poll sent no session token, want the latest one", label)
	case want != "" && got != want:
		t.Errorf("%s: the poll sent a stale session token, want the newest", label)
	}
	if u.Path != qrPollPath {
		t.Errorf("%s: the poll hit %q, want the QR poll path", label, u.Path)
	}
}

// TestQRFirstNull waits for the first usable link. TARA answers the QR init
// without a device link and the first poll with deviceLink null
// (docs/tara-login.md): nothing may be shown before a link is really there,
// and the attempt must keep polling until one arrives.
func TestQRFirstNull(t *testing.T) {
	s := newQRScript(t, testNow)
	s.landing = goodLanding()
	s.init = pending(`{"deviceLink":null}`)
	s.polls = []authn.Reply{
		pending(`{"status":"PENDING","deviceLink":null}`),
		pending(`{"status":"PENDING","deviceLink":"` + testLinkOne + `"}`),
		pending(`{"status":"COMPLETED"}`),
	}
	s.accept, s.home = goodAcceptAndHome()
	// What the recorder must hold at the moment each poll is answered.
	beforePoll := []int{}
	hook := func(authn.Request) { beforePoll = append(beforePoll, len(s.rt.Prompts)) }
	s.onPoll = []func(authn.Request){hook, hook, hook}

	proof, err := runQRTest(t, s)
	if err != nil {
		t.Fatalf("Run: unexpected error %v", err)
	}
	if proof.Kind != authn.Landed {
		t.Errorf("proof kind = %d, want the verified portal landing", proof.Kind)
	}
	if proof.ReturnToken != "" || proof.State != "" {
		t.Error("the QR proof carries a payload of its own")
	}

	// The landing, the init, three polls, the accept and the landing, in
	// that order and no more.
	if len(s.rt.Requests) != 7 {
		t.Fatalf("the attempt sent %d requests, want 7", len(s.rt.Requests))
	}
	if want := []string{"landing", "init", "poll", "poll", "poll", "accept", "home"}; !sameServingOrder(s, want) {
		t.Errorf("the script served %v, want seven answered kinds", s.served)
	}

	// Nothing was shown for the null init or the null first poll; exactly
	// one prompt appeared with the first usable link, and the repeated
	// COMPLETED answer added no second one.
	if len(beforePoll) != 3 {
		t.Fatalf("the poll hook ran %d times, want 3", len(beforePoll))
	}
	if beforePoll[0] != 0 || beforePoll[1] != 0 {
		t.Errorf("prompts were shown before the first usable link: %v", beforePoll)
	}
	if beforePoll[2] != 1 {
		t.Errorf("the recorder held %d prompts when the last poll was answered, want 1", beforePoll[2])
	}
	if len(s.rt.Prompts) != 1 {
		t.Fatalf("%d prompts were shown, want exactly 1", len(s.rt.Prompts))
	}
	p := s.rt.Prompts[0]
	if p.Surface != authn.SurfaceQRLink {
		t.Errorf("prompt surface = %q, want qr-link", p.Surface)
	}
	if p.DeviceLink != testLinkOne {
		t.Error("the shown device link is not the first usable one")
	}
	if p.PNGDataURI != "" || p.ControlCode != "" {
		t.Error("a qr-link prompt showed a picture or a code beside the link")
	}

	// The link from the second poll rotated the token: the third poll (the
	// COMPLETED answer) is the first one that could carry it.
	wantPollToken(t, requestAt(t, s, 2), "", "poll 1")
	wantPollToken(t, requestAt(t, s, 3), "", "poll 2")
	wantPollToken(t, requestAt(t, s, 4), testToken1, "poll 3")

	// Every wait is the scripted clock: three polls, one second apart.
	if want := testNow.Add(3 * time.Second); !s.rt.At.Equal(want) {
		t.Errorf("the fake clock reads %v, want three poll intervals past the start", s.rt.At)
	}
}

func sameServingOrder(s *qrScript, want []string) bool {
	if len(s.served) != len(want) {
		return false
	}
	for i := range want {
		if s.served[i] != want[i] {
			return false
		}
	}
	return true
}

// TestSessionTokenRotation sends the latest token on the next GET. The link
// is handed out by the init itself, rotates on every poll answer, and an
// already-seen link must not be shown a second time.
func TestSessionTokenRotation(t *testing.T) {
	s := newQRScript(t, testNow)
	s.landing = goodLanding()
	s.init = pending(`{"deviceLink":"` + testLinkOne + `"}`)
	s.polls = []authn.Reply{
		pending(`{"status":"PENDING","deviceLink":"` + testLinkTwo + `"}`),
		pending(`{"status":"PENDING","deviceLink":"` + testLinkOne + `"}`),
		pending(`{"status":"COMPLETED","deviceLink":"` + testLinkTwo + `"}`),
	}
	s.accept, s.home = goodAcceptAndHome()

	if _, err := runQRTest(t, s); err != nil {
		t.Fatalf("Run: unexpected error %v", err)
	}

	// poll 1 carries the token from the init link, poll 2 the token from
	// poll 1's link, poll 3 the token from poll 2's (rotated back), then
	// the accept and the landing home.
	if len(s.rt.Requests) != 7 {
		t.Fatalf("the attempt sent %d requests, want 7", len(s.rt.Requests))
	}
	if want := []string{"landing", "init", "poll", "poll", "poll", "accept", "home"}; !sameServingOrder(s, want) {
		t.Errorf("the script served %v, want seven answered kinds", s.served)
	}
	wantPollToken(t, requestAt(t, s, 2), testToken1, "poll 1")
	wantPollToken(t, requestAt(t, s, 3), testToken2, "poll 2")
	wantPollToken(t, requestAt(t, s, 4), testToken1, "poll 3")

	// The link handoffs rotate two tokens back and forth; every link that
	// differs from the one shown last is shown again — but the COMPLETED
	// answer's link is not: a finished exchange publishes no new QR.
	if len(s.rt.Prompts) != 3 {
		t.Fatalf("the attempt showed %d prompts, want 3 (one per pending link change)", len(s.rt.Prompts))
	}
	for i, want := range []string{testLinkOne, testLinkTwo, testLinkOne} {
		if s.rt.Prompts[i].DeviceLink != want {
			t.Errorf("prompt %d is not the link of that stage", i)
		}
	}

	// The init request is a form POST that carries the CSRF token read from
	// the page — and the page's form token, not the meta decoy.
	initReq := requestAt(t, s, 1)
	if got := string(initReq.Body); !strings.HasPrefix(got, "_csrf="+url.QueryEscape(testCSRF)+"&") ||
		!strings.Contains(got, "remember=on") {
		t.Error("the init form does not carry the page's CSRF token and remember=on")
	}
	if strings.Contains(string(initReq.Body), "-meta") {
		t.Error("the init form took the meta-tag token instead of the form token")
	}
	if initReq.Header["Content-Type"] != "application/x-www-form-urlencoded" {
		t.Error("the init request is not a form POST")
	}
	if initReq.Header["Accept"] != loginAccept || initReq.Header["X-Requested-With"] != "XMLHttpRequest" {
		t.Error("the init request lacks the headers TARA's AJAX endpoints demand")
	}
	if initReq.Header["Referer"] != taraOrigin+taraInitPath {
		t.Error("the init request names the wrong page as its referer")
	}
	if _, ok := initReq.Header["Origin"]; ok {
		t.Error("the provider set Origin; the broker derives it")
	}
	if initReq.Route != "qr-init" {
		t.Errorf("the init request names route %q, want qr-init", initReq.Route)
	}
	pollReq := requestAt(t, s, 2)
	if pollReq.Route != "qr-poll" {
		t.Errorf("the poll names route %q, want qr-poll", pollReq.Route)
	}
	if pollReq.Header["Accept"] != loginAccept || pollReq.Header["X-Requested-With"] != "XMLHttpRequest" {
		t.Error("the poll lacks the headers TARA's AJAX endpoints demand")
	}
	// The current login chain belongs a poll to the page that started the
	// exchange: the QR init page, not the login page (tara/login.go).
	if pollReq.Header["Referer"] != taraOrigin+qrInitPath {
		t.Error("the poll names the wrong page as its referer")
	}
	if _, ok := pollReq.Header["Origin"]; ok {
		t.Error("the provider set Origin; the broker derives it")
	}
	if pollReq.Follow {
		t.Error("a poll must not follow redirects")
	}
}

// waitedRuntime wraps the scripted runtime to cancel the attempt inside a
// chosen Wait and to count every later request attempt before delegating:
// a provider that ignored the cancelled Wait would be seen even though the
// scripted runtime records and answers nothing for a spent context.
type waitedRuntime struct {
	*authntest.Runtime
	cancel   context.CancelFunc
	limit    int
	waits    int
	reqAfter int
}

func (w *waitedRuntime) Wait(ctx context.Context, d time.Duration) error {
	w.waits++
	if w.waits == w.limit {
		w.cancel()
	}
	return w.Runtime.Wait(ctx, d)
}

func (w *waitedRuntime) Request(ctx context.Context, q authn.Request) (authn.Reply, error) {
	if w.waits >= w.limit {
		w.reqAfter++
	}
	return w.Runtime.Request(ctx, q)
}

// TestProviderCancelled stops the script during a wait: the attempt is
// cancelled inside the second Wait itself, and the provider must end there
// — returning the cancellation, sending no request afterwards and moving the
// scripted clock no further.
func TestProviderCancelled(t *testing.T) {
	s := newQRScript(t, testNow)
	s.landing = goodLanding()
	s.init = pending(`{"deviceLink":"` + testLinkOne + `"}`)
	s.polls = []authn.Reply{
		pending(`{"status":"PENDING","deviceLink":null}`),
		pending(`{"status":"PENDING","deviceLink":"` + testLinkTwo + `"}`),
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt := &waitedRuntime{Runtime: s.rt, cancel: cancel, limit: 2}

	p := Bind(testConfig()).Provider
	proof, err := p.Run(ctx, rt, qrOffer(), authn.Start{Redirect: testStart})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run after cancellation during the second wait: err = %v, want context.Canceled", err)
	}
	if proof != (authn.Proof{}) {
		t.Error("a cancelled attempt returned a proof")
	}
	if rt.waits != 2 {
		t.Errorf("the attempt waited %d times, want exactly 2 (cancelled inside the second)", rt.waits)
	}
	if rt.reqAfter != 0 {
		t.Errorf("the provider attempted %d requests after the cancelled wait; it must stop inside the wait", rt.reqAfter)
	}
	// Landing, init and the one answered poll; the script's second poll
	// answer was never requested.
	if len(s.rt.Requests) != 3 {
		t.Errorf("the attempt recorded %d requests, want 3", len(s.rt.Requests))
	}
	if s.seenPoll != 1 {
		t.Errorf("the script served %d polls, want 1", s.seenPoll)
	}
	// Only the first, answered Wait moved the scripted clock.
	if want := testNow.Add(time.Second); !s.rt.At.Equal(want) {
		t.Errorf("the cancelled wait moved the scripted clock past the wait")
	}
}

func TestQRLandingMustBeTARA(t *testing.T) {
	cases := []struct {
		label string
		land  authn.Reply
	}{
		{"a foreign host is refused", authn.Reply{
			Status: 200, URL: "https://govsso.ria.ee/auth/init", Body: loginPageHTML(testCSRF)}},
		{"a non-200 answer is refused", authn.Reply{
			Status: 403, URL: taraOrigin + taraInitPath, Body: loginPageHTML(testCSRF)}},
		{"a plain http landing is refused", authn.Reply{
			Status: 200, URL: "http://tara.ria.ee/auth/init", Body: loginPageHTML(testCSRF)}},
		{"userinfo in the landing is refused", authn.Reply{
			Status: 200, URL: "https://someone@tara.ria.ee/auth/init", Body: loginPageHTML(testCSRF)}},
		{"an undeclared port is refused", authn.Reply{
			Status: 200, URL: "https://tara.ria.ee:8443/auth/init", Body: loginPageHTML(testCSRF)}},
		{"another path on TARA is refused", authn.Reply{
			Status: 200, URL: taraOrigin + "/auth/sid/qr-code/init", Body: loginPageHTML(testCSRF)}},
		{"a path below init is refused", authn.Reply{
			Status: 200, URL: taraOrigin + "/auth/init/extra", Body: loginPageHTML(testCSRF)}},
		{"a fragment is refused", authn.Reply{
			Status: 200, URL: taraOrigin + taraInitPath + "#frag", Body: loginPageHTML(testCSRF)}},
		{"a page without a CSRF token is refused", authn.Reply{
			Status: 200, URL: taraOrigin + taraInitPath, Body: []byte("<html><body>kelme</body></html>")}},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			s := newQRScript(t, testNow)
			s.landing = tc.land
			_, err := runQRTest(t, s)
			if err == nil {
				t.Fatalf("Run accepted a landing it must refuse")
			}
			// A page that landed elsewhere never reaches CSRF parsing;
			// a TARA page without a token is the login-page refusal.
			want := error(errLanding)
			if tc.label == "a page without a CSRF token is refused" {
				want = errLoginPage
			}
			if !errors.Is(err, want) {
				t.Errorf("Run: err = %v, want the fixed landing refusal", err)
			}
			if len(s.rt.Requests) != 1 {
				t.Errorf("the attempt sent %d requests after a bad landing, want only the landing GET", len(s.rt.Requests))
			}
		})
	}

	// The effective port may be written out: :443 on the exact page is the
	// same origin and the attempt continues past the landing.
	t.Run("the effective port is accepted", func(t *testing.T) {
		s := newQRScript(t, testNow)
		s.landing = authn.Reply{
			Status: 200,
			URL:    "https://tara.ria.ee:443" + taraInitPath + "?login_challenge=CHAL-SYNTH",
			Body:   loginPageHTML(testCSRF),
		}
		s.init = pending(`{"deviceLink":null}`)
		s.polls = []authn.Reply{pending(`{"status":"COMPLETED"}`)}
		s.accept, s.home = goodAcceptAndHome()
		if _, err := runQRTest(t, s); err != nil {
			t.Errorf("Run refused the effective port: %v", err)
		}
		if len(s.rt.Requests) != 5 {
			t.Errorf("the attempt sent %d requests, want 5", len(s.rt.Requests))
		}
	})
}

func TestQRPollFailures(t *testing.T) {
	cases := []struct {
		label  string
		status int
		body   string
		wanted error
	}{
		{"an HTML answer means the session died", 200, `<html>kehtu</html>`, errSessionGone},
		{"an error answer is a rejection", 200, `{"error":"Sest-something","status":"PENDING"}`, errRejected},
		{"a broken body is not understood", 200, `not json at all`, errNotUnderstood},
		{"an unknown status is not understood", 200, `{"status":"WEIRD"}`, errNotUnderstood},
		{"a refused answer is not believed", 403, `{"status":"COMPLETED"}`, errNotUnderstood},
		{"a redirect is not believed", 302, `{"status":"COMPLETED"}`, errNotUnderstood},
		{"a server failure is not believed", 500, `{"status":"COMPLETED"}`, errNotUnderstood},
		// An answer that carries both an error and a completion is a
		// rejection first: it must never publish a session or a new QR.
		{"a completed answer with an error is a rejection", 200,
			`{"error":"midne","status":"COMPLETED","deviceLink":"` + testLinkTwo + `"}`, errRejected},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			s := newQRScript(t, testNow)
			s.landing = goodLanding()
			s.init = pending(`{"deviceLink":null}`)
			s.polls = []authn.Reply{{Status: tc.status, Body: []byte(tc.body)}}
			_, err := runQRTest(t, s)
			if !errors.Is(err, tc.wanted) {
				t.Fatalf("Run: err = %v, want the fixed poll failure", err)
			}
			if strings.Contains(err.Error(), tc.body) && tc.body != "" {
				t.Error("the failure echoed the portal answer")
			}
			// A refused, errored or dead answer shows nothing, not even the
			// link it carries.
			if len(s.rt.Prompts) != 0 {
				t.Error("the attempt showed a prompt for an answer that must be refused before it is read")
			}
		})
	}
}

// TestQRInitAnswerRefusals checks the init answers the same way as the
// polls: an unsuccessful HTTP answer and a JSON answer carrying an error
// are fixed failures, and no link of such an answer is exposed.
func TestQRInitAnswerRefusals(t *testing.T) {
	cases := []struct {
		label  string
		init   authn.Reply
		wanted error
	}{
		{"a server failure is not understood", authn.Reply{Status: 500, Body: []byte(`{}`)}, errNotUnderstood},
		{"a refused answer is not understood", authn.Reply{Status: 403, Body: []byte(`{"error":"Ei"]}`)}, errNotUnderstood},
		{"an errored JSON answer is a rejection", pending(`{"error":"Liiga palju päringuid"}`), errRejected},
		{"an errored answer's link is not shown", pending(`{"error":"x","deviceLink":"` + testLinkOne + `"}`), errRejected},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			s := newQRScript(t, testNow)
			s.landing = goodLanding()
			s.init = tc.init
			_, err := runQRTest(t, s)
			if !errors.Is(err, tc.wanted) {
				t.Fatalf("Run: err = %v, want the fixed init failure", err)
			}
			if len(s.rt.Requests) != 2 {
				t.Errorf("the attempt sent %d requests after the refused init, want 2", len(s.rt.Requests))
			}
			if len(s.rt.Prompts) != 0 {
				t.Error("the attempt showed a link from an answer that must be refused before it is read")
			}
		})
	}
}

// TestQRInitAnswersWithPage is the live TARA shape: the init answers 200
// with the login page, and the device link comes from the polls.
func TestQRInitAnswersWithPage(t *testing.T) {
	s := newQRScript(t, testNow)
	s.landing = goodLanding()
	s.init = authn.Reply{Status: 200, Body: []byte("<!DOCTYPE html><html><title>TARA</title></html>")}
	s.polls = []authn.Reply{
		pending(`{"status":"PENDING","deviceLink":"` + testLinkOne + `"}`),
		pending(`{"status":"COMPLETED"}`),
	}
	s.accept, s.home = goodAcceptAndHome()
	proof, err := runQRTest(t, s)
	if err != nil {
		t.Fatalf("Run: unexpected error %v", err)
	}
	if proof.Kind != authn.Landed {
		t.Errorf("proof kind = %d, want the verified portal landing", proof.Kind)
	}
	if len(s.rt.Prompts) != 1 {
		t.Errorf("the attempt showed %d prompts, want the one link from the poll", len(s.rt.Prompts))
	}
}

func TestQRInitRejected(t *testing.T) {
	s := newQRScript(t, testNow)
	s.landing = goodLanding()
	s.init = authn.Reply{Status: 403, Body: []byte(`<html>Keelatud p&auml;ring</html>`)}
	_, err := runQRTest(t, s)
	if !errors.Is(err, errNotUnderstood) {
		t.Fatalf("Run: err = %v, want the fixed init failure", err)
	}
	if len(s.rt.Requests) != 2 {
		t.Errorf("the attempt sent %d requests after the failed init, want 2", len(s.rt.Requests))
	}
	if strings.Contains(err.Error(), "Keelatud") {
		t.Error("the failure echoed the portal answer")
	}
}

// TestExtractCSRF pins the parsing of the current login chain: the token
// inside the sidQrCodeForm wins, a meta tag answers next, a bare input last,
// and a page with none yields nothing.
func TestExtractCSRF(t *testing.T) {
	if got := extractCSRF(loginPageHTML(testCSRF)); got != testCSRF {
		t.Error("the form token was not extracted")
	}
	meta := []byte(`<html><head><meta name="_csrf" content="` + testCSRF + `-only"></head></html>`)
	if got := extractCSRF(meta); got != testCSRF+"-only" {
		t.Error("the meta token was not extracted when it is all the page holds")
	}
	any := []byte(`<input type="hidden" name="_csrf" value="` + testCSRF + `-any">`)
	if got := extractCSRF(any); got != testCSRF+"-any" {
		t.Error("a bare CSRF input was not extracted")
	}
	if got := extractCSRF([]byte(`<html>kelme</html>`)); got != "" {
		t.Error("a page without a token produced one")
	}
}

// TestLinkParam checks the device-link query parsing the rotation runs on.
func TestLinkParam(t *testing.T) {
	if got := linkParam(testLinkOne, "sessionToken"); got != testToken1 {
		t.Error("the session token was not read out of the device link")
	}
	if got := linkParam("https://play.smartid.ee/?other=1", "sessionToken"); got != "" {
		t.Error("a link without the parameter produced a token")
	}
	if got := linkParam("ht!tp://not a url", "sessionToken"); got != "" {
		t.Error("a malformed link produced a token")
	}
}

// TestRunQRRefusesEmptyStart: the provider is handed a Start with nothing in
// it and must fail before touching the runtime.
func TestRunQRRefusesEmptyStart(t *testing.T) {
	p := Bind(testConfig()).Provider
	rt := &authntest.Runtime{At: testNow}
	_, err := p.Run(context.Background(), rt, qrOffer(), authn.Start{})
	if !errors.Is(err, errStart) {
		t.Errorf("Run: err = %v, want the missing-start failure", err)
	}
	if len(rt.Requests) != 0 {
		t.Errorf("the empty start took %d requests, want none", len(rt.Requests))
	}
}

// TestRunQRRejectsWrongDeviceLink proves the scripted answers above are
// honest: a deviceLink of the wrong shape is refused, not silently ignored.
func TestRunQRRejectsWrongDeviceLink(t *testing.T) {
	s := newQRScript(t, testNow)
	s.landing = goodLanding()
	s.init = authn.Reply{Status: 200, Body: mustJSON(map[string]any{"deviceLink": 42})}
	_, err := runQRTest(t, s)
	if !errors.Is(err, errNotUnderstood) {
		t.Errorf("Run: err = %v, want the not-understood failure", err)
	}
}

// TestRunQRRefusesNilRuntime: a Run without a runtime must be refused with
// an error, not with a panic through the nil interface.
func TestRunQRRefusesNilRuntime(t *testing.T) {
	p := Bind(testConfig()).Provider
	if _, err := p.Run(context.Background(), nil, qrOffer(), authn.Start{Redirect: testStart}); err == nil {
		t.Error("Run with no runtime returned no error")
	}
}

// TestQRConformance runs the shared provider suite of authntest against the
// GovSSO provider: the generic refusals every provider owes, plus the
// scripted rows of this protocol.
func TestQRConformance(t *testing.T) {
	p := Bind(testConfig()).Provider
	cases := []authntest.Case{
		{
			Name:  "qr completes with a session in the jar",
			Offer: qrOffer(),
			Start: authn.Start{Redirect: testStart},
			Run: func(t *testing.T, prov authn.Provider) {
				s := newQRScript(t, testNow)
				s.landing = goodLanding()
				s.init = pending(`{"deviceLink":"` + testLinkOne + `"}`)
				s.polls = []authn.Reply{pending(`{"status":"COMPLETED"}`)}
				s.accept, s.home = goodAcceptAndHome()
				proof, err := prov.Run(context.Background(), s.rt, qrOffer(), authn.Start{Redirect: testStart})
				if err != nil {
					t.Fatalf("Run: unexpected error %v", err)
				}
				if err := authn.ValidateProof(proof); err != nil {
					t.Fatalf("the proof does not validate: %v", err)
				}
				if proof.Kind != authn.Landed {
					t.Errorf("proof kind = %d, want the verified portal landing", proof.Kind)
				}
				if len(s.rt.Requests) != 5 {
					t.Errorf("the completed attempt sent %d requests, want 5", len(s.rt.Requests))
				}
				if want := []string{"landing", "init", "poll", "accept", "home"}; !sameServingOrder(s, want) {
					t.Errorf("the script served %v, want five answered kinds", s.served)
				}
			},
		},
		{
			Name:  "no I/O when cancelled before the start",
			Offer: qrOffer(),
			Start: authn.Start{Redirect: testStart},
			Run: func(t *testing.T, prov authn.Provider) {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				rt := &authntest.Runtime{At: testNow}
				if _, err := prov.Run(ctx, rt, qrOffer(), authn.Start{Redirect: testStart}); err == nil {
					t.Error("Run returned no error for a cancelled attempt")
				}
				if len(rt.Requests) != 0 || len(rt.Prompts) != 0 {
					t.Error("the cancelled attempt touched the scripted runtime")
				}
			},
		},
	}
	authntest.CheckProvider(t, p, cases)
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// testNow is the fixed start of the scripted clock for the QR tests.
var testNow = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

// TestQRLandsOnPortal proves the QR exchange completes through the same
// accept boundary as Mobile-ID: the page's CSRF token is posted, the chain is
// followed home once and only a landing on the exact portal produces a proof.
func TestQRLandsOnPortal(t *testing.T) {
	t.Run("accepts and lands on the portal", func(t *testing.T) {
		s := newQRScript(t, testNow)
		s.landing = goodLanding()
		s.init = pending(`{"deviceLink":"` + testLinkOne + `"}`)
		s.polls = []authn.Reply{pending(`{"status":"COMPLETED"}`)}
		s.accept, s.home = goodAcceptAndHome()

		proof, err := runQRTest(t, s)
		if err != nil {
			t.Fatalf("Run: unexpected error %v", err)
		}
		if proof.Kind != authn.Landed || proof.ReturnToken != "" || proof.State != "" {
			t.Errorf("proof = kind %d, want a payload-free landed proof", proof.Kind)
		}
		if err := authn.ValidateProof(proof); err != nil {
			t.Errorf("the proof does not validate: %v", err)
		}
		if s.accepts != 1 || s.homes != 1 {
			t.Fatalf("the attempt accepted %d times and landed %d times, want once each", s.accepts, s.homes)
		}
		acceptReq := requestAt(t, s, 3)
		if acceptReq.Route != acceptRoute {
			t.Errorf("request 3 names route %q, want the accept", acceptReq.Route)
		}
		form, err := url.ParseQuery(string(acceptReq.Body))
		if err != nil {
			t.Fatal("the accept body is not a form")
		}
		if got := form.Get("_csrf"); got != testCSRF {
			t.Error("the accept did not post the login page's CSRF token")
		}
		if acceptReq.Header["Content-Type"] != "application/x-www-form-urlencoded" {
			t.Error("the accept request is not a form post")
		}
		if s.lastHome.URL != testPortal+"/sso/callback" || !s.lastHome.Follow || s.lastHome.Route != "" {
			t.Error("the landing chain did not start at the resolved portal callback with follow")
		}
	})

	t.Run("a landing away from the portal is refused", func(t *testing.T) {
		s := newQRScript(t, testNow)
		s.landing = goodLanding()
		s.init = pending(`{"deviceLink":"` + testLinkOne + `"}`)
		s.polls = []authn.Reply{pending(`{"status":"COMPLETED"}`)}
		s.accept = authn.Reply{Status: 302, Location: testPortal + "/sso/callback"}
		s.home = authn.Reply{Status: 200, URL: govSSOOrigin + "/oauth2/done"}
		proof, err := runQRTest(t, s)
		if !errors.Is(err, errWrongReturn) {
			t.Fatalf("Run: err = %v, want the fixed wrong-return failure", err)
		}
		if proof != (authn.Proof{}) {
			t.Error("a refused landing still returned a proof")
		}
		if s.accepts != 1 || s.homes != 1 {
			t.Errorf("the attempt accepted %d times and landed %d times, want once each", s.accepts, s.homes)
		}
	})
}
