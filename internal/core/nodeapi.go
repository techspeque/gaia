package core

import (
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"time"
)

// SessionStopPath is where a session is stopped (POST).
func SessionStopPath(id SessionID) string { return SessionPath(id) + "/stop" }

// SessionLogsPath is where a session's scrollback is read (GET), from the
// byte offset of the query parameter "offset" (default 0), and, with
// "follow=1", until the session ends. The body is the raw bytes.
func SessionLogsPath(id SessionID) string { return SessionPath(id) + "/logs" }

// GetSessionResponse is the body of GET on SessionPath.
type GetSessionResponse struct {
	Session Session `json:"session"`
}

// SessionReportsPath is where a node on the tailnet POSTs its session
// reports (ReportSessionRequest). It is served on the host's tailnet only;
// the in-process node reports directly.
const SessionReportsPath = APIPrefix + "/session-reports"

// ReportSessionRequest is the body of a POST on SessionReportsPath. The
// host takes the reporting node from the caller's tailnet identity, and
// accepts the report only for a session of that node.
type ReportSessionRequest struct {
	Report SessionReport `json:"report"`
}

// ReportSessionResponse is the body of an accepted report.
type ReportSessionResponse struct {
	Session Session `json:"session"`
}

// The node API is served by a node daemon on its own tailnet device, to the
// host only. It is how the host starts, stops and reads the sessions of a
// node on another machine.
const (
	// NodeSessionsPath is where the host starts a session on the node
	// (POST NodeStartRequest).
	NodeSessionsPath = APIPrefix + "/node/sessions"
)

// NodeSessionPath is the node API resource of the session with id.
func NodeSessionPath(id SessionID) string { return NodeSessionsPath + "/" + id.String() }

// NodeSessionStopPath is where the host stops a session on the node (POST).
func NodeSessionStopPath(id SessionID) string { return NodeSessionPath(id) + "/stop" }

// NodeSessionLogsPath is where the host reads a session's scrollback on the
// node (GET), with the query of SessionLogsPath.
func NodeSessionLogsPath(id SessionID) string { return NodeSessionPath(id) + "/logs" }

// NodeStartRequest is the body of a POST on NodeSessionsPath: the session
// the host has recorded, to start under the id the host chose. Repo and
// Branch, both set or both "", name the checkout it runs in. Profile is
// set for a session started with a profile. A request with a secret
// carries it: encode it with MarshalWire.
type NodeStartRequest struct {
	ID      SessionID    `json:"id"`
	Mode    SessionMode  `json:"mode"`
	Argv    []string     `json:"argv"`
	Repo    string       `json:"repo,omitempty"`
	Branch  string       `json:"branch,omitempty"`
	Profile *NodeProfile `json:"profile,omitempty"`
}

// NodeProfile is what a node needs of a profile to start its session
// (ADR-0003 rule 2): the surface and its client, the profile's env
// template, and, for a subscription, the lent secret and where it goes:
// the variable SecretVar, or, with StoreDir, the client's own store in a
// private directory, through the surface's directory-form injection
// (Injection.DirectoryForm). ConfigDirVar, when set, is pointed at a
// private, empty directory for the session. Secret is empty for a profile
// that lends no subscription and no API key.
//
// Provider is set exactly for a session lent an API key: Secret is then
// the session token, never the key, SecretVar and ConfigDirVar are those
// of the surface's API-key injection for the provider
// (LookupAPIKeyInjection), and the node points the injection's base-URL
// variable at its forwarder's route for the provider.
//
// Its encoding/json form shows Redacted in the secret's place, and leaves
// out an empty secret; MarshalWire encodes the value.
type NodeProfile struct {
	Surface      SurfaceName       `json:"surface"`
	Client       string            `json:"client"`
	Env          map[string]string `json:"env,omitempty"`
	Provider     string            `json:"provider,omitempty"`
	SecretVar    string            `json:"secret_var,omitempty"`
	ConfigDirVar string            `json:"config_dir_var,omitempty"`
	StoreDir     bool              `json:"store_dir,omitempty"`
	Secret       SecretPayload     `json:"secret"`
}

// MarshalJSON encodes p with Redacted for a secret, and no secret field
// when it is empty.
func (p NodeProfile) MarshalJSON() ([]byte, error) {
	type meta NodeProfile // no methods: plain encoding
	b, err := json.Marshal(meta(p))
	if err != nil || !p.Secret.Empty() {
		return b, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return nil, err
	}
	delete(fields, "secret")
	return json.Marshal(fields)
}

// MarshalWire encodes p with its secret value.
func (p NodeProfile) MarshalWire() ([]byte, error) {
	if p.Secret.Empty() {
		return p.MarshalJSON()
	}
	type meta NodeProfile
	return marshalWithSecret(meta(p), p.Secret)
}

