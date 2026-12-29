package daemon

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

const ctlWrongUnlockPassword = "synthetic wrong tray password"

func ctlUnlockHandler(t *testing.T, b tara.Broker, st *store.Store, clock *fakeportal.FakeClock, locker *Locker, logger *slog.Logger) http.Handler {
	t.Helper()
	if b == nil {
		b = taratest.NewFakeBroker(taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected,
		})
	}
	return newControlWith(b, st, clock, nil, logger, controlSettings{
		locked: locker.Locked,
		unlock: locker.Unlock,
	})
}

func ctlUnlockBody(t *testing.T, password string) string {
	t.Helper()
	body, err := json.Marshal(map[string]string{"password": password})
	if err != nil {
		t.Fatalf("encoding the unlock body: %v", err)
	}
	return string(body)
}

func ctlUnlock(t *testing.T, h http.Handler, password string) (int, controlUnlockAnswer, string) {
	t.Helper()
	rec := ctlServe(t, h, http.MethodPost, "/v1/unlock", ctlUnlockBody(t, password))
	var answer controlUnlockAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatalf("POST /v1/unlock did not answer JSON: %v", err)
	}
	return rec.Code, answer, rec.Body.String()
}

func reopenLockStore(t *testing.T, dir string) *store.Store {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopening the store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestControlUnlockFixedAnswers(t *testing.T) {
	st, _, clock := openLockTestStore(t)
	var logs ctlLogCapture
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	locker := newLockTestLocker(st, clock)
	h := ctlUnlockHandler(t, nil, st, clock, locker, logger)

	code, answer, body := ctlUnlock(t, h, e2eAdminPassword)
	if code != http.StatusConflict || answer.Status != string(store.UnlockNoPassword) {
		t.Fatalf("unlock without a password = %d %+v, want 409 no_password", code, answer)
	}
	if strings.Contains(body, e2eAdminPassword) {
		t.Fatal("the no-password answer echoed the password")
	}
	if !locker.Locked() {
		t.Fatal("unlock without a password opened the broker")
	}

	seedKeyTestAdminHash(t, st, clock.Now())
	code, answer, body = ctlUnlock(t, h, ctlWrongUnlockPassword)
	if code != http.StatusUnauthorized || answer.Status != string(store.UnlockWrongPassword) {
		t.Fatalf("wrong unlock = %d %+v, want 401 wrong_password", code, answer)
	}
	if answer.WaitSeconds != 0 {
		t.Fatalf("wrong unlock wait_seconds = %d, want none", answer.WaitSeconds)
	}
	if strings.Contains(body, ctlWrongUnlockPassword) {
		t.Fatal("the wrong-password answer echoed the password")
	}
	if !locker.Locked() {
		t.Fatal("a wrong password opened the broker")
	}

	code, answer, body = ctlUnlock(t, h, e2eAdminPassword)
	if code != http.StatusOK || answer.Status != string(store.UnlockUnlocked) {
		t.Fatalf("correct unlock = %d %+v, want 200 unlocked", code, answer)
	}
	if locker.Locked() {
		t.Fatal("the control unlock left the broker locked")
	}
	if strings.Contains(body, e2eAdminPassword) {
		t.Fatal("the unlocked answer echoed the password")
	}
	if strings.Contains(logs.String(), e2eAdminPassword) || strings.Contains(logs.String(), ctlWrongUnlockPassword) {
		t.Fatal("the logs carry the password")
	}
	rows, err := st.AuditList(0, 50)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("unlock wrote %d audit row(s), want none", len(rows))
	}
}

