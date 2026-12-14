package agents

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func hermesEnv(t *testing.T, home string) Env {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(home, ".hermes"), 0o755); err != nil {
		t.Fatal(err)
	}
	return Env{Home: home, Run: noRun(t)}
}

func hermesEntry(mcpURL string) string {
	return "  tara-broker:\n" +
		"    url: " + mcpURL + "\n" +
		"    headers:\n" +
		"      Authorization: Bearer ${MCP_TARA_BROKER_API_KEY}\n"
}

func TestHermesEnvNewFile(t *testing.T) {
	a := agentByName(t, "hermes")
	home := t.TempDir()
	env := hermesEnv(t, home)
	if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
		t.Fatalf("Install: %v", err)
	}
	path := filepath.Join(home, ".hermes", ".env")
	got := string(readFile(t, path))
	want := "MCP_TARA_BROKER_API_KEY=" + testToken + "\n"
	if got != want {
		t.Errorf(".env = %q, want %q", noToken(got), noToken(want))
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat .env: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf(".env mode = %o, want 600", fi.Mode().Perm())
	}
}

func TestHermesEnvReplacesLine(t *testing.T) {
	a := agentByName(t, "hermes")
	home := t.TempDir()
	env := hermesEnv(t, home)
	path := filepath.Join(home, ".hermes", ".env")
	writeFile(t, path, "FOO=1\nMCP_TARA_BROKER_API_KEY=old-token\nBAR=2\n", 0o644)

	if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
		t.Fatalf("Install: %v", err)
	}
	got := string(readFile(t, path))
	want := "FOO=1\nMCP_TARA_BROKER_API_KEY=" + testToken + "\nBAR=2\n"
	if got != want {
		t.Errorf(".env = %q, want %q", noToken(got), noToken(want))
	}
	if n := countLinesWithKey(got, "MCP_TARA_BROKER_API_KEY"); n != 1 {
		t.Errorf(".env has %d lines with the key, want 1", n)
	}
}

func TestHermesEnvKeepsOtherLines(t *testing.T) {
	a := agentByName(t, "hermes")
	const other = "# Hermes settings\nOPENAI_API_KEY=keep me\n\nexport SOMETHING=else\nMCP_TARA_BROKER_API_KEY_EXTRA=not ours\nOTHER=1\n"
	const mine = "MCP_TARA_BROKER_API_KEY=old\n"

	t.Run("key absent, no trailing newline", func(t *testing.T) {
		home := t.TempDir()
		env := hermesEnv(t, home)
		path := filepath.Join(home, ".hermes", ".env")
		writeFile(t, path, "# a comment\nA=1\nB=2", 0o644)
		if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
			t.Fatalf("Install: %v", err)
		}
		got := string(readFile(t, path))
		want := "# a comment\nA=1\nB=2\nMCP_TARA_BROKER_API_KEY=" + testToken + "\n"
		if got != want {
			t.Errorf(".env = %q, want %q", noToken(got), noToken(want))
		}
	})

	t.Run("key in the middle", func(t *testing.T) {
		home := t.TempDir()
		env := hermesEnv(t, home)
		path := filepath.Join(home, ".hermes", ".env")
		writeFile(t, path, other+mine, 0o644)
		if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
			t.Fatalf("Install: %v", err)
		}
		got := string(readFile(t, path))
		want := other + "MCP_TARA_BROKER_API_KEY=" + testToken + "\n"
		if got != want {
			t.Errorf(".env = %q, want %q", noToken(got), noToken(want))
		}
	})

	t.Run("key last without trailing newline", func(t *testing.T) {
		home := t.TempDir()
		env := hermesEnv(t, home)
		path := filepath.Join(home, ".hermes", ".env")
		writeFile(t, path, "A=1\nMCP_TARA_BROKER_API_KEY=old", 0o644)
		if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
			t.Fatalf("Install: %v", err)
		}
		got := string(readFile(t, path))
		want := "A=1\nMCP_TARA_BROKER_API_KEY=" + testToken
		if got != want {
			t.Errorf(".env = %q, want %q", noToken(got), noToken(want))
		}
	})
}

