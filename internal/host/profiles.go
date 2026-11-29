package host

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/techspeque/gaia/internal/core"
	"github.com/techspeque/gaia/internal/creds"
	"github.com/techspeque/gaia/internal/store"
)

// Profiles and lending (plan §2.4). A profile names a surface and a pool
// of credentials; a session started with it is lent the first free one. A
// login the client refreshes (core.Surface.Refreshes) is held by one live
// session at a time; any other credential may serve several at once. The
// loan is a row, made with the session's row in one transaction, and ended
// with the session's terminal state (store.SetSessionExit).

// DefaultLendWait is how long a profile start waits for a free credential.
const DefaultLendWait = 10 * time.Minute

// lendPoll is how often a waiting start looks again, besides being woken
// by a loan ending in this process.
const lendPoll = 500 * time.Millisecond

// profileRoutes adds the profile API to mux. On the tailnet only enrolled
// nodes may call it, as for credentials.
func (s *Server) profileRoutes(mux *patternMux) {
	mux.HandleFunc(core.ProfilesPath, s.methods(map[string]handler{
		http.MethodGet:  s.listProfilesHTTP,
		http.MethodPost: s.addProfileHTTP,
	}))
	mux.HandleFunc(core.ProfilesPath+"/{name}", s.methods(map[string]handler{
		http.MethodDelete: s.removeProfileHTTP,
	}))
}

func (s *Server) listProfilesHTTP(r *http.Request) (any, error) {
	if _, err := s.machine(r); err != nil {
		return nil, err
	}
	l, err := s.ListProfiles(r.Context())
	if err != nil {
		return nil, err
	}
	return core.ListProfilesResponse{Profiles: l}, nil
}

func (s *Server) addProfileHTTP(r *http.Request) (any, error) {
	var req core.AddProfileRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	m, err := s.machine(r)
	if err != nil {
		return nil, err
	}
	p, err := s.AddProfile(r.Context(), req, m)
	if err != nil {
		return nil, err
	}
	return core.AddProfileResponse{Profile: p}, nil
}

func (s *Server) removeProfileHTTP(r *http.Request) (any, error) {
	m, err := s.machine(r)
	if err != nil {
		return nil, err
	}
	p, err := s.RemoveProfile(r.Context(), r.PathValue("name"), m)
	if err != nil {
		return nil, err
	}
	return core.RemoveProfileResponse{Profile: p}, nil
}

// ListProfiles returns every profile, by name, with its pool as credential
// names in pool order.
func (s *Server) ListProfiles(ctx context.Context) ([]core.Profile, error) {
	rows, err := s.st.ListProfiles(ctx)
	if err != nil {
		return nil, err
	}
	names, err := s.credentialNames(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]core.Profile, 0, len(rows))
	for _, p := range rows {
		out = append(out, apiProfile(p, names))
	}
	return out, nil
}

