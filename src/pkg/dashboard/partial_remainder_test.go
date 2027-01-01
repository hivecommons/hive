package dashboard

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The 12 issues "Let hive decide" called a tracker on 2026-12-24
// (hivecommons/hive#26711), with the labels they wore and the part of the body
// the tracker rules read.
var trackerAnswer20261224 = []struct {
	name, title, body string
	number            int
	labels            []string
	tracker           bool
}{
	{name: "crux#216", number: 216, title: "feat(session): hive-lite adopts the backend seam; file the tmux vs libghostty-vt A/B", labels: []string{github.PartiallyAddressedLabel, "approved-direction", "triage/accepted"},
		body: "Refs #209\n\n## Remaining (from #209's acceptance criteria)\n\n1. **hive-lite vendored-copy update**\n2. **A/B measurements filed**"},
	{name: "forager#137", number: 137, title: "Choose and set up Forager's permanent Flatpak source (Flathub per the spike, or a hosted repository)", labels: []string{"enhancement", github.PartiallyAddressedLabel, "triage/accepted", churnTriagedMarker}},
	{name: "hive#26367", number: 26367, title: "🐛 Duplicate pull requests for one issue: the announced close is never finished, and same-login claims do not exclude each other", labels: []string{"kind/bug", github.PartiallyAddressedLabel}},
	{name: "hive#26029", number: 26029, title: "[strategist] Non-GitHub forge operation is stalled", labels: []string{"roadmap", "hive/verified-open", "approved-direction", github.PartiallyAddressedLabel, churnTriagedMarker}},
	{name: "quorum-companion#201", number: 201, title: "Stop the laptop-speaker double transcription: cross-channel duplicate suppression (decided on #159)", labels: []string{github.PartiallyAddressedLabel, "approved-direction", churnTriagedMarker}},
	{name: "hotshot#422", number: 422, title: "feature: ship a winget package for Windows", labels: []string{"roadmap", "approved-direction", github.PartiallyAddressedLabel}, body: "- [ ] **Installer artifact:** build a Windows installer per tagged release\n- [ ] **Manifest**\n- [ ] **Docs**"},
	{name: "quorum-companion#270", number: 270, title: "Auto-start at login and a menu-bar-only mode: declined for v1, reopened by a residency report", labels: []string{github.PartiallyAddressedLabel, "approved-direction", "roadmap"}, body: "A parked, deliberately **dormant** tracker for one event"},
	{name: "hive#26148", number: 26148, title: "[architect] Constellation follow-ups tracker: the remaining RFC #5691 slices (charters, fleet headroom, App budget, shared credentials, router)", labels: []string{"roadmap", "architecture", github.PartiallyAddressedLabel}, body: "- [ ] **1. Spoke charters.**\n- [ ] **2. Fleet headroom.**\n- [ ] **3. App budget.**"},
	{name: "crux#289", number: 289, title: "[architect] Tracked commitment: first end-to-end work-services driver (Nous v2 session backend)", labels: []string{github.PartiallyAddressedLabel, "roadmap"}},
	{name: "crux#293", number: 293, title: "[guide] Credential custody epic: convert the remaining long-lived runtime-held logins to minted short-lived tokens", labels: []string{github.PartiallyAddressedLabel, "roadmap"}, body: "- [ ] **Copilot token store**\n- [ ] **Claude credential store**\n- [ ] **App key**"},
	{name: "hive#26175", number: 26175, title: "[scanner] Proven upstream candidates from the hive-lite fork — the single tracker", labels: []string{"stage/stalled", github.PartiallyAddressedLabel}, tracker: true},
	{name: "crux#227", number: 227, title: "tracking: rossoctl re-score trigger", labels: []string{"stage/stalled"}, tracker: true, body: "- [ ] rossoctl/cortex#1\n- [ ] rossoctl/cortex#2\n- [ ] rossoctl/moca#3"},
}

