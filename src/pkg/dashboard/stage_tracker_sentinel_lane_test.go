package dashboard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/evidence"
	"github.com/hivecommons/hive/pkg/github"
)

// stageTrackerSentinelJS is the sentinel-alert surface the row builders
// depend on (constants + the pure helpers), for every node harness
// that runs stageTrackerSegments / stageTrackerChipsHtml.
func stageTrackerSentinelJS(t *testing.T, html string) string {
	t.Helper()
	return strings.Join([]string{
		jsConstLine(t, html, "STAGE_TRACKER_SENTINEL_CHIP"),
		jsConstLine(t, html, "STAGE_TRACKER_SENTINEL_TIP"),
		jsConstLine(t, html, "STAGE_TRACKER_SENTINEL_TIP_FALLBACK"),
		jsConstLine(t, html, "STAGE_TRACKER_SHORT_SHA"),
		jsConstLine(t, html, "STAGE_TRACKER_DEFERRED_NOTE"),
		jsFunc(t, html, "stageTrackerDeferredMods"),
		jsFunc(t, html, "stageTrackerSentinelTip"),
		jsFunc(t, html, "stageTrackerReturnedAuthor"),
		jsFunc(t, html, "stageTrackerToolingSuffix"),
		jsFunc(t, html, "stageTrackerReturnedWord"),
		jsFunc(t, html, "stageTrackerDirectionCarrier"),
		jsConstLine(t, html, "STAGE_TRACKER_SENTINEL_PILL"),
		jsConstLine(t, html, "STAGE_TRACKER_SENTINEL_NOTICE_NAME"),
		jsFunc(t, html, "stageTrackerSentinelAlertOpen"),
		jsFunc(t, html, "stageTrackerSentinelPillHtml"),
	}, "\n")
}

// stageTrackerManualMergeJS is the 090 manual-merge surface (the stage
// number, the word and its builder) and the 085 unauthorized one every
// harness that runs stageTrackerSegments needs beside the sentinel one.
func stageTrackerManualMergeJS(t *testing.T, html string) string {
	t.Helper()
	return strings.Join([]string{
		jsConstLine(t, html, "STAGE_TRACKER_READY_FOR_HUMAN_MERGE"),
		jsConstLine(t, html, "STAGE_TRACKER_MANUAL_MERGE_WORD"),
		jsConstLine(t, html, "STAGE_TRACKER_BREAKING_CHANGE_CODE"),
		jsConstLine(t, html, "STAGE_TRACKER_READY_FOR_HUMAN_MERGE_WORD"),
		jsConstLine(t, html, "STAGE_TRACKER_HUMAN_MERGE_REASON_WORD"),
		jsFunc(t, html, "stageTrackerHumanMergeReasonWord"),
		jsFunc(t, html, "stageTrackerManualMergeWord"),
		jsFunc(t, html, "stageTrackerReadyForHumanWord"),
		jsConstLine(t, html, "STAGE_TRACKER_HUMAN_GATED"),
		jsConstLine(t, html, "STAGE_TRACKER_UNAUTHORIZED_WORD"),
		jsConstLine(t, html, "STAGE_TRACKER_UNAUTHORIZED_WHERE"),
		jsFunc(t, html, "stageTrackerUnauthorizedWho"),
		jsFunc(t, html, "stageTrackerUnauthorizedWord"),
		jsFunc(t, html, "stageTrackerPersonActsOnPR"),
		jsConstLine(t, html, "STAGE_TRACKER_ADOPTED_BY_HIVE"),
		jsFunc(t, html, "stageTrackerAdoptedWord"),
	}, "\n")
}

