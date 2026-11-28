# phase-2-ws-2.2 — Backend interface and the built-in encrypted store

- **Type:** feat | **Risk:** high | **Priority:** p2
- **Coder:** claude-code/opus-5-5 | **Date:** 2026-11-28
- **Plan:** .metis/plans/phase-2-plan.md §2.2

## Goal

Define `creds.Backend` and a registry of compiled-in backends, and build the
built-in backend: secrets sealed under a random data key in its own table of
the host database, the data key wrapped by a key source (a key file by
default, or a passphrase through Argon2id), with a locked/unlocked model,
redaction registration on every value in and out, and re-wrapping between
sources without rewriting the secrets.

## Architectural context

- ADR-0007 rules 1–4 (as amended 2026-11-28), ADR-0002 rules 1 and 3,
  ADR-0006; OVERVIEW §2.3 (leaves import only `core`; `creds` and `store`
  never import each other), §3.3, §8 (key file outside the state dir).
- Consumes: `core.Secret`, `core.SecretRegistrar`, `core.Error` and its
  codes, `core.CredentialID` / `ParseCredentialID`, the store's migration
  runner, `isUniqueViolation`.

Design decisions:

- **Dependency rule.** `internal/creds` does not import `internal/store`.
  `creds` declares the storage it needs as an interface,
  `creds.SealedStorage`, that `*store.Store` satisfies structurally with
  byte-slice and string arguments only; the host wires the two in 2.3. The
  store holds ciphertext and an opaque envelope; it knows nothing of keys.
  The end-to-end tests against a real database live in `internal/host`
  (see Out-of-scope touches): `deps_test.go` applies the rule to test files
  too.
- **Backend interface** (`creds.Backend`): `Name()`,
  `Put(ctx, id core.CredentialID, s core.Secret) (ref string, err)` (new;
  `conflict` if present), `Get(ctx, ref) (core.Secret, error)`,
  `Rotate(ctx, ref, s)` (replace; `not_found` if absent),
  `Delete(ctx, ref)` (`not_found` if absent). An empty secret is
  `invalid_argument`.
- **Registry.** `creds.Compiled` lists the backend names this binary
  compiles in (`builtin`); `creds.NewRegistry(backends...)` refuses a name
  not compiled in and a duplicate; `Lookup(name)` returns `not_found` for an
  unknown name. No runtime loading (rule 3).
- **Built-in backend** (`creds.Builtin`, name `builtin`). The reference is
  the credential id. Each secret is sealed with XChaCha20-Poly1305 under a
  random 32-byte data key, random 24-byte nonce, associated data
  `gaia/builtin/secret/v1\x00<credential id>`, stored as
  `version(1) || nonce || ciphertext`. A row moved under another id fails to
  open.
- **Envelope.** One row holding a versioned JSON envelope: the key source
  name, the source's parameters (for a passphrase: Argon2id salt, time,
  memory, threads), and the data key wrapped with XChaCha20-Poly1305 under
  the source's key-encryption key, associated data
  `gaia/builtin/dek/v1\x00<source>`. Created on first unlock.
- **Key sources** (`creds.KeySource`: `Source()`, `NewKEK()` returns a key
  with fresh parameters, `KEK(params)` derives it from stored ones):
  - `KeyFile{Path, StateDir}`: 32 random bytes, created on first use with
    `O_EXCL` at 0600 in a directory created at 0700. Refused when the file
    or its directory grants any group/other permission, when it is not
    owned by the daemon's user, when it is not a regular file of 32 bytes,
    or when it lies inside the state directory (after resolving symlinks).
    `DefaultKeyFilePath()` is `<os.UserConfigDir()>/gaia/store.key`. A
    missing key file when an envelope exists is the no-key error; it is
    never re-created then. Owner and mode checks are skipped on Windows,
    where mode bits do not describe access (stated in the code).
  - `Passphrase{Value core.Secret, Params}`: Argon2id, defaults t=3,
    m=64 MiB, p=4 (RFC 9106 second recommendation), 16-byte random salt;
    stored parameters are bounded on read. Empty passphrase is
    `invalid_argument`. Tests pass small parameters.
- **Locked / unlocked.** `OpenBuiltin(storage, registrar)` returns a locked
  store. `Unlock(ctx, src)` creates the envelope on first use or unwraps
  the data key; `Lock()` drops it. Every `Get`, `Put`, `Rotate`, `Delete`
  and `Rewrap` on a locked store returns `ErrLocked` before touching
  storage. A source that differs from the envelope's, or a wrong key, is
  `ErrWrongKey`.
- **Typed errors.** Sentinels `ErrLocked`, `ErrNoKey`, `ErrWrongKey`,
  `ErrDecrypt`, `ErrKeyFile`, matched with `errors.Is`, each also a
  `*core.Error` for the API: locked and no-key `unavailable`, wrong key
  `unauthorized`, decrypt `internal`, key file `forbidden`. No message
  carries a secret, key or ciphertext.
- **Redaction.** `Put` and `Rotate` register the value as their first act;
  `Get` registers it before returning it.
- **Re-wrap.** `Rewrap(ctx, to KeySource)` (unlocked) wraps the same data
  key under the new source and replaces the envelope; secret rows are not
  touched. Covers key file → passphrase, passphrase → key file and a
  passphrase change.
