//go:build linux || darwin

package node

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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
	env, secrets := profileEnv(base, subscriptionProfile(), "/state/s/ID/client", "/state/s/ID/login")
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
	env, secrets := profileEnv([]string{"PATH=/bin", "ANTHROPIC_API_KEY=k", "CLAUDE_CONFIG_DIR=/c"}, p, "/d", "/l")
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

// An opencode login, as the host lends it: opaque, a token inside.
const (
	ocToken = "rt-inject-test-77aa31-opaque"
	ocLogin = `[{"id":"cred-1","value":{"type":"oauth","refresh":"` + ocToken + `"}}]`
	// ocPlanted is a login already on the node, in the user's own store.
	ocPlanted = "planted-local-opencode-login-0000"
)

func opencodeProfile(env map[string]string) *core.NodeProfile {
	return &core.NodeProfile{Surface: core.SurfaceOpencode, Client: "opencode", Env: env, StoreDir: true,
		Secret: core.NewSecretPayload(core.NewSecret(ocLogin))}
}

// argLogAgent is a script under the base name opencode that appends its
// arguments to argLog, one run per line, then runs the fake opencode.
func argLogAgent(t *testing.T, argLog string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "opencode")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + argLog + "'\nexec '" + fakeOpencode + "' \"$@\"\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func sha12(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:12]
}

// plantOpencodeLogin puts a login in the fake opencode's default store
// under home, as a user signed in on the node would have.
func plantOpencodeLogin(t *testing.T, home string) string {
	t.Helper()
	p := filepath.Join(home, ".local", "share", "opencode", "auth.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(ocPlanted), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// A directory-form profile points the four XDG base directories into the
// login directory, puts no secret in the environment, and has every
// string of the login redacted.
func TestProfileEnvStoreDir(t *testing.T) {
	base := []string{"PATH=/usr/bin", "HOME=/home/u", "XDG_DATA_HOME=/home/u/.data", "xdg_config_home=/x",
		"XDG_RUNTIME_DIR=/run/user/1", "OPENAI_API_KEY=k", "OPENAI_BASE_URL=http://node"}
	env, secrets := profileEnv(base, opencodeProfile(map[string]string{"OPENCODE_DISABLE_AUTOUPDATE": "1"}), "/c", "/l")
	want := []string{"PATH=/usr/bin", "HOME=/home/u", "XDG_RUNTIME_DIR=/run/user/1", "OPENCODE_DISABLE_AUTOUPDATE=1",
		"XDG_DATA_HOME=/l/data", "XDG_CONFIG_HOME=/l/config", "XDG_STATE_HOME=/l/state", "XDG_CACHE_HOME=/l/cache"}
	if !slices.Equal(env, want) {
		t.Errorf("env\n got %q\nwant %q", env, want)
	}
	if !slices.Equal(secrets, core.SecretStrings(ocLogin)) || !slices.Contains(secrets, ocToken) {
		t.Errorf("secrets %d values, want the login's strings", len(secrets))
	}
	for _, kv := range env {
		if strings.Contains(kv, ocToken) {
			t.Errorf("%s holds the login", kv)
		}
	}
}

// An opencode profile start imports the lent login into the private
// directory with the login on standard input, never in an argument; the
// session uses it and never the login planted on the node, with
// --standalone after run; the directory is 0700 and its files 0600 while
// the session runs; at the end the login is exported and returned, and the
// directory removed.
func TestLocalSessionsOpencodeStart(t *testing.T) {
	root := newRoot(t)
	h := &loginHost{}
	m := openManager(t, baseConfig(root, h))
	home := t.TempDir()
	planted := plantOpencodeLogin(t, home)
	argLog := filepath.Join(t.TempDir(), "args")
	oc := argLogAgent(t, argLog)
	reg := &recordingRegistrar{m: m}
	l := &LocalSessions{Manager: m, WorkDir: t.TempDir(), Registrar: reg, Env: func() []string {
		return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_DATA_HOME=" + home + "/.local/share", "OPENAI_API_KEY=node-key"}
	}}
	id := newID(t)
	dir := m.LoginDir(id)
	ns, err := l.StartSession(ctxT(t), core.NodeStartRequest{
		ID: id, Mode: core.SessionHeadless, Profile: opencodeProfile(nil),
		Argv: []string{oc, "run", "say ok", "env:XDG_DATA_HOME", "env:OPENAI_API_KEY", "sleep:1500ms"},
	})
	if err != nil || ns.State != core.SessionRunning {
		t.Fatalf("start: %+v %v", ns, err)
	}
	wantModes(t, dir)
	stored := filepath.Join(dir, "data", "opencode", "auth.json")
	if b, err := os.ReadFile(stored); err != nil || string(b) != ocLogin {
		t.Fatalf("the private store holds %q (%v)", b, err)
	}
	waitState(t, m, id, core.SessionExited)
	out := scrollbackOf(t, m, id)
	for _, want := range []string{"login=dir:" + stored + "\n", "login-sha=" + sha12(ocLogin) + "\n",
		"XDG_DATA_HOME=" + filepath.Join(dir, "data") + "\n", "OPENAI_API_KEY unset\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, ocToken) || strings.Contains(out, ocPlanted) || strings.Contains(out, sha12(ocPlanted)) {
		t.Errorf("output:\n%s", out)
	}
	if info, _ := m.Get(id); !slices.Equal(info.Argv[:3], []string{oc, "run", "--standalone"}) {
		t.Errorf("argv %q", info.Argv)
	}
	logins := h.waitLogins(t, 1)
	if !logins[0].Exported || logins[0].Secret.Secret().Reveal() != ocLogin {
		t.Errorf("returned %+v", logins[0])
	}
	waitFor(t, "the login directory to go", func() bool { _, err := os.Stat(dir); return errors.Is(err, fs.ErrNotExist) })
	b, err := os.ReadFile(argLog)
	if err != nil {
		t.Fatal(err)
	}
	runs := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(runs) != 3 || runs[0] != "auth import --standalone" || !strings.HasPrefix(runs[1], "run --standalone say ok") ||
		runs[2] != "auth export --standalone" {
		t.Errorf("client runs %q", runs)
	}
	if strings.Contains(string(b), ocToken) {
		t.Error("the login was in an argument")
	}
	if b, _ := os.ReadFile(planted); string(b) != ocPlanted {
		t.Error("the node's own login changed")
	}
	if got := reg.values(); !slices.Contains(got, ocToken) || !slices.Contains(got, ocLogin) || reg.sessions != 0 {
		t.Errorf("registered %d values with %d sessions recorded first", len(got), reg.sessions)
	}
	noTokenUnder(t, root, ocToken)
}

// wantModes checks dir is 0700 and everything in it 0700 (directories)
// or 0600 (files).
func wantModes(t *testing.T, dir string) {
	t.Helper()
	n := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		want := fs.FileMode(0o600)
		if d.IsDir() {
			want = 0o700
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s mode %o, want %o", p, fi.Mode().Perm(), want)
		}
		n++
		return nil
	})
	if err != nil || n < 2 {
		t.Fatalf("walking %s: %d entries, %v", dir, n, err)
	}
}

