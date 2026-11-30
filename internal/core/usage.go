package core

import (
	"strconv"
	"strings"
	"time"
)

// UsagePath reports usage per credential and model (GET UsageResponse). A
// query parameter UsageSinceParam narrows it to a window ending now.
const UsagePath = APIPrefix + "/usage"

// UsageSinceParam is the query parameter of UsagePath that takes the
// window's length, in the form ParseUsageSince reads.
const UsageSinceParam = "since"

// ParseUsageSince reads the length of a usage window: a Go duration
// ("90m", "36h") or a whole number of days ("7d"). It must be positive.
// Anything else is CodeInvalidArgument.
func ParseUsageSince(s string) (time.Duration, error) {
	bad := &Error{Code: CodeInvalidArgument,
		Message: "invalid --since " + quote(s) + ": want a positive duration such as 90m, 36h or 7d"}
	var d time.Duration
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.ParseInt(days, 10, 64)
		if err != nil || n <= 0 || n > int64(1<<62/(24*time.Hour)) {
			return 0, bad
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(s); err != nil {
			return 0, bad
		}
	}
	if d <= 0 {
		return 0, bad
	}
	return d, nil
}

// UsageResponse is the body of GET UsagePath and the shape of `gaia usage
// -o json` (testdata/contract/gaia/api-v1/usage.json): the usage of every
// credential with usage in the window from Since (nil: from the first
// record) to Until, ordered by credential name, then id.
type UsageResponse struct {
	Since       *time.Time        `json:"since"`
	Until       time.Time         `json:"until"`
	Credentials []CredentialUsage `json:"credentials"`
}

// CredentialUsage is one credential's usage in the window. Credential is
// its name; for a removed credential (Removed), the name it last had, and
// Kind is "" when that is unknown. Sessions counts the sessions lent it in
// the window and RunningSeconds their running time within it, a session
// still running counted up to Until: this is a subscription's usage, which
// Gaia never sees the traffic of (ADR-0003). Models are the API-key
// requests the proxy forwarded for it, by model name.
type CredentialUsage struct {
	CredentialID   CredentialID   `json:"credential_id"`
	Credential     string         `json:"credential"`
	Kind           CredentialKind `json:"kind"`
	Provider       string         `json:"provider"`
	Removed        bool           `json:"removed"`
	Sessions       int64          `json:"sessions"`
	RunningSeconds int64          `json:"running_seconds"`
	Models         []ModelUsage   `json:"models"`
}

// ModelUsage is the requests of one credential for one model ("" when the
// responses named none): how many, the sum of the token counts that were
// known, and how many had unknown counts.
type ModelUsage struct {
	Model           string `json:"model"`
	Requests        int64  `json:"requests"`
	TokensIn        int64  `json:"tokens_in"`
	TokensOut       int64  `json:"tokens_out"`
	UnknownRequests int64  `json:"unknown_requests"`
}
