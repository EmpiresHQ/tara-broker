package taratest

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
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
			{Name: "data_systems", Method: "GET", Path: "/andmejalgija/api/v1/data-systems", AgentReadable: true},
		},
	}
}

// policyStubService is a service with a manifest policy, so that the fake
// client can mirror the real client's declared header rules.
type policyStubService struct {
	stubService
	policy tara.Policy
}

func (s policyStubService) Manifest() service.Manifest {
	return service.Manifest{Policy: s.policy}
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
		Header:   http.Header{"Accept": []string{"application/json"}},
		Body:     []byte("body"),
	}
	if _, err := c.Do(context.Background(), req); err != nil {
		t.Fatalf("Do(document) returned an error, want an answer")
	}

	// Changing the caller's request afterwards must not change the record.
	req.PathArgs["id"] = "changed"
	req.Query["q"][0] = "changed"
	req.Header.Set("Accept", "changed")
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
	if got := got[0].Header.Get("Accept"); got != "application/json" {
		t.Errorf("the recorded header value is not the one that was sent")
	}
	if got := string(got[0].Body); got != "body" {
		t.Errorf("the recorded body is not the one that was sent")
	}

	// Changing what Requests returned must not change the record either.
	got[0].PathArgs["id"] = "changed"
	got[0].Query["q"][0] = "changed"
	got[0].Header.Set("Accept", "changed")
	got[0].Body[0] = 'B'
	again := c.Requests()
	if again[0].PathArgs["id"] != "42" || again[0].Query.Get("q") != "verdicts" ||
		again[0].Header.Get("Accept") != "application/json" || string(again[0].Body) != "body" {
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

	t.Run("valid binding followed by an unauthenticated binding", func(t *testing.T) {
		c := boundCareFake()
		if err := c.ReportCare(careFixture()); err != nil {
			t.Fatal("ReportCare on a bound fake care source returned an error")
		}
		NewOp(c,
			tara.Actor{ID: "SYNTHETIC-SUBJ-2", Name: "Jaan", Kind: "person", Relation: "CHILD1"},
			tara.Actor{Name: "Mari", Kind: "person"})
		if err := c.ReportCare(careFixture()); err == nil || err.Error() != "bad_request: care reporting is not enabled" {
			t.Fatal("ReportCare after an unauthenticated rebinding did not give the not-enabled error")
		}
		if c.hasCare || c.careConflict {
			t.Fatal("the new binding did not reset the per-operation care state")
		}
	})

	t.Run("valid binding resets per-operation care state", func(t *testing.T) {
		c := boundCareFake()
		if err := c.ReportCare(careFixture()); err != nil {
			t.Fatal("ReportCare on a bound fake care source returned an error")
		}
		subject := tara.Actor{ID: "SYNTHETIC-SUBJ-2", Name: "Kadi", Kind: "person", Relation: "CHILD2"}
		principal := tara.Actor{ID: "SYNTHETIC-PRIN-1", Name: "Mari", Kind: "person", Relation: "SELF"}
		NewOp(c, subject, principal)
		other := careFixture()
		other.GPCode = "G2"
		if err := c.ReportCare(other); err != nil {
			t.Fatal("a different report in a new bound operation returned an error")
		}
		if !c.hasCare || c.careData != other || c.careConflict {
			t.Fatal("the new bound operation did not start with fresh care state")
		}
	})

	t.Run("legacy client", func(t *testing.T) {
		if err := tara.ReportSelf(legacyClient{}, actor, "+37250000000"); err != nil {
			t.Fatal("ReportSelf on a client without the optional interface returned an error")
		}
	})
}

// FakeClient must implement the optional care reporter as well as Client.
var _ tara.CareReporter = (*FakeClient)(nil)

// careStubService is a Service that also registers as the care source.
type careStubService struct{ stubService }

func (careStubService) ReadCare(context.Context, *tara.Op) (tara.CareData, error) {
	return tara.CareData{}, nil
}

// careFixture is one valid synthetic care observation for the fake tests.
func careFixture() tara.CareData {
	return tara.CareData{
		GPCode:       "G1",
		GPName:       "Doctor One",
		GPList:       "List One",
		PracticeReg:  "12345678",
		PracticeName: "Clinic One",
		PlatformCode: "PC1",
		PlatformName: "Platform One",
		PlatformHost: "care.example",
	}
}

// boundCareFake is an agent-mode care-source fake bound to an authenticated
// operation by NewOp.
func boundCareFake() *FakeClient {
	c := NewFakeClient(careStubService{stubDef()}, true)
	NewOp(c,
		tara.Actor{ID: "SYNTHETIC-SUBJ-1", Name: "Jaan", Kind: "person", Relation: "CHILD1"},
		tara.Actor{ID: "SYNTHETIC-PRIN-1", Name: "Mari", Kind: "person", Relation: "SELF"})
	return c
}

// TestFakeCareParity checks that the fake client captures and refuses care
// reports like the real scoped client: only on the registered source after
// NewOp binds an authenticated operation with a verified person subject, and
// never on closed, unbound or malformed reports.
func TestFakeCareParity(t *testing.T) {
	t.Run("captures and accepts duplicates", func(t *testing.T) {
		c := boundCareFake()
		data := careFixture()
		if err := c.ReportCare(data); err != nil {
			t.Fatal("ReportCare on a bound fake care source returned an error")
		}
		if !c.hasCare || c.careData != data {
			t.Fatal("the fake did not capture the care observation")
		}
		if err := c.ReportCare(data); err != nil {
			t.Fatal("an identical duplicate care report returned an error")
		}
		if !c.hasCare || c.careData != data {
			t.Fatal("a duplicate care report changed the captured observation")
		}
	})

	t.Run("normalizes a platform host", func(t *testing.T) {
		c := boundCareFake()
		data := careFixture()
		data.GPCode = " G1 "
		data.PlatformHost = "https://Care.Example/some/path"
		if err := c.ReportCare(data); err != nil {
			t.Fatal("a report with a URL host returned an error")
		}
		if !c.hasCare || c.careData.GPCode != "G1" || c.careData.PlatformHost != "care.example" {
			t.Fatal("the fake did not normalize the care observation")
		}
	})

	t.Run("conflicts", func(t *testing.T) {
		c := boundCareFake()
		data := careFixture()
		if err := c.ReportCare(data); err != nil {
			t.Fatal("ReportCare on a bound fake care source returned an error")
		}
		other := data
		other.GPCode = "G2"
		if err := c.ReportCare(other); err == nil || err.Error() != "bad_request: conflicting care report" {
			t.Fatal("a different care report did not give the conflict error")
		}
		if c.careData != data {
			t.Fatal("a conflicting report replaced the captured observation")
		}
		if !c.careConflict {
			t.Fatal("a conflicting report did not latch the conflict")
		}
	})

	t.Run("invalid data", func(t *testing.T) {
		cases := []struct {
			name    string
			mutate  func(*tara.CareData)
			wantErr string
		}{
			{
				name:    "missing GP code",
				mutate:  func(d *tara.CareData) { d.GPCode = "" },
				wantErr: "bad_request: care report has no GP code",
			},
			{
				name:    "bad practice registration",
				mutate:  func(d *tara.CareData) { d.PracticeReg = "1234" },
				wantErr: "bad_request: care report has an invalid practice registration",
			},
			{
				name:    "bad platform host",
				mutate:  func(d *tara.CareData) { d.PlatformHost = "care.example:8443" },
				wantErr: "bad_request: care report has an invalid platform host",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				c := boundCareFake()
				data := careFixture()
				tc.mutate(&data)
				if err := c.ReportCare(data); err == nil || err.Error() != tc.wantErr {
					t.Fatalf("malformed care report gave %v, want %q", err, tc.wantErr)
				}
				if c.hasCare {
					t.Fatal("a malformed care report was captured")
				}
			})
		}
	})

	t.Run("closed client", func(t *testing.T) {
		c := boundCareFake()
		c.Close()
		if err := c.ReportCare(careFixture()); err == nil || err.Error() != "bad_request: operation is over" {
			t.Fatal("ReportCare after Close did not give the operation-over error")
		}
		if c.hasCare {
			t.Fatal("a closed fake captured a care report")
		}
	})

	t.Run("other service", func(t *testing.T) {
		c := NewFakeClient(stubDef(), true)
		NewOp(c,
			tara.Actor{ID: "SYNTHETIC-SUBJ-1", Name: "Jaan", Kind: "person", Relation: "CHILD1"},
			tara.Actor{ID: "SYNTHETIC-PRIN-1", Name: "Mari", Kind: "person", Relation: "SELF"})
		if err := c.ReportCare(careFixture()); err == nil || err.Error() != "bad_request: care reporting is not enabled" {
			t.Fatal("ReportCare on a non-source fake did not give the not-enabled error")
		}
		if c.hasCare {
			t.Fatal("a non-source fake captured a care report")
		}
	})

	t.Run("service-mode client", func(t *testing.T) {
		c := NewFakeClient(careStubService{stubDef()}, false)
		if err := c.ReportCare(careFixture()); err == nil || err.Error() != "bad_request: care reporting is not enabled" {
			t.Fatal("ReportCare on a service-mode fake did not give the not-enabled error")
		}
		if c.hasCare {
			t.Fatal("a service-mode fake captured a care report")
		}
	})

	t.Run("agent client without an operation", func(t *testing.T) {
		c := NewFakeClient(careStubService{stubDef()}, true)
		if err := c.ReportCare(careFixture()); err == nil || err.Error() != "bad_request: care reporting is not enabled" {
			t.Fatal("ReportCare on an unbound agent fake did not give the not-enabled error")
		}
		if c.hasCare {
			t.Fatal("an unbound agent fake captured a care report")
		}
	})

	t.Run("invalid operation binding", func(t *testing.T) {
		principal := tara.Actor{ID: "SYNTHETIC-PRIN-1", Name: "Mari", Kind: "person", Relation: "SELF"}
		subject := tara.Actor{ID: "SYNTHETIC-SUBJ-1", Name: "Jaan", Kind: "person", Relation: "CHILD1"}
		cases := []struct {
			name      string
			principal tara.Actor
			subject   tara.Actor
		}{
			{
				name:      "empty principal",
				principal: tara.Actor{Name: "Mari", Kind: "person"},
				subject:   subject,
			},
			{
				name:      "empty subject",
				principal: principal,
				subject:   tara.Actor{Name: "Jaan", Kind: "person"},
			},
			{
				name:      "company subject",
				principal: principal,
				subject:   tara.Actor{ID: "SYNTHETIC-ORG-1", Name: "OÜ", Kind: "company"},
			},
			{
				name:      "subject kind missing",
				principal: principal,
				subject:   tara.Actor{ID: "SYNTHETIC-SUBJ-1", Name: "Jaan"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				c := NewFakeClient(careStubService{stubDef()}, true)
				NewOp(c, tc.subject, tc.principal)
				if err := c.ReportCare(careFixture()); err == nil || err.Error() != "bad_request: care reporting is not enabled" {
					t.Fatal("ReportCare on an invalidly bound fake did not give the not-enabled error")
				}
				if c.hasCare {
					t.Fatal("an invalidly bound fake captured a care report")
				}
			})
		}
	})

	t.Run("valid binding followed by an unauthenticated binding", func(t *testing.T) {
		c := boundCareFake()
		if err := c.ReportCare(careFixture()); err != nil {
			t.Fatal("ReportCare on a bound fake care source returned an error")
		}
		NewOp(c,
			tara.Actor{ID: "SYNTHETIC-SUBJ-2", Name: "Jaan", Kind: "person", Relation: "CHILD1"},
			tara.Actor{Name: "Mari", Kind: "person"})
		if err := c.ReportCare(careFixture()); err == nil || err.Error() != "bad_request: care reporting is not enabled" {
			t.Fatal("ReportCare after an unauthenticated rebinding did not give the not-enabled error")
		}
		if c.hasCare || c.careConflict {
			t.Fatal("the new binding did not reset the per-operation care state")
		}
	})

	t.Run("valid binding resets per-operation care state", func(t *testing.T) {
		c := boundCareFake()
		if err := c.ReportCare(careFixture()); err != nil {
			t.Fatal("ReportCare on a bound fake care source returned an error")
		}
		subject := tara.Actor{ID: "SYNTHETIC-SUBJ-2", Name: "Kadi", Kind: "person", Relation: "CHILD2"}
		principal := tara.Actor{ID: "SYNTHETIC-PRIN-1", Name: "Mari", Kind: "person", Relation: "SELF"}
		NewOp(c, subject, principal)
		other := careFixture()
		other.GPCode = "G2"
		if err := c.ReportCare(other); err != nil {
			t.Fatal("a different report in a new bound operation returned an error")
		}
		if !c.hasCare || c.careData != other || c.careConflict {
			t.Fatal("the new bound operation did not start with fresh care state")
		}
	})

	t.Run("legacy client", func(t *testing.T) {
		if err := tara.ReportCare(legacyClient{}, careFixture()); err != nil {
			t.Fatal("ReportCare on a client without the optional interface returned an error")
		}
	})
}

