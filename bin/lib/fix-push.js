'use strict';

const fs = require('fs');
const os = require('os');
const path = require('path');
const { spawnSync } = require('child_process');
const { randomUUID } = require('crypto');

const PREFIX = 'hive-fix-push-';
const REPO = /^[a-z0-9][a-z0-9-]*\/[a-z0-9_.-]+$/i;
const SHA = /^[a-f0-9]{40}$/i;
// The assignment supplies the forge's bare hostname, including Enterprise hosts.
const HOST = /^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)*$/i;
// What git prints when GitHub itself refuses the push. Anything else (DNS,
// TLS, a dropped connection, the timeout, an expired key, missing objects in
// a shallow checkout) says nothing about the PR and is retryable.
const GITHUB_REFUSAL = /\[remote rejected\]|\bpermission to \S+ denied\b|\bwrite access to repository not granted\b|\breturned error: 403\b|\bprotected branch\b/i;

function recordPath(dir, taskID) {
  const safe = taskID.replace(/[^A-Za-z0-9_.-]/g, '_').slice(0, 64);
  return path.join(dir, `${PREFIX}${safe}.json`);
}

function readJSON(file) {
  try { return JSON.parse(fs.readFileSync(file, 'utf8')); } catch (_) { return null; }
}

function removeFile(file) {
  try { fs.unlinkSync(file); } catch (error) { if (error.code !== 'ENOENT') throw error; }
}

function privateDirectory(dir) {
  let stat;
  try { stat = fs.lstatSync(dir); } catch (error) { if (error.code === 'ENOENT') return false; throw error; }
  if (!stat.isDirectory() || (stat.mode & 0o077) || (process.getuid && stat.uid !== process.getuid())) {
    throw new Error('Lent push credential directory is not private');
  }
  return true;
}

function writeJSON(file, value) {
  const temp = `${file}.${randomUUID()}.tmp`;
  try {
    fs.writeFileSync(temp, JSON.stringify(value), { mode: 0o600, flag: 'wx' });
    fs.renameSync(temp, file);
  } finally {
    removeFile(temp);
  }
}

// The token is opaque: GitHub changes its shape (an installation token now
// carries a JWT, with dots and hyphens). It only has to survive the credential
// helper's one-line protocol, so whitespace and control characters are out.
const TOKEN = /^[\x21-\x7e]+$/;

const RECORD_FIELDS = {
  host: value => typeof value === 'string' && HOST.test(value),
  repo: value => REPO.test(value),
  head_repo: value => REPO.test(value) && !/\/\.{1,2}$/.test(value),
  number: value => Number.isSafeInteger(value) && value > 0,
  head_sha: value => SHA.test(value),
  head_ref: value => typeof value === 'string' && value !== '',
  token: value => typeof value === 'string' && TOKEN.test(value),
  expires_at: value => Number.isFinite(Date.parse(value)),
};

// rejectedField names the first field that makes a record unusable, or ''.
// Only the name: the value may be the key itself.
function rejectedField(record) {
  if (!record) return 'record';
  return Object.keys(RECORD_FIELDS).find(name => !RECORD_FIELDS[name](record[name])) || '';
}

function validRecord(record) {
  return !rejectedField(record);
}

function writeRecord(dir, record) {
  if (!validRecord(record)) return false;
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  if (!privateDirectory(dir)) return false;
  const file = recordPath(dir, record.task_id);
  const old = readJSON(file);
  if (old && (old.task_id !== record.task_id || old.task_gen !== record.task_gen)) return false;
  writeJSON(file, record);
  return true;
}

function deleteRecord(dir, taskID) {
  if (!privateDirectory(dir)) return;
  const file = recordPath(dir, taskID);
  removeFile(file);
  removeFile(`${file}.result`);
}

function deleteLeftovers(dir) {
  if (!privateDirectory(dir)) return;
  for (const name of fs.readdirSync(dir)) {
    if (name.startsWith(PREFIX)) removeFile(path.join(dir, name));
  }
}

function plainDetail(detail) {
  return Array.from(String(detail || '').replace(/[\x00-\x1f\x7f]/g, ' ')).slice(0, 300).join('');
}

function safeDetail(detail, token) {
  return plainDetail(String(detail || '').split(token).join('***'));
}

