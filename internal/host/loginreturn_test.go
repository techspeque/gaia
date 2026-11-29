package host

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// The login an opencode client printed at the end of a session, rewritten
// from the one lent: a token inside a JSON value.
const (
	returnedToken = "rt-RETURNED-4b1d-9e77-refreshed"
	returnedLogin = `[{"id":"cred-1","value":{"type":"oauth","refresh":"` + returnedToken + `"}}]`
)

// loginEnv is a host with node-a (the in-process router's node) and
// node-b registered, an opencode subscription "chatgpt" in a profile "oc",
// and its tailnet handler.
type loginEnv struct {
	env  *credEnv
	s    *Server
	n    *lendNode
	tail http.Handler
}

func newLoginEnv(t *testing.T) *loginEnv {
	t.Helper()
	e := &loginEnv{env: newCredEnv(t), n: &lendNode{}}
	e.s = lendServer(t, e.env, e.n, time.Minute)
	b := registerReq("node-b")
	b.TailnetIdentity = "nSTABLEB"
	if _, err := e.s.Register(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	a, _ := ParseAllowlist([]string{"tag:gaia"})
	e.s.opts.Allowlist = a
	e.tail = e.s.TailnetHandler(fakeWhoIs{
		addrA: {NodeName: "node-a", Tags: []string{"tag:gaia"}, StableID: "nSTABLEA"},
		addrB: {NodeName: "node-b", Tags: []string{"tag:gaia"}, StableID: "nSTABLEB"},
	})
	addSub(t, e.s, "chatgpt", "openai", "opencode")
	addProfile(t, e.s, "oc", core.SurfaceOpencode, []string{"opencode"}, "chatgpt")
	return e
}

func (e *loginEnv) post(t *testing.T, remote string, id core.SessionID, r core.LoginReturnRequest) (int, []byte) {
	t.Helper()
	return sendWire(t, e.tail, remote, http.MethodPost, core.SessionLoginPath(id), r)
}

func (e *loginEnv) secret(t *testing.T) string {
	t.Helper()
	v, err := e.s.CredentialSecret(context.Background(), "chatgpt")
	if err != nil {
		t.Fatal(err)
	}
	return v.Reveal()
}

func (e *loginEnv) loanLive(t *testing.T, id core.SessionID) bool {
	t.Helper()
	l, ok, err := e.s.st.SessionLoan(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("loan of %s: %v %v", id, ok, err)
	}
	return l.EndedAt.IsZero()
}

func (e *loginEnv) rotations(t *testing.T) []core.CredentialEvent {
	t.Helper()
	l, err := e.s.ListCredentialEvents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []core.CredentialEvent
	for _, ev := range l {
		if ev.Action == core.CredentialRotated {
			out = append(out, ev)
		}
	}
	return out
}

func exported(v string) core.LoginReturnRequest {
	return core.LoginReturnRequest{Exported: true, Secret: core.NewSecretPayload(core.NewSecret(v))}
}

// An opencode start sends the login for a private directory, with no
// variable; a return from another node is refused and changes nothing; a
// changed login from the session's own node is stored, with a rotate event
// naming the node, and only then is the loan ended, which the next session,
// waiting meanwhile, is lent with the returned login. A return sent again
// is refused.
func TestLoginReturnRotatesThenEndsLoan(t *testing.T) {
	ctx := context.Background()
	e := newLoginEnv(t)
	first, err := e.s.StartSession(ctx, profileReq("oc", "opencode", "run", "hi"))
	if err != nil {
		t.Fatal(err)
	}
	st := e.n.starts()
	if len(st) != 1 || st[0].Profile == nil {
		t.Fatalf("starts %+v", st)
	}
	p := st[0].Profile
	if !p.StoreDir || p.SecretVar != "" || p.ConfigDirVar != "" || p.Secret.Secret().Reveal() != plantedCred+"-chatgpt" || st[0].Validate() != nil {
		t.Fatalf("opencode profile sent %+v", p)
	}

	type res struct {
		sess core.Session
		err  error
	}
	done := make(chan res, 1)
	go func() {
		r := profileReq("oc", "opencode", "run", "again")
		r.WaitCredential = true
		sess, err := e.s.StartSession(ctx, r)
		done <- res{sess, err}
	}()
	select {
	case got := <-done:
		t.Fatalf("the next session started before the return: %+v %v", got.sess, got.err)
	case <-time.After(300 * time.Millisecond):
	}

	// From node-b, not the session's node.
	if code, body := e.post(t, addrB, first.ID, exported(returnedLogin)); code != http.StatusForbidden {
		t.Fatalf("return from another node: %d %s", code, body)
	}
	if e.secret(t) != plantedCred+"-chatgpt" || !e.loanLive(t, first.ID) || len(e.rotations(t)) != 0 {
		t.Fatal("a refused return changed something")
	}

	code, body := e.post(t, addrA, first.ID, exported(returnedLogin))
	if code != http.StatusOK {
		t.Fatalf("return: %d %s", code, body)
	}
	var got core.LoginReturnResponse
	if err := json.Unmarshal(body, &got); err != nil || !got.Rotated {
		t.Fatalf("answer %s %v", body, err)
	}
	if e.secret(t) != returnedLogin {
		t.Error("the returned login was not stored")
	}
	if e.loanLive(t, first.ID) {
		t.Error("the loan is held after the return")
	}
	if r := e.rotations(t); len(r) != 1 || r[0].Machine != "node-a" || r[0].Credential != "chatgpt" {
		t.Errorf("rotate events %+v", r)
	}
	select {
	case got := <-done:
		if got.err != nil || got.sess.Credential != "chatgpt" {
			t.Fatalf("the waiting start: %+v %v", got.sess, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting start did not start after the return")
	}
	st = e.n.starts()
	if len(st) != 2 || st[1].Profile.Secret.Secret().Reveal() != returnedLogin {
		t.Fatal("the next session was not lent the returned login")
	}

	// Sent again, the loan ended: refused, nothing changes.
	if code, body := e.post(t, addrA, first.ID, exported(returnedLogin+"x")); code != http.StatusForbidden {
		t.Errorf("a second return: %d %s", code, body)
	}
	if e.secret(t) != returnedLogin {
		t.Error("a refused return changed the login")
	}
	for _, path := range []string{core.SessionsPath, core.CredentialsPath, core.CredentialEventsPath} {
		code, body := send(t, e.s.Handler(), "", http.MethodGet, path, nil)
		if code != http.StatusOK || strings.Contains(string(body), returnedToken) {
			t.Errorf("GET %s: %d %s", path, code, body)
		}
	}
	noPlanted(t, "host log", e.env.log.Bytes(), returnedToken)
}

// A login equal to the one held is kept without a rotation; a failed
// export keeps the login; either way the loan ends. The in-process node
// returns through the same checks.
func TestLoginReturnKeepsUnchanged(t *testing.T) {
	ctx := context.Background()
	e := newLoginEnv(t)
	for i, r := range []core.LoginReturnRequest{exported(plantedCred + "-chatgpt"), {}} {
		sess, err := e.s.StartSession(ctx, profileReq("oc"))
		if err != nil {
			t.Fatal(err)
		}
		var rotated bool
		if i == 0 {
			code, body := e.post(t, addrA, sess.ID, r)
			if code != http.StatusOK || !strings.Contains(string(body), `"rotated":false`) {
				t.Fatalf("equal login: %d %s", code, body)
			}
		} else {
			res, err := e.s.ReturnLogin(ctx, sess.ID, r)
			if err != nil {
				t.Fatalf("in-process return of a failed export: %v", err)
			}
			rotated = res.Rotated
		}
		if rotated || e.secret(t) != plantedCred+"-chatgpt" || len(e.rotations(t)) != 0 {
			t.Errorf("return %d changed the login", i)
		}
		if e.loanLive(t, sess.ID) {
			t.Errorf("return %d left the loan held", i)
		}
	}
}

// A return for a session not lent a login its client refreshes, for an
// unknown session, or over the socket, is refused and changes nothing.
func TestLoginReturnRefused(t *testing.T) {
	ctx := context.Background()
	e := newLoginEnv(t)
	addSub(t, e.s, "claude-a", "anthropic", "claude")
	addProfile(t, e.s, "claude-max", core.SurfaceClaudeCode, []string{"claude"}, "claude-a")
	claude, err := e.s.StartSession(ctx, profileReq("claude-max"))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := e.s.StartSession(ctx, startReq("node-a", "opencode", "run", "x"))
	if err != nil {
		t.Fatal(err)
	}
	oc, err := e.s.StartSession(ctx, profileReq("oc"))
	if err != nil {
		t.Fatal(err)
	}
	var unknown [16]byte
	unknown[0] = 0x42
	for name, id := range map[string]core.SessionID{
		"a claude-code subscription": claude.ID,
		"no profile":                 plain.ID,
		"an unknown session":         core.NewSessionID(unknown),
	} {
		if code, body := e.post(t, addrA, id, exported(returnedLogin)); code != http.StatusForbidden {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	if code, _ := sendWire(t, e.s.Handler(), "", http.MethodPost, core.SessionLoginPath(oc.ID), exported(returnedLogin)); code != http.StatusNotFound {
		t.Errorf("return on the socket: %d", code)
	}
	if code, body := e.post(t, addrA, oc.ID, core.LoginReturnRequest{Exported: true}); code != http.StatusBadRequest {
		t.Errorf("exported without a login: %d %s", code, body)
	}
	if !e.loanLive(t, claude.ID) || !e.loanLive(t, oc.ID) || e.secret(t) != plantedCred+"-chatgpt" || len(e.rotations(t)) != 0 {
		t.Error("a refused return changed something")
	}
	v, _ := e.s.CredentialSecret(ctx, "claude-a")
	if v.Reveal() != plantedCred+"-claude-a" {
		t.Error("the claude credential changed")
	}
	noPlanted(t, "host log", e.env.log.Bytes(), returnedToken)
}
