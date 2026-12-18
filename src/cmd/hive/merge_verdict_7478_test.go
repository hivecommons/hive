package main

import (
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/intent"
)

// The PR pill's green must mean what the sweep means by eligible
// (hivecommons/hive#7478). classifyMergeEligibility is the one rule behind
// merge-eligible.json; these tests pin the MergeVerdict it hands the
// dashboard for each branch of that rule, so a pill can never be painted
// green for a PR the sweep would refuse — and, the other way, so a PR in the
// eligible bucket is never shown as anything but green.

func mergeVerdictOf(t *testing.T, pr github.PullRequest, held bool, g mergeGates) (mergeBucket, github.MergeVerdict) {
	t.Helper()
	bucket, verdict, _ := classifyMergeEligibility(pr, held, "org/repo", g)
	return bucket, verdict
}

func TestClassifyMergeEligibility_VerdictTracksBucket(t *testing.T) {
	yes := github.MergeableYes
	cases := []struct {
		name       string
		pr         github.PullRequest
		held       bool
		gates      mergeGates
		wantBucket mergeBucket
		wantState  github.MergeVerdictState
		wantReason []string // substrings
	}{
		{
			// The two PRs the issue was filed on: GitHub "unstable" (no
			// conflicts, nothing REQUIRED red), one failing check, no
			// required-check set declared. Before #7478 the pill was green;
			// the sweep would never merge them.
			name:       "unstable with a red check and no required set is outstanding, not eligible",
			pr:         github.PullRequest{Number: 1253, Mergeable: yes, MergeableState: "unstable", CIStatus: "failure", FailingChecks: []string{"build"}},
			wantBucket: mergeBucketFailing,
			wantState:  github.MergeVerdictOutstanding,
			wantReason: []string{"CI failing", "build", "required_checks"},
		},
		{
			name:       "clean and green is eligible",
			pr:         github.PullRequest{Number: 1242, Mergeable: yes, MergeableState: "clean", CIStatus: "success"},
			wantBucket: mergeBucketEligible,
			wantState:  github.MergeVerdictEligible,
			wantReason: []string{"would merge"},
		},
		{
			// Red only on a non-required check WITH a required set: the
			// sweep merges it, so it is green — and the tooltip names the
			// red optional check so green does not read as all-green.
			name:       "only optional checks red with a required set is eligible and says which are red",
			pr:         github.PullRequest{Number: 2, Mergeable: yes, MergeableState: "unstable", CIStatus: "failure", FailingChecks: []string{"playwright"}},
			gates:      mergeGates{requiredChecks: map[string]bool{"build": true}},
			wantBucket: mergeBucketEligible,
			wantState:  github.MergeVerdictEligible,
			wantReason: []string{"non-required", "playwright"},
		},
		{
			name:       "a required check red with a required set is outstanding",
			pr:         github.PullRequest{Number: 3, Mergeable: yes, MergeableState: "unstable", CIStatus: "failure", FailingChecks: []string{"build"}},
			gates:      mergeGates{requiredChecks: map[string]bool{"build": true}},
			wantBucket: mergeBucketFailing,
			wantState:  github.MergeVerdictOutstanding,
			wantReason: []string{"CI failing", "build"},
		},
		{
			name:       "held and green is outstanding, naming the hold",
			pr:         github.PullRequest{Number: 4, Mergeable: yes, MergeableState: "clean", CIStatus: "success"},
			held:       true,
			wantBucket: mergeBucketSkip,
			wantState:  github.MergeVerdictOutstanding,
			wantReason: []string{"label:hold"},
		},
		{
			name:       "pending with non-required checks outstanding is eligible (the 2026-08-04 rule)",
			pr:         github.PullRequest{Number: 5, Mergeable: yes, MergeableState: "unstable", CIStatus: "pending"},
			wantBucket: mergeBucketEligible,
			wantState:  github.MergeVerdictEligible,
			wantReason: []string{"pending", "unstable"},
		},
		{
			name:       "pending with mergeability unknown is unknown, not amber, and keeps the sweep reason",
			pr:         github.PullRequest{Number: 6, CIStatus: "pending"},
			wantBucket: mergeBucketSkip,
			wantState:  github.MergeVerdictUnknown,
			wantReason: []string{"not yet computed by GitHub", "re-checked next tick", "CI pending"},
		},
		{
			// Conflicts read as what to do, name the base branch, and keep
			// the sweep's own reason — it still stands after the rebase.
			name:       "dirty is blocked, names the base branch and the fix, and keeps the sweep reason",
			pr:         github.PullRequest{Number: 1259, Mergeable: github.MergeableNo, MergeableState: "dirty", BaseRef: "v4", CIStatus: "failure", FailingChecks: []string{"build"}},
			wantBucket: mergeBucketFailing,
			wantState:  github.MergeVerdictBlocked,
			wantReason: []string{"merge conflicts with v4", "needs a rebase", "CI failing: build"},
		},
		{
			// GitHub "blocked" with every sweep gate green: the sweep cannot
			// name the rule yet, but must say that, not just "blocked".
			name:       "blocked with green CI is blocked and says a branch-protection rule is unsatisfied",
			pr:         github.PullRequest{Number: 603, Mergeable: github.MergeableNo, MergeableState: "blocked", CIStatus: "success"},
			wantBucket: mergeBucketEligible,
			wantState:  github.MergeVerdictEligible,
			wantReason: []string{"would merge", "GitHub: blocked"},
		},
		{
			name:       "a draft is blocked and says how to enter the sweep",
			pr:         github.PullRequest{Number: 7, Draft: true, Mergeable: yes, CIStatus: "success"},
			wantBucket: mergeBucketSkip,
			wantState:  github.MergeVerdictBlocked,
			wantReason: []string{"draft — mark ready for review"},
		},
		{
			name:       "review approval required and missing is outstanding",
			pr:         github.PullRequest{Number: 8, Mergeable: yes, MergeableState: "clean", CIStatus: "success"},
			gates:      mergeGates{requireReviewApproval: true, reviewLoaded: true},
			wantBucket: mergeBucketSkip,
			wantState:  github.MergeVerdictOutstanding,
			wantReason: []string{"review approval"},
		},
		{
			name:       "review artifact unavailable fails closed as outstanding and says so",
			pr:         github.PullRequest{Number: 9, Mergeable: yes, MergeableState: "clean", CIStatus: "success"},
			gates:      mergeGates{requireReviewApproval: true, reviewLoaded: false},
			wantBucket: mergeBucketSkip,
			wantState:  github.MergeVerdictOutstanding,
			wantReason: []string{"review-verdicts.json"},
		},
		{
			name: "intent verification refusing an agent PR is outstanding with the intent reason",
			pr:   github.PullRequest{Number: 10, Mergeable: yes, MergeableState: "clean", CIStatus: "success"},
			gates: mergeGates{enforceIntent: true, intentVerdicts: map[string]intent.Verdict{
				"org/repo/10": {AgentPR: true, Authorized: false, Reason: "no authorizing issue"},
			}},
			wantBucket: mergeBucketSkip,
			wantState:  github.MergeVerdictOutstanding,
			wantReason: []string{"intent", "no authorizing issue"},
		},
		{
			// A conflicting PR the sweep also refuses for another reason is
			// still BLOCKED: the conflict is what the operator resolves first
			// — and the hold is still named, since it outlives the rebase.
			name:       "held AND dirty is blocked, not amber, and still names the hold",
			pr:         github.PullRequest{Number: 11, Mergeable: github.MergeableNo, MergeableState: "dirty", CIStatus: "success"},
			held:       true,
			wantBucket: mergeBucketSkip,
			wantState:  github.MergeVerdictBlocked,
			wantReason: []string{"merge conflicts with the base branch", "label:hold"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bucket, verdict := mergeVerdictOf(t, tc.pr, tc.held, tc.gates)
			if bucket != tc.wantBucket {
				t.Errorf("bucket = %v, want %v", bucket, tc.wantBucket)
			}
			if verdict.State != tc.wantState {
				t.Errorf("verdict state = %q, want %q (reason %q)", verdict.State, tc.wantState, verdict.Reason)
			}
			for _, want := range tc.wantReason {
				if !strings.Contains(verdict.Reason, want) {
					t.Errorf("verdict reason %q missing %q", verdict.Reason, want)
				}
			}
			// The invariant the pill relies on, both ways: green iff the
			// eligible bucket.
			if (bucket == mergeBucketEligible) != (verdict.State == github.MergeVerdictEligible) {
				t.Errorf("bucket %v and verdict %q disagree about eligibility", bucket, verdict.State)
			}
		})
	}
}

