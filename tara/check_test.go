package tara

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// declService is a Service whose parts are fields, so that a test can build a
// valid declaration and break exactly one rule. It is called only by the
// declaration checks; its methods answer zero values.
type declService struct {
	name      string
	title     string
	origin    string
	endpoints []Endpoint
}

var _ Service = declService{}

func (s declService) Name() string          { return s.name }
func (s declService) Title() string         { return s.title }
func (s declService) Origin() string        { return s.origin }
func (s declService) Endpoints() []Endpoint { return s.endpoints }
func (s declService) LoginStart() string    { return s.origin + "/login" }
func (s declService) LoginHosts() []string  { return nil }
func (s declService) Liveness(context.Context, Client) (time.Time, error) {
	return time.Time{}, nil
}
func (s declService) Refresh(context.Context, Client) (time.Time, error) {
	return time.Time{}, nil
}
func (s declService) CompleteLogin(context.Context, Client) (Actor, time.Time, error) {
	return Actor{}, time.Time{}, nil
}

// goodDeclaration is a valid service: every rule of contracts section 5 is
// kept. Tests replace one part of it at a time.
func goodDeclaration() declService {
	return declService{
		name:   "health",
		title:  "Terviseportaal",
		origin: "https://minu.terviseportaal.ee",
		endpoints: []Endpoint{
			{Name: "session", Method: "GET", Path: "/api/auth/session"},
			{Name: "refresh", Method: "GET", Path: "/api/auth/refresh", StateChanging: true},
			{Name: "document", Method: "GET", Path: "/api/document/{id}", Query: []string{"q"}, AgentReadable: true},
			{Name: "represent", Method: "PUT", Path: "/api/auth/represent/{kind}", StateChanging: true},
		},
	}
}

// TestValidateServiceGoodDeclaration is kept apart from the table so that a
// check that rejects everything cannot pass the table by failing every case.
// It carries a rejection of its own for the other direction: a check that
// accepts everything must not pass it either.
func TestValidateServiceGoodDeclaration(t *testing.T) {
	if err := ValidateService(goodDeclaration(), false); err != nil {
		t.Fatalf("ValidateService(good declaration) returned an error, want nil")
	}

	bad := goodDeclaration()
	bad.endpoints[0].Method = "DELETE"
	if err := ValidateService(bad, false); err == nil {
		t.Fatalf("ValidateService(declaration with a DELETE endpoint) = nil, want an error")
	}
}

func TestValidateAcceptsPOST(t *testing.T) {
	def := goodDeclaration()
	def.endpoints = append(def.endpoints, Endpoint{
		Name:          "search",
		Method:        "POST",
		Path:          "/api/search",
		AgentReadable: true,
	})
	if err := ValidateService(def, false); err != nil {
		t.Fatalf("ValidateService() with an agent-readable POST endpoint returned an error, want nil")
	}
}

func TestValidateAcceptsAgentReadablePUT(t *testing.T) {
	def := goodDeclaration()
	def.endpoints = append(def.endpoints, Endpoint{
		Name:          "confirm",
		Method:        "PUT",
		Path:          "/api/confirm",
		AgentReadable: true,
	})
	if err := ValidateService(def, false); err != nil {
		t.Fatalf("ValidateService() with an agent-readable PUT endpoint returned an error, want nil")
	}
}

func TestValidateRejectsStateChangingAgentReadablePUT(t *testing.T) {
	def := goodDeclaration()
	def.endpoints = append(def.endpoints, Endpoint{
		Name:          "confirm",
		Method:        "PUT",
		Path:          "/api/confirm",
		AgentReadable: true,
		StateChanging: true,
	})
	err := ValidateService(def, false)
	if err == nil {
		t.Fatalf("ValidateService() with a state-changing, agent-readable PUT endpoint = nil, want an error")
	}
	if got := CodeOf(err); got != CodeBadRequest {
		t.Fatalf("CodeOf(ValidateService() error) = %q, want %q", got, CodeBadRequest)
	}
	want := "bad_request: endpoint \"confirm\": endpoint is both agent-readable and state-changing"
	if got := err.Error(); got != want {
		t.Errorf("ValidateService() error = %q, want %q", got, want)
	}
}

