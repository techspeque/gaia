package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// Route is one provider row as the proxy serves it: requests under
// Provider.Route go to Upstream, the base URL under which the provider's
// own paths live, with the key in Provider.KeyHeader (ADR-0005 rule 1).
type Route struct {
	Provider core.Provider
	Upstream *url.URL
}

// Routes builds a route per provider. A provider whose name upstreams
// holds goes to that base URL instead of its own (ADR-0005 rule 5). A
// base URL that is not absolute http or https, a route that is not one
// plain path segment, a provider with no key header, and a route or
// provider named twice are errors.
func Routes(providers []core.Provider, upstreams map[string]string) ([]Route, error) {
	out := make([]Route, 0, len(providers))
	seenRoute, seenName := map[string]bool{}, map[string]bool{}
	for _, p := range providers {
		name := strings.TrimPrefix(p.Route, "/")
		if !strings.HasPrefix(p.Route, "/") || name == "" || strings.ContainsAny(name, "/\\%?#") || name == "." || name == ".." {
			return nil, fmt.Errorf("provider %q: route %q is not one path segment", p.Name, p.Route)
		}
		if p.KeyHeader == "" {
			return nil, fmt.Errorf("provider %q: no key header", p.Name)
		}
		if seenRoute[name] || seenName[p.Name] {
			return nil, fmt.Errorf("provider %q: route %q or name given twice", p.Name, p.Route)
		}
		seenRoute[name], seenName[p.Name] = true, true
		base := p.Upstream
		if o, ok := upstreams[p.Name]; ok {
			base = o
		}
		u, err := url.Parse(base)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
			u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("provider %q: upstream %q is not an absolute http(s) base URL", p.Name, base)
		}
		out = append(out, Route{Provider: p, Upstream: u})
	}
	return out, nil
}

// DefaultRoutes are the routes of core.Providers at their own upstreams.
func DefaultRoutes() []Route {
	r, err := Routes(core.Providers, nil)
	if err != nil {
		panic(err) // core.Providers is checked by tests
	}
	return r
}

// Grant is what an Authorizer lets a request use: the API key to send,
// and the session and credential the request is made for, which its usage
// event names.
type Grant struct {
	Key        core.Secret
	Session    core.SessionID
	Credential core.CredentialID
}

// Authorizer decides whether a request may use a session token on the
// route of provider, and returns the grant to send it with. A refusal is
// a *core.Error: CodeUnauthorized for a token that is unknown, revoked or
// whose session ended; CodeForbidden for a caller or route the token does
// not cover; CodeUnavailable when the key cannot be read. Its message must
// hold no header value.
type Authorizer interface {
	Authorize(r *http.Request, token core.Secret, provider string) (Grant, error)
}

// Options configures a Proxy.
type Options struct {
	// Prefix is the path the proxy is mounted under, such as
	// core.ProxyPrefix; a request is Prefix + route + the provider's path.
	Prefix string
	// Routes are the provider rows served.
	Routes []Route
	// Auth checks each request's token.
	Auth Authorizer
	// Transport reaches the upstreams. Default: http.DefaultTransport
	// cloned with compression off, so encodings pass unchanged.
	Transport http.RoundTripper
	// Logger receives refusals and upstream failures, never a header
	// value or a body. Default: discard.
	Logger *slog.Logger
	// Registrar takes the token and the key of every request it lets
	// through, before they are used.
	Registrar core.SecretRegistrar
	// Usage records one event per upstream response, read from a copy of
	// the response as it passes (ADR-0005 rule 4). Nil: no capture.
	Usage UsageRecorder
	// Now is the clock of usage events. Default: time.Now.
	Now func() time.Time
}

// Proxy is the pass-through reverse proxy (ADR-0005). It changes only the
// auth header: the session token the client sent is removed and the
// route's key header is set from the key Auth returns. Bodies pass byte
// for byte; streamed responses are flushed as they arrive.
type Proxy struct {
	prefix string
	routes map[string]*route
	auth   Authorizer
	log    *slog.Logger
	reg    core.SecretRegistrar
	usage  UsageRecorder
	now    func() time.Time
	// captured, when set (by tests), sees each capture as it finishes.
	captured func(*capture)
	// wsCaptured, when set (by tests), sees each WebSocket capture as it
	// finishes.
	wsCaptured func(*wsCapture)
	// wsRecording, when set (by tests), sees each WebSocket's recorder as
	// the connection opens.
	wsRecording func(*wsRecorder)
}

