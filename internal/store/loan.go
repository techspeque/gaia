package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// Loan is the credential a session was lent from its profile's pool.
// CredentialName is the credential's name, "" once the credential is
// removed. EndedAt is zero while the loan is held.
type Loan struct {
	SessionID      core.SessionID
	CredentialID   core.CredentialID
	CredentialName string
	StartedAt      time.Time
	EndedAt        time.Time
}

// LoanCandidate is one credential a session may be lent, in pool order.
// An Exclusive candidate (a login its client refreshes, ADR-0003 rule 8)
// is free only while no live loan holds it; any other is always free.
type LoanCandidate struct {
	ID        core.CredentialID
	Exclusive bool
}

// ErrNoFreeCredential is CreateSessionWithLoan finding every candidate
// held.
var ErrNoFreeCredential = errors.New("no credential of the pool is free")

// CreateSessionWithLoan inserts sess, as CreateSession does, together with
// a loan of the first free candidate, in one transaction, and returns the
// credential lent. The writer takes its lock at BEGIN, so two starts never
// see the same exclusive candidate free. With no candidate free it returns
// ErrNoFreeCredential and writes nothing; with no candidates at all,
// core.CodeInvalidArgument.
func (s *Store) CreateSessionWithLoan(ctx context.Context, sess Session, candidates []LoanCandidate) (core.CredentialID, error) {
	if len(candidates) == 0 {
		return core.CredentialID{}, invalidSession("a loan needs at least one candidate credential")
	}
	if err := validateNewSession(sess); err != nil {
		return core.CredentialID{}, err
	}
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return core.CredentialID{}, err
	}
	defer tx.Rollback()
	var lent core.CredentialID
	for _, c := range candidates {
		if c.ID.IsZero() {
			return core.CredentialID{}, invalidSession("a candidate credential id is zero")
		}
		if !c.Exclusive {
			lent = c.ID
			break
		}
		var held int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM loans WHERE credential_id = ? AND ended_at IS NULL`, c.ID.String()).Scan(&held); err != nil {
			return core.CredentialID{}, err
		}
		if held == 0 {
			lent = c.ID
			break
		}
	}
	if lent.IsZero() {
		return core.CredentialID{}, ErrNoFreeCredential
	}
	if err := insertSession(ctx, tx, sess); err != nil {
		return core.CredentialID{}, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO loans (session_id, credential_id, started_at) VALUES (?, ?, ?)`,
		sess.ID.String(), lent.String(), sess.StartedAt.UnixNano()); err != nil {
		return core.CredentialID{}, err
	}
	if err := tx.Commit(); err != nil {
		return core.CredentialID{}, err
	}
	return lent, nil
}

// EndLoan ends the loan the session with id holds, at at (or at its start,
// if at is earlier), and reports whether one was held. A session with no
// loan, or whose loan has ended, changes nothing. The session's tokens
// are revoked with it: it no longer holds the credential they are for.
func (s *Store) EndLoan(ctx context.Context, id core.SessionID, at time.Time) (bool, error) {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := revokeSessionTokens(ctx, tx, id, at); err != nil {
		return false, err
	}
	ended, err := endLoan(ctx, tx, id, at)
	if err != nil {
		return false, err
	}
	return ended, tx.Commit()
}

// endLoan is EndLoan within tx.
func endLoan(ctx context.Context, tx *sql.Tx, id core.SessionID, at time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx,
		`UPDATE loans SET ended_at = MAX(?, started_at) WHERE session_id = ? AND ended_at IS NULL`,
		at.UnixNano(), id.String())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

const loanQuery = `SELECT l.session_id, l.credential_id, COALESCE(c.name, ''), l.started_at, l.ended_at
	FROM loans l LEFT JOIN credentials c ON c.id = l.credential_id`

// SessionLoan returns the loan of the session with id, and false when it
// has none.
func (s *Store) SessionLoan(ctx context.Context, id core.SessionID) (Loan, bool, error) {
	l, err := scanLoan(s.r.QueryRowContext(ctx, loanQuery+` WHERE l.session_id = ?`, id.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return Loan{}, false, nil
	}
	if err != nil {
		return Loan{}, false, err
	}
	return l, true, nil
}

// SessionLoans returns every loan, by session id.
func (s *Store) SessionLoans(ctx context.Context) (map[core.SessionID]Loan, error) {
	rows, err := s.r.QueryContext(ctx, loanQuery)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[core.SessionID]Loan{}
	for rows.Next() {
		l, err := scanLoan(rows)
		if err != nil {
			return nil, err
		}
		out[l.SessionID] = l
	}
	return out, rows.Err()
}

func scanLoan(row interface{ Scan(...any) error }) (Loan, error) {
	var (
		l        Loan
		sid, cid string
		started  int64
		ended    sql.NullInt64
	)
	if err := row.Scan(&sid, &cid, &l.CredentialName, &started, &ended); err != nil {
		return Loan{}, err
	}
	var err error
	if l.SessionID, err = core.ParseSessionID(sid); err != nil {
		return Loan{}, fmt.Errorf("loan row: %w", err)
	}
	if l.CredentialID, err = core.ParseCredentialID(cid); err != nil {
		return Loan{}, fmt.Errorf("loan of session %s: %w", sid, err)
	}
	l.StartedAt = time.Unix(0, started).UTC()
	if ended.Valid {
		l.EndedAt = time.Unix(0, ended.Int64).UTC()
	}
	return l, nil
}
