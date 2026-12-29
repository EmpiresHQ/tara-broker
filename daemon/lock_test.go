package daemon

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/dashboard"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

const (
	e2eSecondPassword = "a second synthetic password"
	e2eSecondHash     = "pbkdf2-sha256$1000$dGVzdC1zYWx0LTIxMDBpdA$dFtqyUE3uvxUiYpCEF4b49Qpb5UH5wNcelzqU1ov2d0"
)

func newLockTestLocker(st *store.Store, clock *fakeportal.FakeClock) *Locker {
	keys := store.NewKeyring(st, clock.Now, 1000, dashboard.CheckPassword)
	return NewLocker(keys)
}

func openLockTestStore(t *testing.T) (*store.Store, string, *fakeportal.FakeClock) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state")
	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	clock := fakeportal.NewFakeClock(ctlFixedTime)
	return st, path, clock
}

func rawStateExec(t *testing.T, stateDir, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(stateDir, "broker.db"))
	if err != nil {
		t.Fatalf("opening raw database: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("raw statement: %v", err)
	}
}

func TestLockerUnlockResultsAndHooks(t *testing.T) {
	st, _, clock := openLockTestStore(t)
	locker := newLockTestLocker(st, clock)

	if res := locker.Unlock(e2eAdminPassword); res.Status != store.UnlockNoPassword || res.Verified {
		t.Fatalf("unlock without a password = %q verified=%v, want no_password not verified", res.Status, res.Verified)
	}
	seedKeyTestAdminHash(t, st, clock.Now())
	for i := 1; i <= 5; i++ {
		if res := locker.Unlock("wrong synthetic password"); res.Status != store.UnlockWrongPassword || res.Verified {
			t.Fatalf("wrong unlock %d = %q verified=%v, want wrong_password not verified", i, res.Status, res.Verified)
		}
	}
	res := locker.Unlock(e2eAdminPassword)
	if res.Status != store.UnlockWait || res.WaitSeconds != 60 {
		t.Fatalf("throttled unlock = %q %ds, want wait 60s", res.Status, res.WaitSeconds)
	}
	clock.Advance(61 * time.Second)

	var calls int
	fail := true
	locker.AddUnlockStep(func() error {
		calls++
		if fail {
			return errors.New("synthetic unlock step failed")
		}
		if _, err := locker.keys.Encrypt([]byte("probe"), "unlock-step"); err != nil {
			return err
		}
		return nil
	})
	for i := 1; i <= 6; i++ {
		res := locker.Unlock(e2eAdminPassword)
		if res.Status != store.UnlockRecoveryNeeded || !res.Verified {
			t.Fatalf("unlock with a failing step %d = %q verified=%v, want recovery_needed verified", i, res.Status, res.Verified)
		}
		if !locker.Locked() {
			t.Fatal("a failing unlock step left the broker unlocked")
		}
		if locker.KeyStatus() != store.KeyStatusStepFailed {
			t.Fatalf("key status after a failing step = %q, want step_failed", locker.KeyStatus())
		}
	}
	if calls != 6 {
		t.Fatalf("unlock step called %d times, want 6", calls)
	}
	fail = false
	res = locker.Unlock(e2eAdminPassword)
	if res.Status != store.UnlockUnlocked || !res.Verified || locker.Locked() {
		t.Fatalf("unlock after fixing the step = %q verified=%v locked=%v, want unlocked", res.Status, res.Verified, locker.Locked())
	}
	sealed, err := locker.keys.Encrypt([]byte("synthetic secret"), "session:health")
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if plain, err := locker.keys.Decrypt(sealed, "session:health"); err != nil || string(plain) != "synthetic secret" {
		t.Fatalf("Decrypt = %q, %v", plain, err)
	}

	// Restart: the key is locked again and the same password unlocks it.
	restarted := newLockTestLocker(st, clock)
	if !restarted.Locked() {
		t.Fatal("a locker after restart is not locked")
	}
	if res := restarted.Unlock("wrong synthetic password"); res.Status != store.UnlockWrongPassword {
		t.Fatalf("wrong unlock after restart = %q", res.Status)
	}
	if res := restarted.Unlock(e2eAdminPassword); res.Status != store.UnlockUnlocked {
		t.Fatalf("unlock after restart = %q, want unlocked", res.Status)
	}
	if plain, err := restarted.keys.Decrypt(sealed, "session:health"); err != nil || string(plain) != "synthetic secret" {
		t.Fatalf("Decrypt after restart = %q, %v", plain, err)
	}
}

