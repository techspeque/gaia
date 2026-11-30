# phase-2-ws-2.6 — Subscription injection through a private directory (opencode)

- **Type:** feat | **Risk:** high | **Priority:** p2
- **Coder:** claude-code/opus-5-5 | **Date:** 2026-11-28
- **Plan:** .metis/plans/phase-2-plan.md §2.6

## Goal

`gaia run --profile P -- opencode …` on a node where opencode was never
signed in starts the agent against a per-session private directory, mode
0700, into which the node imported the lent login (`opencode auth import`,
secret on standard input) before the session; after the session the node
exports the login from that directory, returns it to the host over the
tailnet, and deletes the directory once the host has acknowledged; the
host stores a changed login and only then ends the loan (ADR-0003 rules 2
and 8).

## Architectural context

- ADR-0003 rules 1, 2 and 8 (a subscription goes only to its client;
  opencode takes it from a private directory; the client refreshes, the
  host keeps the result), ADR-0008 (a session survives its daemon), plan
  Context ("Assumed, to be confirmed by 2.6": which variables move
  opencode's stored login and configuration to a private directory, and
  whether `opencode run` needs `--standalone`; that an imported ChatGPT
  login works and is refreshed in place), OVERVIEW §3.3 (no secret on a
  node's disk except a subscription login in its session's private
  directory for the session's lifetime).
- Consumes from 2.1: `core.SecretPayload`, `core.SecretRegistrar`,
  `core.Surfaces` (opencode: `Refreshes` true), `marshalWithSecret`.
- Consumes from 2.2/2.3: `creds.Builtin.Get`/`Rotate` (registers values),
  `Server.openForWrite`, `credMu`, credential events.
- Consumes from 2.4: `lend`, `releaseLoan`, `loanEnded`, `store.EndLoan`,
  `store.SessionLoan` (a refreshing credential is free only when no live
  loan holds it).
- Consumes from 2.5: `core.Injection`, `LookupInjection`,
  `SessionRemovedEnvVars`, `NodeStartRequest.Profile` (`NodeProfile`,
  `MarshalWire`), `profileEnv`, `StartSpec.ClientDir`,
  `Manager.ClientDir`/`removeClientDir`, `OpenManager`'s clean-up of ended
  sessions, `SessionClient.call`, the fake agent's `environ`/`login`.

Design decisions:

- **Confirmation first.** Before any code, the opencode assumptions are
  checked against the installed `opencode` with a throwaway `HOME`, a
  planted fake local login (an API-key entry, no real account) and a
  fresh private directory named by the candidate variables
  (`XDG_DATA_HOME`, `XDG_CONFIG_HOME`/`OPENCODE_CONFIG_DIR`, as the CLI
  shows): that `auth import` from standard input writes the login only
  into the private directory; that `auth export` from it prints it back;
  that `opencode run` with that environment uses the imported login and
  not the planted one, and whether it needs `--standalone` to avoid the
  node's background service; and the file modes the client writes. What
  was observed goes in `docs/agents.md`. If an assumption fails the slice
  is parked for the Human and nothing is built on it. The check is kept
  as `internal/node/opencode_confirm_test.go`, skipped when `opencode` is
  not on `PATH`. A refreshed ChatGPT login cannot be observed with a fake
  login; `docs/agents.md` says so.
- **Injection as data.** `core.Injection` gains the directory form:
  `StoreDirVars` (the variables pointed at the private directory, as
  confirmed), `ImportArgv`/`ExportArgv` (`auth import`, `auth export`
  after the client) and `RunArgs` (`--standalone` if confirmed needed,
  added to `run` only). One row: `opencode`/`subscription`, no
  `SecretVar`. These variables join `SessionRemovedEnvVars`.
- **Opaque login.** The host stores exactly what `auth export` printed.
  `core.SecretStrings(raw)` walks the value as JSON only to collect every
  string for redaction (falling back to the whole value when it is not
  JSON); nothing reads a field for meaning. Host and node register every
  such string as the value is decoded.
- **Private directory.** `Manager.LoginDir(id)`: on Linux under
  `$XDG_RUNTIME_DIR/gaia/<node>/sessions/<id>` when that is set and a
  directory, else `<session dir>/login`; created 0700 before import. The
  record notes the directory and a step (`imported`, `exported`,
  `returned`) so a new daemon can continue.
- **Import.** Before the supervisor starts, the node runs the client's
  import with the secret on standard input and the private directory in
  the environment, the profile environment otherwise (`profileEnv`); a
  failed import fails the start with `profile_rejected` and removes the
  directory. The value is never in argv or a file Gaia writes.
- **Return.** When the session reaches a terminal state (also when found
  ended by `OpenManager`), the node runs the client's export in the
  directory and posts the output to the host (`POST
  /api/v1/sessions/{id}/login`, tailnet only, `SecretPayload` via
  `MarshalWire`); on an acknowledgement it removes the directory and
  marks the record `returned`; a failure is retried with back-off and the
  directory is kept. A failed export returns nothing and the host keeps
  the old login (logged, no secret).
- **Host acceptance.** The route accepts a login only from the
  session's own node (tailnet identity) and only when the session holds a
  live loan of a refreshing subscription; else `permission_denied` and
  nothing changes. It rotates the credential when the value differs
  (previous kept per the store's rotate), records a `rotate` event naming
  the node, then ends the loan. For a refreshing loan the host's
  terminal-state release waits for this return, not the state report; a
  `lost` session's loan is still ended by `gaia stop` (2.4).
- **Node start.** `OpenManager` deletes the private directory of every
  ended session whose record is `returned`, and resumes export/return for
  ended ones that are not.
- **Local-only mode** uses the same path in process, through the same
  handler.
- **Fake agent:** under the name `opencode`, `auth import` (stdin → a
  file in `$XDG_DATA_HOME/opencode/auth.json`, 0600), `auth export`
  (prints it), `run TEXT` (prints `login=dir:…` or `login=none`, the
  stored value's hash, and on `GAIA_FAKE_REWRITE=1` in the template
  rewrites the stored login). The paths follow the confirmed variables.

## Declared file scope

- **owned_paths:**
  - internal/core/injection.go
  - internal/core/injection_test.go
  - internal/core/nodeapi.go
  - internal/core/nodeapi_test.go
  - internal/core/api.go
  - internal/core/secretstrings.go
  - internal/core/secretstrings_test.go
  - internal/host/session.go
  - internal/host/profiles.go
  - internal/host/host.go
  - internal/host/loginreturn.go
  - internal/host/loginreturn_test.go
  - internal/host/inject_test.go
  - internal/node/sessionapi.go
  - internal/node/sessionapi_test.go
  - internal/node/session.go
  - internal/node/session_test.go
  - internal/node/remote.go
  - internal/node/inject.go
  - internal/node/inject_test.go
  - internal/node/logindir.go
  - internal/node/logindir_test.go
  - internal/node/opencode_confirm_test.go
  - cmd/gaia/node.go
  - cmd/gaia/daemon.go
  - cmd/gaia/sessions.go
  - cmd/gaia/opencode_test.go
  - testdata/fakeagent/main.go
  - docs/agents.md
- **read_only_paths:** internal/creds/, internal/store/, internal/supervise/, internal/logging/, OVERVIEW.md, .metis/adr/, .metis/plans/phase-2-plan.md, Makefile

## Definition of Done

- The confirmation against the installed `opencode` is recorded in
  `docs/agents.md`; every assumption it covers held (else the slice is
  parked and nothing below is built).
- A fake `opencode` started with a subscription profile finds the
  imported login; the planted value is in no process argument list, log
  line, scrollback or API response.
- On a node with a planted local opencode login, the session uses the
  lent login and never the local one.
- The private directory is mode 0700 and its files 0600 while the
  session runs, and it is gone after the session ends and the host has
  acknowledged the return.
- A login the fake client rewrote during the session is what the host
  hands to the next session, and the next session is not lent it before
  the return has arrived.
- A return from another node, or for a credential the session was not
  lent, is refused and changes nothing.
- Killing the node daemon after import, during the run, and before and
  after export, then starting it again, ends with the directory removed
  and the host holding the latest login.
- With `opencode` installed the confirmation test passes in a throwaway
  directory; without it the test is skipped with that reason.
- A session without `--profile`, and a Claude Code profile session, are
  unchanged; `metis verify --post` green.

## Test plan

- `internal/core/injection_test.go`: the opencode row; its directory
  variables are removed from a profile session's environment.
- `internal/core/secretstrings_test.go`: every string of a nested JSON
  value collected; non-JSON yields the whole value.
- `internal/core/nodeapi_test.go`: the login-return request prints and
  JSON-encodes `[REDACTED]`; `MarshalWire` round-trips.
- `internal/node/logindir_test.go`: runtime directory chosen on Linux
  when present, the session directory otherwise; 0700.
- `internal/node/inject_test.go`: import runs with the secret on stdin,
  never in argv; a failed import refuses the start and leaves no
  directory.
- `internal/node/session_test.go`: export and return at the end; the
  directory kept until acknowledged, removed after; a new manager resumes
  the return and removes returned directories; daemon killed at each step.
- `internal/host/loginreturn_test.go`: accepted from the session's node
  for its loan, rotates when changed, keeps when equal, then ends the
  loan; refused for another node or credential, nothing changed; the
  next session is not lent the login before the return.
- `cmd/gaia/opencode_test.go` (child `gaia host --node`, fake agent
  copied as `opencode`): end to end with a planted local login; the
  rewritten login reaches the next session; the secret sweep over state
  directory, logs, scrollback, API responses and `ps` argument lists.
- `internal/node/opencode_confirm_test.go`: the real-CLI check, skipped
  without `opencode`.

## Out-of-scope touches

- `cmd/gaia/sessions.go`: `openSessions` takes the node's name and passes
  it, with the redactor it already takes, into `node.ManagerConfig`
  (`Name`, `Registrar`). Needed for `Manager.LoginDir`'s
  `$XDG_RUNTIME_DIR/gaia/<node>/…` and for registering an exported
  login's strings; its two callers (`daemon.go`, `node.go`) are owned.

## Report

Confirmation: recorded in `docs/agents.md` by hand, outside the coder session, at the Human's request (commit 7716cae);
every assumption the slice builds on held. It showed `--standalone` is
needed on every command, so `ImportArgv`/`ExportArgv` carry it too, and
that all four XDG base directories must be private.

Decisions within the brief, for the Reviewer:

- **The loan is held by ordering, not by the host deferring its release.**
  `store.SetSessionExit` (read-only) ends a loan in the same write as the
  session's end, and the 2.4 tests in `internal/host/profiles_test.go`
  (not owned) end refreshing loans by a terminal report. So the node holds
  a session's terminal report (`flush`), and `Manager.Stop` its answer,
  until the host has acknowledged the login return; the host's return
  handler rotates, then ends the loan (`EndLoan`). Net effect as the brief
  asks: the terminal-state release follows the return.
- **"A credential the session was not lent"**: the return names no
  credential; the host takes it from the session's own loan and refuses
  unless that live loan is a subscription whose client refreshes it and
  the session runs that client (`permission_denied`, nothing changed). A
  final refusal is dropped by the node (logged), the directory removed.
- **No API version bump.** A v2 node refuses a `store_dir` profile
  (`profile_rejected`: a secret without its variable), failing closed;
  bumping to v3 would stop v1 nodes registering.
- **`core.SecretStrings`** takes the whole value and every string value
  of at least 8 bytes, not object keys or short words (`oauth`, `openai`),
  which would otherwise be cut out of every log line and scrollback.
- **Export environment**: the node's own environment without
  `SessionRemovedEnvVars`, plus the XDG variables; the profile env is not
  kept on disk for a later daemon.
- **`RunArgs`** went after a `run` subcommand only, as the brief first
  said; an interactive `opencode` (no `run`) was not given `--standalone`.
  Decided by the Human on 2026-11-29, answering the review's question:
  every opencode start under a subscription profile gets `--standalone`,
  the interactive one (no subcommand) included, as well as `run`,
  `auth import` and `auth export`. This replaces "added to `run` only"
  above. Add a test for the interactive argv. The interactive start was
  not tried against the real opencode in the confirmation
  (`docs/agents.md` tried `auth list`, `auth import`, `auth export` and
  `run`); say so in `docs/agents.md`.
- **XDG base-directory variables** join `SessionRemovedEnvVars`, so a
  Claude Code profile session no longer inherits them either.
- A `lost` session's directory stays until the session is found ended
  (it may still run); its loan is still ended by `gaia stop` (2.4).

Files: `internal/core/{injection,nodeapi,secretstrings}.go` and tests;
`internal/host/{loginreturn,profiles,session}.go`, `loginreturn_test.go`;
`internal/node/{inject,logindir,session,sessionapi,remote}.go`,
`{inject,logindir,session,opencode_confirm}_test.go`;
`cmd/gaia/{daemon,node}.go`, `opencode_test.go`; `cmd/gaia/sessions.go`
(out of scope, above); `testdata/fakeagent/main.go`; `docs/agents.md`.
`internal/core/api.go`, `internal/host/{host.go,inject_test.go}` and
`internal/node/sessionapi_test.go` needed no change.

`internal/node/opencode_confirm_test.go` was not run directly by this
session (not permitted to run `opencode`); it ran under `metis verify
--post`, as the existing Claude Code check does, with opencode 2.3.2:
the private run sent only the lent key (4 requests), the control only
the planted one, nothing was written under HOME, and the database files
were 0600. It also found the lent key as plain text in `opencode.db`,
unlike the hand check's record; the test does not assert on that, and
`docs/agents.md` records it.
