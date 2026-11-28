package core

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// SecretRegistrar takes secret values to keep out of output. The logging
// redactor satisfies it, so a leaf package can register a value it is
// about to hold without importing internal/logging.
type SecretRegistrar interface {
	Register(Secret)
}

// WireMarshaler is a value that carries a secret between daemons. Its
// MarshalWire is the one encoding that holds the secret value; its
// encoding/json form shows Redacted in the secret's place.
type WireMarshaler interface {
	MarshalWire() ([]byte, error)
}

// SecretPayload is the one wire type that carries a secret value between
// daemons: in a credential write from a CLI to the host, and later in a
// session start from the host to a node.
//
// Every fmt verb, MarshalJSON and MarshalText give Redacted, so logging or
// encoding a request that holds one shows no value. MarshalWire is the only
// encoder of the value. UnmarshalJSON reads the value from a JSON string.
// The zero SecretPayload is empty.
type SecretPayload struct{ s Secret }

// NewSecretPayload wraps s for the wire.
func NewSecretPayload(s Secret) SecretPayload { return SecretPayload{s} }

// Secret returns the carried value, for in-process use.
func (p SecretPayload) Secret() Secret { return p.s }

// Empty reports whether the payload holds no value.
func (p SecretPayload) Empty() bool { return p.s.Empty() }

// String returns Redacted.
func (SecretPayload) String() string { return Redacted }

// GoString returns Redacted, for %#v.
func (SecretPayload) GoString() string { return Redacted }

// Format writes Redacted for every verb, flag, width and precision.
func (SecretPayload) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(Redacted)) }

// MarshalText returns Redacted.
func (SecretPayload) MarshalText() ([]byte, error) { return []byte(Redacted), nil }

// MarshalJSON returns Redacted as a JSON string. Use MarshalWire to encode
// the value.
func (SecretPayload) MarshalJSON() ([]byte, error) { return []byte(`"` + Redacted + `"`), nil }

// MarshalWire encodes the value as a JSON string.
func (p SecretPayload) MarshalWire() ([]byte, error) { return json.Marshal(p.s.Reveal()) }

// UnmarshalJSON reads the value from a JSON string. JSON null and the
// literal Redacted are refused, so a payload encoded with MarshalJSON by mistake is never taken
// as a secret.
func (p *SecretPayload) UnmarshalJSON(b []byte) error {
	var v string
	if string(bytes.TrimSpace(b)) == "null" {
		return NewError(CodeInvalidArgument, "a secret must be a JSON string")
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return NewError(CodeInvalidArgument, "a secret must be a JSON string")
	}
	if v == Redacted {
		return NewError(CodeInvalidArgument, "the secret is the redaction marker "+Redacted+", not a value")
	}
	*p = SecretPayload{NewSecret(v)}
	return nil
}
