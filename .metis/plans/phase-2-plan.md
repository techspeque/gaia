---
type: plan
phase: 2
title: Credentials
overview_ref: OVERVIEW.md §4 Phase 2
status: draft
created: 2026-11-28
---

# Phase 2 — Credentials

> Derived from: OVERVIEW.md §4 Phase 2
> Produces: slices phase-2-ws-2.1 … 2.10 and phase-2-gate in .metis/slices.yaml
> ADRs: 0003, 0005, 0007 (all in .metis/adr/), as amended on 2026-11-28
> Contract: docs/contracts/launcher-v1.md

## Context

Phase 2 puts every credential in one place. After it, the host holds
subscription logins and API keys, a profile names a pool of them, and
`gaia run --profile P` starts an agent on a node where that agent has never
been signed in. Nothing is signed in on a node by hand.

Two phases are validated together. The Human decided on 2026-11-28 to build
Phase 2 before running the Phase 1 gate, so that the gate's real-agent
scenario uses credentials supplied by Gaia. `phase-1-gate` is parked. This
plan's gate therefore carries every Phase 1 scenario and check as well as
its own, and one run on one release build is the evidence for both slices.

Gaia handles the two kinds of credential differently and never mixes them
(ADR-0003). An **API key** stays in the host process: the session gets a
base URL on its node's 127.0.0.1 forwarder and a session token, and the
host proxy swaps that token for the key and forwards the request unchanged
(ADR-0005). A **subscription** login is the opposite: Gaia hands it to the
client it was issued to at session start, and that client talks to the
provider directly. Gaia is never in the path of subscription traffic, so
"sign-in through a Gaia proxy" is true of API keys only.

Gaia never performs a sign-in. A person signs in once, with the provider's
own tool on any machine with a browser, and gives the result to
`gaia creds add` on standard input.

What the agent CLIs accept, checked on 2026-11-28 against Claude Code 2.1
and opencode 2.3 from their own help and binaries, with no credential read:

