// The Throughput section's Flow panel (hivecommons/hive#28692): what the hive
// produces, works on and merges, against the targets the owner set.
//
// Served on its own and loaded by static-src/js/throughput.js when the section
// first comes into view. It draws `flow` of GET /api/stage-tracker and counts
// nothing itself. The markup is built once and a refresh only changes texts,
// so it cannot move the page, take the focus or undo what somebody types.
(function (root) {
  'use strict';

  var API = '/api/config/governor/flow-balance';
  var TARGETS = ['merges_per_hour_min', 'merges_per_hour_max', 'open_items_max', 'waiting_for_person_max'];
  var TARGET_MAX = 10000; // config.FlowTargetMax
  var LINE_W = 240, LINE_H = 28;
  var UNKNOWN = '–';

  function known(v) { return typeof v === 'number' && isFinite(v); }
  function num(v) { return known(v) ? String(v) : UNKNOWN; }
  function list(v) { return Array.isArray(v) ? v.map(Number).filter(isFinite) : []; }
  function when(iso) {
    var at = new Date(iso);
    return isNaN(at) ? UNKNOWN : at.toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
  }

  // Pure: every text of the panel for one stage-tracker answer. An answer
  // without the numbers gives dashes, never zeros.
  function view(d) {
    var flow = (d && d.flow) || {}, c = flow.control || {}, s = c.stages || {}, advice = c.advice || null, has = !!flow.control;
    var opened = has ? c.by_producers + c.by_people + c.by_unknown : null;
    var open = has && known(d.open_issues) && known(d.open_prs) ? d.open_issues + d.open_prs : null;
    var out = {
      produced: num(opened) + ' opened in the last hour',
      producedBy: has ? c.by_producers + ' by producers, ' + c.by_people + ' by people' + (c.by_unknown ? ', ' + c.by_unknown + ' not known yet' : '') : '',
      working: num(open) + ' open',
      workingBy: has && open != null ? d.open_issues + ' issues, ' + d.open_prs + ' pull requests. Checks ' + num(s.ci) + ', review ' + num(s.review) + ', waiting for a person ' + num(s.person) + ', stuck ' + num(s.stuck) : '',
      merged: num(has ? c.merged_hour : null) + ' merged in the last hour',
      mergedBy: has ? c.merged_recent + ' in the last ' + c.recent_minutes + ' minutes. ' + c.merged_average + ' per hour on average ' + (c.average_since ? 'since ' + when(c.average_since) : 'over 24 hours') : '',
      limit: 'Limiting stage: ' + (advice && advice.limit ? advice.limit.line : 'not known yet.'),
      advice: !has ? 'Reading the numbers…' : advice ? 'Advice: ' + advice.line + (advice.until ? ' Until ' + when(advice.until) + '.' : '') : 'Advice is off.',
      changes: ((advice && advice.changes) || []).map(function (x) { return x.agent + ' from ' + x.from + ' to ' + x.to; }).join(', '),
      openHint: has && !(c.targets || {}).open_items_max && c.open_items_max ? 'now ' + c.open_items_max + ', the governor\u2019s surge threshold' : '',
      lines: { produced: list(flow.produced_series), working: list(c.open_series), merged: list(((d && d.merged) || {}).velocity_series) },
      targets: c.targets || {}, enabled: has ? c.enabled !== false : true,
    };
    if (out.changes) out.changes = 'How often they would run: ' + out.changes + '.';
    if (has && !advice) out.limit = '';
    return out;
  }

  // Pure: the form's texts as targets, or what is wrong with them.
  function targetsOf(values) {
    var out = {};
    for (var i = 0; i < TARGETS.length; i++) {
      var raw = String(values[TARGETS[i]] || '').trim(), n = raw === '' ? 0 : Number(raw);
      if (!Number.isInteger(n) || n < 0 || n > TARGET_MAX) return { error: 'Use whole numbers from 0 to ' + TARGET_MAX + '. Empty means no target.' };
      out[TARGETS[i]] = n;
    }
    if (out.merges_per_hour_max && out.merges_per_hour_max < out.merges_per_hour_min) return { error: 'The higher number of merges per hour is below the lower one.' };
    return { targets: out };
  }

  function gauge(title, name, tip) {
    return '<div class="flow-gauge" title="' + tip + '"><h4>' + title + '</h4><div class="flow-big" data-flow="' + name + '"></div>'
      + '<div class="flow-small" data-flow="' + name + 'By"></div><div class="flow-line" data-flow-line="' + name + '"></div></div>';
  }
  function field(name, label) { return '<label>' + label + ' <input type="number" min="0" max="' + TARGET_MAX + '" step="1" inputmode="numeric" name="' + name + '"></label>'; }
  function markup() {
    return '<div class="flow-head"><h3 class="flow-title">Flow</h3>'
      + '<label title="Off: the panel shows the numbers and suggests nothing"><input type="checkbox" name="enabled"> Give advice</label></div>'
      + '<div class="flow-gauges">'
      + gauge('Producing', 'produced', 'Issues opened in the watched repositories. The line is per hour over the last 24 hours.')
      + gauge('Working', 'working', 'Everything open now. The line is the open items over the last 24 hours.')
      + gauge('Merging', 'merged', 'Pull requests merged, by anyone. The line is per hour over the last 24 hours.')
      + '</div><form class="flow-form" novalidate>'
      + field('merges_per_hour_min', 'Merges per hour, from') + field('merges_per_hour_max', 'to')
      + field('open_items_max', 'Open items, at most') + field('waiting_for_person_max', 'Waiting for a person, at most')
      + '<button type="submit" class="hv-btn btn-primary btn-sm">Save targets</button>'
      + '<button type="button" class="hv-btn btn-secondary btn-sm" data-flow-since title="Count the average merge rate from this moment on">Start the average now</button>'
      + '</form><p class="flow-note" role="status" data-flow-note></p>'
      // Last, so a longer sentence moves nothing in the panel.
      + '<p data-flow="limit"></p><p data-flow="advice"></p><p data-flow="changes"></p>';
  }

  function setText(el, text) { if (el && el.textContent !== text) el.textContent = text; }

  function send(card, body, done) {
    var state = card._flow;
    if (state.busy) return;
    state.busy = true;
    state.ok = false;
    say(card, 'Saving…');
    fetch(API, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) }).then(function (r) {
      return r.json().catch(function () { return {}; }).then(function (answer) {
        if (!r.ok) throw new Error(answer.error || 'the hive answered ' + r.status);
        done(answer);
        say(card, 'Saved. The advice follows with the next refresh.');
        state.ok = true;
      });
    }).catch(function (err) {
      say(card, 'Not saved: ' + err.message);
    }).then(function () { state.busy = false; });
  }
  function say(card, text) { card._flow.said = text; note(card); }
  function note(card) {
    var st = card._flow;
    setText(card.querySelector('[data-flow-note]'), st.said || (!st.owner ? 'Only the owner can change the targets.' : st.hint ? 'Open items, at most: ' + st.hint + '.' : ''));
  }

  function build(card) {
    card.innerHTML = markup();
    card._flow = { lines: {}, dirty: false, busy: false, said: '', hint: '', owner: false, saved: null };
    var form = card.querySelector('form'), box = card.querySelector('[name="enabled"]');
    form.addEventListener('input', function () { card._flow.dirty = true; });
    form.addEventListener('submit', function (e) {
      e.preventDefault();
      var values = {};
      TARGETS.forEach(function (n) { values[n] = form.elements[n].validity && form.elements[n].validity.badInput ? 'x' : form.elements[n].value; });
      var got = targetsOf(values);
      if (got.error) { say(card, got.error); return; }
      send(card, { targets: got.targets }, function (answer) { card._flow.dirty = false; card._flow.saved = { targets: answer.targets || got.targets }; });
    });
    box.addEventListener('change', function () {
      var on = box.checked;
      send(card, { enabled: on }, function () { card._flow.enabled = on; });
    });
    card.querySelector('[data-flow-since]').addEventListener('click', function () {
      // The hive refuses a start in its own future, and the clocks may differ.
      send(card, { average_since: new Date(Date.now() - 60000).toISOString().replace(/\.\d+Z$/, 'Z') }, function () {});
    });
  }

  // Draws one answer; null draws dashes. Called on every refresh.
  function update(card, d) {
    if (!card._flow) build(card);
    var v = view(d), st = card._flow, form = card.querySelector('form'), box = card.querySelector('[name="enabled"]');
    ['produced', 'producedBy', 'working', 'workingBy', 'merged', 'mergedBy', 'limit', 'advice', 'changes'].forEach(function (n) { setText(card.querySelector('[data-flow="' + n + '"]'), v[n]); });
    Object.keys(v.lines).forEach(function (n) {
      var series = v.lines[n], key = series.join();
      if (st.lines[n] === key) return;
      st.lines[n] = key;
      card.querySelector('[data-flow-line="' + n + '"]').innerHTML = series.length > 1 && root.renderSparkline
        ? root.renderSparkline(null, series, { width: LINE_W, height: LINE_H, min: 0, color: 'var(--text-muted)', dot: false, id: 'flow-panel:' + n, label: n + ', last 24 hours' }) : '';
    });
    st.owner = root._hiveRole === 'owner';
    st.hint = v.openHint;
    form.querySelectorAll('input, button').forEach(function (el) { el.disabled = !st.owner; });
    box.disabled = !st.owner;
    // The boxes follow the hive until somebody types in them. An answer built
    // before a save still has the old targets, so the saved ones stand until
    // an answer agrees.
    var active = document.activeElement, same = function (a, b) { return TARGETS.every(function (n) { return (a[n] || 0) === (b[n] || 0); }); };
    if (st.saved && same(st.saved.targets, v.targets)) st.saved = null;
    if (d && st.ok && !st.saved) { st.ok = false; st.said = ''; }
    if (d && !st.dirty && !form.contains(active)) {
      var shown = st.saved ? st.saved.targets : v.targets;
      TARGETS.forEach(function (n) { var text = shown[n] ? String(shown[n]) : ''; if (form.elements[n].value !== text) form.elements[n].value = text; });
    }
    if (st.enabled === v.enabled) st.enabled = undefined;
    if (d && !st.busy) box.checked = st.enabled === undefined ? v.enabled : st.enabled;
    note(card);
  }

  var api = { view: view, targetsOf: targetsOf, update: update, markup: markup };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.HiveFlowPanel = api;
})(typeof window !== 'undefined' ? window : this);
