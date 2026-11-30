# phase-2-ws-2.4 — Profiles, pools and the profile check in `gaia run`

- **Type:** feat | **Risk:** high | **Priority:** p2
- **Coder:** claude-code/opus-5-5 | **Date:** 2026-11-28
- **Plan:** .metis/plans/phase-2-plan.md §2.4

## Goal

Give people `gaia profiles add|list|remove`, and make `gaia run --profile P`
resolve the profile on the host, check argv[0] against its surface, fall
back to its default argv, and lend a credential of its pool (the first
free one, waiting up to a host setting), recording the loan with the
session and ending it when the session ends; every failure before the
session exists exits 92 (98 for a missing argv) with no session row. A
session without `--profile` is unchanged.

## Architectural context

- ADR-0003 rules 1 and 8 (a subscription goes only to its client; a login
  the client refreshes is held by one session at a time), ADR-0009 and
  `docs/contracts/launcher-v1.md` (exit 92, 98), OVERVIEW §2.2 (Profile,
  Session.credential lent), plan §2.4 and the plan Context's decisions
  (`--profile` optional; a profile holds a pool; ten-minute default wait).
- Consumes from 2.1: `core.Profile`, `AddProfileRequest`,
  `AddProfileResponse`, `RemoveProfileResponse`, `ListProfilesResponse`,
  `ProfilesPath`, `ProfilePath`, `core.Surfaces` (`Client`, `Refreshes`),
  `core.ValidateProfile`, `core.ValidEnvTemplate`; `store.Profile` and its
  CRUD; the `loans` table of migration 0005 (one row per session,
  `ended_at` NULL while held, no foreign key to credentials); the
  `profiles*.json` fixtures.
- Consumes from 2.3: `Server.machine` (tailnet requests only from enrolled
  nodes), `Server.openForWrite`, `creds.Builtin.Get`, `credMu`, the
  credential CLI helpers (`parseInterleaved`, `newCredsFlags`,
  `writeIndentedJSON`, `credsFail`). The node forwarder already forwards
  every path to the host; nothing changes on the node.

Design decisions:

- **Credential variables.** `core.CredentialEnvVars` lists the provider
  credential variables: `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`,
  `CLAUDE_CODE_OAUTH_TOKEN`, `OPENAI_API_KEY`, `OPENROUTER_API_KEY`,
  `GROQ_API_KEY`, `MISTRAL_API_KEY`, `AZURE_OPENAI_API_KEY`,
  `AWS_BEARER_TOKEN_BEDROCK`. `core.IsCredentialEnvVar` compares without
  case (Windows names are case-insensitive). `ValidEnvTemplate` refuses
  each with `invalid_argument` and a message that the template is for
  settings and secrets go in `gaia creds add`; the store refuses them too,
  since it validates with the same function. 2.5 reuses the list for the
  variables it removes.
- **Profile API.** On both muxes, behind `Server.machine` as credentials
  are: `GET /api/v1/profiles` (`ListProfilesResponse`, pool as credential
  names in order), `POST /api/v1/profiles` (`AddProfileRequest`: pool names
  resolved to ids, a missing one `not_found`; then `store.CreateProfile`,
  which validates kinds, provider and client), `DELETE
  /api/v1/profiles/{name}`. Removing a profile does not touch loans; a live
  session keeps its loan.
- **Start request.** `StartSessionRequest.Validate` accepts an empty argv
  when `Profile` is set. New `WaitCredential bool` (`wait_credential`,
  omitempty): without it a start that finds no free credential fails at
  once with `unavailable`, reason `profile_rejected`, and details
  `credential_busy=true`, `profile`, `pool`, `wait` (the host setting as a
  Go duration); with it the host waits up to its setting. The CLI sends
  without it first and, on that answer, prints `gaia: no credential of
  profile P's pool (a, b) is free; waiting up to 10m0s for one` and sends
  again with it (no HTTP timeout on that call; ctx bounds it). So the
  `--wait` caller is told on stderr, and the wait is the host's.
- **Host start with a profile** (`internal/host/profiles.go`, called from
  `StartSession` in place of the Phase 1 refusal), in order, each failure
  reason `profile_rejected` and no session row unless stated:
  1. the profile by name; unknown is `not_found`: `no profile named "P";
     gaia profiles list lists them`;
  2. empty argv takes the profile's argv; none is `invalid_argument`
     reason `usage` (exit 98): `profile "P" has no default argv; put the
     agent's argv after --`;
  3. argv[0]'s base name (after the last `/` or `\`, a trailing `.exe`
     removed, case-insensitive for `.exe`) must equal the surface's
     client, else `invalid_argument`: `profile "P" runs claude (surface
     claude-code), not "X"`;
  4. the store must open (`openForWrite` under `credMu`, so a key-file
     store whose file came back is retried); a locked store is
     `unavailable`: `the credential store is locked: run gaia unlock on the
     host`; any other failure to open is `unavailable` naming it;
  5. every pool credential's row must exist and its secret must read
     (`Builtin.Get`, value discarded): a missing row or sealed secret is
     `not_found`: `credential "C" of profile "P" is gone: …`, which is the
     "unreadable credential" case of the contract;
  6. lend: `store.CreateSessionWithLoan` takes the session row and the
     pool ids in order, and in one write transaction picks the first
     candidate that is free (a subscription whose surface `Refreshes` is
     free only with no loan `ended_at IS NULL` on it; anything else is
     always free), inserts the session and the loan, and commits. None free
     is `store.ErrNoFreeCredential` and writes nothing.
  7. with none free: without `WaitCredential` the `credential_busy` error
     above; with it, retry when any loan ends (a broadcast channel the host
     closes on every loan end) or every 500 ms, until `Options.LendWait`
     (default `DefaultLendWait` = 10 min) passes: then `unavailable`:
     `no credential of profile "P"'s pool (a, b) came free within 1s`. A
     canceled ctx returns its error with no session row.
