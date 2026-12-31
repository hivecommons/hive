package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Nothing shown may be out of date (hivecommons/hive#27710): the freshness
// layer's promises. Every test drives a fake clock past one limit and asserts
// the row changes in the same pass.

// freshnessAt is a build's freshness context at now, whose item lists ran at
// listedAt.
func freshnessAt(now, listedAt time.Time) trackerFreshness {
	return trackerFreshness{now: now, listedAt: listedAt, patchedAt: map[string]time.Time{}, limits: stageTrackerFreshnessLimitsFor(nil)}
}

// freshnessActivity is an activity track observed at at on the consistency
// head.
func freshnessActivity(state string, at time.Time) *StageTrackerActivity {
	return &StageTrackerActivity{Head: consistencyHead, State: state, ObservedAt: &at}
}

// freshnessRow is a pull request row with its own resolved state.
func freshnessRow(stage int, simple StageTrackerSimple, edit func(*StageTrackerItem)) StageTrackerItem {
	it := StageTrackerItem{Repo: "acme/api", Number: 7, Kind: "pr", Stage: stage, Head: consistencyHead, Simple: &simple}
	if edit != nil {
		edit(&it)
	}
	return it
}

// TestFactPastItsLimitMarksRowChecking: a row whose relied-on fact is past
// its named maximum age reads "checking" in the same pass, whatever the
// column; a fact within its limit changes nothing. Each kind has its own
// limit and its own observation.
func TestFactPastItsLimitMarksRowChecking(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		row      StageTrackerItem
		listedAt time.Time
		want     bool
	}{
		{name: "open state within its limit", row: freshnessRow(trackerNumberClaimed, StageTrackerSimple{Stage: simpleStageClaimed}, nil), listedAt: now.Add(-14 * time.Minute), want: false},
		{name: "open state past its limit", row: freshnessRow(trackerNumberClaimed, StageTrackerSimple{Stage: simpleStageClaimed}, nil), listedAt: now.Add(-16 * time.Minute), want: true},
		{name: "ci within its limit", row: freshnessRow(trackerNumberReviewPending, StageTrackerSimple{Stage: simpleStageCI, Fact: "2/3"}, func(it *StageTrackerItem) {
			it.CIActivity = freshnessActivity("running", now.Add(-9*time.Minute))
		}), listedAt: now.Add(-9 * time.Minute), want: false},
		{name: "ci past its limit", row: freshnessRow(trackerNumberReviewPending, StageTrackerSimple{Stage: simpleStageCI, Fact: "2/3"}, func(it *StageTrackerItem) {
			it.CIActivity = freshnessActivity("running", now.Add(-11*time.Minute))
		}), listedAt: now.Add(-11 * time.Minute), want: true},
		{name: "a review in flight within its limit", row: freshnessRow(trackerNumberReviewPending, StageTrackerSimple{Stage: simpleStageReview, Fact: "2/5"}, func(it *StageTrackerItem) {
			it.ReviewActivity = freshnessActivity("reviewing", now.Add(-59*time.Minute))
		}), listedAt: now.Add(-5 * time.Minute), want: false},
		{name: "a review in flight past its limit", row: freshnessRow(trackerNumberReviewPending, StageTrackerSimple{Stage: simpleStageReview, Fact: "2/5"}, func(it *StageTrackerItem) {
			it.ReviewActivity = freshnessActivity("reviewing", now.Add(-61*time.Minute))
		}), listedAt: now.Add(-5 * time.Minute), want: true},
		{name: "a settled review never goes stale", row: freshnessRow(trackerNumberReviewed, StageTrackerSimple{Stage: simpleStageReview, Fact: simpleFactPassed}, func(it *StageTrackerItem) {
			it.ReviewActivity = freshnessActivity(reviewStateApproved, now.Add(-61*time.Hour))
		}), listedAt: now.Add(-5 * time.Minute), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := freshnessAt(now, tc.listedAt)
			if kind, _ := f.checkingKind(tc.row); (kind != "") != tc.want {
				t.Fatalf("checking kind = %q, want checking=%v", kind, tc.want)
			}
			resp := &StageTrackerResponse{Items: []StageTrackerItem{tc.row}, freshness: f}
			stageTrackerApplyFreshness(resp)
			if resp.Items[0].Simple.Checking != tc.want {
				t.Fatalf("row checking = %v, want %v (simple = %+v)", resp.Items[0].Simple.Checking, tc.want, *resp.Items[0].Simple)
			}
			if tc.want && resp.Items[0].Simple.Fact != simpleFactChecking {
				t.Fatalf("fact = %q, want %q", resp.Items[0].Simple.Fact, simpleFactChecking)
			}
		})
	}
}

