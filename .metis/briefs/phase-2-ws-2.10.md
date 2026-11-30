# phase-2-ws-2.10 — Metis through profiles, documentation and the secret sweep

- **Type:** feat | **Risk:** high | **Priority:** p2
- **Coder:** claude-code/opus-5-5 | **Date:** 2026-11-29
- **Plan:** .metis/plans/phase-2-plan.md §2.10

## Goal

Prove that `metis auto` runs a slice with coder and reviewer on different
nodes through `gaia run --profile … --wait`, once on subscription profiles
and once on API-key profiles with no agent login on either node, prove with
one sweep test that no planted secret of any kind leaks anywhere Gaia
writes or answers, and document profiles for Metis, the credential security
model and the provider terms.

## Architectural context

- ADR-0001 (Gaia never needs Metis; tests skip without it), ADR-0003
  (subscription bound to its client; env vs private directory), ADR-0005
  (pass-through proxy), ADR-0007, ADR-0009 (launcher), ADR-0012 rules 7 and
  8 (no real identifiers in docs; provider terms documented, not
  interpreted). OVERVIEW §3.3 invariants, §5 security model, §7 invariant
  tests.
- Consumes, unchanged: the Phase 1 Metis harness in
  `cmd/gaia/metis_test.go` (`needMetis`, `newMetisProject`,
  `testdata/metis-agent.sh`); the tailnet test topology of
  `TestMetisAutoRemote` (`nettest.StartControl`, `startRole`, host
  `--tailnet --node` and `gaia node` "node-b"); credential, profile, usage
  CLIs and API paths (`core.CredentialsPath`, `CredentialEventsPath`,
  `ProfilesPath`, `SessionsPath`, `NodesPath`, `StorePath`, `UsagePath`);
  the fake agent's `claude`/`opencode` personas (2.5, 2.6, 2.8);
  `useFakeService` and `runService` for unit files; `filesHolding`.
- `internal/metis` is not touched: the tests drive the `metis` CLI as a
  user would; no adapter is needed for this workstream.

Design decisions:

