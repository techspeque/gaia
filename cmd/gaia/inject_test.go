package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// lentToken is the subscription token the test lends: no file, log line,
// scrollback, API answer or argument list may hold it.
const lentToken = "sk-ant-oat01-PLANTED-lent-e2e-4c8d2f"

// TestSubscriptionInjectionEndToEnd: against `gaia host --node` whose
// environment holds provider variables and whose HOME holds a Claude Code
// login, `gaia run --profile` runs the fake agent copied as `claude` with
// the lent token in CLAUDE_CODE_OAUTH_TOKEN (login=env), a private 0700,
// empty CLAUDE_CONFIG_DIR and none of the daemon's provider variables.
// The token is in no file under the state directory, no log line, no
// scrollback, no API answer and no argument list; the private directory
// is gone after the session; a daemon restart mid-session leaves the
// session running. Another argv[0] with the profile exits 92.
func TestSubscriptionInjectionEndToEnd(t *testing.T) {
	skipIfNoDaemon(t)
	agent := fakeAgent(t)
	bin := t.TempDir()
	claude := filepath.Join(bin, "claude")
	b, err := os.ReadFile(agent)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claude, b, 0o755); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	const localLogin = "sk-ant-oat01-PLANTED-local-login-9a0e"
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"),
		[]byte(`{"claudeAiOauth":{"accessToken":"`+localLogin+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	daemonEnv := []string{
		"HOME=" + home,
		"ANTHROPIC_API_KEY=daemon-anthropic-key", "ANTHROPIC_AUTH_TOKEN=daemon-auth-token",
		"CLAUDE_CODE_OAUTH_TOKEN=daemon-oauth-token", "OPENAI_API_KEY=daemon-openai-key",
		"ANTHROPIC_BASE_URL=http://daemon.invalid", "CLAUDE_CONFIG_DIR=" + filepath.Join(home, ".claude"),
	}

	// Before the daemon starts: it copies the environment, and its node's
	// checkout needs the test's git identity.
	isolateGit(t)
	e := newE2EDirs(t)
	state := shortState(t)
	args := []string{"--node", "--state", state, "--key-file", e.keyFile}
	d := startDaemonEnv(t, e.xdg, daemonEnv, args...)
	d.waitReady(t)
	waitLocalOnline(t, d)
	nodeName := d.nodes(t)[0].Name
	base := t.TempDir()
	remote, caller := filepath.Join(base, "remote.git"), filepath.Join(base, "caller")
	gitIn(t, base, "init", "-q", "--bare", remote)
	gitIn(t, base, "clone", "-q", remote, caller)
	if err := os.WriteFile(filepath.Join(caller, "README"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, caller, "add", "README")
	gitIn(t, caller, "commit", "-qm", "first")
	gitIn(t, caller, "push", "-q", "-u", "origin", "main")

	var cliOut strings.Builder
	cli := func(stdin string, args ...string) cliResult {
		t.Helper()
		var r cliResult
		if stdin != "" {
			r = runChildCLI(t, e.xdg, stdin, args...)
		} else {
			r = runChildIn(t, caller, e.xdg, args...)
		}
		cliOut.WriteString(r.out + r.errOut)
		return r
	}
	must := func(r cliResult) cliResult {
		t.Helper()
		if r.code != 0 {
			t.Fatalf("%q: exit %d %s %s\n%s", r.argv, r.code, r.out, r.errOut, d.stderr)
		}
		return r
	}
	must(cli(lentToken, "creds", "add", "claude-a", "--kind", "subscription", "--provider", "anthropic"))
	must(cli("", "profiles", "add", "claude-max", "--surface", "claude-code", "--cred", "claude-a"))

	// Headless, to the end.
	r := cli("", "run", "--node", nodeName, "--profile", "claude-max", "--wait", "--",
		claude, "-p", "say ok", "stat:$CLAUDE_CONFIG_DIR", "environ")
	if r.code != 0 {
		t.Fatalf("run: exit %d %q %q\n%s", r.code, r.out, r.errOut, d.stderr)
	}
	l := cliSessions(t, e.xdg)
	if len(l) != 1 || l[0].Credential != "claude-a" {
		t.Fatalf("sessions %+v", l)
	}
	clientDir := filepath.Join(state, sessionsDirName, l[0].ID.String(), "client")
	for _, want := range []string{
		"login=env\n", "CLAUDE_CODE_OAUTH_TOKEN=" + core.Redacted + "\n",
		clientDir + " mode=700 entries=0\n", "CLAUDE_CONFIG_DIR=" + clientDir + "\n",
	} {
		if !strings.Contains(r.out, want) {
			t.Errorf("output lacks %q:\n%s", want, r.out)
		}
	}
	for _, bad := range []string{"daemon-", "ANTHROPIC_API_KEY=", "ANTHROPIC_AUTH_TOKEN=", "OPENAI_API_KEY=", "ANTHROPIC_BASE_URL=", localLogin} {
		if strings.Contains(r.out, bad) {
			t.Errorf("the session saw %q:\n%s", bad, r.out)
		}
	}
	if _, err := os.Stat(clientDir); !os.IsNotExist(err) {
		t.Errorf("private client directory after the session: %v", err)
	}
	logs := must(cli("", "logs", l[0].ID.String()))
	if !strings.Contains(logs.out, "login=env") {
		t.Errorf("gaia logs: %q", logs.out)
	}

	// Detached: the argument lists while it runs, then a daemon restart
	// mid-session.
	id := strings.TrimSpace(must(cli("", "run", "--node", nodeName, "--profile", "claude-max", "--detach", "--",
		claude, "-p", "x", "print:started", "sleep:60s")).out)
	sid, err := core.ParseSessionID(id)
	if err != nil {
		t.Fatalf("run --detach printed %q", id)
	}
	running := filepath.Join(state, sessionsDirName, sid.String(), "client")
	waitFor(t, 10*time.Second, "the detached session's private directory", func() bool {
		fi, err := os.Stat(running)
		return err == nil && fi.Mode().Perm() == 0o700
	})
	ps, err := exec.Command("ps", "-A", "-ww", "-o", "command").Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ps), lentToken) {
		t.Error("a process argument list holds the token")
	}
	d.stop(t)
	d = startDaemonEnv(t, e.xdg, daemonEnv, args...)
	d.waitReady(t)
	waitLocalOnline(t, d)
	waitFor(t, 30*time.Second, "the session running under the new daemon", func() bool {
		for _, s := range cliSessions(t, e.xdg) {
			if s.ID == sid {
				return s.State == core.SessionRunning
			}
		}
		return false
	})
	if fi, err := os.Stat(running); err != nil || !fi.IsDir() {
		t.Errorf("private directory after the restart: %v", err)
	}
	must(cli("", "stop", id))
	if _, err := os.Stat(running); !os.IsNotExist(err) {
		t.Errorf("private client directory after the stop: %v", err)
	}

	// Another argv[0] with the same profile never sees the token.
	r = cli("", "run", "--node", nodeName, "--profile", "claude-max", "--wait", "--", agent, "environ")
	if r.code != int(core.ExitProfileRejected) || strings.Contains(r.out, "CLAUDE_CODE_OAUTH_TOKEN") {
		t.Errorf("another argv[0]: exit %d %q %q", r.code, r.out, r.errOut)
	}

	// The sweep.
	for _, path := range []string{core.SessionsPath, core.CredentialsPath, core.ProfilesPath, core.NodesPath} {
		if _, body := d.get(t, path); strings.Contains(string(body), lentToken) {
			t.Errorf("GET %s holds the token", path)
		}
	}
	if hits := filesHolding(t, []string{lentToken}, state); len(hits) > 0 {
		t.Errorf("files under the state directory hold the token: %v", hits)
	}
	if strings.Contains(d.stderr.String(), lentToken) || strings.Contains(cliOut.String(), lentToken) {
		t.Error("a log line or CLI output holds the token")
	}
}
