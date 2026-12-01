//go:build linux || darwin

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

const (
	sessionsFixture      = "../../../testdata/contract/gaia/api-v1/sessions.json"
	sessionsEmptyFixture = "../../../testdata/contract/gaia/api-v1/sessions-empty.json"
)

// testNode is the node of the sessions the fake daemons answer with; a
// zero NodeID does not encode.
var testNode = core.NewNodeID([16]byte{7})

// sessionDaemon is a fake host for the session commands: version, the
// session routes given, and a record of the requests it was sent.
type sessionDaemon struct {
	mu   sync.Mutex
	reqs []string
	mux  *http.ServeMux
}

func newSessionDaemon() *sessionDaemon {
	d := &sessionDaemon{mux: http.NewServeMux()}
	d.mux.HandleFunc(core.VersionPath, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, core.VersionResponse{APIVersion: core.APIVersion, GaiaVersion: "1.0.0"})
	})
	return d
}

func (d *sessionDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != core.VersionPath {
		d.mu.Lock()
		d.reqs = append(d.reqs, r.Method+" "+r.URL.RequestURI())
		d.mu.Unlock()
	}
	d.mux.ServeHTTP(w, r)
}

func (d *sessionDaemon) requests() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.reqs...)
}

func runCmd(cmd func([]string, Env) int, c *Client, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := cmd(args, Env{Stdout: &out, Stderr: &errOut, Client: c, Now: func() time.Time {
		return time.Date(2026, 11, 27, 14, 30, 0, 0, time.UTC)
	}})
	return code, out.String(), errOut.String()
}

func TestRunUsage(t *testing.T) {
	d := newSessionDaemon()
	c := &Client{Dir: fakeDaemon(t, d)}
	for _, args := range [][]string{
		{},
		{"--node", "n", "--detach", "--"},
		{"--node", "n", "--detach", "claude"},
		{"--node", "n", "--", "claude"},
		{"--detach", "--", "claude"},
		{"--node", "Bad_Name", "--detach", "--", "claude"},
		{"--node", "n", "--detach", "--", ""},
		{"--node", "n", "--detach", "--wait", "--", "claude"},
		{"--node", "n", "--detach", "stray", "--", "claude"},
	} {
		code, out, errOut := runCmd(Run, c, args...)
		if code != int(core.ExitUsage) || out != "" || !strings.HasPrefix(errOut, "gaia: gaia run: ") || !strings.Contains(errOut, "usage: gaia run") {
			t.Errorf("%q: exit %d %q %q", args, code, out, errOut)
		}
	}
	if r := d.requests(); len(r) != 0 {
		t.Errorf("usage errors sent %q", r)
	}
	if code, _, errOut := runCmd(Run, c, "--help"); code != 0 || !strings.Contains(errOut, "usage: gaia run") {
		t.Errorf("--help: %d %q", code, errOut)
	}
}

func TestRunStartsAndPrintsID(t *testing.T) {
	d := newSessionDaemon()
	id := core.NewSessionID([16]byte{1})
	var got core.StartSessionRequest
	d.mux.HandleFunc("POST "+core.SessionsPath, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		writeJSON(w, http.StatusOK, core.StartSessionResponse{Session: core.Session{ID: id, NodeID: testNode, State: core.SessionRunning}})
	})
	c := &Client{Dir: fakeDaemon(t, d)}
	code, out, errOut := runCmd(Run, c, "--node", "node-b", "--detach", "--profile", "p", "--", "claude", "-p", "--", "x y")
	if code != 0 || out != id.String()+"\n" {
		t.Fatalf("exit %d %q %q", code, out, errOut)
	}
	if got.Node != "node-b" || got.Mode != core.SessionHeadless || got.Profile != "p" ||
		strings.Join(got.Argv, "|") != "claude|-p|--|x y" || got.Repo != "" {
		t.Errorf("request %+v", got)
	}
}

