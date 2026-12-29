package tara

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

func TestCodeOf(t *testing.T) {
	wrapped := fmt.Errorf("calling %s: %w", "tool", &Error{Code: CodeDenied, Msg: "not granted"})
	cases := []struct {
		name string
		err  error
		want Code
	}{
		{"nil", nil, ""},
		{"Error", &Error{Code: CodeNotConnected, Msg: "no session"}, CodeNotConnected},
		{"wrapped Error", wrapped, CodeDenied},
		{"plain error", errors.New("something the standard library said"), CodeUpstream},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := CodeOf(c.err); got != c.want {
				t.Errorf("CodeOf = %q, want %q", got, c.want)
			}
		})
	}
}

// mustErr fails the test when Errf returned nil, so that the checks below
// report a missing error instead of panicking on a nil receiver.
func mustErr(t *testing.T, code Code, format string, args ...any) *Error {
	t.Helper()
	e := Errf(code, format, args...)
	if e == nil {
		t.Fatalf("Errf(%q, %q) = nil, want an *Error", code, format)
	}
	return e
}

func TestErrorString(t *testing.T) {
	if got, want := mustErr(t, CodeBadRequest, "unknown %s", "service").Error(), "bad_request: unknown service"; got != want {
		t.Errorf("Errf(...).Error() = %q, want %q", got, want)
	}
	if got, want := mustErr(t, CodeStorage, "could not save").Error(), "storage_failed: could not save"; got != want {
		t.Errorf("Errf(...).Error() = %q, want %q", got, want)
	}
	if got, want := (&Error{Code: CodeTimeout, Msg: "too late"}).Error(), "timeout: too late"; got != want {
		t.Errorf("Error.Error() = %q, want %q", got, want)
	}
	e := mustErr(t, CodeQueueFull, "queue is full")
	if e.Code != CodeQueueFull {
		t.Errorf("Errf(...).Code = %q, want %q", e.Code, CodeQueueFull)
	}
	if got, want := e.Msg, "queue is full"; got != want {
		t.Errorf("Errf(...).Msg = %q, want %q", got, want)
	}
}

// TestRealClockHasNoMonotonicReading sits in this file because E3-T1 lists
// errors_test.go and token_test.go as its only test files.
func TestRealClockHasNoMonotonicReading(t *testing.T) {
	before := time.Now()
	got := RealClock{}.Now()
	after := time.Now()
	if s := got.String(); strings.Contains(s, "m=") {
		t.Errorf("RealClock.Now() = %q, want no monotonic reading (Round(0))", s)
	}
	// Round(0) drops the reading and keeps the wall clock, so a stub that
	// returns the zero time must fail here instead of passing the check above.
	if got.Before(before.Add(-time.Second)) || got.After(after.Add(time.Second)) {
		t.Errorf("RealClock.Now() = %v, want a time between %v and %v", got, before, after)
	}
}

// TestDeliveryUnknownError: the lost-write error carries the fixed code and the
// fixed message of contracts section 7, never text from a portal or a plugin.
func TestDeliveryUnknownError(t *testing.T) {
	err := deliveryUnknownError()
	if err == nil {
		t.Fatalf("deliveryUnknownError returned nil, want an error")
	}
	if got := CodeOf(err); got != CodeDeliveryUnknown {
		t.Errorf("CodeOf(deliveryUnknownError) = %q, want %q", got, CodeDeliveryUnknown)
	}
	var own *Error
	if !errors.As(err, &own) || own.Code != CodeDeliveryUnknown {
		t.Fatalf("deliveryUnknownError did not return our delivery_unknown error")
	}
	if got, want := own.Msg, "delivery unknown, check the conversation before sending again"; got != want {
		t.Errorf("deliveryUnknownError message = %q, want %q", got, want)
	}
	if got, want := err.Error(), "delivery_unknown: delivery unknown, check the conversation before sending again"; got != want {
		t.Errorf("deliveryUnknownError = %q, want %q", got, want)
	}
}

// TestPortalDeliveryUnknownMessagePreserved checks that the portal write
// advice is registered as a safe delivery_unknown message and keeps its code
// and text through the core's error shaping.
func TestPortalDeliveryUnknownMessagePreserved(t *testing.T) {
	got := shapeError(Errf(CodeDeliveryUnknown, "%s", PortalUnknownMessage))
	if CodeOf(got) != CodeDeliveryUnknown {
		t.Fatalf("CodeOf(err) = %q, want %q", CodeOf(got), CodeDeliveryUnknown)
	}
	want := "delivery_unknown: " + PortalUnknownMessage
	if got == nil || got.Error() != want {
		t.Fatalf("shaped error = %v, want %q", got, want)
	}
}

// markerRefreshService is the test plugin whose refresh fails with a marker
// inside its error. The core must log only fixed local text.
type markerRefreshService struct {
	*testService
	code   Code
	marker string
}

