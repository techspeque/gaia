//go:build linux || darwin

package node

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

// TestOpencodeTakesLoginFromPrivateDir is the check of docs/agents.md
// ("opencode: a login in a private directory") against the installed
// `opencode`, through Gaia's own directory form (core.Injections): with a
// throwaway HOME holding a planted API-key login, and the four XDG base
// directories pointed into a fresh private directory, `auth import` reads
// standard input and writes only there, `auth export` prints it back, and
// `opencode run` sends the imported key, never the planted one, to a local
// upstream that answers 401. Nothing is written under HOME; the database
// files are 0600; the key is in no file as plain text. Every command runs
// with --standalone, so the node user's own opencode service is never
// started or joined. No real credential is used and the environment is
// built from nothing. Skipped when `opencode` is not on PATH.
func TestOpencodeTakesLoginFromPrivateDir(t *testing.T) {
	opencode, err := exec.LookPath("opencode")
	if err != nil {
		t.Skip("opencode is not on PATH: the opencode confirmation (docs/agents.md) needs the installed CLI")
	}
	in, _ := core.LookupInjection(core.SurfaceOpencode, core.KindSubscription)
	const (
		planted = "sk-gaia-confirm-planted-0000000000000000"
		lent    = "sk-gaia-confirm-lent-11111111111111111111"
	)
	var mu sync.Mutex
	var seen []string // "lent", "planted", "other" or "none", per model request
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		which := "none"
		switch {
		case auth == "Bearer "+lent:
			which = "lent"
		case strings.Contains(auth, planted):
			which = "planted"
		case auth != "":
			which = "other"
		}
		mu.Lock()
		seen = append(seen, which)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid key","type":"invalid_request_error","code":"invalid_api_key"}}`))
	}))
	defer upstream.Close()
	requests := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := seen
		seen = nil
		return out
	}

	home := t.TempDir()
	base := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TERM=dumb",
		"USER=" + os.Getenv("USER"), "LOGNAME=" + os.Getenv("LOGNAME"),
		"OPENCODE_DISABLE_AUTOUPDATE=1",
		`OPENCODE_CONFIG_CONTENT={"provider":{"openai":{"options":{"baseURL":"` + upstream.URL + `/v1"}}}}`,
	}
	dir := filepath.Join(t.TempDir(), "private", "login")
	if err := makeLoginDir(dir, in); err != nil {
		t.Fatal(err)
	}
	private := loginEnv(base, in, dir)

	run := func(env []string, stdin string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, opencode, args...)
		cmd.Env = env
		cmd.Dir = t.TempDir()
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.Output()
		if ctx.Err() != nil {
			t.Fatalf("opencode %q did not finish in 90 s", args)
		}
		if err != nil && args[0] == "auth" {
			stderr := ""
			if ee, ok := err.(*exec.ExitError); ok {
				stderr = string(ee.Stderr)
			}
			t.Fatalf("opencode %q: %v\n%s%s", args, err, out, stderr)
		}
		return string(out)
	}
	list := []string{"auth", "list", "--format", "json", "--standalone"}

	// The throwaway HOME sees no login, then the planted one.
	if got := strings.TrimSpace(run(base, "", list...)); got != "[]" {
		t.Fatalf("the throwaway HOME sees logins: %s", got)
	}
	plantedLogin := `[{"id":"gaia-confirm-planted","integrationID":"openai","label":"gaia-confirm","active":true,` +
		`"value":{"type":"key","key":"` + planted + `"}}]`
	run(base, plantedLogin, in.ImportArgv...)
	exportedPlanted := run(base, "", in.ExportArgv...)
	if !strings.Contains(exportedPlanted, planted) {
		t.Fatalf("the planted login does not export: %s", strings.ReplaceAll(exportedPlanted, planted, "PLANTED"))
	}
	before := snapshot(t, home)

	// The private directory sees none; takes the lent one on stdin; exports it.
	if got := strings.TrimSpace(run(private, "", list...)); got != "[]" {
		t.Fatalf("the private directory sees the planted login: %s", strings.ReplaceAll(got, planted, "PLANTED"))
	}
	run(private, strings.ReplaceAll(exportedPlanted, planted, lent), in.ImportArgv...)
	got := run(private, "", in.ExportArgv...)
	if !strings.Contains(got, lent) || strings.Contains(got, planted) {
		t.Fatalf("the private export holds the lent login %v, the planted one %v",
			strings.Contains(got, lent), strings.Contains(got, planted))
	}

	// opencode run uses the imported login, not the planted one.
	runArgv := core.WithRunArgs([]string{opencode, "run", "-m", "openai/gpt-5.2", "say ok"}, in.RunArgs)
	run(private, "", runArgv[1:]...)
	reqs := requests()
	t.Logf("private run: model requests by credential: %v", reqs)
	if len(reqs) == 0 {
		t.Fatal("opencode run made no model request")
	}
	for _, w := range reqs {
		if w != "lent" {
			t.Errorf("a model request carried %s, want the lent key only", w)
		}
	}
	if after := snapshot(t, home); after != before {
		t.Errorf("the private-directory runs wrote under HOME:\nbefore\n%s\nafter\n%s", before, after)
	}

	// The control: with HOME alone, the planted key is sent.
	run(base, "", runArgv[1:]...)
	ctl := requests()
	t.Logf("HOME run: model requests by credential: %v", ctl)
	if len(ctl) == 0 || ctl[0] != "planted" {
		t.Errorf("the control run's requests %v, want the planted key", ctl)
	}

	// Modes, and no key in plain text under the private directory.
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("the private directory: %v %v", fi.Mode(), err)
	}
	dbs := 0
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if strings.HasPrefix(d.Name(), "opencode.db") {
			dbs++
			if fi, err := d.Info(); err == nil && fi.Mode().Perm() != 0o600 {
				t.Errorf("%s mode %o, want 600", p, fi.Mode().Perm())
			}
		}
		if b, err := os.ReadFile(p); err == nil && strings.Contains(string(b), lent) {
			t.Errorf("%s holds the lent key as plain text", p)
		}
		return nil
	})
	if dbs == 0 {
		t.Errorf("no opencode database under %s", dir)
	}
}

// snapshot lists every file under root with its size and modification
// time, one per line.
func snapshot(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		if d.IsDir() {
			b.WriteString(rel + "/\n")
			return nil
		}
		b.WriteString(rel + " " + fi.ModTime().UTC().Format(time.RFC3339Nano) + " " + strconv.FormatInt(fi.Size(), 10) + "\n")
		return nil
	})
	return b.String()
}
