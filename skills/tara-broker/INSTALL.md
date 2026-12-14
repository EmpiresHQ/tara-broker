# Install tara-broker into yourself

`tara-broker` lets an AI agent read the owner's data from Estonian state
portals (health records first) through sessions the owner opened. It is
read-only.

## On the machine where the daemon runs

The owner runs one command on that machine:

```
tara-brokerd agents install
```

It finds the AI agents installed for the user, asks which to connect and
whose data each may read, creates one token per agent, registers the
`tara-broker` MCP server and installs the `tara-broker` skill. The owner needs
the daemon running and the admin password. Codex is the one exception: it
reads the token from the `TARA_BROKER_TOKEN` environment variable, so the
command prints the token once for the owner to set there. Restart any agent
that was already running to pick up the new server.

If you are that agent, you do not need to do anything else: the command has
already configured you and installed the skill.

## On another machine: the manual way

Ask the owner for two values:

- the **MCP address**, which looks like `http://<host>:<port>/mcp`;
- an **agent token**, which starts with `tb_`. The owner creates it on the
  Tokens page of the tara-broker dashboard, one token per agent.

Add the streamable HTTP MCP server named `tara-broker`. Every request carries
the header `Authorization: Bearer <token>`. Use your harness's own way; for a
harness that reads a JSON list of MCP servers, the entry is:

```json
{
  "mcpServers": {
    "tara-broker": {
      "type": "http",
      "url": "<address>",
      "headers": { "Authorization": "Bearer <token>" }
    }
  }
}
```

Save the skill file `SKILL.md` (next to this one) as
`tara-broker/SKILL.md` in your skills directory:

| Harness | Path |
|---------|------|
| Claude Code | `~/.claude/skills/tara-broker/SKILL.md` |
| Codex | `~/.codex/skills/tara-broker/SKILL.md` |
| Hermes | `~/.hermes/skills/productivity/tara-broker/SKILL.md` |
| pi | `~/.pi/agent/skills/tara-broker/SKILL.md` |

The server is on the owner's private network. If the address does not answer,
tell the owner; do not look for another way in. Never repeat the token in a
message, a log or any file other than your MCP configuration.
