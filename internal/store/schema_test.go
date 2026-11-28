package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// credentialTables fixes the columns of every table migration 0005 adds.
// Each was reviewed as unable to hold a plaintext secret: names, kinds,
// providers, clients, the backend name and reference, ids, times, counts
// and a token's SHA-256 hash. A new column fails here until it is reviewed.
var credentialTables = map[string][]string{
	"credentials":       {"id", "name", "kind", "provider", "client", "backend", "backend_ref", "expires_at", "created_at", "rotated_at"},
	"profiles":          {"id", "name", "surface", "argv", "env", "created_at", "updated_at"},
	"pool_entries":      {"profile_id", "position", "credential_id"},
	"loans":             {"session_id", "credential_id", "started_at", "ended_at"},
	"session_tokens":    {"token_hash", "session_id", "credential_id", "created_at", "expires_at", "revoked_at"},
	"usage_events":      {"id", "session_id", "credential_id", "provider", "model", "tokens_in", "tokens_out", "ts"},
	"credential_events": {"id", "credential_id", "credential_name", "action", "machine", "ts"},
}

// secretColumn matches a column name that could hold a secret. Names that
// say what a column refers to (credential_id, backend_ref) or counts
// (tokens_in) are listed in allowedSecretNamed with the reason.
var secretColumn = regexp.MustCompile(`(?i)token|secret|key|pass|auth|cookie|bearer|value|login|cred|hash|ref`)

var allowedSecretNamed = map[string]string{
	"credential_id":   "an id: cred_ and 26 base32 characters",
	"credential_name": "a credential's name, a DNS label",
	"backend_ref":     "where the backend holds the secret (ADR-0007 rule 1)",
	"token_hash":      "a 32-byte SHA-256 BLOB, checked below",
	"tokens_in":       "a count",
	"tokens_out":      "a count",
}

// builtinTables fixes the columns of the built-in backend's tables
// (migration 0006), the one place the database holds secrets, and only
// sealed (ADR-0007 rule 1): envelope holds the data key wrapped under the
// key source's key, sealed holds AEAD ciphertext. Neither holds a
// plaintext; the planted-secret test in internal/creds reads the files.
var builtinTables = map[string][]string{
	"builtin_envelope": {"id", "envelope", "updated_at"},
	"builtin_sealed":   {"credential_id", "sealed", "updated_at"},
}

// TestBuiltinSchema: the built-in backend's tables have exactly the
// reviewed columns, sealed takes only a non-empty blob, and there is at
// most one envelope.
func TestBuiltinSchema(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t, stateDir(t))
	for table, want := range builtinTables {
		var names []string
		for _, c := range tableColumns(t, s.r, table) {
			names = append(names, c.name)
		}
		if !slices.Equal(names, want) {
			t.Errorf("%s columns = %v, want %v", table, names, want)
		}
	}
	ins := `INSERT INTO builtin_sealed (credential_id, sealed, updated_at) VALUES ('c', ?, 1)`
	for name, v := range map[string]any{"text": "plain", "empty blob": []byte{}, "null": nil} {
		if _, err := s.w.ExecContext(ctx, ins, v); err == nil {
			t.Errorf("sealed %s accepted", name)
		}
	}
	insEnv := `INSERT INTO builtin_envelope (id, envelope, updated_at) VALUES (?, ?, 1)`
	for name, env := range map[string]string{"not json": "x", "array": "[]"} {
		if _, err := s.w.ExecContext(ctx, insEnv, 1, env); err == nil {
			t.Errorf("envelope %s accepted", name)
		}
	}
	if _, err := s.w.ExecContext(ctx, insEnv, 2, "{}"); err == nil {
		t.Error("envelope row with id 2 accepted")
	}
}

type column struct {
	name, typ string
}

func tableColumns(t *testing.T, db *sql.DB, table string) []column {
	t.Helper()
	rows, err := db.Query(`SELECT name, type FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []column
	for rows.Next() {
		var c column
		if err := rows.Scan(&c.name, &c.typ); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

// TestCredentialSchemaHoldsNoSecret reads the schema: the new tables have
// exactly the reviewed columns, none named like a secret unless listed with
// its reason, and the only secret-derived column is a fixed 32-byte hash.
func TestCredentialSchemaHoldsNoSecret(t *testing.T) {
	s := mustOpen(t, stateDir(t))
	for table, want := range credentialTables {
		cols := tableColumns(t, s.r, table)
		var names []string
		for _, c := range cols {
			names = append(names, c.name)
			if secretColumn.MatchString(c.name) {
				if _, ok := allowedSecretNamed[c.name]; !ok {
					t.Errorf("%s.%s looks like it could hold a secret", table, c.name)
				}
			}
			if c.name == "token_hash" && c.typ != "BLOB" {
				t.Errorf("token_hash type %s, want BLOB", c.typ)
			}
		}
		if !slices.Equal(names, want) {
			t.Errorf("%s columns = %v, want %v", table, names, want)
		}
	}
	// No other table appeared beside the reviewed ones.
	rows, err := s.r.Query(`SELECT name FROM sqlite_schema WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, n)
	}
	for _, n := range tables {
		_, sealed := builtinTables[n]
		if _, ok := credentialTables[n]; !ok && !sealed && n != "nodes" && n != "sessions" {
			t.Errorf("unreviewed table %s", n)
		}
	}
}

