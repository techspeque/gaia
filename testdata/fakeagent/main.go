//go:build linux || darwin

// Command fakeagent stands in for an agent CLI in tests. It runs the steps
// given as arguments, in order:
//
//	print:TEXT     write TEXT and a newline
//	write:TEXT     write TEXT in one write, no newline
//	stream:N:DUR   write "line 1" … "line N", one per DUR
//	sleep:DUR      sleep (a Go duration)
//	ignore-term    ignore SIGTERM from now on
//	tty            write "tty=yes" or "tty=no" for stdin, then for stdout
//	size           write "size=ROWSxCOLS" of the terminal on stdin
//	wait-winch     wait (up to 10 s) for SIGWINCH, then do "size"
//	echo           read one line from stdin, write "got:LINE"
//	pwd            write the working directory
//	env:NAME       write "NAME=VALUE", or "NAME unset"
//	environ        write every environment variable, NAME=VALUE, sorted, one per line
//	login          write the login a Claude Code client would use: "login=env" when
//	               CLAUDE_CODE_OAUTH_TOKEN is set, else "login=file:PATH" for
//	               $CLAUDE_CONFIG_DIR/.credentials.json (with CLAUDE_CONFIG_DIR set)
//	               or $HOME/.claude/.credentials.json (without) when it exists, else
//	               "login=none"
//	stat:PATH      write "PATH mode=MODE entries=N" for a directory, or "PATH missing";
//	               $NAME in PATH is the variable's value
//	envsplit:NAME  write "NAME=" and the first half of the value, pause 200 ms,
//	               then write the second half and a newline: two writes
//	args           write each argument after "args" on its own line, quoted, and stop
//	spawn          start a grandchild that ignores SIGTERM and sleeps an hour, in
//	               this process group, and write "grandchild=PID"
//	kill:SIG       send signal SIG (e.g. KILL) to itself
//	call:BASEVAR:KEYVAR:PATH
//	               POST "{}" to $BASEVAR followed by PATH with "Authorization: Bearer
//	               $KEYVAR" and write "call=STATUS BODY" on one line (newlines in
//	               the answer's body as spaces), or "call=error" when no answer came
//	save:NAME:PATH write the value of $NAME to the file PATH (mode 0600), and
//	               nothing to the output
//	exit:N         exit with code N
//
// "\n" in TEXT is a newline. With no exit step it exits 0.
//
// Run under the base name "claude", "-p TEXT" is the steps "login" and
// "env:CLAUDE_CODE_OAUTH_TOKEN", as a headless Claude Code would
// authenticate, and, with ANTHROPIC_BASE_URL set, the step
// "call:ANTHROPIC_BASE_URL:ANTHROPIC_AUTH_TOKEN:/v1/messages", the model
// request it would make; TEXT is ignored.
//
// Run under the base name "opencode" it keeps a login as opencode would,
// in the file $XDG_DATA_HOME/opencode/auth.json, or
// $HOME/.local/share/opencode/auth.json without XDG_DATA_HOME (the file
// stands in for opencode's database; docs/agents.md):
//
//	auth import    read the login from stdin and store it (file 0600, its
//	               directory 0700); fails with an empty stdin, or with
//	               GAIA_FAKE_IMPORT_FAIL=1
//	auth export    print the stored login exactly; fails without one, or
//	               with GAIA_FAKE_EXPORT_FAIL=1
//	run TEXT STEPS write "login=dir:PATH" for the stored login, or
//	               "login=none", and "login-sha=HEX" (the first 12 hex digits
//	               of its SHA-256, "none" without one); with GAIA_FAKE_REWRITE=1
//	               store the login with "-r" appended, as a client refreshing
//	               it would; with OPENAI_API_KEY set and the openai provider's
//	               baseURL in OPENCODE_CONFIG_CONTENT, make the model request
//	               it would: the step call to BASEURL/chat/completions with the
//	               key; then run STEPS. TEXT is ignored.
//
// Arguments starting with "--" are ignored, in every argv. Any other argv
// runs its steps as usual.
package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func main() {
	var winch chan os.Signal
	in := bufio.NewReader(os.Stdin)
	args := os.Args[1:]
	switch filepath.Base(os.Args[0]) {
	case "claude":
		args = claudeArgs(args)
	case "opencode":
		args = opencodeArgs(args)
	}
	for i, step := range args {
		name, arg, _ := strings.Cut(step, ":")
		switch name {
		case "print":
			out(unescape(arg) + "\n")
		case "write":
			out(unescape(arg))
		case "stream":
			n, d, _ := strings.Cut(arg, ":")
			count := atoi(n)
			for j := 1; j <= count; j++ {
				out(fmt.Sprintf("line %d\n", j))
				time.Sleep(duration(d))
			}
		case "sleep":
			time.Sleep(duration(arg))
		case "ignore-term":
			signal.Ignore(syscall.SIGTERM)
		case "tty":
			out(fmt.Sprintf("tty=%s\ntty=%s\n", isTTY(0), isTTY(1)))
		case "size":
			out(size() + "\n")
		case "wait-winch":
			if winch == nil {
				winch = make(chan os.Signal, 1)
				signal.Notify(winch, syscall.SIGWINCH)
			}
			out("waiting for winch\n")
			select {
			case <-winch:
			case <-time.After(10 * time.Second):
				out("no winch\n")
			}
			out(size() + "\n")
		case "echo":
			line, err := in.ReadString('\n')
			if err != nil {
				fail("echo: %v", err)
			}
			out("got:" + strings.TrimRight(line, "\r\n") + "\n")
		case "pwd":
			wd, err := os.Getwd()
			if err != nil {
				fail("pwd: %v", err)
			}
			out(wd + "\n")
		case "env":
			if v, ok := os.LookupEnv(arg); ok {
				out(arg + "=" + v + "\n")
			} else {
				out(arg + " unset\n")
			}
		case "environ":
			env := os.Environ()
			slices.Sort(env)
			for _, kv := range env {
				out(kv + "\n")
			}
		case "login":
			out("login=" + login() + "\n")
		case "oc-import":
			ocImport(in)
		case "oc-export":
			ocExport()
		case "oc-login":
			ocLogin()
		case "stat":
			arg = os.ExpandEnv(arg)
			fi, err := os.Stat(arg)
			if err != nil {
				out(arg + " missing\n")
				break
			}
			entries, _ := os.ReadDir(arg)
			out(fmt.Sprintf("%s mode=%o entries=%d\n", arg, fi.Mode().Perm(), len(entries)))
		case "envsplit":
			v := os.Getenv(arg)
			out(arg + "=" + v[:len(v)/2])
			time.Sleep(200 * time.Millisecond)
			out(v[len(v)/2:] + "\n")
		case "args":
			for _, a := range args[i+1:] {
				out(strconv.Quote(a) + "\n")
			}
			return
		case "spawn":
			self, err := os.Executable()
			if err != nil {
				fail("spawn: %v", err)
			}
			cmd := exec.Command(self, "ignore-term", "sleep:1h")
			cmd.Stdout = os.Stdout
			cmd.Stderr = os.Stderr
			if err := cmd.Start(); err != nil {
				fail("spawn: %v", err)
			}
			out(fmt.Sprintf("grandchild=%d\n", cmd.Process.Pid))
		case "kill":
			sig := unix.SignalNum("SIG" + arg)
			if sig == 0 {
				fail("kill: unknown signal %q", arg)
			}
			_ = syscall.Kill(os.Getpid(), sig)
			time.Sleep(10 * time.Second)
			fail("kill: still alive after SIG%s", arg)
		case "call":
			call(arg)
		case "save":
			name, path, ok := strings.Cut(arg, ":")
			if !ok {
				fail("save: want NAME:PATH, got %q", arg)
			}
			if err := os.WriteFile(path, []byte(os.Getenv(name)), 0o600); err != nil {
				fail("save: %v", err)
			}
		case "exit":
			os.Exit(atoi(arg))
		default:
			fail("unknown step %q", step)
		}
	}
}

