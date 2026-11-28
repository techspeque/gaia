package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// runChildIn is runChildCLI with the child's working directory set.
func runChildIn(t *testing.T, dir, xdg string, args ...string) cliResult {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), runMainEnv+"=1", "XDG_RUNTIME_DIR="+xdg)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	return cliResult{code: exitCode(t, cmd.Run()), out: out.String(), errOut: errOut.String(), argv: cmd.Args}
}

// TestProfilesEndToEnd: against `gaia host --node` with a one-second
// credential wait, profiles are added and listed; `gaia run --profile
// --wait` with no argv runs the profile's default argv and the session
// names its credential; an unknown profile and a mismatched argv[0] exit
// 92; a second session on a busy refreshing login is told it waits, then
// exits 92 naming the pool, with no session row.
func TestProfilesEndToEnd(t *testing.T) {
	skipIfNoDaemon(t)
	isolateGit(t)
	agent := fakeAgent(t)
	bin := t.TempDir()
	for _, name := range []string{"claude", "opencode"} {
		if err := os.Symlink(agent, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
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

	e := newE2EDirs(t)
	d := startDaemon(t, e.xdg, "--node", "--state", shortState(t), "--key-file", e.keyFile, "--credential-wait", "1s")
	d.waitReady(t)
	waitLocalOnline(t, d)
	nodeName := d.nodes(t)[0].Name
	cli := func(args ...string) cliResult { t.Helper(); return runChildIn(t, caller, e.xdg, args...) }
	must := func(r cliResult) cliResult {
		t.Helper()
		if r.code != 0 {
			t.Fatalf("%q: exit %d %s %s\n%s", r.argv, r.code, r.out, r.errOut, d.stderr)
		}
		return r
	}

	must(runChildCLI(t, e.xdg, plantedE2E+"-claude", "creds", "add", "claude-a", "--kind", "subscription", "--provider", "anthropic"))
	must(runChildCLI(t, e.xdg, plantedE2E+"-chatgpt", "creds", "add", "chatgpt", "--kind", "subscription", "--provider", "openai"))
	must(cli("profiles", "add", "claude-max", "--surface", "claude-code", "--cred", "claude-a",
		"--env", "DISABLE_AUTOUPDATER=1", "--", filepath.Join(bin, "claude"), "print:hello-from-profile"))
	must(cli("profiles", "add", "oc", "--surface", "opencode", "--cred", "chatgpt", "--", filepath.Join(bin, "opencode"), "sleep:60s"))
	if r := cli("profiles", "add", "bad", "--surface", "claude-code", "--cred", "claude-a", "--env", "ANTHROPIC_API_KEY=x"); r.code != int(core.ExitUsage) {
		t.Errorf("credential variable in env: exit %d %s", r.code, r.errOut)
	}
	if r := must(cli("profiles", "list", "-o", "json")); !strings.Contains(r.out, `"claude-max"`) || !strings.Contains(r.out, `"DISABLE_AUTOUPDATER": "1"`) {
		t.Errorf("profiles list: %s", r.out)
	}

	// The default argv, under --wait.
	r := cli("run", "--node", nodeName, "--profile", "claude-max", "--wait")
	if r.code != 0 || !strings.Contains(r.out, "hello-from-profile") {
		t.Fatalf("run --profile --wait: exit %d %q %q\n%s", r.code, r.out, r.errOut, d.stderr)
	}
	l := cliSessions(t, e.xdg)
	if len(l) != 1 || l[0].Profile != "claude-max" || l[0].Credential != "claude-a" || l[0].Argv[1] != "print:hello-from-profile" {
		t.Fatalf("sessions %+v", l)
	}

	for name, args := range map[string][]string{
		"unknown profile": {"run", "--node", nodeName, "--profile", "nope", "--wait", "--", filepath.Join(bin, "claude")},
		"mismatched argv": {"run", "--node", nodeName, "--profile", "claude-max", "--wait", "--", agent, "print:x"},
	} {
		r := cli(args...)
		if r.code != int(core.ExitProfileRejected) || !strings.HasPrefix(r.errOut, "gaia: ") {
			t.Errorf("%s: exit %d %q", name, r.code, r.errOut)
		}
	}
	if got := len(cliSessions(t, e.xdg)); got != 1 {
		t.Errorf("refused starts left rows: %d sessions", got)
	}

	// A refreshing login is held by one session at a time.
	first := strings.TrimSpace(must(cli("run", "--node", nodeName, "--profile", "oc", "--detach")).out)
	t0 := time.Now()
	r = cli("run", "--node", nodeName, "--profile", "oc", "--wait")
	if r.code != int(core.ExitProfileRejected) ||
		!strings.Contains(r.errOut, "gaia: no credential of profile oc's pool (chatgpt) is free; waiting up to 1s for one") ||
		!strings.Contains(r.errOut, "came free within 1s") {
		t.Errorf("busy login: exit %d %q", r.code, r.errOut)
	}
	if time.Since(t0) < time.Second {
		t.Errorf("did not wait: %s", time.Since(t0))
	}
	if got := len(cliSessions(t, e.xdg)); got != 2 {
		t.Errorf("the timed-out start left a row: %d sessions", got)
	}
	must(cli("stop", first))
	second := strings.TrimSpace(must(cli("run", "--node", nodeName, "--profile", "oc", "--detach")).out)
	must(cli("stop", second))

	if strings.Contains(d.stderr.String(), plantedE2E) {
		t.Errorf("the host log holds a secret")
	}
}
