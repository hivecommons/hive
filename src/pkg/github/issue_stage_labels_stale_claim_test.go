package github

import (
	"bytes"
	"log/slog"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/issueclaim"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// stageLedgerFake is a one-claim issue-claim ledger: it reports a live claim
// while live is set and nothing otherwise.
type stageLedgerFake struct {
	live   bool
	holder string
	now    time.Time
}

func (f *stageLedgerFake) lookup(string, int) (issueclaim.Claim, bool) {
	if !f.live {
		return issueclaim.Claim{}, false
	}
	return issueclaim.Claim{
		Identity:  f.holder,
		StartedAt: f.now,
		ExpiresAt: f.now.Add(time.Hour),
		Source:    issueclaim.SourceLease,
	}, true
}

func staleClaimInput(labels []string) IssueStageInput {
	return IssueStageInput{
		Repo:      "hivecommons/hive",
		Number:    25178,
		Labels:    labels,
		ClaimedBy: "clubanderson",
		ClaimKind: "human",
		Bucket:    workBucketClaimed,
	}
}

// An issue at stage/020-claimed with no live claim in the ledger is re-derived
// to 010-actionable exactly once and does not thrash: the next cycle derives
// the same 010 and plans no write.
func TestStaleClaimStage_FallsBackToActionableOnce(t *testing.T) {
	resetStaleClaimStageReports()
	now := time.Date(2026, 12, 18, 22, 0, 0, 0, time.UTC)
	ledger := &stageLedgerFake{live: false, now: now}
	c := &Client{}
	c.SetIssueClaimLedger(ledger.lookup)
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	in := staleClaimInput([]string{"stage/020-claimed"})
	if fell := c.fallBackStaleClaimStage(&in, now, logger); !fell {
		t.Fatal("a claim stage with no live ledger claim must fall back")
	}
	if in.ClaimedBy != "" || in.ClaimKind != "" || in.Bucket != "" {
		t.Fatalf("claim fields survived the fallback: %+v", in)
	}
	derived := issueStageDecision(in, nil).Stage
	if derived != stagelabels.Actionable {
		t.Fatalf("derived stage = %s, want %s", derived, stagelabels.Actionable)
	}
	add, remove := stagelabels.Plan(in.Labels, stagelabels.Desired{Stage: derived})
	if len(add) != 1 || add[0] != "stage/010-actionable" {
		t.Fatalf("add = %v, want [stage/010-actionable]", add)
	}
	if len(remove) != 1 || remove[0] != "stage/020-claimed" {
		t.Fatalf("remove = %v, want [stage/020-claimed]", remove)
	}

	// Next cycle: the issue now wears 010 and derives 010 again. Nothing is
	// planned, so the label never flips back to 020 (no thrash).
	next := staleClaimInput([]string{"stage/010-actionable"})
	if fell := c.fallBackStaleClaimStage(&next, now, logger); !fell {
		t.Fatal("the next cycle must still ignore the ledger-less claim")
	}
	derivedNext := issueStageDecision(next, nil).Stage
	if derivedNext != stagelabels.Actionable {
		t.Fatalf("next derivation = %s, want %s", derivedNext, stagelabels.Actionable)
	}
	if add, remove := stagelabels.Plan(next.Labels, stagelabels.Desired{Stage: derivedNext}); len(add)+len(remove) != 0 {
		t.Fatalf("second cycle planned a write (add=%v remove=%v); the fallback must be idempotent", add, remove)
	}
	// The fall-back is reported once, not once per cycle.
	if n := bytes.Count(buf.Bytes(), []byte("25178")); n != 1 {
		t.Fatalf("stale claim stage logged %d times, want once: %s", n, buf.String())
	}
}

// An issue at stage/020 whose claim the live ledger DOES hold is untouched.
func TestStaleClaimStage_LiveLedgerClaimUntouched(t *testing.T) {
	resetStaleClaimStageReports()
	now := time.Date(2026, 12, 18, 22, 0, 0, 0, time.UTC)
	ledger := &stageLedgerFake{live: true, holder: "clubanderson", now: now}
	c := &Client{}
	c.SetIssueClaimLedger(ledger.lookup)
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	in := staleClaimInput([]string{"stage/020-claimed"})
	if fell := c.fallBackStaleClaimStage(&in, now, logger); fell {
		t.Fatal("a claim the live ledger holds must not fall back")
	}
	if in.ClaimedBy != "clubanderson" || in.ClaimKind != "human" {
		t.Fatalf("live claim fields were disturbed: %+v", in)
	}
	if derived := issueStageDecision(in, nil).Stage; derived != stagelabels.Claimed {
		t.Fatalf("derived stage = %s, want %s", derived, stagelabels.Claimed)
	}
	if add, remove := stagelabels.Plan(in.Labels, stagelabels.Desired{Stage: stagelabels.Claimed}); len(add)+len(remove) != 0 {
		t.Fatalf("live claim planned a write (add=%v remove=%v), want none", add, remove)
	}
	if buf.Len() != 0 {
		t.Fatalf("live claim logged: %s", buf.String())
	}
}

// A hive without a claim ledger cannot tell "no claim" from "not recorded", so
// the reconciler does nothing: claims-off hives stage exactly as before.
func TestStaleClaimStage_NoLedgerLeavesClaimAlone(t *testing.T) {
	resetStaleClaimStageReports()
	now := time.Date(2026, 12, 18, 22, 0, 0, 0, time.UTC)
	c := &Client{}
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	in := staleClaimInput([]string{"stage/020-claimed"})
	if fell := c.fallBackStaleClaimStage(&in, now, logger); fell {
		t.Fatal("without a ledger the reconciler must not fall back")
	}
	if derived := issueStageDecision(in, nil).Stage; derived != stagelabels.Claimed {
		t.Fatalf("derived stage = %s, want %s", derived, stagelabels.Claimed)
	}
}
