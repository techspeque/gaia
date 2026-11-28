package core

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// CredentialKind is how a credential is used (ADR-0003): a subscription is
// handed to the client it was issued to; an API key stays on the host and
// is used by the proxy.
type CredentialKind string

// Credential kinds.
const (
	KindSubscription CredentialKind = "subscription"
	KindAPIKey       CredentialKind = "api_key"
)

// CredentialKinds lists every credential kind.
var CredentialKinds = []CredentialKind{KindSubscription, KindAPIKey}

// Valid reports whether k is a known credential kind.
func (k CredentialKind) Valid() bool { return k == KindSubscription || k == KindAPIKey }

// SurfaceName names an agent surface: the agent CLI a profile runs.
type SurfaceName string

// Surface names.
const (
	SurfaceClaudeCode SurfaceName = "claude-code"
	SurfaceOpencode   SurfaceName = "opencode"
)

// Surface is an agent CLI Gaia starts sessions of.
type Surface struct {
	Name SurfaceName
	// Client is the base name of the surface's argv[0].
	Client string
	// SubscriptionProviders are the providers whose subscription logins
	// this client may hold (ADR-0003 rule 1).
	SubscriptionProviders []string
	// Refreshes reports whether the client refreshes a subscription login
	// it holds, so the login is lent to one session at a time (ADR-0003
	// rule 8).
	Refreshes bool
}

// Surfaces lists every surface. A token from `claude setup-token` is not
// refreshed; opencode refreshes a ChatGPT login it holds.
var Surfaces = []Surface{
	{Name: SurfaceClaudeCode, Client: "claude", SubscriptionProviders: []string{"anthropic"}, Refreshes: false},
	{Name: SurfaceOpencode, Client: "opencode", SubscriptionProviders: []string{"openai"}, Refreshes: true},
}

// LookupSurface returns the surface named name.
func LookupSurface(name SurfaceName) (Surface, bool) {
	for _, s := range Surfaces {
		if s.Name == name {
			return s, true
		}
	}
	return Surface{}, false
}

// SubscriptionClients returns the clients a subscription of provider may be
// bound to, in Surfaces order; none for a provider with no subscription.
func SubscriptionClients(provider string) []string {
	var out []string
	for _, s := range Surfaces {
		if slices.Contains(s.SubscriptionProviders, provider) {
			out = append(out, s.Client)
		}
	}
	return out
}

// UsageShape is the response format usage is read from.
type UsageShape string

// Usage shapes.
const (
	UsageAnthropic UsageShape = "anthropic"
	UsageOpenAI    UsageShape = "openai"
)

// Provider is one model provider as data (ADR-0005 rule 1). Its API-key
// traffic goes through the proxy route Route to Upstream, the base URL
// under which the provider's own /v1/… paths live, with the key in
// KeyHeader, prefixed by KeyPrefix. Its subscriptions, if any, are bound to
// a client (Surfaces) and never proxied.
type Provider struct {
	Name      string
	Route     string
	Upstream  string
	KeyHeader string
	KeyPrefix string
	Usage     UsageShape
}

// Providers lists every provider.
var Providers = []Provider{
	{Name: "anthropic", Route: "/anthropic", Upstream: "https://api.anthropic.com", KeyHeader: "x-api-key", Usage: UsageAnthropic},
	{Name: "openai", Route: "/openai", Upstream: "https://api.openai.com", KeyHeader: "Authorization", KeyPrefix: "Bearer ", Usage: UsageOpenAI},
	{Name: "openrouter", Route: "/openrouter", Upstream: "https://openrouter.ai/api", KeyHeader: "Authorization", KeyPrefix: "Bearer ", Usage: UsageOpenAI},
	{Name: "groq", Route: "/groq", Upstream: "https://api.groq.com/openai", KeyHeader: "Authorization", KeyPrefix: "Bearer ", Usage: UsageOpenAI},
	{Name: "mistral", Route: "/mistral", Upstream: "https://api.mistral.ai", KeyHeader: "Authorization", KeyPrefix: "Bearer ", Usage: UsageOpenAI},
}

// LookupProvider returns the provider named name.
func LookupProvider(name string) (Provider, bool) {
	for _, p := range Providers {
		if p.Name == name {
			return p, true
		}
	}
	return Provider{}, false
}

// ValidCredentialName returns a CodeInvalidArgument error unless name has
// the form of a node name (ValidNodeName).
func ValidCredentialName(name string) error { return validLabel("credential", name) }

// ValidProfileName returns a CodeInvalidArgument error unless name has the
// form of a node name (ValidNodeName).
func ValidProfileName(name string) error { return validLabel("profile", name) }

