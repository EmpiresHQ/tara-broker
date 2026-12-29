package eperearstikeskus

import (
	"bytes"
	"encoding/base64"
	"image/png"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

func newLoginCore(t *testing.T, f *fakePortal) (*tara.Core, *fakeportal.FakeClock) {
	t.Helper()
	c, clock, _ := newLoginCoreStore(t, f)
	return c, clock
}

func newLoginCoreStore(t *testing.T, f *fakePortal) (*tara.Core, *fakeportal.FakeClock, *store.Store) {
	t.Helper()
	clock := fakeportal.NewFakeClock(time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC))
	f.SetNow(clock.Now)
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("store.Open returned an error: %v", err)
	}
	svc := newService(f.Origin())
	policy := tara.Policy{
		Session: sessionPolicy(),
		Cookies: sessionCookies(),
		Login:   tara.LoginPlan{Bindings: []authn.Binding{svc.loginBinding()}},
	}
	c, err := tara.New(tara.Options{
		Store:     st,
		Services:  []tara.Service{svc},
		Policies:  map[string]tara.Policy{svc.Name(): policy},
		Clock:     clock,
		Transport: f.Transport(),
	})
	if err != nil {
		st.Close()
		t.Fatalf("tara.New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		c.Close()
		st.Close()
		t.Fatalf("Start returned an error: %v", err)
	}
	if err := c.Enable(portalName, "admin"); err != nil {
		c.Close()
		st.Close()
		t.Fatalf("Enable returned an error: %v", err)
	}
	t.Cleanup(func() {
		c.Close()
		st.Close()
	})
	return c, clock, st
}

func beginQRLogin(t *testing.T, c *tara.Core) {
	t.Helper()
	id, err := c.BeginLogin(portalName, tara.LoginOptions{Method: tara.LoginSmartIDQR})
	if err != nil {
		t.Fatalf("BeginLogin returned an error with code %q", tara.CodeOf(err))
	}
	if id == "" {
		t.Fatal("BeginLogin returned an empty attempt id")
	}
}

func loginView(c *tara.Core) tara.LoginView {
	return c.Login(portalName)
}

func loginOver(view tara.LoginView) bool {
	return view.State == "done" || view.State == "failed"
}

func waitLoginOver(t *testing.T, c *tara.Core) tara.LoginView {
	t.Helper()
	fakeportal.Eventually(t, func() bool { return loginOver(loginView(c)) })
	return loginView(c)
}

type portalCounter interface {
	Count(kind string) int
}

func waitFirstFrame(t *testing.T, f portalCounter, c *tara.Core) {
	t.Helper()
	fakeportal.Eventually(t, func() bool {
		v := loginView(c)
		return f.Count(opInit) >= 1 && v.State == "pending" && v.QRPNG != "" && v.Error == ""
	})
}

func waitTimerAt(t *testing.T, clock *fakeportal.FakeClock, at time.Time) {
	t.Helper()
	// The deadline watcher, the frame watcher and the exchange wait are all
	// registered before advancing; the count ensures the exchange itself is
	// waiting at the expected instant and cannot race a relative wait.
	clock.WaitWaiters(t, 3)
	if !clock.HasWaiter(at) {
		t.Fatalf("no waiter registered at expected time %v", at.Sub(clock.Now()))
	}
}

func waitCount(t *testing.T, f *fakePortal, kind string, want int) {
	t.Helper()
	fakeportal.Eventually(t, func() bool { return f.Count(kind) >= want })
}

func frameGray(t *testing.T, pngBase64 string) uint8 {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(pngBase64)
	if err != nil {
		t.Fatal("login view frame is not base64")
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal("login view frame is not a PNG")
	}
	r, _, _, _ := img.At(0, 0).RGBA()
	return uint8(r >> 8)
}

func requireFrame(t *testing.T, c *tara.Core, index uint8) {
	t.Helper()
	fakeportal.Eventually(t, func() bool {
		v := loginView(c)
		return v.QRPNG != "" && frameGray(t, v.QRPNG) == index
	})
}

