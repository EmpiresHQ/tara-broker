package govsso

import (
	"context"
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/authn/authntest"
)

// The synthetic material of the accept tests. A failure message names what
// was found, never the material itself: a token or a link is compared, never
// printed.
const (
	testCSRF2    = "CSRF-MARKER-TWO"
	testCSRF3    = "CSRF-MARKER-THREE"
	testHomePath = "/toolau/tervis"
	testHome     = testPortal + testHomePath
	testReturn   = govSSOOrigin + "/oauth2/callback?code=CODE-SYNTH"
)

// acceptScript scripts one accept boundary: the successive answers of the
// accept POSTs and the answer of the single GET that carries the attempt
// home. The request kinds are recognised by the declared route, not by the
// body: the script never repeats what was posted.
type acceptScript struct {
	t         *testing.T
	rt        *authntest.Runtime
	posts     []authn.Reply
	home      authn.Reply
	served    int
	homeCalls int
}

func newAcceptScript(t *testing.T, base time.Time) *acceptScript {
	s := &acceptScript{t: t}
	s.rt = &authntest.Runtime{At: base}
	s.rt.OnRequest = s.answer
	return s
}

func (s *acceptScript) answer(q authn.Request) (authn.Reply, error) {
	switch q.Route {
	case acceptRoute:
		if s.served >= len(s.posts) {
			s.t.Errorf("the provider posted the accept %d times, the script holds %d answers", s.served+1, len(s.posts))
			return authn.Reply{}, errors.New("script: accept posts exhausted")
		}
		u, err := url.Parse(q.URL)
		if err != nil || u.Host != "tara.ria.ee" {
			s.t.Errorf("the accept request is not on the TARA origin")
			return authn.Reply{}, errors.New("script: accept off origin")
		}
		if q.Follow {
			s.t.Error("the accept POST must not follow redirects itself")
		}
		reply := s.posts[s.served]
		s.served++
		return reply, nil
	case "":
		if !q.Follow {
			s.t.Error("the home-chain GET must ask the runtime to follow the approved redirects")
			return authn.Reply{}, errors.New("script: home GET without follow")
		}
		if s.home.Status == 0 {
			s.t.Error("the provider asked for the home chain when the script had none")
			return authn.Reply{}, errors.New("script: unscripted home chain")
		}
		s.homeCalls++
		return s.home, nil
	default:
		s.t.Errorf("the accept boundary requested route %q, want the declared ones", q.Route)
		return authn.Reply{}, errors.New("script: unscripted route")
	}
}

// postBodyCSRF returns the _csrf value one recorded accept POST carried.
func postBodyCSRF(t *testing.T, s *acceptScript, i int) string {
	t.Helper()
	if i >= len(s.rt.Requests) {
		t.Fatalf("the boundary sent %d requests, want more than %d", len(s.rt.Requests), i)
	}
	form, err := url.ParseQuery(string(s.rt.Requests[i].Body))
	if err != nil {
		t.Fatal("an accept POST body is not a form")
	}
	return form.Get("_csrf")
}

func wantProofLanded(t *testing.T, proof authn.Proof) {
	t.Helper()
	if proof.Kind != authn.Landed {
		t.Errorf("proof kind = %d, want the verified portal landing", proof.Kind)
	}
	if proof.ReturnToken != "" || proof.State != "" {
		t.Error("the landing proof carries a payload of its own")
	}
	if err := authn.ValidateProof(proof); err != nil {
		t.Errorf("the landing proof does not validate: %v", err)
	}
}

