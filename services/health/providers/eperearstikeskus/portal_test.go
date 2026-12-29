package eperearstikeskus

import (
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
	"github.com/EmpiresHQ/tara-broker/testutil/storetest"
)

// TestPortalRegistration checks the catalog entry of the portal: one direct
// Smart-ID QR binding, the passive four-minute session estimate, the two
// measured host-only session cookies (required JSESSIONID on /egp_core and
// optional AWSALB on /) and the exact platform host. No unverified method or
// attribute is advertised.
func TestPortalRegistration(t *testing.T) {
	plug := Plugin()
	if plug == nil {
		t.Fatal("Plugin returned nil")
	}
	svc, ok := plug.(*Service)
	if !ok {
		t.Fatalf("Plugin returned %T, want the concrete *Service", plug)
	}
	if plug.Name() != "eperearstikeskus" {
		t.Errorf("Name = %q, want eperearstikeskus", plug.Name())
	}
	if plug.Title() != "e-Perearstikeskus" {
		t.Errorf("Title = %q, want e-Perearstikeskus", plug.Title())
	}
	if plug.Origin() != "https://eperearstikeskus.ee" {
		t.Error("Origin is not the one production portal origin")
	}

	m := plug.Manifest()
	if m.Category != manifestCategory {
		t.Errorf("Category = %q, want %q", m.Category, manifestCategory)
	}
	if m.Icon != manifestIcon {
		t.Errorf("Icon = %q, want %q", m.Icon, manifestIcon)
	}
	if m.Order != 0 {
		t.Errorf("Order = %d, want 0", m.Order)
	}
	if m.Policy.Session != sessionPolicy() {
		t.Error("the manifest session policy differs from the passive four-minute policy")
	}
	wantCookies := []tara.CookieRule{
		{Name: "JSESSIONID", Path: "/egp_core", Required: true, UpgradeSecure: true},
		{Name: "AWSALB", Path: "/", UpgradeSecure: true},
	}
	if !reflect.DeepEqual(m.Policy.Cookies, wantCookies) {
		t.Error("cookie rules are not the measured JSESSIONID on /egp_core and optional AWSALB on /")
	}
	wantPlatforms := tara.PlatformClaims{Hosts: []string{"eperearstikeskus.ee"}}
	if !reflect.DeepEqual(m.Policy.Platforms, wantPlatforms) {
		t.Error("platform claims are not the one exact portal host")
	}

	bindings := m.Policy.Login.Bindings
	if len(bindings) != 1 {
		t.Fatalf("Login.Bindings has %d entries, want exactly 1", len(bindings))
	}
	b := bindings[0]
	if b.Key != bindingKey {
		t.Errorf("binding Key = %q, want %q", b.Key, bindingKey)
	}
	if b.Provider == nil || b.Provider.ID() != "direct" {
		t.Fatal("binding does not carry the direct provider")
	}
	if want := []authn.Method{authn.MethodSmartIDQR, authn.MethodIDCard}; !reflect.DeepEqual(b.Allowed, want) {
		t.Error("binding Allowed is not exactly Smart-ID QR and ID card")
	}
	if len(b.ProviderRoutes) != 0 {
		t.Error("the direct binding declares a provider origin")
	}
	offers := b.Provider.Offers()
	if len(offers) != 2 {
		t.Fatalf("the provider offers %d method(s), want Smart-ID QR and ID card", len(offers))
	}
	var qrOffer, cardOffer *authn.Offer
	for i := range offers {
		switch offers[i].Method {
		case authn.MethodSmartIDQR:
			qrOffer = &offers[i]
		case authn.MethodIDCard:
			cardOffer = &offers[i]
		}
	}
	if qrOffer == nil {
		t.Fatal("the direct Smart-ID QR offer is missing")
	}
	if qrOffer.Binding != bindingKey || qrOffer.Provider != "direct" ||
		qrOffer.Input != authn.InputNone || qrOffer.Surface != authn.SurfaceQRPNG ||
		qrOffer.StoredPush || qrOffer.LocalCard || len(qrOffer.Choices) != 0 {
		t.Error("the QR offer is not the direct Smart-ID QR picture")
	}
	if cardOffer == nil {
		t.Fatal("the native local ID-card offer is missing")
	}
	if cardOffer.Binding != bindingKey || cardOffer.Provider != "direct" ||
		cardOffer.Input != authn.InputNone || cardOffer.Surface != authn.SurfaceNone ||
		cardOffer.StoredPush || !cardOffer.LocalCard || len(cardOffer.Choices) != 0 {
		t.Error("the card offer is not the input-free local ID card")
	}
	for _, forbidden := range []authn.Method{authn.MethodSmartIDCode, authn.MethodMobileID} {
		for _, offer := range offers {
			if offer.Method == forbidden {
				t.Errorf("an unapproved method %q is offered", forbidden)
			}
		}
	}

	if err := tara.ValidatePolicy(m.Policy, svc.Origin()); err != nil {
		t.Errorf("ValidatePolicy refused the portal policy: code %q", tara.CodeOf(err))
	}
	if _, err := service.Compile([]service.Provider{plug}); err != nil {
		t.Errorf("service.Compile refused the plugin: code %q", tara.CodeOf(err))
	}

	local := newService(fakePortalOrigin)
	if err := tara.ValidatePolicy(local.Manifest().Policy, local.Origin()); err != nil {
		t.Errorf("ValidatePolicy refused the local fake origin: code %q", tara.CodeOf(err))
	}

	// A foreign origin exposes no direct binding or offer.
	for _, origin := range []string{
		"https://eperearstikeskus.lv",
		"https://www.eperearstikeskus.ee",
		"https://perearstikeskus.ee",
	} {
		foreign := newService(origin)
		if got := len(foreign.Manifest().Policy.Login.Bindings); got != 0 {
			t.Fatalf("manifest for %s exposes %d login binding(s), want none", origin, got)
		}
	}
}

