package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/techspeque/gaia/internal/core"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// SessionToken is a session token as stored: its SHA-256 hash, never the
// token (OVERVIEW §2.2). It may be used only for CredentialID, by its
// session. ExpiresAt and RevokedAt are zero when unset; a token with no
// expiry lives as long as its session.
type SessionToken struct {
	Hash         [32]byte
	SessionID    core.SessionID
	CredentialID core.CredentialID
	CreatedAt    time.Time
	ExpiresAt    time.Time
	RevokedAt    time.Time
}

// TokenGrant is a stored token with what its use is checked against: the
// node and state of its session.
type TokenGrant struct {
	SessionToken
	NodeID       core.NodeID
	SessionState core.SessionState
}

// CreateSessionToken records t, which must name a session and a
// credential. A missing session is core.CodeNotFound; a hash already
// stored is core.CodeConflict. The session's validity is checked in the
// same transaction as the insert, so a token is never stored across a
// removal that would have revoked it: a session that has ended, whose
// profile is removed, or whose credential is removed is core.CodeConflict
// and nothing is written.
func (s *Store) CreateSessionToken(ctx context.Context, t SessionToken) error {
	if t.SessionID.IsZero() || t.CredentialID.IsZero() || t.CreatedAt.IsZero() {
		return core.NewError(core.CodeInvalidArgument, "a session token needs a session, a credential and a creation time")
	}
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var (
		profile sql.NullString
		ended   sql.NullInt64
	)
	err = tx.QueryRowContext(ctx, `SELECT profile, ended_at FROM sessions WHERE id = ?`, t.SessionID.String()).
		Scan(&profile, &ended)
	if errors.Is(err, sql.ErrNoRows) {
		return sessionNotFound(t.SessionID)
	}
	if err != nil {
		return err
	}
	if ended.Valid {
		return core.NewError(core.CodeConflict, "the session has ended; no session token is issued")
	}
	if profile.Valid {
		var one int
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM profiles WHERE name = ?`, profile.String).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return core.NewError(core.CodeConflict, "the session's profile is removed; no session token is issued")
		}
		if err != nil {
			return err
		}
	}
	var one int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM credentials WHERE id = ?`, t.CredentialID.String()).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return core.NewError(core.CodeConflict, "the session's credential is removed; no session token is issued")
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO session_tokens (token_hash, session_id, credential_id, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?)`,
		t.Hash[:], t.SessionID.String(), t.CredentialID.String(), t.CreatedAt.UnixNano(), nullTime(t.ExpiresAt))
	switch {
	case err == nil:
		return tx.Commit()
	case isForeignKeyViolation(err):
		return sessionNotFound(t.SessionID)
	case isPrimaryKeyViolation(err):
		return core.NewError(core.CodeConflict, "a session token with this hash already exists")
	}
	return err
}

// SessionTokenByHash returns the token stored under hash with its
// session's node and state. An unknown hash is core.CodeNotFound.
func (s *Store) SessionTokenByHash(ctx context.Context, hash [32]byte) (TokenGrant, error) {
	var (
		g                 TokenGrant
		sid, cid, nid, st string
		created           int64
		expires, revoked  sql.NullInt64
	)
	err := s.r.QueryRowContext(ctx,
		`SELECT t.session_id, t.credential_id, t.created_at, t.expires_at, t.revoked_at, s.node_id, s.state
		 FROM session_tokens t JOIN sessions s ON s.id = t.session_id WHERE t.token_hash = ?`, hash[:]).
		Scan(&sid, &cid, &created, &expires, &revoked, &nid, &st)
	if errors.Is(err, sql.ErrNoRows) {
		return TokenGrant{}, core.NewError(core.CodeNotFound, "no such session token")
	}
	if err != nil {
		return TokenGrant{}, err
	}
	g.Hash = hash
	if g.SessionID, err = core.ParseSessionID(sid); err != nil {
		return TokenGrant{}, fmt.Errorf("session token row: %w", err)
	}
	if g.CredentialID, err = core.ParseCredentialID(cid); err != nil {
		return TokenGrant{}, fmt.Errorf("session token of session %s: %w", sid, err)
	}
	if g.NodeID, err = core.ParseNodeID(nid); err != nil {
		return TokenGrant{}, fmt.Errorf("session %s: %w", sid, err)
	}
	g.CreatedAt = time.Unix(0, created).UTC()
	g.ExpiresAt, g.RevokedAt = timeOrZero(expires), timeOrZero(revoked)
	g.SessionState = core.SessionState(st)
	return g, nil
}

// RevokeSessionTokens revokes every live token of the session with id at
// at. SetSessionExit and EndLoan do this in their own transaction.
func (s *Store) RevokeSessionTokens(ctx context.Context, id core.SessionID, at time.Time) error {
	return revokeSessionTokens(ctx, s.w, id, at)
}

// revokeSessionTokens is RevokeSessionTokens within ex.
func revokeSessionTokens(ctx context.Context, ex execer, id core.SessionID, at time.Time) error {
	_, err := ex.ExecContext(ctx,
		`UPDATE session_tokens SET revoked_at = ? WHERE session_id = ? AND revoked_at IS NULL`,
		at.UnixNano(), id.String())
	return err
}

// revokeCredentialTokens revokes every live token for the credential with
// id, within ex.
func revokeCredentialTokens(ctx context.Context, ex execer, id core.CredentialID, at time.Time) error {
	_, err := ex.ExecContext(ctx,
		`UPDATE session_tokens SET revoked_at = ? WHERE credential_id = ? AND revoked_at IS NULL`,
		at.UnixNano(), id.String())
	return err
}

// revokeProfileTokens revokes every live token of a session started with
// the profile called name, within ex.
func revokeProfileTokens(ctx context.Context, ex execer, name string, at time.Time) error {
	_, err := ex.ExecContext(ctx,
		`UPDATE session_tokens SET revoked_at = ?
		 WHERE revoked_at IS NULL AND session_id IN (SELECT id FROM sessions WHERE profile = ?)`,
		at.UnixNano(), name)
	return err
}

func isPrimaryKeyViolation(err error) bool {
	var se *sqlite.Error
	return errors.As(err, &se) && se.Code() == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY
}
