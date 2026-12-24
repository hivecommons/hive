package dashboard

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#15094: hive's hive did not show hivecommons/hive#15092
// (a human contributor's issue, opened 20:38Z) in the Activity Monitor
// until the governor republished at 20:45Z — the `opened` re-read only
// rewrote rows the status already listed. An open read for an item no
// list carries must now insert it, and the row must read as 000-new.
func TestWebhookOpenedItemInsertedIntoTracker(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	t.Cleanup(github.ResetWebhookTrackerForTestWithClock(func() time.Time { return now }))
	s, store := stageTrackerFixture(t, now)
	s.statusMu.Lock()
	s.status.Governor.NextKickAt = now.Add(7 * time.Minute).UTC().Format(time.RFC3339)
	if s.status.Repos[0].WorkBreakdown == nil {
		s.status.Repos[0].WorkBreakdown = &github.RepoWorkBreakdown{}
	}
	s.statusMu.Unlock()
	opened := now.Add(-90 * time.Second)

	triage := github.RepoWorkIssue{Repo: "acme/console", Number: 15092, Title: "Add a thing", Author: "kanrenibm", AuthorIsHuman: true, Labels: []string{"enhancement", "help wanted"}, CreatedAt: opened, UpdatedAt: opened, Bucket: "reporter_triage", Reason: "Awaiting maintainer triage label"}
	n := s.applyWebhookItemSnapshots([]github.WebhookItemSnapshot{
		// A contributor's issue the reporter gate has not admitted: the
		// classifier offers the reporter_triage row.
		{Repo: "acme/console", Number: 15092, State: "open", Title: "Add a thing", Author: "kanrenibm", Labels: []string{"enhancement", "help wanted"}, UpdatedAt: opened,
			Patch: github.WebhookItemPatch{Bucket: github.WebhookBucketUnknown, WorkIssue: &triage}},
		// A maintainer's issue the classifier admitted outright.
		{Repo: "acme/console", Number: 15095, State: "open", Title: "Maintainer ask", Author: "pat", UpdatedAt: opened,
			Patch: github.WebhookItemPatch{Bucket: github.WebhookBucketActionable, Issue: &github.Issue{Repo: "acme/console", Number: 15095, Title: "Maintainer ask", Author: "pat", AuthorIsHuman: true, CreatedAt: opened, UpdatedAt: opened}}},
		// A PR with no classification at all (the read carried no patch).
		{Repo: "acme/console", Number: 15096, IsPR: true, State: "open", Title: "Fresh PR", Author: "sam", UpdatedAt: opened},
	})
	if n != 3 {
		t.Fatalf("applyWebhookItemSnapshots inserted %d rows, want 3", n)
	}
	s.statusMu.RLock()
	repo := s.status.Repos[0]
	s.statusMu.RUnlock()
	if repo.WorkBreakdown == nil || repo.WorkBreakdown.Issues.ReporterTriage != 1 {
		t.Fatalf("issue breakdown after insert = %+v, want reporter_triage 1", repo.WorkBreakdown)
	}

	resp := s.buildStageTracker(s.status, store, now)
	it := trackerItem(t, resp, "issue", 15092)
	if it.Stage != 0 || it.StageSlug != StageTrackerNewSlug || it.New == nil {
		t.Fatalf("#15092 = stage %d slug %q new %+v, want 000-new", it.Stage, it.StageSlug, it.New)
	}
	if it.New.NextMover != StageTrackerMoverMaintainer || it.Caption != stageTrackerTriageNeededCaption || it.Actor != StageTrackerMoverMaintainer {
		t.Fatalf("#15092 caption %q actor %q new %+v, want the maintainer's triage as next mover", it.Caption, it.Actor, it.New)
	}
	// A sidelined row keeps the reporter's kind: the work-bucket copy of the
	// issue carries AuthorIsHuman, so the row does not read as an unknown
	// author just because the gate parked it.
	if it.AuthorKind != authorKindHuman {
		t.Fatalf("#15092 author_kind = %q, want %q on a reporter_triage row", it.AuthorKind, authorKindHuman)
	}
	if it.StageSince == nil || !it.StageSince.Equal(opened) {
		t.Fatalf("#15092 since = %v, want the opened time %v", it.StageSince, opened)
	}
	if len(it.New.Gates) != 3 || it.New.Gates[0].Name != "triage" || it.New.Gates[0].State != StageTrackerGateNext || it.New.Gates[1].Name != "actionable" || it.New.Gates[2].Name != "claimed" {
		t.Fatalf("#15092 gates = %+v, want triage (next) → actionable → claimed", it.New.Gates)
	}
	// The hold is decided before the awaiting label lands (hivecommons/hive#15437
	// read "New" with labels: null): the row carries the needs-triage
	// modifier the label would yield, so the Open chevron reads "Triage
	// needed" and Accept triage leads.
	if !slices.Contains(it.Modifiers, modNeedsTriage) {
		t.Fatalf("#15092 modifiers = %v, want %s on a reporter_triage row without the label", it.Modifiers, modNeedsTriage)
	}
	if !it.New.TriagePending() {
		t.Fatalf("#15092 new = %+v, want TriagePending", it.New)
	}
	if it.New.NextPassAt == nil || it.New.NextPassInSeconds != 7*60 {
		t.Fatalf("#15092 next pass = %v / %ds caption %q, want the governor's kick in 7m", it.New.NextPassAt, it.New.NextPassInSeconds, it.Caption)
	}

	it = trackerItem(t, resp, "issue", 15095)
	if it.New == nil || it.New.NextMover != StageTrackerMoverHive || it.Caption != "New · waiting for the stage-label pass (→ 010 actionable), then the scanner (next pass in 7m)" {
		t.Fatalf("#15095 = %+v caption %q, want the stage-label pass as next mover", it.New, it.Caption)
	}
	if slices.Contains(it.Modifiers, modNeedsTriage) || it.New.TriagePending() {
		t.Fatalf("#15095 (admitted reporter) modifiers = %v, must not read triage needed", it.Modifiers)
	}
	if it.New.Gates[0].Name != "triage" || it.New.Gates[0].State != StageTrackerGateDone {
		t.Fatalf("#15095 gates = %+v, want triage already done", it.New.Gates)
	}

	it = trackerItem(t, resp, "pr", 15096)
	if it.New == nil || it.New.NextMover != StageTrackerMoverHive || !strings.Contains(it.Caption, "→ 050 review pending") || it.Bucket != "other" || it.BucketReason != webhookUnclassifiedReason {
		t.Fatalf("#15096 = %+v bucket %q/%q caption %q", it.New, it.Bucket, it.BucketReason, it.Caption)
	}

	// Rows that are placed stay as they were: a held issue, a stalled PR,
	// a claimed issue, a filtered sidelined row are not "new".
	for _, probe := range []struct {
		kind   string
		number int
	}{{"issue", 7}, {"issue", 8}, {"issue", 13}, {"pr", 101}, {"pr", 102}, {"pr", 103}} {
		if got := trackerItem(t, resp, probe.kind, probe.number); got.New != nil || got.StageSlug == StageTrackerNewSlug {
			t.Fatalf("%s #%d read as new: %+v", probe.kind, probe.number, got)
		}
	}

	// The governor's next publish, built from an enumeration that began
	// before the deliveries, does not list the three; the replay keeps them.
	fresh, _ := stageTrackerFixture(t, now)
	fresh.statusMu.RLock()
	republished := *fresh.status
	fresh.statusMu.RUnlock()
	s.UpdateStatus(&republished)
	again := s.buildStageTracker(s.status, store, now)
	for _, probe := range []struct {
		kind   string
		number int
	}{{"issue", 15092}, {"issue", 15095}, {"pr", 15096}} {
		if got := trackerItem(t, again, probe.kind, probe.number); got.New == nil {
			t.Fatalf("%s #%d lost on republish: %+v", probe.kind, probe.number, got)
		}
	}
}

