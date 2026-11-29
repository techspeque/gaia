package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// The secrets TestSecretSweep plants, one of each kind, each distinct. The
// sessions' tokens are added once the sessions have run.
const (
	sweepSubToken   = "sk-ant-oat01-PLANTED-sweep-sub-3a7e5d"
	sweepOCToken    = "rt-PLANTED-sweep-oc-91d0b2"
	sweepOCLogin    = `[{"id":"cred-sweep","value":{"type":"oauth","refresh":"` + sweepOCToken + `"}}]`
	sweepAnthKey    = "sk-ant-api03-PLANTED-sweep-key-c55b10"
	sweepOpenAIKey  = "sk-proj-PLANTED-sweep-openai-77e2"
	sweepPassphrase = "PLANTED sweep passphrase 0e4f6a"
)

// sweepText is one text the sweep searches, and what it is.
type sweepText struct{ what, text string }

// sweepFor returns "NAME in WHAT" for every secret (by name) found in a
// text, or in a file under dirs other than those in skip. Sockets and
// files that vanish while it walks are passed over.
func sweepFor(t *testing.T, secrets map[string]string, texts []sweepText, dirs, skip []string) []string {
	t.Helper()
	names := make([]string, 0, len(secrets))
	for n := range secrets {
		names = append(names, n)
	}
	sort.Strings(names)
	var hits []string
	search := func(what string, b []byte) {
		for _, n := range names {
			if bytes.Contains(b, []byte(secrets[n])) {
				hits = append(hits, n+" in "+what)
			}
		}
	}
	for _, x := range texts {
		search(x.what, []byte(x.text))
	}
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil || d.IsDir() || d.Type()&fs.ModeSocket != 0 || slices.Contains(skip, p) {
				return err
			}
			b, err := os.ReadFile(p)
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			search("file "+p, b)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return hits
}

// TestSecretSweepReportsALeak: the sweep is able to fail. A planted secret
// written to a log file and printed in a text is reported for each; the
// same in a skipped file, and a secret written nowhere, are not.
func TestSecretSweepReportsALeak(t *testing.T) {
	secrets := map[string]string{"api key": sweepAnthKey, "token": sweepSubToken}
	dir := t.TempDir()
	logFile := filepath.Join(dir, "logs", "host.log")
	write(t, logFile, `{"level":"INFO","msg":"lent","key":"`+sweepAnthKey+`"}`+"\n")
	keyFile := filepath.Join(dir, "store.key")
	write(t, keyFile, sweepSubToken)
	hits := sweepFor(t, secrets, []sweepText{{"gaia ls -o json", `{"argv":["claude","` + sweepAnthKey + `"]}`}},
		[]string{dir}, []string{keyFile})
	want := []string{"api key in gaia ls -o json", "api key in file " + logFile}
	if !slices.Equal(hits, want) {
		t.Errorf("hits %q, want %q", hits, want)
	}
}

// psSampler records every distinct command line `ps` shows, sampled until
// stopped.
type psSampler struct {
	mu    sync.Mutex
	lines map[string]bool
	stop  chan struct{}
	done  chan struct{}
}

