# phase-2-ws-2.1 — Credential and profile model, store and API types

- **Type:** feat | **Risk:** high | **Priority:** p2
- **Coder:** claude-code/opus-5-5 | **Date:** 2026-11-28
- **Plan:** .metis/plans/phase-2-plan.md §2.1

## Goal

Lay down the credential and profile model that every later Phase 2
workstream builds on: the schema for credentials, profiles, pools, loans,
credential events, session tokens and usage events (no column able to hold
a secret), store CRUD for credentials and profiles, kinds, surfaces and
providers as data in `internal/core`, profile validation, the
`/api/v1/credentials` and `/api/v1/profiles` wire types, the one wire type
that carries a secret between daemons, and a secret registrar interface.

## Architectural context

- ADR-0003 rules 1, 5, 8; ADR-0005 rule 1; ADR-0006; ADR-0007 rules 1, 3;
  OVERVIEW §2.2 (entities), §2.3 (core is pure, leaves import only core),
  §3.3 (no secret in an API response).
- Consumes: `core.Secret`, `core.Error` codes, the id scheme of
  `internal/core/id.go`, `ValidArgv`, the store's migration runner,
  `isUniqueViolation`, and `logging.Redactor.Register(core.Secret)`.

Design decisions:

- **Ids.** `core.CredentialID` (`cred_…`) and `core.ProfileID` (`prof_…`)
  follow the node and session id scheme; the caller supplies the random
  bytes.
- **Names.** Credential and profile names have the node name's form (a DNS
  label), so they need no escaping in a path. `ValidNodeName` keeps its
  messages; the check is shared.
- **Kinds:** `subscription`, `api_key`.
- **Surfaces as data** (`core.Surfaces`): `claude-code` (client `claude`,
  holds subscriptions of provider `anthropic`, does not refresh) and
  `opencode` (client `opencode`, holds subscriptions of `openai`, refreshes
  its login). `SubscriptionClients(provider)` derives the clients a
  subscription of a provider may be bound to.
- **Providers as data** (`core.Providers`): name, route, upstream base URL,
  key header, key prefix, usage shape. Rows: `anthropic`
  (`https://api.anthropic.com`, `x-api-key`, shape `anthropic`), `openai`
  (`https://api.openai.com`), `openrouter` (`https://openrouter.ai/api`),
  `groq` (`https://api.groq.com/openai`), `mistral`
  (`https://api.mistral.ai`); the last four `Authorization: Bearer`, shape
  `openai`. Each upstream is the base under which the provider's `/v1/…`
  paths live; the route is `/<name>`. A subscription credential's provider
  is one of these names too.
- **Credential metadata:** name, kind, provider, client (the client a
  subscription is bound to; empty for an API key), optional expiry, created
  and rotated times. A subscription needs a client from
  `SubscriptionClients(provider)`; an API key must not name one. The store
  row adds backend name and backend reference; the API type has neither.
- **Profile:** name, surface, pool (credential names in order in the API,
  ids in the store), default argv (may be empty), env template (a JSON
  object). Validation (`core.ValidateProfile`, given the pool's resolved
  credentials in order): known surface, at least one credential, no
  duplicate, all of one kind and one provider, and every subscription bound
  to the surface's client. Each failure is `invalid_argument`. Refusing env
  names that are credential variables is 2.4's.
- **Secret wire type:** `core.SecretPayload` wraps a `core.Secret`. Every fmt
  verb, `MarshalJSON` and `MarshalText` give `[REDACTED]`; `UnmarshalJSON`
  reads the value (and refuses the literal `[REDACTED]`, so a redacted
  encoding is never stored as a secret). Its value is encoded only by
  `MarshalWire`, which the request types carrying it
  (`AddCredentialRequest`, `RotateCredentialRequest`) also implement
  (`core.WireMarshaler`). In-process code gets the `core.Secret` with
  `Payload.Secret()`.
- **Registrar:** `core.SecretRegistrar` (`Register(core.Secret)`);
  `logging.Redactor` gets a compile-time assertion that it satisfies it.
- **Schema (migration 0005):** `credentials` (backend, backend_ref; a
  CHECK ties client to kind), `profiles`, `pool_entries` (position-ordered,
  FK to profiles ON DELETE CASCADE and to credentials ON DELETE RESTRICT),
  `loans` (one per session, FK to sessions), `session_tokens` (`token_hash`
  a 32-byte BLOB, CHECKed; the token itself is longer than 32 bytes, so the
  column cannot hold it), `usage_events`, `credential_events`. Loans,
  tokens, usage and events name a credential by id without a foreign key:
  history outlives a removed credential, as sessions outlive a node. The
  `sessions` table is not touched.
- **Delete refused:** `DeleteCredential` on a credential a pool names is
  `conflict`, naming the profiles, in a transaction that changes nothing;
  the foreign key is the backstop.
