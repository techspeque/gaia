package core

import (
	"bytes"
	"encoding/json"
	"sort"
)

// MinSecretString is the shortest string inside an opaque login that
// SecretStrings takes as a secret. Shorter ones are the login's words, such
// as "oauth" or "openai", not its tokens; redacting them would cut those
// words out of every log line and scrollback.
const MinSecretString = 8

// SecretStrings returns the values to redact for a login held as an
// opaque secret, such as what `opencode auth export` printed: raw itself,
// and, when raw is JSON, every string value in it at any depth that is at
// least MinSecretString bytes long, once each, in a stable order. Nothing
// is read for meaning: the walk only finds the strings, so that a client
// printing one field of its login still has it redacted. Object keys are
// names, not values, and are not taken. A value that is not JSON yields
// raw alone; an empty raw yields nothing.
func SecretStrings(raw string) []string {
	if raw == "" {
		return nil
	}
	out := []string{raw}
	dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil || dec.More() {
		return out
	}
	seen := map[string]bool{raw: true}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			if len(x) >= MinSecretString && !seen[x] {
				seen[x] = true
				out = append(out, x)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				walk(x[k])
			}
		}
	}
	walk(v)
	return out
}

// SecretsOf wraps every value of SecretStrings(raw), for a
// SecretRegistrar.
func SecretsOf(raw string) []Secret {
	vs := SecretStrings(raw)
	out := make([]Secret, len(vs))
	for i, v := range vs {
		out[i] = NewSecret(v)
	}
	return out
}
