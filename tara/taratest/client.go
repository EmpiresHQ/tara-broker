package taratest

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// maxResponseBody is the response limit of docs/plan/contracts.md section 5:
	// a larger body is an upstream failure.
	maxResponseBody = 8 << 20
	// maxHeaderBytes is the request and response header limit of section 5.
	maxHeaderBytes = 32 << 10
	// maxOperationRequests is how many requests one operation may send.
	maxOperationRequests = 64
	// noAnswerStatus is what an endpoint answers when neither it nor the
	// default has an answer. It is a status no portal uses, so that a test that
	// forgot to set an answer sees an unexpected number instead of a plausible
	// one.
	noAnswerStatus = 599
)

// answerFunc produces the answer to one request.
type answerFunc func(req tara.Request) (*tara.Response, error)

// FakeClient is the tara.Client a plugin is tested with. It holds one canned
// answer per endpoint, applies the request rules (tara.CheckRequest) and the
// response rules of contracts section 5, and records what it was asked. It is
// safe for concurrent use.
type FakeClient struct {
	endpoints       []tara.Endpoint       // fixed at construction
	origin          string                // the declared portal origin, for SendOrigin
	agent           bool                  // agent mode: only agent-readable endpoints
	landingQuery    string                // declared landing query parameter
	secretHeader    string                // declared landing secret header, never plugin-settable
	csrfHeader      string                // declared CSRF header, never plugin-settable
	constantHeaders []tara.ConstantHeader // declared constant portal headers
	toolAuthority   tara.Authority        // selected tool authority when hasAuthority is true
	hasAuthority    bool                  // explicit tool authority overrides the agent flag

	mu           sync.Mutex
	answers      map[string]answerFunc // by endpoint name
	broken       map[string]bool       // FailTransport, by endpoint name
	def          answerFunc            // nil: noAnswerStatus
	requests     []tara.Request        // every request that passed the rules, in order
	refused      []tara.Request        // every request the rules rejected, in order
	requestCount int                   // requests sent by the current operation

	selfActor    tara.Actor // staged verified self observation
	selfPhone    string     // staged optional phone suggestion
	hasSelf      bool       // a self observation was staged
	selfConflict bool       // a report contradicted the staged one
	careAllowed  bool       // the service is the registered care source
	careBound    bool       // NewOp bound an authenticated person operation
	careData     tara.CareData
	hasCare      bool // a care observation was staged
	careConflict bool // a care report contradicted the staged one
	refusals     int  // accepted practitioner refusal reports in this operation

	practiceAllowed  bool                    // BindPracticeTarget named this fake the matched target
	practiceSubject  string                  // verified person id the matched target is bound to
	practiceBound    bool                    // NewOp bound an operation for that same verified subject
	practiceEvidence []tara.PracticeEvidence // practice evidence reported in this operation
	contact          tara.OwnerContact       // owner booking contact NewOp puts in an Op
	closed           bool                    // Close was called: the operation is over
	singleWrite      bool                    // a confirmed dispatch may send one named write
	namedWrites      int                     // named writes dispatched by this operation
	parent           *FakeClient             // original client when this is an operation clone
}

// NewToolClient builds a fake client for a tool handler bound to the selected
// tool's exact name and write permission, as the core's operation client is.
func NewToolClient(def tara.Service, name string, write bool) *FakeClient {
	if def == nil {
		panic("taratest: NewToolClient needs a service")
	}
	if strings.TrimSpace(name) == "" {
		panic("taratest: NewToolClient needs a tool name")
	}
	c := NewFakeClient(def, true)
	c.hasAuthority = true
	c.toolAuthority = tara.Authority{Agent: true, ToolName: name, Write: write}
	return c
}

