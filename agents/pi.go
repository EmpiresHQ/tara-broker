package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// piAgent describes pi: servers in ~/.pi/agent/mcp.json and the skill under
// ~/.pi/agent/skills.
func piAgent() Agent {
	return Agent{
		Name:  "pi",
		Title: "pi",
		detect: func(env Env) bool {
			return isDir(filepath.Join(env.Home, ".pi", "agent"))
		},
		install: piInstall,
		skillDir: func(env Env) string {
			return filepath.Join(env.Home, ".pi", "agent", "skills")
		},
	}
}

type piServer struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

// piInstall keeps every other server and every other top-level key of
// mcp.json. A file that is not a JSON object is left untouched.
func piInstall(_ context.Context, env Env, mcpURL, token string) error {
	path := filepath.Join(env.Home, ".pi", "agent", "mcp.json")
	raw, err := os.ReadFile(path)
	missing := errors.Is(err, fs.ErrNotExist)
	if err != nil && !missing {
		return fmt.Errorf("pi mcp.json: %w", err)
	}

	root := map[string]json.RawMessage{}
	if !missing {
		if err := json.Unmarshal(raw, &root); err != nil {
			return fmt.Errorf("pi mcp.json is not a JSON object: %w", err)
		}
		if root == nil {
			return errors.New("pi mcp.json is not a JSON object")
		}
	}

	servers := map[string]json.RawMessage{}
	if rawServers, ok := root["mcpServers"]; ok {
		if err := json.Unmarshal(rawServers, &servers); err != nil {
			return fmt.Errorf("pi mcp.json: mcpServers is not a JSON object: %w", err)
		}
		if servers == nil {
			return errors.New("pi mcp.json: mcpServers is not a JSON object")
		}
	}

	entry, err := json.Marshal(piServer{
		URL:     mcpURL,
		Headers: map[string]string{"Authorization": "Bearer " + token},
	})
	if err != nil {
		return err
	}
	servers[ServerName] = entry
	rawServers, err := json.Marshal(servers)
	if err != nil {
		return err
	}
	root["mcpServers"] = rawServers

	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	if err := writeFileAtomic(path, out, 0o600); err != nil {
		return fmt.Errorf("pi mcp.json: %w", err)
	}
	return nil
}
