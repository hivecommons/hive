// Package contributorqueue is the claim/submit state machine behind the
// contributor MCP (hivecommons/hive#25283, #25286): how an external agent
// lists, claims, heartbeats, submits, releases and parks Hive work.
//
// GitHub stays the source of truth. Every tool call here lands as a visible
// artifact on the issue: a stage label, the `hive/claimed-by-human` label
// every human-principal claim wears (pkg/claims), a ledger comment carrying
// `<!-- contributor-claim: <agent>:<expiry> -->` and the canonical
// `<!-- hive:claim kind=contributor -->` record the hive's issue reconciler
// reads, a PR link. The Store interface is the only GitHub writer, and its
// stage writes must go through stagelabels.Enforce (ADR-0025's single
// writer; see stage-labels.md "One writer"). The service performs no merge,
// no approval and never adds `approved-direction`.
//
// The stage labels are the state machine. A tool call that would move an
// issue along an edge the machine does not have is refused with
// *ErrIllegalTransition naming the current stage, so an agent sees where
// the issue really is instead of guessing from a failed write.
package contributorqueue

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Stage labels the contributor MCP reads and writes, spelled by
// pkg/stagelabels' Table so a renamed or retired stage cannot be
// re-declared here. They are the full hive's queue vocabulary, so a
// transition made here is one the hive's issue reconciler would derive
// from the same facts (the ledger's hive:claim record, the PR link, the
// needs-human label).
var (
	StageActionable   = stagelabels.Actionable.Label()
	StageClaimed      = stagelabels.Claimed.Label()
	StagePRInProgress = stagelabels.PRInProgress.Label()
	StageCoveredByPR  = stagelabels.CoveredByPR.Label()
	// StageNeedsDecision is the issue-side park, stage/045-needs-decision:
	// where report_blocked with needs_human leaves an issue. (stage/090 is
	// a PR-only stage since hivecommons/hive#12528 and is never written.)
	StageNeedsDecision = stagelabels.IssueNeedsDecision.Label()
	// The PR review stages. An issue never carries one through these tools
	// (it stays at 040 while its PR moves, stage-labels.md "the PR takes
	// over"); they are named so a refusal can say where an item is.
	StageReviewPending          = stagelabels.ReviewPending.Label()
	StageFixing                 = stagelabels.Fixing.Label()
	StageAwaitingMergeAdmission = stagelabels.AwaitingMergeAdmission.Label()
	StageMergeQueue             = stagelabels.MergeQueue.Label()
)

const (
	// StagePrefix opens every stage label.
	StagePrefix = stagelabels.Prefix
	// ClaimedByLabel is the "who" label a contributor-MCP claim wears. An
	// external agent acts for its human sponsor, so by the one-rule label
	// vocabulary (pkg/claims, owner decision 2026-10-19) it wears the
	// generic human label; the agent identity lives in the ledger marker,
	// never in a label. Every hive consumer that clears or migrates
	// claimed-by labels already knows this one.
	ClaimedByLabel = claims.ClaimedByHumanLabel
	// ClaimedByPrefix opens every hive/claimed-by-<kind> label.
	ClaimedByPrefix = claims.ClaimedByPrefix
	// ApprovedDirectionLabel is the maintainer's go-ahead list_tasks requires
	// by default. Nothing here ever adds it.
	ApprovedDirectionLabel = "approved-direction"
	// NeedsHumanLabel is the plain park label that derives StageNeedsDecision.
	NeedsHumanLabel = "needs-human"
	// BlockedLabel is the workflow park a blocked verdict's relay applies
	// (bin/contributor-relay.js markIssueBlocked) and the hive's blocked
	// sweep lifts when what the issue waits on settles — for an outside
	// event, on the marker's recheck date. An issue carrying it stays
	// stage/010-actionable (the block does not move the stage), so the
	// queue must read the label itself or keep offering work no agent can
	// do (hivecommons/hive#29523). Keep the spelling in sync with
	// github.BlockedLabel and the dashboard's blockedWorkflowLabel, which
	// the contribute skip-label default set also always includes.
	BlockedLabel = "blocked"
	// HiveLiteActionableLabel pools an issue for hive-lite's own workers. A
	// claim removes it so hive-lite does not work the item in parallel; a
	// release, report_blocked without needs_human, or a Reap by the writer
	// that made the claim restores it. ReapRepo and a claim rebuilt after a
	// restart do not: nothing on the issue records whether the claim took
	// the label off.
	HiveLiteActionableLabel = "hive-lite/actionable"
	// HoldLabelPrefix opens the hive-scoped hold labels.
	HoldLabelPrefix = "hive-pause/"
)

// legal lists, for each issue stage, the stages a contributor MCP tool may
// move it to. Every edge is one docs/labels-and-control-signals/
// stage-labels.md draws for an issue: 010→020 (claim), 020→030/040 and
// 030→040 (PR under way / opened), 020→010 and 030→010 (released, or the
// claim or start mark lapsed with no PR), 045→010 (un-park), and the park
// to 045 that the needs-human label derives from any working stage. Past
// 040 the PR takes over and the issue stays put, so 040 has no edge here
// and no PR stage (050 onwards) appears at all.
var legal = map[stagelabels.Stage][]stagelabels.Stage{
	stagelabels.Actionable:         {stagelabels.Claimed},
	stagelabels.Claimed:            {stagelabels.PRInProgress, stagelabels.CoveredByPR, stagelabels.Actionable, stagelabels.IssueNeedsDecision},
	stagelabels.PRInProgress:       {stagelabels.CoveredByPR, stagelabels.Actionable, stagelabels.IssueNeedsDecision},
	stagelabels.CoveredByPR:        {},
	stagelabels.IssueNeedsDecision: {stagelabels.Actionable},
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

// Stage returns the issue's current stage label in its canonical spelling,
// or "" when it carries none the Table knows. An issue with several stage
// labels reports the furthest along, because that is the one Hive's lanes
// act on (stagelabels.Current).
func Stage(labels []string) string {
	return stagelabels.Current(labels).Label()
}

// Legal reports whether the state machine has an edge from the stage the
// labels carry to the given stage label.
func Legal(labels []string, to string) bool {
	want, ok := stagelabels.StageOfLabel(to)
	if !ok {
		return false
	}
	for _, next := range legal[stagelabels.Current(labels)] {
		if next == want {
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
	return stageLabelsExcept(labels, to), nil
}

// stageLabelsExcept returns every stage label in labels other than keep.
func stageLabelsExcept(labels []string, keep string) []string {
	var out []string
	for _, l := range labels {
		if strings.HasPrefix(strings.ToLower(l), StagePrefix) && !strings.EqualFold(l, keep) {
			out = append(out, l)
		}
	}
	return out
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
		if strings.Contains(low, "hold") || strings.HasPrefix(low, stagelabels.DoNotMergeLabel) || strings.HasPrefix(low, HoldLabelPrefix) {
			return l
		}
	}
	return ""
}
