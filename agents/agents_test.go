package agents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/skills"
)

// testToken is a sentinel that stands in for an agent token. It is never a
// real token. Failure messages never contain it verbatim: they pass through
// noToken first (README rule 12).
const testToken = "tb_SENTINEL_not_a_real_token_0001"

const testMCPURL = "http://127.0.0.1:8787/mcp"

// noToken replaces the sentinel token in a message so that a failing test
// never prints a token.
func noToken(s string) string {
	return strings.ReplaceAll(s, testToken, "<token>")
}

// errorChain returns err and every error reachable from it through Unwrap.
func errorChain(err error) []error {
	var chain []error
	var walk func(error)
	walk = func(e error) {
		if e == nil {
			return
		}
		chain = append(chain, e)
		switch u := e.(type) {
		case interface{ Unwrap() []error }:
			for _, inner := range u.Unwrap() {
				walk(inner)
			}
		case interface{ Unwrap() error }:
			walk(u.Unwrap())
		}
	}
	walk(err)
	return chain
}

// requireTokenFree fails the test when the token appears anywhere in the
// error chain, not only in the outermost message.
func requireTokenFree(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("error is nil, want an error")
	}
	for i, e := range errorChain(err) {
		if strings.Contains(e.Error(), testToken) {
			t.Errorf("error %d of the chain (%T) contains the token", i, e)
		}
	}
}

// agentByName finds one agent of All by name; it fails the test when the
// agent is missing, so a test never passes because the list is empty.
func agentByName(t *testing.T, name string) Agent {
	t.Helper()
	for _, a := range All() {
		if a.Name == name {
			return a
		}
	}
	t.Fatalf("All() does not contain agent %q", name)
	return Agent{}
}

// call is one recorded run of a program.
type call struct {
	stdin string
	name  string
	args  []string
}

// recorder fakes Env.Run and records every call.
type recorder struct {
	calls []call
	errs  []error // returned by call i; nil when absent
}

func (r *recorder) run(_ context.Context, stdin string, name string, args ...string) error {
	r.calls = append(r.calls, call{stdin: stdin, name: name, args: append([]string(nil), args...)})
	i := len(r.calls) - 1
	if i < len(r.errs) {
		return r.errs[i]
	}
	return nil
}

// pathLookup fakes Env.LookPath and records what was asked for.
type pathLookup struct {
	installed map[string]bool
	asked     []string
}

func (p *pathLookup) look(name string) (string, error) {
	p.asked = append(p.asked, name)
	if p.installed[name] {
		return "/usr/bin/" + name, nil
	}
	return "", errors.New("not found")
}

// noRun is an Env.Run that fails the test when a program is run.
func noRun(t *testing.T) func(context.Context, string, string, ...string) error {
	t.Helper()
	return func(_ context.Context, _ string, name string, _ ...string) error {
		t.Errorf("%s was run, want no program run", name)
		return nil
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Base(path), err)
	}
	return data
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", filepath.Base(path), err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("write %s: %v", filepath.Base(path), err)
	}
}

func TestAllOrder(t *testing.T) {
	list := All()
	wantNames := []string{"claude", "codex", "hermes", "pi"}
	wantTitles := []string{"Claude Code", "Codex", "Hermes", "pi"}
	if len(list) != len(wantNames) {
		t.Fatalf("All() returned %d agents, want %d", len(list), len(wantNames))
	}
	for i, a := range list {
		if a.Name != wantNames[i] {
			t.Errorf("All()[%d].Name = %q, want %q", i, a.Name, wantNames[i])
		}
		if a.Title != wantTitles[i] {
			t.Errorf("All()[%d].Title = %q, want %q", i, a.Title, wantTitles[i])
		}
	}
	if ServerName != "tara-broker" {
		t.Errorf("ServerName = %q, want %q", ServerName, "tara-broker")
	}
	wantNote := "Codex reads the token from the environment variable TARA_BROKER_TOKEN. Set it where Codex starts from."
	if got := list[1].Note; got != wantNote {
		t.Errorf("codex Note = %q, want %q", got, wantNote)
	}
	for _, i := range []int{0, 2, 3} {
		if list[i].Note != "" {
			t.Errorf("%s Note = %q, want empty", wantNames[i], list[i].Note)
		}
	}
}

