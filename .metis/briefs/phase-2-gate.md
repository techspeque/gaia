# phase-2-gate — Phase 2 gate: composed-system validation

- **Type:** gate | **Risk:** high | **Priority:** p2
- **Coder:** claude-code/opus-5-5 | **Date:** 2026-11-30

This brief was written by the operating session with the Human on
2026-11-30. The run gathers evidence; the verdict is the Human's.

## Phases being validated

Phase 1 (Sessions) and Phase 2 (Credentials), together, as the plan's
Phase Gate section says. Release candidate v0.0.4-rc.2 (commit 4f0d768),
installed by the Human on both gate hosts. Gate host A runs the Gaia host
and a node; gate host B (GPU) runs a node. Names, addresses and logins
are in `.local/hosts.md` only (ADR-0012 rule 7).

Before the run (the Human and the operating session, 2026-11-30): four
real credentials and four profiles were added on the host (a Claude
subscription, a ChatGPT login exported from opencode, an Anthropic and an
OpenAI API key; profiles `claude-max`, `chatgpt`, `claude-api`,
`openai-api`). Each profile completed a one-line prompt on each node
through `gaia run --profile … --wait` against a real repository, on
rc.1 and again on rc.2; with no profile, neither node's client was
signed in. opencode needs `-m openai/<model>`.

## Decisions for this gate (the Human, 2026-11-30)

- **One Claude subscription**, no fake second token. The pool-of-two
  scenario is not run (recorded in the plan).
- **No reboot of the host machine.** The scenario "after the host
  machine reboots, with no person present, `gaia run --profile` works" is
  not run. In its place, and not equal to it: the host daemon is
  restarted with `systemctl --user restart gaia`, and a profile session
  must work afterwards with nobody unlocking anything.
- **No eight-hour session.** That performance check is not run, and with
  it the ChatGPT login being refreshed in place during a long session is
  not observed.
- **The integrated run uses a throwaway repository**, created for the gate.
- **No real credential is rotated or removed.** `gaia creds rotate` and
  `remove` are shown with planted test credentials. "Removing an API key
  refuses the next request of a session already running" is not run.
- **The passphrase scenario runs on a separate throwaway host instance**
  with its own state directory, never on the real store.
- **"A local login of another account" is a planted fake login file**,
  removed afterwards. The clients on the gate hosts are never signed in.
- **The proxy "unexpected EOF"** (fix-0007 diagnostics, cause unknown) is
  left in. If it appears in an API-key check it is a finding with the
  diagnostics attached, not a reason to stop the run.

## Prerequisites, settled on 2026-11-30