// writeMergeEligible returns the verdicts keyed the way the dashboard looks
// them up, for every PR it saw — Items and Held alike — so no pill is left
// to the GitHub-flag fallback.
func TestWriteMergeEligible_ReturnsVerdictsForEveryPR(t *testing.T) {
	dir := t.TempDir()
	origMerge, origFail := mergeEligiblePath, ciFailingPath
	mergeEligiblePath = filepath.Join(dir, "merge-eligible.json")
	ciFailingPath = filepath.Join(dir, "ci-failing.json")
	t.Cleanup(func() {
		mergeEligiblePath = origMerge
		ciFailingPath = origFail
	})

	green := github.PullRequest{Repo: "repo", Number: 1, Mergeable: github.MergeableYes, MergeableState: "clean", CIStatus: "success"}
	red := github.PullRequest{Repo: "repo", Number: 2, Mergeable: github.MergeableYes, MergeableState: "unstable", CIStatus: "failure", FailingChecks: []string{"build"}}
	heldGreen := github.PullRequest{Repo: "other", Number: 3, Mergeable: github.MergeableYes, MergeableState: "clean", CIStatus: "success"}
	actionable := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{green, red}, Held: []github.PullRequest{heldGreen}}}

	got := writeMergeEligible(t.Context(), actionable, github.HoldResult{}, "org", nil, false, nil, false, nil,
		nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	want := map[string]github.MergeVerdictState{
		github.MergeVerdictKey(green):     github.MergeVerdictEligible,
		github.MergeVerdictKey(red):       github.MergeVerdictOutstanding,
		github.MergeVerdictKey(heldGreen): github.MergeVerdictOutstanding,
	}
	if len(got) != len(want) {
		t.Fatalf("verdicts = %+v, want one per PR: %v", got, want)
	}
	for key, state := range want {
		v, ok := got[key]
		if !ok {
			t.Errorf("no verdict under %q; keys: %v", key, keysOf(got))
			continue
		}
		if v.State != state {
			t.Errorf("%s: state = %q, want %q (reason %q)", key, v.State, state, v.Reason)
		}
	}
	if !strings.Contains(got[github.MergeVerdictKey(heldGreen)].Reason, "label:hold") {
		t.Errorf("held PR's reason does not name the hold: %q", got[github.MergeVerdictKey(heldGreen)].Reason)
	}
}