- **Verified.** `claude setup-token` exists and "sets up a long-lived
  authentication token (requires Claude subscription)". The Claude Code
  binary names `CLAUDE_CODE_OAUTH_TOKEN`, `CLAUDE_CONFIG_DIR`,
  `ANTHROPIC_BASE_URL`, `ANTHROPIC_AUTH_TOKEN` and `ANTHROPIC_API_KEY`.
  opencode has `auth export` ("print stored credentials, including
  secrets, as JSON") and `auth import` (reads standard input), a
  `--standalone` switch that runs a private server instead of its
  background service, and names `OPENCODE_CONFIG_CONTENT`,
  `OPENCODE_CONFIG_DIR`, `XDG_DATA_HOME`, `OPENAI_API_KEY` and
  `OPENAI_BASE_URL`. opencode has no variable that carries a stored login.
- **Assumed, to be confirmed by the workstream that builds on it** (2.5,
  2.6, 2.8): that `CLAUDE_CODE_OAUTH_TOKEN` alone authenticates `claude -p`
  and an interactive `claude` on a machine with no login; that
  `CLAUDE_CONFIG_DIR` hides a login already on the machine, on macOS too,
  and that a fresh directory raises no first-run prompt a headless session
  cannot answer; how long a `setup-token` token lasts; that
  `ANTHROPIC_BASE_URL` with `ANTHROPIC_AUTH_TOKEN` sends every model request
  to the forwarder with the token as a bearer header; which variables move
  opencode's stored login and configuration to a private directory, and
  whether `opencode run` must be given `--standalone` to use it; that an
  imported ChatGPT login works and is refreshed in place; how opencode is
  pointed at a base URL and key for the API-key case.

Threat model for this phase, stated once: the host holds every secret and
is the one machine to harden; with the default key file, anyone who can
read the host user's files can read the store. A session is untrusted and
can read its own environment; any process running as the node's user can
read a session's environment and reach the forwarder, which is the same
trust as that user's shell. Gaia does not scrub process memory. File modes:
state directories 0700, the database and the key file 0600, sockets 0600.

Decisions made in this plan (Human, 2026-11-28):

- **`--profile` stays optional.** Without it a session runs as in Phase 1:
  the node user's environment, nothing injected.
- **A profile session is isolated from the node's own logins.** Its
  environment is the node user's with every known provider credential
  variable removed, and its client gets a private configuration directory
  for the session, so a login already on that machine cannot be picked up.
  The client's user-level settings on the node are not seen either.
- **A profile holds a pool.** A pool is an ordered list of one or more
  credentials of one kind and one provider, for the profile's client. Gaia
  lends the first free one. A login the client refreshes (opencode with
  ChatGPT) is lent to one session at a time; a token that is not refreshed
  (Claude Code) and an API key may serve several sessions at once. When
  none is free the start waits, ten minutes by default, then exits 92 with
  the reason. The credential a session got is recorded. Balancing by usage
  is a later phase.
- **The built-in store is the only backend in this phase**, behind the
  `creds.Backend` interface. The OS keychain backend moves to the release
  phase (OVERVIEW §4) and is a later backend, not a redesign.
- **The store unlocks by itself.** Its key comes from a key file, mode
  0600, owned by the daemon's user, outside the state directory, created
  on first use, so the host is usable after a reboot with no person. A
  passphrase is the opt-in: the host then starts locked until
  `gaia unlock` (ADR-0007 rule 4).
- **Secrets enter by prompt or standard input only**, never as an argument
  or an environment variable, through the `gaia` CLI on any enrolled
  machine. From a node the secret passes through the node daemon in memory
  on its way to the host and is neither logged nor stored there. No secret
  can be read back from anywhere. Who added, rotated or removed what is
  recorded.
- **A subscription is bound to the client it was issued to** (ADR-0003
  rule 1). A token from `claude setup-token` goes only to `claude`; a
  login exported from opencode goes only to `opencode`.
- **Claude Code takes its subscription from the environment; opencode from
  a per-session private directory** (ADR-0003 rule 2).
- **The client refreshes; the host keeps the result** (ADR-0003 rule 8). A
  `setup-token` token is not refreshed: the person replaces it with
  `gaia creds rotate` before it expires, and `gaia creds list` shows the
  expiry given at add. opencode refreshes its login itself during a
  session; when the session ends the node exports it again and returns it
  to the host, which stores it if it changed.
- **A session token lives exactly as long as its session**, works only
  from that session's node, and only for the API-key credential the
  session was lent.
- **Proxy routes are data** (ADR-0005 rule 1). A provider is a row: a
  route name, an upstream base URL, the header that carries the key and
  the shape its usage is read from. Anthropic, OpenAI and OpenAI-compatible
  vendors are rows. Providers that sign requests (Azure, Bedrock) are
  Phase 4.
- **Usage in this phase** is tokens per request for API keys, read from
  responses, and session time per credential for subscriptions. Limits and
  thresholds (OVERVIEW §8) are Phase 3.
- **New commands:** `gaia unlock` and `gaia usage`.
- **Surfaces built:** `claude-code` and `opencode`. `codex` is a later row.
- **One user.** ADR-0003 rule 7 holds trivially until Phase 4; the record
  of who changed a credential names the machine the command ran on.

## Dependencies

- Requires: Phase 1's workstreams complete (they are); `phase-1-gate` stays parked until this phase's gate run
- External, for the gate only: one Claude subscription (two until the Human decided on 2026-11-30 that one is used, with no fake second token), a ChatGPT subscription signed in through opencode, an Anthropic API key and an OpenAI API key with a small budget. Adding them is the Human's; the gate agent uses profile names and never sees a value
- External: two machines on a tailnet, as for Phase 1, with `git` and `metis`, and push access to a test repository. Nodes need `claude` and `opencode` installed and never signed in: a node holds no agent login of its own
- New dependencies: none new to the module graph is expected. `golang.org/x/crypto` (argon2, chacha20poly1305) is already an indirect dependency and becomes direct. A change to that must pass `make licenses` and `make vulncheck` for all six release targets (ADR-0002 rule 3)
- Build: every build, test and release carries the `ts_omit_peerapiserver` tag, as the Makefile and `.goreleaser.yaml` set it
- Local: gate machines are described in `.local/hosts.md`, never committed. No host name, address, login or key appears in code, fixtures, docs or briefs (ADR-0012 rule 7)
- Open advisory f-023 (`internal/supervise/protocol.go`) is not in this phase's scope

---

## Workstream 2.1: Credential and profile model, store and API types

- **Risk:** high
- **Coder:** claude-code/opus-5-5
- **Reviewer:** codex/gpt-6-astra
- **Stage:** credentials

Tasks:
- Add the migration for the credential, profile, pool entry, loan, credential event, session token and usage event tables of OVERVIEW §2.2; a credential row holds a backend name and reference, never a secret
- Implement create, get, list, update and delete for credentials and profiles in the store, refusing to delete a credential a profile's pool names
- Define the kinds (`subscription`, `api_key`) and the surfaces (`claude-code`, `opencode`) as data in `internal/core`, with each surface's argv[0] name, the clients a subscription may be bound to, and whether a client refreshes its login
- Define providers as rows of data: name, proxy route, upstream base URL, the header that carries the key and its usage shape; ship rows for Anthropic, OpenAI and the OpenAI-compatible vendors OpenRouter, Groq and Mistral
- Validate a profile: one surface, a pool of at least one credential in a stated order, all of one kind and one provider, and a subscription only when its client is the surface's
- Define request and response types for `/api/v1/credentials` and `/api/v1/profiles`, metadata only, and the one wire type that carries a secret value between daemons: it encodes its value only through an explicit wire encoder and formats as `[REDACTED]` everywhere else
- Add a registrar interface in `internal/core` that the logging redactor satisfies, so leaves can register secret values without importing `internal/logging`
- Record `gaia creds list -o json` and `gaia profiles list -o json` fixtures, empty and populated

Suggested packages:
- `internal/core`
- `internal/store`
- `testdata/contract/gaia/api-v1`

Acceptance criteria:
- [ ] No column of the new tables can hold a plaintext secret, checked by a test that reads the schema; the session token table stores a hash only
- [ ] A pool that mixes kinds or providers, an empty pool, and a subscription whose client is not the profile's surface are each refused with `invalid_argument`
- [ ] A pool's order round-trips through the store
- [ ] Deleting a credential that a pool names fails and changes nothing
- [ ] The metadata types have no field that can carry a secret, and the fixtures match the encoded types so a shape change fails the build
- [ ] The secret wire type prints `[REDACTED]` under every fmt verb and through `encoding/json`, and yields its value only through the wire encoder
- [ ] The migration applies on a database left by Phase 1 and keeps every session row

---

## Workstream 2.2: Backend interface and the built-in encrypted store

- **Risk:** high
- **Coder:** claude-code/opus-5-5
- **Reviewer:** codex/gpt-6-astra
- **Stage:** credentials
- **Blocked by:** 2.1

Tasks:
- Define `creds.Backend` (get, put, rotate, delete by reference) and a registry of compiled-in backends by name (ADR-0007 rule 3), so the keychain and vault backends of later phases are additions
- Implement the built-in backend on its own table in the host database: each secret sealed with an authenticated cipher under a random data key, with the credential id bound in as associated data
- Wrap the data key with a key from a key source; define the key-source interface with two sources: a key file, the default, and a passphrase through a memory-hard KDF with stored salt and parameters
- Create the key file on first use at mode 0600 in a 0700 directory under the user's configuration directory; refuse one that is group- or world-readable, not owned by the daemon's user, or inside the host state directory
- Model the store as locked or unlocked: every operation on a locked store fails with a typed error and reads nothing
- Register every secret value with the registrar before the value is returned from get or accepted by put
- Support moving between key file and passphrase, and changing the passphrase, by re-wrapping the data key without rewriting the secrets
- Promote the crypto dependency in `go.mod` with the reason in the brief, and run the licence and vulnerability checks for all six targets

Suggested packages:
- `internal/creds`
- `internal/store`
- `go.mod`, `go.sum`

Acceptance criteria:
- [ ] A planted secret put into the store appears in no file under the state directory, checked by reading every file's bytes
- [ ] A store closed and opened again with the same key file reads its secrets with no input from a person; with the key file removed it reports a typed error and reveals nothing
- [ ] A wrong passphrase, a flipped ciphertext bit and a row moved to another credential id each fail to decrypt with a typed error
- [ ] Every operation on a locked store returns the locked error; unlock with the right passphrase makes the same calls succeed
- [ ] A secret fetched from the store is already redacted in a log line written immediately after the fetch
- [ ] A key file with mode 0640, and one inside the state directory, are refused; a created key file is mode 0600
- [ ] The package builds with CGO off for all six targets, and `make licenses` and `make vulncheck` pass

---

## Workstream 2.3: Host credential service, `gaia creds` and unlock

- **Risk:** high
- **Coder:** claude-code/opus-5-5
- **Reviewer:** codex/gpt-6-astra
- **Stage:** credentials
- **Blocked by:** 2.2

Tasks:
- Open the credential store at host start from the key file; with the passphrase option set, start locked
- Implement `gaia unlock`: read the passphrase from a prompt without echo, or from standard input when it is not a terminal; setting a passphrase for the first time asks twice
- Implement the credential API: add, list, rotate and remove, on the local socket and on the tailnet for enrolled nodes; there is no call that returns a secret
- Implement `gaia creds add NAME --kind K --provider P [--client C] [--expires DATE]`, `list [-o json]`, `rotate NAME` and `remove NAME`, reading the secret from a prompt or standard input only
- Forward a credential write from a node's CLI through the node daemon to the host; the node daemon registers the value for redaction before forwarding, holds it only for the request, and writes nothing
- Reject any flag, argument or environment variable that would carry a secret, with a message that says how to pipe it
- Register a secret with the logging redactor as the first act after decoding the request that carries it; never log a request body
- Record a credential event for every add, rotate and remove: time, action, credential name and the machine the command ran on; show them with `gaia creds list --events`
- Keep `gaia service install` free of secrets: the unit names no key, and at most the key file's path
- Document adding, rotating and removing a credential, the key file and the passphrase option in the README

Suggested packages:
- `internal/host`
- `internal/creds`
- `internal/node`
- `internal/service`
- `cmd/gaia`
- `README.md`

Acceptance criteria:
- [ ] `printf SECRET | gaia creds add …` stores the credential, and the planted value is in no log line, API response, process argument list or file other than the encrypted store
- [ ] The same command run on a node's machine stores the credential on the host; the planted value is in no file and no log of the node, and the event names the node
- [ ] No API route and no CLI command returns a secret, checked by a test that walks every route with a stored planted value
- [ ] `gaia creds list -o json` matches its fixture and contains no secret and no backend reference
- [ ] After a host restart with the default key file, a stored credential is readable with no input; with the passphrase option, reads fail with the locked error until `gaia unlock`, and `gaia nodes` and `gaia ls` keep working
- [ ] `gaia creds rotate` replaces the secret, sets `rotated_at`, records an event, and the old value can no longer be fetched
- [ ] The unit written by `gaia service install` contains no secret, checked by a test that plants one in the passphrase and the key file

---

## Workstream 2.4: Profiles, pools and the profile check in `gaia run`

- **Risk:** high
- **Coder:** claude-code/opus-5-5
- **Reviewer:** codex/gpt-6-astra
- **Stage:** credentials
- **Blocked by:** 2.3

Tasks:
- Implement the profile API and `gaia profiles add NAME --surface S --cred NAME… [--env K=V…] [-- default argv…]`, `list [-o json]` and `remove NAME`; the order of `--cred` is the pool's order
- Refuse an env template entry whose name is a provider credential variable; the template is for settings, is shown by `list`, and is not a place for secrets
- Replace the Phase 1 refusal in the host's session start: resolve the profile, check that argv[0]'s base name is the surface's client, and use the profile's default argv when the caller gave none
- Lend a credential at session start: the first in pool order that is free. A credential whose client refreshes it is free only when no live session holds it; any other is always free
- When none is free, wait up to a host setting, ten minutes by default, telling a `--wait` caller on stderr; then fail
- Record the loan with the session and end it when the session reaches a terminal state; a loan held by a `lost` session is ended by `gaia stop` on that session
- Fail with exit 92 and no session row when the profile or its pool's credentials are missing, argv[0] does not match, no credential came free in time, or the store is locked; say which in the `gaia: ` message
- Show the credential a session was lent, by name, in `gaia ls -o json`, and update the fixture
- Update `docs/contracts/launcher-v1.md`: `--profile` is optional, not "optional until Phase 2", and the 92 row names the no-free-credential and unreadable-credential cases
- Leave a session started without `--profile` exactly as in Phase 1

Suggested packages:
- `internal/host`
- `internal/core`
- `internal/store`
- `cmd/gaia`
- `docs/contracts`
- `testdata/contract/gaia/api-v1`
- `README.md`

Acceptance criteria:
- [ ] Each of an unknown profile, a pool whose credentials were removed, a mismatched argv[0] and a locked store exits 92 with its own message and leaves no session row
- [ ] Two concurrent sessions on a pool of two refreshing logins are lent different credentials, in pool order, and each session's record names its own
- [ ] Two concurrent sessions on a pool of one non-refreshing token are both lent it
- [ ] A second session on a pool of one refreshing login waits and starts when the first ends; with the wait set to one second it exits 92 naming the pool, and leaves no session row
- [ ] Loans survive a host restart: a credential lent before it is not lent again while its session is live
- [ ] `gaia run --profile P` with no argv starts the profile's default argv; with no default it exits 98
- [ ] The contract test still produces every reserved exit code, the document and `internal/core` agree, and every Phase 1 session test passes unchanged for sessions without a profile

---

## Workstream 2.5: Subscription injection through the environment (Claude Code)

- **Risk:** high
- **Coder:** claude-code/opus-5-5
- **Reviewer:** codex/gpt-6-astra
- **Stage:** credentials
- **Blocked by:** 2.4

Tasks:
- First, confirm the Claude Code assumptions in this plan's Context against the installed CLI, using a planted fake token, a planted fake local login and a local test upstream, and record what was observed in `docs/agents.md`; if one fails, park the slice for the Human and build nothing on it
- Describe an injection as data: for a surface and a credential kind, the variables to set, which of them are secret, the provider variables to remove, and the variable that names the client's private configuration directory
- At session start on the host, fetch the lent secret, register it for redaction, and send it to the session's node inside the start request using the secret wire type
- On the node, register the value with the node's log redactor before anything else, build the session environment (node user's, provider variables removed, env template, then the injection), and pass it to the supervisor on standard input with the value in the spec's secrets
- Give every profile session a private, empty client configuration directory, mode 0700, in the session's directory on the node; it holds no credential and is removed when the session ends
- Inject only when argv[0]'s base name is the credential's client, checked on the host and again on the node (ADR-0003 rule 1)
- Refuse a profile start on a node whose version predates credentials with exit 96, never by starting it without them
- Extend the fake agent to print its environment, to answer as `claude` when started under that name, and to report which login it would use given a configuration directory
- Keep the in-process node of local-only mode on the same code path