// TestAFactTheRowDoesNotReadIsNotJudged: a CI reading the row's outcome does
// not rely on (the row is claimed, past its CI) never marks the row, however
// old.
func TestAFactTheRowDoesNotReadIsNotJudged(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	row := freshnessRow(trackerNumberClaimed, StageTrackerSimple{Stage: simpleStageClaimed}, func(it *StageTrackerItem) {
		it.CIActivity = freshnessActivity("running", now.Add(-48*time.Hour))
	})
	f := freshnessAt(now, now)
	if kind, _ := f.checkingKind(row); kind != "" {
		t.Fatalf("a claimed row that reads no CI was marked stale by %q", kind)
	}
}

// TestCheckingRowOffersNothing: checking keeps the column, withdraws
// the ask and its buttons, and never names a wait time.
func TestCheckingRowOffersNothing(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	until := now.Add(30 * time.Minute)
	row := freshnessRow(trackerNumberNeedsDecision, StageTrackerSimple{
		Stage: simpleStageReview, Fact: simpleFactPassed, NeedsDecision: true, Approve: decisionActionApprove,
		Why: "The review asks for your sign-off", Wait: "worker takes it", WaitUntil: &until,
	}, nil)
	resp := &StageTrackerResponse{Items: []StageTrackerItem{row}, freshness: freshnessAt(now, now.Add(-time.Hour))}
	broke := stageTrackerApplyFreshness(resp)
	s := resp.Items[0].Simple
	if !s.Checking || s.Fact != simpleFactChecking || s.NeedsDecision || s.Approve != "" || s.Wait != "" || s.WaitUntil != nil {
		t.Fatalf("the checking row still offers something: %+v", *s)
	}
	if len(broke[0]) != 2 || broke[0][0] != conflictRuleAskOnStaleRow || broke[0][1] != conflictRuleRowStaleFact {
		t.Fatalf("rules = %v, want ask-on-stale-row then row-built-from-stale-fact", broke[0])
	}
}

// TestFreshnessRulesAreCounted: the consistency summary counts the stale-fact
// rows, and a row a webhook re-read patched after the listing is left alone.
func TestFreshnessRulesAreCounted(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	s := newTestServer()
	stale := freshnessRow(trackerNumberClaimed, StageTrackerSimple{Stage: simpleStageClaimed}, nil)
	current := freshnessRow(trackerNumberClaimed, StageTrackerSimple{Stage: simpleStageClaimed}, func(it *StageTrackerItem) { it.Number = 8 })
	resp := &StageTrackerResponse{Items: []StageTrackerItem{stale, current}, freshness: freshnessAt(now, now.Add(-2*time.Hour))}
	// The second row was patched by a webhook re-read after the listing.
	resp.freshness.patchedAt[github.ItemPatchKey("acme/api", 8, true)] = now.Add(-time.Minute)
	s.stageTrackerApplyConsistency(resp)
	if got := resp.Consistency.ByRule[conflictRuleRowStaleFact]; got != 1 {
		t.Fatalf("row-built-from-stale-fact = %d, want 1 (by_rule %v)", got, resp.Consistency.ByRule)
	}
	if resp.Items[1].Simple.Checking {
		t.Fatalf("a row patched after the listing reads checking: %+v", *resp.Items[1].Simple)
	}
	if !resp.Items[0].Simple.Checking {
		t.Fatalf("a row built from a stale listing does not read checking: %+v", *resp.Items[0].Simple)
	}
}

