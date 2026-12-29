'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { execFileSync, spawnSync } = require('node:child_process');
const { test } = require('node:test');
const { rejectedField, writeRecord, readResult, deleteRecord, deleteLeftovers, rewriteProblem } = require('./fix-push.js');

const token = 'ghs_test_not_a_real_secret';
const taskID = 'task/123';
const script = path.join(__dirname, 'fix-push.js');

function fixture(t) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'hive-fix-push-test-'));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  const checkout = path.join(root, 'checkout');
  const home = path.join(root, 'home');
  const dir = path.join(root, 'keys');
  fs.mkdirSync(checkout);
  fs.mkdirSync(home);
  const env = {
    ...Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith('GIT_'))),
    HOME: home, GIT_CONFIG_NOSYSTEM: '1', GIT_CONFIG_GLOBAL: path.join(home, '.gitconfig'),
    HIVE_FIX_PUSH_DIR: dir, HIVE_FIX_PUSH_TASK: taskID,
  };
  const git = (...args) => execFileSync('git', args, { cwd: checkout, env, encoding: 'utf8' }).trim();
  git('init', '--initial-branch=main');
  git('config', 'user.name', 'Test Contributor');
  git('config', 'user.email', 'test@example.invalid');
  git('commit', '--allow-empty', '-m', 'PR head');
  const head = git('rev-parse', 'HEAD');
  const record = {
    task_id: taskID, task_gen: 1, repo: 'base/project', host: 'github.com', number: 42,
    head_repo: 'fork/project', head_ref: 'fix/branch', head_sha: head,
    token, expires_at: new Date(Date.now() + 600000).toISOString(),
  };
  const persist = (patch = {}) => assert.equal(writeRecord(dir, { ...record, ...patch }), true);
  const dummyGit = path.join(root, 'git');
  const realGit = execFileSync('which', ['git'], { encoding: 'utf8' }).trim();
  fs.writeFileSync(dummyGit, `#!/usr/bin/env node
const args = process.argv.slice(2);
if (args[0] === 'push') process.exit(99);
const result = require('child_process').spawnSync(${JSON.stringify(realGit)}, args, { stdio: 'inherit' });
process.exit(result.status ?? 1);
`, { mode: 0o700 });
  const run = (extra = {}, pr = 'base/project#42') => spawnSync(process.execPath, [script, '--pr', pr], {
    cwd: checkout, env: { ...env, PATH: `${root}${path.delimiter}${process.env.PATH}`, ...extra }, encoding: 'utf8',
  });
  return { root, checkout, home, dir, git, head, persist, run, dummyGit, realGit };
}

// testdata/fix-push-credential.golden.json is the hub's own frame:
// TestFixPushCredentialGolden compares what the hub sends with it.
test('#26510 the record built from the hub\'s frame is accepted, and a rejection names only the field', t => {
  const { task_assign: task, fix_push_credential: frame } = JSON.parse(
    fs.readFileSync(path.join(__dirname, '..', '..', 'testdata', 'fix-push-credential.golden.json'), 'utf8'));
  const [pr] = task.fix_prs;
  const record = {
    task_id: frame.task_id, task_gen: frame.task_gen, host: task.host, repo: pr.repo, number: pr.number,
    head_repo: pr.head_repo, head_ref: pr.head_ref, head_sha: pr.head_sha,
    token: frame.github_token, expires_at: frame.token_expires_at,
  };
  assert.match(record.token, /\..*-|-.*\./, 'the golden token must keep the dots and hyphens of a real one');
  assert.equal(rejectedField(record), '');
  assert.equal(rejectedField({ ...record, token }), '', 'the older token shape still works');
  const { dir } = fixture(t);
  assert.equal(writeRecord(dir, record), true);
  for (const [field, bad] of Object.entries({
    host: 'https://github.com', repo: 'org', head_repo: 'org/..', number: 0, head_sha: '0123456',
    head_ref: '', token: 'two\nlines', expires_at: 'soon',
  })) {
    assert.equal(rejectedField({ ...record, [field]: bad }), field);
    assert.equal(writeRecord(dir, { ...record, [field]: bad }), false);
  }
  for (const bad of ['', 'has space', undefined]) assert.equal(rejectedField({ ...record, token: bad }), 'token');
});

