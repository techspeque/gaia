package creds

import (
	"context"
	"fmt"
	"slices"

	"github.com/techspeque/gaia/internal/core"
)

// Backend holds secrets under references (ADR-0007). The database keeps a
// credential's backend name and reference, never its secret.
//
// Put stores a new secret for credential id and returns the reference it
// is held under; a secret already held for id is a core.CodeConflict
// error. Get returns the secret under ref. Rotate replaces it. Delete
// removes it. A missing ref is a core.CodeNotFound error, and an empty
// secret is a core.CodeInvalidArgument error. A backend registers every
// value it accepts or returns with the redaction registrar it was given.
type Backend interface {
	Name() string
	Put(ctx context.Context, id core.CredentialID, s core.Secret) (ref string, err error)
	Get(ctx context.Context, ref string) (core.Secret, error)
	Rotate(ctx context.Context, ref string, s core.Secret) error
	Delete(ctx context.Context, ref string) error
}

// BuiltinName is the built-in encrypted store's backend name.
const BuiltinName = "builtin"

// Compiled lists the backends this binary compiles in (ADR-0007 rule 3).
// A later backend is an addition here and a new Backend implementation.
var Compiled = []string{BuiltinName}

// Registry finds a backend by the name a credential row records.
type Registry struct {
	byName map[string]Backend
}

// NewRegistry registers backends. A name not in Compiled, and a name
// given twice, are core.CodeInvalidArgument errors.
func NewRegistry(backends ...Backend) (*Registry, error) {
	r := &Registry{byName: map[string]Backend{}}
	for _, b := range backends {
		n := b.Name()
		if !slices.Contains(Compiled, n) {
			return nil, core.NewError(core.CodeInvalidArgument, fmt.Sprintf("backend %q is not compiled in", n))
		}
		if _, dup := r.byName[n]; dup {
			return nil, core.NewError(core.CodeInvalidArgument, fmt.Sprintf("backend %q registered twice", n))
		}
		r.byName[n] = b
	}
	return r, nil
}

// Lookup returns the backend named name, or a core.CodeNotFound error.
func (r *Registry) Lookup(name string) (Backend, error) {
	b, ok := r.byName[name]
	if !ok {
		return nil, &core.Error{
			Code:    core.CodeNotFound,
			Message: fmt.Sprintf("no backend %q", name),
			Details: map[string]string{"backend": name},
		}
	}
	return b, nil
}

// Names returns the registered backend names, sorted.
func (r *Registry) Names() []string {
	out := make([]string, 0, len(r.byName))
	for n := range r.byName {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}
