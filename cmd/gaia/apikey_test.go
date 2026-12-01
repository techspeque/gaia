package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
	"github.com/techspeque/gaia/internal/creds"
	"github.com/techspeque/gaia/internal/host"
	"github.com/techspeque/gaia/internal/logging"
	"github.com/techspeque/gaia/internal/node"
	"github.com/techspeque/gaia/internal/proxy"
	"github.com/techspeque/gaia/internal/store"
	"github.com/techspeque/gaia/internal/tty"
)

// plantedAPIKey is the Anthropic key the tests store on the host: only the
// provider's upstream may see it.
const plantedAPIKey = "sk-ant-api03-PLANTED-e2e-forwarder-7f3a"

// The API-key path end to end (plan §2.8), composed in-process with the
// wiring `gaia host --node` and `gaia node` use (openSessions,
// host.Server.LocalProxyFor, node.HostUpstream), since the proxy's
// upstream can be set only in code. Sessions run under this binary's
// `gaia supervise` and the fake agent copied as `claude`.

// providerUpstream stands in for the provider: it records the key and
// bearer each request carried and answers {"ok":true}.
type providerUpstream struct {
	*httptest.Server
	mu   sync.Mutex
	seen []http.Header
}

func newProviderUpstream(t *testing.T) *providerUpstream {
	t.Helper()
	u := &providerUpstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		u.mu.Lock()
		u.seen = append(u.seen, r.Header.Clone())
		u.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *providerUpstream) headers() []http.Header {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]http.Header(nil), u.seen...)
}

// recordingSessions passes starts to a node's sessions and keeps each
// start request, so the test learns the session token the host sent.
type recordingSessions struct {
	host.NodeSessions
	mu     sync.Mutex
	starts []core.NodeStartRequest
}

func (r *recordingSessions) StartSession(ctx context.Context, req core.NodeStartRequest) (core.NodeSession, error) {
	r.mu.Lock()
	r.starts = append(r.starts, req)
	r.mu.Unlock()
	return r.NodeSessions.StartSession(ctx, req)
}

func (r *recordingSessions) token(t *testing.T) string {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.starts) != 1 || r.starts[0].Profile == nil || r.starts[0].Profile.Secret.Empty() {
		t.Fatalf("start requests %+v", r.starts)
	}
	return r.starts[0].Profile.Secret.Secret().Reveal()
}

// swappableSessions is a host.NodeRouter to one node whose sessions the
// test replaces when it restarts the node's daemon.
type swappableSessions struct {
	mu sync.Mutex
	ns host.NodeSessions
}

func (s *swappableSessions) set(ns host.NodeSessions) { s.mu.Lock(); s.ns = ns; s.mu.Unlock() }

func (s *swappableSessions) Route(core.Node) (host.NodeSessions, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ns, nil
}

// apiKeyHostEnv is a host with an Anthropic key, profile claude-api over
// it, and its proxy's anthropic route at the provider upstream.
type apiKeyHostEnv struct {
	state string
	srv   *host.Server
	red   *logging.Redactor
	log   *lockedBuffer
	up    *providerUpstream
}