// NewFakeClient builds a client for def's endpoints. agentMode is true for a
// client handed to a tool handler, as in tara.CheckRequest.
func NewFakeClient(def tara.Service, agentMode bool) *FakeClient {
	if def == nil {
		panic("taratest: NewFakeClient needs a service")
	}
	_, careSource := def.(tara.CareSource)
	landingQuery, secretHeader, csrfHeader, constantHeaders := fakePolicyHeaders(def)
	return &FakeClient{
		endpoints:       append([]tara.Endpoint(nil), def.Endpoints()...),
		origin:          def.Origin(),
		agent:           agentMode,
		landingQuery:    landingQuery,
		secretHeader:    secretHeader,
		csrfHeader:      csrfHeader,
		constantHeaders: constantHeaders,
		answers:         make(map[string]answerFunc),
		careAllowed:     careSource,
	}
}

// fakePolicyHeaders copies the new declarations from a plugin's manifest when
// the service has one. A service without a manifest declares none.
func fakePolicyHeaders(def tara.Service) (string, string, string, []tara.ConstantHeader) {
	plugin, ok := def.(interface{ Manifest() service.Manifest })
	if !ok {
		return "", "", "", nil
	}
	policy := plugin.Manifest().Policy
	return policy.Landing.Query, policy.Landing.Header, policy.CSRF.Header, append([]tara.ConstantHeader(nil), policy.ConstantHeaders...)
}

// authority returns the fake's derived request authority.
func (c *FakeClient) authority() tara.Authority {
	if c.hasAuthority {
		return c.toolAuthority
	}
	return tara.Authority{Agent: c.agent}
}

// On sets the answer for an endpoint name: every request to it gets this
// status and body.
func (c *FakeClient) On(endpoint string, status int, body string) *FakeClient {
	c.mustDeclare("On", endpoint)
	mustBeHTTPStatus("On", status)
	c.set(endpoint, staticAnswer(status, body))
	return c
}

// FailTransport makes requests to an endpoint fail as a broken connection
// does: an error that has CodeUpstream and wraps tara.ErrTransport. It is not
// an answer, so it never passes through the answer rules.
func (c *FakeClient) FailTransport(endpoint string) *FakeClient {
	c.mustDeclare("FailTransport", endpoint)
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.answers, endpoint)
	if c.broken == nil {
		c.broken = make(map[string]bool)
	}
	c.broken[endpoint] = true
	return c
}

// transportFailure is what a broken connection looks like: a CodeUpstream
// error that also matches tara.ErrTransport, as contracts section 5 requires.
func transportFailure() error {
	return fmt.Errorf("%w: %w", tara.Errf(tara.CodeUpstream, "transport failed"), tara.ErrTransport)
}

// deliveryUnknownFailure is what the real client answers for a named clinical
// write whose result was lost after dispatch (contracts section 7).
func deliveryUnknownFailure() error {
	return tara.Errf(tara.CodeDeliveryUnknown, "delivery unknown, check the conversation before sending again")
}

// OnFunc sets a function that answers requests to an endpoint.
func (c *FakeClient) OnFunc(endpoint string, fn func(req tara.Request) (*tara.Response, error)) *FakeClient {
	c.mustDeclare("OnFunc", endpoint)
	if fn == nil {
		panic(fmt.Sprintf("taratest: OnFunc(%q) needs a function", endpoint))
	}
	c.set(endpoint, fn)
	return c
}

// Default sets the answer for endpoints that have none. Without it they answer
// 599.
func (c *FakeClient) Default(status int, body string) *FakeClient {
	mustBeHTTPStatus("Default", status)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.def = staticAnswer(status, body)
	return c
}

// staticAnswer is an answer that is the same for every request.
func staticAnswer(status int, body string) answerFunc {
	return func(tara.Request) (*tara.Response, error) {
		return &tara.Response{Status: status, Body: []byte(body)}, nil
	}
}

// mustBeHTTPStatus panics on a status the fake cannot send.
func mustBeHTTPStatus(method string, status int) {
	if status < 100 || status > 599 {
		panic(fmt.Sprintf("taratest: %s got status %d, which is not an HTTP status", method, status))
	}
}

// Requests returns every request that passed the rules, in order.
func (c *FakeClient) Requests() []tara.Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	return copyRequests(c.requests)
}

// Refused returns every request that the rules rejected.
func (c *FakeClient) Refused() []tara.Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	return copyRequests(c.refused)
}

