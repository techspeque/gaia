package host

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"time"

	"github.com/techspeque/gaia/internal/core"
	"github.com/techspeque/gaia/internal/creds"
	"github.com/techspeque/gaia/internal/store"
)

// The credential service (plan §2.3). Credentials are added, listed,
// rotated and removed on the local socket and, for enrolled nodes, on the
// tailnet. No route returns a secret: the one read of a secret is
// CredentialSecret, in process. The store is unlocked and given a
// passphrase on the local socket only.
//
// Every request that carries a secret registers it with
// Options.Registrar as the first act after decoding. No handler logs a
// request body.

// credentialRoutes adds the credential API to mux, and on the socket the
// store's own routes.
func (s *Server) credentialRoutes(mux *patternMux, socket bool) {
	mux.HandleFunc(core.CredentialsPath, s.methods(map[string]handler{
		http.MethodGet:  s.listCredentialsHTTP,
		http.MethodPost: s.addCredentialHTTP,
	}))
	// A method pattern, so that DELETE of a credential named "events"
	// still reaches the {name} route.
	mux.HandleFunc(http.MethodGet+" "+core.CredentialEventsPath, s.methods(map[string]handler{
		http.MethodGet: s.listCredentialEventsHTTP,
	}))
	mux.HandleFunc(http.MethodGet+" "+core.CredentialsWritablePath, s.methods(map[string]handler{
		http.MethodGet: s.credentialsWritableHTTP,
	}))
	mux.HandleFunc(core.CredentialsPath+"/{name}", s.methods(map[string]handler{
		http.MethodDelete: s.removeCredentialHTTP,
	}))
	mux.HandleFunc(core.CredentialsPath+"/{name}/rotate", s.methods(map[string]handler{
		http.MethodPost: s.rotateCredentialHTTP,
	}))
	if socket {
		mux.HandleFunc(core.StorePath, s.methods(map[string]handler{http.MethodGet: s.storeStatusHTTP}))
		mux.HandleFunc(core.StoreUnlockPath, s.methods(map[string]handler{http.MethodPost: s.unlockHTTP}))
		mux.HandleFunc(core.StorePassphrasePath, s.methods(map[string]handler{http.MethodPost: s.setPassphraseHTTP}))
	}
}

// machine names where a credential request came from: the enrolled node
// behind a tailnet request, else this host. A tailnet peer that is not a
// registered node is refused.
func (s *Server) machine(r *http.Request) (string, error) {
	if _, ok := peerFrom(r); !ok {
		return s.opts.Name, nil
	}
	ident, _, err := peerIdentity(r)
	if err != nil {
		return "", err
	}
	n, found, err := s.findByIdentity(r.Context(), ident)
	if err != nil {
		return "", err
	}
	if !found {
		s.log.Warn("credential request refused: the peer is not an enrolled node", "remote_addr", r.RemoteAddr)
		return "", core.NewError(core.CodeForbidden, "credentials are managed from the host or an enrolled node")
	}
	return n.Name, nil
}

func (s *Server) listCredentialsHTTP(r *http.Request) (any, error) {
	if _, err := s.machine(r); err != nil {
		return nil, err
	}
	l, err := s.ListCredentials(r.Context())
	if err != nil {
		return nil, err
	}
	return core.ListCredentialsResponse{Credentials: l}, nil
}

func (s *Server) listCredentialEventsHTTP(r *http.Request) (any, error) {
	if _, err := s.machine(r); err != nil {
		return nil, err
	}
	l, err := s.ListCredentialEvents(r.Context())
	if err != nil {
		return nil, err
	}
	return core.ListCredentialEventsResponse{Events: l}, nil
}

func (s *Server) addCredentialHTTP(r *http.Request) (any, error) {
	var req core.AddCredentialRequest
	err := decode(r, &req)
	s.register(req.Secret.Secret()) // first, before any other use
	if err != nil {
		return nil, err
	}
	m, err := s.machine(r)
	if err != nil {
		return nil, err
	}
	c, err := s.AddCredential(r.Context(), req, m)
	if err != nil {
		return nil, err
	}
	return core.AddCredentialResponse{Credential: c}, nil
}

func (s *Server) rotateCredentialHTTP(r *http.Request) (any, error) {
	var req core.RotateCredentialRequest
	err := decode(r, &req)
	s.register(req.Secret.Secret())
	if err != nil {
		return nil, err
	}
	m, err := s.machine(r)
	if err != nil {
		return nil, err
	}
	c, err := s.RotateCredential(r.Context(), r.PathValue("name"), req, m)
	if err != nil {
		return nil, err
	}
	return core.RotateCredentialResponse{Credential: c}, nil
}

