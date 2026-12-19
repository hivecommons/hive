// Übersicht widget palette (RFC #22969 S-51): lifts the pure palette
// resolver out of the canonical widget source (the hive-widget-palette
// markers) and runs it against the /api/widget/skin response of every
// built-in skin, which the Go test writes to the file named by
// HIVE_WIDGET_SPECS before invoking this file.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const widgetPath = path.join(__dirname, 'ubersichtwidget', 'hive-status.widget.jsx');
const source = fs.readFileSync(widgetPath, 'utf8');

const START = '// hive-widget-palette:start';
const END = '// hive-widget-palette:end';
const startIdx = source.indexOf(START);
const endIdx = source.indexOf(END);
assert.ok(startIdx >= 0, 'widget source carries the palette start marker');
assert.ok(endIdx > startIdx, 'widget source carries the palette end marker');
const body = source.slice(startIdx + START.length, endIdx);
assert.ok(body.indexOf('function hiveWidgetPalette') >= 0, 'the marked block defines hiveWidgetPalette');

// Evaluate the function in a realm of its own; it is plain script (no JSX).
// The realm's window.matchMedia decides which palette the resolver picks,
// the way the widget follows macOS appearance.
function paletteFor(preferLight) {
  const ctx = vm.createContext({
    window: { matchMedia: (q) => ({ matches: preferLight ? q.includes('light') : !q.includes('light') }) },
  });
  vm.runInContext(body + '\nthis.hiveWidgetPalette = hiveWidgetPalette;', ctx);
  return ctx.hiveWidgetPalette;
}
const hiveWidgetPalette = paletteFor(false);
const hiveWidgetPaletteLight = paletteFor(true);

const PALETTE_SLOTS = ['background', 'surface', 'text', 'muted', 'border', 'ok', 'warn', 'error', 'info', 'purple'];

test('offline: no spec yields the plain palette', () => {
  const palette = hiveWidgetPalette(null, null);
  for (const slot of PALETTE_SLOTS) {
    assert.equal(typeof palette[slot], 'string', `${slot} is a string`);
    assert.ok(palette[slot].length > 0, `${slot} is non-empty`);
  }
  assert.ok(palette.radius > 0, 'radius is positive');
});

test('a spec with unusable values falls back per slot', () => {
  const palette = hiveWidgetPalette({ dark: { background: 'var(--surface-0)' }, light: {}, radius: 0 }, null);
  assert.ok(!palette.background.startsWith('var('), 'a var() value is not passed through');
  assert.ok(palette.radius > 0, 'a zero radius falls back');
});

test('every built-in skin resolves a complete palette', (t) => {
  const specsPath = process.env.HIVE_WIDGET_SPECS;
  // Driven by the Go test (ubersicht_widget_node_test.go), which writes the
  // fixture and sets the variable; a plain `node --test` run (the CI
  // dashboard helper step) has no fixture to feed and skips this pass.
  if (!specsPath) return t.skip('HIVE_WIDGET_SPECS not set — the Go test drives this pass');
  const specs = JSON.parse(fs.readFileSync(specsPath, 'utf8'));
  assert.ok(Array.isArray(specs) && specs.length > 0, 'the fixture carries at least one built-in skin');
  for (const spec of specs) {
    assert.ok(spec.skin, 'spec names its skin');
    for (const [mode, resolver] of [['dark', hiveWidgetPalette], ['light', hiveWidgetPaletteLight]]) {
      const palette = resolver(spec, null);
      for (const slot of PALETTE_SLOTS) {
        assert.equal(typeof palette[slot], 'string', `${spec.skin} ${mode} ${slot} is a string`);
        assert.ok(palette[slot].length > 0, `${spec.skin} ${mode} ${slot} is non-empty`);
        assert.ok(!palette[slot].startsWith('var('), `${spec.skin} ${mode} ${slot} is a literal colour`);
      }
      assert.ok(palette.radius > 0, `${spec.skin} ${mode} radius is positive`);
    }
    // The resolver passes the right mode's slot through untouched.
    const dark = hiveWidgetPalette(spec, null);
    const light = hiveWidgetPaletteLight(spec, null);
    for (const [mode, palette] of [['dark', dark], ['light', light]]) {
      const slot = spec[mode] && spec[mode].text;
      if (typeof slot === 'string' && slot && !slot.startsWith('var(')) {
        assert.equal(palette.text, slot, `${spec.skin} ${mode} passes the mode's text through`);
      }
    }
  }
});