// Do applies the request rules, records the request and produces the answer,
// then applies the response rules of contracts section 5.
func (c *FakeClient) Do(ctx context.Context, req tara.Request) (*tara.Response, error) {
	c.mu.Lock()
	closed := c.closed
	authority := c.authority()
	c.mu.Unlock()
	if closed {
		return nil, tara.Errf(tara.CodeBadRequest, "operation is over")
	}
	if ctx == nil {
		return nil, tara.Errf(tara.CodeBadRequest, "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, tara.Errf(tara.CodeTimeout, "deadline reached")
	}
	// Freeze the whole request, body included, before validation and sending.
	req = copyRequest(req)
	policy := tara.Policy{
		Landing:         tara.LandingRule{Header: c.secretHeader},
		ConstantHeaders: c.constantHeaders,
		CSRF:            tara.CSRFPolicy{Header: c.csrfHeader},
	}
	ep, path, err := tara.CheckAuthorizedForPolicy(c.endpoints, authority, req, policy)
	if err != nil {
		c.reject(req)
		return nil, err
	}
	sent := copyRequest(req)
	if ep.SendOrigin {
		if sent.Header == nil {
			sent.Header = make(map[string][]string)
		}
		sent.Header.Set("Origin", c.origin)
	}
	for _, h := range c.constantHeaders {
		if sent.Header == nil {
			sent.Header = make(map[string][]string)
		}
		for name := range sent.Header {
			if strings.EqualFold(name, h.Name) {
				delete(sent.Header, name)
			}
		}
		sent.Header.Set(h.Name, h.Value)
	}
	if fakeRequestHeaderBlockSize(ep, path, req, sent, c.origin) > maxHeaderBytes {
		c.reject(req)
		return nil, tara.Errf(tara.CodeBadRequest, "request headers too large")
	}

	c.mu.Lock()
	if c.requestCount >= maxOperationRequests {
		c.mu.Unlock()
		c.reject(req)
		return nil, tara.Errf(tara.CodeBadRequest, "too many requests for this operation")
	}
	if ep.AgentWriteTool != "" && c.singleWrite {
		if c.namedWrites >= 1 {
			c.mu.Unlock()
			c.reject(req)
			return nil, tara.Errf(tara.CodeBadRequest, "only one write is allowed")
		}
		c.namedWrites++
	}
	c.requestCount++
	c.requests = append(c.requests, copyRequest(sent))
	broken := c.broken[req.Endpoint]
	answer := c.answers[req.Endpoint]
	if answer == nil {
		answer = c.def
	}
	parent := c.parent
	c.mu.Unlock()
	if parent != nil {
		parent.mu.Lock()
		parent.requests = append(parent.requests, copyRequest(sent))
		parent.mu.Unlock()
	}

	if broken {
		// The fake recorded the request before failing, as the real client
		// dispatches before its answer is lost.
		if ep.AgentWriteTool != "" {
			return nil, deliveryUnknownFailure()
		}
		return nil, transportFailure()
	}
	if answer == nil {
		return &tara.Response{Status: noAnswerStatus}, nil
	}
	resp, err := c.answer(answer, sent)
	if err != nil {
		if ep.AgentWriteTool != "" {
			return nil, deliveryUnknownFailure()
		}
		return nil, answerError(err)
	}
	if resp == nil {
		if ep.AgentWriteTool != "" {
			return nil, deliveryUnknownFailure()
		}
		return nil, tara.Errf(tara.CodeUpstream, "no response")
	}
	return applyResponseRules(resp, ep.AgentWriteTool != "", c.landingQuery, c.secretHeader, c.csrfHeader)
}

// reject records one refused request on this client and its parent log.
func (c *FakeClient) reject(req tara.Request) {
	c.mu.Lock()
	c.refused = append(c.refused, copyRequest(req))
	parent := c.parent
	c.mu.Unlock()
	if parent != nil {
		parent.mu.Lock()
		parent.refused = append(parent.refused, copyRequest(req))
		parent.mu.Unlock()
	}
}

// fork returns a fresh operation-scoped client with an independent close flag
// and request counter, sharing the configured answers and parent request log.
func (c *FakeClient) fork() *FakeClient { return c.forkWithAuthority(nil) }

// forkWithAuthority forks the client and, when a is non-nil, binds the fork to
// that authority like the core's operation client.
func (c *FakeClient) forkWithAuthority(a *tara.Authority) *FakeClient {
	c.mu.Lock()
	defer c.mu.Unlock()
	answers := make(map[string]answerFunc, len(c.answers))
	for k, v := range c.answers {
		answers[k] = v
	}
	broken := make(map[string]bool, len(c.broken))
	for k, v := range c.broken {
		broken[k] = v
	}
	out := &FakeClient{
		endpoints:        append([]tara.Endpoint(nil), c.endpoints...),
		origin:           c.origin,
		agent:            c.agent,
		landingQuery:     c.landingQuery,
		secretHeader:     c.secretHeader,
		csrfHeader:       c.csrfHeader,
		constantHeaders:  append([]tara.ConstantHeader(nil), c.constantHeaders...),
		toolAuthority:    c.toolAuthority,
		hasAuthority:     c.hasAuthority,
		answers:          answers,
		broken:           broken,
		def:              c.def,
		parent:           c,
		selfActor:        c.selfActor,
		selfPhone:        c.selfPhone,
		hasSelf:          c.hasSelf,
		selfConflict:     c.selfConflict,
		careAllowed:      c.careAllowed,
		careBound:        c.careBound,
		careData:         c.careData,
		hasCare:          c.hasCare,
		careConflict:     c.careConflict,
		refusals:         c.refusals,
		practiceAllowed:  c.practiceAllowed,
		practiceSubject:  c.practiceSubject,
		practiceBound:    c.practiceBound,
		practiceEvidence: append([]tara.PracticeEvidence(nil), c.practiceEvidence...),
		contact:          c.contact,
		closed:           c.closed,
	}
	if a != nil {
		out.hasAuthority = true
		out.toolAuthority = *a
	}
	return out
}

// fakeRequestHeaderBlockSize mirrors the real client's request header budget,
// including the request line, Host, generated headers and Content-Length.
func fakeRequestHeaderBlockSize(ep tara.Endpoint, path string, req, sent tara.Request, origin string) int {
	uri := path
	if len(req.Query) > 0 {
		if encoded := req.Query.Encode(); encoded != "" {
			uri += "?" + encoded
		}
	}
	host := ""
	if u, err := url.Parse(origin); err == nil {
		host = u.Host
	}
	total := len(ep.Method) + 1 + len(uri) + 1 + len("HTTP/1.1") + 2
	total += len("Host") + len(host) + 4
	total += headerSize(sent.Header)
	total += len("User-Agent") + len(tara.DefaultUserAgent) + 4
	total += len("Accept-Language") + len("et,en;q=0.8") + 4
	if len(sent.Body) > 0 {
		total += len("Content-Length") + len(strconv.Itoa(len(sent.Body))) + 4
	}
	total += len("Accept-Encoding") + len("gzip") + 4
	return total
}

// answer runs one answer callback and closes the fake when it panics, so that
// a broken callback cannot leave a scoped client usable.
func (c *FakeClient) answer(answer answerFunc, req tara.Request) (resp *tara.Response, err error) {
	defer func() {
		if r := recover(); r != nil {
			c.mu.Lock()
			c.closed = true
			c.mu.Unlock()
			panic(r)
		}
	}()
	return answer(req)
}

// answerError normalizes an error an answer produced. Only a *tara.Error
// itself is passed on: a wrapper around one can carry portal text in its own
// message and a code the answer did not mean to report.
func answerError(err error) error {
	if e, ok := err.(*tara.Error); ok {
		return e
	}
	return tara.Errf(tara.CodeUpstream, "request failed")
}

// applyResponseRules is what the real client does with a response: an
// oversized header block, a redirect and an oversized decoded body are
// failures, sensitive response headers are stripped after jar handling, and
// every other status is an answer. A named clinical write whose receipt cannot
// be decoded, exceeds the header or body limit has lost its outcome, so it
// answers the fixed delivery_unknown error like the real client.
func applyResponseRules(resp *tara.Response, namedWrite bool, landingQuery, secretHeader, csrfHeader string) (*tara.Response, error) {
	if headerSize(resp.Header) > maxHeaderBytes {
		if namedWrite {
			return nil, deliveryUnknownFailure()
		}
		return nil, tara.Errf(tara.CodeUpstream, "response headers too large")
	}
	if resp.Status >= 300 && resp.Status < 400 {
		return nil, tara.Errf(tara.CodeUpstream, "unexpected redirect")
	}
	body, decodedGzip, err := decodeReplyBody(resp.Header, resp.Body)
	if err != nil {
		if namedWrite {
			return nil, deliveryUnknownFailure()
		}
		return nil, err
	}
	if len(body) > maxResponseBody {
		if namedWrite {
			return nil, deliveryUnknownFailure()
		}
		return nil, tara.Errf(tara.CodeUpstream, "response too large")
	}
	body, ok := tara.ScrubLandingResponseBytes(body, landingQuery, nil)
	if !ok {
		if namedWrite {
			return nil, deliveryUnknownFailure()
		}
		return nil, tara.Errf(tara.CodeUpstream, "response carried a protected value")
	}
	header := tara.ScrubLandingResponseHeader(resp.Header, secretHeader, landingQuery, nil, csrfHeader)
	if decodedGzip {
		deleteHeader(header, "Content-Encoding")
		deleteHeader(header, "Content-Length")
	}
	return &tara.Response{Status: resp.Status, Header: header, Body: body}, nil
}

// decodeReplyBody decodes identity or gzip reply bodies and refuses unknown
// encodings; the size limit is applied by the caller after decoding.
func decodeReplyBody(header map[string][]string, body []byte) ([]byte, bool, error) {
	encoding := ""
	for name, values := range header {
		if strings.EqualFold(name, "Content-Encoding") && len(values) > 0 {
			encoding = strings.ToLower(strings.TrimSpace(values[0]))
		}
	}
	switch encoding {
	case "", "identity":
		return append([]byte(nil), body...), false, nil
	case "gzip":
		zr, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, false, tara.Errf(tara.CodeUpstream, "unreadable response")
		}
		defer zr.Close()
		data, err := io.ReadAll(io.LimitReader(zr, maxResponseBody+1))
		if err != nil {
			return nil, false, tara.Errf(tara.CodeUpstream, "unreadable response")
		}
		return data, true, nil
	default:
		return nil, false, tara.Errf(tara.CodeUpstream, "unsupported content encoding")
	}
}

