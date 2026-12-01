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

### Run 1 — 2026-11-30, v0.0.4-rc.2

Coder's evidence; the verdict is the Human's. Release candidate
v0.0.4-rc.2 (commit 4f0d768) on both gate hosts; branch
`feature/phase-2-credentials`. Run by the agent from the laptop over ssh,
22:28–23:02Z. Every `gaia` command ran on a gate host
(`~/.local/bin/gaia …`), with host A as the caller unless a step says
otherwise; stdin from `/dev/null` unless a secret was piped. Sessions that
needed a repository and no commits used an existing private repository of
the maintainer's on `main` (the "test repository"); G1, G6 and G7 used the
throwaway repository. Fake agents are `testdata/fakeagent` built for
linux/amd64, run under the base names `claude` and `opencode`. Test
secrets: nine values generated for the run with `openssl rand`, of each
credential kind, plus a passphrase and a fake local login. Evidence
(captured output, logs, timings) is kept outside the repository. No sudo,
no reboot, nothing of Ship touched.

"Observed" is what a command printed or a file held. "Inferred" is marked.

#### G0: versions and inventory — PASS

- 22:28:19Z `gaia --version` on both hosts: `gaia 0.0.4-rc.2 (commit 4f0d768) linux/amd64`; both daemons systemd user services, `NRestarts=0`. Clients on both: Claude Code 2.1.332, opencode v2.4.3, metis 0.0.25.
- 22:28:23Z `gaia nodes` (exit 0): node A and node B online, 0.0.4-rc.2, API 3. `gaia creds list` (exit 0): `anthropic-key`, `chatgpt-sub`, `claude-sub`, `openai-key`. `gaia profiles list` (exit 0): `chatgpt`, `claude-api`, `claude-max`, `openai-api`. `gaia nodes clients`: both clients at `/usr/local/bin`, found by `path`, on both nodes.
- 22:28:29Z sockets (`ss -lntup`): Gaia's own kernel sockets on each host are two UDP sockets bound to the physical interface (the embedded tailnet client); no Gaia TCP listener; the local socket `/tmp/gaia-1000/gaia.sock`. State: host A `gaia.db` (+ WAL, two migration backups), `name`, `forwarder.json`, 21 session directories; host B `name`, `forwarder.json`, `tsnet/`, `workspace/`, 21 session directories. `~/.config/gaia`: host A 0700 (`authkey`, `store.key`), host B 0775 (`authkey` only). `~/.local/bin` 0755 and `~/.opencode/bin` 0775 on both. No `~/.claude/.credentials.json` on either host.

#### G1 (P1): the integrated run — PASS, on the second attempt

- 22:28:53Z `gh repo create techspeque/gaia-gate-sandbox-91b780 --private` from the laptop. Contents: `lib.sh` (`greet`), `test.sh`, an OVERVIEW and a one-workstream plan ("add `add A B` and its checks"), seeded to one slice `phase-0-ws-0.1`; verify `sh test.sh`. Agents: coder `claude-code/sonnet`, launch `gaia run --node <node B> --profile claude-max --wait -- claude -p {prompt} --model sonnet …`; reviewer `opencode/gpt-5-6-luna`, launch `gaia run --node <node A> --profile chatgpt --wait -- opencode run --model openai/gpt-5.6-luna {prompt}`; both `remote: true`. Cloned on host A at `dev`; `metis auto --max-slices 1` started with `setsid nohup`.
- Attempt 1, 22:29:44Z: coder session 1 exited 0 with no progress. The agent reported `metis commit --brief` failed: `Author identity unknown` — host B has no git identity (no `~/.gitconfig`). It left its brief staged in the node checkout, so sessions 2 and 3 exited 93 in 0 s (`sync before session failed: dirty (branch auto/phase-0-ws-0.1)`); `metis auto` stopped `session_failed`, exit 3, 22:30:09Z. Finding F-4.
- Between attempts: the staged file was removed from host B's node checkout by hand, and `user.name`/`user.email` set in that checkout's own git config (the identity host A uses); nothing global changed. `metis wait phase-0-ws-0.1 --clear`.
- Attempt 2, 22:31:12Z: session 4, coder on node B, exit 0, 24 s, outcome `coded` (brief, feature, flip committed via `metis commit`, `metis verify --post` all green). Session 5, reviewer on node A, opencode `> build · gpt-5.6-luna`, exit 0, 52 s, `Verdict: PASS`, flip reviewed, archived. `metis auto`: `reviewed and archived … fast-forward merged into dev`, `stopped (step_done)`, exit 0, 22:32:38Z.
- Remote `dev` holds `01d9c95` brief, `b70106b` feature, `89b2a98` flip coded, `4334e77` flip reviewed, `6095a71` archive (`git ls-remote`); `origin/auto/phase-0-ws-0.1` deleted. `gaia ls -o json`: session 4 `profile claude-max`, `credential claude-sub`; session 5 `profile chatgpt`, `credential chatgpt-sub`; both `exited 0`, `sync done`.
- Neither client signed in, 22:48:41Z, no profile on each node: `claude -p` → `Not logged in · Please run /login`, exit 1; `opencode run -m openai/gpt-5.4-mini` → `Model unavailable`, exit 1.

#### G2 (P1): detached session outlives its caller — PASS

- 22:40:40Z on host A, in an ssh shell: `gaia run --node <node A> --repo … --detach -- fakeagent stream:40:1s exit:7` printed the id and exited 0; the ssh shell ended.
- 22:40:46Z on host B: `gaia ls` listed it `running`; `gaia logs SID --follow` followed it to `line 40`, exit 0; `gaia ls -o json` then `exited`, `exit_code 7`, `sync done`. The laptop closed: not observed.

#### G3 (P1): node daemon restarted and upgraded mid-session — FAIL (F-1)

