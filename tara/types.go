// Package tara runs the TARA, Smart-ID and Mobile-ID flow, the live sessions,
// the per-service scheduler and the HTTP client that enforces declared
// endpoints.
package tara

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// Actor is one person or company the portal knows.
type Actor struct {
	ID       string // personal code or registry code
	Name     string
	Kind     string // "person" or "company"
	Relation string // the portal's own word: "SELF", "CHILD1", "MOTHER1", ...
}

// Switchable records whether the portal let us act as this identity.
type Switchable string

const (
	SwitchYes     Switchable = "yes"
	SwitchNo      Switchable = "no"
	SwitchUnknown Switchable = "unknown"
)

// KnownActor is an Actor with what we know about switching to it.
type KnownActor struct {
	Actor
	Switchable Switchable
}

// Endpoint is one request a service will ever make.
type Endpoint struct {
	Name           string   // unique within the service, e.g. "prescriptions"
	Method         string   // "GET", "PUT", "POST" or "DELETE"
	Path           string   // "/api/health-history/{id}": {name} is one path segment
	Query          []string // names of the query parameters that may be sent
	AgentReadable  bool     // may be requested from inside a tool handler
	StateChanging  bool     // true for refresh and identity switch
	AgentWriteTool string   // the one declared write tool allowed to call this endpoint
	OnlyTool       string   // narrows an AgentReadable endpoint to this one tool
	SendOrigin     bool     // synthesize Origin from the declared portal origin
	// AcceptAny2xx lets a named write accept any 2xx answer, including an
	// empty or non-JSON body; only declared endpoints may accept those.
	AcceptAny2xx bool
	// MultipartJSONPart, when non-empty, sends Body as the only
	// application/json part of a multipart/form-data request.
	MultipartJSONPart string
	MaxBody           int // request body limit in bytes; zero means 64 KiB
	// ValidateBody validates the exact body of this operation before it is
	// sent. Every endpoint sharing a POST path must declare its own validator,
	// and one operation's validator must never accept another's payload.
	ValidateBody func([]byte) error
}

// Authority is the selected tool's authority over a client. It is derived by
// the core from the actual selected tool after Authorize; a service-mode
// client has Agent false and no tool. Write permits only the named tool's
// AgentWriteTool endpoints, never another tool's write or maintenance.
type Authority struct {
	Agent    bool
	ToolName string
	Write    bool
}

// Request is one request through the client.
type Request struct {
	Endpoint string            // Endpoint.Name
	PathArgs map[string]string // one value per {name} in Path
	Query    url.Values
	Header   http.Header // extra headers (Accept, Content-Type, x-upp-personal-code)
	Body     []byte
}

// Response is what the portal answered.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// Client is the way to a portal. The core's client carries the session's
// cookies; the fakes in taratest stand in for it in tests.
type Client interface {
	Do(ctx context.Context, req Request) (*Response, error)
}

// SelfReporter is optional on a scoped Client: a plugin that has already
// verified the logged-in person reports that evidence here instead of losing
// it when a service method returns only a time. Do remains the only required
// method of Client.
type SelfReporter interface {
	ReportSelf(actor Actor, phoneHint string) error
}

// CareData is one verified family-doctor observation a plugin reports through
// the scoped client. It holds observation fields only: never an actor, a
// service or a time.
type CareData struct {
	GPCode, GPName, GPList     string
	PracticeReg, PracticeName  string
	PlatformCode, PlatformName string
	PlatformHost               string
}

// CareSource is the one optional service that reads and reports verified
// family-doctor evidence. E19-T10c declares it; the core registers at most one.
type CareSource interface {
	ReadCare(ctx context.Context, op *Op) (CareData, error)
}

// CareReporter is optional on a scoped Client. A plugin that has verified the
// practitioner data of the operation's subject reports it here.
type CareReporter interface {
	ReportCare(CareData) error
	ReportPractitionerRefusal() error
}

// PracticeEvidence is one observation of a matched target portal about the
// practice or GP link of the verified subject. It holds identifiers only:
// never an actor, a service or a time.
type PracticeEvidence struct {
	PracticeReg, GPCode    string
	LocalPractice, LocalGP string
	Membership             string // "", "member" or "former"
}

// PracticeReporter is optional on a scoped Client. A matched target portal
// reports practice evidence about the verified subject here.
type PracticeReporter interface {
	ReportPractice(PracticeEvidence) error
}

// Service is everything a portal plugin declares and does.
type Service interface {
	Name() string   // "health"
	Title() string  // "Terviseportaal"
	Origin() string // "https://minu.terviseportaal.ee"
	Endpoints() []Endpoint

	// CompleteLogin runs after the redirect chain has returned to the service.
	// It proves the session is authenticated and reports who logged in and
	// until when the session is valid.
	CompleteLogin(ctx context.Context, c Client) (principal Actor, expiresAt time.Time, err error)

	// Liveness reports the current expiry. It returns ErrExpired when the
	// portal's own session check says the session is dead.
	Liveness(ctx context.Context, c Client) (expiresAt time.Time, err error)
}

// IdentityService is optional. A service that does not implement it can only
// act as the principal.
type IdentityService interface {
	// Current reads who the session resolves to right now.
	Current(ctx context.Context, c Client) (Actor, error)
	// Switch asks the portal to resolve the session to id.
	Switch(ctx context.Context, c Client, id string) (SwitchResult, error)
	// ListActors returns the identities the principal may act as, including
	// the principal itself. The core calls it only while the subject is the principal.
	ListActors(ctx context.Context, c Client) ([]Actor, error)
}

// identityStrategy resolves the optional identity interfaces of a service. A
// portal declares at most one strategy: SelfVerifier for a portal that only
// ever acts as the logged-in person, or IdentityService for one that may act
// for others. Declaring both is refused, because neither would be authoritative.
func identityStrategy(def Service) (IdentityService, SelfVerifier, error) {
	ident, hasIdent := def.(IdentityService)
	self, hasSelf := def.(SelfVerifier)
	if hasIdent && hasSelf {
		return nil, nil, Errf(CodeUpstream, "service declares two identity strategies")
	}
	return ident, self, nil
}

// SwitchResult is what a switch request achieved.
type SwitchResult int

const (
	SwitchApplied   SwitchResult = iota // 2xx
	SwitchDenied                        // the portal refuses this identity (health: 404)
	SwitchProtocol                      // we built the request wrong (400, 406, 415); nothing changed
	SwitchAmbiguous                     // anything else: the outcome is unknown
)

// OwnerContact is the owner's booking contact as an operation sees it: the
// stored phone and e-mail, each empty when unset or unreadable.
type OwnerContact struct{ Phone, Email string }

// Op is what a tool handler receives.
type Op struct {
	Client     Client // agent mode
	Subject    Actor  // verified: the portal resolves the session to this identity
	Principal  Actor
	Now        time.Time
	Contact    OwnerContact
	SessionGen uint64        // generation of the active session this operation runs on
	Action     string        // optional fixed audit action word chosen by the tool
	Prepared   any           // per-operation value from a confirmed Handler to its Dispatch
	refusal    *refusalState // core, service and generation of this operation
}

// PrincipalID is the id of the principal a status names, and "" when it names
// none.
func (st Status) PrincipalID() string {
	if st.Principal == nil {
		return ""
	}
	return st.Principal.ID
}
