# tara-broker

**Lets your AI assistant read your data from Estonian state portals — after you log in to a portal with Smart-ID or Mobile-ID.**

Estonian state portals hold a lot of information about you. To see it you log in with Smart-ID or Mobile-ID, and a few minutes later the portal logs you out again. An AI assistant cannot log in for you: it has no phone and no PIN.

tara-broker closes that gap. **You** log in, on your own phone, as usual. tara-broker keeps that login alive on your own computer and lets the assistants you choose ask questions through it: "when is my next appointment?", "what did the last blood test show?", "is there a free time at an eye doctor next week?".

![The Services page: one portal connected, others waiting](docs/img/dashboard-services.png)

## What it does

- **Logs you in to one portal at a time.** You press Connect, scan a QR code with Smart-ID and enter PIN1 on your phone. tara-broker never sees the PIN.
- **Keeps you logged in.** A portal session normally ends after some minutes; tara-broker quietly extends it.
- **Gives each assistant its own key.** You choose whose data a key may read — yours, a child's, or both — and you can take the key back at any time. In Rahvastikuregister the portal reports only you as the actor, so a grant to you includes your children's records there; there is no separate grant per child.
- **Writes down every request.** The log shows which assistant asked for what and when, not the data itself.
- **Stays on your machine.** It is not a cloud service: the data goes from the portal to your assistant and nowhere else. It does nothing by itself — it logs in when you press the button and reads when an assistant you allowed asks.

An assistant talks to it over MCP and sees three commands, however many portals are connected: `list_services`, `describe_service` and `call`.

## Portals

| Portal | State | What can be read |
| --- | --- | --- |
| Terviseportaal, `minu.terviseportaal.ee` | works | appointments, referrals, prescriptions, visit history and documents, test results, vaccinations, certificates, free appointment times — [full list](services/health/README.md) |
| Sotsiaalkindlustusamet, `iseteenindus.sotsiaalkindlustusamet.ee` | works | benefits and family benefit payments, leave days and paternity leave, pension seniority and funded pension, disability qualifications and application counts, client inquiry subjects and document counts; with write access, sending an inquiry and planning child leave (sending not tried live yet) — [full list](services/ska/README.md) |
| Rahvastikuregister, `www.rahvastikuregister.ee` | works | your and your children's records, properties, applications, notices, who used the data, and bans on its use; with write access, banning or allowing the use of data for advertising or research, and answering a residence consent (only the advertising ban was tried live) — [full list](services/rahvastikuregister/README.md) |
| Maanteeamet (Transpordiamet), `eteenindus.mnt.ee` | works | driving licence documents and categories, vehicles, state fee balance and payments — [full list](services/maanteeamet/README.md) |
| e-Perearstikeskus, `eperearstikeskus.ee` | works | the current family doctor and conversations; with write access, sending a question to the family doctor (sending not tried live yet) |
| e-MTA, the tax office | planned | — |

Almost every command only reads. The commands that change something work only for an assistant you gave write access: booking or cancelling an appointment, writing to your family doctor, and the changes named in the table. In Sotsiaalkindlustusamet and Rahvastikuregister the first call only shows what would be sent; nothing is sent without a second call that confirms it. Nothing signs or pays.

## What it looks like

Connecting a portal: scan the code with the Smart-ID app.

![Connecting a portal with a QR code](docs/img/dashboard-qr.png)

Keys for assistants, and whose data each may read:

![The Tokens page](docs/img/dashboard-tokens.png)

The log of every request:

![The Audit page](docs/img/dashboard-audit.png)

The names and personal codes in the pictures are invented.

## Try it

**macOS (Homebrew):**

```
brew tap EmpiresHQ/tara-broker https://github.com/EmpiresHQ/tara-broker
brew install tara-broker
brew services start tara-broker
```

