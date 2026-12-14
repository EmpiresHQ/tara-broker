package tara

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The stand-ins a Mobile-ID test logs in with. They are not a real number and
// not a real personal code, and no failure message prints them: a test that
// finds them where they do not belong says only that.
const (
	midPhone = "+3725xxxxxxx"
	midCode  = "M1"
)

// midLogin is the Mobile-ID login every test of this file begins with.
var midLogin = LoginOptions{Method: LoginMobileID, Phone: midPhone, IDCode: midCode}

// beginMIDLogin starts a Mobile-ID attempt on the test service and returns its
// id.
func beginMIDLogin(t *testing.T, c *Core) string {
	t.Helper()
	id, err := c.BeginLogin(runService, midLogin)
	if err != nil {
		t.Fatalf("BeginLogin returned an error for a Mobile-ID login: %v", err)
	}
	if id == "" {
		t.Fatalf("BeginLogin returned an empty attempt id")
	}
	return id
}

// midPollRecords returns the requests the login sent to TARA's Mobile-ID poll
// endpoint, whatever their method.
func midPollRecords(p *fakeportal.Portal) []fakeportal.Recorded {
	var out []fakeportal.Recorded
	for _, rec := range p.Requests() {
		if rec.Path == "/auth/mid/poll" {
			out = append(out, rec)
		}
	}
	return out
}

func TestMobileIDHappyPath(t *testing.T) {
	c, p := newLoginTest(t)
	p.AddPerson(testPrincipalID, runPrincipalName)
	p.LoginAs(testPrincipalID)
	beginMIDLogin(t, c)

	// The exchange starts only after TARA's login page has handed out its CSRF
	// token, so the init request is the proof that the attempt reached TARA.
	p.WaitRequest(t, http.MethodPost, "/auth/mid/init")

	// TARA shows the control code the phone's SIM shows as well; the view must
	// carry it, or the human cannot compare the two.
	eventually(t, "the Mobile-ID login never showed a control code", func() bool {
		return loginOf(c).ControlCode != ""
	})
	view := loginOf(c)
	if view.ControlCode != "4321" {
		t.Fatalf("the control code is %q, want %q", view.ControlCode, "4321")
	}
	if view.Method != LoginMobileID {
		t.Fatalf("the attempt's method is %q, want %q", view.Method, LoginMobileID)
	}
	if view.State != loginStatePending || view.Error != "" {
		t.Fatalf("a Mobile-ID attempt before the confirmation is in state %q with error %q, want %q",
			view.State, view.Error, loginStatePending)
	}

	// The phone answers only after the attempt has polled, which is how the
	// confirmation reaches a live exchange.
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return len(midPollRecords(p)) >= 1 })
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

	if view := loginOf(c); view.State != loginStateDone {
		t.Fatalf("the Mobile-ID login ended in state %q with error %q, want %q",
			view.State, view.Error, loginStateDone)
	}

	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if status.State != StateConnected {
		t.Fatalf("a completed Mobile-ID login left the service in state %q, want %q",
			status.State, StateConnected)
	}
	if status.Principal == nil {
		t.Fatalf("a connected service reports no principal")
	}
	if status.Principal.ID != testPrincipalID || status.Principal.Name != runPrincipalName {
		t.Fatalf("the principal is not the person who confirmed the Mobile-ID login")
	}
	if status.ExpiresAt.IsZero() {
		t.Fatalf("a connected service reports no expiry")
	}
}

func TestMobileIDNeedsPhoneAndCode(t *testing.T) {
	cases := []struct {
		name string
		opt  LoginOptions
	}{
		{name: "no phone", opt: LoginOptions{Method: LoginMobileID, IDCode: midCode}},
		{name: "no personal code", opt: LoginOptions{Method: LoginMobileID, Phone: midPhone}},
		{name: "neither", opt: LoginOptions{Method: LoginMobileID}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, p := newLoginTest(t)

			id, err := c.BeginLogin(runService, tc.opt)
			if id != "" {
				t.Fatalf("BeginLogin returned an attempt id together with a refusal")
			}
			if err == nil || err.Error() != "bad_request: phone number and personal code are required" {
				t.Fatalf("BeginLogin returned %v, want the fixed refusal of section E3-T19", err)
			}
			if code := CodeOf(err); code != CodeBadRequest {
				t.Fatalf("BeginLogin gave code %q, want %q", code, CodeBadRequest)
			}
			if view := c.Login(runService); view != (LoginView{}) {
				t.Fatalf("a refused Mobile-ID login left an attempt in state %q behind", view.State)
			}
			if got := stateOf(testSvc(t, c)); got != StateNotConnected {
				t.Fatalf("a refused Mobile-ID login put the service in state %q, want %q",
					got, StateNotConnected)
			}
			// A refused attempt does nothing at all: it must not reach TARA.
			if n := len(p.Requests()); n != 0 {
				t.Fatalf("a refused Mobile-ID login sent %d requests, want none", n)
			}
		})
	}
}

