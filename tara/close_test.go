package tara

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// closeMessage is what a shutdown answers: the whole text, so that a change of
// wording is a failing test and not a surprise for an agent.
const closeMessage = "not_connected: shutting down"

// waitClosed fails the test unless ch is closed within the real-time wait limit.
func waitClosed(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("%s within the real-time wait limit", what)
	}
}

// unblock returns a function that closes ch once, and makes a failing test
// close it as well: an operation blocked in the worker must never keep Close,
// and with it the cleanup of the test, waiting for ever.
func unblock(t *testing.T, ch chan struct{}) func() {
	t.Helper()
	var once sync.Once
	release := func() { once.Do(func() { close(ch) }) }
	t.Cleanup(release)
	return release
}

func TestCloseFailsQueued(t *testing.T) {
	f := newExecTest(t)
	s := f.s

	started := make(chan struct{})
	finished := make(chan struct{})
	releaseCh := make(chan struct{})
	release := unblock(t, releaseCh)
	errc := make(chan error, 1)
	go func() {
		_, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
			func(context.Context, *Op) (any, error) {
				close(started)
				<-releaseCh
				close(finished)
				return "ok", nil
			})
		errc <- err
	}()
	waitClosed(t, "the running operation did not start", started)

	rec := &rejectRecorder{}
	queued := make(chan error, 1)
	go func() {
		_, _, err := f.c.Run(context.Background(), runService, "", RunHooks{Reject: rec.hook}, nopFn)
		queued <- err
	}()
	eventually(t, "the second operation was not queued", func() bool {
		waiting, _ := queueState(s)
		return waiting == 1
	})

	// What a login attempt and a Rediscover caller look like from the state
	// mutex. Neither has a real caller in this task yet, so Close's duty to
	// cancel the one and answer the other is checked on the fields themselves.
	loginCancelled := make(chan struct{})
	waiter := make(chan error, 1)
	s.mu.Lock()
	s.state = StateLoggingIn
	s.login = &loginAttempt{id: "test-attempt", gen: s.gen, cancel: func() { close(loginCancelled) }}
	s.discoverWaiters = []chan error{waiter}
	s.mu.Unlock()

	closed := make(chan struct{})
	go func() {
		f.c.Close()
		close(closed)
	}()

	select {
	case err := <-queued:
		rec.expect(t, err, closeMessage)
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("Close did not fail the queued operation within the real-time wait limit")
	}

	select {
	case err := <-waiter:
		if err == nil || err.Error() != closeMessage {
			t.Fatalf("a caller waiting for a discovery got %v, want %q", err, closeMessage)
		}
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("Close left a caller of Rediscover without an answer")
	}
	waitClosed(t, "Close did not cancel the login attempt", loginCancelled)

	s.mu.Lock()
	stateAfter, login, waiters := s.state, s.login, len(s.discoverWaiters)
	pendingAfter := len(s.pending)
	s.mu.Unlock()
	if stateAfter != StateNotConnected {
		t.Fatalf("a service shut down during a login is in state %q, want %q", stateAfter, StateNotConnected)
	}
	if login != nil {
		t.Fatalf("Close left the login attempt in place")
	}
	if waiters != 0 {
		t.Fatalf("Close left %d callers of Rediscover waiting, want none", waiters)
	}
	if pendingAfter != 0 {
		t.Fatalf("Close left %d queued operations behind, want none", pendingAfter)
	}

	// The running operation is not cut: Close fails what waits and waits for
	// what runs.
	select {
	case <-finished:
		t.Fatalf("Close cut the running operation instead of waiting for it")
	default:
	}
	select {
	case <-closed:
		t.Fatalf("Close returned while an operation was still running")
	default:
	}

	release()
	<-finished
	waitClosed(t, "Close did not return after the running operation finished", closed)
	if err := <-errc; err != nil {
		t.Fatalf("the operation Close waited for returned an error, want none")
	}
}

