package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// Profile is a profile as stored (OVERVIEW §2.2). Pool holds credential ids
// in lending order. Argv is the default argv, empty when none; Env is the
// environment template.
type Profile struct {
	ID        core.ProfileID
	Name      string
	Surface   core.SurfaceName
	Pool      []core.CredentialID
	Argv      []string
	Env       map[string]string
	CreatedAt time.Time
	UpdatedAt time.Time
}

const profileColumns = `id, name, surface, argv, env, created_at, updated_at`

// CreateProfile inserts p and its pool. The pool is checked against the
// stored credentials (core.ValidateProfile): an invalid pool is a
// core.CodeInvalidArgument error, a pool credential that does not exist is
// core.CodeNotFound, and a duplicate id or name is core.CodeConflict. On
// any error nothing is written.
func (s *Store) CreateProfile(ctx context.Context, p Profile) error {
	if p.ID.IsZero() {
		return invalidProfile("id is zero")
	}
	if p.CreatedAt.IsZero() || p.UpdatedAt.IsZero() {
		return invalidProfile("created_at and updated_at are required")
	}
	argv, env, err := encodeProfile(p)
	if err != nil {
		return err
	}
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := checkPool(ctx, tx, p); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO profiles (`+profileColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		p.ID.String(), p.Name, string(p.Surface), argv, env, p.CreatedAt.UnixNano(), p.UpdatedAt.UnixNano())
	if isUniqueViolation(err) {
		return &core.Error{
			Code:    core.CodeConflict,
			Message: fmt.Sprintf("a profile with id %s or name %q already exists", p.ID, p.Name),
			Details: map[string]string{"id": p.ID.String(), "name": p.Name},
		}
	}
	if err != nil {
		return err
	}
	if err := writePool(ctx, tx, p); err != nil {
		return err
	}
	return tx.Commit()
}

// GetProfile returns the profile with id, or a core.CodeNotFound error.
func (s *Store) GetProfile(ctx context.Context, id core.ProfileID) (Profile, error) {
	return s.getProfile(ctx, `id = ?`, id.String(), "id")
}

// GetProfileByName returns the profile named name, or a core.CodeNotFound
// error.
func (s *Store) GetProfileByName(ctx context.Context, name string) (Profile, error) {
	return s.getProfile(ctx, `name = ?`, name, "name")
}

func (s *Store) getProfile(ctx context.Context, where, arg, key string) (Profile, error) {
	tx, err := s.r.BeginTx(ctx, nil)
	if err != nil {
		return Profile{}, err
	}
	defer tx.Rollback()
	p, err := scanProfile(tx.QueryRowContext(ctx, `SELECT `+profileColumns+` FROM profiles WHERE `+where, arg))
	if errors.Is(err, sql.ErrNoRows) {
		return Profile{}, profileNotFound(key, arg)
	}
	if err != nil {
		return Profile{}, err
	}
	pools, err := readPools(ctx, tx, p.ID.String())
	if err != nil {
		return Profile{}, err
	}
	p.Pool = pools[p.ID]
	return p, nil
}

// ListProfiles returns every profile, by name.
func (s *Store) ListProfiles(ctx context.Context) ([]Profile, error) {
	tx, err := s.r.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT `+profileColumns+` FROM profiles ORDER BY name`)
	if err != nil {
		return nil, err
	}
	out := []Profile{}
	for rows.Next() {
		p, err := scanProfile(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	pools, err := readPools(ctx, tx, "")
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Pool = pools[out[i].ID]
	}
	return out, nil
}

// UpdateProfile replaces the name, surface, pool, argv, env and update
// time of the profile with p.ID, checked as CreateProfile checks a new
// one. A missing profile is core.CodeNotFound. On any error nothing
// changes.
func (s *Store) UpdateProfile(ctx context.Context, p Profile) error {
	if p.UpdatedAt.IsZero() {
		return invalidProfile("updated_at is required")
	}
	argv, env, err := encodeProfile(p)
	if err != nil {
		return err
	}
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := checkPool(ctx, tx, p); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE profiles SET name = ?, surface = ?, argv = ?, env = ?, updated_at = ? WHERE id = ?`,
		p.Name, string(p.Surface), argv, env, p.UpdatedAt.UnixNano(), p.ID.String())
	if isUniqueViolation(err) {
		return &core.Error{
			Code:    core.CodeConflict,
			Message: fmt.Sprintf("a profile named %q already exists", p.Name),
			Details: map[string]string{"name": p.Name},
		}
	}
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return profileNotFound("id", p.ID.String())
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM pool_entries WHERE profile_id = ?`, p.ID.String()); err != nil {
		return err
	}
	if err := writePool(ctx, tx, p); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteProfile removes the profile with id and its pool. A missing
// profile is core.CodeNotFound. Every session token of a session started
// with the profile's name is revoked with it, at the time of the call.
func (s *Store) DeleteProfile(ctx context.Context, id core.ProfileID) error {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var name string
	err = tx.QueryRowContext(ctx, `SELECT name FROM profiles WHERE id = ?`, id.String()).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return profileNotFound("id", id.String())
	}
	if err != nil {
		return err
	}
	if err := revokeProfileTokens(ctx, tx, name, time.Now().UTC()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM profiles WHERE id = ?`, id.String()); err != nil {
		return err
	}
	return tx.Commit()
}

// encodeProfile checks p's own fields and encodes its argv and env.
func encodeProfile(p Profile) (argv, env string, err error) {
	if err := core.ValidProfileName(p.Name); err != nil {
		return "", "", err
	}
	if len(p.Argv) > 0 {
		if err := core.ValidArgv(p.Argv); err != nil {
			return "", "", err
		}
	}
	if err := core.ValidEnvTemplate(p.Env); err != nil {
		return "", "", err
	}
	a := p.Argv
	if a == nil {
		a = []string{}
	}
	e := p.Env
	if e == nil {
		e = map[string]string{}
	}
	ab, err := json.Marshal(a)
	if err != nil {
		return "", "", err
	}
	eb, err := json.Marshal(e)
	if err != nil {
		return "", "", err
	}
	return string(ab), string(eb), nil
}

// checkPool resolves p's pool against the stored credentials and checks it
// with core.ValidateProfile.
func checkPool(ctx context.Context, tx *sql.Tx, p Profile) error {
	pool := make([]core.PoolCredential, 0, len(p.Pool))
	for _, id := range p.Pool {
		var c core.PoolCredential
		var kind string
		err := tx.QueryRowContext(ctx, `SELECT name, kind, provider, client FROM credentials WHERE id = ?`,
			id.String()).Scan(&c.Name, &kind, &c.Provider, &c.Client)
		if errors.Is(err, sql.ErrNoRows) {
			return credentialNotFound("id", id.String())
		}
		if err != nil {
			return err
		}
		c.Kind = core.CredentialKind(kind)
		pool = append(pool, c)
	}
	return core.ValidateProfile(p.Surface, pool)
}

func writePool(ctx context.Context, tx *sql.Tx, p Profile) error {
	for i, id := range p.Pool {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO pool_entries (profile_id, position, credential_id) VALUES (?, ?, ?)`,
			p.ID.String(), i, id.String()); err != nil {
			return err
		}
	}
	return nil
}

