package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

// useWithheldLedger swaps in a fresh withheld ledger for one test.
func useWithheldLedger(t *testing.T) *writeback.WithheldLedger {
	t.Helper()
	ledger := writeback.NewWithheldLedger(nil)
	prev := writebackWithheldLedger
	writebackWithheldLedger = func() *writeback.WithheldLedger { return ledger }
	t.Cleanup(func() { writebackWithheldLedger = prev })
	return ledger
}

// The live case: a green Renovate digest PR the hive's reviewer approved,
// with no opt-in label at L6. Every sweep the serialized lane refuses the
// sweep merge path (the write-back gate contains its update and merge) and
// notes it as withheld. On origin/v6 the classifier still called the PR
// eligible ("the sweep would merge this now"), so the Overview card read it
// as merging on its own and nothing put it on a person's turn. The verdict
// is now an outstanding hand merge whose reason names the person's step,
// with the refusal attached; the bucket is unchanged, so merge-eligible.json
// still lists it. A note the opt-in label would not lift is never recorded,
// so it changes nothing.
func TestWriteMergeEligible_WritebackWithheldMergeIsAPersonsTurn(t *testing.T) {
	ledger := useWithheldLedger(t)
	dir := t.TempDir()
	origMerge, origFail := mergeEligiblePath, ciFailingPath
	mergeEligiblePath = filepath.Join(dir, "merge-eligible.json")
	ciFailingPath = filepath.Join(dir, "ci-failing.json")
	prevGate := mergeEligibleLaneGate
	setMergeEligibleLaneGate(nil)
	t.Cleanup(func() {
		mergeEligiblePath = origMerge
		ciFailingPath = origFail
		setMergeEligibleLaneGate(prevGate)
	})

	green := func(n int, author, ref string) github.PullRequest {
		return github.PullRequest{Repo: "demo", Number: n, Author: author, HeadRef: ref, Mergeable: github.MergeableYes, MergeableState: "clean", CIStatus: "success", HeadSHA: "abc"}
	}
	bot := green(743, "renovate[bot]", "renovate/digest")
	optedIn := green(744, "renovate[bot]", "renovate/other")
	optedIn.Labels = []string{"hive-review"}
	app := green(745, "hive[bot]", "fix/thing")
	app.AppAuthored = true
	person := green(746, "alice", "feature")
	untouched := green(747, "renovate[bot]", "renovate/third")
	for _, n := range []int{743, 744, 745, 746} {
		ledger.Note(writeback.Withheld{Repo: "org/demo", Number: n, Step: writeback.WithheldStepMerge, Kind: writeback.KindContributorAdopt,
			Reason: writeback.ReasonNeedsLabel, OptInLabels: []string{"hive-review"}, OptInLifts: true, At: time.Now().UTC()})
	}

	ledger.Note(writeback.Withheld{Repo: "org/demo", Number: 747, Step: writeback.WithheldStepMerge, Reason: writeback.ReasonRepoPaused, At: time.Now().UTC()})

	actionable := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{bot, optedIn, app, person, untouched}}}
	verdicts := writeMergeEligible(actionable, github.HoldResult{}, "org", nil, false, nil, false, nil, nil, nil, discardLogger())

	v := verdicts[github.MergeVerdictKey(bot)]
	const want = "the hive may not write to this PR at this autonomy level: add the opt-in label hive-review, or merge, update or tick the bot's rebase box by hand"
	if v.State != github.MergeVerdictOutstanding || !v.HandMerge || v.Reason != want || v.WritebackWithheld == nil || v.WritebackWithheld.Step != writeback.WithheldStepMerge {
		t.Fatalf("withheld bot PR verdict = %+v, want an outstanding hand merge with reason %q", v, want)
	}
	if v := verdicts[github.MergeVerdictKey(person)]; v.State != github.MergeVerdictOutstanding || !v.HandMerge || v.Reason != "the hive may not write to this PR at this autonomy level: add the opt-in label hive-review, or merge or update it by hand" {
		t.Fatalf("withheld person's PR verdict = %+v", v)
	}
	// Guards: the opt-in label present, the hive's own PR and a PR the lane
	// never refused keep today's eligible verdict.
	for _, pr := range []github.PullRequest{optedIn, app, untouched} {
		if v := verdicts[github.MergeVerdictKey(pr)]; v.State != github.MergeVerdictEligible || v.HandMerge || v.WritebackWithheld != nil {
			t.Errorf("PR #%d verdict = %+v, want eligible and unchanged", pr.Number, v)
		}
	}

	data, err := os.ReadFile(mergeEligiblePath)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Eligible []struct {
			Number int `json:"number"`
		} `json:"merge_eligible"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	listed := map[int]bool{}
	for _, row := range out.Eligible {
		listed[row.Number] = true
	}
	for _, n := range []int{743, 744, 745, 746, 747} {
		if !listed[n] {
			t.Errorf("merge_eligible lost #%d; the bucket must not change", n)
		}
	}
}
