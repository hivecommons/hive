// The flow charts under "Where the work went" in the Throughput section
// (hivecommons/hive#28355). Loaded by work-flow.js, whose filters they follow
// and whose colours and shapes they use. It draws any chart of the shape GET
// /api/flow-charts answers with (FlowChart in flow_chart.go): columns of bands,
// and paths through them. It knows nothing about what a chart counts.
(function (root) {
  'use strict';

  var kit = typeof module !== 'undefined' && module.exports ? require('./work-flow.js').kit : root.HiveWorkFlow.kit;
  var esc = kit.esc, r2 = kit.r2, share = kit.share;
  var API = '/api/flow-charts';
  var BOX_ID = 'flow-charts';
  var STORE_KEY = 'hive.flowCharts';
  var KEPT_MAX_MS = 7 * 86400000; // older than this it says nothing about today
  var RETRY_MS = 15000;
  var REFRESH_MS = 60000;
  var CHART_PX = 280;        // height of the whole total
  var NODE_PX = 8;
  var ROW_PX = 20;           // the least height a named band takes
  var GAP_PX = 6;
  var SIDE_PX = 230;         // room for the names left and right
  var LABEL_PX = 8;
  var HEAD_PX = 28;
  var FOOT_PX = 10;
  var EXAMPLE_PATHS = 4;
  var NAME_CHARS = 30;       // a longer name is cut in the drawing, not in the box above it

  function number(v) { return String(r2(v)); }
  function short(name) { return name.length > NAME_CHARS ? name.slice(0, NAME_CHARS - 1) + '\u2026' : name; }
  function units(chart, n) { return number(n) + ' ' + (n === 1 ? chart.unit : chart.units); }

  // Pure: the sizes that follow from the paths. through is the band followed,
  // '' for none: then every size also has the part that passes through it.
  function measure(chart, through) {
    var size = {}, part = {}, links = {}, total = 0, followed = 0;
    (chart.paths || []).forEach(function (p) {
      var on = !!through && p.nodes.indexOf(through) >= 0;
      total += p.value;
      if (on) followed += p.value;
      p.nodes.forEach(function (id, i) {
        size[id] = (size[id] || 0) + p.value;
        if (on) part[id] = (part[id] || 0) + p.value;
        if (!i) return;
        var key = p.nodes[i - 1] + '\u0000' + id, link = links[key] = links[key] || { from: p.nodes[i - 1], to: id, value: 0, part: 0 };
        link.value += p.value;
        if (on) link.part += p.value;
      });
    });
    return { total: total, followed: followed, size: size, part: part, links: Object.keys(links).map(function (k) { return links[k]; }) };
  }
  function nodesOf(chart, column, m) { return (chart.nodes || []).filter(function (n) { return n.column === column && m.size[n.id] > 0; }); }
  function nodeOf(chart, id) { return (chart.nodes || []).filter(function (n) { return n.id === id; })[0] || null; }

  // Pure: the drawing at a width.
  function chartSvg(chart, width, through) {
    var m = measure(chart, through), columns = chart.columns.length, scale = CHART_PX / m.total, at = {}, height = 0;
    var step = (width - 2 * SIDE_PX - NODE_PX) / Math.max(1, columns - 1);
    var rows = chart.columns.map(function (_, c) {
      var y = 0, col = nodesOf(chart, c, m).map(function (n) {
        var h = m.size[n.id] * scale, slot = Math.max(h, ROW_PX), row = { node: n, h: h, y: y + (slot - h) / 2, mid: y + slot / 2, tile: slot + GAP_PX };
        y += slot + GAP_PX;
        return row;
      });
      height = Math.max(height, y - GAP_PX);
      return { rows: col, height: y - GAP_PX };
    });
    rows.forEach(function (col, c) {
      col.rows.forEach(function (row) {
        var top = HEAD_PX + (height - col.height) / 2;
        at[row.node.id] = { x: SIDE_PX + step * c, y: top + row.y, mid: top + row.mid, h: row.h, tile: row.tile, node: row.node, column: c, out: 0, into: 0 };
      });
    });
    var by = function (key) { return function (a, b) { return at[a[key]].column - at[b[key]].column || at[a[key]].y - at[b[key]].y; }; };
    // Ribbons leave a band in the order of where they go and arrive in the
    // order of where they come from, so they cross as little as they can.
    m.links.sort(by('to')).forEach(function (l) { l.y0 = at[l.from].y + at[l.from].out; at[l.from].out += l.value * scale; });
    m.links.sort(by('from')).forEach(function (l) { l.y1 = at[l.to].y + at[l.to].into; at[l.to].into += l.value * scale; });
    var svg = m.links.map(function (l) {
      var a = at[l.from], b = at[l.to], color = kit.color(b.node.tone), d = function (v) { return kit.ribbon(a.x + NODE_PX, l.y0, b.x, l.y1, v * scale); };
      return '<path d="' + d(l.value) + '" fill="' + color + '" fill-opacity="' + (through ? '0.12' : '0.32') + '"/>' + (l.part ? '<path class="wtw-trace" d="' + d(l.part) + '" fill="' + color + '" fill-opacity="0.6"/>' : '');
    }).join('');
    svg += chart.columns.map(function (name, c) {
      var last = c === columns - 1;
      return kit.text(SIDE_PX + step * c + (last || c ? 0 : NODE_PX), LABEL_PX + 4, c ? 'start' : 'end', kit.color('muted'), esc(name));
    }).join('');
    Object.keys(at).forEach(function (id) {
      var n = at[id], first = !n.column, part = through ? m.part[id] || 0 : m.size[id], dim = !!through && !part;
      var count = through && id !== through ? number(part) + ' of ' + number(m.size[id]) : number(m.size[id]);
      svg += '<g class="wtw-band' + (dim ? ' wtw-dim' : '') + '" data-flow-node="' + esc(id) + '" role="button" tabindex="0" aria-pressed="' + (id === through) + '" aria-label="' + esc(n.node.label + ': ' + units(chart, m.size[id]) + ', ' + share(m.size[id], m.total)) + '">' +
        '<rect class="wtw-hit" data-wtw-hit="' + r2(n.tile) + '" x="' + r2(first ? 0 : n.x) + '" y="' + r2(n.mid - n.tile / 2) + '" width="' + r2(first ? SIDE_PX + NODE_PX : Math.min(SIDE_PX, step || SIDE_PX)) + '" height="' + r2(n.tile) + '" fill="transparent"/>' +
        '<rect x="' + r2(n.x) + '" y="' + r2(n.y) + '" width="' + NODE_PX + '" height="' + r2(Math.max(n.h, 1)) + '" fill="' + kit.color(n.node.tone) + '"/>' +
        kit.text(first ? n.x - LABEL_PX : n.x + NODE_PX + LABEL_PX, n.mid + 4, first ? 'end' : 'start', kit.color('text'),
          first ? esc(short(n.node.label)) + '  <tspan font-weight="600">' + count + '</tspan>' : '<tspan font-weight="600">' + count + '</tspan>  ' + esc(short(n.node.label))) + '</g>';
    });
    var full = r2(HEAD_PX + height + FOOT_PX);
    return '<svg class="wtw-svg" width="' + width + '" height="' + full + '" viewBox="0 0 ' + width + ' ' + full + '" role="group" aria-label="' + esc(chart.headline) + '">' + svg + '</svg>';
  }

  // Pure: the same numbers as bars, for a card too narrow for the bands.
  function barsHtml(chart, through) {
    var m = measure(chart, through);
    return chart.columns.map(function (name, c) {
      return '<h4 class="wtw-list-title">' + esc(name) + '</h4><ol class="wtw-bars">' + nodesOf(chart, c, m).map(function (n) {
        var v = through ? m.part[n.id] || 0 : m.size[n.id], of = through ? m.followed : m.total;
        return '<li><button type="button" class="wtw-bar" data-flow-node="' + esc(n.id) + '" aria-pressed="' + (n.id === through) + '"><span class="wtw-bar-name">' + esc(n.label) + '</span><span class="wtw-bar-n"><b>' + number(v) + '</b> ' + esc(share(v, of)) + '</span>' +
          '<svg class="wtw-bar-fill" width="100%" height="6" aria-hidden="true"><rect width="' + r2(v / of * 100) + '%" height="6" rx="2" fill="' + kit.color(n.tone) + '"/></svg></button></li>';
      }).join('') + '</ol>';
    }).join('');
  }

  // Pure: "2302 of 3864 pull requests have a known model, 60%."
  function coverageText(chart) {
    return (chart.coverage || []).map(function (c) { return number(c.known) + ' of ' + (c.of ? number(c.total) + ' ' + c.of : units(chart, c.total)) + ' ' + c.what + ', ' + share(c.known, c.total) + '.'; }).join(' ');
  }
  // Pure: what a band counts, and how what passes through it spreads over the
  // other columns.
  function detailHtml(chart, id, pinned) {
    var n = nodeOf(chart, id), m = measure(chart, id);
    if (!n || !m.followed) return '<span class="wtw-hint">Point at a band to see what it counts. Click it to follow it through the chart.</span>';
    var spread = chart.columns.map(function (name, c) {
      if (c === n.column) return '';
      var parts = nodesOf(chart, c, m).filter(function (o) { return m.part[o.id]; }).sort(function (a, b) { return m.part[b.id] - m.part[a.id]; });
      if (!parts.length) return '';
      return '<li>' + esc(name) + ': ' + parts.slice(0, EXAMPLE_PATHS).map(function (o) { return esc(o.label) + ' ' + number(m.part[o.id]) + ' (' + esc(share(m.part[o.id], m.followed)) + ')'; }).join(', ') + (parts.length > EXAMPLE_PATHS ? ', ' + (parts.length - EXAMPLE_PATHS) + ' more' : '') + '</li>';
    }).join('');
    return '<div><b>' + esc(n.label) + '</b> \u00b7 ' + esc(units(chart, m.followed)) + ' \u00b7 ' + esc(share(m.followed, m.total)) + (pinned ? ' <button type="button" class="wtw-link" data-flow-let-go>Let go</button>' : '') + '</div>' +
      (n.definition ? '<div>' + esc(n.definition) + '</div>' : '') + '<ul class="wtw-flow-spread">' + spread + '</ul>';
  }
  // Pure: every path, for a reader who wants the numbers.
  function tableHtml(chart) {
    var m = measure(chart, '');
    return '<table class="wtw-table"><caption>' + esc(chart.headline) + '</caption><thead><tr>' + chart.columns.map(function (c) { return '<th scope="col">' + esc(c) + '</th>'; }).join('') + '<th scope="col">' + esc(chart.units) + '</th><th scope="col">Share</th></tr></thead><tbody>' +
      (chart.paths || []).map(function (p) {
        var cells = chart.columns.map(function (_, c) { var n = p.nodes.map(function (id) { return nodeOf(chart, id); }).filter(function (x) { return x && x.column === c; })[0]; return '<td>' + esc(n ? n.label : '\u2014') + '</td>'; });
        return '<tr>' + cells.join('') + '<td>' + number(p.value) + '</td><td>' + esc(share(p.value, m.total)) + '</td></tr>';
      }).join('') + '</tbody></table>';
  }
  // Pure: one card. opts: { width, through, open (the table), narrow }.
  function cardHtml(chart, opts) {
    var m = measure(chart, ''), through = m.size[opts.through] ? opts.through : '', cover = coverageText(chart);
    return '<div class="wtw-head"><h3 class="wtw-title">' + esc(chart.title) + '</h3></div><p class="wtw-summary">' + esc(chart.headline) + '</p>' +
      '<p class="wtw-caption">' + esc(chart.caption + (chart.fixed ? ' The filters above do not change this chart.' : '') + (cover ? ' ' + cover : '') + ' Source: ' + chart.source + (chart.as_of ? ' As of ' + kit.when(chart.as_of) + '.' : '')) + '</p>' +
      ((chart.notes || []).length ? '<ul class="wtw-limits">' + chart.notes.map(function (n) { return '<li>' + esc(n) + '</li>'; }).join('') + '</ul>' : '') +
      (m.total ? '<div class="wtw-detail" data-flow-detail>' + detailHtml(chart, through, !!through) + '</div>' + (opts.narrow ? barsHtml(chart, through) : chartSvg(chart, opts.width, through)) +
        '<details class="wtw-data"' + (opts.open ? ' open' : '') + '><summary>Show as a table</summary>' + tableHtml(chart) + '</details>' : '');
  }
  // Pure: the kept answer for a selection, or null.
  function kept(text, now, ask) {
    var k = null;
    try { k = JSON.parse(text || 'null'); } catch (e) { return null; }
    var age = k ? now - Number(k.at) : NaN;
    return age >= 0 && age <= KEPT_MAX_MS && k.ask === ask && k.dto && Array.isArray(k.dto.charts) ? k.dto : null;
  }

  var api = { measure: measure, chartSvg: chartSvg, barsHtml: barsHtml, coverageText: coverageText, detailHtml: detailHtml, tableHtml: tableHtml, cardHtml: cardHtml, kept: kept, CHART_PX: CHART_PX };
  if (typeof module !== 'undefined' && module.exports) { module.exports = api; return; }

  // ── The cards ─────────────────────────────────────────────────────────────
  var state = { ask: null, dto: null, at: 0, failed: false, through: {}, open: {}, extra: false, html: {} };
  function box() {
    var el = document.getElementById(BOX_ID), after = document.getElementById('work-flow-card');
    if (el || !after) return el;
    el = document.createElement('div');
    el.id = BOX_ID;
    after.parentNode.insertBefore(el, after.nextSibling);
    listen(el);
    if (typeof ResizeObserver !== 'undefined') new ResizeObserver(function () { requestAnimationFrame(draw); }).observe(el);
    return el;
  }
  function cardOf(el, id) {
    var card = el.querySelector('[data-flow-chart="' + id + '"]');
    if (!card) {
      card = document.createElement('div');
      card.className = 'prt-card advisory-subsection-card wtw-card';
      card.setAttribute('data-flow-chart', id);
      el.appendChild(card);
    }
    return card;
  }
  // Each card is redrawn in place, and only when something in it changed.
  function draw() {
    var el = box();
    if (!el) return;
    if (!state.dto) {
      put(cardOf(el, 'state'), 'state', '<p class="wtw-caption" role="status">' + (state.failed ? 'The hive has not sent the other flow charts yet. The page asks again by itself.' : 'Reading the other flow charts from the hive\u2019s records\u2026') + '</p>');
      return;
    }
    var note = el.querySelector('[data-flow-chart="state"]');
    if (note) { note.remove(); delete state.html.state; }
    state.dto.charts.forEach(function (chart) {
      var card = cardOf(el, chart.id), width = kit.contentWidth(card);
      if (width <= 0) return;
      put(card, chart.id, cardHtml(chart, { width: width, narrow: width < kit.NARROW_PX, through: state.through[chart.id] || '', open: !!state.open[chart.id] }));
    });
  }
  function put(card, id, html) {
    if (state.html[id] === html) return;
    state.html[id] = html;
    var focus = document.activeElement, node = focus && card.contains(focus) && focus.getAttribute('data-flow-node');
    card.innerHTML = html;
    if (node) card.querySelectorAll('[data-flow-node]').forEach(function (n) { if (n.getAttribute('data-flow-node') === node) n.focus({ preventScroll: true }); });
  }
  function chartAt(target) {
    var card = target.closest && target.closest('[data-flow-chart]'), id = card && card.getAttribute('data-flow-chart');
    return { card: card, id: id, chart: state.dto && state.dto.charts.filter(function (c) { return c.id === id; })[0], node: (target.closest && target.closest('[data-flow-node]') || { getAttribute: function () { return ''; } }).getAttribute('data-flow-node') };
  }
  function follow(id, node) { state.through[id] = state.through[id] === node ? '' : node; draw(); }
  function listen(el) {
    el.addEventListener('click', function (e) {
      var at = chartAt(e.target);
      if (at.node) follow(at.id, at.node);
      else if (e.target.closest('[data-flow-let-go]')) follow(at.id, '');
    });
    el.addEventListener('keydown', function (e) {
      var at = chartAt(e.target);
      if ((e.key === 'Enter' || e.key === ' ') && e.target.matches('g[data-flow-node]')) { e.preventDefault(); follow(at.id, at.node); }
      else if (e.key === 'Escape' && at.id && state.through[at.id]) follow(at.id, '');
    });
    ['pointerover', 'focusin'].forEach(function (type) {
      el.addEventListener(type, function (e) {
        var at = chartAt(e.target), detail = at.card && at.card.querySelector('[data-flow-detail]');
        if (at.node && at.chart && detail && !state.through[at.id]) detail.innerHTML = detailHtml(at.chart, at.node, false);
      });
    });
    el.addEventListener('toggle', function (e) {
      var at = chartAt(e.target);
      if (at.id && e.target.matches('.wtw-data')) { state.open[at.id] = e.target.open; delete state.html[at.id]; }
    }, true);
  }

  var retry = 0;
  function load() {
    var ask = state.ask;
    state.at = Date.now();
    clearTimeout(retry);
    return fetch(API + (ask ? '?' + ask : '')).then(function (r) { if (!r.ok) throw new Error('HTTP ' + r.status); return r.json(); }).then(function (dto) {
      if (ask !== state.ask) return; // a newer selection is on its way
      state.dto = dto; state.failed = false;
      try { localStorage.setItem(STORE_KEY, JSON.stringify({ at: Date.now(), ask: ask, dto: dto })); } catch (e) { /* not kept */ }
      draw();
    }).catch(function () {
      if (ask !== state.ask) return;
      state.failed = true;
      draw();
      retry = setTimeout(function () { if (!document.hidden) load(); else state.at = 0; }, RETRY_MS);
    });
  }
  // The filters of "Where the work went", as its request has them. What this
  // browser drew last for them stands, with its time, until the hive answers.
  api.update = function (ask) {
    if (ask === state.ask && Date.now() - state.at < REFRESH_MS) return Promise.resolve();
    if (ask !== state.ask) {
      state.ask = ask;
      var last = null;
      try { last = kept(localStorage.getItem(STORE_KEY), Date.now(), ask); } catch (e) { /* not allowed here */ }
      state.dto = last || state.dto;
      draw();
    }
    return load();
  };
  root.HiveFlowCharts = api;
})(typeof window !== 'undefined' ? window : globalThis);
