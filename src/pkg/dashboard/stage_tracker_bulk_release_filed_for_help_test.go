package dashboard

import "testing"

// hivecommons/hive#25437 (#24141 P2): "Let filers work on these (N)" in the
// selection bar and bulk menu, and the release click mapped to the item whose
// decision card offers it (a stuck filed-for-help issue at 010 has no
// decision target, so the generic decide:* mapping found nothing).

const stageTrackerReleaseFiledForHelpFixtureJS = `
const releaseOpt = (enabled, why) => ({ action: 'decide:release-filed-for-help', label: 'Let quality work on this', enabled, lead: true, reason_if_disabled: why || '' });
const stuck = n => ({ repo: 'o/r', kind: 'issue', number: n, title: 'Filed ' + n, url: 'https://github.com/o/r/issues/' + n, stage: 10, modifiers: [], filed_for_help: 'quality',
  decision_needed: { question: 'Let quality work on it?', options: [releaseOpt(true)] } });
const i61 = stuck(61), i62 = stuck(62);
const pr70 = { repo: 'o/r', kind: 'pr', number: 70, title: 'Fix 69', url: 'https://github.com/o/r/pull/70', stage: 85, modifiers: ['needs-decision'], filed_for_help: 'scanner', filed_for_help_issue: 69,
  decision_needed: { question: 'Let scanner work on #69?', options: [Object.assign(releaseOpt(true), { label: 'Let scanner work on this' })] } };
const plain = { repo: 'o/r', kind: 'issue', number: 2, url: 'https://github.com/o/r/issues/2', stage: 20, modifiers: [] };
`

func TestStageTrackerBulkReleaseFiledForHelpOffered(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerRowActionsPreamble(t, html)+"\n"+
		jsFunc(t, html, "stageTrackerServerOption")+"\n"+
		jsFunc(t, html, "stageTrackerFiledForHelpReleaseConfirm")+"\n"+
		stageTrackerReleaseFiledForHelpFixtureJS+`
const ctx = { user: true, canHold: true, canHuman: true };
const find = acts => acts.find(a => a.id === 'decide:release-filed-for-help');
// Every selected row offers its own release: one entry for the selection.
const two = stageTrackerSelectionActions([i61, i62], () => ctx);
const rel = find(two);
assert.ok(rel, JSON.stringify(two.map(a => a.id)));
assert.strictEqual(rel.label, 'Let filers work on these (2)');
assert.strictEqual(rel.hint, 'per issue');
assert.strictEqual(rel.enabled, true);
assert.ok(stageTrackerSelBarHtml([i61, i62], two).includes('class="ham-chip" data-action="hamSelAction" data-arg0="decide:release-filed-for-help" data-arg-types="s,t">Let filers work on these (2)</button>'));
assert.ok(stageTrackerMenuHtml(two, '2 selected').includes('data-ham-act="decide:release-filed-for-help"'));
// A stuck issue and a PR held for its issue both offer it, so both count.
const mixed = find(stageTrackerSelectionActions([i61, pr70], () => ctx));
assert.ok(mixed && mixed.enabled === true && mixed.label === 'Let filers work on these (2)', JSON.stringify(mixed));
// One selected row does not offer it: not offered at all.
assert.strictEqual(find(stageTrackerSelectionActions([i61, plain], () => ctx)), undefined);
assert.strictEqual(find(stageTrackerSelectionActions([plain, { ...plain, number: 3 }], () => ctx)), undefined);
// No write access: greyed with the first reason, never hidden.
const denied = find(stageTrackerSelectionActions([i61, i62], () => ({ user: true, canHold: false, canHuman: false })));
assert.strictEqual(denied.enabled, false);
assert.strictEqual(denied.why, STAGE_TRACKER_WHY_WRITE + ' (o/r#61)');
// A row whose own release is off: greyed with that row's reason.
const heldRow = { ...i62, decision_needed: { question: 'Let quality work on it?', options: [releaseOpt(false, 'Release the hold first')] } };
const off = find(stageTrackerSelectionActions([i61, heldRow], () => ctx));
assert.strictEqual(off.enabled, false);
assert.strictEqual(off.why, 'Release the hold first (o/r#62)');
// The confirm lists every issue with its filer; one row keeps the single-row text.
const c2 = stageTrackerFiledForHelpReleaseConfirm([i61, pr70], 'octo');
assert.strictEqual(c2.title, 'Let filers work on these (2)');
assert.strictEqual(c2.confirmLabel, 'Let filers work on these');
assert.ok(c2.message.startsWith('Remove the filed-for-help marker from o/r#61 (quality), o/r#69 (scanner, holding o/r#70) as octo?'), c2.message);
const c1 = stageTrackerFiledForHelpReleaseConfirm([i61], 'octo');
assert.strictEqual(c1.title, 'Let quality work on this');
assert.strictEqual(c1.confirmLabel, 'Let quality work on it');
`)
}

