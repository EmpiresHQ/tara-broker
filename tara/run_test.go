package tara

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// runService is the name of the one service a Run test builds.
const runService = "test"

// runPrincipalName is the name of the person the tests act as; the id is
// testPrincipalID, a stand-in and never a real personal code.
const runPrincipalName = "Mari Maasikas"

// eventually fails the test unless cond becomes true within 2 s of real time.
// It waits for goroutines only and never moves a clock.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("%s after 2 s of real time", what)
}

// newRunTest builds a started core on a fresh store and fake portal.
func newRunTest(t *testing.T) (*Core, *fakeportal.Portal, *store.Store) {
	t.Helper()
	p := fakeportal.New(t)
	st := testStore(t)
	return newTestCore(t, st, p, newTestService(p)), p, st
}

// connectSession makes the service connected with a live fake-portal session
// for testPrincipalID, as a completed login does.
func connectSession(t *testing.T, c *Core, p *fakeportal.Portal) {
	t.Helper()
	now := p.Clock.Now()
	expires := now.Add(time.Hour)
	p.AddPerson(testPrincipalID, runPrincipalName)
	cookies := []store.Cookie{{
		Name:     "__Host-SESSION",
		Value:    p.NewSession(testPrincipalID),
		Domain:   "portal.test",
		HostOnly: true,
		Path:     "/",
		Secure:   true,
		HTTPOnly: true,
		Expires:  expires.Unix(),
	}}
	principal := Actor{ID: testPrincipalID, Name: runPrincipalName, Kind: "person", Relation: "SELF"}
	err := c.adoptSession(runService, principal, store.Session{
		Service:     runService,
		UserAgent:   DefaultUserAgent,
		Cookies:     cookies,
		ExpiresAt:   expires.Unix(),
		RefreshedAt: now.Unix(),
		CreatedAt:   now.Unix(),
	})
	if err != nil {
		t.Fatalf("adopting a session returned an error: %v", err)
	}
	if got := stateOf(testSvc(t, c)); got != StateConnected {
		t.Fatalf("the service is in state %q after adopting a session, want %q", got, StateConnected)
	}
}

// queueState reports how many jobs wait and whether one is running.
func queueState(s *svc) (waiting int, busy bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pending), s.running != nil
}

// nopFn is an operation that returns a fixed answer without a portal.
func nopFn(context.Context, *Op) (any, error) { return "ok", nil }

// rejectRecorder records every call of a Reject hook.
type rejectRecorder struct {
	mu    sync.Mutex
	calls []error
}

func (r *rejectRecorder) hook(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, err)
}

func (r *rejectRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

// expect asserts that Run returned exactly want, that Reject was called
// exactly once, and that Reject was given that same error.
func (r *rejectRecorder) expect(t *testing.T, returned error, want string) {
	t.Helper()
	if returned == nil {
		t.Fatalf("Run returned no error, want %q", want)
	}
	if got := returned.Error(); got != want {
		t.Fatalf("Run returned %q, want %q", got, want)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.calls) != 1 {
		t.Fatalf("Reject was called %d times, want 1", len(r.calls))
	}
	got := r.calls[0]
	if got == nil {
		t.Fatalf("Reject was called with no error, want %q", want)
	}
	if text := got.Error(); text != want {
		t.Fatalf("Reject got %q, want %q", text, want)
	}
	if code := CodeOf(got); code != CodeOf(returned) {
		t.Fatalf("Reject got code %q, want %q", code, CodeOf(returned))
	}
}

// blockWorker starts one operation that holds the worker until the returned
// release function is called. It waits until that operation runs.
func blockWorker(t *testing.T, c *Core) func() {
	t.Helper()
	s := testSvc(t, c)
	started := make(chan struct{})
	releaseCh := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, _, err := c.Run(context.Background(), runService, "", RunHooks{},
			func(context.Context, *Op) (any, error) {
				close(started)
				<-releaseCh
				return nil, nil
			})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatalf("the blocking operation did not start within 2 s")
	}
	eventually(t, "the blocking operation was not the running one", func() bool {
		_, busy := queueState(s)
		return busy
	})
	var once sync.Once
	release := func() {
		once.Do(func() {
			close(releaseCh)
			<-done
		})
	}
	t.Cleanup(release)
	return release
}

