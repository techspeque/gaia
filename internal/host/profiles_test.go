package host

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
	"github.com/techspeque/gaia/internal/tty"
)

// lendNode is a node that runs every session it is asked to, safe for
// concurrent starts.
type lendNode struct {
	mu      sync.Mutex
	started []core.NodeStartRequest
	stopErr error
}

func (n *lendNode) StartSession(_ context.Context, r core.NodeStartRequest) (core.NodeSession, error) {
	n.mu.Lock()
	n.started = append(n.started, r)
	n.mu.Unlock()
	return running(r)
}

func (n *lendNode) StopSession(_ context.Context, id core.SessionID) (core.NodeSession, error) {
	if n.stopErr != nil {
		return core.NodeSession{}, n.stopErr
	}
	end, code := time.Now().UTC(), 143
	return core.NodeSession{ID: id, State: core.SessionStopped, EndedAt: &end, ExitCode: &code}, nil
}

func (n *lendNode) SessionLogs(context.Context, core.SessionID, int64, bool, io.Writer) error {
	return core.NewError(core.CodeUnavailable, "no logs in this test")
}

func (n *lendNode) AttachSession(context.Context, core.SessionID) (tty.Terminal, error) {
	return nil, core.NewError(core.CodeUnavailable, "no terminal in this test")
}

func (n *lendNode) starts() []core.NodeStartRequest {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]core.NodeStartRequest(nil), n.started...)
}

type lendRouter struct{ n *lendNode }

func (r lendRouter) Route(core.Node) (NodeSessions, error) { return r.n, nil }

