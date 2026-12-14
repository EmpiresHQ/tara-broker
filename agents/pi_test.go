package agents

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func piEnv(t *testing.T, home string) Env {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(home, ".pi", "agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	return Env{Home: home, Run: noRun(t)}
}

func piPath(home string) string {
	return filepath.Join(home, ".pi", "agent", "mcp.json")
}

func parseJSON(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatalf("parse mcp.json: %v", err)
	}
	if v == nil {
		t.Fatal("mcp.json is not a JSON object")
	}
	return v
}

func wantServer() map[string]any {
	return map[string]any{
		"url":     testMCPURL,
		"headers": map[string]any{"Authorization": "Bearer " + testToken},
	}
}

func TestPiNewFile(t *testing.T) {
	a := agentByName(t, "pi")
	home := t.TempDir()
	env := piEnv(t, home)
	if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
		t.Fatalf("Install: %v", err)
	}
	path := piPath(home)
	got := string(readFile(t, path))
	want := "{\n" +
		"  \"mcpServers\": {\n" +
		"    \"tara-broker\": {\n" +
		"      \"url\": \"" + testMCPURL + "\",\n" +
		"      \"headers\": {\n" +
		"        \"Authorization\": \"Bearer " + testToken + "\"\n" +
		"      }\n" +
		"    }\n" +
		"  }\n" +
		"}\n"
	if got != want {
		t.Errorf("mcp.json = %q, want %q", noToken(got), noToken(want))
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat mcp.json: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mcp.json mode = %o, want 600", fi.Mode().Perm())
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 2 || entries[0].Name() != "mcp.json" || entries[1].Name() != "skills" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("agent directory holds %v, want only [mcp.json skills]", names)
	}
}

func TestPiKeepsOtherServers(t *testing.T) {
	a := agentByName(t, "pi")
	home := t.TempDir()
	env := piEnv(t, home)
	path := piPath(home)
	const original = `{
  "theme": "dark",
  "mcpServers": {
    "other": {"url": "http://127.0.0.1:1/mcp", "headers": {"Authorization": "Bearer other"}},
    "numbers": {"limit": 12, "ratio": 1.5}
  },
  "extra": {"nested": [1, 2, 3]}
}
`
	writeFile(t, path, original, 0o640)
	before := parseJSON(t, []byte(original))

	if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
		t.Fatalf("Install: %v", err)
	}
	after := parseJSON(t, readFile(t, path))

	if !reflect.DeepEqual(after["theme"], before["theme"]) {
		t.Errorf("theme changed from %v to %v", before["theme"], after["theme"])
	}
	if !reflect.DeepEqual(after["extra"], before["extra"]) {
		t.Errorf("extra changed from %v to %v", before["extra"], after["extra"])
	}
	beforeServers := before["mcpServers"].(map[string]any)
	afterServers := after["mcpServers"].(map[string]any)
	for _, name := range []string{"other", "numbers"} {
		if !reflect.DeepEqual(afterServers[name], beforeServers[name]) {
			t.Errorf("server %s changed from %v to %v", name, beforeServers[name], afterServers[name])
		}
	}
	if !reflect.DeepEqual(afterServers["tara-broker"], wantServer()) {
		t.Errorf("tara-broker entry = %v, want url %s with the bearer header", afterServers["tara-broker"], testMCPURL)
	}
	if len(afterServers) != 3 {
		t.Errorf("mcpServers holds %d servers, want 3", len(afterServers))
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat mcp.json: %v", err)
	}
	if fi.Mode().Perm() != 0o640 {
		t.Errorf("mcp.json mode = %o, want 640", fi.Mode().Perm())
	}
}

func TestPiReplacesOwnEntry(t *testing.T) {
	a := agentByName(t, "pi")
	home := t.TempDir()
	env := piEnv(t, home)
	path := piPath(home)
	const original = `{
  "mcpServers": {
    "tara-broker": {
      "url": "http://old.invalid/mcp",
      "headers": {"Authorization": "Bearer old"}
    },
    "other": {"url": "http://127.0.0.1:1/mcp"}
  }
}
`
	writeFile(t, path, original, 0o600)

	if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
		t.Fatalf("first Install: %v", err)
	}
	if err := a.Install(context.Background(), env, testMCPURL, testToken); err != nil {
		t.Fatalf("second Install: %v", err)
	}
	got := parseJSON(t, readFile(t, path))
	servers, ok := got["mcpServers"].(map[string]any)
	if !ok {
		t.Fatalf("mcpServers is %T, want an object", got["mcpServers"])
	}
	if len(servers) != 2 {
		t.Errorf("mcpServers holds %d servers, want 2", len(servers))
	}
	if !reflect.DeepEqual(servers["tara-broker"], wantServer()) {
		t.Errorf("tara-broker entry = %v, want url %s with the bearer header", servers["tara-broker"], testMCPURL)
	}
	wantOther := map[string]any{"url": "http://127.0.0.1:1/mcp"}
	if !reflect.DeepEqual(servers["other"], wantOther) {
		t.Errorf("other server = %v, want %v", servers["other"], wantOther)
	}
}

func TestPiRefusesBrokenFile(t *testing.T) {
	cases := map[string]string{
		"array":                 "[]\n",
		"null":                  "null\n",
		"string":                "\"hello\"\n",
		"number":                "42\n",
		"boolean":               "true\n",
		"syntax error":          "{\"mcpServers\": {\"a\": }\n",
		"empty":                 "",
		"servers not an object": "{\"mcpServers\": []}\n",
		"servers null":          "{\"mcpServers\": null}\n",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			a := agentByName(t, "pi")
			home := t.TempDir()
			env := piEnv(t, home)
			path := piPath(home)
			writeFile(t, path, content, 0o600)

			err := a.Install(context.Background(), env, testMCPURL, testToken)
			if err == nil {
				t.Fatal("Install = nil, want an error for a file that is not a JSON object")
			}
			if got := string(readFile(t, path)); got != content {
				t.Errorf("mcp.json changed to %q, want it left as %q", got, content)
			}
			entries, err := os.ReadDir(filepath.Dir(path))
			if err != nil {
				t.Fatalf("read dir: %v", err)
			}
			if len(entries) != 1 || entries[0].Name() != "mcp.json" {
				t.Errorf("agent directory holds %d entries, want only mcp.json (no temporary files left)", len(entries))
			}
		})
	}
}
