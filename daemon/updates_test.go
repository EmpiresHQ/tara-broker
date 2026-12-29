package daemon

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
	"github.com/EmpiresHQ/tara-broker/update"
)

// fakeChecker is the update feed a test drives: the times Latest was asked,
// the tags Fetch was asked for, and the answers of the test's choosing.
type fakeChecker struct {
	mu          sync.Mutex
	now         func() time.Time
	latestTag   string
	latestErrs  []error
	fetchBinary []byte
	fetchErr    error
	latestCalls []time.Time
	fetchCalls  []string
}

func (f *fakeChecker) Latest(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	at := time.Time{}
	if f.now != nil {
		at = f.now()
	}
	f.latestCalls = append(f.latestCalls, at)
	if len(f.latestErrs) > 0 {
		err := f.latestErrs[0]
		f.latestErrs = f.latestErrs[1:]
		return "", err
	}
	return f.latestTag, nil
}

func (f *fakeChecker) Fetch(_ context.Context, tag string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetchCalls = append(f.fetchCalls, tag)
	if f.fetchErr != nil {
		return nil, f.fetchErr
	}
	return append([]byte(nil), f.fetchBinary...), nil
}

func (f *fakeChecker) latestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.latestCalls)
}

func (f *fakeChecker) latestTimes() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Time(nil), f.latestCalls...)
}

func (f *fakeChecker) fetchTags() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.fetchCalls...)
}

// fakeLogins is the broker side of the quiet-hour check.
type fakeLogins struct {
	mu    sync.Mutex
	now   func() time.Time
	state string
	calls []time.Time
}

func (f *fakeLogins) Login(string) tara.LoginView {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, f.now())
	return tara.LoginView{State: f.state}
}

func (f *fakeLogins) setState(state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = state
}

func (f *fakeLogins) callTimes() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Time(nil), f.calls...)
}

// waitParked waits until the update loop has registered its next timer.
func waitUpdateParked(t *testing.T, u *updater) {
	t.Helper()
	select {
	case <-u.parked:
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("the update loop did not register its next timer within the real-time wait limit")
	}
}

// updateTestExe writes the old binary a test lets the updater replace.
func updateTestExe(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tara-brokerd")
	if err := os.WriteFile(path, []byte("old binary"), 0o755); err != nil {
		t.Fatalf("writing the old binary: %v", err)
	}
	return path
}

// replaceRecord is what a test's replace function recorded: the path, the
// clock time and the bytes, guarded because the update loop runs on its own
// goroutine.
type replaceRecord struct {
	mu     sync.Mutex
	called bool
	path   string
	at     time.Time
	binary []byte
}

func (r *replaceRecord) record(at time.Time, path string, binary []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.called = true
	r.path = path
	r.at = at
	r.binary = append([]byte(nil), binary...)
}

func (r *replaceRecord) snapshot() (called bool, path string, at time.Time, binary []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.called, r.path, r.at, append([]byte(nil), r.binary...)
}

func (r *replaceRecord) hasCalled() bool {
	called, _, _, _ := r.snapshot()
	return called
}

// discardLogger is the logger of the tests that do not read the log.
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// TestUpdateCheckAfterStart: the daemon checks two minutes after it starts and
// every 24 hours after that, at exactly those clock times.
func TestUpdateCheckAfterStart(t *testing.T) {
	p := fakeportal.New(t)
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)
	p.Clock = fakeportal.NewFakeClock(start)
	checker := &fakeChecker{now: p.Clock.Now, latestTag: "v1.2.3"}
	exe := updateTestExe(t)

	var up *updater
	d := testDeps(p)
	d.updates = updateDeps{
		checker:    checker,
		logger:     discardLogger(),
		goos:       "linux",
		executable: func() (string, error) { return exe, nil },
		writable:   func(string) bool { return true },
	}
	d.onUpdate = func(u *updater) { up = u }

	cfg := testConfig(filepath.Join(t.TempDir(), "state"))
	cfg.Version = "v1.2.3"
	cfg.AutoUpdate = true
	h := startRun(t, cfg, d)
	h.waitReady(t)
	if up == nil {
		t.Fatalf("the daemon did not start the update loop")
	}
	waitUpdateParked(t, up)

	p.Clock.Advance(2*time.Minute - time.Second)
	fakeportal.Never(t, func() bool { return checker.latestCount() != 0 })

	p.Clock.Advance(time.Second)
	fakeportal.Eventually(t, func() bool { return checker.latestCount() == 1 })
	if got := checker.latestTimes(); len(got) != 1 || !got[0].Equal(start.Add(2*time.Minute)) {
		t.Errorf("the first update check ran at %v, want %v (two minutes after start)", got, start.Add(2*time.Minute))
	}
	waitUpdateParked(t, up)

	p.Clock.Advance(24*time.Hour - time.Second)
	fakeportal.Never(t, func() bool { return checker.latestCount() != 1 })
	p.Clock.Advance(time.Second)
	fakeportal.Eventually(t, func() bool { return checker.latestCount() == 2 })
	if got := checker.latestTimes(); len(got) != 2 || !got[1].Equal(start.Add(2*time.Minute+24*time.Hour)) {
		t.Errorf("the second update check ran at %v, want %v (24 hours after the first)", got, start.Add(2*time.Minute+24*time.Hour))
	}

	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

