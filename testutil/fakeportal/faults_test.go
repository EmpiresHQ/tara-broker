package fakeportal

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

// faultSetup returns a portal with a principal, two children and one live
// session, which is what every switch test needs.
func faultSetup(t *testing.T) (*Portal, string) {
	t.Helper()
	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	p.AddPerson("A", "Laps Lapsik")
	p.AddPerson("B", "Teine Laps")
	p.AddChild("P1", "A")
	p.AddChild("P1", "B")
	return p, p.NewSession("P1")
}

// dataRequest builds the GET /api/data request the core will send: the session
// cookie and the personal code of the subject it asks for.
func dataRequest(t *testing.T, p *Portal, session string) *http.Request {
	t.Helper()
	req := testRequest(t, "GET", p.URL+"/api/data", "", session)
	req.Header.Set(personalCodeHeader, "P1")
	return req
}

// switchBody is the body of a switch to id.
func switchBody(id string) string {
	return `{"id":{"root":"` + personalCodeRoot + `","extension":"` + id + `"}}`
}

// switchRequest builds a structurally valid switch to target.
func switchRequest(t *testing.T, p *Portal, session, target string) *http.Request {
	t.Helper()
	req := testRequest(t, "PUT", p.URL+"/api/auth/current-user", switchBody(target), session)
	req.Header.Set("Content-Type", switchContentType)
	return req
}

// answer is what one request on its own goroutine ended with.
type answer struct {
	resp *http.Response
	err  error
}

// sendAsync sends req through the portal's transport on its own goroutine, so
// that the test can watch a request that is being held. It never calls t, which
// is not safe from another goroutine.
func sendAsync(p *Portal, req *http.Request) <-chan answer {
	ch := make(chan answer, 1)
	go func() {
		resp, err := p.Transport().RoundTrip(req)
		ch <- answer{resp: resp, err: err}
	}()
	return ch
}

// waitAnswer waits up to d of real time for one answer.
func waitAnswer(t *testing.T, ch <-chan answer, d time.Duration) answer {
	t.Helper()
	select {
	case a := <-ch:
		return a
	case <-time.After(d):
		t.Fatal("the request was not answered in time")
		return answer{}
	}
}

// TestFailNextIsOneShot checks that FailNext answers exactly one request, with
// the injected status and body, and that the following requests reach the route
// again.
func TestFailNextIsOneShot(t *testing.T) {
	p, session := faultSetup(t)
	p.SetData("/api/data", "P1", `{"result":["x"]}`)

	p.FailNext("GET", "/api/data", http.StatusInternalServerError, "injected body")
	resp := roundTrip(t, p, dataRequest(t, p, session))
	requireStatus(t, resp, http.StatusInternalServerError)
	requireBody(t, resp, "injected body")

	resp = roundTrip(t, p, dataRequest(t, p, session))
	requireStatus(t, resp, http.StatusOK)
	requireBody(t, resp, `{"result":["x"]}`)

	// A failure registered for another method or path leaves this request alone.
	p.FailNext("PUT", "/api/data", http.StatusBadGateway, "")
	p.FailNext("GET", "/api/elsewhere", http.StatusBadGateway, "")
	resp = roundTrip(t, p, dataRequest(t, p, session))
	requireStatus(t, resp, http.StatusOK)

	// Failures are checked before the route's own logic: a request the route
	// would refuse still gets the injected answer.
	dead := p.NewSession("P1")
	p.Expire(dead)
	p.FailNext("GET", "/api/data", http.StatusServiceUnavailable, "")
	resp = roundTrip(t, p, dataRequest(t, p, dead))
	requireStatus(t, resp, http.StatusServiceUnavailable)
}

