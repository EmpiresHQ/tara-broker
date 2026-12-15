package dashboard

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The JSON routes the agents installer uses: login, the services and actors an
// agent may be granted, and token creation. They sit behind the same Host,
// Origin and setup guards as the pages, and behind the same admin session,
// CSRF token, login throttle and audit rows. A JSON route answers in JSON
// instead of a page or a redirect, and a token string appears in exactly one
// answer and nowhere else.

const (
	// apiBodyLimit is the largest request body a JSON route reads: 64 KiB.
	apiBodyLimit = 64 << 10
	// apiCSRFHeader is the header the installer sends the session's CSRF token in.
	apiCSRFHeader = "X-CSRF-Token"

	// Texts the JSON routes write into "error". They never quote a password, a
	// token, a cookie or a portal answer.
	apiNotLoggedInText   = "not logged in"
	apiForbiddenText     = "forbidden"
	apiWrongPasswordText = "wrong password"
	apiTooManyText       = "too many attempts"
	apiBadBodyText       = "invalid request body"
	apiInternalText      = "internal error"
)

// apiLoginRequest is the body of POST /api/login. Password is a pointer so
// that a missing field is refused while an empty string is still an attempt.
type apiLoginRequest struct {
	Password *string `json:"password"`
}

// apiLoginResponse is the answer of an accepted login: the CSRF value the next
// call must carry in the X-CSRF-Token header, together with the session cookie.
type apiLoginResponse struct {
	CSRF string `json:"csrf"`
}

// apiErrorResponse is the answer of every other refusal.
type apiErrorResponse struct {
	Error string `json:"error"`
}

// apiThrottleResponse is the answer of a throttled login: how many seconds
// remain before another attempt is looked at.
type apiThrottleResponse struct {
	Error             string `json:"error"`
	RetryAfterSeconds int    `json:"retry_after_seconds"`
}

// apiGrantsResponse is the answer of GET /api/grants: the MCP address agents
// connect to and, in the order of the Tokens page, the services with the
// actors an agent may be granted.
type apiGrantsResponse struct {
	MCPURL   string             `json:"mcp_url"`
	Services []apiServiceGrants `json:"services"`
}

// apiServiceGrants is one service of GET /api/grants.
type apiServiceGrants struct {
	Name      string     `json:"name"`
	Title     string     `json:"title"`
	Connected bool       `json:"connected"`
	Actors    []apiActor `json:"actors"`
}

// apiActor is one identity of a service in GET /api/grants.
type apiActor struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Relation string `json:"relation"`
}

// apiTokenGrant is one grant of POST /api/tokens. The principal is the one the
// service is connected as now, exactly as the Tokens page's form names it.
type apiTokenGrant struct {
	Service string `json:"service"`
	Actor   string `json:"actor"`
}

// apiTokenRequest is the body of POST /api/tokens.
type apiTokenRequest struct {
	Label  string          `json:"label"`
	Grants []apiTokenGrant `json:"grants"`
}

// apiCreatedToken is the one answer that carries the token string. The id is a
// string because the path of the revoke route takes it as one.
type apiCreatedToken struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

