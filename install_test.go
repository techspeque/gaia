package gaia

// scripts/install.sh is the installer Ship and Gaia share, and
// scripts/install-selftest.sh is its test: a fake release for this platform
// and a stub cosign, with a good release that must install and tampered,
// unsigned and incomplete ones that must be refused. This test runs it, so
// the installer is checked by `make verify`.

import (
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"testing"
)

func TestInstallScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh covers darwin and linux")
	}
	out, err := exec.Command("sh", "scripts/install-selftest.sh").CombinedOutput()
	if err != nil {
		t.Fatalf("scripts/install-selftest.sh: %v\n%s", err, out)
	}
	t.Logf("%s", out)
}

// The shared installer is Gaia's only through its APP line.
func TestInstallScriptIsGaias(t *testing.T) {
	script, err := os.ReadFile("scripts/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^APP="gaia"$`).Match(script) {
		t.Fatal(`scripts/install.sh has no APP="gaia" line`)
	}
}
