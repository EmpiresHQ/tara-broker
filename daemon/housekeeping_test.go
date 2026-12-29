package daemon

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// trimCall is one AuditTrim the housekeeping pass asked for, with the clock
// time the call was made at.
type trimCall struct {
	at        time.Time
	olderThan int64
	maxRows   int
}

// fakeStore is the store the housekeeping pass is driven against: it records
// what was asked of it, and the test sets its health and its liveness. It is a
// fake because the real store has no way, outside the store's own package, to
// be made unhealthy without being made dead.
type fakeStore struct {
	mu        sync.Mutex
	now       func() time.Time    // the clock, to record when a trim was asked for
	advance   func(time.Duration) // the clock, for a ping that takes time
	pingTakes time.Duration       // clock time the ping spends inside the store
	trims     []trimCall
	nextSizes []int64 // what the next trims delete; the last one repeats
	pings     int
	checks    int
	dead      bool
	healthy   bool

	// holdFirstTrim, when not nil, holds the first trim until the test closes
	// it; firstTrimBegun is closed when that call has begun. Only the first
	// call blocks, so a pass that starts another batch after it was told to stop
	// is seen as an extra call rather than as a hung test.
	holdFirstTrim  chan struct{}
	firstTrimBegun chan struct{}
}

func (f *fakeStore) AuditTrim(olderThan int64, maxRows int) (int64, error) {
	f.mu.Lock()
	call := trimCall{olderThan: olderThan, maxRows: maxRows}
	if f.now != nil {
		call.at = f.now()
	}
	f.trims = append(f.trims, call)
	var deleted int64
	if len(f.nextSizes) > 0 {
		deleted = f.nextSizes[0]
		if len(f.nextSizes) > 1 {
			f.nextSizes = f.nextSizes[1:]
		}
	}
	hold, begun := f.holdFirstTrim, f.firstTrimBegun
	f.holdFirstTrim = nil
	f.mu.Unlock()

	// The lock is not held while the call is held: the test reads the recorded
	// calls and moves the clock while the first batch is still inside the store.
	if hold != nil {
		if begun != nil {
			close(begun)
		}
		<-hold
	}
	return deleted, nil
}

func (f *fakeStore) Dead() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks++
	return f.dead
}

func (f *fakeStore) Healthy() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.healthy
}

func (f *fakeStore) Ping() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pings++
	f.healthy = true
	if f.advance != nil && f.pingTakes > 0 {
		f.advance(f.pingTakes)
	}
	return nil
}

func (f *fakeStore) trimCalls() []trimCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]trimCall(nil), f.trims...)
}

func (f *fakeStore) pingCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pings
}

func (f *fakeStore) checkCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checks
}

func (f *fakeStore) isHealthy() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.healthy
}

// trimStart is the time every housekeeping test starts its fake clock at.
func trimStart() time.Time {
	return time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
}

// waitParked waits until the housekeeping pass has registered its next timer.
// The fake clock only moves where the test moves it, so after this returns the
// test knows the deadline it advances to is the one the pass is waiting on.
func waitParked(t *testing.T, hk *housekeeping) {
	t.Helper()
	select {
	case <-hk.parked:
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("the housekeeping pass did not register its next timer within the real-time wait limit")
	}
}