// TestRestoredRowsReadCheckingUntilVerified: after a restart the snapshot
// restored from disk is served until the first enumeration; its rows read
// "checking" until one of their own facts was observed after the restore,
// and a listing the restore window itself outdates reads checking whatever
// verified it — save a webhook re-read of the item, which re-read the open
// state itself.
func TestRestoredRowsReadCheckingUntilVerified(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	restored := now.Add(-3 * time.Minute)
	// The previous process enumerated five minutes before it went down, so
	// the listing itself is within its limit: only the restore makes the
	// rows unverified.
	snapshotAt := now.Add(-5 * time.Minute)
	rows := []StageTrackerItem{
		// Nothing this process has seen: checking.
		freshnessRow(trackerNumberClaimed, StageTrackerSimple{Stage: simpleStageClaimed}, func(it *StageTrackerItem) { it.Number = 1 }),
		// A CI reading observed after the restore: verified.
		freshnessRow(trackerNumberReviewPending, StageTrackerSimple{Stage: simpleStageCI, Fact: "2/3"}, func(it *StageTrackerItem) {
			it.Number = 2
			it.CIActivity = freshnessActivity("running", now.Add(-time.Minute))
		}),
		// A live holder this process has seen: verified.
		freshnessRow(trackerNumberFixing, StageTrackerSimple{Stage: simpleStagePR}, func(it *StageTrackerItem) {
			it.Number = 3
			it.LiveHolder = &StageTrackerLiveHolder{Login: "sam"}
		}),
		// A webhook re-read after the restore: verified.
		freshnessRow(trackerNumberClaimed, StageTrackerSimple{Stage: simpleStageClaimed}, func(it *StageTrackerItem) { it.Number = 4 }),
	}
	f := freshnessAt(now, snapshotAt)
	f.restoredAt = restored
	f.patchedAt[github.ItemPatchKey("acme/api", 4, true)] = now.Add(-time.Minute)
	resp := &StageTrackerResponse{Items: rows, freshness: f}
	stageTrackerApplyFreshness(resp)
	want := []bool{true, false, false, false}
	for i, w := range want {
		if resp.Items[i].Simple.Checking != w {
			t.Fatalf("row %d checking = %v, want %v: %+v", i, resp.Items[i].Simple.Checking, w, *resp.Items[i].Simple)
		}
	}
	// A listing past its own limit reads checking even on a verified row
	// whose open state nothing re-read: the CI reading verifies the head,
	// not the item's own state, so the listing is the stale fact. A webhook
	// re-read of the item re-reads that state, so the row it patched stays
	// current on the same listing.
	old := freshnessAt(now, now.Add(-40*time.Minute))
	old.restoredAt = restored
	old.patchedAt[github.ItemPatchKey("acme/api", 4, true)] = now.Add(-time.Minute)
	resp = &StageTrackerResponse{Items: []StageTrackerItem{rows[1], rows[3]}, freshness: old}
	stageTrackerApplyFreshness(resp)
	if !resp.Items[0].Simple.Checking {
		t.Fatalf("a row verified by a head reading on a listing past its limit does not read checking: %+v", *resp.Items[0].Simple)
	}
	if resp.Items[1].Simple.Checking {
		t.Fatalf("a row a webhook re-read patched after the listing reads checking: %+v", *resp.Items[1].Simple)
	}
}

// TestRestoredWindowIsReadFromTheSnapshot: the freshness context reads the
// restore marker and the listing time off the status payload.
func TestRestoredWindowIsReadFromTheSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	s := newTestServer()
	status := minimalPayload()
	status.ListedAt = now.Add(-time.Hour)
	status.RestartRefresh = &FrontendRestartRefresh{RestoredAt: now.Add(-2 * time.Minute).Format(time.RFC3339)}
	f := s.stageTrackerFreshnessOf(status, now)
	if !f.restoredAt.Equal(now.Add(-2 * time.Minute)) {
		t.Fatalf("restoredAt = %v, want the parsed RestartRefresh time", f.restoredAt)
	}
	if !f.listedAt.Equal(now.Add(-time.Hour)) {
		t.Fatalf("listedAt = %v, want the snapshot's ListedAt", f.listedAt)
	}
}

// TestMergedLedgerDropsClosedRow: a pull request the durable merged ledger
// reports merged after the snapshot's knowledge of it is dropped at the
// first cheap state check and counted; a merge the listing already knew,
// and a webhook re-read newer than the merge (a reopen), keep the row.
func TestMergedLedgerDropsClosedRow(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	merged := now.Add(-20 * time.Minute)
	s := newTestServer()
	for _, n := range []int{7, 8, 9} {
		s.mergedLedger().Record(MergedLedgerEntry{Repo: "acme/api", Number: n, MergedAt: merged}, now)
	}
	row := func(number int) StageTrackerItem {
		return StageTrackerItem{Repo: "acme/api", Number: number, Kind: "pr", Stage: trackerNumberClaimed,
			Simple: &StageTrackerSimple{Stage: simpleStageClaimed}}
	}
	build := func(listedAt time.Time, patches map[string]time.Time) *StageTrackerResponse {
		f := freshnessAt(now, listedAt)
		f.patchedAt = patches
		resp := &StageTrackerResponse{Items: []StageTrackerItem{row(7), row(8), row(9)}, freshness: f}
		s.stageTrackerDropClosedRows(resp)
		s.stageTrackerApplyConsistency(resp)
		return resp
	}

	// The listing predates every merge: all three rows drop.
	resp := build(now.Add(-time.Hour), nil)
	if len(resp.Items) != 0 {
		t.Fatalf("items = %d, want 0 (all merged after the listing)", len(resp.Items))
	}
	if got := resp.Consistency.ByRule[conflictRuleClosedStillListed]; got != 3 {
		t.Fatalf("closed-item-still-listed = %d, want 3 (by_rule %v)", got, resp.Consistency.ByRule)
	}

	// A webhook re-read newer than the merge is a reopen and keeps its row.
	patches := map[string]time.Time{github.ItemPatchKey("acme/api", 8, true): now.Add(-time.Minute)}
	resp = build(now.Add(-time.Hour), patches)
	if len(resp.Items) != 1 || resp.Items[0].Number != 8 {
		t.Fatalf("items = %d, want only the reopened #8", len(resp.Items))
	}
	// A listing newer than the merges already knows them: every row stays.
	resp = build(merged.Add(time.Minute), nil)
	if len(resp.Items) != 3 {
		t.Fatalf("items = %d, want 3 (the listing already knew the merges)", len(resp.Items))
	}
}