**Linux:** download the archive for your architecture from the [releases page](https://github.com/EmpiresHQ/tara-broker/releases) (the fixed names mean the newest release is always at `https://github.com/EmpiresHQ/tara-broker/releases/latest/download/tara-broker-linux-amd64.tar.gz`, or `tara-broker-linux-arm64.tar.gz`), unpack it and install the user service:

```
./tara-brokerd service install
```

It copies the binary to `~/.local/bin/tara-brokerd`, writes and starts the systemd user unit, and prints the dashboard address once the daemon has written it. `tara-brokerd service uninstall` stops and removes the unit but keeps the binary and the state directory. On macOS `service install` points to Homebrew; Windows is not supported yet. To build it yourself instead: `go build ./cmd/tara-brokerd`, with Go 1.27.5 or newer. To run the daemon in the foreground: `./tara-brokerd run`.

The daemon writes the addresses it listens on to `~/.local/state/tara-brokerd/addresses.json`; the dashboard is at `http://<dashboard_addr>/` (for example `http://127.0.0.1:8788/`), and `tara-brokerd url` prints both the dashboard and the MCP URL. `tara-brokerd url dashboard` and `tara-brokerd url mcp` print only that one bare URL. On macOS Homebrew starts the daemon in the background and prints no URL, so open the dashboard with:

```
open "$(tara-brokerd url dashboard)"
```

On Linux `tara-brokerd service install` prints the dashboard address, `tara-brokerd run` prints it in the foreground, and `tara-brokerd url` prints the URLs whenever the daemon is running. The first time the dashboard opens it asks you to choose a password for this page; then connect a portal. The password can be changed later on the Password page. Then connect the AI assistants installed on the same machine (Claude Code, Codex, Hermes, pi) on macOS with `tara-brokerd agents install`:

```
tara-brokerd agents install
```

On Linux the binary installed by `service install` is `~/.local/bin/tara-brokerd`; use that path if `~/.local/bin` is not in your `PATH`.

It asks for each person found in the connected portals whether the assistants may read their data (`-everyone` answers yes to all without asking). On its first start the daemon listens on `127.0.0.1:8787` and `127.0.0.1:8788` (or the next free port by twos if one is already in use) and saves the addresses it actually bound in `addresses.json` in its state directory; later starts reuse them, and `agents install` reads the dashboard address from that file (use `-state-dir` if the daemon uses another state directory). If another program already uses a saved or flagged port, start the daemon with `-mcp-addr` and `-dashboard-addr`, and give the dashboard address to `agents install -dashboard`. If `addresses.json` is damaged, remove it or start with both flags. A Tailscale address or a loopback address other than `127.0.0.1` or `[::1]` is not saved in `addresses.json`; give those binds with the flags on every start.

After an update, refresh the assistants' tara-broker skill without new tokens or the password:

```sh
tara-brokerd agents install -skills-only
```

Each assistant keeps its token and the access you gave it.

For an assistant on another machine, see [skills/tara-broker/INSTALL.md](skills/tara-broker/INSTALL.md).

## Tara app (macOS)

The macOS Homebrew formula also installs a menu bar app, Tara. After `brew install tara-broker`, open it the first time with:

```
open "$(brew --prefix)/opt/tara-broker/Tara.app"
```

It shows service status, lets you enter the broker password from the menu bar when the broker is locked, and lets you log in by QR code or control code. It notifies you when the broker becomes locked, a login ends or a new version is available, and has buttons to update and restart the broker. Closing or removing the app does not affect the broker. Tara is ad-hoc signed and not notarized, and is designed and tested for Apple silicon with macOS 26. See [docs/mac-app.md](docs/mac-app.md) for notifications, start at login and removal.

## Log in from the terminal

With the daemon running, `tara-brokerd login health` reads the service's offers from `GET /v1/services` and draws the Smart-ID QR code (or the provider's PNG frame) in the terminal, redrawing whenever the picture changes and clearing stale output. Scan it with the Smart-ID app and confirm with PIN1; Ctrl-C cancels only the attempt that was started. Choose another offered method with `-method smartid-code` (classic Smart-ID) or `-method mobile-id`; `-mobile-id` is the old alias for `-method mobile-id`. Add `-binding` when the service offers more than one binding. Without `-method`, the command uses Smart-ID QR only when that offer is available, and unsupported choices are refused before any login starts.