test('lent push records are private, task-scoped, and removable', t => {
  const { dir, persist, run } = fixture(t);
  assert.equal(run().status, 3);
  persist({ expires_at: new Date(0).toISOString() });
  const [file] = fs.readdirSync(dir);
  assert.equal(fs.statSync(path.join(dir, file)).mode & 0o777, 0o600);
  const record = JSON.parse(fs.readFileSync(path.join(dir, file), 'utf8'));
  for (const host of [undefined, '', 'https://github.ibm.com', 'github.com@other.example', 'github.com/path', 'github.com:443']) {
    assert.equal(writeRecord(dir, { ...record, host }), false, `invalid forge host: ${host}`);
  }
  assert.equal(run({}, 'base/project#43').status, 3);
  assert.equal(run().status, 4);
  deleteRecord(dir, taskID);
  assert.deepEqual(fs.readdirSync(dir), []);
  persist();
  fs.writeFileSync(path.join(dir, `${file}.unused.tmp`), '');
  fs.writeFileSync(path.join(dir, 'unrelated.cache'), '');
  deleteLeftovers(dir);
  assert.deepEqual(fs.readdirSync(dir), ['unrelated.cache']);
});

test('lent push checks ancestry and refuses workflow changes introduced by a merge', t => {
  const { checkout, dir, git, head, persist, run } = fixture(t);
  git('checkout', '-b', 'base');
  fs.mkdirSync(path.join(checkout, '.github', 'workflows'), { recursive: true });
  fs.writeFileSync(path.join(checkout, '.github', 'workflows', 'test.yml'), 'name: test\n');
  git('add', '.github/workflows/test.yml');
  git('commit', '-m', 'Workflow on base');
  persist({ head_sha: git('rev-parse', 'HEAD') });
  git('checkout', 'main');
  assert.equal(run().status, 5);
  assert.deepEqual(readResult(dir, taskID), {});
  git('commit', '--allow-empty', '-m', 'Fix');
  git('merge', '--no-edit', 'base');
  persist({ head_sha: head });
  assert.equal(run().status, 6);
  assert.deepEqual(readResult(dir, taskID), { lent_push_result: 'refused', lent_push_detail: 'workflow-files' });
});

test('lent push ignores configured URL rewrites and helpers and sends only the assigned ref', t => {
  const { root, home, dir, git, persist, run, dummyGit, realGit } = fixture(t);
  const url = 'https://github.com/fork/project.git';
  fs.writeFileSync(path.join(home, '.gitconfig'), `[credential]\n\thelper = store\n[url "git@github.com:"]\n\tinsteadOf = https://github.com/\n`);
  git('config', 'url.ssh://not-the-forge.invalid/push.pushInsteadOf', url);
  git('config', '--add', 'credential.helper', 'cache');
  git('commit', '--allow-empty', '-m', 'Signed fix', '-s');
  const head = git('rev-parse', 'HEAD');
  fs.writeFileSync(dummyGit, `#!/usr/bin/env node
const fs = require('fs');
const { execFileSync } = require('child_process');
const args = process.argv.slice(2);
const real = ${JSON.stringify(realGit)};
if (args[0] !== 'push') {
  const result = require('child_process').spawnSync(real, args, { stdio: 'inherit' });
  process.exit(result.status ?? 1);
}
const url = execFileSync(real, ['ls-remote', '--get-url', args[1]], { encoding: 'utf8' }).trim();
const password = execFileSync(real, ['credential', 'fill'], {
  input: 'protocol=https\\nhost=' + new URL(url).host + '\\n\\n', encoding: 'utf8',
});
fs.writeFileSync(${JSON.stringify(path.join(root, 'observed.json'))}, JSON.stringify({
  args, url, lent: password.includes('password=' + process.env.HIVE_FIX_PUSH_TOKEN),
}));
if (process.env.PUSH_ERROR) {
  console.error(process.env.PUSH_ERROR.replace('SECRET', process.env.HIVE_FIX_PUSH_TOKEN));
  process.exit(1);
}
`, { mode: 0o700 });
  persist();
  assert.equal(run({ PUSH_ERROR: '[rejected] (fetch first)' }).status, 7);
  assert.deepEqual(readResult(dir, taskID), {});
  const refused = run({ PUSH_ERROR: 'remote: Permission to fork/project.git denied to SECRET.' });
  assert.equal(refused.status, 8);
  assert.ok(!refused.stderr.includes(token));
  assert.deepEqual(readResult(dir, taskID), { lent_push_result: 'refused', lent_push_detail: 'remote: Permission to fork/project.git denied to ***.' });
  for (const host of ['github.com', 'github.ibm.com']) {
    deleteRecord(dir, taskID);
    persist({ host });
    const pushURL = `https://${host}/fork/project.git`;
    const pushed = run();
    assert.equal(pushed.status, 0, pushed.stderr);
    assert.ok(pushed.stdout.includes(head));
    const observed = JSON.parse(fs.readFileSync(path.join(root, 'observed.json'), 'utf8'));
    assert.deepEqual(observed, { args: ['push', pushURL, 'HEAD:refs/heads/fix/branch'], url: pushURL, lent: true });
    assert.deepEqual(readResult(dir, taskID), { lent_push_result: 'pushed', lent_push_detail: '' });
  }
});

