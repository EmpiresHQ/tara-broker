package tara

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Request and response limits of docs/plan/contracts.md section 5.
const (
	maxHeaderBytes        = 32 << 10
	defaultMaxRequestBody = 64 << 10
	maxOperationRequests  = 64
)

// baseRequestHeaderAllowed applies the base section 5 request header
// allowlist. Exact spelling is required. X-Correlation-Id is the documented
// E12 exception and is permitted only on the two declared Andmejalgija
// endpoints, matched by name, method and path because endpoint names are
// service-local.
func baseRequestHeaderAllowed(name, value string, ep Endpoint) bool {
	switch name {
	case "Accept", "Content-Type", "x-upp-personal-code", "X-Upp-Personal-Code":
		return true
	case "X-Correlation-Id":
		if ep.Method != "GET" {
			return false
		}
		switch ep.Name {
		case "data_systems":
			return ep.Path == "/andmejalgija/api/v1/data-systems"
		case "usages":
			return ep.Path == "/andmejalgija/api/v1/usages"
		}
	case "X-Requested-With":
		return value == "XMLHttpRequest" && ep.Name == "navigate" &&
			ep.Method == "POST" && ep.Path == "/pages/main.jsf"
	}
	return false
}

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
	endpoints := def.Endpoints()
	names := make(map[string]bool, len(endpoints))
	for _, ep := range endpoints {
		if ep.Name == "" {
			return Errf(CodeBadRequest, "endpoint has no name")
		}
		if names[ep.Name] {
			return Errf(CodeBadRequest, "duplicate endpoint name %q", ep.Name)
		}
		names[ep.Name] = true
		if ep.Method != "GET" && ep.Method != "PUT" && ep.Method != "POST" && ep.Method != "DELETE" {
			return Errf(CodeBadRequest, "endpoint %q: method must be GET, PUT, POST or DELETE", ep.Name)
		}
		if !strings.HasPrefix(ep.Path, "/") {
			return Errf(CodeBadRequest, "endpoint %q: path must start with /", ep.Name)
		}
		if problem := pathArgProblem(ep.Path); problem != "" {
			return Errf(CodeBadRequest, "endpoint %q: %s", ep.Name, problem)
		}
		if ep.Method == "DELETE" {
			if ep.AgentWriteTool == "" {
				return Errf(CodeBadRequest, "endpoint %q: DELETE endpoint requires a write tool", ep.Name)
			}
			if ep.ValidateBody != nil {
				return Errf(CodeBadRequest, "endpoint %q: DELETE endpoint takes no body", ep.Name)
			}
		}
		if ep.MultipartJSONPart != "" {
			if ep.AgentWriteTool == "" {
				return Errf(CodeBadRequest, "endpoint %q: multipart body requires a write tool", ep.Name)
			}
			if ep.Method != "POST" && ep.Method != "PUT" {
				return Errf(CodeBadRequest, "endpoint %q: multipart body requires POST or PUT", ep.Name)
			}
			if !validHeaderName(ep.MultipartJSONPart) {
				return Errf(CodeBadRequest, "endpoint %q: multipart part name is not usable", ep.Name)
			}
		}
		if ep.AgentWriteTool != "" {
			if ep.AgentReadable {
				return Errf(CodeBadRequest, "endpoint %q: agent write endpoint cannot be agent-readable", ep.Name)
			}
			if !ep.StateChanging {
				return Errf(CodeBadRequest, "endpoint %q: agent write endpoint must be state-changing", ep.Name)
			}
		}
		if ep.AcceptAny2xx && ep.AgentWriteTool == "" {
			return Errf(CodeBadRequest, "endpoint %q: any 2xx body requires a write tool", ep.Name)
		}
		if ep.OnlyTool != "" && !ep.AgentReadable {
			return Errf(CodeBadRequest, "endpoint %q: only-tool restriction requires an agent-readable endpoint", ep.Name)
		}
		if ep.AgentReadable && ep.StateChanging {
			return Errf(CodeBadRequest, "endpoint %q: endpoint is both agent-readable and state-changing", ep.Name)
		}
	}
	for i, ep := range endpoints {
		if ep.Method != "POST" {
			continue
		}
		for j, other := range endpoints {
			if i == j || other.Method != "POST" || !postPathsOverlap(ep.Path, other.Path) {
				continue
			}
			if ep.ValidateBody == nil {
				return Errf(CodeBadRequest, "endpoint %q: multiplexed POST requires a body validator", ep.Name)
			}
		}
	}
	return nil
}

