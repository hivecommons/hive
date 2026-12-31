package issueclaim

import (
	"strings"
	"testing"
	"time"
)

func TestContributorMarkerRoundTrip(t *testing.T) {
	exp := time.Date(2026, 12, 31, 20, 0, 0, 0, time.FixedZone("x", 3600))
	body := "🔒 claimed\n" + ContributorMarker("hanthor/muse", exp)
	if !strings.HasPrefix(ContributorMarker("hanthor/muse", exp), ContributorMarkerPrefix+" ") {
		t.Fatalf("marker %q does not open with %q", ContributorMarker("hanthor/muse", exp), ContributorMarkerPrefix)
	}
	agent, got, ok := ParseContributorMarker(body)
	if !ok || agent != "hanthor/muse" || !got.Equal(exp) || got.Location() != time.UTC {
		t.Fatalf("ParseContributorMarker = %q %v %v", agent, got, ok)
	}
}

// TestParseContributorMarkerRejectsMalformed: one parser for the writer and
// every reader, so a marker one side rejects no side counts as live
// (hivecommons/hive#29271).
func TestParseContributorMarkerRejectsMalformed(t *testing.T) {
	for _, bad := range []string{
		"",
		"<!-- contributor-claim: -->",
		"<!-- contributor-claim: hanthor/muse -->",
		"<!-- contributor-claim: han thor:2026-12-19T01:00:00Z -->",
		"<!-- contributor-claim: hanthor/muse:yesterday -->",
		"<!-- contributor-claim: hanthor/muse:2026-12-19T01:00:00Z",
		"<!-- contributor-claim: hanthor:2026-12-19T01:00:00Z -->",
		"<!-- contributor-claim: han/thor/muse:2026-12-19T01:00:00Z -->",
		"<!-- contributor-claim: " + strings.Repeat("a", 60) + "/" + strings.Repeat("b", 60) + ":2026-12-19T01:00:00Z -->",
	} {
		if _, _, ok := ParseContributorMarker(bad); ok {
			t.Errorf("ParseContributorMarker(%q) parsed, want rejected", bad)
		}
	}
}

func TestValidContributorAgentID(t *testing.T) {
	for id, want := range map[string]bool{
		"sponsor/muse":  true,
		"a.b_c-d/e1":    true,
		"sponsor":       false,
		"sponsor/":      false,
		"/muse":         false,
		"a/b/c":         false,
		"spon sor/muse": false,
		"sponsor/mu:se": false,
		"sponsor/-->":   false,
		"-sponsor/muse": false,
		strings.Repeat("a", MaxContributorAgentIDLen) + "/b": false,
	} {
		if got := ValidContributorAgentID(id); got != want {
			t.Errorf("ValidContributorAgentID(%q) = %v, want %v", id, got, want)
		}
	}
}
