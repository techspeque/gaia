package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// PasswordReader is a terminal that reads a line without echo. The
// terminal on standard input is one.
type PasswordReader interface {
	ReadPassword() ([]byte, error)
}

// maxSecret bounds a secret read from standard input.
const maxSecret = 64 << 10

// secretFlags are flag names that would carry a secret. A secret in an
// argument shows in the process list and the shell's history, so each is
// refused before anything else is read.
var secretFlags = []string{"secret", "token", "key", "api-key", "apikey", "password", "passphrase", "value"}

// secretEnv are variables that would carry a secret. Gaia never reads a
// secret from the environment; a set one is refused, so no one believes it
// was used.
var secretEnv = []string{"GAIA_SECRET", "GAIA_TOKEN", "GAIA_CREDENTIAL", "GAIA_PASSPHRASE"}

const credsUsage = `usage: gaia creds add NAME --kind subscription|api_key --provider P [--client C] [--expires DATE]
       gaia creds list [-o text|json] [--events]
       gaia creds rotate NAME [--expires DATE]
       gaia creds remove NAME

The secret is read from a prompt, without echo, or from standard input:
  printf '%s' "$TOKEN" | gaia creds add NAME --kind api_key --provider anthropic
It is never taken as an argument or an environment variable. DATE is
YYYY-MM-DD (UTC) or RFC 3339.`

// pipeHint says how a secret is given.
const pipeHint = `give the secret on standard input, e.g. printf '%s' "$TOKEN" | gaia creds add NAME ..., or type it at the prompt`

// Creds runs `gaia creds add|list|rotate|remove` and returns the exit code.
func Creds(args []string, env Env) int {
	if len(args) == 0 {
		printText(env.Stderr, credsUsage)
		return int(core.ExitUsage)
	}
	switch args[0] {
	case "-h", "--help", "-help", "help":
		printText(env.Stderr, credsUsage)
		return 0
	case "add":
		return credsAdd(args[1:], env)
	case "list", "ls":
		return credsList(args[1:], env)
	case "rotate":
		return credsRotate(args[1:], env)
	case "remove", "rm":
		return credsRemove(args[1:], env)
	}
	return credsUsageError(env, fmt.Sprintf("gaia creds: unknown command %q", args[0]))
}

func credsUsageError(env Env, msg string) int {
	if msg != "" {
		fmt.Fprintln(env.Stderr, "gaia: "+msg)
	}
	printText(env.Stderr, credsUsage)
	return int(core.ExitUsage)
}

// refuseSecretInputs refuses, without echoing any value, a flag in args that
// would carry a secret and a set variable of secretEnv. It returns a
// message, or "" when there is none.
func refuseSecretInputs(cmd string, args []string, env Env) string {
	for _, a := range args {
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "=")
		for _, f := range secretFlags {
			if strings.EqualFold(name, f) {
				return fmt.Sprintf("%s: --%s is refused: a secret is never an argument, where the process list and shell history keep it; %s", cmd, f, pipeHint)
			}
		}
	}
	for _, v := range secretEnv {
		if env.getenv(v) != "" {
			return fmt.Sprintf("%s: $%s is set, and Gaia never reads a secret from the environment; unset it and %s", cmd, v, pipeHint)
		}
	}
	return ""
}

