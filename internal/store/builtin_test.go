package store

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/techspeque/gaia/internal/core"
)

func isCode(err error, code core.ErrorCode) bool {
	return errors.Is(err, core.NewError(code, ""))
}

func TestBuiltinEnvelope(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t, stateDir(t))
	if _, err := s.BuiltinEnvelope(ctx); !isCode(err, core.CodeNotFound) {
		t.Fatalf("empty: %v, want not_found", err)
	}
	if err := s.ReplaceBuiltinEnvelope(ctx, []byte(`{"v":1}`)); !isCode(err, core.CodeNotFound) {
		t.Fatalf("replace with none: %v, want not_found", err)
	}
	if err := s.CreateBuiltinEnvelope(ctx, []byte(`{"v":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateBuiltinEnvelope(ctx, []byte(`{"v":2}`)); !isCode(err, core.CodeConflict) {
		t.Fatalf("second create: %v, want conflict", err)
	}
	if got, err := s.BuiltinEnvelope(ctx); err != nil || string(got) != `{"v":1}` {
		t.Fatalf("got %s, %v; conflict must keep the first", got, err)
	}
	if err := s.ReplaceBuiltinEnvelope(ctx, []byte(`{"v":3}`)); err != nil {
		t.Fatal(err)
	}
	if got, err := s.BuiltinEnvelope(ctx); err != nil || string(got) != `{"v":3}` {
		t.Fatalf("after replace %s, %v", got, err)
	}
}

func TestBuiltinSealed(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t, stateDir(t))
	ref := credID(1).String()
	if _, err := s.BuiltinSealed(ctx, ref); !isCode(err, core.CodeNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if err := s.UpdateBuiltinSealed(ctx, ref, []byte{1}); !isCode(err, core.CodeNotFound) {
		t.Fatalf("update missing: %v", err)
	}
	if err := s.DeleteBuiltinSealed(ctx, ref); !isCode(err, core.CodeNotFound) {
		t.Fatalf("delete missing: %v", err)
	}
	if err := s.CreateBuiltinSealed(ctx, ref, nil); !isCode(err, core.CodeInvalidArgument) {
		t.Fatalf("empty sealed: %v", err)
	}
	if err := s.CreateBuiltinSealed(ctx, "", []byte{1}); !isCode(err, core.CodeInvalidArgument) {
		t.Fatalf("empty ref: %v", err)
	}
	if err := s.CreateBuiltinSealed(ctx, ref, []byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateBuiltinSealed(ctx, ref, []byte{9}); !isCode(err, core.CodeConflict) {
		t.Fatalf("duplicate: %v", err)
	}
	if got, err := s.BuiltinSealed(ctx, ref); err != nil || !bytes.Equal(got, []byte{1, 2, 3}) {
		t.Fatalf("got %v, %v", got, err)
	}
	if err := s.UpdateBuiltinSealed(ctx, ref, []byte{4, 5}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.BuiltinSealed(ctx, ref); err != nil || !bytes.Equal(got, []byte{4, 5}) {
		t.Fatalf("after update %v, %v", got, err)
	}
	if err := s.DeleteBuiltinSealed(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BuiltinSealed(ctx, ref); !isCode(err, core.CodeNotFound) {
		t.Fatalf("after delete: %v", err)
	}
}