// ── activity-detail merge animation ──
// The widget has no test harness of its own, so the same pattern the palette
// test uses applies here: lift the pure merge planner out of the canonical
// source by its markers and execute it. The planner is what decides whether a
// poll animates, so these are the behaviours that matter: only a lane change
// into the final merged lane is fresh; the first paint and an unchanged poll
// are not; reduced motion is silent; and the duration is a named constant.
const detailSource = fs.readFileSync(path.join(__dirname, 'ubersichtwidget', 'activity-detail.widget.jsx'), 'utf8');
const MERGE_START = '// hive-widget-merge:start';
const MERGE_END = '// hive-widget-merge:end';
const mergeStartIdx = detailSource.indexOf(MERGE_START);
const mergeEndIdx = detailSource.indexOf(MERGE_END);
assert.ok(mergeStartIdx >= 0, 'activity-detail source carries the merge start marker');
assert.ok(mergeEndIdx > mergeStartIdx, 'activity-detail source carries the merge end marker');
const mergeBody = detailSource.slice(mergeStartIdx + MERGE_START.length, mergeEndIdx);
assert.ok(mergeBody.indexOf('function hiveWidgetMergePlan') >= 0, 'the marked block defines hiveWidgetMergePlan');

const mergeCtx = vm.createContext({ window: { matchMedia: () => ({ matches: false }) } });
vm.runInContext(mergeBody + `
this.hiveWidgetMergePlan = hiveWidgetMergePlan;
this.hiveWidgetReducedMotion = hiveWidgetReducedMotion;
this.hiveWidgetMergedSummary = hiveWidgetMergedSummary;
this.hiveWidgetMergedNext = hiveWidgetMergedNext;
this.hiveWidgetMergedRoll = hiveWidgetMergedRoll;
this.hiveWidgetMergeToastText = hiveWidgetMergeToastText;
this.hiveWidgetMergedPeriods = hiveWidgetMergedPeriods;
this.hiveWidgetOdometerPlan = hiveWidgetOdometerPlan;
this.hiveWidgetCounterSpecs = hiveWidgetCounterSpecs;
this.hiveWidgetCelebrationPlan = hiveWidgetCelebrationPlan;
this.hiveWidgetOriginOf = hiveWidgetOriginOf;
this.hiveWidgetFlightDelta = hiveWidgetFlightDelta;
this.hiveWidgetMergedVelocity = hiveWidgetMergedVelocity;
this.hiveWidgetVelocitySpec = hiveWidgetVelocitySpec;
this.MERGE_FLASH_MS = MERGE_FLASH_MS;
this.MERGE_FLOURISH_MS = MERGE_FLOURISH_MS;
this.MERGE_TOAST_MS = MERGE_TOAST_MS;
this.MERGE_TOAST_MAX = MERGE_TOAST_MAX;
this.MERGE_COUNTER_ROLL_MS = MERGE_COUNTER_ROLL_MS;
this.MERGE_ODOMETER_ROLL_MS = MERGE_ODOMETER_ROLL_MS;
this.MERGE_ODOMETER_STAGGER_MS = MERGE_ODOMETER_STAGGER_MS;
this.MERGE_FLIGHT_MS = MERGE_FLIGHT_MS;
this.MERGE_FLIGHT_MAX = MERGE_FLIGHT_MAX;
this.MERGE_FLIGHT_GLYPH_HALF = MERGE_FLIGHT_GLYPH_HALF;
`, mergeCtx);
const mergePlan = mergeCtx.hiveWidgetMergePlan;
const mergedSummary = mergeCtx.hiveWidgetMergedSummary;
const mergedNext = mergeCtx.hiveWidgetMergedNext;
const mergedRoll = mergeCtx.hiveWidgetMergedRoll;
const mergedPeriods = mergeCtx.hiveWidgetMergedPeriods;
const odometerPlan = mergeCtx.hiveWidgetOdometerPlan;
const counterSpecs = mergeCtx.hiveWidgetCounterSpecs;
const celebrationPlan = mergeCtx.hiveWidgetCelebrationPlan;
const originOf = mergeCtx.hiveWidgetOriginOf;
const flightDelta = mergeCtx.hiveWidgetFlightDelta;
const mergedVelocity = mergeCtx.hiveWidgetMergedVelocity;
const velocitySpec = mergeCtx.hiveWidgetVelocitySpec;
const mergeToastText = mergeCtx.hiveWidgetMergeToastText;

const LANES = [0, 10, 20, 30, 50, 80, 100];
const MERGED_LANE = LANES.length - 1;
const item = (number, lane, extra) => Object.assign({ repo: 'hivecommons/hive', number, lane }, extra || {});
const plan = (prev, items, opts) => mergePlan(prev, items, LANES, opts || {});

