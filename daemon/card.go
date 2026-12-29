package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The private card files in the state directory and the helper contract.
const (
	cardHelperName    = "tara-cardsign"
	cardLockName      = "card.lock"
	cardGuardName     = "card.guard"
	cardHelperVersion = 2

	cardHelperTimeout = 60 * time.Second
	cardProtocolLimit = 16
	cardRequestLimit  = 4096
	cardReplyLimit    = 64 << 10
	cardCertLimit     = 16 << 10
)

// Fixed card failures. Every message is written here: no PIN, nonce,
// certificate, signature, helper output or portal text ever enters one.
var (
	errCardInvalidInput      = errors.New("the card signing request is invalid")
	errCardCancelled         = errors.New("the card operation was cancelled")
	errCardSuspended         = errors.New("card automation is suspended; run tara-brokerd card unlock")
	errCardTimeout           = errors.New("the card helper timed out")
	errCardAmbiguous         = errors.New("the card helper did not give a clear answer")
	errCardHelperUnavailable = errors.New("the card helper is not available")
	errCardBusy              = errors.New("the card is busy")
	errCardGuardUnavailable  = errors.New("the card guard is unavailable")
)

// cardHelperFailure is a clean, allowlisted error code from the helper.
type cardHelperFailure struct {
	code string
}

func (e *cardHelperFailure) Error() string {
	if e == nil {
		return "the card helper failed"
	}
	switch e.code {
	case "no_reader":
		return "no card reader was found"
	case "no_card":
		return "no card is in the reader"
	case "card_busy":
		return "the card is busy"
	case "unsupported_card":
		return "the card is not supported"
	case "locked_by_us":
		return "the card is locked by an earlier attempt; run tara-brokerd card unlock"
	case "pin_tries_low":
		return "the PIN1 retry counter is not three"
	case "wrong_pin":
		return "the PIN1 was wrong"
	case "card_removed":
		return "the card was removed"
	case "bad_request":
		return "the card helper refused the request"
	default:
		return "the card helper failed"
	}
}

// CardResultCode reports the fixed result code to the core so the last card
// login stored for the dashboard carries the helper's allowlisted word.
func (e *cardHelperFailure) CardResultCode() string {
	if e == nil {
		return "failed"
	}
	return e.code
}

// CardStopCode reports the shared terminal stop classification of the helper
// failure, so the assistant path and the card loop agree.
func (e *cardHelperFailure) CardStopCode() string {
	if e == nil {
		return ""
	}
	return cardStopOutcome(classifyCardSignOutcome(e))
}

// cardResultError adds a fixed result code to an existing sentinel error
// without changing its message or errors.Is behavior.
type cardResultError struct {
	err  error
	code string
}

func (e *cardResultError) Error() string {
	if e == nil || e.err == nil {
		return "the card helper failed"
	}
	return e.err.Error()
}