// A Forgejo PR comes out of the forge enumeration with no CIStatus and no
// mergeability. It must not be called eligible on that (hivecommons/hive
// #20360): the hive never read its CI, so the verdict is unknown. The same
// PR on a GitHub repo keeps today's verdict.
func TestClassifyMergeEligibility_ForgePRWithUnreadCIIsNotEligible(t *testing.T) {
	pr := github.PullRequest{Repo: "repo", Number: 7, HeadSHA: "abc"}

	bucket, verdict := mergeVerdictOf(t, pr, false, mergeGates{offGitHub: true})
	if bucket != mergeBucketSkip || verdict.State != github.MergeVerdictUnknown {
		t.Fatalf("forge PR with unread CI: bucket=%v verdict=%+v, want skip/unknown", bucket, verdict)
	}
	if !strings.Contains(verdict.Reason, "CI unknown") {
		t.Errorf("reason does not say CI is unknown: %q", verdict.Reason)
	}

	bucket, verdict = mergeVerdictOf(t, pr, false, mergeGates{})
	if bucket != mergeBucketEligible || verdict.State != github.MergeVerdictEligible {
		t.Fatalf("GitHub PR: bucket=%v verdict=%+v, want eligible as before", bucket, verdict)
	}

	// A forge PR whose CI was read and is green is not held back.
	green := pr
	green.CIStatus = "success"
	green.Mergeable = github.MergeableYes
	if bucket, verdict = mergeVerdictOf(t, green, false, mergeGates{offGitHub: true}); bucket != mergeBucketEligible {
		t.Fatalf("forge PR with green CI read: bucket=%v verdict=%+v, want eligible", bucket, verdict)
	}
}

