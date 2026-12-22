package github

import (
	"strconv"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25910: stage/040-covered-by-pr means "an open PR covers
// this issue", so the sweep recomputes it from the pull requests that are
// open NOW. A row whose every covering PR merged or closed leaves 040 on
// the next pass and is restaged per its remaining ask; a row carrying
// hive/keep-open stays where it is; a row with one open cover beside the
// merged ones stays at 040; and nothing is closed by the recompute. The
// fixtures mirror the incident: the claim ledger still says an open PR
// claims the issue (the enumeration annotated the claim context), while on
// the forge that PR is gone.

// coverRow builds an enumeration result with one issue the claim ledger
// would annotate: labels plus an open-PR claim context naming pr (pr = 0
// for a row whose claim facts are already gone).
func coverRow(n, pr int, labels ...string) *ActionableResult {
	result := &ActionableResult{}
	issue := Issue{
		Repo: "acme/widgets", Number: n, Author: "hive[bot]",
		Labels: append([]string(nil), labels...),
	}
	if pr > 0 {
		issue.ClaimContext = &IssueClaimContext{PRNumber: pr, PRRepo: "acme/widgets", PRAuthor: "hive[bot]", Closing: true}
	}
	result.Issues = IssueResultFromItems([]Issue{issue})
	return result
}

// coverStage reads the stage label the sweep left on the issue: the fresh
// read's truth plus the label writes the pass recorded against it.
func coverStage(fake *issueStageServer, n int) stagelabels.Stage {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return stagelabels.Current(append(append([]string(nil), fake.truth[n]...), fake.added[n]...))
}

// TestSyncIssueStageLabels_StaleCoverRestaged: every covering PR merged →
// the issue leaves 040 on this pass, restaged to 010-actionable (it carries
// hive/partially-addressed, so the fall is progress, not a regression), and
// nothing is closed or commented — the recompute only restages. The claim
// ledger still holds the cover as open (the claim context on the row); the
// forge does not: the listing shows no open PR and the covering PR's own
// read says merged.
func TestSyncIssueStageLabels_StaleCoverRestaged(t *testing.T) {
	const n = 153
	fake := newIssueStageServer(t)
	fake.mu.Lock()
	fake.pullTruth[155] = map[string]any{"number": 155, "state": "closed", "merged": true, "merged_at": "2026-12-20T10:00:00Z"}
	fake.mu.Unlock()
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	res := syncSeeded(t, fake, c, coverRow(n, 155, "kind/bug", PartiallyAddressedLabel, stagelabels.CoveredByPR.Label()), store, stageNow())

	if res.StaleCoversRestaged != 1 {
		t.Fatalf("StaleCoversRestaged = %d, want 1 (res=%+v)", res.StaleCoversRestaged, res)
	}
	if got := coverStage(fake, n); got != stagelabels.Actionable {
		t.Fatalf("stage after the pass = %s, want 010-actionable (added=%v removed=%v)", got, fake.added[n], fake.removed[n])
	}
	fake.mu.Lock()
	closed, commented := fake.closed[n], fake.comments[n]
	fake.mu.Unlock()
	if closed != "" {
		t.Fatalf("the recompute closed the issue (%q); it must only restage", closed)
	}
	if commented != 0 {
		t.Fatalf("the restage posted %d comments; it is a label move only", commented)
	}
	// The record no longer names a covering PR, so nothing resurrects 040.
	if rec, ok := store.Get(stagelabels.Key("acme/widgets", n)); ok && rec.CoveringPR != "" {
		t.Fatalf("record still names a covering PR: %+v", rec)
	}
}

// The restage settles: a stale ledger claim re-derives 040 on the pass
// after the restage, and the per-pass recompute keeps the label at
// 010 instead of flapping back — the check runs before 040 is written
// again, so the row plans no change and writes nothing.
func TestSyncIssueStageLabels_StaleCoverRestageSettles(t *testing.T) {
	const n = 154
	fake := newIssueStageServer(t)
	fake.mu.Lock()
	fake.pullTruth[155] = map[string]any{"number": 155, "state": "closed", "merged": true, "merged_at": "2026-12-20T10:00:00Z"}
	fake.mu.Unlock()
	c := issueStageTestClient(t, fake.srv, true)
	// The label the first pass left behind, with the stale claim still on
	// the row: the derivation says 040, the forge does not.
	res := syncSeeded(t, fake, c, coverRow(n, 155, "kind/bug", stagelabels.Actionable.Label()), stagelabels.NewStore("", stageNow), stageNow())

	if res.StaleCoversRestaged != 1 {
		t.Fatalf("StaleCoversRestaged = %d, want 1 (res=%+v)", res.StaleCoversRestaged, res)
	}
	if fake.writes() != 0 {
		t.Fatalf("a settled row was written: added=%v removed=%v", fake.added[n], fake.removed[n])
	}
	if got := coverStage(fake, n); got != stagelabels.Actionable {
		t.Fatalf("stage = %s, want 010 standing", got)
	}
}

// One open cover beside the merged ones keeps the issue at 040 — the
// recompute reads every open PR, closing keyword or non-closing reference.
func TestSyncIssueStageLabels_OpenCoverStaysAt040(t *testing.T) {
	const n = 160
	open := []struct {
		name string
		body string
	}{
		{"closing keyword", "Fixes #" + strconv.Itoa(n)},
		{"non-closing reference", "Refs #" + strconv.Itoa(n)},
	}
	for _, tc := range open {
		t.Run(tc.name, func(t *testing.T) {
			fake := newIssueStageServer(t)
			fake.openPRs = []map[string]any{openPRFixture(163, tc.body, "hive[bot]", stageNow().Add(-time.Hour))}
			c := issueStageTestClient(t, fake.srv, true)
			res := syncSeeded(t, fake, c, coverRow(n, 155, "kind/bug", stagelabels.CoveredByPR.Label()), stagelabels.NewStore("", stageNow), stageNow())

			if res.StaleCoversRestaged != 0 {
				t.Fatalf("StaleCoversRestaged = %d, want 0 while PR #163 still covers the issue", res.StaleCoversRestaged)
			}
			if got := coverStage(fake, n); got != stagelabels.CoveredByPR {
				t.Fatalf("stage = %s, want 040 while an open PR covers it (removed=%v)", got, fake.removed[n])
			}
		})
	}
}

// A cover the answer could not confirm keeps 040: the recompute never
// restages on a failed read, only on evidence. The listing failing is
// answered by the named PR's own read while that PR is open; a cover whose
// PR cannot be read at all (the cross-repo read 404s) fails closed too.
func TestSyncIssueStageLabels_UnreadableCoverKeeps040(t *testing.T) {
	t.Run("listing failed, named PR open", func(t *testing.T) {
		const n = 161
		fake := newIssueStageServer(t)
		fake.openPRsFail = true
		c := issueStageTestClient(t, fake.srv, true)
		res := syncSeeded(t, fake, c, coverRow(n, 155, "kind/bug", stagelabels.CoveredByPR.Label()), stagelabels.NewStore("", stageNow), stageNow())

		if res.StaleCoversRestaged != 0 {
			t.Fatalf("StaleCoversRestaged = %d, want 0 on a failed listing", res.StaleCoversRestaged)
		}
		if got := coverStage(fake, n); got != stagelabels.CoveredByPR {
			t.Fatalf("stage = %s, want 040 kept on a failed listing (removed=%v)", got, fake.removed[n])
		}
	})
	t.Run("covering PR unreadable", func(t *testing.T) {
		const n = 164
		fake := newIssueStageServer(t)
		c := issueStageTestClient(t, fake.srv, true)
		result := &ActionableResult{}
		result.Issues = IssueResultFromItems([]Issue{{
			Repo: "acme/widgets", Number: n, Author: "hive[bot]",
			Labels:       []string{"kind/bug", stagelabels.CoveredByPR.Label()},
			ClaimContext: &IssueClaimContext{PRNumber: 10, PRRepo: "acme/other", PRAuthor: "hive[bot]", Closing: true},
		}})
		res := syncSeeded(t, fake, c, result, stagelabels.NewStore("", stageNow), stageNow())

		if res.StaleCoversRestaged != 0 {
			t.Fatalf("StaleCoversRestaged = %d, want 0 on an unreadable covering PR", res.StaleCoversRestaged)
		}
		if got := coverStage(fake, n); got != stagelabels.CoveredByPR {
			t.Fatalf("stage = %s, want 040 kept on an unreadable covering PR (removed=%v)", got, fake.removed[n])
		}
	})
}

// hive/keep-open pins the issue where the operator put it: whether the
// cover is stale under a claim the ledger still holds, or the claim is
// already gone and the derivation moved on, the 040 stays until a person
// removes the label.
func TestSyncIssueStageLabels_KeepOpenStaysAt040(t *testing.T) {
	const n = 185
	t.Run("stale cover under a live claim", func(t *testing.T) {
		fake := newIssueStageServer(t)
		c := issueStageTestClient(t, fake.srv, true)
		res := syncSeeded(t, fake, c, coverRow(n, 188, "kind/bug", SupersessionKeepOpenLabel, stagelabels.CoveredByPR.Label()), stagelabels.NewStore("", stageNow), stageNow())

		if res.StaleCoversRestaged != 0 {
			t.Fatalf("StaleCoversRestaged = %d, want 0 for a keep-open issue", res.StaleCoversRestaged)
		}
		if fake.writes() != 0 {
			t.Fatalf("a keep-open issue was written: added=%v removed=%v", fake.added[n], fake.removed[n])
		}
	})
	t.Run("cover facts already gone", func(t *testing.T) {
		fake := newIssueStageServer(t)
		c := issueStageTestClient(t, fake.srv, true)
		res := syncSeeded(t, fake, c, coverRow(n, 0, "kind/bug", SupersessionKeepOpenLabel, stagelabels.CoveredByPR.Label()), stagelabels.NewStore("", stageNow), stageNow())

		if res.StaleCoversRestaged != 0 {
			t.Fatalf("StaleCoversRestaged = %d, want 0", res.StaleCoversRestaged)
		}
		if fake.writes() != 0 {
			t.Fatalf("the pin restaged a keep-open issue: added=%v removed=%v", fake.added[n], fake.removed[n])
		}
	})
}

// A cover naming a PR in ANOTHER repository is fresh-read directly (the
// issue's own listing cannot see it); merged there, the issue leaves 040
// the same way.
func TestSyncIssueStageLabels_CrossRepoMergedCoverRestaged(t *testing.T) {
	const n = 162
	fake := newIssueStageServer(t)
	fake.mu.Lock()
	fake.pullTruth[9] = map[string]any{"number": 9, "state": "closed", "merged": true, "merged_at": "2026-12-20T10:00:00Z"}
	fake.mu.Unlock()
	c := issueStageTestClient(t, fake.srv, true)
	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{{
		Repo: "acme/widgets", Number: n, Author: "hive[bot]",
		Labels:       []string{"kind/bug", stagelabels.CoveredByPR.Label()},
		ClaimContext: &IssueClaimContext{PRNumber: 9, PRRepo: "acme/other", PRAuthor: "hive[bot]", Closing: true},
	}})
	res := syncSeeded(t, fake, c, result, stagelabels.NewStore("", stageNow), stageNow())

	if res.StaleCoversRestaged != 1 {
		t.Fatalf("StaleCoversRestaged = %d, want 1 (res=%+v)", res.StaleCoversRestaged, res)
	}
	if got := coverStage(fake, n); got != stagelabels.Actionable {
		t.Fatalf("stage = %s, want 010 after the cross-repo cover merged (added=%v removed=%v)", got, fake.added[n], fake.removed[n])
	}
}

