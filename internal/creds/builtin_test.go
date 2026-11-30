package creds

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/techspeque/gaia/internal/core"
)

// memStorage is a SealedStorage in memory that counts every call.
type memStorage struct {
	mu     sync.Mutex
	env    []byte
	sealed map[string][]byte
	calls  int
}

func newMem() *memStorage { return &memStorage{sealed: map[string][]byte{}} }

func (m *memStorage) count() {
	m.mu.Lock()
	m.calls++
	m.mu.Unlock()
}

func (m *memStorage) BuiltinEnvelope(context.Context) ([]byte, error) {
	m.count()
	if m.env == nil {
		return nil, core.NewError(core.CodeNotFound, "no envelope")
	}
	return bytes.Clone(m.env), nil
}

func (m *memStorage) CreateBuiltinEnvelope(_ context.Context, env []byte) error {
	m.count()
	if m.env != nil {
		return core.NewError(core.CodeConflict, "envelope exists")
	}
	m.env = bytes.Clone(env)
	return nil
}

func (m *memStorage) ReplaceBuiltinEnvelope(_ context.Context, env []byte) error {
	m.count()
	if m.env == nil {
		return core.NewError(core.CodeNotFound, "no envelope")
	}
	m.env = bytes.Clone(env)
	return nil
}

func (m *memStorage) BuiltinSealed(_ context.Context, ref string) ([]byte, error) {
	m.count()
	b, ok := m.sealed[ref]
	if !ok {
		return nil, core.NewError(core.CodeNotFound, "no row")
	}
	return bytes.Clone(b), nil
}

func (m *memStorage) CreateBuiltinSealed(_ context.Context, ref string, b []byte) error {
	m.count()
	if _, ok := m.sealed[ref]; ok {
		return core.NewError(core.CodeConflict, "row exists")
	}
	m.sealed[ref] = bytes.Clone(b)
	return nil
}

func (m *memStorage) UpdateBuiltinSealed(_ context.Context, ref string, b []byte) error {
	m.count()
	if _, ok := m.sealed[ref]; !ok {
		return core.NewError(core.CodeNotFound, "no row")
	}
	m.sealed[ref] = bytes.Clone(b)
	return nil
}

func (m *memStorage) DeleteBuiltinSealed(_ context.Context, ref string) error {
	m.count()
	if _, ok := m.sealed[ref]; !ok {
		return core.NewError(core.CodeNotFound, "no row")
	}
	delete(m.sealed, ref)
	return nil
}

// recorder is a SecretRegistrar that keeps what it was given.
type recorder struct {
	mu   sync.Mutex
	vals []string
}

func (r *recorder) Register(s core.Secret) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.vals = append(r.vals, s.Reveal())
}

func (r *recorder) has(v string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Contains(r.vals, v)
}

func credID(b byte) core.CredentialID {
	var r [16]byte
	r[0], r[15] = 0xc0, b
	return core.NewCredentialID(r)
}

// fastParams keeps Argon2id cheap in tests.
var fastParams = Argon2Params{Time: 1, MemoryKiB: 64, Threads: 1}

func sk(v string) core.Secret { return core.NewSecret(v) }

func pass(v string) Passphrase { return Passphrase{Value: core.NewSecret(v), Params: fastParams} }

func keyFile(t *testing.T) KeyFile {
	t.Helper()
	base := t.TempDir()
	return KeyFile{Path: filepath.Join(base, "config", "gaia", "store.key"), StateDir: filepath.Join(base, "state")}
}

