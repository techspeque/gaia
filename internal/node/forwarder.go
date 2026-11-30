package node

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// The node's forwarder (plan §2.8, OVERVIEW §5 boundary 5). An API-key
// session reaches Gaia only through it: an HTTP server on 127.0.0.1 that
// passes every request on a provider's route to the host's proxy, path
// prefixed with core.ProxyPrefix, and streams the answer back. It reads no
// header and logs none: the session token goes through it to the host,
// which swaps it for the key (ADR-0005 rule 3). The listener exists only
// while an API-key session lives, and keeps its port across daemon
// restarts, so a running session's base URL stays valid (ADR-0008).

// forwarderFile keeps the forwarder's port in the node's state directory.
const forwarderFile = "forwarder.json"

// forwarderLoopback is the one address the forwarder binds.
const forwarderLoopback = "127.0.0.1"

// HostDownMessage is the body of the forwarder's answer while the host
// cannot be reached.
const HostDownMessage = "gaia: the host cannot be reached from this node\n"

// Forwarder is a node's 127.0.0.1 forwarder. Set its fields before the
// first Hold; it is safe for concurrent use after that.
type Forwarder struct {
	// Dir is the node's state directory, where the port is kept
	// (forwarder.json). "" keeps no port.
	Dir string
	// Upstream serves the host's proxy: requests under core.ProxyPrefix.
	// HostUpstream for a node on the tailnet; the host's in-process proxy
	// in local-only mode.
	Upstream http.Handler
	// Listen binds the listener. Default: net.Listen. It is called with
	// network "tcp" and a 127.0.0.1 address only.
	Listen func(network, address string) (net.Listener, error)
	// Logger receives binding and failures. Default: discard.
	Logger *slog.Logger

	mu   sync.Mutex
	live map[core.SessionID]bool
	ln   net.Listener
	srv  *http.Server
	port int
}

// keptPort is the forwarder's port file.
type keptPort struct {
	Port int `json:"port"`
}

func (f *Forwarder) log() *slog.Logger {
	if f.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return f.Logger
}

// Hold adds the session with id to the live API-key sessions and returns
// the forwarder's base URL, http://127.0.0.1:PORT; a route's URL is the
// base and the route (core.Provider.Route). The first hold binds: the
// kept port, else, when no session is live, any free port, which is then
// kept. A hold that cannot bind fails, and adds nothing.
func (f *Forwarder) Hold(id core.SessionID) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ln == nil {
		if err := f.bind(len(f.live) == 0); err != nil {
			return "", err
		}
	}
	if f.live == nil {
		f.live = map[core.SessionID]bool{}
	}
	f.live[id] = true
	return f.base(), nil
}

// Rehold adds the session with id, an API-key session a previous daemon
// started, to the live sessions and binds the kept port, which the
// session's base URL names. A port that cannot be bound is logged as an
// error: the session's requests fail until it is free, and the next hold
// tries it again. The session is held either way.
func (f *Forwarder) Rehold(id core.SessionID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.live == nil {
		f.live = map[core.SessionID]bool{}
	}
	f.live[id] = true
	if f.ln != nil {
		return
	}
	if err := f.bind(false); err != nil {
		f.log().Error("the forwarder cannot listen on its kept port; the node's API-key sessions cannot reach the host until it is free",
			"session", id.String(), "err", err)
	}
}

// Release removes the session with id from the live sessions; the last
// one to go closes the listener. A session not held is ignored.
func (f *Forwarder) Release(id core.SessionID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.live[id] {
		return
	}
	delete(f.live, id)
	if len(f.live) == 0 {
		f.unbind()
	}
}

// Close closes the listener; live sessions are kept, for a new daemon's
// forwarder to hold again on the same port.
func (f *Forwarder) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unbind()
}

// Addr is the address the forwarder listens on, nil when it does not.
func (f *Forwarder) Addr() net.Addr {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ln == nil {
		return nil
	}
	return f.ln.Addr()
}

// base is the base URL of the port. Callers hold mu.
func (f *Forwarder) base() string {
	return "http://" + net.JoinHostPort(forwarderLoopback, strconv.Itoa(f.port))
}

