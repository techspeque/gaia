package creds

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/techspeque/gaia/internal/core"
	"golang.org/x/crypto/chacha20poly1305"
)

// SealedStorage is where the built-in store keeps its bytes: one envelope
// and one sealed secret per reference. The host's database satisfies it
// (internal/store, migration 0006). It sees no key and no plaintext.
//
// A missing envelope or reference is a core.CodeNotFound error; creating
// one that exists is a core.CodeConflict error.
type SealedStorage interface {
	BuiltinEnvelope(ctx context.Context) ([]byte, error)
	CreateBuiltinEnvelope(ctx context.Context, env []byte) error
	ReplaceBuiltinEnvelope(ctx context.Context, env []byte) error
	BuiltinSealed(ctx context.Context, ref string) ([]byte, error)
	CreateBuiltinSealed(ctx context.Context, ref string, sealed []byte) error
	UpdateBuiltinSealed(ctx context.Context, ref string, sealed []byte) error
	DeleteBuiltinSealed(ctx context.Context, ref string) error
}

// Sealed formats. Each sealed value is sealedVersion, a random nonce and
// the XChaCha20-Poly1305 ciphertext with its tag.
const (
	sealedVersion   = 1
	envelopeVersion = 1
	aadSecret       = "gaia/builtin/secret/v1\x00" // + credential id
	aadDataKey      = "gaia/builtin/dek/v1\x00"    // + key source name
)

// envelope is the stored record that wraps the data key.
type envelope struct {
	V       int             `json:"v"`
	Source  string          `json:"source"`
	Params  json.RawMessage `json:"params,omitempty"`
	Wrapped []byte          `json:"wrapped"`
}

// Builtin is the built-in encrypted store, a Backend named BuiltinName.
// A reference is the credential id; the id is bound into each sealed
// secret, so a row moved to another id does not open.
//
// A Builtin starts locked. Unlock with the key source the store is sealed
// with gives it the data key; Lock drops it. Every operation on a locked
// store returns ErrLocked and reads nothing from storage. A Builtin is
// safe for concurrent use.
type Builtin struct {
	st  SealedStorage
	reg core.SecretRegistrar

	mu  sync.RWMutex
	dek []byte // the data key; nil while locked
}

var _ Backend = (*Builtin)(nil)

// OpenBuiltin returns a locked built-in store over st. Every secret it
// accepts or returns is registered with reg first.
func OpenBuiltin(st SealedStorage, reg core.SecretRegistrar) (*Builtin, error) {
	if st == nil || reg == nil {
		return nil, core.NewError(core.CodeInvalidArgument, "the built-in store needs storage and a redaction registrar")
	}
	return &Builtin{st: st, reg: reg}, nil
}

// Name returns BuiltinName.
func (*Builtin) Name() string { return BuiltinName }

// Locked reports whether the store has no data key.
func (b *Builtin) Locked() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.dek == nil
}

// Sealed returns the name of the key source the store is sealed with
// (SourceKeyFile or SourcePassphrase), or "" when the store has no
// envelope yet. It reads only the envelope's source name, needs no key,
// and works on a locked store, so the host knows at start whether it can
// open the store by itself.
func (b *Builtin) Sealed(ctx context.Context) (string, error) {
	raw, err := b.st.BuiltinEnvelope(ctx)
	if isCode(err, core.CodeNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil || env.V != envelopeVersion {
		return "", newError(ErrDecrypt, "the credential store's envelope does not decode")
	}
	return env.Source, nil
}

// Lock drops the data key.
func (b *Builtin) Lock() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dropKey()
}

func (b *Builtin) dropKey() {
	clear(b.dek)
	b.dek = nil
}

// Unlock opens the data key with src. On first use, when the store has no
// envelope, it makes a random data key and wraps it under src. A source
// other than the store's, or a key that does not open it, is ErrWrongKey;
// a key source without its key is ErrNoKey. On any error the store is
// left locked.
func (b *Builtin) Unlock(ctx context.Context, src KeySource) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dropKey()
	raw, err := b.st.BuiltinEnvelope(ctx)
	if isCode(err, core.CodeNotFound) {
		dek, created, err := b.create(ctx, src)
		if err != nil {
			return err
		}
		if created {
			b.dek = dek
			return nil
		}
		raw, err = b.st.BuiltinEnvelope(ctx) // made meanwhile: open that one
		if err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	dek, err := openEnvelope(raw, src)
	if err != nil {
		return err
	}
	b.dek = dek
	return nil
}

// create makes and stores the first envelope. created is false when
// another envelope was stored first.
func (b *Builtin) create(ctx context.Context, src KeySource) (dek []byte, created bool, err error) {
	dek = make([]byte, keySize)
	if _, err := rand.Read(dek); err != nil {
		return nil, false, err
	}
	env, err := wrapDataKey(dek, src)
	if err != nil {
		return nil, false, err
	}
	err = b.st.CreateBuiltinEnvelope(ctx, env)
	if isCode(err, core.CodeConflict) {
		clear(dek)
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return dek, true, nil
}

// Rewrap wraps the same data key under to and replaces the envelope, so
// the store moves between a key file and a passphrase, or to a new
// passphrase, without rewriting any secret. The store must be unlocked.
//
// A key file being left behind is not removed: the caller removes it once
// the move is done, as the CLI does in a later workstream.
func (b *Builtin) Rewrap(ctx context.Context, to KeySource) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.dek == nil {
		return newError(ErrLocked, "unlock the credential store before changing its key")
	}
	env, err := wrapDataKey(b.dek, to)
	if err != nil {
		return err
	}
	return b.st.ReplaceBuiltinEnvelope(ctx, env)
}