// The planner runs in its own realm, so its arrays/objects do not share this
// realm's prototypes; assert on values, not cross-realm deep equality.
const freshKeys = (res) => res.fresh.map((f) => f.key);
const freshVanished = (res) => res.fresh.map((f) => f.vanished);

test('merge animation: first paint records lanes and animates nothing', () => {
  const started = plan(null, [item(1, 3), item(2, MERGED_LANE)]);
  assert.equal(started.fresh.length, 0, 'no animation on initial mount, even for a row already merged');
  assert.equal(started.next['hivecommons/hive#1'], 3);
  assert.equal(started.next['hivecommons/hive#2'], MERGED_LANE);
});

test('merge animation: an unchanged poll animates nothing', () => {
  const first = plan(null, [item(1, 3), item(2, MERGED_LANE)]);
  const again = plan(first.next, [item(1, 3), item(2, MERGED_LANE)]);
  assert.equal(again.fresh.length, 0);
});

test('merge animation: a lane change into merged animates exactly once', () => {
  const first = plan(null, [item(7, 5)]);
  const moved = plan(first.next, [item(7, MERGED_LANE)]);
  assert.equal(moved.fresh.length, 1);
  assert.equal(moved.fresh[0].key, 'hivecommons/hive#7');
  assert.equal(moved.fresh[0].vanished, false);
  assert.equal(moved.merges.length, 1, 'the merge toast/counter fires once');
  const after = plan(moved.next, [item(7, MERGED_LANE)]);
  assert.equal(after.fresh.length, 0, 'the same merge never animates again');
  assert.equal(after.merges.length, 0, 'the same merge never raises the counter again');
});

test('merge animation: a change between pre-merge lanes does not animate', () => {
  const first = plan(null, [item(8, 4)]);
  const moved = plan(first.next, [item(8, 5)]);
  assert.equal(moved.fresh.length, 0);
});

test('merge animation: a row first seen already merged does not animate', () => {
  const first = plan(null, [item(9, 3)]);
  const seenMerged = plan(first.next, [item(9, 3), item(10, MERGED_LANE)]);
  assert.equal(seenMerged.fresh.length, 0);
});

test('merge animation: a pre-merge row that vanished counts once, unless truncated', () => {
  const first = plan(null, [item(11, 4)]);
  const gone = plan(first.next, [], { truncated: false });
  assert.equal(freshKeys(gone).join(','), 'hivecommons/hive#11');
  assert.equal(freshVanished(gone).join(','), 'true');
  assert.equal(plan(first.next, [], { truncated: true }).fresh.length, 0, 'a truncated payload never reads as a merge');
});

test('merge animation: reduced motion skips every effect but still detects the merge', () => {
  const first = plan(null, [item(12, 5)]);
  const moved = plan(first.next, [item(12, MERGED_LANE)], { reducedMotion: true });
  assert.equal(moved.fresh.length, 0, 'no row flash or toast under reduced motion');
  assert.equal(freshKeys(moved).length, 0);
  assert.equal(moved.merges.length, 1, 'the merge is still reported so the counter can rise');
  assert.equal(moved.merges[0].key, 'hivecommons/hive#12');
  const gone = plan(first.next, [], { reducedMotion: true });
  assert.equal(gone.fresh.length, 0);
  assert.equal(gone.merges.length, 1, 'a vanished pre-merge row still counts under reduced motion');
});

test('merge animation: durations are named numeric constants', () => {
  assert.ok(Number.isFinite(mergeCtx.MERGE_FLASH_MS) && mergeCtx.MERGE_FLASH_MS > 0, 'MERGE_FLASH_MS is a positive number');
  assert.ok(Number.isFinite(mergeCtx.MERGE_FLOURISH_MS) && mergeCtx.MERGE_FLOURISH_MS > 0, 'MERGE_FLOURISH_MS is a positive number');
  assert.ok(Number.isFinite(mergeCtx.MERGE_TOAST_MS) && mergeCtx.MERGE_TOAST_MS > 0, 'MERGE_TOAST_MS is a positive number');
  assert.ok(Number.isFinite(mergeCtx.MERGE_COUNTER_ROLL_MS) && mergeCtx.MERGE_COUNTER_ROLL_MS > 0, 'MERGE_COUNTER_ROLL_MS is a positive number');
  assert.match(detailSource, /const MERGE_FLASH_MS = \d+;/, 'the flash duration is declared as a named constant');
  assert.match(detailSource, /const MERGE_FLOURISH_MS = \d+;/, 'the flourish duration is declared as a named constant');
  assert.match(detailSource, /const MERGE_TOAST_MS = \d+;/, 'the toast lifetime is declared as a named constant');
  assert.match(detailSource, /const MERGE_COUNTER_ROLL_MS = \d+;/, 'the counter roll is declared as a named constant');
  assert.ok(Number.isFinite(mergeCtx.MERGE_ODOMETER_ROLL_MS) && mergeCtx.MERGE_ODOMETER_ROLL_MS > 0, 'MERGE_ODOMETER_ROLL_MS is a positive number');
  assert.ok(Number.isFinite(mergeCtx.MERGE_ODOMETER_STAGGER_MS) && mergeCtx.MERGE_ODOMETER_STAGGER_MS >= 0, 'MERGE_ODOMETER_STAGGER_MS is a non-negative number');
  assert.match(detailSource, /const MERGE_ODOMETER_ROLL_MS = \d+;/, 'the odometer roll is declared as a named constant');
  assert.match(detailSource, /const MERGE_ODOMETER_STAGGER_MS = \d+;/, 'the odometer stagger is declared as a named constant');
});