// parseInterleaved parses args with fs, allowing flags before and after
// the positional arguments, and returns the positional ones. Every argument
// after "--" is positional, however it starts.
func parseInterleaved(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		// fs.Parse consumes a "--" it stops at; the rest is positional.
		if n := len(args) - len(rest); n > 0 && args[n-1] == "--" {
			return append(pos, rest...), nil
		}
		args = rest
		if len(args) == 0 {
			return pos, nil
		}
		if args[0] == "--" {
			return append(pos, args[1:]...), nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

// newCredsFlags returns a flag set whose own diagnostics are discarded:
// the caller reports the error, which names a flag and never a value.
func newCredsFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	return fs
}

// flagError describes a parse error by the flag alone: the flag package
// quotes a bad value, which might be a secret.
func flagError(err error) string {
	msg := err.Error()
	if i := strings.Index(msg, ": parse error"); i >= 0 {
		return msg[:i]
	}
	if strings.HasPrefix(msg, "invalid value") {
		if _, rest, ok := strings.Cut(msg, " for flag "); ok {
			flagName, _, _ := strings.Cut(rest, ":")
			return "invalid value for flag " + flagName
		}
	}
	return msg
}

// nameArg checks the positional arguments of a command taking NAME. An
// argument after NAME is refused without being shown: it may be a secret.
func nameArg(cmd string, pos []string) (string, string) {
	switch {
	case len(pos) == 0:
		return "", cmd + ": missing NAME"
	case len(pos) > 1:
		return "", fmt.Sprintf("%s: unexpected argument after NAME (not shown, as it may be a secret); %s", cmd, pipeHint)
	}
	if err := core.ValidCredentialName(pos[0]); err != nil {
		return "", cmd + ": " + errMessage(err)
	}
	return pos[0], ""
}

func errMessage(err error) string {
	var ce *core.Error
	if errors.As(err, &ce) {
		return ce.Message
	}
	return err.Error()
}

// parseExpires parses DATE: YYYY-MM-DD, as midnight UTC, or RFC 3339.
func parseExpires(v string) (*time.Time, error) {
	if v == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.DateOnly, v); err == nil {
		return &t, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return nil, fmt.Errorf("--expires %q: want YYYY-MM-DD or an RFC 3339 time", v)
	}
	t = t.UTC()
	return &t, nil
}

// readSecret reads a secret: from a prompt without echo when standard
// input is a terminal (twice, compared, when confirm is set), else all of
// standard input with trailing line ends removed.
func readSecret(env Env, prompt string, confirm bool) (core.Secret, error) {
	return readInput(env, prompt, confirm, false)
}

// readPassphrase is readSecret for a passphrase, which is one line: from
// standard input, a final line end is dropped and any other line break
// refuses the input, so two passphrases piped at once are never taken as
// one.
func readPassphrase(env Env, prompt string, confirm bool) (core.Secret, error) {
	return readInput(env, prompt, confirm, true)
}

func readInput(env Env, prompt string, confirm, oneLine bool) (core.Secret, error) {
	if pr, ok := env.Term.(PasswordReader); ok {
		v, err := promptSecret(env, pr, prompt)
		if err != nil {
			return core.Secret{}, err
		}
		if confirm {
			again, err := promptSecret(env, pr, "Repeat "+strings.ToLower(prompt[:1])+prompt[1:])
			if err != nil {
				return core.Secret{}, err
			}
			if again.Reveal() != v.Reveal() {
				return core.Secret{}, errors.New("the two entries differ; nothing was changed")
			}
		}
		return v, nil
	}
	if env.Stdin == nil {
		return core.Secret{}, errors.New("no secret given: " + pipeHint)
	}
	b, err := io.ReadAll(io.LimitReader(env.Stdin, maxSecret+1))
	if err != nil {
		return core.Secret{}, fmt.Errorf("reading standard input: %w", err)
	}
	if len(b) > maxSecret {
		clear(b)
		return core.Secret{}, fmt.Errorf("standard input holds more than %d KiB; a secret is shorter", maxSecret>>10)
	}
	var v string
	if oneLine {
		v = strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
		if strings.ContainsAny(v, "\r\n") {
			clear(b)
			return core.Secret{}, errors.New("standard input holds more than one line; a passphrase is one line, and nothing was changed")
		}
	} else {
		v = strings.TrimRight(string(b), "\r\n")
	}
	clear(b)
	if v == "" {
		return core.Secret{}, errors.New("standard input is empty: " + pipeHint)
	}
	return core.NewSecret(v), nil
}

func promptSecret(env Env, pr PasswordReader, prompt string) (core.Secret, error) {
	fmt.Fprint(env.Stderr, prompt)
	b, err := pr.ReadPassword()
	fmt.Fprintln(env.Stderr)
	if err != nil {
		return core.Secret{}, fmt.Errorf("reading from the terminal: %w", err)
	}
	v := strings.TrimRight(string(b), "\r\n")
	clear(b)
	if v == "" {
		return core.Secret{}, errors.New("nothing was typed; nothing was changed")
	}
	return core.NewSecret(v), nil
}

