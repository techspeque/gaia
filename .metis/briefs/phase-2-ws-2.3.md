# phase-2-ws-2.3 — Host credential service, `gaia creds` and unlock

- **Type:** feat | **Risk:** high | **Priority:** p2
- **Coder:** claude-code/opus-5-5 | **Date:** 2026-11-28
- **Plan:** .metis/plans/phase-2-plan.md §2.3

## Goal

Make the host the one place credentials live: open the built-in store at
host start (by itself with the key file, locked with the passphrase
option), serve add / list / rotate / remove of credentials on the local
socket and to enrolled nodes on the tailnet with no call that returns a
secret, and give people `gaia creds` and `gaia unlock`, which read secrets
from a prompt or standard input only.

## Architectural context

- ADR-0003 (rule 7: who changed what), ADR-0004 (rules 2, 4, 5: the CLI
  talks only to the local daemon; tailnet calls are authorised by peer
  identity), ADR-0007 rules 1–4 (as amended 2026-11-28), OVERVIEW §2.3
  dependency rule, §3.3 invariants, §5 trust boundaries, §8 state and key
  file; plan §2.3 and the decisions block of the plan's Context.
- Consumes from 2.1: `core.Credential`, `AddCredentialRequest`,
  `RotateCredentialRequest` (with `MarshalWire`), `ListCredentialsResponse`,
  `Add/Rotate/RemoveCredentialResponse`, `CredentialsPath`,
  `CredentialPath`, `CredentialRotatePath`, `core.SecretPayload`,
  `core.SecretRegistrar`, `core.WireMarshaler`; `store.Credential` and its
  CRUD; the `credential_events` table of migration 0005; the
  `credentials*.json` fixtures.
- Consumes from 2.2: `creds.Builtin` (`OpenBuiltin`, `Unlock`, `Lock`,
  `Locked`, `Rewrap`, `Put`, `Get`, `Rotate`, `Delete`), `creds.KeyFile`,
  `creds.DefaultKeyFilePath`, `creds.Passphrase`, the typed errors.
  2.2's advisory: after a move from the key file to a passphrase the key
  file is removed.

Design decisions:

