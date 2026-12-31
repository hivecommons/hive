// The Throughput section's Flow panel (hivecommons/hive#28692). The top level
// is four numbers, one sentence, one switch and the Your turn list, and works
// with nothing set. Everything else is in "Details", closed until somebody opens it.
//
// Served on its own and loaded by static-src/js/throughput.js when the section
// first comes into view. It draws `flow` of GET /api/stage-tracker, the hive's
// own reading of whichever forge the work is on, and counts nothing itself.
// The markup is built once and a refresh only changes texts, so it cannot move
// the page, take the focus or undo what somebody types.
(function (root) {
  'use strict';

  var API = '/api/config/governor/flow-balance';
  var WEIGHTS_API = '/api/producers/repo-weights';
  var TARGETS = ['merges_per_hour_min', 'merges_per_hour_max', 'in_work_max', 'waiting_for_person_max'];
  var TARGET_MAX = 10000; // config.FlowTargetMax
  var LINE_W = 240, LINE_H = 28;
  var REPOS_SHOWN = 5; // #28989: the first five, then "and N more"
  var UNKNOWN = '–';
  var TURN_HEIGHT = 384, TURN_MIN = 72; // px, the list scrolls inside
  var TURN_RESULT_MS = 300000; // how long the result of an approval stays
  var RECOMMENDS = { 'approve': 'approve', 'send-back': 'send it back', 'hold': 'hold', 'close': 'close it', 'needs-owner': 'needs the owner' };
  // The Details line the panel builds from flow.control.not_moving (#28745).
  var notMovingPrefix = 'Not moving: ';

  function known(v) { return typeof v === 'number' && isFinite(v); }
  function num(v) { return known(v) ? String(v) : UNKNOWN; }
  function list(v) { return Array.isArray(v) ? v.map(Number).filter(isFinite) : []; }
  function when(iso) {
    var at = new Date(iso);
    return isNaN(at) ? UNKNOWN : at.toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
  }

  // Pure: the merge target in words, "" with none.
  function range(t) {
    var low = t.merges_per_hour_min, high = t.merges_per_hour_max;
    return low && high ? low + ' to ' + high : low ? 'at least ' + low : high ? 'at most ' + high : '';
  }

  // Pure: the Details line about the forge request budget, what is left and
  // when it resets (left out when the forge does not say); "" when the forge
  // reports none.
  function budgetLine(b) {
    if (!b) return '';
    var left = 'Forge requests: ' + num(b.remaining) + ' of ' + num(b.limit) + ' left';
    var at = b.reset_at ? new Date(b.reset_at) : null;
    return at && !isNaN(at) ? left + '. They go on at ' + when(b.reset_at) + '.' : left + '.';
  }

  // Pure: a duration the server sends as nanoseconds, in the panel's words:
  // "45 m", "2 h", "3 d". "" with none or 0.
  function age(ns) {
    var minutes = Math.floor(Number(ns) / 6e10);
    if (!isFinite(minutes) || minutes <= 0) return '';
    if (minutes < 60) return minutes + ' m';
    var hours = Math.floor(minutes / 60);
    if (hours < 48) return hours + ' h';
    return Math.floor(hours / 24) + ' d';
  }

  // Pure: the "Not moving" line's parts, in the order the panel words them
  // (#28745). A reason with 0 is not shown; with none, the line is not there.
  // Each part opens the activity monitor on the rows behind its number.
  function notMoving(nm) {
    if (!nm) return [];
    var n = function (k) { return Number(nm[k]) || 0; };
    var parts = [];
    if (n('ready_not_merging')) parts.push({ key: 'ready-not-merging', words: n('ready_not_merging') + ' ready but not merging' + (age(nm.oldest_ready) ? ', oldest ' + age(nm.oldest_ready) : '') });
    if (n('conflicts')) parts.push({ key: 'conflicts', words: n('conflicts') + (n('conflicts') === 1 ? ' conflict' : ' conflicts') });
    if (n('failed_checks')) parts.push({ key: 'failed-checks', words: n('failed_checks') + (n('failed_checks') === 1 ? ' failed check' : ' failed checks') });
    if (n('ai_credit_line')) parts.push({ key: 'ai-credit-line', words: n('ai_credit_line') + (n('ai_credit_line') === 1 ? ' AI credit line' : ' AI credit lines') });
    if (n('duplicates')) parts.push({ key: 'duplicates', words: n('duplicates') + (n('duplicates') === 1 ? ' duplicate change' : ' duplicate changes') });
    if (n('disconnected')) parts.push({ key: 'disconnected', words: n('disconnected') + (n('disconnected') === 1 ? ' parked after a worker disconnected' : ' parked after workers disconnected') });
    return parts;
  }

  // Pure: where a statement is from, and when it was read. Whatever says
  // too much, under, over or the limit goes through here.
  function sourceOf(source, at) { return source ? source + (at ? ' Read ' + when(at) + '.' : '') : ''; }

  // Pure: a time window the server sends as minutes, in the panel's words:
  // "45 minutes", "1 hour", "24 hours".
  function spanWords(minutes) {
    var m = Math.round(Number(minutes) || 0);
    if (m > 0 && m % 60 === 0) { var h = m / 60; return h === 1 ? '1 hour' : h + ' hours'; }
    return m === 1 ? '1 minute' : m + ' minutes';
  }

  // Pure: one input of a repository's weight, as a sentence with its source:
  // the measure, the time it covers, the sample size, the record it is from
  // and when it was worked out (#28911's rule). A figure the endpoint gives
  // no source for says so; the panel makes none up.
  function figureWords(f) {
    if (!f) return '';
    if (!f.record) return (f.measure || f.key || 'this figure') + ': source not given';
    var words = f.measure + ': ' + (f.value != null ? num(f.value) + (f.unit ? ' ' + f.unit : '') : 'at ' + when(f.at));
    if (f.window_minutes) words += ' over the last ' + spanWords(f.window_minutes);
    if (f.samples != null) words += ', ' + f.samples + (f.samples === 1 ? ' sample' : ' samples');
    return words + '. From ' + f.record + (f.as_of ? ', worked out at ' + when(f.as_of) : '') + '.';
  }

  // Pure: the source text of one repository's line. Every input is listed;
  // with none, the panel says so rather than staying quiet, so a line with a
  // reason never lacks source text (#28989).
  function repoSource(r) {
    var parts = ((r && r.inputs) || []).map(figureWords).filter(Boolean);
    return parts.length ? parts.join(' ') : 'source not given';
  }

  // Pure: one repository's line for the list Producing opens (#28989): its
  // name, its share in words, the endpoint's own reason, and the source
  // behind it. The share is a share of the whole hive; when what was really
  // opened in the last hour differs from the aim, the line says both. The
  // panel works out no share, reason or rank of its own.
  function repoLine(r, on) {
    var share = '';
    if (r && r.share != null) {
      share = Math.round(r.share * 100) + '%';
      var opened = r.issues_opened_share;
      if (on && opened != null && Math.round(opened * 100) !== Math.round(r.share * 100))
        share = 'aims for ' + share + ', ' + Math.round(opened * 100) + '% of the last hour\u2019s issues';
    }
    return { repo: (r && r.repo) || '', share: share, reason: (r && r.reason) || '', source: repoSource(r) };
  }

  // Pure: the texts of the list Producing opens (#28989). `a` is the last
  // answer of GET /api/producers/repo-weights: undefined while it is being
  // read, null when the hive gave none, the answer itself otherwise. The
  // order is the endpoint's, a share of 0 is listed, and with one repository
  // there is nothing to compare, so it does not open.
  function reposView(a) {
    var none = a == null, repos = none ? [] : a.repos || [], on = !none && a.state === 'on';
    var lead;
    if (none) lead = a === undefined ? 'Reading where producers work\u2026' : 'The hive has not said where producers work yet.';
    else {
      lead = a.message || '';
      if (a.state === 'off') lead += ' The shares are what the weights would do.';
      if (a.as_of) lead += ' Worked out at ' + when(a.as_of) + '.';
    }
    return {
      canOpen: none || repos.length > 1,
      heading: 'Where producers work now',
      lead: lead,
      lines: repos.map(function (r) { return repoLine(r, on); }),
      more: Math.max(0, repos.length - REPOS_SHOWN),
    };
  }

  // Pure: every text of the panel for one stage-tracker answer. An answer
  // without the numbers gives dashes, never zeros.
  function view(d) {
    var flow = (d && d.flow) || {}, c = flow.control || {}, s = c.stages || {}, advice = c.advice || null, has = !!flow.control, target = c.targets_in_force || {};
    var opened = has ? c.by_producers + c.by_people + c.by_unknown : null;
    var open = has && known(d.open_issues) && known(d.open_prs) ? d.open_issues + d.open_prs : null;
    var merged = has ? c.merged_hour : null;
    // The Throughput chip's own middle number and line (tracker-flow.js), so the
    // two cannot disagree.
    var working = d && d.health && known(d.health.moving) ? d.health.moving : null;
    var changes = ((advice && advice.changes) || []).map(function (x) { return x.agent + ' from ' + x.from + ' to ' + x.to; }).join(', ');
    var stuck = notMoving(c.not_moving);
    return {
      produced: num(opened) + ' per hour',
      working: num(working) + ' in work',
      open: num(open) + ' items',
      merged: num(merged) + ' per hour',
      mergedOutside: known(merged) && !!(target.merges_per_hour_min && merged < target.merges_per_hour_min || target.merges_per_hour_max && merged > target.merges_per_hour_max),
      mergedSource: has ? sourceOf(num(merged) + ' merged in the last hour, from the hive\u2019s record of merges.' + (range(target) ? ' The target is ' + range(target) + '.' : ''), d.generated_at) : '',
      say: has ? (c.say || {}).line || '' : 'Reading the numbers…',
      source: has ? sourceOf((c.say || {}).source, d.generated_at) : '',
      notMoving: stuck,
      details: !has ? [] : [
        (c.say || {}).source ? 'How we know: ' + sourceOf(c.say.source, d.generated_at) : '',
        'Opened in the last hour: ' + c.by_producers + ' by producers, ' + c.by_people + ' by people' + (c.by_unknown ? ', ' + c.by_unknown + ' not known yet' : '') + '.',
        open == null ? '' : 'Open now: ' + d.open_issues + ' issues and ' + d.open_prs + ' changes, also those on hold or blocked. In work ' + num(working) + ': ready ' + num(s.ready) + ', being worked on ' + num(s.working) + ', in checks ' + num(s.ci) + ', in review ' + num(s.review) + ', merging ' + num(s.merging) + '. Not in work: waiting for a person ' + num(s.person) + ', stuck ' + num(s.stuck) + '.',
        stuck.length ? notMovingPrefix + stuck.map(function (p) { return p.words; }).join('. ') + '.' : '',
        'Merged: ' + c.merged_recent + ' in the last ' + c.recent_minutes + ' minutes. ' + c.merged_average + ' per hour on average ' + (c.average_since ? 'since ' + when(c.average_since) : 'over 24 hours') + '.',
        budgetLine(c.forge_budget),
        advice && advice.limit ? 'What limits the flow: ' + advice.limit.line : '',
        advice ? advice.line + (advice.until ? ' Until ' + when(advice.until) + '.' : '') : '',
        changes ? 'How often they would run: ' + changes + '.' : '',
      ].filter(Boolean),
      lines: { produced: list(flow.produced_series), working: list(flow.moving_series).concat(working == null ? [] : [working]), open: list(c.open_series).concat(open == null ? [] : [open]), merged: list(((d && d.merged) || {}).velocity_series) },
      turn: Array.isArray(c.your_turn) ? c.your_turn : null,
      targets: c.targets || {}, target: target, targetWords: range(target), enabled: has ? c.enabled !== false : true,
    };
  }

  // Pure: the form's texts as targets, or what is wrong with them.
  function targetsOf(values) {
    var out = {};
    for (var i = 0; i < TARGETS.length; i++) {
      var raw = String(values[TARGETS[i]] || '').trim(), n = raw === '' ? 0 : Number(raw);
      if (!Number.isInteger(n) || n < 0 || n > TARGET_MAX) return { error: 'Use whole numbers from 0 to ' + TARGET_MAX + '. Empty means the default.' };
      out[TARGETS[i]] = n;
    }
    if (out.merges_per_hour_max && out.merges_per_hour_max < out.merges_per_hour_min) return { error: 'The higher number of merges per hour is below the lower one.' };
    return { targets: out };
  }

  // Pure: how long since, in the largest unit that fits.
  function waited(iso, now) {
    var min = Math.floor((now - new Date(iso)) / 60000);
    if (!isFinite(min) || min < 0) return '';
    return 'waiting ' + (min < 60 ? min + ' min' : min < 2880 ? Math.floor(min / 60) + ' h' : Math.floor(min / 1440) + ' days');
  }

  // Pure: the texts of one Your turn row.
  function turnView(row, now) {
    var rec = row.recommendation;
    return {
      name: row.repo + '#' + row.id, title: row.title || '',
      about: [row.author ? row.author + (row.author_trusted ? '' : ', not trusted') : '', row.since ? waited(row.since, now) : ''].filter(Boolean).join(' · '),
      flags: (row.flags || []).join(' · '), why: row.why || '',
      said: rec ? (rec.says || 'Adjudicator: ' + (RECOMMENDS[rec.recommendation] || 'needs the owner') + '.') + ' ' + (rec.reason || '') : 'Waiting for the adjudicator.',
      selectable: !!row.selectable, flagged: !!(row.flags || []).length, revision: row.revision || '',
    };
  }

  // Pure: why a tick does not hold any more, or ''. It was given for one
  // version with the flags shown then.
  function tick(v) { return { revision: v.revision, flags: v.flags }; }
  function untick(ticked, v) {
    if (ticked.revision !== v.revision) return 'Not selected any more: there are new commits.';
    if (!v.selectable) return 'Not selected any more: the recommendation changed.';
    return ticked.flags !== v.flags && v.flags ? 'Not selected any more: look at its flags again.' : '';
  }

  // Pure: whether Select all recommended ticks the row: only what the
  // adjudicator recommends and nothing flags is ticked for you.
  function selectAllTicks(v) { return v.selectable && !v.flagged; }

  // Pure: what one approval of several sends. The revision is the one shown
  // when it was ticked, and the hive refuses any other.
  function approval(row, revision, bulk) {
    var at = row.repo.indexOf('/');
    return {
      url: '/api/repos/' + encodeURIComponent(row.repo.slice(0, at)) + '/' + encodeURIComponent(row.repo.slice(at + 1)) + '/items/' + encodeURIComponent(row.id) + '/decision',
      body: { decision: 'approve', type: 'pr', comment: '', head: revision, bulk: bulk },
    };
  }

  function number(title, name, tip, open) {
    return '<div title="' + tip + '"' + (open ? ' data-flow-open="' + open + '" role="button" tabindex="0" aria-expanded="false"' : '') + '><div class="flow-name">' + title + '</div><div class="flow-big" data-flow="' + name + '"></div><div class="flow-line" data-flow-line="' + name + '"></div></div>';
  }
  function choice(value, label, tip) { return '<label title="' + tip + '"><input type="radio" name="flow-mode" value="' + value + '"> ' + label + '</label>'; }
  function field(name, label) { return '<label>' + label + ' <input type="number" min="0" max="' + TARGET_MAX + '" step="1" inputmode="numeric" name="' + name + '"></label>'; }
  function markup() {
    return '<div class="flow-head"><h3 class="flow-title">Flow</h3><fieldset class="flow-switch" aria-label="What the panel does">'
      + choice('off', 'Off', 'Show how things are and suggest nothing') + choice('advise', 'Advise', 'Suggest what to change. Nothing changes by itself')
      + '</fieldset></div><div class="flow-numbers">'
      + number('Producing', 'produced', 'Issues opened in the last hour. Opens where producers work now, per repository', 'producing')
      // In the order work goes through the hive.
      + number('Open', 'open', 'Every open issue and change, also those on hold, blocked or waiting for a person')
      + number('Working', 'working', 'What the hive can move now: ready for a worker, claimed, in progress, in checks, in review or about to merge. The Throughput menu shows the same number')
      + number('Merging', 'merged', 'Changes merged in the last hour')
      // The list Producing opens (#28989): closed until the figure is clicked.
      + '</div><div class="flow-repos" data-flow-repos hidden></div><p class="flow-say" role="status" data-flow="say"></p>'
      + '<section class="flow-turn" aria-label="Your turn"><div class="flow-head"><h4 class="flow-title" data-turn-title>Your turn</h4><span>'
      + '<button type="button" class="hv-btn btn-secondary btn-sm" data-turn-all title="Ticks what the adjudicator recommends and nothing flags" disabled>Select all recommended</button> '
      + '<button type="button" class="hv-btn btn-primary btn-sm" data-turn-approve disabled>Approve</button></span></div>'
      + '<ul class="flow-turn-list" data-turn-list tabindex="0"></ul></section>'
      + '<details class="flow-details"><summary>Details</summary><div data-flow-details></div><form class="flow-form" novalidate>'
      + field('merges_per_hour_min', 'Merges per hour, from') + field('merges_per_hour_max', 'to')
      + field('in_work_max', 'In work, at most') + field('waiting_for_person_max', 'Waiting for a person, at most')
      + '<button type="submit" class="hv-btn btn-primary btn-sm">Save targets</button>'
      + '<button type="button" class="hv-btn btn-secondary btn-sm" data-flow-since title="Count the average merge rate from this moment on">Start the average now</button>'
      + '</form><p class="flow-note" role="status" data-flow-note></p></details>';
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
        state.ok = true;
        say(card, 'Saved. The numbers follow with the next refresh.');
      });
    }).catch(function (err) {
      say(card, 'Not saved: ' + err.message);
      // The note is in Details, and the switch is not.
      card.querySelector('details').open = true;
    }).then(function () { state.busy = false; });
  }
  function say(card, text) { card._flow.said = text; note(card); }
  function note(card) {
    var st = card._flow;
    setText(card.querySelector('[data-flow-note]'), st.said || (st.owner ? 'An empty box uses the default it shows.' : 'Only the owner can change this.'));
  }

  function turnButtons(card) {
    var st = card._flow, n = st.turn.filter(function (t) { return t.box.checked && !t.box.disabled; }).length;
    var approve = card.querySelector('[data-turn-approve]'), all = card.querySelector('[data-turn-all]');
    setText(approve, n ? 'Approve ' + n : 'Approve');
    approve.disabled = !n || st.approving;
    all.disabled = st.approving || !st.turn.some(function (t) { return selectAllTicks(t.view) && !t.done; });
  }

  // One row, made once. A refresh changes its texts only.
  function turnRow(card, row) {
    var t = { key: row.key, el: document.createElement('li'), parts: {} };
    var part = function (tag, name, to) { var el = document.createElement(tag); el.className = 'flow-turn-' + name; t.parts[name] = el; to.appendChild(el); return el; };
    t.box = document.createElement('input');
    t.box.type = 'checkbox';
    t.box.addEventListener('change', function () { t.ticked = t.box.checked ? tick(t.view) : null; turnButtons(card); });
    t.el.appendChild(t.box);
    var text = document.createElement('div');
    text.className = 'flow-turn-text';
    t.el.appendChild(text);
    var link = part('a', 'link', text);
    link.target = '_blank';
    link.rel = 'noopener noreferrer';
    ['about', 'flags', 'why', 'said', 'result'].forEach(function (name) { part('div', name, text); });
    t.parts.result.setAttribute('role', 'status');
    t.decide = document.createElement('button');
    t.decide.type = 'button';
    t.decide.className = 'hv-btn btn-secondary btn-sm';
    t.decide.textContent = 'Decide';
    t.decide.title = 'Go to this row in the activity monitor, where every choice is';
    t.decide.addEventListener('click', function () {
      var monitor = document.getElementById('activity-monitor-panel');
      var found = monitor && typeof root.stageTrackerScrollToRow === 'function' && root.stageTrackerScrollToRow(monitor, t.key, t.row.under);
      if (!found && link.href) root.open(link.href, '_blank', 'noopener');
    });
    t.el.appendChild(t.decide);
    return t;
  }

  function drawTurn(card, rows) {
    var st = card._flow, now = Date.now(), list = card.querySelector('[data-turn-list]'), seen = {};
    rows.forEach(function (row) {
      seen[row.key] = true;
      var t = st.turn.find(function (x) { return x.key === row.key; });
      if (!t) {
        // At the end, so nothing above it moves.
        t = turnRow(card, row);
        st.turn.push(t);
        list.appendChild(t.el);
      }
      var v = turnView(row, now), p = t.parts;
      t.row = row;
      t.view = v;
      setText(p.link, v.name + '  ' + v.title);
      if (/^https?:\/\//.test(row.url || '')) p.link.href = row.url; else p.link.removeAttribute('href');
      ['about', 'flags', 'why', 'said'].forEach(function (name) { setText(p[name], v[name]); });
      t.box.setAttribute('aria-label', 'Approve ' + v.name);
      if (t.done && t.done.revision !== v.revision) t.done = null;
      var gone = t.ticked && untick(t.ticked, v);
      if (gone) { setText(p.result, gone); t.ticked = null; }
      t.box.checked = !!t.ticked;
      t.box.disabled = !v.selectable || !!t.done || !!st.approving;
      t.box.style.visibility = v.selectable ? '' : 'hidden';
    });
    st.turn = st.turn.filter(function (t) {
      // An approved row leaves the board at once. Its result stays a while.
      if (seen[t.key] || t.done && now - t.done.at < TURN_RESULT_MS) return true;
      if (t.el.contains(document.activeElement)) list.focus({ preventScroll: true });
      t.el.remove();
      return false;
    });
    setText(card.querySelector('[data-turn-title]'), 'Your turn (' + rows.length + ')');
    if (!st.turnHeight) {
      // Set once, at the first answer that has rows: later ones scroll in here
      // and move nothing below.
      if (rows.length) st.turnHeight = Math.max(TURN_MIN, Math.min(list.scrollHeight, TURN_HEIGHT));
      list.style.height = (st.turnHeight || TURN_MIN) + 'px';
    }
    turnButtons(card);
  }

  // One after another, each with its own answer. One refusal stops nothing.
  function approveTicked(card) {
    var st = card._flow, bulk = 'flow-' + Date.now().toString(36);
    var todo = st.turn.filter(function (t) { return t.ticked && !t.box.disabled; });
    if (st.approving || !todo.length) return;
    st.approving = true;
    todo.forEach(function (t) { t.box.disabled = true; setText(t.parts.result, 'Waiting…'); });
    turnButtons(card);
    todo.reduce(function (before, t) {
      return before.then(function () {
        // A refresh took the tick while it waited its turn. The row says why.
        if (!t.ticked) return null;
        var revision = t.ticked.revision, req = approval(t.row, revision, bulk);
        setText(t.parts.result, 'Approving…');
        return fetch(req.url, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(req.body) }).then(function (r) {
          return r.json().catch(function () { return {}; }).then(function (answer) {
            if (!r.ok) throw new Error(answer.error || 'Not approved: the hive answered ' + r.status + '.');
            t.done = { at: Date.now(), revision: revision };
            setText(t.parts.result, (answer.result && answer.result.outcome) || 'Approved.');
          });
        }).catch(function (err) { setText(t.parts.result, err.message); }).then(function () { t.ticked = null; t.box.checked = false; });
      });
    }, Promise.resolve()).then(function () {
      st.approving = false;
      st.turn.forEach(function (t) { t.box.disabled = !t.view.selectable || !!t.done; });
      turnButtons(card);
    });
  }

  // Each number of the "Not moving" line opens the activity monitor on the
  // rows behind it, the same way the health line's counts do. No button here
  // fixes anything: the hive's own paths own every reason, so the number only
  // says where to look (#28745).
  function showInMonitor(card, key) {
    var refs = ((card._flow && card._flow.notMovingRefs) || {})[key] || [];
    if (!refs.length || typeof root.ocNavigate !== 'function' || typeof root.hamFilter !== 'function') return;
    root.ocNavigate('activity-monitor-section');
    root.hamFilter('reset');
    root.hamFilter('q', refs.join(' '));
  }

  // The list Producing opens (#28989). Read-only: no switch, no box, no
  // button in it changes a weight. It is read again only while it is open,
  // riding the page's own refresh, and a refresh changes its texts only,
  // never whether it is open.
  function renderRepos(card) {
    var st = card._flow, el = card.querySelector('[data-flow-repos]'), tile = card.querySelector('[data-flow-open]');
    if (!el || !tile) return;
    var v = reposView(st.weights);
    // One repository is nothing to compare: what is open closes, and the
    // figure does not open again.
    if (st.producingOpen && st.weights && (st.weights.repos || []).length < 2) st.producingOpen = false;
    el.hidden = !st.producingOpen;
    tile.setAttribute('aria-expanded', st.producingOpen ? 'true' : 'false');
    tile.classList.toggle('flow-openable', v.canOpen);
    tile.title = v.canOpen ? 'Issues opened in the last hour. Opens where producers work now, per repository' : 'Issues opened in the last hour. One repository is nothing to compare';
    if (!st.producingOpen) { st.reposKey = ''; return; }
    var key = JSON.stringify(v) + (st.reposMore ? '+' : '-');
    if (st.reposKey === key) return;
    st.reposKey = key;
    el.textContent = '';
    var head = document.createElement('p');
    head.className = 'flow-repos-head';
    head.textContent = v.heading;
    el.appendChild(head);
    if (v.lead) {
      var lead = document.createElement('p');
      lead.className = 'flow-repos-lead';
      lead.textContent = v.lead;
      el.appendChild(lead);
    }
    var list = document.createElement('ol');
    v.lines.slice(0, st.reposMore ? v.lines.length : REPOS_SHOWN).forEach(function (line) {
      var li = document.createElement('li');
      // The source is in the hover and as text, so it is also there on a
      // phone and with a keyboard.
      li.title = line.source;
      var main = document.createElement('p');
      main.className = 'flow-repo-line';
      main.textContent = [line.repo, line.share].filter(Boolean).join(' ') + (line.reason ? ' \u00b7 ' + line.reason : '');
      var source = document.createElement('p');
      source.className = 'flow-repo-source';
      source.textContent = line.source;
      li.appendChild(main);
      li.appendChild(source);
      list.appendChild(li);
    });
    el.appendChild(list);
    if (v.more > 0) {
      var more = document.createElement('button');
      more.type = 'button';
      more.className = 'flow-notmoving-part';
      more.setAttribute('data-flow-more', '');
      more.setAttribute('aria-expanded', st.reposMore ? 'true' : 'false');
      more.textContent = st.reposMore ? 'Show fewer' : 'and ' + v.more + ' more';
      more.addEventListener('click', function () {
        card._flow.reposMore = !card._flow.reposMore;
        renderRepos(card);
      });
      el.appendChild(more);
    }
  }

  // Reads the weights endpoint, one request at a time. The answer is kept
  // while the list is closed, so opening it again shows the last one at once.
  function fetchWeights(card) {
    var st = card._flow;
    if (st.weightsBusy) return;
    st.weightsBusy = true;
    fetch(WEIGHTS_API).then(function (r) {
      if (!r.ok) throw new Error('the hive answered ' + r.status);
      return r.json();
    }).then(function (a) {
      st.weights = a && Array.isArray(a.repos) ? a : null;
    }).catch(function () {
      st.weights = null;
    }).then(function () {
      st.weightsBusy = false;
      renderRepos(card);
    });
  }

  function toggleProducing(card) {
    var st = card._flow;
    if (st.producingOpen) st.producingOpen = false;
    else {
      if (!reposView(st.weights).canOpen) return;
      st.producingOpen = true;
      fetchWeights(card);
    }
    renderRepos(card);
  }

  function build(card) {
    card.innerHTML = markup();
    card._flow = { turn: [], lines: {}, dirty: false, busy: false, said: '', owner: false, saved: null, weights: undefined, weightsBusy: false, producingOpen: false, reposMore: false, reposKey: '' };
    card.querySelector('[data-flow-details]').addEventListener('click', function (e) {
      var b = e.target.closest ? e.target.closest('[data-flow-notmoving]') : null;
      if (b) showInMonitor(card, b.getAttribute('data-flow-notmoving'));
    });
    var openTile = card.querySelector('[data-flow-open]');
    openTile.addEventListener('click', function () { toggleProducing(card); });
    openTile.addEventListener('keydown', function (e) {
      if (e.key !== 'Enter' && e.key !== ' ') return;
      e.preventDefault();
      toggleProducing(card);
    });
    var form = card.querySelector('form');
    form.addEventListener('input', function () { card._flow.dirty = true; });
    form.addEventListener('submit', function (e) {
      e.preventDefault();
      var values = {};
      TARGETS.forEach(function (n) { values[n] = form.elements[n].validity && form.elements[n].validity.badInput ? 'x' : form.elements[n].value; });
      var got = targetsOf(values);
      if (got.error) { say(card, got.error); return; }
      send(card, { targets: got.targets }, function (answer) { card._flow.dirty = false; card._flow.saved = { targets: answer.targets || got.targets }; });
    });
    card.querySelectorAll('[name="flow-mode"]').forEach(function (el) {
      el.addEventListener('change', function () {
        var on = el.value === 'advise';
        send(card, { enabled: on }, function () { card._flow.enabled = on; });
      });
    });
    card.querySelector('[data-turn-approve]').addEventListener('click', function () { approveTicked(card); });
    card.querySelector('[data-turn-all]').addEventListener('click', function () {
      card._flow.turn.forEach(function (t) {
        if (!selectAllTicks(t.view) || t.box.disabled) return;
        t.box.checked = true;
        t.ticked = tick(t.view);
      });
      turnButtons(card);
    });
    card.querySelector('[data-flow-since]').addEventListener('click', function () {
      // The hive refuses a start in its own future, and the clocks may differ.
      send(card, { average_since: new Date(Date.now() - 60000).toISOString().replace(/\.\d+Z$/, 'Z') }, function () {});
    });
  }

  // Draws one answer; null draws dashes. Called on every refresh.
  function update(card, d) {
    if (!card._flow) build(card);
    var v = view(d), st = card._flow, form = card.querySelector('form');
    ['produced', 'working', 'open', 'merged', 'say'].forEach(function (n) { setText(card.querySelector('[data-flow="' + n + '"]'), v[n]); });
    var merged = card.querySelector('[data-flow="merged"]');
    merged.classList.toggle('is-outside', v.mergedOutside);
    merged.title = v.mergedSource;
    card.querySelector('[data-flow="say"]').title = v.source;
    Object.keys(v.lines).forEach(function (n) {
      var series = v.lines[n], key = series.join();
      if (st.lines[n] === key) return;
      st.lines[n] = key;
      card.querySelector('[data-flow-line="' + n + '"]').innerHTML = series.length > 1 && root.renderSparkline
        ? root.renderSparkline(null, series, { width: LINE_W, height: LINE_H, min: 0, color: 'var(--text-muted)', dot: false, id: 'flow-panel:' + n, label: n + ', last 24 hours' }) : '';
    });
    var details = card.querySelector('[data-flow-details]'), text = v.details.join('\n');
    if (st.details !== text) {
      st.details = text;
      details.textContent = '';
      v.details.forEach(function (line) {
        var p = document.createElement('p');
        if (line.indexOf(notMovingPrefix) === 0) {
          p.className = 'flow-notmoving';
          p.appendChild(document.createTextNode(notMovingPrefix));
          v.notMoving.forEach(function (part, i) {
            if (i) p.appendChild(document.createTextNode('. '));
            var b = document.createElement('button');
            b.type = 'button';
            b.className = 'flow-notmoving-part';
            b.setAttribute('data-flow-notmoving', part.key);
            b.textContent = part.words;
            p.appendChild(b);
          });
          p.appendChild(document.createTextNode('.'));
        } else {
          p.textContent = line;
        }
        details.appendChild(p);
      });
    }
    var nm = (d && d.flow && d.flow.control && d.flow.control.not_moving) || {};
    st.notMovingRefs = v.notMoving.length ? nm.refs || {} : {};
    st.owner = root._hiveRole === 'owner';
    // Who may approve is the decision endpoint's to say, not only the owner.
    card.querySelectorAll('.flow-switch input, .flow-form input, .flow-form button').forEach(function (el) { el.disabled = !st.owner; });
    if (v.turn) drawTurn(card, v.turn);
    // The boxes follow the hive until somebody types in them. An answer built
    // before a save still has the old targets, so the saved ones stand until
    // an answer agrees.
    var active = document.activeElement, same = function (a, b) { return TARGETS.every(function (n) { return (a[n] || 0) === (b[n] || 0); }); };
    if (st.saved && same(st.saved.targets, v.targets)) st.saved = null;
    if (st.enabled === v.enabled) st.enabled = undefined;
    if (d && st.ok && !st.saved && st.enabled === undefined) { st.ok = false; st.said = ''; }
    if (d && !st.dirty && !form.contains(active)) {
      var shown = st.saved ? st.saved.targets : v.targets;
      TARGETS.forEach(function (n) {
        var el = form.elements[n], text = shown[n] ? String(shown[n]) : '', hint = v.target[n] ? String(v.target[n]) : '';
        if (el.value !== text) el.value = text;
        if (el.placeholder !== hint) el.placeholder = hint;
      });
    }
    if (d && !st.busy) {
      var mode = (st.enabled === undefined ? v.enabled : st.enabled) ? 'advise' : 'off';
      card.querySelectorAll('[name="flow-mode"]').forEach(function (el) { if (el.checked !== (el.value === mode)) el.checked = el.value === mode; });
    }
    // The list under Producing follows the same answers. While it is open it
    // is read again; closed, nothing about it moves.
    if (st.producingOpen) fetchWeights(card);
    renderRepos(card);
    note(card);
  }

  var api = { turnView: turnView, untick: untick, selectAllTicks: selectAllTicks, approval: approval, view: view, notMoving: notMoving, targetsOf: targetsOf, reposView: reposView, figureWords: figureWords, update: update, markup: markup };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.HiveFlowPanel = api;
})(typeof window !== 'undefined' ? window : this);
