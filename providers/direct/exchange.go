package direct

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// Phase names one request phase of a direct login exchange (contracts section
// 6): the initial push or challenge, a QR frame refresh, or a status poll.
type Phase uint8

const (
	Init Phase = iota
	RefreshFrame
	PollStatus
)

// Exchange is one portal's declaration of a direct login exchange. The
// endpoint fields name routes declared in Config.Endpoints; Refresh is
// optional and belongs to QR exchanges only. Body builds the typed JSON body
// of one phase; a nil Body performs an empty-body operation. Parse decodes the
// answer of one phase into the provider-neutral Step.
type Exchange struct {
	Init, Refresh, Status string
	Body                  func(Phase, authn.Input) (any, error)
	Parse                 func(Phase, []byte) (Step, error)
}

// Step is the provider-neutral result of one exchange answer. Portal text
// never enters it: a refusal carries only an enumerated LoginFailure.
type Step struct {
	Result       StepResult
	DeviceLink   string
	PNGDataURI   string
	ControlCode  string
	RefreshEvery time.Duration
	PollEvery    time.Duration
	Failure      LoginFailure
}

// StepResult is the closed set of outcomes one parsed answer may report.
type StepResult uint8

const (
	Pending StepResult = iota + 1
	Authenticated
	Rejected
	// ContextCheck stops the exchange without claiming authentication: the
	// portal's session context is the only proof and CompleteLogin reads it.
	ContextCheck
)

// LoginFailure is the enumerated reason of a rejected attempt. It is one of
// "refused", "expired" or "invalid".
type LoginFailure string

// The enumerated LoginFailure values Step may carry. Portal text never maps
// into a failure reason: a parser must choose one of these fixed values.
const (
	failureRefused LoginFailure = "refused"
	failureExpired LoginFailure = "expired"
	failureInvalid LoginFailure = "invalid"
)

// FixedJSON builds a Body function that always sends the same typed body,
// regardless of phase or saved inputs.
func FixedJSON(body any) func(Phase, authn.Input) (any, error) {
	return func(Phase, authn.Input) (any, error) {
		return body, nil
	}
}

// The fixed failures of the direct provider. Every message is written here:
// no portal body, URL, token, link, personal code or phone number ever stands
// in one.
var (
	errNoContext    = errors.New("direct: operation without a context")
	errNoRuntime    = errors.New("direct: the attempt has no runtime")
	errNoPortalIO   = errors.New("direct: the binding has no portal IO")
	errForeignOffer = errors.New("direct: the offer is not this binding's")
	errBadMethod    = errors.New("direct: the method is not configured")
	errBadExchange  = errors.New("direct: the exchange is not declared")
	errBadProof     = errors.New("direct: the proof is not a direct session proof")
	errNoInput      = errors.New("direct: the saved login inputs are incomplete")
	errNoCode       = errors.New("direct: the comparison code was not understood")
	errBadStep      = errors.New("direct: the answer was not understood")
	errRejected     = errors.New("direct: the login was rejected")
	errExpired      = errors.New("direct: the login session expired")
	errInvalid      = errors.New("direct: the login was invalid")
)

// stepError marks the fixed exchange phase that failed. Its message never
// carries portal text. The login error mapping reads LoginStep.
type stepError struct {
	step string
	err  error
}

func (e stepError) Error() string     { return e.err.Error() }
func (e stepError) Unwrap() error     { return e.err }
func (e stepError) LoginStep() string { return e.step }

func withStep(phase Phase, err error) error {
	if err == nil {
		return nil
	}
	return stepError{step: phaseName(phase), err: err}
}

func phaseName(phase Phase) string {
	switch phase {
	case Init:
		return "init"
	case RefreshFrame:
		return "refresh"
	case PollStatus:
		return "status"
	default:
		return ""
	}
}

// runExchange validates the fresh exchange against the binding's declared
// routes and drives one attempt.
func (p provider) runExchange(ctx context.Context, rt authn.Runtime, method authn.Method, ex Exchange) (authn.Proof, error) {
	if err := validateExchange(p.routes, method, ex); err != nil {
		return authn.Proof{}, err
	}
	a := &attempt{
		rt:      rt,
		method:  method,
		ex:      ex,
		refresh: method == authn.MethodSmartIDQR && ex.Refresh != "",
	}
	return a.run(ctx)
}

