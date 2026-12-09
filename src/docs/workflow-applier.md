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

## Two applier versions

There are two variants of the applier workflow. They share the same dispatch
contract (`hive.workflow-apply.v1`) and the same validation logic (payload
checks, attested-approval verification, scope guard, `git apply --check`), but
they differ in what happens after validation succeeds.

| Aspect | Push-and-PR (original) | Validate-and-hand-off (Option C) |
|---|---|---|
| **Permissions** | `contents: write`, `pull-requests: write` | `contents: read`, `issues: write` |
| **Post-validation action** | Commits, pushes a branch, opens a PR | Uploads `validated-diff` artifact, writes job summary, posts same-repo comment |
| **Run summary heading** | (no standard heading) | `## Workflow diff validated, ready for maintainer push` |
| **Maintainer next step** | Review and merge the opened PR | Download artifact, push the diff with Workflows-permission credentials |

### How to tell which version a repository runs

Open the repository's `.github/workflows/hive-workflow-applier.yml` and check
the `permissions:` block:

- `contents: write` and `pull-requests: write` → push-and-PR version
- `contents: read` and `issues: write` → validate-and-hand-off version

You can also tell from a successful run: the validate-and-hand-off version's
job summary starts with the heading
`## Workflow diff validated, ready for maintainer push`.

### What the validate-and-hand-off version produces

On a successful validation run, the validate-and-hand-off applier produces
three things:

1. **`validated-diff` artifact** — the normalized diff file (`change.diff`),
   downloadable with `gh run download <run-id> -R <repo> -n validated-diff`.
2. **Job summary** — a markdown record titled
   `## Workflow diff validated, ready for maintainer push` that includes:
   - approval metadata (approver, source issue, comment URL, diff sha256,
     dispatched by, validated base and commit SHA)
   - the list of paths touched
   - the maintainer push steps (bash snippet)
   - audit lines for the commit message
3. **Same-repo comment** — if the source issue lives in the same repository,
   a `ready-for-maintainer-push` comment is posted on that issue linking to the
   run and noting the artifact and summary. For cross-repo sources the run
   token cannot comment, so the summary and artifact are the hand-off record.

### Maintainer push steps (from the workflow summary)