// ValidCredentialMeta returns a CodeInvalidArgument error unless kind is
// known, provider is known, and client fits the kind: a subscription is
// bound to one of SubscriptionClients(provider); an API key names no
// client, since any client may use it through the proxy.
func ValidCredentialMeta(kind CredentialKind, provider, client string) error {
	if !kind.Valid() {
		return &Error{
			Code:    CodeInvalidArgument,
			Message: "invalid credential kind " + quote(string(kind)) + ": want subscription or api_key",
			Details: map[string]string{"kind": string(kind)},
		}
	}
	if _, ok := LookupProvider(provider); !ok {
		return &Error{
			Code:    CodeInvalidArgument,
			Message: "unknown provider " + quote(provider) + ": want one of " + strings.Join(providerNames(), ", "),
			Details: map[string]string{"provider": provider},
		}
	}
	switch kind {
	case KindAPIKey:
		if client != "" {
			return &Error{
				Code:    CodeInvalidArgument,
				Message: "an api_key credential is not bound to a client; drop the client " + quote(client),
				Details: map[string]string{"client": client},
			}
		}
	case KindSubscription:
		clients := SubscriptionClients(provider)
		if len(clients) == 0 {
			return &Error{
				Code:    CodeInvalidArgument,
				Message: "provider " + quote(provider) + " has no subscription Gaia can hand to a client",
				Details: map[string]string{"provider": provider},
			}
		}
		if !slices.Contains(clients, client) {
			return &Error{
				Code: CodeInvalidArgument,
				Message: fmt.Sprintf("a %s subscription is bound to the client it was issued to: want one of %s, got %s",
					provider, strings.Join(clients, ", "), quote(client)),
				Details: map[string]string{"provider": provider, "client": client},
			}
		}
	}
	return nil
}

func providerNames() []string {
	out := make([]string, len(Providers))
	for i, p := range Providers {
		out[i] = p.Name
	}
	return out
}

// PoolCredential is what profile validation needs of one pool credential.
type PoolCredential struct {
	Name     string
	Kind     CredentialKind
	Provider string
	Client   string
}

// ValidateProfile returns a CodeInvalidArgument error unless surface is
// known and pool, the profile's credentials in pool order, holds at least
// one credential, names none twice, is all of one kind and one provider,
// and binds every subscription to the surface's client (ADR-0003 rule 1).
func ValidateProfile(surface SurfaceName, pool []PoolCredential) error {
	s, ok := LookupSurface(surface)
	if !ok {
		return &Error{
			Code:    CodeInvalidArgument,
			Message: "unknown surface " + quote(string(surface)) + ": want claude-code or opencode",
			Details: map[string]string{"surface": string(surface)},
		}
	}
	if len(pool) == 0 {
		return NewError(CodeInvalidArgument, "a profile's pool needs at least one credential")
	}
	first := pool[0]
	seen := map[string]bool{}
	for _, c := range pool {
		if seen[c.Name] {
			return &Error{
				Code:    CodeInvalidArgument,
				Message: "credential " + quote(c.Name) + " is in the pool twice",
				Details: map[string]string{"credential": c.Name},
			}
		}
		seen[c.Name] = true
		if c.Kind != first.Kind {
			return &Error{
				Code: CodeInvalidArgument,
				Message: fmt.Sprintf("a pool holds one kind of credential: %s is %s, %s is %s",
					quote(first.Name), first.Kind, quote(c.Name), c.Kind),
				Details: map[string]string{"credential": c.Name, "kind": string(c.Kind)},
			}
		}
		if c.Provider != first.Provider {
			return &Error{
				Code: CodeInvalidArgument,
				Message: fmt.Sprintf("a pool holds one provider's credentials: %s is %s, %s is %s",
					quote(first.Name), first.Provider, quote(c.Name), c.Provider),
				Details: map[string]string{"credential": c.Name, "provider": c.Provider},
			}
		}
		if c.Kind == KindSubscription && c.Client != s.Client {
			return &Error{
				Code: CodeInvalidArgument,
				Message: fmt.Sprintf("subscription %s is bound to client %s, not %s's client %s",
					quote(c.Name), quote(c.Client), s.Name, s.Client),
				Details: map[string]string{"credential": c.Name, "client": c.Client, "surface": string(s.Name)},
			}
		}
	}
	return nil
}

