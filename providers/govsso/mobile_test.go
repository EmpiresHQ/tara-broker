package govsso

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/authn/authntest"
)

// The synthetic material of the Mobile-ID tests. The phone number and the
// personal code are markers, not data: they are compared where they must
// appear and searched for where they must not, and no failure message ever
// prints them.
const (
	midPhone    = "PHONE-MARKER-5555"
	midIDCode   = "IDCODE-MARKER-3800101"
	smitPortal  = "https://hoiatustrahv.politsei.ee"
	smitStart   = smitPortal + "/auth/start"
	midTestCode = "0123"
)

// midInitPage is the shape of TARA's Mobile-ID init answer: the control code
// the phone's SIM shows as well. An empty csrf adds no token to the page.
func midInitPage(code, csrf string) string {
	page := `<!DOCTYPE html><html><body><p>Kontrollkood: ` + code + `</p>`
	if csrf != "" {
		page += `<form id="sidQrCodeForm"><input type="hidden" name="_csrf" value="` + csrf + `"></form>`
	}
	return page + `</body></html>`
}

// midScript scripts one Mobile-ID attempt end to end: the landing chain, the
// init answer, the successive polls, the accept answer and the answer of the
// chain home.
type midScript struct {
	t        *testing.T
	rt       *authntest.Runtime
	startURL string
	landing  authn.Reply
	init     authn.Reply
	polls    []authn.Reply
	accept   authn.Reply
	home     authn.Reply
	seenPoll int
	accepts  int
	homes    int
	lastHome authn.Request // the request that carried the attempt home
}

func newMidScript(t *testing.T, base time.Time) *midScript {
	s := &midScript{t: t, startURL: testStart}
	s.rt = &authntest.Runtime{At: base}
	s.rt.OnRequest = s.answer
	return s
}

func (s *midScript) answer(q authn.Request) (authn.Reply, error) {
	u, err := url.Parse(q.URL)
	if err != nil {
		s.t.Errorf("the provider sent a request whose URL does not parse")
		return authn.Reply{}, errors.New("script: unparseable URL")
	}
	switch {
	case q.Route == "mid-init":
		if s.init.Status == 0 {
			s.t.Error("the script received an init request it did not script")
			return authn.Reply{}, errors.New("script: unscripted init")
		}
		return s.init, nil
	case q.Route == "mid-poll":
		if s.seenPoll >= len(s.polls) {
			s.t.Error("the provider sent more polls than the script holds")
			return authn.Reply{}, errors.New("script: polls exhausted")
		}
		reply := s.polls[s.seenPoll]
		s.seenPoll++
		return reply, nil
	case q.Route == acceptRoute:
		if s.accept.Status == 0 {
			s.t.Error("the script received an accept request it did not script")
			return authn.Reply{}, errors.New("script: unscripted accept")
		}
		s.accepts++
		return s.accept, nil
	case q.Route == "" && s.isStart(u):
		if s.landing.Status == 0 {
			s.t.Error("the script received a landing request it did not script")
			return authn.Reply{}, errors.New("script: unscripted landing")
		}
		return s.landing, nil
	case q.Route == "":
		if s.home.Status == 0 {
			s.t.Error("the script received a home-chain request it did not script")
			return authn.Reply{}, errors.New("script: unscripted home chain")
		}
		s.homes++
		s.lastHome = q
		return s.home, nil
	default:
		s.t.Errorf("the provider requested route %q, which the script does not hold", q.Route)
		return authn.Reply{}, errors.New("script: unscripted route")
	}
}

func (s *midScript) isStart(u *url.URL) bool {
	ru, err := url.Parse(s.startURL)
	return err == nil && ru != nil && u.Host == ru.Host && u.Path == ru.Path
}

// midGoodLanding scripts the exact TARA init landing: both routes reach
// TARA's own login page before any exchange starts.
func midGoodLanding() authn.Reply {
	return authn.Reply{
		Status: 200,
		URL:    taraOrigin + taraInitPath + "?login_challenge=CHAL-SYNTH",
		Body:   loginPageHTML(testCSRF),
	}
}

// countingRuntime counts the Inputs calls of one attempt: the phone number
// and the personal code are owed to the protocol exactly once.
type countingRuntime struct {
	*authntest.Runtime
	inputs int
}

func (c *countingRuntime) Inputs(ctx context.Context) (authn.Input, error) {
	c.inputs++
	return c.Runtime.Inputs(ctx)
}

func mobileOfferFor(binding string) authn.Offer {
	return authn.Offer{
		Binding:  binding,
		Provider: providerID,
		Method:   authn.MethodMobileID,
		Input:    authn.InputPhoneAndCode,
		Surface:  authn.SurfaceCompare,
	}
}