// An out-of-order open read behind a remembered close does not re-list
// the item (the `unlabeled` read after the `closed` one), and a stale open
// read is not an insert either.
func TestWebhookOpenedInsertRespectsRememberedClose(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	t.Cleanup(github.ResetWebhookTrackerForTestWithClock(func() time.Time { return now }))
	s, _ := stageTrackerFixture(t, now)
	closedAt := now.Add(-time.Minute)
	if n := s.applyWebhookItemSnapshots([]github.WebhookItemSnapshot{{Repo: "acme/console", Number: 8, State: "closed", UpdatedAt: closedAt}}); n == 0 {
		t.Fatal("close did not evict #8")
	}
	if n := s.applyWebhookItemSnapshots([]github.WebhookItemSnapshot{{Repo: "acme/console", Number: 8, State: "open", Title: "stale", UpdatedAt: closedAt.Add(-time.Minute)}}); n != 0 {
		t.Fatalf("stale open read behind the close inserted %d rows", n)
	}
	if n := s.applyWebhookItemSnapshots([]github.WebhookItemSnapshot{{Repo: "acme/console", Number: 8, State: "open", Title: "no timestamp"}}); n != 0 {
		t.Fatalf("untimed open read behind the close inserted %d rows", n)
	}
	if n := s.applyWebhookItemSnapshots([]github.WebhookItemSnapshot{{Repo: "acme/console", Number: 8, State: "open", Title: "reopened", UpdatedAt: closedAt.Add(time.Minute)}}); n != 1 {
		t.Fatalf("a reopen newer than the close must re-list: %d", n)
	}
}

