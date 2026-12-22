package automerge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// reviewGateCollectAPI answers the trusted-human review lookup an enforcing
// gate makes for a head it is about to hold: nobody approved it.
func reviewGateCollectAPI(t *testing.T) string {
	t.Helper()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(api.Close)
	return api.URL
}

// The live rows (hivecommons/hotshot#418 to #424, 2026-12-22): five approving
// perspectives were on file for the head while review-verdicts.json had no
// aggregate for it, and the gate held it as no-review-bundle on three passes.
// The gate now collects before it concludes, and judges what was recorded.
func TestMergeReviewGateCollectsBeforeCallingAHeadUnreviewed(t *testing.T) {
	const head = "66b2412aa3ad42b54c5c1e3653fd2266afc5c858"
	pr := &gh.PullRequest{Labels: []*gh.Label{{Name: gh.Ptr("size/M")}, {Name: gh.Ptr(" ")}, {Name: gh.Ptr("dco")}, {}}}
	tests := []struct {
		name string
		// before is what the artifact holds when the gate first reads it,
		// after what it holds once the reports on file are folded in.
		before, after ReviewGateVerdict
		collects      bool
		wantCollect   bool
		wantReads     int
		wantReason    string
		wantOutcome   string
	}{
		{
			name:   "no bundle, five approvals on file (hotshot#421)",
			before: reviewGateNoBundle, after: reviewGateApproved, collects: true,
			wantCollect: true, wantReads: 2, wantOutcome: ReviewGateOutcomeApproved,
		},
		{
			name:   "incomplete aggregate, the rest on file (hotshot#418)",
			before: reviewGateAwaiting, after: reviewGateApproved, collects: true,
			wantCollect: true, wantReads: 2, wantOutcome: ReviewGateOutcomeApproved,
		},
		{
			name:   "no bundle, a change request on file",
			before: reviewGateNoBundle, after: reviewGateChanges, collects: true,
			wantCollect: true, wantReads: 2,
			wantReason:  autoMergeReasonReviewGatePrefix + "changes-requested:correctness,security",
			wantOutcome: "changes-requested:correctness,security",
		},
		{
			name:   "no bundle and nothing on file: held as before, read once",
			before: reviewGateNoBundle, after: reviewGateApproved, collects: false,
			wantCollect: true, wantReads: 1,
			wantReason:  autoMergeReasonReviewGatePrefix + ReviewGateOutcomeNoBundle,
			wantOutcome: ReviewGateOutcomeNoBundle,
		},
		{
			name:   "awaiting and nothing on file: held as before, read once",
			before: reviewGateAwaiting, after: reviewGateApproved, collects: false,
			wantCollect: true, wantReads: 1,
			wantReason:  autoMergeReasonReviewGatePrefix + ReviewGateOutcomeAwaiting,
			wantOutcome: ReviewGateOutcomeAwaiting,
		},
		{
			name:   "a settled change request is not re-collected",
			before: reviewGateChanges, after: reviewGateApproved, collects: true,
			wantReads:   1,
			wantReason:  autoMergeReasonReviewGatePrefix + "changes-requested:correctness,security",
			wantOutcome: "changes-requested:correctness,security",
		},
		{
			name:   "a requires-human aggregate is not re-collected",
			before: reviewGateRequiresHuman, after: reviewGateApproved, collects: true,
			wantReads:   1,
			wantReason:  autoMergeReasonReviewGatePrefix + ReviewGateOutcomeRequiresHuman,
			wantOutcome: ReviewGateOutcomeRequiresHuman,
		},
		{
			name:   "an approved head is not re-collected",
			before: reviewGateApproved, after: reviewGateChanges, collects: true,
			wantReads: 1, wantOutcome: ReviewGateOutcomeApproved,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reads, collected := 0, false
			var gotLabels []string
			var rec reviewGateRecords
			c := newReviewGateSweepClient(reviewGateCollectAPI(t), ReviewGate{
				Mode: func() string { return ReviewGateModeEnforce },
				Verdict: func(repo string, number int, sha string) ReviewGateVerdict {
					if repo != "hivecommons/hotshot" || number != 421 || sha != head {
						t.Fatalf("verdict asked for %s#%d@%s", repo, number, sha)
					}
					reads++
					if collected {
						return tt.after
					}
					return tt.before
				},
				Collect: func(repo string, number int, sha string, labels []string) bool {
					if repo != "hivecommons/hotshot" || number != 421 || sha != head {
						t.Fatalf("collect asked for %s#%d@%s", repo, number, sha)
					}
					if collected || gotLabels != nil {
						t.Fatal("Collect called twice in one evaluation")
					}
					gotLabels = append([]string{}, labels...)
					collected = tt.collects
					return tt.collects
				},
			}, &rec)
			reason := c.mergeReviewGate(context.Background(), "hivecommons/hotshot", "hivecommons", "hotshot", stageLaneTrusted, 421, pr, head, "", true)
			if reason != tt.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tt.wantReason)
			}
			if (gotLabels != nil) != tt.wantCollect {
				t.Fatalf("Collect called = %t, want %t", gotLabels != nil, tt.wantCollect)
			}
			if tt.wantCollect && !reflect.DeepEqual(gotLabels, []string{"size/M", "dco"}) {
				t.Fatalf("Collect labels = %v, want the PR's label names", gotLabels)
			}
			if reads != tt.wantReads {
				t.Fatalf("verdict reads = %d, want %d", reads, tt.wantReads)
			}
			if len(rec.evals) != 1 || rec.evals[0].Outcome != tt.wantOutcome || rec.evals[0].WouldHold != (tt.wantReason != "") {
				t.Fatalf("evaluations = %+v, want one %q", rec.evals, tt.wantOutcome)
			}
		})
	}
}