func (s *Server) removeCredentialHTTP(r *http.Request) (any, error) {
	m, err := s.machine(r)
	if err != nil {
		return nil, err
	}
	c, err := s.RemoveCredential(r.Context(), r.PathValue("name"), m)
	if err != nil {
		return nil, err
	}
	return core.RemoveCredentialResponse{Credential: c}, nil
}

func (s *Server) credentialsWritableHTTP(r *http.Request) (any, error) {
	if _, err := s.machine(r); err != nil {
		return nil, err
	}
	if err := s.CredentialsWritable(r.Context()); err != nil {
		return nil, err
	}
	return struct{}{}, nil
}

func (s *Server) storeStatusHTTP(r *http.Request) (any, error) {
	return s.StoreStatus(r.Context())
}

func (s *Server) unlockHTTP(r *http.Request) (any, error) {
	var req core.UnlockRequest
	err := decode(r, &req)
	s.register(req.Passphrase.Secret())
	if err != nil {
		return nil, err
	}
	return s.Unlock(r.Context(), req.Passphrase.Secret())
}

func (s *Server) setPassphraseHTTP(r *http.Request) (any, error) {
	var req core.SetPassphraseRequest
	err := decode(r, &req)
	s.register(req.Passphrase.Secret())
	if err != nil {
		return nil, err
	}
	return s.SetPassphrase(r.Context(), req.Passphrase.Secret())
}

// register gives v to the redactor; an empty v is ignored by it.
func (s *Server) register(v core.Secret) {
	if s.opts.Registrar != nil {
		s.opts.Registrar.Register(v)
	}
}

// vault returns the built-in store, or the error that there is none.
func (s *Server) vault() (*creds.Builtin, error) {
	if s.opts.Credentials == nil {
		return nil, core.NewError(core.CodeUnavailable, "this host has no credential store")
	}
	return s.opts.Credentials, nil
}

// OpenCredentials is run once at host start. A store sealed with the key
// file is unlocked from it with no input; a store sealed with a passphrase
// stays locked until Unlock; a store with nothing in it stays closed until
// the first credential write unlocks it with the key file, which makes the
// key file then. It returns the store's status; an error is a key file
// that is missing or refused, and leaves the store locked: the host keeps
// running, and the next write tries the key file again.
func (s *Server) OpenCredentials(ctx context.Context) (core.StoreStatus, error) {
	s.credMu.Lock()
	defer s.credMu.Unlock()
	b, err := s.vault()
	if err != nil {
		return core.StoreStatus{}, err
	}
	src, err := b.Sealed(ctx)
	if err != nil {
		return core.StoreStatus{Locked: true}, err
	}
	if src == creds.SourceKeyFile {
		if err := b.Unlock(ctx, s.opts.KeyFile); err != nil {
			return core.StoreStatus{Locked: true, Source: src}, err
		}
	}
	return core.StoreStatus{Locked: b.Locked(), Source: src}, nil
}

// StoreStatus reports whether the store is locked and what it is sealed
// with.
func (s *Server) StoreStatus(ctx context.Context) (core.StoreStatus, error) {
	b, err := s.vault()
	if err != nil {
		return core.StoreStatus{}, err
	}
	src, err := b.Sealed(ctx)
	if err != nil {
		return core.StoreStatus{}, err
	}
	return core.StoreStatus{Locked: b.Locked(), Source: src}, nil
}

// CredentialsWritable reports, changing nothing, the error openForWrite
// would give: nil for an unlocked store, the locked error for a locked
// passphrase store, else the key file's own check (creds.KeyFile.Check
// for an empty store, which the first write seals under a new key file;
// the key file read for a store sealed with it). No key file or directory
// is created and the store is not unlocked.
func (s *Server) CredentialsWritable(ctx context.Context) error {
	s.credMu.Lock()
	defer s.credMu.Unlock()
	b, err := s.vault()
	if err != nil {
		return err
	}
	if !b.Locked() {
		return nil
	}
	src, err := b.Sealed(ctx)
	if err != nil {
		return err
	}
	switch src {
	case creds.SourcePassphrase:
		return creds.LockedError()
	case creds.SourceKeyFile:
		key, err := s.opts.KeyFile.KEK(nil)
		clear(key)
		return err
	}
	return s.opts.KeyFile.Check()
}

