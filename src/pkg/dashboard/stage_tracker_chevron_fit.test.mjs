// A chevron too narrow for its words shows the qualifier, whole. Needs a browser:
// CHROME_BIN=/path/to/chrome node --test src/pkg/dashboard/stage_tracker_chevron_fit.test.mjs
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';
import test from 'node:test';

const read = name => readFileSync(new URL(name, import.meta.url), 'utf8');
const WORDS = [
  ['Open · blocked', 'blocked', 'Blocked'], ['Claimed · blocked', 'blocked', 'Blocked'], ['Open · hold', 'hold', 'Hold'],
  ['PR in progress · fixing', '', 'Fixing'], ['PR in progress · draft', '', 'Draft'], ['Review · 3/5', '', '3/5'], ['Review · passed', '', 'Passed'],
  ['Merge queue · 2nd', '', '2nd'], ['Claimed · 12m', '', '12m'],
];
const NARROW = 90, WIDE = 240;

test('a narrow chevron shows the qualifier uncut, a wide one all of it, at one height', t => {
  const dir = mkdtempSync(join(tmpdir(), 'chevron-fit-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const fixture = join(dir, 'index.html');
  // The shipped styles and the shipped markup helper.
  writeFileSync(fixture, `<!doctype html><meta charset="utf-8"><style>${read('./static/tokens.css')}${read('./static-src/css/tracker.css')}</style><body><script>
    const esc = String;
    ${read('./static-src/js/tracker-work-mark.js')}
    const out = [];
    for (const width of [${NARROW}, ${WIDE}]) for (const [words, parked] of ${JSON.stringify(WORDS)}) {
      const box = document.body.appendChild(document.createElement('div'));
      box.style.width = width + 'px';
      box.innerHTML = '<ol class="ham-strip" style="display:flex" aria-label="Pipeline progress"><li class="ham-seg active"><span class="ham-work-mark"></span><span class="ham-chevron-copy"><span class="ham-seg-t">' + stageTrackerChevronFitHtml(words, words, parked) + '</span></span></li></ol>';
      const fit = box.querySelector('.ham-chevron-fit'), full = fit.firstChild;
      const ruler = document.createElement('canvas').getContext('2d'), style = getComputedStyle(fit);
      ruler.font = style.fontWeight + ' ' + style.fontSize + ' ' + style.fontFamily;
      const wrapped = full.getBoundingClientRect().top >= fit.getBoundingClientRect().bottom - 1;
      out.push({ width, words, wrapped, short: fit.dataset.short, height: box.offsetHeight,
        cut: wrapped ? ruler.measureText(fit.dataset.short).width > parseFloat(getComputedStyle(fit, '::before').width) + 0.5 : full.getBoundingClientRect().width > fit.getBoundingClientRect().width + 0.5 });
    }
    document.body.textContent = 'RESULT' + JSON.stringify(out) + 'END';
    </script></body>`);
  const dom = execFileSync(process.env.CHROME_BIN || 'chromium', ['--headless', '--no-sandbox', '--disable-background-networking', '--user-data-dir=' + join(dir, 'profile'), '--dump-dom', pathToFileURL(fixture).href], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'], timeout: 30000 });
  const out = JSON.parse(/RESULT(\[.*\])END/.exec(dom)[1]);
  assert.equal(out.length, 2 * WORDS.length);
  for (const row of out) {
    assert.equal(row.wrapped, row.width === NARROW, JSON.stringify(row));
    assert.equal(row.cut, false, JSON.stringify(row));
    assert.equal(row.short, WORDS.find(w => w[0] === row.words)[2]);
  }
  assert.equal(new Set(out.map(row => row.height)).size, 1, 'no layout shift');
});
