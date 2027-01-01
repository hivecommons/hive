package dashboard

import (
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Three kinds of pull request the hive may not merge by itself are known only
// to what holds them back (hivecommons/hive#27747): a forward-merge, an
// ADOPTERS-file change and the level gate. This file states them to the one
// rule, so a ready one asks for the merge by name. Nothing here opens or
// closes a merge gate: it only changes what the row asks.
//
// The repository's own level and auto-merge switch are stated here too
// (hivecommons/hive#28678): below the level where the hive merges no lane
// runs to give a reason, so without it a ready row would promise a merge
// queue that never takes it.

// stageTrackerSetMergeKinds records on a pull request row what its head,
// labels, checks and lane record say about those kinds.
func stageTrackerSetMergeKinds(it *StageTrackerItem, pr github.PullRequest, ci *github.PRCIActivity, labels []string, hiveID string, rec stagelabels.Record) {
	it.forwardMerge = !pr.FromFork && github.IsForwardMergeHead(pr.HeadRef)
	it.signOffRed = stageTrackerSignOffRed(ci, pr.HeadSHA)
	it.laneMergeKind = askpolicy.MergeKind(rec.MergeKindFor(pr.HeadSHA))
	it.laneTakesAuthor = rec.LaneAcceptsAuthor(pr.HeadSHA, time.Now())
	it.levelGateOnly = it.Hold == nil && stageTrackerLevelGateOnly(labels, hiveID)
}

// mergeLaneTrustsAuthor asks the merge lanes' own rule about a pull request's
// author. The lanes note their answer per head as well (LaneAcceptsAuthor), but
// a head they have not evaluated yet, or could not for as long as another merge
// to its base was in flight, carries no note; the author is no outsider for it
// (hivecommons/hive#28236).
func (s *Server) mergeLaneTrustsAuthor(repo, author string) bool {
	return s != nil && s.deps != nil && s.deps.MergeLaneTrustsAuthor != nil && author != "" && s.deps.MergeLaneTrustsAuthor(repo, author)
}

// stageTrackerSignOffWaiver is the sentence on the "dco" success status that
// Copilot PR Automation posts on every pull request a [bot] opened.
const stageTrackerSignOffWaiver = "DCO waived for Copilot"

// stageTrackerSignOffRed reports a red sign-off verdict on head: a DCO context
// failed and none succeeded, not counting the blanket waiver. Only
// forward-merges read it.
func stageTrackerSignOffRed(ci *github.PRCIActivity, head string) bool {
	if ci == nil || head == "" || !strings.EqualFold(ci.Head, head) {
		return false
	}
	red := false
	for _, check := range ci.Checks {
		if !github.IsDCOContext(check.Name) || check.State != "completed" || (check.Head != "" && !strings.EqualFold(check.Head, head)) {
			continue
		}
		if check.Conclusion == "success" {
			// The blanket waiver says nothing about the commits this head
			// carries (hivecommons/hive#27970).
			if check.Description == stageTrackerSignOffWaiver {
				continue
			}
			return false
		}
		red = red || github.CheckConclusionIsRed(check.Conclusion)
	}
	return red
}

// stageTrackerLevelGateOnly reports that the level gate's label is the one
// thing holding the item: no other hold and no park label beside it. The WIP
// label is the draft marker, not a hold.
func stageTrackerLevelGateOnly(labels []string, hiveID string) bool {
	if slices.ContainsFunc(labels, askpolicy.IsParkLabel) {
		return false
	}
	gate := false
	for _, label := range holdLabels(labels, hiveID) {
		if strings.EqualFold(strings.TrimSpace(label), prowWIPLabel) {
			continue
		}
		if _, levelGate := stageTrackerGateLabel([]string{label}); !levelGate {
			return false
		}
		gate = true
	}
	return gate
}

// stageTrackerHeldKinds folds those records into a pull request's facts.
func stageTrackerHeldKinds(it StageTrackerItem, f askpolicy.Facts) askpolicy.Facts {
	f.PersonMerges = it.personMerges
	f.PersonMergesACMMLevel = it.personMergesACMMLevel
	if it.forwardMerge {
		if it.signOffRed {
			// A forward-merge carries other people's commits, which no fix
			// lane may rewrite: a red sign-off on it is a maintainer's merge.
			f.SignOffMissing = false
		}
		if f.MergeKind == askpolicy.MergeKindMergeMethod || (it.signOffRed && f.MergeKind == "") {
			f.MergeKind = askpolicy.MergeKindForwardMerge
		}
	}
	// Both approval labels mean somebody has already answered what the lane
	// left to a person.
	labels := labelSet(it.Labels)
	if f.MergeKind == "" && (!labels["lgtm"] || !labels["approved"]) {
		f.MergeKind = it.laneMergeKind
	}
	if it.levelGateOnly {
		// The level gate is a hold that asks for exactly one thing, so a head
		// that is otherwise ready asks for it; an unready one stays held.
		ready := f
		ready.Held = false
		if ready.MergeKind == "" {
			ready.MergeKind = askpolicy.MergeKindLevelGate
		}
		if ready.Ready() {
			return ready
		}
	}
	return f
}

// stageTrackerRepoHumanMerges reports a repository whose auto-merge is off.
func stageTrackerRepoHumanMerges(cfg *config.Config, repo string) bool {
	return cfg != nil && !cfg.RepoAutoMergeEnabled(repo)
}

// stageTrackerSetRepoMergePolicy records who merges when the repository's
// level or auto-merge switch keeps the merge lane from taking a ready PR.
func stageTrackerSetRepoMergePolicy(it *StageTrackerItem, cfg *config.Config, repo string) {
	it.personMerges = stageTrackerRepoHumanMerges(cfg, repo)
	it.personMergesACMMLevel = 0
	if it.personMerges && cfg.ACMMLevelOrZero() >= config.SelfMergeMinACMMLevel {
		level := cfg.EffectiveACMMLevelForRepo(repo)
		if level < config.SelfMergeMinACMMLevel {
			it.personMergesACMMLevel = level
		}
	}
}