func (e *cardResultError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

func (e *cardResultError) CardResultCode() string {
	if e == nil || e.code == "" {
		return "failed"
	}
	return e.code
}

// CardStopCode reports the shared terminal stop classification of the error.
func (e *cardResultError) CardStopCode() string {
	if e == nil {
		return ""
	}
	return cardStopOutcome(classifyCardSignOutcome(e))
}

// cardResultCodeFor maps a signer failure to one fixed result word.
func cardResultCodeFor(err error) string {
	if err == nil {
		return "ok"
	}
	var helper *cardHelperFailure
	if errors.As(err, &helper) {
		return helper.code
	}
	switch {
	case errors.Is(err, errCardPINMissing):
		return "pin_missing"
	case errors.Is(err, errCardPINUnreadable):
		return "pin_unreadable"
	case errors.Is(err, errCardPINInvalid):
		return "bad_request"
	case errors.Is(err, errCardCancelled):
		return "cancelled"
	case errors.Is(err, errCardSuspended):
		return "locked_by_us"
	case errors.Is(err, errCardTimeout):
		return "timeout"
	case errors.Is(err, errCardAmbiguous):
		return "ambiguous_proof"
	case errors.Is(err, errCardBusy):
		return "card_busy"
	case errors.Is(err, errCardInvalidInput):
		return "bad_request"
	default:
		return "failed"
	}
}

// annotateCardResult attaches the fixed result code to a signer error so the
// core can record it through the one card result path.
func annotateCardResult(err error) error {
	if err == nil {
		return nil
	}
	var coder interface{ CardResultCode() string }
	if errors.As(err, &coder) {
		return err
	}
	return &cardResultError{err: err, code: cardResultCodeFor(err)}
}

func allowedCardHelperCode(code string) bool {
	switch code {
	case "no_reader", "no_card", "card_busy", "unsupported_card", "locked_by_us",
		"pin_tries_low", "wrong_pin", "card_removed", "bad_request", "internal":
		return true
	}
	return false
}

// cardSigner serializes every helper invocation on the host and suspends all
// card automation when an execution is ambiguous.
type cardSigner struct {
	helper    string
	lockFile  string
	guardFile string
	slot      chan struct{}
	store     *store.Store
	keys      *store.Keyring
	now       func() time.Time

	susMu  sync.Mutex
	sticky bool // marker creation itself failed; stay suspended until restart

	// The outcomes of completed Sign calls, read by the background card loop
	// to tell a durable stop from a transient portal failure.
	outMu    sync.Mutex
	outSeq   int64
	outcomes []cardSignOutcome
}

// The fixed outcome kinds the card loop reads from the signer. The stop
// codes themselves are the fixed helper codes stored by name.
const (
	cardOutcomeOK             = "ok"
	cardOutcomeRetry          = "retry"
	cardOutcomeCancelled      = "cancelled"
	cardOutcomeAmbiguousProof = "ambiguous_proof"
)

type cardSignOutcome struct {
	seq     int64
	attempt tara.CardAttempt
	kind    string
}

// classifyCardSignOutcome maps one signer error to a fixed outcome kind.
// Helper failures that leave the card suspended or ambiguous are stops; clean
// hardware-absent and busy conditions remain retries.
func classifyCardSignOutcome(err error) string {
	if err == nil {
		return cardOutcomeOK
	}
	var helper *cardHelperFailure
	if errors.As(err, &helper) {
		switch helper.code {
		case "wrong_pin", "locked_by_us", "pin_tries_low", "unsupported_card":
			return helper.code
		case "no_reader", "no_card", "card_busy":
			return cardOutcomeRetry
		default:
			return cardOutcomeAmbiguousProof
		}
	}
	switch {
	case errors.Is(err, errCardPINMissing):
		return "pin_missing"
	case errors.Is(err, errCardPINUnreadable):
		return "pin_unreadable"
	case errors.Is(err, errCardPINInvalid):
		return "bad_request"
	case errors.Is(err, errCardBrokerLocked):
		return cardOutcomeCancelled
	case errors.Is(err, errCardAmbiguous), errors.Is(err, errCardTimeout):
		return cardOutcomeAmbiguousProof
	case errors.Is(err, errCardSuspended):
		return "locked_by_us"
	case errors.Is(err, errCardCancelled):
		return cardOutcomeCancelled
	default:
		return cardOutcomeRetry
	}
}

func (s *cardSigner) recordCardOutcome(ctx context.Context, kind string) {
	if s == nil || ctx == nil {
		return
	}
	attempt, ok := tara.CardAttemptFromContext(ctx)
	if !ok || (attempt.Source != tara.AutomaticCard && attempt.Source != tara.Owner) ||
		attempt.Service == "" || attempt.AttemptID == "" {
		return
	}
	s.outMu.Lock()
	s.outSeq++
	recorded := tara.CardAttempt{
		Service:   attempt.Service,
		AttemptID: attempt.AttemptID,
		Source:    attempt.Source,
	}
	s.outcomes = append(s.outcomes, cardSignOutcome{seq: s.outSeq, attempt: recorded, kind: kind})
	if len(s.outcomes) > 32 {
		s.outcomes = append([]cardSignOutcome(nil), s.outcomes[len(s.outcomes)-32:]...)
	}
	s.outMu.Unlock()
}

// outcomeFor returns the fixed signer outcome recorded for exactly this
// automatic attempt of this service.
func (s *cardSigner) outcomeFor(service, attemptID string) (string, bool) {
	if s == nil || service == "" || attemptID == "" {
		return "", false
	}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	for i := len(s.outcomes) - 1; i >= 0; i-- {
		o := s.outcomes[i]
		if o.attempt.Service == service && o.attempt.AttemptID == attemptID {
			return o.kind, true
		}
	}
	return "", false
}

// CardLocked reports the durable host lock to the core status so the
// dashboard can give the global reason for a portal with no stop of its own.
func (s *cardSigner) CardLocked() bool {
	return s.locked()
}

// CardPINReady reports whether a usable stored PIN1 is available.
func (s *cardSigner) CardPINReady() (bool, string) {
	return s.cardPINReady()
}

// locked reports a durable lock marker or a suspending signer failure.
func (s *cardSigner) locked() bool {
	if s == nil {
		return true
	}
	s.susMu.Lock()
	sticky := s.sticky
	s.susMu.Unlock()
	if sticky {
		return true
	}
	_, err := os.Lstat(s.lockFile)
	if err == nil {
		return true
	}
	return !errors.Is(err, os.ErrNotExist)
}

// busy reports that another card operation holds the shared OS guard.
func (s *cardSigner) busy() bool {
	if s == nil {
		return true
	}
	release, err := acquireCardGuard(s.guardFile)
	if err != nil {
		return true
	}
	_ = release()
	return false
}

// cardHelperBeside returns the default helper path beside the executable.
func cardHelperBeside(executable string) string {
	if executable == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(executable), cardHelperName)
}

