// Package agents connects the AI agents installed on the owner's machine to
// the tara-broker MCP server and writes the tara-broker skill for them.
package agents

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/EmpiresHQ/tara-broker/skills"
)

// ServerName is the name the MCP server is registered under in every agent.
const ServerName = "tara-broker"

// Env is everything an agent adapter may touch. Tests replace all of it.
type Env struct {
	Home     string                            // the user's home directory
	LookPath func(name string) (string, error) // exec.LookPath
	Run      func(ctx context.Context, stdin string, name string, args ...string) error
}

// Agent is one supported AI agent.
type Agent struct {
	Name  string // "claude", "codex", "hermes", "pi"
	Title string // "Claude Code", "Codex", "Hermes", "pi"
	// Note is shown to the owner after a successful install; empty for most.
	Note     string
	detect   func(Env) bool
	install  func(ctx context.Context, env Env, mcpURL, token string) error
	skillDir func(Env) string
}

// All returns the supported agents in a fixed order.
func All() []Agent {
	return []Agent{
		claudeAgent(),
		codexAgent(),
		hermesAgent(),
		piAgent(),
	}
}

// Detected reports whether the agent is installed on this machine.
func (a Agent) Detected(env Env) bool {
	if a.detect == nil {
		return false
	}
	return a.detect(env)
}

// Install registers the tara-broker MCP server for the agent and then writes
// the tara-broker skill. The token goes to the agent through stdin or a file,
// never through a command line. Installing again replaces what an earlier
// install wrote.
func (a Agent) Install(ctx context.Context, env Env, mcpURL, token string) error {
	switch {
	case env.Home == "":
		return errors.New("agents: empty home directory")
	case mcpURL == "":
		return errors.New("agents: empty MCP URL")
	case token == "":
		return errors.New("agents: empty token")
	case strings.ContainsAny(mcpURL, "\r\n"):
		return errors.New("agents: MCP URL contains a line break")
	case strings.ContainsAny(token, "\r\n"):
		return errors.New("agents: token contains a line break")
	case a.install == nil || a.skillDir == nil:
		return errors.New("agents: unknown agent")
	}
	if err := a.install(ctx, env, mcpURL, token); err != nil {
		return redact(err, token)
	}
	if err := writeSkill(env, a.skillDir(env)); err != nil {
		return redact(err, token)
	}
	return nil
}

// InstallSkill rewrites only the tara-broker skill for the agent: no MCP
// registration and no token, so an update keeps the agent's existing token.
func (a Agent) InstallSkill(env Env) error {
	if env.Home == "" || a.skillDir == nil {
		return errors.New("agents: unknown agent or empty home directory")
	}
	return writeSkill(env, a.skillDir(env))
}

// run runs one agent program and wraps its error with the program's name
// only: neither arguments nor stdin are ever part of the error.
func run(ctx context.Context, env Env, stdin, name string, args ...string) error {
	if env.Run == nil {
		return fmt.Errorf("%s: no runner", name)
	}
	if err := env.Run(ctx, stdin, name, args...); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// writeSkill creates <skillDir>/tara-broker and writes SKILL.md in it.
// The skill directory must be a real directory, not a link, and SKILL.md is
// replaced by rename from a fresh file in that directory, so a planted link
// can never redirect the write to another file.
func writeSkill(env Env, skillDir string) error {
	dir := filepath.Join(skillDir, ServerName)
	if err := noLinkedDirs(env.Home, dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("skill directory: %w", err)
	}
	// Checked again after MkdirAll: nothing it created may be a link either.
	if err := noLinkedDirs(env.Home, dir); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".SKILL-*.md")
	if err != nil {
		return fmt.Errorf("skill file: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(skills.TaraBroker); err != nil {
		tmp.Close()
		return fmt.Errorf("skill file: %w", err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return fmt.Errorf("skill file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("skill file: %w", err)
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, "SKILL.md")); err != nil {
		return fmt.Errorf("skill file: %w", err)
	}
	return nil
}

// noLinkedDirs refuses a skill directory any of whose existing components
// below home is a link or not a directory, so one agent's skill path can never
// be redirected into another agent's tree or elsewhere.
func noLinkedDirs(home, dir string) error {
	rel, err := filepath.Rel(home, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("skill directory: outside the home directory")
	}
	cur := home
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || !fi.IsDir() {
			return errors.New("skill directory: not a plain directory")
		}
	}
	return nil
}

// redact keeps the token out of an error message. When the token has to be
// removed, it returns a new error with the token replaced; nothing in the
// chain still carries the original text.
func redact(err error, token string) error {
	if err == nil || token == "" || !strings.Contains(err.Error(), token) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), token, "[redacted]"))
}

// isDir reports whether path exists and is a directory.
func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// splitLines splits file content into lines without their newlines. A file
// that does not end with a newline keeps its last line; a trailing empty line
// stays a line of its own.
func splitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	text := strings.TrimSuffix(string(data), "\n")
	return strings.Split(text, "\n")
}

// joinLines joins lines with newlines and always ends the result with one.
func joinLines(lines []string) []byte {
	if len(lines) == 0 {
		return nil
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

// writeFileAtomic writes data to path through a temporary file in the same
// directory, so a crash cannot leave half a file. A file that exists keeps
// its mode; a new file gets defaultMode.
func writeFileAtomic(path string, data []byte, defaultMode fs.FileMode) error {
	mode := defaultMode
	if fi, err := os.Stat(path); err == nil {
		if fi.IsDir() {
			return fmt.Errorf("%s is a directory", filepath.Base(path))
		}
		mode = fi.Mode().Perm()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	discard := func() {
		tmp.Close()
		os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		discard()
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}
