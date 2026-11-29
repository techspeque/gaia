# phase-2-ws-2.7 — Session tokens and the host proxy

- **Type:** feat | **Risk:** high | **Priority:** p2
- **Coder:** claude-code/opus-5-5 | **Date:** 2026-11-29
- **Plan:** .metis/plans/phase-2-plan.md §2.7

## Goal

Issue a session token when a session is lent an API key, revoke it when
the session ends, is stopped, or loses its profile or credential, and serve
a pass-through proxy on the host's tailnet listener (and in-process for the
host's own node) that swaps a valid token for the key of the token's
credential and forwards the request and the streamed answer unchanged.

## Architectural context

- ADR-0005 rules 1, 2, 3, 5 (routes are data, byte-for-byte, the token is
  stripped and the provider's header set from the store, base URL per
  route); ADR-0007 rule 2 (the key is fetched for the request); ADR-0003
  (subscriptions are never proxied); OVERVIEW §3.3 (API keys never leave
  the host process), §5 boundary 5; plan §2.7 and the plan Context's
  "a session token lives exactly as long as its session".
- Consumes from 2.1: `core.Provider` rows (`Name`, `Route`, `Upstream`,
  `KeyHeader`, `KeyPrefix`) and `core.Providers`; the `session_tokens`
  table of migration 0005 (hash only, `revoked_at`, `expires_at`; no
  migration is added); `core.SecretRegistrar`, `core.Secret`.
- Consumes from 2.2/2.3: `creds.Builtin.Get` (registers the value),
  `Server.openForWrite`, `credMu`, `Server.register`.
- Consumes from 2.4: loans (`store.CreateSessionWithLoan`, `endLoan`,
  `SetSessionExit`), `Server.StartSession`, `StopSession`, `releaseLoan`.
- `internal/proxy` is a leaf: it imports `core` (and may import `creds`);
  it never imports `store` or `host`. The host owns policy (who may use a
  token) behind an interface the proxy calls.

Design decisions:

- **Token.** `proxy.NewToken()` returns `gaia_st_` followed by the
  unpadded base64url of 32 bytes from `crypto/rand` (256 bits), as a
  `core.Secret`. `proxy.HashToken` is SHA-256 of the whole string;
  `proxy.WellFormed` checks prefix and length, so a malformed value is
  refused before any lookup.
