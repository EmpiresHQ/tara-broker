package tara

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
)

// The bounds of one browser login interaction.
const (
	browserValueLimit    = 4096
	browserPathLimit     = 2048
	browserChallengeSize = 32
)

// The fixed refusals of the owner push inputs.
const (
	loginErrPhoneAndCode   = "phone number and personal code are required"
	loginErrPersonalCode   = "a personal code is required"
	loginErrConfirmedPhone = "a confirmed phone number is required"
)

// The fixed failures of the owner push inputs and the browser login: no
// failure carries a contact value, a token or a whole struct.
var (
	errLoginRuntimeContact = errors.New("login runtime: the owner login details changed")
	errLoginRuntimeInput   = errors.New("login runtime: the login inputs are incomplete")
	errLoginRuntimeUsed    = errors.New("login runtime: the login inputs were already delivered")
	errLoginRuntimeBrowser = errors.New("login runtime: browser login is not available")

	errBrowserArgs    = errors.New("browser login: invalid arguments")
	errBrowserClosed  = errors.New("browser login: the attempt is over")
	errBrowserExpired = errors.New("browser login: the browser login timed out")
	errBrowserSource  = errors.New("browser login: the login source may not use a browser")
	errBrowserStage   = errors.New("browser login: no browser interaction is waiting")
	errBrowserClaimed = errors.New("browser login: the attempt already has a controller")
	errBrowserViewer  = errors.New("browser login: not the controller of this attempt")
	errBrowserNonce   = errors.New("browser login: the browser result does not match the launch")
	errBrowserDone    = errors.New("browser login: the browser result was already submitted")
	errBrowserEntropy = errors.New("browser login: could not create a challenge")
	errBrowserRetired = errors.New("browser login: the interaction is over")
)

// loginPush is the owner contact snapshot pinned for one stored-push attempt.
type loginPush struct {
	stored   bool // true when the values come from the owner record
	revision int64
	idCode   string
	phone    string
	personID int64
}

// loginPushInputs is the pinned inputs of one attempt together with the
// method that decides which of its values may be delivered. ownerContact is
// the recheck source of a stored push; nil for transient owner test values.
type loginPushInputs struct {
	method       LoginMethod
	push         loginPush
	ownerContact func(context.Context) (store.OwnerContact, error)
}

// recheck verifies that the owner record still matches the pinned snapshot:
// the same revision, the same selected identity and, when pinned, the same
// confirmed phone. A transient owner test value has no record to recheck.
func (in *loginPushInputs) recheck(ctx context.Context) error {
	if in == nil {
		return errLoginRuntimeArgs
	}
	if in.method == LoginSmartIDQR || !in.push.stored {
		return nil
	}
	if ctx == nil {
		return errLoginRuntimeContext
	}
	if err := ctx.Err(); err != nil {
		return errLoginRuntimeOver
	}
	if in.ownerContact == nil {
		return errLoginRuntimeContact
	}
	contact, err := in.ownerContact(ctx)
	if err != nil {
		return errLoginRuntimeContact
	}
	if contact.Revision != in.push.revision || contact.IDCode != in.push.idCode {
		return errLoginRuntimeContact
	}
	if in.push.personID > 0 && contact.PersonID != in.push.personID {
		return errLoginRuntimeContact
	}
	if in.push.phone != "" && contact.Phone != in.push.phone {
		return errLoginRuntimeContact
	}
	return nil
}

// input returns the pinned inputs the selected method may receive: classic
// gets only the personal code, Mobile-ID both values and QR neither.
func (in *loginPushInputs) input() (authn.Input, error) {
	if in == nil {
		return authn.Input{}, errLoginRuntimeArgs
	}
	switch in.method {
	case LoginSmartIDQR:
		return authn.Input{}, nil
	case LoginSmartIDCode:
		if in.push.idCode == "" {
			return authn.Input{}, errLoginRuntimeInput
		}
		return authn.Input{IDCode: in.push.idCode}, nil
	case LoginMobileID:
		if in.push.idCode == "" || in.push.phone == "" {
			return authn.Input{}, errLoginRuntimeInput
		}
		return authn.Input{IDCode: in.push.idCode, Phone: in.push.phone}, nil
	default:
		return authn.Input{}, errLoginRuntimeArgs
	}
}

