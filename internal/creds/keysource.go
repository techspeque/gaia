package creds

import (
	"crypto/rand"
	"encoding/json"
	"fmt"

	"github.com/techspeque/gaia/internal/core"
	"golang.org/x/crypto/argon2"
)

// keySize is the size of the data key and of every key-encryption key.
const keySize = 32

// KeySource gives the key-encryption key that wraps the built-in store's
// data key (ADR-0007 rule 4). The store records Source and the parameters
// NewKEK returned beside the wrapped data key, and gives those parameters
// back to KEK to unwrap it.
//
// NewKEK returns a key with fresh parameters, for wrapping on first use
// or when re-wrapping. KEK derives the key from stored parameters. Both
// return keySize bytes.
type KeySource interface {
	Source() string
	NewKEK() (kek, params []byte, err error)
	KEK(params []byte) ([]byte, error)
}

// Key source names, as recorded in the envelope.
const (
	SourceKeyFile    = "keyfile"
	SourcePassphrase = "passphrase"
)

// Argon2Params are Argon2id's costs. The zero value means
// DefaultArgon2Params.
type Argon2Params struct {
	Time      uint32 // passes
	MemoryKiB uint32
	Threads   uint8
}

// DefaultArgon2Params is RFC 9106's second recommended option: t=3,
// 64 MiB, p=4.
var DefaultArgon2Params = Argon2Params{Time: 3, MemoryKiB: 64 * 1024, Threads: 4}

// Bounds on stored parameters, so a changed envelope cannot ask for an
// unbounded derivation.
const (
	maxArgonTime   = 16
	maxArgonMemory = 4 * 1024 * 1024 // KiB: 4 GiB
	saltSize       = 16
)

// Passphrase derives the key-encryption key from a passphrase with
// Argon2id and a random salt. The salt and costs are stored; the
// passphrase is not.
type Passphrase struct {
	Value  core.Secret
	Params Argon2Params // for NewKEK; zero means DefaultArgon2Params
}

// passphraseParams is the stored form of a passphrase's parameters.
type passphraseParams struct {
	Alg       string `json:"alg"`
	Salt      []byte `json:"salt"`
	Time      uint32 `json:"t"`
	MemoryKiB uint32 `json:"m"`
	Threads   uint8  `json:"p"`
}

// Source returns SourcePassphrase.
func (Passphrase) Source() string { return SourcePassphrase }

// NewKEK derives a key under a fresh salt.
func (p Passphrase) NewKEK() ([]byte, []byte, error) {
	if p.Value.Empty() {
		return nil, nil, core.NewError(core.CodeInvalidArgument, "the passphrase is empty")
	}
	a := p.Params
	if a == (Argon2Params{}) {
		a = DefaultArgon2Params
	}
	pp := passphraseParams{Alg: "argon2id", Salt: make([]byte, saltSize), Time: a.Time, MemoryKiB: a.MemoryKiB, Threads: a.Threads}
	if err := pp.check(); err != nil {
		return nil, nil, err
	}
	if _, err := rand.Read(pp.Salt); err != nil {
		return nil, nil, err
	}
	params, err := json.Marshal(pp)
	if err != nil {
		return nil, nil, err
	}
	return pp.derive(p.Value), params, nil
}

// KEK derives the key from stored parameters.
func (p Passphrase) KEK(params []byte) ([]byte, error) {
	if p.Value.Empty() {
		return nil, core.NewError(core.CodeInvalidArgument, "the passphrase is empty")
	}
	var pp passphraseParams
	if err := json.Unmarshal(params, &pp); err != nil {
		return nil, newError(ErrDecrypt, "the store's passphrase parameters do not decode")
	}
	if err := pp.check(); err != nil {
		return nil, err
	}
	if len(pp.Salt) < saltSize {
		return nil, newError(ErrDecrypt, "the store's passphrase salt is too short")
	}
	return pp.derive(p.Value), nil
}

func (pp passphraseParams) check() error {
	if pp.Alg != "argon2id" {
		return newError(ErrDecrypt, fmt.Sprintf("unknown key derivation %q", pp.Alg))
	}
	if pp.Time < 1 || pp.Time > maxArgonTime || pp.Threads < 1 ||
		pp.MemoryKiB < 8*uint32(pp.Threads) || pp.MemoryKiB > maxArgonMemory {
		return core.NewError(core.CodeInvalidArgument, fmt.Sprintf(
			"argon2id costs t=%d m=%dKiB p=%d are out of bounds", pp.Time, pp.MemoryKiB, pp.Threads))
	}
	return nil
}

func (pp passphraseParams) derive(pass core.Secret) []byte {
	return argon2.IDKey([]byte(pass.Reveal()), pp.Salt, pp.Time, pp.MemoryKiB, pp.Threads, keySize)
}
