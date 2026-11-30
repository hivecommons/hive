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
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
)

// hivecommons/hive#7896: the Repositories card said "3 PRs" and listed no PR
// pill, because the PRs number is the repo's total open PR count while the
// pills came from the actionable set only — and a hold label (the ACMM level
// gate, a Renovate bump escalated needs-human) moves a PR out of that set.
// The held PRs were exactly the ones waiting on the operator, and the card
// was the one place they could not be seen.
//
// The fix carries held items on the snapshot beside the actionable ones
// (FrontendRepo.HeldPrs / HeldIssues) and draws them in two columns under
// the two numbers, tinted held. These tests pin the plumbing and the pill
// rules; the hold gate itself must be untouched throughout.

func heldCfg() *config.Config {
	return &config.Config{Project: config.ProjectConfig{Org: "Danathar", Repos: []string{"arch-bootc", "sensi"}}}
}

// The issue's own fixture: arch-bootc with three held PRs and three
// actionable issues, sensi with one held PR and nothing else.
func heldActionable() *github.ActionableResult {
	return &github.ActionableResult{
		Issues: github.IssueResult{Items: []github.Issue{
			{Repo: "arch-bootc", Number: 313, Title: "issue 313", URL: "https://github.com/Danathar/arch-bootc/issues/313"},
			{Repo: "arch-bootc", Number: 312, Title: "issue 312"},
			{Repo: "arch-bootc", Number: 316, Title: "issue 316"},
		}},
		PRs: github.PRResult{
			Items: nil,
			Held: []github.PullRequest{
				{Repo: "arch-bootc", Number: 315, Title: "level-gated", Author: "hive-app[bot]", Labels: []string{"hold"}, HiveAttributed: true, URL: "https://github.com/Danathar/arch-bootc/pull/315"},
				{Repo: "arch-bootc", Number: 311, Title: "level-gated too", Labels: []string{"hold"}, HiveAttributed: true},
				{Repo: "arch-bootc", Number: 143, Title: "chore(deps): bump", Author: "renovate[bot]", Labels: []string{"hold", "needs-human", "dependencies"}},
				{Repo: "sensi", Number: 9, Title: "sensi held", Labels: []string{"on-hold"}},
			},
		},
		Hold: github.HoldResult{Items: []github.HoldItem{
			{Repo: "arch-bootc", Number: 315, Title: "level-gated", Type: "pr", Labels: []string{"hold"}},
			{Repo: "arch-bootc", Number: 311, Title: "level-gated too", Type: "pr", Labels: []string{"hold"}},
			{Repo: "arch-bootc", Number: 143, Title: "chore(deps): bump", Type: "pr", Labels: []string{"hold", "needs-human", "dependencies"}},
			{Repo: "arch-bootc", Number: 300, Title: "parked issue", Type: "issue", Labels: []string{"hold/review"}, URL: "https://github.com/Danathar/arch-bootc/issues/300"},
			{Repo: "sensi", Number: 9, Title: "sensi held", Type: "pr", Labels: []string{"on-hold"}},
		}},
		TotalByRepo: map[string]github.RepoCounts{
			"arch-bootc": {Issues: 4, PRs: 3},
			"sensi":      {Issues: 0, PRs: 1},
		},
	}
}