func TestStageTrackerReleaseFiledForHelpRunsPerRow(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerRowActionsPreamble(t, html)+"\n"+
		jsFunc(t, html, "stageTrackerServerOption")+"\n"+
		stageTrackerReleaseFiledForHelpFixtureJS+`
const id = 'decide:release-filed-for-help';
const calls = [], toasts = [], asked = [];
global.fetch = async (url, init) => { calls.push({ url, body: JSON.parse(init.body) }); const n = Number(url.match(/items\/(\d+)/)[1]); return { ok: true, status: 200, json: async () => ({ ok: true, status: 'released', result: { action: 'released-to-filer', target: { repo: 'o/r', kind: n === 70 ? 'pr' : 'issue', number: n }, outcome: 'Released' } }) }; };
global.showToast = (msg, type) => { toasts.push(type + ':' + msg); return null; }; global.dismissToast = () => {};
function stageTrackerProgressToast() { return { update() {}, done() {} }; }
function stageTrackerAfterActions() {}
function stageTrackerNoteOwnerEvent() {}
function stageTrackerResultToast(result) { return { result }; }
function stageTrackerDecidePending(pend) { pend.decided = true; }
// The confirm is answered yes; asked records which items it was shown.
async function stageTrackerActionPayload(items, action) { asked.push({ action, refs: items.map(stageTrackerRefOf) }); return {}; }
_stageTracker = { items: [i61, i62, pr70, plain] };
(async () => {
  // One stuck issue row at 010: the click releases that issue.
  const one = await runRowAction(id, i61);
  assert.deepStrictEqual(calls, [{ url: '/api/repos/o/r/items/61/decision', body: { decision: 'release-filed-for-help', comment: '', type: 'issue' } }], JSON.stringify(toasts));
  assert.deepStrictEqual(asked, [{ action: id, refs: ['o/r#61'] }]);
  assert.strictEqual(one.results.length, 1);
  assert.strictEqual(one.results[0].ok, true);
  assert.ok(!toasts.some(x => x.includes('nothing to act on')), JSON.stringify(toasts));

  // Bulk: one confirm for the rows that offer it, then one POST per row, in order.
  calls.length = 0; asked.length = 0; toasts.length = 0; _stageTrackerPending.length = 0;
  const bulk = await runRowAction(id, [i61, pr70, plain]);
  assert.deepStrictEqual(asked, [{ action: id, refs: ['o/r#61', 'o/r#70'] }], 'the row that does not offer it is skipped');
  assert.deepStrictEqual(calls, [
    { url: '/api/repos/o/r/items/61/decision', body: { decision: 'release-filed-for-help', comment: '', type: 'issue' } },
    { url: '/api/repos/o/r/items/70/decision', body: { decision: 'release-filed-for-help', comment: '', type: 'pr', issue: 69 } },
  ]);
  assert.strictEqual(bulk.results.length, 2);
  assert.ok(bulk.results.every(r => r.ok));

  // Nothing offers it: a warning toast, no dialog, no request.
  calls.length = 0; asked.length = 0; toasts.length = 0; _stageTrackerPending.length = 0;
  await runRowAction(id, [plain]);
  assert.deepStrictEqual(calls, []);
  assert.deepStrictEqual(asked, []);
  assert.ok(toasts.some(x => x.startsWith('warning:Let the filer work on it: nothing to act on')), JSON.stringify(toasts));
})().catch(e => { console.error(e); process.exit(1); });
`)
}
