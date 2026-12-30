package dashboard

import (
	"strings"
	"testing"

	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A PR at 085 under merge-refused:review-required waits on an approving
// review on GitHub, and the hive merges or queues it itself once GitHub's
// rule is met (the refusal re-arms when the review decision changes). The
// popover must not say the hive never merges it or that a maintainer
// merges it after approval. The other lane rules keep that wording.
func TestDecisionForPRReviewRefusedSaysTheHiveMergesAfterApproval(t *testing.T) {
	it := StageTrackerItem{Repo: "acme/widgets", Number: 1745, Kind: "pr", Stage: trackerNumberNeedsDecision, Head: "0123456789ab", Reason: stageengineprstage.AutoMergeReasonMergeRefusedReview}
	d := decisionForPR(it, nil, "", false)
	if d == nil {
		t.Fatal("no decision for a refused merge at 085")
	}
	for _, text := range []string{d.Question, d.Blocker} {
		if strings.Contains(text, "never merges this by itself") || strings.Contains(text, "a maintainer merges") {
			t.Fatalf("refused merge reads as a lane rule a maintainer merges past: %q", text)
		}
	}
	if !strings.Contains(d.Question, "approving review from someone with write access") || !strings.Contains(d.Question, "the hive merges it on its next pass") {
		t.Fatalf("question = %q", d.Question)
	}
	if !strings.Contains(d.Blocker, "the hive merges or queues it on its next pass") || !strings.Contains(d.Blocker, "every 30 minutes") {
		t.Fatalf("blocker = %q", d.Blocker)
	}
	if d.BlockerReason != stageengineprstage.AutoMergeReasonMergeRefusedReview {
		t.Fatalf("blocker reason = %q", d.BlockerReason)
	}

	// An approval GitHub still counts short of its rule: same wording.
	it.Reason = stageengineprstage.AutoMergeReasonMergeRefusedReview + stagelabels.HumanApprovedReasonSuffix + "carol"
	if d := decisionForPR(it, nil, "", false); d == nil || !strings.Contains(d.Question, "the hive merges it on its next pass") {
		t.Fatalf("decision with a recorded approver = %+v", d)
	}

	// The other lane rules are unchanged.
	for _, reason := range []string{stageengineprstage.AutoMergeReasonMergeRefusedMethod, stageengineprstage.ContributorLaneReasonTestsRemoved} {
		it.Reason = reason
		d := decisionForPR(it, nil, "", false)
		if d == nil || !strings.HasPrefix(d.Question, "The hive never merges this by itself (") || d.Blocker != "The hive never merges this by itself. After approval, a maintainer merges." {
			t.Fatalf("%s: decision = %+v", reason, d)
		}
	}
}

// A workflow or action change waits for an owner's approval of its head on
// every merge path, and that approval is what the row asks for and offers
// (hivecommons/hive#28409).
func TestDecisionForPRWorkflowFileWaitsForAnOwnersApproval(t *testing.T) {
	d := decisionForPR(StageTrackerItem{Repo: "acme/widgets", Number: 652, Kind: "pr", Stage: trackerNumberNeedsDecision, Head: "0123456789ab", Reason: stageengineprstage.ContributorLaneReasonWorkflowPath}, nil, "", false)
	if d == nil || !strings.Contains(d.Question, "waits for an owner's approval of this head") || !strings.Contains(d.Blocker, "until an owner approves this exact head") {
		t.Fatalf("decision = %+v", d)
	}
	if strings.Contains(d.Question+d.Blocker, "never merges this") {
		t.Fatalf("the row says the hive never merges it: %q %q", d.Question, d.Blocker)
	}
	for _, o := range d.Options {
		if o.Action == decisionActionApprove && o.Enabled {
			return
		}
	}
	t.Fatalf("no Approve button: %+v", d.Options)
}
