package core

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	credentialsFixture      = "../../testdata/contract/gaia/api-v1/credentials.json"
	credentialsEmptyFixture = "../../testdata/contract/gaia/api-v1/credentials-empty.json"
	profilesFixture         = "../../testdata/contract/gaia/api-v1/profiles.json"
	profilesEmptyFixture    = "../../testdata/contract/gaia/api-v1/profiles-empty.json"
)

func TestCredentialKinds(t *testing.T) {
	for _, k := range CredentialKinds {
		if !k.Valid() {
			t.Errorf("%q not valid", k)
		}
	}
	for _, k := range []CredentialKind{"", "Subscription", "oauth", "apikey"} {
		if k.Valid() {
			t.Errorf("%q valid", k)
		}
	}
}

func TestSurfacesTable(t *testing.T) {
	want := map[SurfaceName]Surface{
		SurfaceClaudeCode: {Name: SurfaceClaudeCode, Client: "claude", SubscriptionProviders: []string{"anthropic"}},
		SurfaceOpencode:   {Name: SurfaceOpencode, Client: "opencode", SubscriptionProviders: []string{"openai"}, Refreshes: true},
	}
	if len(Surfaces) != len(want) {
		t.Fatalf("%d surfaces, want %d", len(Surfaces), len(want))
	}
	clients := map[string]bool{}
	for _, s := range Surfaces {
		if !reflect.DeepEqual(s, want[s.Name]) {
			t.Errorf("surface %s = %+v, want %+v", s.Name, s, want[s.Name])
		}
		if clients[s.Client] {
			t.Errorf("client %s on two surfaces", s.Client)
		}
		clients[s.Client] = true
		for _, p := range s.SubscriptionProviders {
			if _, ok := LookupProvider(p); !ok {
				t.Errorf("surface %s: unknown provider %s", s.Name, p)
			}
		}
		if got, ok := LookupSurface(s.Name); !ok || got.Name != s.Name {
			t.Errorf("LookupSurface(%s) = %+v, %v", s.Name, got, ok)
		}
	}
	if _, ok := LookupSurface("codex"); ok {
		t.Error("codex is not a surface in this phase")
	}
	// ADR-0003 rule 1: an Anthropic subscription goes only to claude.
	for p, want := range map[string][]string{"anthropic": {"claude"}, "openai": {"opencode"}, "groq": nil, "nope": nil} {
		if got := SubscriptionClients(p); !slices.Equal(got, want) {
			t.Errorf("SubscriptionClients(%s) = %v, want %v", p, got, want)
		}
	}
}

func TestProvidersTable(t *testing.T) {
	want := map[string][3]string{ // upstream, header, prefix
		"anthropic":  {"https://api.anthropic.com", "x-api-key", ""},
		"openai":     {"https://api.openai.com", "Authorization", "Bearer "},
		"openrouter": {"https://openrouter.ai/api", "Authorization", "Bearer "},
		"groq":       {"https://api.groq.com/openai", "Authorization", "Bearer "},
		"mistral":    {"https://api.mistral.ai", "Authorization", "Bearer "},
	}
	if len(Providers) != len(want) {
		t.Fatalf("%d providers, want %d", len(Providers), len(want))
	}
	routes := map[string]bool{}
	for _, p := range Providers {
		w, ok := want[p.Name]
		if !ok {
			t.Errorf("unexpected provider %s", p.Name)
			continue
		}
		if p.Upstream != w[0] || p.KeyHeader != w[1] || p.KeyPrefix != w[2] {
			t.Errorf("provider %s = %+v", p.Name, p)
		}
		if p.Route != "/"+p.Name || routes[p.Route] {
			t.Errorf("provider %s: route %q", p.Name, p.Route)
		}
		routes[p.Route] = true
		if err := ValidCredentialName(p.Name); err != nil {
			t.Errorf("provider name %s: %v", p.Name, err)
		}
		u, err := url.Parse(p.Upstream)
		if err != nil || u.Scheme != "https" || u.Host == "" || strings.HasSuffix(u.Path, "/") || u.RawQuery != "" {
			t.Errorf("provider %s: upstream %q", p.Name, p.Upstream)
		}
		wantShape := UsageOpenAI
		if p.Name == "anthropic" {
			wantShape = UsageAnthropic
		}
		if p.Usage != wantShape {
			t.Errorf("provider %s: usage %q", p.Name, p.Usage)
		}
		if got, ok := LookupProvider(p.Name); !ok || got != p {
			t.Errorf("LookupProvider(%s) = %+v, %v", p.Name, got, ok)
		}
	}
	if _, ok := LookupProvider("azure"); ok {
		t.Error("azure signs requests: Phase 4")
	}
}

