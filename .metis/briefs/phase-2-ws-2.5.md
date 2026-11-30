# phase-2-ws-2.5 — Subscription injection through the environment (Claude Code)

- **Type:** feat | **Risk:** high | **Priority:** p2
- **Coder:** claude-code/opus-5-5 | **Date:** 2026-11-28
- **Plan:** .metis/plans/phase-2-plan.md §2.5

## Goal

`gaia run --profile P -- claude …` on a node where `claude` was never
signed in starts the agent with the lent `claude setup-token` token in
`CLAUDE_CODE_OAUTH_TOKEN`, in an environment cleared of every provider
credential variable and with a private, empty `CLAUDE_CONFIG_DIR` for the
session, so no login already on the node is seen; the token reaches the
node only inside the start request, only for argv[0] `claude`, and is in
no file, log, scrollback, argument list or API response.

## Architectural context

- ADR-0003 rules 1 and 2 (a subscription goes only to its client; Claude
  Code takes it from the environment), ADR-0008 (a session survives its
  daemon), plan Context ("Assumed, to be confirmed by 2.5"; "a profile
  session is isolated from the node's own logins"), OVERVIEW §3.3
  invariants (no secret on a node's disk; subscription only to its
  argv[0]; never 0.0.0.0), `docs/contracts/launcher-v1.md` (92, 96).
- Consumes from 2.1: `core.SecretPayload` (the one wire type carrying a
  secret; `MarshalWire`), `core.SecretRegistrar`, `core.Surfaces`
  (`Client`), `core.CredentialEnvVars`, `marshalWithSecret`.
- Consumes from 2.2/2.3: `creds.Builtin.Get` (registers the value with the
  registrar before returning it), `Server.openForWrite`, `credMu`.
- Consumes from 2.4: `resolveProfile`, `profileStart`, `lend`,
  `ClientName`, `releaseLoan`, `rejected` (reason `profile_rejected`).
- Node side: `node.LocalSessions` (`Env func() []string`),
  `node.Manager.Start` (`StartSpec.Env`, `StartSpec.Secrets` → the
  supervisor's stdin spec, never disk), `node.SessionHandler` (decodes
  `core.NodeStartRequest`), `node.SessionClient.call`,
  `supervise.Spec.Secrets` (redacted from the scrollback).

Design decisions:

- **Confirmation first.** Before any code, the Claude Code assumptions of
  the plan Context are checked against the installed `claude` with a
  throwaway `HOME`, a planted fake local login in it, a fresh
  `CLAUDE_CONFIG_DIR`, a fake `CLAUDE_CODE_OAUTH_TOKEN` and
  `ANTHROPIC_BASE_URL` on a local `httptest` upstream; what was observed
  (version, the header that arrived, prompts seen) goes in
  `docs/agents.md`. If an assumption fails, the slice is parked for the
  Human and nothing is built on it. The same check is kept as a Go test
  (`internal/node/claude_confirm_test.go`), skipped when `claude` is not
  on PATH. The token lifetime of a real `setup-token` cannot be observed
  with a fake token; `docs/agents.md` says so.
- **Injection as data** (`internal/core/injection.go`): `Injection{Surface,
  Kind, SecretVar, ConfigDirVar}` and `LookupInjection(surface, kind)`;
  one row: `claude-code`/`subscription` → `CLAUDE_CODE_OAUTH_TOKEN`,
  config dir `CLAUDE_CONFIG_DIR`. `SessionRemovedEnvVars` =
  `CredentialEnvVars` plus the base-URL variables `ANTHROPIC_BASE_URL`,
  `OPENAI_BASE_URL` and every surface's config-dir variable, compared
  without case. The secret variable is the one secret one.
- **Start request.** `core.NodeStartRequest` gains `Profile
  *NodeProfile` (`profile`, omitempty): `Surface`, `Client`, `Env` (the
  template), `SecretVar`, `ConfigDirVar`, `Secret core.SecretPayload`.
  `NodeStartRequest.MarshalWire` encodes the secret; plain JSON shows
  `[REDACTED]`. `Validate` refuses a profile whose client is not argv[0]'s
  base name, a secret without a secret variable, and a secret variable
  that is not the injection's.
- **Host.** After the loan, the host fetches the lent credential's secret
  (`Builtin.Get`, registered by it) and sends it in `NodeProfile.Secret`
  for a subscription; an API-key profile sends no secret (2.8). argv[0] is
  checked against the credential's client again just before sending. A
  fetch failure ends the loan, leaves the session failed and is reason
  `profile_rejected`. `SessionClient.StartSession` sends with
  `MarshalWire`; no other call path carries a secret.
- **Version.** `core.APIVersion` becomes 2; `core.CredentialsAPIVersion =
  2`. The host refuses a profile start on a node registered at an API
  version below it with `version_mismatch`, reason `version_mismatch`
  (exit 96), before lending, with no session row, and never starts it
  without the credential. A start without a profile on a v1 node is
  unchanged.
- **Node.** `SessionHandler` decodes the start request and registers
  `Profile.Secret` with the node's redactor before anything else
  (`SessionHandler` takes a `core.SecretRegistrar`). `LocalSessions`
  checks argv[0]'s base name against `Profile.Client` again (refused with
  reason `profile_rejected`) and builds the environment: the node user's,
  minus `SessionRemovedEnvVars`, then the template, then
  `ConfigDirVar=<session dir>/client`, then `SecretVar=<value>`; the value
  goes in `StartSpec.Secrets`. `Manager.Start` creates `<session
  dir>/client` at 0700, empty, before the supervisor starts, and removes
  it when the session reaches a terminal state, including when a new
  daemon finds it ended (`OpenManager`). Nothing writes the token to disk:
  the record holds argv redacted of secrets, never env.