// Put seals s for id and stores it under the reference id.String().
func (b *Builtin) Put(ctx context.Context, id core.CredentialID, s core.Secret) (string, error) {
	b.reg.Register(s)
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.dek == nil {
		return "", lockedError()
	}
	if id.IsZero() {
		return "", core.NewError(core.CodeInvalidArgument, "the credential id is zero")
	}
	if s.Empty() {
		return "", core.NewError(core.CodeInvalidArgument, "the secret is empty")
	}
	ref := id.String()
	sealed, err := seal(b.dek, []byte(s.Reveal()), []byte(aadSecret+ref))
	if err != nil {
		return "", err
	}
	if err := b.st.CreateBuiltinSealed(ctx, ref, sealed); err != nil {
		return "", err
	}
	return ref, nil
}

// Get opens the secret under ref.
func (b *Builtin) Get(ctx context.Context, ref string) (core.Secret, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.dek == nil {
		return core.Secret{}, lockedError()
	}
	if err := checkRef(ref); err != nil {
		return core.Secret{}, err
	}
	sealed, err := b.st.BuiltinSealed(ctx, ref)
	if err != nil {
		return core.Secret{}, err
	}
	pt, err := open(b.dek, sealed, []byte(aadSecret+ref))
	if err != nil {
		return core.Secret{}, newError(ErrDecrypt,
			fmt.Sprintf("the secret for %s failed to open: it was changed or belongs to another credential", ref),
			"ref", ref)
	}
	s := core.NewSecret(string(pt))
	clear(pt)
	b.reg.Register(s)
	return s, nil
}

// Rotate replaces the secret under ref with s.
func (b *Builtin) Rotate(ctx context.Context, ref string, s core.Secret) error {
	b.reg.Register(s)
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.dek == nil {
		return lockedError()
	}
	if s.Empty() {
		return core.NewError(core.CodeInvalidArgument, "the secret is empty")
	}
	if err := checkRef(ref); err != nil {
		return err
	}
	sealed, err := seal(b.dek, []byte(s.Reveal()), []byte(aadSecret+ref))
	if err != nil {
		return err
	}
	return b.st.UpdateBuiltinSealed(ctx, ref, sealed)
}

// Delete removes the secret under ref.
func (b *Builtin) Delete(ctx context.Context, ref string) error {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.dek == nil {
		return lockedError()
	}
	if err := checkRef(ref); err != nil {
		return err
	}
	return b.st.DeleteBuiltinSealed(ctx, ref)
}

// LockedError returns the error every operation on a locked store returns,
// for a caller that refuses an operation before reaching the store.
func LockedError() error { return lockedError() }

func lockedError() error {
	return newError(ErrLocked, "the credential store is locked: run gaia unlock")
}

// checkRef refuses a reference that is not a credential id.
func checkRef(ref string) error {
	if _, err := core.ParseCredentialID(ref); err != nil {
		return &core.Error{
			Code:    core.CodeInvalidArgument,
			Message: fmt.Sprintf("%q is not a built-in store reference", ref),
			Details: map[string]string{"ref": ref},
		}
	}
	return nil
}

// wrapDataKey returns the envelope for dek under a fresh key from src.
func wrapDataKey(dek []byte, src KeySource) ([]byte, error) {
	kek, params, err := src.NewKEK()
	if err != nil {
		return nil, err
	}
	defer clear(kek)
	if len(kek) != keySize {
		return nil, core.NewError(core.CodeInternal, fmt.Sprintf("key source %s gave a %d-byte key", src.Source(), len(kek)))
	}
	wrapped, err := seal(kek, dek, []byte(aadDataKey+src.Source()))
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope{V: envelopeVersion, Source: src.Source(), Params: params, Wrapped: wrapped})
}

// openEnvelope unwraps the data key in raw with src.
func openEnvelope(raw []byte, src KeySource) ([]byte, error) {
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil || env.V != envelopeVersion {
		return nil, newError(ErrDecrypt, "the credential store's envelope does not decode")
	}
	if env.Source != src.Source() {
		return nil, newError(ErrWrongKey,
			fmt.Sprintf("the credential store is sealed with a %s, not a %s", env.Source, src.Source()),
			"source", env.Source)
	}
	kek, err := src.KEK(env.Params)
	if err != nil {
		return nil, err
	}
	defer clear(kek)
	if len(kek) != keySize {
		return nil, core.NewError(core.CodeInternal, fmt.Sprintf("key source %s gave a %d-byte key", src.Source(), len(kek)))
	}
	dek, err := open(kek, env.Wrapped, []byte(aadDataKey+env.Source))
	if err != nil || len(dek) != keySize {
		return nil, newError(ErrWrongKey, fmt.Sprintf("the %s does not open the credential store", env.Source), "source", env.Source)
	}
	return dek, nil
}

// seal encrypts pt under key with a random nonce.
func seal(key, pt, aad []byte) ([]byte, error) {
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 1+aead.NonceSize(), 1+aead.NonceSize()+len(pt)+aead.Overhead())
	out[0] = sealedVersion
	if _, err := rand.Read(out[1:]); err != nil {
		return nil, err
	}
	return aead.Seal(out, out[1:], pt, aad), nil
}

var errSealed = errors.New("sealed value does not open")

// open decrypts a value made by seal.
func open(key, sealed, aad []byte) ([]byte, error) {
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	n := aead.NonceSize()
	if len(sealed) < 1+n+aead.Overhead() || sealed[0] != sealedVersion {
		return nil, errSealed
	}
	pt, err := aead.Open(nil, sealed[1:1+n], sealed[1+n:], aad)
	if err != nil {
		return nil, errSealed
	}
	return pt, nil
}
