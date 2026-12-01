package node

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/techspeque/gaia/internal/core"
	"github.com/techspeque/gaia/internal/repo"
	"github.com/techspeque/gaia/internal/supervise"
)

// Scrollback bounds a Manager applies when its config names none.
const (
	DefaultMaxScrollback      int64 = 64 << 20
	DefaultMaxScrollbackTotal int64 = 1 << 30
)

// Files in a session's directory under the manager root.
const (
	recordFile    = "session.json"
	supervisorLog = "supervisor.log"
	supervisorDir = "sv"
	clientDir     = "client"
	recordVersion = 1
)

// startWait is how long after its record was written a session with no
// supervisor state yet may still be starting. A variable for tests.
var startWait = 10 * time.Second

const (
	// readyTimeout bounds the wait for a new supervisor's ready line.
	readyTimeout = 30 * time.Second
	// statusTimeout bounds one status request to a supervisor.
	statusTimeout = 5 * time.Second
	// rewatchDelay is the pause before a watcher whose stream was cut, while
	// its supervisor still answers, streams again.
	rewatchDelay = 200 * time.Millisecond
)

// finishTimeout bounds a session's after-session push. A variable for
// tests.
var finishTimeout = 10 * time.Minute

// testHook, when set by a test, is called at named steps of a session's
// life, so a test can kill the daemon exactly there.
var testHook func(step string)

func hook(step string) {
	if testHook != nil {
		testHook(step)
	}
}

// Reporter is the host as a node's session manager reports to it.
// ReportSession returns nil once the host has recorded r. A *core.Error
// with code invalid_argument, not_found or conflict is a final refusal of
// r; any other error means the host may not have it, and r is sent again.
type Reporter interface {
	ReportSession(ctx context.Context, r core.SessionReport) error
}

// ManagerConfig configures a Manager. Zero limits and backoffs take their
// defaults.
type ManagerConfig struct {
	// Dir is the root of the session directories, created at 0700.
	Dir string
	// Supervisor is the command that runs `gaia supervise`, e.g. the gaia
	// binary and "supervise"; the manager adds --session-dir.
	Supervisor []string
	// SupervisorEnv is the supervisor's whole environment. The agent's own
	// comes from its StartSpec.
	SupervisorEnv []string
	// Reporter receives every state change. Nil keeps reports queued.
	Reporter Reporter
	// Link is where the node stands with its host. While it is not ready
	// (the node is joining the tailnet, registering or confirming), a report
	// that cannot be delivered is expected and logged at INFO, not WARN;
	// it is retried all the same. Nil: always ready.
	Link *Link
	// MaxScrollback bounds each session's scrollback on disk, and
	// MaxScrollbackTotal the sum over every session; it is at least
	// MaxScrollback.
	MaxScrollback, MaxScrollbackTotal int64
	// MinBackoff and MaxBackoff bound the wait between report attempts
	// while the host is unreachable.
	MinBackoff, MaxBackoff time.Duration
	// Logger receives progress and failures. Default: discard.
	Logger *slog.Logger
	// Workspace holds the node's checkouts, for sessions started with a
	// repository (ADR-0010). Nil: such a start is refused.
	Workspace *repo.Workspace
	// Name is the node's name. It names the node's directory of private
	// login directories under the user runtime directory (LoginDir).
	Name string
	// RuntimeDir is the user runtime directory; "" takes XDG_RUNTIME_DIR,
	// or on Linux /run/user/<uid> when that is unset (runtimeDir).
	RuntimeDir string
	// Returner takes the login a session's client holds at the session's
	// end (StartSpec.Login). Nil: the Reporter, when it is a LoginReturner;
	// else a login waits in its directory until a manager has one.
	Returner LoginReturner
	// Registrar, when set, is given every string of a login exported from
	// a session before anything else is done with it.
	Registrar core.SecretRegistrar
	// ClientEnv returns the base environment of a client's login export,
	// KEY=VALUE; the variables a profile session never inherits
	// (core.SessionRemovedEnvVars) are dropped from it. Default: os.Environ.
	ClientEnv func() []string
	// APIKeys, when set, holds the forwarder for the node's API-key
	// sessions (StartSpec.APIKey): OpenManager reholds every live one a
	// previous daemon started, and a session's end releases it.
	APIKeys APIKeyHolds
}

// APIKeyHolds is the forwarder as the session manager drives it.
// *Forwarder implements it.
type APIKeyHolds interface {
	// Rehold holds again a live API-key session a previous daemon started.
	Rehold(id core.SessionID)
	// Release lets go of an API-key session that ended.
	Release(id core.SessionID)
}

// LoginReturner is the host as a node returns to it the login a session's
// client held at the session's end (ADR-0003 rule 8). ReturnLogin returns
// nil once the host has kept the login, if it changed, and ended the
// session's loan. A *core.Error with code forbidden, invalid_argument,
// not_found or conflict is a final refusal; any other error means the host
// may not have it, and the login is returned again.
type LoginReturner interface {
	ReturnLogin(ctx context.Context, id core.SessionID, r core.LoginReturnRequest) (core.LoginReturnResponse, error)
}

// StartSpec is a session to start. Env and Secrets may hold secret values:
// they reach the supervisor on its stdin only, and a StartSpec formats
// without them.
type StartSpec struct {
	// ID is the session's id, chosen by the host.
	ID   core.SessionID
	Mode core.SessionMode
	Argv []string
	// WorkDir is the absolute directory the agent starts in, when Repo is
	// "".
	WorkDir string
	// Repo and Branch, both set or both "", name the remote URL and branch
	// the agent runs in: the node's checkout of Repo, readied with
	// repo.Checkout.Prepare, held until the session ends and its branch is
	// pushed with repo.Checkout.Finish.
	Repo, Branch string
	// Env is the agent's whole environment, KEY=VALUE.
	Env []string
	// Secrets are values redacted from the scrollback.
	Secrets []string
	// ClientDir asks for the session's private client configuration
	// directory (Manager.ClientDir): created empty at 0700 before the
	// supervisor starts, removed when the session ends.
	ClientDir bool
	// ClientSubdirs are created empty at 0700 in the private client
	// directory (ClientDir must be set), by name.
	ClientSubdirs []string
	// APIKey marks a session lent an API key, served by the node's
	// forwarder: its record notes it (no secret), and its end releases
	// the session from ManagerConfig.APIKeys.
	APIKey bool
	// Login, when set, is a subscription login the client keeps in a store
	// of its own: imported into the session's private login directory
	// (Manager.LoginDir) before the supervisor starts, exported and
	// returned to the host when the session ends. Env must point the
	// injection's store-directory variables into that directory.
	Login *LoginSpec
	// Rows and Cols are the initial terminal size of an interactive session.
	Rows, Cols uint16
	// Grace is how long a stop waits after SIGTERM; 0 means the default.
	Grace time.Duration
}

