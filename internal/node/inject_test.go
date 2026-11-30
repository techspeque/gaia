//go:build linux || darwin

package node

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"net"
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
	env, secrets := profileEnv(base, subscriptionProfile(), "/state/s/ID/client", "/state/s/ID/login", "")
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
	env, secrets := profileEnv([]string{"PATH=/bin", "ANTHROPIC_API_KEY=k", "CLAUDE_CONFIG_DIR=/c"}, p, "/d", "/l", "")
	if !slices.Equal(env, []string{"PATH=/bin"}) || secrets != nil {
		t.Errorf("env %q secrets %d", env, len(secrets))
	}
}

const injectSessionToken = "gst_inject-session-token-0123456789"

// An API-key profile's environment: the forwarder's route as the base URL,
// the session token in the row's variable, a private configuration
// directory, and nothing the node holds of any provider.
func TestProfileEnvAPIKey(t *testing.T) {
	base := []string{
		"PATH=/usr/bin", "HOME=/home/u",
		"ANTHROPIC_API_KEY=node-key", "ANTHROPIC_AUTH_TOKEN=node-token", "ANTHROPIC_BASE_URL=http://node",
		"OPENAI_API_KEY=node-openai", "OPENAI_BASE_URL=http://node", "OPENCODE_CONFIG_CONTENT={}",
		"CLAUDE_CONFIG_DIR=/home/u/.claude", "XDG_DATA_HOME=/home/u/.data",
	}
	claude := &core.NodeProfile{Surface: core.SurfaceClaudeCode, Client: "claude", Provider: "anthropic",
		SecretVar: "ANTHROPIC_AUTH_TOKEN", ConfigDirVar: "CLAUDE_CONFIG_DIR",
		Secret: core.NewSecretPayload(core.NewSecret(injectSessionToken))}
	env, secrets := profileEnv(base, claude, "/c", "/l", "http://127.0.0.1:4242")
	want := []string{"PATH=/usr/bin", "HOME=/home/u", "CLAUDE_CONFIG_DIR=/c",
		"ANTHROPIC_BASE_URL=http://127.0.0.1:4242/anthropic", "ANTHROPIC_AUTH_TOKEN=" + injectSessionToken}
	if !slices.Equal(env, want) {
		t.Errorf("claude env\n got %q\nwant %q", env, want)
	}
	if !slices.Equal(secrets, []string{injectSessionToken}) {
		t.Errorf("secrets %d, want the token alone", len(secrets))
	}

	oc := &core.NodeProfile{Surface: core.SurfaceOpencode, Client: "opencode", Provider: "openai",
		SecretVar: "OPENAI_API_KEY", Secret: core.NewSecretPayload(core.NewSecret(injectSessionToken))}
	env, secrets = profileEnv(base, oc, "/c", "/l", "http://127.0.0.1:4242")
	want = []string{"PATH=/usr/bin", "HOME=/home/u",
		`OPENCODE_CONFIG_CONTENT={"provider":{"openai":{"options":{"baseURL":"http://127.0.0.1:4242/openai/v1"}}}}`,
		"XDG_DATA_HOME=/c/data", "XDG_CONFIG_HOME=/c/config", "XDG_STATE_HOME=/c/state", "XDG_CACHE_HOME=/c/cache",
		"OPENAI_API_KEY=" + injectSessionToken}
	if !slices.Equal(env, want) {
		t.Errorf("opencode env\n got %q\nwant %q", env, want)
	}
	if !slices.Equal(secrets, []string{injectSessionToken}) {
		t.Errorf("secrets %d, want the token alone", len(secrets))
	}
	in, _ := core.LookupAPIKeyInjection(core.SurfaceOpencode, "openai")
	if got := apiKeyClientDirs(in); !slices.Equal(got, []string{"data", "config", "state", "cache"}) {
		t.Errorf("client dirs %q", got)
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
	env, secrets := profileEnv(base, opencodeProfile(map[string]string{"OPENCODE_DISABLE_AUTOUPDATE": "1"}), "/c", "/l", "")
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

// apiKeyProfile is an API-key start's profile for surface and provider,
// with the session token.
func apiKeyProfile(surface core.SurfaceName, provider string) *core.NodeProfile {
	in, _ := core.LookupAPIKeyInjection(surface, provider)
	s, _ := core.LookupSurface(surface)
	return &core.NodeProfile{Surface: surface, Client: s.Client, Provider: provider,
		SecretVar: in.SecretVar, ConfigDirVar: in.ConfigDirVar,
		Secret: core.NewSecretPayload(core.NewSecret(injectSessionToken))}
}

// An API-key start runs claude with the forwarder's route as its base URL
// and the session token, never a provider variable of the node; its model
// request reaches the forwarder's upstream under the proxy prefix with the
// token; the record notes api_key and holds no token; the end releases the
// forwarder, which then has no listener.
func TestLocalSessionsAPIKeyStart(t *testing.T) {
	root := newRoot(t)
	up := &recordingUpstream{}
	f := &Forwarder{Dir: t.TempDir(), Upstream: up}
	t.Cleanup(f.Close)
	cfg := baseConfig(root, nil)
	cfg.APIKeys = f
	m := openManager(t, cfg)
	reg := &recordingRegistrar{m: m}
	l := &LocalSessions{Manager: m, WorkDir: t.TempDir(), Registrar: reg, Forwarder: f, Env: func() []string {
		return []string{"PATH=" + os.Getenv("PATH"), "ANTHROPIC_API_KEY=node-key", "ANTHROPIC_BASE_URL=http://node",
			"ANTHROPIC_AUTH_TOKEN=node-token"}
	}}
	id := newID(t)
	ns, err := l.StartSession(ctxT(t), core.NodeStartRequest{
		ID: id, Mode: core.SessionHeadless, Profile: apiKeyProfile(core.SurfaceClaudeCode, "anthropic"),
		Argv: []string{claudeAgent(t), "-p", "say ok", "env:ANTHROPIC_BASE_URL", "env:ANTHROPIC_AUTH_TOKEN",
			"env:ANTHROPIC_API_KEY", "env:CLAUDE_CONFIG_DIR", "stat:" + m.ClientDir(id), "sleep:300ms"},
	})
	if err != nil || ns.State != core.SessionRunning {
		t.Fatalf("start: %+v %v", ns, err)
	}
	addr := f.Addr()
	if addr == nil {
		t.Fatal("no forwarder listener while the session runs")
	}
	if rec, err := readRecord(m.dir(id)); err != nil || !rec.APIKey {
		t.Errorf("record %+v (%v), want api_key", rec, err)
	}
	if b, err := os.ReadFile(filepath.Join(m.dir(id), recordFile)); err != nil || strings.Contains(string(b), injectSessionToken) {
		t.Errorf("record holds the token (%v)", err)
	}
	waitState(t, m, id, core.SessionExited)
	out := scrollbackOf(t, m, id)
	base := "http://" + addr.String() + "/anthropic"
	for _, want := range []string{
		"call=200 ok\n", "ANTHROPIC_BASE_URL=" + base + "\n", "ANTHROPIC_AUTH_TOKEN=" + core.Redacted + "\n",
		"ANTHROPIC_API_KEY unset\n", "CLAUDE_CODE_OAUTH_TOKEN unset\n", "CLAUDE_CONFIG_DIR=" + m.ClientDir(id) + "\n",
		m.ClientDir(id) + " mode=700 entries=0\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, injectSessionToken) || strings.Contains(out, "node-token") || strings.Contains(out, "node-key") {
		t.Errorf("output:\n%s", out)
	}
	got := up.all()
	if len(got) != 1 || got[0].path != core.ProxyPrefix+"/anthropic/v1/messages" ||
		got[0].header.Get("Authorization") != "Bearer "+injectSessionToken {
		t.Errorf("upstream saw %+v", got)
	}
	waitFor(t, "the forwarder to close", func() bool { return f.Addr() == nil })
	if got := reg.values(); !slices.Equal(got, []string{injectSessionToken}) || reg.sessions != 0 {
		t.Errorf("registered %d values with %d sessions recorded first", len(got), reg.sessions)
	}
	noTokenUnder(t, root, injectSessionToken)
}

// An opencode API-key start: its four XDG directories empty in the
// private client directory, the forwarder's openai route in
// OPENCODE_CONFIG_CONTENT, the token in OPENAI_API_KEY, --standalone added,
// and no login, the node's included.
func TestLocalSessionsAPIKeyOpencode(t *testing.T) {
	f := &Forwarder{Dir: t.TempDir(), Upstream: &recordingUpstream{}}
	t.Cleanup(f.Close)
	cfg := baseConfig(newRoot(t), nil)
	cfg.APIKeys = f
	m := openManager(t, cfg)
	home := t.TempDir()
	plantOpencodeLogin(t, home)
	l := &LocalSessions{Manager: m, WorkDir: t.TempDir(), Forwarder: f, Env: func() []string {
		return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "OPENAI_API_KEY=node-key", "OPENCODE_CONFIG_CONTENT={}"}
	}}
	id := newID(t)
	dir := m.ClientDir(id)
	if _, err := l.StartSession(ctxT(t), core.NodeStartRequest{
		ID: id, Mode: core.SessionHeadless, Profile: apiKeyProfile(core.SurfaceOpencode, "openai"),
		Argv: []string{fakeOpencode, "run", "say ok", "env:OPENCODE_CONFIG_CONTENT", "env:OPENAI_API_KEY",
			"stat:$XDG_DATA_HOME", "stat:$XDG_CONFIG_HOME", "stat:$XDG_STATE_HOME", "stat:$XDG_CACHE_HOME"},
	}); err != nil {
		t.Fatal(err)
	}
	info := waitState(t, m, id, core.SessionExited)
	out := scrollbackOf(t, m, id)
	for _, want := range []string{
		"login=none\n", "OPENAI_API_KEY=" + core.Redacted + "\n",
		`OPENCODE_CONFIG_CONTENT={"provider":{"openai":{"options":{"baseURL":"http://127.0.0.1:`, `/openai/v1"}}}}` + "\n",
		filepath.Join(dir, "data") + " mode=700 entries=0\n", filepath.Join(dir, "config") + " mode=700 entries=0\n",
		filepath.Join(dir, "state") + " mode=700 entries=0\n", filepath.Join(dir, "cache") + " mode=700 entries=0\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "node-key") || strings.Contains(out, injectSessionToken) {
		t.Errorf("output:\n%s", out)
	}
	if !slices.Equal(info.Argv[:3], []string{fakeOpencode, "run", "--standalone"}) {
		t.Errorf("argv %q", info.Argv)
	}
	waitFor(t, "the forwarder to close", func() bool { return f.Addr() == nil })
}

// A forwarder that cannot bind refuses the start with reason start_failed
// and the reason, and records nothing; a node with no forwarder refuses it
// too; a subscription start never touches the forwarder.
func TestLocalSessionsAPIKeyHoldFails(t *testing.T) {
	f := &Forwarder{Dir: t.TempDir(), Upstream: &recordingUpstream{}, Listen: func(string, string) (net.Listener, error) {
		return nil, errors.New("address already in use")
	}}
	cfg := baseConfig(newRoot(t), nil)
	cfg.APIKeys = f
	m := openManager(t, cfg)
	l := &LocalSessions{Manager: m, WorkDir: t.TempDir(), Forwarder: f, Env: func() []string { return []string{"PATH=" + os.Getenv("PATH")} }}
	claude := claudeAgent(t)
	for name, ls := range map[string]*LocalSessions{"bind fails": l, "no forwarder": {Manager: m, WorkDir: t.TempDir()}} {
		_, err := ls.StartSession(ctxT(t), core.NodeStartRequest{
			ID: newID(t), Mode: core.SessionHeadless, Profile: apiKeyProfile(core.SurfaceClaudeCode, "anthropic"),
			Argv: []string{claude, "-p", "x"},
		})
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Details[core.DetailReason] != "start_failed" || ce.Details[core.DetailSessionState] != "" {
			t.Errorf("%s: %v, want start_failed with nothing recorded", name, err)
			continue
		}
		if name == "bind fails" && !strings.Contains(ce.Message, "address already in use") {
			t.Errorf("%s: the reason is not given: %s", name, ce.Message)
		}
	}
	if n := len(m.List()); n != 0 {
		t.Errorf("%d sessions recorded", n)
	}
	id := newID(t)
	if _, err := l.StartSession(ctxT(t), core.NodeStartRequest{
		ID: id, Mode: core.SessionHeadless, Profile: subscriptionProfile(), Argv: []string{claude, "-p", "x"},
	}); err != nil {
		t.Fatalf("a subscription start with a broken forwarder: %v", err)
	}
	waitState(t, m, id, core.SessionExited)
	if out := scrollbackOf(t, m, id); !strings.Contains(out, "login=env\n") || strings.Contains(out, "call=") {
		t.Errorf("subscription output:\n%s", out)
	}
}

// An API-key start of an id the node already has is a conflict that keeps
// the hold only of a live API-key session of that id: a retry of one that
// ended, or of a session not lent a key, leaves no listener (f-041).
func TestLocalSessionsAPIKeyDuplicateHold(t *testing.T) {
	f := &Forwarder{Dir: t.TempDir(), Upstream: &recordingUpstream{}}
	t.Cleanup(f.Close)
	cfg := baseConfig(newRoot(t), nil)
	cfg.APIKeys = f
	m := openManager(t, cfg)
	l := &LocalSessions{Manager: m, WorkDir: t.TempDir(), Forwarder: f, Env: func() []string { return []string{"PATH=" + os.Getenv("PATH")} }}
	claude := claudeAgent(t)
	start := func(id core.SessionID, p *core.NodeProfile, argv ...string) error {
		_, err := l.StartSession(ctxT(t), core.NodeStartRequest{
			ID: id, Mode: core.SessionHeadless, Profile: p, Argv: append([]string{claude, "-p", "x"}, argv...),
		})
		return err
	}
	conflict := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, core.NewError(core.CodeConflict, "")) {
			t.Fatalf("%s: %v, want a conflict", name, err)
		}
	}

	// Live: the duplicate leaves the running session's hold.
	live := newID(t)
	if err := start(live, apiKeyProfile(core.SurfaceClaudeCode, "anthropic"), "sleep:2s"); err != nil {
		t.Fatal(err)
	}
	conflict("live", start(live, apiKeyProfile(core.SurfaceClaudeCode, "anthropic")))
	if f.Addr() == nil {
		t.Fatal("the duplicate released a live session's hold")
	}
	waitState(t, m, live, core.SessionExited)
	waitFor(t, "the forwarder to close", func() bool { return f.Addr() == nil })

	// Ended: the retry is refused and its new hold released.
	conflict("ended", start(live, apiKeyProfile(core.SurfaceClaudeCode, "anthropic")))
	if a := f.Addr(); a != nil {
		t.Errorf("a refused retry of an ended session left the forwarder listening on %s", a)
	}

	// Not lent a key: the API-key duplicate releases its hold.
	sub := newID(t)
	if err := start(sub, subscriptionProfile(), "sleep:2s"); err != nil {
		t.Fatal(err)
	}
	conflict("subscription", start(sub, apiKeyProfile(core.SurfaceClaudeCode, "anthropic")))
	if a := f.Addr(); a != nil {
		t.Errorf("an API-key duplicate of a subscription session left the forwarder listening on %s", a)
	}
	waitState(t, m, sub, core.SessionExited)
}
