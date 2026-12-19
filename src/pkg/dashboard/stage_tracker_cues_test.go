package dashboard

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// stageTrackerCuesJS lifts the tracker-cues helpers (working / waiting
// lead, cue classes, event line, merged counter) so fixtures that render
// rows can carry them (STAGE_TRACKER_TERMINAL, stageTrackerItemKey and
// stageTrackerActorKind are the fixture's own). The row renderers guard
// every call with typeof, so a fixture without this block still renders —
// without the cues.
func stageTrackerCuesJS(t *testing.T, html string) string {
	t.Helper()
	return strings.Join([]string{
		jsConstLine(t, html, "STAGE_TRACKER_EVENT_MS"),
		jsConstLine(t, html, "STAGE_TRACKER_MERGED_TIP_MAX"),
		jsConstLine(t, html, "STAGE_TRACKER_MERGED_LIST_MAX"),
		jsConstBlock(t, html, "STAGE_TRACKER_WORK_WORDS"),
		jsConstBlock(t, html, "STAGE_TRACKER_EVENT_MOD_WORDS"),
		jsFunc(t, html, "stageTrackerWorkers"),
		jsFunc(t, html, "stageTrackerWorkerKey"),
		jsFunc(t, html, "stageTrackerWorkingOn"),
		jsFunc(t, html, "stageTrackerRebaseMergeLive"),
		jsFunc(t, html, "stageTrackerCueLead"),
		jsFunc(t, html, "stageTrackerAgoText"),
		jsFunc(t, html, "stageTrackerCueClasses"),
		jsFunc(t, html, "stageTrackerStateMap"),
		jsFunc(t, html, "stageTrackerStageFell"),
		jsConstLine(t, html, "STAGE_TRACKER_EVENT_COVERED_BY_PR"),
		jsFunc(t, html, "stageTrackerEventText"),
		jsFunc(t, html, "stageTrackerEventsNext"),
		jsFunc(t, html, "stageTrackerEventShownAt"),
		jsFunc(t, html, "stageTrackerSameNote"),
		jsFunc(t, html, "stageTrackerNewEvent"),
		jsFunc(t, html, "stageTrackerNoteOwnerEvent"),
		jsFunc(t, html, "stageTrackerEventHtml"),
		jsFunc(t, html, "stageTrackerNoteLineHtml"),
		jsFunc(t, html, "stageTrackerLocalMidnight"),
		jsFunc(t, html, "stageTrackerMergedIdent"),
		jsFunc(t, html, "stageTrackerMergedNext"),
		jsFunc(t, html, "stageTrackerPRTitles"),
		jsFunc(t, html, "stageTrackerMergedText"),
		jsFunc(t, html, "stageTrackerMergedByText"),
		jsFunc(t, html, "stageTrackerMergerText"),
		jsFunc(t, html, "stageTrackerMergedByOf"),
		jsFunc(t, html, "stageTrackerMergedPopHtml"),
		jsFunc(t, html, "stageTrackerPRKey"),
		"let _stageTrackerEvents = {}; var _stageTrackerPRTitle = {};",
	}, "\n") + "\n"
}

// TestStageTrackerCuesWiring: the shared cue vocabulary the three Activity
// Monitor PRs compose on (owner, 2026-10-28) is in the page — class names,
// the merged counter chip — and the CSS is tokens only, with the
// reduced-motion fallback stopping every animation. No chevron glyph
// rotates: the owner removed the spinning status symbols
// (hivecommons/hive#15187).
func TestStageTrackerCuesWiring(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		`.cue-working .ham-seg.active:not(.cap) .ham-active-ico, .cue-spin { animation: none; }`,
		`.cue-acting-spin { color: var(--cue-work); animation: none; border-color: currentColor; }`,
		`.cue-acting > .ham-strip-row .ham-seg.active {`,
		`.cue-event {`, `.cue-setback .cue-event-who {`, `.cue-merged .cue-event-who {`,
		`.cue-merged .ham-seg.cap {`, `.cue-flight {`, `.cue-flight.cue-flight-fade {`, `.ham-merged-count {`, `.ham-merged-count.cue-tick {`,
		`.ham-merged-pop {`, `.merge-banners {`, `.merge-banner {`,
		`@media (prefers-reduced-motion: reduce) { .cue-working .ham-seg.active .ham-active-ico, .cue-spin, .cue-acting .ham-seg.active, .cue-event { animation: none; } }`,
		`@media (prefers-reduced-motion: reduce) { .cue-flight { animation-name: cue-flight-fade; }`,
		`id="activity-monitor-merged"`, `class="ham-merged-n"`, `class="ham-merged-sub"`,
		// The merge glyph is sized and haloed through tokens, not a literal
		// (hivecommons/hive#15398: at --fs-lg the operator could not tell
		// what the bee was).
		`:root { --cue-flight-size: var(--fs-3xl); --cue-flight-halo: drop-shadow(`,
		`.cue-flight { position: fixed; z-index: var(--z-cue-flight); font-size: var(--cue-flight-size); line-height: 1; color: var(--amber); font-weight: var(--fw-semibold); filter: var(--cue-flight-halo);`,
		`.ham-merged-count .ham-merged-n { font-variant-numeric: tabular-nums;`,
		// The pill's own bee keeps a 28 px hit area and the count is a drum
		// at rest (hivecommons/hive#15398 follow-up: #15409 sized only the
		// flying glyph, and the roll was a 900 ms overlay over plain text),
		// but the drum is the chip's own type size on one quiet inset track
		// — no per-digit cells, bevels or 18 px digits (hivecommons/hive#15543:
		// "the odometer is too big of font. the animation is perfect though").
		`:root { --ham-merged-bee: 28px; --ham-odo-digit: var(--fs-xs); --ham-odo-track: color-mix(in srgb, var(--panel) 95%, black); --ham-odo-divider: color-mix(in srgb, var(--text) 10%, transparent); }`,
		`.ham-merged-count { position: relative; display: inline-flex; align-items: center; gap: var(--sp-2); min-height: var(--ham-merged-bee); box-sizing: border-box; padding-top: 0; padding-bottom: 0;`,
		`.ham-merged-count .ham-merged-ico { flex: 0 0 auto; width: var(--ham-merged-bee); height: calc(var(--ham-merged-bee) - 2 * var(--line-width));`,
		`<svg class="ham-merged-ico" viewBox="0 0 18 12" focusable="false" aria-hidden="true"><ellipse class="oc-version-bee-wing"`,
		`.ham-merged-count .ham-merged-n .ham-odo { gap: 0; padding: 0 var(--sp-1); border-radius: var(--r); border: var(--line-width) solid var(--line-subtle); background: var(--ham-odo-track); }`,
		`.ham-merged-count .ham-merged-n .ham-odo-col { position: relative;`,
		`.ham-merged-count .ham-merged-n .ham-odo-col + .ham-odo-col { border-left: var(--line-width) solid var(--ham-odo-divider); }`,
		`body.light-mode .ham-merged-count .ham-merged-n .ham-odo-col {`,
		`.ham-merged-count .ham-merged-sub { color: var(--text-muted); font-variant-numeric: tabular-nums; font-size: var(--fs-xs);`,
		`.ham-odo-run .ham-odo-roll .ham-odo-strip { transition: transform var(--odo-ms, 900ms)`,
		`.ham-odo-strip { transition: none !important; }`,
		// The chip and the column header strip stick under the navbar
		// while the list scrolls (hivecommons/hive#15096: the chip sat
		// 2,300 px above the operator's viewport when the merge played).
		`<div class="ham-sticky" id="activity-monitor-sticky">`,
		`.ham-sticky { position: sticky; top: var(--navbar-sticky-height);`,
		`.ham-cols { position: sticky; top: calc(var(--navbar-sticky-height) + var(--ham-sticky-bar-h));`,
		`id="activity-monitor-merged-pop" role="dialog" aria-label="Recent merges" hidden`,
		`data-action="hamMergedToggle"`, `data-change-action="stageTrackerCelebrateGlyphChange"`,
		`ctx.workers = stageTrackerWorkers(window._lastStatus);`,
		`ctx.events = _stageTrackerEvents;`,
		`stageTrackerNoteEvents(data); stageTrackerResultToastsSync(data); stageTrackerPendingExpire(data);`,
		`stageTrackerCueAgeSync(el, nowMs);`,
		`function celebrateRow(rowEl, opts) {`,
		`const rows = stageTrackerPinnedRows(el, [{ key: STAGE_TRACKER_HEADER_KEY, html: headHtml }]`,
		`if (!visible.length && !Object.keys(_stageTrackerCelebrating).length) {`,
		`data-change-action="stageTrackerCelebrateChange"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing tracker-cues wiring %q", want)
		}
	}
	start := strings.Index(html, `.cue-working .ham-seg.active:not(.cap) .ham-active-ico, .cue-spin { animation: none; }`)
	end := strings.Index(html, `.ham-rm-preview .cue-flight { animation-name: cue-flight-fade; }`)
	if start < 0 || end < start {
		t.Fatal("tracker-cues CSS block not found")
	}
	css := html[start:end]
	for _, bad := range []string{"#0", "#1", "#2", "#3", "#4", "#5", "#6", "#7", "#8", "#9", "#a", "#b", "#c", "#d", "#e", "#f", "rgb(", "rgba(", "hsl("} {
		if strings.Contains(strings.ToLower(css), bad) {
			t.Errorf("tracker-cues CSS must use tokens only, found %q", bad)
		}
	}
	// Enterprise tone: no game words reach the page's operator-facing CSS/JS.
	for _, bad := range []string{"frog", "Frogger", "cue-hop", "cue-hit", "cue-home"} {
		if strings.Contains(html, bad) {
			t.Errorf("index.html must not carry game vocabulary %q", bad)
		}
	}
	// The chip is no longer a per-tab "Merged today" tally.
	if strings.Contains(html, "Merged today") {
		t.Error("index.html still says \"Merged today\"; the chip is the server's all-time Merged count")
	}
	for _, bad := range []string{`setInterval('merge`, `class="merge-banner" style=`} {
		if strings.Contains(html, bad) {
			t.Errorf("index.html must not carry %q", bad)
		}
	}
}

