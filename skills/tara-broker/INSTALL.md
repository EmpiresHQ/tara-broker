# Install tara-broker into yourself

This file is written for an AI agent. Your owner gave it to you so that you
connect yourself to their `tara-broker` server and learn how to use it. Do
the four steps in order and report at the end.

`tara-broker` lets you read the owner's data from Estonian state portals
(health records first) through sessions the owner opened. It is read-only.

## 1. Get two values from the owner

Ask the owner for:

- the **MCP address**, which looks like `http://<host>:<port>/mcp`;
- an **agent token**, which starts with `tb_`. The owner creates it on the
  Tokens page of the tara-broker dashboard, one token per agent.

If you were already given both, do not ask again. Never repeat the token in
your answers, and store it only where step 2 says.

## 2. Add the MCP server

It is a streamable HTTP MCP server named `tara-broker`. Every request carries
the header `Authorization: Bearer <token>`. Use the way your own harness
documents; these are the ones we know:

**Claude Code**

```
claude mcp add --transport http --scope user tara-broker <address> --header "Authorization: Bearer <token>"
```

**Hermes** — the command asks for the token itself; paste it without the word
`Bearer`. It is interactive, so ask the owner to run it if you cannot answer
prompts:

```
hermes mcp add tara-broker <address> --auth header
```

**Any harness that reads a JSON list of MCP servers**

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

If your harness can keep the token in an environment variable or a secrets
file and refer to it from the configuration, do that instead of writing the
token into the configuration.

The server is on the owner's private network. If the address does not answer,
tell the owner; do not look for another way in.

## 3. Install the skill

The skill is one file, `SKILL.md`, next to this one:

```
https://raw.githubusercontent.com/EmpiresHQ/tara-broker/master/skills/tara-broker/SKILL.md
```

Save it, unchanged, as `tara-broker/SKILL.md` in your skills directory:

| Harness | Path |
|---------|------|
| Claude Code | `~/.claude/skills/tara-broker/SKILL.md` |
| Hermes | `~/.hermes/skills/productivity/tara-broker/SKILL.md` |
| Harnesses that read `~/.agents/skills` | `~/.agents/skills/tara-broker/SKILL.md` |

If your harness has no skills, put the text of `SKILL.md` wherever your
standing instructions live. Read the file once now: it says how to call the
server, what the error codes mean and how to treat what you read.

## 4. Check and report

You may need a restart or a reload before a new MCP server is visible; if so,
say that and stop here.

Otherwise call, in this order:

1. `list_services` — expect at least one service;
2. `describe_service` for one of them — expect a list of tools;
3. `call` with the tool `whoami` of that service, if it is connected.

Report to the owner in three or four lines: whether the server answered,
which services you see and whether each is connected, and whose name `whoami`
returned. Nothing else of what you read belongs in the report.

If a service is `not_connected`, that is not an installation failure: the
owner has to log in on the dashboard, and you say so.

## Do not

- Do not put the token into a message, a log, a commit, your memory or any
  file other than your MCP configuration.
- Do not try to log in to a portal yourself, and do not ask the owner for
  their Smart-ID, Mobile-ID or PIN codes.
- Do not change anything on the tara-broker server or its dashboard.
