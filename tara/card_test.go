package tara

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha512"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

const cardTestOrigin = "https://tara.ria.ee"

func syntheticCardIdentity(t *testing.T) (*ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generating synthetic P-384 key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "synthetic card"},
		NotBefore:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("creating synthetic certificate: %v", err)
	}
	return key, der
}

func cardTestDigest(origin, nonce string) [48]byte {
	o := sha512.Sum384([]byte(origin))
	n := sha512.Sum384([]byte(nonce))
	buf := make([]byte, 0, 96)
	buf = append(buf, o[:]...)
	buf = append(buf, n[:]...)
	return sha512.Sum384(buf)
}

func signCardRaw(key *ecdsa.PrivateKey, origin, nonce string) ([]byte, error) {
	digest := cardTestDigest(origin, nonce)
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return nil, err
	}
	raw := make([]byte, 96)
	rb := r.Bytes()
	sb := s.Bytes()
	if len(rb) > 48 || len(sb) > 48 {
		return nil, errors.New("signature exceeds P-384 width")
	}
	copy(raw[48-len(rb):48], rb)
	copy(raw[96-len(sb):], sb)
	return raw, nil
}

type testCardSigner struct {
	mu      sync.Mutex
	key     *ecdsa.PrivateKey
	cert    []byte
	calls   int
	origins []string
	nonces  []string
}

func (s *testCardSigner) Sign(ctx context.Context, origin, nonce string) ([]byte, []byte, error) {
	s.mu.Lock()
	s.calls++
	s.origins = append(s.origins, origin)
	s.nonces = append(s.nonces, nonce)
	s.mu.Unlock()
	if ctx == nil {
		return nil, nil, errors.New("no context")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	sig, err := signCardRaw(s.key, origin, nonce)
	if err != nil {
		return nil, nil, err
	}
	return append([]byte(nil), s.cert...), sig, nil
}

func (s *testCardSigner) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func (s *testCardSigner) lastOrigin() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.origins) == 0 {
		return ""
	}
	return s.origins[len(s.origins)-1]
}

func (s *testCardSigner) lastNonce() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.nonces) == 0 {
		return ""
	}
	return s.nonces[len(s.nonces)-1]
}

func cardPortal(t *testing.T) (*fakeportal.Portal, *testCardSigner) {
	t.Helper()
	p := fakeportal.New(t)
	p.TARAURL = cardTestOrigin
	p.AddPerson(registryOwnerCode, registryOwnerName)
	key, certDER := syntheticCardIdentity(t)
	p.SetCard(registryOwnerCode, certDER)
	return p, &testCardSigner{key: key, cert: certDER}
}

func newCardCore(t *testing.T, p *fakeportal.Portal, tweak func(*Options)) (*Core, *store.Store) {
	t.Helper()
	st := testStore(t)
	def := newTestService(p)
	opts := testCoreOptions(st, p, def)
	opts.Policies = testLoginPoliciesFor(def)
	if tweak != nil {
		tweak(&opts)
	}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	return c, st
}

func enableCardService(t *testing.T, c *Core) {
	t.Helper()
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("Enable returned an error: %v", err)
	}
}

func offerMethods(offers []authn.Offer) []authn.Method {
	methods := make([]authn.Method, 0, len(offers))
	for _, o := range offers {
		methods = append(methods, o.Method)
	}
	return methods
}

func TestIDCardLogin(t *testing.T) {
	p, signer := cardPortal(t)
	c, st := newCardCore(t, p, func(o *Options) {
		o.Card = signer
		o.CardServices = []string{runService}
	})
	enableCardService(t, c)

	id, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard})
	if err != nil || id == "" {
		t.Fatal("a local-card login could not begin")
	}
	if view := loginOf(c); view.Method != LoginIDCard || view.Source != Owner ||
		view.Surface != authn.SurfaceNone || view.Need != authn.InputNone {
		t.Fatal("the local-card attempt view does not carry the selected card offer")
	}
	fakeportal.Eventually(t, func() bool { return loginIsOver(loginOf(c).State) })
	view := loginOf(c)
	if view.State != loginStateDone || view.Error != "" {
		t.Fatalf("the card login ended in state %q with error %q, want done", view.State, view.Error)
	}
	if signer.count() != 1 {
		t.Fatalf("the card signer was called %d time(s), want exactly 1", signer.count())
	}
	if signer.lastOrigin() != cardTestOrigin {
		t.Fatal("the signer origin is not the configured TARA base")
	}
	if nonce := signer.lastNonce(); len(nonce) < 44 || len(nonce) > 128 {
		t.Fatal("the signer did not receive a bounded nonce")
	}
	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if status.State != StateConnected || status.Principal == nil || status.Principal.ID != registryOwnerCode {
		t.Fatal("the card login did not connect the verified principal")
	}
	if row, ok := storedRow(t, st); !ok || len(row.Cookies) == 0 {
		t.Fatal("the completed card login stored no session")
	}
}

func TestIDCardSignOnce(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"400", http.StatusBadRequest},
		{"403", http.StatusForbidden},
		{"500", http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, signer := cardPortal(t)
			p.FailNext(http.MethodPost, "/auth/id/login", tc.status, "")
			c, st := newCardCore(t, p, func(o *Options) {
				o.Card = signer
				o.CardServices = []string{runService}
			})
			enableCardService(t, c)
			if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard}); err != nil {
				t.Fatal("a local-card login could not begin")
			}
			fakeportal.Eventually(t, func() bool { return loginIsOver(loginOf(c).State) })
			if loginOf(c).State != loginStateFailed {
				t.Fatal("a refused card login did not fail")
			}
			if signer.count() != 1 {
				t.Fatalf("the card signer was called %d time(s), want 1", signer.count())
			}
			if got := countRequests(p, http.MethodPost, "/auth/id/init"); got != 1 {
				t.Fatalf("the card init was sent %d time(s), want 1", got)
			}
			if got := countRequests(p, http.MethodPost, "/auth/id/login"); got != 1 {
				t.Fatalf("the card login was sent %d time(s), want no retry", got)
			}
			if _, ok := storedRow(t, st); ok {
				t.Fatal("a refused card login stored a session")
			}
		})
	}
}