func newAPIKeyHost(t *testing.T, nodes host.NodeRouter) *apiKeyHostEnv {
	t.Helper()
	ctx := context.Background()
	base := shortState(t)
	e := &apiKeyHostEnv{state: filepath.Join(filepath.Dir(base), "h"), red: &logging.Redactor{}, log: &lockedBuffer{},
		up: newProviderUpstream(t)}
	st, err := store.Open(ctx, e.state)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	vault, err := creds.OpenBuiltin(st, e.red)
	if err != nil {
		t.Fatal(err)
	}
	routes, err := proxy.Routes(core.Providers, map[string]string{"anthropic": e.up.URL})
	if err != nil {
		t.Fatal(err)
	}
	allow, _ := host.ParseAllowlist([]string{"tag:gaia"})
	e.srv = host.New(st, host.Options{Version: version, Name: "gaia-host", Credentials: vault, Registrar: e.red,
		KeyFile: creds.KeyFile{Path: filepath.Join(filepath.Dir(base), "config", "gaia", "store.key"), StateDir: e.state},
		Logger:  logging.New(e.log, e.red), Allowlist: allow, Nodes: nodes, ProxyRoutes: routes,
		HeartbeatInterval: time.Hour})
	if _, err := e.srv.AddCredential(ctx, core.AddCredentialRequest{Name: "anthropic-key", Kind: core.KindAPIKey,
		Provider: "anthropic", Secret: core.NewSecretPayload(core.NewSecret(plantedAPIKey))}, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.srv.AddProfile(ctx, core.AddProfileRequest{Name: "claude-api", Surface: core.SurfaceClaudeCode,
		Pool: []string{"anthropic-key"}}, "test"); err != nil {
		t.Fatal(err)
	}
	return e
}

// fakeClaude is the fake agent copied as `claude`.
func fakeClaude(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(fakeAgent(t))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(p, b, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func waitHostState(t *testing.T, srv *host.Server, id core.SessionID, ok func(core.SessionState) bool, what string) {
	t.Helper()
	waitFor(t, 30*time.Second, what, func() bool {
		s, err := srv.GetSession(context.Background(), id)
		return err == nil && ok(s.State)
	})
}

func scrollback(t *testing.T, l *node.LocalSessions, id core.SessionID) string {
	t.Helper()
	var b bytes.Buffer
	if err := l.SessionLogs(context.Background(), id, 0, false, &b); err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(b.String(), "\r\n", "\n") // an interactive session's terminal
}

// noForwarderListener fails if the node's kept forwarder port answers.
func noForwarderListener(t *testing.T, addr string, when string) {
	t.Helper()
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		_ = c.Close()
		t.Errorf("a forwarder listener on %s %s", addr, when)
	}
}

// TestAPIKeyLocalEndToEnd: in local-only mode (`gaia host --node`) a
// session of an API-key profile reaches the provider through the node's
// forwarder and the host's in-process proxy: the provider sees the key,
// never the token; the session sees a 127.0.0.1 base URL and the token,
// redacted in its scrollback, and none of the daemon's provider
// variables; neither is in a file under the state directory; the
// forwarder listens only while the session lives.
func TestAPIKeyLocalEndToEnd(t *testing.T) {
	skipIfNoDaemon(t)
	t.Setenv(runMainEnv, "1") // the supervisor is this binary's `gaia supervise`
	t.Setenv("ANTHROPIC_API_KEY", "daemon-anthropic-key")
	t.Setenv("ANTHROPIC_BASE_URL", "http://daemon.invalid")
	ctx := context.Background()
	router := &sessionRouter{}
	e := newAPIKeyHost(t, router)
	mgr, local, fwd, err := openSessions(ctx, e.state, "gaia-host", e.srv, nil, e.red,
		e.srv.LocalProxyFor(node.LocalIdentity), logging.New(e.log, e.red))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fwd.Close)
	t.Cleanup(mgr.Close)
	rec := &recordingSessions{NodeSessions: local}
	router.local = rec
	mctx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	go mgr.Run(mctx)
	if _, err := e.srv.Register(ctx, node.LocalRequest("gaia-host", "", version)); err != nil {
		t.Fatal(err)
	}
	if fwd.Addr() != nil {
		t.Fatal("a forwarder listener before any API-key session")
	}

	sess, err := e.srv.StartSession(ctx, core.StartSessionRequest{Node: "gaia-host", Profile: "claude-api",
		Mode: core.SessionHeadless, Argv: []string{fakeClaude(t), "-p", "say ok", "env:ANTHROPIC_BASE_URL",
			"env:ANTHROPIC_AUTH_TOKEN", "env:ANTHROPIC_API_KEY", "sleep:300ms"}})
	if err != nil {
		t.Fatalf("start: %v\n%s", err, e.log.String())
	}
	addr := fwd.Addr()
	if addr == nil {
		t.Fatal("no forwarder listener while the session runs")
	}
	if a := addr.(*net.TCPAddr); !a.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Errorf("the forwarder listens on %s", addr)
	}
	token := rec.token(t)
	waitHostState(t, e.srv, sess.ID, func(s core.SessionState) bool { return s == core.SessionExited }, "the session to exit")
	out := scrollback(t, local, sess.ID)
	for _, want := range []string{
		`call=200 {"ok":true}` + "\n", "ANTHROPIC_BASE_URL=http://" + addr.String() + "/anthropic\n",
		"ANTHROPIC_AUTH_TOKEN=" + core.Redacted + "\n", "ANTHROPIC_API_KEY unset\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	for _, bad := range []string{token, plantedAPIKey, "daemon-"} {
		if strings.Contains(out, bad) {
			t.Errorf("the scrollback holds %q", bad)
		}
	}
	hs := e.up.headers()
	if len(hs) != 1 || hs[0].Get("x-api-key") != plantedAPIKey || strings.Contains(hs[0].Get("Authorization"), token) {
		t.Errorf("the provider saw %v", hs)
	}
	waitFor(t, 10*time.Second, "the forwarder to close", func() bool { return fwd.Addr() == nil })
	noForwarderListener(t, addr.String(), "after the session ended")
	if hits := filesHolding(t, []string{token, plantedAPIKey}, e.state); len(hits) > 0 {
		t.Errorf("files under the state directory hold the token or key: %v", hits)
	}
	if fi, err := os.Stat(filepath.Join(e.state, "forwarder.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the kept port: %v %v", fi, err)
	}
	if s := e.log.String(); strings.Contains(s, token) || strings.Contains(s, plantedAPIKey) {
		t.Error("the log holds the token or key")
	}
}

