package proxy

import (
	"crypto/sha256"
	"strings"
	"testing"
)

func TestNewToken(t *testing.T) {
	seen := map[string]bool{}
	for range 100 {
		s, err := NewToken()
		if err != nil {
			t.Fatal(err)
		}
		tok := s.Reveal()
		if !strings.HasPrefix(tok, TokenPrefix) || len(tok) != len(TokenPrefix)+43 {
			t.Fatalf("token %q: want %s and 43 base64url characters", tok, TokenPrefix)
		}
		if !WellFormed(tok) {
			t.Fatalf("token %q is not well formed", tok)
		}
		if seen[tok] {
			t.Fatal("a token repeated")
		}
		seen[tok] = true
		if HashToken(tok) != sha256.Sum256([]byte(tok)) {
			t.Fatal("HashToken is not SHA-256 of the token")
		}
	}
}

func TestWellFormed(t *testing.T) {
	good, _ := NewToken()
	g := good.Reveal()
	for _, bad := range []string{
		"", TokenPrefix, "sk-ant-" + g[len(TokenPrefix):], g + "A", g[:len(g)-1],
		g[:len(g)-1] + "=", g[:len(g)-1] + "+", strings.ToUpper(g[:len(TokenPrefix)]) + g[len(TokenPrefix):],
	} {
		if WellFormed(bad) {
			t.Errorf("WellFormed(%q) = true", bad)
		}
	}
}
