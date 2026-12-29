package tara

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// maxResponseBody is the largest body a portal may answer with (contracts
// section 5): 8 MiB.
const maxResponseBody = 8 << 20

// cloudflareBlockBodyLimit is how much of a response body is scanned for the
// Cloudflare page markers.
const cloudflareBlockBodyLimit = 64 << 10

// isCloudflareBlockHeader reports whether an answer is a Cloudflare block by
// header: status 403, 429 or 503 carrying cf-mitigated.
func isCloudflareBlockHeader(status int, header http.Header) bool {
	switch status {
	case http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable:
	default:
		return false
	}
	return len(header.Values("cf-mitigated")) > 0
}

// isCloudflareBlockPage reports whether an answer is a Cloudflare block by
// page: status 403, 429 or 503, a text/html content type and one of the
// markers in the bounded prefix of the body.
func isCloudflareBlockPage(status int, header http.Header, body []byte) bool {
	switch status {
	case http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable:
	default:
		return false
	}
	contentType := strings.TrimSpace(header.Get("content-type"))
	media, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		media = contentType
	}
	if !strings.EqualFold(strings.TrimSpace(media), "text/html") {
		return false
	}
	if len(body) > cloudflareBlockBodyLimit {
		body = body[:cloudflareBlockBodyLimit]
	}
	// Not "challenge-platform": Cloudflare's JavaScript Detections put that
	// script on a site's own pages; real challenge pages carry cf-mitigated.
	return bytes.Contains(body, []byte("cf-error-details"))
}

// isCloudflareBlock reports whether an answer is a Cloudflare block by either
// of its two forms.
func isCloudflareBlock(status int, header http.Header, body []byte) bool {
	return isCloudflareBlockHeader(status, header) || isCloudflareBlockPage(status, header, body)
}

// logPortalBlock writes the one warning line of a blocked request: only the
// service, host, redacted or declared path, status and cf-ray. It never logs a
// body, cookie, query or token.
func logPortalBlock(logger *slog.Logger, service, host, path string, status int, cfRay string) {
	if logger == nil {
		return
	}
	logger.Warn("portal firewall blocked a request",
		"service", service,
		"host", host,
		"path", path,
		"status", status,
		"cf_ray", cfRay)
}

// client is the real Client: it turns a Request into an HTTP request for the
// declared endpoint, carries the session's cookies, and reads the answer as
// contracts section 5 says. agent is true for a client handed to a tool
// handler; closed and opCtx belong to the operation such a client lives in.
type client struct {
	sess        *session
	def         Service
	agent       bool            // agent mode
	toolName    string          // selected tool name in agent mode
	toolWrite   bool            // selected tool's write authority
	singleWrite bool            // a confirmed dispatch may send one named write
	closed      *atomic.Bool    // set when the operation is over; nil for service-mode clients
	opCtx       context.Context // the operation's context; nil for service-mode clients

	refusedMu       sync.Mutex // guards the two fields below
	refusedEndpoint string     // endpoint of the last refusal, "" when none
	refusedStatus   int        // HTTP status of the last refusal, 0 when none

	stepMu     sync.Mutex // guards the two fields below
	lastStep   string     // host and declared path of the last request, "" when none
	lastStatus int        // HTTP status of the last request, 0 without an answer

	obsMu       sync.Mutex // guards the staged verified self observation
	hasObs      bool
	obs         selfReport
	obsConflict bool // a report contradicted the staged one

	care     *careTarget     // core-supplied binding; nil when reporting is not enabled
	practice *practiceTarget // core-supplied binding; nil when practice reporting is not enabled

	careMu       sync.Mutex // guards the staged care observation state
	hasCare      bool
	careData     CareData
	careConflict bool // a report contradicted the staged one
	hasRefusal   bool // a confirmed refusal was already recorded in this operation

	careErrMu sync.Mutex // guards the latched care storage failure
	careErr   error

	requests    atomic.Int64 // requests sent by this operation client
	namedWrites atomic.Int64 // named writes dispatched by a confirmed operation
}

var (
	_ Client           = (*client)(nil)
	_ SelfReporter     = (*client)(nil)
	_ CareReporter     = (*client)(nil)
	_ PracticeReporter = (*client)(nil)
)

