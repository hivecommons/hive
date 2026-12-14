// Self-update contract for the Übersicht widgets (RFC #22969 S-51
// follow-up). The Go side serves each widget's source; this suite checks the
// shipped widget files carry the updater and then EXECUTES the updater's shell
// against fixtures to prove the four properties the design promises:
//   - the configuration block is carried over,
//   - the replacement is backed up and renamed into place,
//   - an up-to-date or opted-out widget is left alone,
//   - a file that is not a hive widget is never clobbered.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawnSync } = require('node:child_process');

const WIDGET_DIR = path.join(__dirname, 'ubersichtwidget');
const WIDGETS = [
  'hive-status',
  'activity',
  'activity-detail',
  'contributors',
  'cost',
  'customers',
  'governor',
];

function readWidget(name) {
  return fs.readFileSync(path.join(WIDGET_DIR, name + '.widget.jsx'), 'utf8');
}

function scriptOf(source) {
  // Evaluate the template literal rather than copying its raw text: the
  // widget's own JS runtime turns \\$2 and \\015 into the shell's \$2 and
  // \015, and the test must run exactly the string the widget runs.
  const m = source.match(/const AUTOUPDATE_SCRIPT = `[\s\S]*?`;/);
  assert.ok(m, 'AUTOUPDATE_SCRIPT template literal is present');
  return new Function(m[0] + '\nreturn AUTOUPDATE_SCRIPT;')();
}

function fill(script, vars) {
  let out = script;
  for (const [k, v] of Object.entries(vars)) out = out.split(k).join(v);
  return out;
}

// runUpdater writes the fixture files and runs the real updater script with a
// stub curl on PATH. Returns the widget dir and the curl invocation count.
function runUpdater(t, opts) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'hive-widget-auto-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));

  const file = opts.file || 'activity.widget.jsx';
  fs.writeFileSync(path.join(dir, file), opts.installed);

  const bin = path.join(dir, '.bin');
  fs.mkdirSync(bin);
  fs.writeFileSync(
    path.join(bin, 'curl'),
    '#!/bin/sh\n' +
      'while [ $# -gt 0 ]; do case "$1" in -D) hdr=$2; shift 2;; -o) body=$2; shift 2;; *) shift;; esac; done\n' +
      'printf "%s\\n" "$HIVE_FAKE_HEADER" > "$hdr"\n' +
      'cp "$HIVE_FAKE_BODY" "$body"\n' +
      'exit "${HIVE_FAKE_RC:-0}"\n',
    { mode: 0o755 },
  );

  const bodyPath = path.join(dir, '.new-source.jsx');
  fs.writeFileSync(bodyPath, opts.body);

  const script = fill(scriptOf(readWidget(opts.widget || 'hive-status')), {
    __HIVE_URL__: 'https://hive.example.test',
    __WIDGET_TOKEN__: 'hwt_test',
    __WIDGET_NAME__: opts.name || 'activity',
    __WIDGET_FILE__: file,
    __UPDATE_STAMP__: path.join(dir, '.stamp'),
    __UPDATE_INTERVAL_S__: '86400',
    __UPDATE_MAX_BYTES__: '262144',
    __UPDATE_TIMEOUT_S__: '20',
    __UPDATE_MARKER__: '// hive-widget-version:',
    __UPDATE_BACKUP_SUFFIX__: '.bak',
    __LEGACY_HEADER__: opts.legacy || '// Hive Activity — Übersicht widget (focused panel)',
  });
  assert.ok(!script.includes('__'), 'every placeholder was filled');

  const res = spawnSync('bash', ['-c', script], {
    cwd: dir,
    encoding: 'utf8',
    env: {
      ...process.env,
      PATH: bin + ':' + process.env.PATH,
      HIVE_FAKE_HEADER: opts.header || 'X-Hive-Widget-Version: sha256:newsource',
      HIVE_FAKE_BODY: bodyPath,
      HIVE_FAKE_RC: String(opts.rc || 0),
    },
  });
  assert.equal(res.status, 0, 'updater exited 0: ' + res.stderr);
  return { dir, file, read: () => fs.readFileSync(path.join(dir, file), 'utf8') };
}

