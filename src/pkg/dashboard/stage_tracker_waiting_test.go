package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The waiting_on_human block names every item parked on the operator /
// maintainers so the SPA badges, pill and toast can never stay silent
// while a dozen PRs sit at 085 (hivecommons/hive#15638).
func TestStageTrackerWaitingOnHuman_KindsAndAttribution(t *testing.T) {
	asked := time.Date(2026, 10, 20, 8, 0, 0, 0, time.UTC)
	older := asked.Add(-6 * time.Hour)
	items := []StageTrackerItem{
		// 085 with a recorded decision question: needs-decision, since = asked.
		{Repo: "o/r", Number: 15312, Kind: "pr", Stage: stagelabels.NeedsDecision.Number(), DecisionNeeded: &StageTrackerDecision{Since: &asked}},
		// 045 issue: needs-decision too.
		{Repo: "o/r", Number: 20, Kind: "issue", Stage: stagelabels.IssueNeedsDecision.Number(), StageSince: &older},
		// 090: a trusted human must press merge.
		{Repo: "o/r", Number: 15433, Kind: "pr", Stage: stagelabels.ReadyForHumanMerge.Number()},
		// unauthorized modifier on an ordinary stage: approve-needed.
		{Repo: "o/r", Number: 30, Kind: "pr", Stage: 60, Modifiers: []string{modUnauthorized}},
		// 072 with the contributor still inside their grace: not the
		// operator's wait.
		{Repo: "o/r", Number: 40, Kind: "pr", Stage: stagelabels.ReturnedToContributor.Number(), Author: "karibhou", Presence: &StageTrackerPresence{Login: "karibhou", Next: presenceNextWait}},
		// 071 with the grace elapsed: the operator is the fallback, the
		// wait is attributed to the contributor.
		{Repo: "o/r", Number: 41, Kind: "pr", Stage: stagelabels.NeedsAuthor.Number(), Author: "karibhou", Takeover: &StageTrackerTakeover{GraceElapsed: true}},
		// 015 triage-needed: other-human-wait.
		{Repo: "o/r", Number: 50, Kind: "issue", Stage: stagelabels.TriageNeeded.Number()},
		// hold, advisory and decided rows never count.
		{Repo: "o/r", Number: 60, Kind: "pr", Stage: stagelabels.NeedsDecision.Number(), Modifiers: []string{modHold}},
		{Repo: "o/r", Number: 61, Kind: "pr", Stage: stagelabels.NeedsDecision.Number(), Advisory: &StageTrackerAdvisory{}},
		{Repo: "o/r", Number: 62, Kind: "pr", Stage: stagelabels.NeedsDecision.Number(), Decided: &StageTrackerDecided{}},
		// …unless the decision timed out: nothing re-runs it, so the row
		// waits on a person by its real stage (projectbluefin/bluefin-bling#128).
		{Repo: "o/r", Number: 64, Kind: "pr", Stage: stagelabels.NeedsDecision.Number(), Decided: &StageTrackerDecided{Effect: decidedEffectTimedOut}},
		// a nested PR under a waiting issue is counted once, as the issue
		// (it keeps its own flag); under an issue that is not waiting it
		// counts itself (hivecommons/hive#24928).
		{Repo: "o/r", Number: 63, Kind: "pr", Stage: stagelabels.NeedsDecision.Number(), NestedUnder: 20},
		{Repo: "o/r", Number: 80, Kind: "issue", Stage: 30},
		{Repo: "o/r", Number: 81, Kind: "pr", Stage: stagelabels.NeedsDecision.Number(), NestedUnder: 80},
		// an ordinary in-flight PR waits on nobody.
		{Repo: "o/r", Number: 70, Kind: "pr", Stage: 60},
	}
	got := stageTrackerWaitingOnHuman(items)
	if got.Count != 8 || len(got.Items) != 8 {
		t.Fatalf("count = %d (%d items), want 8: %+v", got.Count, len(got.Items), got.Items)
	}
	want := map[int][2]string{
		81:    {waitKindNeedsDecision, waitWhoOperator},
		15312: {waitKindNeedsDecision, waitWhoOperator},
		64:    {waitKindNeedsDecision, waitWhoOperator},
		20:    {waitKindNeedsDecision, waitWhoOperator},
		15433: {waitKindReadyForHumanMerge, waitWhoOperator},
		30:    {waitKindApproveNeeded, waitWhoOperator},
		41:    {waitKindReturnedOffline, "karibhou"},
		50:    {waitKindTriage, waitWhoOperator},
	}
	for _, w := range got.Items {
		exp, ok := want[w.Number]
		if !ok {
			t.Errorf("unexpected item #%d (%s)", w.Number, w.Kind)
			continue
		}
		if w.Kind != exp[0] || w.Who != exp[1] {
			t.Errorf("#%d: kind/who = %s/%s, want %s/%s", w.Number, w.Kind, w.Who, exp[0], exp[1])
		}
		if w.Number == 15312 && (w.Type != "pr" || w.Since == nil || !w.Since.Equal(asked)) {
			t.Errorf("#15312: type/since = %s/%v, want pr/%v", w.Type, w.Since, asked)
		}
	}
	// Longest wait first; items with no Since sink to the end.
	if got.Items[0].Number != 20 || got.Items[1].Number != 15312 {
		t.Errorf("order = %d, %d; want 20 then 15312", got.Items[0].Number, got.Items[1].Number)
	}
	// Per-item flags mirror the block so the SPA filter shares one truth.
	// #63 is flagged though the block counts it as its issue #20.
	flags := map[int]string{63: waitKindNeedsDecision}
	for n, w := range want {
		flags[n] = w[0]
	}
	for _, it := range items {
		kind, flagged := flags[it.Number]
		if it.WaitingOnYou != flagged {
			t.Errorf("#%d: waiting_on_you = %v, want %v", it.Number, it.WaitingOnYou, flagged)
		}
		if flagged && it.WaitKind != kind {
			t.Errorf("#%d: wait_kind = %q, want %q", it.Number, it.WaitKind, kind)
		}
	}
}