The saved login details (personal code, and a confirmed phone for Mobile-ID) are set on the dashboard's Login details page and resolved by the daemon. The command never prompts for, reads from standard input or sends a phone number or personal code. `-json` copies the scoped login events to standard output as JSON lines for a tray app, drawing nothing. The command reaches the daemon over `control.sock` in its state directory (use `-state-dir` if the daemon uses another one), so it works the same over `ssh` on a headless server. A login started here is the same attempt as one started from the dashboard.

The selector-only socket and command are an intentional paired break: an older `tara-brokerd login` that still sends phone or personal code on standard input, or deletes without an attempt id, is refused by the new daemon, so update the command and daemon together. See [docs/control-socket.md](docs/control-socket.md) for the stream's fields.

## Log in with an ID card (Linux)

On a Linux machine with a card reader you can also log in to an opted-in portal with an Estonian ID card or residence permit card left in the reader, without a phone. macOS and Windows keep the phone and QR code methods only.

**System packages.** The helper talks to the reader through PC/SC. Install `pcsclite` and the `ccid` driver, and enable the PC/SC daemon at the socket: on systemd hosts `pcscd.socket` (`sudo systemctl enable --now pcscd.socket`), or on Debian the classic `pcscd` service (`sudo apt install pcscd libpcsclite1`). The reader must be visible to the local user.

**Install the helper separately.** The automatic updater replaces only the daemon (`tara-brokerd`), never the ID card helper (`tara-cardsign`) or its `NOTICE`. Install `tara-cardsign` separately from the same signed Linux release archive (it sits beside `tara-brokerd`) or build it yourself from the same tag with `CGO_ENABLED=1` and the PC/SC headers. It is a cgo binary and only available for Linux. Check compatibility before using it: `tara-brokerd card status` probes the helper and reports the helper protocol version 2; an absent or incompatible helper (including an old version 1 helper) silently hides ID card login without affecting Smart-ID or Mobile-ID, and `./tara-cardsign -protocol` prints `2`.

**Set PIN1 and opt in.** PIN1 is entered on the dashboard, not on the command line: when no usable PIN is stored, the owner's **Log in by ID card** form asks for it (4–12 digits, `autocomplete` off, never echoed back or sent over MCP or the control socket). It is held in memory only for that login attempt. When the login succeeds, the running daemon stores it encrypted inside the database with the data key; a failed, cancelled or timed-out login stores nothing and never replaces an earlier stored PIN. Replacing a stored PIN is the same: enter the new PIN on the dashboard, and it replaces the old one only after that login succeeds; a wrong new PIN is discarded and the earlier row stays. The ID card page shows only "PIN stored: yes/no" and offers replace and delete. `tara-brokerd card set-pin` no longer stores anything; it prints that PIN1 is entered on the dashboard and fails. `tara-brokerd card status` reads nothing from the database and no longer reports a PIN file. An old `card.pin` file is never read or taken over; while it exists the dashboard says PIN1 has to be entered and that the old file can be deleted. Only PIN1 is used; PIN2 is never requested, stored or used. Turn on **Log in by ID card** for each portal in the dashboard while a compatible helper is present; the switch is stored in the database and takes effect without a restart. The older `-card-services health` or `TARA_BROKERD_CARD_SERVICES=health` flag still works: a portal named there is shown as on, "set by -card-services", and cannot be turned off in the dashboard. Turning the switch on enrols nobody. A successful verified owner login by any supported method (Smart-ID, Mobile-ID or ID card) enrolls a switched-on portal while a compatible helper is available; no prior ID-card login is needed. After enrollment, the service can reconnect automatically after a proven expiry using the stored PIN. Automatic and assistant logins use only the stored PIN; if none is usable there is no attempt and the reason says the owner must enter it. Turning the switch off clears the enrollment and stop and cancels any running card attempt, so no automatic login follows, also after a restart. The dashboard login shows "Logs in by ID card" as an owner-only manual method. The dashboard also shows each portal's last card login time and fixed result, and shows why automatic card login stopped with what to do; a shared host lock is shown even for a portal with no stop of its own.

