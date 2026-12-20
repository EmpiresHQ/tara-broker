package main

// The tests of "tara-brokerd agents install" run the command's function with an
// injected stdin, outputs, password reader and fake agents.Env, against an
// httptest server that implements the dashboard's JSON routes and the revoke
// route. No test contacts a real daemon or a real agent program, and no failure
// message prints a token, a cookie, the CSRF value or the password.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/agents"
)

const (
	testPassword = "admin-SENTINEL-password-0001"
	testCSRF     = "csrf-SENTINEL-value-0001"
	testCookie   = "session-SENTINEL-cookie-0001"
	testMCPURL   = "http://127.0.0.1:8787/mcp"
)

// tokenFor is the deterministic token the fake dashboard returns for a label.
func tokenFor(label string) string {
	return "tb_SENTINEL_" + label + "_token_0001"
}

// safe replaces every secret this file knows about so that a failure message
// never prints one.
func safe(s string) string {
	secrets := []string{testPassword, testCSRF, testCookie}
	for _, name := range []string{"claude", "codex", "hermes", "pi"} {
		secrets = append(secrets, tokenFor(name))
	}
	for _, secret := range secrets {
		s = strings.ReplaceAll(s, secret, "<secret>")
	}
	return s
}

// testActor is one identity the fake grants route reports.
type testActor struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Relation string `json:"relation"`
}

// testService is one service the fake grants route reports.
type testService struct {
	Name      string      `json:"name"`
	Title     string      `json:"title"`
	Connected bool        `json:"connected"`
	Actors    []testActor `json:"actors"`
}

// testGrants is the answer of GET /api/grants.
type testGrants struct {
	MCPURL   string        `json:"mcp_url"`
	Services []testService `json:"services"`
}

// testGrant is one grant of a token creation request.
type testGrant struct {
	Service string `json:"service"`
	Actor   string `json:"actor"`
}

// tokenCreation is one recorded POST /api/tokens.
type tokenCreation struct {
	Label  string
	Grants []testGrant
	ID     string
	Token  string
}

// requestRecord is one request the fake dashboard saw. Only header values and
// the revoke form's csrf value are kept; failure messages never print them.
type requestRecord struct {
	Method   string
	Path     string
	Origin   string
	XCSRF    string
	Cookie   string
	FormCSRF string
}

// fakeDashboard is an httptest server implementing the three JSON routes and
// the revoke route of the dashboard.
type fakeDashboard struct {
	server     *httptest.Server
	password   string
	csrf       string
	throttled  bool
	retryAfter int
	grants     testGrants

	mu             sync.Mutex
	requests       []requestRecord
	creations      []tokenCreation
	revoked        []string
	tokenFailure   map[string]bool
	revokeFail     bool
	revokeStatus   int
	revokeLocation string
}

// newFakeDashboard starts the server and registers its cleanup.
func newFakeDashboard(t *testing.T) *fakeDashboard {
	t.Helper()
	fd := &fakeDashboard{
		password:   testPassword,
		csrf:       testCSRF,
		retryAfter: 30,
		grants: testGrants{
			MCPURL: testMCPURL,
			Services: []testService{{
				Name:      "health",
				Title:     "Terviseportaal",
				Connected: true,
				Actors: []testActor{
					{ID: "id-self", Name: "Mari Tamm", Relation: "SELF"},
					{ID: "id-child", Name: "Mari Tamm Jr", Relation: "CHILD1"},
				},
			}},
		},
		tokenFailure:   make(map[string]bool),
		revokeStatus:   http.StatusSeeOther,
		revokeLocation: "/tokens",
	}
	fd.server = httptest.NewServer(http.HandlerFunc(fd.handle))
	t.Cleanup(fd.server.Close)
	return fd
}

func (fd *fakeDashboard) url() string { return fd.server.URL }

func (fd *fakeDashboard) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// authed reports whether the request carries the session cookie.
func (fd *fakeDashboard) authed(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Cookie"), "tb_admin="+testCookie)
}

// originOK reports whether the request carries the dashboard's own Origin.
func (fd *fakeDashboard) originOK(r *http.Request) bool {
	return r.Header.Get("Origin") == fd.url()
}

