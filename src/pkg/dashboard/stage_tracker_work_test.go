package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// `work` says whether somebody is on a "PR in progress" item right now
// (stage_tracker_work.go).

func TestStageTrackerWorkOf(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	hoursAgo := func(h float64) time.Time { return now.Add(-time.Duration(h * float64(time.Hour))) }
	holder := func(kind string, since time.Time) []stageTrackerHolder {
		return []stageTrackerHolder{{kind: kind, login: "sam", since: since}}
	}
	human := StageTrackerItem{Kind: "pr", Author: "ann", AuthorKind: authorKindHuman}
	adopted := human
	adopted.Stage = trackerNumberAdopted
	bot := StageTrackerItem{Kind: "pr", Author: "sam", AuthorKind: authorKindClanker}
	cases := []struct {
		name           string
		item           StageTrackerItem
		push, progress time.Time
		holders        []stageTrackerHolder
		active         bool
		kind, idle     string
	}{
		{"a worker that just took it", bot, hoursAgo(27), hoursAgo(27), holder(workKindClanker, hoursAgo(0.5)), true, workKindClanker, ""},
		{"a worker that pushed lately", bot, hoursAgo(1), hoursAgo(1), holder(workKindClanker, hoursAgo(35)), true, workKindClanker, ""},
		{"a worker that commented lately", bot, hoursAgo(30), hoursAgo(1), holder(workKindHive, hoursAgo(35)), true, workKindHive, ""},
		{"at the threshold", bot, hoursAgo(30), hoursAgo(30), holder(workKindClanker, now.Add(-stageTrackerWorkIdleAfter)), true, workKindClanker, ""},
		{"held for 35h with nothing done", bot, hoursAgo(40), hoursAgo(40), holder(workKindClanker, hoursAgo(35)), false, workKindClanker, workIdleNoPush},
		{"a person's live claim", bot, hoursAgo(40), hoursAgo(40), holder(workKindPerson, hoursAgo(35)), true, workKindPerson, ""},
		{"a second holder is the one at work", bot, hoursAgo(40), hoursAgo(40), append(holder(workKindClanker, hoursAgo(35)), stageTrackerHolder{kind: workKindHive, login: "scanner", since: hoursAgo(0.1)}), true, workKindHive, ""},
		{"nobody", bot, hoursAgo(27), hoursAgo(27), nil, false, "", workIdleNobody},
		{"a clanker's push without a holder", bot, hoursAgo(1), hoursAgo(1), nil, false, "", workIdleNobody},
		{"a person who pushed an hour ago", human, hoursAgo(1), hoursAgo(1), nil, true, workKindPerson, ""},
		{"a person who pushed yesterday", human, hoursAgo(27), hoursAgo(1), nil, false, "", workIdleNobody},
		{"a push after the hive adopted it", adopted, hoursAgo(1), hoursAgo(1), nil, false, "", workIdleNobody},
		{"no times on record", bot, time.Time{}, time.Time{}, nil, false, "", workIdleNobody},
	}
	for _, tc := range cases {
		tc.item.lastPushAt, tc.item.lastProgressAt = tc.push, tc.progress
		w := stageTrackerWorkOf(tc.item, tc.holders, now)
		if w.Active != tc.active || w.Kind != tc.kind || w.Idle != tc.idle {
			t.Errorf("%s: %+v, want active=%v kind=%q idle=%q", tc.name, *w, tc.active, tc.kind, tc.idle)
		}
		if (w.LastPushAt == nil) != tc.push.IsZero() || (w.Active && w.Login == "") {
			t.Errorf("%s: push %v, login %q", tc.name, w.LastPushAt, w.Login)
		}
	}
}

// The field is read from the board's live evidence, and a reviewer is not a
// worker.
func TestStageTrackerWorkFromLiveHolders(t *testing.T) {
	now := time.Now().UTC()
	const number = 26158
	for _, tc := range []struct {
		name   string
		holder func(*Server)
		active bool
	}{
		{"scanner claim", claimScannerHolder("hivecommons/hive", number), true},
		{"scanner heartbeat", announceScannerHolder("hivecommons/hive", number, time.Hour), true},
		{"reviewer heartbeat", announceReviewerHolder("hivecommons/hive", number, time.Hour), false},
		{"nobody", nil, false},
	} {
		s, store, status := liveHolderFixture(t, now, number, trackerNumberFixing, false, tc.holder)
		row := trackerItem(t, s.buildStageTracker(status, store, now), "pr", number)
		if row.Work == nil {
			t.Fatalf("%s: no work on the row", tc.name)
		}
		if row.Work.Active != tc.active || (tc.active && (row.Work.Login != "clubanderson" || row.Work.Kind != workKindClanker)) {
			t.Errorf("%s: work = %+v", tc.name, *row.Work)
		}
	}
}

