package host_test

// End-to-end tests of the built-in store (internal/creds) over the host's
// real database (internal/store) and logger (internal/logging). They live
// here because the host is where those leaves meet: a leaf may not import
// another (OVERVIEW §2.3), even in a test.

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/techspeque/gaia/internal/core"
	"github.com/techspeque/gaia/internal/creds"
	"github.com/techspeque/gaia/internal/logging"
	"github.com/techspeque/gaia/internal/store"
)

// planted is a value no file under the state directory may hold.
const planted = "sk-ant-PLANTED-7f3c9e1d4b2a"

var _ creds.SealedStorage = (*store.Store)(nil)

func credID(b byte) core.CredentialID {
	var r [16]byte
	r[0], r[15] = 0xc0, b
	return core.NewCredentialID(r)
}

type env struct {
	state string
	kf    creds.KeyFile
}

func newEnv(t *testing.T) env {
	t.Helper()
	base := t.TempDir()
	state := filepath.Join(base, "state")
	return env{state: state, kf: creds.KeyFile{Path: filepath.Join(base, "config", "gaia", "store.key"), StateDir: state}}
}

func (e env) open(t *testing.T) (*store.Store, *creds.Builtin, *logging.Redactor) {
	t.Helper()
	st, err := store.Open(context.Background(), e.state)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	red := &logging.Redactor{}
	b, err := creds.OpenBuiltin(st, red)
	if err != nil {
		t.Fatal(err)
	}
	return st, b, red
}

// stateFiles returns the bytes of every file under dir.
func stateFiles(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[p] = b
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestPlantedSecretInNoStateFile: after a put, a rotate and a close, the
// planted value (and its rotated successor) is in no file under the state
// directory: database, WAL, shared memory, backups.
func TestPlantedSecretInNoStateFile(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	st, b, _ := e.open(t)
	if err := b.Unlock(ctx, e.kf); err != nil {
		t.Fatal(err)
	}
	ref, err := b.Put(ctx, credID(1), core.NewSecret(planted))
	if err != nil {
		t.Fatal(err)
	}
	rotated := planted + "-ROTATED"
	if _, err := b.Put(ctx, credID(2), core.NewSecret(planted)); err != nil {
		t.Fatal(err)
	}
	if err := b.Rotate(ctx, ref, core.NewSecret(rotated)); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		files := stateFiles(t, e.state)
		if len(files) == 0 {
			t.Fatalf("%s: no files under the state directory", when)
		}
		for p, data := range files {
			for _, v := range []string{planted, rotated} {
				if bytes.Contains(data, []byte(v)) {
					t.Errorf("%s: %s holds the planted secret", when, p)
				}
			}
		}
	}
	check("open") // WAL and shared memory present
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	check("closed")
	if within(e.kf.Path, e.state) {
		t.Fatal("test key file is inside the state directory")
	}
}

func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && !strings.HasPrefix(rel, "..")
}

// TestReopenWithKeyFile: a store closed and opened again reads its secrets
// with no input; with the key file removed it reports ErrNoKey and reveals
// nothing.
func TestReopenWithKeyFile(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	st, b, _ := e.open(t)
	if err := b.Unlock(ctx, e.kf); err != nil {
		t.Fatal(err)
	}
	ref, err := b.Put(ctx, credID(1), core.NewSecret(planted))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, b2, _ := e.open(t)
	if err := b2.Unlock(ctx, e.kf); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got, err := b2.Get(ctx, ref); err != nil || got.Reveal() != planted {
		t.Fatalf("after reopen: %v", err)
	}
	if err := st2.Close(); err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(e.kf.Path); err != nil {
		t.Fatal(err)
	}
	_, b3, _ := e.open(t)
	err = b3.Unlock(ctx, e.kf)
	if !errors.Is(err, creds.ErrNoKey) || !errors.Is(err, core.NewError(core.CodeUnavailable, "")) {
		t.Fatalf("without the key file: %v, want ErrNoKey", err)
	}
	if strings.Contains(err.Error(), planted) {
		t.Fatal("the error reveals the secret")
	}
	got, err := b3.Get(ctx, ref)
	if !errors.Is(err, creds.ErrLocked) || got.Reveal() != "" {
		t.Fatalf("Get without the key file: %q, %v", got.Reveal(), err)
	}
}

// TestPassphraseStoreAcrossRestart: a passphrase store reopens locked and
// opens only with the right passphrase.
func TestPassphraseStoreAcrossRestart(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	p := func(v string) creds.Passphrase {
		return creds.Passphrase{Value: core.NewSecret(v), Params: creds.Argon2Params{Time: 1, MemoryKiB: 64, Threads: 1}}
	}
	st, b, _ := e.open(t)
	if err := b.Unlock(ctx, p("correct horse")); err != nil {
		t.Fatal(err)
	}
	ref, _ := b.Put(ctx, credID(1), core.NewSecret(planted))
	_ = st.Close()

	_, b2, _ := e.open(t)
	if _, err := b2.Get(ctx, ref); !errors.Is(err, creds.ErrLocked) {
		t.Fatalf("reopened passphrase store: %v, want ErrLocked", err)
	}
	if err := b2.Unlock(ctx, p("wrong")); !errors.Is(err, creds.ErrWrongKey) {
		t.Fatalf("wrong passphrase: %v", err)
	}
	if err := b2.Unlock(ctx, e.kf); !errors.Is(err, creds.ErrWrongKey) {
		t.Fatalf("key file on a passphrase store: %v", err)
	}
	if err := b2.Unlock(ctx, p("correct horse")); err != nil {
		t.Fatal(err)
	}
	if got, err := b2.Get(ctx, ref); err != nil || got.Reveal() != planted {
		t.Fatalf("after unlock: %v", err)
	}
}

// TestFetchedSecretRedactedInLog: a log line written immediately after a
// fetch already shows the value redacted.
func TestFetchedSecretRedactedInLog(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	st, w, _ := e.open(t)
	if err := w.Unlock(ctx, e.kf); err != nil {
		t.Fatal(err)
	}
	ref, err := w.Put(ctx, credID(1), core.NewSecret(planted))
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	// A fresh process: its redactor has never seen the value.
	_, b, red := e.open(t)
	if err := b.Unlock(ctx, e.kf); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	log := logging.New(&buf, red)
	s, err := b.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	log.Info("fetched", "value", s.Reveal(), "msg_with", "token="+s.Reveal())
	out := buf.String()
	if strings.Contains(out, planted) {
		t.Fatalf("log line holds the secret: %s", out)
	}
	if !strings.Contains(out, core.Redacted) {
		t.Fatalf("log line not redacted: %s", out)
	}
}
