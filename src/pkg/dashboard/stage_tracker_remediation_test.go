package dashboard

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// A hive-authored 070 PR whose head was pushed BEFORE the review asked for
// changes: the recorded push is the reviewed head, not a fix.
func remediationRedPR(now time.Time) *StageTrackerItem {
	pushed := now.Add(-3 * time.Hour)
	red := now.Add(-40 * time.Minute)
	stageSince := now.Add(-39 * time.Minute)
	it := &StageTrackerItem{Repo: "org/repo", Kind: "pr", Number: 7, Head: "abc1234def", Author: "hive[bot]", AuthorKind: authorKindHive,
		Stage: trackerNumberFixing, StageSince: &stageSince, Caption: "New head pushed · CI and re-review",
		CIActivity:     &StageTrackerActivity{Head: "abc1234def", State: "passing"},
		ReviewActivity: &StageTrackerActivity{Head: "abc1234def", State: "changes_requested", Since: &red},
		Push:           &StageTrackerPush{State: pushStatePushed, Login: "hive[bot]", Since: &pushed, Sha: "abc1234def"},
		Claimant:       &StageTrackerClaimant{Kind: claimantKindHiveAgent, Login: "hive[bot]", Source: claimantSourceAuthor, Since: &stageSince}}
	stageTrackerApplyCodeActivity(it, review.DispatchState{}, nil, now)
	return it
}

func TestStageTrackerRemediationUnassignedWithoutEvidence(t *testing.T) {
	now := time.Date(2026, 11, 4, 2, 45, 0, 0, time.UTC)
	it := remediationRedPR(now)
	if it.CodeActivity.State != "pushed" || it.DisplayColumn != trackerNumberReviewPending {
		t.Fatalf("precondition: stale push marker expected, got %s col %d", it.CodeActivity.State, it.DisplayColumn)
	}
	stageTrackerApplyRemediation(it, review.DispatchState{}, nil, "scanner", now)
	if it.Remediation != nil {
		t.Fatalf("no evidence must yield no remediation record: %+v", it.Remediation)
	}
	ca := it.CodeActivity
	if ca.State != codeStateUnassigned || ca.Caption != "Needs remediation · unclaimed · next: scanner" || it.DisplayColumn != trackerNumberPRInProgress {
		t.Fatalf("unassigned word: state=%s caption=%q col=%d", ca.State, ca.Caption, it.DisplayColumn)
	}
	if !strings.Contains(ca.Detail, "switches to Remediating when") || ca.Since == nil || !ca.Since.Equal(now.Add(-40*time.Minute)) {
		t.Fatalf("detail should explain pickup triggers and date the red signal: %q since=%v", ca.Detail, ca.Since)
	}
	if it.Caption != ca.Caption {
		t.Fatalf("070 caption follows the code word: %q", it.Caption)
	}
}

func TestStageTrackerRemediationCIFailingWordAndPersonNext(t *testing.T) {
	now := time.Date(2026, 11, 4, 2, 45, 0, 0, time.UTC)
	it := remediationRedPR(now)
	it.ReviewActivity = &StageTrackerActivity{Head: it.Head, State: "unknown"}
	red := now.Add(-10 * time.Minute)
	it.CIActivity = &StageTrackerActivity{Head: it.Head, State: "failing", Since: &red}
	it.AuthorKind, it.Author, it.Claimant = authorKindHuman, "alice", nil
	stageTrackerApplyRemediation(it, review.DispatchState{}, nil, "scanner", now)
	if got := it.CodeActivity.Caption; got != "Needs remediation · unclaimed · next: @alice" {
		t.Fatalf("CI-only red names CI and the author: %q", got)
	}
}