// headerSize approximates the serialized size of a response header block.
func headerSize(header map[string][]string) int {
	total := 0
	for name, values := range header {
		for _, value := range values {
			total += len(name) + len(value) + 4
		}
	}
	return total
}

// validSelfPhone reports whether phone is an E.164 number, as the real client
// and the store require.
func validSelfPhone(phone string) bool {
	if len(phone) < 9 || len(phone) > 16 || phone[0] != '+' {
		return false
	}
	if phone[1] == '0' {
		return false
	}
	for i := 1; i < len(phone); i++ {
		if phone[i] < '0' || phone[i] > '9' {
			return false
		}
	}
	return true
}

// normalizeSelfReport validates and normalizes one self report like the real
// scoped client does.
func normalizeSelfReport(actor tara.Actor, phoneHint string) (tara.Actor, string, error) {
	actor.ID = strings.TrimSpace(actor.ID)
	actor.Name = strings.TrimSpace(actor.Name)
	actor.Kind = strings.ToLower(strings.TrimSpace(actor.Kind))
	actor.Relation = strings.TrimSpace(actor.Relation)
	phoneHint = strings.TrimSpace(phoneHint)
	if actor.ID == "" {
		return tara.Actor{}, "", tara.Errf(tara.CodeBadRequest, "self report needs an actor id")
	}
	if actor.Kind == "" {
		actor.Kind = "person"
	}
	if actor.Kind != "person" {
		return tara.Actor{}, "", tara.Errf(tara.CodeBadRequest, "self report is not a person")
	}
	if actor.Relation == "" {
		actor.Relation = "SELF"
	}
	if phoneHint != "" && !validSelfPhone(phoneHint) {
		return tara.Actor{}, "", tara.Errf(tara.CodeBadRequest, "phone hint is not a phone number")
	}
	return actor, phoneHint, nil
}