// TestFailAlways checks that FailAlways answers every matching request until
// ClearFailures, that a one-shot failure is used first, and that other requests
// are served normally meanwhile.
func TestFailAlways(t *testing.T) {
	p, session := faultSetup(t)
	p.SetData("/api/data", "P1", `{"result":["x"]}`)
	p.FailAlways("GET", "/sso/refresh", http.StatusBadGateway, "always")

	for i := 0; i < 3; i++ {
		resp := roundTrip(t, p, testRequest(t, "GET", p.URL+"/sso/refresh", "", session))
		requireStatus(t, resp, http.StatusBadGateway)
		requireBody(t, resp, "always")
	}

	// A one-shot failure for the same request is used before the standing one.
	p.FailNext("GET", "/sso/refresh", http.StatusInternalServerError, "once")
	resp := roundTrip(t, p, testRequest(t, "GET", p.URL+"/sso/refresh", "", session))
	requireStatus(t, resp, http.StatusInternalServerError)
	requireBody(t, resp, "once")
	resp = roundTrip(t, p, testRequest(t, "GET", p.URL+"/sso/refresh", "", session))
	requireStatus(t, resp, http.StatusBadGateway)

	// Everything else is served by its route while the failure stands.
	resp = roundTrip(t, p, dataRequest(t, p, session))
	requireStatus(t, resp, http.StatusOK)

	p.ClearFailures()
	resp = roundTrip(t, p, testRequest(t, "GET", p.URL+"/sso/refresh", "", session))
	requireStatus(t, resp, http.StatusOK)
	requireBody(t, resp, "")
}

// TestTransportErrorNext checks that the RoundTripper itself fails once and that
// the request is still recorded.
func TestTransportErrorNext(t *testing.T) {
	p, session := faultSetup(t)
	p.TransportErrorNext("GET", "/api/data")

	resp, err := p.Transport().RoundTrip(dataRequest(t, p, session))
	if resp != nil {
		t.Fatal("the injected transport failure returned a response")
	}
	if err == nil {
		t.Fatal("the injected transport failure returned no error")
	}
	if err.Error() == "" {
		t.Fatal("the injected transport failure carries no message")
	}
	if got := len(p.Requests()); got != 1 {
		t.Fatalf("the fake recorded %d requests, want 1", got)
	}

	// One shot: the next request is answered normally.
	resp = roundTrip(t, p, dataRequest(t, p, session))
	requireStatus(t, resp, http.StatusOK)

	// A transport failure for another method leaves this request alone.
	p.TransportErrorNext("PUT", "/api/data")
	resp = roundTrip(t, p, dataRequest(t, p, session))
	requireStatus(t, resp, http.StatusOK)
}

// TestHoldAndRelease checks that a request waits while it is held, is answered
// when the hold is released, and that later requests are no longer held.
func TestHoldAndRelease(t *testing.T) {
	p, session := faultSetup(t)
	p.SetData("/api/data", "P1", `{"result":["x"]}`)

	release := p.Hold("GET", "/api/data")
	if release == nil {
		t.Fatal("Hold returned no release function")
	}
	defer release()

	ch := sendAsync(p, dataRequest(t, p, session))
	p.WaitRequest(t, "GET", "/api/data")

	select {
	case a := <-ch:
		if a.err != nil {
			t.Fatalf("the held request failed: %v", a.err)
		}
		t.Fatal("the held request was answered before release was called")
	case <-time.After(50 * time.Millisecond):
	}

	release()
	a := waitAnswer(t, ch, 2*time.Second)
	if a.err != nil {
		t.Fatalf("the released request failed: %v", a.err)
	}
	requireStatus(t, a.resp, http.StatusOK)
	requireBody(t, a.resp, `{"result":["x"]}`)

	// The hold is gone: a later request needs no release.
	resp := roundTrip(t, p, dataRequest(t, p, session))
	requireStatus(t, resp, http.StatusOK)

	// Releasing twice is harmless.
	release()
}

