# Deploying tara-brokerd

`tara-brokerd` is one user-level process. It holds the portal sessions, serves
the MCP endpoint for agents and the dashboard for the owner, and has no TLS:
its listeners bind to loopback or to a Tailscale address, nothing else.

The state directory (default `~/.local/state/tara-brokerd`) is the process's
only writable place. It holds `broker.db`, and the database file holds
everything: the admin password hash, the agent tokens, the sessions and the
audit rows.

## Build

```
go build -o ~/.local/bin/tara-brokerd ./cmd/tara-brokerd
```

A release build stamps the version:

```
go build -ldflags "-X main.version=$(git describe --tags --always --dirty)" \
	-o ~/.local/bin/tara-brokerd ./cmd/tara-brokerd
tara-brokerd version
```

## Set the admin password

On the first start the dashboard asks for a password in the browser, and the
Password page changes it later. The command below is the way back in when the
password is lost, and a way to set it without a browser.

```
tara-brokerd admin set-password
```

On a terminal the password is asked for twice without echo; from a pipe one
line is read. The default state directory is used unless `--state-dir DIR` is
given. The command opens the store, so while the daemon is running it prints
`tara-brokerd is already running on this state directory` and changes nothing:
stop the daemon to set a new password. The password, its hash and the audit
row are written together; the password itself is never echoed, logged or
stored.

## Install and start the user unit

```
mkdir -p ~/.config/systemd/user
cp deploy/tara-brokerd.service ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now tara-brokerd.service
systemctl --user status tara-brokerd.service
journalctl --user -u tara-brokerd.service -f
```

The unit runs `%h/.local/bin/tara-brokerd run` and restarts it after a failure.
`ready` prints the two URLs to standard output, which end up in the journal:

```
mcp: http://127.0.0.1:8787/mcp
dashboard: http://127.0.0.1:8788/
```

To survive a logout, let the user manager keep running:

```
loginctl enable-linger "$USER"
```

## Bind to a Tailscale address

By default both listeners are on `127.0.0.1`. To reach them from another
machine on the tailnet, uncomment and edit the three `Environment=` lines in
the unit (or use a drop-in):

```
Environment=TARA_BROKERD_MCP_ADDR=100.x.y.z:8787
Environment=TARA_BROKERD_DASHBOARD_ADDR=100.x.y.z:8788
Environment=TARA_BROKERD_EXTRA_HOSTS=box.tailnet.ts.net:8787,box.tailnet.ts.net:8788
```

`100.x.y.z` is the machine's own Tailscale address. `TARA_BROKERD_EXTRA_HOSTS`
lists the `Host` headers the services answer to, for example the MagicDNS name;
without it a request to `box.tailnet.ts.net` is refused, because the daemon
checks the `Host` header like it checks the listen address.

Any other address is refused at start with
`listen address must be a loopback or Tailscale IP address`. That includes an
empty host, a host name, `0.0.0.0`, `::`, and every LAN or public address: the
daemon has no TLS and must not be reachable from anywhere else. The same
addresses work as flags (`--mcp-addr`, `--dashboard-addr`, `--extra-host`); a
flag overrides the environment variable.

## Another state directory

```
tara-brokerd run --state-dir /srv/tara-brokerd
```

The unit confines the process with `ProtectSystem=strict`, so a directory
outside the default one needs a systemd drop-in that allows writing to it as
well:

```
systemctl --user edit tara-brokerd.service
```

```ini
[Service]
ExecStart=
ExecStart=%h/.local/bin/tara-brokerd run --state-dir /srv/tara-brokerd
ReadWritePaths=/srv/tara-brokerd
```

## Connecting agents

On the machine where the daemon runs, the owner runs one command:

```
tara-brokerd agents install
```

It finds the supported agents installed for the user, asks which to connect
and whose data they may read, creates one token per agent, registers the MCP
server and installs the `tara-broker` skill. It talks to the running daemon
over the dashboard's HTTP port and asks for the admin password; the daemon
must be running. `--dashboard URL`, `--agent NAME` (repeatable) and
`--dry-run` change what it does. Codex reads its token from the
`TARA_BROKER_TOKEN` environment variable, so the command prints that token
once; every other agent gets it written straight into its own configuration.
Restart any agent that was already running to pick up the new server.

The manual way, for an agent on another machine, is to issue a token on the
dashboard's tokens page (shown once) and configure the agent with the MCP URL
and the token as a bearer token.

Claude Code:

```
claude mcp add --transport http tara http://127.0.0.1:8787/mcp \
	--header "Authorization: Bearer tb_..."
```

Codex (`~/.codex/config.toml`):

```toml
[mcp_servers.tara]
url = "http://127.0.0.1:8787/mcp"
bearer_token_env_var = "TARA_BROKER_TOKEN"
```

with the token in the environment, never in a file the agent may read out.

Use the address the daemon actually listens on: `http://100.x.y.z:8787/mcp`
for a tailnet, and the matching `Host` value in `TARA_BROKERD_EXTRA_HOSTS`.

## The database

`broker.db` in the state directory is the whole state. Copying the file copies
the sessions: the copy opens the portals as the same identities, with the same
tokens and the same audit history. Treat a copy like the original, and make
sure only the owner can read it (the state directory is created `0700`).
Stopping the daemon before copying is the only way to get a consistent file
without SQLite's backup tooling.