// Format writes the session id and mode only.
func (s StartSpec) Format(f fmt.State, _ rune) {
	fmt.Fprintf(f, "node.StartSpec{id=%s mode=%s}", s.ID, s.Mode)
}

// LoginSpec is a login lent to a session through a private directory
// (core.Injection.DirectoryForm): the surface, whose injection says how
// the client imports and exports it, and the login.
type LoginSpec struct {
	Surface core.SurfaceName
	Secret  core.Secret
}

// The steps of a session's private login directory, as its record notes
// them, so a new daemon continues where the last one stopped.
const (
	loginCreated  = "created"  // the directory is being made and filled
	loginImported = "imported" // the client took the login
	loginExported = "exported" // the session ended and the client printed the login
	loginReturned = "returned" // the host acknowledged it, or there was nothing to return
)

// loginRecord is a session's private login directory as its record notes
// it. Client is the program the session runs, resolved, which imports and
// exports the login. Ran is set once the session ran: only then may the
// client have refreshed the login, and it is returned to the host.
type loginRecord struct {
	Dir     string           `json:"dir"`
	Surface core.SurfaceName `json:"surface"`
	Client  string           `json:"client"`
	Ran     bool             `json:"ran,omitempty"`
	Step    string           `json:"step"`
}

// pending reports whether l is a login not yet returned.
func (l *loginRecord) pending() bool { return l != nil && l.Step != loginReturned }

// SessionInfo is a session as the node knows it. Argv is redacted of the
// session's secrets. EndedAt is nil until the session is terminal;
// ExitCode is the agent's exit code, 128+N for death by signal N, when
// known; Signal names that signal. PID is the agent's, SupervisorPID its
// supervisor's; either is 0 while unknown. Repo and Branch are the
// session's checkout, "" for none; Sync is its after-session push. APIKey
// marks a session lent an API key (StartSpec.APIKey).
type SessionInfo struct {
	ID            core.SessionID
	Mode          core.SessionMode
	Argv          []string
	Repo, Branch  string
	Sync          core.SyncState
	State         core.SessionState
	PID           int
	SupervisorPID int
	StartedAt     time.Time
	EndedAt       *time.Time
	ExitCode      *int
	Signal        string
	APIKey        bool
}

// record is a session's session.json: everything the manager knows about
// a session, so a new daemon continues where the last one stopped.
type record struct {
	Version       int               `json:"version"`
	SessionID     core.SessionID    `json:"session_id"`
	CreatedAt     time.Time         `json:"created_at"`
	Mode          core.SessionMode  `json:"mode"`
	Argv          []string          `json:"argv"`
	State         core.SessionState `json:"state"`
	StopRequested bool              `json:"stop_requested"`
	PID           int               `json:"pid"`
	SupervisorPID int               `json:"supervisor_pid"`
	StartedAt     time.Time         `json:"started_at"`
	EndedAt       *time.Time        `json:"ended_at"`
	ExitCode      *int              `json:"exit_code"`
	Signal        string            `json:"signal"`
	// Seq is the seq of the last report queued.
	Seq uint64 `json:"seq"`
	// Pending are the reports the host has not acknowledged, oldest first.
	Pending []core.SessionReport `json:"pending"`
	// ScrollbackDropped is set once the scrollback was deleted to keep the
	// total bound.
	ScrollbackDropped bool `json:"scrollback_dropped"`
	// Repo and Branch are the session's checkout, "" for none. Sync is
	// pending from the start until the after-session push has run.
	Repo   string         `json:"repo,omitempty"`
	Branch string         `json:"branch,omitempty"`
	Sync   core.SyncState `json:"sync,omitempty"`
	// Login is the session's private login directory, nil for none.
	Login *loginRecord `json:"login,omitempty"`
	// APIKey is set for a session lent an API key, which the node's
	// forwarder serves while it lives. It holds no secret.
	APIKey bool `json:"api_key,omitempty"`
}

func (r *record) info() SessionInfo {
	return SessionInfo{
		ID: r.SessionID, Mode: r.Mode, Argv: slices.Clone(r.Argv), State: r.State,
		Repo: r.Repo, Branch: r.Branch, Sync: r.Sync,
		PID: r.PID, SupervisorPID: r.SupervisorPID, StartedAt: r.StartedAt,
		EndedAt: r.EndedAt, ExitCode: r.ExitCode, Signal: r.Signal, APIKey: r.APIKey,
	}
}

