// Bundle emission-order guard.
//
// static/index.html is a plain concatenation of static-src/ per manifest.txt,
// so every source file shares one script scope: a top-level `const`/`let` in a
// later file is a lexical binding the whole script can see, and reading it
// before its declaration runs throws ReferenceError from the temporal dead
// zone (even behind `typeof`). A top-level `var` is hoisted but stays
// `undefined` until its assignment line runs.
//
// That is harmless while the script only does work at DOMContentLoaded. It is
// not harmless in the served shell: webstatic.ExternalizeDashboardScript loads
// the bundle with `defer`, so document.readyState is already 'interactive'
// when it executes and js/skins.js takes its `else init();` branch in the
// middle of the bundle. Any declaration that path can reach must be emitted
// before js/skins.js.
//
// This test pins that contract. It caught the live hosted-hive failures where
// NAV_GROUP_DEFAULT_ORDER.slice() ran before nav-groups.js assigned it, and
// the HIVE_MODAL_SCROLL_EPS / _acmmEvalData reads threw from their TDZ.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const SRC = path.join(__dirname, 'static-src');
const MANIFEST = path.join(SRC, 'manifest.txt');

const manifest = fs
  .readFileSync(MANIFEST, 'utf8')
  .split('\n')
  .map(line => line.trim())
  .filter(line => line && !line.startsWith('#'));

const scripts = manifest
  .filter(name => name.endsWith('.js'))
  .map((name, index) => ({ name, index, text: fs.readFileSync(path.join(SRC, name), 'utf8') }));

const indexOfFile = name => {
  const found = scripts.findIndex(script => script.name === name);
  assert.notEqual(found, -1, `${name} is not emitted by manifest.txt`);
  return scripts[found].index;
};

// Blank comments and string/template literals, preserving offsets and line
// breaks, so identifier and brace scans do not read prose.
function maskLiterals(text) {
  const out = text.split('');
  const blank = (from, to) => {
    for (let k = from; k < to; k += 1) if (out[k] !== '\n') out[k] = ' ';
  };
  let i = 0;
  while (i < text.length) {
    const c = text[i];
    if (c === '/' && text[i + 1] === '/') {
      let j = text.indexOf('\n', i);
      if (j < 0) j = text.length;
      blank(i, j);
      i = j;
    } else if (c === '/' && text[i + 1] === '*') {
      let j = text.indexOf('*/', i + 2);
      j = j < 0 ? text.length : j + 2;
      blank(i, j);
      i = j;
    } else if (c === "'" || c === '"' || c === '`') {
      let j = i + 1;
      while (j < text.length) {
        if (text[j] === '\\') { j += 2; continue; }
        if (text[j] === c) { j += 1; break; }
        j += 1;
      }
      blank(i, j);
      i = j;
    } else {
      i += 1;
    }
  }
  return out.join('');
}

const DECLARATION = /^\s*(const|let|var)\s+([A-Za-z_$][\w$]*)/;
const NOT_A_STATEMENT = /^\s*(?:function\b|async\s+function\b|\}|$|\/\/)/;

// Split each file into its script-level declarations and the statements that
// execute while the bundle is evaluated (brace depth 0). Bodies of functions
// declared in the file run later, so they are not "top level" here even when
// the file's own indentation style puts them at four spaces.
function analyze(script) {
  const declarations = [];
  const statements = [];
  const lines = script.masked.split('\n');
  let depth = 0;
  lines.forEach((line, i) => {
    if (depth === 0) {
      const declaration = line.match(DECLARATION);
      if (declaration) {
        declarations.push({
          kind: declaration[1],
          name: declaration[2],
          file: script.name,
          fileIndex: script.index,
          line: i + 1,
          text: line,
        });
      } else if (!NOT_A_STATEMENT.test(line)) {
        statements.push({ line: i + 1, text: line });
      }
    }
    for (const ch of line) {
      if (ch === '{') depth += 1;
      else if (ch === '}') depth = Math.max(0, depth - 1);
    }
  });
  return { declarations, statements };
}

for (const script of scripts) {
  script.masked = maskLiterals(script.text);
  Object.assign(script, analyze(script));
}

const declarations = scripts.flatMap(script => script.declarations);
const declarationOf = name => declarations.filter(decl => decl.name === name);