// TestStageTrackerCuesNode: the pure pieces — which rows an agent is on,
// the working / waiting tooltip lead, the row's cue classes, the event
// line's plain words and its expiry, and the merged-today counter.
func TestStageTrackerCuesNode(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, "function esc(s) { return String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/\"/g, '&quot;'); }\n"+
		jsConstLine(t, html, "STAGE_TRACKER_TERMINAL")+"\n"+
		jsFunc(t, html, "stageTrackerItemKey")+"\n"+
		jsConstLine(t, html, "STAGE_TRACKER_ACTOR_NONE")+"\n"+
		jsConstLine(t, html, "STAGE_TRACKER_NOBODY_LEAD")+"\n"+
		jsFunc(t, html, "stageTrackerStageActor")+"\n"+
		jsFunc(t, html, "stageTrackerActorKind")+"\n"+
		jsFunc(t, html, "stageTrackerActorTip")+"\n"+
		stageTrackerCuesJS(t, html)+`
const assert = require('assert');
const now = Date.parse('2026-10-28T16:30:00Z');
const status = { agents: [
  { name: 'scout', busy: 'working', lastAction: { repo: 'hivecommons/hive', number: 14947, action: 'agent_comment_created', at: new Date(now - 90000).toISOString(), current: true } },
  { name: 'idle', busy: 'idle', lastAction: { repo: 'hivecommons/hive', number: 1, action: 'agent_pr_created', at: '', current: true } },
  { name: 'stale', busy: 'working', lastAction: { repo: 'hivecommons/hive', number: 2, action: 'agent_pr_created', at: '', current: false } },
  { name: 'short', busy: 'working', lastAction: { repo: 'crux', number: 30, action: 'agent_pr_reviewed', at: '', current: true } },
] };
const workers = stageTrackerWorkers(status);
assert.deepStrictEqual(Object.keys(workers).sort(), ['crux#30', 'hivecommons/hive#14947'], 'only agents working now on a current item count');
const pr = { repo: 'hivecommons/hive', kind: 'pr', number: 14947, stage: 50, caption: '' };
const issue = { repo: 'hivecommons/hive', kind: 'issue', number: 14938, stage: 40, linked_prs: [{ number: 14947, stage: 50 }] };
const other = { repo: 'hivecommons/hive', kind: 'issue', number: 5, stage: 40, caption: 'Waiting on a reviewer' };
assert.strictEqual(stageTrackerWorkingOn(pr, workers).agent, 'scout', 'own row');
assert.strictEqual(stageTrackerWorkingOn(issue, workers).agent, 'scout', 'through the nested PR');
assert.strictEqual(stageTrackerWorkingOn({ repo: 'hivecommons/crux', kind: 'pr', number: 30 }, workers).agent, 'short', 'a bare repo name in the audit matches on its tail');
assert.strictEqual(stageTrackerWorkingOn(other, workers), null);
assert.strictEqual(stageTrackerCueLead(pr, workers['hivecommons/hive#14947'], now), 'Working now: scout commented · 1m ago — ');
assert.strictEqual(stageTrackerCueLead(other, null, now), '', 'nobody working → no lead; the tooltip already says where it stands and whose move it is');
assert.strictEqual(stageTrackerCueClasses(pr, { workers }), ' cue-working');
assert.strictEqual(stageTrackerCueClasses(Object.assign({}, other, { modifiers: ['regressed'] }), { workers }), ' cue-setback');
assert.strictEqual(stageTrackerCueClasses({ stage: STAGE_TRACKER_TERMINAL }, { workers }), '', 'an already-merged PR does not glow on every render');
assert.strictEqual(stageTrackerCueClasses(other, { workers }), '');

// Event line: plain words, stage first, then what it waits on.
const stages = [{ number: 40, label: 'Claimed' }, { number: 50, label: 'CI / Review' }, { number: 85, label: 'Needs decision' }];
const st = (stage, mods, caption) => ({ stage, label: '', caption: caption || '', mods: (mods || []).slice().sort() });
assert.strictEqual(stageTrackerEventText(st(40), st(50), stages), 'moved to CI / Review');
assert.strictEqual(stageTrackerEventText(st(50), st(40, [], 'a reviewer requested changes'), stages), 'fell back to Claimed — a reviewer requested changes');
assert.strictEqual(stageTrackerEventText(st(50), st(STAGE_TRACKER_TERMINAL), stages), 'merged');
assert.strictEqual(stageTrackerEventText(st(50), st(50, ['needs-human']), stages), 'waiting on a person');
assert.strictEqual(stageTrackerEventText(st(50, ['hold']), st(50), stages), 'hold released');
assert.strictEqual(stageTrackerEventText(st(50, [], 'a'), st(50, [], 'CI running'), stages), 'CI running');
assert.strictEqual(stageTrackerEventText(st(50), st(50), stages), '');
// With the stage table's falls_to, a lower number is a fall only when the
// table says so (hivecommons/hive#15198 read "fell back to Actionable" for
// triage being accepted).
const ladder = [
  { number: 10, label: 'Actionable', falls_to: [] }, { number: 15, label: 'Triage needed', falls_to: [] }, { number: 40, label: 'Covered by PR', falls_to: [10, 15] },
  { number: 50, label: 'CI / Review', falls_to: [] }, { number: 60, label: 'Reviewed', falls_to: [50] }, { number: 70, label: 'Fixing', falls_to: [] }, { number: 72, label: 'Returned to contributor', falls_to: [] },
  { number: 80, label: 'Merge gate', falls_to: [50, 60, 70, 72] }, { number: 85, label: 'Needs decision', falls_to: [] },
];
assert.strictEqual(stageTrackerEventText(st(15), st(10, [], 'Triaged and eligible; waiting for the scanner to pick it up'), ladder), 'moved to Actionable — Triaged and eligible; waiting for the scanner to pick it up', 'triage accepted is forward');
assert.strictEqual(stageTrackerEventText(st(85), st(80, [], 'Awaiting merge admission'), ladder), 'moved to Merge gate — Awaiting merge admission', 'a decision made is forward');
assert.strictEqual(stageTrackerEventText(st(72), st(70), ladder), 'moved to Fixing', 'the author resuming is forward');
assert.strictEqual(stageTrackerEventText(st(40), st(10, [], 'PR closed'), ladder), 'fell back to Actionable — PR closed', 'a covering PR closing is a fall');
assert.strictEqual(stageTrackerEventText(st(60), st(50, [], 'a reviewer requested changes'), ladder), 'fell back to CI / Review — a reviewer requested changes');
assert.strictEqual(stageTrackerEventText(st(80), st(70, [], 'CI red'), ladder), 'fell back to Fixing — CI red');
assert.strictEqual(stageTrackerEventText(st(10), st(40), ladder), 'moved to Covered by PR');
const prev = stageTrackerStateMap([issue]);
const next = stageTrackerStateMap([Object.assign({}, issue, { linked_prs: [{ number: 14947, stage: 85, caption: 'Needs human decision' }] })]);
let events = stageTrackerEventsNext({}, prev, next, stages, now);
assert.deepStrictEqual(Object.keys(events), ['hivecommons/hive/pr#14947']);
assert.strictEqual(events['hivecommons/hive/pr#14947'].text, 'moved to Needs decision');
assert.deepStrictEqual(stageTrackerEventsNext({}, null, next, stages, now), {}, 'the first payload never writes a line for everything');
events = stageTrackerEventsNext(events, next, next, stages, now + STAGE_TRACKER_EVENT_MS + 1);
assert.deepStrictEqual(events, {}, 'lines expire');
// A soaking row (hivecommons/hive#15729): the caption counts down each
// poll but note_changed_at stands still, so the line is one note — its
// words refresh in place, its age counts from the server's stamp and the
// line neither re-opens nor is re-written when it has expired.
const soakStages = [{ number: 80, label: 'Merge gate' }, { number: 95, label: 'Pre-merge soak' }];
const soakAt = new Date(now - 120000).toISOString();
const soakRow = (caption, noteAt) => ({ repo: 'hivecommons/hive', kind: 'pr', number: 15730, stage: 95, caption, note_changed_at: noteAt });
const gate = stageTrackerStateMap([Object.assign(soakRow('Awaiting merge admission', new Date(now - 600000).toISOString()), { stage: 80 })]);
const soak10 = stageTrackerStateMap([soakRow('Admitted by the automerge lane; soaking — 10m left', soakAt)]);
const soak9 = stageTrackerStateMap([soakRow('Admitted by the automerge lane; soaking — 9m left', soakAt)]);
const soakKey = 'hivecommons/hive/pr#15730';
let soakEv = stageTrackerEventsNext({}, gate, soak10, soakStages, now);
assert.strictEqual(soakEv[soakKey].text, 'moved to Pre-merge soak');
assert.strictEqual(soakEv[soakKey].at, now - 120000, 'the age counts from when the note changed on the server');
assert.strictEqual(soakEv[soakKey].openAt, now, 'but the 30 s open window starts when this tab first shows it');
soakEv = stageTrackerEventsNext(soakEv, soak10, soak9, soakStages, now + 60000);
assert.strictEqual(soakEv[soakKey].text, 'Admitted by the automerge lane; soaking — 9m left', 'the words move in place');
assert.strictEqual(soakEv[soakKey].at, now - 120000, 'the age does not reset');
assert.strictEqual(soakEv[soakKey].openAt, now, 'the line does not re-open');
assert.deepStrictEqual(stageTrackerEventsNext({}, soak10, soak9, soakStages, now + STAGE_TRACKER_EVENT_MS * 2), {}, 'an expired line is not re-written by the countdown');
const soakDone = stageTrackerStateMap([soakRow('Admitted by the automerge lane; soak complete — merges on the next pass', new Date(now + 480000).toISOString())]);
soakEv = stageTrackerEventsNext(soakEv, soak9, soakDone, soakStages, now + 500000);
assert.strictEqual(soakEv[soakKey].text, 'Admitted by the automerge lane; soak complete — merges on the next pass', 'a new note_changed_at is a new note');
assert.strictEqual(soakEv[soakKey].at, now + 480000);
const legacy9 = stageTrackerStateMap([soakRow('soaking — 9m left', '')]);
const legacy8 = stageTrackerStateMap([soakRow('soaking — 8m left', '')]);
assert.strictEqual(stageTrackerEventsNext({}, legacy9, legacy8, soakStages, now)[soakKey].at, now, 'without the stamp (an older payload) a caption change is a new line as before');
assert.strictEqual(stageTrackerNewEvent('x', new Date(now + 5000).toISOString(), now).at, now, 'a stamp in the future is clamped to now');
_stageTrackerEvents = {};
stageTrackerNoteOwnerEvent('k', 'approved', now);
let line = stageTrackerEventHtml('k', { events: _stageTrackerEvents, nowMs: now });
assert.ok(line.startsWith('<p class="cue-event" data-cue-key="k"><span class="cue-event-who">You:</span> <span class="cue-event-text">approved</span>'), line);
assert.ok(/<span class="cue-event-age" data-at="\d+"><\/span>/.test(line), 'the age is filled in place, not baked in');
line = stageTrackerEventHtml('k', { events: _stageTrackerEvents, nowMs: now + STAGE_TRACKER_EVENT_MS * 0.8 });
assert.ok(line.includes('cue-event cue-event-fading'), 'dims for its last third');
assert.strictEqual(stageTrackerEventHtml('none', { events: _stageTrackerEvents }), '');

// Merged chip: the server's ledger is the number; this tab's unlisted live merges ride on top.
const midnight = stageTrackerLocalMidnight(now);
const merged = { today: 4, total_7d: 9, total_30d: 20, all_time: 33, tz: 'EDT', day_start: new Date(midnight).toISOString(), recent: [
  { repo: 'hivecommons/hive', number: 101, title: 'fix: b', merged_at: new Date(midnight + 7200000).toISOString(), merged_by: 'hive', lane: 'hive' },
  { repo: 'hivecommons/hive', number: 100, title: 'fix: a', merged_at: new Date(midnight + 3600000).toISOString(), merged_by: 'clubanderson' },
] };
const d = { items: [{ repo: 'hivecommons/hive', kind: 'issue', number: 1, stage: 10, linked_prs: [{ number: 102, title: 'feat: c' }] }], merged };
Object.assign(_stageTrackerPRTitle, stageTrackerPRTitles(d)); // what stageTrackerMergedSync does before folding a payload
let ms = stageTrackerMergedNext({}, d, [], now);
assert.strictEqual(ms.server.all_time, 33); assert.strictEqual(ms.server.recent.length, 2); assert.deepStrictEqual(ms.local, {});
let txt = stageTrackerMergedText(ms, now, 0);
assert.strictEqual(txt.count, 33, 'first render shows the server number');
assert.strictEqual(txt.sub, '4 today · 9 this week');
assert.ok(txt.title.startsWith('Merged: 33 all time\n4 today · 9 this week (EDT)\nhivecommons/hive#101 fix: b · '), txt.title);
ms = stageTrackerMergedNext(ms, { items: [] }, ['hivecommons/hive/pr#102'], now + 1000);
assert.deepStrictEqual(Object.keys(ms.local), ['hivecommons/hive/pr#102'], 'a live merge the server has not listed yet is added');
assert.strictEqual(ms.local['hivecommons/hive/pr#102'].title, 'feat: c', 'titled from the last payload that drew it');
txt = stageTrackerMergedText(ms, now + 1000, 0);
assert.strictEqual(txt.count, 34); assert.strictEqual(txt.sub, '5 today · 10 this week');
assert.strictEqual(txt.recent[0].number, 102, 'this tab\'s merge leads the list'); assert.strictEqual(txt.recent.length, 3);
ms = stageTrackerMergedNext(ms, { items: [], merged: Object.assign({}, merged, { all_time: 34, today: 5, total_7d: 10, recent: [{ repo: 'hive', number: 102, merged_at: new Date(now).toISOString() }].concat(merged.recent) }) }, [], now + 2000);
assert.deepStrictEqual(ms.local, {}, 'once the server lists it (even by short repo name) the local copy goes');
assert.strictEqual(stageTrackerMergedText(ms, now + 2000, 0).count, 34, 'and the number is unchanged');
ms = stageTrackerMergedNext(ms, { items: [] }, ['hivecommons/hive/pr#103'], now + 3000, { 'hivecommons/hive/pr#103': true });
assert.deepStrictEqual(ms.local, {}, 'a merge whose glyph is still in flight is not counted yet');
assert.strictEqual(stageTrackerMergedText(ms, now + 3000, 1).count, 33, 'holdback subtracts');
assert.strictEqual(stageTrackerMergedText({}, now, 0).count, 0);
assert.strictEqual(stageTrackerMergedText({}, now, 0).sub, '0 today · 0 this week');
assert.strictEqual(stageTrackerMergedByText('hive'), 'by hive'); assert.strictEqual(stageTrackerMergedByText('bob'), 'by @bob'); assert.strictEqual(stageTrackerMergedByText(''), '');
const pop = stageTrackerMergedPopHtml(stageTrackerMergedText(ms, now, 0), now);
assert.ok(pop.includes('<span>Recent merges</span>'), pop);
assert.ok(pop.includes('#102</span>') && pop.includes('>fix: b<') && pop.includes('by hive · hive · ') && pop.includes('by @clubanderson'), pop);
assert.ok(pop.includes('34 all time · days roll at midnight EDT'), pop);
assert.ok(stageTrackerMergedPopHtml(stageTrackerMergedText({}, now, 0), now).includes('No merges recorded yet'));
console.log('ok');
`)
}

