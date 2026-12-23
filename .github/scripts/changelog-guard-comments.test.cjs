'use strict';
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {
  GUIDANCE_MARKER, MISPLACED_MARKER, GUARD_LABEL, moveCommands, desiredComments, noReadReason, syncComments,
} = require('./changelog-guard-comments.cjs');

const TMP = fs.mkdtempSync(path.join(os.tmpdir(), 'changelog-guard-comments-'));
test.after(() => fs.rmSync(TMP, { recursive: true, force: true }));
let files = 0;
const file = text => {
  const name = path.join(TMP, `f${++files}.txt`);
  fs.writeFileSync(name, text);
  return name;
};

const repo = { owner: 'acme', repo: 'widget' };
const PR = 42;
const bot = (id, body) => ({ id, body, user: { type: 'Bot', login: 'github-actions[bot]' } });
const human = (id, body) => ({ id, body, user: { type: 'User', login: 'someone' } });

// What Octokit throws for a refused request.
const refused = (status, message, headers = {}) => Object.assign(new Error(message), { status, response: { headers } });
const PRIMARY = () => refused(403, 'API rate limit exceeded for installation. If you reach out to GitHub Support for help, ' +
  'please include the request ID 0000:000000:000000:000000:00000000.', { 'x-ratelimit-remaining': '0', 'x-ratelimit-reset': '1' });
const SECONDARY = () => refused(403, 'You have exceeded a secondary rate limit.', { 'retry-after': '60' });

function fixture({ comments = [], action = 'synchronize', label, prComments = comments.length, env = {}, failOn = {} } = {}) {
  const state = { calls: [], created: [], updated: [], deleted: [], warnings: [], info: [], summary: [] };
  const call = (name, record) => async args => {
    state.calls.push(name);
    if (failOn[name]) throw failOn[name];
    record(args);
    return { data: {} };
  };
  const github = {
    rest: { issues: {
      listComments: 'listComments',
      createComment: call('create', args => state.created.push(args)),
      updateComment: call('update', args => state.updated.push(args)),
      deleteComment: call('delete', args => state.deleted.push(args)),
    } },
    paginate: async (method, args) => {
      state.calls.push('list');
      assert.equal(method, 'listComments');
      assert.deepEqual(args, { ...repo, issue_number: PR, per_page: 100 });
      if (failOn.list) throw failOn.list;
      return structuredClone(comments);
    },
  };
  const summary = {
    addHeading: (...a) => { state.summary.push(a); return summary; },
    addRaw: (...a) => { state.summary.push(a); return summary; },
    addCodeBlock: (...a) => { state.summary.push(a); return summary; },
    write: async () => { if (failOn.summary) throw failOn.summary; },
  };
  const core = { summary, info: m => state.info.push(m), warning: m => state.warnings.push(m) };
  const context = { repo, payload: { action, label, pull_request: { number: PR, comments: prComments } } };
  const fullEnv = { PR_NUMBER: String(PR), GUARD_OUTCOME: 'success', SAME_REPO: 'true', ...env };
  return { github, context, core, env: fullEnv, state };
}

test('a passing guard with no helper comment reads once and writes nothing', async () => {
  const f = fixture({ comments: [human(1, 'looks good'), bot(2, 'coverage report')] });
  const result = await syncComments(f);
  assert.deepEqual(f.state.calls, ['list']);
  assert.deepEqual(result, { read: true, guidance: 'absent', misplaced: 'absent', warning: '' });
  assert.deepEqual(f.state.warnings, []);
});

test('both helper comments are found in one listing', async () => {
  // Guard passes again: both stale comments go, on one read.
  const f = fixture({ comments: [bot(5, GUIDANCE_MARKER + '\nold'), bot(6, MISPLACED_MARKER + '\nold')] });
  const result = await syncComments(f);
  assert.deepEqual(f.state.calls, ['list', 'delete', 'delete']);
  assert.deepEqual(f.state.deleted, [{ ...repo, comment_id: 5 }, { ...repo, comment_id: 6 }]);
  assert.equal(result.guidance, 'deleted');
  assert.equal(result.misplaced, 'deleted');
});