func TestSetExpiry(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		lifetime time.Duration
		wantNext time.Duration
	}{
		{"a normal lifetime", time.Hour, time.Hour - RefreshMargin},
		{"exactly the margin", RefreshMargin, RetryMin},
		{"shorter than the margin", 2 * time.Minute, RetryMin},
		{"shorter than the first retry", 30 * time.Second, RetryMin},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := &session{}
			exp := now.Add(tc.lifetime)
			sess.setExpiry(exp, now)
			if !sess.expiresAt.Equal(exp) {
				t.Fatalf("the recorded expiry is %v, want %v", sess.expiresAt, exp)
			}
			if want := now.Add(tc.wantNext); !sess.nextRefreshAt.Equal(want) {
				t.Fatalf("the next refresh is in %v, want %v", sess.nextRefreshAt.Sub(now), tc.wantNext)
			}
		})
	}
}

func TestAdoptSession(t *testing.T) {
	c, p, st := newRunTest(t)
	now := p.Clock.Now()
	connectSession(t, c, p)

	stored, err := st.LoadSession(runService)
	if err != nil {
		t.Fatalf("the adopted session is not in the store: %v", err)
	}
	if stored.UserAgent != DefaultUserAgent {
		t.Fatalf("the stored user agent is not the default one")
	}
	if len(stored.Cookies) != 1 || stored.Cookies[0].Name != "__Host-SESSION" {
		t.Fatalf("the stored session holds %d cookies, want the one it was given", len(stored.Cookies))
	}
	if want := now.Add(time.Hour).Unix(); stored.ExpiresAt != want {
		t.Fatalf("the stored expiry is %d, want %d", stored.ExpiresAt, want)
	}
	principal, err := st.LoadPrincipal(runService)
	if err != nil {
		t.Fatalf("the adopted principal is not in the store: %v", err)
	}
	if principal.Name != runPrincipalName {
		t.Fatalf("the stored principal's name is %q, want %q", principal.Name, runPrincipalName)
	}

	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if status.State != StateConnected {
		t.Fatalf("the adopted service is in state %q, want %q", status.State, StateConnected)
	}
	if status.Reason != "" {
		t.Fatalf("the adopted service has reason %q, want none", status.Reason)
	}
	if status.Principal == nil {
		t.Fatalf("the adopted service has no principal")
	}
	if !status.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("the status expiry is %v, want %v", status.ExpiresAt, now.Add(time.Hour))
	}

	s := testSvc(t, c)
	s.mu.Lock()
	gen, sess := s.gen, s.sess
	s.mu.Unlock()
	if gen != 1 {
		t.Fatalf("the generation after the first session is %d, want 1", gen)
	}
	if sess == nil {
		t.Fatalf("the adopted service has no session")
	}
	if sess.gen != gen {
		t.Fatalf("the session generation is %d, want %d", sess.gen, gen)
	}
	if want := now.Add(time.Hour - RefreshMargin); !sess.nextRefreshAt.Equal(want) {
		t.Fatalf("the next refresh is at %v, want %v", sess.nextRefreshAt, want)
	}
}

func TestAdoptSessionUnknownService(t *testing.T) {
	c, _, _ := newRunTest(t)
	err := c.adoptSession("nope", Actor{ID: testPrincipalID, Name: runPrincipalName}, store.Session{})
	if err == nil || err.Error() != "bad_request: unknown service" {
		t.Fatalf("adopting a session for an unknown service returned %v, want %q", err, "bad_request: unknown service")
	}
	if got := stateOf(testSvc(t, c)); got != StateDisabled {
		t.Fatalf("a rejected adoption left the service in state %q, want %q", got, StateDisabled)
	}
}

func TestRunSerialises(t *testing.T) {
	c, p, _ := newRunTest(t)
	connectSession(t, c, p)

	const calls = 5
	var active, overlaps, ran atomic.Int64
	errs := make([]error, calls)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, errs[i] = c.Run(context.Background(), runService, "", RunHooks{},
				func(context.Context, *Op) (any, error) {
					if active.Add(1) != 1 {
						overlaps.Add(1)
					}
					time.Sleep(2 * time.Millisecond)
					active.Add(-1)
					ran.Add(1)
					return "done", nil
				})
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("operation %d returned %v, want no error", i, err)
		}
	}
	if got := ran.Load(); got != calls {
		t.Fatalf("%d operations ran, want %d", got, calls)
	}
	if got := overlaps.Load(); got != 0 {
		t.Fatalf("%d operations overlapped, want none", got)
	}
}