func TestSessionExitCodes(t *testing.T) {
	for _, c := range []struct {
		reason string
		want   core.ExitCode
	}{
		{"node_unavailable", core.ExitNodeUnavailable},
		{"start_failed", core.ExitStartFailed},
		{"session_lost", core.ExitSessionLost},
		{"", core.ExitInternal},
	} {
		d := newSessionDaemon()
		d.mux.HandleFunc("POST "+core.SessionsPath, func(w http.ResponseWriter, _ *http.Request) {
			e := core.NewError(core.CodeUnavailable, "node \"node-b\" is offline")
			if c.reason != "" {
				e.Details = map[string]string{core.DetailReason: c.reason}
			}
			writeJSON(w, http.StatusServiceUnavailable, core.ErrorResponse{Error: e})
		})
		cl := &Client{Dir: fakeDaemon(t, d)}
		code, out, errOut := runCmd(Run, cl, "--node", "node-b", "--detach", "--", "claude")
		if code != int(c.want) || out != "" || !strings.Contains(oneLine(t, errOut), "offline") {
			t.Errorf("reason %q: exit %d %q %q, want %d", c.reason, code, out, errOut, c.want)
		}
	}
}

func TestLsJSONMatchesFixtures(t *testing.T) {
	for _, path := range []string{sessionsFixture, sessionsEmptyFixture} {
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var l core.ListSessionsResponse
		if err := json.Unmarshal(want, &l); err != nil {
			t.Fatal(err)
		}
		d := newSessionDaemon()
		d.mux.HandleFunc("GET "+core.SessionsPath, func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, l)
		})
		c := &Client{Dir: fakeDaemon(t, d)}
		code, out, errOut := runCmd(Ls, c, "-o", "json")
		if code != 0 || out != string(want) {
			t.Errorf("%s: exit %d %q\n got: %s\nwant: %s", path, code, errOut, out, want)
		}
	}
}

func TestLsText(t *testing.T) {
	b, err := os.ReadFile(sessionsFixture)
	if err != nil {
		t.Fatal(err)
	}
	var l core.ListSessionsResponse
	if err := json.Unmarshal(b, &l); err != nil {
		t.Fatal(err)
	}
	d := newSessionDaemon()
	d.mux.HandleFunc("GET "+core.SessionsPath, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, l) })
	c := &Client{Dir: fakeDaemon(t, d)}
	code, out, _ := runCmd(Ls, c)
	rows := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(rows) != len(l.Sessions)+1 || !strings.HasPrefix(rows[0], "ID ") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	first := strings.Fields(rows[1])
	if first[0] != l.Sessions[0].ID.String() || first[1] != "gaia-studio" || first[2] != "exited" || first[3] != "0" ||
		!strings.Contains(rows[1], `claude -p "Fix the failing test"`) {
		t.Errorf("row %q", rows[1])
	}
	for _, args := range [][]string{{"-o", "yaml"}, {"extra"}} {
		if code, _, _ := runCmd(Ls, c, args...); code != int(core.ExitUsage) {
			t.Errorf("%q: exit %d", args, code)
		}
	}
	empty := newSessionDaemon()
	empty.mux.HandleFunc("GET "+core.SessionsPath, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, core.ListSessionsResponse{})
	})
	if code, out, _ := runCmd(Ls, &Client{Dir: fakeDaemon(t, empty)}); code != 0 || out != "no sessions\n" {
		t.Errorf("empty: %d %q", code, out)
	}
}

