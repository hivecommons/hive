// The words on dialog buttons: a button says what pressing it does, never
// "OK", and a question never explains what "OK" would mean.
// Run: node --test src/pkg/dashboard/dialog_words.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const dir = path.join(__dirname, 'static-src/js');
const files = fs.readdirSync(dir).map(name => [name, fs.readFileSync(path.join(dir, name), 'utf8')]);

// The argument text of every call of `name`, strings and nesting respected.
function calls(text, name) {
  const out = [];
  for (const m of text.matchAll(new RegExp('(?<!function )\\b' + name + '\\(', 'g'))) {
    let depth = 1, quote = '', i = m.index + m[0].length;
    const start = i;
    for (; depth && i < text.length; i++) {
      const c = text[i];
      if (quote) { if (c === '\\') i++; else if (c === quote) quote = ''; }
      else if (c === "'" || c === '"' || c === '`') quote = c;
      else if ('([{'.includes(c)) depth++;
      else if (')]}'.includes(c)) depth--;
    }
    out.push({ args: text.slice(start, i - 1).trim(), line: text.slice(0, start).split('\n').length });
  }
  return out;
}

test('every confirmation and prompt names its button', () => {
  const bad = [];
  for (const [name, text] of files) {
    for (const fn of ['hiveConfirm', 'hivePrompt']) {
      for (const { args, line } of calls(text, fn)) {
        // A variable or a helper's result carries its label elsewhere.
        if (/^[\w$.[\]]+$/.test(args) || /^\w+\([^)]*\)$/.test(args)) continue;
        if (!/\bconfirmLabel\b/.test(args)) bad.push(name + ':' + line + ' ' + args.slice(0, 80));
      }
    }
  }
  assert.deepEqual(bad, []);
});

test('no button is called OK, Yes or No, and no question explains the button', () => {
  for (const [name, text] of files) {
    assert.doesNotMatch(text, /confirmLabel: '(OK|Ok|Yes|No|Submit)'/, name);
    for (const { args, line } of calls(text, 'hiveConfirm')) assert.doesNotMatch(args, /\bOK\b/, name + ':' + line);
  }
});

test('a confirmation that deletes says so on a red button', () => {
  for (const [name, text] of files) {
    for (const { args, line } of calls(text, 'hiveConfirm')) {
      if (/confirmLabel: '(Delete|Remove|Discard|Disconnect)\b/.test(args) && /danger: false/.test(args)) assert.fail(name + ':' + line);
    }
  }
});