type route struct {
	Route
	rp *httputil.ReverseProxy
}

// grantKey is the request-context key of what Rewrite needs.
type grantKey struct{}

type grant struct {
	Grant
	tail string // the escaped path after the route
}

// New returns a Proxy over o.Routes. A later route with the name of an
// earlier one is ignored; Routes refuses that.
func New(o Options) *Proxy {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Transport == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.DisableCompression = true
		o.Transport = t
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	p := &Proxy{prefix: strings.TrimSuffix(o.Prefix, "/"), routes: map[string]*route{}, auth: o.Auth, log: o.Logger,
		reg: o.Registrar, usage: o.Usage, now: o.Now}
	for _, r := range o.Routes {
		name := strings.TrimPrefix(r.Provider.Route, "/")
		if _, dup := p.routes[name]; dup || r.Upstream == nil {
			continue
		}
		rt := &route{Route: r}
		rt.rp = &httputil.ReverseProxy{
			Rewrite:       rt.rewrite,
			Transport:     o.Transport,
			FlushInterval: -1,
			ErrorLog:      slog.NewLogLogger(o.Logger.Handler(), slog.LevelWarn),
			ErrorHandler:  p.upstreamFailed(rt),
		}
		if p.usage != nil {
			rt.rp.ModifyResponse = p.captureUsage(rt)
		}
		p.routes[name] = rt
	}
	return p
}

// ServeHTTP checks the path and the token, then forwards. Every refusal
// is answered without calling an upstream.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.EscapedPath()
	if !strings.HasPrefix(raw, p.prefix+"/") {
		p.refuse(w, r, "", core.NewError(core.CodeNotFound, "no such proxy route"))
		return
	}
	rest := raw[len(p.prefix):] // "/<route>[/<provider path>]"
	if !cleanPath(rest) {
		p.refuse(w, r, "", core.NewError(core.CodeInvalidArgument,
			"the proxy path has a dot segment, an empty segment or an encoded separator"))
		return
	}
	name, tail := rest[1:], ""
	if i := strings.IndexByte(name, '/'); i >= 0 {
		name, tail = name[:i], name[i:]
	}
	rt, ok := p.routes[name]
	if !ok {
		p.refuse(w, r, name, core.NewError(core.CodeNotFound, "no such proxy route"))
		return
	}
	tok, err := tokenOf(r.Header)
	if err != nil {
		if len(r.Header.Values("X-Api-Key")) == 0 && len(r.Header.Values("Authorization")) == 0 {
			// No credential at all: a client's own probe, such as Claude
			// Code's HEAD /api/hello, refused as any other but not a
			// warning. A wrong or foreign token still is.
			p.refuseAt(w, r, name, err, slog.LevelInfo)
			return
		}
		p.refuse(w, r, name, err)
		return
	}
	if p.auth == nil {
		p.refuse(w, r, name, core.NewError(core.CodeUnavailable, "the proxy has no token check"))
		return
	}
	g, err := p.auth.Authorize(r, tok, rt.Provider.Name)
	if err == nil && g.Key.Empty() {
		err = core.NewError(core.CodeUnavailable, "the credential has no key")
	}
	if err != nil {
		p.refuse(w, r, name, err)
		return
	}
	if p.reg != nil {
		p.reg.Register(tok)
		p.reg.Register(g.Key)
	}
	ctx := context.WithValue(r.Context(), grantKey{}, grant{Grant: g, tail: tail})
	rt.rp.ServeHTTP(w, r.WithContext(ctx))
}

// rewrite sends the request to the route's upstream with the key in the
// route's header in place of the session token. Everything else is the
// client's: method, the path after the route, query, headers and body.
func (rt *route) rewrite(pr *httputil.ProxyRequest) {
	g, _ := pr.In.Context().Value(grantKey{}).(grant)
	up := rt.Upstream
	escaped := strings.TrimSuffix(up.EscapedPath(), "/") + g.tail
	if escaped == "" {
		escaped = "/"
	}
	path, err := url.PathUnescape(escaped)
	if err != nil { // cleanPath let only valid escapes through
		path = escaped
	}
	out := pr.Out
	out.URL.Scheme, out.URL.Host = up.Scheme, up.Host
	out.URL.Path, out.URL.RawPath = path, escaped
	out.URL.RawQuery = pr.In.URL.RawQuery
	out.Host = ""
	out.Header.Del("X-Api-Key")
	out.Header.Del("Authorization")
	out.Header.Set(rt.Provider.KeyHeader, rt.Provider.KeyPrefix+g.Key.Reveal())
}

