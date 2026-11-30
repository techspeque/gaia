package store

import (
	"context"
	"crypto/sha256"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

func tokenHash(b byte) [32]byte { return sha256.Sum256([]byte{b}) }

// lendToken records session b with a loan of cred and a token for it.
func lendToken(t *testing.T, s *Store, b byte, profile string, cred core.CredentialID) [32]byte {
	t.Helper()
	sess := testSession(b)
	sess.Profile = profile
	mustLend(t, s, sess, []LoanCandidate{{ID: cred}})
	h := tokenHash(b)
	if err := s.CreateSessionToken(context.Background(), SessionToken{
		Hash: h, SessionID: sess.ID, CredentialID: cred, CreatedAt: sess.StartedAt,
	}); err != nil {
		t.Fatal(err)
	}
	return h
}

func grant(t *testing.T, s *Store, h [32]byte) TokenGrant {
	t.Helper()
	g, err := s.SessionTokenByHash(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestSessionTokenCreateAndLookup(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t, stateDir(t))
	fixture(t, s)
	h := lendToken(t, s, 1, "", credID(4))
	g := grant(t, s, h)
	if g.SessionID != sessionID(1) || g.CredentialID != credID(4) || g.NodeID != nodeID(1) ||
		g.SessionState != core.SessionStarting || !g.RevokedAt.IsZero() || !g.ExpiresAt.IsZero() ||
		!g.CreatedAt.Equal(testSession(1).StartedAt) {
		t.Errorf("grant %+v", g)
	}
	_, err := s.SessionTokenByHash(ctx, tokenHash(9))
	wantCode(t, err, core.CodeNotFound)
	wantCode(t, s.CreateSessionToken(ctx, SessionToken{Hash: h, SessionID: sessionID(1), CredentialID: credID(4), CreatedAt: t0}),
		core.CodeConflict)
	wantCode(t, s.CreateSessionToken(ctx, SessionToken{Hash: tokenHash(2), SessionID: sessionID(7), CredentialID: credID(4), CreatedAt: t0}),
		core.CodeNotFound)
	wantCode(t, s.CreateSessionToken(ctx, SessionToken{Hash: tokenHash(2), SessionID: sessionID(1), CreatedAt: t0}),
		core.CodeInvalidArgument)
}

// TestSessionTokenHashOnly: the table takes 32-byte blobs only, so no
// token fits in it.
func TestSessionTokenHashOnly(t *testing.T) {
	s := mustOpen(t, stateDir(t))
	fixture(t, s)
	mustLend(t, s, testSession(1), []LoanCandidate{{ID: credID(4)}})
	for _, v := range []any{"gaia_st_" + string(make([]byte, 43)), []byte("short"), make([]byte, 64)} {
		_, err := s.w.Exec(`INSERT INTO session_tokens (token_hash, session_id, credential_id, created_at) VALUES (?, ?, ?, ?)`,
			v, sessionID(1).String(), credID(4).String(), t0.UnixNano())
		if err == nil {
			t.Errorf("token_hash %T of %d accepted", v, lenOf(v))
		}
	}
}

func lenOf(v any) int {
	switch x := v.(type) {
	case string:
		return len(x)
	case []byte:
		return len(x)
	}
	return 0
}

// TestSessionTokenRevocation: each way a session stops using its
// credential revokes its token, and only its own.
func TestSessionTokenRevocation(t *testing.T) {
	ctx := context.Background()
	at := t0.Add(time.Hour)
	for name, c := range map[string]struct {
		revoke func(t *testing.T, s *Store)
	}{
		"session exit": {func(t *testing.T, s *Store) {
			wantNil(t, s.SetSessionExit(ctx, sessionID(1), SessionExit{State: core.SessionFailed, EndedAt: at}))
		}},
		"end loan": {func(t *testing.T, s *Store) {
			_, err := s.EndLoan(ctx, sessionID(1), at)
			wantNil(t, err)
		}},
		"revoke": {func(t *testing.T, s *Store) { wantNil(t, s.RevokeSessionTokens(ctx, sessionID(1), at)) }},
		"profile removed": {func(t *testing.T, s *Store) {
			p, err := s.GetProfileByName(ctx, "api")
			wantNil(t, err)
			wantNil(t, s.DeleteProfile(ctx, p.ID))
		}},
		"credential removed": {func(t *testing.T, s *Store) {
			p, err := s.GetProfileByName(ctx, "api")
			wantNil(t, err)
			wantNil(t, s.DeleteProfile(ctx, p.ID))
			wantNil(t, s.RevokeSessionTokens(ctx, sessionID(9), at)) // no-op
			wantNil(t, s.DeleteCredential(ctx, credID(4)))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s := mustOpen(t, stateDir(t))
			fixture(t, s)
			wantNil(t, s.CreateProfile(ctx, testProfile(1, "api", core.SurfaceClaudeCode, credID(4))))
			mine := lendToken(t, s, 1, "api", credID(4))
			other := lendToken(t, s, 2, "", credID(5))
			c.revoke(t, s)
			if g := grant(t, s, mine); g.RevokedAt.IsZero() {
				t.Errorf("token not revoked: %+v", g)
			}
			if g := grant(t, s, other); !g.RevokedAt.IsZero() {
				t.Errorf("another session's token revoked: %+v", g)
			}
		})
	}
}

// TestSessionTokenNotIssuedAcrossRemoval: a token for a session whose
// profile or credential was removed after its loan, or that has ended, is
// refused and nothing is stored (f-040).
func TestSessionTokenNotIssuedAcrossRemoval(t *testing.T) {
	ctx := context.Background()
	for name, remove := range map[string]func(t *testing.T, s *Store){
		"profile removed": func(t *testing.T, s *Store) {
			p, err := s.GetProfileByName(ctx, "api")
			wantNil(t, err)
			wantNil(t, s.DeleteProfile(ctx, p.ID))
		},
		"credential removed": func(t *testing.T, s *Store) {
			p, err := s.GetProfileByName(ctx, "api")
			wantNil(t, err)
			wantNil(t, s.DeleteProfile(ctx, p.ID))
			wantNil(t, s.DeleteCredential(ctx, credID(4)))
		},
		"session ended": func(t *testing.T, s *Store) {
			wantNil(t, s.SetSessionExit(ctx, sessionID(1), SessionExit{State: core.SessionFailed, EndedAt: t0.Add(time.Hour)}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := mustOpen(t, stateDir(t))
			fixture(t, s)
			wantNil(t, s.CreateProfile(ctx, testProfile(1, "api", core.SurfaceClaudeCode, credID(4))))
			sess := testSession(1)
			sess.Profile = "api"
			mustLend(t, s, sess, []LoanCandidate{{ID: credID(4)}})
			remove(t, s)
			wantCode(t, s.CreateSessionToken(ctx, SessionToken{
				Hash: tokenHash(1), SessionID: sess.ID, CredentialID: credID(4), CreatedAt: sess.StartedAt,
			}), core.CodeConflict)
			_, err := s.SessionTokenByHash(ctx, tokenHash(1))
			wantCode(t, err, core.CodeNotFound)
		})
	}
}

// TestDeleteCredentialRevokesItsTokens: a credential no pool names, whose
// session token is still live, takes the token with it.
func TestDeleteCredentialRevokesItsTokens(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t, stateDir(t))
	fixture(t, s)
	h := lendToken(t, s, 1, "", credID(4))
	wantNil(t, s.DeleteCredential(ctx, credID(4)))
	if g := grant(t, s, h); g.RevokedAt.IsZero() {
		t.Errorf("token of a removed credential not revoked: %+v", g)
	}
}

func wantNil(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
