package taratest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/tara"
)

// FakeClient must be a tara.Client, which is what a tool handler gets.
var _ tara.Client = (*FakeClient)(nil)

const (
	// maxBody is the response limit of contracts section 5, in bytes. It is
	// written out here on purpose: the test must not ask the code what the
	// limit is.
	maxBody = 8 * 1024 * 1024
	// testBody is a portal answer that is not a secret and not a marker.
	testBody = `{"items":[{"id":"1"}]}`
)

// stubService is a Service whose endpoints are fields, so that a client test
// can declare the endpoints it talks to. Its methods are never called.
type stubService struct {
	name      string
	title     string
	origin    string
	endpoints []tara.Endpoint
}

var _ tara.Service = stubService{}

func (s stubService) Name() string               { return s.name }
func (s stubService) Title() string              { return s.title }
func (s stubService) Origin() string             { return s.origin }
func (s stubService) Endpoints() []tara.Endpoint { return s.endpoints }
func (s stubService) LoginStart() string         { return s.origin + "/login" }
func (s stubService) LoginHosts() []string       { return nil }
func (s stubService) Liveness(context.Context, tara.Client) (time.Time, error) {
	return time.Time{}, nil
}
func (s stubService) Refresh(context.Context, tara.Client) (time.Time, error) {
	return time.Time{}, nil
}
func (s stubService) CompleteLogin(context.Context, tara.Client) (tara.Actor, time.Time, error) {
	return tara.Actor{}, time.Time{}, nil
}

// stubDef is one service with one endpoint of every kind the client cares
// about.
func stubDef() stubService {
	return stubService{
		name:   "health",
		title:  "Terviseportaal",
		origin: "https://health.test",
		endpoints: []tara.Endpoint{
			{Name: "data", Method: "GET", Path: "/api/data", AgentReadable: true},
			{Name: "document", Method: "GET", Path: "/api/document/{id}", Query: []string{"q"}, AgentReadable: true},
			{Name: "session", Method: "GET", Path: "/api/auth/session"},
			{Name: "refresh", Method: "GET", Path: "/api/auth/refresh", StateChanging: true},
		},
	}
}

func TestOn(t *testing.T) {
	c := NewFakeClient(stubDef(), false)
	if got := c.On("data", 200, testBody).On("session", 404, "gone"); got != c {
		t.Fatalf("On() = %p, want the client itself for chaining", got)
	}

	ctx := context.Background()
	resp, err := c.Do(ctx, tara.Request{Endpoint: "data"})
	if err != nil {
		t.Fatalf("Do(data) returned an error, want the configured 200 answer")
	}
	if resp == nil {
		t.Fatalf("Do(data) returned no response and no error")
	}
	if resp.Status != 200 {
		t.Errorf("Do(data).Status = %d, want 200", resp.Status)
	}
	if got := string(resp.Body); got != testBody {
		t.Errorf("Do(data) body differs from the configured answer: %d bytes, want %d", len(got), len(testBody))
	}

	// A 4xx is an answer, not an error: the caller reads the status.
	resp, err = c.Do(ctx, tara.Request{Endpoint: "session"})
	if err != nil {
		t.Fatalf("Do(session) returned an error, want the configured 404 answer")
	}
	if resp == nil {
		t.Fatalf("Do(session) returned no response and no error")
	}
	if resp.Status != 404 {
		t.Errorf("Do(session).Status = %d, want 404", resp.Status)
	}
	if got := string(resp.Body); got != "gone" {
		t.Errorf("Do(session) body differs from the configured answer: %d bytes, want %d", len(got), len("gone"))
	}

	got := c.Requests()
	if len(got) != 2 {
		t.Fatalf("Requests() = %d requests, want 2", len(got))
	}
	if got[0].Endpoint != "data" || got[1].Endpoint != "session" {
		t.Errorf("Requests() endpoints = %q, %q, want %q, %q", got[0].Endpoint, got[1].Endpoint, "data", "session")
	}
}

