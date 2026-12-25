package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/rebasemerge"
)

// hivecommons/hive#20605: on #20376 the "Let hive decide" dialog showed a
// red "⚠ Sentinel" chip and proposed "Approve #20376 as it is and let the
// merge queue merge it" with "Merge PR…" on offer, while the
// row showed no chip, only "sentinel" inside the amber gate pill's word.

// One payload fact (sentinel_alert) drives one pill in one place: the row's
// badge position. A row with the sentinel label and the sentinel human-gate
// reason still draws exactly one pill; the gate names the reason for its
// verbs and hover only, the row detail says the finding in words, and the
// "Let hive decide" dialog carries the finding as text, never a second pill.
func TestSentinelPillSingleRendering(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerRowsPreludeJS(t, html)+stageTrackerRowsFixtureJS+`
const flagged = { repo: 'hivecommons/hive', number: 20376, kind: 'pr', stage: 85, head: '4396f46abcdef', sentinel_alert: true, sentinel_reason: 'changes 1 sensitive path(s)',
  sentinel_details: [{ rule: 'sensitive_path', paths: ['.github/workflows/release.yml'] }] };
const pills = row => (row.match(/class="ham-badge ham-badge-sentinel/g) || []).length;
const row = stageTrackerRowHtml(flagged, stages, ctx);
assert.strictEqual(pills(row), 1, 'a sentinel row draws exactly one Sentinel pill: ' + row);
assert.ok(row.includes('<span class="ham-badge ham-badge-sentinel" title="') && row.includes('aria-label="Sentinel">Sentinel</span>'), 'one markup shape, one word, one accessible name: ' + row);
assert.ok(!row.includes('ham-plan-chip') && !row.includes('⚠ Sentinel') && !row.includes('>sentinel<'), 'no second sentinel rendering: ' + row);
// The human-gate reason is still there for the verbs, but not as a word.
assert.ok(row.includes('data-ham-gate-reasons="decision sentinel"') && row.includes('>Confirm safe</button>'), 'the sentinel reason still offers its verb: ' + row);
assert.strictEqual(stageTrackerHumanGateStatusText(stageTrackerHumanGateReasons(flagged)), 'Needs human', 'the gate word is the one word and never repeats the pill');
// The detail text names the finding once.
const detail = stageTrackerTooltip(flagged, Date.now());
assert.strictEqual(detail.split('Sentinel flagged security-relevant changes').length - 1, 1, 'the row detail says the signal once: ' + detail);
assert.ok(detail.includes('changes 1 sensitive path(s)'), 'the detail carries the finding: ' + detail);

// A row without the signal draws none.
const cleanRow = stageTrackerRowHtml({ repo: 'hivecommons/hive', number: 8, kind: 'pr', stage: 85, head: 'deadbee' }, stages, ctx);
assert.strictEqual(pills(cleanRow), 0, 'no sentinel, no pill: ' + cleanRow);
assert.ok(!cleanRow.includes('aria-label="Sentinel"'), cleanRow);

// The trusted-author notice is the same pill with the info tint and an
// accessible name of its own: the tint is not the only difference.
const notice = Object.assign({}, flagged, { sentinel_notice: true });
const noticeRow = stageTrackerRowHtml(notice, stages, ctx);
assert.strictEqual(pills(noticeRow), 1, 'the notice draws the same one pill: ' + noticeRow);
assert.ok(noticeRow.includes('ham-badge-sentinel ham-sentinel-notice') && noticeRow.includes('aria-label="Sentinel notice">Sentinel</span>'), noticeRow);
assert.ok(!noticeRow.includes('data-ham-gate-reasons="decision sentinel"'), 'the notice is not a gate: ' + noticeRow);

// Deferred before the merge gate: no pill. A gate that still offers
// Confirm safe on such a row names the reason itself.
const deferred = Object.assign({}, flagged, { deferred_modifiers: ['sentinel'] });
const deferredRow = stageTrackerRowHtml(deferred, stages, ctx);
assert.strictEqual(pills(deferredRow), 0, 'a deferred pill waits');
assert.ok(deferredRow.includes('>Confirm safe</button>') && deferredRow.includes('data-ham-gate-reasons="decision sentinel"') && deferredRow.includes('<span class="ham-mod-word">Needs human</span>'), 'with no badge drawn the gate still carries the sentinel reason: ' + deferredRow);
assert.ok(stageTrackerTooltip(deferred, Date.now()).includes(STAGE_TRACKER_DEFERRED_NOTE + 'sentinel'), 'the detail says it waits at the gate');
`)
}