// Without a Collect, and without a PR, the gate reads the artifact as it
// stands: the behaviour every existing caller has.
func TestMergeReviewGateWithoutCollectReadsTheArtifactAsItStands(t *testing.T) {
	reads := 0
	var rec reviewGateRecords
	c := newReviewGateSweepClient(reviewGateCollectAPI(t), ReviewGate{
		Mode:    func() string { return ReviewGateModeEnforce },
		Verdict: func(string, int, string) ReviewGateVerdict { reads++; return reviewGateNoBundle },
	}, &rec)
	if reason := c.mergeReviewGate(context.Background(), "acme/widget", "acme", "widget", stageLaneTrusted, 7, nil, "sha7", "", true); reason != autoMergeReasonReviewGatePrefix+ReviewGateOutcomeNoBundle {
		t.Fatalf("reason = %q", reason)
	}
	if reads != 1 {
		t.Fatalf("verdict reads = %d, want 1", reads)
	}
	if got := reviewGateLabelNames(nil); got != nil {
		t.Fatalf("labels of no PR = %v, want nil", got)
	}
}

// Collect is recording-neutral in shadow too: the observation it leaves is
// of the verdict that was recorded.
func TestMergeReviewGateCollectsInShadowMode(t *testing.T) {
	collected := false
	var rec reviewGateRecords
	c := newReviewGateSweepClient(reviewGateCollectAPI(t), ReviewGate{
		Mode: func() string { return ReviewGateModeShadow },
		Verdict: func(string, int, string) ReviewGateVerdict {
			if collected {
				return reviewGateApproved
			}
			return reviewGateNoBundle
		},
		Collect: func(string, int, string, []string) bool { collected = true; return true },
	}, &rec)
	if reason := c.mergeReviewGate(context.Background(), "acme/widget", "acme", "widget", stageLaneSelf, 7, nil, "sha7", "", true); reason != "" {
		t.Fatalf("shadow gate held: %q", reason)
	}
	if len(rec.shadow) != 1 || rec.shadow[0].Reason != ReviewGateOutcomeApproved || *rec.shadow[0].WouldHaveHeld {
		t.Fatalf("shadow observation = %+v, want approved and not held", rec.shadow)
	}
}
