package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/techspeque/gaia/internal/core"
)

const profilesUsage = `usage: gaia profiles add NAME --surface claude-code|opencode --cred CRED [--cred CRED...]
                         [--env K=V...] [-- DEFAULT ARGV...]
       gaia profiles list [-o text|json]
       gaia profiles remove NAME

A profile names an agent surface and a pool of credentials, lent to its
sessions in the order of --cred: the first one free. --env sets settings in
the session's environment; a variable that carries a credential is refused.
gaia run --profile NAME with no argv runs the default argv.`

// Profiles runs `gaia profiles add|list|remove` and returns the exit code.
func Profiles(args []string, env Env) int {
	if len(args) == 0 {
		printText(env.Stderr, profilesUsage)
		return int(core.ExitUsage)
	}
	switch args[0] {
	case "-h", "--help", "-help", "help":
		printText(env.Stderr, profilesUsage)
		return 0
	case "add":
		return profilesAdd(args[1:], env)
	case "list", "ls":
		return profilesList(args[1:], env)
	case "remove", "rm":
		return profilesRemove(args[1:], env)
	}
	return profilesUsageError(env, fmt.Sprintf("gaia profiles: unknown command %q", args[0]))
}

func profilesUsageError(env Env, msg string) int {
	if msg != "" {
		fmt.Fprintln(env.Stderr, "gaia: "+msg)
	}
	printText(env.Stderr, profilesUsage)
	return int(core.ExitUsage)
}

// listFlag is a repeatable string flag, in the order given.
type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

// profileNameArg checks the one positional NAME of a profile command.
func profileNameArg(cmd string, pos []string) (string, string) {
	switch {
	case len(pos) == 0:
		return "", cmd + ": missing NAME"
	case len(pos) > 1:
		return "", fmt.Sprintf("%s: unexpected argument %q", cmd, pos[1])
	}
	if err := core.ValidProfileName(pos[0]); err != nil {
		return "", cmd + ": " + errMessage(err)
	}
	return pos[0], ""
}

func profilesAdd(args []string, env Env) int {
	const cmd = "gaia profiles add"
	flags, argv := args, []string(nil)
	if i := slices.Index(args, "--"); i >= 0 {
		flags, argv = args[:i], args[i+1:]
	}
	fs := newCredsFlags(cmd)
	var surface string
	var pool, envs listFlag
	fs.StringVar(&surface, "surface", "", "")
	fs.Var(&pool, "cred", "")
	fs.Var(&envs, "env", "")
	pos, err := parseInterleaved(fs, flags)
	if errors.Is(err, flag.ErrHelp) {
		printText(env.Stderr, profilesUsage)
		return 0
	}
	if err != nil {
		return profilesUsageError(env, cmd+": "+flagError(err))
	}
	name, msg := profileNameArg(cmd, pos)
	if msg != "" {
		return profilesUsageError(env, msg)
	}
	tmpl := map[string]string{}
	for _, kv := range envs {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			// Not shown: a value given by mistake may be a secret.
			return profilesUsageError(env, cmd+": --env wants NAME=VALUE")
		}
		if _, dup := tmpl[k]; dup {
			return profilesUsageError(env, fmt.Sprintf("%s: --env %s is given twice", cmd, k))
		}
		tmpl[k] = v
	}
	req := core.AddProfileRequest{Name: name, Surface: core.SurfaceName(surface), Pool: pool, Argv: argv, Env: tmpl}
	if len(req.Env) == 0 {
		req.Env = nil
	}
	if err := req.Validate(); err != nil {
		return profilesUsageError(env, cmd+": "+errMessage(err))
	}
	p, err := env.Client.AddProfile(context.Background(), req)
	if err != nil {
		return credsFail(env, err)
	}
	fmt.Fprintf(env.Stdout, "added profile %s (%s, pool %s)\n", p.Name, p.Surface, strings.Join(p.Pool, ", "))
	return 0
}