func TestBuildRepos_HeldItemsReachTheWireBesideTheActionableOnes(t *testing.T) {
	repos := buildRepos(heldCfg(), heldActionable(), governor.State{})
	raw, err := json.Marshal(repos)
	if err != nil {
		t.Fatal(err)
	}
	var wire []struct {
		Full       string           `json:"full"`
		PRs        int              `json:"prs"`
		Issues     int              `json:"issues"`
		OpenPrs    []map[string]any `json:"openPrs"`
		HeldPrs    []map[string]any `json:"heldPrs"`
		Actionable []map[string]any `json:"actionableIssues"`
		HeldIssues []map[string]any `json:"heldIssues"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if len(wire) != 2 {
		t.Fatalf("repos = %d, want 2: %s", len(wire), raw)
	}
	arch, sensi := wire[0], wire[1]

	// The count and its column now agree: 3 PRs, 3 pills in the PR column.
	if arch.PRs != 3 || len(arch.HeldPrs) != 3 || len(arch.OpenPrs) != 0 {
		t.Errorf("arch-bootc: prs=%d openPrs=%d heldPrs=%d, want 3 / 0 / 3", arch.PRs, len(arch.OpenPrs), len(arch.HeldPrs))
	}
	if sensi.PRs != 1 || len(sensi.HeldPrs) != 1 || len(sensi.OpenPrs) != 0 {
		t.Errorf("sensi: prs=%d openPrs=%d heldPrs=%d, want 1 / 0 / 1", sensi.PRs, len(sensi.OpenPrs), len(sensi.HeldPrs))
	}
	// Held issues come from Hold.Items, issue entries only — the PR entries
	// there must not be duplicated into the issue column.
	if len(arch.HeldIssues) != 1 || arch.HeldIssues[0]["number"] != float64(300) || arch.HeldIssues[0]["url"] != "https://github.com/Danathar/arch-bootc/issues/300" {
		t.Errorf("arch-bootc heldIssues = %v, want just #300 with its URL", arch.HeldIssues)
	}
	if len(arch.Actionable) != 3 {
		t.Errorf("actionable issues = %d, want 3 (unchanged)", len(arch.Actionable))
	}
	// Each held PR keeps the fields the pill needs: number, title, labels
	// (the tooltip reasons from them), URL and the hive-attribution flag.
	byNumber := map[float64]map[string]any{}
	for _, p := range arch.HeldPrs {
		byNumber[p["number"].(float64)] = p
	}
	if byNumber[143] == nil || byNumber[315] == nil || byNumber[311] == nil {
		t.Fatalf("held PR numbers = %v", byNumber)
	}
	labels, _ := byNumber[143]["labels"].([]any)
	if len(labels) != 3 || labels[1] != "needs-human" {
		t.Errorf("held PR #143 labels = %v", byNumber[143]["labels"])
	}
	if byNumber[315]["url"] != "https://github.com/Danathar/arch-bootc/pull/315" || byNumber[315]["hive_attributed"] != true {
		t.Errorf("held PR #315 lost url / hive_attributed: %v", byNumber[315])
	}
	// Empty columns are empty arrays, never null — the frontend iterates.
	if sensi.HeldIssues == nil || sensi.Actionable == nil || sensi.OpenPrs == nil {
		t.Errorf("sensi empty lists must be [] not null: %s", raw)
	}
	if !strings.Contains(string(raw), `"heldIssues":[]`) {
		t.Errorf("empty heldIssues must serialise as []: %s", raw)
	}
}

// A nil enumeration (first tick, or the fetch failed) still yields empty
// slices, and nothing panics.
func TestBuildRepos_NilActionableHasEmptyHeldLists(t *testing.T) {
	for _, r := range buildRepos(heldCfg(), nil, governor.State{}) {
		if r.HeldPrs == nil || r.HeldIssues == nil || len(r.HeldPrs) != 0 || len(r.HeldIssues) != 0 {
			t.Errorf("%s: held lists = %v / %v, want empty non-nil", r.Name, r.HeldPrs, r.HeldIssues)
		}
	}
}

// The review-links stamp reaches held PRs too: "has the hive already looked
// at this?" is what the human a hold is waiting on wants to know.
func TestAttachReviewLinks_StampsHeldPRs(t *testing.T) {
	payload := &StatusPayload{Repos: buildRepos(heldCfg(), heldActionable(), governor.State{})}
	at := time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
	AttachReviewLinks(payload, map[string]github.ReviewLink{
		"Danathar/arch-bootc#143": {URL: "https://github.com/Danathar/arch-bootc/pull/143#pullrequestreview-1", State: "commented", Count: 2, At: at},
	})
	var got *FrontendPR
	for _, entry := range payload.Repos[0].HeldPrs {
		fp, ok := entry.(FrontendPR)
		if ok && fp.Number == 143 {
			got = &fp
		}
	}
	if got == nil || got.ReviewURL == "" || got.ReviewCount != 2 || got.ReviewedAt == nil || !got.ReviewedAt.Equal(at) {
		t.Fatalf("held PR #143 review link not stamped: %+v", got)
	}
	// The other held PRs are untouched.
	for _, entry := range payload.Repos[0].HeldPrs {
		if fp, ok := entry.(FrontendPR); ok && fp.Number != 143 && fp.ReviewURL != "" {
			t.Errorf("held PR #%d got a review link it has no ledger entry for", fp.Number)
		}
	}
}

// The card structure: two columns under the two numbers, held pills in
// their column with the held tint, and the held PR block offers no Queue
// auto-merge action.
func TestRepoCardHeldPillStructure(t *testing.T) {
	html := indexHTML(t)
	for _, snippet := range []string{
		// The stat row and the pill row share one two-column grid unless only
		// one side has pills, in which case the non-empty side gets the row.
		".repo-stats { display: grid; grid-template-columns: 1fr 1fr;",
		".repo-pills { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);",
		`<div class="repo-pills${pillColClass}"><div class="repo-pill-col repo-pill-col-issues">${issueCol}</div><div class="repo-pill-col repo-pill-col-prs">${prCol}</div></div>`,
		"const issueCol = (issuePills || nonActionableIssuePills) ? `<div class=\"repo-pill-run-title\">ISSUES</div>${issuePills}${nonActionableIssuePills}` : '';",
		"const prCol = prPills ? `<div class=\"repo-pill-run-title\">PULL REQUESTS</div>${prPills}` : '';",
		// Held tint, distinct from every merge-state and from needs-human.
		".repo-issue-pill.held, .repo-pr-pill.held { --pill-c: var(--muted); border-style: dashed; }",
		"const heldIssueKeys = new Set((r.heldIssues || []).map(i => String(i.number)));",
		"const repoIssueGroups = repoCardIssueGroups(r, overviewIssueKeys);",
		"const issuePills = collapseView.issueGroups.map(g => {",
		"const prPills = collapseView.prGroups.map(g => {",
		`<a class="repo-pr-pill repo-pill-main${heldClass}${tintClass}${staleClass}"`,
		`<a class="repo-issue-pill repo-pill-main${bandClass}${heldClass}${staleClass}"`,
		// The state chip: ⚠ for the escalation kind of hold, ⏸ otherwise.
		`<button type="button" class="repo-pr-pill needs-human pill-needs-human-badge pill-icon repo-pill-filter-toggle" title="${esc(heldTip)}"`,
		"holdToggleChip(cardRepo, p, 'pr', held, canToggleHold, heldTip)",
		"const text = held ? '▶ Release' : '⏸ Hold';",
		"Release hold — removes hold label(s)",
		"body: JSON.stringify({ held: wantHeld, type: type })",
		"data.minStatusSeq",
		// The tooltip reasons from the labels.
		"function holdLabels(labels) {",
		"function heldReason(item) {",
		// The section-header counter counts the inbox's items, held ones included.
		"const inboxItems = yourTurnInboxItems(visibleRepos, pillFilter, overviewFilter);",
	} {
		if !strings.Contains(html, snippet) {
			t.Errorf("index.html is missing %q", snippet)
		}
	}
	// The old single wrapped row is gone: pills must not fall back to it.
	if strings.Contains(html, `<div class="repo-issues">`) {
		t.Error("index.html still renders the single-row .repo-issues pill container")
	}
	// A held PR pill must never offer Queue auto-merge: a held PR is out of
	// the automated lane by definition. Pin it on the held block's own text.
	start := strings.Index(html, "const queueBtn = held")
	end := strings.Index(html, "const heldTip = held ? heldReason(p) : '';")
	if start < 0 || end < start {
		t.Fatal("cannot locate the held PR pill block")
	}
	heldBlock := html[start:end]
	if !strings.Contains(heldBlock, "const queueBtn = held\n            ? ''") {
		t.Error("held PR branch must render no queue action")
	}
	for _, forbidden := range []string{"planIssue"} {
		if strings.Contains(heldBlock, forbidden) {
			t.Errorf("held pill block offers %q — a held item is out of the automated lane", forbidden)
		}
	}
	// And the actionable PR pill still does (nothing regressed there).
	if !strings.Contains(html, `data-action="queuePRAutoMerge"`) {
		t.Error("the actionable PR pill lost its Queue auto-merge action")
	}
}

