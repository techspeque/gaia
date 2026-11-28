package host

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
	"github.com/techspeque/gaia/internal/tty"
)

// A subscription start sends the lent secret, with the injection's
// variables and the profile's env template, to argv[0] claude only; the
// secret is in no API response and no log line.
func TestProfileStartSendsSubscription(t *testing.T) {
	ctx := context.Background()
	env := newCredEnv(t)
	n := &lendNode{}
	s := lendServer(t, env, n, time.Second)
	addSub(t, s, "claude-a", "anthropic", "claude")
	if _, err := s.AddProfile(ctx, core.AddProfileRequest{Name: "claude-max", Surface: core.SurfaceClaudeCode,
		Pool: []string{"claude-a"}, Env: map[string]string{"DISABLE_AUTOUPDATER": "1"}}, "test"); err != nil {
		t.Fatal(err)
	}
	code, body := send(t, s.Handler(), "", http.MethodPost, core.SessionsPath, profileReq("claude-max", "/opt/bin/claude", "-p", "hi"))
	if code != http.StatusOK {
		t.Fatalf("start: %d %s", code, body)
	}
	noPlanted(t, "start response", body)
	starts := n.starts()
	if len(starts) != 1 || starts[0].Profile == nil {
		t.Fatalf("node starts %+v", starts)
	}
	p := starts[0].Profile
	if p.Surface != core.SurfaceClaudeCode || p.Client != "claude" || p.SecretVar != "CLAUDE_CODE_OAUTH_TOKEN" ||
		p.ConfigDirVar != "CLAUDE_CONFIG_DIR" || p.Env["DISABLE_AUTOUPDATER"] != "1" {
		t.Errorf("profile %+v", p)
	}
	if got := p.Secret.Secret().Reveal(); got != plantedCred+"-claude-a" {
		t.Errorf("secret sent is not the lent credential's")
	}
	if err := starts[0].Validate(); err != nil {
		t.Errorf("the request sent does not validate: %v", err)
	}
	for _, path := range []string{core.SessionsPath, core.SessionPath(starts[0].ID), core.CredentialsPath, core.ProfilesPath} {
		code, body := send(t, s.Handler(), "", http.MethodGet, path, nil)
		if code != http.StatusOK {
			t.Errorf("GET %s: %d %s", path, code, body)
		}
		noPlanted(t, path, body)
	}
	noPlanted(t, "host log", env.log.Bytes())

	// Another argv[0] with the same profile never reaches the node.
	_, err := s.StartSession(ctx, profileReq("claude-max", "/opt/bin/claude-wrapper", "-p", "hi"))
	if reasonOf(err) != "profile_rejected" {
		t.Errorf("another argv[0]: %v", err)
	}
	if len(n.starts()) != 1 {
		t.Errorf("a refused start reached the node")
	}
}

// An API-key profile sends a profile without a secret.
func TestProfileStartAPIKeySendsNoSecret(t *testing.T) {
	ctx := context.Background()
	env := newCredEnv(t)
	n := &lendNode{}
	s := lendServer(t, env, n, time.Second)
	if _, err := s.AddCredential(ctx, addReq("anthropic-key", plantedCred), "test"); err != nil {
		t.Fatal(err)
	}
	addProfile(t, s, "claude-api", core.SurfaceClaudeCode, nil, "anthropic-key")
	if _, err := s.StartSession(ctx, profileReq("claude-api", "claude")); err != nil {
		t.Fatal(err)
	}
	starts := n.starts()
	if len(starts) != 1 || starts[0].Profile == nil {
		t.Fatalf("node starts %+v", starts)
	}
	p := starts[0].Profile
	if !p.Secret.Empty() || p.SecretVar != "" || p.Client != "claude" {
		t.Errorf("API-key profile sent %+v", p)
	}
	b, _ := starts[0].MarshalWire()
	noPlanted(t, "API-key start request", b)
	noPlanted(t, "host log", env.log.Bytes())
}

// A start without a profile sends no profile, as before.
func TestStartWithoutProfileSendsNone(t *testing.T) {
	env := newCredEnv(t)
	n := &lendNode{}
	s := lendServer(t, env, n, time.Second)
	if _, err := s.StartSession(context.Background(), startReq("node-a", "claude", "-p", "hi")); err != nil {
		t.Fatal(err)
	}
	if st := n.starts(); len(st) != 1 || st[0].Profile != nil {
		t.Errorf("starts %+v", st)
	}
}

