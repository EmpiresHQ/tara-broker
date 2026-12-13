package taratest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/tara"
)

// FakeBroker must be the tara.Broker the router and the dashboard take.
var _ tara.Broker = (*FakeBroker)(nil)

// The identities below are synthetic. A failing assertion prints an id, never
// a real personal code.
var (
	principalActor = tara.Actor{ID: "PRIN-0f1e2d3c", Name: "Mari", Kind: "person", Relation: "SELF"}
	childActor     = tara.Actor{ID: "CHLD-4b5a6978", Name: "Jüri", Kind: "person", Relation: "CHILD1"}
	companyActor   = tara.Actor{ID: "REG-9c8b7a65", Name: "Näidis OÜ", Kind: "company", Relation: "SELF"}
)

// wantOpTime is the time every Op the fake builds must carry.
var wantOpTime = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

// connectedHealth is a connected service with a principal and two actors.
func connectedHealth() FakeService {
	return FakeService{
		Name:      "health",
		Title:     "Terviseportaal",
		State:     tara.StateConnected,
		Principal: &principalActor,
		Actors: []tara.KnownActor{
			{Actor: principalActor, Switchable: tara.SwitchYes},
			{Actor: childActor, Switchable: tara.SwitchYes},
		},
	}
}

// emtaService is a second service, disabled unless a test says otherwise.
func emtaService() FakeService {
	return FakeService{Name: "emta", Title: "e-MTA"}
}

// waitForCalls waits until b has recorded at least n calls, and fails the test
// after a second. It lets a test see that a Run in a goroutine has started
// without guessing how long that takes.
func waitForCalls(t *testing.T, b *FakeBroker, n int) []Call {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		calls := b.Calls()
		if len(calls) >= n {
			return calls
		}
		if time.Now().After(deadline) {
			t.Fatalf("waited a second for %d recorded calls, have %d", n, len(calls))
		}
		time.Sleep(time.Millisecond)
	}
}

// callRecorder collects what the hooks of one Run get, and in which order.
type callRecorder struct {
	mu       sync.Mutex
	order    []string
	princip  tara.Actor
	rejected []error
	finished int
	subjects []tara.Actor
	results  []any
	errors   []error
}

func (r *callRecorder) hooks() tara.RunHooks {
	return tara.RunHooks{
		Reject: func(err error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.order = append(r.order, "reject")
			r.rejected = append(r.rejected, err)
		},
		Authorize: func(principal tara.Actor) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.order = append(r.order, "authorize")
			r.princip = principal
			return nil
		},
		Finish: func(subject tara.Actor, result any, err error) (any, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.order = append(r.order, "finish")
			r.finished++
			r.subjects = append(r.subjects, subject)
			r.results = append(r.results, result)
			r.errors = append(r.errors, err)
			return result, err
		},
	}
}

func (r *callRecorder) snapshot() (order []string, rejected []error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.order...), append([]error(nil), r.rejected...)
}

// note records an event of the operation, such as the handler running, in the
// same sequence as the hooks.
func (r *callRecorder) note(event string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.order = append(r.order, event)
}

func (r *callRecorder) principal() tara.Actor {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.princip
}

func TestStatuses(t *testing.T) {
	b := NewFakeBroker(connectedHealth(), FakeService{Name: "emta", Title: "e-MTA"})

	got := b.Statuses()
	if len(got) != 2 {
		t.Fatalf("Statuses returned %d statuses, want 2", len(got))
	}

	first := got[0]
	if first.Service != "health" || first.Title != "Terviseportaal" || first.State != tara.StateConnected {
		t.Fatalf("first status is {Service:%q Title:%q State:%q}, want health/Terviseportaal/connected",
			first.Service, first.Title, first.State)
	}
	if first.Principal == nil || *first.Principal != principalActor {
		t.Fatalf("first status has the wrong principal")
	}

	second := got[1]
	if second.Service != "emta" || second.Title != "e-MTA" {
		t.Fatalf("second status is {Service:%q Title:%q}, want emta/e-MTA", second.Service, second.Title)
	}
	if second.State != tara.StateDisabled {
		t.Fatalf("a service with no State is in state %q, want disabled", second.State)
	}
	if second.Principal != nil {
		t.Fatalf("a service with no principal has a principal, want nil")
	}
}

func TestStatus(t *testing.T) {
	b := NewFakeBroker(connectedHealth())

	st, err := b.Status("health")
	if err != nil {
		t.Fatalf("Status(health) failed: %v", err)
	}
	if st.Service != "health" || st.State != tara.StateConnected || st.Title != "Terviseportaal" {
		t.Fatalf("Status(health) is {Service:%q Title:%q State:%q}, want health/Terviseportaal/connected",
			st.Service, st.Title, st.State)
	}

	_, err = b.Status("nope")
	if tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("Status(nope) code is %q, want bad_request", tara.CodeOf(err))
	}
	if err == nil || err.Error() != "bad_request: unknown service" {
		t.Fatalf("Status(nope) message is not the documented one")
	}

	// The returned status is a copy: changing it must not reach the fake.
	st.State = tara.StateDisabled
	st.Principal.Name = "changed"
	again, err := b.Status("health")
	if err != nil {
		t.Fatalf("second Status(health) failed: %v", err)
	}
	if again.State != tara.StateConnected || again.Principal.Name != "Mari" {
		t.Fatalf("Status returned the fake's own status, want a copy")
	}
}

