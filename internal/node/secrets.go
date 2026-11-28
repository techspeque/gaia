package node

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/techspeque/gaia/internal/core"
)

// maxSecretBody bounds a credential write a node passes to the host: the
// host's own bound on a request body.
const maxSecretBody = 64 << 10

// secretFields are the body fields that carry a secret in a credential or
// store write (core.AddCredentialRequest, core.RotateCredentialRequest,
// core.UnlockRequest, core.SetPassphraseRequest).
var secretFields = []string{"secret", "passphrase"}

// RegisterSecrets wraps next, the forwarder to the host. A POST under
// /api/v1/credentials or /api/v1/store is a write that may carry a secret
// from a CLI on this machine: its body is read (at most 64 KiB; a larger
// one is refused), every secret field is registered with reg, and the same
// bytes go on to next. The body is held only for the request; nothing is
// logged or written. Any other request passes untouched.
func RegisterSecrets(reg core.SecretRegistrar, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !carriesSecret(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxSecretBody+1))
		_ = r.Body.Close()
		if err != nil {
			writeError(w, http.StatusBadRequest, core.NewError(core.CodeInvalidArgument, "the request body could not be read"))
			return
		}
		if len(body) > maxSecretBody {
			writeError(w, http.StatusRequestEntityTooLarge, core.NewError(core.CodeInvalidArgument, "the request body is too large"))
			return
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(body, &fields) == nil {
			for _, f := range secretFields {
				var v string
				if raw, ok := fields[f]; ok && json.Unmarshal(raw, &v) == nil {
					reg.Register(core.NewSecret(v))
				}
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		next.ServeHTTP(w, r)
	})
}

func carriesSecret(path string) bool {
	for _, p := range []string{core.CredentialsPath, core.StorePath} {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}