// AddProfile records the profile req describes. A pool credential that does
// not exist is core.CodeNotFound; a pool that mixes kinds or providers, or
// holds a subscription bound to another client, is core.CodeInvalidArgument;
// a name already taken is core.CodeConflict.
func (s *Server) AddProfile(ctx context.Context, req core.AddProfileRequest, machine string) (core.Profile, error) {
	if err := req.Validate(); err != nil {
		return core.Profile{}, err
	}
	pool := make([]core.CredentialID, 0, len(req.Pool))
	for _, name := range req.Pool {
		c, err := s.st.GetCredentialByName(ctx, name)
		if isNotFound(err) {
			return core.Profile{}, &core.Error{
				Code:    core.CodeNotFound,
				Message: fmt.Sprintf("no credential named %q; gaia creds list lists them", name),
				Details: map[string]string{"credential": name},
			}
		}
		if err != nil {
			return core.Profile{}, err
		}
		pool = append(pool, c.ID)
	}
	if _, err := s.st.GetProfileByName(ctx, req.Name); err == nil {
		return core.Profile{}, &core.Error{
			Code:    core.CodeConflict,
			Message: fmt.Sprintf("a profile named %q already exists; remove it first with gaia profiles remove %s", req.Name, req.Name),
			Details: map[string]string{"name": req.Name},
		}
	} else if !isNotFound(err) {
		return core.Profile{}, err
	}
	id, err := newProfileID()
	if err != nil {
		return core.Profile{}, err
	}
	now := s.opts.Now().UTC()
	row := store.Profile{
		ID: id, Name: req.Name, Surface: req.Surface, Pool: pool, Argv: req.Argv, Env: req.Env,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := s.st.CreateProfile(ctx, row); err != nil {
		return core.Profile{}, err
	}
	names, err := s.credentialNames(ctx)
	if err != nil {
		return core.Profile{}, err
	}
	s.log.Info("profile added", "id", id.String(), "name", row.Name, "surface", string(row.Surface),
		"pool", len(pool), "machine", machine)
	return apiProfile(row, names), nil
}

// RemoveProfile removes the profile called name. Sessions started with it
// keep their loans until they end.
func (s *Server) RemoveProfile(ctx context.Context, name, machine string) (core.Profile, error) {
	if err := core.ValidProfileName(name); err != nil {
		return core.Profile{}, err
	}
	row, err := s.st.GetProfileByName(ctx, name)
	if err != nil {
		return core.Profile{}, err
	}
	names, err := s.credentialNames(ctx)
	if err != nil {
		return core.Profile{}, err
	}
	if err := s.st.DeleteProfile(ctx, row.ID); err != nil {
		return core.Profile{}, err
	}
	s.log.Info("profile removed", "id", row.ID.String(), "name", row.Name, "machine", machine)
	return apiProfile(row, names), nil
}

// credentialNames maps every credential's id to its name.
func (s *Server) credentialNames(ctx context.Context) (map[core.CredentialID]string, error) {
	rows, err := s.st.ListCredentials(ctx)
	if err != nil {
		return nil, err
	}
	m := make(map[core.CredentialID]string, len(rows))
	for _, c := range rows {
		m[c.ID] = c.Name
	}
	return m, nil
}

// apiProfile converts a stored profile; names gives each pool credential's
// name (its id for one no longer stored, which a pool cannot name).
func apiProfile(p store.Profile, names map[core.CredentialID]string) core.Profile {
	out := core.Profile{ID: p.ID, Name: p.Name, Surface: p.Surface, Pool: make([]string, 0, len(p.Pool)),
		Argv: p.Argv, Env: p.Env}
	for _, id := range p.Pool {
		n := names[id]
		if n == "" {
			n = id.String()
		}
		out.Pool = append(out.Pool, n)
	}
	if out.Argv == nil {
		out.Argv = []string{}
	}
	if out.Env == nil {
		out.Env = map[string]string{}
	}
	return out
}

// profileStart is a profile start resolved: the argv to run and the pool
// to lend from, in order. apiKey is set for a pool of API keys: the
// provider whose route its sessions reach (core.LookupAPIKeyInjection).
type profileStart struct {
	profile    store.Profile
	argv       []string
	candidates []store.LoanCandidate
	poolNames  []string
	apiKey     string
}

// rejected is a profile start refused: reason profile_rejected (exit 92).
func rejected(code core.ErrorCode, profile, msg string, kv ...string) error {
	d := map[string]string{"profile": profile}
	for i := 0; i+1 < len(kv); i += 2 {
		d[kv[i]] = kv[i+1]
	}
	return (&core.Error{Code: code, Message: msg, Details: d}).WithReason(core.ExitProfileRejected)
}

// resolveProfile checks a start with req.Profile before anything is
// recorded: the profile exists, argv (or the profile's default) runs the
// surface's client, the store is open and every pool credential's secret
// reads; a pool of API keys must be of a provider the surface takes a key
// of (core.LookupAPIKeyInjection). Each refusal is reason
// profile_rejected, except a start with no argv for a profile with no
// default, which is reason usage.
func (s *Server) resolveProfile(ctx context.Context, req core.StartSessionRequest) (profileStart, error) {
	name := req.Profile
	p, err := s.st.GetProfileByName(ctx, name)
	if isNotFound(err) {
		return profileStart{}, rejected(core.CodeNotFound, name,
			fmt.Sprintf("no profile named %q; gaia profiles list lists them", name))
	}
	if err != nil {
		return profileStart{}, err
	}
	argv := req.Argv
	if len(argv) == 0 {
		if len(p.Argv) == 0 {
			return profileStart{}, (&core.Error{
				Code:    core.CodeInvalidArgument,
				Message: fmt.Sprintf("profile %q has no default argv; put the agent's argv after --", name),
				Details: map[string]string{"profile": name},
			}).WithReason(core.ExitUsage)
		}
		argv = append([]string(nil), p.Argv...)
	}
	surface, ok := core.LookupSurface(p.Surface)
	if !ok {
		return profileStart{}, rejected(core.CodeInvalidArgument, name,
			fmt.Sprintf("profile %q names surface %q, which this host does not know", name, p.Surface))
	}
	if got := ClientName(argv[0]); got != surface.Client {
		return profileStart{}, rejected(core.CodeInvalidArgument, name,
			fmt.Sprintf("profile %q runs %s (surface %s), not %q", name, surface.Client, surface.Name, argv[0]),
			"argv0", argv[0], "surface", string(surface.Name))
	}
	rows := make([]store.Credential, 0, len(p.Pool))
	for _, id := range p.Pool {
		c, err := s.st.GetCredential(ctx, id)
		if isNotFound(err) {
			return profileStart{}, rejected(core.CodeNotFound, name,
				fmt.Sprintf("a credential of profile %q is gone (id %s); add it again or change the profile", name, id))
		}
		if err != nil {
			return profileStart{}, err
		}
		rows = append(rows, c)
	}
	apiKey := ""
	for _, c := range rows {
		if c.Kind != core.KindAPIKey {
			continue
		}
		if _, ok := core.LookupAPIKeyInjection(surface.Name, c.Provider); !ok {
			// Started without its credential the agent would use whatever
			// the node has: refused instead.
			return profileStart{}, rejected(core.CodeInvalidArgument, name,
				fmt.Sprintf("profile %q cannot start: surface %s takes no API key of provider %s", name, surface.Name, c.Provider),
				"surface", string(surface.Name), "provider", c.Provider, "credential", c.Name)
		}
		apiKey = c.Provider
	}
	s.credMu.Lock()
	b, err := s.openForWrite(ctx)
	s.credMu.Unlock()
	if errors.Is(err, creds.ErrLocked) {
		return profileStart{}, rejected(core.CodeUnavailable, name,
			fmt.Sprintf("profile %q cannot be lent a credential: the credential store is locked; run gaia unlock on the host", name))
	}
	if err != nil {
		return profileStart{}, rejected(core.CodeUnavailable, name,
			fmt.Sprintf("profile %q cannot be lent a credential: the credential store does not open: %s", name, errMessage(err)))
	}
	out := profileStart{profile: p, argv: argv, apiKey: apiKey}
	for _, c := range rows {
		if c.Backend != b.Name() {
			return profileStart{}, rejected(core.CodeUnavailable, name,
				fmt.Sprintf("credential %q of profile %q is held by backend %q, which this host does not run", c.Name, name, c.Backend),
				"credential", c.Name)
		}
		if _, err := b.Get(ctx, c.BackendRef); err != nil {
			if errors.Is(err, creds.ErrLocked) {
				return profileStart{}, rejected(core.CodeUnavailable, name,
					fmt.Sprintf("profile %q cannot be lent a credential: the credential store is locked; run gaia unlock on the host", name))
			}
			msg := fmt.Sprintf("credential %q of profile %q cannot be read: %s; rotate it with gaia creds rotate %s",
				c.Name, name, errMessage(err), c.Name)
			if isNotFound(err) {
				msg = fmt.Sprintf("credential %q of profile %q is gone from the credential store; rotate it with gaia creds rotate %s",
					c.Name, name, c.Name)
			}
			return profileStart{}, rejected(core.CodeNotFound, name, msg, "credential", c.Name)
		}
		out.candidates = append(out.candidates, store.LoanCandidate{
			ID: c.ID, Exclusive: c.Kind == core.KindSubscription && surface.Refreshes,
		})
		out.poolNames = append(out.poolNames, c.Name)
	}
	return out, nil
}

// nodeProfile is the profile part of a start request for a session lent
// credential lent from ps's pool, to run argv0. A subscription's secret
// is read from the store (the backend registers it with the redactor
// before returning it) and goes with the variable of the surface's
// injection and its configuration-directory variable, or, for a
// directory-form injection, with StoreDir set; a subscription of a
// surface with no injection sends no secret. An API key is never sent:
// its profile names the provider and the variables of the surface's
// API-key injection, and start puts the session token in it. argv0 is
// checked against the credential's client again just before the secret
// is read (ADR-0003 rule 1). Every refusal is reason profile_rejected.
func (s *Server) nodeProfile(ctx context.Context, ps profileStart, lent core.CredentialID, argv0 string) (*core.NodeProfile, error) {
	name := ps.profile.Name
	surface, ok := core.LookupSurface(ps.profile.Surface)
	if !ok {
		return nil, rejected(core.CodeInvalidArgument, name,
			fmt.Sprintf("profile %q names surface %q, which this host does not know", name, ps.profile.Surface))
	}
	out := &core.NodeProfile{Surface: surface.Name, Client: surface.Client, Env: ps.profile.Env}
	c, err := s.st.GetCredential(ctx, lent)
	if err != nil {
		return nil, rejected(core.CodeNotFound, name,
			fmt.Sprintf("the credential lent to profile %q (id %s) cannot be read: %s", name, lent, errMessage(err)))
	}
	if c.Kind == core.KindAPIKey {
		in, ok := core.LookupAPIKeyInjection(surface.Name, c.Provider)
		if !ok {
			return nil, rejected(core.CodeInvalidArgument, name,
				fmt.Sprintf("profile %q cannot start: surface %s takes no API key of provider %s", name, surface.Name, c.Provider),
				"surface", string(surface.Name), "provider", c.Provider, "credential", c.Name)
		}
		out.Provider, out.SecretVar, out.ConfigDirVar = in.Provider, in.SecretVar, in.ConfigDirVar
		return out, nil
	}
	if c.Kind != core.KindSubscription {
		return out, nil
	}
	if got := ClientName(argv0); got != c.Client || got != surface.Client {
		return nil, rejected(core.CodeInvalidArgument, name,
			fmt.Sprintf("credential %q is a subscription of client %s, not of %q", c.Name, c.Client, argv0),
			"credential", c.Name, "argv0", argv0)
	}
	in, ok := core.LookupInjection(surface.Name, core.KindSubscription)
	if !ok {
		// No injection for this surface: the secret is not sent.
		return out, nil
	}
	s.credMu.Lock()
	b, err := s.openForWrite(ctx)
	var secret core.Secret
	if err == nil {
		if c.Backend != b.Name() {
			err = fmt.Errorf("it is held by backend %q, which this host does not run", c.Backend)
		} else {
			secret, err = b.Get(ctx, c.BackendRef)
		}
	}
	s.credMu.Unlock()
	if err == nil && secret.Empty() {
		err = errors.New("its secret is empty")
	}
	if err != nil {
		msg := fmt.Sprintf("credential %q of profile %q cannot be read: %s", c.Name, name, errMessage(err))
		if errors.Is(err, creds.ErrLocked) {
			msg = fmt.Sprintf("profile %q cannot be lent a credential: the credential store is locked; run gaia unlock on the host", name)
		}
		return nil, rejected(core.CodeUnavailable, name, msg, "credential", c.Name)
	}
	// The backend registered the value; this host's logs need it whatever
	// the backend, and an opaque login's strings too (core.SecretStrings).
	s.registerLogin(secret.Reveal())
	out.SecretVar, out.ConfigDirVar, out.StoreDir = in.SecretVar, in.ConfigDirVar, in.DirectoryForm()
	out.Secret = core.NewSecretPayload(secret)
	return out, nil
}

// ClientName is the client argv0 runs: its base name, after the last '/'
// or '\', without a trailing ".exe" in any case.
func ClientName(argv0 string) string { return core.ClientName(argv0) }

// lend records row with a loan from ps's pool: the first free credential.
// With none free and wait false it returns at once with the
// core.DetailCredentialBusy error; with wait it tries again whenever a
// loan ends, and at least every lendPoll, until Options.LendWait has
// passed. Every refusal records nothing.
func (s *Server) lend(ctx context.Context, row store.Session, ps profileStart, wait bool) (core.CredentialID, error) {
	pool := strings.Join(ps.poolNames, ", ")
	name := ps.profile.Name
	var deadline <-chan time.Time
	if wait {
		t := time.NewTimer(s.opts.LendWait)
		defer t.Stop()
		deadline = t.C
	}
	logged := false
	for {
		woken := s.loanWaiter()
		row.StartedAt = s.opts.Now().UTC()
		id, err := s.st.CreateSessionWithLoan(ctx, row, ps.candidates)
		if !errors.Is(err, store.ErrNoFreeCredential) {
			return id, err
		}
		if !wait {
			return id, rejected(core.CodeUnavailable, name,
				fmt.Sprintf("no credential of profile %q's pool (%s) is free", name, pool),
				core.DetailCredentialBusy, "true", core.DetailPool, pool, core.DetailWait, s.opts.LendWait.String())
		}
		if !logged {
			s.log.Info("session start waiting for a free credential", "profile", name, "wait", s.opts.LendWait.String())
			logged = true
		}
		poll := time.NewTimer(lendPoll)
		select {
		case <-ctx.Done():
			poll.Stop()
			return id, ctx.Err()
		case <-deadline:
			poll.Stop()
			s.log.Warn("no credential came free for a session start", "profile", name, "wait", s.opts.LendWait.String())
			return id, rejected(core.CodeUnavailable, name,
				fmt.Sprintf("no credential of profile %q's pool (%s) came free within %s", name, pool, s.opts.LendWait),
				core.DetailPool, pool, core.DetailWait, s.opts.LendWait.String())
		case <-woken:
		case <-poll.C:
		}
		poll.Stop()
	}
}

// loanWaiter returns a channel closed when a loan next ends.
func (s *Server) loanWaiter() <-chan struct{} {
	s.loanMu.Lock()
	defer s.loanMu.Unlock()
	if s.loanCh == nil {
		s.loanCh = make(chan struct{})
	}
	return s.loanCh
}

// loanEnded wakes every start waiting for a credential.
func (s *Server) loanEnded() {
	s.loanMu.Lock()
	defer s.loanMu.Unlock()
	if s.loanCh != nil {
		close(s.loanCh)
		s.loanCh = nil
	}
}

// releaseLoan ends the loan the session with id holds, and reports whether
// it held one. A failure is logged.
func (s *Server) releaseLoan(ctx context.Context, id core.SessionID) bool {
	ended, err := s.st.EndLoan(context.WithoutCancel(ctx), id, s.opts.Now().UTC())
	if err != nil {
		s.log.Warn("ending a credential loan", "id", id.String(), "err", err)
		return false
	}
	if ended {
		s.log.Info("credential loan released", "id", id.String())
		s.loanEnded()
	}
	return ended
}

// credentialOf is the name a session's loan shows: the credential's name,
// its id once it is removed, "" with no loan.
func credentialOf(l store.Loan, ok bool) string {
	switch {
	case !ok:
		return ""
	case l.CredentialName != "":
		return l.CredentialName
	}
	return l.CredentialID.String()
}

func errMessage(err error) string {
	var ce *core.Error
	if errors.As(err, &ce) {
		return ce.Message
	}
	return err.Error()
}

func newProfileID() (core.ProfileID, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return core.ProfileID{}, err
	}
	return core.NewProfileID(b), nil
}