func writeSentinelBundle(t *testing.T, root, repo string, number int, head string, findings []evidence.SentinelFinding, actions ...evidence.Action) {
	t.Helper()
	path := github.ReviewEvidencePath(root, repo, number, head)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	b := evidence.Bundle{SchemaVersion: evidence.SchemaVersion, Repo: repo, Number: number, HeadSHA: head, Sentinel: findings, HumanActions: actions}
	if err := evidence.Seal(&b, nil); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestStageTrackerSentinelFlag pins the snapshot side: a PR wearing the
// configured sentinel label carries sentinel_alert (label only: no count,
// no reason); a PR whose current head's evidence bundle records findings
// carries it too, with the count and the first finding's summary; a PR
// with neither does not; an issue never does; and a webhook label patch
// flips the flag on the next build without a governor cycle.
func TestStageTrackerSentinelFlag(t *testing.T) {
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	t.Cleanup(github.ResetWebhookTrackerForTestWithClock(func() time.Time { return now }))
	prev := github.ReviewEvidenceRoot
	root := filepath.Join(t.TempDir(), "evidence")
	github.ReviewEvidenceRoot = root
	t.Cleanup(func() { github.ReviewEvidenceRoot = prev })

	s, store := stageTrackerFixture(t, now)
	const headEvidence = "feedface0123456789abcdef0123456789abcdef"
	const headClean = "0badf00d0123456789abcdef0123456789abcdef"
	const headCleared = "c1ea4ed00123456789abcdef0123456789abcdef"
	writeSentinelBundle(t, root, "acme/console", 110, headEvidence, []evidence.SentinelFinding{
		{Rule: "sensitive_path", Summary: "touches OWNERS", Paths: []string{"OWNERS"}, Notice: true},
		{Rule: "workflow_permissions", Summary: "widens workflow permissions", Notice: true},
	})
	// A bundle for a superseded head says nothing about the current one.
	writeSentinelBundle(t, root, "acme/console", 111, "0ld0ld0ld", []evidence.SentinelFinding{{Rule: "test_removal", Summary: "deletes tests"}})
	// A blocking alert on the current head whose label a maintainer removed:
	// the sweep only re-applies it on a new head, so the row is not flagged.
	writeSentinelBundle(t, root, "acme/console", 120, headCleared, []evidence.SentinelFinding{{Rule: "sensitive_path", Summary: "touches a workflow"}})
	s.statusMu.Lock()
	s.status.Repos[0].OpenPrs = append(s.status.Repos[0].OpenPrs,
		// Label only, parked on a person.
		FrontendPR{PullRequest: github.PullRequest{Number: 109, Title: "Widen perms", Author: "mallory", HeadSHA: headClean, Labels: []string{"stage/085-needs-decision", config.DefaultSentinelLabel}}},
		// Evidence only (a trusted author's notice: comment, no label), in review.
		FrontendPR{PullRequest: github.PullRequest{Number: 110, Title: "Owners tweak", Author: "pat", HeadSHA: headEvidence, Labels: []string{"stage/050-review-pending"}}},
		// Stale evidence on an older head: clean.
		FrontendPR{PullRequest: github.PullRequest{Number: 111, Title: "Re-pushed", Author: "pat", HeadSHA: headClean, Labels: []string{"stage/050-review-pending"}}},
		// Alert evidence on the current head, label removed by a maintainer.
		FrontendPR{PullRequest: github.PullRequest{Number: 120, Title: "Bump action", Author: "renovate[bot]", HeadSHA: headCleared, Labels: []string{"stage/085-needs-decision"}}},
	)
	s.statusMu.Unlock()

	resp := s.buildStageTracker(s.status, store, now)
	labelled := trackerItem(t, resp, "pr", 109)
	if labelled.SentinelNotice {
		t.Fatal("a live blocking label must not become an informational notice")
	}
	if !labelled.SentinelAlert || labelled.SentinelFindings != 0 || labelled.SentinelReason != "" {
		t.Fatalf("label-only PR 109 = alert %v findings %d reason %q", labelled.SentinelAlert, labelled.SentinelFindings, labelled.SentinelReason)
	}
	if labelled.Stage != trackerNumberNeedsDecision {
		t.Fatalf("PR 109 stage = %d, want 085", labelled.Stage)
	}
	evid := trackerItem(t, resp, "pr", 110)
	if !evid.SentinelNotice {
		t.Fatal("verified trusted-author findings without a blocking label must be informational")
	}
	if !evid.SentinelAlert || evid.SentinelFindings != 2 || evid.SentinelReason != "touches OWNERS (+1 more)" || evid.Head != headEvidence {
		t.Fatalf("evidence PR 110 = alert %v findings %d reason %q head %q", evid.SentinelAlert, evid.SentinelFindings, evid.SentinelReason, evid.Head)
	}
	if stale := trackerItem(t, resp, "pr", 111); stale.SentinelAlert || stale.SentinelFindings != 0 {
		t.Fatalf("a bundle for a superseded head must not flag PR 111: %+v", stale)
	}
	// Cleared: no alert, but the findings still fill the tooltip (#14579).
	if cleared := trackerItem(t, resp, "pr", 120); cleared.SentinelAlert || cleared.SentinelFindings != 1 || cleared.SentinelReason != "touches a workflow" {
		t.Fatalf("an alert a maintainer cleared on this head must not flag PR 120: %+v", cleared)
	}
	for _, it := range resp.Items {
		if it.Kind == "issue" && it.SentinelAlert {
			t.Fatalf("issue #%d must never carry sentinel_alert", it.Number)
		}
		if it.Kind == "pr" && it.Number != 109 && it.Number != 110 && it.SentinelAlert {
			t.Fatalf("PR #%d flagged without label or evidence", it.Number)
		}
	}
	// The wire shape: sentinel_alert only when set, the count and reason
	// beside it, and nothing on a clean row.
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"sentinel_alert":true,"sentinel_findings":2,"sentinel_reason":"touches OWNERS (+1 more)"`) {
		t.Fatalf("payload lacks the evidence-backed sentinel fields: %s", raw)
	}
	if strings.Count(string(raw), `"sentinel_alert":true`) != 2 {
		t.Fatalf("exactly two rows carry sentinel_alert: %s", raw)
	}

	// A nested PR mirrors its row's alert onto the issue's linked_prs entry.
	s.statusMu.Lock()
	s.status.Repos[0].OpenPrs = append(s.status.Repos[0].OpenPrs,
		FrontendPR{PullRequest: github.PullRequest{Number: 112, Title: "Covers 13", Author: "mallory", HeadSHA: headClean, Labels: []string{"stage/085-needs-decision", config.DefaultSentinelLabel},
			LinkedIssues: []github.PRLinkedIssue{{Number: 13}}}},
	)
	s.statusMu.Unlock()
	resp = s.buildStageTracker(s.status, store, now)
	issue := trackerItem(t, resp, "issue", 13)
	var nested *StageTrackerLinkedPR
	for i := range issue.LinkedPRs {
		if issue.LinkedPRs[i].Number == 112 {
			nested = &issue.LinkedPRs[i]
		}
	}
	if nested == nil || !nested.SentinelAlert || nested.Head != headClean {
		t.Fatalf("issue 13 linked_prs must mirror PR 112's alert: %+v", issue.LinkedPRs)
	}
	if nested.SentinelNotice {
		t.Fatal("the nested live label must retain its blocking meaning")
	}

	// Webhook: the label comes off → flag drops; goes on → flag returns.
	// The head the re-read reports is kept so evidence follows the revision.
	s.applyWebhookItemSnapshots([]github.WebhookItemSnapshot{
		{Repo: "acme/console", Number: 109, IsPR: true, State: "open", Title: "Widen perms", Labels: []string{"stage/085-needs-decision"}, HeadSHA: headClean, UpdatedAt: now},
		{Repo: "acme/console", Number: 111, IsPR: true, State: "open", Title: "Re-pushed", Labels: []string{"stage/050-review-pending", config.DefaultSentinelLabel}, HeadSHA: headClean, UpdatedAt: now},
		{Repo: "acme/console", Number: 110, IsPR: true, State: "open", Title: "Owners tweak", Labels: []string{"stage/050-review-pending"}, HeadSHA: headClean, UpdatedAt: now},
	})
	s.statusMu.RLock()
	cur := s.status
	s.statusMu.RUnlock()
	after := s.buildStageTracker(cur, store, now)
	if got := trackerItem(t, after, "pr", 109); got.SentinelAlert {
		t.Fatalf("label removed by webhook must clear sentinel_alert: %+v", got)
	}
	if got := trackerItem(t, after, "pr", 111); !got.SentinelAlert {
		t.Fatalf("label added by webhook must set sentinel_alert: %+v", got)
	}
	if got := trackerItem(t, after, "pr", 110); got.SentinelAlert || got.Head != headClean {
		t.Fatalf("a new head without findings (and no label) clears the evidence-backed alert: alert %v head %q", got.SentinelAlert, got.Head)
	}
}

// TestStageTrackerSentinelLabelClearsBlockingBundle pins the fix for the
// stale "Sentinel alert · needs human" pill: a blocking finding (the
// sweep applied the label) whose label a maintainer has since removed is
// cleared — alert follows the live label, the bundle only fills the count
// and reason — while a notice-only finding (trusted author, no label ever)
// keeps flagging on the bundle alone, and a notice-only finding beside a
// blocking one still flags.
func TestStageTrackerSentinelLabelClearsBlockingBundle(t *testing.T) {
	prev := github.ReviewEvidenceRoot
	root := filepath.Join(t.TempDir(), "evidence")
	github.ReviewEvidenceRoot = root
	t.Cleanup(func() { github.ReviewEvidenceRoot = prev })
	s := newTestServer()
	verifier := &github.ReviewEvidenceVerifier{}
	const head = "d7fde650a3992abad2a2a2c55076ac18afeb5540"
	blocking := []evidence.SentinelFinding{
		{Rule: "sensitive_path", Summary: "changes 1 sensitive path(s)", Paths: []string{".github/workflows/mutation.yml"}},
		{Rule: "workflow_permissions", Summary: "widens workflow permissions"},
	}
	notice := []evidence.SentinelFinding{{Rule: "sensitive_path", Summary: "touches OWNERS", Notice: true}}
	mixed := []evidence.SentinelFinding{blocking[0], notice[0]}

	ack := evidence.Action{Actor: "clubanderson", Kind: evidence.ActionSentinelAcknowledged, Detail: "approved from the Hive dashboard", At: time.Date(2026, 10, 28, 12, 50, 0, 0, time.UTC)}
	other := evidence.Action{Actor: "clubanderson", Kind: "label_removed", At: ack.At}

	tests := []struct {
		name         string
		number       int
		findings     []evidence.SentinelFinding
		actions      []evidence.Action
		labels       []string
		wantAlert    bool
		wantFindings int
		wantReason   string
	}{
		// The owner's Approve acknowledged the findings on this head
		// (hivecommons/crux#30 had no label, so nothing else could clear it).
		{name: "notice-only bundle acknowledged by owner approval", number: 406, findings: notice, actions: []evidence.Action{other, ack}, labels: []string{"stage/085-needs-decision"}, wantAlert: false, wantFindings: 1, wantReason: "touches OWNERS — acknowledged by @clubanderson"},
		{name: "blocking bundle acknowledged, label still on", number: 407, findings: blocking, actions: []evidence.Action{ack}, labels: []string{config.DefaultSentinelLabel}, wantAlert: true, wantFindings: 2, wantReason: "changes 1 sensitive path(s) (+1 more) — acknowledged by @clubanderson"},
		{name: "unrelated action does not acknowledge", number: 408, findings: notice, actions: []evidence.Action{other}, labels: nil, wantAlert: true, wantFindings: 1, wantReason: "touches OWNERS"},
		{name: "blocking bundle, label still on", number: 401, findings: blocking, labels: []string{"lgtm", config.DefaultSentinelLabel}, wantAlert: true, wantFindings: 2, wantReason: "changes 1 sensitive path(s) (+1 more)"},
		{name: "blocking bundle, label removed by maintainer", number: 402, findings: blocking, labels: []string{"lgtm", "stage/085-needs-decision"}, wantAlert: false, wantFindings: 2, wantReason: "changes 1 sensitive path(s) (+1 more)"},
		{name: "notice-only bundle, never labelled", number: 403, findings: notice, labels: []string{"stage/050-review-pending"}, wantAlert: true, wantFindings: 1, wantReason: "touches OWNERS"},
		{name: "notice beside blocking, label removed", number: 404, findings: mixed, labels: nil, wantAlert: true, wantFindings: 2, wantReason: "changes 1 sensitive path(s) (+1 more)"},
		{name: "no bundle, no label", number: 405, labels: []string{"lgtm"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.findings != nil {
				writeSentinelBundle(t, root, "acme/console", tt.number, head, tt.findings, tt.actions...)
			}
			alert, findings, reason, _ := s.stageTrackerSentinel(verifier, "acme/console", tt.number, head, tt.labels)
			if alert != tt.wantAlert || findings != tt.wantFindings || reason != tt.wantReason {
				t.Fatalf("stageTrackerSentinel = alert %v findings %d reason %q, want %v %d %q", alert, findings, reason, tt.wantAlert, tt.wantFindings, tt.wantReason)
			}
		})
	}
}

// TestStageTrackerSentinelConfiguredLabel: the flag follows sentinel.label,
// not the default name.
func TestStageTrackerSentinelConfiguredLabel(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: &config.Config{Sentinel: config.SentinelConfig{Label: "security-hold"}}}
	if alert, _, _, _ := s.stageTrackerSentinel(nil, "acme/console", 1, "", []string{"Security-Hold"}); !alert {
		t.Fatal("configured label (case-insensitive) must flag")
	}
	if alert, _, _, _ := s.stageTrackerSentinel(nil, "acme/console", 1, "", []string{config.DefaultSentinelLabel}); alert {
		t.Fatal("the default label is not the configured one")
	}
	if alert, n, reason, _ := s.stageTrackerSentinel(nil, "acme/console", 1, "", nil); alert || n != 0 || reason != "" {
		t.Fatal("no label, no head → clean")
	}
}

// TestStageTrackerSentinelLaneWiring pins the markup and CSS surface: the
// constants, the chip class, the Decide… preface, that the chevron no
// longer wears a sentinel / held word (hivecommons/hive#17470 — the gate
// is the one human-gate pill) and that the CSS names tokens only (ADR-0018).
func TestStageTrackerSentinelLaneWiring(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		`const STAGE_TRACKER_SENTINEL_CHIP = 'sentinel';`,
		`const STAGE_TRACKER_SENTINEL_TIP = 'Sentinel flagged security-relevant changes';`,
		`function stageTrackerSentinelTip(item)`,
		`const STAGE_TRACKER_SENTINEL_PILL = 'Sentinel';`,
		`function stageTrackerSentinelPillHtml(item)`,
		`function stageTrackerSentinelPreface(items)`,
		`.ham-badge-sentinel { color: var(--status-error);`,
		`const sentinel = id.indexOf('decide:') === 0 ? stageTrackerSentinelPreface(items) : '';`,
		`message: preface + 'Post "/lgtm" and "/approve" on '`,
		`confirmLabel: 'Post /lgtm + /approve', danger: !!sentinel`,
		`label: preface + 'What should the hive change on '`,
		`if (item.sentinel_alert && deferred.indexOf(STAGE_TRACKER_SENTINEL_CHIP) < 0) lines.push(stageTrackerSentinelTip(item));`,
		`sentinel_alert: !!lp.sentinel_alert, sentinel_reason: lp.sentinel_reason || '', sentinel_details: lp.sentinel_details || [], sentinel_notice: !!lp.sentinel_notice, head: lp.head || ''`,
		`function stageTrackerSentinelPathLines(item)`,
		`function stageTrackerSentinelTipWithPaths(item)`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing sentinel lane wiring %q", want)
		}
	}
	for _, gone := range []string{
		`STAGE_TRACKER_SENTINEL_WORD`,
		`STAGE_TRACKER_SENTINEL_ALERT_CHIP`,
		`function stageTrackerSentinelChipHtml(item)`,
		`ham-plan-chip`,
		`function stageTrackerSentinelInLane(`,
		`function stageTrackerSentinelAsSuffix(`,
		`function stageTrackerHeldWord(`,
		`STAGE_TRACKER_HELD_SENTINEL_WORD`,
		`.ham-seg.active.ham-held`,
		`.ham-seg.active.ham-sentinel`,
	} {
		if strings.Contains(html, gone) {
			t.Errorf("index.html still carries the chevron-word sentinel gate %q", gone)
		}
	}
	start := strings.Index(html, ".ham-badge-sentinel {")
	end := strings.Index(html, ".ham-strip { list-style: none;")
	if start < 0 || end < start {
		t.Fatal("sentinel CSS block not found")
	}
	// Tokens only: no literal colour (CSS comments are stripped by the generator).
	if css := html[start:end]; strings.Contains(css, "#") || strings.Contains(css, "rgb(") || strings.Contains(css, "rgba(") {
		t.Errorf("sentinel CSS must use tokens only, found a literal colour:\n%s", css)
	}
}

// TestStageTrackerSentinelLaneText runs the row builders under node: a PR
// parked at 085 with sentinel_alert keeps its column word on the lit
// chevron (amber ham-human-gated) and carries the alert as a reason of
// the one human-gate pill (hivecommons/hive#17470) with the reason at the
// head's short sha as its hover, no chip beside it; on a lane with no
// gate a `sentinel` chip sits in the chip area beside the modifier pill
// with the same tooltip; the generic tooltip stands in without a reason;
// an issue riding one covering PR carries the gate, a nested sub-row
// carries its own; a clean row has none of it; the Decide… preface names
// each flagged PR; and the keyed reconcile swaps the row in place (same
// key, no enter animation) when the flag flips.
func TestStageTrackerSentinelLaneText(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — sentinel lane text was NOT executed by this run")
	}
	html := indexHTML(t)
	script := stageTrackerRepoGroupingHarness(t, html) + strings.Join([]string{
		jsFunc(t, html, "stageTrackerSentinelPathLines"),
		jsFunc(t, html, "stageTrackerSentinelTipWithPaths"),
		jsFunc(t, html, "stageTrackerSentinelPreface"),
		jsConstLine(t, html, "STAGE_TRACKER_MOTION_MAX_ROWS"),
		jsConstLine(t, html, "STAGE_TRACKER_EXIT_MS"),
		jsConstLine(t, html, "STAGE_TRACKER_ENTER_MS"),
		jsConstLine(t, html, "STAGE_TRACKER_HEADER_KEY"),
		"var _stageTrackerRowSrc = new WeakMap();",
		jsFunc(t, html, "stageTrackerAfter"),
		jsFunc(t, html, "stageTrackerRowSrcKey"),
		jsFunc(t, html, "stageTrackerRowHasMove"),
		jsFunc(t, html, "stageTrackerRowAnimating"),
		jsFunc(t, html, "stageTrackerRowNode"),
		jsFunc(t, html, "stageTrackerRowSrcOf"),
		jsFunc(t, html, "stageTrackerRowMotionOn"),
		jsFunc(t, html, "stageTrackerRowExit"),
		jsFunc(t, html, "stageTrackerRowEnter"),
		jsConstLine(t, html, "STAGE_TRACKER_ROW_FLASH_MS"),
		jsConstLine(t, html, "STAGE_TRACKER_ROW_HOLD_MS"),
		jsConstLine(t, html, "STAGE_TRACKER_ROW_SAY_NEW"),
		jsConstLine(t, html, "STAGE_TRACKER_ROW_SAY_GONE"),
		jsFunc(t, html, "stageTrackerRowSetDiff"),
		jsFunc(t, html, "stageTrackerRowReduced"),
		jsFunc(t, html, "stageTrackerRowSay"),
		jsFunc(t, html, "stageTrackerRowSayRemove"),
		jsFunc(t, html, "stageTrackerRowFlashOff"),
		jsFunc(t, html, "stageTrackerRowFlashNew"),
		jsFunc(t, html, "stageTrackerReconcile"),
	}, "\n") + `
const ctx = { nowMs: now };
const HEAD = 'feedface0123456789abcdef0123456789abcdef';
const flagged = { sentinel_alert: true, sentinel_reason: 'touches OWNERS (+1 more)', head: HEAD };
const TIP = 'Sentinel flagged security-relevant changes at feedfac: touches OWNERS (+1 more)';

// Pure helpers.
assert.strictEqual(stageTrackerSentinelTip(P('o/r', 1, 85, flagged)), TIP);
assert.strictEqual(stageTrackerSentinelTip(P('o/r', 1, 85, { sentinel_alert: true, head: HEAD })), 'Sentinel flagged security-relevant changes at feedfac: ' + STAGE_TRACKER_SENTINEL_TIP_FALLBACK, 'no reason → generic');
assert.strictEqual(stageTrackerSentinelTip(P('o/r', 1, 85, { sentinel_alert: true })), 'Sentinel flagged security-relevant changes: ' + STAGE_TRACKER_SENTINEL_TIP_FALLBACK, 'no head → no sha');
assert.strictEqual(stageTrackerSentinelTip(P('o/r', 1, 85)), '', 'clean → nothing');
const keys = item => stageTrackerHumanGateReasons(item).map(r => r.key).join(' ');
assert.strictEqual(keys(P('o/r', 1, 85, flagged)), 'decision sentinel');
assert.strictEqual(keys(P('o/r', 1, 50, flagged)), 'sentinel', 'CI / Review is not the human-decision lane; the alert alone gates');
assert.strictEqual(keys(I('o/r', 1, 85, flagged)), 'decision sentinel', 'an issue parked at 085 is parked on a person too');
assert.strictEqual(keys(P('o/r', 1, 85, { sentinel_alert: true, sentinel_notice: true })), 'decision', 'the trusted-author notice is not a gate');

// 085 + sentinel: the chevron keeps its column word; the gate pill
// names the alert and carries the reason as its hover.
const parked = stageTrackerRowHtml(P('o/r', 109, 85, flagged), stages, ctx);
const lit = /<li class="ham-seg active detoured ham-human-gated"([^>]*)>([\s\S]*?)<\/li>/.exec(parked);
assert.ok(lit, 'the lit merge-gate chevron wears the amber outline: ' + parked);
const visibleChevron = lit[2].replace(/<span[^>]*class="config-tooltip ham-chevron-tip"[^>]*>[^<]*<\/span>/g, '').replace(/<[^>]+>/g, '');
assert.ok(!/entinel|Needs human/.test(visibleChevron), 'the chevron never names the gate: ' + visibleChevron);
assert.ok(!parked.includes('ham-sentinel"') && !parked.includes('ham-held'), 'no sentinel / held chevron class: ' + parked);
assert.ok(lit[1].includes('aria-current="step"'));
assert.ok(lit[2].includes('aria-label="Next move: human"'), 'the 👤 actor icon stays');
const gate = /<span class="ham-human-gate" data-ham-gate="o\/r\/pr#109" data-ham-gate-reasons="decision sentinel"[^>]*>([\s\S]*?)<\/span><\/li>/.exec(parked);
assert.ok(gate, 'one human-gate pill with both reasons: ' + parked);
assert.ok(gate[1].includes('>Needs human</span>') && /aria-label="Needs human"/.test(gate[1]), gate[1]);
assert.ok(gate[1].includes(esc(TIP)), 'the status hover carries the sentinel reason: ' + gate[1]);
assert.ok(gate[1].includes('>Confirm safe</button>'), 'the alert has its verb: ' + gate[1]);
const PILL = stageTrackerSentinelPillHtml(P('o/r', 109, 85, flagged));
assert.ok(PILL.startsWith('<span class="ham-badge ham-badge-sentinel"') && PILL.includes('aria-label="Sentinel">Sentinel</span>'), PILL);
assert.strictEqual((parked.match(/class="ham-badge ham-badge-sentinel/g) || []).length, 1, 'exactly one Sentinel pill in the badge position: ' + parked);
assert.ok(parked.includes(PILL), 'the one Sentinel pill sits beside the gate: ' + parked);
assert.ok(!parked.includes('ham-plan-chip') && !parked.includes('⚠ Sentinel'), 'no second sentinel chip: ' + parked);
assert.ok(parked.includes(esc(TIP)), 'the PR link tooltip carries the sentinel line');

// Other lanes: the alert alone is a gate — the pill carries it beside the
// modifier chip, same tooltip; the sentinel chip stands in only where
// the gate does not render (a draft).
const review = stageTrackerRowHtml(P('o/r', 110, 50, Object.assign({ modifiers: ['needs-rebase'] }, flagged)), stages, ctx);
assert.ok(!review.includes('<span class="ham-detour">') && review.includes('data-track="ci"') && review.includes('data-track="review"'), 'the informational notice preserves both independent tracks off the merge gate');
const chips = /<span class="ham-badges">([\s\S]*?)<\/span><\/li>/.exec(review);
assert.ok(chips, review);
assert.ok(chips[1].startsWith(stageTrackerSentinelPillHtml(P('o/r', 110, 50, Object.assign({ modifiers: ['needs-rebase'] }, flagged))) + '<span class="ham-badge ham-badge-mod ham-mod-needs-rebase">needs rebase</span><span class="ham-human-gate" data-ham-gate="o/r/pr#110" data-ham-gate-reasons="sentinel"'), 'the Sentinel pill, then the modifier chip, then the gate pill: ' + chips[1]);
assert.ok(chips[1].includes('title="sentinel: ' + TIP + '"'), chips[1]);
assert.ok(review.includes(stageTrackerSentinelPillHtml(P('o/r', 110, 50, Object.assign({ modifiers: ['needs-rebase'] }, flagged)))), 'the Sentinel pill sits beside the gate: ' + review);
assert.strictEqual((review.match(/class="ham-badge ham-badge-sentinel/g) || []).length, 1, 'exactly one Sentinel pill: ' + review);
assert.ok(!review.includes('ham-sentinel"'), 'the chevron is not tinted off the merge gate');
const draft = stageTrackerRowHtml(P('o/r', 110, 50, Object.assign({ modifiers: ['draft'] }, flagged)), stages, ctx);
assert.ok(draft.includes(stageTrackerSentinelPillHtml(P('o/r', 110, 50, Object.assign({ modifiers: ['draft'] }, flagged)))) && !draft.includes('ham-human-gate'), 'a draft is no gate: the pill says it: ' + draft);
assert.ok(draft.includes('title="' + TIP + '"'), draft);
const generic = stageTrackerRowHtml(P('o/r', 110, 71, { sentinel_alert: true }), stages, ctx);
assert.ok(generic.includes('Sentinel flagged security-relevant changes: ' + esc(STAGE_TRACKER_SENTINEL_TIP_FALLBACK)), 'generic tooltip without a reason: ' + generic);

// 071/072 + sentinel (hivecommons/hive#15159): the chevron keeps the
// routing word — the human already acted — never "needs human"; the
// alert is the gate pill's reason, not a chevron suffix.
assert.strictEqual(stageTrackerReturnedWord({ stage: 72, kind: 'pr', author: 'thatguywob', author_kind: 'clanker' }, 'Returned to contributor'), "Returned to @thatguywob's clanker");
assert.strictEqual(stageTrackerReturnedWord({ stage: 72, kind: 'pr', author: 'bee', author_kind: 'hive' }, 'Returned to contributor'), "Returned to @bee's hive");
// An issue row drawn through its one covering PR names the PR's author,
// not the issue's (hive's hive: #15133 was filed by hivecommons-hive[bot];
// its PR #15307 is @thatguywob's clanker's).
const viaPR = { stage: 72, kind: 'issue', via_pr: true, number: 15133, author: 'hivecommons-hive[bot]', author_kind: 'hive', linked_prs: [{ number: 15307, author: 'thatguywob', author_kind: 'clanker', stage: 72 }] };
assert.strictEqual(stageTrackerReturnedWord(viaPR, 'Returned to contributor'), "Returned to @thatguywob's clanker");
assert.strictEqual(stageTrackerReturnedWord(Object.assign({}, viaPR, { stage: 71 }), 'Needs author'), 'Needs @thatguywob');
// A PR drawn under another issue is not this row's; only the issue's own
// author is left to name.
assert.strictEqual(stageTrackerReturnedWord(Object.assign({}, viaPR, { linked_prs: [Object.assign({}, viaPR.linked_prs[0], { drawn_under: 15100 })] }), 'Returned to contributor'), "Returned to @hivecommons-hive[bot]'s hive");
// A row the sweep marked superseded says so instead of "Returned to":
// nothing is owed by the author; a maintainer closes it (#15303 / #15304).
assert.strictEqual(stageTrackerReturnedWord({ stage: 72, kind: 'pr', author: 'thatguywob', author_kind: 'clanker', superseded: { reason: 'superseded', closer_pr: 15304, closer_repo: 'hive' } }, 'Returned to contributor'), 'Superseded by #15304 · decide');
assert.strictEqual(stageTrackerReturnedWord(Object.assign({ stage: 72, kind: 'pr', author: 'thatguywob', author_kind: 'clanker', superseded: { closer_pr: 15304 } }, flagged), 'x'), 'Superseded by #15304 · decide', 'no sentinel suffix on the word');
assert.strictEqual(stageTrackerReturnedWord({ stage: 72, kind: 'pr', author: 'thatguywob', author_kind: 'clanker', superseded: true }, 'Returned to contributor'), "Returned to @thatguywob's clanker", 'a bare nested flag names no closer');
assert.strictEqual(stageTrackerReturnedWord({ stage: 72, kind: 'pr', author: 'sam', author_kind: 'human' }, 'Returned to contributor'), 'Returned to @sam');
assert.strictEqual(stageTrackerReturnedWord({ stage: 71, kind: 'pr', author: 'sam' }, 'Needs author'), 'Needs @sam');
assert.strictEqual(stageTrackerReturnedWord({ stage: 72, kind: 'pr' }, 'Returned to contributor'), 'Returned to contributor', 'no author → stage word');
assert.strictEqual(stageTrackerReturnedWord(Object.assign({ stage: 72, kind: 'pr', author: 'thatguywob', author_kind: 'clanker' }, flagged), 'x'), "Returned to @thatguywob's clanker");
const returned = stageTrackerRowHtml(P('o/r', 15159, 72, Object.assign({ author: 'thatguywob', author_kind: 'clanker' }, flagged)), stages, ctx);
const retLit = /<li class="ham-seg active detoured ham-human-gated"([^>]*)>([\s\S]*?)<\/li>/.exec(returned);
assert.ok(retLit, 'the lit 072 chevron wears the amber outline: ' + returned);
assert.ok(retLit[2].includes("<span class=\"ham-detour\">Returned to @thatguywob&#39;s clanker</span>"), 'routing word, no sentinel suffix: ' + retLit[2]);
assert.ok(!/entinel/.test(retLit[2].replace(/<span[^>]*class="config-tooltip ham-chevron-tip"[^>]*>[^<]*<\/span>/g, '')), 'no sentinel word on the chevron: ' + retLit[2]);
assert.ok(returned.includes('data-ham-gate-reasons="sentinel"') && returned.includes('>Confirm safe</button>'), 'the alert is the gate pill\'s reason: ' + returned);
assert.ok(returned.includes(stageTrackerSentinelPillHtml(P('o/r', 15159, 72, Object.assign({ author: 'thatguywob', author_kind: 'clanker' }, flagged)))), 'the Sentinel pill sits beside the gate: ' + returned);
const needsAuthor = stageTrackerRowHtml(P('o/r', 15160, 71, Object.assign({ author: 'sam', author_kind: 'human' }, flagged)), stages, ctx);
assert.ok(needsAuthor.includes('<span class="ham-detour">Needs @sam</span>') && needsAuthor.includes('data-ham-gate-reasons="sentinel"'), needsAuthor);
const returnedClean = stageTrackerRowHtml(P('o/r', 15161, 72, { author: 'thatguywob', author_kind: 'clanker' }), stages, ctx);
assert.ok(returnedClean.includes("<span class=\"ham-detour\">Returned to @thatguywob&#39;s clanker</span>") && !returnedClean.includes('ham-human-gate') && !returnedClean.includes('entinel'), returnedClean);
// Give direction on a clanker PR is carried to the contributor's clanker,
// not to the hive's own fixer.
assert.strictEqual(stageTrackerDirectionCarrier([{ kind: 'pr', author: 'thatguywob', author_kind: 'clanker' }]), "@thatguywob's clanker");
assert.strictEqual(stageTrackerDirectionCarrier([{ kind: 'pr', author: '@a', author_kind: 'clanker' }, { kind: 'pr', author: 'b', author_kind: 'clanker' }]), "the contributor's clanker");
assert.strictEqual(stageTrackerDirectionCarrier([{ kind: 'pr', author: 'x', author_kind: 'clanker' }, { kind: 'pr', author: 'hive[bot]', author_kind: 'hive' }]), 'the author agent');
assert.strictEqual(stageTrackerDirectionCarrier([]), 'the author agent');

// Clean rows carry none of it.
const clean = stageTrackerRowHtml(P('o/r', 104, 85), stages, ctx);
assert.ok(clean.includes('data-ham-gate-reasons="decision"') && !clean.includes('entinel'), clean);
assert.ok(!stageTrackerRowHtml(P('o/r', 1, 50, { modifiers: ['needs-rebase'] }), stages, ctx).includes('entinel'));

// An issue with one covering PR carries that PR's gate; several covering
// PRs put the alert on the flagged sub-row only.
const single = stageTrackerRowHtml(I('o/r', 13, 85, { linked_prs: [Object.assign({ number: 112, stage: 85, title: 'Covers 13' }, flagged)] }), stages, ctx);
assert.ok(single.includes('data-ham-gate-reasons="decision sentinel"') && single.includes('aria-label="Sentinel">Sentinel</span>') && !single.includes('Sentinel alert · needs human'), single);
assert.strictEqual((single.match(/class="ham-badge ham-badge-sentinel/g) || []).length, 1, 'the issue row drawing its PR draws one Sentinel pill: ' + single);
const multi = stageTrackerRowHtml(I('o/r', 14, 20, { linked_prs: [Object.assign({ number: 115, stage: 85, title: 'A' }, flagged), { number: 116, stage: 50, title: 'B' }] }), stages, ctx);
const subs = multi.split('<div class="ham-sub"').slice(1);
assert.strictEqual(subs.length, 2);
assert.ok(subs[0].includes('data-ham-gate-reasons="decision sentinel"') && subs[0].includes('data-ham-sub-key="o/r/pr#115"'), subs[0]);
assert.ok(!subs[1].includes('entinel'), subs[1]);
assert.ok(!multi.slice(0, multi.indexOf('<div class="ham-sub"')).includes('entinel'), 'the issue line itself is clean');

// 090 under a manual-merge rule a trusted merger approved: the merge-gate
// chevron says what is owed and who approved, with no sentinel word left.
assert.strictEqual(stageTrackerManualMergeWord({ human_approver: 'clubanderson' }), 'Awaiting human merge · approved by @clubanderson');
assert.strictEqual(stageTrackerManualMergeWord({}), 'Awaiting human merge');
const manual = stageTrackerRowHtml(P('o/r', 401, 90, { manual_merge: true, human_approver: 'clubanderson', reason: 'contributor-lane:workflow-path:human-approved@clubanderson' }), stages, ctx);
assert.ok(manual.includes('<span class="ham-detour">Awaiting human merge · approved by @clubanderson</span>'), 'manual-merge 090 lane word: ' + manual);
assert.ok(!manual.includes('entinel') && !manual.includes('Needs human decision'), manual);
const plain090 = stageTrackerRowHtml(P('o/r', 402, 90, { reason: 'untrusted-author-role' }), stages, ctx);
assert.ok(!plain090.includes('Awaiting human merge') && plain090.includes('<span class="ham-detour">Ready for human merge</span>'), 'a trust-blocked 090 keeps the stage word: ' + plain090);

// Every 090 word says WHY a person merges (hivecommons/hive#14658): the
// payload's human_merge_reason code becomes the word's tail, its
// human_merge_reason_text leads the lit chevron's tooltip, and a nested
// linked PR carries the same.
assert.strictEqual(stageTrackerHumanMergeReasonWord({ human_merge_reason: 'workflow-files' }), 'fenced files');
assert.strictEqual(stageTrackerHumanMergeReasonWord({ human_merge_reason: 'some-new-code' }), 'some new code');
assert.strictEqual(stageTrackerHumanMergeReasonWord({}), '');
assert.strictEqual(stageTrackerManualMergeWord({ human_approver: 'clubanderson', human_merge_reason: 'workflow-files' }), 'Awaiting human merge · fenced files · approved by @clubanderson');
const whyTip = 'It changes CI workflow / action files, the workflow boundary guard\'s rule files, or pinned workflow golden files, which hive never merges on its own; click Merge on GitHub';
const why = stageTrackerRowHtml(P('o/r', 401, 90, { manual_merge: true, human_approver: 'clubanderson', human_merge_reason: 'workflow-files', human_merge_reason_text: whyTip }), stages, ctx);
assert.ok(why.includes('<span class="ham-detour">Awaiting human merge · fenced files · approved by @clubanderson</span>'), 'manual-merge 090 word carries the reason: ' + why);
assert.ok(why.includes('title="Awaiting human merge · fenced files · approved by @clubanderson — ' + esc(whyTip)), 'the lit 090 chevron tooltip leads with the reason: ' + why);
const whyPlain = stageTrackerRowHtml(P('o/r', 402, 90, { human_merge_reason: 'untrusted-author', human_merge_reason_text: 'No lane can vouch for the author' }), stages, ctx);
assert.ok(whyPlain.includes('<span class="ham-detour">Ready for human merge · untrusted author</span>') && whyPlain.includes('title="Ready for human merge · untrusted author — No lane can vouch for the author'), 'plain 090 word carries the reason: ' + whyPlain);
const whyNested = stageTrackerRowHtml(I('o/r', 400, 90, { linked_prs: [{ number: 401, stage: 90, title: 'Shard', manual_merge: true, human_approver: 'clubanderson', human_merge_reason: 'workflow-files', human_merge_reason_text: whyTip }] }), stages, ctx);
assert.ok(whyNested.includes('Awaiting human merge · fenced files · approved by @clubanderson'), 'nested 090 PR carries the reason: ' + whyNested);
// The breaking-change rule (hivecommons/hive#15442): the stage's own word
// leads and the chip says "human merge"; an approval changes nothing.
assert.strictEqual(stageTrackerManualMergeWord({ manual_merge: true, human_merge_reason: 'breaking-change' }), 'Ready for human merge · human merge');
const breaking = stageTrackerRowHtml(P('o/r', 403, 90, { manual_merge: true, human_merge_reason: 'breaking-change', human_merge_reason_text: 'Breaking change — owner merges' }), stages, ctx);
assert.ok(breaking.includes('<span class="ham-detour">Ready for human merge · human merge</span>') && !breaking.includes('Awaiting human merge'), 'breaking-change 090 word: ' + breaking);

// hivecommons/hive#17327 → #17470: a sentinel alert or hold label is a
// gate on the PR's real stage. A green, reviewed, flagged PR stands at 090;
// the Merge queue cell keeps its own word (amber ham-human-gated, never
// "Held · sentinel", never red ham-sentinel), the gate pill names the
// reason with the sentinel rule as its hover and Confirm safe as its verb,
// and no sentinel chip repeats it.
assert.strictEqual(keys(P('o/r', 1, 90, flagged)), 'sentinel');
assert.strictEqual(keys(P('o/r', 1, 90, { modifiers: ['hold'], hold: { by: 'clubanderson', reason: 'wait for the release' } })), 'hold');
assert.strictEqual(keys(P('o/r', 1, 90, { sentinel_alert: true, sentinel_notice: true })), '', 'the trusted-author notice is not a gate');
assert.strictEqual(keys(P('o/r', 1, 90)), '');
const heldSentinel = stageTrackerRowHtml(P('o/r', 17327, 90, Object.assign({ reason: 'a sentinel alert is open on this PR' }, flagged)), stages, ctx);
assert.ok(!heldSentinel.includes('Held · ') && !heldSentinel.includes('ham-held') && !heldSentinel.includes('ham-sentinel"'), 'no held / sentinel chevron word: ' + heldSentinel);
assert.ok(/<li class="ham-seg active[^"]*ham-human-gated"/.test(heldSentinel), 'the 090 chevron wears the amber outline: ' + heldSentinel);
assert.ok(heldSentinel.includes('data-ham-gate-reasons="sentinel"') && heldSentinel.includes('>Needs human<') && heldSentinel.includes('>Confirm safe</button>'), 'the gate pill carries the alert and its verb: ' + heldSentinel);
assert.ok(heldSentinel.includes(esc(TIP)), 'the hover carries the reason: ' + heldSentinel);
assert.strictEqual((heldSentinel.match(/class="ham-badge ham-badge-sentinel/g) || []).length, 1, 'one Sentinel pill: ' + heldSentinel);
const heldHold = stageTrackerRowHtml(P('o/r', 17328, 90, { modifiers: ['hold'], hold: { by: 'clubanderson', reason: 'wait for the release', since: '2026-11-08T09:00:00Z' }, reason: 'held by label hold' }), stages, ctx);
assert.ok(!heldHold.includes('Held · hold') && !heldHold.includes('ham-held') && heldHold.includes('data-ham-gate-reasons="hold"') && heldHold.includes('>Release hold</button>'), 'held-by-label 090 gate: ' + heldHold);
assert.ok(heldHold.includes('Held by @clubanderson · wait for the release'), 'the gate hover names the holder: ' + heldHold);

// Decide… preface: one line per flagged PR, nothing for clean ones.
assert.strictEqual(stageTrackerSentinelPreface([P('o/r', 109, 85, flagged), P('o/r', 104, 85)]), '⚠ o/r#109 — ' + TIP);
assert.strictEqual(stageTrackerSentinelPreface([P('o/r', 104, 85)]), '');
assert.strictEqual(stageTrackerSentinelPreface([]), '');

// Keyed reconcile: the flag flipping swaps the row under the same key with
// no enter animation (no flash), and a clean refresh keeps the node.
let tnow = 0; const timers = [];
global.setTimeout = (fn, ms) => { timers.push({ at: tnow + (ms || 0), fn }); return timers.length; };
function classes() { const set = new Set(); return { set, contains: c => set.has(c), add(...cs) { cs.forEach(c => set.add(c)); }, remove(...cs) { cs.forEach(c => set.delete(c)); } }; }
function base() {
  return { parentNode: null, children: [], dataset: {}, classList: classes(), offsetHeight: 24,
    style: { props: {}, setProperty(k, v) { this.props[k] = v; } },
    addEventListener() {}, removeEventListener() {},
    remove() { if (this.parentNode) { const c = this.parentNode.children; c.splice(c.indexOf(this), 1); this.parentNode = null; } },
    insertBefore(n, ref) { n.remove(); const i = ref ? this.children.indexOf(ref) : this.children.length; this.children.splice(i, 0, n); n.parentNode = this; },
    replaceChild(n, old) { const i = this.children.indexOf(old); n.remove(); this.children[i] = n; n.parentNode = this; old.parentNode = null; },
    querySelector() { return null; } };
}
global.document = { hidden: false, createElement(tag) { const t = { content: {} }; Object.defineProperty(t, 'innerHTML', { set(v) { const n = base(); n.html = v; t.content.firstElementChild = n; } }); return t; } };
const el = base();
const row = it => ({ key: stageTrackerItemKey(it), html: stageTrackerRowHtml(it, stages, ctx) });
const opts = { effect: 'wash', hidden: false };
stageTrackerReconcile(el, [row(P('o/r', 109, 85))], opts);
const first = el.children[0];
assert.ok(!first.html.includes('entinel'));
let r = stageTrackerReconcile(el, [row(P('o/r', 109, 85))], opts);
assert.deepStrictEqual(r, { kept: 1, replaced: 0, entered: 0, exited: 0, deferred: 0 });
r = stageTrackerReconcile(el, [row(P('o/r', 109, 85, flagged))], opts);
assert.deepStrictEqual(r, { kept: 0, replaced: 1, entered: 0, exited: 0, deferred: 0 }, 'flag on → same key, swapped in place');
assert.strictEqual(el.children.length, 1);
assert.notStrictEqual(el.children[0], first);
assert.ok(el.children[0].html.includes('data-ham-gate-reasons="decision sentinel"'));
assert.ok(!el.children[0].classList.contains('ham-entering'), 'a replaced row does not fade in');
r = stageTrackerReconcile(el, [row(P('o/r', 109, 85))], opts);
assert.deepStrictEqual(r, { kept: 0, replaced: 1, entered: 0, exited: 0, deferred: 0 }, 'flag off → swapped back');
assert.ok(!el.children[0].html.includes('entinel'));
`
	if out, err := runNodeStdin(node, script); err != nil {
		t.Fatalf("node sentinel lane fixture failed: %v\n%s", err, out)
	}
}