// CredentialEnvVars are the environment variables through which the agent
// CLIs and provider SDKs take a credential. A profile's env template may
// not set one (it is for settings, never secrets), and a profile session
// does not inherit one from the node.
var CredentialEnvVars = []string{
	"ANTHROPIC_API_KEY",
	"ANTHROPIC_AUTH_TOKEN",
	"CLAUDE_CODE_OAUTH_TOKEN",
	"OPENAI_API_KEY",
	"OPENROUTER_API_KEY",
	"GROQ_API_KEY",
	"MISTRAL_API_KEY",
	"AZURE_OPENAI_API_KEY",
	"AWS_BEARER_TOKEN_BEDROCK",
}

// IsCredentialEnvVar reports whether name is one of CredentialEnvVars,
// compared without case: Windows variable names are case-insensitive.
func IsCredentialEnvVar(name string) bool {
	for _, v := range CredentialEnvVars {
		if strings.EqualFold(name, v) {
			return true
		}
	}
	return false
}

// ValidEnvTemplate returns a CodeInvalidArgument error unless every name in
// env is a non-empty environment variable name with no '=' or NUL that is
// not a credential variable (IsCredentialEnvVar), and every value is valid
// UTF-8 with no NUL.
func ValidEnvTemplate(env map[string]string) error {
	for k, v := range env {
		if k == "" || strings.ContainsAny(k, "=\x00") || !utf8.ValidString(k) {
			return &Error{
				Code:    CodeInvalidArgument,
				Message: "invalid environment variable name " + quote(k),
				Details: map[string]string{"name": k},
			}
		}
		if IsCredentialEnvVar(k) {
			return &Error{
				Code: CodeInvalidArgument,
				Message: quote(k) + " carries a credential: a profile's environment is for settings, " +
					"and a secret goes in the credential store (gaia creds add) and the profile's pool",
				Details: map[string]string{"name": k},
			}
		}
		if strings.ContainsRune(v, 0) || !utf8.ValidString(v) {
			return &Error{
				Code:    CodeInvalidArgument,
				Message: "environment variable " + quote(k) + " has a NUL byte or invalid UTF-8 in its value",
				Details: map[string]string{"name": k},
			}
		}
	}
	return nil
}

// CredentialsPath is the collection of credentials.
const CredentialsPath = APIPrefix + "/credentials"

// CredentialPath is the resource of the credential named name. Valid names
// need no escaping in a path (ValidCredentialName).
func CredentialPath(name string) string { return CredentialsPath + "/" + name }

// CredentialRotatePath is where the secret of the credential named name is
// replaced (POST RotateCredentialRequest).
func CredentialRotatePath(name string) string { return CredentialPath(name) + "/rotate" }

// ProfilesPath is the collection of profiles.
const ProfilesPath = APIPrefix + "/profiles"

// ProfilePath is the resource of the profile named name.
func ProfilePath(name string) string { return ProfilesPath + "/" + name }

// Credential is a credential's metadata as the API returns it (OVERVIEW
// §2.2). It has no secret and no backend reference. Client is the client a
// subscription is bound to, "" for an API key. ExpiresAt is the expiry
// given when the secret was added or last rotated, nil when none was given;
// RotatedAt is nil until the first rotation.
type Credential struct {
	ID        CredentialID   `json:"id"`
	Name      string         `json:"name"`
	Kind      CredentialKind `json:"kind"`
	Provider  string         `json:"provider"`
	Client    string         `json:"client"`
	ExpiresAt *time.Time     `json:"expires_at"`
	CreatedAt time.Time      `json:"created_at"`
	RotatedAt *time.Time     `json:"rotated_at"`
}

// ListCredentialsResponse is the body of GET /api/v1/credentials, and the
// shape of `gaia creds list -o json`
// (testdata/contract/gaia/api-v1/credentials*.json).
type ListCredentialsResponse struct {
	Credentials []Credential `json:"credentials"`
}

// AddCredentialRequest is the body of POST /api/v1/credentials. It carries
// a secret: encode it with MarshalWire.
type AddCredentialRequest struct {
	Name      string         `json:"name"`
	Kind      CredentialKind `json:"kind"`
	Provider  string         `json:"provider"`
	Client    string         `json:"client,omitempty"`
	ExpiresAt *time.Time     `json:"expires_at,omitempty"`
	Secret    SecretPayload  `json:"secret"`
}

// Validate returns a CodeInvalidArgument error unless r has a valid name,
// valid metadata (ValidCredentialMeta) and a non-empty secret.
func (r AddCredentialRequest) Validate() error {
	if err := ValidCredentialName(r.Name); err != nil {
		return err
	}
	if err := ValidCredentialMeta(r.Kind, r.Provider, r.Client); err != nil {
		return err
	}
	if r.Secret.Empty() {
		return NewError(CodeInvalidArgument, "the secret is empty")
	}
	return nil
}

