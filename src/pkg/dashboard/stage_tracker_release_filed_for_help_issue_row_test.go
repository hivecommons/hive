package dashboard

import "testing"

// hivecommons/hive#25435: "Let <filer> work on this" on a stuck
// filed-for-help issue row (stage 010, no needs-decision) must release that
// issue. It used to map to no decision target and answer "nothing to act on".

const stageTrackerReleaseIssueRowFixtureJS = `
const releaseOpt = { action: 'decide:release-filed-for-help', label: 'Let quality work on this', enabled: true, lead: true, reason_if_disabled: '' };
const i61 = { repo: 'o/r', kind: 'issue', number: 61, title: 'Filed 61', url: 'https://github.com/o/r/issues/61', stage: 10, modifiers: [], filed_for_help: 'quality',
  decision_needed: { question: 'Let quality work on it?', options: [releaseOpt] } };
const pr70 = { repo: 'o/r', kind: 'pr', number: 70, title: 'Fix 69', url: 'https://github.com/o/r/pull/70', stage: 85, modifiers: ['needs-decision'], filed_for_help: 'scanner', filed_for_help_issue: 69,
  decision_needed: { question: 'Let scanner work on #69?', options: [Object.assign({}, releaseOpt, { label: 'Let scanner work on this' })] } };
const plain = { repo: 'o/r', kind: 'issue', number: 2, url: 'https://github.com/o/r/issues/2', stage: 20, modifiers: [] };
`

func TestStageTrackerReleaseFiledForHelpIssueRowPosts(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerRowActionsPreamble(t, html)+"\n"+
		jsFunc(t, html, "stageTrackerServerOption")+"\n"+
		stageTrackerReleaseIssueRowFixtureJS+`
const id = 'decide:release-filed-for-help';
const calls = [], toasts = [];
global.fetch = async (url, init) => { calls.push({ url, body: JSON.parse(init.body) }); const n = Number(url.match(/items\/(\d+)/)[1]); return { ok: true, status: 200, json: async () => ({ ok: true, status: 'released', result: { action: 'released-to-filer', target: { repo: 'o/r', kind: n === 70 ? 'pr' : 'issue', number: n }, outcome: 'Released' } }) }; };
global.showToast = (msg, type) => { toasts.push(type + ':' + msg); return null; }; global.dismissToast = () => {};
function stageTrackerProgressToast() { return { update() {}, done() {} }; }
function stageTrackerAfterActions() {}
function stageTrackerNoteOwnerEvent() {}
function stageTrackerResultToast(result) { return { result }; }
function stageTrackerDecidePending(pend) { pend.decided = true; }
async function stageTrackerActionPayload() { return {}; }
_stageTracker = { items: [i61, pr70, plain] };
(async () => {
  // The stuck issue row at 010: one POST releasing issue 61.
  await runRowAction(id, i61);
  assert.deepStrictEqual(calls, [{ url: '/api/repos/o/r/items/61/decision', body: { decision: 'release-filed-for-help', comment: '', type: 'issue' } }], JSON.stringify(toasts));
  assert.ok(!toasts.some(x => x.includes('nothing to act on')), JSON.stringify(toasts));

  // The PR row held for issue 69 still works exactly as before.
  calls.length = 0; toasts.length = 0; _stageTrackerPending.length = 0;
  await runRowAction(id, pr70);
  assert.deepStrictEqual(calls, [{ url: '/api/repos/o/r/items/70/decision', body: { decision: 'release-filed-for-help', comment: '', type: 'pr', issue: 69 } }]);

  // A row whose card does not offer it: a warning, no request.
  calls.length = 0; toasts.length = 0; _stageTrackerPending.length = 0;
  await runRowAction(id, plain);
  assert.deepStrictEqual(calls, []);
  assert.ok(toasts.some(x => x.startsWith('warning:Let the filer work on it: nothing to act on')), JSON.stringify(toasts));
})().catch(e => { console.error(e); process.exit(1); });
`)
}
