package github

import (
	"bytes"
	"log/slog"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// churnFake is the issue stage sweep's read of the claim ledger's churn
// history: the records it remembers for one issue, or none.
type churnFake struct {
	churn IssueChurn
	ok    bool
}

func coverReleaseInput(labels []string) IssueStageInput {
	return IssueStageInput{
		Repo:   "hivecommons/quorum-companion",
		Number: 153,
		Labels: labels,
		Bucket: workBucketClaimedByPR,
		Title:  "[strategist] Decide the macOS signing path",
	}
}

func coverReleaseClient(t *testing.T, churn churnFake) *Client {
	t.Helper()
	c := &Client{}
	c.SetIssueChurnLookup(func(repo string, number int) (IssueChurn, bool) {
		return churn.churn, churn.ok
	})
	return c
}

func mergedChurn(n int) IssueChurn {
	churn := IssueChurn{Repo: "hivecommons/quorum-companion", Issue: 153}
	for i := 0; i < n; i++ {
		churn.Merged = append(churn.Merged, IssuePRRecord{
			Repo: "hivecommons/quorum-companion", Issue: 153,
			PRNumber: 155 + i, PRRepo: "hivecommons/quorum-companion",
			State: PRStateMerged, ObservedAt: time.Now(),
		})
	}
	return churn
}

// An issue whose covering PRs are all merged leaves 040 on the next pass: the
// stale claimed_by_pr bucket is released, the derivation restages the
// remaining ask (010-actionable for a partially-addressed remainder, booked
// as progress), and nothing is closed (#25910 acceptance).
func TestCoverRelease_AllCoversEndedRestages(t *testing.T) {
	resetCoverReleaseReports()
	c := coverReleaseClient(t, churnFake{churn: mergedChurn(2), ok: true})
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))

	in := coverReleaseInput([]string{"stage/040-covered-by-pr", "hive/partially-addressed"})
	if released := c.releaseEndedCoverStage(&in, IssueStagePolicy{}, logger); !released {
		t.Fatal("a claimed_by_pr cover whose PRs all merged must be released")
	}
	if in.Bucket != "" {
		t.Fatalf("bucket survived the release: %q", in.Bucket)
	}
	d := issueStageDecision(in, nil)
	if d.Stage != stagelabels.Actionable {
		t.Fatalf("derived stage = %s, want %s", d.Stage, stagelabels.Actionable)
	}
	if !d.Progress {
		t.Fatal("a partially-addressed fall to 010 must be booked as progress, not a regression")
	}
	add, remove := stagelabels.Plan(in.Labels, stagelabels.Desired{Stage: d.Stage})
	if len(add) != 1 || add[0] != stagelabels.Actionable.Label() {
		t.Fatalf("add = %v, want [%s]", add, stagelabels.Actionable.Label())
	}
	if len(remove) != 1 || remove[0] != stagelabels.CoveredByPR.Label() {
		t.Fatalf("remove = %v, want [%s]", remove, stagelabels.CoveredByPR.Label())
	}

	// The next cycle, the issue wears 010 and no bucket: nothing is planned,
	// so the release cannot thrash.
	next := coverReleaseInput([]string{"stage/010-actionable", "hive/partially-addressed"})
	if released := c.releaseEndedCoverStage(&next, IssueStagePolicy{}, logger); !released {
		t.Fatal("the stale bucket must still release on the next cycle")
	}
	dNext := issueStageDecision(next, nil)
	if add, remove := stagelabels.Plan(next.Labels, stagelabels.Desired{Stage: dNext.Stage}); len(add)+len(remove) != 0 {
		t.Fatalf("second cycle planned a write (add=%v remove=%v); the release must be idempotent", add, remove)
	}
}