func TestEnable(t *testing.T) {
	b := NewFakeBroker(connectedHealth(), emtaService())

	if err := b.Enable("emta", "admin"); err != nil {
		t.Fatalf("Enable(emta) failed: %v", err)
	}
	st, err := b.Status("emta")
	if err != nil {
		t.Fatalf("Status(emta) failed: %v", err)
	}
	if st.State != tara.StateNotConnected {
		t.Fatalf("after Enable the state is %q, want not_connected", st.State)
	}
	if st.Reason != "never" {
		t.Fatalf("after Enable the reason is %q, want never", st.Reason)
	}

	if err := b.Enable("health", "admin"); err != nil {
		t.Fatalf("Enable(health) failed: %v", err)
	}
	st, err = b.Status("health")
	if err != nil {
		t.Fatalf("Status(health) failed: %v", err)
	}
	if st.State != tara.StateConnected {
		t.Fatalf("Enable changed a connected service to %q, want no change", st.State)
	}
	if st.Principal == nil || *st.Principal != principalActor {
		t.Fatalf("Enable dropped the principal of a connected service")
	}
	if st.Reason != "" {
		t.Fatalf("Enable set the reason of a connected service to %q, want empty", st.Reason)
	}

	if err := b.Enable("nope", "admin"); tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("Enable(nope) code is %q, want bad_request", tara.CodeOf(err))
	}

	// The calls Enable made carry the service and the agent name.
	calls := b.Calls()
	if len(calls) == 0 {
		t.Fatalf("Enable recorded no call")
	}
	if calls[0] != (Call{Method: "Enable", Service: "emta", By: "admin"}) {
		t.Fatalf("first call is %+v, want Enable for emta by admin", calls[0])
	}
	if last := calls[len(calls)-1]; last.Service != "nope" || last.By != "admin" {
		t.Fatalf("a call that failed was not recorded with its arguments")
	}
}

func TestDisable(t *testing.T) {
	b := NewFakeBroker(connectedHealth())
	b.SetActors("health", []tara.KnownActor{{Actor: companyActor, Switchable: tara.SwitchYes}})
	b.SetLogin("health", tara.LoginView{AttemptID: "attempt-1", Method: tara.LoginMobileID, State: "pending"})

	if err := b.Disable("health", "cli"); err != nil {
		t.Fatalf("Disable(health) failed: %v", err)
	}

	st, err := b.Status("health")
	if err != nil {
		t.Fatalf("Status(health) failed: %v", err)
	}
	if st.State != tara.StateDisabled {
		t.Fatalf("after Disable the state is %q, want disabled", st.State)
	}
	if st.Reason != "" {
		t.Fatalf("a disabled service has reason %q, want empty", st.Reason)
	}
	if st.Principal == nil || *st.Principal != principalActor {
		t.Fatalf("Disable dropped the principal, want it kept")
	}

	if v := b.Login("health"); v != (tara.LoginView{}) {
		t.Fatalf("Disable kept the login view, want it cleared")
	}

	actors, err := b.Actors("health")
	if err != nil {
		t.Fatalf("Actors(health) failed: %v", err)
	}
	if len(actors) != 1 || actors[0].Actor != companyActor {
		t.Fatalf("Disable dropped the actors, want them kept")
	}

	if err := b.Disable("nope", "cli"); tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("Disable(nope) code is %q, want bad_request", tara.CodeOf(err))
	}
}

func TestBeginLogin(t *testing.T) {
	notConnected := connectedHealth()
	notConnected.State = tara.StateNotConnected

	t.Run("first attempt", func(t *testing.T) {
		b := NewFakeBroker(notConnected)
		id, err := b.BeginLogin("health", tara.LoginOptions{Method: tara.LoginSmartIDQR})
		if err != nil {
			t.Fatalf("BeginLogin failed: %v", err)
		}
		if id != "attempt-1" {
			t.Fatalf("attempt id is %q, want attempt-1", id)
		}
		st, err := b.Status("health")
		if err != nil {
			t.Fatalf("Status failed: %v", err)
		}
		if st.State != tara.StateLoggingIn {
			t.Fatalf("state is %q, want logging_in", st.State)
		}
		want := tara.LoginView{AttemptID: "attempt-1", Method: tara.LoginSmartIDQR, State: "pending"}
		if got := b.Login("health"); got != want {
			t.Fatalf("login view is {AttemptID:%q Method:%q State:%q}, want attempt-1/smartid-qr/pending",
				got.AttemptID, got.Method, got.State)
		}
	})

	t.Run("second attempt while logging in", func(t *testing.T) {
		b := NewFakeBroker(notConnected)
		if _, err := b.BeginLogin("health", tara.LoginOptions{Method: tara.LoginSmartIDQR}); err != nil {
			t.Fatalf("first BeginLogin failed: %v", err)
		}
		id, err := b.BeginLogin("health", tara.LoginOptions{Method: tara.LoginSmartIDQR})
		if err != nil {
			t.Fatalf("second BeginLogin failed: %v", err)
		}
		if id != "attempt-2" {
			t.Fatalf("second attempt id is %q, want attempt-2", id)
		}
	})

	t.Run("connected service", func(t *testing.T) {
		b := NewFakeBroker(connectedHealth())
		id, err := b.BeginLogin("health", tara.LoginOptions{Method: tara.LoginSmartIDQR})
		if tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("BeginLogin on a connected service gave code %q, want bad_request", tara.CodeOf(err))
		}
		if id != "" {
			t.Fatalf("failed BeginLogin returned attempt id %q, want empty", id)
		}
	})

	t.Run("disabled service", func(t *testing.T) {
		b := NewFakeBroker(emtaService())
		if _, err := b.BeginLogin("emta", tara.LoginOptions{Method: tara.LoginSmartIDQR}); tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("BeginLogin on a disabled service gave code %q, want bad_request", tara.CodeOf(err))
		}
	})

	t.Run("unknown method", func(t *testing.T) {
		b := NewFakeBroker(notConnected)
		if _, err := b.BeginLogin("health", tara.LoginOptions{Method: tara.LoginMethod("sms")}); tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("BeginLogin with an unknown method gave code %q, want bad_request", tara.CodeOf(err))
		}
	})

	t.Run("mobile-id needs both fields", func(t *testing.T) {
		b := NewFakeBroker(notConnected)
		if _, err := b.BeginLogin("health", tara.LoginOptions{Method: tara.LoginMobileID, IDCode: "60001019906"}); tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("BeginLogin without a phone gave code %q, want bad_request (or the id code was taken for a phone)", tara.CodeOf(err))
		}
		if _, err := b.BeginLogin("health", tara.LoginOptions{Method: tara.LoginMobileID, Phone: "+3725555555"}); tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("BeginLogin without an id code gave code %q, want bad_request", tara.CodeOf(err))
		}
		id, err := b.BeginLogin("health", tara.LoginOptions{Method: tara.LoginMobileID, Phone: "+3725555555", IDCode: "60001019906"})
		if err != nil {
			t.Fatalf("BeginLogin with both fields failed: %v", err)
		}
		if id != "attempt-1" {
			t.Fatalf("attempt id is %q, want attempt-1 (the two failed calls must not count)", id)
		}
		want := tara.LoginView{AttemptID: "attempt-1", Method: tara.LoginMobileID, State: "pending"}
		if got := b.Login("health"); got != want {
			t.Fatalf("login view is {AttemptID:%q Method:%q State:%q}, want attempt-1/mobile-id/pending",
				got.AttemptID, got.Method, got.State)
		}
	})

	t.Run("unknown service", func(t *testing.T) {
		b := NewFakeBroker(notConnected)
		if _, err := b.BeginLogin("nope", tara.LoginOptions{Method: tara.LoginSmartIDQR}); tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("BeginLogin(nope) code is %q, want bad_request", tara.CodeOf(err))
		}
	})
}