// bind listens on the kept port, else, with anyPort, on a free one, which
// it keeps. Callers hold mu.
func (f *Forwarder) bind(anyPort bool) error {
	listen := f.Listen
	if listen == nil {
		listen = net.Listen
	}
	kept, err := f.readPort()
	if err != nil {
		f.log().Warn("the forwarder's kept port is unreadable; choosing another", "err", err)
	}
	var ln net.Listener
	if kept > 0 {
		ln, err = listen("tcp", net.JoinHostPort(forwarderLoopback, strconv.Itoa(kept)))
		if err != nil && !anyPort {
			f.port = kept
			return fmt.Errorf("the forwarder cannot listen on its port %d: %w", kept, err)
		}
		if err != nil {
			f.log().Warn("the forwarder's kept port is taken; choosing another", "port", kept, "err", err)
		}
	}
	if ln == nil {
		if ln, err = listen("tcp", net.JoinHostPort(forwarderLoopback, "0")); err != nil {
			return fmt.Errorf("the forwarder cannot listen on %s: %w", forwarderLoopback, err)
		}
	}
	tcp, ok := ln.Addr().(*net.TCPAddr)
	if !ok || !tcp.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		_ = ln.Close()
		return fmt.Errorf("the forwarder's listener is on %s, not %s", ln.Addr(), forwarderLoopback)
	}
	if tcp.Port != kept {
		if err := f.writePort(tcp.Port); err != nil {
			_ = ln.Close()
			return fmt.Errorf("keeping the forwarder's port: %w", err)
		}
	}
	f.port = tcp.Port
	f.ln = ln
	f.srv = &http.Server{
		Handler:           f.handler(),
		ReadHeaderTimeout: 30 * time.Second,
		ErrorLog:          slog.NewLogLogger(f.log().Handler(), slog.LevelWarn),
	}
	srv := f.srv
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			f.log().Warn("the forwarder stopped serving", "err", err)
		}
	}()
	f.log().Info("forwarder listening", "addr", ln.Addr().String())
	return nil
}

// unbind closes the listener and every connection on it. Callers hold mu.
func (f *Forwarder) unbind() {
	if f.srv == nil {
		return
	}
	_ = f.srv.Close()
	// Also closed here: Serve may not have taken the listener yet, and the
	// port must be free when unbind returns.
	_ = f.ln.Close()
	f.log().Info("forwarder closed", "addr", f.ln.Addr().String())
	f.srv, f.ln = nil, nil
}

// readPort returns the kept port, 0 for none.
func (f *Forwarder) readPort() (int, error) {
	if f.Dir == "" {
		return 0, nil
	}
	b, err := os.ReadFile(filepath.Join(f.Dir, forwarderFile))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var k keptPort
	if err := json.Unmarshal(b, &k); err != nil || k.Port <= 0 || k.Port > 65535 {
		return 0, fmt.Errorf("%s holds no port", forwarderFile)
	}
	return k.Port, nil
}

// writePort keeps port, atomically, at 0600.
func (f *Forwarder) writePort(port int) error {
	if f.Dir == "" {
		return nil
	}
	b, err := json.Marshal(keptPort{Port: port})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(f.Dir, forwarderFile+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(f.Dir, forwarderFile))
}

// handler passes a request on a provider's route to Upstream, its path
// under core.ProxyPrefix, and anything else is 404.
func (f *Forwarder) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !onRoute(r.URL.Path) || f.Upstream == nil {
			http.Error(w, "gaia: no such route on this node's forwarder", http.StatusNotFound)
			return
		}
		out := r.Clone(r.Context())
		out.URL.Path = core.ProxyPrefix + r.URL.Path
		if r.URL.RawPath != "" {
			out.URL.RawPath = core.ProxyPrefix + r.URL.RawPath
		}
		out.RequestURI = ""
		f.Upstream.ServeHTTP(w, out)
	})
}

// onRoute reports whether path is on the route of one of core.Providers.
func onRoute(path string) bool {
	for _, p := range core.Providers {
		if path == p.Route || strings.HasPrefix(path, p.Route+"/") {
			return true
		}
	}
	return false
}

// HostUpstream is a Forwarder's Upstream for a node on the tailnet: the
// host at base, reached over transport (HostTransport), each request and
// its answer passed unchanged and the answer flushed as it arrives. When
// the host cannot be reached the answer is 503, text/plain, with
// HostDownMessage; the next request dials again.
func HostUpstream(base *url.URL, transport http.RoundTripper, log *slog.Logger) http.Handler {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &httputil.ReverseProxy{
		Rewrite:       func(pr *httputil.ProxyRequest) { pr.SetURL(base) },
		Transport:     transport,
		FlushInterval: -1,
		ErrorLog:      slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() != nil {
				return // the session gave up
			}
			log.Warn("forwarding an API-key request to the host failed", "method", r.Method, "path", r.URL.Path, "err", err)
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(HostDownMessage))
		},
	}
}
