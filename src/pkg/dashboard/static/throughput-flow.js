// Throughput flow diagram (hivecommons/hive#28087) — the chart asset the
// Throughput section loads when it first comes into view.
//
// An income-statement view of one cohort — every issue opened in the chosen
// window — with two readings of the same numbers:
//
//   - "Where the work went": one band per source on the left (people,
//     agents, other automation — the rollup's author kind, no second
//     classifier), the cohort total in the middle, and on the right one
//     band per outcome: merged, closed without a merge, still open.
//   - "By stage": the same items through Open, Claimed, PR in progress,
//     CI, Review, Merge queue, Merged and Closed, with what stopped or
//     waits at each stage leaving there (waiting on a person, held,
//     moving, not on the board).
//
// No charting library: the diagram is hand-drawn SVG styled only by the
// --chart-* tokens, so every skin retints it in light and dark. Below the
// picture sit a ranked bar list (the narrow-width fallback, swapped in by
// a media query) and a "Show data" table carrying the same numbers. The
// exported PNG carries counts and category names only.
//
// Everything here is self-contained (tpf* names, no other script's
// globals beyond window.getPRThroughputRepo, guarded) so the node harness
// can load this file alone.
(function () {
  'use strict';

  var TPF_HOURS_KEY = 'tpf-hours';
  var TPF_VIEW_KEY = 'tpf-view';
  var TPF_WINDOWS = [[24, '24h'], [168, '7d'], [720, '30d']];
  var TPF_VIEWS = [['outcome', 'Where the work went'], ['stage', 'By stage']];

  var TPF_COLORS = {
    human: 'var(--chart-3)', agent: 'var(--chart-1)', bot: 'var(--chart-6)', unknown: 'var(--chart-8)',
    merged: 'var(--chart-2)', closed: 'var(--chart-7)', open: 'var(--chart-5)',
    claimed: 'var(--chart-6)', pr: 'var(--chart-3)', ci: 'var(--chart-5)',
    review: 'var(--chart-4)', merge_queue: 'var(--chart-1)',
    waiting_person: 'var(--chart-7)', held: 'var(--chart-5)', moving: 'var(--chart-3)',
    off_board: 'var(--chart-8)', total: 'var(--chart-8)'
  };

  var tpfState = { hours: 24, view: 'outcome' };
  var tpfLast = null;
  var tpfLastJson = '';
  var tpfSeq = 0;

  function tpfEsc(v) {
    return String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
  }
  function tpfNum(v) { var n = Number(v); return isFinite(n) ? n : 0; }
  function tpfColor(key) { return TPF_COLORS[key] || 'var(--chart-8)'; }

  function tpfLoadState() {
    try {
      var h = parseInt(localStorage.getItem(TPF_HOURS_KEY), 10);
      if (TPF_WINDOWS.some(function (w) { return w[0] === h; })) tpfState.hours = h;
      var v = localStorage.getItem(TPF_VIEW_KEY);
      if (TPF_VIEWS.some(function (x) { return x[0] === v; })) tpfState.view = v;
    } catch (e) { /* private mode: defaults stand */ }
  }
  function tpfSaveState() {
    try {
      localStorage.setItem(TPF_HOURS_KEY, String(tpfState.hours));
      localStorage.setItem(TPF_VIEW_KEY, tpfState.view);
    } catch (e) { /* private mode: the choice lasts the page */ }
  }

  function tpfWindowLabel(hours) {
    for (var i = 0; i < TPF_WINDOWS.length; i++) if (TPF_WINDOWS[i][0] === hours) return TPF_WINDOWS[i][1];
    return hours + 'h';
  }

  // ── pure view models ─────────────────────────────────────────────────
  // tpfViewData shapes the DTO into the diagram's three columns. The
  // middle column is the cohort total in both views, so left total =
  // middle = sum of the right-hand bands is visible as the picture.
  function tpfViewData(dto, view) {
    dto = dto || {};
    var total = { key: 'total', label: 'issues opened', count: tpfNum(dto.cohort) };
    var left, middle, right, edgesL, edgesR, ribbonRight;
    if (view === 'stage') {
      left = [total];
      middle = (dto.stage && dto.stage.stages) || [];
      right = (dto.stage && dto.stage.fates) || [];
      edgesL = middle.map(function (b) { return { from: 'total', to: b.key, count: tpfNum(b.count) }; });
      edgesR = (dto.stage && dto.stage.edges) || [];
      ribbonRight = false;
    } else {
      left = (dto.outcome && dto.outcome.sources) || [];
      middle = [total];
      right = (dto.outcome && dto.outcome.outcomes) || [];
      edgesL = left.map(function (b) { return { from: b.key, to: 'total', count: tpfNum(b.count) }; });
      edgesR = right.map(function (b) { return { from: 'total', to: b.key, count: tpfNum(b.count) }; });
      ribbonRight = true;
    }
    return { left: left, middle: middle, right: right, edgesL: edgesL, edgesR: edgesR, ribbonRight: ribbonRight };
  }

  // tpfSankeySvg draws the three columns as stacked bands with bezier
  // ribbons between them. Band height is proportional to count (a band
  // with items is never thinner than 2px, so a small category stays
  // visible); a ribbon takes its origin band's colour, except the
  // total→outcome ribbons, which take the outcome's colour so "where the
  // work went" reads at a glance.
  function tpfSankeySvg(dto, view, width, height) {
    var d = tpfViewData(dto, view);
    var w = width || 760, h = height || 300;
    var labelW = 148, bandW = 14, gap = 7, padTop = 26, padBottom = 8;
    var colX = [labelW, Math.round(w / 2) - 7, w - labelW - bandW];
    var maxTotal = Math.max(
      d.left.reduce(function (a, b) { return a + tpfNum(b.count); }, 0),
      d.middle.reduce(function (a, b) { return a + tpfNum(b.count); }, 0),
      d.right.reduce(function (a, b) { return a + tpfNum(b.count); }, 0)
    );
    if (maxTotal <= 0) return '';
    var plotH = h - padTop - padBottom;

    // Layout: y offsets and heights per column, and per-band ribbon slots.
    function layout(bands) {
      var sum = bands.reduce(function (a, b) { return a + tpfNum(b.count); }, 0);
      var px = sum > 0 ? plotH / sum : 0;
      var y = padTop, out = [];
      bands.forEach(function (b) {
        var bh = tpfNum(b.count) * px;
        if (tpfNum(b.count) > 0 && bh < 2) bh = 2;
        out.push({ band: b, y: y, h: bh, inCur: 0, outCur: 0 });
        y += bh + gap;
      });
      return out;
    }
    function find(slots, key) {
      for (var i = 0; i < slots.length; i++) if (slots[i].band.key === key) return slots[i];
      return null;
    }
    var cols = [layout(d.left), layout(d.middle), layout(d.right)];

    var out = '';
    function tpfBandLabel(slots, key) {
      var s = find(slots, key);
      return s ? s.band.label : key;
    }
    function ribbons(edges, fromCol, toCol, x1, x2, colorFromRight) {
      (edges || []).forEach(function (e) {
        var n = tpfNum(e.count);
        if (n <= 0) return;
        var a = find(cols[fromCol], e.from), b = find(cols[toCol], e.to);
        if (!a || !b) return;
        // The ribbon is clipped to the bands it joins: a band with the
        // 2px minimum height keeps its ribbons inside that minimum.
        var h1 = Math.max(0, Math.min(n * (plotH / maxTotal), a.h - a.outCur));
        var h2 = Math.max(0, Math.min(n * (plotH / maxTotal), b.h - b.inCur));
        if (h1 <= 0 || h2 <= 0) return;
        var y1 = a.y + a.outCur, y2 = b.y + b.inCur;
        a.outCur += h1; b.inCur += h2;
        var xm = (x1 + x2) / 2;
        var color = colorFromRight ? tpfColor(e.to) : tpfColor(e.from);
        out += '<path class="tpf-ribbon" fill="' + color + '" d="M' + x1 + ',' + y1.toFixed(1) +
          ' C' + xm + ',' + y1.toFixed(1) + ' ' + xm + ',' + y2.toFixed(1) + ' ' + x2 + ',' + y2.toFixed(1) +
          ' L' + x2 + ',' + (y2 + h2).toFixed(1) +
          ' C' + xm + ',' + (y2 + h2).toFixed(1) + ' ' + xm + ',' + (y1 + h1).toFixed(1) + ' ' + x1 + ',' + (y1 + h1).toFixed(1) +
          ' Z"><title>' + tpfEsc(tpfBandLabel(cols[fromCol], e.from) + ' → ' + tpfBandLabel(cols[toCol], e.to) + ': ' + n) + '</title></path>';
      });
    }

    ribbons(d.edgesL, 0, 1, colX[0] + bandW, colX[1], false);
    ribbons(d.edgesR, 1, 2, colX[1] + bandW, colX[2], d.ribbonRight);

    // Bands and their labels. The middle column's single band is labelled
    // above it; outer columns carry label and count beside the band.
    function bandRect(slot, x) {
      if (tpfNum(slot.band.count) <= 0 && slot.h <= 0) return '';
      var y = slot.y, bh = Math.max(slot.h, tpfNum(slot.band.count) > 0 ? 2 : 0);
      return '<rect class="tpf-band" fill="' + tpfColor(slot.band.key) + '" x="' + x + '" y="' + y.toFixed(1) +
        '" width="' + bandW + '" height="' + bh.toFixed(1) + '"><title>' + tpfEsc(slot.band.label + ': ' + tpfNum(slot.band.count)) + '</title></rect>';
    }
    function sideLabels(slots, x, anchor) {
      var out2 = '';
      slots.forEach(function (s) {
        if (tpfNum(s.band.count) <= 0) return;
        var y = (s.y + Math.max(s.h, 2) / 2 + 3).toFixed(1);
        out2 += '<text class="tpf-band-label" x="' + x + '" y="' + y + '" text-anchor="' + anchor + '">' +
          tpfEsc(s.band.label) + '</text>' +
          '<text class="tpf-band-count" x="' + x + '" y="' + (Number(y) + 11) + '" text-anchor="' + anchor + '">' + tpfNum(s.band.count) + '</text>';
      });
      return out2;
    }
    var body = sideLabels(cols[0], colX[0] - 8, 'end') + sideLabels(cols[2], colX[2] + bandW + 8, 'start');
    cols[0].forEach(function (s) { body += bandRect(s, colX[0]); });
    cols[2].forEach(function (s) { body += bandRect(s, colX[2]); });
    // The middle column's labels sit just left of its bands, haloed by the
    // card background so they stay readable over the ribbons they name.
    cols[1].forEach(function (s) {
      body += bandRect(s, colX[1]);
      if (tpfNum(s.band.count) > 0) {
        body += '<text class="tpf-band-label tpf-middle-label" x="' + (colX[1] - 6) + '" y="' + (s.y + Math.max(s.h, 2) / 2 + 3).toFixed(1) +
          '" text-anchor="end">' + tpfEsc(s.band.label) + ' · ' + tpfNum(s.band.count) + '</text>';
      }
    });

    var aria = tpfAria(dto, view);
    return '<svg class="tpf-svg" viewBox="0 0 ' + w + ' ' + h + '" width="100%" height="' + h + '" role="img" aria-label="' + tpfEsc(aria) + '" preserveAspectRatio="xMidYMid meet">' + out + body + '</svg>';
  }

  function tpfAria(dto, view) {
    var d = tpfViewData(dto, view);
    var total = tpfNum((dto || {}).cohort);
    var parts = d.right.map(function (b) { return b.label + ' ' + tpfNum(b.count); });
    return 'Flow of ' + total + ' issues opened in the last ' + tpfWindowLabel(tpfState.hours) + ': ' + parts.join(', ') + '.';
  }

  // tpfBarsSvg is the narrow-width fallback: the right-hand column as a
  // ranked bar list, one row per band, same numbers as the diagram.
  function tpfBarsSvg(dto, view) {
    var d = tpfViewData(dto, view);
    var rows = d.right.filter(function (b) { return tpfNum(b.count) > 0; })
      .sort(function (a, b) { return tpfNum(b.count) - tpfNum(a.count); });
    if (!rows.length) return '';
    var w = 320, rowH = 22, labelW = 118, countW = 34;
    var h = rows.length * rowH + 2;
    var max = rows.reduce(function (a, b) { return Math.max(a, tpfNum(b.count)); }, 0);
    var body = '';
    rows.forEach(function (b, i) {
      var y = i * rowH + 1;
      var bw = max > 0 ? (tpfNum(b.count) / max) * (w - labelW - countW - 8) : 0;
      body += '<text class="tpf-band-label" x="0" y="' + (y + rowH / 2 + 3) + '">' + tpfEsc(b.label) + '</text>' +
        '<rect class="tpf-band" fill="' + tpfColor(b.key) + '" x="' + labelW + '" y="' + y + '" width="' + Math.max(bw, 2).toFixed(1) + '" height="' + (rowH - 5) + '"><title>' + tpfEsc(b.label + ': ' + tpfNum(b.count)) + '</title></rect>' +
        '<text class="tpf-band-count" x="' + (w - countW) + '" y="' + (y + rowH / 2 + 3) + '" text-anchor="end">' + tpfNum(b.count) + '</text>';
    });
    return '<svg class="tpf-bars-svg" viewBox="0 0 ' + w + ' ' + h + '" width="100%" height="' + h + '" role="img" aria-label="' + tpfEsc(tpfAria(dto, view)) + '">' + body + '</svg>';
  }

  // tpfTableHtml is the "Show data" table: the cross-tab of the diagram's
  // ribbons, so the numbers are reachable without the picture. Rows are
  // the left-hand bands (or stages), columns the right-hand ones.
  function tpfTableHtml(dto, view) {
    var d = tpfViewData(dto, view);
    var rowsBands = view === 'stage' ? d.middle : d.left;
    var colBands = d.right;
    var edges = view === 'stage' ? d.edgesR : (dto.outcome && dto.outcome.edges) || [];
    var cell = {};
    (edges || []).forEach(function (e) { cell[e.from + '>' + e.to] = tpfNum(e.count); });
    var head = '<tr><th scope="col">' + tpfEsc(view === 'stage' ? 'Stage' : 'Source') + '</th>' +
      colBands.map(function (c) { return '<th scope="col">' + tpfEsc(c.label) + '</th>'; }).join('') +
      '<th scope="col">Total</th></tr>';
    var body = rowsBands.map(function (r) {
      var sum = 0;
      var cells = colBands.map(function (c) {
        var n = tpfNum(cell[r.key + '>' + c.key]);
        sum += n;
        return '<td>' + n + '</td>';
      }).join('');
      return '<tr><th scope="row">' + tpfEsc(r.label) + '</th>' + cells + '<td>' + tpfNum(r.count) + '</td></tr>';
    }).join('');
    var totals = '<tr><th scope="row">Total</th>' + colBands.map(function (c) { return '<td>' + tpfNum(c.count) + '</td>'; }).join('') + '<td>' + tpfNum((dto || {}).cohort) + '</td></tr>';
    return '<details class="tpf-data"><summary>Show data</summary><table class="tpf-table"><thead>' + head + '</thead><tbody>' + body + totals + '</tbody></table></details>';
  }

  function tpfControlsHtml() {
    var pills = TPF_WINDOWS.map(function (win) {
      return '<button type="button" class="' + (tpfState.hours === win[0] ? 'active' : '') + '" data-action="setThroughputFlowHours" data-arg0="' + win[0] + '" data-stop="1" title="Issues opened in the last ' + win[1] + '">' + win[1] + '</button>';
    }).join('');
    var views = TPF_VIEWS.map(function (v) {
      return '<button type="button" class="' + (tpfState.view === v[0] ? 'active' : '') + '" data-action="setThroughputFlowView" data-arg0="' + v[0] + '" data-stop="1" title="' + tpfEsc(v[1]) + '">' + tpfEsc(v[1]) + '</button>';
    }).join('');
    return '<div class="tpf-controls"><div class="gov-pr-models-toggle window-pills-toolbar" data-stop="1">' + views + '</div>' +
      '<div class="gov-pr-models-toggle window-pills-toolbar" data-stop="1">' + pills + '</div>' +
      '<button type="button" class="hv-btn btn-secondary btn-sm" data-action="exportThroughputFlowPNG" data-stop="1" title="Download the diagram as a PNG image (counts and category names only)">PNG</button></div>';
  }

  // tpfCardHtml is the card's whole inner HTML, pure in (dto, state).
  function tpfCardHtml(dto) {
    dto = dto || {};
    var coverage = dto.coverage || {};
    var head = '<div class="tpf-head"><strong>Where the work came from, where it went</strong>' + tpfControlsHtml() + '</div>';
    var caption = '<div class="tpf-caption">Issues opened in the last ' + tpfEsc(tpfWindowLabel(tpfState.hours)) +
      (dto.repo ? ' in ' + tpfEsc(dto.repo) : '') + ', traced to where they are now.' +
      ' Left total = middle = the sum of the right-hand bands.</div>';
    var covLine = coverage.note
      ? '<div class="tpf-coverage' + (coverage.complete ? '' : ' tpf-coverage-partial') + '" role="note">' + tpfEsc(coverage.note) + '</div>'
      : '';
    if (tpfNum(dto.cohort) <= 0) {
      return head + caption + covLine + '<div class="tpf-empty">No issues were opened in this window.</div>';
    }
    var svg = tpfSankeySvg(dto, tpfState.view, 760, 300);
    var bars = tpfBarsSvg(dto, tpfState.view);
    return head + caption + covLine +
      '<div class="tpf-diagram">' + svg + '</div>' +
      '<div class="tpf-bars">' + bars + '</div>' +
      tpfTableHtml(dto, tpfState.view);
  }

  // ── export ───────────────────────────────────────────────────────────
  // tpfExportSvg builds a standalone SVG string for the PNG export: the
  // same bands and ribbons with colours resolved from the live --chart-*
  // tokens, carrying counts and category names only — no URLs, windows or
  // other text. Text uses a generic sans-serif so no page font is needed.
  function tpfExportSvg(dto, view) {
    var d = tpfViewData(dto, view);
    var resolved = {};
    Object.keys(TPF_COLORS).forEach(function (k) {
      var m = /^var\(--(chart-\d)\)$/.exec(TPF_COLORS[k]);
      resolved[k] = m ? tpfToken('--' + m[1]) : TPF_COLORS[k];
    });
    var w = 760, h = 300, labelW = 148, bandW = 14, gap = 7, padTop = 26, padBottom = 8;
    var colX = [labelW, Math.round(w / 2) - 7, w - labelW - bandW];
    var maxTotal = Math.max(
      d.left.reduce(function (a, b) { return a + tpfNum(b.count); }, 0),
      d.middle.reduce(function (a, b) { return a + tpfNum(b.count); }, 0),
      d.right.reduce(function (a, b) { return a + tpfNum(b.count); }, 0)
    );
    if (maxTotal <= 0) return '';
    var plotH = h - padTop - padBottom;
    function layout(bands) {
      var sum = bands.reduce(function (a, b) { return a + tpfNum(b.count); }, 0);
      var px = sum > 0 ? plotH / sum : 0;
      var y = padTop, out = [];
      bands.forEach(function (b) {
        var bh = tpfNum(b.count) * px;
        if (tpfNum(b.count) > 0 && bh < 2) bh = 2;
        out.push({ band: b, y: y, h: bh, inCur: 0, outCur: 0 });
        y += bh + gap;
      });
      return out;
    }
    function find(slots, key) {
      for (var i = 0; i < slots.length; i++) if (slots[i].band.key === key) return slots[i];
      return null;
    }
    var cols = [layout(d.left), layout(d.middle), layout(d.right)];
    var body = '';
    function ribbons(edges, fromCol, toCol, x1, x2, colorFromRight) {
      (edges || []).forEach(function (e) {
        var n = tpfNum(e.count);
        if (n <= 0) return;
        var a = find(cols[fromCol], e.from), b = find(cols[toCol], e.to);
        if (!a || !b) return;
        var h1 = Math.max(0, Math.min(n * (plotH / maxTotal), a.h - a.outCur));
        var h2 = Math.max(0, Math.min(n * (plotH / maxTotal), b.h - b.inCur));
        if (h1 <= 0 || h2 <= 0) return;
        var y1 = a.y + a.outCur, y2 = b.y + b.inCur;
        a.outCur += h1; b.inCur += h2;
        var xm = (x1 + x2) / 2;
        var color = colorFromRight ? (resolved[e.to] || '#999') : (resolved[e.from] || '#999');
        body += '<path fill="' + color + '" fill-opacity="0.45" d="M' + x1 + ',' + y1.toFixed(1) +
          ' C' + xm + ',' + y1.toFixed(1) + ' ' + xm + ',' + y2.toFixed(1) + ' ' + x2 + ',' + y2.toFixed(1) +
          ' L' + x2 + ',' + (y2 + h2).toFixed(1) +
          ' C' + xm + ',' + (y2 + h2).toFixed(1) + ' ' + xm + ',' + (y1 + h1).toFixed(1) + ' ' + x1 + ',' + (y1 + h1).toFixed(1) + ' Z"/>';
      });
    }
    ribbons(d.edgesL, 0, 1, colX[0] + bandW, colX[1], false);
    ribbons(d.edgesR, 1, 2, colX[1] + bandW, colX[2], d.ribbonRight);
    function bandRect(slot, x) {
      if (tpfNum(slot.band.count) <= 0) return '';
      return '<rect fill="' + (resolved[slot.band.key] || '#999') + '" x="' + x + '" y="' + slot.y.toFixed(1) +
        '" width="' + bandW + '" height="' + Math.max(slot.h, 2).toFixed(1) + '"/>';
    }
    function sideLabels(slots, x, anchor) {
      var out = '';
      slots.forEach(function (s) {
        if (tpfNum(s.band.count) <= 0) return;
        var y = (s.y + Math.max(s.h, 2) / 2 + 3).toFixed(1);
        out += '<text fill="#555" font-family="sans-serif" font-size="10" x="' + x + '" y="' + y + '" text-anchor="' + anchor + '">' + tpfEsc(s.band.label) + '</text>' +
          '<text fill="#111" font-family="sans-serif" font-size="11" font-weight="600" x="' + x + '" y="' + (Number(y) + 12) + '" text-anchor="' + anchor + '">' + tpfNum(s.band.count) + '</text>';
      });
      return out;
    }
    body = sideLabels(cols[0], colX[0] - 8, 'end') + sideLabels(cols[2], colX[2] + bandW + 8, 'start') + body;
    cols[0].forEach(function (s) { body += bandRect(s, colX[0]); });
    cols[2].forEach(function (s) { body += bandRect(s, colX[2]); });
    cols[1].forEach(function (s) {
      body += bandRect(s, colX[1]);
      if (tpfNum(s.band.count) > 0) {
        body += '<text fill="#111" stroke="#fff" stroke-width="3" paint-order="stroke" font-family="sans-serif" font-size="10" font-weight="600" x="' + (colX[1] - 6) + '" y="' + (s.y + Math.max(s.h, 2) / 2 + 3).toFixed(1) + '" text-anchor="end">' + tpfEsc(s.band.label) + ' · ' + tpfNum(s.band.count) + '</text>';
      }
    });
    return '<svg xmlns="http://www.w3.org/2000/svg" width="' + w + '" height="' + h + '" viewBox="0 0 ' + w + ' ' + h + '">' + body + '</svg>';
  }

  function tpfToken(name) {
    try {
      var v = getComputedStyle(document.documentElement).getPropertyValue(name);
      return v ? String(v).trim() : '';
    } catch (e) { return ''; }
  }

  // exportThroughputFlowPNG rasterises the export SVG and downloads it.
  // The image data never leaves the page: SVG string → blob → canvas →
  // PNG data URL → anchor click.
  function exportThroughputFlowPNG() {
    if (!tpfLast) return;
    var svg = tpfExportSvg(tpfLast, tpfState.view);
    if (!svg) return;
    var blob = new Blob([svg], { type: 'image/svg+xml;charset=utf-8' });
    var url = URL.createObjectURL(blob);
    var img = new Image();
    img.onload = function () {
      URL.revokeObjectURL(url);
      var canvas = document.createElement('canvas');
      canvas.width = img.width * 2 || 1520;
      canvas.height = img.height * 2 || 600;
      var ctx = canvas.getContext('2d');
      ctx.fillStyle = '#fff';
      ctx.fillRect(0, 0, canvas.width, canvas.height);
      ctx.drawImage(img, 0, 0, canvas.width, canvas.height);
      var a = document.createElement('a');
      a.download = 'throughput-flow-' + tpfWindowLabel(tpfState.hours) + '.png';
      a.href = canvas.toDataURL('image/png');
      document.body.appendChild(a);
      a.click();
      a.remove();
    };
    img.onerror = function () { URL.revokeObjectURL(url); };
    img.src = url;
  }

  // ── impure: fetch and render ─────────────────────────────────────────
  function tpfRender(dto) {
    var card = document.getElementById('throughput-flow-card');
    if (!card) return;
    tpfLast = dto;
    card.innerHTML = tpfCardHtml(dto);
  }

  function tpfFetch() {
    var seq = ++tpfSeq;
    var repo = '';
    try { if (typeof window.getPRThroughputRepo === 'function') repo = String(window.getPRThroughputRepo() || '').trim(); } catch (e) { /* repo follows the section when available */ }
    var url = '/api/throughput-flow?hours=' + encodeURIComponent(tpfState.hours) + (repo ? '&repo=' + encodeURIComponent(repo) : '');
    fetch(url).then(function (r) { return r.ok ? r.json() : null; }).then(function (dto) {
      if (seq !== tpfSeq || !dto) return;
      var json = JSON.stringify(dto);
      if (json === tpfLastJson) return; // nothing moved; keep the DOM as is
      tpfLastJson = json;
      tpfRender(dto);
    }).catch(function () { /* transient — leave the last render in place */ });
  }

  function setThroughputFlowHours(hours) {
    var h = Number(hours);
    if (!TPF_WINDOWS.some(function (w) { return w[0] === h; })) h = 24;
    tpfState.hours = h;
    tpfSaveState();
    tpfFetch();
  }
  function setThroughputFlowView(view) {
    tpfState.view = TPF_VIEWS.some(function (v) { return v[0] === String(view); }) ? String(view) : 'outcome';
    tpfSaveState();
    if (tpfLast) tpfRender(tpfLast);
  }

  // renderThroughputFlow is the loader's entry point: the asset has just
  // arrived, so paint at once. refreshThroughputFlow is what the section's
  // own re-render calls (a new window or repo selection on the main card),
  // so the two cards never disagree.
  function renderThroughputFlow() {
    tpfLoadState();
    tpfFetch();
  }
  function refreshThroughputFlow() { tpfFetch(); }

  window.renderThroughputFlow = renderThroughputFlow;
  window.refreshThroughputFlow = refreshThroughputFlow;
  window.setThroughputFlowHours = setThroughputFlowHours;
  window.setThroughputFlowView = setThroughputFlowView;
  window.exportThroughputFlowPNG = exportThroughputFlowPNG;
  // Pure helpers exposed for the node harness; each takes the view the
  // card would draw when the argument is omitted.
  window.throughputFlowViewData = function (dto, view) { return tpfViewData(dto, view || tpfState.view); };
  window.throughputFlowCardHtml = tpfCardHtml;
  window.throughputFlowSankeySvg = function (dto, view, w, h) { return tpfSankeySvg(dto, view || tpfState.view, w, h); };
  window.throughputFlowBarsSvg = function (dto, view) { return tpfBarsSvg(dto, view || tpfState.view); };
  window.throughputFlowTableHtml = function (dto, view) { return tpfTableHtml(dto, view || tpfState.view); };
  window.throughputFlowExportSvg = function (dto, view) { return tpfExportSvg(dto, view || tpfState.view); };
})();