func TestDetect(t *testing.T) {
	t.Run("claude", func(t *testing.T) {
		a := agentByName(t, "claude")
		home := t.TempDir()
		on := &pathLookup{installed: map[string]bool{"claude": true}}
		if !a.Detected(Env{Home: home, LookPath: on.look}) {
			t.Error("claude: Detected = false with claude on PATH, want true")
		}
		off := &pathLookup{}
		if a.Detected(Env{Home: home, LookPath: off.look}) {
			t.Error("claude: Detected = true without claude on PATH, want false")
		}
		if len(on.asked) != 1 || on.asked[0] != "claude" {
			t.Errorf("claude: LookPath asked for %v, want [claude]", on.asked)
		}
		if len(off.asked) != 1 || off.asked[0] != "claude" {
			t.Errorf("claude: LookPath asked for %v, want [claude]", off.asked)
		}
	})

	t.Run("codex", func(t *testing.T) {
		a := agentByName(t, "codex")
		home := t.TempDir()
		on := &pathLookup{installed: map[string]bool{"codex": true}}
		if !a.Detected(Env{Home: home, LookPath: on.look}) {
			t.Error("codex: Detected = false with codex on PATH, want true")
		}
		off := &pathLookup{}
		if a.Detected(Env{Home: home, LookPath: off.look}) {
			t.Error("codex: Detected = true without codex on PATH, want false")
		}
		if len(on.asked) != 1 || on.asked[0] != "codex" {
			t.Errorf("codex: LookPath asked for %v, want [codex]", on.asked)
		}
		if len(off.asked) != 1 || off.asked[0] != "codex" {
			t.Errorf("codex: LookPath asked for %v, want [codex]", off.asked)
		}
	})

	t.Run("hermes", func(t *testing.T) {
		a := agentByName(t, "hermes")
		home := t.TempDir()
		if a.Detected(Env{Home: home, LookPath: (&pathLookup{}).look}) {
			t.Error("hermes: Detected = true without .hermes, want false")
		}
		if err := os.MkdirAll(filepath.Join(home, ".hermes"), 0o755); err != nil {
			t.Fatal(err)
		}
		if !a.Detected(Env{Home: home}) {
			t.Error("hermes: Detected = false with .hermes directory, want true")
		}
		other := t.TempDir()
		writeFile(t, filepath.Join(other, ".hermes"), "not a directory", 0o600)
		if a.Detected(Env{Home: other}) {
			t.Error("hermes: Detected = true when .hermes is a file, want false")
		}
	})

	t.Run("pi", func(t *testing.T) {
		a := agentByName(t, "pi")
		home := t.TempDir()
		if a.Detected(Env{Home: home}) {
			t.Error("pi: Detected = true without .pi/agent, want false")
		}
		if err := os.MkdirAll(filepath.Join(home, ".pi"), 0o755); err != nil {
			t.Fatal(err)
		}
		if a.Detected(Env{Home: home}) {
			t.Error("pi: Detected = true with only .pi, want false")
		}
		if err := os.MkdirAll(filepath.Join(home, ".pi", "agent"), 0o755); err != nil {
			t.Fatal(err)
		}
		if !a.Detected(Env{Home: home}) {
			t.Error("pi: Detected = false with .pi/agent directory, want true")
		}
	})
}