func seedKeyTestAdminHash(t *testing.T, st *store.Store, at time.Time) {
	t.Helper()
	if err := st.SetAdminHash(e2eAdminHash, at.Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash: %v", err)
	}
}

func TestLockerRecoveryWithPreviousPassword(t *testing.T) {
	st, _, clock := openLockTestStore(t)
	seedKeyTestAdminHash(t, st, clock.Now())
	locker := newLockTestLocker(st, clock)
	if res := locker.Unlock(e2eAdminPassword); res.Status != store.UnlockUnlocked {
		t.Fatalf("unlock = %q", res.Status)
	}
	sealed, err := locker.keys.Encrypt([]byte("synthetic session"), "session:health")
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	// A reset changes only the admin hash; the old wrapped key stays.
	if err := st.SetAdminHash(e2eSecondHash, clock.Now().Unix(), nil); err != nil {
		t.Fatalf("reset SetAdminHash: %v", err)
	}
	recovery := newLockTestLocker(st, clock)
	res := recovery.Unlock(e2eSecondPassword)
	if res.Status != store.UnlockRecoveryNeeded || !recovery.Locked() {
		t.Fatalf("unlock after reset = %q locked=%v, want recovery_needed locked", res.Status, recovery.Locked())
	}
	if recovery.KeyStatus() != store.KeyStatusUnopenable {
		t.Fatalf("status after reset = %q, want unopenable", recovery.KeyStatus())
	}
	if err := recovery.RewrapWithPreviousPassword("wrong previous password", e2eSecondPassword); !errors.Is(err, store.ErrKeyDoesNotMatch) {
		t.Fatalf("rewrap with a wrong previous password = %v", err)
	}
	if err := recovery.RewrapWithPreviousPassword(e2eAdminPassword, e2eSecondPassword); err != nil {
		t.Fatalf("rewrap with the previous password: %v", err)
	}
	if recovery.Locked() {
		t.Fatal("rewrap left the broker locked")
	}
	if plain, err := recovery.keys.Decrypt(sealed, "session:health"); err != nil || string(plain) != "synthetic session" {
		t.Fatalf("Decrypt after rewrap = %q, %v", plain, err)
	}
	restarted := newLockTestLocker(st, clock)
	if res := restarted.Unlock(e2eSecondPassword); res.Status != store.UnlockUnlocked {
		t.Fatalf("unlock with the new password after restart = %q, want unlocked", res.Status)
	}
}

