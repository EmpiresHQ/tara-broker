package tara

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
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
