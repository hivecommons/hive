package dashboard

import (
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// `work.review` says whether somebody is reviewing the head right now
// (stage_tracker_work_review.go).

// A reviewer on this head makes Review active and leaves "PR in progress" to
// whoever changes the PR.
func TestStageTrackerReviewWorkFromLiveHolders(t *testing.T) {
	now := time.Now().UTC()
	const number = 26158
	for _, tc := range []struct {
		name   string
		holder func(*Server)
		active bool
	}{
		{"reviewer claim", func(s *Server) {
			if _, _, blocked := s.clankerLaneClaims().Claim("reviewer", "hivecommons/hive", number, string(clankerLaneReviewQueue), "clubanderson#clanker-review-farm-9x2kp"); blocked != nil {
				panic("reviewer claim blocked")
			}
		}, true},
		{"heartbeat of a reviewer the gate refuses", announceReviewerHolder("hivecommons/hive", number, time.Hour), false},
		{"scanner claim", claimScannerHolder("hivecommons/hive", number), false},
		{"nobody", nil, false},
	} {
		s, store, status := liveHolderFixture(t, now, number, trackerNumberReviewPending, false, tc.holder)
		row := trackerItem(t, s.buildStageTracker(status, store, now), "pr", number)
		if row.Work == nil || row.Work.Review == nil {
			t.Fatalf("%s: no answer for the Review chevron: %+v", tc.name, row.Work)
		}
		if w := row.Work.Review; w.Active != tc.active || (w.Active && (w.Login != "clubanderson" || w.Kind != workKindClanker)) || (!w.Active && w.Idle == "") {
			t.Errorf("%s: review = %+v", tc.name, *w)
		}
		if tc.name == "reviewer claim" && row.Work.Active {
			t.Errorf("a reviewer counts as working on the PR: %+v", *row.Work)
		}
	}
}

func TestStageTrackerReviewersOnThisHead(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	at := func(minutes int) string { return now.Add(-time.Duration(minutes) * time.Minute).Format(time.RFC3339) }
	reviewer := func(role, head, since string) *StatusPayload {
		return &StatusPayload{ClankerAgents: []FrontendClankerAgent{{Login: "sam", Role: role,
			Items: []FrontendClankerAgentItem{{Repo: "acme/api", Number: 7, Kind: "review", State: "working", HeadSHA: head, Since: since}}}}}
	}
	person := func(minutes int, by string) stageTrackerHolder {
		return stageTrackerHolder{kind: workKindPerson, login: by, since: now.Add(-time.Duration(minutes) * time.Minute)}
	}
	hive := consistencyActivity("reviewing")
	hive.Active, hive.Actor, hive.Source = true, "reviewer", "review-dispatch+current-worker"
	for _, tc := range []struct {
		name   string
		status *StatusPayload
		person stageTrackerHolder
		track  *StageTrackerActivity
		kind   string
	}{
		{"a clanker on this head", reviewer("reviewer", consistencyHead, at(90)), stageTrackerHolder{}, nil, workKindClanker},
		{"a clanker on an earlier head", reviewer("reviewer", "0000000", at(5)), stageTrackerHolder{}, nil, ""},
		{"no head named, taken after the push", reviewer("reviewer", "", at(5)), stageTrackerHolder{}, nil, workKindClanker},
		{"no head named, taken before the push", reviewer("reviewer", "", at(90)), stageTrackerHolder{}, nil, ""},
		{"a scanner", reviewer("scanner", consistencyHead, at(5)), stageTrackerHolder{}, nil, ""},
		{"the hive's own reviewer", nil, stageTrackerHolder{}, hive, workKindHive},
		{"a person's review an hour ago", nil, person(60, "ann"), nil, workKindPerson},
		{"a person's review three hours ago", nil, person(180, "ann"), nil, ""},
		{"the author's own comment", nil, person(5, "bob"), nil, ""},
	} {
		it := consistencyPR(trackerNumberReviewPending, "passing", "not_started")
		it.Author, it.lastPushAt, it.personReview = "bob", now.Add(-time.Hour), tc.person
		if tc.track != nil {
			it.ReviewActivity = tc.track
		}
		w := stageTrackerReviewWorkOf((&Server{}).stageTrackerReviewersOf(it, tc.status, nil, now))
		if w.Kind != tc.kind || w.Active != (tc.kind != "") {
			t.Errorf("%s: %+v, want kind %q", tc.name, *w, tc.kind)
		}
	}
}

func TestStageTrackerPersonReviewIsOnTheHead(t *testing.T) {
	pr := github.PullRequest{HeadSHA: consistencyHead, Protection: &github.ProtectionFacts{LastHumanReviewBy: "ann", LastHumanReviewCommit: consistencyHead}}
	if p := stageTrackerPersonReview(pr); p.login != "ann" || p.kind != workKindPerson {
		t.Fatalf("review on the head = %+v", p)
	}
	pr.HeadSHA = "0000000000000000000000000000000000000000"
	if p := stageTrackerPersonReview(pr); p.login != "" {
		t.Fatalf("review of an earlier head = %+v", p)
	}
}

func TestStageTrackerReviewIdleReasons(t *testing.T) {
	since := time.Date(2026, 12, 23, 11, 20, 0, 0, time.UTC)
	track := func(state string, done, total int) *StageTrackerActivity {
		a := consistencyActivity(state)
		a.PerspectivesDone, a.PerspectivesTotal, a.Since = done, total, &since
		return a
	}
	for _, tc := range []struct {
		name   string
		track  *StageTrackerActivity
		edit   func(*StageTrackerItem)
		simple StageTrackerSimple
		want   StageTrackerWork
	}{
		{"waits for a free reviewer", track("unassigned", 0, 5), nil, StageTrackerSimple{}, StageTrackerWork{Idle: workIdleNoReviewer, Since: &since}},
		{"asked, not started", func() *StageTrackerActivity { a := track("assigned", 0, 5); a.Actor = "reviewer-2"; return a }(), nil, StageTrackerSimple{}, StageTrackerWork{Idle: workIdleNoReviewer, Login: "reviewer-2", Since: &since}},
		{"a red check", track("not_started", 0, 5), func(it *StageTrackerItem) { it.reviewRefusedChecks = []string{"native-queue-policy"} }, StageTrackerSimple{}, StageTrackerWork{Idle: workIdleRedCheck, Checks: []string{"native-queue-policy"}}},
		{"finished, a decision owed", track(reviewStateHumanDecision, 5, 5), nil, StageTrackerSimple{NeedsDecision: true}, StageTrackerWork{Idle: workIdleDecision, Finished: true, Done: 5, Total: 5}},
		{"not reviewed, a decision owed", track("not_started", 0, 5), nil, StageTrackerSimple{NeedsDecision: true}, StageTrackerWork{Idle: workIdleDecision}},
		{"finished, waits for its train", track(reviewStateApproved, 5, 5), nil, StageTrackerSimple{Fact: simpleFactTrainSlot}, StageTrackerWork{Idle: workIdleReviewed, Finished: true, Done: 5, Total: 5, Why: "Waiting for a merge train slot"}},
		{"CI first", track(reviewStateWaitingCI, 0, 5), nil, StageTrackerSimple{}, StageTrackerWork{Idle: workIdleWaitsCI}},
		{"no reviewer in this hive", track("not_started", 0, 5), func(it *StageTrackerItem) { it.reviewByPerson = true }, StageTrackerSimple{}, StageTrackerWork{Idle: workIdlePerson}},
	} {
		it := consistencyPR(trackerNumberReviewPending, "passing", "")
		it.ReviewActivity, it.Work = tc.track, &StageTrackerWork{Review: stageTrackerReviewWorkOf(nil)}
		if tc.edit != nil {
			tc.edit(&it)
		}
		stageTrackerReviewIdle(it, tc.simple)
		got := *it.Work.Review
		if got.Idle != tc.want.Idle || got.Login != tc.want.Login || got.Finished != tc.want.Finished || got.Done != tc.want.Done || got.Total != tc.want.Total ||
			got.Why != tc.want.Why || !slices.Equal(got.Checks, tc.want.Checks) || (got.Since == nil) != (tc.want.Since == nil) {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
	active := StageTrackerItem{Work: &StageTrackerWork{Review: &StageTrackerWork{Active: true, Login: "sam"}}}
	stageTrackerReviewIdle(active, StageTrackerSimple{NeedsDecision: true})
	if !active.Work.Review.Active {
		t.Error("a reviewer at work was replaced by a reason nobody is")
	}
}

// Every row lit at "PR in progress" or "Review" has an answer, so the chevron
// draws exactly one of the two marks.
func TestStageTrackerEveryLitRowHasAWorkAnswer(t *testing.T) {
	covered := "every listed item is covered by an open or merged PR"
	issue := func(number, stage int, reason string, prs ...StageTrackerLinkedPR) StageTrackerItem {
		return StageTrackerItem{Repo: "acme/api", Number: number, Kind: "issue", Stage: stage, Reason: reason, LinkedPRs: prs}
	}
	items := []StageTrackerItem{
		issue(1, trackerNumberCoveredByPR, "open PR #90 covers it"),                                              // elsewhere
		issue(2, trackerNumberCoveredByPR, "open PR covers it", StageTrackerLinkedPR{Number: 91, Stage: 70}),     // not listed
		issue(3, trackerNumberCoveredByPR, "open PR covers it", StageTrackerLinkedPR{Number: 92, Stage: 50}),     // not listed, in review
		issue(4, trackerNumberPRInProgress, "live claim", StageTrackerLinkedPR{Number: 93, State: "closed"}),     // its PR closed
		issue(5, trackerNumberCoveredByPR, covered),                                                              // merged, still open
		issue(6, trackerNumberCoveredByPR, covered, StageTrackerLinkedPR{Number: 7, Stage: trackerNumberFixing}), // a listed one is open
	}
	for i, stage := range []int{0, trackerNumberReviewPending, trackerNumberFixing, trackerNumberNeedsDecision, 60, 80} {
		for j, review := range []string{"unassigned", reviewStateNotStarted, reviewStateChangesRequested, reviewStateApproved} {
			pr := consistencyPR(stage, "passing", review)
			pr.Number = 100 + 10*i + j
			items = append(items, pr)
		}
	}
	listed := consistencyPR(trackerNumberFixing, "failing", "")
	items = append(items, listed)
	s := &Server{}
	s.stageTrackerApplyWork(items, nil, time.Now())
	resp := StageTrackerResponse{Items: items}
	s.stageTrackerApplyConsistency(&resp)
	lit := map[string]int{}
	for _, it := range resp.Items {
		if rule := stageTrackerWorkUnanswered(it); rule != "" {
			t.Errorf("%s #%d at %q: %s", it.Kind, it.Number, it.Simple.Stage, rule)
		}
		lit[it.Simple.Stage]++
	}
	if lit[simpleStagePR] < 4 || lit[simpleStageReview] < 4 {
		t.Fatalf("the cases no longer light the two chevrons: %v", lit)
	}
	for _, rule := range []string{conflictRuleWorkUnanswered, conflictRuleReviewUnanswered} {
		if n := resp.Consistency.ByRule[rule]; n != 0 {
			t.Errorf("%s = %d, want 0", rule, n)
		}
	}
	// Without the answers the rule counts them.
	bare := consistencyApply(consistencyPR(trackerNumberFixing, "failing", ""), issue(1, trackerNumberCoveredByPR, "open PR covers it"))
	if n := bare.Consistency.ByRule[conflictRuleWorkUnanswered]; n != 2 {
		t.Errorf("unanswered rows = %d (%v), want 2", n, bare.Consistency.ByRule)
	}
}

func TestStageTrackerConsistencyCountsUnreviewedRows(t *testing.T) {
	row := func(number int, review *StageTrackerWork, mods ...string) StageTrackerItem {
		it := consistencyPR(trackerNumberReviewPending, "passing", "unassigned")
		it.Number, it.Modifiers, it.Work = number, mods, &StageTrackerWork{Review: review}
		return it
	}
	resp := consistencyApply(row(1, &StageTrackerWork{}), row(2, &StageTrackerWork{Active: true}), row(3, &StageTrackerWork{}, modHold))
	if n := resp.Consistency.ByRule[conflictRuleUnreviewed]; n != 1 {
		t.Fatalf("unreviewed rows = %d (%v), want 1: not the reviewed or the held one", n, resp.Consistency.ByRule)
	}
	// Approved and waiting for its merge train slot: nobody is due to review it.
	done := row(4, &StageTrackerWork{Finished: true})
	if stageTrackerInReviewUnreviewed(done, StageTrackerSimple{Stage: simpleStageReview, Fact: simpleFactTrainSlot}) {
		t.Error("a finished review counts as unattended")
	}
}

// An issue whose pull requests are all merged has nothing in progress.
func TestStageTrackerCoverMergedLeavesPRInProgress(t *testing.T) {
	issue := StageTrackerItem{Repo: "acme/api", Number: 3, Kind: "issue", Stage: trackerNumberCoveredByPR,
		Reason: "every listed item is covered by an open or merged PR"}
	claimed := issue
	claimed.Claimant = &StageTrackerClaimant{Kind: claimantKindClanker, Login: "sam", Source: claimantSourceClaimLedger}
	merged := issue
	merged.LinkedPRs = []StageTrackerLinkedPR{{Number: 9, Modifiers: []string{"merged"}}}
	open := issue
	open.LinkedPRs = []StageTrackerLinkedPR{{Number: 9, Stage: trackerNumberFixing}}
	other := issue
	other.Reason = "open PR covers it"
	for _, tc := range []struct {
		name  string
		item  StageTrackerItem
		stage string
		asks  bool
	}{
		{"nothing open", issue, simpleStageActionable, true},
		{"its linked pull request merged", merged, simpleStageActionable, true},
		{"somebody claimed the rest", claimed, simpleStageClaimed, false},
		{"one is still open", open, simpleStagePR, false},
		{"covered by one the board does not list", other, simpleStagePR, false},
	} {
		s := consistencyApply(tc.item).Items[0].Simple
		if s.Stage != tc.stage || s.NeedsDecision != tc.asks {
			t.Errorf("%s: %+v, want %q asks %v", tc.name, *s, tc.stage, tc.asks)
		}
	}
}