// Closed-unmerged covers end the cover too: "when the last open covering PR
// closes" counts both endings.
func TestCoverRelease_ClosedUnmergedCoversEnd(t *testing.T) {
	resetCoverReleaseReports()
	churn := mergedChurn(0)
	churn.ClosedUnmerged = append(churn.ClosedUnmerged, IssuePRRecord{
		Repo: "hivecommons/quorum-companion", Issue: 153,
		PRNumber: 163, PRRepo: "hivecommons/quorum-companion",
		State: PRStateClosed, ObservedAt: time.Now(),
	})
	c := coverReleaseClient(t, churnFake{churn: churn, ok: true})
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))

	in := coverReleaseInput([]string{"stage/040-covered-by-pr"})
	if released := c.releaseEndedCoverStage(&in, IssueStagePolicy{}, logger); !released {
		t.Fatal("a cover whose only PR closed unmerged must be released")
	}
	if derived := issueStageDecision(in, nil).Stage; derived != stagelabels.Actionable {
		t.Fatalf("derived stage = %s, want %s", derived, stagelabels.Actionable)
	}
}

// An issue with one open and one merged covering PR stays at 040 (#25910
// acceptance): the open PR keeps the cover.
func TestCoverRelease_OpenCoverKeepsStage(t *testing.T) {
	resetCoverReleaseReports()
	churn := mergedChurn(1)
	churn.Open = append(churn.Open, IssuePRRecord{
		Repo: "hivecommons/quorum-companion", Issue: 153,
		PRNumber: 165, PRRepo: "hivecommons/quorum-companion",
		State: PRStateOpen, ObservedAt: time.Now(),
	})
	c := coverReleaseClient(t, churnFake{churn: churn, ok: true})
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))

	in := coverReleaseInput([]string{"stage/040-covered-by-pr"})
	if released := c.releaseEndedCoverStage(&in, IssueStagePolicy{}, logger); released {
		t.Fatal("a cover with an open PR must not be released")
	}
	if in.Bucket != workBucketClaimedByPR {
		t.Fatalf("bucket = %q, want %s", in.Bucket, workBucketClaimedByPR)
	}
	if derived := issueStageDecision(in, nil).Stage; derived != stagelabels.CoveredByPR {
		t.Fatalf("derived stage = %s, want %s", derived, stagelabels.CoveredByPR)
	}
}

// An issue carrying hive/keep-open stays where it is: never restaged, never
// closed (#25910 safety 1).
func TestCoverRelease_KeepOpenLabelUntouched(t *testing.T) {
	resetCoverReleaseReports()
	c := coverReleaseClient(t, churnFake{churn: mergedChurn(2), ok: true})
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))

	in := coverReleaseInput([]string{"stage/040-covered-by-pr", SupersessionKeepOpenLabel})
	if released := c.releaseEndedCoverStage(&in, IssueStagePolicy{}, logger); released {
		t.Fatal("an issue carrying hive/keep-open must never be restaged")
	}
	if derived := issueStageDecision(in, nil).Stage; derived != stagelabels.CoveredByPR {
		t.Fatalf("derived stage = %s, want %s", derived, stagelabels.CoveredByPR)
	}
}

// A hive opted into governor.labels.stage.covered_keep_open keeps its
// merged-cover issues resting at 040 (#25910 safety 3).
func TestCoverRelease_PolicyKeepOpenUntouched(t *testing.T) {
	resetCoverReleaseReports()
	c := coverReleaseClient(t, churnFake{churn: mergedChurn(2), ok: true})
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))

	in := coverReleaseInput([]string{"stage/040-covered-by-pr"})
	if released := c.releaseEndedCoverStage(&in, IssueStagePolicy{CoveredKeepOpen: true}, logger); released {
		t.Fatal("a hive with covered_keep_open on must keep the 040 rest")
	}
	if derived := issueStageDecision(in, nil).Stage; derived != stagelabels.CoveredByPR {
		t.Fatalf("derived stage = %s, want %s", derived, stagelabels.CoveredByPR)
	}
}

