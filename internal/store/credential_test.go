package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

func credID(b byte) core.CredentialID {
	var r [16]byte
	r[0], r[15] = 0xc0, b
	return core.NewCredentialID(r)
}

func profID(b byte) core.ProfileID {
	var r [16]byte
	r[0], r[15] = 0xf0, b
	return core.NewProfileID(r)
}

var t0 = time.Date(2026, 11, 28, 9, 0, 0, 123456789, time.UTC)

func subCred(b byte, name, provider, client string) Credential {
	return Credential{
		ID: credID(b), Name: name, Kind: core.KindSubscription, Provider: provider, Client: client,
		Backend: "builtin", BackendRef: "ref-" + name, CreatedAt: t0.Add(time.Duration(b) * time.Second),
	}
}

func keyCred(b byte, name, provider string) Credential {
	return Credential{
		ID: credID(b), Name: name, Kind: core.KindAPIKey, Provider: provider,
		Backend: "builtin", BackendRef: "ref-" + name, CreatedAt: t0.Add(time.Duration(b) * time.Second),
	}
}

func mustCred(t *testing.T, s *Store, c Credential) {
	t.Helper()
	if err := s.CreateCredential(context.Background(), c); err != nil {
		t.Fatalf("CreateCredential(%s): %v", c.Name, err)
	}
}

func testProfile(b byte, name string, surface core.SurfaceName, pool ...core.CredentialID) Profile {
	return Profile{
		ID: profID(b), Name: name, Surface: surface, Pool: pool,
		Argv: []string{"claude", "-p"}, Env: map[string]string{"A": "1"},
		CreatedAt: t0, UpdatedAt: t0,
	}
}

// fixture writes claude-a, claude-b (subscriptions for claude), chatgpt
// (opencode), anthropic-key and openai-key.
func fixture(t *testing.T, s *Store) {
	t.Helper()
	mustCred(t, s, subCred(1, "claude-a", "anthropic", "claude"))
	mustCred(t, s, subCred(2, "claude-b", "anthropic", "claude"))
	mustCred(t, s, subCred(3, "chatgpt", "openai", "opencode"))
	mustCred(t, s, keyCred(4, "anthropic-key", "anthropic"))
	mustCred(t, s, keyCred(5, "openai-key", "openai"))
}

func TestCredentialCRUD(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t, stateDir(t))
	if l, err := s.ListCredentials(ctx); err != nil || l == nil || len(l) != 0 {
		t.Fatalf("empty list = %#v, %v", l, err)
	}
	a := subCred(1, "claude-a", "anthropic", "claude")
	a.ExpiresAt = t0.Add(365 * 24 * time.Hour)
	k := keyCred(2, "anthropic-key", "anthropic")
	mustCred(t, s, a)
	mustCred(t, s, k)

	for _, want := range []Credential{a, k} {
		got, err := s.GetCredential(ctx, want.ID)
		if err != nil || got != want {
			t.Errorf("GetCredential = %+v, %v; want %+v", got, err, want)
		}
		got, err = s.GetCredentialByName(ctx, want.Name)
		if err != nil || got != want {
			t.Errorf("GetCredentialByName = %+v, %v", got, err)
		}
	}
	l, err := s.ListCredentials(ctx)
	if err != nil || len(l) != 2 || l[0].Name != "anthropic-key" || l[1].Name != "claude-a" {
		t.Fatalf("list = %+v, %v", l, err)
	}

	// Rotation: new reference and expiry, rotated_at set.
	r := a
	r.BackendRef = "ref-2"
	r.RotatedAt = t0.Add(time.Hour)
	r.ExpiresAt = time.Time{}
	r.Name = "claude-main"
	if err := s.UpdateCredential(ctx, r); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetCredential(ctx, a.ID); got != r {
		t.Errorf("after update = %+v, want %+v", got, r)
	}

	// Kind, provider and client are fixed.
	for name, mut := range map[string]func(*Credential){
		"kind":     func(c *Credential) { c.Kind = core.KindAPIKey; c.Client = "" },
		"provider": func(c *Credential) { c.Provider = "openai"; c.Client = "opencode" },
	} {
		c := r
		mut(&c)
		wantCode(t, s.UpdateCredential(ctx, c), core.CodeInvalidArgument)
		if got, _ := s.GetCredential(ctx, a.ID); got != r {
			t.Errorf("%s change altered the row: %+v", name, got)
		}
	}
	wantCode(t, s.UpdateCredential(ctx, keyCred(9, "ghost", "openai")), core.CodeNotFound)
	taken := r
	taken.Name = "anthropic-key"
	wantCode(t, s.UpdateCredential(ctx, taken), core.CodeConflict)

	if err := s.DeleteCredential(ctx, k.ID); err != nil {
		t.Fatal(err)
	}
	wantCode(t, s.DeleteCredential(ctx, k.ID), core.CodeNotFound)
	_, err = s.GetCredential(ctx, k.ID)
	wantCode(t, err, core.CodeNotFound)
	_, err = s.GetCredentialByName(ctx, "anthropic-key")
	wantCode(t, err, core.CodeNotFound)
}