- **Ending a loan.** `store.SetSessionExit` ends the session's loan
  (`ended_at` = the session's end) in the same transaction as the terminal
  state, so no crash leaves a held loan on an ended session (2.6 will defer
  this for a login that must come back first). `store.EndLoan` ends a
  loan by session id. `Server.StopSession` on a `lost` session ends its
  loan whatever the node answers; when the node could not be reached the
  error message adds `its credential loan is released`. After any loan end
  the host wakes waiting starts.
- **Loans survive restart**: they are rows; a live loan on a refreshing
  login blocks lending it after a host restart until its session ends.
- **Session shows the credential.** `core.Session` gains `Credential
  string` (`credential`): the lent credential's name, `""` with no loan;
  the credential's id when its row was removed. `store.SessionLoans` and
  `store.SessionLoan` read loans with the credential name (left join).
  `sessions.json` gains the field on every session and one profile session
  with a credential.
- **Host setting.** `host.Options.LendWait`; `gaia host
  --credential-wait DURATION` (default 10m; must be greater than zero).
- **CLI.** `cmd/gaia/cli/profiles.go`: `gaia profiles add NAME --surface S
  --cred NAME [--cred NAME…] [--env K=V…] [-- default argv…]`, `gaia
  profiles list [-o text|json]`, `gaia profiles remove NAME`. `--cred` and
  `--env` repeat; `--cred` order is the pool order; `--env` without `=`
  or with a credential variable is a usage error (98) before any request.
  Text list: NAME, SURFACE, POOL, ARGV, ENV. `gaia run` accepts no `--`
  and no argv when `--profile` is given. Host refusals of a profile command
  exit 1 with the host's message, as `gaia creds` does.
- **Contract.** `launcher-v1.md`: `--profile` is optional (no "until Phase
  2"); with it the argv may be omitted for the profile's default; the 92
  row names a missing profile, a credential removed or unreadable, a
  locked store, no free credential within the wait, and an argv[0] that is
  not the surface's client. The exit-code names and numbers are unchanged.

## Declared file scope

- **owned_paths:**
  - internal/core/credential.go
  - internal/core/credential_test.go
  - internal/core/session.go
  - internal/core/session_test.go
  - internal/store/loan.go
  - internal/store/loan_test.go
  - internal/store/session.go
  - internal/host/host.go
  - internal/host/session.go
  - internal/host/profiles.go
  - internal/host/profiles_test.go
  - internal/host/session_sync_test.go
  - cmd/gaia/cli/profiles.go
  - cmd/gaia/cli/profiles_test.go
  - cmd/gaia/cli/sessions.go
  - cmd/gaia/cli/sessions_test.go
  - cmd/gaia/cli/wait.go
  - cmd/gaia/main.go
  - cmd/gaia/daemon.go
  - cmd/gaia/wait_test.go
  - cmd/gaia/profiles_test.go
  - testdata/contract/gaia/api-v1/sessions.json
  - docs/contracts/launcher-v1.md
  - README.md
- **read_only_paths:** internal/creds/, internal/node/, internal/logging/, internal/store/migrations/, OVERVIEW.md, .metis/adr/, .metis/plans/phase-2-plan.md, Makefile

## Definition of Done

- An unknown profile, a pool credential whose sealed secret was removed, a
  mismatched argv[0] and a locked store each exit 92 with its own `gaia: `
  message and leave no session row.
- Two concurrent starts on a pool of two refreshing logins (opencode,
  openai subscriptions) are lent different credentials in pool order, and
  each session's record names its own.
- Two concurrent starts on a pool of one non-refreshing token (claude) are
  both lent it.
- A second start on a pool of one refreshing login waits and starts when
  the first session ends; with the wait set to one second it exits 92
  naming the pool and leaves no session row; a `--wait` caller is told on
  stderr that it is waiting.
- A loan made before a host restart still blocks lending its refreshing
  login after it, until its session ends.
- A loan ends when its session reaches a terminal state; `gaia stop` on a
  lost session ends its loan.
- `gaia run --profile P` with no argv starts the profile's default argv;
  with no default it exits 98.
- `gaia profiles add|list|remove` work against a real daemon; an env
  template entry naming a credential variable is refused; `gaia profiles
  list -o json` matches `profiles*.json`; `gaia ls -o json` shows the
  credential by name and matches the updated `sessions.json`.
- The contract test still produces every reserved exit code, the document
  and `internal/core` agree, and every Phase 1 session test passes
  unchanged for sessions without a profile (the one test of the Phase 1
  profile refusal is rewritten for the unknown-profile case).
- `metis verify --post` green.

## Test plan

- `internal/core/credential_test.go`: `ValidEnvTemplate` refuses every
  credential variable in any case and accepts settings.
- `internal/core/session_test.go`: empty argv valid only with a profile;
  `wait_credential` omitted when false; the sessions fixture matches the
  type with `credential`.
- `internal/store/loan_test.go`: first free in order for exclusive
  candidates; non-exclusive always lent; none free writes no session and
  no loan; `SetSessionExit` ends the loan; `EndLoan`; `SessionLoans` names
  the credential and falls back to its id; loans survive reopen.
- `internal/host/profiles_test.go` (real store, builtin, fake node router):
  profile add/list/remove over the socket handler and from an enrolled
  tailnet node, refusal from an unenrolled peer; each 92 case with no
  session row and its message; default argv; 98 without one; concurrent
  refreshing and non-refreshing lends; wait then start on a session end;
  one-second wait failure naming the pool; `credential_busy` answer without
  `WaitCredential`; restart keeps the loan; stop of a lost session ends
  its loan; `ListSessions` shows the credential name.
- `internal/host/session_sync_test.go`: the profile test now asserts an
  unknown profile is 92 `not_found` with nothing recorded.
- `cmd/gaia/cli/profiles_test.go`: flag parsing (`--cred` order, `--env`,
  default argv after `--`), refused env entries, list text and JSON against
  the fixtures, remove.
- `cmd/gaia/cli/sessions_test.go`: `gaia run --profile P` with no `--`
  sends an empty argv; the two-phase start prints the waiting line and
  resends with `wait_credential`.
- `cmd/gaia/profiles_test.go` (child `gaia host --node` daemon, fake
  agent): add credentials and a profile, `gaia run --profile --wait` with
  the default argv runs and `gaia ls -o json` names the credential;
  mismatched argv[0] and unknown profile exit 92; a busy refreshing login
  with `--credential-wait 1s` exits 92 naming the pool.
- `cmd/gaia/wait_test.go`: the 92 contract case now uses an unknown
  profile, still exit 92.

## Out-of-scope touches

None.

## Report

- Added: `internal/store/loan.go` (`CreateSessionWithLoan`, `EndLoan`,
  `SessionLoan`, `SessionLoans`, `ErrNoFreeCredential`);
  `internal/host/profiles.go` (profile API, `resolveProfile`, `lend`,
  `releaseLoan`, `ClientName`, `DefaultLendWait`);
  `cmd/gaia/cli/profiles.go` (`gaia profiles`, client methods).
- Changed: `internal/core/credential.go` (`CredentialEnvVars`,
  `IsCredentialEnvVar`, `ValidEnvTemplate` refuses them);
  `internal/core/session.go` (`Session.Credential`,
  `StartSessionRequest.WaitCredential`, empty argv with a profile,
  `DetailCredentialBusy/Pool/Wait`); `internal/store/session.go`
  (`SetSessionExit` ends the loan in its transaction; `insertSession`);
  `internal/host/host.go` (`Options.LendWait`, loan wake channel, profile
  routes); `internal/host/session.go` (profile start in place of the Phase
  1 refusal, credential in list/get, loan wake on a terminal state, stop of
  a lost session releases its loan); `cmd/gaia/cli/sessions.go` (two-phase
  start, no argv with `--profile`, usage); `cmd/gaia/cli/wait.go` (waiting
  line; an interrupt while waiting for a credential leaves);
  `cmd/gaia/main.go`; `cmd/gaia/daemon.go` (`--credential-wait`);
  `sessions.json`; `launcher-v1.md`; README (Profiles section).
- Tests: `internal/store/loan_test.go`, `internal/host/profiles_test.go`
  (API and tailnet enrolment, each refusal with no row, locked store,
  default argv, concurrent refreshing and shared lends, wait then start,
  one-second timeout, restart, lost stop), `cmd/gaia/cli/profiles_test.go`,
  `cmd/gaia/cli/sessions_test.go` (no argv, two-phase wait),
  `cmd/gaia/profiles_test.go` (child daemon end to end),
  `internal/core` (env refusal, request shape, empty argv).
- Checks: `go test -tags ts_omit_peerapiserver ./...` passes; the new host
  tests pass with `-race -count=3`.
- Decisions: the Phase 1 profile test needed no rewrite (an unknown profile
  is still `not_found` with reason `profile_rejected`); only its comment
  changed. A profile name in a start request is now validated, so a
  malformed name is a usage error (98).
- Observation, not changed: README "The key file" still gives the macOS
  default as `~/Library/Application Support/gaia/store.key`; 2.3's brief
  moved it to `.../gaia-keys/store.key`.
