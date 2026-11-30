//go:build linux || darwin

package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/techspeque/gaia/internal/core"
)

const (
	profilesFixture      = "../../../testdata/contract/gaia/api-v1/profiles.json"
	profilesEmptyFixture = "../../../testdata/contract/gaia/api-v1/profiles-empty.json"
)

// testProfileID is the id of the profiles the fake daemons answer with; a
// zero ProfileID does not encode.
var testProfileID = core.NewProfileID([16]byte{9})

// TestProfilesAdd: --cred order is the pool order; --env and the default
// argv after -- reach the host.
func TestProfilesAdd(t *testing.T) {
	d := newSessionDaemon()
	var got core.AddProfileRequest
	d.mux.HandleFunc("POST "+core.ProfilesPath, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		writeJSON(w, http.StatusOK, core.AddProfileResponse{Profile: core.Profile{
			ID: testProfileID, Name: got.Name, Surface: got.Surface, Pool: got.Pool, Argv: got.Argv, Env: got.Env}})
	})
	c := &Client{Dir: fakeDaemon(t, d)}
	code, out, errOut := runCmd(Profiles, c, "add", "claude-max", "--surface", "claude-code",
		"--cred", "claude-b", "--env", "DISABLE_AUTOUPDATER=1", "--cred", "claude-a", "--env", "X=a=b",
		"--", "claude", "--model", "opus")
	if code != 0 || out != "added profile claude-max (claude-code, pool claude-b, claude-a)\n" {
		t.Fatalf("exit %d %q %q", code, out, errOut)
	}
	if strings.Join(got.Pool, ",") != "claude-b,claude-a" || strings.Join(got.Argv, " ") != "claude --model opus" ||
		got.Env["DISABLE_AUTOUPDATER"] != "1" || got.Env["X"] != "a=b" || got.Surface != core.SurfaceClaudeCode {
		t.Errorf("request %+v", got)
	}
	// No default argv: none is sent.
	got = core.AddProfileRequest{}
	code, _, errOut = runCmd(Profiles, c, "add", "oc", "--surface", "opencode", "--cred", "chatgpt")
	if code != 0 || got.Argv != nil || got.Env != nil {
		t.Errorf("no argv: exit %d %q, request %+v", code, errOut, got)
	}
}

// TestProfilesAddRefused: bad input is a usage error before any request;
// a credential variable and a malformed --env never echo their value.
func TestProfilesAddRefused(t *testing.T) {
	const value = "sk-PLANTED-cli-env"
	d := newSessionDaemon()
	c := &Client{Dir: fakeDaemon(t, d)}
	for _, args := range [][]string{
		{"add"},
		{"add", "p", "--surface", "claude-code"},
		{"add", "p", "--cred", "a"},
		{"add", "p", "--surface", "codex", "--cred", "a"},
		{"add", "P Q", "--surface", "claude-code", "--cred", "a"},
		{"add", "p", "q", "--surface", "claude-code", "--cred", "a"},
		{"add", "p", "--surface", "claude-code", "--cred", "a", "--cred", "a"},
		{"add", "p", "--surface", "claude-code", "--cred", "a", "--env", "ANTHROPIC_API_KEY=" + value},
		{"add", "p", "--surface", "claude-code", "--cred", "a", "--env", value},
		{"add", "p", "--surface", "claude-code", "--cred", "a", "--env", "A=1", "--env", "A=2"},
		{"remove"},
		{"list", "extra"},
		{"list", "-o", "yaml"},
		{"frob"},
	} {
		code, out, errOut := runCmd(Profiles, c, args...)
		if code != int(core.ExitUsage) || out != "" || !strings.Contains(errOut, "usage: gaia profiles") {
			t.Errorf("%q: exit %d %q %q", args, code, out, errOut)
		}
		if strings.Contains(errOut, value) {
			t.Errorf("%q: the value is echoed: %q", args, errOut)
		}
	}
	if r := d.requests(); len(r) != 0 {
		t.Errorf("refusals sent %q", r)
	}
}

// TestProfilesList: -o json is the fixture byte for byte; text is a table.
func TestProfilesList(t *testing.T) {
	for _, file := range []string{profilesFixture, profilesEmptyFixture} {
		want, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var l core.ListProfilesResponse
		if err := json.Unmarshal(want, &l); err != nil {
			t.Fatal(err)
		}
		d := newSessionDaemon()
		d.mux.HandleFunc("GET "+core.ProfilesPath, func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, l)
		})
		c := &Client{Dir: fakeDaemon(t, d)}
		code, out, errOut := runCmd(Profiles, c, "list", "-o", "json")
		if code != 0 || out != string(want) {
			t.Errorf("%s: exit %d %q\ngot:\n%s\nwant:\n%s", file, code, errOut, out, want)
		}
		code, out, _ = runCmd(Profiles, c, "list")
		if file == profilesEmptyFixture {
			if code != 0 || out != "no profiles\n" {
				t.Errorf("empty text: %d %q", code, out)
			}
			continue
		}
		if code != 0 || !strings.HasPrefix(out, "NAME") ||
			!strings.Contains(out, "claude-a,claude-b") || !strings.Contains(out, "claude --model opus") ||
			!strings.Contains(out, "DISABLE_AUTOUPDATER=1") {
			t.Errorf("text:\n%s", out)
		}
	}
}

// TestProfilesRemove: the host's refusal exits 1 with its message.
func TestProfilesRemove(t *testing.T) {
	d := newSessionDaemon()
	d.mux.HandleFunc("DELETE "+core.ProfilesPath+"/{name}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("name") != "claude-max" {
			writeJSON(w, http.StatusNotFound, core.ErrorResponse{Error: core.NewError(core.CodeNotFound, `no profile with name "x"`)})
			return
		}
		writeJSON(w, http.StatusOK, core.RemoveProfileResponse{Profile: core.Profile{ID: testProfileID, Name: "claude-max"}})
	})
	c := &Client{Dir: fakeDaemon(t, d)}
	if code, out, errOut := runCmd(Profiles, c, "remove", "claude-max"); code != 0 || out != "removed profile claude-max\n" {
		t.Errorf("remove: %d %q %q", code, out, errOut)
	}
	if code, _, errOut := runCmd(Profiles, c, "rm", "x"); code != 1 || !strings.Contains(errOut, "no profile") {
		t.Errorf("remove unknown: %d %q", code, errOut)
	}
}