// TestUpdateAutoInstallsAtFourWhenQuiet: on Linux with a writable binary the
// daemon fetches the newer release and replaces the binary at 04:00 local time,
// then stops the way a cancelled context does.
func TestUpdateAutoInstallsAtFourWhenQuiet(t *testing.T) {
	p := fakeportal.New(t)
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)
	p.Clock = fakeportal.NewFakeClock(start)
	exe := updateTestExe(t)
	checker := &fakeChecker{now: p.Clock.Now, latestTag: "v1.2.4", fetchBinary: []byte("new binary")}

	var rec replaceRecord
	var up *updater

	d := testDeps(p)
	d.updates = updateDeps{
		checker:    checker,
		logger:     discardLogger(),
		goos:       "linux",
		executable: func() (string, error) { return exe, nil },
		writable:   func(string) bool { return true },
		replace: func(path string, binary []byte) error {
			rec.record(p.Clock.Now(), path, binary)
			return update.Replace(path, binary)
		},
	}
	d.onUpdate = func(u *updater) { up = u }

	cfg := testConfig(filepath.Join(t.TempDir(), "state"))
	cfg.Version = "v1.2.3"
	cfg.AutoUpdate = true
	h := startRun(t, cfg, d)
	h.waitReady(t)
	if up == nil {
		t.Fatalf("the daemon did not start the update loop")
	}
	if got := up.Status().Mode; got != "auto" {
		t.Fatalf("update mode = %q, want %q", got, "auto")
	}
	waitUpdateParked(t, up)

	p.Clock.Advance(2 * time.Minute)
	fakeportal.Eventually(t, func() bool { return len(checker.fetchTags()) == 1 })
	if got := checker.fetchTags(); len(got) != 1 || got[0] != "v1.2.4" {
		t.Errorf("fetched tags = %v, want only %q", got, "v1.2.4")
	}
	waitUpdateParked(t, up)

	if got := up.Status().Pending; got != "v1.2.4" {
		t.Errorf("pending tag = %q, want %q while waiting for the quiet hour", got, "v1.2.4")
	}
	target := time.Date(2026, 1, 2, 4, 0, 0, 0, time.Local)
	if got := p.Clock.Now(); !got.Before(target) {
		t.Fatalf("the test's clock is %v, want it before the quiet hour %v", got, target)
	}

	p.Clock.Advance(target.Sub(p.Clock.Now()) - time.Second)
	fakeportal.Never(t, func() bool { return rec.hasCalled() })

	p.Clock.Advance(time.Second)
	if err := h.wait(t); err != nil {
		t.Errorf("run returned %v after the update stopped the daemon, want nil", err)
	}
	called, replacedPath, replacedAt, replacedBinary := rec.snapshot()
	if !called {
		t.Fatalf("the update never replaced the binary")
	}
	if !replacedAt.Equal(target) {
		t.Errorf("the update was installed at %v, want %v (04:00 local)", replacedAt, target)
	}
	if replacedPath != exe {
		t.Errorf("the update replaced %q, want the running binary %q", replacedPath, exe)
	}
	if string(replacedBinary) != "new binary" {
		t.Errorf("the replaced bytes are not the bytes the update fetched")
	}
	got, err := os.ReadFile(exe)
	if err != nil {
		t.Fatalf("reading the replaced binary: %v", err)
	}
	if string(got) != "new binary" {
		t.Errorf("the binary on disk is not the fetched release")
	}
}