// claudeArgs replaces "-p TEXT" with the steps a headless Claude Code
// login check stands for.
func claudeArgs(args []string) []string {
	var outArgs []string
	for i := 0; i < len(args); i++ {
		if args[i] == "-p" {
			outArgs = append(outArgs, "login", "env:CLAUDE_CODE_OAUTH_TOKEN")
			if _, ok := os.LookupEnv("ANTHROPIC_BASE_URL"); ok {
				outArgs = append(outArgs, "call:ANTHROPIC_BASE_URL:ANTHROPIC_AUTH_TOKEN:/v1/messages")
			}
			i++ // TEXT
			continue
		}
		outArgs = append(outArgs, args[i])
	}
	return outArgs
}

// opencodeArgs maps an opencode command line to steps.
func opencodeArgs(args []string) []string {
	rest := func(from int) []string {
		var out []string
		for _, a := range args[from:] {
			if !strings.HasPrefix(a, "--") {
				out = append(out, a)
			}
		}
		return out
	}
	switch {
	case len(args) >= 2 && args[0] == "auth" && args[1] == "import":
		return []string{"oc-import"}
	case len(args) >= 2 && args[0] == "auth" && args[1] == "export":
		return []string{"oc-export"}
	case len(args) >= 1 && args[0] == "run":
		steps := rest(1)
		if len(steps) > 0 {
			steps = steps[1:] // TEXT
		}
		pre := []string{"oc-login"}
		if base := opencodeBaseURL(); base != "" && os.Getenv("OPENAI_API_KEY") != "" {
			_ = os.Setenv(ocBaseVar, base)
			pre = append(pre, "call:"+ocBaseVar+":OPENAI_API_KEY:/chat/completions")
		}
		return append(pre, steps...)
	}
	return rest(0)
}