func TestStop(t *testing.T) {
	d := newSessionDaemon()
	id, unknown := core.NewSessionID([16]byte{1}), core.NewSessionID([16]byte{2})
	code143 := 143
	d.mux.HandleFunc("POST "+core.SessionStopPath(id), func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, core.StopSessionResponse{Session: core.Session{ID: id, NodeID: testNode, State: core.SessionStopped, ExitCode: &code143}})
	})
	d.mux.HandleFunc("POST "+core.SessionStopPath(unknown), func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, core.ErrorResponse{Error: core.NewError(core.CodeNotFound, "session not found")})
	})
	c := &Client{Dir: fakeDaemon(t, d)}
	if code, out, errOut := runCmd(Stop, c, id.String()); code != 0 || out != id.String()+" stopped (exit code 143)\n" {
		t.Errorf("stop: %d %q %q", code, out, errOut)
	}
	if code, _, errOut := runCmd(Stop, c, unknown.String()); code != 1 || !strings.Contains(errOut, "no session") {
		t.Errorf("unknown: %d %q", code, errOut)
	}
	for _, args := range [][]string{{}, {"x"}, {id.String(), "y"}} {
		if code, _, _ := runCmd(Stop, c, args...); code != int(core.ExitUsage) {
			t.Errorf("%q: exit %d", args, code)
		}
	}
}

// TestLogsFollowResumes: a followed stream that ends while the session runs
// is resumed from the bytes received; once the session has ended the rest
// is read once. Every byte is printed once, in order.
func TestLogsFollowResumes(t *testing.T) {
	d := newSessionDaemon()
	id := core.NewSessionID([16]byte{1})
	var mu sync.Mutex
	gets := 0
	chunks := map[string]string{
		core.LogsQuery(0, true):  "abc",   // cut after abc
		core.LogsQuery(3, true):  "def",   // cut again
		core.LogsQuery(6, false): "ghi\n", // the rest, after the end
	}
	d.mux.HandleFunc("GET "+core.SessionLogsPath(id), func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, chunks[r.URL.RawQuery])
	})
	d.mux.HandleFunc("GET "+core.SessionPath(id), func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		gets++
		state := core.SessionRunning
		if gets >= 2 {
			state = core.SessionExited
		}
		mu.Unlock()
		writeJSON(w, http.StatusOK, core.GetSessionResponse{Session: core.Session{ID: id, NodeID: testNode, State: state}})
	})
	c := &Client{Dir: fakeDaemon(t, d)}
	code, out, errOut := runCmd(Logs, c, id.String(), "--follow")
	if code != 0 || out != "abcdefghi\n" {
		t.Errorf("exit %d %q %q; requests %q", code, out, errOut, d.requests())
	}
}

// failWriter fails every write with err.
type failWriter struct{ err error }

func (f failWriter) Write([]byte) (int, error) { return 0, f.err }

// TestFollowSinkFailure: a writer that fails ends Follow at once with its
// error while the session keeps running; it is not taken for a cut stream.
func TestFollowSinkFailure(t *testing.T) {
	d := newSessionDaemon()
	id := core.NewSessionID([16]byte{1})
	d.mux.HandleFunc("GET "+core.SessionLogsPath(id), func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "abc")
	})
	d.mux.HandleFunc("GET "+core.SessionPath(id), func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, core.GetSessionResponse{Session: core.Session{ID: id, NodeID: testNode, State: core.SessionRunning}})
	})
	c := &Client{Dir: fakeDaemon(t, d)}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	diskFull := errors.New("no space left on device")
	err := c.Follow(ctx, id, 0, failWriter{diskFull})
	if err != diskFull {
		t.Errorf("follow into a failing writer: %v, want %v", err, diskFull)
	}
	for _, r := range d.requests() {
		if r == "GET "+core.SessionPath(id) {
			t.Errorf("the session was queried after the writer failed: %q", d.requests())
			break
		}
	}
}