Suggested packages:
- `internal/host`
- `internal/node`
- `internal/core`
- `internal/creds`
- `testdata/fakeagent`
- `docs/`

Acceptance criteria:
- [ ] A fake `claude` started with a subscription profile sees the planted token in its environment; a fake agent under any other name, with the same profile, is refused with 92 and never sees it
- [ ] On a node with a planted local login for the client and provider variables in the daemon's environment, the session uses the lent credential and sees neither
- [ ] After the session, the planted token is found in none of: the node's state directory, the host's and node's logs, the scrollback, any API response, any process argument list; the private configuration directory is gone
- [ ] Restarting the node daemon mid-session leaves the session running, and the new daemon neither holds nor needs the token: no file it reads contains the value
- [ ] A start request for a node one version back exits 96
- [ ] With `claude` installed, the confirmation test shows the fake token, not the planted local login, arriving at the test upstream; with it absent the test is reported as skipped

---

## Workstream 2.6: Subscription injection through a private directory (opencode)

- **Risk:** high
- **Coder:** claude-code/opus-5-5
- **Reviewer:** codex/gpt-6-astra
- **Stage:** credentials
- **Blocked by:** 2.5

Tasks:
- First, confirm the opencode assumptions in this plan's Context against the installed CLI in a throwaway directory, using a planted API-key login and no real account, and record what was observed in `docs/agents.md`; if one fails, park the slice for the Human and build nothing on it
- Treat an exported login as an opaque secret: store what `opencode auth export` printed, register every string value inside it for redaction, and never parse it for meaning
- Before the session, create a 0700 directory for it on memory-backed storage where the OS has one (the user runtime directory on Linux) and under the node's state directory otherwise; run the client's own import with the secret on standard input and the directory in its environment (ADR-0003 rule 2)
- Start the session with that directory as the client's store and configuration, so the node's own opencode login and background service are not used
- After the session, also when a new node daemon finishes it, run the client's export in that directory and return the result to the host over the tailnet, then delete the directory; keep it until the host has acknowledged
- On the host, accept a returned login only from the session's own node and for the credential that session was lent; store it when it differs, keep the previous one, and only then end the loan (ADR-0003 rule 8)
- On node start, delete the directory of every session that has ended and whose return was acknowledged
- Extend the fake agent to answer as `opencode` for `auth import`, `auth export` and `run`, and to rewrite its stored login on cue

