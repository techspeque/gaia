package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

func excl(ids ...core.CredentialID) []LoanCandidate {
	out := make([]LoanCandidate, len(ids))
	for i, id := range ids {
		out[i] = LoanCandidate{ID: id, Exclusive: true}
	}
	return out
}

func mustLend(t *testing.T, s *Store, sess Session, c []LoanCandidate) core.CredentialID {
	t.Helper()
	id, err := s.CreateSessionWithLoan(context.Background(), sess, c)
	if err != nil {
		t.Fatalf("CreateSessionWithLoan(%s): %v", sess.ID, err)
	}
	return id
}

// TestLendExclusiveInOrder: exclusive candidates are lent first free in
// pool order; with none free nothing is written; an ended loan frees its
// credential.
func TestLendExclusiveInOrder(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t, stateDir(t))
	fixture(t, s)
	pool := excl(credID(1), credID(2))
	if got := mustLend(t, s, testSession(1), pool); got != credID(1) {
		t.Errorf("first lend: %s", got)
	}
	if got := mustLend(t, s, testSession(2), pool); got != credID(2) {
		t.Errorf("second lend: %s", got)
	}
	_, err := s.CreateSessionWithLoan(ctx, testSession(3), pool)
	if !errors.Is(err, ErrNoFreeCredential) {
		t.Fatalf("third lend: %v", err)
	}
	if _, err := s.GetSession(ctx, sessionID(3)); !errors.Is(err, core.NewError(core.CodeNotFound, "")) {
		t.Errorf("a refused lend left a session: %v", err)
	}
	if _, ok, _ := s.SessionLoan(ctx, sessionID(3)); ok {
		t.Error("a refused lend left a loan")
	}

	// The session's end ends its loan in the same write.
	end := testSession(1).StartedAt.Add(time.Minute)
	if err := s.SetSessionExit(ctx, sessionID(1), SessionExit{State: core.SessionFailed, EndedAt: end}); err != nil {
		t.Fatal(err)
	}
	l, ok, err := s.SessionLoan(ctx, sessionID(1))
	if err != nil || !ok || !l.EndedAt.Equal(end) || l.CredentialName != "claude-a" {
		t.Fatalf("ended loan %+v %v %v", l, ok, err)
	}
	if got := mustLend(t, s, testSession(3), pool); got != credID(1) {
		t.Errorf("lend after the end: %s", got)
	}
}

// TestLendSharedAlwaysFree: a non-exclusive candidate is lent to every
// session.
func TestLendSharedAlwaysFree(t *testing.T) {
	s := mustOpen(t, stateDir(t))
	fixture(t, s)
	pool := []LoanCandidate{{ID: credID(1)}}
	for b := byte(1); b <= 3; b++ {
		if got := mustLend(t, s, testSession(b), pool); got != credID(1) {
			t.Errorf("lend %d: %s", b, got)
		}
	}
	loans, err := s.SessionLoans(context.Background())
	if err != nil || len(loans) != 3 {
		t.Fatalf("loans %v %v", loans, err)
	}
}

// TestLendRefusals: no candidates, or an invalid session, write nothing.
func TestLendRefusals(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t, stateDir(t))
	if _, err := s.CreateSessionWithLoan(ctx, testSession(1), nil); !errors.Is(err, core.NewError(core.CodeInvalidArgument, "")) {
		t.Errorf("no candidates: %v", err)
	}
	bad := testSession(1)
	bad.State = core.SessionRunning
	if _, err := s.CreateSessionWithLoan(ctx, bad, excl(credID(1))); !errors.Is(err, core.NewError(core.CodeInvalidArgument, "")) {
		t.Errorf("running session: %v", err)
	}
	mustCreate(t, s, testSession(2))
	if _, err := s.CreateSessionWithLoan(ctx, testSession(2), excl(credID(1))); !errors.Is(err, core.NewError(core.CodeConflict, "")) {
		t.Errorf("duplicate session: %v", err)
	}
	if l, err := s.SessionLoans(ctx); err != nil || len(l) != 0 {
		t.Errorf("loans %v %v", l, err)
	}
}

// TestEndLoan: ends a held loan once; a session with none changes nothing;
// the name falls back to "" once the credential is removed.
func TestEndLoan(t *testing.T) {
	ctx := context.Background()
	dir := stateDir(t)
	s := mustOpen(t, dir)
	fixture(t, s)
	mustLend(t, s, testSession(1), excl(credID(3)))
	at := testSession(1).StartedAt.Add(time.Hour)
	if ended, err := s.EndLoan(ctx, sessionID(1), at); err != nil || !ended {
		t.Fatalf("EndLoan: %v %v", ended, err)
	}
	if ended, err := s.EndLoan(ctx, sessionID(1), at.Add(time.Hour)); err != nil || ended {
		t.Errorf("EndLoan again: %v %v", ended, err)
	}
	if ended, err := s.EndLoan(ctx, sessionID(9), at); err != nil || ended {
		t.Errorf("EndLoan of no loan: %v %v", ended, err)
	}
	// An end before the start is clamped to the start.
	mustLend(t, s, testSession(2), excl(credID(3)))
	if _, err := s.EndLoan(ctx, sessionID(2), time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteCredential(ctx, credID(3)); err != nil {
		t.Fatal(err)
	}
	// Loans survive a reopen.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = mustOpen(t, dir)
	loans, err := s.SessionLoans(ctx)
	if err != nil {
		t.Fatal(err)
	}
	l1, l2 := loans[sessionID(1)], loans[sessionID(2)]
	if !l1.EndedAt.Equal(at) || l1.CredentialID != credID(3) || l1.CredentialName != "" {
		t.Errorf("loan 1 %+v", l1)
	}
	if !l2.EndedAt.Equal(testSession(2).StartedAt) {
		t.Errorf("loan 2 %+v", l2)
	}
}

// TestHeldLoanSurvivesReopen: a held exclusive loan still blocks after a
// reopen.
func TestHeldLoanSurvivesReopen(t *testing.T) {
	dir := stateDir(t)
	s := mustOpen(t, dir)
	fixture(t, s)
	mustLend(t, s, testSession(1), excl(credID(3)))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = mustOpen(t, dir)
	if _, err := s.CreateSessionWithLoan(context.Background(), testSession(2), excl(credID(3))); !errors.Is(err, ErrNoFreeCredential) {
		t.Errorf("lend after reopen: %v", err)
	}
}