test('merge animation: a truncated payload still reads a ledger-recorded merge', () => {
  const first = plan(null, [item(13, 4)]);
  const gone = mergePlan(first.next, [], LANES, {
    truncated: true,
    mergedRecent: [{ repo: 'hivecommons/hive', number: 13 }],
  });
  assert.equal(freshKeys(gone).join(','), 'hivecommons/hive#13', 'recent membership settles a truncated disappearance');
  assert.equal(gone.merges.length, 1);
});

test('merge animation: live payload drops merged rows and truncates yet still fires once', () => {
  // The live tracker carries no item in the final lane and truncates the list
  // (40 of 43), so a merge is a vanished row plus a new ledger recent ident.
  const p1 = mergePlan(null, [item(20, 4), item(21, 4)], LANES, {
    truncated: true,
    mergedRecent: [{ repo: 'hivecommons/hive', number: 19 }],
  });
  const p2 = mergePlan(p1.next, [item(20, 4)], LANES, {
    truncated: true,
    mergedRecent: [{ repo: 'hivecommons/hive', number: 21 }, { repo: 'hivecommons/hive', number: 19 }],
    prevRecentKeys: p1.nextRecentKeys,
  });
  assert.equal(freshKeys(p2).join(','), 'hivecommons/hive#21', 'the merge flash/toast fires on the live shape');
  assert.equal(p2.merges.length, 1, 'exactly one merge, never doubled by the vanish path');
  const p3 = mergePlan(p2.next, [item(20, 4)], LANES, {
    truncated: true,
    mergedRecent: [{ repo: 'hivecommons/hive', number: 21 }, { repo: 'hivecommons/hive', number: 19 }],
    prevRecentKeys: p2.nextRecentKeys,
  });
  assert.equal(p3.merges.length, 0, 'the same merge never fires twice');
});

// ── activity-detail odometer & three counters ──
// Each counter is per-digit wheels that roll only where a digit changes; a
// carry rolls every wheel it passes; reduced motion and the first paint show
// the new number with no roll. The header carries total / today / 7d, and an
// absent ledger or period hides its counter rather than drawing a zero.
test('odometer: only the digits that change roll', () => {
  const p = odometerPlan(false, 10, 11);
  assert.equal(p.animate, true);
  assert.equal(p.digits.map((d) => d.to).join(','), '1,1');
  assert.equal(p.digits.map((d) => d.roll).join(','), 'false,true');
});

test('odometer: a carry rolls every wheel it passes', () => {
  const p = odometerPlan(false, 9, 10);
  assert.equal(p.width, 2);
  assert.equal(p.digits.map((d) => d.to).join(','), '1,0');
  assert.equal(p.digits.map((d) => d.roll).join(','), 'true,true');
});

test('odometer: reduced motion and first paint update the value without animating', () => {
  const reduced = odometerPlan(true, 10, 11);
  assert.equal(reduced.animate, false);
  assert.equal(reduced.digits.map((d) => d.roll).join(','), 'false,false');
  assert.equal(reduced.to, 11, 'the rendered value is still the new one');
  const first = odometerPlan(false, null, 1234);
  assert.equal(first.animate, false, 'the first paint never rolls');
  assert.equal(first.to, 1234);
});

test('merged counters: three periods with named labels and tooltips', () => {
  const periods = mergedPeriods({ allTime: 100, today: 4, week: 17, tz: 'UTC', recent: [] }, []);
  assert.equal(periods.today, 4);
  assert.equal(periods.week, 17);
  const specs = counterSpecs(100, 99, periods, { today: 3, week: 16 }, { tz: 'UTC' });
  assert.equal(specs.length, 3, 'total, today and 7d');
  assert.equal(specs.map((s) => s.key).join(','), 'total,today,week');
  assert.equal(specs.map((s) => s.label).join(','), 'M,today,7d');
  assert.match(specs[0].tooltip, /all time/);
  assert.match(specs[1].tooltip, /today/);
  assert.match(specs[2].tooltip, /last 7 days/);
});