// The tooltip rule executed under node: which labels hold an item, and what
// the held note says for each kind of hold the issue names.
func TestRepoCardHeldNoteBehaviour(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — the held-note rule was NOT executed by this run; TestRepoCardHeldPillStructure still ran")
	}
	html := indexHTML(t)
	start := strings.Index(html, "const HOLD_LABEL_SPELLINGS = [")
	if start < 0 {
		t.Fatal("index.html does not define HOLD_LABEL_SPELLINGS")
	}
	spellings := html[start : start+strings.Index(html[start:], "\n")]
	script := "const window = { _lastStatus: { hiveId: 'h1' } };\n" + spellings + "\n" + jsFunc(t, html, "canonicalHiveHoldLabel") + "\n" + jsFunc(t, html, "holdLabels") + "\n" + jsFunc(t, html, "heldReason") + "\n" + heldReasonAssertions

	path := filepath.Join(t.TempDir(), "held.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path).CombinedOutput(); err != nil {
		t.Fatalf("held-note check failed:\n%s", strings.TrimSpace(string(out)))
	}
}

func TestRepoHoldToggleOptimisticRollback(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — the hold-toggle rule was NOT executed by this run")
	}
	html := indexHTML(t)
	start := strings.Index(html, "const HOLD_LABEL_SPELLINGS = [")
	if start < 0 {
		t.Fatal("index.html does not define HOLD_LABEL_SPELLINGS")
	}
	spellings := html[start : start+strings.Index(html[start:], "\n")]
	script := "const window = { _lastStatus: { hiveId: 'h1', repos: [{ full: 'o/r', workBreakdown: { issues: { actionable: 1, hold: 0 } }, actionableIssues: [{ number: 7, labels: ['bug'] }], heldIssues: [], openPrs: [], heldPrs: [] }] } };\n" +
		"let repaints = 0; function repaintReposForWidth(){ repaints++; }\n" +
		"const toasts = []; function showToast(m,k){ toasts.push(k + ':' + m); }\n" +
		"function render(){}\n" +
		"function fetch(){ return Promise.resolve({ ok: false, status: 500, json: () => Promise.resolve({ error: 'boom' }) }); }\n" +
		spellings + "\n" +
		jsFunc(t, html, "canonicalHiveHoldLabel") + "\n" +
		jsFunc(t, html, "holdLabels") + "\n" +
		jsFunc(t, html, "repoParts") + "\n" +
		jsFunc(t, html, "updateRepoBreakdownForHold") + "\n" +
		jsFunc(t, html, "moveRepoItemHold") + "\n" +
		repoHoldShiftGuardJS(t, html) + "\n" +
		jsFunc(t, html, "toggleRepoItemHold") + "\n" +
		holdToggleRollbackAssertions
	path := filepath.Join(t.TempDir(), "hold-toggle.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path).CombinedOutput(); err != nil {
		t.Fatalf("hold-toggle rollback check failed:\n%s", strings.TrimSpace(string(out)))
	}
}