// tlsHost serves the host's tailnet handler over TLS on a fixed 127.0.0.1
// address, so it can stop and come back on the same one.
type tlsHost struct {
	h    http.Handler
	addr string
	srv  *httptest.Server
}

func (h *tlsHost) start(t *testing.T) {
	t.Helper()
	addr := h.addr
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("the host's address: %v", err)
	}
	h.srv = httptest.NewUnstartedServer(h.h)
	h.srv.Listener = ln
	h.srv.StartTLS()
	h.addr = ln.Addr().String()
}

// TestAPIKeyTailnetEndToEnd: a node on the tailnet (its host reached over
// TLS through TailnetHandler, as a registered node) runs an API-key
// session whose requests go through its forwarder to the host's proxy and
// on to the provider with the key. The node daemon (manager and
// forwarder) closed and opened again mid-session, the session's next
// request succeeds on the same base URL; with the host stopped the
// forwarder answers 503 with its short plain body, and once the host
// returns the next request succeeds with no daemon restart. The token and
// key are in no file under the node's state directory, and no listener is
// left once the session ends.
func TestAPIKeyTailnetEndToEnd(t *testing.T) {
	skipIfNoDaemon(t)
	t.Setenv(runMainEnv, "1")
	ctx := context.Background()
	router := &swappableSessions{}
	e := newAPIKeyHost(t, router)
	th := &tlsHost{h: e.srv.TailnetHandler(anyPeer{NodeName: "gaia-node1", Tags: []string{"tag:gaia"}, StableID: "nNODE1"})}
	th.start(t)
	t.Cleanup(func() { th.srv.Close() })
	hostURL, _ := url.Parse(th.srv.URL)
	transport := th.srv.Client().Transport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: node.DialTimeout}).DialContext
	hostClient := &node.Client{HTTP: &http.Client{Transport: transport, Timeout: 10 * time.Second}, BaseURL: hostURL.String()}
	if _, err := hostClient.Register(ctx, node.Request("gaia-node1", version)); err != nil {
		t.Fatal(err)
	}

	nodeState := filepath.Join(filepath.Dir(shortState(t)), "n")
	nodeRed := &logging.Redactor{}
	nodeLog := &lockedBuffer{}
	nlog := logging.New(nodeLog, nodeRed)
	var mgr *node.Manager
	var fwd *node.Forwarder
	var local *node.LocalSessions
	var cancelRun context.CancelFunc
	rec := &recordingSessions{}
	open := func() {
		t.Helper()
		var err error
		mgr, local, fwd, err = openSessions(ctx, nodeState, "gaia-node1", hostClient, nil, nodeRed,
			node.HostUpstream(hostURL, transport, nlog), nlog)
		if err != nil {
			t.Fatal(err)
		}
		rec.mu.Lock()
		rec.NodeSessions = local
		rec.mu.Unlock()
		router.set(rec)
		var rctx context.Context
		rctx, cancelRun = context.WithCancel(ctx)
		go mgr.Run(rctx)
	}
	closeDaemon := func() {
		cancelRun()
		mgr.Close()
		fwd.Close()
	}
	open()
	t.Cleanup(func() { closeDaemon() })
	if fwd.Addr() != nil {
		t.Fatal("a forwarder listener before any API-key session")
	}

	call := "call:ANTHROPIC_BASE_URL:ANTHROPIC_AUTH_TOKEN:/v1/messages"
	sess, err := e.srv.StartSession(ctx, core.StartSessionRequest{Node: "gaia-node1", Profile: "claude-api",
		Mode: core.SessionInteractive, Argv: []string{fakeClaude(t), "-p", "say ok", "env:ANTHROPIC_BASE_URL",
			"env:ANTHROPIC_AUTH_TOKEN", "echo", call, "echo", call, "echo", call, "exit:0"}})
	if err != nil {
		t.Fatalf("start: %v\nhost:\n%s\nnode:\n%s", err, e.log.String(), nodeLog.String())
	}
	token := rec.token(t)
	addr := fwd.Addr().String()
	calls := func(n int) string {
		t.Helper()
		var out string
		waitFor(t, 30*time.Second, "the session's requests", func() bool {
			out = scrollback(t, local, sess.ID)
			return strings.Count(out, "call=") >= n
		})
		return out
	}
	next := func() {
		t.Helper()
		term, err := local.AttachSession(ctx, sess.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer func(term tty.Terminal) { _ = term.Close() }(term)
		if err := term.Input(ctx, []byte("go\n")); err != nil {
			t.Fatal(err)
		}
	}
	ok := `call=200 {"ok":true}` + "\n"

	// The first request, through the forwarder and the host.
	calls(1)
	var out string
	waitFor(t, 10*time.Second, "the session's environment", func() bool {
		out = scrollback(t, local, sess.ID)
		return strings.Contains(out, "ANTHROPIC_AUTH_TOKEN=")
	})
	if strings.Count(out, ok) != 1 || !strings.Contains(out, "ANTHROPIC_BASE_URL=http://"+addr+"/anthropic\n") ||
		!strings.Contains(out, "ANTHROPIC_AUTH_TOKEN="+core.Redacted+"\n") {
		t.Fatalf("first request:\n%s\nnode log:\n%s", out, nodeLog.String())
	}

	// The node daemon restarts mid-session: the same base URL works.
	closeDaemon()
	noForwarderListener(t, addr, "while the node daemon is down")
	open()
	if got := fwd.Addr(); got == nil || got.String() != addr {
		t.Fatalf("after the restart the forwarder listens on %v, want %s", got, addr)
	}
	next()
	if out = calls(2); strings.Count(out, ok) != 2 {
		t.Fatalf("after the node restart:\n%s", out)
	}

	// The host stops: 503 with the short plain body, promptly.
	th.srv.Close()
	start := time.Now()
	next()
	out = calls(3)
	if !strings.Contains(out, "call=503 "+strings.TrimSpace(node.HostDownMessage)+"\n") {
		t.Fatalf("host down:\n%s", out)
	}
	if took := time.Since(start); took > node.DialTimeout+10*time.Second {
		t.Errorf("the host-down answer took %s", took)
	}

	// The host returns on its address: the next request succeeds.
	th.start(t)
	next()
	if out = calls(4); strings.Count(out, ok) != 3 {
		t.Fatalf("host back:\n%s", out)
	}
	waitHostState(t, e.srv, sess.ID, func(s core.SessionState) bool { return s == core.SessionExited }, "the session to exit")
	waitFor(t, 10*time.Second, "the forwarder to close", func() bool { return fwd.Addr() == nil })
	noForwarderListener(t, addr, "after the session ended")

	for _, h := range e.up.headers() {
		if h.Get("x-api-key") != plantedAPIKey || strings.Contains(h.Get("Authorization"), token) {
			t.Errorf("the provider saw %v", h)
		}
	}
	if n := len(e.up.headers()); n != 3 {
		t.Errorf("the provider saw %d requests, want 3", n)
	}
	if strings.Contains(out, token) || strings.Contains(out, plantedAPIKey) {
		t.Error("the scrollback holds the token or key")
	}
	if hits := filesHolding(t, []string{token, plantedAPIKey}, nodeState); len(hits) > 0 {
		t.Errorf("files under the node's state directory hold the token or key: %v", hits)
	}
	if hits := filesHolding(t, []string{token, plantedAPIKey}, e.state); len(hits) > 0 {
		t.Errorf("files under the host's state directory hold the token or key: %v", hits)
	}
	for what, s := range map[string]string{"node log": nodeLog.String(), "host log": e.log.String()} {
		if strings.Contains(s, token) || strings.Contains(s, plantedAPIKey) {
			t.Errorf("the %s holds the token or key", what)
		}
	}
}