// TestHealthCountsCheckingRows: the health line says how many rows the hive
// is still checking, and a checking row carries no outcome and no buttons.
func TestHealthCountsCheckingRows(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: testConfigForAskPolicy()}
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	stale := askedIssueRow(simpleStageClaimed, nil)
	fresh := askedIssueRow(simpleStageOpen, func(it *StageTrackerItem) { it.Number, it.triageWaiting = 4, true })
	resp := &StageTrackerResponse{Items: []StageTrackerItem{stale, fresh}, freshness: freshnessAt(now, now.Add(-2*time.Hour))}
	// The fresh row was patched by a webhook re-read after the listing.
	resp.freshness.patchedAt[github.ItemPatchKey("acme/repo", 4, false)] = now.Add(-time.Minute)
	stageTrackerApplyFreshness(resp)
	s.stageTrackerApplyAskPolicy(resp)
	if resp.Health == nil {
		t.Fatal("no health summary")
	}
	stageTrackerAlignWaiting(resp)
	stageTrackerCountHealth(resp, true)
	if resp.Health.Checking != 1 || resp.Health.Moving != 1 || strings.Contains(resp.Health.Line, "Checking") || resp.Items[0].HealthGroup != askpolicy.GroupMoving {
		t.Fatalf("health = %+v (%s), want the row being checked counted under Moving", *resp.Health, resp.Health.Line)
	}
	row := resp.Items[0].Simple
	if !row.Checking || row.Outcome != nil || len(row.Surface.Buttons) != 0 || len(row.Surface.Menu) != 3 {
		t.Fatalf("the checking row = %+v surface %+v, want no outcome and a menu only", *row, *row.Surface)
	}
	if !resp.Items[1].Simple.NeedsDecision || resp.Items[1].Simple.Checking {
		t.Fatalf("the fresh row lost its ask or reads checking: %+v", *resp.Items[1].Simple)
	}
}

// TestFreshnessConfigLimits: the named maximum ages are read from
// dashboard.stage_tracker.freshness; a negative value never marks that kind.
func TestFreshnessConfigLimits(t *testing.T) {
	cfg := testConfigForAskPolicy()
	cfg.Dashboard.StageTracker.Freshness = config.DashboardStageTrackerFreshnessConfig{OpenStateM: -1, CIStateM: 1, ReviewStateM: 120, ClaimStateM: 30}
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	row := freshnessRow(trackerNumberClaimed, StageTrackerSimple{Stage: simpleStageClaimed}, nil)
	f := trackerFreshness{now: now, listedAt: now.Add(-2 * time.Hour), patchedAt: map[string]time.Time{}, limits: stageTrackerFreshnessLimitsFor(cfg)}
	if kind, _ := f.checkingKind(row); kind != "" {
		t.Fatalf("a disabled open-state limit marked the row stale by %q", kind)
	}
	f.limits.openState = stageTrackerFreshnessLimitsFor(nil).openState
	if kind, _ := f.checkingKind(row); kind != freshnessKindOpen {
		t.Fatalf("checking kind = %q, want open-state once the limit is back on", kind)
	}
}

// TestClaimedIssueReadsItsClaimFact: an issue row in the Claimed column
// relies on its claim reading, and a claim reading past its limit marks it.
func TestClaimedIssueReadsItsClaimFact(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	row := StageTrackerItem{Kind: "issue", Repo: "acme/api", Number: 3, Stage: trackerNumberClaimed,
		Work:         &StageTrackerWork{Active: true},
		Simple:       &StageTrackerSimple{Stage: simpleStageClaimed},
		CodeActivity: freshnessActivity("fixing", now.Add(-31*time.Minute)),
	}
	f := freshnessAt(now, now)
	if kind, _ := f.checkingKind(row); kind != freshnessKindClaim {
		t.Fatalf("checking kind = %q, want claim-state on a stale claim reading", kind)
	}
}