func advanceToStatus(t *testing.T, f *fakePortal, c *tara.Core, clock *fakeportal.FakeClock, base time.Time) {
	t.Helper()
	for i := 1; i <= 3; i++ {
		at := base.Add(time.Duration(i) * time.Second)
		waitTimerAt(t, clock, at)
		clock.Advance(time.Second)
		if i < 3 {
			waitCount(t, f, opRefresh, i)
			requireFrame(t, c, uint8(i))
		}
	}
}

func TestFramesRotate(t *testing.T) {
	f := newFakePortal(t)
	c, clock, st := newLoginCoreStore(t, f)
	base := clock.Now()
	beginQRLogin(t, c)
	waitFirstFrame(t, f, c)
	initTime := clock.Now()
	if got := frameGray(t, loginView(c).QRPNG); got != 0 {
		t.Fatalf("first frame pixel = %d, want 0", got)
	}
	if f.Count(opStatus) != 0 || f.Count(opRefresh) != 0 {
		t.Fatal("init made a refresh or status call")
	}

	// Hold the first refresh beyond the old frame's expiry: the expired
	// picture must be cleared while waiting, and only the fresh frame appears
	// after the response is released.
	releaseRefresh := f.HoldNextRefresh()
	waitTimerAt(t, clock, base.Add(time.Second))
	clock.Advance(time.Second)
	fakeportal.Eventually(t, func() bool {
		for _, rec := range f.Requests() {
			if rec.Path == qrRefreshPath {
				return true
			}
		}
		return false
	})
	fakeportal.Eventually(t, func() bool { return loginView(c).QRPNG == "" })
	if v := loginView(c); v.State != "pending" || v.Error != "" {
		t.Fatalf("held refresh changed the attempt to state %q with error %q", v.State, v.Error)
	}
	releaseRefresh()
	waitCount(t, f, opRefresh, 1)
	requireFrame(t, c, 1)
	if f.Count(opStatus) != 0 {
		t.Fatal("status polled before 3s")
	}
	if want := base.Add(2 * time.Second); !loginView(c).FrameUntil.Equal(want) {
		t.Fatal("first rotated frame expiry is not one second later")
	}

	waitTimerAt(t, clock, base.Add(2*time.Second))
	clock.Advance(time.Second)
	waitCount(t, f, opRefresh, 2)
	requireFrame(t, c, 2)
	if got := f.Count(opStatus); got != 0 {
		t.Fatalf("status polled %d time(s) before 3s", got)
	}
	if want := base.Add(3 * time.Second); !loginView(c).FrameUntil.Equal(want) {
		t.Fatal("frame expiry does not follow the one-second refresh cadence")
	}

	waitTimerAt(t, clock, base.Add(3*time.Second))
	clock.Advance(time.Second)
	waitCount(t, f, opStatus, 1)
	waitCount(t, f, opRefresh, 3)
	requireFrame(t, c, 3)
	v := loginView(c)
	if want := base.Add(4 * time.Second); !v.FrameUntil.Equal(want) {
		t.Fatal("frame expiry after the tied status and refresh is not the next second")
	}

	// Status wins the tie at 3s, then the tied refresh still runs.
	recs := f.Requests()
	statusIndex, refreshIndex := -1, -1
	refreshes := 0
	for i, rec := range recs {
		switch rec.Path {
		case qrStatusPath:
			if statusIndex < 0 {
				statusIndex = i
			}
		case qrRefreshPath:
			refreshes++
			if refreshes == 3 {
				refreshIndex = i
			}
		}
	}
	if statusIndex < 0 || refreshIndex < 0 || statusIndex > refreshIndex {
		t.Fatal("status did not run before the tied refresh at 3s")
	}

	f.Approve()
	for i := 4; i <= 5; i++ {
		at := base.Add(time.Duration(i) * time.Second)
		waitTimerAt(t, clock, at)
		clock.Advance(time.Second)
		waitCount(t, f, opRefresh, i)
		requireFrame(t, c, uint8(i))
	}
	waitTimerAt(t, clock, base.Add(6*time.Second))
	clock.Advance(time.Second)
	v = waitLoginOver(t, c)
	if v.State != "done" {
		t.Fatalf("login ended in state %q with error %q, want done", v.State, v.Error)
	}
	status, err := c.Status(portalName)
	if err != nil {
		t.Fatalf("Status returned an error with code %q", tara.CodeOf(err))
	}
	if status.State != tara.StateConnected || status.Principal == nil || status.Principal.ID != testOwnerCode {
		t.Fatal("service did not connect as the verified owner")
	}
	if status.ExpiryBasis != "estimated" || !status.ExpiresAt.Equal(clock.Now().Add(4*time.Minute)) {
		t.Fatal("connected service expiry is not the local four-minute Passive estimate")
	}
	row, err := st.LoadSession(portalName)
	if err != nil {
		t.Fatalf("stored session could not be loaded: code %q", tara.CodeOf(err))
	}
	if row.Binding != bindingKey || len(row.Cookies) != 2 {
		t.Fatal("stored session did not keep the binding and the two measured session cookies")
	}
	byName := make(map[string]store.Cookie, len(row.Cookies))
	for _, cookie := range row.Cookies {
		byName[cookie.Name] = cookie
	}
	ck, ok := byName[jsessionCookie]
	if !ok || ck.Path != cookiePath || !ck.Secure || !ck.HostOnly || ck.Domain != "eperearstikeskus.test" {
		t.Fatal("stored session cookie is not the measured JSESSIONID on /egp_core")
	}
	alb, ok := byName[fakeALBCookie]
	if !ok || alb.Path != "/" || !alb.Secure || !alb.HostOnly || alb.Domain != "eperearstikeskus.test" ||
		alb.Expires != initTime.Add(fakeALBLifetime).Unix() {
		t.Fatal("stored session cookie is not the measured AWSALB on / with the seven-day expiry")
	}
	principal, err := st.LoadPrincipal(portalName)
	if err != nil || principal.ID != testOwnerCode {
		t.Fatal("stored principal is not the verified owner")
	}
	for _, rec := range f.Requests() {
		switch rec.Path {
		case qrInitPath, qrRefreshPath, qrStatusPath:
			if string(rec.Body) != fakeQRBody {
				t.Fatal("a QR request did not send the measured init body")
			}
		}
	}
	if f.Count(opStatus) != 2 || f.Count(opRefresh) != 5 {
		t.Fatalf("finished login status=%d refresh=%d, want 2 and 5", f.Count(opStatus), f.Count(opRefresh))
	}
	if f.Count(opContext) < 2 {
		t.Fatal("CompleteLogin and VerifySelf did not read the context")
	}
	if f.DataCalls() != 0 {
		t.Fatal("login made a patient data call")
	}
}