func TestValidCredentialAndProfileName(t *testing.T) {
	for _, ok := range []string{"a", "claude-a", "k1"} {
		if ValidCredentialName(ok) != nil || ValidProfileName(ok) != nil {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "-a", "A", "a/b", "../x", "a b", strings.Repeat("a", 64)} {
		if err := ValidCredentialName(bad); !isInvalid(err) || !strings.Contains(err.Error(), "credential name") {
			t.Errorf("credential %q: %v", bad, err)
		}
		if err := ValidProfileName(bad); !isInvalid(err) || !strings.Contains(err.Error(), "profile name") {
			t.Errorf("profile %q: %v", bad, err)
		}
	}
	if err := ValidNodeName("A"); err == nil || !strings.Contains(err.Error(), "invalid node name") {
		t.Errorf("node message changed: %v", err)
	}
}

func TestValidCredentialMeta(t *testing.T) {
	for _, ok := range [][3]string{
		{"subscription", "anthropic", "claude"},
		{"subscription", "openai", "opencode"},
		{"api_key", "anthropic", ""},
		{"api_key", "groq", ""},
	} {
		if err := ValidCredentialMeta(CredentialKind(ok[0]), ok[1], ok[2]); err != nil {
			t.Errorf("%v: %v", ok, err)
		}
	}
	for _, bad := range [][3]string{
		{"", "anthropic", ""},
		{"oauth", "anthropic", "claude"},
		{"api_key", "", ""},
		{"api_key", "azure", ""},
		{"api_key", "anthropic", "claude"},           // an API key names no client
		{"subscription", "anthropic", ""},            // a subscription needs its client
		{"subscription", "anthropic", "opencode"},    // ADR-0003 rule 1
		{"subscription", "openai", "claude"},         // ADR-0003 rule 1
		{"subscription", "groq", "opencode"},         // no subscription for this provider
		{"subscription", "anthropic", "/bin/claude"}, // the base name, not a path
	} {
		if err := ValidCredentialMeta(CredentialKind(bad[0]), bad[1], bad[2]); !isInvalid(err) {
			t.Errorf("%v: %v, want invalid_argument", bad, err)
		}
	}
}

func pc(name string, kind CredentialKind, provider, client string) PoolCredential {
	return PoolCredential{Name: name, Kind: kind, Provider: provider, Client: client}
}

func TestValidateProfile(t *testing.T) {
	claudeA := pc("claude-a", KindSubscription, "anthropic", "claude")
	claudeB := pc("claude-b", KindSubscription, "anthropic", "claude")
	chatgpt := pc("chatgpt", KindSubscription, "openai", "opencode")
	antKey := pc("anthropic-key", KindAPIKey, "anthropic", "")
	oaiKey := pc("openai-key", KindAPIKey, "openai", "")
	for name, c := range map[string]struct {
		surface SurfaceName
		pool    []PoolCredential
	}{
		"two subscriptions":      {SurfaceClaudeCode, []PoolCredential{claudeA, claudeB}},
		"opencode subscription":  {SurfaceOpencode, []PoolCredential{chatgpt}},
		"api key on claude-code": {SurfaceClaudeCode, []PoolCredential{antKey}},
		"api key on opencode":    {SurfaceOpencode, []PoolCredential{oaiKey}},
	} {
		if err := ValidateProfile(c.surface, c.pool); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, c := range map[string]struct {
		surface SurfaceName
		pool    []PoolCredential
		msg     string
	}{
		"empty pool":            {SurfaceClaudeCode, nil, "at least one"},
		"empty non-nil pool":    {SurfaceClaudeCode, []PoolCredential{}, "at least one"},
		"mixed kinds":           {SurfaceClaudeCode, []PoolCredential{claudeA, antKey}, "one kind"},
		"mixed providers":       {SurfaceOpencode, []PoolCredential{oaiKey, antKey}, "one provider"},
		"subscription mismatch": {SurfaceOpencode, []PoolCredential{claudeA}, "bound to client"},
		"chatgpt on claude":     {SurfaceClaudeCode, []PoolCredential{chatgpt}, "bound to client"},
		"duplicate":             {SurfaceClaudeCode, []PoolCredential{claudeA, claudeA}, "twice"},
		"unknown surface":       {"codex", []PoolCredential{oaiKey}, "unknown surface"},
	} {
		err := ValidateProfile(c.surface, c.pool)
		if !isInvalid(err) || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s: %v, want invalid_argument with %q", name, err, c.msg)
		}
	}
}

func TestAddProfileRequestValidate(t *testing.T) {
	ok := AddProfileRequest{Name: "p", Surface: SurfaceClaudeCode, Pool: []string{"a", "b"}, Argv: []string{"claude"}, Env: map[string]string{"X": "1"}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	noArgv := ok
	noArgv.Argv = nil
	if err := noArgv.Validate(); err != nil {
		t.Errorf("no argv: %v", err)
	}
	for name, mut := range map[string]func(*AddProfileRequest){
		"bad name":      func(r *AddProfileRequest) { r.Name = "P" },
		"bad surface":   func(r *AddProfileRequest) { r.Surface = "codex" },
		"empty pool":    func(r *AddProfileRequest) { r.Pool = nil },
		"bad cred name": func(r *AddProfileRequest) { r.Pool = []string{"a/b"} },
		"dup cred":      func(r *AddProfileRequest) { r.Pool = []string{"a", "a"} },
		"bad argv":      func(r *AddProfileRequest) { r.Argv = []string{""} },
		"env name =":    func(r *AddProfileRequest) { r.Env = map[string]string{"A=B": "1"} },
		"env name ''":   func(r *AddProfileRequest) { r.Env = map[string]string{"": "1"} },
		"env NUL":       func(r *AddProfileRequest) { r.Env = map[string]string{"A": "x\x00"} },
	} {
		r := ok
		r.Pool = slices.Clone(ok.Pool)
		mut(&r)
		if err := r.Validate(); !isInvalid(err) {
			t.Errorf("%s: %v, want invalid_argument", name, err)
		}
	}
}

// TestEnvTemplateRefusesCredentialVariables: every credential variable is
// refused, in any case, naming only the variable; settings pass.
func TestEnvTemplateRefusesCredentialVariables(t *testing.T) {
	const value = "sk-PLANTED-env-value"
	for _, v := range CredentialEnvVars {
		for _, name := range []string{v, strings.ToLower(v)} {
			err := ValidEnvTemplate(map[string]string{name: value})
			if !isInvalid(err) {
				t.Errorf("%s: %v, want invalid_argument", name, err)
				continue
			}
			if strings.Contains(err.Error(), value) || !strings.Contains(err.Error(), name) {
				t.Errorf("%s: message %q", name, err.Error())
			}
		}
		if !IsCredentialEnvVar(v) {
			t.Errorf("IsCredentialEnvVar(%s) false", v)
		}
	}
	ok := map[string]string{"DISABLE_AUTOUPDATER": "1", "ANTHROPIC_BASE_URL_NOTE": "x", "ANTHROPIC_MODEL": "opus"}
	if err := ValidEnvTemplate(ok); err != nil {
		t.Errorf("settings refused: %v", err)
	}
	r := AddProfileRequest{Name: "p", Surface: SurfaceClaudeCode, Pool: []string{"a"},
		Env: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": value}}
	if err := r.Validate(); !isInvalid(err) {
		t.Errorf("AddProfileRequest with a token variable: %v", err)
	}
}

func TestAddCredentialRequestValidate(t *testing.T) {
	s := NewSecretPayload(NewSecret("v"))
	if err := (AddCredentialRequest{Name: "claude-a", Kind: KindSubscription, Provider: "anthropic", Client: "claude", Secret: s}).Validate(); err != nil {
		t.Fatal(err)
	}
	for name, r := range map[string]AddCredentialRequest{
		"bad name":      {Name: "", Kind: KindAPIKey, Provider: "openai", Secret: s},
		"bad kind":      {Name: "k", Kind: "x", Provider: "openai", Secret: s},
		"wrong client":  {Name: "k", Kind: KindSubscription, Provider: "anthropic", Client: "opencode", Secret: s},
		"key w/ client": {Name: "k", Kind: KindAPIKey, Provider: "openai", Client: "opencode", Secret: s},
	} {
		if err := r.Validate(); !isInvalid(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCredentialPaths(t *testing.T) {
	for got, want := range map[string]string{
		CredentialsPath:                  "/api/v1/credentials",
		CredentialPath("claude-a"):       "/api/v1/credentials/claude-a",
		CredentialRotatePath("claude-a"): "/api/v1/credentials/claude-a/rotate",
		ProfilesPath:                     "/api/v1/profiles",
		ProfilePath("p"):                 "/api/v1/profiles/p",
	} {
		if got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

// metadataFields fixes every field of the credential and profile API types
// that are not requests carrying a secret. A new field fails here until it
// is reviewed as unable to carry a secret.
var metadataFields = map[reflect.Type][]string{
	reflect.TypeFor[Credential]():               {"ID", "Name", "Kind", "Provider", "Client", "ExpiresAt", "CreatedAt", "RotatedAt"},
	reflect.TypeFor[ListCredentialsResponse]():  {"Credentials"},
	reflect.TypeFor[AddCredentialResponse]():    {"Credential"},
	reflect.TypeFor[RotateCredentialResponse](): {"Credential"},
	reflect.TypeFor[RemoveCredentialResponse](): {"Credential"},
	reflect.TypeFor[Profile]():                  {"ID", "Name", "Surface", "Pool", "Argv", "Env"},
	reflect.TypeFor[ListProfilesResponse]():     {"Profiles"},
	reflect.TypeFor[AddProfileRequest]():        {"Name", "Surface", "Pool", "Argv", "Env"},
	reflect.TypeFor[AddProfileResponse]():       {"Profile"},
	reflect.TypeFor[RemoveProfileResponse]():    {"Profile"},
}

// TestMetadataTypesCarryNoSecret checks the metadata types have exactly the
// reviewed fields, none named like a secret or a backend reference, and
// reach no Secret or SecretPayload through any field.
func TestMetadataTypesCarryNoSecret(t *testing.T) {
	secretName := strings.NewReplacer("_", "", "-", "")
	for typ, want := range metadataFields {
		var got []string
		for i := range typ.NumField() {
			f := typ.Field(i)
			got = append(got, f.Name)
			n := strings.ToLower(secretName.Replace(f.Name + " " + f.Tag.Get("json")))
			for _, bad := range []string{"secret", "token", "key", "pass", "backend", "ref", "value", "auth"} {
				if strings.Contains(n, bad) {
					t.Errorf("%s.%s looks like it could carry a secret", typ.Name(), f.Name)
				}
			}
			if reaches(f.Type, map[reflect.Type]bool{}) {
				t.Errorf("%s.%s reaches a secret type", typ.Name(), f.Name)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s fields = %v, want %v", typ.Name(), got, want)
		}
	}
}

var secretTypes = []reflect.Type{reflect.TypeFor[Secret](), reflect.TypeFor[SecretPayload]()}

// reaches reports whether t is or contains a secret type.
func reaches(t reflect.Type, seen map[reflect.Type]bool) bool {
	if slices.Contains(secretTypes, t) {
		return true
	}
	if seen[t] {
		return false
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return reaches(t.Elem(), seen)
	case reflect.Map:
		return reaches(t.Key(), seen) || reaches(t.Elem(), seen)
	case reflect.Struct:
		for i := range t.NumField() {
			if reaches(t.Field(i).Type, seen) {
				return true
			}
		}
	case reflect.Interface:
		return true // could hold anything
	}
	return false
}

func TestReachesFindsSecrets(t *testing.T) {
	type nested struct{ X []map[string]*SecretPayload }
	for _, typ := range []reflect.Type{reflect.TypeFor[Secret](), reflect.TypeFor[nested](), reflect.TypeFor[AddCredentialRequest](), reflect.TypeFor[any]()} {
		if !reaches(typ, map[reflect.Type]bool{}) {
			t.Errorf("%v not found to reach a secret", typ)
		}
	}
}

// decodeFixture decodes file into v with unknown fields refused.
func decodeFixture(t *testing.T, file string, v any) []byte {
	t.Helper()
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(want))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("%s does not decode: %v", file, err)
	}
	return want
}

// TestCredentialProfileFixturesRoundTrip proves the recorded
// `gaia creds list -o json` and `gaia profiles list -o json` match the
// types byte for byte, so a shape change fails here.
func TestCredentialProfileFixturesRoundTrip(t *testing.T) {
	for _, file := range []string{credentialsFixture, credentialsEmptyFixture} {
		var l ListCredentialsResponse
		want := decodeFixture(t, file, &l)
		if got := encodeLikeCLI(t, l); got != string(want) {
			t.Errorf("%s: re-encoded differs\ngot:\n%s\nwant:\n%s", file, got, want)
		}
		if l.Credentials == nil {
			t.Errorf("%s: credentials is null", file)
		}
	}
	for _, file := range []string{profilesFixture, profilesEmptyFixture} {
		var l ListProfilesResponse
		want := decodeFixture(t, file, &l)
		if got := encodeLikeCLI(t, l); got != string(want) {
			t.Errorf("%s: re-encoded differs\ngot:\n%s\nwant:\n%s", file, got, want)
		}
		if l.Profiles == nil {
			t.Errorf("%s: profiles is null", file)
		}
	}
	var ec ListCredentialsResponse
	decodeFixture(t, credentialsEmptyFixture, &ec)
	var ep ListProfilesResponse
	decodeFixture(t, profilesEmptyFixture, &ep)
	if len(ec.Credentials) != 0 || len(ep.Profiles) != 0 {
		t.Error("empty fixtures are not empty")
	}
}

// TestCredentialProfileFixturesValid checks the populated fixtures hold
// valid metadata, by name, and that every profile's pool is valid against
// the credentials fixture.
func TestCredentialProfileFixturesValid(t *testing.T) {
	var cl ListCredentialsResponse
	decodeFixture(t, credentialsFixture, &cl)
	byName := map[string]Credential{}
	var names []string
	kinds := map[CredentialKind]bool{}
	for _, c := range cl.Credentials {
		if err := ValidCredentialName(c.Name); err != nil {
			t.Error(err)
		}
		if err := ValidCredentialMeta(c.Kind, c.Provider, c.Client); err != nil {
			t.Errorf("%s: %v", c.Name, err)
		}
		if c.RotatedAt != nil && c.RotatedAt.Before(c.CreatedAt) {
			t.Errorf("%s: rotated before created", c.Name)
		}
		kinds[c.Kind] = true
		byName[c.Name] = c
		names = append(names, c.Name)
	}
	if !slices.IsSorted(names) {
		t.Errorf("credentials not by name: %v", names)
	}
	if len(kinds) != len(CredentialKinds) {
		t.Errorf("fixture kinds = %v, want every kind", kinds)
	}

	var pl ListProfilesResponse
	decodeFixture(t, profilesFixture, &pl)
	names = nil
	sawPoolOfTwo, sawNoArgv := false, false
	for _, p := range pl.Profiles {
		names = append(names, p.Name)
		var pool []PoolCredential
		for _, n := range p.Pool {
			c, ok := byName[n]
			if !ok {
				t.Fatalf("profile %s names unknown credential %s", p.Name, n)
			}
			pool = append(pool, pc(c.Name, c.Kind, c.Provider, c.Client))
		}
		if err := ValidateProfile(p.Surface, pool); err != nil {
			t.Errorf("profile %s: %v", p.Name, err)
		}
		if len(p.Argv) > 0 {
			if err := ValidArgv(p.Argv); err != nil {
				t.Errorf("profile %s: %v", p.Name, err)
			}
		} else {
			sawNoArgv = true
		}
		if err := ValidEnvTemplate(p.Env); err != nil {
			t.Errorf("profile %s: %v", p.Name, err)
		}
		sawPoolOfTwo = sawPoolOfTwo || len(p.Pool) > 1
	}
	if !slices.IsSorted(names) {
		t.Errorf("profiles not by name: %v", names)
	}
	if !sawPoolOfTwo || !sawNoArgv {
		t.Errorf("fixture lacks a pool of two (%v) or a profile with no argv (%v)", sawPoolOfTwo, sawNoArgv)
	}
}

func TestCredentialJSONNulls(t *testing.T) {
	c := Credential{ID: NewCredentialID([16]byte{1}), Name: "k", Kind: KindAPIKey, Provider: "openai", CreatedAt: time.Unix(0, 0).UTC()}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"expires_at":null`, `"rotated_at":null`, `"client":""`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("%s lacks %s", b, want)
		}
	}
}
