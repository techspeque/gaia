package core

import (
	"slices"
	"testing"
)

// Every string value of a nested JSON login is collected, the whole value
// first; keys, numbers, booleans and short words are not.
func TestSecretStringsNested(t *testing.T) {
	raw := `[{"id":"cred-0123456789","integrationID":"openai","label":"ChatGPT Pro seat","active":true,` +
		`"value":{"type":"oauth","access":"at-abcdefghijklmnop","refresh":"rt-qrstuvwxyz012345","expires":1767225600000,` +
		`"scopes":["openid-profile-x","offline_access"],"nested":{"deeper":{"token":"deep-secret-0001"}}}},` +
		`{"value":{"key":"sk-proj-ZYXWVUTSRQ"},"id":"cred-0123456789"}]`
	got := SecretStrings(raw)
	if len(got) == 0 || got[0] != raw {
		t.Fatalf("first value is not the whole login: %q", got)
	}
	for _, want := range []string{"cred-0123456789", "ChatGPT Pro seat", "at-abcdefghijklmnop", "rt-qrstuvwxyz012345",
		"openid-profile-x", "offline_access", "deep-secret-0001", "sk-proj-ZYXWVUTSRQ"} {
		if !slices.Contains(got, want) {
			t.Errorf("%q not collected", want)
		}
	}
	for _, not := range []string{"openai", "oauth", "integrationID", "access", "value", "1767225600000", "true"} {
		if slices.Contains(got, not) {
			t.Errorf("%q collected", not)
		}
	}
	seen := map[string]bool{}
	for _, s := range got {
		if seen[s] {
			t.Errorf("%q twice", s)
		}
		seen[s] = true
	}
	if again := SecretStrings(raw); !slices.Equal(got, again) {
		t.Errorf("order not stable: %q then %q", got, again)
	}
}

// A value that is not JSON, or is more than one JSON value, is one
// secret; empty is none.
func TestSecretStringsNotJSON(t *testing.T) {
	for _, raw := range []string{"sk-ant-oat01-plain-token", `{"a":"bbbbbbbbbbbb"`, `"x" "yyyyyyyyyyyy"`, `{"a":"bbbbbbbbbbbb"} trailing`} {
		if got := SecretStrings(raw); !slices.Equal(got, []string{raw}) {
			t.Errorf("SecretStrings(%q) = %q, want the value alone", raw, got)
		}
	}
	if got := SecretStrings(""); got != nil {
		t.Errorf("empty: %q", got)
	}
	// A JSON string is its own value, once.
	if got := SecretStrings(`"a-long-json-string"`); !slices.Equal(got, []string{`"a-long-json-string"`, "a-long-json-string"}) {
		t.Errorf("JSON string: %q", got)
	}
	vs := SecretsOf(`{"k":"0123456789ab"}`)
	if len(vs) != 2 || vs[0].Reveal() != `{"k":"0123456789ab"}` || vs[1].Reveal() != "0123456789ab" {
		t.Errorf("SecretsOf: %d values", len(vs))
	}
}