func TestNoChildDataAsSelf(t *testing.T) {
	f := newFakePortal(t)
	f.SetContextRole(fakeContextRepresentative)
	c, clock := newLoginCore(t, f)
	base := clock.Now()
	beginQRLogin(t, c)
	waitFirstFrame(t, f, c)
	f.Approve()
	advanceToStatus(t, f, c, clock, base)
	v := waitLoginOver(t, c)
	if v.State != "failed" {
		t.Fatalf("representative context ended in state %q, want failed", v.State)
	}
	if !strings.Contains(v.Error, "context") {
		t.Fatal("representative refusal did not name the context step")
	}
	if f.DataCalls() != 0 {
		t.Fatal("representative context sent a patient data call")
	}
	status, err := c.Status(portalName)
	if err != nil {
		t.Fatalf("Status returned an error with code %q", tara.CodeOf(err))
	}
	if status.State == tara.StateConnected {
		t.Fatal("representative context connected the service")
	}
}

func TestTermsRequired(t *testing.T) {
	f := newFakePortal(t)
	f.SetContextRole(fakeContextTermsMissing)
	c, clock := newLoginCore(t, f)
	base := clock.Now()
	beginQRLogin(t, c)
	waitFirstFrame(t, f, c)
	f.Approve()
	advanceToStatus(t, f, c, clock, base)
	v := waitLoginOver(t, c)
	if v.State != "failed" || !strings.Contains(v.Error, "context") {
		t.Fatalf("terms refusal state/error = %q/%q, want failed context step", v.State, v.Error)
	}
	if f.Count(opGeneral) != 0 || f.Count(opClassificators) != 0 {
		t.Fatal("terms refusal sent a data call")
	}
	if f.DataCalls() != 0 {
		t.Fatal("terms refusal made a data call")
	}
}

