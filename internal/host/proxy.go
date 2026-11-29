package host

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/techspeque/gaia/internal/core"
	"github.com/techspeque/gaia/internal/creds"
	"github.com/techspeque/gaia/internal/proxy"
	"github.com/techspeque/gaia/internal/store"
)

// Session tokens and the API-key proxy's policy (plan §2.7). A session lent
// an API key is issued a token at its start; the token works only from the
// session's node, only on the route of its credential's provider, and only
// while the session lives. The key itself never leaves this process: the
// proxy fetches it from the store for each request (ADR-0007 rule 2).

// callerKey is the request-context key of the node LocalProxy serves.
type callerKey struct{}

// LocalProxy returns the proxy for the host's own node, the node with id,
// which reaches it in-process (`gaia host --node`) rather than over the
// tailnet. Requests are paths under core.ProxyPrefix.
func (s *Server) LocalProxy(node core.NodeID) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, node)))
	})
}

// identityKey is the request-context key of the tailnet identity
// LocalProxyFor serves.
type identityKey struct{}

// LocalProxyFor returns the proxy for the host's own node, the registered
// node with tailnet identity ident (node.LocalIdentity), which reaches it
// in-process (`gaia host --node`): the node is looked up for each request,
// so the handler can be made before the node registers, and no tailnet
// code runs. While no node has the identity the proxy refuses the request
// as it refuses any unregistered caller. Requests are paths under
// core.ProxyPrefix.
func (s *Server) LocalProxyFor(ident string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), identityKey{}, ident)))
	})
}

// tokenRefused is the one answer for a token that is missing, unknown,
// revoked or whose session or credential is gone, so a caller learns
// nothing about which.
func tokenRefused() error {
	return core.NewError(core.CodeUnauthorized, "session token missing, unknown or revoked")
}

// Authorize implements proxy.Authorizer: it returns the API key a request
// carrying token may use on the route of provider, with the session and
// credential the token was issued for. The caller must be the registered
// node of the token's session; see the package comment.
func (s *Server) Authorize(r *http.Request, token core.Secret, provider string) (proxy.Grant, error) {
	var g store.TokenGrant
	key, err := s.authorizeKey(r, token, provider, &g)
	if err != nil {
		return proxy.Grant{}, err
	}
	return proxy.Grant{Key: key, Session: g.SessionID, Credential: g.CredentialID}, nil
}

// authorizeKey is Authorize's check; it sets *grant to the token's row.
func (s *Server) authorizeKey(r *http.Request, token core.Secret, provider string, grant *store.TokenGrant) (core.Secret, error) {
	ctx := r.Context()
	tok := token.Reveal()
	if !proxy.WellFormed(tok) {
		return core.Secret{}, tokenRefused()
	}
	g, err := s.st.SessionTokenByHash(ctx, proxy.HashToken(tok))
	if isNotFound(err) {
		return core.Secret{}, tokenRefused()
	}
	if err != nil {
		return core.Secret{}, err
	}
	sid := g.SessionID.String()
	now := s.opts.Now()
	switch {
	case !g.RevokedAt.IsZero():
		s.log.Warn("proxy refused a revoked session token", "id", sid)
		return core.Secret{}, tokenRefused()
	case !g.ExpiresAt.IsZero() && !now.Before(g.ExpiresAt):
		s.log.Warn("proxy refused an expired session token", "id", sid)
		return core.Secret{}, tokenRefused()
	case g.SessionState.Terminal():
		s.log.Warn("proxy refused the token of an ended session", "id", sid, "state", string(g.SessionState))
		return core.Secret{}, tokenRefused()
	}
	caller, err := s.proxyCaller(r)
	if err != nil {
		return core.Secret{}, err
	}
	if caller != g.NodeID {
		s.log.Warn("proxy refused a session token from another node", "id", sid, "caller", caller.String())
		return core.Secret{}, core.NewError(core.CodeForbidden, "this session token belongs to a session on another node")
	}
	c, err := s.st.GetCredential(ctx, g.CredentialID)
	if isNotFound(err) {
		s.log.Warn("proxy refused a session token whose credential is removed", "id", sid)
		return core.Secret{}, tokenRefused()
	}
	if err != nil {
		return core.Secret{}, err
	}
	if c.Kind != core.KindAPIKey || c.Provider != provider {
		s.log.Warn("proxy refused a session token on another provider's route", "id", sid, "route", provider)
		return core.Secret{}, core.NewError(core.CodeForbidden, "this session token is not for route /"+provider)
	}
	s.credMu.Lock()
	b, err := s.openForWrite(ctx)
	var key core.Secret
	if err == nil {
		if c.Backend != b.Name() {
			err = noBackend(c)
		} else {
			key, err = b.Get(ctx, c.BackendRef)
		}
	}
	s.credMu.Unlock()
	if err == nil && key.Empty() {
		err = errors.New("its secret is empty")
	}
	if err != nil {
		s.log.Warn("proxy cannot read a session's credential", "id", sid, "credential", c.Name, "err", err)
		msg := fmt.Sprintf("credential %q cannot be read", c.Name)
		if errors.Is(err, creds.ErrLocked) {
			msg = "the credential store is locked; run gaia unlock on the host"
		}
		return core.Secret{}, core.NewError(core.CodeUnavailable, msg)
	}
	s.register(key)
	*grant = g
	return key, nil
}

// proxyCaller is the node a proxy request comes from: the one LocalProxy
// or LocalProxyFor serves, or the registered node of the tailnet peer.
// Anyone else is core.CodeForbidden.
func (s *Server) proxyCaller(r *http.Request) (core.NodeID, error) {
	if id, ok := r.Context().Value(callerKey{}).(core.NodeID); ok {
		return id, nil
	}
	forbidden := core.NewError(core.CodeForbidden, "the proxy serves registered nodes only")
	ident, ok := r.Context().Value(identityKey{}).(string)
	if !ok {
		p, isPeer := peerFrom(r)
		ident, ok = p.StableID, isPeer
	}
	if !ok || ident == "" {
		return core.NodeID{}, forbidden
	}
	n, found, err := s.findByIdentity(r.Context(), ident)
	if err != nil {
		return core.NodeID{}, err
	}
	if !found {
		s.log.Warn("proxy request refused: the peer is not a registered node", "remote_addr", r.RemoteAddr)
		return core.NodeID{}, forbidden
	}
	return n.ID, nil
}

// issueSessionToken issues the session with id a token for lent when lent
// is an API key: a new token, registered for redaction, stored as its
// hash. It returns the empty secret for any other credential.
func (s *Server) issueSessionToken(ctx context.Context, id core.SessionID, lent core.CredentialID) (core.Secret, error) {
	c, err := s.st.GetCredential(ctx, lent)
	if err != nil {
		return core.Secret{}, err
	}
	if c.Kind != core.KindAPIKey {
		return core.Secret{}, nil
	}
	tok, err := proxy.NewToken()
	if err != nil {
		return core.Secret{}, err
	}
	s.register(tok)
	if err := s.st.CreateSessionToken(ctx, store.SessionToken{
		Hash: proxy.HashToken(tok.Reveal()), SessionID: id, CredentialID: lent, CreatedAt: s.opts.Now().UTC(),
	}); err != nil {
		return core.Secret{}, err
	}
	s.log.Info("session token issued", "id", id.String(), "credential", c.Name)
	return tok, nil
}