// FakeClient must implement the optional practice reporter as well as Client.
var _ tara.PracticeReporter = (*FakeClient)(nil)

// practiceFixture is one valid synthetic practice observation for the fake
// tests.
func practiceFixture() tara.PracticeEvidence {
	return tara.PracticeEvidence{
		PracticeReg: "12345678", GPCode: "G1",
		LocalPractice: "L1", LocalGP: "LG1", Membership: "member",
	}
}

// boundPracticeFake is an agent-mode fake explicitly declared as the matched
// target for the verified subject and bound to that operation by NewOp.
func boundPracticeFake() *FakeClient {
	c := NewFakeClient(stubDef(), true)
	subject := tara.Actor{ID: "SYNTHETIC-SUBJ-1", Name: "Jaan", Kind: "person", Relation: "CHILD1"}
	if err := c.BindPracticeTarget(subject); err != nil {
		panic("taratest test helper: BindPracticeTarget failed")
	}
	NewOp(c, subject,
		tara.Actor{ID: "SYNTHETIC-PRIN-1", Name: "Mari", Kind: "person", Relation: "SELF"})
	return c
}

// TestFakePracticeParity checks that the fake client captures and refuses
// practice evidence like the real scoped client: only on a bound matched
// target operation with a verified person subject, and never on closed,
// unbound or malformed reports.
func TestFakePracticeParity(t *testing.T) {
	t.Run("captures and normalizes", func(t *testing.T) {
		c := boundPracticeFake()
		ev := practiceFixture()
		ev.PracticeReg = " " + ev.PracticeReg + " "
		ev.GPCode = " " + ev.GPCode + " "
		ev.LocalPractice = " " + ev.LocalPractice + " "
		ev.LocalGP = " " + ev.LocalGP + " "
		if err := c.ReportPractice(ev); err != nil {
			t.Fatalf("ReportPractice on a bound target fake returned %v, want acceptance", err)
		}
		if len(c.practiceEvidence) != 1 {
			t.Fatalf("the fake captured %d practice report(s), want 1", len(c.practiceEvidence))
		}
		got := c.practiceEvidence[0]
		want := practiceFixture()
		if got.PracticeReg != want.PracticeReg || got.GPCode != want.GPCode ||
			got.LocalPractice != want.LocalPractice || got.LocalGP != want.LocalGP ||
			got.Membership != want.Membership {
			t.Fatal("the fake did not capture the normalized practice evidence")
		}
	})

	t.Run("accepts repeated evidence", func(t *testing.T) {
		c := boundPracticeFake()
		first := practiceFixture()
		second := tara.PracticeEvidence{LocalPractice: "L1", Membership: "former"}
		if err := c.ReportPractice(first); err != nil {
			t.Fatalf("the first practice report returned %v, want acceptance", err)
		}
		if err := c.ReportPractice(second); err != nil {
			t.Fatalf("the second practice report returned %v, want acceptance", err)
		}
		if len(c.practiceEvidence) != 2 {
			t.Fatalf("the fake captured %d practice report(s), want 2", len(c.practiceEvidence))
		}
		if c.practiceEvidence[1].Membership != "former" ||
			c.practiceEvidence[1].LocalPractice != "L1" {
			t.Fatal("the fake did not keep the second practice report")
		}
	})

	t.Run("unbound and service-mode", func(t *testing.T) {
		c := NewFakeClient(stubDef(), true)
		if err := c.ReportPractice(practiceFixture()); err == nil ||
			err.Error() != "bad_request: practice reporting is not enabled" {
			t.Fatal("ReportPractice before NewOp did not give the not-enabled error")
		}
		mode := NewFakeClient(stubDef(), false)
		if err := mode.ReportPractice(practiceFixture()); err == nil ||
			err.Error() != "bad_request: practice reporting is not enabled" {
			t.Fatal("ReportPractice on a service-mode fake did not give the not-enabled error")
		}
	})

	t.Run("unmatched plugin refuses practice", func(t *testing.T) {
		c := NewFakeClient(stubDef(), true)
		person := tara.Actor{ID: "SYNTHETIC-SUBJ-1", Name: "Jaan", Kind: "person", Relation: "CHILD1"}
		NewOp(c, person, person)
		if err := c.ReportPractice(practiceFixture()); err == nil ||
			err.Error() != "bad_request: practice reporting is not enabled" {
			t.Fatal("ReportPractice on an unmatched plugin did not give the not-enabled error")
		}
		if len(c.practiceEvidence) != 0 {
			t.Fatal("an unmatched plugin captured practice evidence")
		}
	})

	t.Run("mismatched subject refuses practice", func(t *testing.T) {
		c := NewFakeClient(stubDef(), true)
		matched := tara.Actor{ID: "SYNTHETIC-SUBJ-1", Name: "Jaan", Kind: "person", Relation: "CHILD1"}
		if err := c.BindPracticeTarget(matched); err != nil {
			t.Fatalf("BindPracticeTarget returned %v, want acceptance", err)
		}
		other := tara.Actor{ID: "SYNTHETIC-SUBJ-2", Name: "Kadi", Kind: "person", Relation: "CHILD2"}
		NewOp(c, other, tara.Actor{ID: "SYNTHETIC-PRIN-1", Name: "Mari", Kind: "person", Relation: "SELF"})
		if err := c.ReportPractice(practiceFixture()); err == nil ||
			err.Error() != "bad_request: practice reporting is not enabled" {
			t.Fatal("ReportPractice for a mismatched subject did not give the not-enabled error")
		}
		if len(c.practiceEvidence) != 0 {
			t.Fatal("a mismatched subject captured practice evidence")
		}
	})

	t.Run("practice target binding validates its subject", func(t *testing.T) {
		c := NewFakeClient(stubDef(), true)
		if err := c.BindPracticeTarget(tara.Actor{ID: "SYNTHETIC-SUBJ-1", Name: "Jaan", Kind: "company"}); err == nil ||
			err.Error() != "bad_request: practice target needs a verified person" {
			t.Fatal("BindPracticeTarget accepted a company subject")
		}
		if err := c.BindPracticeTarget(tara.Actor{Name: "Jaan", Kind: "person"}); err == nil ||
			err.Error() != "bad_request: practice target needs a verified person" {
			t.Fatal("BindPracticeTarget accepted a subject without an id")
		}
		care := NewFakeClient(careStubService{stubDef()}, true)
		person := tara.Actor{ID: "SYNTHETIC-SUBJ-1", Name: "Jaan", Kind: "person"}
		if err := care.BindPracticeTarget(person); err == nil ||
			err.Error() != "bad_request: practice reporting is not enabled" {
			t.Fatal("BindPracticeTarget accepted the care source as a target")
		}
	})

	t.Run("care source fake refuses practice", func(t *testing.T) {
		c := NewFakeClient(careStubService{stubDef()}, true)
		NewOp(c,
			tara.Actor{ID: "SYNTHETIC-SUBJ-1", Name: "Jaan", Kind: "person", Relation: "CHILD1"},
			tara.Actor{ID: "SYNTHETIC-PRIN-1", Name: "Mari", Kind: "person", Relation: "SELF"})
		if err := c.ReportPractice(practiceFixture()); err == nil ||
			err.Error() != "bad_request: practice reporting is not enabled" {
			t.Fatal("ReportPractice on a care-source fake did not give the not-enabled error")
		}
		if len(c.practiceEvidence) != 0 {
			t.Fatal("a care-source fake captured practice evidence")
		}
	})

	t.Run("closed client", func(t *testing.T) {
		c := boundPracticeFake()
		c.Close()
		if err := c.ReportPractice(practiceFixture()); err == nil ||
			err.Error() != "bad_request: operation is over" {
			t.Fatal("ReportPractice after Close did not give the operation-over error")
		}
		if len(c.practiceEvidence) != 0 {
			t.Fatal("a closed fake captured practice evidence")
		}
	})

	t.Run("unauthenticated rebinding resets scope", func(t *testing.T) {
		c := boundPracticeFake()
		if err := c.ReportPractice(practiceFixture()); err != nil {
			t.Fatalf("the first practice report returned %v, want acceptance", err)
		}
		NewOp(c,
			tara.Actor{ID: "SYNTHETIC-SUBJ-2", Name: "Jaan", Kind: "person", Relation: "CHILD1"},
			tara.Actor{Name: "Mari", Kind: "person"})
		if err := c.ReportPractice(practiceFixture()); err == nil ||
			err.Error() != "bad_request: practice reporting is not enabled" {
			t.Fatal("ReportPractice after an unauthenticated rebinding did not give the not-enabled error")
		}
		if len(c.practiceEvidence) != 0 {
			t.Fatal("the new binding did not reset the per-operation practice state")
		}
	})

	t.Run("valid rebinding resets state", func(t *testing.T) {
		c := boundPracticeFake()
		if err := c.ReportPractice(practiceFixture()); err != nil {
			t.Fatalf("the first practice report returned %v, want acceptance", err)
		}
		subject := tara.Actor{ID: "SYNTHETIC-SUBJ-2", Name: "Kadi", Kind: "person", Relation: "CHILD2"}
		if err := c.BindPracticeTarget(subject); err != nil {
			t.Fatalf("BindPracticeTarget for the new subject returned %v, want acceptance", err)
		}
		NewOp(c, subject,
			tara.Actor{ID: "SYNTHETIC-PRIN-1", Name: "Mari", Kind: "person", Relation: "SELF"})
		if len(c.practiceEvidence) != 0 {
			t.Fatal("the new bound operation did not start with fresh practice state")
		}
		other := practiceFixture()
		other.LocalPractice = "L2"
		if err := c.ReportPractice(other); err != nil {
			t.Fatalf("a different report in a new bound operation returned %v, want acceptance", err)
		}
		if len(c.practiceEvidence) != 1 || c.practiceEvidence[0].LocalPractice != "L2" {
			t.Fatal("the new bound operation did not capture the new practice report")
		}
	})

	t.Run("invalid evidence", func(t *testing.T) {
		cases := []struct {
			name    string
			ev      tara.PracticeEvidence
			wantErr string
		}{
			{
				name:    "bad membership",
				ev:      tara.PracticeEvidence{LocalPractice: "L1", Membership: "left"},
				wantErr: "bad_request: practice report has an invalid membership",
			},
			{
				name:    "bad practice registration",
				ev:      tara.PracticeEvidence{PracticeReg: "1234", LocalPractice: "L1", Membership: "member"},
				wantErr: "bad_request: practice report has an invalid practice registration",
			},
			{
				name:    "member without local practice",
				ev:      tara.PracticeEvidence{PracticeReg: "12345678", Membership: "member"},
				wantErr: "bad_request: practice report has no local practice",
			},
			{
				name:    "control in local practice",
				ev:      tara.PracticeEvidence{LocalPractice: "L1\n2", Membership: "member"},
				wantErr: "bad_request: practice report has an invalid local practice",
			},
			{
				name:    "control in GP code",
				ev:      tara.PracticeEvidence{GPCode: "G1\n2", LocalPractice: "L1", Membership: "member"},
				wantErr: "bad_request: practice report has an invalid GP code",
			},
			{
				name:    "control in local GP",
				ev:      tara.PracticeEvidence{LocalPractice: "L1", LocalGP: "LG\n1", Membership: "member"},
				wantErr: "bad_request: practice report has an invalid local GP",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				c := boundPracticeFake()
				if err := c.ReportPractice(tc.ev); err == nil || err.Error() != tc.wantErr {
					t.Fatalf("malformed practice evidence gave %v, want %q", err, tc.wantErr)
				}
				if len(c.practiceEvidence) != 0 {
					t.Fatal("a malformed practice report was captured")
				}
			})
		}
	})

	t.Run("legacy client", func(t *testing.T) {
		if err := tara.ReportPractice(legacyClient{}, practiceFixture()); err != nil {
			t.Fatal("ReportPractice without the optional interface returned an error")
		}
	})
}