func TestQRStrictStatus(t *testing.T) {
	t.Run("init 201", func(t *testing.T) {
		f := newFakePortal(t)
		f.SetQRMode(fakeQRInit201)
		c, _ := newLoginCore(t, f)
		beginQRLogin(t, c)
		v := waitLoginOver(t, c)
		if v.State != "failed" || !strings.Contains(v.Error, "init") {
			t.Fatalf("201 init state/error = %q/%q, want failed init step", v.State, v.Error)
		}
		if f.Count(opInit) != 1 || f.Count(opRefresh) != 0 || f.Count(opStatus) != 0 || f.Count(opContext) != 0 {
			t.Fatal("a 201 init continued the login")
		}
		if f.DataCalls() != 0 {
			t.Fatal("a 201 init made a data call")
		}
	})

	t.Run("status 201", func(t *testing.T) {
		f := newFakePortal(t)
		f.SetQRMode(fakeQRStatus201)
		c, clock := newLoginCore(t, f)
		base := clock.Now()
		beginQRLogin(t, c)
		waitFirstFrame(t, f, c)
		advanceToStatus(t, f, c, clock, base)
		v := waitLoginOver(t, c)
		if v.State != "failed" || !strings.Contains(v.Error, "status") {
			t.Fatalf("201 status state/error = %q/%q, want failed status step", v.State, v.Error)
		}
		if f.Count(opStatus) != 1 || f.Count(opContext) != 0 {
			t.Fatal("a 201 status continued to the context proof")
		}
	})
}