// A client that refuses the lent login fails the start with reason
// profile_rejected, the session recorded failed, no directory left and
// nothing returned.
func TestLocalSessionsOpencodeImportFails(t *testing.T) {
	h := &loginHost{}
	m := openManager(t, baseConfig(newRoot(t), h))
	l := &LocalSessions{Manager: m, WorkDir: t.TempDir(), Env: func() []string { return []string{"PATH=" + os.Getenv("PATH")} }}
	id := newID(t)
	_, err := l.StartSession(ctxT(t), core.NodeStartRequest{
		ID: id, Mode: core.SessionHeadless, Profile: opencodeProfile(map[string]string{"GAIA_FAKE_IMPORT_FAIL": "1"}),
		Argv: []string{fakeOpencode, "run", "x"},
	})
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Details[core.DetailReason] != "profile_rejected" || ce.Details[core.DetailSessionState] != "failed" ||
		strings.Contains(ce.Message, ocToken) {
		t.Fatalf("import refused: %v", err)
	}
	if info, _ := m.Get(id); info.State != core.SessionFailed {
		t.Errorf("state %s", info.State)
	}
	if _, err := os.Stat(m.LoginDir(id)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("login directory after a failed import: %v", err)
	}
	h.waitReports(t, id, core.SessionFailed)
	if got := h.loginsOf(); len(got) != 0 {
		t.Errorf("a session that never ran returned %d logins", len(got))
	}
	// A client that is not there is refused before anything is recorded.
	_, err = l.StartSession(ctxT(t), core.NodeStartRequest{
		ID: newID(t), Mode: core.SessionHeadless, Profile: opencodeProfile(nil), Argv: []string{"missing/opencode", "run", "x"},
	})
	if !errors.As(err, &ce) || ce.Details[core.DetailReason] != "profile_rejected" || ce.Details[core.DetailSessionState] != "" {
		t.Errorf("client not found: %v", err)
	}
}