**Encryption and physical custody.** The stored PIN1 and the stored portal session secrets are encrypted at rest with the data key (see "The password and the locked broker" below). This protects a copied database or backup only as far as your dashboard password is strong: anyone who copies the database can guess the password offline. It does not protect against root or anyone who can read the running daemon's memory while the broker is unlocked; they can read the open data key, the stored PIN1 and the stored sessions. While the broker is locked there is no card login at all: automatic card login makes no attempt, records no failure, suspends nothing and does not touch the card, and owner card login comes after the dashboard password unlocks it. Treat the card and the machine with physical custody, remove the card when it is not in use, and never try a second PIN as PIN2. A stored PIN row that cannot be read (for example after an explicit new data key or a damaged row) stops card login with a plain reason without touching the card and stays until a successful owner login replaces it or the owner deletes it. There are two separate stops. The shared `card.lock` marker in the state directory suspends automatic card login for every service on the host and survives restarts; a wrong PIN, a removed or reset card after the lock was written, or an interrupted or ambiguous helper leaves it in place. Separately, the daemon stores a per-service suspension (for example `pin_tries_low`, `pin_unreadable`, `unsupported_card` or `locked_by_us`); `pin_tries_low` is detected from the retry counter before the lock file is created, so a low retry count suspends that service without creating the shared marker. After a wrong stored PIN the stored PIN is deleted and the shared lock applies; a wrong newly entered candidate is discarded and the earlier stored row stays. To recover, check the card and retries, inspect the state with `tara-brokerd card status`, remove the shared marker if it is present with `tara-brokerd card unlock` (default no; confirm first that PIN1 was checked), then enter PIN1 again on the dashboard and complete a successful login to store the replacement. `tara-brokerd card unlock` removes only the marker: it does not clear a per-service suspension, and turning a portal's switch off and on does not remove the shared marker. A successful owner login by the enrolled owner with a compatible helper clears the service suspension; a login by a different person suspends the enrollment instead. The only ways a suspension clears are an owner login or turning that portal's switch off and on; the shared lock clears only with `tara-brokerd card unlock`. The dashboard states which stops need the shared unlock and which clear through the portal. Changing the PIN never removes the lock.

## Updates

Releases are signed and the daemon verifies the signature and the archive's SHA-256 before it installs anything. On Linux, when the binary is writable (`~/.local/bin/tara-brokerd` from `service install`), the daemon checks once a day and installs a newer version by itself at 04:00 local time, once no portal login is in progress; the systemd unit restarts it and the stored sessions survive. `tara-brokerd update` checks and installs at once. `-auto-update=false` (or `TARA_BROKERD_AUTO_UPDATE=0` for the service) turns installing off, and the daemon only reports the newest release. A development build (`dev`) never updates.

On macOS the binary belongs to Homebrew: the daemon only reports a newer release, and you update it yourself with:

```
brew upgrade tara-broker && brew services restart tara-broker
```

## The password and the locked broker

The broker keeps one random 32-byte data key. The ID card PIN1 and the stored portal session secrets (the cookie list and the landing value) are encrypted with it. Each value is bound to its purpose, column and portal, so it cannot be swapped into another row. The key itself is never written in plain form: it is stored wrapped with AES-256-GCM under a key derived from your dashboard password with PBKDF2-SHA256. There is no operating-system secret store, so the same mechanism works on Linux and macOS and later on Windows. Every encrypted session column and the PIN row are registered as encrypted data, so removing the wrapped key (with or without the initialization marker) never silently creates a new key: the broker stays locked with the key missing and recovery needed, every encrypted row stays byte for byte unchanged, and only an explicit new key followed by successful logins replaces them.