// openForWrite returns the store unlocked for a write, or the error why it
// cannot be: the locked error for a passphrase store not yet unlocked, the
// key file's error for a key file store whose key file is missing or
// refused. A store with nothing in it is unlocked with the key file, which
// creates it. Callers hold credMu.
func (s *Server) openForWrite(ctx context.Context) (*creds.Builtin, error) {
	b, err := s.vault()
	if err != nil {
		return nil, err
	}
	if !b.Locked() {
		return b, nil
	}
	src, err := b.Sealed(ctx)
	if err != nil {
		return nil, err
	}
	if src == creds.SourcePassphrase {
		return nil, creds.LockedError()
	}
	if err := b.Unlock(ctx, s.opts.KeyFile); err != nil {
		return nil, err
	}
	s.log.Info("credential store unlocked with the key file", "key_file", s.opts.KeyFile.Path)
	return b, nil
}

// Unlock unlocks a store sealed with a passphrase. A wrong passphrase is
// the store's ErrWrongKey (unauthorized); a store not sealed with a
// passphrase is core.CodeInvalidArgument.
func (s *Server) Unlock(ctx context.Context, pass core.Secret) (core.StoreStatus, error) {
	s.register(pass)
	s.credMu.Lock()
	defer s.credMu.Unlock()
	b, err := s.vault()
	if err != nil {
		return core.StoreStatus{}, err
	}
	if pass.Empty() {
		return core.StoreStatus{}, core.NewError(core.CodeInvalidArgument, "the passphrase is empty")
	}
	src, err := b.Sealed(ctx)
	if err != nil {
		return core.StoreStatus{}, err
	}
	if src != creds.SourcePassphrase {
		msg := "the credential store has no passphrase: it opens with its key file; set one with gaia unlock --set-passphrase"
		if src == core.StoreSourceNone {
			msg = "the credential store holds nothing yet and has no passphrase; set one with gaia unlock --set-passphrase"
		}
		return core.StoreStatus{}, &core.Error{Code: core.CodeInvalidArgument, Message: msg,
			Details: map[string]string{"source": src}}
	}
	if !b.Locked() {
		return core.StoreStatus{Locked: false, Source: src}, nil
	}
	if err := b.Unlock(ctx, s.passphrase(pass)); err != nil {
		s.log.Warn("credential store unlock refused", "err", err)
		return core.StoreStatus{}, err
	}
	s.log.Info("credential store unlocked with the passphrase")
	return core.StoreStatus{Locked: false, Source: src}, nil
}

// SetPassphrase seals the store under pass from now on. A store with
// nothing in it is created under the passphrase, so no key file is made;
// an unlocked store has its data key re-wrapped, and when it was sealed
// with the key file, the key file is removed so that it no longer opens
// the store. A locked store is the locked error.
func (s *Server) SetPassphrase(ctx context.Context, pass core.Secret) (core.StoreStatus, error) {
	s.register(pass)
	s.credMu.Lock()
	defer s.credMu.Unlock()
	b, err := s.vault()
	if err != nil {
		return core.StoreStatus{}, err
	}
	if pass.Empty() {
		return core.StoreStatus{}, core.NewError(core.CodeInvalidArgument, "the passphrase is empty")
	}
	src, err := b.Sealed(ctx)
	if err != nil {
		return core.StoreStatus{}, err
	}
	p := s.passphrase(pass)
	if src == core.StoreSourceNone {
		if err := b.Unlock(ctx, p); err != nil {
			return core.StoreStatus{}, err
		}
		s.log.Info("credential store created under a passphrase")
		return core.StoreStatus{Source: creds.SourcePassphrase}, nil
	}
	if src == creds.SourceKeyFile && b.Locked() {
		// Its key file failed at start; it may be back.
		if err := b.Unlock(ctx, s.opts.KeyFile); err != nil {
			return core.StoreStatus{}, err
		}
	}
	if err := b.Rewrap(ctx, p); err != nil {
		return core.StoreStatus{}, err
	}
	st := core.StoreStatus{Source: creds.SourcePassphrase}
	if src == creds.SourceKeyFile {
		err := os.Remove(s.opts.KeyFile.Path)
		switch {
		case err == nil:
			st.KeyFileRemoved = true
		case !errors.Is(err, fs.ErrNotExist):
			s.log.Error("the store now needs the passphrase, but its old key file could not be removed; remove it by hand",
				"key_file", s.opts.KeyFile.Path, "err", err)
		}
	}
	s.log.Info("credential store passphrase set", "from", src, "key_file_removed", st.KeyFileRemoved)
	return st, nil
}