func remainderRow(number int, labels ...string) map[string]any {
	row := map[string]any{"number": float64(number), "title": "work", "author": "dana", "url": "https://x/1"}
	all := []any{stagelabels.Actionable.Label()}
	for _, l := range labels {
		all = append(all, l)
	}
	row["labels"] = all
	return row
}

func TestPartlyDoneIssuesAreOnOfferAndTrackersAreNot(t *testing.T) {
	var rows []map[string]any
	for _, tc := range trackerAnswer20261224 {
		row := remainderRow(tc.number, tc.labels...)
		row["title"], row["body"] = tc.title, tc.body
		detected := github.IsTrackerIssue(tc.title, tc.labels, tc.body)
		row["is_tracker"] = detected
		if got := github.RendersAsTracker(detected, github.TrackerTaskProgress(tc.body)); got != tc.tracker {
			t.Errorf("%s: tracker = %v, want %v", tc.name, got, tc.tracker)
		}
		rows = append(rows, row)
	}
	s, _ := ownerDirectionLaneServer(t, rows...)
	simpleMode(s, true)
	items, withheld := ownerDirectionLane(t, s)
	for _, tc := range trackerAnswer20261224 {
		it, offered := items[tc.number]
		if offered == tc.tracker {
			t.Errorf("%s: offered = %v withheld = %+v", tc.name, offered, withheld[tc.number])
			continue
		}
		if tc.tracker {
			if r := withheld[tc.number].Reason; r != withheldReasonTracker && r != withheldReasonUmbrella {
				t.Errorf("%s: reason = %q", tc.name, r)
			}
			continue
		}
		if !strings.HasPrefix(it.RemainderAsk, "Part of this issue is done") || !strings.HasPrefix(it.Title, it.RemainderAsk) || !strings.HasSuffix(it.Title, tc.title) {
			t.Errorf("%s: ask = %q title = %q", tc.name, it.RemainderAsk, it.Title)
		}
	}
}