// The 000-new derivation on its own: who moves next, the caption, and what
// is not new (hold, blocked, draft, a stage record, a placed bucket).
func TestStageTrackerNewState(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	opened := now.Add(-3 * time.Minute)
	gov := FrontendGovernor{NextKickAt: now.Add(5 * time.Minute).UTC().Format(time.RFC3339)}
	filter := &config.IssueFilterConfig{ReporterTrust: config.ReporterTrustConfig{UntrustedRequireLabels: []string{"triage/accepted", "kind/approved"}}}
	base := StageTrackerItem{Kind: "issue", Stage: 0, CreatedAt: &opened}

	n := stageTrackerNewState(base, false, filter, gov, automerge.SweepState{}, now)
	if n == nil || n.NextMover != StageTrackerMoverHive || n.Text != "New · waiting for the stage-label pass (→ 010 actionable), then the scanner (next pass in 5m)" {
		t.Fatalf("plain actionable-list issue = %+v", n)
	}
	triage := base
	triage.Bucket = "reporter_triage"
	n = stageTrackerNewState(triage, false, filter, gov, automerge.SweepState{}, now)
	if n == nil || n.NextMover != StageTrackerMoverMaintainer || n.Text != stageTrackerTriageNeededCaption || n.NextMoverText != "a maintainer's triage (add `triage/accepted` or `kind/approved`)" {
		t.Fatalf("reporter_triage issue = %+v", n)
	}
	// The accept label already on (the row menu's Accept triage, before the
	// gate's next poll moves the bucket): the hive is the next mover and the
	// triage gate reads done (hivecommons/hive#15215).
	accepted := triage
	accepted.Labels = []string{"enhancement", "Kind/Approved"}
	n = stageTrackerNewState(accepted, false, filter, gov, automerge.SweepState{}, now)
	if n == nil || n.NextMover != StageTrackerMoverHive || n.Text != "New · waiting for the stage-label pass (→ 010 actionable), then the scanner (next pass in 5m)" {
		t.Fatalf("reporter_triage issue with the accept label = %+v", n)
	}
	if len(n.Gates) != 3 || n.Gates[0].State != StageTrackerGateDone || n.Gates[0].Text != "triage accepted (kind/approved)" || n.Gates[1].State != StageTrackerGateNext {
		t.Fatalf("accepted gates = %+v", n.Gates)
	}
	accepted.Modifiers = []string{modNeedsTriage}
	if n = stageTrackerNewState(accepted, false, filter, gov, automerge.SweepState{}, now); n == nil || n.NextMover != StageTrackerMoverHive {
		t.Fatalf("a stale needs-triage beside the accept label = %+v", n)
	}
	labelled := base
	labelled.Modifiers = []string{modNeedsTriage}
	if n = stageTrackerNewState(labelled, false, nil, FrontendGovernor{}, automerge.SweepState{}, now); n == nil || n.NextMover != StageTrackerMoverMaintainer || n.Text != stageTrackerTriageNeededCaption || n.NextPassAt != nil {
		t.Fatalf("needs-triage issue without a governor kick = %+v", n)
	}
	pr := StageTrackerItem{Kind: "pr", Stage: 0, CreatedAt: &opened}
	if n = stageTrackerNewState(pr, false, filter, gov, automerge.SweepState{}, now); n == nil || n.Text != "New · waiting for the stage-label pass (→ 050 review pending) (next pass in 5m)" {
		t.Fatalf("plain PR = %+v", n)
	}
	// A PR counts down to the pass that stages PRs, which is the automerge
	// lanes' stage pass, not the governor's agent kick: when the sweep clock
	// has published its next full pass, that is the time the caption names
	// (hivecommons/hive#25848 — the caption promised the governor's cycle
	// while the lanes ran on their own, so it could not say when the PR would
	// be placed).
	sweepMoved := FrontendGovernor{NextKickAt: now.Add(40 * time.Minute).UTC().Format(time.RFC3339)}
	n = stageTrackerNewState(pr, false, filter, sweepMoved, automerge.SweepState{NextFloorAt: now.Add(2 * time.Minute)}, now)
	if n == nil || n.Text != "New · waiting for the stage-label pass (→ 050 review pending) (next pass in 2m)" {
		t.Fatalf("PR with a published stage-pass clock = %+v", n)
	}
	if n.NextPassAt == nil || !n.NextPassAt.Equal(now.Add(2*time.Minute)) || n.NextPassInSeconds != 120 {
		t.Fatalf("PR next pass = %+v (%ds), want the sweep clock's", n.NextPassAt, n.NextPassInSeconds)
	}
	// An ISSUE keeps the governor's clock: the scanner, not the stage pass,
	// is what moves an admitted issue next.
	if n = stageTrackerNewState(base, false, filter, sweepMoved, automerge.SweepState{NextFloorAt: now.Add(2 * time.Minute)}, now); n == nil || n.NextPassInSeconds != 40*60 {
		t.Fatalf("issue with both clocks = %ds, want the governor's 40m", n.NextPassInSeconds)
	}
	due := FrontendGovernor{NextKickAt: now.Add(-time.Second).UTC().Format(time.RFC3339)}
	if n = stageTrackerNewState(pr, false, filter, due, automerge.SweepState{}, now); n == nil || !strings.HasSuffix(n.Text, "(next pass due now)") || n.NextPassInSeconds != 0 {
		t.Fatalf("overdue kick = %+v", n)
	}

	notNew := map[string]StageTrackerItem{
		"stage":    {Kind: "issue", Stage: 10},
		"linked":   {Kind: "issue", LinkedPR: 15223},
		"links":    {Kind: "issue", LinkedPRs: []StageTrackerLinkedPR{{Number: 15223}}},
		"hold":     {Kind: "issue", Stage: 0, Hold: &StageTrackerHold{By: "pat"}, Modifiers: []string{modHold}},
		// A held PR is never "waiting for the stage-label pass": the hold is
		// why it is not staged, and the row says so in the hold's own words
		// (the blocker note names who set it) rather than promising a pass
		// that deliberately skips it (hivecommons/hive#25848).
		"hold pr": {Kind: "pr", Stage: 0, Hold: &StageTrackerHold{By: "pat", Source: "label"}, Modifiers: []string{modHold}},
		"blocked":  {Kind: "issue", Stage: 0, BlockedOn: []string{"#1"}, Modifiers: []string{modBlocked}},
		"draft":    {Kind: "pr", Stage: 0, Modifiers: []string{modDraft}},
		"filtered": {Kind: "issue", Stage: 0, Bucket: "filtered"},
		"advisory": {Kind: "issue", Stage: 0, Bucket: "hive_advisory"},
		"other":    {Kind: "issue", Stage: 0, Bucket: "other", BucketReason: "something the scanner said"},
	}
	for name, it := range notNew {
		if got := stageTrackerNewState(it, false, filter, gov, automerge.SweepState{}, now); got != nil {
			t.Errorf("%s read as new: %+v", name, got)
		}
	}
	if got := stageTrackerNewState(base, true, filter, gov, automerge.SweepState{}, now); got != nil {
		t.Errorf("a row with a store record read as new: %+v", got)
	}
	forge := base
	forge.Bucket, forge.BucketReason = "other", forgeUnclassifiedReason
	if got := stageTrackerNewState(forge, false, filter, gov, automerge.SweepState{}, now); got == nil {
		t.Error("a forge-cache seeded row the scanner has not classified is new")
	}
	_ = stagelabels.None
}