- **Update:** `UpdateCredential` changes name, backend, backend reference,
  expiry and rotated time; kind, provider and client are fixed once made
  (`invalid_argument`), since pools were validated against them.
  `UpdateProfile` replaces surface, pool, argv and env and is validated
  again.
- **Fixtures:** `credentials.json`, `credentials-empty.json`,
  `profiles.json`, `profiles-empty.json` in `testdata/contract/gaia/api-v1`,
  written from the types (the CLI writers land in 2.3 and 2.4), checked
  byte for byte as the sessions fixtures are.

## Declared file scope

- **owned_paths:** internal/core/, internal/store/, internal/logging/logging.go, testdata/contract/gaia/api-v1/, testdata/contract/README.md
- **read_only_paths:** internal/host/, internal/node/, cmd/gaia/, OVERVIEW.md, .metis/adr/, .metis/plans/phase-2-plan.md

Scope note: `internal/logging/logging.go` gets one line, the assertion that
the redactor satisfies the registrar (plan task "that the logging redactor
satisfies").

## Definition of Done

- Migration 0005 applies on a fresh database and on one at version 4 with
  sessions in it; every session row is kept.
- A schema test fixes the columns of every new table, rejects any column
  named like a secret except `token_hash`, and shows `token_hash` holds
  only a 32-byte BLOB (a text token and a 33-byte blob are refused).
- Store create, get (by id and name), list, update and delete for
  credentials and profiles; duplicate names are `conflict`; missing rows
  `not_found`; a pool's order round-trips; deleting a pooled credential is
  `conflict` and changes nothing.
- A mixed-kind pool, a mixed-provider pool, an empty pool and a
  subscription bound to another client are each refused with
  `invalid_argument`, in `core` and through the store.
- Surfaces and providers exist as data with the rows above.
- Metadata types have no field able to carry a secret (a test fixes their
  fields), and the four fixtures round-trip byte for byte.
- `SecretPayload` prints `[REDACTED]` under every fmt verb and through
  `encoding/json`, alone and inside the request types; `MarshalWire` yields
  the value and decodes back to it.
- `logging.Redactor` satisfies `core.SecretRegistrar`.
- `internal/core` still imports no I/O package.
- `metis verify --post` green.

## Test plan

- `internal/core/credential_test.go`: kinds, surfaces and providers tables
  (unique names, routes, every subscription provider a known provider,
  `SubscriptionClients`); `ValidCredentialName`; `AddCredentialRequest` and
  `AddProfileRequest` validation; `ValidateProfile` for each refused pool
  and the accepted ones; metadata type field allowlist; fixture round trip
  and populated-fixture consistency; paths.
- `internal/core/secretwire_test.go`: `SecretPayload` under every verb and
  container (as `secret_test.go`), JSON and text encodings, the request
  types encoded with `encoding/json` and with `MarshalWire`, decode of the
  wire form, refusal of `[REDACTED]` and of a non-string.
- `internal/core/id_test.go`: credential and profile ids round-trip and
  refuse other prefixes.
- `internal/store/credential_test.go`: credential and profile CRUD,
  conflicts, not found, pool order, delete refused and nothing changed,
  each invalid pool refused, immutable kind/provider/client.
- `internal/store/schema_test.go`: column allowlist and secret-name check
  for the new tables, `token_hash` BLOB checks, migration from version 4
  keeping sessions.

## Out-of-scope touches

None.

## Report

- Added: `internal/core/credential.go` (kinds, surfaces, providers,
  `ValidCredentialMeta`, `ValidateProfile`, `ValidEnvTemplate`, paths and
  API types), `internal/core/secretwire.go` (`SecretPayload`,
  `WireMarshaler`, `SecretRegistrar`), `internal/store/credential.go`,
  `internal/store/profile.go`, migration `0005_credentials.sql`, four
  fixtures in `testdata/contract/gaia/api-v1/`, tests
  `internal/core/{credential,secretwire}_test.go`,
  `internal/store/{credential,schema}_test.go`.
- Changed: `internal/core/id.go` (`CredentialID`, `ProfileID`),
  `internal/core/api.go` (`ValidNodeName` uses the shared `validLabel`;
  message unchanged), `internal/core/id_test.go`,
  `internal/logging/logging.go` (one-line registrar assertion),
  `testdata/contract/README.md` (fixture rows).
- Observed: modernc SQLite reports an ON DELETE RESTRICT failure with
  `SQLITE_CONSTRAINT_TRIGGER` (1811), not `_FOREIGNKEY`;
  `isForeignKeyViolation` accepts both when the message names a foreign key.
- Plain `go test ./...` without the `ts_omit_peerapiserver` tag fails two
  existing tailnet listener tests in `cmd/gaia`; this is expected, since
  the Makefile sets the tag.
- `metis verify --post --slice phase-2-ws-2.1`: ALL GREEN.