// cookieRewriteTransport rewrites Set-Cookie headers on selected responses.
type cookieRewriteTransport struct {
	base    http.RoundTripper
	rewrite func(path string, resp *http.Response) bool
}

func (tr *cookieRewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := tr.base.RoundTrip(r)
	if err != nil || resp == nil {
		return resp, err
	}
	if tr.rewrite != nil {
		tr.rewrite(r.URL.Path, resp)
	}
	return resp, nil
}

func rewriteSetCookie(resp *http.Response, fn func(string) (string, bool)) bool {
	values := resp.Header.Values("Set-Cookie")
	if len(values) == 0 {
		return false
	}
	changed := false
	out := make([]string, 0, len(values))
	for _, value := range values {
		next, did := fn(value)
		if did && next != value {
			changed = true
		}
		out = append(out, next)
	}
	resp.Header.Del("Set-Cookie")
	for _, value := range out {
		resp.Header.Add("Set-Cookie", value)
	}
	return changed
}

func openCookieCore(t *testing.T, f *fakePortal, tr http.RoundTripper, dir string, clock *fakeportal.FakeClock, enable bool) (*tara.Core, *store.Store) {
	t.Helper()
	f.SetNow(clock.Now)
	return openCookieCoreAt(t, f.Origin(), tr, dir, clock, enable)
}

func openCookieCoreAt(t *testing.T, origin string, tr http.RoundTripper, dir string, clock *fakeportal.FakeClock, enable bool) (*tara.Core, *store.Store) {
	t.Helper()
	st := storetest.Open(t, dir)
	svc := newService(origin)
	policy := svc.Manifest().Policy
	core, err := tara.New(tara.Options{
		Store:     st,
		Services:  []tara.Service{svc},
		Policies:  map[string]tara.Policy{svc.Name(): policy},
		Clock:     clock,
		Transport: tr,
	})
	if err != nil {
		st.Close()
		t.Fatalf("tara.New returned an error: code %q", tara.CodeOf(err))
	}
	if err := core.Start(); err != nil {
		core.Close()
		st.Close()
		t.Fatalf("Start returned an error: code %q", tara.CodeOf(err))
	}
	if enable {
		if err := core.Enable(portalName, "admin"); err != nil {
			core.Close()
			st.Close()
			t.Fatalf("Enable returned an error: code %q", tara.CodeOf(err))
		}
	}
	return core, st
}

type cookieLoginFake interface {
	Approve()
	Count(kind string) int
}

func loginCookieCore(t *testing.T, f cookieLoginFake, clock *fakeportal.FakeClock, core *tara.Core) tara.LoginView {
	t.Helper()
	beginQRLogin(t, core)
	waitFirstFrame(t, f, core)
	f.Approve()
	clock.AdvanceUntil(t, time.Second, func() bool { return loginOver(loginView(core)) })
	return loginView(core)
}

