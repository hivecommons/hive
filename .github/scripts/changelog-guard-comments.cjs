'use strict';

// The two sticky helper comments of changelog-fragment-guard.yml: the
// "fragment needed / added for you" guidance and the "fragment in the wrong
// directory" git mv commands (#5675, #11919).
//
// They are help, not the check: the guard step alone decides whether the
// check is red. So nothing here may fail the job. On 2026-12-22 the workflow
// token's API budget was spent (82 PRs opened in 30 minutes) and the comment
// listing was refused with "API rate limit exceeded for installation", which
// turned the required changelog-fragment-guard check red on PRs whose
// fragment was fine. Every API failure is now a warning, and the reads are
// made only when a comment can have changed:
//   - a label flip other than `no-changelog` cannot change the guard's
//     outcome, so the comments are as the last run on this head left them and
//     nothing is read (the hive flips stage labels many times per PR);
//   - a PR that was just opened has no earlier comment to update or remove,
//     so nothing is read unless there is something to post;
//   - otherwise both comments are found in ONE listing, and a comment whose
//     text is already right is left alone.

const fs = require('node:fs');
const { rateLimitOf } = require('./native-queue-policy.cjs');

const GUIDANCE_MARKER = '<!-- changelog-fragment-guard -->';
const MISPLACED_MARKER = '<!-- hive-changelog-misplaced -->';
// The one label the guard reads (HAS_NO_CHANGELOG_LABEL in the workflow).
const GUARD_LABEL = 'no-changelog';
const LABEL_ACTIONS = ['labeled', 'unlabeled'];
const COMMENTS_PER_PAGE = 100;

function readLines(file) {
  if (!file || !fs.existsSync(file)) return [];
  return fs.readFileSync(file, 'utf8').split('\n').map(s => s.trim()).filter(Boolean);
}

// The git mv command for each fragment under src/changelog.d/.
function moveCommands(misplaced) {
  return misplaced.map(f => 'git mv ' + f + ' changelog.d/' + f.split('/').pop());
}

function misplacedBody(commands) {
  return [
    MISPLACED_MARKER,
    '### Changelog fragment in the wrong directory',
    '',
    'Fragments live in `changelog.d/` at the **repository root**, not under `src/`. Files under `src/changelog.d/` are never compiled into `CHANGELOG.md`, so the **changelog-fragment-guard** check fails. Move them and push:',
    '',
    '```sh',
    ...commands,
    'git commit -s -m "changelog: move fragment to repo-root changelog.d/"',
    '```',
    '',
    'See `changelog.d/README.md` (#5675, #11919). This comment is removed automatically once nothing is misplaced.',
  ].join('\n');
}

function autofixedBody(file) {
  return [
    GUIDANCE_MARKER,
    '### Changelog fragment added for you',
    '',
    'This PR changes code under `src/` and had no `changelog.d/` fragment, so CI pushed `' + file + '` generated from the PR title (signed-off, by github-actions[bot]).',
    '',
    '- Reword the bullet if the title is not how the entry should read in CHANGELOG.md (category prefix drives the semver bump: `added` / `changed` / `deprecated` / `fixed` / `security`).',
    '- If the change is **not** user-visible, delete the file and ask a maintainer for the `no-changelog` label.',
    '- Pull before your next push: `git pull --rebase`.',
    '',
    'See `changelog.d/README.md` (#5675). This comment is removed automatically once the check passes.',
  ].join('\n');
}

function neededBody(number, suggested) {
  // The guard names the exact file (#24596); it is absent only when the
  // guard failed for another reason, e.g. a malformed fragment.
  const file = suggested || 'changelog.d/<category>-' + number + '.md';
  return [
    GUIDANCE_MARKER,
    '### Changelog fragment needed',
    '',
    'This PR changes code under `src/` but has no valid `changelog.d/` fragment and no `no-changelog` label, so the **changelog-fragment-guard** check fails.',
    '',
    'Pick one:',
    '',
    '**A. The change is user-visible** (feature, fix, new env var, behavior/security change) — create `' + file + '` and push. Its content is one `- ` bullet of one or two sentences in the voice of `CHANGELOG.md`; the category prefix must be exactly one of `added` / `changed` / `deprecated` / `fixed` / `security`:',
    '',
    '```sh',
    "echo '- <one or two sentences: what changed for an operator, with the issue link>' > " + file,
    'git add ' + file + ' && git commit -s -m "changelog: fragment for #' + number + '"',
    '```',
    '',
    '**B. Not user-visible** (refactor, internal test plumbing, CI) — the `no-changelog` label exempts it: `gh pr edit ' + number + ' --add-label no-changelog` (or ask a maintainer to add it).',
    '',
    'Do not edit `CHANGELOG.md` directly; the release compiler assembles it from fragments (see `changelog.d/README.md`, #5675). This comment is removed automatically once the check passes.',
  ].join('\n');
}

