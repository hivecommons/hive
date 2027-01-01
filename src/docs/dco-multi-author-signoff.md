# Sign-off and authorship on multi-author and agent PRs

Several humans and hive agents (clankers) can push to one pull request. The
"Sign-off survives the squash" check
(`.github/workflows/dco-squash-attribution.yml`, logic in
`src/scripts/check-squash-signoff-attribution.sh`) accepts that without
weakening the DCO.

## Why this is safe

GitHub's squash merge writes one commit authored by the PR author, keeps the
branch commits' messages (and so their `Signed-off-by:` trailers), and adds a
`Co-authored-by:` trailer for every commit author other than the PR author.
Every human who pushed is therefore attributed in the landed commit, and a
sign-off is only a problem when it names someone the landed commit does not
represent.

## The rule

For every non-merge, non-exempt commit that carries a `Signed-off-by:`:

1. At least one sign-off must be from a **human** identity: not a bot or app
   (`[bot]`, Copilot, `github-actions`, `actions-user`, release bots).
2. That human must be **represented** in the squash: the PR author, the author
   of any non-bot commit in the PR, or a human named in a `Co-authored-by:`
   trailer on any commit in the PR. Addresses are matched by exact email or, for
   GitHub noreply forms (`<login>@users.noreply.github.com`,
   `<id>+<login>@users.noreply.github.com`), by account.
3. A commit authored by an agent follows the same rule: it needs the sign-off of
   the human who owns or dispatched it. `Assisted-by:` and `Co-authored-by:`
   agent trailers never count as sign-offs.
4. No `Signed-off-by:` may name an **AI tool or model**. A line like
   `Signed-off-by: Claude Opus 5.5` beside a real human's sign-off fails as
   `tool-signoff`: the squash would copy both onto the protected branch, and a
   tool cannot certify origin under the DCO. The match list
   (`bin/lib/ai-trailers.sh`, shared with the worker git hooks) names AI coding
   tools and models only, so a hive lane's own bot sign-off beside its owner's
   is still accepted. The worker strips the line in `prepare-commit-msg` and `commit-msg`.
   `prepare-commit-msg` still runs with `git commit --no-verify`. The worker
   `pre-push` hook and the relay's lent fix push refuse it if it remains (see
   [outbound-prose.md](outbound-prose.md#worker-git-hooks)); this check is the
   backstop, and it judges that shape even when the worker-side switches are
   off.

In this repository the check also fails an AI tool's `Co-authored-by:`,
`Assisted-by:` or `Generated-by:` line, a line that is only a footer crediting
one ("Generated with", "Made with" and the like), and a commit authored under a
tool's own address (`ai-attribution`), merge commits included: Tide's squash
would copy each of them onto the protected branch. The workflow sets
`AI_TRAILER_CHECK_MODE=fail` for this; `warn` only annotates, and unset, the
script's default, says nothing about them.

One message it cannot see is that of the merge commit itself, which whoever
merges writes after the pull request checks have run. `dco-push-delta.yml` reads
the pushed commits and puts a warning on its run for each line crediting an AI
tool there (`.github/scripts/ai-credit-push-report.sh`). It does not fail: the
commit is already on the branch and cannot be repaired.

## What still fails

| Shape | Verdict |
| --- | --- |
| Only a bot's `Signed-off-by:` (including a bot signing its own commit) | `bot-signoff` |
| A `Signed-off-by:` naming an AI tool or model beside a real human sign-off (standing alone, it was already failed as `bot-signoff` or `foreign-signoff`) | `tool-signoff` |
| A human sign-off tied to no commit author, PR author or co-author in the PR (impersonation guard) | `foreign-signoff` |
| An AI tool's `Co-authored-by:`, `Assisted-by:` or `Generated-by:` line, a footer crediting one ("Generated with", "Made with" and the like), or a commit authored under a tool's own address | `ai-attribution` |
| No sign-off at all | Reported by the DCO app, not this gate |

Unchanged exemptions: the automated release commit (bot-authored, self-signed,
touching only `CHANGELOG.md` and `changelog.d/`), the `merge-method/merge`
election for a bot-authored self-signed commit, bot-authored PRs, and commits
already reachable from the default branch.

## What to do when it fails

- Your own commit: `git commit --amend -s --no-edit`, then
  `git push --force-with-lease`.
- A tool's or model's `Signed-off-by:` on your commit: remove that line — a
  tool does not sign off. Keep your own sign-off
  (`git commit --amend`, delete the line, then
  `git push --force-with-lease`).
- A line that credits an AI tool (`ai-attribution`): on your own branch, run
  `git fetch https://github.com/hivecommons/hive v6`, then
  `git show FETCH_HEAD:bin/lib/ai-trailers.sh | bash -s -- rewrite FETCH_HEAD`,
  then `git push --force-with-lease`. It changes commit messages only. For a PR
  the hive opened, or when your relay is connected, the hive's fix task does
  this. A commit written under a tool's own address needs
  `git commit --amend --reset-author -s` instead.
- An agent commit made for you: add your `Signed-off-by:` and remove any line
  that credits the tool.
- A bot's commit you started your branch from (a hive candidate branch, a
  closed hive PR): make it yours with `git commit --amend --reset-author -s` on
  that commit, and change the bot's `Signed-off-by:` line to `Co-authored-by:`.
- A collaborator's commit: they sign it, or add
  `Co-authored-by: Name <email>` for them so the squash represents them. Do not
  sign off for someone else and do not add a bot sign-off.

The same message is printed by the check itself and by `native-queue-policy`
when the check or the DCO app is red on a PR head. `native-queue-policy` does
not re-derive the rule: it requires the exact-head verdict of "Sign-off survives
the squash" and of the DCO app, so a legitimate multi-author PR is only blocked
when one of those providers is genuinely red. The two forward-merge exceptions
in [native-merge-queue.md](native-merge-queue.md#required-checks-and-provider-boundaries)
are the one case where the DCO app's verdict is not required: a v5→v6 top-up
substitutes prow's `dco` status, and a v6→v7 sync is gated by this check alone,
because every carried commit already passed its source line's DCO gate and the
app's exact-email match cannot see the squash-authored email form those lines
carry.
