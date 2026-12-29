package fakeportal

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// SwitchMode selects how the fake answers PUT /api/auth/current-user. The zero
// value is the portal's own behaviour.
type SwitchMode int

const (
	// SwitchNormal applies the switch and answers 200, or 404 when the target
	// is neither the principal nor its child.
	SwitchNormal SwitchMode = iota
	// SwitchApplyThenHang applies the switch and keeps the request open until
	// its context ends.
	SwitchApplyThenHang
	// SwitchError500 answers 500 and leaves the subject alone.
	SwitchError500
	// SwitchError500Applied applies the switch and then answers 500.
	SwitchError500Applied
	// SwitchOKNotApplied answers 200 and leaves the subject alone.
	SwitchOKNotApplied
	// SwitchApplyLate answers 500 now and applies the switch when the test calls
	// ApplyPending.
	SwitchApplyLate
)

// maxSwitchMode is the last switch mode SetSwitchMode accepts.
const maxSwitchMode = SwitchApplyLate

// faultKey names one request: its method and its decoded path, as Recorded
// holds them.
type faultKey struct {
	method string
	path   string
}

// failure is one canned answer: a status and the body that goes with it.
type failure struct {
	status int
	body   string
}

// faultState is the failure injection of a Portal. Every field is guarded by
// Portal.mu.
type faultState struct {
	next        map[faultKey][]failure      // FailNext, oldest first
	always      map[faultKey]failure        // FailAlways
	transport   map[faultKey]int            // TransportErrorNext still due
	cookies     map[faultKey][]*http.Cookie // SetCookieNext, oldest first
	holds       map[faultKey]*hold          // Hold, at most one per request
	switchMode  SwitchMode                  // SetSwitchMode
	childDenied bool                        // SetChildToChildDenied
	pending     map[string]string           // SwitchApplyLate: session cookie value -> target
}

// newFaultState returns a fault state with every map allocated.
func newFaultState() faultState {
	f := faultState{}
	f.ensureLocked()
	return f
}

// ensureLocked allocates the maps of a Portal that was not built by New. Call it
// with p.mu held.
func (f *faultState) ensureLocked() {
	if f.next == nil {
		f.next = make(map[faultKey][]failure)
	}
	if f.always == nil {
		f.always = make(map[faultKey]failure)
	}
	if f.transport == nil {
		f.transport = make(map[faultKey]int)
	}
	if f.cookies == nil {
		f.cookies = make(map[faultKey][]*http.Cookie)
	}
	if f.holds == nil {
		f.holds = make(map[faultKey]*hold)
	}
	if f.pending == nil {
		f.pending = make(map[string]string)
	}
}

// hold is one registered Hold: every matching request waits until the channel
// is closed.
type hold struct {
	released chan struct{}
	once     sync.Once
}

// releaseNow lets every request waiting on this hold go on. It is safe to call
// more than once.
func (h *hold) releaseNow() {
	h.once.Do(func() { close(h.released) })
}

// validStatus reports whether a status can be written to a response.
func validStatus(status int) bool {
	return status >= 100 && status <= 599
}

// FailNext makes the next request with this method and path answer status with
// body, before the route looks at the request. Method and path are compared
// exactly with the request's method and decoded path. A status that is not an
// HTTP status code registers nothing. A one-shot failure is used before a
// standing one.
func (p *Portal) FailNext(method, path string, status int, body string) {
	if !validStatus(status) {
		return
	}
	key := faultKey{method: method, path: path}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.faults.ensureLocked()
	p.faults.next[key] = append(p.faults.next[key], failure{status: status, body: body})
}

// FailAlways does the same for every such request until ClearFailures.
func (p *Portal) FailAlways(method, path string, status int, body string) {
	if !validStatus(status) {
		return
	}
	key := faultKey{method: method, path: path}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.faults.ensureLocked()
	p.faults.always[key] = failure{status: status, body: body}
}

// ClearFailures forgets every FailNext, every FailAlways and every
// TransportErrorNext. Holds and the switch mode stay.
func (p *Portal) ClearFailures() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.faults.ensureLocked()
	p.faults.next = make(map[faultKey][]failure)
	p.faults.always = make(map[faultKey]failure)
	p.faults.transport = make(map[faultKey]int)
}

// TransportErrorNext makes the next request with this method and path fail in
// the transport (the RoundTripper returns an error; no response).
func (p *Portal) TransportErrorNext(method, path string) {
	key := faultKey{method: method, path: path}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.faults.ensureLocked()
	p.faults.transport[key]++
}

// Hold makes requests with this method and path wait until release is called
// or the request's context ends. Every matching request waits, not only the
// next one; a held request is still recorded, so WaitRequest sees it. A second
// Hold of the same request releases the first one, and release is safe to call
// more than once.
func (p *Portal) Hold(method, path string) (release func()) {
	key := faultKey{method: method, path: path}
	h := &hold{released: make(chan struct{})}

	p.mu.Lock()
	p.faults.ensureLocked()
	prev := p.faults.holds[key]
	p.faults.holds[key] = h
	p.mu.Unlock()
	// A request held by the hold this one replaces must not be stranded.
	if prev != nil {
		prev.releaseNow()
	}

	return func() {
		p.mu.Lock()
		if p.faults.holds[key] == h {
			delete(p.faults.holds, key)
		}
		p.mu.Unlock()
		h.releaseNow()
	}
}

