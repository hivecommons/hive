package main

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
)

// TestClaimEscalationSkipsClaimsWhosePRWasBlocked runs the 2026-12-25
// sequence through the gate: two replicas finish the fix, both pull requests
// are refused while another open one edits the same files, and the issue must
// stay on offer. Claims with nothing to show still escalate.
func TestClaimEscalationSkipsClaimsWhosePRWasBlocked(t *testing.T) {
	f := newEscalationFixture(t)
	for _, agent := range []string{"scanner-2", "scanner-4"} {
		res, err := f.ledger.Claim(claims.Request{Repo: "myorg/repo", Issue: 10512, Holder: agent, HolderID: agent, Kind: claims.KindAgent})
		if err != nil || res.Outcome != claims.OutcomeClaimed {
			t.Fatalf("claim by %s: outcome=%s err=%v", agent, res.Outcome, err)
		}
		recordPRBlocked(f.ledger, "myorg", agent, "repo", 1093, []int{10512}, nil)
		f.now = f.now.Add(claims.DefaultAgentTTL + 7*time.Minute)
	}
	if holder, held := f.lookup(); held || len(f.escalated) != 0 {
		t.Fatalf("held=%v (%q) escalations=%d, want the issue on offer: only another open pull request was in the way", held, holder, len(f.escalated))
	}

	f.kickClaim("scanner-2")
	f.kickClaim("scanner-4")
	if _, held := f.lookup(); !held || len(f.escalated) != 1 {
		t.Fatalf("held=%v escalations=%d, want two claims with nothing to show escalated", held, len(f.escalated))
	}
}