// TestHoldEndsWithContext checks that a held request ends when its context ends,
// with that context's error.
func TestHoldEndsWithContext(t *testing.T) {
	p, session := faultSetup(t)

	release := p.Hold("GET", "/api/data")
	if release == nil {
		t.Fatal("Hold returned no release function")
	}
	defer release()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := sendAsync(p, dataRequest(t, p, session).WithContext(ctx))
	p.WaitRequest(t, "GET", "/api/data")

	select {
	case a := <-ch:
		if a.err != nil {
			t.Fatalf("the held request failed before its context ended: %v", a.err)
		}
		t.Fatal("the held request was answered before its context ended")
	case <-time.After(20 * time.Millisecond):
	}

	cancel()
	a := waitAnswer(t, ch, 2*time.Second)
	if !errors.Is(a.err, context.Canceled) {
		t.Fatalf("the cancelled request ended with %v, want context.Canceled", a.err)
	}
	if a.resp != nil {
		t.Fatal("the cancelled request was answered with a response")
	}

	// The hold outlives the request it ended: a new request is held again until
	// release, which the deferred call does.
	ch2 := sendAsync(p, dataRequest(t, p, session))
	select {
	case a := <-ch2:
		if a.err != nil {
			t.Fatalf("the second held request failed: %v", a.err)
		}
		t.Fatal("the hold did not survive the request it ended")
	case <-time.After(20 * time.Millisecond):
	}
	release()
	if a := waitAnswer(t, ch2, 2*time.Second); a.err != nil {
		t.Fatalf("the released request failed: %v", a.err)
	}
}

// TestSwitchModeNormal checks the portal's own behaviour, which is the zero
// value of SwitchMode and what SetSwitchMode(SwitchNormal) restores.
func TestSwitchModeNormal(t *testing.T) {
	p, session := faultSetup(t)

	// No SetSwitchMode call: the default is normal.
	resp := roundTrip(t, p, switchRequest(t, p, session, "A"))
	requireStatus(t, resp, http.StatusOK)
	requireBody(t, resp, "")
	if got := p.Subject(session); got != "A" {
		t.Fatal("the default switch mode did not change the subject")
	}

	p.SetSwitchMode(SwitchNormal)
	resp = roundTrip(t, p, switchRequest(t, p, session, "P1"))
	requireStatus(t, resp, http.StatusOK)
	if got := p.Subject(session); got != "P1" {
		t.Fatal("SwitchNormal did not change the subject")
	}

	// Normal mode still refuses anybody but the principal and its children.
	resp = roundTrip(t, p, switchRequest(t, p, session, "Q"))
	requireStatus(t, resp, http.StatusNotFound)
	requireBody(t, resp, `{"code":"","params":{}}`)
	if got := p.Subject(session); got != "P1" {
		t.Fatal("a refused switch changed the subject")
	}
}

// TestSwitchModeApplyThenHang checks that the switch is applied and that the
// request ends only when its context does.
func TestSwitchModeApplyThenHang(t *testing.T) {
	p, session := faultSetup(t)
	p.SetSwitchMode(SwitchApplyThenHang)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := sendAsync(p, switchRequest(t, p, session, "A").WithContext(ctx))

	// The change is in place while the request is still open.
	Eventually(t, func() bool { return p.Subject(session) == "A" })
	select {
	case a := <-ch:
		if a.err != nil {
			t.Fatalf("the hanging switch failed: %v", a.err)
		}
		t.Fatal("the hanging switch returned a response before its context ended")
	case <-time.After(20 * time.Millisecond):
	}

	cancel()
	a := waitAnswer(t, ch, 2*time.Second)
	if !errors.Is(a.err, context.Canceled) {
		t.Fatalf("the hanging switch ended with %v, want context.Canceled", a.err)
	}
	if a.resp != nil {
		t.Fatal("the hanging switch was answered with a response")
	}
}

// TestSwitchModeError500 checks that a 500 is answered and nothing is applied.
func TestSwitchModeError500(t *testing.T) {
	p, session := faultSetup(t)
	p.SetSwitchMode(SwitchError500)

	resp := roundTrip(t, p, switchRequest(t, p, session, "A"))
	requireStatus(t, resp, http.StatusInternalServerError)
	requireBody(t, resp, "")
	if got := p.Subject(session); got != "P1" {
		t.Fatal("a failed switch changed the subject")
	}
}