// TestTrimRuns: the first check is at five seconds and the first trim at ten
// minutes, both exactly. A trim repeats while a call deleted a full batch of
// 500, all of it in one pass at one time, and the next trim is a trim interval
// after the first, not five seconds after it.
func TestTrimRuns(t *testing.T) {
	start := trimStart()
	clock := fakeportal.NewFakeClock(start)
	st := &fakeStore{now: clock.Now, healthy: true, nextSizes: []int64{500, 500, 120}}
	hk := startHousekeeping(st, clock)
	defer hk.stop()
	waitParked(t, hk)

	// Nothing is checked at four seconds, one check at five.
	clock.Advance(4 * time.Second)
	fakeportal.Never(t, func() bool { return st.checkCount() != 0 })
	clock.Advance(time.Second)
	fakeportal.Eventually(t, func() bool { return st.checkCount() == 1 })
	waitParked(t, hk)

	// Ten minutes are up: one pass, three calls, because the first two deleted a
	// full batch and the third one did not.
	clock.Advance(10*time.Minute - 5*time.Second)
	fakeportal.Eventually(t, func() bool { return len(st.trimCalls()) == 3 })
	fakeportal.Never(t, func() bool { return len(st.trimCalls()) != 3 })
	waitParked(t, hk)

	calls := st.trimCalls()
	for i, call := range calls {
		if want := start.Add(10 * time.Minute); !call.at.Equal(want) {
			t.Errorf("trim %d ran at %v, want %v (ten minutes after the start)", i, call.at, want)
		}
		if want := call.at.Add(-90 * 24 * time.Hour).Unix(); call.olderThan != want {
			t.Errorf("trim %d deletes rows older than %d, want %d (90 days before its pass)", i, call.olderThan, want)
		}
		if call.maxRows != 200000 {
			t.Errorf("trim %d keeps %d rows, want 200000", i, call.maxRows)
		}
		if !call.at.Equal(calls[0].at) {
			t.Errorf("trim %d ran at a different time than the first trim of its pass", i)
		}
	}

	// Nothing is trimmed a second early: the next trim is due ten minutes after
	// the first, at twenty minutes.
	checks := st.checkCount()
	clock.Advance(10*time.Minute - time.Second)
	fakeportal.Eventually(t, func() bool { return st.checkCount() > checks })
	fakeportal.Never(t, func() bool { return len(st.trimCalls()) != 3 })
	waitParked(t, hk)

	clock.Advance(time.Second)
	fakeportal.Eventually(t, func() bool { return len(st.trimCalls()) == 4 })
	fakeportal.Never(t, func() bool { return len(st.trimCalls()) != 4 })
	waitParked(t, hk)

	next := st.trimCalls()[3]
	if want := start.Add(20 * time.Minute); !next.at.Equal(want) {
		t.Errorf("the second trim ran at %v, want %v", next.at, want)
	}
	if want := next.at.Add(-90 * 24 * time.Hour).Unix(); next.olderThan != want {
		t.Errorf("the second trim deletes rows older than %d, want %d", next.olderThan, want)
	}
	if next.maxRows != 200000 {
		t.Errorf("the second trim keeps %d rows, want 200000", next.maxRows)
	}
}

// TestPingLeavesFailedState: the check is due at five seconds, a ping's own
// write leaves the failed state, and a ping that takes four seconds of clock
// time does not push the next check out: it is due five seconds after the first
// one. A healthy store is not pinged again.
func TestPingLeavesFailedState(t *testing.T) {
	start := trimStart()
	clock := fakeportal.NewFakeClock(start)
	st := &fakeStore{healthy: false, advance: clock.Advance, pingTakes: 4 * time.Second}
	hk := startHousekeeping(st, clock)
	defer hk.stop()
	waitParked(t, hk)

	// The first check is at five seconds; a ping at once is premature.
	clock.Advance(4 * time.Second)
	fakeportal.Never(t, func() bool { return st.checkCount() != 0 || st.pingCount() != 0 })
	clock.Advance(time.Second)
	fakeportal.Eventually(t, func() bool { return st.pingCount() == 1 })
	if !st.isHealthy() {
		t.Errorf("the store is still unhealthy after its ping, want the ping to have left the failed state")
	}
	waitParked(t, hk)

	// The ping took four seconds of clock time, so it ended at nine. The next
	// check is at ten, one second later, not five seconds after the ping ended.
	clock.Advance(time.Second)
	fakeportal.Eventually(t, func() bool { return st.checkCount() == 2 })
	waitParked(t, hk)

	// Two more checks at fifteen and twenty seconds, and neither pings a store
	// that is healthy again.
	clock.Advance(5 * time.Second)
	fakeportal.Eventually(t, func() bool { return st.checkCount() == 3 })
	waitParked(t, hk)
	clock.Advance(5 * time.Second)
	fakeportal.Eventually(t, func() bool { return st.checkCount() == 4 })
	if got := st.pingCount(); got != 1 {
		t.Errorf("a healthy store was pinged %d times in total, want 1", got)
	}
}