// readPools returns the pools of every profile, or of the profile with id
// profileID when it is not "", each in position order.
func readPools(ctx context.Context, tx *sql.Tx, profileID string) (map[core.ProfileID][]core.CredentialID, error) {
	q := `SELECT profile_id, credential_id FROM pool_entries`
	var args []any
	if profileID != "" {
		q += ` WHERE profile_id = ?`
		args = append(args, profileID)
	}
	rows, err := tx.QueryContext(ctx, q+` ORDER BY profile_id, position`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[core.ProfileID][]core.CredentialID{}
	for rows.Next() {
		var ps, cs string
		if err := rows.Scan(&ps, &cs); err != nil {
			return nil, err
		}
		pid, err := core.ParseProfileID(ps)
		if err != nil {
			return nil, fmt.Errorf("pool entry: %w", err)
		}
		cid, err := core.ParseCredentialID(cs)
		if err != nil {
			return nil, fmt.Errorf("pool entry: %w", err)
		}
		out[pid] = append(out[pid], cid)
	}
	return out, rows.Err()
}

func scanProfile(row interface{ Scan(...any) error }) (Profile, error) {
	var (
		p                Profile
		id, surface      string
		argv, env        string
		created, updated int64
	)
	if err := row.Scan(&id, &p.Name, &surface, &argv, &env, &created, &updated); err != nil {
		return Profile{}, err
	}
	pid, err := core.ParseProfileID(id)
	if err != nil {
		return Profile{}, fmt.Errorf("profile row: %w", err)
	}
	p.ID = pid
	p.Surface = core.SurfaceName(surface)
	if err := json.Unmarshal([]byte(argv), &p.Argv); err != nil {
		return Profile{}, fmt.Errorf("profile %s argv: %w", id, err)
	}
	if err := json.Unmarshal([]byte(env), &p.Env); err != nil {
		return Profile{}, fmt.Errorf("profile %s env: %w", id, err)
	}
	p.CreatedAt = time.Unix(0, created).UTC()
	p.UpdatedAt = time.Unix(0, updated).UTC()
	return p, nil
}

func invalidProfile(reason string) *core.Error {
	return core.NewError(core.CodeInvalidArgument, "invalid profile: "+reason)
}

func profileNotFound(key, value string) *core.Error {
	return &core.Error{
		Code:    core.CodeNotFound,
		Message: fmt.Sprintf("no profile with %s %q", key, value),
		Details: map[string]string{key: value},
	}
}
