#!/usr/bin/env node
// Mobile dashboard screenshot + overflow-report harness (#11808, part of #11807).
//
// Usage:
//   node src/scripts/dashboard-mobile-shots.mjs [--out <dir>] [--viewport <WxH@DPR|WxH>] [--theme light|dark]
//
// Loads src/pkg/dashboard/static/index.html in headless Chrome (CHROME_BIN or a
// system chrome/chromium, same launch as dashboard-tooltip-smoke.mjs) at
// 390x844@3, 375x667@2, 430x932@3 and 768x1024@2 plus the landscape phone
// viewports 844x390@3, 932x430@3, 667x375@2 and 740x360@3 (#11860), in light and
// dark themes, and screenshots: all sections collapsed, each section expanded
// alone, Settings, Knowledge Sources and the terminal dialog. Phone viewports send
// an iOS user agent (Android for 740x360) and touch emulation, so the
// pointer:coarse landscape tier in index.html applies.
//
// Output (default dir: dashboard-mobile-shots-out/):
//   <viewport>-<theme>-<state>.png   one screenshot per shot
//   overflow-report.json             array of findings:
//     { viewport, theme, state, selector, bbox:{x,y,width,height}, kind, detail }
//   kind: scroll-overflow | past-viewport | clipped-text | ellipsis-free-space | clipped-by-strip
//   clipped-by-strip: a topbar chip whose box pokes outside an overflow-clipping
//   ancestor strip (how the ≡ drawer toggle lost its left edge on phones, #15476).
//
//   topbar-chips.json                top-bar chip overlap probe at desktop widths
//     700-1600 with a long project name and every chip shown (#20787), plus
//     topbar-<width>.png viewport shots.
//   one-section.json                 the one-section-at-a-time layout (#27845) at
//     every viewport: each section alone and filling the window, back and
//     forward, its scroll place, and its overlays; one-section-<viewport>-
//     overview.png shots.
//   labels-dialog.json               the Activity monitor's "All labels" dialog
//     (#27917) at every viewport: chips of one height, content at the top,
//     nothing past the edge, keyboard; labels-dialog-<viewport>.png shots.
//   refresh-scroll.json              a reader at the top, middle and end of the
//     Activity monitor and at the end of its page 2, at two desktop sizes,
//     through refreshes with changing data (#28434): where the list was before
//     and after each one. dashboard-refresh-scroll.mjs runs it by itself.
//
// General overflow findings remain reporting-only. Top-bar chip overlaps
// (#20787), labels-dialog, preparation/activity acceptance violations and a
// refresh that moves the reader (#28434) exit 1;
// the existing workflow remains non-required/reporting-only.
// Chrome missing is a local SKIP but a canonical CI failure.
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import { createHash } from 'node:crypto';
import { preparationRailLayoutFixture } from './fixtures/dashboard-preparation-rail.mjs';
import { activityDensityFixture } from './fixtures/dashboard-activity-density.mjs';
import { labelsDialogProbe } from './fixtures/dashboard-labels-dialog.mjs';
import { oneSectionProbe } from './fixtures/dashboard-one-section.mjs';
import { topbarChipOverlapFixture } from './fixtures/dashboard-topbar-chips.mjs';
import { refreshScrollCheck, refreshScrollFailures } from './dashboard-refresh-scroll.mjs';
import { waitForDashboardPaint, waitForDashboardAuth, resetDashboardFixtureOverlays } from './fixtures/dashboard-browser-readiness.mjs';

const CHROME_CANDIDATES = [
  process.env.CHROME_BIN,
  '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
  '/Applications/Chromium.app/Contents/MacOS/Chromium',
  'google-chrome',
  'chromium',
].filter(Boolean);
const DEBUG_PORT = 9235;
// Where the dashboard keeps "the place a reload returns to", per tab.
const RELOAD_PLACE_KEYS = ['hive.tracker.place', 'hive.dashboard.place'];
// One section at a time (#27845) is what a browser with no choice stored gets
// (#27995). The other checks here measure the long page, so they choose it.
const ONE_SECTION_KEY = 'hive.dashboard.oneSection';
const LONG_PAGE = JSON.stringify({ v: 1, on: false });
const ONE_SECTION_KEPT = ['hive.dashboard.oneSectionPlaces', 'hive.dashboard.oneSectionLast'];
const STARTUP_RETRIES = 80;
const STARTUP_DELAY_MS = 250;
const PAGE_SETTLE_MS = 1500;
const STATE_SETTLE_MS = 250;
// How long a skin sidecar stylesheet may take to load over file:// before
// the matrix row is marked failed.
const SKIN_LOAD_TIMEOUT_MS = 5000;
const PROFILE_DIR = path.join(process.cwd(), '.chrome-dashboard-mobile-shots');
const IOS_UA = 'Mozilla/5.0 (iPhone; CPU iPhone OS 17_4 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.4 Mobile/15E148 Safari/604.1';
const IPAD_UA = 'Mozilla/5.0 (iPad; CPU OS 17_4 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.4 Mobile/15E148 Safari/604.1';
const ANDROID_UA = 'Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Mobile Safari/537.36';
const DESKTOP_UA = 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/144.0.0.0 Safari/537.36';
const ACTIVITY_DESKTOP_WIDTHS = [2400, 1440, 1110, 1024];