func TestControlUnlockWait(t *testing.T) {
	st, _, clock := openLockTestStore(t)
	seedKeyTestAdminHash(t, st, clock.Now())
	locker := newLockTestLocker(st, clock)
	h := ctlUnlockHandler(t, nil, st, clock, locker, nil)

	for i := 1; i <= 5; i++ {
		code, answer, _ := ctlUnlock(t, h, ctlWrongUnlockPassword)
		if code != http.StatusUnauthorized || answer.Status != string(store.UnlockWrongPassword) {
			t.Fatalf("wrong unlock %d = %d %+v, want 401 wrong_password", i, code, answer)
		}
	}
	rec := ctlServe(t, h, http.MethodPost, "/v1/unlock", ctlUnlockBody(t, e2eAdminPassword))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("throttled unlock = %d, want 429", rec.Code)
	}
	var answer controlUnlockAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatalf("throttled answer is not JSON: %v", err)
	}
	if answer.Status != string(store.UnlockWait) || answer.WaitSeconds != 60 {
		t.Fatalf("throttled unlock = %+v, want wait 60s", answer)
	}
	if got := rec.Header().Get("Retry-After"); got != "60" {
		t.Errorf("Retry-After = %q, want 60", got)
	}
	if !locker.Locked() {
		t.Fatal("a throttled unlock opened the broker")
	}
}

func TestControlUnlockRecoveryNeeded(t *testing.T) {
	t.Run("forced reset", func(t *testing.T) {
		st, dir, clock := openLockTestStore(t)
		seedKeyTestAdminHash(t, st, clock.Now())
		first := newLockTestLocker(st, clock)
		if res := first.Unlock(e2eAdminPassword); res.Status != store.UnlockUnlocked {
			t.Fatalf("initial unlock = %q", res.Status)
		}
		if err := st.SetAdminHash(e2eSecondHash, clock.Now().Unix(), nil); err != nil {
			t.Fatalf("reset hash: %v", err)
		}
		if err := st.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		st2 := reopenLockStore(t, dir)
		locker := newLockTestLocker(st2, clock)
		h := ctlUnlockHandler(t, nil, st2, clock, locker, nil)
		code, answer, _ := ctlUnlock(t, h, e2eSecondPassword)
		if code != http.StatusConflict || answer.Status != string(store.UnlockRecoveryNeeded) {
			t.Fatalf("unlock after reset = %d %+v, want 409 recovery_needed", code, answer)
		}
		if !locker.Locked() || locker.KeyStatus() != store.KeyStatusUnopenable {
			t.Fatalf("after reset locked=%v status=%q, want locked unopenable", locker.Locked(), locker.KeyStatus())
		}
	})

	t.Run("damaged wrapper", func(t *testing.T) {
		st, dir, clock := openLockTestStore(t)
		seedKeyTestAdminHash(t, st, clock.Now())
		first := newLockTestLocker(st, clock)
		if res := first.Unlock(e2eAdminPassword); res.Status != store.UnlockUnlocked {
			t.Fatalf("initial unlock = %q", res.Status)
		}
		if err := st.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		rawStateExec(t, dir, `UPDATE data_key SET wrapped = x'00' WHERE id = 1`)
		st2 := reopenLockStore(t, dir)
		locker := newLockTestLocker(st2, clock)
		h := ctlUnlockHandler(t, nil, st2, clock, locker, nil)
		code, answer, _ := ctlUnlock(t, h, e2eAdminPassword)
		if code != http.StatusConflict || answer.Status != string(store.UnlockRecoveryNeeded) {
			t.Fatalf("unlock damaged wrapper = %d %+v, want 409 recovery_needed", code, answer)
		}
		if !locker.Locked() || locker.KeyStatus() != store.KeyStatusDamaged {
			t.Fatalf("damaged wrapper locked=%v status=%q, want locked damaged", locker.Locked(), locker.KeyStatus())
		}
	})

	t.Run("interrupted takeover", func(t *testing.T) {
		st, dir, clock := openLockTestStore(t)
		seedKeyTestAdminHash(t, st, clock.Now())
		if err := st.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		rawStateExec(t, dir, `CREATE TRIGGER takeover_fail BEFORE UPDATE ON meta
			WHEN OLD.key = 'session_encryption' BEGIN SELECT RAISE(ABORT, 'synthetic takeover failure'); END`)
		st2 := reopenLockStore(t, dir)
		locker := newLockTestLocker(st2, clock)
		locker.AddUnlockStep(func() error { return st2.TakeoverSessions() })
		h := ctlUnlockHandler(t, nil, st2, clock, locker, nil)
		code, answer, _ := ctlUnlock(t, h, e2eAdminPassword)
		if code != http.StatusConflict || answer.Status != string(store.UnlockRecoveryNeeded) {
			t.Fatalf("unlock with a failing takeover = %d %+v, want 409 recovery_needed", code, answer)
		}
		if !locker.Locked() {
			t.Fatal("a failing takeover left the broker unlocked")
		}
		if locker.KeyStatus() != store.KeyStatusStepFailed {
			t.Fatalf("key status after a failing takeover = %q, want step_failed", locker.KeyStatus())
		}
		if err := st2.Close(); err != nil {
			t.Fatalf("Close after failed takeover: %v", err)
		}
		rawStateExec(t, dir, `DROP TRIGGER takeover_fail`)
		st3 := reopenLockStore(t, dir)
		retry := newLockTestLocker(st3, clock)
		retry.AddUnlockStep(func() error { return st3.TakeoverSessions() })
		h = ctlUnlockHandler(t, nil, st3, clock, retry, nil)
		code, answer, _ = ctlUnlock(t, h, e2eAdminPassword)
		if code != http.StatusOK || answer.Status != string(store.UnlockUnlocked) {
			t.Fatalf("unlock after the takeover trigger is gone = %d %+v, want 200 unlocked", code, answer)
		}
		if retry.Locked() {
			t.Fatal("retry unlock left the broker locked")
		}
	})
}