func TestLoginErrorsNameStep(t *testing.T) {
	requireNoPortalValues := func(t *testing.T, text string) {
		t.Helper()
		for _, marker := range []string{
			malformedMarker,
			testOwnerCode,
			"51203011234",
			"test-session",
			"test-jsession",
			"synthetic-session",
			"synthetic-alb",
			"synthetic-qr-session",
		} {
			if strings.Contains(text, marker) {
				t.Fatalf("owner-visible error carried portal value %q", marker)
			}
		}
	}

	t.Run("malformed init JSON before Parse", func(t *testing.T) {
		f := newFakePortal(t)
		f.SetQRMode(fakeQRMalformedInit)
		c, _ := newLoginCore(t, f)
		beginQRLogin(t, c)
		v := waitLoginOver(t, c)
		if v.State != "failed" || !strings.Contains(v.Error, "init") {
			t.Fatalf("malformed init state/error = %q/%q, want failed init step", v.State, v.Error)
		}
		requireNoPortalValues(t, v.Error)
		if f.Count(opRefresh) != 0 || f.Count(opStatus) != 0 || f.Count(opContext) != 0 {
			t.Fatal("malformed init continued the login")
		}
	})

	t.Run("malformed refresh JSON before Parse", func(t *testing.T) {
		f := newFakePortal(t)
		f.SetQRMode(fakeQRMalformedRefresh)
		c, clock := newLoginCore(t, f)
		base := clock.Now()
		beginQRLogin(t, c)
		waitFirstFrame(t, f, c)
		waitTimerAt(t, clock, base.Add(time.Second))
		clock.Advance(time.Second)
		v := waitLoginOver(t, c)
		if v.State != "failed" || !strings.Contains(v.Error, "refresh") {
			t.Fatalf("malformed refresh state/error = %q/%q, want failed refresh step", v.State, v.Error)
		}
		requireNoPortalValues(t, v.Error)
		if f.Count(opRefresh) != 1 || f.Count(opStatus) != 0 || f.Count(opContext) != 0 {
			t.Fatal("malformed refresh continued the login")
		}
	})

	t.Run("malformed status JSON before Parse", func(t *testing.T) {
		f := newFakePortal(t)
		f.SetQRMode(fakeQRMalformedStatus)
		c, clock := newLoginCore(t, f)
		base := clock.Now()
		beginQRLogin(t, c)
		waitFirstFrame(t, f, c)
		advanceToStatus(t, f, c, clock, base)
		v := waitLoginOver(t, c)
		if v.State != "failed" || !strings.Contains(v.Error, "status") {
			t.Fatalf("malformed status state/error = %q/%q, want failed status step", v.State, v.Error)
		}
		requireNoPortalValues(t, v.Error)
		if f.Count(opStatus) != 1 || f.Count(opContext) != 0 {
			t.Fatal("malformed status reached the context proof")
		}
	})

	t.Run("malformed context JSON", func(t *testing.T) {
		f := newFakePortal(t)
		f.SetContextRole(fakeContextMalformedJSON)
		c, clock := newLoginCore(t, f)
		base := clock.Now()
		beginQRLogin(t, c)
		waitFirstFrame(t, f, c)
		f.Approve()
		advanceToStatus(t, f, c, clock, base)
		v := waitLoginOver(t, c)
		if v.State != "failed" || !strings.Contains(v.Error, "context") {
			t.Fatalf("malformed context state/error = %q/%q, want failed context step", v.State, v.Error)
		}
		requireNoPortalValues(t, v.Error)
		if f.Count(opContext) != 1 {
			t.Fatal("malformed context did not stop at the first context read")
		}
	})
}

