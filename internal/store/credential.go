package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/techspeque/gaia/internal/core"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Credential is a credential as stored (OVERVIEW §2.2): its metadata, and
// the backend that holds its secret with the reference it is held under.
// It never holds the secret (ADR-0007 rule 1). Client is "" for an API
// key. ExpiresAt and RotatedAt are zero when none.
type Credential struct {
	ID         core.CredentialID
	Name       string
	Kind       core.CredentialKind
	Provider   string
	Client     string
	Backend    string
	BackendRef string
	ExpiresAt  time.Time
	CreatedAt  time.Time
	RotatedAt  time.Time
}

const credentialColumns = `id, name, kind, provider, client, backend, backend_ref, expires_at, created_at, rotated_at`

// CreateCredential inserts c. A duplicate id or name is a core.CodeConflict
// error; invalid metadata is core.CodeInvalidArgument.
func (s *Store) CreateCredential(ctx context.Context, c Credential) error {
	if c.ID.IsZero() {
		return invalidCredential("id is zero")
	}
	if c.CreatedAt.IsZero() {
		return invalidCredential("created_at is zero")
	}
	if err := validateCredential(c); err != nil {
		return err
	}
	_, err := s.w.ExecContext(ctx,
		`INSERT INTO credentials (`+credentialColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID.String(), c.Name, string(c.Kind), c.Provider, c.Client, c.Backend, c.BackendRef,
		nullTime(c.ExpiresAt), c.CreatedAt.UnixNano(), nullTime(c.RotatedAt))
	if isUniqueViolation(err) {
		return &core.Error{
			Code:    core.CodeConflict,
			Message: fmt.Sprintf("a credential with id %s or name %q already exists", c.ID, c.Name),
			Details: map[string]string{"id": c.ID.String(), "name": c.Name},
		}
	}
	return err
}

// GetCredential returns the credential with id, or a core.CodeNotFound
// error.
func (s *Store) GetCredential(ctx context.Context, id core.CredentialID) (Credential, error) {
	row := s.r.QueryRowContext(ctx, `SELECT `+credentialColumns+` FROM credentials WHERE id = ?`, id.String())
	c, err := scanCredential(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Credential{}, credentialNotFound("id", id.String())
	}
	return c, err
}

// GetCredentialByName returns the credential named name, or a
// core.CodeNotFound error.
func (s *Store) GetCredentialByName(ctx context.Context, name string) (Credential, error) {
	row := s.r.QueryRowContext(ctx, `SELECT `+credentialColumns+` FROM credentials WHERE name = ?`, name)
	c, err := scanCredential(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Credential{}, credentialNotFound("name", name)
	}
	return c, err
}