// TestSwitchModeError500Applied checks the ambiguous case: 500, but the portal
// did change the subject.
func TestSwitchModeError500Applied(t *testing.T) {
	p, session := faultSetup(t)
	p.SetSwitchMode(SwitchError500Applied)

	resp := roundTrip(t, p, switchRequest(t, p, session, "A"))
	requireStatus(t, resp, http.StatusInternalServerError)
	requireBody(t, resp, "")
	if got := p.Subject(session); got != "A" {
		t.Fatal("an applied switch that answered 500 left the subject alone")
	}
}

// TestSwitchModeOKNotApplied checks the other ambiguous case: 200, but the
// subject did not change.
func TestSwitchModeOKNotApplied(t *testing.T) {
	p, session := faultSetup(t)
	p.SetSwitchMode(SwitchOKNotApplied)

	resp := roundTrip(t, p, switchRequest(t, p, session, "A"))
	requireStatus(t, resp, http.StatusOK)
	requireBody(t, resp, "")
	if got := p.Subject(session); got != "P1" {
		t.Fatal("a switch that answered 200 without applying changed the subject")
	}
}

// TestSwitchModeApplyLate checks that the switch lands only when ApplyPending is
// called, and that it lands exactly once.
func TestSwitchModeApplyLate(t *testing.T) {
	p, session := faultSetup(t)
	p.SetSwitchMode(SwitchApplyLate)

	resp := roundTrip(t, p, switchRequest(t, p, session, "A"))
	requireStatus(t, resp, http.StatusInternalServerError)
	if got := p.Subject(session); got != "P1" {
		t.Fatal("the postponed switch was applied before ApplyPending")
	}

	p.ApplyPending()
	if got := p.Subject(session); got != "A" {
		t.Fatal("ApplyPending did not perform the postponed switch")
	}

	// The postponed switch is spent: a second ApplyPending changes nothing.
	p.SetSubject(session, "P1")
	p.ApplyPending()
	if got := p.Subject(session); got != "P1" {
		t.Fatal("a second ApplyPending applied the same switch again")
	}

	// A refused identity is never postponed.
	resp = roundTrip(t, p, switchRequest(t, p, session, "Q"))
	requireStatus(t, resp, http.StatusInternalServerError)
	p.ApplyPending()
	if got := p.Subject(session); got != "P1" {
		t.Fatal("ApplyPending applied an identity the portal refuses")
	}
}

// TestChildToChildDenied checks that only a change from one child of the
// principal to a different child is refused while the flag is on.
func TestChildToChildDenied(t *testing.T) {
	p, session := faultSetup(t)

	// With the flag off, one child is swapped for the other.
	resp := roundTrip(t, p, switchRequest(t, p, session, "A"))
	requireStatus(t, resp, http.StatusOK)
	resp = roundTrip(t, p, switchRequest(t, p, session, "B"))
	requireStatus(t, resp, http.StatusOK)
	if got := p.Subject(session); got != "B" {
		t.Fatal("a child-to-child switch did not change the subject")
	}

	p.SetChildToChildDenied(true)
	p.SetSubject(session, "A")

	// From one child to another child: the portal's 404, nothing changes.
	resp = roundTrip(t, p, switchRequest(t, p, session, "B"))
	requireStatus(t, resp, http.StatusNotFound)
	requireBody(t, resp, `{"code":"","params":{}}`)
	if got := p.Subject(session); got != "A" {
		t.Fatal("a refused child-to-child switch changed the subject")
	}

	// A child may still go back to the principal.
	resp = roundTrip(t, p, switchRequest(t, p, session, "P1"))
	requireStatus(t, resp, http.StatusOK)
	if got := p.Subject(session); got != "P1" {
		t.Fatal("a child could not switch back to the principal")
	}

	// The principal may still take a child, and a child may repeat itself.
	resp = roundTrip(t, p, switchRequest(t, p, session, "B"))
	requireStatus(t, resp, http.StatusOK)
	resp = roundTrip(t, p, switchRequest(t, p, session, "B"))
	requireStatus(t, resp, http.StatusOK)
	if got := p.Subject(session); got != "B" {
		t.Fatal("a switch to the current subject was refused")
	}

	p.SetChildToChildDenied(false)
	resp = roundTrip(t, p, switchRequest(t, p, session, "A"))
	requireStatus(t, resp, http.StatusOK)
	if got := p.Subject(session); got != "A" {
		t.Fatal("child-to-child still refused after the flag was cleared")
	}
}