func TestSmart006UsesContextOnly(t *testing.T) {
	t.Run("verified self", func(t *testing.T) {
		f := newFakePortal(t)
		f.SetQRMode(fakeQRFailure006)
		c, clock := newLoginCore(t, f)
		base := clock.Now()
		beginQRLogin(t, c)
		waitFirstFrame(t, f, c)
		f.Approve()
		advanceToStatus(t, f, c, clock, base)
		v := waitLoginOver(t, c)
		if v.State != "done" {
			t.Fatalf("SMART_006 with verified self ended in %q with error %q", v.State, v.Error)
		}
		status, err := c.Status(portalName)
		if err != nil {
			t.Fatalf("Status returned an error with code %q", tara.CodeOf(err))
		}
		if status.State != tara.StateConnected || status.Principal == nil || status.Principal.ID != testOwnerCode {
			t.Fatal("SMART_006 verified self did not connect the owner")
		}
		if f.Count(opContext) < 2 {
			t.Fatal("SMART_006 did not prove through the context")
		}
		if f.Count(opStatus) != 1 || f.Count(opRefresh) != 2 {
			t.Fatal("SMART_006 continued polling after the status answer")
		}
		if f.DataCalls() != 0 {
			t.Fatal("SMART_006 made a data call")
		}
	})

	t.Run("anonymous context", func(t *testing.T) {
		f := newFakePortal(t)
		f.SetQRMode(fakeQRFailure006)
		f.SetContextRole(fakeContextAnonymous)
		c, clock := newLoginCore(t, f)
		base := clock.Now()
		beginQRLogin(t, c)
		waitFirstFrame(t, f, c)
		advanceToStatus(t, f, c, clock, base)
		v := waitLoginOver(t, c)
		if v.State != "failed" || !strings.Contains(v.Error, "context") {
			t.Fatalf("SMART_006 anonymous context state/error = %q/%q", v.State, v.Error)
		}
		if f.Count(opContext) != 1 {
			t.Fatal("anonymous context read more than once")
		}
	})

	t.Run("mismatched context", func(t *testing.T) {
		f := newFakePortal(t)
		f.SetQRMode(fakeQRFailure006)
		f.SetContextRole(fakeContextMismatch)
		c, clock := newLoginCore(t, f)
		base := clock.Now()
		beginQRLogin(t, c)
		waitFirstFrame(t, f, c)
		advanceToStatus(t, f, c, clock, base)
		v := waitLoginOver(t, c)
		if v.State != "failed" || !strings.Contains(v.Error, "context") {
			t.Fatalf("SMART_006 mismatched context state/error = %q/%q", v.State, v.Error)
		}
		if f.Count(opContext) != 1 {
			t.Fatal("mismatched context read more than once")
		}
	})

	t.Run("ordinary refusal with success-looking payload never reaches context", func(t *testing.T) {
		f := newFakePortal(t)
		f.SetQRMode(fakeQRSuccessLookingRefusal)
		f.SetContextRole(fakeContextSelf)
		c, clock := newLoginCore(t, f)
		base := clock.Now()
		beginQRLogin(t, c)
		waitFirstFrame(t, f, c)
		f.Approve()
		advanceToStatus(t, f, c, clock, base)
		v := waitLoginOver(t, c)
		if v.State != "failed" || !strings.Contains(v.Error, "status") {
			t.Fatalf("refusal state/error = %q/%q, want failed status step", v.State, v.Error)
		}
		if f.Count(opContext) != 0 {
			t.Fatal("ordinary refusal reached the context proof")
		}
		if !strings.Contains(v.Error, "rejected") {
			t.Fatal("ordinary refusal did not report the fixed rejection message")
		}
	})
}

func TestSecondContextReadErrorsKeepStep(t *testing.T) {
	cases := []struct {
		name string
		mode fakeContextMode
	}{
		{"malformed", fakeContextMalformedJSON},
		{"mismatched", fakeContextMismatch},
		{"blocked", fakeContextBlocked},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakePortal(t)
			f.SetContextSequence(fakeContextSelf, tc.mode)
			c, clock := newLoginCore(t, f)
			base := clock.Now()
			beginQRLogin(t, c)
			waitFirstFrame(t, f, c)
			f.Approve()
			advanceToStatus(t, f, c, clock, base)
			v := waitLoginOver(t, c)
			if v.State != "failed" {
				t.Fatalf("second context failure ended in %q, want failed", v.State)
			}
			if !strings.Contains(v.Error, "(context)") {
				t.Fatal("second context failure did not name the context step")
			}
			if tc.mode == fakeContextBlocked && !strings.Contains(v.Error, "firewall") {
				t.Fatal("blocked second context failure lost the firewall message")
			}
			for _, marker := range []string{
				malformedMarker,
				"CF-ERROR-DETAILS-MARKER",
				"Synthetic firewall",
				testOwnerCode,
				"51203011234",
				"test-session",
				"test-jsession",
				"synthetic-session",
				"synthetic-alb",
				"synthetic-qr-session",
			} {
				if strings.Contains(v.Error, marker) {
					t.Fatalf("second context failure carried a portal value %q", marker)
				}
			}
			if f.Count(opContext) != 2 {
				t.Fatalf("context reads = %d, want CompleteLogin and VerifySelf", f.Count(opContext))
			}
			if f.DataCalls() != 0 {
				t.Fatal("failed verification sent a data call")
			}
			status, err := c.Status(portalName)
			if err != nil {
				t.Fatalf("Status returned an error with code %q", tara.CodeOf(err))
			}
			if status.State == tara.StateConnected {
				t.Fatal("failed second context read connected the service")
			}
		})
	}
}