func TestStageTrackerConsistencyCountsUnworkedRows(t *testing.T) {
	row := func(number int, active bool, mods ...string) StageTrackerItem {
		it := consistencyPR(trackerNumberFixing, "failing", "")
		it.Number, it.Modifiers = number, mods
		it.Work = &StageTrackerWork{Active: active}
		return it
	}
	inReview := consistencyPR(trackerNumberReviewPending, "passing", "assigned")
	inReview.Number, inReview.Work = 5, &StageTrackerWork{}
	resp := consistencyApply(row(1, false), row(2, true), row(3, false, modDraft), row(4, false, modHold), inReview)
	if got := resp.Consistency.ByRule[conflictRuleUnworked]; got != 1 {
		t.Fatalf("unworked rows = %d (%v), want 1: not the worked, draft, held or reviewed one", got, resp.Consistency.ByRule)
	}
}

// An issue answers for the PR it is drawn under.
func TestStageTrackerIssueCarriesItsPRsWork(t *testing.T) {
	pr := consistencyPR(trackerNumberFixing, "failing", "")
	pr.Work = &StageTrackerWork{Active: true, Kind: workKindClanker, Login: "sam"}
	issue := StageTrackerItem{Repo: pr.Repo, Number: 3, Kind: "issue", Stage: trackerNumberCoveredByPR,
		LinkedPRs: []StageTrackerLinkedPR{{Number: pr.Number, Stage: pr.Stage, Head: pr.Head}}}
	resp := consistencyApply(issue, pr)
	got := resp.Items[0]
	if got.Work != pr.Work || got.LinkedPRs[0].Work != pr.Work {
		t.Fatalf("issue work = %+v, nested = %+v", got.Work, got.LinkedPRs[0].Work)
	}
}

// A claimed issue without a pull request: the claim is what may have stalled,
// so a person has to have moved it too, and a heartbeat is a sign of work.
func TestStageTrackerWorkOfAClaimedIssue(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	ago := func(h float64) time.Time { return now.Add(-time.Duration(h * float64(time.Hour))) }
	for _, tc := range []struct {
		name     string
		holder   stageTrackerHolder
		progress time.Time
		active   bool
	}{
		{"just claimed", stageTrackerHolder{kind: workKindPerson, login: "ann", since: ago(1)}, time.Time{}, true},
		{"a person's claim gone quiet", stageTrackerHolder{kind: workKindPerson, login: "ann", since: ago(30)}, time.Time{}, false},
		{"a person who commented lately", stageTrackerHolder{kind: workKindPerson, login: "ann", since: ago(30)}, ago(1), true},
		{"a clanker's claim gone quiet", stageTrackerHolder{kind: workKindClanker, login: "sam", since: ago(30)}, ago(20), false},
		{"a clanker with a heartbeat", stageTrackerHolder{kind: workKindClanker, login: "sam", since: ago(30), live: true}, time.Time{}, true},
	} {
		it := StageTrackerItem{Kind: "issue", Stage: trackerNumberClaimed, lastProgressAt: tc.progress}
		if w := stageTrackerWorkOf(it, []stageTrackerHolder{tc.holder}, now); w.Active != tc.active || w.Login != tc.holder.login {
			t.Errorf("%s: %+v, want active=%v", tc.name, *w, tc.active)
		}
	}
	// Every row at Claimed has an answer, whoever recorded the claim.
	since := ago(3)
	items := []StageTrackerItem{
		{Repo: "acme/api", Number: 1, Kind: "issue", Stage: trackerNumberClaimed, Claimant: &StageTrackerClaimant{Kind: claimantKindPerson, Login: "ann", Since: &since, Source: claimantSourceAssignee}},
		{Repo: "acme/api", Number: 2, Kind: "issue", Stage: trackerNumberClaimed},
	}
	s := &Server{}
	s.stageTrackerApplyWork(items, nil, now)
	reviewed := items[1]
	reviewed.Claimant = &StageTrackerClaimant{Kind: claimantKindHiveAgent, Agent: "reviewer", Since: &since, Source: claimantSourceClaimComment}
	if held := s.stageTrackerHoldersOf(reviewed, nil, nil); len(held) != 0 {
		t.Errorf("a review agent counts as working on the issue: %+v", held)
	}
	underWay := items[0]
	underWay.Stage = stagelabels.PRInProgress.Number()
	if held := s.stageTrackerHoldersOf(underWay, nil, nil); len(held) != 0 {
		t.Errorf("an assignee counts as working on the pull request: %+v", held)
	}
	resp := StageTrackerResponse{Items: items, GeneratedAt: now}
	s.stageTrackerApplyConsistency(&resp)
	if w := resp.Items[0].Work; w == nil || w.Login != "ann" || w.Kind != workKindPerson || w.Active {
		t.Errorf("an assignee's claim: %+v", w)
	}
	if n := resp.Consistency.ByRule[conflictRuleClaimUnanswered]; n != 0 {
		t.Errorf("claimed rows without an answer = %d", n)
	}
	if bare := consistencyApply(items[1]); bare.Items[0].Simple.Stage != simpleStageClaimed {
		t.Errorf("stage = %q", bare.Items[0].Simple.Stage)
	}
}