func TestValidateRejectsOtherMethods(t *testing.T) {
	valid := goodDeclaration()
	valid.endpoints[0].Method = "POST"
	if err := ValidateService(valid, false); err != nil {
		t.Fatalf("ValidateService() with a POST endpoint returned an error, want nil")
	}

	for _, method := range []string{"DELETE", "PATCH", "post", ""} {
		t.Run(method, func(t *testing.T) {
			def := goodDeclaration()
			def.endpoints[0].Method = method
			err := ValidateService(def, false)
			if err == nil {
				t.Fatalf("ValidateService() with method %q = nil, want an error", method)
			}
			if got := CodeOf(err); got != CodeBadRequest {
				t.Fatalf("CodeOf(ValidateService() error) = %q, want %q", got, CodeBadRequest)
			}
			want := "bad_request: endpoint \"session\": method must be GET, PUT or POST"
			if got := err.Error(); got != want {
				t.Errorf("ValidateService() error = %q, want %q", got, want)
			}
		})
	}
}

func TestValidateRejectsStateChangingAgentReadablePOST(t *testing.T) {
	def := goodDeclaration()
	def.endpoints = append(def.endpoints, Endpoint{
		Name:          "search",
		Method:        "POST",
		Path:          "/api/search",
		AgentReadable: true,
	})
	if err := ValidateService(def, false); err != nil {
		t.Fatalf("ValidateService() with an agent-readable, read-only POST endpoint returned an error, want nil")
	}

	def.endpoints[len(def.endpoints)-1].StateChanging = true
	err := ValidateService(def, false)
	if err == nil {
		t.Fatalf("ValidateService() with a state-changing, agent-readable POST endpoint = nil, want an error")
	}
	if got := CodeOf(err); got != CodeBadRequest {
		t.Fatalf("CodeOf(ValidateService() error) = %q, want %q", got, CodeBadRequest)
	}
	want := "bad_request: endpoint \"search\": endpoint is both agent-readable and state-changing"
	if got := err.Error(); got != want {
		t.Errorf("ValidateService() error = %q, want %q", got, want)
	}
}

