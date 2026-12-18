package client

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
)

// SystemAlert is one entry of the `systemAlerts` list on GET /api/status, the
// same list the web dashboard renders as its alert banners. It mirrors the
// identifying fields of dashboard.SystemAlert (src/pkg/dashboard/server.go).
type SystemAlert struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

// statusWithAlerts is GovernorStatus plus the top-level alert list. Embedding
// keeps the governor decode identical to Governor's; the server omits
// `systemAlerts` when there are none, so an absent key on a successful read
// means zero alerts.
type statusWithAlerts struct {
	GovernorStatus
	SystemAlerts []SystemAlert `json:"systemAlerts"`
}

// GovernorAndAlerts reads GET /api/status once and returns both the governor
// slice Governor returns and the current system alerts.
//
// One request rather than two, because both halves live in the same large
// document: a second /api/status read every tick would double the cost of the
// poll's heaviest call to learn nothing new. A failed read is an error for
// both halves; callers must treat the alert list as unknown in that case,
// never as empty.
func (c *Client) GovernorAndAlerts(ctx context.Context) (GovernorStatus, []SystemAlert, error) {
	var status statusWithAlerts
	if err := c.getJSON(ctx, "/api/status", &status); err != nil {
		return GovernorStatus{}, nil, err
	}
	alerts := status.SystemAlerts
	if alerts == nil {
		alerts = []SystemAlert{}
	}
	return status.GovernorStatus, alerts, nil
}

// VersionStatus is what the TUI header shows from GET /api/version.
type VersionStatus struct {
	// Running is the running build: the stamped release when the server
	// reports one, else the short commit. Empty when the server reported
	// neither.
	Running string

	// UpgradeAvailable is true only when the server itself says the hive is
	// behind its upgrade target. Absent or unparsable fields leave it false.
	UpgradeAvailable bool

	// UpgradeTarget is the short commit the server measured against, when it
	// named one. Only meaningful alongside UpgradeAvailable.
	UpgradeTarget string
}

// versionWire is the subset of the /api/version document the header reads.
// Behind is raw because the two servers disagree on its type: the Go spoke
// dashboard sends a boolean, the legacy Node dashboard a commit count.
type versionWire struct {
	Release       string          `json:"release"`
	Short         string          `json:"short"`
	Hash          string          `json:"hash"`
	Behind        json.RawMessage `json:"behind"`
	CommitsBehind *int            `json:"commitsBehind"`
	StableV4Short string          `json:"stableV4Short"`
	LatestShort   string          `json:"latestShort"`
	Target        struct {
		Short string `json:"short"`
	} `json:"target"`
}

// Version reads the running version and upgrade availability from
// GET /api/version, using the same rule as the web dashboard's version chip:
// an upgrade is available when `behind` is true (or a positive count) or
// `commitsBehind` is positive.
func (c *Client) Version(ctx context.Context) (VersionStatus, error) {
	var wire versionWire
	if err := c.getJSON(ctx, "/api/version", &wire); err != nil {
		return VersionStatus{}, err
	}
	var out VersionStatus
	if release := firstKnown(strings.TrimPrefix(strings.TrimSpace(wire.Release), "v")); release != "" && release != "unknown" {
		out.Running = "v" + release
	} else {
		out.Running = firstKnown(wire.Short, shortHash(wire.Hash))
	}
	out.UpgradeAvailable = behindReported(wire.Behind) || (wire.CommitsBehind != nil && *wire.CommitsBehind > 0)
	if out.UpgradeAvailable {
		out.UpgradeTarget = firstKnown(wire.Target.Short, wire.StableV4Short, wire.LatestShort)
	}
	return out, nil
}

// behindReported interprets the `behind` field in either of its wire forms.
func behindReported(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return false
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b
	}
	var n float64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n > 0
	}
	return false
}

// firstKnown returns the first value that is not empty and not the legacy
// dashboard's "?" placeholder.
func firstKnown(values ...string) string {
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v != "" && v != "?" {
			return v
		}
	}
	return ""
}

func shortHash(hash string) string {
	hash = strings.TrimSpace(hash)
	if len(hash) > 7 {
		return hash[:7]
	}
	return hash
}