func TestSkillWritten(t *testing.T) {
	dirs := map[string]string{
		"claude": filepath.Join(".claude", "skills"),
		"codex":  filepath.Join(".codex", "skills"),
		"hermes": filepath.Join(".hermes", "skills", "productivity"),
		"pi":     filepath.Join(".pi", "agent", "skills"),
	}
	if skills.TaraBroker == "" {
		t.Fatal("skills.TaraBroker is empty")
	}
	if !strings.Contains(skills.TaraBroker, "name: tara-broker") {
		t.Fatal("skills.TaraBroker does not contain the tara-broker skill header")
	}
	source, err := os.ReadFile(filepath.Join("..", "skills", "tara-broker", "SKILL.md"))
	if err != nil {
		t.Fatalf("read skills/tara-broker/SKILL.md: %v", err)
	}
	if skills.TaraBroker != string(source) {
		t.Fatal("skills.TaraBroker differs from the embedded skills/tara-broker/SKILL.md")
	}
	for _, name := range []string{"claude", "codex", "hermes", "pi"} {
		t.Run(name, func(t *testing.T) {
			a := agentByName(t, name)
			home := t.TempDir()
			if err := os.MkdirAll(filepath.Join(home, ".hermes"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(home, ".pi", "agent"), 0o755); err != nil {
				t.Fatal(err)
			}
			env := Env{
				Home:     home,
				LookPath: (&pathLookup{installed: map[string]bool{name: true}}).look,
				Run:      (&recorder{}).run,
			}
			if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
				t.Fatalf("Install: %v", err)
			}
			path := filepath.Join(home, dirs[name], "tara-broker", "SKILL.md")
			got := readFile(t, path)
			if string(got) != skills.TaraBroker {
				t.Errorf("SKILL.md has %d bytes, want the %d bytes of skills.TaraBroker", len(got), len(skills.TaraBroker))
			}
			fi, err := os.Stat(path)
			if err != nil {
				t.Fatalf("stat SKILL.md: %v", err)
			}
			if fi.Mode().Perm() != 0o644 {
				t.Errorf("SKILL.md mode = %o, want 644", fi.Mode().Perm())
			}
		})
	}
}

func TestInstallStopsWhenRegisterFails(t *testing.T) {
	skillPaths := func(home string) map[string]string {
		return map[string]string{
			"claude": filepath.Join(home, ".claude", "skills", "tara-broker", "SKILL.md"),
			"codex":  filepath.Join(home, ".codex", "skills", "tara-broker", "SKILL.md"),
			"hermes": filepath.Join(home, ".hermes", "skills", "productivity", "tara-broker", "SKILL.md"),
			"pi":     filepath.Join(home, ".pi", "agent", "skills", "tara-broker", "SKILL.md"),
		}
	}

	for _, name := range []string{"claude", "codex"} {
		t.Run(name, func(t *testing.T) {
			a := agentByName(t, name)
			home := t.TempDir()
			rec := &recorder{errs: []error{nil, errors.New("exit status 1")}}
			env := Env{
				Home:     home,
				LookPath: (&pathLookup{installed: map[string]bool{name: true}}).look,
				Run:      rec.run,
			}
			err := a.Install(context.Background(), env, testMCPURL, testToken)
			if err == nil {
				t.Fatal("Install = nil, want an error when registering the server fails")
			}
			if !strings.Contains(err.Error(), name) {
				t.Errorf("Install error = %q, want it to name %q", err, name)
			}
			if len(rec.calls) != 2 {
				t.Fatalf("runner called %d times, want 2", len(rec.calls))
			}
			if _, statErr := os.Stat(skillPaths(home)[name]); !os.IsNotExist(statErr) {
				t.Errorf("SKILL.md exists (stat error %v), want no skill written after a failed register", statErr)
			}
		})
	}

	t.Run("hermes", func(t *testing.T) {
		a := agentByName(t, "hermes")
		home := t.TempDir()
		// A directory where .env should be makes writing .env fail.
		if err := os.MkdirAll(filepath.Join(home, ".hermes", ".env"), 0o755); err != nil {
			t.Fatal(err)
		}
		env := Env{Home: home, Run: noRun(t)}
		if err := a.Install(context.Background(), env, testMCPURL, testToken); err == nil {
			t.Fatal("Install = nil, want an error when .env cannot be written")
		}
		if _, statErr := os.Stat(skillPaths(home)["hermes"]); !os.IsNotExist(statErr) {
			t.Errorf("SKILL.md exists (stat error %v), want no skill written", statErr)
		}
	})

	t.Run("pi", func(t *testing.T) {
		a := agentByName(t, "pi")
		home := t.TempDir()
		writeFile(t, filepath.Join(home, ".pi", "agent", "mcp.json"), "not json", 0o600)
		env := Env{Home: home, Run: noRun(t)}
		if err := a.Install(context.Background(), env, testMCPURL, testToken); err == nil {
			t.Fatal("Install = nil, want an error when mcp.json is broken")
		}
		if _, statErr := os.Stat(skillPaths(home)["pi"]); !os.IsNotExist(statErr) {
			t.Errorf("SKILL.md exists (stat error %v), want no skill written", statErr)
		}
	})
}

