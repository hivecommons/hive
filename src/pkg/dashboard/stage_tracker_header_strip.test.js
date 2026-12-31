// The activity monitor's header: what the health line and the merged strip
// say (hivecommons/hive#28903).
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const src = name => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8');
const line = { hidden: true, innerHTML: '' };
const ctx = vm.createContext({
  esc: v => String(v).replace(/"/g, '&quot;'), document: { getElementById: () => line, addEventListener: () => {} }, _stageTrackerFilter: {},
  formatNumber: v => v.toLocaleString('en-US'),
});
vm.runInContext(['tracker-waiting', 'tracker-health', 'tracker-merged'].map(src).join('\n'), ctx);

const health = { moving: 55, checking: 2, your_turn: 5, decisions: { 'pr-security': 2, 'issue-choice': 2 }, parked: 1, waiting_outside: 24, owner_waits: { 'owner-only-step': 1 }, parked_outside: 4, stuck: 1 };
const payload = { health, your_turn: { count: 5, items: [{}, {}, {}, {}, {}] } };
const words = html => html.replace(/<[^>]*>/g, ' ').replace(/\s+/g, ' ').trim();

test('the line says Your turn with the button\'s number, and no Checking', () => {
  ctx.stageTrackerRenderHealth(payload);
  assert.equal(words(line.innerHTML), 'Moving 55 · Your turn 5 · Waiting on something else 24 · Stuck 1');
  assert.match(line.innerHTML, /title="Decisions that wait for you: security 2, choice 2, still parked on GitHub 1\. /);
  assert.match(line.innerHTML, /title="Includes: a step only you can take 1, parked on GitHub with no question for you 4\. /);
  assert.match(line.innerHTML, /title="Includes 2 the hive is checking again\. /);
  assert.match(line.innerHTML, /ham-health__part--attention"[^>]*>Stuck 1</);
  ctx.stageTrackerRenderHealth(Object.assign({}, payload, { your_turn: { count: 3, items: [{}, {}, {}] } }));
  assert.match(words(line.innerHTML), /Your turn 3 /, 'the number is the one the button reads');
});

test('pressing Your turn is pressing the button, and the two light up together', () => {
  const pressed = () => /data-arg0="waitingOnYou" data-arg1="toggle" aria-pressed="(\w+)"/.exec(line.innerHTML)[1];
  ctx.stageTrackerRenderHealth(payload);
  assert.equal(pressed(), 'false');
  ctx._stageTrackerFilter.waitingOnYou = true;
  ctx.stageTrackerRenderHealth(payload);
  assert.equal(pressed(), 'true');
  ctx._stageTrackerFilter.waitingOnYou = false;
});

test('a count shows the rows the server put in it', () => {
  assert.equal(ctx.stageTrackerHealthMatch({ health_group: 'moving' }, 'moving'), true);
  assert.equal(ctx.stageTrackerHealthMatch({ health_group: 'stuck' }, 'moving'), false);
  assert.equal(ctx.stageTrackerHealthMatch({}, ''), false);
});

const merged = extra => ctx.stageTrackerMergedText(ctx.stageTrackerMergedNext({}, { merged: Object.assign({ all_time: 10, velocity_per_hour: 23, velocity_window_minutes: 60 }, extra) }, [], 0), 0, 0);

test('the average names the hours it covers', () => {
  const day = merged({ average_per_hour: 26.42, average_hours: 24 });
  assert.equal(day.averageText, '26.4/hr 24h avg');
  assert.equal(day.averageTip, 'Average merges per hour · past 24 hours');
  assert.match(day.title, /\n23\.0\/hr · Merges per hour · trailing 60 min\n26\.4\/hr · Average merges per hour · past 24 hours/);
  const young = merged({ average_per_hour: 0.75, average_hours: 4 });
  assert.equal(young.averageText, '0.8/hr 4h avg');
  assert.equal(young.averageTip, 'Average merges per hour · past 4 hours, all this hive has recorded so far; it becomes a 24 hour average');
  assert.equal(merged({}).averageText, '', 'an older hive sends none');
  assert.equal(merged({ average_per_hour: 0, average_hours: 24 }).averageText, '0.0/hr 24h avg');
  assert.equal(day.projectionWeekText, '3,864/wk', 'the projections still come from the last hour');
});