// postPathsOverlap reports whether two declared paths can name the same URL.
// A placeholder matches any one segment, so renamed placeholders and a
// literal beside a template both overlap.
func postPathsOverlap(a, b string) bool {
	as := strings.Split(a, "/")
	bs := strings.Split(b, "/")
	if len(as) != len(bs) {
		return false
	}
	for i := range as {
		if _, ok := wholePathArg(as[i]); ok {
			continue
		}
		if _, ok := wholePathArg(bs[i]); ok {
			continue
		}
		if as[i] != bs[i] {
			return false
		}
	}
	return true
}

// candidateMatchesResolvedPath reports whether a declared path matches the
// concrete, escaped path of a request.
func candidateMatchesResolvedPath(candidatePath, resolvedPath string) bool {
	cs := strings.Split(candidatePath, "/")
	rs := strings.Split(resolvedPath, "/")
	if len(cs) != len(rs) {
		return false
	}
	for i := range cs {
		if _, ok := wholePathArg(cs[i]); ok {
			continue
		}
		if cs[i] != rs[i] {
			return false
		}
	}
	return true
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

// requestHeaderPolicy is what a portal's policy adds to the request header
// allowlist: the secret landing header and CSRF header (never settable by a
// plugin) and the declared constant headers with their exact values.
type requestHeaderPolicy struct {
	secretHeader string
	csrfHeader   string
	constants    []ConstantHeader
}

// CheckAuthorized applies the request rules of docs/plan/contracts.md section
// 5 for the given authority, in order, and returns the endpoint and the path
// with its arguments filled in and escaped. A violation is a CodeBadRequest
// error and means nothing is sent.
func CheckAuthorized(endpoints []Endpoint, a Authority, req Request) (ep Endpoint, path string, err error) {
	return checkAuthorized(endpoints, a, req, requestHeaderPolicy{})
}

// CheckAuthorizedForPolicy applies the request rules with the portal's
// declared header rules, as the real client does. Test fakes use it so they
// accept and refuse the same headers.
func CheckAuthorizedForPolicy(endpoints []Endpoint, a Authority, req Request, p Policy) (ep Endpoint, path string, err error) {
	hp := requestHeaderPolicy{
		secretHeader: p.Landing.Header,
		csrfHeader:   p.CSRF.Header,
		constants:    append([]ConstantHeader(nil), p.ConstantHeaders...),
	}
	return checkAuthorized(endpoints, a, req, hp)
}

func checkAuthorized(endpoints []Endpoint, a Authority, req Request, hp requestHeaderPolicy) (ep Endpoint, path string, err error) {
	found := false
	epIndex := -1
	for i, candidate := range endpoints {
		if candidate.Name == req.Endpoint {
			ep, epIndex, found = candidate, i, true
			break
		}
	}
	if !found {
		return Endpoint{}, "", Errf(CodeBadRequest, "undeclared endpoint")
	}
	if !endpointAllowed(ep, a) {
		return Endpoint{}, "", Errf(CodeBadRequest, "endpoint not available to tools")
	}
	names := pathArgNames(ep.Path)
	if len(names) != len(req.PathArgs) {
		return Endpoint{}, "", Errf(CodeBadRequest, "path arguments do not match")
	}
	for _, name := range names {
		value, ok := req.PathArgs[name]
		if !ok || !safePathArg(value) {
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
	if err := checkRequestHeaders(req.Header, ep, hp); err != nil {
		return Endpoint{}, "", err
	}
	if ep.Method == "DELETE" && len(req.Body) > 0 {
		return Endpoint{}, "", Errf(CodeBadRequest, "DELETE endpoint takes no body")
	}
	maxBody := ep.MaxBody
	if maxBody <= 0 {
		maxBody = defaultMaxRequestBody
	}
	if len(req.Body) > maxBody {
		return Endpoint{}, "", Errf(CodeBadRequest, "request body too large")
	}
	if ep.Method == "POST" {
		for i, other := range endpoints {
			if i == epIndex || other.Method != "POST" || !postPathsOverlap(ep.Path, other.Path) {
				continue
			}
			if ep.ValidateBody == nil || other.ValidateBody == nil {
				return Endpoint{}, "", Errf(CodeBadRequest, "multiplexed POST requires a body validator")
			}
		}
	}
	if ep.ValidateBody != nil {
		// Validate a copy: a validator can never change the bytes on the
		// wire, and its own error text is replaced by a fixed safe message.
		if err := ep.ValidateBody(append([]byte(nil), req.Body...)); err != nil {
			return Endpoint{}, "", Errf(CodeBadRequest, "invalid request body")
		}
	}
	if ep.MultipartJSONPart != "" && (!utf8.Valid(req.Body) || !json.Valid(req.Body)) {
		return Endpoint{}, "", Errf(CodeBadRequest, "invalid request body")
	}

	path = ep.Path
	for _, name := range names {
		path = strings.ReplaceAll(path, "{"+name+"}", url.PathEscape(req.PathArgs[name]))
	}
	if ep.Method == "POST" && ep.ValidateBody != nil {
		for i, other := range endpoints {
			if i == epIndex || other.Method != "POST" || other.ValidateBody == nil {
				continue
			}
			if !postPathsOverlap(ep.Path, other.Path) || !candidateMatchesResolvedPath(other.Path, path) {
				continue
			}
			// A body accepted by two overlapping operations is ambiguous and
			// must not reach either handler.
			if other.ValidateBody(append([]byte(nil), req.Body...)) == nil {
				return Endpoint{}, "", Errf(CodeBadRequest, "ambiguous request body")
			}
		}
	}
	return ep, path, nil
}

// endpointAllowed reports whether an authority permits one declared endpoint.
// A named write endpoint belongs only to its exact AgentWriteTool with Write;
// service mode can never call one. Agent reads require AgentReadable and any
// OnlyTool match. Service mode keeps ordinary service operations and reads.
func endpointAllowed(ep Endpoint, a Authority) bool {
	if !a.Agent {
		return ep.AgentWriteTool == ""
	}
	if ep.AgentWriteTool != "" {
		return a.Write && a.ToolName != "" && a.ToolName == ep.AgentWriteTool
	}
	if !ep.AgentReadable {
		return false
	}
	return ep.OnlyTool == "" || ep.OnlyTool == a.ToolName
}

// CheckRequest applies the request rules of docs/plan/contracts.md section 5,
// in order, and returns the endpoint and the path with its arguments filled in
// and escaped. agentMode is true for a client handed to a tool handler. A
// violation is a CodeBadRequest error and means nothing is sent.
func CheckRequest(endpoints []Endpoint, agentMode bool, req Request) (ep Endpoint, path string, err error) {
	return CheckAuthorized(endpoints, Authority{Agent: agentMode}, req)
}

// safePathArg reports whether a path argument is a single safe segment: not
// empty, no dot segment, no control bytes and no percent-encoded traversal or
// separator, including across a second decoding pass.
func safePathArg(value string) bool {
	if value == "" || unsafeHeaderText(value) || hasTraversalSegment(value) {
		return false
	}
	decoded := value
	for i := 0; i < 2 && strings.Contains(decoded, "%"); i++ {
		next, err := url.PathUnescape(decoded)
		if err != nil {
			return false
		}
		decoded = next
		if unsafeHeaderText(decoded) || hasTraversalSegment(decoded) ||
			strings.ContainsAny(decoded, "/\\") {
			return false
		}
	}
	return true
}

// hasTraversalSegment reports whether any slash- or backslash-separated
// component of value is a dot segment. Raw values like a/b+c have no such
// component and keep their ordinary escaping.
func hasTraversalSegment(value string) bool {
	for _, part := range strings.FieldsFunc(value, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == "." || part == ".." {
			return true
		}
	}
	return false
}

// unsafeHeaderText reports control bytes that never belong in a header value
// or a path segment.
func unsafeHeaderText(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// validHeaderName reports an RFC 7230 token name.
func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)):
		default:
			return false
		}
	}
	return true
}