func TestErrorsCarryNoToken(t *testing.T) {
	t.Run("claude runner error", func(t *testing.T) {
		a := agentByName(t, "claude")
		home := t.TempDir()
		env := Env{
			Home:     home,
			LookPath: (&pathLookup{installed: map[string]bool{"claude": true}}).look,
			Run: func(_ context.Context, stdin string, _ string, _ ...string) error {
				// A noisy runner that echoes what it was given.
				return errors.New("bad input: " + stdin)
			},
		}
		err := a.Install(context.Background(), env, testMCPURL, testToken)
		requireTokenFree(t, err)
		if !strings.Contains(err.Error(), "claude") {
			t.Errorf("Install error = %q, want it to name the program", noToken(err.Error()))
		}
	})

	t.Run("codex runner error", func(t *testing.T) {
		a := agentByName(t, "codex")
		home := t.TempDir()
		rec := &recorder{errs: []error{nil, errors.New("failed with " + testToken)}}
		env := Env{
			Home:     home,
			LookPath: (&pathLookup{installed: map[string]bool{"codex": true}}).look,
			Run:      rec.run,
		}
		err := a.Install(context.Background(), env, testMCPURL, testToken)
		requireTokenFree(t, err)
		if !strings.Contains(err.Error(), "codex") {
			t.Errorf("Install error = %q, want it to name the program", noToken(err.Error()))
		}
	})

	t.Run("claude unwritable skill directory", func(t *testing.T) {
		a := agentByName(t, "claude")
		home := t.TempDir()
		// A file where the skill directory should be makes MkdirAll fail.
		writeFile(t, filepath.Join(home, ".claude"), "not a directory", 0o600)
		env := Env{
			Home:     home,
			LookPath: (&pathLookup{installed: map[string]bool{"claude": true}}).look,
			Run:      (&recorder{}).run,
		}
		err := a.Install(context.Background(), env, testMCPURL, testToken)
		requireTokenFree(t, err)
	})

	t.Run("codex unwritable skill directory", func(t *testing.T) {
		a := agentByName(t, "codex")
		home := t.TempDir()
		writeFile(t, filepath.Join(home, ".codex"), "not a directory", 0o600)
		env := Env{
			Home:     home,
			LookPath: (&pathLookup{installed: map[string]bool{"codex": true}}).look,
			Run:      (&recorder{}).run,
		}
		err := a.Install(context.Background(), env, testMCPURL, testToken)
		requireTokenFree(t, err)
	})

	t.Run("hermes broken config", func(t *testing.T) {
		a := agentByName(t, "hermes")
		home := t.TempDir()
		if err := os.MkdirAll(filepath.Join(home, ".hermes", "config.yaml"), 0o755); err != nil {
			t.Fatal(err)
		}
		env := Env{Home: home, Run: noRun(t)}
		err := a.Install(context.Background(), env, testMCPURL, testToken)
		requireTokenFree(t, err)
	})

	t.Run("pi broken file", func(t *testing.T) {
		a := agentByName(t, "pi")
		home := t.TempDir()
		writeFile(t, filepath.Join(home, ".pi", "agent", "mcp.json"), "[]", 0o600)
		env := Env{Home: home, Run: noRun(t)}
		err := a.Install(context.Background(), env, testMCPURL, testToken)
		requireTokenFree(t, err)
	})
}

func TestInstallRejectsBadArguments(t *testing.T) {
	a := agentByName(t, "claude")
	home := t.TempDir()

	cases := []struct {
		name   string
		home   string
		mcpURL string
		token  string
	}{
		{"empty home", "", testMCPURL, testToken},
		{"empty url", home, "", testToken},
		{"empty token", home, testMCPURL, ""},
		{"url with newline", home, testMCPURL + "\nx: 1", testToken},
		{"token with newline", home, testMCPURL, testToken + "\nTARA=1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := &recorder{}
			env := Env{
				Home:     c.home,
				LookPath: (&pathLookup{installed: map[string]bool{"claude": true}}).look,
				Run:      rec.run,
			}
			if err := a.Install(context.Background(), env, c.mcpURL, c.token); err == nil {
				t.Error("Install = nil, want an error for a bad argument")
			}
			if len(rec.calls) != 0 {
				t.Errorf("runner called %d times, want 0", len(rec.calls))
			}
		})
	}
}