function readResult(dir, taskID) {
  if (!privateDirectory(dir)) return {};
  const file = recordPath(dir, taskID);
  const record = readJSON(file);
  const result = readJSON(`${file}.result`);
  if (validRecord(record) && record.task_id === taskID && result && ['pushed', 'refused'].includes(result.result)) {
    return { lent_push_result: result.result, lent_push_detail: safeDetail(result.detail, record.token) };
  }
  return {};
}

// A lent push is the hive pushing for the worker, so it is also the last place
// to stop a commit a tool or a model signed off (hivecommons/hive#26730): a
// Signed-off-by certifies origin under the DCO and only the committer gives
// it. A Co-authored-by or Assisted-by naming a tool is stopped too
// (hivecommons/hive#28004), unless the operator turned
// HIVE_AGENT_STRIP_AI_COAUTHORS off. The match list and
// that switch are ai-trailers.sh, the one shell copy.
const AI_TRAILERS = path.join(__dirname, 'ai-trailers.sh');
const AI_TRAILER_FILTER_OFF = new Set(['false', '0', 'off', 'no']);
// How many of the worker's commits on top of the PR head one push reads.
const TRAILER_SCAN_MAX_COMMITS = 200;
const TRAILER_SCAN_TIMEOUT_MS = 10000;
const SHORT_SHA_LEN = 12;
const COMMIT_END = '\x01';

// A repair removes the lines whatever the worker's own switches say.
const FORCE_CREDIT_MATCH = { HIVE_AGENT_STRIP_AI_COAUTHORS: 'on', HIVE_AGENT_AI_ATTRIBUTION_FILTER: 'on' };

function aiTrailerLines(message, extraEnv = {}) {
  const result = spawnSync('bash', [AI_TRAILERS, 'lines'], {
    env: { ...process.env, ...extraEnv }, input: message, encoding: 'utf8', timeout: TRAILER_SCAN_TIMEOUT_MS, stdio: ['pipe', 'pipe', 'ignore'],
  });
  return result.status === 0 ? result.stdout.split('\n').filter(Boolean) : [];
}

// aiTrailerCommits lists the worker's own commits in base..head whose message
// carries a line ai-trailers.sh matches, oldest last, as { sha, lines }:
// --first-parent keeps the scan off the base-branch history a merge brought
// in (the worker cannot amend commits that already landed), and a commit
// whose author is not its committer (cherry-picked, rebased from somebody
// else's work) passes, as it does through the commit-msg hook. A git or bash
// failure lists nothing: this check never blocks a push by breaking.
function aiTrailerCommits(runGit, base, head) {
  if (AI_TRAILER_FILTER_OFF.has(String(process.env.HIVE_AGENT_AI_ATTRIBUTION_FILTER || '').trim().toLowerCase())) return [];
  const log = runGit(['log', '--no-merges', '--first-parent', `--max-count=${TRAILER_SCAN_MAX_COMMITS}`, `--format=%H%n%ce%n%ae%n%B${COMMIT_END}`, `${base}..${head}`]);
  if (log.status !== 0 || !log.stdout) return [];
  const found = [];
  for (const entry of log.stdout.split(COMMIT_END)) {
    const parts = entry.replace(/^\n+/, '').split('\n');
    const [sha, committer, author] = parts;
    if (!SHA.test(sha)) continue;
    if (committer && author && committer.toLowerCase() !== author.toLowerCase()) continue;
    const lines = aiTrailerLines(parts.slice(3).join('\n'));
    if (lines.length) found.push({ sha, lines });
  }
  return found;
}

const REWRITE_TIMEOUT_MS = 120000;
const REWRITE_LOG_FORMAT = ['%H', '%T', '%P', '%an', '%ae', '%at', '%cn', '%ce', '%ct', '%B'].join('%x00') + '%x01';

