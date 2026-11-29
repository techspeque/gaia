package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
	"github.com/techspeque/gaia/internal/proxy"
)

// plantedOpenAI is the OpenAI key no response, log or file may hold.
const plantedOpenAI = "sk-proj-PLANTED-0penai-feed"

// addrC is a tailnet peer that is allowlisted but registered as no node.
const addrC = "100.64.0.12:4000"

type proxyUpstream struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []*http.Request
}

func (u *proxyUpstream) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.reqs)
}

func (u *proxyUpstream) last() *http.Request {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.reqs[len(u.reqs)-1]
}

// proxyEnv is a host with node-a and node-b registered on the tailnet, an
// Anthropic and an OpenAI key, a profile for each, and both providers'
// routes pointed at one test upstream.
type proxyEnv struct {
	env *credEnv
	s   *Server
	n   *lendNode
	h   http.Handler
	up  *proxyUpstream
}

func newProxyEnv(t *testing.T) *proxyEnv {
	t.Helper()
	ctx := context.Background()
	e := &proxyEnv{env: newCredEnv(t), n: &lendNode{}}
	e.s = lendServer(t, e.env, e.n, time.Second)
	reqB := registerReq("node-b")
	reqB.TailnetIdentity = "nSTABLEB"
	if _, err := e.s.Register(ctx, reqB); err != nil {
		t.Fatal(err)
	}
	a, err := ParseAllowlist([]string{"tag:gaia"})
	if err != nil {
		t.Fatal(err)
	}
	e.s.opts.Allowlist = a
	e.up = &proxyUpstream{}
	e.up.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		r2 := r.Clone(context.Background())
		r2.Body = io.NopCloser(bytes.NewReader(b))
		e.up.mu.Lock()
		e.up.reqs = append(e.up.reqs, r2)
		e.up.mu.Unlock()
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(e.up.Close)
	routes, err := proxy.Routes(core.Providers, map[string]string{"anthropic": e.up.URL, "openai": e.up.URL})
	if err != nil {
		t.Fatal(err)
	}
	// As New builds it, over the test upstream.
	e.s.proxy = proxy.New(proxy.Options{Prefix: core.ProxyPrefix, Routes: routes, Auth: e.s,
		Logger: e.s.log, Registrar: e.s.opts.Registrar, Usage: e.s, Now: e.s.opts.Now})
	e.h = e.s.TailnetHandler(fakeWhoIs{
		addrA: {NodeName: "node-a", Tags: []string{"tag:gaia"}, StableID: "nSTABLEA"},
		addrB: {NodeName: "node-b", Tags: []string{"tag:gaia"}, StableID: "nSTABLEB"},
		addrC: {NodeName: "node-c", Tags: []string{"tag:gaia"}, StableID: "nSTABLEC"},
	})
	if _, err := e.s.AddCredential(ctx, addReq("anthropic-key", plantedCred), "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.AddCredential(ctx, core.AddCredentialRequest{Name: "openai-key", Kind: core.KindAPIKey,
		Provider: "openai", Secret: core.NewSecretPayload(core.NewSecret(plantedOpenAI))}, "test"); err != nil {
		t.Fatal(err)
	}
	addProfile(t, e.s, "claude-api", core.SurfaceClaudeCode, []string{"claude"}, "anthropic-key")
	addProfile(t, e.s, "oc-api", core.SurfaceOpencode, []string{"opencode"}, "openai-key")
	return e
}

// start starts a session of profile on node-a and returns it with its
// token.
func (e *proxyEnv) start(t *testing.T, profile string) (core.Session, string) {
	t.Helper()
	sess, tok, err := e.s.startSession(context.Background(), profileReq(profile))
	if err != nil {
		t.Fatal(err)
	}
	return sess, tok.Reveal()
}