// One offer per partial merge, and each of the three ways it ends.
func TestPartialRemainderOutcomes(t *testing.T) {
	const number = 137
	now := time.Now()
	setup := func(t *testing.T) (*Server, *github.IssueClaim) {
		s, _ := ownerDirectionLaneServer(t, remainderRow(number, github.PartiallyAddressedLabel, "triage/accepted"))
		simpleMode(s, true)
		claim := &github.IssueClaim{Repo: ownerDirectionRepo, Issue: number, PRNumber: 41, PRRepo: ownerDirectionRepo, MergedPR: true, Reference: true, MergedAt: now.Add(-time.Hour), ObservedAt: now.Add(time.Minute)}
		s.deps.IssueClaimed = func(repo string, n int) (github.IssueClaim, bool) {
			return *claim, repo == ownerDirectionRepo && n == number
		}
		s.deps.IssueChurn = func(repo string, n int) (github.IssueChurn, bool) {
			pr := func(num int) github.IssuePRRecord {
				return github.IssuePRRecord{Repo: repo, Issue: n, PRNumber: num, PRRepo: repo, State: github.PRStateMerged}
			}
			return github.IssueChurn{Repo: repo, Issue: n, Merged: []github.IssuePRRecord{pr(40), pr(41)}}, repo == ownerDirectionRepo && n == number
		}
		return s, claim
	}
	offered := func(t *testing.T, s *Server) (clankerRoleWorkItem, bool) {
		t.Helper()
		s.laneSnapshots().invalidate()
		items, _ := ownerDirectionLane(t, s)
		it, ok := items[number]
		return it, ok
	}
	report := func(s *Server, verdict, reason string) {
		s.contributeHub.markTaskCompletedVerdict(ownerDirectionRepo, number, "", verdict, "alice", reason)
	}
	row := func(s *Server, stage stagelabels.Stage, labels ...string) (StageTrackerItem, StageTrackerSimple) {
		items := []StageTrackerItem{{Kind: "issue", Repo: ownerDirectionRepo, Number: number, Stage: stage.Number(), Labels: append(labels, github.PartiallyAddressedLabel)}}
		s.stageTrackerApplyWorkerFindings(items, time.Now())
		simple, _ := stageTrackerResolveRow(items[0])
		return items[0], simple
	}

	t.Run("two merges are progress, and the ask names them", func(t *testing.T) {
		s, _ := setup(t)
		it, ok := offered(t, s)
		want := "Part of this issue is done (merged: #40, #41). Work out what is left from the issue's text and the owner's latest direction, then do it. If nothing is left, say so in one sentence and stop."
		if !ok || it.RemainderAsk != want {
			t.Fatalf("offered = %v ask = %q", ok, it.RemainderAsk)
		}
	})
	t.Run("a new pull request", func(t *testing.T) {
		s, claim := setup(t)
		*claim = github.IssueClaim{Repo: ownerDirectionRepo, Issue: number, PRNumber: 42, PRRepo: ownerDirectionRepo, ObservedAt: now}
		if _, ok := offered(t, s); ok {
			t.Fatal("offered while a pull request is open")
		}
	})
	t.Run("nothing left, then another merge", func(t *testing.T) {
		s, claim := setup(t)
		report(s, completionVerdictNoWorkNeeded, "all of it is on main")
		if _, ok := offered(t, s); ok {
			t.Fatal("offered again after a worker said nothing is left")
		}
		for _, stage := range []stagelabels.Stage{stagelabels.Actionable, stagelabels.IssueNeedsDecision} {
			it, simple := row(s, stage)
			ids := []string{}
			for _, a := range simple.Actions {
				ids = append(ids, a.ID+"="+a.Label)
			}
			if !simple.NeedsDecision || !strings.HasPrefix(simple.Answer, "A worker says nothing is left. Close it?") || !strings.Contains(simple.Answer, "all of it is on main") ||
				!slices.Equal(ids, []string{decisionActionCloseIssue + "=Close", decisionActionDirection + "=Say what is left"}) || it.DecisionNeeded == nil {
				t.Fatalf("stage %v: simple = %+v", stage, simple)
			}
		}
		claim.PRNumber, claim.MergedAt = 43, time.Now().Add(time.Second)
		if _, ok := offered(t, s); !ok {
			t.Fatal("another partial merge must put the rest on offer once more")
		}
	})
	t.Run("a blocker", func(t *testing.T) {
		s, _ := setup(t)
		report(s, completionVerdictBlocked, "the v0.3.0 tag is not pushed")
		if _, ok := offered(t, s); ok {
			t.Fatal("offered again after a worker named a blocker")
		}
		if _, simple := row(s, stagelabels.Actionable); !simple.NeedsDecision || !strings.Contains(simple.Why, "blocked: the v0.3.0 tag is not pushed") {
			t.Fatalf("simple = %+v", simple)
		}
	})
	t.Run("an unknown merge time does not restart the offer", func(t *testing.T) {
		s, claim := setup(t)
		claim.MergedAt = time.Time{}
		report(s, completionVerdictNoWorkNeeded, "")
		if _, ok := offered(t, s); ok {
			t.Fatal("a claim that was only re-observed put the issue back on offer")
		}
	})
}

