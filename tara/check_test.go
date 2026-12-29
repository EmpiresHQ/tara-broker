package tara

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	bad.endpoints[0].Method = "PATCH"
	if err := ValidateService(bad, false); err == nil {
		t.Fatalf("ValidateService(declaration with a PATCH endpoint) = nil, want an error")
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

	for _, method := range []string{"PATCH", "post", ""} {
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
			want := "bad_request: endpoint \"session\": method must be GET, PUT, POST or DELETE"
			if got := err.Error(); got != want {
				t.Errorf("ValidateService() error = %q, want %q", got, want)
			}
		})
	}

	t.Run("DELETE without a write tool", func(t *testing.T) {
		def := goodDeclaration()
		def.endpoints[0].Method = "DELETE"
		def.endpoints[0].StateChanging = true
		err := ValidateService(def, false)
		want := `bad_request: endpoint "session": DELETE endpoint requires a write tool`
		if err == nil || err.Error() != want {
			t.Fatalf("ValidateService() error = %v, want %q", err, want)
		}
	})

	t.Run("DELETE without state-changing", func(t *testing.T) {
		def := goodDeclaration()
		def.endpoints[0].Method = "DELETE"
		def.endpoints[0].AgentWriteTool = "writer"
		err := ValidateService(def, false)
		want := `bad_request: endpoint "session": agent write endpoint must be state-changing`
		if err == nil || err.Error() != want {
			t.Fatalf("ValidateService() error = %v, want %q", err, want)
		}
	})

	t.Run("valid bodyless DELETE", func(t *testing.T) {
		def := goodDeclaration()
		def.endpoints = append(def.endpoints, Endpoint{
			Name:           "remove",
			Method:         "DELETE",
			Path:           "/api/remove/{id}",
			StateChanging:  true,
			AgentWriteTool: "writer",
		})
		if err := ValidateService(def, false); err != nil {
			t.Fatalf("ValidateService() with a valid DELETE endpoint returned %v, want nil", err)
		}
	})

	t.Run("DELETE with a body validator", func(t *testing.T) {
		def := goodDeclaration()
		def.endpoints = append(def.endpoints, Endpoint{
			Name:           "remove",
			Method:         "DELETE",
			Path:           "/api/remove/{id}",
			StateChanging:  true,
			AgentWriteTool: "writer",
			ValidateBody:   func([]byte) error { return nil },
		})
		err := ValidateService(def, false)
		want := `bad_request: endpoint "remove": DELETE endpoint takes no body`
		if err == nil || err.Error() != want {
			t.Fatalf("ValidateService() error = %v, want %q", err, want)
		}
	})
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