// SetSwitchMode selects how the switch route answers. A mode outside the
// declared ones is ignored, leaving the current mode in place.
func (p *Portal) SetSwitchMode(m SwitchMode) {
	if m < SwitchNormal || m > maxSwitchMode {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.faults.switchMode = m
}

// SetChildToChildDenied makes the switch route refuse a change from one child
// of the principal to another child, with the portal's own 404. Switching back
// to the principal stays possible.
func (p *Portal) SetChildToChildDenied(b bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.faults.childDenied = b
}

// SetCookieNext adds a Set-Cookie header with this cookie to the next response
// for this method and path. The cookie is copied, so the caller may reuse it;
// a nil cookie is ignored.
func (p *Portal) SetCookieNext(method, path string, c *http.Cookie) {
	if c == nil {
		return
	}
	clone := *c
	key := faultKey{method: method, path: path}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.faults.ensureLocked()
	p.faults.cookies[key] = append(p.faults.cookies[key], &clone)
}

// WaitRequest blocks until a request with this method and path has arrived
// (also one that is being held). A request that arrived earlier counts. After
// WaitLimit of real time it calls t.Fatalf.
func (p *Portal) WaitRequest(t testing.TB, method, path string) {
	t.Helper()
	var deadline <-chan time.Time // created on the first wait, not before
	for {
		p.mu.Lock()
		arrived, seen := p.arrived, false
		for _, rec := range p.requests {
			if rec.Method == method && rec.Path == path {
				seen = true
				break
			}
		}
		if arrived == nil {
			// A portal built without New cannot report arrivals; make one so a
			// later request can.
			arrived = make(chan struct{})
			p.arrived = arrived
		}
		p.mu.Unlock()

		if seen {
			return
		}
		if deadline == nil {
			deadline = time.After(WaitLimit)
		}
		select {
		case <-arrived:
		case <-deadline:
			t.Fatalf("no %s %s request arrived within the real-time wait limit", method, path)
		}
	}
}

// ApplyPending performs the switch that SwitchApplyLate postponed, for every
// session that has one, and forgets them.
func (p *Portal) ApplyPending() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.faults.ensureLocked()
	for value, target := range p.faults.pending {
		if s := p.sessions[value]; s != nil {
			s.subject = target
		}
	}
	p.faults.pending = make(map[string]string)
}

// reservation is what the fake had in store for one request when it arrived: the
// transport failure, the failure and the hold that applied to it. Taking it under
// the state mutex, in the same locked section that appends the request to the
// log, is what keeps a fault registered later from changing the fate of a request
// that is already there.
type reservation struct {
	transport  bool
	failure    failure
	hasFailure bool
	hold       *hold
}

// reserveLocked takes from the state everything that applies to this request.
// Call it with p.mu held.
func (p *Portal) reserveLocked(r *http.Request) reservation {
	key := faultKey{method: r.Method, path: r.URL.Path}
	p.faults.ensureLocked()

	var res reservation
	if n := p.faults.transport[key]; n > 0 {
		res.transport = true
		if n == 1 {
			delete(p.faults.transport, key)
		} else {
			p.faults.transport[key] = n - 1
		}
	}
	if f, due := p.takeFailureLocked(key); due {
		res.failure, res.hasFailure = f, true
	}
	res.hold = p.faults.holds[key]
	return res
}

// waitHeld blocks while the request is held, until the hold is released or the
// request's context ends. The mutex is not held while waiting.
func (res reservation) waitHeld(r *http.Request) error {
	if res.hold == nil {
		return nil
	}
	select {
	case <-res.hold.released:
		return nil
	case <-r.Context().Done():
		return r.Context().Err()
	}
}

// answer returns the response of a served request: the reserved failure, or what
// the route answers.
func (res reservation) answer(r *http.Request, handler http.HandlerFunc) *http.Response {
	rec := httptest.NewRecorder()
	if res.hasFailure {
		rec.WriteHeader(res.failure.status)
		_, _ = rec.Body.WriteString(res.failure.body)
	} else {
		handler(rec, r)
	}
	resp := rec.Result()
	resp.Request = r
	return resp
}

// takeFailureLocked uses up the failure due for this request: the one-shot one
// first, then the standing one. Call it with p.mu held.
func (p *Portal) takeFailureLocked(key faultKey) (failure, bool) {
	if q := p.faults.next[key]; len(q) > 0 {
		f := q[0]
		if len(q) == 1 {
			delete(p.faults.next, key)
		} else {
			p.faults.next[key] = q[1:]
		}
		return f, true
	}
	f, ok := p.faults.always[key]
	return f, ok
}

// addInjectedCookie adds a pending Set-Cookie header to the response, if one is
// due for this request.
func (p *Portal) addInjectedCookie(r *http.Request, resp *http.Response) {
	key := faultKey{method: r.Method, path: r.URL.Path}
	p.mu.Lock()
	q := p.faults.cookies[key]
	var c *http.Cookie
	if len(q) > 0 {
		c = q[0]
		if len(q) == 1 {
			delete(p.faults.cookies, key)
		} else {
			p.faults.cookies[key] = q[1:]
		}
	}
	p.mu.Unlock()

	if c == nil {
		return
	}
	if resp.Header == nil {
		resp.Header = make(http.Header)
	}
	resp.Header.Add("Set-Cookie", c.String())
}