func TestClientSendsPOSTBody(t *testing.T) {
	type receivedRequest struct {
		method      string
		contentType string
		personal    string
		body        string
	}
	got := make(chan receivedRequest, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- receivedRequest{
			method:      r.Method,
			contentType: r.Header.Get("Content-Type"),
			personal:    r.Header.Get("x-upp-personal-code"),
			body:        string(body),
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	def := declService{
		name:   "post-test",
		title:  "POST test",
		origin: srv.URL,
		endpoints: []Endpoint{
			{Name: "search", Method: "POST", Path: "/api/search", AgentReadable: true},
		},
	}
	if err := ValidateService(def, true); err != nil {
		t.Fatalf("ValidateService() with an agent-readable POST endpoint returned an error, want nil")
	}

	sess := newSession(1, DefaultUserAgent, nil, nil, nil, true)
	cl := &client{sess: sess, def: def, agent: true, closed: &atomic.Bool{}}
	payload := []byte(`{"filter":{"serviceCode":"AOF001"}}`)
	resp, err := cl.Do(context.Background(), Request{
		Endpoint: "search",
		Header: http.Header{
			"Content-Type":        {"application/json"},
			"Accept":              {"application/json"},
			"x-upp-personal-code": {"P"},
		},
		Body: payload,
	})
	if err != nil {
		t.Fatalf("Do() POST request returned an error: %v", err)
	}
	if resp.Status != http.StatusOK || string(resp.Body) != `{"ok":true}` {
		t.Fatalf("Do() POST response has status %d and body %q, want 200 and %q", resp.Status, resp.Body, `{"ok":true}`)
	}
	rec := <-got
	if rec.method != "POST" {
		t.Errorf("server received method %q, want POST", rec.method)
	}
	if rec.contentType != "application/json" {
		t.Errorf("server received Content-Type %q, want application/json", rec.contentType)
	}
	if rec.personal != "P" {
		t.Errorf("server received personal-code header %q, want %q", rec.personal, "P")
	}
	if rec.body != string(payload) {
		t.Errorf("server received body %q, want %q", rec.body, payload)
	}

	_, err = cl.Do(context.Background(), Request{Endpoint: "create"})
	if err == nil {
		t.Fatalf("Do() for an undeclared endpoint = no error, want %q", "bad_request: undeclared endpoint")
	}
	if got, want := err.Error(), "bad_request: undeclared endpoint"; got != want {
		t.Fatalf("Do() for an undeclared endpoint error = %q, want %q", got, want)
	}
	if CodeOf(err) != CodeBadRequest {
		t.Fatalf("CodeOf(undeclared endpoint error) = %q, want %q", CodeOf(err), CodeBadRequest)
	}
	select {
	case extra := <-got:
		t.Fatalf("server received %s %s for an undeclared endpoint, want none", extra.method, extra.body)
	default:
	}
}

func TestValidateService(t *testing.T) {
	cases := []struct {
		name string
		// mutate makes the declaration invalid in exactly one way.
		mutate    func(*declService)
		wantInMsg string
	}{
		{
			name:      "origin does not parse",
			mutate:    func(s *declService) { s.origin = "https://host\x7f" },
			wantInMsg: "origin does not parse",
		},
		{
			name:      "origin has a path",
			mutate:    func(s *declService) { s.origin = "https://minu.terviseportaal.ee/api" },
			wantInMsg: "has a path",
		},
		{
			name:      "origin has a trailing slash",
			mutate:    func(s *declService) { s.origin = "https://minu.terviseportaal.ee/" },
			wantInMsg: "has a path",
		},
		{
			name:      "origin has a query",
			mutate:    func(s *declService) { s.origin = "https://minu.terviseportaal.ee?x=1" },
			wantInMsg: "has a query",
		},
		{
			name:      "origin has a fragment",
			mutate:    func(s *declService) { s.origin = "https://minu.terviseportaal.ee#top" },
			wantInMsg: "has a fragment",
		},
		{
			name:      "origin ends in an empty fragment",
			mutate:    func(s *declService) { s.origin = "https://minu.terviseportaal.ee#" },
			wantInMsg: "has a fragment",
		},
		{
			name:      "origin is not https",
			mutate:    func(s *declService) { s.origin = "http://minu.terviseportaal.ee" },
			wantInMsg: "scheme",
		},
		{
			name:      "origin has no host",
			mutate:    func(s *declService) { s.origin = "https://" },
			wantInMsg: "host",
		},
		{
			name:      "origin has only a port",
			mutate:    func(s *declService) { s.origin = "https://:443" },
			wantInMsg: "has no host",
		},
		{
			name: "endpoint name is empty",
			mutate: func(s *declService) {
				s.endpoints[0].Name = ""
			},
			wantInMsg: "no name",
		},
		{
			name: "endpoint name is repeated",
			mutate: func(s *declService) {
				s.endpoints[1].Name = s.endpoints[0].Name
			},
			wantInMsg: "duplicate endpoint name",
		},
		{
			name: "method is not GET, PUT or POST",
			mutate: func(s *declService) {
				s.endpoints[0].Method = "DELETE"
			},
			wantInMsg: "GET, PUT or POST",
		},
		{
			name: "method is lower case",
			mutate: func(s *declService) {
				s.endpoints[0].Method = "get"
			},
			wantInMsg: "GET, PUT or POST",
		},
		{
			name: "path does not start with a slash",
			mutate: func(s *declService) {
				s.endpoints[0].Path = "api/auth/session"
			},
			wantInMsg: "start with /",
		},
		{
			name: "path argument is not a whole segment",
			mutate: func(s *declService) {
				s.endpoints[3].Path = "/api/auth/represent/{kind}.json"
			},
			wantInMsg: "whole segment",
		},
		{
			name: "path argument has no name",
			mutate: func(s *declService) {
				s.endpoints[3].Path = "/api/auth/represent/{}"
			},
			wantInMsg: "whole segment",
		},
		{
			name: "path argument is declared twice",
			mutate: func(s *declService) {
				s.endpoints[3].Path = "/api/auth/{kind}/{kind}"
			},
			wantInMsg: "duplicate path argument",
		},
		{
			name: "endpoint is both agent-readable and state-changing",
			mutate: func(s *declService) {
				s.endpoints[2].StateChanging = true
			},
			wantInMsg: "both agent-readable",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			def := goodDeclaration()
			c.mutate(&def)
			err := ValidateService(def, false)
			if err == nil {
				t.Fatalf("ValidateService() = nil, want an error about %q", c.wantInMsg)
			}
			if got := CodeOf(err); got != CodeBadRequest {
				t.Fatalf("CodeOf(ValidateService() error) = %q, want %q", got, CodeBadRequest)
			}
			if msg := err.Error(); !strings.Contains(msg, c.wantInMsg) {
				t.Errorf("ValidateService() returned an error that does not mention %q", c.wantInMsg)
			}
		})
	}
}

func TestValidateServiceAllowsInsecureHTTP(t *testing.T) {
	def := goodDeclaration()
	def.origin = "http://127.0.0.1:8080"
	if err := ValidateService(def, true); err != nil {
		t.Fatalf("ValidateService(http origin, allowInsecureHTTP) returned an error, want nil")
	}
	if err := ValidateService(def, false); err == nil {
		t.Fatalf("ValidateService(http origin, https only) = nil, want a scheme error")
	}
}

// requestEndpoints is the set the request-rule cases below run against.
func requestEndpoints() []Endpoint {
	return []Endpoint{
		{Name: "session", Method: "GET", Path: "/api/auth/session"},
		{Name: "document", Method: "GET", Path: "/api/document/{id}", Query: []string{"q"}, AgentReadable: true},
		{Name: "represent", Method: "PUT", Path: "/api/auth/represent/{kind}", StateChanging: true},
	}
}

func TestCheckRequest(t *testing.T) {
	cases := []struct {
		name      string
		agentMode bool
		req       Request
		// wantMsg is the exact message of contracts section 5, and "" for a
		// request the rules allow.
		wantMsg  string
		wantEP   string
		wantPath string
	}{
		{
			name:     "declared endpoint without arguments",
			req:      Request{Endpoint: "session"},
			wantEP:   "session",
			wantPath: "/api/auth/session",
		},
		{
			name:      "agent mode may read a readable endpoint",
			agentMode: true,
			req: Request{
				Endpoint: "document",
				PathArgs: map[string]string{"id": "42"},
				Query:    url.Values{"q": {"verdicts"}},
			},
			wantEP:   "document",
			wantPath: "/api/document/42",
		},
		{
			name:     "service mode may use a state-changing endpoint",
			req:      Request{Endpoint: "represent", PathArgs: map[string]string{"kind": "child"}},
			wantEP:   "represent",
			wantPath: "/api/auth/represent/child",
		},
		{
			name:    "undeclared endpoint",
			req:     Request{Endpoint: "prescriptions"},
			wantMsg: "undeclared endpoint",
		},
		{
			name:      "agent mode refuses a non-readable endpoint",
			agentMode: true,
			req:       Request{Endpoint: "session"},
			wantMsg:   "endpoint not available to tools",
		},
		{
			name:    "path argument is missing",
			req:     Request{Endpoint: "document"},
			wantMsg: "path arguments do not match",
		},
		{
			name:    "path argument is not declared",
			req:     Request{Endpoint: "document", PathArgs: map[string]string{"id": "42", "other": "x"}},
			wantMsg: "path arguments do not match",
		},
		{
			name:    "path argument is empty",
			req:     Request{Endpoint: "document", PathArgs: map[string]string{"id": ""}},
			wantMsg: "path arguments do not match",
		},
		{
			name:    "path argument is a dot",
			req:     Request{Endpoint: "document", PathArgs: map[string]string{"id": "."}},
			wantMsg: "path arguments do not match",
		},
		{
			name:    "path argument is a double dot",
			req:     Request{Endpoint: "document", PathArgs: map[string]string{"id": ".."}},
			wantMsg: "path arguments do not match",
		},
		{
			name:    "query parameter is not declared",
			req:     Request{Endpoint: "document", PathArgs: map[string]string{"id": "42"}, Query: url.Values{"q": {"x"}, "leak": {"y"}}},
			wantMsg: "query parameter not declared",
		},
		{
			name:    "query parameter is repeated",
			req:     Request{Endpoint: "document", PathArgs: map[string]string{"id": "42"}, Query: url.Values{"q": {"x", "y"}}},
			wantMsg: "query parameter repeated",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ep, path, err := CheckRequest(requestEndpoints(), c.agentMode, c.req)
			if c.wantMsg == "" {
				if err != nil {
					t.Fatalf("CheckRequest() error = %v, want none", err)
				}
				if ep.Name != c.wantEP {
					t.Errorf("CheckRequest() endpoint = %q, want %q", ep.Name, c.wantEP)
				}
				if path != c.wantPath {
					t.Errorf("CheckRequest() path = %q, want %q", path, c.wantPath)
				}
				return
			}
			if err == nil {
				t.Fatalf("CheckRequest() = path %q and no error, want %q", path, c.wantMsg)
			}
			if got := CodeOf(err); got != CodeBadRequest {
				t.Fatalf("CodeOf(CheckRequest() error) = %q, want %q", got, CodeBadRequest)
			}
			if got, want := err.Error(), "bad_request: "+c.wantMsg; got != want {
				t.Errorf("CheckRequest() error = %q, want %q", got, want)
			}
			if ep.Name != "" || ep.Method != "" || ep.Path != "" {
				t.Errorf("CheckRequest() returned endpoint %q for a refused request, want the zero value", ep.Name)
			}
			if path != "" {
				t.Errorf("CheckRequest() returned path %q for a refused request, want the empty string", path)
			}
		})
	}
}