// TestUpdateWaitsForLogin: a login attempt in pending moves the install by
// fifteen minutes; it happens at 04:15 when no login is left.
func TestUpdateWaitsForLogin(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)
	clock := fakeportal.NewFakeClock(start)
	checker := &fakeChecker{now: clock.Now, latestTag: "v1.2.4", fetchBinary: []byte("new binary")}
	logins := &fakeLogins{now: clock.Now, state: "pending"}
	exe := updateTestExe(t)
	var rec replaceRecord

	u := newUpdater(updateSettings{
		clock:      clock,
		checker:    checker,
		logger:     discardLogger(),
		version:    "v1.2.3",
		autoUpdate: true,
		goos:       "linux",
		executable: func() (string, error) { return exe, nil },
		writable:   func(string) bool { return true },
		replace: func(path string, binary []byte) error {
			rec.record(clock.Now(), path, binary)
			return update.Replace(path, binary)
		},
		services: []string{"health", "fines"},
		logins:   logins,
	})
	if got := u.Status().Mode; got != "auto" {
		t.Fatalf("update mode = %q, want %q", got, "auto")
	}
	u.start()
	defer u.stop()
	waitUpdateParked(t, u)

	clock.Advance(2 * time.Minute)
	fakeportal.Eventually(t, func() bool { return len(checker.fetchTags()) == 1 })
	waitUpdateParked(t, u)

	target := time.Date(2026, 1, 2, 4, 0, 0, 0, time.Local)
	clock.Advance(target.Sub(clock.Now()))
	fakeportal.Eventually(t, func() bool { return len(logins.callTimes()) == 1 })
	times := logins.callTimes()
	if !times[0].Equal(target) {
		t.Errorf("the first quiet check ran at %v, want %v (04:00 local)", times[0], target)
	}
	waitUpdateParked(t, u)
	fakeportal.Never(t, func() bool { return rec.hasCalled() })

	clock.Advance(14 * time.Minute)
	fakeportal.Never(t, func() bool { return rec.hasCalled() })

	logins.setState("")
	clock.Advance(time.Minute)
	want := target.Add(15 * time.Minute)
	fakeportal.Eventually(t, func() bool { return rec.hasCalled() })
	_, _, replacedAt, _ := rec.snapshot()
	if !replacedAt.Equal(want) {
		t.Errorf("the update was installed at %v, want %v (15 minutes after the quiet hour)", replacedAt, want)
	}
	times = logins.callTimes()
	if len(times) < 2 {
		t.Fatalf("the daemon checked logins %d times, want at least 2", len(times))
	}
	for _, at := range times[1:] {
		if !at.Equal(want) {
			t.Errorf("a quiet check ran at %v, want %v (15 minutes after the quiet hour)", at, want)
		}
	}
	fakeportal.Eventually(t, func() bool {
		select {
		case <-u.installed():
			return true
		default:
			return false
		}
	})
	if got := u.Status().Pending; got != "" {
		t.Errorf("pending tag = %q after the install, want none", got)
	}
}

// TestUpdateReportOnly: on macOS, with the flag off, and with an unwritable
// binary, the daemon records the latest tag and never fetches or replaces.
func TestUpdateReportOnly(t *testing.T) {
	cases := []struct {
		name       string
		goos       string
		autoUpdate bool
		writable   bool
	}{
		{"macOS", "darwin", true, true},
		{"flag off", "linux", false, true},
		{"not writable", "linux", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)
			clock := fakeportal.NewFakeClock(start)
			checker := &fakeChecker{now: clock.Now, latestTag: "v1.2.4", fetchBinary: []byte("new binary")}
			exe := updateTestExe(t)
			replaceCalled := false

			u := newUpdater(updateSettings{
				clock:      clock,
				checker:    checker,
				logger:     discardLogger(),
				version:    "v1.2.3",
				autoUpdate: tc.autoUpdate,
				goos:       tc.goos,
				executable: func() (string, error) { return exe, nil },
				writable:   func(string) bool { return tc.writable },
				replace: func(string, []byte) error {
					replaceCalled = true
					return nil
				},
				services: []string{"health"},
				logins:   &fakeLogins{now: clock.Now},
			})
			if got := u.Status().Mode; got != "report" {
				t.Fatalf("update mode = %q, want %q", got, "report")
			}
			if got := u.Status().Current; got != "v1.2.3" {
				t.Errorf("current version = %q, want %q", got, "v1.2.3")
			}
			u.start()
			defer u.stop()
			waitUpdateParked(t, u)

			clock.Advance(2 * time.Minute)
			fakeportal.Eventually(t, func() bool { return checker.latestCount() == 1 })
			waitUpdateParked(t, u)

			st := u.Status()
			if st.Latest != "v1.2.4" {
				t.Errorf("latest tag = %q, want %q", st.Latest, "v1.2.4")
			}
			if want := start.Add(2 * time.Minute); !st.Checked.Equal(want) {
				t.Errorf("checked time = %v, want %v", st.Checked, want)
			}
			if st.Mode != "report" {
				t.Errorf("mode = %q, want %q", st.Mode, "report")
			}
			if st.Pending != "" {
				t.Errorf("pending tag = %q, want none in report mode", st.Pending)
			}
			if st.Error != "" {
				t.Errorf("error = %q, want none", st.Error)
			}
			if got := len(checker.fetchTags()); got != 0 {
				t.Errorf("report mode fetched %d releases, want none", got)
			}
			if replaceCalled {
				t.Errorf("report mode replaced the binary, want nothing replaced")
			}
			select {
			case <-u.installed():
				t.Errorf("report mode reported an install, want none")
			default:
			}
		})
	}
}