// Forgejo's mergeable says only "no conflicts", not "required checks passed"
// as GitHub's does, so a read forge PR whose CI is pending or red only on an
// optional check is not eligible (hivecommons/hive#20364): the Forgejo sweep
// merges only on a green combined status.
func TestClassifyMergeEligibility_ForgePRNeedsGreenCombinedStatus(t *testing.T) {
	pending := github.PullRequest{Repo: "repo", Number: 8, HeadSHA: "abc", CIStatus: "pending",
		Mergeable: github.MergeableYes, CIRealCheckRuns: 1, CIRealCheckRunsKnown: true}
	if bucket, _ := mergeVerdictOf(t, pending, false, mergeGates{}); bucket != mergeBucketEligible {
		t.Fatalf("GitHub pending+mergeable PR: bucket=%v, want eligible as before", bucket)
	}
	bucket, verdict := mergeVerdictOf(t, pending, false, mergeGates{offGitHub: true})
	if bucket != mergeBucketSkip || verdict.State != github.MergeVerdictOutstanding || !strings.Contains(verdict.Reason, "CI pending") {
		t.Fatalf("forge pending PR: bucket=%v verdict=%+v, want skip/outstanding naming CI pending", bucket, verdict)
	}

	optionalRed := pending
	optionalRed.CIStatus = "failure"
	optionalRed.FailingChecks = []string{"lint"}
	gates := mergeGates{offGitHub: true, requiredChecks: map[string]bool{"build": true}}
	bucket, verdict = mergeVerdictOf(t, optionalRed, false, gates)
	if bucket == mergeBucketEligible || !strings.Contains(verdict.Reason, "lint") {
		t.Fatalf("forge PR red on an optional check: bucket=%v verdict=%+v, want not eligible naming lint", bucket, verdict)
	}

	conflicting := pending
	conflicting.CIStatus = "success"
	conflicting.Mergeable, conflicting.MergeableState = github.MergeableNo, "dirty"
	if bucket, _ = mergeVerdictOf(t, conflicting, false, mergeGates{offGitHub: true}); bucket != mergeBucketConflict {
		t.Fatalf("forge conflicting PR: bucket=%v, want conflict", bucket)
	}
}

// writeMergeEligible sets the forge gate from the repo's forge kind.
func TestWriteMergeEligible_ForgejoPRWithUnreadCIIsUnknown(t *testing.T) {
	dir := t.TempDir()
	origMerge, origFail := mergeEligiblePath, ciFailingPath
	mergeEligiblePath = filepath.Join(dir, "merge-eligible.json")
	ciFailingPath = filepath.Join(dir, "ci-failing.json")
	t.Cleanup(func() {
		mergeEligiblePath = origMerge
		ciFailingPath = origFail
	})

	pr := github.PullRequest{Repo: "repo", Number: 7, HeadSHA: "abc"}
	actionable := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{pr}}}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	forgejo := &config.Config{Project: config.ProjectConfig{Forge: config.ForgeForgejo}}
	got := writeMergeEligible(t.Context(), actionable, github.HoldResult{}, "org", nil, false, nil, false, nil, nil, forgejo, logger)
	if v := got[github.MergeVerdictKey(pr)]; v.State != github.MergeVerdictUnknown {
		t.Errorf("Forgejo hive: verdict = %+v, want unknown", v)
	}

	// A nil config is a GitHub hive whose repo auto-merge policy is not
	// consulted; an empty Config would read v6's below-L6 hand-merge rule.
	got = writeMergeEligible(t.Context(), actionable, github.HoldResult{}, "org", nil, false, nil, false, nil, nil, nil, logger)
	if v := got[github.MergeVerdictKey(pr)]; v.State != github.MergeVerdictEligible {
		t.Errorf("GitHub hive: verdict = %+v, want eligible as before", v)
	}
}

func keysOf(m map[string]github.MergeVerdict) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