// ocBaseVar carries the base URL a fake opencode read from its
// configuration to its call step.
const ocBaseVar = "GAIA_FAKE_OPENAI_BASE_URL"

// opencodeBaseURL is the openai provider's baseURL in
// OPENCODE_CONFIG_CONTENT, or "".
func opencodeBaseURL() string {
	var cfg struct {
		Provider struct {
			OpenAI struct {
				Options struct {
					BaseURL string `json:"baseURL"`
				} `json:"options"`
			} `json:"openai"`
		} `json:"provider"`
	}
	if json.Unmarshal([]byte(os.Getenv("OPENCODE_CONFIG_CONTENT")), &cfg) != nil {
		return ""
	}
	return cfg.Provider.OpenAI.Options.BaseURL
}

// ocLoginPath is where the fake opencode keeps its login.
func ocLoginPath() string {
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		data = filepath.Join(os.Getenv("HOME"), ".local", "share")
	}
	return filepath.Join(data, "opencode", "auth.json")
}

func ocImport(in *bufio.Reader) {
	if os.Getenv("GAIA_FAKE_IMPORT_FAIL") == "1" {
		fail("auth import: refused on cue")
	}
	b, err := io.ReadAll(in)
	if err != nil || len(b) == 0 {
		fail("auth import: no credentials on stdin")
	}
	writeLogin(b)
	out("Imported 1 credential\n")
}

func writeLogin(b []byte) {
	p := ocLoginPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		fail("storing the login: %v", err)
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		fail("storing the login: %v", err)
	}
}

func ocExport() {
	if os.Getenv("GAIA_FAKE_EXPORT_FAIL") == "1" {
		fail("auth export: refused on cue")
	}
	b, err := os.ReadFile(ocLoginPath())
	if err != nil {
		fail("auth export: no stored credentials")
	}
	out(string(b))
}

func ocLogin() {
	p := ocLoginPath()
	b, err := os.ReadFile(p)
	if err != nil {
		out("login=none\nlogin-sha=none\n")
		return
	}
	sum := sha256.Sum256(b)
	out("login=dir:" + p + "\nlogin-sha=" + hex.EncodeToString(sum[:])[:12] + "\n")
	if os.Getenv("GAIA_FAKE_REWRITE") == "1" {
		writeLogin(append(b, "-r"...))
	}
}

// call makes the request of the step call:BASEVAR:KEYVAR:PATH.
func call(arg string) {
	parts := strings.SplitN(arg, ":", 3)
	if len(parts) != 3 {
		fail("call: want BASEVAR:KEYVAR:PATH, got %q", arg)
	}
	req, err := http.NewRequest(http.MethodPost, os.Getenv(parts[0])+parts[2], strings.NewReader("{}"))
	if err != nil {
		fail("call: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+os.Getenv(parts[1]))
	res, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		out("call=error\n")
		return
	}
	b, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	_ = res.Body.Close()
	body := strings.TrimSpace(strings.ReplaceAll(string(b), "\n", " "))
	out(fmt.Sprintf("call=%d %s\n", res.StatusCode, body))
}

// login is the login Claude Code would use (docs/agents.md): the token
// variable first, then the credentials file of its configuration
// directory.
func login() string {
	if _, ok := os.LookupEnv("CLAUDE_CODE_OAUTH_TOKEN"); ok {
		return "env"
	}
	var p string
	if dir, ok := os.LookupEnv("CLAUDE_CONFIG_DIR"); ok {
		p = filepath.Join(dir, ".credentials.json")
	} else {
		p = filepath.Join(os.Getenv("HOME"), ".claude", ".credentials.json")
	}
	if _, err := os.Stat(p); err == nil {
		return "file:" + p
	}
	return "none"
}

func out(s string) {
	if _, err := os.Stdout.WriteString(s); err != nil {
		os.Exit(70)
	}
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "fakeagent: "+format+"\n", args...)
	os.Exit(70)
}

func unescape(s string) string { return strings.ReplaceAll(s, `\n`, "\n") }

func atoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		fail("bad number %q", s)
	}
	return n
}

func duration(s string) time.Duration {
	d, err := time.ParseDuration(s)
	if err != nil {
		fail("bad duration %q", s)
	}
	return d
}

func isTTY(fd int) string {
	if _, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ); err == nil {
		return "yes"
	}
	return "no"
}

func size() string {
	ws, err := unix.IoctlGetWinsize(0, unix.TIOCGWINSZ)
	if err != nil {
		return "size=none"
	}
	return fmt.Sprintf("size=%dx%d", ws.Row, ws.Col)
}
