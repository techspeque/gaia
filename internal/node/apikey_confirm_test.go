//go:build linux || darwin

package node

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// The checks of docs/agents.md ("API keys through the forwarder") against
// the installed clients, through Gaia's own API-key rows
// (core.Injections) and the environment profileEnv builds: the client
// sends every model request to the forwarder's route, path kept, with the
// session token as a bearer header, never a login planted under HOME, and
// writes the token to no file. The upstream stands in for the forwarder:
// it records which known value arrived in which header, never the value,
// and answers 401. No real credential is used; the environment is built
// from nothing. Each is skipped when its client is not on PATH.

// headerLog records, per request, the path and which known value arrived
// in which header.
type headerLog struct {
	mu   sync.Mutex
	reqs []string // "METHOD PATH auth=WHICH x-api-key=WHICH"
}

func (h *headerLog) handler(token, planted, body string) http.Handler {
	which := func(v string) string {
		switch {
		case v == "":
			return "none"
		case v == "Bearer "+token || v == token:
			return "token"
		case strings.Contains(v, planted):
			return "planted"
		}
		return "other"
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.reqs = append(h.reqs, r.Method+" "+r.URL.Path+" auth="+which(r.Header.Get("Authorization"))+
			" x-api-key="+which(r.Header.Get("x-api-key")))
		h.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(body))
	})
}

func (h *headerLog) all() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.reqs...)
}

// confirmEnv builds the session environment of an API-key profile of
// surface and provider, as LocalSessions does, with the forwarder at
// fwdBase and a fresh private client directory, and returns it with the
// directory.
func confirmEnv(t *testing.T, surface core.SurfaceName, provider, token, fwdBase string, base []string) ([]string, string) {
	t.Helper()
	in, ok := core.LookupAPIKeyInjection(surface, provider)
	if !ok {
		t.Fatalf("no API-key row for %s/%s", surface, provider)
	}
	s, _ := core.LookupSurface(surface)
	p := &core.NodeProfile{Surface: surface, Client: s.Client, Provider: provider,
		SecretVar: in.SecretVar, ConfigDirVar: in.ConfigDirVar, Secret: core.NewSecretPayload(core.NewSecret(token))}
	client := filepath.Join(t.TempDir(), "client")
	if err := os.Mkdir(client, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, sub := range apiKeyClientDirs(in) {
		if err := os.Mkdir(filepath.Join(client, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env, _ := profileEnv(base, p, client, "", fwdBase)
	return env, client
}

// runUntil runs cmd until it exits, or until requests holds at least one
// line and a little more time has passed, then stops it. A client that
// retries against the 401 is stopped that way.
func runUntil(t *testing.T, cmd *exec.Cmd, cancel context.CancelFunc, requests func() []string) {
	t.Helper()
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { done <- cmd.Wait() }()
	deadline := time.After(90 * time.Second)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	var seenAt time.Time
	for {
		select {
		case err := <-done:
			t.Logf("client exited: %v", err)
			return
		case <-deadline:
			cancel()
			<-done
			t.Log("client stopped at 90 s")
			return
		case <-tick.C:
			if len(requests()) > 0 && seenAt.IsZero() {
				seenAt = time.Now()
			}
			if !seenAt.IsZero() && time.Since(seenAt) > 5*time.Second {
				cancel()
				<-done
				t.Log("client stopped after its requests")
				return
			}
		}
	}
}

// noValueUnder fails if any file under root holds v.
func noValueUnder(t *testing.T, root, v, what string) {
	t.Helper()
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&fs.ModeSocket != 0 {
			return nil
		}
		if b, err := os.ReadFile(p); err == nil && strings.Contains(string(b), v) {
			t.Errorf("%s holds the %s", p, what)
		}
		return nil
	})
}

// TestClaudeCodeAPIKeyThroughForwarder: `claude -p` with the forwarder's
// /anthropic route as ANTHROPIC_BASE_URL and the token in
// ANTHROPIC_AUTH_TOKEN sends every model request to
// /anthropic/v1/messages with the token as a bearer header, no x-api-key,
// and never the planted login.
func TestClaudeCodeAPIKeyThroughForwarder(t *testing.T) {
	claude, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude is not on PATH: the API-key confirmation (docs/agents.md) needs the installed CLI")
	}
	const (
		token   = "gst_gaia-confirm-fake-session-token-2222"
		planted = "sk-ant-oat01-gaia-confirm-planted-login-3333"
	)
	log := &headerLog{}
	up := httptest.NewServer(log.handler(token, planted,
		`{"type":"error","error":{"type":"authentication_error","message":"invalid token"}}`))
	defer up.Close()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	login := `{"claudeAiOauth":{"accessToken":"` + planted + `","refreshToken":"` + planted +
		`","expiresAt":4102444800000,"scopes":["user:inference"],"subscriptionType":"max"}}`
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte(login), 0o600); err != nil {
		t.Fatal(err)
	}
	env, client := confirmEnv(t, core.SurfaceClaudeCode, "anthropic", token, up.URL, []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TERM=dumb",
		"USER=" + os.Getenv("USER"), "LOGNAME=" + os.Getenv("LOGNAME"),
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, claude, "-p", "say ok")
	cmd.Dir, cmd.Env = t.TempDir(), env
	runUntil(t, cmd, cancel, log.all)
	reqs := log.all()
	t.Logf("requests: %q", reqs)
	models := 0
	for _, r := range reqs {
		if strings.Contains(r, "planted") || strings.Contains(r, "other") {
			t.Errorf("request carried something other than the token: %s", r)
		}
		if strings.HasPrefix(r, "POST /anthropic/v1/messages ") {
			models++
			if !strings.HasSuffix(r, "auth=token x-api-key=none") {
				t.Errorf("model request %s, want the token as a bearer header only", r)
			}
		} else if !strings.Contains(r, " /anthropic/") {
			t.Errorf("request off the route: %s", r)
		}
	}
	if models == 0 {
		t.Fatal("claude made no model request to /anthropic/v1/messages")
	}
	noValueUnder(t, client, token, "token")
}

