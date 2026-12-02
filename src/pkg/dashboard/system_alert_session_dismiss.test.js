// System alerts that the server cannot acknowledge still get a Dismiss button
// that hides them for the browser session; GitHub auth/rate banners too.
// Run: node --test src/pkg/dashboard/*.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');

function fnSrc(name) {
  const start = html.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found');
  let depth = 0;
  for (let i = html.indexOf('{', start); i < html.length; i++) {
    if (html[i] === '{') depth++;
    else if (html[i] === '}' && --depth === 0) return html.slice(start, i + 1);
  }
  throw new Error('unbalanced ' + name);
}

function build() {
  const store = {};
  const sessionStorage = {
    getItem: k => (k in store ? store[k] : null),
    setItem: (k, v) => { store[k] = String(v); },
  };
  const banner = { style: {}, innerHTML: '' };
  const window = { _lastStatus: { systemAlerts: [{ id: 'gh-down', severity: 'error', message: 'boom' }] } };
  const document = { getElementById: () => banner };
  const body = fnSrc('renderSystemAlerts') + fnSrc('hideSystemAlertForSession');
  const mk = new Function('sessionStorage', 'window', 'document', 'esc', 'linkifyGitHubRefs', 'stopSystemAlertLinkClicks', 'onboardingGuideTipHtml',
    body + '; return { renderSystemAlerts, hideSystemAlertForSession };');
  const api = mk(sessionStorage, window, document, s => s, s => s, () => {}, () => '');
  return { api, banner, window };
}

test('non-server-dismissable alert has a Dismiss button that hides it', () => {
  const { api, banner, window } = build();
  api.renderSystemAlerts(window._lastStatus.systemAlerts);
  assert.ok(banner.innerHTML.includes('data-action="hideSystemAlertForSession"'));
  api.hideSystemAlertForSession('gh-down');
  assert.strictEqual(banner.style.display, 'none');
  assert.strictEqual(banner.innerHTML, '');
});

test('gh auth and rate banners are dismissable', () => {
  assert.ok(html.includes('data-action="dismissGhAuthAlert"'));
  assert.ok(html.includes('data-action="dismissGhRateAlert"'));
});