// TestStageTrackerCelebrateNode (owner, 12:15 ET): on a merge the row is
// pinned past the payload that dropped it, its ✓ cell glows, a token flies
// to the "Merged today" count which ticks +1 (zap on arrival, sound on),
// then the row takes its normal exit; several merges stagger 200 ms apart
// under a flight cap; reduced motion flies nothing and ticks at once; the
// toggle off keeps the old immediate zap and no pin.
// stageTrackerCelebrateJS lifts the merge detector and the celebration
// module (counter, token flight, pinned rows) out of index.html.
func stageTrackerCelebrateJS(t *testing.T, html string) string {
	t.Helper()
	return strings.Join([]string{
		// Mirrors the page's esc: a non-string renders as '' (hivecommons/hive: a numeric PR number once drew a bare "#").
		"function esc(s) { if (typeof s !== 'string') return ''; return s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/\"/g, '&quot;'); }",
		jsConstLine(t, html, "STAGE_TRACKER_EVENT_MS"),
		jsConstLine(t, html, "STAGE_TRACKER_MERGED_TIP_MAX"),
		jsConstLine(t, html, "STAGE_TRACKER_MERGED_LIST_MAX"),
		jsConstLine(t, html, "STAGE_TRACKER_CELEBRATE_KEY"),
		jsConstLine(t, html, "STAGE_TRACKER_CELEBRATE_GLYPH_KEY"),
		jsConstLine(t, html, "STAGE_TRACKER_CELEBRATE_GLYPHS"),
		jsConstLine(t, html, "STAGE_TRACKER_CELEBRATE_GLYPH_DEFAULT"),
		jsConstLine(t, html, "STAGE_TRACKER_CELEBRATE_PIN_MS"),
		jsConstLine(t, html, "STAGE_TRACKER_CELEBRATE_STAGGER_MS"),
		jsConstLine(t, html, "STAGE_TRACKER_CELEBRATE_FLY_MS"),
		jsConstLine(t, html, "STAGE_TRACKER_ODOMETER_MS"),
		jsConstLine(t, html, "STAGE_TRACKER_ODOMETER_SUB_MS"),
		jsConstLine(t, html, "STAGE_TRACKER_ODOMETER_TURN"),
		jsConstLine(t, html, "STAGE_TRACKER_CELEBRATE_GLYPH_HALF"),
		jsConstLine(t, html, "STAGE_TRACKER_MERGED_LAST_KEY"),
		jsConstLine(t, html, "STAGE_TRACKER_CELEBRATE_MAX_FLIGHTS"),
		jsConstLine(t, html, "STAGE_TRACKER_CELEBRATE_EXIT_PAD"),
		jsConstLine(t, html, "STAGE_TRACKER_MERGE_BANNER_MS"),
		"function stageTrackerMergeBannerMs() { return STAGE_TRACKER_MERGE_BANNER_MS; }",
		jsConstLine(t, html, "STAGE_TRACKER_MERGE_BANNER_MAX"),
		jsConstLine(t, html, "STAGE_TRACKER_MERGE_BANNER_PHONE_MAX"),
		jsConstLine(t, html, "STAGE_TRACKER_MERGE_BANNER_PHONE_QUERY"),
		jsConstLine(t, html, "STAGE_TRACKER_MERGE_BANNER_LANDSCAPE_MAX"),
		jsConstLine(t, html, "STAGE_TRACKER_MERGE_BANNER_LANDSCAPE_QUERY"),
		jsConstLine(t, html, "STAGE_TRACKER_SOUND_MAX_PLAYS"),
		jsFunc(t, html, "stageTrackerCelebrateSetting"),
		jsFunc(t, html, "stageTrackerSetCelebrate"),
		jsFunc(t, html, "stageTrackerCelebrateGlyphId"),
		jsFunc(t, html, "stageTrackerCelebrateGlyph"),
		jsFunc(t, html, "stageTrackerSetCelebrateGlyph"),
		jsFunc(t, html, "stageTrackerLocalMidnight"),
		jsFunc(t, html, "stageTrackerMergedChip"),
		jsFunc(t, html, "stageTrackerMergedIdent"),
		jsFunc(t, html, "stageTrackerMergedNext"),
		jsFunc(t, html, "stageTrackerPRTitles"),
		jsFunc(t, html, "stageTrackerMergedText"),
		jsFunc(t, html, "stageTrackerMergedByText"),
		jsFunc(t, html, "stageTrackerMergerText"),
		jsFunc(t, html, "stageTrackerMergedByOf"),
		jsFunc(t, html, "stageTrackerMergedPopHtml"),
		jsFunc(t, html, "stageTrackerMergedSync"),
		jsFunc(t, html, "stageTrackerMergedHoldback"),
		jsFunc(t, html, "stageTrackerOdometerPlan"),
		jsFunc(t, html, "stageTrackerOdometerRest"),
		jsFunc(t, html, "stageTrackerOdometerSet"),
		jsFunc(t, html, "stageTrackerOdometerDraw"),
		jsFunc(t, html, "stageTrackerOdometerSeed"),
		jsFunc(t, html, "stageTrackerMergedLastParse"),
		jsFunc(t, html, "stageTrackerMergedLastLoad"),
		jsFunc(t, html, "stageTrackerMergedLastSave"),
		jsFunc(t, html, "stageTrackerMergedInFlight"),
		jsFunc(t, html, "stageTrackerMergedCountDraw"),
		jsConstLine(t, html, "STAGE_TRACKER_POP_SHEET_QUERY"),
		jsConstLine(t, html, "_stageTrackerPopSheets"),
		jsFunc(t, html, "stageTrackerPopSheetPhone"),
		jsFunc(t, html, "stageTrackerPopSheet"),
		jsFunc(t, html, "stageTrackerPopSheetDraw"),
		jsFunc(t, html, "stageTrackerPopSheetOpen"),
		jsFunc(t, html, "stageTrackerMergedPopDraw"),
		jsFunc(t, html, "hamMergedToggle"),
		jsFunc(t, html, "stageTrackerCelebrateTick"),
		jsFunc(t, html, "stageTrackerCelebrateRowKey"),
		jsFunc(t, html, "stageTrackerCelebrateMerges"),
		jsFunc(t, html, "stageTrackerPinnedRows"),
		jsFunc(t, html, "stageTrackerScheduleRelease"),
		jsFunc(t, html, "stageTrackerRectInView"),
		jsFunc(t, html, "stageTrackerFlightTarget"),
		jsFunc(t, html, "celebrateRow"),
		jsFunc(t, html, "stageTrackerFlyGlyph"),
		jsFunc(t, html, "stageTrackerDetachedOrigin"),
		jsFunc(t, html, "celebrateDetached"),
		jsFunc(t, html, "stageTrackerMergeBannerNumber"),
		jsFunc(t, html, "stageTrackerMergeBannerRepo"),
		jsConstLine(t, html, "STAGE_TRACKER_REPO_TINTS"),
		jsFunc(t, html, "stageTrackerRepoTint"),
		jsFunc(t, html, "stageTrackerRepoShort"),
		jsFunc(t, html, "stageTrackerIsPrimary"),
		jsFunc(t, html, "stageTrackerRepoChipHtml"),
		jsFunc(t, html, "stageTrackerPrimaryRepo"),
		"var _stageTrackerFilter = { repo: '' };",
		jsFunc(t, html, "stageTrackerMergeBannerText"),
		jsFunc(t, html, "toastCountdownBar"),
		jsFunc(t, html, "toastCountdownCancel"),
		jsFunc(t, html, "stageTrackerMergeBanner"),
		jsFunc(t, html, "stageTrackerMergeBannerList"),
		jsFunc(t, html, "stageTrackerMergeBannerMatches"),
		jsFunc(t, html, "stageTrackerMergeBannerIsPhone"),
		jsFunc(t, html, "stageTrackerMergeBannerCap"),
		jsFunc(t, html, "stageTrackerMergeBannerLayout"),
		jsFunc(t, html, "stageTrackerMergeBannerDismiss"),
		jsFunc(t, html, "hamBannerOpenLink"),
		jsFunc(t, html, "hamBannerDismiss"),
		jsFunc(t, html, "hamBannerShowRow"),
		jsFunc(t, html, "stageTrackerEventLineInject"),
		jsFunc(t, html, "stageTrackerEventShownAt"),
		jsFunc(t, html, "stageTrackerEventHtml"),
		jsFunc(t, html, "stageTrackerNoteLineHtml"),
		jsFunc(t, html, "stageTrackerNoteOwnerEvent"),
		jsFunc(t, html, "stageTrackerCueAgeSync"),
		jsFunc(t, html, "stageTrackerAgoText"),
		jsFunc(t, html, "stageTrackerAfter"),
		jsFunc(t, html, "stageTrackerTransient"),
		jsConstLine(t, html, "STAGE_TRACKER_MERGE_SESSION_KEY"),
		jsConstLine(t, html, "STAGE_TRACKER_MERGE_SESSION_PR_KEY_RE"),
		"var _stageTrackerMergeSessionLoaded = false;",
		jsFunc(t, html, "stageTrackerReconcileMerges"),
		jsFunc(t, html, "stageTrackerNoteMerges"),
		stageTrackerMergingHoldOffJS,
		jsFunc(t, html, "stageTrackerPRKey"),
		jsFunc(t, html, "stageTrackerMergeState"),
		jsFunc(t, html, "stageTrackerCarryOpen"),
		jsFunc(t, html, "stageTrackerNewlyMerged"),
		jsConstLine(t, html, "STAGE_TRACKER_MERGE_EVENT_SKEW_MS"),
		"var _stageTrackerMergedSeenAt = 0;",
		jsFunc(t, html, "stageTrackerMergedAtOf"),
		jsFunc(t, html, "stageTrackerNewlyEnteredMerged"),
		jsFunc(t, html, "stageTrackerRowPRKeys"),
		jsFunc(t, html, "stageTrackerPRHosts"),
		jsFunc(t, html, "stageTrackerItemKey"),
		jsFunc(t, html, "stageTrackerVisibleRow"),
		jsFunc(t, html, "stageTrackerTestCelebration"),
		jsConstLine(t, html, "STAGE_TRACKER_CELEBRATE_TEST_KEY"),
	}, "\n")
}

// stageTrackerCelebrateFixture is the fake clock + DOM the celebration
// tests run against: timers advance with tick(ms); elements support the
// few selectors the module uses (`[a="v"]`, `[a~="v"][data-ham-key]`,
// `.cls`, `.ham-row[data-ham-key] .ham-seg.cap`).
const stageTrackerCelebrateFixture = `
const assert = require('assert');
// ---- fake clock + DOM ----
let clock = Date.parse('2026-10-28T16:30:00Z');
Date.now = () => clock;
let timers = [];
let timerSeq = 0;
global.setTimeout = (fn, ms) => { const id = ++timerSeq; timers.push({ id, at: clock + (ms || 0), fn }); return id; };
global.clearTimeout = id => { timers = timers.filter(x => x.id !== id); };
global.window = { innerWidth: 1280, innerHeight: 800 };
function tick(ms) { const until = clock + ms; while (true) { const due = timers.filter(x => x.at <= until).sort((a, b) => a.at - b.at)[0]; if (!due) break; timers = timers.filter(x => x !== due); clock = Math.max(clock, due.at); due.fn(); } clock = until; }
let idSeq = 0;
function el(tag, attrs) {
  const e = { tag, id: ++idSeq, className: '', textContent: '', title: '', innerHTML: '', children: [], attrs: Object.assign({}, attrs || {}), parentNode: null, style: { props: {}, setProperty(k, v) { this.props[k] = v; } }, _ev: {}, offsetWidth: 10,
    get dataset() { const d = {}; for (const k of Object.keys(e.attrs)) if (k.startsWith('data-')) d[k.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase())] = e.attrs[k]; return d; },
    classList: { add(c) { if (!e.className.split(' ').includes(c)) e.className = (e.className + ' ' + c).trim(); }, remove(c) { e.className = e.className.split(' ').filter(x => x && x !== c).join(' '); }, contains(c) { return e.className.split(' ').includes(c); } },
    appendChild(c) { if (c.parentNode) c.parentNode.children = c.parentNode.children.filter(x => x !== c); c.parentNode = e; e.children.push(c); return c; },
    insertBefore(c, ref) { c.parentNode = e; const i = ref ? e.children.indexOf(ref) : -1; if (i < 0) e.children.push(c); else e.children.splice(i, 0, c); return c; },
    replaceWith(n) { if (!e.parentNode) return; const p = e.parentNode; p.children.splice(p.children.indexOf(e), 1, n); n.parentNode = p; e.parentNode = null; },
    remove() { if (e.parentNode) e.parentNode.children = e.parentNode.children.filter(c => c !== e); e.parentNode = null; },
    getAttribute(k) { return k in e.attrs ? e.attrs[k] : null; }, setAttribute(k, v) { e.attrs[k] = String(v); }, removeAttribute(k) { delete e.attrs[k]; },
    addEventListener(n, fn) { e._ev[n] = fn; }, removeEventListener(n) { delete e._ev[n]; },
    getBoundingClientRect() { return e.rect || { left: 0, top: 0, width: 10, height: 10 }; },
    get outerHTML() { return '<div class="' + e.className + '"></div>'; },
    get firstChild() { return e.children[0] || null; },
    querySelector(sel) { return e.querySelectorAll(sel)[0] || null; },
    querySelectorAll(sel) { const out = []; const unesc = v => v.replace(/\\(.)/g, '$1'); const m = sel.match(/^\[([\w-]+)="(.*)"\]$/); const word = sel.match(/^\[([\w-]+)~="(.*)"\]\[data-ham-key\]$/); const cls = sel.match(/^\.([\w-]+)/); const capOfRow = sel === '.ham-row[data-ham-key] .ham-seg.cap'; const walk = n => { for (const c of n.children) { if (capOfRow) { if (c.classList.contains('cap') && c.closest('.ham-row') && c.closest('.ham-row').classList.contains('ham-row')) out.push(c); } else if (m && c.attrs[m[1]] === unesc(m[2])) out.push(c); else if (word && c.attrs['data-ham-key'] != null && String(c.attrs[word[1]] || '').split(' ').includes(unesc(word[2]))) out.push(c); else if (!m && !word && cls && c.classList.contains(cls[1]) && (!sel.includes('[data-at]') || c.attrs['data-at'] != null)) out.push(c); walk(c); } }; walk(e); return out; },
    closest(sel) { let n = e; while (n) { if (n.attrs && n.attrs['data-ham-key'] != null) return n; n = n.parentNode; } return null; },
    matches() { return false; }, contains(x) { return x === e || e.children.some(c => c.contains(x)); },
  };
  return e;
}
global.CSS = { escape: s => String(s).replace(/([^\w-])/g, '\\$1') };
const body = el('body'); const panel = el('div'); const chip = el('button', { id: 'activity-monitor-merged' }); const n = el('span'); n.classList.add('ham-merged-n'); n.textContent = '0'; chip.appendChild(n); const sub = el('span'); sub.classList.add('ham-merged-sub'); chip.appendChild(sub); chip.rect = { left: 500, top: 10, width: 60, height: 20 };
const pop = el('div', { id: 'activity-monitor-merged-pop' }); pop.hidden = true; const banners = el('div'); const live = el('span');
const byId = { 'activity-monitor-panel': panel, 'activity-monitor-merged': chip, 'activity-monitor-merged-pop': pop, 'merge-banners': banners, 'activity-monitor-merged-live': live };
global.document = { body, hidden: false, activeElement: null, getElementById(id) { return byId[id] || null; }, createElement(tag) { if (tag === 'template') { const tpl = el('template'); Object.defineProperty(tpl, 'innerHTML', { set(v) { const c = el('p'); c.classList.add('cue-event'); c.attrs['data-cue-key'] = (v.match(/data-cue-key="([^"]*)"/) || [])[1]; c.textContent = v.replace(/<[^>]+>/g, ''); const age = el('span'); age.classList.add('cue-event-age'); age.attrs['data-at'] = (v.match(/data-at="(\d+)"/) || [])[1]; c.appendChild(age); tpl.content = { firstElementChild: c }; } }); return tpl; } return el(tag); } };
const store = {}; global.localStorage = { getItem: k => (k in store ? store[k] : null), setItem(k, v) { store[k] = String(v); } };
const session = {}; global.sessionStorage = { getItem: k => (k in session ? session[k] : null), setItem(k, v) { session[k] = String(v); } };
let reduced = false; function stageTrackerReducedMotion() { return reduced; }
let soundOn = true; function stageTrackerSoundGate() { return soundOn; }
const zaps = []; function stageTrackerPlayZap(c) { zaps.push(c); }
const toasts = []; function showToast(msg, type) { toasts.push([type, msg]); }
let renders = 0; function renderStageTracker() { renders++; }
const srcs = new Map(); function stageTrackerRowSrcOf(node) { return srcs.get(node); }
let _stageTrackerEvents = {};
const STAGE_TRACKER_TERMINAL = 110;
var _stageTrackerPRHost = {}; var _stageTrackerPRTitle = {}; var _stageTrackerMergeState = null, _stageTrackerZapped = {}, _stageTrackerMerged = { server: null, local: {} }, _stageTrackerMergedShown = 0, _stageTrackerCelebrating = {}, _stageTrackerCelebratePending = {}, _stageTrackerFlights = 0, _stageTrackerReleaseTimer = 0;
let settingsClosed = 0; function closeStageTrackerSettings() { settingsClosed++; }
const odoText = e => e.getAttribute('data-odo-value');
const flights = () => body.children.filter(c => c.classList.contains('cue-flight'));
function row(key, prs) { const r = el('div', { 'data-ham-key': key }); r.classList.add('ham-row'); if (prs) r.attrs['data-ham-prs'] = prs; const strip = el('div'); strip.classList.add('ham-strip-row'); const cap = el('li'); cap.classList.add('ham-seg'); cap.classList.add('cap'); cap.rect = { left: 300, top: 400, width: 20, height: 20 }; strip.appendChild(cap); r.appendChild(strip); srcs.set(r, '<row ' + key + '>'); return r; }
const header = { key: '__header__', html: 'h' };
const items = (...nums) => ({ items: nums.map(x => ({ repo: 'o/r', kind: 'pr', number: x, stage: 50 })) });
const payloadMerged = (...nums) => ({ items: [], recently_merged: nums.map(x => ({ repo: 'o/r', number: x, merged_at: new Date(clock).toISOString() })) });

`

