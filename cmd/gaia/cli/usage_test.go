//go:build linux || darwin

package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

const usageFixture = "../../../testdata/contract/gaia/api-v1/usage.json"

// usageDaemon answers GET /api/v1/usage with u.
func usageDaemon(t *testing.T, u core.UsageResponse) (*sessionDaemon, *Client) {
	t.Helper()
	d := newSessionDaemon()
	d.mux.HandleFunc("GET "+core.UsagePath, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, u)
	})
	return d, &Client{Dir: fakeDaemon(t, d)}
}

// TestUsageJSONFixture: -o json is the fixture byte for byte.
func TestUsageJSONFixture(t *testing.T) {
	want, err := os.ReadFile(usageFixture)
	if err != nil {
		t.Fatal(err)
	}
	var u core.UsageResponse
	if err := json.Unmarshal(want, &u); err != nil {
		t.Fatal(err)
	}
	d, c := usageDaemon(t, u)
	code, out, errOut := runCmd(Usage, c, "-o", "json", "--since", "24h")
	if code != 0 || out != string(want) {
		t.Errorf("exit %d %q\ngot:\n%s\nwant:\n%s", code, errOut, out, want)
	}
	if r := d.requests(); len(r) != 1 || r[0] != "GET "+core.UsagePath+"?since=24h" {
		t.Errorf("requests %q", r)
	}
}

// TestUsageText: a row per credential and model; a credential with no
// requests has one row; a removed one is marked; empty says so.
func TestUsageText(t *testing.T) {
	want, _ := os.ReadFile(usageFixture)
	var u core.UsageResponse
	if err := json.Unmarshal(want, &u); err != nil {
		t.Fatal(err)
	}
	d, c := usageDaemon(t, u)
	code, out, errOut := runCmd(Usage, c)
	if code != 0 {
		t.Fatalf("exit %d %q", code, errOut)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 1+2+1+1+1+1 || !strings.HasPrefix(lines[0], "CREDENTIAL") {
		t.Fatalf("table:\n%s", out)
	}
	for _, want := range []string{
		"claude-test-model-1", "182344", "1h30m", "old-openai-key (removed)", "claude-a", "2h00m",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}
	if r := d.requests(); len(r) != 1 || r[0] != "GET "+core.UsagePath {
		t.Errorf("without --since: requests %q", r)
	}

	_, c = usageDaemon(t, core.UsageResponse{Until: time.Now()})
	if code, out, _ := runCmd(Usage, c); code != 0 || out != "no usage recorded\n" {
		t.Errorf("empty: %d %q", code, out)
	}
	_, c = usageDaemon(t, core.UsageResponse{Until: time.Now()})
	if code, out, _ := runCmd(Usage, c, "-o", "json"); code != 0 || !strings.Contains(out, `"credentials": []`) {
		t.Errorf("empty json: %d %q", code, out)
	}
}

// TestUsageRefused: bad flags are usage errors before any request; the
// host's refusal is reported.
func TestUsageRefused(t *testing.T) {
	d, c := usageDaemon(t, core.UsageResponse{})
	for _, args := range [][]string{
		{"--since", "soon"}, {"--since", ""}, {"--since", "-1h"}, {"--since", "0d"},
		{"-o", "yaml"}, {"extra"}, {"--nope"},
	} {
		code, out, errOut := runCmd(Usage, c, args...)
		if code != int(core.ExitUsage) || out != "" || !strings.Contains(errOut, "usage: gaia usage") {
			t.Errorf("%q: exit %d %q %q", args, code, out, errOut)
		}
	}
	if r := d.requests(); len(r) != 0 {
		t.Errorf("refusals sent %q", r)
	}
	if code, _, errOut := runCmd(Usage, c, "--help"); code != 0 || !strings.Contains(errOut, "usage: gaia usage") {
		t.Errorf("help: %d %q", code, errOut)
	}

	h := newSessionDaemon()
	h.mux.HandleFunc("GET "+core.UsagePath, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusForbidden, core.ErrorResponse{Error: core.NewError(core.CodeForbidden, "not an enrolled node")})
	})
	c = &Client{Dir: fakeDaemon(t, h)}
	if code, _, errOut := runCmd(Usage, c); code == 0 || !strings.Contains(errOut, "not an enrolled node") {
		t.Errorf("refusal: %d %q", code, errOut)
	}
}

func TestRunningTime(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0: "0s", 45 * time.Second: "45s", 12 * time.Minute: "12m", 3*time.Hour + 5*time.Minute: "3h05m",
		52 * time.Hour: "2d04h",
	} {
		if got := runningTime(d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}