func TestStageTrackerWaitingOnHuman_ZeroWhenNone(t *testing.T) {
	got := stageTrackerWaitingOnHuman([]StageTrackerItem{{Repo: "o/r", Number: 1, Kind: "pr", Stage: 60}})
	if got.Count != 0 || got.Items == nil || len(got.Items) != 0 {
		t.Fatalf("got %+v, want count 0 with an empty (non-nil) list", got)
	}
	if stageTrackerWaitingOnHuman(nil).Count != 0 {
		t.Fatal("nil items must count zero")
	}
}

// Adoption.Due and Presence.Next=adopt are the other two signals that the
// contributor's grace ran out.
func TestStageTrackerWaitingOnHuman_ReturnedOfflineSignals(t *testing.T) {
	stage := stagelabels.ReturnedToContributor.Number()
	for name, it := range map[string]StageTrackerItem{
		"adoption-due":   {Number: 1, Kind: "pr", Stage: stage, Adoption: &StageTrackerAdoption{Author: "zed", Due: true}},
		"presence-adopt": {Number: 2, Kind: "pr", Stage: stage, Author: "zed", Presence: &StageTrackerPresence{Login: "zed", Next: presenceNextAdopt}},
	} {
		kind, who := stageTrackerWaitKind(it)
		if kind != waitKindReturnedOffline || who != "zed" {
			t.Errorf("%s: kind/who = %s/%s, want %s/zed", name, kind, who, waitKindReturnedOffline)
		}
	}
}