func (s *markerRefreshService) Refresh(ctx context.Context, c Client) (time.Time, error) {
	if _, err := s.testService.Refresh(ctx, c); err != nil {
		return time.Time{}, err
	}
	return time.Time{}, Errf(s.code, "%s", s.marker)
}

// TestErrorMarkerNeverLogged scans returned errors and every log line for
// plugin marker text: an arbitrary plugin message, code or panic value must
// never reach an agent or the log.
func TestErrorMarkerNeverLogged(t *testing.T) {
	const marker = "MARKER-NEVER-LOG-9f3c"

	assertClean := func(t *testing.T, err error, wantCode Code, wantText string, sink *logSink) {
		t.Helper()
		if CodeOf(err) != wantCode {
			t.Fatalf("error code = %q, want %q", CodeOf(err), wantCode)
		}
		if err == nil || err.Error() != wantText {
			t.Fatalf("error text has %d bytes, want the fixed local text of %d bytes",
				len(errString(err)), len(wantText))
		}
		if strings.Contains(errString(err), marker) {
			t.Fatal("the returned error contains the plugin marker")
		}
		if sink != nil && strings.Contains(sink.allText(), marker) {
			t.Fatal("a log line contains the plugin marker")
		}
	}

	t.Run("handler error", func(t *testing.T) {
		f, _, sink := newLoggedRefreshTest(t)
		_, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
			func(context.Context, *Op) (any, error) {
				return nil, Errf(CodeUpstream, "%s", marker)
			})
		assertClean(t, err, CodeUpstream, "upstream_failure: upstream failure", sink)
	})

	t.Run("unknown plugin code", func(t *testing.T) {
		f, _, sink := newLoggedRefreshTest(t)
		_, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
			func(context.Context, *Op) (any, error) {
				return nil, Errf(Code(marker), "%s", marker)
			})
		assertClean(t, err, CodeUpstream, "upstream_failure: upstream failure", sink)
	})

	t.Run("handler panic", func(t *testing.T) {
		f, _, sink := newLoggedRefreshTest(t)
		_, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
			func(context.Context, *Op) (any, error) {
				panic(marker)
			})
		assertClean(t, err, CodeUpstream, "upstream_failure: internal error", sink)
	})

	t.Run("refresh diagnostic", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		sink := &logSink{}
		def := &markerRefreshService{testService: newTestService(p), code: CodeUpstream, marker: marker}
		opts := testCoreOptions(st, p, def)
		opts.Logger = slog.New(sink)
		c, err := New(opts)
		if err != nil {
			t.Fatalf("New returned an error: %v", err)
		}
		if err := c.Start(); err != nil {
			t.Fatalf("Start returned an error: %v", err)
		}
		t.Cleanup(c.Close)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service returned an error")
		}
		start := connectForRefresh(t, c, p)
		f := &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: start}
		advanceToRefresh(t, f)
		waitFor(t, "the marker refresh was not logged", func() bool {
			return len(sink.withMessage("refresh failed")) > 0
		})
		records := sink.withMessage("refresh failed")
		if got := stringAttr(t, records[0], "code"); got != string(CodeUpstream) {
			t.Fatalf("refresh failed logged code %q, want %q", got, CodeUpstream)
		}
		if got := stringAttr(t, records[0], "error"); got != "upstream_failure: upstream failure" {
			t.Fatalf("refresh failed logged error %q, want the fixed local text", got)
		}
		if strings.Contains(sink.allText(), marker) {
			t.Fatal("a refresh log line contains the plugin marker")
		}
	})

	t.Run("unknown refresh code", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		sink := &logSink{}
		def := &markerRefreshService{testService: newTestService(p), code: Code(marker), marker: marker}
		opts := testCoreOptions(st, p, def)
		opts.Logger = slog.New(sink)
		c, err := New(opts)
		if err != nil {
			t.Fatalf("New returned an error: %v", err)
		}
		if err := c.Start(); err != nil {
			t.Fatalf("Start returned an error: %v", err)
		}
		t.Cleanup(c.Close)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service returned an error")
		}
		start := connectForRefresh(t, c, p)
		f := &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: start}
		advanceToRefresh(t, f)
		waitFor(t, "the marker refresh was not logged", func() bool {
			return len(sink.withMessage("refresh failed")) > 0
		})
		records := sink.withMessage("refresh failed")
		if got := stringAttr(t, records[0], "code"); got != string(CodeUpstream) {
			t.Fatalf("refresh failed logged code %q, want %q", got, CodeUpstream)
		}
		if strings.Contains(sink.allText(), marker) {
			t.Fatal("a refresh log line contains the plugin marker code")
		}
	})

	t.Run("self verifier error", func(t *testing.T) {
		f, def := newSelfOnlyTest(t)
		def.setSelf(Actor{}, Errf(CodeUpstream, "%s", marker))
		f.p.ResetRequests()
		ran, err := runSelfData(t, f, "")
		if ran {
			t.Fatal("the handler ran after VerifySelf failed")
		}
		if err == nil || err.Error() != "upstream_failure: identity check failed" {
			t.Fatalf("a failed VerifySelf gave code %q, want the fixed identity check failure", CodeOf(err))
		}
		if strings.Contains(err.Error(), marker) {
			t.Fatal("a failed VerifySelf error contains the plugin marker")
		}
		if got := len(dataRequests(f.p)); got != 0 {
			t.Fatalf("a failed VerifySelf sent %d data request(s), want none", got)
		}
	})

	t.Run("completion error", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		st := testStore(t)
		def := &markerCompleteService{testService: newTestService(p), marker: marker}
		c := newTestCore(t, st, p, def)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service returned an error")
		}
		s := testSvc(t, c)
		session := p.NewSession(testPrincipalID)
		deadline := p.Clock.Now().Add(LoginTimeout)
		attempt := startAttempt(t, s, "marker-proof", deadline)
		published, detail := c.completePortalAttempt(context.Background(), s, attempt, portalJar(t, p, session), deadline)
		if published {
			t.Fatal("a completion with a marker error published a session")
		}
		if attempt.view.State != loginStateFailed || attempt.view.Error != loginMsgNotCompleted {
			t.Fatalf("a marker completion ended in state %q with error %q, want the fixed failure",
				attempt.view.State, attempt.view.Error)
		}
		if strings.Contains(attempt.view.Error, marker) || strings.Contains(detail.step, marker) || strings.Contains(detail.class, marker) {
			t.Fatal("a completion diagnostic contains the plugin marker")
		}
		if _, ok := storedRow(t, st); ok {
			t.Fatal("a marker completion stored a session")
		}
	})
}