func TestOnFunc(t *testing.T) {
	c := NewFakeClient(stubDef(), true)
	calls := 0
	c.OnFunc("document", func(req tara.Request) (*tara.Response, error) {
		calls++
		if req.Endpoint != "document" {
			t.Errorf("OnFunc got endpoint %q, want %q", req.Endpoint, "document")
		}
		if req.PathArgs["id"] != "42" {
			t.Errorf("OnFunc got path argument %q, want %q", req.PathArgs["id"], "42")
		}
		return &tara.Response{
			Status: 201,
			Header: http.Header{"X-Endpoint": []string{req.Endpoint}},
			Body:   []byte("answer"),
		}, nil
	})

	resp, err := c.Do(context.Background(), tara.Request{
		Endpoint: "document",
		PathArgs: map[string]string{"id": "42"},
	})
	if err != nil {
		t.Fatalf("Do(document) returned an error, want the OnFunc answer")
	}
	if resp == nil {
		t.Fatalf("Do(document) returned no response and no error")
	}
	if resp.Status != 201 {
		t.Errorf("Do(document).Status = %d, want 201", resp.Status)
	}
	if got := string(resp.Body); got != "answer" {
		t.Errorf("Do(document) body differs from the OnFunc answer: %d bytes, want %d", len(got), len("answer"))
	}
	if resp.Header.Get("X-Endpoint") != "document" {
		t.Errorf("Do(document) header X-Endpoint does not carry the endpoint name")
	}
	if calls != 1 {
		t.Errorf("the OnFunc function ran %d times, want 1", calls)
	}
}

func TestDefault599(t *testing.T) {
	c := NewFakeClient(stubDef(), false)
	resp, err := c.Do(context.Background(), tara.Request{Endpoint: "data"})
	if err != nil {
		t.Fatalf("Do(data) without an answer returned an error, want a 599 answer")
	}
	if resp == nil {
		t.Fatalf("Do(data) without an answer returned no response and no error")
	}
	if resp.Status != 599 {
		t.Errorf("Do(data) without an answer has status %d, want 599", resp.Status)
	}
	if len(resp.Body) != 0 {
		t.Errorf("Do(data) without an answer has %d bytes of body, want 0", len(resp.Body))
	}

	c.Default(418, "tea")
	resp, err = c.Do(context.Background(), tara.Request{Endpoint: "refresh"})
	if err != nil {
		t.Fatalf("Do(refresh) with a default returned an error, want the default")
	}
	if resp == nil {
		t.Fatalf("Do(refresh) with a default returned no response and no error")
	}
	if resp.Status != 418 {
		t.Errorf("Do(refresh) with a default has status %d, want 418", resp.Status)
	}
	if got := string(resp.Body); got != "tea" {
		t.Errorf("Do(refresh) with a default answered with %d bytes, want %d", len(got), len("tea"))
	}

	// An answer set for one endpoint wins over the default.
	c.On("data", 200, testBody)
	resp, err = c.Do(context.Background(), tara.Request{Endpoint: "data"})
	if err != nil {
		t.Fatalf("Do(data) with an answer and a default returned an error, want the answer")
	}
	if resp == nil {
		t.Fatalf("Do(data) with an answer and a default returned no response")
	}
	if resp.Status != 200 {
		t.Errorf("Do(data) with an answer and a default has status %d, want 200", resp.Status)
	}
}

func TestRefusedIsRecorded(t *testing.T) {
	c := NewFakeClient(stubDef(), false)
	resp, err := c.Do(context.Background(), tara.Request{
		Endpoint: "prescriptions",
		PathArgs: map[string]string{"id": "42"},
	})
	if resp != nil {
		t.Errorf("Do(undeclared) returned a response, want none")
	}
	if err == nil {
		t.Fatalf("Do(undeclared) returned no error, want bad_request: undeclared endpoint")
	}
	if want := "bad_request: undeclared endpoint"; err.Error() != want {
		t.Errorf("Do(undeclared) returned an error with another message, want %q", want)
	}
	refused := c.Refused()
	if len(refused) != 1 {
		t.Fatalf("Refused() = %d requests, want 1", len(refused))
	}
	if refused[0].Endpoint != "prescriptions" {
		t.Errorf("Refused()[0].Endpoint = %q, want %q", refused[0].Endpoint, "prescriptions")
	}
	if got := refused[0].PathArgs["id"]; got != "42" {
		t.Errorf("Refused()[0].PathArgs[id] = %q, want %q", got, "42")
	}
	if got := c.Requests(); len(got) != 0 {
		t.Fatalf("Requests() = %d requests after a refused request, want 0", len(got))
	}

	// A request that passes the rules is recorded in Requests, not in Refused.
	if _, err := c.Do(context.Background(), tara.Request{Endpoint: "data"}); err != nil {
		t.Fatalf("Do(data) returned an error, want the default answer")
	}
	if got := c.Requests(); len(got) != 1 {
		t.Errorf("Requests() = %d requests after a legal request, want 1", len(got))
	}
	if got := c.Refused(); len(got) != 1 {
		t.Errorf("Refused() = %d requests after a legal request, want the earlier 1", len(got))
	}
}

