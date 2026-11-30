package proxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

const (
	plantedKey   = "sk-PLANTED-proxy-key-0ddba11"
	plantedToken = TokenPrefix + "PLANTEDtokenPLANTEDtokenPLANTEDtokenPLANTED"
)

// fakeAuth lets plantedToken through on provider with plantedKey, or
// answers err.
type fakeAuth struct {
	provider string
	err      error
}

func (a fakeAuth) Authorize(_ *http.Request, tok core.Secret, provider string) (Grant, error) {
	if a.err != nil {
		return Grant{}, a.err
	}
	if tok.Reveal() != plantedToken {
		return Grant{}, core.NewError(core.CodeUnauthorized, "unknown token")
	}
	if provider != a.provider {
		return Grant{}, core.NewError(core.CodeForbidden, "another route")
	}
	return Grant{Key: core.NewSecret(plantedKey), Session: testSession, Credential: testCredential}, nil
}

// The session and credential fakeAuth grants.
var (
	testSession    = core.NewSessionID([16]byte{1, 2, 3})
	testCredential = core.NewCredentialID([16]byte{4, 5, 6})
)

// upstream records every request it gets. legs is the timeline of the
// test case's requests through it (legs_test.go).
type upstream struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []recorded
	legs *legs
}

type recorded struct {
	method, path, rawPath, query, host string
	header                             http.Header
	body                               []byte
}

func newUpstream(t *testing.T, h http.HandlerFunc) *upstream {
	t.Helper()
	u := &upstream{legs: newLegs()}
	u.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.reqs = append(u.reqs, recorded{r.Method, r.URL.Path, r.URL.RawPath, r.URL.RawQuery, r.Host, r.Header.Clone(), b})
		u.mu.Unlock()
		u.legs.addf("upstream handler started for %s from %s", r.Method, r.RemoteAddr)
		w := &legWriter{ResponseWriter: rw}
		defer func() {
			u.legs.addf("upstream handler for %s returned: wrote %d bytes, write error %v", r.RemoteAddr, w.n, w.err)
		}()
		if h != nil {
			h(w, r)
			return
		}
		w.Header().Set("X-Upstream", "yes")
		_, _ = w.Write([]byte("upstream answer"))
	}))
	u.Config.ConnState = connStates(u.legs, "upstream")
	u.Start()
	t.Cleanup(u.Close)
	return u
}

// downUpstream is an upstream that is down: it closes every connection
// without answering. It keeps its port for the whole test. A closed
// server's port is free again, and with packages tested in parallel
// another test process's server can take it, answer the request (with the
// planted key in it) and get a request it never expected (fix-0006).
func downUpstream(t *testing.T) *upstream {
	t.Helper()
	return newUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		c, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			panic(http.ErrAbortHandler) // closes the connection all the same
		}
		_ = c.Close()
	})
}

func (u *upstream) got() []recorded {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]recorded(nil), u.reqs...)
}

func provider(name string) core.Provider {
	p, ok := core.LookupProvider(name)
	if !ok {
		panic(name)
	}
	return p
}

// serve builds a proxy over providers, every one at up, with auth, and a
// log buffer.
func serve(t *testing.T, up *upstream, auth Authorizer, providers ...core.Provider) (http.Handler, *bytes.Buffer) {
	t.Helper()
	return serveWith(t, up, auth, nil, providers...)
}

// serveWith is serve with usage recorded to rec, when not nil.
func serveWith(t *testing.T, up *upstream, auth Authorizer, rec UsageRecorder, providers ...core.Provider) (*Proxy, *bytes.Buffer) {
	t.Helper()
	over := map[string]string{}
	for _, p := range providers {
		over[p.Name] = up.URL + strings.TrimPrefix(p.Upstream, "https://"+hostOf(p.Upstream))
	}
	routes, err := Routes(providers, over)
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	p := New(Options{Prefix: core.ProxyPrefix, Routes: routes, Auth: auth, Usage: rec,
		Logger: slog.New(slog.NewJSONHandler(&log, nil))})
	traceLegs(p, up)
	return p, &log
}

func hostOf(u string) string {
	u = strings.TrimPrefix(u, "https://")
	h, _, _ := strings.Cut(u, "/")
	return h
}