func profilesRemove(args []string, env Env) int {
	const cmd = "gaia profiles remove"
	fs := newCredsFlags(cmd)
	pos, err := parseInterleaved(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		printText(env.Stderr, profilesUsage)
		return 0
	}
	if err != nil {
		return profilesUsageError(env, cmd+": "+flagError(err))
	}
	name, msg := profileNameArg(cmd, pos)
	if msg != "" {
		return profilesUsageError(env, msg)
	}
	p, err := env.Client.RemoveProfile(context.Background(), name)
	if err != nil {
		return credsFail(env, err)
	}
	fmt.Fprintf(env.Stdout, "removed profile %s\n", p.Name)
	return 0
}

func profilesList(args []string, env Env) int {
	const cmd = "gaia profiles list"
	fs := newCredsFlags(cmd)
	var output string
	fs.StringVar(&output, "o", "text", "")
	fs.StringVar(&output, "output", "text", "")
	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		printText(env.Stderr, profilesUsage)
		return 0
	}
	if err != nil {
		return profilesUsageError(env, cmd+": "+flagError(err))
	}
	if fs.NArg() > 0 {
		return profilesUsageError(env, fmt.Sprintf("%s: unexpected argument %q", cmd, fs.Arg(0)))
	}
	if output != "text" && output != "json" {
		return profilesUsageError(env, fmt.Sprintf("%s: unknown output format %q, want text or json", cmd, output))
	}
	l, err := env.Client.ListProfiles(context.Background())
	if err != nil {
		return credsFail(env, err)
	}
	if output == "json" {
		err = writeIndentedJSON(env.Stdout, l)
	} else {
		err = writeProfilesText(env.Stdout, l)
	}
	if err != nil {
		return env.Client.Fail(env.Stderr, err)
	}
	return 0
}

func writeProfilesText(w io.Writer, l core.ListProfilesResponse) error {
	if len(l.Profiles) == 0 {
		_, err := fmt.Fprintln(w, "no profiles")
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSURFACE\tPOOL\tARGV\tENV")
	for _, p := range l.Profiles {
		argv := "-"
		if len(p.Argv) > 0 {
			argv = command(p.Argv)
		}
		keys := make([]string, 0, len(p.Env))
		for k := range p.Env {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		envs := make([]string, 0, len(keys))
		for _, k := range keys {
			envs = append(envs, k+"="+p.Env[k])
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", p.Name, p.Surface, strings.Join(p.Pool, ","), argv,
			orDash(strings.Join(envs, " ")))
	}
	return tw.Flush()
}

// ListProfiles connects, then returns every profile.
func (c *Client) ListProfiles(ctx context.Context) (core.ListProfilesResponse, error) {
	var l core.ListProfilesResponse
	if _, err := c.Connect(ctx); err != nil {
		return l, err
	}
	if _, err := c.do(ctx, http.MethodGet, core.ProfilesPath, &l); err != nil {
		return l, err
	}
	if l.Profiles == nil {
		l.Profiles = []core.Profile{}
	}
	return l, nil
}

// AddProfile connects, then adds the profile req describes.
func (c *Client) AddProfile(ctx context.Context, req core.AddProfileRequest) (core.Profile, error) {
	var r core.AddProfileResponse
	if _, err := c.Connect(ctx); err != nil {
		return r.Profile, err
	}
	_, err := c.send(ctx, c.httpClient(), http.MethodPost, core.ProfilesPath, req, &r)
	return r.Profile, err
}

// RemoveProfile connects, then removes the profile called name.
func (c *Client) RemoveProfile(ctx context.Context, name string) (core.Profile, error) {
	var r core.RemoveProfileResponse
	if _, err := c.Connect(ctx); err != nil {
		return r.Profile, err
	}
	_, err := c.do(ctx, http.MethodDelete, core.ProfilePath(name), &r)
	return r.Profile, err
}