// cardLocalAdapter is the local-card capability a login provider exposes.
type cardLocalAdapter interface {
	LocalCardOffer() (authn.Offer, bool)
	LocalCardOrigin() string
	LocalCardRoutes() []authn.Route
}

// cardCapablePolicy reports whether a compiled login policy has at least one
// binding that can visibly offer local-card authentication.
func cardCapablePolicy(policy tara.Policy) bool {
	for _, b := range policy.Login.Bindings {
		if b.Provider == nil {
			continue
		}
		adapter, ok := b.Provider.(cardLocalAdapter)
		if !ok {
			continue
		}
		offer, ok := adapter.LocalCardOffer()
		if !ok || offer.Binding != b.Key || offer.Provider != b.Provider.ID() ||
			offer.Method != authn.MethodIDCard || offer.Input != authn.InputNone ||
			offer.Surface != authn.SurfaceNone || !offer.LocalCard {
			continue
		}
		allowed := false
		for _, m := range b.Allowed {
			if m == authn.MethodIDCard {
				allowed = true
				break
			}
		}
		if !allowed {
			continue
		}
		if adapter.LocalCardOrigin() == "" || len(adapter.LocalCardRoutes()) == 0 {
			continue
		}
		return true
	}
	return false
}

// validateCardServices checks that every configured card service is a known
// service whose compiled login bindings can offer the local ID card, and
// removes duplicates while preserving order.
func validateCardServices(names []string, providers []service.Provider, policies map[string]tara.Policy) ([]string, error) {
	known := make(map[string]bool, len(providers))
	for _, p := range providers {
		if p == nil {
			continue
		}
		known[p.Name()] = true
	}
	seen := make(map[string]bool, len(names))
	var out []string
	for _, name := range names {
		if !known[name] {
			return nil, fmt.Errorf("unknown card service %q", name)
		}
		if !cardCapablePolicy(policies[name]) {
			return nil, fmt.Errorf("service %q cannot log in with an ID card", name)
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out, nil
}

// discoverCardSigner resolves the helper and verifies its protocol. A missing
// or incompatible helper hides card login without breaking the daemon.
func discoverCardSigner(helper, stateDir string, st *store.Store, keys *store.Keyring, now func() time.Time, executable func() (string, error), logger *slog.Logger) *cardSigner {
	if helper == "" {
		if executable == nil {
			return nil
		}
		exe, err := executable()
		if err != nil || exe == "" {
			return nil
		}
		helper = cardHelperBeside(exe)
	}
	if helper == "" {
		return nil
	}
	signer, err := newCardSigner(helper, stateDir, st, keys, now)
	if err != nil {
		if logger != nil {
			logger.Warn("the card helper is unavailable; local card login is off")
		}
		return nil
	}
	return signer
}

// cardOptionsFor validates the -card-services flag path and builds the shared
// signer. An empty flag list performs no executable lookup and returns nothing;
// unknown service names are an error; a missing or incompatible helper hides
// card login without breaking the rest of the daemon.
func cardOptionsFor(services []string, helper, stateDir string, st *store.Store, keys *store.Keyring, now func() time.Time,
	providers []service.Provider, policies map[string]tara.Policy, executable func() (string, error), logger *slog.Logger) (*cardSigner, []string, error) {
	if len(services) == 0 {
		return nil, nil, nil
	}
	names, err := validateCardServices(services, providers, policies)
	if err != nil {
		return nil, nil, err
	}
	signer := discoverCardSigner(helper, stateDir, st, keys, now, executable, logger)
	if signer == nil {
		return nil, nil, nil
	}
	return signer, names, nil
}

// cardCapableServiceNames lists the services whose compiled login binding can
// offer local-card login, in provider order.
func cardCapableServiceNames(providers []service.Provider, policies map[string]tara.Policy) []string {
	seen := make(map[string]bool, len(providers))
	var out []string
	for _, p := range providers {
		if p == nil {
			continue
		}
		name := p.Name()
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		if cardCapablePolicy(policies[name]) {
			out = append(out, name)
		}
	}
	return out
}

// cardSetupFor is the daemon's card wiring: validate the flag names, discover
// a compatible helper even when the flag is empty, and list every card-capable
// service so the background loop can follow the stored dashboard switches.
func cardSetupFor(services []string, helper, stateDir string, st *store.Store, keys *store.Keyring, now func() time.Time,
	providers []service.Provider, policies map[string]tara.Policy, executable func() (string, error), logger *slog.Logger) (*cardSigner, []string, []string, error) {
	names, err := validateCardServices(services, providers, policies)
	if err != nil {
		return nil, nil, nil, err
	}
	capable := cardCapableServiceNames(providers, policies)
	signer := discoverCardSigner(helper, stateDir, st, keys, now, executable, logger)
	return signer, names, capable, nil
}

// newCardSigner resolves the helper path (no PATH lookup) and verifies that it
// speaks the supported protocol version.
func newCardSigner(helper, stateDir string, st *store.Store, keys *store.Keyring, now func() time.Time) (*cardSigner, error) {
	if strings.TrimSpace(helper) == "" || strings.TrimSpace(stateDir) == "" {
		return nil, errCardHelperUnavailable
	}
	absHelper, err := filepath.Abs(helper)
	if err != nil {
		return nil, errCardHelperUnavailable
	}
	absState, err := filepath.Abs(stateDir)
	if err != nil {
		return nil, errCardHelperUnavailable
	}
	version, err := probeCardHelper(context.Background(), absHelper)
	if err != nil || version != cardHelperVersion {
		return nil, errCardHelperUnavailable
	}
	if now == nil {
		now = func() time.Time { return time.Time{} }
	}
	return &cardSigner{
		helper:    absHelper,
		lockFile:  filepath.Join(absState, cardLockName),
		guardFile: filepath.Join(absState, cardGuardName),
		slot:      make(chan struct{}, 1),
		store:     st,
		keys:      keys,
		now:       now,
	}, nil
}

// probeCardHelper runs the helper with -protocol and requires the exact
// protocol answer. Helper stderr is suppressed and stdout is bounded.
func probeCardHelper(ctx context.Context, helper string) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(helper) == "" {
		return 0, errCardHelperUnavailable
	}
	path, err := filepath.Abs(helper)
	if err != nil {
		return 0, errCardHelperUnavailable
	}
	probeCtx, cancel := context.WithTimeout(ctx, cardHelperTimeout)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, path, "-protocol")
	configureCardCommand(cmd)
	cmd.Stderr = io.Discard
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, errCardHelperUnavailable
	}
	if err := cmd.Start(); err != nil {
		return 0, errCardHelperUnavailable
	}
	data, readErr := io.ReadAll(io.LimitReader(stdout, cardProtocolLimit+1))
	if len(data) > cardProtocolLimit {
		cancel()
		_ = cmd.Cancel()
		_ = stdout.Close()
		_ = cmd.Wait()
		return 0, errCardHelperUnavailable
	}
	waitErr := cmd.Wait()
	if probeCtx.Err() != nil || readErr != nil || waitErr != nil {
		return 0, errCardHelperUnavailable
	}
	if string(data) != "2\n" && string(data) != "2" {
		return 0, errCardHelperUnavailable
	}
	return cardHelperVersion, nil
}