func TestAgentModeRefusesNonReadable(t *testing.T) {
	c := NewFakeClient(stubDef(), true)
	resp, err := c.Do(context.Background(), tara.Request{Endpoint: "session"})
	if resp != nil {
		t.Errorf("Do(session) in agent mode returned a response, want none")
	}
	if err == nil {
		t.Fatalf("Do(session) in agent mode returned no error, want bad_request: endpoint not available to tools")
	}
	if want := "bad_request: endpoint not available to tools"; err.Error() != want {
		t.Errorf("Do(session) in agent mode returned an error with another message, want %q", want)
	}
	if got := c.Refused(); len(got) != 1 {
		t.Fatalf("Refused() = %d requests, want 1", len(got))
	}
	if got := c.Requests(); len(got) != 0 {
		t.Fatalf("Requests() = %d requests, want 0", len(got))
	}

	// The same endpoint is allowed to a service-mode client.
	service := NewFakeClient(stubDef(), false)
	if _, err := service.Do(context.Background(), tara.Request{Endpoint: "session"}); err != nil {
		t.Fatalf("Do(session) in service mode returned an error, want the default answer")
	}

	// An agent-mode client may read an agent-readable endpoint.
	if _, err := c.Do(context.Background(), tara.Request{Endpoint: "data"}); err != nil {
		t.Fatalf("Do(data) in agent mode returned an error, want the default answer")
	}
}

func TestCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	c := NewFakeClient(stubDef(), false)
	c.On("data", 200, testBody)
	resp, err := c.Do(ctx, tara.Request{Endpoint: "data"})
	if resp != nil {
		t.Errorf("Do with a cancelled context returned a response, want none")
	}
	if err == nil {
		t.Fatalf("Do with a cancelled context returned no error, want timeout: deadline reached")
	}
	if got := tara.CodeOf(err); got != tara.CodeTimeout {
		t.Errorf("CodeOf(Do error) = %q, want %q", got, tara.CodeTimeout)
	}
	if want := "timeout: deadline reached"; err.Error() != want {
		t.Errorf("Do with a cancelled context returned an error with another message, want %q", want)
	}
	if got := c.Requests(); len(got) != 0 {
		t.Errorf("Requests() = %d requests after a cancelled context, want 0", len(got))
	}
	if got := c.Refused(); len(got) != 0 {
		t.Errorf("Refused() = %d requests after a cancelled context, want 0", len(got))
	}

	// A deadline that has already passed is a done context too.
	expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()
	if _, err := c.Do(expired, tara.Request{Endpoint: "data"}); err == nil {
		t.Fatalf("Do with an expired deadline returned no error, want a timeout")
	} else if got := tara.CodeOf(err); got != tara.CodeTimeout {
		t.Errorf("CodeOf(Do with an expired deadline) = %q, want %q", got, tara.CodeTimeout)
	}
}

func TestRedirectIsError(t *testing.T) {
	for _, status := range []int{300, 301, 302, 307, 399} {
		c := NewFakeClient(stubDef(), false)
		c.On("data", status, "LOCATION-BODY")
		resp, err := c.Do(context.Background(), tara.Request{Endpoint: "data"})
		if resp != nil {
			t.Errorf("Do with status %d returned a response, want none", status)
		}
		if err == nil {
			t.Fatalf("Do with status %d returned no error, want upstream_failure: unexpected redirect", status)
		}
		if got, want := tara.CodeOf(err), tara.CodeUpstream; got != want {
			t.Errorf("CodeOf(Do with status %d) = %q, want %q", status, got, want)
		}
		if want := "upstream_failure: unexpected redirect"; err.Error() != want {
			t.Errorf("Do with status %d returned an error with another message, want %q", status, want)
		}
		if strings.Contains(err.Error(), "LOCATION-BODY") {
			t.Errorf("Do with status %d error carries the response body", status)
		}
	}
}