// Manager runs a node's sessions: it starts each under its own detached
// supervisor (ADR-0008), keeps every session's record on disk, finds the
// supervisors again after a restart, reports state changes to the host and
// bounds the scrollback. Safe for concurrent use.
type Manager struct {
	cfg ManagerConfig
	log *slog.Logger

	mu       sync.Mutex
	recs     map[core.SessionID]*record
	watching map[core.SessionID]bool
	// holds are the checkouts of live sessions with a repository.
	holds map[core.SessionID]*repo.Checkout
	// finishing marks sessions whose after-session push is running.
	finishing map[core.SessionID]bool
	// returning marks sessions whose login export and return is running;
	// loginWait holds a channel per session someone waits on, closed when
	// its login is returned.
	returning map[core.SessionID]bool
	loginWait map[core.SessionID]chan struct{}
	// loginRoot is where private login directories go, "" for the session
	// directories (LoginDir); returner takes returned logins.
	loginRoot string
	returner  LoginReturner

	kick   chan struct{} // wakes Run when a report is queued
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// OpenManager opens the manager root, finds every session in it and brings
// each up to date: a session whose supervisor answers is running and
// watched again, one whose supervisor recorded the end is terminal, and one
// whose supervisor is gone without recording an end is lost (ADR-0008 rule
// 4). Every session that is not terminal queues a report of its state, so
// the host learns of it again. Close releases the manager.
func OpenManager(ctx context.Context, cfg ManagerConfig) (*Manager, error) {
	if len(cfg.Supervisor) == 0 || cfg.Supervisor[0] == "" {
		return nil, core.NewError(core.CodeInvalidArgument, "session manager: no supervisor command")
	}
	if !filepath.IsAbs(cfg.Dir) {
		return nil, core.NewError(core.CodeInvalidArgument, fmt.Sprintf("session manager: directory %q is not absolute", cfg.Dir))
	}
	if cfg.MaxScrollback == 0 {
		cfg.MaxScrollback = DefaultMaxScrollback
	}
	if cfg.MaxScrollbackTotal == 0 {
		cfg.MaxScrollbackTotal = max(DefaultMaxScrollbackTotal, cfg.MaxScrollback)
	}
	if cfg.MaxScrollback < 2 || cfg.MaxScrollbackTotal < cfg.MaxScrollback {
		return nil, core.NewError(core.CodeInvalidArgument, fmt.Sprintf(
			"session manager: scrollback bounds %d per session, %d in total: want at least 2 per session and a total no smaller",
			cfg.MaxScrollback, cfg.MaxScrollbackTotal))
	}
	if cfg.MinBackoff <= 0 {
		cfg.MinBackoff = DefaultMinBackoff
	}
	if cfg.MaxBackoff < cfg.MinBackoff {
		cfg.MaxBackoff = max(cfg.MinBackoff, DefaultMaxBackoff)
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if err := ensurePrivateDir(cfg.Dir); err != nil {
		return nil, err
	}
	mctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		cfg: cfg, log: log,
		recs:      map[core.SessionID]*record{},
		watching:  map[core.SessionID]bool{},
		holds:     map[core.SessionID]*repo.Checkout{},
		finishing: map[core.SessionID]bool{},
		returning: map[core.SessionID]bool{},
		loginWait: map[core.SessionID]chan struct{}{},
		kick:      make(chan struct{}, 1),
		ctx:       mctx, cancel: cancel,
		returner: cfg.Returner,
	}
	if m.returner == nil {
		m.returner, _ = cfg.Reporter.(LoginReturner)
	}
	rd := cfg.RuntimeDir
	if rd == "" {
		rd = runtimeDir(runtime.GOOS, os.Getenv("XDG_RUNTIME_DIR"), runUserRoot, os.Getuid())
	}
	m.loginRoot = loginRoot(runtime.GOOS, rd, cfg.Name)
	if err := m.load(); err != nil {
		cancel()
		return nil, err
	}
	// Live API-key sessions are held on the forwarder again before they
	// are reconciled, so one found ended releases its hold.
	if cfg.APIKeys != nil {
		for _, id := range m.ids() {
			if rec := m.recs[id]; rec.APIKey && !rec.State.Terminal() {
				cfg.APIKeys.Rehold(id)
			}
		}
	}
	// The checkouts of live sessions are held again before anything else can
	// take them: no start is served before OpenManager returns, so these
	// never wait.
	m.rehold()
	for _, id := range m.ids() {
		m.reconcile(ctx, id)
		m.mu.Lock()
		rec := m.recs[id]
		live := rec != nil && !rec.State.Terminal()
		stop := live && rec.StopRequested && rec.State == core.SessionRunning
		if live {
			m.reregister(rec)
		}
		m.mu.Unlock()
		if live {
			m.watch(id)
		}
		if stop {
			// The last daemon recorded a stop it may not have sent.
			m.wg.Go(func() {
				if _, err := m.Stop(m.ctx, id); err != nil && m.ctx.Err() == nil {
					m.log.Warn("completing a requested stop failed", "session", id.String(), "err", err)
				}
			})
		}
	}
	m.mu.Lock()
	if err := m.makeRoom(0); err != nil {
		log.Warn("scrollback over its total bound with only live sessions left", "err", err)
	}
	for _, rec := range m.recs {
		// A session that ended under the last daemon, or while none ran,
		// keeps no private client directory.
		if rec.State.Terminal() {
			m.removeClientDir(rec.SessionID)
		}
		// Sessions that ended before their push ran, under the last daemon.
		if rec.State.Terminal() && rec.Sync == core.SyncPending {
			m.startFinish(rec)
		}
		// The login directory of an ended session: removed once returned,
		// else exported and returned now, or dropped if the session never
		// ran.
		if rec.State.Terminal() && rec.Login != nil {
			m.endLogin(rec)
		}
	}
	m.mu.Unlock()
	return m, nil
}

// rehold takes the checkout of every starting or running session with a
// repository, as the last daemon held it.
func (m *Manager) rehold() {
	for _, id := range m.ids() {
		m.mu.Lock()
		rec := m.recs[id]
		live := rec != nil && rec.Repo != "" && rec.Sync == core.SyncPending &&
			(rec.State == core.SessionStarting || rec.State == core.SessionRunning)
		url := ""
		if live {
			url = rec.Repo
		}
		m.mu.Unlock()
		if !live {
			continue
		}
		if m.cfg.Workspace == nil {
			m.log.Warn("a live session has a checkout but this node has no workspace", "session", id.String())
			continue
		}
		c, err := m.cfg.Workspace.Acquire(m.ctx, url)
		if err != nil {
			m.log.Warn("cannot hold a live session's checkout again", "session", id.String(), "err", err)
			continue
		}
		m.mu.Lock()
		m.holds[id] = c
		m.mu.Unlock()
	}
}

// load reads every session record under the root.
func (m *Manager) load() error {
	entries, err := os.ReadDir(m.cfg.Dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		id, err := core.ParseSessionID(e.Name())
		if err != nil || !e.IsDir() {
			continue
		}
		dir := filepath.Join(m.cfg.Dir, e.Name())
		rec, err := readRecord(dir)
		if errors.Is(err, fs.ErrNotExist) {
			// A start that died before writing the record: nothing ran.
			if rmErr := os.Remove(dir); rmErr != nil {
				m.log.Warn("session directory without a record", "session", id.String(), "err", rmErr)
			}
			continue
		}
		if err != nil {
			m.log.Warn("unreadable session record; skipped", "session", id.String(), "err", err)
			continue
		}
		if rec.SessionID != id {
			m.log.Warn("session record names another session; skipped", "session", id.String())
			continue
		}
		m.recs[id] = rec
	}
	return nil
}

// ids returns the ids of every session, oldest first.
func (m *Manager) ids() []core.SessionID {
	m.mu.Lock()
	defer m.mu.Unlock()
	recs := make([]*record, 0, len(m.recs))
	for _, r := range m.recs {
		recs = append(recs, r)
	}
	sort.Slice(recs, func(i, j int) bool {
		if !recs[i].CreatedAt.Equal(recs[j].CreatedAt) {
			return recs[i].CreatedAt.Before(recs[j].CreatedAt)
		}
		return recs[i].SessionID.String() < recs[j].SessionID.String()
	})
	ids := make([]core.SessionID, len(recs))
	for i, r := range recs {
		ids[i] = r.SessionID
	}
	return ids
}

// Close stops watching the sessions and returns once every watcher has.
// Sessions keep running under their supervisors.
func (m *Manager) Close() {
	m.cancel()
	m.wg.Wait()
}

// SessionDir is the supervisor directory of the session with id, for
// supervise.NewClient.
func (m *Manager) SessionDir(id core.SessionID) string {
	return filepath.Join(m.cfg.Dir, id.String(), supervisorDir)
}

func (m *Manager) dir(id core.SessionID) string { return filepath.Join(m.cfg.Dir, id.String()) }

// ClientDir is the private client configuration directory of the session
// with id (StartSpec.ClientDir), in its session directory. A profile
// session's client keeps its configuration, and any login it makes, there
// for the session's lifetime only (ADR-0003 rule 2).
func (m *Manager) ClientDir(id core.SessionID) string {
	return filepath.Join(m.cfg.Dir, id.String(), clientDir)
}

// removeClientDir removes the session's private client directory, if any:
// the session has ended. Callers hold mu or own the session.
func (m *Manager) removeClientDir(id core.SessionID) {
	if err := os.RemoveAll(m.ClientDir(id)); err != nil {
		m.log.Warn("cannot remove the session's private client directory", "session", id.String(), "err", err)
	}
}

// List returns every session the node keeps, oldest first.
func (m *Manager) List() []SessionInfo {
	ids := m.ids()
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]SessionInfo, 0, len(ids))
	for _, id := range ids {
		if r := m.recs[id]; r != nil {
			out = append(out, r.info())
		}
	}
	return out
}