// validateExchange checks a fresh exchange before the attempt touches inputs
// or the portal: Init and Status are required, Parse is required, every used
// endpoint key must be one of the binding's declared login routes, and only a
// QR exchange may declare a frame refresh route.
func validateExchange(routes map[string]bool, method authn.Method, ex Exchange) error {
	if ex.Init == "" || ex.Status == "" || ex.Parse == nil {
		return errBadExchange
	}
	if !routes[ex.Init] || !routes[ex.Status] {
		return errBadExchange
	}
	if ex.Refresh != "" {
		if method != authn.MethodSmartIDQR || !routes[ex.Refresh] {
			return errBadExchange
		}
	}
	return nil
}

// attempt is one Run's private state: the fresh exchange, the saved inputs,
// the provider-supplied intervals, the last comparison code shown and nothing
// shared with any other attempt.
type attempt struct {
	rt      authn.Runtime
	method  authn.Method
	ex      Exchange
	refresh bool

	input        authn.Input
	refreshEvery time.Duration
	pollEvery    time.Duration
	lastCode     string
}

// run drives Init once and then the independent status and frame cadences
// until the exchange reports an explicit success or rejection. Requests never
// overlap: the attempt waits for one phase's answer before scheduling the
// next. On a tie the status poll runs first, and a frame whose due moment has
// passed while another request ran is skipped rather than replayed stale.
func (a *attempt) run(ctx context.Context) (authn.Proof, error) {
	if err := ctx.Err(); err != nil {
		return authn.Proof{}, err
	}
	input, err := a.savedInput(ctx)
	if err != nil {
		return authn.Proof{}, err
	}
	a.input = input

	step, err := a.call(ctx, Init)
	if err != nil {
		return authn.Proof{}, err
	}
	if proof, terminal, err := a.terminal(Init, step); terminal {
		return proof, err
	}
	if err := a.initialPending(step); err != nil {
		return authn.Proof{}, withStep(Init, err)
	}
	now := a.rt.Now()
	if err := a.show(step, now); err != nil {
		return authn.Proof{}, withStep(Init, err)
	}

	nextStatus := now.Add(a.pollEvery)
	var nextFrame time.Time
	if a.refresh {
		nextFrame = now.Add(a.refreshEvery)
	}
	for {
		if err := ctx.Err(); err != nil {
			return authn.Proof{}, err
		}
		now = a.rt.Now()
		phase := PollStatus
		due := nextStatus
		// Status wins a tie: only a frame due strictly earlier runs first.
		if a.refresh && nextFrame.Before(nextStatus) {
			phase = RefreshFrame
			due = nextFrame
		}
		if due.After(now) {
			if err := a.rt.Wait(ctx, due.Sub(now)); err != nil {
				return authn.Proof{}, err
			}
		}
		if err := ctx.Err(); err != nil {
			return authn.Proof{}, err
		}
		step, err = a.call(ctx, phase)
		if err != nil {
			return authn.Proof{}, err
		}
		if proof, terminal, err := a.terminal(phase, step); terminal {
			return proof, err
		}
		now = a.rt.Now()
		a.updatePending(step)
		if phase == PollStatus {
			nextStatus = now.Add(a.pollEvery)
			if a.refresh && nextFrame.Before(now) {
				// Skip only a frame genuinely missed while the status answer
				// ran. A frame tied with this pending status stays due and
				// runs next while it is still inside its own refresh window,
				// even when the status request itself took time; repeating
				// status intervals never postpone it.
				tied := nextFrame.Equal(due) && now.Before(nextFrame.Add(a.refreshEvery))
				if !tied {
					nextFrame = now.Add(a.refreshEvery)
				}
			}
		} else if a.refresh {
			nextFrame = now.Add(a.refreshEvery)
		}
		if err := a.show(step, now); err != nil {
			return authn.Proof{}, withStep(phase, err)
		}
	}
}

