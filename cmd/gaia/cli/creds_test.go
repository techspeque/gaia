//go:build linux || darwin

package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

const plantedCLI = "sk-PLANTED-cli-4d2e"

// credsDaemon is a fake host for the credential commands. It records each
// request's method, path and raw body.
type credsDaemon struct {
	mu     sync.Mutex
	reqs   []string
	bodies map[string]string
	status core.StoreStatus
	fail   *core.Error // answered to every credential and store write

	notWritable *core.Error // answered to the writable check
	noWritable  bool        // no writable route, as an older daemon
	legacy      bool        // routes as a pre-fix host: no writable route, a methodless /credentials/{name}
}

func (d *credsDaemon) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(core.VersionPath, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, core.VersionResponse{APIVersion: core.APIVersion, GaiaVersion: "v-test"})
	})
	record := func(r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		d.mu.Lock()
		defer d.mu.Unlock()
		k := r.Method + " " + r.URL.Path
		d.reqs = append(d.reqs, k)
		d.bodies[k] = string(b)
	}
	var id [16]byte
	id[0] = 1
	cred := core.Credential{ID: core.NewCredentialID(id), Name: "k", Kind: core.KindAPIKey, Provider: "anthropic", CreatedAt: time.Unix(0, 0).UTC()}
	write := func(w http.ResponseWriter, r *http.Request, ok any) {
		record(r)
		if d.fail != nil {
			writeJSON(w, http.StatusConflict, core.ErrorResponse{Error: d.fail})
			return
		}
		writeJSON(w, http.StatusOK, ok)
	}
	mux.HandleFunc("GET "+core.CredentialsPath, func(w http.ResponseWriter, r *http.Request) {
		record(r)
		writeJSON(w, http.StatusOK, core.ListCredentialsResponse{Credentials: []core.Credential{cred}})
	})
	mux.HandleFunc("GET "+core.CredentialEventsPath, func(w http.ResponseWriter, r *http.Request) {
		record(r)
		writeJSON(w, http.StatusOK, core.ListCredentialEventsResponse{Events: []core.CredentialEvent{
			{CredentialID: cred.ID, Credential: "k", Action: "add", Machine: "gaia-node", At: time.Unix(0, 0).UTC()}}})
	})
	if !d.legacy {
		mux.HandleFunc("GET "+core.CredentialsWritablePath, func(w http.ResponseWriter, r *http.Request) {
			record(r)
			switch {
			case d.noWritable:
				http.NotFound(w, r)
			case d.notWritable != nil:
				writeJSON(w, http.StatusBadRequest, core.ErrorResponse{Error: d.notWritable})
			default:
				writeJSON(w, http.StatusOK, struct{}{})
			}
		})
	}
	mux.HandleFunc("POST "+core.CredentialsPath, func(w http.ResponseWriter, r *http.Request) {
		write(w, r, core.AddCredentialResponse{Credential: cred})
	})
	mux.HandleFunc("POST "+core.CredentialsPath+"/{name}/rotate", func(w http.ResponseWriter, r *http.Request) {
		write(w, r, core.RotateCredentialResponse{Credential: cred})
	})
	if d.legacy {
		// A pre-fix host registers /credentials/{name} without a method
		// pattern and answers 405 to anything but DELETE, so it also
		// matches GET /credentials/writable.
		mux.HandleFunc(core.CredentialsPath+"/{name}", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodDelete {
				record(r)
				w.Header().Set("Allow", http.MethodDelete)
				writeJSON(w, http.StatusMethodNotAllowed, core.ErrorResponse{
					Error: core.NewError(core.CodeInvalidArgument, "method "+r.Method+" not allowed")})
				return
			}
			write(w, r, core.RemoveCredentialResponse{Credential: cred})
		})
	} else {
		mux.HandleFunc("DELETE "+core.CredentialsPath+"/{name}", func(w http.ResponseWriter, r *http.Request) {
			write(w, r, core.RemoveCredentialResponse{Credential: cred})
		})
	}
	mux.HandleFunc("GET "+core.StorePath, func(w http.ResponseWriter, r *http.Request) {
		record(r)
		writeJSON(w, http.StatusOK, d.status)
	})
	mux.HandleFunc("POST "+core.StoreUnlockPath, func(w http.ResponseWriter, r *http.Request) {
		write(w, r, core.StoreStatus{Source: core.StoreSourcePassphrase})
	})
	mux.HandleFunc("POST "+core.StorePassphrasePath, func(w http.ResponseWriter, r *http.Request) {
		write(w, r, core.StoreStatus{Source: core.StoreSourcePassphrase, KeyFileRemoved: true})
	})
	return mux
}