func TestRepoHoldToggleSuccessRaisesStatusFloor(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — the hold-toggle success rule was NOT executed by this run")
	}
	html := indexHTML(t)
	start := strings.Index(html, "const HOLD_LABEL_SPELLINGS = [")
	if start < 0 {
		t.Fatal("index.html does not define HOLD_LABEL_SPELLINGS")
	}
	spellings := html[start : start+strings.Index(html[start:], "\n")]
	script := "const window = { _lastStatus: { hiveId: 'h1', repos: [{ full: 'o/r', workBreakdown: { issues: { actionable: 1, hold: 0 } }, actionableIssues: [{ number: 7, labels: ['bug'] }], heldIssues: [], openPrs: [], heldPrs: [] }] } };\n" +
		"let _statusSeqFloor = 0; let postedBody = null; let renders = 0;\n" +
		"function repaintReposForWidth(){}\n" +
		"function showToast(){}\n" +
		"function render(){ renders++; }\n" +
		"function fetch(url, opts){ if (opts) { postedBody = JSON.parse(opts.body); return Promise.resolve({ ok: true, json: () => Promise.resolve({ minStatusSeq: 9 }) }); } return Promise.resolve({ ok: true, json: () => Promise.resolve({ statusSeq: 8 }) }); }\n" +
		spellings + "\n" +
		jsFunc(t, html, "canonicalHiveHoldLabel") + "\n" +
		jsFunc(t, html, "holdLabels") + "\n" +
		jsFunc(t, html, "repoParts") + "\n" +
		jsFunc(t, html, "updateRepoBreakdownForHold") + "\n" +
		jsFunc(t, html, "moveRepoItemHold") + "\n" +
		repoHoldShiftGuardJS(t, html) + "\n" +
		jsFunc(t, html, "toggleRepoItemHold") + "\n" +
		holdToggleSuccessAssertions
	path := filepath.Join(t.TempDir(), "hold-toggle-success.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path).CombinedOutput(); err != nil {
		t.Fatalf("hold-toggle success check failed:\n%s", strings.TrimSpace(string(out)))
	}
}