// What each sticky comment should say after this run: a body, null for "no
// comment", or undefined for "not this run's to manage". The guidance comment
// is managed on same-repository PRs only (a fork run's token cannot write);
// misplaced fragments get their own comment instead of the generic guidance,
// whose text would be wrong there (#11919).
function desiredComments({ number, guardFailed, sameRepo, autofixPushed, autofixFile, suggested, misplaced }) {
  const commands = moveCommands(misplaced);
  let guidance;
  if (sameRepo) {
    if (!guardFailed || misplaced.length) guidance = null;
    else guidance = autofixPushed ? autofixedBody(autofixFile) : neededBody(number, suggested);
  }
  return { guidance, misplaced: commands.length ? misplacedBody(commands) : null, commands };
}

// Whether the comments can differ from what the last run on this PR left.
// Returns the reason no API read is needed, or '' when one is.
function noReadReason(context, desired) {
  const { action, label, pull_request: pr } = context.payload ?? {};
  if (LABEL_ACTIONS.includes(action) && typeof label?.name === 'string' && label.name !== GUARD_LABEL) {
    return `label "${label.name}" is not read by the guard, so the comments are as the last run left them`;
  }
  // Only `opened`: on any later event an earlier run may have commented after
  // this event's payload was built (the autofix push fires `synchronize`
  // before its own run posts), so the payload's comment count proves nothing.
  if (action === 'opened' && pr?.comments === 0 && !desired.guidance && !desired.misplaced) {
    return 'the PR was just opened with no comments and there is nothing to post';
  }
  return '';
}

async function applyComment(github, target, existing, body) {
  if (body === undefined) return 'unmanaged';
  if (body === null) {
    if (!existing) return 'absent';
    await github.rest.issues.deleteComment({ owner: target.owner, repo: target.repo, comment_id: existing.id });
    return 'deleted';
  }
  if (!existing) {
    await github.rest.issues.createComment({ ...target, body });
    return 'created';
  }
  // Already says this: no write.
  if (existing.body === body) return 'unchanged';
  await github.rest.issues.updateComment({ owner: target.owner, repo: target.repo, comment_id: existing.id, body });
  return 'updated';
}

// Bring both sticky comments in line with this run. Never throws: the job
// summary and the guard's own annotations already carry the instructions.
// Returns what it did, for the log and the tests.
async function syncComments({ github, context, core, env = process.env }) {
  const result = { read: false, guidance: 'skipped', misplaced: 'skipped', warning: '' };
  try {
    const number = Number(env.PR_NUMBER);
    const desired = desiredComments({
      number,
      guardFailed: env.GUARD_OUTCOME === 'failure',
      sameRepo: env.SAME_REPO === 'true',
      autofixPushed: env.AUTOFIX_PUSHED === 'true',
      autofixFile: env.AUTOFIX_FILE,
      suggested: readLines(env.SUGGESTED_FILE)[0] || '',
      misplaced: readLines(env.MISPLACED_FILE),
    });
    if (desired.commands.length) {
      await core.summary
        .addHeading('Misplaced changelog fragments', 3)
        .addRaw('Fragments live in `changelog.d/` at the repository root, not under `src/`. Run:\n\n')
        .addCodeBlock(desired.commands.join('\n'), 'sh')
        .write();
    }
    const skip = noReadReason(context, desired);
    if (skip) {
      core.info('Helper comments not read: ' + skip + '.');
      return result;
    }
    const target = { ...context.repo, issue_number: number };
    const comments = await github.paginate(github.rest.issues.listComments, { ...target, per_page: COMMENTS_PER_PAGE });
    result.read = true;
    const find = marker => comments.find(c => c.user?.type === 'Bot' && (c.body || '').includes(marker));
    result.guidance = await applyComment(github, target, find(GUIDANCE_MARKER), desired.guidance);
    result.misplaced = await applyComment(github, target, find(MISPLACED_MARKER), desired.misplaced);
    core.info('Helper comments: guidance ' + result.guidance + ', misplaced-fragment ' + result.misplaced + '.');
  } catch (error) {
    const limited = rateLimitOf(error);
    result.warning = limited
      ? 'Rate limited: the helper comments were not updated (GitHub API ' + limited.kind + ' rate limit: ' + error.message +
        '). This does not affect the check; the next run on this PR updates them.'
      : 'could not update the changelog helper comments (' + (error?.message ?? error) +
        '); the instructions are in the job summary and the guard annotations';
    core.warning(result.warning);
  }
  return result;
}

module.exports = {
  GUIDANCE_MARKER, MISPLACED_MARKER, GUARD_LABEL, moveCommands, desiredComments, noReadReason, syncComments,
};