// A 072 row past the grace whose author is online is not "offline": PR
// hivecommons/hive#23940 read returned-to-contributor-offline while its
// presence was online (hivecommons/hive#23945). Offline or unknown
// presence keeps the offline kind.
func TestStageTrackerWaitKind_ReturnedOnlineIsNotOffline(t *testing.T) {
	stage := stagelabels.ReturnedToContributor.Number()
	cases := map[string]struct {
		it   StageTrackerItem
		want string
	}{
		"presence-online":  {StageTrackerItem{Kind: "pr", Stage: stage, Author: "dan", Presence: &StageTrackerPresence{Login: "dan", State: presenceStateOnline, Next: presenceNextAdopt}}, waitKindReturned},
		"adoption-online":  {StageTrackerItem{Kind: "pr", Stage: stage, Author: "dan", Adoption: &StageTrackerAdoption{Author: "dan", Due: true, AuthorOnline: true}}, waitKindReturned},
		"takeover-online":  {StageTrackerItem{Kind: "pr", Stage: stage, Author: "dan", Takeover: &StageTrackerTakeover{GraceElapsed: true, AuthorOnline: true}}, waitKindReturned},
		"presence-offline": {StageTrackerItem{Kind: "pr", Stage: stage, Author: "dan", Presence: &StageTrackerPresence{Login: "dan", State: presenceStateOffline, Next: presenceNextAdopt}}, waitKindReturnedOffline},
		"presence-unknown": {StageTrackerItem{Kind: "pr", Stage: stage, Author: "dan", Presence: &StageTrackerPresence{Login: "dan", State: presenceStateUnknown, Next: presenceNextAdopt}}, waitKindReturnedOffline},
	}
	for name, c := range cases {
		items := []StageTrackerItem{c.it}
		got := stageTrackerWaitingOnHuman(items)
		if got.Count != 1 || got.Items[0].Kind != c.want || got.Items[0].Who != "dan" {
			t.Errorf("%s: items = %+v, want one %s for dan", name, got.Items, c.want)
			continue
		}
		if items[0].WaitKind != c.want {
			t.Errorf("%s: wait_kind = %q, want %q", name, items[0].WaitKind, c.want)
		}
	}
}

// A standing meta issue waits on nobody, whatever it wears: the four
// Renovate Dependency Dashboards on projectbluefin (common#245,
// gutenprint-printer-app#45, hplip-printer-app#42, ps-printer-app#50)
// carry needs-human from a triage bot and were listed as approve-needed.
// A sidelined issue in any other bucket still counts.
func TestStageTrackerWaitingOnHuman_SkipsStandingMetaIssues(t *testing.T) {
	items := []StageTrackerItem{
		{Repo: "projectbluefin/common", Number: 245, Kind: "issue", Author: "renovate[bot]", Bucket: repoWorkBucketDependencyDashboard, Modifiers: []string{modNeedsHuman}},
		{Repo: "projectbluefin/hplip-printer-app", Number: 42, Kind: "issue", Author: "mergeraptor[bot]", Bucket: repoWorkBucketDependencyDashboard, Stage: stagelabels.IssueNeedsDecision.Number(), Modifiers: []string{modNeedsHuman}},
		{Repo: "o/r", Number: 53, Kind: "issue", Bucket: repoWorkBucketHiveAdvisory, Modifiers: []string{modNeedsDecision}},
		// control: a needs-human issue in the filtered bucket is a real ask.
		{Repo: "o/r", Number: 54, Kind: "issue", Bucket: repoWorkBucketFiltered, Modifiers: []string{modNeedsHuman}},
		// the bucket only marks issues; a PR is classified as before.
		{Repo: "o/r", Number: 60, Kind: "pr", Bucket: repoWorkBucketDependencyDashboard, Stage: 60, Modifiers: []string{modNeedsHuman}},
	}
	got := stageTrackerWaitingOnHuman(items)
	if got.Count != 2 || len(got.Items) != 2 {
		t.Fatalf("count = %d (%+v), want 2 (#54 and PR #60)", got.Count, got.Items)
	}
	for _, it := range items {
		standing := it.Kind == "issue" && it.Number != 54
		if it.WaitingOnYou == standing {
			t.Errorf("%s#%d (bucket %s): waiting_on_you = %v, want %v", it.Repo, it.Number, it.Bucket, it.WaitingOnYou, !standing)
		}
		if !standing && it.WaitKind != waitKindApproveNeeded {
			t.Errorf("%s#%d: wait_kind = %q, want %q", it.Repo, it.Number, it.WaitKind, waitKindApproveNeeded)
		}
	}
}

