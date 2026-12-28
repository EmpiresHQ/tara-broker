package direct

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// TestFixedJSON checks the shared fixed-body codec: it returns the same typed
// body for every phase, ignores the saved inputs, and supports a nil body.
func TestFixedJSON(t *testing.T) {
	body := map[string]string{"application": "SYNTH-APP"}
	fn := FixedJSON(body)
	if fn == nil {
		t.Fatal("FixedJSON returned a nil body function")
	}
	for _, phase := range []Phase{Init, RefreshFrame, PollStatus} {
		got, err := fn(phase, authn.Input{IDCode: testClassicID, Phone: testClassicPhn})
		if err != nil {
			t.Errorf("FixedJSON body returned an error for phase %d", phase)
			continue
		}
		m, ok := got.(map[string]string)
		if !ok || !reflect.DeepEqual(m, body) {
			t.Errorf("FixedJSON body for phase %d differs from the declared typed body", phase)
		}
	}

	empty := FixedJSON(nil)
	if empty == nil {
		t.Fatal("FixedJSON(nil) returned a nil body function")
	}
	got, err := empty(Init, authn.Input{})
	if err != nil || got != nil {
		t.Error("FixedJSON(nil) did not return a nil body and nil error")
	}
}

// TestBindShape checks what Bind compiles for a native portal: the declared
// routes, the direct provider ID and binding key, the exact offers for the
// configured methods, no capabilities for nil factories, and a binding that
// passes authn.ValidateBinding.
func TestBindShape(t *testing.T) {
	allRoutes := testRoutes(
		"qr-init", "qr-refresh", "qr-status",
		"classic-init", "classic-status",
		"mobile-init", "mobile-status",
	)
	noop := func(keys ...string) func() Exchange {
		return func() Exchange {
			ex := Exchange{Init: keys[0], Status: keys[len(keys)-1]}
			if len(keys) == 3 {
				ex.Refresh = keys[1]
			}
			ex.Parse = func(Phase, []byte) (Step, error) { return Step{Result: Pending}, nil }
			return ex
		}
	}

	t.Run("all methods", func(t *testing.T) {
		cfg := Config{
			Endpoints: allRoutes,
			QR:        noop("qr-init", "qr-refresh", "qr-status"),
			Classic:   noop("classic-init", "classic-status"),
			Mobile:    noop("mobile-init", "mobile-status"),
		}
		b := bindOrFail(t, "native", cfg)
		if b.Key != "native" {
			t.Errorf("binding key differs from the portal key")
		}
		if b.Provider.ID() != "direct" {
			t.Errorf("provider ID = %q, want %q", b.Provider.ID(), "direct")
		}
		if b.MaxAge != 0 {
			t.Error("a direct binding added a lifetime cap of its own")
		}
		if len(b.ProviderRoutes) != 0 {
			t.Errorf("a direct binding declared %d issuer origin rule(s), want none", len(b.ProviderRoutes))
		}
		if !reflect.DeepEqual(b.Routes, cfg.Endpoints) {
			t.Error("the binding routes differ from the declared login endpoints")
		}
		if err := authn.ValidateBinding(b, "https://native.example"); err != nil {
			t.Fatalf("the compiled binding does not validate: %v", err)
		}
		wantAllowed := []authn.Method{authn.MethodSmartIDQR, authn.MethodSmartIDCode, authn.MethodMobileID}
		if !reflect.DeepEqual(b.Allowed, wantAllowed) {
			t.Errorf("allowed methods = %v, want exactly the configured methods", b.Allowed)
		}
		wantOffers := []authn.Offer{
			{Binding: "native", Provider: "direct", Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRPNG},
			{Binding: "native", Provider: "direct", Method: authn.MethodSmartIDCode, Input: authn.InputPersonalCode, Surface: authn.SurfaceCompare, StoredPush: true},
			{Binding: "native", Provider: "direct", Method: authn.MethodMobileID, Input: authn.InputPhoneAndCode, Surface: authn.SurfaceCompare, StoredPush: true},
		}
		if offers := b.Provider.Offers(); !reflect.DeepEqual(offers, wantOffers) {
			t.Errorf("offers differ from the fixed direct offer shapes for the configured methods")
		}
		first := b.Provider.Offers()
		if len(first) > 0 {
			first[0].Binding = "mutated"
		}
		if offers := b.Provider.Offers(); len(offers) == 0 || offers[0].Binding != "native" {
			t.Error("Offers returned a shared slice that a caller could mutate")
		}
	})

	t.Run("one method only", func(t *testing.T) {
		cfg := Config{
			Endpoints: testRoutes("classic-init", "classic-status"),
			Classic:   noop("classic-init", "classic-status"),
		}
		b := bindOrFail(t, "native", cfg)
		if err := authn.ValidateBinding(b, "https://native.example"); err != nil {
			t.Fatalf("the classic-only binding does not validate: %v", err)
		}
		if want := []authn.Method{authn.MethodSmartIDCode}; !reflect.DeepEqual(b.Allowed, want) {
			t.Errorf("allowed methods = %v, want only classic Smart-ID", b.Allowed)
		}
		if offers := b.Provider.Offers(); len(offers) != 1 || offers[0].Method != authn.MethodSmartIDCode {
			t.Errorf("a classic-only configuration offered %d method(s), want only classic Smart-ID", len(offers))
		}
	})

	t.Run("no factory no capability", func(t *testing.T) {
		b := bindOrFail(t, "native", Config{Endpoints: allRoutes})
		if len(b.Provider.Offers()) != 0 {
			t.Errorf("an empty configuration advertised %d offer(s), want none", len(b.Provider.Offers()))
		}
		if len(b.Allowed) != 0 {
			t.Errorf("an empty configuration allowed %d method(s), want none", len(b.Allowed))
		}
		if err := authn.ValidateBinding(b, "https://native.example"); err == nil {
			t.Error("a direct binding with no configured method passed binding validation")
		}
	})
}