// Sign runs one issuer-bound card proof through the single serialized helper
// path. Waiting for a busy card is cancelable.
func (s *cardSigner) Sign(ctx context.Context, origin, nonce string) (cert []byte, sig []byte, err error) {
	if s == nil {
		return nil, nil, errCardHelperUnavailable
	}
	defer func() {
		err = annotateCardResult(err)
		s.recordCardOutcome(ctx, classifyCardSignOutcome(err))
	}()
	if ctx == nil {
		return nil, nil, errCardInvalidInput
	}
	if !validCardOrigin(origin) || !validCardNonce(nonce) {
		return nil, nil, errCardInvalidInput
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, errCardCancelled
	}
	select {
	case s.slot <- struct{}{}:
		defer func() { <-s.slot }()
	case <-ctx.Done():
		return nil, nil, errCardCancelled
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, errCardCancelled
	}
	if err := s.checkEligible(); err != nil {
		return nil, nil, err
	}
	release, err := acquireCardGuard(s.guardFile)
	if err != nil {
		if errors.Is(err, errCardBusy) {
			return nil, nil, errCardBusy
		}
		return nil, nil, errCardGuardUnavailable
	}
	defer func() { _ = release() }()
	// Recheck cancellation and eligibility immediately before the helper.
	if err := ctx.Err(); err != nil {
		return nil, nil, errCardCancelled
	}
	if err := s.checkEligible(); err != nil {
		return nil, nil, err
	}
	pin, usedCipher, err := s.resolveCardPIN(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer clearCardPIN(pin)

	result := s.invoke(ctx, origin, nonce, pin)
	if result.suspend {
		s.suspend()
	}
	if result.err != nil {
		return nil, nil, result.err
	}
	if result.code != "" {
		if result.code == "wrong_pin" {
			s.suspend()
			if usedCipher != "" && s.store != nil {
				if _, derr := s.store.DeleteCardPINIfMatch(usedCipher); derr != nil {
					return nil, nil, &cardResultError{
						err:  errors.New("could not update the stored ID card PIN1"),
						code: "wrong_pin",
					}
				}
			}
		}
		return nil, nil, &cardHelperFailure{code: result.code}
	}
	return result.cert, result.sig, nil
}

// checkEligible refuses signing while a durable marker or a failed marker
// creation suspends card automation.
func (s *cardSigner) checkEligible() error {
	s.susMu.Lock()
	sticky := s.sticky
	s.susMu.Unlock()
	if sticky {
		return errCardSuspended
	}
	_, err := os.Lstat(s.lockFile)
	if err == nil {
		return errCardSuspended
	}
	if !errors.Is(err, os.ErrNotExist) {
		return errCardSuspended
	}
	return nil
}

// suspend creates the durable lock marker so every service and a later daemon
// run stay suspended until the owner unlocks the card.
func (s *cardSigner) suspend() {
	f, err := os.OpenFile(s.lockFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, _ = f.Write([]byte("tara-brokerd\n"))
		_ = f.Sync()
		_ = f.Close()
		if dir, derr := os.Open(filepath.Dir(s.lockFile)); derr == nil {
			_ = dir.Sync()
			_ = dir.Close()
		}
		return
	}
	if errors.Is(err, os.ErrExist) {
		return
	}
	s.susMu.Lock()
	s.sticky = true
	s.susMu.Unlock()
}

type helperResult struct {
	cert    []byte
	sig     []byte
	code    string
	err     error
	suspend bool
}

// invoke runs the helper once with the strict bounded line protocol.
func (s *cardSigner) invoke(ctx context.Context, origin, nonce string, pin []byte) helperResult {
	req, err := json.Marshal(struct {
		Origin  string `json:"origin"`
		Nonce   string `json:"nonce"`
		Pin     string `json:"pin"`
		Version int    `json:"version"`
	}{Origin: origin, Nonce: nonce, Pin: string(pin), Version: cardHelperVersion})
	if err != nil {
		return helperResult{err: errCardInvalidInput}
	}
	req = append(req, '\n')
	defer clearCardPIN(req)
	if len(req) > cardRequestLimit {
		return helperResult{err: errCardInvalidInput}
	}

	runCtx, cancel := context.WithTimeout(ctx, cardHelperTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, s.helper, "-lock-file", s.lockFile)
	configureCardCommand(cmd)
	cmd.Stderr = io.Discard
	cmd.Stdin = bytes.NewReader(req)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return helperResult{err: errCardHelperUnavailable}
	}
	if err := cmd.Start(); err != nil {
		return helperResult{err: errCardHelperUnavailable}
	}
	type readResult struct {
		data []byte
		err  error
	}
	readCh := make(chan readResult, 1)
	go func() {
		data, err := io.ReadAll(io.LimitReader(stdout, cardReplyLimit+1))
		readCh <- readResult{data: data, err: err}
	}()

	var data []byte
	var readErr error
	select {
	case rr := <-readCh:
		data, readErr = rr.data, rr.err
	case <-runCtx.Done():
		cancel()
		_ = cmd.Cancel()
		_ = stdout.Close()
		<-readCh
		_ = cmd.Wait()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) ||
			errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return helperResult{err: errCardTimeout, suspend: true}
		}
		return helperResult{err: errCardCancelled, suspend: true}
	}
	if len(data) > cardReplyLimit {
		cancel()
		_ = cmd.Cancel()
		_ = stdout.Close()
		_ = cmd.Wait()
		return helperResult{err: errCardAmbiguous, suspend: true}
	}
	waitErr := cmd.Wait()

	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) ||
			errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return helperResult{err: errCardTimeout, suspend: true}
		}
		return helperResult{err: errCardCancelled, suspend: true}
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return helperResult{err: errCardTimeout, suspend: true}
	}
	if readErr != nil {
		return helperResult{err: errCardAmbiguous, suspend: true}
	}

	cert, sig, code, parseErr := parseCardHelperReply(data)
	if parseErr != nil {
		return helperResult{err: errCardAmbiguous, suspend: true}
	}
	exitCode, signaled := cardExitStatus(waitErr)
	if code != "" {
		if !signaled && exitCode == 1 {
			return helperResult{code: code}
		}
		return helperResult{err: errCardAmbiguous, suspend: true}
	}
	if waitErr != nil || signaled || exitCode != 0 {
		return helperResult{err: errCardAmbiguous, suspend: true}
	}
	return helperResult{cert: cert, sig: sig}
}