When the validate-and-hand-off applier succeeds, the job summary includes this
exact push procedure (copied from
[`hivecommons/docs/.github/workflows/hive-workflow-applier.yml`](https://github.com/hivecommons/docs/blob/main/.github/workflows/hive-workflow-applier.yml)
and
[`hivecommons/quorum/.github/workflows/hive-workflow-applier.yml`](https://github.com/hivecommons/quorum/blob/main/.github/workflows/hive-workflow-applier.yml)):

```bash
gh run download <RUN_ID> -R <REPO> -n validated-diff -D /tmp/hive-validated
git switch -c hive/workflow-apply/issue-<ISSUE_NUMBER>
git apply /tmp/hive-validated/change.diff
git add -A .github/workflows
git commit -s  # keep the audit lines below in the message
git push -u origin HEAD
```

Audit lines to include in the commit message:

```
Approved-by: <approver>
Source-comment: <comment_url>
Diff-sha256: <diff_sha256>
Applier-run: <run_url>
```

The maintainer pushing must have credentials that include the **Workflows**
permission (for example a PAT with `workflow` scope, or an SSH key on a machine
with that permission). The ephemeral `GITHUB_TOKEN` in the applier run cannot
push under `.github/workflows/`.

### Repositories running each version

| Repository | Applier version | Notes |
|---|---|---|
| `hivecommons/hive` (v5 branch) | Push-and-PR | Original copy; default branch of v5 line |
| `hivecommons/hive` (v6 branch) | Validate-and-hand-off | Reshaped on v6 (default branch) |
| `hivecommons/docs` | Validate-and-hand-off | Reshaped in [hivecommons/docs#820](https://github.com/hivecommons/docs/pull/820) |
| `hivecommons/quorum` | Validate-and-hand-off | Reshaped in [hivecommons/quorum#177](https://github.com/hivecommons/quorum/pull/177) |
| `hivecommons/quorum-companion` | Validate-and-hand-off | Uses the validate-and-hand-off copy on `main` |
| `hivecommons/vexa` | Validate-and-hand-off | Installed at `.github/workflows/quorum-hive-workflow-applier.yml`, a path the hive does not check, so the hive replies *not installed* until it is moved to `.github/workflows/hive-workflow-applier.yml` |

> **Note:** The issue [#22442](https://github.com/hivecommons/hive/issues/22442)
> originally listed `quorum-companion` and `vexa` as still running the
> push-and-PR copy. Direct inspection of their default branches shows they
> have already been reshaped to the validate-and-hand-off version.

## Install the applier in a repository

The hive dispatches only to a repository that has the applier at exactly
`.github/workflows/hive-workflow-applier.yml` on its default branch, and only
when that file is a byte-for-byte copy of the one on this repository's default
branch
([`hive-workflow-applier.yml`](https://github.com/hivecommons/hive/blob/v6/.github/workflows/hive-workflow-applier.yml)):
the hive compares the two git blob SHAs before each dispatch. Copy the file
unchanged, and copy it again whenever the canonical one changes. Installing it
is itself a workflow change, so a person has to commit it.

The workflow asks for `contents: write` and `pull-requests: write` on its own
`GITHUB_TOKEN` (push-and-PR version) or `contents: read` and `issues: write`
(validate-and-hand-off version). If the repository restricts the default token,
allow GitHub Actions to create pull requests (push-and-PR) or to write issues
(validate-and-hand-off) in the repository's Actions settings. If the Actions
token cannot push workflow files in your setup, the comment in the
`Commit, push and open PR` step names the alternative: a
`HIVE_WORKFLOW_APPLIER_TOKEN` secret (push-and-PR version only; the
validate-and-hand-off version never pushes).

The `Verify the approval` step only accepts source issues in the
`hivecommons` organization (`issue_repo` must match `hivecommons/...`). Change
that pattern if you install the applier for repositories in another
organization.

Without the file, an approval still un-parks the issue, and the hive replies
once: *Workflow diff not dispatched: `.github/workflows/hive-workflow-applier.yml`
is not installed in `<repo>`*. The hive does not look for the applier under
any other file name.

With a copy that differs from the canonical one (an older version, or a local
edit), the approval still un-parks the issue, and the hive replies once:
*Workflow diff not dispatched: the applier in `<repo>` is blob `<x>`, canonical
is `<y>`; update it first*. An outdated copy may lack a fix to the approval
checks, so the hive refuses to dispatch to it.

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
| Where the approval must be | A `/hive approve` or `/hive decision` comment, or the dashboard | A comment by the approver, posted after the diff and after its last edit, whose first line is an approval command; editing the diff after approval needs a fresh `/hive approve` |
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
| *Workflow diff not dispatched: … is not installed* | The target repository has no applier at `.github/workflows/hive-workflow-applier.yml`. | [Install it](#install-the-applier-in-a-repository) at that exact path, or apply the diff by hand. |
| *Workflow diff not dispatched: the applier in … is blob …, canonical is …* | The installed applier is not a copy of the canonical one on this repository's default branch. | Replace it with the canonical file, then approve again with a new `/hive approve` comment; or apply the diff by hand. |
| *Workflow diff dispatched to the applier* | GitHub accepted the `repository_dispatch`. | Watch the linked **Hive Workflow Applier** run in the target repository's Actions tab. **Push-and-PR version:** on success it opens a PR on branch `hive/workflow-apply/issue-<N>-<run id>`. **Validate-and-hand-off version:** on success the run is green, the `validated-diff` artifact is available, and the job summary carries the maintainer push steps. A same-repo comment may also appear. |
| *Workflow diff dispatch to … failed* | GitHub refused the dispatch, or the outcome was unclear. The hive does not retry. | Check the target repository's Actions runs before applying the diff by hand, so it is not applied twice. |

A *dispatched* reply does not mean the change applied: the applier can still
refuse the run. Its failed run names the check that failed, for example
`no /hive approve by <login> on the issue after the diff was posted or last edited` or
`<login> has 'write' on <repo>; approval needs maintain or admin`.

The push-and-PR version's pull request is titled
`ci: apply approved workflow change from <owner/repo>#<N>`. Its commit carries
`Approved-by`, `Source-comment`, `Diff-sha256` and `Applier-run` lines, and its
body ends with `Refs <owner/repo>#<N>`, so merging it does not close the source
issue. Close the issue yourself once the PR merges.

For the validate-and-hand-off version, no PR is opened. The maintainer pushes
the validated diff using the steps in the job summary. After pushing, close the
source issue.