- **When the store opens.** At host start the host reads which key source
  the store is sealed with (new `Builtin.Sealed`, which reads only the
  envelope's source name):
  - none yet (a fresh state directory): the store stays closed; the first
    credential write unlocks it with the key file, which creates the key
    file then ("created on first use"). A fresh host, and every test daemon,
    writes no key file until a credential is added.
  - key file: unlocked at start with no input. A key file that is missing
    or refused is logged and the store stays locked; every secret operation
    then fails with that error, and is retried on the next write (a key
    file put back works with no restart).
  - passphrase: the store starts locked until `gaia unlock`.
  The host takes `--key-file PATH` (default `creds.DefaultKeyFilePath`:
  `<user config dir>/gaia/store.key`, except on macOS, where it is
  `<user config dir>/gaia-keys/store.key`, that is
  `~/Library/Application Support/gaia-keys/store.key`). Decided by the
  Human on 2026-11-28, answering the review's question: on macOS the
  default state directory is `<user config dir>/gaia`, so the old default
  key path lay inside it and `KeyFile.checkPlace` refused the first
  credential add. Only the macOS default of the key file moves; the
  default state directory is unchanged on every platform, the Linux and
  Windows key-file defaults are unchanged, and `checkPlace` is not
  relaxed. Change `creds.DefaultKeyFilePath` and its test, the flag help
  and usage text, and the README; add a test that on each platform the
  default key path is outside the default state directory. There is
  no passphrase flag or variable: the passphrase option is the store's
  state, set with `gaia unlock --set-passphrase`.
- **Store status and unlock API** (local socket only, never the tailnet:
  a passphrase is typed on the host machine). New types in
  `internal/core/credstore.go`:
  - `GET /api/v1/store` → `StoreStatus{locked, source}` (source `""`,
    `keyfile` or `passphrase`).
  - `POST /api/v1/store/unlock` `UnlockRequest{passphrase}` →
    `StoreStatus`. A wrong passphrase is `unauthorized`; a store not sealed
    with a passphrase is `invalid_argument` with a message saying so.
  - `POST /api/v1/store/passphrase` `SetPassphraseRequest{passphrase}` →
    `StoreStatus` plus `key_file_removed`. On a store with no envelope it
    seals the new store under the passphrase (no key file is ever made);
    on an unlocked store it re-wraps the data key (`Rewrap`) and, when the
    store was sealed with the key file, removes the key file. A locked
    store is the locked error.
  - The passphrase field is a `core.SecretPayload`; both request types
    encode only through `MarshalWire`.
- **Credential API.** On both muxes: `GET /api/v1/credentials`
  (`ListCredentialsResponse`, metadata only, never the backend or its
  reference), `POST /api/v1/credentials` (add), `POST
  /api/v1/credentials/{name}/rotate`, `DELETE /api/v1/credentials/{name}`,
  `GET /api/v1/credentials/events` (`ListCredentialEventsResponse`). No
  route returns a secret: there is no read of a secret in the API.
  - On the tailnet, only an enrolled node may call them: the peer's tailnet
    identity must belong to a registered node, else `forbidden`. The event's
    machine is that node's registry name. On the socket the machine is the
    host's own name (`host.Options.Name`).
  - Add: validate, refuse a taken name before touching the backend, new
    credential id, `Put`, then the row; if the row fails, the sealed secret
    is deleted. Rotate: `Rotate` the secret under the row's reference, then
    set `rotated_at` = now and `expires_at` from the request (nil clears).
    Remove: refused on a locked store before anything changes; the row is
    deleted first (a pool naming it refuses, nothing changes), then the
    sealed secret. Each success records a credential event (time, action,
    id, name, machine).
  - Redaction: the handler registers the decoded secret with
    `Options.Registrar` as its first act after decoding. No handler logs a
    request body; the request log names method, path and status only.
  - `Server.CredentialSecret(ctx, name)` is the in-process read later
    workstreams lend from; it is not on any route.
- **Credential events in the store.** `store.CredentialEvent` with
  `CreateCredentialEvent` and `ListCredentialEvents` (oldest first) over
  the existing `credential_events` table. No migration.
- **Node forwarding.** `node.RegisterSecrets(reg, next)` wraps the node's
  forwarder: for a POST under `/api/v1/credentials` or `/api/v1/store` it
  reads the body (bounded, 64 KiB), registers any `secret` or `passphrase`
  string with the node's redactor, and forwards the same bytes. Nothing is
  logged or written; the body lives only for the request. `cmd/gaia/node.go`
  wraps `node.Forwarder` with it.
- **CLI** (`cmd/gaia/cli/creds.go`):
  - `gaia creds add NAME --kind K --provider P [--client C]
    [--expires DATE]`, `gaia creds list [-o text|json] [--events]`,
    `gaia creds rotate NAME [--expires DATE]`, `gaia creds remove NAME`,
    `gaia unlock [--set-passphrase]`.
  - `--client` defaults, for a subscription, to the provider's one client
    when it has exactly one. `--expires` is `YYYY-MM-DD` (UTC midnight) or
    RFC 3339.
  - The secret is read from a prompt without echo when standard input is a
    terminal (`term.ReadPassword` on the terminal), else from all of
    standard input (64 KiB bound) with trailing newlines trimmed. Setting a
    passphrase on a prompt asks twice and refuses a mismatch.
  - Refused, before any request, with a message that shows how to pipe the
    secret and never echoes the value: a flag named `secret`, `token`,
    `key`, `api-key`, `password`, `passphrase` or `value` (any spelling
    `-x`, `--x`, `--x=…`), a positional argument after NAME, and a set
    variable `GAIA_SECRET`, `GAIA_TOKEN`, `GAIA_CREDENTIAL` or
    `GAIA_PASSPHRASE`.
  - The client sends a request body that is a `core.WireMarshaler` through
    `MarshalWire`, every other body through `encoding/json`.
  - `cli.Env` gains `Getenv` (default `os.Getenv`); `fdTerminal` gains
    `ReadPassword`. `gaia unlock` on a node gets a message to run it on the
    host machine.
- **Service unit.** `gaia service install host` accepts `--key-file PATH`
  and writes it, absolute, as the one store-related argument. It has no
  passphrase flag, and the unit carries no variable but the socket ones.
- **Fixture.** `testdata/contract/gaia/api-v1/credential-events.json`, the
  shape of `gaia creds list --events -o json`, checked against the
  encoded type.

## Declared file scope

- **owned_paths:**
  - internal/core/credstore.go
  - internal/core/credstore_test.go
  - internal/creds/keyfile.go
  - internal/creds/keyfile_test.go
  - internal/creds/builtin.go
  - internal/creds/builtin_test.go
  - internal/store/credential_event.go
  - internal/store/credential_event_test.go
  - internal/host/host.go
  - internal/host/session.go
  - internal/host/creds.go
  - internal/host/creds_test.go
  - internal/node/secrets.go
  - internal/node/secrets_test.go
  - cmd/gaia/cli/creds.go
  - cmd/gaia/cli/creds_test.go
  - cmd/gaia/cli/client.go
  - cmd/gaia/cli/attach.go
  - cmd/gaia/cli/nodes.go
  - cmd/gaia/main.go
  - cmd/gaia/daemon.go
  - cmd/gaia/node.go
  - cmd/gaia/service.go
  - cmd/gaia/creds_test.go
  - cmd/gaia/service_test.go
  - testdata/contract/gaia/api-v1/credential-events.json
  - README.md
- **read_only_paths:** internal/logging/, internal/sock/, internal/service/, OVERVIEW.md, .metis/adr/, .metis/plans/phase-2-plan.md, Makefile

## Definition of Done

- `printf SECRET | gaia creds add …` against `gaia host --node` stores the
  credential; the planted value is in no host log line, no API response,
  no process argument list, and no file under the state directory or the
  key file's directory other than the sealed store.
- A credential add sent through a node's local socket (node handler,
  `RegisterSecrets`, forwarder) to the host's tailnet handler stores the
  credential on the host; the planted value is in no node log line and no
  file of the node; the event's machine is the node's registry name. A
  tailnet peer that is not a registered node is refused.