// ReportSelf stages one verified self observation on the fake for the core to
// consume after the callback succeeds. One consistent person is staged; a
// contradiction and a closed client are refused.
func (c *FakeClient) ReportSelf(actor tara.Actor, phoneHint string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return tara.Errf(tara.CodeBadRequest, "operation is over")
	}
	actor, phoneHint, err := normalizeSelfReport(actor, phoneHint)
	if err != nil {
		return err
	}
	if c.selfConflict {
		return tara.Errf(tara.CodeBadRequest, "conflicting self report")
	}
	if !c.hasSelf {
		c.selfActor, c.selfPhone, c.hasSelf = actor, phoneHint, true
		return nil
	}
	// Validate the whole merge before changing any staged field.
	if c.selfActor.ID != actor.ID || c.selfActor.Kind != actor.Kind {
		c.selfConflict = true
		return tara.Errf(tara.CodeBadRequest, "conflicting self report")
	}
	mergedName := c.selfActor.Name
	switch {
	case mergedName == "":
		mergedName = actor.Name
	case actor.Name != "" && actor.Name < mergedName:
		mergedName = actor.Name
	}
	mergedRelation := c.selfActor.Relation
	if mergedRelation == "" {
		mergedRelation = actor.Relation
	}
	mergedPhone := c.selfPhone
	switch {
	case mergedPhone == "":
		mergedPhone = phoneHint
	case phoneHint != "" && mergedPhone != phoneHint:
		c.selfConflict = true
		return tara.Errf(tara.CodeBadRequest, "conflicting self report")
	}
	c.selfActor.Name = mergedName
	c.selfActor.Relation = mergedRelation
	c.selfPhone = mergedPhone
	return nil
}

