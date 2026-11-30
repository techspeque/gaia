package store

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/techspeque/gaia/internal/core"
)

func count(v int64) *int64 { return &v }

// TestUsageTotals: events are totalled per credential, provider and model;
// a NULL count is unknown and not summed; since narrows the window.
func TestUsageTotals(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t, stateDir(t))
	if l, err := s.UsageTotals(ctx, time.Time{}); err != nil || l == nil || len(l) != 0 {
		t.Fatalf("empty: %v %v", l, err)
	}
	evs := []UsageEvent{
		{SessionID: sessionID(1), CredentialID: credID(1), Provider: "anthropic", Model: "m1", TokensIn: count(10), TokensOut: count(2), At: t0},
		{SessionID: sessionID(1), CredentialID: credID(1), Provider: "anthropic", Model: "m1", TokensIn: count(5), TokensOut: count(1), At: t0.Add(time.Hour)},
		{SessionID: sessionID(2), CredentialID: credID(1), Provider: "anthropic", Model: "m1", At: t0.Add(2 * time.Hour)},
		{SessionID: sessionID(2), CredentialID: credID(1), Provider: "anthropic", Model: "m2", TokensIn: count(7), At: t0.Add(2 * time.Hour)},
		{SessionID: sessionID(3), CredentialID: credID(2), Provider: "openai", Model: "", At: t0.Add(3 * time.Hour)},
	}
	for _, e := range evs {
		if err := s.CreateUsageEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.UsageTotals(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	want := []UsageTotal{
		{CredentialID: credID(1), Provider: "anthropic", Model: "m1", Requests: 3, TokensIn: 15, TokensOut: 3, UnknownRequests: 1},
		{CredentialID: credID(1), Provider: "anthropic", Model: "m2", Requests: 1, TokensIn: 7, TokensOut: 0, UnknownRequests: 1},
		{CredentialID: credID(2), Provider: "openai", Model: "", Requests: 1, UnknownRequests: 1},
	}
	if credID(2).String() < credID(1).String() {
		want = append(want[2:], want[:2]...)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	got, err = s.UsageTotals(ctx, t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var m1 UsageTotal
	for _, u := range got {
		if u.Model == "m1" {
			m1 = u
		}
	}
	if len(got) != 3 || m1.Requests != 2 || m1.TokensIn != 5 || m1.UnknownRequests != 1 {
		t.Errorf("since: %+v", got)
	}
	if got, _ := s.UsageTotals(ctx, t0.Add(4*time.Hour)); len(got) != 0 {
		t.Errorf("after every event: %+v", got)
	}
}

// TestUsageEventRefused: an event lacking what names it, or with a
// negative count, is refused and nothing is written.
func TestUsageEventRefused(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t, stateDir(t))
	ok := UsageEvent{SessionID: sessionID(1), CredentialID: credID(1), Provider: "anthropic", At: t0}
	for name, mut := range map[string]func(*UsageEvent){
		"no session":    func(e *UsageEvent) { e.SessionID = core.SessionID{} },
		"no credential": func(e *UsageEvent) { e.CredentialID = core.CredentialID{} },
		"no provider":   func(e *UsageEvent) { e.Provider = "" },
		"no time":       func(e *UsageEvent) { e.At = time.Time{} },
		"negative in":   func(e *UsageEvent) { e.TokensIn = count(-1) },
		"negative out":  func(e *UsageEvent) { e.TokensOut = count(-1) },
	} {
		t.Run(name, func(t *testing.T) {
			e := ok
			mut(&e)
			wantCode(t, s.CreateUsageEvent(ctx, e), core.CodeInvalidArgument)
		})
	}
	if got, _ := s.UsageTotals(ctx, time.Time{}); len(got) != 0 {
		t.Errorf("refused events written: %+v", got)
	}
}
