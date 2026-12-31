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
)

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
