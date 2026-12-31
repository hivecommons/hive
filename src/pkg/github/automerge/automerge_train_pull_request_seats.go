package automerge

import (
	"sort"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// Which pull requests a train pull request may carry, and the per-pass log
// line that says what was decided (hivecommons/hive#26719).
//
// A train seat used to need a verdict that reads as ready, and a green,
// approved pull request behind a base that requires current heads parks at
// a base-refresh wait, which reads as unknown. So exactly the members the
// train pull request exists for never got a seat. And trains are groups of
// pull requests that share a file, so ready pull requests with no file in
// common were never a batch. On a served base both change here; every other
// base keeps the planner's rules.

// trainPRNotBuiltReason is the wait of a behind head that skipped its
// refresh for a train pull request that was then not built.
const trainPRNotBuiltReason = basePreparationPrefix + "train-pr-not-built"

// trainPRLandableReason reports whether a lane verdict means every gate of
// the lane passed on the head, so a train pull request may carry it: a
// merge, the merge-point hold of a train candidate, a train pull request
// wait, or the wait for a base-refresh slot, which is the last gate before
// the merge point. It is narrower than mergeTrainReadinessOf on purpose: a
// soak or a release hold is ready in a train's order but may not land yet.
func trainPRLandableReason(reason string) bool {
	if mt, ok := prstage.ParseMergeTrain(reason); ok {
		return mt.State == prstage.MergeTrainStateAdmitted
	}
	return reason == "" || reason == basePreparationSlotsInUse ||
		strings.HasPrefix(reason, basePreparationQueuedPrefix) ||
		strings.HasPrefix(reason, prstage.AutoMergeReasonTrainPRPrefix)
}

// trainPRSeatMembers applies the served bases' seat rule to the planner's
// members: a head is ready only on this lane's own landable verdict for it
// (never on a stored stage label or a soak), and when two or more on a base
// are, they are marked TrainPR so they form one train whatever files they
// touch. Members on other bases are left alone. It is called again after
// the planner re-read the members' live state, because a head that moved or
// now conflicts is no longer the one the lane evaluated.
func (c *Engine) trainPRSeatMembers(lane, owner, repo string, members []mergeTrainMember) {
	if c == nil || !c.trainPRPolicy().repoAllowed(owner+"/"+repo) {
		return
	}
	c.noteTrainReadyMembers(lane, owner, repo, members)
	served := map[string]bool{}
	landable := map[string][]int{}
	for i := range members {
		m := &members[i]
		m.TrainPR = false
		if m.Number <= 0 {
			continue
		}
		if _, ok := served[m.Base]; !ok {
			served[m.Base] = c.trainPRServesBase(owner, repo, m.Base)
		}
		if !served[m.Base] {
			continue
		}
		v, ok := c.mergeTrainVerdictFor(lane, owner, repo, m.Number, m.HeadSHA)
		if !ok || !v.landable || strings.HasPrefix(m.Head, hgithub.TrainPRBranchPrefix) {
			if m.Readiness == mergeTrainReadinessReady {
				m.Readiness = mergeTrainReadinessUnknown
			}
			continue
		}
		m.Readiness = mergeTrainReadinessReady
		if !m.Blocked && !m.Fork && !mergeTrainDirty(m.MergeableState) {
			landable[m.Base] = append(landable[m.Base], i)
		}
	}
	for _, list := range landable {
		if len(list) < 2 {
			continue
		}
		for _, i := range list {
			members[i].TrainPR = true
		}
	}
}

// trainPRUnseatMember takes a member that failed its fresh check, or
// conflicts with the combined tree, off its seat: the lane evaluates it on
// its normal path before it can be batched again. Without this the member,
// parked behind the front and so never evaluated, would shrink every batch.
// It writes the verdict itself: noteMergeTrainOutcome would read this
// reason's train-pr prefix as a train pull request wait and seat it again.
func (c *Engine) trainPRUnseatMember(plan *mergeTrainPlan, m trainPRMemberRef, why string) {
	mem := c.memory()
	mem.mergeTrainVerdictsMu.Lock()
	defer mem.mergeTrainVerdictsMu.Unlock()
	if mem.mergeTrainVerdicts == nil {
		mem.mergeTrainVerdicts = map[string]mergeTrainVerdict{}
	}
	mem.mergeTrainVerdicts[mergeTrainVerdictKey(plan.lane, plan.owner, plan.repo, m.PR)] = mergeTrainVerdict{
		sha: m.Head, readiness: mergeTrainReadinessUnready, reason: "train-pr-member:" + why,
	}
}

// noteTrainPRDecision keeps the pass's last decision for base, for
// logTrainPRPass.
func (p *mergeTrainPlan) noteTrainPRDecision(base, decision string) {
	if p.trainPRDecisions == nil {
		p.trainPRDecisions = map[string]string{}
	}
	p.trainPRDecisions[base] = decision
}

// logTrainPRPass logs one INFO line per lane pass and base the setting
// covers: whether the base is served and why not, the front, the ready
// members and what was decided. It says nothing for a repository or base
// the operator did not turn the feature on for.
func (c *Engine) logTrainPRPass(plan *mergeTrainPlan, prs []*gh.PullRequest) {
	if c == nil || plan == nil || c.observeOnly {
		return
	}
	policy := c.trainPRPolicy()
	full := plan.owner + "/" + plan.repo
	open := map[string]int{} // the open pull requests this pass listed, per base
	for _, pr := range prs {
		if base := pr.GetBase().GetRef(); base != "" && policy.baseAllowed(full, base) {
			open[base]++
		}
	}
	bases := make([]string, 0, len(open))
	for base := range open {
		bases = append(bases, base)
	}
	sort.Strings(bases)
	for _, base := range bases {
		front, ready := 0, []int{}
		for i := range plan.groups {
			g := &plan.groups[i]
			if g.Base != base {
				continue
			}
			for _, n := range g.Order {
				if g.members[n].TrainPR {
					ready = append(ready, n)
				}
			}
			if len(ready) > 0 {
				front = g.Front()
				break
			}
		}
		why := c.trainPRNotServedWhy(plan.owner, plan.repo, base)
		decision := plan.trainPRDecisions[base]
		if decision == "" {
			decision = c.trainPRUndecidedWhy(plan, prs, base, why, front)
		}
		c.info("train pull request: pass", "repo", plan.displayRepo, "lane", plan.lane, "base", base,
			"served", why == "", "not_served_why", why, "seen", open[base], "front", front, "ready", ready, "decision", decision)
	}
}

// trainPRUndecidedWhy is the decision of a pass in which no pull request
// reached the train pull request's routing.
func (c *Engine) trainPRUndecidedWhy(plan *mergeTrainPlan, prs []*gh.PullRequest, base, notServed string, front int) string {
	switch {
	case notServed != "":
		return "not built: base not served"
	case !c.mergeTrainPolicyNow().Enabled:
		return "not built: auto_merge.merge_train is off"
	}
	if s := c.trainPRSessionFor(trainPRSessionKey(plan.owner, plan.repo, base)); s != nil {
		return "waiting on open #" + strconv.Itoa(s.Number)
	}
	if front == 0 {
		return "not built: fewer than two pull requests passed every gate of this lane"
	}
	reason := "not evaluated this pass"
	for _, pr := range prs {
		if pr.GetNumber() != front {
			continue
		}
		if v, ok := c.mergeTrainVerdictFor(plan.lane, plan.owner, plan.repo, front, pr.GetHead().GetSHA()); ok {
			reason = "last verdict " + strconv.Quote(v.reason)
			if v.guardBusy {
				reason = "the merge guard was busy at its turn; verdict before that " + strconv.Quote(v.reason)
			}
		}
	}
	return "not built: front #" + strconv.Itoa(front) + " did not reach the merge point (" + reason + ")"
}