const holdToggleRollbackAssertions = `
(async () => {
  await toggleRepoItemHold('o/r', 7, 'issue', true, { dataset: {}, textContent: '⏸' });
  const repo = window._lastStatus.repos[0];
  const ok = repo.actionableIssues.length === 1 &&
    repo.heldIssues.length === 0 &&
    repo.workBreakdown.issues.actionable === 1 &&
    repo.workBreakdown.issues.hold === 0 &&
    toasts.some(t => t.includes('Hold toggle failed'));
  if (!ok) {
    console.log(JSON.stringify({ repo, toasts, repaints }));
    process.exit(1);
  }
  console.log('ok');
})().catch(e => { console.log(e && e.stack || e); process.exit(1); });
`

const holdToggleSuccessAssertions = `
(async () => {
  await toggleRepoItemHold('o/r', 7, 'issue', true, { dataset: {}, textContent: '⏸ Hold' });
  const ok = _statusSeqFloor === 9 && postedBody && postedBody.held === true && postedBody.type === 'issue';
  if (!ok) {
    console.log(JSON.stringify({ _statusSeqFloor, postedBody, renders }));
    process.exit(1);
  }
  console.log('ok');
})().catch(e => { console.log(e && e.stack || e); process.exit(1); });
`

const heldReasonAssertions = `
let fails = 0;
function check(name, cond) {
  if (!cond) { fails++; console.log('FAIL ' + name); }
}

// Same rule as github.HasHoldLabel: substring, case-insensitive, every
// spelling the server honours.
check('hold', holdLabels(['hold']).join() === 'hold');
check('on-hold', holdLabels(['on-hold']).join() === 'on-hold');
check('hold/review', holdLabels(['hold/review']).join() === 'hold/review');
check('case-insensitive', holdLabels(['HOLD']).join() === 'HOLD');
check('substring match', holdLabels(['needs-hold-x']).join() === 'needs-hold-x');
check('non-hold labels ignored', holdLabels(['bug', 'needs-human', 'dependencies']).length === 0);
check('null labels', holdLabels(null).length === 0);

// The ACMM level gate on an agent's own PR: hold + hive-attributed.
const gated = { labels: ['hold'], hive_attributed: true, hold_sources: ['level_gate'] };
check('gated says on hold', heldReason(gated).startsWith('On hold'));
check('gated names the label', heldReason(gated).includes('label ` + "`hold`" + `'));
check('gated mentions the level gate', heldReason(gated).includes('ACMM level gate'));
check('gated says dashboard hold needs operator', heldReason(gated).includes('dashboard hive-pause hold is only removed by an operator'));
check('gated is not needs-human', !heldReason(gated).includes('needs-human'));

// The Renovate case: hold + needs-human, not an agent PR.
const renovate = { labels: ['hold', 'needs-human', 'dependencies'] };
check('renovate says on hold', heldReason(renovate).startsWith('On hold'));
check('renovate names needs-human', heldReason(renovate).includes('needs-human: automated fix attempts exhausted'));
check('renovate does not claim the level gate', !heldReason(renovate).includes('ACMM level gate'));

// projectbluefin/homebrew-tap#60: held by its sentinel alert alone. No hold
// label to remove, and no generic hold to call the ACMM gate.
const sentinelOnly = { labels: ['sentinel-alert'], hive_attributed: true };
check('sentinel-only names no hold label', !heldReason(sentinelOnly).includes('hold label'));
check('sentinel-only says what holds it', heldReason(sentinelOnly).includes('until what holds it is cleared'));
check('sentinel-only does not claim the level gate', !heldReason(sentinelOnly).includes('ACMM level gate'));
// projectbluefin/utah-packages#878: a holdguard hold is not the level gate.
const holdguard = { labels: ['hold'], hive_attributed: true, hold_sources: ['holdguard'] };
check('holdguard does not claim the level gate', !heldReason(holdguard).includes('ACMM level gate'));
check('a recorded level gate keeps the sentence', heldReason({ labels: ['hold'], hive_attributed: true, hold_sources: ['level_gate'] }).includes('ACMM level gate'));
check('lost sources do not claim the level gate', !heldReason({ labels: ['hold'], hive_attributed: true }).includes('ACMM level gate'));
check('an unknown source does not claim the level gate', !heldReason({ labels: ['hold'], hive_attributed: true, hold_sources: ['unknown'] }).includes('ACMM level gate'));

const reporterHeld = { labels: ['hold', 'needs-human'], hive_attributed: true, reporter_trust_reason: 'reporter-trust hold - issue #42 filed by @outsider' };
check('reporter hold names the request reporter', heldReason(reporterHeld).includes(reporterHeld.reporter_trust_reason));
check('reporter hold does not claim exhausted fixes', !heldReason(reporterHeld).includes('automated fix attempts exhausted'));
check('reporter hold does not claim level gate', !heldReason(reporterHeld).includes('ACMM level gate'));

// A plain manual hold on a human PR: just the label.
const manual = { labels: ['on-hold'] };
check('manual names its label', heldReason(manual).includes('label ` + "`on-hold`" + `'));
check('manual says what clears it', heldReason(manual).includes('until the hold label is removed'));
check('manual does not claim the level gate', !heldReason(manual).includes('ACMM level gate'));

// A held issue from an older snapshot: no labels at all. Still explains.
check('no labels still says on hold', heldReason({}).startsWith('On hold'));
check('null item does not throw', heldReason(null).startsWith('On hold'));
check('no parentheses of its own', !heldReason(gated).startsWith('('));

if (fails) { console.log(fails + ' failure(s)'); process.exit(1); }
console.log('ok');
`