func unlocked(t *testing.T, st SealedStorage, src KeySource) (*Builtin, *recorder) {
	t.Helper()
	rec := &recorder{}
	b, err := OpenBuiltin(st, rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Unlock(context.Background(), src); err != nil {
		t.Fatalf("Unlock: %v", err)
	}
	return b, rec
}

func isCodeT(err error, code core.ErrorCode) bool { return isCode(err, code) }

func TestBuiltinRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := newMem()
	b, _ := unlocked(t, st, keyFile(t))
	if b.Name() != BuiltinName || b.Locked() {
		t.Fatalf("name %q locked %v", b.Name(), b.Locked())
	}
	ref, err := b.Put(ctx, credID(1), core.NewSecret("sk-one"))
	if err != nil {
		t.Fatal(err)
	}
	if ref != credID(1).String() {
		t.Fatalf("ref %q, want the credential id", ref)
	}
	if got, err := b.Get(ctx, ref); err != nil || got.Reveal() != "sk-one" {
		t.Fatalf("Get = %v, %v", got.Reveal(), err)
	}
	if _, err := b.Put(ctx, credID(1), core.NewSecret("other")); !isCodeT(err, core.CodeConflict) {
		t.Fatalf("second Put: %v, want conflict", err)
	}
	if err := b.Rotate(ctx, ref, core.NewSecret("sk-two")); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.Get(ctx, ref); got.Reveal() != "sk-two" {
		t.Fatalf("after rotate %q", got.Reveal())
	}
	if err := b.Delete(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Get(ctx, ref); !isCodeT(err, core.CodeNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	if err := b.Rotate(ctx, ref, core.NewSecret("x")); !isCodeT(err, core.CodeNotFound) {
		t.Fatalf("rotate missing: %v", err)
	}
	if err := b.Delete(ctx, ref); !isCodeT(err, core.CodeNotFound) {
		t.Fatalf("delete missing: %v", err)
	}
	// Refused inputs.
	if _, err := b.Put(ctx, credID(2), core.Secret{}); !isCodeT(err, core.CodeInvalidArgument) {
		t.Errorf("empty Put: %v", err)
	}
	if _, err := b.Put(ctx, core.CredentialID{}, core.NewSecret("x")); !isCodeT(err, core.CodeInvalidArgument) {
		t.Errorf("zero id Put: %v", err)
	}
	if err := b.Rotate(ctx, credID(2).String(), core.Secret{}); !isCodeT(err, core.CodeInvalidArgument) {
		t.Errorf("empty Rotate: %v", err)
	}
	for _, ref := range []string{"", "x", "sess_" + credID(1).String()[5:]} {
		if _, err := b.Get(ctx, ref); !isCodeT(err, core.CodeInvalidArgument) {
			t.Errorf("Get(%q): %v", ref, err)
		}
	}
	// Sealed bytes hold no plaintext.
	if _, err := b.Put(ctx, credID(3), core.NewSecret("sk-planted-value")); err != nil {
		t.Fatal(err)
	}
	for _, v := range st.sealed {
		if bytes.Contains(v, []byte("sk-planted-value")) {
			t.Error("plaintext in a sealed row")
		}
	}
	if bytes.Contains(st.env, []byte("sk-planted-value")) {
		t.Error("plaintext in the envelope")
	}
}

// TestBuiltinLocked: every operation on a locked store returns ErrLocked
// and calls storage not at all; unlock with the right passphrase makes the
// same calls succeed.
func TestBuiltinLocked(t *testing.T) {
	ctx := context.Background()
	st := newMem()
	first, _ := unlocked(t, st, pass("right"))
	ref, err := first.Put(ctx, credID(1), core.NewSecret("sk-held"))
	if err != nil {
		t.Fatal(err)
	}

	rec := &recorder{}
	b, err := OpenBuiltin(st, rec)
	if err != nil {
		t.Fatal(err)
	}
	if !b.Locked() {
		t.Fatal("a new Builtin is not locked")
	}
	ops := map[string]func() error{
		"get":    func() error { _, err := b.Get(ctx, ref); return err },
		"put":    func() error { _, err := b.Put(ctx, credID(2), core.NewSecret("sk-new")); return err },
		"rotate": func() error { return b.Rotate(ctx, ref, core.NewSecret("sk-rot")) },
		"delete": func() error { return b.Delete(ctx, ref) },
		"rewrap": func() error { return b.Rewrap(ctx, pass("other")) },
		// Invalid input still reports the lock, not the input (f-035).
		"put zero id":         func() error { _, err := b.Put(ctx, core.CredentialID{}, core.NewSecret("sk-new")); return err },
		"put empty secret":    func() error { _, err := b.Put(ctx, credID(2), core.Secret{}); return err },
		"rotate empty secret": func() error { return b.Rotate(ctx, ref, core.Secret{}) },
	}
	before := st.calls
	for name, op := range ops {
		err := op()
		if !errors.Is(err, ErrLocked) || !isCodeT(err, core.CodeUnavailable) {
			t.Errorf("%s on a locked store: %v, want ErrLocked (unavailable)", name, err)
		}
	}
	if st.calls != before {
		t.Errorf("a locked store called storage %d times", st.calls-before)
	}

	if err := b.Unlock(ctx, pass("right")); err != nil {
		t.Fatal(err)
	}
	if got, err := b.Get(ctx, ref); err != nil || got.Reveal() != "sk-held" {
		t.Fatalf("Get after unlock = %q, %v", got.Reveal(), err)
	}
	for _, name := range []string{"put", "rotate", "delete", "rewrap"} {
		if err := ops[name](); err != nil {
			t.Errorf("%s after unlock: %v", name, err)
		}
	}
	b.Lock()
	if !b.Locked() {
		t.Fatal("Lock left the store unlocked")
	}
	if _, err := b.Get(ctx, ref); !errors.Is(err, ErrLocked) {
		t.Fatalf("Get after Lock: %v", err)
	}
}

// TestBuiltinDecryptFailures: a wrong passphrase, a source other than the
// store's, a flipped bit and a moved row each fail with a typed error.
func TestBuiltinDecryptFailures(t *testing.T) {
	ctx := context.Background()
	st := newMem()
	b, _ := unlocked(t, st, pass("right"))
	ref1, _ := b.Put(ctx, credID(1), core.NewSecret("sk-one"))
	ref2, _ := b.Put(ctx, credID(2), core.NewSecret("sk-two"))

	other, _ := OpenBuiltin(st, &recorder{})
	if err := other.Unlock(ctx, pass("wrong")); !errors.Is(err, ErrWrongKey) || !isCodeT(err, core.CodeUnauthorized) {
		t.Errorf("wrong passphrase: %v, want ErrWrongKey", err)
	}
	if !other.Locked() {
		t.Error("a failed unlock left the store unlocked")
	}
	if err := other.Unlock(ctx, keyFile(t)); !errors.Is(err, ErrWrongKey) {
		t.Errorf("key file on a passphrase store: %v, want ErrWrongKey", err)
	}
	if err := other.Unlock(ctx, Passphrase{}); !isCodeT(err, core.CodeInvalidArgument) {
		t.Errorf("empty passphrase: %v", err)
	}

	// Flip one bit in every position class: version, nonce, ciphertext, tag.
	orig := bytes.Clone(st.sealed[ref1])
	for _, i := range []int{0, 1, 25, len(orig) - 1} {
		flipped := bytes.Clone(orig)
		flipped[i] ^= 0x01
		st.sealed[ref1] = flipped
		if _, err := b.Get(ctx, ref1); !errors.Is(err, ErrDecrypt) || !isCodeT(err, core.CodeInternal) {
			t.Errorf("bit flipped at %d: %v, want ErrDecrypt", i, err)
		}
	}
	st.sealed[ref1] = orig

	// Row 2's bytes put under credential 1.
	st.sealed[ref1] = bytes.Clone(st.sealed[ref2])
	if _, err := b.Get(ctx, ref1); !errors.Is(err, ErrDecrypt) {
		t.Errorf("moved row: %v, want ErrDecrypt", err)
	}
	if got, err := b.Get(ctx, ref2); err != nil || got.Reveal() != "sk-two" {
		t.Errorf("row 2 itself: %q, %v", got.Reveal(), err)
	}

	// A changed envelope.
	st.env = []byte(`{"v":9}`)
	if err := other.Unlock(ctx, pass("right")); !errors.Is(err, ErrDecrypt) {
		t.Errorf("unknown envelope version: %v, want ErrDecrypt", err)
	}
}

// TestBuiltinRewrap: key file → passphrase → new passphrase → key file
// keeps every secret readable, each old key stops working, and the sealed
// rows are never rewritten.
func TestBuiltinRewrap(t *testing.T) {
	ctx := context.Background()
	st := newMem()
	kf := keyFile(t)
	b, _ := unlocked(t, st, kf)
	secrets := map[core.CredentialID]string{credID(1): "sk-a", credID(2): "sk-b"}
	for id, v := range secrets {
		if _, err := b.Put(ctx, id, core.NewSecret(v)); err != nil {
			t.Fatal(err)
		}
	}
	rows := maps.Clone(st.sealed)

	steps := []struct {
		to  KeySource
		old KeySource
	}{
		{pass("first"), kf},
		{pass("second"), pass("first")},
		{kf, pass("second")},
	}
	for i, s := range steps {
		if err := b.Rewrap(ctx, s.to); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		fresh, _ := OpenBuiltin(st, &recorder{})
		if err := fresh.Unlock(ctx, s.old); err == nil {
			t.Errorf("step %d: the old key still unlocks", i)
		}
		if err := fresh.Unlock(ctx, s.to); err != nil {
			t.Fatalf("step %d: new key: %v", i, err)
		}
		for id, v := range secrets {
			if got, err := fresh.Get(ctx, id.String()); err != nil || got.Reveal() != v {
				t.Errorf("step %d: %s = %q, %v", i, id, got.Reveal(), err)
			}
		}
		if !maps.EqualFunc(rows, st.sealed, bytes.Equal) {
			t.Fatalf("step %d rewrote sealed rows", i)
		}
	}
	if err := b.Rewrap(ctx, Passphrase{}); !isCodeT(err, core.CodeInvalidArgument) {
		t.Errorf("rewrap to an empty passphrase: %v", err)
	}
}

// TestBuiltinRegisters: Put and Rotate register the value before anything
// else, even when they then fail; Get registers before returning.
func TestBuiltinRegisters(t *testing.T) {
	ctx := context.Background()
	st := newMem()
	b, rec := unlocked(t, st, keyFile(t))
	ref, _ := b.Put(ctx, credID(1), core.NewSecret("sk-put"))
	if !rec.has("sk-put") {
		t.Error("Put did not register")
	}
	_ = b.Rotate(ctx, ref, core.NewSecret("sk-rotated"))
	if !rec.has("sk-rotated") {
		t.Error("Rotate did not register")
	}
	b.Lock()
	_, _ = b.Put(ctx, credID(2), core.NewSecret("sk-while-locked"))
	if !rec.has("sk-while-locked") {
		t.Error("Put on a locked store did not register the value it was handed")
	}
	other := keyFile(t)
	if _, _, err := other.NewKEK(); err != nil {
		t.Fatal(err)
	}
	if err := (&Builtin{st: st, reg: rec}).Unlock(ctx, other); !errors.Is(err, ErrWrongKey) {
		t.Errorf("another key file: %v, want ErrWrongKey", err)
	}
}

// TestBuiltinGetRegisters: a store that never saw a value registers it
// when Get fetches it, before returning it.
func TestBuiltinGetRegisters(t *testing.T) {
	ctx := context.Background()
	st := newMem()
	kf := keyFile(t)
	w, _ := unlocked(t, st, kf)
	ref, _ := w.Put(ctx, credID(1), core.NewSecret("sk-fetched"))
	r, rec := unlocked(t, st, kf)
	if rec.has("sk-fetched") {
		t.Fatal("registered before the fetch")
	}
	got, err := r.Get(ctx, ref)
	if err != nil || got.Reveal() != "sk-fetched" {
		t.Fatal(got.Reveal(), err)
	}
	if !rec.has("sk-fetched") {
		t.Error("Get returned a value it had not registered")
	}
}

func TestOpenBuiltinNeedsRegistrar(t *testing.T) {
	if _, err := OpenBuiltin(newMem(), nil); !isCodeT(err, core.CodeInvalidArgument) {
		t.Errorf("nil registrar: %v", err)
	}
	if _, err := OpenBuiltin(nil, &recorder{}); !isCodeT(err, core.CodeInvalidArgument) {
		t.Errorf("nil storage: %v", err)
	}
}

func TestRegistry(t *testing.T) {
	b, _ := OpenBuiltin(newMem(), &recorder{})
	r, err := NewRegistry(b)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := r.Lookup(BuiltinName); err != nil || got != Backend(b) {
		t.Fatalf("Lookup = %v, %v", got, err)
	}
	if _, err := r.Lookup("vault"); !isCodeT(err, core.CodeNotFound) {
		t.Errorf("unknown backend: %v", err)
	}
	if !slices.Equal(r.Names(), []string{BuiltinName}) {
		t.Errorf("Names = %v", r.Names())
	}
	if _, err := NewRegistry(b, b); !isCodeT(err, core.CodeInvalidArgument) {
		t.Errorf("duplicate: %v", err)
	}
	if _, err := NewRegistry(fakeBackend{"vault"}); !isCodeT(err, core.CodeInvalidArgument) {
		t.Errorf("not compiled in: %v", err)
	}
}

type fakeBackend struct{ name string }

func (f fakeBackend) Name() string { return f.name }
func (fakeBackend) Put(context.Context, core.CredentialID, core.Secret) (string, error) {
	return "", nil
}

func (fakeBackend) Get(context.Context, string) (core.Secret, error) {
	return core.Secret{}, nil
}

func (fakeBackend) Rotate(context.Context, string, core.Secret) error {
	return nil
}

func (fakeBackend) Delete(context.Context, string) error {
	return nil
}

func TestPassphraseParamsBounded(t *testing.T) {
	for name, p := range map[string]Argon2Params{
		"no time":     {Time: 0, MemoryKiB: 64, Threads: 1},
		"long":        {Time: 100, MemoryKiB: 64, Threads: 1},
		"no threads":  {Time: 1, MemoryKiB: 64, Threads: 0},
		"huge memory": {Time: 1, MemoryKiB: 1 << 30, Threads: 1},
	} {
		if _, _, err := (Passphrase{Value: core.NewSecret("p"), Params: p}).NewKEK(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := pass("p").KEK([]byte(`{"alg":"argon2id","salt":"AAAA","t":1,"m":64,"p":1}`)); !errors.Is(err, ErrDecrypt) {
		t.Errorf("short salt: %v", err)
	}
	if _, err := pass("p").KEK([]byte(`{"alg":"scrypt"}`)); !errors.Is(err, ErrDecrypt) {
		t.Errorf("other algorithm: %v", err)
	}
	k1, params, err := pass("p").NewKEK()
	if err != nil {
		t.Fatal(err)
	}
	k2, err := pass("p").KEK(params)
	if err != nil || !bytes.Equal(k1, k2) || len(k1) != keySize {
		t.Fatalf("derive again: %v", err)
	}
	_, params2, _ := pass("p").NewKEK()
	if bytes.Equal(params, params2) {
		t.Error("two NewKEK calls share a salt")
	}
}

// TestBuiltinSealed: Sealed names the store's key source with no key, on a
// locked store, and reads only the envelope.
func TestBuiltinSealed(t *testing.T) {
	ctx := context.Background()
	m := newMem()
	b, err := OpenBuiltin(m, &recorder{})
	if err != nil {
		t.Fatal(err)
	}
	if src, err := b.Sealed(ctx); err != nil || src != "" {
		t.Fatalf("fresh store: %q, %v; want none", src, err)
	}
	if err := b.Unlock(ctx, pass("pw")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Put(ctx, credID(1), sk("value")); err != nil {
		t.Fatal(err)
	}
	b.Lock()
	m.calls = 0
	if src, err := b.Sealed(ctx); err != nil || src != SourcePassphrase {
		t.Fatalf("passphrase store: %q, %v", src, err)
	}
	if m.calls != 1 {
		t.Fatalf("Sealed made %d storage calls, want 1 (the envelope)", m.calls)
	}
	if !b.Locked() {
		t.Fatal("Sealed unlocked the store")
	}

	kb, _ := unlocked(t, newMem(), keyFile(t))
	if src, err := kb.Sealed(ctx); err != nil || src != SourceKeyFile {
		t.Fatalf("key file store: %q, %v", src, err)
	}

	bad := newMem()
	bad.env = []byte("not json")
	bb, _ := OpenBuiltin(bad, &recorder{})
	if _, err := bb.Sealed(ctx); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("broken envelope: %v, want ErrDecrypt", err)
	}
}