// rewriteProblem says why newHead is not oldHead with only AI credit lines
// taken out of commit messages, or '' when it is exactly that
// (hivecommons/hive#28004). It reads both histories back rather than trusting
// the rewrite: every commit pairs with one of the same tree, author,
// committer, dates and number of parents, and its message lost nothing but
// lines ai-trailers.sh matches. A pair that is the same commit ends the walk.
function rewriteProblem(runGit, base, oldHead, newHead) {
  const read = head => {
    const log = runGit(['log', `--format=${REWRITE_LOG_FORMAT}`, `${base}..${head}`]);
    if (log.status !== 0) return null;
    return new Map(log.stdout.split(COMMIT_END).map(entry => entry.replace(/^\n/, '').split('\0'))
      .filter(fields => fields.length === 10)
      .map(([sha, tree, parents, ...rest]) => [sha, { tree, parents: parents.split(' ').filter(Boolean), who: rest.slice(0, 6).join('\0'), message: rest[6] }]));
  };
  const before = read(oldHead);
  const after = read(newHead);
  if (!before || !after) return 'the history could not be read back';
  const text = message => message.split('\n').map(line => line.trim()).filter(Boolean);
  const seen = new Set();
  const pairs = [[oldHead, newHead]];
  while (pairs.length) {
    const [was, now] = pairs.pop();
    if (was === now || seen.has(`${was} ${now}`)) continue;
    seen.add(`${was} ${now}`);
    const a = before.get(was);
    const b = after.get(now);
    const short = was.slice(0, SHORT_SHA_LEN);
    if (!a || !b) return `commit ${short} is not the pull request's own`;
    if (a.tree !== b.tree) return `commit ${short} would change files`;
    if (a.who !== b.who) return `commit ${short} would change its author, committer or date`;
    if (a.parents.length !== b.parents.length) return `commit ${short} would change its parents`;
    const credited = new Set(aiTrailerLines(a.message, FORCE_CREDIT_MATCH));
    if (text(a.message).filter(line => !credited.has(line)).join('\n') !== text(b.message).join('\n')) {
      return `commit ${short} would lose more than its credit lines`;
    }
    a.parents.forEach((parent, i) => pairs.push([parent, b.parents[i]]));
  }
  return '';
}

function git(args, env, cwd) {
  return spawnSync('git', args, { cwd, env, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'], timeout: 120000 });
}

function supportsGit() {
  const { stdout } = spawnSync('git', ['--version'], { encoding: 'utf8', timeout: 2000 });
  const match = /^git version (\d+)\.(\d+)/.exec(stdout || '');
  return !!match && (+match[1] > 2 || (+match[1] === 2 && +match[2] >= 31));
}

function isolatedGitEnv() {
  const env = Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith('GIT_')));
  return {
    ...env, LC_ALL: 'C', GIT_CONFIG_NOSYSTEM: '1', GIT_CONFIG_GLOBAL: '/dev/null',
    GIT_TERMINAL_PROMPT: '0', GIT_ASKPASS: '', GIT_NO_REPLACE_OBJECTS: '1',
  };
}

// repairCommits takes the credit lines out of the commits of record's branch, in
// the scratch repository runGit works in, and returns { head, lease } to push,
// or { code, message } when there is nothing to push. A lent key and a relay's
// own login go through the same steps: the branch must be at expected, the head
// the task was assigned, the result must pass rewriteProblem, and the lease
// names that head, so a branch that moves in between is refused by the forge.
function repairCommits(runGit, { record, expected, url, baseURL, env, netEnv, scratch }) {
  const ref = `refs/heads/${record.head_ref}`;
  const baseRef = `refs/heads/${record.base_ref}`;
  if (runGit(['check-ref-format', ref]).status !== 0 || runGit(['check-ref-format', baseRef]).status !== 0 ||
      runGit(['fetch', '--no-tags', baseURL, `+${baseRef}:refs/hive/base`], netEnv).status !== 0 ||
      runGit(['fetch', '--no-tags', url, `+${ref}:refs/hive/head`], netEnv).status !== 0) {
    return { code: 9, message: 'Could not read the PR branch and its base. Wait a minute and run the same command again.' };
  }
  const remote = runGit(['rev-parse', '--verify', 'refs/hive/head^{commit}']).stdout?.trim();
  const base = runGit(['rev-parse', '--verify', 'refs/hive/base^{commit}']).stdout?.trim();
  if (remote !== expected) return { code: 7, message: 'The PR branch moved. End the run; the hive hands out the new head.' };
  const rewrite = spawnSync('bash', [AI_TRAILERS, 'rewrite', base, remote], {
    cwd: scratch, env, encoding: 'utf8', timeout: REWRITE_TIMEOUT_MS, stdio: ['ignore', 'pipe', 'pipe'],
  });
  const head = (rewrite.stdout || '').trim();
  if (rewrite.status !== 0 || !SHA.test(head)) {
    return { code: 12, message: `The credit lines could not be removed; nothing pushed. ${plainDetail(rewrite.stderr)}` };
  }
  if (head === remote) return { code: 0, message: 'No commit on the PR credits an AI tool; nothing pushed.' };
  const problem = rewriteProblem(runGit, base, remote, head);
  if (problem) return { code: 12, message: `The rewrite was not message-only (${problem}); nothing pushed.` };
  return { head, lease: `--force-with-lease=${ref}:${expected}` };
}