func TestBeginLoginHidesReason(t *testing.T) {
	// A service that was connected before its session expired says so, and a
	// login attempt must not keep that reason while it runs.
	expired := func() *FakeBroker {
		b := NewFakeBroker(emtaService())
		b.SetStatus(tara.Status{Service: "emta", State: tara.StateNotConnected, Reason: "expired"})
		return b
	}
	reason := func(t *testing.T, b *FakeBroker) (tara.State, string) {
		t.Helper()
		st, err := b.Status("emta")
		if err != nil {
			t.Fatalf("Status failed: %v", err)
		}
		return st.State, st.Reason
	}

	b := expired()
	if _, err := b.BeginLogin("emta", tara.LoginOptions{Method: tara.LoginSmartIDQR}); err != nil {
		t.Fatalf("BeginLogin failed: %v", err)
	}
	if state, reason := reason(t, b); state != tara.StateLoggingIn || reason != "" {
		t.Fatalf("while logging in the service is %q with reason %q, want logging_in and no reason", state, reason)
	}

	b.CancelLogin("emta")
	if state, reason := reason(t, b); state != tara.StateNotConnected || reason != "expired" {
		t.Fatalf("after CancelLogin the service is %q with reason %q, want not_connected and expired", state, reason)
	}

	c := expired()
	if _, err := c.BeginLogin("emta", tara.LoginOptions{Method: tara.LoginSmartIDQR}); err != nil {
		t.Fatalf("BeginLogin failed: %v", err)
	}
	c.FailLogin("emta", "the owner did not confirm")
	if state, reason := reason(t, c); state != tara.StateNotConnected || reason != "expired" {
		t.Fatalf("after FailLogin the service is %q with reason %q, want not_connected and expired", state, reason)
	}

	d := expired()
	if _, err := d.BeginLogin("emta", tara.LoginOptions{Method: tara.LoginSmartIDQR}); err != nil {
		t.Fatalf("BeginLogin failed: %v", err)
	}
	d.FinishLogin("emta", principalActor)
	if state, reason := reason(t, d); state != tara.StateConnected || reason != "" {
		t.Fatalf("after FinishLogin the service is %q with reason %q, want connected and no reason", state, reason)
	}
}

func TestLogin(t *testing.T) {
	b := NewFakeBroker(connectedHealth())

	if got := b.Login("health"); got != (tara.LoginView{}) {
		t.Fatalf("a service without a login attempt has view state %q, want the zero view", got.State)
	}

	want := tara.LoginView{AttemptID: "attempt-7", Method: tara.LoginMobileID, State: "verifying", ControlCode: "1234"}
	b.SetLogin("health", want)
	if got := b.Login("health"); got != want {
		t.Fatalf("Login returned {AttemptID:%q State:%q}, want the view that was set", got.AttemptID, got.State)
	}

	if got := b.Login("nope"); got != (tara.LoginView{}) {
		t.Fatalf("Login(nope) returned state %q, want the zero view", got.State)
	}
}

func TestCancelLogin(t *testing.T) {
	notConnected := connectedHealth()
	notConnected.State = tara.StateNotConnected

	b := NewFakeBroker(notConnected)
	if _, err := b.BeginLogin("health", tara.LoginOptions{Method: tara.LoginSmartIDQR}); err != nil {
		t.Fatalf("BeginLogin failed: %v", err)
	}
	b.CancelLogin("health")

	st, err := b.Status("health")
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if st.State != tara.StateNotConnected {
		t.Fatalf("after CancelLogin the state is %q, want not_connected", st.State)
	}
	if got := b.Login("health"); got != (tara.LoginView{}) {
		t.Fatalf("after CancelLogin the view has state %q, want it cleared", got.State)
	}

	// Any other state is left alone.
	c := NewFakeBroker(connectedHealth())
	view := tara.LoginView{AttemptID: "attempt-1", State: "pending"}
	c.SetLogin("health", view)
	c.CancelLogin("health")
	st, err = c.Status("health")
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if st.State != tara.StateConnected {
		t.Fatalf("CancelLogin changed a connected service to %q, want no change", st.State)
	}
	if got := c.Login("health"); got != view {
		t.Fatalf("CancelLogin changed the view of a connected service, want no change")
	}
}

