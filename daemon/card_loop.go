package daemon

import (
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The card loop scans once a minute for services whose durable card state is
// eligible and starts at most one automatic card login at a time. Backoff is
// bounded for transient failures; definite card failures persist a stop until
// the owner acts.
const (
	cardScanInterval = time.Minute
	cardLoginLogMsg  = "card login"
	cardAuditAgent   = "card"
	cardAuditTool    = "card-login"
	cardLoginDone    = "done"
	cardLoginFailed  = "failed"
)

type cardBroker interface {
	Statuses() []tara.Status
	BeginLogin(service string, opt tara.LoginOptions) (string, error)
	Login(service string) tara.LoginView
	GuardAutomaticCardStop(service, attemptID, stop string) (bool, error)
}

type cardLoopCard interface {
	outcomeFor(service, attemptID string) (string, bool)
	locked() bool
	busy() bool
}

type cardPINChecker interface {
	cardPINReady() (bool, string)
}

type cardLoopOptions struct {
	broker    cardBroker
	store     *store.Store
	clock     tara.Clock
	logger    *slog.Logger
	services  []string
	card      cardLoopCard
	keyLocked func() bool
}

type pendingCardStop struct {
	attemptID string
	stop      string
}

type cardLoop struct {
	broker    cardBroker
	store     *store.Store
	clock     tara.Clock
	logger    *slog.Logger
	services  []string
	card      cardLoopCard
	keyLocked func() bool

	nextDue map[string]time.Time
	backoff map[string]int
	pending map[string]pendingCardStop

	stopc     chan struct{}
	done      chan struct{}
	stopOnce  sync.Once
	startOnce sync.Once

	mu      sync.Mutex
	started bool
}

// newCardLoop validates every argument and builds the background scanner.
func newCardLoop(opts cardLoopOptions) (*cardLoop, error) {
	if opts.broker == nil {
		return nil, errors.New("card loop needs a broker")
	}
	if opts.store == nil {
		return nil, errors.New("card loop needs a store")
	}
	if opts.clock == nil {
		return nil, errors.New("card loop needs a clock")
	}
	if opts.card == nil {
		return nil, errors.New("card loop needs a card signer")
	}
	if len(opts.services) == 0 {
		return nil, errors.New("card loop needs at least one service")
	}
	seen := make(map[string]bool, len(opts.services))
	services := make([]string, 0, len(opts.services))
	for _, name := range opts.services {
		if name == "" || strings.TrimSpace(name) != name {
			return nil, errors.New("card loop service name is invalid")
		}
		if seen[name] {
			return nil, errors.New("card loop service name is duplicated")
		}
		seen[name] = true
		services = append(services, name)
	}
	logger := opts.logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &cardLoop{
		broker:    opts.broker,
		store:     opts.store,
		clock:     opts.clock,
		logger:    logger,
		services:  services,
		card:      opts.card,
		keyLocked: opts.keyLocked,
		nextDue:   make(map[string]time.Time, len(services)),
		backoff:   make(map[string]int, len(services)),
		pending:   make(map[string]pendingCardStop),
		stopc:     make(chan struct{}),
		done:      make(chan struct{}),
	}, nil
}

// start launches the scanner once. stop closes the loop and joins it.
func (l *cardLoop) start() {
	if l == nil {
		return
	}
	l.startOnce.Do(func() {
		l.mu.Lock()
		l.started = true
		l.mu.Unlock()
		go l.run()
	})
}

func (l *cardLoop) stop() {
	if l == nil {
		return
	}
	l.stopOnce.Do(func() { close(l.stopc) })
	l.mu.Lock()
	started := l.started
	l.mu.Unlock()
	if started {
		<-l.done
	}
}

func (l *cardLoop) run() {
	defer func() {
		l.drainPendingStops()
		close(l.done)
	}()
	nextTick := l.clock.Now()
	for {
		select {
		case <-l.stopc:
			return
		default:
		}
		now := l.clock.Now()
		if now.Before(nextTick) {
			timer := l.clock.After(nextTick.Sub(now))
			select {
			case <-l.stopc:
				return
			case <-timer:
			}
			continue
		}
		tickAt := nextTick
		nextTick = tickAt.Add(cardScanInterval)
		scanStart := l.clock.Now()
		l.scan(scanStart)
		now = l.clock.Now()
		if scanStart.Before(nextTick) && !now.Before(nextTick) {
			// The clock jumped past the next scan while this one ran: take one
			// immediate catch-up scan instead of skipping the scheduled minute.
			nextTick = now
		} else {
			for !nextTick.After(now) {
				nextTick = nextTick.Add(cardScanInterval)
			}
		}
	}
}

// scan considers the services once and starts at most one automatic login. A
// terminal stop whose persistence failed is retried first and prevents any new
// login until it is stored or the owner has won.
func (l *cardLoop) scan(now time.Time) {
	if l.keyLocked != nil && l.keyLocked() {
		return
	}
	if len(l.pending) > 0 {
		for _, name := range l.services {
			if pending, ok := l.pending[name]; ok {
				l.retryPendingStop(name, pending)
			}
		}
		return
	}
	if l.card.locked() || l.card.busy() {
		return
	}
	statuses := l.broker.Statuses()
	for _, st := range statuses {
		if st.State == tara.StateLoggingIn {
			return
		}
	}
	for _, name := range l.services {
		if due, ok := l.nextDue[name]; ok && now.Before(due) {
			continue
		}
		found := false
		for _, st := range statuses {
			if st.Service != name {
				continue
			}
			if !cardStatusEligible(st) {
				break
			}
			found = true
			break
		}
		if !found {
			continue
		}
		if checker, ok := l.card.(cardPINChecker); ok {
			if ready, reason := checker.cardPINReady(); !ready {
				if reason != "" {
					l.logger.Warn(cardLoginLogMsg, "service", name, "reason", reason)
				}
				return
			}
		}
		l.startAttempt(name, now)
		return
	}
}

func cardStatusEligible(st tara.Status) bool {
	if st.State != tara.StateNotConnected {
		return false
	}
	if !st.CardEligible || st.CardStop != "" {
		return false
	}
	return true
}

type cardAttemptResult struct {
	state    string
	timedOut bool
	replaced bool
	stopped  bool
}

func (l *cardLoop) startAttempt(name string, now time.Time) {
	id, err := l.broker.BeginLogin(name, tara.LoginOptions{Source: tara.AutomaticCard})
	if err != nil {
		reason := string(tara.CodeOf(err))
		if reason == "" {
			reason = string(tara.CodeUpstream)
		}
		l.logger.Warn(cardLoginLogMsg, "service", name, "reason", reason)
		l.backoffFailure(name, l.clock.Now())
		return
	}
	if id == "" {
		l.logger.Warn(cardLoginLogMsg, "service", name, "reason", string(tara.CodeUpstream))
		l.backoffFailure(name, l.clock.Now())
		return
	}
	result := l.waitAttempt(name, id)
	l.finishAttempt(name, id, result)
}

func (l *cardLoop) waitAttempt(name, id string) cardAttemptResult {
	for {
		view := l.broker.Login(name)
		if view.AttemptID != id {
			return cardAttemptResult{replaced: true}
		}
		switch view.State {
		case cardLoginDone:
			return cardAttemptResult{state: view.State}
		case cardLoginFailed:
			return cardAttemptResult{state: view.State}
		}
		now := l.clock.Now()
		if !view.Deadline.IsZero() && !now.Before(view.Deadline) {
			return cardAttemptResult{state: cardLoginFailed, timedOut: true}
		}
		timer := l.clock.After(tara.LoginPoll)
		select {
		case <-l.stopc:
			return l.reconcileStoppedAttempt(name, id)
		case <-timer:
		}
	}
}

// reconcileStoppedAttempt checks a completed attempt before shutdown records
// cancellation. A terminal card outcome or a finished attempt is reconciled
// so its durable stop is not lost across a restart.
func (l *cardLoop) reconcileStoppedAttempt(name, id string) cardAttemptResult {
	view := l.broker.Login(name)
	if view.AttemptID != id {
		return cardAttemptResult{replaced: true}
	}
	switch view.State {
	case cardLoginDone:
		return cardAttemptResult{state: cardLoginDone}
	case cardLoginFailed:
		return cardAttemptResult{state: cardLoginFailed}
	}
	if kind, ok := l.card.outcomeFor(name, id); ok && cardStopOutcome(kind) != "" {
		return cardAttemptResult{state: cardLoginFailed}
	}
	return cardAttemptResult{stopped: true}
}

func (l *cardLoop) finishAttempt(name, attemptID string, result cardAttemptResult) {
	now := l.clock.Now()
	var outcome string
	switch {
	case result.stopped || result.replaced:
		outcome = cardOutcomeCancelled
		l.resetSchedule(name)
	case result.state == cardLoginDone:
		outcome = cardOutcomeOK
		delete(l.pending, name)
		l.resetSchedule(name)
	default:
		kind, _ := l.card.outcomeFor(name, attemptID)
		if stop := cardStopOutcome(kind); stop != "" {
			outcome = stop
			l.applyStop(name, attemptID, stop)
		} else if result.timedOut {
			outcome = string(tara.CodeTimeout)
			l.backoffFailure(name, now)
		} else {
			outcome = string(tara.CodeUpstream)
			l.backoffFailure(name, now)
		}
	}
	l.auditAttempt(name, outcome, now)
	if outcome == cardOutcomeOK {
		l.logger.Info(cardLoginLogMsg, "service", name, "reason", outcome)
	} else {
		l.logger.Warn(cardLoginLogMsg, "service", name, "reason", outcome)
	}
}

func cardStopOutcome(kind string) string {
	switch kind {
	case "wrong_pin", "locked_by_us", "pin_tries_low", "pin_file", "pin_missing",
		"pin_unreadable", "unsupported_card", "ambiguous_proof":
		return kind
	}
	return ""
}

// applyStop persists one terminal stop through the guarded automatic-attempt
// and owner check. When persistence fails the stop is retained and only its
// persistence is retried; no new login starts while it is pending.
func (l *cardLoop) applyStop(name, attemptID, stop string) {
	applied, err := l.broker.GuardAutomaticCardStop(name, attemptID, stop)
	if err != nil {
		l.pending[name] = pendingCardStop{attemptID: attemptID, stop: stop}
		l.resetSchedule(name)
		l.logger.Error(cardLoginLogMsg, "service", name, "reason", string(tara.CodeStorage))
		return
	}
	_ = applied
	delete(l.pending, name)
	l.resetSchedule(name)
}

// drainPendingStops retries every retained terminal stop before the loop is
// joined, so a transient persistence failure just before shutdown does not
// leave the service eligible after a restart.
func (l *cardLoop) drainPendingStops() {
	if len(l.pending) == 0 {
		return
	}
	for _, name := range l.services {
		if pending, ok := l.pending[name]; ok {
			l.retryPendingStop(name, pending)
		}
	}
}

func (l *cardLoop) retryPendingStop(name string, pending pendingCardStop) {
	applied, err := l.broker.GuardAutomaticCardStop(name, pending.attemptID, pending.stop)
	if err != nil {
		l.logger.Error(cardLoginLogMsg, "service", name, "reason", string(tara.CodeStorage))
		return
	}
	_ = applied
	delete(l.pending, name)
	l.resetSchedule(name)
}

func (l *cardLoop) auditAttempt(name, outcome string, at time.Time) {
	err := l.store.AuditEvent(store.AuditRow{
		At:      at.Unix(),
		Kind:    "admin",
		Agent:   cardAuditAgent,
		Service: name,
		Tool:    cardAuditTool,
		Outcome: outcome,
	})
	if err != nil {
		l.logger.Error(cardLoginLogMsg, "service", name, "reason", string(tara.CodeStorage))
	}
}

func cardBackoffDuration(failures int) time.Duration {
	switch {
	case failures <= 0:
		return 5 * time.Minute
	case failures == 1:
		return 10 * time.Minute
	case failures == 2:
		return 20 * time.Minute
	case failures == 3:
		return 40 * time.Minute
	default:
		return 60 * time.Minute
	}
}

func (l *cardLoop) backoffFailure(name string, now time.Time) {
	failures := l.backoff[name]
	l.nextDue[name] = now.Add(cardBackoffDuration(failures))
	if failures < 4 {
		l.backoff[name] = failures + 1
	}
}

func (l *cardLoop) resetSchedule(name string) {
	delete(l.nextDue, name)
	delete(l.backoff, name)
}