// validHeaderValue keeps header values printable ASCII without CR, LF or
// other control bytes.
func validHeaderValue(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] < 0x20 || value[i] >= 0x7f {
			return false
		}
	}
	return true
}

// checkRequestHeaders applies the shared request-header rules: exact canonical
// spelling (the verified health subject header excepted), no forbidden field,
// no duplicate case-insensitive key or repeated value, safe values, and the
// 32 KiB header budget. A declared constant header is allowed only with its
// exact name and declared value; the landing secret header is never allowed
// from a plugin.
func checkRequestHeaders(header map[string][]string, ep Endpoint, hp requestHeaderPolicy) error {
	seen := make(map[string]bool, len(header))
	for name, values := range header {
		lower := strings.ToLower(name)
		if seen[lower] || len(values) != 1 {
			return Errf(CodeBadRequest, "duplicate header")
		}
		seen[lower] = true
	}
	size := 0
	for name, values := range header {
		if !validHeaderName(name) || !requestHeaderAllowed(name, values[0], ep, hp) {
			return Errf(CodeBadRequest, "header not allowed")
		}
		if !validHeaderValue(values[0]) {
			return Errf(CodeBadRequest, "unsafe header value")
		}
		size += len(name) + len(values[0]) + 4
		if size > maxHeaderBytes {
			return Errf(CodeBadRequest, "request headers too large")
		}
	}
	return nil
}