// Get returns the session with id, or a core.CodeNotFound error.
func (m *Manager) Get(id core.SessionID) (SessionInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.recs[id]
	if r == nil {
		return SessionInfo{}, sessionNotFound(id)
	}
	return r.info(), nil
}

func sessionNotFound(id core.SessionID) *core.Error {
	return &core.Error{
		Code:    core.CodeNotFound,
		Message: fmt.Sprintf("session %s not found on this node", id),
		Details: map[string]string{"id": id.String()},
	}
}

// Start starts the session spec describes under a new detached supervisor
// and returns it running. A supervisor that refuses the session leaves it
// failed and returns the refusal. An id the node already has is a
// core.CodeConflict error; a start the total scrollback bound has no room
// for is core.CodeUnavailable.
//
// With a repository the session's checkout is acquired first, waiting for
// any session that holds it (ctx bounds the wait), and readied; the agent
// starts in it. A checkout that cannot be readied is a *core.Error with
// reason sync_before_failed, an invalid repository or branch one with
// reason usage; neither records a session. The checkout is held until the
// session ends and its branch has been pushed.
func (m *Manager) Start(ctx context.Context, spec StartSpec) (SessionInfo, error) {
	if (spec.Repo == "") != (spec.Branch == "") {
		return SessionInfo{}, core.NewError(core.CodeInvalidArgument, "a repo needs a branch and a branch needs a repo")
	}
	if spec.Repo != "" && m.cfg.Workspace == nil {
		return SessionInfo{}, core.NewError(core.CodeInvalidArgument,
			"this node keeps no checkouts; start the session without a repo").WithReason(core.ExitUsage)
	}
	if spec.Repo != "" {
		// The checkout's directory stands in until it is known.
		spec.WorkDir = m.cfg.Workspace.Root()
	}
	sspec := supervise.Spec{
		SessionID:     spec.ID,
		Mode:          spec.Mode,
		Argv:          spec.Argv,
		WorkDir:       spec.WorkDir,
		Env:           append([]string{}, spec.Env...),
		Secrets:       spec.Secrets,
		Rows:          spec.Rows,
		Cols:          spec.Cols,
		GraceMS:       spec.Grace.Milliseconds(),
		MaxScrollback: m.cfg.MaxScrollback,
	}
	if err := sspec.Validate(); err != nil {
		return SessionInfo{}, err
	}
	exists := func() error {
		if _, ok := m.recs[spec.ID]; ok {
			return &core.Error{
				Code:    core.CodeConflict,
				Message: fmt.Sprintf("session %s already exists on this node", spec.ID),
				Details: map[string]string{"id": spec.ID.String()},
			}
		}
		return nil
	}
	m.mu.Lock()
	err := exists()
	m.mu.Unlock()
	if err != nil {
		return SessionInfo{}, err
	}
	var co *repo.Checkout
	if spec.Repo != "" {
		if co, err = m.prepare(ctx, spec.Repo, spec.Branch); err != nil {
			return SessionInfo{}, err
		}
		sspec.WorkDir = co.Dir()
	}
	release := func() {
		if co != nil {
			co.Release()
		}
	}
	var (
		in     core.Injection
		client string
	)
	if spec.Login != nil {
		var ok bool
		in, ok = core.LookupInjection(spec.Login.Surface, core.KindSubscription)
		if !ok || !in.DirectoryForm() {
			release()
			return SessionInfo{}, (&core.Error{Code: core.CodeInvalidArgument,
				Message: fmt.Sprintf("surface %q takes no login in a private directory", spec.Login.Surface),
			}).WithReason(core.ExitProfileRejected)
		}
		if client, err = resolveClient(spec.Argv[0], spec.Env, sspec.WorkDir); err != nil {
			release()
			return SessionInfo{}, err
		}
	}
	payload, err := json.Marshal(sspec)
	if err != nil {
		release()
		return SessionInfo{}, err
	}
	now := time.Now().UTC().Round(0)
	rec := &record{
		Version: recordVersion, SessionID: spec.ID, CreatedAt: now, Mode: spec.Mode,
		Argv: redactArgv(spec.Argv, spec.Secrets), State: core.SessionStarting, StartedAt: now,
		APIKey: spec.APIKey,
	}
	if co != nil {
		rec.Repo, rec.Branch, rec.Sync = spec.Repo, spec.Branch, core.SyncPending
	}
	if spec.Login != nil {
		// Noted before the directory exists, so a daemon that dies while
		// making or filling it leaves a record that removes it.
		rec.Login = &loginRecord{Dir: m.LoginDir(spec.ID), Surface: spec.Login.Surface, Client: client, Step: loginCreated}
	}
	dir := m.dir(spec.ID)

	m.mu.Lock()
	if err := exists(); err != nil {
		m.mu.Unlock()
		release()
		return SessionInfo{}, err
	}
	if err := m.makeRoom(1); err != nil {
		m.mu.Unlock()
		release()
		return SessionInfo{}, err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		m.mu.Unlock()
		release()
		return SessionInfo{}, fmt.Errorf("creating the session directory: %w", err)
	}
	if err := writeRecord(dir, rec); err != nil {
		m.mu.Unlock()
		release()
		_ = os.RemoveAll(dir)
		return SessionInfo{}, err
	}
	if spec.ClientDir {
		// Created after the record, so a daemon that dies here leaves a
		// session whose end removes it.
		if err := os.Mkdir(m.ClientDir(spec.ID), 0o700); err != nil {
			m.mu.Unlock()
			release()
			_ = os.RemoveAll(dir)
			return SessionInfo{}, fmt.Errorf("creating the session's private client directory: %w", err)
		}
		for _, sub := range spec.ClientSubdirs {
			if err := os.Mkdir(filepath.Join(m.ClientDir(spec.ID), filepath.Base(sub)), 0o700); err != nil {
				m.mu.Unlock()
				release()
				_ = os.RemoveAll(dir)
				return SessionInfo{}, fmt.Errorf("creating the session's private client directory: %w", err)
			}
		}
	}
	m.recs[spec.ID] = rec
	if co != nil {
		m.holds[spec.ID] = co
	}
	m.mu.Unlock()
	hook("record-written")

	failed := func(pid int, err error) (SessionInfo, error) {
		end := time.Now().UTC().Round(0)
		m.mu.Lock()
		rec.SupervisorPID = pid
		// Nothing ran in the checkout: nothing to push.
		if rec.Sync == core.SyncPending {
			rec.Sync = core.SyncNone
		}
		m.transition(rec, core.SessionFailed, nil, "", &end)
		m.releaseHold(spec.ID)
		m.mu.Unlock()
		return m.mustGet(spec.ID), err
	}
	if spec.Login != nil {
		if err := m.importLogin(ctx, rec, in, spec); err != nil {
			// The session never ran: its directory goes with its end.
			return failed(0, err)
		}
	}

	pid, ready, err := m.spawn(dir, payload)
	if err == nil && !ready.OK {
		err = ready.Error
		if ready.Error == nil {
			err = core.NewError(core.CodeInternal, "the supervisor refused the session without a reason")
		}
	}
	if err != nil {
		return failed(pid, err)
	}
	hook("ready")
	m.mu.Lock()
	rec.SupervisorPID = pid
	rec.PID = ready.PID
	if st, err := supervise.ReadState(m.SessionDir(spec.ID)); err == nil {
		rec.StartedAt = st.StartedAt
	}
	m.transition(rec, core.SessionRunning, nil, "", nil)
	m.mu.Unlock()
	m.watch(spec.ID)
	return m.mustGet(spec.ID), nil
}