func TestHermesConfigNoBlock(t *testing.T) {
	t.Run("no config file", func(t *testing.T) {
		a := agentByName(t, "hermes")
		home := t.TempDir()
		env := hermesEnv(t, home)
		if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
			t.Fatalf("Install: %v", err)
		}
		got := string(readFile(t, filepath.Join(home, ".hermes", "config.yaml")))
		want := "mcp_servers:\n" + hermesEntry(testMCPURL)
		if got != want {
			t.Errorf("config.yaml = %q, want %q", got, want)
		}
	})

	t.Run("config without mcp_servers", func(t *testing.T) {
		a := agentByName(t, "hermes")
		home := t.TempDir()
		env := hermesEnv(t, home)
		path := filepath.Join(home, ".hermes", "config.yaml")
		writeFile(t, path, "model: claude-sonnet\nverbose: false\n", 0o644)
		if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
			t.Fatalf("Install: %v", err)
		}
		got := string(readFile(t, path))
		want := "model: claude-sonnet\nverbose: false\nmcp_servers:\n" + hermesEntry(testMCPURL)
		if got != want {
			t.Errorf("config.yaml = %q, want %q", got, want)
		}
	})

	t.Run("mcp_servers with another server", func(t *testing.T) {
		a := agentByName(t, "hermes")
		home := t.TempDir()
		env := hermesEnv(t, home)
		path := filepath.Join(home, ".hermes", "config.yaml")
		writeFile(t, path, "mcp_servers:\n  other:\n    url: http://example.invalid/x\n", 0o644)
		if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
			t.Fatalf("Install: %v", err)
		}
		got := string(readFile(t, path))
		want := "mcp_servers:\n" + hermesEntry(testMCPURL) + "  other:\n    url: http://example.invalid/x\n"
		if got != want {
			t.Errorf("config.yaml = %q, want %q", got, want)
		}
	})
}

func TestHermesConfigExistingBlock(t *testing.T) {
	a := agentByName(t, "hermes")
	home := t.TempDir()
	env := hermesEnv(t, home)
	path := filepath.Join(home, ".hermes", "config.yaml")
	const before = "model: x\nmcp_servers:\n"
	const other = "  other:\n    url: http://example.invalid/x\n    headers:\n      Authorization: Bearer other\n"
	const after = "\ntools:\n  enabled: true\n"
	writeFile(t, path, before+other+after, 0o644)

	if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
		t.Fatalf("Install: %v", err)
	}
	got := string(readFile(t, path))
	want := before + hermesEntry(testMCPURL) + other + after
	if got != want {
		t.Errorf("config.yaml = %q, want %q", got, want)
	}
}

func TestHermesConfigReplacesOwnEntry(t *testing.T) {
	a := agentByName(t, "hermes")
	home := t.TempDir()
	env := hermesEnv(t, home)
	path := filepath.Join(home, ".hermes", "config.yaml")

	const other = "  other:\n    url: http://example.invalid/x\n"
	writeFile(t, path, "mcp_servers:\n  tara-broker:\n    url: http://old.invalid/mcp\n    headers:\n      Authorization: Bearer ${MCP_TARA_BROKER_API_KEY}\n    extra: old\n"+other, 0o644)

	if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
		t.Fatalf("first Install: %v", err)
	}
	want := "mcp_servers:\n" + hermesEntry(testMCPURL) + other
	got := string(readFile(t, path))
	if got != want {
		t.Fatalf("config.yaml after first install = %q, want %q", got, want)
	}

	if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
		t.Fatalf("second Install: %v", err)
	}
	got = string(readFile(t, path))
	if got != want {
		t.Errorf("config.yaml after second install = %q, want %q", got, want)
	}
	if n := countLines(got, "  tara-broker:"); n != 1 {
		t.Errorf("config.yaml has %d tara-broker entries, want 1", n)
	}
}

func TestHermesFileModes(t *testing.T) {
	a := agentByName(t, "hermes")

	t.Run("new files", func(t *testing.T) {
		home := t.TempDir()
		env := hermesEnv(t, home)
		if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
			t.Fatalf("Install: %v", err)
		}
		dir := filepath.Join(home, ".hermes")
		for name, want := range map[string]os.FileMode{".env": 0o600, "config.yaml": 0o644} {
			fi, err := os.Stat(filepath.Join(dir, name))
			if err != nil {
				t.Fatalf("stat %s: %v", name, err)
			}
			if fi.Mode().Perm() != want {
				t.Errorf("%s mode = %o, want %o", name, fi.Mode().Perm(), want)
			}
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read dir: %v", err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		sort.Strings(names)
		if len(names) != 3 || names[0] != ".env" || names[1] != "config.yaml" || names[2] != "skills" {
			t.Errorf("directory holds %v, want only [.env config.yaml skills] (no temporary files left)", names)
		}
	})

	t.Run("existing files keep their mode", func(t *testing.T) {
		home := t.TempDir()
		env := hermesEnv(t, home)
		dir := filepath.Join(home, ".hermes")
		writeFile(t, filepath.Join(dir, ".env"), "A=1\n", 0o640)
		writeFile(t, filepath.Join(dir, "config.yaml"), "model: x\n", 0o600)
		if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
			t.Fatalf("Install: %v", err)
		}
		for name, want := range map[string]os.FileMode{".env": 0o640, "config.yaml": 0o600} {
			fi, err := os.Stat(filepath.Join(dir, name))
			if err != nil {
				t.Fatalf("stat %s: %v", name, err)
			}
			if fi.Mode().Perm() != want {
				t.Errorf("%s mode = %o, want %o", name, fi.Mode().Perm(), want)
			}
		}
	})
}