Suggested packages:
- `internal/node`
- `internal/host`
- `internal/core`
- `internal/creds`
- `testdata/fakeagent`
- `docs/`

Acceptance criteria:
- [ ] A fake `opencode` started with a subscription profile finds the imported login; the planted value is in no process argument list, log, scrollback or API response
- [ ] On a node with a planted local opencode login, the session uses the lent login and never the local one
- [ ] The session's directory is mode 0700, its files 0600, and it is gone after the session ends and the host has acknowledged the return
- [ ] A login the fake client rewrote during the session is what the host hands to the next session, and the next session is not lent it before the return has arrived
- [ ] A return from another node, or for a credential the session was not lent, is refused and changes nothing
- [ ] Killing the node daemon at each step of import, run and export, then starting it again, ends with the directory removed and the host holding the latest login
- [ ] With `opencode` installed, the confirmation test passes against the real CLI in a throwaway directory; with it absent the test is reported as skipped

---

## Workstream 2.7: Session tokens and the host proxy

- **Risk:** high
- **Coder:** claude-code/opus-5-5
- **Reviewer:** codex/gpt-6-astra
- **Stage:** credentials
- **Blocked by:** 2.4

Tasks:
- Issue a session token at session start when the lent credential is an API key: 256 random bits, a recognisable prefix, stored as a hash with the session id and the credential it may use
- Revoke the token when the session reaches a terminal state, when it is stopped, and when its credential or its profile is removed
- Implement the proxy in `internal/proxy` on `httputil.ReverseProxy`, with its routes built from the provider rows: one upstream per route, the key in the row's header, the base URL overridable per route (ADR-0005 rules 1 and 5)
- Take the token from `x-api-key` or `Authorization`, remove both, and set the row's auth header from the credential fetched for this request (ADR-0005 rule 3, ADR-0007 rule 2)
- Forward request and response bodies byte for byte and flush streamed responses as they arrive (ADR-0005 rule 2)
- Serve the proxy on the host's tailnet listener only, outside `/api/v1`, to a caller that is a registered node and is the token's session's node; serve it in-process to the host's own node
- Answer a missing, unknown or revoked token with 401, and a route that is not the token's credential's provider with 403, without calling the upstream
- Never log a header value or a body; register the token and the key for redaction before use

