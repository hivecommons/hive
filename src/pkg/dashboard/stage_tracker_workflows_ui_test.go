package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// TestStageTrackerWorkflowColumnsWiring pins the RFC phase-2 surface
// (hivecommons/hive#17620): the tracker reads `workflows` from the payload,
// a bound repository's group header carries the model badge and its own
// column header, and the row strip switches to the model's columns only
// when stageTrackerWorkflowOf resolves one.
func TestStageTrackerWorkflowColumnsWiring(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		`ctx.workflows = d.workflows || null;`,
		`function stageTrackerWorkflowOf(ctx, repo)`,
		`function stageTrackerWorkflowStoppedOf(ctx, repo)`,
		`function stageTrackerWorkflowStoppedHtml(w)`,
		`function stageTrackerWorkflowColumnIndex(wf, stage)`,
		// What an unobserved post-merge column's hover says while the
		// follow reads the merged pull request (#28725, #28698).
		`function stageTrackerPostMergeTip(item)`,
		`function stageTrackerWorkflowStripItems(item, wf, stages)`,
		`function stageTrackerWorkflowHeaderHtml(wf)`,
		`const rowWorkflow = typeof stageTrackerWorkflowOf === 'function' ? stageTrackerWorkflowOf(ctx, item.repo) : null;`,
		`${rowWorkflow ? stageTrackerWorkflowStripItems(shown, rowWorkflow, stages) : stageTrackerStripItems(`,
		`const groupWorkflow = typeof stageTrackerWorkflowOf === 'function' ? stageTrackerWorkflowOf(ctx, g.repo) : null;`,
		`const stoppedWorkflow = !groupWorkflow && typeof stageTrackerWorkflowStoppedOf === 'function' ? stageTrackerWorkflowStoppedOf(ctx, g.repo) : null;`,
		`stageTrackerGroupColumnsHtml(g, groupWorkflow, stages, ctx)`,
		// The sticky header and the ungrouped run headers follow the model
		// the rows wear, never hive-default's names over model chevrons.
		`const wfRuns = !simple && !grouping && ctx.workflows && typeof stageTrackerWorkflowRuns === 'function' ? stageTrackerWorkflowRuns(page.rows, ctx, pinStars && _hamStars.size ? stageTrackerStarredRows(ordered, d, f.kind, stages, _hamStars) : null) : null;`,
		`ctx.leadWorkflow = typeof stageTrackerWorkflowOf === 'function' ? stageTrackerWorkflowOf(ctx, leadRepo) : null;`,
		`stageTrackerColumnsHeaderHtml(ctx.leadWorkflow, stages)`,
		`stageTrackerWorkflowRunHeaderRows(inlineRows, wfRuns, stages)`,
		`.ham-wf-badge {`,
		`.ham-wf-badge.ham-wf-stopped {`,
		`.ham-seg.ham-wf-uncovered {`,
		// A merged item's post-merge columns draw not-observed, never done
		// (hivecommons/hive#28698).
		`.ham-seg.ham-wf-unobserved {`,
		// Settings → Repos binding select.
		`function renderRepoWorkflowRow(repo)`,
		// The option label is the key alone and the select is capped, so a
		// long model description cannot widen it past the dialog
		// (hivecommons/hive#19744); the description is on hover.
		`const label = key + (compiled ? '' : ' (draft, does not compile)');`,
		`Workflow <select class="wf-repo-select"`,
		`.wf-repo-select { min-width: 0; max-width: min(100%, 32em);`,
		`async function setRepoWorkflow(repo, value)`,
		`fetch('/api/workflows/bindings', {`,
		`+ ldSub + rcSub + renderRepoWorkflowRow(r);`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing workflow-columns wiring %q", want)
		}
	}
}

