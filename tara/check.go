package tara

import (
	"net/url"
	"strconv"
	"strings"
)

// ValidateService checks a service's declarations against the rules of
// docs/plan/contracts.md section 5. allowInsecureHTTP is for tests: it lets a
// service declare an http origin.
func ValidateService(def Service, allowInsecureHTTP bool) error {
	if def == nil {
		return Errf(CodeBadRequest, "service is nil")
	}
	if err := validateOrigin(def.Origin(), allowInsecureHTTP); err != nil {
		return err
	}
	names := make(map[string]bool, len(def.Endpoints()))
	for _, ep := range def.Endpoints() {
		if ep.Name == "" {
			return Errf(CodeBadRequest, "endpoint has no name")
		}
		if names[ep.Name] {
			return Errf(CodeBadRequest, "duplicate endpoint name %q", ep.Name)
		}
		names[ep.Name] = true
		if ep.Method != "GET" && ep.Method != "PUT" && ep.Method != "POST" {
			return Errf(CodeBadRequest, "endpoint %q: method must be GET, PUT or POST", ep.Name)
		}
		if !strings.HasPrefix(ep.Path, "/") {
			return Errf(CodeBadRequest, "endpoint %q: path must start with /", ep.Name)
		}
		if problem := pathArgProblem(ep.Path); problem != "" {
			return Errf(CodeBadRequest, "endpoint %q: %s", ep.Name, problem)
		}
		if ep.AgentReadable && ep.StateChanging {
			return Errf(CodeBadRequest, "endpoint %q: endpoint is both agent-readable and state-changing", ep.Name)
		}
		if ep.AgentReadable && ep.Method == "PUT" {
			return Errf(CodeBadRequest, "endpoint %q: a PUT endpoint is not agent-readable", ep.Name)
		}
	}
	return nil
}

// validateOrigin checks the origin of a service: a scheme with a host and
// nothing else.
func validateOrigin(origin string, allowInsecureHTTP bool) error {
	u, err := url.Parse(origin)
	if err != nil {
		return Errf(CodeBadRequest, "origin does not parse")
	}
	// A host is a name or an address, not just a port: url.Parse turns
	// "https://:443" into Host ":443" with an empty Hostname.
	if u.Hostname() == "" {
		return Errf(CodeBadRequest, "origin has no host")
	}
	if u.Scheme != "https" && !(allowInsecureHTTP && u.Scheme == "http") {
		return Errf(CodeBadRequest, "origin scheme must be https")
	}
	// The path must be absent, not just empty of a name: "https://host/" is a
	// URL with a path, and the origin is the host on its own.
	if u.Path != "" {
		return Errf(CodeBadRequest, "origin has a path")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return Errf(CodeBadRequest, "origin has a query")
	}
	// url.Parse drops an empty fragment, so a lone "#" is only visible in the
	// string the service returned.
	if u.Fragment != "" || u.RawFragment != "" || strings.Contains(origin, "#") {
		return Errf(CodeBadRequest, "origin has a fragment")
	}
	return nil
}

// pathArgProblem reports the first declaration problem of a path, in our own
// words, or "" when the path is well formed.
func pathArgProblem(path string) string {
	seen := make(map[string]bool)
	for _, seg := range strings.Split(path, "/") {
		if !strings.ContainsAny(seg, "{}") {
			continue
		}
		name, ok := wholePathArg(seg)
		if !ok {
			return "path argument is not a whole segment"
		}
		if seen[name] {
			return "duplicate path argument " + strconv.Quote(name)
		}
		seen[name] = true
	}
	return ""
}

// wholePathArg reports whether seg is exactly "{name}" with a non-empty name,
// and returns that name.
func wholePathArg(seg string) (name string, ok bool) {
	if len(seg) < 3 || seg[0] != '{' || seg[len(seg)-1] != '}' {
		return "", false
	}
	name = seg[1 : len(seg)-1]
	if strings.ContainsAny(name, "{}") {
		return "", false
	}
	return name, true
}

// pathArgNames returns the argument names of a validated path, in order.
func pathArgNames(path string) []string {
	var names []string
	for _, seg := range strings.Split(path, "/") {
		if name, ok := wholePathArg(seg); ok {
			names = append(names, name)
		}
	}
	return names
}

// CheckRequest applies the request rules of docs/plan/contracts.md section 5,
// in order, and returns the endpoint and the path with its arguments filled in
// and escaped. agentMode is true for a client handed to a tool handler. A
// violation is a CodeBadRequest error and means nothing is sent.
func CheckRequest(endpoints []Endpoint, agentMode bool, req Request) (ep Endpoint, path string, err error) {
	found := false
	for _, candidate := range endpoints {
		if candidate.Name == req.Endpoint {
			ep, found = candidate, true
			break
		}
	}
	if !found {
		return Endpoint{}, "", Errf(CodeBadRequest, "undeclared endpoint")
	}
	if agentMode && !ep.AgentReadable {
		return Endpoint{}, "", Errf(CodeBadRequest, "endpoint not available to tools")
	}
	names := pathArgNames(ep.Path)
	if len(names) != len(req.PathArgs) {
		return Endpoint{}, "", Errf(CodeBadRequest, "path arguments do not match")
	}
	for _, name := range names {
		value, ok := req.PathArgs[name]
		if !ok || value == "" || value == "." || value == ".." {
			return Endpoint{}, "", Errf(CodeBadRequest, "path arguments do not match")
		}
	}
	for name := range req.Query {
		declared := false
		for _, allowed := range ep.Query {
			if allowed == name {
				declared = true
				break
			}
		}
		if !declared {
			return Endpoint{}, "", Errf(CodeBadRequest, "query parameter not declared")
		}
	}
	for _, values := range req.Query {
		if len(values) > 1 {
			return Endpoint{}, "", Errf(CodeBadRequest, "query parameter repeated")
		}
	}

	path = ep.Path
	for _, name := range names {
		path = strings.ReplaceAll(path, "{"+name+"}", url.PathEscape(req.PathArgs[name]))
	}
	return ep, path, nil
}
