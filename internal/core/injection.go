package core

import "strings"

// Injection is how a credential of one kind reaches a session of one
// surface (ADR-0003 rule 2), as data. SecretVar is the environment variable
// that carries the secret; it is the one variable of the session that holds
// one. ConfigDirVar, when set, names the variable that points the client at
// its configuration directory: a profile session gets a private, empty one,
// so no login already on the node is seen.
type Injection struct {
	Surface      SurfaceName
	Kind         CredentialKind
	SecretVar    string
	ConfigDirVar string
}

// Injections lists every injection. Claude Code takes a `claude
// setup-token` token from CLAUDE_CODE_OAUTH_TOKEN and its configuration,
// including any login, from CLAUDE_CONFIG_DIR (docs/agents.md).
var Injections = []Injection{
	{Surface: SurfaceClaudeCode, Kind: KindSubscription, SecretVar: "CLAUDE_CODE_OAUTH_TOKEN", ConfigDirVar: "CLAUDE_CONFIG_DIR"},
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
// every base-URL variable and every injection's configuration-directory
// variable.
func SessionRemovedEnvVars() []string {
	out := append([]string{}, CredentialEnvVars...)
	out = append(out, baseURLEnvVars...)
	for _, in := range Injections {
		if in.ConfigDirVar != "" {
			out = append(out, in.ConfigDirVar)
		}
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