func TestIDCardNoSigner(t *testing.T) {
	checkMethods := func(t *testing.T, c *Core, want ...authn.Method) {
		t.Helper()
		st, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		if got := offerMethods(st.Offers); !reflect.DeepEqual(got, want) {
			t.Fatal("Status.Offers does not contain the expected methods")
		}
	}

	t.Run("no signer", func(t *testing.T) {
		p, _ := cardPortal(t)
		c, _ := newCardCore(t, p, func(o *Options) { o.CardServices = []string{runService} })
		enableCardService(t, c)
		checkMethods(t, c, authn.MethodSmartIDQR, authn.MethodMobileID)
	})

	t.Run("not configured", func(t *testing.T) {
		p, signer := cardPortal(t)
		c, _ := newCardCore(t, p, func(o *Options) { o.Card = signer })
		enableCardService(t, c)
		checkMethods(t, c, authn.MethodSmartIDQR, authn.MethodMobileID)
	})

	t.Run("other service", func(t *testing.T) {
		p, signer := cardPortal(t)
		c, _ := newCardCore(t, p, func(o *Options) {
			o.Card = signer
			o.CardServices = []string{"other"}
		})
		enableCardService(t, c)
		checkMethods(t, c, authn.MethodSmartIDQR, authn.MethodMobileID)
	})

	t.Run("disabled", func(t *testing.T) {
		p, signer := cardPortal(t)
		c, _ := newCardCore(t, p, func(o *Options) {
			o.Card = signer
			o.CardServices = []string{runService}
		})
		checkMethods(t, c, authn.MethodSmartIDQR, authn.MethodMobileID)
	})

	t.Run("ready", func(t *testing.T) {
		p, signer := cardPortal(t)
		c, _ := newCardCore(t, p, func(o *Options) {
			o.Card = signer
			o.CardServices = []string{runService}
		})
		enableCardService(t, c)
		checkMethods(t, c, authn.MethodSmartIDQR, authn.MethodMobileID, authn.MethodIDCard)
		st, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		var found bool
		for _, o := range st.Offers {
			if o.Method != authn.MethodIDCard {
				continue
			}
			found = true
			if o.Binding != "govsso" || o.Provider != "govsso" || o.Input != authn.InputNone ||
				o.Surface != authn.SurfaceNone || !o.LocalCard || o.StoredPush {
				t.Fatal("the visible card offer does not have the local-card shape")
			}
		}
		if !found {
			t.Fatal("the enabled configured service does not advertise the local-card offer")
		}
	})

	t.Run("provider has no card offer", func(t *testing.T) {
		p := fakeportal.New(t)
		p.TARAURL = cardTestOrigin
		key, certDER := syntheticCardIdentity(t)
		signer := &testCardSigner{key: key, cert: certDER}
		prov := snapshotProvider{id: "snap", offers: []authn.Offer{{
			Binding: "govsso", Provider: "snap",
			Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRLink,
		}}}
		binding := authn.Binding{
			Key:      "govsso",
			Provider: prov,
			Allowed:  []authn.Method{authn.MethodSmartIDQR},
			Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
				return authn.Start{}, nil
			},
			Finalize: func(context.Context, authn.PortalIO, authn.Proof) error { return nil },
		}
		st := testStore(t)
		def := newTestService(p)
		opts := testCoreOptions(st, p, def)
		opts.Policies = map[string]Policy{def.Name(): testLoginPolicy(binding)}
		opts.Card = signer
		opts.CardServices = []string{runService}
		c, err := New(opts)
		if err != nil {
			t.Fatalf("New returned an error: %v", err)
		}
		if err := c.Start(); err != nil {
			t.Fatalf("Start returned an error: %v", err)
		}
		t.Cleanup(c.Close)
		enableCardService(t, c)
		checkMethods(t, c, authn.MethodSmartIDQR)
	})
}

type cardInitSignalTransport struct {
	base http.RoundTripper
	done atomic.Bool
}

func (t *cardInitSignalTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(r)
	if r.Method == http.MethodPost && r.URL.Path == "/auth/id/init" {
		t.done.Store(true)
	}
	return resp, err
}

func TestIDCardCancelBeforeSign(t *testing.T) {
	p, signer := cardPortal(t)
	release := p.Hold(http.MethodPost, "/auth/id/init")
	t.Cleanup(release)
	tr := &cardInitSignalTransport{base: p.Transport()}
	c, _ := newCardCore(t, p, func(o *Options) {
		o.Card = signer
		o.CardServices = []string{runService}
		o.Transport = tr
	})
	enableCardService(t, c)

	if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard}); err != nil {
		t.Fatal("a local-card login could not begin")
	}
	p.WaitRequest(t, http.MethodPost, "/auth/id/init")
	c.CancelLogin(runService)
	fakeportal.Eventually(t, func() bool { return tr.done.Load() })
	c.Close()

	if signer.count() != 0 {
		t.Fatalf("a cancelled card login called the signer %d time(s), want 0", signer.count())
	}
	if got := countRequests(p, http.MethodPost, "/auth/id/login"); got != 0 {
		t.Fatalf("a cancelled card login posted %d proof request(s), want 0", got)
	}
}

type cardRedirectTransport struct {
	base     http.RoundTripper
	location string
}

func (t *cardRedirectTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodGet && r.URL.Hostname() == "tara.ria.ee" && r.URL.Path == "/auth/init" {
		h := http.Header{}
		h.Set("Location", t.location)
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     h,
			Body:       http.NoBody,
			Request:    r,
		}, nil
	}
	return t.base.RoundTrip(r)
}

func TestOriginPinned(t *testing.T) {
	for _, tc := range []struct {
		name     string
		location string
	}{
		{"another host", "https://evil.example/auth/init"},
		{"host suffix", "https://tara.ria.ee.evil.example/auth/init"},
		{"userinfo", "https://user@tara.ria.ee/auth/init"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, signer := cardPortal(t)
			tr := &cardRedirectTransport{base: p.Transport(), location: tc.location}
			c, st := newCardCore(t, p, func(o *Options) {
				o.Card = signer
				o.CardServices = []string{runService}
				o.Transport = tr
			})
			enableCardService(t, c)

			if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard}); err != nil {
				t.Fatal("a local-card login could not begin")
			}
			fakeportal.Eventually(t, func() bool { return loginIsOver(loginOf(c).State) })
			if loginOf(c).State != loginStateFailed {
				t.Fatal("a redirected card login was not refused")
			}
			if signer.count() != 0 {
				t.Fatalf("a redirected card login called the signer %d time(s), want 0", signer.count())
			}
			if got := countRequests(p, http.MethodPost, "/auth/id/init"); got != 0 {
				t.Fatalf("a redirected card login sent %d card init request(s), want 0", got)
			}
			if requestsToHost(p, "evil.example") || requestsToHost(p, "tara.ria.ee.evil.example") {
				t.Fatal("the card login sent a request to the substituted host")
			}
			if _, ok := storedRow(t, st); ok {
				t.Fatal("a redirected card login stored a session")
			}
		})
	}
}