// TestSetCookieNext checks that one response carries one extra Set-Cookie
// header, byte for byte as the cookie writes itself.
func TestSetCookieNext(t *testing.T) {
	p, session := faultSetup(t)
	c := &http.Cookie{
		Name:     sessionCookieName,
		Value:    "rotated",
		Path:     "/",
		Secure:   true,
		HttpOnly: true,
	}
	p.SetCookieNext("GET", "/sso/refresh", c)

	resp := roundTrip(t, p, testRequest(t, "GET", p.URL+"/sso/refresh", "", session))
	requireStatus(t, resp, http.StatusOK)
	got := resp.Header.Values("Set-Cookie")
	if len(got) != 1 {
		t.Fatalf("the response carries %d Set-Cookie headers, want 1", len(got))
	}
	if got[0] != c.String() {
		t.Fatal("Set-Cookie differs from the injected cookie")
	}

	// One shot: the next response carries none.
	resp = roundTrip(t, p, testRequest(t, "GET", p.URL+"/sso/refresh", "", session))
	if got := resp.Header.Values("Set-Cookie"); len(got) != 0 {
		t.Fatalf("the next response carries %d Set-Cookie headers, want 0", len(got))
	}

	// A cookie registered for another method or path is not sent here.
	p.SetCookieNext("PUT", "/sso/refresh", c)
	p.SetCookieNext("GET", "/sso/token-info", c)
	resp = roundTrip(t, p, testRequest(t, "GET", p.URL+"/sso/refresh", "", session))
	if got := resp.Header.Values("Set-Cookie"); len(got) != 0 {
		t.Fatalf("a cookie for another request was sent, %d headers", len(got))
	}
}

// TestWaitRequestSeesHeldRequest checks that a request is visible to
// WaitRequest while it is still being held, and that a request that arrived
// earlier is seen at once.
func TestWaitRequestSeesHeldRequest(t *testing.T) {
	// The bubble makes time virtual: the request of this test is delayed by a
	// sleep, so WaitRequest has to wait for it instead of returning at once.
	synctest.Test(t, func(t *testing.T) {
		p, session := faultSetup(t)

		release := p.Hold("GET", "/api/data")
		if release == nil {
			t.Fatal("Hold returned no release function")
		}
		defer release()

		// The request is built here, on the test goroutine, and only sent from the
		// other one: no testing helper runs off the test goroutine.
		req := dataRequest(t, p, session)
		ch := make(chan answer, 1)
		go func() {
			time.Sleep(time.Second)
			resp, err := p.Transport().RoundTrip(req)
			ch <- answer{resp: resp, err: err}
		}()

		p.WaitRequest(t, "GET", "/api/data")

		// At this moment the request is recorded and still unanswered. The count is
		// asserted after the request has finished, so that a failed check never
		// leaves the sender goroutine behind in the bubble.
		recordedAtArrival := requestsLike(p, "GET", "/api/data")
		select {
		case a := <-ch:
			if a.err != nil {
				t.Fatalf("the held request failed: %v", a.err)
			}
			t.Fatal("the request was answered although it is held")
		case <-time.After(2 * time.Second):
		}

		release()
		select {
		case a := <-ch:
			if a.err != nil {
				t.Fatalf("the released request failed: %v", a.err)
			}
			requireStatus(t, a.resp, http.StatusOK)
		case <-time.After(2 * time.Second):
			t.Fatal("the released request was never answered")
		}
		if recordedAtArrival != 1 {
			t.Fatalf("%d matching requests were recorded when WaitRequest returned, want 1", recordedAtArrival)
		}

		// A request that already arrived is seen at once.
		p.WaitRequest(t, "GET", "/api/data")
	})
}