// markerCompleteService fails CompleteLogin with a marker text.
type markerCompleteService struct {
	*testService
	marker string
}

func (s *markerCompleteService) CompleteLogin(context.Context, Client) (Actor, time.Time, error) {
	return Actor{}, time.Time{}, Errf(CodeUpstream, "%s", s.marker)
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// TestDocumentedSafeMessagesPreserved checks that the safe fixed messages of
// the reviewed plugins keep their text and code through the core's error
// shaping instead of collapsing to the generic per-code fallback.
func TestDocumentedSafeMessagesPreserved(t *testing.T) {
	cases := []struct {
		msg  string
		code Code
	}{
		{"invalid from date", CodeBadRequest},
		{"invalid to date", CodeBadRequest},
		{"invalid date date", CodeBadRequest},
		{"limit must be between 1 and 1000", CodeBadRequest},
		{"the portal refused this fine: OK_NO_DATA", CodeBadRequest},
		{"the portal refused this fine: OK_NOT_ACCEPTED", CodeBadRequest},
		{"the portal refused this fine: FORBIDDEN", CodeBadRequest},
		{"the portal refused this fine: BAD_REQUEST", CodeBadRequest},
		{"the portal refused this fine: INVALID_DATASET", CodeBadRequest},
		{"the portal refused this fine: CANNOT_SERVE", CodeBadRequest},
		{"the portal refused this search", CodeBadRequest},
		{"unknown id: pass record_id of a history item unchanged", CodeBadRequest},
		{"slot_id must be the id of a time from the slots tool", CodeBadRequest},
		{"payor must be ORG or PAT", CodeBadRequest},
		{"a paid time takes no referral_id", CodeBadRequest},
		{"referral_id must be <root>_<extension>, at most 128 bytes and without control characters", CodeBadRequest},
		{"set the booking e-mail on the dashboard's Login details page", CodeBadRequest},
		{"set the booking phone on the dashboard's Login details page", CodeBadRequest},
		{"the booking phone must be an Estonian number starting with +372", CodeBadRequest},
		{"the time is taken, search again", CodeBadRequest},
		{"appointment_id must be the id of an appointment from the appointments tool", CodeBadRequest},
		{"no such appointment; nothing was cancelled", CodeBadRequest},
		{"this appointment can only be cancelled through the clinic; nothing was cancelled", CodeBadRequest},
		{"the appointment may or may not be cancelled; check the appointments tool", CodeDeliveryUnknown},
		{"the time could not be held; nothing was booked", CodeUpstream},
		{"the booking may or may not exist; check the appointments tool, do not book again", CodeDeliveryUnknown},
		{PortalUnknownMessage, CodeDeliveryUnknown},
	}
	for _, tc := range cases {
		got := shapeError(Errf(tc.code, "%s", tc.msg))
		if CodeOf(got) != tc.code {
			t.Fatalf("documented message %q got code %q, want %q", tc.msg, CodeOf(got), tc.code)
		}
		if got == nil || got.Error() != string(tc.code)+": "+tc.msg {
			t.Fatalf("documented message %q lost its fixed text", tc.msg)
		}
	}
}