// TestFreshnessSurvivesTheBuild: through the whole tracker build, a snapshot
// restored from disk serves unread rows and one notice, and the first
// enumeration's fresh listing clears both.
func TestFreshnessSurvivesTheBuild(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	s, store := stageTrackerFixture(t, now)
	status := minimalPayload()
	status.HiveID = "hv-test"
	status.Repos = []FrontendRepo{{Name: "console", Full: "acme/console",
		ActionableIssues: []any{github.Issue{Repo: "acme/console", Number: 5, Title: "Stale row", Author: "mina",
			Labels: []string{"stage/020-claimed"}, CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Hour)}}}}
	status.RestartRefresh = &FrontendRestartRefresh{RestoredAt: now.Add(-time.Minute).Format(time.RFC3339)}
	s.UpdateStatus(status)
	restored := s.buildStageTracker(s.status, store, now)
	it := trackerItem(t, restored, "issue", 5)
	if it.Simple == nil || !it.Simple.Unread || it.Simple.Checking || it.Simple.NeedsDecision || it.Simple.Fact != "" {
		t.Fatalf("a restored row = %+v, want it unread, without the checking word and without an ask", it.Simple)
	}
	if restored.Restart == nil || !restored.Restart.At.Equal(now.Add(-time.Minute)) || restored.Restart.Unread != 1 {
		t.Fatalf("restart notice = %+v, want one unread row since the restart", restored.Restart)
	}
	if n := restored.Consistency.ByRule[conflictRuleRowStaleFact]; n != 0 {
		t.Fatalf("a restart counted %d rows as contradictions", n)
	}
	if h := restored.Health; h != nil && (h.Checking != 0 || strings.Contains(h.Line, "Checking")) {
		t.Fatalf("health = %+v, want the notice instead of a count", *h)
	}
	// The first enumeration publishes a fresh listing without the restore
	// marker: the same row stops checking.
	status.RestartRefresh = nil
	status.ListedAt = now.Add(-time.Minute)
	s.UpdateStatus(status)
	fresh := s.buildStageTracker(s.status, store, now)
	it = trackerItem(t, fresh, "issue", 5)
	if it.Simple == nil || it.Simple.Checking || it.Simple.Unread || fresh.Restart != nil {
		t.Fatalf("a fresh listing still reads as restored: %+v, notice %+v", it.Simple, fresh.Restart)
	}
}

// TestRowAgeRunsFromTheLatestReading: a webhook re-read is remembered past the
// next listing, and the listing read the item since.
func TestRowAgeRunsFromTheLatestReading(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	row := freshnessRow(trackerNumberClaimed, StageTrackerSimple{Stage: simpleStageClaimed}, nil)
	f := freshnessAt(now, now.Add(-5*time.Minute))
	f.patchedAt[github.ItemPatchKey("acme/api", 7, true)] = now.Add(-20 * time.Minute)
	if kind, _ := f.checkingKind(row); kind != "" {
		t.Fatalf("a row listed five minutes ago is out of date by %q because of an older re-read", kind)
	}
	f.listedAt = now.Add(-25 * time.Minute)
	if kind, _ := f.checkingKind(row); kind != freshnessKindOpen {
		t.Fatalf("checking kind = %q, want open-state when both readings are old", kind)
	}
}

// TestOwnReadingKeepsItsNamedLimit: the listing's bound covers a CI fact that
// was read with the item. A CI reading of its own keeps ci_state_m, also when
// it was taken at the very time of the listing.
func TestOwnReadingKeepsItsNamedLimit(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	listedAt := now.Add(-12 * time.Minute)
	f := freshnessAt(now, listedAt)
	f.listingFloor = 30 * time.Minute
	row := freshnessRow(trackerNumberReviewPending, StageTrackerSimple{Stage: simpleStageCI, Fact: "2/3"}, nil)
	if kind, _ := f.checkingKind(row); kind != "" {
		t.Fatalf("a CI fact read with the item is out of date by %q before the next listing", kind)
	}
	row.CIActivity = freshnessActivity("running", listedAt)
	if kind, _ := f.checkingKind(row); kind != freshnessKindCI {
		t.Fatalf("checking kind = %q, want ci-state for a CI reading past its own limit", kind)
	}
}

