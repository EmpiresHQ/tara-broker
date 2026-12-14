package tara

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
)

// finishLogin completes the login TARA reported COMPLETED: it accepts the login
// on TARA's side, walks the chain back to the service, proves the session works
// and publishes it. Every request goes through l.do, so the allowed hosts and
// the attempt's deadline bind the accept step as well.
func (l *loginRun) finishLogin(ctx context.Context, csrf string) {
	if ctx == nil || csrf == "" {
		l.fail(loginMsgNotUnderstood)
		return
	}

	final, ans, ok := l.accept(ctx, csrf)
	if !ok {
		return
	}
	if !l.onServiceOrigin(final, ans) {
		l.fail(loginMsgNotCompleted)
		return
	}

	// Only the service's own cookies belong to the session it will carry: the
	// ones TARA and GovSSO handed out during the chain stay with the login.
	l.jar.KeepOnly(hostOf(l.s.def.Origin()))
	sess := newSession(0, DefaultUserAgent, l.jar.Snapshot(), l.c.opts.Transport,
		l.c.clock.Now, l.c.opts.AllowInsecureHTTP)

	// The chain may have ended after the deadline: a late landing answer is not
	// a reason to send the plugin's proof requests any more.
	if !l.c.clock.Now().Before(l.deadline) {
		l.fail(loginMsgNotCompleted)
		return
	}

	// The plugin proves the session is authenticated here, so the proof cannot
	// take longer than one portal request, nor outlive the attempt.
	cctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	principal, exp, err := l.s.def.CompleteLogin(cctx, &client{sess: sess, def: l.s.def})
	if err != nil {
		l.fail(loginMsgNotCompleted)
		return
	}
	now := l.c.clock.Now()
	if !now.Before(l.deadline) || !exp.After(now.Add(RefreshReserve)) {
		// A session that is already inside the reserve, or one that arrived too
		// late, is not one the core can work with.
		l.fail(loginMsgNotCompleted)
		return
	}
	sess.setExpiry(exp, now)
	sess.refreshedAt = now

	l.publish(sess, principal, exp, now)
	l.s.signal()
}

// accept posts the CSRF token to TARA's accept endpoint and follows the chain
// it starts back to the service. TARA may answer with a page that renders a
// fresh token; that one is posted once more, and only then is the chain
// followed.
func (l *loginRun) accept(ctx context.Context, csrf string) (*url.URL, *loginAnswer, bool) {
	target := l.taraBase() + "/auth/accept"
	ans, ok := l.postAccept(ctx, target, csrf)
	if !ok {
		return nil, nil, false
	}
	if ans.status >= http.StatusBadRequest {
		l.fail(loginMsgNotCompleted)
		return nil, nil, false
	}
	if fresh := freshCSRF(ans, csrf); fresh != "" {
		ans, ok = l.postAccept(ctx, target, fresh)
		if !ok {
			return nil, nil, false
		}
		if ans.status >= http.StatusBadRequest {
			l.fail(loginMsgNotCompleted)
			return nil, nil, false
		}
	}
	return l.followFrom(ctx, target, ans)
}

// postAccept sends one accept request, with the headers TARA's AJAX endpoints
// require.
func (l *loginRun) postAccept(ctx context.Context, target, csrf string) (*loginAnswer, bool) {
	form := url.Values{"_csrf": {csrf}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		l.fail(loginMsgNotUnderstood)
		return nil, false
	}
	ajaxHeaders(req, l.taraBase(), l.taraBase()+"/auth/init")
	return l.send(req)
}

// freshCSRF returns the token a successful accept answer renders, when it is not
// the one that was sent: TARA answers a stale token with a fresh page instead of
// a redirect.
func freshCSRF(ans *loginAnswer, sent string) string {
	if ans == nil || ans.status < 200 || ans.status >= 300 {
		return ""
	}
	fresh := extractCSRF(ans.body)
	if fresh == "" || fresh == sent {
		return ""
	}
	return fresh
}

// followFrom continues the login chain at the Location of ans, or ends it where
// ans stands when it is not a redirect.
func (l *loginRun) followFrom(ctx context.Context, from string, ans *loginAnswer) (*url.URL, *loginAnswer, bool) {
	at, err := url.Parse(from)
	if err != nil || at.Scheme == "" || at.Host == "" {
		l.fail(loginMsgUnreachable)
		return nil, nil, false
	}
	if ans == nil {
		l.fail(loginMsgUnreachable)
		return nil, nil, false
	}
	if ans.status < 300 || ans.status >= 400 {
		return at, ans, true
	}
	location := ans.header.Get("Location")
	if location == "" {
		l.fail(loginMsgUnreachable)
		return nil, nil, false
	}
	next, err := at.Parse(location)
	if err != nil {
		l.fail(loginMsgUnreachable)
		return nil, nil, false
	}
	return l.follow(ctx, next.String())
}

// onServiceOrigin reports whether the chain ended on the service's own host with
// an answer that is not a failure.
func (l *loginRun) onServiceOrigin(at *url.URL, ans *loginAnswer) bool {
	if at == nil || ans == nil || at.Hostname() == "" {
		return false
	}
	if !strings.EqualFold(at.Hostname(), hostOf(l.s.def.Origin())) {
		return false
	}
	return ans.status < http.StatusBadRequest
}

// publish stores the completed session and makes the service connected. The
// whole of it runs inside loginUpdate, so a replaced or cancelled attempt, a
// disabled service and a daemon that is shutting down store nothing; and the
// store write happens before the memory changes, so a failure leaves the
// service where it was.
func (l *loginRun) publish(sess *session, principal Actor, exp, now time.Time) {
	s := l.s
	// The plugin's own strings are read before the mutex is taken: a plugin
	// method is never called under it, and the call itself may take long enough
	// for the attempt to expire.
	name := s.def.Name()

	l.c.loginUpdate(s, l.a, func() {
		// The clock is read once more here: the checks before took time, and a
		// session past the deadline or inside the refresh reserve is not one the
		// core can work with.
		fresh := l.c.clock.Now()
		if !fresh.Before(l.deadline) || !exp.After(fresh.Add(RefreshReserve)) {
			l.a.view.State = loginStateFailed
			l.a.view.Error = loginMsgNotCompleted
			s.state = StateNotConnected
			return
		}
		if err := l.c.opts.Store.SaveLogin(
			store.Principal{ID: principal.ID, Name: principal.Name},
			store.Session{
				Service:        name,
				UserAgent:      sess.userAgent,
				Cookies:        sess.jar.Snapshot(),
				ExpiresAt:      sess.expiresAt.Unix(),
				RefreshedAt:    now.Unix(),
				CreatedAt:      now.Unix(),
				UnsettledSince: 0,
			}); err != nil {
			l.a.view.State = loginStateFailed
			l.a.view.Error = loginMsgNotSaved
			s.state = StateNotConnected
			return
		}

		s.gen++
		sess.gen = s.gen
		s.sess = sess
		sess.jar.ClearDirty()
		s.principal = &principal
		s.state = StateConnected
		s.reason = ""
		s.lastErr = ""
		s.needDiscover = true
		s.refreshRetryAt = time.Time{}
		s.refreshBackoff = 0
		s.recoverRetryAt = time.Time{}
		s.recoverBackoff = 0
		s.expiryDirty = false
		s.cookiesDirty = false
		s.unsettledDirty = false
		s.persistRetryAt = time.Time{}
		l.a.view.State = loginStateDone
	})
}