// TestOpencodeAPIKeyThroughForwarder: `opencode run --standalone` with its
// four XDG directories private and empty, the forwarder's /openai route in
// OPENCODE_CONFIG_CONTENT and the token in OPENAI_API_KEY sends its model
// requests under /openai/v1/ with the token as a bearer header, never the
// API-key login planted under HOME.
func TestOpencodeAPIKeyThroughForwarder(t *testing.T) {
	opencode, err := exec.LookPath("opencode")
	if err != nil {
		t.Skip("opencode is not on PATH: the API-key confirmation (docs/agents.md) needs the installed CLI")
	}
	const (
		token   = "gst_gaia-confirm-fake-session-token-4444"
		planted = "sk-gaia-confirm-planted-5555555555555555"
	)
	log := &headerLog{}
	up := httptest.NewServer(log.handler(token, planted,
		`{"error":{"message":"invalid key","type":"invalid_request_error","code":"invalid_api_key"}}`))
	defer up.Close()
	home := t.TempDir()
	base := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TERM=dumb",
		"USER=" + os.Getenv("USER"), "LOGNAME=" + os.Getenv("LOGNAME"),
		"OPENCODE_DISABLE_AUTOUPDATE=1",
	}
	// The planted login, in the throwaway HOME's own store.
	sub, _ := core.LookupInjection(core.SurfaceOpencode, core.KindSubscription)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	imp := exec.CommandContext(ctx, opencode, sub.ImportArgv...)
	imp.Dir, imp.Env = t.TempDir(), base
	imp.Stdin = strings.NewReader(`[{"id":"gaia-confirm-planted","integrationID":"openai","label":"gaia-confirm","active":true,` +
		`"value":{"type":"key","key":"` + planted + `"}}]`)
	if out, err := imp.CombinedOutput(); err != nil {
		cancel()
		t.Fatalf("planting a login: %v\n%s", err, strings.ReplaceAll(string(out), planted, "PLANTED"))
	}
	cancel()

	in, _ := core.LookupAPIKeyInjection(core.SurfaceOpencode, "openai")
	env, client := confirmEnv(t, core.SurfaceOpencode, "openai", token, up.URL, base)
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	argv := core.WithRunArgs([]string{opencode, "run", "-m", "openai/gpt-5.2", "say ok"}, in.RunArgs)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = t.TempDir(), env
	runUntil(t, cmd, cancel, log.all)
	reqs := log.all()
	t.Logf("requests: %q", reqs)
	if len(reqs) == 0 {
		t.Fatal("opencode made no request to the forwarder")
	}
	for _, r := range reqs {
		if !strings.Contains(r, " /openai/v1/") || !strings.HasSuffix(r, "auth=token x-api-key=none") {
			t.Errorf("request %s, want under /openai/v1/ with the token as a bearer header only", r)
		}
	}
	noValueUnder(t, client, token, "token")
}
