package review

import (
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
)

// Merge approval labels (hivecommons/hive#24965 follow-up: reviewer demand).
//
// A head that already carries the approval that makes it merge-eligible is not
// review work. Before this rule the planner asked the swarm about such a head
// whenever the hive had written no verdict of its own for it: a maintainer's
// `lgtm` on a PR the swarm had never reviewed queued five perspectives, and a
// merge-eligible label on an already-approved PR kept a wait record alive. On a
// hive whose reviewer replicas are at their ceiling that demand is spent for a
// decision a person (or the hive's own approval lane) already made.
//
// Which labels are safe to read as "settled", and why:
//
//   - The configured auto-merge label (governor.labels.automerge, `lgtm` by
//     default) is safe. In a Prow repo Prow strips `lgtm` on any real change
//     and keeps it across a pure rebase (store_tree_hash), which is the
//     repository's own stated meaning of a present `lgtm`
//     (pkg/github/pr_feedback_stale_approval.go), and the hive's own queue
//     action binds it to a head through the `prow/lgtm` commit status. A
//     present label therefore describes the current head.
//   - `approved` is NOT safe and never settles a head. It survives while
//     `lgtm` is gone, which is exactly the state the stale-approval detector
//     recognises as an approval that predates the head.
//   - `reviewer-passed` is not safe as a bare label either: it is a label the
//     reviewer lane leaves behind, and the merge pipeline binds it to a head
//     by the escalation ledger's ReviewerPassedSHA. It settles here only when
//     that recorded SHA is the head being planned (PullRequest.ReviewerPassedHead).
const (
	// MergeApprovalLabelLGTM is Prow's long-standing sign-off label and the
	// hive's default governor.labels.automerge value.
	MergeApprovalLabelLGTM = "lgtm"
	// MergeApprovalLabelApproved is Prow's `approved` label. It is not a
	// head-bound approval (see above) and is deliberately absent from
	// MergeApprovalLabels.
	MergeApprovalLabelApproved = "approved"
	// MergeApprovalLabelReviewerPassed is the reviewer lane's pass label
	// (escalation.ReviewerPassedLabel). It settles a head only with the
	// ledger's matching SHA.
	MergeApprovalLabelReviewerPassed = string(escalation.ReviewerPassedLabel)
)

// MergeApprovalLabels returns the labels that make a PR head merge-eligible on
// their own, for this hive: the configured auto-merge label, defaulting to
// `lgtm`. The list is deduplicated and never includes `approved` or
// `reviewer-passed`, which are not head-bound by the label alone.
func MergeApprovalLabels(autoMergeLabel string) []string {
	queue := strings.TrimSpace(autoMergeLabel)
	if queue == "" {
		queue = config.DefaultAutoMergeLabel
	}
	return []string{queue}
}

// HasMergeApprovalLabel reports whether labels carries one of the head-bound
// merge approval labels for this hive.
func HasMergeApprovalLabel(labels []string, autoMergeLabel string) bool {
	return hasLabelIn(labels, MergeApprovalLabels(autoMergeLabel))
}

// HasReviewerPassedLabel reports whether the reviewer lane's pass label is on
// the PR.
func HasReviewerPassedLabel(labels []string) bool {
	return hasLabelIn(labels, []string{MergeApprovalLabelReviewerPassed})
}

// HoldLabels returns the labels that mark a head the hive is holding, and so
// can never be settled by an approval: the hive's own needs-human label and
// the sentinel alert, plus whatever names this hive configured for them
// (sentinel.label, project.issue_filter.hard_suppress_labels.needs_human). The
// built-in names are always included, so a hive that renamed nothing is
// covered by identity rather than by configuration.
func HoldLabels(configured []string) []string {
	out := []string{config.DefaultSentinelLabel, escalation.NeedsHumanLabel}
	seen := map[string]bool{
		strings.ToLower(config.DefaultSentinelLabel): true,
		strings.ToLower(escalation.NeedsHumanLabel):  true,
	}
	for _, label := range configured {
		key := strings.ToLower(strings.TrimSpace(label))
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, strings.TrimSpace(label))
	}
	return out
}

func hasLabelIn(labels, wanted []string) bool {
	for _, label := range labels {
		for _, want := range wanted {
			if want != "" && strings.EqualFold(strings.TrimSpace(label), want) {
				return true
			}
		}
	}
	return false
}

// SettledForMerge reports whether pr's current head is already settled for
// merge and is therefore not review work. It is true when the head carries a
// head-bound approval, and false in every state that outranks one:
//
//   - the PR is held (PullRequest.Held, the enumeration's hold class), or
//     carries the sentinel alert or needs-human label. A held head is held for
//     a reason a label does not answer.
//   - a maintainer's open change request stands on the head
//     (PullRequest.HumanChangeRequest).
//   - a changes_requested, reject or requires_human aggregate was written for
//     the head. An approve aggregate is settled by definition; an incomplete
//     one is not, because a perspective the hive still owes may yet find a
//     defect.
//
// A head is head-bound-approved when it carries the configured auto-merge
// label, or the reviewer-passed label together with the escalation ledger's
// pass SHA for this exact head.
func SettledForMerge(pr PullRequest, artifact Artifact, autoMergeLabel string, configuredHoldLabels []string) bool {
	if pr.Held || pr.HumanChangeRequest != nil || len(pr.RequestedChanges) != 0 {
		return false
	}
	if hasLabelIn(pr.Labels, HoldLabels(configuredHoldLabels)) {
		return false
	}
	if !HasMergeApprovalLabel(pr.Labels, autoMergeLabel) {
		// A bare reviewer-passed label is not a head-bound approval; only the
		// ledger's SHA for this exact head is (SameHeadSHA("", "") is true, so
		// both ends are required to be present).
		if !HasReviewerPassedLabel(pr.Labels) ||
			strings.TrimSpace(pr.HeadSHA) == "" ||
			strings.TrimSpace(pr.ReviewerPassedHead) == "" ||
			!SameHeadSHA(pr.ReviewerPassedHead, pr.HeadSHA) {
			return false
		}
	}
	agg, ok := artifact.AggregateForBody(pr.Repo, pr.Number, pr.HeadSHA, pr.BodyDigest)
	if !ok {
		return true
	}
	return agg.Verdict == VerdictApprove
}