func (d *credsDaemon) body(k string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.bodies[k]
}

func (d *credsDaemon) writes() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, r := range d.reqs {
		if !strings.HasPrefix(r, "GET ") {
			out = append(out, r)
		}
	}
	return out
}

func newCredsDaemon(t *testing.T) (*credsDaemon, *Client) {
	t.Helper()
	d := &credsDaemon{bodies: map[string]string{}}
	return d, &Client{Dir: fakeDaemon(t, d.handler())}
}

// pwTerm is a terminal that answers ReadPassword with lines in turn.
type pwTerm struct {
	fakeTerm
	lines []string
	reads int
}

func (p *pwTerm) ReadPassword() ([]byte, error) {
	if p.reads >= len(p.lines) {
		return nil, errors.New("no more input")
	}
	p.reads++
	return []byte(p.lines[p.reads-1]), nil
}

type runOpts struct {
	stdin string
	term  Terminal
	env   map[string]string
}

func runCreds(c *Client, o runOpts, cmd func([]string, Env) int, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	env := Env{Stdout: &out, Stderr: &errOut, Client: c, Stdin: strings.NewReader(o.stdin), Term: o.term,
		Getenv: func(k string) string { return o.env[k] }}
	code := cmd(args, env)
	return code, out.String(), errOut.String()
}

// TestCredsAddFromStdin: the secret is read from standard input, line end
// trimmed, and goes on the wire in the request body; no output shows it.
func TestCredsAddFromStdin(t *testing.T) {
	d, c := newCredsDaemon(t)
	code, out, errOut := runCreds(c, runOpts{stdin: plantedCLI + "\n"}, Creds,
		"add", "claude-a", "--kind", "subscription", "--provider", "anthropic", "--expires", "2027-01-02")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(d.body("POST "+core.CredentialsPath)), &got); err != nil {
		t.Fatal(err)
	}
	if got["secret"] != plantedCLI || got["client"] != "claude" || got["expires_at"] != "2027-01-02T00:00:00Z" || got["name"] != "claude-a" {
		t.Errorf("request %v: want the secret, client defaulted to claude, expiry at UTC midnight", got)
	}
	if strings.Contains(out+errOut, plantedCLI) {
		t.Errorf("output shows the secret: %q %q", out, errOut)
	}
}

// TestCredsPrompt: at a terminal the secret is read without echo; an
// empty entry changes nothing.
func TestCredsPrompt(t *testing.T) {
	d, c := newCredsDaemon(t)
	term := &pwTerm{lines: []string{plantedCLI}}
	code, out, errOut := runCreds(c, runOpts{term: term, stdin: "not this"}, Creds, "rotate", "k")
	if code != 0 || term.reads != 1 {
		t.Fatalf("exit %d, reads %d: %s", code, term.reads, errOut)
	}
	if !strings.Contains(d.body("POST "+core.CredentialRotatePath("k")), `"secret":"`+plantedCLI+`"`) {
		t.Errorf("rotate body %s", d.body("POST "+core.CredentialRotatePath("k")))
	}
	if !strings.Contains(errOut, "New secret for k: ") || strings.Contains(out+errOut, plantedCLI) {
		t.Errorf("prompt output %q %q", out, errOut)
	}
	d2, c2 := newCredsDaemon(t)
	if code, _, _ := runCreds(c2, runOpts{term: &pwTerm{lines: []string{""}}}, Creds, "rotate", "k"); code != 1 || len(d2.writes()) != 0 {
		t.Errorf("empty entry: exit %d, writes %v", code, d2.writes())
	}
}

