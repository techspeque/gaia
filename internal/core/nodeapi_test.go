package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestNodeStartRequestValidate(t *testing.T) {
	id := NewSessionID([16]byte{7})
	ok := NodeStartRequest{ID: id, Mode: SessionHeadless, Argv: []string{"claude", ""}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid request: %v", err)
	}
	for name, r := range map[string]NodeStartRequest{
		"no id":      {Mode: SessionHeadless, Argv: []string{"a"}},
		"bad mode":   {ID: id, Mode: "pty", Argv: []string{"a"}},
		"empty argv": {ID: id, Mode: SessionHeadless},
		"empty prog": {ID: id, Mode: SessionInteractive, Argv: []string{""}},
	} {
		if err := r.Validate(); !isInvalid(err) {
			t.Errorf("%s: %v, want invalid_argument", name, err)
		}
	}
}

func TestExitCodeByName(t *testing.T) {
	for _, c := range ExitCodes {
		got, ok := ExitCodeByName(c.Name())
		if !ok || got != c {
			t.Errorf("%q: %d %v, want %d", c.Name(), got, ok, c)
		}
	}
	for _, n := range []string{"", "nope", "Node_Unavailable"} {
		if _, ok := ExitCodeByName(n); ok {
			t.Errorf("%q resolved", n)
		}
	}
}

func TestWithReason(t *testing.T) {
	e := &Error{Code: CodeUnavailable, Message: "m", Details: map[string]string{"node": "b"}}
	r := e.WithReason(ExitNodeUnavailable)
	if r.Details[DetailReason] != "node_unavailable" || r.Details["node"] != "b" {
		t.Errorf("details %v", r.Details)
	}
	if _, ok := e.Details[DetailReason]; ok {
		t.Error("WithReason changed the original")
	}
	if !errors.Is(r, NewError(CodeUnavailable, "")) {
		t.Error("code changed")
	}
}

const testToken = "sk-ant-oat01-test-token-0123456789"

func profileRequest() NodeStartRequest {
	return NodeStartRequest{
		ID: NewSessionID([16]byte{9}), Mode: SessionHeadless, Argv: []string{"/usr/bin/claude", "-p", "hi"},
		Profile: &NodeProfile{
			Surface: SurfaceClaudeCode, Client: "claude", Env: map[string]string{"ANTHROPIC_MODEL": "m"},
			SecretVar: "CLAUDE_CODE_OAUTH_TOKEN", ConfigDirVar: "CLAUDE_CONFIG_DIR",
			Secret: NewSecretPayload(NewSecret(testToken)),
		},
	}
}

func TestNodeStartRequestSecretRedacted(t *testing.T) {
	r := profileRequest()
	for _, s := range []string{
		fmt.Sprintf("%v", r), fmt.Sprintf("%+v", r), fmt.Sprintf("%#v", r),
		fmt.Sprintf("%v", *r.Profile), fmt.Sprintf("%+v", *r.Profile), fmt.Sprintf("%#v", *r.Profile),
	} {
		if strings.Contains(s, testToken) {
			t.Errorf("formatted request shows the secret: %s", s)
		}
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), testToken) || !strings.Contains(string(b), `"secret":"`+Redacted+`"`) {
		t.Errorf("JSON: %s", b)
	}
	// The plain form is never taken as a secret.
	var back NodeStartRequest
	if err := json.Unmarshal(b, &back); err == nil {
		t.Error("the redacted form decoded as a secret")
	}
}

func TestNodeStartRequestMarshalWire(t *testing.T) {
	r := profileRequest()
	b, err := r.MarshalWire()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), testToken) {
		t.Fatalf("wire form lacks the secret: %s", b)
	}
	var back NodeStartRequest
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&back); err != nil {
		t.Fatal(err)
	}
	if err := back.Validate(); err != nil {
		t.Fatalf("round-tripped request: %v", err)
	}
	p := back.Profile
	if p == nil || p.Secret.Secret().Reveal() != testToken || p.SecretVar != "CLAUDE_CODE_OAUTH_TOKEN" ||
		p.ConfigDirVar != "CLAUDE_CONFIG_DIR" || p.Client != "claude" || p.Surface != SurfaceClaudeCode ||
		p.Env["ANTHROPIC_MODEL"] != "m" || back.ID != r.ID || !slices.Equal(back.Argv, r.Argv) {
		t.Errorf("round trip: %+v %+v", back, p)
	}
}