// TestAcceptFreshCSRFOnce ports the current chain's one bounded retry: TARA
// answers a spent token with a page that renders a fresh one instead of a
// redirect, and the boundary posts exactly once more with it. No third post
// is ever owed, and a page that is not a fresh token is not a retry case.
func TestAcceptFreshCSRFOnce(t *testing.T) {
	t.Run("a fresh token page is posted once more with the new token", func(t *testing.T) {
		s := newAcceptScript(t, testNow)
		s.posts = []authn.Reply{
			{Status: 200, Body: loginPageHTML(testCSRF2)},
			{Status: 302, Location: testReturn},
		}
		s.home = authn.Reply{Status: 200, URL: testHome}
		proof, err := acceptHome(context.Background(), s.rt, testStart, testCSRF)
		if err != nil {
			t.Fatalf("acceptHome: unexpected error %v", err)
		}
		wantProofLanded(t, proof)
		if s.served != 2 {
			t.Errorf("the boundary posted the accept %d times, want exactly 2", s.served)
		}
		if got := postBodyCSRF(t, s, 0); got != testCSRF {
			t.Error("the first accept POST did not carry the token it was handed")
		}
		if got := postBodyCSRF(t, s, 1); got != testCSRF2 {
			t.Error("the retry did not post the fresh token the first page rendered")
		}
		if s.homeCalls != 1 {
			t.Errorf("the boundary followed the home chain %d times, want exactly once", s.homeCalls)
		}
		// The retry case is a 2xx page: a refused answer is never retried.
		first := s.rt.Requests[0]
		if first.Route != acceptRoute {
			t.Errorf("the accept request names route %q, want the declared one", first.Route)
		}
		if first.Header["Content-Type"] != "application/x-www-form-urlencoded" {
			t.Error("the accept POST is not a form")
		}
		if first.Header["Accept"] != loginAccept || first.Header["X-Requested-With"] != "XMLHttpRequest" {
			t.Error("the accept POST lacks the headers TARA's AJAX endpoints demand")
		}
		if first.Header["Referer"] != taraOrigin+taraInitPath {
			t.Error("the accept POST names the wrong page as its referer")
		}
		if _, ok := first.Header["Origin"]; ok {
			t.Error("the provider set Origin; the broker derives it")
		}
	})

	t.Run("a second fresh token is not posted a third time", func(t *testing.T) {
		s := newAcceptScript(t, testNow)
		s.posts = []authn.Reply{
			{Status: 200, Body: loginPageHTML(testCSRF2)},
			{Status: 200, Body: loginPageHTML(testCSRF3)},
		}
		_, err := acceptHome(context.Background(), s.rt, testStart, testCSRF)
		if !errors.Is(err, errWrongReturn) {
			t.Fatalf("acceptHome: err = %v, want the fixed wrong-return failure", err)
		}
		if s.served != 2 {
			t.Errorf("the boundary posted the accept %d times; two bound it", s.served)
		}
		if s.homeCalls != 0 {
			t.Error("a chain that never started was followed anyway")
		}
		if strings.Contains(err.Error(), testCSRF2) || strings.Contains(err.Error(), testCSRF3) {
			t.Error("the failure echoed a CSRF token")
		}
	})

	t.Run("a refused answer is never retried", func(t *testing.T) {
		s := newAcceptScript(t, testNow)
		s.posts = []authn.Reply{{Status: 403, Body: loginPageHTML(testCSRF2)}}
		_, err := acceptHome(context.Background(), s.rt, testStart, testCSRF)
		if !errors.Is(err, errNotUnderstood) {
			t.Fatalf("acceptHome: err = %v, want the fixed not-understood failure", err)
		}
		if s.served != 1 {
			t.Errorf("a refused answer was posted %d times, want 1", s.served)
		}
	})

	t.Run("a success page without a fresh token is not a retry case", func(t *testing.T) {
		s := newAcceptScript(t, testNow)
		// The same token back: nothing fresh arrived, so there is no
		// second post, and a 2xx page is not the portal: wrong return.
		s.posts = []authn.Reply{{Status: 200, Body: loginPageHTML(testCSRF)}}
		_, err := acceptHome(context.Background(), s.rt, testStart, testCSRF)
		if !errors.Is(err, errWrongReturn) {
			t.Fatalf("acceptHome: err = %v, want the fixed wrong-return failure", err)
		}
		if s.served != 1 {
			t.Errorf("the boundary posted the accept %d times, want exactly 1", s.served)
		}
	})

	t.Run("the direct redirect needs no retry", func(t *testing.T) {
		s := newAcceptScript(t, testNow)
		s.posts = []authn.Reply{{Status: 302, Location: testReturn}}
		s.home = authn.Reply{Status: 200, URL: testHome}
		if _, err := acceptHome(context.Background(), s.rt, testStart, testCSRF); err != nil {
			t.Fatalf("acceptHome: unexpected error %v", err)
		}
		if s.served != 1 {
			t.Errorf("the boundary posted the accept %d times, want exactly 1", s.served)
		}
	})
}

