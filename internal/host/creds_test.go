package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
	"github.com/techspeque/gaia/internal/creds"
	"github.com/techspeque/gaia/internal/logging"
	"github.com/techspeque/gaia/internal/store"
)

// plantedCred is a secret value no response, log or file may hold.
const plantedCred = "sk-ant-PLANTED-c0ffee-5e1f"

// credEnv is a host's state directory and key file, kept across restarts.
type credEnv struct {
	state string
	kf    creds.KeyFile
	log   *bytes.Buffer
}

func newCredEnv(t *testing.T) *credEnv {
	t.Helper()
	base := t.TempDir()
	state := filepath.Join(base, "state")
	return &credEnv{
		state: state,
		kf:    creds.KeyFile{Path: filepath.Join(base, "config", "gaia", "store.key"), StateDir: state},
		log:   &bytes.Buffer{},
	}
}

// start opens a host over the environment, as a fresh process would: a new
// store handle, a new built-in store, a new redactor. stop closes it.
func (e *credEnv) start(t *testing.T) (s *Server, stop func()) {
	t.Helper()
	st, err := store.Open(context.Background(), e.state)
	if err != nil {
		t.Fatal(err)
	}
	red := &logging.Redactor{}
	b, err := creds.OpenBuiltin(st, red)
	if err != nil {
		t.Fatal(err)
	}
	s = New(st, Options{
		Version: "v1.2.3", Name: "gaia-host", Credentials: b, KeyFile: e.kf, Registrar: red,
		Logger: logging.New(e.log, red), Argon2: creds.Argon2Params{Time: 1, MemoryKiB: 64, Threads: 1},
	})
	if _, err := s.OpenCredentials(context.Background()); err != nil && !errors.Is(err, creds.ErrNoKey) {
		t.Fatalf("OpenCredentials: %v", err)
	}
	closed := false
	stop = func() {
		if !closed {
			closed = true
			_ = st.Close()
		}
	}
	t.Cleanup(stop)
	return s, stop
}