func TestCheckAuthorizedDELETE(t *testing.T) {
	endpoints := []Endpoint{
		{Name: "remove", Method: "DELETE", Path: "/api/remove/{id}", StateChanging: true, AgentWriteTool: "remover"},
	}
	writer := Authority{Agent: true, ToolName: "remover", Write: true}

	ep, path, err := CheckAuthorized(endpoints, writer, Request{
		Endpoint: "remove",
		PathArgs: map[string]string{"id": "42"},
	})
	if err != nil {
		t.Fatalf("CheckAuthorized() refused an allowed DELETE: %v", err)
	}
	if ep.Name != "remove" || path != "/api/remove/42" {
		t.Fatalf("CheckAuthorized() returned endpoint %q and path %q, want remove and /api/remove/42", ep.Name, path)
	}

	_, _, err = CheckAuthorized(endpoints, writer, Request{
		Endpoint: "remove",
		PathArgs: map[string]string{"id": "42"},
		Body:     []byte(`{"body":true}`),
	})
	if err == nil || err.Error() != "bad_request: DELETE endpoint takes no body" {
		t.Fatalf("CheckAuthorized() with a DELETE body gave %v, want %q", err, "bad_request: DELETE endpoint takes no body")
	}

	for _, tc := range []struct {
		name string
		auth Authority
	}{
		{"without write permission", Authority{Agent: true, ToolName: "remover"}},
		{"another tool", Authority{Agent: true, ToolName: "other", Write: true}},
		{"service mode", Authority{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := CheckAuthorized(endpoints, tc.auth, Request{
				Endpoint: "remove",
				PathArgs: map[string]string{"id": "42"},
			})
			if err == nil || err.Error() != "bad_request: endpoint not available to tools" {
				t.Fatalf("CheckAuthorized() gave %v, want %q", err, "bad_request: endpoint not available to tools")
			}
		})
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
			name: "method is not GET, PUT, POST or DELETE",
			mutate: func(s *declService) {
				s.endpoints[0].Method = "PATCH"
			},
			wantInMsg: "GET, PUT, POST or DELETE",
		},
		{
			name: "method is lower case",
			mutate: func(s *declService) {
				s.endpoints[0].Method = "get"
			},
			wantInMsg: "GET, PUT, POST or DELETE",
		},
		{
			name: "DELETE endpoint without write authority",
			mutate: func(s *declService) {
				s.endpoints[0].Method = "DELETE"
			},
			wantInMsg: "DELETE endpoint requires a write tool",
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
		{
			name: "any 2xx body without a write tool",
			mutate: func(s *declService) {
				s.endpoints[0].AcceptAny2xx = true
			},
			wantInMsg: "any 2xx body requires a write tool",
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

func TestValidateAcceptsAny2xxOnWrite(t *testing.T) {
	def := goodDeclaration()
	def.endpoints = append(def.endpoints, Endpoint{
		Name: "save", Method: "POST", Path: "/api/save",
		StateChanging: true, AgentWriteTool: "writer", AcceptAny2xx: true,
	})
	if err := ValidateService(def, false); err != nil {
		t.Fatalf("ValidateService() with any 2xx body on a named write returned an error, want nil")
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

// Synthetic multiplexed-POST fixtures: FETCH, SAVE and SAVE_PARTIAL all share
// one path, as a portal with one general-request route does. Every value is
// invented for these tests and is not a real personal code.
const (
	sharedPostEndpointPath = "/rest/general-request"
	sharedPatientCode      = "SYNTHETIC-PATIENT"
	sharedFetchMaxBody     = 1024

	validFetchPayload       = `{"mode":"FETCH","resource":"patient","patient":{"code":"SYNTHETIC-PATIENT"},"relations":["masterMessage"],"filter":{"name":"Message.type","value":["NOTE"]}}`
	validSavePayload        = `{"mode":"SAVE","resource":"message","patient":{"code":"SYNTHETIC-PATIENT"},"items":[{"type":"message","text":"synthetic body"}]}`
	validSavePartialPayload = `{"mode":"SAVE_PARTIAL","resource":"message","patient":{"code":"SYNTHETIC-PATIENT"},"items":[{"type":"message","id":"SYN-1","status":"completed"}]}`

	fetchWithSaveMode     = `{"mode":"SAVE","resource":"patient","patient":{"code":"SYNTHETIC-PATIENT"},"relations":["masterMessage"],"filter":{"name":"Message.type","value":["NOTE"]}}`
	fetchWithPartialMode  = `{"mode":"SAVE_PARTIAL","resource":"patient","patient":{"code":"SYNTHETIC-PATIENT"},"relations":["masterMessage"],"filter":{"name":"Message.type","value":["NOTE"]}}`
	fetchWithNestedKey    = `{"mode":"FETCH","resource":"patient","patient":{"code":"SYNTHETIC-PATIENT","extra":true},"relations":["masterMessage"],"filter":{"name":"Message.type","value":["NOTE"]}}`
	fetchWithRelation     = `{"mode":"FETCH","resource":"patient","patient":{"code":"SYNTHETIC-PATIENT"},"relations":["clinicalNotes"],"filter":{"name":"Message.type","value":["NOTE"]}}`
	fetchWithDuplicateKey = `{"mode":"FETCH","mode":"FETCH","resource":"patient","patient":{"code":"SYNTHETIC-PATIENT"},"relations":["masterMessage"],"filter":{"name":"Message.type","value":["NOTE"]}}`
	fetchWithNestedDup    = `{"mode":"FETCH","resource":"patient","patient":{"code":"SYNTHETIC-PATIENT","code":"SYNTHETIC-PATIENT"},"relations":["masterMessage"],"filter":{"name":"Message.type","value":["NOTE"]}}`
	fetchWithResource     = `{"mode":"FETCH","resource":"message","patient":{"code":"SYNTHETIC-PATIENT"},"relations":["masterMessage"],"filter":{"name":"Message.type","value":["NOTE"]}}`
	fetchWithPatient      = `{"mode":"FETCH","resource":"patient","patient":{"code":"OTHER-PATIENT"},"relations":["masterMessage"],"filter":{"name":"Message.type","value":["NOTE"]}}`
	fetchWithNullValue    = `{"mode":"FETCH","resource":"patient","patient":{"code":"SYNTHETIC-PATIENT"},"relations":["masterMessage"],"filter":{"name":"Message.type","value":[null]}}`
	fetchWithNullRelation = `{"mode":"FETCH","resource":"patient","patient":{"code":"SYNTHETIC-PATIENT"},"relations":[null],"filter":{"name":"Message.type","value":["NOTE"]}}`
)

// sharedPostEndpoints declares three independent operations on one POST path.
func sharedPostEndpoints() []Endpoint {
	return []Endpoint{
		{
			Name: "fetch", Method: "POST", Path: sharedPostEndpointPath,
			AgentReadable: true, SendOrigin: true, MaxBody: sharedFetchMaxBody,
			ValidateBody: validateSharedFetchBody,
		},
		{
			Name: "save", Method: "POST", Path: sharedPostEndpointPath,
			StateChanging: true, SendOrigin: true, MaxBody: sharedFetchMaxBody,
			ValidateBody: validateSharedSaveBody,
		},
		{
			Name: "save_partial", Method: "POST", Path: sharedPostEndpointPath,
			StateChanging: true, SendOrigin: true, MaxBody: sharedFetchMaxBody,
			ValidateBody: validateSharedSavePartialBody,
		},
	}
}

// noDuplicateJSONMembers walks raw and rejects a repeated key in any object,
// at any nesting depth.
func noDuplicateJSONMembers(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := walkNoDuplicateJSON(dec); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("trailing data")
	}
	return nil
}

func walkNoDuplicateJSON(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]bool)
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := keyTok.(string)
			if !ok {
				return errors.New("bad member name")
			}
			if seen[key] {
				return errors.New("duplicate member")
			}
			seen[key] = true
			if err := walkNoDuplicateJSON(dec); err != nil {
				return err
			}
		}
		_, err = dec.Token()
		return err
	case '[':
		for dec.More() {
			if err := walkNoDuplicateJSON(dec); err != nil {
				return err
			}
		}
		_, err = dec.Token()
		return err
	default:
		return errors.New("unexpected delimiter")
	}
}

