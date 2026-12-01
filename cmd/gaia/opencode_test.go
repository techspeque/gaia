package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// The opencode login the test lends, and the token inside it: no file, log
// line, scrollback, API answer or argument list may hold either. The fake
// client rewrites it to lentOCLogin+"-r" as it runs, as a client
// refreshing its login would.
const (
	lentOCToken = "rt-PLANTED-oc-e2e-7f3a9c41"
	lentOCLogin = `[{"id":"cred-e2e","value":{"type":"oauth","refresh":"` + lentOCToken + `"}}]`
	// localOCLogin is the login already on the node, in the user's store.
	localOCLogin = "PLANTED-local-opencode-login-e2e-0b5d"
)

func sha12(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:12]
}

// loginDirOf is the private login directory a fake opencode's output
// names, from its "login=dir:PATH" line ("" without one).
func loginDirOf(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(line, "login=dir:"); ok {
			return strings.TrimSuffix(strings.TrimSpace(p), filepath.Join("/data", "opencode", "auth.json"))
		}
	}
	return ""
}

// TestOpencodeLoginEndToEnd: against `gaia host --node` whose HOME holds
// an opencode login and whose environment points XDG_DATA_HOME at it,
// `gaia run --profile` runs the fake agent copied as `opencode` against a
// private directory into which the lent login was imported, never the
// node's own; the directory is gone when `--wait` returns, and the login
// the client rewrote is what the next session is lent. While a session
// runs its directory is 0700 and its files 0600, its login is held (a
// second start is told no credential is free), and no argument list holds
// the login; `gaia stop` returns once the login is back, the directory
// gone. The login is in no file under the state directory, no log line, no
// scrollback, no API answer and no CLI output.
func TestOpencodeLoginEndToEnd(t *testing.T) {
	skipIfNoDaemon(t)
	agent := fakeAgent(t)
	bin := t.TempDir()
	opencode := filepath.Join(bin, "opencode")
	b, err := os.ReadFile(agent)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(opencode, b, 0o755); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	local := filepath.Join(home, ".local", "share", "opencode", "auth.json")
	if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(local, []byte(localOCLogin), 0o600); err != nil {
		t.Fatal(err)
	}
	daemonEnv := []string{"HOME=" + home, "XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"), "OPENAI_API_KEY=daemon-openai-key"}

	// Before the daemon starts: it copies the environment, and its node's
	// checkout needs the test's git identity.
	isolateGit(t)
	e := newE2EDirs(t)
	state := shortState(t)
	d := startDaemonEnv(t, e.xdg, daemonEnv, "--node", "--state", state, "--key-file", e.keyFile, "--credential-wait", "1s")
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
	must(cli(lentOCLogin, "creds", "add", "chatgpt", "--kind", "subscription", "--provider", "openai"))
	must(cli("", "profiles", "add", "oc", "--surface", "opencode", "--cred", "chatgpt", "--env", "GAIA_FAKE_REWRITE=1"))

	// To the end: the lent login, never the node's own.
	runOnce := func(wantLogin string) string {
		t.Helper()
		r := cli("", "run", "--node", nodeName, "--profile", "oc", "--wait", "--",
			opencode, "run", "say ok", "env:XDG_DATA_HOME", "env:OPENAI_API_KEY")
		if r.code != 0 {
			t.Fatalf("run: exit %d %q %q\n%s", r.code, r.out, r.errOut, d.stderr)
		}
		dir := loginDirOf(r.out)
		if dir == "" || !strings.Contains(r.out, "login-sha="+sha12(wantLogin)+"\n") ||
			!strings.Contains(r.out, "XDG_DATA_HOME="+filepath.Join(dir, "data")+"\n") ||
			!strings.Contains(r.out, "OPENAI_API_KEY unset\n") {
			t.Fatalf("output, want the login with sha %s:\n%s", sha12(wantLogin), r.out)
		}
		if strings.Contains(r.out, sha12(localOCLogin)) || strings.Contains(r.out, local) {
			t.Errorf("the session used the node's own login:\n%s", r.out)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("the private directory after --wait returned: %v", err)
		}
		return dir
	}
	runOnce(lentOCLogin)
	// The login the first session's client rewrote is the second's.
	runOnce(lentOCLogin + "-r")
	ev := must(cli("", "creds", "list", "--events", "-o", "json")).out
	if n := strings.Count(ev, `"rotate"`); n != 2 || !strings.Contains(ev, `"machine": "`+nodeName+`"`) {
		t.Errorf("events, want two rotations by %s:\n%s", nodeName, ev)
	}
	if b, _ := os.ReadFile(local); string(b) != localOCLogin {
		t.Error("the node's own login changed")
	}

	// Detached: the directory while it runs, the loan held, the argument
	// lists; then a stop.
	id := strings.TrimSpace(must(cli("", "run", "--node", nodeName, "--profile", "oc", "--detach", "--",
		opencode, "run", "x", "print:started", "sleep:60s")).out)
	var dir string
	waitFor(t, 10*time.Second, "the detached session's output", func() bool {
		dir = loginDirOf(cli("", "logs", id).out)
		return dir != ""
	})
	n := 0
	err = filepath.WalkDir(dir, func(p string, de os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := de.Info()
		if err != nil {
			return err
		}
		want := os.FileMode(0o600)
		if de.IsDir() {
			want = 0o700
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s mode %o, want %o", p, fi.Mode().Perm(), want)
		}
		n++
		return nil
	})
	if err != nil || n < 3 {
		t.Fatalf("the running session's directory: %d entries, %v", n, err)
	}
	if r := cli("", "run", "--node", nodeName, "--profile", "oc", "--wait", "--", opencode, "run", "y"); r.code != int(core.ExitProfileRejected) ||
		!strings.Contains(r.errOut, "no credential of profile oc's pool (chatgpt)") {
		t.Errorf("a second session while the login is out: exit %d %q", r.code, r.errOut)
	}
	ps, err := exec.Command("ps", "-A", "-ww", "-o", "command").Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ps), lentOCToken) {
		t.Error("a process argument list holds the login")
	}
	must(cli("", "stop", id))
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the private directory after the stop: %v", err)
	}
	// The stopped session rewrote it too, and returned it on the stop.
	runOnce(lentOCLogin + "-r-r-r")

	// The sweep.
	secrets := []string{lentOCToken, lentOCLogin}
	for _, path := range []string{core.SessionsPath, core.CredentialsPath, core.CredentialEventsPath, core.ProfilesPath, core.NodesPath} {
		_, body := d.get(t, path)
		for _, s := range secrets {
			if strings.Contains(string(body), s) {
				t.Errorf("GET %s holds the login", path)
			}
		}
	}
	if hits := filesHolding(t, secrets, state); len(hits) > 0 {
		t.Errorf("files under the state directory hold the login: %v", hits)
	}
	for _, s := range secrets {
		if strings.Contains(d.stderr.String(), s) || strings.Contains(cliOut.String(), s) {
			t.Error("a log line, scrollback or CLI output holds the login")
		}
	}
}