func (fd *fakeDashboard) handle(w http.ResponseWriter, r *http.Request) {
	rec := requestRecord{
		Method: r.Method,
		Path:   r.URL.Path,
		Origin: r.Header.Get("Origin"),
		XCSRF:  r.Header.Get("X-CSRF-Token"),
		Cookie: r.Header.Get("Cookie"),
	}
	if strings.HasPrefix(r.URL.Path, "/tokens/") && strings.HasSuffix(r.URL.Path, "/revoke") {
		_ = r.ParseForm()
		rec.FormCSRF = r.PostFormValue("csrf")
	}

	fd.mu.Lock()
	fd.requests = append(fd.requests, rec)
	throttled := fd.throttled
	retryAfter := fd.retryAfter
	grants := fd.grants
	revokeFail := fd.revokeFail
	revokeStatus := fd.revokeStatus
	revokeLocation := fd.revokeLocation
	fd.mu.Unlock()

	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/login":
		if throttled {
			fd.writeJSON(w, http.StatusTooManyRequests, map[string]any{
				"error":               "too many attempts",
				"retry_after_seconds": retryAfter,
			})
			return
		}
		var body struct {
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			fd.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
			return
		}
		if body.Password != fd.password {
			fd.writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "wrong password"})
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "tb_admin", Value: testCookie, Path: "/"})
		fd.writeJSON(w, http.StatusOK, map[string]string{"csrf": fd.csrf})

	case r.Method == http.MethodGet && r.URL.Path == "/api/grants":
		if !fd.authed(r) {
			fd.writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "not logged in"})
			return
		}
		fd.writeJSON(w, http.StatusOK, grants)

	case r.Method == http.MethodPost && r.URL.Path == "/api/tokens":
		if !fd.authed(r) || !fd.originOK(r) || r.Header.Get("X-CSRF-Token") != fd.csrf {
			fd.writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		var body struct {
			Label  string      `json:"label"`
			Grants []testGrant `json:"grants"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			fd.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
			return
		}
		id := fd.newTokenID(body.Label, body.Grants)
		if id == "" {
			fd.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			return
		}
		fd.writeJSON(w, http.StatusOK, map[string]string{"id": id, "token": tokenFor(labelAgent(body.Label))})

	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/tokens/") && strings.HasSuffix(r.URL.Path, "/revoke"):
		if !fd.authed(r) || !fd.originOK(r) || r.PostFormValue("csrf") != fd.csrf {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/tokens/"), "/revoke")
		if revokeFail {
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}
		if revokeStatus == http.StatusSeeOther && revokeLocation == "/tokens" {
			fd.mu.Lock()
			fd.revoked = append(fd.revoked, id)
			fd.mu.Unlock()
		}
		w.Header().Set("Location", revokeLocation)
		w.WriteHeader(revokeStatus)

	default:
		http.NotFound(w, r)
	}
}

// newTokenID records one creation and returns its id, or "" when the label was
// configured to fail.
func (fd *fakeDashboard) newTokenID(label string, grants []testGrant) string {
	fd.mu.Lock()
	defer fd.mu.Unlock()
	if fd.tokenFailure[label] {
		return ""
	}
	id := strconv.Itoa(100 + len(fd.creations))
	fd.creations = append(fd.creations, tokenCreation{
		Label:  label,
		Grants: append([]testGrant(nil), grants...),
		ID:     id,
		Token:  tokenFor(labelAgent(label)),
	})
	return id
}

func (fd *fakeDashboard) requestSnapshot() []requestRecord {
	fd.mu.Lock()
	defer fd.mu.Unlock()
	return append([]requestRecord(nil), fd.requests...)
}

func (fd *fakeDashboard) tokenCreations() []tokenCreation {
	fd.mu.Lock()
	defer fd.mu.Unlock()
	return append([]tokenCreation(nil), fd.creations...)
}

func (fd *fakeDashboard) revokedIDs() []string {
	fd.mu.Lock()
	defer fd.mu.Unlock()
	return append([]string(nil), fd.revoked...)
}

// agentRunner fakes agents.Env.Run and records every call.
type agentRunner struct {
	mu       sync.Mutex
	calls    []runnerCall
	failName string
}

type runnerCall struct {
	stdin string
	name  string
	args  []string
}

func (r *agentRunner) run(_ context.Context, stdin string, name string, args ...string) error {
	r.mu.Lock()
	r.calls = append(r.calls, runnerCall{stdin: stdin, name: name, args: append([]string(nil), args...)})
	fail := r.failName
	r.mu.Unlock()
	if fail != "" && name == fail {
		return errors.New("program failed")
	}
	return nil
}

func (r *agentRunner) snapshot() []runnerCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]runnerCall(nil), r.calls...)
}

// newFakeEnv builds an agents.Env whose home contains the directories of the
// installed agents that are detected by directory and whose LookPath knows
// the installed agents that are detected by program.
func newFakeEnv(t *testing.T, runner *agentRunner, installed ...string) agents.Env {
	t.Helper()
	home := t.TempDir()
	set := make(map[string]bool, len(installed))
	for _, name := range installed {
		set[name] = true
	}
	for name := range set {
		switch name {
		case "hermes":
			if err := os.MkdirAll(filepath.Join(home, ".hermes"), 0o755); err != nil {
				t.Fatalf("mkdir .hermes: %v", err)
			}
		case "pi":
			if err := os.MkdirAll(filepath.Join(home, ".pi", "agent"), 0o755); err != nil {
				t.Fatalf("mkdir .pi/agent: %v", err)
			}
		}
	}
	return agents.Env{
		Home: home,
		LookPath: func(name string) (string, error) {
			if set[name] {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		},
		Run: runner.run,
	}
}

// installResult is what one run of agentsInstall left behind.
type installResult struct {
	code   int
	stdout string
	stderr string
}

func (r installResult) combined() string { return r.stdout + r.stderr }

// scriptedPasswords is a password reader that returns the given values in
// order and records how many lines were read.
type scriptedPasswords struct {
	values      []string
	interactive bool
	calls       int
}

func (s *scriptedPasswords) read(io.Reader, *bufio.Reader, io.Writer) (string, bool, error) {
	s.calls++
	if s.calls > len(s.values) {
		return "", s.interactive, errors.New("test password reader exhausted")
	}
	return s.values[s.calls-1], s.interactive, nil
}

// runInstall runs the install function with the given flags, answers and
// password reader.
func runInstall(t *testing.T, env agents.Env, args []string, stdin, password string) installResult {
	t.Helper()
	return runInstallWithPasswords(t, env, args, stdin, &scriptedPasswords{values: []string{password}})
}

// runInstallWithPasswords runs the install function with a scripted password
// reader.
func runInstallWithPasswords(t *testing.T, env agents.Env, args []string, stdin string, passwords *scriptedPasswords) installResult {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := agentsInstall(
		args,
		strings.NewReader(stdin),
		&stdout,
		&stderr,
		env,
		passwords.read,
	)
	return installResult{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// twoServiceGrants is a dashboard answer with the owner in two services and a
// child in one.
func twoServiceGrants() testGrants {
	return testGrants{
		MCPURL: testMCPURL,
		Services: []testService{
			{
				Name:      "health",
				Title:     "Terviseportaal",
				Connected: true,
				Actors: []testActor{
					{ID: "id-self", Name: "Mari Maasikas", Relation: "SELF"},
					{ID: "id-child", Name: "Laps Maasikas", Relation: "CHILD1"},
				},
			},
			{
				Name:      "fines",
				Title:     "Politsei",
				Connected: true,
				Actors: []testActor{
					{ID: "id-self", Name: "Mari Maasikas", Relation: "SELF"},
				},
			},
		},
	}
}

const (
	personOwnerPrompt = "Give the agents access to Mari Maasikas (SELF) — health, fines? [Y/n] "
	personChildPrompt = "Give the agents access to Laps Maasikas (CHILD1) — health? [Y/n] "
)

// grantsString describes grants as service/actor pairs without printing any
// struct.
func grantsString(grants []testGrant) string {
	parts := make([]string, len(grants))
	for i, g := range grants {
		parts[i] = g.Service + "/" + g.Actor
	}
	return strings.Join(parts, ", ")
}

// countRequests counts the requests the fake dashboard saw for one method and
// path.
func countRequests(fd *fakeDashboard, method, path string) int {
	n := 0
	for _, r := range fd.requestSnapshot() {
		if r.Method == method && r.Path == path {
			n++
		}
	}
	return n
}

func assertGrants(t *testing.T, got []testGrant, want ...testGrant) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("grants = %s, want %s", grantsString(got), grantsString(want))
	}
}

func installArgs(url string, extra ...string) []string {
	return append([]string{"--dashboard", url}, extra...)
}

func skillPath(home, name string) string {
	switch name {
	case "claude":
		return filepath.Join(home, ".claude", "skills", "tara-broker", "SKILL.md")
	case "codex":
		return filepath.Join(home, ".codex", "skills", "tara-broker", "SKILL.md")
	case "hermes":
		return filepath.Join(home, ".hermes", "skills", "productivity", "tara-broker", "SKILL.md")
	case "pi":
		return filepath.Join(home, ".pi", "agent", "skills", "tara-broker", "SKILL.md")
	}
	return ""
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestInstallHappyPath(t *testing.T) {
	fd := newFakeDashboard(t)
	runner := &agentRunner{}
	env := newFakeEnv(t, runner, "claude", "pi")

	res := runInstall(t, env, installArgs(fd.url()), "all\ny\ny\n", testPassword)
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stdout=%q stderr=%q", res.code, safe(res.stdout), safe(res.stderr))
	}
	creations := fd.tokenCreations()
	if len(creations) != 2 {
		t.Fatalf("token creations = %d, want 2", len(creations))
	}
	wantLabels := []string{"claude", "pi"}
	for i, want := range wantLabels {
		if !regexp.MustCompile(`^` + want + ` \d{4}-\d{2}-\d{2} \d{6} [0-9a-f]{4}$`).MatchString(creations[i].Label) {
			t.Errorf("creation %d label = %q, want %q, the time and four hex digits", i, creations[i].Label, want)
		}
		if len(creations[i].Grants) != 2 {
			t.Fatalf("creation %d grants = %d, want 2", i, len(creations[i].Grants))
		}
		for j, g := range creations[i].Grants {
			if g.Service != "health" {
				t.Errorf("creation %d grant %d service = %q, want health", i, j, g.Service)
			}
		}
		if creations[i].Grants[0].Actor != "id-self" || creations[i].Grants[1].Actor != "id-child" {
			t.Errorf("creation %d actors = %q, %q; want id-self, id-child",
				i, creations[i].Grants[0].Actor, creations[i].Grants[1].Actor)
		}
	}
	for _, want := range []string{"claude: connected", "pi: connected"} {
		if !strings.Contains(res.stdout, want) {
			t.Errorf("stdout = %q, want it to contain %q", safe(res.stdout), want)
		}
	}
	const restart = "Agents that were already running must be restarted to see the new server."
	if !strings.Contains(res.stdout, restart) {
		t.Errorf("stdout = %q, want the restart sentence", safe(res.stdout))
	}
	for _, name := range []string{"claude", "pi"} {
		if !fileExists(skillPath(env.Home, name)) {
			t.Errorf("%s skill file was not written", name)
		}
	}
	if strings.Contains(res.combined(), tokenFor("claude")) || strings.Contains(res.combined(), tokenFor("pi")) {
		t.Error("a token appeared in the output of the happy path")
	}

	// Claude's registration carries the issued token only on stdin, in the
	// exact JSON document for the dashboard's MCP URL.
	claudeToken := creations[0].Token
	piToken := creations[1].Token
	calls := runner.snapshot()
	var addCall *runnerCall
	for i := range calls {
		if calls[i].name == "claude" && len(calls[i].args) > 1 && calls[i].args[1] == "add-json" {
			addCall = &calls[i]
			break
		}
	}
	if addCall == nil {
		t.Fatal("claude add-json was not run")
	}
	wantArgs := []string{"mcp", "add-json", "--scope", "user", "tara-broker", "-"}
	if !slices.Equal(addCall.args, wantArgs) {
		t.Errorf("claude add-json args = %q, want %q", addCall.args, wantArgs)
	}
	wantStdin := `{"type":"http","url":"` + fd.grants.MCPURL + `","headers":{"Authorization":"Bearer ` + claudeToken + `"}}`
	if addCall.stdin != wantStdin {
		t.Error("claude add-json stdin does not match the issued token and MCP URL")
	}
	for _, arg := range addCall.args {
		if strings.Contains(arg, claudeToken) {
			t.Error("the claude token appeared in a program argument")
		}
	}

	// Pi's saved configuration names the issued token and the dashboard's MCP
	// URL exactly.
	raw, err := os.ReadFile(filepath.Join(env.Home, ".pi", "agent", "mcp.json"))
	if err != nil {
		t.Fatalf("read pi mcp.json: %v", err)
	}
	wantPi := "{\n" +
		"  \"mcpServers\": {\n" +
		"    \"tara-broker\": {\n" +
		"      \"url\": \"" + fd.grants.MCPURL + "\",\n" +
		"      \"headers\": {\n" +
		"        \"Authorization\": \"Bearer " + piToken + "\"\n" +
		"      }\n" +
		"    }\n" +
		"  }\n" +
		"}\n"
	if string(raw) != wantPi {
		t.Errorf("pi mcp.json does not match the issued token and MCP URL: %q", safe(string(raw)))
	}
}

func TestInstallNothingFound(t *testing.T) {
	fd := newFakeDashboard(t)
	runner := &agentRunner{}
	env := newFakeEnv(t, runner)

	res := runInstall(t, env, installArgs(fd.url()), "", testPassword)
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1", res.code)
	}
	if !strings.Contains(res.combined(), "no supported agents found") {
		t.Errorf("output = %q, want it to say no supported agents were found", safe(res.combined()))
	}
	if len(fd.requestSnapshot()) != 0 {
		t.Errorf("requests = %d, want 0 when no agent is found", len(fd.requestSnapshot()))
	}
	if len(runner.snapshot()) != 0 {
		t.Errorf("runner calls = %d, want 0", len(runner.snapshot()))
	}
}

func TestInstallWrongPassword(t *testing.T) {
	fd := newFakeDashboard(t)
	runner := &agentRunner{}
	env := newFakeEnv(t, runner, "claude")

	const wrong = "wrong-SENTINEL-password-0002"
	res := runInstall(t, env, installArgs(fd.url()), "", wrong)
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1", res.code)
	}
	if !strings.Contains(res.combined(), "wrong password") {
		t.Errorf("output = %q, want it to say the password was wrong", safe(res.combined()))
	}
	if strings.Contains(res.combined(), wrong) {
		t.Error("the wrong password appeared in the output")
	}
	if len(fd.tokenCreations()) != 0 {
		t.Errorf("token creations = %d, want 0", len(fd.tokenCreations()))
	}
}

func TestInstallThrottled(t *testing.T) {
	fd := newFakeDashboard(t)
	fd.throttled = true
	fd.retryAfter = 42
	runner := &agentRunner{}
	env := newFakeEnv(t, runner, "claude")

	res := runInstall(t, env, installArgs(fd.url()), "", testPassword)
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1", res.code)
	}
	if !strings.Contains(res.combined(), "too many attempts") {
		t.Errorf("output = %q, want it to say there were too many attempts", safe(res.combined()))
	}
	if len(fd.tokenCreations()) != 0 {
		t.Errorf("token creations = %d, want 0", len(fd.tokenCreations()))
	}
}

// closedAddress starts a listener on 127.0.0.1 and closes it, so that a
// connection to the address is refused at once.
func closedAddress(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := "http://" + ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	return addr
}

func TestInstallDashboardDown(t *testing.T) {
	addr := closedAddress(t)
	runner := &agentRunner{}
	env := newFakeEnv(t, runner, "claude")

	res := runInstall(t, env, installArgs(addr), "", testPassword)
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1", res.code)
	}
	out := res.combined()
	if !strings.Contains(out, addr) {
		t.Errorf("output = %q, want it to name the address %q", safe(out), addr)
	}
	if !strings.Contains(out, "daemon must be running") {
		t.Errorf("output = %q, want it to say the daemon must be running", safe(out))
	}
}

func TestInstallNothingConnected(t *testing.T) {
	fd := newFakeDashboard(t)
	fd.grants.Services = []testService{{
		Name:      "health",
		Title:     "Terviseportaal",
		Connected: false,
		Actors:    []testActor{},
	}}
	runner := &agentRunner{}
	env := newFakeEnv(t, runner, "claude")

	res := runInstall(t, env, installArgs(fd.url()), "all\n", testPassword)
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1", res.code)
	}
	if !strings.Contains(res.combined(), "log in on the dashboard") {
		t.Errorf("output = %q, want it to say the owner must log in on the dashboard", safe(res.combined()))
	}
	if len(fd.tokenCreations()) != 0 {
		t.Errorf("token creations = %d, want 0", len(fd.tokenCreations()))
	}
}

func TestInstallAgentFlagUnknown(t *testing.T) {
	fd := newFakeDashboard(t)
	runner := &agentRunner{}
	env := newFakeEnv(t, runner, "claude")

	res := runInstall(t, env, installArgs(fd.url(), "--agent", "nope"), "", testPassword)
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1", res.code)
	}
	if !strings.Contains(res.combined(), "nope") {
		t.Errorf("output = %q, want it to name the unknown agent", safe(res.combined()))
	}
	if len(fd.tokenCreations()) != 0 {
		t.Errorf("token creations = %d, want 0", len(fd.tokenCreations()))
	}
	if len(fd.requestSnapshot()) != 0 {
		t.Errorf("requests = %d, want 0 for an unknown agent name", len(fd.requestSnapshot()))
	}
}

func TestInstallAgentFlagNotDetected(t *testing.T) {
	fd := newFakeDashboard(t)
	runner := &agentRunner{}
	env := newFakeEnv(t, runner, "claude")

	res := runInstall(t, env, installArgs(fd.url(), "--agent", "codex"), "", testPassword)
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1", res.code)
	}
	out := res.combined()
	if !strings.Contains(out, "codex") || !strings.Contains(out, "not installed") {
		t.Errorf("output = %q, want it to say codex is not installed", safe(out))
	}
	if len(fd.tokenCreations()) != 0 {
		t.Errorf("token creations = %d, want 0", len(fd.tokenCreations()))
	}
	if len(fd.requestSnapshot()) != 0 {
		t.Errorf("requests = %d, want 0 for an agent that is not detected", len(fd.requestSnapshot()))
	}
}

func TestInstallEmptyAnswerAsksAgain(t *testing.T) {
	fd := newFakeDashboard(t)
	runner := &agentRunner{}
	env := newFakeEnv(t, runner, "claude", "pi")

	res := runInstall(t, env, installArgs(fd.url()), "\n1\nmaybe\ny\nn\n", testPassword)
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, safe(res.stderr))
	}
	creations := fd.tokenCreations()
	if len(creations) != 1 {
		t.Fatalf("token creations = %d, want 1", len(creations))
	}
	if labelAgent(creations[0].Label) != "claude" {
		t.Errorf("creation label = %q, want claude", creations[0].Label)
	}
	assertGrants(t, creations[0].Grants, testGrant{Service: "health", Actor: "id-self"})
	if got := strings.Count(res.stderr, "Agents to connect"); got < 2 {
		t.Errorf("the agents question was printed %d times, want at least 2 after an empty answer", got)
	}
	if got := strings.Count(res.stderr, "Give the agents access"); got < 3 {
		t.Errorf("the people question was printed %d times, want at least 3 (one repeated answer)", got)
	}
}

func TestInstallAsksPerPerson(t *testing.T) {
	fd := newFakeDashboard(t)
	fd.grants = twoServiceGrants()
	runner := &agentRunner{}
	env := newFakeEnv(t, runner, "claude")

	res := runInstall(t, env, installArgs(fd.url(), "--agent", "claude"), "y\ny\n", testPassword)
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, safe(res.stderr))
	}
	if want := personOwnerPrompt + personChildPrompt; res.stderr != want {
		t.Errorf("stderr = %q, want %q", safe(res.stderr), want)
	}
	creations := fd.tokenCreations()
	if len(creations) != 1 {
		t.Fatalf("token creations = %d, want 1", len(creations))
	}
	assertGrants(t, creations[0].Grants,
		testGrant{Service: "health", Actor: "id-self"},
		testGrant{Service: "fines", Actor: "id-self"},
		testGrant{Service: "health", Actor: "id-child"},
	)
}

func TestInstallPersonEnterIsYes(t *testing.T) {
	fd := newFakeDashboard(t)
	fd.grants = twoServiceGrants()
	runner := &agentRunner{}
	env := newFakeEnv(t, runner, "claude")

	res := runInstall(t, env, installArgs(fd.url(), "--agent", "claude"), "\n\n", testPassword)
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, safe(res.stderr))
	}
	if want := personOwnerPrompt + personChildPrompt; res.stderr != want {
		t.Errorf("stderr = %q, want %q", safe(res.stderr), want)
	}
	creations := fd.tokenCreations()
	if len(creations) != 1 {
		t.Fatalf("token creations = %d, want 1", len(creations))
	}
	assertGrants(t, creations[0].Grants,
		testGrant{Service: "health", Actor: "id-self"},
		testGrant{Service: "fines", Actor: "id-self"},
		testGrant{Service: "health", Actor: "id-child"},
	)
}

func TestInstallPersonNo(t *testing.T) {
	for _, answer := range []string{"n", "no", "NO"} {
		t.Run(answer, func(t *testing.T) {
			fd := newFakeDashboard(t)
			fd.grants = twoServiceGrants()
			runner := &agentRunner{}
			env := newFakeEnv(t, runner, "claude")

			res := runInstall(t, env, installArgs(fd.url(), "--agent", "claude"), "y\n"+answer+"\n", testPassword)
			if res.code != 0 {
				t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, safe(res.stderr))
			}
			if want := personOwnerPrompt + personChildPrompt; res.stderr != want {
				t.Errorf("stderr = %q, want %q", safe(res.stderr), want)
			}
			creations := fd.tokenCreations()
			if len(creations) != 1 {
				t.Fatalf("token creations = %d, want 1", len(creations))
			}
			assertGrants(t, creations[0].Grants,
				testGrant{Service: "health", Actor: "id-self"},
				testGrant{Service: "fines", Actor: "id-self"},
			)
		})
	}
}

func TestInstallPersonAskedAgain(t *testing.T) {
	fd := newFakeDashboard(t)
	fd.grants = twoServiceGrants()
	runner := &agentRunner{}
	env := newFakeEnv(t, runner, "claude")

	res := runInstall(t, env, installArgs(fd.url(), "--agent", "claude"), "maybe\ny\nn\n", testPassword)
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, safe(res.stderr))
	}
	if want := personOwnerPrompt + personOwnerPrompt + personChildPrompt; res.stderr != want {
		t.Errorf("stderr = %q, want %q", safe(res.stderr), want)
	}
	creations := fd.tokenCreations()
	if len(creations) != 1 {
		t.Fatalf("token creations = %d, want 1", len(creations))
	}
	assertGrants(t, creations[0].Grants,
		testGrant{Service: "health", Actor: "id-self"},
		testGrant{Service: "fines", Actor: "id-self"},
	)
}

func TestInstallNoPersonChosen(t *testing.T) {
	fd := newFakeDashboard(t)
	fd.grants = twoServiceGrants()
	runner := &agentRunner{}
	env := newFakeEnv(t, runner, "claude")

	res := runInstall(t, env, installArgs(fd.url(), "--agent", "claude"), "n\nn\n", testPassword)
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1", res.code)
	}
	want := personOwnerPrompt + personChildPrompt + "tara-brokerd: no person chosen; nothing was created\n"
	if res.stderr != want {
		t.Errorf("stderr = %q, want %q", safe(res.stderr), want)
	}
	for _, want := range []string{"connected", "granted", "restarted"} {
		if strings.Contains(res.stdout, want) {
			t.Errorf("stdout = %q, want it not to mention %q", safe(res.stdout), want)
		}
	}
	if len(fd.tokenCreations()) != 0 {
		t.Errorf("token creations = %d, want 0", len(fd.tokenCreations()))
	}
	if len(runner.snapshot()) != 0 {
		t.Errorf("runner calls = %d, want 0", len(runner.snapshot()))
	}
	if fileExists(skillPath(env.Home, "claude")) {
		t.Error("the claude skill file was written with no person chosen")
	}
}

func TestInstallEveryoneFlag(t *testing.T) {
	fd := newFakeDashboard(t)
	fd.grants = twoServiceGrants()
	runner := &agentRunner{}
	env := newFakeEnv(t, runner, "claude")

	res := runInstall(t, env, installArgs(fd.url(), "--agent", "claude", "--everyone"), "", testPassword)
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stdout=%q stderr=%q", res.code, safe(res.stdout), safe(res.stderr))
	}
	if res.stderr != "" {
		t.Errorf("stderr = %q, want no question and nothing else", safe(res.stderr))
	}
	creations := fd.tokenCreations()
	if len(creations) != 1 {
		t.Fatalf("token creations = %d, want 1", len(creations))
	}
	assertGrants(t, creations[0].Grants,
		testGrant{Service: "health", Actor: "id-self"},
		testGrant{Service: "fines", Actor: "id-self"},
		testGrant{Service: "health", Actor: "id-child"},
	)
	want := "granted: Mari Maasikas (SELF) — health, fines\ngranted: Laps Maasikas (CHILD1) — health\n"
	if !strings.Contains(res.stdout, want) {
		t.Errorf("stdout = %q, want it to contain %q", safe(res.stdout), want)
	}
}

func TestInstallEveryoneNoGrantedWhenInstallFails(t *testing.T) {
	fd := newFakeDashboard(t)
	fd.grants = twoServiceGrants()
	runner := &agentRunner{failName: "claude"}
	env := newFakeEnv(t, runner, "claude")

	res := runInstall(t, env, installArgs(fd.url(), "--agent", "claude", "--everyone"), "", testPassword)
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1", res.code)
	}
	if strings.Contains(res.stdout, "granted:") {
		t.Errorf("stdout = %q, want no granted: line when the only installation failed", safe(res.stdout))
	}
	creations := fd.tokenCreations()
	if len(creations) != 1 {
		t.Fatalf("token creations = %d, want 1", len(creations))
	}
	revoked := fd.revokedIDs()
	if len(revoked) != 1 || revoked[0] != creations[0].ID {
		t.Errorf("revoked ids = %d entries, want the failed token's id", len(revoked))
	}
	if !strings.Contains(res.stdout, "claude: failed:") {
		t.Errorf("stdout = %q, want the installation failure", safe(res.stdout))
	}
}

func TestInstallWrongPasswordRetries(t *testing.T) {
	const (
		wrong1 = "wrong-SENTINEL-password-0002"
		wrong2 = "wrong-SENTINEL-password-0003"
		wrong3 = "wrong-SENTINEL-password-0004"
	)

	t.Run("two wrong then right", func(t *testing.T) {
		fd := newFakeDashboard(t)
		fd.grants = twoServiceGrants()
		runner := &agentRunner{}
		env := newFakeEnv(t, runner, "claude")
		passwords := &scriptedPasswords{
			interactive: true,
			values:      []string{wrong1, wrong2, testPassword},
		}

		res := runInstallWithPasswords(t, env, installArgs(fd.url(), "--agent", "claude"), "y\ny\n", passwords)
		if res.code != 0 {
			t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, safe(res.stderr))
		}
		if passwords.calls != 3 {
			t.Errorf("password reads = %d, want 3", passwords.calls)
		}
		if got := countRequests(fd, http.MethodPost, "/api/login"); got != 3 {
			t.Errorf("login requests = %d, want 3", got)
		}
		if len(fd.tokenCreations()) != 1 {
			t.Errorf("token creations = %d, want 1", len(fd.tokenCreations()))
		}
		want := "wrong password\nwrong password\n" + personOwnerPrompt + personChildPrompt
		if res.stderr != want {
			t.Errorf("stderr = %q, want %q", safe(res.stderr), want)
		}
		for _, secret := range []string{wrong1, wrong2, testPassword} {
			if strings.Contains(res.combined(), secret) {
				t.Error("a password appeared in the output")
			}
		}
	})

	t.Run("three wrong", func(t *testing.T) {
		fd := newFakeDashboard(t)
		runner := &agentRunner{}
		env := newFakeEnv(t, runner, "claude")
		passwords := &scriptedPasswords{
			interactive: true,
			values:      []string{wrong1, wrong2, wrong3},
		}

		res := runInstallWithPasswords(t, env, installArgs(fd.url(), "--agent", "claude"), "", passwords)
		if res.code != 1 {
			t.Fatalf("exit code = %d, want 1", res.code)
		}
		if passwords.calls != 3 {
			t.Errorf("password reads = %d, want 3", passwords.calls)
		}
		if got := countRequests(fd, http.MethodPost, "/api/login"); got != 3 {
			t.Errorf("login requests = %d, want 3", got)
		}
		if len(fd.tokenCreations()) != 0 {
			t.Errorf("token creations = %d, want 0", len(fd.tokenCreations()))
		}
		want := "wrong password\nwrong password\ntara-brokerd: wrong password\n"
		if res.stderr != want {
			t.Errorf("stderr = %q, want %q", safe(res.stderr), want)
		}
		for _, secret := range []string{wrong1, wrong2, wrong3} {
			if strings.Contains(res.combined(), secret) {
				t.Error("a password appeared in the output")
			}
		}
	})
}

func TestInstallThrottledNoRetry(t *testing.T) {
	fd := newFakeDashboard(t)
	fd.throttled = true
	fd.retryAfter = 42
	runner := &agentRunner{}
	env := newFakeEnv(t, runner, "claude")
	passwords := &scriptedPasswords{
		interactive: true,
		values:      []string{testPassword, testPassword, testPassword},
	}

	res := runInstallWithPasswords(t, env, installArgs(fd.url(), "--agent", "claude"), "", passwords)
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1", res.code)
	}
	if passwords.calls != 1 {
		t.Errorf("password reads = %d, want 1", passwords.calls)
	}
	if got := countRequests(fd, http.MethodPost, "/api/login"); got != 1 {
		t.Errorf("login requests = %d, want 1", got)
	}
	if len(fd.tokenCreations()) != 0 {
		t.Errorf("token creations = %d, want 0", len(fd.tokenCreations()))
	}
	want := "tara-brokerd: too many attempts; try again in 42 seconds\n"
	if res.stderr != want {
		t.Errorf("stderr = %q, want %q", safe(res.stderr), want)
	}
}

func TestInstallPipedPasswordOneAttempt(t *testing.T) {
	fd := newFakeDashboard(t)
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".pi", "agent"), 0o755); err != nil {
		t.Fatalf("mkdir .pi/agent: %v", err)
	}
	pathDir := t.TempDir()
	const wrong = "wrong-SENTINEL-password-0005"
	answerFile := filepath.Join(t.TempDir(), "answers")
	if err := os.WriteFile(answerFile, []byte(wrong+"\n"+testPassword+"\ny\ny\n"), 0o600); err != nil {
		t.Fatalf("write answers file: %v", err)
	}
	stdin, err := os.Open(answerFile)
	if err != nil {
		t.Fatalf("open answers file: %v", err)
	}
	defer stdin.Close()

	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binaryPath, "agents", "install", "--dashboard", fd.url(), "--agent", "pi")
	cmd.Env = []string{"HOME=" + home, "PATH=" + pathDir}
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	err = cmd.Run()
	if err == nil {
		t.Fatalf("agents install succeeded on a wrong piped password; stdout=%q stderr=%q",
			safe(stdout.String()), safe(stderr.String()))
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("agents install error = %v, want exit code 1", err)
	}
	if got := countRequests(fd, http.MethodPost, "/api/login"); got != 1 {
		t.Errorf("login requests = %d, want 1 from a pipe", got)
	}
	if len(fd.tokenCreations()) != 0 {
		t.Errorf("token creations = %d, want 0", len(fd.tokenCreations()))
	}
	out := stdout.String() + stderr.String()
	if !strings.Contains(out, "wrong password") {
		t.Errorf("output = %q, want it to say the password was wrong", safe(out))
	}
	if strings.Contains(out, wrong) || strings.Contains(out, testPassword) {
		t.Error("a password appeared in the output")
	}
}

func TestInstallChoosesSubset(t *testing.T) {
	fd := newFakeDashboard(t)
	runner := &agentRunner{}
	env := newFakeEnv(t, runner, "claude", "pi")

	res := runInstall(t, env, installArgs(fd.url()), "2\ny\ny\n", testPassword)
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, safe(res.stderr))
	}
	creations := fd.tokenCreations()
	if len(creations) != 1 {
		t.Fatalf("token creations = %d, want 1", len(creations))
	}
	if labelAgent(creations[0].Label) != "pi" {
		t.Errorf("creation label = %q, want pi (the second agent)", creations[0].Label)
	}
	if !fileExists(skillPath(env.Home, "pi")) {
		t.Error("the pi skill file was not written")
	}
	if fileExists(skillPath(env.Home, "claude")) {
		t.Error("the claude skill file exists, want only the chosen agent installed")
	}
	for _, c := range runner.snapshot() {
		if c.name == "claude" {
			t.Error("the claude program was run, want only the chosen agent installed")
		}
	}
}

func TestInstallRevokesOnFailure(t *testing.T) {
	fd := newFakeDashboard(t)
	runner := &agentRunner{failName: "claude"}
	env := newFakeEnv(t, runner, "claude", "pi")

	res := runInstall(t, env, installArgs(fd.url()), "all\ny\ny\n", testPassword)
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1", res.code)
	}
	creations := fd.tokenCreations()
	if len(creations) != 2 {
		t.Fatalf("token creations = %d, want 2", len(creations))
	}
	if labelAgent(creations[0].Label) != "claude" || labelAgent(creations[1].Label) != "pi" {
		t.Fatalf("creation labels = %q, %q; want claude then pi", creations[0].Label, creations[1].Label)
	}
	claudeID, piToken := creations[0].ID, creations[1].Token
	revoked := fd.revokedIDs()
	if len(revoked) != 1 || revoked[0] != claudeID {
		t.Errorf("revoked ids = %d entries, want only the first agent's token id", len(revoked))
	}
	if !strings.Contains(res.stdout, "claude: failed:") {
		t.Errorf("stdout = %q, want the first agent failed", safe(res.stdout))
	}
	if !strings.Contains(res.stdout, "pi: connected") {
		t.Errorf("stdout = %q, want the second agent connected after the first failed", safe(res.stdout))
	}
	if !fileExists(skillPath(env.Home, "pi")) {
		t.Error("the second agent's skill file was not written after the first failed")
	}
	raw, err := os.ReadFile(filepath.Join(env.Home, ".pi", "agent", "mcp.json"))
	if err != nil {
		t.Fatalf("read pi mcp.json: %v", err)
	}
	if !strings.Contains(string(raw), piToken) || !strings.Contains(string(raw), fd.grants.MCPURL) {
		t.Errorf("pi mcp.json does not carry the issued token and MCP URL: %q", safe(string(raw)))
	}
	if fileExists(skillPath(env.Home, "claude")) {
		t.Error("the failed agent's skill file was written")
	}
	const restart = "Agents that were already running must be restarted to see the new server."
	if !strings.Contains(res.stdout, restart) {
		t.Errorf("stdout = %q, want the restart sentence", safe(res.stdout))
	}
	if strings.Contains(res.combined(), creations[0].Token) || strings.Contains(res.combined(), piToken) {
		t.Error("a token appeared in the output after a failed install")
	}
}

func TestInstallRevokeRequiresTokensRedirect(t *testing.T) {
	cases := []struct {
		name        string
		location    string
		wantWarning bool
		wantRevoked bool
	}{
		{name: "redirect to tokens confirms revocation", location: "/tokens", wantWarning: false, wantRevoked: true},
		{name: "redirect to login is not revocation", location: "/login", wantWarning: true, wantRevoked: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fd := newFakeDashboard(t)
			fd.revokeLocation = c.location
			runner := &agentRunner{failName: "claude"}
			env := newFakeEnv(t, runner, "claude", "pi")

			res := runInstall(t, env, installArgs(fd.url()), "all\ny\ny\n", testPassword)
			if res.code != 1 {
				t.Fatalf("exit code = %d, want 1", res.code)
			}
			out := res.combined()
			hasWarning := strings.Contains(out, "the token could not be revoked")
			if hasWarning != c.wantWarning {
				t.Errorf("revocation warning = %v, want %v", hasWarning, c.wantWarning)
			}
			if got := len(fd.revokedIDs()); (got > 0) != c.wantRevoked {
				t.Errorf("recorded revocations = %d, want revoked %v", got, c.wantRevoked)
			}
		})
	}
}

func TestInstallPipedPasswordAndAnswersShareReader(t *testing.T) {
	fd := newFakeDashboard(t)
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".pi", "agent"), 0o755); err != nil {
		t.Fatalf("mkdir .pi/agent: %v", err)
	}
	pathDir := t.TempDir()
	answerFile := filepath.Join(t.TempDir(), "answers")
	if err := os.WriteFile(answerFile, []byte(testPassword+"\nall\ny\ny\n"), 0o600); err != nil {
		t.Fatalf("write answers file: %v", err)
	}
	stdin, err := os.Open(answerFile)
	if err != nil {
		t.Fatalf("open answers file: %v", err)
	}
	defer stdin.Close()

	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binaryPath, "agents", "install", "--dashboard", fd.url())
	cmd.Env = []string{"HOME=" + home, "PATH=" + pathDir}
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	if err := cmd.Run(); err != nil {
		t.Fatalf("tara-brokerd agents install: %v; stdout=%q stderr=%q",
			err, safe(stdout.String()), safe(stderr.String()))
	}
	creations := fd.tokenCreations()
	if len(creations) != 1 || labelAgent(creations[0].Label) != "pi" {
		t.Fatalf("token creations = %d, want one pi token", len(creations))
	}
	if len(creations[0].Grants) != 2 {
		t.Errorf("creation grants = %d, want the two selected actors", len(creations[0].Grants))
	}
	raw, err := os.ReadFile(filepath.Join(home, ".pi", "agent", "mcp.json"))
	if err != nil {
		t.Fatalf("read pi mcp.json: %v", err)
	}
	if !strings.Contains(string(raw), creations[0].Token) || !strings.Contains(string(raw), fd.grants.MCPURL) {
		t.Errorf("pi mcp.json does not carry the issued token and MCP URL: %q", safe(string(raw)))
	}
	out := stdout.String() + stderr.String()
	if !strings.Contains(stdout.String(), "pi: connected") {
		t.Errorf("stdout = %q, want pi connected", safe(stdout.String()))
	}
	if strings.Contains(out, testPassword) || strings.Contains(out, creations[0].Token) {
		t.Error("the password or token appeared in the output")
	}
}

func TestInstallDryRun(t *testing.T) {
	fd := newFakeDashboard(t)
	runner := &agentRunner{}
	env := newFakeEnv(t, runner, "claude", "pi")

	res := runInstall(t, env, installArgs(fd.url(), "--dry-run"), "all\ny\ny\n", testPassword)
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, safe(res.stderr))
	}
	if len(fd.tokenCreations()) != 0 {
		t.Errorf("token creations = %d, want 0 in a dry run", len(fd.tokenCreations()))
	}
	if len(runner.snapshot()) != 0 {
		t.Errorf("runner calls = %d, want 0 in a dry run", len(runner.snapshot()))
	}
	for _, name := range []string{"claude", "pi"} {
		if fileExists(skillPath(env.Home, name)) {
			t.Errorf("%s skill file was written in a dry run", name)
		}
	}
	if fileExists(filepath.Join(env.Home, ".pi", "agent", "mcp.json")) {
		t.Error("pi mcp.json was written in a dry run")
	}
	if got := len(fd.requestSnapshot()); got != 2 {
		t.Errorf("requests = %d, want 2 (login and grants) in a dry run", got)
	}
	out := res.combined()
	if !strings.Contains(out, "would") {
		t.Errorf("output = %q, want it to say what would be done", safe(out))
	}
	for _, want := range []string{
		"would grant health: Mari Tamm (SELF)",
		"would grant health: Mari Tamm Jr (CHILD1)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output = %q, want it to contain %q", safe(out), want)
		}
	}
	for _, name := range []string{"claude", "pi"} {
		if !strings.Contains(out, name) {
			t.Errorf("output = %q, want it to mention %s", safe(out), name)
		}
	}
	if strings.Contains(out, tokenFor("claude")) || strings.Contains(out, tokenFor("pi")) {
		t.Error("a token appeared in the dry-run output")
	}
}

func TestInstallCodexShowsTokenOnce(t *testing.T) {
	fd := newFakeDashboard(t)
	runner := &agentRunner{}
	env := newFakeEnv(t, runner, "codex")

	res := runInstall(t, env, installArgs(fd.url()), "all\ny\ny\n", testPassword)
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, safe(res.stderr))
	}
	creations := fd.tokenCreations()
	if len(creations) != 1 || labelAgent(creations[0].Label) != "codex" {
		t.Fatalf("token creations = %d, want one codex token", len(creations))
	}
	tok := tokenFor("codex")
	if got := strings.Count(res.combined(), tok); got != 1 {
		t.Errorf("the codex token appears %d times in the output, want exactly 1", got)
	}
	if !strings.Contains(res.stdout, "Shown once:\n"+tok+"\n") {
		t.Errorf("stdout = %q, want the token on its own line after Shown once:", safe(res.stdout))
	}
	const note = "Codex reads the token from the environment variable TARA_BROKER_TOKEN. Set it where Codex starts from."
	if !strings.Contains(res.stdout, note) {
		t.Errorf("stdout = %q, want the codex note", safe(res.stdout))
	}
	if strings.Contains(res.stderr, tok) {
		t.Error("the codex token appeared on standard error")
	}
}

func TestInstallOutputCarriesNoSecrets(t *testing.T) {
	for _, name := range []string{"claude", "hermes", "pi"} {
		t.Run(name, func(t *testing.T) {
			fd := newFakeDashboard(t)
			runner := &agentRunner{}
			env := newFakeEnv(t, runner, name)

			res := runInstall(t, env, installArgs(fd.url()), "all\ny\ny\n", testPassword)
			if res.code != 0 {
				t.Fatalf("exit code = %d, want 0; stdout=%q stderr=%q",
					res.code, safe(res.stdout), safe(res.stderr))
			}
			creations := fd.tokenCreations()
			if len(creations) != 1 || labelAgent(creations[0].Label) != name {
				t.Fatalf("token creations = %d, want one %s token", len(creations), name)
			}
			if !strings.Contains(res.stdout, name+": connected") {
				t.Errorf("stdout = %q, want %s connected", safe(res.stdout), name)
			}
			out := res.combined()
			if strings.Contains(out, tokenFor(name)) {
				t.Error("the token appeared in the output")
			}
			if strings.Contains(out, testPassword) {
				t.Error("the password appeared in the output")
			}
		})
	}
}

func TestInstallSendsOriginAndCSRF(t *testing.T) {
	fd := newFakeDashboard(t)
	runner := &agentRunner{failName: "codex"}
	env := newFakeEnv(t, runner, "claude", "codex")

	_ = runInstall(t, env, installArgs(fd.url()), "all\ny\ny\n", testPassword)

	requests := fd.requestSnapshot()
	var login, grants, revoke *requestRecord
	var tokenPosts []requestRecord
	for i := range requests {
		r := &requests[i]
		switch {
		case r.Method == http.MethodPost && r.Path == "/api/login":
			login = r
		case r.Method == http.MethodGet && r.Path == "/api/grants":
			grants = r
		case r.Method == http.MethodPost && r.Path == "/api/tokens":
			tokenPosts = append(tokenPosts, *r)
		case r.Method == http.MethodPost && strings.HasSuffix(r.Path, "/revoke"):
			revoke = r
		}
	}
	if login == nil {
		t.Fatal("no POST /api/login request")
	}
	if login.Origin != fd.url() {
		t.Error("POST /api/login did not carry the dashboard address as Origin")
	}
	if grants == nil {
		t.Fatal("no GET /api/grants request")
	}
	if !strings.Contains(grants.Cookie, "tb_admin="+testCookie) {
		t.Error("GET /api/grants did not carry the session cookie")
	}
	if len(tokenPosts) != 2 {
		t.Fatalf("POST /api/tokens requests = %d, want 2", len(tokenPosts))
	}
	for i, r := range tokenPosts {
		if r.Origin != fd.url() {
			t.Errorf("POST /api/tokens request %d did not carry the dashboard Origin", i)
		}
		if r.XCSRF != testCSRF {
			t.Errorf("POST /api/tokens request %d did not carry the session CSRF header", i)
		}
		if !strings.Contains(r.Cookie, "tb_admin="+testCookie) {
			t.Errorf("POST /api/tokens request %d did not carry the session cookie", i)
		}
	}
	if revoke == nil {
		t.Fatal("no revoke request")
	}
	if revoke.Origin != fd.url() {
		t.Error("the revoke request did not carry the dashboard Origin")
	}
	if revoke.FormCSRF != testCSRF {
		t.Error("the revoke request did not carry the session CSRF form value")
	}
	if !strings.Contains(revoke.Cookie, "tb_admin="+testCookie) {
		t.Error("the revoke request did not carry the session cookie")
	}
}

// labelAgent is the agent a token label was made for: the label is the agent's
// name followed by the time.
func labelAgent(label string) string {
	name, _, _ := strings.Cut(label, " ")
	return name
}

// TestTokenLabel pins the shape of a label: the agent, the time and a random
// tail, in the characters the dashboard accepts, and never the same twice.
func TestTokenLabel(t *testing.T) {
	at := time.Date(2026, 12, 14, 22, 18, 5, 0, time.UTC)
	shape := regexp.MustCompile(`^claude 2026-12-14 221805 [0-9a-f]{4}$`)
	seen := map[string]bool{}
	for i := 0; i < 20; i++ {
		got := tokenLabel("claude", at)
		if !shape.MatchString(got) {
			t.Fatalf("tokenLabel = %q, want the agent, the time and four hex digits", got)
		}
		seen[got] = true
	}
	if len(seen) < 2 {
		t.Error("twenty labels of the same second are all equal")
	}
}

// writeSavedDashboardFile writes addresses.json into dir naming dashboardAddr
// as the dashboard, and returns the path of the file.
func writeSavedDashboardFile(t *testing.T, dir, dashboardAddr string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("creating the state directory: %v", err)
	}
	path := filepath.Join(dir, "addresses.json")
	content := `{"mcp_addr":"127.0.0.1:8787","dashboard_addr":"` + dashboardAddr + `"}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("writing addresses.json: %v", err)
	}
	return path
}

