package host

import (
	"context"
	"crypto/subtle"
	"net/http"

	"github.com/techspeque/gaia/internal/core"
	"github.com/techspeque/gaia/internal/store"
)

// Login return (plan §2.6, ADR-0003 rule 8). A client that refreshes its
// subscription login (core.Surface.Refreshes) is lent it in a private
// directory on its node. At the session's end the node exports the login
// from there and returns it here; the host keeps it when it changed, and
// only then ends the session's loan, so the next session is lent the
// refreshed login and never the stale one. The node holds the session's
// end report until the return is acknowledged; the store ends a loan in
// the same write as the session's end, so that order is what keeps the
// loan held until the return.

// loginReturnHTTP takes a login returned by the calling peer, which must
// be a registered node and the session's node.
func (s *Server) loginReturnHTTP(r *http.Request) (any, error) {
	ident, _, err := peerIdentity(r)
	if err != nil {
		return nil, err
	}
	var req core.LoginReturnRequest
	err = decode(r, &req)
	// Registered before anything else is done with it, a refusal included.
	s.registerLogin(req.Secret.Secret().Reveal())
	if err != nil {
		return nil, err
	}
	id, err := core.ParseSessionID(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	n, found, err := s.findByIdentity(r.Context(), ident)
	if err != nil {
		return nil, err
	}
	if !found {
		s.log.Warn("login return refused: the caller is not a registered node", "id", id.String())
		return nil, core.NewError(core.CodeForbidden, "permission denied")
	}
	return s.returnLogin(r.Context(), &n, id, req)
}

// ReturnLogin takes a login returned by the host's in-process node, through
// the same checks as one from the tailnet.
func (s *Server) ReturnLogin(ctx context.Context, id core.SessionID, req core.LoginReturnRequest) (core.LoginReturnResponse, error) {
	s.registerLogin(req.Secret.Secret().Reveal())
	res, err := s.returnLogin(ctx, nil, id, req)
	if err != nil {
		return core.LoginReturnResponse{}, err
	}
	return res.(core.LoginReturnResponse), nil
}

// registerLogin gives the redactor an opaque login and every string in it.
func (s *Server) registerLogin(raw string) {
	for _, v := range core.SecretsOf(raw) {
		s.register(v)
	}
}

// returnLogin keeps the login req returns for the session with id and ends
// its loan. node, when not nil, is the caller, which must be the session's
// node; nil is the in-process node. The session must hold a live loan of a
// subscription whose client refreshes it, and run that client: anything
// else is core.CodeForbidden and changes nothing. An exported login that
// differs from the credential's secret is stored in its place (the store
// keeps the previous one) with a rotate event naming the node; an equal
// one, or none (an export that failed), keeps the credential as it is.
// Only then is the loan ended. A store that cannot be written is
// core.CodeUnavailable, the loan still held, for the node to try again.
func (s *Server) returnLogin(ctx context.Context, node *store.Node, id core.SessionID, req core.LoginReturnRequest) (any, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	denied := func(why string, kv ...any) error {
		s.log.Warn("login return refused: "+why, append([]any{"id", id.String()}, kv...)...)
		return core.NewError(core.CodeForbidden, "permission denied")
	}
	row, err := s.st.GetSession(ctx, id)
	if isNotFound(err) {
		return nil, denied("no such session")
	}
	if err != nil {
		return nil, err
	}
	machine := "local"
	if node != nil {
		if row.NodeID != node.ID {
			return nil, denied("the caller is not the session's node", "caller", node.Name)
		}
		machine = node.Name
	} else if n, err := s.st.GetNode(ctx, row.NodeID); err == nil {
		machine = n.Name
	}
	loan, ok, err := s.st.SessionLoan(ctx, id)
	if err != nil {
		return nil, err
	}
	if !ok || !loan.EndedAt.IsZero() {
		return nil, denied("the session holds no live loan")
	}

	s.credMu.Lock()
	rotated, err := s.keepLogin(ctx, row, loan, req, machine)
	s.credMu.Unlock()
	if err != nil {
		return nil, err
	}
	ended, err := s.st.EndLoan(context.WithoutCancel(ctx), id, s.opts.Now().UTC())
	if err != nil {
		return nil, err
	}
	if ended {
		s.loanEnded()
	}
	s.log.Info("session login returned; credential loan released", "id", id.String(),
		"credential", loan.CredentialID.String(), "node", machine, "exported", req.Exported, "rotated", rotated)
	return core.LoginReturnResponse{Rotated: rotated}, nil
}

// keepLogin stores req's login as the secret of the credential loan lends,
// when it was exported and differs. Callers hold credMu.
func (s *Server) keepLogin(ctx context.Context, row store.Session, loan store.Loan, req core.LoginReturnRequest, machine string) (bool, error) {
	c, err := s.st.GetCredential(ctx, loan.CredentialID)
	if isNotFound(err) {
		// Removed while lent: there is nothing to keep the login in.
		return false, nil
	}
	if err != nil {
		return false, err
	}
	surface, refreshes := refreshingSurface(c.Client)
	if c.Kind != core.KindSubscription || !refreshes || len(row.Argv) == 0 || core.ClientName(row.Argv[0]) != surface.Client {
		s.log.Warn("login return refused: the session was not lent a login its client refreshes",
			"id", row.ID.String(), "credential", c.Name)
		return false, core.NewError(core.CodeForbidden, "permission denied")
	}
	if !req.Exported {
		s.log.Warn("the session's login could not be exported on its node; the credential keeps its login",
			"id", row.ID.String(), "credential", c.Name, "node", machine)
		return false, nil
	}
	b, err := s.backendFor(ctx, c)
	if err != nil {
		return false, unavailable(err)
	}
	cur, err := b.Get(ctx, c.BackendRef)
	if err != nil {
		return false, unavailable(err)
	}
	next := req.Secret.Secret()
	if subtle.ConstantTimeCompare([]byte(cur.Reveal()), []byte(next.Reveal())) == 1 {
		return false, nil
	}
	if err := b.Rotate(ctx, c.BackendRef, next); err != nil {
		return false, unavailable(err)
	}
	now := s.opts.Now().UTC()
	c.RotatedAt = now
	if err := s.st.UpdateCredential(ctx, c); err != nil {
		return false, err
	}
	s.event(ctx, c, core.CredentialRotated, machine, now)
	s.log.Info("credential rotated with the login its client refreshed", "id", c.ID.String(), "name", c.Name, "machine", machine)
	return true, nil
}

// refreshingSurface returns the surface whose client is client, and
// whether that client refreshes its subscription login.
func refreshingSurface(client string) (core.Surface, bool) {
	for _, s := range core.Surfaces {
		if s.Client == client {
			return s, s.Refreshes
		}
	}
	return core.Surface{}, false
}

// unavailable makes a store failure retryable for the node: the login is
// kept on the node until the host can take it.
func unavailable(err error) error {
	return &core.Error{Code: core.CodeUnavailable, Message: "the credential store cannot take the returned login: " + errMessage(err)}
}
