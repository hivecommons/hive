// Avatar image URLs must use the canonical avatars.githubusercontent.com form.
// The old github.com/<login>.png answered with a 302 to that host — a
// cross-origin redirect Safari and Chrome refuse for image loads ("Origin ...
// is not allowed by Access-Control-Allow-Origin"), which broke every
// contributor avatar — and 404ed for a login with no GitHub account, so the
// console showed failed loads (e.g. kubestellar-bot-zz1.png) on every load.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, 'static-src/js/contributors.js'), 'utf8');
const fn = name => {
  const found = source.match(new RegExp('function ' + name + '\\([^\\n]*\\) \\{[\\s\\S]*?\\n    \\}'));
  assert.ok(found, name);
  return found[0];
};

function load() {
  const ctx = vm.createContext({
    esc: s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
  });
  for (const name of ['ghProfileURL', 'ghAvatarURL', 'avatarProfileLink', 'avatarImg', 'linkedAvatar']) {
    vm.runInContext(fn(name), ctx);
  }
  return ctx;
}

test('ghAvatarURL builds the canonical avatar CDN url, with an optional size', () => {
  const ctx = load();
  assert.equal(ctx.ghAvatarURL('octocat'), 'https://avatars.githubusercontent.com/octocat');
  assert.equal(ctx.ghAvatarURL('octocat', 64), 'https://avatars.githubusercontent.com/octocat?s=64');
  assert.equal(ctx.ghAvatarURL(''), 'https://avatars.githubusercontent.com/');
  // A login that needs URL encoding stays encoded.
  assert.equal(ctx.ghAvatarURL('a b'), 'https://avatars.githubusercontent.com/a%20b');
});

test('linkedAvatar falls back to the avatar CDN, never the redirecting github.com form', () => {
  const ctx = load();
  const html = ctx.linkedAvatar('octocat', 28, '@octocat', '');
  assert.ok(html.includes('src="https://avatars.githubusercontent.com/octocat"'), html);
  assert.ok(!html.includes('github.com/octocat.png'), html);
  // The profile LINK still points at github.com.
  assert.ok(html.includes('href="https://github.com/octocat"'), html);
  // An explicit avatar_url from the API still wins.
  const stored = ctx.linkedAvatar('octocat', 28, '@octocat', 'https://avatars.githubusercontent.com/u/583231?v=4');
  assert.ok(stored.includes('src="https://avatars.githubusercontent.com/u/583231?v=4"'), stored);
});
