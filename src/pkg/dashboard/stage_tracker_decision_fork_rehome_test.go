package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// forkRefusedRowAt085 builds the 085 row through the production derivation
// (buildStageTracker), not a hand-set StageTrackerItem: the workflow guard
// the question reads comes from the record's diff fence exactly as it does
// on a live dashboard.
func forkRefusedRowAt085(t *testing.T, fence string, mutate func(*github.PullRequest)) StageTrackerItem {
	t.Helper()
	return forkRefusedRowAt085WithHold(t, fence, mutate, nil)
}

// forkRefusedRowAt085WithHold is forkRefusedRowAt085 with a hold provenance
// noted on the record, the way the stage pass records who applied the
// hold-class label the row wears.
func forkRefusedRowAt085WithHold(t *testing.T, fence string, mutate func(*github.PullRequest), hold *stagelabels.HoldProvenance) StageTrackerItem {
	t.Helper()
	now := time.Date(2026, 10, 28, 16, 0, 0, 0, time.UTC)
	s, store, status := adoptionFixture(t, now, config.AdoptionMaintainerPolicyAdopt, offlinePresence(now.Add(-26*time.Hour)))
	key := stagelabels.Key("hivecommons/hive", 14524)
	reason := stagelabels.LaneReasonAdoptionStalledPrefix + stagelabels.AdoptBlockedForkRehomeRefused
	store.ObserveHead(key, "feed", stagelabels.NeedsDecision, reason)
	store.MarkForkRehomeRefused(key, "feed")
	store.MarkAdoptionEscalated(key, "feed", reason)
	if fence != "" {
		store.NoteAdoptDiffFence(key, fence)
	}
	if hold != nil {
		store.NoteHold(key, hold)
	}
	pr := github.PullRequest{
		Number: 14524, Title: "Big change", Author: "hanthor", HeadSHA: "feed",
		FromFork: true, MaintainerCanModify: true,
		Labels: []string{stagelabels.NeedsDecision.Label(), "author/clanker", "role/contributor"},
	}
	if mutate != nil {
		mutate(&pr)
	}
	status.Repos[0].OpenPrs[0] = FrontendPR{PullRequest: pr}
	s.UpdateStatus(status)
	return trackerItem(t, s.buildStageTracker(status, store, now), "pr", 14524)
}

// The 085 question for a fork PR the adoption engine declined to re-home
// used to read "The hive took this PR over but could not move it (fork
// rehome refused)": a person's decision, even when the hive can now move
// the head itself. Where every guard the engine re-reads holds, the row
// says the hive is taking the work over; where a guard the row can see
// holds, it keeps the human route and the exact reason.
func TestForkRehomeRefusedDecisionSaysHiveTakesItOver(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fence   string
		mutate  func(*github.PullRequest)
		hiveCan bool
		keep    string
	}{
		{name: "editable fork, clean diff", hiveCan: true},
		{name: "diff deletes tests (fence carried, merge stays manual)", fence: stageengineprstage.ContributorLaneReasonTestsRemoved, hiveCan: true},
		{name: "workflow-path head", fence: stageengineprstage.ContributorLaneReasonWorkflowPath, hiveCan: false, keep: "never publishes upstream"},
		{name: "fork without maintainer edits", hiveCan: false, keep: "does not allow maintainer edits", mutate: func(pr *github.PullRequest) { pr.MaintainerCanModify = false }},
		{name: "live sentinel alert", hiveCan: false, mutate: func(pr *github.PullRequest) { pr.Labels = append(pr.Labels, "sentinel-alert") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := forkRefusedRowAt085(t, tc.fence, tc.mutate)
			if it.WorkflowPath != (tc.fence == stageengineprstage.ContributorLaneReasonWorkflowPath) {
				t.Fatalf("production derivation read workflow_path=%v from fence %q", it.WorkflowPath, tc.fence)
			}
			d := it.DecisionNeeded
			if d == nil {
				t.Fatal("no decision")
			}
			supersedes := strings.Contains(d.Question, "taking the work over")
			if supersedes != tc.hiveCan {
				t.Fatalf("question = %q, want hiveCan=%v (blocker %q)", d.Question, tc.hiveCan, d.Blocker)
			}
			if tc.hiveCan {
				return
			}
			if tc.keep != "" && !strings.Contains(d.Blocker, tc.keep) {
				t.Fatalf("human route lost its reason: question=%q blocker=%q, want %q", d.Question, d.Blocker, tc.keep)
			}
			if d.BlockerReason != "adoption-stalled:fork-rehome-refused" {
				t.Fatalf("blocker_reason = %q, want the exact recorded reason", d.BlockerReason)
			}
		})
	}
}

// The takeover rule's held fact is a person's hold, not the row's merge
// hold (hivecommons/hive#29441): the hive's own gate label — the hold
// guard's re-hold after a branch moved under an approval, a decision
// gate's park — must not keep the 085 row a person's, or the dashboard
// asks a person to clear a hold the engine's takeover no longer reads and
// the row promises nothing while the rehome completes on its own. A gate
// label a person applied, one the record cannot attribute, and every other
// hold-class label still keep the human route.
func TestForkRehomeRefusedDecisionCountsOnlyAPersonHold(t *testing.T) {
	for _, tc := range []struct {
		name    string
		labels  []string
		hold    *stagelabels.HoldProvenance
		hiveCan bool
		keep    string
	}{
		{
			name:    "the hive's own gate label does not keep the head a person's",
			labels:  []string{"decision-needed"},
			hold:    &stagelabels.HoldProvenance{By: stagelabels.HoldByHive, Source: stagelabels.HoldSourceLabel, Label: "decision-needed"},
			hiveCan: true,
		},
		{
			name:   "a gate label a person applied does",
			labels: []string{"decision-needed"},
			hold:   &stagelabels.HoldProvenance{By: "zoe", Source: stagelabels.HoldSourceLabel, Label: "decision-needed"},
			keep:   "on hold",
		},
		{
			name:   "a gate label the record cannot attribute fails toward the person",
			labels: []string{"decision-needed"},
			keep:   "on hold",
		},
		{
			name:   "a plain hold does",
			labels: []string{"hold"},
			keep:   "on hold",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := forkRefusedRowAt085WithHold(t, "", func(pr *github.PullRequest) {
				pr.Labels = append(pr.Labels, tc.labels...)
			}, tc.hold)
			d := it.DecisionNeeded
			if d == nil {
				t.Fatal("no decision")
			}
			if supersedes := strings.Contains(d.Question, "taking the work over"); supersedes != tc.hiveCan {
				t.Fatalf("question = %q, want hiveCan=%v (blocker %q)", d.Question, tc.hiveCan, d.Blocker)
			}
			if !tc.hiveCan && !strings.Contains(d.Blocker, tc.keep) {
				t.Fatalf("human route lost its hold reason: question=%q blocker=%q, want %q", d.Question, d.Blocker, tc.keep)
			}
		})
	}
}