// hostOfURL is the host:port part of an http URL.
func hostOfURL(t *testing.T, url string) string {
	t.Helper()
	host, ok := strings.CutPrefix(url, "http://")
	if !ok || host == "" {
		t.Fatalf("the fake dashboard URL %q has no http host", url)
	}
	return host
}

func TestInstallReadsSavedDashboard(t *testing.T) {
	t.Run("state-dir flag", func(t *testing.T) {
		fd := newFakeDashboard(t)
		runner := &agentRunner{}
		env := newFakeEnv(t, runner, "claude")
		t.Setenv("TARA_BROKERD_DASHBOARD_ADDR", "")
		stateDir := filepath.Join(t.TempDir(), "state")
		writeSavedDashboardFile(t, stateDir, hostOfURL(t, fd.url()))

		res := runInstall(t, env, []string{"--agent", "claude", "--everyone", "--state-dir", stateDir}, "", testPassword)
		if res.code != 0 {
			t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, safe(res.stderr))
		}
		if got := countRequests(fd, http.MethodPost, "/api/login"); got != 1 {
			t.Errorf("login requests at the saved dashboard address = %d, want 1", got)
		}
		if len(fd.tokenCreations()) != 1 {
			t.Errorf("token creations = %d, want 1", len(fd.tokenCreations()))
		}
	})

	t.Run("default state dir", func(t *testing.T) {
		fd := newFakeDashboard(t)
		runner := &agentRunner{}
		env := newFakeEnv(t, runner, "claude")
		base := t.TempDir()
		t.Setenv("XDG_STATE_HOME", base)
		t.Setenv("TARA_BROKERD_DASHBOARD_ADDR", "")
		t.Setenv("TARA_BROKERD_STATE_DIR", "")
		writeSavedDashboardFile(t, filepath.Join(base, "tara-brokerd"), hostOfURL(t, fd.url()))

		res := runInstall(t, env, []string{"--agent", "claude", "--everyone"}, "", testPassword)
		if res.code != 0 {
			t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, safe(res.stderr))
		}
		if got := countRequests(fd, http.MethodPost, "/api/login"); got != 1 {
			t.Errorf("login requests at the saved dashboard address = %d, want 1", got)
		}
		if len(fd.tokenCreations()) != 1 {
			t.Errorf("token creations = %d, want 1", len(fd.tokenCreations()))
		}
	})

	t.Run("damaged file", func(t *testing.T) {
		runner := &agentRunner{}
		env := newFakeEnv(t, runner, "claude")
		t.Setenv("TARA_BROKERD_DASHBOARD_ADDR", "")
		stateDir := filepath.Join(t.TempDir(), "state")
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			t.Fatalf("creating the state directory: %v", err)
		}
		if err := os.WriteFile(filepath.Join(stateDir, "addresses.json"), []byte("{"), 0o600); err != nil {
			t.Fatalf("writing addresses.json: %v", err)
		}

		res := runInstall(t, env, []string{"--agent", "claude", "--everyone", "--state-dir", stateDir}, "", testPassword)
		if res.code != 1 {
			t.Fatalf("exit code = %d, want 1", res.code)
		}
		want := "tara-brokerd: addresses.json in " + stateDir + " is damaged; remove it or start with -mcp-addr and -dashboard-addr\n"
		if res.stderr != want {
			t.Errorf("stderr = %q, want %q", safe(res.stderr), want)
		}
		if len(runner.snapshot()) != 0 {
			t.Errorf("runner calls = %d, want 0 for a damaged addresses file", len(runner.snapshot()))
		}
	})
}