- A test walks every route of both muxes, with every method, with a
  planted value stored, and finds it in no response.
- `gaia creds list -o json` matches `credentials*.json` in shape and holds
  no secret and no backend reference; `gaia creds list --events -o json`
  matches `credential-events.json`.
- After a host restart with the key file, a stored credential reads with no
  input. With a passphrase set, after a restart every credential write and
  `CredentialSecret` fail with the locked error until `gaia unlock`;
  `gaia nodes`, `gaia ls` and `gaia creds list` keep working; a wrong
  passphrase is refused; the key file was removed by `--set-passphrase`.
- `gaia creds rotate` replaces the secret, sets `rotated_at`, records an
  event, and the old value can no longer be fetched.
- Secret-carrying flags, extra arguments and variables are refused without
  echoing the value; the prompt reads without echo and asks twice when
  setting a passphrase.
- The unit written by `gaia service install host --key-file …` holds the key
  file's path and no secret, with a planted value in the key file and in
  `GAIA_PASSPHRASE`.
- README documents adding, rotating and removing a credential, the key file
  and the passphrase option.
- `metis verify --post` green.

## Test plan

- `internal/host/creds_test.go` (package `host`, real store, builtin, and
  `logging`): add / list / rotate / remove and events through the socket
  handler; name conflict leaves no sealed row; remove of a pooled
  credential changes nothing; locked passphrase store refuses writes and
  `CredentialSecret` with the locked error while nodes, sessions and
  credential list answer; unlock wrong / right; set-passphrase from the key
  file re-wraps and removes the key file; reopen with the key file reads
  with no input; tailnet: unregistered peer forbidden, registered node's
  name in the event; the route walk over every recorded pattern of both
  muxes with every method; the host log holds no planted value.
- `internal/node/secrets_test.go`: the wrapper registers `secret` and
  `passphrase` before forwarding, forwards the body byte for byte, leaves
  other paths alone, bounds the body.
