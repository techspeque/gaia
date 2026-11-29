package core

import (
	"reflect"
	"slices"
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
	if !reflect.DeepEqual(in, want) {
		t.Errorf("%+v, want %+v", in, want)
	}
	if in.DirectoryForm() {
		t.Error("claude-code's injection is in the directory form")
	}
	for _, c := range []struct {
		s SurfaceName
		k CredentialKind
	}{{SurfaceClaudeCode, KindAPIKey}, {SurfaceOpencode, KindAPIKey}, {"nope", KindSubscription}} {
		if _, ok := LookupInjection(c.s, c.k); ok {
			t.Errorf("%s/%s has an injection", c.s, c.k)
		}
	}
}

// The opencode row is the directory form confirmed in docs/agents.md: no
// variable carries the login; the four XDG base directories are private;
// import and export with --standalone, and --standalone after run.
func TestLookupInjectionOpencode(t *testing.T) {
	in, ok := LookupInjection(SurfaceOpencode, KindSubscription)
	if !ok {
		t.Fatal("no opencode subscription injection")
	}
	want := Injection{
		Surface: SurfaceOpencode, Kind: KindSubscription,
		StoreDirVars: []string{"XDG_DATA_HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"},
		ImportArgv:   []string{"auth", "import", "--standalone"},
		ExportArgv:   []string{"auth", "export", "--standalone"},
		RunArgs:      []string{"--standalone"},
	}
	if !reflect.DeepEqual(in, want) {
		t.Errorf("%+v, want %+v", in, want)
	}
	if !in.DirectoryForm() || in.SecretVar != "" || in.ConfigDirVar != "" {
		t.Errorf("opencode's injection is not the directory form alone: %+v", in)
	}
	names := map[string]bool{}
	for _, v := range in.StoreDirVars {
		names[StoreDirName(v)] = true
	}
	if !reflect.DeepEqual(names, map[string]bool{"data": true, "config": true, "state": true, "cache": true}) {
		t.Errorf("store directory names %v", names)
	}
}

func TestInjectionRows(t *testing.T) {
	for _, in := range Injections {
		if _, ok := LookupSurface(in.Surface); !ok {
			t.Errorf("injection of unknown surface %s", in.Surface)
		}
		if in.DirectoryForm() == (in.SecretVar != "") {
			t.Errorf("%s/%s: want a secret variable or store directories, exactly one", in.Surface, in.Kind)
		}
		if in.SecretVar != "" && !IsCredentialEnvVar(in.SecretVar) {
			t.Errorf("%s/%s: secret variable %s is not a credential variable", in.Surface, in.Kind, in.SecretVar)
		}
		if in.DirectoryForm() && (len(in.ImportArgv) == 0 || len(in.ExportArgv) == 0) {
			t.Errorf("%s/%s: a directory form without its import or export", in.Surface, in.Kind)
		}
		switch in.Kind {
		case KindAPIKey:
			if _, ok := LookupProvider(in.Provider); !ok {
				t.Errorf("%s/%s: unknown provider %q", in.Surface, in.Kind, in.Provider)
			}
			if in.BaseURLVar == "" || strings.Count(in.BaseURLFormat, "%s") != 1 || len(in.ImportArgv)+len(in.ExportArgv) > 0 {
				t.Errorf("%s/%s/%s: want a base-URL variable, a format with one %%s and no import or export: %+v",
					in.Surface, in.Kind, in.Provider, in)
			}
		default:
			if in.Provider != "" || in.BaseURLVar != "" || in.BaseURLFormat != "" {
				t.Errorf("%s/%s: a subscription row with a provider or base URL: %+v", in.Surface, in.Kind, in)
			}
		}
	}
}