func TestCredentialCreateRefusals(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t, stateDir(t))
	mustCred(t, s, keyCred(1, "k", "openai"))
	wantCode(t, s.CreateCredential(ctx, keyCred(1, "other", "openai")), core.CodeConflict)
	wantCode(t, s.CreateCredential(ctx, keyCred(2, "k", "openai")), core.CodeConflict)
	for name, c := range map[string]Credential{
		"zero id":        {Name: "x", Kind: core.KindAPIKey, Provider: "openai", Backend: "b", BackendRef: "r", CreatedAt: t0},
		"zero created":   {ID: credID(3), Name: "x", Kind: core.KindAPIKey, Provider: "openai", Backend: "b", BackendRef: "r"},
		"bad name":       func() Credential { c := keyCred(3, "X", "openai"); return c }(),
		"bad kind":       func() Credential { c := keyCred(3, "x", "openai"); c.Kind = "oauth"; return c }(),
		"bad provider":   keyCred(3, "x", "azure"),
		"key w/ client":  func() Credential { c := keyCred(3, "x", "openai"); c.Client = "opencode"; return c }(),
		"wrong client":   subCred(3, "x", "anthropic", "opencode"),
		"no client":      subCred(3, "x", "anthropic", ""),
		"no backend":     func() Credential { c := keyCred(3, "x", "openai"); c.Backend = ""; return c }(),
		"no backend ref": func() Credential { c := keyCred(3, "x", "openai"); c.BackendRef = ""; return c }(),
	} {
		wantCode(t, s.CreateCredential(ctx, c), core.CodeInvalidArgument)
		if l, _ := s.ListCredentials(ctx); len(l) != 1 {
			t.Errorf("%s: wrote a row", name)
		}
	}
}