- **Schema (migration 0006).** `builtin_envelope` (`id` = 1, `envelope`
  TEXT JSON, `updated_at`) and `builtin_sealed` (`credential_id` PK,
  `sealed` BLOB, `updated_at`). No foreign key from `builtin_sealed` to
  `credentials`: the host writes the credential row after the backend
  returns a reference (2.3).
- **Dependency.** `golang.org/x/crypto` becomes direct (`argon2`,
  `chacha20poly1305`): the Go team's own module, BSD-3-Clause, already in
  the graph at v0.58.0; the standard library has neither Argon2 nor
  XChaCha20-Poly1305. No version change.

## Declared file scope

- **owned_paths:** internal/creds/, internal/store/, go.mod, go.sum, internal/host/builtin_store_test.go
- **read_only_paths:** internal/core/, internal/logging/, internal/host/, OVERVIEW.md, .metis/adr/, .metis/plans/phase-2-plan.md, Makefile

## Definition of Done

- `creds.Backend`, `creds.Registry` and `creds.Compiled` exist; the registry
  refuses unknown and duplicate names.
- A planted secret put into the built-in store appears in no file under the
  state directory (database, WAL, SHM), read byte for byte.
- Closed and reopened with the same key file, the store reads its secrets
  with no input; with the key file removed, `Unlock` returns `ErrNoKey`,
  stays locked and reveals nothing.
- A wrong passphrase, a flipped ciphertext bit and a row moved to another
  credential id each fail with a typed error (`ErrWrongKey`, `ErrDecrypt`,
  `ErrDecrypt`).
- Every operation on a locked store returns `ErrLocked` and reads nothing
  from storage; after unlock with the right passphrase the same calls
  succeed.
- A secret fetched from the store is redacted in a log line written
  immediately after the fetch.
- A key file at 0640, one whose directory is 0750, and one inside the state
  directory are refused with `ErrKeyFile`; a created key file is 0600 in a
  0700 directory.
- Re-wrap key file → passphrase → new passphrase → key file keeps every
  secret readable and leaves the sealed rows byte-identical.
- `golang.org/x/crypto` is a direct requirement; `internal/creds` builds
  with CGO off for all six targets; `make licenses` and `make vulncheck`
  pass.
- `metis verify --post` green.

## Test plan

- `internal/creds/builtin_test.go` (unit, fake in-memory storage that
  counts calls): put/get/rotate/delete round trip, conflict and not found,
  empty secret refused, locked store refuses every call with zero storage
  calls, wrong passphrase, wrong source, flipped bit, moved row, re-wrap
  chain with sealed rows unchanged, redaction registered on put, rotate and
  get, registry.
- `internal/creds/keyfile_test.go`: created at 0600 in a 0700 dir; 0640
  file, 0750 dir, inside the state dir (also through a symlink), wrong size
  and not a regular file each refused; missing file with an envelope is
  `ErrNoKey` and is not created.
- `internal/host/builtin_store_test.go` (external package `host_test`,
  real `store.Store` and `logging`): planted secret absent from every file under the state
  dir; close and reopen with the key file; key file removed; log line
  after a fetch is redacted (`logging.New` with the redactor).
- `internal/store/builtin_test.go`: envelope create/conflict/replace/not
  found; sealed insert/conflict/update/delete/not found.
- `internal/store/schema_test.go`: the two new tables' columns fixed and
  reviewed (ciphertext and envelope only).

## Out-of-scope touches

Scope line updated on 2026-11-28 by Claude, in the Human's planning session,
after the `scope` stop: the one test file below is now in owned_paths. It
is test-only, and the reason given for placing it in `internal/host` (the
dependency rule applies to tests) is sound. No production file in
`internal/host` is in scope. The Reviewer judges the file as usual.

- **What:** one new test file, `internal/host/builtin_store_test.go`
  (package `host_test`); no production code in `internal/host`.
  **Where:** `internal/host/`. **Why:** the acceptance criteria need the
  built-in store over the real SQLite store and the real logger, and
  `deps_test.go` forbids a leaf (`creds`, `store`) from importing another
  leaf even in a test; `host` is the one package allowed to import all
  three. First placed as `internal/creds/store_test.go`, which
  `TestDependencyRule` failed.

## Report

- Added: `internal/creds/{backend,errors,keysource,keyfile,keyfile_unix,keyfile_windows,builtin}.go`,
  `internal/store/builtin.go`, migration `0006_builtin_store.sql`; tests
  `internal/creds/{builtin,keyfile}_test.go`,
  `internal/store/builtin_test.go`, `internal/host/builtin_store_test.go`.
- Changed: `internal/creds/doc.go`, `internal/store/schema_test.go`
  (the two new tables reviewed; `TestBuiltinSchema`), `go.mod`
  (`golang.org/x/crypto v0.58.0` direct; `go.sum` unchanged).
- `keyfile_test.go` is `!windows`: it checks mode and owner refusals,
  which are skipped on Windows by design.
- Checks: package builds with CGO off for darwin/linux/windows ×
  amd64/arm64 (vet on windows/amd64 and linux/amd64); `make licenses` ran
  all six targets with no failure; `make vulncheck`: "Your code is affected
  by 0 vulnerabilities".
- Observed, not fixed (advisory): after `Rewrap`, SQLite may keep the old
  envelope's bytes in freed pages or the WAL until they are reused or
  checkpointed, as `secure_delete` is off. With the old key file kept, that
  remnant could open the data key. Moving to a passphrase therefore
  protects once the key file is removed; 2.3's CLI should remove it and
  may want `PRAGMA secure_delete` or a `VACUUM` after a re-wrap.