// TestUpdateDevNeverInstalls: a development or unparsable version reports the
// latest tag but never fetches or installs, even on Linux with a writable
// binary.
func TestUpdateDevNeverInstalls(t *testing.T) {
	for _, version := range []string{"dev", "garbage", "v1.2"} {
		t.Run(version, func(t *testing.T) {
			start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)
			clock := fakeportal.NewFakeClock(start)
			checker := &fakeChecker{now: clock.Now, latestTag: "v1.2.4", fetchBinary: []byte("new binary")}
			exe := updateTestExe(t)
			replaceCalled := false

			u := newUpdater(updateSettings{
				clock:      clock,
				checker:    checker,
				logger:     discardLogger(),
				version:    version,
				autoUpdate: true,
				goos:       "linux",
				executable: func() (string, error) { return exe, nil },
				writable:   func(string) bool { return true },
				replace: func(string, []byte) error {
					replaceCalled = true
					return nil
				},
				services: []string{"health"},
				logins:   &fakeLogins{now: clock.Now},
			})
			if got := u.Status().Mode; got != "off-dev" {
				t.Fatalf("update mode = %q, want %q", got, "off-dev")
			}
			u.start()
			defer u.stop()
			waitUpdateParked(t, u)

			clock.Advance(2 * time.Minute)
			fakeportal.Eventually(t, func() bool { return checker.latestCount() == 1 })
			waitUpdateParked(t, u)

			st := u.Status()
			if st.Latest != "v1.2.4" {
				t.Errorf("latest tag = %q, want %q (a dev build still reports)", st.Latest, "v1.2.4")
			}
			if st.Mode != "off-dev" {
				t.Errorf("mode = %q, want %q", st.Mode, "off-dev")
			}
			if got := len(checker.fetchTags()); got != 0 {
				t.Errorf("a dev build fetched %d releases, want none", got)
			}
			if replaceCalled {
				t.Errorf("a dev build replaced the binary, want nothing replaced")
			}
			select {
			case <-u.installed():
				t.Errorf("a dev build reported an install, want none")
			default:
			}
		})
	}
}

