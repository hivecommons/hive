// Package contributorqueue is the claim/submit state machine behind the
// contributor MCP (hivecommons/hive#25283, #25286): how an external agent
// lists, claims, heartbeats, submits, releases and parks Hive work.
//
// GitHub stays the source of truth. Every tool call here lands as a visible
// artifact on the issue: a stage label, a `hive/claimed-by-external` label,
// a ledger comment carrying `<!-- contributor-claim: <agent>:<expiry> -->`,
// a PR link. The Store interface is the only GitHub writer; the service
// performs no merge, no approval and never adds `approved-direction`.
//
// The stage labels are the state machine. A tool call that would move an
// issue along an edge the machine does not have is refused with
// *ErrIllegalTransition naming the current stage, so an agent sees where
// the issue really is instead of guessing from a failed write.
package contributorqueue

import (
	"fmt"
	"strings"
)

// Stage labels the contributor MCP reads and writes. They are the full
// hive's queue vocabulary, so a transition made here is one Hive's own lanes
// would have made.
const (
	StageActionable             = "stage/010-actionable"
	StageClaimed                = "stage/020-claimed"
	StagePRInProgress           = "stage/030-pr-in-progress"
	StageCoveredByPR            = "stage/040-covered-by-pr"
	StageReviewPending          = "stage/050-review-pending"
	StageFixing                 = "stage/070-fixing"
	StageAwaitingMergeAdmission = "stage/080-awaiting-merge-admission"
	StageNeedsHuman             = "stage/090-needs-human"
	StageMergeQueue             = "stage/100-merge-queue"

	// StagePrefix opens every stage label.
	StagePrefix = "stage/"
	// ClaimedByExternalLabel marks an issue an external agent holds through
	// this package, so dashboards and lanes can tell it from a hive claim.
	ClaimedByExternalLabel = "hive/claimed-by-external"
	// ClaimedByPrefix opens every hive/claimed-by-<kind> label.
	ClaimedByPrefix = "hive/claimed-by-"
	// ApprovedDirectionLabel is the maintainer's go-ahead list_tasks requires
	// by default. Nothing here ever adds it.
	ApprovedDirectionLabel = "approved-direction"
	// NeedsHumanLabel is the plain form of StageNeedsHuman.
	NeedsHumanLabel = "needs-human"
	// HiveLiteActionableLabel pools an issue for hive-lite's own workers. A
	// claim removes it so hive-lite does not work the item in parallel; a
	// release or reap restores it.
	HiveLiteActionableLabel = "hive-lite/actionable"
	// HoldLabelPrefix opens the hive-scoped hold labels.
	HoldLabelPrefix = "hive-pause/"
)

// legal lists, for each stage, the stages a contributor MCP tool may move
// it to. The edges are the queue's own order (010→020→030/040→050→070→080
// →100), the park edge to 090 from any working stage, and the two edges back
// to 010 (release, reap, un-park).
var legal = map[string][]string{
	StageActionable:             {StageClaimed},
	StageClaimed:                {StagePRInProgress, StageCoveredByPR, StageActionable, StageNeedsHuman},
	StagePRInProgress:           {StageCoveredByPR, StageReviewPending, StageNeedsHuman},
	StageCoveredByPR:            {StageReviewPending, StageNeedsHuman},
	StageReviewPending:          {StageFixing, StageAwaitingMergeAdmission, StageNeedsHuman},
	StageFixing:                 {StageReviewPending, StageAwaitingMergeAdmission, StageNeedsHuman},
	StageAwaitingMergeAdmission: {StageMergeQueue, StageFixing, StageNeedsHuman},
	StageMergeQueue:             {},
	StageNeedsHuman:             {StageActionable},
}

// ErrIllegalTransition is a stage change the state machine does not allow.
// Current is the stage the issue actually carries (empty when it has none),
// so the caller can see where the issue is.
type ErrIllegalTransition struct {
	Ref     Ref
	Current string
	To      string
}

func (e *ErrIllegalTransition) Error() string {
	cur := e.Current
	if cur == "" {
		cur = "no stage label"
	}
	return fmt.Sprintf("%s: illegal stage transition to %s (current stage %s)", e.Ref, e.To, cur)
}

// Stage returns the issue's current stage label, or "" when it carries
// none. An issue with several stage labels reports the highest, because
// that is the one Hive's lanes act on.
func Stage(labels []string) string {
	cur := ""
	for _, l := range labels {
		if strings.HasPrefix(strings.ToLower(l), StagePrefix) && l > cur {
			cur = l
		}
	}
	return cur
}

// Legal reports whether the state machine has an edge from the stage the
// labels carry to the given stage.
func Legal(labels []string, to string) bool {
	for _, next := range legal[Stage(labels)] {
		if next == to {
			return true
		}
	}
	return false
}

// transition checks the edge and returns the labels to remove (every stage
// label the issue carries) so the new stage is the only one.
func transition(ref Ref, labels []string, to string) (remove []string, err error) {
	if !Legal(labels, to) {
		return nil, &ErrIllegalTransition{Ref: ref, Current: Stage(labels), To: to}
	}
	for _, l := range labels {
		if strings.HasPrefix(strings.ToLower(l), StagePrefix) && l != to {
			remove = append(remove, l)
		}
	}
	return remove, nil
}

// hasLabel reports whether labels carries want, case-insensitively.
func hasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(l, want) {
			return true
		}
	}
	return false
}

// holdLabel returns the first hold label the issue carries: anything with
// "hold" in it, a do-not-merge label or a hive-pause/ label.
func holdLabel(labels []string) string {
	for _, l := range labels {
		low := strings.ToLower(l)
		if strings.Contains(low, "hold") || strings.HasPrefix(low, "do-not-merge") || strings.HasPrefix(low, HoldLabelPrefix) {
			return l
		}
	}
	return ""
}
