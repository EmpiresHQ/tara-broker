package eesti

import (
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// openEestiCoreAt opens the real core on a temporary or reopened state
// directory with the offline eesti fixture. The caller closes both.
func openEestiCoreAt(t *testing.T, f *eestiFake, svc *Service, dir string) (*tara.Core, *store.Store) {
	t.Helper()
	if f == nil || svc == nil {
		t.Fatal("openEestiCoreAt needs a fake and the service")
	}
	if dir == "" {
		t.Fatal("openEestiCoreAt needs a state directory")
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open returned an error: %v", err)
	}
	c, err := tara.New(tara.Options{
		Store:      st,
		Services:   []tara.Service{svc},
		Clock:      f.clock,
		Transport:  f.Transport(),
		TARABase:   fakeEestiTARAOrigin,
		GovSSOHost: fakeEestiGovSSOHost,
		Policies:   map[string]tara.Policy{svc.Name(): svc.Manifest().Policy},
	})
	if err != nil {
		_ = st.Close()
		t.Fatalf("tara.New returned an error with code %q", tara.CodeOf(err))
	}
	if err := c.Start(); err != nil {
		c.Close()
		_ = st.Close()
		t.Fatalf("Start returned an error with code %q", tara.CodeOf(err))
	}
	if err := c.Enable(svc.Name(), "admin"); err != nil {
		c.Close()
		_ = st.Close()
		t.Fatalf("Enable returned an error with code %q", tara.CodeOf(err))
	}
	return c, st
}

// eestiStatusNow reads the eesti status and fails with the error code only.
func eestiStatusNow(t *testing.T, broker tara.Broker, what string) tara.Status {
	t.Helper()
	if broker == nil {
		t.Fatal("eestiStatusNow needs a broker")
	}
	if what == "" {
		t.Fatal("eestiStatusNow needs a description")
	}
	st, err := broker.Status("eesti")
	if err != nil {
		t.Fatalf("%s: Status returned an error with code %q", what, tara.CodeOf(err))
	}
	return st
}

// eestiOffer returns the advertised offer of one login method.
func eestiOffer(t *testing.T, broker tara.Broker, method tara.LoginMethod) authn.Offer {
	t.Helper()
	if broker == nil {
		t.Fatal("eestiOffer needs a broker")
	}
	if method == "" {
		t.Fatal("eestiOffer needs a login method")
	}
	st := eestiStatusNow(t, broker, "offer lookup")
	for _, offer := range st.Offers {
		if offer.Binding == "govsso" && offer.Method == method {
			return offer
		}
	}
	t.Fatalf("the eesti service does not offer login method %q", method)
	return authn.Offer{}
}

// requireEestiPending waits until the injected clock holds a timer for the
// exact due instant, so a test never advances the clock before the worker
// registered its next wait.
func requireEestiPending(t *testing.T, clock *fakeportal.FakeClock, due time.Time) {
	t.Helper()
	if clock == nil {
		t.Fatal("requireEestiPending needs a clock")
	}
	if due.IsZero() {
		t.Fatal("requireEestiPending needs a due instant")
	}
	fakeportal.Eventually(t, func() bool {
		for _, at := range clock.PendingDeadlines() {
			if at.Equal(due) {
				return true
			}
		}
		return false
	})
}

// storedCookieValues returns the stored cookie values by name for one service.
// Callers compare values and never print them.
func storedCookieValues(t *testing.T, st *store.Store, service string) map[string]string {
	t.Helper()
	if st == nil {
		t.Fatal("storedCookieValues needs a store")
	}
	if service == "" {
		t.Fatal("storedCookieValues needs a service")
	}
	row, err := st.LoadSession(service)
	if err != nil {
		t.Fatalf("LoadSession returned an error: %v", err)
	}
	out := make(map[string]string)
	for _, c := range row.Cookies {
		out[c.Name] = c.Value
	}
	return out
}

// requireStoredCookies asserts the stored session holds both declared cookies
// with the expected synthetic values. Failure messages never print a value.
func requireStoredCookies(t *testing.T, what string, st *store.Store, wantJWT, wantTimur string) {
	t.Helper()
	if what == "" {
		t.Fatal("requireStoredCookies needs a description")
	}
	if wantJWT == "" || wantTimur == "" {
		t.Fatal("requireStoredCookies needs the expected cookie values")
	}
	values := storedCookieValues(t, st, "eesti")
	if len(values) != 2 {
		t.Fatalf("%s: stored session holds %d cookie(s), want exactly the two declared session cookies", what, len(values))
	}
	if got, ok := values[jwtCookie]; !ok || got != wantJWT {
		t.Fatalf("%s: stored JWTTOKEN does not match the expected rotated value", what)
	}
	if got, ok := values[sessionCookie]; !ok || got != wantTimur {
		t.Fatalf("%s: stored /timur SESSION does not match the expected value", what)
	}
}

// requireStoredCookieScopes asserts the stored session keeps each declared
// cookie on its exact measured path, independently of production constants.
func requireStoredCookieScopes(t *testing.T, what string, st *store.Store) {
	t.Helper()
	if what == "" {
		t.Fatal("requireStoredCookieScopes needs a description")
	}
	if st == nil {
		t.Fatal("requireStoredCookieScopes needs a store")
	}
	row, err := st.LoadSession("eesti")
	if err != nil {
		t.Fatalf("%s: LoadSession returned an error: %v", what, err)
	}
	want := []struct{ name, path string }{
		{name: "JWTTOKEN", path: "/"},
		{name: "SESSION", path: "/timur"},
	}
	for _, expected := range want {
		found := false
		for _, c := range row.Cookies {
			if c.Name != expected.name {
				continue
			}
			if found {
				t.Fatalf("%s: stored session holds duplicate %q cookies", what, expected.name)
			}
			found = true
			if c.Path != expected.path {
				t.Fatalf("%s: stored cookie %q path is %q, want %q",
					what, expected.name, c.Path, expected.path)
			}
		}
		if !found {
			t.Fatalf("%s: stored session has no %q cookie", what, expected.name)
		}
	}
}

// TestRecoveryAfterJWTChange proves that an extension that rotated the JWT
// cookie and then failed its verification is persisted as a coherent pair:
// after a restart recovery sends the rotated JWTTOKEN together with the /timur
// SESSION cookie. It also proves the citizen guard refuses a company session
// after restart without reading any portal data route and that the measured
// expired userinfo response ends the session.
func TestRecoveryAfterJWTChange(t *testing.T) {
	f := newEestiFake(t)
	svc := New(Options{Origin: f.origin})
	dir := filepath.Join(t.TempDir(), "state")

	var c *tara.Core
	var st *store.Store
	t.Cleanup(func() {
		if c != nil {
			c.Close()
			c = nil
		}
		if st != nil {
			_ = st.Close()
			st = nil
		}
	})

	c, st = openEestiCoreAt(t, f, svc, dir)
	offer := eestiOffer(t, c, tara.LoginSmartIDQR)
	eestiLogin(t, f, c, offer)

	initialStatus := eestiStatusNow(t, c, "after login")
	requireEestiIdentity(t, "after login", initialStatus, "SELF")
	if initialStatus.ExpiryBasis != "reported" {
		t.Fatalf("the login expiry basis is %q, want reported", initialStatus.ExpiryBasis)
	}
	if !initialStatus.ExpiresAt.Equal(initialStatus.RefreshedAt.Add(fakeEestiGovssoTTL)) {
		t.Fatal("the login expiry is not the earlier of the two userinfo expiries")
	}
	initialJWT := f.latestJWTValue()
	initialTimur := f.latestTimurValue()
	if initialJWT == "" || initialTimur == "" {
		t.Fatal("the login did not set both declared session cookies")
	}
	requireStoredCookies(t, "after login", st, initialJWT, initialTimur)
	requireStoredCookieScopes(t, "after login", st)
	userinfos := f.requestsTo(f.origin, http.MethodGet, fakeEestiUserinfoPath)
	if len(userinfos) != 1 {
		t.Fatalf("login made %d userinfo request(s), want 1", len(userinfos))
	}
	requireEestiBothCookies(t, "the login proof request", userinfos[0], initialJWT, initialTimur)

	// Advance to the scheduled Renew moment with one post-extend userinfo
	// failure: the extension rotates the JWT cookie, then its verification
	// fails and the core confirms the session without extending the bound.
	due := initialStatus.ExpiresAt.Add(-tara.RefreshMargin)
	if !due.After(f.clock.Now()) {
		t.Fatal("the fixture's renewal due time is not in the future")
	}
	requireEestiPending(t, f.clock, due)
	f.FailNextUserinfo(t, http.StatusBadGateway, 1)
	f.clock.Advance(due.Sub(f.clock.Now()))

	fakeportal.Eventually(t, func() bool {
		s, err := c.Status("eesti")
		if err != nil || s.LastError != tara.CodeUpstream {
			return false
		}
		return f.countOriginMethodPath(f.origin, http.MethodGet, fakeEestiExtendPath) == 1 &&
			f.countOriginMethodPath(f.origin, http.MethodGet, fakeEestiUserinfoPath) == 3
	})
	fakeportal.Eventually(t, func() bool {
		values := storedCookieValuesNoFatal(st, "eesti")
		return values != nil &&
			values[jwtCookie] == f.latestJWTValue() &&
			values[sessionCookie] == f.latestTimurValue()
	})

	rotatedJWT := f.latestJWTValue()
	if rotatedJWT == "" || rotatedJWT == initialJWT {
		t.Fatal("the extend request did not rotate the JWTTOKEN cookie")
	}
	if got := f.latestTimurValue(); got != initialTimur {
		t.Fatal("the extension did not keep the /timur SESSION cookie")
	}
	partial := eestiStatusNow(t, c, "after the partial refresh failure")
	requireEestiIdentity(t, "after the partial refresh failure", partial, "SELF")
	if partial.LastError != tara.CodeUpstream {
		t.Fatalf("last error after the partial refresh failure is %q, want %q",
			partial.LastError, tara.CodeUpstream)
	}
	if !partial.RefreshedAt.Equal(initialStatus.RefreshedAt) {
		t.Fatal("the failed refresh advanced the success time")
	}
	if !partial.ExpiresAt.Equal(initialStatus.ExpiresAt) {
		t.Fatal("the failed refresh changed the previous usable bound")
	}
	if partial.ExpiryBasis != "reported" {
		t.Fatalf("the expiry basis after the failed refresh is %q, want reported", partial.ExpiryBasis)
	}
	extendReqs := f.requestsTo(f.origin, http.MethodGet, fakeEestiExtendPath)
	if len(extendReqs) != 1 {
		t.Fatalf("the partial refresh made %d extend request(s), want 1", len(extendReqs))
	}
	requireEestiBothCookies(t, "the extend request", extendReqs[0], initialJWT, initialTimur)
	userinfos = f.requestsTo(f.origin, http.MethodGet, fakeEestiUserinfoPath)
	if len(userinfos) != 3 {
		t.Fatalf("the partial refresh made %d userinfo request(s) in total, want 3", len(userinfos))
	}
	requireEestiBothCookies(t, "the failed post-extend userinfo request", userinfos[1], rotatedJWT, initialTimur)
	requireEestiBothCookies(t, "the confirming session check", userinfos[2], rotatedJWT, initialTimur)
	requireStoredCookies(t, "after the partial refresh failure", st, rotatedJWT, initialTimur)
	requireStoredCookieScopes(t, "after the partial refresh failure", st)

	c.Close()
	c = nil
	if err := st.Close(); err != nil {
		t.Fatalf("closing the store returned an error: %v", err)
	}
	st = nil

	recoveryMark := len(f.Requests())
	c, st = openEestiCoreAt(t, f, svc, dir)
	fakeportal.Eventually(t, func() bool {
		s, err := c.Status("eesti")
		return err == nil && s.State == tara.StateConnected
	})

	recovered := eestiStatusNow(t, c, "after restart")
	requireEestiIdentity(t, "after restart", recovered, "")
	if recovered.ExpiryBasis != "reported" {
		t.Fatalf("the recovered expiry basis is %q, want reported", recovered.ExpiryBasis)
	}
	if !recovered.ExpiresAt.After(f.clock.Now()) {
		t.Fatal("the recovered session has no future expiry")
	}

	post := f.Requests()[recoveryMark:]
	var recoveryCheck *eestiRecordedRequest
	for i := range post {
		rec := post[i]
		if rec.Origin != f.origin {
			continue
		}
		values := eestiCookieValues(rec)
		if val, ok := values[jwtCookie]; ok && val == initialJWT {
			t.Fatal("a request after restart carried the stale pre-rotation JWTTOKEN")
		}
		if rec.Method == http.MethodGet && rec.Path == fakeEestiUserinfoPath {
			copied := rec
			recoveryCheck = &copied
		}
	}
	if recoveryCheck == nil {
		t.Fatal("recovery made no userinfo session check")
	}
	requireEestiBothCookies(t, "the recovery session check", *recoveryCheck, rotatedJWT, initialTimur)
	requireStoredCookies(t, "after recovery", st, rotatedJWT, initialTimur)
	requireStoredCookieScopes(t, "after recovery", st)

	// The citizen guard still refuses a company session after restart before
	// any portal data route is touched, and the session stays connected.
	f.SetUserinfoMode(t, "business")
	guardMark := len(f.Requests())
	result, subject, err, ran := eestiRunTool(t, c, svc, "person", `{}`)
	if err == nil {
		t.Fatal("the person tool accepted a company session after restart")
	}
	if tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("the company refusal after restart gave code %q, want %q",
			tara.CodeOf(err), tara.CodeBadRequest)
	}
	if err.Error() != eestiCompanyRefusalText {
		t.Fatal("the company refusal after restart did not give the fixed refusal message")
	}
	if result != nil {
		t.Fatal("the company refusal after restart returned a result")
	}
	if !ran {
		t.Fatal("the company refusal after restart did not reach the guarded handler")
	}
	if subject.ID != testSubjectCode {
		t.Fatal("the company refusal after restart was not for the verified identity")
	}
	guardReqs := f.Requests()[guardMark:]
	if len(guardReqs) != 1 {
		t.Fatalf("the company refusal after restart made %d portal request(s), want 1", len(guardReqs))
	}
	if guardReqs[0].Origin != f.origin || guardReqs[0].Method != http.MethodGet ||
		guardReqs[0].Path != fakeEestiUserinfoPath {
		t.Fatal("the company session after restart read a portal route other than userinfo")
	}
	requireEestiBothCookies(t, "the post-restart company refusal request", guardReqs[0], rotatedJWT, initialTimur)
	if s := eestiStatusNow(t, c, "after the company refusal"); s.State != tara.StateConnected {
		t.Fatalf("the company refusal left the service in state %q, want connected", s.State)
	}

	f.SetUserinfoMode(t, "citizen")
	result, subject, err, ran = eestiRunTool(t, c, svc, "whoami", `{}`)
	if err != nil {
		t.Fatalf("whoami after the company refusal returned an error with code %q", tara.CodeOf(err))
	}
	if !ran {
		t.Fatal("whoami after the company refusal succeeded without running its handler")
	}
	if subject.ID != testSubjectCode {
		t.Fatal("whoami after the company refusal acted as a different subject")
	}
	got, ok := result.(whoamiResult)
	if !ok {
		t.Fatal("whoami after the company refusal did not return its fixed result type")
	}
	if got.PersonalCode != testSubjectCode || got.Name != testSubjectName {
		t.Fatal("whoami after the company refusal returned a different identity")
	}

	// The measured expired userinfo response ends the session through the
	// normal session check and still reads no data route.
	f.SetUserinfoMode(t, "expired")
	expiredMark := len(f.Requests())
	result, subject, err, ran = eestiRunTool(t, c, svc, "person", `{}`)
	if err == nil {
		t.Fatal("the person tool accepted an expired session")
	}
	if tara.CodeOf(err) != tara.CodeNotConnected {
		t.Fatalf("the expired response gave code %q, want %q", tara.CodeOf(err), tara.CodeNotConnected)
	}
	if err.Error() != "not_connected: session expired" {
		t.Fatal("the expired response did not give the fixed expired message")
	}
	if result != nil {
		t.Fatal("the expired response returned a result")
	}
	if !ran {
		t.Fatal("the expired response did not reach the guarded handler")
	}
	if subject.ID != testSubjectCode {
		t.Fatal("the expired response did not belong to the verified identity")
	}
	expiredReqs := f.Requests()[expiredMark:]
	if len(expiredReqs) != 2 {
		t.Fatalf("the expired response made %d portal request(s), want the tool check and one liveness check", len(expiredReqs))
	}
	for _, rec := range expiredReqs {
		if rec.Origin != f.origin || rec.Method != http.MethodGet || rec.Path != fakeEestiUserinfoPath {
			t.Fatal("the expired session read a portal route other than userinfo")
		}
		requireEestiBothCookies(t, "the expired session check", rec, rotatedJWT, initialTimur)
	}
	afterExpiry := eestiStatusNow(t, c, "after the expired response")
	if afterExpiry.State != tara.StateNotConnected {
		t.Fatalf("state after the expired response is %q, want not_connected", afterExpiry.State)
	}
	if afterExpiry.Reason != "expired" {
		t.Fatalf("reason after the expired response is %q, want expired", afterExpiry.Reason)
	}
	if _, err := st.LoadSession("eesti"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("the expired session was not removed from the store")
	}
}

// storedCookieValuesNoFatal returns the stored cookie values or nil when the
// session cannot be read yet, for Eventually closures.
func storedCookieValuesNoFatal(st *store.Store, service string) map[string]string {
	if st == nil || service == "" {
		return nil
	}
	row, err := st.LoadSession(service)
	if err != nil {
		return nil
	}
	out := make(map[string]string)
	for _, c := range row.Cookies {
		out[c.Name] = c.Value
	}
	return out
}