func TestRun(t *testing.T) {
	client := &countingClient{}
	svc := connectedHealth()
	svc.Client = client

	t.Run("as a child", func(t *testing.T) {
		b := NewFakeBroker(svc)
		var got *tara.Op
		var ctxErr error
		var hasDeadline bool

		result, subject, err := b.Run(context.Background(), "health", childActor.ID, tara.RunHooks{},
			func(ctx context.Context, op *tara.Op) (any, error) {
				got = op
				ctxErr = ctx.Err()
				_, hasDeadline = ctx.Deadline()
				return map[string]string{"weight": "12"}, nil
			})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if subject != childActor {
			t.Fatalf("Run returned subject %q, want the child", subject.ID)
		}
		want := map[string]string{"weight": "12"}
		if !reflect.DeepEqual(result, want) {
			t.Fatalf("Run returned result %#v, want the handler's value", result)
		}
		if got == nil {
			t.Fatalf("the handler was not called")
		}
		if got.Client != client {
			t.Fatalf("the Op carries the wrong client, want the service's client")
		}
		if got.Subject != childActor {
			t.Fatalf("the Op subject is %q, want the child", got.Subject.ID)
		}
		if got.Principal != principalActor {
			t.Fatalf("the Op principal is %q, want the principal", got.Principal.ID)
		}
		if !got.Now.Equal(wantOpTime) {
			t.Fatalf("the Op time is %v, want 2026-01-01T12:00:00Z", got.Now.UTC())
		}
		if ctxErr != nil {
			t.Fatalf("the handler's context was already done when it ran: %v", ctxErr)
		}
		if !hasDeadline {
			t.Fatalf("the handler's context has no deadline, want one")
		}
	})

	t.Run("empty actor id means the principal", func(t *testing.T) {
		b := NewFakeBroker(svc)
		var opSubject tara.Actor
		_, subject, err := b.Run(context.Background(), "health", "", tara.RunHooks{},
			func(ctx context.Context, op *tara.Op) (any, error) {
				opSubject = op.Subject
				return nil, nil
			})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if opSubject != principalActor {
			t.Fatalf("the Op subject is %q, want the principal", opSubject.ID)
		}
		if subject != principalActor {
			t.Fatalf("Run returned subject %q, want the principal", subject.ID)
		}
	})

	t.Run("unknown service", func(t *testing.T) {
		b := NewFakeBroker(svc)
		rec := &callRecorder{}
		_, _, err := b.Run(context.Background(), "nope", "", rec.hooks(),
			func(ctx context.Context, op *tara.Op) (any, error) {
				t.Fatalf("the handler ran for an unknown service")
				return nil, nil
			})
		if tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("Run(nope) code is %q, want bad_request", tara.CodeOf(err))
		}
		if _, rejected := rec.snapshot(); len(rejected) != 1 {
			t.Fatalf("Run(nope) called Reject %d times, want once", len(rejected))
		}
	})

	t.Run("panic in the handler", func(t *testing.T) {
		b := NewFakeBroker(svc)
		_, _, err := b.Run(context.Background(), "health", "", tara.RunHooks{},
			func(ctx context.Context, op *tara.Op) (any, error) {
				panic("boom")
			})
		if tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("a panic gave code %q, want upstream_failure", tara.CodeOf(err))
		}
		if err == nil || err.Error() != "upstream_failure: internal error" {
			t.Fatalf("a panic did not give the documented message")
		}
	})
}

func TestActors(t *testing.T) {
	b := NewFakeBroker(connectedHealth())

	got, err := b.Actors("health")
	if err != nil {
		t.Fatalf("Actors(health) failed: %v", err)
	}
	want := []tara.KnownActor{
		{Actor: principalActor, Switchable: tara.SwitchYes},
		{Actor: childActor, Switchable: tara.SwitchYes},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Actors returned %d actors, want the two that were set", len(got))
	}

	b.SetActors("health", []tara.KnownActor{{Actor: companyActor, Switchable: tara.SwitchUnknown}})
	got, err = b.Actors("health")
	if err != nil {
		t.Fatalf("second Actors(health) failed: %v", err)
	}
	if len(got) != 1 || got[0].Actor != companyActor || got[0].Switchable != tara.SwitchUnknown {
		t.Fatalf("SetActors did not replace the list")
	}

	if _, err := b.Actors("nope"); tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("Actors(nope) code is %q, want bad_request", tara.CodeOf(err))
	}
}

func TestRediscover(t *testing.T) {
	b := NewFakeBroker(connectedHealth())
	if err := b.Rediscover(context.Background(), "health"); err != nil {
		t.Fatalf("Rediscover(health) failed: %v", err)
	}

	notConnected := connectedHealth()
	notConnected.State = tara.StateNotConnected
	c := NewFakeBroker(notConnected)
	if err := c.Rediscover(context.Background(), "health"); tara.CodeOf(err) != tara.CodeNotConnected {
		t.Fatalf("Rediscover on a service that is not connected gave code %q, want not_connected", tara.CodeOf(err))
	}

	if err := c.Rediscover(context.Background(), "nope"); tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("Rediscover(nope) code is %q, want bad_request", tara.CodeOf(err))
	}
}