// savedInput fetches the broker's saved inputs exactly once for a push method:
// classic Smart-ID receives only the personal code, Mobile-ID receives both
// the phone number and the personal code, and QR receives nothing at all. An
// incomplete saved pair is refused before any portal request.
func (a *attempt) savedInput(ctx context.Context) (authn.Input, error) {
	switch a.method {
	case authn.MethodSmartIDQR:
		return authn.Input{}, nil
	case authn.MethodSmartIDCode:
		in, err := a.rt.Inputs(ctx)
		if err != nil {
			return authn.Input{}, err
		}
		if in.IDCode == "" {
			return authn.Input{}, errNoInput
		}
		return authn.Input{IDCode: in.IDCode}, nil
	case authn.MethodMobileID:
		in, err := a.rt.Inputs(ctx)
		if err != nil {
			return authn.Input{}, err
		}
		if in.IDCode == "" || in.Phone == "" {
			return authn.Input{}, errNoInput
		}
		return authn.Input{IDCode: in.IDCode, Phone: in.Phone}, nil
	default:
		return authn.Input{}, errBadMethod
	}
}

// call performs one phase: it builds the phase's typed body from the saved
// inputs, sends it to that phase's declared route through PortalIO.JSON,
// decodes the raw answer with the exchange's phase parser and validates the
// resulting Step. The typed body is passed to the runtime as typed data, never
// as hand-built raw JSON, and only for the route that phase verified for it.
func (a *attempt) call(ctx context.Context, phase Phase) (Step, error) {
	if err := ctx.Err(); err != nil {
		return Step{}, err
	}
	var body any
	if a.ex.Body != nil {
		built, err := a.ex.Body(phase, a.input)
		if err != nil {
			return Step{}, withStep(phase, err)
		}
		body = built
	}
	key, err := a.endpoint(phase)
	if err != nil {
		return Step{}, withStep(phase, err)
	}
	var raw json.RawMessage
	if err := a.rt.JSON(ctx, key, body, &raw); err != nil {
		return Step{}, withStep(phase, err)
	}
	step, err := a.ex.Parse(phase, []byte(raw))
	if err != nil {
		return Step{}, withStep(phase, err)
	}
	if err := a.validateStep(step); err != nil {
		return Step{}, withStep(phase, err)
	}
	return step, nil
}

// endpoint maps a phase to its declared route key.
func (a *attempt) endpoint(phase Phase) (string, error) {
	switch phase {
	case Init:
		return a.ex.Init, nil
	case RefreshFrame:
		if a.ex.Refresh == "" {
			return "", errBadExchange
		}
		return a.ex.Refresh, nil
	case PollStatus:
		return a.ex.Status, nil
	default:
		return "", errBadExchange
	}
}

// validateStep checks every field of one parsed answer before the attempt
// acts on it: a closed result, enumerated failure reasons, nonnegative
// intervals, one payload for the method's surface, a four-digit comparison
// code when a compare method supplies one, and no fields belonging to another
// surface.
func (a *attempt) validateStep(st Step) error {
	switch st.Result {
	case Pending, Authenticated, Rejected, ContextCheck:
	default:
		return errBadStep
	}
	if st.Failure != "" && st.Result != Rejected {
		return errBadStep
	}
	if st.RefreshEvery < 0 || st.PollEvery < 0 {
		return errBadStep
	}
	if st.DeviceLink != "" && st.PNGDataURI != "" {
		return errBadStep
	}
	switch a.method {
	case authn.MethodSmartIDQR:
		if st.ControlCode != "" {
			return errBadStep
		}
	case authn.MethodSmartIDCode, authn.MethodMobileID:
		if st.DeviceLink != "" || st.PNGDataURI != "" {
			return errBadStep
		}
		if st.ControlCode != "" && !validComparisonCode(st.ControlCode) {
			return errBadStep
		}
	default:
		return errBadMethod
	}
	if st.Result == Rejected {
		switch st.Failure {
		case failureRefused, failureExpired, failureInvalid:
		default:
			return errBadStep
		}
	}
	if st.Result == ContextCheck {
		if a.method != authn.MethodSmartIDQR || st.DeviceLink != "" || st.PNGDataURI != "" ||
			st.ControlCode != "" || st.RefreshEvery != 0 || st.PollEvery != 0 {
			return errBadStep
		}
	}
	return nil
}