func TestControlUnlockBodyRules(t *testing.T) {
	st, _, clock := openLockTestStore(t)
	calls := 0
	h := newControlWith(taratest.NewFakeBroker(taratest.FakeService{
		Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected,
	}), st, clock, nil, nil, controlSettings{
		unlock: func(string) store.UnlockResult {
			calls++
			return store.UnlockResult{Status: store.UnlockUnlocked}
		},
	})

	cases := []struct {
		name string
		path string
		body string
		want int
	}{
		{"missing password", "/v1/unlock", `{}`, http.StatusBadRequest},
		{"unknown field", "/v1/unlock", `{"password":"x","extra":true}`, http.StatusBadRequest},
		{"repeated field", "/v1/unlock", `{"password":"x","password":"y"}`, http.StatusBadRequest},
		{"non-string password", "/v1/unlock", `{"password":123}`, http.StatusBadRequest},
		{"not an object", "/v1/unlock", `[]`, http.StatusBadRequest},
		{"trailing data", "/v1/unlock", `{"password":"x"}{}`, http.StatusBadRequest},
		{"query", "/v1/unlock?x=1", `{"password":"x"}`, http.StatusBadRequest},
		{"too large", "/v1/unlock", `{"password":"` + strings.Repeat("x", 5*1024) + `"}`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := ctlServe(t, h, http.MethodPost, tc.path, tc.body)
			if rec.Code != tc.want {
				t.Fatalf("%s = %d, want %d", tc.name, rec.Code, tc.want)
			}
			var refused struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &refused); err != nil {
				t.Fatalf("%s did not answer JSON: %v", tc.name, err)
			}
			if refused.Error != controlErrBadQuery && refused.Error != controlErrBadBody {
				t.Fatalf("%s refusal = %q, want a fixed control error", tc.name, refused.Error)
			}
			if strings.Contains(rec.Body.String(), "xxxx") {
				t.Fatal("the refusal echoed the body")
			}
		})
	}
	if calls != 0 {
		t.Fatalf("a refused unlock body called the unlock function %d time(s), want 0", calls)
	}
	rec := ctlServe(t, h, http.MethodGet, "/v1/unlock", "")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /v1/unlock = %d, want 405", rec.Code)
	}
}