// The API-key rows are those confirmed in docs/agents.md ("API keys
// through the forwarder").
func TestLookupAPIKeyInjection(t *testing.T) {
	xdg := []string{"XDG_DATA_HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"}
	for _, c := range []struct {
		s    SurfaceName
		p    string
		want Injection
		url  string
	}{
		{SurfaceClaudeCode, "anthropic", Injection{
			Surface: SurfaceClaudeCode, Kind: KindAPIKey, Provider: "anthropic",
			SecretVar: "ANTHROPIC_AUTH_TOKEN", ConfigDirVar: "CLAUDE_CONFIG_DIR",
			BaseURLVar: "ANTHROPIC_BASE_URL", BaseURLFormat: "%s",
		}, "http://127.0.0.1:7/anthropic"},
		{SurfaceOpencode, "openai", Injection{
			Surface: SurfaceOpencode, Kind: KindAPIKey, Provider: "openai",
			SecretVar: "OPENAI_API_KEY", BaseURLVar: "OPENCODE_CONFIG_CONTENT",
			BaseURLFormat: `{"provider":{"openai":{"options":{"baseURL":"%s/v1"}}}}`,
			StoreDirVars:  xdg, RunArgs: []string{"--standalone"},
		}, `{"provider":{"openai":{"options":{"baseURL":"http://127.0.0.1:7/openai/v1"}}}}`},
	} {
		in, ok := LookupAPIKeyInjection(c.s, c.p)
		if !ok || !reflect.DeepEqual(in, c.want) {
			t.Errorf("%s/%s: %+v %v, want %+v", c.s, c.p, in, ok, c.want)
			continue
		}
		if in.DirectoryForm() {
			t.Errorf("%s/%s is in the directory form", c.s, c.p)
		}
		route, _ := LookupProvider(c.p)
		if got := in.BaseURL("http://127.0.0.1:7" + route.Route); got != c.url {
			t.Errorf("%s/%s: base URL %s, want %s", c.s, c.p, got, c.url)
		}
	}
	for _, c := range []struct {
		s SurfaceName
		p string
	}{
		{SurfaceClaudeCode, "openai"}, {SurfaceOpencode, "anthropic"}, {SurfaceClaudeCode, "openrouter"},
		{SurfaceOpencode, "groq"}, {SurfaceOpencode, "mistral"}, {"nope", "anthropic"}, {SurfaceClaudeCode, ""},
	} {
		if in, ok := LookupAPIKeyInjection(c.s, c.p); ok {
			t.Errorf("%s/%s has a row: %+v", c.s, c.p, in)
		}
	}
}

func TestSessionRemovedEnvVars(t *testing.T) {
	removed := SessionRemovedEnvVars()
	want := append(append([]string{}, CredentialEnvVars...), "ANTHROPIC_BASE_URL", "OPENAI_BASE_URL", "OPENCODE_CONFIG_CONTENT",
		"CLAUDE_CONFIG_DIR", "XDG_DATA_HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME")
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
	for _, v := range []string{"PATH", "HOME", "TERM", "ANTHROPIC_MODEL", "CLAUDE_CODE_USE_BEDROCK_X", "XDG_RUNTIME_DIR", ""} {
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

func TestWithRunArgs(t *testing.T) {
	sa := []string{"--standalone"}
	for _, c := range []struct{ in, want []string }{
		{[]string{"opencode", "run", "say ok"}, []string{"opencode", "run", "--standalone", "say ok"}},
		{[]string{"/bin/opencode", "run"}, []string{"/bin/opencode", "run", "--standalone"}},
		{[]string{"opencode", "run", "--standalone", "x"}, []string{"opencode", "run", "--standalone", "x"}},
		// Interactive (no subcommand) and every other start get it too.
		{[]string{"opencode"}, []string{"opencode", "--standalone"}},
		{[]string{"opencode", "--model", "m"}, []string{"opencode", "--standalone", "--model", "m"}},
		{[]string{"opencode", "--standalone"}, []string{"opencode", "--standalone"}},
		{[]string{"opencode", "serve"}, []string{"opencode", "--standalone", "serve"}},
		{[]string{"opencode", "x", "run"}, []string{"opencode", "--standalone", "x", "run"}},
	} {
		in := slices.Clone(c.in)
		if got := WithRunArgs(in, sa); !slices.Equal(got, c.want) {
			t.Errorf("WithRunArgs(%q) = %q, want %q", c.in, got, c.want)
		}
		if !slices.Equal(in, c.in) {
			t.Errorf("WithRunArgs changed its argument %q", c.in)
		}
	}
	if got := WithRunArgs([]string{"a", "run"}, nil); !slices.Equal(got, []string{"a", "run"}) {
		t.Errorf("no args: %q", got)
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