func TestOversizedBodyIsError(t *testing.T) {
	c := NewFakeClient(stubDef(), false)
	c.On("data", 200, strings.Repeat("a", maxBody+1))
	resp, err := c.Do(context.Background(), tara.Request{Endpoint: "data"})
	if resp != nil {
		t.Errorf("Do with a body over the limit returned a response, want none")
	}
	if err == nil {
		t.Fatalf("Do with a body over the limit returned no error, want upstream_failure: response too large")
	}
	if got, want := tara.CodeOf(err), tara.CodeUpstream; got != want {
		t.Errorf("CodeOf(Do with a body over the limit) = %q, want %q", got, want)
	}
	if want := "upstream_failure: response too large"; err.Error() != want {
		t.Errorf("Do with a body over the limit returned an error with another message, want %q", want)
	}

	// A body of exactly the limit still fits.
	c.On("data", 200, strings.Repeat("a", maxBody))
	resp, err = c.Do(context.Background(), tara.Request{Endpoint: "data"})
	if err != nil {
		t.Fatalf("Do with a body of exactly the limit returned an error, want none")
	}
	if resp == nil {
		t.Fatalf("Do with a body of exactly the limit returned no response and no error")
	}
	if len(resp.Body) != maxBody {
		t.Errorf("Do with a body of exactly the limit returned %d bytes, want %d", len(resp.Body), maxBody)
	}
}

func TestFailTransport(t *testing.T) {
	c := NewFakeClient(stubDef(), false)
	c.FailTransport("data")
	resp, err := c.Do(context.Background(), tara.Request{Endpoint: "data"})
	if resp != nil {
		t.Errorf("Do on a broken connection returned a response, want none")
	}
	if err == nil {
		t.Fatalf("Do on a broken connection returned no error, want a transport failure")
	}
	if !errors.Is(err, tara.ErrTransport) {
		t.Errorf("errors.Is(Do error, tara.ErrTransport) = false, want true")
	}
	if got, want := tara.CodeOf(err), tara.CodeUpstream; got != want {
		t.Errorf("CodeOf(Do on a broken connection) = %q, want %q", got, want)
	}
	if got := c.Requests(); len(got) != 1 {
		t.Errorf("Requests() = %d requests after a transport failure, want 1", len(got))
	}

	// Only the endpoint that was told to fail fails.
	if _, err := c.Do(context.Background(), tara.Request{Endpoint: "session"}); err != nil {
		t.Fatalf("Do(session) returned an error, want the default answer")
	}

	// The controls are last-call-wins: an answer set after the failure wins,
	// and a failure set after the answer wins.
	c.On("data", 200, testBody)
	resp, err = c.Do(context.Background(), tara.Request{Endpoint: "data"})
	if err != nil {
		t.Fatalf("Do(data) after On() returned an error, want the answer")
	}
	if resp == nil {
		t.Fatalf("Do(data) after On() returned no response")
	}
	if resp.Status != 200 {
		t.Errorf("Do(data) after On() has status %d, want 200", resp.Status)
	}

	c.FailTransport("data")
	if _, err := c.Do(context.Background(), tara.Request{Endpoint: "data"}); !errors.Is(err, tara.ErrTransport) {
		t.Errorf("errors.Is(Do error after FailTransport, tara.ErrTransport) = false, want true")
	}
}

func TestOnFuncWrapsPlainError(t *testing.T) {
	c := NewFakeClient(stubDef(), false)
	c.OnFunc("data", func(tara.Request) (*tara.Response, error) {
		return nil, errors.New("the backend said SECRET-BODY")
	})
	resp, err := c.Do(context.Background(), tara.Request{Endpoint: "data"})
	if resp != nil {
		t.Errorf("Do with a failing OnFunc returned a response, want none")
	}
	if err == nil {
		t.Fatalf("Do with a failing OnFunc returned no error, want upstream_failure")
	}
	if got, want := tara.CodeOf(err), tara.CodeUpstream; got != want {
		t.Errorf("CodeOf(Do with a failing OnFunc) = %q, want %q", got, want)
	}
	if strings.Contains(err.Error(), "SECRET-BODY") {
		t.Errorf("Do error carries the text of the OnFunc error")
	}
}