func TestLogs(t *testing.T) {
	d := newSessionDaemon()
	id, unknown := core.NewSessionID([16]byte{1}), core.NewSessionID([16]byte{2})
	d.mux.HandleFunc("GET "+core.SessionLogsPath(id), func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != core.LogsQuery(0, false) {
			t.Errorf("query %q", r.URL.RawQuery)
		}
		_, _ = io.WriteString(w, "raw \x1b[1mbytes\x1b[0m\n")
	})
	d.mux.HandleFunc("GET "+core.SessionLogsPath(unknown), func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, core.ErrorResponse{Error: core.NewError(core.CodeNotFound, "session not found")})
	})
	c := &Client{Dir: fakeDaemon(t, d)}
	if code, out, _ := runCmd(Logs, c, id.String()); code != 0 || out != "raw \x1b[1mbytes\x1b[0m\n" {
		t.Errorf("logs: %d %q", code, out)
	}
	if code, _, errOut := runCmd(Logs, c, unknown.String()); code != 1 || !strings.Contains(errOut, "no session") {
		t.Errorf("unknown: %d %q", code, errOut)
	}
	for _, args := range [][]string{{}, {"--bogus", id.String()}, {id.String(), id.String()}, {"not-an-id"}} {
		if code, _, _ := runCmd(Logs, c, args...); code != int(core.ExitUsage) {
			t.Errorf("%q: exit %d", args, code)
		}
	}
}

// TestRunProfileNoArgv: with --profile, no -- and no argv is a start with
// an empty argv, for the profile's default.
func TestRunProfileNoArgv(t *testing.T) {
	d := newSessionDaemon()
	id := core.NewSessionID([16]byte{1})
	var got core.StartSessionRequest
	d.mux.HandleFunc("POST "+core.SessionsPath, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		writeJSON(w, http.StatusOK, core.StartSessionResponse{Session: core.Session{ID: id, NodeID: testNode, State: core.SessionRunning}})
	})
	c := &Client{Dir: fakeDaemon(t, d)}
	for _, args := range [][]string{
		{"--node", "node-b", "--detach", "--profile", "claude-max"},
		{"--node", "node-b", "--detach", "--profile", "claude-max", "--"},
	} {
		got = core.StartSessionRequest{}
		code, out, errOut := runCmd(Run, c, args...)
		if code != 0 || out != id.String()+"\n" || len(got.Argv) != 0 || got.Profile != "claude-max" || got.WaitCredential {
			t.Errorf("%q: exit %d %q %q, request %+v", args, code, out, errOut, got)
		}
	}
}