func TestLockerDamagedAndMissingWrapper(t *testing.T) {
	t.Run("damaged wrapper needs a new key", func(t *testing.T) {
		st, dir, clock := openLockTestStore(t)
		seedKeyTestAdminHash(t, st, clock.Now())
		locker := newLockTestLocker(st, clock)
		if res := locker.Unlock(e2eAdminPassword); res.Status != store.UnlockUnlocked {
			t.Fatalf("unlock = %q", res.Status)
		}
		sealed, err := locker.keys.Encrypt([]byte("synthetic old"), "session:health")
		if err != nil {
			t.Fatalf("Encrypt: %v", err)
		}
		if err := st.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		rawStateExec(t, dir, `UPDATE data_key SET wrapped = x'00' WHERE id = 1`)

		st2, err := store.Open(dir)
		if err != nil {
			t.Fatalf("reopen: %v", err)
		}
		defer st2.Close()
		damaged := newLockTestLocker(st2, clock)
		res := damaged.Unlock(e2eAdminPassword)
		if res.Status != store.UnlockRecoveryNeeded || damaged.KeyStatus() != store.KeyStatusDamaged {
			t.Fatalf("unlock damaged wrapper = %q status %q, want recovery_needed damaged", res.Status, damaged.KeyStatus())
		}
		if err := damaged.CreateNewKey(e2eAdminPassword); err != nil {
			t.Fatalf("CreateNewKey: %v", err)
		}
		if damaged.Locked() {
			t.Fatal("CreateNewKey left the broker locked")
		}
		if _, err := damaged.keys.Decrypt(sealed, "session:health"); err == nil {
			t.Fatal("the new key decrypted a value of the old key")
		}
	})

	t.Run("missing wrapper with encrypted row stays missing after restart", func(t *testing.T) {
		st, dir, clock := openLockTestStore(t)
		seedKeyTestAdminHash(t, st, clock.Now())
		locker := newLockTestLocker(st, clock)
		if res := locker.Unlock(e2eAdminPassword); res.Status != store.UnlockUnlocked {
			t.Fatalf("unlock = %q", res.Status)
		}
		if err := st.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		rawStateExec(t, dir, `INSERT INTO sessions(service, user_agent, cookies, expires_at, refreshed_at, created_at)
			VALUES('health', 'test', 'tbenc:v1:c2FsdA', 0, 0, 0)`)
		rawStateExec(t, dir, `DELETE FROM data_key`)

		for restart := 1; restart <= 2; restart++ {
			st2, err := store.Open(dir)
			if err != nil {
				t.Fatalf("reopen %d: %v", restart, err)
			}
			missing := newLockTestLocker(st2, clock)
			res := missing.Unlock(e2eAdminPassword)
			if res.Status != store.UnlockRecoveryNeeded || missing.KeyStatus() != store.KeyStatusMissing {
				st2.Close()
				t.Fatalf("restart %d unlock missing wrapper = %q status %q, want recovery_needed missing",
					restart, res.Status, missing.KeyStatus())
			}
			if !missing.Locked() {
				st2.Close()
				t.Fatalf("restart %d unlock left broker unlocked", restart)
			}
			initialized, err := st2.KeyInitialized()
			if err != nil || !initialized {
				st2.Close()
				t.Fatalf("restart %d KeyInitialized = %v, %v; want true", restart, initialized, err)
			}
			encrypted, err := st2.HasEncryptedValues()
			if err != nil || !encrypted {
				st2.Close()
				t.Fatalf("restart %d HasEncryptedValues = %v, %v; want true", restart, encrypted, err)
			}
			// No new wrapper row was created by login: no wrapper means still
			// the same missing status on the next start.
			st2.Close()
		}
	})
}