// TestCredsCheckedBeforePrompt: a host that could not store the secret
// (a key file directory with group access) is reported before the prompt:
// add and rotate exit 1 with its message, read no secret and write
// nothing. A daemon without the check goes on to the prompt as before.
func TestCredsCheckedBeforePrompt(t *testing.T) {
	const msg = "the key file directory /k/gaia has mode 0775: group and others must have no access (chmod go-rwx)"
	for _, args := range [][]string{
		{"add", "k", "--kind", "api_key", "--provider", "anthropic"},
		{"rotate", "k"},
	} {
		d, c := newCredsDaemon(t)
		d.notWritable = core.NewError(core.CodeInvalidArgument, msg)
		term := &pwTerm{lines: []string{plantedCLI}}
		code, _, errOut := runCreds(c, runOpts{term: term}, Creds, args...)
		if code != 1 || !strings.Contains(errOut, msg) {
			t.Errorf("%s: exit %d, stderr %q", args[0], code, errOut)
		}
		if term.reads != 0 || strings.Contains(errOut, "ecret for") || len(d.writes()) != 0 {
			t.Errorf("%s: prompted (%d reads, %q) or wrote %v", args[0], term.reads, errOut, d.writes())
		}

		d2, c2 := newCredsDaemon(t)
		d2.noWritable = true
		term2 := &pwTerm{lines: []string{plantedCLI}}
		if code, _, errOut := runCreds(c2, runOpts{term: term2}, Creds, args...); code != 0 || term2.reads != 1 || len(d2.writes()) != 1 {
			t.Errorf("%s, no check route: exit %d, reads %d, writes %v: %s", args[0], code, term2.reads, d2.writes(), errOut)
		}

		d3 := &credsDaemon{bodies: map[string]string{}, legacy: true}
		c3 := &Client{Dir: fakeDaemon(t, d3.handler())}
		term3 := &pwTerm{lines: []string{plantedCLI}}
		if code, _, errOut := runCreds(c3, runOpts{term: term3}, Creds, args...); code != 0 || term3.reads != 1 || len(d3.writes()) != 1 {
			t.Errorf("%s, pre-fix host (405 on the check): exit %d, reads %d, writes %v: %s", args[0], code, term3.reads, d3.writes(), errOut)
		}
	}
}