// Owner signals, the churn hold and the detailed workflow.
func TestPartialRemainderRefusals(t *testing.T) {
	partial := github.PartiallyAddressedLabel
	closed := func(repo string, n int) (github.IssueChurn, bool) {
		pr := github.IssuePRRecord{Repo: repo, Issue: n, PRNumber: 9, PRRepo: repo, State: github.PRStateClosed}
		return github.IssueChurn{Repo: repo, Issue: n, ClosedUnmerged: []github.IssuePRRecord{pr, pr}}, true
	}
	// direction is the owner direction text the row carries when the owner
	// answered the partly done issue: it must name work, because a close
	// direction is capability-gated elsewhere (issueRequiresCloseCapability)
	// and an unread direction fails closed, so neither would put the rest of
	// the issue back on offer.
	for _, tc := range []struct {
		name      string
		labels    []string
		detailed  bool
		direction string
		churn     func(string, int) (github.IssueChurn, bool)
		reason    string // "" = on offer
	}{
		{name: "partly done", labels: []string{partial}},
		{name: "the bare spelling", labels: []string{"partially-addressed"}},
		{name: "verified open", labels: []string{partial, github.VerifiedOpenLabel}},
		{name: "already done", labels: []string{partial, ownershipLabelAlreadyDone}, reason: withheldReasonPartiallyAddressed},
		{name: "likely done", labels: []string{partial, github.LikelyDoneLabel}, reason: withheldReasonPartiallyAddressed},
		{name: "verified for closing", labels: []string{partial, github.VerifyCloseLabel}, reason: withheldReasonPartiallyAddressed},
		{name: "verified for closing, then a direction", labels: []string{partial, github.VerifyCloseLabel}, direction: "finish the remaining work"},
		{name: "blocked", labels: []string{partial, "blocked"}, reason: withheldReasonBlocked},
		{name: "two pull requests closed without merging", labels: []string{partial}, churn: closed, reason: contributorAdmissionReasonIssueChurn},
		{name: "the same, triaged", labels: []string{partial, churnTriagedMarker}, churn: closed},
		{name: "detailed workflow", labels: []string{partial}, detailed: true, reason: withheldReasonPartiallyAddressed},
		{name: "detailed workflow, with a direction", labels: []string{partial}, detailed: true, direction: "finish the remaining work"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := remainderRow(5, tc.labels...)
			if tc.direction != "" {
				row["unpark_decision"] = tc.direction
			}
			s, store := ownerDirectionLaneServer(t, row)
			simpleMode(s, !tc.detailed)
			s.deps.IssueChurn = tc.churn
			if tc.direction != "" {
				store.NoteDirection(stagelabels.Key(ownerDirectionRepo, 5), ownerDirectionAt, false)
			}
			items, withheld := ownerDirectionLane(t, s)
			if _, ok := items[5]; ok != (tc.reason == "") || withheld[5].Reason != tc.reason {
				t.Fatalf("offered = %v reason = %q, want reason %q", ok, withheld[5].Reason, tc.reason)
			}
		})
	}
}