// authority returns the client's derived authority: the selected tool for an
// agent-mode client, or a service-mode authority with no tool.
func (c *client) authority() Authority {
	return Authority{Agent: c.agent, ToolName: c.toolName, Write: c.toolWrite}
}

// newCallbackClient binds a service-mode client to one plugin callback's
// context and returns the function that closes it on return or panic.
func newCallbackClient(ctx context.Context, sess *session, def Service) (*client, func()) {
	closed := &atomic.Bool{}
	cl := &client{sess: sess, def: def, closed: closed, opCtx: ctx}
	return cl, func() { closed.Store(true) }
}

// Do sends one request to the portal and returns its answer. It returns an
// error only for an unusable request, a transport failure, a redirect, a body
// that is too large, or a client that outlived its operation; any HTTP status
// is a response the caller reads.
func (c *client) Do(ctx context.Context, req Request) (*Response, error) {
	if c == nil || c.sess == nil || c.def == nil {
		return nil, Errf(CodeBadRequest, "client is not usable")
	}
	if c.closed != nil && c.closed.Load() {
		return nil, Errf(CodeBadRequest, "operation is over")
	}
	if ctx == nil {
		return nil, Errf(CodeBadRequest, "context is nil")
	}
	// An already-canceled operation must not dispatch or consume quota.
	if ctx.Err() != nil || (c.opCtx != nil && c.opCtx.Err() != nil) {
		return nil, Errf(CodeTimeout, "request timed out")
	}
	if c.sess.jar != nil && (c.sess.jar.Invalid() || c.sess.jar.RequiredMissing()) {
		return nil, ErrExpired
	}
	// Freeze the body before validation and sending: a later mutation of the
	// caller's slice cannot change the exact bytes that go on the wire.
	req.Body = bytes.Clone(req.Body)
	hp := requestHeaderPolicy{
		secretHeader: c.sess.landingHeader,
		csrfHeader:   c.sess.csrfHeader,
		constants:    c.sess.constantHeaders,
	}
	ep, path, err := checkAuthorized(c.def.Endpoints(), c.authority(), req, hp)
	if err != nil {
		return nil, err
	}
	// Record the loggable step before anything can fail: the origin's host and
	// the declared endpoint path, never a path argument value or a query.
	c.noteRequest(ep.Path)

	// A handler must not escape the operation's deadline by passing another
	// context: the request ends when either context does.
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if c.opCtx != nil {
		stop := context.AfterFunc(c.opCtx, cancel)
		defer stop()
		if c.opCtx.Err() != nil {
			return nil, Errf(CodeTimeout, "request timed out")
		}
	}

	httpReq, err := buildRequest(rctx, ep, c.def.Origin()+path, c.def.Origin(), c.sess.userAgent, req)
	if err != nil {
		return nil, err
	}
	// The core sends its declared headers itself, only to the bound portal
	// origin, never to a changed origin or port.
	c.sess.applyDeclaredHeaders(httpReq.URL, httpReq.Header)
	// Attach the jar's cookies ourselves once and validate the exact headers
	// that will leave; the send uses a client without a jar so it cannot read a
	// concurrently rotated jar a second time. A declared CSRF value comes from
	// this same cookie snapshot.
	csrfValue := ""
	if c.sess.jar != nil {
		cookies := c.sess.jar.Cookies(httpReq.URL)
		for _, ck := range cookies {
			httpReq.AddCookie(ck)
		}
		if c.sess.csrfCookie != "" {
			if value, ok := csrfValueFromCookies(cookies, c.sess.csrfCookie); ok && validHeaderValue(value) {
				csrfValue = value
			}
			if ep.AgentWriteTool != "" {
				if csrfValue == "" || c.sess.csrfHeader == "" || !c.sess.csrfMatchesTarget(httpReq.URL) {
					return nil, csrfMissingError()
				}
				httpReq.Header.Set(c.sess.csrfHeader, csrfValue)
			}
		}
	} else if ep.AgentWriteTool != "" && (c.sess.csrfCookie != "" || c.sess.csrfHeader != "") {
		return nil, csrfMissingError()
	}
	if requestHeaderBlockSize(httpReq) > maxHeaderBytes {
		return nil, Errf(CodeBadRequest, "request headers too large")
	}
	if n := c.requests.Add(1); n > maxOperationRequests {
		c.requests.Add(-1)
		return nil, Errf(CodeBadRequest, "too many requests for this operation")
	}
	if ep.AgentWriteTool != "" && c.singleWrite {
		if c.namedWrites.Add(1) > 1 {
			c.namedWrites.Add(-1)
			c.requests.Add(-1)
			return nil, Errf(CodeBadRequest, "only one write is allowed")
		}
	}
	hc := *c.sess.httpc
	hc.Jar = nil
	resp, err := c.send(&hc, httpReq)
	if err != nil {
		// A named write has left the process: its answer is lost, so the
		// portal may already have carried it out.
		if ep.AgentWriteTool != "" {
			return nil, deliveryUnknownError()
		}
		return nil, requestError(rctx, err)
	}
	c.recordAnswer(resp.StatusCode)
	defer resp.Body.Close()
	responseCookies := resp.Cookies()
	var responseCSRFValues []string
	if c.sess.csrfCookie != "" {
		responseCSRFValues = csrfValuesFromCookies(responseCookies, c.sess.csrfCookie)
	}
	if c.sess.jar != nil && len(responseCookies) > 0 {
		c.sess.jar.SetCookies(httpReq.URL, responseCookies)
	}
	extraProtected := make([]string, 0, 1+len(responseCSRFValues))
	if csrfValue != "" {
		extraProtected = append(extraProtected, csrfValue)
	}
	extraProtected = append(extraProtected, responseCSRFValues...)
	namedWrite := ep.AgentWriteTool != ""
	// Once a named write has left the process, a 5xx is delivery unknown
	// before the generic block, cookie and read handling.
	writeFailed := namedWrite && resp.StatusCode >= 500
	if c.sess.jar != nil && (c.sess.jar.Invalid() || c.sess.jar.RequiredMissing()) {
		if namedWrite {
			return nil, deliveryUnknownError()
		}
		return nil, ErrExpired
	}
	if headerSize(resp.Header) > maxHeaderBytes {
		// A named write whose answer header block is discarded has lost its
		// receipt; ordinary reads keep their upstream error.
		if namedWrite {
			return nil, deliveryUnknownError()
		}
		return nil, Errf(CodeUpstream, "response headers too large")
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, Errf(CodeUpstream, "unexpected redirect")
	}
	// A block carrying cf-mitigated is known from the headers alone; it must
	// not be turned into a body-limit error or handed to the plugin.
	if isCloudflareBlockHeader(resp.StatusCode, resp.Header) {
		c.logBlocked(ep.Path, resp, extraProtected...)
		if namedWrite {
			return nil, deliveryUnknownError()
		}
		return nil, Errf(CodeBlocked, "the portal's firewall refused the request; retry later")
	}
	body, err := readReplyBody(resp, maxResponseBody)
	if err != nil {
		// The write was answered but its body could not be decoded or read:
		// the receipt is lost, so the outcome is unknown. Ordinary reads keep
		// their own upstream error.
		if namedWrite {
			return nil, deliveryUnknownError()
		}
		if _, own := err.(*Error); own {
			return nil, err
		}
		return nil, requestError(rctx, err)
	}
	if isCloudflareBlockPage(resp.StatusCode, resp.Header, body) {
		c.logBlocked(ep.Path, resp, extraProtected...)
		if namedWrite {
			return nil, deliveryUnknownError()
		}
		return nil, Errf(CodeBlocked, "the portal's firewall refused the request; retry later")
	}
	if len(body) > maxResponseBody {
		if namedWrite {
			return nil, deliveryUnknownError()
		}
		return nil, Errf(CodeUpstream, "response too large")
	}
	values := c.sess.protectedValues(extraProtected...)
	cleanBody, ok := scrubProtectedBytes(body, c.sess.landingQuery, values)
	if !ok {
		if namedWrite {
			return nil, deliveryUnknownError()
		}
		return nil, Errf(CodeUpstream, "response carried a protected value")
	}
	if writeFailed {
		return nil, deliveryUnknownError()
	}
	header := sanitizeResponseHeader(resp.Header, c.sess.landingHeader, c.sess.landingQuery, values, c.sess.csrfHeader)
	c.recordOutcome(ep.Name, resp.StatusCode)
	return &Response{Status: resp.StatusCode, Header: header, Body: cleanBody}, nil
}