- 22:44:43Z caller on host A: `gaia run --node <node B> … --wait -- fakeagent stream:200:1s exit:5`.
- 22:45:33Z on host B `systemctl --user restart gaia`. The output stopped at `line 50`; the node journal shows `session state … exited` at the stop; the caller exited **143** at 22:45:39Z; `gaia ls -o json`: `exited`, `exit_code 143`. The unit has no `KillMode` (`KillMode=control-group`, systemd's default), so stopping the service signals every process in its cgroup, the session's supervisor and agent included.
- 22:45:37Z `sh install.sh --version v0.0.4-rc.1` (exit 0) and restart: node back `0.0.4-rc.1`, online. 22:46:28Z a second session (`stream:60:1s exit:5`); 22:46:38Z `install.sh --version v0.0.4-rc.2`; 22:46:41Z restart: output stopped at `line 12`, caller exit 143 at 22:46:46Z. Host B ends on `0.0.4-rc.2`, online.
- What did hold: no line was repeated, and the caller's exit code was the agent's (killed by SIGTERM, 128+15). Lines were lost because the agent was killed.

#### G4 (P1): host killed mid-session — PASS

- 22:47:03Z caller on host A: session on node B, `stream:40:1s exit:4`. 22:47:12Z `systemctl --user kill -s KILL gaia` on host A (`activating auto-restart`, back after 5 s, `NRestarts` 2→3). On host B the agent ran on.
- The caller printed `line 1`…`line 40` once each (diffed against `seq`) and exited **4** at 22:47:45Z. `gaia ls -o json`: `exited`, `exit_code 4`, `sync done`.

#### G5 (P1): `gaia attach` from two machines — PASS

- 22:41:39Z host A, under a pseudo-terminal (`script`): `gaia run --node <node B> … --interactive -- sh`. 22:41:48Z host B: `gaia attach SID`.
- Typed on A `echo marker-one-$((6*7))`: both screens show it and `marker-one-42`. Typed on B `echo marker-two-from-B`: both show it. Ctrl-] on B: `gaia: detached from session …; it runs on`, exit 0. Typed on A after: A shows `marker-three-after-B-left`; session `running`. `exit 3` on A: `session … exited (exit code 3)`, A's `gaia run` exit 3.

#### G6 (P1): dirty checkout, caller ahead — PASS

- 22:42:26Z, throwaway repository. Caller ahead: a local commit on `main` in host A's clone, `gaia run --node <node B> --wait -- true` → exit **93**, `branch main is 1 commit(s) ahead of origin: push it first`; remote `main` unchanged; node checkout unchanged (branch, HEAD `89b2a98`, clean, no stash).
- Untracked file in the node checkout → exit **93**, `checkout has uncommitted or untracked changes`; the file still there, HEAD and branch unchanged, the agent did not run (`should-not-exist` absent). Modified tracked file (`lib.sh`) → exit **93**, the change still there. Also seen unplanned in G1 attempt 1 (sessions 2 and 3).

#### G7 (P1): every Gaia process killed — PASS

- Attempt 1 (22:42:44Z) landed after the session had ended (all 40 commits made, pushed, caller exit 0); repeated.
- 22:43:24Z caller on host A: session on node B, branch `gate-g7`, committing one file every 0.2 s. 22:43:55Z `pkill -KILL -u $USER -x gaia` on both hosts (host A: host daemon and the caller; host B: node daemon and supervisor). systemd restarted both daemons.
- The agent died with them (its last commit `gate g7 173`; F-1, same cgroup). Node checkout: `## gate-g7...origin/gate-g7 [ahead 133]`, nothing uncommitted, no `*.lock` under `.git`, `git fsck` exit 0 (dangling trees only). A person can push it by hand. The caller exited 137. `gaia ls -o json`: `state lost`, `exit_code null`, `sync pending`.

#### G8 (P1): planted secrets in session output — PASS