// A 071 / 072 PR whose human author is inside their grace has a Needs human
// state (source author, "waiting on the PR author"), and the fallback for
// filed-for-help, level-gate and hive-hold waits promoted it to the
// operator: projectbluefin/server#594 and #701 (071, waiting on their
// author) sat in Waiting on you as other-human-wait while ownership said
// not your turn. A row ownership does put on the operator stays. The rows
// go through stageTrackerHumanCounts first, as in the tracker build.
func TestStageTrackerWaitingOnHuman_AuthorWaitIsNotTheOperators(t *testing.T) {
	items := []StageTrackerItem{
		{Repo: "projectbluefin/server", Number: 701, Kind: "pr", Stage: stagelabels.NeedsAuthor.Number(), Author: "jeefy", AuthorKind: authorKindHuman},
		{Repo: "projectbluefin/server", Number: 594, Kind: "pr", Stage: stagelabels.NeedsAuthor.Number(), Author: "jeefy", AuthorKind: authorKindHuman, Presence: &StageTrackerPresence{Login: "jeefy", Next: presenceNextWait}},
		// 072 is an author wait too.
		{Repo: "o/r", Number: 40, Kind: "pr", Stage: stagelabels.ReturnedToContributor.Number(), Author: "karibhou", AuthorKind: authorKindHuman},
		// control: ownership puts it on the operator (#704 is sentinel
		// flagged), so it stays listed.
		{Repo: "projectbluefin/server", Number: 704, Kind: "pr", Stage: stagelabels.NeedsAuthor.Number(), Author: "jeefy", AuthorKind: authorKindHuman, Finisher: finisherPerson},
		// control: the grace ran out, so the operator is the fallback.
		{Repo: "projectbluefin/server", Number: 702, Kind: "pr", Stage: stagelabels.NeedsAuthor.Number(), Author: "jeefy", AuthorKind: authorKindHuman, Takeover: &StageTrackerTakeover{GraceElapsed: true}},
		// control: an owner-blocked issue still reaches the operator through the fallback.
		{Repo: "projectbluefin/server", Number: 9, Kind: "issue", BlockedOwnerReason: "needs an owner action: set the topics"},
	}
	stageTrackerHumanCounts(items)
	for _, i := range []int{0, 1, 2, 3} {
		if why := items[i].NeedsHumanWhy; why == nil || why.Source != needsHumanSourceAuthor {
			t.Fatalf("fixture: #%d needs_human_why = %+v, want source %q", items[i].Number, why, needsHumanSourceAuthor)
		}
	}
	got := stageTrackerWaitingOnHuman(items)
	want := map[int][2]string{
		704: {waitKindOther, waitWhoOperator},
		702: {waitKindReturnedOffline, "jeefy"},
		9:   {waitKindOther, waitWhoOperator},
	}
	if got.Count != len(want) {
		t.Fatalf("count = %d (%+v), want %d", got.Count, got.Items, len(want))
	}
	for _, w := range got.Items {
		if exp, ok := want[w.Number]; !ok || w.Kind != exp[0] || w.Who != exp[1] {
			t.Errorf("#%d: kind/who = %s/%s, want %v (listed %v)", w.Number, w.Kind, w.Who, exp, ok)
		}
	}
	for _, it := range items {
		if _, flagged := want[it.Number]; it.WaitingOnYou != flagged {
			t.Errorf("#%d: waiting_on_you = %v, want %v (wait_kind %q)", it.Number, it.WaitingOnYou, flagged, it.WaitKind)
		}
	}
}

