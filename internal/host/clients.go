package host

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/techspeque/gaia/internal/core"
)

// NodeClientReporter is a node that can say where it finds every client
// (core.NodeClientsPath). *node.LocalSessions and *node.SessionClient
// implement it; a NodeSessions that does not is reported unavailable.
type NodeClientReporter interface {
	Clients(ctx context.Context) (core.NodeClientsResponse, error)
}

// clientRoutes adds `gaia nodes clients` to mux.
func (s *Server) clientRoutes(mux *patternMux) {
	mux.HandleFunc(core.ClientsPath, s.methods(map[string]handler{http.MethodGet: s.listClientsHTTP}))
}

func (s *Server) listClientsHTTP(r *http.Request) (any, error) {
	return s.ListClients(r.Context())
}

// ListClients asks every registered node, at once, where it finds every
// client. A node that is offline, unreachable, too old to answer or
// refusing its --session-path is a row with state unavailable saying
// why; only a failure to read the registry is an error.
func (s *Server) ListClients(ctx context.Context) (core.ListNodeClientsResponse, error) {
	nodes, err := s.st.ListNodes(ctx)
	if err != nil {
		return core.ListNodeClientsResponse{}, err
	}
	out := core.ListNodeClientsResponse{Nodes: make([]core.NodeClients, len(nodes))}
	var wg sync.WaitGroup
	for i, sn := range nodes {
		out.Nodes[i] = core.NodeClients{Node: sn.Name, Clients: []core.NodeClient{}, Skipped: []core.SkippedDir{}}
		wg.Add(1)
		go func(row *core.NodeClients) {
			defer wg.Done()
			unavailable := func(why string) {
				row.State, row.Reason = core.ClientsUnavailable, why
			}
			n, ns, err := s.routeNode(sn)
			if err != nil {
				unavailable(reason(err))
				return
			}
			rep, ok := ns.(NodeClientReporter)
			if !ok {
				unavailable(fmt.Sprintf("node %q cannot report its clients", n.Name))
				return
			}
			res, err := rep.Clients(ctx)
			switch {
			case errors.Is(err, core.NewError(core.CodeNotFound, "")):
				unavailable(fmt.Sprintf("node %q runs gaia %s, too old to report its clients; upgrade it", n.Name, orUnknown(n.GaiaVersion)))
			case err != nil:
				unavailable(fmt.Sprintf("node %q did not answer: %s", n.Name, reason(err)))
			default:
				row.State, row.Clients = core.ClientsAvailable, res.Clients
				if res.Skipped != nil {
					row.Skipped = res.Skipped
				}
			}
		}(&out.Nodes[i])
	}
	wg.Wait()
	return out, nil
}

// reason is the message of err to show a person: a *core.Error's own
// message, any other error's text.
func reason(err error) string {
	var ce *core.Error
	if errors.As(err, &ce) {
		return ce.Message
	}
	return err.Error()
}