// sendWire sends body encoded with MarshalWire when it carries a secret.
func sendWire(t *testing.T, h http.Handler, remote, method, path string, body any) (int, []byte) {
	t.Helper()
	var b []byte
	switch v := body.(type) {
	case nil:
	case core.WireMarshaler:
		var err error
		if b, err = v.MarshalWire(); err != nil {
			t.Fatal(err)
		}
	default:
		var err error
		if b, err = json.Marshal(v); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	if remote != "" {
		req.RemoteAddr = remote
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func addReq(name, secret string) core.AddCredentialRequest {
	return core.AddCredentialRequest{Name: name, Kind: core.KindAPIKey, Provider: "anthropic",
		Secret: core.NewSecretPayload(core.NewSecret(secret))}
}

func rotateReq(secret string, exp *time.Time) core.RotateCredentialRequest {
	return core.RotateCredentialRequest{ExpiresAt: exp, Secret: core.NewSecretPayload(core.NewSecret(secret))}
}

func noPlanted(t *testing.T, where string, b []byte, values ...string) {
	t.Helper()
	for _, v := range append(values, plantedCred) {
		if bytes.Contains(b, []byte(v)) {
			t.Errorf("%s holds a planted secret: %s", where, b)
		}
	}
}

func events(t *testing.T, s *Server) []core.CredentialEvent {
	t.Helper()
	l, err := s.ListCredentialEvents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// TestCredentialLifecycle: add, list, rotate and remove on the local
// socket; no response or log line holds a secret; every change is an
// event naming the host.
func TestCredentialLifecycle(t *testing.T) {
	ctx := context.Background()
	e := newCredEnv(t)
	s, _ := e.start(t)
	h := s.Handler()
	if _, err := os.Stat(e.kf.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a fresh host made a key file: %v", err)
	}

	exp := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	add := addReq("anthropic-key", plantedCred)
	add.ExpiresAt = &exp
	code, body := sendWire(t, h, "", http.MethodPost, core.CredentialsPath, add)
	if code != http.StatusOK {
		t.Fatalf("add: %d %s", code, body)
	}
	noPlanted(t, "add response", body)
	if _, err := os.Stat(e.kf.Path); err != nil {
		t.Fatalf("the first add made no key file: %v", err)
	}
	var added core.AddCredentialResponse
	if err := json.Unmarshal(body, &added); err != nil || added.Credential.Name != "anthropic-key" ||
		added.Credential.ExpiresAt == nil || !added.Credential.ExpiresAt.Equal(exp) || added.Credential.RotatedAt != nil {
		t.Fatalf("add response %s (%v)", body, err)
	}

	code, body = sendWire(t, h, "", http.MethodGet, core.CredentialsPath, nil)
	if code != http.StatusOK {
		t.Fatalf("list: %d %s", code, body)
	}
	noPlanted(t, "list response", body)
	if bytes.Contains(body, []byte("backend")) || bytes.Contains(body, []byte(added.Credential.ID.String()+`"`+",\"backend")) {
		t.Errorf("list names a backend: %s", body)
	}
	if got, err := s.CredentialSecret(ctx, "anthropic-key"); err != nil || got.Reveal() != plantedCred {
		t.Fatalf("CredentialSecret: %v", err)
	}

	// A taken name is refused before any secret is stored.
	code, body = sendWire(t, h, "", http.MethodPost, core.CredentialsPath, addReq("anthropic-key", "sk-other"))
	if code != http.StatusConflict {
		t.Fatalf("duplicate add: %d %s", code, body)
	}
	noPlanted(t, "conflict response", body, "sk-other")

	// Rotate.
	rotated := plantedCred + "-ROTATED"
	code, body = sendWire(t, h, "", http.MethodPost, core.CredentialRotatePath("anthropic-key"), rotateReq(rotated, nil))
	if code != http.StatusOK {
		t.Fatalf("rotate: %d %s", code, body)
	}
	noPlanted(t, "rotate response", body, rotated)
	var rr core.RotateCredentialResponse
	if err := json.Unmarshal(body, &rr); err != nil || rr.Credential.RotatedAt == nil || rr.Credential.ExpiresAt != nil {
		t.Fatalf("rotate response %s: want rotated_at set and expires_at cleared", body)
	}
	if got, err := s.CredentialSecret(ctx, "anthropic-key"); err != nil || got.Reveal() != rotated {
		t.Fatalf("after rotate: %v", err)
	}

	// Rotate an unknown credential; remove; remove again.
	if code, _ := sendWire(t, h, "", http.MethodPost, core.CredentialRotatePath("nope"), rotateReq("x", nil)); code != http.StatusNotFound {
		t.Errorf("rotate unknown: %d", code)
	}
	code, body = sendWire(t, h, "", http.MethodDelete, core.CredentialPath("anthropic-key"), nil)
	if code != http.StatusOK {
		t.Fatalf("remove: %d %s", code, body)
	}
	noPlanted(t, "remove response", body, rotated)
	if _, err := s.CredentialSecret(ctx, "anthropic-key"); !isNotFound(err) {
		t.Errorf("after remove: %v, want not_found", err)
	}
	if code, _ := sendWire(t, h, "", http.MethodDelete, core.CredentialPath("anthropic-key"), nil); code != http.StatusNotFound {
		t.Errorf("remove twice: %d", code)
	}
	// The sealed secret went with it.
	if _, err := s.opts.Credentials.Get(ctx, added.Credential.ID.String()); !isNotFound(err) {
		t.Errorf("sealed secret after remove: %v, want not_found", err)
	}

	ev := events(t, s)
	var acts []string
	for _, x := range ev {
		acts = append(acts, x.Action)
		if x.Machine != "gaia-host" || x.Credential != "anthropic-key" || x.CredentialID != added.Credential.ID {
			t.Errorf("event %+v", x)
		}
	}
	if strings.Join(acts, ",") != "add,rotate,remove" {
		t.Errorf("events %v, want add,rotate,remove", acts)
	}
	code, body = sendWire(t, h, "", http.MethodGet, core.CredentialEventsPath, nil)
	if code != http.StatusOK || !bytes.Contains(body, []byte(`"machine":"gaia-host"`)) {
		t.Errorf("events route: %d %s", code, body)
	}
	noPlanted(t, "host log", e.log.Bytes(), rotated, "sk-other")
}

// TestAddRefusesBadInput: invalid requests are refused and store nothing.
func TestAddRefusesBadInput(t *testing.T) {
	e := newCredEnv(t)
	s, _ := e.start(t)
	h := s.Handler()
	for _, req := range []core.AddCredentialRequest{
		addReq("Bad Name", plantedCred),
		addReq("ok", ""),
		{Name: "sub", Kind: core.KindSubscription, Provider: "anthropic", Client: "opencode", Secret: core.NewSecretPayload(core.NewSecret(plantedCred))},
	} {
		code, body := sendWire(t, h, "", http.MethodPost, core.CredentialsPath, req)
		if code != http.StatusBadRequest {
			t.Errorf("%+v: %d %s", req, code, body)
		}
		noPlanted(t, "refusal", body)
	}
	// A body encoded with encoding/json carries the redaction marker, which
	// is not taken as a secret.
	b, _ := json.Marshal(addReq("ok", plantedCred))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, core.CredentialsPath, bytes.NewReader(b)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("redacted body: %d %s", rec.Code, rec.Body)
	}
	if l, _ := s.ListCredentials(context.Background()); len(l) != 0 {
		t.Errorf("refused requests stored %v", l)
	}
	if _, err := os.Stat(e.kf.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("refused requests made a key file")
	}
	noPlanted(t, "host log", e.log.Bytes())
}

// TestRemovePooledCredential: a credential a pool names is not removed,
// and its secret stays.
func TestRemovePooledCredential(t *testing.T) {
	ctx := context.Background()
	e := newCredEnv(t)
	s, _ := e.start(t)
	c, err := s.AddCredential(ctx, addReq("anthropic-key", plantedCred), "gaia-host")
	if err != nil {
		t.Fatal(err)
	}
	var pid [16]byte
	pid[0] = 7
	now := time.Now().UTC()
	if err := s.st.CreateProfile(ctx, store.Profile{ID: core.NewProfileID(pid), Name: "p", Surface: core.SurfaceClaudeCode,
		Pool: []core.CredentialID{c.ID}, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	code, body := sendWire(t, s.Handler(), "", http.MethodDelete, core.CredentialPath("anthropic-key"), nil)
	if code != http.StatusConflict {
		t.Fatalf("remove pooled: %d %s", code, body)
	}
	if got, err := s.CredentialSecret(ctx, "anthropic-key"); err != nil || got.Reveal() != plantedCred {
		t.Fatalf("pooled credential's secret after a refused remove: %v", err)
	}
	if n := len(events(t, s)); n != 1 {
		t.Errorf("%d events, want only the add", n)
	}
}

// TestKeyFileRestart: a host restarted with its key file reads a stored
// credential with no input; with the key file gone the store is locked,
// writes fail with the key error, and the host still answers.
func TestKeyFileRestart(t *testing.T) {
	ctx := context.Background()
	e := newCredEnv(t)
	s, stop := e.start(t)
	if _, err := s.AddCredential(ctx, addReq("anthropic-key", plantedCred), "gaia-host"); err != nil {
		t.Fatal(err)
	}
	stop()

	s2, stop2 := e.start(t)
	st, err := s2.StoreStatus(ctx)
	if err != nil || st.Locked || st.Source != core.StoreSourceKeyFile {
		t.Fatalf("after restart: %+v %v", st, err)
	}
	if got, err := s2.CredentialSecret(ctx, "anthropic-key"); err != nil || got.Reveal() != plantedCred {
		t.Fatalf("after restart: %v", err)
	}
	stop2()

	if err := os.Remove(e.kf.Path); err != nil {
		t.Fatal(err)
	}
	s3, _ := e.start(t)
	if st, _ := s3.StoreStatus(ctx); !st.Locked {
		t.Fatal("store open with its key file removed")
	}
	if _, err := s3.CredentialSecret(ctx, "anthropic-key"); !errors.Is(err, creds.ErrLocked) {
		t.Errorf("read with no key file: %v, want ErrLocked", err)
	}
	code, body := sendWire(t, s3.Handler(), "", http.MethodPost, core.CredentialsPath, addReq("other", "sk-2"))
	if code != http.StatusServiceUnavailable {
		t.Errorf("add with no key file: %d %s", code, body)
	}
	if _, err := os.Stat(e.kf.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Error("a key file was made again for a store sealed with another")
	}
	if code, _ := sendWire(t, s3.Handler(), "", http.MethodGet, core.CredentialsPath, nil); code != http.StatusOK {
		t.Errorf("list with no key file: %d", code)
	}
}

// TestPassphraseLocksAcrossRestart: setting a passphrase re-wraps the store
// and removes the key file; after a restart writes and reads fail with the
// locked error, nodes, sessions and the credential list still answer, a
// wrong passphrase is refused and the right one unlocks.
func TestPassphraseLocksAcrossRestart(t *testing.T) {
	ctx := context.Background()
	e := newCredEnv(t)
	s, stop := e.start(t)
	h := s.Handler()
	if _, err := s.AddCredential(ctx, addReq("anthropic-key", plantedCred), "gaia-host"); err != nil {
		t.Fatal(err)
	}
	// Unlock is for a passphrase store only.
	code, body := sendWire(t, h, "", http.MethodPost, core.StoreUnlockPath, core.UnlockRequest{Passphrase: core.NewSecretPayload(core.NewSecret("pw"))})
	if code != http.StatusBadRequest {
		t.Fatalf("unlock a key file store: %d %s", code, body)
	}
	const pass = "correct horse PLANTED"
	code, body = sendWire(t, h, "", http.MethodPost, core.StorePassphrasePath, core.SetPassphraseRequest{Passphrase: core.NewSecretPayload(core.NewSecret(pass))})
	if code != http.StatusOK {
		t.Fatalf("set passphrase: %d %s", code, body)
	}
	var st core.StoreStatus
	if err := json.Unmarshal(body, &st); err != nil || !st.KeyFileRemoved || st.Source != core.StoreSourcePassphrase || st.Locked {
		t.Fatalf("set passphrase: %s", body)
	}
	if _, err := os.Stat(e.kf.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("key file left after the move to a passphrase: %v", err)
	}
	if got, err := s.CredentialSecret(ctx, "anthropic-key"); err != nil || got.Reveal() != plantedCred {
		t.Fatalf("after set passphrase: %v", err)
	}
	stop()

	s2, _ := e.start(t)
	h2 := s2.Handler()
	if st, _ := s2.StoreStatus(ctx); !st.Locked || st.Source != core.StoreSourcePassphrase {
		t.Fatalf("restarted passphrase store: %+v", st)
	}
	if _, err := s2.CredentialSecret(ctx, "anthropic-key"); !errors.Is(err, creds.ErrLocked) {
		t.Errorf("read while locked: %v", err)
	}
	for _, w := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, core.CredentialsPath, addReq("other", "sk-2")},
		{http.MethodPost, core.CredentialRotatePath("anthropic-key"), rotateReq("sk-3", nil)},
		{http.MethodDelete, core.CredentialPath("anthropic-key"), nil},
		{http.MethodPost, core.StorePassphrasePath, core.SetPassphraseRequest{Passphrase: core.NewSecretPayload(core.NewSecret("x"))}},
	} {
		code, body := sendWire(t, h2, "", w.method, w.path, w.body)
		if code != http.StatusServiceUnavailable || !strings.Contains(string(body), "unlock") {
			t.Errorf("%s %s while locked: %d %s", w.method, w.path, code, body)
		}
	}
	for _, p := range []string{core.NodesPath, core.SessionsPath, core.CredentialsPath, core.StorePath} {
		if code, body := sendWire(t, h2, "", http.MethodGet, p, nil); code != http.StatusOK {
			t.Errorf("GET %s while locked: %d %s", p, code, body)
		}
	}
	if _, err := os.Stat(e.kf.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Error("a locked passphrase store made a key file")
	}
	code, _ = sendWire(t, h2, "", http.MethodPost, core.StoreUnlockPath, core.UnlockRequest{Passphrase: core.NewSecretPayload(core.NewSecret("wrong"))})
	if code != http.StatusUnauthorized {
		t.Errorf("wrong passphrase: %d", code)
	}
	code, body = sendWire(t, h2, "", http.MethodPost, core.StoreUnlockPath, core.UnlockRequest{Passphrase: core.NewSecretPayload(core.NewSecret(pass))})
	if code != http.StatusOK {
		t.Fatalf("unlock: %d %s", code, body)
	}
	if got, err := s2.CredentialSecret(ctx, "anthropic-key"); err != nil || got.Reveal() != plantedCred {
		t.Fatalf("after unlock: %v", err)
	}
	noPlanted(t, "host log", e.log.Bytes(), pass, "wrong")
}

// TestCredentialsWritable: the writable route gives, before any secret is
// sent, the error a write would give, and changes nothing: no key file or
// directory is made and the store stays locked.
func TestCredentialsWritable(t *testing.T) {
	ctx := context.Background()
	e := newCredEnv(t)
	s, stop := e.start(t)
	h := s.Handler()
	get := func() (int, string) {
		code, body := sendWire(t, h, "", http.MethodGet, core.CredentialsWritablePath, nil)
		return code, string(body)
	}
	dir := filepath.Dir(e.kf.Path)
	if code, body := get(); code != http.StatusOK {
		t.Fatalf("empty store, no key file directory: %d %s", code, body)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("the check made the key file directory")
	}
	// The directory left by hand at 0775, as found on a gate machine.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o775); err != nil {
		t.Fatal(err)
	}
	if code, body := get(); code == http.StatusOK || !strings.Contains(body, "chmod go-rwx") {
		t.Errorf("key file directory 0775: %d %s", code, body)
	}
	if _, err := os.Stat(e.kf.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the check made a key file")
	}
	if st, _ := s.StoreStatus(ctx); !st.Locked {
		t.Error("the check unlocked the store")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if code, body := get(); code != http.StatusOK {
		t.Fatalf("key file directory 0700: %d %s", code, body)
	}
	if _, err := s.AddCredential(ctx, addReq("k", plantedCred), "gaia-host"); err != nil {
		t.Fatal(err)
	}
	if code, body := get(); code != http.StatusOK {
		t.Errorf("unlocked store: %d %s", code, body)
	}
	stop()

	// A store sealed with a key file that is gone.
	if err := os.Rename(e.kf.Path, e.kf.Path+".bak"); err != nil {
		t.Fatal(err)
	}
	s2, stop2 := e.start(t)
	h = s2.Handler()
	if code, body := get(); code != http.StatusServiceUnavailable {
		t.Errorf("key file gone: %d %s", code, body)
	}
	stop2()
	if err := os.Rename(e.kf.Path+".bak", e.kf.Path); err != nil {
		t.Fatal(err)
	}

	// A passphrase store after a restart: locked.
	s3, stop3 := e.start(t)
	if _, err := s3.SetPassphrase(ctx, core.NewSecret("pw")); err != nil {
		t.Fatal(err)
	}
	stop3()
	s4, _ := e.start(t)
	h = s4.Handler()
	if code, body := get(); code != http.StatusServiceUnavailable || !strings.Contains(body, "unlock") {
		t.Errorf("locked passphrase store: %d %s", code, body)
	}
}

// TestPassphraseOnFreshStore: a passphrase set before any credential seals
// the store under it, and no key file is ever made.
func TestPassphraseOnFreshStore(t *testing.T) {
	ctx := context.Background()
	e := newCredEnv(t)
	s, _ := e.start(t)
	st, err := s.SetPassphrase(ctx, core.NewSecret("pw"))
	if err != nil || st.KeyFileRemoved || st.Source != core.StoreSourcePassphrase {
		t.Fatalf("%+v %v", st, err)
	}
	if _, err := s.AddCredential(ctx, addReq("k", plantedCred), "gaia-host"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(e.kf.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Error("a passphrase store made a key file")
	}
	if _, err := s.Unlock(ctx, core.NewSecret("pw")); err != nil {
		t.Errorf("unlock an unlocked passphrase store: %v", err)
	}
}

// TestCredentialsOverTailnet: an enrolled node adds a credential and the
// event names it; a peer that is not a registered node is refused; the
// store's own routes are not on the tailnet.
func TestCredentialsOverTailnet(t *testing.T) {
	e := newCredEnv(t)
	s, _ := e.start(t)
	a, err := ParseAllowlist([]string{"tag:gaia"})
	if err != nil {
		t.Fatal(err)
	}
	s.opts.Allowlist = a
	h := s.TailnetHandler(fakeWhoIs{
		addrA: {NodeName: "node-a", Tags: []string{"tag:gaia"}, StableID: "nSTABLEA"},
		addrB: {NodeName: "node-b", Tags: []string{"tag:gaia"}, StableID: "nSTABLEB"},
	})
	if code, body := send(t, h, addrA, http.MethodPost, core.NodesPath, registerReq("node-a")); code != http.StatusOK {
		t.Fatalf("register: %d %s", code, body)
	}
	code, body := sendWire(t, h, addrA, http.MethodPost, core.CredentialsPath, addReq("anthropic-key", plantedCred))
	if code != http.StatusOK {
		t.Fatalf("add from node-a: %d %s", code, body)
	}
	noPlanted(t, "tailnet add response", body)
	if ev := events(t, s); len(ev) != 1 || ev[0].Machine != "node-a" {
		t.Errorf("events %+v, want one naming node-a", ev)
	}
	for _, w := range []struct{ method, path string }{
		{http.MethodGet, core.CredentialsPath},
		{http.MethodPost, core.CredentialsPath},
		{http.MethodDelete, core.CredentialPath("anthropic-key")},
	} {
		code, body := sendWire(t, h, addrB, w.method, w.path, addReq("x", "sk-b"))
		if code != http.StatusForbidden {
			t.Errorf("%s %s from an unregistered peer: %d %s", w.method, w.path, code, body)
		}
	}
	for _, p := range []string{core.StorePath, core.StoreUnlockPath, core.StorePassphrasePath} {
		if code, _ := sendWire(t, h, addrA, http.MethodPost, p, nil); code != http.StatusNotFound {
			t.Errorf("POST %s on the tailnet: %d, want 404", p, code)
		}
	}
	if l, _ := s.ListCredentials(context.Background()); len(l) != 1 {
		t.Errorf("credentials %v", l)
	}
	noPlanted(t, "host log", e.log.Bytes(), "sk-b")
}

// TestNoRouteReturnsSecret walks every route of both muxes with every
// method, a planted credential stored, and finds the value in no answer.
func TestNoRouteReturnsSecret(t *testing.T) {
	ctx := context.Background()
	e := newCredEnv(t)
	s, _ := e.start(t)
	a, _ := ParseAllowlist([]string{"tag:gaia"})
	s.opts.Allowlist = a
	tail := s.TailnetHandler(fakeWhoIs{addrA: {NodeName: "node-a", Tags: []string{"tag:gaia"}, StableID: "nSTABLEA"}})
	if code, body := send(t, tail, addrA, http.MethodPost, core.NodesPath, registerReq("node-a")); code != http.StatusOK {
		t.Fatalf("register: %d %s", code, body)
	}
	const name = "planted"
	if _, err := s.AddCredential(ctx, addReq(name, plantedCred), "gaia-host"); err != nil {
		t.Fatal(err)
	}
	var sid [16]byte
	sid[0] = 1
	subst := strings.NewReplacer("{name}", name, "{id}", core.NewSessionID(sid).String())
	bodies := []string{"", "{}", `{"name":"` + name + `"}`}
	methods := []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch}
	walk := func(mux *patternMux, h http.Handler, remote string, methods []string) int {
		n := 0
		for _, p := range mux.list {
			if _, rest, ok := strings.Cut(p, " "); ok {
				p = rest
			}
			path := subst.Replace(p)
			for _, m := range methods {
				for _, b := range bodies {
					req := httptest.NewRequest(m, path, strings.NewReader(b))
					req.RemoteAddr = remote
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, req)
					res := rec.Result()
					got, _ := io.ReadAll(res.Body)
					hdr, _ := json.Marshal(res.Header)
					noPlanted(t, m+" "+path, append(got, hdr...))
					n++
				}
			}
		}
		return n
	}
	sock := s.patterns(true)
	tn := s.patterns(false)
	if len(sock.list) < 10 || len(tn.list) < 10 {
		t.Fatalf("too few patterns: %v / %v", sock.list, tn.list)
	}
	n := walk(sock, s.Handler(), "", methods)
	n += walk(tn, tail, addrA, methods)
	// DELETE last, as it removes the credential.
	n += walk(tn, tail, addrA, []string{http.MethodDelete})
	if _, err := s.AddCredential(ctx, addReq(name, plantedCred), "gaia-host"); err != nil {
		t.Fatal(err)
	}
	n += walk(sock, s.Handler(), "", []string{http.MethodDelete})
	t.Logf("%d requests", n)
	noPlanted(t, "host log", e.log.Bytes())
}