// hivecommons/hive#26501: a row the lane withholds never promises a worker, and
// the board and the lane agree on which rows those are.
func TestWithheldRowNeverSaysItWaitsForTheScanner(t *testing.T) {
	number := 0
	repoName := ownerDirectionRepo[strings.LastIndex(ownerDirectionRepo, "/")+1:]
	issue := func(tracker bool, labels ...string) github.Issue {
		number++
		return github.Issue{Repo: ownerDirectionRepo, Number: number, Title: "work", State: "open", IsTracker: tracker, Labels: append([]string{stagelabels.Actionable.Label()}, labels...)}
	}
	for _, simple := range []bool{true, false} {
		s, store := ownerDirectionLaneServer(t)
		simpleMode(s, simple)
		number = 0
		issues := []any{issue(false), issue(true), issue(false, github.PartiallyAddressedLabel), issue(false, github.PartiallyAddressedLabel, ownershipLabelAlreadyDone),
			issue(false, "meta-tracker"), issue(false), issue(false)}
		s.deps.Config.Hub.ContributeQueueHold = []string{ownerDirectionRepo + "#6"}
		store.NoteDirection(stagelabels.Key(ownerDirectionRepo, 7), ownerDirectionAt, false)
		store.Observe(stagelabels.Key(ownerDirectionRepo, 7), stagelabels.Actionable, "actionable")
		s.contributeHub.markTaskCompletedVerdict(ownerDirectionRepo, 7, "", completionVerdictBlocked, "alice", "waits for a tag")
		status := &StatusPayload{Repos: []FrontendRepo{{Name: repoName, Full: ownerDirectionRepo, ActionableIssues: issues}}}
		s.UpdateStatus(status)
		s.laneSnapshots().invalidate()
		offered, withheld := ownerDirectionLane(t, s)
		resp := s.buildStageTracker(status, store, time.Now())
		waiting := 0
		for _, it := range resp.Items {
			_, on := offered[it.Number]
			if says := stageTrackerSaysOnOffer(it); says && !on {
				t.Errorf("simple=%v #%d: caption %q, but the lane withholds it: %+v", simple, it.Number, it.Caption, withheld[it.Number])
			} else if says {
				waiting++
			}
		}
		if waiting == 0 || len(resp.Items) != len(issues) {
			t.Fatalf("simple=%v: %d rows, %d waiting: %+v", simple, len(resp.Items), waiting, withheld)
		}
		if n := resp.Consistency.ByRule[conflictRuleCaptionWithheld]; n != 0 {
			t.Fatalf("%d withheld rows say they wait for the scanner", n)
		}
	}

	// The rule counts a row that slipped through.
	it := nextStepIssue(func(it *StageTrackerItem) {
		it.Caption, it.Withheld = stageTrackerOnOfferCaption, &StageTrackerWithheld{Reason: withheldReasonTracker, Short: "tracker"}
	})
	if n := consistencyApply(it).Consistency.ByRule[conflictRuleCaptionWithheld]; n != 1 {
		t.Fatalf("rule counted %d, want 1", n)
	}
}

// A worker's blocked report names the blocker until it lapses or somebody
// decides, in either workflow.
func TestWorkerBlockedReportStands(t *testing.T) {
	for _, simple := range []bool{true, false} {
		s, hub, it := issueFindingServer(t, &stallFallbackGH{})
		simpleMode(s, simple)
		const key = "myorg/repo1#7"
		now := time.Now()
		book := func(rec noWorkVerdictRecord) string {
			hub.completedMu.Lock()
			hub.noWorkVerdicts[key] = rec
			hub.completedMu.Unlock()
			return s.workerBlockedReport(it.Repo, it.Number, now)
		}
		rec := noWorkVerdictRecord{RecordedAt: now.Add(-time.Hour), SuppressHours: 24, Blocked: true, Reason: "the vendor has not released"}
		if got := book(rec); got != "the vendor has not released" {
			t.Fatalf("simple=%v: report = %q", simple, got)
		}
		rec.Blocked = false
		if got := book(rec); got != "" {
			t.Fatalf("simple=%v: nothing left is no blocker: %q", simple, got)
		}
		rec.Blocked = true
		if !simple {
			rec.RecordedAt = now.Add(-25 * time.Hour)
			if got := book(rec); got != "" {
				t.Fatalf("a lapsed report still names a blocker: %q", got)
			}
			rec.RecordedAt = now.Add(-time.Hour)
		}
		s.stageStore.NoteDirection(stagelabels.Key(it.Repo, it.Number), now.Add(-time.Minute), false)
		if got := book(rec); got != "" {
			t.Fatalf("simple=%v: a report from before the decision still counts: %q", simple, got)
		}
	}
}

// Two partial merges are no churn under either spelling of the label.
func TestPartialMergesAreNoChurn(t *testing.T) {
	churn := github.IssueChurn{Merged: make([]github.IssuePRRecord, 2)}
	for _, l := range []string{github.PartiallyAddressedLabel, " Hive/Partially-Addressed ", "partially-addressed"} {
		if churn.WithoutPartialMerges([]string{"bug", l}).NeedsHumanTriage() {
			t.Errorf("%q: merges still count", l)
		}
	}
	if !churn.WithoutPartialMerges([]string{"bug", ""}).NeedsHumanTriage() {
		t.Error("without the label the merges must count")
	}
}
