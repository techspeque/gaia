package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"text/tabwriter"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

const usageUsage = `usage: gaia usage [--since DURATION] [-o text|json]

Shows usage per credential: the sessions lent it and how long they ran,
and, for an API key, the requests the host's proxy forwarded by model,
with their tokens in and out ("unknown" counts requests whose response
carried none). --since limits it to the last DURATION, such as 90m, 36h
or 7d; without it, everything recorded. Credentials are named by their
name, never a secret.`

// Usage runs `gaia usage [--since DURATION] [-o text|json]` and returns the
// exit code.
func Usage(args []string, env Env) int {
	fs := flag.NewFlagSet("gaia usage", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var output, since string
	fs.StringVar(&output, "o", "text", "")
	fs.StringVar(&output, "output", "text", "")
	fs.StringVar(&since, "since", "", "")
	fs.Usage = func() { printText(env.Stderr, usageUsage) }
	bad := func(msg string) int {
		fmt.Fprintln(env.Stderr, "gaia: gaia usage: "+msg)
		printText(env.Stderr, usageUsage)
		return int(core.ExitUsage)
	}
	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		printText(env.Stderr, usageUsage)
		return 0
	}
	if err != nil {
		return bad(err.Error())
	}
	if fs.NArg() > 0 {
		return bad(fmt.Sprintf("unexpected argument %q", fs.Arg(0)))
	}
	if output != "text" && output != "json" {
		return bad(fmt.Sprintf("unknown output format %q, want text or json", output))
	}
	sinceSet := false
	fs.Visit(func(f *flag.Flag) { sinceSet = sinceSet || f.Name == "since" })
	if sinceSet {
		if _, err := core.ParseUsageSince(since); err != nil {
			return bad(errMessage(err))
		}
	} else {
		since = ""
	}
	u, err := env.Client.Usage(context.Background(), since)
	if err != nil {
		return env.Client.Fail(env.Stderr, err)
	}
	if output == "json" {
		err = writeIndentedJSON(env.Stdout, u)
	} else {
		err = writeUsageText(env.Stdout, u)
	}
	if err != nil {
		return env.Client.Fail(env.Stderr, err)
	}
	return 0
}

// Usage connects, then returns the usage over the last since (a
// core.ParseUsageSince duration), or everything recorded when since is "".
func (c *Client) Usage(ctx context.Context, since string) (core.UsageResponse, error) {
	var u core.UsageResponse
	if _, err := c.Connect(ctx); err != nil {
		return u, err
	}
	path := core.UsagePath
	if since != "" {
		path += "?" + url.Values{core.UsageSinceParam: {since}}.Encode()
	}
	if _, err := c.do(ctx, http.MethodGet, path, &u); err != nil {
		return u, err
	}
	if u.Credentials == nil {
		u.Credentials = []core.CredentialUsage{}
	}
	for i := range u.Credentials {
		if u.Credentials[i].Models == nil {
			u.Credentials[i].Models = []core.ModelUsage{}
		}
	}
	return u, nil
}

// writeUsageText writes a table with a row per credential and model; a
// credential with no API-key requests has one row with "-" for the model.
func writeUsageText(w io.Writer, u core.UsageResponse) error {
	if len(u.Credentials) == 0 {
		_, err := fmt.Fprintln(w, "no usage recorded")
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CREDENTIAL\tKIND\tPROVIDER\tSESSIONS\tRUNNING\tMODEL\tREQUESTS\tTOKENS IN\tTOKENS OUT\tUNKNOWN")
	for _, c := range u.Credentials {
		name, kind := c.Credential, orDash(string(c.Kind))
		if c.Removed {
			name += " (removed)"
		}
		lead := fmt.Sprintf("%s\t%s\t%s\t%d\t%s", name, kind, orDash(c.Provider), c.Sessions,
			runningTime(time.Duration(c.RunningSeconds)*time.Second))
		if len(c.Models) == 0 {
			fmt.Fprintf(tw, "%s\t-\t-\t-\t-\t-\n", lead)
			continue
		}
		for _, m := range c.Models {
			fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%d\t%d\n", lead, orDash(m.Model), m.Requests, m.TokensIn, m.TokensOut, m.UnknownRequests)
		}
	}
	return tw.Flush()
}

// runningTime formats d as "45s", "12m", "3h05m" or "2d04h".
func runningTime(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d/time.Hour), int(d%time.Hour/time.Minute))
	default:
		return fmt.Sprintf("%dd%02dh", int(d/(24*time.Hour)), int(d%(24*time.Hour)/time.Hour))
	}
}