// call sends a request on route from remote with tok in header.
func (e *proxyEnv) call(t *testing.T, h http.Handler, remote, route, header, tok string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, core.ProxyPrefix+route+"/v1/messages", strings.NewReader(`{"model":"m"}`))
	req.RemoteAddr = remote
	switch header {
	case "x-api-key":
		req.Header.Set("x-api-key", tok)
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set("Anthropic-Version", "2023-06-01")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func (e *proxyEnv) noPlanted(t *testing.T, where string, b []byte, tok string) {
	t.Helper()
	noPlanted(t, where, b, plantedOpenAI, tok)
}

// TestProxyThroughTailnet: a session's token, sent from its node, reaches
// the upstream as the provider's key, for Anthropic and OpenAI.
func TestProxyThroughTailnet(t *testing.T) {
	e := newProxyEnv(t)
	for _, c := range []struct {
		profile, route, header, keyHeader, keyValue string
	}{
		{"claude-api", "/anthropic", "x-api-key", "X-Api-Key", plantedCred},
		{"claude-api", "/anthropic", "bearer", "X-Api-Key", plantedCred},
		{"oc-api", "/openai", "bearer", "Authorization", "Bearer " + plantedOpenAI},
	} {
		sess, tok := e.start(t, c.profile)
		if !proxy.WellFormed(tok) {
			t.Fatalf("%s: token %q not issued", c.profile, tok)
		}
		code, body := e.call(t, e.h, addrA, c.route, c.header, tok)
		if code != http.StatusOK || string(body) != `{"ok":true}` {
			t.Fatalf("%s: %d %s", c.profile, code, body)
		}
		r := e.up.last()
		if got := r.Header.Values(c.keyHeader); len(got) != 1 || got[0] != c.keyValue {
			t.Errorf("%s: upstream %s = %q", c.profile, c.keyHeader, got)
		}
		for k, vs := range r.Header {
			for _, v := range vs {
				if strings.Contains(v, tok) {
					t.Errorf("%s: the token reached the upstream in %s", c.profile, k)
				}
			}
		}
		if r.Header.Get("Anthropic-Version") != "2023-06-01" || r.URL.Path != "/v1/messages" {
			t.Errorf("%s: upstream request %s %v", c.profile, r.URL, r.Header)
		}
		if b, _ := io.ReadAll(r.Body); string(b) != `{"model":"m"}` {
			t.Errorf("%s: upstream body %q", c.profile, b)
		}
		// Only the hash is stored.
		g, err := e.s.st.SessionTokenByHash(context.Background(), proxy.HashToken(tok))
		if err != nil || g.SessionID != sess.ID {
			t.Errorf("%s: stored token %+v %v", c.profile, g, err)
		}
		e.noPlanted(t, "host log", e.env.log.Bytes(), tok)
	}
}

// TestProxyRefusals: a token from another node, from a peer that is no
// node, on another provider's route, unknown or missing is refused, and
// the upstream sees nothing.
func TestProxyRefusals(t *testing.T) {
	e := newProxyEnv(t)
	_, tok := e.start(t, "claude-api")
	other, _ := proxy.NewToken()
	for _, c := range []struct {
		name, remote, route, header, tok string
		want                             int
	}{
		{"other node", addrB, "/anthropic", "x-api-key", tok, http.StatusForbidden},
		{"no node", addrC, "/anthropic", "x-api-key", tok, http.StatusForbidden},
		{"other route", addrA, "/openai", "bearer", tok, http.StatusForbidden},
		{"unknown token", addrA, "/anthropic", "x-api-key", other.Reveal(), http.StatusUnauthorized},
		{"malformed token", addrA, "/anthropic", "x-api-key", "sk-ant-whatever", http.StatusUnauthorized},
		{"no token", addrA, "/anthropic", "", "", http.StatusUnauthorized},
		{"not on the tailnet", "100.64.9.9:1", "/anthropic", "x-api-key", tok, http.StatusForbidden},
	} {
		code, body := e.call(t, e.h, c.remote, c.route, c.header, c.tok)
		if code != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, code, body, c.want)
		}
		e.noPlanted(t, c.name+" body", body, tok)
	}
	if n := e.up.count(); n != 0 {
		t.Errorf("the upstream got %d refused requests", n)
	}
	e.noPlanted(t, "host log", e.env.log.Bytes(), tok)
}