// terminal turns an explicit Authenticated or Rejected Step into the final
// answer and reports that the attempt must stop at once. A push method
// (classic Smart-ID or Mobile-ID) must first have a pending Init carrying a
// valid comparison code and then reach its status poll: an authenticated Init
// without that code is malformed, never a session proof.
func (a *attempt) terminal(phase Phase, st Step) (authn.Proof, bool, error) {
	switch st.Result {
	case Authenticated:
		if phase == Init && a.compare() {
			return authn.Proof{}, true, withStep(phase, errBadStep)
		}
		return authn.Proof{Kind: authn.SessionInJar}, true, nil
	case ContextCheck:
		if phase != PollStatus {
			return authn.Proof{}, true, withStep(phase, errBadStep)
		}
		return authn.Proof{Kind: authn.SessionInJar}, true, nil
	case Rejected:
		return authn.Proof{}, true, withStep(phase, rejectionError(st.Failure))
	default:
		return authn.Proof{}, false, nil
	}
}

// rejectionError maps the enumerated LoginFailure to a fixed local error.
func rejectionError(failure LoginFailure) error {
	switch failure {
	case failureRefused:
		return errRejected
	case failureExpired:
		return errExpired
	case failureInvalid:
		return errInvalid
	default:
		return errBadStep
	}
}

// initialPending validates the intervals and required payload of the first
// pending answer: provider-supplied intervals must be positive, a compare
// method must carry a valid four-digit comparison code before any status poll
// may proceed, and a QR exchange with a frame cadence must supply its refresh
// interval.
func (a *attempt) initialPending(st Step) error {
	if st.PollEvery <= 0 {
		return errBadStep
	}
	a.pollEvery = st.PollEvery
	if a.refresh {
		if st.RefreshEvery <= 0 {
			return errBadStep
		}
		a.refreshEvery = st.RefreshEvery
	}
	if a.compare() && !validComparisonCode(st.ControlCode) {
		return errNoCode
	}
	return nil
}

// updatePending applies provider-supplied interval changes from a later
// pending answer. A zero interval keeps the previously supplied cadence.
func (a *attempt) updatePending(st Step) {
	if st.PollEvery > 0 {
		a.pollEvery = st.PollEvery
	}
	if a.refresh && st.RefreshEvery > 0 {
		a.refreshEvery = st.RefreshEvery
	}
}

// show publishes the fresh payload of one pending answer: a new QR picture or
// link with its frame expiry on the attempt clock, or a comparison code once
// per change. A pending answer with no payload of its surface leaves the
// current prompt untouched.
func (a *attempt) show(st Step, now time.Time) error {
	if st.Result != Pending {
		return nil
	}
	if a.compare() {
		if st.ControlCode == "" || st.ControlCode == a.lastCode {
			return nil
		}
		a.lastCode = st.ControlCode
		return a.rt.Show(authn.Prompt{
			Surface:     authn.SurfaceCompare,
			ControlCode: st.ControlCode,
		})
	}
	prompt := authn.Prompt{}
	switch {
	case st.PNGDataURI != "":
		prompt.Surface = authn.SurfaceQRPNG
		prompt.PNGDataURI = st.PNGDataURI
	case st.DeviceLink != "":
		prompt.Surface = authn.SurfaceQRLink
		prompt.DeviceLink = st.DeviceLink
	default:
		return nil
	}
	if a.refresh && a.refreshEvery > 0 {
		prompt.FrameUntil = now.Add(a.refreshEvery)
	}
	return a.rt.Show(prompt)
}

// compare reports whether the selected method presents a comparison code.
func (a *attempt) compare() bool {
	return a.method == authn.MethodSmartIDCode || a.method == authn.MethodMobileID
}

// validComparisonCode reports whether code is exactly four ASCII digits. A
// leading zero is preserved: "0123" is a valid comparison code.
func validComparisonCode(code string) bool {
	if len(code) != 4 {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}