// ListCredentials returns every credential, by name.
func (s *Store) ListCredentials(ctx context.Context) ([]Credential, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT `+credentialColumns+` FROM credentials ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Credential{}
	for rows.Next() {
		c, err := scanCredential(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UpdateCredential replaces the name, backend, backend reference, expiry
// and rotation time of the credential with c.ID. Kind, provider and client
// are fixed when the credential is made, since pools were checked against
// them: a change to one is a core.CodeInvalidArgument error. A missing
// credential is core.CodeNotFound; a name already taken is
// core.CodeConflict.
func (s *Store) UpdateCredential(ctx context.Context, c Credential) error {
	if err := validateCredential(c); err != nil {
		return err
	}
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	old, err := scanCredential(tx.QueryRowContext(ctx,
		`SELECT `+credentialColumns+` FROM credentials WHERE id = ?`, c.ID.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return credentialNotFound("id", c.ID.String())
	}
	if err != nil {
		return err
	}
	if old.Kind != c.Kind || old.Provider != c.Provider || old.Client != c.Client {
		return invalidCredential("kind, provider and client cannot change; add a new credential instead")
	}
	_, err = tx.ExecContext(ctx,
		`UPDATE credentials SET name = ?, backend = ?, backend_ref = ?, expires_at = ?, rotated_at = ? WHERE id = ?`,
		c.Name, c.Backend, c.BackendRef, nullTime(c.ExpiresAt), nullTime(c.RotatedAt), c.ID.String())
	if isUniqueViolation(err) {
		return &core.Error{
			Code:    core.CodeConflict,
			Message: fmt.Sprintf("a credential named %q already exists", c.Name),
			Details: map[string]string{"name": c.Name},
		}
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteCredential removes the credential with id. A credential a
// profile's pool names is not removed: that is a core.CodeConflict error
// naming the profiles, and nothing changes. A missing credential is
// core.CodeNotFound. Every session token for the credential is revoked
// with it, at the time of the call.
func (s *Store) DeleteCredential(ctx context.Context, id core.CredentialID) error {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var name string
	err = tx.QueryRowContext(ctx, `SELECT name FROM credentials WHERE id = ?`, id.String()).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return credentialNotFound("id", id.String())
	}
	if err != nil {
		return err
	}
	profiles, err := profilesNaming(ctx, tx, id)
	if err != nil {
		return err
	}
	if len(profiles) > 0 {
		return credentialInPool(name, profiles)
	}
	if err := revokeCredentialTokens(ctx, tx, id, time.Now().UTC()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM credentials WHERE id = ?`, id.String()); err != nil {
		if isForeignKeyViolation(err) { // a pool entry written since the check
			return credentialInPool(name, nil)
		}
		return err
	}
	return tx.Commit()
}

// profilesNaming returns the names of the profiles whose pool names id, by
// name.
func profilesNaming(ctx context.Context, tx *sql.Tx, id core.CredentialID) ([]string, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT DISTINCT p.name FROM pool_entries e JOIN profiles p ON p.id = e.profile_id
		 WHERE e.credential_id = ? ORDER BY p.name`, id.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func credentialInPool(name string, profiles []string) *core.Error {
	msg := fmt.Sprintf("credential %q is in a profile's pool", name)
	if len(profiles) > 0 {
		msg = fmt.Sprintf("credential %q is in the pool of profile %s; remove it from the pool first",
			name, strings.Join(profiles, ", "))
	}
	return &core.Error{
		Code:    core.CodeConflict,
		Message: msg,
		Details: map[string]string{"name": name, "profiles": strings.Join(profiles, ",")},
	}
}

func scanCredential(row interface{ Scan(...any) error }) (Credential, error) {
	var (
		c                Credential
		id, kind         string
		expires, rotated sql.NullInt64
		created          int64
	)
	if err := row.Scan(&id, &c.Name, &kind, &c.Provider, &c.Client, &c.Backend, &c.BackendRef,
		&expires, &created, &rotated); err != nil {
		return Credential{}, err
	}
	pid, err := core.ParseCredentialID(id)
	if err != nil {
		return Credential{}, fmt.Errorf("credential row: %w", err)
	}
	c.ID = pid
	c.Kind = core.CredentialKind(kind)
	c.ExpiresAt = timeOrZero(expires)
	c.CreatedAt = time.Unix(0, created).UTC()
	c.RotatedAt = timeOrZero(rotated)
	return c, nil
}

func validateCredential(c Credential) error {
	if err := core.ValidCredentialName(c.Name); err != nil {
		return err
	}
	if err := core.ValidCredentialMeta(c.Kind, c.Provider, c.Client); err != nil {
		return err
	}
	if c.Backend == "" || c.BackendRef == "" {
		return invalidCredential("backend and backend_ref are required")
	}
	return nil
}

func invalidCredential(reason string) *core.Error {
	return core.NewError(core.CodeInvalidArgument, "invalid credential: "+reason)
}

func credentialNotFound(key, value string) *core.Error {
	return &core.Error{
		Code:    core.CodeNotFound,
		Message: fmt.Sprintf("no credential with %s %q", key, value),
		Details: map[string]string{key: value},
	}
}

// nullTime is t as Unix nanoseconds, or NULL when t is zero.
func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixNano()
}

// timeOrZero is the time of n, or the zero time when n is NULL.
func timeOrZero(n sql.NullInt64) time.Time {
	if !n.Valid {
		return time.Time{}
	}
	return time.Unix(0, n.Int64).UTC()
}

// isForeignKeyViolation reports whether err is a SQLite foreign key
// constraint failure. SQLite reports an ON DELETE RESTRICT failure with the
// trigger constraint code, so that code counts when the message names a
// foreign key.
func isForeignKeyViolation(err error) bool {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return false
	}
	switch se.Code() {
	case sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY:
		return true
	case sqlite3.SQLITE_CONSTRAINT_TRIGGER:
		return strings.Contains(se.Error(), "FOREIGN KEY")
	}
	return false
}