// The decision dialog is a secondary surface: it carries the finding as
// plain text under Details and draws no second Sentinel pill.
func TestSentinelDialogHasNoSecondPill(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerRowActionsPreamble(t, html)+stageTrackerConfirmOptOutJS(t, html)+`
const plan = { ref: 'hivecommons/hive#20376', number: 20376, type: 'pr', would: 'approve', summary: 'Confirm the sentinel finding on #20376 first (Confirm safe); hive will not approve or merge it while the alert is open.',
  why: 'Sentinel alert: changes 1 sensitive path(s).', consequences: [], mergeable_as_is: false, alternatives: [], sentinel_alert: true, sentinel_finding: 'changes 1 sensitive path(s)' };
const preface = stageTrackerSentinelPreface([{ repo: 'hivecommons/hive', number: 20376, kind: 'pr', head: '4396f46abcdef', sentinel_alert: true, sentinel_reason: 'changes 1 sensitive path(s)' }]);
assert.ok(preface.includes('Sentinel flagged security-relevant changes'), preface);
const filled = stageTrackerDelegatePlanHtml(stageTrackerDelegatePlanView([plan], preface));
assert.ok(!filled.includes('ham-plan-chip') && !filled.includes('⚠ Sentinel'), 'the dialog draws no second pill: ' + filled);
assert.ok(filled.includes('<p class="ham-plan-finding">' + hiveDialogEscape(preface) + '</p>'), 'the finding is plain text under Details: ' + filled);
const skeleton = stageTrackerDelegatePlanSkeletonContent('hivecommons/hive#20376', preface, '');
assert.ok(!skeleton.includes('ham-plan-chip') && !skeleton.includes('⚠ Sentinel'), 'the skeleton draws no pill either: ' + skeleton);
// The danger primary still follows the signal.
assert.ok(stageTrackerDelegatePlanView([plan], preface).danger, 'a sentinel plan keeps the danger primary');
`)
	chips := jsFunc(t, html, "stageTrackerChipsHtml")
	if !strings.Contains(chips, "stageTrackerSentinelPillHtml(item)") {
		t.Errorf("the row badge position must draw the one pill:\n%s", chips)
	}
	for _, name := range []string{"stageTrackerDelegatePlanHtml", "stageTrackerDelegatePlanSkeletonContent"} {
		if src := jsFunc(t, html, name); strings.Contains(src, "stageTrackerSentinelAlertChipHtml(") || strings.Contains(src, "ham-plan-chip") {
			t.Errorf("%s must not draw a second sentinel pill:\n%s", name, src)
		}
	}
}