func TestStageTrackerCelebrateNode(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerCelebrateJS(t, html)+stageTrackerCelebrateFixture+`
// 1. A merge: pinned ≥ 2 s, glow, token to the counter, count ticks, zap on arrival, then released.
panel.appendChild(row('o/r/pr#1')); panel.appendChild(row('o/r/pr#2'));
stageTrackerNoteMerges(items(1, 2));
stageTrackerNoteMerges(payloadMerged(1));
assert.deepStrictEqual(zaps, [], 'with the celebration on the zap waits for the token to land');
let rows = stageTrackerPinnedRows(panel, [header, { key: 'o/r/pr#2', html: 'x' }], clock);
assert.deepStrictEqual(rows.map(r => r.key), ['__header__', 'o/r/pr#2', 'o/r/pr#1'], 'the merged row is pinned although the payload dropped it');
assert.strictEqual(rows[2].html, '<row o/r/pr#1>', 'replayed as the node it already has, so the reconcile keeps it');
assert.ok(rows[2].pinned);
tick(0);
const r1 = panel.children[0];
assert.ok(r1.classList.contains('cue-merged'), 'row glows: ' + r1.className);
assert.ok(r1.children.some(c => c.classList.contains('cue-event') && /merged #1/.test(c.textContent) && !/by hive/.test(c.textContent)), 'unknown merger is not attributed to hive');
assert.strictEqual(flights().length, 1, 'one glyph in flight'); assert.strictEqual(flights()[0].textContent, '🐝', 'the default glyph is the bee');
assert.strictEqual(flights()[0].style.props['--cue-dx'], (530 - 310) + 'px'); assert.strictEqual(flights()[0].style.props['--cue-dy'], (20 - 410) + 'px', 'the chip is in view: the flight ends on it');
assert.strictEqual(flights()[0].style.props['--cue-end-opacity'], '0.25');
assert.strictEqual(odoText(n), '0', 'the count waits for the glyph');
assert.strictEqual(banners.children.length, 1, 'a banner is up at once'); assert.ok(/#1<\/span> merged/.test(banners.children[0].innerHTML), banners.children[0].innerHTML); assert.ok(banners.children[0].innerHTML.includes('data-action="hamBannerShowRow" data-arg0="o/r/pr#1"'), 'show row link');
tick(STAGE_TRACKER_CELEBRATE_FLY_MS * 1.5 + 1);
assert.strictEqual(flights().length, 0, 'glyph gone'); assert.strictEqual(odoText(n), '1', 'count bumped'); assert.ok(chip.classList.contains('cue-tick'), 'pop'); assert.deepStrictEqual(zaps, [1], 'zap on arrival');
assert.ok(chip.title.startsWith('Merged: 1 all time\n1 today · 1 this week\no/r#1 · '), chip.title);
assert.strictEqual(odoText(sub), '1 today · 1 this week');
assert.strictEqual(live.textContent, 'Merged: 1 all time, 1 today · 1 this week', 'announced for screen readers');
rows = stageTrackerPinnedRows(panel, [header], clock);
assert.ok(rows.some(r => r.key === 'o/r/pr#1'), 'still pinned before 3.5 s (' + (clock) + ')');
tick(STAGE_TRACKER_CELEBRATE_PIN_MS);
assert.ok(renders >= 1, 'a release render was scheduled');
rows = stageTrackerPinnedRows(panel, [header], clock);
assert.ok(!rows.some(r => r.key === 'o/r/pr#1'), 'released after the pin window: the row takes its normal exit');

// 2. Several merges stagger 200 ms apart; the flight cap ticks the rest at once; sound off → no zap.
soundOn = false; chip.classList.remove('cue-tick'); zaps.length = 0;
for (const k of [3, 4, 5, 6, 7]) panel.appendChild(row('o/r/pr#' + k));
stageTrackerNoteMerges(items(3, 4, 5, 6, 7));
stageTrackerNoteMerges(payloadMerged(3, 4, 5, 6, 7));
tick(0); assert.strictEqual(flights().length, 1, 'first glyph at once');
tick(STAGE_TRACKER_CELEBRATE_STAGGER_MS); assert.strictEqual(flights().length, 2, 'second 200 ms later');
tick(STAGE_TRACKER_CELEBRATE_STAGGER_MS); assert.strictEqual(flights().length, 3);
tick(STAGE_TRACKER_CELEBRATE_STAGGER_MS); assert.strictEqual(flights().length, 3, 'capped at ' + STAGE_TRACKER_CELEBRATE_MAX_FLIGHTS + ' flights');
assert.strictEqual(odoText(n), '1', 'the capped ones wait for the glyphs in the air (issue 15568)');
assert.strictEqual(banners.children.length, STAGE_TRACKER_MERGE_BANNER_MAX, 'banners stack, oldest dropped past the cap');
tick(STAGE_TRACKER_CELEBRATE_FLY_MS * 1.5 + 1);
assert.strictEqual(flights().length, 0); assert.strictEqual(odoText(n), '6', 'one draw to the final value once the last glyph lands'); assert.deepStrictEqual(zaps, [], 'muted');
tick(STAGE_TRACKER_MERGE_BANNER_MS);
assert.strictEqual(banners.children.length, 0, 'banners leave on their own after ' + STAGE_TRACKER_MERGE_BANNER_MS + ' ms');

// 3. Reduced motion: the glyph fades in place, the count bumps on the fade's end and the row glows.
reduced = true; panel.appendChild(row('o/r/pr#8'));
stageTrackerNoteMerges(items(8)); stageTrackerNoteMerges(payloadMerged(8)); tick(0);
assert.strictEqual(flights().length, 1, 'a fading glyph'); assert.ok(flights()[0].classList.contains('cue-flight-fade')); assert.strictEqual(flights()[0].style.props['--cue-dy'], '0px', 'no travel');
tick(STAGE_TRACKER_CELEBRATE_FLY_MS * 1.5 + 1);
assert.strictEqual(flights().length, 0); assert.strictEqual(odoText(n), '7');
assert.ok(panel.querySelector('[data-ham-key="o/r/pr#8"]').classList.contains('cue-merged'));
reduced = false;

// 4. A merged PR not on the board still counts — and its bee flies from
// the toast (#15808): the count rolls when it lands, not before.
stageTrackerNoteMerges(items(9)); stageTrackerNoteMerges(payloadMerged(9)); tick(0);
assert.strictEqual(odoText(n), '7', 'held for the detached bee'); assert.strictEqual(flights().length, 1, 'a bee with no row');
tick(STAGE_TRACKER_CELEBRATE_FLY_MS * 1.5 + 1);
assert.strictEqual(odoText(n), '8'); assert.strictEqual(flights().length, 0);
assert.ok(banners.children.some(b => /#9<\/span> merged/.test(b.innerHTML) && !b.innerHTML.includes('hamBannerShowRow')), 'its banner has no "show row" (no row)');

// 5. Toggle off: immediate zap as before, no pin.
tick(STAGE_TRACKER_CELEBRATE_PIN_MS + 1000);
stageTrackerSetCelebrate(false); soundOn = true; zaps.length = 0; panel.appendChild(row('o/r/pr#10'));
stageTrackerNoteMerges(items(10)); stageTrackerNoteMerges(payloadMerged(10));
assert.deepStrictEqual(zaps, [1], 'zap at once');
assert.deepStrictEqual(stageTrackerPinnedRows(panel, [header], clock).map(r => r.key), ['__header__'], 'nothing pinned');
assert.strictEqual(odoText(n), '9', 'the counter still counts');
// celebrateRow is reusable on its own.
stageTrackerSetCelebrate(true);
const r11 = row('o/r/issue#11'); panel.appendChild(r11);
const out = celebrateRow(r11, { kind: 'closed-by-merge', number: 77 });
assert.deepStrictEqual(out, { flew: false }); assert.ok(r11.classList.contains('cue-merged'));
assert.ok(r11.children.some(c => c.classList.contains('cue-event') && /closed by merge of #77/.test(c.textContent)));
console.log('ok');
`)
}

// TestStageTrackerCelebrateNestedPRRow replays the payload shape hive's hive
// serves (captured 2026-10-28 from /api/stage-tracker): a PR nested under
// its issue is drawn inline on the issue row — no sub-row, no
// data-ham-sub-key — and on merge the payload drops both the PR and the
// issue while recently_merged lists the PR. The flight must leave from the
// issue row; before the fix only the counter popped.
func TestStageTrackerCelebrateNestedPRRow(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerCelebrateJS(t, html)+stageTrackerCelebrateFixture+`
const before = { items: [
  { repo: 'hivecommons/hive', number: 14816, kind: 'issue', stage: 85, linked_prs: [{ number: 14822, stage: 85, url: 'https://github.com/hivecommons/hive/pull/14822' }] },
  { repo: 'hivecommons/hive', number: 14822, kind: 'pr', stage: 85, nested_under: 14816 },
  { repo: 'hivecommons/hive', number: 15009, kind: 'issue', stage: 40, linked_prs: [{ number: 15017, stage: 60 }, { number: 15020, stage: 85 }] },
  { repo: 'hivecommons/hive', number: 15017, kind: 'pr', stage: 60, nested_under: 15009 },
  { repo: 'hivecommons/hive', number: 15020, kind: 'pr', stage: 85, nested_under: 15009 },
  { repo: 'hivecommons/docs', number: 500, kind: 'pr', stage: 70 },
], recently_merged: [{ repo: 'hivecommons/hive', number: 14992, merged_at: '2026-10-28T18:47:47Z' }], merged_24h: [{ repo: 'hivecommons/hive', number: 14992, merged_at: '2026-10-28T18:47:47Z' }],
  merged: { today: 1, total_7d: 1, total_30d: 1, all_time: 1, recent: [{ repo: 'hivecommons/hive', number: 14992, merged_at: '2026-10-28T18:47:47Z', merged_by: 'hive' }] } };
const after = { items: before.items.filter(it => it.number !== 14816 && it.number !== 14822), recently_merged: [{ repo: 'hivecommons/hive', number: 14822, merged_at: new Date(clock).toISOString() }].concat(before.recently_merged), merged_24h: [{ repo: 'hivecommons/hive', number: 14822, merged_at: new Date(clock).toISOString() }].concat(before.merged_24h),
  merged: { today: 2, total_7d: 2, total_30d: 2, all_time: 2, recent: [{ repo: 'hivecommons/hive', number: 14822, merged_at: new Date(clock).toISOString(), merged_by: 'hive' }].concat(before.merged.recent) } };

// The row stamps the PR keys it draws (the real renderer does this via stageTrackerRowPRKeys).
assert.strictEqual(stageTrackerRowPRKeys(before.items[0]), 'hivecommons/hive/pr#14822');
assert.strictEqual(stageTrackerRowPRKeys(before.items[2]), 'hivecommons/hive/pr#15017 hivecommons/hive/pr#15020');
assert.strictEqual(stageTrackerRowPRKeys(before.items[5]), 'hivecommons/docs/pr#500');
assert.deepStrictEqual(stageTrackerPRHosts(before), {
  'hivecommons/hive/pr#14822': 'hivecommons/hive/issue#14816',
  'hivecommons/hive/pr#15017': 'hivecommons/hive/issue#15009',
  'hivecommons/hive/pr#15020': 'hivecommons/hive/issue#15009',
  'hivecommons/docs/pr#500': 'hivecommons/docs/pr#500',
});

// Board as drawn: the issue rows (inline PR, no sub-row) and the standalone PR row.
panel.appendChild(row('hivecommons/hive/issue#14816', 'hivecommons/hive/pr#14822'));
panel.appendChild(row('hivecommons/hive/issue#15009', 'hivecommons/hive/pr#15017 hivecommons/hive/pr#15020'));
panel.appendChild(row('hivecommons/docs/pr#500', 'hivecommons/docs/pr#500'));
stageTrackerNoteMerges(before);
assert.strictEqual(odoText(n), '1', 'hydrated from the server ledger, no flourish');
assert.strictEqual(stageTrackerCelebrateRowKey('hivecommons/hive/pr#14822', panel), 'hivecommons/hive/issue#14816', 'inline PR resolves to its issue row');
assert.strictEqual(stageTrackerCelebrateRowKey('hivecommons/hive/pr#15020', panel), 'hivecommons/hive/issue#15009');
assert.strictEqual(stageTrackerCelebrateRowKey('hivecommons/docs/pr#500', panel), 'hivecommons/docs/pr#500');

// The merge: the issue row is pinned and celebrated, a token flies, the count ticks on landing.
stageTrackerNoteMerges(after);
assert.deepStrictEqual(Object.keys(_stageTrackerCelebrating), ['hivecommons/hive/issue#14816'], 'the issue row is the celebrating row');
let rows = stageTrackerPinnedRows(panel, [{ key: '__header__', html: 'h' }, { key: 'hivecommons/hive/issue#15009', html: 'x' }, { key: 'hivecommons/docs/pr#500', html: 'y' }], clock);
assert.ok(rows.some(r => r.key === 'hivecommons/hive/issue#14816' && r.pinned), 'the dropped issue row is pinned');
assert.strictEqual(odoText(n), '1', 'the server already counts it: held back until the glyph lands');
tick(0);
const issueRow = panel.children[0];
assert.ok(issueRow.classList.contains('cue-merged'), 'issue row glows: ' + issueRow.className);
assert.ok(issueRow.children.some(c => c.classList.contains('cue-event') && /merged #14822/.test(c.textContent) && !/by hive/.test(c.textContent)), 'event line names the merged PR without inventing its merger');
assert.strictEqual(flights().length, 1, 'a glyph is in flight');
tick(STAGE_TRACKER_CELEBRATE_FLY_MS * 1.5 + 1);
assert.strictEqual(flights().length, 0); assert.strictEqual(odoText(n), '2', 'count bumped on landing'); assert.deepStrictEqual(zaps, [1]);

// Host memory: a PR whose row left the DOM between renders (no stamp to find) still resolves through the last payload.
panel.children.length = 0;
panel.appendChild(row('hivecommons/hive/issue#15009'));
assert.strictEqual(stageTrackerCelebrateRowKey('hivecommons/hive/pr#15017', panel), 'hivecommons/hive/issue#15009', 'resolved via nested_under from the last payload');
assert.strictEqual(stageTrackerCelebrateRowKey('hivecommons/hive/pr#99999', panel), '', 'unknown PR: counter only');

// ⚙ → Merges → Test celebration: one flight from the first row in view, pop + zap, the count unchanged.
zaps.length = 0; chip.classList.remove('cue-tick');
const r = stageTrackerTestCelebration();
assert.deepStrictEqual(r, { flew: true, lands: true, faded: false }, JSON.stringify(toasts));
assert.strictEqual(flights().length, 1, 'test glyph in flight');
tick(STAGE_TRACKER_CELEBRATE_FLY_MS * 1.5 + 1);
assert.strictEqual(odoText(n), '2', 'the test does not count'); assert.ok(chip.classList.contains('cue-tick'), 'but pops'); assert.deepStrictEqual(zaps, [1], 'and zaps');
assert.ok(!panel.children[0].children.some(c => c.classList.contains('cue-event')), 'no event line is written for a test');
tick(STAGE_TRACKER_CELEBRATE_PIN_MS + 1);
assert.ok(!panel.children[0].classList.contains('cue-merged'), 'test glow clears');
panel.children.length = 0;
assert.deepStrictEqual(stageTrackerTestCelebration(), { flew: false });
assert.ok(toasts.some(x => x[0] === 'warning' && /No row to celebrate on/.test(x[1])), JSON.stringify(toasts));
`)
}