func TestNodeStartRequestNoSecret(t *testing.T) {
	r := profileRequest()
	r.Profile.Secret, r.Profile.SecretVar = SecretPayload{}, ""
	for name, enc := range map[string]func() ([]byte, error){
		"json": func() ([]byte, error) { return json.Marshal(r) },
		"wire": r.MarshalWire,
	} {
		b, err := enc()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), `"secret"`) {
			t.Errorf("%s: an empty secret is encoded: %s", name, b)
		}
		var back NodeStartRequest
		if err := json.Unmarshal(b, &back); err != nil || back.Validate() != nil || !back.Profile.Secret.Empty() {
			t.Errorf("%s: %v %+v", name, err, back.Profile)
		}
	}
	// Without a profile the request is as before.
	plain := NodeStartRequest{ID: r.ID, Mode: r.Mode, Argv: r.Argv}
	b, _ := plain.MarshalWire()
	if strings.Contains(string(b), "profile") {
		t.Errorf("no profile: %s", b)
	}
}

func TestNodeStartRequestValidateProfile(t *testing.T) {
	for name, mut := range map[string]func(r *NodeStartRequest){
		"argv0 not the client":   func(r *NodeStartRequest) { r.Argv[0] = "/usr/bin/opencode" },
		"argv0 a lookalike":      func(r *NodeStartRequest) { r.Argv[0] = "claude-wrapper" },
		"client not the surface": func(r *NodeStartRequest) { r.Profile.Client = "opencode"; r.Argv[0] = "opencode" },
		"unknown surface":        func(r *NodeStartRequest) { r.Profile.Surface = "nope" },
		"secret without var":     func(r *NodeStartRequest) { r.Profile.SecretVar = "" },
		"var without secret":     func(r *NodeStartRequest) { r.Profile.Secret = SecretPayload{} },
		"another secret var":     func(r *NodeStartRequest) { r.Profile.SecretVar = "ANTHROPIC_API_KEY" },
		"non-credential var":     func(r *NodeStartRequest) { r.Profile.SecretVar = "PATH" },
		"another config dir var": func(r *NodeStartRequest) { r.Profile.ConfigDirVar = "HOME" },
		"template credential":    func(r *NodeStartRequest) { r.Profile.Env = map[string]string{"anthropic_api_key": "x"} },
	} {
		r := profileRequest()
		mut(&r)
		err := r.Validate()
		var ce *Error
		if !errors.As(err, &ce) || ce.Code != CodeInvalidArgument || ce.Details[DetailReason] != "profile_rejected" {
			t.Errorf("%s: %v, want invalid_argument with reason profile_rejected", name, err)
		}
	}
	r := profileRequest()
	r.Argv[0] = `C:\tools\claude.exe`
	if err := r.Validate(); err != nil {
		t.Errorf("claude.exe: %v", err)
	}
}