// lendServer starts a host over env, with node-a registered and routed to
// n, and starts waiting up to wait for a credential.
func lendServer(t *testing.T, env *credEnv, n *lendNode, wait time.Duration) *Server {
	t.Helper()
	s, _ := env.start(t)
	s.opts.Nodes = lendRouter{n}
	s.opts.LendWait = wait
	req := registerReq("node-a")
	req.TailnetIdentity = "nSTABLEA"
	if _, err := s.Register(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	return s
}

func addSub(t *testing.T, s *Server, name, provider, client string) {
	t.Helper()
	_, err := s.AddCredential(context.Background(), core.AddCredentialRequest{
		Name: name, Kind: core.KindSubscription, Provider: provider, Client: client,
		Secret: core.NewSecretPayload(core.NewSecret(plantedCred + "-" + name)),
	}, "test")
	if err != nil {
		t.Fatal(err)
	}
}

func addProfile(t *testing.T, s *Server, name string, surface core.SurfaceName, argv []string, pool ...string) core.Profile {
	t.Helper()
	p, err := s.AddProfile(context.Background(), core.AddProfileRequest{Name: name, Surface: surface, Pool: pool, Argv: argv}, "test")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func profileReq(profile string, argv ...string) core.StartSessionRequest {
	r := startReq("node-a", argv...)
	r.Profile = profile
	return r
}

// endSession reports the session exited, as its node would.
func endSession(t *testing.T, s *Server, id core.SessionID) {
	t.Helper()
	end, code := time.Now().UTC(), 0
	if err := s.ReportSession(context.Background(), core.SessionReport{
		SessionID: id, Seq: 9, State: core.SessionExited, ExitCode: &code, EndedAt: &end,
	}); err != nil {
		t.Fatal(err)
	}
}

func wantRejected(t *testing.T, s *Server, err error, code core.ErrorCode, reason string, msg ...string) {
	t.Helper()
	if !errors.Is(err, core.NewError(code, "")) || reasonOf(err) != reason {
		t.Fatalf("err %v (reason %q), want %s with reason %s", err, reasonOf(err), code, reason)
	}
	for _, m := range msg {
		if !strings.Contains(err.Error(), m) {
			t.Errorf("message %q lacks %q", err.Error(), m)
		}
	}
	if l := listAll(t, s); len(l) != 0 {
		t.Errorf("a refused start left session rows: %+v", l)
	}
}

// TestProfileAPI: add, list and remove over the socket, and from an
// enrolled node over the tailnet; an unenrolled peer is refused.
func TestProfileAPI(t *testing.T) {
	env := newCredEnv(t)
	s := lendServer(t, env, &lendNode{}, time.Second)
	addSub(t, s, "claude-a", "anthropic", "claude")
	addSub(t, s, "claude-b", "anthropic", "claude")
	h := s.Handler()
	req := core.AddProfileRequest{Name: "claude-max", Surface: core.SurfaceClaudeCode,
		Pool: []string{"claude-b", "claude-a"}, Argv: []string{"claude", "--model", "opus"},
		Env: map[string]string{"DISABLE_AUTOUPDATER": "1"}}
	code, body := send(t, h, "", http.MethodPost, core.ProfilesPath, req)
	if code != http.StatusOK {
		t.Fatalf("add: %d %s", code, body)
	}
	if code, body := send(t, h, "", http.MethodPost, core.ProfilesPath, req); code != http.StatusConflict {
		t.Errorf("add again: %d %s", code, body)
	}
	bad := req
	bad.Name, bad.Pool = "other", []string{"nope"}
	if code, body := send(t, h, "", http.MethodPost, core.ProfilesPath, bad); code != http.StatusNotFound {
		t.Errorf("unknown credential: %d %s", code, body)
	}
	bad.Pool, bad.Env = []string{"claude-a"}, map[string]string{"anthropic_api_key": "x"}
	if code, body := send(t, h, "", http.MethodPost, core.ProfilesPath, bad); code != http.StatusBadRequest {
		t.Errorf("credential variable in env: %d %s", code, body)
	}
	code, body = send(t, h, "", http.MethodGet, core.ProfilesPath, nil)
	var l core.ListProfilesResponse
	if err := json.Unmarshal(body, &l); code != http.StatusOK || err != nil {
		t.Fatalf("list: %d %s", code, body)
	}
	if len(l.Profiles) != 1 || strings.Join(l.Profiles[0].Pool, ",") != "claude-b,claude-a" ||
		l.Profiles[0].Env["DISABLE_AUTOUPDATER"] != "1" || len(l.Profiles[0].Argv) != 3 {
		t.Errorf("list %+v", l.Profiles)
	}
	noPlanted(t, "profile list", body)

	// Over the tailnet: an enrolled node may; another peer may not.
	tn := s.TailnetHandler(fakeWhoIs{
		addrA: {NodeName: "node-a", Tags: []string{"tag:gaia"}, StableID: "nSTABLEA"},
		addrB: {NodeName: "node-b", Tags: []string{"tag:gaia"}, StableID: "nSTABLEB"},
	})
	a, _ := ParseAllowlist([]string{"tag:gaia"})
	s.opts.Allowlist = a
	if code, body := send(t, tn, addrB, http.MethodGet, core.ProfilesPath, nil); code != http.StatusForbidden {
		t.Errorf("unenrolled peer: %d %s", code, body)
	}
	if code, body := send(t, tn, addrA, http.MethodDelete, core.ProfilePath("claude-max"), nil); code != http.StatusOK {
		t.Errorf("remove from node: %d %s", code, body)
	}
	if code, _ := send(t, h, "", http.MethodDelete, core.ProfilePath("claude-max"), nil); code != http.StatusNotFound {
		t.Errorf("remove again: %d", code)
	}
	// With the profile gone its credentials can be removed.
	if _, err := s.RemoveCredential(context.Background(), "claude-a", "test"); err != nil {
		t.Errorf("remove a credential no pool names: %v", err)
	}
}

// TestProfileStartRefusals: each refusal exits 92 (98 for no argv) with its
// own message and leaves no session row.
func TestProfileStartRefusals(t *testing.T) {
	ctx := context.Background()
	env := newCredEnv(t)
	n := &lendNode{}
	s := lendServer(t, env, n, time.Second)
	addSub(t, s, "claude-a", "anthropic", "claude")
	addProfile(t, s, "claude-max", core.SurfaceClaudeCode, nil, "claude-a")

	_, err := s.StartSession(ctx, profileReq("nope", "claude"))
	wantRejected(t, s, err, core.CodeNotFound, "profile_rejected", `no profile named "nope"`)

	_, err = s.StartSession(ctx, profileReq("claude-max", "opencode", "run"))
	wantRejected(t, s, err, core.CodeInvalidArgument, "profile_rejected", "runs claude", `"opencode"`)

	_, err = s.StartSession(ctx, profileReq("claude-max"))
	wantRejected(t, s, err, core.CodeInvalidArgument, "usage", "no default argv")

	// The sealed secret removed from under the credential.
	row, err := s.st.GetCredentialByName(ctx, "claude-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.opts.Credentials.Delete(ctx, row.BackendRef); err != nil {
		t.Fatal(err)
	}
	_, err = s.StartSession(ctx, profileReq("claude-max", "/usr/local/bin/claude"))
	wantRejected(t, s, err, core.CodeNotFound, "profile_rejected", `credential "claude-a"`, "gone")
	if len(n.starts()) != 0 {
		t.Errorf("a refused start reached the node: %+v", n.starts())
	}
}

// TestProfileStartLockedStore: a store sealed with a passphrase is locked
// after a restart, and a profile start is refused until it is unlocked.
func TestProfileStartLockedStore(t *testing.T) {
	ctx := context.Background()
	env := newCredEnv(t)
	n := &lendNode{}
	s := lendServer(t, env, n, time.Second)
	addSub(t, s, "claude-a", "anthropic", "claude")
	addProfile(t, s, "claude-max", core.SurfaceClaudeCode, []string{"claude"}, "claude-a")
	pass := core.NewSecret("correct horse battery")
	if _, err := s.SetPassphrase(ctx, pass); err != nil {
		t.Fatal(err)
	}
	s.st.Close()
	s = lendServer(t, env, n, time.Second)
	_, err := s.StartSession(ctx, profileReq("claude-max"))
	wantRejected(t, s, err, core.CodeUnavailable, "profile_rejected", "locked", "gaia unlock")
	if _, err := s.Unlock(ctx, pass); err != nil {
		t.Fatal(err)
	}
	sess, err := s.StartSession(ctx, profileReq("claude-max"))
	if err != nil {
		t.Fatal(err)
	}
	if sess.Credential != "claude-a" || strings.Join(sess.Argv, " ") != "claude" {
		t.Errorf("session %+v", sess)
	}
}

// TestProfileDefaultArgv: no argv runs the profile's; a given argv wins.
func TestProfileDefaultArgv(t *testing.T) {
	ctx := context.Background()
	n := &lendNode{}
	s := lendServer(t, newCredEnv(t), n, time.Second)
	addSub(t, s, "claude-a", "anthropic", "claude")
	addProfile(t, s, "claude-max", core.SurfaceClaudeCode, []string{"claude", "--model", "opus"}, "claude-a")
	a, err := s.StartSession(ctx, profileReq("claude-max"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.StartSession(ctx, profileReq("claude-max", `C:\tools\Claude.EXE`, "-p", "x"))
	if err == nil {
		t.Fatalf("Claude.EXE matched client claude: %+v", b)
	}
	b, err = s.StartSession(ctx, profileReq("claude-max", `C:\tools\claude.EXE`, "-p", "x"))
	if err != nil {
		t.Fatal(err)
	}
	st := n.starts()
	if strings.Join(st[0].Argv, " ") != "claude --model opus" || strings.Join(a.Argv, " ") != "claude --model opus" {
		t.Errorf("default argv: node %q, session %q", st[0].Argv, a.Argv)
	}
	if st[1].Argv[0] != `C:\tools\claude.EXE` || b.Profile != "claude-max" {
		t.Errorf("given argv: %q %+v", st[1].Argv, b)
	}
}

// TestLendRefreshingConcurrent: two concurrent starts on a pool of two
// refreshing logins get different credentials, in pool order; a third
// finds none free and, not waiting, is told so at once.
func TestLendRefreshingConcurrent(t *testing.T) {
	ctx := context.Background()
	n := &lendNode{}
	s := lendServer(t, newCredEnv(t), n, time.Second)
	addSub(t, s, "chatgpt-a", "openai", "opencode")
	addSub(t, s, "chatgpt-b", "openai", "opencode")
	addProfile(t, s, "oc", core.SurfaceOpencode, []string{"opencode"}, "chatgpt-a", "chatgpt-b")

	var wg sync.WaitGroup
	got := make([]core.Session, 2)
	errs := make([]error, 2)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], errs[i] = s.StartSession(ctx, profileReq("oc"))
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	creds := map[string]core.SessionID{got[0].Credential: got[0].ID, got[1].Credential: got[1].ID}
	if len(creds) != 2 || creds["chatgpt-a"].IsZero() || creds["chatgpt-b"].IsZero() {
		t.Fatalf("lent %q and %q", got[0].Credential, got[1].Credential)
	}
	for _, sess := range listAll(t, s) {
		if creds[sess.Credential] != sess.ID {
			t.Errorf("record of %s names %q", sess.ID, sess.Credential)
		}
	}
	// In pool order: the first start, sequentially, gets the first.
	endSession(t, s, creds["chatgpt-a"])
	third, err := s.StartSession(ctx, profileReq("oc"))
	if err != nil || third.Credential != "chatgpt-a" {
		t.Fatalf("after the first ended: %+v %v", third, err)
	}
	r := profileReq("oc")
	_, err = s.StartSession(ctx, r)
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Details[core.DetailCredentialBusy] != "true" ||
		ce.Details[core.DetailPool] != "chatgpt-a, chatgpt-b" || ce.Details[core.DetailWait] != "1s" ||
		reasonOf(err) != "profile_rejected" {
		t.Fatalf("busy: %v %+v", err, ce)
	}
	if len(listAll(t, s)) != 3 {
		t.Errorf("a busy start left a row")
	}
}

// TestLendNonRefreshingShared: a token that is not refreshed serves two
// concurrent sessions.
func TestLendNonRefreshingShared(t *testing.T) {
	ctx := context.Background()
	s := lendServer(t, newCredEnv(t), &lendNode{}, time.Second)
	addSub(t, s, "claude-a", "anthropic", "claude")
	addProfile(t, s, "claude-max", core.SurfaceClaudeCode, []string{"claude"}, "claude-a")
	var wg sync.WaitGroup
	got := make([]core.Session, 2)
	errs := make([]error, 2)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], errs[i] = s.StartSession(ctx, profileReq("claude-max"))
		}()
	}
	wg.Wait()
	for i := range got {
		if errs[i] != nil || got[i].Credential != "claude-a" || got[i].State != core.SessionRunning {
			t.Errorf("start %d: %+v %v", i, got[i], errs[i])
		}
	}
}