// TestStageTrackerMergedChipHydrates: the chip shows the server's ledger
// number on the first render (no flourish), never goes backwards within a
// tab, holds a merge whose glyph is in flight back by one when the server
// already counts it, and the popover lists the recent merges.
func TestStageTrackerMergedChipHydrates(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerCelebrateJS(t, html)+stageTrackerCelebrateFixture+`
const merged = (allTime, recent, extra) => Object.assign({ today: 4, total_7d: 9, total_30d: 20, all_time: allTime, tz: 'UTC', day_start: new Date(stageTrackerLocalMidnight(clock)).toISOString(), recent }, extra || {});
const rec = (num, by, title) => ({ repo: 'o/r', number: num, title: title || ('fix ' + num), url: 'https://github.com/o/r/pull/' + num, merged_at: new Date(clock - 60000).toISOString(), merged_by: by || 'hive', lane: 'hive' });
// First render: the server number, no pop, no zap.
panel.appendChild(row('o/r/pr#1'));
stageTrackerNoteMerges({ items: [{ repo: 'o/r', kind: 'pr', number: 1, stage: 50, title: 'feat: one' }], merged: merged(33, [rec(31, 'clubanderson'), rec(30)]) });
assert.strictEqual(odoText(n), '33', 'hydrated from the server on first render');
assert.strictEqual(odoText(sub), '4 today · 9 this week');
assert.ok(!chip.classList.contains('cue-tick'), 'no pop on hydration'); assert.deepStrictEqual(zaps, []);
assert.ok(chip.title.startsWith('Merged: 33 all time\n4 today · 9 this week (UTC)\no/r#31 fix 31 · '), chip.title);
// Popover: click opens it with the recent list.
assert.strictEqual(hamMergedToggle(), true); assert.strictEqual(pop.hidden, false); assert.strictEqual(chip.attrs['aria-expanded'], 'true');
assert.ok(pop.innerHTML.includes('<span>Recent merges</span>'), pop.innerHTML);
assert.ok(pop.innerHTML.includes('href="https://github.com/o/r/pull/31"') && pop.innerHTML.includes('>fix 31<') && pop.innerHTML.includes('by @clubanderson') && pop.innerHTML.includes('by hive'), pop.innerHTML);
assert.ok(pop.innerHTML.includes('33 all time'), pop.innerHTML);
assert.strictEqual(hamMergedToggle(), false); assert.strictEqual(pop.hidden, true); assert.strictEqual(chip.attrs['aria-expanded'], 'false');
// A lower server number later (a roll before the ledger caught up) does not pull the chip down.
stageTrackerNoteMerges({ items: [{ repo: 'o/r', kind: 'pr', number: 1, stage: 50, title: 'feat: one' }], merged: merged(30, [rec(30)]) });
assert.strictEqual(odoText(n), '33', 'never backwards');
// The server already counts the merge (webhook beat the poll; the ledger's recent list is what settles it): the chip holds back by one until the glyph lands.
stageTrackerNoteMerges({ items: [], merged: merged(34, [rec(1, 'hive', 'feat: one'), rec(31, 'clubanderson'), rec(30)]) });
assert.strictEqual(odoText(n), '33', 'held back while the glyph flies');
tick(0); assert.strictEqual(flights().length, 1);
assert.ok(banners.children[0].innerHTML.includes('feat: one (hive, by hive) · merged '), 'the banner carries the ledger title and merger: ' + banners.children[0].innerHTML);
// The time is the ledger's merged_at, not the poll that noticed it, and rides the head line.
assert.ok(banners.children[0].innerHTML.includes('<time class="merge-banner-when" datetime="' + new Date(clock - 60000).toISOString() + '">· '), 'the head carries when it merged: ' + banners.children[0].innerHTML);
assert.ok(banners.children[0].innerHTML.includes('href="https://github.com/o/r/pull/1"'), 'and the link');
assert.ok(banners.children[0].innerHTML.includes('<span class="merge-banner-num">#1</span> merged'), 'the head carries the number although esc drops non-strings: ' + banners.children[0].innerHTML);
// The number may live only in a nested pr record or the GitHub URL (an issue-headed ledger row): the head still reads "#15122 merged", never a bare "#".
for (const b of [{ key: 'o/r/pr#15122', repo: 'o/r', pr: { number: 15122 }, at: 0 }, { key: '', repo: 'o/r', url: 'https://github.com/o/r/pull/15122', at: 0 }, { key: 'o/r/pr#15122', repo: 'o/r', number: '', at: 0 }]) {
  assert.strictEqual(stageTrackerMergeBannerText(b, 0).head, '#15122 merged', JSON.stringify(b));
  const be = stageTrackerMergeBanner(b);
  assert.ok(be.innerHTML.includes('<span class="merge-banner-num">#15122</span> merged'), be.innerHTML);
  assert.ok(be.innerHTML.includes('href="https://github.com/o/r/pull/15122"'), 'links the same PR: ' + be.innerHTML);
  be.remove();
}
assert.strictEqual(stageTrackerMergeBannerText({ repo: 'o/r', at: 0 }, 0).head, 'merged', 'no number anywhere: no bare "#"');
assert.ok(!stageTrackerMergeBanner({ repo: 'o/r', at: 0 }).innerHTML.includes('>#<'), 'never a bare "#"'); banners.children[banners.children.length - 1].remove();
tick(STAGE_TRACKER_CELEBRATE_FLY_MS * 1.5 + 1);
assert.strictEqual(odoText(n), '34', 'bumps on landing'); assert.ok(chip.classList.contains('cue-tick'));
stageTrackerNoteMerges({ items: [], merged: merged(34, [rec(1, 'hive', 'feat: one'), rec(31, 'clubanderson'), rec(30)]) });
assert.strictEqual(odoText(n), '34', 'steady once the server lists it');
// A merge the server has not recorded yet still counts in this tab, and reconciles when it arrives.
panel.appendChild(row('o/r/pr#2'));
stageTrackerNoteMerges({ items: [{ repo: 'o/r', kind: 'pr', number: 2, stage: 50, title: 'fix: two' }], merged: merged(34, [rec(1), rec(31), rec(30)]) });
stageTrackerNoteMerges({ items: [], recently_merged: [{ repo: 'o/r', number: 2 }], merged: merged(34, [rec(1), rec(31), rec(30)]) });
tick(0);
assert.ok(banners.children[banners.children.length - 1].innerHTML.includes('href="https://github.com/o/r/pull/2"'), 'a banner the ledger has not enriched yet still links to the PR: ' + banners.children[banners.children.length - 1].innerHTML);
tick(STAGE_TRACKER_CELEBRATE_FLY_MS * 1.5 + 1);
assert.strictEqual(odoText(n), '35', 'local merge on top of the server number');
assert.strictEqual(odoText(sub), '5 today · 10 this week');
stageTrackerNoteMerges({ items: [], merged: merged(35, [rec(2), rec(1), rec(31), rec(30)], { today: 5, total_7d: 10 }) });
assert.strictEqual(odoText(n), '35', 'no double count when the server catches up');
assert.strictEqual(odoText(sub), '5 today · 10 this week');
// "Show row" from a banner scrolls to the row while it is on the board, and says so once it has gone.
const r2 = panel.querySelector('[data-ham-key="o/r/pr#2"]'); let scrolled = 0; r2.scrollIntoView = () => { scrolled++; };
assert.strictEqual(hamBannerShowRow('o/r/pr#2'), true); assert.strictEqual(scrolled, 1); assert.ok(r2.classList.contains('cue-merged'));
r2.remove();
assert.strictEqual(hamBannerShowRow('o/r/pr#2'), false); assert.ok(toasts.some(x => /left the board/.test(x[1]))); assert.strictEqual(pop.hidden, false, 'the list opens instead');
// Dismiss: the × removes its banner.
const before = banners.children.length; assert.ok(before > 0);
const closeBtn = el('button'); banners.children[0].appendChild(closeBtn); closeBtn.closest = () => banners.children[0];
hamBannerDismiss(closeBtn); tick(180 * 1.5 + 1);
assert.strictEqual(banners.children.length, before - 1, 'dismissed');
// The banner body is itself the dismiss target (a tap on a phone); the title
// and its "(lane, by)" tail are separate spans so the phone CSS can stack
// them, while the full line, time included, still rides the title attribute.
while (banners.children.length) banners.children[0].remove();
const split = stageTrackerMergeBanner({ key: 'o/r/pr#40', repo: 'o/r', number: 40, title: 'fix: forty', merged_by: 'clubanderson', lane: 'review', at: 0 });
assert.strictEqual(split.attrs['data-action'], 'hamBannerDismiss'); assert.strictEqual(split.attrs['data-arg-types'], 't');
assert.ok(split.innerHTML.includes('<span class="merge-banner-title">fix: forty</span> <span class="merge-banner-meta">(review, by @clubanderson)</span>'), split.innerHTML);
assert.ok(split.innerHTML.includes('title="fix: forty (review, by @clubanderson) · merged '), split.innerHTML);
assert.ok(split.innerHTML.includes('data-action="hamBannerOpenLink" data-stop="1">Open on GitHub ↗</a>'), 'the link stops the tap from also dismissing: ' + split.innerHTML);
split.remove();
// Phone (≤480px): only the newest STAGE_TRACKER_MERGE_BANNER_PHONE_MAX banners
// show; the older ones hide behind a "+N more" pill that opens the Merged
// list, and the pill tracks dismissals. A desktop never hides or shows a pill.
window.matchMedia = q => ({ matches: q === STAGE_TRACKER_MERGE_BANNER_PHONE_QUERY });
const phone = []; for (let i = 0; i < STAGE_TRACKER_MERGE_BANNER_MAX; i++) phone.push(stageTrackerMergeBanner({ key: 'o/r/pr#5' + i, repo: 'o/r', number: 50 + i, at: 0 }));
const shown = () => phone.filter(b => b.parentNode && !('hidden' in b.attrs)); const hid = () => phone.filter(b => b.parentNode && 'hidden' in b.attrs);
assert.strictEqual(shown().length, STAGE_TRACKER_MERGE_BANNER_PHONE_MAX, 'phone shows the newest three'); assert.strictEqual(hid().length, STAGE_TRACKER_MERGE_BANNER_MAX - STAGE_TRACKER_MERGE_BANNER_PHONE_MAX);
assert.deepStrictEqual(hid().map(b => phone.indexOf(b)), [0, 1], 'the oldest are the hidden ones');
let more = banners.querySelector('.merge-banner-more'); assert.ok(more, 'a +N more pill'); assert.strictEqual(more.textContent, '+2 more'); assert.strictEqual(more.attrs['data-action'], 'hamMergedOpen');
assert.strictEqual(banners.children[0], more, 'the pill leads the stack'); assert.strictEqual(stageTrackerMergeBannerList(banners).length, STAGE_TRACKER_MERGE_BANNER_MAX, 'the pill is not counted as a banner');
stageTrackerMergeBannerDismiss(phone[4]); tick(180 * 1.5 + 1);
assert.strictEqual(shown().length, STAGE_TRACKER_MERGE_BANNER_PHONE_MAX, 'a dismissal reveals the next oldest'); assert.strictEqual(banners.querySelector('.merge-banner-more').textContent, '+1 more');
stageTrackerMergeBannerDismiss(phone[3]); tick(180 * 1.5 + 1);
assert.strictEqual(hid().length, 0); assert.strictEqual(banners.querySelector('.merge-banner-more'), null, 'no pill once everything fits');
// Landscape phone: one banner at a time, the rest behind the pill.
window.matchMedia = q => ({ matches: q === STAGE_TRACKER_MERGE_BANNER_LANDSCAPE_QUERY });
stageTrackerMergeBannerLayout(banners);
assert.strictEqual(shown().length, STAGE_TRACKER_MERGE_BANNER_LANDSCAPE_MAX, 'a landscape phone shows one banner'); assert.strictEqual(banners.querySelector('.merge-banner-more').textContent, '+2 more');
delete window.matchMedia;
stageTrackerMergeBannerLayout(banners); assert.strictEqual(hid().length, 0, 'a desktop hides nothing');
console.log('ok');
`)
}