// requestsLike counts the requests the fake recorded with this method and path.
func requestsLike(p *Portal, method, path string) int {
	n := 0
	for _, rec := range p.Requests() {
		if rec.Method == method && rec.Path == path {
			n++
		}
	}
	return n
}

// TestHeldRequestKeepsTheFaultsItArrivedWith checks that what a test registers
// after a request has arrived belongs to the requests that arrive later, never
// to the one that is already there and held.
func TestHeldRequestKeepsTheFaultsItArrivedWith(t *testing.T) {
	p, session := faultSetup(t)
	p.SetData("/api/data", "P1", `{"result":["x"]}`)

	release := p.Hold("GET", "/api/data")
	if release == nil {
		t.Fatal("Hold returned no release function")
	}
	defer release()

	ch := sendAsync(p, dataRequest(t, p, session))
	p.WaitRequest(t, "GET", "/api/data")

	// Registered while the request is held: this failure belongs to the next
	// request, not to the one that arrived first.
	p.FailNext("GET", "/api/data", http.StatusServiceUnavailable, "late")
	release()

	a := waitAnswer(t, ch, 2*time.Second)
	if a.err != nil {
		t.Fatalf("the held request failed: %v", a.err)
	}
	requireStatus(t, a.resp, http.StatusOK)
	requireBody(t, a.resp, `{"result":["x"]}`)

	resp := roundTrip(t, p, dataRequest(t, p, session))
	requireStatus(t, resp, http.StatusServiceUnavailable)
	requireBody(t, resp, "late")
}

// TestHangKeepsThePendingCookie checks that a switch that never answers does not
// use up the Set-Cookie header registered for it.
func TestHangKeepsThePendingCookie(t *testing.T) {
	p, session := faultSetup(t)
	c := &http.Cookie{Name: sessionCookieName, Value: "rotated", Path: "/"}
	p.SetSwitchMode(SwitchApplyThenHang)
	p.SetCookieNext("PUT", "/api/auth/current-user", c)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := sendAsync(p, switchRequest(t, p, session, "A").WithContext(ctx))
	Eventually(t, func() bool { return p.Subject(session) == "A" })
	cancel()

	a := waitAnswer(t, ch, 2*time.Second)
	if !errors.Is(a.err, context.Canceled) {
		t.Fatalf("the hanging switch ended with %v, want context.Canceled", a.err)
	}
	if a.resp != nil {
		t.Fatal("the hanging switch was answered with a response")
	}

	// The cookie is still pending: the next response for this request carries it.
	p.SetSwitchMode(SwitchNormal)
	resp := roundTrip(t, p, switchRequest(t, p, session, "P1"))
	requireStatus(t, resp, http.StatusOK)
	got := resp.Header.Values("Set-Cookie")
	if len(got) != 1 {
		t.Fatalf("the response carries %d Set-Cookie headers, want 1", len(got))
	}
	if got[0] != c.String() {
		t.Fatal("Set-Cookie differs from the injected cookie")
	}
}