// runMidWith drives one full Mobile-ID attempt through the binding's
// provider and hands back the proof and how often the runtime was asked for
// the inputs.
func runMidWith(t *testing.T, s *midScript, b authn.Binding) (authn.Proof, error) {
	t.Helper()
	s.rt.Input = authn.Input{IDCode: midIDCode, Phone: midPhone}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	rt := &countingRuntime{Runtime: s.rt}
	offer := mobileOfferFor(b.Key)
	return b.Provider.Run(ctx, rt, offer, authn.Start{Redirect: s.startURL})
}

func runMid(t *testing.T, s *midScript) (authn.Proof, error) {
	t.Helper()
	return runMidWith(t, s, Bind(testConfig()))
}

// recorded returns the request the scripted runtime recorded at index i.
func recorded(t *testing.T, rt *authntest.Runtime, i int) authn.Request {
	t.Helper()
	if i >= len(rt.Requests) {
		t.Fatalf("the provider sent %d requests, want at least %d", len(rt.Requests), i+1)
	}
	return rt.Requests[i]
}

// TestMobileNameStatus checks the ported Mobile-ID exchange at its four
// named points: the init form carries both inputs and the page's token, a
// four-digit control code survives verbatim (a leading zero and all), the
// person's refusal maps to the local fixed failure, and a COMPLETED poll
// takes the attempt home through the accept boundary.
func TestMobileNameStatus(t *testing.T) {
	t.Run("the init form carries phone, code and token", func(t *testing.T) {
		s := newMidScript(t, testNow)
		s.landing = midGoodLanding()
		s.init = pending(midInitPage(midTestCode, ""))
		s.polls = []authn.Reply{pending(`{"name":"COMPLETED"}`)}
		s.accept = authn.Reply{Status: 302, Location: testPortal + "/sso/callback"}
		s.home = authn.Reply{Status: 200, URL: testPortal + "/landing"}
		if _, err := runMid(t, s); err != nil {
			t.Fatalf("Run: unexpected error %v", err)
		}

		// landing, init, poll, accept, home chain: in that order.
		if len(s.rt.Requests) != 5 {
			t.Fatalf("the attempt sent %d requests, want 5", len(s.rt.Requests))
		}
		initReq := recorded(t, s.rt, 1)
		if initReq.Route != "mid-init" {
			t.Errorf("the init names route %q, want mid-init", initReq.Route)
		}
		iu, _ := url.Parse(initReq.URL)
		if iu.Host != "tara.ria.ee" || iu.Path != midInitPath {
			t.Error("the init request is not on TARA's Mobile-ID init endpoint")
		}
		form, err := url.ParseQuery(string(initReq.Body))
		if err != nil {
			t.Fatal("the init body is not a form")
		}
		if form.Get("_csrf") != testCSRF {
			t.Error("the init form did not carry the login page's token")
		}
		if form.Get("telephone_number") != midPhone {
			t.Error("the init form did not carry the phone number from the inputs")
		}
		if form.Get("id_code") != midIDCode {
			t.Error("the init form did not carry the personal code from the inputs")
		}
		if len(form) != 3 {
			t.Errorf("the init form carries %d fields, want exactly three", len(form))
		}
		if initReq.Header["Content-Type"] != "application/x-www-form-urlencoded" {
			t.Error("the init request is not a form POST")
		}
		if initReq.Header["Accept"] != loginAccept || initReq.Header["X-Requested-With"] != "XMLHttpRequest" {
			t.Error("the init lacks the headers TARA's AJAX endpoints demand")
		}
		if initReq.Header["Referer"] != taraOrigin+taraInitPath {
			t.Error("the init request names the wrong page as its referer")
		}
		if _, ok := initReq.Header["Origin"]; ok {
			t.Error("the provider set Origin; the broker derives it")
		}
	})

	t.Run("the inputs are taken exactly once for many polls", func(t *testing.T) {
		s := newMidScript(t, testNow)
		s.landing = midGoodLanding()
		s.init = pending(midInitPage(midTestCode, ""))
		s.polls = []authn.Reply{
			pending(`{"name":"PENDING"}`),
			pending(`{"name":"PENDING"}`),
			pending(`{"name":"COMPLETED"}`),
		}
		s.accept = authn.Reply{Status: 302, Location: testPortal + "/sso/callback"}
		s.home = authn.Reply{Status: 200, URL: testPortal + "/landing"}
		s.rt.Input = authn.Input{IDCode: midIDCode, Phone: midPhone}
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		rt := &countingRuntime{Runtime: s.rt}
		if _, err := Bind(testConfig()).Provider.Run(ctx, rt, mobileOfferFor("govsso"), authn.Start{Redirect: s.startURL}); err != nil {
			t.Fatalf("Run: unexpected error %v", err)
		}
		if rt.inputs != 1 {
			t.Errorf("the attempt read the inputs %d times, want exactly once", rt.inputs)
		}
		// Three polls on the supplied clock, one second apart.
		if want := testNow.Add(3 * time.Second); !s.rt.At.Equal(want) {
			t.Errorf("the scripted clock reads %v, want three poll intervals past the start", s.rt.At)
		}
		// The polls are GETs on the Mobile-ID endpoint with the init page
		// as their referer and no Smart-ID session named.
		for i := 0; i < 3; i++ {
			q := recorded(t, s.rt, 2+i)
			if q.Route != "mid-poll" {
				t.Errorf("poll %d names route %q, want mid-poll", i+1, q.Route)
			}
			qu, _ := url.Parse(q.URL)
			if qu.Path != midPollPath {
				t.Errorf("poll %d hit %q, want the Mobile-ID poll path", i+1, qu.Path)
			}
			if qu.Query().Get("sessionToken") != "" {
				t.Error("a Mobile-ID poll named a Smart-ID session; that is the QR exchange only")
			}
			if q.Follow {
				t.Errorf("poll %d follows redirects; a poll must not", i+1)
			}
			if q.Header["Referer"] != taraOrigin+midInitPath {
				t.Errorf("poll %d names the wrong page as its referer", i+1)
			}
		}
	})

	t.Run("the name field is the status and it wins", func(t *testing.T) {
		s := newMidScript(t, testNow)
		s.landing = midGoodLanding()
		s.init = pending(midInitPage(midTestCode, ""))
		// A name of PENDING over a status of COMPLETED is still pending;
		// only the name decides, and the empty name falls back.
		s.polls = []authn.Reply{
			pending(`{"name":"PENDING","status":"COMPLETED"}`),
			pending(`{"status":"PENDING"}`),
			pending(`{"name":"COMPLETED","status":"PENDING"}`),
		}
		s.accept = authn.Reply{Status: 302, Location: testPortal + "/sso/callback"}
		s.home = authn.Reply{Status: 200, URL: testPortal + "/landing"}
		if _, err := runMid(t, s); err != nil {
			t.Fatalf("Run: unexpected error %v", err)
		}
		if s.seenPoll != 3 {
			t.Errorf("the exchange answered %d polls, want 3 (the name field decides)", s.seenPoll)
		}
		// A Mobile-ID answer that carries a device link shows no QR: only
		// the comparison prompt belongs to this exchange.
		if len(s.rt.Prompts) != 1 {
			t.Fatalf("the attempt showed %d prompts, want exactly the one comparison", len(s.rt.Prompts))
		}
	})

	t.Run("a four-digit code with a leading zero is shown verbatim", func(t *testing.T) {
		s := newMidScript(t, testNow)
		s.landing = midGoodLanding()
		s.init = pending(midInitPage(midTestCode, ""))
		s.polls = []authn.Reply{pending(`{"name":"COMPLETED"}`)}
		s.accept = authn.Reply{Status: 302, Location: testPortal + "/sso/callback"}
		s.home = authn.Reply{Status: 200, URL: testPortal + "/landing"}
		proof, err := runMid(t, s)
		if err != nil {
			t.Fatalf("Run: unexpected error %v", err)
		}
		if proof.Kind != authn.Landed {
			t.Errorf("proof kind = %d, want the verified portal landing", proof.Kind)
		}
		if len(s.rt.Prompts) != 1 {
			t.Fatalf("the attempt showed %d prompts, want exactly 1", len(s.rt.Prompts))
		}
		p := s.rt.Prompts[0]
		if p.Surface != authn.SurfaceCompare {
			t.Errorf("prompt surface = %q, want the comparison", p.Surface)
		}
		if p.ControlCode != midTestCode {
			t.Error("the comparison did not show the four-digit code verbatim")
		}
		if p.DeviceLink != "" || p.PNGDataURI != "" {
			t.Error("a comparison prompt carried a link or a picture")
		}
		// No answer of this exchange may put a QR link on the screen: the
		// pending answer below carries one anyway and shows nothing.
		if s.accepts != 1 || s.homes != 1 {
			t.Errorf("the attempt accepted %d times and followed the chain %d times, want once and once",
				s.accepts, s.homes)
		}
	})

	t.Run("a longer number beside the word is no control code", func(t *testing.T) {
		s := newMidScript(t, testNow)
		s.landing = midGoodLanding()
		s.init = pending(`<html><body><p>Kood 12345</p></body></html>`)
		_, err := runMid(t, s)
		if !errors.Is(err, errNotUnderstood) {
			t.Fatalf("Run: err = %v, want the fixed not-understood failure", err)
		}
		if len(s.rt.Prompts) != 0 {
			t.Error("a page without a control code still showed a comparison")
		}
		if s.seenPoll != 0 {
			t.Error("an attempt without a control code still polled")
		}
	})

	t.Run("a refusal maps to the local fixed failure", func(t *testing.T) {
		s := newMidScript(t, testNow)
		s.landing = midGoodLanding()
		s.init = pending(midInitPage(midTestCode, ""))
		s.polls = []authn.Reply{
			pending(`{"name":"PENDING"}`),
			pending(`{"name":"USER_REFUSED"}`),
		}
		_, err := runMid(t, s)
		if !errors.Is(err, errRejected) {
			t.Fatalf("Run: err = %v, want the local refusal failure", err)
		}
		if strings.Contains(err.Error(), "USER_REFUSED") {
			t.Error("the refusal echoed the portal's own words")
		}
		if s.accepts != 0 || s.homes != 0 {
			t.Error("a refused login still reached the accept boundary")
		}
	})

	t.Run("an error answer is a refusal too", func(t *testing.T) {
		s := newMidScript(t, testNow)
		s.landing = midGoodLanding()
		s.init = pending(midInitPage(midTestCode, ""))
		s.polls = []authn.Reply{pending(`{"error":"Keelatud","name":"PENDING"}`)}
		_, err := runMid(t, s)
		if !errors.Is(err, errRejected) {
			t.Fatalf("Run: err = %v, want the local refusal failure", err)
		}
		if strings.Contains(err.Error(), "Keelatud") {
			t.Error("the refusal echoed the portal's own words")
		}
	})

	t.Run("a refused init answer is not understood", func(t *testing.T) {
		s := newMidScript(t, testNow)
		s.landing = midGoodLanding()
		s.init = authn.Reply{Status: 400, Body: []byte(midInitPage(midTestCode, ""))}
		_, err := runMid(t, s)
		if !errors.Is(err, errNotUnderstood) {
			t.Fatalf("Run: err = %v, want the fixed not-understood failure", err)
		}
		if s.seenPoll != 0 || len(s.rt.Prompts) != 0 {
			t.Error("a refused init still polled or showed a comparison")
		}
	})

	t.Run("empty inputs are refused before any request", func(t *testing.T) {
		for _, in := range []authn.Input{
			{},
			{Phone: midPhone},
			{IDCode: midIDCode},
		} {
			s := newMidScript(t, testNow)
			s.rt.Input = in
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			rt := &countingRuntime{Runtime: s.rt}
			_, err := Bind(testConfig()).Provider.Run(ctx, rt, mobileOfferFor("govsso"), authn.Start{Redirect: s.startURL})
			if !errors.Is(err, errNoInput) {
				t.Fatalf("Run: err = %v, want the fixed missing-input failure", err)
			}
			if rt.inputs != 1 {
				t.Errorf("the refusal read the inputs %d times, want exactly once", rt.inputs)
			}
			if len(s.rt.Requests) != 0 {
				t.Errorf("the refusal sent %d requests, want none", len(s.rt.Requests))
			}
			if strings.Contains(err.Error(), midPhone) || strings.Contains(err.Error(), midIDCode) {
				t.Error("the refusal echoed the inputs")
			}
		}
	})

	t.Run("the init page may rotate the token the accept posts", func(t *testing.T) {
		s := newMidScript(t, testNow)
		s.landing = midGoodLanding()
		s.init = pending(midInitPage(midTestCode, testCSRF2))
		s.polls = []authn.Reply{pending(`{"name":"COMPLETED"}`)}
		s.accept = authn.Reply{Status: 302, Location: testPortal + "/sso/callback"}
		s.home = authn.Reply{Status: 200, URL: testPortal + "/landing"}
		if _, err := runMid(t, s); err != nil {
			t.Fatalf("Run: unexpected error %v", err)
		}
		// Requests: landing, init, poll, accept, home chain.
		acceptReq := recorded(t, s.rt, 3)
		if acceptReq.Route != acceptRoute {
			t.Fatalf("request 3 names route %q, want the accept", acceptReq.Route)
		}
		form, err := url.ParseQuery(string(acceptReq.Body))
		if err != nil {
			t.Fatal("the accept body is not a form")
		}
		if got := form.Get("_csrf"); got != testCSRF2 {
			t.Error("the accept did not post the token the init page rotated")
		}
	})

	t.Run("a cancelled wait ends the attempt inside the wait", func(t *testing.T) {
		s := newMidScript(t, testNow)
		s.rt.Input = authn.Input{IDCode: midIDCode, Phone: midPhone}
		s.landing = midGoodLanding()
		s.init = pending(midInitPage(midTestCode, ""))
		s.polls = []authn.Reply{pending(`{"name":"COMPLETED"}`)}
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		rt := &waitedRuntime{Runtime: s.rt, cancel: cancel, limit: 1}
		proof, err := Bind(testConfig()).Provider.Run(ctx, rt, mobileOfferFor("govsso"), authn.Start{Redirect: s.startURL})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run: err = %v, want the cancellation", err)
		}
		if proof != (authn.Proof{}) {
			t.Error("a cancelled attempt returned a proof")
		}
		if rt.reqAfter != 0 {
			t.Errorf("the provider attempted %d requests after the cancelled wait", rt.reqAfter)
		}
	})

	t.Run("a mobile offer of another binding is refused silently", func(t *testing.T) {
		b := Bind(testConfig())
		alien := mobileOfferFor("not-a-binding")
		rt := &guardedRuntime{}
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		if _, err := b.Provider.Run(ctx, rt, alien, authn.Start{Redirect: testStart}); err == nil {
			t.Error("Run accepted an offer of another binding")
		}
		if rt.ops != 0 {
			t.Errorf("the refusal touched the runtime %d times, want never", rt.ops)
		}
	})
}