// The inbox's your-turn set (Finisher person) is the Waiting on you set: a
// bot PR returned for changes at 050 carries no needs-human flag yet counts
// (hivecommons/hive#23669), while a hold or an advisory still does not.
func TestStageTrackerWaitingOnHuman_FollowsYourTurnFinisher(t *testing.T) {
	items := []StageTrackerItem{
		{Repo: "o/r", Number: 1013, Kind: "pr", Stage: 50, Finisher: finisherPerson, FinisherReason: "bot_pr_review_changes"},
		{Repo: "o/r", Number: 1014, Kind: "pr", Stage: 50, Finisher: finisherHive},
		{Repo: "o/r", Number: 1015, Kind: "pr", Stage: 50, Finisher: finisherPerson, Advisory: &StageTrackerAdvisory{}},
	}
	got := stageTrackerWaitingOnHuman(items)
	if got.Count != 1 || got.Items[0].Number != 1013 || !items[0].WaitingOnYou || items[1].WaitingOnYou || items[2].WaitingOnYou {
		t.Fatalf("waiting = %+v", got)
	}
}

// TestStageTrackerWaitingOnHuman_LandedApprovalHeldByMergeGate pins
// Danathar/goodreads-mcp#557 (2026-12-22): the owner's approval landed, the
// merge gate then held the PR at 080 on a cancelled workflow run, ownership
// said "your turn", and the row stayed off Waiting on you for 26 hours
// because any recorded decision hid the wait.
func TestStageTrackerWaitingOnHuman_LandedApprovalHeldByMergeGate(t *testing.T) {
	stage := stagelabels.AwaitingMergeAdmission.Number()
	gate := &Ownership{YourTurn: true, ReasonCode: OwnershipReasonMergeGateFailedRun}
	items := []StageTrackerItem{
		// The live row: approval landed, merge gate holds it on a failed run.
		{Repo: "o/r", Number: 557, Kind: "pr", Stage: stage, Finisher: finisherPerson, Ownership: gate, Decided: &StageTrackerDecided{Action: "approve", Verdict: "approve", Effect: decidedEffectLanded}},
		// Same landed approval with nothing holding it: the hive merges it.
		{Repo: "o/r", Number: 558, Kind: "pr", Stage: stage, Finisher: finisherHive, Decided: &StageTrackerDecided{Action: "approve", Verdict: "approve", Effect: decidedEffectLanded}},
		// Approval not landed yet: still the hive's to act on.
		{Repo: "o/r", Number: 559, Kind: "pr", Stage: stage, Finisher: finisherPerson, Ownership: gate, Decided: &StageTrackerDecided{Action: "approve", Verdict: "approve", Effect: decidedEffectPending}},
	}
	got := stageTrackerWaitingOnHuman(items)
	if got.Count != 1 || len(got.Items) != 1 || got.Items[0].Number != 557 {
		t.Fatalf("waiting_on_human = %+v, want only #557: a landed approval the merge gate holds on a failed run waits on a person", got.Items)
	}
	if got.Items[0].Kind != waitKindOther || got.Items[0].Who != waitWhoOperator {
		t.Errorf("#557: kind/who = %s/%s, want %s/%s", got.Items[0].Kind, got.Items[0].Who, waitKindOther, waitWhoOperator)
	}
	if !items[0].WaitingOnYou || items[0].WaitKind != waitKindOther {
		t.Errorf("#557: waiting_on_you = %v, wait_kind = %q, want true and %q", items[0].WaitingOnYou, items[0].WaitKind, waitKindOther)
	}
	if items[1].WaitingOnYou || items[2].WaitingOnYou {
		t.Errorf("#558 / #559: waiting_on_you = %v / %v, want false for both", items[1].WaitingOnYou, items[2].WaitingOnYou)
	}
}
