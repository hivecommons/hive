package forge

// Facts a forge's adapter reports (hivecommons/hive#28760). A workflow
// model's lineage block may declare that it assumes one of these facts
// ("approvals by role", …); whoever binds or imports the model asks the
// target repository's adapter, through ReportsFact, whether the forge
// offers it, and warns when it does not. The answer comes from the
// adapters here, never from a list of forge names in a caller: adding a
// capability to an adapter means adding it to that adapter's facts.

// Fact is one forge capability an adapter reports about a repository's
// items. The string is the vocabulary shared with
// workflowmodel.LineageAssumption.Fact.
type Fact string

const (
	// FactApprovalsByRole: approvals on a change request are counted by a
	// role, so a workflow may ask for "the code owners' approval" without
	// naming people. GitHub reports it through branch protection's
	// required code-owner reviews.
	FactApprovalsByRole Fact = "approvals by role"
	// FactApprovalsByLabel: approvals are carried by conventional labels
	// (lgtm, approved) the forge itself does not interpret. The Gitea
	// family's review gate works this way (gitea_review_gate.go).
	FactApprovalsByLabel Fact = "approvals by label"

	// The rest are what hive-default assumes (hivecommons/hive#28654). Only the
	// GitHub adapter reports them so far.

	// FactAppIdentity: the hive can act as an installed app with a login of its own.
	FactAppIdentity Fact = "acts as an installed app"
	// FactQueueMerge: a merge can be left to a queue bot that reads
	// labels, or to the forge's own merge queue.
	FactQueueMerge Fact = "merges through a queue"
	// FactRequiredChecks: the forge says which checks must pass.
	FactRequiredChecks Fact = "says which checks are required"
	// FactCheckRuns: checks have runs, jobs and logs, and a run can wait
	// for approval.
	FactCheckRuns Fact = "checks have runs, jobs and logs"
	// FactMergeBlockReason: the forge says why a change request cannot
	// merge: behind, blocked or in conflict.
	FactMergeBlockReason Fact = "says why a change request cannot merge"
	// FactRoleFromWriteAccess: a person's role follows from write access to
	// the repository.
	FactRoleFromWriteAccess Fact = "role follows write access"
	// FactApprovalNamesCommit: an approval names the commit it was given
	// on, so a newer commit is known to be unapproved.
	FactApprovalNamesCommit Fact = "approvals name their commit"
	// FactCodeOwnersFile: code owners are read from a file in the repository.
	FactCodeOwnersFile Fact = "code owners come from a file"
	// FactCIPaths: CI definitions live under known paths, so a change to
	// them can be told apart.
	FactCIPaths Fact = "CI definitions live under known paths"
	// FactMergeStrategyMerge, FactMergeStrategySquash and
	// FactMergeStrategyRebase: the adapter's merge path accepts that
	// forge-neutral strategy (MergeStrategyMerge & co). A workflow
	// model's stream may declare one of them as its merge method
	// (hivecommons/hive#28729); a strategy the target forge's adapter
	// does not report is warned about at bind or import time and the
	// merge is left to a person. The fact is per forge kind: whether one
	// repository allows a method in its own settings is the
	// repository's business, below this surface.
	FactMergeStrategyMerge  Fact = "merge strategy merge"
	FactMergeStrategySquash Fact = "merge strategy squash"
	FactMergeStrategyRebase Fact = "merge strategy rebase"
)

// mergeStrategyFacts are the three merge-strategy facts every adapter
// reports whose merge path accepts all three strategies. An adapter that
// refuses one drops it here, and a workflow stream naming it gets the
// warning.
var mergeStrategyFacts = []Fact{FactMergeStrategyMerge, FactMergeStrategySquash, FactMergeStrategyRebase}

// MergeStrategyFact returns the fact a stream's merge method reports
// (workflowmodel's merge/squash/rebase spellings), or "" for a method
// outside the neutral vocabulary.
func MergeStrategyFact(method string) Fact {
	switch method {
	case string(MergeStrategyMerge):
		return FactMergeStrategyMerge
	case string(MergeStrategySquash):
		return FactMergeStrategySquash
	case string(MergeStrategyRebase):
		return FactMergeStrategyRebase
	}
	return ""
}

// adapterFacts are the facts each adapter reports today. An adapter with no
// entry reports nothing yet, which is an honest answer, not a refusal: a
// workflow assuming a fact such a forge does not offer gets a warning, not
// a rejection.
var adapterFacts = map[Kind][]Fact{
	KindGitHub:  githubFacts,
	KindGitLab:  gitlabFacts,
	KindGitea:   giteaFacts,
	KindForgejo: forgejoFacts,
}

// Facts returns the facts kind's adapter reports, in a stable order.
func Facts(kind Kind) []Fact {
	facts := adapterFacts[normalizeKind(kind)]
	out := make([]Fact, len(facts))
	copy(out, facts)
	return out
}

// ReportsFact reports whether kind's adapter offers fact. An unknown kind
// reports nothing.
func ReportsFact(kind Kind, fact Fact) bool {
	for _, f := range adapterFacts[normalizeKind(kind)] {
		if f == fact {
			return true
		}
	}
	return false
}

// normalizeKind folds the empty kind onto GitHub, the same default
// NewForge takes.
func normalizeKind(kind Kind) Kind {
	if kind == "" {
		return KindGitHub
	}
	return kind
}
