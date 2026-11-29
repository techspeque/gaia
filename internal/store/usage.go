package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// UsageEvent is one upstream response the API-key proxy forwarded (plan
// §2.9): the session and credential it was for, the provider, the model it
// named ("" when none) and its token counts, nil when unknown.
type UsageEvent struct {
	SessionID    core.SessionID
	CredentialID core.CredentialID
	Provider     string
	Model        string
	TokensIn     *int64
	TokensOut    *int64
	At           time.Time
}

// CreateUsageEvent appends e. A zero session or credential id or time, an
// empty provider and a negative count are core.CodeInvalidArgument errors.
func (s *Store) CreateUsageEvent(ctx context.Context, e UsageEvent) error {
	if e.SessionID.IsZero() || e.CredentialID.IsZero() || e.Provider == "" || e.At.IsZero() {
		return core.NewError(core.CodeInvalidArgument, "a usage event needs a session, a credential, a provider and a time")
	}
	if (e.TokensIn != nil && *e.TokensIn < 0) || (e.TokensOut != nil && *e.TokensOut < 0) {
		return core.NewError(core.CodeInvalidArgument, "a usage event's token counts cannot be negative")
	}
	_, err := s.w.ExecContext(ctx,
		`INSERT INTO usage_events (session_id, credential_id, provider, model, tokens_in, tokens_out, ts)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		e.SessionID.String(), e.CredentialID.String(), e.Provider, e.Model,
		nullCount(e.TokensIn), nullCount(e.TokensOut), e.At.UnixNano())
	return err
}

func nullCount(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

// UsageTotal is the usage of one credential and model over a window:
// requests, the sum of the token counts that are known, and how many
// requests had unknown counts (either count NULL).
type UsageTotal struct {
	CredentialID    core.CredentialID
	Provider        string
	Model           string
	Requests        int64
	TokensIn        int64
	TokensOut       int64
	UnknownRequests int64
}

// UsageTotals returns the usage events at or after since (every event when
// since is zero), totalled per credential, provider and model, ordered by
// credential id, provider and model.
func (s *Store) UsageTotals(ctx context.Context, since time.Time) ([]UsageTotal, error) {
	var from int64 = 0
	if !since.IsZero() {
		from = since.UnixNano()
	}
	rows, err := s.r.QueryContext(ctx,
		`SELECT credential_id, provider, model, COUNT(*),
		        COALESCE(SUM(tokens_in), 0), COALESCE(SUM(tokens_out), 0),
		        SUM(tokens_in IS NULL OR tokens_out IS NULL)
		 FROM usage_events WHERE ts >= ?
		 GROUP BY credential_id, provider, model
		 ORDER BY credential_id, provider, model`, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UsageTotal{}
	for rows.Next() {
		var (
			u       UsageTotal
			id      string
			unknown sql.NullInt64
		)
		if err := rows.Scan(&id, &u.Provider, &u.Model, &u.Requests, &u.TokensIn, &u.TokensOut, &unknown); err != nil {
			return nil, err
		}
		if u.CredentialID, err = core.ParseCredentialID(id); err != nil {
			return nil, fmt.Errorf("usage event row: %w", err)
		}
		u.UnknownRequests = unknown.Int64
		out = append(out, u)
	}
	return out, rows.Err()
}
