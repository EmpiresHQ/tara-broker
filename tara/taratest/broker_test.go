package taratest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
	"github.com/EmpiresHQ/tara-broker/testutil/storetest"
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
// within the real-time wait limit. It lets a test see that a Run in a goroutine has started
// without guessing how long that takes.
func waitForCalls(t *testing.T, b *FakeBroker, n int) []Call {
	t.Helper()
	deadline := time.Now().Add(fakeportal.WaitLimit)
	for {
		calls := b.Calls()
		if len(calls) >= n {
			return calls
		}
		if time.Now().After(deadline) {
			t.Fatalf("waited within the real-time wait limit for %d recorded calls, have %d", n, len(calls))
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
	clock := fakeportal.NewFakeClock(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	deadline := clock.Now().Add(tara.LoginTimeout)
	notConnected := connectedHealth()
	notConnected.State = tara.StateNotConnected
	notConnected.Clock = clock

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
		want := tara.LoginView{
			AttemptID: "attempt-1", Method: tara.LoginSmartIDQR, State: "pending",
			Surface: authn.SurfaceQRLink, Need: authn.InputNone, Revision: 1, Deadline: deadline,
		}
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
		want := tara.LoginView{
			AttemptID: "attempt-1", Method: tara.LoginMobileID, State: "pending",
			Surface: authn.SurfaceCompare, Need: authn.InputPhoneAndCode, Revision: 1, Deadline: deadline,
		}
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

	t.Run("carries the client's owner contact", func(t *testing.T) {
		contact := tara.OwnerContact{Phone: "+37255550123", Email: "owner@example.test"}
		client := NewFakeClient(stubDef(), true).SetContact(contact)
		svc := connectedHealth()
		svc.Client = client
		b := NewFakeBroker(svc)
		var got tara.OwnerContact
		_, _, err := b.Run(context.Background(), "health", "", tara.RunHooks{},
			func(ctx context.Context, op *tara.Op) (any, error) {
				got = op.Contact
				return nil, nil
			})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if got != contact {
			t.Fatalf("Op.Contact = %+v, want the contact set with SetContact", got)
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
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("Authorize did not run within the real-time wait limit after release")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run failed after release: %v", err)
		}
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("Run did not return within the real-time wait limit after release")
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
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("Run did not return within the real-time wait limit of the caller giving up")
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

// parityService is the minimal tara.Service a core needs to validate options
// and start a login attempt. Its protocol methods are never used here.
type parityService struct{ origin string }

func (s parityService) Name() string               { return "parity" }
func (s parityService) Title() string              { return "Parity" }
func (s parityService) Origin() string             { return s.origin }
func (s parityService) Endpoints() []tara.Endpoint { return nil }
func (s parityService) LoginStart() string         { return s.origin + "/sso/login" }
func (s parityService) LoginHosts() []string       { return nil }
func (s parityService) Refresh(context.Context, tara.Client) (time.Time, error) {
	return time.Time{}, tara.Errf(tara.CodeUpstream, "not used")
}
func (s parityService) Liveness(context.Context, tara.Client) (time.Time, error) {
	return time.Time{}, tara.Errf(tara.CodeUpstream, "not used")
}
func (s parityService) CompleteLogin(context.Context, tara.Client) (tara.Actor, time.Time, error) {
	return tara.Actor{}, time.Time{}, tara.Errf(tara.CodeUpstream, "not used")
}

// parityProvider lists the offers of one binding and runs no protocol.
type parityProvider struct {
	id     string
	offers []authn.Offer
}

func (p parityProvider) ID() string { return p.id }

func (p parityProvider) Offers() []authn.Offer { return p.offers }

func (p parityProvider) Run(ctx context.Context, rt authn.Runtime, offer authn.Offer, start authn.Start) (authn.Proof, error) {
	switch offer.Method {
	case authn.MethodSmartIDQR:
		if err := rt.Show(authn.Prompt{
			Surface:    authn.SurfaceQRLink,
			DeviceLink: "https://smart-id.test/?sessionToken=PARITY-MARKER",
		}); err != nil {
			return authn.Proof{}, err
		}
	default:
		if err := rt.Show(authn.Prompt{Surface: authn.SurfaceCompare, ControlCode: "4321"}); err != nil {
			return authn.Proof{}, err
		}
	}
	<-ctx.Done()
	return authn.Proof{}, ctx.Err()
}

// parityOffers returns the valid offers named by methods for one binding.
func parityOffers(binding, provider string, methods ...authn.Method) []authn.Offer {
	out := make([]authn.Offer, 0, len(methods))
	for _, m := range methods {
		var o authn.Offer
		o.Binding = binding
		o.Provider = provider
		o.Method = m
		switch m {
		case authn.MethodSmartIDQR:
			o.Input = authn.InputNone
			o.Surface = authn.SurfaceQRLink
		case authn.MethodSmartIDCode:
			o.Input = authn.InputPersonalCode
			o.Surface = authn.SurfaceCompare
		case authn.MethodMobileID:
			o.Input = authn.InputPhoneAndCode
			o.Surface = authn.SurfaceCompare
		}
		out = append(out, o)
	}
	return out
}

// parityBinding builds a binding that passes validation on the parity service.
func parityBinding(key string, offers []authn.Offer) authn.Binding {
	var allowed []authn.Method
	seen := make(map[authn.Method]bool)
	for _, o := range offers {
		if !seen[o.Method] {
			seen[o.Method] = true
			allowed = append(allowed, o.Method)
		}
	}
	return authn.Binding{
		Key:      key,
		Provider: parityProvider{id: key, offers: offers},
		Allowed:  allowed,
		Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
			return authn.Start{}, nil
		},
		Finalize: func(context.Context, authn.PortalIO, authn.Proof) error { return nil },
	}
}

// newParityCore builds a started, enabled core on the fake portal with the
// declared bindings as its policy.
func newParityCore(t *testing.T, bindings ...authn.Binding) (*tara.Core, *fakeportal.Portal) {
	t.Helper()
	p := fakeportal.New(t)
	st := storetest.OpenTemp(t)
	t.Cleanup(func() { st.Close() })
	c, err := tara.New(tara.Options{
		Store:      st,
		Services:   []tara.Service{parityService{origin: p.URL}},
		Clock:      p.Clock,
		Transport:  p.Transport(),
		TARABase:   p.TARAURL,
		GovSSOHost: "govsso.test",
		Policies: map[string]tara.Policy{
			"parity": {
				Login:   tara.LoginPlan{Bindings: bindings},
				Session: tara.SessionPolicy{Mode: tara.Passive},
			},
		},
	})
	if err != nil {
		t.Fatalf("tara.New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	if err := c.Enable("parity", "admin"); err != nil {
		t.Fatalf("Enable returned an error: %v", err)
	}
	return c, p
}

// newParityFake builds the fake broker with the same effective offers and an
// optional injectable clock.
func newParityFake(offers []authn.Offer, clocks ...tara.Clock) *FakeBroker {
	var clock tara.Clock
	if len(clocks) > 0 {
		clock = clocks[0]
	}
	return NewFakeBroker(FakeService{
		Name:   "parity",
		Title:  "Parity",
		State:  tara.StateNotConnected,
		Offers: offers,
		Clock:  clock,
	})
}

func parityOffersOf(bindings ...authn.Binding) []authn.Offer {
	var out []authn.Offer
	for _, b := range bindings {
		if b.Provider != nil {
			out = append(out, b.Provider.Offers()...)
		}
	}
	return out
}

func checkParityView(t *testing.T, label string, core, fake tara.LoginView) {
	t.Helper()
	if core.State != fake.State || core.State != "pending" {
		t.Fatalf("%s: state differs or is not pending", label)
	}
	if core.Binding != fake.Binding || core.Binding == "" {
		t.Fatalf("%s: binding differs from the fake or is empty", label)
	}
	if core.Provider != fake.Provider || core.Provider == "" {
		t.Fatalf("%s: provider differs from the fake or is empty", label)
	}
	if core.Method != fake.Method {
		t.Fatalf("%s: method differs from the fake", label)
	}
	if core.Surface != fake.Surface {
		t.Fatalf("%s: surface differs from the fake", label)
	}
	if core.Need != fake.Need {
		t.Fatalf("%s: input need differs from the fake", label)
	}
	if core.Revision == 0 || fake.Revision != 1 {
		t.Fatalf("%s: a new attempt has no initial revision", label)
	}
	if core.Source != fake.Source || core.Source != tara.Owner {
		t.Fatalf("%s: source differs from the fake or is not owner", label)
	}
}

// TestFakeOfferParity covers E19-T1: the core and FakeBroker resolve login
// selections, refusals and cancellation identically.
func TestFakeOfferParity(t *testing.T) {
	qr := parityOffers("govsso", "govsso", authn.MethodSmartIDQR)
	mobile := parityOffers("govsso", "govsso", authn.MethodMobileID)
	both := parityOffers("govsso", "govsso", authn.MethodSmartIDQR, authn.MethodMobileID)

	cases := []struct {
		name       string
		bindings   []authn.Binding
		opt        tara.LoginOptions
		wantErr    string
		wantMethod tara.LoginMethod
		wantBind   string
	}{
		{
			name:       "qr selected by method",
			bindings:   []authn.Binding{parityBinding("govsso", both)},
			opt:        tara.LoginOptions{Method: tara.LoginSmartIDQR},
			wantMethod: tara.LoginSmartIDQR,
			wantBind:   "govsso",
		},
		{
			name:       "qr preferred when no method is named",
			bindings:   []authn.Binding{parityBinding("govsso", parityOffers("govsso", "govsso", authn.MethodMobileID, authn.MethodSmartIDQR))},
			opt:        tara.LoginOptions{},
			wantMethod: tara.LoginSmartIDQR,
			wantBind:   "govsso",
		},
		{
			name:       "only mobile is unambiguous when qr is not advertised",
			bindings:   []authn.Binding{parityBinding("govsso", mobile)},
			opt:        tara.LoginOptions{Phone: "+3725555555", IDCode: "60001019906"},
			wantMethod: tara.LoginMobileID,
			wantBind:   "govsso",
		},
		{
			name:       "binding and method select one offer",
			bindings:   []authn.Binding{parityBinding("govsso", both)},
			opt:        tara.LoginOptions{Binding: "govsso", Method: tara.LoginMobileID, Phone: "+3725555555", IDCode: "60001019906"},
			wantMethod: tara.LoginMobileID,
			wantBind:   "govsso",
		},
		{
			name: "hidden offers do not activate legacy fallback",
			bindings: []authn.Binding{parityBinding("govsso", []authn.Offer{{
				Binding: "govsso", Provider: "govsso",
				Method: authn.MethodSmartIDCode, Input: authn.InputWidget, Surface: authn.SurfaceWidget,
			}})},
			opt:     tara.LoginOptions{Method: tara.LoginSmartIDQR},
			wantErr: "bad_request: login method is not offered",
		},
		{
			name:     "unsupported binding",
			bindings: []authn.Binding{parityBinding("govsso", both)},
			opt:      tara.LoginOptions{Binding: "smit", Method: tara.LoginSmartIDQR},
			wantErr:  "bad_request: login binding is not available",
		},
		{
			name:     "unsupported method",
			bindings: []authn.Binding{parityBinding("govsso", qr)},
			opt:      tara.LoginOptions{Method: tara.LoginMobileID, Phone: "+3725555555", IDCode: "60001019906"},
			wantErr:  "bad_request: login method is not offered",
		},
		{
			name:     "unknown method",
			bindings: []authn.Binding{parityBinding("govsso", both)},
			opt:      tara.LoginOptions{Method: tara.LoginMethod("sms")},
			wantErr:  "bad_request: unknown login method",
		},
		{
			name:     "ambiguous method across bindings",
			bindings: []authn.Binding{parityBinding("govsso", qr), parityBinding("smit", parityOffers("smit", "smit", authn.MethodSmartIDQR))},
			opt:      tara.LoginOptions{Method: tara.LoginSmartIDQR},
			wantErr:  "bad_request: login selection is ambiguous",
		},
		{
			name:     "ambiguous default qr across bindings",
			bindings: []authn.Binding{parityBinding("govsso", qr), parityBinding("smit", parityOffers("smit", "smit", authn.MethodSmartIDQR))},
			opt:      tara.LoginOptions{},
			wantErr:  "bad_request: login selection is ambiguous",
		},
		{
			name:     "agent source needs a token and expected principal",
			bindings: []authn.Binding{parityBinding("govsso", both)},
			opt:      tara.LoginOptions{Method: tara.LoginSmartIDQR, Source: tara.Agent, TokenID: 7},
			wantErr:  "bad_request: agent login needs a token and expected principal",
		},
		{
			name:     "agent local card is refused",
			bindings: []authn.Binding{parityBinding("govsso", both)},
			opt: tara.LoginOptions{
				Method: tara.LoginIDCard, Source: tara.Agent, TokenID: 7, ExpectedPrincipal: "60001019906",
			},
			wantErr: "bad_request: an agent may not use local signing",
		},
		{
			name:     "automatic card source is refused",
			bindings: []authn.Binding{parityBinding("govsso", both)},
			opt:      tara.LoginOptions{Method: tara.LoginSmartIDQR, Source: tara.AutomaticCard},
			wantErr:  "bad_request: login source is not available",
		},
		{
			name:     "unknown source is refused",
			bindings: []authn.Binding{parityBinding("govsso", both)},
			opt:      tara.LoginOptions{Method: tara.LoginSmartIDQR, Source: tara.LoginSource(99)},
			wantErr:  "bad_request: unknown login source",
		},
		{
			name:     "mobile needs both inputs",
			bindings: []authn.Binding{parityBinding("govsso", mobile)},
			opt:      tara.LoginOptions{Method: tara.LoginMobileID, Phone: "+3725555555"},
			wantErr:  "bad_request: phone number and personal code are required",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			core, portal := newParityCore(t, tc.bindings...)
			fake := newParityFake(parityOffersOf(tc.bindings...))

			coreID, coreErr := core.BeginLogin("parity", tc.opt)
			fakeID, fakeErr := fake.BeginLogin("parity", tc.opt)

			if tc.wantErr != "" {
				if coreErr == nil || fakeErr == nil {
					t.Fatalf("BeginLogin accepted a refused selection")
				}
				if coreErr.Error() != tc.wantErr || fakeErr.Error() != tc.wantErr {
					t.Fatalf("the refusal differs from the fixed message: core %q, fake %q, want %q",
						coreErr.Error(), fakeErr.Error(), tc.wantErr)
				}
				if tara.CodeOf(coreErr) != tara.CodeBadRequest || tara.CodeOf(fakeErr) != tara.CodeBadRequest {
					t.Fatalf("a refused selection did not carry the bad_request code")
				}
				if coreID != "" || fakeID != "" {
					t.Fatalf("a refused selection returned an attempt id")
				}
				if n := len(portal.Requests()); n != 0 {
					t.Fatalf("a refused selection sent %d requests, want none", n)
				}
				if core.Login("parity") != (tara.LoginView{}) || fake.Login("parity") != (tara.LoginView{}) {
					t.Fatalf("a refused selection left a login view behind")
				}
				return
			}

			if coreErr != nil || fakeErr != nil {
				t.Fatalf("BeginLogin refused a supported selection: core %v, fake %v", coreErr, fakeErr)
			}
			if coreID == "" || fakeID == "" {
				t.Fatalf("a supported selection returned an empty attempt id")
			}
			coreView, fakeView := core.Login("parity"), fake.Login("parity")
			checkParityView(t, tc.name, coreView, fakeView)
			if coreView.Method != tc.wantMethod || fakeView.Method != tc.wantMethod {
				t.Fatalf("%s: selected method is %q, want %q", tc.name, coreView.Method, tc.wantMethod)
			}
			if coreView.Binding != tc.wantBind || fakeView.Binding != tc.wantBind {
				t.Fatalf("%s: selected binding is %q, want %q", tc.name, coreView.Binding, tc.wantBind)
			}
		})
	}

	t.Run("cancellation parity", func(t *testing.T) {
		b := parityBinding("govsso", qr)
		core, _ := newParityCore(t, b)
		fake := newParityFake(parityOffersOf(b))

		coreFirst, err := core.BeginLogin("parity", tara.LoginOptions{Method: tara.LoginSmartIDQR})
		if err != nil {
			t.Fatalf("core BeginLogin returned an error: %v", err)
		}
		fakeFirst, err := fake.BeginLogin("parity", tara.LoginOptions{Method: tara.LoginSmartIDQR})
		if err != nil {
			t.Fatalf("fake BeginLogin returned an error: %v", err)
		}
		coreSecond, err := core.BeginLogin("parity", tara.LoginOptions{Method: tara.LoginSmartIDQR})
		if err != nil {
			t.Fatalf("core replacement BeginLogin returned an error: %v", err)
		}
		fakeSecond, err := fake.BeginLogin("parity", tara.LoginOptions{Method: tara.LoginSmartIDQR})
		if err != nil {
			t.Fatalf("fake replacement BeginLogin returned an error: %v", err)
		}

		if core.CancelAttempt("parity", coreFirst) || fake.CancelAttempt("parity", fakeFirst) {
			t.Fatalf("a stale attempt id cancelled its replacement")
		}
		if core.CancelAttempt("parity", "") || fake.CancelAttempt("parity", "") {
			t.Fatalf("an empty attempt id cancelled an attempt")
		}
		if core.CancelAttempt("nope", coreSecond) || fake.CancelAttempt("nope", fakeSecond) {
			t.Fatalf("an unknown service cancelled an attempt")
		}
		if cv, fv := core.Login("parity"), fake.Login("parity"); cv.AttemptID != coreSecond || fv.AttemptID != fakeSecond {
			t.Fatalf("a stale cancellation changed the replacement's view")
		}

		if !core.CancelAttempt("parity", coreSecond) || !fake.CancelAttempt("parity", fakeSecond) {
			t.Fatalf("CancelAttempt refused the current attempt")
		}
		if core.Login("parity") != (tara.LoginView{}) || fake.Login("parity") != (tara.LoginView{}) {
			t.Fatalf("CancelAttempt left a view behind")
		}
		if core.CancelAttempt("parity", coreSecond) || fake.CancelAttempt("parity", fakeSecond) {
			t.Fatalf("CancelAttempt cancelled an already cancelled attempt")
		}
	})

	t.Run("explicit empty offers do not activate legacy fallback", func(t *testing.T) {
		fake := newParityFake([]authn.Offer{})
		id, err := fake.BeginLogin("parity", tara.LoginOptions{Method: tara.LoginSmartIDQR})
		if err == nil || err.Error() != "bad_request: login method is not offered" {
			t.Fatalf("explicitly empty offers did not refuse an unadvertised login")
		}
		if id != "" {
			t.Fatalf("an explicitly empty offer set returned an attempt id")
		}
		if fake.Login("parity") != (tara.LoginView{}) {
			t.Fatalf("an explicitly empty offer set left a login view behind")
		}
	})

	t.Run("set status filters hidden offers and keeps configured emptiness", func(t *testing.T) {
		qr := authn.Offer{
			Binding: "govsso", Provider: "govsso",
			Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRLink,
		}
		hidden := authn.Offer{
			Binding: "govsso", Provider: "govsso",
			Method: authn.MethodSmartIDCode, Input: authn.InputWidget, Surface: authn.SurfaceWidget,
		}
		fake := NewFakeBroker(FakeService{Name: "parity", State: tara.StateNotConnected})
		fake.SetStatus(tara.Status{Service: "parity", State: tara.StateNotConnected, Offers: []authn.Offer{qr, hidden}})
		st, err := fake.Status("parity")
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		if len(st.Offers) != 1 || st.Offers[0].Method != authn.MethodSmartIDQR {
			t.Fatalf("SetStatus did not filter hidden offers out of Status.Offers")
		}
		id, err := fake.BeginLogin("parity", tara.LoginOptions{})
		if err != nil {
			t.Fatalf("BeginLogin refused the visible offer: %v", err)
		}
		if view := fake.Login("parity"); view.Method != tara.LoginSmartIDQR {
			t.Fatalf("the login view names method %q, want %q", view.Method, tara.LoginSmartIDQR)
		}
		if !fake.CancelAttempt("parity", id) {
			t.Fatalf("CancelAttempt refused the current attempt")
		}

		fake2 := NewFakeBroker(FakeService{Name: "parity", State: tara.StateNotConnected})
		fake2.SetStatus(tara.Status{Service: "parity", State: tara.StateNotConnected, Offers: []authn.Offer{hidden}})
		st2, err := fake2.Status("parity")
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		if len(st2.Offers) != 0 {
			t.Fatalf("SetStatus kept a hidden offer in Status.Offers")
		}
		id, err = fake2.BeginLogin("parity", tara.LoginOptions{Method: tara.LoginSmartIDQR})
		if err == nil || err.Error() != "bad_request: login method is not offered" {
			t.Fatalf("hidden offers fell back to legacy login methods")
		}
		if id != "" {
			t.Fatalf("a hidden offer set returned an attempt id")
		}
	})

	t.Run("expiry parity", func(t *testing.T) {
		b := parityBinding("govsso", qr)
		core, portal := newParityCore(t, b)
		fake := newParityFake(parityOffersOf(b), portal.Clock)
		coreID, err := core.BeginLogin("parity", tara.LoginOptions{Method: tara.LoginSmartIDQR})
		if err != nil {
			t.Fatalf("core BeginLogin returned an error: %v", err)
		}
		fakeID, err := fake.BeginLogin("parity", tara.LoginOptions{Method: tara.LoginSmartIDQR})
		if err != nil {
			t.Fatalf("fake BeginLogin returned an error: %v", err)
		}
		if coreID == "" || fakeID == "" {
			t.Fatalf("BeginLogin returned an empty attempt id")
		}
		cv, fv := core.Login("parity"), fake.Login("parity")
		if cv.Deadline.IsZero() || !cv.Deadline.Equal(fv.Deadline) {
			t.Fatalf("core and fake login deadlines differ or are zero")
		}
		wantDeadline := portal.Clock.Now().Add(tara.LoginTimeout)
		if !cv.Deadline.Equal(wantDeadline) || !fv.Deadline.Equal(wantDeadline) {
			t.Fatalf("a new attempt's deadline is not LoginTimeout from now")
		}

		portal.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool {
			return core.Login("parity").DeviceLink != ""
		})
		cv = core.Login("parity")
		if cv.DeviceLink == "" {
			t.Fatalf("the core login never showed a device link")
		}
		fake.SetLogin("parity", cv)
		if got := fake.Login("parity"); got.DeviceLink == "" {
			t.Fatalf("the fake suppressed a live device link")
		}
		portal.Clock.Advance(tara.LoginTimeout)
		afterCore, afterFake := core.Login("parity"), fake.Login("parity")
		if afterCore.DeviceLink != "" || afterCore.QRPNG != "" || afterCore.ControlCode != "" {
			t.Fatalf("the core kept a prompt after the attempt deadline")
		}
		if afterFake.DeviceLink != "" || afterFake.QRPNG != "" || afterFake.ControlCode != "" {
			t.Fatalf("the fake kept a prompt after the attempt deadline")
		}

		now := portal.Clock.Now()
		fake.SetLogin("parity", tara.LoginView{
			AttemptID: "attempt-x", State: "pending",
			DeviceLink: "L", QRPNG: "P", ControlCode: "C",
			Deadline: now.Add(time.Hour), FrameUntil: now.Add(time.Second), Revision: 7,
		})
		if got := fake.Login("parity"); got.DeviceLink == "" || got.QRPNG == "" || got.ControlCode == "" {
			t.Fatalf("the fake suppressed live prompts before the frame expired")
		}
		portal.Clock.Advance(time.Second)
		got := fake.Login("parity")
		if got.DeviceLink != "" || got.QRPNG != "" || got.ControlCode != "" {
			t.Fatalf("the fake kept a frame or code after FrameUntil")
		}

		now = portal.Clock.Now()
		fake.SetLogin("parity", tara.LoginView{
			AttemptID: "attempt-y", State: "pending",
			DeviceLink: "L", QRPNG: "P", ControlCode: "C",
			Deadline: now.Add(time.Second), Revision: 8,
		})
		portal.Clock.Advance(time.Second)
		got = fake.Login("parity")
		if got.DeviceLink != "" || got.QRPNG != "" || got.ControlCode != "" {
			t.Fatalf("the fake kept a frame or code after the attempt deadline")
		}
	})

	t.Run("fake offers are deep copied", func(t *testing.T) {
		offers := parityOffers("govsso", "govsso", authn.MethodSmartIDQR, authn.MethodMobileID)
		fake := newParityFake(offers)

		st, err := fake.Status("parity")
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		if !reflect.DeepEqual(st.Offers, offers) {
			t.Fatalf("FakeBroker Status.Offers does not match the declared offers")
		}
		st.Offers[0].Binding = "mutated"
		st.Offers[0].Method = authn.MethodIDCard
		again, err := fake.Status("parity")
		if err != nil {
			t.Fatalf("second Status returned an error: %v", err)
		}
		if !reflect.DeepEqual(again.Offers, offers) {
			t.Fatalf("mutating the returned status changed the fake's offers")
		}
	})
}

// expectFakePanic fails the test unless fn panics, the way the fake controls
// refuse an invalid call.
func expectFakePanic(t *testing.T, what string, fn func()) {
	t.Helper()
	panicked := false
	func() {
		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()
		fn()
	}()
	if !panicked {
		t.Fatalf("%s: the fake accepted the invalid call", what)
	}
}

// TestFakeBrowserBehaviour covers E19-T3c's fake mirror: the fake reserves one
// browser controller, issues a fresh bounded challenge, consumes one bounded
// result and refuses stale attempts and foreign viewers without touching the
// ordinary login view.
func TestFakeBrowserBehaviour(t *testing.T) {
	const launchState = "state-1"
	clock := fakeportal.NewFakeClock(time.Date(2026, 3, 3, 9, 0, 0, 0, time.UTC))
	offers := parityOffers("govsso", "govsso", authn.MethodSmartIDQR)
	b := NewFakeBroker(FakeService{
		Name: "parity", Title: "Parity", State: tara.StateNotConnected, Offers: offers, Clock: clock,
	})
	id, err := b.BeginLogin("parity", tara.LoginOptions{Method: tara.LoginSmartIDQR})
	if err != nil {
		t.Fatalf("FakeBroker.BeginLogin returned an error: %v", err)
	}
	if id == "" {
		t.Fatal("FakeBroker.BeginLogin returned an empty attempt id")
	}
	if _, err := b.ClaimBrowser("parity", id, "viewer-1"); err == nil {
		t.Fatal("the fake accepted a browser claim without a pending launch")
	} else if err.Error() != "bad_request: no browser interaction is waiting" || tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("a claim without a launch returned %v, want the fixed refusal", err)
	}
	launch := authn.BrowserLaunch{
		Origin:       "https://id.example",
		Path:         "/bridge",
		SessionToken: "session-token",
		State:        launchState,
		Method:       tara.LoginSmartIDQR,
		Until:        clock.Now().Add(time.Minute),
	}
	expectFakePanic(t, "oversized session token", func() {
		l := launch
		l.SessionToken = strings.Repeat("s", fakeBrowserValueLimit+1)
		b.SetBrowserLaunch("parity", l)
	})
	expectFakePanic(t, "oversized path", func() {
		l := launch
		l.Path = "/" + strings.Repeat("p", 2048)
		b.SetBrowserLaunch("parity", l)
	})
	expectFakePanic(t, "method mismatch", func() {
		l := launch
		l.Method = tara.LoginMobileID
		b.SetBrowserLaunch("parity", l)
	})
	expectFakePanic(t, "origin with path", func() {
		l := launch
		l.Origin = "https://id.example/bridge"
		b.SetBrowserLaunch("parity", l)
	})
	expectFakePanic(t, "past launch deadline", func() {
		l := launch
		l.Until = clock.Now().Add(-time.Second)
		b.SetBrowserLaunch("parity", l)
	})
	if _, err := b.ClaimBrowser("parity", id, "viewer-invalid"); err == nil {
		t.Fatal("a refused invalid launch left a claimable launch behind")
	}

	b.SetBrowserLaunch("parity", launch)
	expectFakePanic(t, "second interaction on the same attempt", func() {
		l := launch
		l.State = "state-other"
		b.SetBrowserLaunch("parity", l)
	})
	before := b.Login("parity")
	won, err := b.ClaimBrowser("parity", id, "viewer-1")
	if err != nil {
		t.Fatalf("the fake refused a valid browser claim: %v", err)
	}
	if won.Challenge == "" {
		t.Fatal("the fake issued no challenge")
	}
	if won.Origin != launch.Origin || won.Path != launch.Path || won.State != launch.State || won.Method != launch.Method {
		t.Fatal("the fake's launch does not match the armed interaction")
	}
	expectFakePanic(t, "rearming after a claim", func() {
		b.SetBrowserLaunch("parity", launch)
	})
	if got := b.Login("parity"); got != before {
		t.Fatal("the fake's ordinary login view changed on a browser claim")
	}
	if _, err := b.ClaimBrowser("parity", id, "viewer-2"); err == nil {
		t.Fatal("the fake allowed a second browser controller")
	} else if err.Error() != "bad_request: the login attempt already has a controller" {
		t.Fatalf("a second fake claim returned %v, want the fixed refusal", err)
	}
	good := authn.BrowserResult{Challenge: won.Challenge, ReturnToken: "return-token", State: launchState}
	if err := b.SubmitBrowser("parity", id, "viewer-2", good); err == nil {
		t.Fatal("the fake accepted a foreign viewer's browser result")
	} else if err.Error() != "bad_request: not the browser controller of this login" {
		t.Fatalf("a foreign viewer result returned %v, want the fixed refusal", err)
	}
	wrong := good
	wrong.Challenge = "wrong-challenge"
	if err := b.SubmitBrowser("parity", id, "viewer-1", wrong); err == nil {
		t.Fatal("the fake accepted a wrong browser challenge")
	} else if err.Error() != "bad_request: the browser result does not match the launch" {
		t.Fatalf("a wrong challenge returned %v, want the fixed refusal", err)
	}
	empty := good
	empty.ReturnToken = ""
	if err := b.SubmitBrowser("parity", id, "viewer-1", empty); err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatal("the fake accepted an empty return token")
	}
	big := good
	big.ReturnToken = strings.Repeat("r", 4097)
	if err := b.SubmitBrowser("parity", id, "viewer-1", big); err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatal("the fake accepted an oversized return token")
	}
	if err := b.SubmitBrowser("parity", id, "viewer-1", good); err != nil {
		t.Fatalf("the fake refused a valid browser result: %v", err)
	}
	if got, ok := b.BrowserResult("parity"); !ok || got != good {
		t.Fatal("the fake did not keep the submitted browser result")
	}
	expectFakePanic(t, "rearming after a consumed result", func() {
		b.SetBrowserLaunch("parity", launch)
	})
	if got, ok := b.BrowserResult("parity"); !ok || got != good {
		t.Fatal("rearming a consumed attempt erased the submitted browser result")
	}
	if err := b.SubmitBrowser("parity", id, "viewer-1", good); err == nil {
		t.Fatal("the fake accepted the same browser result twice")
	} else if err.Error() != "bad_request: the browser result was already submitted" {
		t.Fatalf("a duplicate result returned %v, want the fixed refusal", err)
	}
	if got := b.Login("parity"); got != before {
		t.Fatal("the fake's ordinary login view changed on a browser result")
	}

	id2, err := b.BeginLogin("parity", tara.LoginOptions{Method: tara.LoginSmartIDQR})
	if err != nil || id2 == "" || id2 == id {
		t.Fatalf("the fake did not start a replacement attempt")
	}
	b.SetBrowserLaunch("parity", launch)
	if _, err := b.ClaimBrowser("parity", id, "viewer-1"); err == nil {
		t.Fatal("the fake accepted a browser claim on a replaced attempt")
	} else if err.Error() != "bad_request: no such login attempt" {
		t.Fatalf("a replaced attempt claim returned %v, want the fixed refusal", err)
	}

	b2 := NewFakeBroker(FakeService{
		Name: "parity", Title: "Parity", State: tara.StateNotConnected, Offers: offers, Clock: clock,
	})
	idD, err := b2.BeginLogin("parity", tara.LoginOptions{Method: tara.LoginSmartIDQR})
	if err != nil {
		t.Fatalf("FakeBroker.BeginLogin on the deadline broker returned an error: %v", err)
	}
	b2.SetBrowserLaunch("parity", launch)
	clock.Advance(tara.LoginTimeout + time.Second)
	if _, err := b2.ClaimBrowser("parity", idD, "viewer-deadline"); err == nil {
		t.Fatal("the fake accepted a browser claim after the attempt deadline")
	} else if err.Error() != "timeout: the browser login timed out" || tara.CodeOf(err) != tara.CodeTimeout {
		t.Fatalf("an expired fake claim returned %v, want the fixed timeout", err)
	}
}

// TestFakeAgentLogin checks the fake's mirror of the agent admission and join
// rules: one matching attempt is joined with the starter retained, a different
// selection or an owner attempt is refused, an owner still replaces the agent
// attempt and an agent may not use local signing.
func TestFakeAgentLogin(t *testing.T) {
	offers := []authn.Offer{
		{
			Binding: "govsso", Provider: "govsso",
			Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRLink,
		},
		{
			Binding: "govsso", Provider: "govsso",
			Method: authn.MethodMobileID, Input: authn.InputPhoneAndCode, Surface: authn.SurfaceCompare,
			StoredPush: true,
		},
	}
	opt := tara.LoginOptions{
		Method: tara.LoginMobileID, Source: tara.Agent, TokenID: 7, ExpectedPrincipal: "60001019906",
	}
	fake := NewFakeBroker(FakeService{Name: "parity", State: tara.StateNotConnected, Offers: offers})
	first, err := fake.BeginLogin("parity", opt)
	if err != nil || first == "" {
		t.Fatalf("agent BeginLogin returned an error or empty id: %v", err)
	}
	view := fake.Login("parity")
	if view.Source != tara.Agent || view.StarterID != 7 {
		t.Fatal("the agent attempt does not carry its source and starter")
	}
	joined, err := fake.BeginLogin("parity", opt)
	if err != nil || joined != first {
		t.Fatalf("a matching agent BeginLogin did not join the attempt: %v", err)
	}
	if got := len(fake.Calls()); got == 0 {
		t.Fatal("the fake recorded no BeginLogin calls")
	}
	conflict := opt
	conflict.Method = tara.LoginSmartIDQR
	if id, err := fake.BeginLogin("parity", conflict); err == nil ||
		err.Error() != "bad_request: another login attempt is in progress" || id != "" {
		t.Fatalf("a different agent selection returned %q, want the conflict refusal", err)
	}
	if fake.Login("parity").AttemptID != first {
		t.Fatal("a conflicting agent selection replaced the active attempt")
	}
	ownerID, err := fake.BeginLogin("parity", tara.LoginOptions{Method: tara.LoginSmartIDQR})
	if err != nil || ownerID == "" || ownerID == first {
		t.Fatalf("the owner did not replace the agent attempt: %v", err)
	}
	if got := fake.Login("parity"); got.Source != tara.Owner || got.StarterID != 0 {
		t.Fatal("the owner replacement did not clear the agent starter fields")
	}

	fresh := NewFakeBroker(FakeService{Name: "parity", State: tara.StateNotConnected, Offers: offers})
	card := tara.LoginOptions{
		Method: tara.LoginIDCard, Source: tara.Agent, TokenID: 7, ExpectedPrincipal: "60001019906",
	}
	if id, err := fresh.BeginLogin("parity", card); err == nil ||
		err.Error() != "bad_request: an agent may not use local signing" || id != "" {
		t.Fatalf("an agent local card returned %q, want the fixed local-signing refusal", err)
	}
	if got := fresh.Login("parity"); got != (tara.LoginView{}) {
		t.Fatal("a refused agent local card left a login view")
	}

	classicOffers := []authn.Offer{{
		Binding: "govsso", Provider: "govsso",
		Method: authn.MethodSmartIDCode, Input: authn.InputPersonalCode,
		Surface: authn.SurfaceCompare, StoredPush: true,
	}}
	classic := tara.LoginOptions{
		Method: tara.LoginSmartIDCode, Source: tara.Agent, TokenID: 9, ExpectedPrincipal: "60001019906",
	}
	classicFake := NewFakeBroker(FakeService{Name: "parity", State: tara.StateNotConnected, Offers: classicOffers})
	classicID, err := classicFake.BeginLogin("parity", classic)
	if err != nil || classicID == "" {
		t.Fatalf("agent stored classic BeginLogin returned an error or empty id: %v", err)
	}
	classicView := classicFake.Login("parity")
	if classicView.Method != tara.LoginSmartIDCode || classicView.Source != tara.Agent || classicView.StarterID != 9 {
		t.Fatal("the stored classic agent attempt does not carry its method, source and starter")
	}
	classicJoined, err := classicFake.BeginLogin("parity", classic)
	if err != nil || classicJoined != classicID {
		t.Fatalf("a matching stored classic agent BeginLogin did not join the attempt: %v", err)
	}

	noPushOffers := []authn.Offer{{
		Binding: "govsso", Provider: "govsso",
		Method: authn.MethodSmartIDCode, Input: authn.InputPersonalCode,
		Surface: authn.SurfaceCompare,
	}}
	noPush := NewFakeBroker(FakeService{Name: "parity", State: tara.StateNotConnected, Offers: noPushOffers})
	if id, err := noPush.BeginLogin("parity", classic); err == nil ||
		err.Error() != "bad_request: login method does not support stored inputs" || id != "" {
		t.Fatalf("an agent classic offer without StoredPush returned %q, want the fixed stored-inputs refusal", err)
	}
}