func TestStageTrackerRemediationEvidenceKickFromFixDispatch(t *testing.T) {
	now := time.Date(2026, 11, 4, 2, 45, 0, 0, time.UTC)
	it := remediationRedPR(now)
	dispatched := now.Add(-4 * time.Minute)
	dispatch := review.DispatchState{Fixes: []review.PendingFix{{Repo: it.Repo, Number: it.Number, HeadSHA: it.Head, Agent: "scanner", Dispatched: dispatched}}}
	stageTrackerApplyRemediation(it, dispatch, nil, "scanner", now)
	ev := it.Remediation
	if ev == nil || ev.Kind != remediationKindKick || ev.Actor != "scanner" || ev.Source != "fix-dispatch" || !ev.Since.Equal(dispatched) {
		t.Fatalf("fix dispatch is kick evidence: %+v", ev)
	}
	ca := it.CodeActivity
	if ca.State != codeStateRemediating || ca.Caption != "Remediating · scanner · 4m" || !ca.Active || it.DisplayColumn != trackerNumberPRInProgress {
		t.Fatalf("remediating word: state=%s caption=%q active=%v col=%d", ca.State, ca.Caption, ca.Active, it.DisplayColumn)
	}
	if !strings.Contains(ca.Detail, "evidence: kick, fix-dispatch, since "+dispatched.Format(time.RFC3339)) {
		t.Fatalf("tooltip carries evidence kind and time: %q", ca.Detail)
	}
	// An expired dispatch is no evidence.
	dispatch.Fixes[0].Dispatched = now.Add(-review.DefaultPendingFixTTL - time.Minute)
	it = remediationRedPR(now)
	stageTrackerApplyRemediation(it, dispatch, nil, "scanner", now)
	if it.Remediation != nil || it.CodeActivity.State != codeStateUnassigned {
		t.Fatalf("expired dispatch must not read as pickup: %+v %s", it.Remediation, it.CodeActivity.State)
	}
}

func TestStageTrackerRemediationEvidenceKickFromAgentNow(t *testing.T) {
	now := time.Date(2026, 11, 4, 2, 45, 0, 0, time.UTC)
	it := remediationRedPR(now)
	at := now.Add(-2 * time.Minute)
	status := &StatusPayload{Agents: []FrontendAgent{
		{Name: "reviewer", Busy: "working", LastAction: &FrontendAgentLastAction{Repo: it.Repo, Number: it.Number, Action: github.AuditActionPRReviewed, Current: true, At: at.Format(time.RFC3339Nano)}},
		{Name: "scanner", Busy: "working", LastAction: &FrontendAgentLastAction{Repo: it.Repo, Number: it.Number, Action: github.AuditActionAgentCommentCreated, Current: true, At: at.Format(time.RFC3339Nano)}},
	}}
	stageTrackerApplyRemediation(it, review.DispatchState{}, status, "scanner", now)
	if ev := it.Remediation; ev == nil || ev.Kind != remediationKindKick || ev.Actor != "scanner" || ev.Source != "agent-now" {
		t.Fatalf("working agent on the PR after the red signal is kick evidence: %+v", ev)
	}
	// The reviewer alone is the review swarm, not a fix; an action older
	// than the red signal is the earlier turn.
	status.Agents = status.Agents[:1]
	it = remediationRedPR(now)
	stageTrackerApplyRemediation(it, review.DispatchState{}, status, "scanner", now)
	if it.Remediation != nil {
		t.Fatalf("review action is not pickup: %+v", it.Remediation)
	}
	status.Agents = []FrontendAgent{{Name: "scanner", Busy: "working", LastAction: &FrontendAgentLastAction{Repo: it.Repo, Number: it.Number, Action: github.AuditActionAgentPRCreated, Current: true, At: now.Add(-2 * time.Hour).Format(time.RFC3339Nano)}}}
	it = remediationRedPR(now)
	stageTrackerApplyRemediation(it, review.DispatchState{}, status, "scanner", now)
	if it.Remediation != nil {
		t.Fatalf("pre-signal action is not pickup: %+v", it.Remediation)
	}
}