// TestStageTrackerOdometerNode: the chip's numbers are a drum at rest —
// one .ham-odo-col wheel per digit, a .ham-odo-static plate per run of
// other characters — and roll like a mileage odometer when they rise:
// only the wheels that change carry ham-odo-roll and a strip of the
// digits they pass; the rest keep one cell. The first draw, a fall (today
// → 0 at midnight), reduced motion and text whose words changed draw the
// drum at rest. The value is on data-odo-value and aria-label (the drum's
// cells are aria-hidden), so a screen reader and a redraw read one number.
func TestStageTrackerOdometerNode(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerCelebrateJS(t, html)+stageTrackerCelebrateFixture+`
// The plan: only the digits that rose roll; the first changed wheel rolls
// its own distance, every wheel right of it — and the rightmost wheel
// always — spins a full turn first (hivecommons/hive#15398: a one-cell
// nudge was invisible); carries wrap past 9, a new leading digit comes in
// from a blank; unchanged digits, falls and held numbers are still wheels
// (one cell) so the drum never loses a cell mid-roll; foreign text sits.
const turn = (from, to) => { const out = [from]; let d = Number(from); do { d = (d + 1) % 10; out.push(String(d)); } while (d !== Number(to) || out.length <= STAGE_TRACKER_ODOMETER_TURN); return out; };
const still = d => ({ steps: [d] });
assert.deepStrictEqual(turn('7', '8'), ['7', '8', '9', '0', '1', '2', '3', '4', '5', '6', '7', '8'], 'a +1 on the last wheel is a full turn and one');
assert.deepStrictEqual(stageTrackerOdometerPlan('9127', '9128'), [still('9'), still('1'), still('2'), { steps: turn('7', '8') }]);
assert.deepStrictEqual(stageTrackerOdometerPlan('199', '200'), [{ steps: ['1', '2'] }, { steps: turn('9', '0') }, { steps: turn('9', '0') }], 'a carry: the first wheel steps once, the zeros whirr past');
assert.deepStrictEqual(stageTrackerOdometerPlan('9471', '9481'), [still('9'), still('4'), { steps: ['7', '8'] }, { steps: turn('1', '1') }], 'an unchanged wheel right of the change still spins round once');
assert.deepStrictEqual(stageTrackerOdometerPlan('7', '12'), [{ steps: [' ', '1'] }, { steps: turn('7', '2') }], 'a grown number rolls its new column in from a blank');
assert.deepStrictEqual(stageTrackerOdometerPlan('201 today · 730 this week', '0 today · 731 this week'), [still('0'), { text: ' today · ' }, still('7'), still('3'), { steps: turn('0', '1') }, { text: ' this week' }], 'the day rollover sets today and rolls the week');
assert.strictEqual(stageTrackerOdometerPlan('5', '5'), null, 'no change, no roll');
assert.strictEqual(stageTrackerOdometerPlan('5', '4'), null, 'a fall never rolls');
assert.strictEqual(stageTrackerOdometerPlan('1 today', '2 this week'), null, 'different words: no roll');
assert.strictEqual(stageTrackerOdometerPlan(null, '9'), null);
assert.deepStrictEqual(stageTrackerOdometerRest('9539'), [still('9'), still('5'), still('3'), still('9')], 'at rest: a wheel per digit, no thousands separator');
assert.deepStrictEqual(stageTrackerOdometerRest('108 today · 934 this week'), [still('1'), still('0'), still('8'), { text: ' today · ' }, still('9'), still('3'), still('4'), { text: ' this week' }]);
// The setter: the first write draws the drum at rest — N cells for N
// digits, every strip one cell, nothing rolling; a rise marks only the
// changed wheels ham-odo-roll with the digits they pass, and after
// STAGE_TRACKER_ODOMETER_MS the drum is at rest on the new value.
const drum = e => e.children[0];
const cols = e => drum(e).children.filter(c => c.classList.contains('ham-odo-col'));
const rolling = e => cols(e).filter(c => c.classList.contains('ham-odo-roll'));
const shown = e => cols(e).map(c => c.children[0].children.map(d => d.textContent).join(''));
const odo = el('span'); odo.textContent = '0';
assert.strictEqual(stageTrackerOdometerSet(odo, 9127), false, 'first draw: no roll');
assert.strictEqual(odoText(odo), '9127'); assert.strictEqual(odo.getAttribute('aria-label'), '9127'); assert.strictEqual(odo.getAttribute('role'), 'img');
assert.strictEqual(odo.textContent, '', 'the placeholder text is gone: the drum is the content');
assert.strictEqual(odo.children.length, 1); assert.strictEqual(drum(odo).className, 'ham-odo'); assert.strictEqual(drum(odo).getAttribute('aria-hidden'), 'true');
assert.strictEqual(cols(odo).length, 4, 'four digits, four drum cells'); assert.deepStrictEqual(shown(odo), ['9', '1', '2', '7']); assert.strictEqual(rolling(odo).length, 0, 'nothing rolls at rest');
assert.deepStrictEqual(cols(odo).map(c => c.children[0].style.props['--odo-shift']), ['0.000%', '0.000%', '0.000%', '0.000%']);
assert.strictEqual(stageTrackerOdometerSet(odo, 9127), false, 'same value: nothing');
assert.strictEqual(stageTrackerOdometerSet(odo, 9128), true, 'a rise rolls');
assert.strictEqual(odoText(odo), '9128', 'the value is final at once'); assert.strictEqual(odo.getAttribute('aria-label'), '9128');
assert.ok(odo.classList.contains('ham-odo-rolling'));
assert.strictEqual(odo.children.length, 1, 'one drum, rebuilt in place'); assert.strictEqual(drum(odo).className, 'ham-odo ham-odo-run');
assert.strictEqual(cols(odo).length, 4, 'still four cells mid-roll');
assert.deepStrictEqual(cols(odo).map(c => c.classList.contains('ham-odo-roll')), [false, false, false, true], 'only the changed wheel rolls');
const strip = rolling(odo)[0].children[0];
assert.deepStrictEqual(strip.children.map(c => c.textContent), turn('7', '8')); assert.strictEqual(strip.style.props['--odo-shift'], (-(turn('7', '8').length - 1) * 100 / turn('7', '8').length).toFixed(3) + '%');
assert.strictEqual(drum(odo).style.props['--odo-ms'], STAGE_TRACKER_ODOMETER_MS + 'ms');
tick(STAGE_TRACKER_ODOMETER_MS + 100);
assert.ok(!odo.classList.contains('ham-odo-rolling')); assert.strictEqual(drum(odo).className, 'ham-odo', 'the run is over');
assert.deepStrictEqual(shown(odo), ['9', '1', '2', '8'], 'settled: one cell per wheel on the new value'); assert.strictEqual(rolling(odo).length, 0);
// A second rise mid-roll restarts from the last value written.
stageTrackerOdometerSet(odo, 9129); assert.strictEqual(rolling(odo).length, 1);
stageTrackerOdometerSet(odo, 9131); assert.strictEqual(odo.children.length, 1, 'one drum at a time');
assert.deepStrictEqual(cols(odo).map(c => c.classList.contains('ham-odo-roll')), [false, false, true, true], 'the tens and the units roll');
assert.deepStrictEqual(cols(odo)[2].children[0].children.map(c => c.textContent), ['2', '3'], 'tens: 2 → 3');
assert.deepStrictEqual(cols(odo)[3].children[0].children.map(c => c.textContent), turn('9', '1'), 'units: from the 9 last written');
tick(STAGE_TRACKER_ODOMETER_MS + 100); assert.deepStrictEqual(shown(odo), ['9', '1', '3', '1']);
assert.strictEqual(stageTrackerOdometerSet(odo, 3), false, 'a fall just sets'); assert.strictEqual(odoText(odo), '3'); assert.deepStrictEqual(shown(odo), ['3']); assert.strictEqual(rolling(odo).length, 0);
reduced = true;
assert.strictEqual(stageTrackerOdometerSet(odo, 4), false, 'reduced motion: no roll'); assert.strictEqual(odoText(odo), '4'); assert.deepStrictEqual(shown(odo), ['4']); assert.strictEqual(rolling(odo).length, 0);
reduced = false;
// The day/week line: the same columns, words as static plates, and a
// shorter roll — the duration is the caller's.
const odo2 = el('span'); stageTrackerOdometerSet(odo2, '1 today');
assert.deepStrictEqual(drum(odo2).children.map(c => c.className), ['ham-odo-col', 'ham-odo-static']); assert.strictEqual(drum(odo2).children[1].textContent, ' today');
stageTrackerOdometerSet(odo2, '2 today', STAGE_TRACKER_ODOMETER_SUB_MS);
assert.strictEqual(drum(odo2).style.props['--odo-ms'], STAGE_TRACKER_ODOMETER_SUB_MS + 'ms'); assert.strictEqual(rolling(odo2).length, 1); tick(STAGE_TRACKER_ODOMETER_SUB_MS + 100); assert.strictEqual(rolling(odo2).length, 0);
// The session seed: an unwritten element takes the value it showed last
// time only when the new value would roll from it, and draws it at rest.
const odo3 = el('span');
assert.strictEqual(stageTrackerOdometerSeed(odo3, '9471', 9472), true); assert.strictEqual(odoText(odo3), '9471'); assert.deepStrictEqual(shown(odo3), ['9', '4', '7', '1']);
assert.strictEqual(stageTrackerOdometerSet(odo3, 9472), true, 'the first real write rolls up from the seed');
assert.strictEqual(stageTrackerOdometerSeed(odo3, '1', 2), false, 'a written element is never re-seeded');
const odo4 = el('span');
assert.strictEqual(stageTrackerOdometerSeed(odo4, '9480', 9472), false, 'a seed ahead of the value is dropped'); assert.strictEqual(odoText(odo4), null);
assert.strictEqual(stageTrackerOdometerSeed(odo4, null, 9472), false, 'no seed');
assert.deepStrictEqual(stageTrackerMergedLastParse('{"n":"9471","sub":"73 today · 886 this week"}'), { n: '9471', sub: '73 today · 886 this week' });
assert.strictEqual(stageTrackerMergedLastParse('{"n":"x"}'), null); assert.strictEqual(stageTrackerMergedLastParse('nope'), null); assert.strictEqual(stageTrackerMergedLastParse(''), null);
// Through the chip: the landing rolls both numbers; a redraw with the same
// values does not restart the roll.
panel.appendChild(row('o/r/pr#1'));
stageTrackerNoteMerges(items(1)); stageTrackerNoteMerges(payloadMerged(1)); tick(0);
stageTrackerMergedCountDraw(false);
assert.strictEqual(odoText(n), '0', 'holds back while the glyph flies'); assert.strictEqual(cols(n).length, 1, 'the first draw is a drum at rest'); assert.strictEqual(rolling(n).length, 0, 'and does not roll');
tick(STAGE_TRACKER_CELEBRATE_FLY_MS * 1.5 + 1);
assert.strictEqual(odoText(n), '1'); assert.strictEqual(rolling(n).length, 1, 'the landing rolls the total'); assert.strictEqual(odoText(sub), '1 today · 1 this week'); assert.strictEqual(rolling(sub).length, 2, 'and the day/week line');
stageTrackerMergedCountDraw(false);
assert.strictEqual(rolling(n).length, 1, 'a redraw mid-roll keeps the roll');
tick(STAGE_TRACKER_ODOMETER_MS + 100);
assert.strictEqual(rolling(n).length, 0); assert.strictEqual(rolling(sub).length, 0); assert.deepStrictEqual(shown(n), ['1']);
assert.deepStrictEqual(stageTrackerMergedLastParse(session[STAGE_TRACKER_MERGED_LAST_KEY]), { n: '1', sub: '1 today · 1 this week' }, 'the values shown are remembered for the next load');
// A fresh page (new chip, remembered values behind the server's) sets the
// drum to the server's numbers instead of rolling up from them: the merge
// that raised them happened while this tab was not looking, and a page-load
// spin read as a merge (operator, 2026-12-19).
session[STAGE_TRACKER_MERGED_LAST_KEY] = JSON.stringify({ n: '0', sub: '0 today · 0 this week' });
const chip2 = el('button', { id: 'activity-monitor-merged' }); const n2 = el('span'); n2.classList.add('ham-merged-n'); const sub2 = el('span'); sub2.classList.add('ham-merged-sub'); chip2.appendChild(n2); chip2.appendChild(sub2);
chip.remove(); body.appendChild(chip2); byId['activity-monitor-merged'] = chip2; stageTrackerMergedChip.node = null;
stageTrackerMergedCountDraw(false);
assert.strictEqual(odoText(n2), '1'); assert.strictEqual(rolling(n2).length, 0, 'a page load never rolls'); assert.strictEqual(rolling(sub2).length, 0);
tick(STAGE_TRACKER_ODOMETER_MS + 100); assert.strictEqual(rolling(n2).length, 0);
`)
}