func (s *Server) passphrase(v core.Secret) creds.Passphrase {
	return creds.Passphrase{Value: v, Params: s.opts.Argon2}
}

// ListCredentials returns every credential's metadata, by name. It needs
// no unlocked store.
func (s *Server) ListCredentials(ctx context.Context) ([]core.Credential, error) {
	rows, err := s.st.ListCredentials(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]core.Credential, 0, len(rows))
	for _, c := range rows {
		out = append(out, apiCredential(c))
	}
	return out, nil
}

// ListCredentialEvents returns every credential event, oldest first.
func (s *Server) ListCredentialEvents(ctx context.Context) ([]core.CredentialEvent, error) {
	rows, err := s.st.ListCredentialEvents(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]core.CredentialEvent, 0, len(rows))
	for _, e := range rows {
		out = append(out, core.CredentialEvent{
			CredentialID: e.CredentialID, Credential: e.CredentialName,
			Action: e.Action, Machine: e.Machine, At: e.At,
		})
	}
	return out, nil
}

// AddCredential stores req's secret in the built-in store and records the
// credential, and an add event naming machine. A name already taken is
// core.CodeConflict and touches no secret.
func (s *Server) AddCredential(ctx context.Context, req core.AddCredentialRequest, machine string) (core.Credential, error) {
	s.register(req.Secret.Secret())
	if err := req.Validate(); err != nil {
		return core.Credential{}, err
	}
	s.credMu.Lock()
	defer s.credMu.Unlock()
	if _, err := s.st.GetCredentialByName(ctx, req.Name); err == nil {
		return core.Credential{}, nameTaken(req.Name)
	} else if !isNotFound(err) {
		return core.Credential{}, err
	}
	b, err := s.openForWrite(ctx)
	if err != nil {
		return core.Credential{}, err
	}
	id, err := newCredentialID()
	if err != nil {
		return core.Credential{}, err
	}
	ref, err := b.Put(ctx, id, req.Secret.Secret())
	if err != nil {
		return core.Credential{}, err
	}
	now := s.opts.Now().UTC()
	row := store.Credential{
		ID: id, Name: req.Name, Kind: req.Kind, Provider: req.Provider, Client: req.Client,
		Backend: b.Name(), BackendRef: ref, CreatedAt: now,
	}
	if req.ExpiresAt != nil {
		row.ExpiresAt = req.ExpiresAt.UTC()
	}
	if err := s.st.CreateCredential(ctx, row); err != nil {
		if derr := b.Delete(context.WithoutCancel(ctx), ref); derr != nil {
			s.log.Error("a sealed secret is left without its credential", "id", id.String(), "err", derr)
		}
		return core.Credential{}, err
	}
	s.event(ctx, row, core.CredentialAdded, machine, now)
	s.log.Info("credential added", "id", id.String(), "name", row.Name, "kind", string(row.Kind),
		"provider", row.Provider, "machine", machine)
	return apiCredential(row), nil
}

// RotateCredential replaces the secret of the credential called name,
// sets its rotation time and its expiry from req (nil clears it), and
// records a rotate event naming machine.
func (s *Server) RotateCredential(ctx context.Context, name string, req core.RotateCredentialRequest, machine string) (core.Credential, error) {
	s.register(req.Secret.Secret())
	if err := core.ValidCredentialName(name); err != nil {
		return core.Credential{}, err
	}
	if err := req.Validate(); err != nil {
		return core.Credential{}, err
	}
	s.credMu.Lock()
	defer s.credMu.Unlock()
	row, err := s.st.GetCredentialByName(ctx, name)
	if err != nil {
		return core.Credential{}, err
	}
	b, err := s.backendFor(ctx, row)
	if err != nil {
		return core.Credential{}, err
	}
	if err := b.Rotate(ctx, row.BackendRef, req.Secret.Secret()); err != nil {
		return core.Credential{}, err
	}
	now := s.opts.Now().UTC()
	row.RotatedAt = now
	row.ExpiresAt = time.Time{}
	if req.ExpiresAt != nil {
		row.ExpiresAt = req.ExpiresAt.UTC()
	}
	if err := s.st.UpdateCredential(ctx, row); err != nil {
		return core.Credential{}, err
	}
	s.event(ctx, row, core.CredentialRotated, machine, now)
	s.log.Info("credential rotated", "id", row.ID.String(), "name", row.Name, "machine", machine)
	return apiCredential(row), nil
}

