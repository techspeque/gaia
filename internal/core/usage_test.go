package core

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

const usageFixture = "../../testdata/contract/gaia/api-v1/usage.json"

// TestUsageFixture: the recorded `gaia usage -o json` matches the type byte
// for byte; credentials are ordered by name, models by name, and none
// carries anything but metadata.
func TestUsageFixture(t *testing.T) {
	var u UsageResponse
	want := decodeFixture(t, usageFixture, &u)
	if got := encodeLikeCLI(t, u); got != string(want) {
		t.Errorf("re-encoded differs\ngot:\n%s\nwant:\n%s", got, want)
	}
	if u.Since == nil || !u.Since.Before(u.Until) {
		t.Errorf("window %v to %v", u.Since, u.Until)
	}
	names := []string{}
	removed, subs, keys := 0, 0, 0
	for _, c := range u.Credentials {
		names = append(names, c.Credential)
		if _, err := ParseCredentialID(c.CredentialID.String()); err != nil || c.Credential == "" || c.Provider == "" || c.Models == nil {
			t.Errorf("credential %+v", c)
		}
		if !slices.IsSortedFunc(c.Models, func(a, b ModelUsage) int { return strings.Compare(a.Model, b.Model) }) {
			t.Errorf("%s: models not by name", c.Credential)
		}
		switch {
		case c.Removed:
			removed++
		case c.Kind == KindSubscription:
			subs++
		case c.Kind == KindAPIKey:
			keys++
		}
	}
	if !slices.IsSorted(names) || removed == 0 || subs < 2 || keys == 0 {
		t.Errorf("fixture covers %v: %d removed, %d subscriptions, %d API keys", names, removed, subs, keys)
	}
	if strings.Contains(string(want), "backend") {
		t.Error("the usage fixture names a backend")
	}
}

func TestParseUsageSince(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"90m": 90 * time.Minute, "36h": 36 * time.Hour, "1h30m": 90 * time.Minute, "7d": 7 * 24 * time.Hour, "1d": 24 * time.Hour,
	} {
		if got, err := ParseUsageSince(in); err != nil || got != want {
			t.Errorf("%q: %v %v, want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0", "0s", "-1h", "0d", "-2d", "d", "1.5d", "7days", "1w", "abc", "99999999999d"} {
		_, err := ParseUsageSince(in)
		if !errors.Is(err, NewError(CodeInvalidArgument, "")) {
			t.Errorf("%q: %v, want invalid_argument", in, err)
		}
	}
}
