package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// The built-in backend's storage (migration 0006). These methods satisfy
// creds.SealedStorage. They move opaque bytes: an envelope that wraps the
// data key, and sealed secrets. Nothing here sees a key or a plaintext.

// BuiltinEnvelope returns the stored envelope, or a core.CodeNotFound
// error when none has been created.
func (s *Store) BuiltinEnvelope(ctx context.Context) ([]byte, error) {
	var env string
	err := s.r.QueryRowContext(ctx, `SELECT envelope FROM builtin_envelope WHERE id = 1`).Scan(&env)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewError(core.CodeNotFound, "the built-in store has no envelope")
	}
	if err != nil {
		return nil, err
	}
	return []byte(env), nil
}

// CreateBuiltinEnvelope stores env, a JSON object. An envelope already
// stored is a core.CodeConflict error and is kept.
func (s *Store) CreateBuiltinEnvelope(ctx context.Context, env []byte) error {
	_, err := s.w.ExecContext(ctx,
		`INSERT INTO builtin_envelope (id, envelope, updated_at) VALUES (1, ?, ?)`,
		string(env), time.Now().UnixNano())
	if isUniqueViolation(err) {
		return core.NewError(core.CodeConflict, "the built-in store already has an envelope")
	}
	return err
}

// ReplaceBuiltinEnvelope replaces the stored envelope with env. No stored
// envelope is a core.CodeNotFound error.
func (s *Store) ReplaceBuiltinEnvelope(ctx context.Context, env []byte) error {
	res, err := s.w.ExecContext(ctx,
		`UPDATE builtin_envelope SET envelope = ?, updated_at = ? WHERE id = 1`,
		string(env), time.Now().UnixNano())
	if err != nil {
		return err
	}
	return oneRow(res, core.NewError(core.CodeNotFound, "the built-in store has no envelope"))
}

// BuiltinSealed returns the sealed secret stored under ref, or a
// core.CodeNotFound error.
func (s *Store) BuiltinSealed(ctx context.Context, ref string) ([]byte, error) {
	var b []byte
	err := s.r.QueryRowContext(ctx, `SELECT sealed FROM builtin_sealed WHERE credential_id = ?`, ref).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, sealedNotFound(ref)
	}
	if err != nil {
		return nil, err
	}
	return b, nil
}

// CreateBuiltinSealed stores sealed under ref. A row already under ref is
// a core.CodeConflict error and is kept.
func (s *Store) CreateBuiltinSealed(ctx context.Context, ref string, sealed []byte) error {
	if ref == "" || len(sealed) == 0 {
		return core.NewError(core.CodeInvalidArgument, "a sealed secret needs a reference and bytes")
	}
	_, err := s.w.ExecContext(ctx,
		`INSERT INTO builtin_sealed (credential_id, sealed, updated_at) VALUES (?, ?, ?)`,
		ref, sealed, time.Now().UnixNano())
	if isUniqueViolation(err) {
		return &core.Error{
			Code:    core.CodeConflict,
			Message: fmt.Sprintf("the built-in store already holds a secret for %s", ref),
			Details: map[string]string{"ref": ref},
		}
	}
	return err
}

// UpdateBuiltinSealed replaces the sealed secret under ref. No row under
// ref is a core.CodeNotFound error.
func (s *Store) UpdateBuiltinSealed(ctx context.Context, ref string, sealed []byte) error {
	if len(sealed) == 0 {
		return core.NewError(core.CodeInvalidArgument, "a sealed secret needs bytes")
	}
	res, err := s.w.ExecContext(ctx,
		`UPDATE builtin_sealed SET sealed = ?, updated_at = ? WHERE credential_id = ?`,
		sealed, time.Now().UnixNano(), ref)
	if err != nil {
		return err
	}
	return oneRow(res, sealedNotFound(ref))
}

// DeleteBuiltinSealed removes the sealed secret under ref. No row under
// ref is a core.CodeNotFound error.
func (s *Store) DeleteBuiltinSealed(ctx context.Context, ref string) error {
	res, err := s.w.ExecContext(ctx, `DELETE FROM builtin_sealed WHERE credential_id = ?`, ref)
	if err != nil {
		return err
	}
	return oneRow(res, sealedNotFound(ref))
}

// oneRow returns notFound when res changed no row.
func oneRow(res sql.Result, notFound error) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return notFound
	}
	return nil
}

func sealedNotFound(ref string) *core.Error {
	return &core.Error{
		Code:    core.CodeNotFound,
		Message: fmt.Sprintf("the built-in store holds no secret for %s", ref),
		Details: map[string]string{"ref": ref},
	}
}
