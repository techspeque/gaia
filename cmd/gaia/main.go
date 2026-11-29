// Command gaia is the single Gaia binary. The role (host, node or CLI
// client) is chosen by the first argument (ADR-0002).
package main

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"runtime/debug"

	"github.com/techspeque/gaia/cmd/gaia/cli"
)

// version and commit are set at build time with
// -ldflags "-X main.version=... -X main.commit=...".
var (
	version = "dev"
	commit  = ""
)

const usage = `usage: gaia <command> [flags]

  host [--state DIR] [--node] [--name NAME]
                                run the host daemon; --node also runs this
                                machine as a node (local-only mode); --name
                                is its tailnet and node name (default
                                gaia-<machine name>, then kept in the state)
       [--tailnet [--control-url URL] --allow ENTRY... | --allow-file PATH
        [--auth-key-file PATH]]
                                also join a tailnet and serve the API on it;
                                the auth key comes from $GAIA_AUTHKEY,
                                $TS_AUTHKEY or --auth-key-file, never a flag
       [--key-file PATH]        the credential store's key file (default
                                <user config dir>/gaia/store.key, made
                                when the first credential is added)
       [--heartbeat-interval D] [--missed-heartbeats N]
                                how often nodes heartbeat, and how many they
                                may miss before they are offline
  node --host NAME [--join [--auth-key-file PATH]] [--state DIR]
       [--name NAME] [--control-url URL]
                                run this machine as a node of the host NAME
                                (the host's tailnet name, which it logs as
                                tailnet_name) over the tailnet; --join (once)
                                joins the tailnet with the auth key, as for
                                the host; --name as for the host
  nodes [-o text|json]          list the machines registered with the host
  nodes remove NAME             remove a retired machine from the registry
  run --node NODE [--profile P] [--repo URL --branch B]
      (--wait [--detach-on-interrupt] | --detach | --interactive) [-- ARGV...]
                                start ARGV on NODE as a session (with a
                                profile, lent one of its credentials, and
                                ARGV defaults to its argv), with a repo
                                in the node's checkout of it, pushed after;
                                --wait acts as ARGV run here (launcher
                                contract v1: output, exit code, 90-99 for
                                Gaia's failures, stop on interrupt) and
                                defaults the repo and branch to this
                                checkout's; --detach prints the session id,
                                --interactive gives it a terminal and
                                attaches; the session runs on
  attach SESSION                show a session's terminal, recent output
                                first; input goes to an interactive
                                session; Ctrl-] detaches
  ls [-o text|json]             list the sessions the host knows
  stop SESSION                  stop a session (SIGTERM, SIGKILL after 10s)
  logs SESSION [-f|--follow]    print a session's output; --follow until
                                the session ends
  creds add NAME --kind subscription|api_key --provider P [--client C]
        [--expires DATE]        add a credential to the host's store; the
                                secret comes from a prompt or standard
                                input, never an argument or a variable
  creds list [-o text|json] [--events]
                                list credentials (never a secret), or who
                                added, rotated and removed them, and where
  creds rotate NAME [--expires DATE]
                                replace a credential's secret, as for add
  creds remove NAME             remove a credential and its secret
  unlock [--set-passphrase]     unlock the host's credential store when it
                                is sealed with a passphrase; or seal it
                                with a new passphrase (removes the key file)
  profiles add NAME --surface S --cred CRED [--cred CRED...] [--env K=V...]
        [-- DEFAULT ARGV...]    add a profile: a surface and a pool of
                                credentials, lent in --cred order
  profiles list [-o text|json]  list profiles
  profiles remove NAME          remove a profile
  usage [--since DURATION] [-o text|json]
                                usage per credential: sessions lent and
                                their running time, and API-key requests
                                and tokens by model; --since such as 7d
  service install (host [--node] [--tailnet ...] | node --host NAME)
                                run the daemon as a user service (systemd
                                user unit or launchd agent) and start it
  service uninstall             stop and remove that service; the state
                                directory stays
  --version                    print version, commit and platform
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run dispatches on args and returns the process exit code.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "--version", "-version":
		fmt.Fprintln(stdout, versionString(version, resolveCommit(commit, readBuildInfo)))
		return 0
	case "host":
		return runHost(args[1:], stderr, runtime.GOOS)
	case "node":
		return runNode(args[1:], stderr, runtime.GOOS)
	case "nodes":
		return cli.Nodes(args[1:], cliEnv(stdout, stderr))
	case "run":
		return cli.Run(args[1:], cliEnv(stdout, stderr))
	case "attach":
		return cli.Attach(args[1:], cliEnv(stdout, stderr))
	case "ls":
		return cli.Ls(args[1:], cliEnv(stdout, stderr))
	case "stop":
		return cli.Stop(args[1:], cliEnv(stdout, stderr))
	case "logs":
		return cli.Logs(args[1:], cliEnv(stdout, stderr))
	case "creds":
		return cli.Creds(args[1:], cliEnv(stdout, stderr))
	case "unlock":
		return cli.Unlock(args[1:], cliEnv(stdout, stderr))
	case "profiles":
		return cli.Profiles(args[1:], cliEnv(stdout, stderr))
	case "usage":
		return cli.Usage(args[1:], cliEnv(stdout, stderr))
	case "service":
		return runService(args[1:], stdout, stderr, runtime.GOOS)
	case "supervise":
		return runSupervise(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "gaia: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}

// cliEnv is the environment of the client commands: the default runtime
// directory, this binary's API and Gaia versions, and the process's
// standard input and its terminal, if any.
func cliEnv(stdout, stderr io.Writer) cli.Env {
	return cli.Env{
		Stdout: stdout, Stderr: stderr,
		Stdin: os.Stdin, Term: cli.StdinTerminal(),
		Client: &cli.Client{Version: version},
	}
}

// versionString formats the one-line --version output.
func versionString(version, commit string) string {
	return fmt.Sprintf("gaia %s (commit %s) %s/%s", version, commit, runtime.GOOS, runtime.GOARCH)
}

// resolveCommit returns the ldflags commit when set, else the VCS revision
// the Go toolchain embedded, else "unknown".
func resolveCommit(ldflagsCommit string, info func() (*debug.BuildInfo, bool)) string {
	if ldflagsCommit != "" {
		return ldflagsCommit
	}
	if bi, ok := info(); ok {
		rev, dirty := "", false
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				rev = s.Value
			case "vcs.modified":
				dirty = s.Value == "true"
			}
		}
		if rev != "" {
			if len(rev) > 12 {
				rev = rev[:12]
			}
			if dirty {
				rev += "-dirty"
			}
			return rev
		}
	}
	return "unknown"
}

func readBuildInfo() (*debug.BuildInfo, bool) { return debug.ReadBuildInfo() }
