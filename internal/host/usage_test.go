package host

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
	"github.com/techspeque/gaia/internal/proxy"
)

// endSessionAt reports the session exited at end, as its node would.
func endSessionAt(t *testing.T, s *Server, id core.SessionID, end time.Time) {
	t.Helper()
	code := 0
	if err := s.ReportSession(context.Background(), core.SessionReport{
		SessionID: id, Seq: 9, State: core.SessionExited, ExitCode: &code, EndedAt: &end,
	}); err != nil {
		t.Fatal(err)
	}
}

func usageOf(u core.UsageResponse, name string) (core.CredentialUsage, bool) {
	for _, c := range u.Credentials {
		if c.Credential == name {
			return c, true
		}
	}
	return core.CredentialUsage{}, false
}

// TestUsageSubscriptionsByLoan: two subscriptions of one pool, each lent to
// one session, show one session each with its own running time, a live
// session counted up to now; a window narrows sessions and time.
func TestUsageSubscriptionsByLoan(t *testing.T) {
	ctx := context.Background()
	s := lendServer(t, newCredEnv(t), &lendNode{}, time.Second)
	t0 := time.Now().UTC().Truncate(time.Second)
	var mu sync.Mutex
	now := t0
	s.opts.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	at := func(d time.Duration) { mu.Lock(); now = t0.Add(d); mu.Unlock() }

	addSub(t, s, "chatgpt-a", "openai", "opencode")
	addSub(t, s, "chatgpt-b", "openai", "opencode")
	addProfile(t, s, "oc", core.SurfaceOpencode, []string{"opencode"}, "chatgpt-a", "chatgpt-b")
	first, err := s.StartSession(ctx, profileReq("oc"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.StartSession(ctx, profileReq("oc"))
	if err != nil {
		t.Fatal(err)
	}
	if first.Credential != "chatgpt-a" || second.Credential != "chatgpt-b" {
		t.Fatalf("lent %q and %q", first.Credential, second.Credential)
	}
	endSessionAt(t, s, first.ID, t0.Add(time.Hour))
	at(2 * time.Hour)

	u, err := s.Usage(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if u.Since != nil || !u.Until.Equal(t0.Add(2*time.Hour)) || len(u.Credentials) != 2 {
		t.Fatalf("usage %+v", u)
	}
	for name, want := range map[string]int64{"chatgpt-a": 3600, "chatgpt-b": 7200} {
		c, ok := usageOf(u, name)
		if !ok || c.Sessions != 1 || c.RunningSeconds != want || c.Kind != core.KindSubscription ||
			c.Provider != "openai" || c.Removed || len(c.Models) != 0 || c.Models == nil {
			t.Errorf("%s: %+v, want one session of %ds", name, c, want)
		}
	}

	// The last 30 minutes: the first session ended before them.
	u, err = s.Usage(ctx, 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if u.Since == nil || !u.Since.Equal(t0.Add(90*time.Minute)) || len(u.Credentials) != 1 {
		t.Fatalf("window: %+v", u)
	}
	if c, _ := usageOf(u, "chatgpt-b"); c.Sessions != 1 || c.RunningSeconds != 1800 {
		t.Errorf("window: %+v", c)
	}
}

// fixtureUpstream answers /v1/messages with the Anthropic fixture and
// /v1/chat/completions with the OpenAI stream fixture.
func fixtureUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	read := func(name string) []byte {
		b, err := os.ReadFile("../../testdata/usage/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	msg, stream := read("anthropic-message.json"), read("openai-chat-stream.sse")
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write(stream)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(msg)
	}))
	t.Cleanup(up.Close)
	return up
}

// recorderFunc records usage through f.
type recorderFunc func(context.Context, proxy.UsageEvent)

func (f recorderFunc) RecordUsage(ctx context.Context, e proxy.UsageEvent) { f(ctx, e) }

// TestUsageAPIKeyRecorded: an API-key session's requests through the host
// proxy are recorded with its session and credential, and reported by
// credential name and model; after the credential is removed, by the name
// it had.
func TestUsageAPIKeyRecorded(t *testing.T) {
	ctx := context.Background()
	e := newProxyEnv(t)
	up := fixtureUpstream(t)
	routes, err := proxy.Routes(core.Providers, map[string]string{"anthropic": up.URL, "openai": up.URL})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var seen []proxy.UsageEvent
	e.s.proxy = proxy.New(proxy.Options{Prefix: core.ProxyPrefix, Routes: routes, Auth: e.s, Logger: e.s.log,
		Registrar: e.s.opts.Registrar, Now: e.s.opts.Now,
		Usage: recorderFunc(func(ctx context.Context, ev proxy.UsageEvent) {
			mu.Lock()
			seen = append(seen, ev)
			mu.Unlock()
			e.s.RecordUsage(ctx, ev)
		})})

	sess, tok := e.start(t, "claude-api")
	for range 2 {
		if code, body := e.call(t, e.h, addrA, "/anthropic", "x-api-key", tok); code != http.StatusOK {
			t.Fatalf("%d %s", code, body)
		}
	}
	ocSess, ocTok := e.start(t, "oc-api")
	req := httptest.NewRequest(http.MethodPost, core.ProxyPrefix+"/openai/v1/chat/completions", strings.NewReader(`{}`))
	req.RemoteAddr = addrA
	req.Header.Set("Authorization", "Bearer "+ocTok)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("openai: %d", rec.Code)
	}

	anthKey, err := e.s.st.GetCredentialByName(ctx, "anthropic-key")
	if err != nil {
		t.Fatal(err)
	}
	oaKey, err := e.s.st.GetCredentialByName(ctx, "openai-key")
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(seen) != 3 || seen[0].Session != sess.ID || seen[0].Credential != anthKey.ID ||
		seen[2].Session != ocSess.ID || seen[2].Credential != oaKey.ID {
		t.Errorf("events %+v", seen)
	}
	mu.Unlock()

	u, err := e.s.Usage(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	c, ok := usageOf(u, "anthropic-key")
	want := []core.ModelUsage{{Model: "claude-test-model-1", Requests: 2, TokensIn: 2 * 1545, TokensOut: 2 * 87}}
	if !ok || c.Kind != core.KindAPIKey || c.Provider != "anthropic" || c.Sessions != 1 || c.Removed ||
		len(c.Models) != 1 || c.Models[0] != want[0] || c.CredentialID != anthKey.ID {
		t.Errorf("anthropic-key: %+v", c)
	}
	c, ok = usageOf(u, "openai-key")
	if !ok || len(c.Models) != 1 || c.Models[0] != (core.ModelUsage{Model: "gpt-test-model-2", Requests: 1, TokensIn: 219, TokensOut: 17}) {
		t.Errorf("openai-key: %+v", c)
	}

	// Removed: still reported, by the name it had.
	endSession(t, e.s, sess.ID)
	if _, err := e.s.RemoveProfile(ctx, "claude-api", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.RemoveCredential(ctx, "anthropic-key", "test"); err != nil {
		t.Fatal(err)
	}
	u, err = e.s.Usage(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	c, ok = usageOf(u, "anthropic-key")
	if !ok || !c.Removed || c.Kind != "" || c.Provider != "anthropic" || c.CredentialID != anthKey.ID || len(c.Models) != 1 {
		t.Errorf("removed: %+v", c)
	}
}

// TestUsageHTTP: the socket and an enrolled node get the usage, by name,
// with no backend reference or secret; a bad window is 400; a tailnet peer
// that is no node is refused.
func TestUsageHTTP(t *testing.T) {
	ctx := context.Background()
	e := newProxyEnv(t)
	_, tok := e.start(t, "claude-api")
	if code, _ := e.call(t, e.h, addrA, "/anthropic", "x-api-key", tok); code != http.StatusOK {
		t.Fatal(code)
	}
	ref := map[string]string{}
	for _, name := range []string{"anthropic-key", "openai-key"} {
		c, err := e.s.st.GetCredentialByName(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		// The built-in store keys a secret by the credential's id, which
		// `gaia creds list` shows: only a reference that is more is checked.
		if c.BackendRef != c.ID.String() {
			ref[name] = c.BackendRef
		}
	}
	for _, c := range []struct {
		name   string
		h      http.Handler
		remote string
		path   string
		want   int
	}{
		{"socket", e.s.Handler(), "", core.UsagePath, http.StatusOK},
		{"socket since", e.s.Handler(), "", core.UsagePath + "?since=7d", http.StatusOK},
		{"enrolled node", e.h, addrA, core.UsagePath + "?since=1h", http.StatusOK},
		{"not a node", e.h, addrC, core.UsagePath, http.StatusForbidden},
		{"bad since", e.s.Handler(), "", core.UsagePath + "?since=soon", http.StatusBadRequest},
		{"empty since", e.s.Handler(), "", core.UsagePath + "?since=", http.StatusBadRequest},
		{"negative since", e.s.Handler(), "", core.UsagePath + "?since=-1h", http.StatusBadRequest},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, body := sendWire(t, c.h, c.remote, http.MethodGet, c.path, nil)
			if code != c.want {
				t.Fatalf("%d, want %d: %s", code, c.want, body)
			}
			e.noPlanted(t, "usage answer", body, tok)
			for name, r := range ref {
				if strings.Contains(string(body), r) {
					t.Errorf("the answer holds %s's backend reference", name)
				}
			}
			if strings.Contains(string(body), "backend") {
				t.Errorf("the answer names a backend: %s", body)
			}
			if code != http.StatusOK {
				return
			}
			var u core.UsageResponse
			if err := json.Unmarshal(body, &u); err != nil {
				t.Fatal(err)
			}
			if k, ok := usageOf(u, "anthropic-key"); !ok || len(k.Models) != 1 || k.Models[0].Requests != 1 || k.Models[0].UnknownRequests != 1 {
				t.Errorf("usage %+v", u)
			}
		})
	}
	e.noPlanted(t, "host log", e.env.log.Bytes(), tok)
}
