package core

import (
	"slices"
	"strings"
)

// Injection is how a credential of one kind reaches a session of one
// surface (ADR-0003 rule 2), as data. It has one of two forms.
//
// In the variable form SecretVar is the environment variable that carries
// the secret; it is the one variable of the session that holds one.
// ConfigDirVar, when set, names the variable that points the client at its
// configuration directory: a profile session gets a private, empty one, so
// no login already on the node is seen.
//
// In the directory form (StoreDirVars set, no SecretVar) the client keeps
// its login in a store of its own. Each of StoreDirVars is pointed at its
// own subdirectory (StoreDirName) of the session's private directory, so
// the client's store, configuration and state are all there and none of
// the node's is seen. Before the session the node runs the client with
// ImportArgv, the secret on standard input; after it, with ExportArgv,
// which prints the login back for the host to keep (ADR-0003 rule 8).
// RunArgs go into every start of the session's client: after a "run"
// subcommand, else after the client (WithRunArgs).
type Injection struct {
	Surface      SurfaceName
	Kind         CredentialKind
	SecretVar    string
	ConfigDirVar string
	StoreDirVars []string
	ImportArgv   []string
	ExportArgv   []string
	RunArgs      []string
}

// DirectoryForm reports whether the injection takes its secret through a
// private directory rather than a variable.
func (in Injection) DirectoryForm() bool { return len(in.StoreDirVars) > 0 }

// StoreDirName is the subdirectory of a session's private directory that
// store-directory variable v points at: its name in lower case, without a
// leading "XDG_" and a trailing "_HOME" ("XDG_DATA_HOME" is "data").
func StoreDirName(v string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(v, "XDG_"), "_HOME"))
}

// opencodeStandalone keeps opencode from starting or joining the node
// user's managed background service, which runs with the user's own store;
// every command needs it (docs/agents.md).
const opencodeStandalone = "--standalone"

// Injections lists every injection. Claude Code takes a `claude
// setup-token` token from CLAUDE_CODE_OAUTH_TOKEN and its configuration,
// including any login, from CLAUDE_CONFIG_DIR. opencode keeps its login in
// a database under XDG_DATA_HOME, reads one with `auth import` on standard
// input and prints it with `auth export`; with all four XDG base
// directories private it writes nowhere else (docs/agents.md).
var Injections = []Injection{
	{Surface: SurfaceClaudeCode, Kind: KindSubscription, SecretVar: "CLAUDE_CODE_OAUTH_TOKEN", ConfigDirVar: "CLAUDE_CONFIG_DIR"},
	{
		Surface: SurfaceOpencode, Kind: KindSubscription,
		StoreDirVars: []string{"XDG_DATA_HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"},
		ImportArgv:   []string{"auth", "import", opencodeStandalone},
		ExportArgv:   []string{"auth", "export", opencodeStandalone},
		RunArgs:      []string{opencodeStandalone},
	},
}

// LookupInjection returns the injection of a credential of kind into a
// session of surface.
func LookupInjection(surface SurfaceName, kind CredentialKind) (Injection, bool) {
	for _, in := range Injections {
		if in.Surface == surface && in.Kind == kind {
			return in, true
		}
	}
	return Injection{}, false
}

// ClientName is the client argv0 runs: its base name, after the last '/'
// or '\', without a trailing ".exe" in any case.
func ClientName(argv0 string) string {
	base := argv0[strings.LastIndexAny(argv0, `/\`)+1:]
	if len(base) > 4 && strings.EqualFold(base[len(base)-4:], ".exe") {
		base = base[:len(base)-4]
	}
	return base
}

// baseURLEnvVars are the variables that move a client's model requests to
// another address. A profile session does not inherit one from the node.
var baseURLEnvVars = []string{"ANTHROPIC_BASE_URL", "OPENAI_BASE_URL"}

// SessionRemovedEnvVars returns the variables a profile session never
// inherits from the node: every credential variable (CredentialEnvVars),
// every base-URL variable, every injection's configuration-directory
// variable and every injection's store-directory variables.
func SessionRemovedEnvVars() []string {
	out := append([]string{}, CredentialEnvVars...)
	out = append(out, baseURLEnvVars...)
	for _, in := range Injections {
		if in.ConfigDirVar != "" {
			out = append(out, in.ConfigDirVar)
		}
		out = append(out, in.StoreDirVars...)
	}
	return out
}

// IsSessionRemovedEnvVar reports whether name is one of
// SessionRemovedEnvVars, compared without case: Windows variable names are
// case-insensitive.
func IsSessionRemovedEnvVar(name string) bool {
	for _, v := range SessionRemovedEnvVars() {
		if strings.EqualFold(name, v) {
			return true
		}
	}
	return false
}

// WithRunArgs returns a copy of argv with args inserted after its "run"
// subcommand (argv[1]) or, for any other start, the interactive one with no
// subcommand included, after the client (argv[0]); argv as it is when it
// already holds args there.
func WithRunArgs(argv, args []string) []string {
	if len(args) == 0 || len(argv) == 0 {
		return argv
	}
	at := 1
	if len(argv) >= 2 && argv[1] == "run" {
		at = 2
	}
	if len(argv) >= at+len(args) && slices.Equal(argv[at:at+len(args)], args) {
		return argv
	}
	out := make([]string, 0, len(argv)+len(args))
	out = append(out, argv[:at]...)
	out = append(out, args...)
	return append(out, argv[at:]...)
}