// prepare acquires the checkout of url and readies branch in it, and
// returns it held. Failures are the launcher contract's: see Start.
func (m *Manager) prepare(ctx context.Context, url, branch string) (*repo.Checkout, error) {
	co, err := m.cfg.Workspace.Acquire(ctx, url)
	if err != nil {
		return nil, repoStartError(ctx, err)
	}
	hook("acquired")
	if _, err := co.Prepare(ctx, branch); err != nil {
		co.Release()
		return nil, repoStartError(ctx, err)
	}
	if err := ctx.Err(); err != nil {
		// The caller gave up while the checkout was readied: start nothing
		// it cannot stop.
		co.Release()
		return nil, repoStartError(ctx, err)
	}
	return co, nil
}

// repoStartError is the refusal of a start whose checkout could not be
// acquired or readied, as the host passes it on: a sync failure with
// reason sync_before_failed and the sync reason; an invalid repository or
// branch with reason usage; a start given up while waiting with reason
// start_failed.
func repoStartError(ctx context.Context, err error) error {
	var se *repo.SyncError
	var ce *core.Error
	switch {
	case errors.As(err, &se):
		return (&core.Error{
			Code:    core.CodeConflict,
			Message: se.Error(),
			Details: map[string]string{core.DetailSyncReason: string(se.Reason), "branch": se.Branch},
		}).WithReason(core.ExitSyncBeforeFailed)
	case errors.As(err, &ce) && ce.Code == core.CodeInvalidArgument:
		return ce.WithReason(core.ExitUsage)
	case ctx.Err() != nil:
		return core.NewError(core.CodeUnavailable,
			"the start was given up before the agent started: "+err.Error()).WithReason(core.ExitStartFailed)
	}
	return core.NewError(core.CodeUnavailable,
		"the node's checkout could not be readied: "+err.Error()).WithReason(core.ExitSyncBeforeFailed)
}

// releaseHold releases the checkout held for the session with id, if any.
// Callers hold mu.
func (m *Manager) releaseHold(id core.SessionID) {
	if c := m.holds[id]; c != nil {
		delete(m.holds, id)
		c.Release()
	}
}

// startFinish runs the after-session push of an ended session in the
// background, once. Callers hold mu.
func (m *Manager) startFinish(rec *record) {
	id := rec.SessionID
	if m.finishing[id] || m.ctx.Err() != nil {
		return
	}
	m.finishing[id] = true
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer func() {
			m.mu.Lock()
			delete(m.finishing, id)
			m.mu.Unlock()
		}()
		m.finish(id)
	}()
}

// finish pushes an ended session's branch from its checkout (ADR-0010 rule
// 3), records the outcome as its sync, reports it, and releases the
// checkout. A daemon closing meanwhile leaves the sync pending, for the
// next daemon to finish.
func (m *Manager) finish(id core.SessionID) {
	m.mu.Lock()
	rec := m.recs[id]
	if rec == nil || rec.Sync != core.SyncPending {
		m.mu.Unlock()
		return
	}
	url, branch := rec.Repo, rec.Branch
	co := m.holds[id]
	delete(m.holds, id)
	m.mu.Unlock()

	var err error
	if co == nil {
		if m.cfg.Workspace == nil {
			err = errors.New("this node keeps no checkouts")
		} else if co, err = m.cfg.Workspace.Acquire(m.ctx, url); err != nil && m.ctx.Err() != nil {
			return
		}
	}
	if co != nil {
		defer co.Release()
		hook("finishing")
		ctx, cancel := context.WithTimeout(m.ctx, finishTimeout)
		var f repo.Finished
		f, err = co.Finish(ctx, branch)
		cancel()
		if m.ctx.Err() != nil {
			return
		}
		if err == nil && f.Pushed {
			m.log.Info("session branch pushed", "session", id.String(), "branch", branch, "head", f.Head)
		}
	}
	to := core.SyncDone
	if err != nil {
		to = core.SyncFailed
		m.log.Warn("the session's commits could not be pushed; they are in the node's checkout",
			"session", id.String(), "branch", branch, "err", err)
	}
	hook("finished")
	m.mu.Lock()
	defer m.mu.Unlock()
	if rec.Sync != core.SyncPending {
		return
	}
	rec.Sync = to
	m.queue(rec)
	if err := writeRecord(m.dir(id), rec); err != nil {
		m.log.Error("cannot persist the session record", "session", id.String(), "err", err)
	}
}

func (m *Manager) mustGet(id core.SessionID) SessionInfo {
	info, _ := m.Get(id)
	return info
}