// TestLendWaits: a second start on a pool of one refreshing login waits and
// starts when the first session ends; with nothing ending it fails after
// the wait naming the pool, with no row.
func TestLendWaits(t *testing.T) {
	ctx := context.Background()
	s := lendServer(t, newCredEnv(t), &lendNode{}, time.Minute)
	addSub(t, s, "chatgpt", "openai", "opencode")
	addProfile(t, s, "oc", core.SurfaceOpencode, []string{"opencode"}, "chatgpt")
	first, err := s.StartSession(ctx, profileReq("oc"))
	if err != nil {
		t.Fatal(err)
	}
	type res struct {
		sess core.Session
		err  error
	}
	done := make(chan res, 1)
	r := profileReq("oc")
	r.WaitCredential = true
	go func() {
		sess, err := s.StartSession(ctx, r)
		done <- res{sess, err}
	}()
	select {
	case got := <-done:
		t.Fatalf("started while the login was held: %+v %v", got.sess, got.err)
	case <-time.After(300 * time.Millisecond):
	}
	endSession(t, s, first.ID)
	select {
	case got := <-done:
		if got.err != nil || got.sess.Credential != "chatgpt" {
			t.Fatalf("after the end: %+v %v", got.sess, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting start did not start after the first session ended")
	}

	// Held again; with a one-second wait the next start fails.
	s.opts.LendWait = time.Second
	before := len(listAll(t, s))
	t0 := time.Now()
	_, err = s.StartSession(ctx, r)
	if !errors.Is(err, core.NewError(core.CodeUnavailable, "")) || reasonOf(err) != "profile_rejected" ||
		!strings.Contains(err.Error(), `profile "oc"'s pool (chatgpt) came free within 1s`) {
		t.Fatalf("timed out wait: %v", err)
	}
	if d := time.Since(t0); d < time.Second || d > 5*time.Second {
		t.Errorf("waited %s", d)
	}
	if len(listAll(t, s)) != before {
		t.Errorf("a timed-out start left a row")
	}
}

// TestLoanSurvivesRestart: a loan made before a host restart still holds
// its refreshing login after it, until the session ends.
func TestLoanSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	env := newCredEnv(t)
	n := &lendNode{}
	s := lendServer(t, env, n, time.Second)
	addSub(t, s, "chatgpt", "openai", "opencode")
	addProfile(t, s, "oc", core.SurfaceOpencode, []string{"opencode"}, "chatgpt")
	first, err := s.StartSession(ctx, profileReq("oc"))
	if err != nil {
		t.Fatal(err)
	}
	s.st.Close()
	s = lendServer(t, env, n, time.Second)
	if _, err := s.StartSession(ctx, profileReq("oc")); reasonOf(err) != "profile_rejected" {
		t.Fatalf("lent again after a restart: %v", err)
	}
	if got, err := s.GetSession(ctx, first.ID); err != nil || got.Credential != "chatgpt" {
		t.Errorf("after restart: %+v %v", got, err)
	}
	endSession(t, s, first.ID)
	if _, err := s.StartSession(ctx, profileReq("oc")); err != nil {
		t.Fatalf("after the end: %v", err)
	}
}

// TestStopLostEndsLoan: gaia stop on a lost session ends its loan, also
// when its node cannot be reached; a loan ends with a stop the node did.
func TestStopLostEndsLoan(t *testing.T) {
	ctx := context.Background()
	n := &lendNode{}
	s := lendServer(t, newCredEnv(t), n, time.Second)
	addSub(t, s, "chatgpt", "openai", "opencode")
	addProfile(t, s, "oc", core.SurfaceOpencode, []string{"opencode"}, "chatgpt")
	first, err := s.StartSession(ctx, profileReq("oc"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.st.UpdateSessionState(ctx, first.ID, core.SessionLost); err != nil {
		t.Fatal(err)
	}
	n.stopErr = errors.New("connection refused")
	_, err = s.StopSession(ctx, first.ID)
	if err == nil || !strings.Contains(err.Error(), "its credential loan is released") || reasonOf(err) != "node_unavailable" {
		t.Fatalf("stop of a lost session: %v", err)
	}
	if l, ok, err := s.st.SessionLoan(ctx, first.ID); err != nil || !ok || l.EndedAt.IsZero() {
		t.Fatalf("loan %+v %v %v", l, ok, err)
	}
	second, err := s.StartSession(ctx, profileReq("oc"))
	if err != nil {
		t.Fatalf("after the release: %v", err)
	}
	n.stopErr = nil
	if _, err := s.StopSession(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	if l, _, _ := s.st.SessionLoan(ctx, second.ID); l.EndedAt.IsZero() {
		t.Errorf("a stopped session's loan is held: %+v", l)
	}
}

// TestStartWithoutProfileHasNoLoan: a Phase 1 start records no loan and
// shows no credential.
func TestStartWithoutProfileHasNoLoan(t *testing.T) {
	ctx := context.Background()
	s := lendServer(t, newCredEnv(t), &lendNode{}, time.Second)
	sess, err := s.StartSession(ctx, startReq("node-a", "claude"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.st.SessionLoan(ctx, sess.ID); ok || err != nil || sess.Credential != "" {
		t.Errorf("loan %v %v, credential %q", ok, err, sess.Credential)
	}
}