// validPracticeReg reports whether reg is exactly eight ASCII digits.
func validPracticeReg(reg string) bool {
	if len(reg) != 8 {
		return false
	}
	for i := 0; i < len(reg); i++ {
		if reg[i] < '0' || reg[i] > '9' {
			return false
		}
	}
	return true
}

// normalizeCareData validates and normalizes one care report like the real
// scoped client does: observation fields only, a nonempty GP code, an
// eight-digit practice registration and a valid platform host if present.
func normalizeCareData(data tara.CareData) (tara.CareData, error) {
	data.GPCode = strings.TrimSpace(data.GPCode)
	data.GPName = strings.TrimSpace(data.GPName)
	data.GPList = strings.TrimSpace(data.GPList)
	data.PracticeReg = strings.TrimSpace(data.PracticeReg)
	data.PracticeName = strings.TrimSpace(data.PracticeName)
	data.PlatformCode = strings.TrimSpace(data.PlatformCode)
	data.PlatformName = strings.TrimSpace(data.PlatformName)
	data.PlatformHost = strings.TrimSpace(data.PlatformHost)
	if data.GPCode == "" {
		return tara.CareData{}, tara.Errf(tara.CodeBadRequest, "care report has no GP code")
	}
	if !validPracticeReg(data.PracticeReg) {
		return tara.CareData{}, tara.Errf(tara.CodeBadRequest, "care report has an invalid practice registration")
	}
	if data.PlatformHost != "" {
		host, ok := tara.PlatformHost(data.PlatformHost)
		if !ok {
			return tara.CareData{}, tara.Errf(tara.CodeBadRequest, "care report has an invalid platform host")
		}
		data.PlatformHost = host
	}
	return data, nil
}