// TestNoRowTurnsCheckingBetweenListings walks the clock through several listing
// cycles, as the governor runs them, over a row no webhook ever touches. The
// second schedule is the one measured when the board read "checking" for two
// minutes of every listing.
func TestNoRowTurnsCheckingBetweenListings(t *testing.T) {
	// A cycle starts after the one before it; its listing is on the board
	// shown after its start.
	type cycle struct{ after, shown time.Duration }
	for _, tc := range []struct {
		name      string
		intervalS int
		cycles    []cycle
	}{
		{"webhook pace", 900, []cycle{{0, 5 * time.Minute}, {15 * time.Minute, 5 * time.Minute}, {15 * time.Minute, 8 * time.Minute}}},
		{"cycles longer than the interval", 120, []cycle{{0, 470 * time.Second}, {686 * time.Second, 320 * time.Second}, {600 * time.Second, 320 * time.Second}}},
		{"a slow cycle after a short one", 120, []cycle{{0, time.Minute}, {3 * time.Minute, time.Minute}, {20 * time.Minute, 13 * time.Minute}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			begin := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
			var starts []time.Time
			at := begin
			for _, c := range tc.cycles {
				at = at.Add(c.after)
				starts = append(starts, at)
			}
			row := freshnessRow(trackerNumberClaimed, StageTrackerSimple{Stage: simpleStageClaimed}, nil)
			var now time.Time
			loop := func() EvalLoopStatus {
				out := EvalLoopStatus{IntervalS: tc.intervalS}
				for i, start := range starts {
					if start.After(now) {
						break
					}
					out.ListingStartedAt = start
					if i > 0 {
						out.ListingGap = start.Sub(starts[i-1])
					}
				}
				return out
			}
			s := newTestServer()
			s.deps = &Dependencies{EvalLoop: loop}
			status := minimalPayload()
			end := starts[len(starts)-1].Add(tc.cycles[len(starts)-1].shown)
			for now = begin.Add(tc.cycles[0].shown); !now.After(end); now = now.Add(10 * time.Second) {
				for i, start := range starts {
					if !start.Add(tc.cycles[i].shown).After(now) {
						status.ListedAt = start
					}
				}
				if kind, _ := s.stageTrackerFreshnessOf(status, now).checkingKind(row); kind != "" {
					t.Fatalf("%s after the first listing began the row reads checking (%s) on a listing %s old", now.Sub(begin), kind, now.Sub(status.ListedAt))
				}
			}
			// Listings that stop arriving do mark it.
			now = end.Add(time.Hour)
			if kind, _ := s.stageTrackerFreshnessOf(status, now).checkingKind(row); kind != freshnessKindOpen {
				t.Fatalf("an hour without a listing: checking kind = %q, want open-state", kind)
			}
		})
	}
}

// TestDroppedMergedPRLeavesNoTrace: the whole build of a snapshot that still
// lists two merged pull requests. The one that was waiting for a decision is in
// no header count and no waiting list, and the issue the other one fixes no
// longer rides it.
func TestDroppedMergedPRLeavesNoTrace(t *testing.T) {
	const asking, fixes, fixed = 104, 103, 8
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	s, store := stageTrackerFixture(t, now)
	s.status.ListedAt = now.Add(-10 * time.Minute)
	before := s.buildStageTracker(s.status, store, now)
	if !trackerItem(t, before, "pr", asking).NeedsHuman || len(trackerItem(t, before, "issue", fixed).LinkedPRs) != 1 {
		t.Fatalf("fixture: #%d must need a person and #%d must ride #%d", asking, fixed, fixes)
	}
	for _, number := range []int{asking, fixes} {
		s.mergedLedger().Record(MergedLedgerEntry{Repo: "acme/console", Number: number, MergedAt: now.Add(-5 * time.Minute)}, now)
	}

	after := s.buildStageTracker(s.status, store, now)
	if got := after.Consistency.ByRule[conflictRuleClosedStillListed]; got != 2 {
		t.Fatalf("closed-item-still-listed = %d, want 2", got)
	}
	if after.NeedsHuman != before.NeedsHuman-1 {
		t.Fatalf("needs_human = %d, want %d: the merged #%d is still counted", after.NeedsHuman, before.NeedsHuman-1, asking)
	}
	if after.OpenPRs != before.OpenPRs-2 {
		t.Fatalf("open PRs = %d, want %d", after.OpenPRs, before.OpenPRs-2)
	}
	for _, w := range append(after.WaitingOnHuman.Items, after.YourTurn.Items...) {
		if w.Type == "pr" && (w.Number == asking || w.Number == fixes) {
			t.Fatalf("the merged #%d still waits on a person: %+v", w.Number, w)
		}
	}
	if linked := trackerItem(t, after, "issue", fixed).LinkedPRs; len(linked) != 0 {
		t.Fatalf("#%d still rides a merged pull request: %+v", fixed, linked)
	}
}

