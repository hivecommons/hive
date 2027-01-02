package stageengine

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// WorkerContributor is the worker the verdict names for an item a
// contributor's machine may be handed (the listing, the claim).
const WorkerContributor = "contributor"

// WorkerFixer is the worker the verdict names for a pull request the hive
// opened that needs a fix (prFixingWorker).
const WorkerFixer = "fixer"

// WorkerOffer is whether an item is offered to a worker, and to which, as
// the one verdict answers it (hivecommons/hive#28659). It is the worker
// lanes' half of the verdict: the listing, the claim check and the hand-outs
// read it instead of working the answer out again. What only the asking
// worker can settle (its capabilities, its repository scope, its quota)
// stays at the claim and is not part of it.
type WorkerOffer struct {
	// Known is false when the evaluator answered nothing for the item (it
	// abstained): a lane keeps its own answer rather than say an unknown
	// thing.
	Known bool
	// Offered reports that the verdict hands the item to a worker.
	Offered bool
	// Worker is who the verdict hands it to: WorkerContributor, the
	// workflow's own agent profile, or another hive worker ("reviewer",
	// "closer", "rebase", a fixing worker). Empty when it is offered to
	// nobody.
	Worker string
	// Workflow is true when Worker is the bound workflow's own agent
	// profile: the workflow gave the item to its agent, so no contributor
	// lane offers it.
	Workflow bool
	// Reason is why, in the verdict's own words.
	Reason string
}

// ToContributor reports that a contributor may be offered the item.
func (o WorkerOffer) ToContributor() bool {
	return o.Known && o.Offered && o.Worker == WorkerContributor
}

// ToFixQueue reports that the verdict hands the pull request to a worker the
// fix queue serves (hivecommons/hive#28659): the hive's fixer, for a pull
// request the hive opened, or the contributor whose pull request it is.
// Every other answer — a workflow's own agent profile, the reviewer, the
// rebase, a person who is the author, or nobody — is not the fix queue's to
// hand to a relay.
func (o WorkerOffer) ToFixQueue() bool {
	if !o.Known || !o.Offered || o.Workflow {
		return false
	}
	return o.Worker == WorkerFixer || o.Worker == WorkerContributor
}

// WorkerOfferOf reads who is offered an item from its verdict. A workflow
// that hands the item's state to one of its own agent profiles
// (Profile.DispatchFor) names that profile, so the lanes that hand work to
// contributors' machines stop offering an item the workflow gave to its own
// agent (#28638 audit finding 19). It performs no I/O and reads only the
// bundle and the verdict.
func WorkerOfferOf(bundle *workflowmodel.Profile, kind stagelabels.Item, v Verdict) WorkerOffer {
	if v.Stage.Abstain {
		return WorkerOffer{Reason: v.Stage.AbstainReason}
	}
	if v.Ask == nil && v.Hold == nil && !v.Stage.Terminal && bundle != nil && !bundle.BuiltIn && v.Stage.State != "" {
		if target, ok := bundle.DispatchFor(v.Stage.State); ok && target.AppliesTo(offerItemKind(kind)) && strings.TrimSpace(target.Profile) != "" {
			return WorkerOffer{
				Known: true, Offered: true, Worker: target.Profile, Workflow: true,
				Reason: fmt.Sprintf("workflow %s@%s hands %s to its %s profile", bundle.Name, bundle.Version, v.Stage.State, target.Profile),
			}
		}
	}
	// A held item is offered to nobody, whatever else the verdict would do
	// with it: a hold outranks both the ladder's hand-to-worker and a bound
	// workflow's dispatch (the dispatch branch above already refuses to run
	// for one), so the worker the verdict would name never sees it.
	if v.Hold != nil {
		reason := v.Hold.Reason
		if reason == "" {
			reason = v.Next.Reason
		}
		if reason == "" {
			reason = v.Row.Why
		}
		return WorkerOffer{Known: true, Reason: reason}
	}
	if v.Next.Kind == ActionHandToWorker && strings.TrimSpace(v.Next.Worker) != "" {
		return WorkerOffer{Known: true, Offered: true, Worker: v.Next.Worker, Reason: v.Next.Reason}
	}
	reason := v.Next.Reason
	switch {
	case v.Ask != nil && v.Ask.Question != "":
		reason = v.Ask.Question
	case reason == "":
		reason = v.Row.Why
	}
	return WorkerOffer{Known: true, Reason: reason}
}

func offerItemKind(kind stagelabels.Item) workflowmodel.ItemKind {
	if kind == stagelabels.PRItem {
		return workflowmodel.KindPR
	}
	return workflowmodel.KindIssue
}