func noSecret(t *testing.T, where string, b []byte) {
	t.Helper()
	for _, v := range []string{plantedKey, plantedToken} {
		if bytes.Contains(b, []byte(v)) {
			t.Errorf("%s holds a planted secret: %s", where, b)
		}
	}
}

// TestHeaderSwap: for Anthropic and OpenAI the upstream gets the key in
// the provider's own header, never the token, and every other header and
// the body as sent.
func TestHeaderSwap(t *testing.T) {
	body := append([]byte(`{"model":"m","stream":false}`), 0, 0xff, '\r', '\n', 0x80)
	for _, c := range []struct {
		provider, tokenHeader, tokenValue, keyHeader, keyValue string
	}{
		{"anthropic", "x-api-key", plantedToken, "X-Api-Key", plantedKey},
		{"anthropic", "Authorization", "Bearer " + plantedToken, "X-Api-Key", plantedKey},
		{"openai", "Authorization", "Bearer " + plantedToken, "Authorization", "Bearer " + plantedKey},
		{"openai", "x-api-key", plantedToken, "Authorization", "Bearer " + plantedKey},
	} {
		t.Run(c.provider+"/"+c.tokenHeader, func(t *testing.T) {
			up := newUpstream(t, nil)
			p := provider(c.provider)
			h, log := serve(t, up, fakeAuth{provider: c.provider}, p)
			req := httptest.NewRequest(http.MethodPost, core.ProxyPrefix+p.Route+"/v1/messages?beta=true&x=a%20b", bytes.NewReader(body))
			req.Header.Set(c.tokenHeader, c.tokenValue)
			req.Header.Set("Anthropic-Version", "2023-06-01")
			req.Header.Set("Anthropic-Beta", "a,b")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept-Encoding", "gzip, br")
			req.Header.Set("User-Agent", "claude-cli/2.1")
			req.Header.Add("X-Custom", "one")
			req.Header.Add("X-Custom", "two")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK || rec.Body.String() != "upstream answer" || rec.Header().Get("X-Upstream") != "yes" {
				t.Fatalf("answer %d %q %v", rec.Code, rec.Body, rec.Header())
			}
			got := up.got()
			if len(got) != 1 {
				t.Fatalf("upstream got %d requests", len(got))
			}
			r := got[0]
			if r.method != http.MethodPost || r.path != "/v1/messages" || r.query != "beta=true&x=a%20b" {
				t.Errorf("upstream saw %s %s ?%s", r.method, r.path, r.query)
			}
			if r.host != strings.TrimPrefix(up.URL, "http://") {
				t.Errorf("upstream Host %q, want %q", r.host, up.URL)
			}
			if !bytes.Equal(r.body, body) {
				t.Errorf("body %q, want %q", r.body, body)
			}
			if v := r.header.Values(c.keyHeader); len(v) != 1 || v[0] != c.keyValue {
				t.Errorf("%s = %q, want %q", c.keyHeader, v, c.keyValue)
			}
			other := "Authorization"
			if c.keyHeader == "Authorization" {
				other = "X-Api-Key"
			}
			if v := r.header.Values(other); len(v) != 0 {
				t.Errorf("%s left in: %q", other, v)
			}
			for k, want := range map[string][]string{
				"Anthropic-Version": {"2023-06-01"}, "Anthropic-Beta": {"a,b"}, "Content-Type": {"application/json"},
				"Accept-Encoding": {"gzip, br"}, "User-Agent": {"claude-cli/2.1"}, "X-Custom": {"one", "two"},
			} {
				if v := r.header.Values(k); strings.Join(v, "|") != strings.Join(want, "|") {
					t.Errorf("%s = %q, want %q", k, v, want)
				}
			}
			for k, vs := range r.header {
				for _, v := range vs {
					if strings.Contains(v, plantedToken) {
						t.Errorf("the token reached the upstream in %s", k)
					}
				}
			}
			noSecret(t, "proxy log", log.Bytes())
		})
	}
}

