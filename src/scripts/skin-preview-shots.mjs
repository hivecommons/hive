#!/usr/bin/env node
// Skin preview screenshot job (RFC #22969 S-36, hivecommons/hive#23045).
//
// Usage:
//   node src/scripts/skin-preview-shots.mjs [--hub <url>] [--out <dir>]
//       [--skin <owner/slug[@version]>] [--ff phone|tablet|desktop|tv] [--mode light|dark]
//
// Captures the marketplace listing pages' preview images: every catalogue
// skin (or one named skin) rendered by the hub's /skins/preview fixture
// dashboard at the reference device sizes, in the skin's native colour
// mode, as webp — the same layout the Dashboard Mobile Shots harness
// (src/scripts/dashboard-mobile-shots.mjs, S-08) established: headless
// Chrome over CDP, per-device viewport + user-agent emulation, a capture
// only counts when the page actually painted.
//
// Output (default dir: ./skin-preview-shots-out/):
//   <owner>/<slug>/screens/<version>/<ff>-<mode>.webp   one shot per device
//   skin-preview-shots.json                             rows + provenance
// Point --out at the hub's skin catalogue root (/data/marketplace/skins on
// a hub host) and the shots land exactly where the bundle route and the
// /skins/preview/{owner}/{slug}/{version}/screen/{name} server expect them.
//
// Chrome missing is a local SKIP but a canonical CI failure (same rule as
// dashboard-mobile-shots.mjs).
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';

const CHROME_CANDIDATES = [
  process.env.CHROME_BIN,
  '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
  '/Applications/Chromium.app/Contents/MacOS/Chromium',
  'google-chrome',
  'chromium',
].filter(Boolean);
const DEBUG_PORT = 9236;
const STARTUP_RETRIES = 80;
const STARTUP_DELAY_MS = 250;
const PAGE_SETTLE_MS = 1500;
const PROFILE_DIR = path.join(process.cwd(), '.chrome-skin-preview-shots');
const IOS_UA = 'Mozilla/5.0 (iPhone; CPU iPhone OS 17_4 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.4 Mobile/15E148 Safari/604.1';
const IPAD_UA = 'Mozilla/5.0 (iPad; CPU OS 17_4 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.4 Mobile/15E148 Safari/604.1';
const DESKTOP_UA = 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/144.0.0.0 Safari/537.36';

// The reference devices the listing pages' preview switchers offer. ff is
// the ?ff= value the preview page renders; a skin that declares its own
// form factors is shot only at the ones it declares (base-only skins are
// shot at all four: a base layout applies everywhere).
const DEVICES = [
  { ff: 'phone', width: 390, height: 844, dpr: 3, mobile: true, ua: IOS_UA },
  { ff: 'tablet', width: 768, height: 1024, dpr: 2, mobile: true, ua: IPAD_UA },
  { ff: 'desktop', width: 1440, height: 1000, dpr: 1, mobile: false, ua: DESKTOP_UA },
  { ff: 'tv', width: 1920, height: 1080, dpr: 1, mobile: false, ua: DESKTOP_UA },
];

function parseArgs(argv) {
  const opts = {
    hub: process.env.HIVE_HUB_URL || 'http://127.0.0.1:8080',
    out: path.join(process.cwd(), 'skin-preview-shots-out'),
    skin: '',
    ff: '',
    mode: '',
  };
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    const [key, inline] = arg.split('=', 2);
    const value = () => (inline !== undefined ? inline : argv[++i]);
    if (key === '--hub') opts.hub = String(value() || '').replace(/\/+$/, '');
    else if (key === '--out') opts.out = path.resolve(value());
    else if (key === '--skin') opts.skin = String(value() || '');
    else if (key === '--ff') opts.ff = String(value() || '');
    else if (key === '--mode') opts.mode = String(value() || '');
    else throw new Error(`unknown argument: ${arg}`);
  }
  if (opts.ff && !DEVICES.some(d => d.ff === opts.ff)) {
    throw new Error(`--ff must be one of ${DEVICES.map(d => d.ff).join(', ')}`);
  }
  if (opts.mode && !['light', 'dark'].includes(opts.mode)) throw new Error('--mode must be light or dark');
  return opts;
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