Suggested packages:
- `internal/proxy`
- `internal/creds`
- `internal/host`
- `internal/store`
- `internal/core`

Acceptance criteria:
- [ ] For the Anthropic row and the OpenAI row, an `httptest` upstream receives the key in that provider's own header (`x-api-key`; `Authorization: Bearer`), never the session token, and every other header and the body unchanged
- [ ] A provider row added in a test, with its own base URL and header, is routed with no change to proxy code
- [ ] A streamed response reaches the client event by event: the test's upstream sends one event, waits, and the client has it before the next is sent
- [ ] A token used after its session ended, from a node other than its session's, or on another provider's route, is refused and the upstream sees no request
- [ ] Removing the credential refuses the very next request of a live session
- [ ] The planted key and the planted token appear in no log line, error body or API response, including when the upstream fails
- [ ] A request whose path tries to leave its route reaches no other upstream, and the proxy endpoint is absent from the local socket's routes and from `/api/v1`

---

## Workstream 2.8: Node forwarder and API-key sessions end to end

- **Risk:** high
- **Coder:** claude-code/opus-5-5
- **Reviewer:** codex/gpt-6-astra
- **Stage:** credentials
- **Blocked by:** 2.5, 2.7

Tasks:
- First, confirm against the installed CLIs, with a planted token and a local test upstream, how Claude Code and opencode are pointed at a base URL and a key; record it in `docs/agents.md`; if one fails, park the slice for the Human
- Implement the node forwarder: a listener on 127.0.0.1 that passes each request to the host proxy over the tailnet, or in-process in local-only mode, and streams the answer back
- Bind the forwarder only on a node that has a live API-key session; keep its port in the node's state directory and bind the same port after a daemon restart, so a running session's base URL stays valid
- Add the API-key injections as data: the base-URL variable for the provider's route and the session token as the key, the token marked secret; the session gets the same isolation as in 2.5
- Send the session token to the node inside the start request as a secret; the node holds it in the supervisor's memory and the session's environment only
- Answer with 503 and a short plain body when the host cannot be reached, and recover without a daemon restart when it returns, within the 30 s bound of the Phase 0 gate
- Refuse to start an API-key session when the forwarder's port cannot be bound, with exit 97 and the reason