// validPushCode reports whether code is exactly eleven ASCII digits, the shape
// of a stored Estonian personal code. Transient owner fixture values are not
// checked here: the existing tests use stand-ins for them.
func validPushCode(code string) bool {
	if len(code) != 11 {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}

// resolveOwnerPush resolves the pinned owner contact snapshot for one attempt
// of method from the owner record by default. Transient owner fixture values
// in opt are accepted only for the owner source and the method that needs
// them; agent and automatic sources never carry them.
func (c *Core) resolveOwnerPush(opt LoginOptions, method LoginMethod) (*loginPushInputs, error) {
	switch method {
	case LoginSmartIDQR, LoginSmartIDCode, LoginMobileID:
	default:
		return nil, Errf(CodeBadRequest, loginErrMethodUnsupported)
	}
	transient := opt.Phone != "" || opt.IDCode != ""
	if transient && opt.Source != Owner {
		return nil, Errf(CodeBadRequest, "login details are not accepted for this source")
	}
	switch method {
	case LoginSmartIDQR:
		if transient {
			return nil, Errf(CodeBadRequest, "login details are not accepted for this method")
		}
		return &loginPushInputs{method: method}, nil
	case LoginSmartIDCode:
		if transient {
			if opt.Phone != "" || opt.IDCode == "" {
				return nil, Errf(CodeBadRequest, loginErrPersonalCode)
			}
			return &loginPushInputs{
				method: method,
				push:   loginPush{idCode: opt.IDCode},
			}, nil
		}
	case LoginMobileID:
		if transient {
			if opt.Phone == "" || opt.IDCode == "" {
				return nil, Errf(CodeBadRequest, loginErrPhoneAndCode)
			}
			return &loginPushInputs{
				method: method,
				push:   loginPush{idCode: opt.IDCode, phone: opt.Phone},
			}, nil
		}
	}
	if c == nil || c.opts.Store == nil {
		if method == LoginMobileID {
			return nil, Errf(CodeBadRequest, loginErrPhoneAndCode)
		}
		return nil, Errf(CodeBadRequest, loginErrPersonalCode)
	}
	st := c.opts.Store
	contact, err := st.OwnerContact()
	if err != nil {
		return nil, Errf(CodeStorage, "could not read the owner login details")
	}
	if contact.Revision <= 0 {
		return nil, Errf(CodeStorage, "could not read the owner login details")
	}
	if contact.IDCode != "" && !validPushCode(contact.IDCode) {
		return nil, Errf(CodeStorage, "could not read the owner login details")
	}
	push := loginPush{
		stored:   true,
		revision: contact.Revision,
		idCode:   contact.IDCode,
		personID: contact.PersonID,
	}
	if method == LoginMobileID {
		if contact.IDCode == "" {
			return nil, Errf(CodeBadRequest, loginErrPhoneAndCode)
		}
		if contact.Phone == "" {
			return nil, Errf(CodeBadRequest, loginErrConfirmedPhone)
		}
		push.phone = contact.Phone
	} else if contact.IDCode == "" {
		return nil, Errf(CodeBadRequest, loginErrPersonalCode)
	}
	return &loginPushInputs{
		method: method,
		push:   push,
		ownerContact: func(context.Context) (store.OwnerContact, error) {
			return st.OwnerContact()
		},
	}, nil
}

// boundedBrowserText reports whether s fits the browser login bounds and
// carries no control characters. It allows the empty string.
func boundedBrowserText(s string) bool {
	if len(s) > browserValueLimit {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return false
		}
	}
	return true
}

// validBrowserToken reports whether s is a non-empty bounded text value.
func validBrowserToken(s string) bool {
	if s == "" || len(s) > browserValueLimit {
		return false
	}
	return boundedBrowserText(s)
}

// validBrowserPath reports whether path is an empty or exact absolute path
// without query, fragment, traversal or control characters.
func validBrowserPath(path string) bool {
	if path == "" {
		return true
	}
	if len(path) > browserPathLimit || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return false
	}
	if strings.ContainsAny(path, "?#\\ ") {
		return false
	}
	for i := 0; i < len(path); i++ {
		if path[i] < 0x20 || path[i] == 0x7f {
			return false
		}
	}
	for _, segment := range strings.Split(path, "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

// validBrowserResult reports whether one submitted browser result fits the
// bounds and carries the values a result needs.
func validBrowserResult(r authn.BrowserResult) bool {
	if !validBrowserToken(r.Challenge) || !validBrowserToken(r.ReturnToken) {
		return false
	}
	return boundedBrowserText(r.State)
}

// freshBrowserChallenge returns one fresh one-time challenge.
func freshBrowserChallenge() (string, error) {
	var buf [browserChallengeSize]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf[:]), nil
}