const NEW_BODY = `// Hive Activity — Übersicht widget (focused panel)
// hive-widget-name: activity
// hive-widget-version: sha256:newsource
// hive-widget-config:start
const HIVE_URL = "";
const WIDGET_TOKEN = "";
const SKIN_MODE = "follow";
const POSITION = { top: 600, left: 20 };
const STORAGE_KEY = "hive-activity-widget-pos";
// hive-widget-config:end
export const command = "true";
// NEW BODY CONTENT
`;

const OLD_FILE = `// Hive Activity — Übersicht widget (focused panel)
// hive-widget-name: activity
// hive-widget-version: sha256:oldsource
// hive-widget-config:start
const HIVE_URL = "https://mine.example.test";
const WIDGET_TOKEN = "hwt_mine";
const SKIN_MODE = "acme/nord@1";
const POSITION = { top: 10, left: 20 };
const STORAGE_KEY = "my-key";
// hive-widget-config:end
// OLD BODY CONTENT
`;

test('every shipped widget carries the updater contract', () => {
  for (const name of WIDGETS) {
    const src = readWidget(name);
    for (const needle of [
      '// hive-widget-name: ' + name,
      '// hive-widget-version: sha256:',
      '// hive-widget-config:start',
      '// hive-widget-config:end',
      'const AUTOUPDATE = true;',
      'const UPDATE_INTERVAL_S = 86400;',
      'const UPDATE_MAX_BYTES = ',
      'const UPDATE_BACKUP_SUFFIX = ',
      'const AUTOUPDATE_SCRIPT = `',
    ]) {
      assert.ok(src.includes(needle), `${name} carries ${needle}`);
    }
    assert.ok(
      src.includes('const updateCmd = (AUTOUPDATE && HIVE_URL && WIDGET_TOKEN)'),
      `${name} gates the updater on the opt-out and a configured hive`,
    );
    assert.ok(src.includes('export const command = `${updateCmd}${skinFetch}'),
      `${name} runs the updater before its poll`);
    assert.ok(src.includes('mv -f "$MERGED" "$SELF"'), `${name} renames atomically`);
    assert.ok(src.includes('cp -p "$SELF" "$SELF$SUFFIX"'), `${name} writes a backup`);
    // The template literal must be inert: no JS interpolation of shell vars.
    assert.ok(!scriptOf(src).includes('${'), `${name} updater has no ${'${'} interpolation`);
    // Non-GET: the updater only reads and replaces its own file.
    assert.ok(!/curl[^\n]*-X\s*(POST|PUT|DELETE)/.test(src), `${name} never writes to the hive`);
  }
});

test('updates in place: config preserved, backup written, body replaced', (t) => {
  const run = runUpdater(t, { installed: OLD_FILE, body: NEW_BODY });
  const out = run.read();
  assert.ok(out.includes('// NEW BODY CONTENT'), 'new body installed');
  assert.ok(!out.includes('// OLD BODY CONTENT'), 'old body replaced');
  assert.ok(out.includes('// hive-widget-version: sha256:newsource'), 'marker advanced');
  for (const line of [
    'const HIVE_URL = "https://mine.example.test";',
    'const WIDGET_TOKEN = "hwt_mine";',
    'const SKIN_MODE = "acme/nord@1";',
    'const POSITION = { top: 10, left: 20 };',
    'const STORAGE_KEY = "my-key";',
  ]) {
    assert.ok(out.includes(line), 'configuration carried over: ' + line);
  }
  assert.ok(!out.includes('const HIVE_URL = "";'), 'authoring default not restored');
  const backup = fs.readFileSync(path.join(run.dir, run.file + '.bak'), 'utf8');
  assert.equal(backup, OLD_FILE, 'backup is the previous file verbatim');
  assert.ok(fs.existsSync(path.join(run.dir, '.stamp')), 'stamp recorded');
});

test('a legacy install without markers migrates once by its header line', (t) => {
  const legacy = `// Hive Activity — Übersicht widget (focused panel)
const HIVE_URL = "https://legacy.example.test";
const WIDGET_TOKEN = "hwt_legacy";
const SKIN_MODE = "follow";
const POSITION = { top: 1, left: 2 };
const STORAGE_KEY = "legacy-key";
// LEGACY BODY
`;
  const run = runUpdater(t, { installed: legacy, body: NEW_BODY });
  const out = run.read();
  assert.ok(out.includes('// NEW BODY CONTENT'), 'legacy file updated once');
  assert.ok(out.includes('const HIVE_URL = "https://legacy.example.test";'), 'legacy config kept');
  assert.ok(out.includes('const WIDGET_TOKEN = "hwt_legacy";'), 'legacy token kept');
  assert.ok(out.includes('// hive-widget-version: sha256:newsource'), 'marker added');
});

