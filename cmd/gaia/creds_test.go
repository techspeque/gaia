package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"syscall"
	"testing"

	"github.com/techspeque/gaia/cmd/gaia/cli"
	"github.com/techspeque/gaia/internal/core"
	"github.com/techspeque/gaia/internal/creds"
	"github.com/techspeque/gaia/internal/host"
	"github.com/techspeque/gaia/internal/logging"
	gnet "github.com/techspeque/gaia/internal/net"
	"github.com/techspeque/gaia/internal/node"
	"github.com/techspeque/gaia/internal/sock"
	"github.com/techspeque/gaia/internal/store"
)

// plantedE2E is a credential value that may appear nowhere but the sealed
// store.
const plantedE2E = "sk-ant-PLANTED-e2e-77b1c0d9"

const credentialsFixture = "../../testdata/contract/gaia/api-v1/credentials.json"

// cliResult is one child `gaia` CLI run.
type cliResult struct {
	code        int
	out, errOut string
	argv        []string
}

// runChildCLI runs the gaia CLI as a child process against the daemon in
// xdg, with stdin on its standard input, so the secret travels as it does
// for `printf SECRET | gaia creds add`.
func runChildCLI(t *testing.T, xdg, stdin string, args ...string) cliResult {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), runMainEnv+"=1", "XDG_RUNTIME_DIR="+xdg)
	cmd.Stdin = strings.NewReader(stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return cliResult{code: code, out: out.String(), errOut: errOut.String(), argv: cmd.Args}
}

