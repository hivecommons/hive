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
	// ReviewKickback: a change request (a person's, or the review swarm's
	// changes_requested verdict) stands against this head.
	ReviewKickback bool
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

// contributorHeadSignals reads the CI and review state of the observed head
// from the lane reasons and the review detail.
func contributorHeadSignals(obs stageObservation) (ciFailed, ciPending, kickback bool) {
	excused := len(obs.BaseRedChecks) > 0 || len(obs.ForkGuardChecks) > 0 || obs.SharedCIIncident > 0
	for _, r := range []string{obs.LaneReason, obs.Reason} {
		r = strings.TrimSpace(r)
		switch {
		case r == "":
		case strings.HasPrefix(r, stageReasonOptionalCheckFailing):
			ciFailed = ciFailed || !excused
		case classifyCIReason(r) == ciReasonRed:
			if !excused && !strings.HasPrefix(r, stageReasonBaseBranchRed) {
				ciFailed = true
			}
		case classifyCIReason(r) == ciReasonPending:
			ciPending = true
		}
		if reviewKickbackReason(r) {
			kickback = true
		}
	}
	if verdictBlocks(obs.Detail) {
		kickback = true
	}
	return ciFailed, ciPending && !ciFailed, kickback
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
	ciFailed, ciPending, kickback := contributorHeadSignals(obs)
	hivePushed := false
	if store != nil {
		if rec, ok := store.Get(key); ok {
			hivePushed = slices.Contains(rec.HivePushedHeads, head)
		}
	}
	sink.ContributorHead(ctx, ContributorHead{
		Repo: obs.Owner + "/" + obs.Repo, Number: obs.Number, Author: obs.Author, HeadSHA: head,
		CIFailed: ciFailed, CIPending: ciPending, ReviewKickback: kickback, HivePushed: hivePushed, At: now.UTC(),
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
