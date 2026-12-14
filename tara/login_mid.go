package tara

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

// TARA's Mobile-ID endpoints. The init request sends the prompt to the phone;
// the poll asks what became of it.
const (
	midInitPath = "/auth/mid/init"
	midPollPath = "/auth/mid/poll"
)

// midExchange is the Mobile-ID poll exchange: the page that started it is the
// referer a poll must name, and the status arrives in "name".
func midExchange(base string) pollExchange {
	return pollExchange{
		path:       midPollPath,
		referer:    base + midInitPath,
		nameStatus: true,
	}
}

// initMID starts the Mobile-ID exchange on TARA's login page: TARA sends the
// prompt to the phone and renders the control code the phone's SIM shows as
// well. It returns the CSRF token to use from now on, which is a fresh one when
// the answer rendered one.
//
// The phone number and the personal code are read from opt and written into
// this one form; they are never read back out of the answer, kept in the
// attempt, logged or put into the view.
func (l *loginRun) initMID(ctx context.Context, csrf string, opt LoginOptions) (string, bool) {
	base := l.taraBase()
	form := url.Values{
		"_csrf":            {csrf},
		"telephone_number": {opt.Phone},
		"id_code":          {opt.IDCode},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		base+midInitPath, strings.NewReader(form.Encode()))
	if err != nil {
		l.fail(loginMsgNotUnderstood)
		return "", false
	}
	ajaxHeaders(req, base, base+"/auth/init")
	ans, ok := l.send(req)
	if !ok {
		return "", false
	}
	if ans.status >= http.StatusBadRequest {
		l.fail(loginMsgNotUnderstood)
		return "", false
	}

	// The control code is the only part of the answer the human needs, and an
	// exchange without one is not one a human can compare with the phone.
	code := controlCode(ans.body)
	if code == "" {
		l.fail(loginMsgNotUnderstood)
		return "", false
	}
	l.c.loginUpdate(l.s, l.a, func() { l.a.view.ControlCode = code })
	// A page may render a fresh token; from here on the new one is the one
	// TARA's accept endpoint will believe.
	if fresh := extractCSRF(ans.body); fresh != "" {
		csrf = fresh
	}
	return csrf, true
}

// controlCode returns the four-digit control code TARA renders on its Mobile-ID
// page, or "" when the page shows none. A capture that continues in another
// digit belongs to a longer number, not to a control code: the page may name the
// personal code before the control code, and a word the pattern matches may be
// part of a longer word. Such a capture is skipped.
func controlCode(body []byte) string {
	for _, m := range controlCodeRe.FindAllSubmatchIndex(body, -1) {
		if len(m) < 4 || m[2] < 0 || m[3] < 0 {
			continue
		}
		if end := m[3]; end < len(body) && body[end] >= '0' && body[end] <= '9' {
			continue
		}
		return string(body[m[2]:m[3]])
	}
	return ""
}

// pollMID asks TARA what became of the Mobile-ID prompt until the attempt ends.
func (l *loginRun) pollMID(ctx context.Context, csrf string) {
	l.pollUntil(ctx, csrf, midExchange(l.taraBase()))
}