- **Agents with a client's name.** A profile session's argv[0] must be the
  surface's client. `testdata/metis-agent.sh` gains a prologue: run under
  the base name `claude` or `opencode` (the test copies it so, next to the
  fake agent copied as `fake/claude` and `fake/opencode`), it passes
  `auth …` straight to the fake client (opencode's import and export), drops
  a leading `run` and any `--…` switch (opencode's `--standalone`), and
  first runs the fake client once to report the login and make the model
  request a real client would: `claude -p` (login, token variable, and with
  `ANTHROPIC_BASE_URL` the call), `opencode run` (stored login, and with an
  API key the call). Then it does its Metis role as before. Under any other
  name it is unchanged, so the Phase 1 tests run as they are.
- **Fake opencode's model request.** As fake `claude -p` already does, fake
  `opencode run` with `OPENAI_API_KEY` set and a `provider.openai.options.
  baseURL` in `OPENCODE_CONFIG_CONTENT` POSTs to `<baseURL>/chat/completions`
  with the key as bearer, the request the real client makes
  (docs/agents.md). New fake step `save:NAME:PATH` writes a variable's value
  to a file (0600), so a test learns a session token without it entering any
  argument list or output.
- **Proxy upstreams in a daemon test.** The proxy's upstreams can be set
  only in code (2.8). `cmd/gaia/daemon.go` gains a package variable
  `proxyUpstreams map[string]string` (nil in every real run: the providers'
  own upstreams), passed to `proxy.Routes` when set; the test binary's
  `TestMain` sets it in a child daemon from `GAIA_TEST_PROXY_UPSTREAMS`
  (`route=URL,…`), as it already replaces `tailnetJoin`. No flag, no
  environment variable is read by the release binary.
- **Metis runs.** One test, `TestMetisAutoProfiles`, starts the tailnet
  host (`--tailnet --node`, its own `--key-file`, a test upstream for the
  anthropic and openai routes answering the recorded usage fixtures) and
  node-b, each daemon with an empty `HOME`, then runs two subtests, each a
  fresh Metis project: `subscription` (coder fake `claude` on the host's
  node, profile over a planted `setup-token` token; reviewer fake
  `opencode` on node-b, profile over a planted exported login) and
  `api-key` (same placement, profiles over a planted Anthropic and a planted
  OpenAI key). `newMetisProject` takes each agent's node, profile and client
  name; with no profile it writes the Phase 1 launch line unchanged.
- **The sweep.** `sweepFor(secrets, texts, dirs, skip)` reports every
  secret found in any text or in any file under dirs other than skip.
  `TestSecretSweep` plants five distinct secrets: a subscription token, an
  exported login, an API key (added from node-b's CLI), the session token
  (learned with `save:`), and the store passphrase (`gaia unlock
  --set-passphrase`). It runs sessions of every kind (claude and opencode
  on subscription and on API-key profiles, across the host's node and
  node-b), samples `ps -A -ww -o command` all along, and sweeps: host and
  node daemon logs, every session's `gaia logs`, every list API answer and
  every `-o json` and text listing on both machines, the sampled argument
  lists and the daemons' own, the units written by `gaia service install`
  (host and node, linux and darwin, fake platform, all secrets in the
  environment), node-b's state directory, and the host's state directory,
  socket directory and key file directory, the key file excepted.
  `TestSecretSweepReportsALeak` writes a planted secret into a log file
  and a text and requires the sweep to report both.
- **Docs check.** A module-level test (`docs_test.go`) reads README.md,
  SECURITY.md, CONTRIBUTING.md and every file under docs/ and fails on a
  tailnet DNS name (`*.ts.net`), an address in 100.64.0.0/10, an e-mail
  outside example.com/.org/.net, and a credential shape (`sk-ant-…`,
  `sk-…`, `tskey-…`, `ghp_…`, `AKIA…`) with a real-looking body (16 or
  more key characters; `tskey-auth-…` with an ellipsis is a placeholder).
  The repository has no such check yet; these patterns are the identifier
  shapes its tests already plant and refuse (`tskey-auth-…`, `sk-ant-…`,
  tailnet names under `.ts.net`, 100.64.x.x).

## Declared file scope

- **owned_paths:**
  - cmd/gaia/metis_test.go
  - cmd/gaia/sweep_test.go
  - cmd/gaia/daemon.go
  - cmd/gaia/daemon_test.go
  - testdata/metis-agent.sh
  - testdata/fakeagent/main.go
  - docs_test.go
  - README.md
  - SECURITY.md
  - docs/agents.md
  - docs/providers.md
- **read_only_paths:** internal/, cmd/gaia/cli/, cmd/gaia/ (other files), testdata/usage/, testdata/contract/, OVERVIEW.md, .metis/adr/, .metis/plans/phase-2-plan.md

## Definition of Done

- `TestMetisAutoProfiles/subscription`: `metis auto --slice` completes
  (coded, reviewed, archived, merged) with the coder on the host's node and
  the reviewer on node-b, both through `gaia run --profile … --wait`; the
  coder's run log shows `login=env` and the token `[REDACTED]`, the
  reviewer's shows the lent login (its SHA) in a private directory; each
  session in `gaia ls` names its credential; neither daemon's `HOME` holds
  a login.
- `TestMetisAutoProfiles/api-key`: the same slice flow completes through
  API-key profiles; each run log shows the model request answered 200 and
  its token `[REDACTED]`; the test upstream saw each provider's key in its
  own header and never a session token; `gaia usage -o json` shows one
  request for each credential with the fixture's token counts.
- `TestSecretSweep` finds none of the five planted secrets anywhere it
  searches; `gaia logs` of the claude subscription session and of an
  API-key session shows `[REDACTED]` where the agent printed its token.
- `TestSecretSweepReportsALeak` shows the sweep reports a planted secret
  written to a log file and to a text.
- With `metis` absent the Metis tests are reported as skipped (existing
  `needMetis`, `TestNeedMetisSkips`); `make verify` passes.
- README: "Running Metis agents on a node" documents profiles and pools
  for Metis agents with a subscription and an API-key `project.yaml`
  example, replacing "must be signed in on each node". SECURITY.md gains a
  credential section (what the host holds; key file vs passphrase; what a
  node and a session can read; file modes; what redaction covers and
  cannot; what to do when a credential leaks). `docs/providers.md`
  documents which credential goes to which client with links to the
  providers' terms, without interpreting them.
- `TestDocsHoldNoRealIdentifiers` passes on README.md, SECURITY.md,
  CONTRIBUTING.md and docs/, and fails on a planted identifier of each
  pattern.
- Phase 1 Metis tests unchanged in behaviour and passing.
- `metis verify --post` green.

## Test plan

- `cmd/gaia/metis_test.go`: `TestMetisAutoProfiles` (subtests
  `subscription`, `api-key`) as above; existing `TestMetisLaunchRemote`,
  `TestMetisAutoRemote`, `TestMetisAutoInterrupt`, `TestNeedMetisSkips`
  pass unchanged.
- `cmd/gaia/sweep_test.go`: `TestSecretSweep`,
  `TestSecretSweepReportsALeak`.
- `docs_test.go`: `TestDocsHoldNoRealIdentifiers`, with a table proving
  each pattern catches a planted identifier and passes the placeholders the
  docs use.
- Existing fake-agent users (`inject_test.go`, `opencode_test.go`,
  `apikey_test.go`, `internal/node` tests) pass: the new fake opencode
  request runs only with `OPENAI_API_KEY` and a configured base URL.

## Out-of-scope touches

None.

## Report

- Added: `cmd/gaia/sweep_test.go` (`sweepFor`, `psSampler`,
  `TestSecretSweep`, `TestSecretSweepReportsALeak`); `docs_test.go`
  (`identifierPatterns`, `TestDocsHoldNoRealIdentifiers`);
  `docs/providers.md`.
- Changed: `cmd/gaia/daemon.go` `proxyUpstreams` (nil in real runs) passed
  to `proxy.Routes`; `cmd/gaia/daemon_test.go` `TestMain` sets it from
  `GAIA_TEST_PROXY_UPSTREAMS`; `cmd/gaia/metis_test.go`
  `metisAgent`, `metisClients`, `newMetisProjectWith` (the Phase 1
  `newMetisProject` delegates, launch line unchanged), `startTailnetPair`,
  `usageUpstream`, `TestMetisAutoProfiles`; `testdata/metis-agent.sh`
  client prologue; `testdata/fakeagent` `save:` step and fake `opencode
  run`'s model request; README "Running Metis agents on a node" (profile
  examples for subscriptions and API keys, no sign-in on nodes); SECURITY.md
  "Credentials". `docs/agents.md` not changed.
- Checks: `go test -tags ts_omit_peerapiserver -count=1 -v -run
  'TestMetisAutoProfiles|TestSecretSweep' ./cmd/gaia/` — both subtests and
  both sweep tests ran and passed (metis 0.0.25 on PATH);
  `TestDocsHoldNoRealIdentifiers` passes; `metis verify --post` ALL GREEN.
- Decisions: the sweep plants an OpenAI key besides the Anthropic one so
  the opencode API-key session has a credential; both sessions' tokens are
  swept. The passphrase is set with `gaia unlock --set-passphrase` without
  a host restart (the restart path is 2.3's `TestCredsPassphraseEndToEnd`).
  Unit files are written through `runService` on the fake platform for
  host and node, linux and darwin, with every secret in the environment.
  No existing docs pattern check existed; the patterns are the identifier
  shapes the tests plant.
- Links in `docs/providers.md`: only the Claude Code legal page was
  fetched (it links the anthropic.com/legal pages used); the OpenAI,
  OpenRouter, Groq and Mistral URLs were not fetched in this session.
- Observation (outside scope, pre-existing): a daemon started with
  `GAIA_AUTHKEY`/`TS_AUTHKEY` in its environment passes it on to sessions
  (`internal/node` removes only provider variables), so the agent can read
  it; whether scrollback redacts it was not checked.