// TestUpdateErrorKeepsRunning: a failed check or fetch is recorded in Error and
// logged, the loop keeps running and retries at the next daily check.
func TestUpdateErrorKeepsRunning(t *testing.T) {
	t.Run("check fails", func(t *testing.T) {
		start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)
		clock := fakeportal.NewFakeClock(start)
		checker := &fakeChecker{
			now:        clock.Now,
			latestTag:  "v1.2.3",
			latestErrs: []error{errors.New("the release check failed")},
		}
		exe := updateTestExe(t)
		replaceCalled := false
		var logBuf fakeportal.LogBuffer
		u := newUpdater(updateSettings{
			clock:      clock,
			checker:    checker,
			logger:     slog.New(slog.NewTextHandler(&logBuf, nil)),
			version:    "v1.2.3",
			autoUpdate: true,
			goos:       "linux",
			executable: func() (string, error) { return exe, nil },
			writable:   func(string) bool { return true },
			replace: func(string, []byte) error {
				replaceCalled = true
				return nil
			},
			services: []string{"health"},
			logins:   &fakeLogins{now: clock.Now},
		})
		if got := u.Status().Mode; got != "auto" {
			t.Fatalf("update mode = %q, want %q", got, "auto")
		}
		u.start()
		defer u.stop()
		waitUpdateParked(t, u)

		clock.Advance(2 * time.Minute)
		fakeportal.Eventually(t, func() bool { return checker.latestCount() == 1 })
		waitUpdateParked(t, u)

		st := u.Status()
		if st.Error != "the release check failed" {
			t.Errorf("error = %q, want %q", st.Error, "the release check failed")
		}
		if want := start.Add(2 * time.Minute); !st.Checked.Equal(want) {
			t.Errorf("checked time = %v, want %v", st.Checked, want)
		}
		if replaceCalled {
			t.Errorf("a failed check replaced the binary, want nothing replaced")
		}
		select {
		case <-u.installed():
			t.Errorf("a failed check reported an install, want none")
		default:
		}
		fakeportal.Eventually(t, func() bool {
			return strings.Contains(logBuf.String(), "update check failed")
		})
		if logs := logBuf.String(); !strings.Contains(logs, "update check failed") {
			t.Errorf("the log has no line about the failed update check")
		}

		clock.Advance(24 * time.Hour)
		fakeportal.Eventually(t, func() bool {
			got := u.Status()
			return checker.latestCount() == 2 && got.Error == "" && got.Latest == "v1.2.3"
		})
	})

	t.Run("fetch fails", func(t *testing.T) {
		start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)
		clock := fakeportal.NewFakeClock(start)
		const fetchMsg = "the release archive does not match its SHA-256 in SHA256SUMS"
		checker := &fakeChecker{
			now:       clock.Now,
			latestTag: "v1.2.4",
			fetchErr:  errors.New(fetchMsg),
		}
		exe := updateTestExe(t)
		replaceCalled := false
		var logBuf fakeportal.LogBuffer
		u := newUpdater(updateSettings{
			clock:      clock,
			checker:    checker,
			logger:     slog.New(slog.NewTextHandler(&logBuf, nil)),
			version:    "v1.2.3",
			autoUpdate: true,
			goos:       "linux",
			executable: func() (string, error) { return exe, nil },
			writable:   func(string) bool { return true },
			replace: func(string, []byte) error {
				replaceCalled = true
				return nil
			},
			services: []string{"health"},
			logins:   &fakeLogins{now: clock.Now},
		})
		if got := u.Status().Mode; got != "auto" {
			t.Fatalf("update mode = %q, want %q", got, "auto")
		}
		u.start()
		defer u.stop()
		waitUpdateParked(t, u)

		clock.Advance(2 * time.Minute)
		fakeportal.Eventually(t, func() bool { return len(checker.fetchTags()) == 1 })
		waitUpdateParked(t, u)

		st := u.Status()
		if st.Error != fetchMsg {
			t.Errorf("error = %q, want %q", st.Error, fetchMsg)
		}
		if st.Pending != "" {
			t.Errorf("pending tag = %q after a failed fetch, want none", st.Pending)
		}
		if replaceCalled {
			t.Errorf("a failed fetch replaced the binary, want nothing replaced")
		}
		select {
		case <-u.installed():
			t.Errorf("a failed fetch reported an install, want none")
		default:
		}
		fakeportal.Eventually(t, func() bool {
			return strings.Contains(logBuf.String(), "update download failed")
		})
		if logs := logBuf.String(); !strings.Contains(logs, "update download failed") {
			t.Errorf("the log has no line about the failed update download")
		}

		clock.Advance(24 * time.Hour)
		fakeportal.Eventually(t, func() bool {
			return checker.latestCount() == 2 && len(checker.fetchTags()) == 2
		})
		if got := checker.fetchTags(); len(got) != 2 || got[0] != "v1.2.4" || got[1] != "v1.2.4" {
			t.Errorf("fetched tags = %v, want %q twice after the daily check", got, "v1.2.4")
		}
	})
}