The data key is created the first time you set the dashboard password, or on the first dashboard login after updating from a version without the key. From then on the broker starts **locked** after every start, update or reboot. Logging in to the dashboard with your password unlocks it until the next restart. In Tara's menu bar panel you can also enter the password to unlock the broker without opening the dashboard; unlocking from Tara opens no dashboard session. While locked, no stored session is used, checked, kept alive or deleted, no new login starts and no card login is tried. The dashboard, `GET /v1/services` and MCP answers that would need a secret say "the broker is locked, the owner must enter the password"; grants, audit and settings keep working. Wrong password tries are limited by the same counter as the dashboard login. Agents and MCP tokens can never unlock the broker. The tray unlock request uses the control socket, which only the owner's user can open; any program of the same user can reach that socket and may try passwords, but only at the same limited rate as the dashboard login.

The first unlock after updating from a version that stored sessions in plaintext encrypts the stored cookies and landing values once, reads them back and replaces them in one transaction before any session is used or saved. A crash leaves either the old state or the new one, and the database uses `secure_delete` so no plaintext copy remains in the database file, journal or free pages. After that takeover, a session value that cannot be decrypted (for example after an explicit new data key or a damaged row) keeps its row and card state, shows that a login is needed, and is replaced only by a successful new login. A session that expired while the broker was locked is reported as expired after unlocking. An older broker refuses the upgraded database and leaves your data unchanged.

Changing the password on the Password page wraps the same data key again with the new password in the same database transaction, so nothing is lost. `tara-brokerd admin set-password` without the old password cannot open the key: when the store is already initialized it refuses to change anything unless you confirm the reset (interactively, or with `--confirm-reset`), and it offers to enter the old password and rewrap the key instead (`--rewrap`, old password then new password on standard input). After such a reset the dashboard login with the new password works, the broker stays locked, and the page offers to enter the previous password (confirming the current password; this rewraps and loses nothing) or to explicitly create a new key with confirmation and the current password. A new key deletes nothing: rows encrypted with the old key stay until their own successful replacement. A missing wrapper offers only creating a new key. A structurally damaged wrapper is told from a wrong password and offers only creating a new key. A wrapper that is intact but cannot be opened with the current password (after a forced reset, or a damaged ciphertext) offers both the previous password and creating a new key.

Encryption at rest helps against a copied database or backup only as far as the dashboard password is strong: a copy can be attacked offline by guessing that password, so use a long, unique passphrase. Protect backups as credentials. Root (or anyone who can read the daemon's memory) on the running, unlocked machine can read the open data key, the stored PIN1 and the stored portal sessions; the lock does not protect against that.

## Security

A stored session is full access to someone's records once the broker is unlocked. The service keeps its state in one database in a directory only its owner can open, never in the repository; the session secrets are encrypted at rest with the data key. It listens on this machine only. Making it reachable from your other machines, over Tailscale for example, is your own choice and your own setup ([deploy/README.md](deploy/README.md)); never put it on the public internet. Treat the machine as holding a live bank-grade identity: no shared shells, no backups to public storage.

Automating these portals may violate their terms of use even though the traffic is indistinguishable from a browser. Use it on your own accounts, at your own risk.

## Read more

| Document | What is in it |
| --- | --- |
| [docs/how-it-works.md](docs/how-it-works.md) | the parts, the login and a request, in pictures |
| [docs/architecture.md](docs/architecture.md) | the design of the service and the reasons behind it |
| [docs/diagrams.md](docs/diagrams.md) | detailed diagrams for developers |
| [docs/service-contract.md](docs/service-contract.md) | how to add a portal: the contract between the core and a plugin |
| [docs/mac-app.md](docs/mac-app.md) | the macOS menu bar app: status, login, notifications, updates, start at login, removal |
| [docs/tara-login.md](docs/tara-login.md) | what is known about the state login, measured |
| [docs/actors.md](docs/actors.md) | acting for another person: design notes |
| [docs/plan/](docs/plan/README.md) | the development plan, task by task |
| [LOG.md](LOG.md) | measured facts, in order |