- `internal/store/credential_event_test.go`: create and list in order;
  invalid action refused.
- `internal/creds/builtin_test.go`: `Sealed` reports none, keyfile,
  passphrase, and reads no secret.
- `internal/core/credstore_test.go`: unlock and set-passphrase requests
  redact under every encoding and carry the value only through
  `MarshalWire`; the events fixture matches the type.
- `cmd/gaia/cli/creds_test.go`: refused flags, arguments and variables
  never echo the value; stdin and prompt reading (fake terminal), the
  double prompt and mismatch; `--client` default; `--expires` parsing; the
  request body on the wire carries the secret, the text output does not.
- `cmd/gaia/creds_test.go` (child daemons): the stdin end-to-end over a
  real `gaia host --node` (logs, every file, argv, every CLI listing);
  restart with the key file; passphrase set, restart, locked, `gaia nodes` /
  `gaia ls` work, unlock; rotate; the node path through `RegisterSecrets`
  to a host tailnet handler with a fake WhoIs.
- `cmd/gaia/service_test.go`: the unit holds the key file path and no
  planted value.

## Out-of-scope touches

None.

## Report

- Added: `internal/core/credstore.go` (store status, unlock and
  set-passphrase requests with `MarshalWire`, credential event types,
  paths), `internal/store/credential_event.go`, `internal/host/creds.go`
  (credential service, `OpenCredentials`, `Unlock`, `SetPassphrase`,
  `CredentialSecret`), `internal/node/secrets.go` (`RegisterSecrets`),
  `cmd/gaia/cli/creds.go` (`gaia creds`, `gaia unlock`, client methods),
  `testdata/contract/gaia/api-v1/credential-events.json`.
- Changed: `internal/creds/builtin.go` (`Sealed`, `LockedError`);
  `internal/host/host.go` (options `Name`, `Credentials`, `KeyFile`,
  `Registrar`, `Argon2`; `patternMux` records route patterns for the route
  walk); `internal/host/session.go` (signature only);
  `cmd/gaia/cli/client.go` (a `core.WireMarshaler` body is sent with
  `MarshalWire`); `cmd/gaia/cli/attach.go` (`ReadPassword`);
  `cmd/gaia/cli/nodes.go` (`Env.Getenv`); `cmd/gaia/main.go` (commands,
  usage); `cmd/gaia/daemon.go` (`--key-file`, store opened at start);
  `cmd/gaia/node.go` (forwarder wrapped with `RegisterSecrets`);
  `cmd/gaia/service.go` (`--key-file` passed to the unit); README
  (Credentials section).
- Tests: `internal/host/creds_test.go` (lifecycle, bad input, pooled
  remove, key file restart and loss, passphrase across restart, fresh
  passphrase store, tailnet enrolment, walk of every pattern of both muxes
  with GET/HEAD/POST/PUT/PATCH and DELETE, 576 requests);
  `internal/node/secrets_test.go`; `internal/store/credential_event_test.go`;
  `internal/creds/builtin_test.go` (`TestBuiltinSealed`);
  `internal/core/credstore_test.go`; `cmd/gaia/cli/creds_test.go`;
  `cmd/gaia/creds_test.go` (child-daemon stdin end to end, passphrase end to
  end, node path end to end); `cmd/gaia/service_test.go`
  (`TestServiceUnitHoldsNoStoreSecret`).
- Decisions: the events route is registered as `GET
  /api/v1/credentials/events`, so a credential named `events` can still be
  removed. The store is not unlocked at start when it holds nothing, so a
  fresh host (and every existing daemon test) writes no key file.
  `gaia creds rotate` without `--expires` clears the expiry, as
  `RotateCredentialRequest` defines.
- Checks: `go test -tags ts_omit_peerapiserver ./...` passes; without the
  tag the two tailnet listener tests fail on tsnet's peer API listener, as
  the Makefile states, unrelated to this slice.
- Not done (advisory from 2.2): after `--set-passphrase`, SQLite may still
  hold the old envelope in freed pages or the WAL; the key file that opened
  it is removed, so it no longer opens anything. No `secure_delete` or
  `VACUUM` was added.
