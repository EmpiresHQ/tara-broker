package tara

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

type nativeCardTestProvider struct {
	origin string
	routes []authn.Route
}

func (p nativeCardTestProvider) ID() string { return "native-test" }

func (p nativeCardTestProvider) Offers() []authn.Offer {
	return []authn.Offer{{
		Binding: "native-test", Provider: "native-test",
		Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRLink,
	}, {
		Binding: "native-test", Provider: "native-test",
		Method: authn.MethodIDCard, Input: authn.InputNone,
		Surface: authn.SurfaceNone, LocalCard: true,
	}}
}

func (p nativeCardTestProvider) Run(context.Context, authn.Runtime, authn.Offer, authn.Start) (authn.Proof, error) {
	return authn.Proof{}, errors.New("native card test stop")
}

func (p nativeCardTestProvider) LocalCardOffer() (authn.Offer, bool) {
	return authn.Offer{
		Binding: "native-test", Provider: "native-test",
		Method: authn.MethodIDCard, Input: authn.InputNone,
		Surface: authn.SurfaceNone, LocalCard: true,
	}, true
}

func (p nativeCardTestProvider) LocalCardOrigin() string { return p.origin }

func (p nativeCardTestProvider) LocalCardRoutes() []authn.Route {
	return append([]authn.Route(nil), p.routes...)
}

func TestNativeCardAdapterBinding(t *testing.T) {
	declared := []authn.Route{
		{Key: "card-challenge", Method: "GET", Path: "/card/challenge"},
		{Key: "card-submit", Method: "POST", Path: "/card/submit", Require200: true},
	}
	newCore := func(t *testing.T, prov nativeCardTestProvider) *Core {
		t.Helper()
		p := fakeportal.New(t)
		key, cert := syntheticCardIdentity(t)
		signer := &testCardSigner{key: key, cert: cert}
		def := newTestService(p)
		binding := authn.Binding{
			Key:      "native-test",
			Provider: prov,
			Allowed:  []authn.Method{authn.MethodSmartIDQR, authn.MethodIDCard},
			Routes:   declared,
			Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
				return authn.Start{}, nil
			},
			Finalize: func(context.Context, authn.PortalIO, authn.Proof) error { return nil },
		}
		st := testStore(t)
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
		return c
	}

	t.Run("native origin with declared routes starts", func(t *testing.T) {
		c := newCore(t, nativeCardTestProvider{origin: "https://portal.test", routes: declared})
		id, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard})
		if err != nil || id == "" {
			t.Fatalf("native card login did not start: err=%v id=%q", err, id)
		}
		c.CancelLogin(runService)
	})

	t.Run("native origin on another host is refused", func(t *testing.T) {
		c := newCore(t, nativeCardTestProvider{origin: "https://other.test", routes: declared})
		if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard}); err == nil {
			t.Fatal("a native card adapter with another origin started")
		}
	})

	t.Run("native route not declared by the binding is refused", func(t *testing.T) {
		bad := []authn.Route{
			{Key: "card-challenge", Method: "GET", Path: "/card/other"},
			{Key: "card-submit", Method: "POST", Path: "/card/submit", Require200: true},
		}
		c := newCore(t, nativeCardTestProvider{origin: "https://portal.test", routes: bad})
		if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard}); err == nil {
			t.Fatal("a native card adapter with an undeclared route started")
		}
	})

	t.Run("external issuer with undeclared routes keeps the issuer merge", func(t *testing.T) {
		external := []authn.Route{
			{Key: "external-init", Method: "POST", Path: "/issuer/init"},
			{Key: "external-submit", Method: "POST", Path: "/issuer/submit"},
		}
		c := newCore(t, nativeCardTestProvider{origin: "https://issuer.test", routes: external})
		id, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard})
		if err != nil || id == "" {
			t.Fatalf("external card login did not start: err=%v id=%q", err, id)
		}
		c.CancelLogin(runService)
	})
}

type singleUseCardSigner struct {
	calls int
}

func (s *singleUseCardSigner) Sign(context.Context, string, string) ([]byte, []byte, error) {
	s.calls++
	return []byte("SYNTH-CERT"), make([]byte, 96), nil
}

func TestCardProofSingleUse(t *testing.T) {
	clock := fakeportal.NewFakeClock(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	signer := &singleUseCardSigner{}
	rt, err := newLoginRuntime(context.Background(), loginRuntimeConfig{
		Clock:         clock,
		Jar:           NewJar(clock.Now, false),
		PortalOrigin:  "https://portal.test",
		Card:          signer,
		CardOrigin:    "https://portal.test",
		CardAllowed:   true,
		AllowInsecure: false,
		Deadline:      clock.Now().Add(LoginTimeout),
	})
	if err != nil {
		t.Fatalf("newLoginRuntime returned an error: %v", err)
	}
	t.Cleanup(rt.Close)
	nonce := strings.Repeat("N", 44)
	if _, err := rt.CardProof(context.Background(), nonce); err != nil {
		t.Fatalf("first card proof failed: %v", err)
	}
	if _, err := rt.CardProof(context.Background(), nonce); !errors.Is(err, errLoginRuntimeCardUsed) {
		t.Fatalf("second card proof returned %v, want %v", err, errLoginRuntimeCardUsed)
	}
	if signer.calls != 1 {
		t.Fatalf("the signer was called %d time(s), want 1", signer.calls)
	}
}
