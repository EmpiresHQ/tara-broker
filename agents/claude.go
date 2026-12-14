package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
)

// claudeAgent describes Claude Code: an MCP server added with
// `claude mcp add-json` and a skill under ~/.claude/skills.
func claudeAgent() Agent {
	return Agent{
		Name:  "claude",
		Title: "Claude Code",
		detect: func(env Env) bool {
			return onPath(env, "claude")
		},
		install: claudeInstall,
		skillDir: func(env Env) string {
			return filepath.Join(env.Home, ".claude", "skills")
		},
	}
}

type claudeServer struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

// claudeInstall hands the server to claude on stdin, so the token never
// appears in a command line. Removing first makes a second install replace
// the entry.
func claudeInstall(ctx context.Context, env Env, mcpURL, token string) error {
	_ = run(ctx, env, "", "claude", "mcp", "remove", "--scope", "user", ServerName)

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(claudeServer{
		Type:    "http",
		URL:     mcpURL,
		Headers: map[string]string{"Authorization": "Bearer " + token},
	}); err != nil {
		return err
	}
	stdin := strings.TrimSuffix(buf.String(), "\n")
	return run(ctx, env, stdin, "claude", "mcp", "add-json", "--scope", "user", ServerName, "-")
}