// withAPISession is the session guard of the JSON routes: it attaches the
// admin session a request brings and answers 401 JSON instead of redirecting
// to the login page. POST /api/login is the one route that needs no session,
// because it is the route that starts one.
func (d *Dashboard) withAPISession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, ok := d.auth.touch(d.clock.Now(), sessionCookie(r))
		ctx := r.Context()
		if ok {
			ctx = context.WithValue(ctx, sessionKey{}, sess)
		}
		r = r.WithContext(ctx)
		if !ok && !apiSessionExempt(r) {
			writeAPIError(w, http.StatusUnauthorized, apiNotLoggedInText)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// apiSessionExempt reports whether a JSON request reaches the mux without a
// session. Only the login route does, like the form's POST /login.
func apiSessionExempt(r *http.Request) bool {
	return r.Method == http.MethodPost && r.URL.Path == "/api/login"
}

// withAPICSRF refuses a JSON POST that does not carry the CSRF value of its
// session in the X-CSRF-Token header. The login route is exempt for the same
// reason the form's POST /login is: it has no session yet and is protected by
// the Origin guard instead.
func (d *Dashboard) withAPICSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path != "/api/login" {
			sess, ok := sessionFrom(r.Context())
			if !ok {
				writeAPIError(w, http.StatusForbidden, apiForbiddenText)
				return
			}
			got := r.Header.Get(apiCSRFHeader)
			if subtle.ConstantTimeCompare([]byte(got), []byte(sess.csrf)) != 1 {
				writeAPIError(w, http.StatusForbidden, apiForbiddenText)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// writeAPIJSON writes one JSON answer with the headers every JSON answer
// carries.
func writeAPIJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		// Only values built in this file are marshalled, so this cannot be
		// caused by the request; whatever failed, the answer carries no data.
		data = []byte(`{"error":"` + apiInternalText + `"}`)
		status = http.StatusInternalServerError
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

// writeAPIError writes one {"error": ...} answer.
func writeAPIError(w http.ResponseWriter, status int, msg string) {
	writeAPIJSON(w, status, apiErrorResponse{Error: msg})
}

// decodeAPIJSON reads one JSON object from the request body: larger than 64
// KiB, an unknown field, malformed JSON or trailing data are all refused with
// a 400 answer, which this function writes itself. Field names are matched
// exactly, not the case-insensitive way encoding/json would match them: a
// second "Actor" would otherwise overwrite "actor" and grant another
// identity. When grantFields is not nil, the value of "grants" must be an
// array of objects with exactly those field names. It reports whether v holds
// the body.
func decodeAPIJSON(w http.ResponseWriter, r *http.Request, v any, fields, grantFields []string) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, apiBodyLimit))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, apiBadBodyText)
		return false
	}
	if !exactJSONObject(body, fields, grantFields) {
		writeAPIError(w, http.StatusBadRequest, apiBadBodyText)
		return false
	}
	if err := json.Unmarshal(body, v); err != nil {
		writeAPIError(w, http.StatusBadRequest, apiBadBodyText)
		return false
	}
	return true
}

// exactJSONObject reports whether data is one JSON object whose field names are
// exactly the names in fields, and whose "grants" value, when grantFields is
// not nil, is an array of objects with exactly those field names. Matching is
// case-sensitive.
func exactJSONObject(data []byte, fields, grantFields []string) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return false
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		key, ok := tok.(string)
		if !ok || !hasJSONField(fields, key) {
			return false
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return false
		}
		if key == "grants" && grantFields != nil && !exactJSONArrayOfObjects(raw, grantFields) {
			return false
		}
	}
	if _, err := dec.Token(); err != nil {
		return false
	}
	var trailing json.RawMessage
	return errors.Is(dec.Decode(&trailing), io.EOF)
}

// exactJSONArrayOfObjects reports whether data is one JSON array whose elements
// are objects whose field names are exactly fields.
func exactJSONArrayOfObjects(data []byte, fields []string) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '[' {
		return false
	}
	for dec.More() {
		var elem json.RawMessage
		if err := dec.Decode(&elem); err != nil {
			return false
		}
		if !exactJSONObject(elem, fields, nil) {
			return false
		}
	}
	_, err = dec.Token()
	return err == nil
}

// hasJSONField reports whether name is one of fields, exactly.
func hasJSONField(fields []string, name string) bool {
	for _, f := range fields {
		if f == name {
			return true
		}
	}
	return false
}

