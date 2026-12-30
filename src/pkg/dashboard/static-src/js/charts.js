    // ── hiveChart: the dashboard's chart kinds (RFC #22969 S-12) ──
    // One renderer for the twelve chart kinds a skin may switch a widget to
    // (plus table, the data-table-only view the skin menu offers):
    // sparkline, line, area, bars, step, stacked-bar, bar, donut, treemap,
    // arc, number and heat-strip. Every chart is an SVG (number is an HTML
    // tile) styled only by .hc-* classes and the --chart-* tokens, carries
    // role="img" with an aria-label summary, and sits beside a "Show data"
    // table so the numbers are always reachable without the picture.
    //
    // The existing hand-tuned chart renderers (renderSparkline, prtTrendSvg,
    // costTrendHtml, …) stay the widgets' default renders; a skin that does
    // not override a widget's chart kind keeps today's output byte for byte.
    // js/widgets.js decides when hiveChart takes over (hiveChartSkin).
    //
    // Everything here is self-contained (hc* names, no other script's
    // globals) so the node harness can load charts.js alone.
    (function () {
      var HC_VERSION = 1;
      var HC_KINDS = ['sparkline', 'line', 'area', 'bars', 'step', 'stacked-bar', 'bar', 'donut', 'treemap', 'arc', 'number', 'heat-strip', 'table'];
      var HC_PALETTE_SIZE = 8;           // --chart-1 … --chart-8
      var HC_DONUT_MAX_SLICES = 6;       // RFC: ≤ 6 slices + Other
      var HC_DEFAULT_W = 160;
      var HC_DEFAULT_H = 48;
      var HC_MIN_H = 8;
      var HC_STROKE_MIN = 1;             // px floor for the stroke token
      var HC_BAR_GAP_RATIO = 0.2;        // share of a bar slot kept as gap
      var HC_ARC_SWEEP = Math.PI * 2;    // full circle for the arc gauge
      var HC_ARC_START = -Math.PI / 2;   // 12 o'clock
      var HC_NUMBER_DEFAULT_MAX = 1;     // avoid divide-by-zero on gauges

      function hcEsc(v) {
        return String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
      }
      function hcNum(v) {
        var n = Number(v);
        return isFinite(n) ? n : 0;
      }
      // Compact value formatter for aria summaries and the data table.
      function hcFmt(v) {
        var n = Number(v);
        if (!isFinite(n)) return '—';
        var a = Math.abs(n);
        if (a >= 1e9) return (n / 1e9).toFixed(1) + 'B';
        if (a >= 1e6) return (n / 1e6).toFixed(1) + 'M';
        if (a >= 1e3) return (n / 1e3).toFixed(1) + 'k';
        return Number.isInteger(n) ? String(n) : n.toFixed(2);
      }
      function hcColor(i) {
        return 'var(--chart-' + ((i % HC_PALETTE_SIZE) + 1) + ')';
      }
      // Data shapes: series kinds take {values:[…], times?:[…]} (a bare array
      // works too); stacked-bar takes {series:[{name, values}]}; bar, donut
      // and treemap take {slices:[{label, value}]}; arc and number take
      // {value, max?, label?}.
      function hcValues(data) {
        if (Array.isArray(data)) return data;
        if (data && Array.isArray(data.values)) return data.values;
        return [];
      }
      function hcTimes(data) {
        if (data && Array.isArray(data.times)) return data.times;
        return [];
      }
      function hcSeries(data) {
        if (data && Array.isArray(data.series)) {
          return data.series.map(function (s) {
            return { name: (s && s.name) || '', values: Array.isArray(s && s.values) ? s.values : [] };
          }).filter(function (s) { return s.values.length > 0; });
        }
        var values = hcValues(data);
        return values.length ? [{ name: '', values: values }] : [];
      }
      function hcSlices(data) {
        if (data && Array.isArray(data.slices)) {
          return data.slices.map(function (s) {
            return { label: String((s && s.label) || ''), value: Math.max(0, hcNum(s && s.value)) };
          });
        }
        return [];
      }
      function hcExtent(values) {
        var min = Infinity, max = -Infinity;
        for (var i = 0; i < values.length; i++) {
          var n = hcNum(values[i]);
          if (n < min) min = n;
          if (n > max) max = n;
        }
        if (!isFinite(min)) { min = 0; max = 0; }
        if (min === max) { min = Math.min(0, min); max = Math.max(1, max); }
        return { min: min, max: max };
      }
      function hcSummary(kind, n, ext, latest) {
        return kind + ' chart, ' + n + ' point' + (n === 1 ? '' : 's') +
          ', range ' + hcFmt(ext.min) + ' to ' + hcFmt(ext.max) +
          ', latest ' + hcFmt(latest);
      }
      function hcSliceSummary(kind, slices) {
        var total = 0;
        slices.forEach(function (s) { total += s.value; });
        var top = slices.slice(0, HC_DONUT_MAX_SLICES).map(function (s) {
          return s.label + ' ' + hcFmt(s.value);
        }).join(', ');
        return kind + ' chart, total ' + hcFmt(total) + ': ' + top;
      }
      // The "Show data" table: the same numbers the picture draws, one row
      // per point or slice, so a screen reader or a curious operator never
      // needs the SVG.
      function hcDataTable(head, rows) {
        if (!rows.length) return '';
        return '<details class="hc-data" data-keep=""><summary>Show data</summary><table>' +
          '<thead><tr>' + head.map(function (h) { return '<th scope="col">' + hcEsc(h) + '</th>'; }).join('') + '</tr></thead>' +
          '<tbody>' + rows.map(function (r) {
            return '<tr>' + r.map(function (c) { return '<td>' + hcEsc(c) + '</td>'; }).join('') + '</tr>';
          }).join('') + '</tbody></table></details>';
      }
      function hcSeriesTable(values, times) {
        var rows = values.map(function (v, i) {
          var t = times[i] != null ? new Date(times[i]) : null;
          var when = t && !isNaN(t) ? t.toISOString().slice(0, 10) : String(i + 1);
          return [when, v == null ? '—' : hcFmt(v)];
        });
        return hcDataTable(['point', 'value'], rows);
      }
      function hcSliceTable(slices) {
        return hcDataTable(['name', 'value'], slices.map(function (s) { return [s.label || '—', hcFmt(s.value)]; }));
      }
      function hcSvgOpen(w, h, aria, extra) {
        return '<svg class="hc-svg" width="' + w + '" height="' + h + '" viewBox="0 0 ' + w + ' ' + h +
          '" role="img" aria-label="' + hcEsc(aria) + '"' + (extra || '') + '>';
      }
      function hcWrap(kind, inner, table, opts) {
        // The table's expander is kept per chart (disclosure.js); a chart with
        // no name of its own cannot be told apart and is not.
        var name = opts && (opts.widget || opts.id || opts.label);
        if (name && table) table = table.replace('class="hc-data" data-keep=""', 'class="hc-data" data-keep="' + hcEsc('chart:' + kind + ':' + name) + '"');
        return '<span class="hc-chart hc-' + kind + (opts && opts.className ? ' ' + hcEsc(opts.className) : '') + '"' +
          (opts && opts.widget ? ' data-hc-widget="' + hcEsc(opts.widget) + '"' : '') +
          (kind === 'table' && opts && opts.ariaLabel ? ' role="img" aria-label="' + hcEsc(opts.ariaLabel) + '"' : '') +
          '>' + inner + (table || '') + '</span>';
      }

      // ── series kinds ──
      function hcPoints(values, w, h, pad) {
        var ext = hcExtent(values);
        var range = ext.max - ext.min || 1;
        var plotW = Math.max(1, w - pad * 2), plotH = Math.max(1, h - pad * 2);
        return values.map(function (v, i) {
          var x = pad + (values.length === 1 ? plotW / 2 : (i / (values.length - 1)) * plotW);
          var y = pad + plotH - ((hcNum(v) - ext.min) / range) * plotH;
          return [x, y];
        });
      }
      function hcPolyline(points) {
        return points.map(function (p, i) { return (i ? 'L' : 'M') + p[0].toFixed(1) + ',' + p[1].toFixed(1); }).join(' ');
      }
      function hcGrid(ext, w, h, pad) {
        var out = '';
        var lines = 2; // top and bottom scale lines
        for (var i = 0; i <= lines; i++) {
          var y = pad + ((h - pad * 2) * i) / lines;
          out += '<line class="hc-grid" x1="' + pad + '" y1="' + y.toFixed(1) + '" x2="' + (w - pad) + '" y2="' + y.toFixed(1) + '"/>';
        }
        out += '<text class="hc-axis" x="' + pad + '" y="' + (pad + 3) + '">' + hcFmt(ext.max) + '</text>';
        out += '<text class="hc-axis" x="' + pad + '" y="' + (h - pad) + '">' + hcFmt(ext.min) + '</text>';
        return out;
      }
      function hcIsGap(v) {
        return v == null || !isFinite(Number(v));
      }
      // hcGapSeries draws a sparkline or line whose null buckets are breaks:
      // each run of real values is its own polyline and a lone point between
      // gaps is a dot, so a missing bucket never reads as zero. Opt-in via
      // opts.gaps; the default series render is unchanged.
      function hcGapSeries(kind, data, opts) {
        var raw = hcValues(data).map(function (v) { return hcIsGap(v) ? null : Number(v); });
        var real = raw.filter(function (v) { return v != null; });
        if (real.length < 1) return '';
        var w = opts.width || HC_DEFAULT_W, h = Math.max(opts.height || HC_DEFAULT_H, HC_MIN_H);
        var pad = opts.pad != null ? opts.pad : 4;
        var ext = hcExtent(real);
        var aria = opts.ariaLabel || hcSummary(kind, real.length, ext, real[real.length - 1]);
        var plotW = Math.max(1, w - pad * 2), plotH = Math.max(1, h - pad * 2);
        var range = ext.max - ext.min || 1;
        var xy = function (v, i) {
          var x = pad + (raw.length === 1 ? plotW / 2 : (i / (raw.length - 1)) * plotW);
          return [x, pad + plotH - ((v - ext.min) / range) * plotH];
        };
        var runs = [], cur = [];
        raw.forEach(function (v, i) {
          if (v == null) { if (cur.length) runs.push(cur); cur = []; } else cur.push(xy(v, i));
        });
        if (cur.length) runs.push(cur);
        var r = opts.dotRadius || 2;
        var body = opts.grid === false ? '' : hcGrid(ext, w, h, pad);
        runs.forEach(function (pts) {
          if (pts.length === 1) {
            body += '<circle class="hc-dot hc-gap-dot" cx="' + pts[0][0].toFixed(1) + '" cy="' + pts[0][1].toFixed(1) + '" r="' + r + '"/>';
            return;
          }
          body += '<polyline class="hc-line" points="' + pts.map(function (p) { return p[0].toFixed(1) + ',' + p[1].toFixed(1); }).join(' ') + '"/>';
        });
        var lastRun = runs[runs.length - 1];
        if (kind === 'sparkline' && lastRun.length > 1) {
          var last = lastRun[lastRun.length - 1];
          body += '<circle class="hc-dot" cx="' + last[0].toFixed(1) + '" cy="' + last[1].toFixed(1) + '" r="' + r + '"/>';
        }
        return hcWrap(kind, hcSvgOpen(w, h, aria) + body + '</svg>', hcSeriesTable(raw, hcTimes(data)), opts);
      }
      function hcSeriesChart(kind, data, opts) {
        if (opts.gaps && (kind === 'sparkline' || kind === 'line')) return hcGapSeries(kind, data, opts);
        var values = hcValues(data).map(hcNum);
        if (values.length < 1) return '';
        var times = hcTimes(data);
        var w = opts.width || HC_DEFAULT_W, h = Math.max(opts.height || HC_DEFAULT_H, HC_MIN_H);
        var pad = opts.pad != null ? opts.pad : 4;
        var ext = hcExtent(values);
        var aria = opts.ariaLabel || hcSummary(kind, values.length, ext, values[values.length - 1]);
        var pts = hcPoints(values, w, h, pad);
        var body = '';
        if (kind === 'line' || kind === 'area' || kind === 'sparkline') body += hcGrid(ext, w, h, pad);
        if (kind === 'area') {
          var base = h - pad;
          var poly = pts.map(function (p) { return p[0].toFixed(1) + ',' + p[1].toFixed(1); }).join(' ');
          body += '<polygon class="hc-area-fill" points="' + pts[0][0].toFixed(1) + ',' + base + ' ' + poly + ' ' + pts[pts.length - 1][0].toFixed(1) + ',' + base + '"/>';
        }
        if (kind === 'step') {
          var d = '';
          pts.forEach(function (p, i) {
            if (!i) { d += 'M' + p[0].toFixed(1) + ',' + p[1].toFixed(1); return; }
            d += ' L' + p[0].toFixed(1) + ',' + pts[i - 1][1].toFixed(1) + ' L' + p[0].toFixed(1) + ',' + p[1].toFixed(1);
          });
          body += '<path class="hc-line" d="' + d + '"/>';
        } else {
          body += '<polyline class="hc-line" points="' + pts.map(function (p) { return p[0].toFixed(1) + ',' + p[1].toFixed(1); }).join(' ') + '"/>';
        }
        if (kind === 'sparkline') {
          var last = pts[pts.length - 1];
          body += '<circle class="hc-dot" cx="' + last[0].toFixed(1) + '" cy="' + last[1].toFixed(1) + '" r="' + (opts.dotRadius || 2) + '"/>';
        }
        if (kind === 'bars') {
          body = hcGrid(ext, w, h, pad);
          var slot = Math.max(1, (w - pad * 2) / values.length);
          var bw = slot * (1 - HC_BAR_GAP_RATIO);
          var baseY = h - pad;
          values.forEach(function (v, i) {
            var x = pad + i * slot + (slot - bw) / 2;
            var y = pad + (h - pad * 2) - ((hcNum(v) - ext.min) / (ext.max - ext.min || 1)) * (h - pad * 2);
            body += '<rect class="hc-bar" x="' + x.toFixed(1) + '" y="' + y.toFixed(1) + '" width="' + bw.toFixed(1) + '" height="' + Math.max(HC_STROKE_MIN, baseY - y).toFixed(1) + '"><title>' + hcEsc(hcFmt(v)) + '</title></rect>';
          });
        }
        if (kind === 'heat-strip') {
          body = '';
          var cell = Math.max(1, (w - pad * 2) / values.length);
          values.forEach(function (v, i) {
            var t = (hcNum(v) - ext.min) / (ext.max - ext.min || 1);
            body += '<rect class="hc-heat" fill-opacity="' + (0.15 + 0.85 * t).toFixed(2) + '" x="' + (pad + i * cell).toFixed(1) + '" y="' + pad + '" width="' + Math.max(HC_STROKE_MIN, cell - HC_STROKE_MIN).toFixed(1) + '" height="' + Math.max(HC_STROKE_MIN, h - pad * 2) + '"><title>' + hcEsc(hcFmt(v)) + '</title></rect>';
          });
        }
        return hcWrap(kind, hcSvgOpen(w, h, aria) + body + '</svg>', hcSeriesTable(values, times), opts);
      }
      function hcStackedBar(data, opts) {
        var series = hcSeries(data);
        if (!series.length) return '';
        var w = opts.width || HC_DEFAULT_W, h = Math.max(opts.height || HC_DEFAULT_H, HC_MIN_H);
        var pad = 4;
        var n = series[0].values.length;
        var totals = [];
        for (var i = 0; i < n; i++) {
          var t = 0;
          series.forEach(function (s) { t += hcNum(s.values[i]); });
          totals.push(t);
        }
        var ext = hcExtent(totals);
        var aria = opts.ariaLabel || ('stacked bar chart, ' + n + ' buckets, ' + series.map(function (s) { return (s.name || 'series') + ' latest ' + hcFmt(s.values[s.values.length - 1]); }).join(', '));
        var slot = Math.max(1, (w - pad * 2) / n);
        var bw = slot * (1 - HC_BAR_GAP_RATIO);
        var body = '';
        series.forEach(function (s, si) {
          var acc = [];
          for (var i = 0; i < n; i++) {
            acc.push((acc[i - 1] || 0) + hcNum(s.values[i]));
          }
          var parts = [];
          for (i = 0; i < n; i++) {
            var x = pad + i * slot + (slot - bw) / 2;
            var yTop = pad + (h - pad * 2) - ((acc[i] - ext.min) / (ext.max - ext.min || 1)) * (h - pad * 2);
            var yBase = pad + (h - pad * 2) - (((acc[i] - hcNum(s.values[i])) - ext.min) / (ext.max - ext.min || 1)) * (h - pad * 2);
            parts.push('M' + x.toFixed(1) + ',' + yBase.toFixed(1) + ' L' + x.toFixed(1) + ',' + yTop.toFixed(1) + ' L' + (x + bw).toFixed(1) + ',' + yTop.toFixed(1) + ' L' + (x + bw).toFixed(1) + ',' + yBase.toFixed(1) + ' Z');
          }
          body += '<path class="hc-stack s' + si + '" fill="' + hcColor(si) + '" d="' + parts.join(' ') + '"><title>' + hcEsc(s.name || 'series ' + (si + 1)) + '</title></path>';
        });
        return hcWrap('stacked-bar', hcSvgOpen(w, h, aria) + body + '</svg>', hcSeriesTable(totals, hcTimes(data)), opts);
      }

      // ── slice kinds ──
      function hcTopSlices(slices) {
        var sorted = slices.slice().sort(function (a, b) { return b.value - a.value; });
        if (sorted.length <= HC_DONUT_MAX_SLICES) return sorted;
        var kept = sorted.slice(0, HC_DONUT_MAX_SLICES);
        var rest = sorted.slice(HC_DONUT_MAX_SLICES);
        var other = 0;
        rest.forEach(function (s) { other += s.value; });
        if (other > 0) kept.push({ label: 'Other', value: other });
        return kept;
      }
      function hcBar(data, opts) {
        var slices = hcSlices(data);
        if (!slices.length) return '';
        var w = opts.width || HC_DEFAULT_W;
        var rowH = opts.rowHeight || 14;
        var labelW = opts.labelWidth || 64;
        var h = slices.length * rowH + 2;
        var ext = hcExtent(slices.map(function (s) { return s.value; }));
        var aria = opts.ariaLabel || hcSliceSummary('bar', slices);
        var body = '';
        slices.forEach(function (s, i) {
          var y = i * rowH + 1;
          var bw = Math.max(HC_STROKE_MIN, ((s.value - ext.min) / (ext.max - ext.min || 1)) * (w - labelW - 8));
          body += '<text class="hc-axis" x="0" y="' + (y + rowH / 2 + 2) + '">' + hcEsc(s.label.slice(0, 16)) + '</text>' +
            '<rect class="hc-bar" fill="' + hcColor(i) + '" x="' + labelW + '" y="' + y + '" width="' + bw.toFixed(1) + '" height="' + (rowH - 3) + '"><title>' + hcEsc(s.label + ' ' + hcFmt(s.value)) + '</title></rect>';
        });
        return hcWrap('bar', hcSvgOpen(w, h, aria) + body + '</svg>', hcSliceTable(slices), opts);
      }
      function hcDonut(data, opts) {
        var slices = hcTopSlices(hcSlices(data));
        if (!slices.length) return '';
        var size = opts.size || HC_DEFAULT_H * 2;
        var r = size / 2 - 4;
        var cx = size / 2, cy = size / 2;
        var total = 0;
        slices.forEach(function (s) { total += s.value; });
        var aria = opts.ariaLabel || hcSliceSummary('donut', slices);
        var body = '';
        var a0 = HC_ARC_START;
        slices.forEach(function (s, i) {
          var frac = total > 0 ? s.value / total : 0;
          var a1 = a0 + frac * HC_ARC_SWEEP;
          var large = frac > 0.5 ? 1 : 0;
          var x0 = (cx + r * Math.cos(a0)).toFixed(2), y0 = (cy + r * Math.sin(a0)).toFixed(2);
          var x1 = (cx + r * Math.cos(a1)).toFixed(2), y1 = (cy + r * Math.sin(a1)).toFixed(2);
          if (frac >= 1) {
            // A full circle has no arc segment; draw it as a ring.
            body += '<circle class="hc-slice s' + i + '" fill="' + hcColor(i) + '" cx="' + cx + '" cy="' + cy + '" r="' + r + '"><title>' + hcEsc(s.label + ' ' + hcFmt(s.value)) + '</title></circle>';
          } else if (frac > 0) {
            body += '<path class="hc-slice s' + i + '" fill="' + hcColor(i) + '" d="M' + cx + ',' + cy + ' L' + x0 + ',' + y0 + ' A' + r + ',' + r + ' 0 ' + large + ' 1 ' + x1 + ',' + y1 + ' Z"><title>' + hcEsc(s.label + ' ' + hcFmt(s.value)) + '</title></path>';
          }
          a0 = a1;
        });
        return hcWrap('donut', hcSvgOpen(size, size, aria) + body + '</svg>', hcSliceTable(slices), opts);
      }
      function hcTreemap(data, opts) {
        var slices = hcTopSlices(hcSlices(data));
        if (!slices.length) return '';
        var w = opts.width || HC_DEFAULT_W, h = Math.max(opts.height || HC_DEFAULT_H, HC_MIN_H);
        var total = 0;
        slices.forEach(function (s) { total += s.value; });
        if (total <= 0) total = 1;
        var aria = opts.ariaLabel || hcSliceSummary('treemap', slices);
        // Simple slice-and-dice: fill rows left to right, tallest first. It
        // is not the squarified optimum, but it is deterministic, readable
        // and enough for a skin to change how a share reads.
        var body = '';
        var x = 0, y = 0, rowH = h;
        slices.forEach(function (s, i) {
          var bw = (s.value / total) * w;
          if (x + bw > w) { x = 0; }
          var drawW = Math.max(HC_STROKE_MIN, Math.min(bw, w - x));
          body += '<rect class="hc-tile s' + i + '" fill="' + hcColor(i) + '" x="' + x.toFixed(1) + '" y="' + y.toFixed(1) + '" width="' + drawW.toFixed(1) + '" height="' + rowH.toFixed(1) + '"><title>' + hcEsc(s.label + ' ' + hcFmt(s.value)) + '</title></rect>';
          x += drawW;
        });
        return hcWrap('treemap', hcSvgOpen(w, h, aria) + body + '</svg>', hcSliceTable(slices), opts);
      }

      // ── gauge and number ──
      function hcArc(data, opts) {
        var value = hcNum(data && data.value);
        var max = hcNum(data && data.max) || HC_NUMBER_DEFAULT_MAX;
        var label = (data && data.label) || opts.label || 'value';
        var unit = (data && data.unit) || '';
        var size = opts.size || HC_DEFAULT_H * 2;
        var r = size / 2 - 4;
        var cx = size / 2, cy = size / 2;
        var frac = Math.max(0, Math.min(1, max > 0 ? value / max : 0));
        var a0 = HC_ARC_START, a1 = a0 + frac * HC_ARC_SWEEP;
        var large = frac > 0.5 ? 1 : 0;
        var aria = opts.ariaLabel || ('arc gauge, ' + label + ' ' + hcFmt(value) + (unit ? ' ' + unit : '') + ' of ' + hcFmt(max));
        var body = '<circle class="hc-track" cx="' + cx + '" cy="' + cy + '" r="' + r + '"/>';
        if (frac > 0) {
          var x0 = (cx + r * Math.cos(a0)).toFixed(2), y0 = (cy + r * Math.sin(a0)).toFixed(2);
          var x1 = (cx + r * Math.cos(a1)).toFixed(2), y1 = (cy + r * Math.sin(a1)).toFixed(2);
          if (frac >= 1) {
            body += '<circle class="hc-arc-fill" cx="' + cx + '" cy="' + cy + '" r="' + r + '"/>';
          } else {
            body += '<path class="hc-arc-fill" d="M' + cx + ',' + cy + ' L' + x0 + ',' + y0 + ' A' + r + ',' + r + ' 0 ' + large + ' 1 ' + x1 + ',' + y1 + ' Z"/>';
          }
        }
        body += '<text class="hc-value" x="' + cx + '" y="' + (cy + 3) + '" text-anchor="middle">' + hcEsc(hcFmt(value) + (unit ? ' ' + unit : '')) + '</text>';
        var table = hcDataTable([label, 'value'], [[label + (unit ? ' (' + unit + ')' : ''), hcFmt(value) + ' / ' + hcFmt(max)]]);
        return hcWrap('arc', hcSvgOpen(size, size, aria) + body + '</svg>', table, opts);
      }
      function hcNumber(data, opts) {
        var value = data && data.value;
        var label = (data && data.label) || opts.label || '';
        var aria = opts.ariaLabel || ((label ? label + ': ' : '') + hcFmt(value));
        // The one non-SVG kind: a number tile is text, so it stays text —
        // role="img" plus the aria summary keeps the contract with the
        // other kinds.
        var inner = '<span class="hc-number-value" role="img" aria-label="' + hcEsc(aria) + '">' + hcEsc(hcFmt(value)) + '</span>' +
          (label ? '<span class="hc-number-label">' + hcEsc(label) + '</span>' : '');
        var rows = [[label || 'value', hcFmt(value)]];
        if (data && data.max != null) rows.push(['max', hcFmt(data.max)]);
        return hcWrap('number', inner, hcDataTable(['name', 'value'], rows), opts);
      }

      // hiveChart(kind, data, opts) renders one chart kind. An unknown kind
      // returns '' so callers fall back to their own render (the same rule
      // as a disallowed kind: the widget default wins).
      // hcTable renders the data table alone: the "table" chart kind is
      // the accessible fallback every other kind carries as its Show data
      // details, offered as a first-class choice for reading numbers.
      function hcTable(data, opts) {
        var slices = hcSlices(data);
        if (slices.length) {
          var sopts = Object.assign({}, opts, { ariaLabel: opts && opts.ariaLabel ? opts.ariaLabel : hcSliceSummary('table', slices) });
          return hcWrap('table', hcSliceTable(slices), '', sopts);
        }
        var values = hcValues(data);
        if (!values.length) return '';
        var ext = hcExtent(values);
        var vopts = Object.assign({}, opts, { ariaLabel: opts && opts.ariaLabel ? opts.ariaLabel : hcSummary('table', values.length, ext, values[values.length - 1]) });
        return hcWrap('table', hcSeriesTable(values, hcTimes(data)), '', vopts);
      }

      function hiveChart(kind, data, opts) {
        opts = opts || {};
        if (typeof kind !== 'string') return '';
        switch (kind) {
        case 'sparkline':
        case 'line':
        case 'area':
        case 'bars':
        case 'step':
        case 'heat-strip':
          return hcSeriesChart(kind, data, opts);
        case 'stacked-bar':
          return hcStackedBar(data, opts);
        case 'bar':
          return hcBar(data, opts);
        case 'donut':
          return hcDonut(data, opts);
        case 'treemap':
          return hcTreemap(data, opts);
        case 'arc':
          return hcArc(data, opts);
        case 'number':
          return hcNumber(data, opts);
        case 'table':
          return hcTable(data, opts);
        default:
          return '';
        }
      }

      window.hiveChart = hiveChart;
      window.hiveChartKinds = HC_KINDS.slice();
      window.hiveChartVersion = HC_VERSION;

      // ── step spark: a chart small enough to sit inside a menu row ──
      // A row-sized two-series step sparkline for the left menu's Clanker
      // rows (hivecommons/hive#28700): a step line of the instance count
      // over a time window, ending at endMs on the right, with the busy
      // instances filled under it, both scaled to the series' own maximum.
      // Not one of the twelve widget kinds: it renders no "Show data" table
      // (it decorates a row that already carries its numbers in a hover),
      // but it keeps the chart contract that matters here — an SVG styled
      // only by the hc classes, role="img" and an aria-label — so the
      // sidebar needs no chart markup of its own (TestSVGRatchet).
      // steps are {ms, n, b} oldest first; opts are width, height,
      // windowMs, endMs, max (a floor for the scale, e.g. a live count
      // newer than the steps) and ariaLabel.
      function hcStepSpark(steps, opts) {
        opts = opts || {};
        if (!Array.isArray(steps) || steps.length < 1) return '';
        var w = opts.width || HC_DEFAULT_W;
        var h = Math.max(opts.height || HC_DEFAULT_H, HC_MIN_H);
        var windowMs = opts.windowMs > 0 ? opts.windowMs : 1;
        var endMs = opts.endMs != null ? opts.endMs : hcNum(steps[steps.length - 1].ms);
        var maxN = Math.max(1, hcNum(opts.max));
        var i;
        for (i = 0; i < steps.length; i++) maxN = Math.max(maxN, hcNum(steps[i].n));
        // One pixel of headroom top and bottom: a flat line at the maximum
        // stays a line, not a filled edge.
        var y = function (n) { return h - 1 - (hcNum(n) / maxN) * (h - 2); };
        var x = function (ms) {
          return Math.max(0, Math.min(w, ((hcNum(ms) - (endMs - windowMs)) / windowMs) * w));
        };
        var f = function (v) { return (Math.round(v * 10) / 10).toFixed(1); };
        var x0 = f(x(steps[0].ms));
        var line = 'M' + x0 + ',' + f(y(steps[0].n));
        // The busy area runs from the baseline up to the busy steps and
        // back down at the right edge, so it reads as the filled part under
        // the line. A series that was never busy draws no area at all, not
        // a one-pixel sliver.
        var busy = 'M' + x0 + ',' + h + ' L' + x0 + ',' + f(y(steps[0].b));
        var anyBusy = hcNum(steps[0].b) > 0;
        for (i = 1; i < steps.length; i++) {
          var px = f(x(steps[i].ms));
          line += 'H' + px + 'V' + f(y(steps[i].n));
          busy += 'H' + px + 'V' + f(y(steps[i].b));
          if (hcNum(steps[i].b) > 0) anyBusy = true;
        }
        line += 'H' + w;
        busy += 'H' + w + 'V' + h + ' Z';
        // Unlike the widget charts, the spark sizes itself by attributes —
        // width 100% of the row slot (which flex may shrink below w), fixed
        // height h, viewBox w×h, stretching with preserveAspectRatio="none"
        // — because the slot's CSS rule only budgets the flex sizing: the
        // served shell's 1 MiB budget leaves no room for a sizing rule in
        // sidebar.css (TestDashboardScriptRealIndexShellBudget).
        return '<svg class="hc-svg" width="100%" height="' + h + '" viewBox="0 0 ' + w + ' ' + h +
          '" role="img" aria-label="' + hcEsc(opts.ariaLabel || 'step sparkline') + '" preserveAspectRatio="none">' +
          (anyBusy ? '<path class="hc-area-fill" d="' + busy + '"/>' : '') +
          '<path class="hc-line" d="' + line + '"/></svg>';
      }
      window.hiveStepSpark = hcStepSpark;
    })();