func TestLoginBoundariesSeeOnlyPortalIO(t *testing.T) {
	p, signer := cardPortal(t)
	def := newTestService(p)
	base, ok := testGovssoBinding(def, true)
	if !ok {
		t.Fatal("the test service has no login start")
	}
	origPrepare, origFinalize := base.Prepare, base.Finalize
	prepareRuntime, finalizeRuntime := 0, 0
	base.Prepare = func(ctx context.Context, pio authn.PortalIO, offer authn.Offer) (authn.Start, error) {
		if rt, ok := pio.(authn.Runtime); ok {
			prepareRuntime++
			_, _ = rt.CardProof(ctx, strings.Repeat("A", 44))
		}
		return origPrepare(ctx, pio, offer)
	}
	base.Finalize = func(ctx context.Context, pio authn.PortalIO, proof authn.Proof) error {
		if rt, ok := pio.(authn.Runtime); ok {
			finalizeRuntime++
			_, _ = rt.CardProof(ctx, strings.Repeat("A", 44))
		}
		return origFinalize(ctx, pio, proof)
	}
	st := testStore(t)
	opts := testCoreOptions(st, p, def)
	opts.Policies = map[string]Policy{def.Name(): testLoginPolicy(base)}
	opts.Card = signer
	opts.CardServices = []string{runService}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	enableCardService(t, c)

	if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard}); err != nil {
		t.Fatal("a local-card login could not begin")
	}
	fakeportal.Eventually(t, func() bool { return loginIsOver(loginOf(c).State) })
	if loginOf(c).State != loginStateDone {
		t.Fatal("the card login did not finish after Prepare and Finalize")
	}
	if prepareRuntime != 0 || finalizeRuntime != 0 {
		t.Fatal("Prepare or Finalize received a runtime instead of a restricted PortalIO")
	}
	if signer.count() != 1 {
		t.Fatalf("the card signer was called %d time(s), want exactly 1", signer.count())
	}
}

func TestCardOfferRequiresAdapterAndAllowed(t *testing.T) {
	t.Run("QR-only binding hides the adapter card offer", func(t *testing.T) {
		p, signer := cardPortal(t)
		def := newTestService(p)
		base, ok := testGovssoBinding(def, true)
		if !ok {
			t.Fatal("the test service has no login start")
		}
		base.Allowed = []authn.Method{authn.MethodSmartIDQR}
		st := testStore(t)
		opts := testCoreOptions(st, p, def)
		opts.Policies = map[string]Policy{def.Name(): testLoginPolicy(base)}
		opts.Card = signer
		opts.CardServices = []string{runService}
		c, err := New(opts)
		if err != nil {
			t.Fatalf("New returned an error: %v", err)
		}
		if err := c.Start(); err != nil {
			t.Fatalf("Start returned an error: %v", err)
		}
		t.Cleanup(c.Close)
		enableCardService(t, c)
		status, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		if got := offerMethods(status.Offers); !reflect.DeepEqual(got, []authn.Method{authn.MethodSmartIDQR}) {
			t.Fatal("a QR-only binding still advertised the adapter's local-card offer")
		}
	})

	t.Run("provider without the adapter cannot advertise a card offer", func(t *testing.T) {
		p, signer := cardPortal(t)
		prov := snapshotProvider{id: "snap", offers: []authn.Offer{
			{Binding: "govsso", Provider: "snap", Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRLink},
			{Binding: "govsso", Provider: "snap", Method: authn.MethodMobileID, Input: authn.InputPhoneAndCode, Surface: authn.SurfaceCompare},
			{Binding: "govsso", Provider: "snap", Method: authn.MethodIDCard, Input: authn.InputNone, Surface: authn.SurfaceNone, LocalCard: true},
		}}
		binding := authn.Binding{
			Key:      "govsso",
			Provider: prov,
			Allowed:  []authn.Method{authn.MethodSmartIDQR, authn.MethodMobileID, authn.MethodIDCard},
			Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
				return authn.Start{}, nil
			},
			Finalize: func(context.Context, authn.PortalIO, authn.Proof) error { return nil },
		}
		st := testStore(t)
		def := newTestService(p)
		opts := testCoreOptions(st, p, def)
		opts.Policies = map[string]Policy{def.Name(): testLoginPolicy(binding)}
		opts.Card = signer
		opts.CardServices = []string{runService}
		c, err := New(opts)
		if err != nil {
			t.Fatalf("New returned an error: %v", err)
		}
		if err := c.Start(); err != nil {
			t.Fatalf("Start returned an error: %v", err)
		}
		t.Cleanup(c.Close)
		enableCardService(t, c)
		status, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		if got := offerMethods(status.Offers); !reflect.DeepEqual(got, []authn.Method{authn.MethodSmartIDQR, authn.MethodMobileID}) {
			t.Fatal("a provider without the card adapter advertised a local-card offer")
		}
	})
}

type lockCheckingCardProvider struct {
	inner authn.Provider
	check func()
}

func (p lockCheckingCardProvider) ID() string { return p.inner.ID() }

func (p lockCheckingCardProvider) Offers() []authn.Offer { return p.inner.Offers() }

func (p lockCheckingCardProvider) Run(ctx context.Context, rt authn.Runtime, offer authn.Offer, start authn.Start) (authn.Proof, error) {
	<-ctx.Done()
	return authn.Proof{}, ctx.Err()
}

func (p lockCheckingCardProvider) LocalCardOffer() (authn.Offer, bool) {
	p.check()
	return authn.Offer{
		Binding:   "govsso",
		Provider:  p.inner.ID(),
		Method:    authn.MethodIDCard,
		Input:     authn.InputNone,
		Surface:   authn.SurfaceNone,
		LocalCard: true,
	}, true
}

func (p lockCheckingCardProvider) LocalCardOrigin() string {
	p.check()
	return cardTestOrigin
}

func (p lockCheckingCardProvider) LocalCardRoutes() []authn.Route {
	p.check()
	return []authn.Route{
		{Key: "card-init", Method: "POST", Path: "/auth/id/init"},
		{Key: "card-login", Method: "POST", Path: "/auth/id/login"},
	}
}