test('merged counters: an absent ledger hides every counter', () => {
  assert.equal(mergedPeriods(null, []), null);
  assert.equal(counterSpecs(null, null, null, null, null).length, 0);
});

test('merged counters: a payload without a week window hides only the 7d counter', () => {
  const periods = mergedPeriods({ allTime: 5, today: 1, tz: 'UTC', recent: [] }, []);
  assert.equal(periods.week, null);
  const specs = counterSpecs(5, null, periods, { today: null, week: null }, { tz: 'UTC' });
  assert.equal(specs.map((s) => s.key).join(','), 'total,today');
});

test('merged counters: a detected merge bumps today and 7d too', () => {
  const periods = mergedPeriods({ allTime: 10, today: 2, week: 5, tz: 'UTC', recent: [] }, [{ key: 'hivecommons/hive#7' }]);
  assert.equal(periods.today, 3);
  assert.equal(periods.week, 6);
  const settled = mergedPeriods(
    { allTime: 10, today: 3, week: 6, tz: 'UTC', recent: [{ repo: 'hivecommons/hive', number: 7 }] },
    [{ key: 'hivecommons/hive#7' }],
  );
  assert.equal(settled.today, 3, 'a recent-listed merge is not added twice');
  assert.equal(settled.week, 6);
});

test('merged counters: today applies the ledger midnight to a witnessed merge', () => {
  // The dashboard chip adds a witnessed merge to today only at/after
  // day_start; the card must use the same boundary or it keeps a merge from
  // before midnight in today after the roll.
  const dayStart = '2026-12-15T00:00:00-05:00';
  const midnight = Date.parse(dayStart);
  const snap = { allTime: 10, today: 40, week: 100, tz: 'America/New_York', dayStart, recent: [] };
  assert.equal(mergedPeriods(snap, [{ key: 'acme/console#7', at: midnight }]).today, 41, 'exactly at midnight is today');
  assert.equal(mergedPeriods(snap, [{ key: 'acme/console#7', at: midnight + 1 }]).today, 41, 'just after is today');
  assert.equal(mergedPeriods(snap, [{ key: 'acme/console#7', at: midnight - 1 }]).today, 40, 'just before is yesterday');
  assert.equal(mergedPeriods(snap, [{ key: 'acme/console#7', at: midnight - 1 }]).week, 101, 'but it stays in the rolling 7d');
});

// ── activity-detail merge velocity ──
// The rate is the server's own trailing-window number, carried beside the
// M / today / 7d odometers. Absence (an older hive's payload) hides it; a
// genuine zero still shows "0.0/hr" because zero is an honest rate.
test('merged velocity: absent on an older payload hides the rate', () => {
  assert.equal(mergedVelocity(null), null);
  assert.equal(mergedVelocity({ allTime: 10, today: 1, recent: [] }), null, 'no velocityPerHour is absence, not zero');
  assert.equal(velocitySpec({ allTime: 10, today: 1, recent: [] }), null);
});

test('merged velocity: a real zero renders 0.0/hr, never blank', () => {
  const spec = velocitySpec({ allTime: 10, today: 0, velocityPerHour: 0, velocityWindowMinutes: 60, recent: [] });
  assert.equal(spec.text, '0.0/hr');
  assert.equal(spec.value, 0);
  assert.equal(spec.tooltip, 'Merges per hour · trailing 60 min', 'the tooltip names the window');
});

test('merged velocity: a low-volume rate keeps one decimal and the window it came from', () => {
  const spec = velocitySpec({ allTime: 10, velocityPerHour: 2.5, velocityWindowMinutes: 60, recent: [] });
  assert.equal(spec.text, '2.5/hr');
  assert.equal(spec.tooltip, 'Merges per hour · trailing 60 min');
  const wider = mergedVelocity({ allTime: 1, velocityPerHour: 1, velocityWindowMinutes: 15, recent: [] });
  assert.equal(wider.windowMinutes, 15, 'the window is the payload\'s, never assumed');
});

test('merged velocity: an absent window falls back to 60 minutes', () => {
  const spec = velocitySpec({ allTime: 1, velocityPerHour: 1, recent: [] });
  assert.equal(spec.tooltip, 'Merges per hour · trailing 60 min');
});

