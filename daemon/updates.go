package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/EmpiresHQ/tara-broker/dashboard"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/update"
)

const (
	// updateCheckDelay is when the first update check runs after start.
	updateCheckDelay = 2 * time.Minute
	// updateCheckInterval is the time between two daily checks.
	updateCheckInterval = 24 * time.Hour
	// updateRetryInterval is how often a busy quiet hour is asked again.
	updateRetryInterval = 15 * time.Minute
	// updateQuietHour is the local hour at which an update is installed.
	updateQuietHour = 4
)

// UpdateStatus is the daemon's one update status.
type UpdateStatus struct {
	Current string
	Latest  string
	Checked time.Time
	Mode    string
	Pending string
	Error   string
}

// UpdateChecker is the part of update.Checker the daemon and the update
// command use; tests supply a fake.
type UpdateChecker interface {
	Latest(ctx context.Context) (string, error)
	Fetch(ctx context.Context, tag string) ([]byte, error)
}

// updateDeps are the update parts of the daemon a test replaces.
type updateDeps struct {
	checker    UpdateChecker
	logger     *slog.Logger
	goos       string
	executable func() (string, error)
	writable   func(string) bool
	replace    func(string, []byte) error
}

// productionUpdateDeps is what the real daemon's update loop is built of.
func productionUpdateDeps() updateDeps {
	return updateDeps{checker: &update.Checker{}, logger: slog.Default()}
}

// updateLoginViewer is the part of the broker the quiet-hour check reads.
type updateLoginViewer interface {
	Login(service string) tara.LoginView
}

// updateSettings are the inputs of the update loop.
type updateSettings struct {
	clock      tara.Clock
	checker    UpdateChecker
	logger     *slog.Logger
	version    string
	autoUpdate bool
	goos       string
	executable func() (string, error)
	writable   func(string) bool
	replace    func(string, []byte) error
	services   []string
	logins     updateLoginViewer
}

// updater is the daemon's update loop and its status.
type updater struct {
	clock    tara.Clock
	checker  UpdateChecker
	logger   *slog.Logger
	version  string
	mode     string
	exePath  string
	replace  func(string, []byte) error
	services []string
	logins   updateLoginViewer

	mu     sync.Mutex
	status UpdateStatus

	ctx    context.Context
	cancel context.CancelFunc

	stopc       chan struct{}
	done        chan struct{}
	stopOnce    sync.Once
	parked      chan struct{}
	installedCh chan struct{}
	installOnce sync.Once
}

func newUpdater(s updateSettings) *updater {
	clock := s.clock
	if clock == nil {
		clock = tara.RealClock{}
	}
	logger := s.logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	goos := s.goos
	if goos == "" {
		goos = runtime.GOOS
	}
	executable := s.executable
	if executable == nil {
		executable = os.Executable
	}
	writable := s.writable
	if writable == nil {
		writable = update.Writable
	}
	replace := s.replace
	if replace == nil {
		replace = update.Replace
	}

	mode := "report"
	exePath := ""
	switch {
	case !update.IsRelease(s.version):
		mode = "off-dev"
	case goos == "linux" && s.autoUpdate:
		if path, err := executable(); err == nil && path != "" {
			exePath = path
			if writable(path) {
				mode = "auto"
			}
		}
	}

	u := &updater{
		clock:       clock,
		checker:     s.checker,
		logger:      logger,
		version:     s.version,
		mode:        mode,
		exePath:     exePath,
		replace:     replace,
		services:    append([]string(nil), s.services...),
		logins:      s.logins,
		status:      UpdateStatus{Current: s.version, Mode: mode},
		stopc:       make(chan struct{}),
		done:        make(chan struct{}),
		parked:      make(chan struct{}, 1),
		installedCh: make(chan struct{}),
	}
	return u
}

// Status returns the daemon's one update status.
func (u *updater) Status() UpdateStatus {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.status
}

// dashboardStatus converts the daemon's update status into the dashboard's.
// The decision and the version texts are made ready here: the dashboard gets
// Newer and formatted versions and parses nothing itself.
func (s UpdateStatus) dashboardStatus(goos string) dashboard.UpdateStatus {
	return dashboard.UpdateStatus{
		Current: displayVersion(s.Current),
		Latest:  displayVersion(s.Latest),
		Newer:   update.Newer(s.Current, s.Latest),
		Checked: s.Checked,
		Mode:    s.Mode,
		Pending: s.Pending,
		Error:   s.Error,
		GOOS:    goos,
	}
}

func (u *updater) updateStatus(fn func(*UpdateStatus)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	fn(&u.status)
}

// installed is closed when a new release has been put in place and the daemon
// should stop.
func (u *updater) installed() <-chan struct{} {
	return u.installedCh
}

func (u *updater) start() {
	u.ctx, u.cancel = context.WithCancel(context.Background())
	go u.loop()
}

func (u *updater) stop() {
	u.stopOnce.Do(func() { close(u.stopc) })
	if u.cancel != nil {
		u.cancel()
	}
	<-u.done
}

func (u *updater) loop() {
	defer close(u.done)
	nextCheck := u.clock.Now().Add(updateCheckDelay)
	for {
		if !u.waitUntil(nextCheck.Sub(u.clock.Now())) {
			return
		}
		if u.checkOnce() {
			return
		}
		nextCheck = u.clock.Now().Add(updateCheckInterval)
	}
}