func TestFailNextIsOneShot(t *testing.T) {
	b := NewFakeBroker(connectedHealth())
	sentinel := errors.New("injected failure")

	b.FailNext("Actors", sentinel)
	if _, err := b.Actors("health"); !errors.Is(err, sentinel) {
		t.Fatalf("the first Actors did not return the injected error")
	}
	got, err := b.Actors("health")
	if err != nil {
		t.Fatalf("the second Actors failed: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("the second Actors returned %d actors, want 2", len(got))
	}
	if n := len(b.Calls()); n != 2 {
		t.Fatalf("recorded %d calls, want 2: a failing call is recorded too", n)
	}

	b.FailNext("Status", sentinel)
	if _, err := b.Status("health"); !errors.Is(err, sentinel) {
		t.Fatalf("the first Status did not return the injected error")
	}
	if _, err := b.Status("health"); err != nil {
		t.Fatalf("the second Status failed: %v", err)
	}

	b.FailNext("Run", sentinel)
	var ran bool
	if _, _, err := b.Run(context.Background(), "health", "", tara.RunHooks{},
		func(ctx context.Context, op *tara.Op) (any, error) {
			ran = true
			return nil, nil
		}); !errors.Is(err, sentinel) {
		t.Fatalf("the first Run did not return the injected error")
	}
	if ran {
		t.Fatalf("a Run that failed on FailNext ran the handler")
	}
}

func TestFailNextRunRejects(t *testing.T) {
	b := NewFakeBroker(connectedHealth())
	sentinel := errors.New("injected failure")
	b.FailNext("Run", sentinel)

	rec := &callRecorder{}
	var ran bool
	_, subject, err := b.Run(context.Background(), "health", "", rec.hooks(),
		func(ctx context.Context, op *tara.Op) (any, error) {
			ran = true
			return nil, nil
		})
	if !errors.Is(err, sentinel) {
		t.Fatalf("Run did not return the injected error")
	}
	if subject != (tara.Actor{}) {
		t.Fatalf("Run returned subject %q, want none", subject.ID)
	}
	if ran {
		t.Fatalf("the handler ran although Run failed before Authorize")
	}
	order, rejected := rec.snapshot()
	if !reflect.DeepEqual(order, []string{"reject"}) {
		t.Fatalf("Run called %v, want Reject only: the audit needs exactly one hook", order)
	}
	if len(rejected) != 1 || !errors.Is(rejected[0], sentinel) {
		t.Fatalf("Reject was called %d times, want once with the injected error", len(rejected))
	}
	if rec.finished != 0 {
		t.Fatalf("Finish ran %d times, want never", rec.finished)
	}
}

func TestBlockRun(t *testing.T) {
	b := NewFakeBroker(connectedHealth())
	release := b.BlockRun()
	if release == nil {
		t.Fatalf("BlockRun returned a nil release")
	}

	authorized := make(chan tara.Actor, 1)
	done := make(chan error, 1)
	go func() {
		_, _, err := b.Run(context.Background(), "health", "", tara.RunHooks{
			Authorize: func(principal tara.Actor) error {
				authorized <- principal
				return nil
			},
		}, func(ctx context.Context, op *tara.Op) (any, error) { return "ok", nil })
		done <- err
	}()

	waitForCalls(t, b, 1)
	select {
	case <-authorized:
		t.Fatalf("Authorize ran before release")
	default:
	}

	release()
	select {
	case principal := <-authorized:
		if principal != principalActor {
			t.Fatalf("Authorize got principal %q, want the service's principal", principal.ID)
		}
	case <-time.After(time.Second):
		t.Fatalf("Authorize did not run within a second after release")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run failed after release: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("Run did not return within a second after release")
	}
}

func TestBlockRunCallerGivesUp(t *testing.T) {
	b := NewFakeBroker(connectedHealth())
	release := b.BlockRun()
	if release == nil {
		t.Fatalf("BlockRun returned a nil release")
	}
	defer release()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rejects := make(chan error, 4)
	authorized := make(chan tara.Actor, 1)
	done := make(chan error, 1)
	go func() {
		_, _, err := b.Run(ctx, "health", "", tara.RunHooks{
			Reject:    func(err error) { rejects <- err },
			Authorize: func(principal tara.Actor) error { authorized <- principal; return nil },
		}, func(ctx context.Context, op *tara.Op) (any, error) { return nil, nil })
		done <- err
	}()

	waitForCalls(t, b, 1)
	cancel()

	select {
	case err := <-done:
		if tara.CodeOf(err) != tara.CodeTimeout {
			t.Fatalf("Run after the caller gave up has code %q, want timeout", tara.CodeOf(err))
		}
	case <-time.After(time.Second):
		t.Fatalf("Run did not return within a second of the caller giving up")
	}

	close(rejects)
	var n int
	for err := range rejects {
		n++
		if tara.CodeOf(err) != tara.CodeTimeout {
			t.Fatalf("Reject got code %q, want timeout", tara.CodeOf(err))
		}
	}
	if n != 1 {
		t.Fatalf("Reject was called %d times, want once", n)
	}
	select {
	case <-authorized:
		t.Fatalf("Authorize ran although the caller gave up while queued")
	default:
	}
}

// cancelledCtx is a context whose cancellation error is already set while its
// Done channel has not been observed as closed. context.CancelFunc sets the
// error before it closes Done, so a real cancellation passes through this
// window, and it lets a test put cancellation and release side by side without
// racing two goroutines.
type cancelledCtx struct{}

func (cancelledCtx) Deadline() (time.Time, bool) { return time.Time{}, false }
func (cancelledCtx) Done() <-chan struct{}       { return nil } // never closed
func (cancelledCtx) Err() error                  { return context.Canceled }
func (cancelledCtx) Value(any) any               { return nil }

func TestBlockRunCancelledBeforeAuthorize(t *testing.T) {
	b := NewFakeBroker(connectedHealth())
	if b == nil {
		t.Fatalf("NewFakeBroker returned nil")
	}

	// A released block that the caller has already given up on: select sees
	// only the release case, so this is the state the re-check must catch. The
	// test sets the block itself, which the controls cannot express: a release
	// clears the block, so a released block is never stored by BlockRun.
	closed := make(chan struct{})
	close(closed)
	b.mu.Lock()
	b.block = closed
	b.mu.Unlock()

	rec := &callRecorder{}
	var ran bool
	_, subject, err := b.Run(cancelledCtx{}, "health", "", rec.hooks(),
		func(ctx context.Context, op *tara.Op) (any, error) {
			ran = true
			return nil, nil
		})
	if tara.CodeOf(err) != tara.CodeTimeout {
		t.Fatalf("Run for a caller that gave up has code %q, want timeout", tara.CodeOf(err))
	}
	if subject != (tara.Actor{}) {
		t.Fatalf("Run returned subject %q, want none", subject.ID)
	}
	if ran {
		t.Fatalf("the handler ran for a caller that gave up")
	}
	order, rejected := rec.snapshot()
	if !reflect.DeepEqual(order, []string{"reject"}) {
		t.Fatalf("Run called %v, want Reject only: a cancelled operation is never authorized", order)
	}
	if len(rejected) != 1 || tara.CodeOf(rejected[0]) != tara.CodeTimeout {
		t.Fatalf("Reject was called %d times, want once with timeout", len(rejected))
	}
	if rec.finished != 0 {
		t.Fatalf("Finish ran %d times, want never", rec.finished)
	}
}

func TestRunHooksOrder(t *testing.T) {
	b := NewFakeBroker(connectedHealth())
	rec := &callRecorder{}

	var fnCalls int
	result, subject, err := b.Run(context.Background(), "health", "", rec.hooks(),
		func(ctx context.Context, op *tara.Op) (any, error) {
			rec.note("fn")
			fnCalls++
			return "value", nil
		})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if fnCalls != 1 {
		t.Fatalf("the handler ran %d times, want once", fnCalls)
	}
	if result != "value" {
		t.Fatalf("Run returned result %#v, want the handler's value", result)
	}
	if subject != principalActor {
		t.Fatalf("Run returned subject %q, want the principal", subject.ID)
	}

	order, rejected := rec.snapshot()
	if !reflect.DeepEqual(order, []string{"authorize", "fn", "finish"}) {
		t.Fatalf("the operation ran as %v, want authorize then fn then finish", order)
	}
	if len(rejected) != 0 {
		t.Fatalf("Reject was called %d times, want never", len(rejected))
	}
	if rec.finished != 1 {
		t.Fatalf("Finish was called %d times, want once", rec.finished)
	}
	if principal := rec.principal(); principal != principalActor {
		t.Fatalf("Authorize got principal %q, want the service's principal", principal.ID)
	}
	if rec.subjects[0] != principalActor {
		t.Fatalf("Finish got subject %q, want the principal", rec.subjects[0].ID)
	}
	if rec.results[0] != "value" || rec.errors[0] != nil {
		t.Fatalf("Finish got result %#v and error %v, want the handler's value and no error", rec.results[0], rec.errors[0])
	}
}

func TestRejectWhenNotConnected(t *testing.T) {
	for _, state := range []tara.State{tara.StateDisabled, tara.StateNotConnected, tara.StateRecovering, tara.StateLoggingIn} {
		t.Run(string(state), func(t *testing.T) {
			svc := connectedHealth()
			svc.State = state
			b := NewFakeBroker(svc)
			rec := &callRecorder{}

			var ran bool
			_, subject, err := b.Run(context.Background(), "health", "", rec.hooks(),
				func(ctx context.Context, op *tara.Op) (any, error) {
					ran = true
					return nil, nil
				})
			if tara.CodeOf(err) != tara.CodeNotConnected {
				t.Fatalf("Run in state %q gave code %q, want not_connected", state, tara.CodeOf(err))
			}
			if subject != (tara.Actor{}) {
				t.Fatalf("Run in state %q returned subject %q, want none", state, subject.ID)
			}
			if ran {
				t.Fatalf("Run in state %q ran the handler, want it skipped", state)
			}
			order, rejected := rec.snapshot()
			if !reflect.DeepEqual(order, []string{"reject"}) {
				t.Fatalf("Run in state %q called hooks %v, want only Reject", state, order)
			}
			if tara.CodeOf(rejected[0]) != tara.CodeNotConnected {
				t.Fatalf("Reject got code %q, want not_connected", tara.CodeOf(rejected[0]))
			}
			if rec.finished != 0 {
				t.Fatalf("Run in state %q called Finish %d times, want never", state, rec.finished)
			}
		})
	}
}

func TestAuthorizeErrorSkipsFinish(t *testing.T) {
	b := NewFakeBroker(connectedHealth())
	denied := errors.New("token revoked")

	var authorizeCalls, fnCalls, finishCalls, rejectCalls int
	_, subject, err := b.Run(context.Background(), "health", "", tara.RunHooks{
		Reject:    func(error) { rejectCalls++ },
		Authorize: func(principal tara.Actor) error { authorizeCalls++; return denied },
		Finish: func(s tara.Actor, r any, err error) (any, error) {
			finishCalls++
			return r, err
		},
	}, func(ctx context.Context, op *tara.Op) (any, error) {
		fnCalls++
		return nil, nil
	})
	if !errors.Is(err, denied) {
		t.Fatalf("Run did not return the error Authorize gave")
	}
	if authorizeCalls != 1 {
		t.Fatalf("Authorize ran %d times, want once", authorizeCalls)
	}
	if fnCalls != 0 {
		t.Fatalf("the handler ran %d times, want never", fnCalls)
	}
	if finishCalls != 0 {
		t.Fatalf("Finish ran %d times, want never", finishCalls)
	}
	if rejectCalls != 0 {
		t.Fatalf("Reject ran %d times, want never", rejectCalls)
	}
	if subject != (tara.Actor{}) {
		t.Fatalf("Run returned subject %q, want none", subject.ID)
	}
}

func TestActorRefusedGoesThroughFinish(t *testing.T) {
	cases := []struct {
		name    string
		actorID string
		actors  []tara.KnownActor
	}{
		{"unknown id", "ACTOR-00000000", nil},
		{"switch no", childActor.ID, []tara.KnownActor{{Actor: childActor, Switchable: tara.SwitchNo}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := connectedHealth()
			svc.Actors = tc.actors
			b := NewFakeBroker(svc)

			var authorizeCalls, fnCalls, finishCalls int
			var finishSubject tara.Actor
			var finishResult any
			var finishErr error
			result, subject, err := b.Run(context.Background(), "health", tc.actorID, tara.RunHooks{
				Authorize: func(principal tara.Actor) error { authorizeCalls++; return nil },
				Finish: func(s tara.Actor, r any, e error) (any, error) {
					finishCalls++
					finishSubject, finishResult, finishErr = s, r, e
					return "replaced", e
				},
			}, func(ctx context.Context, op *tara.Op) (any, error) {
				fnCalls++
				return "handler-result", nil
			})

			if authorizeCalls != 1 {
				t.Fatalf("Authorize ran %d times, want once", authorizeCalls)
			}
			if fnCalls != 0 {
				t.Fatalf("the handler ran %d times, want never", fnCalls)
			}
			if finishCalls != 1 {
				t.Fatalf("Finish ran %d times, want once", finishCalls)
			}
			if finishSubject != (tara.Actor{}) {
				t.Fatalf("Finish got subject %q, want the zero actor", finishSubject.ID)
			}
			if finishResult != nil {
				t.Fatalf("Finish got result %#v, want nil", finishResult)
			}
			if tara.CodeOf(finishErr) != tara.CodeActorRefused {
				t.Fatalf("Finish got code %q, want actor_refused", tara.CodeOf(finishErr))
			}
			if subject != (tara.Actor{}) {
				t.Fatalf("Run returned subject %q, want the zero actor", subject.ID)
			}
			if result != "replaced" {
				t.Fatalf("Run returned result %#v, want what Finish returned", result)
			}
			if tara.CodeOf(err) != tara.CodeActorRefused {
				t.Fatalf("Run returned code %q, want actor_refused", tara.CodeOf(err))
			}
		})
	}
}

func TestFnGetsOwnContext(t *testing.T) {
	b := NewFakeBroker(connectedHealth())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var innerErr error
	_, _, err := b.Run(ctx, "health", "", tara.RunHooks{},
		func(opCtx context.Context, op *tara.Op) (any, error) {
			cancel()
			innerErr = opCtx.Err()
			return "done", nil
		})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if ctx.Err() == nil {
		t.Fatalf("the caller's context was not cancelled, so the test proves nothing")
	}
	if innerErr != nil {
		t.Fatalf("the handler's context was cancelled with the caller's, want a separate one")
	}
}

func TestFinishReplacesResult(t *testing.T) {
	b := NewFakeBroker(connectedHealth())
	result, subject, err := b.Run(context.Background(), "health", childActor.ID, tara.RunHooks{
		Finish: func(s tara.Actor, r any, e error) (any, error) { return 42, nil },
	}, func(ctx context.Context, op *tara.Op) (any, error) { return "handler-value", nil })
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if result != 42 {
		t.Fatalf("Run returned result %#v, want 42 from Finish", result)
	}
	if subject != childActor {
		t.Fatalf("Run returned subject %q, want the child", subject.ID)
	}

	// Finish also replaces an error the handler returned.
	c := NewFakeBroker(connectedHealth())
	result, _, err = c.Run(context.Background(), "health", "", tara.RunHooks{
		Finish: func(s tara.Actor, r any, e error) (any, error) { return "recovered", nil },
	}, func(ctx context.Context, op *tara.Op) (any, error) {
		return nil, tara.Errf(tara.CodeResourceDenied, "portal said no")
	})
	if err != nil {
		t.Fatalf("Finish's replacement error was not used: %v", err)
	}
	if result != "recovered" {
		t.Fatalf("Run returned result %#v, want what Finish returned", result)
	}
}

func TestCallsRecorded(t *testing.T) {
	notConnected := emtaService()
	notConnected.State = tara.StateNotConnected
	b := NewFakeBroker(connectedHealth(), notConnected)

	b.Statuses()
	if _, err := b.Status("health"); err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if err := b.Enable("emta", "admin"); err != nil {
		t.Fatalf("Enable failed: %v", err)
	}
	if err := b.Disable("emta", "cli"); err != nil {
		t.Fatalf("Disable failed: %v", err)
	}
	opt := tara.LoginOptions{Method: tara.LoginMobileID, Phone: "+3725555555", IDCode: "60001019906"}
	b.SetStatus(tara.Status{Service: "emta", State: tara.StateNotConnected})
	if _, err := b.BeginLogin("emta", opt); err != nil {
		t.Fatalf("BeginLogin failed: %v", err)
	}
	b.Login("emta")
	b.CancelLogin("emta")
	if _, _, err := b.Run(context.Background(), "health", childActor.ID, tara.RunHooks{},
		func(ctx context.Context, op *tara.Op) (any, error) { return nil, nil }); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if _, err := b.Actors("health"); err != nil {
		t.Fatalf("Actors failed: %v", err)
	}
	if err := b.Rediscover(context.Background(), "health"); err != nil {
		t.Fatalf("Rediscover failed: %v", err)
	}

	want := []Call{
		{Method: "Statuses"},
		{Method: "Status", Service: "health"},
		{Method: "Enable", Service: "emta", By: "admin"},
		{Method: "Disable", Service: "emta", By: "cli"},
		{Method: "BeginLogin", Service: "emta", Login: opt},
		{Method: "Login", Service: "emta"},
		{Method: "CancelLogin", Service: "emta"},
		{Method: "Run", Service: "health", ActorID: childActor.ID},
		{Method: "Actors", Service: "health"},
		{Method: "Rediscover", Service: "health"},
	}
	if got := b.Calls(); !reflect.DeepEqual(got, want) {
		t.Fatalf("recorded calls are %v, want %v", methodNames(got), methodNames(want))
	}

	// The controls are not broker calls.
	b.SetStatus(tara.Status{Service: "health", State: tara.StateConnected})
	b.SetActors("health", nil)
	b.SetLogin("health", tara.LoginView{})
	b.SetClient("health", nil)
	b.FinishLogin("health", principalActor)
	b.FailLogin("health", "cancelled")
	if n := len(b.Calls()); n != len(want) {
		t.Fatalf("a control recorded a call: %d calls, want %d", n, len(want))
	}

	b.ResetCalls()
	if n := len(b.Calls()); n != 0 {
		t.Fatalf("ResetCalls left %d calls", n)
	}
}

// methodNames is a failure message that names the calls without printing the
// login options and ids they carry.
func methodNames(calls []Call) []string {
	out := make([]string, len(calls))
	for i, c := range calls {
		out[i] = c.Method + "/" + c.Service
	}
	return out
}

func TestFinishLogin(t *testing.T) {
	notConnected := connectedHealth()
	notConnected.State = tara.StateNotConnected
	b := NewFakeBroker(notConnected)
	if _, err := b.BeginLogin("health", tara.LoginOptions{Method: tara.LoginSmartIDQR}); err != nil {
		t.Fatalf("BeginLogin failed: %v", err)
	}

	b.FinishLogin("health", principalActor)

	st, err := b.Status("health")
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if st.State != tara.StateConnected {
		t.Fatalf("after FinishLogin the state is %q, want connected", st.State)
	}
	if st.Principal == nil || *st.Principal != principalActor {
		t.Fatalf("after FinishLogin the principal is not the one logged in")
	}
	view := b.Login("health")
	if view.State != "done" {
		t.Fatalf("after FinishLogin the view state is %q, want done", view.State)
	}
	if view.AttemptID != "attempt-1" || view.Method != tara.LoginSmartIDQR {
		t.Fatalf("FinishLogin changed the attempt id or method, want them kept")
	}
}

func TestFailLogin(t *testing.T) {
	notConnected := connectedHealth()
	notConnected.State = tara.StateNotConnected
	b := NewFakeBroker(notConnected)
	if _, err := b.BeginLogin("health", tara.LoginOptions{Method: tara.LoginSmartIDQR}); err != nil {
		t.Fatalf("BeginLogin failed: %v", err)
	}

	b.FailLogin("health", "the owner did not confirm")

	st, err := b.Status("health")
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if st.State != tara.StateNotConnected {
		t.Fatalf("after FailLogin the state is %q, want not_connected", st.State)
	}
	view := b.Login("health")
	if view.State != "failed" {
		t.Fatalf("after FailLogin the view state is %q, want failed", view.State)
	}
	if view.Error != "the owner did not confirm" {
		t.Fatalf("after FailLogin the view error is %q, want the message given", view.Error)
	}
}

func TestSetClient(t *testing.T) {
	b := NewFakeBroker(connectedHealth())
	client := &countingClient{}
	b.SetClient("health", client)

	var got tara.Client
	if _, _, err := b.Run(context.Background(), "health", "", tara.RunHooks{},
		func(ctx context.Context, op *tara.Op) (any, error) {
			got = op.Client
			return nil, nil
		}); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if got != client {
		t.Fatalf("the Op client is not the one SetClient set")
	}
}

func TestConcurrentUse(t *testing.T) {
	b := NewFakeBroker(connectedHealth(), emtaService())

	const workers, rounds = 8, 25
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < rounds; j++ {
				if _, err := b.Status("health"); err != nil {
					t.Errorf("Status failed: %v", err)
					return
				}
				if err := b.Enable("emta", "admin"); err != nil {
					t.Errorf("Enable failed: %v", err)
					return
				}
				b.SetStatus(tara.Status{Service: "emta", State: tara.StateNotConnected})
				b.Login("emta")
				b.Statuses()
				b.Calls()
			}
		}()
	}
	wg.Wait()

	// Every round makes four recorded broker calls: Status, Enable, Login and
	// Statuses. The controls leave nothing behind.
	want := 4 * workers * rounds
	if n := len(b.Calls()); n != want {
		t.Fatalf("recorded %d calls, want %d", n, want)
	}
	if _, err := b.Status("health"); err != nil {
		t.Fatalf("Status after concurrent use failed: %v", err)
	}
}