- 22:32:21Z fake agents on four test profiles, on both nodes, printed their whole environment (the lent subscription token in one write and in two half-writes, the session tokens, the API-key session's variables). In the caller's live output every such value was `[REDACTED]`; none of the test credential values appeared (counted by `grep -cF`).
- 22:58:54Z sweep (G16): scrollback of the 86 sessions since 22:31Z through `gaia logs`: 0 lines with a credential value, 8 `[REDACTED]` markers; scrollback files on both nodes: none; API responses (`ls`, `creds`, `events`, `profiles`, `usage`, `nodes`, `nodes clients`, 101,532 bytes): no credential value; journals: none.
- Control: a random value printed by the agent, which Gaia was never given, is in scrollback (and, being in the argv, in `gaia ls`). Gaia redacts the values it lent; other output is not altered, as the contract says.

#### G9 (P1): JSON and the contract — PASS for the fixtures; contract not marked v1

- 22:59Z `gaia nodes`, `ls`, `creds list`, `creds list --events`, `profiles list`, `usage --since 24h`, `nodes clients`, each `-o json` on host A, and `nodes -o json` on host B, compared with `testdata/contract/gaia/api-v1/*.json`: every key path and value type matches; key order of the first element equal; enumerated values seen (`state` exited/failed/lost, `sync` ""/done/pending, `mode`, event `action`) are all in the fixtures.
- `docs/contracts/launcher-v1.md` status line **not changed**: the brief allows it only if G1 to G9 show nothing against it, and G3 failed. The Human decides.

#### G10: one ChatGPT login, two sessions — PASS

- 22:34:08Z two `gaia run --profile chatgpt --wait -- opencode run -m openai/gpt-5.6-luna 'Reply with exactly: …'`, one per node, 2 s apart. The second printed at 22:34:10Z `gaia: no credential of profile chatgpt's pool (chatgpt-sub) is free; waiting up to 10m0s for one`. The first answered `first`, exit 0, 22:34:13Z; the second started at 22:34:15Z, answered `second`, exit 0. No sign-in. Refresh during a long run: not observed.

#### G11: lent credential wins over a local login — PASS

- 22:48:29Z on host B, after checking no real login file existed: a fake `claudeAiOauth` login written to `~/.claude/.credentials.json` (0600). With `--profile claude-max`: `ok`, exit 0. Without a profile: `Failed to authenticate: OAuth session expired and could not be refreshed`, exit 1. The fake was removed (`rm -v`).

#### G12: API-key sessions and usage — FAIL in part (F-2)

- 22:34:48Z `--profile claude-api` on host B, `claude -p … --model haiku`: `ok`, exit 0. `--profile openai-api` on host A, `opencode run -m openai/gpt-5.4-mini`: `> build · gpt-5.4-mini`, `ok`, exit 0.
- During both, a watcher read every `claude`, `opencode` and `gaia` process's environment and arguments every 0.3 s: no key-shaped string (`sk-ant-api…`, `sk-proj-…` and similar) in any; `ANTHROPIC_AUTH_TOKEN` / `OPENAI_API_KEY` held a Gaia session token (`gaia_s…`). Files on host B (state, `~/.claude*`, opencode data, `~/.config`, `~/.cache`, `/tmp`) and session files on host A: no key-shaped string; journals: none.
- `gaia usage --since 1h`: `anthropic-key`, `claude-haiku-5-5`, 3 requests, 55,062 tokens in, 12 out, 0 unknown. `openai-key`: every request `unknown` with 0 tokens (model `""` 3 requests, `gpt-6-luna` 3 requests). Claude Code's tokens are shown; opencode's are not.
- The proxy "unexpected EOF" was not seen in any API-key check (the only "unexpected EOF" lines in the host journal are the tailnet client's control poll, `component tsnet`).

#### G13: host daemon restarted, nobody present — PASS

- 22:48:03Z `systemctl --user restart gaia` on host A; journal `credential store unlocked with the key file`; nodes online; `gaia run --node <node B> --profile claude-max … claude -p … --model haiku` → `ok`, exit 0, 22:48:19Z. The reboot itself: not run (Human's decision).

#### G14: passphrase option — PASS (F-6)

- 22:49:55Z throwaway host on host A: `gaia host --state ~/gaia-gate/g14/state --node --key-file …/keydir/store.key`, `XDG_RUNTIME_DIR` a private directory for it and its CLI. A test API key and profile added; key file made. `gaia unlock --set-passphrase` with the passphrase piped twice (as a person would type it twice): exit 0, `the key file it was sealed with is removed`.
- The first script waited forever on a `wait` of its own and was stopped; the second's exit codes were wrong (script error). The third, 22:53:45Z, after a restart of the instance: `gaia run --profile gate-p-throw` → exit **92**, `the credential store is locked; run gaia unlock on the host`; `gaia creds list` still worked; `creds add` refused. `gaia unlock` with the passphrase → exit 1, `the passphrase does not open the credential store`: from standard input `--set-passphrase` had taken both lines, newline included, as the passphrase (F-6). `gaia unlock` with the same two lines → `the credential store is unlocked`, exit 0; `gaia run --profile` → exit 0.
- Passphrase in the process list while setting and unlocking: 0; in the instance's log, its state, key and runtime directories, the user journal: 0. The test key in no file of the instance, its store included (encrypted). Instance stopped and removed. "Not in the unit": not observed (no unit).

#### G15: a credential added from a node's machine — PASS

- 22:31:40Z on host B: test subscription piped to `gaia creds add gate-claude-sub --kind subscription --provider anthropic --expires 2027-01-01` → exit 0. The event: `add gate-claude-sub <node B>`. Used by the next sessions on both nodes (G8, G17). Sweep of host B: the value in no file, journal or process. `creds add` with `--secret`, `$GAIA_SECRET` or an extra argument: exit 98 each, refused, the value not echoed.

#### G16: secret sweep — PASS

- Planted on throwaway profiles: an Anthropic and an OpenAI test key, a Claude test subscription (added from host B, later rotated), an opencode test login; a fake agent printing its environment ran under each on both nodes (G8), and the API-key ones made a model request through the proxy (provider 401 for the fake key).
- 22:58:54Z, `grep -rlF` for every planted value on each host over `~/.local/state/gaia` (store included), `~/.config` (key file included), `~/.cache`, `~/.claude*`, opencode's data, `/tmp`, the run's files: none of the credential values in any file on either host; journals 0 lines; unit files 0; process arguments and environments at that moment 0; session login and client directories left: 0. Scrollback and API responses: see G8.

#### G17: rotate and remove, test credentials only — PASS

- 22:49:04Z a fake agent saved its lent token to a file on each node, compared by sha256 only: both nodes the old value. 22:49:07Z `gaia creds rotate gate-claude-sub --expires 2027-02-01` (stdin) → exit 0. Next session on each node: the new value.
- 22:49:19Z `gaia creds remove gate-claude-sub` → exit 1, `is in the pool of profile gate-p-claude-sub; remove it from the pool first`. After `gaia profiles remove gate-p-claude-sub` it was removed (exit 0). `gaia run --profile gate-p-claude-sub` on each node → exit 92, `no profile named …`. Removing a real key under a running session: not run (Human's decision).

#### G18: session token misuse — PASS

- 22:32:46Z an API-key session on host B saved its session token. 22:33:07Z the token, copied to host A, sent to host A's forwarder: **403** `this session token belongs to a session on another node` (host journal `proxy refused a session token from another node`). The same token on host B while live: reached the provider (401 `invalid x-api-key` for the fake key). 22:33:44Z after the session ended, with another API-key session keeping B's forwarder up: **401** `session token missing, unknown or revoked` (`proxy refused a revoked session token`). Copies removed.

#### G19: listening sockets — PASS

- On both hosts, at G0 and at 22:58:17Z with no session live: Gaia's sockets are two UDP sockets of the embedded tailnet client (WireGuard) and its Unix socket; no Gaia TCP listener (the tailnet API is served inside the embedded client). During API-key sessions, and only then: one TCP listener on 127.0.0.1 (host A 44399, host B 38767), gone afterwards. The TCP listeners on `tailscale0` belong to the system's own tailnet daemon, not Gaia.

#### G20: wrong client for a profile — PASS

- 22:36:05Z on each node: `--profile claude-max -- opencode run …`, `--profile chatgpt -- …/fakeagent`, `--profile openai-api -- claude -p hi` → exit **92** each (`profile "claude-max" runs claude (surface claude-code), not "opencode"`). `gaia ls -o json` held 60 sessions before and after: no session was started, so nothing was injected. The refusal came from the host; the node's own check was not reached.

#### G21: where clients are found — PASS (F-3)

- `gaia nodes clients` answered for both nodes (G0, again 22:36Z). 22:36:26Z on host B: a throwaway program in `~/.local/bin` (0755), not on the service's PATH, run by name → found, `~/.local/bin/gaia-gate-probe-lb`, exit 0 (the session PATH ends with `~/.local/bin`). The same in `~/.opencode/bin` (0775) → exit 97, `not found in the session's PATH (searched …)`: the directory was left out, and neither the error, `gaia nodes clients` nor the journal says so. Both probes removed.

#### GP1 (P1): start-up cost — FAIL as worded (F-9)

- 22:36:49Z from host A, 10 runs each, agent exiting at once, test repository: with a profile, to host B median **1502 ms**, to host A **1360 ms**; without a profile 1518 ms and 1328 ms. On host B, `git fetch` of the same checkout alone: 969–1299 ms (median 978). Inferred: about 1 s of the start is the node's fetch from GitHub over ssh; the profile adds nothing measurable.

#### GP2 (P1): 10 MB of output — PASS for the stream; memory FAIL against a 20 MB margin (F-10)

- 22:38:18Z and 22:39:37Z `gaia run --node <node B> … --wait -- seq 1 1400000`: caller received 10,088,896 bytes, sha256 `e7af598a…`, equal to `seq` on the host; `diff` empty; `gaia logs` the same bytes and checksum; exit 0. (The laptop's `seq` formats differently; the expected value was taken on the host.)
- Memory (VmRSS): supervisor 33.9 MB during a run. Margin stated: 20 MB. Run at 22:58:28Z from idle host A 55.2 MB / node B 47.3 MB: right after, 59.7 / 69.4 MB; after the G16 sweep had read every session's scrollback through `gaia logs` (22:58:5x), 76.2 / 99.5 MB; at 23:01:32Z, 76.3 / 100.0 MB. Not back within 20 MB of idle in the 3 minutes observed.

#### GP3: proxy latency — PENDING (Human)

- 22:54:19Z on host B, 20 requests each, time to first byte: through the forwarder and the host's proxy with a test key's session token, median **105.7 ms**; direct to the provider with the test key, median **114.9 ms**; all 401 (fake key). This is not the check: the answers were not streamed, and the direct requests each made a new TLS connection. The streamed comparison needs a real key on the caller, which cannot be done without exposing it.
- PENDING (Human), on host B with a real key at hand: `curl -sN -o /dev/null -w '%{time_starttransfer}\n' https://api.anthropic.com/v1/messages -H "x-api-key: $KEY" -H 'anthropic-version: 2023-06-01' -H 'content-type: application/json' -d '{"model":"claude-haiku-5-5","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"ok"}]}'` 20 times, against the same through a `claude-api` session's forwarder and token.

#### GP4: memory after 100 MB proxied — not run

- The release binary's upstreams are fixed (`internal/core/credential.go:106-107`), with no setting for a test upstream, and the rule forbids a provider for load. No README figures were recorded.

#### GP5: recovery after an outage — PASS for the host; the node not observable (F-1)

- 22:55:50Z on host B, one request a second through the forwarder with a live API-key session's token. 22:56:00.1Z `systemctl --user kill -s KILL gaia` on host A; host started 22:56:05.6Z. One request hung 5 s (curl timeout), one got 503 `the host cannot be reached from this node`; from 22:56:07.4Z every request reached the provider again: 1.8 s after the host was back.
- The node case was not run: restarting the node ends its sessions (G3).

### Findings

| # | Check | Where | Expected | Actual | Proposed severity |
|---|---|---|---|---|---|
| F-1 | G3, G7, GP5 | `internal/service/render.go:31-44` (the unit has no `KillMode`) | a session survives `systemctl --user restart gaia` and an upgrade of the node, as Phase 1 requires | the unit's default `KillMode=control-group` signals every process in the service cgroup: the session's supervisor and agent are killed at each stop or restart; exit 143, output cut. The same on the host's own node | high |
| F-2 | G12 | `internal/proxy/usage.go:66-71`; inferred from the host log (`GET /proxy/openai/v1/responses`) | `gaia usage` shows the tokens of an opencode API-key session | every request of opencode 2.4.3 through `openai-api` recorded with 0 tokens as `unknown`; one row with an empty model. Inferred: opencode sends the Responses API over an upgraded connection, which the capture records without reading | medium |
| F-3 | G21 (feat-0001; known going in) | `internal/node/sessionpath.go:119-123` | a default directory left out is reported | `~/.opencode/bin` at 0775 left out with no log line; `gaia nodes clients` and the start error do not say it was skipped | low |
| F-4 | G1 | README "Running Metis agents on a node", "On each node" | the node prerequisites name a git identity, or a start says one is missing | host B had none; the coder's first commit failed and the session ended 0 with its work staged, making the next starts exit 93 | low |
| F-5 | G10, G16 | `cmd/gaia/service.go:126-131`, `internal/node/session.go:375-378` | a lent ChatGPT login lives in memory-backed storage on Linux | the units were installed from shells without `XDG_RUNTIME_DIR` (`tailscale ssh` sets none), so the unit unsets it and each login went to `<state>/sessions/<id>/login` on disk for the session's life; removed afterwards | low |
| F-6 | G14 | `cmd/gaia/cli/creds.go:219-226` | `--set-passphrase` on standard input takes one passphrase, or refuses one with a line break | all of standard input, inner newline included, became the passphrase without a word; a person piping it twice is then refused by `gaia unlock` with one line | low |
| F-7 | all | `internal/node/session.go:1334` | no warning for a normal session | every session logs `the host refused a session report; dropped` (`running -> running` conflict): 25 on host A, 59 on host B | low |
| F-8 | G12 | `internal/proxy/proxy.go:273` | no warning for a normal Claude Code session | each API-key session's unauthenticated `HEAD /api/hello` logs `proxy request refused` at WARN | low |
| F-9 | GP1 | — | under 1 s added to a start | median 1.36–1.50 s; about 1 s is the node's `git fetch` from GitHub | for the Human |
| F-10 | GP2 | — | memory back near idle after 10 MB | node 47 → 100 MB, host 55 → 76 MB, unchanged 3 min later; inferred to follow reading large scrollbacks through `gaia logs` | for the Human |

The known proxy "unexpected EOF" (b) was not observed.

### Status

| Check | Verdict |
|---|---|
| G0 versions and inventory | PASS |
| G1 integrated run | PASS (second attempt; F-4) |
| G2 detached session | PASS |
| G3 node restarted and upgraded | FAIL (F-1) |
| G4 host killed | PASS |
| G5 attach from two machines | PASS |
| G6 dirty checkout, caller ahead | PASS |
| G7 every process killed | PASS (agent died too, F-1) |
| G8 planted secrets in output | PASS |
| G9 JSON and contract | PASS for the fixtures; contract not marked v1 (G3) |
| G10 one ChatGPT login, two sessions | PASS |
| G11 lent credential over local login | PASS |
| G12 API-key sessions and usage | FAIL in part (F-2: no OpenAI tokens) |
| G13 host restarted, nobody present | PASS |
| G14 passphrase | PASS (F-6) |
| G15 credential added from a node | PASS |
| G16 secret sweep | PASS |
| G17 rotate and remove | PASS |
| G18 session token misuse | PASS |
| G19 listening sockets | PASS |
| G20 wrong client | PASS |
| G21 where clients are found | PASS (F-3) |
| GP1 start-up cost | FAIL as worded (F-9) |
| GP2 10 MB output | PASS stream; memory FAIL at 20 MB (F-10) |
| GP3 proxy latency | PENDING (Human) |
| GP4 memory after 100 MB | not run (no test upstream in the release binary) |
| GP5 recovery after outage | PASS for the host; node not observable (F-1) |

Left after the run: the private repository `techspeque/gaia-gate-sandbox-91b780` (branches `main`, `dev`, `gate-g7`). On host B, Gaia's node checkout of it (Gaia's workspace) keeps a repository-local git identity and `gate-g7` 133 commits ahead of origin from G7; on host A the same checkout sits clean. The session records of the run stay in both state directories and the registry. Removed: test credentials and profiles, the fake agents, the throwaway host instance, the planted login, the probes, the run's scripts and copies. The real store ends with the same four credentials and four profiles as at G0, with no rotation during the run. Both hosts end on 0.0.4-rc.2, online. Not flipped: the verdict is the Human's.

### Decisions after run 1 (the Human, 2026-11-30)

- **F-1 to F-8 are fixed now**, as one fix slice ahead of this gate, then
  a new candidate.
- **Removed from this gate, checks and wording**, decided by the Human on
  2026-11-30: the one-second start-up bound (GP1, F-9); the memory bound
  after 10 MB of output (the memory half of GP2, F-10; the stream half
  stays and passed); proxy latency (GP3); memory after 100 MB proxied
  (GP4); the launcher contract being marked v1 as a gate check (the
  second half of G9); and the proxy "unexpected EOF" as a named risk of
  this gate. The plan's Phase Gate section is changed to match. The
  run 1 report above stays as the record of what was measured.

## Run 2 plan (focused)

On the candidate that carries the fix slice, installed on both gate
hosts, with the service units written again by `gaia service install`
(F-1 changes the unit). Same rules as run 1. Only what a fix touched:

| # | Check | Fix | Passes when |
|---|---|---|---|
| R1 | Versions; the real store unchanged | — | both nodes online on the new candidate; the same four credentials and four profiles by name |
| R2 | G3 again: node restarted, and upgraded, mid-session | F-1 | a session printing a numbered line each second runs through `systemctl --user restart gaia` and through an install of the previous candidate followed by the new one; no line lost or repeated; the caller gets the session's real exit code |
| R3 | G7 again: every Gaia process killed | F-1 | as G7; and what happens to the agent itself is recorded |
| R4 | GP5, the node case | F-1 | after the node returns, an API-key session's requests succeed again within 30 s |
| R5 | G12, usage | F-2 | `gaia usage` shows the tokens of an opencode session on `openai-api`, and still those of a Claude Code session on `claude-api` |
| R6 | G21 again | F-3 | a default directory left out for its mode is reported where a person looks: the log, `gaia nodes clients`, and the not-found error |
| R7 | Git identity | F-4 | on a node with no git identity for a checkout, what the fix promises happens (a clear refusal or message; the README names the prerequisite) |
| R8 | The lent login's place | F-5 | with units installed from a shell without `XDG_RUNTIME_DIR`, a lent ChatGPT login is not on disk during a session, or the fix's stated alternative holds |
| R9 | Passphrase from standard input | F-6 | on a throwaway host instance, a passphrase with an inner line break is refused or handled as the fix states |
| R10 | Log noise | F-7, F-8 | a normal session and a normal Claude Code API-key session log neither warning |
| R11 | A short smoke of the rest | — | each of the four profiles completes a one-line prompt on each node; G1's integrated run is not repeated unless R2 to R10 show a reason |

The report goes below as "Run 2". Not flipped: the verdict is the Human's.

### Run 2 — 2026-12-01, v0.0.4-rc.3

Coder's evidence; the verdict is the Human's. Release candidate
v0.0.4-rc.3 (commit 8feb4ad) on both gate hosts, installed from the
candidate's signed files, both units rewritten by `gaia service install`
(`KillMode=process`). Run by the agent from the laptop over ssh,
00:40–00:53Z. Same conventions as run 1: every `gaia` command ran on a
gate host, host A the caller unless a step says otherwise, stdin from
`/dev/null` unless a secret was piped; the "test repository" is the
maintainer's existing private repository on `main` (read only); R3 used
the throwaway repository `techspeque/gaia-gate-sandbox-91b780`. Fake agent:
`testdata/fakeagent` built for linux/amd64 from this branch, also under the
base name `claude`. Test secrets (one Anthropic test key, a throwaway key
and a passphrase) were generated for the run with `openssl rand`. Evidence
is kept outside the repository. No sudo, no reboot, nothing of Ship
touched.

"Observed" is what a command printed or a file held. "Inferred" is marked.

#### R1: versions; the real store unchanged — PASS

- 00:40:29Z `gaia --version` on both hosts: `gaia 0.0.4-rc.3 (commit 8feb4ad) linux/amd64`; units hold `KillMode=process` (line 11), `systemctl --user show gaia`: `KillMode=process`, `NRestarts=0`. Clients: Claude Code 2.1.332, opencode v2.4.3. Both hosts have a global git identity.
- `gaia nodes` (exit 0): node A and node B online, 0.0.4-rc.3. `gaia creds list`: `anthropic-key`, `chatgpt-sub`, `claude-sub`, `openai-key`. `gaia profiles list`: `chatgpt`, `claude-api`, `claude-max`, `openai-api`.
- 00:52:48Z, after the run and its clean-up: the same four credentials and four profiles by name. No real credential was rotated or removed by the run. `chatgpt-sub` shows one `rotate` event at 00:50:06Z by node B: that is the R8 `chatgpt` session's login being returned to the host when it ended (inferred: opencode refreshed it), not a rotation by the run.

#### R2: G3 again, node restarted and upgraded mid-session — PASS

- 00:40:51Z caller on host A: `gaia run --node <node B> --repo <test repository> --branch main --wait -- fakeagent stream:150:1s exit:5`.
- 00:41:06Z on host B `systemctl --user restart gaia` (caller at `line 14`): new daemon, rc.3; the caller's output went on.
- 00:41:28Z `sh install.sh --version v0.0.4-rc.2` (signatures and checksum verified, exit 0), 00:41:31Z restart (caller at `line 40`): node back as `0.0.4-rc.2`, online; the output went on.
- 00:41:53Z `cd ~/gaia-rc3 && sh install.sh --from . --version v0.0.4-rc.3` (exit 0), 00:41:55Z restart (caller at `line 63`): node back as `0.0.4-rc.3`, online.
- The caller exited **5** at 00:43:22Z. Its output was `line 1` … `line 150`, each once (`diff` against `seq` empty); `gaia logs` the same bytes; `gaia ls -o json`: `exited`, `exit_code 5`, `sync done`. The rc.2 daemon reattached to a supervisor an rc.3 daemon had started, and the rc.3 daemon to it.
- Each of the three stops took about 5 s and logged `connections still open after the shutdown grace period; closing them` (WARN) on the node, and on the host `streaming a session's scrollback ended early` `unexpected EOF` (WARN); the caller's stream resumed with nothing lost or repeated. F-14.

#### R3: G7 again, every Gaia process killed — PASS (the agent died with its supervisor)

- 00:44:26Z caller on host A: session on node B, branch `gate-r3` (made from `main` for the run), a shell loop committing one file every 0.2 s and printing `committed N`. Processes on host B: node daemon, `gaia supervise` (its own session), the agent `sh` (its own process group, in the supervisor's session).
- 00:44:35.97Z `pkill -KILL -u $USER -x gaia` on both hosts (host A: host daemon and the caller; host B: node daemon and supervisor). systemd restarted both daemons (`NRestarts=1`).
- The agent: 3 s later no `sh` of the session was left on host B. Its last commit is `gate r3 45`; the caller's last line, and the scrollback's, is `committed 44`. Inferred: the agent died at its next write, its output's reader (the supervisor) being gone (SIGPIPE); with `KillMode=process` it was not signalled by systemd.
- Node checkout: `## gate-r3...origin/gate-r3 [ahead 45]`, nothing uncommitted, no `*.lock` under `.git`, `git fsck` exit 0. A person can push it by hand. The caller exited 137. `gaia ls -o json`: `state lost`, `exit_code null`, `sync pending`; the supervisor's `state.json` `exit_code null`. The branch was not pushed by the next daemon (remote `gate-r3` still at `main`).

#### R4: GP5, the node case — PASS

- 00:45:32Z a test API key (`gate-anth-key`, profile `gate-p-anth-key`) session on node B, `--detach`, fake `claude` saving its session token and base URL and sleeping 150 s. On host B a loop sent one request a second to the forwarder with that token (`POST …/v1/messages`); a provider answer (401 for the test key) counts as success.
- 00:45:48.16Z `systemctl --user restart gaia` on host B: the daemon was back at 00:45:48.04Z (forwarder on the same port, `127.0.0.1:38767`), registered 00:45:53.56Z. One request got no answer (00:45:48.5Z, curl timeout 3 s; node log `forwarding an API-key request to the host failed`); from 00:45:52.78Z every request reached the provider: **4.7 s** after the stop.
- 00:46:13.18Z `systemctl --user kill --kill-whom=main -s KILL gaia` on host B; started 00:46:18.20Z; requests 00:46:13–17Z no answer, 00:46:18.56Z 503 `gaia: the host cannot be reached from this node`; from 00:46:19.58Z every request reached the provider: **1.4 s** after the node was back, 6.4 s after the kill.
- The session ran through both and ended `exited`, `exit_code 0`, `sync done` at 00:48:03Z.

#### R5: G12, usage — FAIL in part (F-11, which is F-2, known going in)

- 00:47:11Z `--profile claude-api` on node B, `claude -p 'Reply with exactly: ok' --model haiku`: `ok`, exit 0. `gaia usage --since 24h`, `anthropic-key` `claude-haiku-5-5`: 6 → 7 requests, tokens in 109,636 → 127,998 (+18,362), out 24 → 28 (+4), unknown 0. Claude Code's tokens are shown.
- 00:48:06Z `--profile openai-api` on node A, `opencode run -m openai/gpt-5.4-mini 'Reply with exactly: ok'`: `> build · gpt-5.4-mini`, `ok`, exit 0. `openai-key`: model `""` 6 → 7 requests, `gpt-6-luna` 5 → 6, every one `unknown`, 0 tokens. The same on node B at 00:48:41Z (`ok`, exit 0): `""` 8, `gpt-6-luna` 7. Each opencode session adds one row of each, neither with tokens.
- What the opencode session on node B sent through the proxy, from the host's request log (00:48:41–47Z, nothing else under `/proxy/`): one request, `GET /proxy/openai/v1/responses`, logged status 200, 3,238 ms. No POST. The node's forwarder logged only `forwarder listening` / `closed`. Inferred, not confirmed: a GET on `/v1/responses` held for 3 s is a WebSocket upgrade (the host's request log records 200 for a hijacked connection, so an upgrade is not visible as 101 there); the second usage row (`gpt-6-luna`) has no request line of its own in the host log. The session on host A's own node left no `/proxy/` line in the host's request log at all, though its usage rows were recorded.
- Also observed: the `claude-api` session's start took 53 s (host log `POST /api/v1/sessions` 53,523 ms). The node waited for the test repository's checkout, held by R4's still running session on the same repository, and started it at 00:48:05Z when that one ended; the caller printed nothing about the wait. F-12.

#### R6: G21 again — PASS

- `gaia nodes clients` (text, 00:40:29Z) prints for each node a row `left out of the PATH: <home>/.opencode/bin has mode 0775, writable by group or others (chmod go-w)`, found by `default`; `-o json` has `skipped: [{dir, reason}]` for each node.
- Log: each node daemon start on rc.3 logs one WARN `default session-path directories left out of the session's PATH` with the reason (host B: 6 starts, 6 lines; none at the rc.2 start).
- 00:49:18Z a throwaway program placed only in `~/.opencode/bin` (0775) on host B, run by name: exit **97**, `cannot run "gaia-gate-probe-oc": not found in the session's PATH (searched …, <home>/.local/bin); left out of the session's PATH: <home>/.opencode/bin has mode 0775, writable by group or others (chmod go-w)`. Probe removed.

#### R7: git identity — PASS

- Reproduced without touching the user's configuration: in node A's own checkout of the throwaway repository, repository-local `user.useConfigOnly=true`, `user.name=""`, `user.email=""`; `git var GIT_AUTHOR_IDENT` there: `fatal: empty ident name (for <>) not allowed`, exit 128.
- 00:49:34Z `gaia run --node <node A> --repo <throwaway> --branch main --wait -- touch <file>`: exit **93**, `sync before session failed: no_identity (branch main): git has no identity to commit with on this node: set user.name and user.email (git config --global user.name ...; git config --global user.email ...) as the node's user, then start again`. The checkout unchanged (branch, HEAD, status empty), the agent did not run (file absent), session `failed`.
- The three local keys removed afterwards; `git var` works again there. README "On each node" names `user.name`/`user.email` and the 93 refusal (README.md:319-322).

#### R8: the lent login's place — PASS

- Host B's unit: `UnsetEnvironment=XDG_RUNTIME_DIR`; the daemon's environment has no `XDG_RUNTIME_DIR`. `/run/user/<uid>`: 0700, owned by the user, tmpfs.
- 00:50:02Z a `chatgpt` session on node B (`opencode run -m openai/gpt-5.6-luna …`: `ok`, exit 0), watched every 0.2 s by path and mode only: the session's login directories were `/run/user/<uid>/gaia/<node B>/sessions/<id>/{cache,config,data,state}` (0700; opencode's own `opencode` subdirectories in them 0775), from 00:50:02.20Z to 00:50:06.77Z, then removed. Under the state directory's session directory, no `login` entry at any time (it holds `session.json`, `supervisor.log`, `sv/`). The login files' contents were not read.

#### R9: passphrase from standard input — PASS

- Throwaway host on host A (`gaia host --state <throwaway>/state --node --name gaia-gate-throw --key-file <throwaway>/keydir/store.key`, private `XDG_RUNTIME_DIR`), a throwaway key and profile. Attempts 1 and 2 (00:50:46Z, 00:51:03Z) had script errors in the `gaia run` lines (no `--node`, then no `--repo`); the passphrase results were the same as attempt 3, 00:51:15Z:
- `--set-passphrase` with the passphrase twice on two lines: exit 1, `standard input holds more than one line; a passphrase is one line, and nothing was changed`; key file still there; `gaia run --profile` exit 0. With an inner line break and no final newline: the same refusal.
- With one line: exit 0, sealed, key file removed. After a restart: `gaia run --profile` exit **92** `the credential store is locked; run gaia unlock on the host`; `gaia unlock` with two lines: exit 1, the same refusal, still locked (92); with a wrong passphrase: exit 1; with the one line: unlocked, run exit 0. After another restart, the passphrase with no final newline: unlocked, run exit 0.
- Passphrase in process arguments while sealing: 0; in the instance's log, any file under the instance, the user journal: 0. The throwaway key in no file of the instance (store encrypted). Instance stopped and removed.

#### R10: log noise — PASS for F-7 and F-8

- Journals since rc.3 started (00:34Z) to 00:53Z, the 13 sessions of this run over both nodes: `the host refused a session report; dropped`: **0** on either host. `proxy request refused` for Claude Code's `HEAD /proxy/anthropic/api/hello`: INFO, 2 (node B's and node A's `claude-api` sessions), WARN 0. The four R11 sessions logged no WARN on either host.
- Other WARN lines seen, not of F-7/F-8: `node refused a session` (R6's 97 and R7's 93, expected); `forwarding an API-key request to the host failed` (R4's outages, expected); `default session-path directories left out` (R6, by design); `streaming a session's scrollback ended early` and `connections still open after the shutdown grace period` (F-14); `reporting a session to the host failed; will retry` and one `registration with the host failed; retrying` at node starts (F-13).

#### R11: a short smoke of the rest — PASS

- Each profile completed `Reply with exactly: ok` on each node, exit 0 each, nobody signed in: `claude-max` node A 00:52:15Z, node B 00:52:19Z; `claude-api` node A 00:52:23Z, node B 00:47:11Z (R5); `chatgpt` node A 00:52:26Z, node B 00:50:02Z (R8); `openai-api` node A 00:48:06Z, node B 00:48:41Z (R5). Claude with `--model haiku`; opencode `-m openai/gpt-5.6-luna` (`chatgpt`) and `-m openai/gpt-5.4-mini` (`openai-api`).
- G1's integrated run was not repeated: R2 to R10 showed no reason to.

### Findings (run 2)

| # | Check | Where | Expected | Actual | Proposed severity |
|---|---|---|---|---|---|
| F-11 | R5 (F-2, not fixed by fix-0009; known going in) | `internal/proxy/usage.go:66-71`; `internal/host/host.go:662` | `gaia usage` shows the tokens of an opencode session on `openai-api` | each opencode 2.4.3 session adds a row with model `""` and one with `gpt-6-luna`, both `unknown`, 0 tokens. The host log shows the session's only proxy request as `GET /proxy/openai/v1/responses`, status 200, 3,238 ms; inferred an upgrade (the request log cannot show 101). A session on host A's own node leaves no `/proxy/` line in the host log | medium |
| F-12 | R5 | `internal/node/session.go:600`, `internal/repo/workspace.go:55` | a start that waits says so, as a credential wait does (G10) | a start on a node whose checkout of the repository is held by another session waited 53 s with nothing printed to the caller | low |
| F-13 | R10, R3 | `internal/node/session.go:1331` | a lost session's report is delivered once; no WARN at a normal start | node B re-sends a report of run 1's lost G7 session at every daemon start (record `seq` 6 → 12 over the seven starts of this run); each start's first try logs WARN `reporting a session to the host failed; will retry … this node has not joined the tailnet yet`. Both lost sessions (run 1's G7, R3) stay `sync pending` and their branches are not pushed; cause not looked for | low |
| F-14 | R2 | node shutdown; host scrollback stream | a restart under a `--wait` caller is quick and quiet | each stop waits about 5 s (`connections still open after the shutdown grace period; closing them`, WARN) and the host logs `streaming a session's scrollback ended early: unexpected EOF` (WARN); the caller's stream resumed with nothing lost | low |

### Status (run 2)

| Check | Verdict |
|---|---|
| R1 versions, real store unchanged | PASS |
| R2 node restarted and upgraded mid-session (F-1) | PASS |
| R3 every process killed (F-1) | PASS (agent died with its supervisor; recorded) |
| R4 GP5 node case (F-1) | PASS (4.7 s after a restart, 1.4 s after a kill) |
| R5 usage (F-2) | FAIL in part (F-11: no OpenAI tokens; Claude's shown) |
| R6 skipped directories reported (F-3) | PASS |
| R7 git identity (F-4) | PASS |
| R8 lent login's place (F-5) | PASS |
| R9 passphrase from standard input (F-6) | PASS |
| R10 log noise (F-7, F-8) | PASS (other warnings: F-13, F-14) |
| R11 smoke of the four profiles on both nodes | PASS |

Left after the run: on the throwaway repository the branch `gate-r3` (at `main`; nothing pushed); on host B, Gaia's node checkout of it on `gate-r3` 45 commits ahead of origin (R3), beside run 1's `gate-g7`; on host A that checkout is back on its branch with no repository-local `user.*` keys. Session records of the run stay in both state directories and the registry; usage rows of the test key stay, under `gate-anth-key` (removed). Removed: the test credential and profile, the fake agents and scripts (`~/gaia-gate2` on both hosts), the probe, the throwaway host instance. Both hosts end on 0.0.4-rc.3, units with `KillMode=process`, both nodes online; the real store has the same four credentials and four profiles. Not flipped: the verdict is the Human's.

### Verdict (the Human, 2026-12-01)

**PASS.** Decided by the Human on 2026-12-01, after run 2 on v0.0.4-rc.3.

- Run 1 (v0.0.4-rc.2) found F-1 to F-8. `fix-0009` fixed all but F-2;
  run 2 showed each fix on both gate hosts (R1 to R11: ten pass, R5 fails
  in part on F-2).
- **Carried out of the gate, on the Human's decision:** F-2 (OpenAI
  API-key usage through opencode is recorded with unknown tokens) and
  F-12 to F-14 go into one fix slice after the gate, in Phase 2.
- Not observed, on the Human's decisions recorded above: a reboot of the
  host machine, an eight-hour session, the ChatGPT login refreshed during
  a long run, a pool of two subscriptions, a real API key removed under a
  running session, the laptop as the caller. Removed from the gate: the
  four performance bounds and the contract-v1 check.
- The release is cut from the next candidate, which differs from
  v0.0.4-rc.3 by one test file (`fix-0011`, the service test's path on
  macOS, run by hand on macOS arm64: passes) and these documents.
- The Human marked this slice coded and reviewed by hand; there was no
  separate reviewer session.

F-2, evidence added after run 2 (the operating session, opencode 2.3.2,
a fake key, a throwaway home and a local recorder answering 401): beside
its `POST <base>/responses` requests (`stream: true`), opencode sends
`GET <base>/responses` with `Upgrade: websocket`,
`Sec-WebSocket-Extensions: permessage-deflate; client_max_window_bits`
and `openai-beta: responses_websockets=2026-02-06`. So the request is a
WebSocket upgrade, as run 1 inferred. Not shown, since the recorder is
not a provider: that the usage of a real exchange travels in that
connection's frames.
