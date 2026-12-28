package dashboard

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The admin login of the dashboard: an in-memory session per logged-in owner,
// a CSRF token for every form, the login throttle, and the two routes that
// start and end a session. The dashboard has no TLS and listens on localhost or
// a Tailscale address, so the admin password is only as safe as that socket.
// Sessions live in this process only: a restart of the daemon logs the owner
// out, which is intended.

const (
	// adminCookieName is the cookie that carries the admin session id.
	adminCookieName = "tb_admin"
	// sessionIdle is how long a session lives without a request.
	sessionIdle = 30 * time.Minute
	// throttleWindow and throttleLimit bound the login attempts: five failures
	// within a minute and the password is not checked at all for a while.
	throttleWindow = 60 * time.Second
	throttleLimit  = 5
	// sessionTokenLen is the number of random bytes in a session id and in a
	// CSRF token.
	sessionTokenLen = 32
)

// Texts the login writes itself. They never carry the password or anything the
// owner typed.
const (
	wrongPasswordText = "Wrong password"
	tooManyText       = "Too many failed attempts. Wait a minute and try again."
)

// adminSession is one logged-in owner: the two secrets the browser holds and
// when the session was last used.
type adminSession struct {
	id       string
	csrf     string
	lastSeen time.Time
}

// sessionInfo is the part of a session a handler may read.
type sessionInfo struct {
	id   string
	csrf string
}

// sessionKey is the context key of the session of the current request.
type sessionKey struct{}

// sessionFrom returns the session of the request behind ctx, if it has one.
func sessionFrom(ctx context.Context) (sessionInfo, bool) {
	s, ok := ctx.Value(sessionKey{}).(sessionInfo)
	return s, ok
}

// loginResult is what one POST /login led to.
type loginResult int

const (
	// loginFailed: the password was checked and did not match.
	loginFailed loginResult = iota
	// loginThrottled: too many failures lately; the password was not checked.
	loginThrottled
	// loginAccepted: a session was started.
	loginAccepted
	// loginNoPassword: no admin password is stored.
	loginNoPassword
)

// adminAuth holds the admin sessions and the login throttle. One mutex guards
// both, so that a login attempt's "read the throttle, check the password,
// record the failure" cannot interleave with another attempt. The clock is read
// under that mutex, never by the handler: a failure is stamped when it was
// decided, not when the request arrived.
type adminAuth struct {
	mu    sync.Mutex
	clock tara.Clock
	check func(hash, password string) bool
	// cred serializes every path that reads the stored password hash or
	// changes it: login from the hash read through the attempt, setup from the
	// insert through the new session, and the change-password page from its
	// session revalidation through the store update and the removal of the
	// other sessions. It is separate from mu, which guards the sessions and
	// the throttle.
	cred sync.Mutex
	// afterHashRead is a test-only pause point between reading the stored hash
	// and starting the login attempt. Production leaves it nil.
	afterHashRead func()
	sessions      map[string]*adminSession
	failures      []time.Time // the times of the recent wrong passwords
}

// newAdminAuth returns an auth store with no sessions and the real password
// check.
func newAdminAuth(clock tara.Clock) *adminAuth {
	return &adminAuth{clock: clock, sessions: make(map[string]*adminSession), check: CheckPassword}
}

// setPasswordCheck replaces the password check; nil restores CheckPassword.
// Tests use it to count the checks without deriving a PBKDF2 key every time.
func (a *adminAuth) setPasswordCheck(fn func(hash, password string) bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if fn == nil {
		a.check = CheckPassword
		return
	}
	a.check = fn
}

// setAfterHashRead installs the test hook of the login paths; nil removes it.
func (a *adminAuth) setAfterHashRead(fn func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.afterHashRead = fn
}

