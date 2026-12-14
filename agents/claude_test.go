package agents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestClaudeInstall(t *testing.T) {
	a := agentByName(t, "claude")
	home := t.TempDir()
	rec := &recorder{}
	env := Env{
		Home:     home,
		LookPath: (&pathLookup{installed: map[string]bool{"claude": true}}).look,
		Run:      rec.run,
	}
	if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
		t.Fatalf("Install: %v", err)
	}
	if len(rec.calls) != 2 {
		t.Fatalf("runner called %d times, want 2", len(rec.calls))
	}

	remove := rec.calls[0]
	if remove.name != "claude" {
		t.Errorf("first call ran %q, want claude", remove.name)
	}
	if want := []string{"mcp", "remove", "--scope", "user", "tara-broker"}; !slices.Equal(remove.args, want) {
		t.Errorf("first call args = %v, want %v", remove.args, want)
	}
	if remove.stdin != "" {
		t.Errorf("first call stdin = %q, want empty", noToken(remove.stdin))
	}

	add := rec.calls[1]
	if add.name != "claude" {
		t.Errorf("second call ran %q, want claude", add.name)
	}
	if want := []string{"mcp", "add-json", "--scope", "user", "tara-broker", "-"}; !slices.Equal(add.args, want) {
		t.Errorf("second call args = %v, want %v", add.args, want)
	}
	wantJSON := `{"type":"http","url":"` + testMCPURL + `","headers":{"Authorization":"Bearer ` + testToken + `"}}`
	if add.stdin != wantJSON {
		t.Errorf("add-json stdin = %q, want %q", noToken(add.stdin), noToken(wantJSON))
	}

	for i, c := range rec.calls {
		for _, arg := range c.args {
			if strings.Contains(arg, testToken) {
				t.Errorf("call %d passes the token in an argument", i)
			}
		}
	}

	skillPath := filepath.Join(home, ".claude", "skills", "tara-broker", "SKILL.md")
	if _, err := os.Stat(skillPath); err != nil {
		t.Errorf("stat SKILL.md: %v", err)
	}
}

func TestClaudeInstallRemoveFailureIgnored(t *testing.T) {
	a := agentByName(t, "claude")
	home := t.TempDir()
	rec := &recorder{errs: []error{errors.New("no server named tara-broker"), nil}}
	env := Env{
		Home:     home,
		LookPath: (&pathLookup{installed: map[string]bool{"claude": true}}).look,
		Run:      rec.run,
	}
	if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
		t.Fatalf("Install with a failing remove: %v", err)
	}
	if len(rec.calls) != 2 {
		t.Fatalf("runner called %d times, want 2", len(rec.calls))
	}
	if got := rec.calls[0].args[1]; got != "remove" {
		t.Errorf("first call subcommand = %q, want remove", got)
	}
	if got := rec.calls[1].args[1]; got != "add-json" {
		t.Errorf("second call subcommand = %q, want add-json", got)
	}
	skillPath := filepath.Join(home, ".claude", "skills", "tara-broker", "SKILL.md")
	if _, err := os.Stat(skillPath); err != nil {
		t.Errorf("stat SKILL.md: %v", err)
	}
}
