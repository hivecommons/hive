// One section at a time (hivecommons/hive#27845): the layout that shows one
// dashboard section, chosen from the left menu, instead of one long page.
//
// The real sections and left menu are parsed out of the generated page into
// testdata/mini_dom.js, and the real scripts run on them: the boot parts, the
// scheduler (js/progressive.js), the timers, the view levels
// (js/experience.js), the skins (js/skins.js) and js/one-section.js itself.
// Scrolling and painting need a browser: src/scripts/dashboard-mobile-shots.mjs.
// Run: node --test src/pkg/dashboard/one_section.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { createDocument } = require('./testdata/mini_dom.js');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const js = f => fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8');
const css = fs.readFileSync(path.join(__dirname, 'static-src/css/one-section.css'), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '');
const fnSrc = (src, name) => {
  const begin = src.indexOf('function ' + name + '(');
  assert.ok(begin >= 0, name + ' not found');
  let depth = 0;
  for (let i = src.indexOf('{', begin); i < src.length; i++) {
    if (src[i] === '{') depth++;
    else if (src[i] === '}' && --depth === 0) return src.slice(begin, i + 1);
  }
  throw new Error(name + ' has no end');
};
const markup = (() => {
  const from = html.indexOf('<div id="hive-dashboard-root"'), to = html.indexOf('<!-- hive-kiosk-cta -->');
  assert.ok(from > 0 && to > from, 'page markup not found');
  return html.slice(from, to);
})();