// TestRunWaitsForCheckout (fix-0012, F-12): a start whose node checkout is
// held by another session tells the caller, while it waits, the repository
// and the holding session; nothing is told when no session held it, when
// the holder is on another node or repository, when the holder ended
// before the notice was due, or when the start returned in time.
func TestRunWaitsForCheckout(t *testing.T) {
	old := checkoutNoticeAfter
	checkoutNoticeAfter = 50 * time.Millisecond
	t.Cleanup(func() { checkoutNoticeAfter = old })
	const repoURL = "https://git.invalid/team/r.git"
	holder := core.NewSessionID([16]byte{7})
	queued := core.NewSessionID([16]byte{8})
	mine := core.NewSessionID([16]byte{9})
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	sess := func(id core.SessionID, node, repo string, st core.SessionState, started time.Time) core.Session {
		return core.Session{ID: id, NodeID: testNode, NodeName: node, Repo: repo, Branch: "main", Mode: core.SessionHeadless,
			Argv: []string{"a"}, State: st, StartedAt: started}
	}
	for _, c := range []struct {
		name   string
		before []core.Session // the list before the start is sent
		after  []core.Session // the list when the notice is due
		slow   bool           // the start returns only after the notice was due
		want   string         // "" for no notice
	}{
		{"held", []core.Session{sess(holder, "node-b", repoURL, core.SessionRunning, at)},
			[]core.Session{sess(holder, "node-b", repoURL, core.SessionRunning, at)}, true,
			"gaia: node node-b's checkout of " + repoURL + " is held by session " + holder.String() + "; waiting for it to end"},
		{"held and queued", []core.Session{sess(queued, "node-b", repoURL, core.SessionStarting, at.Add(time.Second)),
			sess(holder, "node-b", repoURL, core.SessionRunning, at)},
			[]core.Session{sess(holder, "node-b", repoURL, core.SessionRunning, at), sess(queued, "node-b", repoURL, core.SessionStarting, at.Add(time.Second)),
				sess(mine, "node-b", repoURL, core.SessionStarting, at.Add(2*time.Second))}, true,
			"gaia: node node-b's checkout of " + repoURL + " is held by session " + holder.String() + ", with 1 more session(s) queued before this one; waiting for them to end"},
		{"no holder", nil, []core.Session{sess(mine, "node-b", repoURL, core.SessionStarting, at)}, true, ""},
		{"other node and repository, ended", []core.Session{sess(holder, "node-c", repoURL, core.SessionRunning, at),
			sess(queued, "node-b", "https://git.invalid/team/other.git", core.SessionRunning, at),
			sess(mine, "node-b", repoURL, core.SessionExited, at)}, nil, true, ""},
		{"holder ended before the notice", []core.Session{sess(holder, "node-b", repoURL, core.SessionRunning, at)},
			[]core.Session{sess(holder, "node-b", repoURL, core.SessionExited, at), sess(mine, "node-b", repoURL, core.SessionStarting, at)}, true, ""},
		{"start in time", []core.Session{sess(holder, "node-b", repoURL, core.SessionRunning, at)},
			[]core.Session{sess(holder, "node-b", repoURL, core.SessionRunning, at)}, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newSessionDaemon()
			var mu sync.Mutex
			sent := false
			d.mux.HandleFunc("GET "+core.SessionsPath, func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				l := c.before
				if sent {
					l = c.after
				}
				mu.Unlock()
				writeJSON(w, http.StatusOK, core.ListSessionsResponse{Sessions: l})
			})
			d.mux.HandleFunc("POST "+core.SessionsPath, func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				sent = true
				mu.Unlock()
				if c.slow {
					time.Sleep(10 * checkoutNoticeAfter)
				}
				writeJSON(w, http.StatusOK, core.StartSessionResponse{Session: sess(mine, "node-b", repoURL, core.SessionRunning, at)})
			})
			cl := &Client{Dir: fakeDaemon(t, d)}
			code, out, errOut := runCmd(Run, cl, "--node", "node-b", "--detach", "--repo", repoURL, "--branch", "main", "--", "a")
			if code != 0 || out != mine.String()+"\n" {
				t.Fatalf("exit %d %q %q", code, out, errOut)
			}
			if got := strings.TrimSpace(errOut); got != c.want {
				t.Errorf("stderr %q, want %q", got, c.want)
			}
		})
	}
}

// TestRunWaitsForCredential: a busy pool is told on stderr and the start
// is sent again asking the host to wait; its refusal after the wait is 92.
func TestRunWaitsForCredential(t *testing.T) {
	for _, comeFree := range []bool{true, false} {
		d := newSessionDaemon()
		id := core.NewSessionID([16]byte{1})
		var waits []bool
		d.mux.HandleFunc("POST "+core.SessionsPath, func(w http.ResponseWriter, r *http.Request) {
			var req core.StartSessionRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			waits = append(waits, req.WaitCredential)
			if !req.WaitCredential {
				e := (&core.Error{Code: core.CodeUnavailable, Message: `no credential of profile "oc"'s pool (chatgpt) is free`,
					Details: map[string]string{core.DetailCredentialBusy: "true", core.DetailPool: "chatgpt", core.DetailWait: "10m0s"}}).
					WithReason(core.ExitProfileRejected)
				writeJSON(w, http.StatusServiceUnavailable, core.ErrorResponse{Error: e})
				return
			}
			if !comeFree {
				e := (&core.Error{Code: core.CodeUnavailable, Message: `no credential of profile "oc"'s pool (chatgpt) came free within 10m0s`}).
					WithReason(core.ExitProfileRejected)
				writeJSON(w, http.StatusServiceUnavailable, core.ErrorResponse{Error: e})
				return
			}
			writeJSON(w, http.StatusOK, core.StartSessionResponse{Session: core.Session{ID: id, NodeID: testNode, State: core.SessionRunning}})
		})
		c := &Client{Dir: fakeDaemon(t, d)}
		code, out, errOut := runCmd(Run, c, "--node", "node-b", "--detach", "--profile", "oc", "--", "opencode")
		if len(waits) != 2 || waits[0] || !waits[1] ||
			!strings.Contains(errOut, "gaia: no credential of profile oc's pool (chatgpt) is free; waiting up to 10m0s for one") {
			t.Errorf("comeFree %v: requests %v, stderr %q", comeFree, waits, errOut)
		}
		if comeFree && (code != 0 || out != id.String()+"\n") {
			t.Errorf("came free: exit %d %q %q", code, out, errOut)
		}
		if !comeFree && (code != int(core.ExitProfileRejected) || !strings.Contains(errOut, "came free within 10m0s")) {
			t.Errorf("timed out: exit %d %q", code, errOut)
		}
	}
}

