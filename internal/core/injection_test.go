package core

import (
	"strings"
	"testing"
)

func TestLookupInjectionClaudeCode(t *testing.T) {
	in, ok := LookupInjection(SurfaceClaudeCode, KindSubscription)
	if !ok {
		t.Fatal("no claude-code subscription injection")
	}
	want := Injection{Surface: SurfaceClaudeCode, Kind: KindSubscription,
		SecretVar: "CLAUDE_CODE_OAUTH_TOKEN", ConfigDirVar: "CLAUDE_CONFIG_DIR"}
	if in != want {
		t.Errorf("%+v, want %+v", in, want)
	}
	for _, c := range []struct {
		s SurfaceName
		k CredentialKind
	}{{SurfaceClaudeCode, KindAPIKey}, {SurfaceOpencode, KindSubscription}, {"nope", KindSubscription}} {
		if _, ok := LookupInjection(c.s, c.k); ok {
			t.Errorf("%s/%s has an injection", c.s, c.k)
		}
	}
}

func TestInjectionSecretVarIsACredentialVar(t *testing.T) {
	for _, in := range Injections {
		if !IsCredentialEnvVar(in.SecretVar) {
			t.Errorf("%s/%s: secret variable %s is not a credential variable", in.Surface, in.Kind, in.SecretVar)
		}
		if _, ok := LookupSurface(in.Surface); !ok {
			t.Errorf("injection of unknown surface %s", in.Surface)
		}
	}
}

func TestSessionRemovedEnvVars(t *testing.T) {
	removed := SessionRemovedEnvVars()
	want := append(append([]string{}, CredentialEnvVars...), "ANTHROPIC_BASE_URL", "OPENAI_BASE_URL", "CLAUDE_CONFIG_DIR")
	for _, v := range want {
		for _, name := range []string{v, strings.ToLower(v), strings.ToUpper(v[:1]) + strings.ToLower(v[1:])} {
			if !IsSessionRemovedEnvVar(name) {
				t.Errorf("%s is not removed", name)
			}
		}
	}
	if len(removed) != len(want) {
		t.Errorf("removed %v, want %v", removed, want)
	}
	for _, v := range []string{"PATH", "HOME", "TERM", "ANTHROPIC_MODEL", "CLAUDE_CODE_USE_BEDROCK_X", ""} {
		if IsSessionRemovedEnvVar(v) {
			t.Errorf("%q is removed", v)
		}
	}
	// The list is a copy: changing it changes nothing.
	removed[0] = "PATH"
	if IsSessionRemovedEnvVar("PATH") {
		t.Error("SessionRemovedEnvVars returned shared storage")
	}
}

func TestClientName(t *testing.T) {
	for in, want := range map[string]string{
		"claude": "claude", "/usr/local/bin/claude": "claude", `C:\bin\claude.EXE`: "claude",
		"./claude.exe": "claude", ".exe": ".exe", "claude-x": "claude-x", "dir/": "",
	} {
		if got := ClientName(in); got != want {
			t.Errorf("ClientName(%q) = %q, want %q", in, got, want)
		}
	}
}
