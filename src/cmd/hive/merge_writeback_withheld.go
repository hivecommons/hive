package main

import (
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

// writebackWithheldLedger is the ledger the serialized lane notes a merge
// path the write-back gate contains in, and the dependency-bot sweep its
// withheld hand-offs; a test replaces it.
var writebackWithheldLedger = writeback.SharedWithheld

// writebackWithheldVerdict is the merge verdict of a PR that passed every
// per-PR gate but whose sweep merge path the write-back gate withholds: the
// serialized lane refused it because the PR carries none of the repo's
// opt-in labels at this autonomy level (writeback.WithheldStepMerge), so it
// takes no lane place and no Hive lane lands it. "Eligible: the sweep would
// merge this now" would be false there, and the Overview card read it as
// "it merges on its own" while the lane refused it every pass. The verdict
// is an outstanding hand merge whose reason names the person's step (add
// the label, or do by hand what the hive may not), with the refusal
// attached for the your-turn decision. The stage is not touched: it stays
// what the stage engine reads from the lane's reason, and nothing here
// writes.
//
// The bucket is left as it is, as for a repo whose auto-merge is off:
// nothing the hive may write changes, and every write is still the gate's
// to allow. A verdict that is not eligible, a draft and the hive's own PR
// (which the gate never withholds) are left alone, and so is a PR that now
// carries an opt-in label (the ledger reads its current labels).
func writebackWithheldVerdict(v github.MergeVerdict, bucket mergeBucket, fullRepo string, pr github.PullRequest) github.MergeVerdict {
	if bucket != mergeBucketEligible || v.State != github.MergeVerdictEligible || v.HandMerge || pr.Draft || hiveAuthoredPR(pr) {
		return v
	}
	w, ok := writebackWithheldLedger().ForStep(fullRepo, pr.Number, writeback.WithheldStepMerge, pr.HeadSHA, pr.Labels)
	if !ok || w.OptedIn(pr.Labels) {
		return v
	}
	v.State = github.MergeVerdictOutstanding
	v.HandMerge = true
	v.Reason = writeback.WithheldStepText(w.Reason, w.OptInLabels, github.DependencyBotBranch(pr.HeadRef, pr.Author))
	v.WritebackWithheld = &w
	return v
}