// closedJSONObject decodes one closed JSON object with exactly the allowed
// members, no nulls, no duplicates, exact key spelling and no extra data.
func closedJSONObject(raw []byte, allowed ...string) (map[string]json.RawMessage, error) {
	if err := noDuplicateJSONMembers(raw); err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("not an object")
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &members); err != nil || members == nil {
		return nil, errors.New("unreadable object")
	}
	allow := make(map[string]bool, len(allowed))
	for _, name := range allowed {
		allow[name] = true
	}
	for name, value := range members {
		if !allow[name] {
			return nil, errors.New("unknown member")
		}
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, errors.New("null member")
		}
	}
	for _, name := range allowed {
		if _, ok := members[name]; !ok {
			return nil, errors.New("missing member")
		}
	}
	return members, nil
}

func jsonBodyString(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false
	}
	var value string
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return "", false
	}
	return value, true
}

func jsonBodyStrings(raw json.RawMessage) ([]string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return nil, false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '[' {
		return nil, false
	}
	var values []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, false
		}
		value, ok := tok.(string)
		if !ok {
			return nil, false
		}
		values = append(values, value)
	}
	if _, err := dec.Token(); err != nil {
		return nil, false
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, false
	}
	return values, true
}

func validateSharedPatient(raw json.RawMessage) error {
	patient, err := closedJSONObject(raw, "code")
	if err != nil {
		return err
	}
	code, ok := jsonBodyString(patient["code"])
	if !ok || code != sharedPatientCode {
		return errors.New("patient does not match")
	}
	return nil
}

func validateSharedFetchBody(body []byte) error {
	if len(body) == 0 || len(body) > sharedFetchMaxBody {
		return errors.New("body size")
	}
	root, err := closedJSONObject(body, "mode", "resource", "patient", "relations", "filter")
	if err != nil {
		return err
	}
	if mode, ok := jsonBodyString(root["mode"]); !ok || mode != "FETCH" {
		return errors.New("wrong mode")
	}
	if resource, ok := jsonBodyString(root["resource"]); !ok || resource != "patient" {
		return errors.New("wrong resource")
	}
	if err := validateSharedPatient(root["patient"]); err != nil {
		return err
	}
	relations, ok := jsonBodyStrings(root["relations"])
	if !ok || len(relations) != 1 || relations[0] != "masterMessage" {
		return errors.New("wrong relations")
	}
	filter, err := closedJSONObject(root["filter"], "name", "value")
	if err != nil {
		return err
	}
	if name, ok := jsonBodyString(filter["name"]); !ok || name != "Message.type" {
		return errors.New("wrong filter")
	}
	values, ok := jsonBodyStrings(filter["value"])
	if !ok || len(values) == 0 {
		return errors.New("wrong filter values")
	}
	return nil
}

func validateSharedSaveBody(body []byte) error {
	if len(body) == 0 || len(body) > sharedFetchMaxBody {
		return errors.New("body size")
	}
	root, err := closedJSONObject(body, "mode", "resource", "patient", "items")
	if err != nil {
		return err
	}
	if mode, ok := jsonBodyString(root["mode"]); !ok || mode != "SAVE" {
		return errors.New("wrong mode")
	}
	if resource, ok := jsonBodyString(root["resource"]); !ok || resource != "message" {
		return errors.New("wrong resource")
	}
	if err := validateSharedPatient(root["patient"]); err != nil {
		return err
	}
	var items []json.RawMessage
	if err := json.Unmarshal(bytes.TrimSpace(root["items"]), &items); err != nil || len(items) != 1 {
		return errors.New("wrong items")
	}
	item, err := closedJSONObject(items[0], "type", "text")
	if err != nil {
		return err
	}
	if kind, ok := jsonBodyString(item["type"]); !ok || kind != "message" {
		return errors.New("wrong item type")
	}
	if text, ok := jsonBodyString(item["text"]); !ok || text == "" {
		return errors.New("missing text")
	}
	return nil
}