// TestCheckRequestOrder pins the order of the rules: the first rule that a
// request breaks names the message, whatever else is wrong with it.
func TestCheckRequestOrder(t *testing.T) {
	cases := []struct {
		name      string
		agentMode bool
		req       Request
		wantMsg   string
	}{
		{
			name:      "undeclared before agent mode",
			agentMode: true,
			req:       Request{Endpoint: "prescriptions", PathArgs: map[string]string{"id": ".."}},
			wantMsg:   "undeclared endpoint",
		},
		{
			name:      "agent mode before path arguments",
			agentMode: true,
			req:       Request{Endpoint: "session", PathArgs: map[string]string{"id": ".."}},
			wantMsg:   "endpoint not available to tools",
		},
		{
			name:    "path arguments before query parameters",
			req:     Request{Endpoint: "document", PathArgs: map[string]string{"id": ".."}, Query: url.Values{"leak": {"1", "2"}}},
			wantMsg: "path arguments do not match",
		},
		{
			name:    "undeclared query before repeated query",
			req:     Request{Endpoint: "document", PathArgs: map[string]string{"id": "42"}, Query: url.Values{"leak": {"1", "2"}}},
			wantMsg: "query parameter not declared",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, _, err := CheckRequest(requestEndpoints(), c.agentMode, c.req)
			if err == nil {
				t.Fatalf("CheckRequest() = no error, want %q", c.wantMsg)
			}
			if got, want := err.Error(), "bad_request: "+c.wantMsg; got != want {
				t.Errorf("CheckRequest() error = %q, want %q", got, want)
			}
		})
	}
}