func TestStageTrackerRemediationEvidenceClaim(t *testing.T) {
	now := time.Date(2026, 11, 4, 2, 45, 0, 0, time.UTC)
	since := now.Add(-9 * time.Minute)
	it := remediationRedPR(now)
	it.Rework = &StageTrackerRework{State: reworkStateInProgress, Actor: "bob", Evidence: reworkEvidenceClaim, Since: &since}
	stageTrackerApplyRemediation(it, review.DispatchState{}, nil, "scanner", now)
	if ev := it.Remediation; ev == nil || ev.Kind != remediationKindClaim || ev.Actor != "@bob's clanker" || ev.Source == "" {
		t.Fatalf("relay claim is claim evidence: %+v", ev)
	}
	// The fix-queue claim alone is not a live holder: with no roster row
	// reporting the PR, the board must not imply a worker is on it.
	if got := it.CodeActivity.Caption; got != "Needs remediation · unclaimed · next: scanner" {
		t.Fatalf("claim without a live holder is unclaimed: %q", got)
	}
	// The same claim WITH a live roster row (the left menu's own input) names
	// that holder, in the same words the panel groups by.
	it = remediationRedPR(now)
	it.Rework = &StageTrackerRework{State: reworkStateInProgress, Actor: "bob", Evidence: reworkEvidenceClaim, Since: &since}
	status := &StatusPayload{ClankerAgents: []FrontendClankerAgent{{
		Login: "bob", Role: "scanner", Transport: ClankerTransportRelay, InstanceID: "c-bob-1",
		Items: []FrontendClankerAgentItem{{Repo: it.Repo, Number: it.Number, Kind: taskKindFixPR, State: "working"}},
	}}}
	stageTrackerApplyRemediation(it, review.DispatchState{}, status, "scanner", now)
	if got := it.CodeActivity.Caption; got != "Remediating · @bob's scanner clanker · 9m" {
		t.Fatalf("claim word names the live holder: %q", got)
	}
	if !strings.Contains(it.CodeActivity.Detail, "held now by @bob's scanner clanker") {
		t.Fatalf("tooltip names the live holder: %q", it.CodeActivity.Detail)
	}
	// A clanker claim on the PR after the signal counts; the authorship
	// claimant never does.
	it = remediationRedPR(now)
	it.Claimant = &StageTrackerClaimant{Kind: claimantKindClanker, Login: "carol", Source: claimantSourceClaimComment, Since: &since}
	stageTrackerApplyRemediation(it, review.DispatchState{}, nil, "scanner", now)
	if ev := it.Remediation; ev == nil || ev.Kind != remediationKindClaim || ev.Actor != "@carol's clanker" {
		t.Fatalf("claim comment is claim evidence: %+v", ev)
	}
	before := now.Add(-2 * time.Hour)
	it = remediationRedPR(now)
	it.Claimant = &StageTrackerClaimant{Kind: claimantKindClanker, Login: "carol", Source: claimantSourceClaimLedger, Since: &before}
	stageTrackerApplyRemediation(it, review.DispatchState{}, nil, "scanner", now)
	if it.Remediation != nil {
		t.Fatalf("claim older than the red signal is not pickup: %+v", it.Remediation)
	}
	// A queued relay fix is a waiting word with its queue position.
	it = remediationRedPR(now)
	it.Rework = &StageTrackerRework{State: reworkStateRequested, Actor: "bob", Evidence: reworkEvidenceQueued, Ahead: 3}
	stageTrackerApplyRemediation(it, review.DispatchState{}, nil, "scanner", now)
	if it.Remediation != nil || it.CodeActivity.Caption != "Needs remediation · unclaimed · fixer queued, 3 ahead · next: @bob's clanker" {
		t.Fatalf("queued fix is waiting, not remediating: %+v %q", it.Remediation, it.CodeActivity.Caption)
	}
}

