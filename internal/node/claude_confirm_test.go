//go:build linux || darwin

package node

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestClaudeCodeTakesTokenFromEnv is the check of docs/agents.md against
// the installed `claude`: with a throwaway HOME holding a planted file
// login, a fresh, empty CLAUDE_CONFIG_DIR and a fake
// CLAUDE_CODE_OAUTH_TOKEN, `claude -p` sends the fake token, never the
// planted login, as the bearer of its model request to ANTHROPIC_BASE_URL,
// a local upstream that answers 401. No real credential is used; the
// environment is built from nothing. Skipped when `claude` is not on PATH.
func TestClaudeCodeTakesTokenFromEnv(t *testing.T) {
	claude, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude is not on PATH: the Claude Code confirmation (docs/agents.md) needs the installed CLI")
	}
	const (
		token   = "sk-ant-oat01-gaia-confirm-fake-token-0000"
		planted = "sk-ant-oat01-gaia-confirm-planted-login-1111"
	)
	var mu sync.Mutex
	var seen []string // "token", "planted", "other" or "none", per model request
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/v1/messages") {
			auth := r.Header.Get("Authorization")
			which := "none"
			switch {
			case auth == "Bearer "+token:
				which = "token"
			case strings.Contains(auth, planted) || strings.Contains(r.Header.Get("x-api-key"), planted):
				which = "planted"
			case auth != "" || r.Header.Get("x-api-key") != "":
				which = "other"
			}
			mu.Lock()
			seen = append(seen, which)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"authentication_error","message":"invalid token"}}`))
	}))
	defer upstream.Close()

	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	login := `{"claudeAiOauth":{"accessToken":"` + planted + `","refreshToken":"` + planted +
		`","expiresAt":4102444800000,"scopes":["user:inference"],"subscriptionType":"max"}}`
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte(login), 0o600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "client")
	if err := os.Mkdir(config, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, claude, "-p", "say ok")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TERM=dumb",
		"USER=" + os.Getenv("USER"), "LOGNAME=" + os.Getenv("LOGNAME"),
		"CLAUDE_CONFIG_DIR=" + config,
		"CLAUDE_CODE_OAUTH_TOKEN=" + token,
		"ANTHROPIC_BASE_URL=" + upstream.URL,
	}
	out, err := cmd.CombinedOutput() // stdin is /dev/null
	if ctx.Err() != nil {
		t.Fatalf("claude did not finish in 90 s; output:\n%s", out)
	}
	mu.Lock()
	got := append([]string(nil), seen...)
	mu.Unlock()
	t.Logf("claude exited (%v); model requests by credential: %v", err, got)
	if len(got) == 0 {
		t.Fatalf("claude made no model request; output:\n%s", out)
	}
	for _, w := range got {
		if w != "token" {
			t.Errorf("a model request carried %s, want the fake token only", w)
		}
	}
	// The token is not written to the configuration directory.
	_ = filepath.WalkDir(config, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if b, rerr := os.ReadFile(p); rerr == nil && strings.Contains(string(b), token) {
				t.Errorf("%s holds the token", p)
			}
		}
		return nil
	})
}