// TestRowAddedInTest: a row made here, with its own route, base URL path
// and header, is served by the same code.
func TestRowAddedInTest(t *testing.T) {
	up := newUpstream(t, nil)
	row := core.Provider{Name: "acme", Route: "/acme", Upstream: up.URL + "/base/v2/", KeyHeader: "X-Acme-Key", KeyPrefix: "Key "}
	routes, err := Routes([]core.Provider{row}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := New(Options{Prefix: core.ProxyPrefix, Routes: routes, Auth: fakeAuth{provider: "acme"}})
	req := httptest.NewRequest(http.MethodGet, core.ProxyPrefix+"/acme/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer "+plantedToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("answer %d %s", rec.Code, rec.Body)
	}
	got := up.got()
	if len(got) != 1 || got[0].path != "/base/v2/chat/completions" || got[0].header.Get("X-Acme-Key") != "Key "+plantedKey ||
		got[0].header.Get("Authorization") != "" {
		t.Errorf("upstream got %+v", got)
	}
}

func TestRoutes(t *testing.T) {
	def := DefaultRoutes()
	if len(def) != len(core.Providers) {
		t.Fatalf("default routes %d, providers %d", len(def), len(core.Providers))
	}
	for i, r := range def {
		if r.Upstream.String() != core.Providers[i].Upstream {
			t.Errorf("route %s upstream %s", r.Provider.Name, r.Upstream)
		}
	}
	r, err := Routes(core.Providers, map[string]string{"openai": "http://127.0.0.1:9/gw"})
	if err != nil {
		t.Fatal(err)
	}
	if r[1].Upstream.String() != "http://127.0.0.1:9/gw" || r[0].Upstream.String() != core.Providers[0].Upstream {
		t.Errorf("override: %s, %s", r[1].Upstream, r[0].Upstream)
	}
	ok := core.Provider{Name: "x", Route: "/x", Upstream: "https://x.example", KeyHeader: "X-Key"}
	for name, ps := range map[string][]core.Provider{
		"no slash":      {{Name: "x", Route: "x", Upstream: ok.Upstream, KeyHeader: "K"}},
		"two segments":  {{Name: "x", Route: "/x/y", Upstream: ok.Upstream, KeyHeader: "K"}},
		"dot dot":       {{Name: "x", Route: "/..", Upstream: ok.Upstream, KeyHeader: "K"}},
		"escape":        {{Name: "x", Route: "/x%2f", Upstream: ok.Upstream, KeyHeader: "K"}},
		"no header":     {{Name: "x", Route: "/x", Upstream: ok.Upstream}},
		"ftp":           {{Name: "x", Route: "/x", Upstream: "ftp://x.example", KeyHeader: "K"}},
		"relative":      {{Name: "x", Route: "/x", Upstream: "/x", KeyHeader: "K"}},
		"user info":     {{Name: "x", Route: "/x", Upstream: "https://u:p@x.example", KeyHeader: "K"}},
		"query":         {{Name: "x", Route: "/x", Upstream: "https://x.example/?k=v", KeyHeader: "K"}},
		"route twice":   {ok, {Name: "y", Route: "/x", Upstream: ok.Upstream, KeyHeader: "K"}},
		"name twice":    {ok, {Name: "x", Route: "/y", Upstream: ok.Upstream, KeyHeader: "K"}},
		"bad base":      {{Name: "x", Route: "/x", Upstream: "https://x.example/%zz", KeyHeader: "K"}},
		"empty route":   {{Name: "x", Route: "/", Upstream: ok.Upstream, KeyHeader: "K"}},
		"bad override ": {ok},
	} {
		over := map[string]string(nil)
		if name == "bad override " {
			over = map[string]string{"x": "not a url"}
		}
		if _, err := Routes(ps, over); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestStreamsEventByEvent: the client reads each event before the
// upstream sends the next, with usage capture off and on (plan §2.9).
func TestStreamsEventByEvent(t *testing.T) {
	t.Run("capture off", func(t *testing.T) { streamsEventByEvent(t, nil) })
	rec := &usageLog{}
	t.Run("capture on", func(t *testing.T) { streamsEventByEvent(t, rec) })
	rec.wait(t, 1)
}

func streamsEventByEvent(t *testing.T, rec UsageRecorder) {
	next := make(chan struct{})
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		rc := http.NewResponseController(w)
		for i := range 3 {
			_, _ = io.WriteString(w, "event: e\ndata: "+string(rune('0'+i))+"\n\n")
			_ = rc.Flush()
			select {
			case <-next:
			case <-time.After(5 * time.Second):
				return
			}
		}
	})
	h, _ := serveWith(t, up, fakeAuth{provider: "anthropic"}, rec, provider("anthropic"))
	front := httptest.NewServer(h)
	defer front.Close()
	req, _ := http.NewRequest(http.MethodPost, front.URL+core.ProxyPrefix+"/anthropic/v1/messages", strings.NewReader(`{"stream":true}`))
	req.Header.Set("x-api-key", plantedToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	br := bufio.NewReader(res.Body)
	for i := range 3 {
		done := make(chan string, 1)
		go func() {
			var ev strings.Builder
			for {
				line, err := br.ReadString('\n')
				ev.WriteString(line)
				if err != nil || line == "\n" {
					done <- ev.String()
					return
				}
			}
		}()
		select {
		case ev := <-done:
			if want := "event: e\ndata: " + string(rune('0'+i)) + "\n\n"; ev != want {
				t.Fatalf("event %d: %q, want %q", i, ev, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("event %d did not arrive before the upstream sent the next", i)
		}
		next <- struct{}{}
	}
}

// TestRefusedReachNoUpstream: a request without a usable token, or that
// the authorizer refuses, is answered by the proxy alone.
func TestRefusedReachNoUpstream(t *testing.T) {
	up := newUpstream(t, nil)
	cases := []struct {
		name   string
		auth   Authorizer
		header map[string]string
		path   string
		want   int
	}{
		{"no token", fakeAuth{provider: "anthropic"}, nil, "/anthropic/v1/messages", 401},
		{"empty bearer", fakeAuth{provider: "anthropic"}, map[string]string{"Authorization": "Bearer "}, "/anthropic/v1/messages", 401},
		{"basic auth", fakeAuth{provider: "anthropic"}, map[string]string{"Authorization": "Basic " + plantedToken}, "/anthropic/v1/messages", 401},
		{"two tokens", fakeAuth{provider: "anthropic"}, map[string]string{"x-api-key": plantedToken, "Authorization": "Bearer " + plantedToken + "x"}, "/anthropic/v1/messages", 401},
		{"unknown token", fakeAuth{provider: "anthropic"}, map[string]string{"x-api-key": plantedToken + "x"}, "/anthropic/v1/messages", 401},
		{"other route", fakeAuth{provider: "openai"}, map[string]string{"x-api-key": plantedToken}, "/anthropic/v1/messages", 403},
		{"store locked", fakeAuth{err: core.NewError(core.CodeUnavailable, "locked")}, map[string]string{"x-api-key": plantedToken}, "/anthropic/v1/messages", 503},
		{"internal", fakeAuth{err: io.ErrUnexpectedEOF}, map[string]string{"x-api-key": plantedToken}, "/anthropic/v1/messages", 500},
		{"empty key", emptyKey{}, map[string]string{"x-api-key": plantedToken}, "/anthropic/v1/messages", 503},
		{"unknown route", fakeAuth{provider: "anthropic"}, map[string]string{"x-api-key": plantedToken}, "/nope/v1/messages", 404},
		{"no route", fakeAuth{provider: "anthropic"}, map[string]string{"x-api-key": plantedToken}, "/", 400},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h, log := serve(t, up, c.auth, provider("anthropic"), provider("openai"))
			req := httptest.NewRequest(http.MethodPost, core.ProxyPrefix+c.path, strings.NewReader("{}"))
			for k, v := range c.header {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Errorf("status %d, want %d: %s", rec.Code, c.want, rec.Body)
			}
			noSecret(t, "error body", rec.Body.Bytes())
			noSecret(t, "proxy log", log.Bytes())
		})
	}
	if n := len(up.got()); n != 0 {
		t.Errorf("the upstream got %d refused requests", n)
	}
}

// TestRefusalLogLevel: a request with no credential header at all, as
// Claude Code's HEAD /api/hello, is refused at INFO; one carrying a wrong,
// foreign or malformed token is refused at WARN.
func TestRefusalLogLevel(t *testing.T) {
	up := newUpstream(t, nil)
	for _, c := range []struct {
		name   string
		header map[string]string
		level  string
	}{
		{"no credential header", nil, "INFO"},
		{"unknown token", map[string]string{"x-api-key": plantedToken + "x"}, "WARN"},
		{"basic auth", map[string]string{"Authorization": "Basic " + plantedToken}, "WARN"},
		{"empty bearer", map[string]string{"Authorization": "Bearer "}, "WARN"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, log := serve(t, up, fakeAuth{provider: "anthropic"}, provider("anthropic"))
			req := httptest.NewRequest(http.MethodHead, core.ProxyPrefix+"/anthropic/api/hello", nil)
			for k, v := range c.header {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("status %d, want 401", rec.Code)
			}
			var line struct {
				Level string `json:"level"`
				Msg   string `json:"msg"`
			}
			if err := json.Unmarshal(log.Bytes(), &line); err != nil || line.Msg != "proxy request refused" || line.Level != c.level {
				t.Errorf("log %q (%v), want one refusal at %s", log.String(), err, c.level)
			}
		})
	}
}

type emptyKey struct{}

func (emptyKey) Authorize(*http.Request, core.Secret, string) (Grant, error) {
	return Grant{}, nil
}

// TestPathCannotLeaveRoute: dot segments, empty segments and encoded
// separators are refused before any upstream is called; the paths that
// stay inside are joined under the route's base path.
func TestPathCannotLeaveRoute(t *testing.T) {
	up := newUpstream(t, nil)
	h, _ := serve(t, up, fakeAuth{provider: "openrouter"}, provider("openrouter"), provider("openai"))
	for _, p := range []string{
		"/openrouter/../openai/v1/x", "/openrouter/./v1", "/openrouter/v1/..", "/openrouter/%2e%2e/x",
		"/openrouter/%2E%2e/x", "/openrouter%2f..%2fopenai/v1", "/openrouter/v1%2F..%2F..%2Fx", "/openrouter/v1%5c..",
		"/openrouter//v1", "//openrouter/v1", "/openrouter/v1\\..\\x",
	} {
		u, err := url.ParseRequestURI(core.ProxyPrefix + p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		req := &http.Request{Method: http.MethodGet, URL: u, Header: http.Header{}, Body: http.NoBody}
		req.Header.Set("x-api-key", plantedToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest && rec.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 400 or 404", p, rec.Code)
		}
	}
	if n := len(up.got()); n != 0 {
		t.Fatalf("an escaping path reached the upstream: %+v", up.got())
	}
	for p, want := range map[string]string{
		"/openrouter":                     "/api",
		"/openrouter/":                    "/api/",
		"/openrouter/v1/chat/completions": "/api/v1/chat/completions",
		"/openrouter/v1/a%20b":            "/api/v1/a b",
	} {
		req := httptest.NewRequest(http.MethodGet, core.ProxyPrefix+p, nil)
		req.Header.Set("x-api-key", plantedToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		got := up.got()
		if rec.Code != http.StatusOK || len(got) == 0 || got[len(got)-1].path != want {
			t.Errorf("%s: status %d, upstream path %+v, want %s", p, rec.Code, got, want)
		}
	}
}

// TestUpstreamDown: 502 with a fixed message; neither the key nor the
// token is in the body or the log.
func TestUpstreamDown(t *testing.T) {
	up := downUpstream(t)
	h, log := serve(t, up, fakeAuth{provider: "anthropic"}, provider("anthropic"))
	req := httptest.NewRequest(http.MethodPost, core.ProxyPrefix+"/anthropic/v1/messages", strings.NewReader("{}"))
	req.Header.Set("x-api-key", plantedToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Errorf("status %d, want 502: %s", rec.Code, rec.Body)
	}
	noSecret(t, "error body", rec.Body.Bytes())
	noSecret(t, "proxy log", log.Bytes())
	if !strings.Contains(log.String(), "proxy upstream failed") {
		t.Errorf("log %s lacks the failure", log)
	}
}

// TestRegistersTokenAndKey: both are registered before use.
func TestRegistersTokenAndKey(t *testing.T) {
	up := newUpstream(t, nil)
	routes, _ := Routes([]core.Provider{provider("anthropic")}, map[string]string{"anthropic": up.URL})
	reg := &registrar{}
	h := New(Options{Prefix: core.ProxyPrefix, Routes: routes, Auth: fakeAuth{provider: "anthropic"}, Registrar: reg})
	req := httptest.NewRequest(http.MethodPost, core.ProxyPrefix+"/anthropic/v1/messages", nil)
	req.Header.Set("x-api-key", plantedToken)
	h.ServeHTTP(httptest.NewRecorder(), req)
	if strings.Join(reg.got, ",") != plantedToken+","+plantedKey {
		t.Errorf("registered %d values, want the token and the key", len(reg.got))
	}
}

type registrar struct{ got []string }

func (r *registrar) Register(s core.Secret) { r.got = append(r.got, s.Reveal()) }