const VIEWPORTS = [
  { name: '390x844@3', width: 390, height: 844, dpr: 3, mobile: true, ua: IOS_UA },
  { name: '375x667@2', width: 375, height: 667, dpr: 2, mobile: true, ua: IOS_UA },
  { name: '430x932@3', width: 430, height: 932, dpr: 3, mobile: true, ua: IOS_UA },
  { name: '768x1024@2', width: 768, height: 1024, dpr: 2, mobile: true, ua: IPAD_UA },
  // Landscape phones: under 500px tall. The landscape tier in responsive.css
  // keys on height + orientation + coarse pointer, not width — 844 and 932
  // sit past the phone tier's coarse-pointer 820px edge, 667 and 740 under it.
  { name: '844x390@3', width: 844, height: 390, dpr: 3, mobile: true, ua: IOS_UA },
  { name: '932x430@3', width: 932, height: 430, dpr: 3, mobile: true, ua: IOS_UA },
  { name: '667x375@2', width: 667, height: 375, dpr: 2, mobile: true, ua: IOS_UA },
  { name: '740x360@3', width: 740, height: 360, dpr: 3, mobile: true, ua: ANDROID_UA },
  ...ACTIVITY_DESKTOP_WIDTHS.map(width => ({ name: width + 'x1200@1', width, height: 1200,
    dpr: 1, mobile: false, ua: DESKTOP_UA, activityOnly: true })),
];
const THEMES = ['light', 'dark'];
// Desktop widths for the top-bar chip overlap probe (#20787). The breaker chip
// was clipped somewhere in this range; the operator's width was not recorded.
const TOPBAR_WIDTHS = [700, 800, 900, 1024, 1110, 1280, 1366, 1440, 1600];
// Built-in skin screenshot matrix (RFC #22969 S-08, gate G1): every built-in
// skin at the reference phone and tablet sizes, in light and dark. The
// sidecar CSS each row loads is byte-identical to the skin's own compiled
// CSS (TestCommittedSidecarsMatchThemeCSS in pkg/dashboard/skin/gencss), so
// a preset's shot is the preset's pre-skins shot — the zero-visual-change
// proof — and an authored launch skin's shot is its document's look.
const SKIN_SIDECAR_DIR = path.join(process.cwd(), 'src/pkg/dashboard/webstatic/testdata/skins');
const SKIN_MATRIX_VIEWPORT_NAMES = ['390x844@3', '768x1024@2'];

function parseArgs(argv) {
  const opts = { out: path.join(process.cwd(), 'dashboard-mobile-shots-out'), viewport: '', theme: '' };
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    const [key, inline] = arg.split('=', 2);
    const value = () => (inline !== undefined ? inline : argv[++i]);
    if (key === '--out') opts.out = path.resolve(value());
    else if (key === '--viewport') opts.viewport = String(value() || '');
    else if (key === '--theme') opts.theme = String(value() || '');
    else throw new Error(`unknown argument: ${arg}`);
  }
  if (opts.theme && !THEMES.includes(opts.theme)) throw new Error(`--theme must be one of ${THEMES.join(', ')}`);
  return opts;
}

function selectViewports(filter) {
  if (!filter) return VIEWPORTS;
  const want = filter.replace(/@.*$/, '');
  const picked = VIEWPORTS.filter((v) => v.name === filter || v.name.replace(/@.*$/, '') === want);
  if (!picked.length) throw new Error(`--viewport ${filter} matches none of ${VIEWPORTS.map((v) => v.name).join(', ')}`);
  return picked;
}

function onPath(name) {
  const exts = process.platform === 'win32' ? ['.exe', '.cmd', ''] : [''];
  for (const dir of (process.env.PATH || '').split(path.delimiter)) {
    if (!dir) continue;
    for (const ext of exts) {
      const full = path.join(dir, name + ext);
      try {
        fs.accessSync(full, fs.constants.X_OK);
        return full;
      } catch (_) {}
    }
  }
  return '';
}

// Resolves bare names against PATH so a missing browser is a clean SKIP, not an
// unhandled spawn ENOENT (the self-hosted runners ship no Chrome, #11810).
function chromePath() {
  for (const candidate of CHROME_CANDIDATES) {
    if (candidate.includes(path.sep)) {
      if (fs.existsSync(candidate)) return candidate;
      continue;
    }
    const found = onPath(candidate);
    if (found) return found;
  }
  return '';
}

function getJSON(pathname) {
  return new Promise((resolve, reject) => {
    const req = http.get({ host: '127.0.0.1', port: DEBUG_PORT, path: pathname }, (res) => {
      let body = '';
      res.on('data', (chunk) => { body += chunk; });
      res.on('end', () => {
        try { resolve(JSON.parse(body)); } catch (err) { reject(err); }
      });
    });
    req.on('error', reject);
  });
}

async function waitForTabs() {
  for (let i = 0; i < STARTUP_RETRIES; i++) {
    try {
      const tabs = await getJSON('/json/list');
      if (tabs.length) return tabs;
    } catch (_) {}
    await sleep(STARTUP_DELAY_MS);
  }
  throw new Error('Chrome did not expose a debugging tab');
}

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

// Runs inside the page; returns findings for the current DOM at the current viewport.
const SCAN_EXPRESSION = `(() => {
  const vw = document.documentElement.clientWidth;
  const findings = [];
  const round = (n) => Math.round(n * 10) / 10;
  function pathFor(el) {
    const parts = [];
    for (let n = el; n && n.nodeType === 1 && n !== document.documentElement; n = n.parentElement) {
      let part = n.tagName.toLowerCase();
      if (n.id) { parts.unshift(part + '#' + n.id); break; }
      const cls = Array.from(n.classList).slice(0, 2).join('.');
      if (cls) part += '.' + cls;
      parts.unshift(part);
    }
    return parts.join(' > ');
  }
  function visible(el, cs, r) {
    return cs.display !== 'none' && cs.visibility !== 'hidden' && r.width > 0 && r.height > 0;
  }
  function hasOwnText(el) {
    return Array.from(el.childNodes).some((c) => c.nodeType === 3 && c.textContent.trim());
  }
  function tileFor(el) {
    for (let n = el.parentElement; n && n !== document.body; n = n.parentElement) {
      const cs = getComputedStyle(n);
      if (typeof n.className === "string" && /tile|card/.test(n.className)) return n;
      if (cs.display.includes('flex') || cs.display.includes('grid')) return n;
    }
    return el.parentElement;
  }
  function add(el, kind, r, detail) {
    findings.push({
      selector: pathFor(el),
      bbox: { x: round(r.left + scrollX), y: round(r.top + scrollY), width: round(r.width), height: round(r.height) },
      kind,
      detail,
    });
  }
  for (const el of document.body.querySelectorAll('*')) {
    if (el.closest('svg') && el.tagName.toLowerCase() !== 'svg') continue;
    const cs = getComputedStyle(el);
    const r = el.getBoundingClientRect();
    if (!visible(el, cs, r)) continue;
    const ox = cs.overflowX;
    if (el.scrollWidth > el.clientWidth + 1 && el.clientWidth > 0 && ox !== 'auto' && ox !== 'scroll') {
      add(el, 'scroll-overflow', r, 'scrollWidth ' + el.scrollWidth + ' > clientWidth ' + el.clientWidth + ', overflow-x ' + ox);
    }
    if (r.right > vw + 1 || r.left < -1) {
      add(el, 'past-viewport', r, 'right ' + round(r.right) + ' / left ' + round(r.left) + ' vs viewport ' + vw);
    }
    if (el.matches('.oc-topbar .nav-chip')) {
      for (let n = el.parentElement; n && !n.classList.contains('oc-topbar'); n = n.parentElement) {
        const nox = getComputedStyle(n).overflowX;
        if (nox !== 'hidden' && nox !== 'clip') continue;
        const nr = n.getBoundingClientRect();
        if (r.left < nr.left - 1 || r.right > nr.right + 1) {
          add(el, 'clipped-by-strip', r, 'chip spans ' + round(r.left) + '..' + round(r.right) + ' but overflow:' + nox + ' ancestor ' + pathFor(n) + ' spans ' + round(nr.left) + '..' + round(nr.right));
          break;
        }
      }
    }
    if (hasOwnText(el) && el.scrollWidth > el.clientWidth + 1 && el.clientWidth > 0) {
      if (cs.textOverflow === 'ellipsis' && ox === 'hidden') {
        const tile = tileFor(el);
        if (tile) {
          const tr = tile.getBoundingClientRect();
          const free = tr.right - r.right;
          if (free > 4) add(el, 'ellipsis-free-space', r, 'ellipsised text while its container has ' + round(free) + 'px free to the right');
        }
      } else if (ox === 'hidden' || ox === 'clip') {
        add(el, 'clipped-text', r, 'text clipped by overflow:' + ox + ' (scrollWidth ' + el.scrollWidth + ' > clientWidth ' + el.clientWidth + ')');
      }
    }
  }
  return findings;
})()`;

