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
   agent trailers are allowed and never count as sign-offs.

## What still fails

| Shape | Verdict |
| --- | --- |
| Only a bot's `Signed-off-by:` (including a bot signing its own commit) | `bot-signoff` |
| A human sign-off tied to no commit author, PR author or co-author in the PR (impersonation guard) | `foreign-signoff` |
| No sign-off at all | Reported by the DCO app, not this gate |

Unchanged exemptions: the automated release commit (bot-authored, self-signed,
touching only `CHANGELOG.md` and `changelog.d/`), the `merge-method/merge`
election for a bot-authored self-signed commit, bot-authored PRs, and commits
already reachable from the default branch.

## What to do when it fails

- Your own commit: `git commit --amend -s --no-edit`, then
  `git push --force-with-lease`.
- An agent commit made for you: add your `Signed-off-by:`; keep the agent
  trailer.
- A collaborator's commit: they sign it, or add
  `Co-authored-by: Name <email>` for them so the squash represents them. Do not
  sign off for someone else and do not add a bot sign-off.

The same message is printed by the check itself and by `native-queue-policy`
when the check or the DCO app is red on a PR head. `native-queue-policy` does
not re-derive the rule: it requires the exact-head verdict of "Sign-off survives
the squash" and of the DCO app, so a legitimate multi-author PR is only blocked
when one of those providers is genuinely red.