func validateSharedSavePartialBody(body []byte) error {
	if len(body) == 0 || len(body) > sharedFetchMaxBody {
		return errors.New("body size")
	}
	root, err := closedJSONObject(body, "mode", "resource", "patient", "items")
	if err != nil {
		return err
	}
	if mode, ok := jsonBodyString(root["mode"]); !ok || mode != "SAVE_PARTIAL" {
		return errors.New("wrong mode")
	}
	if resource, ok := jsonBodyString(root["resource"]); !ok || resource != "message" {
		return errors.New("wrong resource")
	}
	if err := validateSharedPatient(root["patient"]); err != nil {
		return err
	}
	var items []json.RawMessage
	if err := json.Unmarshal(bytes.TrimSpace(root["items"]), &items); err != nil || len(items) != 1 {
		return errors.New("wrong items")
	}
	item, err := closedJSONObject(items[0], "type", "id", "status")
	if err != nil {
		return err
	}
	if kind, ok := jsonBodyString(item["type"]); !ok || kind != "message" {
		return errors.New("wrong item type")
	}
	if id, ok := jsonBodyString(item["id"]); !ok || id == "" {
		return errors.New("missing id")
	}
	if status, ok := jsonBodyString(item["status"]); !ok || status != "completed" {
		return errors.New("wrong status")
	}
	return nil
}