// TestExchangeValidation checks that malformed exchanges, missing or invalid
// comparison codes and malformed steps stop before any further portal
// request, with fixed errors that never carry portal material.
func TestExchangeValidation(t *testing.T) {
	base := testBase(t)

	t.Run("malformed declaration sends nothing", func(t *testing.T) {
		validParse := func(Phase, []byte) (Step, error) {
			return Step{Result: Pending, PollEvery: time.Second}, nil
		}
		cases := []struct {
			name string
			cfg  Config
		}{
			{"nil parse", Config{
				Endpoints: testRoutes("qr-init", "qr-refresh", "qr-status"),
				QR: func() Exchange {
					return Exchange{Init: "qr-init", Status: "qr-status", Body: FixedJSON(map[string]string{})}
				},
			}},
			{"empty init", Config{
				Endpoints: testRoutes("qr-init", "qr-refresh", "qr-status"),
				QR: func() Exchange {
					return Exchange{Status: "qr-status", Parse: validParse}
				},
			}},
			{"empty status", Config{
				Endpoints: testRoutes("qr-init", "qr-refresh", "qr-status"),
				QR: func() Exchange {
					return Exchange{Init: "qr-init", Parse: validParse}
				},
			}},
			{"undeclared init route", Config{
				Endpoints: testRoutes("qr-init", "qr-refresh", "qr-status"),
				QR: func() Exchange {
					return Exchange{Init: "qr-other", Status: "qr-status", Parse: validParse}
				},
			}},
			{"undeclared refresh route", Config{
				Endpoints: testRoutes("qr-init", "qr-refresh", "qr-status"),
				QR: func() Exchange {
					return Exchange{Init: "qr-init", Refresh: "qr-other", Status: "qr-status", Parse: validParse}
				},
			}},
			{"undeclared status route", Config{
				Endpoints: testRoutes("qr-init", "qr-refresh", "qr-status"),
				QR: func() Exchange {
					return Exchange{Init: "qr-init", Status: "qr-other", Parse: validParse}
				},
			}},
			{"classic with refresh", Config{
				Endpoints: testRoutes("classic-init", "classic-refresh", "classic-status"),
				Classic: func() Exchange {
					return Exchange{Init: "classic-init", Refresh: "classic-refresh", Status: "classic-status", Parse: validParse}
				},
			}},
			{"mobile with refresh", Config{
				Endpoints: testRoutes("mobile-init", "mobile-refresh", "mobile-status"),
				Mobile: func() Exchange {
					return Exchange{Init: "mobile-init", Refresh: "mobile-refresh", Status: "mobile-status", Parse: validParse}
				},
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				b := bindOrFail(t, "native", tc.cfg)
				rt := newScriptedRuntime(base)
				jsonCalls := 0
				rt.OnJSON = func(key string, in any, out any) error {
					jsonCalls++
					return errors.New("test: no request is scripted for a malformed exchange")
				}
				method := authn.MethodSmartIDQR
				if tc.cfg.QR == nil {
					if tc.cfg.Classic != nil {
						method = authn.MethodSmartIDCode
					} else {
						method = authn.MethodMobileID
					}
					rt.Input = authn.Input{IDCode: testMobileID, Phone: testMobilePhone}
				}
				proof, err := runAttempt(t, b, method, rt)
				if err == nil {
					t.Fatal("a malformed exchange declaration did not fail")
				}
				if proof != (authn.Proof{}) {
					t.Error("a malformed exchange returned a proof")
				}
				if jsonCalls != 0 {
					t.Errorf("a malformed exchange sent %d portal request(s), want none", jsonCalls)
				}
				if len(rt.Prompts) != 0 {
					t.Errorf("a malformed exchange showed %d prompt(s), want none", len(rt.Prompts))
				}
			})
		}
	})

	t.Run("body error propagates before the request", func(t *testing.T) {
		boom := errors.New("test: body refused")
		cfg := Config{
			Endpoints: testRoutes("qr-init", "qr-refresh", "qr-status"),
			QR: func() Exchange {
				return Exchange{
					Init:   "qr-init",
					Status: "qr-status",
					Body:   func(Phase, authn.Input) (any, error) { return nil, boom },
					Parse:  func(Phase, []byte) (Step, error) { return Step{Result: Pending}, nil },
				}
			},
		}
		b := bindOrFail(t, "native", cfg)
		rt := newScriptedRuntime(base)
		jsonCalls := 0
		rt.OnJSON = func(key string, in any, out any) error {
			jsonCalls++
			return errors.New("test: the body error must stop the request")
		}
		proof, err := runAttempt(t, b, authn.MethodSmartIDQR, rt)
		if !errors.Is(err, boom) {
			t.Fatal("the body codec's error was not returned")
		}
		if proof != (authn.Proof{}) {
			t.Error("a failed body codec returned a proof")
		}
		if jsonCalls != 0 {
			t.Errorf("a failed body codec sent %d request(s), want none", jsonCalls)
		}
	})

	t.Run("comparison code needed before status", func(t *testing.T) {
		badCodes := []string{"", "123", "12345", "12a4", "    ", "１２３４"}
		for _, bad := range badCodes {
			for _, method := range []authn.Method{authn.MethodSmartIDCode, authn.MethodMobileID} {
				cfg := Config{Endpoints: testRoutes("classic-init", "classic-status", "mobile-init", "mobile-status")}
				parse := func(Phase, []byte) (Step, error) {
					return Step{Result: Pending, ControlCode: bad, PollEvery: time.Second}, nil
				}
				if method == authn.MethodSmartIDCode {
					cfg.Classic = func() Exchange {
						return Exchange{Init: "classic-init", Status: "classic-status", Parse: parse}
					}
				} else {
					cfg.Mobile = func() Exchange {
						return Exchange{Init: "mobile-init", Status: "mobile-status", Parse: parse}
					}
				}
				b := bindOrFail(t, "native", cfg)
				rt := newScriptedRuntime(base)
				rt.Input = authn.Input{IDCode: testMobileID, Phone: testMobilePhone}
				jsonCalls := 0
				rt.OnJSON = func(key string, in any, out any) error {
					jsonCalls++
					if key == "classic-status" || key == "mobile-status" {
						return errors.New("test: status must not run without a valid comparison code")
					}
					return writeAnswer(out, map[string]any{"pending": true})
				}
				proof, err := runAttempt(t, b, method, rt)
				if err == nil {
					t.Fatal("an invalid comparison code did not stop the attempt")
				}
				if proof != (authn.Proof{}) {
					t.Error("an invalid comparison code returned a proof")
				}
				if jsonCalls != 1 {
					t.Errorf("an invalid comparison code sent %d portal request(s), want only init", jsonCalls)
				}
				if len(rt.Prompts) != 0 {
					t.Errorf("an invalid comparison code showed %d prompt(s), want none", len(rt.Prompts))
				}
			}
		}
	})

	t.Run("authenticated push init rejected", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			method authn.Method
		}{
			{"classic smart-id", authn.MethodSmartIDCode},
			{"mobile-id", authn.MethodMobileID},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := Config{Endpoints: testRoutes("classic-init", "classic-status", "mobile-init", "mobile-status")}
				parse := func(Phase, []byte) (Step, error) {
					return Step{Result: Authenticated}, nil
				}
				if tc.method == authn.MethodSmartIDCode {
					cfg.Classic = func() Exchange {
						return Exchange{Init: "classic-init", Status: "classic-status", Parse: parse}
					}
				} else {
					cfg.Mobile = func() Exchange {
						return Exchange{Init: "mobile-init", Status: "mobile-status", Parse: parse}
					}
				}
				b := bindOrFail(t, "native", cfg)
				rt := newScriptedRuntime(base)
				rt.Input = authn.Input{IDCode: testMobileID, Phone: testMobilePhone}
				calls := 0
				rt.OnJSON = func(key string, in any, out any) error {
					calls++
					return writeAnswer(out, map[string]any{"status": "synthetic"})
				}
				proof, err := runAttempt(t, b, tc.method, rt)
				if err == nil {
					t.Fatal("an authenticated push init was accepted without a comparison code or status poll")
				}
				if proof != (authn.Proof{}) {
					t.Error("an authenticated push init returned a proof")
				}
				if err.Error() != "direct: the answer was not understood" {
					t.Errorf("push init error = %q, want the fixed local message", err.Error())
				}
				if calls != 1 {
					t.Errorf("the attempt sent %d request(s), want only init", calls)
				}
				if len(rt.Prompts) != 0 {
					t.Errorf("an authenticated push init showed %d prompt(s), want none", len(rt.Prompts))
				}
			})
		}
	})

	t.Run("malformed and rejected steps", func(t *testing.T) {
		cases := []struct {
			name    string
			step    Step
			wantMsg string
		}{
			{"zero result", Step{}, "direct: the answer was not understood"},
			{"unknown result", Step{Result: StepResult(200)}, "direct: the answer was not understood"},
			{"refused", Step{Result: Rejected, Failure: "refused"}, "direct: the login was rejected"},
			{"expired", Step{Result: Rejected, Failure: "expired"}, "direct: the login session expired"},
			{"invalid", Step{Result: Rejected, Failure: "invalid"}, "direct: the login was invalid"},
			{"unknown failure", Step{Result: Rejected, Failure: "portal words"}, "direct: the answer was not understood"},
			{"failure on pending", Step{Result: Pending, Failure: "refused"}, "direct: the answer was not understood"},
			{"two frame payloads", Step{Result: Pending, DeviceLink: "SYNTH-LINK", PNGDataURI: "SYNTH-PNG"}, "direct: the answer was not understood"},
			{"code on qr", Step{Result: Pending, ControlCode: testComparison}, "direct: the answer was not understood"},
			{"negative interval", Step{Result: Pending, PollEvery: -time.Second}, "direct: the answer was not understood"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				cfg := Config{
					Endpoints: testRoutes("qr-init", "qr-refresh", "qr-status"),
					QR: func() Exchange {
						return Exchange{
							Init:   "qr-init",
							Status: "qr-status",
							Parse:  func(Phase, []byte) (Step, error) { return tc.step, nil },
						}
					},
				}
				b := bindOrFail(t, "native", cfg)
				rt := newScriptedRuntime(base)
				calls := 0
				rt.OnJSON = func(key string, in any, out any) error {
					calls++
					return writeAnswer(out, map[string]any{"status": "synthetic"})
				}
				proof, err := runAttempt(t, b, authn.MethodSmartIDQR, rt)
				if err == nil {
					t.Fatal("a malformed or rejected step did not end the attempt with an error")
				}
				if proof != (authn.Proof{}) {
					t.Error("a malformed or rejected step returned a proof")
				}
				if err.Error() != tc.wantMsg {
					t.Errorf("step error = %q, want the fixed local message %q", err.Error(), tc.wantMsg)
				}
				if calls != 1 {
					t.Errorf("the attempt sent %d request(s), want only init", calls)
				}
				if len(rt.Prompts) != 0 {
					t.Errorf("the attempt showed %d prompt(s), want none", len(rt.Prompts))
				}
			})
		}
	})

	t.Run("parse error is not retried", func(t *testing.T) {
		boom := errors.New("test: parser refused")
		cfg := Config{
			Endpoints: testRoutes("qr-init", "qr-refresh", "qr-status"),
			QR: func() Exchange {
				return Exchange{
					Init:   "qr-init",
					Status: "qr-status",
					Parse:  func(Phase, []byte) (Step, error) { return Step{}, boom },
				}
			},
		}
		b := bindOrFail(t, "native", cfg)
		rt := newScriptedRuntime(base)
		calls := 0
		rt.OnJSON = func(key string, in any, out any) error {
			calls++
			return writeAnswer(out, map[string]any{"status": "synthetic"})
		}
		proof, err := runAttempt(t, b, authn.MethodSmartIDQR, rt)
		if !errors.Is(err, boom) {
			t.Fatal("the parser's error was not returned")
		}
		if proof != (authn.Proof{}) || calls != 1 {
			t.Error("a failed parser returned a proof or sent another request")
		}
	})
}

