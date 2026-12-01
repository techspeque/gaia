# gaia

> **Status: not actively developed.** Development stopped at v0.0.5 in
> December 2026. The releases stay available and the code stays under the MIT
> licence, but issues and pull requests are not monitored. Gaia was pre-alpha
> when it stopped: do not rely on it for real credentials.

Gaia is one self-hosted binary that runs coding-agent sessions (Claude Code,
opencode, Codex) on any of your machines, for hours, with every credential in
one place, and lets you watch them from anywhere. A **host** holds credentials
and the session registry; a **node** on each machine runs sessions. Machines
reach each other over a tailnet, with no ports to open.

Open source under the MIT licence, self-hosted only, no telemetry.

## Install

```sh
curl -fsSLO https://github.com/techspeque/gaia/releases/latest/download/install.sh
less install.sh
sh install.sh                       # or: sh install.sh --version v0.1.0 --prefix ~/bin
```

The script installs `gaia` into `~/.local/bin` for the current user
(`--prefix DIR` for another directory), with no root. It is the installer
Ship uses too, and it installs nothing until every check passes:

- **Signature.** [cosign](https://docs.sigstore.dev/cosign/system_config/installation/)
  must be installed. The script verifies the keyless signatures of
  `SHA256SUMS` and of the archive, which must come from this repository's
  release workflow at the tag being installed. Without cosign it refuses.
- **Checksum.** The archive must be listed exactly once in `SHA256SUMS`,
  with a matching sha256.

Without `--version` it installs the latest release. A release candidate
(`v0.1.0-rc.1`, a GitHub pre-release) is never the latest: install one by
naming it with `--version`. `--from DIR` installs from release files
already on disk. Each release also carries an SPDX SBOM per archive
(`*.sbom.json`) and a signature bundle per file (`*.sigstore.json`).

## Platforms

Release archives are built for exactly six targets: darwin, linux and
windows, each on amd64 and arm64, all with CGO off. `install.sh` covers
darwin and linux. On Windows the daemon roles refuse to start for now.

What CI checks, on every pull request to `main`, in one job on
linux/amd64 (`ubuntu-latest`). A pull request that changes only documents
no test reads runs nothing, and nothing runs on a push or after a merge:

| Check | |
|---|---|
| `make verify` | gofmt, vet, staticcheck, all tests, the `install.sh` self-test |
| the user service | installed, used and removed under a real systemd user manager |
| `make build-all` | all six targets compile, CGO off |
| `govulncheck` and the licence check | |

And on every release candidate, release and dry run: `make verify` and the
user service on darwin/arm64 (`macos-latest`); the six archives, checksums
and SBOMs are checked; `install.sh` installs the signed release with real
cosign and refuses a changed archive; and the linux/amd64 and linux/arm64 binaries are checked
to be static, run in a container with no Go toolchain and no libc, and pass
the release smoke tests (no network request in local-only mode, no TCP
listener after joining a tailnet). darwin and windows release binaries are
built but not run in CI.

## Build

Requires the Go version pinned in `go.mod`. CGO is always off.

```sh
make build        # dist/gaia for this machine
make build-all    # darwin, linux, windows × amd64, arm64 into dist/
make verify       # gofmt, go vet, staticcheck, tests
```

Release tooling (fetches pinned tools, so it needs the network):

```sh
make snapshot     # release dry run into dist/: archives, checksums, SBOMs (needs syft)
make release-smoke GAIA_RELEASE_BIN=dist/gaia_linux_amd64_v1/gaia
make vulncheck    # govulncheck; fails on a reachable known vulnerability
make licenses     # every dependency under a permissive licence
```

```sh
dist/gaia --version
```

Every build, test and analysis uses the build tag `ts_omit_peerapiserver`,
set once in the `Makefile`. It removes the tailnet client's peer API server,
which would otherwise open a TCP listener on all interfaces. A build or test
run without the tag (plain `go test ./...`) fails the check that Gaia opens
no TCP listener outside the tailnet; use the `make` targets.

## Joining a tailnet

`gaia host --tailnet` joins a tailnet with an embedded Tailscale client and
serves the API over HTTPS on port 443 of its tailnet address only. Nothing
is opened on the machine's own network. Without `--tailnet` the host makes no
network call at all. Tailscale and Headscale work the same way; only the
control server differs.

```sh
# Tailscale (the default control server)
GAIA_AUTHKEY=tskey-auth-… gaia host --tailnet --allow you@example.com

# Headscale, or any other control server
mkdir -p -m 700 ~/.config/gaia                    # 0700: the key file lives here too
(umask 077; printf '%s' "$KEY" > ~/.config/gaia/authkey)   # 0600
gaia host --tailnet --control-url https://headscale.example.com \
  --auth-key-file ~/.config/gaia/authkey --allow tag:gaia
```

- **Control server.** `--control-url URL` names it. Leave it out for
  Tailscale's. For Headscale, give the URL of your Headscale server.
- **Auth key.** Create a key in the Tailscale admin console, or with
  `headscale preauthkeys create`. Gaia reads it from `$GAIA_AUTHKEY` or
  `$TS_AUTHKEY`, or from `--auth-key-file PATH` (the file must not be group
  or other readable). It is never a command-line argument and never logged.
  Make `~/.config/gaia` yourself at mode 0700, as above: the credential
  store's key file goes in the same directory, and Gaia refuses that
  directory if group or others have any access (a plain `mkdir` under a
  umask of 002 gives 0775; fix one with `chmod 700 ~/.config/gaia`).
  After the first join the node key lives in the state directory
  (`<state>/tsnet`), and later starts need no auth key.
- **Allowlist.** Every tailnet request is checked against the identity the
  control server gives the caller. An entry is a login name
  (`you@example.com`), a tag (`tag:gaia`) or a node's tailnet name
  (`node:gaia-laptop`). `node:` takes the name the control server assigned
  the node, the `TAILNET NAME` column of `gaia nodes` and the `tailnet_name`
  the node logs at start, never the name the node claims for itself.
  Give entries with `--allow ENTRY` (repeatable) or `--allow-file PATH`, one
  per line with `#` comments. A caller who matches no entry gets `403` and
  the host logs a warning. `--tailnet` with an empty allowlist refuses to
  start.
- **Certificates.** With Tailscale and HTTPS enabled for the tailnet, the
  host serves the Tailscale-issued certificate for its MagicDNS name. When
  none is available (Headscale, or a client using the bare tailnet address),
  it serves a self-signed certificate made on first start and kept in
  `<state>/tsnet/gaia-tls.{crt,key}`.
- **Name.** The host asks the control server for the tailnet name
  `gaia-<machine name>` (on a machine called `studio`, `gaia-studio`), so it
  never collides with the machine's own Tailscale device, which already
  holds the machine name. `--name NAME` chooses another. The name is kept
  in `<state>/name` and reused on every later start; with `--node`, the
  host's own node is registered under it too. Once joined, the host
  logs the name it was given (`"msg":"tailnet name assigned"`, with
  `tailnet_name` and `tailnet_dns_name`). If the control server still gave
  it another name, typically with a suffix because the name was taken, it
  also logs a warning naming the `--host` nodes must use.

## Adding a machine

Run `gaia node` on each other machine. It joins the same tailnet, registers
with the host and heartbeats, and answers `gaia` commands on that machine
by passing them to the host. So `gaia nodes` lists every machine wherever
you run it.

```sh
# Once: join the tailnet with an auth key (as for the host).
# The host runs on the machine "studio", so its tailnet name is gaia-studio.
GAIA_AUTHKEY=tskey-auth-… gaia node --host gaia-studio --join

# Every start after that needs no key.
gaia node --host gaia-studio
```

- **`--host NAME`** is the host's tailnet name, the `tailnet_name` the host
  logs at start: `gaia-<host machine name>` unless the host was given
  `--name`. Its full MagicDNS name and its tailnet IP work too. It is not
  the host machine's own Tailscale name: that device runs no Gaia host, and
  a node pointed at it logs that nothing answers on port 443. The host's
  allowlist must admit the node (for example `--allow tag:gaia`, or
  `node:<the node's tailnet name>` per machine).
- **`--name NAME`** is the node's name in the registry and the tailnet name
  it asks for. It defaults to `gaia-<machine name>` and is kept in
  `<state>/name`. Names use `a-z`, `0-9` and `-`. Each machine keeps its
  name: another machine cannot register under it. The node logs the tailnet
  name it was given at start. When the control server gave it another name
  than it asked for, the node logs a warning, `gaia nodes` shows that name
  under `TAILNET NAME`, and the host's `node:` entry must use it.
- **Machines set up with Gaia v0.0.1.** A state directory that joined the
  tailnet, or (for the host) held a registry, before names were kept keeps
  the name it had then, the machine name, and records it. To move such a
  machine to its `gaia-` name: stop the daemon, remove the device from the
  tailnet (admin console, or `headscale nodes delete`), delete
  `<state>/tsnet` and `<state>/name`, and join again with an auth key
  (`gaia node --host … --join`; for the host, keep `<state>/gaia.db`, the
  registry, and start `gaia host --tailnet --name gaia-<machine name>` with
  `$GAIA_AUTHKEY` set: without `--name` the kept registry makes it ask for the
  machine name again). The new name is recorded, so later starts need no
  `--name`. A re-joined node is a new tailnet identity and
  registers as a new node: remove the old entry with
  `gaia nodes remove <old name>`. Nodes then use the host's new name in
  `--host`, and `node:` entries the nodes' new names.
- **Heartbeats.** The host sets the interval (`gaia host
  --heartbeat-interval 10s`, the default) and marks a node `offline` after
  `--missed-heartbeats` (default 3) intervals without one. A node keeps
  running while the host is down, retries with backoff, and registers again
  when the host returns. Restarted with the same state directory, a node
  keeps its id. Until a node's first heartbeat after registering is
  answered, which is normally about a second, a `gaia` command on that machine
  waits at most 3 s for the host. If the host does not answer in that time,
  the command says the node is re-establishing its connection to the host.
  Run it again a few seconds later.
- **Versions.** The host accepts nodes at its own API version and one
  behind. Any other node is refused, with the command that fixes it.
- **State.** A node's state directory holds only the tailnet client's state
  (`<state>/tsnet`) and its name (`<state>/name`): no auth key and no
  credentials. The tailnet client writes nothing outside `<state>/tsnet`,
  its logs directory included.
- **Removing a machine.** `gaia nodes remove NAME` removes a retired
  machine. A node still running registers again at its next heartbeat, so
  stop `gaia node` on it first.
- **Where a node finds the agents.** `gaia nodes clients [-o text|json]`
  shows, for every node and each agent client (`claude`, `opencode`), the
  program a session started now would run and what found it (`named`,
  `path` or `default`; see [The session's PATH](#the-sessions-path)), or
  "not found" with the directories searched. It starts nothing. A node that
  is offline or too old to answer is one `unavailable` row saying why.

## Running Metis agents on a node

`gaia run … --wait` acts like an agent process started on this machine, so
Metis can start any of its agents on
any node. `metis launch` and `metis auto` both work this way. In
`.metis/project.yaml`, prefix the agent's `launch` argv with
`gaia run --node NODE --profile PROFILE --wait --` and set `remote: true`.
The profile lends the agent a credential from the host (see
[Credentials](#credentials) and [Profiles](#profiles)), so no agent is
ever signed in on a node.

With subscriptions: a Claude token from `claude setup-token` for the
coder, a ChatGPT login exported from opencode for the reviewer.

```sh
gaia creds add claude-a --kind subscription --provider anthropic --expires 2027-11-22
opencode auth export | gaia creds add chatgpt --kind subscription --provider openai
gaia profiles add claude-max --surface claude-code --cred claude-a
gaia profiles add chatgpt --surface opencode --cred chatgpt
```

```yaml
agents:
  claude-code/opus-5-5:
    surface: claude-code
    model: claude-opus-5-5
    remote: true
    launch: [gaia, run, --node, gaia-studio, --profile, claude-max, --wait, --,
             claude, -p, "{prompt}", --model, "{model}",
             --permission-mode, acceptEdits,
             --allowedTools, "Bash(metis:*)", "Bash(git:*)"]
  codex/gpt-6-astra:
    surface: opencode
    model: openai/gpt-6-astra
    remote: true
    launch: [gaia, run, --node, gaia-laptop, --profile, chatgpt, --wait, --,
             opencode, run, --model, "{model}", "{prompt}"]
```

With API keys: the keys stay on the host. Each agent gets a base URL on
its node's 127.0.0.1 forwarder and a session token, and the host's proxy
swaps the token for the key. `gaia usage` shows each request's tokens,
read from plain and streamed (`text/event-stream`) responses. A request
over an upgraded connection (HTTP 101, such as a WebSocket) is passed
through but not read: it is counted with unknown tokens. opencode's
OpenAI API-key requests showed as such at the Phase 2 gate; the cause is
not yet confirmed.

```sh
printf '%s' "$ANTHROPIC_API_KEY" | gaia creds add anthropic-key --kind api_key --provider anthropic
printf '%s' "$OPENAI_API_KEY" | gaia creds add openai-key --kind api_key --provider openai
gaia profiles add claude-api --surface claude-code --cred anthropic-key
gaia profiles add openai-api --surface opencode --cred openai-key
```

```yaml
agents:
  claude-code/opus-5-5:
    surface: claude-code
    model: claude-opus-5-5
    remote: true
    launch: [gaia, run, --node, gaia-studio, --profile, claude-api, --wait, --,
             claude, -p, "{prompt}", --model, "{model}",
             --permission-mode, acceptEdits,
             --allowedTools, "Bash(metis:*)", "Bash(git:*)"]
  codex/gpt-6-astra:
    surface: opencode
    model: openai/gpt-6-astra
    remote: true
    launch: [gaia, run, --node, gaia-laptop, --profile, openai-api, --wait, --,
             opencode, run, --model, "{model}", "{prompt}"]
```

- **`--model` for opencode** names an `openai/` model (here through
  `model: openai/…`, which Metis puts in `{model}`). Without one,
  `opencode run` may pick a free default model from another provider and
  answer with it, so the profile's lent credential is never used and
  nothing says so. Always pass `-m openai/<model>` (or `--model`) under an
  OpenAI profile, subscription or API key.
- **`NODE`** is a name from the `NAME` column of `gaia nodes`. Each agent
  can name a different node, so the coder and the reviewer of one slice can
  run on different machines.
- **`PROFILE`** is a name from `gaia profiles list`. Its surface must match
  the agent's client: `ARGV[0]` after `--` is `claude` for a `claude-code`
  profile and `opencode` for an `opencode` one, else `gaia run` exits 92.
  A pool of two or more subscriptions lets two sessions run at once, each
  on its own; a busy pool makes `gaia run` wait, then exit 92 (see
  Profiles). Which credential goes to which client is in
  [docs/providers.md](docs/providers.md).
- **`remote: true`** (Metis v0.0.25 or later) makes Metis push the current
  branch before each session and fetch it, fast-forward only, after. Gaia
  needs that: the agent runs in the node's own checkout of the
  repository's `origin` at that branch. The node pushes the agent's
  commits before `gaia run` returns, and Metis then reads the ledger from
  them. Gaia never writes to `.metis/`.
- **On each node** the agent CLI must be installed, and `metis` and `git`
  must be on `PATH` (see [The session's PATH](#the-sessions-path) for a
  node run as a service). git needs an identity to commit with: set
  `user.name` and `user.email` (`git config --global …`) as the node's
  user. Gaia sets none; a start on a node without one exits 93 with
  reason `no_identity`, saying so, before the agent runs. The agent needs no sign-in there: with `--profile` the
  session gets the lent credential and its own private configuration
  directory, and none of the node's own logins, provider variables or
  client settings. The node user needs push access to the repository.
- **Without `--profile`** a session runs in the node user's environment,
  as any process of that user would, and uses whatever login the agent CLI
  has on that machine.
- **Exit codes.** `metis launch` and `metis auto` see the agent's exit code.
  When Gaia itself fails they see a code from 90 to 99, for example 93 when
  the branch is not pushed or the node's checkout is dirty. The full table
  is in [the launcher contract](docs/contracts/launcher-v1.md).
- **Interrupts.** Ctrl-C on `metis auto` or `metis launch` stops the remote
  session.
- `metis launch --dry-run` prints the full `gaia run` argv.

## Credentials

The host holds every credential in its built-in encrypted store: agent
subscription logins and provider API keys. A secret goes in through the
`gaia` CLI on the host or on any node, and nothing reads it back out: no
command and no API call returns a secret.

```sh
# An API key, from a variable, a password manager or a file:
printf '%s' "$ANTHROPIC_API_KEY" | gaia creds add anthropic-key --kind api_key --provider anthropic

# A Claude subscription token from `claude setup-token`, typed at the prompt
# (nothing is echoed). --expires is the expiry the token was given.
gaia creds add claude-a --kind subscription --provider anthropic --expires 2027-11-22

gaia creds list                  # name, kind, provider, client, expiry, rotation
gaia creds list --events         # who added, rotated and removed what, and where
printf '%s' "$NEW_TOKEN" | gaia creds rotate claude-a --expires 2028-11-22
gaia creds remove anthropic-key
```

- **Secrets come from a prompt or standard input only.** At a terminal,
  `gaia creds add` and `rotate` ask for the secret without echoing it;
  otherwise they read all of standard input, ignoring a final newline.
  A secret given as a flag (`--secret`, `--token`, `--key`, …), as an extra
  argument or in `$GAIA_SECRET` and the like is refused: arguments stay in
  the process list and shell history.
- **From a node.** Run the same commands on any node. The node passes the
  request to the host and keeps nothing; the event records the node's name.
- **Kinds.** `api_key` stays on the host. `subscription` is bound to the
  client it was issued to: `--client` defaults to the provider's one
  client (`claude` for `anthropic`, `opencode` for `openai`).
- **Rotate** replaces the secret, records when, and sets the expiry to
  `--expires` (none when it is left out). `remove` refuses a credential a
  profile's pool still names.

### The key file

The store's key is a file, `~/.config/gaia/store.key` on Linux and
`~/Library/Application Support/gaia/store.key` on macOS (change it with
`gaia host --key-file PATH`). The host makes it, at mode 0600 in a 0700
directory, when the first credential is added, and opens the store from it
by itself at every start, so a host restarted after a reboot needs no one.
It must lie outside the state directory: a backup of the state directory
alone opens no credential, so back the key file up separately. A key file
or key file directory that grants group or others any access, is owned by
another user or lies inside the state directory is refused; if you make
the directory yourself, make it 0700 (`mkdir -m 700`). `gaia creds add`
and `rotate` check this before they ask for the secret. Anyone who can read your user's files can read
the key file, and so the store.

### The passphrase option

```sh
gaia unlock --set-passphrase     # asks twice; the key file is removed
gaia unlock                      # after each host restart
```

With a passphrase the store starts locked at every host restart until
`gaia unlock`, run on the host machine. While it is locked, credentials
cannot be added, rotated, removed or lent to a session; `gaia nodes`,
`gaia ls` and `gaia creds list` keep working. The passphrase is read from
a prompt without echo, or from standard input, and is never stored.
From standard input it is one line: a final line end is dropped, and
input with another line break is refused, changing nothing.
Running `gaia unlock --set-passphrase` again changes it. `gaia service
install host` takes `--key-file`, and the unit it writes names at most the
key file's path, never a key or a passphrase.

## Profiles

A profile names an agent surface (`claude-code` or `opencode`) and a pool
of credentials, all of one kind and one provider. A session started with
`--profile` is lent a credential of the pool: the first one, in `--cred`
order, that is free.

```sh
gaia profiles add claude-max --surface claude-code --cred claude-a --cred claude-b \
    --env DISABLE_AUTOUPDATER=1 -- claude --model opus
gaia profiles list               # name, surface, pool, default argv, env
gaia run --node gaia-studio --profile claude-max --wait          # the default argv
gaia run --node gaia-studio --profile claude-max --wait -- claude -p "Fix the test"
gaia ls -o json                  # each session's "credential" names what it was lent
gaia profiles remove claude-max
```

- **Lending.** A login its client refreshes (opencode's ChatGPT login) is
  lent to one session at a time; a token that is not refreshed (from
  `claude setup-token`) and an API key may serve several sessions at once.
  When none is free, `gaia run` says so and waits, up to ten minutes by
  default (`gaia host --credential-wait DURATION`), then exits 92. A loan
  ends when its session ends; `gaia stop` on a lost session ends its loan.
  Loans are kept across host restarts.
- **Where a lent login lives.** opencode's ChatGPT login is imported into
  a private directory (0700) for the one session and removed after it. On
  Linux that directory is in the user's runtime directory, which is in
  memory: `$XDG_RUNTIME_DIR`, or `/run/user/<uid>` when the variable is
  unset (a service installed from a shell without it), provided it is
  yours and closed to others. Where there is none (macOS, or a Linux
  machine without `/run/user/<uid>`), it is in the session's directory
  under the node's state directory, on disk, for the session's life.
- **The agent must be the surface's client.** `ARGV[0]`'s base name must
  be `claude` for `claude-code` and `opencode` for `opencode`, else
  `gaia run` exits 92. So does an unknown profile, a locked store and a
  pool credential that cannot be read.
- **`--env` is for settings.** A variable that carries a credential
  (`ANTHROPIC_API_KEY`, `CLAUDE_CODE_OAUTH_TOKEN`, `OPENAI_API_KEY`, …) is
  refused; secrets go in `gaia creds add` and the pool.
- **Without `--profile`** a session runs as before, in the node user's
  environment, lent nothing.

## Running as a service

`gaia service install` runs the daemon as a service of the current user,
started for you and restarted if it fails: a systemd user unit on Linux
(`~/.config/systemd/user/gaia.service`), a launchd agent on macOS
(`~/Library/LaunchAgents/io.github.techspeque.gaia.plist`, logging to
`~/Library/Logs/gaia/gaia.log`). It needs no root and never runs `sudo`.
How it behaves at logout and reboot differs by platform; see the last
points below.

```sh
gaia service install host --node                     # local-only
gaia service install host --tailnet --allow tag:gaia # a tailnet host
gaia service install node --host gaia-studio         # another machine
gaia service uninstall
```

- The role takes the flags of `gaia host` or `gaia node`, `--name`
  included. `--join` and
  `--auth-key-file` are refused: a unit never holds an auth key. For a
  tailnet host or a node, join once by hand first (see above), stop it, then
  install; install refuses a state directory with no tailnet state.
- The unit runs this binary with an absolute `--state` (default as for the
  daemon), and carries only `XDG_RUNTIME_DIR` and `TMPDIR` from your shell,
  which decide where the daemon's socket is. `gaia` commands in any shell
  of yours find it, with or without those variables: they look in each
  place a daemon of your user may listen (`$XDG_RUNTIME_DIR/gaia`, on Linux
  `/run/user/<uid>/gaia`, then `$TMPDIR/gaia-<uid>` and `/tmp/gaia-<uid>`).
- Installing twice changes nothing and says so; installing with other flags
  rewrites the unit and restarts the service. Gaia marks every unit it
  writes and refuses to overwrite or remove one it did not write.
- Running sessions outlive a stop, restart or upgrade of the service: the
  unit stops only the daemon (`KillMode=process`; on macOS
  `AbandonProcessGroup`), and the next daemon reattaches to them. A unit
  written by an earlier Gaia (v0.0.4-rc.2 or older) stops every session with the daemon:
  after upgrading, run `gaia service install` once more with the same
  flags. It rewrites the unit and restarts the daemon under the new one,
  and the sessions running then survive that restart.
- `gaia service uninstall` stops the service and removes the unit. The state
  directory stays.
- On Linux, a user service stops at logout and does not start at boot
  unless lingering is on. When it is off, install prints the one command to
  run, `loginctl enable-linger USER`; Gaia never runs it. With lingering
  on, it survives logout and starts at boot.
- On macOS, the launchd agent runs in your login session: it stops when you
  log out and starts again when you next log in. After a reboot it starts
  at your login, not at boot.
- Windows is not supported yet.

### The session's PATH

A service gets the system's short PATH, not your shell's, and `claude` and
`opencode` install themselves under your home directory. So a node builds
every session's PATH in this order:

1. **named:** each directory you give with `--session-path DIR`, in the
   order given;
2. **path:** the PATH the node's own environment has, unchanged (what
   `which` answers in the service's environment; nothing reads your shell
   profile);
3. **default:** `~/.local/bin` (claude) and `~/.opencode/bin` (opencode),
   each only when it exists, is owned by you and is not writable by group
   or others; one that fails is left out, and said so: one warning in the
   daemon's log at start and each time that changes, a row in `gaia
   nodes clients` (`skipped` in its JSON), and a line in the error of a
   start whose agent is then not found.

So a directory you name wins over a system one, and a default never does.
A directory already earlier in the list is not repeated.
`gaia nodes clients` shows what each node finds, and by which step.

`--session-path` is repeatable and takes two kinds of value, on
`gaia node`, `gaia host --node` or `gaia service install` (which writes it
into the unit):

- **`DIR`**: an absolute directory put first, before the node's PATH;
- **`none`**: leaves the defaults out. It may be combined with `DIR`.

```sh
gaia service install node --host gaia-studio --session-path /opt/agents/bin                          # /opt/agents/bin, then PATH, then the defaults
gaia service install node --host gaia-studio --session-path /opt/agents/bin --session-path none      # /opt/agents/bin, then PATH
gaia service install node --host gaia-studio --session-path none                                     # PATH only
```

The word `default` is no longer taken: the defaults are there unless
`none` says otherwise, and `--session-path default` is refused saying so.

A directory you name must be absolute, owned by you and not writable by
group or others (`chmod go-w DIR`). One that is not refuses the install
and the daemon's start, saying why; if it goes bad later, session starts
are refused, saying why, until it is fixed. It is never skipped quietly. The checks run again at every session start, so a client
installed after the daemon started is found without a restart.

When the agent is still not found, the error lists every directory of the
session's PATH that was searched.

## Footprint

Measured on v0.0.2 (linux/amd64), Phase 0 gate, two Ubuntu 26.04 machines
on a tailnet, each daemon a user service idle for about 11 minutes with two
registered nodes and no sessions:

| | Resident memory (VmRSS) | CPU, idle |
|---|---|---|
| `gaia host --tailnet --node` | 41.7 MB | 0.09 s per minute |
| `gaia node` | 39.9 MB | 0.10 s per minute |

The service's cgroup reports about 20 MB (`MemoryCurrent`) for each; VmRSS
also counts the binary's shared pages. Release binary: 26.2 MB
(linux/amd64, 26,198,178 bytes); release archives 8.6–10.6 MB.

## Contributing and security

See [CONTRIBUTING.md](CONTRIBUTING.md). Report vulnerabilities privately as
described in [SECURITY.md](SECURITY.md), never in a public issue.
