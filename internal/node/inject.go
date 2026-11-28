package node

import (
	"slices"
	"strings"

	"github.com/techspeque/gaia/internal/core"
)

// profileEnv builds the environment of a session started with profile p
// (ADR-0003 rule 2): base, the node user's, without any variable of
// core.SessionRemovedEnvVars or of p's template; then p's template, by
// name; then p.ConfigDirVar set to clientDir, the session's private
// configuration directory, when p names one; then p.SecretVar set to the
// lent secret, when p carries one. The secret is also returned, for the
// scrollback's redaction; it is the only secret in the environment.
func profileEnv(base []string, p *core.NodeProfile, clientDir string) (env, secrets []string) {
	env = make([]string, 0, len(base)+len(p.Env)+2)
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		if core.IsSessionRemovedEnvVar(name) {
			continue
		}
		if _, ok := p.Env[name]; ok {
			continue
		}
		env = append(env, kv)
	}
	names := make([]string, 0, len(p.Env))
	for k := range p.Env {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		env = append(env, k+"="+p.Env[k])
	}
	if p.ConfigDirVar != "" {
		env = append(env, p.ConfigDirVar+"="+clientDir)
	}
	if p.SecretVar != "" && !p.Secret.Empty() {
		v := p.Secret.Secret().Reveal()
		env = append(env, p.SecretVar+"="+v)
		secrets = []string{v}
	}
	return env, secrets
}