func TestCardAdapterReadOutsideServiceLock(t *testing.T) {
	p, signer := cardPortal(t)
	def := newTestService(p)
	base, ok := testGovssoBinding(def, true)
	if !ok {
		t.Fatal("the test service has no login start")
	}
	var armed, underLock atomic.Bool
	var calls atomic.Int32
	var s *svc
	base.Provider = lockCheckingCardProvider{
		inner: base.Provider,
		check: func() {
			calls.Add(1)
			if !armed.Load() || s == nil {
				return
			}
			if s.mu.TryLock() {
				s.mu.Unlock()
				return
			}
			underLock.Store(true)
		},
	}
	st := testStore(t)
	opts := testCoreOptions(st, p, def)
	opts.Policies = map[string]Policy{def.Name(): testLoginPolicy(base)}
	opts.Card = signer
	opts.CardServices = []string{runService}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	enableCardService(t, c)
	s = testSvc(t, c)
	before := calls.Load()
	armed.Store(true)
	if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard}); err != nil {
		t.Fatal("a local-card login could not begin")
	}
	armed.Store(false)
	c.CancelLogin(runService)
	if calls.Load() != before {
		t.Fatal("BeginLogin called the card adapter instead of using the Core.New snapshot")
	}
	if underLock.Load() {
		t.Fatal("a card adapter method was called while the service mutex was held")
	}
}

// attemptRecordingSigner records the attempt context the core attaches to one
// card proof, then delegates to the synthetic card signer.
type attemptRecordingSigner struct {
	inner CardSigner
	mu    sync.Mutex
	got   CardAttempt
	found bool
	calls int
}

func (s *attemptRecordingSigner) Sign(ctx context.Context, origin, nonce string) ([]byte, []byte, error) {
	attempt, ok := CardAttemptFromContext(ctx)
	s.mu.Lock()
	s.got = attempt
	s.found = ok
	s.calls++
	s.mu.Unlock()
	return s.inner.Sign(ctx, origin, nonce)
}

func (s *attemptRecordingSigner) recorded() (CardAttempt, bool, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.got, s.found, s.calls
}

// TestCardSignerContextAttempt covers the exact attempt identity the core
// passes to its card signer so an observer can associate an outcome with that
// one attempt.
func TestCardSignerContextAttempt(t *testing.T) {
	p, base := cardPortal(t)
	rec := &attemptRecordingSigner{inner: base}
	c, _ := newCardCore(t, p, func(o *Options) {
		o.Card = rec
		o.CardServices = []string{runService}
	})
	enableCardService(t, c)

	id, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard})
	if err != nil || id == "" {
		t.Fatal("a local-card login could not begin")
	}
	fakeportal.Eventually(t, func() bool { return loginIsOver(loginOf(c).State) })
	attempt, ok, calls := rec.recorded()
	if calls != 1 {
		t.Fatalf("the signer was called %d time(s), want 1", calls)
	}
	if !ok {
		t.Fatal("the signer context did not carry the card attempt")
	}
	if attempt.Service != runService || attempt.AttemptID != id || attempt.Source != Owner {
		t.Fatal("the signer context does not name the exact service, attempt and source")
	}
}

// stopBlockingSigner blocks one card proof until released, so a test can call
// the guarded stop while the automatic attempt is still in flight.
type stopBlockingSigner struct {
	inner   *testCardSigner
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *stopBlockingSigner) Sign(ctx context.Context, origin, nonce string) ([]byte, []byte, error) {
	s.once.Do(func() { close(s.started) })
	<-s.release
	return s.inner.Sign(ctx, origin, nonce)
}

// TestGuardAutomaticCardStop covers the guarded card suspension: it applies
// only for the exact automatic attempt and its pinned owner, and leaves the
// state alone when a newer owner login or session exists.
func TestGuardAutomaticCardStop(t *testing.T) {
	t.Run("exact automatic attempt and owner suspend", func(t *testing.T) {
		p, base := cardPortal(t)
		signer := &stopBlockingSigner{
			inner:   base,
			started: make(chan struct{}),
			release: make(chan struct{}),
		}
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(signer.release) }) }
		c, st := newCardCore(t, p, func(o *Options) {
			o.Card = signer
			o.CardServices = []string{runService}
		})
		t.Cleanup(release)
		enableCardService(t, c)
		enrollCardOwner(t, c, p, st)
		expireForTest(t, c, testSvc(t, c), expiryCauseConfirmed)
		expectCardState(t, "after the expiry", cardStateOf(t, st, runService),
			registryOwnerCode, "eligible", "")

		id, err := c.BeginLogin(runService, LoginOptions{Source: AutomaticCard})
		if err != nil || id == "" {
			t.Fatal("an eligible automatic card login could not begin")
		}
		select {
		case <-signer.started:
		case <-time.After(1500 * time.Millisecond):
			t.Fatal("the automatic card login did not reach the signer")
		}

		applied, err := c.GuardAutomaticCardStop(runService, "wrong-attempt", "pin_file")
		if err != nil || applied {
			t.Fatal("the guarded stop applied to a different attempt id")
		}
		expectCardState(t, "after a wrong attempt id", cardStateOf(t, st, runService),
			registryOwnerCode, "eligible", "")

		applied, err = c.GuardAutomaticCardStop(runService, id, "pin_file")
		if err != nil || !applied {
			t.Fatal("the guarded stop did not suspend the exact automatic attempt")
		}
		expectCardState(t, "after the guarded stop", cardStateOf(t, st, runService),
			registryOwnerCode, "suspended", "pin_file")

		release()
		fakeportal.Eventually(t, func() bool { return loginIsOver(loginOf(c).State) })
		expectCardState(t, "after the stopped attempt ended", cardStateOf(t, st, runService),
			registryOwnerCode, "suspended", "pin_file")
		if _, ok := storedRow(t, st); ok {
			t.Fatal("the stopped automatic attempt published a session")
		}
	})

	t.Run("newer session is left alone", func(t *testing.T) {
		p, base := cardPortal(t)
		c, st := newCardCore(t, p, func(o *Options) {
			o.Card = base
			o.CardServices = []string{runService}
		})
		enableCardService(t, c)
		enrollCardOwner(t, c, p, st)
		expireForTest(t, c, testSvc(t, c), expiryCauseConfirmed)
		expectCardState(t, "after the expiry", cardStateOf(t, st, runService),
			registryOwnerCode, "eligible", "")

		id, err := c.BeginLogin(runService, LoginOptions{Source: AutomaticCard})
		if err != nil || id == "" {
			t.Fatal("an eligible automatic card login could not begin")
		}
		fakeportal.Eventually(t, func() bool { return loginIsOver(loginOf(c).State) })
		expectCardState(t, "after the automatic reconnect", cardStateOf(t, st, runService),
			registryOwnerCode, "enrolled", "")
		if _, ok := storedRow(t, st); !ok {
			t.Fatal("the automatic reconnect stored no session")
		}

		applied, err := c.GuardAutomaticCardStop(runService, id, "pin_file")
		if err != nil || applied {
			t.Fatal("the guarded stop suspended a newer session")
		}
		expectCardState(t, "after the stale stop", cardStateOf(t, st, runService),
			registryOwnerCode, "enrolled", "")
		if _, ok := storedRow(t, st); !ok {
			t.Fatal("the guarded stop deleted the newer session")
		}
	})
}