// postAPILogin is POST /api/login: the admin login of the form, answered in
// JSON with the session's CSRF value instead of a redirect. The throttle, the
// session and the cookie are the form's own.
func (d *Dashboard) postAPILogin(w http.ResponseWriter, r *http.Request) {
	var req apiLoginRequest
	if !decodeAPIJSON(w, r, &req, []string{"password"}, nil) {
		return
	}
	if req.Password == nil {
		writeAPIError(w, http.StatusBadRequest, apiBadBodyText)
		return
	}

	d.auth.cred.Lock()
	defer d.auth.cred.Unlock()
	hash, err := d.store.AdminHash()
	if err != nil {
		d.logger.Error("dashboard: cannot read the admin password", "error", err)
		writeAPIError(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}

	d.auth.pauseAfterHashRead()
	sess, result, at, err := d.auth.attempt(hash, *req.Password)
	if err != nil {
		d.logger.Error("dashboard: cannot start an admin session", "error", err)
		writeAPIError(w, http.StatusInternalServerError, apiInternalText)
		return
	}

	switch result {
	case loginThrottled:
		writeAPIJSON(w, http.StatusTooManyRequests, apiThrottleResponse{
			Error:             apiTooManyText,
			RetryAfterSeconds: d.apiRetryAfter(at),
		})
	case loginFailed:
		d.auditLogin(at, "denied")
		writeAPIError(w, http.StatusUnauthorized, apiWrongPasswordText)
	default:
		d.auditLogin(at, "ok")
		setSessionCookie(w, sess.id)
		writeAPIJSON(w, http.StatusOK, apiLoginResponse{CSRF: sess.csrf})
	}
}

// apiRetryAfter reports how many whole seconds remain until the login throttle
// admits another attempt. It reads the same failure list under the same mutex
// the throttle uses, at the moment the throttled attempt was decided.
func (d *Dashboard) apiRetryAfter(at time.Time) int {
	d.auth.mu.Lock()
	defer d.auth.mu.Unlock()
	if len(d.auth.failures) < throttleLimit {
		return 1
	}
	// The failure whose expiry brings the count below the limit is the oldest
	// one that still has to leave.
	oldest := d.auth.failures[len(d.auth.failures)-throttleLimit]
	left := oldest.Add(throttleWindow).Sub(at)
	if left <= 0 {
		return 1
	}
	secs := int(math.Ceil(left.Seconds()))
	if secs < 1 {
		return 1
	}
	return secs
}

// getAPIGrants is GET /api/grants: the services and identities the Tokens
// page's form offers, with the MCP address the daemon reports. It also records
// the principal of every service in the admin session, so that POST
// /api/tokens validates the owner's submission against the identity the actor
// list was read for.
func (d *Dashboard) getAPIGrants(w http.ResponseWriter, r *http.Request) {
	statuses := d.broker.Statuses()
	resp := apiGrantsResponse{
		MCPURL:   d.mcpURL,
		Services: make([]apiServiceGrants, 0, len(statuses)),
	}
	principals := make(map[string]string, len(statuses))
	for _, st := range statuses {
		item := apiServiceGrants{
			Name:      st.Service,
			Title:     st.Title,
			Connected: st.State == tara.StateConnected,
			Actors:    []apiActor{},
		}
		if item.Connected {
			item.Actors = d.apiGrantActors(st)
		}
		principals[st.Service] = principalID(st)
		resp.Services = append(resp.Services, item)
	}
	if sess, ok := sessionFrom(r.Context()); ok {
		d.storeSessionPrincipals(sess.id, principals)
	}
	writeAPIJSON(w, http.StatusOK, resp)
}

// storeSessionPrincipals remembers, for one admin session, the principal each
// service was connected as when GET /api/grants answered.
func (d *Dashboard) storeSessionPrincipals(sessionID string, principals map[string]string) {
	if sessionID == "" {
		return
	}
	d.auth.mu.Lock()
	defer d.auth.mu.Unlock()
	d.pruneSessionPrincipalsLocked()
	d.apiPrincipals[sessionID] = principals
}

// sessionPrincipals returns a copy of the principals recorded for a session
// and whether GET /api/grants has recorded any for it yet. A recorded empty
// map still counts: the grants route saw no services.
func (d *Dashboard) sessionPrincipals(sessionID string) (map[string]string, bool) {
	if sessionID == "" {
		return nil, false
	}
	d.auth.mu.Lock()
	defer d.auth.mu.Unlock()
	stored, ok := d.apiPrincipals[sessionID]
	if !ok {
		return nil, false
	}
	out := make(map[string]string, len(stored))
	for service, id := range stored {
		out[service] = id
	}
	return out, true
}

// pruneSessionPrincipalsLocked drops the recorded principals of sessions that
// are gone or idle. The caller holds d.auth.mu.
func (d *Dashboard) pruneSessionPrincipalsLocked() {
	now := d.clock.Now()
	for id := range d.apiPrincipals {
		s, live := d.auth.sessions[id]
		if !live || now.Sub(s.lastSeen) > sessionIdle {
			delete(d.apiPrincipals, id)
		}
	}
}

// apiGrantActors reads the identities of one connected service exactly as the
// Tokens page's creation form does: the broker's list, confirmed by a second
// status read so that identities of another principal are never offered.
func (d *Dashboard) apiGrantActors(st tara.Status) []apiActor {
	actors := []apiActor{}
	if st.Principal == nil {
		return actors
	}
	known, err := d.broker.Actors(st.Service)
	if err != nil {
		d.logger.Error("dashboard: cannot read the identities of a service",
			"service", st.Service, "code", string(tara.CodeOf(err)))
		return actors
	}
	after, err := d.broker.Status(st.Service)
	if err != nil {
		d.logger.Error("dashboard: cannot read a service",
			"service", st.Service, "code", string(tara.CodeOf(err)))
		return actors
	}
	if principalID(after) != st.Principal.ID {
		return actors
	}
	for _, a := range known {
		actors = append(actors, apiActor{ID: a.ID, Name: a.Name, Relation: a.Relation})
	}
	return actors
}

// postAPITokens is POST /api/tokens: the Tokens page's creation, answered in
// JSON with the token string once. It validates through tokenGrants and creates
// with the same store call and audit row as the form.
func (d *Dashboard) postAPITokens(w http.ResponseWriter, r *http.Request) {
	var req apiTokenRequest
	if !decodeAPIJSON(w, r, &req, []string{"label", "grants"}, []string{"service", "actor"}) {
		return
	}

	sess, ok := sessionFrom(r.Context())
	if !ok {
		// The session guard runs before this route; refuse rather than trust.
		writeAPIError(w, http.StatusUnauthorized, apiNotLoggedInText)
		return
	}

	// The form names the principal in every grant value. The API names only the
	// service and the actor, so the principal is the one GET /api/grants showed
	// this session; tokenGrants confirms it against a fresh read and refuses a
	// grant whose service has another principal now (or none at all). A session
	// that has not read its grants yet is validated against the principals the
	// services are connected as now, exactly as the Tokens form does.
	principals, recorded := d.sessionPrincipals(sess.id)
	if !recorded {
		principals = make(map[string]string)
		for _, st := range d.broker.Statuses() {
			principals[st.Service] = principalID(st)
		}
	}
	values := make([]string, 0, len(req.Grants))
	for _, g := range req.Grants {
		principal := principals[g.Service]
		if principal == "" {
			// Keep the value well formed so that tokenGrants reports the form's
			// own refusal (unknown service, stale principal or incomplete
			// grant) instead of a malformed split.
			principal = "-"
		}
		values = append(values, strings.Join([]string{g.Service, principal, g.Actor}, grantSeparator))
	}

	grants, problems := d.tokenGrants(values)
	if !validTokenLabel(req.Label) {
		problems = append([]string{labelText}, problems...)
	}
	if len(problems) > 0 {
		writeAPIError(w, http.StatusBadRequest, problems[0])
		return
	}

	token, hash, err := tara.NewAgentToken()
	if err != nil {
		d.logger.Error("dashboard: cannot make an agent token")
		writeAPIError(w, http.StatusInternalServerError, apiInternalText)
		return
	}

	now := d.clock.Now()
	created, err := d.store.CreateToken(req.Label, hash, grants, now.Unix(), &store.AuditRow{
		At:             now.Unix(),
		Kind:           "admin",
		Agent:          adminAgent,
		Tool:           "token-create",
		RequestedActor: req.Label,
		Outcome:        "ok",
	})
	if err != nil {
		d.logger.Error("dashboard: cannot store an agent token")
		writeAPIError(w, http.StatusInternalServerError, tokenNotCreatedText)
		return
	}

	writeAPIJSON(w, http.StatusOK, apiCreatedToken{
		ID:    strconv.FormatInt(created.ID, 10),
		Token: token,
	})
}