// TestStageTrackerOdometerAfterBeeNode (hivecommons/hive issue 15568): the
// drum rolls after the bee lands, never under it. While a glyph is in the
// air neither the total nor the day/week line moves — not for the payload
// that brought the merge (its today/week already rose), not for a later
// poll whose all_time the server raised, not for a merge over the flight
// cap. The glyph's animationend (or stageTrackerAfter's timer) draws once,
// to the final values, and zaps; several merges in one flight are one
// roll after the last landing. Reduced motion lands instantly; the first
// render sets the drum directly.
func TestStageTrackerOdometerAfterBeeNode(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerCelebrateJS(t, html)+stageTrackerCelebrateFixture+`
const drum = e => e.children[0];
const cols = e => drum(e).children.filter(c => c.classList.contains('ham-odo-col'));
const rolling = e => cols(e).filter(c => c.classList.contains('ham-odo-roll'));
const srv = (all, today, week, ...recent) => ({ all_time: all, today, total_7d: week, total_30d: week, recent: recent.map(x => ({ repo: 'o/r', number: x, merged_at: new Date(clock).toISOString() })) });
// First render: the server's numbers, drawn at rest — no bee, no roll.
// The ledger's recent list (#2) is seeded here too: a page load reads the
// merged set once, and a later poll that merely repeats it is not a merge.
stageTrackerNoteMerges({ items: [{ repo: 'o/r', kind: 'pr', number: 1, stage: 50 }], merged: srv(9127, 3, 40, 2) });
assert.strictEqual(odoText(n), '9127'); assert.strictEqual(rolling(n).length, 0, 'first draw: set directly'); assert.strictEqual(odoText(sub), '3 today · 40 this week'); assert.strictEqual(rolling(sub).length, 0);
// #1 merges; the same payload carries the server's raised numbers.
panel.appendChild(row('o/r/pr#1'));
stageTrackerNoteMerges({ items: [], recently_merged: [{ repo: 'o/r', number: 1, merged_at: new Date(clock).toISOString() }], merged: srv(9128, 4, 41, 1) });
tick(0);
assert.strictEqual(flights().length, 1, 'the bee is in the air');
assert.strictEqual(odoText(n), '9127', 'the total waits for it'); assert.strictEqual(rolling(n).length, 0);
assert.strictEqual(odoText(sub), '3 today · 40 this week', 'so does the day/week line (it used to roll here)'); assert.strictEqual(rolling(sub).length, 0);
assert.deepStrictEqual(zaps, []);
// A poll mid-flight: the server's total rose with no merge event behind it
// (a ledger seed or a merge outside the list — a new ident here would be a
// merge event now and would celebrate). Still nothing moves.
tick(STAGE_TRACKER_CELEBRATE_FLY_MS / 2);
stageTrackerNoteMerges({ items: [], merged: srv(9129, 5, 42, 1) });
assert.strictEqual(odoText(n), '9127', 'a raised server total does not roll under the bee'); assert.strictEqual(rolling(n).length, 0); assert.strictEqual(rolling(sub).length, 0);
assert.ok(chip.title.startsWith('Merged: 9128 all time'), 'the tooltip may already know: ' + chip.title);
// The bee lands (animationend): one roll, to the final numbers, and the zap.
flights()[0]._ev.animationend();
assert.strictEqual(flights().length, 0);
assert.strictEqual(odoText(n), '9129', 'the landing draws the final total'); assert.strictEqual(rolling(n).length, 1, 'and rolls it — one roll 7 → 9, not two queued');
assert.deepStrictEqual(cols(n)[3].children[0].children.slice(0, 3).map(c => c.textContent), ['7', '8', '9']);
assert.strictEqual(odoText(sub), '5 today · 42 this week'); assert.strictEqual(rolling(sub).length, 2);
assert.deepStrictEqual(zaps, [1], 'zap with the roll'); assert.ok(chip.classList.contains('cue-tick'), 'pop with the roll');
assert.strictEqual(drum(n).style.props['--odo-ms'], STAGE_TRACKER_ODOMETER_MS + 'ms', 'the roll itself is unchanged');
tick(STAGE_TRACKER_ODOMETER_MS + 100); assert.strictEqual(rolling(n).length, 0);
// Two merges in one flight: the first landing is folded into the second — one roll, one zap.
zaps.length = 0; chip.classList.remove('cue-tick');
panel.appendChild(row('o/r/pr#3')); panel.appendChild(row('o/r/pr#4'));
stageTrackerNoteMerges({ items: [{ repo: 'o/r', kind: 'pr', number: 3, stage: 50 }, { repo: 'o/r', kind: 'pr', number: 4, stage: 50 }], merged: srv(9129, 5, 42, 1, 2) });
stageTrackerNoteMerges({ items: [], recently_merged: [3, 4].map(x => ({ repo: 'o/r', number: x, merged_at: new Date(clock).toISOString() })), merged: srv(9131, 7, 44, 1, 2, 3, 4) });
tick(STAGE_TRACKER_CELEBRATE_STAGGER_MS);
assert.strictEqual(flights().length, 2);
flights()[0]._ev.animationend();
assert.strictEqual(flights().length, 1); assert.strictEqual(odoText(n), '9129', 'the first landing waits for the second bee'); assert.strictEqual(rolling(n).length, 0); assert.deepStrictEqual(zaps, [], 'no zap yet');
flights()[0]._ev.animationend();
assert.strictEqual(odoText(n), '9131', 'the last landing rolls straight to the final value'); assert.strictEqual(rolling(n).length, 2, 'tens and units'); assert.deepStrictEqual(zaps, [1], 'one zap');
assert.deepStrictEqual(cols(n)[3].children[0].children.slice(0, 3).map(c => c.textContent), ['9', '0', '1'], 'one roll 9 → 1, not two queued');
tick(STAGE_TRACKER_ODOMETER_MS + 100);
// No animationend at all: stageTrackerAfter's timer at the flight length lands it.
panel.appendChild(row('o/r/pr#5'));
stageTrackerNoteMerges({ items: [{ repo: 'o/r', kind: 'pr', number: 5, stage: 50 }], merged: srv(9131, 7, 44, 1, 2, 3, 4) });
stageTrackerNoteMerges({ items: [], recently_merged: [{ repo: 'o/r', number: 5, merged_at: new Date(clock).toISOString() }], merged: srv(9132, 8, 45, 1, 2, 3, 4, 5) });
tick(STAGE_TRACKER_CELEBRATE_FLY_MS); assert.strictEqual(odoText(n), '9131', 'still held at the flight\'s nominal end');
tick(STAGE_TRACKER_CELEBRATE_FLY_MS / 2 + 1); assert.strictEqual(odoText(n), '9132', 'the fallback timer lands it'); assert.strictEqual(rolling(n).length, 1);
tick(STAGE_TRACKER_ODOMETER_MS + 100);
// Reduced motion: the glyph fades, the drum is set the instant it is gone.
reduced = true; panel.appendChild(row('o/r/pr#6'));
stageTrackerNoteMerges({ items: [{ repo: 'o/r', kind: 'pr', number: 6, stage: 50 }], merged: srv(9132, 8, 45, 1, 2, 3, 4, 5) });
stageTrackerNoteMerges({ items: [], recently_merged: [{ repo: 'o/r', number: 6, merged_at: new Date(clock).toISOString() }], merged: srv(9133, 9, 46, 1, 2, 3, 4, 5, 6) });
tick(0); assert.strictEqual(odoText(n), '9132', 'held while the glyph fades');
flights()[0]._ev.animationend();
assert.strictEqual(odoText(n), '9133'); assert.strictEqual(rolling(n).length, 0, 'reduced motion: set, not rolled');
console.log('ok');
`)
}

// TestStageTrackerOdometerWaitsForMergingHoldNode (owner: "the odometer
// still updates before the bee animation lands on it"; then #15808: the
// "Merging · merge landed" mask "displays too long"): with the real hold
// functions in place of the stubs, the poll that brings the merged fact
// launches the bee at once — the hold no longer masks a known merge for
// a fixed window — and the drum still rolls only on the landing (#15763),
// through a bridged poll (PR dropped before its fact) and through two
// merges in quick succession.
func TestStageTrackerOdometerWaitsForMergingHoldNode(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		"stageTrackerMergedHoldback(_stageTrackerMerged, _stageTrackerCelebratePending)",
		"function stageTrackerMergedInFlight() { return _stageTrackerFlights > 0 || Object.keys(_stageTrackerCelebratePending).length > 0; }",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing %q", want)
		}
	}
	holdOn := stageTrackerMergingHoldJS(t, html)
	js := strings.Replace(stageTrackerCelebrateJS(t, html), stageTrackerMergingHoldOffJS, holdOn, 1)
	if js == stageTrackerCelebrateJS(t, html) {
		t.Fatal("the hold stub was not swapped for the real functions")
	}
	runStageTrackerRowActionsScript(t, js+stageTrackerCelebrateFixture+`
const rolling = e => e.children[0].children.filter(c => c.classList.contains('ham-odo-roll'));
const iso = ms => new Date(ms).toISOString();
const rec = (...nums) => nums.map(x => ({ repo: 'o/r', number: x, title: 'fix ' + x, merged_at: iso(clock), merged_by: 'hive', lane: 'hive' }));
const srv = (all, today, recent) => ({ all_time: all, today, total_7d: today, total_30d: today, recent, tz: 'UTC', day_start: iso(stageTrackerLocalMidnight(clock)) });
const pr = (num, stage, mg) => Object.assign({ repo: 'o/r', kind: 'pr', number: num, stage, title: 'fix ' + num }, mg ? { merge_gate: mg } : {});
// The poll handler: remember the payload (the hold's release re-reads it) and note it.
const poll = d => { _stageTracker = d; stageTrackerNoteMerges(d); };
panel.appendChild(row('o/r/pr#1'));
poll({ items: [pr(1, 90)], merged: srv(40, 2, rec(31, 30)), merged_hold_ms: 8000 });
assert.strictEqual(odoText(n), '40', 'hydrated'); assert.strictEqual(odoText(sub), '2 today · 2 this week');
assert.strictEqual(stageTrackerMergingHoldMs(), 8000, 'knob read from the payload');
// The sweep is merging #1: the gate says so.
tick(5000);
const T = clock;
poll({ items: [pr(1, 95, { state: 'merging', merging_since: iso(T) })], merged: srv(40, 2, rec(31, 30)) });
assert.strictEqual(odoText(n), '40');
// Next poll: the items dropped #1 but neither the ledger nor
// recently_merged has it yet — the bridge: no bee, no roll, the row is
// synthesised at "Merging" (stageTrackerMergingHoldView) and a release is
// scheduled for the hold's end.
tick(2000);
poll({ items: [], merged: srv(40, 2, rec(31, 30)) });
tick(0);
assert.strictEqual(flights().length, 0, 'no merged fact yet: no bee');
assert.strictEqual(odoText(n), '40');
assert.strictEqual(stageTrackerMergingHoldView(_stageTracker, _stageTrackerMergingHold, clock).items.length, 1, 'bridged row');
assert.ok(_stageTrackerMergingHoldTimer, 'release scheduled');
// The merged fact lands 3 s later (well inside the 8 s window): the bee
// launches NOW, the number waits for it.
tick(3000);
poll({ items: [], recently_merged: [{ repo: 'o/r', number: 1, merged_at: iso(clock) }], merged: srv(41, 3, rec(1, 31, 30)) });
tick(0);
assert.strictEqual(flights().length, 1, 'the bee launches with the merged fact, not at the end of a fixed hold');
assert.deepStrictEqual(_stageTrackerMergingHold, {}, 'hold dropped with the fact');
assert.strictEqual(odoText(n), '40', 'held under the flight'); assert.strictEqual(rolling(n).length, 0);
assert.strictEqual(odoText(sub), '2 today · 2 this week', 'so does the day line');
assert.ok(!chip.classList.contains('cue-tick'), 'no pop yet');
assert.deepStrictEqual(zaps, []);
assert.strictEqual(banners.children.length, 1, 'one merge banner'); assert.ok(banners.children[0].innerHTML.includes('#1'), banners.children[0].innerHTML);
// The bee lands: one roll, to the server's number.
flights()[0]._ev.animationend();
assert.strictEqual(flights().length, 0);
assert.strictEqual(odoText(n), '41', 'the landing rolls it'); assert.strictEqual(rolling(n).length, 1, 'rolled, not set');
assert.strictEqual(odoText(sub), '3 today · 3 this week');
assert.ok(chip.classList.contains('cue-tick'), 'pop with the roll'); assert.deepStrictEqual(zaps, [1], 'zap with the roll');
tick(STAGE_TRACKER_ODOMETER_MS + 100);
// The scheduled release fires later and finds nothing to do: no second celebration.
tick(10000);
assert.strictEqual(flights().length, 0); assert.strictEqual(banners.children.length, 1, 'celebrated exactly once');
// Steady afterwards: the same ledger does not move it again.
poll({ items: [], merged: srv(41, 3, rec(1, 31, 30)) });
assert.strictEqual(odoText(n), '41'); assert.strictEqual(rolling(n).length, 0);
// Two merges in quick succession, their facts arriving with the polls
// that drop them (the webhook-style patch, #15808): each flies at once;
// the number ends on the server's value after the last landing.
zaps.length = 0; chip.classList.remove('cue-tick');
panel.appendChild(row('o/r/pr#2')); panel.appendChild(row('o/r/pr#3'));
poll({ items: [pr(2, 90), pr(3, 90)], merged: srv(41, 3, rec(1, 31, 30)) });
tick(1000);
poll({ items: [pr(2, 95, { state: 'merging', merging_since: iso(clock) }), pr(3, 90)], merged: srv(41, 3, rec(1, 31, 30)) });
tick(3000);
poll({ items: [pr(3, 95, { state: 'merging', merging_since: iso(clock) })], recently_merged: [{ repo: 'o/r', number: 2 }], merged: srv(42, 4, rec(2, 1, 31, 30)) });
tick(0);
assert.strictEqual(flights().length, 1, '#2 flies at once');
assert.strictEqual(odoText(n), '41', 'held under #2');
tick(1000);
poll({ items: [], recently_merged: [{ repo: 'o/r', number: 2 }, { repo: 'o/r', number: 3 }], merged: srv(43, 5, rec(3, 2, 1, 31, 30)) });
tick(0);
assert.strictEqual(flights().length, 2, '#3 flies too');
flights()[0]._ev.animationend();
assert.strictEqual(odoText(n), '41', 'still held: #3 is in the air, and a landing never leaves a merge uncounted');
flights()[0]._ev.animationend();
assert.strictEqual(odoText(n), '43', 'final displayed value == server value');
assert.strictEqual(odoText(sub), '5 today · 5 this week');
console.log('ok');
`)
}