// TestNoSAVEThroughRead checks that a read-only client cannot reach SAVE or
// SAVE_PARTIAL on a shared POST path, neither by naming the write endpoint nor
// by changing the FETCH payload.
func TestNoSAVEThroughRead(t *testing.T) {
	endpoints := sharedPostEndpoints()

	t.Run("multiplexed POST requires validators", func(t *testing.T) {
		def := declService{name: "synthetic", title: "Synthetic", origin: "https://portal.test", endpoints: sharedPostEndpoints()}
		if err := ValidateService(def, false); err != nil {
			t.Fatalf("ValidateService() of three validated operations = %v, want nil", err)
		}
		for i := range endpoints {
			missing := declService{name: "synthetic", title: "Synthetic", origin: "https://portal.test"}
			missing.endpoints = append([]Endpoint(nil), endpoints...)
			missing.endpoints[i].ValidateBody = nil
			err := ValidateService(missing, false)
			if err == nil {
				t.Fatalf("ValidateService() without a validator for %q = nil, want an error", endpoints[i].Name)
			}
			if got := CodeOf(err); got != CodeBadRequest {
				t.Fatalf("CodeOf(ValidateService() error for %q) = %q, want %q", endpoints[i].Name, got, CodeBadRequest)
			}
			want := `bad_request: endpoint "` + endpoints[i].Name + `": multiplexed POST requires a body validator`
			if got := err.Error(); got != want {
				t.Fatalf("ValidateService() error for %q = %q, want %q", endpoints[i].Name, got, want)
			}
		}
	})

	t.Run("overlapping POST routes require validators", func(t *testing.T) {
		cases := []struct {
			name      string
			endpoints []Endpoint
			wantErr   string
		}{
			{
				name: "renamed placeholders",
				endpoints: []Endpoint{
					{Name: "fetch", Method: "POST", Path: "/api/{id}", AgentReadable: true, ValidateBody: validateSharedFetchBody},
					{Name: "save", Method: "POST", Path: "/api/{patient}", StateChanging: true},
				},
				wantErr: `bad_request: endpoint "save": multiplexed POST requires a body validator`,
			},
			{
				name: "literal and template overlap",
				endpoints: []Endpoint{
					{Name: "fetch", Method: "POST", Path: "/api/{id}", AgentReadable: true, ValidateBody: validateSharedFetchBody},
					{Name: "save", Method: "POST", Path: "/api/42", StateChanging: true},
				},
				wantErr: `bad_request: endpoint "save": multiplexed POST requires a body validator`,
			},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				def := declService{name: "synthetic", title: "Synthetic", origin: "https://portal.test", endpoints: c.endpoints}
				err := ValidateService(def, false)
				if err == nil || err.Error() != c.wantErr {
					t.Fatalf("ValidateService() error = %v, want %q", err, c.wantErr)
				}
			})
		}
		both := declService{name: "synthetic", title: "Synthetic", origin: "https://portal.test", endpoints: []Endpoint{
			{Name: "fetch", Method: "POST", Path: "/api/{id}", AgentReadable: true, ValidateBody: validateSharedFetchBody},
			{Name: "save", Method: "POST", Path: "/api/{patient}", StateChanging: true, ValidateBody: validateSharedSaveBody},
		}}
		if err := ValidateService(both, false); err != nil {
			t.Fatalf("ValidateService() of two independently validated overlapping routes = %v, want nil", err)
		}
	})

	t.Run("independent closures register and dispatch", func(t *testing.T) {
		modeValidator := func(want string) func([]byte) error {
			return func(body []byte) error {
				var parsed struct {
					Mode string `json:"mode"`
				}
				if err := json.Unmarshal(body, &parsed); err != nil {
					return err
				}
				if parsed.Mode != want {
					return errors.New("wrong mode")
				}
				return nil
			}
		}
		closures := []Endpoint{
			{Name: "fetch", Method: "POST", Path: sharedPostEndpointPath, AgentReadable: true, ValidateBody: modeValidator("FETCH")},
			{Name: "save", Method: "POST", Path: sharedPostEndpointPath, StateChanging: true, ValidateBody: modeValidator("SAVE")},
			{Name: "save_partial", Method: "POST", Path: sharedPostEndpointPath, StateChanging: true, ValidateBody: modeValidator("SAVE_PARTIAL")},
		}
		def := declService{name: "synthetic", title: "Synthetic", origin: "https://portal.test", endpoints: closures}
		if err := ValidateService(def, false); err != nil {
			t.Fatalf("ValidateService() of closures from one factory = %v, want nil", err)
		}
		if _, _, err := CheckRequest(closures, true, Request{Endpoint: "fetch", Body: []byte(validFetchPayload)}); err != nil {
			t.Fatalf("CheckRequest(fetch) = %v, want nil", err)
		}
		if _, _, err := CheckRequest(closures, false, Request{Endpoint: "save", Body: []byte(validSavePayload)}); err != nil {
			t.Fatalf("CheckRequest(save) = %v, want nil", err)
		}
		if _, _, err := CheckRequest(closures, false, Request{Endpoint: "save_partial", Body: []byte(validSavePartialPayload)}); err != nil {
			t.Fatalf("CheckRequest(save_partial) = %v, want nil", err)
		}
		_, _, err := CheckRequest(closures, true, Request{Endpoint: "fetch", Body: []byte(validSavePayload)})
		want := "bad_request: invalid request body"
		if err == nil || err.Error() != want {
			t.Fatalf("CheckRequest(save payload through fetch) error = %v, want %q", err, want)
		}
	})

	t.Run("shared validator registers but ambiguous payload blocked", func(t *testing.T) {
		shared := []Endpoint{
			{Name: "fetch", Method: "POST", Path: sharedPostEndpointPath, AgentReadable: true, ValidateBody: validateSharedSaveBody},
			{Name: "save", Method: "POST", Path: sharedPostEndpointPath, StateChanging: true, ValidateBody: validateSharedSaveBody},
		}
		def := declService{name: "synthetic", title: "Synthetic", origin: "https://portal.test", endpoints: shared}
		if err := ValidateService(def, false); err != nil {
			t.Fatalf("ValidateService() = %v, want nil without function-pointer comparison", err)
		}
		_, _, err := CheckRequest(shared, true, Request{Endpoint: "fetch", Body: []byte(validSavePayload)})
		wantReq := "bad_request: ambiguous request body"
		if err == nil || err.Error() != wantReq {
			t.Fatalf("CheckRequest() error = %v, want %q", err, wantReq)
		}
	})

	t.Run("unvalidated overlapping POST refused before dispatch", func(t *testing.T) {
		unvalidated := []Endpoint{
			{Name: "fetch", Method: "POST", Path: sharedPostEndpointPath, AgentReadable: true},
			{Name: "save", Method: "POST", Path: sharedPostEndpointPath, StateChanging: true, ValidateBody: validateSharedSaveBody},
		}
		_, _, err := CheckRequest(unvalidated, true, Request{Endpoint: "fetch", Body: []byte(validSavePayload)})
		want := "bad_request: multiplexed POST requires a body validator"
		if err == nil || err.Error() != want {
			t.Fatalf("CheckRequest() error = %v, want %q", err, want)
		}
	})

	t.Run("valid bodies reach their own operations", func(t *testing.T) {
		cases := []struct {
			name      string
			agentMode bool
			req       Request
		}{
			{"fetch", true, Request{Endpoint: "fetch", Body: []byte(validFetchPayload)}},
			{"save", false, Request{Endpoint: "save", Body: []byte(validSavePayload)}},
			{"save_partial", false, Request{Endpoint: "save_partial", Body: []byte(validSavePartialPayload)}},
		}
		for _, c := range cases {
			ep, path, err := CheckRequest(endpoints, c.agentMode, c.req)
			if err != nil {
				t.Fatalf("CheckRequest(%s) = %v, want nil", c.name, err)
			}
			if ep.Name != c.req.Endpoint || path != sharedPostEndpointPath {
				t.Fatalf("CheckRequest(%s) returned endpoint %q and path %q, want %q and %q",
					c.name, ep.Name, path, c.req.Endpoint, sharedPostEndpointPath)
			}
		}
	})

	t.Run("read client cannot name a write operation", func(t *testing.T) {
		for _, name := range []string{"save", "save_partial"} {
			_, _, err := CheckRequest(endpoints, true, Request{Endpoint: name, Body: []byte(validSavePayload)})
			if err == nil || err.Error() != "bad_request: endpoint not available to tools" {
				t.Fatalf("CheckRequest(%s) in agent mode error = %v, want %q", name, err, "bad_request: endpoint not available to tools")
			}
		}
	})

	t.Run("mutated fetch bodies rejected", func(t *testing.T) {
		oversized := append([]byte(validFetchPayload), bytes.Repeat([]byte(" "), sharedFetchMaxBody)...)
		cases := []struct {
			name    string
			body    []byte
			wantMsg string
		}{
			{"mode changed to SAVE", []byte(fetchWithSaveMode), "invalid request body"},
			{"mode changed to SAVE_PARTIAL", []byte(fetchWithPartialMode), "invalid request body"},
			{"nested key", []byte(fetchWithNestedKey), "invalid request body"},
			{"relation", []byte(fetchWithRelation), "invalid request body"},
			{"duplicate key", []byte(fetchWithDuplicateKey), "invalid request body"},
			{"duplicate nested key", []byte(fetchWithNestedDup), "invalid request body"},
			{"wrong resource", []byte(fetchWithResource), "invalid request body"},
			{"wrong patient", []byte(fetchWithPatient), "invalid request body"},
			{"null filter value", []byte(fetchWithNullValue), "invalid request body"},
			{"null relation", []byte(fetchWithNullRelation), "invalid request body"},
			{"oversized body", oversized, "request body too large"},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				ep, path, err := CheckRequest(endpoints, true, Request{Endpoint: "fetch", Body: c.body})
				if err == nil {
					t.Fatalf("CheckRequest() = nil, want %q", "bad_request: "+c.wantMsg)
				}
				if got, want := err.Error(), "bad_request: "+c.wantMsg; got != want {
					t.Fatalf("CheckRequest() error = %q, want %q", got, want)
				}
				if got := CodeOf(err); got != CodeBadRequest {
					t.Fatalf("CodeOf(CheckRequest() error) = %q, want %q", got, CodeBadRequest)
				}
				if ep.Name != "" || path != "" {
					t.Fatalf("CheckRequest() returned endpoint %q and path %q for a refused body, want empty", ep.Name, path)
				}
			})
		}
	})

	t.Run("write validators are independent", func(t *testing.T) {
		cases := []struct {
			name string
			req  Request
		}{
			{"fetch payload through save", Request{Endpoint: "save", Body: []byte(validFetchPayload)}},
			{"save payload through save_partial", Request{Endpoint: "save_partial", Body: []byte(validSavePayload)}},
			{"save payload through fetch", Request{Endpoint: "fetch", Body: []byte(validSavePayload)}},
		}
		for _, c := range cases {
			_, _, err := CheckRequest(endpoints, false, c.req)
			if err == nil || err.Error() != "bad_request: invalid request body" {
				t.Fatalf("CheckRequest(%s) error = %v, want %q", c.name, err, "bad_request: invalid request body")
			}
		}
	})

	t.Run("validator error is fixed and safe", func(t *testing.T) {
		const marker = "SYNTHETIC-VALIDATOR-DETAIL"
		leaking := []Endpoint{{
			Name: "leak", Method: "POST", Path: "/api/leak", AgentReadable: true,
			ValidateBody: func([]byte) error { return errors.New(marker) },
		}}
		_, _, err := CheckRequest(leaking, true, Request{Endpoint: "leak", Body: []byte(`{}`)})
		if err == nil || err.Error() != "bad_request: invalid request body" {
			t.Fatalf("CheckRequest() error = %v, want %q", err, "bad_request: invalid request body")
		}
		if strings.Contains(err.Error(), marker) {
			t.Fatalf("CheckRequest() error leaked the validator's own text")
		}
	})

	t.Run("real client refuses before dispatch", func(t *testing.T) {
		hits := 0
		tr := roundTripFunc(func(*http.Request) (*http.Response, error) {
			hits++
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(bytes.NewReader([]byte(`{}`))),
			}, nil
		})
		def := declService{name: "synthetic", title: "Synthetic", origin: "https://portal.test", endpoints: sharedPostEndpoints()}
		sess := newSession(9, DefaultUserAgent, nil, tr, func() time.Time { return time.Unix(1700000000, 0).UTC() }, false)
		cl := &client{sess: sess, def: def, agent: true, closed: &atomic.Bool{}}
		resp, err := cl.Do(context.Background(), Request{Endpoint: "fetch", Body: []byte(fetchWithSaveMode)})
		if resp != nil {
			t.Fatalf("Do() returned a response for a mutated read body, want none")
		}
		if err == nil || err.Error() != "bad_request: invalid request body" {
			t.Fatalf("Do() error = %v, want %q", err, "bad_request: invalid request body")
		}
		if hits != 0 {
			t.Fatalf("a refused body was dispatched %d time(s), want none", hits)
		}
	})
}