// RemoveCredential removes the credential called name and its secret, and
// records a remove event naming machine. A credential a profile's pool
// names is core.CodeConflict, and a locked store the locked error; in
// both cases nothing changes.
func (s *Server) RemoveCredential(ctx context.Context, name, machine string) (core.Credential, error) {
	if err := core.ValidCredentialName(name); err != nil {
		return core.Credential{}, err
	}
	s.credMu.Lock()
	defer s.credMu.Unlock()
	row, err := s.st.GetCredentialByName(ctx, name)
	if err != nil {
		return core.Credential{}, err
	}
	b, err := s.backendFor(ctx, row)
	if err != nil {
		return core.Credential{}, err
	}
	if err := s.st.DeleteCredential(ctx, row.ID); err != nil {
		return core.Credential{}, err
	}
	if err := b.Delete(context.WithoutCancel(ctx), row.BackendRef); err != nil && !isNotFound(err) {
		s.log.Error("credential removed, but its sealed secret was not", "id", row.ID.String(), "err", err)
	}
	now := s.opts.Now().UTC()
	s.event(ctx, row, core.CredentialRemoved, machine, now)
	s.log.Info("credential removed", "id", row.ID.String(), "name", row.Name, "machine", machine)
	return apiCredential(row), nil
}

// CredentialSecret returns the secret of the credential called name, for
// lending to a session. It is on no route. A locked store is the locked
// error.
func (s *Server) CredentialSecret(ctx context.Context, name string) (core.Secret, error) {
	row, err := s.st.GetCredentialByName(ctx, name)
	if err != nil {
		return core.Secret{}, err
	}
	b, err := s.vault()
	if err != nil {
		return core.Secret{}, err
	}
	if row.Backend != b.Name() {
		return core.Secret{}, noBackend(row)
	}
	return b.Get(ctx, row.BackendRef)
}

// backendFor returns the store unlocked for a write to row.
func (s *Server) backendFor(ctx context.Context, row store.Credential) (*creds.Builtin, error) {
	b, err := s.openForWrite(ctx)
	if err != nil {
		return nil, err
	}
	if row.Backend != b.Name() {
		return nil, noBackend(row)
	}
	return b, nil
}

func noBackend(row store.Credential) error {
	return &core.Error{
		Code:    core.CodeUnavailable,
		Message: fmt.Sprintf("credential %q is held by backend %q, which this host does not run", row.Name, row.Backend),
		Details: map[string]string{"backend": row.Backend},
	}
}

// event records a credential event. The change it records is made; a
// failure to record it is logged.
func (s *Server) event(ctx context.Context, c store.Credential, action, machine string, at time.Time) {
	if machine == "" {
		machine = "unknown"
	}
	err := s.st.CreateCredentialEvent(context.WithoutCancel(ctx), store.CredentialEvent{
		CredentialID: c.ID, CredentialName: c.Name, Action: action, Machine: machine, At: at,
	})
	if err != nil {
		s.log.Error("recording a credential event failed", "id", c.ID.String(), "action", action, "err", err)
	}
}

// apiCredential is c's metadata: no backend, no reference.
func apiCredential(c store.Credential) core.Credential {
	out := core.Credential{
		ID: c.ID, Name: c.Name, Kind: c.Kind, Provider: c.Provider, Client: c.Client, CreatedAt: c.CreatedAt,
	}
	if !c.ExpiresAt.IsZero() {
		t := c.ExpiresAt
		out.ExpiresAt = &t
	}
	if !c.RotatedAt.IsZero() {
		t := c.RotatedAt
		out.RotatedAt = &t
	}
	return out
}

func nameTaken(name string) error {
	return &core.Error{
		Code:    core.CodeConflict,
		Message: fmt.Sprintf("a credential named %q already exists; rotate it with gaia creds rotate %s", name, name),
		Details: map[string]string{"name": name},
	}
}

func isNotFound(err error) bool { return errors.Is(err, core.NewError(core.CodeNotFound, "")) }

func newCredentialID() (core.CredentialID, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return core.CredentialID{}, err
	}
	return core.NewCredentialID(b), nil
}
