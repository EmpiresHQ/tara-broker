package daemon

import (
	"errors"
	"sync"
	"time"

	"github.com/EmpiresHQ/tara-broker/tara"
)

// housekeepingStore is the part of the store the background pass needs. It is
// an interface so that a test can count the calls and present a store whose
// health the test decides; the daemon passes the real *store.Store.
type housekeepingStore interface {
	AuditTrim(olderThan int64, maxRows int) (int64, error)
	Dead() bool
	Healthy() bool
	Ping() error
}

// errDatabaseLost is what run returns when the store's connection is gone for
// good. The daemon cannot recover from it: every operation would fail.
var errDatabaseLost = errors.New("database connection lost")

// housekeeping is the daemon's one background goroutine. It trims the audit
// every ten minutes and checks the store's health every five seconds, and it
// reports the store's death to run, which stops the daemon.
type housekeeping struct {
	store housekeepingStore
	clock tara.Clock

	// fatalc carries errDatabaseLost to run. It is buffered, so reporting never
	// blocks, and it is written at most once.
	fatalc chan error
	// stopc is closed to tell the goroutine to finish; done is closed when it
	// has. One sync.Once lets a caller stop it twice.
	stopc   chan struct{}
	done    chan struct{}
	stopOne sync.Once

	// parked has room for one signal. It is sent each time the goroutine has
	// registered its next timer and is about to wait on it, so that a test can
	// move the fake clock knowing the deadline it moves to is the one the pass
	// really keeps.
	parked chan struct{}
}

const (
	trimInterval  = 10 * time.Minute
	trimAge       = 90 * 24 * time.Hour
	trimRows      = 200000
	trimBatch     = 500
	checkInterval = 5 * time.Second
)

// startHousekeeping launches the daemon's background pass. Both arguments are
// non-nil: run has already refused a nil clock, and its store comes from
// store.Open.
func startHousekeeping(st housekeepingStore, clock tara.Clock) *housekeeping {
	h := &housekeeping{
		store:  st,
		clock:  clock,
		fatalc: make(chan error, 1),
		stopc:  make(chan struct{}),
		done:   make(chan struct{}),
		parked: make(chan struct{}, 1),
	}
	go h.loop()
	return h
}

// fatal is the channel that carries the error that stops the daemon.
func (h *housekeeping) fatal() <-chan error { return h.fatalc }

// stop tells the goroutine to finish and waits for it to be gone. It may be
// called more than once, and after it returns the goroutine never touches the
// store again.
func (h *housekeeping) stop() {
	h.requestStop()
	<-h.done
}

// requestStop tells the goroutine to finish without waiting for it. stop is
// requestStop and then waiting; a caller that has to signal something to the
// goroutine in between, such as a fake store whose batch is held, uses the two
// steps itself.
func (h *housekeeping) requestStop() {
	h.stopOne.Do(func() { close(h.stopc) })
}

// signalParked tells a waiting test that the next timer is registered.
func (h *housekeeping) signalParked() {
	select {
	case h.parked <- struct{}{}:
	default:
	}
}

// loop is the pass itself. It keeps the two deadlines as absolute times and
// waits only until the earlier one, so the five-second check cannot starve the
// ten-minute trim; only the deadline that fired moves.
func (h *housekeeping) loop() {
	defer close(h.done)

	now := h.clock.Now()
	nextTrim := now.Add(trimInterval)
	nextCheck := now.Add(checkInterval)

	for {
		select {
		case <-h.stopc:
			return
		default:
		}

		// The time is read again here, not carried over from the end of the
		// previous pass: a store call may have taken seconds, and the wait is
		// until the deadline, not for a whole interval after that call.
		now = h.clock.Now()
		wait := nextCheck.Sub(now)
		if untilTrim := nextTrim.Sub(now); untilTrim < wait {
			wait = untilTrim
		}
		timer := h.clock.After(wait)
		h.signalParked()
		select {
		case <-h.stopc:
			return
		case <-timer:
		}
		now = h.clock.Now()

		if !now.Before(nextTrim) {
			nextTrim = now.Add(trimInterval)
			if h.trim(now, &nextCheck) {
				h.report(errDatabaseLost)
				return
			}
			now = h.clock.Now()
		}
		if !now.Before(nextCheck) {
			nextCheck = now.Add(checkInterval)
			if h.check() {
				h.report(errDatabaseLost)
				return
			}
		}
	}
}

// trim deletes the audit rows older than trimAge, and keeps repeating while a
// call deleted a full batch: there may be more rows behind it. Between batches
// it checks for the stop, so a long backlog delays the daemon's shutdown by at
// most one batch, and it runs the health check that has fallen due while the
// batches ran, so a long backlog cannot hide a dead store. It reports whether
// the store is dead. An error ends the pass; the store records the failure
// itself and the next check decides whether it is only unhealthy or dead.
func (h *housekeeping) trim(now time.Time, nextCheck *time.Time) bool {
	olderThan := now.Add(-trimAge).Unix()
	for {
		select {
		case <-h.stopc:
			return false
		default:
		}

		deleted, err := h.store.AuditTrim(olderThan, trimRows)
		if err != nil || deleted < trimBatch {
			return false
		}

		if at := h.clock.Now(); !at.Before(*nextCheck) {
			*nextCheck = at.Add(checkInterval)
			if h.check() {
				return true
			}
		}
	}
}

// check is one five-second health check. It reports whether the store is dead,
// which is what stops the daemon; a store whose last write failed but whose
// connection is intact is pinged, and the ping's own write sets the flags. A
// stop that has been asked for wins over the check: after it the pass does not
// touch the store at all.
func (h *housekeeping) check() bool {
	select {
	case <-h.stopc:
		return false
	default:
	}
	if h.store.Dead() {
		return true
	}
	if !h.store.Healthy() {
		_ = h.store.Ping()
	}
	return false
}

// report hands the error to run without blocking: the channel has room for the
// one error this goroutine ever sends.
func (h *housekeeping) report(err error) {
	select {
	case h.fatalc <- err:
	default:
	}
}