func TestNodeAPIPaths(t *testing.T) {
	id := NewSessionID([16]byte{1})
	for got, want := range map[string]string{
		SessionStopPath(id):     "/api/v1/sessions/" + id.String() + "/stop",
		SessionLogsPath(id):     "/api/v1/sessions/" + id.String() + "/logs",
		NodeSessionStopPath(id): "/api/v1/node/sessions/" + id.String() + "/stop",
		NodeSessionLogsPath(id): "/api/v1/node/sessions/" + id.String() + "/logs",
		SessionReportsPath:      "/api/v1/session-reports",
		SessionLoginPath(id):    "/api/v1/sessions/" + id.String() + "/login",
	} {
		if got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

const testLogin = `[{"id":"cred-1","value":{"type":"oauth","access":"at-login-test-0123456789"}}]`

func opencodeRequest() NodeStartRequest {
	return NodeStartRequest{
		ID: NewSessionID([16]byte{8}), Mode: SessionHeadless, Argv: []string{"/usr/bin/opencode", "run", "hi"},
		Profile: &NodeProfile{
			Surface: SurfaceOpencode, Client: "opencode", StoreDir: true,
			Secret: NewSecretPayload(NewSecret(testLogin)),
		},
	}
}

// A directory-form start round-trips its login on the wire only, and
// validates; every mix of a variable and a directory is refused.
func TestNodeStartRequestStoreDir(t *testing.T) {
	r := opencodeRequest()
	if err := r.Validate(); err != nil {
		t.Fatalf("valid opencode request: %v", err)
	}
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), "at-login-test") || !strings.Contains(string(b), `"store_dir":true`) {
		t.Errorf("JSON: %s", b)
	}
	w, err := r.MarshalWire()
	if err != nil {
		t.Fatal(err)
	}
	var back NodeStartRequest
	if err := json.Unmarshal(w, &back); err != nil || back.Validate() != nil ||
		!back.Profile.StoreDir || back.Profile.Secret.Secret().Reveal() != testLogin {
		t.Fatalf("round trip: %v %+v", err, back.Profile)
	}
	for name, mut := range map[string]func(r *NodeStartRequest){
		"directory without secret": func(r *NodeStartRequest) { r.Profile.Secret = SecretPayload{} },
		"secret without directory": func(r *NodeStartRequest) { r.Profile.StoreDir = false },
		"variable and directory":   func(r *NodeStartRequest) { r.Profile.SecretVar = "OPENAI_API_KEY" },
		"claude in a directory": func(r *NodeStartRequest) {
			*r = profileRequest()
			r.Profile.SecretVar, r.Profile.StoreDir = "", true
		},
	} {
		r := opencodeRequest()
		mut(&r)
		err := r.Validate()
		var ce *Error
		if !errors.As(err, &ce) || ce.Code != CodeInvalidArgument || ce.Details[DetailReason] != "profile_rejected" {
			t.Errorf("%s: %v, want invalid_argument with reason profile_rejected", name, err)
		}
	}
}

const testSessionToken = "gst_test-session-token-0123456789"

func apiKeyRequest() NodeStartRequest {
	return NodeStartRequest{
		ID: NewSessionID([16]byte{7}), Mode: SessionHeadless, Argv: []string{"/usr/bin/claude", "-p", "hi"},
		Profile: &NodeProfile{
			Surface: SurfaceClaudeCode, Client: "claude", Provider: "anthropic",
			SecretVar: "ANTHROPIC_AUTH_TOKEN", ConfigDirVar: "CLAUDE_CONFIG_DIR",
			Secret: NewSecretPayload(NewSecret(testSessionToken)),
		},
	}
}