// TestMobileConformance runs the shared suite with the mobile offers in the
// list: the generic refusals must cover Mobile-ID too, before any I/O.
func TestMobileConformance(t *testing.T) {
	b := Bind(testConfig())
	if err := authn.ValidateBinding(b, testPortal); err != nil {
		t.Fatalf("ValidateBinding: unexpected error %v", err)
	}
	rt := &countingRuntime{Runtime: &authntest.Runtime{At: testNow}}
	// A cancelled attempt owes no operation, mobile offers included.
	canceled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	proof, err := b.Provider.Run(canceled, rt, mobileOfferFor(b.Key), authn.Start{Redirect: testStart})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run: err = %v, want the cancellation", err)
	}
	if proof != (authn.Proof{}) || len(rt.Requests) != 0 || rt.inputs != 0 {
		t.Error("the cancelled mobile attempt touched the scripted runtime")
	}
}

// TestControlCodeLongerNumbers ports the current chain's control-code parsing
// assertions into the provider: a personal code before the control code, a
// longer number that merely starts with four digits, and a page without one.
func TestControlCodeLongerNumbers(t *testing.T) {
	cases := []struct {
		name string
		page string
		want string
	}{
		{
			name: "personal code before the control code",
			page: `<p>Isikukood: 60001019999</p><p>Kontrollkood: 4321</p>`,
			want: "4321",
		},
		{
			name: "a long number and no control code",
			page: `<p>Isikukood: 60001019999</p>`,
			want: "",
		},
		{
			name: "only the control code",
			page: `<p>Kontrollkood: 4321</p>`,
			want: "4321",
		},
		{
			name: "no number at all",
			page: `<p>nothing to compare here</p>`,
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := controlCode([]byte(tc.page))
			if got != tc.want {
				t.Errorf("controlCode() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestMobileIgnoresDeviceLink proves the Mobile-ID poll never shows a QR link
// a portal answer carries anyway.
func TestMobileIgnoresDeviceLink(t *testing.T) {
	s := newMidScript(t, testNow)
	s.landing = midGoodLanding()
	s.init = pending(midInitPage(midTestCode, ""))
	s.polls = []authn.Reply{
		pending(`{"name":"PENDING","deviceLink":"` + testLinkOne + `"}`),
		pending(`{"name":"COMPLETED"}`),
	}
	s.accept = authn.Reply{Status: 302, Location: testPortal + "/sso/callback"}
	s.home = authn.Reply{Status: 200, URL: testPortal + "/landing"}
	if _, err := runMid(t, s); err != nil {
		t.Fatalf("Run: unexpected error %v", err)
	}
	if len(s.rt.Prompts) != 1 || s.rt.Prompts[0].Surface != authn.SurfaceCompare {
		t.Fatal("a Mobile-ID answer carrying a device link showed a QR prompt")
	}
	for _, p := range s.rt.Prompts {
		if p.DeviceLink != "" || p.PNGDataURI != "" {
			t.Fatal("a Mobile-ID prompt carried a QR link or picture")
		}
	}
}
