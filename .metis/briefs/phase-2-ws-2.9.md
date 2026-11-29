# phase-2-ws-2.9 — Usage capture and `gaia usage`

- **Type:** feat | **Risk:** high | **Priority:** p2
- **Coder:** claude-code/opus-5-5 | **Date:** 2026-11-29
- **Plan:** .metis/plans/phase-2-plan.md §2.9

## Goal

Read the model and token counts of every API-key response the proxy
forwards, plain and streamed, from a bounded copy of its bytes and without
delaying or altering them, record one usage event per upstream response,
derive subscription usage from the loans, and serve both, grouped by
credential and model, at `/api/v1/usage` and `gaia usage [--since D] [-o
json]`.

## Architectural context

- ADR-0005 rule 4 (usage is read from a copy as the bytes pass, never
  delaying or altering them); ADR-0003 (subscription traffic never passes
  Gaia: its usage is loans only); OVERVIEW §2.2 `UsageEvent`, §6 `gaia
  usage` and "every list command supports `-o json`"; plan §2.9 and the
  plan Context's "usage in this phase".
- Consumes from 2.1: `core.Provider.Usage` (`core.UsageAnthropic`,
  `core.UsageOpenAI`), the `usage_events` table of migration 0005 (no
  migration is added), `loans`, `credential_events`.
- Consumes from 2.7: `proxy.New`, `proxy.Authorizer`, `Server.Authorize`,
  the proxy's `httputil.ReverseProxy` per route with `FlushInterval: -1`.
- Consumes from 2.4: `store.SessionLoans` (loans with credential name).
- `internal/proxy` stays a leaf: it imports `core` only for this work and
  never `store` or `host`. The host records through an interface the
  proxy calls.

Design decisions:

- **Grant.** `proxy.Authorizer.Authorize` returns `proxy.Grant{Key
  core.Secret; Session core.SessionID; Credential core.CredentialID}`
  instead of the bare key, so the proxy knows whom an event belongs to.
  `Server.Authorize` fills it from the token row. The 2.7 fakes change
  with it; no behaviour of 2.7 changes.
- **Capture** (`internal/proxy/usage.go`). `proxy.Options` gains `Usage
  UsageRecorder` (nil: no capture) and `Now func() time.Time`. With a
  recorder, the route's `ModifyResponse` wraps the upstream response body
  in a reader that hands each chunk to a parser after it is read and
  before it is returned: the bytes the client gets are the same slice,
  unchanged, and the flush after each write is untouched. On the body's
  `Close` (ReverseProxy always closes it) exactly one
  `proxy.UsageEvent{Session, Credential, Provider, Model, TokensIn,
  TokensOut *int64, At}` is passed to `RecordUsage`. An upstream that does
  not answer (the 502 path) gives no event: it sent no response.