test('a failing guard posts the guidance once and leaves an identical comment alone', async () => {
  const suggested = file('changelog.d/fixed-42.md\n');
  const env = { GUARD_OUTCOME: 'failure', SUGGESTED_FILE: suggested };
  const first = fixture({ env });
  assert.equal((await syncComments(first)).guidance, 'created');
  assert.deepEqual(first.state.calls, ['list', 'create']);
  const body = first.state.created[0].body;
  assert.deepEqual(first.state.created, [{ ...repo, issue_number: PR, body }]);
  assert.ok(body.startsWith(GUIDANCE_MARKER + '\n### Changelog fragment needed'));
  assert.match(body, /create `changelog\.d\/fixed-42\.md` and push/);
  assert.match(body, /gh pr edit 42 --add-label no-changelog/);

  // The same outcome on the next run: the comment already says it. No write.
  const again = fixture({ env, comments: [bot(9, body)] });
  assert.equal((await syncComments(again)).guidance, 'unchanged');
  assert.deepEqual(again.state.calls, ['list']);

  // A different text is edited in place, never duplicated.
  const stale = fixture({ env, comments: [bot(9, GUIDANCE_MARKER + '\nold text')] });
  assert.equal((await syncComments(stale)).guidance, 'updated');
  assert.deepEqual(stale.state.updated, [{ ...repo, comment_id: 9, body }]);
  assert.deepEqual(stale.state.created, []);

  // A person quoting the marker is not the sticky comment.
  const quoted = fixture({ env, comments: [human(3, GUIDANCE_MARKER)] });
  assert.equal((await syncComments(quoted)).guidance, 'created');

  // Without the guard's suggestion the placeholder name is used.
  const unnamed = fixture({ env: { GUARD_OUTCOME: 'failure' } });
  await syncComments(unnamed);
  assert.match(unnamed.state.created[0].body, /create `changelog\.d\/<category>-42\.md` and push/);
});