// Without churn evidence the bucket stands: a ledger that remembers nothing
// for the issue cannot say the cover ended, and a scan that has not seen a
// brand-new open PR yet must not release its cover (#25910, the same
// fail-closed shape as fallBackStaleClaimStage).
func TestCoverRelease_NoChurnEvidenceUntouched(t *testing.T) {
	resetCoverReleaseReports()
	for name, churn := range map[string]churnFake{
		"no lookup":  {ok: false},
		"no records": {churn: IssueChurn{}, ok: true},
	} {
		t.Run(name, func(t *testing.T) {
			c := coverReleaseClient(t, churn)
			logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
			in := coverReleaseInput([]string{"stage/040-covered-by-pr"})
			if released := c.releaseEndedCoverStage(&in, IssueStagePolicy{}, logger); released {
				t.Fatal("without churn evidence the cover must stand")
			}
			if derived := issueStageDecision(in, nil).Stage; derived != stagelabels.CoveredByPR {
				t.Fatalf("derived stage = %s, want %s", derived, stagelabels.CoveredByPR)
			}
		})
	}
	// No churn lookup installed at all: same verdict.
	c := &Client{}
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	in := coverReleaseInput([]string{"stage/040-covered-by-pr"})
	if released := c.releaseEndedCoverStage(&in, IssueStagePolicy{}, logger); released {
		t.Fatal("without a churn lookup the cover must stand")
	}
}

// Standing-meta, umbrella, tracker and decomposed-parent rows are left to
// their own rules: they are excluded from the board and must not be dragged
// into a real stage (#25910 safety 2). A covered-remainder tracker rests at
// 040 by design (#22571) and keeps that rest.
func TestCoverRelease_TrackersAndParentsUntouched(t *testing.T) {
	resetCoverReleaseReports()
	c := coverReleaseClient(t, churnFake{churn: mergedChurn(2), ok: true})
	// The umbrella read must see the default never-claim set (`epic`),
	// whatever an earlier test in this package installed.
	c.SetNeverClaimLabels(nil)
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))

	cases := map[string]func(*IssueStageInput){
		"tracker signal":    func(in *IssueStageInput) { in.TrackerSignal = true },
		"spek umbrella":     func(in *IssueStageInput) { in.SpekUmbrella = true },
		"epic label":        func(in *IssueStageInput) { in.Labels = append(in.Labels, "epic") },
		"decomposed parent": func(in *IssueStageInput) { in.Children = &IssueChildren{Total: 2} },
		"remainder covered": func(in *IssueStageInput) { in.RemainderCovered = true },
		"held":              func(in *IssueStageInput) { in.Held = true },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			in := coverReleaseInput([]string{"stage/040-covered-by-pr"})
			mutate(&in)
			if released := c.releaseEndedCoverStage(&in, IssueStagePolicy{}, logger); released {
				t.Fatalf("%s must not be released", name)
			}
			if in.Bucket != workBucketClaimedByPR {
				t.Fatalf("%s: bucket = %q, want %s", name, in.Bucket, workBucketClaimedByPR)
			}
		})
	}
}

// A row that carries a claim of its own is that claim's to stage: a live
// open claim keeps the 040 whatever the churn history says.
func TestCoverRelease_RowClaimGoverns(t *testing.T) {
	resetCoverReleaseReports()
	c := coverReleaseClient(t, churnFake{churn: mergedChurn(1), ok: true})
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))

	in := coverReleaseInput([]string{"stage/040-covered-by-pr"})
	in.Claim = &IssueClaimContext{PRNumber: 155, PRRepo: "hivecommons/quorum-companion", Decision: ClaimDecisionCoveredByOpenPR}
	if released := c.releaseEndedCoverStage(&in, IssueStagePolicy{}, logger); released {
		t.Fatal("a row carrying its own claim must not be released")
	}
	if in.Bucket != workBucketClaimedByPR {
		t.Fatalf("bucket = %q, want %s", in.Bucket, workBucketClaimedByPR)
	}
}