func TestSmart006RejectsAmbiguousFailureDetails(t *testing.T) {
	cases := []struct {
		name string
		mode fakeQRMode
	}{
		{"missing second code", fakeQRFailure006MissingDetail},
		{"null second code", fakeQRFailure006NullDetail},
		{"different second code", fakeQRFailure006MixedDetail},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakePortal(t)
			f.SetQRMode(tc.mode)
			f.SetContextRole(fakeContextSelf)
			c, clock := newLoginCore(t, f)
			base := clock.Now()
			beginQRLogin(t, c)
			waitFirstFrame(t, f, c)
			f.Approve()
			advanceToStatus(t, f, c, clock, base)
			v := waitLoginOver(t, c)
			if v.State != "failed" || !strings.Contains(v.Error, "status") {
				t.Fatalf("ambiguous SMART_006 ended in %q with error %q, want failed status step", v.State, v.Error)
			}
			if strings.Contains(v.Error, "context") || strings.Contains(v.Error, "Synthetic") || strings.Contains(v.Error, testOwnerCode) {
				t.Fatal("ambiguous failure leaked context detail or portal text")
			}
			if f.Count(opContext) != 0 {
				t.Fatalf("ambiguous SMART_006 made %d context read(s), want none", f.Count(opContext))
			}
			status, err := c.Status(portalName)
			if err != nil {
				t.Fatalf("Status returned an error with code %q", tara.CodeOf(err))
			}
			if status.State == tara.StateConnected {
				t.Fatal("ambiguous SMART_006 connected the service")
			}
		})
	}
}

func TestSecondTermsReadRefusesLogin(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode fakeContextMode
	}{
		{"terms refused", fakeContextTermsMissing},
		{"terms null", fakeContextTermsNull},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakePortal(t)
			f.SetContextSequence(fakeContextSelf, tc.mode)
			c, clock, st := newLoginCoreStore(t, f)
			base := clock.Now()
			beginQRLogin(t, c)
			waitFirstFrame(t, f, c)
			f.Approve()
			advanceToStatus(t, f, c, clock, base)
			v := waitLoginOver(t, c)
			if v.State != "failed" || !strings.Contains(v.Error, "(context)") {
				t.Fatalf("second terms refusal state/error = %q/%q, want failed context step", v.State, v.Error)
			}
			if _, err := st.LoadSession(portalName); err == nil {
				t.Fatal("second terms refusal stored a session")
			}
			if f.Count(opContext) != 2 {
				t.Fatalf("context reads = %d, want CompleteLogin and VerifySelf", f.Count(opContext))
			}
			if f.DataCalls() != 0 {
				t.Fatal("second terms refusal made a data call attempt")
			}
		})
	}
}

func TestSecondSelfVerificationDiffersKeepsContextStep(t *testing.T) {
	f := newFakePortal(t)
	f.SetContextSequence(fakeContextSelf, fakeContextOtherSelf)
	c, clock, st := newLoginCoreStore(t, f)
	base := clock.Now()
	beginQRLogin(t, c)
	waitFirstFrame(t, f, c)
	f.Approve()
	advanceToStatus(t, f, c, clock, base)
	v := waitLoginOver(t, c)
	if v.State != "failed" || !strings.Contains(v.Error, "(context)") {
		t.Fatalf("different second self state/error = %q/%q, want failed context step", v.State, v.Error)
	}
	for _, marker := range []string{testOwnerCode, "00000000002", "Test Patient", "Other Person", "synthetic-session", "synthetic-alb"} {
		if strings.Contains(v.Error, marker) {
			t.Fatalf("second self failure carried portal value %q", marker)
		}
	}
	if f.Count(opContext) != 2 {
		t.Fatalf("context reads = %d, want both self contexts", f.Count(opContext))
	}
	if _, err := st.LoadSession(portalName); err == nil {
		t.Fatal("different second self published a session")
	}
	if f.DataCalls() != 0 {
		t.Fatal("different second self sent a data call attempt")
	}
}