// credsFail reports err. A refusal from the host (bad input, a missing or
// taken name, a locked store, a node not enrolled) exits 1 with its
// message; anything else as Client.Fail does.
func credsFail(env Env, err error) int {
	var ce *core.Error
	if errors.As(err, &ce) {
		switch ce.Code {
		case core.CodeInvalidArgument, core.CodeNotFound, core.CodeConflict,
			core.CodeUnauthorized, core.CodeForbidden, core.CodeUnavailable:
			fmt.Fprintln(env.Stderr, "gaia: "+ce.Message)
			return 1
		}
	}
	return env.Client.Fail(env.Stderr, err)
}

func credsAdd(args []string, env Env) int {
	const cmd = "gaia creds add"
	if msg := refuseSecretInputs(cmd, args, env); msg != "" {
		return credsUsageError(env, msg)
	}
	fs := newCredsFlags(cmd)
	var kind, provider, client, expires string
	fs.StringVar(&kind, "kind", "", "")
	fs.StringVar(&provider, "provider", "", "")
	fs.StringVar(&client, "client", "", "")
	fs.StringVar(&expires, "expires", "", "")
	pos, err := parseInterleaved(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		printText(env.Stderr, credsUsage)
		return 0
	}
	if err != nil {
		return credsUsageError(env, cmd+": "+flagError(err))
	}
	name, msg := nameArg(cmd, pos)
	if msg != "" {
		return credsUsageError(env, msg)
	}
	k := core.CredentialKind(kind)
	if client == "" && k == core.KindSubscription {
		if cs := core.SubscriptionClients(provider); len(cs) == 1 {
			client = cs[0]
		}
	}
	exp, err := parseExpires(expires)
	if err != nil {
		return credsUsageError(env, cmd+": "+err.Error())
	}
	if err := core.ValidCredentialMeta(k, provider, client); err != nil {
		return credsUsageError(env, cmd+": "+errMessage(err))
	}
	// Before the prompt, so no secret is typed for a write that must fail.
	if err := env.Client.CredentialsWritable(context.Background()); err != nil {
		return credsFail(env, err)
	}
	secret, err := readSecret(env, "Secret for "+name+": ", false)
	if err != nil {
		fmt.Fprintln(env.Stderr, "gaia: "+cmd+": "+err.Error())
		return 1
	}
	c, err := env.Client.AddCredential(context.Background(), core.AddCredentialRequest{
		Name: name, Kind: k, Provider: provider, Client: client, ExpiresAt: exp,
		Secret: core.NewSecretPayload(secret),
	})
	if err != nil {
		return credsFail(env, err)
	}
	fmt.Fprintf(env.Stdout, "added credential %s (%s %s%s)\n", c.Name, c.Provider, c.Kind, forClient(c.Client))
	return 0
}

func forClient(client string) string {
	if client == "" {
		return ""
	}
	return " for " + client
}

func credsRotate(args []string, env Env) int {
	const cmd = "gaia creds rotate"
	if msg := refuseSecretInputs(cmd, args, env); msg != "" {
		return credsUsageError(env, msg)
	}
	fs := newCredsFlags(cmd)
	var expires string
	fs.StringVar(&expires, "expires", "", "")
	pos, err := parseInterleaved(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		printText(env.Stderr, credsUsage)
		return 0
	}
	if err != nil {
		return credsUsageError(env, cmd+": "+flagError(err))
	}
	name, msg := nameArg(cmd, pos)
	if msg != "" {
		return credsUsageError(env, msg)
	}
	exp, err := parseExpires(expires)
	if err != nil {
		return credsUsageError(env, cmd+": "+err.Error())
	}
	if err := env.Client.CredentialsWritable(context.Background()); err != nil {
		return credsFail(env, err)
	}
	secret, err := readSecret(env, "New secret for "+name+": ", false)
	if err != nil {
		fmt.Fprintln(env.Stderr, "gaia: "+cmd+": "+err.Error())
		return 1
	}
	c, err := env.Client.RotateCredential(context.Background(), name, core.RotateCredentialRequest{
		ExpiresAt: exp, Secret: core.NewSecretPayload(secret),
	})
	if err != nil {
		return credsFail(env, err)
	}
	fmt.Fprintf(env.Stdout, "rotated credential %s\n", c.Name)
	return 0
}