func TestStageTrackerRemediationEvidencePush(t *testing.T) {
	now := time.Date(2026, 11, 4, 2, 45, 0, 0, time.UTC)
	it := remediationRedPR(now)
	pushed := now.Add(-2 * time.Minute)
	it.Push = &StageTrackerPush{State: pushStatePushed, Login: "hive[bot]", Since: &pushed, Sha: "f269349abcdef"}
	it.Head = "f269349abcdef"
	it.CIActivity = &StageTrackerActivity{Head: it.Head, State: "running"}
	it.ReviewActivity = &StageTrackerActivity{Head: it.Head, State: "changes_requested", Since: it.ReviewActivity.Since}
	stageTrackerApplyRemediation(it, review.DispatchState{}, nil, "scanner", now)
	if ev := it.Remediation; ev == nil || ev.Kind != remediationKindPush || ev.Actor != "@hive[bot]" || ev.Head != "f269349abcdef" || ev.Source != "recorded-push" {
		t.Fatalf("push after the signal is push evidence: %+v", ev)
	}
	ca := it.CodeActivity
	if ca.State != codeStateFixPushed || ca.Caption != "Fix pushed f269349 · CI pending" || ca.Active || it.DisplayColumn != trackerNumberReviewPending {
		t.Fatalf("fix pushed word: state=%s caption=%q active=%v col=%d", ca.State, ca.Caption, ca.Active, it.DisplayColumn)
	}
	it.CIActivity.State = "passing"
	stageTrackerApplyRemediation(it, review.DispatchState{}, nil, "scanner", now)
	if got := it.CodeActivity.Caption; got != "Fix pushed f269349 · re-review pending" {
		t.Fatalf("green CI leaves the re-review: %q", got)
	}
	// 072: the author's head after the ask (rework pushed) is push evidence.
	it = remediationRedPR(now)
	it.Stage, it.Author, it.AuthorKind = trackerNumberReturned, "dave", authorKindClanker
	it.Push = nil
	it.Rework = &StageTrackerRework{State: reworkStatePushed, Actor: "dave", Evidence: reworkEvidenceCommit, Head: "0123456789", Since: &pushed}
	stageTrackerApplyCodeActivity(it, review.DispatchState{}, nil, now)
	stageTrackerApplyRemediation(it, review.DispatchState{}, nil, "scanner", now)
	if ev := it.Remediation; ev == nil || ev.Kind != remediationKindPush || ev.Actor != "@dave" || it.CodeActivity.Caption != "Fix pushed 0123456 · re-review pending" {
		t.Fatalf("rework push: %+v %q", ev, it.CodeActivity.Caption)
	}
}

func TestStageTrackerRemediationKeepsOwnerWaitAndObservedWork(t *testing.T) {
	now := time.Date(2026, 11, 4, 2, 45, 0, 0, time.UTC)
	it := remediationRedPR(now)
	it.Stage, it.Author, it.AuthorKind, it.Push = trackerNumberReturned, "erin", authorKindClanker, nil
	stageTrackerApplyCodeActivity(it, review.DispatchState{}, nil, now)
	stageTrackerApplyRemediation(it, review.DispatchState{}, nil, "scanner", now)
	ca := it.CodeActivity
	// The wait names whether a live runner holds the fix: with no roster row
	// reporting it, the word says "unclaimed" (the same suffix the holder
	// check added to the other waiting_owner words).
	if ca.State != "waiting_owner" || ca.Caption != "Waiting for @erin · fix owed · unclaimed" || it.DisplayColumn != trackerNumberPRInProgress || it.Remediation != nil {
		t.Fatalf("person-owned wait keeps its word with the red reason: state=%s caption=%q col=%d ev=%+v", ca.State, ca.Caption, it.DisplayColumn, it.Remediation)
	}
	// Observed code work already reads Remediating · agent; untouched.
	it = remediationRedPR(now)
	it.CodeActivity = &StageTrackerActivity{Head: it.Head, State: "fixing", Caption: "Remediating · scanner", Active: true, Source: "fix-dispatch+successful-edit+verified-git-worktree"}
	it.DisplayColumn = trackerNumberPRInProgress
	stageTrackerApplyRemediation(it, review.DispatchState{}, nil, "scanner", now)
	if it.CodeActivity.State != "fixing" || it.CodeActivity.Caption != "Remediating · scanner" {
		t.Fatalf("observed work keeps its word: %+v", it.CodeActivity)
	}
	// Not red, not in a fix stage: nothing changes.
	it = remediationRedPR(now)
	it.Stage = trackerNumberReviewPending
	it.ReviewActivity = &StageTrackerActivity{Head: it.Head, State: "reviewing"}
	stageTrackerApplyCodeActivity(it, review.DispatchState{}, nil, now)
	before := it.CodeActivity
	stageTrackerApplyRemediation(it, review.DispatchState{}, nil, "scanner", now)
	if it.Remediation != nil || it.CodeActivity != before {
		t.Fatalf("green PR untouched: %+v", it.CodeActivity)
	}
}

