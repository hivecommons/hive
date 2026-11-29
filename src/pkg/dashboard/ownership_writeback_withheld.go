package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

// A pull request whose next hive step the write-back gate withholds: it
// carries none of the repo's opt-in labels, and at the repo's autonomy level
// the gate refuses the step without one. Two steps reach a person this way.
// The automerge sweep's merge path, whose branch update and merge the gate
// contains, so the serialized lane refuses a green, approved PR every pass
// and no Hive lane lands it; and the dependency-bot sweep's hand-off to a
// person after its grace (the needs-human comment and label), so a red bot
// PR is never labelled. Either way the hive can neither move the PR nor say
// so on GitHub, and before this rule it reached no one: the first read as
// "merges on its own", the second was in no inbox at all. With this rule the
// stored decision comes first on the Overview card, so neither prints "merges
// on its own" there.
//
// The writers note each refusal in the withheld ledger
// (writeback.SharedWithheld). The merge classifier attaches a merge refusal
// to an eligible verdict, and this rule reads that, or a withheld hand-off
// from the ledger, and makes the PR the owner's turn with the step a person
// can take. It is display only: it changes no gate, verdict or stage, the
// stage engine still reads the lane's refusal as it always did (080 for a
// green, approved head), and nothing is written.

// OwnershipReasonWritebackWithheld: the write-back gate withholds the PR's
// next hive step (the sweep merge, or the dependency-bot hand-off) for want
// of an opt-in label at this autonomy level.
const OwnershipReasonWritebackWithheld = "writeback_withheld"

func init() {
	ownershipReasonVerbs[OwnershipReasonWritebackWithheld] = OwnershipVerbReview
}

// dashboardWithheldLedger is the ledger the your-turn decision reads; a test
// replaces it.
var dashboardWithheldLedger = writeback.SharedWithheld

// writebackWithheldFor is the ownership pass's ledger read for a listed PR:
// a withheld dependency-bot hand-off for its current head. Only hand-offs
// are read here: a merge refusal reaches the decision only through the
// verdict the classifier attached it to (MergeVerdict.WritebackWithheld),
// which it does for an eligible verdict alone. A short repo name is
// qualified with org, as abandonedPRFor does.
func writebackWithheldFor(org string) func(pr github.PullRequest) (writeback.Withheld, bool) {
	return func(pr github.PullRequest) (writeback.Withheld, bool) {
		ledger := dashboardWithheldLedger()
		head := strings.TrimSpace(pr.HeadSHA)
		if ledger == nil || pr.Number <= 0 || head == "" {
			return writeback.Withheld{}, false
		}
		repo := strings.TrimSpace(pr.Repo)
		if !strings.Contains(repo, "/") && strings.TrimSpace(org) != "" {
			repo = strings.TrimSpace(org) + "/" + repo
		}
		w, ok := ledger.ForStep(repo, pr.Number, writeback.WithheldStepHandoff, head, pr.Labels)
		if !ok || !strings.EqualFold(strings.TrimSpace(w.Head), head) {
			return writeback.Withheld{}, false
		}
		return w, true
	}
}

// prWritebackWithheldOwnership is the your-turn decision for a PR whose next
// hive step the gate withholds: the merge refusal the classifier attached to
// the verdict, else a withheld hand-off for this head from the ledger. A
// draft and the hive's own PR (which the gate never withholds) are left
// alone, and so is a PR that now carries one of the opt-in labels the
// refusal named: a person just labelled it, and the gate allows the step.
// It changes no stage, verdict or label and writes nothing.
func prWritebackWithheldOwnership(pr github.PullRequest, verdict *github.MergeVerdict, env ownershipEnv) (Ownership, bool) {
	if pr.Draft || prAgentRole(pr) != "" || pr.HiveAttributed || pr.AppAuthored {
		return Ownership{}, false
	}
	var w writeback.Withheld
	found := false
	if verdict != nil && verdict.WritebackWithheld != nil && verdict.HandMerge {
		w, found = *verdict.WritebackWithheld, true
	} else if env.writebackWithheld != nil {
		w, found = env.writebackWithheld(pr)
	}
	if !found || w.OptedIn(pr.Labels) {
		return Ownership{}, false
	}
	return yourTurn(OwnershipReasonWritebackWithheld, writebackWithheldReason(pr, w)), true
}

// writebackWithheldReason is the decision's reason: the person's step, the
// rebase box named on a dependency bot's PR.
func writebackWithheldReason(pr github.PullRequest, w writeback.Withheld) string {
	text := writeback.WithheldStepText(w.Reason, w.OptInLabels, github.DependencyBotBranch(pr.HeadRef, pr.Author))
	return strings.ToUpper(text[:1]) + text[1:]
}