// A profile start on a node registered at API v1 is version_mismatch
// before anything is lent or recorded; a start without a profile on it
// runs.
func TestProfileStartRefusedOnV1Node(t *testing.T) {
	ctx := context.Background()
	env := newCredEnv(t)
	n := &lendNode{}
	s := lendServer(t, env, n, time.Second)
	old := registerReq("node-old")
	old.TailnetIdentity, old.APIVersion = "nSTABLEOLD", 1
	if _, err := s.Register(ctx, old); err != nil {
		t.Fatalf("a v1 node registers: %v", err)
	}
	addSub(t, s, "claude-a", "anthropic", "claude")
	addProfile(t, s, "claude-max", core.SurfaceClaudeCode, nil, "claude-a")
	req := profileReq("claude-max", "claude")
	req.Node = "node-old"
	_, err := s.StartSession(ctx, req)
	wantRejected(t, s, err, core.CodeVersionMismatch, "version_mismatch", "node-old", "API v1", "API v2")
	if len(n.starts()) != 0 {
		t.Error("the v1 node was asked to start a profile session")
	}
	sess, err := s.StartSession(ctx, startReq("node-old", "claude"))
	if err != nil || sess.State != core.SessionRunning {
		t.Fatalf("start without a profile on a v1 node: %+v %v", sess, err)
	}
	if st := n.starts(); len(st) != 1 || st[0].Profile != nil {
		t.Errorf("starts %+v", st)
	}
	// The credential was never lent: a profile start on node-a takes it.
	if _, err := s.StartSession(ctx, profileReq("claude-max", "claude")); err != nil {
		t.Errorf("profile start on a v2 node: %v", err)
	}
}

// refusingNode refuses every start with err.
type refusingNode struct {
	lendNode
	err error
}

func (n *refusingNode) StartSession(_ context.Context, r core.NodeStartRequest) (core.NodeSession, error) {
	n.mu.Lock()
	n.started = append(n.started, r)
	n.mu.Unlock()
	return core.NodeSession{}, n.err
}

func (n *refusingNode) SessionLogs(context.Context, core.SessionID, int64, bool, io.Writer) error {
	return core.NewError(core.CodeUnavailable, "no logs in this test")
}

func (n *refusingNode) AttachSession(context.Context, core.SessionID) (tty.Terminal, error) {
	return nil, core.NewError(core.CodeUnavailable, "no terminal in this test")
}

type refusingRouter struct{ n *refusingNode }

func (r refusingRouter) Route(core.Node) (NodeSessions, error) { return r.n, nil }

// A node's own profile refusal reaches the caller as profile_rejected,
// the session failed and its loan ended.
func TestNodeProfileRefusalIs92(t *testing.T) {
	ctx := context.Background()
	env := newCredEnv(t)
	s := lendServer(t, env, &lendNode{}, time.Second)
	rn := &refusingNode{err: (&core.Error{Code: core.CodeInvalidArgument, Message: "the profile runs claude, not x"}).WithReason(core.ExitProfileRejected)}
	s.opts.Nodes = refusingRouter{rn}
	addSub(t, s, "claude-a", "anthropic", "claude")
	addProfile(t, s, "claude-max", core.SurfaceClaudeCode, nil, "claude-a")
	_, err := s.StartSession(ctx, profileReq("claude-max", "claude"))
	if reasonOf(err) != "profile_rejected" {
		t.Fatalf("node refusal: %v (reason %q)", err, reasonOf(err))
	}
	if strings.Contains(err.Error(), plantedCred) {
		t.Error("the error holds the secret")
	}
	l := listAll(t, s)
	if len(l) != 1 || l[0].State != core.SessionFailed {
		t.Fatalf("sessions %+v, want one failed", l)
	}
	if loan, ok, err := s.st.SessionLoan(ctx, l[0].ID); err != nil || !ok || loan.EndedAt.IsZero() {
		t.Errorf("loan %+v %v %v, want ended", loan, ok, err)
	}
	noPlanted(t, "host log", env.log.Bytes())
}