const ALL = ['overview-section', 'governor', 'runs-section', 'pr-throughput-section', 'repos-section', 'activity-monitor-section', 'knowledge-section', 'inbox-section', 'calendar-section', 'meetings-section', 'review-queue-section', 'contributors-section', 'advisory-section', 'lifecycle-section', 'token-panel', 'cost-panel', 'acmm-eval-section', 'debug-section', 'audit-section', 'agents-section', 'agent-activity-section', 'faq-section'];
// The page's older listener for a changed address, which also calls ocNavigate.
const HASH_LISTENER = (() => {
  const src = js('shimmy-handlers.js'), from = src.indexOf("window.addEventListener('hashchange', function() {");
  assert.ok(from > 0, 'hashchange listener not found');
  return src.slice(from, src.indexOf('\n    });', from) + '\n    });'.length);
})();
const TEMPLATE = /var DASHBOARD_LAYOUT_TEMPLATE=\{main:\[([^\]]*)\]\}/.exec(html)[1].split(',').map(s => s.replace(/'/g, '').trim());
const KEY = 'hive.dashboard.oneSection';
const ON = JSON.stringify({ v: 1, on: true });
const LONG = JSON.stringify({ v: 1, on: false });
const settle = async () => { for (let i = 0; i < 20; i++) await Promise.resolve(); };

// The page: options are the address, what this browser has stored, the
// sections the viewer's level shows, and query flags of the other views.
function page(opts = {}) {
  const { document, MutationObserver, location, history, windowListeners, Element } = createDocument(markup, 'http://hive.test/' + (opts.at || ''));
  // js/layout.js names the sections and moves them into the root, in order.
  const root = document.getElementById('hive-dashboard-root');
  TEMPLATE.map(id => document.getElementById(id)).filter(Boolean).forEach(sec => { sec.setAttribute('data-dashboard-section', sec.id); root.appendChild(sec); });
  const store = Object.assign(opts.on === undefined ? {} : { [KEY]: opts.on ? ON : LONG }, opts.store);
  const log = { ran: [], toasts: [], tops: [], restored: [], closed: [], saidDom: '', idle: [], timers: [], frames: [], now: 0 };
  const window = Object.assign({
    localStorage: { getItem: k => (k in store ? store[k] : null), setItem: (k, v) => { store[k] = String(v); }, removeItem: k => { delete store[k]; }, get length() { return Object.keys(store).length; }, key: i => Object.keys(store)[i] },
    sessionStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    location, history, innerWidth: 1440, innerHeight: 900,
    addEventListener: (t, f) => { (windowListeners[t] = windowListeners[t] || []).push(f); }, removeEventListener() {},
    requestIdleCallback: fn => log.idle.push(fn),
    hiveURLWithHash: h => location.pathname + location.search + (h || ''),
    _hiveRole: 'owner',
  }, opts.window);
  const env = {
    window, document, location, history, MutationObserver, Element, console, URL,
    localStorage: window.localStorage,
    performance: { now: () => log.now, getEntriesByType: () => [] },
    requestAnimationFrame: fn => log.frames.push(fn),
    setTimeout: (fn, ms) => log.timers.push({ fn, ms }), clearTimeout: id => { if (log.timers[id - 1]) log.timers[id - 1].fn = null; },
    setInterval: () => 1, clearInterval() {},
    fetch: () => Promise.resolve({ ok: false, json: async () => ({}) }),
    CustomEvent: class { constructor(type, init) { this.type = type; Object.assign(this, init); } },
    log,
  };
  const layout = js('layout.js'), detail = js('agent-detail.js'), size = js('section-size.js');
  const layoutLine = name => layout.split('\n').find(l => l.trim().startsWith('function ' + name + '('));
  const src = `
    ${js('dashboard-prefs.js')}\n${js('one-section-boot.js')}
    ${js('section-boot.js')}
    ${js('progressive.js')}
    ${js('history-sparklines.js').slice(js('history-sparklines.js').indexOf('const DASHBOARD_INTERVALS'), js('history-sparklines.js').indexOf('let historyData'))}
    var DASHBOARD_HIDDEN_SECTIONS_KEY = 'hive.dashboard.hiddenSections';
    ${['dashboardAliasSectionId', 'dashboardLayoutCardName'].map(layoutLine).join('\n')}
    let viewerHid = new Set();
    function dashboardSectionHidden(id) { return viewerHid.has(id); }
    function dashboardSetSectionHidden(id, on) { if (on) viewerHid.add(id); else viewerHid.delete(id); const el = document.getElementById(id); if (el) el.classList.toggle('dashboard-section-hidden', on); }
    function dashboardFeatureSectionHidden(id) { return id === 'nous-section'; }
    function experimentLabEnabled() { return false; } function experimentLabOffLine(show) { log.offLine = show; }
    function dashboardLayoutAnnounce(t) { log.said = t; }
    let _ocSelectedAgent = null;
    function ocStopPanePoll() {} function ocStartPanePoll() {} function ocUpdateFocusedState() {}
    function ocRenderAgentDetail() { const d = document.getElementById('oc-agent-detail'); if (d && _ocSelectedAgent) d.classList.add('active'); }
    function overviewProjectFilterKeyFromURL() { return ''; }
    ${fnSrc(detail, '_ocSectionFromHash')}
    ${fnSrc(detail, 'ocSelectAgent')}
    ${fnSrc(detail, 'ocNavigate')}
    function showToast(text, kind, o) { log.toasts.push({ text, kind, o }); }
    function openSkinCoach() {}
    const SECTION_ANCHOR_MIN_DELTA_PX = 1, _anchors = new Map();
    let readerScrolledAt = -Infinity, populated = true;
    function sectionReaderScrolledAt() { return readerScrolledAt; }
    function dashboardPopulated() { return populated; }
    function sectionToTop(el) { log.tops.push(el.id); el.scrollTop = 0; }
    function sectionAnchorOf(el) { return el.scrollTop > 0 ? { top: el.scrollTop, block: null, off: 0 } : null; }
    function sectionAnchorRestore(el, place) { log.restored.push([el.id, place.top]); if (el.sticky) return true; el.scrollTop = Math.min(place.top, el.scrollHeight - el.clientHeight); return el.scrollTop === place.top; }
    function dashboardPlaceRows() { return [{ key: 'o/hive#7', off: 12 }]; }
    function hamViewPinPanel() { return null; } function hamViewPinDrop() { log.pinDropped = true; } function hamViewPinCapture() {} function hamViewPinFree() { log.pinFreed = true; }
    function stageTrackerCloseMenu() { log.closed.push('row menu'); } function stageTrackerCloseDecisionPop() { log.closed.push('decision'); }
    function stageTrackerTrainPopClose() { log.closed.push('train'); } function closeYourTurnMenu() { log.closed.push('your turn'); } function hideConfigTooltip() { log.closed.push('tooltip'); }
    function hamMergedToggle() { log.closed.push('merged'); } function hamQueueToggle() { log.closed.push('queue'); }
    ${fnSrc(js('config-dialog.js'), 'hiveOverlayIsOpen')}
    const getComputedStyle = el => ({ display: el.style.display || 'block' });
    function closeOverviewChartSettings() { document.getElementById('overview-chart-settings-overlay').classList.add('hidden'); }
    function closeStageTrackerSettings() { document.getElementById('activity-monitor-settings-overlay').classList.add('hidden'); }
    function closeNousConfig() {}
    function esc(s) { return String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'); }
    function setIfChanged(el, h) { if (el && el.innerHTML !== h) el.innerHTML = h; }
    function formatNumber(n) { return String(n); }
    let _stageTracker = null, _stageTrackerFilter = { health: '' }, _reviewQueueTotal = 0;
    function stageTrackerYourTurn(d) { return d.your_turn; } function showYourTurn(which) { log.ran.push('your-turn=' + which); } function stageTrackerWaitKindWords(k) { return 'needs ' + k; }
    function overviewSidebarBadgeSync() { log.ran.push('badge:overview'); } function governorSidebarBadgeSync() { log.ran.push('badge:governor'); } function runsSidebarBadgeSync() { log.ran.push('badge:runs'); }
    function dashboardRunsFromStatus() { return []; }
    function hamFilter(k, v) { log.ran.push('filter:' + k + '=' + v); _stageTrackerFilter[k] = v; }
    window._lastStatus = ${JSON.stringify(opts.status === undefined ? { hiveId: 'h', acmmLevel: 6 } : opts.status)};
    ${js('experience.js')}
    ${js('skins.js')}
    if (${JSON.stringify(opts.visible === undefined ? ALL : opts.visible)}) hiveSetExperienceMatrix({ sections: ${JSON.stringify(ALL)}, layers: [{ level: 6, tier: 'beginner', visibleSections: ${JSON.stringify(opts.visible || ALL)} }] });
    if (window._lastStatus) hiveApplyExperienceLayer(window._lastStatus);
    function hiveSkinSectionHidden(id) { return window.hiveSkinSectionHidden(id); }
    ${js('one-section.js')}
    var _overviewProjectFilterKey, _overviewProjectFilterCount; function repaintReposForWidth() {}
    ${HASH_LISTENER}
    return {
      window, document, log, store: null,
      navigate: ocNavigate, agent: ocSelectAgent, schedule: dashboardScheduleWork, draw: dashboardRenderSection, interval: dashboardSetInterval, runInterval: dashboardRunInterval,
      defer: oneSectionDefer, available: oneSectionAvailable, pages: oneSectionPages, current: oneSectionCurrent, due: oneSectionDue, gated: oneSectionGated, toggle: oneSectionToggle, setting: oneSectionSettingChange, settingHtml: renderOneSectionSetting,
      bring: oneSectionBringFor, saveNow: oneSectionPlaceSave, overview: oneSectionOverview, counts: oneSectionCounts, health: oneSectionHealth, active: oneSectionActive, parse: oneSectionPlacesParse, sync: oneSectionSync,
      level: ids => { hiveSetExperienceMatrix({ sections: ${JSON.stringify(ALL)}, layers: [{ level: 6, tier: 'beginner', visibleSections: ids }] }); hiveApplyExperienceLayer({ hiveId: 'h', acmmLevel: 6 }); },
      status: s => { window._lastStatus = s; hiveApplyExperienceLayer(s); }, noMatrix: () => { _experienceMatrix = null; },
      set tracker(d) { _stageTracker = d; }, set scrolledAt(t) { readerScrolledAt = t; }, set populated(v) { populated = v; },
      hide: dashboardSetSectionHidden, ready: () => { _dashboardBackgroundReady = true; },
    };`;
  const names = Object.keys(env);
  const api = new Function(...names, src)(...names.map(n => env[n]));
  api.store = store; api.location = location; api.history = history;
  api.$ = id => document.getElementById(id);
  api.shown = () => document.querySelectorAll('#hive-dashboard-root > [data-dashboard-section]').filter(s => !s.hidden).map(s => s.id);
  api.menu = () => document.querySelectorAll('.oc-nav-item[data-section]').filter(a => !a.hidden && !a.classList.contains('one-nav-off') && !a.classList.contains('xp-nav-hidden')).map(a => a.getAttribute('data-section'));
  // Run the scheduler until it has nothing left that may run.
  api.work = async () => { for (let i = 0; i < 60; i++) { const fn = log.idle.shift(); if (fn) fn(); await settle(); } };
  return api;
}
async function open(opts) {
  const p = page(opts);
  await settle();
  return p;
}

test('an address opens its section, and only that one is there', async () => {
  const p = await open({ at: '#section-inbox-section' });
  assert.deepEqual(p.shown(), ['inbox-section']);
  assert.equal(p.location.hash, '#section-inbox-section');
  assert.equal(p.document.documentElement.getAttribute('data-one-section'), 'inbox-section');
  p.navigate('repos-section');
  assert.deepEqual(p.shown(), ['repos-section'], 'the others have the hidden attribute, not only a style');
  assert.equal(p.location.hash, '#section-repos-section');
});
test('no section in the address, an unknown one and a short name', async () => {
  assert.deepEqual((await open()).shown(), ['overview-section']);
  const unknown = await open({ at: '#section-not-a-section' });
  assert.deepEqual(unknown.shown(), ['overview-section']);
  assert.equal(unknown.location.hash, '#section-overview-section');
  assert.deepEqual((await open({ at: '#review-queue' })).shown(), ['review-queue-section']);
  assert.deepEqual((await open({ at: '#settings/project.description' })).shown(), ['overview-section'], 'an address that opens a dialog opens it over Overview');
  assert.deepEqual((await open({ at: '?filter=waiting-on-you' })).shown(), ['activity-monitor-section'], 'a notification link');
});
test('a link to the Experiment Lab while it is switched off says so (hivecommons/hive#28946)', async () => {
  const p = await open();
  p.navigate('nous-section');
  assert.deepEqual(p.shown(), ['overview-section']);
  assert.equal(p.log.offLine, true, 'the switched-off line is asked for');
  assert.deepEqual(p.log.toasts, [], 'and nobody is told their view hides it');
});
test('the release channel bar is on Overview and on no other page (hivecommons/hive#28335)', async () => {
  // The rule as the generated page has it, asked of the real bar.
  const rule = /([^{}]*#release-status) \{ display: none; \}/.exec(html.replace(/\/\*[\s\S]*?\*\//g, ''));
  assert.ok(rule, 'no rule hides the bar');
  const visible = p => {
    const bar = p.$('release-status');
    bar.hidden = false; // renderReleaseStatus has drawn it
    return !bar.matches(rule[1].trim());
  };
  for (const at of ['', '#section-overview-section', '#settings/project.description']) assert.equal(visible(await open({ at })), true, 'opened at "' + at + '"');
  for (const at of ['#section-activity-monitor-section', '#section-governor', '#section-pr-throughput-section', '#section-lifecycle-section', '?filter=waiting-on-you']) assert.equal(visible(await open({ at })), false, 'a direct link to ' + at);
  assert.equal(visible(page({ at: '#section-runs-section' })), false, 'from the first paint');
  const p = await open();
  for (const id of ['governor', 'activity-monitor-section', 'runs-section']) {
    p.navigate(id);
    assert.equal(visible(p), false, id);
    p.navigate('overview-section');
    assert.equal(visible(p), true, 'Overview after ' + id);
  }
  p.history.back();
  assert.equal(visible(p), false, 'back to Runs');
  p.history.forward();
  assert.equal(visible(p), true, 'forward to Overview');
  assert.equal(visible(await open({ on: false, at: '#section-governor' })), true, 'the long page has no pages to hide it on');
});
test('back and forward go between sections; a followed link opens at the top', async () => {
  const p = await open({ at: '#section-inbox-section' });
  p.$('inbox-section').scrollTop = 300;
  p.navigate('repos-section'); p.navigate('cost-panel');
  p.history.back();
  assert.deepEqual(p.shown(), ['repos-section']);
  p.history.back();
  assert.deepEqual(p.shown(), ['inbox-section']);
  assert.equal(p.$('inbox-section').scrollTop, 300, 'back returns to where the reader was');
  p.history.forward();
  assert.deepEqual(p.shown(), ['repos-section']);
  p.log.tops.length = 0;
  p.history.follow('#section-inbox-section');
  assert.deepEqual(p.shown(), ['inbox-section']);
  assert.deepEqual(p.log.tops, ['inbox-section']);
  p.history.follow('#settings/project.description');
  assert.deepEqual(p.shown(), ['inbox-section'], 'a dialog opens over the section that is there');
});
test('a section the viewer\'s level hides is not reachable by any way (hivecommons/hive#27820)', async () => {
  const visible = ALL.filter(id => id !== 'audit-section');
  const p = await open({ at: '#section-audit-section', visible });
  assert.deepEqual(p.shown(), ['overview-section'], 'a reload or a shared link');
  assert.equal(p.location.hash, '#section-overview-section');
  p.navigate('audit-section');
  assert.deepEqual(p.shown(), ['overview-section'], 'a click from somewhere else on the page');
  assert.match(p.log.toasts.at(-1).text, /does not show Audit log/);
  assert.ok(!p.menu().includes('audit-section'), 'no menu entry');
  p.history.follow('#section-audit-section');
  assert.deepEqual(p.shown(), ['overview-section']);
});
test('before the level is known the last visit decides, and a section that turns out to be there is opened', async () => {
  const last = { 'hive.dashboard.oneSectionLast': JSON.stringify({ v: 1, ids: ['overview-section', 'inbox-section'] }) };
  const p = await open({ at: '#section-audit-section', status: null, visible: null, store: last });
  assert.deepEqual(p.shown(), ['overview-section'], 'not shown for a moment and then taken away');
  p.status({ hiveId: 'h', acmmLevel: 6 }); p.level(ALL); await settle();
  assert.deepEqual(p.shown(), ['audit-section'], 'the address asked for it and this viewer has it');
  const q = await open({ at: '#section-inbox-section', status: null, visible: null, store: last });
  assert.deepEqual(q.shown(), ['inbox-section']);
  q.status({ hiveId: 'h', acmmLevel: 6 }); q.level(['overview-section', 'activity-monitor-section']); await settle();
  assert.deepEqual(q.shown(), ['overview-section'], 'the level says it is not');
});
test('PR timeline is a page of its own inside the Advisory section', async () => {
  const p = await open();
  p.navigate('lifecycle-section');
  assert.deepEqual(p.shown(), ['advisory-section']);
  assert.equal(p.document.documentElement.getAttribute('data-one-part'), 'lifecycle-section');
  assert.equal(p.location.hash, '#section-lifecycle-section');
  p.navigate('advisory-section');
  assert.equal(p.document.documentElement.getAttribute('data-one-part'), null);
});
test('an agent of the left menu is a page, and back leaves it', async () => {
  const p = await open({ at: '#section-inbox-section' });
  p.agent('scanner');
  assert.deepEqual(p.shown(), []);
  assert.equal(p.location.hash, '#scanner');
  p.history.back();
  assert.deepEqual(p.shown(), ['inbox-section']);
  p.history.forward();
  assert.deepEqual(p.shown(), []);
  assert.ok(p.$('oc-agent-detail').classList.contains('active'));
});

test('an address that names no agent the hive has opens Overview', async () => {
  const p = await open({ at: '#no-such-thing', window: { _lastAgents: [{ name: 'scanner' }] } });
  p.sync(); await settle();
  assert.deepEqual(p.shown(), ['overview-section']);
  assert.equal(p.location.hash, '#section-overview-section');
  const q = await open({ at: '#scanner', window: { _lastAgents: [{ name: 'scanner' }] } });
  q.sync(); await settle();
  assert.deepEqual(q.shown(), []);
});

test('a hidden section loads and draws nothing; the header\'s loaders keep running', async () => {
  const p = await open({ at: '#section-inbox-section' });
  p.ready();
  const ran = [];
  for (const key of ['cost', 'audit-log', 'review-queue', 'stage-tracker', 'version-check', 'approvals']) p.schedule(key, () => { ran.push(key); });
  p.draw('repos', ['repos-section', 'overview-section'], () => ran.push('draw repos'));
  p.draw('inbox', ['inbox-section'], () => ran.push('draw inbox'));
  await p.work();
  assert.deepEqual(ran.sort(), ['approvals', 'draw inbox', 'stage-tracker', 'version-check'], 'only the section on screen, the "Your turn" count, the upgrade check');
  ran.length = 0;
  p.navigate('cost-panel');
  await p.work();
  assert.deepEqual(ran, ['cost'], 'what waited runs when its section is shown');
});
test('a timer of a hidden section does not run; a shown section refreshes at once', async () => {
  const p = await open({ at: '#section-inbox-section' });
  p.ready();
  let cost = 0, customers = 0;
  const costTimer = p.interval('cost', () => { cost++; }, 60000);
  const customersTimer = p.interval('customers', () => { customers++; }, 60000);
  p.runInterval(costTimer); p.runInterval(costTimer); p.runInterval(customersTimer);
  await p.work();
  assert.equal(cost + customers, 0);
  p.navigate('cost-panel');
  assert.ok(p.$('cost-panel').classList.contains('one-section-loading'), 'its data never came: the loading placeholder');
  assert.equal(p.$('cost-panel').getAttribute('aria-busy'), 'true');
  await p.work();
  assert.equal(cost, 1, 'one refresh, however many ticks went by');
  assert.ok(!p.$('cost-panel').classList.contains('one-section-loading'));
  p.navigate('inbox-section'); p.navigate('cost-panel');
  assert.ok(!p.$('cost-panel').classList.contains('one-section-loading'), 'data younger than its refresh interval is shown as it is');
});
test('due loaders and stale data, by age', async () => {
  const p = await open();
  const got = p.due([{ key: 'just', period: 1000, ranAt: 9900 }, { key: 'fresh', period: 60000, ranAt: 5000 }, { key: 'old', period: 1000, ranAt: 5000 }, { key: 'never', period: 1000, ranAt: 0 }], 10000, 2000);
  assert.deepEqual(got, { run: ['fresh', 'old', 'never'], stale: ['old', 'never'] });
  assert.deepEqual(p.due(null, 1, 1), { run: [], stale: [] });
});
test('a draw asked for while the section is away happens once, when it is shown', async () => {
  const p = await open({ at: '#section-inbox-section' });
  let drew = 0;
  assert.equal(p.defer('contributors-section', 'contributors', () => { drew++; }), true);
  assert.equal(p.defer('contributors-section', 'contributors', () => { drew++; }), true);
  assert.equal(p.defer('inbox-section', 'inbox', () => {}), false, 'the section on screen draws itself');
  p.navigate('contributors-section');
  assert.equal(drew, 1);
});
test('the menu counts are kept from the status frame while their sections are away', async () => {
  const p = await open({ at: '#section-inbox-section' });
  p.counts({ repos: [] });
  assert.deepEqual(p.log.ran, ['badge:overview', 'badge:governor', 'badge:runs']);
});

test('the left menu opens a section at its top; back and a reload return to its own place', async () => {
  const p = await open({ at: '#section-inbox-section' });
  p.$('inbox-section').scrollTop = 420;
  p.navigate('repos-section');
  p.$('repos-section').scrollTop = 90;
  p.log.tops.length = 0;
  p.navigate('inbox-section');
  assert.deepEqual(p.log.tops, ['inbox-section']);
  assert.equal(p.$('inbox-section').scrollTop, 0);
  p.history.back();
  assert.equal(p.$('repos-section').scrollTop, 90, 'each section has a place of its own');
  p.navigate('repos-section');
  assert.equal(p.$('repos-section').scrollTop, 0, 'a click on the open section goes to its top');
  p.$('repos-section').scrollTop = 77; p.saveNow();
  const again = await open({ at: '#section-repos-section', store: { 'hive.dashboard.oneSectionPlaces': p.store['hive.dashboard.oneSectionPlaces'] } });
  assert.equal(again.$('repos-section').scrollTop, 77, 'a reload, or an upgrade restart');
});
test('back to the monitor lets go of its stay-at-the-top, which the menu click had set', async () => {
  const p = await open({ at: '#section-activity-monitor-section' });
  p.$('activity-monitor-section').scrollTop = 240;
  p.navigate('faq-section'); p.log.pinFreed = false;
  p.history.back();
  assert.equal(p.log.pinFreed, true);
  assert.equal(p.$('activity-monitor-section').scrollTop, 240);
});
test('a section whose top block is a sticky bar still goes back to its position', async () => {
  const p = await open({ at: '#section-inbox-section' });
  const sec = p.$('inbox-section');
  sec.scrollTop = 240; sec.sticky = true;
  p.navigate('faq-section'); sec.scrollTop = 0;
  p.history.back();
  assert.equal(sec.scrollTop, 240);
});
test('after a reload the place is held until the content is there, and the reader ends it', async () => {
  const store = { 'hive.dashboard.oneSectionPlaces': JSON.stringify({ v: 1, places: { 'repos-section': { top: 500 } } }) };
  const p = await open({ at: '#section-repos-section', store });
  const sec = p.$('repos-section');
  p.navigate('inbox-section'); p.populated = false; sec.scrollHeight = 600;
  sec.scrollTop = 0; p.log.frames.length = 0;
  p.history.back();
  assert.equal(sec.scrollTop, 100, 'as far as it goes for now');
  sec.scrollHeight = 5000; p.log.frames.shift()();
  assert.equal(sec.scrollTop, 500, 'then where the reader was');
  sec.scrollTop = 40; p.log.now = 10; p.scrolledAt = 10; p.log.frames.shift()();
  assert.equal(sec.scrollTop, 40, 'the reader scrolled: nothing moves them again');
  assert.equal(p.log.frames.length, 0);
});
test('stored places: malformed ones are dropped', async () => {
  const p = await open();
  assert.deepEqual(p.parse(null), {});
  assert.deepEqual(p.parse({ v: 1, places: { a: { top: 'x' }, b: { top: -3 }, c: { top: 5, rows: [null, { key: 'k', off: 2 }] } } }), { c: { top: 5, off: 0, block: null, rows: [{ key: 'k', off: 2 }] } });
});

test('a switch moves the focus to the heading without scrolling and says so', async () => {
  const p = await open();
  assert.equal(p.document.activeElement, null, 'a load takes no focus');
  p.navigate('inbox-section');
  const at = p.document.activeElement;
  assert.ok(p.$('inbox-section').contains(at));
  assert.deepEqual(at.focusedWith, { preventScroll: true });
  assert.equal(p.log.said, 'Showing Inbox.');
});
test('the left menu marks the current section and works from the keyboard', async () => {
  const p = await open({ at: '#section-inbox-section' });
  const item = id => p.document.querySelector('.oc-nav-item[data-section="' + id + '"]');
  assert.equal(item('inbox-section').getAttribute('aria-current'), 'page');
  assert.equal(p.document.querySelectorAll('.oc-nav-item.active').length, 1);
  assert.equal(item('repos-section').getAttribute('tabindex'), '0');
  let clicked = 0;
  item('repos-section').addEventListener('click', () => { clicked++; });
  item('repos-section').dispatchEvent({ type: 'keydown', key: 'Enter', preventDefault() {} });
  assert.equal(clicked, 1);
  const phone = p.document.querySelector('.oc-bottom-bar-item[data-section="activity-monitor-section"]');
  p.navigate('activity-monitor-section');
  assert.ok(phone.classList.contains('active'), 'the phone\'s bottom bar marks it too');
});
test('the page\'s own hiding of a section is kept apart from this layout\'s', async () => {
  const p = await open({ at: '#section-inbox-section' });
  const sec = p.$('pr-throughput-section');
  p.navigate('pr-throughput-section');
  assert.equal(sec.hidden, true, 'it has no data yet');
  assert.match(p.$('one-section-note').textContent, /Throughput/);
  assert.equal(p.$('one-section-note').hidden, false);
  p.navigate('inbox-section');
  sec.hidden = false; await settle();
  assert.equal(sec.hidden, true, 'its data arrived while it is away: still not on screen');
  p.navigate('pr-throughput-section');
  assert.equal(sec.hidden, false);
  assert.equal(p.$('one-section-note').hidden, true);
});

// ---- the line that stands in for a section (hivecommons/hive#28178) -----
// Throughput is hidden in the page until its first good answer. mode: what the loader does.
const throughput = async load => {
  const p = await open({ at: '#section-inbox-section' });
  const sec = p.$('pr-throughput-section'), note = p.$('one-section-note');
  p.ready();
  p.schedule('pr-throughput', () => load(() => { sec.hidden = false; })).catch(() => {});
  p.navigate('pr-throughput-section');
  const line = () => (note.hidden ? '' : note.textContent);
  return { p, sec, note, line, capReached: async () => { p.log.timers.filter(x => x.fn && x.ms === 10000).forEach(x => x.fn()); await settle(); } };
};
test('a slow section says Loading for as long as it takes, and the line goes when the content comes', async () => {
  let answer;
  const q = await throughput(draw => new Promise(ok => { answer = () => { draw(); ok(); }; }));
  assert.equal(q.line(), 'Loading Throughput…', 'before its loader has started');
  await q.p.work();
  await q.capReached();
  assert.equal(q.line(), 'Loading Throughput…', 'after the placeholder bars gave up');
  answer(); await settle();
  assert.equal(q.sec.hidden, false);
  assert.equal(q.line(), '');
});
test('content that is there never has the line beside it', async () => {
  const q = await throughput(draw => draw());
  await q.p.work();
  assert.equal(q.line(), '');
  // Also between the moment the section shows itself and the next redraw of the line, and wherever a skin put it.
  const css = q.p.$('hive-one-section-style').textContent;
  assert.match(css, /#hive-dashboard-root:has\(>#pr-throughput-section:not\(\[hidden\],\[style\*="display: none"\]\)\)>\.one-section-note\{display:none;\}/);
  assert.match(css, /#pr-throughput-section\[hidden\]\{display:none !important;\}/);
});
test('an answer that failed or was set aside is still loading; loaded with nothing is empty', async () => {
  for (const [what, load] of [['set aside', () => false], ['threw', () => { throw new Error('x'); }]]) {
    const q = await throughput(load);
    await q.p.work();
    assert.equal(q.line(), 'Loading Throughput…', what);
    q.p.navigate('inbox-section'); q.p.navigate('pr-throughput-section');
    assert.equal(q.line(), 'Loading Throughput…', what + ', opened again');
  }
  const q = await throughput(() => undefined);
  await q.p.work();
  assert.equal(q.line(), 'Throughput has nothing to show yet.');
  q.sec.hidden = false; await settle();
  assert.equal(q.line(), '', 'and goes when something comes later');
});
test('the Throughput loader says when it has no answer to draw', async () => {
  const run = async (fetch, hold) => {
    let drawn = 0;
    const load = new Function('fetch', 'dashboardWarmupHoldPoll', 'draw', `let prtHours = 24, prtRepo = '', prtRole = '', prtLast; function fetchEvidenceSummary() {} function fetchBuzzsawPanel() {} function prtAnswerSize() { return 1; }
      function renderPRThroughput() { draw(); } const PRT_RETRY_TEXT = ''; function prtSayCounts() {} function prtKeep() {} async ${fnSrc(js('throughput.js'), 'fetchPRThroughput')} return fetchPRThroughput;`)(fetch, () => hold, () => { drawn++; });
    return [await load(), drawn];
  };
  const ok = async () => ({ ok: true, json: async () => ({}) });
  assert.deepEqual(await run(ok, false), [undefined, 1]);
  assert.deepEqual(await run(ok, true), [false, 0], 'the hive is still starting');
  assert.deepEqual(await run(async () => ({ ok: false }), false), [false, 0]);
  assert.deepEqual(await run(async () => { throw new Error('offline'); }, false), [false, 0]);
});

// ---- Throughput is there as soon as the page is (hivecommons/hive#28340) ----
// The block of js/throughput.js that shows the section before any answer, with
// its loader, on a page of three elements.
const throughputAtOnce = (opts = {}) => {
  const src = js('throughput.js'), from = src.indexOf('    const PRT_KEPT_STORAGE_KEY'), to = src.indexOf('    // Pure: what it costs when open');
  assert.ok(from > 0 && to > from);
  const els = { 'pr-throughput-section': { hidden: true }, 'pr-throughput-card': { innerHTML: '' } };
  const store = opts.store || {}, log = { drawn: [], workFlow: 0, held: [] };
  const api = new Function('document', 'localStorage', 'fetch', 'Date', 'log', 'queueMicrotask', 'console', `
    let prtHours = 24, prtRepo = '', prtRole = 'merged', prtLast = null;
    function esc(s) { return String(s); } function setIfChanged(el, h) { el.innerHTML = h; }
    function fetchEvidenceSummary() {} function fetchBuzzsawPanel() {} function syncWorkFlow() { log.workFlow++; }
    function dashboardWarmupHoldPoll(key, size) { log.held.push(size); return false; }
    function renderPRThroughput(dto) { log.drawn.push(dto); }
    ${fnSrc(src, 'prtAnswerSize')} async ${fnSrc(src, 'fetchPRThroughput')}
    ${src.slice(from, to)}
    return { show: showPRThroughputAtOnce, load: fetchPRThroughput, last: () => prtLast };`)(
    { getElementById: id => els[id] || null }, { getItem: k => (k in store ? store[k] : null), setItem: (k, v) => { store[k] = v; } },
    opts.fetch || (() => new Promise(() => {})), { now: () => opts.now || 1000000 }, log, () => {}, { error() {} });
  return Object.assign(api, { section: els['pr-throughput-section'], card: els['pr-throughput-card'], store, log });
};
const counts = { opened: 21, merged: 34, closed: 3 };
test('Throughput shows before the hive has answered: the last counts with their time, or a line that says what is read', async () => {
  const first = throughputAtOnce();
  first.show();
  assert.equal(first.section.hidden, false, 'never a blank page');
  assert.equal(first.log.workFlow, 1, 'the chart that draws from disk does not wait for the counts');
  assert.match(first.card.innerHTML, /Reading the pull request counts/);

  const visit = throughputAtOnce({ fetch: async () => ({ ok: true, json: async () => counts }) });
  await visit.load();
  const again = throughputAtOnce({ store: visit.store, now: 1000000 + 3600000 });
  again.show();
  assert.deepEqual(again.log.drawn, [Object.assign({}, counts, { kept_at: 1000000 })]);
  assert.deepEqual(again.log.held, [58], 'an empty answer of a starting hive is measured against them');
  assert.equal(again.card.innerHTML, '', 'and no line beside them');
});
test('kept counts are for the same selection, at most a week old, and never a reason to fail', () => {
  const at = 1000000, day = 86400000, kept = o => JSON.stringify(Object.assign({ at, hours: 24, repo: '', role: 'merged', dto: counts }, o));
  const drawn = (text, now) => { const t = throughputAtOnce({ store: { 'hive.prThroughput.last': text }, now }); t.show(); assert.equal(t.section.hidden, false); return t.log.drawn.length; };
  assert.equal(drawn(kept(), at + 7 * day), 1);
  for (const [what, text, now] of [['too old', kept(), at + 7 * day + 1], ['from the future', kept(), at - 1], ['another repository', kept({ repo: 'o/r' }), at], ['another window', kept({ hours: 6 }), at], ['no counts', kept({ dto: null }), at], ['damaged', '{', at]]) assert.equal(drawn(text, now), 0, what);
});
test('an answer that did not come says so in the counts\' place, and leaves counts that are there', async () => {
  for (const fetch of [async () => ({ ok: false }), async () => { throw new Error('offline'); }]) {
    const t = throughputAtOnce({ fetch });
    t.show();
    assert.equal(await t.load(), false);
    assert.match(t.card.innerHTML, /asks again on its own/);
  }
  const answers = [{ ok: true, json: async () => counts }, { ok: false }], t = throughputAtOnce({ fetch: async () => answers.shift() });
  t.show(); await t.load(); t.card.innerHTML = 'the counts'; await t.load();
  assert.equal(t.card.innerHTML, 'the counts');
});
test('the section on screen does not wait behind two requests that hang', async () => {
  const p = await open({ at: '#section-pr-throughput-section' });
  p.ready();
  const ran = [], hang = key => p.schedule(key, () => { ran.push(key); return new Promise(() => {}); });
  hang('stage-tracker'); hang('approvals');
  await p.work();
  hang('version-check'); hang('pr-throughput');
  await p.work();
  assert.deepEqual(ran.sort(), ['approvals', 'pr-throughput', 'stage-tracker'], 'one slot more, for the open section only');
});

test('Overview: the health line and what waits, and no grid of sections', async () => {
  const p = await open();
  p.tracker = { health: { moving: 4, your_turn: 7, stuck: 2 }, your_turn: { count: 7, items: Array.from({ length: 7 }, (_, i) => ({ repo: 'o/hive', number: i + 1, kind: 'triage' })) }, items: [{ repo: 'o/hive', number: 1, url: 'https://github.com/o/hive/issues/1', simple: { stage: 'Review' } }, { repo: 'o/hive', number: 2, simple: { stage: 'CI' } }] };
  p.overview();
  assert.match(p.$('one-overview-health').textContent, /4 moving7 your turn0 waiting on something else2 stuck/);
  assert.equal(p.document.querySelectorAll('#one-overview-waiting li').length, 5, 'no long lists');
  assert.match(p.$('one-overview-waiting').textContent, /Show all 7/);
  assert.equal(p.document.querySelector('#one-overview-waiting a').getAttribute('href'), 'https://github.com/o/hive/issues/1');
  // The left menu has the sections and their counts: no second list of them here (hivecommons/hive#28178).
  assert.equal(p.document.querySelectorAll('#one-overview nav, #one-overview [data-action="ocNavigate"], .one-tile, .one-tiles').length, 0);
  assert.doesNotMatch(p.$('one-overview').textContent, /Sections/);
  p.health('stuck');
  assert.deepEqual(p.shown(), ['activity-monitor-section']);
  assert.deepEqual(p.log.ran.slice(-1), ['filter:health=stuck']);
  p.health('your-turn');
  assert.deepEqual(p.log.ran.slice(-1), ['your-turn=all'], 'the same list as every other Your turn');
});

// ---- the setting, and the long page ------------------------------------
test('the default for a browser that chose nothing; the header button switches it and the choice is kept (hivecommons/hive#27995)', async () => {
  const first = await open();
  assert.equal(first.active(), true);
  assert.equal(first.shown().length, 1, 'one section is on the page');
  assert.match(first.settingHtml(), /value="one" selected>One section at a time \(default\)/);
  assert.equal(KEY in first.store, false, 'nothing is stored for a viewer who did not choose');
  const p = await open({ on: false });
  assert.equal(p.active(), false);
  assert.match(p.settingHtml(), /value="long" selected>One long page</);
  p.toggle();
  assert.equal(p.store[KEY], ON);
  assert.equal(p.location.reloads, 1);
  const q = await open({ on: true });
  assert.equal(q.active(), true);
  assert.equal(q.$('oc-one-section-btn').getAttribute('aria-pressed'), 'true');
  assert.equal(q.$('oc-one-section-item').getAttribute('aria-checked'), 'true');
  q.toggle();
  assert.equal(q.store[KEY], LONG, 'the long page is written down, or the next load would not know');
  assert.equal((await open({ store: { [KEY]: q.store[KEY] } })).active(), false, 'and the next load keeps it');
});
test('the choice in Settings is stored at once and never reloads by itself', async () => {
  const p = await open({ on: false });
  p.setting('one');
  assert.equal(p.store[KEY], ON);
  assert.equal(p.location.reloads, 0);
  p.log.toasts.at(-1).o.onAction();
  assert.equal(p.location.reloads, 1);
  p.setting('long');
  assert.equal(p.store[KEY], LONG);
});
test('the page is served with no menu entry marked: only the script knows which section is open (hivecommons/hive#27995)', async () => {
  const nav = html.slice(html.indexOf('<nav id="oc-sidebar"'));
  assert.doesNotMatch(nav.slice(0, nav.indexOf('</nav>')), /class="oc-nav-item[^"]*\bactive\b/);
  const marked = p => p.document.querySelectorAll('.oc-nav-item.active').map(a => a.getAttribute('data-section'));
  assert.deepEqual(marked(await open({ at: '#section-cost-panel' })), ['cost-panel']);
  assert.deepEqual(marked(await open({ on: false })), ['overview-section'], 'the long page opens at its top');
});
test('a menu entry this layout hides takes its disclosure button along (hivecommons/hive#27995)', () => {
  assert.match(css, /\.oc-nav-expandable:has\(> \.oc-nav-row > \.one-nav-off\)[^{]*\{ display: none !important; \}/);
});
test('text for a screen reader does not make the window taller than the screen (hivecommons/hive#27995)', () => {
  // An absolute box with no positioned box around it belongs to the window. The body, which clips, has to hold it.
  const body = css.match(/^\s*html\.hive-one-section body \{([^}]*)\}/m)[1];
  assert.match(body, /position: relative/);
  assert.match(css, /html\.hive-one-section, html\.hive-one-section body \{ overflow: clip; \}/);
});
test('with the setting off the long page is as it was', async () => {
  const p = await open({ on: false, at: '#section-inbox-section' });
  const root = p.document.documentElement;
  assert.ok(!root.classList.contains('hive-one-section') && !root.hasAttribute('data-one-section'));
  assert.ok(root.classList.contains('hive-sec-sized') && root.classList.contains('hive-sec-booting'), 'fixed-height boxes, as before');
  assert.ok(p.$('hive-sec-size-style').textContent.includes('#governor{--sec-h:'));
  assert.equal(p.$('hive-one-section-style'), null);
  assert.ok(p.shown().length > 15, 'every section is on the page');
  assert.equal(p.$('one-overview').hidden, true);
  assert.equal(p.$('one-section-note'), null);
  p.ready();
  const ran = [];
  p.schedule('cost', () => { ran.push('cost'); }); p.draw('repos', ['repos-section'], () => ran.push('repos'));
  await p.work();
  assert.deepEqual(ran.sort(), ['cost', 'repos'], 'every section loads and draws');
  assert.equal(p.defer('repos-section', 'repos', () => {}), false);
  assert.equal(p.bring(p.$('repos-section'), true), false);
  // Every rule of the layout is keyed on its class, or on what only it adds.
  for (const rule of css.match(/[^{}]+(?=\{)/g).map(s => s.trim()).filter(s => s && !s.startsWith('@'))) {
    for (const sel of rule.split(/,(?![^(]*\))/)) assert.match(sel, /hive-one-section|\.one-|#oc-one-section/, 'touches the long page: ' + sel.trim());
  }
});
test('before the first paint: the stored setting and the address decide, in every view', () => {
  const boot = opts => page(opts).document.documentElement;
  assert.equal(boot({ at: '#section-cost-panel' }).getAttribute('data-one-section'), 'cost-panel');
  const run = (hash, last, on = null, flags = {}) => {
    const { document, history } = createDocument('', 'http://hive.test/' + hash);
    const store = { [KEY]: on === null ? null : on ? ON : LONG, 'hive.dashboard.oneSectionLast': last ? JSON.stringify(last) : null };
    const window = Object.assign({ location: new URL('http://hive.test/' + hash), localStorage: { getItem: k => store[k] || null } }, flags);
    new Function('window', 'document', 'history', js('dashboard-prefs.js') + js('one-section-boot.js') + js('section-boot.js'))(window, document, history);
    return document;
  };
  const doc = run('#section-inbox-section', null);
  assert.ok(doc.documentElement.classList.contains('hive-one-section') && doc.documentElement.classList.contains('hive-sec-sized'));
  assert.match(doc.getElementById('hive-one-section-style').textContent, /:not\(#inbox-section\)\{display:none !important;\}/);
  assert.equal(doc.getElementById('hive-sec-box-style'), null, 'the long page\'s remembered boxes are not put on this layout');
  assert.equal(run('#section-lifecycle-section', null).documentElement.getAttribute('data-one-part'), 'lifecycle-section');
  assert.equal(run('#scanner', null).documentElement.getAttribute('data-one-section'), 'oc-agent-detail');
  assert.equal(run('#section-audit-section', { v: 1, ids: ['inbox-section'] }).documentElement.getAttribute('data-one-section'), 'overview-section');
  assert.ok(run('', null, true).documentElement.classList.contains('hive-one-section'), 'an earlier choice of this layout still counts');
  assert.ok(!run('#section-inbox-section', null, false).documentElement.classList.contains('hive-one-section'));
  for (const view of ['HIVE_KIOSK', 'HIVE_POPOUT', 'HIVE_DISPLAY', 'HIVE_READER']) {
    assert.ok(!run('', null, null, { [view]: true }).documentElement.classList.contains('hive-one-section'), view + ' keeps its own layout');
  }
});

// ---- skins -----------------------------------------------------------------
// The Go runner compiles every skin in the binary for every device and hands
// the layouts over; a run without it uses the fixture skins alone.
const shipped = process.env.HIVE_SKIN_LAYOUTS ? JSON.parse(fs.readFileSync(process.env.HIVE_SKIN_LAYOUTS, 'utf8')) : [];
const fixture = { id: 'test/fixture', layouts: { desktop: { order: ['cost-panel', 'approvals-section'], hide: ['inbox-section'], pin: ['audit-section', 'approvals-section'], spans: { 'cost-panel': 'half' }, regions: { aside: ['repos-section'] } } } };
function applySkin(p, skin, device) {
  p.window.hiveSkinApplyLayout(skin.layouts[device]);
}
function checkSkin(p, layout, label) {
  const neverHide = 'overview-section';
  const inLayout = new Set(layout.order || []), hides = new Set(layout.hide || []), pins = new Set(layout.pin || []);
  const parts = { 'lifecycle-section': 'advisory-section' };
  const hiddenBySkin = id => { const s = parts[id] || id; return s !== neverHide && (hides.has(s) || (layout.only === true && !inLayout.has(s))); };
  const pages = p.pages();
  for (const id of ALL) {
    if (hiddenBySkin(id)) {
      assert.ok(!pages.includes(id), label + ': ' + id + ' is hidden by the skin');
      assert.ok(!p.menu().includes(id), label + ': ' + id + ' is still in the menu');
      p.navigate(id);
      assert.deepEqual(p.shown(), [neverHide], label + ': ' + id + ' can be opened');
    } else if (p.$(parts[id] || id)) assert.ok(pages.includes(id), label + ': ' + id + ' is missing');
  }
  pins.forEach(id => { if (p.document.querySelector('.oc-nav-item[data-section="' + id + '"]') && !p.document.querySelector('.oc-nav-item[data-section="' + id + '"]').hidden) assert.ok(pages.includes(id), label + ': pinned ' + id); });
  p.navigate(neverHide); p.overview();
  const order = (layout.order || []).filter(id => pages.includes(id));
  assert.deepEqual(pages.filter(id => order.includes(id)), order, label + ': the order is the skin\'s');
  // A section that is on screen has no column of the skin's grid.
  assert.match(css, /\[data-one-section\] #hive-dashboard-root > \[data-dashboard-section\] \{ grid-column: auto; grid-row: auto; \}/);
}
test('a skin that hides one section, brings one in and re-orders: menu and routing follow it', async () => {
  const p = await open({ at: '#section-inbox-section', visible: ALL.filter(id => id !== 'audit-section') });
  assert.ok(!p.pages().includes('audit-section') && !p.pages().includes('approvals-section'));
  p.$('approvals-section').style.display = '';
  applySkin(p, fixture, 'desktop'); await settle();
  assert.deepEqual(p.shown(), ['overview-section'], 'the section on screen is gone: Overview');
  assert.ok(p.pages().includes('audit-section'), 'a section the skin brings in past the level');
  assert.ok(p.pages().includes('approvals-section') && p.menu().includes('approvals-section'), 'a section without a menu entry gets one');
  checkSkin(p, fixture.layouts.desktop, 'fixture');
  p.navigate('approvals-section');
  assert.deepEqual(p.shown(), ['approvals-section']);
});
test('a change of skin keeps the section on screen when the new skin has it', async () => {
  const p = await open({ at: '#section-repos-section' });
  applySkin(p, fixture, 'desktop'); await settle();
  assert.deepEqual(p.shown(), ['repos-section']);
  assert.equal(p.location.hash, '#section-repos-section');
  applySkin(p, { id: 'test/none', layouts: { desktop: {} } }, 'desktop'); await settle();
  assert.deepEqual(p.shown(), ['repos-section']);
  p.navigate('inbox-section');
  applySkin(p, fixture, 'desktop'); await settle();
  assert.deepEqual(p.shown(), ['overview-section']);
  assert.match(p.log.toasts.at(-1).text, /This skin does not show Inbox/);
});
test('every shipped skin, on every device', { skip: shipped.length ? false : 'run through TestOneSectionLayout, which compiles the skins' }, async () => {
  const done = new Set(); // many skins share a layout, and most devices of a skin do
  for (const skin of shipped) {
    for (const device of Object.keys(skin.layouts)) {
      const same = JSON.stringify(skin.layouts[device]);
      if (done.has(same)) continue;
      done.add(same);
      const p = await open();
      applySkin(p, skin, device); await settle();
      checkSkin(p, skin.layouts[device], skin.id + ' ' + device);
    }
  }
});

// ---- overlays -------------------------------------------------------------
test('a switch closes what belongs to a row and leaves what belongs to the page', async () => {
  const p = await open({ at: '#section-activity-monitor-section' });
  const settings = p.$('activity-monitor-settings-overlay'), config = p.$('config-overlay');
  settings.classList.remove('hidden');
  const dialog = p.document.createElement('div');
  let closed = 0;
  dialog.className = 'hive-dialog-overlay'; dialog.hiveDialogClose = () => { closed++; dialog.remove(); };
  p.document.body.appendChild(dialog);
  const toast = p.document.createElement('div'); p.$('toast-container').appendChild(toast);
  p.navigate('activity-monitor-section');
  assert.equal(closed, 0, 'the same section: nothing closes');
  p.navigate('inbox-section');
  assert.deepEqual(p.log.closed, ['row menu', 'decision', 'train', 'your turn', 'tooltip', 'merged', 'queue']);
  assert.equal(closed, 1, 'a question about a row goes with it');
  assert.ok(settings.classList.contains('hidden'), 'the monitor\'s own settings');
  // Settings stays, and so does a question asked from inside it.
  config.classList.remove('hidden');
  p.document.body.appendChild(dialog);
  p.navigate('repos-section');
  assert.ok(!config.classList.contains('hidden'), 'Settings stays');
  assert.equal(closed, 1);
  assert.ok(toast.isConnected, 'toasts stay');
  assert.ok(p.log.pinDropped, 'nothing measures the rows of a section that is not on screen');
});
test('dialogs written inside a section are not hidden or clipped with it', async () => {
  const p = await open({ at: '#section-activity-monitor-section' });
  for (const id of ['overview-chart-settings-overlay', 'activity-monitor-settings-overlay', 'nous-config-overlay']) {
    assert.equal(p.$(id).closest('[data-dashboard-section]'), null, id);
    assert.ok(p.$('hive-dashboard-root').contains(p.$(id)), id + ' stays under the root, where a custom style applies');
  }
  // Nothing on the way from the body to a section re-anchors a fixed box or
  // starts a layer that would put a popover under the header or the menu.
  const bodies = css.split('}').filter(r => /hive-dashboard-root|hive-one-section body|hive-one-section\b[^{]*\{/.test(r)).map(r => r.slice(r.indexOf('{')));
  for (const body of bodies) assert.doesNotMatch(body, /(^|[\s;{])(transform|filter|backdrop-filter|perspective|contain|will-change|isolation|z-index)\s*:/, body);
  assert.match(css, /#hive-dashboard-root \{[^}]*container-type: normal;/);
  // The tablet grid aligns its cells to the start, which would leave a section no width in a column.
  assert.match(css, /#hive-dashboard-root \{[^}]*align-items: stretch;/);
});
test('the train popover opens from its pill against the viewport, and goes with the section', async () => {
  const p = await open({ at: '#section-activity-monitor-section' });
  const doc = p.document;
  const pill = doc.createElement('button');
  pill.className = 'ham-train-pop-trigger'; pill.setAttribute('data-ham-train-pop', 'k'); pill.rect = { left: 1400, top: 300, right: 1430, bottom: 320, width: 30, height: 20 };
  p.$('activity-monitor-section').appendChild(pill);
  const added = [];
  // The popover resolves its key through the real tracker-preparation.js
  // lookup over the mocked modes, so this sandbox cannot drift from what
  // stageTrackerTrainPopOpen really calls (#27907).
  const pop = new Function('document', 'window', 'setTimeout', 'clearTimeout', '_stageTrackerMergeTrainModes', 'stageTrackerMergeTrainKey', 'stageTrackerMergeTrainPopHtml', fnSrc(js('tracker-preparation.js'), 'stageTrackerMergeTrainByKey') + '\n' + js('tracker-train-pop.js') + '; return { open: stageTrackerTrainPopOpen, close: stageTrackerTrainPopClose };')(
    Object.assign(Object.create(doc), { createElement: () => { const host = doc.createElement('div'); return { set innerHTML(h) { host.innerHTML = h; }, content: host }; }, addEventListener() {}, removeEventListener() {}, body: { appendChild: el => { added.push(el); doc.body.appendChild(el); } } }),
    { innerWidth: 1440, innerHeight: 900, addEventListener() {}, removeEventListener() {} }, setTimeout, clearTimeout, [], () => 'k', () => '<div class="ham-train-pop">train</div>');
  pop.open(pill, true);
  assert.equal(added[0].parentElement, doc.body, 'outside the section, so its scroll box does not clip it');
  assert.equal(added[0].style.left, 1440 - 100 - 8 + 'px', 'kept inside the window');
  assert.equal(added[0].style.top, '324px', 'under its pill');
  pop.close(false);
  assert.equal(added[0].isConnected, false);
});
test('a toast action or a link to something on another section opens that section first', async () => {
  const p = await open({ at: '#section-inbox-section' });
  const row = p.document.createElement('div');
  p.$('repos-section').appendChild(row);
  assert.equal(p.bring(row, false), false, 'a background redraw never switches the section');
  assert.deepEqual(p.shown(), ['inbox-section']);
  assert.equal(p.bring(row, true), true);
  assert.deepEqual(p.shown(), ['repos-section']);
  assert.match(js('section-size.js'), /oneSectionBringFor\(this, /, 'every scrollIntoView goes through it');
});
