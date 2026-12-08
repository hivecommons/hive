# Workflow applier: landing an approved `.github/workflows/` change

**Operator and maintainer page.** The hive's GitHub App token cannot push files
under `.github/workflows/` unless the App holds the **Workflows** permission (see
[Troubleshooting](troubleshooting.md#workflow-file-pushes-are-rejected-by-github-app-tokens)).
When an agent finds a fix that belongs in a workflow file, it posts the change on
an issue as a fenced `diff` block and parks the issue for a maintainer. The
workflow applier lets that maintainer land the diff with one `/hive approve`
comment, without the App ever getting the Workflows permission.

The flow has two halves:

1. **The hive** (`src/pkg/github/workflow_apply_dispatch.go`) finds the
   approved diff, checks it, and sends one `repository_dispatch` event of type
   `hive.workflow-apply.v1` to the target repository. That dispatch is the
   hive's only write for this step.
2. **The applier workflow** (`.github/workflows/hive-workflow-applier.yml`,
   installed in the target repository) checks the request against GitHub,
   applies the diff on a new branch with the repository's own Actions token, and
   opens a pull request. It never merges. A person reviews and merges that PR.
   Some repositories run the validate-and-hand-off version instead, which checks
   the diff the same way but never pushes: a maintainer pushes it. See
   [Two applier versions](#two-applier-versions).

## Install the applier in a repository

The hive dispatches only to a repository that has the applier at exactly
`.github/workflows/hive-workflow-applier.yml` on its default branch. Copy the
file from this repository's default branch
([`hive-workflow-applier.yml`](https://github.com/hivecommons/hive/blob/v5/.github/workflows/hive-workflow-applier.yml)).
Installing it is itself a workflow change, so a person has to commit it.

The rest of this section applies to the push-and-PR version. The
validate-and-hand-off version asks only for `contents: read` and
`issues: write` and needs no Actions setting or secret.

The workflow asks for `contents: write` and `pull-requests: write` on its own
`GITHUB_TOKEN`. If the repository restricts the default token, allow GitHub
Actions to create pull requests in the repository's Actions settings. If the
Actions token cannot push workflow files in your setup, the comment in the
`Commit, push and open PR` step names the alternative: a
`HIVE_WORKFLOW_APPLIER_TOKEN` secret.

The `Verify the approval` step only accepts source issues in the
`hivecommons` organization (`issue_repo` must match `hivecommons/...`). Change
that pattern if you install the applier for repositories in another
organization.

Without the file, an approval still un-parks the issue, and the hive replies
once: *Workflow diff not dispatched: `.github/workflows/hive-workflow-applier.yml`
is not installed in `<repo>`*.

## What the issue must contain

- **A fenced `diff` block.** The opening fence is three or more backticks or
  tildes followed by `diff`. The hive takes the last complete `diff` block from
  the most recent issue body or comment that has one and was posted before the
  approval. The hive skips its own workflow-apply replies.
- **Only `.github/workflows/` paths.** Every path the diff names must start with
  `.github/workflows/` and must not contain `..`. Binary patches and symlink or
  submodule modes (`120000`, `160000`) are refused. The applier also refuses
  `.github/actions/**` and any `action.yml` or `action.yaml`, then cross-checks
  the paths with `git apply --numstat`.
- **At most 32 KiB** of diff after normalization (CRLF to LF, trailing newlines
  stripped, exactly one newline added).
- **A diff that applies** to the target repository's default branch
  (`git apply --check`).
- **Optional `Target: owner/repo` line** in the same body as the diff, to apply
  it in another repository. Without it, the diff goes to the issue's own
  repository. The target must be a repository the hive manages.
- **A diff author with write access.** A diff posted by the hive itself is
  accepted. A diff posted by anyone else must come from someone who could
  un-park the issue, that is a person with `write`, `maintain` or `admin`.

When the hive refuses a diff, it posts one reply that lists each reason and
dispatches nothing. The approval itself still stands.

## Who can approve, and how

Approve with a **comment** on the issue whose first non-empty line is
`/hive approve`, or `/hive decision approve` (also `approved`, `lgtm`, or a bare
`yes`). See [Maintainer commands](maintainer-commands.md). The comment must come
after the comment that holds the diff.

The two halves check the approver differently:

| Check | Hive (dispatch) | Applier (before applying) |
|---|---|---|
| Repository role of the approver | `write`, `maintain` or `admin` on the issue's repository | `maintain` or `admin` on the target repository |
| Where the approval must be | A `/hive approve` or `/hive decision` comment, or the dashboard | A comment by the approver, posted after the diff, whose first line is an approval command |
| Diff identity | Computes `diff_sha256` | Recomputes the hash of the last `diff` block at `comment_url` and compares it with `diff_sha256` |

So, in practice:

- **Use a comment, not the dashboard.** A dashboard approval makes the hive
  dispatch, but it leaves no approval comment on the issue, so the applier
  refuses the run. Post `/hive approve` as a comment instead.
- **Approve as a `maintain` or `admin` user.** A `write` user's approval
  un-parks the issue and the hive dispatches, but the applier refuses it.
  Known limitation: the applier currently reads the legacy `permission` field,
  which reports `maintain` as `write`, so only `admin` passes until
  [#22371](https://github.com/hivecommons/hive/issues/22371) lands.
- **Do not edit the diff after approving.** The applier hashes the diff it
  finds at `comment_url` now. If the hash differs from the one the hive sent,
  the run fails.

## What you see

The hive answers each approval exactly once on the issue. Its reply carries a
hidden `<!-- hive:workflow-apply <key> -->` marker, so a later sweep never
dispatches or refuses the same approval twice. The reply is one of:

| Reply starts with | Meaning | What to do |
|---|---|---|
| *Workflow diff refused, nothing dispatched.* | The hive's scope guard refused the diff; the reasons are listed. | Post a corrected diff in a new comment, then approve again. |
| *Workflow diff not dispatched: … is not installed* | The target repository has no applier. | [Install it](#install-the-applier-in-a-repository), or apply the diff by hand. |
| *Workflow diff dispatched to the applier* | GitHub accepted the `repository_dispatch`. | Watch the linked **Hive Workflow Applier** run in the target repository's Actions tab. On success the push-and-PR version opens a PR on branch `hive/workflow-apply/issue-<N>-<run id>`; the validate-and-hand-off version leaves the diff for a maintainer to push (see [Two applier versions](#two-applier-versions)). |
| *Workflow diff dispatch to … failed* | GitHub refused the dispatch, or the outcome was unclear. The hive does not retry. | Check the target repository's Actions runs before applying the diff by hand, so it is not applied twice. |

A *dispatched* reply does not mean the change applied: the applier can still
refuse the run. Its failed run names the check that failed, for example
`no /hive approve by <login> on the issue after the diff was posted` or
`<login> has 'write' on <repo>; approval needs maintain or admin`.

The applier's pull request is titled
`ci: apply approved workflow change from <owner/repo>#<N>`. Its commit carries
`Approved-by`, `Source-comment`, `Diff-sha256` and `Applier-run` lines, and its
body ends with `Refs <owner/repo>#<N>`, so merging it does not close the source
issue. Close the issue yourself once the PR merges.

## Two applier versions

On 2026-12-08 the owner chose to keep the Workflows permission away from both
the hive's App and the applier
([#22015](https://github.com/hivecommons/hive/issues/22015), Option C). An
Actions token cannot push under `.github/workflows/` without that permission,
so a validate-and-hand-off version of the applier replaces the push with a
hand-off to a maintainer. Repositories move to it one at a time, so check which
version the target repository runs:

| | Push-and-PR | Validate-and-hand-off |
|---|---|---|
| `permissions:` in the workflow | `contents: write`, `pull-requests: write` | `contents: read`, `issues: write` |
| Checks before acting | Approval, diff hash, scope guard, `git apply --check` | The same |
| Result of a green run | A PR titled `ci: apply approved workflow change from <owner/repo>#<N>` | A `validated-diff` artifact and a run summary headed *Workflow diff validated, ready for maintainer push* |

A green run of the validate-and-hand-off version is the validation verdict
only. Nothing is pushed until a maintainer does it:

1. Open the run from the hive's *dispatched* reply. The run summary lists the
   approver, the source comment, the diff sha256, the commit the diff was
   checked against and the paths it touches.
2. When the source issue is in the same repository as the applier, the run
   also posts a *ready for maintainer push* comment on the issue. For an issue
   in another repository the run token cannot comment there, so the summary and
   the artifact are the only record.
3. Push the diff with credentials that hold the Workflows permission, using
   the commands in the run summary. They download the `validated-diff`
   artifact (`gh run download <run id> -R <target repo> -n validated-diff`),
   apply `change.diff` on a new branch, commit with `git commit -s`, and push.
   Copy the summary's `Approved-by`, `Source-comment`, `Diff-sha256` and
   `Applier-run` lines into the commit message so the audit trail matches the
   push-and-PR version.
4. Open a PR from that branch, have it reviewed and merged, then close the
   source issue.