// TestCredsRefusesSecretInputs: a secret flag, an argument after NAME and
// a secret variable are refused before any request, and never echoed.
func TestCredsRefusesSecretInputs(t *testing.T) {
	cases := []struct {
		args []string
		env  map[string]string
	}{
		{args: []string{"add", "k", "--kind", "api_key", "--provider", "anthropic", "--secret", plantedCLI}},
		{args: []string{"add", "k", "--kind=api_key", "--provider=anthropic", "--token=" + plantedCLI}},
		{args: []string{"add", "--key", plantedCLI, "k"}},
		{args: []string{"add", "k", "-api-key=" + plantedCLI}},
		{args: []string{"add", "k", plantedCLI, "--kind", "api_key", "--provider", "anthropic"}},
		{args: []string{"add", "k", "--kind", "api_key", "--provider", "anthropic", plantedCLI}},
		{args: []string{"rotate", "k", plantedCLI}},
		{args: []string{"rotate", "k", "--value", plantedCLI}},
		// After "--" a dash-prefixed secret is an extra argument, not a flag.
		{args: []string{"rotate", "--", "k", "-" + plantedCLI}},
		{args: []string{"add", "--kind", "api_key", "--provider", "anthropic", "--", "k", "--" + plantedCLI}},
		{args: []string{"add", "k", "--kind", "api_key", "--provider", "anthropic"}, env: map[string]string{"GAIA_SECRET": plantedCLI}},
		{args: []string{"rotate", "k"}, env: map[string]string{"GAIA_TOKEN": plantedCLI}},
	}
	for _, tc := range cases {
		d, c := newCredsDaemon(t)
		code, out, errOut := runCreds(c, runOpts{stdin: "sk-from-stdin", env: tc.env}, Creds, tc.args...)
		if code != int(core.ExitUsage) {
			t.Errorf("%q: exit %d, want %d (%s)", tc.args, code, core.ExitUsage, errOut)
		}
		if strings.Contains(out+errOut, plantedCLI) {
			t.Errorf("%q: the value is echoed: %s", tc.args, errOut)
		}
		if !strings.Contains(errOut, "standard input") {
			t.Errorf("%q: no hint to pipe the secret: %s", tc.args, errOut)
		}
		if w := d.writes(); len(w) != 0 {
			t.Errorf("%q: sent %v", tc.args, w)
		}
	}
	// Unlock refuses them too.
	d, c := newCredsDaemon(t)
	code, _, errOut := runCreds(c, runOpts{env: map[string]string{"GAIA_PASSPHRASE": plantedCLI}}, Unlock)
	if code != int(core.ExitUsage) || strings.Contains(errOut, plantedCLI) || len(d.writes()) != 0 {
		t.Errorf("unlock with $GAIA_PASSPHRASE: %d %s", code, errOut)
	}
	code, _, errOut = runCreds(c, runOpts{}, Unlock, "--passphrase="+plantedCLI)
	if code != int(core.ExitUsage) || strings.Contains(errOut, plantedCLI) {
		t.Errorf("unlock --passphrase: %d %s", code, errOut)
	}
	code, _, errOut = runCreds(c, runOpts{}, Unlock, plantedCLI)
	if code != int(core.ExitUsage) || strings.Contains(errOut, plantedCLI) {
		t.Errorf("unlock ARG: %d %s", code, errOut)
	}
}

func TestCredsBadInput(t *testing.T) {
	for _, args := range [][]string{
		{"add", "k", "--kind", "api_key"},
		{"add", "k", "--kind", "api_key", "--provider", "nope"},
		{"add", "k", "--kind", "subscription", "--provider", "anthropic", "--client", "opencode"},
		{"add", "Bad Name", "--kind", "api_key", "--provider", "anthropic"},
		{"add", "k", "--kind", "api_key", "--provider", "anthropic", "--expires", "tomorrow"},
		{"add", "--kind", "api_key", "--provider", "anthropic"},
		{"list", "-o", "yaml"},
		{"frob"},
	} {
		d, c := newCredsDaemon(t)
		if code, _, errOut := runCreds(c, runOpts{stdin: plantedCLI}, Creds, args...); code != int(core.ExitUsage) || len(d.writes()) != 0 {
			t.Errorf("%q: exit %d, writes %v: %s", args, code, d.writes(), errOut)
		}
	}
	d, c := newCredsDaemon(t)
	if code, _, errOut := runCreds(c, runOpts{}, Creds, "add", "k", "--kind", "api_key", "--provider", "anthropic"); code != 1 || len(d.writes()) != 0 || !strings.Contains(errOut, "printf") {
		t.Errorf("empty stdin: %d %s", code, errOut)
	}
	if maxSecret != 64<<10 {
		t.Errorf("stdin bound %d, want 64 KiB", maxSecret)
	}
	big := strings.Repeat("x", maxSecret+1)
	if code, _, _ := runCreds(c, runOpts{stdin: big}, Creds, "add", "k", "--kind", "api_key", "--provider", "anthropic"); code != 1 || len(d.writes()) != 0 {
		t.Errorf("oversized stdin: %d", code)
	}
	// Between 32 and 64 KiB, and at the bound itself, the value is sent whole.
	for _, n := range []int{40000, maxSecret} {
		d, c := newCredsDaemon(t)
		v := strings.Repeat("y", n)
		code, _, errOut := runCreds(c, runOpts{stdin: v}, Creds, "add", "k", "--kind", "api_key", "--provider", "anthropic")
		if code != 0 || !strings.Contains(d.body("POST "+core.CredentialsPath), `"secret":"`+v+`"`) {
			t.Errorf("%d-byte stdin: exit %d: %s", n, code, errOut)
		}
	}
}

