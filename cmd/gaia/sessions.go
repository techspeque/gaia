package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync"

	"github.com/techspeque/gaia/internal/core"
	"github.com/techspeque/gaia/internal/host"
	gnet "github.com/techspeque/gaia/internal/net"
	"github.com/techspeque/gaia/internal/node"
	"github.com/techspeque/gaia/internal/repo"
)

// sessionsDirName is the session manager's root inside a daemon's state
// directory, and workspaceDirName the node's checkouts (ADR-0010).
const (
	sessionsDirName  = "sessions"
	workspaceDirName = "workspace"
)

// openSessions opens the session manager of a daemon whose state directory
// is state, reporting to reporter, and returns it with its host-facing
// side. The supervisor is this binary's `gaia supervise`. A session without
// a profile runs with the daemon's environment; one with a profile with
// the daemon's environment cleared of every credential, base-URL and
// configuration-directory variable, and its lent secret, which is
// registered with reg, the daemon's log redactor (in local-only mode the
// host's). A session with a repository runs in the node's checkout of it,
// under the state directory, any other in the user's home directory. name
// is the node's: it names the node's private login directories under the
// user runtime directory. A login a session returns at its end goes to
// reporter, which is also the node's node.LoginReturner.
//
// A session lent an API key reaches upstream, the host's proxy, through
// the node's 127.0.0.1 forwarder (node.Forwarder), whose port is kept in
// the state directory: in local-only mode the host's in-process proxy
// (host.Server.LocalProxyFor), on another machine the host over the
// tailnet (node.HostUpstream). The caller closes the returned forwarder
// after the manager. link is where the node stands with the host, nil for
// one that reaches it in-process (node.ManagerConfig.Link).
func openSessions(ctx context.Context, state, name string, reporter node.Reporter, link *node.Link, reg core.SecretRegistrar,
	upstream http.Handler, log *slog.Logger) (*node.Manager, *node.LocalSessions, *node.Forwarder, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("locating this binary for the session supervisor: %w", err)
	}
	abs, err := filepath.Abs(state)
	if err != nil {
		return nil, nil, nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("no home directory for sessions to start in: %w", err)
	}
	ws, err := repo.Open(filepath.Join(abs, workspaceDirName))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("opening the node's checkouts: %w", err)
	}
	fwd := &node.Forwarder{Dir: abs, Upstream: upstream, Logger: log}
	m, err := node.OpenManager(ctx, node.ManagerConfig{
		Dir:           filepath.Join(abs, sessionsDirName),
		Supervisor:    []string{exe, "supervise"},
		SupervisorEnv: os.Environ(),
		Reporter:      reporter,
		Link:          link,
		Logger:        log,
		Workspace:     ws,
		Name:          name,
		Registrar:     reg,
		APIKeys:       fwd,
	})
	if err != nil {
		fwd.Close()
		return nil, nil, nil, fmt.Errorf("opening the session manager: %w", err)
	}
	return m, &node.LocalSessions{Manager: m, WorkDir: home, Env: os.Environ, Registrar: reg, Forwarder: fwd}, fwd, nil
}

// sessionPathUsage is the help of --session-path, on every daemon command.
const sessionPathUsage = "directory put before the node's own PATH in every session's PATH, repeatable, in order: an absolute DIR, owned by this user and not group or other writable; " +
	"or none, which leaves out the defaults (~/.local/bin and ~/.opencode/bin, added after the node's PATH, each when it exists and passes the same checks). " +
	"`gaia nodes clients` shows where each node finds each client"

// sessionPath builds the node.SessionPath of the --session-path values for
// this user, whose home directory home returns.
func sessionPath(values []string, home func() (string, error)) (*node.SessionPath, error) {
	h, err := home()
	if err != nil {
		return nil, fmt.Errorf("--session-path: no home directory: %w", err)
	}
	return node.NewSessionPath(values, h, os.Getuid())
}

// sessionRouter is the host's host.NodeRouter: the host's own node
// in-process, any other node over the tailnet.
type sessionRouter struct {
	// local is the in-process node's sessions; nil without --node.
	local host.NodeSessions
	// tailnet reaches the other nodes; nil in local-only mode.
	tailnet *tailnetNodes
}

func (r *sessionRouter) Route(n core.Node) (host.NodeSessions, error) {
	if n.TailnetIdentity == node.LocalIdentity {
		if r.local == nil {
			return nil, errors.New("this host runs no node of its own (start it with --node)")
		}
		return r.local, nil
	}
	if r.tailnet == nil {
		return nil, errors.New("this host is not on a tailnet (start it with --tailnet)")
	}
	return r.tailnet.client(n)
}

// tailnetNodes holds one node API client per node tailnet name.
type tailnetNodes struct {
	tn *gnet.Tailnet

	mu      sync.Mutex
	clients map[string]*node.SessionClient
}

func (t *tailnetNodes) client(n core.Node) (*node.SessionClient, error) {
	name := n.TailnetName
	if name == "" {
		return nil, fmt.Errorf("node %q registered without a tailnet name", n.Name)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if c := t.clients[name]; c != nil {
		return c, nil
	}
	transport := node.HostTransport(func(ctx context.Context) (net.Conn, string, error) {
		p, err := t.tn.LookupPeer(ctx, name)
		if err != nil {
			return nil, "", err
		}
		c, err := t.tn.Dial(ctx, "tcp", netip.AddrPortFrom(p.Addr, tailnetPort).String())
		return c, p.DNSName, err
	})
	c := &node.SessionClient{HTTP: &http.Client{Transport: transport}, BaseURL: "https://" + name}
	if t.clients == nil {
		t.clients = map[string]*node.SessionClient{}
	}
	t.clients[name] = c
	return c, nil
}

// hostPeerCheck admits a tailnet caller when the tailnet knows it and its
// address is the address of the peer --host names.
func hostPeerCheck(tn *gnet.Tailnet, hostName string) node.PeerCheck {
	return func(ctx context.Context, remoteAddr string) error {
		if _, err := tn.WhoIs(ctx, remoteAddr); err != nil {
			return err
		}
		p, err := tn.LookupPeer(ctx, hostName)
		if err != nil {
			return err
		}
		ap, err := netip.ParseAddrPort(remoteAddr)
		if err != nil {
			return err
		}
		if ap.Addr().Unmap() != p.Addr {
			return fmt.Errorf("the caller %s is not the host %s (%s)", ap.Addr(), hostName, p.Addr)
		}
		return nil
	}
}