func headerCookie(header, name string) (string, bool) {
	for _, part := range strings.Split(header, ";") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, name+"=") {
			return strings.TrimPrefix(part, name+"="), true
		}
	}
	return "", false
}

func headerCookieNames(header string) []string {
	var names []string
	for _, part := range strings.Split(header, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, _, ok := strings.Cut(part, "=")
		if ok {
			names = append(names, name)
		}
	}
	return names
}

// TestCookiePolicy checks that the measured host-only JSESSIONID on
// /egp_core and optional AWSALB on / are promoted without Secure and restored
// across a restart, that undeclared AWSALBCORS is dropped, and that wrong
// path, wrong host and non-host-only cookies are refused.
func TestCookiePolicy(t *testing.T) {
	t.Run("promotion and restart", func(t *testing.T) {
		f := newFakePortal(t)
		clock := fakeportal.NewFakeClock(time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC))
		dir := filepath.Join(t.TempDir(), "state")
		wantALBExpiry := clock.Now().Add(fakeALBLifetime).Unix()
		var core *tara.Core
		var st *store.Store
		closeBoth := func() {
			if core != nil {
				core.Close()
				core = nil
			}
			if st != nil {
				st.Close()
				st = nil
			}
		}
		defer closeBoth()

		core, st = openCookieCore(t, f, f.Transport(), dir, clock, true)
		if view := loginCookieCore(t, f, clock, core); view.State != "done" {
			t.Fatalf("login ended in state %q with code %q, want done", view.State, view.Code)
		}
		row, err := st.LoadSession(portalName)
		if err != nil {
			t.Fatalf("stored session could not be loaded: code %q", tara.CodeOf(err))
		}
		if len(row.Cookies) != 2 {
			t.Fatalf("stored session holds %d cookie(s), want JSESSIONID and AWSALB", len(row.Cookies))
		}
		byName := make(map[string]store.Cookie, len(row.Cookies))
		for _, ck := range row.Cookies {
			byName[ck.Name] = ck
		}
		ck, ok := byName[jsessionCookie]
		if !ok || ck.Value == "" ||
			ck.Domain != f.host || !ck.HostOnly || ck.Path != cookiePath ||
			!ck.Secure || !ck.HTTPOnly || ck.Expires != 0 || ck.Issuer != f.Origin() {
			t.Fatal("stored cookie is not the required host-only JSESSIONID on /egp_core stored Secure")
		}
		alb, ok := byName[fakeALBCookie]
		if !ok || alb.Value == "" ||
			alb.Domain != f.host || !alb.HostOnly || alb.Path != "/" ||
			!alb.Secure || alb.HTTPOnly || alb.Expires != wantALBExpiry || alb.Issuer != f.Origin() {
			t.Fatal("stored cookie is not the optional host-only AWSALB on / stored Secure with seven-day expiry")
		}
		if _, ok := byName[fakeALBCORSCookie]; ok {
			t.Fatal("undeclared AWSALBCORS cookie was promoted")
		}
		jsessionValue := ck.Value
		albValue := alb.Value
		closeBoth()

		// Reopen the same state and check that recovery carries both saved cookies.
		mark := len(f.Requests())
		core, st = openCookieCore(t, f, f.Transport(), dir, clock, false)
		fakeportal.Eventually(t, func() bool {
			status, serr := core.Status(portalName)
			return serr == nil && status.State == tara.StateConnected
		})
		status, err := core.Status(portalName)
		if err != nil || status.Principal == nil || status.Principal.ID != testOwnerCode {
			t.Fatal("restarted service did not recover as the verified owner")
		}
		recs := f.Requests()
		if mark < 0 || mark > len(recs) {
			t.Fatal("request boundary is outside the recorded requests")
		}
		sawContext := false
		for _, rec := range recs[mark:] {
			header := rec.Header.Get("Cookie")
			for _, name := range headerCookieNames(header) {
				if name != jsessionCookie && name != fakeALBCookie {
					t.Fatalf("a request after restart carried undeclared cookie %q", name)
				}
			}
			if rec.Path == contextPath {
				gotJS, okJS := headerCookie(header, jsessionCookie)
				gotALB, okALB := headerCookie(header, fakeALBCookie)
				if !okJS || gotJS != jsessionValue || !okALB || gotALB != albValue {
					t.Fatal("recovery context check did not carry the saved JSESSIONID and AWSALB")
				}
				sawContext = true
			}
		}
		if !sawContext {
			t.Fatal("recovery made no session context check")
		}
	})

	refusals := []struct {
		name    string
		rewrite func(host, value string) (string, bool)
	}{
		{
			name: "wrong path",
			rewrite: func(_, value string) (string, bool) {
				if strings.Contains(value, "; Path="+cookiePath) {
					return strings.Replace(value, "; Path="+cookiePath, "; Path=/", 1), true
				}
				return value, false
			},
		},
		{
			name: "wrong host",
			rewrite: func(_, value string) (string, bool) {
				return value + "; Domain=other.test", true
			},
		},
		{
			name: "non-host-only",
			rewrite: func(host, value string) (string, bool) {
				return value + "; Domain=" + host, true
			},
		},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakePortal(t)
			clock := fakeportal.NewFakeClock(time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC))
			var changed atomic.Bool
			tr := &cookieRewriteTransport{
				base: f.Transport(),
				rewrite: func(path string, resp *http.Response) bool {
					if path != qrInitPath || resp.StatusCode != http.StatusOK {
						return false
					}
					if rewriteSetCookie(resp, func(value string) (string, bool) {
						next, did := tc.rewrite(f.host, value)
						if did {
							changed.Store(true)
						}
						return next, did
					}) {
						return true
					}
					return false
				},
			}
			dir := filepath.Join(t.TempDir(), "state")
			core, st := openCookieCore(t, f, tr, dir, clock, true)
			defer func() {
				core.Close()
				st.Close()
			}()
			view := loginCookieCore(t, f, clock, core)
			if !changed.Load() {
				t.Fatal("the test did not rewrite the JSESSIONID cookie")
			}
			if view.State != "failed" {
				t.Fatalf("login with a refused cookie ended in state %q, want failed", view.State)
			}
			if _, err := st.LoadSession(portalName); err == nil {
				t.Fatal("login with a refused cookie stored a session")
			}
			if f.Count(opContext) != 0 || f.DataCalls() != 0 {
				t.Fatal("login with a refused cookie reached the session context or data")
			}
		})
	}

	t.Run("optional AWSALB wrong path is not stored", func(t *testing.T) {
		f := newFakePortal(t)
		clock := fakeportal.NewFakeClock(time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC))
		tr := &cookieRewriteTransport{
			base: f.Transport(),
			rewrite: func(path string, resp *http.Response) bool {
				if path != qrInitPath || resp.StatusCode != http.StatusOK {
					return false
				}
				return rewriteSetCookie(resp, func(value string) (string, bool) {
					if strings.HasPrefix(value, fakeALBCookie+"=") {
						return strings.Replace(value, "; Path=/", "; Path=/other", 1), true
					}
					return value, false
				})
			},
		}
		core, st := openCookieCore(t, f, tr, filepath.Join(t.TempDir(), "state"), clock, true)
		defer func() {
			core.Close()
			st.Close()
		}()
		if view := loginCookieCore(t, f, clock, core); view.State != "done" {
			t.Fatalf("login without optional AWSALB ended in state %q with code %q, want done", view.State, view.Code)
		}
		row, err := st.LoadSession(portalName)
		if err != nil {
			t.Fatalf("stored session could not be loaded: code %q", tara.CodeOf(err))
		}
		if len(row.Cookies) != 1 || row.Cookies[0].Name != jsessionCookie {
			t.Fatal("optional AWSALB on a wrong path was stored")
		}
	})
}

