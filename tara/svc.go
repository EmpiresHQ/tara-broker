package tara

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// svc is one service as the core holds it: the plugin, the identity interface
// it may implement, and everything the core knows about its session. These
// fields are fixed by docs/plan/E3-core.md: a later task adds behaviour, not a
// field.
type svc struct {
	def   Service
	ident IdentityService // nil when def does not implement it

	mu        sync.Mutex // the state mutex: guards every field below
	gen       uint64     // moves whenever sess is replaced or removed
	state     State
	reason    string
	sess      *session // non-nil only in StateConnected and StateRecovering
	principal *Actor
	lastErr   Code
	login     *loginAttempt
	closing   bool // Close was called: admit nothing

	pending []*job // waiting agent operations, oldest first, at most QueueSize
	running *job

	needRecover     bool         // a liveness check of a restored session is due
	needDiscover    bool         // the actor list should be re-read
	discoverWaiters []chan error // Rediscover callers; each channel has capacity 1

	refreshRetryAt time.Time     // zero: no retry pending
	refreshBackoff time.Duration // last delay used
	recoverRetryAt time.Time
	recoverBackoff time.Duration

	// What is in memory but not yet in the store. Memory is always changed
	// first; a failed write leaves the flag set and is retried.
	expiryDirty    bool
	cookiesDirty   bool
	unsettledDirty bool
	persistRetryAt time.Time

	wake chan struct{} // capacity 1
}

// session is one portal session: the cookies, the HTTP client that carries
// them, and the times we know about it. Every field is guarded by the state
// mutex of the service the session belongs to.
type session struct {
	gen       uint64
	jar       *Jar
	httpc     *http.Client
	userAgent string
	expiresAt time.Time
	// refreshedAt is when the portal last extended the session; it is not the
	// same as expiresAt moving, which liveness also does.
	refreshedAt   time.Time
	nextRefreshAt time.Time // when the worker refreshes next; set by setExpiry
	// unsettledSince is when an identity switch became ambiguous; zero when the
	// session is not flagged.
	unsettledSince time.Time
}

// job is one agent operation on its way to the worker.
type job struct {
	ctx     context.Context // the caller's
	gen     uint64
	actorID string
	hooks   RunHooks
	fn      func(ctx context.Context, op *Op) (any, error)
	done    chan jobResult // capacity 1
	// abandoned is set under svc.mu when the caller stopped waiting for a running job.
	abandoned bool
}

// jobResult is what the worker tells the caller of a job.
type jobResult struct {
	result  any
	subject Actor
	err     error
	// rejected: the job was failed while it was still in pending. Nobody has
	// called a hook for it; Run calls hooks.Reject.
	rejected bool
}

// The worker's possible actions, in the priority order of E3-T14.
type action int

const (
	actWait action = iota
	actExit
	actRecover
	actPersist
	actRefresh
	actDiscover
	actJob
)

// loginAttempt is one login in flight. Its fields are guarded by the state
// mutex of the service the attempt belongs to.
type loginAttempt struct {
	id     string // 16 random bytes, hex
	gen    uint64 // svc.gen when the attempt began
	cancel context.CancelFunc
	view   LoginView
}

// publish runs fn under the state mutex, and only while gen is still the
// service's generation: work started for a session that has since been
// replaced must not change anything. fn runs with the mutex held, so it must
// not lock svc.mu again and must not call publish. A stale generation changes
// nothing and reports ran == false.
func (s *svc) publish(gen uint64, fn func() error) (ran bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen != gen {
		return false, nil
	}
	return true, fn()
}

// admitLocked is the rule of contracts section 8 that binds the admin methods:
// once Close has been called, nothing writes to the store. Call it with s.mu
// held; it returns the error the caller hands back.
func (s *svc) admitLocked() error {
	if s.closing {
		return Errf(CodeNotConnected, "shutting down")
	}
	return nil
}

// signal wakes the worker. It never blocks.
func (s *svc) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// failPending empties s.pending, giving every job jobResult{err: err,
// rejected: true}. Call it with s.mu held. It never blocks: done has capacity
// 1 and is written once.
func (s *svc) failPending(err error) {
	for _, j := range s.pending {
		j.done <- jobResult{err: err, rejected: true}
	}
	s.pending = nil
}