// ReportCare stages one verified practitioner observation on the fake for the
// core to consume after the callback succeeds. Only the registered care
// source's fake accepts it; a closed fake, malformed data and a contradiction
// are refused.
func (c *FakeClient) ReportCare(data tara.CareData) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return tara.Errf(tara.CodeBadRequest, "operation is over")
	}
	if !c.careAllowed || !c.careBound {
		return tara.Errf(tara.CodeBadRequest, "care reporting is not enabled")
	}
	normalized, err := normalizeCareData(data)
	if err != nil {
		return err
	}
	if c.careConflict {
		return tara.Errf(tara.CodeBadRequest, "conflicting care report")
	}
	if !c.hasCare {
		c.careData, c.hasCare = normalized, true
		return nil
	}
	if c.careData != normalized {
		c.careConflict = true
		return tara.Errf(tara.CodeBadRequest, "conflicting care report")
	}
	return nil
}

// ReportPractitionerRefusal records one confirmed practitioner refusal on the
// fake care source for the core to consume after the callback succeeds. Like
// the real scoped client it accepts the report only on a bound care-source
// operation, once per operation, and refuses a closed fake.
func (c *FakeClient) ReportPractitionerRefusal() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return tara.Errf(tara.CodeBadRequest, "operation is over")
	}
	if !c.careAllowed || !c.careBound {
		return tara.Errf(tara.CodeBadRequest, "care reporting is not enabled")
	}
	if c.refusals == 0 {
		c.refusals = 1
	}
	return nil
}

// ReportPractitionerRefusal records a client attempt for the stored-read probe.
func (p *storedClientProbe) ReportPractitionerRefusal() error {
	return p.note()
}

// validPracticeText reports whether one reported identifier contains no
// control characters.
func validPracticeText(v string) bool {
	for _, r := range v {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// normalizePracticeEvidence validates and normalizes one practice report like
// the real scoped client does.
func normalizePracticeEvidence(ev tara.PracticeEvidence) (tara.PracticeEvidence, error) {
	ev.PracticeReg = strings.TrimSpace(ev.PracticeReg)
	ev.GPCode = strings.TrimSpace(ev.GPCode)
	ev.LocalPractice = strings.TrimSpace(ev.LocalPractice)
	ev.LocalGP = strings.TrimSpace(ev.LocalGP)
	ev.Membership = strings.TrimSpace(ev.Membership)
	switch ev.Membership {
	case "", "member", "former":
	default:
		return tara.PracticeEvidence{}, tara.Errf(tara.CodeBadRequest, "practice report has an invalid membership")
	}
	if ev.PracticeReg != "" && !validPracticeReg(ev.PracticeReg) {
		return tara.PracticeEvidence{}, tara.Errf(tara.CodeBadRequest, "practice report has an invalid practice registration")
	}
	if !validPracticeText(ev.GPCode) {
		return tara.PracticeEvidence{}, tara.Errf(tara.CodeBadRequest, "practice report has an invalid GP code")
	}
	if !validPracticeText(ev.LocalPractice) {
		return tara.PracticeEvidence{}, tara.Errf(tara.CodeBadRequest, "practice report has an invalid local practice")
	}
	if !validPracticeText(ev.LocalGP) {
		return tara.PracticeEvidence{}, tara.Errf(tara.CodeBadRequest, "practice report has an invalid local GP")
	}
	if (ev.Membership == "member" || ev.Membership == "former") && ev.LocalPractice == "" {
		return tara.PracticeEvidence{}, tara.Errf(tara.CodeBadRequest, "practice report has no local practice")
	}
	return ev, nil
}

// BindPracticeTarget declares this fake client as the matched target of the
// verified person subject. Practice evidence is then accepted only for an
// operation bound by NewOp whose verified subject is that same person. A fake
// that was not explicitly bound as a matched target refuses practice evidence,
// and the care source can never be a matched target.
func (c *FakeClient) BindPracticeTarget(subject tara.Actor) error {
	if subject.ID == "" || subject.Kind != "person" {
		return tara.Errf(tara.CodeBadRequest, "practice target needs a verified person")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.careAllowed {
		return tara.Errf(tara.CodeBadRequest, "practice reporting is not enabled")
	}
	c.practiceAllowed = true
	c.practiceSubject = subject.ID
	return nil
}

// ReportPractice stages one practice evidence report on the fake. Only a
// bound matched-target operation with a verified person subject accepts it; a
// closed or care-source fake, an unbound client and malformed evidence are
// refused.
func (c *FakeClient) ReportPractice(evidence tara.PracticeEvidence) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return tara.Errf(tara.CodeBadRequest, "operation is over")
	}
	if !c.practiceAllowed || !c.practiceBound {
		return tara.Errf(tara.CodeBadRequest, "practice reporting is not enabled")
	}
	normalized, err := normalizePracticeEvidence(evidence)
	if err != nil {
		return err
	}
	c.practiceEvidence = append(c.practiceEvidence, normalized)
	return nil
}

// Close marks the fake client's operation over, as the core does when a
// callback returns.
func (c *FakeClient) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
}