- **Store.** New `internal/store/session_token.go`:
  `CreateSessionToken(ctx, SessionToken)` (hash, session id, credential
  id, created_at; expires_at NULL: the token lives as long as its session),
  `SessionTokenByHash(ctx, [32]byte)` (the token row joined with its
  session's node id and state; `core.CodeNotFound` when absent),
  `RevokeSessionTokens(ctx, sessionID, at)`. Revocation also happens inside
  the transactions that end a session's use of a credential:
  `SetSessionExit` and `EndLoan` revoke the session's tokens,
  `DeleteCredential` revokes the credential's tokens, `DeleteProfile`
  revokes the tokens of every session started with the profile's name.
- **Issue at start.** `Server.StartSession` becomes a wrapper over
  `startSession`, which returns the session and the issued token. After
  the loan and `nodeProfile`, and before the node is asked, a session lent
  an `api_key` credential is issued a token: generated, registered with the
  registrar, stored as its hash. A failure ends the session failed (its
  loan and token with it) and nothing reaches the node. Delivering the
  token to the node in the start request is 2.8's ("Send the session token
  to the node inside the start request as a secret"); `StartSession`
  discards it until then. A subscription loan gets no token.
- **Revocation on stop.** A stop that ends the session revokes through
  `SetSessionExit`; a stop of a lost session whose node cannot be reached
  revokes through `EndLoan` (`releaseLoan`).
- **Proxy** (`internal/proxy/proxy.go`). `proxy.Route{Provider
  core.Provider; Upstream *url.URL}`; `proxy.Routes(providers,
  upstreams map[string]string)` builds them, a provider's base URL
  replaced by `upstreams[name]` when set (ADR-0005 rule 5), refusing an
  unparsable or non-http(s) URL, a duplicate route and a route that is not
  one plain segment; `proxy.DefaultRoutes()` is `core.Providers` unchanged.
  `proxy.New(Options{Prefix, Routes, Auth, Transport, Logger, Registrar})`
  is an `http.Handler` with one `httputil.ReverseProxy` per route
  (`Rewrite`, `FlushInterval: -1`). Per request, before any upstream call:
  1. the path must be `Prefix + Route + rest`; a raw path holding `%2f`,
     `%5c`, `\`, or a `.`/`..`/empty segment is 400 `invalid_argument`, an
     unknown route 404;
  2. the token comes from `x-api-key` or `Authorization: Bearer`; none, or
     two different values, is 401;
  3. `Auth.Authorize(r, token, providerName)` returns the key or a
     `*core.Error`, written with its status (401, 403, 503); its message
     never holds a header value;
  4. the token and key are registered with the registrar;
  5. `Rewrite`: URL = the route's upstream with `rest` appended to its
     path and the query kept, Host the upstream's; `x-api-key` and
     `Authorization` removed; the row's `KeyHeader` set to `KeyPrefix +
     key`. Every other header and the body pass as sent (ReverseProxy
     removes only hop-by-hop and `Forwarded`/`X-Forwarded-*` headers).
  The default transport is `http.DefaultTransport` cloned with
  `DisableCompression`, so `Accept-Encoding` and the response bytes pass
  unchanged. An upstream failure is 502 with a fixed message; logs carry
  route, method, status and the transport error, never a header or body.
- **Host policy** (`internal/host/proxy.go`): `Server` implements
  `proxy.Authorizer`. The caller is the registered node of the tailnet
  peer (`findByIdentity`), or, for `LocalProxy(nodeID)` (the in-process
  handler for the host's own node, wired by 2.8), that node. Checks, in
  order: well-formed and stored token, not revoked, not expired, session
  not terminal, else 401 `unauthorized` ("session token missing, unknown or
  revoked"); caller not a registered node or not the session's node, 403;
  the token's credential row gone, 401; the credential not an API key or
  not the route's provider, 403; store locked or unreadable, 503
  `unavailable`. Then the key is fetched with `Builtin.Get` for this
  request and registered.
- **Mounting.** `core.ProxyPrefix = "/proxy"`, outside `/api/v1`.
  `TailnetHandler` sends paths under `/proxy/` to the proxy after the same
  WhoIs and allowlist check; the socket handler and the `/api/v1` mux have
  no proxy route (the socket answers 404). `host.Options` gains
  `ProxyRoutes []proxy.Route` (nil: `proxy.DefaultRoutes()`) and
  `ProxyTransport http.RoundTripper` (nil: the proxy default). No CLI flag:
  the gateway setting is Phase 4.

## Declared file scope

- **owned_paths:**
  - internal/proxy/
  - internal/store/session_token.go
  - internal/store/session_token_test.go
  - internal/store/session.go
  - internal/store/loan.go
  - internal/store/credential.go
  - internal/store/profile.go
  - internal/core/api.go
  - internal/host/host.go
  - internal/host/session.go
  - internal/host/proxy.go
  - internal/host/proxy_test.go
- **read_only_paths:** internal/creds/, internal/node/, internal/logging/, internal/store/migrations/, internal/core/credential.go, OVERVIEW.md, .metis/adr/, .metis/plans/phase-2-plan.md

## Definition of Done

- For the Anthropic and the OpenAI rows, an `httptest` upstream receives
  the key in the provider's header (`x-api-key: KEY`; `Authorization:
  Bearer KEY`), never the session token, and every other header sent and
  the body byte for byte.
- A provider row made in a test, with its own base URL, route and header,
  is routed by `proxy.New` with no change to proxy code; a base-URL
  override from `proxy.Routes` is used.
- A streamed response reaches the client event by event: the upstream
  sends one event and blocks until the client has read it.
- A token whose session ended, a token used from another node, a token on
  another provider's route, a revoked token, a malformed or missing token
  are each refused (401 or 403 as above) and the upstream sees no request.
- Removing the profile, then the credential, of a live session refuses its
  very next request; removing the profile alone does too.
- The planted key and token appear in no host log line, error body or API
  response, including when the upstream is down.
- A path that tries to leave its route (dot segments, encoded slashes)
  reaches no upstream; the socket handler and `/api/v1` have no proxy
  route.
- The token table holds only the hash; a session lent a subscription gets
  no token.
- `metis verify --post` green.

## Test plan

- `internal/proxy/proxy_test.go` (fake authorizer, `httptest` upstreams):
  Anthropic and OpenAI header swap with headers and body unchanged
  (including a binary body and `Accept-Encoding`); a test-only row;
  `Routes` overrides and refusals; SSE event by event; refused requests
  (no token, two tokens, authorizer 401/403/503) reach no upstream; path
  escapes (`..`, `.`, `%2f`, `%2F`, `%5c`, unknown route) reach no
  upstream; upstream down is 502 with no key or token in the body or log;
  query string kept; upstream base path (`/api`) joined.
- `internal/proxy/token_test.go`: format, length, uniqueness,
  `WellFormed`, hash.
- `internal/store/session_token_test.go`: create and look up by hash;
  `SetSessionExit`, `EndLoan`, `DeleteCredential`, `DeleteProfile` and
  `RevokeSessionTokens` revoke; the hash column refuses anything but 32
  bytes.
- `internal/host/proxy_test.go` (real store and built-in store, fake node
  router, `fakeWhoIs`): an API-key profile session's token, sent through
  `TailnetHandler` from its node, reaches the upstream with the key; the
  same token from another registered node 403, from an unregistered peer
  403; on the other provider's route 403; after the session ends 401;
  after a stop 401; after stop of a lost unreachable session 401; after the
  profile and credential are removed 401; a subscription session has no
  token; the locked store 503; `LocalProxy` serves the host's own node;
  the socket handler answers 404 for `/proxy/...` and every pattern of both
  muxes is outside `/proxy`; the planted key and token are in no log, error
  body or API response, upstream down included.

## Out-of-scope touches

None.

## Report

- Added: `internal/proxy/token.go` (`NewToken`, `WellFormed`,
  `HashToken`, `TokenPrefix`); `internal/proxy/proxy.go` (`Route`,
  `Routes`, `DefaultRoutes`, `Authorizer`, `Options`, `New`, path check,
  token extraction, header swap on `httputil.ReverseProxy`);
  `internal/store/session_token.go` (`SessionToken`, `TokenGrant`,
  `CreateSessionToken`, `SessionTokenByHash`, `RevokeSessionTokens`);
  `internal/host/proxy.go` (`Authorize`, `proxyCaller`, `LocalProxy`,
  `issueSessionToken`); `core.ProxyPrefix`.
- Changed: `store.SetSessionExit` and `store.EndLoan` revoke the session's
  tokens in their transaction; `store.DeleteCredential` revokes the
  credential's; `store.DeleteProfile` (now a transaction) revokes those of
  sessions started with the profile's name. `host.Options.ProxyRoutes`,
  `ProxyTransport`; `TailnetHandler` serves `/proxy/…` after the WhoIs
  and allowlist check; `StartSession` issues a token for an API-key loan
  before the node is asked (`startSession` returns it; delivery is 2.8).
- Tests: `internal/proxy/proxy_test.go`, `token_test.go`,
  `internal/store/session_token_test.go`, `internal/host/proxy_test.go`
  as in the test plan.
- Checks: `go test -race -count=2 -tags ts_omit_peerapiserver
  ./internal/proxy/ ./internal/store/ ./internal/host/` passes.
- Decisions: the store revokes on credential and profile removal with
  `time.Now()` inside the call, so the callers in `internal/host/creds.go`
  and `profiles.go` (not owned) are unchanged. The session-row-count check
  for a subscription start was dropped from the host test (no store reader
  for it); the store test covers the hash-only column and the host test
  that no token is issued.