// TestCheckingIssueStaysCheckingOnACurrentPR: an issue whose own facts are out
// of date takes its pull request's column and nothing else, and the pull
// request's question, which only that row can draw, is not counted as waiting
// until the row is current.
func TestCheckingIssueStaysCheckingOnACurrentPR(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	build := func(listedAt time.Time) *StageTrackerResponse {
		pr := consistencyPR(85, "passing", "human_decision")
		pr.NestedUnder, pr.HumanGate = 3, &StageTrackerHumanGate{Reasons: []string{gateReasonReview}}
		issue := StageTrackerItem{Repo: "acme/api", Number: 3, Kind: "issue", Stage: 40, Mirrored: true,
			LinkedPRs: []StageTrackerLinkedPR{{Number: 7, Stage: 85, DrawnUnder: 3}}}
		f := freshnessAt(now, listedAt)
		f.patchedAt[github.ItemPatchKey("acme/api", 7, true)] = now.Add(-time.Minute)
		resp := &StageTrackerResponse{GeneratedAt: now, Items: []StageTrackerItem{issue, pr}, freshness: f,
			WaitingOnHuman: StageTrackerWaitingOnHuman{Count: 1, Items: []StageTrackerWaitingItem{{Repo: "acme/api", Number: 7, Type: "pr"}}}}
		(&Server{}).stageTrackerApplyConsistency(resp)
		return resp
	}

	current := build(now.Add(-time.Minute))
	if s := current.Items[0].Simple; s.Checking || !s.NeedsDecision || current.WaitingOnHuman.Count != 1 {
		t.Fatalf("a current issue reads %+v with %d waiting, want its pull request's question", *s, current.WaitingOnHuman.Count)
	}

	stale := build(now.Add(-20 * time.Minute))
	s := stale.Items[0].Simple
	if !s.Checking || s.Fact != simpleFactChecking || s.NeedsDecision || s.PR != 7 || s.Stage != simpleStageReview {
		t.Fatalf("a stale issue on a current pull request reads %+v, want Review and checking, with no question", *s)
	}
	if stale.Items[1].Simple.Checking {
		t.Fatalf("the current pull request reads checking: %+v", *stale.Items[1].Simple)
	}
	if stale.WaitingOnHuman.Count != 0 || stale.YourTurn.Count != 0 || stale.Items[1].WaitingOnYou {
		t.Fatalf("waiting = %+v, want nothing: no row draws the question", stale.WaitingOnHuman.Items)
	}
}

// TestRestartedIssueShowsAReadPR: after a restart an issue the hive has not
// read shows the state of its pull request once that one was read, as a check
// webhook does. Observed 2026-12-29 on the hivecommons hive (v6): at 19:24:30,
// twelve minutes after a restart, eleven issues in CI were empty while their
// pull requests read 91/95 and the like (hivecommons/hive#28250).
func TestRestartedIssueShowsAReadPR(t *testing.T) {
	now := time.Date(2026, 12, 29, 19, 24, 30, 0, time.UTC)
	restored := now.Add(-12 * time.Minute)
	read, unread := now.Add(-8*time.Second), restored.Add(-time.Minute)
	pr := func(number int, at time.Time) StageTrackerItem {
		return freshnessRow(trackerNumberReviewPending, StageTrackerSimple{Stage: simpleStageCI, Fact: "91/95"}, func(it *StageTrackerItem) {
			it.Number, it.CIActivity = number, freshnessActivity("running", at)
		})
	}
	linked := func(numbers ...int) (out []StageTrackerLinkedPR) {
		for _, n := range numbers {
			out = append(out, StageTrackerLinkedPR{Number: n, Stage: trackerNumberReviewPending, DrawnUnder: 3})
		}
		return out
	}
	elsewhere := []StageTrackerLinkedPR{{Number: 7, Stage: trackerNumberReviewPending, DrawnUnder: 4}}
	closed := append(linked(7), StageTrackerLinkedPR{Number: 9, State: "closed"})
	for _, tc := range []struct {
		name     string
		listedAt time.Time
		simple   StageTrackerSimple
		linked   []StageTrackerLinkedPR
		prs      []StageTrackerItem
		checking bool
	}{
		{"its pull request was read", restored, StageTrackerSimple{}, linked(7), []StageTrackerItem{pr(7, read)}, false},
		{"a closed pull request does not count", restored, StageTrackerSimple{}, closed, []StageTrackerItem{pr(7, read)}, false},
		{"its pull request was not read", restored, StageTrackerSimple{}, linked(7), []StageTrackerItem{pr(7, unread)}, true},
		{"one of two was not read", restored, StageTrackerSimple{}, linked(7, 8), []StageTrackerItem{pr(7, read), pr(8, unread)}, true},
		{"its pull request is not on the board", restored, StageTrackerSimple{}, linked(7), nil, true},
		{"no pull request", restored, StageTrackerSimple{}, nil, []StageTrackerItem{pr(7, read)}, true},
		{"drawn under another issue", restored, StageTrackerSimple{}, elsewhere, []StageTrackerItem{pr(7, read)}, true},
		{"a question of its own", restored, StageTrackerSimple{NeedsDecision: true}, linked(7), []StageTrackerItem{pr(7, read)}, true},
		{"its own facts are out of date", now.Add(-time.Hour), StageTrackerSimple{}, linked(7), []StageTrackerItem{pr(7, read)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := freshnessAt(now, tc.listedAt)
			f.restoredAt = restored
			// The pull requests' own open state, so that only the case's
			// reading decides whether this process has read them.
			for _, p := range tc.prs {
				if p.CIActivity.ObservedAt.After(restored) {
					f.patchedAt[github.ItemPatchKey("acme/api", p.Number, true)] = read
				}
			}
			issue := StageTrackerItem{Repo: "acme/api", Number: 3, Kind: "issue", Stage: 40, Simple: &tc.simple, LinkedPRs: tc.linked}
			resp := &StageTrackerResponse{Items: append([]StageTrackerItem{issue}, tc.prs...), freshness: f}
			stageTrackerApplyFreshness(resp)
			if got := resp.Items[0].Simple.Checking; got != tc.checking {
				t.Fatalf("issue checking = %v, want %v", got, tc.checking)
			}
		})
	}

	t.Run("on the finished board", func(t *testing.T) {
		row := consistencyPR(50, "running", "pending")
		row.NestedUnder, row.CIActivity.ObservedAt = 3, &read
		issue := StageTrackerItem{Repo: "acme/api", Number: 3, Kind: "issue", Stage: 40, LinkedPRs: linked(7)}
		f := freshnessAt(now, restored)
		f.restoredAt = restored
		resp := &StageTrackerResponse{GeneratedAt: now, Items: []StageTrackerItem{issue, row}, freshness: f}
		s := newTestServer()
		s.deps = &Dependencies{Config: testConfigForAskPolicy()}
		s.stageTrackerApplyConsistency(resp)
		if row := resp.Items[0].Simple; row.Unread || row.Checking || row.PR != 7 || row.Stage != simpleStageCI {
			t.Fatalf("the issue reads %+v, want its pull request's CI", *row)
		}
		if resp.Restart == nil || resp.Restart.Unread != 0 || resp.Health.Moving != 1 {
			t.Fatalf("restart = %+v, health = %+v, want nothing unread and one row moving", resp.Restart, resp.Health)
		}
	})
}

