// Skin Studio (RFC #22969, issues #22993 and #23001-#23003).
//
// A no-code editor for a skin document: colours, fonts, density, section
// order and hidden sections per device, widget and chart choices, live phone
// and desktop preview, save, duplicate, reset, export, and an agent-assisted
// flow that hands a bounded prompt to a person's own agent, accepts pasted
// or file-loaded JSON, validates it server side, shows a diff and applies it
// on confirmation. Everything is validated by POST /api/skins/preview; the
// browser never decides whether a skin is valid.
(function () {
  var ESC = function (v) { return window.hiveSkinEsc ? window.hiveSkinEsc(v) : String(v == null ? '' : v); };
  var PREVIEW_DEBOUNCE_MS = 250;
  var TOKEN_FIELDS = ['--brand', '--surface-0', '--surface-1', '--surface-2', '--text', '--text-muted', '--status-ok', '--status-error'];
  var DEVICES = ['phone', 'tablet', 'desktop'];
  var CHART_KINDS = ['sparkline', 'bars', 'line', 'donut', 'table'];
  var CHART_RANGES = ['24h', '7d', '14d', '30d'];
  var CHART_SLOTS = ['series', 'share', 'gauge', 'distribution'];
  var SKINS_CONFIG_NOTE = 'Saved in hive.yaml under dashboard.skins.selection, dashboard.skins.viewer_choice, '
    + 'dashboard.skins.by_user.<key>, dashboard.skins.by_device.<key> and dashboard.skins.documents[].';

  var studio = {
    mounted: false,
    root: null,
    draft: null,
    currentDoc: null,
    problems: [],
    valid: false,
    css: '',
    layouts: null,
    digest: '',
    canonical: '',
    device: 'phone',
    agent: { prompt: '', schema: null, json: '', validated: false, label: '' },
    timer: null,
    busy: false
  };

  function payload() { return (window.hiveSkinState && window.hiveSkinState.payload) || {}; }
  function userID() {
    var user = String((payload().user) || 'local').toLowerCase().replace(/[^a-z0-9-]/g, '-').replace(/^-+|-+$/g, '');
    if (!user) user = 'local';
    if (user.length > 39) user = user.slice(0, 39);
    return user;
  }

  function sectionIDs() {
    var ids = [];
    Array.prototype.forEach.call(document.querySelectorAll('[data-dashboard-section]'), function (el) {
      if (el.id && ids.indexOf(el.id) < 0) ids.push(el.id);
    });
    if (!ids.length) {
      ids = ['overview-section', 'governor', 'pr-throughput-section', 'repos-section', 'activity-monitor-section', 'inventory-section', 'cost-panel', 'faq-section'];
    }
    return ids;
  }

  function blankDoc() {
    return {
      apiVersion: 'skins.hivecommons.dev/v1',
      kind: 'Skin',
      metadata: {
        id: userID() + '/my-skin',
        name: 'My skin',
        version: '1.0.0',
        license: 'CC-BY-4.0',
        surfaces: ['spoke'],
        author: payload().user || ''
      },
      spec: {
        theme: { base: 'hive', tokens: {}, light_tokens: {}, fonts: { ui: '', mono: '' } },
        feel: { density: 'cozy', corners: 'soft', shadows: 'soft', motion: 'subtle', type_scale: 1 },
        layouts: {
          spoke: {
            base: { order: sectionIDs().slice(0, 6) },
            phone: { order: sectionIDs().slice(0, 4), only: true },
            tablet: {},
            desktop: {}
          }
        },
        charts: { defaults: { series: 'line' }, palette: ['--chart-1', '--chart-2'], gridlines: 'subtle', curve: 'monotone' }
      }
    };
  }

  function clone(value) { return JSON.parse(JSON.stringify(value)); }

  function ensurePath(obj, path, fallback) {
    var parts = path.split('.');
    var at = obj;
    for (var i = 0; i < parts.length - 1; i++) {
      if (at[parts[i]] == null || typeof at[parts[i]] !== 'object') at[parts[i]] = {};
      at = at[parts[i]];
    }
    if (at[parts[parts.length - 1]] == null) at[parts[parts.length - 1]] = fallback;
    return at[parts[parts.length - 1]];
  }

  function layoutFor(device) {
    var layouts = ensurePath(studio.draft, 'spec.layouts.spoke', {});
    if (!layouts[device] || typeof layouts[device] !== 'object') layouts[device] = {};
    return layouts[device];
  }

  function draftToken(name) {
    return (studio.draft.spec.theme.tokens || {})[name] || '';
  }

  // ── Server validation and preview ─────────────────────────────────────
  function schedulePreview() {
    if (studio.timer) clearTimeout(studio.timer);
    studio.timer = setTimeout(validateDraft, PREVIEW_DEBOUNCE_MS);
  }

  async function postPreview(doc) {
    var res = await fetch('/api/skins/preview', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
      body: JSON.stringify({ document: doc })
    });
    var data = await res.json().catch(function () { return null; });
    if (!data) throw new Error('the preview request failed');
    return data;
  }

  async function validateDraft() {
    if (!studio.draft) return;
    studio.timer = null;
    try {
      var data = await postPreview(studio.draft);
      studio.problems = data.problems || [];
      studio.valid = data.ok === true;
      studio.css = data.css || '';
      studio.layouts = data.layouts || null;
      studio.digest = data.digest || '';
      studio.canonical = data.canonical || '';
      renderProblems();
      renderPreview();
      renderDiff();
    } catch (e) {
      studio.problems = [{ code: 'SKIN-PREVIEW-001', field: '', message: e.message || String(e), fix: 'Check the dashboard connection and try again.' }];
      studio.valid = false;
      renderProblems();
    }
  }

  function renderProblems() {
    var box = document.getElementById('skin-problems');
    if (!box) return;
    if (!studio.problems.length) {
      box.innerHTML = studio.valid ? '<div class="skin-ok">Valid skin. Nothing to fix.</div>' : '';
      return;
    }
    box.innerHTML = '<div class="skin-problems">' + studio.problems.map(function (p) {
      return '<div class="skin-problem"><div class="skin-problem-code">' + ESC(p.code || '') + (p.field ? ' · ' + ESC(p.field) : '') + '</div>'
        + '<div class="skin-problem-message">' + ESC(p.message || '') + '</div>'
        + (p.fix ? '<div class="skin-problem-fix">Fix: ' + ESC(p.fix) + '</div>' : '') + '</div>';
    }).join('') + '</div>';
  }

  // Preview CSS uses only dashboard tokens, so the style ratchet and the
  // runtime share one vocabulary.
  var SAMPLE_CSS = '.skin-preview-body{margin:0;padding:var(--sp-4);background:var(--surface-0);color:var(--text);font-family:var(--font-ui);font-size:var(--fs-sm)}'
    + '.skin-preview-card{padding:var(--sp-4);margin-bottom:var(--sp-4);border:var(--line-width) solid var(--line);border-radius:var(--r);background:var(--surface-2)}'
    + '.skin-preview-title{font-size:var(--fs-md);font-weight:var(--fw-bold);margin-bottom:var(--sp-2)}'
    + '.skin-preview-muted{color:var(--muted);font-size:var(--fs-2xs)}'
    + '.skin-preview-row{display:flex;align-items:center;justify-content:space-between;gap:var(--sp-2);padding:var(--sp-2);border-bottom:var(--line-width) solid var(--line-subtle)}'
    + '.skin-preview-pill{padding:var(--sp-1) var(--sp-2);border-radius:var(--r-pill);background:var(--brand);color:var(--surface-0);font-size:var(--fs-2xs)}'
    + '.skin-preview-am-action{min-height:26px;display:flex;align-items:center;padding:var(--sp-1) var(--sp-2);border-radius:var(--r-sm);background:var(--surface-3)}'
    + '.skin-preview-am-tap{min-height:44px;display:flex;align-items:center}'
    + '.skin-preview-am{font-size:var(--hive-skin-guard-text)}';

  function previewMarkup(device, layout) {
    var order = (layout && layout.order && layout.order.length) ? layout.order : sectionIDs().slice(0, 6);
    var hide = (layout && layout.hide) || [];
    var only = !!(layout && layout.only);
    var shown = only ? order : order.concat(sectionIDs().filter(function (id) { return order.indexOf(id) < 0; }));
    shown = shown.filter(function (id, i) { return shown.indexOf(id) === i && hide.indexOf(id) < 0; }).slice(0, 8);
    var rows = shown.map(function (id) {
      return '<div class="skin-preview-card"><div class="skin-preview-title">' + ESC(id.replace(/-section$/, '').replace(/-/g, ' ')) + '</div>'
        + '<div class="skin-preview-muted">section preview</div></div>';
    }).join('');
    var am = device === 'phone'
      ? '<div class="skin-preview-card skin-preview-am"><div class="skin-preview-title">activity monitor</div>'
        + '<div class="skin-preview-row"><span>row</span><span class="skin-preview-pill">needs you</span></div>'
        + '<div class="skin-preview-am-action">26px action row</div>'
        + '<div class="skin-preview-am-tap skin-preview-muted">44px tap target</div></div>'
      : '<div class="skin-preview-card"><div class="skin-preview-title">activity monitor</div><div class="skin-preview-row"><span>row</span><span class="skin-preview-pill">running</span></div></div>';
    return '<!DOCTYPE html><html><head><meta charset="utf-8"><style>' + SAMPLE_CSS + '</style></head><bo' + 'dy class="skin-preview-body">' + am + rows + '</bo' + 'dy></html>';
  }

  function renderPreview() {
    var phone = document.getElementById('skin-preview-phone');
    var desktop = document.getElementById('skin-preview-desktop');
    var handmade = studio.css ? '<style>' + studio.css + '</style>' : '';
    var layouts = studio.layouts || {};
    var phoneLayout = layouts.phone || layouts.desktop || null;
    var desktopLayout = layouts.desktop || null;
    if (phone) phone.srcdoc = previewMarkup('phone', phoneLayout).replace('<head>', '<head>' + handmade);
    if (desktop) desktop.srcdoc = previewMarkup('desktop', desktopLayout).replace('<head>', '<head>' + handmade);
  }

  // ── Diff ──────────────────────────────────────────────────────────────
  function flatten(value, prefix, out) {
    out = out || {};
    prefix = prefix || '';
    if (value == null) return out;
    if (typeof value !== 'object') {
      out[prefix] = JSON.stringify(value);
      return out;
    }
    if (Array.isArray(value)) {
      out[prefix] = JSON.stringify(value);
      return out;
    }
    Object.keys(value).forEach(function (k) { flatten(value[k], prefix ? prefix + '.' + k : k, out); });
    return out;
  }

  function diffLines(before, after) {
    var a = flatten(before);
    var b = flatten(after);
    var keys = Object.keys(a).concat(Object.keys(b)).filter(function (k, i, all) { return all.indexOf(k) === i; }).sort();
    var lines = [];
    keys.forEach(function (k) {
      if (!(k in a)) lines.push({ kind: 'add', text: '+ ' + k + ' = ' + b[k] });
      else if (!(k in b)) lines.push({ kind: 'del', text: '- ' + k + ' = ' + a[k] });
      else if (a[k] !== b[k]) lines.push({ kind: 'chg', text: '~ ' + k + ': ' + a[k] + ' -> ' + b[k] });
    });
    return lines;
  }

  function renderDiff() {
    var box = document.getElementById('skin-diff');
    if (!box) return;
    var before = studio.currentDoc || blankDoc();
    var lines = diffLines(before, studio.draft);
    if (!lines.length) {
      box.innerHTML = '<div class="skin-diff-row">No differences from the saved skin.</div>';
      return;
    }
    box.innerHTML = lines.slice(0, 400).map(function (line) {
      var cls = line.kind === 'add' ? 'skin-diff-add' : line.kind === 'del' ? 'skin-diff-del' : 'skin-diff-chg';
      return '<div class="skin-diff-row ' + cls + '">' + ESC(line.text) + '</div>';
    }).join('');
  }

  // ── Rendering ─────────────────────────────────────────────────────────
  function option(value, current) {
    return '<option value="' + ESC(value) + '"' + (String(value) === String(current) ? ' selected' : '') + '>' + ESC(value) + '</option>';
  }

  function deckHTML() {
    var skins = (payload().skins || []);
    var selected = (payload().selection && payload().selection.id) || '';
    var cards = skins.map(function (s) {
      return '<div class="skin-card' + (s.id === selected ? ' is-selected' : '') + '">'
        + '<div class="skin-card-head"><span class="skin-card-swatches">' + (s.swatches || []).map(function (c) {
          return '<span class="skin-swatch" data-skin-swatch="' + ESC(c) + '"></span>';
        }).join('') + '</span><span class="skin-card-name">' + ESC(s.name || s.id) + '</span></div>'
        + '<div class="skin-card-version">' + ESC(s.id) + ' · v' + ESC(s.version || '') + (s.valid ? '' : ' · invalid') + '</div>'
        + '<div class="skin-card-desc">' + ESC(s.description || '') + '</div>'
        + '<div class="skin-card-actions">'
        + '<button type="button" class="hv-btn btn-secondary btn-sm" data-skin-act="apply" data-skin-id="' + ESC(s.id) + '">Apply</button>'
        + '<button type="button" class="hv-btn btn-secondary btn-sm" data-skin-act="edit" data-skin-id="' + ESC(s.id) + '">Edit</button>'
        + '<button type="button" class="hv-btn btn-secondary btn-sm" data-skin-act="duplicate" data-skin-id="' + ESC(s.id) + '">Duplicate</button>'
        + '</div></div>';
    }).join('');
    return '<div class="skin-deck">' + cards + '<div class="skin-card"><div class="skin-card-name">Start a new skin</div>'
      + '<div class="skin-card-desc">Begin from the built-in theme and change only what you want.</div>'
      + '<div class="skin-card-actions"><button type="button" class="hv-btn btn-secondary btn-sm" data-skin-act="new">New skin</button></div></div></div>';
  }

  function layoutEditorHTML() {
    var layout = layoutFor(studio.device);
    var order = Array.isArray(layout.order) && layout.order.length ? layout.order : sectionIDs();
    var hide = Array.isArray(layout.hide) ? layout.hide : [];
    var rows = order.map(function (id, index) {
      return '<div class="skin-order-row"><span class="skin-order-name">' + ESC(id) + '</span>'
        + '<button type="button" class="skin-order-btn" data-skin-act="move" data-skin-index="' + index + '" data-skin-dir="-1"' + (index === 0 ? ' disabled' : '') + ' aria-label="Move up">↑</button>'
        + '<button type="button" class="skin-order-btn" data-skin-act="move" data-skin-index="' + index + '" data-skin-dir="1"' + (index === order.length - 1 ? ' disabled' : '') + ' aria-label="Move down">↓</button>'
        + '<label class="skin-toggle-row"><input type="checkbox" data-skin-act="hide" data-skin-id="' + ESC(id) + '"' + (hide.indexOf(id) >= 0 ? ' checked' : '') + '> hide</label></div>';
    }).join('');
    return '<div class="skin-device-tabs">' + DEVICES.map(function (d) {
      return '<button type="button" class="skin-device-tab' + (studio.device === d ? ' is-active' : '') + '" data-skin-act="device" data-skin-device="' + d + '">' + d + '</button>';
    }).join('') + '</div>'
      + '<div class="skin-order-list">' + rows + '</div>'
      + '<label class="skin-toggle-row"><input type="checkbox" data-skin-act="only"' + (layout.only ? ' checked' : '') + '> show only these sections on ' + ESC(studio.device) + '</label>'
      + '<div class="skin-hint">Order and hidden sections apply to ' + ESC(studio.device) + ' only. Colours and fonts stay shared.</div>';
  }

  function widgetEditorHTML() {
    var layout = layoutFor(studio.device);
    var widgets = layout.widgets || {};
    var sections = sectionIDs().slice(0, 12);
    return sections.map(function (id) {
      var w = widgets[id] || {};
      return '<div class="skin-field-row"><div class="skin-field"><label>' + ESC(id) + '</label>'
        + '<select data-skin-act="widget-chart" data-skin-id="' + ESC(id) + '"><option value="">no chart</option>'
        + CHART_KINDS.map(function (k) { return option(k, w.chart || ''); }).join('') + '</select></div>'
        + '<div class="skin-field"><label>range</label><select data-skin-act="widget-range" data-skin-id="' + ESC(id) + '">'
        + option('', w.range || '') + CHART_RANGES.map(function (r) { return option(r, w.range || ''); }).join('') + '</select></div></div>';
    }).join('');
  }

  function chartsHTML() {
    var charts = studio.draft.spec.charts || (studio.draft.spec.charts = {});
    var defaults = charts.defaults || (charts.defaults = {});
    return CHART_SLOTS.map(function (slot) {
      return '<div class="skin-field"><label>' + ESC(slot) + '</label><select data-skin-act="chart-slot" data-skin-id="' + ESC(slot) + '">'
        + CHART_KINDS.map(function (k) { return option(k, defaults[slot] || ''); }).join('') + '</select></div>';
    }).join('')
      + '<div class="skin-field-row"><div class="skin-field"><label>gridlines</label><select data-skin-act="chart-gridlines">'
      + ['none', 'subtle', 'strong'].map(function (v) { return option(v, charts.gridlines || 'subtle'); }).join('') + '</select></div>'
      + '<div class="skin-field"><label>curve</label><select data-skin-act="chart-curve">'
      + ['linear', 'monotone', 'step'].map(function (v) { return option(v, charts.curve || 'monotone'); }).join('') + '</select></div></div>';
  }

  function studioHTML() {
    var m = studio.draft.metadata;
    var feel = studio.draft.spec.feel || {};
    var fonts = (studio.draft.spec.theme.fonts) || {};
    return '<div class="skin-studio-grid"><div class="skin-studio-panel">'
      + '<div class="skin-studio-section"><h4>Identity</h4><div class="skin-field-row">'
      + '<div class="skin-field"><label>Skin id (owner/name)</label><input type="text" data-skin-act="meta" data-skin-id="id" value="' + ESC(m.id) + '"></div>'
      + '<div class="skin-field"><label>Name</label><input type="text" data-skin-act="meta" data-skin-id="name" value="' + ESC(m.name) + '"></div>'
      + '<div class="skin-field"><label>Version</label><input type="text" data-skin-act="meta" data-skin-id="version" value="' + ESC(m.version) + '"></div>'
      + '</div><div class="skin-hint">' + ESC(SKINS_CONFIG_NOTE) + '</div></div>'
      + '<div class="skin-studio-section"><h4>Colours</h4><div class="skin-token-list">'
      + TOKEN_FIELDS.map(function (token) {
        return '<div class="skin-token-row"><span class="skin-token-name">' + ESC(token) + '</span>'
          + '<input type="text" data-skin-act="token" data-skin-id="' + ESC(token) + '" value="' + ESC(draftToken(token)) + '" placeholder="#f4c75f">'
          + '<input type="color" data-skin-act="token-color" data-skin-id="' + ESC(token) + '" value="' + ESC(draftToken(token) || '#000000') + '" aria-label="' + ESC(token) + '"></div>';
      }).join('') + '</div></div>'
      + '<div class="skin-studio-section"><h4>Fonts and feel</h4><div class="skin-field-row">'
      + '<div class="skin-field"><label>UI font</label><input type="text" data-skin-act="font" data-skin-id="ui" value="' + ESC(fonts.ui || '') + '"></div>'
      + '<div class="skin-field"><label>Mono font</label><input type="text" data-skin-act="font" data-skin-id="mono" value="' + ESC(fonts.mono || '') + '"></div></div>'
      + '<div class="skin-field-row">'
      + '<div class="skin-field"><label>Density</label><select data-skin-act="feel" data-skin-id="density">' + ['compact', 'cozy', 'roomy'].map(function (v) { return option(v, feel.density || 'cozy'); }).join('') + '</select></div>'
      + '<div class="skin-field"><label>Corners</label><select data-skin-act="feel" data-skin-id="corners">' + ['sharp', 'soft', 'round'].map(function (v) { return option(v, feel.corners || 'soft'); }).join('') + '</select></div>'
      + '<div class="skin-field"><label>Shadows</label><select data-skin-act="feel" data-skin-id="shadows">' + ['flat', 'soft', 'deep'].map(function (v) { return option(v, feel.shadows || 'soft'); }).join('') + '</select></div>'
      + '<div class="skin-field"><label>Motion</label><select data-skin-act="feel" data-skin-id="motion">' + ['none', 'subtle', 'full'].map(function (v) { return option(v, feel.motion || 'subtle'); }).join('') + '</select></div>'
      + '</div><div class="skin-field"><label>Text size scale: ' + ESC(String(feel.type_scale || 1)) + '</label><input type="range" min="0.85" max="1.4" step="0.05" data-skin-act="type-scale" value="' + ESC(String(feel.type_scale || 1)) + '"></div>'
      + '</div>'
      + '<div class="skin-studio-section"><h4>Layout, widgets and charts</h4>' + layoutEditorHTML()
      + '<h4>Widget and chart choices for ' + ESC(studio.device) + '</h4>' + widgetEditorHTML()
      + '<h4>Chart style</h4><div class="skin-field-row">' + chartsHTML() + '</div></div>'
      + '</div><div class="skin-studio-panel skin-preview-wrap">'
      + '<div class="skin-preview-frame is-phone"><iframe id="skin-preview-phone" title="Phone preview" sandbox=""></iframe></div>'
      + '<div class="skin-preview-label">Phone 390 × 844</div>'
      + '<div class="skin-preview-frame is-desktop"><iframe id="skin-preview-desktop" title="Desktop preview" sandbox=""></iframe></div>'
      + '<div class="skin-preview-label">Desktop preview</div>'
      + '<div id="skin-problems"></div>'
      + '<div class="skin-studio-section"><h4>Diff from the saved skin</h4><div id="skin-diff" class="skin-diff"></div></div>'
      + '</div></div>';
  }

  function agentHTML() {
    return '<div class="skin-studio-section skin-agent-panel"><h4>Author with your own agent</h4>'
      + '<div class="skin-hint">Copy the prompt contract into Bob, Claude, Copilot or Antigravity. Paste the JSON it returns, or load the file. Hive validates it before anything changes; no network service is called.</div>'
      + '<div class="skin-actions"><button type="button" class="hv-btn btn-secondary btn-sm" data-skin-act="agent-prompt">Load prompt</button>'
      + '<button type="button" class="hv-btn btn-secondary btn-sm" data-skin-act="agent-copy">Copy prompt</button></div>'
      + '<textarea id="skin-agent-prompt" class="skin-agent-prompt" readonly aria-label="Prompt contract"></textarea>'
      + '<div class="skin-file-row"><input type="file" id="skin-agent-file" accept=".json,.hiveskin.json,application/json" aria-label="Load a skin JSON file"><span class="skin-hint">Pasted or loaded JSON only.</span></div>'
      + '<textarea id="skin-agent-json" aria-label="Skin JSON from your agent" placeholder="{ &quot;apiVersion&quot;: &quot;skins.hivecommons.dev/v1&quot;, ... }"></textarea>'
      + '<div class="skin-actions"><button type="button" class="hv-btn btn-secondary btn-sm" data-skin-act="agent-validate">Validate and preview</button>'
      + '<button type="button" class="hv-btn btn-secondary btn-sm" data-skin-act="agent-diff">Show diff</button>'
      + '<button type="button" class="hv-btn btn-primary btn-sm" data-skin-act="agent-apply" disabled>Apply on confirmation</button></div>'
      + '<div class="skin-hint">Applying asks Hive to validate the document again server side before saving and selecting it.</div></div>';
  }

  // ── Start from an image or design tokens (#23058) ─────────────────────
  // Both imports are owner-only server side, size-bounded, and land in the
  // draft as starting points: the existing preview flow validates them, and
  // nothing is saved until the person clicks Save.
  var MAX_PALETTE_UPLOAD_BYTES = 8 * 1024 * 1024;

  function importHTML() {
    return '<div class="skin-studio-section skin-agent-panel"><h4>Start from an image or design tokens</h4>'
      + '<div class="skin-hint">Owners can drop a screenshot or mood board to pull its palette, or paste a W3C Design Tokens (DTCG) file from Figma variables, Tokens Studio or Penpot. Both map onto this draft; the preview validates the result.</div>'
      + '<div class="skin-file-row"><input type="file" id="skin-palette-file" accept="image/png,image/jpeg,image/gif" aria-label="Upload a screenshot or mood board">'
      + '<button type="button" class="hv-btn btn-secondary btn-sm" data-skin-act="palette-import">Extract palette</button></div>'
      + '<div id="skin-palette-strip" class="skin-card-swatches" aria-label="Extracted palette"></div>'
      + '<textarea id="skin-dtcg-json" aria-label="Design tokens JSON" placeholder="{ &quot;color&quot;: { &quot;brand&quot;: { &quot;$value&quot;: &quot;#f4c75f&quot; } } }"></textarea>'
      + '<div class="skin-file-row"><input type="file" id="skin-dtcg-file" accept=".json,application/json" aria-label="Load a design tokens file">'
      + '<button type="button" class="hv-btn btn-secondary btn-sm" data-skin-act="dtcg-import">Import tokens</button></div>'
      + '<div id="skin-import-report" class="skin-hint"></div></div>';
  }

  function renderPaletteStrip(palette) {
    var strip = document.getElementById('skin-palette-strip');
    if (!strip) return;
    strip.innerHTML = (palette || []).map(function (colour) {
      return '<span class="skin-swatch" data-skin-swatch="' + ESC(colour) + '" title="' + ESC(colour) + '"></span>';
    }).join('');
    paintSwatches();
  }

  function renderImportReport(matched, skipped) {
    var box = document.getElementById('skin-import-report');
    if (!box) return;
    var parts = [];
    if (matched && matched.length) parts.push('Mapped: ' + matched.join(', '));
    if (skipped && skipped.length) parts.push('Skipped: ' + skipped.join(', '));
    box.textContent = parts.join(' · ');
  }

  function applyImportedTokens(tokens, fonts, message) {
    var target = ensurePath(studio.draft, 'spec.theme.tokens', {});
    Object.keys(tokens || {}).forEach(function (name) { target[name] = tokens[name]; });
    if (fonts && fonts.ui) ensurePath(studio.draft, 'spec.theme.fonts', {}).ui = fonts.ui;
    if (fonts && fonts.mono) ensurePath(studio.draft, 'spec.theme.fonts', {}).mono = fonts.mono;
    renderStudio();
    validateDraft();
    if (typeof showToast === 'function') showToast(message, 'success');
  }

  async function importPalette() {
    var input = document.getElementById('skin-palette-file');
    var file = input && input.files && input.files[0];
    if (!file) { studioError('Choose a screenshot or mood board first.'); return; }
    if (file.size > MAX_PALETTE_UPLOAD_BYTES) { studioError('That image is larger than the palette import accepts.'); return; }
    try {
      var form = new FormData();
      form.append('image', file);
      var res = await fetch('/api/skins/palette', { method: 'POST', headers: { 'Accept': 'application/json' }, body: form });
      var data = await res.json().catch(function () { return null; });
      if (!res.ok || !data || !data.ok) {
        studioError((data && data.error) || 'the palette could not be extracted');
        return;
      }
      // applyImportedTokens re-renders the Studio, which recreates the
      // strip element; paint the swatches after it, not before.
      applyImportedTokens(data.tokens, null, 'Palette mapped onto ' + Object.keys(data.tokens || {}).length + ' skin tokens.');
      renderPaletteStrip(data.palette);
    } catch (e) { studioError(e.message); }
  }

  async function importDTCG() {
    var box = document.getElementById('skin-dtcg-json');
    var raw = box ? box.value : '';
    if (!raw.trim()) { studioError('Paste a design tokens file, or load one from disk.'); return; }
    try {
      var res = await fetch('/api/skins/dtcg', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
        body: raw
      });
      var data = await res.json().catch(function () { return null; });
      if (!res.ok || !data || !data.ok) {
        studioError((data && data.error) || 'the tokens file could not be imported');
        return;
      }
      renderImportReport(data.matched, data.skipped);
      applyImportedTokens(data.tokens, data.fonts, 'Imported ' + (data.matched || []).length + ' design tokens.');
    } catch (e) { studioError(e.message); }
  }

  function readDTCGFile(input) {
    var file = input && input.files && input.files[0];
    if (!file) return;
    var reader = new FileReader();
    reader.onload = function () {
      var box = document.getElementById('skin-dtcg-json');
      if (box) box.value = String(reader.result || '');
    };
    reader.onerror = function () { studioError('Could not read that file.'); };
    reader.readAsText(file);
  }

  // importDraft opens any complete skin document as the Studio draft, the
  // handoff the Skin Coach uses for its auto-tuned proposal (#23049). The
  // draft is validated immediately; saving still needs the person's click.
  function importDraft(doc, meta) {
    if (!doc || typeof doc !== 'object') return;
    studio.currentDoc = null;
    studio.draft = clone(doc);
    studio.agent.label = (meta && meta.source) || 'import';
    if (studio.mounted && studio.root) {
      renderStudio();
      validateDraft();
    }
  }

  function renderStudio() {
    if (!studio.root || !studio.draft) return;
    studio.root.innerHTML = '<div class="skin-studio-head"><div><div class="skin-studio-title">Skin Studio</div>'
      + '<div class="skin-studio-sub">Change colours, fonts, density, layout, widgets and charts. Saved skins follow you across devices; section layout can differ by device.</div></div>'
      + '<div class="skin-actions"><button type="button" class="hv-btn btn-secondary btn-sm" data-skin-act="new">New</button>'
      + '<button type="button" class="hv-btn btn-secondary btn-sm" data-skin-act="duplicate">Duplicate</button>'
      + '<button type="button" class="hv-btn btn-secondary btn-sm" data-skin-act="reset">Reset</button>'
      + '<button type="button" class="hv-btn btn-secondary btn-sm" data-skin-act="export">Export</button></div></div>'
      + deckHTML() + studioHTML() + agentHTML() + importHTML()
      + '<div class="skin-actions"><button type="button" class="hv-btn btn-secondary btn-sm" data-skin-act="save">Save</button>'
      + '<button type="button" class="hv-btn btn-primary btn-sm" data-skin-act="save-apply">Save and apply</button>'
      + '<button type="button" class="hv-btn btn-secondary btn-sm" data-skin-act="apply-device">Apply to this device only</button>'
      + '<span class="skin-hint">Saved skins are validated server side; a digest records the exact document.</span></div>';
    paintSwatches();
    renderProblems();
    renderPreview();
    renderDiff();
  }

  function paintSwatches() {
    if (!studio.root) return;
    Array.prototype.forEach.call(studio.root.querySelectorAll('[data-skin-swatch]'), function (el) {
      var color = el.getAttribute('data-skin-swatch') || '';
      if (/^#([0-9a-f]{3,8})$/i.test(color) || /^(rgb|hsl)a?\(/i.test(color)) el.style.backgroundColor = color;
    });
  }

  // ── Actions ───────────────────────────────────────────────────────────
  async function loadDocument(id) {
    var res = await fetch('/api/skins/document?id=' + encodeURIComponent(id), { headers: { 'Accept': 'application/json' } });
    var data = await res.json().catch(function () { return null; });
    if (!res.ok || !data || !data.document) throw new Error((data && data.error) || 'could not load the skin');
    return data.document;
  }

  async function edit(id) {
    if (String(id || '').indexOf('hive/') === 0) {
      // Built-ins are read-only; changing one starts a personal copy.
      duplicate(id);
      return;
    }
    try {
      studio.currentDoc = clone(await loadDocument(id));
      studio.draft = clone(studio.currentDoc);
      renderStudio();
      validateDraft();
    } catch (e) { studioError(e.message); }
  }

  function newSkin() {
    studio.currentDoc = null;
    studio.draft = blankDoc();
    renderStudio();
    validateDraft();
  }

  function duplicate(id) {
    var source = id ? (payload().skins || []).filter(function (s) { return s.id === id; })[0] : null;
    var work = source ? loadDocument(id) : Promise.resolve(studio.draft || blankDoc());
    work.then(function (doc) {
      var copy = clone(doc);
      var base = String(copy.metadata.id || '').split('/').pop() || 'skin';
      copy.metadata.name = (copy.metadata.name || 'Skin') + ' copy';
      copy.metadata.id = userID() + '/' + base.slice(0, 40) + '-copy';
      copy.metadata.version = '1.0.0';
      delete copy.digest;
      studio.currentDoc = null;
      studio.draft = copy;
      renderStudio();
      validateDraft();
    }).catch(function (e) { studioError(e.message); });
  }

  function reset() {
    if (studio.currentDoc) studio.draft = clone(studio.currentDoc);
    else studio.draft = blankDoc();
    renderStudio();
    validateDraft();
  }

  function exportSkin() {
    if (!studio.draft) return;
    var body = studio.canonical || JSON.stringify(studio.draft, null, 2);
    var box = document.getElementById('skin-agent-json');
    if (box) {
      box.value = body;
      try { box.scrollIntoView({ block: 'center' }); } catch (e) {}
    }
    var done = function () { if (typeof showToast === 'function') showToast('Skin JSON ready to copy', 'success'); };
    if (navigator.clipboard && navigator.clipboard.writeText) navigator.clipboard.writeText(body).then(done).catch(function () { done(); });
    else done();
  }

  async function save(select, scope) {
    if (!studio.draft || studio.busy) return;
    studio.busy = true;
    try {
      var res = await fetch('/api/skins', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
        body: JSON.stringify({ document: studio.draft, select: select === true, scope: scope || 'person', device: window.hiveSkinDeviceClass ? window.hiveSkinDeviceClass() : 'desktop' })
      });
      var data = await res.json().catch(function () { return null; });
      if (!res.ok || !data || !data.ok) {
        studio.problems = (data && data.problems) || [];
        renderProblems();
        studioError((data && data.error) || 'the skin was not saved');
        return;
      }
      studio.currentDoc = clone(studio.draft);
      if (data.digest) studio.draft.digest = data.digest;
      if (window.hiveSkinRefresh) await window.hiveSkinRefresh();
      renderStudio();
      validateDraft();
    } catch (e) {
      studioError(e.message);
    } finally {
      studio.busy = false;
    }
  }

  async function applySkin(id, scope) {
    try {
      if (window.hiveSkinChooseSkin) await window.hiveSkinChooseSkin(id, scope || 'person');
    } catch (e) { studioError(e.message); }
  }

  function studioError(message) {
    if (typeof showToast === 'function') showToast(message, 'error');
    var box = document.getElementById('skin-problems');
    if (box) box.innerHTML = '<div class="skin-inline-error">' + ESC(message) + '</div>';
  }

  // ── Agent-assisted authoring ──────────────────────────────────────────
  async function loadContract() {
    try {
      var res = await fetch('/api/skins/authoring', { headers: { 'Accept': 'application/json' } });
      var data = await res.json();
      if (!res.ok) throw new Error(data.error || 'could not load the authoring contract');
      studio.agent.prompt = data.prompt || '';
      studio.agent.schema = data.schema || null;
      var box = document.getElementById('skin-agent-prompt');
      if (box) box.value = studio.agent.prompt;
    } catch (e) { studioError(e.message); }
  }

  function agentJSON() {
    var box = document.getElementById('skin-agent-json');
    return box ? box.value : '';
  }

  async function agentValidate() {
    var raw = agentJSON();
    var doc;
    try { doc = JSON.parse(raw); } catch (e) { studioError('The pasted JSON is not valid: ' + e.message); return; }
    try {
      var data = await postPreview(doc);
      studio.problems = data.problems || [];
      studio.valid = data.ok === true;
      studio.css = data.css || studio.css;
      studio.layouts = data.layouts || studio.layouts;
      studio.digest = data.digest || '';
      studio.canonical = data.canonical || '';
      studio.agent.validated = data.ok === true;
      studio.agent.doc = doc;
      renderProblems();
      renderPreview();
      var applyBtn = studio.root && studio.root.querySelector('[data-skin-act="agent-apply"]');
      if (applyBtn) applyBtn.disabled = !studio.agent.validated;
      showAgentDiff(doc);
    } catch (e) { studioError(e.message); }
  }

  function showAgentDiff(doc) {
    if (!doc) {
      try { doc = JSON.parse(agentJSON()); } catch (e) { studioError('The pasted JSON is not valid: ' + e.message); return; }
    }
    var box = document.getElementById('skin-diff');
    if (!box) return;
    var lines = diffLines(studio.currentDoc || blankDoc(), doc);
    box.innerHTML = lines.length
      ? lines.slice(0, 400).map(function (line) {
        var cls = line.kind === 'add' ? 'skin-diff-add' : line.kind === 'del' ? 'skin-diff-del' : 'skin-diff-chg';
        return '<div class="skin-diff-row ' + cls + '">' + ESC(line.text) + '</div>';
      }).join('')
      : '<div class="skin-diff-row">The agent document matches the saved skin.</div>';
  }

  async function agentApply() {
    if (!studio.agent.validated || !studio.agent.doc) {
      studioError('Validate the agent document first.');
      return;
    }
    try {
      var res = await fetch('/api/skins', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
        body: JSON.stringify({ document: studio.agent.doc, select: true, scope: 'person', device: window.hiveSkinDeviceClass ? window.hiveSkinDeviceClass() : 'desktop' })
      });
      var data = await res.json().catch(function () { return null; });
      if (!res.ok || !data || !data.ok) {
        studio.problems = (data && data.problems) || [];
        studio.agent.validated = false;
        renderProblems();
        studioError((data && data.error) || 'the agent skin was not applied');
        return;
      }
      studio.agent.validated = false;
      studio.currentDoc = clone(studio.agent.doc);
      studio.draft = clone(studio.agent.doc);
      if (window.hiveSkinRefresh) await window.hiveSkinRefresh();
      renderStudio();
      validateDraft();
    } catch (e) { studioError(e.message); }
  }

  function readAgentFile(input) {
    var file = input && input.files && input.files[0];
    if (!file) return;
    var reader = new FileReader();
    reader.onload = function () {
      var box = document.getElementById('skin-agent-json');
      if (box) box.value = String(reader.result || '');
      studio.agent.validated = false;
    };
    reader.onerror = function () { studioError('Could not read that file.'); };
    reader.readAsText(file);
  }

  // ── Field binding ─────────────────────────────────────────────────────
  function setToken(name, value) {
    var tokens = ensurePath(studio.draft, 'spec.theme.tokens', {});
    if (String(value || '').trim() === '') delete tokens[name];
    else tokens[name] = value;
  }

  function onInput(e) {
    var el = e.target.closest('[data-skin-act]');
    if (!el) return;
    var act = el.getAttribute('data-skin-act');
    if (act === 'meta') {
      var field = el.getAttribute('data-skin-id');
      if (field) studio.draft.metadata[field] = el.value;
    } else if (act === 'token' || act === 'token-color') {
      setToken(el.getAttribute('data-skin-id'), el.value);
    } else if (act === 'font') {
      ensurePath(studio.draft, 'spec.theme.fonts', {})[el.getAttribute('data-skin-id')] = el.value;
    } else if (act === 'feel') {
      ensurePath(studio.draft, 'spec.feel', {})[el.getAttribute('data-skin-id')] = el.value;
    } else if (act === 'type-scale') {
      ensurePath(studio.draft, 'spec.feel', {}).type_scale = parseFloat(el.value) || 1;
    } else if (act === 'widget-chart' || act === 'widget-range') {
      var widgets = ensurePath(layoutFor(studio.device), 'widgets', {});
      var key = el.getAttribute('data-skin-id');
      var widget = widgets[key] || (widgets[key] = {});
      var prop = act === 'widget-chart' ? 'chart' : 'range';
      if (el.value) widget[prop] = el.value;
      else delete widget[prop];
      if (!Object.keys(widget).length) delete widgets[key];
    } else if (act === 'chart-slot') {
      var defaults = ensurePath(studio.draft, 'spec.charts', {}).defaults || (studio.draft.spec.charts.defaults = {});
      if (el.value) defaults[el.getAttribute('data-skin-id')] = el.value;
    } else if (act === 'chart-gridlines') {
      ensurePath(studio.draft, 'spec.charts', {}).gridlines = el.value;
    } else if (act === 'chart-curve') {
      ensurePath(studio.draft, 'spec.charts', {}).curve = el.value;
    } else {
      return;
    }
    schedulePreview();
  }

  function onClick(e) {
    var el = e.target.closest('[data-skin-act]');
    if (!el) return;
    var act = el.getAttribute('data-skin-act');
    var id = el.getAttribute('data-skin-id');
    switch (act) {
      case 'apply': applySkin(id, 'person'); break;
      case 'edit': edit(id); break;
      case 'duplicate': duplicate(id); break;
      case 'new': newSkin(); break;
      case 'reset': reset(); break;
      case 'export': exportSkin(); break;
      case 'save': save(false); break;
      case 'save-apply': save(true); break;
      case 'apply-device': save(true, 'device'); break;
      case 'device': studio.device = el.getAttribute('data-skin-device'); renderStudio(); break;
      case 'move': moveSection(parseInt(el.getAttribute('data-skin-index'), 10), parseInt(el.getAttribute('data-skin-dir'), 10)); break;
      case 'hide': toggleHide(id, el.checked); break;
      case 'only': layoutFor(studio.device).only = el.checked; schedulePreview(); break;
      case 'agent-prompt': loadContract(); break;
      case 'agent-copy': copyPrompt(); break;
      case 'agent-validate': agentValidate(); break;
      case 'agent-diff': showAgentDiff(null); break;
      case 'agent-apply': agentApply(); break;
      case 'palette-import': importPalette(); break;
      case 'dtcg-import': importDTCG(); break;
      default: break;
    }
  }

  function onChange(e) {
    var el = e.target.closest('[data-skin-act]');
    if (!el) return;
    if (el.getAttribute('data-skin-act') === 'hide') {
      toggleHide(el.getAttribute('data-skin-id'), el.checked);
    } else if (el.getAttribute('data-skin-act') === 'only') {
      layoutFor(studio.device).only = el.checked;
      renderStudio();
      schedulePreview();
    } else {
      onInput(e);
    }
  }

  function moveSection(index, dir) {
    var layout = layoutFor(studio.device);
    var order = Array.isArray(layout.order) && layout.order.length ? layout.order.slice() : sectionIDs();
    var next = index + dir;
    if (index < 0 || next < 0 || index >= order.length || next >= order.length) return;
    var tmp = order[index];
    order[index] = order[next];
    order[next] = tmp;
    layout.order = order;
    renderStudio();
    schedulePreview();
  }

  function toggleHide(id, hidden) {
    var layout = layoutFor(studio.device);
    var hide = Array.isArray(layout.hide) ? layout.hide.slice() : [];
    var at = hide.indexOf(id);
    if (hidden && at < 0) hide.push(id);
    if (!hidden && at >= 0) hide.splice(at, 1);
    layout.hide = hide;
    schedulePreview();
  }

  function copyPrompt() {
    if (!studio.agent.prompt) { loadContract().then(copyPrompt); return; }
    var done = function () { if (typeof showToast === 'function') showToast('Prompt copied', 'success'); };
    if (navigator.clipboard && navigator.clipboard.writeText) navigator.clipboard.writeText(studio.agent.prompt).then(done).catch(function () {});
  }

  // ── Mount ─────────────────────────────────────────────────────────────
  function mount() {
    var root = document.getElementById('skin-studio-root');
    if (!root) return;
    studio.root = root;
    studio.mounted = true;
    studio.device = window.hiveSkinDeviceClass ? window.hiveSkinDeviceClass() : 'phone';
    if (studio.device !== 'phone' && studio.device !== 'tablet' && studio.device !== 'desktop') studio.device = 'desktop';
    if (window.__hiveSkinStudioPendingDraft) {
      // The Skin Coach (or any opener) stashed a draft before the Studio
      // mounted; it becomes the draft instead of the current selection.
      var pending = window.__hiveSkinStudioPendingDraft;
      window.__hiveSkinStudioPendingDraft = null;
      importDraft(pending, { source: 'coach' });
    } else if (!studio.draft) {
      var selected = payload().selection && payload().selection.id;
      if (selected) {
        edit(selected);
      } else {
        newSkin();
      }
    } else {
      renderStudio();
      validateDraft();
    }
    if (!root.getAttribute('data-skin-bound')) {
      root.setAttribute('data-skin-bound', '1');
      root.addEventListener('input', onInput);
      root.addEventListener('change', onChange);
      root.addEventListener('click', onClick);
      root.addEventListener('change', function (e) {
        if (!e.target) return;
        if (e.target.id === 'skin-agent-file') readAgentFile(e.target);
        if (e.target.id === 'skin-dtcg-file') readDTCGFile(e.target);
      });
    }
    if (!window.__hiveSkinStudioListening) {
      window.__hiveSkinStudioListening = true;
      document.addEventListener('hive-skin-applied', function () {
        if (studio.mounted && studio.root) renderStudio();
      });
    }
  }

  window.hiveSkinStudioMount = mount;
  window.hiveSkinStudioState = studio;
  window.hiveSkinStudioValidate = validateDraft;
  window.hiveSkinStudioImportDraft = importDraft;
  window.hiveSkinStudioUserID = userID;
})();