// upstreamFailed answers a request whose upstream could not be reached or
// broke off before answering.
func (p *Proxy) upstreamFailed(rt *route) func(http.ResponseWriter, *http.Request, error) {
	return func(w http.ResponseWriter, r *http.Request, err error) {
		if errors.Is(err, context.Canceled) && r.Context().Err() != nil {
			p.log.Info("proxy request canceled by the client", "route", rt.Provider.Name, "method", r.Method)
			return
		}
		p.log.Warn("proxy upstream failed", "route", rt.Provider.Name, "method", r.Method, "err", err)
		writeError(w, http.StatusBadGateway, core.NewError(core.CodeUnavailable,
			"the upstream of route "+rt.Provider.Route+" did not answer"))
	}
}

// refuse answers err without calling an upstream, logging the refusal as
// a warning.
func (p *Proxy) refuse(w http.ResponseWriter, r *http.Request, route string, err error) {
	p.refuseAt(w, r, route, err, slog.LevelWarn)
}

// refuseAt is refuse, logging the refusal at level.
func (p *Proxy) refuseAt(w http.ResponseWriter, r *http.Request, route string, err error, level slog.Level) {
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Code == core.CodeInternal {
		p.log.Error("proxy token check failed", "route", route, "method", r.Method, "err", err)
		writeError(w, http.StatusInternalServerError, core.NewError(core.CodeInternal, "internal error"))
		return
	}
	p.log.Log(r.Context(), level, "proxy request refused", "route", route, "method", r.Method, "code", string(ce.Code))
	writeError(w, statusFor(ce.Code), &core.Error{Code: ce.Code, Message: ce.Message})
}

// tokenOf returns the session token from x-api-key or a bearer
// Authorization header. None, an Authorization of another scheme, or two
// different values is CodeUnauthorized.
func tokenOf(h http.Header) (core.Secret, error) {
	unauthorized := core.NewError(core.CodeUnauthorized, "a session token is required in x-api-key or Authorization: Bearer")
	var found []string
	found = append(found, h.Values("X-Api-Key")...)
	for _, a := range h.Values("Authorization") {
		scheme, v, ok := strings.Cut(a, " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") {
			return core.Secret{}, unauthorized
		}
		found = append(found, strings.TrimSpace(v))
	}
	if len(found) == 0 || found[0] == "" {
		return core.Secret{}, unauthorized
	}
	for _, v := range found[1:] {
		if v != found[0] {
			return core.Secret{}, core.NewError(core.CodeUnauthorized, "the request carries two different session tokens")
		}
	}
	return core.NewSecret(found[0]), nil
}

// cleanPath reports whether p, an escaped path "/<route>[/…]", stays in
// its route: no empty segment but a trailing one, no "." or ".." segment
// (escaped or not), no backslash and no escaped '/' or '\'.
func cleanPath(p string) bool {
	if len(p) < 2 || p[0] != '/' || strings.Contains(p, `\`) {
		return false
	}
	low := strings.ToLower(p)
	if strings.Contains(low, "%2f") || strings.Contains(low, "%5c") {
		return false
	}
	segs := strings.Split(p[1:], "/")
	for i, s := range segs {
		if s == "" {
			if i == len(segs)-1 && i > 0 {
				continue // a trailing slash
			}
			return false
		}
		u, err := url.PathUnescape(s)
		if err != nil || u == "." || u == ".." {
			return false
		}
	}
	return true
}

// statusFor maps an error code to its HTTP status.
func statusFor(c core.ErrorCode) int {
	switch c {
	case core.CodeInvalidArgument:
		return http.StatusBadRequest
	case core.CodeUnauthorized:
		return http.StatusUnauthorized
	case core.CodeForbidden:
		return http.StatusForbidden
	case core.CodeNotFound:
		return http.StatusNotFound
	case core.CodeUnavailable:
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

func writeError(w http.ResponseWriter, status int, e *core.Error) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(core.ErrorResponse{Error: e})
}
