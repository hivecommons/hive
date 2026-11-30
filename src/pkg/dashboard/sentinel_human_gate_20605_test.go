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
// merge queue merge it" with "Merge now as maintainer" on offer, while the
// row showed no chip, only "sentinel" inside the amber gate pill's word.

// The row and the dialog draw one chip through one helper, decided by one
// predicate over the payload's sentinel_alert; the trusted-author notice
// draws neither.
func TestSentinelChipRowAndDialogShareOneHelper(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerRowActionsPreamble(t, html)+stageTrackerConfirmOptOutJS(t, html)+"\n"+
		jsConstLine(t, html, "STAGE_TRACKER_SENTINEL_CHIP")+"\n"+
		jsFunc(t, html, "stageTrackerDeferredMods")+"\n"+
		jsFunc(t, html, "stageTrackerSentinelChipHtml")+"\n"+`
const flagged = { repo: 'hivecommons/hive', number: 20376, kind: 'pr', stage: 85, head: '4396f46abcdef', sentinel_alert: true, sentinel_reason: 'changes 1 sensitive path(s)',
  sentinel_details: [{ rule: 'sensitive_path', paths: ['.github/workflows/release.yml'] }] };
assert.ok(stageTrackerSentinelAlertOpen(flagged));
const rowChip = stageTrackerSentinelChipHtml(flagged);
assert.strictEqual(rowChip, stageTrackerSentinelAlertChipHtml(stageTrackerSentinelTipWithPaths(flagged)), 'the row chip comes from the shared helper: ' + rowChip);
assert.ok(rowChip.startsWith('<span class="ham-plan-chip" title="') && rowChip.endsWith('>' + STAGE_TRACKER_SENTINEL_ALERT_CHIP + '</span>'), rowChip);
assert.strictEqual(STAGE_TRACKER_SENTINEL_ALERT_CHIP, '⚠ Sentinel');

// The dialog for the same row: skeleton and filled preview both carry the
// same chip, its hover the row's preface.
const preface = stageTrackerSentinelPreface([flagged]);
assert.ok(preface.includes('hivecommons/hive#20376') && preface.includes('.github/workflows/release.yml'), preface);
const dialogChip = stageTrackerSentinelAlertChipHtml(preface);
const skeleton = stageTrackerDelegatePlanSkeletonContent('hivecommons/hive#20376', preface, '');
assert.ok(skeleton.includes(dialogChip), skeleton);
const plan = { ref: 'hivecommons/hive#20376', number: 20376, type: 'pr', would: 'approve', summary: 'Confirm the sentinel finding on #20376 first (Confirm safe); hive will not approve or merge it while the alert is open.',
  why: 'Sentinel alert: changes 1 sensitive path(s).', consequences: [], mergeable_as_is: false, alternatives: [], sentinel_alert: true, sentinel_finding: 'changes 1 sensitive path(s)' };
const filled = stageTrackerDelegatePlanHtml(stageTrackerDelegatePlanView([plan], preface));
assert.ok(filled.includes(dialogChip), filled);
const strip = s => s.replace(/ title="[^"]*"/, '').replace(/ aria-label="[^"]*"/, '');
assert.ok(rowChip.includes(' aria-label="Sentinel alert — '), 'the row chip names the alert for screen readers: ' + rowChip);
assert.strictEqual(strip(rowChip), strip(dialogChip), 'row and dialog draw the same element');

// A row that predates the alert: the plan's own sentinel field still
// raises the chip and the danger primary.
const late = stageTrackerDelegatePlanView([plan], '');
assert.ok(late.finding.includes('changes 1 sensitive path(s)') && late.danger, JSON.stringify(late));
assert.ok(stageTrackerDelegatePlanHtml(late).includes('<span class="ham-plan-chip" title="'), 'the chip follows the server');
// No sentinel anywhere: no chip.
const clean = stageTrackerDelegatePlanView([Object.assign({}, plan, { sentinel_alert: false, sentinel_finding: '' })], '');
assert.ok(!clean.finding && !clean.danger && !stageTrackerDelegatePlanHtml(clean).includes('ham-plan-chip'));

// The plan's "not checked" caveat is visible, not under Details.
const caveat = 'Open maintainer comments not checked: read the conversation before approving.';
const withCaveat = stageTrackerDelegatePlanHtml(stageTrackerDelegatePlanView([Object.assign({}, plan, { unchecked: caveat })], preface));
assert.ok(stageTrackerDelegatePlanVisibleText(withCaveat).includes(caveat), withCaveat);

// The trusted-author notice is no gate: neither surface draws the red chip.
const notice = Object.assign({}, flagged, { sentinel_notice: true });
assert.ok(!stageTrackerSentinelAlertOpen(notice));
assert.strictEqual(stageTrackerSentinelPreface([notice]), '');
assert.ok(!stageTrackerSentinelChipHtml(notice).includes('ham-plan-chip') && stageTrackerSentinelChipHtml(notice).includes('ham-sentinel-notice'));
// Deferred before the gate: no chip on the row, as before.
assert.strictEqual(stageTrackerSentinelChipHtml(Object.assign({}, flagged, { deferred_modifiers: ['sentinel'] })), '');
assert.strictEqual(stageTrackerSentinelAlertChipHtml(''), '');
`)
	chips := jsFunc(t, html, "stageTrackerChipsHtml")
	if strings.Contains(chips, "gated && !item.sentinel_notice ? ''") || !strings.Contains(chips, "const sentinel = stageTrackerSentinelChipHtml(item) +") {
		t.Errorf("the gate pill must not hide the sentinel chip:\n%s", chips)
	}
	for _, name := range []string{"stageTrackerDelegatePlanHtml", "stageTrackerDelegatePlanSkeletonContent"} {
		if src := jsFunc(t, html, name); strings.Contains(src, "⚠ Sentinel</span>") || !strings.Contains(src, "stageTrackerSentinelAlertChipHtml(") {
			t.Errorf("%s must draw the chip through the shared helper:\n%s", name, src)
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

// Merge now as maintainer and Approve and let hive merge refuse a PR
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
	prevNow := rebaseMergeNow
	rebaseMergeNow = func() time.Time { return now }
	t.Cleanup(func() { rebaseMergeNow = prevNow })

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
