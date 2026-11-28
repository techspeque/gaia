package store

import (
	"context"
	"fmt"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// CredentialEvent records an add, rotate or remove of a credential: the
// time, the action, the credential's id and its name then, and the machine
// the command ran on (ADR-0003 rule 7). It holds no secret.
type CredentialEvent struct {
	CredentialID   core.CredentialID
	CredentialName string
	Action         string
	Machine        string
	At             time.Time
}

// CreateCredentialEvent appends e. An action other than add, rotate or
// remove, a zero id or time, and an empty name or machine are
// core.CodeInvalidArgument errors.
func (s *Store) CreateCredentialEvent(ctx context.Context, e CredentialEvent) error {
	switch e.Action {
	case core.CredentialAdded, core.CredentialRotated, core.CredentialRemoved:
	default:
		return core.NewError(core.CodeInvalidArgument, fmt.Sprintf("invalid credential event action %q", e.Action))
	}
	if e.CredentialID.IsZero() || e.CredentialName == "" || e.Machine == "" || e.At.IsZero() {
		return core.NewError(core.CodeInvalidArgument, "a credential event needs an id, a name, a machine and a time")
	}
	_, err := s.w.ExecContext(ctx,
		`INSERT INTO credential_events (credential_id, credential_name, action, machine, ts) VALUES (?, ?, ?, ?, ?)`,
		e.CredentialID.String(), e.CredentialName, e.Action, e.Machine, e.At.UnixNano())
	return err
}

// ListCredentialEvents returns every credential event, oldest first.
func (s *Store) ListCredentialEvents(ctx context.Context) ([]CredentialEvent, error) {
	rows, err := s.r.QueryContext(ctx,
		`SELECT credential_id, credential_name, action, machine, ts FROM credential_events ORDER BY ts, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CredentialEvent{}
	for rows.Next() {
		var (
			e  CredentialEvent
			id string
			ts int64
		)
		if err := rows.Scan(&id, &e.CredentialName, &e.Action, &e.Machine, &ts); err != nil {
			return nil, err
		}
		if e.CredentialID, err = core.ParseCredentialID(id); err != nil {
			return nil, fmt.Errorf("credential event row: %w", err)
		}
		e.At = time.Unix(0, ts).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}