// send performs the HTTP round trip and closes the client on a transport
// panic before re-panicking.
func (c *client) send(hc *http.Client, httpReq *http.Request) (resp *http.Response, err error) {
	defer func() {
		if r := recover(); r != nil {
			if c.closed != nil {
				c.closed.Store(true)
			}
			panic(r)
		}
	}()
	return hc.Do(httpReq)
}

// readReplyBody reads at most limit decoded bytes of resp, understanding
// identity and gzip content encodings. A gzip-encoded reply is decoded first
// and bounded after decompression. One byte past the limit is read so the
// caller can tell an oversized reply from an exact fit.
func readReplyBody(resp *http.Response, limit int) ([]byte, error) {
	var reader io.Reader = resp.Body
	var closeReader func()
	var decodedGzip bool
	encoding := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	switch encoding {
	case "", "identity":
		closeReader = func() {}
	case "gzip":
		zr, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, Errf(CodeUpstream, "unreadable response")
		}
		reader = zr
		closeReader = func() { _ = zr.Close() }
		decodedGzip = true
	default:
		return nil, Errf(CodeUpstream, "unsupported content encoding")
	}
	defer closeReader()
	data, err := io.ReadAll(io.LimitReader(reader, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if decodedGzip {
		if resp.Header != nil {
			resp.Header.Del("Content-Encoding")
			resp.Header.Del("Content-Length")
		}
	}
	return data, nil
}

// requestHeaderBlockSize estimates the request line and header bytes sent on
// the wire, including the generated headers, Host, cookies, Content-Length
// and the transport's gzip Accept-Encoding.
func requestHeaderBlockSize(httpReq *http.Request) int {
	host := httpReq.Host
	if host == "" && httpReq.URL != nil {
		host = httpReq.URL.Host
	}
	total := len(httpReq.Method) + 1
	if httpReq.URL != nil {
		total += len(httpReq.URL.RequestURI())
	}
	total += 1 + len("HTTP/1.1") + 2
	total += len("Host") + len(host) + 4
	total += headerSize(httpReq.Header)
	if httpReq.ContentLength > 0 {
		total += len("Content-Length") + len(strconv.FormatInt(httpReq.ContentLength, 10)) + 4
	}
	if len(httpReq.Header.Values("Accept-Encoding")) == 0 {
		total += len("Accept-Encoding") + len("gzip") + 4
	}
	return total
}

// logBlocked writes the block warning line of the client's last request.
func (c *client) logBlocked(path string, resp *http.Response, extraValues ...string) {
	if c == nil || c.def == nil || c.sess == nil || resp == nil {
		return
	}
	host := ""
	if u, err := url.Parse(c.def.Origin()); err == nil {
		host = u.Host
	}
	logPortalBlock(c.sess.logger, c.def.Name(), host, path,
		resp.StatusCode, safeCFRay(resp.Header.Get("cf-ray"), c.sess.protectedValues(extraValues...)))
}

// csrfValueFromCookies returns the single non-empty value of one cookie name
// in a request's cookie snapshot.
func csrfValueFromCookies(cookies []*http.Cookie, name string) (string, bool) {
	value := ""
	found := false
	for _, ck := range cookies {
		if ck == nil || ck.Name != name {
			continue
		}
		if found || ck.Value == "" {
			return "", false
		}
		found = true
		value = ck.Value
	}
	return value, found
}

// csrfValuesFromCookies returns every non-empty value of one cookie name in a
// response's Set-Cookie headers, regardless of whether the jar will store it.
func csrfValuesFromCookies(cookies []*http.Cookie, name string) []string {
	if name == "" {
		return nil
	}
	var out []string
	for _, ck := range cookies {
		if ck == nil || ck.Name != name || ck.Value == "" {
			continue
		}
		out = append(out, ck.Value)
	}
	return out
}

// recordOutcome remembers the endpoint and status of a request the portal
// refused (401 or 403). Any other answer leaves the pair as it was, so a later
// successful request does not erase the last refusal. Only the endpoint name
// and the status are kept: never the query or the body.
func (c *client) recordOutcome(endpoint string, status int) {
	if status != http.StatusUnauthorized && status != http.StatusForbidden {
		return
	}
	c.refusedMu.Lock()
	defer c.refusedMu.Unlock()
	c.refusedEndpoint = endpoint
	c.refusedStatus = status
}

// lastRefusal returns the endpoint name and HTTP status of the last request
// the portal refused, or "" and 0 when there was none.
func (c *client) lastRefusal() (string, int) {
	if c == nil {
		return "", 0
	}
	c.refusedMu.Lock()
	defer c.refusedMu.Unlock()
	return c.refusedEndpoint, c.refusedStatus
}

// noteRequest records the host and declared endpoint path of the request
// about to go out and clears the recorded answer status.
func (c *client) noteRequest(path string) {
	step := path
	if c.def != nil {
		if u, err := url.Parse(c.def.Origin()); err == nil && u.Host != "" {
			step = u.Host + path
		}
	}
	c.stepMu.Lock()
	c.lastStep = step
	c.lastStatus = 0
	c.stepMu.Unlock()
}

// recordAnswer records the HTTP status of the last request.
func (c *client) recordAnswer(status int) {
	c.stepMu.Lock()
	c.lastStatus = status
	c.stepMu.Unlock()
}

// lastRequest returns the loggable step and answer status of the client's last
// request; the status is 0 when no HTTP answer arrived. It never carries a
// query, a path argument value, a body or a header value.
func (c *client) lastRequest() (string, int) {
	if c == nil {
		return "", 0
	}
	c.stepMu.Lock()
	defer c.stepMu.Unlock()
	return c.lastStep, c.lastStatus
}

// buildRequest turns a checked Request into the HTTP request that goes to the
// portal. The client's own User-Agent and Accept-Language are set last, so a
// plugin cannot replace them.
func buildRequest(ctx context.Context, ep Endpoint, target, origin, userAgent string, req Request) (*http.Request, error) {
	bodyBytes := req.Body
	contentType := ""
	if ep.MultipartJSONPart != "" {
		var err error
		bodyBytes, contentType, err = wrapMultipartJSON(ep.MultipartJSONPart, req.Body)
		if err != nil {
			return nil, err
		}
	}
	var body io.Reader
	if len(bodyBytes) > 0 {
		body = bytes.NewReader(bodyBytes)
	}
	target += queryString(req)
	httpReq, err := http.NewRequestWithContext(ctx, ep.Method, target, body)
	if err != nil {
		return nil, Errf(CodeBadRequest, "could not build the request")
	}
	for name, values := range req.Header {
		for _, value := range values {
			httpReq.Header.Add(name, value)
		}
	}
	if contentType != "" {
		httpReq.Header.Set("Content-Type", contentType)
	}
	if ep.SendOrigin {
		httpReq.Header.Set("Origin", origin)
	}
	httpReq.Header.Set("User-Agent", userAgent)
	httpReq.Header.Set("Accept-Language", "et,en;q=0.8")
	return httpReq, nil
}

// wrapMultipartJSON wraps body as the single application/json part named
// partName in a multipart/form-data body and returns the bytes and the
// Content-Type header carrying the generated boundary.
func wrapMultipartJSON(partName string, body []byte) ([]byte, string, error) {
	if !validHeaderName(partName) {
		return nil, "", Errf(CodeBadRequest, "could not build the request")
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": partName}))
	header.Set("Content-Type", "application/json")
	part, err := mw.CreatePart(header)
	if err != nil {
		return nil, "", Errf(CodeBadRequest, "could not build the request")
	}
	if _, err := part.Write(body); err != nil {
		return nil, "", Errf(CodeBadRequest, "could not build the request")
	}
	if err := mw.Close(); err != nil {
		return nil, "", Errf(CodeBadRequest, "could not build the request")
	}
	return buf.Bytes(), mw.FormDataContentType(), nil
}

// queryString returns the encoded query of req, with a leading "?", or "".
func queryString(req Request) string {
	if len(req.Query) == 0 {
		return ""
	}
	encoded := req.Query.Encode()
	if encoded == "" {
		return ""
	}
	return "?" + encoded
}

// requestError classifies a failed request: one that ended because a context
// ended is a timeout, anything else is a transport failure.
func requestError(ctx context.Context, err error) error {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return Errf(CodeTimeout, "request timed out")
	}
	// Both codes matter: CodeOf reports the upstream failure and errors.Is
	// still finds ErrTransport.
	return fmt.Errorf("%w: %w", Errf(CodeUpstream, "portal request failed"), ErrTransport)
}