// codedCardSigner delegates to the synthetic signer and can return one fixed
// card result word or report the durable host lock for status tests.
type codedCardSigner struct {
	*testCardSigner
	mu     sync.Mutex
	fail   string
	locked bool
}

func (s *codedCardSigner) Sign(ctx context.Context, origin, nonce string) ([]byte, []byte, error) {
	s.mu.Lock()
	fail := s.fail
	s.mu.Unlock()
	if fail != "" {
		return nil, nil, codedCardError(fail)
	}
	return s.testCardSigner.Sign(ctx, origin, nonce)
}

func (s *codedCardSigner) setFail(fail string) {
	s.mu.Lock()
	s.fail = fail
	s.mu.Unlock()
}

func (s *codedCardSigner) setLocked(locked bool) {
	s.mu.Lock()
	s.locked = locked
	s.mu.Unlock()
}

func (s *codedCardSigner) CardLocked() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.locked
}

type codedCardError string

func (e codedCardError) Error() string          { return "the card proof failed" }
func (e codedCardError) CardResultCode() string { return string(e) }

func waitCardLoginOver(t *testing.T, c *Core) LoginView {
	t.Helper()
	fakeportal.Eventually(t, func() bool { return loginIsOver(loginOf(c).State) })
	return loginOf(c)
}

// TestCardSwitchFollowsStoredSwitch covers the per-portal dashboard switch:
// it appears only with a card-capable binding and helper, takes effect without
// restart, enrolls nobody when turned on, and clears enrollment and stop while
// cancelling a running card attempt when turned off.
func TestCardSwitchFollowsStoredSwitch(t *testing.T) {
	p, base := cardPortal(t)
	signer := &codedCardSigner{testCardSigner: base}
	c, st := newCardCore(t, p, func(o *Options) {
		o.Card = signer
		o.CardServices = nil
	})
	enableCardService(t, c)

	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !status.CardAvailable || status.CardOn || status.CardForced {
		t.Fatalf("switch before enabling = available %v on %v forced %v, want true, false, false",
			status.CardAvailable, status.CardOn, status.CardForced)
	}
	if got := offerMethods(status.Offers); reflect.DeepEqual(got, []authn.Method{authn.MethodIDCard}) ||
		hasMethod(got, authn.MethodIDCard) {
		t.Fatal("the ID card offer was visible before the switch was on")
	}

	if err := c.SetCardEnabled(runService, "admin", true); err != nil {
		t.Fatalf("SetCardEnabled on: %v", err)
	}
	status, err = c.Status(runService)
	if err != nil {
		t.Fatalf("Status after switch on: %v", err)
	}
	if !status.CardOn || status.CardForced {
		t.Fatalf("switch after enabling = on %v forced %v, want true, false", status.CardOn, status.CardForced)
	}
	if !hasMethod(offerMethods(status.Offers), authn.MethodIDCard) {
		t.Fatal("the ID card offer did not appear after the switch was on")
	}
	expectCardState(t, "after turning the switch on", cardStateOf(t, st, runService), "", "off", "")

	id, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard})
	if err != nil || id == "" {
		t.Fatal("the owner ID card login did not start after the switch was on")
	}
	if view := waitCardLoginOver(t, c); view.State != loginStateDone {
		t.Fatalf("the owner ID card login ended in state %q with error %q", view.State, view.Error)
	}
	expectCardState(t, "after the owner login", cardStateOf(t, st, runService),
		registryOwnerCode, "enrolled", "")

	expireForTest(t, c, testSvc(t, c), expiryCauseConfirmed)
	expectCardState(t, "after expiry", cardStateOf(t, st, runService),
		registryOwnerCode, "eligible", "")

	// A running card attempt is cancelled by turning the switch off, and the
	// enrollment and stop are gone for good.
	var releaseOnce sync.Once
	blocker := &stopBlockingSigner{inner: base, started: make(chan struct{}), release: make(chan struct{})}
	release := func() { releaseOnce.Do(func() { close(blocker.release) }) }
	t.Cleanup(release)
	c2, st2 := newCardCore(t, p, func(o *Options) {
		o.Card = blocker
		o.CardServices = nil
	})
	enableCardService(t, c2)
	if err := c2.SetCardEnabled(runService, "admin", true); err != nil {
		t.Fatalf("SetCardEnabled on new core: %v", err)
	}
	if err := st2.SetCardState(runService, store.CardState{Owner: registryOwnerCode, State: "suspended", Stop: "wrong_pin"}); err != nil {
		t.Fatalf("SetCardState suspended: %v", err)
	}
	if _, err := c2.BeginLogin(runService, LoginOptions{Method: LoginIDCard}); err != nil {
		t.Fatal("the owner ID card login did not start")
	}
	select {
	case <-blocker.started:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("the card attempt did not reach the signer")
	}
	if err := c2.SetCardEnabled(runService, "admin", false); err != nil {
		t.Fatalf("SetCardEnabled off: %v", err)
	}
	if view := c2.Login(runService); view.AttemptID != "" || view.State != "" {
		t.Fatal("turning the switch off did not cancel the running card attempt")
	}
	status, err = c2.Status(runService)
	if err != nil {
		t.Fatalf("Status after switch off: %v", err)
	}
	if status.CardOn || hasMethod(offerMethods(status.Offers), authn.MethodIDCard) {
		t.Fatal("the card offer remained after the switch was turned off")
	}
	expectCardState(t, "after turning the switch off", cardStateOf(t, st2, runService), "", "off", "")
	release()
	fakeportal.Never(t, func() bool {
		st, err := c2.Status(runService)
		return err == nil && st.State == StateConnected
	})
}