// TestUnknownHostUsesNoFaults checks that a host the fake does not serve fails
// without an answer, without using up a failure and without waiting for a hold,
// and that the request is recorded all the same.
func TestUnknownHostUsesNoFaults(t *testing.T) {
	p, session := faultSetup(t)
	p.SetData("/api/data", "P1", `{"result":["x"]}`)

	unknown := func(path string) *http.Request {
		return testRequest(t, "GET", "https://elsewhere.test"+path, "", session)
	}

	// A failure for a path does not turn an unknown host into an answer.
	p.FailNext("GET", "/api/data", http.StatusServiceUnavailable, "")
	resp, err := p.Transport().RoundTrip(unknown("/api/data"))
	if resp != nil {
		t.Fatal("an unknown host was answered with a response")
	}
	if err == nil {
		t.Fatal("an unknown host did not fail")
	}
	if got := len(p.Requests()); got != 1 {
		t.Fatalf("the fake recorded %d requests, want 1", got)
	}

	// The failure is still due for the host the fake serves.
	resp = roundTrip(t, p, dataRequest(t, p, session))
	requireStatus(t, resp, http.StatusServiceUnavailable)

	// A hold for a path does not keep an unknown host waiting either.
	release := p.Hold("GET", "/api/nowhere")
	if release == nil {
		t.Fatal("Hold returned no release function")
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	resp, err = p.Transport().RoundTrip(unknown("/api/nowhere").WithContext(ctx))
	if resp != nil || err == nil {
		t.Fatal("an unknown host was answered with a response")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("a held path made the unknown host wait instead of failing at once")
	}
}

// TestChildToChildDeniedInEverySwitchMode checks that the child-to-child refusal
// comes before the switch mode of faults.go: it answers the portal's 404 in
// every mode, and neither applies nor postpones the change.
func TestChildToChildDeniedInEverySwitchMode(t *testing.T) {
	modes := []struct {
		name string
		mode SwitchMode
	}{
		{"normal", SwitchNormal},
		{"apply-then-hang", SwitchApplyThenHang},
		{"error-500", SwitchError500},
		{"error-500-applied", SwitchError500Applied},
		{"ok-not-applied", SwitchOKNotApplied},
		{"apply-late", SwitchApplyLate},
	}
	for _, tc := range modes {
		t.Run(tc.name, func(t *testing.T) {
			p, session := faultSetup(t)
			p.SetChildToChildDenied(true)
			p.SetSwitchMode(tc.mode)
			p.SetSubject(session, "A")

			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			resp, err := p.Transport().RoundTrip(switchRequest(t, p, session, "B").WithContext(ctx))
			if err != nil {
				t.Fatalf("the refused switch failed: %v", err)
			}
			requireStatus(t, resp, http.StatusNotFound)
			requireBody(t, resp, `{"code":"","params":{}}`)
			if got := p.Subject(session); got != "A" {
				t.Fatal("a refused child-to-child switch changed the subject")
			}

			p.ApplyPending()
			if got := p.Subject(session); got != "A" {
				t.Fatal("a refused child-to-child switch was postponed")
			}
		})
	}
}

// TestFaultArgumentsAreValidated checks what the injection methods do with
// arguments they cannot use: they stay inert instead of answering something
// nonsense or panicking.
func TestFaultArgumentsAreValidated(t *testing.T) {
	p, session := faultSetup(t)
	p.TransportErrorNext("", "")
	p.FailNext("GET", "/api/data", 0, "no status")
	p.FailNext("GET", "/api/data", 1000, "no status")
	p.FailAlways("GET", "/api/elsewhere", -1, "no status")
	p.SetCookieNext("GET", "/api/data", nil)

	// None of that changes what the routes answer.
	resp := roundTrip(t, p, dataRequest(t, p, session))
	requireStatus(t, resp, http.StatusOK)
	if got := resp.Header.Values("Set-Cookie"); len(got) != 0 {
		t.Fatalf("a nil cookie produced %d Set-Cookie headers", len(got))
	}

	// A hold with an empty path holds nothing, and its release is still safe.
	release := p.Hold("", "")
	if release == nil {
		t.Fatal("Hold returned no release function for an empty path")
	}
	release()
	release()

	// An unknown switch mode is ignored, and ApplyPending with nothing pending
	// does nothing.
	p.SetSwitchMode(SwitchMode(99))
	resp = roundTrip(t, p, switchRequest(t, p, session, "A"))
	requireStatus(t, resp, http.StatusOK)
	if got := p.Subject(session); got != "A" {
		t.Fatal("an unknown switch mode did not behave like the normal one")
	}
	p.ApplyPending()
	// ClearFailures with nothing registered is harmless.
	p.ClearFailures()
	p.ClearFailures()
}
