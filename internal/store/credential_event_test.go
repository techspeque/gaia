package store

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

func TestCredentialEvents(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t, stateDir(t))
	if l, err := s.ListCredentialEvents(ctx); err != nil || len(l) != 0 || l == nil {
		t.Fatalf("empty: %v, %v", l, err)
	}
	want := []CredentialEvent{
		{CredentialID: credID(1), CredentialName: "claude-a", Action: core.CredentialAdded, Machine: "gaia-host", At: t0},
		{CredentialID: credID(1), CredentialName: "claude-a", Action: core.CredentialRotated, Machine: "gaia-node", At: t0.Add(time.Second)},
		{CredentialID: credID(1), CredentialName: "claude-a", Action: core.CredentialRemoved, Machine: "gaia-host", At: t0.Add(2 * time.Second)},
	}
	// Written out of order: the list is by time.
	for _, i := range []int{2, 0, 1} {
		if err := s.CreateCredentialEvent(ctx, want[i]); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ListCredentialEvents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}

	bad := []CredentialEvent{
		{CredentialID: credID(1), CredentialName: "x", Action: "read", Machine: "m", At: t0},
		{CredentialName: "x", Action: core.CredentialAdded, Machine: "m", At: t0},
		{CredentialID: credID(1), Action: core.CredentialAdded, Machine: "m", At: t0},
		{CredentialID: credID(1), CredentialName: "x", Action: core.CredentialAdded, At: t0},
		{CredentialID: credID(1), CredentialName: "x", Action: core.CredentialAdded, Machine: "m"},
	}
	for i, e := range bad {
		if err := s.CreateCredentialEvent(ctx, e); !isCode(err, core.CodeInvalidArgument) {
			t.Errorf("bad[%d]: %v, want invalid_argument", i, err)
		}
	}
}