// TestProxyTokenLivesWithSession: once the session ends, is stopped, or is
// stopped while lost and unreachable, its token is refused.
func TestProxyTokenLivesWithSession(t *testing.T) {
	ctx := context.Background()
	e := newProxyEnv(t)
	ended := func(name string, end func(core.Session)) {
		sess, tok := e.start(t, "claude-api")
		if code, body := e.call(t, e.h, addrA, "/anthropic", "x-api-key", tok); code != http.StatusOK {
			t.Fatalf("%s: before: %d %s", name, code, body)
		}
		before := e.up.count()
		end(sess)
		if code, body := e.call(t, e.h, addrA, "/anthropic", "x-api-key", tok); code != http.StatusUnauthorized {
			t.Errorf("%s: after: %d %s, want 401", name, code, body)
		}
		if e.up.count() != before {
			t.Errorf("%s: a refused request reached the upstream", name)
		}
	}
	ended("exited", func(s core.Session) { endSession(t, e.s, s.ID) })
	ended("stopped", func(s core.Session) {
		if _, err := e.s.StopSession(ctx, s.ID); err != nil {
			t.Fatal(err)
		}
	})
	ended("lost and unreachable", func(s core.Session) {
		if err := e.s.st.UpdateSessionState(ctx, s.ID, core.SessionLost); err != nil {
			t.Fatal(err)
		}
		e.n.stopErr = errors.New("connection refused")
		defer func() { e.n.stopErr = nil }()
		if _, err := e.s.StopSession(ctx, s.ID); err == nil {
			t.Fatal("stop of an unreachable lost session succeeded")
		}
	})
}