// The plan on a PR wearing the sentinel label never proposes an
// unconfirmed approve or merge: the finding leads WHY, an approval reads
// as "confirm the finding first", and both merge buttons are withdrawn.
func TestDelegatedPlanGateSentinelNamesFindingAndWithdrawsMerge(t *testing.T) {
	in := delegatedecision.Input{Kind: delegatedecision.KindPR, Number: 20376, SentinelAlert: true, SentinelReason: "changes 1 sensitive path(s); sensitive_path: .github/workflows/release.yml"}
	d := delegatedecision.Decision{Verdict: delegatedecision.VerdictApprove, Rule: "sentinel-trusted",
		Actions: []delegatedecision.Action{{Kind: delegatedecision.ActionCommentDecision}, {Kind: delegatedecision.ActionApproveReview}}}
	plan := &delegatedDecisionPlan{Number: 20376, MergeableAsIs: true, Why: "Their clanker is offline."}
	plan.Summary, plan.Consequences = delegatedPlanWording(in, d)
	delegatedPlanGateSentinel(plan, in, d)
	if plan.MergeableAsIs || !plan.SentinelAlert || plan.SentinelFinding != in.SentinelReason {
		t.Fatalf("plan = %+v", plan)
	}
	if strings.Contains(plan.Summary, "as it is") || !strings.Contains(plan.Summary, "Confirm the sentinel finding on #20376 first (Confirm safe)") {
		t.Fatalf("summary %q", plan.Summary)
	}
	if plan.Why != "Sentinel alert: changes 1 sensitive path(s)." {
		t.Fatalf("why %q", plan.Why)
	}
	for _, c := range plan.Consequences {
		if strings.Contains(c, "Hive approves the current commit") || strings.Contains(c, "merges once CI is green") {
			t.Fatalf("consequences promise an approval or merge: %v", plan.Consequences)
		}
	}
	// A non-approving verdict keeps its own sentence; the finding leads WHY.
	dir := &delegatedDecisionPlan{Number: 20376, Summary: "Send #20376 back.", Why: "CI is red."}
	delegatedPlanGateSentinel(dir, in, delegatedecision.Decision{Verdict: delegatedecision.VerdictDirection})
	if dir.Summary != "Send #20376 back." || dir.Why != "Sentinel alert: changes 1 sensitive path(s). CI is red." || dir.MergeableAsIs {
		t.Fatalf("direction plan = %+v", dir)
	}
	// No label, no change.
	plain := &delegatedDecisionPlan{Number: 8, MergeableAsIs: true, Summary: "s", Why: "w"}
	delegatedPlanGateSentinel(plain, delegatedecision.Input{Kind: delegatedecision.KindPR, Number: 8}, d)
	if !plain.MergeableAsIs || plain.Summary != "s" || plain.Why != "w" || plain.SentinelAlert {
		t.Fatalf("clean plan rewritten: %+v", plain)
	}
}

// End to end through POST …/decide-delegated/plan: a merger asking about a
// PR wearing the sentinel label gets no merge alternative and no "as it
// is"; the finding is named; an approve plan says the PR conversation was
// not checked.
func TestDelegatedPlanOnSentinelPROffersNoUnconfirmedApproveOrMerge(t *testing.T) {
	mock := &repoItemDecisionMock{prLabels: []string{"stage/085-needs-decision", config.DefaultSentinelLabel}}
	srv := newDelegatedServer(t, mock)
	w := postDelegatedPlan(t, srv, 8, "writer", `{"type":"pr","sentinel_reason":"changes 1 sensitive path(s)"}`, map[string]string{"X-Hive-Role": "merger"})
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	var plan delegatedDecisionPlan
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	t.Logf("would=%s rule=%s summary=%q why=%q", plan.Would, plan.Rule, plan.Summary, plan.Why)
	if !plan.SentinelAlert || plan.MergeableAsIs || !strings.HasPrefix(plan.Why, "Sentinel alert: changes 1 sensitive path(s)") {
		t.Fatalf("plan = %+v", plan)
	}
	for _, alt := range plan.Alternatives {
		if alt.Action == decisionActionMergeNow || alt.Action == decisionActionQueueMerge {
			t.Fatalf("merge offered on a sentinel PR: %+v", plan.Alternatives)
		}
	}
	if strings.Contains(plan.Summary, "as it is") {
		t.Fatalf("summary %q", plan.Summary)
	}
	if plan.Would == string(delegatedecision.VerdictApprove) {
		if !strings.Contains(plan.Summary, "Confirm safe") || plan.Unchecked != delegatedPlanUncheckedComments {
			t.Fatalf("approve plan: summary %q unchecked %q", plan.Summary, plan.Unchecked)
		}
	}
}