func TestDaemonLockedStateAndUnlock(t *testing.T) {
	p := fakeportal.New(t)
	var token string
	dir := seedDir(t, func(st *store.Store) {
		seedLogin(t, p, st)
		token = seedToken(t, p, st)
	})
	d := testDeps(p)
	d.unlockPassword = ""
	h := startRun(t, testConfig(dir), d)
	info := h.waitReady(t)

	sock := filepath.Join(dir, "control.sock")
	resp, body := ctlDo(t, ctlUnixClient(sock), http.MethodGet, "/v1/services", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/services = %d, want 200", resp.StatusCode)
	}
	var services []struct {
		Locked        bool   `json:"locked"`
		LockedMessage string `json:"locked_message"`
	}
	if err := json.Unmarshal(body, &services); err != nil || len(services) != 1 {
		t.Fatalf("GET /v1/services answer did not parse: %v", err)
	}
	if !services[0].Locked || services[0].LockedMessage != store.LockedMessage {
		t.Fatalf("GET /v1/services locked=%v message=%q, want locked with the fixed message",
			services[0].Locked, services[0].LockedMessage)
	}
	// A wrong tray unlock is refused with the fixed result and leaves the
	// broker locked; the dashboard login below still unlocks it.
	resp, body = ctlDo(t, ctlUnixClient(sock), http.MethodPost, "/v1/unlock", `{"password":"synthetic wrong password"}`)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), `"status":"wrong_password"`) {
		t.Fatalf("POST /v1/unlock with a wrong password = %d %q, want 401 wrong_password", resp.StatusCode, string(body))
	}

	sess := connectMCP(t, info.MCPURL, token)
	res := callTool(t, sess, "call", map[string]any{"service": "health", "tool": "whoami"})
	if !res.IsError {
		t.Fatal("MCP call while locked succeeded; want a locked error")
	}
	if text := mcpErrorText(t, res); !strings.Contains(text, store.LockedMessage) {
		t.Fatalf("MCP locked answer = %q, want the fixed locked message", text)
	}
	// list_services still works while locked.
	list := callTool(t, sess, "list_services", nil)
	if list.IsError {
		t.Fatal("list_services failed while locked")
	}

	// The dashboard login unlocks the broker.
	dash := newE2EDashboard(t, info.DashboardURL)
	dash.login()
	resp, body = ctlDo(t, ctlUnixClient(sock), http.MethodGet, "/v1/services", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/services after login = %d, want 200", resp.StatusCode)
	}
	var unlocked []map[string]any
	if err := json.Unmarshal(body, &unlocked); err != nil {
		t.Fatalf("GET /v1/services after login did not parse: %v", err)
	}
	if _, ok := unlocked[0]["locked"]; ok {
		t.Fatal("GET /v1/services still reports locked after login")
	}
	res = callTool(t, sess, "call", map[string]any{"service": "health", "tool": "whoami"})
	if res.IsError {
		t.Fatalf("MCP call after login failed: %s", mcpErrorText(t, res))
	}

	// A restart locks the broker again.
	if err := h.stop(t); err != nil {
		t.Fatalf("stop: %v", err)
	}
	h2 := startRun(t, testConfig(dir), d)
	h2.waitReady(t)
	resp, body = ctlDo(t, ctlUnixClient(sock), http.MethodGet, "/v1/services", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/services after restart = %d, want 200", resp.StatusCode)
	}
	var again []map[string]any
	if err := json.Unmarshal(body, &again); err != nil {
		t.Fatalf("GET /v1/services after restart did not parse: %v", err)
	}
	if locked, _ := again[0]["locked"].(bool); !locked {
		t.Fatal("the broker was not locked after a restart")
	}
	if err := h2.stop(t); err != nil {
		t.Fatalf("stop second run: %v", err)
	}
}

func mcpErrorText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) != 1 {
		t.Fatalf("the error answer has %d content items, want 1", len(res.Content))
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("the error answer content is %T", res.Content[0])
	}
	return text.Text
}

type pausedUnlockStep struct {
	entered chan struct{}
	release chan struct{}
	err     error
}

func (p *pausedUnlockStep) run() error {
	close(p.entered)
	<-p.release
	return p.err
}

func newPausedStep(err error) *pausedUnlockStep {
	return &pausedUnlockStep{
		entered: make(chan struct{}),
		release: make(chan struct{}),
		err:     err,
	}
}

func waitStepEntered(t *testing.T, p *pausedUnlockStep) {
	t.Helper()
	select {
	case <-p.entered:
	case <-time.After(fakeportal.WaitLimit):
		t.Fatal("the unlock step did not start")
	}
}