// TestCardFlagStaysForced covers the legacy -card-services flag: it shows the
// service as on and forced, and the dashboard action cannot turn it off.
func TestCardFlagStaysForced(t *testing.T) {
	p, signer := cardPortal(t)
	c, _ := newCardCore(t, p, func(o *Options) {
		o.Card = signer
		o.CardServices = []string{runService}
	})
	enableCardService(t, c)
	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !status.CardAvailable || !status.CardOn || !status.CardForced {
		t.Fatal("the -card-services portal is not shown as available, on and forced")
	}
	if err := c.SetCardEnabled(runService, "admin", false); err == nil {
		t.Fatal("the dashboard turned off a -card-services portal")
	}
	if err := c.SetCardEnabled(runService, "admin", true); err != nil {
		t.Fatalf("turning on a -card-services portal returned an error: %v", err)
	}
	if got := cardStateOf(t, c.opts.Store, runService); got.State != "off" || got.Owner != "" {
		t.Error("the forced flag action changed the enrollment")
	}
}

func hasMethod(methods []authn.Method, want authn.Method) bool {
	for _, m := range methods {
		if m == want {
			return true
		}
	}
	return false
}

// TestCardLastResultAndGlobalLock covers the last fixed result for owner logins
// (success then a newer failure), its survival across restart, and the global
// lock reason with no per-portal stop after restart.
func TestCardLastResultAndGlobalLock(t *testing.T) {
	p, base := cardPortal(t)
	signer := &codedCardSigner{testCardSigner: base}
	c, st := newCardCore(t, p, func(o *Options) {
		o.Card = signer
		o.CardServices = nil
	})
	enableCardService(t, c)
	if err := c.SetCardEnabled(runService, "admin", true); err != nil {
		t.Fatalf("SetCardEnabled on: %v", err)
	}
	if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard}); err != nil {
		t.Fatal("the first owner card login did not start")
	}
	if view := waitCardLoginOver(t, c); view.State != loginStateDone {
		t.Fatalf("first owner card login state = %q, want done", view.State)
	}
	first, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status after success: %v", err)
	}
	if first.CardLastResult != "ok" || first.CardLastAt.IsZero() {
		t.Fatal("the successful owner card login recorded no ok result and time")
	}
	expireForTest(t, c, testSvc(t, c), expiryCauseConfirmed)
	p.Clock.Advance(time.Minute)
	signer.setFail("wrong_pin")
	if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard}); err != nil {
		t.Fatal("the failing owner card login did not start")
	}
	if view := waitCardLoginOver(t, c); view.State != loginStateFailed {
		t.Fatalf("second owner card login state = %q, want failed", view.State)
	}
	failed, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status after failure: %v", err)
	}
	if failed.CardLastResult != "wrong_pin" || !failed.CardLastAt.After(first.CardLastAt) {
		t.Fatal("the newer owner card login failure did not replace the older success")
	}
	if failed.CardStop != "wrong_pin" {
		t.Fatalf("the terminal owner signer failure set stop %q, want wrong_pin", failed.CardStop)
	}
	expectCardState(t, "after the terminal owner failure", cardStateOf(t, st, runService),
		registryOwnerCode, "suspended", "wrong_pin")

	restarted := newCardCoreWith(t, st, p, signer, func(o *Options) {
		o.Card = signer
		o.CardServices = nil
	})
	after, err := restarted.Status(runService)
	if err != nil {
		t.Fatalf("Status after restart: %v", err)
	}
	if after.CardLastResult != "wrong_pin" || !after.CardLastAt.Equal(failed.CardLastAt) {
		t.Fatal("the last card login result did not survive a restart")
	}
	if after.CardStop != "wrong_pin" {
		t.Fatal("the owner failure suspension did not survive a restart")
	}
	if after.CardLocked {
		t.Fatal("the global lock was set before the lock marker existed")
	}

	// Clear the portal suspension by turning the switch off: the result stays.
	if err := restarted.SetCardEnabled(runService, "admin", false); err != nil {
		t.Fatalf("SetCardEnabled off: %v", err)
	}
	cleared, err := restarted.Status(runService)
	if err != nil {
		t.Fatalf("Status after clearing the portal stop: %v", err)
	}
	if cleared.CardStop != "" || cleared.CardLastResult != "wrong_pin" ||
		!cleared.CardLastAt.Equal(failed.CardLastAt) {
		t.Fatal("clearing the portal stop changed the last card result")
	}
	restarted.Close()

	signer.setLocked(true)
	restartedLocked := newCardCoreWith(t, st, p, signer, func(o *Options) {
		o.Card = signer
		o.CardServices = nil
	})
	locked, err := restartedLocked.Status(runService)
	if err != nil {
		t.Fatalf("Status with global lock: %v", err)
	}
	if !locked.CardLocked || locked.CardStop != "" {
		t.Fatalf("global lock status = locked %v stop %q, want true with no per-portal stop",
			locked.CardLocked, locked.CardStop)
	}
	if locked.CardLastResult != "wrong_pin" {
		t.Fatal("the global lock test lost the last card result")
	}
}

// TestCardSwitchNeedsHelper covers that a stored switch alone never makes the
// switch or card offer visible without a compatible helper.
func TestCardSwitchNeedsHelper(t *testing.T) {
	p, _ := cardPortal(t)
	c, st := newCardCore(t, p, func(o *Options) {
		o.Card = nil
		o.CardServices = nil
	})
	enableCardService(t, c)
	if err := st.SetCardEnabled(runService, true, nil); err != nil {
		t.Fatalf("SetCardEnabled: %v", err)
	}
	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.CardAvailable || status.CardOn || hasMethod(offerMethods(status.Offers), authn.MethodIDCard) {
		t.Fatal("a stored switch showed card login without a compatible helper")
	}
	if err := c.SetCardEnabled(runService, "admin", true); err == nil {
		t.Fatal("SetCardEnabled worked without a compatible helper")
	}
}

