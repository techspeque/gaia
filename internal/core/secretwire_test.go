package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

var (
	_ WireMarshaler = SecretPayload{}
	_ WireMarshaler = AddCredentialRequest{}
	_ WireMarshaler = RotateCredentialRequest{}
)

func TestSecretPayloadFormatting(t *testing.T) {
	p := NewSecretPayload(NewSecret(testSecret))
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	add := AddCredentialRequest{Name: "claude-a", Kind: KindSubscription, Provider: "anthropic", Client: "claude", ExpiresAt: &exp, Secret: p}
	rot := RotateCredentialRequest{Secret: p}
	type unexported struct {
		p SecretPayload
	}
	values := map[string]any{
		"value":            p,
		"pointer":          &p,
		"unexported field": unexported{p},
		"slice":            []SecretPayload{p},
		"map":              map[string]SecretPayload{"k": p},
		"add request":      add,
		"add pointer":      &add,
		"rotate request":   rot,
	}
	verbs := []string{
		"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%T", "%p",
		"%10s", "%-10s", "%.3s", "%.30s", "% x", "%#x", "%+q", "%#q", "%U", "%c", "%b", "%o", "%e", "%t",
	}
	for name, v := range values {
		for _, verb := range verbs {
			if out := fmt.Sprintf(verb, v); leaks(out) {
				t.Errorf("%s with %s leaked: %s", name, verb, out)
			}
		}
		for _, out := range []string{fmt.Sprint(v), fmt.Sprintln(v), fmt.Sprintf("%v %v", v, v)} {
			if leaks(out) {
				t.Errorf("%s via Sprint leaked: %s", name, out)
			}
		}
	}
	if fmt.Sprint(p) != Redacted || p.String() != Redacted || p.GoString() != Redacted {
		t.Fatal("payload not redacted")
	}
	if err := fmt.Errorf("add: %v", add); leaks(err.Error()) {
		t.Fatal("error wrapping leaked")
	}
}

func TestSecretPayloadJSONRedacts(t *testing.T) {
	p := NewSecretPayload(NewSecret(testSecret))
	for name, v := range map[string]any{
		"bare":   p,
		"ptr":    &p,
		"add":    AddCredentialRequest{Name: "k", Kind: KindAPIKey, Provider: "openai", Secret: p},
		"rotate": RotateCredentialRequest{Secret: p},
		"list":   []SecretPayload{p},
	} {
		for _, indent := range []bool{false, true} {
			var b []byte
			var err error
			if indent {
				b, err = json.MarshalIndent(v, "", "  ")
			} else {
				b, err = json.Marshal(v)
			}
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if leaks(string(b)) || !strings.Contains(string(b), Redacted) {
				t.Errorf("%s json = %s", name, b)
			}
		}
	}
	if text, err := p.MarshalText(); err != nil || string(text) != Redacted {
		t.Fatalf("text = %s, %v", text, err)
	}
}

func TestSecretPayloadWire(t *testing.T) {
	// A value with characters JSON escapes still round-trips.
	const v = testSecret + `"\<>&` + "\n"
	p := NewSecretPayload(NewSecret(v))
	b, err := p.MarshalWire()
	if err != nil {
		t.Fatal(err)
	}
	var back SecretPayload
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Secret().Reveal() != v {
		t.Fatalf("round trip = %q", back.Secret().Reveal())
	}

	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	add := AddCredentialRequest{Name: "claude-a", Kind: KindSubscription, Provider: "anthropic", Client: "claude", ExpiresAt: &exp, Secret: p}
	wire, err := add.MarshalWire()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wire), testSecret) || strings.Contains(string(wire), Redacted) {
		t.Fatalf("wire = %s", wire)
	}
	var gotAdd AddCredentialRequest
	dec := json.NewDecoder(strings.NewReader(string(wire)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&gotAdd); err != nil {
		t.Fatal(err)
	}
	if gotAdd.Secret.Secret().Reveal() != v || gotAdd.Name != add.Name || gotAdd.Kind != add.Kind ||
		gotAdd.Provider != add.Provider || gotAdd.Client != add.Client || !gotAdd.ExpiresAt.Equal(exp) {
		t.Fatalf("decoded add = %+v", gotAdd)
	}
	if err := gotAdd.Validate(); err != nil {
		t.Fatal(err)
	}

	rot := RotateCredentialRequest{Secret: p}
	wire, err = rot.MarshalWire()
	if err != nil {
		t.Fatal(err)
	}
	var gotRot RotateCredentialRequest
	if err := json.Unmarshal(wire, &gotRot); err != nil {
		t.Fatal(err)
	}
	if gotRot.Secret.Secret().Reveal() != v || gotRot.ExpiresAt != nil {
		t.Fatalf("decoded rotate = %+v", gotRot)
	}
}

func TestSecretPayloadDecodeRefusals(t *testing.T) {
	for _, in := range []string{`"` + Redacted + `"`, `42`, `null`, `{"v":"x"}`, `["x"]`} {
		var p SecretPayload
		err := json.Unmarshal([]byte(in), &p)
		if in == "null" { // decodes as empty, which the requests' Validate refuses
			if err != nil || !p.Empty() {
				t.Errorf("null: %v, empty %v", err, p.Empty())
			}
			continue
		}
		if !errors.Is(err, NewError(CodeInvalidArgument, "")) {
			t.Errorf("%s: %v, want invalid_argument", in, err)
		}
	}
	// A request encoded with encoding/json by mistake is refused on decode.
	b, _ := json.Marshal(AddCredentialRequest{Name: "k", Kind: KindAPIKey, Provider: "openai", Secret: NewSecretPayload(NewSecret(testSecret))})
	var r AddCredentialRequest
	if err := json.Unmarshal(b, &r); err == nil {
		t.Fatalf("redacted request decoded: %+v", r)
	}
	// An error never carries the value.
	var p SecretPayload
	if err := json.Unmarshal([]byte(`"`+Redacted+`"`), &p); err != nil && leaks(err.Error()) {
		t.Fatal(err)
	}
}

func TestEmptySecretRefused(t *testing.T) {
	if err := (AddCredentialRequest{Name: "k", Kind: KindAPIKey, Provider: "openai"}).Validate(); !isInvalid(err) {
		t.Errorf("add with no secret: %v", err)
	}
	if err := (RotateCredentialRequest{}).Validate(); !isInvalid(err) {
		t.Errorf("rotate with no secret: %v", err)
	}
	if err := (RotateCredentialRequest{Secret: NewSecretPayload(NewSecret("x"))}).Validate(); err != nil {
		t.Errorf("rotate: %v", err)
	}
}