test('lent push reports refused only for a GitHub refusal; other failures are retryable', t => {
  const { dir, git, persist, run, dummyGit, realGit } = fixture(t);
  fs.writeFileSync(dummyGit, `#!/usr/bin/env node
const args = process.argv.slice(2);
if (args[0] === 'push') {
  console.error(process.env.PUSH_ERROR);
  process.exit(1);
}
const result = require('child_process').spawnSync(${JSON.stringify(realGit)}, args, { stdio: 'inherit' });
process.exit(result.status ?? 1);
`, { mode: 0o700 });
  git('commit', '--allow-empty', '-m', 'Fix');
  const refusals = [
    ' ! [remote rejected] HEAD -> fix/branch (protected branch hook declined)',
    'remote: Permission to fork/project.git denied to someone.',
    'remote: Write access to repository not granted.',
    "fatal: unable to access 'https://github.com/fork/project.git/': The requested URL returned error: 403",
    'remote: error: GH006: Protected branch update failed for refs/heads/fix/branch.',
  ];
  for (const message of refusals) {
    deleteRecord(dir, taskID);
    persist();
    const out = run({ PUSH_ERROR: message });
    assert.equal(out.status, 8, `${message}: ${out.stderr}`);
    assert.equal(readResult(dir, taskID).lent_push_result, 'refused', message);
  }
  const retryable = [
    "fatal: unable to access 'https://github.com/fork/project.git/': Could not resolve host: github.com",
    "fatal: unable to access 'https://github.com/fork/project.git/': gnutls_handshake() failed: The TLS connection was non-properly terminated.",
    'error: RPC failed; curl 56 Recv failure: Connection reset by peer',
    'fatal: did not receive expected object 0123456789abcdef0123456789abcdef01234567',
    "fatal: Authentication failed for 'https://github.com/fork/project.git/'",
  ];
  for (const message of retryable) {
    deleteRecord(dir, taskID);
    persist();
    const out = run({ PUSH_ERROR: message });
    assert.equal(out.status, 9, `${message}: ${out.stderr}`);
    assert.deepEqual(readResult(dir, taskID), {}, `a retryable failure must write no result: ${message}`);
    assert.ok(out.stderr.includes('run the same command again'), out.stderr);
  }
});

test('#27008 a lent push judges only the worker\'s own commits on the first-parent line', t => {
  const { checkout, git, persist, run } = fixture(t);
  const signoff = 'Signed-off-by: Claude Code <noreply@anthropic.com>';
  // A push that is not refused goes on to git push, which the fixture's
  // stand-in git fails with exit 99: the script reports that as exit 9.
  const reachedPush = 9;
  const refusedForTrailer = 10;

  // Base-branch history a merge brought in (the range is the PR head..HEAD,
  // so it includes what the merge carried): the worker cannot amend a commit
  // that already landed, so the push is not refused over it.
  git('checkout', '-b', 'upstream');
  git('commit', '--allow-empty', '-m', `fix: landed elsewhere\n\n${signoff}`);
  git('checkout', 'main');
  git('commit', '--allow-empty', '-m', 'Fix');
  git('merge', '--no-edit', 'upstream');
  persist();
  const merged = run();
  assert.equal(merged.status, reachedPush, merged.stderr);
  assert.doesNotMatch(merged.stderr, /Lent push refused/);

  // A commit somebody else authored, cherry-picked onto the branch: the
  // commit-msg hook leaves its message as written, so this gate passes it too.
  git('checkout', '-b', 'theirs', 'main');
  fs.writeFileSync(path.join(checkout, 'theirs.txt'), 'theirs\n');
  git('add', 'theirs.txt');
  git('commit', '-m', `fix: theirs\n\n${signoff}`, '--author', 'Other Contributor <other@example.invalid>');
  const theirs = git('rev-parse', 'HEAD');
  git('checkout', 'main');
  git('cherry-pick', theirs);
  persist();
  const picked = run();
  assert.equal(picked.status, reachedPush, picked.stderr);
  assert.doesNotMatch(picked.stderr, /Lent push refused/);

  // The worker's own commit with the same line is still refused.
  git('commit', '--allow-empty', '-m', `fix: mine\n\n${signoff}`);
  const mine = git('rev-parse', 'HEAD').slice(0, 12);
  const refused = run();
  assert.equal(refused.status, refusedForTrailer, refused.stderr);
  assert.ok(refused.stderr.includes(`Lent push refused: commit ${mine} carries: ${signoff}`), refused.stderr);
});