// TestFinishedCardAttemptNotCancelled covers that a finished card attempt is
// not treated as a running attempt when another login starts or the switch is
// turned off: the last fixed result and its time must stay unchanged.
func TestFinishedCardAttemptNotCancelled(t *testing.T) {
	t.Run("success then non-card login", func(t *testing.T) {
		p, base := cardPortal(t)
		signer := &codedCardSigner{testCardSigner: base}
		c, _ := newCardCore(t, p, func(o *Options) {
			o.Card = signer
			o.CardServices = []string{runService}
		})
		enableCardService(t, c)
		if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard}); err != nil {
			t.Fatal("the owner card login did not start")
		}
		if view := waitCardLoginOver(t, c); view.State != loginStateDone {
			t.Fatalf("owner card login state = %q, want done", view.State)
		}
		first, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status after card success: %v", err)
		}
		expireForTest(t, c, testSvc(t, c), expiryCauseConfirmed)
		p.Clock.Advance(time.Minute)
		if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginSmartIDQR}); err != nil {
			t.Fatalf("the later non-card login did not start: %v", err)
		}
		after, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status after starting a non-card login: %v", err)
		}
		if after.CardLastResult != "ok" || !after.CardLastAt.Equal(first.CardLastAt) {
			t.Fatal("starting a later non-card login overwrote the finished card success")
		}
		c.CancelLogin(runService)
	})

	t.Run("failure then switch off", func(t *testing.T) {
		p, base := cardPortal(t)
		signer := &codedCardSigner{testCardSigner: base}
		c, st := newCardCore(t, p, func(o *Options) {
			o.Card = signer
			o.CardServices = nil
		})
		enableCardService(t, c)
		if err := c.SetCardEnabled(runService, "admin", true); err != nil {
			t.Fatalf("SetCardEnabled on: %v", err)
		}
		signer.setFail("wrong_pin")
		if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard}); err != nil {
			t.Fatal("the failing owner card login did not start")
		}
		if view := waitCardLoginOver(t, c); view.State != loginStateFailed {
			t.Fatalf("owner card login state = %q, want failed", view.State)
		}
		first, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status after card failure: %v", err)
		}
		if first.CardLastResult != "wrong_pin" || first.CardLastAt.IsZero() {
			t.Fatal("the card failure recorded no wrong_pin result and time")
		}
		p.Clock.Advance(time.Minute)
		if err := c.SetCardEnabled(runService, "admin", false); err != nil {
			t.Fatalf("SetCardEnabled off: %v", err)
		}
		after, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status after turning the switch off: %v", err)
		}
		if after.CardLastResult != "wrong_pin" || !after.CardLastAt.Equal(first.CardLastAt) {
			t.Fatal("turning the switch off overwrote the finished card failure")
		}
		if after.CardOn {
			t.Fatal("the switch stayed on after being turned off")
		}
		expectCardState(t, "after turning the switch off", cardStateOf(t, st, runService), "", "off", "")
	})
}

// TestCardGlobalLockOnlyForCardCapablePortal covers that the shared lock is
// reported only for a portal whose binding can use the ID card.
func TestCardGlobalLockOnlyForCardCapablePortal(t *testing.T) {
	p, base := cardPortal(t)
	signer := &codedCardSigner{testCardSigner: base}
	signer.setLocked(true)
	prov := snapshotProvider{id: "snap", offers: []authn.Offer{
		{Binding: "govsso", Provider: "snap", Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRLink},
	}}
	binding := authn.Binding{
		Key:      "govsso",
		Provider: prov,
		Allowed:  []authn.Method{authn.MethodSmartIDQR},
		Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
			return authn.Start{}, nil
		},
		Finalize: func(context.Context, authn.PortalIO, authn.Proof) error { return nil },
	}
	st := testStore(t)
	def := newTestService(p)
	opts := testCoreOptions(st, p, def)
	opts.Policies = map[string]Policy{def.Name(): testLoginPolicy(binding)}
	opts.Card = signer
	opts.CardServices = []string{runService}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(c.Close)
	enableCardService(t, c)
	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.CardAvailable {
		t.Fatal("a Smart-ID-only binding reported card availability")
	}
	if status.CardLocked {
		t.Fatal("a non-card portal reported the shared card lock")
	}
}

func TestCardCancellationResultPreservesFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		a    *loginAttempt
		want string
	}{
		{name: "nil", a: nil, want: "cancelled"},
		{name: "ok", a: &loginAttempt{cardResult: "ok"}, want: "cancelled"},
		{name: "terminal failure", a: &loginAttempt{cardResult: "pin_file"}, want: "pin_file"},
		{name: "unknown", a: &loginAttempt{cardResult: "not-a-code"}, want: "cancelled"},
	} {
		if got := cardCancellationResult(tc.a); got != tc.want {
			t.Errorf("%s: cardCancellationResult = %q, want %q", tc.name, got, tc.want)
		}
	}
}

type cancelCardSigner struct {
	inner   *testCardSigner
	started chan struct{}
	once    sync.Once
}

func (s *cancelCardSigner) Sign(ctx context.Context, origin, nonce string) ([]byte, []byte, error) {
	s.once.Do(func() { close(s.started) })
	<-ctx.Done()
	return nil, nil, ctx.Err()
}

func waitCancelSignerStarted(t *testing.T, s *cancelCardSigner) {
	t.Helper()
	select {
	case <-s.started:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("the card attempt did not reach the signer")
	}
}

// TestCardDisableAndShutdownRecordCancelledResult covers that disabling a
// portal and shutting down the core record an active card attempt through the
// shared result path before dropping it, and that the result survives reopening
// the store.
func TestCardDisableAndShutdownRecordCancelledResult(t *testing.T) {
	open := func(t *testing.T, p *fakeportal.Portal, dir string, signer CardSigner) (*Core, *store.Store) {
		t.Helper()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		def := newTestService(p)
		opts := testCoreOptions(st, p, def)
		opts.Policies = testLoginPoliciesFor(def)
		opts.Card = signer
		opts.CardServices = []string{runService}
		c, err := New(opts)
		if err != nil {
			st.Close()
			t.Fatalf("New: %v", err)
		}
		if err := c.Start(); err != nil {
			c.Close()
			st.Close()
			t.Fatalf("Start: %v", err)
		}
		return c, st
	}
	reopenResult := func(t *testing.T, dir string) store.CardState {
		t.Helper()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatalf("reopening store: %v", err)
		}
		defer st.Close()
		cs, err := st.CardState(runService)
		if err != nil {
			t.Fatalf("CardState after reopen: %v", err)
		}
		return cs
	}

	t.Run("disable", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		p, base := cardPortal(t)
		signer := &cancelCardSigner{inner: base, started: make(chan struct{})}
		c, st := open(t, p, dir, signer)
		enableCardService(t, c)
		if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard}); err != nil {
			t.Fatal("the owner card login did not start")
		}
		waitCancelSignerStarted(t, signer)
		if err := c.Disable(runService, "admin"); err != nil {
			t.Fatalf("Disable: %v", err)
		}
		cs, err := st.CardState(runService)
		if err != nil {
			t.Fatalf("CardState after disable: %v", err)
		}
		if cs.LastResult != "cancelled" || cs.LastAt <= 0 {
			t.Fatalf("disable left last result %q at %d, want cancelled", cs.LastResult, cs.LastAt)
		}
		c.Close()
		if err := st.Close(); err != nil {
			t.Fatalf("closing store: %v", err)
		}
		got := reopenResult(t, dir)
		if got.LastResult != "cancelled" || got.LastAt != cs.LastAt {
			t.Fatal("disable cancellation result did not survive reopening the store")
		}
	})

	t.Run("shutdown", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		p, base := cardPortal(t)
		signer := &cancelCardSigner{inner: base, started: make(chan struct{})}
		c, st := open(t, p, dir, signer)
		enableCardService(t, c)
		if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard}); err != nil {
			t.Fatal("the owner card login did not start")
		}
		waitCancelSignerStarted(t, signer)
		c.Close()
		cs, err := st.CardState(runService)
		if err != nil {
			t.Fatalf("CardState after shutdown: %v", err)
		}
		if cs.LastResult != "cancelled" || cs.LastAt <= 0 {
			t.Fatalf("shutdown left last result %q at %d, want cancelled", cs.LastResult, cs.LastAt)
		}
		if err := st.Close(); err != nil {
			t.Fatalf("closing store: %v", err)
		}
		got := reopenResult(t, dir)
		if got.LastResult != "cancelled" || got.LastAt != cs.LastAt {
			t.Fatal("shutdown cancellation result did not survive reopening the store")
		}
	})
}

