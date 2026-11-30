package core

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const credentialEventsFixture = "../../testdata/contract/gaia/api-v1/credential-events.json"

// TestPassphraseRequestsRedact: an unlock or set-passphrase request shows
// no passphrase under any fmt verb or encoding/json, and carries it only
// through MarshalWire, which decodes back.
func TestPassphraseRequestsRedact(t *testing.T) {
	const pass = `pw "PLANTED" \ <x>`
	p := NewSecretPayload(NewSecret(pass))
	for _, v := range []WireMarshaler{UnlockRequest{Passphrase: p}, SetPassphraseRequest{Passphrase: p}} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
			if s := fmt.Sprintf(verb, v); strings.Contains(s, "PLANTED") {
				t.Errorf("%T %s: %s", v, verb, s)
			}
		}
		j, err := json.Marshal(v)
		if err != nil || strings.Contains(string(j), "PLANTED") || !strings.Contains(string(j), Redacted) {
			t.Errorf("%T json: %s %v", v, j, err)
		}
		w, err := v.MarshalWire()
		if err != nil {
			t.Fatal(err)
		}
		var back UnlockRequest
		if err := json.Unmarshal(w, &back); err != nil || back.Passphrase.Secret().Reveal() != pass {
			t.Errorf("%T wire %s does not decode back: %v", v, w, err)
		}
		// The redacted encoding is refused, never taken as a passphrase.
		if err := json.Unmarshal(j, &back); err == nil {
			t.Errorf("%T: the json encoding decoded as a passphrase", v)
		}
	}
}

// TestCredentialEventsFixture: the recorded `gaia creds list --events -o
// json` matches the type byte for byte, with every action.
func TestCredentialEventsFixture(t *testing.T) {
	var l ListCredentialEventsResponse
	want := decodeFixture(t, credentialEventsFixture, &l)
	if got := encodeLikeCLI(t, l); got != string(want) {
		t.Errorf("re-encoded differs\ngot:\n%s\nwant:\n%s", got, want)
	}
	seen := map[string]bool{}
	for _, e := range l.Events {
		seen[e.Action] = true
		if _, err := ParseCredentialID(e.CredentialID.String()); err != nil || e.Machine == "" || e.At.IsZero() {
			t.Errorf("event %+v", e)
		}
	}
	for _, a := range []string{CredentialAdded, CredentialRotated, CredentialRemoved} {
		if !seen[a] {
			t.Errorf("fixture lacks action %s", a)
		}
	}
}