// TestStageTrackerFlightTargetNode: the operator's spec for the flight —
// from the ✓ cell to the Merged chip when the chip is inside the viewport,
// otherwise up and out through the top edge; the glyph is configurable;
// the test celebration closes the dialog and plays on a row in view.
func TestStageTrackerFlightTargetNode(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerCelebrateJS(t, html)+stageTrackerCelebrateFixture+`
const from = { left: 300, top: 400, width: 20, height: 20 };
assert.deepStrictEqual(stageTrackerFlightTarget(from, { left: 500, top: 10, width: 60, height: 20 }, 1280, 800), { lands: true, dx: 220, dy: -390 }, 'chip in view: land on it');
assert.deepStrictEqual(stageTrackerFlightTarget(from, { left: 500, top: -30, width: 60, height: 20 }, 1280, 800), { lands: false, dx: 0, dy: -(410 + STAGE_TRACKER_CELEBRATE_EXIT_PAD) }, 'chip scrolled above: out through the top');
assert.strictEqual(stageTrackerFlightTarget(from, { left: 500, top: 900, width: 60, height: 20 }, 1280, 800).lands, false, 'chip below the fold');
assert.strictEqual(stageTrackerFlightTarget(from, null, 1280, 800).lands, false, 'no chip at all');
assert.strictEqual(stageTrackerFlightTarget(from, { left: 500, top: 10, width: 0, height: 0 }, 1280, 800).lands, false, 'a hidden chip has no box');
assert.ok(stageTrackerRectInView({ left: 0, top: 0, width: 10, height: 10 }, 100, 100)); assert.ok(!stageTrackerRectInView({ left: 95, top: 0, width: 10, height: 10 }, 100, 100));

// Glyph setting: bee by default, "+1" when chosen, unknown values fall back.
assert.strictEqual(stageTrackerCelebrateGlyph(), '🐝');
assert.strictEqual(stageTrackerSetCelebrateGlyph('+1'), 'plus1'); assert.strictEqual(stageTrackerCelebrateGlyph(), '+1');
assert.strictEqual(stageTrackerSetCelebrateGlyph('confetti'), 'bee'); assert.strictEqual(stageTrackerCelebrateGlyph(), '🐝');
stageTrackerSetCelebrateGlyph('plus1');

// The chip scrolled off (2,300 px above): the glyph exits the top edge at full opacity and the count still bumps.
chip.rect = { left: 500, top: -2300, width: 60, height: 20 };
panel.appendChild(row('o/r/pr#1'));
stageTrackerNoteMerges({ items: [{ repo: 'o/r', kind: 'pr', number: 1, stage: 50 }] });
stageTrackerNoteMerges({ items: [], recently_merged: [{ repo: 'o/r', number: 1, merged_at: new Date(clock).toISOString() }] });
tick(0);
assert.strictEqual(flights().length, 1); const g = flights()[0];
assert.strictEqual(g.textContent, '+1', 'the chosen glyph');
assert.strictEqual(g.style.props['--cue-dx'], '0px'); assert.strictEqual(g.style.props['--cue-dy'], -(410 + STAGE_TRACKER_CELEBRATE_EXIT_PAD) + 'px'); assert.strictEqual(g.style.props['--cue-end-opacity'], '1');
assert.strictEqual(g.style.props['left'], (310 - STAGE_TRACKER_CELEBRATE_GLYPH_HALF) + 'px'); assert.strictEqual(g.style.props['top'], (410 - STAGE_TRACKER_CELEBRATE_GLYPH_HALF) + 'px', 'spawned centred on the ✓ cell');
assert.strictEqual(g.attrs['aria-hidden'], 'true');
tick(STAGE_TRACKER_CELEBRATE_FLY_MS * 1.5 + 1);
assert.strictEqual(odoText(n), '1', 'the count bumps although the glyph left the screen');
chip.rect = { left: 500, top: 10, width: 60, height: 20 };

// Test celebration: closes the settings dialog, picks the first row in view (not the first row), flies, shows a "(test)" banner, counts nothing.
const above = row('o/r/pr#5'); above.rect = { left: 0, top: -900, width: 800, height: 30 }; above.children[0].children[0].rect = { left: 300, top: -890, width: 20, height: 20 };
const inView = row('o/r/pr#6'); inView.rect = { left: 0, top: 300, width: 800, height: 30 };
panel.children.length = 0; panel.appendChild(above); panel.appendChild(inView);
zaps.length = 0; chip.classList.remove('cue-tick'); banners.children.length = 0;
const r = stageTrackerTestCelebration();
assert.strictEqual(settingsClosed, 1, 'the dialog closes first');
assert.deepStrictEqual(r, { flew: true, lands: true, faded: false }, JSON.stringify(toasts));
assert.ok(inView.classList.contains('cue-merged') && !above.classList.contains('cue-merged'), 'the row in view is the one that glows');
assert.strictEqual(flights().length, 1); assert.strictEqual(flights()[0].style.props['top'], (410 - STAGE_TRACKER_CELEBRATE_GLYPH_HALF) + 'px', 'from the visible row\'s ✓ cell');
assert.strictEqual(banners.children.length, 1); assert.ok(banners.children[0].innerHTML.includes('(test)'), banners.children[0].innerHTML);
tick(STAGE_TRACKER_CELEBRATE_FLY_MS * 1.5 + 1);
assert.strictEqual(odoText(n), '1', 'the test does not count'); assert.ok(chip.classList.contains('cue-tick'), 'but pops'); assert.deepStrictEqual(zaps, [1], 'and zaps');
assert.ok(!inView.children.some(c => c.classList.contains('cue-event')), 'no event line is written for a test');
// Reduced motion: the test fades instead and says so.
reduced = true; const r2 = stageTrackerTestCelebration(); assert.strictEqual(r2.faded, true); assert.ok(toasts.some(x => /Reduced motion/.test(x[1])));
reduced = false;
panel.children.length = 0;
assert.deepStrictEqual(stageTrackerTestCelebration(), { flew: false });
assert.ok(toasts.some(x => x[0] === 'warning' && /No row to celebrate on/.test(x[1])), JSON.stringify(toasts));
console.log('ok');
`)
}

// TestStageTrackerMergeBannersAboveChatFab guards the merged-toast layer
// against the chat FAB: #merge-banners and the .cue-flight glyph are appended
// to document.body, so their z-index tokens must resolve at :root. Scoped to
// #activity-monitor-section they resolved to nothing, the stack fell back to
// z-index:auto and the FAB (z-index 9000) covered the lowest toast's close ×
// and truncated its text. The toast stack must also stay pointer-transparent
// around the banners while each banner remains clickable.
func TestStageTrackerMergeBannersAboveChatFab(t *testing.T) {
	html := indexHTML(t)
	root := ":root { --z-cue-flight: 10000; --z-merge-banner: 10001; }"
	if !strings.Contains(html, root) {
		t.Fatalf("merge-banner layer tokens must be :root-scoped, want %q", root)
	}
	if strings.Contains(cssRule(t, html, "#activity-monitor-section"), "--z-merge-banner") {
		t.Fatalf("--z-merge-banner must not be scoped to #activity-monitor-section (banners mount on document.body)")
	}
	if !strings.Contains(html, "box.id = 'merge-banners'; box.className = 'merge-banners'; box.setAttribute('aria-live', 'polite'); document.body.appendChild(box);") {
		t.Fatalf("merge-banners container must mount on document.body")
	}
	banners := cssRule(t, html, ".merge-banners")
	for _, want := range []string{"position: fixed;", "z-index: var(--z-merge-banner);", "pointer-events: none;"} {
		if !strings.Contains(banners, want) {
			t.Errorf(".merge-banners rule missing %q: %s", want, banners)
		}
	}
	if !strings.Contains(cssRule(t, html, ".merge-banner"), "pointer-events: auto;") {
		t.Errorf(".merge-banner must re-enable pointer events so the close × stays clickable")
	}
	fab := cssRule(t, html, ".hive-chat-fab")
	if !strings.Contains(fab, "z-index: 9000;") {
		t.Errorf(".hive-chat-fab z-index moved; keep it below --z-merge-banner (10001): %s", fab)
	}
}

// TestStageTrackerDetachedCelebrationNode (hivecommons/hive#15808, #15707):
// a merge whose row is not in the DOM — below the fold, filtered, already
// evicted — still gets all three: the toast, a bee that flies from the
// toast's ✓ to the chip, and the odometer rolling +1 once it lands. The
// pipeline is one: no second toast, flight or count for the same PR on a
// later payload.
func TestStageTrackerDetachedCelebrationNode(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerCelebrateJS(t, html)+stageTrackerCelebrateFixture+`
stageTrackerSetCelebrate(true);
panel.rect = { left: 0, top: 100, width: 900, height: 600 };
const srv = (all, today, recent) => ({ all_time: all, today, total_7d: today, total_30d: today, recent, tz: 'UTC', day_start: clock - 3600000 });
const rec = (num) => ({ repo: 'o/r', number: num, title: 't' + num, merged_at: new Date(clock).toISOString(), lane: 'trusted-author' });
// #15707 was listed open once but never drawn into the panel (below the
// fold / filtered / evicted by the webhook before the ledger listed it).
stageTrackerNoteMerges(Object.assign(items(1, 15707), { merged: srv(40, 1, []) }));
stageTrackerMergedCountDraw(false);
assert.strictEqual(odoText(n), '40', 'seeded');
assert.strictEqual(flights().length, 0);
// Merged fact arrives; the row is not in the DOM.
stageTrackerNoteMerges({ items: items(1).items, recently_merged: [{ repo: 'o/r', number: 15707 }], merged: srv(41, 2, [rec(15707)]) });
stageTrackerMergedCountDraw(false);
assert.strictEqual(banners.children.length, 1, 'toast');
assert.ok(banners.children[0].innerHTML.includes('#15707'), 'toast names the PR');
assert.strictEqual(odoText(n), '40', 'odometer waits for the bee (#15763)');
tick(0);
assert.strictEqual(flights().length, 1, 'bee flies without a row');
assert.strictEqual(odoText(n), '40', 'still held while in flight');
tick(STAGE_TRACKER_CELEBRATE_FLY_MS * 1.5 + 10);
assert.strictEqual(flights().length, 0, 'landed');
assert.strictEqual(odoText(n), '41', 'odometer +1 after landing');
assert.deepStrictEqual(zaps, [1], 'one zap');
// Same PR again (ledger still lists it; payload repeats): nothing more.
stageTrackerNoteMerges({ items: items(1).items, recently_merged: [{ repo: 'o/r', number: 15707 }], merged: srv(41, 2, [rec(15707)]) });
tick(STAGE_TRACKER_CELEBRATE_FLY_MS * 1.5 + 10);
assert.strictEqual(banners.children.length, 1, 'one toast');
assert.strictEqual(flights().length, 0, 'no second bee');
assert.strictEqual(odoText(n), '41', 'count unchanged');
assert.deepStrictEqual(zaps, [1]);
// Pure origin: banner box wins, then the panel's foot, then the viewport, else null.
const bn = { left: 10, top: 20, width: 16, height: 16 };
assert.strictEqual(stageTrackerDetachedOrigin(bn, panel.rect, 1280, 800), bn);
const foot = stageTrackerDetachedOrigin(null, panel.rect, 1280, 800);
assert.strictEqual(foot.left + foot.width / 2, 450, 'panel centre');
assert.ok(foot.top + foot.height <= 700, 'at the panel foot');
assert.strictEqual(stageTrackerDetachedOrigin(null, null, 1280, 800).top + 2 * STAGE_TRACKER_CELEBRATE_GLYPH_HALF, 800);
assert.strictEqual(stageTrackerDetachedOrigin(null, null, 0, 0), null);
`)
}

// TestMergedTodayDashboardWidgetAgree executes BOTH client computations for one
// ledger snapshot: the Activity Monitor's Merged chip (stageTrackerMergedText,
// lifted out of index.html) and the activity-detail widget's today/7d counters
// (hiveWidgetMergedPeriods, lifted out of the widget source). They must agree
// on a merge exactly at the ledger's midnight, one just before it, and one just
// after — the boundary that made the chip read 61 while the widget read 62.
// One shared definition: merges at or after day_start in the ledger's zone,
// plus the merges a surface watched land at or after that same instant that
// the ledger's recent list does not carry yet.
func TestMergedTodayDashboardWidgetAgree(t *testing.T) {
	html := indexHTML(t)
	dash := stageTrackerCuesJS(t, html)

	src, err := os.ReadFile("ubersichtwidget/activity-detail.widget.jsx")
	if err != nil {
		t.Fatalf("reading widget source: %v", err)
	}
	const startMark = "// hive-widget-merge:start"
	const endMark = "// hive-widget-merge:end"
	s := string(src)
	si, ei := strings.Index(s, startMark), strings.Index(s, endMark)
	if si < 0 || ei <= si {
		t.Fatalf("widget source lacks the %s / %s markers", startMark, endMark)
	}
	widget := s[si+len(startMark) : ei]
	if !strings.Contains(widget, "function hiveWidgetMergedPeriods") {
		t.Fatal("lifted widget block does not define hiveWidgetMergedPeriods")
	}

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — dashboard/widget agreement was NOT executed")
	}

	script := dash + "\n" + widget + `
const dayStartMs = Date.parse('2026-12-15T00:00:00-05:00');
const nowMs = dayStartMs + 3600000;
const snapshot = {
  allTime: 999,
  today: 40,
  week: 100,
  tz: 'America/New_York',
  dayStart: '2026-12-15T00:00:00-05:00',
  recent: [],
};
const cases = [
  { name: 'exactly at midnight', at: dayStartMs, want: 41 },
  { name: 'just before midnight', at: dayStartMs - 1, want: 40 },
  { name: 'just after midnight', at: dayStartMs + 1, want: 41 },
];
for (const c of cases) {
  const dashState = {
    server: { today: 40, total_7d: 100, total_30d: 0, all_time: 999, recent: [], tz: 'America/New_York', day_start: dayStartMs },
    local: { 'acme/console/pr#7': { repo: 'acme/console', number: 7, at: c.at, title: '' } },
  };
  const chip = stageTrackerMergedText(dashState, nowMs, 0);
  const card = hiveWidgetMergedPeriods(snapshot, [{ key: 'acme/console#7', at: c.at }]);
  if (chip.today !== c.want) throw new Error(c.name + ': dashboard today ' + chip.today + ', want ' + c.want);
  if (card.today !== c.want) throw new Error(c.name + ': widget today ' + card.today + ', want ' + c.want);
  if (chip.today !== card.today) throw new Error(c.name + ': dashboard ' + chip.today + ' != widget ' + card.today);
  // A witnessed merge is always inside the rolling 7-day window, so both add
  // it there whatever the day boundary says.
  if (chip.week !== card.week || chip.week !== 101) throw new Error(c.name + ': week dashboard ' + chip.week + ', widget ' + card.week + ', want 101');
}
console.log('ok');
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node failed: %v\n%s", err, out)
	}
}

// TestMergedPopEscapesCardBodyClip: the Recent merges and merge-queue
// popovers are not cut off by the card body's overflow:hidden when the
// Activity Monitor list is short (hivecommons/hive#25258).
func TestMergedPopEscapesCardBodyClip(t *testing.T) {
	html := indexHTML(t)
	want := `.dash-card-body:has(.ham-merged-pop:not([hidden])) { overflow: visible; }`
	if !strings.Contains(html, want) {
		t.Fatalf("index.html is missing %q", want)
	}
}