func TestRunOpCarriesIdentity(t *testing.T) {
	c, p, _ := newRunTest(t)
	connectSession(t, c, p)
	now := p.Clock.Now()

	var opSubject, opPrincipal Actor
	var opNow time.Time
	_, subject, err := c.Run(context.Background(), runService, "", RunHooks{},
		func(_ context.Context, op *Op) (any, error) {
			opSubject, opPrincipal, opNow = op.Subject, op.Principal, op.Now
			return "ok", nil
		})
	if err != nil {
		t.Fatalf("Run returned an error: %v", err)
	}
	if opSubject.ID != testPrincipalID || opSubject.Name != runPrincipalName {
		t.Fatalf("the operation's subject is not the principal")
	}
	if opPrincipal.ID != testPrincipalID {
		t.Fatalf("the operation's principal is not the logged-in one")
	}
	if subject.ID != testPrincipalID {
		t.Fatalf("Run returned a subject that is not the principal")
	}
	if !opNow.Equal(now) {
		t.Fatalf("the operation's time is %v, want the clock's %v", opNow, now)
	}
}

func TestRunQueueFull(t *testing.T) {
	c, p, _ := newRunTest(t)
	connectSession(t, c, p)
	s := testSvc(t, c)
	release := blockWorker(t, c)

	errs := make([]error, QueueSize)
	var wg sync.WaitGroup
	for i := 0; i < QueueSize; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, errs[i] = c.Run(context.Background(), runService, "", RunHooks{}, nopFn)
		}(i)
		eventually(t, "the queue did not grow", func() bool {
			waiting, _ := queueState(s)
			return waiting == i+1
		})
	}

	rec := &rejectRecorder{}
	_, _, err := c.Run(context.Background(), runService, "", RunHooks{Reject: rec.hook}, nopFn)
	rec.expect(t, err, "queue_full: too many operations are waiting")

	release()
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("queued operation %d returned %v, want no error", i, err)
		}
	}
}

func TestRunCallerGivesUpWhileQueued(t *testing.T) {
	c, p, _ := newRunTest(t)
	connectSession(t, c, p)
	s := testSvc(t, c)
	release := blockWorker(t, c)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := &rejectRecorder{}
	var ran atomic.Bool
	errc := make(chan error, 1)
	go func() {
		_, _, err := c.Run(ctx, runService, "", RunHooks{Reject: rec.hook},
			func(context.Context, *Op) (any, error) {
				ran.Store(true)
				return nil, nil
			})
		errc <- err
	}()
	eventually(t, "the second operation was not queued", func() bool {
		waiting, _ := queueState(s)
		return waiting == 1
	})

	cancel()
	rec.expect(t, <-errc, "timeout: caller gave up")
	if ran.Load() {
		t.Fatalf("an operation that gave up while it was queued ran anyway")
	}
	eventually(t, "the queue was not emptied", func() bool {
		waiting, _ := queueState(s)
		return waiting == 0
	})
	release()
}

func TestRunCallerGivesUpWhileRunning(t *testing.T) {
	c, p, _ := newRunTest(t)
	connectSession(t, c, p)

	started := make(chan struct{})
	releaseCh := make(chan struct{})
	finished := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() {
		_, _, err := c.Run(ctx, runService, "", RunHooks{},
			func(context.Context, *Op) (any, error) {
				close(started)
				<-releaseCh
				close(finished)
				return "late", nil
			})
		errc <- err
	}()
	<-started

	cancel()
	err := <-errc
	if err == nil || err.Error() != "timeout: caller gave up" {
		t.Fatalf("a caller that gave up while its operation ran got %v, want %q", err, "timeout: caller gave up")
	}
	select {
	case <-finished:
		t.Fatalf("the operation finished before its caller gave up")
	default:
	}
	close(releaseCh)
	<-finished
}

func TestRunNotConnected(t *testing.T) {
	cases := []struct {
		name   string
		enable bool
	}{
		{"disabled", false},
		{"enabled but never logged in", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _, _ := newRunTest(t)
			if tc.enable {
				if err := c.Enable(runService, "admin"); err != nil {
					t.Fatalf("Enable returned an error: %v", err)
				}
			}
			rec := &rejectRecorder{}
			var ran atomic.Bool
			result, subject, err := c.Run(context.Background(), runService, "", RunHooks{Reject: rec.hook},
				func(context.Context, *Op) (any, error) {
					ran.Store(true)
					return "ok", nil
				})
			rec.expect(t, err, "not_connected: log in through the dashboard")
			if ran.Load() {
				t.Fatalf("an operation ran on a service that is not connected")
			}
			if result != nil {
				t.Fatalf("a rejected operation returned a result")
			}
			if subject != (Actor{}) {
				t.Fatalf("a rejected operation returned a subject")
			}
		})
	}
}

