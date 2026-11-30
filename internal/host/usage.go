package host

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/techspeque/gaia/internal/core"
	"github.com/techspeque/gaia/internal/proxy"
	"github.com/techspeque/gaia/internal/store"
)

// Usage (plan §2.9). API-key usage is what the proxy read from each
// response it forwarded, one event per response. Subscription usage is
// what Gaia sees of a subscription: the sessions lent it and how long they
// ran, from the loans; its traffic never passes Gaia (ADR-0003). Both are
// reported per credential, by the credential's name, never its backend,
// reference or secret.

// usageRoutes adds the usage API to mux. On the tailnet only enrolled
// nodes may call it, as for credentials.
func (s *Server) usageRoutes(mux *patternMux) {
	mux.HandleFunc(core.UsagePath, s.methods(map[string]handler{http.MethodGet: s.usageHTTP}))
}

func (s *Server) usageHTTP(r *http.Request) (any, error) {
	if _, err := s.machine(r); err != nil {
		return nil, err
	}
	var window time.Duration
	if q := r.URL.Query(); q.Has(core.UsageSinceParam) {
		d, err := core.ParseUsageSince(q.Get(core.UsageSinceParam))
		if err != nil {
			return nil, err
		}
		window = d
	}
	return s.Usage(r.Context(), window)
}

// RecordUsage implements proxy.UsageRecorder: it stores the event. A
// failure is logged with the session's id and never fails the response,
// which has already been forwarded.
func (s *Server) RecordUsage(ctx context.Context, e proxy.UsageEvent) {
	err := s.st.CreateUsageEvent(ctx, store.UsageEvent{
		SessionID: e.Session, CredentialID: e.Credential, Provider: e.Provider, Model: e.Model,
		TokensIn: e.TokensIn, TokensOut: e.TokensOut, At: e.At,
	})
	if err != nil {
		s.log.Warn("usage event not recorded", "id", e.Session.String(), "route", e.Provider, "err", err)
	}
}

// Usage returns the usage of every credential in the window of length
// window ending now (window 0: since the first record): its API-key
// requests by model, and the sessions lent it with their running time
// within the window, a session still running counted up to now.
func (s *Server) Usage(ctx context.Context, window time.Duration) (core.UsageResponse, error) {
	now := s.opts.Now().UTC()
	resp := core.UsageResponse{Until: now, Credentials: []core.CredentialUsage{}}
	var since time.Time
	if window > 0 {
		since = now.Add(-window)
		resp.Since = &since
	}
	creds, err := s.st.ListCredentials(ctx)
	if err != nil {
		return core.UsageResponse{}, err
	}
	live := map[core.CredentialID]store.Credential{}
	for _, c := range creds {
		live[c.ID] = c
	}
	events, err := s.st.ListCredentialEvents(ctx)
	if err != nil {
		return core.UsageResponse{}, err
	}
	lastName := map[core.CredentialID]string{} // oldest first: the last wins
	for _, e := range events {
		lastName[e.CredentialID] = e.CredentialName
	}

	byID := map[core.CredentialID]*core.CredentialUsage{}
	entry := func(id core.CredentialID, provider string) *core.CredentialUsage {
		if u, ok := byID[id]; ok {
			if u.Provider == "" {
				u.Provider = provider
			}
			return u
		}
		u := &core.CredentialUsage{CredentialID: id, Provider: provider, Models: []core.ModelUsage{}}
		if c, ok := live[id]; ok {
			u.Credential, u.Kind, u.Provider = c.Name, c.Kind, c.Provider
		} else {
			u.Removed = true
			u.Credential = cmp.Or(lastName[id], id.String())
		}
		byID[id] = u
		return u
	}

	totals, err := s.st.UsageTotals(ctx, since)
	if err != nil {
		return core.UsageResponse{}, err
	}
	for _, t := range totals {
		u := entry(t.CredentialID, t.Provider)
		u.Models = append(u.Models, core.ModelUsage{
			Model: t.Model, Requests: t.Requests, TokensIn: t.TokensIn, TokensOut: t.TokensOut,
			UnknownRequests: t.UnknownRequests,
		})
	}

	loans, err := s.st.SessionLoans(ctx)
	if err != nil {
		return core.UsageResponse{}, err
	}
	running := map[core.CredentialID]time.Duration{}
	for _, l := range loans {
		start, end := l.StartedAt, l.EndedAt
		if end.IsZero() || end.After(now) {
			end = now
		}
		if start.After(now) || (!since.IsZero() && end.Before(since)) {
			continue
		}
		if !since.IsZero() && start.Before(since) {
			start = since
		}
		u := entry(l.CredentialID, "")
		u.Sessions++
		if end.After(start) {
			running[l.CredentialID] += end.Sub(start)
		}
	}

	for id, u := range byID {
		u.RunningSeconds = int64(running[id] / time.Second)
		slices.SortFunc(u.Models, func(a, b core.ModelUsage) int { return cmp.Compare(a.Model, b.Model) })
		resp.Credentials = append(resp.Credentials, *u)
	}
	slices.SortFunc(resp.Credentials, func(a, b core.CredentialUsage) int {
		return cmp.Or(cmp.Compare(a.Credential, b.Credential), cmp.Compare(a.CredentialID.String(), b.CredentialID.String()))
	})
	return resp, nil
}
