// Clanker-requested activity view and cannot-act banners (#23935).
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const dir = path.join(__dirname, 'static-src', 'js');
const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');

function extract(file, name) {
  const src = fs.readFileSync(path.join(dir, file), 'utf8');
  const start = src.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found');
  let depth = 0;
  for (let i = src.indexOf('{', start); i < src.length; i++) {
    if (src[i] === '{') depth++;
    else if (src[i] === '}' && --depth === 0) return src.slice(start, i + 1);
  }
  throw new Error('unbalanced ' + name);
}

function el() {
  const attrs = { hidden: '' };
  return {
    innerHTML: '', style: {},
    setAttribute: (k, v) => { attrs[k] = v; }, removeAttribute: k => { delete attrs[k]; },
    get hidden() { return 'hidden' in attrs; },
  };
}

function loadBanner() {
  const els = { 'clanker-requested-banner': el(), 'clanker-requested-note': el(), 'clanker-requested-banner-list': el() };
  const body = extract('banners.js', 'clankerRequestedWarningLines') + '\n' + extract('banners.js', 'renderClankerRequestedBanner') +
    '\nreturn renderClankerRequestedBanner;';
  const render = new Function('document', 'escapeHtml', body)({ getElementById: id => els[id] || null }, esc);
  return { render, els };
}

test('a warning names its repository and cause, and clears when gone', () => {
  const { render, els } = loadBanner();
  render({ clankerRequested: { repos: [{ repo: 'o/r', warnings: [{ cause: 'refused_writes', message: 'GitHub refused <writes>' }] }] } });
  assert.strictEqual(els['clanker-requested-banner'].hidden, false);
  const html = els['clanker-requested-banner-list'].innerHTML;
  assert.match(html, /o\/r/);
  assert.match(html, /refused_writes/);
  assert.match(html, /&lt;writes&gt;/);
  assert.strictEqual(els['clanker-requested-note'].hidden, true);

  render({ clankerRequested: { repos: [{ repo: 'o/r', warnings: [] }] } });
  assert.strictEqual(els['clanker-requested-banner'].hidden, true);
  assert.strictEqual(els['clanker-requested-banner-list'].innerHTML, '');
});

test('a hive without event delivery shows the backstop-only note and no warning', () => {
  const { render, els } = loadBanner();
  render({ clankerRequested: { backstopOnly: true, repos: [{ repo: 'o/r', warnings: [] }] } });
  assert.strictEqual(els['clanker-requested-note'].hidden, false);
  assert.strictEqual(els['clanker-requested-banner'].hidden, true);
});

test('the activity view lists each window and the reopen share', () => {
  const fn = new Function('esc', extract('config-governor.js', 'clankerRequestedActivityHtml') + '\nreturn clankerRequestedActivityHtml;')(esc);
  const a = { closed: 2, reclosed: 1, parked: 1, wouldClose: 1, reopened: 1, reopenedPercent: 50, skipped: 1, lastClosedAt: '2026-12-15T10:00:00Z' };
  const html = fn({ repos: [{ repo: 'o/r', action: 'close', windows: { '24h': a, '7d': a, '30d': a } }] });
  for (const want of ['24h', '7d', '30d', 'Re-closed', 'Would close', '1 (50%)', '2026-12-15T10:00:00Z']) {
    assert.ok(html.includes(want), 'missing ' + want);
  }
  assert.match(fn(null), /No repository has the policy active/);
});

test('the backstop-only note is informational and in plain words', () => {
  for (const file of ['static-src/html/root-notices.html', 'static/index.html']) {
    const html = fs.readFileSync(path.join(__dirname, file), 'utf8');
    assert.ok(html.includes('<div id="clanker-requested-note" class="gh-app-install-banner operator-issue" hidden>'), file);
    assert.ok(html.includes('GitHub has never sent this hive an event'), file);
    assert.ok(!html.includes('backstop poll alone'), file);
  }
});
