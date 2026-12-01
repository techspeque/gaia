package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
	"github.com/techspeque/gaia/internal/logging"
	"github.com/techspeque/gaia/internal/node"
)

// syncBuffer is a strings.Builder safe for a logger and a test at once.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestNodeShutdownEndsScrollbackStreams (fix-0012, F-14): the node API
// served as `gaia node` serves it, with a session's scrollback followed by
// the host's client, shuts down well inside its grace period: the stream
// ends cleanly, so the host's client sees no error (the host warns only on
// one), and the node logs no WARN. The session runs on under its
// supervisor. A stream cut for real is still an error to the host.
func TestNodeShutdownEndsScrollbackStreams(t *testing.T) {
	skipIfNoDaemon(t)
	t.Setenv(runMainEnv, "1") // the supervisor is this binary's `gaia supervise`
	ctx := context.Background()
	var logBuf syncBuffer
	red := &logging.Redactor{}
	log := logging.New(&logBuf, red)
	state, err := os.MkdirTemp("/tmp", "gs") // short enough for the supervisor's socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(state) })
	mgr, local, fwd, err := openSessions(ctx, state, "gaia-node1", nil, nil, red, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fwd.Close)
	t.Cleanup(mgr.Close)
	id := core.NewSessionID([16]byte{0xf1, 0x4})
	if _, err := local.StartSession(ctx, core.NodeStartRequest{ID: id, Mode: core.SessionHeadless,
		Argv: []string{fakeAgent(t), "stream:600:100ms"}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = local.StopSession(context.Background(), id) })
	h := node.SessionHandler(local, red, func(context.Context, string) error { return nil }, log)

	// follow follows the session from the host's side, through the node
	// API on l, until output arrives; it returns the follow's result.
	follow := func(l net.Listener) chan error {
		c := &node.SessionClient{HTTP: &http.Client{}, BaseURL: "http://" + l.Addr().String()}
		var got syncBuffer
		followed := make(chan error, 1)
		go func() { followed <- c.SessionLogs(ctx, id, 0, true, &got) }()
		deadline := time.Now().Add(10 * time.Second)
		for !strings.Contains(got.String(), "line 3") {
			if time.Now().After(deadline) {
				t.Fatalf("no output followed; log:\n%s", logBuf.String())
			}
			time.Sleep(20 * time.Millisecond)
		}
		return followed
	}
	listen := func() net.Listener {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return l
	}

	l := listen()
	sctx, stop := context.WithCancel(ctx)
	served := make(chan error, 1)
	go func() { served <- serveHTTP(sctx, l, h, log) }()
	followed := follow(l)
	t0 := time.Now()
	stop() // the daemon is told to stop
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("shutdown: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the shutdown did not return")
	}
	if took := time.Since(t0); took > time.Second {
		t.Errorf("the shutdown took %s with a stream open; its grace period is 5s", took)
	}
	if err := <-followed; err != nil {
		t.Errorf("the host's follow ended with %v, want a clean end", err)
	}
	if strings.Contains(logBuf.String(), `"level":"WARN"`) {
		t.Errorf("WARN logged on shutdown:\n%s", logBuf.String())
	}
	if info, err := local.Manager.Get(id); err != nil || info.State != core.SessionRunning {
		t.Errorf("the session after the shutdown: %+v %v", info, err)
	}

	// Control: a stream cut under the host's client, every connection
	// closed at once as when the node is killed, is an error to it.
	l = listen()
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(l) }()
	followed = follow(l)
	_ = srv.Close()
	select {
	case err := <-followed:
		if err == nil {
			t.Error("a cut stream ended cleanly for the host's client")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the cut stream did not end")
	}
}