// browserController is the one browser controller of a login attempt: one
// launch with a fresh challenge handed to one viewer and one result consumed
// once, waking the waiting runner on result, deadline or cancellation.
type browserController struct {
	service   string
	attemptID string
	gen       uint64
	source    LoginSource
	method    LoginMethod
	clock     Clock
	deadline  time.Time
	done      <-chan struct{}

	mu         sync.Mutex
	launch     authn.BrowserLaunch
	until      time.Time
	hasLaunch  bool
	controller string
	result     authn.BrowserResult
	resultCh   chan struct{}
	delivered  bool
	taken      bool
	retired    bool
}

// newBrowserController creates the one browser controller of an attempt.
func newBrowserController(ctx context.Context, clock Clock, service, attemptID string, gen uint64,
	source LoginSource, method LoginMethod, deadline time.Time) *browserController {
	if clock == nil {
		clock = RealClock{}
	}
	b := &browserController{
		service:   service,
		attemptID: attemptID,
		gen:       gen,
		source:    source,
		method:    method,
		clock:     clock,
		deadline:  deadline,
	}
	if ctx != nil {
		b.done = ctx.Done()
	}
	return b
}

// activeLocked checks the source, the attempt scope and the deadline. Call it
// with b.mu held.
func (b *browserController) activeLocked() error {
	if b.source != Owner {
		return errBrowserSource
	}
	if b.done != nil {
		select {
		case <-b.done:
			return errBrowserClosed
		default:
		}
	}
	if b.clock == nil {
		return errBrowserArgs
	}
	now := b.clock.Now()
	if !now.Before(b.deadline) {
		return errBrowserExpired
	}
	if !b.until.IsZero() && !now.Before(b.until) {
		return errBrowserExpired
	}
	if b.retired {
		return errBrowserRetired
	}
	return nil
}

// retire ends the browser interaction for good: a later claim or result is
// refused, and a cancellation or runtime closure cannot be undone.
func (b *browserController) retire() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.retired = true
	b.mu.Unlock()
}

// stopped returns the channel closed when the attempt is cancelled, or nil
// when the controller has no attempt scope.
func (b *browserController) stopped() <-chan struct{} {
	if b == nil {
		return nil
	}
	return b.done
}