// countingClient is a tara.Client that answers nothing; it is only compared.
type countingClient struct{}

func (*countingClient) Do(ctx context.Context, req tara.Request) (*tara.Response, error) {
	return &tara.Response{Status: 200}, nil
}

// mustPanic runs fn and reports the panic message, failing the test when fn
// returns normally.
func mustPanic(t *testing.T, what string, fn func()) (msg string) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("%s did not panic", what)
		}
		msg = fmt.Sprint(r)
	}()
	fn()
	return ""
}

func TestNewFakeBrokerRejectsBadServices(t *testing.T) {
	if msg := mustPanic(t, "a service without a name", func() {
		NewFakeBroker(FakeService{Title: "nameless"})
	}); msg == "" {
		t.Fatalf("the panic carried no message")
	}

	if msg := mustPanic(t, "two services with one name", func() {
		NewFakeBroker(connectedHealth(), connectedHealth())
	}); msg == "" {
		t.Fatalf("the panic carried no message")
	}
}

func TestFailNextRejectsBadArgument(t *testing.T) {
	b := NewFakeBroker(connectedHealth())
	if msg := mustPanic(t, "FailNext with an unknown method", func() {
		b.FailNext("Statuses", errors.New("boom"))
	}); msg == "" {
		t.Fatalf("the panic carried no message")
	}
	if msg := mustPanic(t, "FailNext with a nil error", func() {
		b.FailNext("Actors", nil)
	}); msg == "" {
		t.Fatalf("the panic carried no message")
	}
	// Neither misuse may leave an injection armed.
	if got, err := b.Actors("health"); err != nil || len(got) != 2 {
		t.Fatalf("a rejected FailNext armed an injection: %d actors, error %v", len(got), err)
	}
}