func TestCredsHostRefusal(t *testing.T) {
	d, c := newCredsDaemon(t)
	d.fail = &core.Error{Code: core.CodeUnavailable, Message: "the credential store is locked: run gaia unlock"}
	code, _, errOut := runCreds(c, runOpts{stdin: plantedCLI}, Creds, "add", "k", "--kind", "api_key", "--provider", "anthropic")
	if code != 1 || !strings.Contains(errOut, "gaia unlock") {
		t.Errorf("locked: %d %s", code, errOut)
	}
}

func TestCredsListAndRemove(t *testing.T) {
	_, c := newCredsDaemon(t)
	code, out, errOut := runCreds(c, runOpts{}, Creds, "list")
	if code != 0 || !strings.HasPrefix(out, "NAME") || !strings.Contains(out, "anthropic") {
		t.Errorf("list: %d %q %s", code, out, errOut)
	}
	code, out, _ = runCreds(c, runOpts{}, Creds, "list", "-o", "json")
	var l core.ListCredentialsResponse
	if code != 0 || json.Unmarshal([]byte(out), &l) != nil || len(l.Credentials) != 1 {
		t.Errorf("list json: %d %q", code, out)
	}
	code, out, _ = runCreds(c, runOpts{}, Creds, "list", "--events")
	if code != 0 || !strings.Contains(out, "gaia-node") || !strings.Contains(out, "MACHINE") {
		t.Errorf("events: %d %q", code, out)
	}
	code, out, _ = runCreds(c, runOpts{}, Creds, "list", "--events", "-o", "json")
	var ev core.ListCredentialEventsResponse
	if code != 0 || json.Unmarshal([]byte(out), &ev) != nil || len(ev.Events) != 1 {
		t.Errorf("events json: %d %q", code, out)
	}
	if code, out, _ := runCreds(c, runOpts{}, Creds, "remove", "k"); code != 0 || !strings.Contains(out, "removed credential k") {
		t.Errorf("remove: %d %q", code, out)
	}
}

