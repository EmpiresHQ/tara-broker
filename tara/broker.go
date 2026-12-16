package tara

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
)

// Broker is what the router and the dashboard use. *Core implements it and
// taratest.FakeBroker fakes it.
type Broker interface {
	Statuses() []Status // one per service, in Options.Services order
	Status(service string) (Status, error)
	// Enable and Disable record an audit row of kind "admin" with agent = by,
	// in the same transaction as the change.
	Enable(service, by string) error
	Disable(service, by string) error

	BeginLogin(service string, opt LoginOptions) (attemptID string, err error)
	Login(service string) LoginView
	CancelLogin(service string)

	Run(ctx context.Context, service, actorID string, hooks RunHooks,
		fn func(ctx context.Context, op *Op) (any, error),
	) (result any, subject Actor, err error)

	Actors(service string) ([]KnownActor, error) // from the cache
	Rediscover(ctx context.Context, service string) error
}

// RunHooks tell the caller what became of the operation. Any of them may be
// nil. For every call of Run exactly one of these happens:
//   - Reject is called once (the operation ended before Authorize was called);
//   - Authorize is called once and returns an error;
//   - Authorize is called once and returns nil, and then Finish is called once.
//
// No hook is called while the broker holds a lock.
type RunHooks struct {
	// Reject is called when the operation will never reach Authorize: the
	// service is not connected, the queue is full, the caller gave up while it
	// was queued, the session went away, storage failed, or too little time is
	// left. It may be called on the caller's goroutine or on the worker's.
	Reject func(err error)
	// Authorize is called on the worker goroutine, when the operation is about
	// to start (not when it is queued). If it returns an error the operation
	// does not run, Finish is not called, and that error is returned.
	Authorize func(principal Actor) error
	// Finish is called exactly once for every operation whose Authorize
	// returned nil, after fn has returned or panicked and before the result is
	// handed to the caller — also when the caller has stopped waiting. What it
	// returns replaces the result and the error.
	Finish func(subject Actor, result any, err error) (any, error)
}

// Options configures a Core.
type Options struct {
	// Policies is the compiled policy of every service, keyed by the service
	// name: what service.Compile returns. A nil map means bare test
	// fixtures, with login disabled and the legacy maintenance defaults; a
	// non-nil map must exactly cover Services with entries that pass
	// ValidatePolicy, which tara.New checks from E18-T8.
	Policies          map[string]Policy
	Store             *store.Store
	Services          []Service
	Clock             Clock             // nil means RealClock
	Transport         http.RoundTripper // nil means http.DefaultTransport
	TARABase          string            // "" means "https://tara.ria.ee"
	GovSSOHost        string            // "" means "govsso.ria.ee"
	AllowInsecureHTTP bool              // tests only: accept http origins and send Secure cookies over http
	Logger            *slog.Logger      // nil means discard
}

// State is what a service is doing right now.
type State string

const (
	StateDisabled     State = "disabled"
	StateNotConnected State = "not_connected"
	StateRecovering   State = "recovering"
	StateLoggingIn    State = "logging_in"
	StateConnected    State = "connected"
)

// Status is one service as the dashboard and the router see it.
type Status struct {
	Service     string
	Title       string
	State       State
	Reason      string // for not_connected: "never", "expired", "unreadable"; else ""
	Principal   *Actor // nil when unknown
	ExpiresAt   time.Time
	RefreshedAt time.Time
	LastError   Code // "" when the last refresh or recovery step succeeded
	Unsettled   bool
}

// LoginMethod is how the owner identifies themselves to TARA.
type LoginMethod string

const (
	LoginSmartIDQR LoginMethod = "smartid-qr"
	LoginMobileID  LoginMethod = "mobile-id"
)

// LoginOptions selects a login method and carries the Mobile-ID fields.
type LoginOptions struct {
	Method LoginMethod
	Phone  string // mobile-id only, e.g. "+3725xxxxxxx"
	IDCode string // mobile-id only
}

// LoginView is what the dashboard draws for a login attempt.
type LoginView struct {
	AttemptID   string
	Method      LoginMethod
	State       string // "pending", "verifying", "done", "failed", or "" when there is no attempt
	DeviceLink  string // smartid-qr: the current link to render as a QR code
	ControlCode string // mobile-id: the 4 digits to compare on the phone
	Error       string // a short message written by us
}