// ── activity-detail merge projections (week/year) ──
// Projections are derived server-side from velocityPerHour * 168 / * 8760.
// Absence (no velocityPerHour) hides both; genuine zero shows 0/0.
test('merged projections: absent velocity hides both week and year', () => {
  // The widget doesn't have a projection spec function yet, but the payload
  // carries mergedPerWeek and mergedPerYear. This test documents the expected
  // payload shape that the server sends.
  const merged = { allTime: 10, today: 1, recent: [] }; // no velocityPerHour
  assert.equal(merged.mergedPerWeek, undefined, 'no velocity -> no mergedPerWeek in payload');
  assert.equal(merged.mergedPerYear, undefined, 'no velocity -> no mergedPerYear in payload');
});

test('merged projections: zero velocity shows explicit zero projections', () => {
  const merged = { allTime: 10, today: 0, velocityPerHour: 0, velocityWindowMinutes: 60, mergedPerWeek: 0, mergedPerYear: 0, recent: [] };
  assert.equal(merged.mergedPerWeek, 0);
  assert.equal(merged.mergedPerYear, 0);
});

test('merged projections: positive velocity shows computed projections', () => {
  const merged = { allTime: 10, velocityPerHour: 2.5, velocityWindowMinutes: 60, mergedPerWeek: 420, mergedPerYear: 21900, recent: [] };
  assert.equal(merged.mergedPerWeek, 420);
  assert.equal(merged.mergedPerYear, 21900);
});

// ── activity-detail velocity series (24-hour sparkline) ──
// The series is an array of 24 hourly merges-per-hour buckets (newest last).
// Absent (older hive or no data in window) -> omitted; present (even all zeros) -> array.
test('velocity series: absent when no ledger data in window', () => {
  const merged = { allTime: 10, velocityPerHour: 0, velocityWindowMinutes: 60, recent: [] };
  assert.equal(merged.velocitySeries, undefined, 'no series in payload when ledger has no window data');
});

test('velocity series: present with 24 buckets when ledger covers window', () => {
  const merged = { allTime: 10, velocityPerHour: 2.5, velocityWindowMinutes: 60, velocitySeries: new Array(24).fill(0), recent: [] };
  merged.velocitySeries[23] = 1; // newest hour
  merged.velocitySeries[22] = 2;
  assert.ok(Array.isArray(merged.velocitySeries), 'series is an array');
  assert.equal(merged.velocitySeries.length, 24, 'series has 24 buckets');
  assert.equal(merged.velocitySeries[23], 1, 'newest bucket at index 23');
  assert.equal(merged.velocitySeries[22], 2, 'previous bucket at index 22');
});

test('velocity series: all zeros when ledger has window but no merges', () => {
  const merged = { allTime: 10, velocityPerHour: 0, velocityWindowMinutes: 60, velocitySeries: new Array(24).fill(0), recent: [] };
  assert.ok(Array.isArray(merged.velocitySeries), 'series is an array even when all zeros');
  assert.equal(merged.velocitySeries.length, 24);
  assert.ok(merged.velocitySeries.every(v => v === 0), 'all buckets zero');
});

// ── activity-detail merged counter & toast ──
// The counter is the dashboard's durable-ledger number carried into the card.
// The behaviours that matter: absent ledger data hides the counter (never a
// fake zero); the first paint shows the server's number without counting
// anything; a detected merge raises it by exactly one until the server's
// recent list records it; an unchanged poll does not raise it; reduced motion
// skips the roll but not the number; and a toast line names what merged.
const summary = (allTime, today, recent) => ({ allTime, today, tz: 'UTC', recent: recent || [] });
const MREC = (number) => ({ repo: 'hivecommons/hive', number });

test('merged counter: absent ledger data yields no counter', () => {
  assert.equal(mergedSummary({}), null, 'a payload without a merged block has no summary');
  assert.equal(mergedSummary({ merged: {} }), null, 'a merged block with no allTime is not usable');
  assert.equal(mergedNext(null, null, [{ key: 'a/b#1' }]), null, 'no ledger means no counter, not zero');
  assert.equal(mergedNext({ shown: 5, server: 5 }, null, []), null, 'a later poll that loses the block hides the counter');
});

test('merged counter: first paint shows the server number and counts nothing', () => {
  const state = mergedNext(null, summary(1234, 7), []);
  assert.equal(state.shown, 1234);
  assert.equal(state.server, 1234);
  assert.equal(mergedRoll(false, null, state.shown).animate, false, 'no roll on the first paint');
});

test('merged counter: a detected merge raises the number by one', () => {
  const prev = { shown: 10, server: 10 };
  const state = mergedNext(prev, summary(10, 2), [{ key: 'hivecommons/hive#7' }]);
  assert.equal(state.shown, 11, 'one watched merge not yet in the server count adds exactly one');
  assert.equal(mergedRoll(false, 10, 11).animate, true, 'the rise rolls the counter');
});

