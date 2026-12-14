package collect

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/tokens"
)

// wireOnlyFixture is the shape the ADR-0027 P2 collector produces for a hive
// with one transcript agent and one wire-only agent: the wire agent's synthetic
// session carries measure_source=wire and a per-request timeline. Its usage sits
// between two of its own audited repo events and inside one of its launches, so
// any join that treated it as a transcript would place it on a repo or PR.
func wireOnlyFixture(base time.Time) (transcript, wire tokens.SessionSummary) {
	transcript = rcSession("s1", "scanner",
		rcUsage(rcTime(base, 5), 100, 10),  // leading -> unattributed
		rcUsage(rcTime(base, 15), 200, 20), // closed by repo-b@20
	)
	wire = rcSession("wire:bare:copilot:gpt-5", "bare",
		tokens.UsageEvent{TimestampMs: rcTime(base, 15).UnixMilli(), Model: "gpt-5", MeasureSource: string(tokens.MeasureSourceWire), Input: 700, Output: 70},
		tokens.UsageEvent{TimestampMs: rcTime(base, 16).UnixMilli(), Model: "gpt-5", MeasureSource: string(tokens.MeasureSourceWire), Input: 300, Output: 30},
	)
	wire.Backend = tokens.BackendCopilot
	wire.Model = "gpt-5"
	wire.MeasureSource = string(tokens.MeasureSourceWire)
	wire.BillingBasis = string(tokens.BillingBasisUnknown)
	return transcript, wire
}

func repoEntryAgents(entries []RepoCostEntry) map[string]bool {
	seen := map[string]bool{}
	for _, e := range entries {
		for _, a := range e.Agents {
			seen[a] = true
		}
	}
	return seen
}

// TestRepoCostWireOnlyBucket: a wire-only agent's usage is in the total and in
// wire_only, and in neither a repo row nor unattributed; the transcript agent's
// attribution is exactly what it is without the wire agent (#21095).
func TestRepoCostWireOnlyBucket(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	base := now.Add(-24 * time.Hour)
	transcript, wire := wireOnlyFixture(base)
	entries := []AuditEntry{
		rcEvent(rcTime(base, 10), "scanner", "org/repo-a"),
		rcEvent(rcTime(base, 20), "scanner", "org/repo-b"),
		rcEvent(rcTime(base, 10), "bare", "org/repo-a"),
		rcEvent(rcTime(base, 20), "bare", "org/repo-b"),
	}

	baseline := ComputeRepoCost(&tokens.AggregateSummary{Sessions: []tokens.SessionSummary{transcript}}, entries, now)
	resp := ComputeRepoCost(&tokens.AggregateSummary{Sessions: []tokens.SessionSummary{transcript, wire}}, entries, now)

	if resp.WireOnly.Repo != RepoCostBucketWireOnly {
		t.Fatalf("wire_only bucket name = %q", resp.WireOnly.Repo)
	}
	if resp.WireOnly.Tokens != wire.TotalTokens {
		t.Fatalf("wire_only tokens = %d, want the wire agent's %d", resp.WireOnly.Tokens, wire.TotalTokens)
	}
	if resp.WireOnly.USD == nil || *resp.WireOnly.USD <= 0 {
		t.Fatalf("wire_only must carry a real dollar figure, got %v", resp.WireOnly.USD)
	}
	if !reflect.DeepEqual(resp.WireOnly.Agents, []string{"bare"}) {
		t.Fatalf("wire_only agents = %v, want [bare]", resp.WireOnly.Agents)
	}
	if repoEntryAgents(resp.ByRepo)["bare"] {
		t.Fatalf("wire-only agent placed on a repo row: %+v", resp.ByRepo)
	}
	if slices.Contains(resp.Unattributed.Agents, "bare") {
		t.Fatalf("wire-only agent dumped into unattributed: %+v", resp.Unattributed)
	}
	if resp.TotalTokens != transcript.TotalTokens+wire.TotalTokens {
		t.Fatalf("TotalTokens = %d, want %d", resp.TotalTokens, transcript.TotalTokens+wire.TotalTokens)
	}
	var sum int64
	for _, e := range resp.ByRepo {
		sum += e.Tokens
	}
	sum += resp.Unattributed.Tokens + resp.BackendUnsupported.Tokens + resp.WireOnly.Tokens
	if sum != resp.TotalTokens {
		t.Fatalf("partition broken: Σ buckets = %d, total = %d", sum, resp.TotalTokens)
	}

	// The transcript agent is untouched by the wire agent's presence.
	if !reflect.DeepEqual(resp.ByRepo, baseline.ByRepo) {
		t.Fatalf("by_repo changed by a wire-only agent:\n got %+v\nwant %+v", resp.ByRepo, baseline.ByRepo)
	}
	if !reflect.DeepEqual(resp.Unattributed, baseline.Unattributed) || resp.AttributedTokens != baseline.AttributedTokens {
		t.Fatalf("transcript attribution changed by a wire-only agent")
	}
	if baseline.WireOnly.Tokens != 0 || baseline.WireOnly.USD != nil {
		t.Fatalf("transcript-only hive must report an empty wire_only bucket (usd null), got %+v", baseline.WireOnly)
	}
}

// TestLaunchCostWireOnlyBucket: the work-item (issue/PR) join never places
// wire-only usage on a launch or a PR ref (#21095).
func TestLaunchCostWireOnlyBucket(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	base := now.Add(-12 * time.Hour)
	transcript, wire := wireOnlyFixture(base)
	launches := []tokens.LaunchRecord{
		lcLaunch("scanner", "review-review", rcTime(base, 10), tokens.PRLaunchRef("o/r", 9, "abc")),
		lcLaunch("bare", "review-review", rcTime(base, 10), tokens.PRLaunchRef("o/r", 7, "def")),
	}

	baseline := ComputeLaunchCost(&tokens.AggregateSummary{Sessions: []tokens.SessionSummary{transcript}}, launches, now)
	resp := ComputeLaunchCost(&tokens.AggregateSummary{Sessions: []tokens.SessionSummary{transcript, wire}}, launches, now)

	if resp.WireOnly.Tokens != wire.TotalTokens {
		t.Fatalf("wire_only tokens = %d, want %d", resp.WireOnly.Tokens, wire.TotalTokens)
	}
	for _, l := range resp.ByLaunch {
		if l.Agent == "bare" {
			t.Fatalf("wire-only usage owned by a launch: %+v", l)
		}
	}
	for _, r := range resp.ByRef {
		if r.Ref == "o/r#7" && (r.ShareTokens != 0 || r.LaunchTokens != 0 || r.LaunchUSD != nil) {
			t.Fatalf("wire-only usage attributed to PR ref: %+v", r)
		}
	}
	if slices.Contains(resp.Unattributed.Agents, "bare") {
		t.Fatalf("wire-only agent dumped into unattributed: %+v", resp.Unattributed)
	}
	if resp.TotalTokens != transcript.TotalTokens+wire.TotalTokens ||
		resp.AttributedTokens+resp.Unattributed.Tokens+resp.BackendUnsupported.Tokens+resp.WireOnly.Tokens != resp.TotalTokens {
		t.Fatalf("partition broken: %+v", resp)
	}
	if !reflect.DeepEqual(resp.ByLaunch, baseline.ByLaunch) || !reflect.DeepEqual(resp.ByRef, baseline.ByRef) {
		t.Fatalf("transcript launch attribution changed by a wire-only agent")
	}
}