func TestProfileCRUDAndPoolOrder(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t, stateDir(t))
	fixture(t, s)
	if l, err := s.ListProfiles(ctx); err != nil || l == nil || len(l) != 0 {
		t.Fatalf("empty list = %#v, %v", l, err)
	}
	// The pool's order is not id or name order, so a round trip proves it.
	p := testProfile(1, "max", core.SurfaceClaudeCode, credID(2), credID(1))
	if err := s.CreateProfile(ctx, p); err != nil {
		t.Fatal(err)
	}
	q := testProfile(2, "api", core.SurfaceClaudeCode, credID(4))
	q.Argv, q.Env = nil, nil
	if err := s.CreateProfile(ctx, q); err != nil {
		t.Fatal(err)
	}

	same := func(got, want Profile) {
		t.Helper()
		if want.Argv == nil {
			want.Argv = []string{}
		}
		if want.Env == nil {
			want.Env = map[string]string{}
		}
		if got.ID != want.ID || got.Name != want.Name || got.Surface != want.Surface ||
			!slices.Equal(got.Pool, want.Pool) || !slices.Equal(got.Argv, want.Argv) ||
			len(got.Env) != len(want.Env) || !got.CreatedAt.Equal(want.CreatedAt) || !got.UpdatedAt.Equal(want.UpdatedAt) {
			t.Errorf("profile = %+v, want %+v", got, want)
		}
		for k, v := range want.Env {
			if got.Env[k] != v {
				t.Errorf("env %s = %q, want %q", k, got.Env[k], v)
			}
		}
	}
	got, err := s.GetProfile(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	same(got, p)
	got, err = s.GetProfileByName(ctx, "api")
	if err != nil {
		t.Fatal(err)
	}
	same(got, q)
	l, err := s.ListProfiles(ctx)
	if err != nil || len(l) != 2 {
		t.Fatalf("list = %+v, %v", l, err)
	}
	same(l[0], q) // by name: api, max
	same(l[1], p)

	// Survives a reopen.
	dir := stateDir(t)
	s2 := mustOpen(t, dir)
	fixture(t, s2)
	three := testProfile(3, "three", core.SurfaceClaudeCode, credID(2), credID(1))
	if err := s2.CreateProfile(ctx, three); err != nil {
		t.Fatal(err)
	}
	if err := s2.Close(); err != nil {
		t.Fatal(err)
	}
	s3 := mustOpen(t, dir)
	if got, err := s3.GetProfile(ctx, three.ID); err != nil || !slices.Equal(got.Pool, []core.CredentialID{credID(2), credID(1)}) {
		t.Errorf("after reopen pool = %v, %v", got.Pool, err)
	}

	// Update replaces the pool and its order.
	p.Pool = []core.CredentialID{credID(1), credID(2)}
	p.Name = "max2"
	p.Env = map[string]string{"B": "2"}
	p.UpdatedAt = t0.Add(time.Minute)
	if err := s.UpdateProfile(ctx, p); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetProfile(ctx, p.ID)
	same(got, p)
	wantCode(t, s.UpdateProfile(ctx, testProfile(9, "ghost", core.SurfaceClaudeCode, credID(1))), core.CodeNotFound)
	dup := p
	dup.Name = "api"
	wantCode(t, s.UpdateProfile(ctx, dup), core.CodeConflict)

	wantCode(t, s.CreateProfile(ctx, testProfile(1, "other", core.SurfaceClaudeCode, credID(1))), core.CodeConflict)
	wantCode(t, s.CreateProfile(ctx, testProfile(8, "api", core.SurfaceClaudeCode, credID(1))), core.CodeConflict)

	if err := s.DeleteProfile(ctx, q.ID); err != nil {
		t.Fatal(err)
	}
	wantCode(t, s.DeleteProfile(ctx, q.ID), core.CodeNotFound)
	_, err = s.GetProfileByName(ctx, "api")
	wantCode(t, err, core.CodeNotFound)
	// Its pool went with it: anthropic-key can now be deleted.
	if err := s.DeleteCredential(ctx, credID(4)); err != nil {
		t.Errorf("credential of a deleted profile: %v", err)
	}
}