// spawn starts a detached supervisor for the session in dir with the spec
// payload on its stdin and returns its pid and ready line. The supervisor
// leads a new session and process group, so it outlives the daemon.
func (m *Manager) spawn(dir string, payload []byte) (int, supervise.Response, error) {
	logf, err := os.OpenFile(filepath.Join(dir, supervisorLog), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return 0, supervise.Response{}, err
	}
	defer logf.Close()
	r, w, err := os.Pipe()
	if err != nil {
		return 0, supervise.Response{}, err
	}
	defer r.Close()
	inR, inW, err := os.Pipe()
	if err != nil {
		_ = w.Close()
		return 0, supervise.Response{}, err
	}
	defer inW.Close()
	args := append(slices.Clone(m.cfg.Supervisor[1:]), "--session-dir", filepath.Join(dir, supervisorDir))
	cmd := exec.Command(m.cfg.Supervisor[0], args...)
	cmd.Env = append([]string{}, m.cfg.SupervisorEnv...) // never the daemon's own
	cmd.Stdin = inR
	cmd.Stdout = w
	cmd.Stderr = logf
	cmd.Dir = "/"
	detach(cmd)
	err = cmd.Start()
	_ = w.Close()
	_ = inR.Close()
	if err != nil {
		return 0, supervise.Response{}, fmt.Errorf("starting the supervisor: %w", err)
	}
	pid := cmd.Process.Pid
	// Reap it while this daemon lives; after, it is init's.
	go func() { _ = cmd.Wait() }()
	// The spec is written in full before anything else: a daemon that dies
	// before it is delivered leaves a supervisor that refuses, and no agent.
	_ = inW.SetWriteDeadline(time.Now().Add(readyTimeout))
	_, werr := inW.Write(payload)
	if cerr := inW.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = cmd.Process.Kill()
		return pid, supervise.Response{}, fmt.Errorf("sending the spec to the supervisor: %w", werr)
	}
	hook("spawned")

	type result struct {
		line []byte
		err  error
	}
	got := make(chan result, 1)
	go func() {
		line, err := bufio.NewReader(r).ReadBytes('\n')
		got <- result{line, err}
	}()
	var res result
	select {
	case res = <-got:
	case <-time.After(readyTimeout):
		_ = cmd.Process.Kill()
		return pid, supervise.Response{}, core.NewError(core.CodeInternal,
			fmt.Sprintf("the supervisor wrote no ready line within %s", readyTimeout))
	}
	if res.err != nil {
		return pid, supervise.Response{}, core.NewError(core.CodeInternal,
			"the supervisor exited without a ready line; see "+filepath.Join(dir, supervisorLog))
	}
	var ready supervise.Response
	if err := json.Unmarshal(res.line, &ready); err != nil {
		return pid, supervise.Response{}, fmt.Errorf("decoding the supervisor's ready line: %w", err)
	}
	return pid, ready, nil
}

// Stop stops the session with id and returns it once it has ended. A
// session already terminal is returned as it is. A session whose
// supervisor cannot be reached is returned lost with the error. An ended
// session with a login to return is returned once the host has
// acknowledged the login, or ctx is done: whoever stops it learns of the
// end no sooner than the host gets the login (ADR-0003 rule 8).
func (m *Manager) Stop(ctx context.Context, id core.SessionID) (SessionInfo, error) {
	if _, err := m.Get(id); err != nil {
		return SessionInfo{}, err
	}
	m.reconcile(ctx, id)
	m.mu.Lock()
	rec := m.recs[id]
	if rec == nil || rec.State.Terminal() {
		m.mu.Unlock()
		m.waitLogin(ctx, id)
		return m.Get(id)
	}
	if !rec.StopRequested {
		rec.StopRequested = true
		if err := writeRecord(m.dir(id), rec); err != nil {
			rec.StopRequested = false
			m.mu.Unlock()
			return rec.info(), err
		}
	}
	m.mu.Unlock()
	hook("stop-recorded")
	_, stopErr := supervise.NewClient(m.SessionDir(id)).Stop(ctx)
	m.reconcile(ctx, id)
	info, err := m.Get(id)
	if err != nil {
		return info, err
	}
	if !info.State.Terminal() && stopErr != nil {
		return info, stopErr
	}
	if info.State.Terminal() {
		m.waitLogin(ctx, id)
	}
	return info, nil
}

// observation is what reconcile learned of a supervisor.
type observation struct {
	state     *core.SupervisorState // its state, nil when it has none
	alive     bool                  // it answered
	gone      bool                  // it is not running
	undecided bool                  // it may be running but did not answer in time
}

// observe looks at the supervisor of a session whose record was written at
// created.
func (m *Manager) observe(ctx context.Context, id core.SessionID, created time.Time) observation {
	dir := m.SessionDir(id)
	st, err := supervise.ReadState(dir)
	for errors.Is(err, core.NewError(core.CodeNotFound, "")) && time.Since(created) < startWait {
		// The supervisor may still be starting: it writes its state
		// before its ready line.
		if !sleep(ctx, 50*time.Millisecond) {
			return observation{undecided: true}
		}
		st, err = supervise.ReadState(dir)
	}
	if err != nil {
		if !errors.Is(err, core.NewError(core.CodeNotFound, "")) {
			m.log.Warn("unreadable supervisor state", "session", id.String(), "err", err)
		}
		return observation{gone: true}
	}
	if st.Ended() {
		return observation{state: &st}
	}
	sctx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	status, err := supervise.NewClient(dir).Status(sctx)
	if err == nil {
		return observation{state: &status.State, alive: true}
	}
	if ctx.Err() != nil || !errors.Is(err, core.NewError(core.CodeUnavailable, "")) {
		// The caller gave up, which says nothing of the supervisor.
		return observation{undecided: true}
	}
	// Unreachable: it may have just recorded the end and removed its socket.
	if again, err := supervise.ReadState(dir); err == nil && again.Ended() {
		return observation{state: &again}
	}
	return observation{state: &st, gone: true}
}