// hivecommons/hive#14937: the 🔀 button was disabled while checks ran
// (blocked) or the PR was behind — states the merge sweep resolves itself.
// Only dirty and draft are states queueing cannot fix.
func TestQueueAutoMergeGateByMergeableState(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — the queue gate was NOT executed by this run")
	}
	html := indexHTML(t)
	script := jsFunc(t, html, "queueAutoMergeGate") + `
const assert = require('node:assert/strict');
const cases = [
  [{ mergeable: 'no', mergeable_state: 'dirty' }, true, /Not mergeable on GitHub \(dirty\)/],
  [{ mergeable: 'no', mergeable_state: 'draft' }, true, /Not mergeable on GitHub \(draft\)/],
  [{ mergeable: 'no', mergeable_state: 'blocked' }, false, /checks still running/],
  [{ mergeable: 'no', mergeable_state: 'behind' }, false, /behind/],
  [{ mergeable: 'yes', mergeable_state: 'clean' }, false, /when checks pass/],
];
for (const [pr, disabled, tip] of cases) {
  const g = queueAutoMergeGate(pr);
  assert.equal(g.disabled, disabled, pr.mergeable_state);
  assert.match(g.tip, tip, pr.mergeable_state);
}
`
	path := filepath.Join(t.TempDir(), "queuegate.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path).CombinedOutput(); err != nil {
		t.Fatalf("queue gate check failed:\n%s", strings.TrimSpace(string(out)))
	}
}