// TestBalancedSessionKeepsALBCookie runs the core against the two-backend
// fake: login and reads need AWSALB, an answer rotates it, and a restart
// carries the rotated cookie so the session stays on its backend.
func TestBalancedSessionKeepsALBCookie(t *testing.T) {
	f := newBalancedFake(t)
	clock := fakeportal.NewFakeClock(time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC))
	f.SetNow(clock.Now)
	dir := filepath.Join(t.TempDir(), "state")
	var core *tara.Core
	var st *store.Store
	closeBoth := func() {
		if core != nil {
			core.Close()
			core = nil
		}
		if st != nil {
			st.Close()
			st = nil
		}
	}
	defer closeBoth()

	initialExpiry := clock.Now().Add(fakeALBLifetime).Unix()
	core, st = openCookieCoreAt(t, f.Origin(), f.Transport(), dir, clock, true)
	if view := loginCookieCore(t, f, clock, core); view.State != "done" {
		t.Fatalf("login ended in state %q with code %q, want done", view.State, view.Code)
	}
	row, err := st.LoadSession(portalName)
	if err != nil {
		t.Fatalf("stored session could not be loaded: code %q", tara.CodeOf(err))
	}
	if len(row.Cookies) != 2 {
		t.Fatalf("stored session holds %d cookie(s), want JSESSIONID and AWSALB", len(row.Cookies))
	}
	byName := make(map[string]store.Cookie, len(row.Cookies))
	for _, ck := range row.Cookies {
		byName[ck.Name] = ck
	}
	jsession, ok := byName[jsessionCookie]
	if !ok || jsession.Value == "" {
		t.Fatal("stored session has no JSESSIONID")
	}
	alb, ok := byName[fakeALBCookie]
	if !ok || alb.Value != f.InitialALB() || alb.Expires != initialExpiry {
		t.Fatal("stored session did not keep the first backend AWSALB and its seven-day expiry")
	}
	initialALB := alb.Value
	svc := newService(f.Origin())

	f.RotateALBOnNextContext()
	rotationTime := clock.Now()
	result, subject, err, ran := eperRunTool(t, core, svc, "doctor", `{}`)
	if err != nil || !ran || result == nil || subject.ID != testOwnerCode {
		t.Fatalf("doctor read failed with code %q", tara.CodeOf(err))
	}
	row, err = st.LoadSession(portalName)
	if err != nil {
		t.Fatalf("stored session could not be loaded after rotation: code %q", tara.CodeOf(err))
	}
	byName = make(map[string]store.Cookie, len(row.Cookies))
	for _, ck := range row.Cookies {
		byName[ck.Name] = ck
	}
	alb, ok = byName[fakeALBCookie]
	if !ok || alb.Value == initialALB || alb.Value != f.CurrentALB() ||
		alb.Expires != rotationTime.Add(fakeALBLifetime).Unix() {
		t.Fatal("the rotated AWSALB and its response-time seven-day expiry were not stored")
	}
	rotatedALB := alb.Value

	// A later read must send both saved cookies with the rotated AWSALB.
	mark := len(f.Requests())
	result, subject, err, ran = eperRunTool(t, core, svc, "doctor", `{}`)
	if err != nil || !ran || result == nil || subject.ID != testOwnerCode {
		t.Fatalf("second doctor read failed with code %q", tara.CodeOf(err))
	}
	sawContext := false
	for _, rec := range f.Requests()[mark:] {
		if rec.Path != contextPath {
			continue
		}
		header := rec.Header.Get("Cookie")
		gotJS, okJS := headerCookie(header, jsessionCookie)
		gotALB, okALB := headerCookie(header, fakeALBCookie)
		if !okJS || gotJS != jsession.Value || !okALB || gotALB != rotatedALB {
			t.Fatal("read after rotation did not send JSESSIONID and the rotated AWSALB")
		}
		sawContext = true
	}
	if !sawContext {
		t.Fatal("the second doctor read made no context request")
	}
	closeBoth()

	// Recovery must use the rotated cookie; any other AWSALB is refused.
	mark = len(f.Requests())
	core, st = openCookieCoreAt(t, f.Origin(), f.Transport(), dir, clock, false)
	fakeportal.Eventually(t, func() bool {
		status, serr := core.Status(portalName)
		return serr == nil && status.State == tara.StateConnected
	})
	status, err := core.Status(portalName)
	if err != nil || status.Principal == nil || status.Principal.ID != testOwnerCode {
		t.Fatal("restarted service did not recover as the verified owner")
	}
	sawContext = false
	for _, rec := range f.Requests()[mark:] {
		if rec.Path != contextPath {
			continue
		}
		header := rec.Header.Get("Cookie")
		gotJS, okJS := headerCookie(header, jsessionCookie)
		gotALB, okALB := headerCookie(header, fakeALBCookie)
		if !okJS || gotJS != jsession.Value || !okALB || gotALB != rotatedALB {
			t.Fatal("recovery context check did not carry JSESSIONID and the rotated AWSALB")
		}
		sawContext = true
	}
	if !sawContext {
		t.Fatal("recovery made no session context check")
	}
	if result, subject, err, ran := eperRunTool(t, core, svc, "doctor", `{}`); err != nil || !ran || result == nil || subject.ID != testOwnerCode {
		t.Fatalf("doctor read after restart failed with code %q", tara.CodeOf(err))
	}
}

