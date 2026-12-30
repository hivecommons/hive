// The Throughput section's "Where the work went" chart (hivecommons/hive#28087).
//
// Served on its own and loaded by static-src/js/throughput.js when the section
// first comes into view, so the first page carries none of it. It draws
// GET /api/work-flow and counts nothing itself: every number is the server's.
// The drawing functions are pure (data and a width in, markup out) and are
// exported for the node tests.
(function (root) {
  'use strict';

  var API = '/api/work-flow';
  var CARD_ID = 'work-flow-card';
  var ITEMS_API = API + '/items';
  var STORE_KEY = 'hive.workFlow';
  var VIEW_FLOW = 'flow', VIEW_STAGES = 'stages';
  var REFRESH_MS = 60000;
  var RETRY_MS = 15000;      // while there is nothing to draw, or a read failed
  // Below this width the labels no longer fit beside the bands: a list of bars.
  var NARROW_PX = 760;
  var MAX_WIDTH_PX = 1280;
  var EXPORT_WIDTH_PX = 1100;
  var TRUNK_PX = 280;        // height of the whole cohort
  var NODE_PX = 8;
  var ROW_PX = 20;           // the least height a labelled band takes
  var ROW_GAP_PX = 6;
  var LEFT_LABEL_PX = 210;
  var RIGHT_LABEL_PX = 330;
  var ROOMY_PX = 1000;       // from this width on the names get more room
  var ROOMY_EXTRA_PX = 50;
  var LABEL_GAP_PX = 8;
  var TOP_PX = 26;
  var BOTTOM_PX = 10;
  var TOTAL_AT = 0.3, BRANCH_AT = 0.62;   // shares of the space between the labels
  var BRANCH_GAP_PX = 24;
  var STAGE_DROP_PX = 18;
  var STAGE_EXIT_AT = 0.55;
  var STAGE_TOP_PX = 44;
  var LINE_PX = 15;
  var EXIT_LINE_PX = 20;     // a named stop takes at least this much, to be easy to point at
  var EXIT_ASCENT_PX = 14;   // from the top of such a line to its baseline
  var EXPORT_PAD_PX = 24;
  var EXPORT_HEAD_PX = 56;
  var EXPORT_LINE_CHARS = 170;
  var HOURS_PER_DAY = 24;
  var WINDOW_NAMES = { 24: 'Day', 168: 'Week', 720: 'Month' };
  var RANGE_MAX_DAYS = 180;  // config.WorkFlowMaxRangeDays
  var DAY_MS = 86400000;
  var DATE_RE = /^\d{4}-\d{2}-\d{2}$/;
  var TINY = 5;              // a cohort this small is listed, not drawn
  var REPOS_NAMED = 3;       // name this many repositories, count more
  var ROWS_FIRST = 20;
  var MONITOR_MAX = 50;      // how many items one monitor search names
  var MOVE_MS = 350;
  var REPO_WAIT_MS = 400;
  var PARAM = 'flow.';
  var PARAMS = ['repo', 'window', 'view', 'compare', 'source', 'people', 'as', 'rfc'];
  var PEOPLE_MAX = 20;       // workFlowMaxPeople
  var PEOPLE_NAMED = 3;      // name this many people, count more
  // How somebody took part in an issue, as the server names and orders it.
  var WAYS = { filed: 'filed', worked: 'worked on', merged: 'merged' };
  var PERSON_RE = /^(?:hive|end-users|(?:role|person):[a-z0-9][a-z0-9_-]*(?:\[bot\])?)$/;
  var RFC_RE = /^[^\s\/#]+\/[^\s\/#]+#\d+$/;
  var NUMBER = /-?\d+(?:\.\d+)?/g;
  var CLOSED = { 'closed-done': 1, 'closed-unread': 1, superseded: 1, 'closed-duplicate': 1, 'closed-not-planned': 1 };
  var SECTION_HASH = '#section-pr-throughput-section';
  var HOUR_MS = 3600000;

  // One treatment per meaning, from the dashboard's own status colours. A band
  // always carries its name, so colour is never the only sign.
  var TOKENS = {
    good: '--status-ok', waiting: '--status-attention', lost: '--status-error', other: '--status-neutral',
    source: '--status-info', trunk: '--status-neutral', text: '--text', muted: '--text-muted', surface: '--surface-2',
  };
  function pageColor(name) { return 'var(' + TOKENS[name] + ')'; }

  function esc(v) {
    return String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;');
  }
  function r2(n) { return Math.round(n * 100) / 100; }
  function share(count, total) {
    if (!total) return '0%';
    var pct = count / total * 100;
    if (count && pct < 1) return '<1%';
    if (count < total && pct > 99) return '>99%';
    return Math.round(pct) + '%';
  }
  function stopLabel(stage, part) { return (part === 'waiting' ? 'Waiting at ' : 'Closed at ') + stage; }
  function issues(n) { return n + (n === 1 ? ' issue' : ' issues'); }
  function windowWord(h) { return h % HOURS_PER_DAY || h === HOURS_PER_DAY ? h + (h === 1 ? ' hour' : ' hours') : h / HOURS_PER_DAY + ' days'; }
  function windowName(h) { return WINDOW_NAMES[h] || windowWord(h); }
  function when(iso) {
    var d = new Date(iso);
    return isNaN(d) ? '' : d.toLocaleString(undefined, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
  }
  function day(ms) { return new Date(ms).toLocaleDateString(undefined, { month: 'short', day: 'numeric', year: 'numeric', timeZone: 'UTC' }); }
  function duration(h) {
    if (h == null || !isFinite(h)) return '';
    if (h < 1) return Math.max(1, Math.round(h * 60)) + ' min';
    if (h < 2 * HOURS_PER_DAY) return Math.round(h) + ' h';
    return Math.round(h / HOURS_PER_DAY) + ' days';
  }
  function delta(now, before) { var d = now - before; return d > 0 ? '+' + d : d < 0 ? '\u2212' + -d : '\u00b10'; }
  function list(words, last) { return words.length < 2 ? words.join('') : words.slice(0, -1).join(', ') + ' ' + (last || 'and') + ' ' + words[words.length - 1]; }

  // A band between two upright edges of the same height.
  function ribbon(x0, y0, x1, y1, h) {
    var m = r2((x0 + x1) / 2);
    return 'M' + r2(x0) + ',' + r2(y0) + 'C' + m + ',' + r2(y0) + ' ' + m + ',' + r2(y1) + ' ' + r2(x1) + ',' + r2(y1) +
      'V' + r2(y1 + h) + 'C' + m + ',' + r2(y1 + h) + ' ' + m + ',' + r2(y0 + h) + ' ' + r2(x0) + ',' + r2(y0 + h) + 'Z';
  }
  function node(x, y, h, color) {
    return '<rect x="' + r2(x) + '" y="' + r2(y) + '" width="' + NODE_PX + '" height="' + r2(h) + '" fill="' + color + '"/>';
  }
  function text(x, y, anchor, color, body, bold) {
    return '<text x="' + r2(x) + '" y="' + r2(y) + '" text-anchor="' + anchor + '" fill="' + color + '"' + (bold ? ' font-weight="600"' : '') + '>' + body + '</text>';
  }
  function drawn(bands) { return (bands || []).filter(function (b) { return b.count > 0; }); }

  // Places bands in a column: each is count * scale high, and takes at least a
  // label's height so names never run into each other.
  function column(bands, scale) {
    var y = 0;
    var rows = bands.map(function (b) {
      var h = b.count * scale, slot = Math.max(h, ROW_PX), row = { band: b, h: h, y: y + (slot - h) / 2, mid: y + slot / 2, top: y - ROW_GAP_PX / 2, tile: slot + ROW_GAP_PX };
      y += slot + ROW_GAP_PX;
      return row;
    });
    return { rows: rows, height: Math.max(0, y - ROW_GAP_PX) };
  }
  // How a band takes the pointer and the keyboard. An exported picture is
  // dead, so it has none of it.
  function bandOpen(id, label, count, total, live, dim) {
    if (!live) return '<g' + (dim ? ' opacity="0.25"' : '') + '>';
    return '<g class="wtw-band' + (dim ? ' wtw-dim' : '') + '" data-wtw-band="' + esc(id) + '" data-wtw-count="' + count + '" role="button" tabindex="0" aria-label="' +
      esc(label + ': ' + issues(count) + ', ' + share(count, total)) + '">';
  }
  function bandPath(d, h, color, strong, live) {
    return '<path ' + (live ? 'class="wtw-ribbon" data-wtw-h="' + r2(h) + '" ' : '') + 'd="' + d + '" fill="' + color + '" fill-opacity="' + (strong ? '0.5' : '0.32') +
      '" stroke="' + color + '" stroke-opacity="0.5" stroke-width="0.5"/>';
  }
  // Where a band takes the pointer: invisible, and as wide as its name and the
  // gap beside it, also when the band is a hair. The areas of neighbours meet,
  // so there is no gap between two lanes to fall into.
  function hitPath(left, x0, y0, h0, x1, y1, h1, right, live) {
    if (!live) return '';
    var m = r2((x0 + x1) / 2);
    return '<path class="wtw-hit" data-wtw-hit="' + r2(Math.max(h0, h1)) + '" fill="transparent" d="M' + r2(left) + ',' + r2(y0) + 'H' + r2(x0) + 'C' + m + ',' + r2(y0) + ' ' + m + ',' + r2(y1) + ' ' + r2(x1) + ',' + r2(y1) + 'H' + r2(right) +
      'V' + r2(y1 + h1) + 'H' + r2(x1) + 'C' + m + ',' + r2(y1 + h1) + ' ' + m + ',' + r2(y0 + h0) + ' ' + r2(x0) + ',' + r2(y0 + h0) + 'H' + r2(left) + 'Z"/>';
  }
  // A traced source's share of a band, drawn on top of it.
  function tracePath(d, color, live) {
    return '<path ' + (live ? 'class="wtw-trace" ' : '') + 'd="' + d + '" fill="' + color + '" fill-opacity="0.8"/>';
  }

  function sourceOf(dto, trace) { return trace ? drawn(dto.sources).filter(function (b) { return b.key === trace; })[0] || null : null; }
  function mergedOf(dto) { return drawn(dto.outcomes).filter(function (b) { return b.group === 'good'; }).reduce(function (n, b) { return n + b.count; }, 0); }
  // Pure: the answer as one source alone would give it.
  function only(dto, trace) {
    var src = sourceOf(dto, trace);
    if (!src) return dto;
    var flows = (dto.flows || {})[trace] || {}, out = Object.assign({}, dto);
    out.total = src.count;
    out.sources = [src];
    out.outcomes = dto.outcomes.map(function (b) { return Object.assign({}, b, { count: flows[b.key] || 0, median_h: undefined, previous: undefined }); });
    out.stages = (dto.source_stages || {})[trace] || [];
    out.previous = undefined;
    return out;
  }

  function flowBody(dto, width, color, live, trace) {
    var total = dto.total, scale = TRUNK_PX / total;
    var left = column(drawn(dto.sources), scale);
    var outcomes = drawn(dto.outcomes);
    var good = outcomes.filter(function (b) { return b.group === 'good'; });
    var rest = outcomes.filter(function (b) { return b.group !== 'good'; });
    var right = column(good.concat(rest), scale);
    var goodCount = mergedOf(dto), restCount = total - goodCount;
    var src = sourceOf(dto, trace), flows = src ? (dto.flows || {})[trace] || {} : {}, traced = src ? mergedOf(only(dto, trace)) : 0;
    var gap = goodCount && restCount ? BRANCH_GAP_PX : 0;
    var height = Math.max(left.height, right.height, TRUNK_PX + gap);
    var room = width >= ROOMY_PX ? ROOMY_EXTRA_PX : 0, x0 = LEFT_LABEL_PX + room, x3 = width - RIGHT_LABEL_PX - room, span = x3 - x0;
    var xTotal = x0 + span * TOTAL_AT, xBranch = x0 + span * BRANCH_AT;
    var top = TOP_PX, yTotal = top + (height - TRUNK_PX) / 2, yBranch = top + (height - TRUNK_PX - gap) / 2;
    var yLeft = top + (height - left.height) / 2, yRight = top + (height - right.height) / 2;
    var svg = '', at = yTotal, tracedAt = 0;
    // The numbers beside a band: count, share, and the change when comparing.
    var numbers = function (b, count) {
      return '<tspan font-weight="600">' + count + '</tspan> <tspan fill="' + color('muted') + '">' + esc(share(count, total)) + (b.previous == null || src ? '' : '  ' + delta(b.count, b.previous)) + '</tspan>';
    };

    left.rows.forEach(function (row) {
      var b = row.band, y = yLeft + row.y, c = color('source'), on = !src || b.key === trace;
      if (src && on) tracedAt = at;
      svg += bandOpen('source:' + b.key, b.label, b.count, total, live, !on) +
        bandPath(ribbon(x0 + NODE_PX, y, xTotal, at, row.h), row.h, c, !!src && on, live) + node(x0, y, row.h, c) +
        text(x0 - LABEL_GAP_PX, yLeft + row.mid + 4, 'end', color('text'), esc(b.label) + '  ' + numbers(b, b.count)) +
        hitPath(0, x0 + NODE_PX, yLeft + row.top, row.tile, xTotal, at, row.h, xTotal, live) + '</g>';
      at += row.h;
    });
    svg += node(xTotal, yTotal, TRUNK_PX, color('muted')) +
      text(xTotal + NODE_PX / 2, yTotal - LABEL_GAP_PX, 'middle', color('text'), total + ' opened', true);

    // The total splits in two: what merged, and everything that has not.
    var yRest = yBranch + goodCount * scale + gap, faint = src ? '0.12' : '0.3';
    if (goodCount) svg += '<path d="' + ribbon(xTotal + NODE_PX, yTotal, xBranch, yBranch, goodCount * scale) + '" fill="' + color('good') + '" fill-opacity="' + faint + '"/>' + node(xBranch, yBranch, goodCount * scale, color('good'));
    if (restCount) {
      svg += '<path d="' + ribbon(xTotal + NODE_PX, yTotal + goodCount * scale, xBranch, yRest, restCount * scale) + '" fill="' + color('trunk') + '" fill-opacity="' + faint + '"/>' + node(xBranch, yRest, restCount * scale, color('trunk')) +
        text(xBranch + NODE_PX / 2, yRest - LABEL_GAP_PX, 'middle', color('text'), restCount + ' not merged', true);
    }
    if (src) {
      if (traced) svg += tracePath(ribbon(xTotal + NODE_PX, tracedAt, xBranch, yBranch, traced * scale), color('source'), live);
      if (src.count > traced) svg += tracePath(ribbon(xTotal + NODE_PX, tracedAt + traced * scale, xBranch, yRest, (src.count - traced) * scale), color('source'), live);
    }
    var from = { good: yBranch, rest: yRest }, side = '';
    right.rows.forEach(function (row, i) {
      // What merged and the rest are drawn apart: their areas meet halfway.
      var before = i && side === 'good' && row.band.group !== 'good' ? gap / 2 : 0, next = right.rows[i + 1], after = row.band.group === 'good' && next && next.band.group !== 'good' ? gap / 2 : 0;
      var b = row.band, y = yRight + row.y, c = color(b.group), part = flows[b.key] || 0;
      side = b.group === 'good' ? 'good' : 'rest';
      svg += bandOpen('outcome:' + b.key, b.label, src ? part : b.count, total, live, !!src && !part) +
        bandPath(ribbon(xBranch + NODE_PX, from[side], x3, y, row.h), row.h, c, side === 'good', live) +
        (part ? tracePath(ribbon(xBranch + NODE_PX, from[side], x3, y, part * scale), c, live) : '') + node(x3, y, row.h, c) +
        text(x3 + NODE_PX + LABEL_GAP_PX, yRight + row.mid + 4, 'start', color('text'),
          (src ? '<tspan font-weight="600">' + part + '</tspan> <tspan fill="' + color('muted') + '">of ' + b.count + '</tspan>' : numbers(b, b.count)) + '  ' + esc(b.label)) +
        hitPath(xBranch + NODE_PX, xBranch + NODE_PX, from[side] - before, row.h + before + after, x3, yRight + row.top, row.tile, width, live) + '</g>';
      from[side] += row.h;
    });
    return { height: top + height + BOTTOM_PX, body: svg };
  }

  function stagesBody(dto, width, color, live) {
    var total = dto.total, stages = dto.stages || [], scale = TRUNK_PX / total, last = stages.length - 1;
    var step = (width - NODE_PX) / Math.max(1, last + 0.6), svg = '', height = 0;
    stages.forEach(function (s, i) {
      var x = step * i, h = s.entered * scale, y = STAGE_TOP_PX, goes = i < last ? stages[i + 1].entered : 0, gone = goes * scale;
      svg += text(x, STAGE_TOP_PX - LINE_PX - LABEL_GAP_PX, 'start', color('text'), esc(s.label), true) +
        text(x, STAGE_TOP_PX - LABEL_GAP_PX, 'start', color('muted'), s.entered + ' \u00b7 ' + esc(share(s.entered, total)));
      if (goes) svg += '<path d="' + ribbon(x + NODE_PX, y, x + step, y, gone) + '" fill="' + color(i + 1 === last ? 'good' : 'source') + '" fill-opacity="0.32"/>';
      svg += node(x, y, h, color(i === last ? 'good' : 'source'));
      // What stops here leaves below what goes on, and is named under it.
      var exits = i === last ? [] : [['waiting', s.waiting, 'waiting'], ['closed', s.closed, 'lost']].filter(function (e) { return e[1] > 0; });
      var from = y + gone, xEnd = x + step * STAGE_EXIT_AT;
      var line = from + STAGE_DROP_PX + (h - gone) + ROW_GAP_PX * (exits.length - 1) + LINE_PX + 2;
      exits.forEach(function (e, n) {
        var eh = e[1] * scale, yEnd = from + STAGE_DROP_PX + ROW_GAP_PX * n, ec = color(e[2]);
        svg += bandOpen('stage:' + i + ':' + e[0], stopLabel(s.label, e[0]), e[1], total, live) +
          bandPath(ribbon(x + NODE_PX, from, xEnd, yEnd, eh), eh, ec, true, live) + node(xEnd, yEnd, eh, ec) +
          text(x + NODE_PX, line + EXIT_LINE_PX * n, 'start', color('text'), '<tspan font-weight="600">' + e[1] + '</tspan> ' + e[0] + ' <tspan fill="' + color('muted') + '">' + esc(share(e[1], total)) + '</tspan>') +
          hitPath(x + NODE_PX, x + NODE_PX, from, eh, xEnd, yEnd - ROW_GAP_PX / 2, eh + ROW_GAP_PX, xEnd + NODE_PX, live) +
          (live ? '<path class="wtw-hit" data-wtw-hit="' + EXIT_LINE_PX + '" fill="transparent" d="M' + r2(x) + ',' + r2(line + EXIT_LINE_PX * n - EXIT_ASCENT_PX) + 'h' + r2(step - NODE_PX) + 'v' + EXIT_LINE_PX + 'h' + r2(NODE_PX - step) + 'Z"/>' : '') + '</g>';
        from += eh;
      });
      height = Math.max(height, y + h, exits.length ? line + EXIT_LINE_PX * (exits.length - 1) : 0);
    });
    return { height: height + BOTTOM_PX, body: svg };
  }

  // ── Words ─────────────────────────────────────────────────────────────────
  // Pure: the window: "in the last 7 days", or the picked days, both included.
  function period(dto) {
    if (!dto.custom) return 'in the last ' + windowWord(dto.hours);
    var from = Date.parse(dto.asked_from), to = Date.parse(dto.asked_to) - 1;
    return day(from) === day(to) ? 'on ' + day(from) + ' (UTC)' : 'from ' + day(from) + ' to ' + day(to) + ' (UTC)';
  }
  // Pure: the selection. A picture that leaves the dashboard counts the
  // repositories instead of naming them.
  function where(dto, unnamed) { return inRepos(dto, unnamed) + underRfc(dto, unnamed) + byPeople(dto, unnamed); }
  function underRfc(dto, unnamed) { return !dto.rfc ? '' : unnamed ? ' under one RFC' : ' under RFC ' + shortRepo(dto.rfc); }
  function personLabel(dto, id) {
    var known = (dto.people_options || []).filter(function (p) { return p.id === id; })[0];
    return known ? known.label : id.split(':').pop();
  }
  var IN_WORDS = { hive: 'the hive itself', 'end-users': 'end users' };
  // Pure: " that Guide or alice had a part in", or "filed or merged".
  function byPeople(dto, unnamed) {
    var people = dto.people || [], as = dto.as || [];
    if (!people.length) return '';
    var who = unnamed || people.length > PEOPLE_NAMED ? (people.length === 1 ? 'one chosen person or agent' : 'any of ' + people.length + ' chosen people or agents') : list(people.map(function (id) { return IN_WORDS[id] || personLabel(dto, id); }), 'or');
    return ' that ' + who + ' ' + (as.length ? list(as.map(function (w) { return WAYS[w]; }), 'or') : 'had a part in');
  }
  function inRepos(dto, unnamed) {
    var repos = dto.repos || [];
    if (!repos.length) return '';
    if (unnamed) return ' in ' + repos.length + ' of ' + Math.max(repos.length, (dto.watched || []).length) + ' repositories';
    if (repos.length > REPOS_NAMED) return ' in ' + repos.length + ' repositories';
    var short = repos.map(shortRepo);
    return ' in ' + list(short.length === new Set(short).size ? short : repos);
  }
  function shortRepo(r) { return String(r || '').split('/').pop(); }
  function worstStage(dto) {
    return (dto.stages || []).slice(0, -1).reduce(function (best, s) {
      return s.waiting + s.closed > (best ? best.waiting + best.closed : 0) ? s : best;
    }, null);
  }
  // Pure: the chart in one sentence.
  function headline(dto, view, trace, unnamed) {
    var src = sourceOf(dto, trace), d = only(dto, trace), by = src ? ' from ' + src.label : '';
    if (view === VIEW_STAGES) {
      var s = worstStage(d);
      return s ? 'The biggest stop' + (src ? ' for issues' + by : '') + ' is ' + s.label + ': ' + (s.waiting + s.closed) + ' of ' + issues(d.total) + ', ' + share(s.waiting + s.closed, d.total) + ' (' + s.waiting + ' waiting, ' + s.closed + ' closed).' : 'Nothing stopped on the way.';
    }
    var merged = mergedOf(d);
    return merged + ' of ' + issues(d.total) + by + ' opened ' + period(dto) + where(dto, unnamed) + (d.total === 1 || merged === 1 ? ' has' : ' have') + ' merged, ' + share(merged, d.total) + '.';
  }
  // Pure: the cohort in words, with the instant it was read.
  function cohort(dto, unnamed) {
    return 'Issues opened ' + period(dto) + where(dto, unnamed) + ', followed to where each stands now. Every issue is counted once.' + (dto.rfc ? ' The RFC itself, and issues that only mention it, are not counted.' : '') + (dto.as_of ? ' As of ' + when(dto.as_of) + '.' : '');
  }
  // Pure: how much of the window the record misses, '' when nothing.
  function coverage(dto) {
    if (!dto.from || !dto.asked_from || !(Date.parse(dto.from) > Date.parse(dto.asked_from))) return '';
    var end = Date.parse(dto.to), asked = (Date.parse(dto.asked_to) - Date.parse(dto.asked_from)) / HOUR_MS, has = Math.max(0, (end - Date.parse(dto.from)) / HOUR_MS);
    if (!has) return 'The hive\u2019s issue record starts after this range, so there is nothing to show for it.';
    var unit = asked > HOURS_PER_DAY ? 'days' : 'hours', per = unit === 'days' ? HOURS_PER_DAY : 1;
    return 'The hive\u2019s issue record starts ' + when(dto.from) + ', so this covers only ' + Math.round(has / per * 10) / 10 + ' of the ' + Math.round(asked / per) + ' ' + unit + '. Older issues are missing here, not lost.';
  }
  function limits(dto) { return [coverage(dto)].concat(dto.notes || []).filter(Boolean); }
  // Pure: this window against the one before, '' when not comparing.
  function compared(dto, trace) {
    var p = dto.previous;
    if (!p) return '';
    if (!p.known) return 'No comparison: the hive\u2019s issue record does not reach back over the period before.';
    var change = function (word, now, before) { return word + ' ' + delta(now, before) + ' (' + now + ', was ' + before + ')'; };
    var length = windowWord(Math.round((Date.parse(p.to) - Date.parse(p.from)) / HOUR_MS)), lead = 'Against the ' + length + ' before, at the same age: ';
    var src = sourceOf(dto, trace);
    if (src) return lead + change(src.label + ' opened', src.count, src.previous || 0) + '.';
    var parts = [change('opened', dto.total, p.total)];
    if (!p.outcomes) return lead + parts[0] + '. Merges are not compared: the hive\u2019s links from issues to pull requests do not reach back that far.';
    var now = { good: 0, closed: 0 }, was = { good: 0, closed: 0 };
    (dto.outcomes || []).forEach(function (b) {
      if (b.previous == null) return;
      var side = b.group === 'good' ? 'good' : 'closed';
      now[side] += b.count; was[side] += b.previous;
    });
    parts.push(change('merged', now.good, was.good), change('closed without a merge', now.closed, was.closed), change(dto.rfc ? 'still open or split' : 'still open', dto.total - now.good - now.closed, p.open));
    return lead + parts.join(', ') + '.';
  }
  // Pure: how long the items of a band took, or have been waiting.
  function median(id, b) {
    var d = duration(b.median_h);
    if (!d) return '';
    if (id === 'outcome:merged') return 'median ' + d + ' from opened to merged';
    return b.group && CLOSED[id.slice('outcome:'.length)] ? 'median ' + d + ' from opened to closed' : 'median age ' + d;
  }

  function body(dto, view, width, color, live, trace) {
    return view === VIEW_STAGES ? stagesBody(only(dto, trace), width, color, live) : flowBody(dto, width, color, live, trace);
  }
  // Pure: the chart at a width.
  function chartSvg(dto, view, width, trace) {
    var b = body(dto, view, width, pageColor, true, trace);
    return '<svg class="wtw-svg" width="' + width + '" height="' + r2(b.height) + '" viewBox="0 0 ' + width + ' ' + r2(b.height) + '" role="group" aria-label="' + esc(headline(dto, view, trace)) + '">' + b.body + '</svg>';
  }

  // Pure: the picture to download. Colours are resolved, and it holds counts
  // and category names only: no items, titles, logins, repositories or links.
  function exportSvg(dto, view, color, font, trace) {
    var b = body(dto, view, EXPORT_WIDTH_PX, color, false, trace), w = EXPORT_WIDTH_PX + 2 * EXPORT_PAD_PX;
    var foot = wrap([compared(dto, trace)].concat(limits(dto)).filter(Boolean), EXPORT_LINE_CHARS), h = b.height + EXPORT_HEAD_PX + EXPORT_PAD_PX * 2 + foot.length * LINE_PX;
    var title = view === VIEW_STAGES ? 'Where the work went, by stage' : 'Where the work went';
    return '<svg xmlns="http://www.w3.org/2000/svg" width="' + w + '" height="' + r2(h) + '" viewBox="0 0 ' + w + ' ' + r2(h) + '" font-family="' + esc(font || 'sans-serif') + '" font-size="12">' +
      '<title>' + esc(title) + '</title><desc>' + esc(headline(dto, view, trace, true)) + '</desc>' +
      '<rect width="100%" height="100%" fill="' + color('surface') + '"/>' +
      '<g transform="translate(' + EXPORT_PAD_PX + ',' + EXPORT_PAD_PX + ')">' +
      '<g font-size="16">' + text(0, 12, 'start', color('text'), esc(headline(dto, view, trace, true)), true) + '</g>' +
      text(0, 32, 'start', color('muted'), esc(cohort(dto, true))) +
      '<g transform="translate(0,' + EXPORT_HEAD_PX + ')">' + b.body + '</g>' +
      foot.map(function (line, i) { return text(0, EXPORT_HEAD_PX + b.height + LINE_PX * (i + 1), 'start', color('text'), esc(line)); }).join('') + '</g></svg>';
  }
  function wrap(lines, chars) {
    return lines.reduce(function (out, line) {
      var row = '';
      line.split(' ').forEach(function (word) {
        if (row && (row + ' ' + word).length > chars) { out.push(row); row = word; } else row = row ? row + ' ' + word : word;
      });
      return out.concat(row);
    }, []);
  }

  // Pure: the same numbers as bars, for a card too narrow for the bands.
  function barsHtml(dto, view, trace) {
    var d = only(dto, trace);
    var bar = function (id, label, count, total, tone, change) {
      return '<li><button type="button" class="wtw-bar" data-wtw-band="' + esc(id) + '" data-wtw-count="' + count + '"><span class="wtw-bar-name">' + esc(label) + '</span><span class="wtw-bar-n"><b>' + count + '</b> ' + esc(share(count, total)) + (change ? ' ' + change : '') + '</span>' +
        '<svg class="wtw-bar-fill" width="100%" height="6" aria-hidden="true"><rect width="' + r2(count / total * 100) + '%" height="6" rx="2" fill="' + pageColor(tone) + '"/></svg></button></li>';
    };
    var group = function (title, rows) { return rows.length ? '<h4 class="wtw-list-title">' + esc(title) + '</h4><ol class="wtw-bars">' + rows.join('') + '</ol>' : ''; };
    var ranked = function (bands) { return drawn(bands).sort(function (a, b) { return b.count - a.count; }); };
    var change = function (b) { return b.previous == null ? '' : delta(b.count, b.previous); };
    if (view === VIEW_STAGES) {
      var rows = [];
      (d.stages || []).forEach(function (s, i) {
        if (i === d.stages.length - 1) { if (s.entered) rows.push({ n: s.entered, html: bar('outcome:merged', s.label, s.entered, d.total, 'good') }); return; }
        if (s.waiting) rows.push({ n: s.waiting, html: bar('stage:' + i + ':waiting', stopLabel(s.label, 'waiting'), s.waiting, d.total, 'waiting') });
        if (s.closed) rows.push({ n: s.closed, html: bar('stage:' + i + ':closed', stopLabel(s.label, 'closed'), s.closed, d.total, 'lost') });
      });
      return group('Where they are, or where they left', rows.sort(function (a, b) { return b.n - a.n; }).map(function (x) { return x.html; }));
    }
    return group('Where they came from', ranked(dto.sources).map(function (b) { return bar('source:' + b.key, b.label, b.count, dto.total, 'source', change(b)); })) +
      group('Where they went', ranked(d.outcomes).map(function (b) { return bar('outcome:' + b.key, b.label, b.count, d.total, b.group, change(b)); }));
  }

  // Pure: the numbers as a table, empty bands included.
  function tableHtml(dto, view, trace) {
    var d = only(dto, trace), rows, head, before = !!(d.previous && d.previous.known);
    if (view === VIEW_STAGES) {
      head = ['Stage', 'Got this far', 'Waiting here', 'Closed here'];
      rows = (d.stages || []).map(function (s) { return [s.label, s.entered, s.waiting, s.closed]; });
    } else {
      head = ['Band', 'Issues', 'Share', 'Median time'].concat(before ? ['Period before'] : []);
      var line = function (side) {
        return function (b) { return [side + b.label, b.count, share(b.count, d.total), duration(b.median_h) || '\u2014'].concat(before ? [b.previous == null ? 'not on record' : b.previous] : []); };
      };
      rows = (d.sources || []).map(line('From: ')).concat([['Opened, in total', d.total, share(d.total, d.total), '\u2014'].concat(before ? [d.previous.total] : [])], (d.outcomes || []).map(line('To: ')));
    }
    return '<table class="wtw-table"><caption>' + esc(headline(dto, view, trace) + ' ' + cohort(dto)) + '</caption><thead><tr>' + head.map(function (h) { return '<th scope="col">' + h + '</th>'; }).join('') + '</tr></thead><tbody>' +
      rows.map(function (r) { return '<tr><th scope="row">' + esc(r[0]) + '</th>' + r.slice(1).map(function (c) { return '<td>' + esc(c) + '</td>'; }).join('') + '</tr>'; }).join('') + '</tbody></table>';
  }

  // Pure: the band an id names, with its words and examples.
  function findBand(dto, id, trace) {
    var at = String(id || '').split(':'), d = only(dto, trace);
    if (at[0] === 'stage') {
      var s = (d.stages || [])[Number(at[1])], full = (dto.stages || [])[Number(at[1])];
      if (!s) return null;
      var waiting = at[2] === 'waiting', n = waiting ? s.waiting : s.closed;
      return n ? { label: stopLabel(s.label, at[2]), count: n, examples: trace ? [] : (waiting ? full.waiting_examples : full.closed_examples) || [],
        definition: waiting ? 'Open, and standing at ' + s.label + ' now.' : 'Closed without a merge. ' + s.label + ' is the last stage on record.' } : null;
    }
    var key = String(id || '').slice(at[0].length + 1);
    var b = drawn(at[0] === 'source' ? dto.sources : at[0] === 'outcome' ? d.outcomes : []).filter(function (x) { return x.key === key; })[0];
    return b ? at[0] === 'outcome' && trace ? Object.assign({}, b, { examples: [] }) : b : null;
  }
  // Pure: what pointing at a band shows.
  function detailHtml(dto, id, pinned, trace) {
    var b = findBand(dto, id, trace), d = only(dto, trace);
    if (!b) return '<span class="wtw-hint">Point at a band to see what it counts. Click it to list its issues. Click a source on the left to follow only its issues.</span>';
    var from = trace && id.indexOf('source:') !== 0 ? ' from ' + sourceOf(dto, trace).label : '', time = median(id, b);
    var examples = pinned ? '' : (b.examples || []).map(function (e) { return '<li>' + itemLink(e, false) + (e.title ? ' ' + esc(e.title) : '') + '</li>'; }).join('');
    return '<div><b>' + esc(b.label) + '</b>' + esc(from) + ' \u00b7 ' + issues(b.count) + ' \u00b7 ' + esc(share(b.count, id.indexOf('source:') === 0 ? dto.total : d.total)) +
      (time ? ' \u00b7 ' + esc(time) : '') + (b.previous == null ? '' : ' \u00b7 ' + delta(b.count, b.previous) + ' on the period before') +
      (pinned ? ' <button type="button" class="wtw-link" data-wtw-unpin>Let go</button>' : '') + '</div><div>' + esc(b.definition) + '</div>' +
      (examples ? '<ul class="wtw-examples" aria-label="Newest examples">' + examples + '</ul>' : '');
  }

  // Pure: which source is followed, and what became of it. It stands in the box
  // over the chart, so that following one moves nothing.
  function tracingHtml(dto, view, trace) {
    var src = sourceOf(dto, trace);
    return src ? '<div class="wtw-tracing">Following ' + esc(src.label) + ': ' + esc(headline(dto, view, trace)) + ' <button type="button" class="wtw-link" data-wtw-untrace>Show all sources</button></div>' : '';
  }

  // ── The issues behind a band ──────────────────────────────────────────────
  function itemLink(it, full) {
    var ref = (full ? it.repo : shortRepo(it.repo)) + '#' + it.number;
    return /^https:\/\//.test(it.url || '') ? '<a href="' + esc(it.url) + '" target="_blank" rel="noopener">' + esc(ref) + '</a>' : esc(ref);
  }
  function ageHours(it, asOf) { return (Date.parse(it.closed_at || asOf) - Date.parse(it.opened_at)) / HOUR_MS; }
  var SORTS = {
    newest: ['Newest first', function (a, b) { return Date.parse(b.opened_at) - Date.parse(a.opened_at); }],
    longest: ['Longest first', function (a, b, asOf) { return ageHours(b, asOf) - ageHours(a, asOf); }],
    number: ['By number', function (a, b) { return a.repo < b.repo ? -1 : a.repo > b.repo ? 1 : a.number - b.number; }],
  };
  var GROUPS = { outcome: 'By state', source: 'By source', stage: 'By stage', repo: 'By repository', none: 'One list' };
  // Pure: the list, grouped and sorted. data is the answer of ITEMS_API.
  function itemsHtml(data, opts) {
    var rows = (data.items || []).slice(), asOf = opts.asOf, sort = SORTS[opts.sort] || SORTS.newest, groups = {}, order = [];
    rows.sort(function (a, b) { return sort[1](a, b, asOf); });
    rows.forEach(function (it) {
      var g = opts.group === 'none' ? '' : it[opts.group];
      if (!groups[g]) { groups[g] = []; order.push(g); }
      groups[g].push(it);
    });
    order.sort(function (a, b) { return groups[b].length - groups[a].length || (a < b ? -1 : 1); });
    var select = function (name, choices, value, label) {
      return '<select data-wtw-' + name + ' aria-label="' + label + '">' + Object.keys(choices).map(function (k) { return '<option value="' + k + '"' + (k === value ? ' selected' : '') + '>' + esc(name === 'sort' ? choices[k][0] : choices[k]) + '</option>'; }).join('') + '</select>';
    };
    var open = rows.filter(function (it) { return !it.closed_at; }), left = opts.all ? Infinity : ROWS_FIRST;
    var html = '<div class="wtw-tools">' + select('group', GROUPS, opts.group, 'Group the issues') + select('sort', SORTS, opts.sort, 'Sort the issues') +
      (open.length && opts.monitor ? '<button type="button" class="hv-btn btn-secondary btn-sm" data-wtw-monitor title="The monitor lists open issues only">Show ' + (open.length === 1 ? 'the open one' : 'the ' + Math.min(open.length, MONITOR_MAX) + (open.length > MONITOR_MAX ? ' newest' : '') + ' open ones') + ' in the Activity monitor</button>' : '') + '</div>';
    order.forEach(function (g) {
      if (left <= 0) return;
      var shown = groups[g].slice(0, left);
      left -= shown.length;
      html += (g ? '<h4 class="wtw-list-title">' + esc(g) + ' \u00b7 ' + groups[g].length + '</h4>' : '') + '<ul class="wtw-items">' + shown.map(function (it) {
        return '<li>' + itemLink(it, false) + '<span class="wtw-item-title">' + esc(it.title || '') + '</span><span class="wtw-item-state">' + esc((it.closed_at ? it.outcome + ', after ' : it.outcome + ', open for ') + duration(ageHours(it, asOf))) + '</span></li>';
      }).join('') + '</ul>';
    });
    if (!opts.all && rows.length > ROWS_FIRST) html += '<button type="button" class="wtw-link" data-wtw-all>Show all ' + rows.length + '</button>';
    if (data.total > rows.length) html += '<p class="wtw-caption">The newest ' + rows.length + ' of ' + data.total + '.</p>';
    return html;
  }

  // ── The selection, its address and its request ────────────────────────────
  // Pure: { repos, hours, from, to, view, compare, trace, people, as, rfc } from an address, or
  // null when it says nothing about this chart.
  function readAddress(search) {
    var p = new URLSearchParams(search), get = function (k) { return p.get(PARAM + k) || ''; };
    var any = PARAMS.some(function (k) { return p.has(PARAM + k); });
    if (!any) return null;
    var range = get('window').split('..'), picked = range.length === 2 && !rangeError(range[0], range[1]);
    return { repos: get('repo').split(',').filter(function (r) { return /^[^\s\/]+\/[^\s\/]+$/.test(r); }), hours: picked ? 0 : Math.max(0, parseInt(get('window'), 10) || 0),
      from: picked ? range[0] : '', to: picked ? range[1] : '', view: get('view') === VIEW_STAGES ? VIEW_STAGES : VIEW_FLOW, compare: get('compare') === '1', trace: get('source'),
      people: get('people').toLowerCase().split(',').filter(function (id) { return PERSON_RE.test(id); }), as: waysOf(get('as').split(',')), rfc: RFC_RE.test(get('rfc')) ? get('rfc').toLowerCase() : '' };
  }
  // Pure: the known ways, in order; all of them is the same as none given.
  function waysOf(as) {
    var ways = Object.keys(WAYS).filter(function (w) { return as.indexOf(w) >= 0; });
    return ways.length === Object.keys(WAYS).length ? [] : ways;
  }
  // Pure: the address's search with this selection in it. What is at its
  // default is left out, and what is not ours stays.
  function writeAddress(search, sel) {
    var p = new URLSearchParams(search);
    PARAMS.forEach(function (k) { p.delete(PARAM + k); });
    if (sel.repos.length) p.set(PARAM + 'repo', sel.repos.join(','));
    if (sel.from) p.set(PARAM + 'window', sel.from + '..' + sel.to); else if (sel.hours) p.set(PARAM + 'window', sel.hours);
    if (sel.view === VIEW_STAGES) p.set(PARAM + 'view', VIEW_STAGES);
    if (sel.compare) p.set(PARAM + 'compare', '1');
    if (sel.trace) p.set(PARAM + 'source', sel.trace);
    if (sel.people.length) p.set(PARAM + 'people', sel.people.join(','));
    if (sel.people.length && sel.as.length) p.set(PARAM + 'as', sel.as.join(','));
    if (sel.rfc) p.set(PARAM + 'rfc', sel.rfc);
    var s = p.toString().replace(/%2F/gi, '/').replace(/%2C/gi, ',').replace(/%3A/gi, ':');
    return s ? '?' + s : '';
  }
  // Pure: what is wrong with a picked range, '' when nothing.
  function rangeError(from, to) {
    if (!DATE_RE.test(from) || !DATE_RE.test(to) || isNaN(Date.parse(from)) || isNaN(Date.parse(to))) return 'Pick both a from and a to date.';
    if (to < from) return '"To" must not be before "from".';
    // Both days are included.
    return (Date.parse(to) - Date.parse(from)) / DAY_MS + 1 > RANGE_MAX_DAYS ? 'Range must be ' + RANGE_MAX_DAYS + ' days or less.' : '';
  }
  // Pure: the request for a selection.
  function query(sel) {
    var p = new URLSearchParams();
    if (sel.from) { p.set('from', sel.from); p.set('to', sel.to); } else if (sel.hours) p.set('hours', sel.hours);
    sel.repos.forEach(function (r) { p.append('repo', r); });
    if (sel.compare) p.set('compare', '1');
    sel.people.forEach(function (id) { p.append('person', id); });
    if (sel.people.length) sel.as.forEach(function (w) { p.append('as', w); });
    if (sel.rfc) p.set('rfc', sel.rfc);
    return p.toString();
  }

  var api = { chartSvg: chartSvg, exportSvg: exportSvg, barsHtml: barsHtml, tableHtml: tableHtml, detailHtml: detailHtml, tracingHtml: tracingHtml, itemsHtml: itemsHtml, findBand: findBand, only: only,
    headline: headline, cohort: cohort, coverage: coverage, compared: compared, share: share, duration: duration, readAddress: readAddress, writeAddress: writeAddress, rangeError: rangeError, query: query, peopleHtml: peopleHtml, rfcsHtml: rfcsHtml, rfcMore: rfcMore, tween: tween,
    NARROW_PX: NARROW_PX, TRUNK_PX: TRUNK_PX, ROWS_FIRST: ROWS_FIRST, VIEW_FLOW: VIEW_FLOW, VIEW_STAGES: VIEW_STAGES };
  // ── The people and RFC pickers ────────────────────────────────────────────
  // Pure: the contributor picker: who, and in which way they took part.
  function peopleHtml(dto, sel) {
    var box = function (attr, value, on, label) { return '<label><input type="checkbox" ' + attr + '="' + esc(value) + '"' + (on ? ' checked' : '') + '> ' + esc(label) + '</label>'; };
    var options = dto.people_options || [];
    return '<fieldset class="wtw-pick wtw-choices"><legend>People and agents</legend>' + box('data-wtw-person', '', !sel.people.length, 'Everyone') +
      options.map(function (p) { return box('data-wtw-person', p.id, sel.people.indexOf(p.id) >= 0, p.label + ' (' + p.count + ')'); }).join('') +
      '<div class="wtw-ways" role="group" aria-label="How they took part">Issues they ' + Object.keys(WAYS).map(function (w) { return box('data-wtw-as', w, !sel.as.length || sel.as.indexOf(w) >= 0, WAYS[w]); }).join('') + '</div>' +
      '<p class="wtw-hint">Worked on: opened a pull request for the issue. Merged: merged one. In brackets: how many issues of this range each would keep.</p></fieldset>';
  }
  function rfcName(r) { return shortRepo(r.id) + (r.title ? ' ' + r.title : ''); }
  // Pure: the RFC picker, one RFC at a time.
  function rfcsHtml(dto, sel) {
    var radio = function (value, label) { return '<label><input type="radio" name="wtw-rfc" data-wtw-rfc="' + esc(value) + '"' + (value === sel.rfc ? ' checked' : '') + '> ' + esc(label) + '</label>'; };
    var none = dto.rfcs_unlinked || 0;
    return '<fieldset class="wtw-pick wtw-choices wtw-rfcs"><legend>RFCs</legend>' + radio('', 'All work') +
      (dto.rfc_options || []).map(function (r) { return radio(r.id, rfcName(r) + ' (' + r.count + ' of ' + issues(r.total) + ' in this range)'); }).join('') +
      '<p class="wtw-hint">An issue belongs to an RFC when it is its sub-issue, or a sub-issue of one.' + (none ? ' ' + none + (none === 1 ? ' more RFC has' : ' more RFCs have') + ' no sub-issue on record.' : '') + '</p></fieldset>';
  }
  // Pure: what the filters leave out of the chosen RFC, with the range that
  // shows it all; null when nothing.
  function rfcMore(dto, today) {
    var r = dto.rfc && (dto.rfc_options || []).filter(function (o) { return o.id === dto.rfc; })[0];
    if (!r || !(r.total > r.count) || !r.first_opened) return null;
    var first = new Date(Math.max(Date.parse(r.first_opened), Date.parse(today) - (RANGE_MAX_DAYS - 1) * DAY_MS)).toISOString().slice(0, 10);
    // A range that already starts there is limited by the record, not by us.
    if (dto.custom && !(dto.repos || []).length && Date.parse(dto.asked_from) <= Date.parse(first)) return null;
    return { left: r.total - r.count, from: first, to: today };
  }
  // Pure: the drawing between two of the same shape, t from 0 to 1.
  function tween(a, b, t) {
    var from = String(a).match(NUMBER), i = 0;
    return String(b).replace(NUMBER, function (n) { var x = Number(from[i++]); return r2(x + (Number(n) - x) * t); });
  }
  // What the other flow charts of the section draw with (flow-charts.js).
  api.kit = { esc: esc, r2: r2, share: share, when: when, ribbon: ribbon, text: text, color: pageColor, contentWidth: contentWidth, NARROW_PX: NARROW_PX };
  if (typeof module !== 'undefined' && module.exports) { module.exports = api; return; }

  // ── The card ──────────────────────────────────────────────────────────────
  var sel = { repos: [], hours: 0, from: '', to: '', view: VIEW_FLOW, compare: false, trace: '', people: [], as: [], rfc: '' };
  var state = { dto: null, at: 0, pinned: '', shown: '', failed: false, busy: false, width: 0, tight: 0, table: false, picking: '', rangeErr: '', said: '',
    sectionRepo: '', items: null, itemsFor: '', group: '', sort: 'newest', all: false };
  function keep() {
    try { localStorage.setItem(STORE_KEY, JSON.stringify(sel)); } catch (e) { /* not kept */ }
    try { history.replaceState(history.state, '', location.pathname + writeAddress(location.search, sel) + location.hash); } catch (e) { /* not allowed here */ }
  }
  // A link wins over what this browser chose last, and is not kept until the
  // reader changes something.
  function restore(repo) {
    var from = readAddress(location.search);
    if (!from) {
      try { from = JSON.parse(localStorage.getItem(STORE_KEY) || 'null'); } catch (e) { from = null; }
      if (from) {
        ['repos', 'people', 'as'].forEach(function (k) { if (!Array.isArray(from[k])) from[k] = []; });
        from = readAddress(writeAddress('', Object.assign({}, sel, from)));
      }
    }
    if (from) sel = from; else if (repo) sel.repos = [repo];
  }
  function card() { return document.getElementById(CARD_ID); }

  function pill(attr, value, label, on, title) { return '<button type="button" ' + attr + '="' + esc(value) + '" class="' + (on ? 'active' : '') + '" aria-pressed="' + on + '"' + (title ? ' title="' + esc(title) + '"' : '') + '>' + esc(label) + '</button>'; }
  function controlsHtml(dto) {
    var today = new Date().toISOString().slice(0, 10), watched = (dto.watched || []).slice(), picked = {};
    sel.repos.forEach(function (r) { picked[r.toLowerCase()] = true; if (!watched.some(function (w) { return w.toLowerCase() === r.toLowerCase(); })) watched.push(r); });
    var repoWord = !sel.repos.length ? 'All repos' : sel.repos.length === 1 ? shortRepo(sel.repos[0]) : sel.repos.length + ' repos';
    var peopleWord = !sel.people.length ? 'Everyone' : sel.people.length === 1 ? personLabel(dto, sel.people[0]) : sel.people.length + ' people';
    // The Evidence card's own time pills and date row, so the section has one
    // kind of time control.
    return '<div class="wtw-head"><h3 class="wtw-title">Where the work went</h3><div class="gov-pr-models-toggle" role="group" aria-label="View">' +
      pill('data-wtw-view', VIEW_FLOW, 'Where it went', sel.view === VIEW_FLOW) + pill('data-wtw-view', VIEW_STAGES, 'By stage', sel.view === VIEW_STAGES) + '</div>' +
      '<div class="gov-pr-models-toggle" role="group" aria-label="Time">' + (dto.windows || []).map(function (h) { return pill('data-wtw-hours', h, windowName(h), !sel.from && h === (sel.hours || dto.windows[0]), 'Opened in the last ' + windowWord(h)); }).join('') +
      '<button type="button" data-wtw-open="range" class="' + (sel.from ? 'active' : '') + '" aria-expanded="' + (state.picking === 'range') + '" title="Pick a from/to date range">Custom</button></div>' +
      '<div class="gov-pr-models-toggle"><button type="button" data-wtw-open="repos" class="' + (sel.repos.length ? 'active' : '') + '" aria-expanded="' + (state.picking === 'repos') + '" title="Pick one or several repositories">' + esc(repoWord) + ' \u25be</button>' +
      '<button type="button" data-wtw-open="people" class="' + (sel.people.length ? 'active' : '') + '" aria-expanded="' + (state.picking === 'people') + '" title="Pick one or several people or agents">' + esc(peopleWord) + ' \u25be</button>' +
      ((dto.rfc_options || []).length || sel.rfc ? '<button type="button" data-wtw-open="rfcs" class="' + (sel.rfc ? 'active' : '') + '" aria-expanded="' + (state.picking === 'rfcs') + '" title="Follow the work under one RFC">' + esc(sel.rfc ? 'RFC ' + shortRepo(sel.rfc) : 'All RFCs') + ' \u25be</button>' : '') +
      pill('data-wtw-compare', '1', 'Compare', sel.compare, 'Show the change against the period before') + '</div>' +
      '<div class="wtw-actions"><button type="button" class="hv-btn btn-secondary btn-sm" data-wtw-copy title="Copy a link to this chart with these filters">Copy link</button>' +
      (dto.total > TINY ? '<button type="button" class="hv-btn btn-secondary btn-sm" data-wtw-export title="Counts and category names only: no items, people or repository names">Download SVG</button>' : '') + '</div></div>' +
      (state.picking === 'range' ? '<div class="ev-custom-range wtw-pick" role="group" aria-label="Custom date range"><label>from <input type="date" name="wtw-from" value="' + esc(sel.from) + '" max="' + today + '"></label><label>to <input type="date" name="wtw-to" value="' + esc(sel.to) + '" max="' + today + '"></label><button type="button" data-wtw-apply>Apply</button><span>Both days are included, in UTC.</span>' +
        (state.rangeErr ? '<span class="ev-range-err" role="alert">' + esc(state.rangeErr) + '</span>' : '') + '</div>' : '') +
      (state.picking === 'repos' ? '<fieldset class="wtw-pick wtw-choices"><legend>Repositories</legend><label><input type="checkbox" data-wtw-repo=""' + (sel.repos.length ? '' : ' checked') + '> All repos</label>' +
        watched.map(function (r) { return '<label><input type="checkbox" data-wtw-repo="' + esc(r) + '"' + (picked[r.toLowerCase()] ? ' checked' : '') + '> ' + esc(r) + '</label>'; }).join('') + '</fieldset>' : '') +
      (state.picking === 'people' ? peopleHtml(dto, sel) : '') + (state.picking === 'rfcs' ? rfcsHtml(dto, sel) : '') +
      '<p class="wtw-said" role="status" data-wtw-said>' + esc(state.said) + '</p>';
  }
  function rfcMoreHtml(dto) {
    var more = rfcMore(dto, new Date().toISOString().slice(0, 10));
    return more ? '<p class="wtw-tools">' + esc(more.left === 1 ? '1 more issue under this RFC is' : more.left + ' more issues under this RFC are') + ' outside this range' + (sel.people.length ? ', whoever had a part in them' : '') + (sel.repos.length ? ' or these repositories' : '') + '. <button type="button" class="wtw-link" data-wtw-rfc-all>Show the whole RFC</button></p>' : '';
  }
  function cardHtml(dto, width) {
    var head = controlsHtml(dto);
    if (!dto.ready) return head + '<p class="wtw-caption">' + ((dto.repos || []).length && (dto.watched || []).length ? 'The hive has no issue record for this selection.' : 'This hive has not read its issues from GitHub yet. It does so within minutes of starting, once GitHub\u2019s request limit leaves room for it, and then every hour. The chart appears here by itself.') + '</p>';
    var notes = limits(dto);
    var caption = '<p class="wtw-caption">' + esc(cohort(dto)) + '</p>' + (notes.length ? '<ul class="wtw-limits">' + notes.map(function (l) { return '<li>' + esc(l) + '</li>'; }).join('') + '</ul>' : '') + rfcMoreHtml(dto);
    if (!dto.total) {
      var wider = (dto.windows || []).filter(function (h) { return !dto.custom && h > dto.hours; })[0];
      return head + '<p class="wtw-summary">No issues were opened ' + esc(period(dto) + where(dto)) + '.</p>' + caption +
        '<p class="wtw-tools">' + (wider ? '<button type="button" class="hv-btn btn-secondary btn-sm" data-wtw-hours="' + wider + '">Look at the last ' + windowWord(wider) + '</button>' : '') + (sel.repos.length ? '<button type="button" class="hv-btn btn-secondary btn-sm" data-wtw-repo-all>Look at all repos</button>' : '') +
        (sel.people.length ? '<button type="button" class="hv-btn btn-secondary btn-sm" data-wtw-everyone>Look at everyone\u2019s work</button>' : '') + '</p>';
    }
    // The words over the chart are the whole chart's, whatever is followed: they
    // must not change length under the pointer.
    var change = compared(dto, ''), changeHtml = change ? '<p class="wtw-change">' + esc(change) + '</p>' : '';
    if (dto.total <= TINY) return head + '<p class="wtw-summary">' + issues(dto.total) + ': too few for a flow. Here ' + (dto.total === 1 ? 'it is' : 'they are') + '.</p>' + caption + changeHtml + '<div data-wtw-items></div>';
    return head + '<p class="wtw-summary">' + esc(headline(dto, sel.view, '')) + '</p>' + caption + changeHtml +
      '<div class="wtw-detail" data-wtw-detail></div>' +
      (width < NARROW_PX || width === state.tight ? barsHtml(dto, sel.view, sel.trace) : chartSvg(dto, sel.view, width, sel.trace)) +
      '<div data-wtw-items></div>' +
      '<details class="wtw-data"' + (state.table ? ' open' : '') + '><summary>Show as a table</summary>' + tableHtml(dto, sel.view, sel.trace) + '</details>';
  }
  // Runs a change that can make the page shorter, such as a list that goes away,
  // and keeps the chart where it is on the screen: a page scrolled to its end
  // would otherwise be pulled down.
  function steady(change) {
    var el = card(), chart = function () { return el && el.querySelector('[data-wtw-detail]'); }, was = chart(), at = was && was.getBoundingClientRect().top;
    change();
    var now = chart(), box = el && el.querySelector('[data-wtw-items]');
    if (!was || !now || !box) return;
    var moved = now.getBoundingClientRect().top - at;
    if (moved < 1) return;
    box.style.minHeight = Math.ceil(box.offsetHeight + moved) + 'px';
    for (var up = el; up; up = up.parentElement) {
      var flow = getComputedStyle(up).overflowY;
      if (up.scrollHeight > up.clientHeight && (flow === 'auto' || flow === 'scroll' || up === document.scrollingElement)) { up.scrollTop += moved; return; }
    }
  }
  function put(el, html) { if (el && el.wtwHtml !== html) { el.innerHTML = html; el.wtwHtml = html; } }
  function mark() {
    var el = card(), dto = state.dto;
    if (!el || !dto) return;
    el.querySelectorAll('[data-wtw-band]').forEach(function (b) { b.setAttribute('aria-pressed', String(b.getAttribute('data-wtw-band') === state.pinned)); });
    var id = state.shown || state.pinned;
    put(el.querySelector('[data-wtw-detail]'), tracingHtml(dto, sel.view, sel.trace) + detailHtml(dto, id, !!state.pinned && id === state.pinned, sel.trace));
    drawItems();
  }
  function listed() { return state.dto && state.dto.total && state.dto.total <= TINY ? 'all' : state.pinned; }
  function drawItems() {
    var el = card(), box = el && el.querySelector('[data-wtw-items]'), band = listed();
    if (!box) return;
    // steady() pads this box when a change would otherwise pull the page out
    // from under a scroll at its end, and every crossing of a lane lands here
    // through mark(). The pad stays on while the list is drawn and measured: to
    // read a height without it makes the browser pull the scroll back at once.
    // It goes when the list alone is taller.
    fillItems(box, band);
    var pad = parseFloat(box.style.minHeight) || 0;
    if (pad && box.offsetHeight > pad) box.style.minHeight = '';
  }
  function fillItems(box, band) {
    if (!band) { put(box, ''); return; }
    var source = band.indexOf('source:') === 0 ? '' : sel.trace, ask = query(sel) + '&band=' + encodeURIComponent(band) + (source ? '&source=' + encodeURIComponent(source) : '') + ' ' + state.dto.as_of;
    if (state.itemsFor !== ask) {
      state.itemsFor = ask; state.items = null; state.all = false;
      fetch(ITEMS_API + '?' + ask.split(' ')[0]).then(function (r) { if (!r.ok) throw new Error('HTTP ' + r.status); return r.json(); })
        .then(function (d) { if (state.itemsFor === ask) { state.items = d; steady(drawItems); } })
        .catch(function () { if (state.itemsFor === ask) { state.items = false; steady(drawItems); state.itemsFor = ''; } });
    }
    if (state.items === null) { put(box, '<p class="wtw-caption">Reading the list\u2026</p>'); return; }
    // The chart stands without its list, so a list that cannot be read is one
    // quiet line.
    if (!state.items) { put(box, '<p class="wtw-caption">The list cannot be read right now. The numbers above are not affected.</p>'); return; }
    var group = state.group || (band.indexOf('outcome:') === 0 ? 'source' : band === 'all' ? 'none' : 'outcome');
    put(box, itemsHtml(state.items, { asOf: state.dto.as_of, group: group, sort: state.sort, all: state.all, monitor: typeof root.hamFilter === 'function' && typeof root.ocNavigate === 'function' }));
  }
  function contentWidth(el) {
    var cs = getComputedStyle(el);
    return Math.min(MAX_WIDTH_PX, Math.floor(el.clientWidth - parseFloat(cs.paddingLeft || 0) - parseFloat(cs.paddingRight || 0)));
  }
  // A skin's font can be wider than the room beside the bands. A name that
  // would be cut off gives this width the bars instead.
  function cutOff(el) {
    var svg = el.querySelector('.wtw-svg');
    if (!svg) return false;
    var box = svg.getBoundingClientRect();
    return Array.prototype.some.call(svg.querySelectorAll('text'), function (t) { var r = t.getBoundingClientRect(); return r.left < box.left - 1 || r.right > box.right + 1; });
  }
  // Where every band stands, so that the next drawing can start from it.
  function places(el) {
    var at = {};
    el.querySelectorAll('g[data-wtw-band]').forEach(function (g) {
      var path = g.querySelector('.wtw-ribbon'), bar = g.querySelector('rect'), name = g.querySelector('text');
      at[g.getAttribute('data-wtw-band')] = [[path, 'd'], [bar, 'y'], [bar, 'height'], [name, 'y']].map(function (x) { return { el: x[0], attr: x[1], value: x[0].getAttribute(x[1]) }; });
    });
    return at;
  }
  var moving = 0;
  function move(el, before) {
    var after = places(el), steps = [], start = 0, run = ++moving;
    if (!Object.keys(before).length || (root.matchMedia && root.matchMedia('(prefers-reduced-motion: reduce)').matches)) return;
    Object.keys(after).forEach(function (id) {
      after[id].forEach(function (a, i) { if (before[id] && before[id][i].value !== a.value) steps.push({ el: a.el, attr: a.attr, from: before[id][i].value, to: a.value }); });
    });
    if (!steps.length) return;
    var frame = function (now) {
      if (run !== moving) return;
      start = start || now;
      var t = Math.min(1, (now - start) / MOVE_MS), eased = 1 - Math.pow(1 - t, 3);
      steps.forEach(function (s) { s.el.setAttribute(s.attr, t < 1 ? tween(s.from, s.to, eased) : s.to); });
      if (t < 1) requestAnimationFrame(frame);
    };
    steps.forEach(function (s) { s.el.setAttribute(s.attr, s.from); });
    requestAnimationFrame(frame);
  }
  var FOCUS = ['data-wtw-band', 'data-wtw-view', 'data-wtw-hours', 'data-wtw-open', 'data-wtw-compare', 'data-wtw-repo', 'data-wtw-person', 'data-wtw-as', 'data-wtw-rfc', 'data-wtw-copy', 'name'];
  var drawnHtml = '';
  function draw() {
    var el = card();
    if (!el) return;
    el.setAttribute('aria-busy', String(state.busy));
    if (!state.dto) {
      if (state.failed) el.innerHTML = '<p class="wtw-caption" role="status">Where the work went could not be read. This page tries again by itself.</p>';
      return;
    }
    var width = contentWidth(el);
    if (width <= 0) return; // folded away: the observer draws it when it opens
    state.width = width;
    var html = cardHtml(state.dto, width);
    if (html !== drawnHtml) {
      // A redraw keeps the keyboard where it was.
      var focus = document.activeElement, attr = focus && el.contains(focus) && FOCUS.filter(function (a) { return focus.hasAttribute(a); })[0];
      var value = attr && focus.getAttribute(attr), before = places(el);
      el.innerHTML = drawnHtml = html;
      if (cutOff(el)) { state.tight = width; draw(); return; }
      if (attr) el.querySelectorAll('[' + attr + ']').forEach(function (n) { if (n.getAttribute(attr) === value) n.focus({ preventScroll: true }); });
      move(el, before);
    }
    mark();
  }
  // A card with nothing to show asks again on its own: the section's shared
  // refresh may be held up behind another request.
  var retry = 0;
  function retryLater() {
    clearTimeout(retry);
    retry = state.failed || !state.dto || !state.dto.ready ? setTimeout(function () { if (document.hidden) retryLater(); else load(); }, RETRY_MS) : 0;
  }
  // The other flow charts take the time and the repositories from here. Their
  // script is fetched once, after this card stands.
  var FLOW_CHARTS_SCRIPT = '/flow-charts.js';
  var chartsAsked = false;
  function syncCharts() {
    if (root.HiveFlowCharts) { root.HiveFlowCharts.update(query({ hours: sel.hours, from: sel.from, to: sel.to, repos: sel.repos, people: [], as: [] })); return; }
    if (chartsAsked) return;
    chartsAsked = true;
    var script = document.createElement('script');
    script.src = FLOW_CHARTS_SCRIPT;
    script.addEventListener('load', syncCharts);
    script.addEventListener('error', function () { chartsAsked = false; });
    document.head.appendChild(script);
  }
  function load() {
    var want = query(sel);
    syncCharts();
    state.at = Date.now(); state.busy = true;
    if (card()) card().setAttribute('aria-busy', 'true');
    return fetch(API + (want ? '?' + want : '')).then(function (r) {
      if (want !== query(sel)) return; // a newer choice is on its way
      if (r.status === 400 && (sel.hours || sel.from)) { sel.hours = 0; sel.from = sel.to = ''; return load(); } // the window is no longer on offer
      if (!r.ok) throw new Error('HTTP ' + r.status);
      return r.json().then(function (dto) {
        if (want !== query(sel)) return;
        state.dto = dto; state.failed = state.busy = false;
        if (sel.trace && !sourceOf(dto, sel.trace)) sel.trace = '';
        if (state.pinned && !findBand(dto, state.pinned, sel.trace)) state.pinned = '';
        draw(); retryLater();
      });
    }).catch(function () {
      if (want !== query(sel)) return;
      state.failed = true; state.busy = false;
      // The last chart stays, and says that it is not the one asked for.
      state.said = state.dto ? 'This selection could not be read. The chart shows the last one that was.' : '';
      draw(); state.said = ''; retryLater();
    });
  }
  function choose(change) { Object.assign(sel, change); state.shown = ''; keep(); }
  function say(words) { state.said = words; var el = card().querySelector('[data-wtw-said]'); if (el) el.textContent = words; drawnHtml = ''; state.said = ''; }
  function exportNow() {
    var cs = getComputedStyle(card());
    var svg = exportSvg(state.dto, sel.view, function (name) { return cs.getPropertyValue(TOKENS[name]).trim() || 'currentColor'; }, cs.fontFamily, sel.trace);
    var url = URL.createObjectURL(new Blob([svg], { type: 'image/svg+xml' })), a = document.createElement('a');
    a.href = url;
    a.download = 'where-the-work-went' + (sel.view === VIEW_STAGES ? '-by-stage' : '') + '-' + (sel.from ? sel.from + '-to-' + sel.to : state.dto.hours + 'h') + '.svg';
    document.body.appendChild(a); a.click(); a.remove();
    setTimeout(function () { URL.revokeObjectURL(url); }, 0);
  }
  function copyLink() {
    var link = location.origin + location.pathname + writeAddress('', sel) + SECTION_HASH;
    (navigator.clipboard ? navigator.clipboard.writeText(link) : Promise.reject()).then(function () { say('Link copied.'); }, function () { say(link); });
  }
  function showInMonitor() {
    var refs = ((state.items || {}).items || []).filter(function (it) { return !it.closed_at; }).slice(0, MONITOR_MAX).map(function (it) { return it.repo + '#' + it.number; });
    root.ocNavigate('activity-monitor-section');
    root.hamFilter('reset');
    root.hamFilter('q', refs.join(' '));
  }
  // A source is followed through the whole chart; any other band only lists.
  function pin(id) {
    if (id.indexOf('source:') === 0) {
      var key = id.slice('source:'.length), off = sel.trace === key && state.pinned === id;
      state.pinned = off ? '' : id;
      choose({ trace: off ? '' : key });
      steady(draw);
      return;
    }
    state.pinned = state.pinned === id ? '' : id;
    state.shown = '';
    steady(mark);
  }
  function letGo() { state.pinned = state.shown = ''; choose({ trace: '' }); steady(draw); }
  function bandOf(e) { var g = e.target.closest && e.target.closest('[data-wtw-band]'); return g ? g.getAttribute('data-wtw-band') : ''; }
  var repoTimer = 0;
  function pickRepo(box) {
    var repo = box.getAttribute('data-wtw-repo'), left = sel.repos.filter(function (r) { return r.toLowerCase() !== repo.toLowerCase(); });
    choose({ repos: !repo ? [] : box.checked ? left.concat(repo) : left });
    loadSoon();
  }
  function pickPerson(box) {
    var id = box.getAttribute('data-wtw-person'), left = sel.people.filter(function (p) { return p !== id; });
    if (left.length >= PEOPLE_MAX && box.checked) { box.checked = false; say('At most ' + PEOPLE_MAX + ' at a time.'); return; }
    choose({ people: !id ? [] : box.checked ? left.concat(id) : left });
    loadSoon();
  }
  function pickWay(box) {
    var way = box.getAttribute('data-wtw-as'), all = Object.keys(WAYS);
    var ways = all.filter(function (w) { return w === way ? box.checked : !sel.as.length || sel.as.indexOf(w) >= 0; });
    if (!ways.length) { box.checked = true; return; } // one way has to stay
    choose({ as: waysOf(ways) });
    loadSoon();
  }
  function loadSoon() {
    draw();
    clearTimeout(repoTimer);
    repoTimer = setTimeout(load, REPO_WAIT_MS); // several boxes are one request
  }
  function mount(repo) {
    var el = card();
    state.sectionRepo = repo || '';
    restore(state.sectionRepo);
    el.addEventListener('click', function (e) {
      var t = e.target.closest('button'), id = bandOf(e), has = function (a) { return t.hasAttribute('data-wtw-' + a); };
      if (id) { pin(id); return; }
      if (!t) return;
      if (has('unpin') || has('untrace')) letGo();
      else if (has('export')) exportNow();
      else if (has('copy')) copyLink();
      else if (has('monitor')) showInMonitor();
      else if (has('all')) { state.all = true; drawItems(); }
      else if (has('view')) { state.pinned = sel.trace ? 'source:' + sel.trace : ''; choose({ view: t.getAttribute('data-wtw-view') }); draw(); }
      else if (has('hours')) { state.picking = ''; choose({ hours: Number(t.getAttribute('data-wtw-hours')), from: '', to: '' }); load(); }
      else if (has('compare')) { choose({ compare: !sel.compare }); load(); }
      else if (has('repo-all')) { choose({ repos: [] }); load(); }
      else if (has('everyone')) { choose({ people: [], as: [] }); load(); }
      else if (has('rfc-all')) {
        var more = rfcMore(state.dto, new Date().toISOString().slice(0, 10));
        if (more) { choose({ repos: [], hours: 0, from: more.from, to: more.to }); load(); }
      }
      else if (has('open')) {
        var which = t.getAttribute('data-wtw-open');
        state.picking = state.picking === which ? '' : which; state.rangeErr = '';
        draw();
        var first = state.picking && el.querySelector('.wtw-pick input');
        if (first) first.focus({ preventScroll: true });
      } else if (has('apply')) {
        var from = el.querySelector('[name="wtw-from"]').value, to = el.querySelector('[name="wtw-to"]').value;
        state.rangeErr = rangeError(from, to);
        if (state.rangeErr) { drawnHtml = ''; draw(); el.querySelector('[name="wtw-from"]').value = from; el.querySelector('[name="wtw-to"]').value = to; return; }
        choose({ hours: 0, from: from, to: to }); load();
      }
    });
    el.addEventListener('change', function (e) {
      if (e.target.hasAttribute('data-wtw-repo')) pickRepo(e.target);
      else if (e.target.hasAttribute('data-wtw-person')) pickPerson(e.target);
      else if (e.target.hasAttribute('data-wtw-as')) pickWay(e.target);
      else if (e.target.hasAttribute('data-wtw-rfc')) { choose({ rfc: e.target.getAttribute('data-wtw-rfc') }); loadSoon(); }
      else if (e.target.hasAttribute('data-wtw-group')) { state.group = e.target.value; drawItems(); }
      else if (e.target.hasAttribute('data-wtw-sort')) { state.sort = e.target.value; drawItems(); }
    });
    el.addEventListener('keydown', function (e) {
      // An SVG group is not a button, so the keys are given to it.
      if ((e.key === 'Enter' || e.key === ' ') && e.target.matches('g[data-wtw-band]')) { e.preventDefault(); pin(bandOf(e)); }
      else if (e.key === 'Escape' && state.picking) { state.picking = ''; draw(); }
      else if (e.key === 'Escape' && (state.pinned || sel.trace)) letGo();
    });
    ['pointerover', 'focusin'].forEach(function (type) {
      el.addEventListener(type, function (e) { var id = bandOf(e); if (id && id !== state.shown) { state.shown = id; mark(); } });
    });
    // Off the bands, the panel goes back to the one that is held.
    el.addEventListener('pointerout', function (e) { if (bandOf(e) && state.pinned && !(e.relatedTarget && e.relatedTarget.closest && e.relatedTarget.closest('[data-wtw-band]'))) { state.shown = ''; mark(); } });
    el.addEventListener('toggle', function (e) { if (e.target.matches('.wtw-data')) { state.table = e.target.open; drawnHtml = ''; } }, true);
    if (typeof ResizeObserver !== 'undefined') new ResizeObserver(function () { if (contentWidth(el) !== state.width) requestAnimationFrame(draw); }).observe(el);
    if (sel.trace) state.pinned = 'source:' + sel.trace;
    return load();
  }
  api.mount = mount;
  // Every refresh of the section passes through here. The section's own
  // repository filter carries over when it changes.
  api.update = function (repo) {
    if ((repo || '') !== state.sectionRepo) { state.sectionRepo = repo || ''; choose({ repos: repo ? [repo] : [] }); return load(); }
    if (Date.now() - state.at >= REFRESH_MS) return load();
    syncCharts();
    return Promise.resolve();
  };
  root.HiveWorkFlow = api;
})(typeof window !== 'undefined' ? window : globalThis);
