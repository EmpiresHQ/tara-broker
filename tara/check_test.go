package tara

import (
	"context"
	"net/url"
	"strings"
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
	bad.endpoints[0].Method = "POST"
	if err := ValidateService(bad, false); err == nil {
		t.Fatalf("ValidateService(declaration with a POST endpoint) = nil, want an error")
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
			name: "method is not GET or PUT",
			mutate: func(s *declService) {
				s.endpoints[0].Method = "POST"
			},
			wantInMsg: "GET or PUT",
		},
		{
			name: "method is lower case",
			mutate: func(s *declService) {
				s.endpoints[0].Method = "get"
			},
			wantInMsg: "GET or PUT",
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
			name: "a PUT endpoint is agent-readable",
			mutate: func(s *declService) {
				// Not state-changing as well: this case must break one rule only.
				s.endpoints[3].AgentReadable = true
				s.endpoints[3].StateChanging = false
			},
			wantInMsg: "PUT endpoint is not agent-readable",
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