// The one file that runs application code while the bundle is still being
// evaluated: js/skins.js calls init() immediately unless readyState is
// 'loading', and a `defer` script runs at 'interactive'.
function evalTrigger() {
  const hits = scripts.filter(script =>
    /document\.readyState\s*===\s*'loading'/.test(script.text) && /else init\(\);/.test(script.masked));
  assert.equal(hits.length, 1,
    'expected exactly one file with the "readyState loading ? DOMContentLoaded : init()" pattern');
  return hits[0];
}

const trigger = evalTrigger();

// Reported from a live hosted hive. Each entry records why the symbol is read
// during bundle evaluation and therefore has to be declared first.
const EAGER_SYMBOLS = [
  {
    name: 'NAV_GROUP_DEFAULT_ORDER',
    why: 'dashboardNormalizeSnapshot -> navGroupsNormalizeOrder -> navGroupsDefaultOrder calls .slice() on it from js/skins.js init, which runs mid-bundle under defer; a `var` is still undefined there',
  },
  {
    name: 'HIVE_MODAL_SCROLL_EPS',
    why: 'hiveModalScrollInit is a hoisted function declaration, so layout/skins evaluation can call it before js/tooltips-dialogs.js has run; the `const` is in its TDZ there',
  },
  {
    name: '_acmmEvalData',
    why: 'js/sections.js reads it through an ineffective `typeof` guard from the section-card path reachable from init; a `let` in its TDZ throws even for typeof',
  },
];

test('bundle: eval-time declarations are emitted before the init trigger', () => {
  for (const symbol of EAGER_SYMBOLS) {
    const decls = declarationOf(symbol.name);
    assert.equal(decls.length, 1,
      `${symbol.name} must have exactly one script-level declaration, found ${decls.length}`);
    const decl = decls[0];
    assert.ok(decl.fileIndex < trigger.index,
      `${symbol.name} is declared in ${decl.file}:${decl.line}, emitted after ${trigger.name} ` +
      `(the file whose init runs while the bundle is still evaluating). ${symbol.why}. ` +
      'Move the declaration into a file the generator emits before the trigger, e.g. js/init-declarations.js.');
    assert.ok(/=\s*\S/.test(decl.text),
      `${symbol.name} must be declared with an initializer in ${decl.file}:${decl.line}, ` +
      'or earlier-emitted code sees undefined/hits the TDZ before the value exists');
  }
});

test('bundle: the eval-time trigger file does not read later lexical declarations', () => {
  // Names the trigger file declares itself shadow the bundle-level binding.
  const declaredInTrigger = new Set(
    (trigger.masked.match(/\b(?:const|let|var|function)\s+([A-Za-z_$][\w$]*)/g) || [])
      .map(stmt => stmt.replace(/^(?:const|let|var|function)\s+/, '')),
  );
  for (const decl of declarations) {
    if (decl.fileIndex <= trigger.index) continue;
    if (decl.kind === 'var') continue;
    if (declaredInTrigger.has(decl.name)) continue;
    const reference = new RegExp(`(?<![\\w$.])${decl.name.replace(/\$/g, '\\$')}(?![\\w$])`);
    assert.ok(!reference.test(trigger.masked),
      `${trigger.name} reads ${decl.name}, declared later in ${decl.file}:${decl.line}. ` +
      'Under `defer` that read runs during bundle evaluation and the binding is in its TDZ.');
  }
});

test('bundle: top-level statements do not read later lexical declarations', () => {
  for (const script of scripts) {
    for (const statement of script.statements) {
      for (const decl of declarations) {
        if (decl.fileIndex <= script.index || decl.kind === 'var') continue;
        const reference = new RegExp(`(?<![\\w$.])${decl.name.replace(/\$/g, '\\$')}(?![\\w$])`);
        assert.ok(!reference.test(statement.text),
          `${script.name}:${statement.line} runs during bundle evaluation and reads ${decl.name}, ` +
          `declared later in ${decl.file}:${decl.line} (TDZ).`);
      }
    }
  }
});

test('bundle: init-declarations.js is emitted first in the main script', () => {
  const mainScriptOpen = indexOfFile('js/core.js');
  const declFile = indexOfFile('js/init-declarations.js');
  assert.equal(declFile, mainScriptOpen + 1,
    'js/init-declarations.js must be emitted immediately after js/core.js so the eval-time ' +
    'declarations are initialized before any other main-script file runs');
});