// TestWrappedTaraErrorIsNormalized: an OnFunc error that merely wraps a
// *tara.Error is not passed through. The wrapper's text could hold portal text,
// and its code is not the code of a transport failure.
func TestWrappedTaraErrorIsNormalized(t *testing.T) {
	c := NewFakeClient(stubDef(), false)
	c.OnFunc("data", func(tara.Request) (*tara.Response, error) {
		return nil, fmt.Errorf("the portal said SECRET-BODY: %w", tara.Errf(tara.CodeResourceDenied, "the portal refused this data"))
	})
	resp, err := c.Do(context.Background(), tara.Request{Endpoint: "data"})
	if resp != nil {
		t.Errorf("Do with an OnFunc that wraps a tara.Error returned a response, want none")
	}
	if err == nil {
		t.Fatalf("Do with an OnFunc that wraps a tara.Error returned no error, want upstream_failure")
	}
	if got, want := tara.CodeOf(err), tara.CodeUpstream; got != want {
		t.Errorf("CodeOf(Do with an OnFunc that wraps a tara.Error) = %q, want %q", got, want)
	}
	if strings.Contains(err.Error(), "SECRET-BODY") {
		t.Errorf("Do error carries the wrapper text of the OnFunc error")
	}
}

func TestOnFuncNilResponse(t *testing.T) {
	c := NewFakeClient(stubDef(), false)
	c.OnFunc("data", func(tara.Request) (*tara.Response, error) { return nil, nil })
	resp, err := c.Do(context.Background(), tara.Request{Endpoint: "data"})
	if resp != nil {
		t.Errorf("Do with an OnFunc that returns nothing returned a response, want none")
	}
	if err == nil {
		t.Fatalf("Do with an OnFunc that returns nothing returned no error, want upstream_failure: no response")
	}
	if want := "upstream_failure: no response"; err.Error() != want {
		t.Errorf("Do with an OnFunc that returns nothing returned an error with another message, want %q", want)
	}
}

func TestNewFakeClientPanicsOnNilService(t *testing.T) {
	if msg := mustPanic(t, "NewFakeClient with no service", func() {
		NewFakeClient(nil, false)
	}); msg == "" {
		t.Fatalf("the panic carried no message")
	}
}

func TestClientControlsRejectBadArguments(t *testing.T) {
	c := NewFakeClient(stubDef(), false)
	if msg := mustPanic(t, "On with an undeclared endpoint", func() {
		c.On("prescriptions", 200, "")
	}); msg == "" {
		t.Fatalf("the panic carried no message")
	}
	if msg := mustPanic(t, "FailTransport with an undeclared endpoint", func() {
		c.FailTransport("prescriptions")
	}); msg == "" {
		t.Fatalf("the panic carried no message")
	}
	if msg := mustPanic(t, "OnFunc with no function", func() {
		c.OnFunc("data", nil)
	}); msg == "" {
		t.Fatalf("the panic carried no message")
	}
	if msg := mustPanic(t, "On with an impossible status", func() {
		c.On("data", 1000, "")
	}); msg == "" {
		t.Fatalf("the panic carried no message")
	}
	// None of that may have armed an answer.
	resp, err := c.Do(context.Background(), tara.Request{Endpoint: "data"})
	if err != nil {
		t.Fatalf("Do(data) returned an error, want the default answer")
	}
	if resp == nil {
		t.Fatalf("Do(data) returned no response, want the default answer")
	}
	if resp.Status != 599 {
		t.Errorf("Do(data) has status %d, want the unarmed default 599", resp.Status)
	}
}

