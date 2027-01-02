package dashboard

import (
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/review/pipeline"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// stageTrackerForkTakeoverHeld is the row's held fact for the fork takeover
// rule (automerge's ForkTakeoverFacts.Held, hivecommons/hive#29441): a hold a
// person stands behind. Every hold-class label counts, except the hive's own
// gate labels (`ready-for-review`, `decision-needed`) the store's provenance
// proves the hive itself applied — the hold guard's re-hold after a branch
// moved under an approval, a decision gate's park. Those are the hive's own
// parks: the engine takes the fork over through them (the takeover only opens
// a copy PR; the copy still goes through review), so the row must not ask a
// person to clear what the hive no longer reads. A gate label the record
// cannot attribute to the hive stays a person's (fail toward the person), and
// so does every other hold-class label, matching the engine's actor read
// (automerge forkTakeoverHeld).
func stageTrackerForkTakeoverHeld(labels []string, hiveID string, rec stagelabels.Record, hasRec bool) bool {
	// The draft mirror is a bot's park, never a person's hold; the engine's
	// own hold predicate does not count it either.
	holds := slices.DeleteFunc(holdLabels(labels, hiveID), func(l string) bool {
		return strings.EqualFold(strings.TrimSpace(l), prowWIPLabel)
	})
	if len(holds) == 0 {
		return false
	}
	var hiveGate string
	if hasRec && rec.Hold != nil && rec.Hold.SelfImposed() && github.IsHiveGateLabel(rec.Hold.LabelOrHold()) &&
		slices.ContainsFunc(holds, func(l string) bool { return strings.EqualFold(strings.TrimSpace(l), rec.Hold.LabelOrHold()) }) {
		hiveGate = strings.TrimSpace(rec.Hold.LabelOrHold())
	}
	for _, l := range holds {
		if !github.IsHiveGateLabel(l) {
			return true
		}
		if hiveGate == "" || !strings.EqualFold(strings.TrimSpace(l), hiveGate) {
			return true
		}
	}
	return false
}

// forkTakeoverGuard is the guard the adoption engine refuses this fork's
// takeover for (automerge.ForkTakeoverFacts, the engine's own rule), as far as
// the row carries its facts; "" when none stands.
func forkTakeoverGuard(it StageTrackerItem, held bool) automerge.ForkTakeoverGuard {
	return automerge.ForkTakeoverFacts{
		WorkflowFiles:     it.WorkflowPath,
		Sentinel:          it.SentinelAlert,
		Held:              held,
		Unauthorized:      it.UnauthorizedStep != "" || stageTrackerHasLabel(it.Labels, stagelabels.UnauthorizedLabel),
		NoMaintainerEdits: !it.MaintainerCanModify,
	}.Refusal()
}

// forkTakeoverOpen reports a fork pull request the engine may take over. An
// adopted row is not one: an adoption the hive already holds has its own
// re-home path.
func forkTakeoverOpen(it StageTrackerItem, held bool) bool {
	return it.Kind == "pr" && !it.Adopted && it.FromFork && forkTakeoverGuard(it, held) == ""
}

// stageTrackerTakeoverRefused is the guard a row must name instead of
// promising a takeover (hivecommons/hive#29176): the security flag on a fork
// pull request that is back with its author or parked, or any guard on one the
// engine already refused and parked at 085.
func stageTrackerTakeoverRefused(it StageTrackerItem) automerge.ForkTakeoverGuard {
	if it.Kind != "pr" || !it.FromFork || it.Adopted || it.AdoptionQueued || it.takeoverDue {
		return ""
	}
	switch it.Stage {
	case trackerNumberNeedsDecision, stagelabels.NeedsAuthor.Number(), stagelabels.ReturnedToContributor.Number():
		if stageTrackerSentinelHeld(it) {
			return automerge.ForkTakeoverSentinel
		}
	}
	if stageTrackerForkRefusedPark(it) {
		return forkTakeoverGuard(it, false)
	}
	return ""
}

// stageTrackerTakeoverStep is what a person does about the security flag that
// keeps the hive off a fork pull request, for the one rule; "" on other rows.
func stageTrackerTakeoverStep(it StageTrackerItem) string {
	if stageTrackerTakeoverRefused(it) != automerge.ForkTakeoverSentinel {
		return ""
	}
	return takeoverFlaggedStep
}

const takeoverFlaggedStep = "look at the security flag and remove its label if the change is safe: until then the hive neither updates this branch nor takes it over"

// stageTrackerForkRefusedPark reports a fork pull request parked at 085
// because the hive may not finish it on its author's branch.
func stageTrackerForkRefusedPark(it StageTrackerItem) bool {
	return it.Stage == trackerNumberNeedsDecision && strings.TrimSpace(it.Reason) == stagelabels.LaneReasonAdoptionStalledPrefix+stagelabels.AdoptBlockedForkRehomeRefused
}

// forkTakeoverInReachFor builds the ownership hook that tells a needs-human
// labelled fork PR the hive can now supersede. org qualifies a bare
// repository name the snapshot carries. A nil store, a head with no record,
// an adopted head, a workflow-path fence, a sentinel alert or an unauthorized
// step leaves the PR a person's, and so does a hive with adoption off: its
// engine supersedes nothing. The ownership pass has already handled holds,
// and what the review and the checks say of the head
// (forkTakeoverRefusedOnHead), before calling this hook.
func forkTakeoverInReachFor(store *stagelabels.Store, org, sentinelLabel string, server *Server) func(github.PullRequest) bool {
	if store == nil {
		return nil
	}
	if sentinelLabel == "" {
		sentinelLabel = config.DefaultSentinelLabel
	}
	return func(pr github.PullRequest) bool {
		if !server.stageAdoptionEnabled() {
			return false
		}
		head := strings.TrimSpace(pr.HeadSHA)
		if !pr.FromFork || !pr.MaintainerCanModify || head == "" {
			return false
		}
		rec, ok := forkTakeoverRecord(store, pr.Repo, org, pr.Number)
		if !ok || !rec.ForkRehomeRefused(head) {
			return false
		}
		row := StageTrackerItem{
			Kind: "pr", FromFork: pr.FromFork, MaintainerCanModify: pr.MaintainerCanModify,
			Adopted:       rec.Adopted(head) || rec.AdoptedInPlace(),
			WorkflowPath:  stageTrackerWorkflowPathHeld(rec.Reason, rec, true),
			SentinelAlert: stageTrackerHasLabel(pr.Labels, sentinelLabel),
			Labels:        pr.Labels,
		}
		row.UnauthorizedStep, _ = stageTrackerUnauthorized(rec.Reason)
		// The reach check runs twice on purpose: this first pass is a cheap
		// early-out that skips the sentinel verifier's GitHub read below
		// for a row that can never be in reach, and the second re-checks
		// after that read, because a live sentinel alert it finds on the
		// head flips the row out of reach.
		if !forkTakeoverOpen(row, false) {
			return false
		}
		if server != nil {
			if verifier, err := server.reviewEvidenceVerifier(); err == nil {
				repo := pr.Repo
				if !strings.Contains(repo, "/") && org != "" {
					repo = org + "/" + repo
				}
				row.SentinelAlert, _, _, _ = server.stageTrackerSentinel(&verifier, repo, pr.Number, head, pr.Labels)
			}
		}
		return forkTakeoverOpen(row, false)
	}
}

// forkTakeoverRefusedOnHead reports a head the engine's takeover refuses for
// what the review or the checks say of it (forkRehomeSupersedeEligible): the
// verdict hands the head to a person, or every red check refuses the PR only
// for being from a fork. The engine would refuse that head on every pass, so
// the row stays a person's instead of waiting on a supersede that never comes.
// The engine still takes a fork-guarded head whose stage reason is another
// ask; that reason is not read here, so such a row errs toward the person.
func (e ownershipEnv) forkTakeoverRefusedOnHead(pr github.PullRequest) bool {
	if len(pr.ForkGuardChecks()) > 0 {
		return true
	}
	current, _ := pipeline.HeadVerdict(e.reviewVerdicts, github.ReviewQueueEntry{
		Repo: github.ReviewQueueFullRepo(pr.Repo, e.reviewSwarm.org), Number: pr.Number, HeadSHA: pr.HeadSHA,
	})
	return pipeline.RequiresHuman(current) || (current != nil && current.DecisionRequested)
}

// forkTakeoverRecord reads the stage record under either spelling the
// snapshot may carry for the repository.
func forkTakeoverRecord(store *stagelabels.Store, repo, org string, number int) (stagelabels.Record, bool) {
	if rec, ok := store.Get(stagelabels.Key(repo, number)); ok {
		return rec, true
	}
	repo = strings.TrimSpace(repo)
	org = strings.TrimSpace(org)
	if org == "" || repo == "" || strings.Contains(repo, "/") {
		return stagelabels.Record{}, false
	}
	return store.Get(stagelabels.Key(org+"/"+repo, number))
}

// forkRehomeTakeoverWaitReason is the wait for a fork PR the hive's supersede
// now carries. It names the actor (the hive) so the row never reads as a
// decision still owed by a person.
const forkRehomeTakeoverWaitReason = "The hive declined to re-home this fork once; its fork now allows maintainer edits, so the hive supersedes it with its own PR carrying the author's commits. Nothing here needs a person."