// begin registers the one launch of the attempt with a fresh challenge.
func (b *browserController) begin(launch authn.BrowserLaunch, until time.Time) (chan struct{}, error) {
	if b == nil {
		return nil, errLoginRuntimeBrowser
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.activeLocked(); err != nil {
		return nil, err
	}
	if launch.Origin == "" || !boundedBrowserText(launch.Origin) || !validBrowserPath(launch.Path) ||
		!validBrowserToken(launch.SessionToken) || !boundedBrowserText(launch.State) {
		return nil, errBrowserArgs
	}
	if launch.Method != b.method {
		return nil, errBrowserArgs
	}
	if b.hasLaunch || b.delivered {
		return nil, errBrowserStage
	}
	if until.IsZero() || until.After(b.deadline) {
		until = b.deadline
	}
	now := b.clock.Now()
	if !now.Before(until) {
		return nil, errBrowserExpired
	}
	challenge, err := freshBrowserChallenge()
	if err != nil {
		return nil, errBrowserEntropy
	}
	launch.Challenge = challenge
	b.launch = launch
	b.until = until
	b.hasLaunch = true
	b.resultCh = make(chan struct{})
	return b.resultCh, nil
}

// claim reserves the one controller of the attempt and returns the launch.
func (b *browserController) claim(viewer string) (authn.BrowserLaunch, error) {
	if b == nil {
		return authn.BrowserLaunch{}, errLoginRuntimeBrowser
	}
	if !validBrowserToken(viewer) {
		return authn.BrowserLaunch{}, errBrowserArgs
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.activeLocked(); err != nil {
		return authn.BrowserLaunch{}, err
	}
	if b.delivered {
		return authn.BrowserLaunch{}, errBrowserDone
	}
	if !b.hasLaunch {
		return authn.BrowserLaunch{}, errBrowserStage
	}
	if b.controller != "" {
		return authn.BrowserLaunch{}, errBrowserClaimed
	}
	b.controller = viewer
	return b.launch, nil
}

// submit consumes the one browser result of the reserved controller.
func (b *browserController) submit(viewer string, result authn.BrowserResult) error {
	if b == nil {
		return errLoginRuntimeBrowser
	}
	if !validBrowserToken(viewer) || !validBrowserResult(result) {
		return errBrowserArgs
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.activeLocked(); err != nil {
		return err
	}
	if !b.hasLaunch {
		return errBrowserStage
	}
	if b.delivered {
		return errBrowserDone
	}
	if b.controller == "" || b.controller != viewer {
		return errBrowserViewer
	}
	if subtle.ConstantTimeCompare([]byte(result.Challenge), []byte(b.launch.Challenge)) != 1 {
		return errBrowserNonce
	}
	if result.State != b.launch.State {
		return errBrowserNonce
	}
	b.result = result
	b.delivered = true
	close(b.resultCh)
	return nil
}

// take returns the consumed result to the waiting runner once.
func (b *browserController) take() authn.BrowserResult {
	if b == nil {
		return authn.BrowserResult{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.delivered || b.taken {
		return authn.BrowserResult{}
	}
	b.taken = true
	return b.result
}

// pending reports whether a launch is waiting for its controller or result.
func (b *browserController) pending() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.hasLaunch && !b.delivered && !b.retired
}

// browserRefusal maps the controller's fixed failures to the stable error the
// broker hands back. An error never carries a viewer, a challenge or a token.
func browserRefusal(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, errBrowserExpired):
		return Errf(CodeTimeout, "the browser login timed out")
	case errors.Is(err, errBrowserRetired):
		return Errf(CodeBadRequest, "the browser interaction is over")
	case errors.Is(err, errBrowserClosed):
		return Errf(CodeBadRequest, "no such login attempt")
	case errors.Is(err, errBrowserSource):
		return Errf(CodeBadRequest, "this login may not use a browser")
	case errors.Is(err, errBrowserArgs), errors.Is(err, errLoginRuntimeBrowser):
		return Errf(CodeBadRequest, "invalid browser login arguments")
	case errors.Is(err, errBrowserClaimed):
		return Errf(CodeBadRequest, "the login attempt already has a controller")
	case errors.Is(err, errBrowserViewer):
		return Errf(CodeBadRequest, "not the browser controller of this login")
	case errors.Is(err, errBrowserNonce):
		return Errf(CodeBadRequest, "the browser result does not match the launch")
	case errors.Is(err, errBrowserDone):
		return Errf(CodeBadRequest, "the browser result was already submitted")
	case errors.Is(err, errBrowserStage):
		return Errf(CodeBadRequest, "no browser interaction is waiting")
	default:
		return Errf(CodeBadRequest, "no browser interaction is waiting")
	}
}

// attemptBrowser finds the current attempt's browser controller while the
// named attempt is the service's live login attempt.
func (c *Core) attemptBrowser(service, attemptID string) (*browserController, error) {
	if c == nil || !validBrowserToken(service) || !validBrowserToken(attemptID) {
		return nil, Errf(CodeBadRequest, "invalid browser login arguments")
	}
	s, ok := c.svcs[service]
	if !ok || s == nil {
		return nil, Errf(CodeBadRequest, "unknown service")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return nil, Errf(CodeNotConnected, "shutting down")
	}
	if s.state != StateLoggingIn || s.login == nil || s.login.id != attemptID || s.login.gen != s.gen {
		return nil, Errf(CodeBadRequest, "no such login attempt")
	}
	if s.login.browser == nil {
		return nil, Errf(CodeBadRequest, "no browser interaction is waiting")
	}
	return s.login.browser, nil
}

// ClaimBrowser reserves the one browser controller of the attempt for viewerID
// and hands it the approved launch with a fresh challenge.
func (c *Core) ClaimBrowser(service, attemptID, viewerID string) (authn.BrowserLaunch, error) {
	if !validBrowserToken(viewerID) {
		return authn.BrowserLaunch{}, Errf(CodeBadRequest, "invalid browser login arguments")
	}
	ctrl, err := c.attemptBrowser(service, attemptID)
	if err != nil {
		return authn.BrowserLaunch{}, err
	}
	launch, cerr := ctrl.claim(viewerID)
	if cerr != nil {
		return authn.BrowserLaunch{}, browserRefusal(cerr)
	}
	return launch, nil
}

// SubmitBrowser consumes the controller's browser result once.
func (c *Core) SubmitBrowser(service, attemptID, viewerID string, result authn.BrowserResult) error {
	if !validBrowserToken(viewerID) || !validBrowserResult(result) {
		return Errf(CodeBadRequest, "invalid browser login arguments")
	}
	ctrl, err := c.attemptBrowser(service, attemptID)
	if err != nil {
		return err
	}
	return browserRefusal(ctrl.submit(viewerID, result))
}