func TestRunRecoveringMessage(t *testing.T) {
	c, _, _ := newRunTest(t)
	s := testSvc(t, c)
	s.mu.Lock()
	s.state = StateRecovering
	s.mu.Unlock()

	rec := &rejectRecorder{}
	_, _, err := c.Run(context.Background(), runService, "", RunHooks{Reject: rec.hook}, nopFn)
	rec.expect(t, err, "not_connected: recovering")
}

func TestRunStorageFailed(t *testing.T) {
	c, p, st := newRunTest(t)
	connectSession(t, c, p)
	if err := st.Close(); err != nil {
		t.Fatalf("closing the store: %v", err)
	}

	rec := &rejectRecorder{}
	var ran atomic.Bool
	_, _, err := c.Run(context.Background(), runService, "", RunHooks{Reject: rec.hook},
		func(context.Context, *Op) (any, error) {
			ran.Store(true)
			return nil, nil
		})
	rec.expect(t, err, "storage_failed: store is not available")
	if ran.Load() {
		t.Fatalf("an operation ran while the store was unusable")
	}
}

func TestRunStaleGeneration(t *testing.T) {
	c, p, _ := newRunTest(t)
	connectSession(t, c, p)
	s := testSvc(t, c)
	release := blockWorker(t, c)

	rec := &rejectRecorder{}
	var ran atomic.Bool
	errc := make(chan error, 1)
	go func() {
		_, _, err := c.Run(context.Background(), runService, "", RunHooks{Reject: rec.hook},
			func(context.Context, *Op) (any, error) {
				ran.Store(true)
				return "ok", nil
			})
		errc <- err
	}()
	eventually(t, "the second operation was not queued", func() bool {
		waiting, _ := queueState(s)
		return waiting == 1
	})

	if err := c.Disable(runService, "admin"); err != nil {
		t.Fatalf("Disable returned an error: %v", err)
	}
	rec.expect(t, <-errc, "not_connected: service disabled")
	if ran.Load() {
		t.Fatalf("an operation whose session was replaced ran anyway")
	}
	release()
}

func TestRunUnknownService(t *testing.T) {
	c, _, _ := newRunTest(t)
	rec := &rejectRecorder{}
	result, subject, err := c.Run(context.Background(), "nope", "", RunHooks{Reject: rec.hook}, nopFn)
	rec.expect(t, err, "bad_request: unknown service")
	if result != nil || subject != (Actor{}) {
		t.Fatalf("an operation of an unknown service returned a result or a subject")
	}
}

func TestRunRejectsMissingArguments(t *testing.T) {
	c, _, _ := newRunTest(t)

	var nilCtx context.Context
	rec := &rejectRecorder{}
	_, _, err := c.Run(nilCtx, runService, "", RunHooks{Reject: rec.hook}, nopFn)
	rec.expect(t, err, "bad_request: context is nil")

	rec = &rejectRecorder{}
	_, _, err = c.Run(context.Background(), runService, "", RunHooks{Reject: rec.hook}, nil)
	rec.expect(t, err, "bad_request: operation is nil")
}