func TestRequestsAreCopies(t *testing.T) {
	c := NewFakeClient(stubDef(), false)
	c.On("document", 200, "x")
	req := tara.Request{
		Endpoint: "document",
		PathArgs: map[string]string{"id": "42"},
		Query:    url.Values{"q": []string{"verdicts"}},
		Header:   http.Header{"X-Person": []string{"CHLD-4b5a6978"}},
		Body:     []byte("body"),
	}
	if _, err := c.Do(context.Background(), req); err != nil {
		t.Fatalf("Do(document) returned an error, want an answer")
	}

	// Changing the caller's request afterwards must not change the record.
	req.PathArgs["id"] = "changed"
	req.Query["q"][0] = "changed"
	req.Header.Set("X-Person", "changed")
	req.Body[0] = 'B'

	got := c.Requests()
	if len(got) != 1 {
		t.Fatalf("Requests() = %d requests, want 1", len(got))
	}
	if got[0].PathArgs["id"] != "42" {
		t.Errorf("the recorded path argument is not the one that was sent")
	}
	if got := got[0].Query.Get("q"); got != "verdicts" {
		t.Errorf("the recorded query value is not the one that was sent")
	}
	if got := got[0].Header.Get("X-Person"); got != "CHLD-4b5a6978" {
		t.Errorf("the recorded header value is not the one that was sent")
	}
	if got := string(got[0].Body); got != "body" {
		t.Errorf("the recorded body is not the one that was sent")
	}

	// Changing what Requests returned must not change the record either.
	got[0].PathArgs["id"] = "changed"
	got[0].Query["q"][0] = "changed"
	got[0].Header.Set("X-Person", "changed")
	got[0].Body[0] = 'B'
	again := c.Requests()
	if again[0].PathArgs["id"] != "42" || again[0].Query.Get("q") != "verdicts" ||
		again[0].Header.Get("X-Person") != "CHLD-4b5a6978" || string(again[0].Body) != "body" {
		t.Errorf("a tool changed the recorded request through Requests()")
	}
}

func TestNewOp(t *testing.T) {
	subject := tara.Actor{ID: "SUBJ-7c1e9a44", Name: "Jüri", Kind: "person", Relation: "CHILD1"}
	principal := tara.Actor{ID: "PRIN-3b8f0d52", Name: "Mari", Kind: "person", Relation: "SELF"}
	c := NewFakeClient(stubDef(), true)

	op := NewOp(c, subject, principal)
	if op == nil {
		t.Fatalf("NewOp() = nil, want an Op")
	}
	if op.Client != tara.Client(c) {
		t.Errorf("Op.Client is not the client it was built from")
	}
	if op.Subject != subject {
		t.Errorf("Op.Subject = %q (relation %q), want id %q (relation %q)", op.Subject.ID, op.Subject.Relation, subject.ID, subject.Relation)
	}
	if op.Principal != principal {
		t.Errorf("Op.Principal = %q (relation %q), want id %q (relation %q)", op.Principal.ID, op.Principal.Relation, principal.ID, principal.Relation)
	}
	want := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if !op.Now.Equal(want) {
		t.Errorf("Op.Now = %v, want %v", op.Now, want)
	}
}

func TestNewOpPanicsOnServiceMode(t *testing.T) {
	actor := tara.Actor{ID: "PRIN-3b8f0d52", Name: "Mari", Kind: "person", Relation: "SELF"}
	if msg := mustPanic(t, "NewOp with a service-mode client", func() {
		NewOp(NewFakeClient(stubDef(), false), actor, actor)
	}); msg == "" {
		t.Fatalf("the panic carried no message")
	}
	if msg := mustPanic(t, "NewOp with no client", func() {
		NewOp(nil, actor, actor)
	}); msg == "" {
		t.Fatalf("the panic carried no message")
	}
}

// FakeClient must implement the optional self reporter as well as Client.
var _ tara.SelfReporter = (*FakeClient)(nil)

// legacyClient is a test client written before the optional self reporter
// existed: it implements only tara.Client.
type legacyClient struct{}

func (legacyClient) Do(context.Context, tara.Request) (*tara.Response, error) {
	return &tara.Response{Status: http.StatusOK}, nil
}