func cardExitStatus(waitErr error) (int, bool) {
	if waitErr == nil {
		return 0, false
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		if code := exitErr.ExitCode(); code >= 0 {
			return code, false
		}
		return -1, true
	}
	return -1, true
}

// parseCardHelperReply strictly validates one helper reply line.
func parseCardHelperReply(data []byte) (cert, sig []byte, code string, err error) {
	if len(data) == 0 {
		return nil, nil, "", errCardAmbiguous
	}
	if data[len(data)-1] == '\n' {
		data = data[:len(data)-1]
	}
	if len(data) == 0 || bytes.ContainsAny(data, "\r\n") || !utf8.Valid(data) {
		return nil, nil, "", errCardAmbiguous
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return nil, nil, "", errCardAmbiguous
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, nil, "", errCardAmbiguous
	}
	seen := make(map[string]bool, 3)
	var certText, sigText, errText string
	var haveCert, haveSig, haveErr bool
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, nil, "", errCardAmbiguous
		}
		key, ok := tok.(string)
		if !ok || seen[key] {
			return nil, nil, "", errCardAmbiguous
		}
		seen[key] = true
		value, err := decodeJSONString(dec)
		if err != nil {
			return nil, nil, "", errCardAmbiguous
		}
		switch key {
		case "certificate":
			certText, haveCert = value, true
		case "signature":
			sigText, haveSig = value, true
		case "error":
			errText, haveErr = value, true
		default:
			return nil, nil, "", errCardAmbiguous
		}
	}
	tok, err = dec.Token()
	if err != nil {
		return nil, nil, "", errCardAmbiguous
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '}' {
		return nil, nil, "", errCardAmbiguous
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, nil, "", errCardAmbiguous
	}
	if haveErr {
		if haveCert || haveSig || !allowedCardHelperCode(errText) {
			return nil, nil, "", errCardAmbiguous
		}
		return nil, nil, errText, nil
	}
	if !haveCert || !haveSig {
		return nil, nil, "", errCardAmbiguous
	}
	cert, err = decodeStrictBase64(certText)
	if err != nil || len(cert) == 0 || len(cert) > cardCertLimit || !validCardCertificate(cert) {
		return nil, nil, "", errCardAmbiguous
	}
	sig, err = decodeStrictBase64(sigText)
	if err != nil || len(sig) != 96 {
		return nil, nil, "", errCardAmbiguous
	}
	return cert, sig, "", nil
}