func TestDaemonControlUnlockOnlyOnSocket(t *testing.T) {
	p := fakeportal.New(t)
	var token string
	dir := seedDir(t, func(st *store.Store) {
		seedLogin(t, p, st)
		token = seedToken(t, p, st)
	})
	var liveStore *store.Store
	d := testDepsWith(p, func(st *store.Store) { liveStore = st })
	d.unlockPassword = ""
	var logs ctlLogCapture
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	d.logger = logger
	baseCore := d.core
	d.core = func(o *tara.Options) {
		baseCore(o)
		o.Logger = logger
	}
	h := startRun(t, testConfig(dir), d)
	info := h.waitReady(t)
	sock := filepath.Join(dir, "control.sock")
	control := ctlUnixClient(sock)

	resp, body := ctlDo(t, control, http.MethodPost, "/v1/unlock", ctlUnlockBody(t, ctlWrongUnlockPassword))
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), `"wrong_password"`) {
		t.Fatalf("control wrong unlock = %d %q, want 401 wrong_password", resp.StatusCode, string(body))
	}
	if strings.Contains(string(body), ctlWrongUnlockPassword) {
		t.Fatal("the control answer echoed the password")
	}

	// The dashboard port does not route the unlock endpoint and stays locked.
	dashU, err := url.Parse(info.DashboardURL)
	if err != nil {
		t.Fatalf("parsing the dashboard URL: %v", err)
	}
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	req, err := http.NewRequest(http.MethodPost, strings.TrimSuffix(info.DashboardURL, "/")+"/v1/unlock",
		strings.NewReader(ctlUnlockBody(t, e2eAdminPassword)))
	if err != nil {
		t.Fatalf("building the dashboard unlock request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://"+dashU.Host)
	dashResp, err := noRedirect.Do(req)
	if err != nil {
		t.Fatalf("POST /v1/unlock on the dashboard port: %v", err)
	}
	_ = dashResp.Body.Close()
	if dashResp.StatusCode == http.StatusOK {
		t.Fatal("the dashboard port answered the unlock endpoint with 200")
	}

	// The MCP port does not route the unlock endpoint either.
	mcpBase := strings.TrimSuffix(info.MCPURL, "/mcp")
	mcpResp, err := noRedirect.Post(mcpBase+"/v1/unlock", "application/json",
		strings.NewReader(ctlUnlockBody(t, e2eAdminPassword)))
	if err != nil {
		t.Fatalf("POST /v1/unlock on the MCP port: %v", err)
	}
	_ = mcpResp.Body.Close()
	if mcpResp.StatusCode != http.StatusNotFound {
		t.Fatalf("POST /v1/unlock on the MCP port = %d, want 404", mcpResp.StatusCode)
	}

	// Both refusals left the broker locked.
	resp, body = ctlDo(t, control, http.MethodGet, "/v1/services", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/services = %d, want 200", resp.StatusCode)
	}
	var services []struct {
		Locked bool `json:"locked"`
	}
	if err := json.Unmarshal(body, &services); err != nil || len(services) != 1 || !services[0].Locked {
		t.Fatalf("GET /v1/services after port refusals = %q, want locked", string(body))
	}

	resp, body = ctlDo(t, control, http.MethodPost, "/v1/unlock", ctlUnlockBody(t, e2eAdminPassword))
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"unlocked"`) {
		t.Fatalf("control correct unlock = %d %q, want 200 unlocked", resp.StatusCode, string(body))
	}
	if strings.Contains(string(body), e2eAdminPassword) {
		t.Fatal("the control unlock answer echoed the password")
	}
	if got := resp.Header.Get("Set-Cookie"); got != "" {
		t.Fatalf("control unlock set a cookie %q, want none", got)
	}

	// No dashboard session was opened.
	dash := newE2EDashboard(t, info.DashboardURL)
	status, _ := dash.request(http.MethodGet, "/", nil)
	if status != http.StatusSeeOther {
		t.Fatalf("GET / after a control unlock = %d, want 303 to the login page", status)
	}

	resp, body = ctlDo(t, control, http.MethodGet, "/v1/services", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/services after unlock = %d, want 200", resp.StatusCode)
	}
	if strings.Contains(string(body), `"locked"`) {
		t.Fatalf("GET /v1/services still reports locked: %q", string(body))
	}

	// The restored session and the token still work, and no password reached
	// the logs or the audit.
	sess := connectMCP(t, info.MCPURL, token)
	res := callTool(t, sess, "call", map[string]any{"service": "health", "tool": "whoami"})
	if res.IsError {
		t.Fatalf("MCP call after control unlock failed: %s", mcpErrorText(t, res))
	}
	out := logs.String()
	if strings.Contains(out, e2eAdminPassword) || strings.Contains(out, ctlWrongUnlockPassword) {
		t.Fatal("the logs carry an unlock password")
	}
	if liveStore == nil {
		t.Fatal("the test did not receive the live store")
	}
	rows, err := liveStore.AuditList(0, 50)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	for _, row := range rows {
		if strings.Contains(row.Tool, "unlock") {
			t.Fatalf("unlock wrote an audit row with tool %q", row.Tool)
		}
	}
	if err := h.stop(t); err != nil {
		t.Fatalf("stop: %v", err)
	}
}

func TestDaemonControlUnlockSharesThrottleWithDashboard(t *testing.T) {
	p := fakeportal.New(t)
	dir := seedDir(t, func(st *store.Store) {
		seedLogin(t, p, st)
	})
	d := testDeps(p)
	d.unlockPassword = ""
	h := startRun(t, testConfig(dir), d)
	info := h.waitReady(t)
	sock := filepath.Join(dir, "control.sock")
	control := ctlUnixClient(sock)

	for i := 1; i <= 3; i++ {
		resp, body := ctlDo(t, control, http.MethodPost, "/v1/unlock", ctlUnlockBody(t, ctlWrongUnlockPassword))
		if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), `"wrong_password"`) {
			t.Fatalf("control wrong unlock %d = %d %q, want 401", i, resp.StatusCode, string(body))
		}
	}
	dash := newE2EDashboard(t, info.DashboardURL)
	for i := 1; i <= 2; i++ {
		status, _ := dash.postForm("/login", url.Values{"password": {ctlWrongUnlockPassword}})
		if status != http.StatusUnauthorized {
			t.Fatalf("dashboard wrong login %d = %d, want 401", i, status)
		}
	}

	resp, body := ctlDo(t, control, http.MethodPost, "/v1/unlock", ctlUnlockBody(t, e2eAdminPassword))
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("shared throttle on control = %d %q, want 429", resp.StatusCode, string(body))
	}
	var answer controlUnlockAnswer
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("throttled answer is not JSON: %v", err)
	}
	if answer.Status != string(store.UnlockWait) || answer.WaitSeconds != 60 {
		t.Fatalf("shared throttle answer = %+v, want wait 60s", answer)
	}
	status, _ := dash.postForm("/login", url.Values{"password": {e2eAdminPassword}})
	if status != http.StatusTooManyRequests {
		t.Fatalf("shared throttle on dashboard = %d, want 429", status)
	}

	p.Clock.Advance(61 * time.Second)
	resp, body = ctlDo(t, control, http.MethodPost, "/v1/unlock", ctlUnlockBody(t, e2eAdminPassword))
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"unlocked"`) {
		t.Fatalf("unlock after throttle window = %d %q, want 200 unlocked", resp.StatusCode, string(body))
	}
	if err := h.stop(t); err != nil {
		t.Fatalf("stop: %v", err)
	}
}