func TestStageTrackerRemediationJavaScript(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	if output, err := exec.Command(node, "--test", "stage_tracker_remediation_chevron.test.js").CombinedOutput(); err != nil {
		t.Fatalf("remediation chevron JavaScript: %v\n%s", err, output)
	}
}

// hive#16509 shape: the review swarm asked for a human decision, then the
// hive adopted the PR (074). Back in PR in progress the review word is the
// verdict's substance — changes requested — not "awaiting human decision",
// and the track is no longer active.
func TestStageTrackerAdoptedRowRewordsHumanDecision(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mutate   func(*StageTrackerItem)
		rewarded bool
	}{
		{"adopted 074", func(it *StageTrackerItem) { it.Stage = trackerNumberAdopted }, true},
		{"fixing 070", func(it *StageTrackerItem) { it.Stage = trackerNumberFixing }, true},
		{"adopted but needs human", func(it *StageTrackerItem) { it.Stage = trackerNumberAdopted; it.NeedsHuman = true }, false},
		{"adopted but on hold", func(it *StageTrackerItem) { it.Stage = trackerNumberAdopted; it.OnHold = true }, false},
		{"parked at 085", func(it *StageTrackerItem) { it.Stage = trackerNumberNeedsDecision }, false},
		{"older head", func(it *StageTrackerItem) { it.Stage = trackerNumberAdopted; it.ReviewActivity.Head = "old" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := &StageTrackerItem{Repo: "org/repo", Kind: "pr", Number: 9, Head: "abc1234def",
				ReviewActivity: &StageTrackerActivity{Head: "abc1234def", State: "human_decision", Caption: "Review findings · human decision",
					Blocker: "Should the API break?", Active: true, PerspectivesDone: 5, PerspectivesTotal: 5, Source: "verified-review-bundle"}}
			tc.mutate(it)
			stageTrackerAdoptHumanDecision(it)
			a := it.ReviewActivity
			if !tc.rewarded {
				if a.State != "human_decision" || !a.Active {
					t.Fatalf("human parking must keep the decision word: %+v", a)
				}
				return
			}
			if a.State != "changes_requested" || a.Caption != "Review findings · changes requested" || a.Active {
				t.Fatalf("adopted row should carry the verdict as changes requested, inactive: %+v", a)
			}
			if !strings.Contains(a.Detail, "asked for a human decision") || !strings.Contains(a.Detail, "Should the API break?") || !strings.HasSuffix(a.Source, "+adopted-decision") {
				t.Fatalf("the decision question and provenance ride in the detail/source: %q %q", a.Detail, a.Source)
			}
		})
	}
}