func TestInstallDashboardFlagWins(t *testing.T) {
	chosen := newFakeDashboard(t)
	other := newFakeDashboard(t)
	runner := &agentRunner{}
	env := newFakeEnv(t, runner, "claude")
	stateDir := filepath.Join(t.TempDir(), "state")
	savedPath := writeSavedDashboardFile(t, stateDir, hostOfURL(t, other.url()))
	before, err := os.ReadFile(savedPath)
	if err != nil {
		t.Fatalf("reading the saved addresses file: %v", err)
	}

	res := runInstall(t, env, []string{"--dashboard", chosen.url(), "--agent", "claude", "--everyone", "--state-dir", stateDir}, "", testPassword)
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, safe(res.stderr))
	}
	if got := countRequests(chosen, http.MethodPost, "/api/login"); got != 1 {
		t.Errorf("login requests to the -dashboard address = %d, want 1", got)
	}
	if got := len(other.requestSnapshot()); got != 0 {
		t.Errorf("requests to the saved dashboard = %d, want 0 when -dashboard is given", got)
	}
	if len(chosen.tokenCreations()) != 1 {
		t.Errorf("token creations = %d, want 1", len(chosen.tokenCreations()))
	}
	after, err := os.ReadFile(savedPath)
	if err != nil {
		t.Fatalf("reading the saved addresses file after install: %v", err)
	}
	if string(after) != string(before) {
		t.Errorf("agents install changed addresses.json = %q, want it unchanged %q", string(after), string(before))
	}
}

