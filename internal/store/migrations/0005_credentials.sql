-- Credentials, profiles and what hangs off them (OVERVIEW §2.2). Times are
-- Unix nanoseconds, UTC. No column of these tables holds a secret: a
-- credential row names the backend that holds its secret and the
-- reference it is held under (ADR-0007 rule 1), and a session token is
-- kept only as its SHA-256 hash.
--
-- Loans, session tokens, usage events and credential events name a
-- credential by id with no foreign key: that history outlives a removed
-- credential, as a session outlives its node's registration.

-- client is the client a subscription is bound to (ADR-0003 rule 1), and
-- '' for an API key.
CREATE TABLE credentials (
    id          TEXT    NOT NULL PRIMARY KEY,
    name        TEXT    NOT NULL UNIQUE,
    kind        TEXT    NOT NULL CHECK (kind IN ('subscription', 'api_key')),
    provider    TEXT    NOT NULL CHECK (provider <> ''),
    client      TEXT    NOT NULL DEFAULT '',
    backend     TEXT    NOT NULL CHECK (backend <> ''),
    backend_ref TEXT    NOT NULL CHECK (backend_ref <> ''),
    expires_at  INTEGER,
    created_at  INTEGER NOT NULL,
    rotated_at  INTEGER,
    CHECK ((kind = 'subscription') = (client <> ''))
) STRICT;

-- argv is the default argv, a JSON array of strings, empty when none. env
-- is the environment template, a JSON object of strings: settings, never
-- secrets.
CREATE TABLE profiles (
    id         TEXT    NOT NULL PRIMARY KEY,
    name       TEXT    NOT NULL UNIQUE,
    surface    TEXT    NOT NULL CHECK (surface <> ''),
    argv       TEXT    NOT NULL DEFAULT '[]' CHECK (json_valid(argv) AND json_type(argv) = 'array'),
    env        TEXT    NOT NULL DEFAULT '{}' CHECK (json_valid(env) AND json_type(env) = 'object'),
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
) STRICT;

-- A profile's credential pool, in lending order. A credential a pool names
-- cannot be deleted.
CREATE TABLE pool_entries (
    profile_id    TEXT    NOT NULL REFERENCES profiles (id) ON DELETE CASCADE,
    position      INTEGER NOT NULL CHECK (position >= 0),
    credential_id TEXT    NOT NULL REFERENCES credentials (id) ON DELETE RESTRICT,
    PRIMARY KEY (profile_id, position),
    UNIQUE (profile_id, credential_id)
) STRICT;

CREATE INDEX pool_entries_credential_id ON pool_entries (credential_id);

-- The credential a session was lent, one per session. ended_at is NULL
-- while the loan is held.
CREATE TABLE loans (
    session_id    TEXT    NOT NULL PRIMARY KEY REFERENCES sessions (id),
    credential_id TEXT    NOT NULL,
    started_at    INTEGER NOT NULL,
    ended_at      INTEGER,
    CHECK (ended_at IS NULL OR ended_at >= started_at)
) STRICT;

CREATE INDEX loans_live_credential_id ON loans (credential_id) WHERE ended_at IS NULL;

-- A session's token, as its SHA-256 hash: 32 bytes, shorter than any token,
-- so the column cannot hold one. It may be used only for credential_id.
CREATE TABLE session_tokens (
    token_hash    BLOB    NOT NULL PRIMARY KEY CHECK (typeof(token_hash) = 'blob' AND length(token_hash) = 32),
    session_id    TEXT    NOT NULL REFERENCES sessions (id),
    credential_id TEXT    NOT NULL,
    created_at    INTEGER NOT NULL,
    expires_at    INTEGER,
    revoked_at    INTEGER
) STRICT;

CREATE INDEX session_tokens_session_id ON session_tokens (session_id);

-- One upstream response. tokens_in and tokens_out are NULL when the
-- response carried no counts; model is '' when it named none.
CREATE TABLE usage_events (
    id            INTEGER NOT NULL PRIMARY KEY,
    session_id    TEXT    NOT NULL,
    credential_id TEXT    NOT NULL,
    provider      TEXT    NOT NULL,
    model         TEXT    NOT NULL DEFAULT '',
    tokens_in     INTEGER CHECK (tokens_in IS NULL OR tokens_in >= 0),
    tokens_out    INTEGER CHECK (tokens_out IS NULL OR tokens_out >= 0),
    ts            INTEGER NOT NULL
) STRICT;

CREATE INDEX usage_events_credential_ts ON usage_events (credential_id, ts);

-- Who added, rotated or removed a credential, and from which machine.
-- credential_name is kept so the record reads after a removal.
CREATE TABLE credential_events (
    id              INTEGER NOT NULL PRIMARY KEY,
    credential_id   TEXT    NOT NULL,
    credential_name TEXT    NOT NULL,
    action          TEXT    NOT NULL CHECK (action IN ('add', 'rotate', 'remove')),
    machine         TEXT    NOT NULL,
    ts              INTEGER NOT NULL
) STRICT;