// MarshalWire encodes r with its profile's secret value. It is how the
// host sends a start to a node.
func (r NodeStartRequest) MarshalWire() ([]byte, error) {
	type meta NodeStartRequest
	b, err := json.Marshal(meta(r))
	if err != nil || r.Profile == nil || r.Profile.Secret.Empty() {
		return b, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return nil, err
	}
	p, err := r.Profile.MarshalWire()
	if err != nil {
		return nil, err
	}
	fields["profile"] = p
	return json.Marshal(fields)
}

// Validate returns a CodeInvalidArgument error unless r carries an id, a
// valid mode, a repo and a branch together or neither, a valid argv, and
// a valid profile if any. A profile refused is reason profile_rejected.
func (r NodeStartRequest) Validate() error {
	if r.ID.IsZero() {
		return NewError(CodeInvalidArgument, "start request without a session id")
	}
	if err := validRepoBranch(r.Repo, r.Branch); err != nil {
		return err
	}
	if !r.Mode.Valid() {
		return &Error{
			Code:    CodeInvalidArgument,
			Message: "invalid session mode " + quote(string(r.Mode)) + ": want headless or interactive",
			Details: map[string]string{"mode": string(r.Mode)},
		}
	}
	if err := ValidArgv(r.Argv); err != nil {
		return err
	}
	if r.Profile != nil {
		return r.Profile.validate(r.Argv[0])
	}
	return nil
}

// validate refuses, with reason profile_rejected, a profile of an unknown
// surface, a client that is not the surface's or not argv0's base name
// (ADR-0003 rule 1), an invalid env template, a secret without its
// variable or directory, a variable or directory without a secret, a
// secret both in a variable and in a directory, and a secret or
// configuration directory variable, or a directory, that is not the
// surface's injection's. A profile with a Provider must carry a token in
// the variable, and the configuration directory variable, of the surface's
// API-key injection for that provider, and no directory.
func (p *NodeProfile) validate(argv0 string) error {
	refuse := func(msg string, kv ...string) error {
		d := map[string]string{"surface": string(p.Surface), "argv0": argv0}
		for i := 0; i+1 < len(kv); i += 2 {
			d[kv[i]] = kv[i+1]
		}
		return (&Error{Code: CodeInvalidArgument, Message: msg, Details: d}).WithReason(ExitProfileRejected)
	}
	s, ok := LookupSurface(p.Surface)
	if !ok {
		return refuse("the profile names surface " + quote(string(p.Surface)) + ", which this node does not know")
	}
	if p.Client != s.Client {
		return refuse("the profile's client "+quote(p.Client)+" is not surface "+string(s.Name)+"'s ("+s.Client+")", "client", p.Client)
	}
	if got := ClientName(argv0); got != p.Client {
		return refuse("the profile runs "+p.Client+", not "+quote(argv0), "client", p.Client)
	}
	if err := ValidEnvTemplate(p.Env); err != nil {
		var ce *Error
		if errors.As(err, &ce) {
			return ce.WithReason(ExitProfileRejected)
		}
		return err
	}
	if p.SecretVar != "" && p.StoreDir {
		return refuse("a profile's secret goes in a variable or in a private directory, not both")
	}
	if p.Secret.Empty() != (p.SecretVar == "" && !p.StoreDir) {
		return refuse("a profile's secret and its variable or private directory go together")
	}
	if p.Provider != "" {
		in, ok := LookupAPIKeyInjection(p.Surface, p.Provider)
		switch {
		case !ok:
			return refuse("surface "+string(s.Name)+" takes no API key of provider "+quote(p.Provider), "provider", p.Provider)
		case p.StoreDir:
			return refuse("an API-key session's token goes in a variable, not in a private directory", "provider", p.Provider)
		case p.SecretVar != in.SecretVar:
			return refuse("the token variable "+quote(p.SecretVar)+" is not surface "+string(s.Name)+"'s for provider "+p.Provider,
				"provider", p.Provider, "secret_var", p.SecretVar)
		case p.ConfigDirVar != in.ConfigDirVar:
			return refuse("the configuration directory variable "+quote(p.ConfigDirVar)+" is not surface "+string(s.Name)+"'s for provider "+p.Provider,
				"provider", p.Provider, "config_dir_var", p.ConfigDirVar)
		}
		return nil
	}
	if p.StoreDir {
		in, ok := LookupInjection(p.Surface, KindSubscription)
		if !ok || !in.DirectoryForm() {
			return refuse("surface " + string(s.Name) + " takes no login in a private directory")
		}
	}
	if p.SecretVar != "" {
		in, ok := LookupInjection(p.Surface, KindSubscription)
		if !ok || in.SecretVar != p.SecretVar {
			return refuse("the secret variable "+quote(p.SecretVar)+" is not surface "+string(s.Name)+"'s", "secret_var", p.SecretVar)
		}
	}
	if p.ConfigDirVar != "" {
		known := false
		for _, in := range Injections {
			known = known || (in.Surface == p.Surface && in.ConfigDirVar == p.ConfigDirVar)
		}
		if !known {
			return refuse("the configuration directory variable "+quote(p.ConfigDirVar)+" is not surface "+string(s.Name)+"'s",
				"config_dir_var", p.ConfigDirVar)
		}
	}
	return nil
}