// TestWaitInterruptAfterCredentialGranted: an interrupt while the host
// waits for a free credential, which it then lends and starts the session
// with, waits for the start and stops the session; a second interrupt
// during the wait leaves at once (f-038).
func TestWaitInterruptAfterCredentialGranted(t *testing.T) {
	newDaemon := func() (*Client, chan struct{}, chan struct{}, func() bool) {
		d := newSessionDaemon()
		id := core.NewSessionID([16]byte{7})
		waiting, release := make(chan struct{}, 1), make(chan struct{})
		var mu sync.Mutex
		stopped := false
		d.mux.HandleFunc("POST "+core.SessionsPath, func(w http.ResponseWriter, r *http.Request) {
			var req core.StartSessionRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if !req.WaitCredential {
				e := (&core.Error{Code: core.CodeUnavailable, Message: `no credential of profile "oc"'s pool (chatgpt) is free`,
					Details: map[string]string{core.DetailCredentialBusy: "true", core.DetailPool: "chatgpt", core.DetailWait: "10m0s"}}).
					WithReason(core.ExitProfileRejected)
				writeJSON(w, http.StatusServiceUnavailable, core.ErrorResponse{Error: e})
				return
			}
			waiting <- struct{}{}
			select {
			case <-release: // lent and started; the answer is late
			case <-r.Context().Done():
				return
			}
			writeJSON(w, http.StatusOK, core.StartSessionResponse{Session: core.Session{ID: id, NodeID: testNode, State: core.SessionRunning}})
		})
		d.mux.HandleFunc("POST "+core.SessionStopPath(id), func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			stopped = true
			mu.Unlock()
			writeJSON(w, http.StatusOK, core.StopSessionResponse{Session: core.Session{ID: id, NodeID: testNode, State: core.SessionStopped}})
		})
		wasStopped := func() bool {
			mu.Lock()
			defer mu.Unlock()
			return stopped
		}
		return &Client{Dir: fakeDaemon(t, d)}, waiting, release, wasStopped
	}

	cl, waiting, release, wasStopped := newDaemon()
	ints := make(chan os.Signal, 1)
	done := make(chan int, 1)
	go func() {
		code, _, _ := runWaitCmd(cl, ints, "--profile", "oc")
		done <- code
	}()
	<-waiting
	ints <- syscall.SIGINT
	select {
	case code := <-done:
		t.Fatalf("exited %d before the start returned", code)
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	if code := <-done; code != 130 || !wasStopped() {
		t.Errorf("exit %d, stopped %v", code, wasStopped())
	}

	cl2, waiting2, release2, wasStopped2 := newDaemon()
	defer close(release2)
	ints2 := make(chan os.Signal, 2)
	go func() {
		code, _, _ := runWaitCmd(cl2, ints2, "--profile", "oc")
		done <- code
	}()
	<-waiting2
	ints2 <- syscall.SIGINT
	ints2 <- syscall.SIGTERM
	select {
	case code := <-done:
		if code != 130 || wasStopped2() {
			t.Errorf("second interrupt: exit %d, stopped %v", code, wasStopped2())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a second interrupt did not leave")
	}
}
