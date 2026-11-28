//go:build linux || darwin

package node

import (
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/techspeque/gaia/internal/core"
)

const injectToken = "sk-ant-oat01-inject-test-5d1e2b"

func subscriptionProfile() *core.NodeProfile {
	return &core.NodeProfile{
		Surface: core.SurfaceClaudeCode, Client: "claude",
		Env:       map[string]string{"ANTHROPIC_MODEL": "opus", "TERM": "dumb"},
		SecretVar: "CLAUDE_CODE_OAUTH_TOKEN", ConfigDirVar: "CLAUDE_CONFIG_DIR",
		Secret: core.NewSecretPayload(core.NewSecret(injectToken)),
	}
}

func TestProfileEnv(t *testing.T) {
	base := []string{
		"PATH=/usr/bin", "HOME=/home/u", "TERM=xterm",
		"ANTHROPIC_API_KEY=node-key", "anthropic_auth_token=node-lower", "CLAUDE_CODE_OAUTH_TOKEN=node-token",
		"OPENAI_API_KEY=node-openai", "ANTHROPIC_BASE_URL=http://node", "OPENAI_BASE_URL=http://node",
		"CLAUDE_CONFIG_DIR=/home/u/.claude-other", "Claude_Config_Dir=/x", "AWS_BEARER_TOKEN_BEDROCK=b",
		"NOEQUALS",
	}
	env, secrets := profileEnv(base, subscriptionProfile(), "/state/s/ID/client")
	want := []string{
		"PATH=/usr/bin", "HOME=/home/u", "NOEQUALS",
		"ANTHROPIC_MODEL=opus", "TERM=dumb",
		"CLAUDE_CONFIG_DIR=/state/s/ID/client",
		"CLAUDE_CODE_OAUTH_TOKEN=" + injectToken,
	}
	if !slices.Equal(env, want) {
		t.Errorf("env\n got %q\nwant %q", env, want)
	}
	if !slices.Equal(secrets, []string{injectToken}) {
		t.Errorf("secrets %d, want the token alone", len(secrets))
	}
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if core.IsSessionRemovedEnvVar(name) && name != "CLAUDE_CONFIG_DIR" && name != "CLAUDE_CODE_OAUTH_TOKEN" {
			t.Errorf("%s inherited", kv)
		}
	}
	// The base is not changed.
	if base[3] != "ANTHROPIC_API_KEY=node-key" {
		t.Error("base changed")
	}
}

func TestProfileEnvNoSecret(t *testing.T) {
	p := &core.NodeProfile{Surface: core.SurfaceClaudeCode, Client: "claude"}
	env, secrets := profileEnv([]string{"PATH=/bin", "ANTHROPIC_API_KEY=k", "CLAUDE_CONFIG_DIR=/c"}, p, "/d")
	if !slices.Equal(env, []string{"PATH=/bin"}) || secrets != nil {
		t.Errorf("env %q secrets %d", env, len(secrets))
	}
}

// recordingRegistrar records registrations, and what the manager held at
// the first one.
type recordingRegistrar struct {
	mu       sync.Mutex
	got      []string
	sessions int // the manager's sessions at the first registration
	m        *Manager
}

func (r *recordingRegistrar) Register(s core.Secret) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.got) == 0 && r.m != nil {
		r.sessions = len(r.m.List())
	}
	r.got = append(r.got, s.Reveal())
}

func (r *recordingRegistrar) values() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.got)
}

// claudeAgent is the fake agent under the base name claude.
func claudeAgent(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	p := dir + "/claude"
	b, err := os.ReadFile(fakeAgent)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// A profile start runs claude with the token and a private, empty
// configuration directory, and none of the node's credential variables;
// another argv[0] is refused before anything is recorded.
func TestLocalSessionsProfileStart(t *testing.T) {
	m := openManager(t, baseConfig(newRoot(t), nil))
	home := t.TempDir()
	if err := os.MkdirAll(home+"/.claude", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(home+"/.claude/.credentials.json", []byte(`{"claudeAiOauth":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	reg := &recordingRegistrar{m: m}
	l := &LocalSessions{Manager: m, WorkDir: t.TempDir(), Registrar: reg, Env: func() []string {
		return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "ANTHROPIC_API_KEY=node-key", "CLAUDE_CODE_OAUTH_TOKEN=node-token"}
	}}
	claude := claudeAgent(t)
	id := newID(t)
	_, err := l.StartSession(ctxT(t), core.NodeStartRequest{
		ID: id, Mode: core.SessionHeadless, Profile: subscriptionProfile(),
		Argv: []string{claude, "-p", "say ok", "env:ANTHROPIC_API_KEY", "env:CLAUDE_CONFIG_DIR", "stat:" + m.ClientDir(id)},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, m, id, core.SessionExited)
	out := scrollbackOf(t, m, id)
	for _, want := range []string{
		"login=env\n", "CLAUDE_CODE_OAUTH_TOKEN=" + core.Redacted + "\n", "ANTHROPIC_API_KEY unset\n",
		"CLAUDE_CONFIG_DIR=" + m.ClientDir(id) + "\n", m.ClientDir(id) + " mode=700 entries=0\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, injectToken) || strings.Contains(out, "node-token") {
		t.Errorf("output:\n%s", out)
	}
	if got := reg.values(); !slices.Equal(got, []string{injectToken}) || reg.sessions != 0 {
		t.Errorf("registered %d values with %d sessions recorded first", len(got), reg.sessions)
	}

	for name, argv0 := range map[string]string{"another client": fakeAgent, "lookalike": claude + "-x"} {
		_, err = l.StartSession(ctxT(t), core.NodeStartRequest{
			ID: newID(t), Mode: core.SessionHeadless, Profile: subscriptionProfile(), Argv: []string{argv0, "environ"},
		})
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Details[core.DetailReason] != "profile_rejected" || ce.Details[core.DetailSessionState] != "" {
			t.Errorf("%s: %v, want profile_rejected with nothing recorded", name, err)
		}
	}
	if n := len(m.List()); n != 1 {
		t.Errorf("%d sessions recorded, want only the claude one", n)
	}
}

// Without a profile the session gets the node's environment unchanged.
func TestLocalSessionsNoProfileUnchanged(t *testing.T) {
	m := openManager(t, baseConfig(newRoot(t), nil))
	l := &LocalSessions{Manager: m, WorkDir: t.TempDir(), Env: func() []string {
		return []string{"PATH=" + os.Getenv("PATH"), "ANTHROPIC_API_KEY=node-key", "CLAUDE_CONFIG_DIR=/c"}
	}}
	id := newID(t)
	if _, err := l.StartSession(ctxT(t), core.NodeStartRequest{
		ID: id, Mode: core.SessionHeadless, Argv: []string{claudeAgent(t), "-p", "x", "env:ANTHROPIC_API_KEY", "env:CLAUDE_CONFIG_DIR"},
	}); err != nil {
		t.Fatal(err)
	}
	waitState(t, m, id, core.SessionExited)
	out := scrollbackOf(t, m, id)
	for _, want := range []string{"login=none\n", "CLAUDE_CODE_OAUTH_TOKEN unset\n", "ANTHROPIC_API_KEY=node-key\n", "CLAUDE_CONFIG_DIR=/c\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(m.ClientDir(id)); err == nil {
		t.Error("a session without a profile has a client directory")
	}
}