func credsRemove(args []string, env Env) int {
	const cmd = "gaia creds remove"
	if msg := refuseSecretInputs(cmd, args, env); msg != "" {
		return credsUsageError(env, msg)
	}
	fs := newCredsFlags(cmd)
	pos, err := parseInterleaved(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		printText(env.Stderr, credsUsage)
		return 0
	}
	if err != nil {
		return credsUsageError(env, cmd+": "+flagError(err))
	}
	name, msg := nameArg(cmd, pos)
	if msg != "" {
		return credsUsageError(env, msg)
	}
	c, err := env.Client.RemoveCredential(context.Background(), name)
	if err != nil {
		return credsFail(env, err)
	}
	fmt.Fprintf(env.Stdout, "removed credential %s\n", c.Name)
	return 0
}

func credsList(args []string, env Env) int {
	const cmd = "gaia creds list"
	fs := newCredsFlags(cmd)
	var output string
	var events bool
	fs.StringVar(&output, "o", "text", "")
	fs.StringVar(&output, "output", "text", "")
	fs.BoolVar(&events, "events", false, "")
	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		printText(env.Stderr, credsUsage)
		return 0
	}
	if err != nil {
		return credsUsageError(env, cmd+": "+flagError(err))
	}
	if fs.NArg() > 0 {
		return credsUsageError(env, cmd+": unexpected argument")
	}
	if output != "text" && output != "json" {
		return credsUsageError(env, fmt.Sprintf("%s: unknown output format %q, want text or json", cmd, output))
	}
	ctx := context.Background()
	if events {
		l, err := env.Client.ListCredentialEvents(ctx)
		if err != nil {
			return credsFail(env, err)
		}
		if output == "json" {
			err = writeIndentedJSON(env.Stdout, l)
		} else {
			err = writeEventsText(env.Stdout, l)
		}
		if err != nil {
			return env.Client.Fail(env.Stderr, err)
		}
		return 0
	}
	l, err := env.Client.ListCredentials(ctx)
	if err != nil {
		return credsFail(env, err)
	}
	if output == "json" {
		err = writeIndentedJSON(env.Stdout, l)
	} else {
		err = writeCredentialsText(env.Stdout, l, env.now())
	}
	if err != nil {
		return env.Client.Fail(env.Stderr, err)
	}
	return 0
}

