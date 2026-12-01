package core

// NodeClientsPath is where the node API reports, for the client of every
// surface, the program a session started now would run (GET,
// NodeClientsResponse).
const NodeClientsPath = APIPrefix + "/node/clients"

// ClientsPath is where the host reports the clients of every registered
// node (GET, ListNodeClientsResponse): `gaia nodes clients`.
const ClientsPath = APIPrefix + "/node-clients"

// FoundBy says which part of a session's PATH holds a client.
type FoundBy string

// The parts of a session's PATH, in the order they are searched.
const (
	// FoundNamed is a directory the node's --session-path names.
	FoundNamed FoundBy = "named"
	// FoundPath is a directory of the PATH the node's environment has.
	FoundPath FoundBy = "path"
	// FoundDefault is one of the default directories (~/.local/bin,
	// ~/.opencode/bin).
	FoundDefault FoundBy = "default"
)

// NodeClient is where a node finds one client.
type NodeClient struct {
	// Client is the base name of the program, e.g. "claude".
	Client string `json:"client"`
	// Found reports whether the session's PATH has it.
	Found bool `json:"found"`
	// Path is the program a session would run; "" when not found.
	Path string `json:"path"`
	// FoundBy is the part of the PATH that holds Path; "" when not found.
	FoundBy FoundBy `json:"found_by"`
	// Searched is, when not found, every directory searched, in order;
	// empty when found.
	Searched []string `json:"searched"`
}

// SkippedDir is a default directory (FoundDefault) that exists but is
// left out of every session's PATH, and why: its owner or its mode.
type SkippedDir struct {
	Dir    string `json:"dir"`
	Reason string `json:"reason"`
}

// NodeClientsResponse is the node API's answer on NodeClientsPath, one
// entry per surface, in Surfaces order, and the default directories left
// out of the session's PATH.
type NodeClientsResponse struct {
	Clients []NodeClient `json:"clients"`
	Skipped []SkippedDir `json:"skipped"`
}

// The states of a node's row in ListNodeClientsResponse.
const (
	// ClientsAvailable is a node that answered.
	ClientsAvailable = "available"
	// ClientsUnavailable is a node that did not: offline, unreachable,
	// too old to answer, or refusing its --session-path.
	ClientsUnavailable = "unavailable"
)

// NodeClients is one node's row of ListNodeClientsResponse.
type NodeClients struct {
	// Node is the node's name.
	Node string `json:"node"`
	// State is ClientsAvailable or ClientsUnavailable.
	State string `json:"state"`
	// Reason says why the node is unavailable; "" when available.
	Reason string `json:"reason"`
	// Clients is the node's answer; empty when unavailable.
	Clients []NodeClient `json:"clients"`
	// Skipped is the node's default directories left out of the
	// session's PATH; empty when none is, or the node is unavailable.
	Skipped []SkippedDir `json:"skipped"`
}

// ListNodeClientsResponse is the body of a GET on ClientsPath: every
// registered node, in registry order.
type ListNodeClientsResponse struct {
	Nodes []NodeClients `json:"nodes"`
}