// TestReportFakeParity checks that the fake client stages one consistent self
// report like the real scoped client, rejects contradictions and a closed
// client, and that the helper ignores a client without the optional interface.
func TestReportFakeParity(t *testing.T) {
	actor := tara.Actor{ID: "SYNTHETIC-SELF-1", Name: "Mari Maasikas", Kind: "person", Relation: "SELF"}

	t.Run("stages and merges", func(t *testing.T) {
		c := NewFakeClient(stubDef(), true)
		if err := c.ReportSelf(actor, "+37250000000"); err != nil {
			t.Fatal("ReportSelf on a fresh fake returned an error")
		}
		if !c.hasSelf || c.selfActor.ID != actor.ID || c.selfActor.Kind != "person" ||
			c.selfActor.Relation != "SELF" || c.selfPhone != "+37250000000" {
			t.Fatal("the fake did not stage the normalized self report")
		}
		merged := actor
		merged.Name = "Mari"
		if err := c.ReportSelf(merged, ""); err != nil {
			t.Fatal("a duplicate report with the same code returned an error")
		}
		if c.selfActor.Name != "Mari" {
			t.Fatal("merged self name does not match the lexicographically smaller nonblank name")
		}
		if c.selfPhone != "+37250000000" {
			t.Fatal("a duplicate report without a phone dropped the staged hint")
		}
	})

	t.Run("contradictions", func(t *testing.T) {
		c := NewFakeClient(stubDef(), false)
		if err := c.ReportSelf(actor, "+37250000000"); err != nil {
			t.Fatal("ReportSelf on a fresh fake returned an error")
		}
		other := actor
		other.ID = "SYNTHETIC-SELF-2"
		if err := c.ReportSelf(other, ""); err == nil || err.Error() != "bad_request: conflicting self report" {
			t.Fatal("a report for another person did not give the conflict error")
		}
		if c.selfActor.ID != actor.ID {
			t.Fatal("a conflicting report replaced the staged person")
		}
		if !c.selfConflict {
			t.Fatal("a contradictory report did not latch the conflict")
		}

		// A fresh fake seeded with the same actor and phone exercises the phone
		// merge itself, not the latched conflict of the code contradiction above.
		phoneFake := NewFakeClient(stubDef(), false)
		if err := phoneFake.ReportSelf(actor, "+37250000000"); err != nil {
			t.Fatal("ReportSelf on a fresh fake returned an error")
		}
		renamed := actor
		renamed.Name = "Mari"
		if err := phoneFake.ReportSelf(renamed, "+37250000001"); err == nil || err.Error() != "bad_request: conflicting self report" {
			t.Fatal("a contradictory phone hint did not give the conflict error")
		}
		if phoneFake.selfActor.Name != actor.Name {
			t.Fatal("a contradictory phone hint changed the staged name before rejection")
		}
		if phoneFake.selfPhone != "+37250000000" {
			t.Fatal("a contradictory phone hint replaced the staged hint")
		}
		if !phoneFake.selfConflict {
			t.Fatal("a contradictory phone hint did not latch the conflict")
		}
		empty := actor
		empty.ID = ""
		if err := c.ReportSelf(empty, ""); err == nil || err.Error() != "bad_request: self report needs an actor id" {
			t.Fatal("a report without an actor id did not give the missing-id error")
		}
		company := actor
		company.Kind = "company"
		if err := c.ReportSelf(company, ""); err == nil || err.Error() != "bad_request: self report is not a person" {
			t.Fatal("a report of a company did not give the not-a-person error")
		}
		if err := c.ReportSelf(actor, "12345"); err == nil || err.Error() != "bad_request: phone hint is not a phone number" {
			t.Fatal("a malformed phone hint did not give the invalid-phone error")
		}
	})

	t.Run("closed client", func(t *testing.T) {
		c := NewFakeClient(stubDef(), true)
		c.Close()
		if err := c.ReportSelf(actor, ""); err == nil || err.Error() != "bad_request: operation is over" {
			t.Fatal("ReportSelf after Close did not give the operation-over error")
		}
		if _, err := c.Do(context.Background(), tara.Request{Endpoint: "data"}); err == nil || err.Error() != "bad_request: operation is over" {
			t.Fatal("Do after Close did not give the operation-over error")
		}
		if got := len(c.Requests()); got != 0 {
			t.Fatalf("a closed fake recorded %d request(s), want none", got)
		}
	})

	t.Run("legacy client", func(t *testing.T) {
		if err := tara.ReportSelf(legacyClient{}, actor, "+37250000000"); err != nil {
			t.Fatal("ReportSelf on a client without the optional interface returned an error")
		}
	})
}