// NodeSession is a session as a node reports it to the host in answer to a
// start or a stop. EndedAt is set exactly for a terminal state; ExitCode
// and Sync as in SessionReport.
type NodeSession struct {
	ID        SessionID    `json:"id"`
	State     SessionState `json:"state"`
	StartedAt time.Time    `json:"started_at"`
	EndedAt   *time.Time   `json:"ended_at"`
	ExitCode  *int         `json:"exit_code"`
	Sync      SyncState    `json:"sync,omitempty"`
}

// NodeSessionResponse is the body of a successful start or stop on the
// node API.
type NodeSessionResponse struct {
	Session NodeSession `json:"session"`
}

// SessionLoginPath is where a node on the tailnet POSTs the login a
// session's client holds at its end (LoginReturnRequest), for the host to
// keep (ADR-0003 rule 8). It is served on the host's tailnet only; the
// in-process node returns directly.
func SessionLoginPath(id SessionID) string { return SessionPath(id) + "/login" }

// LoginReturnRequest is the body of a POST on SessionLoginPath: what the
// session's client printed when its login was exported from the session's
// private directory, kept as it is and never read for meaning. Exported is
// false when the export failed: there is no login to keep, and the host
// keeps the one it has. Either way the host then ends the session's loan.
//
// Its encoding/json form shows Redacted in the secret's place, and leaves
// out an empty secret; MarshalWire encodes the value.
type LoginReturnRequest struct {
	Exported bool          `json:"exported"`
	Secret   SecretPayload `json:"secret"`
}

// MarshalJSON encodes r with Redacted for a secret, and no secret field
// when it is empty.
func (r LoginReturnRequest) MarshalJSON() ([]byte, error) {
	if r.Secret.Empty() {
		return json.Marshal(struct {
			Exported bool `json:"exported"`
		}{r.Exported})
	}
	type meta LoginReturnRequest
	return json.Marshal(meta(r))
}

// MarshalWire encodes r with its secret value.
func (r LoginReturnRequest) MarshalWire() ([]byte, error) {
	if r.Secret.Empty() {
		return r.MarshalJSON()
	}
	type meta LoginReturnRequest
	return marshalWithSecret(meta(r), r.Secret)
}

// Validate returns a CodeInvalidArgument error unless r carries a login
// exactly when it was exported.
func (r LoginReturnRequest) Validate() error {
	if r.Exported == r.Secret.Empty() {
		return NewError(CodeInvalidArgument, "a returned login is exported with its value, or not exported with none")
	}
	return nil
}

// LoginReturnResponse is the body of an accepted return. Rotated reports
// whether the returned login differed from the one the host held, and was
// stored in its place.
type LoginReturnResponse struct {
	Rotated bool `json:"rotated"`
}

// Error detail keys of the session API.
const (
	// DetailReason names, in an error the host answers a session request
	// with, the launcher contract exit code that fits it: its Name, e.g.
	// "node_unavailable". The CLI exits with that code.
	DetailReason = "reason"
	// DetailSessionState is set in a node's refusal of a start when the
	// node did record the session, to the state it recorded (failed).
	DetailSessionState = "session_state"
)

// WithReason returns a copy of e with DetailReason set to c's name.
func (e *Error) WithReason(c ExitCode) *Error {
	d := make(map[string]string, len(e.Details)+1)
	maps.Copy(d, e.Details)
	d[DetailReason] = c.Name()
	return &Error{Code: e.Code, Message: e.Message, Details: d}
}

// ExitCodeByName returns the reserved exit code called name, as Name
// returns it.
func ExitCodeByName(name string) (ExitCode, bool) {
	for c, n := range exitCodeNames {
		if n == name {
			return c, true
		}
	}
	return 0, false
}

// ErrNotDelivered marks a request to a node that certainly did not reach
// it, such as one whose connection could not be made: the node did not act
// on it.
var ErrNotDelivered = errors.New("the request did not reach the node")

// LogsQuery is the query string of a logs request (SessionLogsPath,
// NodeSessionLogsPath) from offset, following the session when follow.
func LogsQuery(offset int64, follow bool) string {
	q := "offset=" + strconv.FormatInt(offset, 10)
	if follow {
		q += "&follow=1"
	}
	return q
}

// ParseLogsQuery reads the "offset" and "follow" parameters of a logs
// request, as given ("" when absent). A bad value is CodeInvalidArgument.
func ParseLogsQuery(offset, follow string) (int64, bool, error) {
	var off int64
	if offset != "" {
		var err error
		off, err = strconv.ParseInt(offset, 10, 64)
		if err != nil || off < 0 {
			return 0, false, NewError(CodeInvalidArgument, "offset must be a byte offset, 0 or more")
		}
	}
	switch follow {
	case "", "0", "false":
		return off, false, nil
	case "1", "true":
		return off, true, nil
	}
	return 0, false, NewError(CodeInvalidArgument, "follow must be 1 or 0")
}
