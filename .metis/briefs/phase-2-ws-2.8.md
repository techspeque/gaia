# phase-2-ws-2.8 — Node forwarder and API-key sessions end to end

- **Type:** feat | **Risk:** high | **Priority:** p2
- **Coder:** claude-code/opus-5-5 | **Date:** 2026-11-29
- **Plan:** .metis/plans/phase-2-plan.md §2.8

## Goal

A session started with an API-key profile gets a 127.0.0.1 base URL on its
node's forwarder and its session token, never the key; the forwarder passes
each request to the host proxy (over the tailnet, or in-process in
local-only mode) and streams the answer back, survives a node daemon
restart on the same port, answers 503 while the host is down and recovers
when it returns.

## Architectural context

- ADR-0003 (a subscription is never proxied; API keys stay on the host),
  ADR-0005 rules 1–3 (routes are data, pass-through, the token is swapped
  on the host), ADR-0008 (a session outlives its daemon); OVERVIEW §3.3
  (API keys never leave the host process; listeners on 127.0.0.1 or the
  tailnet only), §5 boundary 5 (a session reaches Gaia only through the
  127.0.0.1 forwarder, with its token), §6 "Proxy"; plan §2.8 and the plan
  Context ("Assumed, to be confirmed by 2.8": that `ANTHROPIC_BASE_URL`
  with a token sends every model request to the forwarder; how opencode is
  pointed at a base URL and key).
- Consumes from 2.7: `Server.startSession` (returns the issued token),
  `issueSessionToken`, `Server.LocalProxy`, `core.ProxyPrefix` (`/proxy`),
  `TailnetHandler` serving `/proxy/<route>/…` to registered nodes, and the
  proxy's 401/403/503 answers.
- Consumes from 2.5/2.6: `core.Injection`, `core.Injections`,
  `core.SessionRemovedEnvVars`, `core.NodeProfile` and its validation,
  `node.profileEnv`, `LocalSessions.StartSession`, `Manager.ClientDir`,
  `StartSpec.Secrets` (scrollback redaction), the node registrar, and
  `docs/agents.md` case 6 (`ANTHROPIC_AUTH_TOKEN` arrives as a bearer
  header) and the opencode note (`OPENAI_BASE_URL` does not move opencode;
  `provider.<id>.options.baseURL` in `OPENCODE_CONFIG_CONTENT` does).
- `internal/node` never imports `internal/host`; `cmd/gaia` wires the host's
  in-process proxy handler into the local node's forwarder.

Design decisions:

- **Confirmation first** (plan task 1). Before any code, against the
  installed CLIs with a fake token, a throwaway `HOME` holding a planted
  login, the environment built from nothing and a local test upstream on
  127.0.0.1 that records which known value arrived in which header (never
  the value) and answers 401:
  - Claude Code: `claude -p` with a fresh `CLAUDE_CONFIG_DIR`,
    `ANTHROPIC_BASE_URL=http://127.0.0.1:P/anthropic` (a base URL with a
    path) and the token in `ANTHROPIC_AUTH_TOKEN`; expected: every model
    request is `POST /anthropic/v1/messages` with `Authorization: Bearer`
    the token, never the planted login, no `x-api-key`; and the token in
    no file of the configuration directory.
  - opencode: `opencode run --standalone -m openai/<model>` with the four
    `XDG_*` variables private and empty (no login),
    `OPENCODE_CONFIG_CONTENT={"provider":{"openai":{"options":{"baseURL":"http://127.0.0.1:P/openai/v1"}}}}`
    and the token in `OPENAI_API_KEY`; expected: model requests under
    `/openai/v1/` with `Authorization: Bearer` the token, never a planted
    login under `HOME`; and the token in no file under the private
    directories (opencode logs its argument list, not its environment).
  Recorded in `docs/agents.md`. If one fails, the slice is parked for the
  Human and nothing is built on it. Each check is kept as a test
  (`internal/node/apikey_confirm_test.go`), skipped when the CLI is not on
  `PATH`.