// TestFakeRefusalParity checks that the fake client captures and refuses
// practitioner refusal reports like the real scoped care client: only on the
// registered source after NewOp binds an authenticated operation with a
// verified person subject, once per operation, and never after Close.
func TestFakeRefusalParity(t *testing.T) {
	t.Run("captures once per operation", func(t *testing.T) {
		c := boundCareFake()
		if err := c.ReportPractitionerRefusal(); err != nil {
			t.Fatalf("ReportPractitionerRefusal on a bound fake returned %v, want acceptance", err)
		}
		if c.refusals != 1 {
			t.Fatalf("the fake captured %d refusal(s), want 1", c.refusals)
		}
		if err := c.ReportPractitionerRefusal(); err != nil {
			t.Fatalf("a duplicate refusal returned %v, want acceptance", err)
		}
		if c.refusals != 1 {
			t.Fatalf("a duplicate refusal made %d captured refusal(s), want 1", c.refusals)
		}
	})

	t.Run("new operation resets refusal state", func(t *testing.T) {
		c := boundCareFake()
		if err := c.ReportPractitionerRefusal(); err != nil {
			t.Fatalf("ReportPractitionerRefusal on a bound fake returned %v, want acceptance", err)
		}
		subject := tara.Actor{ID: "SYNTHETIC-SUBJ-2", Name: "Kadi", Kind: "person", Relation: "CHILD2"}
		principal := tara.Actor{ID: "SYNTHETIC-PRIN-1", Name: "Mari", Kind: "person", Relation: "SELF"}
		NewOp(c, subject, principal)
		if c.refusals != 0 {
			t.Fatalf("the new operation started with %d refusal(s), want 0", c.refusals)
		}
		if err := c.ReportPractitionerRefusal(); err != nil {
			t.Fatalf("ReportPractitionerRefusal in the new operation returned %v, want acceptance", err)
		}
		if c.refusals != 1 {
			t.Fatalf("the new operation captured %d refusal(s), want 1", c.refusals)
		}
	})

	t.Run("closed client", func(t *testing.T) {
		c := boundCareFake()
		c.Close()
		if err := c.ReportPractitionerRefusal(); err == nil || err.Error() != "bad_request: operation is over" {
			t.Fatalf("ReportPractitionerRefusal after Close gave %v, want the operation-over error", err)
		}
		if c.refusals != 0 {
			t.Fatalf("a closed fake captured %d refusal(s), want 0", c.refusals)
		}
	})

	t.Run("unbound and non-source clients", func(t *testing.T) {
		cases := []struct {
			name string
			c    *FakeClient
		}{
			{"non-source", NewFakeClient(stubDef(), true)},
			{"service mode", NewFakeClient(careStubService{stubDef()}, false)},
			{"unbound agent", NewFakeClient(careStubService{stubDef()}, true)},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if tc.name == "non-source" {
					NewOp(tc.c,
						tara.Actor{ID: "SYNTHETIC-SUBJ-1", Name: "Jaan", Kind: "person", Relation: "CHILD1"},
						tara.Actor{ID: "SYNTHETIC-PRIN-1", Name: "Mari", Kind: "person", Relation: "SELF"})
				}
				if err := tc.c.ReportPractitionerRefusal(); err == nil || err.Error() != "bad_request: care reporting is not enabled" {
					t.Fatalf("ReportPractitionerRefusal gave %v, want the not-enabled error", err)
				}
				if tc.c.refusals != 0 {
					t.Fatalf("the fake captured %d refusal(s), want 0", tc.c.refusals)
				}
			})
		}
	})

	t.Run("legacy client", func(t *testing.T) {
		if err := tara.ReportPractitionerRefusal(legacyClient{}); err != nil {
			t.Fatalf("ReportPractitionerRefusal without the optional interface returned %v, want nil", err)
		}
	})
}

// gzipTestReply compresses a synthetic fake answer for the reply-limit tests.
func gzipTestReply(t *testing.T, body []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(body); err != nil {
		t.Fatalf("gzip write failed: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close failed: %v", err)
	}
	return buf.Bytes()
}