// Resolves bare names against PATH so a missing browser is a clean SKIP,
// not an unhandled spawn ENOENT (dashboard-mobile-shots.mjs, #11810).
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

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

function getJSON(pathname) {
  return new Promise((resolve, reject) => {
    const req = httpGet(pathname, (res) => {
      let body = '';
      res.on('data', (chunk) => { body += chunk; });
      res.on('end', () => {
        try { resolve(JSON.parse(body)); } catch (err) { reject(err); }
      });
    });
    req.on('error', reject);
  });
}

// node:http against the CDP port stays dependency-free like the sibling
// harness; the hub itself is fetched with global fetch so https hubs work.
function httpGet(pathname, cb) {
  return http.get({ host: '127.0.0.1', port: DEBUG_PORT, path: pathname }, cb);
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

// fetchJSON guards the catalogue round-trips: a hub that answers 404 (an
// older build without the marketplace) is a clean skip, anything else is
// an error naming the route.
async function fetchJSON(url, what) {
  const resp = await fetch(url);
  if (resp.status === 404) throw new Error(`${what} is not served by ${url} (is this a hub with the skin marketplace?)`);
  if (!resp.ok) throw new Error(`${what} at ${url} answered ${resp.status}`);
  return resp.json();
}

// catalogueSkins walks every catalogue page (24 per page, like the route).
async function catalogueSkins(hub) {
  const first = await fetchJSON(`${hub}/api/marketplace/skins?sort=new&page=1`, 'skin catalogue');
  const pages = Math.max(1, Number(first.pages) || 1);
  const rows = first.skins || [];
  for (let page = 2; page <= pages; page++) {
    const next = await fetchJSON(`${hub}/api/marketplace/skins?sort=new&page=${page}`, 'skin catalogue');
    rows.push(...(next.skins || []));
  }
  return rows;
}

// oneSkin resolves --skin owner/slug[@version] through the detail route;
// no version pins the newest listed one.
async function oneSkin(hub, spec) {
  const at = spec.indexOf('@');
  const id = at < 0 ? spec : spec.slice(0, at);
  const version = at < 0 ? '' : spec.slice(at + 1);
  const [owner, slug] = id.split('/');
  if (!owner || !slug) throw new Error(`--skin must be owner/slug[@version], got ${spec}`);
  const detail = await fetchJSON(`${hub}/api/marketplace/skins/${owner}/${slug}`, `skin ${id}`);
  const versions = detail.versions || [];
  if (!versions.length) throw new Error(`skin ${id} has no listed versions`);
  const entry = version ? versions.find(v => v.version === version) : versions[0];
  if (!entry) throw new Error(`skin ${id} has no version ${version}`);
  return [entry];
}

function devicesFor(entry, ffFilter) {
  if (ffFilter) return DEVICES.filter(d => d.ff === ffFilter);
  const declared = entry.formFactors || [];
  if (!declared.length) return DEVICES;
  return DEVICES.filter(d => declared.includes(d.ff));
}

async function main() {
  const opts = parseArgs(process.argv.slice(2));
  const bin = chromePath();
  if (!bin) {
    if (process.env.CI) throw new Error('Canonical browser proof requires Chrome/Chromium; none found');
    console.log('SKIP: Chrome/Chromium not found (set CHROME_BIN or install google-chrome/chromium)');
    return;
  }
  const entries = opts.skin ? await oneSkin(opts.hub, opts.skin) : await catalogueSkins(opts.hub);
  if (!entries.length) {
    console.log('no catalogue skins to shoot');
    return;
  }
  fs.mkdirSync(opts.out, { recursive: true });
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
    try {
      fs.rmSync(PROFILE_DIR, { recursive: true, force: true, maxRetries: 20, retryDelay: 250 });
    } catch (err) {
      console.warn(`WARN: could not remove ${PROFILE_DIR}: ${err.message}`);
    }
  }

  const rows = [];
  const failures = [];
  const event = process.env.GITHUB_EVENT_PATH ? JSON.parse(fs.readFileSync(process.env.GITHUB_EVENT_PATH, 'utf8')) : {};
  const provenance = {
    head: event.pull_request?.head.sha || process.env.GITHUB_SHA || 'unpublished-local',
    hub: opts.hub,
    generatedAt: new Date().toISOString(),
  };
  let socket;
  try {
    const tabs = await waitForTabs();
    const page = tabs.find((tab) => tab.type === 'page') || tabs[0];
    socket = new WebSocket(page.webSocketDebuggerUrl);
    let id = 0;
    const pending = new Map();
    socket.onmessage = (message) => {
      const parsed = JSON.parse(message.data);
      if (parsed.id && pending.has(parsed.id)) {
        pending.get(parsed.id)(parsed);
        pending.delete(parsed.id);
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
    await send('Page.enable');
    await send('Runtime.enable');
    await send('Page.bringToFront');
    await send('Emulation.setFocusEmulationEnabled', { enabled: true });

    for (const entry of entries) {
      if (entry.yanked || entry.hidden) continue;
      const surface = (entry.surfaces || [])[0] || 'spoke';
      const modes = opts.mode ? [opts.mode] : [entry.dark ? 'dark' : 'light'];
      const devices = devicesFor(entry, opts.ff);
      for (const device of devices) {
        const landscape = device.width > device.height;
        await send('Emulation.setDeviceMetricsOverride', {
          width: device.width, height: device.height, deviceScaleFactor: device.dpr, mobile: device.mobile,
          screenOrientation: { type: landscape ? 'landscapePrimary' : 'portraitPrimary', angle: landscape ? 90 : 0 },
        });
        await send('Emulation.setUserAgentOverride', { userAgent: device.ua });
        await send('Emulation.setTouchEmulationEnabled', { enabled: device.mobile });
        for (const mode of modes) {
          const url = `${opts.hub}/skins/preview/${entry.owner}/${entry.slug}/${entry.version}` +
            `?surface=${encodeURIComponent(surface)}&ff=${device.ff}&mode=${mode}`;
          const file = path.join(opts.out, entry.owner, entry.slug, 'screens', entry.version, `${device.ff}-${mode}.webp`);
          try {
            const loaded = await send('Page.navigate', { url });
            if (loaded.error) throw new Error(loaded.error.message);
            if (loaded.result?.frameId === undefined) throw new Error('navigation did not start');
            await sleep(PAGE_SETTLE_MS);
            // A capture only counts when the fixture dashboard painted:
            // the same blank-canvas guard the sibling harness applies.
            const painted = await evaluate(`(() => {
              const body = document.body;
              if (!body) return false;
              const cs = getComputedStyle(body);
              return cs.display !== 'none' && document.querySelector('.fx-main') !== null;
            })()`);
            if (!painted) throw new Error('fixture dashboard did not render');
            const shot = await send('Page.captureScreenshot', { format: 'webp' });
            if (shot.error) throw new Error(shot.error.message);
            fs.mkdirSync(path.dirname(file), { recursive: true });
            fs.writeFileSync(file, Buffer.from(shot.result.data, 'base64'));
            rows.push({ skin: entry.id, version: entry.version, surface, ff: device.ff, mode, file });
            console.log(`shot ${entry.id}@${entry.version} ${device.ff}-${mode}`);
          } catch (err) {
            failures.push(`${entry.id}@${entry.version} ${device.ff}-${mode}: ${err.message}`);
            console.error(`FAIL ${entry.id}@${entry.version} ${device.ff}-${mode}: ${err.message}`);
          }
        }
      }
    }
    fs.writeFileSync(path.join(opts.out, 'skin-preview-shots.json'), JSON.stringify({ provenance, shots: rows }, null, 2) + '\n');
  } finally {
    if (socket) socket.close();
    await cleanup();
  }
  console.log(`wrote ${rows.length} shot(s) under ${opts.out}`);
  if (failures.length) throw new Error('Skin preview shots failed: ' + failures.join('; '));
}

main().catch((err) => {
  console.error(err.message || err);
  process.exit(1);
});