// TestSearchPostRemainsRead keeps the legitimate health search POST readable:
// a single agent-readable POST on its own path needs no validator, while a
// second POST on that same path must declare one.
func TestSearchPostRemainsRead(t *testing.T) {
	search := Endpoint{
		Name: "digital-registry-slots", Method: "POST",
		Path: "/api/digital-registry/slots/search", AgentReadable: true, SendOrigin: true,
	}
	def := declService{
		name: "health", title: "Terviseportaal", origin: "https://minu.terviseportaal.ee",
		endpoints: []Endpoint{search},
	}
	if err := ValidateService(def, false); err != nil {
		t.Fatalf("ValidateService() for a single search POST = %v, want nil", err)
	}
	body := []byte(`{"serviceCode":"AOF001","pagination":{"limit":10,"offset":0}}`)
	ep, path, err := CheckRequest(def.endpoints, true, Request{Endpoint: search.Name, Body: body})
	if err != nil {
		t.Fatalf("CheckRequest() for the search POST = %v, want nil", err)
	}
	if ep.Name != search.Name || path != search.Path {
		t.Fatalf("CheckRequest() returned endpoint %q and path %q, want %q and %q",
			ep.Name, path, search.Name, search.Path)
	}

	withSibling := declService{
		name: "health", title: "Terviseportaal", origin: "https://minu.terviseportaal.ee",
		endpoints: []Endpoint{
			search,
			{Name: "book-slot", Method: "POST", Path: search.Path, StateChanging: true},
		},
	}
	if err := ValidateService(withSibling, false); err == nil {
		t.Fatalf("ValidateService() for a multiplexed search POST without a validator = nil, want an error")
	} else if got, want := err.Error(), `bad_request: endpoint "digital-registry-slots": multiplexed POST requires a body validator`; got != want {
		t.Fatalf("ValidateService() error = %q, want %q", got, want)
	}
}