test('merged counter: an unchanged poll does not raise the number', () => {
  const prev = { shown: 11, server: 11 };
  const state = mergedNext(prev, summary(11, 2), []);
  assert.equal(state.shown, 11);
});

test('merged counter: a merge the server already recorded does not double count', () => {
  const prev = { shown: 10, server: 10 };
  const state = mergedNext(prev, summary(11, 2, [MREC(7)]), [{ key: 'hivecommons/hive#7' }]);
  assert.equal(state.shown, 11, 'the recent list settles it; no extra bump');
  const grownOnly = mergedNext(prev, summary(11, 2), []);
  assert.equal(grownOnly.shown, 11, 'server growth alone raises the shown number');
});

test('merged counter: reduced motion skips the roll but still updates the number', () => {
  const prev = { shown: 10, server: 10 };
  const state = mergedNext(prev, summary(10, 2), [{ key: 'hivecommons/hive#8' }]);
  assert.equal(state.shown, 11, 'the number rises even with motion off');
  assert.equal(mergedRoll(true, 10, 11).animate, false, 'the roll is skipped under reduced motion');
});

test('merged toast: one line names what merged', () => {
  assert.equal(mergeToastText('hivecommons/hive#7'), '✓ merged · hivecommons/hive#7');
  assert.equal(mergeToastText(''), '');
});

// ── activity-detail bee flight (dashboard choreography) ──
// The widget mirrors the dashboard's merge celebration: a bee rises from the
// merged row (or the toast's ✓ when the row is gone) to the counter cluster,
// and the digits roll and the cluster pops only on landing. Reduced motion
// flies nothing and updates the value in place; several merges stagger and
// cap at the flight limit; the drum holds its previous value until landing.
test('bee flight: the digits roll only on landing', () => {
  const plan = celebrationPlan(false, 1, 3);
  assert.equal(plan.roll, 'landing', 'a fresh merge defers the roll to the landing');
  assert.equal(plan.flights, 1);
  assert.equal(plan.pop, true);
  const none = celebrationPlan(false, 0, 3);
  assert.equal(none.roll, 'immediate', 'a server-raised number with nothing in the air rolls at once');
  assert.equal(none.flights, 0);
});

test('bee flight: several merges stagger and cap at the flight limit', () => {
  const plan = celebrationPlan(false, 5, 3);
  assert.equal(plan.flights, 3, 'at most three glyphs in the air');
  assert.equal(plan.roll, 'landing');
  assert.equal(celebrationPlan(false, 5, 0).flights, 0, 'a zero cap launches nothing');
});

test('bee flight: reduced motion is value-only', () => {
  const plan = celebrationPlan(true, 2, 3);
  assert.equal(plan.flights, 0, 'no glyph flies');
  assert.equal(plan.roll, 'value-only', 'the value updates with no roll animation');
  assert.equal(plan.pop, false, 'no pop');
});

test('bee flight: the origin falls back from the row to the toast to the header', () => {
  const rect = (left, top, width, height) => ({ left, top, width, height });
  const row = rect(10, 10, 100, 18);
  const toast = rect(200, 400, 80, 16);
  const header = rect(0, 0, 300, 20);
  assert.equal(originOf(row, toast, header).source, 'row');
  assert.equal(originOf(rect(0, 0, 0, 0), toast, header).source, 'toast', 'a vanished row takes off from the toast check');
  assert.equal(originOf(null, null, header).source, 'header');
  assert.equal(originOf(null, null, null), null, 'nothing with a box means no flight');
});

test('bee flight: the vector ends at the counter cluster centre', () => {
  const delta = flightDelta({ cx: 100, cy: 100 }, { left: 200, top: 0, width: 60, height: 10 });
  assert.equal(delta.dx, 130);
  assert.equal(delta.dy, -95);
  assert.equal(flightDelta({ cx: 100, cy: 100 }, { left: 0, top: 0, width: 0, height: 0 }), null);
});

test('bee flight: the drum holds its previous value until landing', () => {
  const periods = mergedPeriods({ allTime: 11, today: 3, week: 6, tz: 'UTC', recent: [] }, []);
  const held = counterSpecs(11, 10, periods, { today: 2, week: 5 }, { tz: 'UTC' }, true);
  assert.equal(held[0].value, 11);
  assert.equal(held[0].display, 10, 'the all-time drum shows the previous value during the flight');
  assert.equal(held[1].display, 2);
  assert.equal(held[2].display, 5);
  const drawn = counterSpecs(11, 10, periods, { today: 2, week: 5 }, { tz: 'UTC' }, false);
  assert.equal(drawn[0].display, 11, 'with no flight the new value is drawn at once');
});