// pauseAfterHashRead runs the test hook of the login paths, if one is set.
func (a *adminAuth) pauseAfterHashRead() {
	a.mu.Lock()
	fn := a.afterHashRead
	a.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// touch returns the session named id and renews it. A session that has not been
// used for longer than sessionIdle is dropped and reported as gone.
func (a *adminAuth) touch(now time.Time, id string) (sessionInfo, bool) {
	if id == "" {
		return sessionInfo{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	s, ok := a.sessions[id]
	if !ok {
		return sessionInfo{}, false
	}
	if now.Sub(s.lastSeen) > sessionIdle {
		delete(a.sessions, id)
		return sessionInfo{}, false
	}
	s.lastSeen = now
	return sessionInfo{id: s.id, csrf: s.csrf}, true
}

// remove forgets the session named id. Logging out an unknown session is not an
// error: the cookie may be stale.
func (a *adminAuth) remove(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.sessions, id)
}

// attempt runs one login: the throttle, then the password, then the failure,
// and only on success a new session. The whole sequence is under the lock, so
// parallel attempts are counted one after another. A throttled attempt does not
// call the password check at all. It returns the time the decision was taken,
// for the audit row and the session: the clock is read again after the check,
// so that a slow check is not backdated.
func (a *adminAuth) attempt(hash, password string) (sessionInfo, loginResult, time.Time, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	res, at := a.verifyLocked(hash, password)
	if res != loginAccepted {
		return sessionInfo{}, res, at, nil
	}
	sess, err := a.startSessionLocked(at)
	if err != nil {
		return sessionInfo{}, loginFailed, at, err
	}
	return sess, loginAccepted, at, nil
}

// verify runs the throttle and the password check exactly like a login, but
// starts no session. The change-password page uses it to check the current
// password; loginAccepted then means the password matched.
func (a *adminAuth) verify(hash, password string) (loginResult, time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.verifyLocked(hash, password)
}

// verifyLocked is verify with the lock already held. A throttled attempt does
// not call the password check; a wrong password is added to the failures.
func (a *adminAuth) verifyLocked(hash, password string) (loginResult, time.Time) {
	now := a.clock.Now()
	a.pruneLocked(now)
	if len(a.failures) >= throttleLimit {
		return loginThrottled, now
	}
	if !a.check(hash, password) {
		at := a.clock.Now()
		a.failures = append(a.failures, at)
		return loginFailed, at
	}
	return loginAccepted, a.clock.Now()
}

// open starts a session without checking a password: the first-run setup has
// just stored the password it was given, and the owner should not be asked for
// it twice.
func (a *adminAuth) open() (sessionInfo, time.Time, error) {
	return a.openAt(a.clock.Now())
}

// openAt starts a session stamped at at, the moment the password check decided.
func (a *adminAuth) openAt(at time.Time) (sessionInfo, time.Time, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	sess, err := a.startSessionLocked(at)
	if err != nil {
		return sessionInfo{}, at, err
	}
	return sess, at, nil
}

// startSessionLocked creates one session stamped at at and drops the expired
// ones. The caller holds a.mu.
func (a *adminAuth) startSessionLocked(at time.Time) (sessionInfo, error) {
	id, err := randomToken()
	if err != nil {
		return sessionInfo{}, err
	}
	csrf, err := randomToken()
	if err != nil {
		return sessionInfo{}, err
	}
	s := &adminSession{id: id, csrf: csrf, lastSeen: at}
	a.dropExpiredLocked(at)
	a.sessions[id] = s
	return sessionInfo{id: id, csrf: csrf}, nil
}

// removeOthers forgets every session except the one named keep: after the
// password changed, sessions that were opened with the old password must not
// outlive it. The owner's own session stays.
func (a *adminAuth) removeOthers(keep string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id := range a.sessions {
		if id != keep {
			delete(a.sessions, id)
		}
	}
}

// pruneLocked drops the failures that are older than the throttle window.
func (a *adminAuth) pruneLocked(now time.Time) {
	kept := a.failures[:0]
	for _, at := range a.failures {
		if now.Sub(at) <= throttleWindow {
			kept = append(kept, at)
		}
	}
	a.failures = kept
}

// dropExpiredLocked forgets the sessions nobody is using any more. A session is
// only checked when a request brings its cookie, so one the owner abandons is
// never looked at again: without this sweep it would sit in the map until the
// process ends.
func (a *adminAuth) dropExpiredLocked(now time.Time) {
	for id, s := range a.sessions {
		if now.Sub(s.lastSeen) > sessionIdle {
			delete(a.sessions, id)
		}
	}
}

// randomToken returns 32 random bytes in base64url: the shape of a session id
// and of a CSRF token.
func randomToken() (string, error) {
	b := make([]byte, sessionTokenLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// withSession attaches the session a request brings and refuses every request
// that needs one and has none. Every request that carries a live session renews
// it, the exempt ones included: a stylesheet fetched by a logged-in browser is
// still the owner at work. What the exemption decides is only whether a missing
// session is a refusal.
func (d *Dashboard) withSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, ok := d.auth.touch(d.clock.Now(), sessionCookie(r))
		if !ok && !sessionExempt(r) {
			redirect(w, "/login")
			return
		}
		ctx := r.Context()
		if ok {
			ctx = context.WithValue(ctx, sessionKey{}, sess)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// sessionExempt reports whether a request reaches the mux without a session.
// Only three things do: the login form, the login POST itself (there is no
// session yet) and the static files (a stylesheet is no state).
func sessionExempt(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet:
		return r.URL.Path == "/login" || r.URL.Path == "/setup" || strings.HasPrefix(r.URL.Path, "/static/")
	case http.MethodPost:
		return r.URL.Path == "/login" || r.URL.Path == "/setup"
	default:
		return false
	}
}

// sessionCookie returns the value of the session cookie, or "" when the request
// carries none.
func sessionCookie(r *http.Request) string {
	c, err := r.Cookie(adminCookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// withCSRF refuses a POST that does not carry the CSRF token of its session.
// The login and setup POSTs are exempt: they have no session to take a token
// from, and the origin guard of E6-T2 already refuses a form from another site.
func (d *Dashboard) withCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path != "/login" && r.URL.Path != "/setup" {
			sess, ok := sessionFrom(r.Context())
			if !ok {
				// The session guard runs before this one, so this is a route
				// outside the chain. Refuse rather than trust.
				writeText(w, http.StatusForbidden, forbiddenText)
				return
			}
			got := r.PostFormValue("csrf")
			if subtle.ConstantTimeCompare([]byte(got), []byte(sess.csrf)) != 1 {
				writeText(w, http.StatusForbidden, forbiddenText)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// loginPage is what login.html renders.
type loginPage struct {
	// Error is the sentence shown above the form: "Wrong password" or the
	// throttle's message. It is written by us and never quotes what was typed.
	Error string
}

// getLogin shows the login form. It changes nothing: the form asks for the
// password, and only its POST does anything.
func (d *Dashboard) getLogin(w http.ResponseWriter, r *http.Request) {
	d.render(w, r, http.StatusOK, "login", loginPage{})
}

// errAdminHashUnavailable marks a login that could not read the stored admin
// password hash. No password was checked and no session or audit row exists.
var errAdminHashUnavailable = errors.New("admin password hash unavailable")

// errUnlockUnavailable marks an unlock answer that did not verify the password
// and therefore must not open a session.
var errUnlockUnavailable = errors.New("broker unlock unavailable")

// loginTry is what one d.tryLogin led to. On loginFailed and loginAccepted the
// audit row is already written and at is the moment the decision was taken.
type loginTry struct {
	sess        sessionInfo
	result      loginResult
	at          time.Time
	waitSeconds int
	err         error
}

// tryLogin runs one admin login attempt for both the form and the JSON route:
// it holds auth.cred from the hash read until the attempt ends and calls the
// daemon's one unlock function. The caller only writes its own answer.
func (d *Dashboard) tryLogin(password string) loginTry {
	// The password is read by the caller before it reaches here: everything
	// after that is slow, and the throttle must measure when the owner tried,
	// not how long the store took to answer.
	d.auth.cred.Lock()
	defer d.auth.cred.Unlock()
	if _, err := d.store.AdminHash(); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return loginTry{result: loginNoPassword, at: d.clock.Now()}
		}
		d.logger.Error("dashboard: cannot read the admin password", "error", err)
		return loginTry{err: errAdminHashUnavailable}
	}

	d.auth.pauseAfterHashRead()
	res := d.lock.Unlock(password)
	if res.Err != nil {
		d.logger.Error("dashboard: cannot unlock the broker")
	}
	switch res.Status {
	case store.UnlockWait:
		return loginTry{result: loginThrottled, at: res.At, waitSeconds: res.WaitSeconds}
	case store.UnlockWrongPassword:
		d.auditLogin(res.At, "denied")
		return loginTry{result: loginFailed, at: res.At}
	case store.UnlockNoPassword:
		return loginTry{result: loginNoPassword, at: res.At}
	case store.UnlockUnlocked, store.UnlockRecoveryNeeded:
		if !res.Verified {
			d.logger.Error("dashboard: unlock did not verify the password")
			return loginTry{at: res.At, err: errUnlockUnavailable}
		}
		sess, _, err := d.auth.openAt(res.At)
		if err != nil {
			d.logger.Error("dashboard: cannot start an admin session", "error", err)
			return loginTry{at: res.At, err: err}
		}
		d.auditLogin(res.At, "ok")
		return loginTry{sess: sess, result: loginAccepted, at: res.At}
	default:
		return loginTry{result: loginFailed, at: res.At}
	}
}

// postLogin checks the admin password and starts a session, or explains why not.
// The audit gets one "admin" row for the attempt: an outcome of "ok" for the
// login and "denied" for a wrong password. A throttled request never checked a
// password, so it is audited as neither: nothing was authenticated.
func (d *Dashboard) postLogin(w http.ResponseWriter, r *http.Request) {
	res := d.tryLogin(r.PostFormValue("password"))
	if res.err != nil {
		if errors.Is(res.err, errAdminHashUnavailable) || errors.Is(res.err, errUnlockUnavailable) {
			writeText(w, http.StatusServiceUnavailable, storageFailureText)
			return
		}
		writeText(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}

	switch res.result {
	case loginThrottled:
		d.render(w, r, http.StatusTooManyRequests, "login", loginPage{Error: tooManyText})
	case loginFailed:
		d.render(w, r, http.StatusUnauthorized, "login", loginPage{Error: wrongPasswordText})
	case loginNoPassword:
		redirect(w, "/setup")
	default:
		setSessionCookie(w, res.sess.id)
		redirect(w, "/")
	}
}

// postLogout forgets the session, clears the cookie and sends the owner to the
// login page.
func (d *Dashboard) postLogout(w http.ResponseWriter, r *http.Request) {
	if sess, ok := sessionFrom(r.Context()); ok {
		d.auth.remove(sess.id)
	}
	clearSessionCookie(w)
	redirect(w, "/login")
}

// auditLogin records one login attempt. A store that cannot take the row is
// logged: the owner's login already succeeded or already failed, and throwing
// the answer away would not help.
func (d *Dashboard) auditLogin(now time.Time, outcome string) {
	err := d.store.AuditEvent(store.AuditRow{
		At:      now.Unix(),
		Kind:    "admin",
		Agent:   "admin",
		Tool:    "login",
		Outcome: outcome,
	})
	if err != nil {
		d.logger.Error("dashboard: cannot write the audit row", "tool", "login", "error", err)
	}
}

// setSessionCookie hands the browser the session id. There is no Max-Age: a
// cookie without one dies with the browser, and the session dies with this
// process. SameSite=Strict keeps the cookie off every cross-site request, and
// HttpOnly keeps it from any script.
func setSessionCookie(w http.ResponseWriter, id string) {
	http.SetCookie(w, &http.Cookie{
		Name:     adminCookieName,
		Value:    id,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

// clearSessionCookie overwrites the session cookie with one that has already
// expired, in the same attributes as setSessionCookie: a browser ignores a
// clearing cookie whose attributes differ from the one it holds.
func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     adminCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
}

// redirect answers with a 303 to path: after a POST that changed something the
// browser fetches the next page with a GET, so a reload repeats nothing.
func redirect(w http.ResponseWriter, path string) {
	w.Header().Set("Location", path)
	w.WriteHeader(http.StatusSeeOther)
}