// writeIndentedJSON writes v two-space indented with a trailing newline,
// as every `-o json` does.
func writeIndentedJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func writeCredentialsText(w io.Writer, l core.ListCredentialsResponse, now time.Time) error {
	if len(l.Credentials) == 0 {
		_, err := fmt.Fprintln(w, "no credentials")
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tKIND\tPROVIDER\tCLIENT\tEXPIRES\tROTATED")
	for _, c := range l.Credentials {
		client, expires, rotated := orDash(c.Client), "-", "-"
		if c.ExpiresAt != nil {
			expires = c.ExpiresAt.UTC().Format(time.DateOnly)
		}
		if c.RotatedAt != nil {
			rotated = ago(now, *c.RotatedAt)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", c.Name, c.Kind, c.Provider, client, expires, rotated)
	}
	return tw.Flush()
}

func writeEventsText(w io.Writer, l core.ListCredentialEventsResponse) error {
	if len(l.Events) == 0 {
		_, err := fmt.Fprintln(w, "no credential events")
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TIME\tACTION\tCREDENTIAL\tMACHINE")
	for _, e := range l.Events {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", e.At.UTC().Format(time.RFC3339), e.Action, e.Credential, e.Machine)
	}
	return tw.Flush()
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

const unlockUsage = `usage: gaia unlock [--set-passphrase]

Unlocks the host's credential store when it is sealed with a passphrase,
which a host restart locks again. --set-passphrase seals the store with a
new passphrase from now on (asked twice at a prompt); a key file the store
was sealed with is removed. The passphrase is read from a prompt without
echo, or from standard input. Run it on the host machine.`

// Unlock runs `gaia unlock [--set-passphrase]` and returns the exit code.
func Unlock(args []string, env Env) int {
	const cmd = "gaia unlock"
	usageErr := func(msg string) int {
		fmt.Fprintln(env.Stderr, "gaia: "+msg)
		fmt.Fprintln(env.Stderr, unlockUsage)
		return int(core.ExitUsage)
	}
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "-help" {
			fmt.Fprintln(env.Stderr, unlockUsage)
			return 0
		}
	}
	if msg := refuseSecretInputs(cmd, args, env); msg != "" {
		return usageErr(strings.Replace(msg, "gaia creds add NAME ...", "gaia unlock", 1))
	}
	fs := newCredsFlags(cmd)
	set := fs.Bool("set-passphrase", false, "")
	if err := fs.Parse(args); err != nil {
		return usageErr(cmd + ": " + flagError(err))
	}
	if fs.NArg() > 0 {
		return usageErr(cmd + ": unexpected argument (not shown, as it may be a secret); give the passphrase at the prompt or on standard input")
	}
	ctx := context.Background()
	st, err := env.Client.StoreStatus(ctx)
	if isCode(err, core.CodeNotFound) {
		fmt.Fprintln(env.Stderr, "gaia: gaia unlock runs on the host machine, whose daemon holds the credential store; this machine's daemon does not")
		return 1
	}
	if err != nil {
		return credsFail(env, err)
	}
	if *set {
		if st.Locked && st.Source == core.StoreSourcePassphrase {
			fmt.Fprintln(env.Stderr, "gaia: the credential store is locked: run gaia unlock first, then gaia unlock --set-passphrase")
			return 1
		}
		pass, err := readPassphrase(env, "New passphrase: ", true)
		if err != nil {
			fmt.Fprintln(env.Stderr, "gaia: "+cmd+": "+err.Error())
			return 1
		}
		res, err := env.Client.SetPassphrase(ctx, pass)
		if err != nil {
			return credsFail(env, err)
		}
		fmt.Fprintln(env.Stdout, "the credential store is now sealed with the passphrase; after each host restart it stays locked until gaia unlock")
		if res.KeyFileRemoved {
			fmt.Fprintln(env.Stdout, "the key file it was sealed with is removed")
		}
		return 0
	}
	switch {
	case st.Source == core.StoreSourceNone:
		fmt.Fprintln(env.Stdout, "the credential store holds nothing yet and has no passphrase; nothing to unlock")
		return 0
	case st.Source != core.StoreSourcePassphrase:
		fmt.Fprintln(env.Stdout, "the credential store opens with its key file; nothing to unlock")
		return 0
	case !st.Locked:
		fmt.Fprintln(env.Stdout, "the credential store is already unlocked")
		return 0
	}
	pass, err := readPassphrase(env, "Passphrase: ", false)
	if err != nil {
		fmt.Fprintln(env.Stderr, "gaia: "+cmd+": "+err.Error())
		return 1
	}
	if _, err := env.Client.Unlock(ctx, pass); err != nil {
		if isCode(err, core.CodeUnauthorized) {
			fmt.Fprintln(env.Stderr, "gaia: the passphrase does not open the credential store")
			return 1
		}
		return credsFail(env, err)
	}
	fmt.Fprintln(env.Stdout, "the credential store is unlocked")
	return 0
}

// printText writes s and a newline; s is text, not a format.
func printText(w io.Writer, s string) { _, _ = io.WriteString(w, s+"\n") }

func isCode(err error, code core.ErrorCode) bool {
	return err != nil && errors.Is(err, core.NewError(code, ""))
}

// ListCredentials connects, then returns every credential's metadata.
func (c *Client) ListCredentials(ctx context.Context) (core.ListCredentialsResponse, error) {
	var l core.ListCredentialsResponse
	if _, err := c.Connect(ctx); err != nil {
		return l, err
	}
	if _, err := c.do(ctx, http.MethodGet, core.CredentialsPath, &l); err != nil {
		return l, err
	}
	if l.Credentials == nil {
		l.Credentials = []core.Credential{}
	}
	return l, nil
}

// ListCredentialEvents connects, then returns the credential events.
func (c *Client) ListCredentialEvents(ctx context.Context) (core.ListCredentialEventsResponse, error) {
	var l core.ListCredentialEventsResponse
	if _, err := c.Connect(ctx); err != nil {
		return l, err
	}
	if _, err := c.do(ctx, http.MethodGet, core.CredentialEventsPath, &l); err != nil {
		return l, err
	}
	if l.Events == nil {
		l.Events = []core.CredentialEvent{}
	}
	return l, nil
}

// AddCredential connects, then adds a credential. The request's secret
// goes on the wire through MarshalWire only.
func (c *Client) AddCredential(ctx context.Context, req core.AddCredentialRequest) (core.Credential, error) {
	var r core.AddCredentialResponse
	if _, err := c.Connect(ctx); err != nil {
		return r.Credential, err
	}
	_, err := c.send(ctx, c.httpClient(), http.MethodPost, core.CredentialsPath, req, &r)
	return r.Credential, err
}

// RotateCredential connects, then replaces the secret of the credential
// called name.
func (c *Client) RotateCredential(ctx context.Context, name string, req core.RotateCredentialRequest) (core.Credential, error) {
	var r core.RotateCredentialResponse
	if _, err := c.Connect(ctx); err != nil {
		return r.Credential, err
	}
	_, err := c.send(ctx, c.httpClient(), http.MethodPost, core.CredentialRotatePath(name), req, &r)
	return r.Credential, err
}

// RemoveCredential connects, then removes the credential called name.
func (c *Client) RemoveCredential(ctx context.Context, name string) (core.Credential, error) {
	var r core.RemoveCredentialResponse
	if _, err := c.Connect(ctx); err != nil {
		return r.Credential, err
	}
	_, err := c.do(ctx, http.MethodDelete, core.CredentialPath(name), &r)
	return r.Credential, err
}

// CredentialsWritable connects, then asks the host whether a credential
// write could proceed, so a command can stop before it asks for a secret.
// A daemon without the route is not a refusal: the write itself then
// reports any problem. Such a daemon answers 404, or 405 where a pre-fix
// host's methodless /credentials/{name} route (DELETE only) matches the
// path.
func (c *Client) CredentialsWritable(ctx context.Context) error {
	if _, err := c.Connect(ctx); err != nil {
		return err
	}
	var ok struct{}
	status, err := c.do(ctx, http.MethodGet, core.CredentialsWritablePath, &ok)
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		return nil
	}
	return err
}

// StoreStatus connects, then reports the credential store's state.
func (c *Client) StoreStatus(ctx context.Context) (core.StoreStatus, error) {
	var s core.StoreStatus
	if _, err := c.Connect(ctx); err != nil {
		return s, err
	}
	_, err := c.do(ctx, http.MethodGet, core.StorePath, &s)
	return s, err
}

// unlockTimeout bounds an unlock or passphrase change: the key derivation
// is slow by design.
const unlockTimeout = time.Minute

// Unlock connects, then unlocks the store with pass.
func (c *Client) Unlock(ctx context.Context, pass core.Secret) (core.StoreStatus, error) {
	var s core.StoreStatus
	if _, err := c.Connect(ctx); err != nil {
		return s, err
	}
	_, err := c.send(ctx, c.httpClientTimeout(unlockTimeout), http.MethodPost, core.StoreUnlockPath,
		core.UnlockRequest{Passphrase: core.NewSecretPayload(pass)}, &s)
	return s, err
}

// SetPassphrase connects, then seals the store with pass from now on.
func (c *Client) SetPassphrase(ctx context.Context, pass core.Secret) (core.StoreStatus, error) {
	var s core.StoreStatus
	if _, err := c.Connect(ctx); err != nil {
		return s, err
	}
	_, err := c.send(ctx, c.httpClientTimeout(unlockTimeout), http.MethodPost, core.StorePassphrasePath,
		core.SetPassphraseRequest{Passphrase: core.NewSecretPayload(pass)}, &s)
	return s, err
}