// hivecommons/hive#16643: the PR in progress chevron never carries the CI
// or Review chevron's verdict. Whatever is red, an unpicked-up PR reads
// its lifecycle word (Unassigned / Waiting for @author · fix owed) and the
// red word rides only in the detail.
func TestStageTrackerRemediationCaptionNeverNamesTrackVerdict(t *testing.T) {
	now := time.Date(2026, 11, 4, 2, 45, 0, 0, time.UTC)
	red := now.Add(-40 * time.Minute)
	for _, tc := range []struct {
		name   string
		ci     string
		review string
	}{{"ci red", "failing", "approved"}, {"review red", "passing", "changes_requested"}, {"both red", "failing", "changes_requested"}} {
		for _, owner := range []bool{false, true} {
			it := remediationRedPR(now)
			it.CIActivity = &StageTrackerActivity{Head: it.Head, State: tc.ci, Since: &red}
			it.ReviewActivity = &StageTrackerActivity{Head: it.Head, State: tc.review, Since: &red}
			if owner {
				it.Stage, it.Author, it.AuthorKind, it.Push = trackerNumberReturned, "erin", authorKindClanker, nil
				stageTrackerApplyCodeActivity(it, review.DispatchState{}, nil, now)
			}
			stageTrackerApplyRemediation(it, review.DispatchState{}, nil, "scanner", now)
			ca := it.CodeActivity
			for _, word := range []string{"CI failing", "Changes requested", "changes requested", "CI "} {
				if strings.Contains(ca.Caption, word) {
					t.Fatalf("%s owner=%v: PR in progress caption carries the track verdict %q: %q", tc.name, owner, word, ca.Caption)
				}
			}
			want := prProgressNeedsRemediationWord
			if owner {
				want = "Waiting for @erin · " + prProgressFixOwedWord
			}
			if !strings.HasPrefix(ca.Caption, want) {
				t.Fatalf("%s owner=%v: caption = %q, want prefix %q", tc.name, owner, ca.Caption, want)
			}
			if ca.Detail == "" || !(strings.Contains(ca.Detail, "CI failing") || strings.Contains(ca.Detail, "Changes requested")) {
				t.Fatalf("%s owner=%v: the red word must ride in the detail: %q", tc.name, owner, ca.Detail)
			}
		}
	}
}

