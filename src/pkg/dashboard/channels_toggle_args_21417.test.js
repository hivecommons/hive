// #21417: channelsToggle declares data-arg-types="t,s,s", so group and key must
// sit in data-arg1 and data-arg2. The click handler receives them through
// hiveResolveActionArgs, which treats type t as the element itself.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const read = f => fs.readFileSync(path.join(__dirname, 'static-src', 'js', f), 'utf8');

function fn(s, name) {
  const start = s.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found');
  let i = s.indexOf('{', s.indexOf(')', start));
  let depth = 0;
  for (; i < s.length; i++) {
    if (s[i] === '{') depth++;
    else if (s[i] === '}' && --depth === 0) return s.slice(start, i + 1);
  }
  throw new Error('unbalanced ' + name);
}

const yamlHint = p => `[${p}]`;
const channelsToggle = new Function('yamlHint', fn(read('config-governor.js'), 'channelsToggle') + '\nreturn channelsToggle;')(yamlHint);
const resolveArgs = new Function(fn(read('tooltips-dialogs.js'), 'hiveResolveActionArgs') + '\nreturn hiveResolveActionArgs;')();

function attrsOf(html) {
  const tag = html.match(/<div class="config-toggle-switch[^>]*>/)[0];
  const dataset = {};
  for (const m of tag.matchAll(/data-([a-z0-9-]+)="([^"]*)"/g)) {
    dataset[m[1].replace(/-([a-z])/g, (_, c) => c.toUpperCase())] = m[2];
  }
  return dataset;
}

test('channelsToggle passes element, group and key to toggleChannelsFlag', () => {
  const el = { dataset: attrsOf(channelsToggle('githubMentions', 'enabled', false, 'Enable @-mention trigger', 'github.mentions.enabled', '')) };
  assert.strictEqual(el.dataset.action, 'toggleChannelsFlag');
  assert.deepStrictEqual(resolveArgs(el, {}), [el, 'githubMentions', 'enabled']);
});

test('built dashboard index.html carries the same channelsToggle arguments', () => {
  const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
  assert.ok(html.includes('data-arg1="${group}" data-arg2="${key}" data-arg-types="t,s,s"'));
  assert.ok(!html.includes('data-arg0="${group}" data-arg1="${key}" data-arg-types="t,s,s"'));
});