// TestWriteSkillRefusesLinks checks that a planted link can never redirect the
// skill write: a linked SKILL.md is replaced, not followed, and a linked skill
// directory is refused.
func TestWriteSkillRefusesLinks(t *testing.T) {
	home := t.TempDir()
	env := Env{Home: home}
	victim := filepath.Join(home, "mcp.json")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	skillDir := filepath.Join(home, "skills")
	dir := filepath.Join(skillDir, ServerName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(dir, "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if err := writeSkill(env, skillDir); err != nil {
		t.Fatalf("writeSkill: %v", err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatal("writeSkill followed a SKILL.md symlink")
	}
	if fi, err := os.Lstat(filepath.Join(dir, "SKILL.md")); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Error("SKILL.md is still a link")
	}

	linked := filepath.Join(home, "linked")
	if err := os.MkdirAll(linked, 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(home, "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(linked, ServerName)); err != nil {
		t.Fatal(err)
	}
	if err := writeSkill(env, linked); err == nil {
		t.Error("writeSkill wrote through a linked skill directory")
	}
	if _, err := os.Stat(filepath.Join(other, "SKILL.md")); err == nil {
		t.Error("a skill landed outside the skill tree")
	}
}

// TestWriteSkillRefusesLinkedParent checks that a linked intermediate
// directory cannot redirect one agent's skill into another agent's tree.
func TestWriteSkillRefusesLinkedParent(t *testing.T) {
	home := t.TempDir()
	env := Env{Home: home}
	piSkills := filepath.Join(home, ".pi", "agent", "skills")
	if err := writeSkill(env, piSkills); err != nil {
		t.Fatal(err)
	}
	piFile := filepath.Join(piSkills, ServerName, "SKILL.md")
	if err := os.WriteFile(piFile, []byte("pi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".hermes", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(piSkills, filepath.Join(home, ".hermes", "skills", "productivity")); err != nil {
		t.Fatal(err)
	}
	if err := writeSkill(env, filepath.Join(home, ".hermes", "skills", "productivity")); err == nil {
		t.Error("writeSkill wrote through a linked parent directory")
	}
	if b, _ := os.ReadFile(piFile); string(b) != "pi" {
		t.Error("another agent's skill was overwritten")
	}
}

// TestInstallRefusedSkillKeepsRegistration checks that a linked skill path is
// refused before the agent's MCP registration is touched.
func TestInstallRefusedSkillKeepsRegistration(t *testing.T) {
	home := t.TempDir()
	env := Env{Home: home}
	agentDir := filepath.Join(home, ".pi", "agent")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(agentDir, "skills")); err != nil {
		t.Fatal(err)
	}
	if err := piAgent().Install(context.Background(), env, "http://127.0.0.1:8787/mcp", "tok"); err == nil {
		t.Fatal("install accepted a linked skill directory")
	}
	if _, err := os.Lstat(filepath.Join(agentDir, "mcp.json")); err == nil {
		t.Error("install wrote the MCP registration before refusing the skill path")
	}
}

// TestInstallUnwritableSkillKeepsRegistration checks that a skill directory
// that refuses new files fails the install before the MCP registration
// changes.
func TestInstallUnwritableSkillKeepsRegistration(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions do not bind root")
	}
	home := t.TempDir()
	env := Env{Home: home}
	dir := filepath.Join(home, ".pi", "agent", "skills", ServerName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	if err := piAgent().Install(context.Background(), env, "http://127.0.0.1:8787/mcp", "tok"); err == nil {
		t.Fatal("install succeeded with an unwritable skill directory")
	}
	if _, err := os.Lstat(filepath.Join(home, ".pi", "agent", "mcp.json")); err == nil {
		t.Error("install changed the MCP registration before the skill was staged")
	}
}