func TestPathEscaping(t *testing.T) {
	cases := []struct {
		arg  string
		want string
	}{
		{"a/b+c", "/api/document/a%2Fb+c"},
		{"a b", "/api/document/a%20b"},
		{"42", "/api/document/42"},
	}
	for _, c := range cases {
		t.Run(c.arg, func(t *testing.T) {
			_, path, err := CheckRequest(requestEndpoints(), false, Request{
				Endpoint: "document",
				PathArgs: map[string]string{"id": c.arg},
			})
			if err != nil {
				t.Fatalf("CheckRequest() error = %v, want none", err)
			}
			if path != c.want {
				t.Errorf("CheckRequest() path = %q, want %q", path, c.want)
			}
		})
	}
}

// TestHeaderSmugglingRejected checks the common request checker against header,
// body and traversal smuggling. Every case asserts the exact fixed error and
// that the endpoint and path are empty on refusal.
func TestHeaderSmugglingRejected(t *testing.T) {
	endpoints := append(requestEndpoints(),
		Endpoint{Name: "upload", Method: "POST", Path: "/api/upload", AgentReadable: true, MaxBody: 8},
		Endpoint{Name: "data_systems", Method: "GET", Path: "/andmejalgija/api/v1/data-systems", AgentReadable: true},
		Endpoint{Name: "usages", Method: "GET", Path: "/andmejalgija/api/v1/usages", AgentReadable: true},
	)
	big := strings.Repeat("a", 32<<10)
	cases := []struct {
		name    string
		req     Request
		wantMsg string // "" means accepted
	}{
		{
			name: "accepted headers",
			req: Request{
				Endpoint: "document",
				PathArgs: map[string]string{"id": "42"},
				Header: http.Header{
					"Accept":              {"application/json"},
					"Content-Type":        {"application/json"},
					"x-upp-personal-code": {"SYNTHETIC-CODE"},
				},
			},
		},
		{
			name:    "cookie header",
			req:     Request{Endpoint: "session", Header: http.Header{"Cookie": {"a=b"}}},
			wantMsg: "header not allowed",
		},
		{
			name:    "credential header",
			req:     Request{Endpoint: "session", Header: http.Header{"Authorization": {"Bearer synthetic"}}},
			wantMsg: "header not allowed",
		},
		{
			name:    "hop by hop header",
			req:     Request{Endpoint: "session", Header: http.Header{"Connection": {"close"}}},
			wantMsg: "header not allowed",
		},
		{
			name:    "user selected origin",
			req:     Request{Endpoint: "session", Header: http.Header{"Origin": {"https://evil.test"}}},
			wantMsg: "header not allowed",
		},
		{
			name: "mixed case duplicate",
			req: Request{Endpoint: "session", Header: http.Header{
				"Accept": {"application/json"},
				"accept": {"text/html"},
			}},
			wantMsg: "duplicate header",
		},
		{
			name:    "repeated values",
			req:     Request{Endpoint: "session", Header: http.Header{"Accept": {"application/json", "text/html"}}},
			wantMsg: "duplicate header",
		},
		{
			name:    "case alias",
			req:     Request{Endpoint: "session", Header: http.Header{"accept": {"application/json"}}},
			wantMsg: "header not allowed",
		},
		{
			name:    "control in value",
			req:     Request{Endpoint: "session", Header: http.Header{"Accept": {"a\r\nCookie: x=y"}}},
			wantMsg: "unsafe header value",
		},
		{
			name:    "request headers too large",
			req:     Request{Endpoint: "session", Header: http.Header{"Accept": {big}}},
			wantMsg: "request headers too large",
		},
		{
			name:    "undeclared header",
			req:     Request{Endpoint: "session", Header: http.Header{"Idempotency-Key": {"synthetic"}}},
			wantMsg: "header not allowed",
		},
		{
			name:    "arbitrary canonical header",
			req:     Request{Endpoint: "session", Header: http.Header{"X-Custom": {"v"}}},
			wantMsg: "header not allowed",
		},
		{
			name: "correlation header allowed on E12 endpoint",
			req:  Request{Endpoint: "data_systems", Header: http.Header{"X-Correlation-Id": {"00000000-0000-4000-8000-000000000000"}}},
		},
		{
			name: "correlation header allowed on second E12 endpoint",
			req:  Request{Endpoint: "usages", Header: http.Header{"X-Correlation-Id": {"00000000-0000-4000-8000-000000000000"}}},
		},
		{
			name:    "correlation header rejected elsewhere",
			req:     Request{Endpoint: "session", Header: http.Header{"X-Correlation-Id": {"00000000-0000-4000-8000-000000000000"}}},
			wantMsg: "header not allowed",
		},
		{
			name:    "raw parent traversal",
			req:     Request{Endpoint: "document", PathArgs: map[string]string{"id": "../child"}},
			wantMsg: "path arguments do not match",
		},
		{
			name:    "raw backslash traversal",
			req:     Request{Endpoint: "document", PathArgs: map[string]string{"id": `..\child`}},
			wantMsg: "path arguments do not match",
		},
		{
			name:    "encoded double dot traversal",
			req:     Request{Endpoint: "document", PathArgs: map[string]string{"id": "%2e%2e"}},
			wantMsg: "path arguments do not match",
		},
		{
			name:    "encoded slash traversal",
			req:     Request{Endpoint: "document", PathArgs: map[string]string{"id": "%2f"}},
			wantMsg: "path arguments do not match",
		},
		{
			name:    "default body limit exceeded",
			req:     Request{Endpoint: "document", PathArgs: map[string]string{"id": "42"}, Body: bytes.Repeat([]byte("x"), (64<<10)+1)},
			wantMsg: "request body too large",
		},
		{
			name:    "declared body limit exceeded",
			req:     Request{Endpoint: "upload", Body: bytes.Repeat([]byte("x"), 9)},
			wantMsg: "request body too large",
		},
		{
			name: "declared body limit accepted",
			req:  Request{Endpoint: "upload", Body: bytes.Repeat([]byte("x"), 8)},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ep, path, err := CheckRequest(endpoints, false, tc.req)
			if tc.wantMsg == "" {
				if err != nil {
					t.Fatalf("CheckRequest() error = %v, want none", err)
				}
				if ep.Name != tc.req.Endpoint {
					t.Errorf("CheckRequest() endpoint = %q, want %q", ep.Name, tc.req.Endpoint)
				}
				return
			}
			if err == nil {
				t.Fatalf("CheckRequest() = path %q and no error, want %q", path, tc.wantMsg)
			}
			if got := CodeOf(err); got != CodeBadRequest {
				t.Fatalf("CodeOf(CheckRequest() error) = %q, want %q", got, CodeBadRequest)
			}
			if got, want := err.Error(), "bad_request: "+tc.wantMsg; got != want {
				t.Errorf("CheckRequest() error = %q, want %q", got, want)
			}
			if ep.Name != "" || ep.Path != "" || path != "" {
				t.Errorf("CheckRequest() returned endpoint %q and path %q for a refused request, want zero values", ep.Name, path)
			}
		})
	}
}