// filesHolding returns every file under dirs whose bytes hold any of vals.
func filesHolding(t *testing.T, vals []string, dirs ...string) []string {
	t.Helper()
	var hits []string
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || d.Type()&fs.ModeSocket != 0 {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for _, v := range vals {
				if bytes.Contains(b, []byte(v)) {
					hits = append(hits, p)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return hits
}

func (d *daemon) stop(t *testing.T) {
	t.Helper()
	if err := d.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if code := d.wait(t); code != 0 {
		t.Fatalf("host exited %d\n%s", code, d.stderr)
	}
}

func (d *daemon) storeStatus(t *testing.T) core.StoreStatus {
	t.Helper()
	code, body := d.get(t, core.StorePath)
	var st core.StoreStatus
	if code != http.StatusOK || json.Unmarshal(body, &st) != nil {
		t.Fatalf("store status: %d %s", code, body)
	}
	return st
}

// credEnv is a host's directories: the socket's, the state's and the key
// file's.
type e2eDirs struct{ xdg, state, keyFile string }

func newE2EDirs(t *testing.T) e2eDirs {
	t.Helper()
	base := shortTempDir(t)
	return e2eDirs{xdg: base, state: filepath.Join(t.TempDir(), "state"), keyFile: filepath.Join(t.TempDir(), "config", "gaia", "store.key")}
}

func (e e2eDirs) start(t *testing.T) *daemon {
	t.Helper()
	d := startDaemon(t, e.xdg, "--node", "--state", e.state, "--key-file", e.keyFile)
	d.waitReady(t)
	return d
}

// TestCredsAddFromStdinEndToEnd: `printf SECRET | gaia creds add` against
// `gaia host --node` stores the credential; the value is in no log line,
// no CLI output or API answer, no argument list and no file but the sealed
// store; `gaia creds list -o json` has the fixture's shape. After a
// restart the store opens from the key file with no input.
func TestCredsAddFromStdinEndToEnd(t *testing.T) {
	skipIfNoDaemon(t)
	e := newE2EDirs(t)
	d := e.start(t)
	if _, err := os.Stat(e.keyFile); err == nil {
		t.Fatal("a fresh host made its key file before any credential")
	}

	add := runChildCLI(t, e.xdg, plantedE2E+"\n", "creds", "add", "anthropic-key", "--kind", "api_key", "--provider", "anthropic")
	if add.code != 0 {
		t.Fatalf("creds add: %d %s\n%s", add.code, add.errOut, d.stderr)
	}
	if fi, err := os.Stat(e.keyFile); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file after the first add: %v %v", fi, err)
	}
	add2 := runChildCLI(t, e.xdg, plantedE2E+"-2", "creds", "add", "claude-a", "--kind", "subscription",
		"--provider", "anthropic", "--expires", "2027-11-22")
	if add2.code != 0 {
		t.Fatalf("creds add claude-a: %d %s", add2.code, add2.errOut)
	}

	runs := []cliResult{add, add2}
	for _, args := range [][]string{
		{"creds", "list"}, {"creds", "list", "-o", "json"}, {"creds", "list", "--events"},
		{"creds", "list", "--events", "-o", "json"}, {"nodes"}, {"ls"}, {"unlock"},
	} {
		r := runChildCLI(t, e.xdg, "", args...)
		if r.code != 0 {
			t.Errorf("%q: %d %s", args, r.code, r.errOut)
		}
		runs = append(runs, r)
	}
	vals := []string{plantedE2E}
	for _, r := range runs {
		if strings.Contains(r.out+r.errOut, plantedE2E) || slices.ContainsFunc(r.argv, func(a string) bool { return strings.Contains(a, plantedE2E) }) {
			t.Errorf("%q shows the secret: %s %s", r.argv, r.out, r.errOut)
		}
	}
	for _, p := range []string{core.CredentialsPath, core.CredentialEventsPath, core.StorePath, core.NodesPath, core.SessionsPath} {
		if _, body := d.get(t, p); bytes.Contains(body, []byte(plantedE2E)) {
			t.Errorf("GET %s holds the secret", p)
		}
	}
	if slices.ContainsFunc(d.cmd.Args, func(a string) bool { return strings.Contains(a, plantedE2E) }) {
		t.Error("the host's argv holds the secret")
	}

	// The JSON listing has exactly the fixture's keys and no backend.
	var got, want map[string][]map[string]any
	if err := json.Unmarshal([]byte(runs[3].out), &got); err != nil {
		t.Fatal(err)
	}
	fb, _ := os.ReadFile(credentialsFixture)
	if err := json.Unmarshal(fb, &want); err != nil {
		t.Fatal(err)
	}
	keys := func(m map[string]any) []string {
		var k []string
		for x := range m {
			k = append(k, x)
		}
		sort.Strings(k)
		return k
	}
	if len(got["credentials"]) != 2 || !reflect.DeepEqual(keys(got["credentials"][0]), keys(want["credentials"][0])) {
		t.Errorf("creds list -o json %s: keys differ from %s", runs[3].out, credentialsFixture)
	}
	if strings.Contains(runs[3].out, "backend") || strings.Contains(runs[3].out, "builtin") {
		t.Errorf("creds list -o json names the backend: %s", runs[3].out)
	}
	if !strings.Contains(runs[5].out, `"machine": "gaia-`) {
		t.Errorf("events: %s", runs[5].out)
	}

	d.stop(t)
	if hits := filesHolding(t, vals, e.state, filepath.Dir(e.keyFile), e.xdg); len(hits) > 0 {
		t.Errorf("files hold the secret: %v", hits)
	}
	if strings.Contains(d.stderr.String(), plantedE2E) {
		t.Errorf("host log holds the secret:\n%s", d.stderr)
	}

	// A restart opens the store from the key file, with no input.
	d2 := e.start(t)
	if st := d2.storeStatus(t); st.Locked || st.Source != core.StoreSourceKeyFile {
		t.Errorf("after restart: %+v\n%s", st, d2.stderr)
	}
	rot := runChildCLI(t, e.xdg, plantedE2E+"-ROTATED", "creds", "rotate", "anthropic-key")
	if rot.code != 0 {
		t.Errorf("rotate after restart: %d %s", rot.code, rot.errOut)
	}
}

// TestCredsPassphraseEndToEnd: a passphrase set with gaia unlock
// --set-passphrase removes the key file; after a restart the store is
// locked, credential writes fail with the locked error, gaia nodes and
// gaia ls keep working, a wrong passphrase is refused, and gaia unlock
// opens it.
func TestCredsPassphraseEndToEnd(t *testing.T) {
	skipIfNoDaemon(t)
	const pass = "PLANTED passphrase 3f9a"
	e := newE2EDirs(t)
	d := e.start(t)
	if r := runChildCLI(t, e.xdg, plantedE2E, "creds", "add", "k", "--kind", "api_key", "--provider", "anthropic"); r.code != 0 {
		t.Fatalf("add: %d %s", r.code, r.errOut)
	}
	r := runChildCLI(t, e.xdg, pass+"\n", "unlock", "--set-passphrase")
	if r.code != 0 || !strings.Contains(r.out, "key file") {
		t.Fatalf("set passphrase: %d %s %s", r.code, r.out, r.errOut)
	}
	if _, err := os.Stat(e.keyFile); err == nil {
		t.Fatal("the key file is left after the move to a passphrase")
	}
	d.stop(t)

	d2 := e.start(t)
	if st := d2.storeStatus(t); !st.Locked || st.Source != core.StoreSourcePassphrase {
		t.Fatalf("restarted: %+v", st)
	}
	r = runChildCLI(t, e.xdg, plantedE2E+"-R", "creds", "rotate", "k")
	if r.code != 1 || !strings.Contains(r.errOut, "locked") {
		t.Errorf("rotate while locked: %d %s", r.code, r.errOut)
	}
	for _, args := range [][]string{{"nodes"}, {"ls"}, {"creds", "list"}} {
		if r := runChildCLI(t, e.xdg, "", args...); r.code != 0 {
			t.Errorf("%q while locked: %d %s", args, r.code, r.errOut)
		}
	}
	if r := runChildCLI(t, e.xdg, "wrong", "unlock"); r.code != 1 || !strings.Contains(r.errOut, "does not open") {
		t.Errorf("wrong passphrase: %d %s", r.code, r.errOut)
	}
	if r := runChildCLI(t, e.xdg, pass, "unlock"); r.code != 0 {
		t.Fatalf("unlock: %d %s", r.code, r.errOut)
	}
	if r := runChildCLI(t, e.xdg, plantedE2E+"-R", "creds", "rotate", "k"); r.code != 0 {
		t.Errorf("rotate after unlock: %d %s", r.code, r.errOut)
	}
	r = runChildCLI(t, e.xdg, "", "creds", "list", "--events", "-o", "json")
	var ev core.ListCredentialEventsResponse
	if err := json.Unmarshal([]byte(r.out), &ev); err != nil || len(ev.Events) != 2 || ev.Events[1].Action != core.CredentialRotated {
		t.Errorf("events: %s", r.out)
	}
	d2.stop(t)
	for _, log := range []string{d.stderr.String(), d2.stderr.String()} {
		if strings.Contains(log, plantedE2E) || strings.Contains(log, pass) {
			t.Errorf("host log holds a secret:\n%s", log)
		}
	}
	if hits := filesHolding(t, []string{plantedE2E, pass}, e.state, e.xdg); len(hits) > 0 {
		t.Errorf("files hold a secret: %v", hits)
	}
}

// anyPeer is a WhoIs that names every caller the same node.
type anyPeer gnet.Peer

func (p anyPeer) WhoIs(context.Context, string) (gnet.Peer, error) { return gnet.Peer(p), nil }

// TestCredsFromNodeEndToEnd: `gaia creds add` on a node's machine goes
// through the node's local socket and forwarder to the host's tailnet API.
// The host stores it and records the node's name; the node registers the
// value for redaction before forwarding, and its log and files hold none.
func TestCredsFromNodeEndToEnd(t *testing.T) {
	skipIfNoDaemon(t)
	ctx := context.Background()
	base := t.TempDir()
	state := filepath.Join(base, "host-state")
	st, err := store.Open(ctx, state)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	hostRed := &logging.Redactor{}
	vault, err := creds.OpenBuiltin(st, hostRed)
	if err != nil {
		t.Fatal(err)
	}
	var hostLog bytes.Buffer
	allow, _ := host.ParseAllowlist([]string{"tag:gaia"})
	srv := host.New(st, host.Options{Version: version, Name: "gaia-host", Credentials: vault, Registrar: hostRed,
		KeyFile: creds.KeyFile{Path: filepath.Join(base, "config", "gaia", "store.key"), StateDir: state},
		Logger:  logging.New(&hostLog, hostRed), Allowlist: allow})
	hs := httptest.NewServer(srv.TailnetHandler(anyPeer{NodeName: "gaia-node1", Tags: []string{"tag:gaia"}, StableID: "nNODE1"}))
	t.Cleanup(hs.Close)
	if _, err := (&node.Client{HTTP: hs.Client(), BaseURL: hs.URL}).Register(ctx, node.Request("gaia-node1", version)); err != nil {
		t.Fatal(err)
	}

	// The node: its local socket, RegisterSecrets, the forwarder.
	nodeRed := &logging.Redactor{}
	var nodeLog bytes.Buffer
	nlog := logging.New(&nodeLog, nodeRed)
	u, _ := url.Parse(hs.URL)
	rt := filepath.Join(shortTempDir(t), "gaia")
	l, err := sock.Listen(rt, sock.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ns := &http.Server{Handler: node.Handler(node.RegisterSecrets(nodeRed, node.SocketForwarder(u, http.DefaultTransport, "gaia-host", nil, nlog)))}
	go func() { _ = ns.Serve(l) }()
	t.Cleanup(func() { _ = ns.Close() })

	var out, errOut bytes.Buffer
	code := cli.Creds([]string{"add", "claude-a", "--kind", "subscription", "--provider", "anthropic"}, cli.Env{
		Stdout: &out, Stderr: &errOut, Stdin: strings.NewReader(plantedE2E), Client: &cli.Client{Dir: rt},
		Getenv: func(string) string { return "" },
	})
	if code != 0 {
		t.Fatalf("creds add from the node: %d %s\nhost log:\n%s", code, errOut.String(), hostLog.String())
	}
	if got, err := srv.CredentialSecret(ctx, "claude-a"); err != nil || got.Reveal() != plantedE2E {
		t.Fatalf("the host holds no such secret: %v", err)
	}
	ev, err := srv.ListCredentialEvents(ctx)
	if err != nil || len(ev) != 1 || ev[0].Machine != "gaia-node1" {
		t.Errorf("events %+v %v, want one naming gaia-node1", ev, err)
	}
	if nodeRed.Redact(plantedE2E) != core.Redacted {
		t.Error("the node did not register the secret for redaction")
	}
	nlog.Info("after the write", "echo", plantedE2E) // a later log line is redacted
	for what, b := range map[string]string{"node log": nodeLog.String(), "host log": hostLog.String(), "cli output": out.String() + errOut.String()} {
		if strings.Contains(b, plantedE2E) {
			t.Errorf("%s holds the secret:\n%s", what, b)
		}
	}
	if hits := filesHolding(t, []string{plantedE2E}, filepath.Dir(rt), state); len(hits) > 0 {
		t.Errorf("files hold the secret: %v", hits)
	}
}