// TestDashboardUpdateStatus: the daemon hands the dashboard its decision and
// its formatted texts — Newer, and the version strings ready to show — and the
// conversion passes the rest of the status through untouched. The release
// comparison cases live here, not in the dashboard.
func TestDashboardUpdateStatus(t *testing.T) {
	checked := time.Date(2026, 1, 1, 12, 2, 0, 0, time.Local)
	cases := []struct {
		name      string
		status    UpdateStatus
		wantNewer bool
		wantTexts [2]string
	}{
		{
			name:      "newer release",
			status:    UpdateStatus{Current: "v1.2.3", Latest: "v1.2.4", Checked: checked, Mode: "auto", Pending: "v1.2.4"},
			wantNewer: true,
			wantTexts: [2]string{"v1.2.3", "v1.2.4"},
		},
		{
			name:      "same version",
			status:    UpdateStatus{Current: "v1.2.3", Latest: "v1.2.3", Checked: checked, Mode: "auto"},
			wantNewer: false,
			wantTexts: [2]string{"v1.2.3", "v1.2.3"},
		},
		{
			name:      "older latest",
			status:    UpdateStatus{Current: "v1.2.3", Latest: "v1.2.2", Checked: checked, Mode: "auto"},
			wantNewer: false,
			wantTexts: [2]string{"v1.2.3", "v1.2.2"},
		},
		{
			name:      "dev build",
			status:    UpdateStatus{Current: "dev", Latest: "v1.2.3", Checked: checked, Mode: "off-dev"},
			wantNewer: false,
			wantTexts: [2]string{"dev", "v1.2.3"},
		},
		{
			name:      "no latest yet",
			status:    UpdateStatus{Current: "v1.2.3", Checked: checked, Mode: "report"},
			wantNewer: false,
			wantTexts: [2]string{"v1.2.3", ""},
		},
		{
			name:      "release number without its v is shown with one",
			status:    UpdateStatus{Current: "1.2.3", Latest: "v1.2.4", Checked: checked, Mode: "report"},
			wantNewer: true,
			wantTexts: [2]string{"v1.2.3", "v1.2.4"},
		},
		{
			name:      "a latest that is not a release tag is not newer, but is shown as a release",
			status:    UpdateStatus{Current: "v1.2.3", Latest: "1.2.4", Checked: checked, Mode: "report"},
			wantNewer: false,
			wantTexts: [2]string{"v1.2.3", "v1.2.4"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			goos := "linux"
			got := tc.status.dashboardStatus(goos)
			if got.Newer != tc.wantNewer {
				t.Errorf("Newer = %v, want %v", got.Newer, tc.wantNewer)
			}
			if got.Current != tc.wantTexts[0] {
				t.Errorf("Current = %q, want %q", got.Current, tc.wantTexts[0])
			}
			if got.Latest != tc.wantTexts[1] {
				t.Errorf("Latest = %q, want %q", got.Latest, tc.wantTexts[1])
			}
			if got.Checked != tc.status.Checked {
				t.Errorf("Checked = %v, want %v", got.Checked, tc.status.Checked)
			}
			if got.Mode != tc.status.Mode {
				t.Errorf("Mode = %q, want %q", got.Mode, tc.status.Mode)
			}
			if got.Pending != tc.status.Pending {
				t.Errorf("Pending = %q, want %q", got.Pending, tc.status.Pending)
			}
			if got.Error != tc.status.Error {
				t.Errorf("Error = %q, want %q", got.Error, tc.status.Error)
			}
			if got.GOOS != goos {
				t.Errorf("GOOS = %q, want %q", got.GOOS, goos)
			}
		})
	}
}

// TestDashboardUpdateStatusUsesTheOneRule: an unprefixed release is a release
// for the mode, the texts and the comparison at once — one rule, no drift.
func TestDashboardUpdateStatusUsesTheOneRule(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)
	u := newUpdater(updateSettings{
		clock:      fakeportal.NewFakeClock(start),
		checker:    &fakeChecker{latestTag: "v1.2.4"},
		logger:     discardLogger(),
		version:    "1.2.3",
		autoUpdate: true,
		goos:       "linux",
		executable: func() (string, error) { return updateTestExe(t), nil },
		writable:   func(string) bool { return true },
		replace:    func(string, []byte) error { return nil },
		services:   []string{"health"},
	})
	st := u.Status()
	if st.Mode != "auto" {
		t.Fatalf("update mode = %q, want %q", st.Mode, "auto")
	}
	st.Latest = "v1.2.4"
	dash := st.dashboardStatus("linux")
	if !dash.Newer {
		t.Error("Newer = false for 1.2.3 with latest v1.2.4, want true")
	}
	if dash.Current != "v1.2.3" {
		t.Errorf("Current = %q, want %q", dash.Current, "v1.2.3")
	}
	if dash.Latest != "v1.2.4" {
		t.Errorf("Latest = %q, want %q", dash.Latest, "v1.2.4")
	}
}
