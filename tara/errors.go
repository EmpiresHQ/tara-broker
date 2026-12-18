package tara

import (
	"errors"
	"fmt"
)

var (
	// ErrTransport marks a request that failed in the transport: no response
	// arrived. CodeOf reports CodeUpstream for it.
	ErrTransport = errors.New("transport")
	// ErrExpired is returned by a service when the portal's own session check
	// says the session is dead.
	ErrExpired = errors.New("session expired")
	// ErrMaybeExpired is returned by a service when the portal answered 401 or
	// 403 to a request other than the liveness check.
	ErrMaybeExpired = errors.New("unauthorized")
)

// Code is the stable, machine-readable error of the broker. Agents see these
// strings and nothing else.
type Code string

const (
	CodeNotConnected    Code = "not_connected"   // no live session; log in through the dashboard
	CodeDenied          Code = "denied"          // the token may not do this
	CodeActorRefused    Code = "actor_refused"   // the portal refuses to act as this identity
	CodeResourceDenied  Code = "resource_denied" // the portal refuses this data for this identity
	CodeBlocked         Code = "blocked"         // the portal's firewall refused the request; retry later
	CodeBadRequest      Code = "bad_request"     // unknown service, tool or argument
	CodeQueueFull       Code = "queue_full"
	CodeTimeout         Code = "timeout"
	CodeUpstream        Code = "upstream_failure" // the portal failed or answered something unexpected
	CodeStorage         Code = "storage_failed"
	CodeDeliveryUnknown Code = "delivery_unknown" // a write was dispatched but its result was lost
)

// deliveryUnknownMessage is the fixed answer of a named clinical write whose
// result was lost after dispatch (contracts section 7). It checks the
// conversation instead of prescribing another send.
const deliveryUnknownMessage = "delivery unknown, check the conversation before sending again"

// deliveryUnknownError is the fixed answer of a named clinical write whose
// result was lost after dispatch: the portal may already have carried it out.
func deliveryUnknownError() error {
	return Errf(CodeDeliveryUnknown, "%s", deliveryUnknownMessage)
}

// Error is the one error type that crosses package boundaries. Msg is written
// by us: it never holds a response body, a cookie, a token or a personal code.
type Error struct {
	Code Code
	Msg  string // safe for agents: never contains portal response text
}

func (e *Error) Error() string {
	return string(e.Code) + ": " + e.Msg
}

// Errf builds an Error whose message is formatted here, in our own words.
func Errf(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// CodeOf reports the code of err. Any other non-nil error is CodeUpstream.
func CodeOf(err error) Code {
	if err == nil {
		return ""
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return CodeUpstream
}