type pinSavingCardSigner struct {
	*testCardSigner
	mu      sync.Mutex
	attempt CardAttempt
	have    bool
	saved   [][]byte
	calls   int
}

func (s *pinSavingCardSigner) Sign(ctx context.Context, origin, nonce string) ([]byte, []byte, error) {
	attempt, ok := CardAttemptFromContext(ctx)
	if ok {
		s.mu.Lock()
		s.attempt = attempt
		s.have = true
		s.mu.Unlock()
	}
	return s.testCardSigner.Sign(ctx, origin, nonce)
}

func (s *pinSavingCardSigner) CardPINLoginSucceeded(ctx context.Context) error {
	attempt, ok := CardAttemptFromContext(ctx)
	if !ok || attempt.Source != Owner || attempt.PIN == "" {
		return errors.New("bad card PIN save context")
	}
	s.mu.Lock()
	s.saved = append(s.saved, append([]byte(nil), attempt.PIN...))
	s.calls++
	s.mu.Unlock()
	return nil
}

func (s *pinSavingCardSigner) snapshot() (CardAttempt, bool, [][]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	saved := make([][]byte, len(s.saved))
	for i := range s.saved {
		saved[i] = append([]byte(nil), s.saved[i]...)
	}
	return s.attempt, s.have, saved
}

func TestCardPINCarriedAndSavedOnlyOnSuccess(t *testing.T) {
	const pin = "482913"
	t.Run("owner success carries and saves", func(t *testing.T) {
		p, base := cardPortal(t)
		signer := &pinSavingCardSigner{testCardSigner: base}
		c, _ := newCardCore(t, p, func(o *Options) {
			o.Card = signer
			o.CardServices = []string{runService}
		})
		enableCardService(t, c)
		if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard, CardPIN: pin}); err != nil {
			t.Fatalf("owner card login with PIN: %v", err)
		}
		fakeportal.Eventually(t, func() bool { return loginIsOver(loginOf(c).State) })
		if loginOf(c).State != loginStateDone {
			t.Fatalf("owner card login state = %q, want done", loginOf(c).State)
		}
		attempt, ok, saved := signer.snapshot()
		if !ok || attempt.PIN != pin {
			t.Fatal("the signer context did not carry the newly entered owner PIN")
		}
		if len(saved) != 1 || string(saved[0]) != pin {
			t.Fatalf("saved PIN calls = %d, want one with the entered PIN", len(saved))
		}
	})

	t.Run("failed login saves nothing", func(t *testing.T) {
		p, base := cardPortal(t)
		p.FailNext(http.MethodPost, "/auth/id/login", http.StatusBadRequest, "")
		signer := &pinSavingCardSigner{testCardSigner: base}
		c, st := newCardCore(t, p, func(o *Options) {
			o.Card = signer
			o.CardServices = []string{runService}
		})
		enableCardService(t, c)
		if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard, CardPIN: pin}); err != nil {
			t.Fatalf("owner card login with PIN: %v", err)
		}
		fakeportal.Eventually(t, func() bool { return loginIsOver(loginOf(c).State) })
		if loginOf(c).State != loginStateFailed {
			t.Fatal("the refused card login did not fail")
		}
		if _, _, saved := signer.snapshot(); len(saved) != 0 {
			t.Fatal("a failed login saved the entered PIN")
		}
		if _, ok := storedRow(t, st); ok {
			t.Fatal("a failed login stored a session")
		}
	})

	t.Run("cancelled login saves nothing", func(t *testing.T) {
		p, base := cardPortal(t)
		release := p.Hold(http.MethodPost, "/auth/id/init")
		t.Cleanup(release)
		signer := &pinSavingCardSigner{testCardSigner: base}
		c, _ := newCardCore(t, p, func(o *Options) {
			o.Card = signer
			o.CardServices = []string{runService}
		})
		enableCardService(t, c)
		if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard, CardPIN: pin}); err != nil {
			t.Fatalf("owner card login with PIN: %v", err)
		}
		p.WaitRequest(t, http.MethodPost, "/auth/id/init")
		c.CancelLogin(runService)
		if _, _, saved := signer.snapshot(); len(saved) != 0 {
			t.Fatal("a cancelled login saved the entered PIN")
		}
	})

	t.Run("invalid or non-owner PIN rejected", func(t *testing.T) {
		p, base := cardPortal(t)
		signer := &pinSavingCardSigner{testCardSigner: base}
		c, _ := newCardCore(t, p, func(o *Options) {
			o.Card = signer
			o.CardServices = []string{runService}
		})
		enableCardService(t, c)
		cases := []LoginOptions{
			{Method: LoginIDCard, CardPIN: "12"},
			{Method: LoginIDCard, CardPIN: "12ab"},
			{Method: LoginIDCard, CardPIN: "1234567890123"},
			{Method: LoginSmartIDQR, CardPIN: pin},
			{Method: LoginIDCard, Source: AutomaticCard, CardPIN: pin},
			{Method: LoginIDCard, Source: Agent, TokenID: 1, ExpectedPrincipal: registryOwnerCode, CardPIN: pin},
		}
		for _, opt := range cases {
			if _, err := c.BeginLogin(runService, opt); err == nil || CodeOf(err) != CodeBadRequest {
				t.Errorf("BeginLogin(%+v) err = %v, want bad request", opt, err)
			}
		}
		if signer.count() != 0 {
			t.Fatal("an invalid or non-owner PIN reached the signer")
		}
	})
}