// MarshalWire encodes r with its secret value.
func (r AddCredentialRequest) MarshalWire() ([]byte, error) {
	type meta AddCredentialRequest // no methods: plain encoding of the metadata
	return marshalWithSecret(meta(r), r.Secret)
}

// RotateCredentialRequest is the body of a POST on CredentialRotatePath.
// ExpiresAt replaces the credential's expiry; nil clears it. It carries a
// secret: encode it with MarshalWire.
type RotateCredentialRequest struct {
	ExpiresAt *time.Time    `json:"expires_at,omitempty"`
	Secret    SecretPayload `json:"secret"`
}

// Validate returns a CodeInvalidArgument error unless r has a non-empty
// secret.
func (r RotateCredentialRequest) Validate() error {
	if r.Secret.Empty() {
		return NewError(CodeInvalidArgument, "the secret is empty")
	}
	return nil
}

// MarshalWire encodes r with its secret value.
func (r RotateCredentialRequest) MarshalWire() ([]byte, error) {
	type meta RotateCredentialRequest
	return marshalWithSecret(meta(r), r.Secret)
}

// marshalWithSecret encodes v, whose "secret" field encodes as Redacted,
// and puts the wire form of secret in that field's place.
func marshalWithSecret(v any, secret SecretPayload) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return nil, err
	}
	if _, ok := fields["secret"]; !ok {
		return nil, NewError(CodeInternal, "wire type has no secret field")
	}
	w, err := secret.MarshalWire()
	if err != nil {
		return nil, err
	}
	fields["secret"] = w
	return json.Marshal(fields)
}

// AddCredentialResponse is the body of a successful POST on
// CredentialsPath.
type AddCredentialResponse struct {
	Credential Credential `json:"credential"`
}

// RotateCredentialResponse is the body of a successful rotation.
type RotateCredentialResponse struct {
	Credential Credential `json:"credential"`
}

// RemoveCredentialResponse is the body of a successful DELETE on
// CredentialPath.
type RemoveCredentialResponse struct {
	Credential Credential `json:"credential"`
}

// Profile is a profile as the API returns it (OVERVIEW §2.2). Pool names
// the profile's credentials in the order they are lent. Argv is the default
// argv, empty when none. Env is the environment template: settings, never
// secrets.
type Profile struct {
	ID      ProfileID         `json:"id"`
	Name    string            `json:"name"`
	Surface SurfaceName       `json:"surface"`
	Pool    []string          `json:"pool"`
	Argv    []string          `json:"argv"`
	Env     map[string]string `json:"env"`
}

// ListProfilesResponse is the body of GET /api/v1/profiles, and the shape
// of `gaia profiles list -o json`
// (testdata/contract/gaia/api-v1/profiles*.json).
type ListProfilesResponse struct {
	Profiles []Profile `json:"profiles"`
}

// AddProfileRequest is the body of POST /api/v1/profiles. Pool names
// credentials in pool order.
type AddProfileRequest struct {
	Name    string            `json:"name"`
	Surface SurfaceName       `json:"surface"`
	Pool    []string          `json:"pool"`
	Argv    []string          `json:"argv,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

// Validate returns a CodeInvalidArgument error unless r has a valid name, a
// known surface, a pool of at least one valid credential name with none
// twice, a valid argv when one is given and a valid env template. Whether
// the pool's credentials exist and fit together is checked where they are
// resolved (ValidateProfile).
func (r AddProfileRequest) Validate() error {
	if err := ValidProfileName(r.Name); err != nil {
		return err
	}
	if _, ok := LookupSurface(r.Surface); !ok {
		return ValidateProfile(r.Surface, nil)
	}
	if len(r.Pool) == 0 {
		return NewError(CodeInvalidArgument, "a profile's pool needs at least one credential")
	}
	for i, n := range r.Pool {
		if err := ValidCredentialName(n); err != nil {
			return err
		}
		if slices.Contains(r.Pool[:i], n) {
			return &Error{
				Code:    CodeInvalidArgument,
				Message: "credential " + quote(n) + " is in the pool twice",
				Details: map[string]string{"credential": n},
			}
		}
	}
	if len(r.Argv) > 0 {
		if err := ValidArgv(r.Argv); err != nil {
			return err
		}
	}
	return ValidEnvTemplate(r.Env)
}

// AddProfileResponse is the body of a successful POST on ProfilesPath.
type AddProfileResponse struct {
	Profile Profile `json:"profile"`
}

// RemoveProfileResponse is the body of a successful DELETE on ProfilePath.
type RemoveProfileResponse struct {
	Profile Profile `json:"profile"`
}