const checkoutAgain = record => `Only commit messages changed. If anything else on the PR needs a fix, check it out again first: gh pr checkout ${record.number} --repo ${record.repo} --force`;

// ownRemoteURL is the URL the checkout already uses for repo, so a contributor
// who pushes over SSH keeps doing so, else the https one.
function ownRemoteURL(host, repo) {
  const urls = spawnSync('git', ['config', '--get-regexp', '^remote\\..*\\.url$'], { encoding: 'utf8', timeout: TRAILER_SCAN_TIMEOUT_MS }).stdout || '';
  const wanted = `/${repo}`.toLowerCase();
  const known = urls.split('\n').map(line => line.slice(line.indexOf(' ') + 1).trim()).find(url => {
    const plain = url.toLowerCase().replace(/\.git$/, '').replace(':', '/');
    return plain.includes(host.toLowerCase()) && plain.endsWith(wanted);
  });
  return known || `https://${host}/${repo}.git`;
}

// runOwn is the repair of a branch the relay pushes to with its own login
// (hivecommons/hive#28004). prs is what the hub assigned; only one it marked
// message_rewrite is touched. It uses the contributor's own git credentials
// and, like the lent path, a scratch repository, so the checkout stays as it is.
function runOwn(prs, pr) {
  const fail = (code, message) => { console.error(message); return code; };
  const record = prs.find(p => `${p?.repo}#${p?.number}`.toLowerCase() === pr.toLowerCase());
  const bad = !record || ['host', 'repo', 'head_repo', 'number', 'head_sha', 'head_ref'].some(name => !RECORD_FIELDS[name](record[name]));
  if (bad || record.message_rewrite !== true || typeof record.base_ref !== 'string' || !record.base_ref) {
    return fail(11, 'The hive did not allow a rewrite of this branch. Push nothing; end the run and say that its author has to remove the lines.');
  }
  const env = { ...process.env, LC_ALL: 'C', GIT_TERMINAL_PROMPT: '0', GIT_NO_REPLACE_OBJECTS: '1' };
  const objects = git(['rev-parse', '--path-format=absolute', '--git-path', 'objects'], env).stdout?.trimEnd();
  if (!objects || /[\r\n]/.test(objects)) return fail(5, 'Run from the PR checkout.');
  const url = ownRemoteURL(record.host, record.head_repo);
  const baseURL = ownRemoteURL(record.host, record.repo);
  const scratch = fs.mkdtempSync(path.join(os.tmpdir(), 'hive-own-git-'));
  try {
    const runGit = (args, childEnv = env) => git(args, childEnv, scratch);
    if (runGit(['init', '--bare', '--template=', '--object-format=sha1', '.']).status !== 0) {
      return fail(8, 'Could not initialize the scratch repository; nothing pushed.');
    }
    fs.writeFileSync(path.join(scratch, 'objects', 'info', 'alternates'), `${objects}\n`);
    const repair = repairCommits(runGit, { record, expected: record.head_sha, url, baseURL, env, netEnv: env, scratch });
    if (!repair.head) return repair.code ? fail(repair.code, repair.message) : (console.log(repair.message), 0);
    const push = runGit(['push', repair.lease, url, `${repair.head}:refs/heads/${record.head_ref}`]);
    if (push.status !== 0) {
      if (/\b(non-fast-forward|fetch first|stale info)\b/i.test(push.stderr || '')) return fail(7, 'The PR branch moved. End the run; the hive hands out the new head.');
      return fail(8, `The push did not go through: ${plainDetail((push.stderr || '').trim().split('\n').pop() || 'git push failed')}`);
    }
    console.log(`Pushed ${repair.head} to the PR branch.\n${checkoutAgain(record)}`);
    return 0;
  } finally {
    fs.rmSync(scratch, { recursive: true, force: true });
  }
}

