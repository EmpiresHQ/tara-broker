package tara

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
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
	CancelAttempt(service, attemptID string) bool
	// SetCardEnabled changes the owner's per-portal ID card switch. It is an
	// owner action only and never enrolls a portal.
	SetCardEnabled(service, by string, enabled bool) error
	ClaimBrowser(service, attemptID, viewerID string) (authn.BrowserLaunch, error)
	SubmitBrowser(service, attemptID, viewerID string, result authn.BrowserResult) error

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
	// ToolName and Write are the selected tool's authority. The core derives
	// the operation client's Authority from them only after Authorize.
	ToolName string
	Write    bool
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
	// Confirmed marks a confirmed write tool. The operation first runs fn with
	// read-only authority and hands its result to Confirm on the worker. When
	// Confirm asks for dispatch, the id has been validated and consumed and
	// Dispatch runs with write authority for exactly one named mutation.
	Confirmed bool
	Confirm   func(subject, principal Actor, result any) (dispatch bool, err error)
	Dispatch  func(ctx context.Context, op *Op) (any, error)
}

// Options configures a Core.
type Options struct {
	// Policies is the compiled policy of every service, keyed by the service
	// name: what service.Compile returns. A nil map means bare test
	// fixtures, with login disabled and the legacy maintenance defaults; a
	// non-nil map must exactly cover Services with entries that pass
	// ValidatePolicy, which tara.New checks from E18-T8.
	Policies map[string]Policy
	// Card is the local ID-card signer. When nil no local-card offer is visible.
	Card CardSigner
	// CardServices lists the services whose local-card offer is enabled.
	CardServices      []string
	Store             *store.Store
	Services          []Service
	Clock             Clock             // nil means RealClock
	Transport         http.RoundTripper // nil means http.DefaultTransport
	TARABase          string            // "" means "https://tara.ria.ee"
	GovSSOHost        string            // "" means "govsso.ria.ee"
	AllowInsecureHTTP bool              // tests only: accept http origins and send Secure cookies over http
	Logger            *slog.Logger      // nil means discard
	// Locked reports whether the owner's data key is closed. Nil means open.
	Locked func() bool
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
	Offers      []authn.Offer
	ExpiryBasis string // reported, estimated or capped
	Service     string
	Title       string
	State       State
	Reason      string // for not_connected: "never", "expired", "unreadable"; else ""
	Principal   *Actor // nil when unknown
	ExpiresAt   time.Time
	RefreshedAt time.Time
	SessionGen  uint64 // generation of the active session; zero when none
	LastError   Code   // "" when the last refresh or recovery step succeeded
	Unsettled   bool
	// CardAvailable is true when the portal has a local-card binding and a
	// compatible helper is present. CardOn is the effective switch, including
	// a portal named by -card-services; CardForced marks that flag.
	CardAvailable  bool
	CardOn         bool
	CardForced     bool
	CardEligible   bool
	CardStop       string
	CardLastAt     time.Time
	CardLastResult string
	// CardLocked is the shared host lock marker, independent of any per-portal
	// stop.
	CardLocked bool
}

// LoginMethod is how a person identifies themselves to a portal.
type LoginMethod = authn.Method

const (
	LoginSmartIDQR   LoginMethod = "smartid-qr"
	LoginSmartIDCode LoginMethod = "smartid-code"
	LoginMobileID    LoginMethod = "mobile-id"
	LoginIDCard      LoginMethod = "id-card"
)

// CardSigner signs one issuer-bound authentication proof. It is the local
// helper adapter; a provider never receives the signer itself.
type CardSigner interface {
	Sign(context.Context, string, string) (cert, sig []byte, err error)
}

// CardAttempt identifies the login attempt that asks its signer for one card
// proof. The core attaches it to the signer context so an observer can
// associate a proof outcome with exactly that attempt. PIN carries a newly
// entered owner PIN for this attempt; it is nil for every other attempt.
type CardAttempt struct {
	Service   string
	AttemptID string
	Source    LoginSource
	PIN       string
}

type cardAttemptContextKey struct{}

// CardAttemptFromContext returns the card attempt carried by a signer context.
func CardAttemptFromContext(ctx context.Context) (CardAttempt, bool) {
	if ctx == nil {
		return CardAttempt{}, false
	}
	attempt, ok := ctx.Value(cardAttemptContextKey{}).(CardAttempt)
	return attempt, ok
}

// attemptCardSigner attaches the exact login attempt to a signer context before
// delegating to the configured signer. It is the only signer wrapper the core
// creates per attempt.
type attemptCardSigner struct {
	inner    CardSigner
	attempt  CardAttempt
	onResult func(result, stop string)
}

func (s attemptCardSigner) Sign(ctx context.Context, origin, nonce string) (cert, sig []byte, err error) {
	if s.inner == nil {
		return nil, nil, errors.New("no card signer")
	}
	if ctx == nil {
		cert, sig, err = s.inner.Sign(nil, origin, nonce)
	} else {
		tagged := context.WithValue(ctx, cardAttemptContextKey{}, s.attempt)
		cert, sig, err = s.inner.Sign(tagged, origin, nonce)
	}
	if s.onResult != nil {
		result, stop := "ok", ""
		if err != nil {
			result = cardResultCodeOf(err)
			stop = cardStopCodeOf(err)
		}
		s.onResult(result, stop)
	}
	return cert, sig, err
}

// LoginSource says who started a login attempt. Owner is the zero value.
type LoginSource uint8

const (
	Owner LoginSource = iota
	Agent
	AutomaticCard
	AgentCard
)

// LoginOptions selects a login attempt and carries the legacy Mobile-ID fields
// kept for the internal owner fixtures only.
type LoginOptions struct {
	Binding           string
	Method            LoginMethod
	Phone             string // mobile-id only, e.g. "+3725xxxxxxx"
	IDCode            string // mobile-id only
	Source            LoginSource
	TokenID           int64  // agent only
	ExpectedPrincipal string // from trusted state
	// JoinAttempt is the exact AssistantCard attempt the caller observed and
	// now joins; an empty value allows a new start when none is active.
	JoinAttempt string
	// CardPIN is a newly entered owner ID card PIN1 for this one attempt. It
	// is accepted only for an owner local-card login and never from an agent.
	CardPIN string
}

// LoginView is what the dashboard draws for a login attempt and the socket
// streams as events. It is never serialized wholesale.
type LoginView struct {
	AttemptID      string
	Binding        string
	Provider       string
	Method         LoginMethod
	State          string // "pending", "verifying", "done", "failed", or "" when there is no attempt
	DeviceLink     string // smartid-qr: the current link to render as a QR code
	ControlCode    string // mobile-id: the 4 digits to compare on the phone
	Error          string // a short message written by us
	QRPNG          string // bounded Base64 PNG
	Code           string // fixed error code
	Surface        authn.Surface
	Need           authn.InputKind
	Revision       uint64
	Deadline       time.Time
	FrameUntil     time.Time
	Source         LoginSource // internal consumers only
	StarterID      int64       // never serialize the internal view
	PinnedPersonID int64       // trusted internal reference only
	PushRevision   int64       // trusted internal reference: pinned contact revision of a stored push
}
