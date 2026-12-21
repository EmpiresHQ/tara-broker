// Package agents connects the AI agents installed on the owner's machine to
// the tara-broker MCP server and writes the tara-broker skill for them.
package agents

import (
	"context"
	"crypto/rand"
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
	// The skill is staged before the MCP registration changes: a skill that
	// cannot be written leaves the agent's registration and token untouched,
	// and a failed registration leaves no skill behind.
	st, err := stageSkill(env.Home, a.skillDir(env))
	if err != nil {
		return err
	}
	if err := a.install(ctx, env, mcpURL, token); err != nil {
		st.abort()
		return redact(err, token)
	}
	return st.commit()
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
func writeSkill(env Env, skillDir string) error {
	st, err := stageSkill(env.Home, skillDir)
	if err != nil {
		return err
	}
	return st.commit()
}

// stagedSkill is a SKILL.md written to a temporary name inside the opened
// skill directory, not yet in place.
type stagedSkill struct {
	home    string
	root    *os.Root
	tmp     string
	created []string // directories made for it, relative to home, in order
}

// stageSkill walks to <skillDir>/tara-broker one component at a time through
// os.Root, creating missing directories, refusing links and checking that each
// directory opened is the one just inspected, and writes the skill to a fresh
// temporary file there. No link, planted before or during the walk, can
// redirect the write.
func stageSkill(home, skillDir string) (*stagedSkill, error) {
	st := &stagedSkill{home: home}
	if err := st.open(filepath.Join(skillDir, ServerName)); err != nil {
		st.abort()
		return nil, err
	}
	st.tmp = ".SKILL-" + rand.Text() + ".md"
	f, err := st.root.OpenFile(st.tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		st.tmp = ""
		st.abort()
		return nil, fmt.Errorf("skill file: %w", err)
	}
	_, werr := f.WriteString(skills.TaraBroker)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		st.abort()
		return nil, fmt.Errorf("skill file: %w", werr)
	}
	return st, nil
}

// commit puts the staged file in place as SKILL.md by rename inside the
// skill directory: a link at SKILL.md is replaced, never followed.
func (st *stagedSkill) commit() error {
	defer st.root.Close()
	if err := st.root.Rename(st.tmp, "SKILL.md"); err != nil {
		st.root.Remove(st.tmp)
		return fmt.Errorf("skill file: %w", err)
	}
	return nil
}

// abort removes the staged file and the directories made for it.
func (st *stagedSkill) abort() {
	if st.root != nil {
		if st.tmp != "" {
			st.root.Remove(st.tmp)
		}
		st.root.Close()
	}
	for i := len(st.created) - 1; i >= 0; i-- {
		os.Remove(filepath.Join(st.home, st.created[i])) // empty directories only
	}
}

// open walks from home to dir and keeps the final directory as st.root.
func (st *stagedSkill) open(dir string) error {
	errLinked := errors.New("skill directory: not a plain directory")
	rel, err := filepath.Rel(st.home, dir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("skill directory: outside the home directory")
	}
	root, err := os.OpenRoot(st.home)
	if err != nil {
		return fmt.Errorf("skill directory: %w", err)
	}
	walked := ""
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		walked = filepath.Join(walked, part)
		if err := root.Mkdir(part, 0o755); err == nil {
			st.created = append(st.created, walked)
		} else if !errors.Is(err, fs.ErrExist) {
			root.Close()
			return fmt.Errorf("skill directory: %w", err)
		}
		seen, err := root.Lstat(part)
		if err != nil || !seen.IsDir() {
			root.Close()
			return errLinked
		}
		sub, err := root.OpenRoot(part)
		root.Close()
		if err != nil {
			return errLinked
		}
		opened, err := sub.Stat(".")
		if err != nil || !os.SameFile(seen, opened) {
			sub.Close()
			return errLinked
		}
		root = sub
	}
	st.root = root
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