test('#26730 a lent push refuses a commit a model signed off, and a tool co-author unless the setting is off', t => {
  const { git, persist, run } = fixture(t);
  persist();
  const own = 'Signed-off-by: Test Contributor <test@example.invalid>';
  const coauthor = 'Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>';
  const signoff = 'Signed-off-by: Claude Code <noreply@anthropic.com>';
  // A push that is not refused goes on to git push, which the fixture's
  // stand-in git fails with exit 99: the script reports that as exit 9.
  const reachedPush = 9;
  const refusedForTrailer = 10;

  // A person whose name holds a tool's word is never matched; an agent
  // co-author passes only with the setting off (hivecommons/hive#28004).
  git('commit', '--allow-empty', '-m', `fix: credited\n\nSigned-off-by: Claude Dupont <claude.dupont@example.invalid>\n${coauthor}\n${own}`);
  const welcome = run({ HIVE_AGENT_STRIP_AI_COAUTHORS: 'false' });
  assert.equal(welcome.status, reachedPush, welcome.stderr);
  assert.doesNotMatch(welcome.stderr, /Lent push refused/);

  // By default the same commit is refused.
  const strict = run();
  assert.equal(strict.status, refusedForTrailer, strict.stderr);
  const credited = git('rev-parse', 'HEAD').slice(0, 12);
  assert.ok(strict.stderr.includes(`Lent push refused: commit ${credited} carries: ${coauthor}`), strict.stderr);
  assert.doesNotMatch(strict.stderr, /Dupont/);

  // A model's sign-off is refused whatever the setting, naming commit and line.
  git('commit', '--allow-empty', '-m', `fix: signed by a model\n\n${signoff}\n${own}`);
  const sha = git('rev-parse', 'HEAD').slice(0, 12);
  const refused = run();
  assert.equal(refused.status, refusedForTrailer, refused.stderr);
  assert.ok(refused.stderr.includes(`Lent push refused: commit ${sha} carries: ${signoff}`), refused.stderr);
  assert.ok(!run({ HIVE_AGENT_STRIP_AI_COAUTHORS: 'off' }).stderr.includes(coauthor));

  // The switch of the hub's own filters turns the check off.
  assert.equal(run({ HIVE_AGENT_AI_ATTRIBUTION_FILTER: 'off' }).status, reachedPush);

  // Rewording both commits is all it takes: the same command then reaches git push.
  git('reset', '--soft', 'HEAD~2');
  git('commit', '--allow-empty', '-m', `fix: reworded\n\nCo-authored-by: Dana <dana@example.invalid>\n${own}`);
  assert.equal(run().status, reachedPush);
});

// repairFixture is a PR branch in a local "forge": the stand-in git sends the
// one https URL to a bare repository, so fetch, lease and push are real.
function repairFixture(t) {
  const f = fixture(t);
  const forge = path.join(f.root, 'forge.git');
  execFileSync(f.realGit, ['init', '--bare', '-q', forge]);
  fs.writeFileSync(f.dummyGit, `#!/usr/bin/env node
const args = process.argv.slice(2).map(a => /^https:\\/\\/github\\.com\\//.test(a) ? ${JSON.stringify(forge)} : a);
const result = require('child_process').spawnSync(${JSON.stringify(f.realGit)}, args, { stdio: 'inherit' });
process.exit(result.status ?? 1);
`, { mode: 0o700 });
  const own = 'Signed-off-by: Test Contributor <test@example.invalid>';
  const human = 'Co-authored-by: Dana <dana@example.invalid>';
  const credit = 'Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>';
  const write = (name, message) => {
    fs.writeFileSync(path.join(f.checkout, name), name);
    f.git('add', name);
    f.git('commit', '-m', message);
  };
  f.git('push', '-q', forge, 'HEAD:refs/heads/main');
  write('a', `fix: credited\n\n${human}\n${credit}\n${own}`);
  write('b', `fix: clean\n\n${own}`);
  const prHead = f.git('rev-parse', 'HEAD');
  f.git('push', '-q', forge, 'HEAD:refs/heads/fix/branch');
  const remote = (...args) => execFileSync(f.realGit, ['-C', forge, ...args], { encoding: 'utf8' }).trim();
  const drop = (extra = {}) => spawnSync(process.execPath, [script, '--pr', 'base/project#42', '--drop-ai-credit'], {
    cwd: f.checkout, env: { ...process.env, HOME: f.home, GIT_CONFIG_NOSYSTEM: '1', GIT_CONFIG_GLOBAL: path.join(f.home, '.gitconfig'),
      HIVE_FIX_PUSH_DIR: f.dir, HIVE_FIX_PUSH_TASK: taskID, PATH: `${f.root}${path.delimiter}${process.env.PATH}`, ...extra }, encoding: 'utf8',
  });
  const allowed = { head_sha: prHead, message_rewrite: true, base_ref: 'main' };
  return { ...f, forge, own, human, credit, prHead, remote, drop, allowed };
}