// TestSMITLanding checks the SMIT route end to end through Run: it is
// Mobile-ID, it lands exactly on the portal it started from, its binding
// carries no GovSSO origin and no GovSSO cap, and a landing at GovSSO is
// refused.
func TestSMITLanding(t *testing.T) {
	cfg := Config{
		Start:      func() string { return smitStart },
		ExtraHosts: []string{"smit.example"},
		ViaGovSSO:  false,
	}
	b := Bind(cfg)
	if b.MaxAge != 0 {
		t.Error("the SMIT binding carries the GovSSO cap; it must not")
	}
	// Exactly the declared origins: the TARA rule with its five routes and
	// the configured SMIT extra host — no GovSSO origin, nothing missing,
	// nothing more.
	wantRules := []authn.OriginRule{
		{
			Origin: "https://tara.ria.ee",
			Routes: []authn.Route{
				{Key: "qr-init", Method: "POST", Path: "/auth/sid/qr-code/init", HTML: true},
				{Key: "qr-poll", Method: "GET", Path: "/auth/sid/qr-code/poll"},
				{Key: "mid-init", Method: "POST", Path: "/auth/mid/init", HTML: true},
				{Key: "mid-poll", Method: "GET", Path: "/auth/mid/poll"},
				{Key: "accept", Method: "POST", Path: "/auth/accept", HTML: true},
			},
			AllowRedirectGET: true,
		},
		{Origin: "https://smit.example", AllowRedirectGET: true},
	}
	if !reflect.DeepEqual(b.ProviderRoutes, wantRules) {
		t.Error("the SMIT provider rules are not exactly the declared chain")
	}
	if err := authn.ValidateBinding(b, smitPortal); err != nil {
		t.Fatalf("ValidateBinding: unexpected error %v", err)
	}

	t.Run("the chain returns to the exact portal once", func(t *testing.T) {
		s := newMidScript(t, testNow)
		s.startURL = smitStart
		s.landing = midGoodLanding()
		s.init = pending(midInitPage("4321", ""))
		s.polls = []authn.Reply{pending(`{"name":"COMPLETED"}`)}
		s.accept = authn.Reply{Status: 302, Location: smitPortal + "/auth/return"}
		s.home = authn.Reply{Status: 200, URL: smitPortal + "/fineid"}
		proof, err := runMidWith(t, s, b)
		if err != nil {
			t.Fatalf("Run: unexpected error %v", err)
		}
		wantProofLanded(t, proof)
		if s.accepts != 1 || s.homes != 1 {
			t.Errorf("the attempt posted the accept %d times and followed the chain %d times, want once and once",
				s.accepts, s.homes)
		}
		// The return GET asks for exactly the resolved Location of the
		// accept answer, and it is the runtime that follows the chain.
		if s.lastHome.URL != smitPortal+"/auth/return" {
			t.Error("the return GET did not target the resolved accept Location")
		}
		if !s.lastHome.Follow {
			t.Error("the return GET did not ask the runtime to follow the approved chain")
		}
		if s.lastHome.Route != "" {
			t.Error("the return GET named a route; it is a redirect target, asked for by URL")
		}
		for _, q := range s.rt.Requests {
			u, perr := url.Parse(q.URL)
			if perr != nil {
				t.Error("a request URL does not parse")
				continue
			}
			if strings.EqualFold(u.Hostname(), "govsso.ria.ee") {
				t.Error("the SMIT attempt requested the GovSSO host")
			}
		}
	})

	t.Run("a landing at GovSSO is refused", func(t *testing.T) {
		s := newMidScript(t, testNow)
		s.startURL = smitStart
		s.landing = midGoodLanding()
		s.init = pending(midInitPage("4321", ""))
		s.polls = []authn.Reply{pending(`{"name":"COMPLETED"}`)}
		s.accept = authn.Reply{Status: 302, Location: testReturn}
		s.home = authn.Reply{Status: 200, URL: govSSOOrigin + "/oauth2/done"}
		_, err := runMidWith(t, s, b)
		if !errors.Is(err, errWrongReturn) {
			t.Fatalf("Run: err = %v, want the fixed wrong-return failure", err)
		}
	})
}