func TestHermesConfigCRLF(t *testing.T) {
	a := agentByName(t, "hermes")
	const before = "model: x\r\nmcp_servers:\r\n"
	const ownOld = "  tara-broker:\r\n    url: http://old.invalid/mcp\r\n    headers:\r\n      Authorization: Bearer ${MCP_TARA_BROKER_API_KEY}\r\n"
	const other = "  other:\r\n    url: http://example.invalid/x\r\n"
	const after = "tools:\r\n  enabled: true\r\n"

	t.Run("replaces own entry", func(t *testing.T) {
		home := t.TempDir()
		env := hermesEnv(t, home)
		path := filepath.Join(home, ".hermes", "config.yaml")
		writeFile(t, path, before+ownOld+other+after, 0o644)
		if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
			t.Fatalf("Install: %v", err)
		}
		got := string(readFile(t, path))
		want := before + hermesEntry(testMCPURL) + other + after
		if got != want {
			t.Errorf("config.yaml = %q, want %q", got, want)
		}
		if n := countLines(strings.ReplaceAll(got, "\r", ""), "  tara-broker:"); n != 1 {
			t.Errorf("config.yaml has %d tara-broker entries, want 1", n)
		}
		if n := countLines(strings.ReplaceAll(got, "\r", ""), "mcp_servers:"); n != 1 {
			t.Errorf("config.yaml has %d mcp_servers blocks, want 1", n)
		}
	})

	t.Run("adds first entry", func(t *testing.T) {
		home := t.TempDir()
		env := hermesEnv(t, home)
		path := filepath.Join(home, ".hermes", "config.yaml")
		writeFile(t, path, before+other+after, 0o644)
		if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
			t.Fatalf("Install: %v", err)
		}
		got := string(readFile(t, path))
		want := before + hermesEntry(testMCPURL) + other + after
		if got != want {
			t.Errorf("config.yaml = %q, want %q", got, want)
		}
		if n := countLines(strings.ReplaceAll(got, "\r", ""), "mcp_servers:"); n != 1 {
			t.Errorf("config.yaml has %d mcp_servers blocks, want 1", n)
		}
	})
}

func TestHermesConfigUnindentedComment(t *testing.T) {
	a := agentByName(t, "hermes")
	const before = "model: x\nmcp_servers:\n"
	const ownOld = "  tara-broker:\n    url: http://old.invalid/mcp\n"
	const other = "  other:\n    url: http://example.invalid/x\n"
	const comment = "# a note between the entries\n"
	const after = "tools:\n  enabled: true\n"

	t.Run("comment before own entry", func(t *testing.T) {
		home := t.TempDir()
		env := hermesEnv(t, home)
		path := filepath.Join(home, ".hermes", "config.yaml")
		writeFile(t, path, before+comment+ownOld+other+after, 0o644)
		if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
			t.Fatalf("Install: %v", err)
		}
		got := string(readFile(t, path))
		want := before + comment + hermesEntry(testMCPURL) + other + after
		if got != want {
			t.Errorf("config.yaml = %q, want %q", got, want)
		}
		if n := countLines(got, "  tara-broker:"); n != 1 {
			t.Errorf("config.yaml has %d tara-broker entries, want 1", n)
		}
	})

	t.Run("comment first in block", func(t *testing.T) {
		home := t.TempDir()
		env := hermesEnv(t, home)
		path := filepath.Join(home, ".hermes", "config.yaml")
		writeFile(t, path, before+comment+ownOld+after, 0o644)
		if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
			t.Fatalf("Install: %v", err)
		}
		got := string(readFile(t, path))
		want := before + comment + hermesEntry(testMCPURL) + after
		if got != want {
			t.Errorf("config.yaml = %q, want %q", got, want)
		}
		if n := countLines(got, "  tara-broker:"); n != 1 {
			t.Errorf("config.yaml has %d tara-broker entries, want 1", n)
		}
	})
}

func countLinesWithKey(content, key string) int {
	n := 0
	for _, line := range strings.Split(strings.TrimSuffix(content, "\n"), "\n") {
		if k, _, ok := strings.Cut(line, "="); ok && k == key {
			n++
		}
	}
	return n
}

func countLines(content, line string) int {
	n := 0
	for _, l := range strings.Split(strings.TrimSuffix(content, "\n"), "\n") {
		if l == line {
			n++
		}
	}
	return n
}