// TestUnlock: a locked passphrase store asks once; setting a passphrase
// asks twice and refuses a mismatch; a store with nothing to unlock says so.
func TestUnlock(t *testing.T) {
	d, c := newCredsDaemon(t)
	d.status = core.StoreStatus{Locked: true, Source: core.StoreSourcePassphrase}
	term := &pwTerm{lines: []string{"pw-PLANTED"}}
	code, out, errOut := runCreds(c, runOpts{term: term}, Unlock)
	if code != 0 || term.reads != 1 || !strings.Contains(d.body("POST "+core.StoreUnlockPath), `"passphrase":"pw-PLANTED"`) {
		t.Fatalf("unlock: %d %q %s, body %s", code, out, errOut, d.body("POST "+core.StoreUnlockPath))
	}
	if strings.Contains(out+errOut, "PLANTED") {
		t.Errorf("output shows the passphrase")
	}

	d, c = newCredsDaemon(t)
	d.status = core.StoreStatus{Source: core.StoreSourceKeyFile}
	term = &pwTerm{lines: []string{"new-pw", "new-pw"}}
	code, out, errOut = runCreds(c, runOpts{term: term}, Unlock, "--set-passphrase")
	if code != 0 || term.reads != 2 || !strings.Contains(out, "key file") {
		t.Fatalf("set: %d %q %s", code, out, errOut)
	}
	if !strings.Contains(d.body("POST "+core.StorePassphrasePath), `"passphrase":"new-pw"`) {
		t.Errorf("set body %s", d.body("POST "+core.StorePassphrasePath))
	}

	d, c = newCredsDaemon(t)
	term = &pwTerm{lines: []string{"one", "two"}}
	if code, _, errOut := runCreds(c, runOpts{term: term}, Unlock, "--set-passphrase"); code != 1 || len(d.writes()) != 0 || !strings.Contains(errOut, "differ") {
		t.Errorf("mismatch: %d %s %v", code, errOut, d.writes())
	}
	// From standard input it is read once.
	if code, _, errOut := runCreds(c, runOpts{stdin: "piped-pw\n"}, Unlock, "--set-passphrase"); code != 0 ||
		!strings.Contains(d.body("POST "+core.StorePassphrasePath), `"passphrase":"piped-pw"`) {
		t.Errorf("piped set: %d %s", code, errOut)
	}
	// One line only: two lines, or a line and a blank one, are refused
	// and nothing is sent; a CRLF line end is dropped.
	for _, in := range []string{"one\ntwo\n", "one\ntwo", "pw\n\n", "a\rb"} {
		d, c := newCredsDaemon(t)
		if code, _, errOut := runCreds(c, runOpts{stdin: in}, Unlock, "--set-passphrase"); code != 1 ||
			!strings.Contains(errOut, "more than one line") || len(d.writes()) != 0 {
			t.Errorf("set from %q: %d %s %v", in, code, errOut, d.writes())
		}
	}
	d, c = newCredsDaemon(t)
	if code, _, errOut := runCreds(c, runOpts{stdin: "crlf-pw\r\n"}, Unlock, "--set-passphrase"); code != 0 ||
		!strings.Contains(d.body("POST "+core.StorePassphrasePath), `"passphrase":"crlf-pw"`) {
		t.Errorf("CRLF set: %d %s", code, errOut)
	}
	d, c = newCredsDaemon(t)
	d.status = core.StoreStatus{Locked: true, Source: core.StoreSourcePassphrase}
	if code, _, errOut := runCreds(c, runOpts{stdin: "one\ntwo\n"}, Unlock); code != 1 || !strings.Contains(errOut, "more than one line") || len(d.writes()) != 0 {
		t.Errorf("unlock from two lines: %d %s %v", code, errOut, d.writes())
	}

	for _, st := range []core.StoreStatus{{}, {Source: core.StoreSourceKeyFile}, {Source: core.StoreSourcePassphrase}} {
		d, c := newCredsDaemon(t)
		d.status = st
		if code, out, _ := runCreds(c, runOpts{stdin: "x"}, Unlock); code != 0 || !strings.Contains(out, "nothing to unlock") && !strings.Contains(out, "already unlocked") || len(d.writes()) != 0 {
			t.Errorf("%+v: %d %q", st, code, out)
		}
	}

	d, c = newCredsDaemon(t)
	d.status = core.StoreStatus{Locked: true, Source: core.StoreSourcePassphrase}
	d.fail = &core.Error{Code: core.CodeUnauthorized, Message: "the passphrase does not open the credential store"}
	if code, _, errOut := runCreds(c, runOpts{stdin: "wrong"}, Unlock); code != 1 || !strings.Contains(errOut, "does not open") {
		t.Errorf("wrong passphrase: %d %s", code, errOut)
	}
}

// TestUnlockOnNode: a node passes the store route to the host's tailnet
// API, which has none and answers not_found; unlock says to run it on the
// host.
func TestUnlockOnNode(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle(core.VersionPath, daemonAt(core.APIVersion, "v-test", nil))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, core.ErrorResponse{Error: core.NewError(core.CodeNotFound, "no such endpoint")})
	})
	c := &Client{Dir: fakeDaemon(t, mux)}
	code, _, errOut := runCreds(c, runOpts{stdin: "x"}, Unlock)
	if code != 1 || !strings.Contains(errOut, "host machine") {
		t.Errorf("%d %s", code, errOut)
	}
}
