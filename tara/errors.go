package tara

import (
	"errors"
	"fmt"
	"strings"

	"github.com/EmpiresHQ/tara-broker/store"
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

// BookingUnknownMessage and CancelUnknownMessage are the only other texts a lost
// write may carry: an appointment has no conversation, the appointments tool
// shows whether it exists.
const BookingUnknownMessage = "the booking may or may not exist; check the appointments tool, do not book again"

// CancelUnknownMessage is the answer of a cancellation whose result was lost.
const CancelUnknownMessage = "the appointment may or may not be cancelled; check the appointments tool"

// PortalUnknownMessage is the answer of a lost write to a portal without a
// conversation: check the portal itself before sending again.
const PortalUnknownMessage = "delivery unknown, check on the portal before sending again"

// CSRFMissingMessage is the fixed refusal of a named write whose declared CSRF
// cookie is missing or cannot be used. The session stays connected for reads
// and renewal.
const CSRFMissingMessage = "log in again through the dashboard"

// deliveryUnknownError is the fixed answer of a named clinical write whose
// result was lost after dispatch: the portal may already have carried it out.
func deliveryUnknownError() error {
	return Errf(CodeDeliveryUnknown, "%s", deliveryUnknownMessage)
}

// csrfMissingError is the fixed refusal of a named write that has no usable
// declared CSRF cookie or cannot be bound to the exact portal origin.
func csrfMissingError() error {
	return Errf(CodeNotConnected, "%s", CSRFMissingMessage)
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

// CodeOf reports the code of err. Any other non-nil error is CodeUpstream,
// and so is a plugin error whose code is not one of the declared codes.
func CodeOf(err error) Code {
	if err == nil {
		return ""
	}
	var e *Error
	if errors.As(err, &e) && e != nil && knownCode(e.Code) {
		return e.Code
	}
	return CodeUpstream
}

// knownCode reports whether c is one of the stable codes of contracts section
// 3. A plugin cannot invent a code, so an unknown string never reaches an
// agent or a log line.
func knownCode(c Code) bool {
	switch c {
	case CodeNotConnected, CodeDenied, CodeActorRefused, CodeResourceDenied,
		CodeBlocked, CodeBadRequest, CodeQueueFull, CodeTimeout, CodeUpstream,
		CodeStorage, CodeDeliveryUnknown:
		return true
	}
	return false
}

// defaultMessages are the fixed local messages of the stable codes: the only
// text an arbitrary plugin error can turn into.
var defaultMessages = map[Code]string{
	CodeNotConnected:    "log in through the dashboard",
	CodeDenied:          "the token may not do this",
	CodeActorRefused:    "the portal does not allow acting as this identity",
	CodeResourceDenied:  "the portal refused this request",
	CodeBlocked:         "the portal's firewall refused the request; retry later",
	CodeBadRequest:      "invalid request",
	CodeQueueFull:       "too many operations are waiting",
	CodeTimeout:         "request timed out",
	CodeUpstream:        "upstream failure",
	CodeStorage:         "could not save state",
	CodeDeliveryUnknown: deliveryUnknownMessage,
}

// errorKey is one explicitly allowed (code, message) pair. Every fixed
// message our own core and reviewed plugins may produce is listed here with
// its code; anything else from a plugin is replaced by defaultMessages.
type errorKey struct {
	code Code
	msg  string
}

// safeMessages is the explicit mapping of known safe messages. A plugin error
// carrying any other text cannot leak it to an agent or a log line.
var safeMessages = map[errorKey]bool{
	// The book and cancel_appointment tools of services/health.
	{code: CodeDeliveryUnknown, msg: CancelUnknownMessage}:                                                                  true,
	{code: CodeBadRequest, msg: "appointment_id must be the id of an appointment from the appointments tool"}:               true,
	{code: CodeBadRequest, msg: "no such appointment; nothing was cancelled"}:                                               true,
	{code: CodeBadRequest, msg: "this appointment can only be cancelled through the clinic; nothing was cancelled"}:         true,
	{code: CodeDeliveryUnknown, msg: BookingUnknownMessage}:                                                                 true,
	{code: CodeBadRequest, msg: "slot_id must be the id of a time from the slots tool"}:                                     true,
	{code: CodeBadRequest, msg: "payor must be ORG or PAT"}:                                                                 true,
	{code: CodeBadRequest, msg: "a paid time takes no referral_id"}:                                                         true,
	{code: CodeBadRequest, msg: "referral_id must be <root>_<extension>, at most 128 bytes and without control characters"}: true,
	{code: CodeBadRequest, msg: "set the booking e-mail on the dashboard's Login details page"}:                             true,
	{code: CodeBadRequest, msg: "set the booking phone on the dashboard's Login details page"}:                              true,
	{code: CodeBadRequest, msg: "the booking phone must be an Estonian number starting with +372"}:                          true,
	{code: CodeBadRequest, msg: "the time is taken, search again"}:                                                          true,
	{code: CodeUpstream, msg: "the time could not be held; nothing was booked"}:                                             true,

	{code: CodeDenied, msg: "the token may not do this"}:                                                                  true,
	{code: CodeUpstream, msg: "service declares two identity strategies"}:                                                 true,
	{code: CodeActorRefused, msg: "the actor is not a person"}:                                                            true,
	{code: CodeActorRefused, msg: "the portal does not allow acting as this identity"}:                                    true,
	{code: CodeActorRefused, msg: "this service has no other identities"}:                                                 true,
	{code: CodeActorRefused, msg: "unknown actor"}:                                                                        true,
	{code: CodeBadRequest, msg: "a service has no name"}:                                                                  true,
	{code: CodeBadRequest, msg: "agent is required"}:                                                                      true,
	{code: CodeBadRequest, msg: "ambiguous request body"}:                                                                 true,
	{code: CodeBadRequest, msg: "args must be an object"}:                                                                 true,
	{code: CodeBadRequest, msg: "at least one service is required"}:                                                       true,
	{code: CodeBadRequest, msg: "care report has an invalid platform host"}:                                               true,
	{code: CodeBadRequest, msg: "care report has an invalid practice registration"}:                                       true,
	{code: CodeBadRequest, msg: "care report has no GP code"}:                                                             true,
	{code: CodeBadRequest, msg: "care report is not a person"}:                                                            true,
	{code: CodeBadRequest, msg: "care report is not authenticated"}:                                                       true,
	{code: CodeBadRequest, msg: "care reporting is not enabled"}:                                                          true,
	{code: CodeBadRequest, msg: "client is nil"}:                                                                          true,
	{code: CodeBadRequest, msg: "client is not usable"}:                                                                   true,
	{code: CodeBadRequest, msg: "conflicting care report"}:                                                                true,
	{code: CodeBadRequest, msg: "conflicting self report"}:                                                                true,
	{code: CodeBadRequest, msg: "context is nil"}:                                                                         true,
	{code: CodeBadRequest, msg: "cookie rule has no usable name"}:                                                         true,
	{code: CodeBadRequest, msg: "could not build the confirmation body"}:                                                  true,
	{code: CodeBadRequest, msg: "could not build the request"}:                                                            true,
	{code: CodeBadRequest, msg: "could not build the switch body"}:                                                        true,
	{code: CodeBadRequest, msg: "could not start a login"}:                                                                true,
	{code: CodeBadRequest, msg: "counties must be up to 20 codes of 1 to 4 digits"}:                                       true,
	{code: CodeBadRequest, msg: "duplicate binding key"}:                                                                  true,
	{code: CodeBadRequest, msg: "duplicate header"}:                                                                       true,
	{code: CodeBadRequest, msg: "duplicate platform code"}:                                                                true,
	{code: CodeBadRequest, msg: "duplicate platform host"}:                                                                true,
	{code: CodeBadRequest, msg: "duplicate practice registration"}:                                                        true,
	{code: CodeBadRequest, msg: "eesti.ee is acting as a company in this session; switch back to yourself on the portal"}: true,
	{code: CodeBadRequest, msg: "endpoint has no name"}:                                                                   true,
	{code: CodeBadRequest, msg: "endpoint not available to tools"}:                                                        true,
	{code: CodeBadRequest, msg: "from is after to"}:                                                                       true,
	{code: CodeBadRequest, msg: "from must be a date in YYYY-MM-DD form"}:                                                 true,
	{code: CodeBadRequest, msg: "from must not be before today"}:                                                          true,
	{code: CodeBadRequest, msg: "header not allowed"}:                                                                     true,
	{code: CodeBadRequest, msg: "id is required"}:                                                                         true,
	{code: CodeBadRequest, msg: "id must not be blank"}:                                                                   true,
	{code: CodeBadRequest, msg: "identity is required"}:                                                                   true,
	{code: CodeBadRequest, msg: "invalid arguments"}:                                                                      true,
	{code: CodeBadRequest, msg: "invalid browser login arguments"}:                                                        true,
	{code: CodeBadRequest, msg: "invalid from date"}:                                                                      true,
	{code: CodeBadRequest, msg: "invalid to date"}:                                                                        true,
	{code: CodeBadRequest, msg: "invalid date date"}:                                                                      true,
	{code: CodeBadRequest, msg: "limit must be between 1 and 1000"}:                                                       true,
	{code: CodeBadRequest, msg: "the portal refused this fine: OK_NO_DATA"}:                                               true,
	{code: CodeBadRequest, msg: "the portal refused this fine: OK_NOT_ACCEPTED"}:                                          true,
	{code: CodeBadRequest, msg: "the portal refused this fine: FORBIDDEN"}:                                                true,
	{code: CodeBadRequest, msg: "the portal refused this fine: BAD_REQUEST"}:                                              true,
	{code: CodeBadRequest, msg: "the portal refused this fine: INVALID_DATASET"}:                                          true,
	{code: CodeBadRequest, msg: "the portal refused this fine: CANNOT_SERVE"}:                                             true,
	{code: CodeBadRequest, msg: "the portal refused this search"}:                                                         true,
	{code: CodeBadRequest, msg: "unknown id: pass record_id of a history item unchanged"}:                                 true,
	{code: CodeBadRequest, msg: "invalid fine number"}:                                                                    true,
	{code: CodeBadRequest, msg: "invalid register code"}:                                                                  true,
	{code: CodeBadRequest, msg: "invalid request body"}:                                                                   true,
	{code: CodeBadRequest, msg: "kind must be examination, ambulance or epicrisis"}:                                       true,
	{code: CodeBadRequest, msg: "login binding has no provider"}:                                                          true,
	{code: CodeBadRequest, msg: "login binding is not available"}:                                                         true,
	{code: CodeBadRequest, msg: "login details are not accepted for this method"}:                                         true,
	{code: CodeBadRequest, msg: "login details are not accepted for this source"}:                                         true,
	{code: CodeBadRequest, msg: "login method is not offered"}:                                                            true,
	{code: CodeBadRequest, msg: "login plan has no binding"}:                                                              true,
	{code: CodeBadRequest, msg: "login selection is ambiguous"}:                                                           true,
	{code: CodeBadRequest, msg: "months_ahead must be between 0 and 24"}:                                                  true,
	{code: CodeBadRequest, msg: "months_back must be between 0 and 60"}:                                                   true,
	{code: CodeBadRequest, msg: "multiplexed POST requires a body validator"}:                                             true,
	{code: CodeBadRequest, msg: "no browser interaction is waiting"}:                                                      true,
	{code: CodeBadRequest, msg: "no operation"}:                                                                           true,
	{code: CodeBadRequest, msg: "no providers to compile"}:                                                                true,
	{code: CodeBadRequest, msg: "no such login attempt"}:                                                                  true,
	{code: CodeBadRequest, msg: "not the browser controller of this login"}:                                               true,
	{code: CodeBadRequest, msg: "offset out of range"}:                                                                    true,
	{code: CodeBadRequest, msg: "operation has no subject"}:                                                               true,
	{code: CodeBadRequest, msg: "operation is nil"}:                                                                       true,
	{code: CodeBadRequest, msg: "operation is over"}:                                                                      true,
	{code: CodeBadRequest, msg: "origin does not parse"}:                                                                  true,
	{code: CodeBadRequest, msg: "origin has a fragment"}:                                                                  true,
	{code: CodeBadRequest, msg: "origin has a path"}:                                                                      true,
	{code: CodeBadRequest, msg: "origin has a query"}:                                                                     true,
	{code: CodeBadRequest, msg: "origin has no host"}:                                                                     true,
	{code: CodeBadRequest, msg: "origin scheme must be https"}:                                                            true,
	{code: CodeBadRequest, msg: "page must be at least 1"}:                                                                true,
	{code: CodeBadRequest, msg: "passive has no schedule to declare"}:                                                     true,
	{code: CodeBadRequest, msg: "path arguments do not match"}:                                                            true,
	{code: CodeBadRequest, msg: "phone hint is not a phone number"}:                                                       true,
	{code: CodeBadRequest, msg: "platform claims have no service name"}:                                                   true,
	{code: CodeBadRequest, msg: "platform code is empty"}:                                                                 true,
	{code: CodeBadRequest, msg: "platform host is not a normalized DNS host"}:                                             true,
	{code: CodeBadRequest, msg: "portal origin does not parse"}:                                                           true,
	{code: CodeBadRequest, msg: "practice registration is not eight ASCII digits"}:                                        true,
	{code: CodeBadRequest, msg: "practice report has an invalid GP code"}:                                                 true,
	{code: CodeBadRequest, msg: "practice report has an invalid local GP"}:                                                true,
	{code: CodeBadRequest, msg: "practice report has an invalid local practice"}:                                          true,
	{code: CodeBadRequest, msg: "practice report has an invalid membership"}:                                              true,
	{code: CodeBadRequest, msg: "practice report has an invalid practice registration"}:                                   true,
	{code: CodeBadRequest, msg: "practice report has no local practice"}:                                                  true,
	{code: CodeBadRequest, msg: "practice report is not a person"}:                                                        true,
	{code: CodeBadRequest, msg: "practice report is not authenticated"}:                                                   true,
	{code: CodeBadRequest, msg: "practice reporting is not enabled"}:                                                      true,
	{code: CodeBadRequest, msg: "principal is required"}:                                                                  true,
	{code: CodeBadRequest, msg: "probe estimate must be longer than its interval"}:                                        true,
	{code: CodeBadRequest, msg: "probe needs a positive interval"}:                                                        true,
	{code: CodeBadRequest, msg: "providers must be up to 20 codes of 8 digits"}:                                           true,
	{code: CodeBadRequest, msg: "query must be 3 to 64 characters"}:                                                       true,
	{code: CodeBadRequest, msg: "query parameter not declared"}:                                                           true,
	{code: CodeBadRequest, msg: "query parameter repeated"}:                                                               true,
	{code: CodeBadRequest, msg: "renew margin must be shorter than its maximum age"}:                                      true,
	{code: CodeBadRequest, msg: "renew needs a positive margin"}:                                                          true,
	{code: CodeBadRequest, msg: "request body too large"}:                                                                 true,
	{code: CodeBadRequest, msg: "request headers too large"}:                                                              true,
	{code: CodeBadRequest, msg: "self report is not a person"}:                                                            true,
	{code: CodeBadRequest, msg: "self report needs an actor id"}:                                                          true,
	{code: CodeBadRequest, msg: "service has no identity interface"}:                                                      true,
	{code: CodeBadRequest, msg: "service has no name"}:                                                                    true,
	{code: CodeBadRequest, msg: "service is missing"}:                                                                     true,
	{code: CodeBadRequest, msg: "service is nil"}:                                                                         true,
	{code: CodeBadRequest, msg: "service is not waiting for a login"}:                                                     true,
	{code: CodeBadRequest, msg: "service is required"}:                                                                    true,
	{code: CodeBadRequest, msg: "service must be 3 to 12 capital letters or digits"}:                                      true,
	{code: CodeBadRequest, msg: "session binding is not available"}:                                                       true,
	{code: CodeBadRequest, msg: "session policy has a negative interval"}:                                                 true,
	{code: CodeBadRequest, msg: "session policy has no maintenance mode"}:                                                 true,
	{code: CodeBadRequest, msg: "since must be a date in YYYY-MM-DD form"}:                                                true,
	{code: CodeBadRequest, msg: "store is required"}:                                                                      true,
	{code: CodeBadRequest, msg: "the browser interaction is over"}:                                                        true,
	{code: CodeBadRequest, msg: "the browser result does not match the launch"}:                                           true,
	{code: CodeBadRequest, msg: "the browser result was already submitted"}:                                               true,
	{code: CodeBadRequest, msg: "the login attempt already has a controller"}:                                             true,
	{code: CodeBadRequest, msg: "the portal refused this fine"}:                                                           true,
	{code: CodeBadRequest, msg: "the providers hold a nil provider"}:                                                      true,
	{code: CodeBadRequest, msg: "the window must be at most 12 months"}:                                                   true,
	{code: CodeBadRequest, msg: "this login may not use a browser"}:                                                       true,
	{code: CodeBadRequest, msg: "time_of_day must be any, morning, afternoon or evening"}:                                 true,
	{code: CodeBadRequest, msg: "to must be a date in YYYY-MM-DD form"}:                                                   true,
	{code: CodeBadRequest, msg: "to must not be before from"}:                                                             true,
	{code: CodeBadRequest, msg: "too many registers"}:                                                                     true,
	{code: CodeBadRequest, msg: "too many requests for this operation"}:                                                   true,
	{code: CodeBadRequest, msg: "tool is required"}:                                                                       true,
	{code: CodeBadRequest, msg: "undeclared endpoint"}:                                                                    true,
	{code: CodeBadRequest, msg: "unknown fine number"}:                                                                    true,
	{code: CodeBadRequest, msg: "unknown login method"}:                                                                   true,
	{code: CodeBadRequest, msg: "unknown service"}:                                                                        true,
	{code: CodeBadRequest, msg: "unknown tool"}:                                                                           true,
	{code: CodeBadRequest, msg: "unsafe header value"}:                                                                    true,
	{code: CodeBadRequest, msg: "weekdays must be up to 7 of MONDAY to SUNDAY"}:                                           true,
	{code: CodeBlocked, msg: "the portal's firewall refused the request; retry later"}:                                    true,
	{code: CodeDenied, msg: "no access to this service"}:                                                                  true,
	{code: CodeDenied, msg: "not allowed to act as this identity"}:                                                        true,
	{code: CodeDenied, msg: "not allowed to use this token"}:                                                              true,
	{code: CodeDenied, msg: "not allowed to use this tool"}:                                                               true,
	{code: CodeDenied, msg: "unauthenticated"}:                                                                            true,
	{code: CodeNotConnected, msg: "log in through the dashboard"}:                                                         true,
	{code: CodeNotConnected, msg: store.LockedMessage}:                                                                    true,
	{code: CodeNotConnected, msg: "recovering"}:                                                                           true,
	{code: CodeNotConnected, msg: "service disabled"}:                                                                     true,
	{code: CodeNotConnected, msg: "session changed"}:                                                                      true,
	{code: CodeNotConnected, msg: "session expired"}:                                                                      true,
	{code: CodeNotConnected, msg: "session is missing"}:                                                                   true,
	{code: CodeNotConnected, msg: "shutting down"}:                                                                        true,
	{code: CodeQueueFull, msg: "too many operations are waiting"}:                                                         true,
	{code: CodeResourceDenied, msg: "not found"}:                                                                          true,
	{code: CodeResourceDenied, msg: "resource denied"}:                                                                    true,
	{code: CodeResourceDenied, msg: "the portal refused this request"}:                                                    true,
	{code: CodeStorage, msg: "audit unavailable"}:                                                                         true,
	{code: CodeStorage, msg: "could not audit the login"}:                                                                 true,
	{code: CodeStorage, msg: "could not check the login authorization"}:                                                   true,
	{code: CodeStorage, msg: "could not check the token"}:                                                                 true,
	{code: CodeStorage, msg: "could not read care history"}:                                                               true,
	{code: CodeStorage, msg: "could not read state"}:                                                                      true,
	{code: CodeStorage, msg: "could not read the actor list"}:                                                             true,
	{code: CodeStorage, msg: "could not read the owner login details"}:                                                    true,
	{code: CodeStorage, msg: "could not save"}:                                                                            true,
	{code: CodeStorage, msg: "could not save state"}:                                                                      true,
	{code: CodeStorage, msg: "could not save the actor list"}:                                                             true,
	{code: CodeStorage, msg: "could not save the session"}:                                                                true,
	{code: CodeStorage, msg: "storage unavailable"}:                                                                       true,
	{code: CodeStorage, msg: "store is not available"}:                                                                    true,
	{code: CodeTimeout, msg: "caller gave up"}:                                                                            true,
	{code: CodeTimeout, msg: "discovery stopped"}:                                                                         true,
	{code: CodeTimeout, msg: "not enough time to switch identity"}:                                                        true,
	{code: CodeTimeout, msg: "request timed out"}:                                                                         true,
	{code: CodeTimeout, msg: "self report was canceled"}:                                                                  true,
	{code: CodeTimeout, msg: "session about to expire"}:                                                                   true,
	{code: CodeTimeout, msg: "shutting down"}:                                                                             true,
	{code: CodeTimeout, msg: "the browser login timed out"}:                                                               true,
	{code: CodeUpstream, msg: "ambiguous answer"}:                                                                         true,
	{code: CodeUpstream, msg: "cannot generate correlation id"}:                                                           true,
	{code: CodeUpstream, msg: "could not build the search body"}:                                                          true,
	{code: CodeUpstream, msg: "could not check the session"}:                                                              true,
	{code: CodeUpstream, msg: "could not read the current user"}:                                                          true,
	{code: CodeUpstream, msg: "could not read the representatives"}:                                                       true,
	{code: CodeUpstream, msg: "could not refresh the session"}:                                                            true,
	{code: CodeUpstream, msg: "could not start a login"}:                                                                  true,
	{code: CodeUpstream, msg: "current user has no code"}:                                                                 true,
	{code: CodeUpstream, msg: "document too large"}:                                                                       true,
	{code: CodeUpstream, msg: "identity changed during the call"}:                                                         true,
	{code: CodeUpstream, msg: "identity check failed"}:                                                                    true,
	{code: CodeUpstream, msg: "identity could not be verified"}:                                                           true,
	{code: CodeUpstream, msg: "identity is not settled"}:                                                                  true,
	{code: CodeUpstream, msg: "identity switch did not complete"}:                                                         true,
	{code: CodeUpstream, msg: "identity switch rejected"}:                                                                 true,
	{code: CodeUpstream, msg: "internal error"}:                                                                           true,
	{code: CodeUpstream, msg: "invalid stored query"}:                                                                     true,
	{code: CodeUpstream, msg: "item is not JSON"}:                                                                         true,
	{code: CodeUpstream, msg: "item too large"}:                                                                           true,
	{code: CodeUpstream, msg: "no response"}:                                                                              true,
	{code: CodeUpstream, msg: "portal request failed"}:                                                                    true,
	{code: CodeUpstream, msg: "portal session check failed"}:                                                              true,
	{code: CodeUpstream, msg: "rate limited"}:                                                                             true,
	{code: CodeUpstream, msg: "reported identity does not match the principal"}:                                           true,
	{code: CodeUpstream, msg: "response headers too large"}:                                                               true,
	{code: CodeUpstream, msg: "response too large"}:                                                                       true,
	{code: CodeUpstream, msg: "result could not be encoded"}:                                                              true,
	{code: CodeUpstream, msg: "result does not marshal"}:                                                                  true,
	{code: CodeUpstream, msg: "result too large"}:                                                                         true,
	{code: CodeUpstream, msg: "session has no expiry"}:                                                                    true,
	{code: CodeUpstream, msg: "the data route answered an unexpected status"}:                                             true,
	{code: CodeUpstream, msg: "the extend route answered an unexpected status"}:                                           true,
	{code: CodeUpstream, msg: "the portal does not name the logged-in person"}:                                            true,
	{code: CodeUpstream, msg: "the refresh did not extend the session"}:                                                   true,
	{code: CodeUpstream, msg: "the rotation route answered an unexpected status"}:                                         true,
	{code: CodeUpstream, msg: "time zone unavailable"}:                                                                    true,
	{code: CodeUpstream, msg: "token info has no expiry"}:                                                                 true,
	{code: CodeUpstream, msg: "unexpected redirect"}:                                                                      true,
	{code: CodeUpstream, msg: "unreadable answer"}:                                                                        true,
	{code: CodeUpstream, msg: "unreadable benefit"}:                                                                       true,
	{code: CodeUpstream, msg: "unreadable current user"}:                                                                  true,
	{code: CodeUpstream, msg: "unreadable documents"}:                                                                     true,
	{code: CodeUpstream, msg: "unreadable driving licences"}:                                                              true,
	{code: CodeUpstream, msg: "unreadable health certificates"}:                                                           true,
	{code: CodeUpstream, msg: "unreadable insurance"}:                                                                     true,
	{code: CodeUpstream, msg: "unreadable notary transactions"}:                                                           true,
	{code: CodeUpstream, msg: "unreadable payout account"}:                                                                true,
	{code: CodeUpstream, msg: "unreadable person"}:                                                                        true,
	{code: CodeUpstream, msg: "unreadable properties"}:                                                                    true,
	{code: CodeUpstream, msg: "unreadable registers"}:                                                                     true,
	{code: CodeUpstream, msg: "unreadable representatives"}:                                                               true,
	{code: CodeUpstream, msg: "unreadable response"}:                                                                      true,
	{code: CodeUpstream, msg: "unreadable sick leave"}:                                                                    true,
	{code: CodeUpstream, msg: "unreadable tax debt"}:                                                                      true,
	{code: CodeUpstream, msg: "unreadable token info"}:                                                                    true,
	{code: CodeUpstream, msg: "unreadable usages"}:                                                                        true,
	{code: CodeUpstream, msg: "unreadable userinfo"}:                                                                      true,
	{code: CodeUpstream, msg: "unreadable vehicles"}:                                                                      true,
	{code: CodeUpstream, msg: "unreadable work ability"}:                                                                  true,
	{code: CodeUpstream, msg: "unsupported content encoding"}:                                                             true,
	{code: CodeUpstream, msg: "upstream failure"}:                                                                         true,
	{code: CodeUpstream, msg: "userinfo has no expiry"}:                                                                   true,
}

// safePortalMessages are fixed portal-written messages kept outside the large
// table so that adding one does not reflow it.
var safePortalMessages = map[errorKey]bool{
	{code: CodeBadRequest, msg: "the register asks you to check and save your data on https://www.rahvastikuregister.ee, then log in again here"}: true,
	{code: CodeBadRequest, msg: "end_date must be today or later, at most year 2100"}:                                                             true,
	{code: CodeBadRequest, msg: "the restriction list has no single row for this person"}:                                                         true,
	{code: CodeResourceDenied, msg: "the portal refused the restriction change"}:                                                                  true,
	{code: CodeUpstream, msg: "unreadable restrictions"}:                                                                                          true,
	{code: CodeUpstream, msg: "unreadable residence application"}:                                                                                 true,
	{code: CodeBadRequest, msg: "the waiting list has no single entry for this application"}:                                                      true,
	{code: CodeBadRequest, msg: "only residence registration applications (A01) can be answered"}:                                                 true,
	{code: CodeBadRequest, msg: "the residence application detail does not match the waiting entry"}:                                              true,
	{code: CodeResourceDenied, msg: "the portal refused this application answer"}:                                                                 true,
	{code: CodeNotConnected, msg: CSRFMissingMessage}:                                                                                             true,
	{code: CodeBadRequest, msg: "renew estimate requires zero margin"}:                                                                            true,
	{code: CodeBadRequest, msg: "DELETE endpoint takes no body"}:                                                                                  true,
	{code: CodeBadRequest, msg: "DELETE endpoint requires a write tool"}:                                                                          true,
	{code: CodeDeliveryUnknown, msg: PortalUnknownMessage}:                                                                                        true,
	{code: CodeUpstream, msg: "response carried a protected value"}:                                                                               true,
	{code: CodeBadRequest, msg: "csrf rule needs a cookie name and a header name"}:                                                                true,
	{code: CodeBadRequest, msg: "csrf rule has no usable cookie name"}:                                                                            true,
	{code: CodeBadRequest, msg: "csrf header is not usable"}:                                                                                      true,
	{code: CodeBadRequest, msg: "csrf header collides with the landing header"}:                                                                   true,
	{code: CodeBadRequest, msg: "csrf header collides with a constant header"}:                                                                    true,
	{code: CodeBadRequest, msg: "csrf cookie must be optional"}:                                                                                   true,
	{code: CodeBadRequest, msg: "csrf cookie is declared more than once"}:                                                                         true,
}

// safeConfirmMessages are the fixed confirmation messages, kept outside the
// large tables so adding one does not reflow them.
var safeConfirmMessages = map[errorKey]bool{
	{code: CodeBadRequest, msg: "confirmed operation requires write authority"}: true,
	{code: CodeBadRequest, msg: "confirmation id is required"}:                  true,
	{code: CodeUpstream, msg: "could not create a confirmation"}:                true,
	{code: CodeBadRequest, msg: "confirmation is not valid"}:                    true,
	{code: CodeBadRequest, msg: "confirmation has expired"}:                     true,
	{code: CodeBadRequest, msg: "confirmation requires confirm true"}:           true,
	{code: CodeBadRequest, msg: "nothing to confirm"}:                           true,
	{code: CodeBadRequest, msg: "only one write is allowed"}:                    true,
	{code: CodeUpstream, msg: "invalid preview"}:                                true,
}

// safeStatusPrefixes are the fixed phrases whose message is the phrase and a
// three-digit HTTP status. Nothing else may follow them.
var safeStatusPrefixes = map[string]Code{
	"unexpected status ":        CodeUpstream,
	"refresh answered ":         CodeUpstream,
	"current user answered ":    CodeUpstream,
	"representatives answered ": CodeUpstream,
	"session check answered ":   CodeUpstream,
	"switch answered ":          CodeUpstream,
	"the data route answered ":  CodeUpstream,
}

// safeMessage reports whether code and msg form one of the explicitly mapped
// safe messages or a known status phrase with a three-digit code.
func safeMessage(code Code, msg string) bool {
	if safeMessages[errorKey{code: code, msg: msg}] ||
		safePortalMessages[errorKey{code: code, msg: msg}] ||
		safeConfirmMessages[errorKey{code: code, msg: msg}] {
		return true
	}
	for prefix, want := range safeStatusPrefixes {
		if want != code || !strings.HasPrefix(msg, prefix) {
			continue
		}
		rest := msg[len(prefix):]
		if len(rest) == 3 && rest[0] >= '0' && rest[0] <= '9' &&
			rest[1] >= '0' && rest[1] <= '9' && rest[2] >= '0' && rest[2] <= '9' {
			return true
		}
	}
	return false
}

// canonicalOwn turns one plugin or plugin-supplied *Error into a safe local
// error: a known code keeps its value, a known safe message is returned as the
// same value, and anything else becomes the code's fixed local message.
func canonicalOwn(own *Error) *Error {
	if own == nil {
		return Errf(CodeUpstream, "%s", defaultMessages[CodeUpstream])
	}
	code := own.Code
	if !knownCode(code) {
		code = CodeUpstream
	}
	if code == CodeDeliveryUnknown && !safeMessage(code, own.Msg) {
		return &Error{Code: CodeDeliveryUnknown, Msg: deliveryUnknownMessage}
	}
	if knownCode(own.Code) && safeMessage(code, own.Msg) {
		return own
	}
	return Errf(code, "%s", defaultMessages[code])
}

// canonicalError maps an arbitrary plugin or library error to a fixed local
// error. Our own errors with a known code and explicitly mapped message keep
// their identity; everything else is replaced.
func canonicalError(err error) error {
	if err == nil {
		return nil
	}
	var own *Error
	if errors.As(err, &own) && own != nil {
		return canonicalOwn(own)
	}
	return Errf(CodeUpstream, "%s", defaultMessages[CodeUpstream])
}
