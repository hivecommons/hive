package dashboard

import (
	"encoding/json"
	"testing"
)

// hivecommons/hive#25839: the relay's process start time must survive the
// hub's capability sanitizer, so relay_connected can record it.
func TestContributorCapabilities_RelayStartedAtSurvivesSanitize(t *testing.T) {
	var caps ContributorCapabilities
	if err := json.Unmarshal([]byte(`{"relay_started_at":"2026-12-21T16:54:11.000Z"}`), &caps); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got := caps.Sanitized().RelayStartedAt
	if got != "2026-12-21T16:54:11.000Z" {
		t.Fatalf("Sanitized().RelayStartedAt = %q, want %q", got, "2026-12-21T16:54:11.000Z")
	}
}