// waitUntil waits d on the daemon's clock and reports false when the updater
// was told to stop. It signals parked once the timer is registered, so a test
// knows which deadline the clock is moved to.
func (u *updater) waitUntil(d time.Duration) bool {
	if d < 0 {
		d = 0
	}
	select {
	case <-u.stopc:
		return false
	default:
	}
	timer := u.clock.After(d)
	u.signalParked()
	select {
	case <-u.stopc:
		return false
	case <-timer:
		return true
	}
}

func (u *updater) signalParked() {
	select {
	case u.parked <- struct{}{}:
	default:
	}
}

// checkOnce runs one check. It reports whether the loop should end because the
// new binary is in place (or the daemon is stopping while it waits to install).
func (u *updater) checkOnce() bool {
	if u.checker == nil {
		return false
	}
	ctx := u.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	now := u.clock.Now()
	tag, err := u.checker.Latest(ctx)
	if err != nil {
		u.updateStatus(func(st *UpdateStatus) {
			st.Checked = now
			st.Error = err.Error()
		})
		u.logger.Warn("update check failed", "error", err.Error())
		return false
	}
	u.updateStatus(func(st *UpdateStatus) {
		st.Checked = now
		st.Latest = tag
		st.Error = ""
	})
	if u.mode != "auto" || !update.Newer(u.version, tag) {
		u.updateStatus(func(st *UpdateStatus) { st.Pending = "" })
		return false
	}

	binary, err := u.checker.Fetch(ctx, tag)
	if err != nil {
		u.updateStatus(func(st *UpdateStatus) { st.Error = err.Error() })
		u.logger.Warn("update download failed", "version", tag, "error", err.Error())
		return false
	}
	u.updateStatus(func(st *UpdateStatus) { st.Pending = tag })
	u.logger.Info("update downloaded", "version", tag)
	if !u.waitForQuietHour() {
		return true
	}
	if err := u.replace(u.exePath, binary); err != nil {
		u.updateStatus(func(st *UpdateStatus) {
			st.Pending = ""
			st.Error = err.Error()
		})
		u.logger.Warn("update install failed", "version", tag, "error", err.Error())
		return false
	}
	u.updateStatus(func(st *UpdateStatus) { st.Pending = "" })
	u.logger.Info("updated", "old", u.version, "new", tag)
	u.installOnce.Do(func() { close(u.installedCh) })
	return true
}

// waitForQuietHour waits until the next 04:00 local time at which no service
// has a login attempt in pending or verifying, trying again every fifteen
// minutes while one has.
func (u *updater) waitForQuietHour() bool {
	target := nextFourAM(u.clock.Now())
	if !u.waitUntil(target.Sub(u.clock.Now())) {
		return false
	}
	for {
		if u.loginsQuiet() {
			return true
		}
		if !u.waitUntil(updateRetryInterval) {
			return false
		}
	}
}

func (u *updater) loginsQuiet() bool {
	if u.logins == nil {
		return true
	}
	for _, name := range u.services {
		switch u.logins.Login(name).State {
		case "pending", "verifying":
			return false
		}
	}
	return true
}

// nextFourAM returns the next 04:00 in local time, the current moment itself
// when it is exactly 04:00.
func nextFourAM(now time.Time) time.Time {
	local := now.Local()
	t := time.Date(local.Year(), local.Month(), local.Day(), updateQuietHour, 0, 0, 0, local.Location())
	if t.Before(local) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}

// UpdateCommandOptions are the parts of "tara-brokerd update" a caller supplies.
type UpdateCommandOptions struct {
	Version    string
	GOOS       string
	Checker    UpdateChecker
	Executable func() (string, error)
	Writable   func(string) bool
	Replace    func(string, []byte) error
}

// UpdateCommandLine performs the one check of "tara-brokerd update" and returns
// the line the command prints.
func UpdateCommandLine(ctx context.Context, opt UpdateCommandOptions) (string, error) {
	if ctx == nil {
		return "", errors.New("context is nil")
	}
	if opt.Checker == nil {
		return "", errors.New("no release checker")
	}
	if !update.IsRelease(opt.Version) {
		return "a development build does not update", nil
	}
	goos := opt.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	executable := opt.Executable
	if executable == nil {
		executable = os.Executable
	}
	writable := opt.Writable
	if writable == nil {
		writable = update.Writable
	}
	replace := opt.Replace
	if replace == nil {
		replace = update.Replace
	}

	tag, err := opt.Checker.Latest(ctx)
	if err != nil {
		return "", err
	}
	if !update.Newer(opt.Version, tag) {
		return "already up to date (" + displayVersion(opt.Version) + ")", nil
	}
	switch goos {
	case "linux":
		path, err := executable()
		if err != nil {
			return "", errors.New("cannot find the running binary")
		}
		if !writable(path) {
			return "", errors.New("the running binary is not writable")
		}
		binary, err := opt.Checker.Fetch(ctx, tag)
		if err != nil {
			return "", err
		}
		if err := replace(path, binary); err != nil {
			return "", err
		}
		return fmt.Sprintf("updated to %s; restart the service: systemctl --user restart tara-brokerd", tag), nil
	case "darwin":
		return "brew upgrade tara-broker && brew services restart tara-broker", nil
	default:
		return "", fmt.Errorf("updates are not supported on %s", goos)
	}
}

// displayVersion shows a version with its leading v when it is a release
// number that lacked one; a development build keeps its own name.
func displayVersion(v string) string {
	if v == "" || strings.HasPrefix(v, "v") {
		return v
	}
	if update.IsRelease(v) {
		return "v" + v
	}
	return v
}