// TestHeaderSmugglingRejected checks that the fake client enforces the same
// common header, body and traversal rules as the real client.
func TestHeaderSmugglingRejected(t *testing.T) {
	cases := []struct {
		name    string
		req     tara.Request
		wantMsg string
	}{
		{
			name: "accepted headers",
			req: tara.Request{Endpoint: "data", Header: http.Header{
				"Accept":              {"application/json"},
				"Content-Type":        {"application/json"},
				"x-upp-personal-code": {"SYNTHETIC-CODE"},
			}},
		},
		{
			name:    "cookie header",
			req:     tara.Request{Endpoint: "data", Header: http.Header{"Cookie": {"a=b"}}},
			wantMsg: "header not allowed",
		},
		{
			name: "mixed case duplicate",
			req: tara.Request{Endpoint: "data", Header: http.Header{
				"Accept": {"application/json"},
				"accept": {"text/html"},
			}},
			wantMsg: "duplicate header",
		},
		{
			name:    "repeated values",
			req:     tara.Request{Endpoint: "data", Header: http.Header{"Accept": {"application/json", "text/html"}}},
			wantMsg: "duplicate header",
		},
		{
			name:    "case alias",
			req:     tara.Request{Endpoint: "data", Header: http.Header{"accept": {"application/json"}}},
			wantMsg: "header not allowed",
		},
		{
			name:    "user selected origin",
			req:     tara.Request{Endpoint: "data", Header: http.Header{"Origin": {"https://evil.test"}}},
			wantMsg: "header not allowed",
		},
		{
			name:    "control in value",
			req:     tara.Request{Endpoint: "data", Header: http.Header{"Accept": {"a\r\nX: y"}}},
			wantMsg: "unsafe header value",
		},
		{
			name:    "encoded traversal",
			req:     tara.Request{Endpoint: "document", PathArgs: map[string]string{"id": "%2e%2e"}},
			wantMsg: "path arguments do not match",
		},
		{
			name:    "request body too large",
			req:     tara.Request{Endpoint: "data", Body: bytes.Repeat([]byte("x"), (64<<10)+1)},
			wantMsg: "request body too large",
		},
		{
			name:    "undeclared header",
			req:     tara.Request{Endpoint: "data", Header: http.Header{"Idempotency-Key": {"synthetic"}}},
			wantMsg: "header not allowed",
		},
		{
			name: "correlation header allowed on E12 endpoint",
			req:  tara.Request{Endpoint: "data_systems", Header: http.Header{"X-Correlation-Id": {"00000000-0000-4000-8000-000000000000"}}},
		},
		{
			name:    "correlation header rejected elsewhere",
			req:     tara.Request{Endpoint: "data", Header: http.Header{"X-Correlation-Id": {"00000000-0000-4000-8000-000000000000"}}},
			wantMsg: "header not allowed",
		},
		{
			name:    "raw parent traversal",
			req:     tara.Request{Endpoint: "document", PathArgs: map[string]string{"id": "../child"}},
			wantMsg: "path arguments do not match",
		},
		{
			name:    "raw backslash traversal",
			req:     tara.Request{Endpoint: "document", PathArgs: map[string]string{"id": `..\child`}},
			wantMsg: "path arguments do not match",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := NewFakeClient(stubDef(), true).On("data", 200, testBody).On("data_systems", 200, testBody)
			resp, err := c.Do(context.Background(), tc.req)
			if tc.wantMsg == "" {
				if err != nil {
					t.Fatalf("Do() error = %v, want none", err)
				}
				if resp == nil || resp.Status != 200 {
					t.Fatalf("Do() response is nil or has the wrong status, want 200")
				}
				return
			}
			if resp != nil {
				t.Fatalf("Do() returned a response with status %d, want none", resp.Status)
			}
			if err == nil {
				t.Fatalf("Do() = no error, want %q", tc.wantMsg)
			}
			if got, want := err.Error(), "bad_request: "+tc.wantMsg; got != want {
				t.Errorf("Do() error = %q, want %q", got, want)
			}
			if n := len(c.Requests()); n != 0 {
				t.Fatalf("a refused request recorded %d accepted request(s), want none", n)
			}
			if n := len(c.Refused()); n != 1 {
				t.Fatalf("a refused request recorded %d refused request(s), want 1", n)
			}
		})
	}
}

// TestNoSetCookieVisible checks that the fake response strips Set-Cookie and
// token headers just like the real client after the jar would process them,
// while keeping harmless headers.
func TestNoSetCookieVisible(t *testing.T) {
	const keep = "kept-value"
	c := NewFakeClient(stubDef(), false)
	c.OnFunc("data", func(tara.Request) (*tara.Response, error) {
		return &tara.Response{
			Status: 200,
			Header: http.Header{
				"Set-Cookie":       {"SESSION=secret; Path=/"},
				"X-Auth-Token":     {"synthetic-token"},
				"Authorization":    {"Bearer synthetic"},
				"WWW-Authenticate": {"Bearer"},
				"X-Id-Token":       {"synthetic-id-token"},
				"X-Keep":           {keep},
			},
			Body: []byte(testBody),
		}, nil
	})
	resp, err := c.Do(context.Background(), tara.Request{Endpoint: "data"})
	if err != nil {
		t.Fatalf("Do() returned an error: %v", err)
	}
	for _, name := range []string{"Set-Cookie", "X-Auth-Token", "X-Id-Token", "Authorization", "WWW-Authenticate"} {
		if got := resp.Header.Values(name); len(got) != 0 {
			t.Errorf("response exposes %d value(s) of %s, want none", len(got), name)
		}
	}
	if got := resp.Header.Get("X-Keep"); got != keep {
		t.Errorf("response dropped the harmless X-Keep header")
	}
}

// TestFakeClientLandingHeaders checks that the fake client mirrors the real
// client for the new portal header declarations: the declared constant header
// is accepted and sent, the secret landing header is refused from a plugin,
// and the declared secret response header is stripped in any casing.
func TestFakeClientLandingHeaders(t *testing.T) {
	policy := tara.Policy{
		Landing:         tara.LandingRule{Path: tara.LandingPathAuth, Query: tara.LandingQueryTabID, Header: tara.LandingHeaderTabID},
		ConstantHeaders: []tara.ConstantHeader{{Name: tara.CurrentLanguageName, Value: tara.CurrentLanguageET}},
	}
	countLanguageKeys := func(header http.Header) int {
		n := 0
		for name := range header {
			if strings.EqualFold(name, tara.CurrentLanguageName) {
				n++
			}
		}
		return n
	}
	c := NewFakeClient(policyStubService{stubService: stubDef(), policy: policy}, false)
	c.OnFunc("data", func(req tara.Request) (*tara.Response, error) {
		if got := req.Header.Get(tara.CurrentLanguageName); got != tara.CurrentLanguageET {
			t.Errorf("the answer callback saw currentLanguage %q, want %q", got, tara.CurrentLanguageET)
		}
		if got := countLanguageKeys(req.Header); got != 1 {
			t.Errorf("the answer callback saw %d currentLanguage keys, want 1", got)
		}
		echoURL := "https://health.test/auth?TabId=synthetic-secret&keep=1"
		return &tara.Response{
			Status: 200,
			Header: http.Header{
				"tAbId":            {"echoed-secret"},
				"Content-Location": {echoURL},
				"X-Echo":           {echoURL},
				"X-Keep":           {"kept"},
			},
			Body: []byte(`{"url":"` + echoURL + `"}`),
		}, nil
	})
	resp, err := c.Do(context.Background(), tara.Request{
		Endpoint: "data",
		Header:   http.Header{tara.CurrentLanguageName: {tara.CurrentLanguageET}},
	})
	if err != nil {
		t.Fatalf("Do() with the declared constant header returned an error: %v", err)
	}
	for name := range resp.Header {
		if strings.EqualFold(name, tara.LandingHeaderTabID) {
			t.Fatalf("the fake response exposed declaration header %q", name)
		}
	}
	for name, values := range resp.Header {
		for _, value := range values {
			if strings.Contains(value, tara.LandingQueryTabID) {
				t.Fatalf("fake response header %q exposed the landing parameter", name)
			}
		}
	}
	if strings.Contains(string(resp.Body), tara.LandingQueryTabID) {
		t.Fatal("fake response body exposed the landing parameter")
	}
	if resp.Header.Get("X-Keep") != "kept" {
		t.Fatal("the fake response lost a harmless header")
	}
	if reqs := c.Requests(); len(reqs) != 1 || countLanguageKeys(reqs[0].Header) != 1 {
		t.Fatal("the fake recorded duplicate currentLanguage headers")
	}

	// A plugin cannot set the secret landing header.
	secretReq := tara.Request{
		Endpoint: "data",
		Header:   http.Header{tara.LandingHeaderTabID: {"attacker"}},
	}
	if _, err := c.Do(context.Background(), secretReq); err == nil || err.Error() != "bad_request: header not allowed" {
		t.Fatalf("the fake accepted a plugin landing header: %v", err)
	}

	// The constant header is rejected with a wrong value or on an undeclared
	// portal.
	wrong := tara.Request{
		Endpoint: "data",
		Header:   http.Header{tara.CurrentLanguageName: {"de"}},
	}
	if _, err := c.Do(context.Background(), wrong); err == nil || err.Error() != "bad_request: header not allowed" {
		t.Fatalf("the fake accepted a wrong constant value: %v", err)
	}
	plain := NewFakeClient(stubDef(), false)
	if _, err := plain.Do(context.Background(), tara.Request{
		Endpoint: "data",
		Header:   http.Header{tara.CurrentLanguageName: {tara.CurrentLanguageET}},
	}); err == nil || err.Error() != "bad_request: header not allowed" {
		t.Fatalf("an undeclared fake portal accepted currentLanguage: %v", err)
	}
	// An undeclared portal keeps its own response headers unchanged.
	plain.OnFunc("data", func(tara.Request) (*tara.Response, error) {
		header := http.Header{}
		header.Set("TabId", "portal-value")
		return &tara.Response{Status: 200, Header: header, Body: []byte(testBody)}, nil
	})
	plainResp, err := plain.Do(context.Background(), tara.Request{Endpoint: "data"})
	if err != nil {
		t.Fatalf("undeclared fake response returned an error: %v", err)
	}
	if plainResp.Header.Get("TabId") != "portal-value" {
		t.Fatal("an undeclared fake portal lost its own response header")
	}

	// The declared constant header is injected even when the plugin omits it.
	c2 := NewFakeClient(policyStubService{stubService: stubDef(), policy: policy}, false).On("data", 200, testBody)
	if _, err := c2.Do(context.Background(), tara.Request{Endpoint: "data"}); err != nil {
		t.Fatalf("Do() without the constant header returned an error: %v", err)
	}
	reqs := c2.Requests()
	if len(reqs) != 1 || reqs[0].Header.Get(tara.CurrentLanguageName) != tara.CurrentLanguageET ||
		countLanguageKeys(reqs[0].Header) != 1 {
		t.Fatal("the fake did not record exactly one injected declared constant header")
	}
}

// TestFakeClientCSRFHeaderRefused checks that the fake client refuses the
// core-owned CSRF header from a plugin even when its name is otherwise allowed
// on the endpoint, as the real client does.
func TestFakeClientCSRFHeaderRefused(t *testing.T) {
	policy := tara.Policy{CSRF: tara.CSRFPolicy{Cookie: "XSRF-TOKEN", Header: "X-Correlation-Id"}}
	c := NewFakeClient(policyStubService{stubService: stubDef(), policy: policy}, false).On("data_systems", 200, testBody)
	for _, name := range []string{"X-Correlation-Id", "x-correlation-id"} {
		_, err := c.Do(context.Background(), tara.Request{
			Endpoint: "data_systems",
			Header:   http.Header{name: {"caller-value"}},
		})
		if err == nil || err.Error() != "bad_request: header not allowed" {
			t.Fatalf("the fake accepted plugin CSRF header %q: %v", name, err)
		}
	}
	if got := len(c.Requests()); got != 0 {
		t.Fatalf("the fake sent %d request(s) with a plugin CSRF header, want 0", got)
	}

	// The fake strips the declared CSRF response header in any casing, even
	// when its name does not contain "token".
	responsePolicy := tara.Policy{CSRF: tara.CSRFPolicy{Cookie: "XSRF-TOKEN", Header: "X-Custom-CSRF"}}
	c2 := NewFakeClient(policyStubService{stubService: stubDef(), policy: responsePolicy}, false)
	c2.OnFunc("data", func(tara.Request) (*tara.Response, error) {
		return &tara.Response{
			Status: 200,
			Header: http.Header{
				"x-cUsToM-csrf": {"server-value"},
				"X-Keep":        {"kept"},
			},
			Body: []byte(testBody),
		}, nil
	})
	resp, err := c2.Do(context.Background(), tara.Request{Endpoint: "data"})
	if err != nil {
		t.Fatalf("Do() returned an error: %v", err)
	}
	for name := range resp.Header {
		if strings.EqualFold(name, "X-Custom-CSRF") {
			t.Fatalf("the fake response exposed the declared CSRF header %q", name)
		}
	}
	if resp.Header.Get("X-Keep") != "kept" {
		t.Fatal("the fake response dropped a harmless header")
	}
}