Suggested packages:
- `internal/node`
- `internal/host`
- `internal/core`
- `cmd/gaia`
- `testdata/fakeagent`
- `docs/`

Acceptance criteria:
- [ ] A fake agent started with an API-key profile on node B reaches the test upstream through B's forwarder and the host, and the upstream sees the planted key
- [ ] The session's environment holds a 127.0.0.1 base URL and the session token, and no API key; the planted key is in no file on the node and in no request or response the node handles
- [ ] After the node daemon is killed and started again mid-session, the session's next request succeeds on the same base URL
- [ ] With the host stopped the forwarder answers 503; after the host returns the next request succeeds
- [ ] A node with no live API-key session has no TCP listener, and the forwarder never binds anything but 127.0.0.1
- [ ] The same session works in local-only mode with no tailnet code running
- [ ] The session token is in no file under the node's state directory and is redacted in the scrollback when the agent prints its environment

---

## Workstream 2.9: Usage capture and `gaia usage`

- **Risk:** high
- **Coder:** claude-code/opus-5-5
- **Reviewer:** codex/gpt-6-astra
- **Stage:** credentials
- **Blocked by:** 2.7

Tasks:
- Read model and token counts from responses, plain and streamed, by the provider row's usage shape (Anthropic, OpenAI), on a copy of the bytes as they pass, without delaying or altering them (ADR-0005 rule 4)
- Record one usage event per upstream response: session, credential, provider, model, tokens in and out, time; record the event with unknown counts when the response carries none
- Keep recorded fixtures of each shape under `testdata/`, with invented content and no real identifiers
- Derive subscription usage from the loans: sessions and running time per credential
- Implement `/api/v1/usage` and `gaia usage [--since DURATION] [-o json]`, grouped by credential and model, and record its fixture
- Bound what the reader buffers per response, and drop usage, never the response, when a body is malformed

