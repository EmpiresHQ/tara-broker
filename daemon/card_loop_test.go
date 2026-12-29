package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha512"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/services/health"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The synthetic person the card-loop tests enroll. It is never printed in a
// failure message.
const (
	cardLoopPersonCode = "60001019906"
	cardLoopPersonName = "Mari Maasikas"
	cardLoopPIN        = "482913"
)

var cardLoopStart = time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)

// cardLoopScanStep advances the fake clock in small steps so a parked scan is
// not jumped over while the loop is still finishing one.
const cardLoopScanStep = 200 * time.Millisecond

// --- the fake card helper, running as the test binary under a symlink ---

// TestMain lets a copy or symlink of the test binary act as the fake
// tara-cardsign helper. The helper signs with a synthetic P-384 key from a
// JSON config beside the pin file and never prints a key, PIN or nonce.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "tara-cardsign" {
		os.Exit(fakeCardHelperMain(os.Args[1:]))
	}
	os.Exit(m.Run())
}

type fakeCardHelperConfig struct {
	Mode        string `json:"mode"`
	Certificate string `json:"certificate"`
	Key         string `json:"key"`
	Calls       string `json:"calls"`
}

func fakeCardHelperMain(args []string) int {
	for _, a := range args {
		if a == "-protocol" {
			_, _ = os.Stdout.WriteString("2\n")
			return 0
		}
	}
	var lockFile string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-lock-file":
			if i+1 < len(args) {
				lockFile = args[i+1]
				i++
			}
		default:
			fmt.Printf("{\"error\":%q}\n", "bad_request")
			return 1
		}
	}
	fail := func(code string) int {
		fmt.Printf("{\"error\":%q}\n", code)
		return 1
	}
	if lockFile == "" {
		return fail("bad_request")
	}
	cfgPath := filepath.Join(filepath.Dir(lockFile), "card-helper-test.json")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return fail("internal")
	}
	var cfg fakeCardHelperConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fail("internal")
	}
	if cfg.Calls != "" {
		calls := cfg.Calls
		defer func() {
			if f, err := os.OpenFile(calls, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600); err == nil {
				_, _ = f.WriteString("call\n")
				_ = f.Close()
			}
		}()
	}
	line, err := io.ReadAll(io.LimitReader(os.Stdin, 4097))
	if err != nil || len(line) == 0 {
		return fail("bad_request")
	}
	var in struct {
		Origin  string `json:"origin"`
		Nonce   string `json:"nonce"`
		Pin     string `json:"pin"`
		Version int    `json:"version"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(line), &in); err != nil {
		return fail("bad_request")
	}
	if in.Version != 2 || len(in.Pin) < 4 || len(in.Pin) > 12 {
		return fail("bad_request")
	}
	switch cfg.Mode {
	case "wrong_pin":
		if err := os.WriteFile(lockFile, []byte("tara-cardsign\n"), 0o600); err != nil {
			return fail("internal")
		}
		return fail("wrong_pin")
	case "pin_tries_low":
		return fail("pin_tries_low")
	case "success":
		cert, err := base64.StdEncoding.DecodeString(cfg.Certificate)
		if err != nil {
			return fail("internal")
		}
		keyDER, err := base64.StdEncoding.DecodeString(cfg.Key)
		if err != nil {
			return fail("internal")
		}
		keyAny, err := x509.ParsePKCS8PrivateKey(keyDER)
		if err != nil {
			return fail("internal")
		}
		key, ok := keyAny.(*ecdsa.PrivateKey)
		if !ok {
			return fail("internal")
		}
		r, s, err := ecdsa.Sign(rand.Reader, key, cardLoopDigest(in.Origin, in.Nonce))
		if err != nil {
			return fail("internal")
		}
		sig := make([]byte, 96)
		r.FillBytes(sig[:48])
		s.FillBytes(sig[48:])
		out, err := json.Marshal(struct {
			Certificate string `json:"certificate"`
			Signature   string `json:"signature"`
		}{
			Certificate: base64.StdEncoding.EncodeToString(cert),
			Signature:   base64.StdEncoding.EncodeToString(sig),
		})
		if err != nil {
			return fail("internal")
		}
		_, _ = os.Stdout.Write(append(out, '\n'))
		return 0
	default:
		return fail("internal")
	}
}

func cardLoopDigest(origin, nonce string) []byte {
	o := sha512.Sum384([]byte(origin))
	n := sha512.Sum384([]byte(nonce))
	buf := make([]byte, 0, 96)
	buf = append(buf, o[:]...)
	buf = append(buf, n[:]...)
	d := sha512.Sum384(buf)
	return d[:]
}

func newCardLoopTestKey(t *testing.T) (*ecdsa.PrivateKey, []byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal("generating a synthetic card key failed")
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "synthetic card"},
		NotBefore:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal("creating a synthetic card certificate failed")
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal("encoding the synthetic card key failed")
	}
	return key, certDER, keyDER
}

// writeFakeCardHelperConfig writes the helper configuration beside the pin
// file the daemon passes, and returns its invocation counter path.
func writeFakeCardHelperConfig(t *testing.T, dir, mode string, certDER, keyDER []byte) string {
	t.Helper()
	calls := filepath.Join(dir, "helper.calls")
	raw, err := json.Marshal(fakeCardHelperConfig{
		Mode:        mode,
		Certificate: base64.StdEncoding.EncodeToString(certDER),
		Key:         base64.StdEncoding.EncodeToString(keyDER),
		Calls:       calls,
	})
	if err != nil {
		t.Fatal("encoding the fake helper config failed")
	}
	if err := os.WriteFile(filepath.Join(dir, "card-helper-test.json"), raw, 0o600); err != nil {
		t.Fatal("writing the fake helper config failed")
	}
	return calls
}

func fakeCardHelperPath(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal("locating the test binary failed")
	}
	link := filepath.Join(t.TempDir(), "tara-cardsign")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal("linking the fake card helper failed")
	}
	return link
}

func fakeCardHelperCallCount(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	return strings.Count(string(data), "call\n")
}

func cardLoopRequestCount(p *fakeportal.Portal, method, path string) int {
	n := 0
	for _, rec := range p.Requests() {
		if rec.Method == method && rec.Path == path {
			n++
		}
	}
	return n
}

// --- synchronized log capture ---

type syncLogBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncLogBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncLogBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// --- real daemon fixtures ---

func seedCardEligibleService(t *testing.T, st *store.Store, serviceName, code, name string, now time.Time) {
	t.Helper()
	if err := st.SetServiceEnabled(serviceName, true, nil); err != nil {
		t.Fatal("seeding the enabled card service failed")
	}
	err := st.SaveLogin(store.Principal{ID: code, Name: name}, store.Session{
		Service:   serviceName,
		UserAgent: tara.DefaultUserAgent,
		Cookies: []store.Cookie{{
			Name:     "__Host-SESSION",
			Value:    "synthetic-session",
			Domain:   "portal.test",
			HostOnly: true,
			Path:     "/",
			Secure:   true,
			HTTPOnly: true,
			Expires:  now.Add(time.Hour).Unix(),
		}},
		ExpiresAt:   now.Add(time.Hour).Unix(),
		RefreshedAt: now.Unix(),
		CreatedAt:   now.Unix(),
		Binding:     "govsso",
		AuthAt:      now.Unix(),
		LoginPerson: true,
		EnrollCard:  true,
	})
	if err != nil {
		t.Fatal("seeding the card owner login failed")
	}
	if err := st.SetCardState(serviceName, store.CardState{
		Owner: code, State: "eligible", Stop: "",
	}); err != nil {
		t.Fatal("seeding the eligible card state failed")
	}
	seedStoredCardPIN(t, st, cardLoopPIN)
}

func seedStoredCardPIN(t *testing.T, st *store.Store, pin string) {
	t.Helper()
	now := time.Now().Unix()
	if _, err := st.AdminHash(); errors.Is(err, store.ErrNotFound) {
		if _, err := st.InitAdminHashWithKey(e2eAdminHash, e2eAdminPassword, 1000, now, nil); err != nil {
			t.Fatalf("InitAdminHashWithKey: %v", err)
		}
	}
	keys := store.NewKeyring(st, time.Now, 1000, func(_, password string) bool {
		return password == e2eAdminPassword
	})
	if res := keys.Unlock(e2eAdminPassword); res.Status != store.UnlockUnlocked {
		t.Fatalf("seeding keyring unlock = %q", res.Status)
	}
	cipher, err := keys.EncryptCardPIN([]byte(pin))
	if err != nil {
		t.Fatalf("EncryptCardPIN: %v", err)
	}
	if err := st.SetCardPIN(cipher, now); err != nil {
		t.Fatalf("SetCardPIN: %v", err)
	}
}

func unlockCardTestKeys(t *testing.T, st *store.Store, now func() time.Time) *store.Keyring {
	t.Helper()
	keys := store.NewKeyring(st, now, 1000, func(_, password string) bool {
		return password == e2eAdminPassword
	})
	if res := keys.Unlock(e2eAdminPassword); res.Status != store.UnlockUnlocked {
		t.Fatalf("unlocking the card test keyring = %q", res.Status)
	}
	return keys
}

func cardDaemonDeps(p *fakeportal.Portal, logs io.Writer, onStore func(*store.Store)) deps {
	return deps{
		services: func() []service.Provider {
			return []service.Provider{health.New(health.Options{Origin: p.URL})}
		},
		policies: service.Compile,
		core: func(o *tara.Options) {
			o.Clock = p.Clock
			o.Transport = p.Transport()
			o.TARABase = p.TARAURL
			o.GovSSOHost = "govsso.test"
			o.AllowInsecureHTTP = true
			if onStore != nil {
				onStore(o.Store)
			}
		},
		clock:          p.Clock,
		unlockPassword: e2eAdminPassword,
		keyIterations:  1000,
		logger:         slog.New(slog.NewTextHandler(logs, nil)),
	}
}

func waitCardCondition(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(fakeportal.WaitLimit)
	for {
		if cond() {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatal("the card condition did not become true within the real-time wait limit")
		}
		time.Sleep(time.Millisecond)
	}
}

func cardLoopAuditRows(t *testing.T, st *store.Store) []store.AuditRow {
	t.Helper()
	rows, err := st.AuditList(0, 200)
	if err != nil {
		t.Fatal("reading the audit rows failed")
	}
	var out []store.AuditRow
	for _, r := range rows {
		if r.Kind == "admin" && r.Agent == "card" {
			out = append(out, r)
		}
	}
	return out
}

// --- unit fakes for the scanner ---

type fakeCardAttemptKey struct {
	service string
	id      string
}

type fakeLoopCard struct {
	mu              sync.Mutex
	attemptOutcomes map[fakeCardAttemptKey][]string
	lockedFlag      bool
	busyFlag        bool
}

// recordAttempt records one signer outcome for an exact attempt.
func (c *fakeLoopCard) recordAttempt(service, id, kind string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.attemptOutcomes == nil {
		c.attemptOutcomes = make(map[fakeCardAttemptKey][]string)
	}
	key := fakeCardAttemptKey{service: service, id: id}
	c.attemptOutcomes[key] = append(c.attemptOutcomes[key], kind)
}

func (c *fakeLoopCard) outcomeFor(service, id string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	list := c.attemptOutcomes[fakeCardAttemptKey{service: service, id: id}]
	if len(list) == 0 {
		return "", false
	}
	return list[len(list)-1], true
}

func (c *fakeLoopCard) locked() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lockedFlag
}

func (c *fakeLoopCard) busy() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.busyFlag
}

func (c *fakeLoopCard) setLocked(v bool) {
	c.mu.Lock()
	c.lockedFlag = v
	c.mu.Unlock()
}

func (c *fakeLoopCard) setBusy(v bool) {
	c.mu.Lock()
	c.busyFlag = v
	c.mu.Unlock()
}

type fakeCardBeginCall struct {
	service string
	opt     tara.LoginOptions
	at      time.Time
	id      string
}

type fakeCardOtherSign struct {
	service string
	id      string
	kind    string
}

type fakeCardGuardCall struct {
	service   string
	attemptID string
	stop      string
}

type fakeCardBroker struct {
	mu          sync.Mutex
	order       []string
	statuses    map[string]tara.Status
	views       map[string]tara.LoginView
	calls       []fakeCardBeginCall
	auto        map[string]string
	signOutcome map[string]string
	otherSigns  []fakeCardOtherSign
	holdViews   map[string]bool
	guardFn     func(service, attemptID, stop string) (bool, error)
	guardCalls  []fakeCardGuardCall
	card        *fakeLoopCard
	clock       tara.Clock
}

func newFakeCardBroker(clock tara.Clock, names ...string) *fakeCardBroker {
	b := &fakeCardBroker{
		statuses:    make(map[string]tara.Status, len(names)),
		views:       make(map[string]tara.LoginView),
		auto:        make(map[string]string),
		signOutcome: make(map[string]string),
		holdViews:   make(map[string]bool),
		clock:       clock,
	}
	for _, name := range names {
		b.order = append(b.order, name)
		b.statuses[name] = tara.Status{
			Service: name, Title: name, State: tara.StateNotConnected,
			Reason: "expired", CardEligible: true,
		}
	}
	return b
}

func (b *fakeCardBroker) setStatus(name string, mutate func(*tara.Status)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	st := b.statuses[name]
	st.Service = name
	mutate(&st)
	b.statuses[name] = st
}

func (b *fakeCardBroker) setAuto(name, state string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.auto[name] = state
}

func (b *fakeCardBroker) setSignOutcome(name, kind string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.signOutcome[name] = kind
}

func (b *fakeCardBroker) addOtherSign(service, id, kind string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.otherSigns = append(b.otherSigns, fakeCardOtherSign{service: service, id: id, kind: kind})
}

func (b *fakeCardBroker) holdView(name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.holdViews[name] = true
}

func (b *fakeCardBroker) setViewState(name, state string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	v := b.views[name]
	v.State = state
	b.views[name] = v
}

func (b *fakeCardBroker) setGuard(fn func(service, attemptID, stop string) (bool, error)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.guardFn = fn
}

func (b *fakeCardBroker) GuardAutomaticCardStop(service, attemptID, stop string) (bool, error) {
	b.mu.Lock()
	b.guardCalls = append(b.guardCalls, fakeCardGuardCall{service: service, attemptID: attemptID, stop: stop})
	fn := b.guardFn
	b.mu.Unlock()
	applied := true
	var err error
	if fn != nil {
		applied, err = fn(service, attemptID, stop)
	}
	if err == nil && applied {
		b.mu.Lock()
		if st, ok := b.statuses[service]; ok {
			st.CardEligible = false
			st.CardStop = stop
			b.statuses[service] = st
		}
		b.mu.Unlock()
	}
	return applied, err
}

func (b *fakeCardBroker) guardCallsSnapshot() []fakeCardGuardCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]fakeCardGuardCall(nil), b.guardCalls...)
}

func (b *fakeCardBroker) Statuses() []tara.Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]tara.Status, 0, len(b.order))
	for _, name := range b.order {
		if st, ok := b.statuses[name]; ok {
			out = append(out, st)
		}
	}
	return out
}

func (b *fakeCardBroker) BeginLogin(service string, opt tara.LoginOptions) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	id := fmt.Sprintf("fake-attempt-%d", len(b.calls)+1)
	now := b.clock.Now()
	b.calls = append(b.calls, fakeCardBeginCall{service: service, opt: opt, at: now, id: id})
	if b.card != nil {
		if kind := b.signOutcome[service]; kind != "" {
			b.card.recordAttempt(service, id, kind)
		}
		for _, o := range b.otherSigns {
			b.card.recordAttempt(o.service, o.id, o.kind)
		}
	}
	state := b.auto[service]
	if state == "" {
		state = "done"
	}
	viewState := state
	if b.holdViews[service] {
		viewState = "pending"
	}
	b.views[service] = tara.LoginView{
		AttemptID: id,
		Binding:   "govsso",
		Provider:  "govsso",
		Method:    tara.LoginIDCard,
		State:     viewState,
		Deadline:  now.Add(tara.LoginTimeout),
		Source:    opt.Source,
	}
	if state == "done" && viewState == "done" {
		st := b.statuses[service]
		st.State = tara.StateConnected
		st.Reason = ""
		st.CardEligible = false
		b.statuses[service] = st
	}
	return id, nil
}

func (b *fakeCardBroker) Login(service string) tara.LoginView {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.views[service]
}

func (b *fakeCardBroker) callsSnapshot() []fakeCardBeginCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]fakeCardBeginCall(nil), b.calls...)
}

func waitParkedDeadline(t *testing.T, clock *fakeportal.FakeClock, want int) time.Time {
	t.Helper()
	deadline := time.Now().Add(fakeportal.WaitLimit)
	for {
		if ds := clock.PendingDeadlines(); len(ds) >= want {
			return ds[len(ds)-1]
		}
		if !time.Now().Before(deadline) {
			t.Fatal("the card loop did not park its next timer within the real-time wait limit")
		}
		sig := clock.NextWaiterSignal()
		if ds := clock.PendingDeadlines(); len(ds) >= want {
			return ds[len(ds)-1]
		}
		select {
		case <-sig:
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func newTestCardLoop(t *testing.T, clock tara.Clock, broker cardBroker, card cardLoopCard,
	services ...string) (*cardLoop, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal("opening the test store failed")
	}
	t.Cleanup(func() { _ = st.Close() })
	l := newTestCardLoopWithStore(t, clock, broker, card, st, services...)
	return l, st
}

func newTestCardLoopWithStore(t *testing.T, clock tara.Clock, broker cardBroker, card cardLoopCard,
	st *store.Store, services ...string) *cardLoop {
	t.Helper()
	if fb, ok := broker.(*fakeCardBroker); ok {
		fb.mu.Lock()
		fb.card = card.(*fakeLoopCard)
		fb.mu.Unlock()
	}
	l, err := newCardLoop(cardLoopOptions{
		broker:   broker,
		store:    st,
		clock:    clock,
		logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		services: services,
		card:     card,
	})
	if err != nil {
		t.Fatal("building the card loop failed")
	}
	t.Cleanup(func() { l.stop() })
	return l
}

// openOwnerSessionStore seeds an enabled service with an enrolled owner and a
// live session: the newer owner state a stale card stop must not delete.
func openOwnerSessionStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal("opening the test store failed")
	}
	t.Cleanup(func() { _ = st.Close() })
	unlockDaemonStore(t, st)
	if err := st.SetServiceEnabled("health", true, nil); err != nil {
		t.Fatal("seeding the enabled service failed")
	}
	err = st.SaveLogin(store.Principal{ID: cardLoopPersonCode, Name: cardLoopPersonName}, store.Session{
		Service:   "health",
		UserAgent: tara.DefaultUserAgent,
		Cookies: []store.Cookie{{
			Name:     "__Host-SESSION",
			Value:    "synthetic-session",
			Domain:   "portal.test",
			HostOnly: true,
			Path:     "/",
			Secure:   true,
			HTTPOnly: true,
			Expires:  cardLoopStart.Add(time.Hour).Unix(),
		}},
		ExpiresAt:   cardLoopStart.Add(time.Hour).Unix(),
		RefreshedAt: cardLoopStart.Unix(),
		CreatedAt:   cardLoopStart.Unix(),
		Binding:     "govsso",
		AuthAt:      cardLoopStart.Unix(),
		LoginPerson: true,
		EnrollCard:  true,
	})
	if err != nil {
		t.Fatal("seeding the enrolled owner login failed")
	}
	return st
}

// --- the listed tests ---

func TestCardLoopStartsLogin(t *testing.T) {
	key, certDER, keyDER := newCardLoopTestKey(t)
	_ = key
	p := fakeportal.New(t)
	p.TARAURL = "https://tara.ria.ee"
	p.AddPerson(cardLoopPersonCode, cardLoopPersonName)
	p.SetCard(cardLoopPersonCode, certDER)

	dir := seedDir(t, func(st *store.Store) {
		seedCardEligibleService(t, st, "health", cardLoopPersonCode, cardLoopPersonName, p.Clock.Now())
	})
	callsPath := writeFakeCardHelperConfig(t, dir, "success", certDER, keyDER)
	helper := fakeCardHelperPath(t)

	var liveStore *store.Store
	var logs syncLogBuffer
	d := cardDaemonDeps(p, &logs, func(st *store.Store) { liveStore = st })
	cfg := Config{
		StateDir:      dir,
		MCPAddr:       "127.0.0.1:0",
		DashboardAddr: "127.0.0.1:0",
		CardHelper:    helper,
		CardServices:  []string{"health"},
	}
	h := startRun(t, cfg, d)
	h.waitReady(t)

	waitCardCondition(t, func() bool {
		if liveStore == nil || fakeCardHelperCallCount(callsPath) != 1 {
			return false
		}
		cs, err := liveStore.CardState("health")
		if err != nil || cs.State != "enrolled" || cs.Stop != "" {
			return false
		}
		if cs.Owner != cardLoopPersonCode {
			return false
		}
		_, err = liveStore.LoadSession("health")
		return err == nil
	})
	// The scanner polls an in-flight attempt on the injected clock, so one
	// poll interval must pass before it records the completed outcome.
	p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool {
		return len(cardLoopAuditRows(t, liveStore)) == 1
	})

	if got := fakeCardHelperCallCount(callsPath); got != 1 {
		t.Errorf("the helper ran %d time(s) for the one eligible expiry, want 1", got)
	}
	rows := cardLoopAuditRows(t, liveStore)
	if len(rows) != 1 {
		t.Fatalf("the card loop wrote %d audit row(s), want 1", len(rows))
	}
	row := rows[0]
	if row.Service != "health" || row.Tool != "card-login" || row.Outcome != "ok" ||
		row.RequestedActor != "" || row.VerifiedActor != "" {
		t.Error("the card audit row does not carry the fixed admin/card/health/card-login/ok fields")
	}
	// A fresh connected session is skipped rather than retried.
	p.Clock.Advance(5 * time.Minute)
	fakeportal.Never(t, func() bool { return fakeCardHelperCallCount(callsPath) != 1 })

	if err := h.stop(t); err != nil {
		t.Fatalf("the daemon returned an error after stop: %v", err)
	}
	logText := logs.String()
	for _, want := range []string{`msg="card login"`, "service=health", "reason=ok"} {
		if !strings.Contains(logText, want) {
			t.Errorf("the card loop log does not contain %q", want)
		}
	}
	if strings.Contains(logText, cardLoopPersonCode) {
		t.Error("the card loop log carries the personal code")
	}
	if strings.Contains(logText, base64.StdEncoding.EncodeToString(certDER)) ||
		strings.Contains(logText, base64.StdEncoding.EncodeToString(keyDER)) {
		t.Error("the card loop log carries card key material")
	}
}

func TestCardLoopSkipsWhenLocked(t *testing.T) {
	t.Run("locked covers all services and staggers them", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(cardLoopStart)
		card := &fakeLoopCard{lockedFlag: true}
		broker := newFakeCardBroker(clock, "one", "two")
		l, _ := newTestCardLoop(t, clock, broker, card, "one", "two")
		l.start()

		got := waitParkedDeadline(t, clock, 1)
		if !got.Equal(cardLoopStart.Add(time.Minute)) {
			t.Error("the card loop did not park for the next one-minute scan")
		}
		if calls := broker.callsSnapshot(); len(calls) != 0 {
			t.Fatalf("a locked card loop made %d login attempt(s) across services, want none", len(calls))
		}

		card.setLocked(false)
		clock.Advance(time.Minute)
		waitParkedDeadline(t, clock, 1)
		calls := broker.callsSnapshot()
		if len(calls) != 1 || calls[0].service != "one" {
			t.Fatalf("after unlocking the loop made %d attempt(s), want one for the first service", len(calls))
		}
		if calls[0].opt != (tara.LoginOptions{Source: tara.AutomaticCard}) {
			t.Error("the automatic login did not pass the AutomaticCard source with no extra inputs")
		}
		// The second eligible service waits for the next one-minute tick.
		clock.Advance(time.Minute)
		waitParkedDeadline(t, clock, 1)
		calls = broker.callsSnapshot()
		if len(calls) != 2 || calls[1].service != "two" {
			t.Fatalf("after the second tick the loop made %d attempt(s), want one for the second service", len(calls))
		}
		if gap := calls[1].at.Sub(calls[0].at); gap != time.Minute {
			t.Errorf("the staggered services started %v apart, want exactly one minute", gap)
		}
	})

	cases := []struct {
		name  string
		setup func(*fakeCardBroker, *fakeLoopCard)
		clear func(*fakeCardBroker, *fakeLoopCard)
	}{
		{
			name: "disabled",
			setup: func(b *fakeCardBroker, _ *fakeLoopCard) {
				b.setStatus("health", func(st *tara.Status) {
					st.State = tara.StateDisabled
					st.CardEligible = false
				})
			},
			clear: func(b *fakeCardBroker, _ *fakeLoopCard) {
				b.setStatus("health", func(st *tara.Status) {
					st.State = tara.StateNotConnected
					st.CardEligible = true
				})
			},
		},
		{
			name: "recovering",
			setup: func(b *fakeCardBroker, _ *fakeLoopCard) {
				b.setStatus("health", func(st *tara.Status) {
					st.State = tara.StateRecovering
					st.CardEligible = false
				})
			},
			clear: func(b *fakeCardBroker, _ *fakeLoopCard) {
				b.setStatus("health", func(st *tara.Status) {
					st.State = tara.StateNotConnected
					st.CardEligible = true
				})
			},
		},
		{
			name: "suspended",
			setup: func(b *fakeCardBroker, _ *fakeLoopCard) {
				b.setStatus("health", func(st *tara.Status) {
					st.State = tara.StateNotConnected
					st.CardEligible = false
					st.CardStop = "wrong_pin"
				})
			},
			clear: func(b *fakeCardBroker, _ *fakeLoopCard) {
				b.setStatus("health", func(st *tara.Status) {
					st.CardEligible = true
					st.CardStop = ""
				})
			},
		},
		{
			name: "fresh",
			setup: func(b *fakeCardBroker, _ *fakeLoopCard) {
				b.setStatus("health", func(st *tara.Status) {
					st.State = tara.StateConnected
					st.CardEligible = false
				})
			},
			clear: func(b *fakeCardBroker, _ *fakeLoopCard) {
				b.setStatus("health", func(st *tara.Status) {
					st.State = tara.StateNotConnected
					st.CardEligible = true
				})
			},
		},
		{
			name: "busy guard",
			setup: func(_ *fakeCardBroker, c *fakeLoopCard) {
				c.setBusy(true)
			},
			clear: func(_ *fakeCardBroker, c *fakeLoopCard) {
				c.setBusy(false)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clock := fakeportal.NewFakeClock(cardLoopStart)
			card := &fakeLoopCard{}
			broker := newFakeCardBroker(clock, "health")
			tc.setup(broker, card)
			l, _ := newTestCardLoop(t, clock, broker, card, "health")
			l.start()

			waitParkedDeadline(t, clock, 1)
			if calls := broker.callsSnapshot(); len(calls) != 0 {
				t.Fatalf("the %s case made %d login attempt(s), want none", tc.name, len(calls))
			}

			tc.clear(broker, card)
			clock.Advance(time.Minute)
			waitCardCondition(t, func() bool { return len(broker.callsSnapshot()) == 1 })
			waitParkedDeadline(t, clock, 1)
		})
	}

	t.Run("busy while another service logs in", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(cardLoopStart)
		card := &fakeLoopCard{}
		broker := newFakeCardBroker(clock, "health", "other")
		broker.setStatus("other", func(st *tara.Status) {
			st.State = tara.StateLoggingIn
			st.CardEligible = false
		})
		l, _ := newTestCardLoop(t, clock, broker, card, "health")
		l.start()

		waitParkedDeadline(t, clock, 1)
		if calls := broker.callsSnapshot(); len(calls) != 0 {
			t.Fatalf("the busy case made %d login attempt(s), want none", len(calls))
		}
		broker.setStatus("other", func(st *tara.Status) {
			st.State = tara.StateConnected
		})
		clock.Advance(time.Minute)
		waitCardCondition(t, func() bool { return len(broker.callsSnapshot()) == 1 })
		if got := broker.callsSnapshot()[0].service; got != "health" {
			t.Errorf("the loop attempted %q, want the eligible health service", got)
		}
	})
}

func TestCardLoopStopsOnWrongPin(t *testing.T) {
	_, certDER, keyDER := newCardLoopTestKey(t)
	p := fakeportal.New(t)
	p.TARAURL = "https://tara.ria.ee"
	p.AddPerson(cardLoopPersonCode, cardLoopPersonName)
	p.SetCard(cardLoopPersonCode, certDER)

	dir := seedDir(t, func(st *store.Store) {
		seedCardEligibleService(t, st, "health", cardLoopPersonCode, cardLoopPersonName, p.Clock.Now())
	})
	callsPath := writeFakeCardHelperConfig(t, dir, "wrong_pin", certDER, keyDER)
	helper := fakeCardHelperPath(t)
	lockPath := filepath.Join(dir, "card.lock")

	var firstStore *store.Store
	var firstLogs syncLogBuffer
	cfg := Config{
		StateDir:      dir,
		MCPAddr:       "127.0.0.1:0",
		DashboardAddr: "127.0.0.1:0",
		CardHelper:    helper,
		CardServices:  []string{"health"},
	}
	h := startRun(t, cfg, cardDaemonDeps(p, &firstLogs, func(st *store.Store) { firstStore = st }))
	h.waitReady(t)

	waitCardCondition(t, func() bool {
		return firstStore != nil && fakeCardHelperCallCount(callsPath) == 1
	})
	p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool {
		cs, err := firstStore.CardState("health")
		if err != nil || cs.State != "suspended" || cs.Stop != "wrong_pin" ||
			cs.Owner != cardLoopPersonCode {
			return false
		}
		rows := cardLoopAuditRows(t, firstStore)
		if len(rows) != 1 {
			return false
		}
		r := rows[0]
		return r.Service == "health" && r.Tool == "card-login" && r.Outcome == "wrong_pin"
	})
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatal("the wrong-PIN helper did not leave the durable card lock file")
	}
	if _, present, err := firstStore.CardPIN(); err != nil || present {
		t.Fatalf("the wrong stored PIN was not deleted: present=%v err=%v", present, err)
	}
	if err := h.stop(t); err != nil {
		t.Fatalf("the daemon returned an error after stop: %v", err)
	}
	logText := firstLogs.String()
	for _, want := range []string{`msg="card login"`, "service=health", "reason=wrong_pin"} {
		if !strings.Contains(logText, want) {
			t.Errorf("the card loop log does not contain %q", want)
		}
	}
	if strings.Contains(logText, cardLoopPersonCode) {
		t.Error("the card loop log carries the personal code")
	}

	// Isolate the durable per-portal stop: clear the synthetic shared marker
	// and seed a usable encrypted PIN before the restart.
	if err := os.Remove(lockPath); err != nil {
		t.Fatalf("removing the synthetic shared card lock: %v", err)
	}
	restartStore, err := store.Open(dir)
	if err != nil {
		t.Fatalf("opening the store to seed a usable PIN: %v", err)
	}
	restartKeys := store.NewKeyring(restartStore, p.Clock.Now, 1000, func(_, password string) bool {
		return password == e2eAdminPassword
	})
	if res := restartKeys.Unlock(e2eAdminPassword); res.Status != store.UnlockUnlocked {
		restartStore.Close()
		t.Fatalf("unlocking the restart keyring = %q", res.Status)
	}
	cipher, err := restartKeys.EncryptCardPIN([]byte(cardLoopPIN))
	if err != nil {
		restartStore.Close()
		t.Fatalf("seeding a usable PIN after the stop: %v", err)
	}
	if err := restartStore.SetCardPIN(cipher, p.Clock.Now().Unix()); err != nil {
		restartStore.Close()
		t.Fatalf("storing the usable PIN after the stop: %v", err)
	}
	if err := restartStore.Close(); err != nil {
		t.Fatalf("closing the restart store: %v", err)
	}

	// A restart keeps the durable stop and starts no new automatic attempt.
	p.Clock.ClearWaiters()
	var secondStore *store.Store
	var secondLogs syncLogBuffer
	h2 := startRun(t, cfg, cardDaemonDeps(p, &secondLogs, func(st *store.Store) { secondStore = st }))
	h2.waitReady(t)
	waitParkedDeadline(t, p.Clock, 1)
	p.Clock.Advance(time.Minute)
	waitParkedDeadline(t, p.Clock, 1)

	if got := fakeCardHelperCallCount(callsPath); got != 1 {
		t.Fatalf("after a restart the helper ran %d time(s), want no retry while stopped", got)
	}
	cs, err := secondStore.CardState("health")
	if err != nil || cs.State != "suspended" || cs.Stop != "wrong_pin" {
		t.Fatal("the restart did not preserve the suspended wrong_pin state")
	}
	if rows := cardLoopAuditRows(t, secondStore); len(rows) != 1 {
		t.Fatalf("the restart wrote %d extra card audit row(s), want only the original", len(rows))
	}
	if err := h2.stop(t); err != nil {
		t.Fatalf("the restarted daemon returned an error after stop: %v", err)
	}
}

func TestCardLoopBacksOffOnUpstream(t *testing.T) {
	clock := fakeportal.NewFakeClock(cardLoopStart)
	card := &fakeLoopCard{}
	broker := newFakeCardBroker(clock, "health")
	broker.setAuto("health", "failed")
	l, st := newTestCardLoop(t, clock, broker, card, "health")
	l.start()

	waitParkedDeadline(t, clock, 1)
	if calls := broker.callsSnapshot(); len(calls) != 1 || !calls[0].at.Equal(cardLoopStart) {
		t.Fatalf("the initial scan made %d attempt(s), want one at the loop start", len(calls))
	}
	if calls := broker.callsSnapshot(); calls[0].opt != (tara.LoginOptions{Source: tara.AutomaticCard}) {
		t.Error("the backoff attempt did not use the AutomaticCard source only")
	}
	expectedNext := cardLoopStart.Add(time.Minute)
	if got := waitParkedDeadline(t, clock, 1); !got.Equal(expectedNext) {
		t.Fatalf("the next scan was scheduled %v after the start, want exactly one minute", got.Sub(cardLoopStart))
	}

	attemptMinutes := map[int]bool{0: true, 5: true, 15: true, 35: true, 75: true, 135: true, 195: true, 255: true}
	for minute := 1; minute <= 255; minute++ {
		clock.Advance(time.Minute)
		expectedNext = expectedNext.Add(time.Minute)
		if got := waitParkedDeadline(t, clock, 1); !got.Equal(expectedNext) {
			t.Fatalf("after minute %d the next scan moved to %v after the start, want the aligned minute %v",
				minute, got.Sub(cardLoopStart), expectedNext.Sub(cardLoopStart))
		}
		wantCalls := 0
		for m := 0; m <= minute; m++ {
			if attemptMinutes[m] {
				wantCalls++
			}
		}
		calls := broker.callsSnapshot()
		if len(calls) != wantCalls {
			t.Fatalf("after %d minute(s) the card loop made %d attempt(s), want %d", minute, len(calls), wantCalls)
		}
		if attemptMinutes[minute] {
			wantAt := cardLoopStart.Add(time.Duration(minute) * time.Minute)
			if got := calls[len(calls)-1].at; !got.Equal(wantAt) {
				t.Fatalf("the attempt after minute %d happened at %v after the start, want exactly %v",
					minute, got.Sub(cardLoopStart), wantAt.Sub(cardLoopStart))
			}
		}
	}

	rows := cardLoopAuditRows(t, st)
	if len(rows) != 8 {
		t.Fatalf("the card loop audited %d transient failure(s), want 8", len(rows))
	}
	for _, r := range rows {
		if r.Service != "health" || r.Tool != "card-login" || r.Outcome != "upstream_failure" ||
			r.RequestedActor != "" || r.VerifiedActor != "" {
			t.Error("a transient card audit row does not carry the fixed health/card-login/upstream_failure fields")
		}
	}
}

func TestCardLoopNotForOtherServices(t *testing.T) {
	t.Run("opt-out is never attempted", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(cardLoopStart)
		card := &fakeLoopCard{}
		broker := newFakeCardBroker(clock, "alpha", "beta")
		l, st := newTestCardLoop(t, clock, broker, card, "alpha")
		l.start()

		waitCardCondition(t, func() bool { return len(broker.callsSnapshot()) == 1 })
		waitParkedDeadline(t, clock, 1)
		calls := broker.callsSnapshot()
		if calls[0].service != "alpha" {
			t.Fatalf("the loop attempted %q, want only the opted-in service", calls[0].service)
		}
		for minute := 0; minute < 6; minute++ {
			clock.Advance(time.Minute)
			waitParkedDeadline(t, clock, 1)
		}
		for _, c := range broker.callsSnapshot() {
			if c.service != "alpha" {
				t.Fatalf("an automatic card login was attempted for the opted-out service %q", c.service)
			}
		}
		rows := cardLoopAuditRows(t, st)
		if len(rows) != 1 || rows[0].Service != "alpha" || rows[0].Outcome != "ok" {
			t.Fatalf("the audit has %d card row(s), want one ok row for the opted-in service", len(rows))
		}
	})

	t.Run("a real portal 500 backs off the opted-in service", func(t *testing.T) {
		_, certDER, keyDER := newCardLoopTestKey(t)
		p := fakeportal.New(t)
		p.TARAURL = "https://tara.ria.ee"
		p.AddPerson(cardLoopPersonCode, cardLoopPersonName)
		p.SetCard(cardLoopPersonCode, certDER)
		p.FailAlways(http.MethodGet, "/auth/init", http.StatusInternalServerError, "")

		dir := seedDir(t, func(st *store.Store) {
			seedCardEligibleService(t, st, "health", cardLoopPersonCode, cardLoopPersonName, p.Clock.Now())
		})
		callsPath := writeFakeCardHelperConfig(t, dir, "success", certDER, keyDER)
		helper := fakeCardHelperPath(t)
		var liveStore *store.Store
		var logs syncLogBuffer
		cfg := Config{
			StateDir:      dir,
			MCPAddr:       "127.0.0.1:0",
			DashboardAddr: "127.0.0.1:0",
			CardHelper:    helper,
			CardServices:  []string{"health"},
		}
		h := startRun(t, cfg, cardDaemonDeps(p, &logs, func(st *store.Store) { liveStore = st }))
		h.waitReady(t)

		waitCardCondition(t, func() bool {
			return liveStore != nil && cardLoopRequestCount(p, http.MethodGet, "/auth/init") >= 1
		})
		p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool {
			return liveStore != nil && len(cardLoopAuditRows(t, liveStore)) == 1
		})
		rows := cardLoopAuditRows(t, liveStore)
		if len(rows) != 1 || rows[0].Service != "health" || rows[0].Outcome != "upstream_failure" {
			t.Fatal("the HTTP 500 attempt was not audited as one fixed upstream_failure row")
		}
		if got := fakeCardHelperCallCount(callsPath); got != 0 {
			t.Fatalf("the helper ran %d time(s) for a portal 500, want 0", got)
		}
		if got := cardLoopRequestCount(p, http.MethodPost, "/auth/id/init"); got != 0 {
			t.Fatalf("the card init route was requested %d time(s) after a portal 500, want 0", got)
		}
		cs, err := liveStore.CardState("health")
		if err != nil || cs.State != "eligible" || cs.Stop != "" {
			t.Fatal("a transient portal 500 suspended the card service")
		}

		// The transient failure backs off and retries the same opted-in
		// service, still never calling the helper for a portal 500.
		p.Clock.AdvanceUntil(t, time.Minute, func() bool {
			return cardLoopRequestCount(p, http.MethodGet, "/auth/init") >= 2
		})
		if got := fakeCardHelperCallCount(callsPath); got != 0 {
			t.Fatalf("the helper ran %d time(s) while the portal kept answering 500, want 0", got)
		}
		if err := h.stop(t); err != nil {
			t.Fatalf("the daemon returned an error after stop: %v", err)
		}
	})
}

func TestCardLoopExactOutcomeAssociation(t *testing.T) {
	t.Run("unrelated success does not mask a stop", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(cardLoopStart)
		card := &fakeLoopCard{}
		broker := newFakeCardBroker(clock, "health")
		broker.setAuto("health", "failed")
		broker.setSignOutcome("health", "pin_file")
		broker.addOtherSign("other", "other-attempt", "ok")
		l, st := newTestCardLoop(t, clock, broker, card, "health")
		l.start()

		waitCardCondition(t, func() bool { return len(cardLoopAuditRows(t, st)) == 1 })
		waitParkedDeadline(t, clock, 1)
		calls := broker.callsSnapshot()
		if len(calls) != 1 {
			t.Fatalf("the loop made %d attempt(s), want 1", len(calls))
		}
		guards := broker.guardCallsSnapshot()
		if len(guards) != 1 || guards[0].service != "health" ||
			guards[0].attemptID != calls[0].id || guards[0].stop != "pin_file" {
			t.Fatal("an unrelated successful signature masked the pin_file stop of the exact attempt")
		}
		rows := cardLoopAuditRows(t, st)
		if len(rows) != 1 || rows[0].Outcome != "pin_file" {
			t.Fatal("the exact attempt was not audited with the pin_file stop")
		}
		for minute := 0; minute < 5; minute++ {
			clock.Advance(time.Minute)
			waitParkedDeadline(t, clock, 1)
		}
		if got := len(broker.callsSnapshot()); got != 1 {
			t.Fatalf("the stopped service was attempted %d time(s), want 1", got)
		}
	})

	t.Run("unrelated stop does not stop this attempt", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(cardLoopStart)
		card := &fakeLoopCard{}
		broker := newFakeCardBroker(clock, "health")
		broker.setAuto("health", "failed")
		broker.setSignOutcome("health", "retry")
		broker.addOtherSign("other", "other-attempt", "pin_file")
		l, st := newTestCardLoop(t, clock, broker, card, "health")
		l.start()

		waitCardCondition(t, func() bool { return len(cardLoopAuditRows(t, st)) == 1 })
		waitParkedDeadline(t, clock, 1)
		if guards := broker.guardCallsSnapshot(); len(guards) != 0 {
			t.Fatalf("the loop applied %d stop(s) from an unrelated attempt, want 0", len(guards))
		}
		rows := cardLoopAuditRows(t, st)
		if len(rows) != 1 || rows[0].Outcome != "upstream_failure" {
			t.Fatal("a retry outcome was not audited as a transient upstream_failure")
		}
		for minute := 0; minute < 5; minute++ {
			clock.Advance(time.Minute)
			waitParkedDeadline(t, clock, 1)
		}
		if got := len(broker.callsSnapshot()); got != 2 {
			t.Fatalf("the transient attempt was retried %d time(s) in total, want 2", got)
		}
		if guards := broker.guardCallsSnapshot(); len(guards) != 0 {
			t.Fatal("the unrelated stop was applied after the retry, want none")
		}
	})
}

func TestCardLoopStopLeavesNewerOwnerSession(t *testing.T) {
	st := openOwnerSessionStore(t)
	clock := fakeportal.NewFakeClock(cardLoopStart)
	card := &fakeLoopCard{}
	broker := newFakeCardBroker(clock, "health")
	broker.setAuto("health", "failed")
	broker.setSignOutcome("health", "pin_file")
	broker.setGuard(func(service, attemptID, stop string) (bool, error) { return false, nil })
	l := newTestCardLoopWithStore(t, clock, broker, card, st, "health")
	l.start()

	waitCardCondition(t, func() bool { return len(cardLoopAuditRows(t, st)) == 1 })
	waitParkedDeadline(t, clock, 1)
	guards := broker.guardCallsSnapshot()
	if len(guards) != 1 || guards[0].stop != "pin_file" {
		t.Fatal("the stale card stop did not go through the guarded attempt check")
	}
	if _, err := st.LoadSession("health"); err != nil {
		t.Fatal("the stale card stop deleted a newer owner session")
	}
	cs, err := st.CardState("health")
	if err != nil || cs.State != "enrolled" || cs.Stop != "" || cs.Owner != cardLoopPersonCode {
		t.Fatal("the stale card stop changed the newer owner's enrolled card state")
	}
}

func TestCardLoopRetainsStopWhenPersistenceFails(t *testing.T) {
	clock := fakeportal.NewFakeClock(cardLoopStart)
	card := &fakeLoopCard{}
	broker := newFakeCardBroker(clock, "health")
	broker.setAuto("health", "failed")
	broker.setSignOutcome("health", "pin_file")
	persistCalls := 0
	broker.setGuard(func(service, attemptID, stop string) (bool, error) {
		persistCalls++
		if persistCalls == 1 {
			return false, errors.New("storage unavailable")
		}
		return true, nil
	})
	l, st := newTestCardLoop(t, clock, broker, card, "health")
	l.start()

	waitCardCondition(t, func() bool { return len(cardLoopAuditRows(t, st)) == 1 })
	waitParkedDeadline(t, clock, 1)
	guards := broker.guardCallsSnapshot()
	if len(guards) != 1 || guards[0].stop != "pin_file" {
		t.Fatal("the terminal pin_file stop was not attempted")
	}
	clock.Advance(time.Minute)
	waitParkedDeadline(t, clock, 1)
	if got := len(broker.guardCallsSnapshot()); got != 2 {
		t.Fatalf("persistence was retried %d time(s) in total, want 2", got)
	}
	if got := len(broker.callsSnapshot()); got != 1 {
		t.Fatalf("a second login started while the terminal stop persistence was pending (%d attempts)", got)
	}
	for minute := 2; minute <= 5; minute++ {
		clock.Advance(time.Minute)
		waitParkedDeadline(t, clock, 1)
	}
	if got := len(broker.callsSnapshot()); got != 1 {
		t.Fatalf("after five minutes the stopped service started %d login attempt(s), want only 1", got)
	}
	if got := len(broker.guardCallsSnapshot()); got != 2 {
		t.Fatalf("persistence was retried %d time(s) after it succeeded, want 2", got)
	}
	rows := cardLoopAuditRows(t, st)
	if len(rows) != 1 || rows[0].Outcome != "pin_file" {
		t.Fatal("the terminal stop attempt was not audited exactly once as pin_file")
	}
}

func TestCardLoopReconcilesStopOnShutdown(t *testing.T) {
	clock := fakeportal.NewFakeClock(cardLoopStart)
	card := &fakeLoopCard{}
	broker := newFakeCardBroker(clock, "health")
	broker.setAuto("health", "failed")
	broker.setSignOutcome("health", "pin_file")
	broker.holdView("health")
	l, st := newTestCardLoop(t, clock, broker, card, "health")
	l.start()

	waitParkedDeadline(t, clock, 1)
	// The core has completed the failed attempt, but the loop has not polled
	// it yet when shutdown begins.
	broker.setViewState("health", "failed")
	l.stop()
	calls := broker.callsSnapshot()
	if len(calls) != 1 {
		t.Fatalf("the loop made %d attempt(s), want 1", len(calls))
	}
	guards := broker.guardCallsSnapshot()
	if len(guards) != 1 || guards[0].service != "health" ||
		guards[0].attemptID != calls[0].id || guards[0].stop != "pin_file" {
		t.Fatal("shutdown lost the completed terminal stop instead of reconciling it")
	}
	rows := cardLoopAuditRows(t, st)
	if len(rows) != 1 || rows[0].Outcome != "pin_file" {
		t.Fatal("shutdown recorded cancellation instead of the completed pin_file stop")
	}
}

func TestCardLoopRetriesPendingStopOnShutdown(t *testing.T) {
	clock := fakeportal.NewFakeClock(cardLoopStart)
	card := &fakeLoopCard{}
	broker := newFakeCardBroker(clock, "health")
	broker.setAuto("health", "failed")
	broker.setSignOutcome("health", "pin_file")
	persistCalls := 0
	broker.setGuard(func(service, attemptID, stop string) (bool, error) {
		persistCalls++
		if persistCalls == 1 {
			return false, errors.New("storage unavailable")
		}
		return true, nil
	})
	l, st := newTestCardLoop(t, clock, broker, card, "health")
	l.start()

	waitCardCondition(t, func() bool { return len(cardLoopAuditRows(t, st)) == 1 })
	waitParkedDeadline(t, clock, 1)
	l.stop()

	guards := broker.guardCallsSnapshot()
	if len(guards) != 2 {
		t.Fatalf("shutdown made %d guarded stop attempt(s) in total, want 2", len(guards))
	}
	rows := cardLoopAuditRows(t, st)
	if len(rows) != 1 || rows[0].Outcome != "pin_file" {
		t.Fatal("the pending pin_file stop was not audited exactly once")
	}
	status := broker.Statuses()[0]
	if status.CardEligible || status.CardStop != "pin_file" {
		t.Fatal("a transient persistence failure followed by shutdown lost the pin_file stop")
	}

	// A restarted scanner sees the durable stop and starts no new login.
	clock.ClearWaiters()
	l2, _ := newTestCardLoop(t, clock, broker, card, "health")
	l2.start()
	waitParkedDeadline(t, clock, 1)
	clock.Advance(time.Minute)
	waitParkedDeadline(t, clock, 1)
	if got := len(broker.callsSnapshot()); got != 1 {
		t.Fatalf("after a restart the stopped service started %d login attempt(s), want only 1", got)
	}
}

type raceCardSigner struct {
	*fakeLoopCard
	key       *ecdsa.PrivateKey
	cert      []byte
	started   chan struct{}
	release   chan struct{}
	firstDone chan struct{}

	mu    sync.Mutex
	calls int
}

func (s *raceCardSigner) Sign(ctx context.Context, origin, nonce string) ([]byte, []byte, error) {
	if ctx == nil {
		return nil, nil, errors.New("no context")
	}
	s.mu.Lock()
	s.calls++
	call := s.calls
	s.mu.Unlock()
	if call == 1 {
		close(s.started)
		<-s.release
		defer close(s.firstDone)
	}
	r, sv, err := ecdsa.Sign(rand.Reader, s.key, cardLoopDigest(origin, nonce))
	if err != nil {
		return nil, nil, err
	}
	sig := make([]byte, 96)
	r.FillBytes(sig[:48])
	sv.FillBytes(sig[48:])
	return append([]byte(nil), s.cert...), sig, nil
}

func TestOwnerWinsRace(t *testing.T) {
	key, certDER, _ := newCardLoopTestKey(t)
	p := fakeportal.New(t)
	p.TARAURL = "https://tara.ria.ee"
	p.AddPerson(cardLoopPersonCode, cardLoopPersonName)
	p.SetCard(cardLoopPersonCode, certDER)

	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal("opening the store failed")
	}
	t.Cleanup(func() { _ = st.Close() })
	unlockDaemonStore(t, st)
	seedCardEligibleService(t, st, "health", cardLoopPersonCode, cardLoopPersonName, p.Clock.Now())

	svc := health.New(health.Options{Origin: p.URL})
	policies := map[string]tara.Policy{"health": svc.Manifest().Policy}
	signer := &raceCardSigner{
		fakeLoopCard: &fakeLoopCard{},
		key:          key,
		cert:         certDER,
		started:      make(chan struct{}),
		release:      make(chan struct{}),
		firstDone:    make(chan struct{}),
	}
	core, err := tara.New(tara.Options{
		Store:             st,
		Services:          []tara.Service{svc},
		Policies:          policies,
		Clock:             p.Clock,
		Transport:         p.Transport(),
		TARABase:          p.TARAURL,
		GovSSOHost:        "govsso.test",
		AllowInsecureHTTP: true,
		Card:              signer,
		CardServices:      []string{"health"},
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal("building the core failed")
	}
	if err := core.Start(); err != nil {
		t.Fatal("starting the core failed")
	}
	t.Cleanup(core.Close)

	loop, err := newCardLoop(cardLoopOptions{
		broker:   core,
		store:    st,
		clock:    p.Clock,
		logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		services: []string{"health"},
		card:     signer,
	})
	if err != nil {
		t.Fatal("building the card loop failed")
	}
	t.Cleanup(loop.stop)
	loop.start()

	select {
	case <-signer.started:
	case <-time.After(fakeportal.WaitLimit):
		t.Fatal("the automatic card login did not reach the signer")
	}
	autoView := core.Login("health")
	if autoView.Source != tara.AutomaticCard || autoView.AttemptID == "" {
		t.Fatal("the active login is not the automatic card attempt")
	}
	autoID := autoView.AttemptID

	ownerID, err := core.BeginLogin("health", tara.LoginOptions{Method: tara.LoginIDCard})
	if err != nil || ownerID == "" {
		t.Fatal("the owner ID card login could not begin")
	}
	if ownerID == autoID {
		t.Fatal("the owner login reused the automatic attempt id")
	}
	waitCardCondition(t, func() bool {
		v := core.Login("health")
		return v.AttemptID == ownerID && v.State == "done" && v.Source == tara.Owner
	})
	if got := cardLoopRequestCount(p, http.MethodPost, "/auth/id/login"); got != 1 {
		t.Fatalf("the portal saw %d card proof post(s), want only the owner's one", got)
	}

	// Release the automatic proof after the owner already won: it is late and
	// must never be posted or published.
	close(signer.release)
	select {
	case <-signer.firstDone:
	case <-time.After(fakeportal.WaitLimit):
		t.Fatal("the late automatic card proof did not return")
	}
	fakeportal.Never(t, func() bool {
		return cardLoopRequestCount(p, http.MethodPost, "/auth/id/login") != 1
	})
	if v := core.Login("health"); v.AttemptID != ownerID || v.State != "done" || v.Source != tara.Owner {
		t.Fatal("the late automatic proof replaced or broke the owner's completed login")
	}

	p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool {
		return len(cardLoopAuditRows(t, st)) == 1
	})
	rows := cardLoopAuditRows(t, st)
	if len(rows) != 1 || rows[0].Service != "health" || rows[0].Tool != "card-login" ||
		rows[0].Outcome != "cancelled" {
		t.Fatal("the card loop did not audit the owner-replaced automatic attempt as cancelled")
	}
	if got := cardLoopRequestCount(p, http.MethodPost, "/auth/id/login"); got != 1 {
		t.Fatalf("after the late proof the portal saw %d card proof post(s), want 1", got)
	}
	status, err := core.Status("health")
	if err != nil || status.State != tara.StateConnected || status.Principal == nil ||
		status.Principal.ID != cardLoopPersonCode {
		t.Fatal("the owner's card login did not publish the connected session")
	}
	cs, err := st.CardState("health")
	if err != nil || cs.State != "enrolled" || cs.Stop != "" || cs.Owner != cardLoopPersonCode {
		t.Fatal("the owner's card login did not leave the enrolled card state")
	}
}

// TestCardLoopStartsAfterSwitchOn covers daemon startup with an empty
// -card-services flag, a compatible helper and nothing switched on; turning
// one portal's stored switch on makes the already-running loop reconnect
// without a restart.
func TestCardLoopStartsAfterSwitchOn(t *testing.T) {
	_, certDER, keyDER := newCardLoopTestKey(t)
	p := fakeportal.New(t)
	p.TARAURL = "https://tara.ria.ee"
	p.AddPerson(cardLoopPersonCode, cardLoopPersonName)
	p.SetCard(cardLoopPersonCode, certDER)

	dir := seedDir(t, func(st *store.Store) {
		seedCardEligibleService(t, st, "health", cardLoopPersonCode, cardLoopPersonName, p.Clock.Now())
		if on, err := st.CardEnabled("health"); err != nil || on {
			t.Fatal("the seeded service started with its dashboard card switch on")
		}
	})
	callsPath := writeFakeCardHelperConfig(t, dir, "success", certDER, keyDER)
	helper := fakeCardHelperPath(t)

	var liveStore *store.Store
	var logs syncLogBuffer
	cfg := Config{
		StateDir:      dir,
		MCPAddr:       "127.0.0.1:0",
		DashboardAddr: "127.0.0.1:0",
		CardHelper:    helper,
	}
	h := startRun(t, cfg, cardDaemonDeps(p, &logs, func(st *store.Store) { liveStore = st }))
	h.waitReady(t)
	started := p.Clock.Now()
	// The card loop's own parked deadline is one minute after start; waiting
	// for it means its first scan, with the switch still off, has finished.
	p.Clock.WaitTimer(t, started.Add(time.Minute), started.Add(time.Minute))
	if got := fakeCardHelperCallCount(callsPath); got != 0 {
		t.Fatalf("with nothing switched on the helper ran %d time(s), want 0", got)
	}

	if err := liveStore.SetCardEnabled("health", true, nil); err != nil {
		t.Fatalf("turning the portal switch on: %v", err)
	}
	p.Clock.AdvanceUntil(t, cardLoopScanStep, func() bool {
		return fakeCardHelperCallCount(callsPath) == 1
	})
	waitCardCondition(t, func() bool {
		cs, err := liveStore.CardState("health")
		if err != nil || cs.State != "enrolled" || cs.Owner != cardLoopPersonCode {
			return false
		}
		_, err = liveStore.LoadSession("health")
		return err == nil
	})
	p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool {
		return len(cardLoopAuditRows(t, liveStore)) == 1
	})
	if rows := cardLoopAuditRows(t, liveStore); len(rows) != 1 || rows[0].Outcome != "ok" {
		t.Fatal("the automatic reconnect after the runtime switch on was not audited as ok")
	}
	if err := h.stop(t); err != nil {
		t.Fatalf("the daemon returned an error after stop: %v", err)
	}
}

// TestCardGlobalLockNoStopSurvivesRestart covers the real durable card.lock
// marker seen by a fresh signer and a fresh core after a restart, for a portal
// with no per-portal stop of its own.
func TestCardGlobalLockNoStopSurvivesRestart(t *testing.T) {
	p := fakeportal.New(t)
	p.TARAURL = "https://tara.ria.ee"
	p.AddPerson(cardLoopPersonCode, cardLoopPersonName)
	dir := seedDir(t, func(st *store.Store) {
		seedCardEligibleService(t, st, "health", cardLoopPersonCode, cardLoopPersonName, p.Clock.Now())
		if err := st.SetCardEnabled("health", true, nil); err != nil {
			t.Fatal("turning the seeded switch on failed")
		}
	})
	if err := os.WriteFile(filepath.Join(dir, "card.lock"), []byte("tara-brokerd\n"), 0o600); err != nil {
		t.Fatalf("writing the durable card lock: %v", err)
	}
	helper := fakeCardHelperPath(t)
	providers := []service.Provider{health.New(health.Options{Origin: p.URL})}
	policies, err := service.Compile(providers)
	if err != nil {
		t.Fatalf("compiling policies: %v", err)
	}

	check := func() {
		st, err := store.Open(dir)
		if err != nil {
			t.Fatalf("opening the store: %v", err)
		}
		defer st.Close()
		keys := unlockCardTestKeys(t, st, p.Clock.Now)
		signer, err := newCardSigner(helper, dir, st, keys, p.Clock.Now)
		if err != nil {
			t.Fatalf("newCardSigner: %v", err)
		}
		core, err := tara.New(tara.Options{
			Store: st, Services: []tara.Service{providers[0]}, Policies: policies,
			Clock: p.Clock, Transport: p.Transport(), TARABase: p.TARAURL,
			GovSSOHost: "govsso.test", AllowInsecureHTTP: true,
			Card: signer, CardServices: nil,
		})
		if err != nil {
			t.Fatalf("tara.New: %v", err)
		}
		if err := core.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer core.Close()
		status, err := core.Status("health")
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if !status.CardLocked {
			t.Fatal("the global lock was not reported after the restart")
		}
		if status.CardStop != "" {
			t.Fatal("the global lock invented a per-portal stop")
		}
		if !status.CardAvailable || !status.CardOn {
			t.Fatal("the switched-on card portal is not available")
		}
	}
	check()
	check()
}

// TestCardOwnerTerminalFailureSuspendsAndLoopNoRetry covers a terminal owner
// card failure with no shared lock marker: the eligible portal is suspended
// before the failed attempt is exposed, and the background loop makes no
// second helper call before or after a restart.
func TestCardOwnerTerminalFailureSuspendsAndLoopNoRetry(t *testing.T) {
	_, certDER, keyDER := newCardLoopTestKey(t)
	p := fakeportal.New(t)
	p.TARAURL = "https://tara.ria.ee"
	p.AddPerson(cardLoopPersonCode, cardLoopPersonName)
	p.SetCard(cardLoopPersonCode, certDER)
	dir := seedDir(t, func(st *store.Store) {
		seedCardEligibleService(t, st, "health", cardLoopPersonCode, cardLoopPersonName, p.Clock.Now())
		if err := st.SetCardEnabled("health", true, nil); err != nil {
			t.Fatal("turning the stored switch on failed")
		}
	})
	callsPath := writeFakeCardHelperConfig(t, dir, "pin_tries_low", certDER, keyDER)
	helper := fakeCardHelperPath(t)
	lockPath := filepath.Join(dir, "card.lock")
	providers := []service.Provider{health.New(health.Options{Origin: p.URL})}
	policies, err := service.Compile(providers)
	if err != nil {
		t.Fatalf("compiling policies: %v", err)
	}
	open := func(t *testing.T) (*tara.Core, *store.Store, *cardSigner, *cardLoop) {
		t.Helper()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		keys := unlockCardTestKeys(t, st, p.Clock.Now)
		signer, err := newCardSigner(helper, dir, st, keys, p.Clock.Now)
		if err != nil {
			st.Close()
			t.Fatalf("newCardSigner: %v", err)
		}
		core, err := tara.New(tara.Options{
			Store: st, Services: []tara.Service{providers[0]}, Policies: policies,
			Clock: p.Clock, Transport: p.Transport(), TARABase: p.TARAURL,
			GovSSOHost: "govsso.test", AllowInsecureHTTP: true,
			Card: signer, CardServices: nil,
		})
		if err != nil {
			st.Close()
			t.Fatalf("tara.New: %v", err)
		}
		if err := core.Start(); err != nil {
			core.Close()
			st.Close()
			t.Fatalf("Start: %v", err)
		}
		loop, err := newCardLoop(cardLoopOptions{
			broker: core, store: st, clock: p.Clock,
			logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
			services: []string{"health"}, card: signer,
		})
		if err != nil {
			core.Close()
			st.Close()
			t.Fatalf("newCardLoop: %v", err)
		}
		return core, st, signer, loop
	}

	core, st, _, loop := open(t)
	if _, err := core.BeginLogin("health", tara.LoginOptions{Method: tara.LoginIDCard}); err != nil {
		t.Fatalf("owner card login did not start: %v", err)
	}
	waitCardCondition(t, func() bool {
		v := core.Login("health")
		return v.State == "failed"
	})
	cs, err := st.CardState("health")
	if err != nil {
		t.Fatalf("CardState after owner failure: %v", err)
	}
	if cs.State != "suspended" || cs.Stop != "pin_tries_low" || cs.Owner != cardLoopPersonCode {
		t.Fatalf("owner terminal failure left state %q stop %q, want suspended pin_tries_low",
			cs.State, cs.Stop)
	}
	if cs.LastResult != "pin_tries_low" {
		t.Fatalf("owner terminal failure left last result %q, want pin_tries_low", cs.LastResult)
	}
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Fatal("the pre-VERIFY terminal failure created a shared lock marker")
	}
	if got := fakeCardHelperCallCount(callsPath); got != 1 {
		t.Fatalf("the owner attempt invoked the helper %d time(s), want 1", got)
	}
	loop.start()
	waitParkedDeadline(t, p.Clock, 1)
	p.Clock.Advance(time.Minute)
	waitParkedDeadline(t, p.Clock, 1)
	fakeportal.Never(t, func() bool { return fakeCardHelperCallCount(callsPath) != 1 })
	loop.stop()
	core.Close()
	if err := st.Close(); err != nil {
		t.Fatalf("closing store: %v", err)
	}

	p.Clock.ClearWaiters()
	core2, st2, _, loop2 := open(t)
	defer loop2.stop()
	defer core2.Close()
	defer st2.Close()
	cs2, err := st2.CardState("health")
	if err != nil {
		t.Fatalf("CardState after restart: %v", err)
	}
	if cs2.State != "suspended" || cs2.Stop != "pin_tries_low" {
		t.Fatal("the owner failure suspension did not survive a restart")
	}
	loop2.start()
	waitParkedDeadline(t, p.Clock, 1)
	p.Clock.Advance(time.Minute)
	waitParkedDeadline(t, p.Clock, 1)
	fakeportal.Never(t, func() bool { return fakeCardHelperCallCount(callsPath) != 1 })
	loop2.stop()
}

// TestCardLoopAutomaticLastResult covers the stored last result and time of an
// automatic success followed by a newer automatic failure, including a reopen,
// independently of the audit and the per-portal suspension.
func TestCardLoopAutomaticLastResult(t *testing.T) {
	_, certDER, keyDER := newCardLoopTestKey(t)
	p := fakeportal.New(t)
	p.TARAURL = "https://tara.ria.ee"
	p.AddPerson(cardLoopPersonCode, cardLoopPersonName)
	p.SetCard(cardLoopPersonCode, certDER)
	dir := seedDir(t, func(st *store.Store) {
		seedCardEligibleService(t, st, "health", cardLoopPersonCode, cardLoopPersonName, p.Clock.Now())
		if err := st.SetCardEnabled("health", true, nil); err != nil {
			t.Fatal("turning the stored switch on failed")
		}
	})
	callsPath := writeFakeCardHelperConfig(t, dir, "success", certDER, keyDER)
	helper := fakeCardHelperPath(t)
	providers := []service.Provider{health.New(health.Options{Origin: p.URL})}
	policies, err := service.Compile(providers)
	if err != nil {
		t.Fatalf("compiling policies: %v", err)
	}
	open := func(t *testing.T) (*tara.Core, *store.Store, *cardSigner, *cardLoop) {
		t.Helper()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		keys := unlockCardTestKeys(t, st, p.Clock.Now)
		signer, err := newCardSigner(helper, dir, st, keys, p.Clock.Now)
		if err != nil {
			st.Close()
			t.Fatalf("newCardSigner: %v", err)
		}
		core, err := tara.New(tara.Options{
			Store: st, Services: []tara.Service{providers[0]}, Policies: policies,
			Clock: p.Clock, Transport: p.Transport(), TARABase: p.TARAURL,
			GovSSOHost: "govsso.test", AllowInsecureHTTP: true,
			Card: signer, CardServices: nil,
		})
		if err != nil {
			st.Close()
			t.Fatalf("tara.New: %v", err)
		}
		if err := core.Start(); err != nil {
			core.Close()
			st.Close()
			t.Fatalf("Start: %v", err)
		}
		loop, err := newCardLoop(cardLoopOptions{
			broker: core, store: st, clock: p.Clock,
			logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
			services: []string{"health"}, card: signer,
		})
		if err != nil {
			core.Close()
			st.Close()
			t.Fatalf("newCardLoop: %v", err)
		}
		return core, st, signer, loop
	}

	core, st, _, loop := open(t)
	loop.start()
	waitCardCondition(t, func() bool { return fakeCardHelperCallCount(callsPath) == 1 })
	waitCardCondition(t, func() bool {
		cs, err := st.CardState("health")
		return err == nil && cs.State == "enrolled" && cs.LastResult == "ok" && cs.LastAt > 0
	})
	first, err := st.CardState("health")
	if err != nil {
		t.Fatalf("CardState after automatic success: %v", err)
	}
	loop.stop()
	core.Close()
	if err := st.Close(); err != nil {
		t.Fatalf("closing store after success: %v", err)
	}

	st2, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopening store after success: %v", err)
	}
	unlockCardTestKeys(t, st2, p.Clock.Now)
	if err := st2.SetCardState("health", store.CardState{
		Owner: cardLoopPersonCode, State: "eligible", Stop: "",
	}); err != nil {
		st2.Close()
		t.Fatalf("resetting eligible state: %v", err)
	}
	st2.Close()
	writeFakeCardHelperConfig(t, dir, "wrong_pin", certDER, keyDER)
	p.Clock.Advance(time.Minute)
	p.Clock.ClearWaiters()

	core2, st3, _, loop2 := open(t)
	loop2.start()
	waitCardCondition(t, func() bool { return fakeCardHelperCallCount(callsPath) == 2 })
	p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool {
		cs, err := st3.CardState("health")
		return err == nil && cs.State == "suspended" && cs.Stop == "wrong_pin" &&
			cs.LastResult == "wrong_pin"
	})
	second, err := st3.CardState("health")
	if err != nil {
		t.Fatalf("CardState after automatic failure: %v", err)
	}
	if second.LastAt <= first.LastAt {
		t.Fatalf("automatic failure time %d did not advance past success time %d", second.LastAt, first.LastAt)
	}
	loop2.stop()
	core2.Close()
	if err := st3.Close(); err != nil {
		t.Fatalf("closing store after failure: %v", err)
	}

	st4, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopening store after failure: %v", err)
	}
	defer st4.Close()
	after, err := st4.CardState("health")
	if err != nil {
		t.Fatalf("CardState after reopen: %v", err)
	}
	if after.LastResult != "wrong_pin" || after.LastAt != second.LastAt {
		t.Fatal("the automatic failure result did not survive a reopen")
	}
	if after.State != "suspended" || after.Stop != "wrong_pin" {
		t.Fatal("the automatic failure suspension did not survive a reopen")
	}
	if err := st4.SetCardEnabled("health", false, nil); err != nil {
		t.Fatalf("clearing the switch: %v", err)
	}
	cleared, err := st4.CardState("health")
	if err != nil {
		t.Fatalf("CardState after clearing the switch: %v", err)
	}
	if cleared.LastResult != "wrong_pin" || cleared.LastAt != second.LastAt {
		t.Fatal("clearing the suspension hid the automatic failure result")
	}
}