func TestRejectCalledExactlyOnce(t *testing.T) {
	t.Run("not connected", func(t *testing.T) {
		c, _, _ := newRunTest(t)
		rec := &rejectRecorder{}
		_, _, err := c.Run(context.Background(), runService, "", RunHooks{Reject: rec.hook}, nopFn)
		rec.expect(t, err, "not_connected: log in through the dashboard")
	})

	t.Run("queue full", func(t *testing.T) {
		c, p, _ := newRunTest(t)
		connectSession(t, c, p)
		s := testSvc(t, c)
		release := blockWorker(t, c)

		var wg sync.WaitGroup
		for i := 0; i < QueueSize; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				c.Run(context.Background(), runService, "", RunHooks{}, nopFn)
			}()
			eventually(t, "the queue did not grow", func() bool {
				waiting, _ := queueState(s)
				return waiting == i+1
			})
		}

		rec := &rejectRecorder{}
		_, _, err := c.Run(context.Background(), runService, "", RunHooks{Reject: rec.hook}, nopFn)
		rec.expect(t, err, "queue_full: too many operations are waiting")

		release()
		wg.Wait()
	})

	t.Run("gave up while queued", func(t *testing.T) {
		c, p, _ := newRunTest(t)
		connectSession(t, c, p)
		s := testSvc(t, c)
		release := blockWorker(t, c)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rec := &rejectRecorder{}
		errc := make(chan error, 1)
		go func() {
			_, _, err := c.Run(ctx, runService, "", RunHooks{Reject: rec.hook}, nopFn)
			errc <- err
		}()
		eventually(t, "the operation was not queued", func() bool {
			waiting, _ := queueState(s)
			return waiting == 1
		})
		cancel()
		rec.expect(t, <-errc, "timeout: caller gave up")
		release()
	})

	t.Run("disabled while queued", func(t *testing.T) {
		c, p, _ := newRunTest(t)
		connectSession(t, c, p)
		s := testSvc(t, c)
		release := blockWorker(t, c)

		rec := &rejectRecorder{}
		errc := make(chan error, 1)
		go func() {
			_, _, err := c.Run(context.Background(), runService, "", RunHooks{Reject: rec.hook}, nopFn)
			errc <- err
		}()
		eventually(t, "the operation was not queued", func() bool {
			waiting, _ := queueState(s)
			return waiting == 1
		})
		if err := c.Disable(runService, "admin"); err != nil {
			t.Fatalf("Disable returned an error: %v", err)
		}
		rec.expect(t, <-errc, "not_connected: service disabled")
		release()
	})

	t.Run("shut down while queued", func(t *testing.T) {
		c, p, _ := newRunTest(t)
		connectSession(t, c, p)
		s := testSvc(t, c)
		release := blockWorker(t, c)

		rec := &rejectRecorder{}
		errc := make(chan error, 1)
		go func() {
			_, _, err := c.Run(context.Background(), runService, "", RunHooks{Reject: rec.hook}, nopFn)
			errc <- err
		}()
		eventually(t, "the operation was not queued", func() bool {
			waiting, _ := queueState(s)
			return waiting == 1
		})
		c.cancelWork()
		release()
		rec.expect(t, <-errc, "not_connected: shutting down")
	})
}

func TestNoRejectWhenAbandonedWhileRunning(t *testing.T) {
	c, p, _ := newRunTest(t)
	connectSession(t, c, p)

	started := make(chan struct{})
	releaseCh := make(chan struct{})
	finished := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := &rejectRecorder{}
	errc := make(chan error, 1)
	go func() {
		_, _, err := c.Run(ctx, runService, "", RunHooks{Reject: rec.hook},
			func(context.Context, *Op) (any, error) {
				close(started)
				<-releaseCh
				close(finished)
				return "done", nil
			})
		errc <- err
	}()
	<-started

	cancel()
	if err := <-errc; err == nil || err.Error() != "timeout: caller gave up" {
		t.Fatalf("a caller that gave up while its operation ran got %v, want %q", err, "timeout: caller gave up")
	}
	close(releaseCh)
	<-finished

	// The worker is usable again after an abandoned operation. This Run is
	// answered only after the worker has finished the abandoned job, so by now
	// a Reject for that job would have been recorded.
	if _, _, err := c.Run(context.Background(), runService, "", RunHooks{}, nopFn); err != nil {
		t.Fatalf("the next operation returned an error: %v", err)
	}
	if got := rec.count(); got != 0 {
		t.Fatalf("Reject was called %d times for an operation the worker already had, want 0", got)
	}
}

func TestWorkerExitsOnWorkCtx(t *testing.T) {
	c, p, _ := newRunTest(t)
	connectSession(t, c, p)
	s := testSvc(t, c)
	release := blockWorker(t, c)

	rec := &rejectRecorder{}
	errc := make(chan error, 1)
	go func() {
		_, _, err := c.Run(context.Background(), runService, "", RunHooks{Reject: rec.hook}, nopFn)
		errc <- err
	}()
	eventually(t, "the operation was not queued", func() bool {
		waiting, _ := queueState(s)
		return waiting == 1
	})

	c.cancelWork()
	release()
	rec.expect(t, <-errc, "not_connected: shutting down")

	done := make(chan struct{})
	go func() {
		c.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("the worker did not return after its context ended")
	}
}

func TestFnRunsWithoutMutex(t *testing.T) {
	c, p, _ := newRunTest(t)
	connectSession(t, c, p)
	s := testSvc(t, c)

	var unheld atomic.Bool
	_, _, err := c.Run(context.Background(), runService, "", RunHooks{},
		func(context.Context, *Op) (any, error) {
			if s.mu.TryLock() {
				s.mu.Unlock()
				unheld.Store(true)
			}
			return "ok", nil
		})
	if err != nil {
		t.Fatalf("Run returned an error: %v", err)
	}
	if !unheld.Load() {
		t.Fatalf("the operation ran while the state mutex was held")
	}
}