Suggested packages:
- `internal/proxy`
- `internal/store`
- `internal/host`
- `internal/core`
- `cmd/gaia`
- `testdata/`

Acceptance criteria:
- [ ] For each fixture, the recorded tokens equal the fixture's, and the bytes the client received equal the bytes the upstream sent
- [ ] A streamed response is not delayed by usage capture: the event-by-event test of 2.7 still passes with capture on
- [ ] A malformed or truncated body is forwarded unchanged and yields an event with unknown counts
- [ ] A 100 MB streamed response is forwarded with the reader's memory under a fixed bound
- [ ] `gaia usage -o json` matches its fixture and names credentials by label, never by secret or backend reference
- [ ] Two subscriptions of one pool, each lent to one session, show one session each with its own running time

---

## Workstream 2.10: Metis through profiles, documentation and the secret sweep

- **Risk:** high
- **Coder:** claude-code/opus-5-5
- **Reviewer:** codex/gpt-6-astra
- **Stage:** credentials
- **Blocked by:** 2.6, 2.8, 2.9

Tasks:
- Extend the Phase 1 Metis end-to-end test: coder and reviewer on different nodes, each through `gaia run --profile … --wait`, the coder a fake `claude` on a subscription profile and the reviewer a fake `opencode` on a subscription profile, neither signed in on its node
- Add a second run of it with both agents on API-key profiles through the proxy
- Add one sweep test that plants a distinct secret for each of a subscription token, an exported login, an API key, a session token and the store passphrase, adds one of them from a node, runs sessions of every kind, and searches for all five in: host and node logs, scrollback, every API response and `-o json` output, the arguments of every Gaia and child process, generated unit files, the node's state directory, and every host file other than the encrypted store and the key file
- Document profiles and pools for Metis agents in the README, replacing the "must be signed in on each node" text, with both `project.yaml` examples
- Write the credential section of `SECURITY.md`: what the host holds; that with the default key file anyone who can read the host user's files can read the store, and that the passphrase option trades that for a locked start; what a node and a session can read; file modes; what redaction covers and what it cannot; what to do when a credential leaks
- Document provider terms without interpreting them: which credential goes to which client, with links (ADR-0012 rule 8)
- Skip the Metis tests, visibly, when `metis` is not on the path

Suggested packages:
- `internal/metis`
- `cmd/gaia`
- `testdata/`
- `README.md`
- `SECURITY.md`
- `docs/`

Acceptance criteria:
- [ ] `metis auto` completes one slice with coder and reviewer on different nodes through subscription profiles, with no agent login on either node
- [ ] The same slice completes through API-key profiles, and `gaia usage` shows events for both sessions
- [ ] The sweep test finds none of the five planted secrets anywhere it searches, and is proven able to fail: a second test writes one planted secret to a log and the sweep reports it
- [ ] A session's `gaia logs` shows `[REDACTED]` where the agent printed its own token
- [ ] With `metis` absent the tests are reported as skipped and `make verify` passes
- [ ] README, `SECURITY.md` and `docs/` contain no real host name, account or credential, checked against the patterns the repository already tests for

---

## Phase Gate