func samplePS(t *testing.T) *psSampler {
	t.Helper()
	s := &psSampler{lines: map[string]bool{}, stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		for {
			if out, err := exec.Command("ps", "-A", "-ww", "-o", "command").Output(); err == nil {
				s.mu.Lock()
				for _, l := range strings.Split(string(out), "\n") {
					s.lines[l] = true
				}
				s.mu.Unlock()
			}
			select {
			case <-s.stop:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	t.Cleanup(s.end)
	return s
}

func (s *psSampler) end() {
	select {
	case <-s.stop:
	default:
		close(s.stop)
	}
	<-s.done
}

// text is every sampled command line, one per line.
func (s *psSampler) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := make([]string, 0, len(s.lines))
	for k := range s.lines {
		l = append(l, k)
	}
	sort.Strings(l)
	return strings.Join(l, "\n")
}

// fakeAs is the fake agent copied under name.
func fakeAs(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(fakeAgent(t))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, b, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestSecretSweep plants a distinct secret of each kind: a subscription
// token, an exported login, API keys (the Anthropic one added from
// node-b), the sessions' tokens and the store passphrase. It runs a
// session of every kind across a tailnet host's node and node-b: Claude
// Code and opencode, each on a subscription and an API-key profile, each
// printing its whole environment. Then it searches for every secret in:
// both daemons' logs, every session's `gaia logs`, every list API answer
// and every listing, text and `-o json`, on both machines, every command
// line `ps` showed along the way and the daemons' own, the units `gaia
// service install` writes, node-b's state directory, and every host file
// (state, socket and key-file directories, HOME), the key file excepted.
// It finds none, and `gaia logs` shows [REDACTED] where an agent printed
// its token.
func TestSecretSweep(t *testing.T) {
	skipIfNoDaemon(t)
	isolateGit(t)
	ps := samplePS(t)
	up := newUsageUpstream(t)
	tp := startTailnetPair(t, []string{up.env()})
	claude, opencode := fakeAs(t, "claude"), fakeAs(t, "opencode")
	tokens := t.TempDir() // outside every directory the sweep searches

	base := t.TempDir()
	remote, caller := filepath.Join(base, "remote.git"), filepath.Join(base, "caller")
	gitIn(t, base, "init", "-q", "--bare", remote)
	gitIn(t, base, "clone", "-q", remote, caller)
	write(t, filepath.Join(caller, "README"), "hello\n")
	gitIn(t, caller, "add", "README")
	gitIn(t, caller, "commit", "-qm", "first")
	gitIn(t, caller, "push", "-q", "-u", "origin", "main")

	var texts []sweepText
	var argvs []string
	record := func(r cliResult) cliResult {
		texts = append(texts, sweepText{"output of " + strings.Join(r.argv[1:], " "), r.out + r.errOut})
		argvs = append(argvs, strings.Join(r.argv, " "))
		return r
	}
	must := func(r cliResult) cliResult {
		t.Helper()
		if r.code != 0 {
			t.Fatalf("%q: exit %d %s %s\nhost:\n%s\nnode-b:\n%s", r.argv, r.code, r.out, r.errOut, tp.h.stderr, tp.b.stderr)
		}
		return r
	}
	on := func(xdg, stdin string, args ...string) cliResult {
		t.Helper()
		if stdin != "" {
			return record(runChildCLI(t, xdg, stdin, args...))
		}
		return record(runChildIn(t, caller, xdg, args...))
	}

	// The credentials: the Anthropic key from node-b's machine.
	must(on(tp.xdgH, sweepSubToken, "creds", "add", "claude-sub", "--kind", "subscription", "--provider", "anthropic"))
	must(on(tp.xdgH, sweepOCLogin, "creds", "add", "chatgpt", "--kind", "subscription", "--provider", "openai"))
	must(on(tp.xdgB, sweepAnthKey, "creds", "add", "anthropic-key", "--kind", "api_key", "--provider", "anthropic"))
	must(on(tp.xdgH, sweepOpenAIKey, "creds", "add", "openai-key", "--kind", "api_key", "--provider", "openai"))
	for _, p := range [][]string{
		{"claude-sub", "claude-code", "claude-sub"}, {"oc-sub", "opencode", "chatgpt"},
		{"claude-api", "claude-code", "anthropic-key"}, {"oc-api", "opencode", "openai-key"},
	} {
		must(on(tp.xdgH, "", "profiles", "add", p[0], "--surface", p[1], "--cred", p[2]))
	}
	must(on(tp.xdgH, sweepPassphrase+"\n", "unlock", "--set-passphrase"))
	if _, err := os.Stat(tp.keyFile); !os.IsNotExist(err) {
		t.Errorf("the key file after the move to a passphrase: %v", err)
	}

	// A session of every kind, on both machines.
	type run struct {
		node, profile string
		argv          []string
		want          []string // in its output and its gaia logs
	}
	runs := []run{
		{tp.hostName, "claude-sub", []string{claude, "-p", "x", "environ", "sleep:300ms"},
			[]string{"login=env\n", "CLAUDE_CODE_OAUTH_TOKEN=" + core.Redacted + "\n"}},
		{"node-b", "oc-sub", []string{opencode, "run", "x", "environ", "sleep:300ms"},
			[]string{"login-sha=" + sha12(sweepOCLogin) + "\n"}},
		{"node-b", "claude-api", []string{claude, "-p", "x", "environ", "save:ANTHROPIC_AUTH_TOKEN:" + filepath.Join(tokens, "claude"), "sleep:300ms"},
			[]string{"call=200 ", "ANTHROPIC_AUTH_TOKEN=" + core.Redacted + "\n"}},
		{tp.hostName, "oc-api", []string{opencode, "run", "x", "environ", "save:OPENAI_API_KEY:" + filepath.Join(tokens, "opencode"), "sleep:300ms"},
			[]string{"call=200 ", "OPENAI_API_KEY=" + core.Redacted + "\n"}},
	}
	for _, r := range runs {
		res := must(on(tp.xdgH, "", append([]string{"run", "--node", r.node, "--profile", r.profile, "--wait", "--"}, r.argv...)...))
		for _, w := range r.want {
			if !strings.Contains(res.out, w) {
				t.Errorf("%s on %s: output lacks %q:\n%s", r.profile, r.node, w, res.out)
			}
		}
	}
	secrets := map[string]string{
		"subscription token": sweepSubToken, "exported login": sweepOCLogin, "login's refresh token": sweepOCToken,
		"anthropic key": sweepAnthKey, "openai key": sweepOpenAIKey, "store passphrase": sweepPassphrase,
	}
	for _, c := range []string{"claude", "opencode"} {
		b, err := os.ReadFile(filepath.Join(tokens, c))
		if err != nil || len(b) < 32 {
			t.Fatalf("the %s session's token: %q %v", c, b, err)
		}
		secrets[c+" session token"] = string(b)
	}

	// Every session's scrollback, through gaia logs.
	sessions := cliSessions(t, tp.xdgH)
	if len(sessions) != len(runs) {
		t.Fatalf("gaia ls: %+v", sessions)
	}
	for _, s := range sessions {
		logs := must(on(tp.xdgH, "", "logs", s.ID.String()))
		for _, r := range runs {
			if r.profile != s.Profile {
				continue
			}
			for _, w := range r.want {
				if strings.Contains(w, core.Redacted) && !strings.Contains(logs.out, w) {
					t.Errorf("gaia logs of %s lacks %q:\n%s", s.Profile, w, logs.out)
				}
			}
		}
	}
	// The anthropic key's event names node-b.
	ev := must(on(tp.xdgH, "", "creds", "list", "--events", "-o", "json")).out
	if !strings.Contains(ev, `"machine": "node-b"`) {
		t.Errorf("events, want the add from node-b:\n%s", ev)
	}

	// Every listing, text and JSON, on both machines; every list answer
	// of the API on both sockets, and each session's.
	for _, xdg := range []string{tp.xdgH, tp.xdgB} {
		for _, args := range [][]string{
			{"ls"}, {"nodes"}, {"creds", "list"}, {"creds", "list", "--events"}, {"profiles", "list"}, {"usage"},
		} {
			must(on(xdg, "", args...))
			must(on(xdg, "", append(args, "-o", "json")...))
		}
	}
	paths := []string{core.SessionsPath, core.CredentialsPath, core.CredentialEventsPath, core.ProfilesPath,
		core.NodesPath, core.StorePath, core.UsagePath}
	for _, s := range sessions {
		paths = append(paths, core.SessionsPath+"/"+s.ID.String())
	}
	for name, d := range map[string]*daemon{"host": tp.h, "node-b": tp.b} {
		for _, p := range paths {
			code, body := d.get(t, p)
			texts = append(texts, sweepText{"GET " + p + " on " + name, string(body)})
			if name == "host" && code != 200 {
				t.Errorf("GET %s on the host: %d %s", p, code, body)
			}
		}
	}

	// The units `gaia service install` writes, with every secret in the
	// environment of the command.
	for _, kv := range [][2]string{
		{"GAIA_PASSPHRASE", sweepPassphrase}, {"CLAUDE_CODE_OAUTH_TOKEN", sweepSubToken},
		{"ANTHROPIC_API_KEY", sweepAnthKey}, {"OPENAI_API_KEY", sweepOpenAIKey},
		{"ANTHROPIC_AUTH_TOKEN", secrets["claude session token"]}, {"GAIA_SECRET", sweepOCLogin},
	} {
		t.Setenv(kv[0], kv[1])
	}
	t.Setenv("XDG_RUNTIME_DIR", tp.xdgH)
	var unitHomes []string
	for _, goos := range []string{"linux", "darwin"} {
		for _, args := range [][]string{
			{"install", "host", "--tailnet", "--node", "--allow", "node:node-b", "--state", tp.stateH, "--key-file", tp.keyFile},
			{"install", "node", "--host", tp.hostName, "--state", tp.stateB},
		} {
			fsvc := useFakeService(t, goos)
			var out, errOut bytes.Buffer
			if code := runService(args, &out, &errOut, goos); code != 0 {
				t.Fatalf("service %q on %s: %d %s", args, goos, code, errOut.String())
			}
			unitHomes = append(unitHomes, fsvc.home)
			texts = append(texts, sweepText{"service " + goos + " " + args[1] + " output and commands",
				out.String() + errOut.String() + strings.Join(fsvc.cmds, "\n")})
		}
	}

	// The daemons stop; their logs and every command line seen.
	tp.b.stop(t)
	tp.h.stop(t)
	ps.end()
	texts = append(texts,
		sweepText{"host log", tp.h.stderr.String()}, sweepText{"node-b log", tp.b.stderr.String()},
		sweepText{"process arguments", ps.text() + "\n" + strings.Join(argvs, "\n") + "\n" +
			strings.Join(tp.h.cmd.Args, " ") + "\n" + strings.Join(tp.b.cmd.Args, " ")})
	if !strings.Contains(ps.text(), "environ") {
		t.Error("the process sampler never saw a session's command line")
	}

	dirs := slices.Concat([]string{tp.stateB, tp.stateH, tp.xdgH, tp.xdgB, filepath.Dir(tp.keyFile), tp.homeH, tp.homeB}, unitHomes)
	if hits := sweepFor(t, secrets, texts, dirs, []string{tp.keyFile}); len(hits) > 0 {
		t.Errorf("planted secrets found:\n%s", strings.Join(hits, "\n"))
	}
}
