package creds

import (
	"errors"

	"github.com/techspeque/gaia/internal/core"
)

// The built-in store's typed errors. Match them with errors.Is. Each error
// returned also unwraps to a *core.Error with the code given here, for the
// API. No message carries a secret, a key or ciphertext.
var (
	// ErrLocked: the store has no data key; nothing was read. Code
	// unavailable.
	ErrLocked = errors.New("the credential store is locked")
	// ErrNoKey: the key source has no key, such as a key file removed
	// after the store was created. Code unavailable.
	ErrNoKey = errors.New("the credential store's key is missing")
	// ErrWrongKey: the key source's key does not open the data key: a
	// wrong passphrase, another key file, or a source other than the one
	// the store is sealed with. Code unauthorized.
	ErrWrongKey = errors.New("the key does not open the credential store")
	// ErrDecrypt: a sealed secret or the envelope fails to open: changed
	// bytes, or a row moved to another credential. Code internal.
	ErrDecrypt = errors.New("a sealed secret failed to open")
	// ErrKeyFile: the key file is refused: its permissions, its owner, its
	// kind or size, or its place inside the state directory. Code
	// forbidden.
	ErrKeyFile = errors.New("the key file is refused")
)

var sentinelCode = map[error]core.ErrorCode{
	ErrLocked:   core.CodeUnavailable,
	ErrNoKey:    core.CodeUnavailable,
	ErrWrongKey: core.CodeUnauthorized,
	ErrDecrypt:  core.CodeInternal,
	ErrKeyFile:  core.CodeForbidden,
}

// typedError is a sentinel together with its core.Error.
type typedError struct {
	sentinel error
	ce       *core.Error
}

func (e *typedError) Error() string   { return e.ce.Error() }
func (e *typedError) Unwrap() []error { return []error{e.sentinel, e.ce} }

// newError returns sentinel with message msg and the details given in
// pairs (key, value, …). Details name paths and references, never secrets.
func newError(sentinel error, msg string, details ...string) error {
	ce := core.NewError(sentinelCode[sentinel], msg)
	if len(details) > 0 {
		ce.Details = map[string]string{}
		for i := 0; i+1 < len(details); i += 2 {
			ce.Details[details[i]] = details[i+1]
		}
	}
	return &typedError{sentinel: sentinel, ce: ce}
}

func isCode(err error, code core.ErrorCode) bool {
	return errors.Is(err, core.NewError(code, ""))
}