- `metis` v0.0.25 is installed in the login user's `~/.local/bin` on both
  gate hosts (the operating session, at the Human's request), and a
  session on each node finds it there.
- **The caller is gate host A.** Decided by the Human on 2026-11-30: the
  gate runs with host A as the caller; the laptop has no Gaia daemon yet.
  G1 runs `metis auto` on host A. G2 uses host A as the caller that goes
  away (its `gaia run --detach` shell is closed) and host B as the second
  machine; "the laptop closed" itself is not observed.

Found while preparing, to be recorded by the run as a finding against
feat-0001 with whatever else it sees: on both gate hosts `~/.local/bin`
and `~/.opencode/bin` had mode 0775 (the distribution's default with a
private group per user), so Gaia left both default directories out and
said nothing; a session did not find `metis` until the operating session
removed group write from `~/.local/bin`. `~/.opencode/bin` is still 0775.

## Checks

From `.metis/plans/phase-2-plan.md`, Phase Gate. "(P1)" marks a Phase 1
scenario.

| # | Check | Passes when |
|---|---|---|
| G0 | Versions and inventory | every `gaia` on the gate hosts reports 0.0.4-rc.2; `gaia nodes` shows both online; `gaia creds list` and `gaia profiles list` (names only) recorded; listening sockets and the files under each state directory recorded before anything else |
| G1 | (P1) The integrated run | in the throwaway repository, `metis auto` takes one slice to reviewed with the coder on one node (Claude Code, `claude-max`) and the reviewer on the other (opencode, `chatgpt`, an `openai/` model), both launched by `gaia run --profile … --wait` with `remote: true`; the commits are on the remote; neither node's client is signed in |
| G2 | (P1) Detached session outlives its caller | a `--detach` session started from host A keeps running after the shell that started it is gone, and is listed and followed from host B. The laptop closed: not observed |
| G3 | (P1) Node daemon restarted, and its binary upgraded, mid-session | on host B: a session printing a numbered line each second runs through `systemctl --user restart gaia`, and through an install of rc.1 followed by rc.2 with a restart each; no line is lost or repeated, and the caller gets the session's real exit code |
| G4 | (P1) Host killed mid-session | `systemctl --user kill -s KILL gaia` on host A while a session runs on host B: the session runs on, and its result is recorded once the host is back |
| G5 | (P1) `gaia attach` from two machines | two attachments to one interactive session show the same screen; detaching one leaves the other |
| G6 | (P1) Dirty checkout, caller ahead of the remote | each exits 93 and changes nothing in the node checkout |
| G7 | (P1) Every Gaia process killed at an arbitrary moment | the node checkout is in a state a person can continue by hand (`git status` clean or showing only the session's work; no lock left that blocks git) |
| G8 | (P1) Planted secrets in session output | a session prints the gate's test secrets; scrollback, logs and API responses hold none of them |
| G9 | (P1) JSON and the contract | every `-o json` output produced in the run matches its fixture; `docs/contracts/launcher-v1.md` is marked v1 in this gate's change |
| G10 | One ChatGPT login, two sessions | a second opencode session on `chatgpt` waits while the first runs, says so, and starts when the first ends with no new sign-in. Refresh during a long run: not observed |
| G11 | Lent credential wins over a local login | on a node with a planted fake login for the client, a profile session authenticates with the lent credential (the prompt completes); without a profile the fake login fails. The fake is removed |
| G12 | API-key sessions and usage | a real Claude Code session and a real opencode session each complete a prompt through `claude-api` and `openai-api`; the provider's key is in no file, environment or process argument on either node; `gaia usage` shows their tokens |
| G13 | Host daemon restarted, nobody present | after `systemctl --user restart gaia` on host A, `gaia run --profile` works with no unlock (stands in for the reboot, which is not run) |
| G14 | Passphrase option | on the throwaway host instance: after a restart `gaia run --profile` exits 92 and says the store is locked, `gaia unlock` restores it, and the passphrase is in no log and no process list. No unit is involved, so "not in the unit" is not observed |
| G15 | A credential added from a node's machine | a test credential added with `gaia creds add` on host B is used by the next session, is in no file or log on host B, and its event names that node; no command prints a stored secret |
| G16 | Secret sweep | planted test credentials of every kind, on throwaway profiles with a fake agent that prints its environment, appear in none of: logs, scrollback, API responses, process arguments, unit files, the nodes' state directories, and host files other than the encrypted store and the key file |
| G17 | Rotate and remove, test credentials only | a rotated test credential's new value, and a removed one's absence, take effect on the next session on both nodes |
| G18 | Session token misuse | a session token copied out of a session is refused from the other node, and from its own node once the session has ended |
| G19 | Listening sockets | on both hosts Gaia's TCP listeners are on the tailnet interface and 127.0.0.1 only; the forwarder exists only while an API-key session is live; the only other socket is the tailnet client's WireGuard UDP port |
| G20 | Wrong client for a profile | exits 92 on a real node and injects nothing |
| G21 | Where clients are found (feat-0001) | `gaia nodes clients` answers for both nodes; a throwaway program placed only in a default directory is found there by a session |
| GP1 | (P1) Start-up cost | `gaia run --wait` with a profile adds under one second to a session's start on the LAN, median of 10 |
| GP2 | (P1) 10 MB of output | streams without loss (byte count and checksum equal) and supervisor, node and host memory return to within a stated margin of idle |
| GP3 | Proxy latency | under 50 ms added to the first byte of a streamed response, median of 20 requests, against the same request sent direct. The direct request needs the key on the caller, so it is sent from the host through a path that never writes the key anywhere else; if that cannot be done without exposing the key, the check is PENDING (Human) with the reason |
| GP4 | Memory after 100 MB proxied | host and node resident memory within 20 MB of idle, figures recorded in the README. Uses a test upstream, not a provider |
| GP5 | Recovery after an outage | after a node or the host returns, an API-key session's requests succeed again within 30 s |

Not run, on the Human's decisions above: the pool of two subscriptions,
the host reboot, the eight-hour session, removing a real API key under a
running session.

## Declared file scope

- **owned_paths:**
  - .metis/briefs/phase-2-gate.md
  - README.md
  - docs/contracts/launcher-v1.md
  - docs/agents.md
- **read_only_paths:** everything else

README.md only for the memory figures (GP4). The launcher contract only
for its status line (G9), and only if G1 to G9 show nothing against it.
`docs/agents.md` only to add what was observed on Linux. No product code
changes: a defect is a finding with file:line, expected and actual.

## Rules for this run

- No sudo, no reboot. Allowed on the gate hosts, because the checks call
  for them: `systemctl --user restart|kill gaia`, installing a Gaia
  candidate into the user's own `~/.local/bin` with `install.sh`, and
  starting a throwaway `gaia host` by hand with its own state and runtime
  directories.
- The real store is left as it was found: the same four credentials and
  four profiles, checked by name before and after. No real credential is
  rotated, removed, printed or copied. Test credentials and profiles are
  named `gate-…` and removed at the end.
- No secret value, real or test, is written into this brief or any
  committed file. Test secrets are generated for the run.
- Real provider calls are kept small: one-line prompts, the cheapest
  model that serves the purpose. Load and memory checks use a fake agent
  or a test upstream, never a provider.
- Nothing on the hosts that belongs to Ship or to anything else is
  changed. Every throwaway file, repository checkout and process the run
  creates is listed and removed, or listed as left.
- Evidence is kept outside the repository.
- A step that needs root or a person is PENDING (Human) with its exact
  command.

## Evidence criteria

- [ ] All phase slices coded and reviewed
- [ ] Cross-module integration tests pass
- [ ] No interface mismatches at seam points
- [ ] Performance/resource usage acceptable

## Report

(the run's: G0 to G21 and GP1 to GP5, each with times, commands, exit
codes and what was observed; a findings table; a status table. Not
flipped: the verdict is the Human's.)
