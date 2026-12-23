package stagelabels

import (
	"strings"
	"testing"
)

// stageOwners is the RFC #25721 invariant-2 side table: the single named
// owner for every row of Table, restated from
// docs/rfc-25721-consistent-issue-to-merge-ladder.md ("The ladder"). The
// Table itself has no owner field (the RFC keeps it that way on purpose),
// so the contract lives here: a stage added to Table without an entry in
// this side table fails CI, and so does a side-table entry for a stage the
// Table no longer carries. The owner is who owes the next move — the party
// whose single action takes the item out of the stage — never a description
// of the stage itself.
var stageOwners = map[Stage]string{
	Excluded:               "whoever lifts the reason the stage names (the holder, the blocker, the issue filter)",
	Actionable:             "the hive's scanner (the default claimant)",
	TriageNeeded:           "the triager (a maintainer's first look)",
	PossiblyExisting:       "the issue author or a maintainer",
	OpenForDiscussion:      "the humans discussing it",
	Claimed:                "the claimant",
	PRInProgress:           "the claimant",
	CoveredByPR:            "the covering PR's author and its lane",
	IssueNeedsDecision:     "an eligible maintainer",
	ReviewPending:          "the review swarm and CI",
	Reviewed:               "CI and the lane",
	Fixing:                 "the hive's fixer",
	NeedsAuthor:            "the human author",
	ReturnedToContributor:  "the contributor's clanker (the adoption clock is the backstop owner)",
	AdoptedByHive:          "the hive's fixer and scanner lanes",
	AwaitingMergeAdmission: "the automerge lane",
	NeedsDecision:          "a person, named by the reason",
	ReadyForHumanMerge:     "a human merger",
	PreMergeSoak:           "the lane's soak clock",
	MergeQueue:             "the merge queue / tide",
}

// TestTableEveryStageNamesAnOwner is RFC #25721 invariant 2: every row of
// stagelabels.Table names an owner, so "who owes the next move on this
// item" is answerable for every stage the engine can write. A stage added
// to the Table without an entry in the stageOwners side table fails here.
func TestTableEveryStageNamesAnOwner(t *testing.T) {
	if len(Table) == 0 {
		t.Fatal("Table is empty")
	}
	for _, d := range Table {
		owner, ok := stageOwners[d.Stage]
		if !ok {
			t.Errorf("%s (%s) has no owner in the stageOwners side table: add the row from the RFC ladder", d.Stage.Label(), d.Stage)
			continue
		}
		if strings.TrimSpace(owner) == "" {
			t.Errorf("%s has an empty owner in the stageOwners side table", d.Stage.Label())
		}
	}
}

// TestStageOwnersSideTableHasNoStaleRows keeps the invariant-2 side table
// honest in the other direction: an entry for a stage the Table no longer
// carries is stale contract, not extra coverage, because nothing can wear
// the stage it describes.
func TestStageOwnersSideTableHasNoStaleRows(t *testing.T) {
	tableStages := map[Stage]bool{}
	for _, d := range Table {
		tableStages[d.Stage] = true
	}
	for s := range stageOwners {
		if !tableStages[s] {
			t.Errorf("stageOwners entry %v is not a row of Table; remove it with the stage it described", s)
		}
		if !s.Known() {
			t.Errorf("stageOwners entry %v is not a known stage", s)
		}
	}
}

// TestHumanParkStagesNameAPerson pins the RFC's authority rule for the
// duplicate-meaning decision pair from the ownership side: 015, 017, 045
// (issues) and 085 (PRs) are human parks, and 090 hands the merge to a
// person, so their owners must name a person. A derived or lane-owned stage
// never appears here — that split is invariant 3's business
// (derived_set_test.go).
func TestHumanParkStagesNameAPerson(t *testing.T) {
	personWords := []string{"person", "human", "maintainer", "triager", "merger", "author"}
	for _, s := range []Stage{TriageNeeded, PossiblyExisting, IssueNeedsDecision, NeedsDecision, ReadyForHumanMerge} {
		owner := stageOwners[s]
		names := false
		for _, w := range personWords {
			if strings.Contains(owner, w) {
				names = true
				break
			}
		}
		if !names {
			t.Errorf("%s owner %q does not name a person; a human park's owner is who answers it", s.Label(), owner)
		}
	}
}