// The operator-reported shape: a chip that says "Remediating" for a PR no
// live runner holds. Remediation evidence that only a claim ledger, a claim
// comment or a stale fix-queue row produced reads unclaimed; the holder is
// named only when the left menu's own roster (status.ClankerAgents) reports
// the item, so the board cannot describe a worker the panel does not list.
func TestStageTrackerRemediationClaimNamesOnlyLiveHolder(t *testing.T) {
	now := time.Date(2026, 12, 21, 17, 0, 0, 0, time.UTC)
	since := now.Add(-30 * time.Minute)
	claim := func() *StageTrackerItem {
		it := remediationRedPR(now)
		it.Rework = &StageTrackerRework{State: reworkStateInProgress, Actor: "bob", Evidence: reworkEvidenceClaim, Since: &since}
		return it
	}

	// No roster row at all: the fix-queue claim is not a live holder.
	it := claim()
	stageTrackerApplyRemediation(it, review.DispatchState{}, nil, "scanner", now)
	if got := it.CodeActivity.Caption; !strings.HasPrefix(got, "Needs remediation · unclaimed") || strings.Contains(got, "Remediating") {
		t.Fatalf("claim without a live runner must read unclaimed: %q", got)
	}

	// A reviewer holding the same PR for review is on the item, not on its
	// fix: the remediation chip stays unclaimed rather than borrowing the
	// reviewer as if it were a fixer.
	reviewer := &StatusPayload{ClankerAgents: []FrontendClankerAgent{{
		Login: "clubanderson", Role: "reviewer", Transport: ClankerTransportExternal, Instance: "worker-1",
		Items: []FrontendClankerAgentItem{{Repo: "org/repo", Number: 7, Kind: "review", State: "working"}},
	}}}
	it = claim()
	stageTrackerApplyRemediation(it, review.DispatchState{}, reviewer, "scanner", now)
	if got := it.CodeActivity.Caption; !strings.HasPrefix(got, "Needs remediation · unclaimed") {
		t.Fatalf("a review row is not a fix holder: %q", got)
	}

	// A runner holding the fix-pr is the holder, named by role so the board
	// and the panel agree on the worker.
	fixer := &StatusPayload{ClankerAgents: []FrontendClankerAgent{{
		Login: "clubanderson", Role: "guide", Transport: ClankerTransportRelay, InstanceID: "c-1-1",
		Items: []FrontendClankerAgentItem{{Repo: "org/repo", Number: 7, Kind: taskKindFixPR, State: "working"}},
	}}}
	it = claim()
	stageTrackerApplyRemediation(it, review.DispatchState{}, fixer, "scanner", now)
	if got := it.CodeActivity.Caption; !strings.HasPrefix(got, "Remediating · @clubanderson's guide clanker") {
		t.Fatalf("a live fix holder is named by role: %q", got)
	}
	if !strings.Contains(it.CodeActivity.Detail, "held now by @clubanderson's guide clanker") {
		t.Fatalf("the tooltip names the holder: %q", it.CodeActivity.Detail)
	}

	// Both rows on the same PR at once, in the order the roster actually
	// renders them (ClankerAgents sorts role-ascending, so the reviewer row
	// sorts ahead of the fixer's): the reviewer must not mask the fixer —
	// the first match is not the answer, the first REMEDIATING match is.
	// This is the live shape of the operator-reported incident: #25818 and
	// #25823 carried reviewer rows while a fixer also held the PR.
	both := &StatusPayload{ClankerAgents: []FrontendClankerAgent{
		{
			Login: "clubanderson", Role: "reviewer", Transport: ClankerTransportExternal, Instance: "worker-1",
			Items: []FrontendClankerAgentItem{{Repo: "org/repo", Number: 7, Kind: "review", State: "working"}},
		},
		{
			Login: "alice", Role: "scanner", Transport: ClankerTransportRelay, InstanceID: "c-3-1",
			Items: []FrontendClankerAgentItem{{Repo: "org/repo", Number: 7, Kind: taskKindFixPR, State: "working"}},
		},
	}}
	it = claim()
	stageTrackerApplyRemediation(it, review.DispatchState{}, both, "scanner", now)
	if got := it.CodeActivity.Caption; !strings.HasPrefix(got, "Remediating · @alice's scanner clanker") {
		t.Fatalf("a reviewer row sorting ahead must not mask the live fixer: %q", got)
	}
	if !strings.Contains(it.CodeActivity.Detail, "held now by @alice's scanner clanker") {
		t.Fatalf("the tooltip names the fixer, not the reviewer: %q", it.CodeActivity.Detail)
	}
}

// The "Waiting for…" chip must not imply a waiter either: it names the author
// it waits on and says whether a live worker holds the fix.
func TestStageTrackerWaitingOwnerStatesWhetherAHolderExists(t *testing.T) {
	now := time.Date(2026, 12, 21, 17, 0, 0, 0, time.UTC)
	makeWaiting := func() *StageTrackerItem {
		it := remediationRedPR(now)
		it.Stage, it.Push, it.Claimant, it.Rework = trackerNumberReturned, nil, nil, nil
		it.Author, it.AuthorKind = "erin", authorKindClanker
		stageTrackerApplyCodeActivity(it, review.DispatchState{}, nil, now)
		return it
	}

	it := makeWaiting()
	stageTrackerApplyRemediation(it, review.DispatchState{}, nil, "scanner", now)
	if got := it.CodeActivity.Caption; got != "Waiting for @erin · fix owed · unclaimed" {
		t.Fatalf("an unheld wait says so: %q", got)
	}

	holder := &StatusPayload{ClankerAgents: []FrontendClankerAgent{{
		Login: "erin", Role: "quality", Transport: ClankerTransportRelay, InstanceID: "c-2-1",
		Items: []FrontendClankerAgentItem{{Repo: "org/repo", Number: 7, Kind: taskKindFixPR, State: "working"}},
	}}}
	it = makeWaiting()
	stageTrackerApplyRemediation(it, review.DispatchState{}, holder, "scanner", now)
	if got := it.CodeActivity.Caption; got != "Waiting for @erin · fix owed · @erin's quality clanker" {
		t.Fatalf("a held wait names the holder: %q", got)
	}
}