// An API-key start carries its provider and token: the token is Redacted
// in JSON and present only in the wire form; only the row's variables are
// accepted.
func TestNodeStartRequestAPIKey(t *testing.T) {
	r := apiKeyRequest()
	if err := r.Validate(); err != nil {
		t.Fatalf("valid API-key request: %v", err)
	}
	oc := NodeStartRequest{ID: r.ID, Mode: SessionHeadless, Argv: []string{"opencode", "run", "hi"},
		Profile: &NodeProfile{Surface: SurfaceOpencode, Client: "opencode", Provider: "openai",
			SecretVar: "OPENAI_API_KEY", Secret: NewSecretPayload(NewSecret(testSessionToken))}}
	if err := oc.Validate(); err != nil {
		t.Fatalf("valid opencode API-key request: %v", err)
	}
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), testSessionToken) || !strings.Contains(string(b), `"secret":"`+Redacted+`"`) ||
		!strings.Contains(string(b), `"provider":"anthropic"`) {
		t.Errorf("JSON: %s", b)
	}
	for _, s := range []string{fmt.Sprintf("%v", r), fmt.Sprintf("%+v", *r.Profile), fmt.Sprintf("%#v", *r.Profile)} {
		if strings.Contains(s, testSessionToken) {
			t.Errorf("formatted request shows the token: %s", s)
		}
	}
	w, err := r.MarshalWire()
	if err != nil {
		t.Fatal(err)
	}
	var back NodeStartRequest
	if err := json.Unmarshal(w, &back); err != nil || back.Validate() != nil ||
		back.Profile.Provider != "anthropic" || back.Profile.Secret.Secret().Reveal() != testSessionToken {
		t.Fatalf("round trip: %v %+v", err, back.Profile)
	}
	for name, mut := range map[string]func(r *NodeStartRequest){
		"subscription variable":   func(r *NodeStartRequest) { r.Profile.SecretVar = "CLAUDE_CODE_OAUTH_TOKEN" },
		"another key variable":    func(r *NodeStartRequest) { r.Profile.SecretVar = "ANTHROPIC_API_KEY" },
		"no config dir":           func(r *NodeStartRequest) { r.Profile.ConfigDirVar = "" },
		"another config dir":      func(r *NodeStartRequest) { r.Profile.ConfigDirVar = "HOME" },
		"store dir with provider": func(r *NodeStartRequest) { r.Profile.StoreDir = true },
		"no token":                func(r *NodeStartRequest) { r.Profile.Secret, r.Profile.SecretVar = SecretPayload{}, "" },
		"unknown pair":            func(r *NodeStartRequest) { r.Profile.Provider = "openai" },
		"provider without a row":  func(r *NodeStartRequest) { r.Profile.Provider = "openrouter" },
		"unknown provider":        func(r *NodeStartRequest) { r.Profile.Provider = "nope" },
		"token without provider":  func(r *NodeStartRequest) { r.Profile.Provider = "" },
	} {
		r := apiKeyRequest()
		mut(&r)
		err := r.Validate()
		var ce *Error
		if !errors.As(err, &ce) || ce.Code != CodeInvalidArgument || ce.Details[DetailReason] != "profile_rejected" {
			t.Errorf("%s: %v, want invalid_argument with reason profile_rejected", name, err)
		}
	}
}

// A login-return request prints and JSON-encodes Redacted, and only its
// wire form, which round-trips, holds the login.
func TestLoginReturnRequest(t *testing.T) {
	r := LoginReturnRequest{Exported: true, Secret: NewSecretPayload(NewSecret(testLogin))}
	for _, s := range []string{fmt.Sprintf("%v", r), fmt.Sprintf("%+v", r), fmt.Sprintf("%#v", r)} {
		if strings.Contains(s, "at-login-test") {
			t.Errorf("formatted: %s", s)
		}
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "at-login-test") || !strings.Contains(string(b), `"secret":"`+Redacted+`"`) {
		t.Errorf("JSON: %s", b)
	}
	var bad LoginReturnRequest
	if err := json.Unmarshal(b, &bad); err == nil {
		t.Error("the redacted form decoded as a login")
	}
	w, err := r.MarshalWire()
	if err != nil {
		t.Fatal(err)
	}
	var back LoginReturnRequest
	dec := json.NewDecoder(bytes.NewReader(w))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&back); err != nil || back.Validate() != nil || !back.Exported || back.Secret.Secret().Reveal() != testLogin {
		t.Fatalf("round trip: %v %+v", err, back)
	}

	none := LoginReturnRequest{}
	for name, enc := range map[string]func() ([]byte, error){
		"json": func() ([]byte, error) { return json.Marshal(none) },
		"wire": none.MarshalWire,
	} {
		b, err := enc()
		if err != nil || string(b) != `{"exported":false}` {
			t.Errorf("%s: %s %v", name, b, err)
		}
		var back LoginReturnRequest
		if err := json.Unmarshal(b, &back); err != nil || back.Validate() != nil || back.Exported {
			t.Errorf("%s: %v %+v", name, err, back)
		}
	}
	for name, r := range map[string]LoginReturnRequest{
		"exported, no login":  {Exported: true},
		"login, not exported": {Secret: NewSecretPayload(NewSecret("x"))},
	} {
		if err := r.Validate(); !isInvalid(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