// The caveat rides only an approve or merge plan on a PR.
func TestDelegatedPlanUncheckedNamesUnreadComments(t *testing.T) {
	pr := delegatedecision.Input{Kind: delegatedecision.KindPR, Number: 8}
	approve := delegatedecision.Decision{Verdict: delegatedecision.VerdictApprove}
	direction := delegatedecision.Decision{Verdict: delegatedecision.VerdictDirection}
	if got := delegatedPlanUnchecked(pr, approve, false); got != delegatedPlanUncheckedComments || !strings.HasPrefix(got, "Open maintainer comments not checked") {
		t.Fatalf("approve: %q", got)
	}
	if got := delegatedPlanUnchecked(pr, direction, true); got != delegatedPlanUncheckedComments {
		t.Fatalf("merge offered: %q", got)
	}
	if got := delegatedPlanUnchecked(pr, direction, false); got != "" {
		t.Fatalf("direction: %q", got)
	}
	if got := delegatedPlanUnchecked(delegatedecision.Input{Kind: delegatedecision.KindIssue}, approve, false); got != "" {
		t.Fatalf("issue: %q", got)
	}
}

// sentinelLabelUntouched fails the test when the mock saw the sentinel
// label removed, an approval review, a merge or the approval commands.
func sentinelLabelUntouched(t *testing.T, mock *repoItemDecisionMock) {
	t.Helper()
	if slices.Contains(mock.removed, config.DefaultSentinelLabel) {
		t.Fatalf("sentinel label removed: %v", mock.removed)
	}
	if len(mock.reviews) != 0 || len(mock.merges) != 0 {
		t.Fatalf("reviews=%v merges=%v", mock.reviews, mock.merges)
	}
	for _, c := range mock.comments {
		if strings.HasPrefix(c, "/lgtm") || strings.HasPrefix(c, "/approve") {
			t.Fatalf("approval command posted on a sentinel PR: %q", mock.comments)
		}
	}
}

// "Let hive do that" on a sentinel PR records the hive's view and nothing
// else: no approval, no merge, the label stays for a person.
func TestDelegatedDecisionOnSentinelPRLeavesTheLabel(t *testing.T) {
	mock := &repoItemDecisionMock{prLabels: []string{"stage/085-needs-decision", config.DefaultSentinelLabel}}
	srv := newDelegatedServer(t, mock)
	w := postDelegated(t, srv, 8, "writer", `{"type":"pr","sentinel_reason":"changes 1 sensitive path(s)"}`, map[string]string{"X-Hive-Role": "merger"})
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	sentinelLabelUntouched(t, mock)
	if slices.Contains(mock.added, srv.deps.GHClient.AutoMergeLabel()) {
		t.Fatalf("queued for merge: %v", mock.added)
	}
}

// Merge PR… and Approve and let hive merge refuse a PR
// wearing the sentinel label, on a clean head and on one that needs a
// rebase (whose arm used to take the label off), before anything is
// admitted, commented or merged.
func TestMergeDecisionsRefuseSentinelPR(t *testing.T) {
	for _, tc := range []struct{ name, decision, mergeState string }{
		{"merge-now clean", repoItemDecisionMergeNow, ""},
		{"merge-now needs rebase", repoItemDecisionMergeNow, "dirty"},
		{"queue-merge", repoItemDecisionQueueMerge, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useRebaseMergeStore(t)
			mock := &repoItemDecisionMock{prForeign: true, prMergeState: tc.mergeState, prLabels: []string{"stage/090-ready-for-human-merge", config.DefaultSentinelLabel}}
			srv := newRepoItemDecisionServer(t, mock)
			w := postRepoItemDecisionAs(t, srv, 8, "writer", "merger", `{"decision":"`+tc.decision+`","type":"pr"}`)
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Confirm safe") || !strings.Contains(w.Body.String(), config.DefaultSentinelLabel) {
				t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
			}
			sentinelLabelUntouched(t, mock)
			if len(mock.comments) != 0 || len(mock.added) != 0 {
				t.Fatalf("comments=%q added=%v", mock.comments, mock.added)
			}
			if _, armed := rebaseMergeStore().Get("testorg/testrepo", 8); armed {
				t.Fatal("rebase-then-merge armed on a sentinel PR")
			}
		})
	}
	// The same PR without the label merges as before.
	mock := &repoItemDecisionMock{prForeign: true, prLabels: []string{"stage/090-ready-for-human-merge"}}
	srv := newRepoItemDecisionServer(t, mock)
	if w := postRepoItemDecisionAs(t, srv, 8, "writer", "merger", `{"decision":"merge-now","type":"pr"}`); w.Code != http.StatusOK || len(mock.merges) != 1 {
		t.Fatalf("clean merge-now: code=%d merges=%v body=%s", w.Code, mock.merges, w.Body.String())
	}
}