- **Local-only mode** uses `LocalSessions` in process: the host calls
  `StartSession` with the same `NodeStartRequest`; the in-process node
  registers the secret with the host's redactor (the same registrar).
- **Fake agent** (`testdata/fakeagent`): `environ` (every variable,
  sorted, one per line), `login` (prints `login=env` when
  `CLAUDE_CODE_OAUTH_TOKEN` is set, else `login=file:PATH` for
  `$CLAUDE_CONFIG_DIR/.credentials.json` or `$HOME/.claude/.credentials.json`
  when present, else `login=none`), and, when its base name is `claude`,
  `-p TEXT` runs `login` and `env:CLAUDE_CODE_OAUTH_TOKEN`.

## Declared file scope

- **owned_paths:**
  - internal/core/injection.go
  - internal/core/injection_test.go
  - internal/core/nodeapi.go
  - internal/core/nodeapi_test.go
  - internal/core/api.go
  - internal/host/session.go
  - internal/host/profiles.go
  - internal/host/inject_test.go
  - internal/host/register_test.go
  - internal/node/sessionapi.go
  - internal/node/sessionapi_test.go
  - internal/node/session.go
  - internal/node/session_test.go
  - internal/node/inject.go
  - internal/node/inject_test.go
  - internal/node/claude_confirm_test.go
  - cmd/gaia/node.go
  - cmd/gaia/sessions.go
  - cmd/gaia/daemon.go
  - cmd/gaia/inject_test.go
  - cmd/gaia/cli/client_test.go
  - testdata/fakeagent/main.go
  - testdata/contract/gaia/api-v1/nodes.json
  - docs/agents.md
  - docs/contracts/launcher-v1.md
- **read_only_paths:** internal/creds/, internal/store/, internal/supervise/, internal/logging/, OVERVIEW.md, .metis/adr/, .metis/plans/phase-2-plan.md, Makefile

## Definition of Done

- The confirmation against the installed `claude` is recorded in
  `docs/agents.md`; every assumption it covers held (else the slice is
  parked and nothing below is built).
- A fake `claude` started with a subscription profile sees the planted
  token in `CLAUDE_CODE_OAUTH_TOKEN`; a fake agent under another name with
  the same profile is refused with 92 and never sees it.