- **Parsing by shape.** `text/event-stream` is parsed incrementally as
  SSE: each event's `data:` lines are joined (at most 1 MiB per event; a
  longer event is skipped) and decoded as JSON. Anything else is buffered
  up to 4 MiB and decoded as one JSON document at the end; past 4 MiB the
  buffer is dropped and counts are unknown. A `Content-Encoding` of
  `gzip` or `deflate` is buffered compressed (4 MiB) and inflated at the
  end, at most 4 MiB, then parsed as either form; any other encoding is
  unknown counts. Memory per response is thus bounded by a fixed size
  whatever the body's length.
  - Anthropic: plain — `model`, `usage.input_tokens` +
    `cache_creation_input_tokens` + `cache_read_input_tokens` (tokens in),
    `usage.output_tokens`. Stream — `message_start` gives `message.model`
    and the input counts, `message_delta` the cumulative `usage` (its
    output count wins; input counts it carries replace message_start's),
    `message_stop` completes it.
  - OpenAI (and the OpenAI-compatible rows): plain — `model`,
    `usage.prompt_tokens`/`completion_tokens` (Chat Completions) or
    `usage.input_tokens`/`output_tokens` (Responses). Stream — every chunk's
    `model` and non-null `usage`, or `response.model`/`response.usage` of a
    Responses event; `data: [DONE]` or a `response.completed` event
    completes it.
- **Unknown counts.** Counts are recorded only when the body was read to
  its end with no error and parsed completely (a plain document decoded
  whole, a stream reached its completing event). A malformed, truncated,
  oversized or undecodable body, a client that went away mid-body, an
  error response with no usage: the event is still recorded, with
  `tokens_in`/`tokens_out` NULL; the model is kept when it was read.
  Capture never fails or changes the response.
- **Store** (`internal/store/usage.go`). `CreateUsageEvent(ctx,
  UsageEvent)`; `UsageTotals(ctx, since)` grouped by credential id,
  provider and model: requests, the sum of known tokens in and out, and
  the count of requests with unknown counts. Loans come from the existing
  `SessionLoans`.
- **Host** (`internal/host/usage.go`). `Server` implements
  `proxy.UsageRecorder` (a failed write is logged with the session id,
  never a body or header). `Server.Usage(ctx, since)` builds
  `core.UsageResponse`: one entry per credential that has events or loans
  in the window, named by its name (label) from the credentials table, or,
  for a removed credential, by the name its last credential event
  recorded, with `removed: true`; never a backend, backend ref or secret.
  Per credential: `sessions` (loans overlapping the window) and
  `running_seconds` (each loan's overlap with the window, a live loan up
  to now), and per model the request count, tokens in and out and
  unknown-count requests. `GET /api/v1/usage[?since=DURATION]` on the
  socket and, for enrolled nodes, the tailnet (as `creds list`).
- **API shape** (`internal/core/usage.go`): `UsagePath`,
  `ParseUsageSince` (a Go duration or `Nd` days, positive),
  `UsageResponse{Since *time.Time; Until time.Time; Credentials
  []CredentialUsage}`, `CredentialUsage{CredentialID, Credential, Kind,
  Provider, Removed, Sessions, RunningSeconds, Models []ModelUsage}`,
  `ModelUsage{Model, Requests, TokensIn, TokensOut, UnknownRequests}`.
  Credentials ordered by name then id, models by name. Recorded in
  `testdata/contract/gaia/api-v1/usage.json`.
- **CLI** (`cmd/gaia/cli/usage.go`): `gaia usage [--since DURATION] [-o
  text|json]`; text is a table, one row per credential and model.
  Listed in `cmd/gaia/main.go`'s usage text and dispatch.

## Declared file scope

- **owned_paths:**
  - internal/proxy/
  - internal/store/usage.go
  - internal/store/usage_test.go
  - internal/core/usage.go
  - internal/core/usage_test.go
  - internal/host/host.go
  - internal/host/proxy.go
  - internal/host/proxy_test.go
  - internal/host/usage.go
  - internal/host/usage_test.go
  - cmd/gaia/cli/usage.go
  - cmd/gaia/cli/usage_test.go
  - cmd/gaia/main.go
  - testdata/usage/
  - testdata/contract/gaia/api-v1/usage.json
  - testdata/contract/README.md
- **read_only_paths:** internal/store/ (other files), internal/store/migrations/, internal/creds/, internal/node/, internal/core/ (other files), cmd/gaia/cli/ (other files), OVERVIEW.md, .metis/adr/, .metis/plans/phase-2-plan.md

## Definition of Done

- For each recorded fixture under `testdata/usage/` (Anthropic message
  and stream, OpenAI chat completion and stream, OpenAI responses and
  stream), through the proxy, the recorded model and tokens equal the
  fixture's, and the bytes the client received equal the bytes the
  upstream sent.
- `TestStreamsEventByEvent` of 2.7 passes with capture on.
- A malformed body, a truncated plain body, a stream cut before its
  completing event, and an unknown encoding are forwarded unchanged and
  each yields exactly one event with unknown counts.
- A 100 MB streamed response and a 100 MB plain response are forwarded
  whole while the capture's buffered bytes never exceed its fixed bound.
- `gaia usage -o json` matches `usage.json` byte for byte; the host's
  answer names credentials by name and holds no backend reference or
  secret.
- Two subscriptions of one pool, each lent to one session, show one
  session each with its own running time; `--since` narrows events and
  loan time to the window.
- An API-key session's requests through the host proxy are recorded with
  its session and credential.
- `metis verify --post` green.

## Test plan

- `internal/proxy/usage_test.go`: per fixture, end to end through
  `proxy.New` with a recording `UsageRecorder` and an `httptest` upstream
  (bytes equal, counts equal); chunked delivery one byte at a time gives
  the same counts; malformed, truncated, cut stream, unknown encoding,
  oversized plain body, error status → unknown counts, body unchanged;
  gzip plain body counted; 100 MB SSE and 100 MB plain with the capture's
  peak buffer under the bound; no event on upstream down; event carries
  the grant's session and credential.
- `internal/proxy/proxy_test.go`: the event-by-event test also with a
  recorder; fakes return a `Grant`.
- `internal/store/usage_test.go`: insert and totals per credential and
  model, NULL counts as unknown, `since` filter, invalid event refused.
- `internal/core/usage_test.go`: `usage.json` round-trips byte for byte;
  `ParseUsageSince` accepts and refuses.
- `internal/host/usage_test.go`: two subscriptions of one pool lent to two
  sessions show one session each with their running times; `since`
  narrows; an API-key session's proxied requests are recorded with its
  session and credential and appear by model; a removed credential is
  named by its last name; the HTTP answer holds no backend ref or planted
  secret; an unenrolled tailnet peer is refused.
- `cmd/gaia/cli/usage_test.go`: the JSON writer reproduces `usage.json`;
  text table; `--since` and `-o` validation; the request carries `since`.

## Out-of-scope touches

None.

## Report

- Added: `internal/proxy/usage.go` (`UsageEvent`, `UsageRecorder`,
  `MaxUsageBody`, `MaxUsageEvent`, the capture on `ModifyResponse`, the
  incremental SSE parser, the Anthropic and OpenAI readers);
  `internal/store/usage.go` (`UsageEvent`, `CreateUsageEvent`,
  `UsageTotal`, `UsageTotals`); `internal/core/usage.go` (`UsagePath`,
  `UsageSinceParam`, `ParseUsageSince`, `UsageResponse`,
  `CredentialUsage`, `ModelUsage`); `internal/host/usage.go`
  (`RecordUsage`, `Usage`, `GET /api/v1/usage`); `cmd/gaia/cli/usage.go`
  (`gaia usage`, `Client.Usage`); `testdata/usage/` (six response
  fixtures and their expected counts); `testdata/contract/gaia/api-v1/usage.json`.
- Changed: `proxy.Authorizer.Authorize` returns `proxy.Grant` (key,
  session, credential); `proxy.Options.Usage`, `Now`;
  `host.Server.Authorize` fills the grant (`authorizeKey` holds the
  unchanged 2.7 check); `host.New` passes the server as the recorder;
  `patterns` adds the usage route; `cmd/gaia/main.go` dispatch and usage
  text; `testdata/contract/README.md` row.
- Tests: as in the test plan. `TestStreamsEventByEvent` runs with capture
  off and on. `TestUsageBoundedMemory` sends 100 MB SSE and 100 MB plain
  through the proxy: bytes equal by SHA-256, capture peak ≤ its bound.
- Checks: `go test -race -count=1 -tags ts_omit_peerapiserver
  ./internal/proxy/ ./internal/store/ ./internal/core/ ./internal/host/
  ./cmd/gaia/cli/` passes.
- Decisions: the event is recorded synchronously on the body's Close,
  after every byte has been written and flushed to the client, so tests
  are deterministic and no goroutine outlives the request. Counts are
  kept only for a complete body; a stream needs its completing event
  (`message_stop`, `[DONE]`, `response.completed`). Anthropic tokens in
  include both cache counts. A removed credential is named by its last
  credential event and has kind ""; with neither events nor a row its id
  is the name. The built-in store's backend reference is the credential
  id, already public in `gaia creds list`; the host test checks for a
  reference only when it differs, and for the word "backend" always.
  `Client.Fail` maps a host's 403 to exit 99, as for other commands.