// reconcile brings the session's record up to date with its supervisor.
func (m *Manager) reconcile(ctx context.Context, id core.SessionID) {
	m.mu.Lock()
	rec := m.recs[id]
	if rec == nil || rec.State.Terminal() {
		m.mu.Unlock()
		return
	}
	created := rec.CreatedAt
	m.mu.Unlock()

	obs := m.observe(ctx, id, created)
	if obs.undecided {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if rec.State.Terminal() {
		return
	}
	if st := obs.state; st != nil {
		rec.PID, rec.StartedAt = st.PID, st.StartedAt
	}
	switch {
	case obs.state != nil && obs.state.Ended():
		to, code := classify(rec.StopRequested, *obs.state)
		if !rec.State.CanTransition(to) && rec.State.CanTransition(core.SessionRunning) {
			// A daemon that died after the ready line and before
			// recording running: the agent did run, so it passes
			// through running to its end.
			m.transition(rec, core.SessionRunning, nil, "", nil)
		}
		m.transition(rec, to, code, obs.state.Signal, obs.state.EndedAt)
	case obs.alive:
		m.transition(rec, core.SessionRunning, nil, "", nil)
	case obs.state != nil:
		m.transition(rec, core.SessionLost, nil, "", nil)
	case rec.State == core.SessionStarting:
		// No supervisor state, long after the start: it never ran.
		end := time.Now().UTC().Round(0)
		m.transition(rec, core.SessionFailed, nil, "", &end)
	default:
		m.transition(rec, core.SessionLost, nil, "", nil)
	}
}

// classify maps an ended supervisor state to the session's terminal state
// and exit code: stopped when a stop was requested, else exited; the
// agent's exit code, or 128+N for death by signal N (launcher contract
// v1).
func classify(stopRequested bool, st core.SupervisorState) (core.SessionState, *int) {
	to := core.SessionExited
	if stopRequested {
		to = core.SessionStopped
	}
	code := st.ExitCode
	if code == nil {
		if n, ok := signalNumber(st.Signal); ok {
			c := 128 + n
			code = &c
		}
	}
	if code == nil && to == core.SessionExited {
		return core.SessionFailed, nil
	}
	return to, code
}

// transition moves rec to state to, if the state table allows it, records
// the outcome, queues a report and persists the record. Callers hold mu.
func (m *Manager) transition(rec *record, to core.SessionState, code *int, signal string, ended *time.Time) {
	if rec.State == to {
		return
	}
	if !rec.State.CanTransition(to) {
		m.log.Warn("session state change refused", "session", rec.SessionID.String(), "from", string(rec.State), "to", string(to))
		return
	}
	rec.State = to
	if to.Terminal() {
		rec.ExitCode, rec.Signal, rec.EndedAt = code, signal, ended
	}
	if to == core.SessionRunning && rec.Login != nil {
		rec.Login.Ran = true
	}
	m.queue(rec)
	if err := writeRecord(m.dir(rec.SessionID), rec); err != nil {
		m.log.Error("cannot persist the session record", "session", rec.SessionID.String(), "err", err)
	}
	m.log.Info("session state", "session", rec.SessionID.String(), "state", string(to))
	switch {
	case to.Terminal() && rec.Sync == core.SyncPending:
		m.startFinish(rec)
	case to == core.SessionLost:
		// The end state of a lost session (fix-0012, F-13): it stays lost,
		// its sync pending, as the report contract settles a sync only for
		// an ended session, and its loss is reported once (reregister).
		// Its agent may be gone with the supervisor: the checkout is let go
		// unpushed, with what the agent committed on its branch; the next
		// session on that branch pushes it first (repo.Checkout.Prepare),
		// or a person pushes it by hand.
		m.releaseHold(rec.SessionID)
	}
	if to.Terminal() {
		m.removeClientDir(rec.SessionID)
		if rec.APIKey && m.cfg.APIKeys != nil {
			m.cfg.APIKeys.Release(rec.SessionID)
		}
		if rec.Login.pending() {
			m.endLogin(rec)
		}
		hook("ended")
		if err := m.makeRoom(0); err != nil {
			m.log.Warn("scrollback over its total bound with only live sessions left", "err", err)
		}
	}
}

// queue appends a report of rec's current state and wakes Run. Callers
// hold mu and persist rec.
func (m *Manager) queue(rec *record) {
	rec.Seq++
	r := core.SessionReport{SessionID: rec.SessionID, Seq: rec.Seq, State: rec.State, Sync: rec.Sync}
	if rec.State.Terminal() {
		r.EndedAt = rec.EndedAt
		if rec.State == core.SessionExited || rec.State == core.SessionStopped {
			r.ExitCode = rec.ExitCode
		}
	}
	rec.Pending = append(rec.Pending, r)
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// reregister queues a report of a live session's current state unless the
// last report queued already says it, or the session is lost and the host
// has every report of it: a loss is reported once, by its transition, and
// not again at each daemon start (fix-0012, F-13). Callers hold mu.
func (m *Manager) reregister(rec *record) {
	n := len(rec.Pending)
	if n > 0 && rec.Pending[n-1].State == rec.State {
		return
	}
	if n == 0 && rec.State == core.SessionLost {
		return
	}
	m.queue(rec)
	if err := writeRecord(m.dir(rec.SessionID), rec); err != nil {
		m.log.Error("cannot persist the session record", "session", rec.SessionID.String(), "err", err)
	}
}

// watch follows a live session until it is no longer running: it streams
// the session's output to nowhere, so the end of the stream says at once
// that the session ended or its supervisor died, and reconciles.
func (m *Manager) watch(id core.SessionID) {
	m.mu.Lock()
	if m.watching[id] || m.ctx.Err() != nil {
		m.mu.Unlock()
		return
	}
	m.watching[id] = true
	m.wg.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		defer func() {
			m.mu.Lock()
			delete(m.watching, id)
			m.mu.Unlock()
		}()
		c := supervise.NewClient(m.SessionDir(id))
		for {
			sctx, cancel := context.WithTimeout(m.ctx, statusTimeout)
			st, err := c.Status(sctx)
			cancel()
			if err == nil && !st.State.Ended() {
				_, _ = c.Stream(m.ctx, st.Size, io.Discard)
			}
			if m.ctx.Err() != nil {
				return
			}
			m.reconcile(m.ctx, id)
			m.mu.Lock()
			rec := m.recs[id]
			running := rec != nil && rec.State == core.SessionRunning
			m.mu.Unlock()
			if !running {
				return
			}
			if !sleep(m.ctx, rewatchDelay) {
				return
			}
		}
	}()
}

// Run sends queued reports to the Reporter, oldest first per session,
// until ctx is done. While the host is unreachable it retries with
// backoff; a final refusal drops the report.
func (m *Manager) Run(ctx context.Context) {
	backoff := m.cfg.MinBackoff
	for {
		if m.flush(ctx) {
			backoff = m.cfg.MinBackoff
			select {
			case <-ctx.Done():
				return
			case <-m.kick:
			}
			continue
		}
		if !sleep(ctx, backoff) {
			return
		}
		backoff = min(2*backoff, m.cfg.MaxBackoff)
	}
}

// flush sends every queued report and reports whether all were delivered.
func (m *Manager) flush(ctx context.Context) bool {
	if m.cfg.Reporter == nil {
		return true
	}
	for _, id := range m.ids() {
		for {
			m.mu.Lock()
			rec := m.recs[id]
			if rec == nil || len(rec.Pending) == 0 {
				m.mu.Unlock()
				break
			}
			r := rec.Pending[0]
			if r.State.Terminal() && rec.Login.pending() {
				// The host learns of the end once it has the login: the
				// end would release the loan (ADR-0003 rule 8).
				m.mu.Unlock()
				break
			}
			m.mu.Unlock()
			err := m.cfg.Reporter.ReportSession(ctx, r)
			if ctx.Err() != nil {
				return false
			}
			if err != nil && !finalRefusal(err) {
				level := slog.LevelWarn
				if m.cfg.Link.State().Phase != PhaseReady {
					// Expected while the node connects, as at every daemon
					// start before the tailnet is joined (fix-0012, F-13).
					level = slog.LevelInfo
				}
				m.log.Log(ctx, level, "reporting a session to the host failed; will retry", "session", id.String(), "seq", r.Seq, "err", err)
				return false
			}
			if err != nil {
				m.log.Warn("the host refused a session report; dropped", "session", id.String(), "seq", r.Seq, "state", string(r.State), "err", err)
			}
			hook("reported")
			m.mu.Lock()
			if len(rec.Pending) > 0 && rec.Pending[0].Seq == r.Seq {
				rec.Pending = rec.Pending[1:]
				if err := writeRecord(m.dir(id), rec); err != nil {
					m.log.Error("cannot persist the session record", "session", id.String(), "err", err)
				}
			}
			m.removeIfDone(rec)
			m.mu.Unlock()
		}
	}
	return true
}

func finalRefusal(err error) bool {
	var ce *core.Error
	if !errors.As(err, &ce) {
		return false
	}
	return ce.Code == core.CodeInvalidArgument || ce.Code == core.CodeNotFound || ce.Code == core.CodeConflict
}

// makeRoom keeps the total scrollback bound with room for extra more live
// sessions: every live session may grow to MaxScrollback, so the closed
// sessions' scrollback is deleted, oldest first, until it fits. It is a
// core.CodeUnavailable error when even with every closed session dropped
// there is no room. Callers hold mu.
func (m *Manager) makeRoom(extra int) error {
	type closed struct {
		rec  *record
		at   time.Time
		size int64
	}
	live := extra
	var cs []closed
	var used int64
	for _, rec := range m.recs {
		switch {
		case rec.State == core.SessionStarting || rec.State == core.SessionRunning:
			live++
		case rec.ScrollbackDropped:
		default:
			at := rec.CreatedAt
			if rec.EndedAt != nil {
				at = *rec.EndedAt
			}
			size := scrollbackSize(m.SessionDir(rec.SessionID))
			cs = append(cs, closed{rec, at, size})
			used += size
		}
	}
	sort.Slice(cs, func(i, j int) bool {
		if !cs[i].at.Equal(cs[j].at) {
			return cs[i].at.Before(cs[j].at)
		}
		return cs[i].rec.SessionID.String() < cs[j].rec.SessionID.String()
	})
	need := int64(live) * m.cfg.MaxScrollback
	for len(cs) > 0 && used+need > m.cfg.MaxScrollbackTotal {
		m.dropScrollback(cs[0].rec)
		used -= cs[0].size
		cs = cs[1:]
	}
	if used+need > m.cfg.MaxScrollbackTotal {
		return &core.Error{
			Code: core.CodeUnavailable,
			Message: fmt.Sprintf("no room for another session's scrollback: %d live sessions may each keep %d bytes, %d in total",
				live, m.cfg.MaxScrollback, m.cfg.MaxScrollbackTotal),
			Details: map[string]string{"live": fmt.Sprint(live)},
		}
	}
	return nil
}

// dropScrollback deletes a closed session's scrollback, and the whole
// session once the host has every report of it. Callers hold mu.
func (m *Manager) dropScrollback(rec *record) {
	sv := m.SessionDir(rec.SessionID)
	for _, f := range []string{supervise.ScrollbackFile, supervise.ScrollbackPrevFile} {
		if err := os.Remove(filepath.Join(sv, f)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			m.log.Warn("cannot delete scrollback", "session", rec.SessionID.String(), "err", err)
		}
	}
	rec.ScrollbackDropped = true
	if err := writeRecord(m.dir(rec.SessionID), rec); err != nil {
		m.log.Error("cannot persist the session record", "session", rec.SessionID.String(), "err", err)
	}
	m.log.Info("scrollback dropped to keep the total bound", "session", rec.SessionID.String())
	m.removeIfDone(rec)
}

// removeIfDone forgets a session whose scrollback was dropped, that is not
// live, and whose reports the host has all. Callers hold mu.
func (m *Manager) removeIfDone(rec *record) {
	if !rec.ScrollbackDropped || len(rec.Pending) > 0 || !(rec.State.Terminal() || rec.State == core.SessionLost) {
		return
	}
	if rec.State.Terminal() && rec.Sync == core.SyncPending {
		return // its push has yet to run
	}
	if rec.Login.pending() {
		return // its login has yet to be returned
	}
	if err := os.RemoveAll(m.dir(rec.SessionID)); err != nil {
		m.log.Warn("cannot remove the session directory", "session", rec.SessionID.String(), "err", err)
		return
	}
	delete(m.recs, rec.SessionID)
}

// scrollbackSize is the bytes of scrollback in supervisor directory sv.
func scrollbackSize(sv string) int64 {
	var n int64
	for _, f := range []string{supervise.ScrollbackFile, supervise.ScrollbackPrevFile} {
		if fi, err := os.Lstat(filepath.Join(sv, f)); err == nil {
			n += fi.Size()
		}
	}
	return n
}

// redactArgv returns argv with every secret replaced, as the supervisor
// records it.
func redactArgv(argv, secrets []string) []string {
	out := make([]string, len(argv))
	for i, a := range argv {
		r := supervise.NewRedactor(secrets)
		out[i] = string(append(r.Write([]byte(a)), r.Flush()...))
	}
	return out
}

// ensurePrivateDir creates dir at 0700 if missing and refuses it unless it
// is a real directory with no group or other access.
func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("session directory root: %w", err)
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("session directory root: %w", err)
	}
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("session directory root %s is a symbolic link", dir)
	case !fi.IsDir():
		return fmt.Errorf("session directory root %s is not a directory", dir)
	case fi.Mode().Perm()&0o077 != 0:
		return fmt.Errorf("session directory root %s has mode %s, accessible by group or others", dir, fi.Mode().Perm())
	}
	return nil
}

// readRecord reads dir's session record.
func readRecord(dir string) (*record, error) {
	b, err := os.ReadFile(filepath.Join(dir, recordFile))
	if err != nil {
		return nil, err
	}
	var rec record
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rec); err != nil {
		return nil, fmt.Errorf("decoding %s: %w", filepath.Join(dir, recordFile), err)
	}
	if rec.Version != recordVersion || rec.SessionID.IsZero() || !rec.State.Valid() {
		return nil, fmt.Errorf("%s: not a version %d session record", filepath.Join(dir, recordFile), recordVersion)
	}
	return &rec, nil
}

// writeRecord replaces dir's session record atomically: a 0600 temporary
// file, synced, renamed over the old one, and the directory synced.
func writeRecord(dir string, rec *record) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".session-*.tmp") // 0600
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(append(b, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, recordFile)); err != nil {
		return err
	}
	ok = true
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