// TestAgentsInstallSkillsOnly checks that -skills-only rewrites the skill of
// the detected agents without asking for the password, contacting the
// dashboard, creating a token or running any agent program.
func TestAgentsInstallSkillsOnly(t *testing.T) {
	runner := &agentRunner{}
	env := newFakeEnv(t, runner, "pi", "hermes")
	passwords := &scriptedPasswords{}
	res := runInstallWithPasswords(t, env, []string{"-skills-only", "-dashboard", "http://127.0.0.1:1"}, "", passwords)
	if res.code != 0 {
		t.Fatalf("exit %d: %s", res.code, res.combined())
	}
	if passwords.calls != 0 {
		t.Error("-skills-only asked for the password")
	}
	if len(runner.snapshot()) != 0 {
		t.Error("-skills-only ran an agent program")
	}
	if !strings.Contains(res.stdout, "pi: skill updated") || !strings.Contains(res.stdout, "hermes: skill updated") {
		t.Errorf("missing update lines: %q", res.stdout)
	}
	for _, p := range []string{".pi/agent/skills/tara-broker/SKILL.md", ".hermes/skills/productivity/tara-broker/SKILL.md"} {
		if _, err := os.Stat(filepath.Join(env.Home, p)); err != nil {
			t.Errorf("skill not written at %s", p)
		}
	}
	if res := runInstallWithPasswords(t, env, []string{"-skills-only", "-agent", "nope"}, "", &scriptedPasswords{}); res.code == 0 {
		t.Error("-skills-only accepted an unknown agent")
	}
}

