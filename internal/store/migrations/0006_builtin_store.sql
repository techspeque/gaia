-- The built-in secret backend's own tables (ADR-0007 rule 1: the one place
-- the database holds secrets, and only sealed). Times are Unix nanoseconds,
-- UTC. The store keeps these bytes and knows nothing of keys: sealing and
-- the envelope's format belong to internal/creds.

-- The envelope: one row, a JSON object naming the key source, its
-- parameters (a passphrase's KDF salt and costs) and the data key wrapped
-- under the source's key. The data key itself is never stored.
CREATE TABLE builtin_envelope (
    id         INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    envelope   TEXT    NOT NULL CHECK (json_valid(envelope) AND json_type(envelope) = 'object'),
    updated_at INTEGER NOT NULL
) STRICT;

-- One sealed secret per credential: version, nonce and AEAD ciphertext,
-- with the credential id bound in as associated data. No foreign key to
-- credentials: the backend seals the secret before the host writes the
-- credential row that names it.
CREATE TABLE builtin_sealed (
    credential_id TEXT    NOT NULL PRIMARY KEY CHECK (credential_id <> ''),
    sealed        BLOB    NOT NULL CHECK (typeof(sealed) = 'blob' AND length(sealed) > 0),
    updated_at    INTEGER NOT NULL
) STRICT;