func TestCloseWaitsForRunning(t *testing.T) {
	f := newExecTest(t)
	// Finish is part of the operation: Close must wait for it too.
	finishStarted := make(chan struct{})
	finishReleaseCh := make(chan struct{})
	finishRelease := unblock(t, finishReleaseCh)
	trace := &hookTrace{replace: func(subject Actor, result any, err error) (any, error) {
		close(finishStarted)
		<-finishReleaseCh
		return result, err
	}}

	started := make(chan struct{})
	releaseCh := make(chan struct{})
	release := unblock(t, releaseCh)
	contextLive := make(chan bool, 1)
	errc := make(chan error, 1)
	go func() {
		_, _, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
			func(opCtx context.Context, _ *Op) (any, error) {
				close(started)
				<-releaseCh
				contextLive <- opCtx.Err() == nil
				return "done", nil
			})
		errc <- err
	}()
	waitClosed(t, "the operation did not start", started)

	closed := make(chan struct{})
	go func() {
		f.c.Close()
		close(closed)
	}()
	eventually(t, "Close did not begin", func() bool {
		s := f.s
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.closing
	})
	select {
	case <-closed:
		t.Fatalf("Close returned while an operation was still running")
	default:
	}

	release()
	waitClosed(t, "Finish did not start after the handler returned", finishStarted)

	// The handler is over but Finish is still running, so the operation is not:
	// Close may not have returned yet.
	select {
	case <-closed:
		t.Fatalf("Close returned while Finish was still running")
	case <-time.After(50 * time.Millisecond):
	}

	finishRelease()
	waitClosed(t, "Close did not return after Finish ran", closed)

	if live := <-contextLive; !live {
		t.Fatalf("Close ended the context of an operation it was waiting for")
	}
	if err := <-errc; err != nil {
		t.Fatalf("the operation Close waited for returned an error, want none")
	}
	if got := trace.finishes(); got != 1 {
		t.Fatalf("Finish ran %d times before Close returned, want once", got)
	}
	who, value, finishErr := trace.answered()
	if who != wantPrincipal {
		t.Fatalf("Finish got a subject that is not the principal")
	}
	if value != "done" || finishErr != nil {
		t.Fatalf("Finish did not get the handler's value with no error")
	}
	if got := len(trace.rejects()); got != 0 {
		t.Fatalf("Reject ran %d times for an operation that was running, want never", got)
	}
}

func TestCloseCancelsAfterGrace(t *testing.T) {
	f := newExecTest(t)
	// A failing assertion leaves the operation blocked on its context, so the
	// cleanup has to end that context before it calls Close again.
	t.Cleanup(f.c.cancelWork)
	f.c.shutdownGrace = 100 * time.Millisecond

	running := make(chan struct{})
	started := make(chan time.Time, 1)
	cut := make(chan time.Duration, 1)
	errc := make(chan error, 1)
	go func() {
		_, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
			func(opCtx context.Context, _ *Op) (any, error) {
				close(running)
				<-opCtx.Done()
				cut <- time.Since(<-started)
				return nil, Errf(CodeTimeout, "operation was cut")
			})
		errc <- err
	}()
	waitClosed(t, "the operation did not start", running)

	closed := make(chan struct{})
	// A time.Time from time.Now keeps its monotonic reading, so the elapsed time
	// below cannot be moved by a change of the wall clock.
	started <- time.Now()
	go func() {
		f.c.Close()
		close(closed)
	}()

	select {
	case waited := <-cut:
		if waited < f.c.shutdownGrace {
			t.Fatalf("Close cancelled the running operation after %v, want the whole grace of %v to run out first",
				waited, f.c.shutdownGrace)
		}
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("Close did not cancel the running operation within the real-time wait limit")
	}
	waitClosed(t, "Close did not return after cutting the operation", closed)
	if err := <-errc; CodeOf(err) != CodeTimeout {
		t.Fatalf("an operation cut by the shutdown grace gave code %q, want %q", CodeOf(err), CodeTimeout)
	}
}

func TestRunAfterClose(t *testing.T) {
	f := newExecTest(t)
	f.c.Close()

	rec := &rejectRecorder{}
	var ran atomic.Bool
	result, subject, err := f.c.Run(context.Background(), runService, "", RunHooks{Reject: rec.hook},
		func(context.Context, *Op) (any, error) {
			ran.Store(true)
			return "ok", nil
		})
	rec.expect(t, err, closeMessage)
	if ran.Load() {
		t.Fatalf("an operation ran after Close")
	}
	if result != nil {
		t.Fatalf("an operation after Close returned a result")
	}
	if subject != (Actor{}) {
		t.Fatalf("an operation after Close returned a subject")
	}
}

func TestCloseTwice(t *testing.T) {
	f := newExecTest(t)
	f.c.Close()

	done := make(chan struct{})
	go func() {
		f.c.Close()
		close(done)
	}()
	waitClosed(t, "a second Close did not return", done)

	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a second Close left the service in state %q, want the first call's %q", got, StateConnected)
	}
	s := f.s
	s.mu.Lock()
	closing, login, waiters := s.closing, s.login, len(s.discoverWaiters)
	s.mu.Unlock()
	if !closing {
		t.Fatalf("the service does not know it was closed")
	}
	if login != nil || waiters != 0 {
		t.Fatalf("a second Close left a login attempt or a discovery caller behind")
	}

	rec := &rejectRecorder{}
	_, _, err := f.c.Run(context.Background(), runService, "", RunHooks{Reject: rec.hook}, nopFn)
	rec.expect(t, err, closeMessage)
}