- **API-key injections as data** (`internal/core/injection.go`).
  `Injection` gains `Provider` (for an `api_key` row: the provider whose
  route the base URL names), `BaseURLVar` and `BaseURLFormat` (a
  `fmt` format with one `%s`, the forwarder's base URL for the route). Two
  rows, the confirmed ones:
  - `claude-code`, `api_key`, `anthropic`: `SecretVar
    ANTHROPIC_AUTH_TOKEN` (a bearer header, which raises no "use this API
    key?" prompt), `BaseURLVar ANTHROPIC_BASE_URL`, format `%s`,
    `ConfigDirVar CLAUDE_CONFIG_DIR` (the 2.5 isolation).
  - `opencode`, `api_key`, `openai`: `SecretVar OPENAI_API_KEY`,
    `BaseURLVar OPENCODE_CONFIG_CONTENT`, format
    `{"provider":{"openai":{"options":{"baseURL":"%s/v1"}}}}`, the four
    `XDG_*` variables as `StoreDirVars` pointed into the session's private
    client directory (created empty, no import, no export, nothing
    returned), `RunArgs --standalone`: the 2.6 isolation without a login.
  `LookupInjection` keeps its meaning for subscriptions;
  `LookupAPIKeyInjection(surface, provider)` finds an API-key row. A
  base-URL variable a profile session inherits from the node is already
  removed (`SessionRemovedEnvVars`); `OPENCODE_CONFIG_CONTENT` is added to
  the removed variables, since it can point opencode elsewhere.
  Other providers (OpenRouter, Groq, Mistral) and other surface pairs get
  no row: a start with such a profile is refused with exit 92 before a
  credential is lent ("surface S takes no API key of provider P"), never
  started without one.
- **The token in the start request.** `core.NodeProfile` gains `Provider`
  (set exactly for an API-key session). For an API-key loan the host sets
  `Provider`, `SecretVar`, `ConfigDirVar` from the row and `Secret` to the
  session token (`core.NewSecretPayload`); the existing wire type carries
  it (`MarshalWire`; `[REDACTED]` elsewhere). `NodeProfile.validate`
  accepts `Provider` only with its row's variables and refuses `StoreDir`
  with it. `core.APIVersion` becomes 3 and `core.ForwarderAPIVersion = 3`:
  the host refuses an API-key profile start on an older node with exit 96,
  as 2.5 does for profiles, before anything is lent or recorded. The node
  registers the token with its redactor as the request is decoded
  (`registerProfile`, unchanged), holds it only in the spec it sends the
  supervisor on stdin and in the session's environment, and adds it to
  `StartSpec.Secrets`, so the scrollback is redacted. No record field holds
  it.
- **The forwarder** (`internal/node/forwarder.go`). `Forwarder{Dir,
  Upstream http.Handler, Listen, Logger}`: an HTTP server on `127.0.0.1`
  only, serving `/<route>/…` for every `core.Providers` route by passing
  the request, path prefixed with `core.ProxyPrefix`, to `Upstream`
  unchanged (headers, body, query; no header read or logged), flushing as
  it streams. Anything else is 404. `Upstream` is, for a node on the
  tailnet, an `httputil.ReverseProxy` to the host over the node's
  `HostTransport` (`FlushInterval: -1`) whose error answer is 503,
  `text/plain`, `gaia: the host cannot be reached from this node`; for
  local-only mode, the host's in-process proxy handler
  (`Server.LocalProxyFor(identity)`, which resolves the registered node of
  that identity per request, so no tailnet code runs). A request while the
  host is down fails within `DialTimeout` (5 s); the next one dials again,
  so recovery needs no restart and is well inside 30 s.
- **Binding.** The forwarder holds a set of live API-key sessions.
  `Hold(id)` binds when the set is empty and returns the base URL;
  `Release(id)` closes the listener when the set becomes empty. The port
  is kept in `<state>/forwarder.json` (0600, written atomically). A first
  bind tries the kept port, else an ephemeral one, and keeps it. After a
  daemon restart the manager reports its live API-key sessions and each is
  held again on the kept port, so a running session's base URL stays
  valid; that port being taken is logged as an error (those sessions'
  requests fail until it is free) and retried on the next hold. A start
  whose `Hold` fails is refused with reason `start_failed` (exit 97) and
  the reason, before anything is recorded. The node's record of a session
  notes `api_key: true` (no secret) so a new daemon knows; when such a
  session reaches a terminal state the manager calls the release hook.
  A node with no live API-key session has no TCP listener.
- **Host side.** `start` sets the API-key fields after
  `issueSessionToken`; `resolveProfile` (or the first check after it)
  refuses a pool whose surface and provider have no row with 92 and no
  session row. `StartSession` no longer discards the token.
- **Fake agent.** A step `call:BASEVAR:KEYVAR:PATH` posts `{}` to
  `$BASEVAR` + `PATH` with `Authorization: Bearer $KEYVAR` and writes
  `call=STATUS` and the answer's body on one line; under the base name
  `claude`, `-p TEXT` with `ANTHROPIC_BASE_URL` set also makes that call
  to `/v1/messages`.

## Declared file scope

- **owned_paths:**
  - internal/node/
  - internal/core/
  - internal/host/
  - cmd/gaia/
  - testdata/fakeagent/
  - testdata/contract/gaia/api-v1/
  - docs/agents.md
  - docs/contracts/launcher-v1.md
- **read_only_paths:** internal/proxy/, internal/store/, internal/creds/, internal/supervise/, internal/logging/, internal/net/, OVERVIEW.md, .metis/adr/, .metis/plans/phase-2-plan.md

## Definition of Done

- The confirmation against the installed `claude` and `opencode` is
  recorded in `docs/agents.md`, and every assumption above held (else the
  slice is parked and nothing below is built).
- A fake agent started with an API-key profile on a node on the tailnet
  (its host reached through `TailnetHandler` over TLS, as a registered
  node) reaches the test upstream through the node's forwarder and the
  host; the upstream sees the planted key, never the token.
- The session's environment holds a `http://127.0.0.1:PORT/<route>` base
  URL and the session token, no API key and none of the daemon's provider
  variables; the planted key is in no file under the node's state
  directory and in no request or response the forwarder handles.
- After the node daemon (its manager and forwarder) is closed and opened
  again mid-session, the session's next request succeeds on the same base
  URL.
- With the host stopped the forwarder answers 503 with the short plain
  body; after the host returns the next request succeeds, with no daemon
  restart.
- A node with no live API-key session has no TCP listener; the forwarder
  binds 127.0.0.1 only; the listener closes when the last API-key session
  ends.
- The same session works in local-only mode (`gaia host --node`) through
  the in-process proxy, with no tailnet code running.
- The session token is in no file under the node's state directory, and is
  redacted in the scrollback when the agent prints its environment.
- A forwarder port that cannot be bound refuses the start with exit 97 and
  the reason, and records no session; an API-key profile on a node one API
  version back exits 96; a profile whose surface takes no key of its
  provider exits 92 with no session row.
- A subscription session is unchanged and gets no forwarder.
- `metis verify --post` green.

## Test plan

- `internal/node/apikey_confirm_test.go`: the two real-CLI checks above,
  each skipped when its CLI is not on `PATH`.
- `internal/core/injection_test.go`, `nodeapi_test.go`: the API-key rows
  and lookups; `NodeProfile` validation of `Provider` (right variables
  accepted; wrong variable, `StoreDir` with `Provider`, unknown pair
  refused); the token is `[REDACTED]` in JSON and present only through
  `MarshalWire`; `OPENCODE_CONFIG_CONTENT` is a removed variable.
- `internal/node/forwarder_test.go`: binds 127.0.0.1 only; routes map to
  `/proxy/<route>/…` with headers, body and query unchanged; streamed
  answer arrives event by event; 503 plain body when the upstream host is
  closed, success when it returns; hold/release opens and closes the
  listener; the kept port is reused after a new forwarder opens on the
  same directory; a taken port with no live sessions moves to a new one; a
  `Listen` that fails makes `Hold` fail.
- `internal/node/inject_test.go`, `session_test.go`: the API-key
  environment (base URL, token, private client directory, opencode's
  `XDG_*` and `--standalone`, no provider variable from the node); the
  record holds `api_key` and no token; the release hook fires at the end;
  a reopened manager lists the live API-key session; a failed hold is 97
  with nothing recorded.
- `internal/host/proxy_test.go`, `inject_test.go`: the start request for
  an API-key loan carries the token (wire only) and the row's variables;
  an older node is 96; a surface/provider with no row is 92 and no row;
  `LocalProxyFor` serves the node registered with the identity.
- `cmd/gaia/apikey_test.go`: end to end with the real supervisor (this
  binary's `gaia supervise`) and the fake agent as `claude`, composed
  in-process with the same wiring functions `gaia host --node` and
  `gaia node` use, since the proxy's upstream can only be overridden in
  code (no CLI flag until the Phase 4 gateway setting): in local-only mode
  the session reaches an `httptest` upstream with the key through the
  in-process proxy; a node on the tailnet (host `TailnetHandler` over TLS
  with a fake WhoIs, node manager and forwarder) for the forwarder-to-host
  path, the daemon restart and the host-down 503; the token and key are in
  no file under the state directories and the token is redacted in the
  scrollback; no TCP listener before the session and after it ends.

## Out-of-scope touches

None.

## Report

- Confirmation: recorded in `docs/agents.md` (commit 7f66076, run by hand
  outside the coder session); every assumption held. Kept as
  `internal/node/apikey_confirm_test.go`, skipped without the CLI. The
  coder session did not run either CLI itself.
- `internal/node/remote.go`'s existing `Forwarder` function (local socket
  to host) is renamed `SocketForwarder`, so the brief's `Forwarder` type
  can take the name; its callers and tests follow (all in owned paths).
- `core.APIVersion` 3 means a default host now registers v2 and v3 nodes
  only (N and N-1, OVERVIEW §8): the v1 profile test pins its host at v2;
  `testdata/contract/gaia/api-v1/nodes.json` and the CLI version test
  follow the new number.
- `LookupInjection(surface, KindAPIKey)` returns nothing; API-key rows are
  found only with `LookupAPIKeyInjection`. `DirectoryForm` now also
  requires no `SecretVar` (the opencode API-key row has store directories
  and a variable).
- The forwarder's hold set is driven through `ManagerConfig.APIKeys`
  (`Rehold` on open for each live API-key record, `Release` at a session's
  terminal state); `LocalSessions.Forwarder` holds at start and releases
  only a start that recorded nothing. `StartSpec.ClientSubdirs` creates
  opencode's four `XDG_*` directories empty in the client directory.
