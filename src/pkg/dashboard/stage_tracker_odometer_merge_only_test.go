package dashboard

import (
	"strings"
	"testing"
)

// TestStageTrackerOdometerMergeOnlyNode (operator, 2026-12-19): "i see the
// odometer spinning but no merge toast/animation or increase in merge/hr.
// the mechanism that spins the odometer looks like it is not tied with the
// merge toast, bee animation, and merge/hr counter".
//
// The drum used to roll on any rise of the server's all-time number, which
// the chip draws from every payload (all_time + this tab's merges − the
// glyphs still in the air). The toast, the bee and the zap needed a merge
// event, so the two came apart whenever the number rose without one: a
// ledger seed / history backfill (old merges, which the trailing-window
// velocity never moves), a re-sort, a pagination change, a poll re-reading
// the same list, or a page load. One merge-event set now drives all four,
// and every other change of the number is set at rest:
//
//   - a page load (200 merged PRs discovered at once) sets the drum, no roll,
//     no toast, no bee, no zap;
//   - a re-read of the same payload, a re-sort and a pagination change move
//     nothing;
//   - a backfill of old merges raises the total but does not roll it;
//   - a PR that enters the merged set freshly (merged at/after the previous
//     poll, never seen open here) does: toast + bee + a roll on landing + one
//     zap, and the counter moves by one.
func TestStageTrackerOdometerMergeOnlyNode(t *testing.T) {
	html := indexHTML(t)
	runStageTrackerRowActionsScript(t, stageTrackerCelebrateJS(t, html)+stageTrackerCelebrateFixture+`
stageTrackerSetCelebrate(true);
const rolling = e => e.children[0].children.filter(c => c.classList.contains('ham-odo-roll'));
const iso = ms => new Date(ms).toISOString();
const rec = (num, at) => ({ repo: 'o/r', number: num, title: 't' + num, merged_at: iso(at == null ? clock : at), merged_by: 'hive' });
const srv = (all, today, recent) => ({ all_time: all, today, total_7d: today, total_30d: today, recent, tz: 'UTC', day_start: clock - 3600000 });
const pr = (num, stage) => ({ repo: 'o/r', kind: 'pr', number: num, stage, title: 't' + num });
const poll = d => { _stageTracker = d; stageTrackerNoteMerges(d); };

// 1. Page load: the ledger reports 200 merges at once. The drum is set to
// the server's number — it must not roll 200 times — and nothing fires.
const twoHundred = [];
for (let i = 1; i <= 200; i++) twoHundred.push(rec(i, clock - 86400000));
poll({ items: [pr(201, 50), pr(202, 50)], recently_merged: [rec(200), rec(199)], merged: srv(200, 5, twoHundred) });
assert.strictEqual(odoText(n), '200', 'the page load shows the server count');
assert.strictEqual(rolling(n).length, 0, 'a page load never rolls the odometer');
assert.strictEqual(rolling(sub).length, 0, 'nor the day/week line');
assert.strictEqual(banners.children.length, 0, 'no toast burst on a page load');
assert.strictEqual(flights().length, 0, 'no bee on a page load');
assert.deepStrictEqual(zaps, [], 'no zap on a page load');

// 2. A poll that re-reads the same items: identical data, nothing moves.
tick(STAGE_TRACKER_ODOMETER_MS + 100);
poll({ items: [pr(201, 50), pr(202, 50)], recently_merged: [rec(200), rec(199)], merged: srv(200, 5, twoHundred) });
assert.strictEqual(odoText(n), '200'); assert.strictEqual(rolling(n).length, 0, 'a re-read never rolls');
assert.strictEqual(banners.children.length, 0, 'and never toasts');

// 3. A re-sort: the same rows in a different order (and a render) is not a
// merge. The merge state is keyed by PR, so the order cannot matter.
poll({ items: [pr(202, 50), pr(201, 50)], recently_merged: [rec(199), rec(200)], merged: srv(200, 5, twoHundred.slice().reverse()) });
renderStageTracker();
assert.strictEqual(odoText(n), '200'); assert.strictEqual(rolling(n).length, 0, 'a re-sort never rolls');
assert.strictEqual(banners.children.length, 0);

// 4. A pagination / limit change: fewer rows, the same ledger.
poll({ items: [pr(201, 50)], recently_merged: [rec(200), rec(199)], merged: srv(200, 5, twoHundred) });
assert.strictEqual(odoText(n), '200'); assert.strictEqual(rolling(n).length, 0, 'pagination never rolls');

// 5. A backfill: the ledger seeds old merges on a boot, so all_time jumps
// by merges this tab never watched (their merged_at is old, which is why
// merges/hr never moved with them). #900 is new to this tab and carries an
// old merged_at, the exact shape of a seeded entry. The number is the
// server's, so it is set — but a spin would claim a merge just happened.
// No roll, no toast.
tick(60000);
const oldNew = rec(900, clock - 7200000);
const seeded = twoHundred.concat([oldNew]);
poll({ items: [pr(201, 50)], recently_merged: [oldNew, rec(200)], merged: srv(202, 5, seeded) });
assert.strictEqual(odoText(n), '202', 'the backfilled total is shown');
assert.strictEqual(rolling(n).length, 0, 'a backfill never rolls the odometer');
assert.strictEqual(banners.children.length, 0, 'a backfill never toasts');
assert.strictEqual(flights().length, 0, 'a backfill never flies a bee');
assert.deepStrictEqual(zaps, [], 'a backfill never zaps');

// 6. A genuine merge the tab never saw open (opened and merged between two
// polls, or filtered out of the items): freshly merged, so it enters the
// server's list as undefined → true. One event, all four: toast, bee, a
// roll on landing, one zap, and the counter moves by exactly one.
tick(30000);
const before = Number(odoText(n));
poll({ items: [pr(201, 50)], recently_merged: [rec(501), oldNew], merged: srv(before + 1, 6, [rec(501)].concat(seeded)) });
assert.strictEqual(banners.children.length, 1, 'the new merge toasts');
assert.ok(banners.children[0].innerHTML.includes('#501'), banners.children[0].innerHTML);
assert.strictEqual(odoText(n), String(before), 'the count waits for the bee');
tick(0);
assert.strictEqual(flights().length, 1, 'the bee flies');
assert.strictEqual(odoText(n), String(before), 'still held in the air');
tick(STAGE_TRACKER_CELEBRATE_FLY_MS * 1.5 + 10);
assert.strictEqual(flights().length, 0);
assert.strictEqual(odoText(n), String(before + 1), 'the counter moved by one');
assert.strictEqual(rolling(n).length, 1, 'and the landing rolls it');
assert.deepStrictEqual(zaps, [1], 'one zap, on the landing');

// 7. The same fact again: no second toast, bee or roll.
tick(STAGE_TRACKER_ODOMETER_MS + STAGE_TRACKER_CELEBRATE_PIN_MS + 1000);
poll({ items: [pr(201, 50)], recently_merged: [rec(501), oldNew], merged: srv(before + 1, 6, [rec(501)].concat(seeded)) });
assert.strictEqual(banners.children.length, 1, 'still one toast');
assert.strictEqual(flights().length, 0, 'no second bee');
assert.strictEqual(odoText(n), String(before + 1)); assert.strictEqual(rolling(n).length, 0);
assert.deepStrictEqual(zaps, [1], 'still one zap');
console.log('ok');
`)
}

