// CHROME_BIN=/path/to/chrome node --test src/scripts/dashboard-publish-layout.test.mjs
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';
import test from 'node:test';

const html = readFileSync(new URL('../pkg/dashboard/static/index.html', import.meta.url), 'utf8');
function block(start, end) {
  const from = html.indexOf(start);
  const to = html.indexOf(end, from + start.length);
  assert.ok(from >= 0 && to > from, `Missing dashboard block: ${start}`);
  return html.slice(from, to);
}

for (const width of [1280, 390]) {
  test(`Publish spec keeps a long-title selector inside the dialog at ${width}px`, (t) => {
    const dir = mkdtempSync(join(tmpdir(), 'publish-layout-'));
    t.after(() => rmSync(dir, { recursive: true, force: true }));
    const fixture = join(dir, 'index.html');
    // Render the shipped CSS and dialog code, with only the session API and
    // unrelated modal bookkeeping replaced. Never contact a live hive.
    const page = `<!doctype html><meta charset="utf-8">
      <meta name="viewport" content="width=device-width, initial-scale=1">
      ${block('<style>', '</style>')}</style><body><script>
      ${block('const SESSIONS_API', '// ── Storage conveniences')}
      ${block('// ── Publish ──', '// ── Input bar ──')}
      ${block('function hiveDialogEscape(', 'function hiveAlert(')}
      function hiveRememberModalOpen() {}
      function sessionsApi(path, method) {
        if (path !== '/fixture/publish-requests' || method !== 'GET') throw new Error('Unexpected API call');
        return Promise.resolve({ requests: ['long', 'next', 'last'], titles: { long: 'RFC: ' + 'Long spec title '.repeat(9).trim() } });
      }
      _sessionsData = { publish: true, sessions: [{ id: 'fixture', status: 'running', workspace_repo: 'org/repo' }] };
      _sessionsRole = 'owner';
      sessionsPublish('fixture');
      queueMicrotask(() => {
        const dialog = document.querySelector('[role="dialog"]');
        const select = dialog.querySelector('select');
        parent.document.title = JSON.stringify({
          viewport: innerWidth,
          dialogWidth: dialog.getBoundingClientRect().width,
          selectRight: select.getBoundingClientRect().right,
          clientRight: dialog.getBoundingClientRect().left + dialog.clientLeft + dialog.clientWidth,
          clientWidth: dialog.clientWidth,
          scrollWidth: dialog.scrollWidth,
          label: select.labels[0].textContent.split('.')[0],
        });
      });
      </script></body>`;
    // Chrome can clamp the outer window to 500px; an iframe gives the
    // dashboard the exact viewport width for its media queries.
    writeFileSync(fixture, `<!doctype html><meta charset="utf-8">
      <iframe width="${width}" height="800" style="border:0"
        srcdoc="${page.replaceAll('&', '&amp;').replaceAll('"', '&quot;')}"></iframe>`);

    const dom = execFileSync(process.env.CHROME_BIN || 'chromium', [
      '--headless', '--no-sandbox', '--disable-background-networking',
      '--host-resolver-rules=MAP * ~NOTFOUND', `--user-data-dir=${dir}/profile`,
      '--window-size=1440,900', '--dump-dom', pathToFileURL(fixture).href,
    ], { encoding: 'utf8', timeout: 15000, maxBuffer: 2 * 1024 * 1024, stdio: ['ignore', 'pipe', 'pipe'] });
    const title = dom.match(/<title>({[^<]*})<\/title>/);
    assert.ok(title, 'the browser must open and measure the Publish spec dialog');
    const layout = JSON.parse(title[1]);
    assert.equal(layout.viewport, width);
    assert.ok(layout.selectRight <= layout.clientRight + 1, `selector arrow is clipped: ${JSON.stringify(layout)}`);
    assert.equal(layout.scrollWidth, layout.clientWidth, 'the dialog must not scroll horizontally');
    if (width === 1280) assert.ok(layout.dialogWidth > 460, 'desktop has room for a wider dialog');
    assert.equal(layout.label, 'Choose one of 3 specs');
  });
}
