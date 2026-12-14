package agents

import (
	"context"
	"path/filepath"
)

// codexTokenEnv is the environment variable Codex reads the bearer token
// from. Codex offers no other way to hand it over, so the installer cannot
// deliver the token for this agent.
const codexTokenEnv = "TARA_BROKER_TOKEN"

// codexAgent describes Codex: an MCP server added with `codex mcp add` and a
// skill under ~/.codex/skills.
func codexAgent() Agent {
	return Agent{
		Name:  "codex",
		Title: "Codex",
		Note:  "Codex reads the token from the environment variable " + codexTokenEnv + ". Set it where Codex starts from.",
		detect: func(env Env) bool {
			return onPath(env, "codex")
		},
		install: codexInstall,
		skillDir: func(env Env) string {
			return filepath.Join(env.Home, ".codex", "skills")
		},
	}
}

// codexInstall registers the server with the name of the environment
// variable; the token is neither in the arguments nor on stdin.
func codexInstall(ctx context.Context, env Env, mcpURL, _ string) error {
	_ = run(ctx, env, "", "codex", "mcp", "remove", ServerName)
	return run(ctx, env, "", "codex", "mcp", "add", ServerName,
		"--url", mcpURL, "--bearer-token-env-var", codexTokenEnv)
}

// onPath reports whether program is found by Env.LookPath.
func onPath(env Env, program string) bool {
	if env.LookPath == nil {
		return false
	}
	_, err := env.LookPath(program)
	return err == nil
}