// TestStageTrackerOdometerMergeOnlyWiring pins the source-level halves of
// the fix: the drum's roll gate (a landing or a merge event, never a bare
// rise) and the detector's clock guard (no previous observation → no event,
// an old merged fact → no event).
func TestStageTrackerOdometerMergeOnlyWiring(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		"const roll = !!tick || mergeEvent === true;",
		"stageTrackerOdometerSet(n, shown, undefined, roll && !first);",
		"stageTrackerOdometerSet(sub, txt.sub, STAGE_TRACKER_ODOMETER_SUB_MS, roll && !first);",
		"const plan = prev == null || allowRoll === false || stageTrackerReducedMotion() ? null : stageTrackerOdometerPlan(prev, text);",
		"stageTrackerMergedCountDraw(false, Array.isArray(fresh) && fresh.length > 0);",
		"stageTrackerNewlyEnteredMerged(_stageTrackerMergeState, next, d, _stageTrackerMergedSeenAt)",
		"if (!prev || !next || !(Number(sinceMs) > 0)) return [];",
		"if (!(at > 0) || at < Number(sinceMs) - STAGE_TRACKER_MERGE_EVENT_SKEW_MS) continue;",
		"_stageTrackerMergedSeenAt = nowMs;",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing odometer merge-event wiring %q", want)
		}
	}
}