test('up to date: nothing is rewritten', (t) => {
  const current = OLD_FILE.replace('sha256:oldsource', 'sha256:newsource');
  const run = runUpdater(t, {
    installed: current,
    body: NEW_BODY,
    header: 'X-Hive-Widget-Version: sha256:newsource',
  });
  assert.equal(run.read(), current, 'file untouched');
  assert.ok(!fs.existsSync(path.join(run.dir, run.file + '.bak')), 'no backup');
});

test('fail-safe: a failed fetch leaves the file untouched', (t) => {
  const run = runUpdater(t, { installed: OLD_FILE, body: NEW_BODY, rc: 22 });
  assert.equal(run.read(), OLD_FILE, 'file untouched after a failed fetch');
  assert.ok(!fs.existsSync(path.join(run.dir, run.file + '.bak')), 'no backup');
});

test('an oversized payload is refused', (t) => {
  const body = NEW_BODY + 'x'.repeat(262145);
  const run = runUpdater(t, { installed: OLD_FILE, body });
  assert.equal(run.read(), OLD_FILE, 'oversized payload left the file untouched');
});

test('a file that is not a hive widget is never clobbered', (t) => {
  const mine = `// my own widget
const HIVE_URL = "https://x";
const WIDGET_TOKEN = "hwt_mine";
// MY BODY
`;
  const run = runUpdater(t, { installed: mine, body: NEW_BODY });
  assert.equal(run.read(), mine, 'unmarked file untouched');
  assert.ok(!fs.existsSync(path.join(run.dir, run.file + '.bak')), 'no backup');
});

// Regression: a shipped widget's own updater script CONTAINS the literal
// marker strings (the awk programs and grep guards below mention
// "hive-widget-config:start/end"). A loose /marker/ match therefore matched
// inside the script and the config extraction ran to end of file, duplicating
// the whole widget inside the config block and producing invalid JS. The
// marker match must anchor to the exact comment LINE.
test('markers inside the updater script are not mistaken for the config block', (t) => {
  const real = readWidget('activity');
  const installed = real
    .split('hive-widget-version: sha256:').join('hive-widget-version: sha256:oldinstalled ')
    .replace(/sha256:oldinstalled [^\n]*/, 'sha256:oldsource');
  const body = real
    .split('hive-widget-version: sha256:').join('hive-widget-version: sha256:newsource ')
    .replace(/sha256:newsource [^\n]*/, 'sha256:newsource');
  const run = runUpdater(t, {
    installed,
    body,
    widget: 'activity',
    name: 'activity',
    file: 'activity.widget.jsx',
    legacy: '// Hive Activity — Übersicht widget (focused panel)',
  });
  const out = run.read();
  assert.notEqual(out, installed, 'the update applied');
  assert.equal(
    (out.match(/const AUTOUPDATE_SCRIPT = `/g) || []).length,
    1,
    'exactly one updater script after the merge (no duplicated body)',
  );
  assert.equal(
    (out.match(/^\/\/ hive-widget-config:start$/gm) || []).length,
    1,
    'exactly one config block marker',
  );
  assert.ok(out.includes('hive-widget-version: sha256:newsource'), 'new marker written');
  assert.ok(out.length < installed.length * 1.2, 'merged file did not balloon: ' + out.length);
});

test('shipped widgets anchor the marker matches instead of matching anywhere', () => {
  for (const name of WIDGETS) {
    const src = readWidget(name);
    assert.ok(
      !src.includes('hive-widget-config:start/{f=1'),
      name + ' must not use an unanchored marker match (it matches the updater script text)',
    );
    assert.ok(src.includes('$0==s{f=1;next}'), name + ' extracts the config by exact line match');
    assert.ok(src.includes('$0==e{skip=0;print;next}'), name + ' merges by exact line match');
  }
});