test('#28004 a repair removes only the credit lines from the PR branch, and later pushes build on it', t => {
  const { git, persist, run, remote, drop, allowed, prHead, credit, human, own, dir } = repairFixture(t);
  persist(allowed);
  // An explicit off of the worker's own switch does not weaken a repair.
  const done = drop({ HIVE_AGENT_STRIP_AI_COAUTHORS: 'off' });
  assert.equal(done.status, 0, done.stderr);
  const head = remote('rev-parse', 'refs/heads/fix/branch');
  assert.notEqual(head, prHead);
  const facts = '--format=%s|%T|%an|%ae|%at|%cn|%ce|%ct';
  assert.equal(remote('log', facts, 'main..fix/branch'), git('log', facts, `${prHead}~2..${prHead}`));
  const messages = remote('log', '--format=%B', 'main..fix/branch');
  assert.ok(!messages.includes(credit));
  assert.ok(messages.includes(human) && messages.includes(own));
  assert.deepEqual(readResult(dir, taskID), { lent_push_result: 'pushed', lent_push_detail: '' });

  // The checkout still has the old history: a normal push from it is refused,
  // and works once the worker is on the repaired head.
  git('commit', '--allow-empty', '-m', `fix: more\n\n${own}`);
  assert.equal(run().status, 5);
  git('fetch', '-q', path.join(dir, '..', 'forge.git'), 'fix/branch');
  git('reset', '-q', '--hard', 'FETCH_HEAD');
  git('commit', '--allow-empty', '-m', `fix: more\n\n${own}`);
  const more = run();
  assert.equal(more.status, 0, more.stderr);
  assert.equal(remote('rev-parse', 'refs/heads/fix/branch'), git('rev-parse', 'HEAD'));
  // And once more: the task still knows which head it pushed.
  git('commit', '--allow-empty', '-m', `fix: again\n\n${own}`);
  assert.equal(run().status, 0);
});

test('#28004 a repair is refused on a branch that is not the hive\'s or the worker\'s own, or that moved', t => {
  const { git, persist, remote, drop, allowed, prHead, own, forge } = repairFixture(t);
  for (const patch of [{ message_rewrite: false }, { message_rewrite: undefined }, { message_rewrite: 'true' }, { base_ref: undefined }]) {
    persist({ ...allowed, ...patch });
    assert.equal(drop().status, 11, JSON.stringify(patch));
  }
  assert.equal(remote('rev-parse', 'refs/heads/fix/branch'), prHead);
  git('commit', '--allow-empty', '-m', `fix: somebody else\n\n${own}`);
  git('push', '-q', forge, 'HEAD:refs/heads/fix/branch');
  const moved = git('rev-parse', 'HEAD');
  persist(allowed);
  assert.equal(drop().status, 7);
  assert.equal(remote('rev-parse', 'refs/heads/fix/branch'), moved);
});