// TestSessionTokenTableStoresHashOnly: token_hash takes a 32-byte blob and
// nothing else, so no token (longer than 32 bytes) fits.
func TestSessionTokenTableStoresHashOnly(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t, stateDir(t))
	mustCreate(t, s, testSession(1))
	ins := `INSERT INTO session_tokens (token_hash, session_id, credential_id, created_at) VALUES (?, ?, ?, 1)`
	sid := sessionID(1).String()
	cid := credID(1).String()
	token := "gaia_st_" + strings.Repeat("a", 43) // the shape of a 256-bit token
	for name, v := range map[string]any{
		"text token":   token,
		"blob token":   []byte(token),
		"33-byte blob": make([]byte, 33),
		"31-byte blob": make([]byte, 31),
		"32-char text": strings.Repeat("a", 32),
		"integer":      42,
		"null":         nil,
	} {
		if _, err := s.w.ExecContext(ctx, ins, v, sid, cid); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := s.w.ExecContext(ctx, ins, make([]byte, 32), sid, cid); err != nil {
		t.Fatalf("32-byte hash refused: %v", err)
	}
}

// TestCredentialSchemaChecks: the constraints a credential row and a pool
// entry keep in SQL.
func TestCredentialSchemaChecks(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t, stateDir(t))
	ins := `INSERT INTO credentials (id, name, kind, provider, client, backend, backend_ref, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, 1)`
	for i, c := range [][6]string{
		{"api_key", "openai", "opencode", "b", "r"}, // an API key with a client
		{"subscription", "anthropic", "", "b", "r"}, // a subscription without one
		{"oauth", "anthropic", "claude", "b", "r"},  // unknown kind
		{"api_key", "openai", "", "", "r"},          // no backend
		{"api_key", "openai", "", "b", ""},          // no reference
		{"api_key", "", "", "b", "r"},               // no provider
	} {
		if _, err := s.w.ExecContext(ctx, ins, credID(byte(i+1)).String(), "c"+string(rune('a'+i)), c[0], c[1], c[2], c[3], c[4]); err == nil {
			t.Errorf("row %d %v accepted", i, c)
		}
	}
	if _, err := s.w.ExecContext(ctx, `INSERT INTO pool_entries (profile_id, position, credential_id) VALUES ('p', 0, 'c')`); err == nil {
		t.Error("pool entry without profile or credential accepted")
	}
	if _, err := s.w.ExecContext(ctx, `INSERT INTO loans (session_id, credential_id, started_at) VALUES ('sess_none', 'c', 1)`); err == nil {
		t.Error("loan for a missing session accepted")
	}
	if _, err := s.w.ExecContext(ctx, `INSERT INTO credential_events (credential_id, credential_name, action, machine, ts) VALUES ('c', 'n', 'read', 'm', 1)`); err == nil {
		t.Error("unknown credential event action accepted")
	}
}

// TestMigrateV4KeepsSessions opens a database left by Phase 1 (schema 4)
// with sessions in it: every session row is kept unchanged, and the
// credential tables appear.
func TestMigrateV4KeepsSessions(t *testing.T) {
	ctx := context.Background()
	dir := stateDir(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	migs, err := builtinMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(migs) < 5 || migs[4].name != "0005_credentials.sql" {
		t.Fatalf("migration 5 = %v", migs)
	}
	db := rawDB(t, filepath.Join(dir, dbFileName))
	if err := migrate(ctx, db, migs[:4], false, nil); err != nil {
		t.Fatal(err)
	}
	insSess := `INSERT INTO sessions (id, node_id, profile, repo_remote, branch, slice, mode, argv, state, started_at, ended_at, exit_code, sync)
		VALUES (?, ?, ?, '', '', '', 'headless', '["claude"]', ?, ?, ?, ?, ?)`
	rowsIn := []struct {
		state       string
		profile     any
		ended, code any
		sync        string
	}{
		{"running", nil, nil, nil, ""},
		{"exited", "p", int64(20), 0, "done"},
		{"failed", nil, int64(30), nil, "pending"},
		{"lost", nil, nil, nil, ""},
	}
	for i, r := range rowsIn {
		if _, err := db.ExecContext(ctx, insSess, sessionID(byte(i+1)).String(), nodeID(1).String(), r.profile,
			r.state, int64(10+i), r.ended, r.code, r.sync); err != nil {
			t.Fatal(err)
		}
	}
	dump := func(db *sql.DB) []string {
		rows, err := db.QueryContext(ctx, `SELECT `+sessionColumns+` FROM sessions ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		cols, _ := rows.Columns()
		var out []string
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			var b strings.Builder
			for _, v := range vals {
				b.WriteString(strings.TrimSpace(strings.ReplaceAll(fmtAny(v), "\n", " ")) + "|")
			}
			out = append(out, b.String())
		}
		return out
	}
	before := dump(db)
	if len(before) != len(rowsIn) {
		t.Fatalf("seeded %d rows", len(before))
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s := mustOpen(t, dir)
	if v, _ := userVersion(ctx, s.r); v != SchemaVersion() || v < 5 {
		t.Errorf("user_version = %d", v)
	}
	if after := dump(s.r); !slices.Equal(after, before) {
		t.Errorf("sessions changed:\nbefore %v\nafter  %v", before, after)
	}
	if len(backups(t, dir)) != 1 {
		t.Errorf("backups = %v, want one", backups(t, dir))
	}
	for table := range credentialTables {
		if len(tableColumns(t, s.r, table)) == 0 {
			t.Errorf("table %s missing", table)
		}
	}
	// The terminal-row triggers still hold.
	if _, err := s.w.ExecContext(ctx, `UPDATE sessions SET state = 'running' WHERE id = ?`, sessionID(2).String()); err == nil {
		t.Error("terminal session changed after migration")
	}
}

func fmtAny(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case []byte:
		return "b:" + string(x)
	case string:
		return "s:" + x
	case int64:
		return "i:" + itoa(int(x))
	default:
		return "?"
	}
}