// TestLaterPassesKeepCheckingRows: the passes that give a row a question or a
// claim line of its own leave a checking row as it is.
func TestLaterPassesKeepCheckingRows(t *testing.T) {
	checking := func(number, pr int, stage string) StageTrackerItem {
		it := StageTrackerItem{Repo: "acme/api", Number: number, Kind: "issue", Simple: &StageTrackerSimple{Stage: stage, PR: pr}}
		stageTrackerMarkChecking(&it)
		return it
	}
	unchanged := func(t *testing.T, it StageTrackerItem) {
		t.Helper()
		if s := it.Simple; !s.Checking || s.NeedsDecision || s.Fact != simpleFactChecking || s.Why != simpleWhyChecking || s.Claim != "" {
			t.Fatalf("#%d reads %+v, want it to stay checking and ask nothing", it.Number, *s)
		}
	}
	t.Run("its own question in a group", func(t *testing.T) {
		items := []StageTrackerItem{checking(3, 7, simpleStageCI), checking(4, 7, simpleStageCI)}
		asks := StageTrackerSimple{Stage: simpleStageActionable, NeedsDecision: true, Why: "The owner must choose."}
		stageTrackerKeepOwnAsks(items, map[int]StageTrackerSimple{0: asks, 1: asks})
		unchanged(t, items[0])
		unchanged(t, items[1])
	})
	t.Run("the question of a pull request nested elsewhere", func(t *testing.T) {
		pr := consistencyPR(85, "passing", "human_decision")
		pr.NestedUnder, pr.Simple = 3, &StageTrackerSimple{Stage: simpleStageReview, NeedsDecision: true}
		items := []StageTrackerItem{checking(3, 9, simpleStageCI), checking(4, 7, simpleStageReview), pr}
		stageTrackerDrawNestedAsks(items)
		unchanged(t, items[1])
	})
	t.Run("the claim line", func(t *testing.T) {
		it := checking(3, 0, simpleStageClaimed)
		stageTrackerSettleClaimed(&it, time.Now())
		unchanged(t, it)
		if it.Simple.Stage != simpleStageClaimed {
			t.Fatalf("stage = %q, want %q", it.Simple.Stage, simpleStageClaimed)
		}
	})
}
