package node

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// profileEnv builds the environment of a session started with profile p
// (ADR-0003 rule 2): base, the node user's, without any variable of
// core.SessionRemovedEnvVars or of p's template; then p's template, by
// name; then p.ConfigDirVar set to clientDir, the session's private
// configuration directory, when p names one; then p.SecretVar set to the
// lent secret, when p carries one; or, for a profile whose secret goes in a
// private directory (p.StoreDir), the injection's store-directory
// variables pointed into loginDir, and no secret in the environment.
// For a profile lent an API key (p.Provider), the injection's base-URL
// variable names the provider's route on the forwarder at fwdBase, its
// store-directory variables, if any, point into clientDir
// (apiKeyClientDirs), and the variable holds the session token.
// The values to redact from the scrollback are also returned: the secret
// in a variable, or the strings of a directory login (core.SecretStrings).
func profileEnv(base []string, p *core.NodeProfile, clientDir, loginDir, fwdBase string) (env, secrets []string) {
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
	if p.Provider != "" {
		in, ok := core.LookupAPIKeyInjection(p.Surface, p.Provider)
		prov, known := core.LookupProvider(p.Provider)
		if ok && known {
			env = append(env, in.BaseURLVar+"="+in.BaseURL(fwdBase+prov.Route))
			env = loginEnv(env, in, clientDir)
		}
	}
	if p.SecretVar != "" && !p.Secret.Empty() {
		v := p.Secret.Secret().Reveal()
		env = append(env, p.SecretVar+"="+v)
		secrets = []string{v}
	}
	if p.StoreDir && !p.Secret.Empty() {
		if in, ok := core.LookupInjection(p.Surface, core.KindSubscription); ok && in.DirectoryForm() {
			env = loginEnv(env, in, loginDir)
		}
		secrets = core.SecretStrings(p.Secret.Secret().Reveal())
	}
	return env, secrets
}

// apiKeyClientDirs are the subdirectories of an API-key session's private
// client directory its injection's store-directory variables name
// (core.StoreDirName), created empty for the session.
func apiKeyClientDirs(in core.Injection) []string {
	out := make([]string, 0, len(in.StoreDirVars))
	for _, v := range in.StoreDirVars {
		out = append(out, core.StoreDirName(v))
	}
	return out
}

// clientTimeout bounds one run of a client's import or export. A variable
// for tests.
var clientTimeout = time.Minute

// maxClientOutput bounds what an export may print.
const maxClientOutput = 1 << 20

// runClient runs the client at path with args, in env and directory dir,
// with stdin on its standard input, and returns what it printed on
// standard output. Its standard error is discarded: a client may print its
// login there. An error says only how the client ended, never what it
// printed.
func runClient(ctx context.Context, path string, args, env []string, dir string, stdin []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, clientTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = env
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(stdin)
	out := &capped{max: maxClientOutput}
	cmd.Stdout = out
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	switch {
	case ctx.Err() != nil:
		return nil, fmt.Errorf("%s %s did not finish within %s", filepath.Base(path), strings.Join(args, " "), clientTimeout)
	case err != nil:
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, fmt.Errorf("%s %s failed: %s", filepath.Base(path), strings.Join(args, " "), ee.ProcessState.String())
		}
		return nil, fmt.Errorf("running %s: %w", filepath.Base(path), err)
	case out.over:
		return nil, fmt.Errorf("%s %s printed more than %d bytes", filepath.Base(path), strings.Join(args, " "), maxClientOutput)
	}
	return out.b.Bytes(), nil
}

// capped keeps at most max bytes and notes more.
type capped struct {
	b    bytes.Buffer
	max  int
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.b.Len(); len(p) > room {
		c.over = true
		p = p[:max(room, 0)]
	}
	c.b.Write(p)
	return len(p), nil
}

// resolveClient finds the program argv0 names as the supervisor will: a
// name with a slash as is, relative to workDir; any other on env's PATH.
// The import and export run that same program.
func resolveClient(argv0 string, env []string, workDir string) (string, error) {
	notFound := func(why string) error {
		return (&core.Error{
			Code:    core.CodeInvalidArgument,
			Message: fmt.Sprintf("cannot run %q: %s", argv0, why),
			Details: map[string]string{"argv0": argv0},
		}).WithReason(core.ExitProfileRejected)
	}
	isExec := func(p string) bool {
		fi, err := os.Stat(p)
		return err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0
	}
	if strings.Contains(argv0, "/") {
		p := argv0
		if !filepath.IsAbs(p) {
			p = filepath.Join(workDir, p)
		}
		if !isExec(p) {
			return "", notFound("not an executable file")
		}
		return p, nil
	}
	path := ""
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], "PATH="); ok {
			path = v
			break
		}
	}
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(workDir, dir)
		}
		if p := filepath.Join(dir, argv0); isExec(p) {
			return p, nil
		}
	}
	return "", notFound("not found in the session's PATH (" + searchedPath(path, workDir) + ")")
}
