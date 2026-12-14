package agents

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCodexInstall(t *testing.T) {
	a := agentByName(t, "codex")
	home := t.TempDir()
	rec := &recorder{}
	env := Env{
		Home:     home,
		LookPath: (&pathLookup{installed: map[string]bool{"codex": true}}).look,
		Run:      rec.run,
	}
	if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
		t.Fatalf("Install: %v", err)
	}
	if len(rec.calls) != 2 {
		t.Fatalf("runner called %d times, want 2", len(rec.calls))
	}

	remove := rec.calls[0]
	if remove.name != "codex" {
		t.Errorf("first call ran %q, want codex", remove.name)
	}
	if want := []string{"mcp", "remove", "tara-broker"}; !slices.Equal(remove.args, want) {
		t.Errorf("first call args = %v, want %v", remove.args, want)
	}
	if remove.stdin != "" {
		t.Errorf("first call stdin = %q, want empty", noToken(remove.stdin))
	}

	add := rec.calls[1]
	if add.name != "codex" {
		t.Errorf("second call ran %q, want codex", add.name)
	}
	wantArgs := []string{"mcp", "add", "tara-broker", "--url", testMCPURL, "--bearer-token-env-var", "TARA_BROKER_TOKEN"}
	if !slices.Equal(add.args, wantArgs) {
		t.Errorf("second call args = %v, want %v", add.args, wantArgs)
	}
	if add.stdin != "" {
		t.Errorf("second call stdin = %q, want empty", noToken(add.stdin))
	}

	for i, c := range rec.calls {
		if strings.Contains(c.stdin, testToken) {
			t.Errorf("call %d passes the token on stdin", i)
		}
		for _, arg := range c.args {
			if strings.Contains(arg, testToken) {
				t.Errorf("call %d passes the token in an argument", i)
			}
		}
	}

	skillPath := filepath.Join(home, ".codex", "skills", "tara-broker", "SKILL.md")
	if _, err := os.Stat(skillPath); err != nil {
		t.Errorf("stat SKILL.md: %v", err)
	}
}
