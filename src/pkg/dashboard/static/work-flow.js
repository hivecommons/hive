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
  var STORE_KEY = 'hive.workFlow';
  var VIEW_FLOW = 'flow', VIEW_STAGES = 'stages';
  var REFRESH_MS = 60000;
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
  var LABEL_GAP_PX = 8;
  var TOP_PX = 26;
  var BOTTOM_PX = 10;
  var TOTAL_AT = 0.3, BRANCH_AT = 0.62;   // shares of the space between the labels
  var BRANCH_GAP_PX = 24;
  var STAGE_DROP_PX = 18;
  var STAGE_EXIT_AT = 0.55;
  var STAGE_TOP_PX = 44;
  var LINE_PX = 15;
  var EXPORT_PAD_PX = 24;
  var EXPORT_HEAD_PX = 56;
  var HOURS_PER_DAY = 24;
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
  function when(iso) {
    var d = new Date(iso);
    return isNaN(d) ? '' : d.toLocaleString(undefined, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
  }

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
      var h = b.count * scale, slot = Math.max(h, ROW_PX), row = { band: b, h: h, y: y + (slot - h) / 2, mid: y + slot / 2 };
      y += slot + ROW_GAP_PX;
      return row;
    });
    return { rows: rows, height: Math.max(0, y - ROW_GAP_PX) };
  }
  // How a band takes the pointer and the keyboard. An exported picture is
  // dead, so it has none of it.
  function bandOpen(id, label, count, total, live) {
    if (!live) return '<g>';
    return '<g class="wtw-band" data-wtw-band="' + esc(id) + '" data-wtw-count="' + count + '" role="button" tabindex="0" aria-label="' +
      esc(label + ': ' + issues(count) + ', ' + share(count, total)) + '">';
  }
  function bandPath(d, h, color, strong, live) {
    return '<path ' + (live ? 'class="wtw-ribbon" data-wtw-h="' + r2(h) + '" ' : '') + 'd="' + d + '" fill="' + color + '" fill-opacity="' + (strong ? '0.5' : '0.32') +
      '" stroke="' + color + '" stroke-opacity="0.5" stroke-width="0.5"/>';
  }

  function flowBody(dto, width, color, live) {
    var total = dto.total, scale = TRUNK_PX / total;
    var left = column(drawn(dto.sources), scale);
    var outcomes = drawn(dto.outcomes);
    var good = outcomes.filter(function (b) { return b.group === 'good'; });
    var rest = outcomes.filter(function (b) { return b.group !== 'good'; });
    var right = column(good.concat(rest), scale);
    var goodCount = good.reduce(function (n, b) { return n + b.count; }, 0), restCount = total - goodCount;
    var gap = goodCount && restCount ? BRANCH_GAP_PX : 0;
    var height = Math.max(left.height, right.height, TRUNK_PX + gap);
    var x0 = LEFT_LABEL_PX, x3 = width - RIGHT_LABEL_PX, span = x3 - x0;
    var xTotal = x0 + span * TOTAL_AT, xBranch = x0 + span * BRANCH_AT;
    var top = TOP_PX, yTotal = top + (height - TRUNK_PX) / 2, yBranch = top + (height - TRUNK_PX - gap) / 2;
    var yLeft = top + (height - left.height) / 2, yRight = top + (height - right.height) / 2;
    var svg = '', at = yTotal;

    left.rows.forEach(function (row) {
      var b = row.band, y = yLeft + row.y, c = color('source');
      svg += bandOpen('source ' + b.key, b.label, b.count, total, live) +
        bandPath(ribbon(x0 + NODE_PX, y, xTotal, at, row.h), row.h, c, false, live) + node(x0, y, row.h, c) +
        text(x0 - LABEL_GAP_PX, yLeft + row.mid + 4, 'end', color('text'), esc(b.label) + '  <tspan font-weight="600">' + b.count + '</tspan> <tspan fill="' + color('muted') + '">' + esc(share(b.count, total)) + '</tspan>') + '</g>';
      at += row.h;
    });
    svg += node(xTotal, yTotal, TRUNK_PX, color('muted')) +
      text(xTotal + NODE_PX / 2, yTotal - LABEL_GAP_PX, 'middle', color('text'), total + ' opened', true);

    // The total splits in two: what merged, and everything that has not.
    var yRest = yBranch + goodCount * scale + gap;
    if (goodCount) svg += '<path d="' + ribbon(xTotal + NODE_PX, yTotal, xBranch, yBranch, goodCount * scale) + '" fill="' + color('good') + '" fill-opacity="0.32"/>' + node(xBranch, yBranch, goodCount * scale, color('good'));
    if (restCount) {
      svg += '<path d="' + ribbon(xTotal + NODE_PX, yTotal + goodCount * scale, xBranch, yRest, restCount * scale) + '" fill="' + color('trunk') + '" fill-opacity="0.28"/>' + node(xBranch, yRest, restCount * scale, color('trunk')) +
        text(xBranch + NODE_PX / 2, yRest - LABEL_GAP_PX, 'middle', color('text'), restCount + ' not merged', true);
    }
    var from = { good: yBranch, rest: yRest };
    right.rows.forEach(function (row) {
      var b = row.band, y = yRight + row.y, side = b.group === 'good' ? 'good' : 'rest', c = color(b.group);
      svg += bandOpen('outcome ' + b.key, b.label, b.count, total, live) +
        bandPath(ribbon(xBranch + NODE_PX, from[side], x3, y, row.h), row.h, c, side === 'good', live) + node(x3, y, row.h, c) +
        text(x3 + NODE_PX + LABEL_GAP_PX, yRight + row.mid + 4, 'start', color('text'), '<tspan font-weight="600">' + b.count + '</tspan> <tspan fill="' + color('muted') + '">' + esc(share(b.count, total)) + '</tspan>  ' + esc(b.label)) + '</g>';
      from[side] += row.h;
    });
    return { height: top + height + BOTTOM_PX, body: svg };
  }

  function stagesBody(dto, width, color, live) {
    var total = dto.total, stages = dto.stages || [], scale = TRUNK_PX / total, last = stages.length - 1;
    var step = (width - NODE_PX) / Math.max(1, last + 0.6), svg = '', height = 0;
    stages.forEach(function (s, i) {
      var x = step * i, h = s.entered * scale, y = STAGE_TOP_PX, goes = i < last ? stages[i + 1].entered : 0, gone = goes * scale;
      var c = color(i === last ? 'good' : 'source');
      svg += text(x, STAGE_TOP_PX - LINE_PX - LABEL_GAP_PX, 'start', color('text'), esc(s.label), true) +
        text(x, STAGE_TOP_PX - LABEL_GAP_PX, 'start', color('muted'), s.entered + ' · ' + esc(share(s.entered, total)));
      if (goes) svg += '<path d="' + ribbon(x + NODE_PX, y, x + step, y, gone) + '" fill="' + color(i + 1 === last ? 'good' : 'source') + '" fill-opacity="0.32"/>';
      svg += node(x, y, h, c);
      // What stops here leaves below what goes on, and is named under it.
      var exits = i === last ? [] : [['waiting', s.waiting, 'waiting'], ['closed', s.closed, 'lost']].filter(function (e) { return e[1] > 0; });
      var from = y + gone, xEnd = x + step * STAGE_EXIT_AT;
      var line = from + STAGE_DROP_PX + (h - gone) + ROW_GAP_PX * (exits.length - 1) + LINE_PX + 2;
      exits.forEach(function (e, n) {
        var eh = e[1] * scale, yEnd = from + STAGE_DROP_PX + ROW_GAP_PX * n, ec = color(e[2]);
        svg += bandOpen('stage ' + i + ' ' + e[0], stopLabel(s.label, e[0]), e[1], total, live) +
          bandPath(ribbon(x + NODE_PX, from, xEnd, yEnd, eh), eh, ec, true, live) + node(xEnd, yEnd, eh, ec) +
          text(x + NODE_PX, line + LINE_PX * n, 'start', color('text'), '<tspan font-weight="600">' + e[1] + '</tspan> ' + e[0] + ' <tspan fill="' + color('muted') + '">' + esc(share(e[1], total)) + '</tspan>') + '</g>';
        from += eh;
      });
      height = Math.max(height, y + h, exits.length ? line + LINE_PX * (exits.length - 1) : 0);
    });
    return { height: height + BOTTOM_PX, body: svg };
  }

  function worstStage(dto) {
    return (dto.stages || []).slice(0, -1).reduce(function (best, s) {
      return s.waiting + s.closed > (best ? best.waiting + best.closed : 0) ? s : best;
    }, null);
  }
  // Pure: the chart as one sentence, for a screen reader and the caption.
  function summary(dto, view) {
    if (view === VIEW_STAGES) {
      var s = worstStage(dto);
      return s ? 'Most stops at ' + s.label + ': ' + issues(s.waiting + s.closed) + ', ' + share(s.waiting + s.closed, dto.total) + ' (' + s.waiting + ' waiting, ' + s.closed + ' closed).' : 'Nothing stopped on the way.';
    }
    var merged = drawn(dto.outcomes).filter(function (b) { return b.group === 'good'; }).reduce(function (n, b) { return n + b.count; }, 0);
    return merged + ' of ' + issues(dto.total) + ' merged, ' + share(merged, dto.total) + '.';
  }
  function body(dto, view, width, color, live) {
    return (view === VIEW_STAGES ? stagesBody : flowBody)(dto, width, color, live);
  }
  // Pure: the chart at a width.
  function chartSvg(dto, view, width) {
    var b = body(dto, view, width, pageColor, true);
    return '<svg class="wtw-svg" width="' + width + '" height="' + r2(b.height) + '" viewBox="0 0 ' + width + ' ' + r2(b.height) + '" role="group" aria-label="' + esc(summary(dto, view)) + '">' + b.body + '</svg>';
  }

  // Pure: the cohort in words. The same words stand on an exported picture.
  function cohort(dto) {
    return 'Issues opened in the last ' + windowWord(dto.hours) + ', followed to where each stands now. Every issue is counted once.';
  }
  function coverage(dto) {
    if (dto.complete || !dto.from || !dto.to) return '';
    var asked = dto.hours, has = (new Date(dto.to) - new Date(dto.from)) / HOUR_MS;
    if (!(has < asked)) return '';
    var unit = asked > HOURS_PER_DAY ? 'days' : 'hours', per = unit === 'days' ? HOURS_PER_DAY : 1;
    return 'The hive’s issue record covers only the last ' + Math.round(has / per * 10) / 10 + ' of these ' + asked / per + ' ' + unit + '. Older issues are missing here, not lost.';
  }

  // Pure: the picture to download. Colours are resolved, and it holds counts
  // and category names only: no items, titles, logins, repositories or links.
  function exportSvg(dto, view, color, font) {
    var b = body(dto, view, EXPORT_WIDTH_PX, color, false), w = EXPORT_WIDTH_PX + 2 * EXPORT_PAD_PX;
    var foot = [coverage(dto)].concat(dto.notes || []).filter(Boolean), h = b.height + EXPORT_HEAD_PX + EXPORT_PAD_PX * 2 + foot.length * LINE_PX;
    return '<svg xmlns="http://www.w3.org/2000/svg" width="' + w + '" height="' + r2(h) + '" viewBox="0 0 ' + w + ' ' + r2(h) + '" font-family="' + esc(font || 'sans-serif') + '" font-size="12">' +
      '<title>' + esc(view === VIEW_STAGES ? 'By stage' : 'Where the work went') + '</title><desc>' + esc(summary(dto, view)) + '</desc>' +
      '<rect width="100%" height="100%" fill="' + color('surface') + '"/>' +
      '<g transform="translate(' + EXPORT_PAD_PX + ',' + EXPORT_PAD_PX + ')">' +
      '<g font-size="16">' + text(0, 12, 'start', color('text'), esc(view === VIEW_STAGES ? 'Where the work went, by stage' : 'Where the work went'), true) + '</g>' +
      text(0, 32, 'start', color('muted'), esc(cohort(dto))) +
      '<g transform="translate(0,' + EXPORT_HEAD_PX + ')">' + b.body + '</g>' +
      foot.map(function (line, i) { return text(0, EXPORT_HEAD_PX + b.height + LINE_PX * (i + 1), 'start', color('text'), esc(line)); }).join('') + '</g></svg>';
  }

  // Pure: the same numbers as bars, for a card too narrow for the bands.
  function barsHtml(dto, view) {
    var bar = function (id, label, count, tone) {
      return '<li><button type="button" class="wtw-bar" data-wtw-band="' + esc(id) + '" data-wtw-count="' + count + '"><span class="wtw-bar-name">' + esc(label) + '</span><span class="wtw-bar-n"><b>' + count + '</b> ' + esc(share(count, dto.total)) + '</span>' +
        '<svg class="wtw-bar-fill" width="100%" height="6" aria-hidden="true"><rect width="' + r2(count / dto.total * 100) + '%" height="6" rx="2" fill="' + pageColor(tone) + '"/></svg></button></li>';
    };
    var list = function (title, items) { return items.length ? '<h4 class="wtw-list-title">' + esc(title) + '</h4><ol class="wtw-bars">' + items.join('') + '</ol>' : ''; };
    var ranked = function (bands) { return drawn(bands).sort(function (a, b) { return b.count - a.count; }); };
    if (view === VIEW_STAGES) {
      var items = [];
      (dto.stages || []).forEach(function (s, i) {
        if (i === dto.stages.length - 1) { if (s.entered) items.push({ n: s.entered, html: bar('stage ' + i + ' entered', s.label, s.entered, 'good') }); return; }
        if (s.waiting) items.push({ n: s.waiting, html: bar('stage ' + i + ' waiting', stopLabel(s.label, 'waiting'), s.waiting, 'waiting') });
        if (s.closed) items.push({ n: s.closed, html: bar('stage ' + i + ' closed', stopLabel(s.label, 'closed'), s.closed, 'lost') });
      });
      return list('Where they are, or where they left', items.sort(function (a, b) { return b.n - a.n; }).map(function (x) { return x.html; }));
    }
    return list('Where they came from', ranked(dto.sources).map(function (b) { return bar('source ' + b.key, b.label, b.count, 'source'); })) +
      list('Where they went', ranked(dto.outcomes).map(function (b) { return bar('outcome ' + b.key, b.label, b.count, b.group); }));
  }

  // Pure: the numbers as a table, empty bands included.
  function tableHtml(dto, view) {
    var rows, head;
    if (view === VIEW_STAGES) {
      head = ['Stage', 'Got this far', 'Waiting here', 'Closed here'];
      rows = (dto.stages || []).map(function (s) { return [s.label, s.entered, s.waiting, s.closed]; });
    } else {
      head = ['Band', 'Issues', 'Share'];
      var line = function (side) { return function (b) { return [side + b.label, b.count, share(b.count, dto.total)]; }; };
      rows = (dto.sources || []).map(line('From: ')).concat([['Opened, in total', dto.total, share(dto.total, dto.total)]], (dto.outcomes || []).map(line('To: ')));
    }
    return '<table class="wtw-table"><caption>' + esc(cohort(dto)) + '</caption><thead><tr>' + head.map(function (h) { return '<th scope="col">' + h + '</th>'; }).join('') + '</tr></thead><tbody>' +
      rows.map(function (r) { return '<tr><th scope="row">' + esc(r[0]) + '</th>' + r.slice(1).map(function (c) { return '<td>' + esc(c) + '</td>'; }).join('') + '</tr>'; }).join('') + '</tbody></table>';
  }

  // Pure: the band an id names, with its words and examples.
  function findBand(dto, id) {
    var at = String(id || '').split(' ');
    if (at[0] === 'stage') {
      var i = Number(at[1]), s = (dto.stages || [])[i];
      if (!s) return null;
      if (at[2] === 'entered') return { label: s.label, count: s.entered, definition: 'Merged: a merged pull request worked on it.', examples: [] };
      var waiting = at[2] === 'waiting', n = waiting ? s.waiting : s.closed;
      return n ? { label: stopLabel(s.label, at[2]), count: n, examples: (waiting ? s.waiting_examples : s.closed_examples) || [],
        definition: waiting ? 'Open, and standing at ' + s.label + ' now.' : 'Closed without a merge. ' + s.label + ' is the last stage on record.' } : null;
    }
    var key = String(id || '').slice(at[0].length + 1);
    return drawn(at[0] === 'source' ? dto.sources : dto.outcomes).filter(function (b) { return b.key === key; })[0] || null;
  }
  function detailHtml(dto, id, pinned) {
    var b = findBand(dto, id);
    if (!b) return '<span class="wtw-hint">Point at a band to see what it counts and a few examples. Click it to keep them here.</span>';
    var examples = (b.examples || []).map(function (e) {
      var ref = String(e.repo || '').split('/').pop() + '#' + e.number, name = e.title ? ' ' + esc(e.title) : '';
      return '<li>' + (/^https:\/\//.test(e.url || '') ? '<a href="' + esc(e.url) + '" target="_blank" rel="noopener">' + esc(ref) + '</a>' : esc(ref)) + name + '</li>';
    }).join('');
    return '<div><b>' + esc(b.label) + '</b> · ' + issues(b.count) + ' · ' + esc(share(b.count, dto.total)) + (pinned ? ' <button type="button" class="wtw-unpin" data-wtw-unpin>Let go</button>' : '') + '</div><div>' + esc(b.definition) + '</div>' +
      (examples ? '<ul class="wtw-examples" aria-label="Newest examples">' + examples + '</ul>' : '');
  }

  var api = { chartSvg: chartSvg, exportSvg: exportSvg, barsHtml: barsHtml, tableHtml: tableHtml, detailHtml: detailHtml, findBand: findBand, summary: summary, cohort: cohort, coverage: coverage, share: share, NARROW_PX: NARROW_PX, TRUNK_PX: TRUNK_PX, VIEW_FLOW: VIEW_FLOW, VIEW_STAGES: VIEW_STAGES };
  if (typeof module !== 'undefined' && module.exports) { module.exports = api; return; }

  // ── The card ──────────────────────────────────────────────────────────────
  var state = { view: VIEW_FLOW, hours: 0, repo: '', dto: null, at: 0, pinned: '', shown: '', failed: false, width: 0, tight: 0 };
  try {
    var kept = JSON.parse(localStorage.getItem(STORE_KEY) || '{}');
    if (kept.view === VIEW_STAGES) state.view = VIEW_STAGES;
    if (kept.hours > 0) state.hours = Number(kept.hours);
  } catch (e) { /* a browser that keeps nothing opens on the defaults */ }
  function keep() { try { localStorage.setItem(STORE_KEY, JSON.stringify({ view: state.view, hours: state.hours })); } catch (e) { /* not kept */ } }
  function card() { return document.getElementById(CARD_ID); }

  function cardHtml(dto, width) {
    var pill = function (attr, value, label, on) { return '<button type="button" ' + attr + '="' + esc(value) + '" class="' + (on ? 'active' : '') + '" aria-pressed="' + on + '">' + esc(label) + '</button>'; };
    var controls = '<div class="wtw-head"><h3 class="wtw-title">Where the work went</h3><div class="gov-pr-models-toggle" role="group" aria-label="View">' +
      pill('data-wtw-view', VIEW_FLOW, 'Where it went', state.view === VIEW_FLOW) + pill('data-wtw-view', VIEW_STAGES, 'By stage', state.view === VIEW_STAGES) + '</div>' +
      '<div class="gov-pr-models-toggle" role="group" aria-label="Window">' + (dto.windows || []).map(function (h) { return pill('data-wtw-hours', h, windowWord(h), h === dto.hours); }).join('') + '</div>' +
      (dto.total ? '<button type="button" class="hv-btn btn-secondary btn-sm" data-wtw-export title="Counts and category names only: no items, people or repositories">Download SVG</button>' : '') + '</div>';
    if (!dto.ready) return controls + '<p class="wtw-caption" role="status">The hive has no issue record to draw from yet. It reads one every hour, and the chart appears after that.</p>';
    var limits = [coverage(dto)].concat(dto.notes || []).filter(Boolean);
    var caption = '<p class="wtw-caption">' + esc(cohort(dto)) + ' As of ' + esc(when(dto.to)) + '.</p>' +
      (limits.length ? '<ul class="wtw-limits">' + limits.map(function (l) { return '<li>' + esc(l) + '</li>'; }).join('') + '</ul>' : '');
    if (!dto.total) return controls + caption + '<p class="wtw-caption">No issues were opened in it.</p>';
    return controls + caption + '<p class="wtw-summary">' + esc(summary(dto, state.view)) + '</p>' +
      '<div class="wtw-detail" data-wtw-detail>' + detailHtml(dto, state.pinned || state.shown, !!state.pinned) + '</div>' +
      (width < NARROW_PX || width === state.tight ? barsHtml(dto, state.view) : chartSvg(dto, state.view, width)) +
      '<details class="wtw-data"' + (state.table ? ' open' : '') + '><summary>Show as a table</summary>' + tableHtml(dto, state.view) + '</details>';
  }
  function mark() {
    var el = card();
    if (!el) return;
    el.querySelectorAll('[data-wtw-band]').forEach(function (b) { b.setAttribute('aria-pressed', String(b.getAttribute('data-wtw-band') === state.pinned)); });
    var detail = el.querySelector('[data-wtw-detail]'), html = state.dto ? detailHtml(state.dto, state.pinned || state.shown, !!state.pinned) : '';
    if (detail && detail.wtwHtml !== html) { detail.innerHTML = html; detail.wtwHtml = html; }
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
  var drawnHtml = '';
  function draw() {
    var el = card();
    if (!el) return;
    if (!state.dto) {
      if (state.failed) el.innerHTML = '<p class="wtw-caption" role="status">Where the work went could not be read. The hive tries again on the next refresh.</p>';
      return;
    }
    var width = contentWidth(el);
    if (width <= 0) return; // folded away: the observer draws it when it opens
    state.width = width;
    var shown = state.shown;
    state.shown = '';
    var html = cardHtml(state.dto, width);
    state.shown = shown;
    if (html !== drawnHtml) {
      // A redraw keeps the keyboard where it was.
      var focus = document.activeElement, attr = focus && el.contains(focus) && ['data-wtw-band', 'data-wtw-view', 'data-wtw-hours'].filter(function (a) { return focus.hasAttribute(a); })[0];
      var value = attr && focus.getAttribute(attr);
      el.innerHTML = drawnHtml = html;
      if (attr) el.querySelectorAll('[' + attr + ']').forEach(function (n) { if (n.getAttribute(attr) === value) n.focus({ preventScroll: true }); });
    }
    if (cutOff(el)) { state.tight = width; draw(); return; }
    mark();
  }
  function load() {
    var want = state.hours + ' ' + state.repo, query = [];
    if (state.hours) query.push('hours=' + state.hours);
    if (state.repo) query.push('repo=' + encodeURIComponent(state.repo));
    state.at = Date.now();
    return fetch(API + (query.length ? '?' + query.join('&') : '')).then(function (r) {
      if (r.status === 400 && state.hours) { state.hours = 0; keep(); return load(); } // the window is no longer on offer
      if (!r.ok) throw new Error('HTTP ' + r.status);
      return r.json().then(function (dto) {
        if (want !== state.hours + ' ' + state.repo) return; // a newer choice is on its way
        state.dto = dto; state.failed = false;
        if (state.pinned && !findBand(dto, state.pinned)) state.pinned = '';
        draw();
      });
    }).catch(function () { state.failed = true; draw(); });
  }
  function exportNow() {
    var cs = getComputedStyle(card());
    var svg = exportSvg(state.dto, state.view, function (name) { return cs.getPropertyValue(TOKENS[name]).trim() || 'currentColor'; }, cs.fontFamily);
    var url = URL.createObjectURL(new Blob([svg], { type: 'image/svg+xml' })), a = document.createElement('a');
    a.href = url;
    a.download = 'where-the-work-went-' + state.view + '-' + state.dto.hours + 'h.svg';
    document.body.appendChild(a); a.click(); a.remove();
    setTimeout(function () { URL.revokeObjectURL(url); }, 0);
  }
  function bandOf(e) { var g = e.target.closest && e.target.closest('[data-wtw-band]'); return g ? g.getAttribute('data-wtw-band') : ''; }
  function pin(id) { state.pinned = state.pinned === id ? '' : id; state.shown = id; mark(); }
  function mount(repo) {
    var el = card();
    state.repo = repo || '';
    el.addEventListener('click', function (e) {
      var t = e.target.closest('button'), id = bandOf(e);
      if (id) pin(id);
      else if (!t) return;
      else if (t.hasAttribute('data-wtw-unpin')) { state.pinned = ''; mark(); }
      else if (t.hasAttribute('data-wtw-export')) exportNow();
      else if (t.hasAttribute('data-wtw-view')) { state.view = t.getAttribute('data-wtw-view'); state.pinned = state.shown = ''; keep(); draw(); }
      else if (t.hasAttribute('data-wtw-hours')) { state.hours = Number(t.getAttribute('data-wtw-hours')); state.pinned = state.shown = ''; keep(); load(); }
    });
    el.addEventListener('keydown', function (e) {
      // An SVG group is not a button, so the keys are given to it.
      if ((e.key === 'Enter' || e.key === ' ') && e.target.matches('g[data-wtw-band]')) { e.preventDefault(); pin(bandOf(e)); }
      else if (e.key === 'Escape' && state.pinned) { state.pinned = ''; mark(); }
    });
    ['pointerover', 'focusin'].forEach(function (type) {
      el.addEventListener(type, function (e) { var id = bandOf(e); if (id && id !== state.shown) { state.shown = id; mark(); } });
    });
    el.addEventListener('toggle', function (e) { if (e.target.matches('.wtw-data')) { state.table = e.target.open; drawnHtml = ''; } }, true);
    if (typeof ResizeObserver !== 'undefined') new ResizeObserver(function () { if (contentWidth(el) !== state.width) requestAnimationFrame(draw); }).observe(el);
    return load();
  }
  api.mount = mount;
  // Every refresh of the section passes through here.
  api.update = function (repo) {
    if ((repo || '') !== state.repo) { state.repo = repo || ''; state.pinned = state.shown = ''; return load(); }
    return Date.now() - state.at >= REFRESH_MS ? load() : Promise.resolve();
  };
  root.HiveWorkFlow = api;
})(typeof window !== 'undefined' ? window : globalThis);