test('an autofix push is announced instead of the "needed" text', async () => {
  const f = fixture({ env: { GUARD_OUTCOME: 'failure', AUTOFIX_PUSHED: 'true', AUTOFIX_FILE: 'changelog.d/fixed-42.md' } });
  await syncComments(f);
  assert.match(f.state.created[0].body, /### Changelog fragment added for you/);
  assert.match(f.state.created[0].body, /CI pushed `changelog\.d\/fixed-42\.md`/);
});

test('misplaced fragments get the git mv comment and summary, not the generic guidance', async () => {
  const misplaced = file('src/changelog.d/fixed-42.md\n\n  src/changelog.d/added-x.md  \n');
  const env = { GUARD_OUTCOME: 'failure', MISPLACED_FILE: misplaced };
  const f = fixture({ env, comments: [bot(5, GUIDANCE_MARKER + '\nold')] });
  const result = await syncComments(f);
  assert.equal(result.guidance, 'deleted');
  assert.equal(result.misplaced, 'created');
  const body = f.state.created[0].body;
  assert.ok(body.startsWith(MISPLACED_MARKER));
  assert.match(body, /git mv src\/changelog\.d\/fixed-42\.md changelog\.d\/fixed-42\.md\ngit mv src\/changelog\.d\/added-x\.md changelog\.d\/added-x\.md/);
  assert.ok(f.state.summary.some(a => a[0] === 'Misplaced changelog fragments'));
  assert.deepEqual(moveCommands(['src/changelog.d/a.md']), ['git mv src/changelog.d/a.md changelog.d/a.md']);
  // Nothing misplaced: no summary section.
  const clean = fixture();
  await syncComments(clean);
  assert.deepEqual(clean.state.summary, []);
});

test('a fork PR never has its guidance comment managed, only the misplaced one', async () => {
  const misplaced = file('src/changelog.d/fixed-42.md\n');
  const f = fixture({
    env: { GUARD_OUTCOME: 'failure', SAME_REPO: 'false', MISPLACED_FILE: misplaced },
    comments: [bot(5, GUIDANCE_MARKER + '\nold')],
  });
  const result = await syncComments(f);
  assert.equal(result.guidance, 'unmanaged');
  assert.equal(result.misplaced, 'created');
  assert.deepEqual(f.state.deleted, []);
  const failing = fixture({ env: { GUARD_OUTCOME: 'failure', SAME_REPO: 'false' } });
  assert.equal((await syncComments(failing)).guidance, 'unmanaged');
  assert.deepEqual(failing.state.created, []);
  assert.equal(desiredComments({ number: 1, guardFailed: true, sameRepo: false, misplaced: [] }).guidance, undefined);
});

test('a rate-limited read or write is a named warning and never throws', async () => {
  for (const limit of [PRIMARY, SECONDARY]) {
    // The listing itself is refused: what turned the required check red.
    const read = fixture({ failOn: { list: limit() } });
    const result = await syncComments(read);
    assert.equal(result.read, false);
    assert.deepEqual(read.state.calls, ['list']);
    assert.equal(read.state.warnings.length, 1);
    assert.match(read.state.warnings[0], /^Rate limited: the helper comments were not updated \(GitHub API (primary|secondary) rate limit: /);
    assert.match(read.state.warnings[0], /This does not affect the check/);
    assert.equal(result.warning, read.state.warnings[0]);

    // Each write refused in turn.
    for (const [failing, setup] of [
      ['create', { env: { GUARD_OUTCOME: 'failure' } }],
      ['update', { env: { GUARD_OUTCOME: 'failure' }, comments: [bot(9, GUIDANCE_MARKER + '\nold')] }],
      ['delete', { comments: [bot(9, GUIDANCE_MARKER + '\nold')] }],
    ]) {
      const f = fixture({ ...setup, failOn: { [failing]: limit() } });
      await syncComments(f);
      assert.equal(f.state.warnings.length, 1, failing);
      assert.match(f.state.warnings[0], /^Rate limited: /, failing);
    }
  }
});

test('any other API failure is a warning too: the comments are help, not the check', async () => {
  for (const error of [
    refused(403, 'Resource not accessible by integration'),
    refused(502, 'Bad Gateway'),
    new Error('socket hang up'),
  ]) {
    const f = fixture({ env: { GUARD_OUTCOME: 'failure' }, failOn: { create: error } });
    const result = await syncComments(f);
    assert.equal(f.state.warnings.length, 1);
    assert.ok(!f.state.warnings[0].startsWith('Rate limited'));
    assert.match(result.warning, /^could not update the changelog helper comments \(/);
    assert.ok(result.warning.includes(error.message));
  }
  // Even a failing job summary does not escape.
  const misplaced = file('src/changelog.d/fixed-42.md\n');
  const f = fixture({ env: { MISPLACED_FILE: misplaced }, failOn: { summary: new Error('disk full') } });
  assert.match((await syncComments(f)).warning, /disk full/);
});

test('a label flip the guard does not read makes no API call at all', async () => {
  for (const action of ['labeled', 'unlabeled']) {
    for (const name of ['lgtm', 'approved', 'stage/060', 'hold']) {
      // Even with a failing guard: the last run on this head already said so.
      const f = fixture({ action, label: { name }, env: { GUARD_OUTCOME: 'failure' }, comments: [bot(5, GUIDANCE_MARKER)] });
      const result = await syncComments(f);
      assert.deepEqual(f.state.calls, [], `${action} ${name}`);
      assert.deepEqual(result, { read: false, guidance: 'skipped', misplaced: 'skipped', warning: '' });
      assert.match(f.state.info[0], new RegExp(`label "${name}" is not read by the guard`));
    }
    // The one label the guard reads changes its outcome: the comments are synced.
    const read = fixture({ action, label: { name: GUARD_LABEL }, comments: [bot(5, GUIDANCE_MARKER + '\nold')] });
    assert.equal((await syncComments(read)).guidance, 'deleted');
    // A label event with no readable label name is not assumed cosmetic.
    const unnamed = fixture({ action, label: undefined });
    await syncComments(unnamed);
    assert.deepEqual(unnamed.state.calls, ['list']);
  }
});

test('a just-opened PR with nothing to post makes no API call; every other event reads', async () => {
  const opened = fixture({ action: 'opened' });
  assert.equal((await syncComments(opened)).read, false);
  assert.deepEqual(opened.state.calls, []);
  // Something to post: one read, one write.
  const failing = fixture({ action: 'opened', env: { GUARD_OUTCOME: 'failure' } });
  await syncComments(failing);
  assert.deepEqual(failing.state.calls, ['list', 'create']);
  const misplaced = fixture({ action: 'opened', env: { MISPLACED_FILE: file('src/changelog.d/fixed-42.md\n') } });
  await syncComments(misplaced);
  assert.deepEqual(misplaced.state.calls, ['list', 'create']);
  // Comments already on the PR, or a count the payload does not carry: read.
  for (const prComments of [1, null, '0']) {
    const f = fixture({ action: 'opened', prComments });
    await syncComments(f);
    assert.deepEqual(f.state.calls, ['list']);
  }
  // A zero count on a later event proves nothing: the autofix push fires
  // `synchronize` before its own run posts the comment that must then go.
  for (const action of ['synchronize', 'reopened']) {
    const f = fixture({ action, prComments: 0, comments: [bot(5, GUIDANCE_MARKER + '\nadded for you')] });
    assert.equal((await syncComments(f)).guidance, 'deleted', action);
  }
  assert.equal(noReadReason({ payload: undefined }, { guidance: null, misplaced: null }), '');
});