- On a node with a planted local login (`$HOME/.claude/.credentials.json`)
  and provider variables in the daemon's environment, the session reports
  `login=env`, sees the lent token, and none of the daemon's provider
  variables.
- After the session the planted token is in no file under the node's
  state directory, no host or node log line, the scrollback, any API
  response or any process argument list; the private config directory is
  gone, and was 0700 and empty while the session ran.
- Restarting the node daemon mid-session leaves the session running; the
  new daemon holds no token and no file it reads contains it.
- A profile start on a node registered at API v1 exits 96 with no session
  row; a start without a profile on it still runs.
- With `claude` installed the confirmation test shows the fake token, not
  the planted local login, arriving at the test upstream; without it the
  test is skipped with that reason.
- A session started without `--profile` is unchanged; `metis verify
  --post` green.

## Test plan

- `internal/core/injection_test.go`: the claude-code row; removed
  variables include every credential variable, any case.
- `internal/core/nodeapi_test.go`: a start request with a secret prints
  and JSON-encodes `[REDACTED]`, `MarshalWire` carries the value and
  round-trips; `Validate` refuses a client mismatch.
- `internal/node/inject_test.go`: environment building (removal, order,
  template, config dir, secret); argv[0] refusal.
- `internal/node/sessionapi_test.go`: the handler registers the secret
  before starting; the refusal of a mismatched argv[0] never starts.
- `internal/node/session_test.go`: config dir 0700 and empty while
  running, removed at the end and by a new manager for an ended session;
  no file under the root holds the token; restart mid-session.
- `internal/host/inject_test.go`: the host sends the secret only for a
  subscription and only to argv[0] `claude`; a v1 node is 96 with no row;
  the token is in no API response or log line.
- `cmd/gaia/inject_test.go` (child `gaia host --node`, fake agent copied
  as `claude`): end to end with a planted local login and provider
  variables in the daemon's environment; the secret sweep over the state
  directory, logs, scrollback and `ps` argument lists; another argv[0]
  exits 92.
- `internal/node/claude_confirm_test.go`: the real-CLI check, skipped
  without `claude`.

## Out-of-scope touches

- `cmd/gaia/cli/client_test.go` (`TestCLIAheadOfDaemon`,
  `TestDaemonWithoutThisAPI`): the two expected messages named "API v1"
  literally; with `core.APIVersion` 2, as this brief requires, they now
  build the version from `core.APIVersion`. Test text only; no behaviour
  changed.

## Report

- Confirmation: recorded in `docs/agents.md` (Claude Code 2.1.332,
  macOS); every assumption held. `internal/node/claude_confirm_test.go`
  ran against the installed `claude`: two model requests, both with the
  fake token.
- Core: `injection.go` (`Injection`, `LookupInjection`,
  `SessionRemovedEnvVars`, `IsSessionRemovedEnvVar`, and `ClientName`,
  which `host.ClientName` now calls); `NodeStartRequest.Profile`
  (`NodeProfile`) with `MarshalWire`, plain JSON redacted and an empty
  secret left out; `Validate` refuses a profile with reason
  `profile_rejected`; `APIVersion` 2, `CredentialsAPIVersion` 2.
- Host: `nodeProfile` reads the lent subscription's secret after the
  loan and checks argv[0] against the credential's client again; a
  failure fails the session (loan ended) with `profile_rejected`. A
  profile start on a node below API v2 is `version_mismatch` before
  anything is lent or recorded. A node's `profile_rejected` refusal is
  passed on. A subscription of a surface with no injection row
  (opencode) still sends no secret, as before this slice; its injection
  is its own workstream.
- Node: `LocalSessions.Registrar`, `SessionHandler(…, reg, …)` registers
  the secret as soon as it is decoded; `profileEnv`; `StartSpec.ClientDir`
  and `Manager.ClientDir`, created 0700 after the record and removed on
  any terminal transition and by `OpenManager` for ended sessions.
  `SessionClient.call` encodes with `MarshalWire` when the body has one.
- Fake agent: `environ`, `login`, `stat:PATH`, and `-p TEXT` under the
  name `claude`.