// TestReadCannotWrite checks the authority rules of contracts section 5:
// an unrestricted read cannot use a write endpoint, a named write only reaches
// its own AgentWriteTool endpoint plus declared context reads, OnlyTool narrows
// a read to one tool, and service mode excludes every tool write.
func TestReadCannotWrite(t *testing.T) {
	endpoints := []Endpoint{
		{Name: "read", Method: "GET", Path: "/api/read", AgentReadable: true},
		{Name: "context", Method: "GET", Path: "/api/context", AgentReadable: true, OnlyTool: "writer"},
		{Name: "restricted", Method: "GET", Path: "/api/restricted", AgentReadable: true, OnlyTool: "reader"},
		{Name: "save", Method: "PUT", Path: "/api/save", StateChanging: true, AgentWriteTool: "writer"},
		{Name: "other-save", Method: "PUT", Path: "/api/other", StateChanging: true, AgentWriteTool: "other"},
		{Name: "refresh", Method: "GET", Path: "/sso/refresh", StateChanging: true},
		{Name: "switch", Method: "PUT", Path: "/api/auth/current-user", StateChanging: true},
	}
	pathOf := map[string]string{}
	for _, ep := range endpoints {
		pathOf[ep.Name] = ep.Path
	}
	reader := Authority{Agent: true, ToolName: "reader"}
	writerNoWrite := Authority{Agent: true, ToolName: "writer"}
	writer := Authority{Agent: true, ToolName: "writer", Write: true}
	service := Authority{}

	cases := []struct {
		name     string
		auth     Authority
		endpoint string
		allowed  bool
	}{
		{"unrestricted read reads", reader, "read", true},
		{"unrestricted read reads its OnlyTool read", reader, "restricted", true},
		{"unrestricted read blocked on another tool's read", reader, "context", false},
		{"unrestricted read blocked on its name without write", writerNoWrite, "save", false},
		{"unrestricted read blocked on save", reader, "save", false},
		{"unrestricted read blocked on another save", reader, "other-save", false},
		{"unrestricted read blocked on refresh", reader, "refresh", false},
		{"unrestricted read blocked on switch", reader, "switch", false},
		{"named write may call its own endpoint", writer, "save", true},
		{"named write may read context", writer, "read", true},
		{"named write may read its OnlyTool context", writer, "context", true},
		{"named write denied another tool's read", writer, "restricted", false},
		{"named write denied another write", writer, "other-save", false},
		{"named write denied refresh", writer, "refresh", false},
		{"named write denied switch", writer, "switch", false},
		{"service mode reads", service, "read", true},
		{"service mode refreshes", service, "refresh", true},
		{"service mode switches", service, "switch", true},
		{"service mode excluded from save", service, "save", false},
		{"service mode excluded from another save", service, "other-save", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ep, path, err := CheckAuthorized(endpoints, tc.auth, Request{Endpoint: tc.endpoint})
			if !tc.allowed {
				if err == nil {
					t.Fatalf("CheckAuthorized allowed endpoint %q, want a refusal", tc.endpoint)
				}
				if code := CodeOf(err); code != CodeBadRequest {
					t.Fatalf("CodeOf(refusal) = %q, want %q", code, CodeBadRequest)
				}
				if got, want := err.Error(), "bad_request: endpoint not available to tools"; got != want {
					t.Fatalf("refusal = %q, want %q", got, want)
				}
				if ep.Name != "" || ep.Method != "" || ep.Path != "" || path != "" {
					t.Fatalf("a refused request returned endpoint %q, method %q, path %q and request path %q, want zero values",
						ep.Name, ep.Method, ep.Path, path)
				}
				return
			}
			if err != nil {
				t.Fatalf("CheckAuthorized refused endpoint %q: %v", tc.endpoint, err)
			}
			if ep.Name != tc.endpoint {
				t.Fatalf("CheckAuthorized returned endpoint %q, want %q", ep.Name, tc.endpoint)
			}
			if want := pathOf[tc.endpoint]; path != want {
				t.Fatalf("CheckAuthorized returned path %q, want %q", path, want)
			}
		})
	}

	t.Run("declarations", func(t *testing.T) {
		valid := declService{
			name: "auth", title: "Auth test", origin: "https://auth.example",
			endpoints: []Endpoint{
				{Name: "read", Method: "GET", Path: "/api/read", AgentReadable: true},
				{Name: "save", Method: "PUT", Path: "/api/save", StateChanging: true, AgentWriteTool: "writer"},
				{Name: "context", Method: "GET", Path: "/api/context", AgentReadable: true, OnlyTool: "writer"},
			},
		}
		if err := ValidateService(valid, false); err != nil {
			t.Fatalf("ValidateService(valid authority declarations) = %v, want nil", err)
		}
		badCases := []struct {
			name string
			ep   Endpoint
			want string
		}{
			{
				name: "write tool cannot be agent-readable",
				ep:   Endpoint{Name: "save", Method: "PUT", Path: "/api/save", StateChanging: true, AgentReadable: true, AgentWriteTool: "writer"},
				want: `bad_request: endpoint "save": agent write endpoint cannot be agent-readable`,
			},
			{
				name: "write tool must be state-changing",
				ep:   Endpoint{Name: "save", Method: "PUT", Path: "/api/save", AgentWriteTool: "writer"},
				want: `bad_request: endpoint "save": agent write endpoint must be state-changing`,
			},
			{
				name: "only-tool needs an agent-readable endpoint",
				ep:   Endpoint{Name: "context", Method: "GET", Path: "/api/context", OnlyTool: "writer"},
				want: `bad_request: endpoint "context": only-tool restriction requires an agent-readable endpoint`,
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				def := declService{name: "auth", title: "Auth test", origin: "https://auth.example", endpoints: []Endpoint{tc.ep}}
				err := ValidateService(def, false)
				if err == nil {
					t.Fatalf("ValidateService(%s) = nil, want an error", tc.name)
				}
				if got := err.Error(); got != tc.want {
					t.Fatalf("ValidateService(%s) = %q, want %q", tc.name, got, tc.want)
				}
			})
		}
	})
}