// The safety conditions on their own.
func TestCoverRestageExempt(t *testing.T) {
	cases := []struct {
		name string
		in   IssueStageInput
		want bool
	}{
		{"plain covered row", IssueStageInput{Labels: []string{"kind/bug"}, Repo: "acme/widgets"}, false},
		{"keep-open", IssueStageInput{Labels: []string{SupersessionKeepOpenLabel}, Repo: "acme/widgets"}, true},
		{"held by enumeration", IssueStageInput{Labels: []string{"kind/bug"}, Held: true, Repo: "acme/widgets"}, true},
		{"hold label", IssueStageInput{Labels: []string{"kind/bug", "hold"}, Repo: "acme/widgets"}, true},
		{"tracker remainder rest", IssueStageInput{Labels: []string{"kind/bug"}, RemainderCovered: true, Repo: "acme/widgets"}, true},
		{"tracker signal", IssueStageInput{Labels: []string{"kind/bug"}, TrackerSignal: true, Repo: "acme/widgets"}, true},
		{"spek umbrella", IssueStageInput{Labels: []string{"kind/bug"}, SpekUmbrella: true, Repo: "acme/widgets"}, true},
	}
	for _, tc := range cases {
		if got := coverRestageExempt(tc.in); got != tc.want {
			t.Errorf("%s: coverRestageExempt = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// keepOpenPinsCover: only a row wearing 040 beside hive/keep-open, moved to
// another real stage, is pinned; a hold (005) and the stageless terminal
// states outrank the pin.
func TestKeepOpenPinsCover(t *testing.T) {
	labels := []string{SupersessionKeepOpenLabel, stagelabels.CoveredByPR.Label()}
	cases := []struct {
		name   string
		labels []string
		stage  stagelabels.Stage
		want   bool
	}{
		{"restaged to 010", labels, stagelabels.Actionable, true},
		{"parked at 045", labels, stagelabels.IssueNeedsDecision, true},
		{"still covered", labels, stagelabels.CoveredByPR, false},
		{"held to 005", labels, stagelabels.Excluded, false},
		{"stageless", labels, stagelabels.None, false},
		{"no 040 label", []string{SupersessionKeepOpenLabel}, stagelabels.Actionable, false},
		{"no keep-open", []string{stagelabels.CoveredByPR.Label()}, stagelabels.Actionable, false},
	}
	for _, tc := range cases {
		if got := keepOpenPinsCover(tc.labels, tc.stage); got != tc.want {
			t.Errorf("%s: keepOpenPinsCover = %v, want %v", tc.name, got, tc.want)
		}
	}
}
