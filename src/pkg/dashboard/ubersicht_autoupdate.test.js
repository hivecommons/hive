// hivecommons/hive#24860: refuse inside an agent pane, isolate tmux.
require('../../../bin/lib/test-agent-pane-guard.js');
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

// NEW_BODY_BUILT is the same served source with the built-at line the
// endpoint stamps; the updater accepts it only when the served build time is
// strictly newer than the install's.
const NEW_BODY_BUILT = NEW_BODY.replace(
  '// hive-widget-version: sha256:newsource',
  '// hive-widget-version: sha256:newsource\nconst WIDGET_BUILT_AT = 2000;',
);

// OLD_FILE_BUILT records a build time from an earlier install.
const OLD_FILE_BUILT = OLD_FILE.replace(
  '// hive-widget-version: sha256:oldsource',
  '// hive-widget-version: sha256:oldsource\nconst WIDGET_BUILT_AT = 1000;',
);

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
      'const WIDGET_BUILT_AT = ',
      'const AUTOUPDATE_SCRIPT = `',
    ]) {
      assert.ok(src.includes(needle), `${name} carries ${needle}`);
    }
    // The monotonic guard reads the served build time and refuses anything
    // that is not strictly newer than the recorded install time.
    assert.ok(src.includes('^X-Hive-Widget-Built-At:'), `${name} reads the built-at header`);
    assert.ok(src.includes('[ "$NEW_BUILT" -gt "$OLD_BUILT" ]'), `${name} compares build times`);
    assert.ok(src.includes('-z "$OLD_BUILT_LINE"'), `${name} migrates only an unrecorded install`);
    assert.ok(
      src.includes('const updateCmd = (AUTOUPDATE && HIVE_URL && WIDGET_TOKEN)'),
      `${name} gates the updater on the opt-out and a configured hive`,
    );
    assert.ok(src.includes('export const command = `${updateCmd}CODE='),
      `${name} runs the updater before its poll`);
    // The palette refresh runs AFTER the data read: it compares the digest
    // that read reported (X-Hive-Skin-Digest) with the cached palette's.
    assert.ok(src.includes('[ -n "$CODE" ] || CODE=000; ${skinFetch}echo '),
      `${name} refreshes the palette after the poll so it can follow the digest`);
    assert.ok(src.includes('const DATA_HEADERS = '), `${name} records its response headers`);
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

// The regression this guard exists for: a hive running an OLDER build serves
// older widget source. Its digest differs, so the old updater replaced the
// file and silently stripped the newer features. A strictly-older build time
// must never replace.
test('an older served build does not downgrade a newer install', (t) => {
  const installed = OLD_FILE_BUILT
    .replace('sha256:oldsource', 'sha256:newerinstall')
    .replace('const WIDGET_BUILT_AT = 1000;', 'const WIDGET_BUILT_AT = 2000;');
  const run = runUpdater(t, {
    installed,
    body: NEW_BODY_BUILT,
    header: 'X-Hive-Widget-Version: sha256:newsource\nX-Hive-Widget-Built-At: 1500',
  });
  assert.equal(run.read(), installed, 'newer install untouched');
  assert.ok(!fs.existsSync(path.join(run.dir, run.file + '.bak')), 'no backup');
});

test('a strictly newer served build does replace and records its built-at', (t) => {
  const run = runUpdater(t, {
    installed: OLD_FILE_BUILT,
    body: NEW_BODY_BUILT,
    header: 'X-Hive-Widget-Version: sha256:newsource\nX-Hive-Widget-Built-At: 2000',
  });
  const out = run.read();
  assert.ok(out.includes('// NEW BODY CONTENT'), 'newer body installed');
  assert.ok(out.includes('const WIDGET_BUILT_AT = 2000;'), 'new built-at recorded');
  assert.ok(out.includes('const HIVE_URL = "https://mine.example.test";'), 'config preserved');
  assert.ok(fs.existsSync(path.join(run.dir, run.file + '.bak')), 'backup written');
});

test('an equal served build is a no-op even when the digest differs', (t) => {
  const installed = OLD_FILE_BUILT.replace('sha256:oldsource', 'sha256:somethingelse');
  const run = runUpdater(t, {
    installed,
    body: NEW_BODY_BUILT,
    header: 'X-Hive-Widget-Version: sha256:newsource\nX-Hive-Widget-Built-At: 1000',
  });
  assert.equal(run.read(), installed, 'equal build time leaves the file unchanged');
});

// One-time migration: a hive too old to send X-Hive-Widget-Built-At may still
// upgrade an install that has not recorded a built-at. Once recorded, the
// missing header can never strip it back out.
test('a missing built-at header migrates an unrecorded install once', (t) => {
  const run = runUpdater(t, {
    installed: OLD_FILE,
    body: NEW_BODY_BUILT,
    header: 'X-Hive-Widget-Version: sha256:newsource',
  });
  const out = run.read();
  assert.ok(out.includes('// NEW BODY CONTENT'), 'unrecorded install migrated');
  assert.ok(out.includes('const WIDGET_BUILT_AT = 2000;'), 'built-at recorded from the body');
});

test('a missing built-at header never downgrades a recorded install', (t) => {
  const run = runUpdater(t, {
    installed: OLD_FILE_BUILT,
    body: NEW_BODY_BUILT,
    header: 'X-Hive-Widget-Version: sha256:newsource',
  });
  assert.equal(run.read(), OLD_FILE_BUILT, 'recorded install untouched by an old hive');
});

test('a malformed built-at header is ignored safely', (t) => {
  // Recorded install: a garbage header is treated as unknown, never newer.
  const run = runUpdater(t, {
    installed: OLD_FILE_BUILT,
    body: NEW_BODY_BUILT,
    header: 'X-Hive-Widget-Version: sha256:newsource\nX-Hive-Widget-Built-At: not-a-number',
  });
  assert.equal(run.read(), OLD_FILE_BUILT, 'malformed header cannot downgrade');
  // Unrecorded install: the same garbage falls back to the one-time migration.
  const run2 = runUpdater(t, {
    installed: OLD_FILE,
    body: NEW_BODY_BUILT,
    header: 'X-Hive-Widget-Version: sha256:newsource\nX-Hive-Widget-Built-At: 12x',
  });
  assert.ok(run2.read().includes('// NEW BODY CONTENT'), 'malformed header still permits the one-time migration');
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
    .replace(/sha256:oldinstalled [^\n]*/, 'sha256:oldsource')
    .replace('const WIDGET_BUILT_AT = 0;', 'const WIDGET_BUILT_AT = 1000;');
  const body = real
    .split('hive-widget-version: sha256:').join('hive-widget-version: sha256:newsource ')
    .replace(/sha256:newsource [^\n]*/, 'sha256:newsource')
    .replace('const WIDGET_BUILT_AT = 0;', 'const WIDGET_BUILT_AT = 2000;');
  const run = runUpdater(t, {
    installed,
    body,
    widget: 'activity',
    name: 'activity',
    file: 'activity.widget.jsx',
    legacy: '// Hive Activity — Übersicht widget (focused panel)',
    header: 'X-Hive-Widget-Version: sha256:newsource\nX-Hive-Widget-Built-At: 2000',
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
