package automerge

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// ContributorHead is one stage-pass observation of an open PR's head, handed
// to the hub so it can count a clanker's reworks (hivecommons/hive#20604): a
// new push after CI failed on the previous head, or after a review sent the
// PR back. The hub keeps the per-PR state; the engine only reports what the
// pass saw on the head it observed.
type ContributorHead struct {
	// Repo is owner/repo.
	Repo    string
	Number  int
	Author  string
	HeadSHA string
	// CIFailed: a check finished red on this head, and the red is the
	// author's (not only red on the base, not only a fork guard, not a
	// shared-CI incident).
	CIFailed bool
	// CIPending: checks on this head have not settled yet.
	CIPending bool
	// CIGreen: the lane got past its CI gate on this head (its reason is
	// one the lane only reaches with green checks). Neither CIFailed nor
	// CIGreen means the pass cannot tell (the lane stopped earlier, on a
	// reason that is not about CI).
	CIGreen bool
	// ReviewKickback: a change request (a person's, or the review swarm's
	// changes_requested verdict) stands against this head.
	ReviewKickback bool
	// KickbackHead is the head the standing kickback was raised against
	// when the pass knows it: the head of a person's recorded change
	// request, or this head for the swarm's verdict on it. Empty when only
	// a standing GitHub review state was seen. A kickback raised against an
	// earlier head is one the author already pushed for.
	KickbackHead string
	// HivePushed: the hive itself pushed this head (an in-place adoption
	// push recorded on the stage record).
	HivePushed bool
	At         time.Time
}

// ContributorHeadSink is the optional fourth face of the nudge sink. The
// engine reports every open PR it observes (the hub ignores PRs it does not
// track) and every branch update it performs, which is what lets the hub
// tell a hive rebase apart from the clanker's own push.
type ContributorHeadSink interface {
	ContributorHead(ctx context.Context, h ContributorHead)
	// HiveBranchUpdated reports that the hive merged the base into the PR's
	// branch (update-branch) from fromHead: the next head is the hive's,
	// not the author's.
	HiveBranchUpdated(ctx context.Context, repo string, number int, fromHead string, at time.Time)
}

// contributorHeadSignals is what the observation says about the head's CI
// and review state.
type contributorHeadSignalSet struct {
	ciFailed, ciPending, ciGreen, kickback bool
	kickbackHead                           string
}

// laneReasonPastCIGate lists the contributor lane's skip reasons it only
// returns after commitGreenForPR passed on the head (automerge_contributor_lane.go).
var laneReasonPastCIGate = map[string]bool{
	contributorLaneReasonNoReviewer: true,
	contributorLaneReasonNoVerdict:  true,
	contributorLaneReasonSoaking:    true,
}

// contributorHeadSignals reads the CI and review state of the observed head
// from the lane reasons and the review detail.
func contributorHeadSignals(obs stageObservation) contributorHeadSignalSet {
	var sig contributorHeadSignalSet
	excused := len(obs.BaseRedChecks) > 0 || len(obs.ForkGuardChecks) > 0 || obs.SharedCIIncident > 0
	for _, r := range []string{obs.LaneReason, obs.Reason} {
		r = strings.TrimSpace(r)
		switch {
		case r == "":
		case strings.HasPrefix(r, stageReasonOptionalCheckFailing):
			sig.ciFailed = sig.ciFailed || !excused
		case classifyCIReason(r) == ciReasonRed:
			if !excused && !strings.HasPrefix(r, stageReasonBaseBranchRed) {
				sig.ciFailed = true
			}
		case classifyCIReason(r) == ciReasonPending:
			sig.ciPending = true
		}
		if reviewKickbackReason(r) {
			sig.kickback = true
		}
	}
	// A red non-required check the CI gate walked past is still red on
	// this head, whatever reason the lane stopped on.
	if !excused && len(obs.Detail.RedChecks) > 0 && strings.EqualFold(strings.TrimSpace(obs.Detail.RedChecksHead), strings.TrimSpace(obs.HeadSHA)) {
		sig.ciFailed = true
	}
	if !sig.ciFailed && !sig.ciPending && !obs.Err && laneReasonPastCIGate[strings.TrimSpace(obs.LaneReason)] {
		sig.ciGreen = true
	}
	if sig.ciFailed {
		sig.ciPending = false
	}
	switch {
	case strings.TrimSpace(obs.Detail.HumanChangeRequestHead) != "":
		sig.kickback = true
		sig.kickbackHead = strings.TrimSpace(obs.Detail.HumanChangeRequestHead)
	case verdictBlocks(obs.Detail):
		// The swarm's verdict is the one recorded for this head.
		sig.kickback = true
		sig.kickbackHead = strings.TrimSpace(obs.HeadSHA)
	}
	return sig
}

// reviewKickbackReason reports whether a lane reason is a review sending the
// PR back to its author: a person's change request, the review swarm's
// changes_requested verdict, or a maintainer's answer that asks for a fix.
func reviewKickbackReason(r string) bool {
	switch r {
	case "changes-requested", autoMergeReasonHumanChangesRequested, stageReasonDecisionAnswered,
		contributorLaneReasonChangesRequested, stagelabels.LaneReasonChangesRequested:
		return true
	}
	return false
}

// observeContributorHead reports obs to the head sink, when the nudge sink
// is one.
func (c *Engine) observeContributorHead(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, now time.Time) {
	sink, ok := c.contributorNudge.(ContributorHeadSink)
	if !ok || sink == nil || obs.Err || obs.Merged || obs.Number <= 0 {
		return
	}
	head := strings.TrimSpace(obs.HeadSHA)
	if head == "" || strings.TrimSpace(obs.Author) == "" {
		return
	}
	sig := contributorHeadSignals(obs)
	hivePushed := false
	if store != nil {
		if rec, ok := store.Get(key); ok {
			hivePushed = slices.Contains(rec.HivePushedHeads, head)
		}
	}
	sink.ContributorHead(ctx, ContributorHead{
		Repo: obs.Owner + "/" + obs.Repo, Number: obs.Number, Author: obs.Author, HeadSHA: head,
		CIFailed: sig.ciFailed, CIPending: sig.ciPending, CIGreen: sig.ciGreen,
		ReviewKickback: sig.kickback, KickbackHead: sig.kickbackHead, HivePushed: hivePushed, At: now.UTC(),
	})
}

// noteHiveBranchUpdate tells the head sink the hive updated a PR's branch
// from fromHead.
func (c *Engine) noteHiveBranchUpdate(ctx context.Context, owner, repo string, number int, fromHead string) {
	sink, ok := c.contributorNudge.(ContributorHeadSink)
	if !ok || sink == nil || number <= 0 || strings.TrimSpace(fromHead) == "" {
		return
	}
	sink.HiveBranchUpdated(ctx, owner+"/"+repo, number, strings.TrimSpace(fromHead), time.Now().UTC())
}