// TestFakeClientLandingResponseParity checks that FakeClient uses the same
// decoded JSON and whole-query response scrubbing as the real data client.
func TestFakeClientLandingResponseParity(t *testing.T) {
	policy := tara.Policy{
		Landing:         tara.LandingRule{Path: tara.LandingPathAuth, Query: tara.LandingQueryTabID, Header: tara.LandingHeaderTabID},
		ConstantHeaders: []tara.ConstantHeader{{Name: tara.CurrentLanguageName, Value: tara.CurrentLanguageET}},
	}
	body := `{"url":"https://health.test/auth?T\u0061bId=synthetic-secret&keep=1"}`
	c := NewFakeClient(policyStubService{stubService: stubDef(), policy: policy}, false)
	c.OnFunc("data", func(tara.Request) (*tara.Response, error) {
		return &tara.Response{
			Status: 200,
			Header: http.Header{"Content-Location": {"https://health.test/auth?TabId=synthetic-secret&keep=1"}},
			Body:   []byte(body),
		}, nil
	})
	resp, err := c.Do(context.Background(), tara.Request{Endpoint: "data"})
	if err != nil {
		t.Fatalf("Do() returned an error: %v", err)
	}
	if strings.Contains(string(resp.Body), "keep=1") || strings.Contains(string(resp.Body), "TabId") ||
		strings.Contains(string(resp.Body), "synthetic-secret") {
		t.Fatalf("the fake response body kept a query or secret: %s", resp.Body)
	}
	var decoded struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(resp.Body, &decoded); err != nil {
		t.Fatalf("decoding the fake response body: %v", err)
	}
	u, err := url.Parse(decoded.URL)
	if err != nil || u.RawQuery != "" {
		t.Fatalf("the fake response URL kept a query: %q", decoded.URL)
	}
	if got := resp.Header.Get("Content-Location"); strings.Contains(got, "?") {
		t.Fatalf("the fake response header kept a query: %q", got)
	}
}

// TestReplyLimit checks the fake client's decoded reply limit, response header
// limit and per-operation request quota.
func TestReplyLimit(t *testing.T) {
	t.Run("compressed error over limit", func(t *testing.T) {
		c := NewFakeClient(stubDef(), false)
		c.OnFunc("data", func(tara.Request) (*tara.Response, error) {
			return &tara.Response{
				Status: 500,
				Header: http.Header{"Content-Encoding": {"gzip"}},
				Body:   gzipTestReply(t, bytes.Repeat([]byte("e"), maxBody+1)),
			}, nil
		})
		resp, err := c.Do(context.Background(), tara.Request{Endpoint: "data"})
		if resp != nil {
			t.Fatalf("an oversized compressed error returned a response with status %d, want none", resp.Status)
		}
		if Code := tara.CodeOf(err); Code != tara.CodeUpstream {
			t.Fatalf("CodeOf(error) = %q, want %q", Code, tara.CodeUpstream)
		}
		if err == nil || err.Error() != "upstream_failure: response too large" {
			t.Fatalf("error = %v, want %q", err, "upstream_failure: response too large")
		}
	})

	t.Run("compressed error decoded within limit", func(t *testing.T) {
		const body = `{"error":"synthetic"}`
		c := NewFakeClient(stubDef(), false)
		c.OnFunc("data", func(tara.Request) (*tara.Response, error) {
			return &tara.Response{
				Status: 500,
				Header: http.Header{"Content-Encoding": {"gzip"}},
				Body:   gzipTestReply(t, []byte(body)),
			}, nil
		})
		resp, err := c.Do(context.Background(), tara.Request{Endpoint: "data"})
		if err != nil {
			t.Fatalf("Do() returned an error: %v", err)
		}
		if resp.Status != 500 {
			t.Fatalf("status = %d, want 500", resp.Status)
		}
		if string(resp.Body) != body {
			t.Fatal("the decoded error body does not match")
		}
		if got := resp.Header.Get("Content-Encoding"); got != "" {
			t.Errorf("decoded response still declares Content-Encoding %q, want empty", got)
		}
	})

	t.Run("request quota", func(t *testing.T) {
		c := NewFakeClient(stubDef(), true).On("data", 200, testBody)
		for i := 0; i < 64; i++ {
			if _, err := c.Do(context.Background(), tara.Request{Endpoint: "data"}); err != nil {
				t.Fatalf("request %d returned an error: %v", i+1, err)
			}
		}
		resp, err := c.Do(context.Background(), tara.Request{Endpoint: "data"})
		if resp != nil {
			t.Fatalf("request 65 returned a response with status %d, want none", resp.Status)
		}
		if err == nil || err.Error() != "bad_request: too many requests for this operation" {
			t.Fatalf("request 65 error = %v, want %q", err, "bad_request: too many requests for this operation")
		}
		if n := len(c.Requests()); n != 64 {
			t.Fatalf("fake accepted %d request(s), want 64", n)
		}
	})

	t.Run("generated headers budget", func(t *testing.T) {
		c := NewFakeClient(stubDef(), true).On("data", 200, testBody)
		req := tara.Request{Endpoint: "data", Header: http.Header{
			"Accept": {strings.Repeat("a", 32750)},
		}}
		resp, err := c.Do(context.Background(), req)
		if resp != nil {
			t.Fatalf("an over-budget request returned a response with status %d, want none", resp.Status)
		}
		if err == nil || err.Error() != "bad_request: request headers too large" {
			t.Fatalf("over-budget request error = %v, want %q", err, "bad_request: request headers too large")
		}
		if n := len(c.Requests()); n != 0 {
			t.Fatalf("an over-budget request was recorded %d time(s), want none", n)
		}
	})

	t.Run("response headers too large", func(t *testing.T) {
		c := NewFakeClient(stubDef(), false)
		c.OnFunc("data", func(tara.Request) (*tara.Response, error) {
			return &tara.Response{
				Status: 200,
				Header: http.Header{"X-Big": {strings.Repeat("a", 32<<10)}},
				Body:   []byte(testBody),
			}, nil
		})
		resp, err := c.Do(context.Background(), tara.Request{Endpoint: "data"})
		if resp != nil {
			t.Fatalf("an oversized response header was returned with status %d, want none", resp.Status)
		}
		if err == nil || err.Error() != "upstream_failure: response headers too large" {
			t.Fatalf("error = %v, want %q", err, "upstream_failure: response headers too large")
		}
	})
}

// TestClosedClientCannotSend checks closed clients, canceled contexts and a
// panicking answer callback: none of them may leave the fake usable.
func TestClosedClientCannotSend(t *testing.T) {
	t.Run("closed client", func(t *testing.T) {
		c := NewFakeClient(stubDef(), true).On("data", 200, testBody)
		c.Close()
		resp, err := c.Do(context.Background(), tara.Request{Endpoint: "data"})
		if resp != nil {
			t.Fatalf("a closed client returned a response with status %d, want none", resp.Status)
		}
		if err == nil || err.Error() != "bad_request: operation is over" {
			t.Fatalf("closed client error = %v, want %q", err, "bad_request: operation is over")
		}
		if n := len(c.Requests()); n != 0 {
			t.Fatalf("a closed client recorded %d request(s), want none", n)
		}
	})

	t.Run("canceled context", func(t *testing.T) {
		c := NewFakeClient(stubDef(), true).On("data", 200, testBody)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		resp, err := c.Do(ctx, tara.Request{Endpoint: "data"})
		if resp != nil {
			t.Fatalf("a canceled context returned a response with status %d, want none", resp.Status)
		}
		if err == nil || err.Error() != "timeout: deadline reached" {
			t.Fatalf("canceled context error = %v, want %q", err, "timeout: deadline reached")
		}
		if n := len(c.Requests()); n != 0 {
			t.Fatalf("a canceled context recorded %d request(s), want none", n)
		}
		for i := 0; i < 65; i++ {
			if _, err := c.Do(ctx, tara.Request{Endpoint: "data"}); err == nil {
				t.Fatalf("canceled request %d returned no error", i+1)
			}
		}
		if _, err := c.Do(context.Background(), tara.Request{Endpoint: "data"}); err != nil {
			t.Fatalf("valid request after canceled attempts returned an error: %v", err)
		}
	})

	t.Run("panic closes client", func(t *testing.T) {
		c := NewFakeClient(stubDef(), true)
		c.OnFunc("data", func(tara.Request) (*tara.Response, error) {
			panic("synthetic answer panic")
		})
		func() {
			defer func() {
				if recover() == nil {
					t.Fatal("a panicking answer callback did not panic")
				}
			}()
			_, _ = c.Do(context.Background(), tara.Request{Endpoint: "data"})
		}()
		if !c.closed {
			t.Fatal("a panicking answer callback left the fake client open")
		}
		resp, err := c.Do(context.Background(), tara.Request{Endpoint: "data"})
		if resp != nil {
			t.Fatalf("a client after a panic returned a response with status %d, want none", resp.Status)
		}
		if err == nil || err.Error() != "bad_request: operation is over" {
			t.Fatalf("client after a panic error = %v, want %q", err, "bad_request: operation is over")
		}
	})
}

