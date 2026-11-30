package node

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/techspeque/gaia/internal/core"
)

type registry struct {
	mu   sync.Mutex
	vals []string
}

func (r *registry) Register(s core.Secret) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.vals = append(r.vals, s.Reveal())
}

func (r *registry) got() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.vals)
}

// TestRegisterSecrets: a credential or store write has its secret
// registered before it is forwarded, and reaches the host byte for byte;
// nothing else is read.
func TestRegisterSecrets(t *testing.T) {
	cases := []struct {
		method, path, body string
		want               []string
	}{
		{http.MethodPost, core.CredentialsPath, `{"name":"a","kind":"api_key","provider":"anthropic","secret":"sk-1"}`, []string{"sk-1"}},
		{http.MethodPost, core.CredentialRotatePath("a"), `{"secret":"sk-\"2"}`, []string{`sk-"2`}},
		{http.MethodPost, core.StoreUnlockPath, `{"passphrase":"pw"}`, []string{"pw"}},
		{http.MethodPost, core.StorePassphrasePath, `{"passphrase":"pw2"}`, []string{"pw2"}},
		{http.MethodPost, core.CredentialsPath, `not json`, nil},
		{http.MethodPost, core.SessionsPath, `{"secret":"not-read"}`, nil},
		{http.MethodGet, core.CredentialsPath, ``, nil},
		{http.MethodDelete, core.CredentialPath("a"), ``, nil},
	}
	for _, c := range cases {
		reg := &registry{}
		var forwarded string
		var atForward []string
		next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atForward = reg.got()
			b, _ := io.ReadAll(r.Body)
			forwarded = string(b)
			if r.ContentLength >= 0 && int(r.ContentLength) != len(b) {
				t.Errorf("%s %s: ContentLength %d, body %d", c.method, c.path, r.ContentLength, len(b))
			}
			w.WriteHeader(http.StatusNoContent)
		})
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
		rec := httptest.NewRecorder()
		RegisterSecrets(reg, next).ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("%s %s: status %d", c.method, c.path, rec.Code)
		}
		if forwarded != c.body {
			t.Errorf("%s %s: forwarded %q, want %q", c.method, c.path, forwarded, c.body)
		}
		if !slices.Equal(atForward, c.want) {
			t.Errorf("%s %s: registered %q before forwarding, want %q", c.method, c.path, atForward, c.want)
		}
	}
}

func TestRegisterSecretsBoundsBody(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })
	body := `{"secret":"` + strings.Repeat("x", maxSecretBody) + `"}`
	rec := httptest.NewRecorder()
	RegisterSecrets(&registry{}, next).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, core.CredentialsPath, strings.NewReader(body)))
	if called || rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body: forwarded=%v status=%d", called, rec.Code)
	}
}