func TestControlCodeSkipsLongerNumbers(t *testing.T) {
	// A Mobile-ID page may name the personal code before the control code, and
	// the word the control code follows may be part of another word. Only a
	// four-digit number that stands alone is the code the phone shows; a longer
	// number that happens to start with four digits is not.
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
			switch {
			case got == tc.want:
			case tc.want == "":
				t.Fatalf("a page that shows no control code yielded one")
			default:
				t.Fatalf("the code read from the page is not the four-digit code the page shows")
			}
		})
	}
}

func TestMobileIDWithoutControlCodeFails(t *testing.T) {
	c, p := newLoginTest(t)
	p.AddPerson(testPrincipalID, runPrincipalName)
	p.LoginAs(testPrincipalID)

	// TARA answered the init with a page that shows no comparison code. Nobody
	// can compare a code that is not there, so the exchange must not go on.
	p.FailNext(http.MethodPost, "/auth/mid/init", http.StatusOK, "<html><body>no code here</body></html>")
	beginMIDLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/mid/init")
	p.Confirm()

	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

	view := loginOf(c)
	if view.State != loginStateFailed {
		t.Fatalf("a Mobile-ID page without a control code ended in state %q, want %q",
			view.State, loginStateFailed)
	}
	if view.Error != "the login page was not understood" {
		t.Fatalf("a Mobile-ID page without a control code failed with %q, want %q",
			view.Error, "the login page was not understood")
	}
	if got := stateOf(testSvc(t, c)); got != StateNotConnected {
		t.Fatalf("an attempt without a control code left the service in state %q, want %q",
			got, StateNotConnected)
	}
	if n := len(midPollRecords(p)); n != 0 {
		t.Fatalf("an attempt without a control code polled TARA %d times, want none", n)
	}
}

func TestMobileIDIgnoresDeviceLink(t *testing.T) {
	c, p := newLoginTest(t)
	p.AddPerson(testPrincipalID, runPrincipalName)
	p.LoginAs(testPrincipalID)

	// Only the QR exchange has a device link. An answer of the Mobile-ID poll that
	// carries one anyway is not TARA's to show: the field belongs to the QR code
	// and the view must not echo it.
	p.FailNext(http.MethodGet, "/auth/mid/poll", http.StatusOK,
		`{"name":"PENDING","status":"PENDING","deviceLink":"https://smart-id.com/device-link/?sessionToken=leaked"}`)
	beginMIDLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/mid/init")

	// The second poll proves the first, injected answer has been processed: the
	// exchange polls one answer after another.
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return len(midPollRecords(p)) >= 2 })
	if link := loginOf(c).DeviceLink; link != "" {
		t.Fatalf("a Mobile-ID attempt shows a device link TARA never gave it")
	}

	// Ignoring the field leaves the exchange itself working.
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })
	if view := loginOf(c); view.State != loginStateDone {
		t.Fatalf("the Mobile-ID login ended in state %q with error %q, want %q",
			view.State, view.Error, loginStateDone)
	}
}

func TestMobileIDPollUsesGET(t *testing.T) {
	c, p := newLoginTest(t)
	beginMIDLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/mid/init")

	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return len(midPollRecords(p)) >= 1 })

	// TARA treats a POST as a duplicate request and ends the whole login
	// session, so every poll of the Mobile-ID exchange is a GET of the page TARA
	// started at the init.
	polls := midPollRecords(p)
	if len(polls) == 0 {
		t.Fatalf("the Mobile-ID login never polled TARA")
	}
	for _, rec := range polls {
		if rec.Method != http.MethodGet {
			t.Fatalf("a Mobile-ID poll was sent as %s, want %s", rec.Method, http.MethodGet)
		}
		if got := rec.Header.Get("Referer"); got != p.TARAURL+"/auth/mid/init" {
			t.Fatalf("the Mobile-ID poll names %q as its referer, want the init page", got)
		}
	}
}

func TestMobileIDSecretsNotKept(t *testing.T) {
	c, p := newLoginTest(t)
	beginMIDLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/mid/init")

	// The exchange has answered once a control code is there, which is the moment
	// the view and the attempt carry everything they ever hold.
	eventually(t, "the Mobile-ID login never showed a control code", func() bool {
		return loginOf(c).ControlCode != ""
	})

	// The number and the personal code live in the exchange and nowhere else: a
	// view or an attempt that carries them hands them to the dashboard, to a log
	// or to a stack trace.
	view := fmt.Sprintf("%+v", loginOf(c))
	if strings.Contains(view, midPhone) {
		t.Fatalf("the login view carries the phone number")
	}
	if strings.Contains(view, midCode) {
		t.Fatalf("the login view carries the personal code")
	}

	s := testSvc(t, c)
	s.mu.Lock()
	attempt := fmt.Sprintf("%+v", s.login)
	s.mu.Unlock()
	if attempt == "" {
		t.Fatalf("the service holds no attempt to inspect")
	}
	if strings.Contains(attempt, midPhone) {
		t.Fatalf("the login attempt keeps the phone number")
	}
	if strings.Contains(attempt, midCode) {
		t.Fatalf("the login attempt keeps the personal code")
	}

	// Close is the other path that might print them: a login cancelled in
	// flight must end like any other.
	closed := make(chan struct{})
	go func() {
		c.Close()
		close(closed)
	}()
	waitClosed(t, "Close did not return after a Mobile-ID login", closed)
}