// mustDeclare panics when an endpoint name is not one the service declares:
// the fake answers declared endpoints only, like the real client.
func (c *FakeClient) mustDeclare(method, endpoint string) {
	for _, ep := range c.endpoints {
		if ep.Name == endpoint {
			return
		}
	}
	panic(fmt.Sprintf("taratest: %s names endpoint %q, which the service does not declare", method, endpoint))
}

func (c *FakeClient) set(endpoint string, answer answerFunc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.answers == nil {
		c.answers = make(map[string]answerFunc)
	}
	c.answers[endpoint] = answer
	delete(c.broken, endpoint)
}

// SetContact sets the owner booking contact that NewOp puts in each Op it
// builds, standing in for the store's owner contact a real operation reads.
func (c *FakeClient) SetContact(contact tara.OwnerContact) *FakeClient {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.contact = contact
	return c
}

// NewOp builds the Op a tool handler receives. It panics if c is not an
// agent-mode client, because a handler must only ever get one of those.
func NewOp(c *FakeClient, subject, principal tara.Actor) *tara.Op {
	if c == nil {
		panic("taratest: NewOp needs a client")
	}
	if !c.agent {
		panic("taratest: NewOp needs an agent-mode client")
	}
	c.mu.Lock()
	c.careBound = c.careAllowed && principal.ID != "" && subject.ID != "" && subject.Kind == "person"
	c.hasCare, c.careData, c.careConflict = false, tara.CareData{}, false
	c.refusals = 0
	c.practiceBound = c.practiceAllowed && subject.ID != "" && subject.Kind == "person" &&
		subject.ID == c.practiceSubject && principal.ID != ""
	c.practiceEvidence = nil
	c.requestCount = 0
	contact := c.contact
	c.mu.Unlock()
	return &tara.Op{Client: c, Subject: subject, Principal: principal, Now: fakeNow, Contact: contact}
}

// copyRequest returns a copy of req that shares nothing with it, so that the
// caller and the record cannot change each other.
func copyRequest(req tara.Request) tara.Request {
	out := req
	if req.PathArgs != nil {
		out.PathArgs = make(map[string]string, len(req.PathArgs))
		for k, v := range req.PathArgs {
			out.PathArgs[k] = v
		}
	}
	if req.Query != nil {
		out.Query = make(url.Values, len(req.Query))
		for k, values := range req.Query {
			out.Query[k] = append([]string(nil), values...)
		}
	}
	if req.Header != nil {
		out.Header = req.Header.Clone()
	}
	if req.Body != nil {
		out.Body = append([]byte(nil), req.Body...)
	}
	return out
}

func copyRequests(reqs []tara.Request) []tara.Request {
	if reqs == nil {
		return nil
	}
	out := make([]tara.Request, len(reqs))
	for i, req := range reqs {
		out[i] = copyRequest(req)
	}
	return out
}

// deleteHeader removes every case variant of name from header.
func deleteHeader(header map[string][]string, name string) {
	for key := range header {
		if strings.EqualFold(key, name) {
			delete(header, key)
		}
	}
}
