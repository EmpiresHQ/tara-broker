package tara

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/EmpiresHQ/tara-broker/store"
)

// The hook-order cases of docs/plan/EM-mocks.md ("Keeping the fake honest") run
// here against the real *Core, under the same names and with the same cases as
// in tara/taratest. A disagreement between the core and FakeBroker about the
// order of the hooks of contracts section 8 makes one of the two files fail.

func TestRunHooksOrder(t *testing.T) {
	f := newExecTest(t)
	trace := &hookTrace{}

	var fnCalls int
	result, subject, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
		func(context.Context, *Op) (any, error) {
			trace.note("fn")
			fnCalls++
			return "value", nil
		})
	if err != nil {
		t.Fatalf("Run returned an error, want none")
	}
	if fnCalls != 1 {
		t.Fatalf("the handler ran %d times, want once", fnCalls)
	}
	if result != "value" {
		t.Fatalf("Run did not return the handler's value")
	}
	if subject != wantPrincipal {
		t.Fatalf("Run returned a subject that is not the principal")
	}

	if order := trace.events(); !reflect.DeepEqual(order, []string{"authorize", "fn", "finish"}) {
		t.Fatalf("the operation ran as %v, want authorize, the handler, then finish", order)
	}
	if got := len(trace.rejects()); got != 0 {
		t.Fatalf("Reject ran %d times, want never", got)
	}
	if got := trace.finishes(); got != 1 {
		t.Fatalf("Finish ran %d times, want once", got)
	}
	if principals := trace.authorized(); len(principals) != 1 || principals[0] != wantPrincipal {
		t.Fatalf("Authorize did not get the service's principal exactly once")
	}
	who, value, finishErr := trace.answered()
	if who != wantPrincipal {
		t.Fatalf("Finish got a subject that is not the principal")
	}
	if value != "value" || finishErr != nil {
		t.Fatalf("Finish did not get the handler's value with no error")
	}
}

func TestRejectWhenNotConnected(t *testing.T) {
	for _, state := range []State{StateDisabled, StateNotConnected, StateRecovering, StateLoggingIn} {
		t.Run(string(state), func(t *testing.T) {
			c, _, _ := newRunTest(t)
			s := testSvc(t, c)
			s.mu.Lock()
			s.state = state
			s.mu.Unlock()

			trace := &hookTrace{}
			var ran atomic.Bool
			result, subject, err := c.Run(context.Background(), runService, "", trace.hooks(),
				func(context.Context, *Op) (any, error) {
					ran.Store(true)
					return nil, nil
				})
			if code := CodeOf(err); code != CodeNotConnected {
				t.Fatalf("Run in state %q gave code %q, want %q", state, code, CodeNotConnected)
			}
			if ran.Load() {
				t.Fatalf("Run in state %q ran the handler, want it skipped", state)
			}
			if result != nil {
				t.Fatalf("Run in state %q returned a result", state)
			}
			if subject != (Actor{}) {
				t.Fatalf("Run in state %q returned a subject", state)
			}
			if order := trace.events(); !reflect.DeepEqual(order, []string{"reject"}) {
				t.Fatalf("Run in state %q called %v, want only Reject", state, order)
			}
			rejected := trace.rejects()
			if len(rejected) != 1 {
				t.Fatalf("Run in state %q called Reject %d times, want once", state, len(rejected))
			}
			if code := CodeOf(rejected[0]); code != CodeNotConnected {
				t.Fatalf("Reject in state %q got code %q, want %q", state, code, CodeNotConnected)
			}
			if got := trace.finishes(); got != 0 {
				t.Fatalf("Run in state %q called Finish %d times, want never", state, got)
			}
		})
	}
}

func TestAuthorizeErrorSkipsFinish(t *testing.T) {
	f := newExecTest(t)
	denied := errors.New("token revoked")

	var authorizeCalls, fnCalls, finishCalls, rejectCalls int
	result, subject, err := f.c.Run(context.Background(), runService, "", RunHooks{
		Reject:    func(error) { rejectCalls++ },
		Authorize: func(Actor) error { authorizeCalls++; return denied },
		Finish: func(_ Actor, r any, e error) (any, error) {
			finishCalls++
			return r, e
		},
	}, func(context.Context, *Op) (any, error) {
		fnCalls++
		return nil, nil
	})
	if !errors.Is(err, denied) {
		t.Fatalf("Run returned code %q, want the error Authorize gave", CodeOf(err))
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
	if result != nil {
		t.Fatalf("an operation Authorize refused returned a result")
	}
	if subject != (Actor{}) {
		t.Fatalf("an operation Authorize refused returned a subject")
	}
}

// TestActorRefusedGoesThroughFinish runs the two cases of the same test in
// tara/taratest: an id nothing knows, and a known identity the portal does not
// allow acting as. The refused identity is cached in the store, as discovery
// leaves it.
func TestActorRefusedGoesThroughFinish(t *testing.T) {
	child := store.ActorRow{
		ID:         "A",
		Name:       "Jaan Maasikas",
		Kind:       "person",
		Relation:   "CHILD1",
		Switchable: "no",
	}
	cases := []struct {
		name    string
		actorID string
		actors  []store.ActorRow
	}{
		{"unknown id", "ACTOR-00000000", nil},
		{"switch no", child.ID, []store.ActorRow{
			{ID: testPrincipalID, Name: runPrincipalName, Kind: "person", Relation: "SELF", Switchable: "yes"},
			child,
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newExecTest(t)
			if tc.actors != nil {
				if err := f.st.ReplaceActors(runService, testPrincipalID, tc.actors); err != nil {
					t.Fatalf("seeding the actor cache returned an error")
				}
			}

			var authorizeCalls, fnCalls, finishCalls int
			var finishSubject Actor
			var finishResult any
			var finishErr error
			result, subject, err := f.c.Run(context.Background(), runService, tc.actorID, RunHooks{
				Authorize: func(Actor) error { authorizeCalls++; return nil },
				Finish: func(s Actor, r any, e error) (any, error) {
					finishCalls++
					finishSubject, finishResult, finishErr = s, r, e
					return "replaced", e
				},
			}, func(context.Context, *Op) (any, error) {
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
			if finishSubject != (Actor{}) {
				t.Fatalf("Finish got a subject for a refused identity, want none")
			}
			if finishResult != nil {
				t.Fatalf("Finish got a result, want nil")
			}
			if code := CodeOf(finishErr); code != CodeActorRefused {
				t.Fatalf("Finish got code %q, want %q", code, CodeActorRefused)
			}
			if subject != (Actor{}) {
				t.Fatalf("Run returned a subject for a refused identity, want none")
			}
			if result != "replaced" {
				t.Fatalf("Run did not return what Finish returned")
			}
			if code := CodeOf(err); code != CodeActorRefused {
				t.Fatalf("Run returned code %q, want %q", code, CodeActorRefused)
			}
		})
	}
}