// TestWrongReturn ports the current chain's demand: the attempt must end on
// the portal it started from, not on the issuer and not in failure.
func TestWrongReturn(t *testing.T) {
	cases := []struct {
		label  string
		posts  []authn.Reply
		home   authn.Reply
		wanted error
	}{
		{
			label:  "a chain that ends on the issuer itself is refused",
			posts:  []authn.Reply{{Status: 302, Location: testReturn}},
			home:   authn.Reply{Status: 200, URL: taraOrigin + "/auth/left"},
			wanted: errWrongReturn,
		},
		{
			label:  "a landing on another portal is refused",
			posts:  []authn.Reply{{Status: 302, Location: testReturn}},
			home:   authn.Reply{Status: 200, URL: "https://other.example/home"},
			wanted: errWrongReturn,
		},
		{
			label:  "a plain http landing is refused",
			posts:  []authn.Reply{{Status: 302, Location: testReturn}},
			home:   authn.Reply{Status: 200, URL: "http://minu.terviseportaal.ee/home"},
			wanted: errWrongReturn,
		},
		{
			label:  "a landing with a foreign port is refused",
			posts:  []authn.Reply{{Status: 302, Location: testReturn}},
			home:   authn.Reply{Status: 200, URL: "https://minu.terviseportaal.ee:8443/home"},
			wanted: errWrongReturn,
		},
		{
			label:  "a landing carrying userinfo is refused",
			posts:  []authn.Reply{{Status: 302, Location: testReturn}},
			home:   authn.Reply{Status: 200, URL: "https://someone@minu.terviseportaal.ee/home"},
			wanted: errWrongReturn,
		},
		{
			label:  "a failed landing is refused",
			posts:  []authn.Reply{{Status: 302, Location: testReturn}},
			home:   authn.Reply{Status: 403, URL: testHome},
			wanted: errWrongReturn,
		},
		{
			label:  "a landing still redirecting on the portal is refused",
			posts:  []authn.Reply{{Status: 302, Location: testReturn}},
			home:   authn.Reply{Status: 302, URL: testHome},
			wanted: errWrongReturn,
		},
		{
			label:  "a redirect without a target is refused",
			posts:  []authn.Reply{{Status: 302, Location: ""}},
			wanted: errNoHome,
		},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			s := newAcceptScript(t, testNow)
			s.posts = tc.posts
			s.home = tc.home
			_, err := acceptHome(context.Background(), s.rt, testStart, testCSRF)
			if !errors.Is(err, tc.wanted) {
				t.Fatalf("acceptHome: err = %v, want the fixed failure", err)
			}
			if strings.Contains(err.Error(), testCSRF) || strings.Contains(err.Error(), "MARKER") {
				t.Error("the failure echoed authentication material")
			}
		})
	}

	// The effective port may be written out: :443 on the portal is its own
	// origin and the attempt returns with a landing proof.
	t.Run("the effective port is accepted", func(t *testing.T) {
		s := newAcceptScript(t, testNow)
		s.posts = []authn.Reply{{Status: 302, Location: testReturn}}
		s.home = authn.Reply{Status: 200, URL: "https://minu.terviseportaal.ee:443" + testHomePath}
		proof, err := acceptHome(context.Background(), s.rt, testStart, testCSRF)
		if err != nil {
			t.Fatalf("acceptHome refused the effective port: %v", err)
		}
		wantProofLanded(t, proof)
	})
}

// TestAcceptRefusesBadArguments checks the boundary's own argument
// validation: it fails on fixed errors, not on a nil map or a panic, and
// before touching the runtime.
func TestAcceptRefusesBadArguments(t *testing.T) {
	rt := &authntest.Runtime{At: testNow}
	cases := []struct {
		label    string
		redirect string
		csrf     string
		nilRT    bool
		nilCtx   bool
		wanted   error
	}{
		{"a missing CSRF token is refused", testStart, "", false, false, errNoCSRF},
		{"a start without a portal is refused", "not a url", testCSRF, false, false, errBadStart},
		{"a start without a host is refused", "/just/a/path", testCSRF, false, false, errBadStart},
		{"a plain http start is refused", "http://minu.terviseportaal.ee/start", testCSRF, false, false, errBadStart},
		{"no runtime is refused", testStart, testCSRF, true, false, errNoRuntime},
		{"no context is refused", testStart, testCSRF, false, true, errNoContext},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			var r authn.Runtime = rt
			if tc.nilRT {
				r = nil
			}
			c := context.Background()
			if tc.nilCtx {
				c = nil
			}
			_, err := acceptHome(c, r, tc.redirect, tc.csrf)
			if !errors.Is(err, tc.wanted) {
				t.Fatalf("acceptHome: err = %v, want the fixed failure", err)
			}
			if len(rt.Requests) != 0 {
				t.Errorf("the refusal took %d requests, want none", len(rt.Requests))
			}
		})
	}
}

// TestFreshCSRF pins the ported predicate: only a successful answer that
// renders a token other than the one sent yields a retry token.
func TestFreshCSRF(t *testing.T) {
	fresh := authn.Reply{Status: 200, Body: loginPageHTML(testCSRF2)}
	if got := freshCSRF(fresh, testCSRF); got != testCSRF2 {
		t.Error("the fresh token was not returned")
	}
	same := authn.Reply{Status: 200, Body: loginPageHTML(testCSRF)}
	if got := freshCSRF(same, testCSRF); got != "" {
		t.Error("the token that was sent came back as fresh")
	}
	none := authn.Reply{Status: 200, Body: []byte("<html>kelme</html>")}
	if got := freshCSRF(none, testCSRF); got != "" {
		t.Error("a page without a token produced a retry token")
	}
	refused := authn.Reply{Status: 403, Body: loginPageHTML(testCSRF2)}
	if got := freshCSRF(refused, testCSRF); got != "" {
		t.Error("a refused answer produced a retry token")
	}
	redir := authn.Reply{Status: 302, Body: loginPageHTML(testCSRF2)}
	if got := freshCSRF(redir, testCSRF); got != "" {
		t.Error("a redirect produced a retry token")
	}
}