// TestCheckRequestOriginDeclared checks that Origin is never taken from the
// caller; the client synthesizes it only for an endpoint that declares it.
func TestCheckRequestOriginDeclared(t *testing.T) {
	endpoints := []Endpoint{{Name: "switch", Method: "PUT", Path: "/api/switch", StateChanging: true, SendOrigin: true}}
	if _, _, err := CheckRequest(endpoints, false, Request{
		Endpoint: "switch",
		Header:   http.Header{"Origin": {"https://evil.test"}},
	}); err == nil || err.Error() != "bad_request: header not allowed" {
		t.Fatalf("CheckRequest() with caller Origin gave %v, want header not allowed", err)
	}
	if _, _, err := CheckRequest(endpoints, false, Request{Endpoint: "switch"}); err != nil {
		t.Fatalf("CheckRequest() for a declared-origin endpoint returned %v, want none", err)
	}
}

// TestCorrelationHeaderOnlyE12Endpoints checks that the E12 X-Correlation-Id
// exception requires the real Andmejalgija endpoint name, method and path,
// not only a service-local endpoint name.
func TestCorrelationHeaderOnlyE12Endpoints(t *testing.T) {
	header := http.Header{"X-Correlation-Id": {"00000000-0000-4000-8000-000000000000"}}
	cases := []struct {
		name    string
		ep      Endpoint
		wantMsg string
	}{
		{
			name: "data_systems",
			ep:   Endpoint{Name: "data_systems", Method: "GET", Path: "/andmejalgija/api/v1/data-systems", AgentReadable: true},
		},
		{
			name: "usages",
			ep:   Endpoint{Name: "usages", Method: "GET", Path: "/andmejalgija/api/v1/usages", Query: []string{"dataSystemCodes"}, AgentReadable: true},
		},
		{
			name:    "same name on another path",
			ep:      Endpoint{Name: "usages", Method: "GET", Path: "/api/data", AgentReadable: true},
			wantMsg: "header not allowed",
		},
		{
			name:    "same path with another method",
			ep:      Endpoint{Name: "usages", Method: "POST", Path: "/andmejalgija/api/v1/usages", AgentReadable: true},
			wantMsg: "header not allowed",
		},
		{
			name:    "another E12 name on an unrelated path",
			ep:      Endpoint{Name: "data_systems", Method: "GET", Path: "/api/data", AgentReadable: true},
			wantMsg: "header not allowed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := CheckRequest([]Endpoint{tc.ep}, false, Request{Endpoint: tc.ep.Name, Header: header})
			if tc.wantMsg == "" {
				if err != nil {
					t.Fatalf("CheckRequest() error = %v, want none", err)
				}
				return
			}
			if err == nil || err.Error() != "bad_request: "+tc.wantMsg {
				t.Fatalf("CheckRequest() error = %v, want %q", err, "bad_request: "+tc.wantMsg)
			}
		})
	}
}