async function main() {
  const opts = parseArgs(process.argv.slice(2));
  const viewports = selectViewports(opts.viewport);
  const themes = opts.theme ? [opts.theme] : THEMES;
  const bin = chromePath();
  if (!bin) {
    if (process.env.CI) throw new Error('Canonical browser proof requires Chrome/Chromium; none found');
    console.log('SKIP: Chrome/Chromium not found (set CHROME_BIN or install google-chrome/chromium)');
    return;
  }
  fs.mkdirSync(opts.out, { recursive: true });
  // In a browser of its own, finished before the one below starts.
  let refreshScrollReport = [], refreshScrollWrong = [];
  try {
    refreshScrollReport = await refreshScrollCheck({ bin, root: path.join(process.cwd(), 'src/pkg/dashboard/static') });
    refreshScrollWrong = refreshScrollFailures(refreshScrollReport);
  } catch (err) {
    refreshScrollWrong = [`the check did not finish: ${err.message}`];
  }
  fs.writeFileSync(path.join(opts.out, 'refresh-scroll.json'), JSON.stringify(refreshScrollReport, null, 2) + '\n');
  console.log(`refresh-scroll: ${refreshScrollReport.length} refresh(es) checked, ${refreshScrollWrong.length} problem(s)`);
  fs.rmSync(PROFILE_DIR, { recursive: true, force: true });
  const chrome = spawn(bin, [
    '--headless=new',
    '--disable-gpu',
    '--no-sandbox',
    `--remote-debugging-port=${DEBUG_PORT}`,
    `--user-data-dir=${PROFILE_DIR}`,
    '--window-size=1440,1000',
    'about:blank',
  ], { stdio: 'ignore' });
  chrome.on('error', (err) => {
    console.error(`ERROR: failed to launch ${bin}: ${err.message}`);
    process.exit(1);
  });

  async function cleanup() {
    chrome.kill('SIGTERM');
    await new Promise((resolve) => chrome.once('exit', resolve));
    // Chrome helpers can still finish profile writes after the browser exits,
    // so removal can race (ENOTEMPTY on Default/). The profile is scratch:
    // retry generously, then warn instead of failing an otherwise-good run.
    try {
      fs.rmSync(PROFILE_DIR, { recursive: true, force: true, maxRetries: 20, retryDelay: 250 });
    } catch (err) {
      console.warn(`WARN: could not remove ${PROFILE_DIR}: ${err.message}`);
    }
  }

  const report = [];
  const preparationRailReport = [];
  const activityReport = [];
  const activityFailures = [];
  const topbarReport = [];
  const oneSectionReport = [];
  const oneSectionFailures = [];
  const topbarFailures = [];
  const labelsDialogReport = [];
  const labelsDialogFailures = [];
  const fixtureRoot = path.join(process.cwd(), 'src/pkg/dashboard/webstatic/testdata');
  const density = JSON.parse(fs.readFileSync(path.join(fixtureRoot, 'tracker-activity-density.json'), 'utf8'));
  const probes = ['tracker-header-geometry', 'tracker-decision-interaction', 'tracker-phone-chrome', 'tracker-phone-pill', 'tracker-phone-ergonomics', 'tracker-phone-card', 'tracker-text-floor', 'tracker-phone-attention-first'].map(name => ({
    name, source: fs.readFileSync(path.join(fixtureRoot, name + '.js'), 'utf8'),
  }));
  // Phone tier (hivecommons/hive#17160): the chevron strip is hidden behind
  // the progress pill, so the decision-trigger probes (they hover a chevron
  // in the strip) have nothing to point at; the pill probe runs instead.
  // Phone tier, including the landscape phone tier: the rows draw the compact
  // phone form there too, so the strip-only decision probes must skip exactly
  // where the shipped row query (tracker-row-phone.js) renders phone rows.
  const PHONE_MEDIA = '(max-width: 640px), ((pointer: coarse) and (max-width: 820px)), ((max-width: 1024px) and (max-height: 500px) and (orientation: landscape) and (pointer: coarse))';
  const STRIP_PROBES = new Set(['tracker-decision-interaction']);
  // Landscape phones draw the phone rows, but the portrait stacked-row probes
  // (strip takeover, attention order, pill sheet) are tuned for the <=480px
  // row; tracker-phone-chrome covers the landscape tier's chrome and rows.
  const LANDSCAPE_SKIP_PROBES = new Set(['tracker-header-geometry', 'tracker-phone-attention-first', 'tracker-phone-pill', 'tracker-phone-card']);
  const PILL_REQUIRED_VIEWPORT = '390x844@3';
  // Approved phone geometry (hivecommons/hive#22814): the action bar paints
  // at 26px and every action and stage badge carries a 44px hit area.
  const CARD_ACTION_PAINT_PX = 26;
  const CARD_HIT_MIN_PX = 44;
  const event = process.env.GITHUB_EVENT_PATH ? JSON.parse(fs.readFileSync(process.env.GITHUB_EVENT_PATH, 'utf8')) : {};
  const provenance = { head: event.pull_request?.head?.sha || process.env.GITHUB_SHA || 'unpublished-local',
    checkoutSHA: process.env.GITHUB_SHA || 'unpublished-local',
    generatedAssetSHA256: createHash('sha256').update(fs.readFileSync('src/pkg/dashboard/static/index.html')).digest('hex'),
    mockEvidence: true, fixtureSource: density.source };
  let socket;
  try {
    const tabs = await waitForTabs();
    const page = tabs.find((tab) => tab.type === 'page') || tabs[0];
    socket = new WebSocket(page.webSocketDebuggerUrl);
    let id = 0;
    const pending = new Map();
    socket.onmessage = (event) => {
      const message = JSON.parse(event.data);
      if (message.id && pending.has(message.id)) {
        pending.get(message.id)(message);
        pending.delete(message.id);
      }
    };
    await new Promise((resolve) => { socket.onopen = resolve; });
    const send = (method, params = {}) => new Promise((resolve) => {
      const requestID = ++id;
      pending.set(requestID, resolve);
      socket.send(JSON.stringify({ id: requestID, method, params }));
    });
    const evaluate = async (expression) => {
      const result = await send('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true });
      if (result.error) throw new Error(result.error.message);
      if (result.result.exceptionDetails) throw new Error(result.result.exceptionDetails.exception?.description || 'evaluate failed');
      return result.result.result.value;
    };
    const chooseLongPage = () => send('Page.addScriptToEvaluateOnNewDocument', {
      source: `try { localStorage.setItem(${JSON.stringify(ONE_SECTION_KEY)}, ${JSON.stringify(LONG_PAGE)}); } catch (_) {}`,
    });
    let longPage = await chooseLongPage();
    const renderReady = () => evaluate('(' + waitForDashboardPaint.toString() + ')({ dedicatedPreview: true })');
    const screenshot = async (file, viewportOnly = false) => {
      const readiness = await renderReady();
      const viewport = viewportOnly ? await evaluate(`({
        x: scrollX, y: scrollY, width: innerWidth, height: innerHeight,
        clientWidth: document.documentElement.clientWidth,
        clientHeight: document.documentElement.clientHeight
      })`) : null;
      const clip = viewport ? { x: viewport.x, y: viewport.y, width: viewport.width, height: viewport.height, scale: 1 } : undefined;
      const shot = await send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: !viewportOnly, ...(clip ? { clip } : {}) });
      if (shot.error) throw new Error(shot.error.message);
      fs.writeFileSync(path.join(opts.out, file), Buffer.from(shot.result.data, 'base64'));
      if (!viewport) return;
      const pixels = await evaluate(`(async () => {
        const image = new Image();
        image.src = ${JSON.stringify('data:image/png;base64,')} + ${JSON.stringify(shot.result.data)};
        await image.decode();
        const canvas = document.createElement('canvas');
        canvas.width = image.naturalWidth; canvas.height = image.naturalHeight;
        const context = canvas.getContext('2d', { willReadFrequently: true });
        context.drawImage(image, 0, 0);
        const width = Math.min(canvas.width, Math.floor(${viewport.clientWidth} * canvas.width / ${viewport.width}));
        const height = Math.min(canvas.height, Math.floor(${viewport.clientHeight} * canvas.height / ${viewport.height}));
        const data = context.getImageData(0, 0, width, height).data;
        let painted = false;
        for (let pixel = 4; pixel < data.length; pixel += 4) {
          if (data[pixel] !== data[0] || data[pixel + 1] !== data[1] ||
              data[pixel + 2] !== data[2] || data[pixel + 3] !== data[3]) { painted = true; break; }
        }
        return { painted, width: canvas.width, height: canvas.height, inspectedWidth: width, inspectedHeight: height };
      })()`);
      return { file, readiness, viewport, clip, ...pixels,
        failures: pixels.painted ? [] : ['Viewport capture contains only a uniform background; DOM assertions are not visual proof'] };
    };
    const nativeDecisionInput = async prefix => {
      const failures = [];
      const point = await evaluate(`(async () => {
        stageTrackerCloseDecisionPop(false);
        const trigger = [...document.querySelectorAll('.ham-chevron-decision .ham-decision-trigger')]
          .find(button => Number(button.closest('[data-ham-stage]')?.dataset.hamStage) === 80);
        if (!trigger) throw new Error('Missing native stage-80 decision trigger');
        trigger.scrollIntoView({ block: 'center', inline: 'nearest', behavior: 'instant' });
        await new Promise(requestAnimationFrame);
        const help = document.querySelector('.ham-chevron-info.config-info');
        help.focus({ preventScroll: true });
        const box = trigger.getBoundingClientRect();
        const portal = document.getElementById('config-tooltip-portal');
        const target = document.elementFromPoint((box.left + box.right) / 2, (box.top + box.bottom) / 2);
        return { x: (box.left + box.right) / 2, y: (box.top + box.bottom) / 2,
          documentFocused: document.hasFocus(), helpFocused: document.activeElement === help,
          triggerReachable: target === trigger || trigger.contains(target),
          target: target?.className || target?.tagName || null,
          tooltipWasOpen: !!portal && !portal.hidden && getComputedStyle(portal).display !== 'none' };
      })()`);
      if (!point.tooltipWasOpen) failures.push('Native pointer precondition: ordinary tooltip was not open');
      if (!point.triggerReachable) failures.push('Native pointer precondition: trigger is intercepted by ' + point.target);
      const moved = await send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: point.x, y: point.y, pointerType: 'mouse' });
      if (moved.error) throw new Error(moved.error.message);
      await sleep(STATE_SETTLE_MS);
      const inspect = async mode => {
        const result = await evaluate(`(() => {
          const dialogs = [...document.querySelectorAll('.ham-decision-pop')];
          const portal = document.getElementById('config-tooltip-portal');
          const tolerance = 1;
          const actions = [...(dialogs[0]?.querySelectorAll('.ham-decision-act') || [])].map(action => {
            const box = action.getBoundingClientRect();
            const target = document.elementFromPoint((box.left + box.right) / 2, (box.top + box.bottom) / 2);
            return { label: action.textContent.trim(), box: box.toJSON(),
              target: target?.className || target?.tagName || null,
              reachable: box.width > 0 && box.height > 0 && box.left >= -tolerance &&
                box.right <= innerWidth + tolerance && box.top >= -tolerance &&
                box.bottom <= innerHeight + tolerance && (target === action || action.contains(target)) };
          });
          return { dialogs: dialogs.length,
            tooltipOpen: !!portal && !portal.hidden && getComputedStyle(portal).display !== 'none',
            focusInside: !!dialogs[0]?.contains(document.activeElement), actions };
        })()`);
        if (result.dialogs !== 1 || result.tooltipOpen) failures.push(mode + ': one unobscured decision dialog required');
        if (mode !== 'native pointer' && !result.focusInside) failures.push(mode + ': keyboard must enter the existing dialog');
        if (!result.actions.length || result.actions.some(action => !action.reachable)) {
          failures.push(mode + ': every native decision action must be reachable and unobscured: ' + JSON.stringify(result.actions));
        }
        return { mode, ...result };
      };
      const observations = [await inspect('native pointer')];
      const pointerCapture = await screenshot(prefix + '-decision-pointer.png', true);
      failures.push(...pointerCapture.failures);
      const keys = [{ key: 'ArrowDown', code: 'ArrowDown', keyCode: 40 },
        { key: 'Enter', code: 'Enter', keyCode: 13 }, { key: ' ', code: 'Space', keyCode: 32 }];
      for (const { key, code, keyCode } of keys) {
        await evaluate(`(() => {
          const trigger = [...document.querySelectorAll('.ham-chevron-decision .ham-decision-trigger')]
            .find(button => Number(button.closest('[data-ham-stage]')?.dataset.hamStage) === 80);
          trigger.focus({ preventScroll: true });
          return true;
        })()`);
        for (const type of ['keyDown', 'keyUp']) {
          const pressed = await send('Input.dispatchKeyEvent', { type, key, code, windowsVirtualKeyCode: keyCode });
          if (pressed.error) throw new Error(pressed.error.message);
        }
        observations.push(await inspect('native keyboard ' + JSON.stringify(key)));
      }
      const keyboardCapture = await screenshot(prefix + '-decision-keyboard.png', true);
      failures.push(...keyboardCapture.failures);
      await evaluate('stageTrackerCloseDecisionPop(false); true');
      return { pointerPrecondition: point, observations, captures: [pointerCapture, keyboardCapture], failures };
    };

    await send('Page.enable');
    await send('Runtime.enable');
    // Every load here is a first visit. The tab is reused, so without this the
    // tracker would go back to the row of the previous load (#27352) and hold
    // it there against the probes, which scroll without any reader input. The
    // page of fixed-size sections keeps its place under a key of its own
    // (js/page-place.js, #27640): left in, a load at one viewport started
    // scrolled to where the previous viewport's probes had ended.
    await send('Page.addScriptToEvaluateOnNewDocument', {
      source: `try { for (const key of ${JSON.stringify(RELOAD_PLACE_KEYS)}) sessionStorage.removeItem(key); } catch (_) {}`,
    });
    // Headless input must own focus for native focusin and keyboard delivery.
    await send('Page.bringToFront');
    await send('Emulation.setFocusEmulationEnabled', { enabled: true });

    // Each state callback is best-effort: a missing helper yields a skipped shot, not a harness error.
    const setThemeJS = (theme) => `document.body.classList.toggle('light-mode', ${theme === 'light'}); document.documentElement.style.colorScheme = '${theme}'; true`;
    const resetJS = `(async () => {
      window.__activityDensityCleanup?.();
      document.getElementById('preparation-rail-layout-fixture')?.remove();
      return await (${resetDashboardFixtureOverlays.toString()})({ dedicatedPreview: true });
    })()`;
    const collapseAllJS = `(() => {
      const ids = Array.from(document.querySelectorAll('[data-dashboard-section]')).map((el) => el.id).filter(Boolean);
      for (const sid of ids) { try { toggleSection(sid, { collapsed: true, persist: false, animate: false }); } catch (_) {} }
      window.scrollTo(0, 0);
      return ids;
    })()`;
    const expandOneJS = (sid) => `(() => {
      try { toggleSection(${JSON.stringify(sid)}, { collapsed: false, persist: false, animate: false }); } catch (_) { return false; }
      const el = document.getElementById(${JSON.stringify(sid)});
      if (el) el.scrollIntoView();
      return true;
    })()`;
    const settingsJS = `(() => { if (typeof openConfigDialog !== 'function') return false; openConfigDialog('governor'); return true; })()`;
    const knowledgeJS = `(() => { if (typeof kbOpenSubscriptions !== 'function') return false; kbOpenSubscriptions(); return true; })()`;
    const terminalJS = `(() => {
      if (typeof hiveExportViewer !== 'function') return false;
      hiveExportViewer({ title: 'Terminal URL for agent', text: 'https://hive.example/terminal/agent?code=000000', allowOpen: true });
      return true;
    })()`;

    const loadDashboard = async () => {
      await send('Page.navigate', { url: `file://${process.cwd()}/src/pkg/dashboard/static/index.html` });
      await sleep(PAGE_SETTLE_MS);
      // Absolute production URLs cannot load from file://. Use the same
      // checked-in sidecars rather than silently testing without tokens.
      await evaluate(`Promise.all(${JSON.stringify(['tokens.css', 'components.css'].map(name => ({
        name, url: `file://${process.cwd()}/src/pkg/dashboard/static/${name}`,
      })))}.map(({name, url}) => new Promise((resolve, reject) => {
        const link = document.querySelector('link[href="/' + name + '"]');
        if (!link) return reject(new Error('Missing production stylesheet ' + name));
        link.onload = () => resolve(true);
        link.onerror = () => reject(new Error('Cannot load production stylesheet ' + name));
        link.href = url;
      })))`);
      await evaluate('(' + waitForDashboardAuth.toString() + ')({ dedicatedPreview: true })');
    };

    for (const vp of viewports) {
      const landscape = vp.width > vp.height;
      await send('Emulation.setDeviceMetricsOverride', {
        width: vp.width, height: vp.height, deviceScaleFactor: vp.dpr, mobile: vp.mobile,
        screenOrientation: { type: landscape ? 'landscapePrimary' : 'portraitPrimary', angle: landscape ? 90 : 0 },
      });
      await send('Emulation.setUserAgentOverride', { userAgent: vp.ua });
      await send('Emulation.setTouchEmulationEnabled', { enabled: vp.mobile });
      for (const theme of themes) {
        await loadDashboard();
        await evaluate(setThemeJS(theme));
        const pageReadiness = await renderReady();
        let fixtureCleanup;

        const sectionIDs = await evaluate(collapseAllJS);
        const states = [{ name: 'collapsed', run: async () => true }];
        for (const sid of sectionIDs) {
          states.push({ name: `expanded-${sid}`, run: async () => { await evaluate(collapseAllJS); return evaluate(expandOneJS(sid)); } });
        }
        states.push({ name: 'settings', run: async () => { await evaluate(collapseAllJS); return evaluate(settingsJS); } });
        states.push({ name: 'knowledge-sources', run: async () => { await evaluate(collapseAllJS); return evaluate(knowledgeJS); } });
        states.push({ name: 'terminal', run: async () => { await evaluate(collapseAllJS); return evaluate(terminalJS); } });
        states.push({ name: 'preparation-rail', run: async () => {
          await evaluate(collapseAllJS);
          if (!await evaluate(expandOneJS('activity-monitor-section'))) throw new Error('Cannot expand actual Activity Monitor');
          const result = await evaluate('(' + preparationRailLayoutFixture.toString() + ')()');
          preparationRailReport.push({ viewport: vp.name, theme, ...result });
          if (result.failures.length) throw new Error('Preparation rail layout: ' + result.failures.join('; '));
          return true;
        } });
        if (vp.activityOnly) states.length = 0;
        states.push({ name: 'activity-density', run: async () => {
          await evaluate(collapseAllJS);
          if (!await evaluate(expandOneJS('activity-monitor-section'))) throw new Error('Cannot expand actual Activity Monitor');
          const fixture = await evaluate('(' + activityDensityFixture.toString() + ')(' + JSON.stringify(density) + ')');
          await sleep(STATE_SETTLE_MS);
          const capture = await screenshot(`${vp.name}-${theme}-activity-density-viewport.png`, true);
          const results = [{ probe: 'viewport-paint', ok: capture.painted, result: capture }];
          if (!capture.painted) activityFailures.push(vp.name + ' ' + theme + ' blank viewport capture');
          const phone = await evaluate(`matchMedia(${JSON.stringify(PHONE_MEDIA)}).matches`);
          for (const probe of probes) {
            if (phone && STRIP_PROBES.has(probe.name)) {
              results.push({ probe: probe.name, ok: true, result: { skipped: 'phone tier: the chevron strip is in the pill sheet, see tracker-phone-pill' } });
              continue;
            }
            if (phone && landscape && LANDSCAPE_SKIP_PROBES.has(probe.name)) {
              results.push({ probe: probe.name, ok: true, result: { skipped: 'landscape phone: the portrait stacked-row probes do not apply, tracker-phone-chrome covers this tier' } });
              continue;
            }
            const result = await evaluate(`(async () => {
              try { return { ok: true, result: await (${probe.source})({ dedicatedPreview: true }) }; }
              catch (error) {
                let result;
                try { result = JSON.parse(error.message); } catch (_) { result = { failures: [String(error.stack || error)] }; }
                return { ok: false, result };
              }
            })()`);
            results.push({ probe: probe.name, ...result });
            if (!result.ok) activityFailures.push(vp.name + ' ' + theme + ' ' + probe.name);
            // 390×844 is the phone the pill was sized for: it must actually
            // exercise the pill there, never pass by falling into the strip tier.
            if (probe.name === 'tracker-phone-pill' && vp.name === PILL_REQUIRED_VIEWPORT && !(result.ok && result.result && result.result.phone === true && result.result.pills > 0)) {
              activityFailures.push(vp.name + ' ' + theme + ' progress pill must replace the strip at 390x844');
            }
            // 390×844 acceptance for the stacked row (hivecommons/hive#22814):
            // actions paint at 26px, action and badge hit areas are 44px, and
            // the title clamps and expands as approved.
            if (probe.name === 'tracker-phone-card' && vp.name === PILL_REQUIRED_VIEWPORT && !(result.ok && result.result && result.result.phone === true && result.result.approved === true && result.result.actionPaintMax <= CARD_ACTION_PAINT_PX + 1 && result.result.actionHitMin >= CARD_HIT_MIN_PX - 1 && result.result.badgeHitMin >= CARD_HIT_MIN_PX - 1)) {
              activityFailures.push(vp.name + ' ' + theme + ' phone rows must paint actions at ' + CARD_ACTION_PAINT_PX + 'px with ' + CARD_HIT_MIN_PX + 'px action and badge hit areas');
            }
            // Likewise the attention-first order and the count line
            // (hivecommons/hive#17162): at 390×844 the probe must have found
            // attention rows to lead with, never pass by skipping.
            if (probe.name === 'tracker-phone-attention-first' && vp.name === PILL_REQUIRED_VIEWPORT && !(result.ok && result.result && result.result.phone === true && result.result.attentionRows > 0)) {
              activityFailures.push(vp.name + ' ' + theme + ' attention rows must lead the list under the count line at 390x844');
            }
          }
          let native;
          if (phone) native = { skipped: 'phone tier: decision trigger lives in the pill sheet', failures: [] };
          else {
            try { native = await nativeDecisionInput(`${vp.name}-${theme}-activity`); }
            catch (error) { native = { failures: [String(error.stack || error)] }; }
          }
          const nativeOK = native.failures.length === 0;
          results.push({ probe: 'native-CDP-pointer-keyboard', ok: nativeOK, result: native });
          if (!nativeOK) activityFailures.push(vp.name + ' ' + theme + ' native input');
          const result = { viewport: vp.name, theme, provenance, pageReadiness, fixtureCleanup, fixture, results };
          activityReport.push(result);
          fs.writeFileSync(path.join(opts.out, `${vp.name}-${theme}-activity-probes.json`), JSON.stringify(result, null, 2) + '\n');
          return true;
        } });

        for (const state of states) {
          fixtureCleanup = await evaluate(resetJS);
          let ok;
          try { ok = await state.run(); }
          catch (error) {
            if (state.name !== 'activity-density') throw error;
            activityFailures.push(vp.name + ' ' + theme + ' fixture/harness');
            const result = { viewport: vp.name, theme, provenance, failures: [String(error.stack || error)] };
            activityReport.push(result);
            fs.writeFileSync(path.join(opts.out, `${vp.name}-${theme}-activity-probes.json`), JSON.stringify(result, null, 2) + '\n');
            ok = true; // Capture the broken fixture too; fail after all viewports.
          }
          if (!ok) {
            console.log(`skip ${vp.name} ${theme} ${state.name}: not available`);
            continue;
          }
          await sleep(STATE_SETTLE_MS);
          const findings = await evaluate(SCAN_EXPRESSION);
          for (const f of findings) report.push({ viewport: vp.name, theme, state: state.name, ...f });
          const file = `${vp.name}-${theme}-${state.name}.png`.replace(/[^A-Za-z0-9._@-]/g, '_');
          await screenshot(file);
          console.log(`shot ${file}: ${findings.length} finding(s)`);
        }
        await evaluate(resetJS);
      }
    }

    // The "All labels" dialog (#27917), at every viewport above, light and dark
    // alternating: its layout does not depend on the theme.
    for (const [index, vp] of viewports.entries()) {
      const landscape = vp.width > vp.height;
      const theme = themes[index % themes.length];
      await send('Emulation.setDeviceMetricsOverride', {
        width: vp.width, height: vp.height, deviceScaleFactor: vp.dpr, mobile: vp.mobile,
        screenOrientation: { type: landscape ? 'landscapePrimary' : 'portraitPrimary', angle: landscape ? 90 : 0 },
      });
      await send('Emulation.setUserAgentOverride', { userAgent: vp.ua });
      await send('Emulation.setTouchEmulationEnabled', { enabled: vp.mobile });
      const probe = (options) => evaluate('(' + labelsDialogProbe.toString() + ')(' + JSON.stringify({ dedicatedPreview: true, ...options }) + ')');
      let result;
      try {
        await loadDashboard();
        await evaluate(setThemeJS(theme));
        await renderReady();
        result = await probe();
        await probe({ keepOpen: true });
        await sleep(STATE_SETTLE_MS);
        await screenshot(`labels-dialog-${vp.name}.png`.replace(/[^A-Za-z0-9._@-]/g, '_'), true);
        await evaluate(`closeStageTrackerLabelDialog(); hamFilter('labelsClear'); true`);
      } catch (error) {
        result = { ...result, failures: [...(result?.failures || []), String(error.stack || error)] };
      }
      labelsDialogReport.push({ viewport: vp.name, theme, provenance, ...result });
      if (result.failures.length) labelsDialogFailures.push(vp.name + ': ' + result.failures.join('; '));
      console.log(`labels-dialog ${vp.name}: ${result.failures.length} failure(s)`);
    }

    // The one-section layout, at every viewport above: the same page in
    // a browser that chose nothing. Everything before and after this block
    // runs on the long page.
    await send('Page.removeScriptToEvaluateOnNewDocument', { identifier: longPage.result.identifier });
    const setting = await send('Page.addScriptToEvaluateOnNewDocument', {
      source: `try { for (const key of ${JSON.stringify([ONE_SECTION_KEY, ...ONE_SECTION_KEPT])}) localStorage.removeItem(key); } catch (_) {}`,
    });
    for (const vp of viewports) {
      const landscape = vp.width > vp.height;
      await send('Emulation.setDeviceMetricsOverride', {
        width: vp.width, height: vp.height, deviceScaleFactor: vp.dpr, mobile: vp.mobile,
        screenOrientation: { type: landscape ? 'landscapePrimary' : 'portraitPrimary', angle: landscape ? 90 : 0 },
      });
      await send('Emulation.setUserAgentOverride', { userAgent: vp.ua });
      await send('Emulation.setTouchEmulationEnabled', { enabled: vp.mobile });
      let result;
      try {
        await loadDashboard();
        await evaluate(setThemeJS(themes[0]));
        await renderReady();
        result = await evaluate('(' + oneSectionProbe.toString() + ')({ dedicatedPreview: true })');
      } catch (error) {
        result = { failures: [String(error.stack || error)] };
      }
      oneSectionReport.push({ viewport: vp.name, theme: themes[0], provenance, ...result });
      if (result.failures.length) oneSectionFailures.push(vp.name + ': ' + result.failures.join('; '));
      await screenshot(`one-section-${vp.name}-overview.png`.replace(/[^A-Za-z0-9._@-]/g, '_'), true);
      console.log(`one-section ${vp.name}: ${result.failures.length} failure(s)`);
    }
    await send('Page.removeScriptToEvaluateOnNewDocument', { identifier: setting.result.identifier });
    await evaluate(`for (const key of ${JSON.stringify(ONE_SECTION_KEPT)}) localStorage.removeItem(key); true`);
    longPage = await chooseLongPage();

    // Top-bar chip overlap (#20787): no chip may cover another, and the
    // center group's chips must never be cut short, at any desktop width.
    if (!opts.viewport) {
      for (const width of TOPBAR_WIDTHS) {
        await send('Emulation.setDeviceMetricsOverride', {
          width, height: 900, deviceScaleFactor: 1, mobile: false,
          screenOrientation: { type: 'landscapePrimary', angle: 0 },
        });
        await send('Emulation.setUserAgentOverride', { userAgent: DESKTOP_UA });
        await send('Emulation.setTouchEmulationEnabled', { enabled: false });
        await loadDashboard();
        await evaluate(setThemeJS(themes[0]));
        let result;
        try {
          await renderReady();
          result = await evaluate('(' + topbarChipOverlapFixture.toString() + ')({ dedicatedPreview: true })');
        } catch (error) {
          result = { failures: [String(error.stack || error)] };
        }
        topbarReport.push({ width, theme: themes[0], provenance, ...result });
        if (result.failures.length) topbarFailures.push(width + 'px: ' + result.failures.join('; '));
        await screenshot(`topbar-${width}.png`, true);
        console.log(`topbar ${width}px: ${result.failures.length} failure(s)`);
      }
    }

    // Built-in skin screenshot matrix: swap #hive-skin-css to each sidecar
    // the way js/skin-engine.js swaps it over http, one page load per
    // viewport and theme, and capture a viewport shot per skin. A sidecar
    // that fails to load or a blank capture is a matrix failure: the row is
    // evidence only when it actually rendered.
    if (!opts.viewport) {
      const skinIndex = JSON.parse(fs.readFileSync(path.join(SKIN_SIDECAR_DIR, 'index.json'), 'utf8'));
      const skins = (skinIndex.skins || []).filter(s => (s.surfaces || []).includes('spoke'));
      const matrixViewports = VIEWPORTS.filter(v => SKIN_MATRIX_VIEWPORT_NAMES.includes(v.name));
      if (!skins.length || !matrixViewports.length) throw new Error('Skin matrix found no spoke skins or no reference viewports');
      const skinMatrix = [];
      const skinMatrixFailures = [];
      for (const vp of matrixViewports) {
        const landscape = vp.width > vp.height;
        await send('Emulation.setDeviceMetricsOverride', {
          width: vp.width, height: vp.height, deviceScaleFactor: vp.dpr, mobile: vp.mobile,
          screenOrientation: { type: landscape ? 'landscapePrimary' : 'portraitPrimary', angle: landscape ? 90 : 0 },
        });
        await send('Emulation.setUserAgentOverride', { userAgent: vp.ua });
        await send('Emulation.setTouchEmulationEnabled', { enabled: vp.mobile });
        for (const theme of themes) {
          await loadDashboard();
          await evaluate(setThemeJS(theme));
          await evaluate(collapseAllJS);
          for (const skin of skins) {
            const applied = await evaluate(`(() => {
              const href = ${JSON.stringify('file://' + path.join(SKIN_SIDECAR_DIR, skin.file))};
              let link = document.getElementById('hive-skin-css');
              if (!link) {
                link = document.createElement('link');
                link.id = 'hive-skin-css';
                link.rel = 'stylesheet';
                (document.head || document.documentElement).appendChild(link);
                const themeLink = document.getElementById('hive-theme-css');
                if (themeLink) themeLink.disabled = true;
              }
              return new Promise((resolve) => {
                const giveUp = setTimeout(() => resolve(false), ${SKIN_LOAD_TIMEOUT_MS});
                link.onload = () => { clearTimeout(giveUp); resolve(true); };
                link.onerror = () => { clearTimeout(giveUp); resolve(false); };
                link.setAttribute('href', href);
              });
            })()`);
            await sleep(STATE_SETTLE_MS);
            const file = `skin-${skin.id}-${vp.name}-${theme}.png`.replace(/[^A-Za-z0-9._@-]/g, '_');
            const capture = await screenshot(file, true);
            const row = {
              skin: skin.id, version: skin.version, digest: skin.digest,
              viewport: vp.name, theme, css: skin.file, applied, painted: capture.painted, file,
            };
            skinMatrix.push(row);
            if (!applied) skinMatrixFailures.push(`${skin.id} ${vp.name} ${theme}: sidecar CSS did not load`);
            if (!capture.painted) skinMatrixFailures.push(`${skin.id} ${vp.name} ${theme}: blank viewport capture`);
            console.log(`skin ${skin.id} ${vp.name} ${theme}: applied=${applied} painted=${capture.painted}`);
          }
        }
      }
      fs.writeFileSync(path.join(opts.out, 'skin-matrix.json'), JSON.stringify({ provenance, skins: skinMatrix }, null, 2) + '\n');
      if (skinMatrixFailures.length) throw new Error('Skin screenshot matrix failed: ' + skinMatrixFailures.join('; '));
    }
  } finally {
    if (socket) socket.close();
    fs.writeFileSync(path.join(opts.out, 'overflow-report.json'), JSON.stringify(report, null, 2) + '\n');
    fs.writeFileSync(path.join(opts.out, 'preparation-rail-layout.json'), JSON.stringify(preparationRailReport, null, 2) + '\n');
    fs.writeFileSync(path.join(opts.out, 'activity-layout.json'), JSON.stringify({ provenance, runs: activityReport }, null, 2) + '\n');
    fs.writeFileSync(path.join(opts.out, 'labels-dialog.json'), JSON.stringify(labelsDialogReport, null, 2) + '\n');
    fs.writeFileSync(path.join(opts.out, 'one-section.json'), JSON.stringify(oneSectionReport, null, 2) + '\n');
    fs.writeFileSync(path.join(opts.out, 'topbar-chips.json'), JSON.stringify(topbarReport, null, 2) + '\n');
    await cleanup();
  }
  console.log(`wrote ${report.length} finding(s) to ${path.join(opts.out, 'overflow-report.json')}`);
  if (topbarFailures.length) console.error('Top-bar chip overlap failed: ' + topbarFailures.join(' | '));
  if (oneSectionFailures.length) console.error('One-section layout failed: ' + oneSectionFailures.join(' | '));
  if (labelsDialogFailures.length) console.error('Labels dialog layout failed: ' + labelsDialogFailures.join(' | '));
  if (refreshScrollWrong.length) console.error('A refresh moved the reader: ' + refreshScrollWrong.join(' | '));
  if (activityFailures.length) throw new Error('Activity browser acceptance failed: ' + activityFailures.join('; '));
  if (topbarFailures.length) throw new Error('Top-bar chip overlap failed: ' + topbarFailures.join(' | '));
  if (oneSectionFailures.length) throw new Error('One-section layout failed: ' + oneSectionFailures.join(' | '));
  if (labelsDialogFailures.length) throw new Error('Labels dialog layout failed: ' + labelsDialogFailures.join(' | '));
  if (refreshScrollWrong.length) throw new Error('A refresh moved the reader: ' + refreshScrollWrong.join(' | '));
}

main().catch((err) => {
  console.error(err.message || err);
  process.exit(1);
});