// TestLockedUnlockRecoveryCarriesRotatedALBAndJSESSIONID verifies that after a
// locked restart the first recovery check after unlocking carries both the
// saved JSESSIONID and the rotated AWSALB.
func TestLockedUnlockRecoveryCarriesRotatedALBAndJSESSIONID(t *testing.T) {
	f := newBalancedFake(t)
	clock := fakeportal.NewFakeClock(time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC))
	f.SetNow(clock.Now)
	dir := filepath.Join(t.TempDir(), "state")
	var core *tara.Core
	var st *store.Store
	closeBoth := func() {
		if core != nil {
			core.Close()
			core = nil
		}
		if st != nil {
			st.Close()
			st = nil
		}
	}
	defer closeBoth()

	core, st = openCookieCoreAt(t, f.Origin(), f.Transport(), dir, clock, true)
	if view := loginCookieCore(t, f, clock, core); view.State != "done" {
		t.Fatalf("login ended in state %q with code %q, want done", view.State, view.Code)
	}
	svc := newService(f.Origin())
	f.RotateALBOnNextContext()
	if result, subject, err, ran := eperRunTool(t, core, svc, "doctor", `{}`); err != nil || !ran || result == nil || subject.ID != testOwnerCode {
		t.Fatalf("doctor read failed with code %q", tara.CodeOf(err))
	}
	row, err := st.LoadSession(portalName)
	if err != nil {
		t.Fatalf("LoadSession after rotation: code %q", tara.CodeOf(err))
	}
	var jsessionValue, rotatedALB string
	for _, ck := range row.Cookies {
		switch ck.Name {
		case jsessionCookie:
			jsessionValue = ck.Value
		case fakeALBCookie:
			rotatedALB = ck.Value
		}
	}
	if jsessionValue == "" || rotatedALB == "" || rotatedALB != f.CurrentALB() {
		t.Fatal("the rotated session cookies were not stored")
	}
	closeBoth()

	// Start locked on the same state: no request may leave the core yet.
	stLocked, err := store.Open(dir)
	if err != nil {
		t.Fatalf("Open locked: %v", err)
	}
	t.Cleanup(func() { _ = stLocked.Close() })
	var locked atomic.Bool
	locked.Store(true)
	core2, err := tara.New(tara.Options{
		Store:     stLocked,
		Services:  []tara.Service{svc},
		Policies:  map[string]tara.Policy{svc.Name(): svc.Manifest().Policy},
		Clock:     clock,
		Transport: f.Transport(),
		Locked:    locked.Load,
	})
	if err != nil {
		t.Fatalf("New locked: %v", err)
	}
	if err := core2.Start(); err != nil {
		t.Fatalf("Start locked: %v", err)
	}
	t.Cleanup(core2.Close)
	mark := len(f.Requests())
	clock.Advance(time.Minute)
	if got := len(f.Requests()); got != mark {
		t.Fatalf("locked core sent %d request(s), want none", got-mark)
	}

	storetest.Unlock(t, stLocked)
	if err := core2.RestoreSessions(); err != nil {
		t.Fatalf("RestoreSessions: %v", err)
	}
	locked.Store(false)
	core2.Wake()
	fakeportal.Eventually(t, func() bool {
		status, err := core2.Status(portalName)
		return err == nil && status.State == tara.StateConnected
	})
	sawContext := false
	for _, rec := range f.Requests()[mark:] {
		if rec.Path != contextPath {
			continue
		}
		header := rec.Header.Get("Cookie")
		gotJS, okJS := headerCookie(header, jsessionCookie)
		gotALB, okALB := headerCookie(header, fakeALBCookie)
		if !okJS || gotJS != jsessionValue || !okALB || gotALB != rotatedALB {
			t.Fatal("first recovery check after unlock did not carry JSESSIONID and the rotated AWSALB")
		}
		sawContext = true
		break
	}
	if !sawContext {
		t.Fatal("unlock recovery made no context session check")
	}
}