// TestRequestedWithOnlyNavigationEndpoint allows X-Requested-With with the
// one fixed value only on the declared Maanteeamet navigation POST.
func TestRequestedWithOnlyNavigationEndpoint(t *testing.T) {
	nav := Request{Endpoint: "navigate", Header: http.Header{"X-Requested-With": {"XMLHttpRequest"}}}
	endpoints := []Endpoint{
		{Name: "main", Method: "GET", Path: "/pages/main.jsf", AgentReadable: true},
		{Name: "navigate", Method: "POST", Path: "/pages/main.jsf", AgentReadable: true},
	}
	if _, _, err := CheckRequest(endpoints, true, nav); err != nil {
		t.Fatalf("navigation endpoint refused the fixed XMLHttpRequest header: %v", err)
	}

	cases := []struct {
		name      string
		endpoints []Endpoint
		req       Request
	}{
		{"other value", endpoints, Request{Endpoint: "navigate", Header: http.Header{"X-Requested-With": {"javascript"}}}},
		{"lowercase value", endpoints, Request{Endpoint: "navigate", Header: http.Header{"X-Requested-With": {"xmlhttprequest"}}}},
		{"other endpoint", endpoints, Request{Endpoint: "main", Header: http.Header{"X-Requested-With": {"XMLHttpRequest"}}}},
		{"other path", []Endpoint{{Name: "navigate", Method: "POST", Path: "/pages/other.jsf", AgentReadable: true}},
			Request{Endpoint: "navigate", Header: http.Header{"X-Requested-With": {"XMLHttpRequest"}}}},
		{"other method", []Endpoint{{Name: "navigate", Method: "GET", Path: "/pages/main.jsf", AgentReadable: true}},
			Request{Endpoint: "navigate", Header: http.Header{"X-Requested-With": {"XMLHttpRequest"}}}},
		{"same path other name", []Endpoint{{Name: "other", Method: "POST", Path: "/pages/main.jsf", AgentReadable: true}},
			Request{Endpoint: "other", Header: http.Header{"X-Requested-With": {"XMLHttpRequest"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := CheckRequest(tc.endpoints, true, tc.req)
			if err == nil || err.Error() != "bad_request: header not allowed" {
				t.Fatalf("CheckRequest() error = %v, want header not allowed", err)
			}
		})
	}
}