// The pure helpers under node: an unbound hive resolves no model (so the
// built-in strip is untouched), hive-default itself resolves none, a bound
// repository places rows by stage number into the model's columns, a
// terminal stage lights the terminal column, and an uncovered number is
// drawn as "Not covered" rather than dropped.
func TestStageTrackerWorkflowColumnsNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	html := indexHTML(t)
	script := `const assert = require('assert');
const STAGE_TRACKER_TERMINAL = 110;
function esc(s) { return String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/"/g, '&quot;'); }
` + jsFunc(t, html, "stageTrackerWorkflowOf") + jsFunc(t, html, "stageTrackerWorkflowStoppedOf") + jsFunc(t, html, "stageTrackerWorkflowStoppedHtml") + jsFunc(t, html, "stageTrackerWorkflowColumnIndex") +
		jsFunc(t, html, "stageTrackerWorkflowBadgeHtml") + jsFunc(t, html, "stageTrackerWorkflowHeaderHtml") +
		jsFunc(t, html, "stageTrackerWorkflowColumnIconHtml") + jsFunc(t, html, "stageTrackerPostMergeTip") + jsFunc(t, html, "stageTrackerWorkflowStripItems") + jsFunc(t, html, "stageTrackerWorkflowKey") +
		jsFunc(t, html, "stageTrackerColumnsHeaderHtml") + jsFunc(t, html, "stageTrackerWorkflowRuns") +
		jsFunc(t, html, "stageTrackerWorkflowRunHeaderRows") + jsFunc(t, html, "stageTrackerGroupColumnsHtml") + `
const STAGE_TRACKER_WORKFLOW_UNCOVERED_WORD = 'Not covered';
const def = { name: 'hive-default', version: '1', columns: [{ id: 'open', label: 'Open', states: ['open'], numbers: [] }] };
const td = { name: 'cncf-techdocs', version: '1', columns: [
  { id: 'requested', label: 'Requested', hint: 'Asked for', states: ['requested'], numbers: [10] },
  { id: 'analysis', label: 'Analysis', states: ['analysing', 'analysis-review'], numbers: [20, 45] },
  { id: 'writing', label: 'Writing', states: ['drafting'], numbers: [40, 50, 70] },
  { id: 'done', label: 'Published', terminal: true, states: ['published'], numbers: [] },
]};
const copy = { name: 'bluefin-default', version: '1', columns: def.columns };
const copyHint = { name: 'bluefin-default', version: '1', columns: def.columns.map(c => Object.assign({}, c, { hint: 'Fixture hint' })) };
const copyReply = { name: 'bluefin-default', version: '1', columns: def.columns, replies: { '45': ['approve'] } };
const ctx = { workflows: { default: def, repos: { 'cncf/techdocs': td, 'cncf/plain': def, 'cncf/copy': copy, 'cncf/copy-hint': copyHint, 'cncf/copy-reply': copyReply, 'cncf/broken': { name: 'x', version: '1', error: 'not found' } } } };
assert.strictEqual(stageTrackerWorkflowOf({}, 'cncf/techdocs'), null, 'no payload block → built-in strip');
assert.strictEqual(stageTrackerWorkflowOf({ workflows: null }, 'cncf/techdocs'), null);
assert.strictEqual(stageTrackerWorkflowOf(ctx, 'cncf/other'), null, 'unbound repo');
assert.strictEqual(stageTrackerWorkflowOf(ctx, 'cncf/plain'), null, 'bound to hive-default is the built-in strip');
assert.strictEqual(stageTrackerWorkflowOf(ctx, 'cncf/copy'), null, 'unedited copy of default uses the built-in strip');
assert.strictEqual(stageTrackerWorkflowOf(ctx, 'cncf/copy-hint'), copyHint, 'an edited column is drawn by the model renderer');
assert.strictEqual(stageTrackerWorkflowOf(ctx, 'cncf/copy-reply'), copyReply, 'copy with replies uses the model renderer');
assert.strictEqual(stageTrackerWorkflowOf(ctx, 'cncf/broken'), null, 'unusable binding falls back');
assert.strictEqual(stageTrackerWorkflowOf(ctx, 'cncf/techdocs'), td);

// A stopped workflow resolves no model but is not silent about it
// (hivecommons/hive#28667): the row group and the ungrouped run say it is
// stopped, with the server's reason on hover.
assert.strictEqual(stageTrackerWorkflowStoppedOf(ctx, 'cncf/broken'), ctx.workflows.repos['cncf/broken']);
assert.strictEqual(stageTrackerWorkflowStoppedOf(ctx, 'cncf/techdocs'), null, 'a resolving model is not stopped');
assert.strictEqual(stageTrackerWorkflowStoppedOf(ctx, 'cncf/plain'), null, 'hive-default is not stopped');
assert.strictEqual(stageTrackerWorkflowStoppedOf(ctx, 'cncf/other'), null, 'unbound is not stopped');
assert.strictEqual(stageTrackerWorkflowStoppedOf({}, 'cncf/broken'), null, 'no payload block');
const stoppedHtml = stageTrackerWorkflowStoppedHtml(ctx.workflows.repos['cncf/broken']);
assert.ok(stoppedHtml.includes('>workflow stopped: x@1<') && stoppedHtml.includes('ham-wf-stopped') && stoppedHtml.includes('not found'), stoppedHtml);
assert.ok(stoppedHtml.includes('follow hive-default'), stoppedHtml);
assert.strictEqual(stageTrackerWorkflowStoppedHtml(null), '');

assert.strictEqual(stageTrackerWorkflowColumnIndex(td, 0), 0);
assert.strictEqual(stageTrackerWorkflowColumnIndex(td, 45), 1);
assert.strictEqual(stageTrackerWorkflowColumnIndex(td, 70), 2);
assert.strictEqual(stageTrackerWorkflowColumnIndex(td, 110), 3, 'terminal → terminal column');
assert.strictEqual(stageTrackerWorkflowColumnIndex(td, 85), -1, 'uncovered');

const stages = [{ number: 45, label: 'Needs decision', short: 'Decision' }];
const li = html => html.match(/<li class="([^"]+)"/g).map(m => m.slice(11, -1));
const words = html => [...html.matchAll(/<span class="ham-seg-t">([^<]*)<\/span>/g)].map(m => m[1]);
let s = stageTrackerWorkflowStripItems({ stage: 45 }, td, stages);
assert.deepStrictEqual(li(s), ['ham-seg ham-wf-seg done', 'ham-seg ham-wf-seg active', 'ham-seg ham-wf-seg todo', 'ham-seg ham-wf-seg todo cap']);
assert.deepStrictEqual(words(s), ['Requested', 'Decision', 'Writing', 'Published'], 'active column wears the stage word');
s = stageTrackerWorkflowStripItems({ stage: 110 }, td, stages);
assert.deepStrictEqual(li(s), ['ham-seg ham-wf-seg done', 'ham-seg ham-wf-seg done', 'ham-seg ham-wf-seg done', 'ham-seg ham-wf-seg active cap']);
s = stageTrackerWorkflowStripItems({ stage: 85 }, td, stages);
assert.ok(li(s)[0].includes('ham-wf-uncovered') && words(s)[0] === 'Not covered', s);
assert.ok(s.includes('stage/085 is not a state of cncf-techdocs@1'));
s = stageTrackerWorkflowStripItems({ stage: 0 }, td, stages);
assert.deepStrictEqual(li(s)[0], 'ham-seg ham-wf-seg active');

// An ingested model's post-merge chain (hivecommons/hive#28698): Merged is
// terminal, Main CI, Release and Deploy follow it, and the final Done column
// is terminal too. A merged item claims nothing past Merged — those columns
// are not observed, never done — unless an observer reported the post-merge
// pipelines green.
const ing = { name: 'cncf-ingested', version: '1', columns: [
  { id: 'open', label: 'Open', states: [], numbers: [0] },
  { id: 'merged', label: 'Merged', terminal: true, states: [], numbers: [] },
  { id: 'main-ci', label: 'Main CI', states: [], numbers: [] },
  { id: 'release', label: 'Release', states: [], numbers: [] },
  { id: 'deploy', label: 'Deploy', states: [], numbers: [] },
  { id: 'done', label: 'Done', terminal: true, states: [], numbers: [] },
]};
s = stageTrackerWorkflowStripItems({ stage: 110 }, ing, stages);
assert.deepStrictEqual(li(s), ['ham-seg ham-wf-seg done', 'ham-seg ham-wf-seg active cap',
  'ham-seg ham-wf-seg todo ham-wf-unobserved', 'ham-seg ham-wf-seg todo ham-wf-unobserved',
  'ham-seg ham-wf-seg todo ham-wf-unobserved', 'ham-seg ham-wf-seg todo cap ham-wf-unobserved'],
  'a merged item marks nothing after Merged done, the final Done column included');
assert.ok(s.includes('Main CI — not observed: nothing reports this column for a merged pull request yet (pipeline.status is unknown)'), s);
s = stageTrackerWorkflowStripItems({ stage: 110, post_merge: { status: 'green' } }, ing, stages);
assert.deepStrictEqual(li(s), ['ham-seg ham-wf-seg done', 'ham-seg ham-wf-seg active cap',
  'ham-seg ham-wf-seg done', 'ham-seg ham-wf-seg done', 'ham-seg ham-wf-seg done', 'ham-seg ham-wf-seg done cap'],
  'a green post-merge report is evidence: the chain after Merged is done');
s = stageTrackerWorkflowStripItems({ stage: 110, post_merge: { status: 'red' } }, ing, stages);
assert.ok(li(s)[2].includes('ham-wf-unobserved') && !li(s)[2].includes('done'), 'a red report is not evidence that the pipelines ran');
s = stageTrackerWorkflowStripItems({ stage: 0 }, ing, stages);
assert.ok(li(s).every(x => !x.includes('ham-wf-unobserved')), 'a pre-merge item never wears the not-observed mark');

const head = stageTrackerWorkflowHeaderHtml(td);
assert.ok(head.includes('data-ham-workflow="cncf-techdocs@1"') && head.includes('title="Asked for"') && li(head).length === 4, head);
assert.ok(stageTrackerWorkflowBadgeHtml(td).includes('>cncf-techdocs@1<'));
assert.strictEqual(stageTrackerWorkflowBadgeHtml(null), '');

// The header over a strip is the strip's own model: the sticky header is
// the lead row's, an ungrouped page is partitioned by model with a header
// per run, and a hive-default group under a model's sticky header draws
// hive-default's names (a hive with no binding: one run, no headers added).
const STAGE_TRACKER_GROUP_KEY_PREFIX = 'group:';
const STAGE_TRACKER_WORKFLOW_HEADER_KEY_PREFIX = STAGE_TRACKER_GROUP_KEY_PREFIX + 'workflow:';
function stageTrackerHeaderHtml() { return '<div class="ham-cols default"></div>'; }
function stageTrackerItemKey(it) { return (it.repo || '') + '/' + (it.kind || '') + '#' + (Number(it.number) || 0); }
const rows = [
  { repo: 'cncf/plain', kind: 'issue', number: 1 }, { repo: 'cncf/techdocs', kind: 'issue', number: 2 },
  { repo: 'cncf/plain', kind: 'issue', number: 3 }, { repo: 'cncf/techdocs', kind: 'pr', number: 4 },
];
assert.strictEqual(stageTrackerColumnsHeaderHtml(null, []), stageTrackerHeaderHtml());
assert.strictEqual(stageTrackerColumnsHeaderHtml(td, []), head);
let runs = stageTrackerWorkflowRuns(rows, ctx);
assert.deepStrictEqual(runs.map(r => [r.key, r.rows.map(x => x.number)]), [['', [1, 3]], ['cncf-techdocs@1', [2, 4]]], 'stable, first-seen partition');
assert.strictEqual(runs[1].wf, td);
assert.strictEqual(stageTrackerWorkflowRuns(rows, {}).length, 1, 'no binding → one run');
assert.strictEqual(stageTrackerWorkflowRuns(rows.filter(r => r.repo === 'cncf/techdocs'), ctx).length, 1, 'one model → one run');
const keyed = runs.reduce((all, r) => all.concat(r.rows), []).map(it => ({ key: stageTrackerItemKey(it), html: 'row' }));
const withHeads = stageTrackerWorkflowRunHeaderRows(keyed, runs, []);
assert.deepStrictEqual(withHeads.map(r => r.key), ['cncf/plain/issue#1', 'cncf/plain/issue#3', 'group:workflow:cncf-techdocs@1', 'cncf/techdocs/issue#2', 'cncf/techdocs/pr#4']);
assert.strictEqual(withHeads[2].html, head, 'the run header is the model header');
assert.deepStrictEqual(stageTrackerWorkflowRunHeaderRows(keyed, runs.slice(0, 1), []), keyed, 'one run → untouched');
// A stopped workflow's rows get their own run, headed by the stopped notice
// over hive-default's column names — the strips its rows wear — and a run
// that sorts first is not left silent under the sticky header.
const stoppedRows = [{ repo: 'cncf/plain', kind: 'issue', number: 1 }, { repo: 'cncf/broken', kind: 'issue', number: 5 }, { repo: 'cncf/plain', kind: 'issue', number: 3 }];
let sruns = stageTrackerWorkflowRuns(stoppedRows, ctx);
assert.deepStrictEqual(sruns.map(r => [r.key, r.rows.map(x => x.number)]), [['', [1, 3]], ['stopped:x@1', [5]]], 'a stopped workflow partitions into its own run');
const skeyed = sruns.reduce((all, r) => all.concat(r.rows), []).map(it => ({ key: stageTrackerItemKey(it), html: 'row' }));
const withStopped = stageTrackerWorkflowRunHeaderRows(skeyed, sruns, []);
assert.deepStrictEqual(withStopped.map(r => r.key), ['cncf/plain/issue#1', 'cncf/plain/issue#3', 'group:workflow:stopped:x@1', 'cncf/broken/issue#5']);
assert.ok(withStopped[2].html.includes('workflow stopped: x@1') && withStopped[2].html.includes('ham-cols default'), 'a stopped run heads with the notice, then hive-default columns: ' + withStopped[2].html);
sruns = stageTrackerWorkflowRuns(stoppedRows.slice(1), ctx);
const skeyed2 = sruns.reduce((all, r) => all.concat(r.rows), []).map(it => ({ key: stageTrackerItemKey(it), html: 'row' }));
const withStopped2 = stageTrackerWorkflowRunHeaderRows(skeyed2, sruns, []);
assert.deepStrictEqual(withStopped2.map(r => r.key), ['group:workflow:stopped:x@1', 'cncf/broken/issue#5', 'group:workflow:hive-default', 'cncf/plain/issue#3'], 'a stopped first run says so instead of hiding under the sticky header');
assert.strictEqual(stageTrackerGroupColumnsHtml({ collapsed: false }, td, [], {}), head);
assert.strictEqual(stageTrackerGroupColumnsHtml({ collapsed: true }, td, [], {}), '');
assert.strictEqual(stageTrackerGroupColumnsHtml({ collapsed: false }, null, [], { leadWorkflow: null }), '', 'hive-default group under the hive-default sticky header: nothing to repeat');
assert.strictEqual(stageTrackerGroupColumnsHtml({ collapsed: false }, null, [], { leadWorkflow: td }), stageTrackerHeaderHtml(), 'hive-default group under a model sticky header draws its own names');
`
	if out, err := runNodeStdin(node, script); err != nil {
		t.Fatalf("node workflow columns fixture failed: %v\n%s", err, out)
	}
}