// TestStopDuringTrim: a trim that has more full batches waiting checks for the
// stop before each one. A batch already inside the store finishes, but no new
// batch is started, so stop returns and the store is not touched again.
func TestStopDuringTrim(t *testing.T) {
	clock := fakeportal.NewFakeClock(trimStart())
	// The store is unhealthy, so a health check between batches would ping it:
	// the test counts those calls to show that a stopped pass makes neither.
	st := &fakeStore{now: clock.Now, healthy: false, nextSizes: []int64{500, 120}}
	hold := make(chan struct{})
	st.holdFirstTrim = hold
	st.firstTrimBegun = make(chan struct{})
	hk := startHousekeeping(st, clock)
	waitParked(t, hk)

	clock.Advance(10 * time.Minute)
	select {
	case <-st.firstTrimBegun:
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("the trim did not start within the real-time wait limit")
	}

	// Stop is asked for while the first batch is inside the store, and only then
	// is the batch let go: a pass that checks the stop between batches ends
	// after this one, a pass that does not starts another.
	hk.requestStop()
	close(hold)
	select {
	case <-hk.done:
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("the housekeeping pass did not stop after its held batch finished")
	}
	if n := len(st.trimCalls()); n != 1 {
		t.Errorf("the trim started %d batches after it was told to stop, want 1", n)
	}
	if n := st.checkCount(); n != 0 {
		t.Errorf("the pass checked the store %d times after it was told to stop, want 0", n)
	}
	if n := st.pingCount(); n != 0 {
		t.Errorf("the pass pinged the store %d times after it was told to stop, want 0", n)
	}
}

// TestStopsCleanly: after stop returns, the goroutine is gone and it never
// touches the store again, however far the clock moves.
func TestStopsCleanly(t *testing.T) {
	clock := fakeportal.NewFakeClock(trimStart())
	st := &fakeStore{healthy: true}
	hk := startHousekeeping(st, clock)
	waitParked(t, hk)

	// The first check has to have run before the stop, or the assertion below
	// would hold for a pass that never started at all.
	clock.Advance(4 * time.Second)
	fakeportal.Never(t, func() bool { return st.checkCount() != 0 })
	clock.Advance(time.Second)
	fakeportal.Eventually(t, func() bool { return st.checkCount() == 1 })
	waitParked(t, hk)

	hk.stop()
	checks := st.checkCount()
	trims := len(st.trimCalls())
	pings := st.pingCount()

	// Two trim intervals worth of clock: a goroutine that is still alive would
	// check at every five seconds of it and trim at the ten-minute mark.
	clock.Advance(11 * time.Minute)
	fakeportal.Never(t, func() bool {
		return st.checkCount() != checks || len(st.trimCalls()) != trims || st.pingCount() != pings
	})
}

// closeStoreConn closes the store's one connection to the database through the
// unexported field it is kept in. The store has no method that breaks its own
// connection, and this package may not add one to another package's type; the
// field name is the store's, and a store that renames it fails this test
// instead of panicking somewhere else.
func closeStoreConn(t *testing.T, st *store.Store) {
	t.Helper()
	field := reflect.ValueOf(st).Elem().FieldByName("conn")
	if !field.IsValid() || field.Kind() != reflect.Pointer {
		t.Fatalf("the store keeps no connection in a field named conn")
	}
	conn := *(**sql.Conn)(unsafe.Pointer(field.UnsafeAddr()))
	if conn == nil {
		t.Fatalf("the store's connection is nil")
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("closing the store's connection: %v", err)
	}
}

// TestDeadStoreStopsDaemon: a store whose connection is gone for good makes the
// daemon stop by itself and return the error the plan names. The clock is moved
// by the test, so this is the housekeeping pass reporting the death, not a
// cancelled context.
func TestDeadStoreStopsDaemon(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	stores := make(chan *store.Store, 1)
	h := startRun(t, testConfig(dir), testDepsWith(p, func(st *store.Store) { stores <- st }))
	h.waitReady(t)
	st := <-stores

	// Closing the pinned connection and then writing on it is how the store
	// itself learns that its connection is gone for good: the write fails with
	// sql.ErrConnDone, which the store records as dead.
	closeStoreConn(t, st)
	if err := st.Ping(); err == nil {
		t.Fatalf("a write on the closed connection returned nil, want an error")
	}
	if !st.Dead() {
		t.Fatalf("the store does not report itself dead after a write on its closed connection")
	}

	// The pass may start after this test moved the clock, so it is the moving
	// that has to reach the check, not a fixed wait.
	var runErr error
	p.Clock.AdvanceUntil(t, 5*time.Second, func() bool {
		select {
		case runErr = <-h.done:
			h.finished = true
			return true
		default:
			return false
		}
	})
	if runErr == nil {
		t.Fatalf("run returned nil after the store died, want an error")
	}
	if want := "database connection lost"; runErr.Error() != want {
		t.Errorf("run returned %q after the store died, want %q", runErr.Error(), want)
	}
}
