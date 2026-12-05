'use strict';
// Runs the inline script of .github/workflows/greetings-fork.yml against a
// mocked API (#21489). The script is inline because that workflow must not
// check anything out.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const workflow = fs.readFileSync(path.join(__dirname, '../workflows/greetings-fork.yml'), 'utf8');
const [header, block] = workflow.split(/^ {10}script: \|\n/m);
const script = block.replace(/^ {12}/gm, '');
const AsyncFunction = Object.getPrototypeOf(async () => {}).constructor;
const marker = '<!-- hive-greeting:first-pr -->';

const pull = (number, extra = {}) => ({
  number,
  user: { login: 'newcomer', type: 'User' },
  head: { sha: 'abc', repo: { full_name: 'newcomer/hive' } },
  ...extra,
});

async function greet({ pulls = [pull(10)], earliest = [{ number: 10 }], comments = [] } = {}) {
  const posted = [];
  const list = Symbol('pulls.list');
  const listComments = Symbol('issues.listComments');
  const github = {
    paginate: async (endpoint, params) => {
      if (endpoint === list) {
        assert.equal(params.head, 'newcomer:fix');
        return pulls;
      }
      return comments;
    },
    rest: {
      pulls: { list },
      issues: { listComments, createComment: async args => { posted.push(args); } },
      search: { issuesAndPullRequests: async () => ({ data: { items: earliest } }) },
    },
  };
  const context = {
    repo: { owner: 'hivecommons', repo: 'hive' },
    payload: { workflow_run: {
      head_branch: 'fix', head_sha: 'abc', pull_requests: [],
      head_repository: { full_name: 'newcomer/hive', owner: { login: 'newcomer' } },
    } },
  };
  await new AsyncFunction('github', 'context', 'core', script)(github, context, { info() {} });
  return posted;
}

test('a first-time fork author is greeted once', async () => {
  const posted = await greet();
  assert.equal(posted.length, 1);
  assert.equal(posted[0].issue_number, 10);
  assert.ok(posted[0].body.includes(marker));
});

test('an unindexed first pull request is still greeted', async () => {
  assert.equal((await greet({ earliest: [] })).length, 1);
});

test('a repeat contributor is not greeted', async () => {
  assert.deepEqual(await greet({ earliest: [{ number: 3 }] }), []);
});

test('a reopened, already greeted pull request gets no second comment', async () => {
  for (const body of [marker, 'Thanks for opening your first PR here!']) {
    assert.deepEqual(await greet({ comments: [{ user: { login: 'github-actions[bot]' }, body }] }), []);
  }
});

test('a marker written by someone else does not count', async () => {
  assert.equal((await greet({ comments: [{ user: { login: 'newcomer' }, body: marker }] })).length, 1);
});

test('another head commit or repository does not match', async () => {
  for (const head of [{ sha: 'def', repo: { full_name: 'newcomer/hive' } }, { sha: 'abc', repo: { full_name: 'other/hive' } }]) {
    assert.deepEqual(await greet({ pulls: [pull(10, { head })] }), []);
  }
});

test('bots are not greeted', async () => {
  assert.deepEqual(await greet({ pulls: [pull(10, { user: { login: 'x[bot]', type: 'Bot' } })] }), []);
});

test('the privileged workflow cannot run pull request content', () => {
  const code = workflow.replace(/^\s*#.*$/gm, '');
  assert.doesNotMatch(code, /pull_request_target|actions\/checkout|download-artifact|^\s*run:|secrets\./m);
  assert.doesNotMatch(script, /\$\{\{/);
  assert.match(header, /head_repository\.full_name != github\.repository/);
});