func TestLockerPublicLockStaysClosedDuringSteps(t *testing.T) {
	t.Run("unlock success", func(t *testing.T) {
		st, _, clock := openLockTestStore(t)
		seedKeyTestAdminHash(t, st, clock.Now())
		locker := newLockTestLocker(st, clock)
		step := newPausedStep(nil)
		locker.AddUnlockStep(step.run)
		done := make(chan store.UnlockResult, 1)
		go func() { done <- locker.Unlock(e2eAdminPassword) }()
		waitStepEntered(t, step)
		if !locker.Locked() {
			t.Fatal("the public lock opened while the unlock step was running")
		}
		if _, err := locker.keys.Encrypt([]byte("probe"), "step"); err != nil {
			t.Fatalf("the unlock step could not use the opened key: %v", err)
		}
		close(step.release)
		res := <-done
		if res.Status != store.UnlockUnlocked || locker.Locked() {
			t.Fatalf("after the successful step: status=%q locked=%v, want unlocked", res.Status, locker.Locked())
		}
	})

	t.Run("unlock failure", func(t *testing.T) {
		st, _, clock := openLockTestStore(t)
		seedKeyTestAdminHash(t, st, clock.Now())
		locker := newLockTestLocker(st, clock)
		step := newPausedStep(errors.New("synthetic step failure"))
		locker.AddUnlockStep(step.run)
		done := make(chan store.UnlockResult, 1)
		go func() { done <- locker.Unlock(e2eAdminPassword) }()
		waitStepEntered(t, step)
		if !locker.Locked() {
			t.Fatal("the public lock opened while the failing step was running")
		}
		close(step.release)
		res := <-done
		if res.Status != store.UnlockRecoveryNeeded || !locker.Locked() {
			t.Fatalf("after the failed step: status=%q locked=%v, want recovery_needed locked", res.Status, locker.Locked())
		}
		if locker.KeyStatus() != store.KeyStatusStepFailed {
			t.Fatalf("key status after the failed step = %q, want step_failed", locker.KeyStatus())
		}
		if _, err := locker.keys.Encrypt([]byte("probe"), "step"); !errors.Is(err, store.ErrKeyLocked) {
			t.Fatalf("Encrypt after the failed step = %v, want ErrKeyLocked", err)
		}
	})

	resetState := func(t *testing.T) (*store.Store, *fakeportal.FakeClock) {
		t.Helper()
		st, _, clock := openLockTestStore(t)
		seedKeyTestAdminHash(t, st, clock.Now())
		first := newLockTestLocker(st, clock)
		if res := first.Unlock(e2eAdminPassword); res.Status != store.UnlockUnlocked {
			t.Fatalf("initial unlock = %q", res.Status)
		}
		if err := st.SetAdminHash(e2eSecondHash, clock.Now().Unix(), nil); err != nil {
			t.Fatalf("reset SetAdminHash: %v", err)
		}
		return st, clock
	}

	t.Run("recovery success", func(t *testing.T) {
		st, clock := resetState(t)
		locker := newLockTestLocker(st, clock)
		step := newPausedStep(nil)
		locker.AddUnlockStep(step.run)
		if res := locker.Unlock(e2eSecondPassword); res.Status != store.UnlockRecoveryNeeded {
			t.Fatalf("recovery login = %q, want recovery_needed", res.Status)
		}
		done := make(chan error, 1)
		go func() {
			done <- locker.RewrapWithPreviousPassword(e2eAdminPassword, e2eSecondPassword)
		}()
		waitStepEntered(t, step)
		if !locker.Locked() {
			t.Fatal("the public lock opened while the recovery step was running")
		}
		if _, err := locker.keys.Encrypt([]byte("probe"), "step"); err != nil {
			t.Fatalf("the recovery step could not use the opened key: %v", err)
		}
		close(step.release)
		if err := <-done; err != nil {
			t.Fatalf("recovery with previous password: %v", err)
		}
		if locker.Locked() {
			t.Fatal("recovery stayed locked after the successful step")
		}
	})

	t.Run("new key recovery failure", func(t *testing.T) {
		st, clock := resetState(t)
		locker := newLockTestLocker(st, clock)
		step := newPausedStep(errors.New("synthetic recovery step failure"))
		locker.AddUnlockStep(step.run)
		if res := locker.Unlock(e2eSecondPassword); res.Status != store.UnlockRecoveryNeeded {
			t.Fatalf("recovery login = %q, want recovery_needed", res.Status)
		}
		done := make(chan error, 1)
		go func() { done <- locker.CreateNewKey(e2eSecondPassword) }()
		waitStepEntered(t, step)
		if !locker.Locked() {
			t.Fatal("the public lock opened while the failing recovery step was running")
		}
		close(step.release)
		if err := <-done; err == nil {
			t.Fatal("CreateNewKey succeeded despite the failing step")
		}
		if !locker.Locked() {
			t.Fatal("a failed new-key recovery opened the public lock")
		}
		if locker.KeyStatus() != store.KeyStatusStepFailed {
			t.Fatalf("key status after failed recovery = %q, want step_failed", locker.KeyStatus())
		}
	})
}