// requestHeaderAllowed applies the base allowlist plus the portal's narrow
// constant-header exception. The secret landing header is refused whatever
// the plugin sends.
func requestHeaderAllowed(name, value string, ep Endpoint, hp requestHeaderPolicy) bool {
	if hp.secretHeader != "" && strings.EqualFold(name, hp.secretHeader) {
		return false
	}
	if ep.MultipartJSONPart != "" && strings.EqualFold(name, "Content-Type") {
		return false
	}
	if hp.csrfHeader != "" && strings.EqualFold(name, hp.csrfHeader) {
		return false
	}
	if baseRequestHeaderAllowed(name, value, ep) {
		return true
	}
	for _, c := range hp.constants {
		if name == c.Name {
			return value == c.Value
		}
	}
	return false
}

// headerSize approximates the serialized size of a header block.
func headerSize(header map[string][]string) int {
	total := 0
	for name, values := range header {
		for _, value := range values {
			total += len(name) + len(value) + 4
		}
	}
	return total
}

// sensitiveResponseHeader reports whether name carries cookies, credentials,
// a token or the landing secret and therefore must never reach a plugin:
// cookies have already been handed to the jar, any token-bearing header stays
// in the core, and the declared landing header is never echoed. The extra
// names are the portal's declared secret header names, matched without case.
func sensitiveResponseHeader(name string, extra ...string) bool {
	lower := strings.ToLower(name)
	for _, e := range extra {
		if e != "" && lower == strings.ToLower(e) {
			return true
		}
	}
	if strings.Contains(lower, "token") {
		return true
	}
	switch lower {
	case "set-cookie", "set-cookie2", "cookie", "authorization",
		"proxy-authorization", "www-authenticate", "proxy-authenticate", "x-api-key":
		return true
	}
	return false
}

// cleanResponseHeader returns a copy of header without sensitive fields.
func cleanResponseHeader(header map[string][]string, extra ...string) map[string][]string {
	if header == nil {
		return nil
	}
	out := make(map[string][]string, len(header))
	for name, values := range header {
		if sensitiveResponseHeader(name, extra...) {
			continue
		}
		out[name] = append([]string(nil), values...)
	}
	return out
}