// A rebase-then-merge armed before the sentinel flagged the rebased head
// does not merge it: the follow-through fails with the sentinel reason.
func TestDriveRebaseMergeStopsAtSentinelLabel(t *testing.T) {
	store := useRebaseMergeStore(t)
	head := "0123456789abcdef0123456789abcdef01234567"
	mock := &repoItemDecisionMock{prForeign: true, prHeadSHA: head, commitBy: map[string]string{head: "hive[bot]"}, prLabels: []string{config.DefaultSentinelLabel}}
	srv := newRepoItemDecisionServer(t, mock)
	srv.operatorActionStore = newOperatorActionStore(filepath.Join(t.TempDir(), "ops.json"))
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	prevNow := rebaseMergeNowSeam.Load()
	setRebaseMergeNow(func() time.Time { return now })
	t.Cleanup(func() { rebaseMergeNowSeam.Store(prevNow) })

	f := rebasemerge.Arm("testorg/testrepo", 8, "writer", "main", "feedfacefeedfacefeedfacefeedfacefeedface", false, now)
	f.Kicked(now, "fixer")
	if err := store.Put(f); err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Minute)
	srv.driveRebaseMerge(context.Background(), store, f, ghpkg.PRMergeState{State: "open", HeadSHA: head, BaseRef: "main", MergeableState: "blocked"})
	now = now.Add(5 * time.Minute)
	f, _ = store.Get("testorg/testrepo", 8)
	srv.driveRebaseMerge(context.Background(), store, f, ghpkg.PRMergeState{State: "open", HeadSHA: head, BaseRef: "main", MergeableState: "clean"})
	f, _ = store.Get("testorg/testrepo", 8)
	if f.State != rebasemerge.StateFailed || !strings.Contains(f.FailReason, config.DefaultSentinelLabel) {
		t.Fatalf("follow-through = %+v", f)
	}
	if len(mock.merges) != 0 || slices.Contains(mock.removed, config.DefaultSentinelLabel) {
		t.Fatalf("merges=%v removed=%v", mock.merges, mock.removed)
	}
}

// POST …/queue-automerge submits the App's APPROVE review; on a PR wearing
// the sentinel label it is refused with nothing written, like merge-now.
func TestQueuePRAutoMergeRefusesSentinelPR(t *testing.T) {
	apiV1QueuePRLabels = []string{config.DefaultSentinelLabel}
	t.Cleanup(func() { apiV1QueuePRLabels = nil })
	s, reviewCreated, labelAdded := newAPIV1QueueServer(t, config.RoleMerger, "alice", "bob", "head7")
	w := queueAPIV1(t, s, "valid-token")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Confirm safe") {
		t.Fatalf("status = %d body=%s, want 409", w.Code, w.Body.String())
	}
	if *reviewCreated || *labelAdded {
		t.Fatalf("reviewCreated=%v labelAdded=%v: a sentinel PR must not be approved or queued", *reviewCreated, *labelAdded)
	}
}