// TestInvalidPoolsRefused: each invalid pool is invalid_argument, from
// create and from update, and writes nothing.
func TestInvalidPoolsRefused(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t, stateDir(t))
	fixture(t, s)
	good := testProfile(1, "good", core.SurfaceClaudeCode, credID(1), credID(2))
	if err := s.CreateProfile(ctx, good); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		surface core.SurfaceName
		pool    []core.CredentialID
	}{
		"empty pool":              {core.SurfaceClaudeCode, nil},
		"mixed kinds":             {core.SurfaceClaudeCode, []core.CredentialID{credID(1), credID(4)}},
		"mixed providers":         {core.SurfaceOpencode, []core.CredentialID{credID(5), credID(4)}},
		"subscription for other":  {core.SurfaceOpencode, []core.CredentialID{credID(1)}},
		"chatgpt for claude-code": {core.SurfaceClaudeCode, []core.CredentialID{credID(3)}},
		"duplicate":               {core.SurfaceClaudeCode, []core.CredentialID{credID(1), credID(1)}},
		"unknown surface":         {"codex", []core.CredentialID{credID(5)}},
	} {
		p := testProfile(2, "bad", c.surface, c.pool...)
		wantCode(t, s.CreateProfile(ctx, p), core.CodeInvalidArgument)
		if _, err := s.GetProfile(ctx, p.ID); err == nil {
			t.Errorf("%s: profile written", name)
		}
		u := good
		u.Surface, u.Pool, u.Name = c.surface, c.pool, "renamed"
		u.UpdatedAt = t0.Add(time.Hour)
		wantCode(t, s.UpdateProfile(ctx, u), core.CodeInvalidArgument)
		got, _ := s.GetProfile(ctx, good.ID)
		if got.Name != "good" || !slices.Equal(got.Pool, good.Pool) {
			t.Errorf("%s: update changed the profile: %+v", name, got)
		}
	}
	missing := testProfile(3, "missing", core.SurfaceClaudeCode, credID(1), credID(99))
	wantCode(t, s.CreateProfile(ctx, missing), core.CodeNotFound)
	for name, p := range map[string]Profile{
		"bad name": testProfile(4, "Bad", core.SurfaceClaudeCode, credID(1)),
		"bad argv": func() Profile {
			p := testProfile(4, "x", core.SurfaceClaudeCode, credID(1))
			p.Argv = []string{""}
			return p
		}(),
		"bad env": func() Profile {
			p := testProfile(4, "x", core.SurfaceClaudeCode, credID(1))
			p.Env = map[string]string{"A=B": ""}
			return p
		}(),
		"zero id": func() Profile {
			p := testProfile(4, "x", core.SurfaceClaudeCode, credID(1))
			p.ID = core.ProfileID{}
			return p
		}(),
	} {
		if err := s.CreateProfile(ctx, p); !strings.Contains(errString(err), "invalid") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if l, _ := s.ListProfiles(ctx); len(l) != 1 {
		t.Errorf("profiles = %+v, want only good", l)
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// TestDeletePooledCredentialRefused: a credential a pool names is not
// deleted, the error names the profiles, and nothing changes.
func TestDeletePooledCredentialRefused(t *testing.T) {
	ctx := context.Background()
	dir := stateDir(t)
	s := mustOpen(t, dir)
	fixture(t, s)
	for i, n := range []string{"beta", "alpha"} {
		if err := s.CreateProfile(ctx, testProfile(byte(i+1), n, core.SurfaceClaudeCode, credID(2), credID(1))); err != nil {
			t.Fatal(err)
		}
	}
	beforeCreds, _ := s.ListCredentials(ctx)
	beforeProfiles, _ := s.ListProfiles(ctx)
	e := wantCode(t, s.DeleteCredential(ctx, credID(1)), core.CodeConflict)
	if !strings.Contains(e.Message, "alpha, beta") || e.Details["profiles"] != "alpha,beta" {
		t.Errorf("error = %+v", e)
	}
	afterCreds, _ := s.ListCredentials(ctx)
	afterProfiles, _ := s.ListProfiles(ctx)
	if !slices.Equal(beforeCreds, afterCreds) || len(afterProfiles) != len(beforeProfiles) {
		t.Fatalf("delete changed rows")
	}
	for i := range afterProfiles {
		if !slices.Equal(afterProfiles[i].Pool, beforeProfiles[i].Pool) {
			t.Errorf("pool changed: %v -> %v", beforeProfiles[i].Pool, afterProfiles[i].Pool)
		}
	}

	// The foreign key refuses it in SQL too.
	if _, err := s.w.ExecContext(ctx, `DELETE FROM credentials WHERE id = ?`, credID(1).String()); !isForeignKeyViolation(err) {
		t.Errorf("raw delete: %v, want a foreign key violation", err)
	}
}