// TestAgentsInstallSkillsOnlySelection checks that -agent limits the update to
// the named agents, that a bad name writes nothing, and that -dry-run writes
// nothing.
func TestAgentsInstallSkillsOnlySelection(t *testing.T) {
	piSkill := ".pi/agent/skills/tara-broker/SKILL.md"
	hermesSkill := ".hermes/skills/productivity/tara-broker/SKILL.md"
	exists := func(env agents.Env, p string) bool {
		_, err := os.Stat(filepath.Join(env.Home, p))
		return err == nil
	}

	env := newFakeEnv(t, &agentRunner{}, "pi", "hermes")
	if res := runInstallWithPasswords(t, env, []string{"-skills-only", "-agent", "hermes"}, "", &scriptedPasswords{}); res.code != 0 {
		t.Fatalf("exit %d: %s", res.code, res.combined())
	}
	if !exists(env, hermesSkill) || exists(env, piSkill) {
		t.Error("-agent hermes did not update exactly hermes")
	}

	env = newFakeEnv(t, &agentRunner{}, "pi", "hermes")
	if res := runInstallWithPasswords(t, env, []string{"-skills-only", "-agent", "pi", "-agent", "nope"}, "", &scriptedPasswords{}); res.code == 0 {
		t.Error("an unknown agent next to pi was accepted")
	}
	if res := runInstallWithPasswords(t, env, []string{"-skills-only", "-agent", "pi", "-agent", "claude"}, "", &scriptedPasswords{}); res.code == 0 {
		t.Error("an undetected agent next to pi was accepted")
	}
	if exists(env, piSkill) {
		t.Error("a rejected selection still wrote a skill")
	}

	res := runInstallWithPasswords(t, env, []string{"-skills-only", "-dry-run"}, "", &scriptedPasswords{})
	if res.code != 0 || !strings.Contains(res.stdout, "would update the pi skill") {
		t.Errorf("dry run: exit %d: %s", res.code, res.combined())
	}
	if exists(env, piSkill) || exists(env, hermesSkill) {
		t.Error("-dry-run wrote a skill")
	}
}