// validCardCertificate requires a DER X.509 certificate whose authentication
// public key is an elliptic-curve P-384 key.
func validCardCertificate(der []byte) bool {
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return false
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	return ok && pub.Curve == elliptic.P384()
}

func decodeJSONString(dec *json.Decoder) (string, error) {
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return "", err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", errCardAmbiguous
	}
	var out string
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return "", errCardAmbiguous
	}
	return out, nil
}

func decodeStrictBase64(s string) ([]byte, error) {
	if s == "" || len(s)%4 != 0 {
		return nil, errCardAmbiguous
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') || c == '+' || c == '/' || c == '=' {
			continue
		}
		return nil, errCardAmbiguous
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil {
		return nil, errCardAmbiguous
	}
	if base64.StdEncoding.EncodeToString(decoded) != s {
		return nil, errCardAmbiguous
	}
	return decoded, nil
}

func validCardOrigin(raw string) bool {
	if raw == "" || len(raw) > 2048 || !utf8.ValidString(raw) || !strings.HasPrefix(raw, "https://") {
		return false
	}
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f || r == '\\' {
			return false
		}
	}
	if strings.ContainsAny(raw, "?#") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Host == "" || u.Hostname() == "" {
		return false
	}
	if u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.RawFragment != "" {
		return false
	}
	return true
}

func validCardNonce(nonce string) bool {
	if !utf8.ValidString(nonce) {
		return false
	}
	count := utf8.RuneCountInString(nonce)
	if count < 44 || count > 128 {
		return false
	}
	for _, r := range nonce {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}
