package core

import "time"

// CredentialEventsPath lists the credential events (GET).
const CredentialEventsPath = CredentialsPath + "/events"

// CredentialsWritablePath answers, changing nothing, whether a credential
// write could proceed (GET): 204, or the error the write would give, so a
// client can find out before it asks for a secret.
const CredentialsWritablePath = CredentialsPath + "/writable"

// The credential store's own resources, on the host's local socket only: a
// passphrase is typed on the host machine.
const (
	// StorePath reports whether the store is locked (GET StoreStatus).
	StorePath = APIPrefix + "/store"
	// StoreUnlockPath unlocks a passphrase store (POST UnlockRequest).
	StoreUnlockPath = StorePath + "/unlock"
	// StorePassphrasePath sets or changes the passphrase (POST
	// SetPassphraseRequest).
	StorePassphrasePath = StorePath + "/passphrase"
)

// Key sources a store may be sealed with, as StoreStatus reports them.
// StoreSourceNone is a store that holds nothing yet.
const (
	StoreSourceNone       = ""
	StoreSourceKeyFile    = "keyfile"
	StoreSourcePassphrase = "passphrase"
)

// StoreStatus is the credential store's state: whether it is locked, and
// the key source it is sealed with. KeyFileRemoved is set by a passphrase
// change that removed the key file the store was sealed with.
type StoreStatus struct {
	Locked         bool   `json:"locked"`
	Source         string `json:"source"`
	KeyFileRemoved bool   `json:"key_file_removed,omitempty"`
}

// UnlockRequest is the body of POST StoreUnlockPath. It carries a secret:
// encode it with MarshalWire.
type UnlockRequest struct {
	Passphrase SecretPayload `json:"passphrase"`
}

// MarshalWire encodes r with its passphrase.
func (r UnlockRequest) MarshalWire() ([]byte, error) {
	return marshalPassphrase(r.Passphrase)
}

// SetPassphraseRequest is the body of POST StorePassphrasePath: the new
// passphrase. It carries a secret: encode it with MarshalWire.
type SetPassphraseRequest struct {
	Passphrase SecretPayload `json:"passphrase"`
}

// MarshalWire encodes r with its passphrase.
func (r SetPassphraseRequest) MarshalWire() ([]byte, error) {
	return marshalPassphrase(r.Passphrase)
}

func marshalPassphrase(p SecretPayload) ([]byte, error) {
	w, err := p.MarshalWire()
	if err != nil {
		return nil, err
	}
	return append(append([]byte(`{"passphrase":`), w...), '}'), nil
}

// Credential event actions.
const (
	CredentialAdded   = "add"
	CredentialRotated = "rotate"
	CredentialRemoved = "remove"
)

// CredentialEvent records who changed a credential: when, how, and the
// machine the command ran on. It never holds a secret. Credential is the
// credential's name at the time, kept after a removal.
type CredentialEvent struct {
	CredentialID CredentialID `json:"credential_id"`
	Credential   string       `json:"credential"`
	Action       string       `json:"action"`
	Machine      string       `json:"machine"`
	At           time.Time    `json:"at"`
}

// ListCredentialEventsResponse is the body of GET CredentialEventsPath and
// the shape of `gaia creds list --events -o json`
// (testdata/contract/gaia/api-v1/credential-events.json), oldest first.
type ListCredentialEventsResponse struct {
	Events []CredentialEvent `json:"events"`
}