// TestProxyRemoval: removing the profile of a live session refuses its
// next request; so does removing a credential a live session's token is
// for.
func TestProxyRemoval(t *testing.T) {
	ctx := context.Background()
	e := newProxyEnv(t)
	_, tok := e.start(t, "claude-api")
	if _, err := e.s.RemoveProfile(ctx, "claude-api", "test"); err != nil {
		t.Fatal(err)
	}
	if code, body := e.call(t, e.h, addrA, "/anthropic", "x-api-key", tok); code != http.StatusUnauthorized {
		t.Errorf("after the profile's removal: %d %s", code, body)
	}
	if _, err := e.s.RemoveCredential(ctx, "anthropic-key", "test"); err != nil {
		t.Fatal(err)
	}
	if code, body := e.call(t, e.h, addrA, "/anthropic", "x-api-key", tok); code != http.StatusUnauthorized {
		t.Errorf("after the credential's removal: %d %s", code, body)
	}

	// A token for a credential no pool names, on a live session: the
	// credential's removal alone refuses the next request.
	if _, err := e.s.AddCredential(ctx, addReq("loose-key", plantedCred+"-loose"), "test"); err != nil {
		t.Fatal(err)
	}
	sess, err := e.s.StartSession(ctx, startReq("node-a", "claude"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := e.s.st.GetCredentialByName(ctx, "loose-key")
	if err != nil {
		t.Fatal(err)
	}
	loose, err := e.s.issueSessionToken(ctx, sess.ID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if code, body := e.call(t, e.h, addrA, "/anthropic", "x-api-key", loose.Reveal()); code != http.StatusOK {
		t.Fatalf("loose token: %d %s", code, body)
	}
	if _, err := e.s.RemoveCredential(ctx, "loose-key", "test"); err != nil {
		t.Fatal(err)
	}
	if code, body := e.call(t, e.h, addrA, "/anthropic", "x-api-key", loose.Reveal()); code != http.StatusUnauthorized {
		t.Errorf("after the loose credential's removal: %d %s", code, body)
	}
	e.noPlanted(t, "host log", e.env.log.Bytes(), tok)
}

// removingRegistrar removes a profile when a session token is registered,
// between the loan and the token's insert (f-040), and keeps the token.
type removingRegistrar struct {
	core.SecretRegistrar
	remove func()
	tok    string
}

func (r *removingRegistrar) Register(v core.Secret) {
	r.SecretRegistrar.Register(v)
	if r.tok == "" && proxy.WellFormed(v.Reveal()) {
		r.tok = v.Reveal()
		r.remove()
	}
}

// TestProxyRemovalDuringIssue: a profile removed after a session's loan
// but before its token is stored leaves no token that authorizes: the start
// fails and the token is refused (f-040).
func TestProxyRemovalDuringIssue(t *testing.T) {
	ctx := context.Background()
	e := newProxyEnv(t)
	reg := &removingRegistrar{SecretRegistrar: e.s.opts.Registrar}
	reg.remove = func() {
		if _, err := e.s.RemoveProfile(ctx, "claude-api", "test"); err != nil {
			t.Error(err)
		}
	}
	e.s.opts.Registrar = reg
	if _, _, err := e.s.startSession(ctx, profileReq("claude-api")); err == nil {
		t.Error("a start whose profile was removed during token issue succeeded")
	}
	if reg.tok == "" {
		t.Fatal("no token was issued")
	}
	if code, body := e.call(t, e.h, addrA, "/anthropic", "x-api-key", reg.tok); code != http.StatusUnauthorized {
		t.Errorf("token issued across the profile's removal: %d %s", code, body)
	}
	if n := e.up.count(); n != 0 {
		t.Errorf("the upstream got %d requests", n)
	}
	e.noPlanted(t, "host log", e.env.log.Bytes(), reg.tok)
}

// TestProxySubscriptionHasNoToken: a subscription loan issues no token.
func TestProxySubscriptionHasNoToken(t *testing.T) {
	e := newProxyEnv(t)
	addSub(t, e.s, "claude-sub", "anthropic", "claude")
	addProfile(t, e.s, "claude-max", core.SurfaceClaudeCode, []string{"claude"}, "claude-sub")
	_, tok := e.start(t, "claude-max")
	if tok != "" {
		t.Errorf("a subscription session was issued a token")
	}
}

// TestProxyLockedStore: with the store locked the key cannot be read: 503
// and no upstream call.
func TestProxyLockedStore(t *testing.T) {
	ctx := context.Background()
	e := newProxyEnv(t)
	_, tok := e.start(t, "claude-api")
	if _, err := e.s.SetPassphrase(ctx, core.NewSecret("correct horse battery")); err != nil {
		t.Fatal(err)
	}
	e.s.opts.Credentials.Lock()
	code, body := e.call(t, e.h, addrA, "/anthropic", "x-api-key", tok)
	if code != http.StatusServiceUnavailable || !strings.Contains(string(body), "locked") {
		t.Errorf("locked store: %d %s", code, body)
	}
	if e.up.count() != 0 {
		t.Error("the upstream was called with the store locked")
	}
}

// TestLocalProxy: the host's own node reaches the proxy in-process; the
// same token from the handler for another node is refused.
func TestLocalProxy(t *testing.T) {
	ctx := context.Background()
	e := newProxyEnv(t)
	sess, tok := e.start(t, "claude-api")
	if code, body := e.call(t, e.s.LocalProxy(sess.NodeID), "", "/anthropic", "x-api-key", tok); code != http.StatusOK {
		t.Fatalf("in-process: %d %s", code, body)
	}
	nodes, err := e.s.st.ListNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if n.ID == sess.NodeID {
			continue
		}
		if code, _ := e.call(t, e.s.LocalProxy(n.ID), "", "/anthropic", "x-api-key", tok); code != http.StatusForbidden {
			t.Errorf("in-process for %s: %d, want 403", n.Name, code)
		}
	}
}

// TestLocalProxyFor: the handler for a tailnet identity serves the node
// registered with it, looked up per request; another identity, or one no
// node has, is refused.
func TestLocalProxyFor(t *testing.T) {
	e := newProxyEnv(t)
	sess, tok := e.start(t, "claude-api")
	h := e.s.LocalProxyFor("nSTABLEA") // node-a, the session's node
	if code, body := e.call(t, h, "", "/anthropic", "bearer", tok); code != http.StatusOK {
		t.Fatalf("in-process for node-a: %d %s", code, body)
	}
	if got := e.up.last().Header.Get("x-api-key"); got != plantedCred {
		t.Errorf("upstream key %q, want the planted key", got)
	}
	if code, _ := e.call(t, e.s.LocalProxyFor("nSTABLEB"), "", "/anthropic", "bearer", tok); code != http.StatusForbidden {
		t.Errorf("for node-b: %d, want 403", code)
	}
	unknown := e.s.LocalProxyFor("nSTABLE-NONE")
	if code, _ := e.call(t, unknown, "", "/anthropic", "bearer", tok); code != http.StatusForbidden {
		t.Errorf("for an unregistered identity: %d, want 403", code)
	}
	// Made before the node registers, it serves the node once it has.
	late := e.s.LocalProxyFor("nSTABLELATE")
	req := registerReq("node-late")
	req.TailnetIdentity = "nSTABLELATE"
	if _, err := e.s.Register(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if code, _ := e.call(t, late, "", "/anthropic", "bearer", tok); code != http.StatusForbidden {
		t.Errorf("node-late with node-a's token: %d, want 403", code)
	}
	sr := profileReq("claude-api")
	sr.Node = "node-late"
	lateSess, lateTok, err := e.s.startSession(context.Background(), sr)
	if err != nil {
		t.Fatal(err)
	}
	if code, body := e.call(t, late, "", "/anthropic", "bearer", lateTok.Reveal()); code != http.StatusOK {
		t.Errorf("node-late's own session: %d %s", code, body)
	}
	if lateSess.NodeID == sess.NodeID {
		t.Error("both sessions on one node")
	}
}

// TestProxyNotOnSocketOrAPI: the socket handler has no proxy, and no API
// pattern of either mux is under the proxy prefix; the proxy is not under
// /api/v1 on the tailnet.
func TestProxyNotOnSocketOrAPI(t *testing.T) {
	e := newProxyEnv(t)
	_, tok := e.start(t, "claude-api")
	if code, body := e.call(t, e.s.Handler(), "", "/anthropic", "x-api-key", tok); code != http.StatusNotFound {
		t.Errorf("socket: %d %s, want 404", code, body)
	}
	req := httptest.NewRequest(http.MethodPost, core.APIPrefix+core.ProxyPrefix+"/anthropic/v1/messages", nil)
	req.RemoteAddr = addrA
	req.Header.Set("x-api-key", tok)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("under /api/v1: %d", rec.Code)
	}
	for _, socket := range []bool{true, false} {
		for _, p := range e.s.patterns(socket).list {
			if _, rest, ok := strings.Cut(p, " "); ok {
				p = rest
			}
			if strings.HasPrefix(p, core.ProxyPrefix) {
				t.Errorf("API pattern %q is under the proxy prefix", p)
			}
		}
	}
	if e.up.count() != 0 {
		t.Error("the upstream was reached")
	}
}

// TestProxyUpstreamDown: the key and token are in no log line or error
// body when the upstream fails.
func TestProxyUpstreamDown(t *testing.T) {
	e := newProxyEnv(t)
	_, tok := e.start(t, "claude-api")
	e.up.Close()
	code, body := e.call(t, e.h, addrA, "/anthropic", "x-api-key", tok)
	if code != http.StatusBadGateway {
		t.Errorf("upstream down: %d %s", code, body)
	}
	e.noPlanted(t, "error body", body, tok)
	e.noPlanted(t, "host log", e.env.log.Bytes(), tok)
	// Nor in any API answer about the session.
	for _, p := range []string{core.SessionsPath, core.CredentialsPath, core.ProfilesPath} {
		code, body := send(t, e.s.Handler(), "", http.MethodGet, p, nil)
		if code != http.StatusOK {
			t.Errorf("GET %s: %d", p, code)
		}
		e.noPlanted(t, "GET "+p, body, tok)
	}
	var l core.ListSessionsResponse
	_, body = send(t, e.s.Handler(), "", http.MethodGet, core.SessionsPath, nil)
	if err := json.Unmarshal(body, &l); err != nil || len(l.Sessions) != 1 {
		t.Errorf("sessions %s", body)
	}
}
