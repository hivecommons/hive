package automerge

import (
	"context"
	"sort"
	"strings"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Keeping another merger off the pull requests a merge train will land
// (hivecommons/hive#27720). On a repository where Prow Tide merges on the
// `lgtm` and `approved` labels, an owner's approval of a train member went
// straight to Tide: the member merged by itself within the minute, the base
// moved, and the train was thrown away.
//
// The label hgithub.TrainTideHoldLabel means one thing: this pull request is
// in line for a merge train, and the hive will land it. Tide's query lists
// the label under missingLabels, and an approval of a pull request that
// wears it does not write `approved`.
//
// Who wears it. A pull request on a base the hive lands with trains, that
// the hive may label, and that is either ready to merge (stage 080, 095 or
// 100, with no hold or human-merge label), in line (automerge_train_line.go:
// the hive found it ready, or it is approved), a member of the open train, or
// the train pull request itself. Only a pull request the train carries wears it
// without a time limit. "May label" is the write-back gate's
// answer for a stage label on that pull request. A pull request the hive
// may not label never wears it, is never seated in a train
// (trainPRMemberEligible), and keeps the ordinary path, Tide included.
//
// Taking it off is never refused. The hive only puts the label where the
// gate allows, and what the hive put on it may always take off again: when
// the pull request leaves the merge stages, when the base is no longer
// landed by trains, and when the lanes stop for the repository
// (releaseTrainHoldLabels). A label the hive could put on and not take off
// would block the pull request for good.
//
// The decision is made from the pull request's own labels and base, never
// from one lane's plan, so the lanes that list the same pull request agree
// and do not undo each other.

// The label writes one lane pass makes are bounded, additions and removals
// apart, so neither starves the other. A base that turns the setting on or
// off with many ready pull requests catches up over a few passes.
const (
	trainHoldLabelAddsPerPass     = 20
	trainHoldLabelRemovalsPerPass = 20
)

// trainHoldLabelWriter is the transport's label surface. Both methods
// re-read the item first, so a label another writer changed since the
// listing is not written twice.
type trainHoldLabelWriter interface {
	AddLabelsFresh(ctx context.Context, repo string, number int, labels ...string) error
	RemoveLabelsFresh(ctx context.Context, repo string, number int, labels ...string) error
}

// trainHoldItem is the write-back gate's view of pr for the hold label.
func trainHoldItem(pr *gh.PullRequest) writeback.Item {
	labels := labelNames(pr.Labels)
	return writeback.Item{
		Number: pr.GetNumber(), IsPR: true, Author: hgithub.SafeGetLogin(pr.GetUser()), Labels: labels,
		CreatedAt: pr.GetCreatedAt().Time, HiveAuthored: hasLabel(labels, selfSatisfyAuthorHive),
	}
}

// trainHoldLabelable reports whether the hive may put the hold label on pr.
// It asks the write-back gate without recording a refusal: this is asked on
// every pass for every candidate, and a "no" here is a routing answer, not
// a write that was held back. A transport with no label surface has no
// label to protect anything with, and nothing is refused for that.
func (c *Engine) trainHoldLabelable(ctx context.Context, repo string, pr *gh.PullRequest) bool {
	if c == nil || pr == nil {
		return false
	}
	if _, ok := c.transport.(trainHoldLabelWriter); !ok {
		return true
	}
	gate := c.writebackGate()
	item := trainHoldItem(pr)
	if t, ok := c.transport.(hiveAppliedStageTransport); ok && gate.BackfillHolds(repo, item) {
		item.HiveAppliedStage = t.HiveAppliedStageLabels(ctx, repo, pr.GetNumber(), item.Labels)
	}
	return gate.Decide(repo, item, writeback.KindStageLabel).Allowed
}

// trainHoldReady reports whether pr is at a merge stage with nothing that
// makes its merge a person's: the pull requests a lane would seat.
func trainHoldReady(pr *gh.PullRequest) bool {
	labels := labelNames(pr.Labels)
	return !pr.GetDraft() && selfSatisfyStageSkipReason(labels, false) == "" && selfSatisfyExcludedLabel(labels) == ""
}

// trainHoldWanted reports whether pr should wear the hold label, before the
// question whether the hive may label it: the hive lands its base with
// trains, and it is ready to merge or part of the train that is open (a
// member, or the train pull request itself).
func trainHoldWanted(pr *gh.PullRequest, lands bool, open *trainPRSession) bool {
	if pr == nil || !lands || pr.GetState() != "open" {
		return false
	}
	return trainCarries(open, pr.GetNumber()) || trainHoldReady(pr)
}

// trainCarries reports whether number is the open train pull request itself or
// one of its members.
func trainCarries(open *trainPRSession, number int) bool {
	if open == nil {
		return false
	}
	if number == open.Number {
		return true
	}
	for _, m := range open.Members {
		if m.PR == number {
			return true
		}
	}
	return false
}

func trainHoldWorn(pr *gh.PullRequest) bool {
	for _, l := range pr.Labels {
		if strings.EqualFold(l.GetName(), hgithub.TrainTideHoldLabel) {
			return true
		}
	}
	return false
}

// trainPRLandsBase reports whether the hive lands owner/repo#base with
// train pull requests right now: the engine serves the base, or a train is
// open on it.
func (c *Engine) trainPRLandsBase(owner, repo, base string) bool {
	return c.trainPRServesBase(owner, repo, base) || c.trainPRSessionFor(trainPRSessionKey(owner, repo, base)) != nil
}

// noteTrainHoldLabelled remembers that a repository may carry hold labels,
// so the lanes' stop cleans them up once (releaseTrainHoldLabels).
func (c *Engine) noteTrainHoldLabelled(owner, repo string, labelled bool) {
	st := &c.memory().trainPR
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.holdLabelled == nil {
		st.holdLabelled = map[string]bool{}
	}
	st.holdLabelled[strings.ToLower(owner+"/"+repo)] = labelled
}

// reconcileTrainHoldLabels puts the hold label on the pull requests of prs
// that should wear it and that the hive may label, and takes it off the
// ones that should not wear it.
func (c *Engine) reconcileTrainHoldLabels(ctx context.Context, plan *mergeTrainPlan, prs []*gh.PullRequest) {
	if c == nil || plan == nil || c.observeOnly {
		return
	}
	writer, ok := c.transport.(trainHoldLabelWriter)
	if !ok {
		return
	}
	full := plan.owner + "/" + plan.repo
	var add, remove []int
	lands := map[string]bool{}
	for _, pr := range prs {
		if pr == nil || pr.GetNumber() <= 0 {
			continue
		}
		base := pr.GetBase().GetRef()
		if _, known := lands[base]; !known {
			lands[base] = base != "" && c.trainPRLandsBase(plan.owner, plan.repo, base)
		}
		has := trainHoldWorn(pr)
		open := c.trainPRSessionFor(trainPRSessionKey(plan.owner, plan.repo, base))
		want := trainHoldWanted(pr, lands[base], open) || (lands[base] && c.trainLineStands(plan.owner, plan.repo, pr))
		if want && !trainCarries(open, pr.GetNumber()) {
			// In line, and not for ever (hivecommons/hive#28920).
			want = c.trainLineHolds(ctx, plan.owner, plan.repo, pr, open)
		}
		switch {
		case has && !want:
			remove = append(remove, pr.GetNumber())
		case want && !c.trainHoldLabelable(ctx, full, pr):
			// Not the hive's to label: it keeps the ordinary path. A label
			// that is on it all the same (the policy changed since) comes off.
			if has {
				remove = append(remove, pr.GetNumber())
			}
		case want && !has:
			add = append(add, pr.GetNumber())
		}
	}
	sort.Ints(add)
	sort.Ints(remove)
	if len(remove) > trainHoldLabelRemovalsPerPass {
		remove = remove[:trainHoldLabelRemovalsPerPass]
	}
	if len(add) > trainHoldLabelAddsPerPass {
		add = add[:trainHoldLabelAddsPerPass]
	}
	for _, number := range remove {
		c.removeTrainHoldLabel(ctx, writer, plan.displayRepo, full, number)
	}
	for _, number := range add {
		// trainHoldLabelable asked the write-back gate for this pull request
		// in the loop above; nothing is added where it said no.
		if err := writer.AddLabelsFresh(ctx, full, number, hgithub.TrainTideHoldLabel); err != nil { // writeback:gated - trainHoldLabelable asked the gate for this pull request above
			c.warn("merge train hold label could not be added", "repo", plan.displayRepo, "pr", number, "error", err)
			continue
		}
		c.noteTrainHoldLabelled(plan.owner, plan.repo, true)
		c.info("merge train hold label", "repo", plan.displayRepo, "pr", number, "label", hgithub.TrainTideHoldLabel, "added", true)
	}
}

// removeTrainHoldLabel takes the hive's own hold label off number. It does
// not ask the write-back gate: the label is only ever put on where the gate
// allowed it, and a mark the hive made must always be the hive's to remove,
// or a change of policy after the add would leave the pull request blocked
// for good.
func (c *Engine) removeTrainHoldLabel(ctx context.Context, writer trainHoldLabelWriter, displayRepo, full string, number int) bool {
	if err := writer.RemoveLabelsFresh(ctx, full, number, hgithub.TrainTideHoldLabel); err != nil { // writeback:gated - the add was gated; the hive may always take its own hold label off again (hivecommons/hive#27720)
		c.warn("merge train hold label could not be removed", "repo", displayRepo, "pr", number, "error", err)
		return false
	}
	c.info("merge train hold label", "repo", displayRepo, "pr", number, "label", hgithub.TrainTideHoldLabel, "added", false)
	return true
}

// releaseTrainHoldLabels takes the hold label off every open pull request
// of a repository whose merge lanes do not run (its auto-merge is off): no
// train will land them, so nothing may keep another merger off them. It
// reads only where this process labelled a pull request, so a repository
// whose auto-merge is off costs no call. A label left by an earlier process
// comes off on the pull request's approval (the approval path) or when the
// lanes run again.
func (c *Engine) releaseTrainHoldLabels(ctx context.Context, displayRepo, owner, repo string) {
	if c == nil || c.gh == nil || c.observeOnly {
		return
	}
	writer, ok := c.transport.(trainHoldLabelWriter)
	if !ok {
		return
	}
	key := strings.ToLower(owner + "/" + repo)
	st := &c.memory().trainPR
	st.mu.Lock()
	labelled := st.holdLabelled[key]
	st.mu.Unlock()
	if !labelled {
		return
	}
	issues, _, err := c.gh.Issues.ListByRepo(ctx, owner, repo, &gh.IssueListByRepoOptions{
		State: "open", Labels: []string{hgithub.TrainTideHoldLabel}, ListOptions: gh.ListOptions{PerPage: trainHoldLabelRemovalsPerPass},
	})
	if err != nil {
		c.debug("merge train hold labels could not be listed", "repo", displayRepo, "error", err)
		return
	}
	clean := len(issues) < trainHoldLabelRemovalsPerPass
	for _, issue := range issues {
		if !c.removeTrainHoldLabel(ctx, writer, displayRepo, owner+"/"+repo, issue.GetNumber()) {
			clean = false
		}
	}
	if clean {
		c.noteTrainHoldLabelled(owner, repo, false)
	}
}