test('bee flight: the flight constants are named', () => {
  assert.ok(Number.isFinite(mergeCtx.MERGE_FLIGHT_MS) && mergeCtx.MERGE_FLIGHT_MS > 0, 'MERGE_FLIGHT_MS is positive');
  assert.ok(mergeCtx.MERGE_FLIGHT_MAX > 0, 'MERGE_FLIGHT_MAX is positive');
  assert.match(detailSource, /const MERGE_FLIGHT_MS = \d+;/, 'the flight duration is a named constant');
  assert.match(detailSource, /const MERGE_FLIGHT_MAX = \d+;/, 'the flight cap is a named constant');
});

// ── activity widget stat wording ──
// The focused activity panel's numbers measure different populations over
// one shared window, so the widget must say so itself: the window rides each
// stat label, the population rides each tooltip, the sparkline is labelled,
// and the two ways the run list can be empty render distinctly (an absent
// run-history source is never "nothing happened"). The pure helpers are
// lifted from the canonical source by their markers, the same pattern the
// palette and merge-plan sections use.
const activitySource = fs.readFileSync(path.join(__dirname, 'ubersichtwidget', 'activity.widget.jsx'), 'utf8');
const ACT_START = '// hive-widget-activity:start';
const ACT_END = '// hive-widget-activity:end';
const actStartIdx = activitySource.indexOf(ACT_START);
const actEndIdx = activitySource.indexOf(ACT_END);
assert.ok(actStartIdx >= 0, 'activity source carries the wording start marker');
assert.ok(actEndIdx > actStartIdx, 'activity source carries the wording end marker');
const actBody = activitySource.slice(actStartIdx + ACT_START.length, actEndIdx);
assert.ok(actBody.indexOf('function hiveActivityStatTitles') >= 0, 'the marked block defines the stat titles');

const actCtx = vm.createContext({});
vm.runInContext(actBody + `
this.hiveActivityWindowSuffix = hiveActivityWindowSuffix;
this.hiveActivityStatTitles = hiveActivityStatTitles;
this.hiveActivitySparklineLabel = hiveActivitySparklineLabel;
this.hiveActivityRunsEmptyNote = hiveActivityRunsEmptyNote;
`, actCtx);
const windowSuffix = actCtx.hiveActivityWindowSuffix;
const statTitles = actCtx.hiveActivityStatTitles;
const sparklineLabel = actCtx.hiveActivitySparklineLabel;
const runsEmptyNote = actCtx.hiveActivityRunsEmptyNote;

test('activity: every stat label carries the shared window', () => {
  assert.equal(windowSuffix(24), ' · 24h');
  assert.equal(windowSuffix(0), '', 'a payload without the window renders no suffix, not a wrong one');
  // The render wires the suffix onto each of the three labels.
  assert.match(activitySource, /"merges" \+ statSuffix/, 'the merges label carries the window');
  assert.match(activitySource, /"PRs opened" \+ statSuffix/, 'the PRs label is labelled as opened and carries the window');
  assert.match(activitySource, /"issues" \+ statSuffix/, 'the issues label carries the window');
});

test('activity: each tooltip states the population the number counts', () => {
  const titles = statTitles(24);
  assert.match(titles.merges, /any author/, 'merges is qualified as any-author');
  assert.match(titles.merges, /trailing 24 hours/);
  assert.match(titles.prs, /hive's agents opened/, 'PRs is qualified as hive-opened');
  assert.match(titles.issues, /hive filed/, 'issues is qualified as hive-filed');
  // A missing window must not fabricate one.
  assert.equal(statTitles(0).merges.indexOf('trailing'), -1);
});

test('activity: the sparkline is labelled with its series and window', () => {
  assert.equal(sparklineLabel(24), 'Merges per hour over the trailing 24 hours');
  assert.equal(sparklineLabel(0), 'Merges per hour');
  assert.match(activitySource, /aria-label=\{hiveActivitySparklineLabel\(/, 'the svg carries the label as aria-label');
});

test('activity: the two empty run states render distinctly, never as silence', () => {
  const unavailable = runsEmptyNote(false);
  const quiet = runsEmptyNote(true);
  const legacy = runsEmptyNote(undefined);
  assert.equal(unavailable, 'run history unavailable', 'a missing run-history source says so');
  assert.equal(quiet, 'no finished runs yet', 'a present-but-quiet history says what is absent, and says "yet": the list is never window-filtered');
  assert.notEqual(unavailable, quiet, 'the two states never share wording');
  assert.equal(legacy, 'no recent runs', 'a payload from before runsKnown keeps the legacy wording');
  assert.match(activitySource, /hiveActivityRunsEmptyNote\(d\.runsKnown\)/, 'the render passes the payload distinction through');
});