test('#28004 only a message-only rewrite passes the check before the push', t => {
  const { git, checkout, prHead, own, human } = repairFixture(t);
  const runGit = args => spawnSync('git', args, { cwd: checkout, encoding: 'utf8' });
  const base = git('rev-parse', `${prHead}~2`);
  const old = git('rev-parse', `${prHead}~1`);
  const date = { GIT_COMMITTER_DATE: git('log', '-1', '--format=%cI', old) };
  Object.assign(process.env, date);
  t.after(() => { delete process.env.GIT_COMMITTER_DATE; });
  const env = { ...process.env };
  const amend = (message, ...args) => {
    execFileSync('git', ['commit', '--allow-empty', '--amend', '-q', '-m', message, ...args], { cwd: checkout, env: { ...env, HOME: path.dirname(checkout) } });
    return git('rev-parse', 'HEAD');
  };
  const clean = `fix: credited\n\n${human}\n${own}`;
  git('checkout', '-q', '--detach', old);
  assert.equal(rewriteProblem(runGit, base, old, amend(clean)), '');
  assert.match(rewriteProblem(runGit, base, old, amend(`fix: credited\n\n${own}`)), /lose more than its credit lines/);
  assert.match(rewriteProblem(runGit, base, old, amend(clean, '--author', 'Dana <dana@example.invalid>')), /author/);
  git('checkout', '-q', '--detach', old);
  fs.writeFileSync(path.join(checkout, 'a'), 'changed');
  git('add', 'a');
  assert.match(rewriteProblem(runGit, base, old, amend(clean)), /change files/);
  assert.match(rewriteProblem(runGit, base, old, base), /not the pull request's own/);
});

test('#28004 a relay repairs with its own login under the same check and the same lease', t => {
  const f = repairFixture(t);
  const { git, remote, prHead, credit, human, own, dir } = f;
  const pr = { host: 'github.com', repo: 'base/project', number: 42, head_repo: 'fork/project', head_ref: 'fix/branch', head_sha: prHead, base_ref: 'main', message_rewrite: true };
  const log = path.join(f.root, 'pushes.log');
  fs.writeFileSync(f.dummyGit, fs.readFileSync(f.dummyGit, 'utf8').replace('const result',
    `if (process.argv[2] === 'push') require('fs').appendFileSync(${JSON.stringify(log)}, process.argv.slice(2).join(' ') + '\\n');\nconst result`), { mode: 0o700 });
  const repair = (prs, args = ['--pr', 'base/project#42', '--drop-ai-credit']) => {
    const env = { ...process.env, HOME: f.home, GIT_CONFIG_NOSYSTEM: '1', GIT_CONFIG_GLOBAL: path.join(f.home, '.gitconfig'),
      HIVE_FIX_OWN_PRS: JSON.stringify(prs), PATH: `${f.root}${path.delimiter}${process.env.PATH}` };
    delete env.HIVE_FIX_PUSH_DIR; delete env.HIVE_FIX_PUSH_TASK;
    return spawnSync(process.execPath, [script, ...args], { cwd: f.checkout, env, encoding: 'utf8' });
  };
  // Not allowed, or not this pull request: nothing is read or pushed.
  for (const patch of [{ message_rewrite: false }, { message_rewrite: 'true' }, { base_ref: '' }, { number: 43 }, { head_sha: 'abc' }]) {
    assert.equal(repair([{ ...pr, ...patch }]).status, 11, JSON.stringify(patch));
  }
  assert.equal(repair([]).status, 11);
  // Only the repair: this command pushes nothing else with the own login.
  assert.equal(repair([pr], ['--pr', 'base/project#42']).status, 2);
  assert.equal(remote('rev-parse', 'refs/heads/fix/branch'), prHead);

  const done = repair([pr]);
  assert.equal(done.status, 0, done.stderr);
  const head = remote('rev-parse', 'refs/heads/fix/branch');
  const facts = '--format=%s|%T|%an|%ae|%at|%cn|%ce|%ct';
  assert.equal(remote('log', facts, 'main..fix/branch'), git('log', facts, `${prHead}~2..${prHead}`));
  const messages = remote('log', '--format=%B', 'main..fix/branch');
  assert.ok(!messages.includes(credit) && messages.includes(human) && messages.includes(own));
  assert.equal(git('rev-parse', 'HEAD'), prHead, 'the checkout stays as it was');
  assert.ok(fs.readFileSync(log, 'utf8').includes(`--force-with-lease=refs/heads/fix/branch:${prHead} `), 'the lease names the assigned head');
  assert.ok(!fs.existsSync(dir), 'no lent key record is involved');

  // The branch is no longer at the assigned head: refused, whoever moved it.
  const moved = repair([pr]);
  assert.equal(moved.status, 7, moved.stderr);
  assert.equal(remote('rev-parse', 'refs/heads/fix/branch'), head);
  const again = repair([{ ...pr, head_sha: head }]);
  assert.equal(again.status, 0, again.stderr);
  assert.match(again.stdout, /nothing pushed/);
});