// TestPrepareFinalize checks the direct binding's boundary callbacks: both
// refuse a cancelled context or missing portal IO without touching the portal,
// and Finalize accepts only a well-shaped SessionInJar proof.
func TestPrepareFinalize(t *testing.T) {
	base := testBase(t)
	b := bindOrFail(t, "native", qrConfig())
	rt := newScriptedRuntime(base)
	jsonCalls := 0
	rt.OnJSON = func(key string, in any, out any) error {
		jsonCalls++
		return errors.New("test: Prepare and Finalize must not call the portal")
	}
	offer := offerFor(t, b, authn.MethodSmartIDQR)

	start, err := b.Prepare(context.Background(), rt, offer)
	if err != nil {
		t.Fatalf("Prepare failed: %v", err)
	}
	if start != (authn.Start{}) {
		t.Error("a direct Prepare returned a start URL or token it does not declare")
	}
	if _, err := b.Prepare(context.Background(), nil, offer); err == nil {
		t.Error("Prepare accepted a nil PortalIO")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := b.Prepare(ctx, rt, offer); !errors.Is(err, context.Canceled) {
		t.Error("Prepare did not report a cancelled context")
	}

	proof := authn.Proof{Kind: authn.SessionInJar}
	if err := b.Finalize(context.Background(), rt, proof); err != nil {
		t.Fatalf("Finalize refused a SessionInJar proof: %v", err)
	}
	if err := b.Finalize(ctx, rt, proof); !errors.Is(err, context.Canceled) {
		t.Error("Finalize did not report a cancelled context")
	}
	if err := b.Finalize(context.Background(), nil, proof); err == nil {
		t.Error("Finalize accepted a nil PortalIO")
	}
	const marker = "SYNTH-PROOF-MARKER"
	bad := []authn.Proof{
		{Kind: authn.SessionInJar, ReturnToken: marker},
		{Kind: authn.Landed},
		{Kind: authn.ProofKind(200)},
	}
	for i, p := range bad {
		err := b.Finalize(context.Background(), rt, p)
		if err == nil {
			t.Errorf("Finalize accepted malformed proof %d", i)
			continue
		}
		if strings.Contains(err.Error(), marker) {
			t.Errorf("Finalize %d echoed the proof payload", i)
		}
	}
	if jsonCalls != 0 {
		t.Errorf("Prepare and Finalize made %d portal call(s), want none", jsonCalls)
	}
}

// TestContextCheck checks the provider-neutral ContextCheck result: it stops
// a QR exchange without declaring authentication and lets CompleteLogin prove
// the session through the portal context. It is only valid on a status poll.
func TestContextCheck(t *testing.T) {
	base := testBase(t)
	t.Run("status stops without authentication", func(t *testing.T) {
		cfg := Config{
			Endpoints: testRoutes("qr-init", "qr-status"),
			QR: func() Exchange {
				return Exchange{
					Init:   "qr-init",
					Status: "qr-status",
					Parse: func(phase Phase, _ []byte) (Step, error) {
						if phase == Init {
							return Step{Result: Pending, PNGDataURI: "SYNTH-FRAME-0", PollEvery: time.Second}, nil
						}
						return Step{Result: ContextCheck}, nil
					},
				}
			},
		}
		b := bindOrFail(t, "native", cfg)
		rt := newScriptedRuntime(base)
		var calls []string
		rt.OnJSON = func(key string, in any, out any) error {
			calls = append(calls, key)
			return writeAnswer(out, map[string]any{"ok": true})
		}
		proof, err := runAttempt(t, b, authn.MethodSmartIDQR, rt)
		if err != nil {
			t.Fatalf("ContextCheck ended with an error: %v", err)
		}
		if proof != (authn.Proof{Kind: authn.SessionInJar}) {
			t.Error("ContextCheck did not return a SessionInJar proof for CompleteLogin")
		}
		if !reflect.DeepEqual(calls, []string{"qr-init", "qr-status"}) {
			t.Errorf("calls = %v, want init then one status", calls)
		}
		if len(rt.Prompts) != 1 {
			t.Errorf("ContextCheck showed %d prompt(s), want the init frame only", len(rt.Prompts))
		}
	})

	t.Run("init ContextCheck rejected", func(t *testing.T) {
		cfg := Config{
			Endpoints: testRoutes("qr-init", "qr-status"),
			QR: func() Exchange {
				return Exchange{
					Init:   "qr-init",
					Status: "qr-status",
					Parse: func(Phase, []byte) (Step, error) {
						return Step{Result: ContextCheck}, nil
					},
				}
			},
		}
		b := bindOrFail(t, "native", cfg)
		rt := newScriptedRuntime(base)
		rt.OnJSON = func(_ string, _ any, out any) error {
			return writeAnswer(out, map[string]any{"status": "synthetic"})
		}
		proof, err := runAttempt(t, b, authn.MethodSmartIDQR, rt)
		if err == nil || proof != (authn.Proof{}) {
			t.Fatal("ContextCheck on init was accepted")
		}
	})
}

// TestStepErrorsCarryPhase checks that phase failures from the portal answer
// or parser are tagged with the fixed allowlisted phase name, while keeping
// the error chain and fixed message intact.
func TestStepErrorsCarryPhase(t *testing.T) {
	base := testBase(t)
	for _, tc := range []struct {
		name   string
		phase  Phase
		failAt Phase
		keys   []string
	}{
		{"init", Init, Init, []string{"qr-init", "qr-status"}},
		{"refresh", RefreshFrame, RefreshFrame, []string{"qr-init", "qr-refresh", "qr-status"}},
		{"status", PollStatus, PollStatus, []string{"qr-init", "qr-status"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			boom := errors.New("test: phase failure")
			cfg := Config{
				Endpoints: testRoutes(tc.keys...),
				QR: func() Exchange {
					ex := Exchange{Init: "qr-init", Status: "qr-status"}
					if len(tc.keys) == 3 {
						ex.Refresh = "qr-refresh"
					}
					ex.Parse = func(phase Phase, _ []byte) (Step, error) {
						if phase == tc.failAt {
							return Step{}, boom
						}
						step := Step{Result: Pending, PollEvery: time.Second}
						if phase == Init {
							step.PNGDataURI = "SYNTH-FRAME-0"
							if ex.Refresh != "" {
								step.RefreshEvery = time.Second
								step.PollEvery = 5 * time.Second
							}
						}
						if phase == RefreshFrame {
							step.PNGDataURI = "SYNTH-FRAME-1"
							step.PollEvery = 5 * time.Second
						}
						return step, nil
					}
					return ex
				},
			}
			b := bindOrFail(t, "native", cfg)
			rt := newScriptedRuntime(base)
			rt.OnJSON = func(_ string, _ any, out any) error {
				return writeAnswer(out, map[string]any{"status": "synthetic"})
			}
			_, err := runAttempt(t, b, authn.MethodSmartIDQR, rt)
			if !errors.Is(err, boom) {
				t.Fatal("phase failure lost its error chain")
			}
			reporter, ok := err.(interface{ LoginStep() string })
			if !ok || reporter.LoginStep() != tc.name {
				t.Fatalf("phase failure step = %v, want %s", err, tc.name)
			}
		})
	}
}