// The Open column renders a 000-new row as "New · since Nm" in its own
// colour, with the next mover and the gates on hover.
func TestStageTrackerNewRowRendering(t *testing.T) {
	html := indexHTML(t)
	for _, fn := range []string{"stageTrackerNewState", "stageTrackerNewLines"} {
		if _, ok := jsFuncOptional(html, fn); !ok {
			t.Fatalf("%s missing from the SPA", fn)
		}
	}
	if !strings.Contains(html, ".ham-seg.active.ham-open-new {") {
		t.Fatal("no .ham-open-new rule in the stylesheet")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — the 000-new rendering was NOT executed by this run")
	}
	script := strings.Join([]string{
		"const assert = require('assert');",
		"function esc(s) { return String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/\"/g, '&quot;'); }",
		"function agentNowClockTime(ms) { return 'T' + ms; }",
		"function agentNowAgo(ms) { return Math.round(ms / 60000) + ' min ago'; }",
		"const STAGE_TRACKER_MOTION_ACTIVE = 'active', STAGE_TRACKER_MOTION_STATIC = 'static';",
		"function stageTrackerMotion() { return STAGE_TRACKER_MOTION_STATIC; }",
		jsConstLine(t, html, "STAGE_TRACKER_PATH"),
		jsConstLine(t, html, "STAGE_TRACKER_TERMINAL"),
		jsConstLine(t, html, "STAGE_TRACKER_TRAIL_HOPS"),
		jsConstLine(t, html, "STAGE_TRACKER_PR_COLUMN"),
		jsConstLine(t, html, "STAGE_TRACKER_MERGE_COLUMN"),
		jsConstLine(t, html, "STAGE_TRACKER_NEEDS_DECISION"),
		jsConstLine(t, html, "STAGE_TRACKER_ISSUE_NEEDS_DECISION"),
		jsConstLine(t, html, "STAGE_TRACKER_ISSUE_DECISION_COLUMN"),
		jsConstLine(t, html, "STAGE_TRACKER_TRIAGE_NEEDED"),
		jsConstLine(t, html, "STAGE_TRACKER_POSSIBLY_EXISTS"),
		jsConstLine(t, html, "STAGE_TRACKER_OPEN_FOR_DISCUSSION"),
		jsConstLine(t, html, "STAGE_TRACKER_PRE_MERGE_SOAK"),
		jsConstLine(t, html, "STAGE_TRACKER_ACTIVE_WORD"),
		jsConstLine(t, html, "STAGE_TRACKER_ACTOR"),
		jsConstLine(t, html, "STAGE_TRACKER_MOD_TEXT"),
		jsConstLine(t, html, "STAGE_TRACKER_DRAFT_TIP"),
		jsConstLine(t, html, "STAGE_TRACKER_OPEN_STALE_DAYS"),
		jsConstLine(t, html, "STAGE_TRACKER_NEW_GATE_MARK"),
		jsConstBlock(t, html, "STAGE_TRACKER_ICONS"),
		stageTrackerManualMergeJS(t, html),
		stageTrackerSentinelJS(t, html),
		jsFunc(t, html, "stageTrackerIcon"),
		jsFunc(t, html, "stageTrackerHoldLabels"),
		jsFunc(t, html, "stageTrackerRegressionHandled"),
		jsFunc(t, html, "stageTrackerAnchor"),
		jsFunc(t, html, "stageTrackerSoakLeft"),
		jsFunc(t, html, "stageTrackerBlockedTip"),
		jsFunc(t, html, "stageTrackerBlockedOnPR"),
		jsFunc(t, html, "stageTrackerStaleLabelsText"),
		jsFunc(t, html, "stageTrackerRegressionText"),
		jsFunc(t, html, "stageTrackerTrailText"),
		jsFunc(t, html, "stageTrackerHopName"),
		jsFunc(t, html, "stageTrackerOpenSince"),
		jsFunc(t, html, "stageTrackerShortAgo"),
		jsFunc(t, html, "stageTrackerNewState"),
		jsFunc(t, html, "stageTrackerOpenTriageNeeded"),
		jsFunc(t, html, "stageTrackerTriagePROf"),
		jsFunc(t, html, "stageTrackerTriagePRSuffix"),
		jsFunc(t, html, "stageTrackerNewLines"),
		jsConstLine(t, html, "STAGE_TRACKER_ACTOR_NONE"),
		jsFunc(t, html, "stageTrackerStageActor"),
		jsFunc(t, html, "stageTrackerActorKind"),
		jsFunc(t, html, "stageTrackerActorTip"),
		jsFunc(t, html, "stageTrackerHumanWhy"),
		jsConstLine(t, html, "STAGE_TRACKER_HUMAN_REASON_MAX"),
		jsConstLine(t, html, "STAGE_TRACKER_HUMAN_REASON_FALLBACK"),
		jsFunc(t, html, "stageTrackerHumanReason"),
		jsFunc(t, html, "stageTrackerHeadline"),
		jsFunc(t, html, "stageTrackerSegments"),
		jsFunc(t, html, "stageTrackerWaitingOnPerson"),
		jsFunc(t, html, "stageTrackerTrackRunning"),
		jsFunc(t, html, "stageTrackerAgoWord"),
		jsFunc(t, html, "stageTrackerActivityTrackHtml"),
		jsFunc(t, html, "stageTrackerStripItems"),
		jsFunc(t, html, "stageTrackerTooltip"),
	}, "\n") + `
var _stageTracker = { stages: [] };
const now = Date.parse('2026-10-20T12:00:00Z');
const stages = [{ number: 10, label: 'Actionable', short: 'Actionable' }, { number: 20, label: 'Claimed', short: 'Claimed' }, { number: 30, label: 'PR in progress', short: 'PR in progress' }, { number: 50, label: 'Review pending', short: 'CI / Review' }, { number: 80, label: 'Awaiting merge admission', short: 'Merge gate' }, { number: 100, label: 'Merge queue', short: 'Merge queue' }];
const fresh = { repo: 'hivecommons/hive', number: 15092, kind: 'issue', title: 'Add a thing', author: 'kanrenibm', author_kind: 'human', stage: 0, stage_slug: '000-new',
  stage_since: '2026-10-20T11:52:00Z', created_at: '2026-10-20T11:52:00Z', labels: ['enhancement', 'help wanted'], bucket: 'reporter_triage',
  caption: 'Triage needed — accept or close',
  new: { since: '2026-10-20T11:52:00Z', next_mover: 'maintainer', next_mover_text: 'a maintainer\'s triage (add ` + "`triage/accepted`" + `)', next_pass_at: '2026-10-20T12:07:00Z', next_pass_in_s: 420,
    gates: [{ name: 'triage', state: 'next', text: 'a maintainer accepts triage (triage/accepted)' }, { name: 'actionable', state: 'later', text: 'the stage-label pass marks it 010 actionable' }, { name: 'claimed', state: 'later', text: 'the scanner claims it (020)' }],
    text: 'Triage needed — accept or close' } };

// A reporter-trust hold reads "Triage needed" in the Open column even
// before the needs-triage label has landed (hivecommons/hive#15437: the row
// said "New" and the ask lived only in the caption).
assert.strictEqual(stageTrackerHeadline(fresh), 'Triage needed');
assert.strictEqual(stageTrackerActorKind(fresh), 'human', 'a maintainer-gated new issue asks for a human move');
const segs = stageTrackerSegments(fresh, stages, now);
assert.strictEqual(segs[0].state, 'active');
assert.ok(segs[0].isNew, 'the Open segment is flagged new');
assert.strictEqual(segs[0].short, 'Triage needed · since 8m', segs[0].short);
const strip = stageTrackerStripItems(fresh, stages, null, now, {});
assert.ok(/<li class="ham-seg active ham-open-new"/.test(strip), strip);
assert.ok(strip.includes('<span class="ham-seg-t">Triage needed · since 8m</span>'), strip);
const chevronTip = /title="([^"]*)"/.exec(strip)[1];
assert.ok(chevronTip.startsWith('Triage needed — Next: a maintainer&#39;s triage') || chevronTip.startsWith('Triage needed — Next: a maintainer\'s triage'), chevronTip);
// With the label on (modifiers carry needs-triage) the word is the same.
const labelled = Object.assign({}, fresh, { labels: ['needs-triage'], modifiers: ['needs-triage'] });
assert.strictEqual(stageTrackerSegments(labelled, stages, now)[0].short, 'Triage needed · since 8m');
assert.strictEqual(stageTrackerHeadline(labelled), 'Triage needed');
// An admitted reporter's new issue still reads New.
const admitted = Object.assign({}, fresh, { bucket: '', new: Object.assign({}, fresh.new, { next_mover: 'hive', gates: [{ name: 'triage', state: 'done' }, { name: 'actionable', state: 'next' }] }) });
assert.strictEqual(stageTrackerSegments(admitted, stages, now)[0].short, 'New · since 8m');
assert.strictEqual(stageTrackerHeadline(admitted), 'New');
assert.ok(chevronTip.includes('next hive pass in 7m'), chevronTip);
assert.ok(chevronTip.includes('Gates ahead: triage (next) → actionable → claimed'), chevronTip);
assert.ok(chevronTip.includes('Next move: human'), chevronTip);
const tip = stageTrackerTooltip(fresh, now);
const lines = tip.split('\n');
assert.strictEqual(lines[0], 'Triage needed');
assert.ok(lines.some(l => l.startsWith('Next: a maintainer') && l.endsWith('next hive pass in 7m')), tip);
assert.ok(lines.includes('Gates ahead: triage (next) → actionable → claimed'), tip);
assert.ok(lines.includes('  claimed: the scanner claims it (020)'), tip);
assert.ok(lines.some(l => l.startsWith('Since T')), tip);

// hivecommons/hive#19843: an untriaged issue whose reporter already opened a
// PR names it — the maintainer's decision is "accept and review PR #N".
const triagePR = { number: 19850, url: 'https://github.com/hivecommons/hive/pull/19850', author: 'kanrenibm' };
const withPR = Object.assign({}, fresh, { triage_pr: triagePR });
assert.strictEqual(stageTrackerHeadline(withPR), 'Triage needed · contributor PR #19850 open');
assert.strictEqual(stageTrackerSegments(withPR, stages, now)[0].short, 'Triage needed · contributor PR #19850 open · since 8m');
assert.strictEqual(stageTrackerHeadline({ kind: 'issue', stage: 15, modifiers: [], triage_pr: triagePR }), 'Triage needed · contributor PR #19850 open', '015 names the PR too');
assert.strictEqual(stageTrackerHeadline({ kind: 'issue', stage: 15, modifiers: [] }), 'Triage needed', 'no PR, no suffix');
assert.strictEqual(stageTrackerTriagePRSuffix({ kind: 'pr', triage_pr: triagePR }), '', 'never on a PR row');
assert.strictEqual(stageTrackerTriagePRSuffix({ kind: 'issue', triage_pr: { number: 0 } }), '');

// A hive-moved new PR: the hive is the next mover, the triage gate already done reads with a tick.
const pr = { repo: 'hivecommons/hive', number: 15096, kind: 'pr', title: 'Fresh PR', stage: 0, stage_slug: '000-new', created_at: '2026-10-20T11:58:30Z',
  new: { next_mover: 'hive', next_mover_text: 'the stage-label pass (→ 050 review pending)', next_pass_at: '2026-10-20T11:59:00Z', gates: [{ name: 'review', state: 'next' }, { name: 'merge-gate', state: 'later' }], text: 'New · waiting for the stage-label pass (→ 050 review pending) (next pass due now)' } };
assert.strictEqual(stageTrackerActorKind(pr), 'hive');
// A new PR whose head the hive's review returned for changes: its author moves next, shown with the author's own icon.
const returned = Object.assign({}, pr, { author_kind: 'clanker', new: Object.assign({}, pr.new, { next_mover: 'author', next_mover_text: "the PR's author: the hive's review asked for changes on this head" }) });
assert.strictEqual(stageTrackerActorKind(returned), 'clanker');
assert.strictEqual(stageTrackerActorKind(Object.assign({}, returned, { author_kind: '' })), 'human');
assert.ok(stageTrackerNewLines(pr, now)[0].endsWith('next hive pass due now'), stageTrackerNewLines(pr, now));
assert.strictEqual(stageTrackerNewLines({ stage: 0, new: { next_mover: 'hive', gates: [{ name: 'triage', state: 'done' }, { name: 'actionable', state: 'next' }] } }, now)[1], 'Gates ahead: triage ✓ → actionable (next)');

// Not new: a plain Open row, a held row, a draft PR, a staged row — the word and the class stay as they were.
for (const it of [
  { kind: 'issue', stage: 0, caption: 'No stage recorded yet', labels: ['needs-triage'], modifiers: ['needs-triage'] },
  { kind: 'pr', stage: 0, modifiers: ['hold'], labels: ['hold'], new: { next_mover: 'hive' } },
  { kind: 'pr', stage: 0, modifiers: ['draft'], new: { next_mover: 'hive' } },
  { kind: 'issue', stage: 10, new: { next_mover: 'hive' } },
]) {
  const s = stageTrackerStripItems(it, stages, null, now, {});
  assert.ok(!s.includes('ham-open-new'), JSON.stringify(it) + ' → ' + s);
  assert.ok(!s.includes('>New'), JSON.stringify(it) + ' → ' + s);
  assert.notStrictEqual(stageTrackerHeadline(it), 'New');
}
assert.strictEqual(stageTrackerHeadline({ kind: 'issue', stage: 0, caption: 'No stage recorded yet', labels: ['needs-triage'], modifiers: ['needs-triage'] }), 'Triage needed');
assert.deepStrictEqual(stageTrackerNewLines({ stage: 0 }, now), []);

// A person's move says what for after the chevron word (hivecommons/hive#15773):
// the server's human_reason, else the row's reason, never a bare 👤.
const riding = { repo: 'hivecommons/hive', number: 15503, kind: 'issue', stage: 30, modifiers: [], labels: [], caption: 'Covered by PR #15759 — waiting for a decision on the PR',
  stage_actor: { kind: 'human', why: 'a human decision is owed — workflow path', human_reason: '#15759 needs a decision' } };
const ridingStrip = stageTrackerStripItems(riding, stages, null, now, {});
assert.ok(ridingStrip.includes('<span class="ham-human-reason"> · #15759 needs a decision</span>'), ridingStrip);
assert.strictEqual((ridingStrip.match(/ham-human-reason/g) || []).length, 1, 'the reason rides the lit chevron only: ' + ridingStrip);
assert.ok(/title="[^"]*a human decision is owed — workflow path/.test(ridingStrip), 'the full question stays in the tooltip: ' + ridingStrip);
assert.strictEqual(stageTrackerHumanReason({ stage_actor: { kind: 'human' }, reason: 'workflow files' }, 'human'), 'workflow files');
assert.strictEqual(stageTrackerHumanReason({ stage_actor: { kind: 'human' } }, 'human'), STAGE_TRACKER_HUMAN_REASON_FALLBACK);
assert.strictEqual(stageTrackerHumanReason({ stage_actor: { kind: 'hive', human_reason: 'x' } }, 'hive'), '', 'only a person\'s move carries a reason');
const long = stageTrackerHumanReason({ stage_actor: { kind: 'human', human_reason: 'keep one of the two PRs that both touch the release pipeline' } }, 'human');
assert.ok(long.length <= STAGE_TRACKER_HUMAN_REASON_MAX && long.endsWith('…'), long);
// A hive move, and a word that already carries its why, add nothing.
assert.ok(!stageTrackerStripItems(Object.assign({}, riding, { stage_actor: { kind: 'hive', why: 'an agent is on it' } }), stages, null, now, {}).includes('ham-human-reason'));
assert.ok(!strip.includes('ham-human-reason'), 'Triage needed · since 8m already says what for: ' + strip);
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
}

// hivecommons/hive#26579: the stage engine leaves an issue carrying
// hive/likely-done without a stage on purpose (stageengine issueStage,
// "merged PR awaiting confirmation"), so no stage-label pass will ever
// place it and the 000-new narration is false for its row.
func TestStageTrackerLikelyDoneIssueIsNotNew(t *testing.T) {
	now := time.Date(2026, 12, 23, 19, 9, 0, 0, time.UTC)
	row := StageTrackerItem{Kind: "issue", Stage: 0, Labels: []string{"hive/likely-done", "good first issue", "kind/bug"}}
	if stageTrackerIsNew(row, false) {
		t.Fatal("stageTrackerIsNew = true for an issue carrying hive/likely-done; want false: the stage engine leaves it without a stage on purpose")
	}
	if n := stageTrackerNewState(row, false, nil, FrontendGovernor{}, automerge.SweepState{}, now); n != nil {
		t.Fatalf("stageTrackerNewState = %+v for an issue carrying hive/likely-done; want nil", n)
	}
}

// hive/verified-open cancels hive/likely-done (ownershipLikelyDone), so the
// row stays 000-new (hivecommons/hive#26579). Passes without the fix too.
func TestStageTrackerLikelyDoneWithVerifiedOpenIsStillNew(t *testing.T) {
	now := time.Date(2026, 12, 23, 19, 9, 0, 0, time.UTC)
	row := StageTrackerItem{Kind: "issue", Stage: 0, Labels: []string{"hive/likely-done", "hive/verified-open", "good first issue", "kind/bug"}}
	if !stageTrackerIsNew(row, false) {
		t.Fatal("stageTrackerIsNew = false for an issue carrying hive/likely-done and hive/verified-open; want true: verified-open cancels likely-done")
	}
	n := stageTrackerNewState(row, false, nil, FrontendGovernor{}, automerge.SweepState{}, now)
	if n == nil || n.NextMover != StageTrackerMoverHive || n.Text != "New · waiting for the stage-label pass (→ 010 actionable), then the scanner" {
		t.Fatalf("issue carrying hive/likely-done and hive/verified-open = %+v, want the plain 000-new narration", n)
	}
}

// Only issue rows change: a pull request that carries the label keeps its
// 000-new narration (hivecommons/hive#26579). Passes without the fix too.
func TestStageTrackerLikelyDonePRRowUnchanged(t *testing.T) {
	now := time.Date(2026, 12, 23, 19, 9, 0, 0, time.UTC)
	pr := StageTrackerItem{Kind: "pr", Stage: 0, Labels: []string{"hive/likely-done"}}
	if !stageTrackerIsNew(pr, false) {
		t.Fatal("stageTrackerIsNew = false for a pull request carrying hive/likely-done; want true: only issue rows change")
	}
	n := stageTrackerNewState(pr, false, nil, FrontendGovernor{}, automerge.SweepState{}, now)
	if n == nil || n.NextMover != StageTrackerMoverHive || n.Text != "New · waiting for the stage-label pass (→ 050 review pending)" {
		t.Fatalf("pull request carrying hive/likely-done = %+v, want the plain 000-new PR narration", n)
	}
}

// An issue the reporter-trust gate still holds keeps its triage narration
// whatever done labels it wears (hivecommons/hive#26579). Passes without
// the fix too.
func TestStageTrackerLikelyDoneTriagePendingRowUnchanged(t *testing.T) {
	now := time.Date(2026, 12, 23, 19, 9, 0, 0, time.UTC)
	rows := map[string]StageTrackerItem{
		"reporter_triage bucket": {Kind: "issue", Stage: 0, Bucket: "reporter_triage", Labels: []string{"hive/likely-done", "kind/bug"}},
		"needs-triage modifier":  {Kind: "issue", Stage: 0, Labels: []string{"hive/likely-done", "needs-triage"}, Modifiers: []string{modNeedsTriage}},
	}
	for name, row := range rows {
		n := stageTrackerNewState(row, false, nil, FrontendGovernor{}, automerge.SweepState{}, now)
		if n == nil || n.NextMover != StageTrackerMoverMaintainer || n.Text != stageTrackerTriageNeededCaption || !n.TriagePending() {
			t.Errorf("likely-done issue, %s = %+v, want the triage narration unchanged", name, n)
		}
	}
}

// The row from the real builder: an actionable-list issue that carries
// hive/likely-done and has no stage label and no stage record must not read
// "New · waiting for the stage-label pass …". Its caption says what it waits
// for and a maintainer is the actor (hivecommons/hive#26579).
func TestStageTrackerLikelyDoneIssueCaption(t *testing.T) {
	now := time.Date(2026, 12, 23, 19, 9, 0, 0, time.UTC)
	s, store := stageTrackerFixture(t, now)
	created := now.Add(-20 * time.Hour)
	s.statusMu.Lock()
	s.status.Repos[0].ActionableIssues = append(s.status.Repos[0].ActionableIssues,
		github.Issue{Number: 26312, Title: "Shared CI: a test shard is failing", Author: "pat", AuthorIsHuman: true, Labels: []string{"hive/likely-done", "good first issue", "kind/bug"}, CreatedAt: created, UpdatedAt: created},
		github.Issue{Number: 26313, Title: "A plain new issue", Author: "pat", AuthorIsHuman: true, Labels: []string{"good first issue", "kind/bug"}, CreatedAt: created, UpdatedAt: created})
	s.statusMu.Unlock()

	resp := s.buildStageTracker(s.status, store, now)

	// The control row: the same issue without the label is still 000-new.
	plain := trackerItem(t, resp, "issue", 26313)
	if plain.New == nil || plain.StageSlug != StageTrackerNewSlug || !strings.HasPrefix(plain.Caption, "New · waiting for the stage-label pass (→ 010 actionable), then the scanner") {
		t.Fatalf("control issue #26313 without the label: stage_slug %q caption %q new %+v, want 000-new", plain.StageSlug, plain.Caption, plain.New)
	}

	it := trackerItem(t, resp, "issue", 26312)
	if it.New != nil || it.StageSlug == StageTrackerNewSlug {
		t.Fatalf("issue #26312 carries hive/likely-done but its row is 000-new (stage_slug %q); want no new block and the likely-done caption", it.StageSlug)
	}
	const want = "Likely done · a merged PR awaits confirmation — close it, or say what is left"
	if it.Caption != want {
		t.Fatalf("issue #26312 caption = %q, want %q", it.Caption, want)
	}
	if strings.Contains(it.Caption, "waiting for the stage-label pass") {
		t.Fatalf("issue #26312 caption still promises a stage-label pass: %q", it.Caption)
	}
	if it.Stage != 0 || it.Actor != StageTrackerMoverMaintainer {
		t.Fatalf("issue #26312 stage %d actor %q, want stage 0 (no stage is derived for it) and actor %q", it.Stage, it.Actor, StageTrackerMoverMaintainer)
	}
}

// The row the likely-done caption stamps is the maintainer's move, so it
// carries the maintainer's lead: a decision whose leading option is Close
// as completed, exactly as a churn-withheld issue gets
// (decisionForIssueChurn). Without it the row broke the documented
// invariant that a row the server marks as the maintainer's move yields an
// inline lead (activity-monitor.md, "The row's lead action, inline"), and
// the SPA's picker logged its development-host warning on every such row
// (hivecommons/hive#26579).
func TestStageTrackerLikelyDoneIssueDecision(t *testing.T) {
	now := time.Date(2026, 12, 23, 19, 9, 0, 0, time.UTC)
	s, store := stageTrackerFixture(t, now)
	created := now.Add(-20 * time.Hour)
	s.statusMu.Lock()
	s.status.Repos[0].ActionableIssues = append(s.status.Repos[0].ActionableIssues,
		github.Issue{Number: 26312, Title: "Shared CI: a test shard is failing", Author: "pat", AuthorIsHuman: true, Labels: []string{"hive/likely-done", "good first issue", "kind/bug"}, CreatedAt: created, UpdatedAt: created},
		github.Issue{Number: 26313, Title: "A plain new issue", Author: "pat", AuthorIsHuman: true, Labels: []string{"good first issue", "kind/bug"}, CreatedAt: created, UpdatedAt: created})
	s.statusMu.Unlock()

	resp := s.buildStageTracker(s.status, store, now)

	it := trackerItem(t, resp, "issue", 26312)
	d := it.DecisionNeeded
	if d == nil {
		t.Fatal("issue #26312 (likely done) carries no decision; want the maintainer's close lead")
	}
	if len(d.Options) == 0 || !d.Options[0].Lead || d.Options[0].Action != decisionActionCloseIssue || !d.Options[0].Enabled {
		t.Fatalf("issue #26312 decision options = %+v, want a leading enabled Close as completed", d.Options)
	}
	if !strings.Contains(d.Question, "likely done") || !strings.Contains(d.Question, "Close it, or say what is left") {
		t.Fatalf("issue #26312 question = %q, want the confirmation ask", d.Question)
	}
	// The alternative the caption names is an option too, not just prose.
	if !slices.ContainsFunc(d.Options, func(o StageTrackerDecisionOption) bool { return o.Action == decisionActionDirection }) {
		t.Fatalf("issue #26312 decision options = %+v, want a say-what-is-left (direction) option", d.Options)
	}
	// The control row: a plain 000-new issue asks nobody for a decision.
	if plain := trackerItem(t, resp, "issue", 26313); plain.DecisionNeeded != nil {
		t.Fatalf("control issue #26313 decision = %+v, want none", plain.DecisionNeeded)
	}
}

// A held, blocked or covered likely-done row keeps its own caption and gets
// no likely-done decision: the unlabelled-copy check in
// applyStageTrackerLikelyDone answers "would this row otherwise be new",
// and a row that would not — it is held, blocked, or an open pull request
// covers it — is not the row the likely-done narration describes
// (hivecommons/hive#26579).
func TestStageTrackerLikelyDoneHeldBlockedCoveredRowsUnchanged(t *testing.T) {
	now := time.Date(2026, 12, 23, 19, 9, 0, 0, time.UTC)
	rows := map[string]StageTrackerItem{
		"held":                  {Kind: "issue", Stage: 0, Labels: []string{"hive/likely-done"}, Hold: &StageTrackerHold{By: "pat"}, Modifiers: []string{modHold}},
		"blocked":               {Kind: "issue", Stage: 0, Labels: []string{"hive/likely-done"}, BlockedOn: []string{"#1"}, Modifiers: []string{modBlocked}},
		"covered by an open PR": {Kind: "issue", Stage: 0, Labels: []string{"hive/likely-done"}, LinkedPRs: []StageTrackerLinkedPR{{Number: 15223}}},
	}
	for name, it := range rows {
		applyStageTrackerLikelyDone(&it, false)
		if it.Caption != "" || it.Actor == StageTrackerMoverMaintainer || it.likelyDone {
			t.Errorf("%s likely-done row rewritten: caption %q actor %q likelyDone %v", name, it.Caption, it.Actor, it.likelyDone)
		}
		if d := stageTrackerDecisionNeededAt(it, nil, "", now); d != nil {
			t.Errorf("%s likely-done row decision = %+v, want none", name, d)
		}
	}
}