> This section defines how Phase 2 is validated as a composed system, and
> Phase 1 with it (Human, 2026-11-28). It becomes a `gate` slice
> automatically (phase-2-gate, risk high, blocked by every workstream in
> the phase). The run uses one signed release build, carrying the
> `ts_omit_peerapiserver` tag, on the gate machines. Scenarios marked
> (Phase 1) are the Phase 1 gate's own, with the real-agent scenario
> changed to use credentials from Gaia. The `phase-1-gate` slice was
> removed on 2026-11-29 (Human): this gate is the only one, and its run is
> the evidence for both phases. The launcher contract is marked v1 in this
> gate's change.

Composition scenarios to validate:
- [ ] (Phase 1) On two real machines with no agent signed in on either, `metis auto` on a real repository runs one slice with the coder on one node (Claude Code, subscription profile) and the reviewer on the other (opencode, ChatGPT subscription profile), both through `gaia run --profile … --wait`
- [ ] (Phase 1) Closing the laptop that started a `--detach` session leaves it running; it is visible and followable from a second device
- [ ] (Phase 1) Restarting the node daemon mid-session, and upgrading its binary, loses no output and reports the real exit code
- [ ] (Phase 1) Killing the host mid-session leaves the session running, and its result is recorded when the host returns
- [ ] (Phase 1) `gaia attach` from two machines at once shows one screen
- [ ] (Phase 1) A dirty node checkout and a caller ahead of the remote both fail with 93 and change nothing
- [ ] (Phase 1) Killing every Gaia process at an arbitrary moment leaves each checkout in a state a person can continue by hand
- [ ] (Phase 1) Scrollback, logs and API responses contain none of the test secrets planted in a session's output
- [ ] (Phase 1) Every `-o json` output matches its recorded fixture, and the launcher contract document is marked v1
- [ ] Two concurrent sessions on a profile whose pool holds two subscriptions are each lent a different one, and `gaia ls` and `gaia usage` show which
  - Not run at the gate. Decided by the Human on 2026-11-30: there is one Claude subscription and no fake second token. The evidence for a pool of two is the tests of workstream 2.4
- [ ] A second opencode session on a pool of one ChatGPT login waits while the first runs, says so, and starts when the first ends, with no new sign-in, including after the first ran long enough for its login to be refreshed
- [ ] On a node where the client has a local login of another account, a profile session uses the lent credential and not the local one
- [ ] A real Claude Code session and a real opencode session each complete a prompt through an API-key profile; the provider's key is on neither node, and `gaia usage` shows their tokens
- [ ] After the host machine reboots, with no person present, `gaia run --profile` works: the store opened from its key file
- [ ] With the passphrase option, a restarted host is locked: `gaia run --profile` exits 92 and says so, `gaia unlock` restores it, and no passphrase is in the unit, the journal or the process list
- [ ] A credential added with `gaia creds add` on a node's machine is usable by the next session, is in no file or log of that node, and its event names that node; no command on any machine prints a stored secret
- [ ] Planted test credentials of every kind, on throwaway profiles with a fake agent that prints its environment, appear in none of: logs, scrollback, API responses, process arguments, unit files, the nodes' state directories, and host files other than the encrypted store and the key file
- [ ] `gaia creds rotate` and `gaia creds remove` take effect on the next session on every node, and removing an API key refuses the next request of a session already running
- [ ] A session token copied out of a session is refused from the other node, and from its own node once the session has ended
- [ ] Listening sockets on both machines: Gaia's TCP listeners are on the tailnet interface and 127.0.0.1 only, the forwarder exists only while an API-key session is live, and the only other socket is the tailnet client's WireGuard UDP port
- [ ] A profile whose argv[0] is not its surface's client exits 92 on a real node and injects nothing

Performance / resource checks:
- [ ] (Phase 1) `gaia run --wait` adds under one second to a session's start on a LAN, with a profile
- [ ] (Phase 1) A session producing 10 MB of output streams without loss and without unbounded memory in supervisor, node or host
- [ ] (Phase 1) A session runs for eight hours on a gate machine with the caller disconnected throughout, started with an API-key profile whose token still works at the end
- [ ] The proxy adds under 50 ms to the time to the first byte of a streamed response, median of 20 requests on a LAN, against the same request sent direct
- [ ] Host and node resident memory after proxying 100 MB of streamed responses is within 20 MB of idle, and the figures are recorded in the README
- [ ] After a node or the host returns from an outage, an API-key session's requests succeed again within 30 s