function run(dir, taskID, pr, dropCredit = false) {
  const fail = (code, message) => { console.error(message); return code; };
  const file = recordPath(dir, taskID);
  const record = privateDirectory(dir) && readJSON(file);
  if (!validRecord(record) || record.task_id !== taskID ||
      `${record.repo}#${record.number}`.toLowerCase() !== pr.toLowerCase()) {
    return fail(3, 'No push key lent yet. If the task just started, wait 10 seconds and run again.');
  }
  if (Date.parse(record.expires_at) <= Date.now()) {
    return fail(4, 'The lent key expired. Wait a minute for the hive to renew it and run again.');
  }
  const resultFile = `${file}.result`;
  const sameTask = () => {
    const current = readJSON(file);
    return current && current.task_id === taskID && current.task_gen === record.task_gen;
  };
  const writeResult = (result, detail, head, rewrote) => {
    if (!sameTask()) return;
    writeJSON(resultFile, { result, detail: safeDetail(detail, record.token), head, rewrote });
    if (!sameTask()) removeFile(resultFile);
  };

  // After a repair the PR's head is the one this task pushed, not the one it
  // was assigned with.
  const prior = readJSON(resultFile);
  const prHead = prior && prior.result === 'pushed' && prior.rewrote === record.head_sha && SHA.test(prior.head)
    ? prior.head : record.head_sha;

  const env = isolatedGitEnv();
  const head = git(['rev-parse', '--verify', 'HEAD^{commit}'], env).stdout?.trim();
  const objects = git(['rev-parse', '--path-format=absolute', '--git-path', 'objects'], env).stdout?.trimEnd();
  if (!SHA.test(head) || !objects || /[\r\n]/.test(objects)) {
    return fail(5, 'Run from the PR checkout with the PR head in your history.');
  }

  // Use only the checkout's objects, not its config or hooks. A URL rewrite,
  // credential helper, http header or trace setting must not see the lent key.
  const scratch = fs.mkdtempSync(path.join(os.tmpdir(), 'hive-lent-git-'));
  try {
    const isolated = { ...env, HOME: scratch, XDG_CONFIG_HOME: scratch };
    const runGit = (args, childEnv = isolated) => git(args, childEnv, scratch);
    if (runGit(['init', '--bare', '--template=', '--object-format=sha1', '.']).status !== 0) {
      return fail(8, 'Could not initialize the isolated push repository.');
    }
    fs.writeFileSync(path.join(scratch, 'objects', 'info', 'alternates'), `${objects}\n`);
    const url = `https://${record.host}/${record.head_repo}.git`;
    const lentEnv = {
      ...isolated,
      HIVE_FIX_PUSH_TOKEN: record.token,
      GIT_CONFIG_COUNT: '2',
      GIT_CONFIG_KEY_0: 'credential.helper',
      GIT_CONFIG_VALUE_0: '!f() { if test "$1" = get; then printf "username=x-access-token\\npassword=%s\\n" "$HIVE_FIX_PUSH_TOKEN"; fi; }; f',
      GIT_CONFIG_KEY_1: 'http.followRedirects',
      GIT_CONFIG_VALUE_1: 'false',
    };
    const ref = `refs/heads/${record.head_ref}`;
    if (runGit(['check-ref-format', ref]).status !== 0) {
      return fail(8, 'Could not prepare the PR head ref; nothing pushed.');
    }
    let pushHead = head;
    let lease = [];
    if (dropCredit) {
      // The one history rewrite a lent key may push (hivecommons/hive#28004):
      // the hub said the branch is the hive's or this contributor's own, only
      // credit lines leave the messages, and the branch must still be at the
      // head that was read.
      if (record.message_rewrite !== true || !record.base_ref) {
        return fail(11, 'This branch belongs to somebody else, so its commits are not rewritten. Push nothing; end the run and say that its author has to remove the lines.');
      }
      const repair = repairCommits(runGit, { record, expected: prHead, url, baseURL: `https://${record.host}/${record.repo}.git`, env: isolated, netEnv: lentEnv, scratch });
      if (!repair.head) return repair.code ? fail(repair.code, repair.message) : (console.log(repair.message), 0);
      pushHead = repair.head;
      lease = [repair.lease];
    } else {
      if (runGit(['merge-base', '--is-ancestor', prHead, head]).status !== 0) {
        return fail(5, 'Your branch does not contain the PR head. Fetch it and put your commits on top.');
      }
      const diff = runGit(['diff', '--name-only', '--no-ext-diff', '--no-textconv', prHead, head, '--', '.github/workflows']);
      if (diff.status !== 0) return fail(8, 'Could not check the workflow files; nothing pushed.');
      if (diff.stdout) {
        writeResult('refused', 'workflow-files');
        return fail(6, 'Lent push refused: workflow-files.');
      }
      const credited = aiTrailerCommits(runGit, prHead, head);
      if (credited.length) {
        // No result is written: the hub keeps lending this head, and the worker
        // pushes again once the lines are gone.
        for (const { sha, lines } of credited) {
          for (const line of lines) console.error(`Lent push refused: commit ${sha.slice(0, SHORT_SHA_LEN)} carries: ${line}`);
        }
        return fail(10, 'A commit neither credits an AI tool nor carries its sign-off; only the committer signs off (hivecommons/hive#26730, hivecommons/hive#28004). Remove the line (git commit --amend for the last commit, git rebase for an earlier one) and run the same command again.');
      }
    }
    if (runGit(['update-ref', '--no-deref', 'HEAD', pushHead]).status !== 0) {
      return fail(8, 'Could not prepare the PR head ref; nothing pushed.');
    }
    if (!sameTask()) return fail(3, 'The lent key is no longer available; nothing pushed.');
    const push = runGit(['push', ...lease, url, `HEAD:${ref}`], lentEnv);
    if (push.status === 0) {
      // A repair is remembered by the head the task was assigned with, so a
      // later push of this task builds on the repaired one.
      const rewrote = dropCredit || prHead !== record.head_sha ? record.head_sha : undefined;
      writeResult('pushed', '', pushHead, rewrote);
      console.log(`Pushed ${pushHead} to the PR branch.`);
      if (dropCredit) console.log(checkoutAgain(record));
      return 0;
    }
    const stderr = push.stderr || '';
    if (/\b(non-fast-forward|fetch first|stale info)\b/i.test(stderr)) {
      return fail(7, 'The PR branch moved. Fetch it, merge, and run again.');
    }
    const detail = safeDetail(stderr.trim().split('\n').pop() || 'git push failed', record.token);
    if (!GITHUB_REFUSAL.test(stderr)) {
      // Not GitHub's answer: no result is written, so the hub keeps lending
      // this head, and the agent runs the command again.
      return fail(9, `Lent push did not go through (${detail}). This is not a GitHub refusal: wait a minute and run the same command again. If git reports a missing object, run "git fetch --unshallow" first. If it fails three times, end the run and quote this message.`);
    }
    writeResult('refused', detail);
    return fail(8, `Lent push refused: ${detail}`);
  } finally {
    fs.rmSync(scratch, { recursive: true, force: true });
  }
}

if (require.main === module) {
  const [option, pr, ...rest] = process.argv.slice(2);
  const { HIVE_FIX_PUSH_DIR: dir, HIVE_FIX_PUSH_TASK: taskID, HIVE_FIX_OWN_PRS: ownPRs } = process.env;
  const dropCredit = rest.length === 1 && rest[0] === '--drop-ai-credit';
  if (ownPRs && option === '--pr' && pr && dropCredit) {
    try { process.exitCode = runOwn(JSON.parse(ownPRs), pr); } catch (_) {
      console.error('Could not run the repair; nothing pushed.');
      process.exitCode = 8;
    }
  } else if (option !== '--pr' || !pr || (rest.length && !dropCredit) || !dir || !taskID) {
    console.error('Use the lent push command from your task prompt: --pr <owner/name>#<number> [--drop-ai-credit].');
    process.exitCode = 2;
  } else {
    try { process.exitCode = run(dir, taskID, pr, dropCredit); } catch (_) {
      console.error('Could not use the lent push key.');
      process.exitCode = 8;
    }
  }
}

module.exports = { rejectedField, writeRecord, deleteRecord, deleteLeftovers, readResult, supportsGit, rewriteProblem };
