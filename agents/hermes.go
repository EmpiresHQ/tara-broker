package agents

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// hermesEnvKey is the variable Hermes keeps the tara-broker token in; the
// server entry in config.yaml refers to it.
const hermesEnvKey = "MCP_TARA_BROKER_API_KEY"

// hermesAgent describes Hermes: the secret in ~/.hermes/.env, the server in
// ~/.hermes/config.yaml and the skill under ~/.hermes/skills/productivity.
func hermesAgent() Agent {
	return Agent{
		Name:  "hermes",
		Title: "Hermes",
		detect: func(env Env) bool {
			return isDir(filepath.Join(env.Home, ".hermes"))
		},
		install: hermesInstall,
		skillDir: func(env Env) string {
			return filepath.Join(env.Home, ".hermes", "skills", "productivity")
		},
	}
}

func hermesInstall(_ context.Context, env Env, mcpURL, token string) error {
	dir := filepath.Join(env.Home, ".hermes")

	envPath := filepath.Join(dir, ".env")
	envData, err := readOrMissing(envPath)
	if err != nil {
		return fmt.Errorf("hermes .env: %w", err)
	}
	if err := writeFileAtomic(envPath, setEnvLine(envData, hermesEnvKey, token), 0o600); err != nil {
		return fmt.Errorf("hermes .env: %w", err)
	}

	cfgPath := filepath.Join(dir, "config.yaml")
	cfgData, err := readOrMissing(cfgPath)
	if err != nil {
		return fmt.Errorf("hermes config.yaml: %w", err)
	}
	if err := writeFileAtomic(cfgPath, hermesConfigSet(cfgData, ServerName, mcpURL), 0o644); err != nil {
		return fmt.Errorf("hermes config.yaml: %w", err)
	}
	return nil
}

// readOrMissing reads a file; a missing file is empty content.
func readOrMissing(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return data, err
}

// stripCR removes the carriage return of a CRLF line ending for a comparison
// only; the line itself is kept byte for byte.
func stripCR(line string) string {
	return strings.TrimSuffix(line, "\r")
}

// setEnvLine sets key=value in dotenv text: the line that holds key is
// replaced, otherwise the line is appended. Every other line is kept byte for
// byte.
func setEnvLine(data []byte, key, val string) []byte {
	line := key + "=" + val
	if len(data) == 0 {
		return []byte(line + "\n")
	}
	lines := splitLines(data)
	found := false
	for i, l := range lines {
		if k, _, ok := strings.Cut(l, "="); ok && k == key {
			lines[i] = line
			found = true
		}
	}
	if !found {
		lines = append(lines, line)
		return joinLines(lines)
	}
	out := strings.Join(lines, "\n")
	if strings.HasSuffix(string(data), "\n") {
		out += "\n"
	}
	return []byte(out)
}

// shortcut: edits config.yaml as text because the module has no YAML library; upgrade to a real parser if Hermes changes the layout of mcp_servers.
func hermesConfigSet(data []byte, name, mcpURL string) []byte {
	entry := []string{
		"  " + name + ":",
		"    url: " + mcpURL,
		"    headers:",
		"      Authorization: Bearer ${" + hermesEnvKey + "}",
	}
	lines := splitLines(data)

	top := -1
	for i, l := range lines {
		if stripCR(l) == "mcp_servers:" {
			top = i
			break
		}
	}
	if top < 0 {
		lines = append(lines, "mcp_servers:")
		lines = append(lines, entry...)
		return joinLines(lines)
	}

	// The block of mcp_servers runs until the next line that starts at the
	// top level. Blank lines and comment-only lines do not end it.
	end := len(lines)
	for i := top + 1; i < len(lines); i++ {
		text := stripCR(lines[i])
		if text == "" || strings.HasPrefix(strings.TrimSpace(text), "#") {
			continue
		}
		if text[0] != ' ' && text[0] != '\t' {
			end = i
			break
		}
	}

	own := "  " + name + ":"
	at := -1
	for i := top + 1; i < end; i++ {
		if stripCR(lines[i]) == own {
			at = i
			break
		}
	}

	var out []string
	if at < 0 {
		// First entry under mcp_servers:.
		out = make([]string, 0, len(lines)+len(entry))
		out = append(out, lines[:top+1]...)
		out = append(out, entry...)
		out = append(out, lines[top+1:]...)
	} else {
		stop := at + 1
		for stop < len(lines) && strings.HasPrefix(stripCR(lines[stop]), "    ") {
			stop++
		}
		out = make([]string, 0, len(lines))
		out = append(out, lines[:at]...)
		out = append(out, entry...)
		out = append(out, lines[stop:]...)
	}

	joined := strings.Join(out, "\n")
	if strings.HasSuffix(string(data), "\n") {
		joined += "\n"
	}
	return []byte(joined)
}