// TestOriginOnlyWhenDeclared checks that the fake synthesizes Origin from the
// declared portal origin only for an endpoint that declares SendOrigin.
func TestOriginOnlyWhenDeclared(t *testing.T) {
	def := stubDef()
	def.endpoints = append(def.endpoints, tara.Endpoint{
		Name: "origin", Method: "PUT", Path: "/api/origin", StateChanging: true, SendOrigin: true,
	})
	c := NewFakeClient(def, false)
	var gotOrigin string
	c.OnFunc("origin", func(req tara.Request) (*tara.Response, error) {
		gotOrigin = req.Header.Get("Origin")
		return &tara.Response{Status: 200}, nil
	})
	if _, err := c.Do(context.Background(), tara.Request{Endpoint: "data"}); err != nil {
		t.Fatalf("data request returned an error: %v", err)
	}
	if gotOrigin != "" {
		t.Fatalf("plain request carried Origin %q, want none", gotOrigin)
	}
	if _, err := c.Do(context.Background(), tara.Request{Endpoint: "origin"}); err != nil {
		t.Fatalf("origin request returned an error: %v", err)
	}
	if gotOrigin != def.Origin() {
		t.Errorf("origin request carried Origin %q, want the declared portal origin", gotOrigin)
	}
}

// TestFakeBrokerScopesOperationClient checks that each Run gets its own scoped
// fake client with an independent request counter, closed on return or panic.
func TestFakeBrokerScopesOperationClient(t *testing.T) {
	principal := tara.Actor{ID: "SYNTHETIC-PRINCIPAL", Name: "Mari", Kind: "person", Relation: "SELF"}
	fc := NewFakeClient(stubDef(), true).On("data", 200, testBody)
	b := NewFakeBroker(FakeService{
		Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
		Principal: &principal, Client: fc,
	})
	req := tara.Request{Endpoint: "data"}

	var first tara.Client
	if _, _, err := b.Run(context.Background(), "health", "", tara.RunHooks{},
		func(ctx context.Context, op *tara.Op) (any, error) {
			first = op.Client
			if _, err := op.Client.Do(ctx, req); err != nil {
				return nil, err
			}
			return "ok", nil
		}); err != nil {
		t.Fatalf("Run returned an error: %v", err)
	}
	before := len(fc.Requests())
	resp, err := first.Do(context.Background(), req)
	if resp != nil {
		t.Fatalf("a retained operation client returned a response with status %d, want none", resp.Status)
	}
	if err == nil || err.Error() != "bad_request: operation is over" {
		t.Fatalf("retained operation client error = %v, want %q", err, "bad_request: operation is over")
	}
	if after := len(fc.Requests()); after != before {
		t.Fatalf("a retained operation client sent %d extra request(s), want none", after-before)
	}

	var panicked tara.Client
	_, _, err = b.Run(context.Background(), "health", "", tara.RunHooks{},
		func(ctx context.Context, op *tara.Op) (any, error) {
			panicked = op.Client
			if _, err := op.Client.Do(ctx, req); err != nil {
				return nil, err
			}
			panic("synthetic broker handler panic")
		})
	if tara.CodeOf(err) != tara.CodeUpstream {
		t.Fatalf("panicking handler gave code %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
	}
	before = len(fc.Requests())
	resp, err = panicked.Do(context.Background(), req)
	if resp != nil {
		t.Fatalf("a client retained after panic returned a response with status %d, want none", resp.Status)
	}
	if err == nil || err.Error() != "bad_request: operation is over" {
		t.Fatalf("client retained after panic error = %v, want %q", err, "bad_request: operation is over")
	}
	if after := len(fc.Requests()); after != before {
		t.Fatalf("a client retained after panic sent %d extra request(s), want none", after-before)
	}

	// Each operation has a fresh counter, so many single-request operations fit.
	before = len(fc.Requests())
	for i := 0; i < 65; i++ {
		var current tara.Client
		if _, _, err := b.Run(context.Background(), "health", "", tara.RunHooks{},
			func(ctx context.Context, op *tara.Op) (any, error) {
				current = op.Client
				if current == first {
					return nil, tara.Errf(tara.CodeBadRequest, "reused operation client")
				}
				_, err := current.Do(ctx, req)
				return "ok", err
			}); err != nil {
			t.Fatalf("operation %d returned an error: %v", i+1, err)
		}
	}
	if after := len(fc.Requests()); after != before+65 {
		t.Fatalf("65 operations recorded %d request(s), want %d", after-before, 65)
	}
}

// TestCorrelationHeaderOnlyE12Endpoints checks that the fake enforces the E12
// X-Correlation-Id exception by the real endpoint declaration, not just a
// service-local name.
func TestCorrelationHeaderOnlyE12Endpoints(t *testing.T) {
	def := stubService{
		name:   "other",
		title:  "Other portal",
		origin: "https://other.test",
		endpoints: []tara.Endpoint{
			{Name: "usages", Method: "GET", Path: "/api/data", AgentReadable: true},
		},
	}
	c := NewFakeClient(def, true).On("usages", 200, testBody)
	req := tara.Request{
		Endpoint: "usages",
		Header:   http.Header{"X-Correlation-Id": {"00000000-0000-4000-8000-000000000000"}},
	}
	resp, err := c.Do(context.Background(), req)
	if resp != nil {
		t.Fatalf("Do() returned a response with status %d, want none", resp.Status)
	}
	if err == nil || err.Error() != "bad_request: header not allowed" {
		t.Fatalf("Do() error = %v, want %q", err, "bad_request: header not allowed")
	}
	if n := len(c.Requests()); n != 0 {
		t.Fatalf("the unrelated service recorded %d request(s), want none", n)
	}
}

// The synthetic multiplexed-POST fixtures of the fake client parity tests.
const (
	fakeSharedPostPath = "/rest/general-request"

	fakeFetchPayload   = `{"mode":"FETCH","resource":"patient","patient":{"code":"SYNTHETIC-PATIENT"},"relations":["masterMessage"]}`
	fakeSavePayload    = `{"mode":"SAVE","resource":"message","patient":{"code":"SYNTHETIC-PATIENT"},"items":[{"type":"message","text":"synthetic body"}]}`
	fakePartialPayload = `{"mode":"SAVE_PARTIAL","resource":"message","patient":{"code":"SYNTHETIC-PATIENT"},"items":[{"type":"message","id":"SYN-1","status":"completed"}]}`
)

// exactBodyValidator accepts only one exact payload, which makes each
// operation's validator reject every other operation's body.
func exactBodyValidator(want string) func([]byte) error {
	return func(body []byte) error {
		if string(body) != want {
			return errors.New("body does not match this operation")
		}
		return nil
	}
}

func multiplexedStub() stubService {
	return stubService{
		name:   "synthetic",
		title:  "Synthetic",
		origin: "https://synthetic.test",
		endpoints: []tara.Endpoint{
			{
				Name: "fetch", Method: "POST", Path: fakeSharedPostPath, AgentReadable: true,
				MaxBody: 1024, ValidateBody: exactBodyValidator(fakeFetchPayload),
			},
			{
				Name: "save", Method: "POST", Path: fakeSharedPostPath, StateChanging: true,
				MaxBody: 1024, ValidateBody: exactBodyValidator(fakeSavePayload),
			},
			{
				Name: "save_partial", Method: "POST", Path: fakeSharedPostPath, StateChanging: true,
				MaxBody: 1024, ValidateBody: exactBodyValidator(fakePartialPayload),
			},
		},
	}
}

// TestNoSAVEThroughRead checks that the fake client enforces the shared-path
// body validators and the read-only agent mode like the real client does.
func TestNoSAVEThroughRead(t *testing.T) {
	t.Run("unvalidated multiplexed declaration refused", func(t *testing.T) {
		def := stubService{
			name:   "synthetic",
			title:  "Synthetic",
			origin: "https://synthetic.test",
			endpoints: []tara.Endpoint{
				{Name: "fetch", Method: "POST", Path: fakeSharedPostPath, AgentReadable: true},
				{Name: "save", Method: "POST", Path: fakeSharedPostPath, StateChanging: true, ValidateBody: exactBodyValidator(fakeSavePayload)},
			},
		}
		c := NewFakeClient(def, true)
		c.On("fetch", 200, testBody).On("save", 200, testBody)
		resp, err := c.Do(context.Background(), tara.Request{Endpoint: "fetch", Body: []byte(fakeSavePayload)})
		if resp != nil {
			t.Fatalf("Do() returned a response for an unvalidated multiplexed declaration, want none")
		}
		want := "bad_request: multiplexed POST requires a body validator"
		if err == nil || err.Error() != want {
			t.Fatalf("Do() error = %v, want %q", err, want)
		}
		if got := len(c.Requests()); got != 0 {
			t.Fatalf("the fake dispatched %d request(s), want none", got)
		}
		if got := len(c.Refused()); got != 1 {
			t.Fatalf("the fake recorded %d refused request(s), want 1", got)
		}
	})

	c := NewFakeClient(multiplexedStub(), true)
	c.On("fetch", 200, testBody).On("save", 200, testBody).On("save_partial", 200, testBody)

	mutations := []struct {
		name string
		body string
	}{
		{"mode changed to SAVE", fakeSavePayload},
		{"mode changed to SAVE_PARTIAL", fakePartialPayload},
		{"nested key added", `{"mode":"FETCH","resource":"patient","patient":{"code":"SYNTHETIC-PATIENT"},"relations":["masterMessage"],"extra":true}`},
		{"relation changed", `{"mode":"FETCH","resource":"patient","patient":{"code":"SYNTHETIC-PATIENT"},"relations":["clinicalNotes"]}`},
		{"duplicate key", `{"mode":"FETCH","mode":"FETCH","resource":"patient","patient":{"code":"SYNTHETIC-PATIENT"},"relations":["masterMessage"]}`},
	}
	for _, m := range mutations {
		t.Run(m.name, func(t *testing.T) {
			resp, err := c.Do(context.Background(), tara.Request{Endpoint: "fetch", Body: []byte(m.body)})
			if resp != nil {
				t.Fatalf("Do() returned a response for a mutated read body, want none")
			}
			if err == nil || err.Error() != "bad_request: invalid request body" {
				t.Fatalf("Do() error = %v, want %q", err, "bad_request: invalid request body")
			}
		})
	}
	if got := len(c.Requests()); got != 0 {
		t.Fatalf("the fake dispatched %d refused request(s), want none", got)
	}
	if got := len(c.Refused()); got != len(mutations) {
		t.Fatalf("the fake recorded %d refused request(s), want %d", got, len(mutations))
	}
	for _, name := range []string{"save", "save_partial"} {
		resp, err := c.Do(context.Background(), tara.Request{Endpoint: name, Body: []byte(fakeSavePayload)})
		if resp != nil {
			t.Fatalf("Do(%s) returned a response in agent mode, want none", name)
		}
		if err == nil || err.Error() != "bad_request: endpoint not available to tools" {
			t.Fatalf("Do(%s) error = %v, want %q", name, err, "bad_request: endpoint not available to tools")
		}
	}

	// Control: the valid FETCH payload is sent unchanged.
	resp, err := c.Do(context.Background(), tara.Request{Endpoint: "fetch", Body: []byte(fakeFetchPayload)})
	if err != nil {
		t.Fatalf("Do(fetch) = %v, want nil", err)
	}
	if resp == nil || resp.Status != 200 {
		t.Fatalf("Do(fetch) status = %v, want 200", resp)
	}
	reqs := c.Requests()
	if len(reqs) != 1 {
		t.Fatalf("the fake dispatched %d valid request(s), want 1", len(reqs))
	}
	if got := string(reqs[0].Body); got != fakeFetchPayload {
		t.Fatalf("the fake dispatched body %q, want %q", got, fakeFetchPayload)
	}
}

// TestBodyCopy checks that the fake validates and sends a frozen copy of the
// request body, so neither the caller's later mutation nor a mutating
// validator can change the bytes the answer sees.
func TestBodyCopy(t *testing.T) {
	const wantBody = `{"mode":"FETCH","patient":{"code":"SYNTHETIC-PATIENT"}}`
	var payload []byte
	validatorCalls := 0
	def := stubService{
		name:   "copy-test",
		title:  "Copy test",
		origin: "https://copy.test",
		endpoints: []tara.Endpoint{{
			Name: "shared", Method: "POST", Path: "/rest/general-request",
			AgentReadable: true, MaxBody: 1024,
			ValidateBody: func(body []byte) error {
				validatorCalls++
				// Mutate the caller's original slice inside the validator,
				// before dispatch, as well as the argument it was given.
				for i := range payload {
					payload[i] = 'Y'
				}
				for i := range body {
					body[i] = 'X'
				}
				return nil
			},
		}},
	}
	var seen []byte
	c := NewFakeClient(def, true)
	c.OnFunc("shared", func(req tara.Request) (*tara.Response, error) {
		seen = append([]byte(nil), req.Body...)
		return &tara.Response{Status: 200, Body: []byte(testBody)}, nil
	})

	payload = []byte(wantBody)
	resp, err := c.Do(context.Background(), tara.Request{Endpoint: "shared", Body: payload})
	if err != nil {
		t.Fatalf("Do() error = %v, want none", err)
	}
	if resp == nil || resp.Status != 200 {
		t.Fatalf("Do() status = %v, want 200", resp)
	}
	// A later mutation of the caller's slice cannot change the sent bytes.
	copy(payload, bytes.Repeat([]byte("Z"), len(payload)))

	if validatorCalls != 1 {
		t.Fatalf("ValidateBody called %d time(s), want 1", validatorCalls)
	}
	if string(seen) != wantBody {
		t.Fatalf("answer saw body %q, want %q", string(seen), wantBody)
	}
	reqs := c.Requests()
	if len(reqs) != 1 {
		t.Fatalf("Requests() = %d, want 1", len(reqs))
	}
	if got := string(reqs[0].Body); got != wantBody {
		t.Fatalf("recorded body = %q, want %q", got, wantBody)
	}
}

// TestFakeEnforcesSamePolicy checks that NewToolClient binds a fake client to
// the selected tool's name and write permission, rejects service-mode named
// writes, validates its arguments, and that the conformance suite passes that
// named authority through cases with multiple responses on one path.
func TestFakeEnforcesSamePolicy(t *testing.T) {
	def := stubService{
		name:   "health",
		title:  "Terviseportaal",
		origin: "https://health.test",
		endpoints: []tara.Endpoint{
			{Name: "read", Method: "GET", Path: "/api/read", AgentReadable: true},
			{Name: "context", Method: "GET", Path: "/api/context", AgentReadable: true, OnlyTool: "writer"},
			{Name: "restricted", Method: "GET", Path: "/api/restricted", AgentReadable: true, OnlyTool: "reader"},
			{Name: "write", Method: "PUT", Path: "/api/write", StateChanging: true, AgentWriteTool: "writer"},
			{Name: "other", Method: "PUT", Path: "/api/other", StateChanging: true, AgentWriteTool: "other"},
			{Name: "refresh", Method: "GET", Path: "/sso/refresh", StateChanging: true},
		},
	}
	const denied = "bad_request: endpoint not available to tools"
	requestEndpoints := func(c *FakeClient) []string {
		var out []string
		for _, req := range c.Requests() {
			out = append(out, req.Endpoint)
		}
		return out
	}
	refusedEndpoints := func(c *FakeClient) []string {
		var out []string
		for _, req := range c.Refused() {
			out = append(out, req.Endpoint)
		}
		return out
	}
	armed := func(t *testing.T, name string, write bool) *FakeClient {
		t.Helper()
		c := NewToolClient(def, name, write)
		if c == nil {
			t.Fatalf("NewToolClient(%q, %v) returned nil", name, write)
		}
		for _, ep := range def.endpoints {
			c.On(ep.Name, 200, testBody)
		}
		return c
	}
	try := func(t *testing.T, c *FakeClient, endpoint string) (*tara.Response, error) {
		t.Helper()
		return c.Do(context.Background(), tara.Request{Endpoint: endpoint})
	}

	t.Run("reader cannot write", func(t *testing.T) {
		c := armed(t, "reader", false)
		for _, ep := range []string{"read", "restricted"} {
			resp, err := try(t, c, ep)
			if err != nil || resp == nil || resp.Status != 200 {
				t.Fatalf("reader could not read endpoint %q", ep)
			}
		}
		for _, ep := range []string{"context", "write", "other", "refresh"} {
			if resp, err := try(t, c, ep); err == nil || err.Error() != denied || resp != nil {
				t.Fatalf("reader was not refused endpoint %q with %q", ep, denied)
			}
		}
		if got, want := requestEndpoints(c), []string{"read", "restricted"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("accepted endpoints = %v, want %v", got, want)
		}
		if got, want := refusedEndpoints(c), []string{"context", "write", "other", "refresh"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("refused endpoints = %v, want %v", got, want)
		}
	})

	t.Run("named write reaches its own endpoint and context only", func(t *testing.T) {
		c := armed(t, "writer", true)
		for _, ep := range []string{"context", "write", "read"} {
			resp, err := try(t, c, ep)
			if err != nil || resp == nil || resp.Status != 200 {
				t.Fatalf("named write could not read endpoint %q", ep)
			}
		}
		for _, ep := range []string{"restricted", "other", "refresh"} {
			if resp, err := try(t, c, ep); err == nil || err.Error() != denied || resp != nil {
				t.Fatalf("named write was not refused endpoint %q with %q", ep, denied)
			}
		}
		if got, want := requestEndpoints(c), []string{"context", "write", "read"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("accepted endpoints = %v, want %v", got, want)
		}
		if got, want := refusedEndpoints(c), []string{"restricted", "other", "refresh"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("refused endpoints = %v, want %v", got, want)
		}
	})

	t.Run("spoofed tool name without write cannot write", func(t *testing.T) {
		c := armed(t, "writer", false)
		for _, ep := range []string{"write", "other", "refresh"} {
			if resp, err := try(t, c, ep); err == nil || err.Error() != denied || resp != nil {
				t.Fatalf("read authority naming writer was not refused endpoint %q with %q", ep, denied)
			}
		}
	})

	t.Run("service mode excludes named writes", func(t *testing.T) {
		c := NewFakeClient(def, false)
		for _, ep := range def.endpoints {
			c.On(ep.Name, 200, testBody)
		}
		for _, ep := range []string{"refresh", "read"} {
			resp, err := try(t, c, ep)
			if err != nil || resp == nil || resp.Status != 200 {
				t.Fatalf("service mode could not read endpoint %q", ep)
			}
		}
		for _, ep := range []string{"write", "other"} {
			if resp, err := try(t, c, ep); err == nil || err.Error() != denied || resp != nil {
				t.Fatalf("service mode was not refused endpoint %q with %q", ep, denied)
			}
		}
	})

	t.Run("invalid arguments panic", func(t *testing.T) {
		if msg := mustPanic(t, "NewToolClient with no service", func() {
			NewToolClient(nil, "writer", true)
		}); msg == "" {
			t.Fatalf("NewToolClient nil service panic carried no message")
		}
		if msg := mustPanic(t, "NewToolClient with no tool name", func() {
			NewToolClient(def, "", true)
		}); msg == "" {
			t.Fatalf("NewToolClient empty tool name panic carried no message")
		}
	})

	t.Run("conformance passes named authority and multiple responses on one path", func(t *testing.T) {
		failures, ran := runChecks(namedWriteProvider{}, namedWriteCases(), goodIdentity())
		for _, f := range failures {
			t.Errorf("conformance failed %q: %s", f.Subtest, f.Msg)
		}
		if len(failures) != 0 {
			t.Fatalf("conformance reported %d failure(s) for the named write provider, want 0", len(failures))
		}
		sawWriter := false
		for _, name := range ran {
			if name == "cases/writer/ok" {
				sawWriter = true
			}
		}
		if !sawWriter {
			t.Fatalf("conformance ran no cases/writer/ok subtest")
		}
		brokenFailures, _ := runChecks(badNamedWriteProvider{}, namedWriteCases(), goodIdentity())
		if len(brokenFailures) == 0 {
			t.Fatalf("conformance passed a read-only tool whose endpoint declares a named write")
		}
		sawBrokenWriter := false
		for _, f := range brokenFailures {
			if f.Subtest == "cases/writer/ok" {
				sawBrokenWriter = true
			}
		}
		if !sawBrokenWriter {
			t.Fatalf("conformance did not fail cases/writer/ok for the read-only named write tool")
		}
		mismatchCases := namedWriteCases()
		for i := range mismatchCases {
			if mismatchCases[i].Name == "writer" {
				mismatchCases[i].Responses["save"] = `{"fetch":true}`
			}
		}
		mismatchFailures, _ := runChecks(namedWriteProvider{}, mismatchCases, goodIdentity())
		if len(mismatchFailures) == 0 {
			t.Fatalf("conformance passed when the save endpoint received the fetch response on a shared path")
		}
		sawMismatch := false
		for _, f := range mismatchFailures {
			if f.Subtest == "cases/writer/ok" {
				sawMismatch = true
			}
		}
		if !sawMismatch {
			t.Fatalf("conformance did not fail cases/writer/ok when the save endpoint received the fetch response")
		}
	})
}

// TestFakeDeliveryUnknown: the fake client gives a named clinical write the same
// delivery_unknown error as the real client when the answer is lost after the
// request was recorded, while an ordinary read and a service operation keep
// their transport error.
func TestFakeDeliveryUnknown(t *testing.T) {
	const want = "delivery_unknown: delivery unknown, check the conversation before sending again"
	def := stubService{
		name:   "writes",
		title:  "Writes portal",
		origin: "https://writes.test",
		endpoints: []tara.Endpoint{
			{Name: "read", Method: "GET", Path: "/api/read", AgentReadable: true},
			{Name: "send", Method: "PUT", Path: "/api/send", StateChanging: true, AgentWriteTool: "send_message"},
			{Name: "refresh", Method: "GET", Path: "/api/refresh", StateChanging: true},
		},
	}
	requested := func(c *FakeClient) []string {
		var out []string
		for _, req := range c.Requests() {
			out = append(out, req.Endpoint)
		}
		return out
	}

	t.Run("broken write trip", func(t *testing.T) {
		c := NewToolClient(def, "send_message", true)
		c.On("read", 200, testBody).FailTransport("send")
		resp, err := c.Do(context.Background(), tara.Request{Endpoint: "send"})
		if resp != nil {
			t.Fatalf("Do on a broken named write returned a response, want none")
		}
		if err == nil || err.Error() != want {
			t.Fatalf("Do on a broken named write did not give the fixed delivery unknown error")
		}
		if got := tara.CodeOf(err); got != tara.CodeDeliveryUnknown {
			t.Errorf("CodeOf(Do) = %q, want %q", got, tara.CodeDeliveryUnknown)
		}
		if got, wantEndpoints := requested(c), []string{"send"}; !reflect.DeepEqual(got, wantEndpoints) {
			t.Errorf("dispatched endpoints = %v, want %v", got, wantEndpoints)
		}
	})

	t.Run("failed write answer callback", func(t *testing.T) {
		const marker = "BACKEND-SECRET-51cf"
		c := NewToolClient(def, "send_message", true)
		c.OnFunc("send", func(tara.Request) (*tara.Response, error) {
			return nil, errors.New("the backend said " + marker)
		})
		resp, err := c.Do(context.Background(), tara.Request{Endpoint: "send"})
		if resp != nil {
			t.Fatalf("Do on a failing named write answer returned a response, want none")
		}
		if err == nil || err.Error() != want {
			t.Fatalf("a failing named write answer did not give the fixed delivery unknown error")
		}
		if got := tara.CodeOf(err); got != tara.CodeDeliveryUnknown {
			t.Errorf("CodeOf(Do) = %q, want %q", got, tara.CodeDeliveryUnknown)
		}
		if strings.Contains(err.Error(), marker) {
			t.Errorf("the delivery unknown error carries the callback's text")
		}
		if got, wantEndpoints := requested(c), []string{"send"}; !reflect.DeepEqual(got, wantEndpoints) {
			t.Errorf("dispatched endpoints = %v, want %v", got, wantEndpoints)
		}
	})

	t.Run("ordinary read keeps its transport error", func(t *testing.T) {
		c := NewToolClient(def, "send_message", true)
		c.FailTransport("read")
		resp, err := c.Do(context.Background(), tara.Request{Endpoint: "read"})
		if resp != nil {
			t.Fatalf("Do on a broken read returned a response, want none")
		}
		if !errors.Is(err, tara.ErrTransport) {
			t.Errorf("a broken read did not wrap tara.ErrTransport")
		}
		if got := tara.CodeOf(err); got != tara.CodeUpstream {
			t.Errorf("CodeOf(Do on a broken read) = %q, want %q", got, tara.CodeUpstream)
		}
		if err != nil && err.Error() == want {
			t.Errorf("a broken read answered delivery_unknown")
		}
	})

	t.Run("service operation keeps its transport error", func(t *testing.T) {
		c := NewFakeClient(def, false)
		c.FailTransport("refresh")
		resp, err := c.Do(context.Background(), tara.Request{Endpoint: "refresh"})
		if resp != nil {
			t.Fatalf("Do on a broken service operation returned a response, want none")
		}
		if !errors.Is(err, tara.ErrTransport) {
			t.Errorf("a broken service operation did not wrap tara.ErrTransport")
		}
		if got := tara.CodeOf(err); got != tara.CodeUpstream {
			t.Errorf("CodeOf(Do on a broken service operation) = %q, want %q", got, tara.CodeUpstream)
		}
	})

	t.Run("malformed gzip write receipt is delivery unknown", func(t *testing.T) {
		c := NewToolClient(def, "send_message", true)
		c.OnFunc("send", func(tara.Request) (*tara.Response, error) {
			return &tara.Response{
				Status: 200,
				Header: http.Header{"Content-Encoding": {"gzip"}},
				Body:   []byte("not gzip"),
			}, nil
		})
		resp, err := c.Do(context.Background(), tara.Request{Endpoint: "send"})
		if resp != nil {
			t.Fatalf("Do on an undecodable named write receipt returned a response, want none")
		}
		if err == nil || err.Error() != want {
			t.Fatalf("a malformed gzip write receipt did not give the fixed delivery unknown error")
		}
		if got := tara.CodeOf(err); got != tara.CodeDeliveryUnknown {
			t.Errorf("CodeOf(Do) = %q, want %q", got, tara.CodeDeliveryUnknown)
		}
		if got, wantEndpoints := requested(c), []string{"send"}; !reflect.DeepEqual(got, wantEndpoints) {
			t.Errorf("dispatched endpoints = %v, want %v", got, wantEndpoints)
		}
	})

	t.Run("oversized write receipt is delivery unknown", func(t *testing.T) {
		c := NewToolClient(def, "send_message", true)
		c.OnFunc("send", func(tara.Request) (*tara.Response, error) {
			return &tara.Response{
				Status: 200,
				Header: http.Header{"Content-Encoding": {"gzip"}},
				Body:   gzipTestReply(t, bytes.Repeat([]byte("e"), maxBody+1)),
			}, nil
		})
		resp, err := c.Do(context.Background(), tara.Request{Endpoint: "send"})
		if resp != nil {
			t.Fatalf("Do on an oversized named write receipt returned a response, want none")
		}
		if err == nil || err.Error() != want {
			t.Fatalf("an oversized write receipt did not give the fixed delivery unknown error")
		}
		if got := tara.CodeOf(err); got != tara.CodeDeliveryUnknown {
			t.Errorf("CodeOf(Do) = %q, want %q", got, tara.CodeDeliveryUnknown)
		}
		if got, wantEndpoints := requested(c), []string{"send"}; !reflect.DeepEqual(got, wantEndpoints) {
			t.Errorf("dispatched endpoints = %v, want %v", got, wantEndpoints)
		}
	})

	t.Run("malformed gzip read keeps its upstream error", func(t *testing.T) {
		c := NewToolClient(def, "send_message", true)
		c.OnFunc("read", func(tara.Request) (*tara.Response, error) {
			return &tara.Response{
				Status: 200,
				Header: http.Header{"Content-Encoding": {"gzip"}},
				Body:   []byte("not gzip"),
			}, nil
		})
		resp, err := c.Do(context.Background(), tara.Request{Endpoint: "read"})
		if resp != nil {
			t.Fatalf("Do on an undecodable read returned a response, want none")
		}
		if err == nil || err.Error() != "upstream_failure: unreadable response" {
			t.Fatalf("a malformed gzip read did not keep its upstream error")
		}
		if got := tara.CodeOf(err); got != tara.CodeUpstream {
			t.Errorf("CodeOf(Do on a malformed read) = %q, want %q", got, tara.CodeUpstream)
		}
	})

	t.Run("oversized write response headers are delivery unknown", func(t *testing.T) {
		c := NewToolClient(def, "send_message", true)
		c.OnFunc("send", func(tara.Request) (*tara.Response, error) {
			return &tara.Response{
				Status: 200,
				Header: http.Header{"X-Big": {strings.Repeat("a", 32<<10)}},
				Body:   []byte(`{"message_id":"M1"}`),
			}, nil
		})
		resp, err := c.Do(context.Background(), tara.Request{Endpoint: "send"})
		if resp != nil {
			t.Fatalf("Do on an oversized write header block returned a response, want none")
		}
		if err == nil || err.Error() != want {
			t.Fatalf("an oversized write response header block did not give the fixed delivery unknown error")
		}
		if got := tara.CodeOf(err); got != tara.CodeDeliveryUnknown {
			t.Errorf("CodeOf(Do) = %q, want %q", got, tara.CodeDeliveryUnknown)
		}
		if got, wantEndpoints := requested(c), []string{"send"}; !reflect.DeepEqual(got, wantEndpoints) {
			t.Errorf("dispatched endpoints = %v, want %v", got, wantEndpoints)
		}
	})

	t.Run("oversized read response headers keep their upstream error", func(t *testing.T) {
		c := NewToolClient(def, "send_message", true)
		c.OnFunc("read", func(tara.Request) (*tara.Response, error) {
			return &tara.Response{
				Status: 200,
				Header: http.Header{"X-Big": {strings.Repeat("a", 32<<10)}},
				Body:   []byte(`{"ok":true}`),
			}, nil
		})
		resp, err := c.Do(context.Background(), tara.Request{Endpoint: "read"})
		if resp != nil {
			t.Fatalf("Do on an oversized read header block returned a response, want none")
		}
		if err == nil || err.Error() != "upstream_failure: response headers too large" {
			t.Fatalf("an oversized read response header block did not keep its upstream error")
		}
		if got := tara.CodeOf(err); got != tara.CodeUpstream {
			t.Errorf("CodeOf(Do on an oversized read) = %q, want %q", got, tara.CodeUpstream)
		}
	})
}
