# Release-line carry-forward guard (#4405, #4462)

## Why this exists

Nine workflows pin their `push` / `pull_request` triggers to a hardcoded list of
version-branch names. That list is hand-maintained, and it has already gone
stale once. `podman-contract.yml` named `v2` alone, mainline moved to `v4`, and
the workflow stopped running entirely
([#4339](https://github.com/hivecommons/hive/issues/4339)). Its own header
records the lesson:

> a guard that never executes reports green forever, which is the one failure
> mode a guard cannot have.

That fix added `v4` to the list. It did not change the fact that the list is
hand-maintained, so the same failure was simply queued up for the day `v5` is
cut. `docker.yml` is the outlier whose *trigger* does not have the problem — it
fires on `'**'` with bot branches excluded, deliberately, so a PR's image always
builds.

So on the day `v5` branches, without this guard: the Docker image keeps building
on every branch, while both CI workflows, both security contract gates and all
five Podman guards report nothing at all. Not red — *absent*.

And the image that keeps building is never published
([#4462](https://github.com/hivecommons/hive/issues/4462)). The release-line
names are hand-written a **second** time outside any trigger: `docker.yml`'s
gate job carries them in a `LONG_LIVED` env var, its GHCR push policy. Only
branches named there publish a `<branch>-latest` tag. That list going stale is
the same class of bug reached from the other side, and it is worse than an
absent workflow, because it is *green*: `v5` builds on every push, `v5-latest`
never appears, no hive can be assigned to the new line through the hub's branch
switcher, and the image looks healthy throughout.

## What the guard is

Three files:

| File | Role |
|---|---|
| `.github/release-lines.yml` | Single source of truth: the release lines, and how each workflow relates to them. |
| `src/scripts/check-release-lines.sh` | Asserts every workflow's branch filters against that manifest. |
| `.github/workflows/release-line-guard.yml` | Runs it, on **every** branch. |

The [issue](https://github.com/hivecommons/hive/issues/4405) offered two shapes.
This is shape 1, *assert the set*, and not shape 2, *remove the pins* (trigger
on `v*`). Three reasons:

- `scorecard.yml` triggers on `main`, which is not a release line and does not
  match `v*`. A pattern cannot express it, so a pattern would leave the workflow
  pinned anyway — the guard would still be needed, for a smaller set.
- A `v*` pattern silently widens what runs. Any branch someone happens to name
  `validate-thing` starts running the Podman lanes. Coverage would be correct by
  construction, but nobody would be able to see what it covers.
- A pattern cannot express `docker.yml`'s push policy at all: `LONG_LIVED` is a
  shell word list compared against `github.ref_name`, not a trigger filter, and
  it deliberately includes two branches that are not release lines.

Asserting the set keeps the trigger blocks saying literally what they run on,
and turns cutting `v5` into one edit that CI enforces.

## Cutting a new release line

1. Add the branch name to `release_lines` in `.github/release-lines.yml`.
2. Add it to the trigger block of every workflow listed under `pinned`, or
   write down a `-name` exclusion with the reason.
3. Add it to every list under `env_lists` — today that is `docker.yml`'s
   `LONG_LIVED`, without which the new line builds but never publishes, and
   `dco-squash-attribution.yml`'s `RELEASE_LINES`, without which the squash
   sign-off check judges the new line's pull requests with the default
   branch's scripts.
Those three steps are what the guard enforces. They are not the whole cut: a
release line also cuts `vN.x.y` tags and, when it becomes the stable line,
owns the `candidate`/`latest`/`stable` channels. The v4→v5 cut
([#7721](https://github.com/hivecommons/hive/issues/7721)) did the rest by
hand-editing the release workflows, and the edited copies were then carried
onto `v6` still naming `v5`
([#9154](https://github.com/hivecommons/hive/issues/9154)). The full cut, on
the new line's branch unless noted:

4. **Tag path — no edit.** `tagged-release.yml` and `promote-stable.yml` serve
   the branch they were started from (`github.ref_name`) and refuse unless
   that branch is under `release_lines`
   (`src/scripts/check-release-lines.sh --is-release-line <branch>`). Step 1
   is what turns them on for the new line; before it, a dispatch from that
   branch fails at its first step instead of releasing or promoting another
   line. The check reads the script and manifest from the workflow's own
   ref, before the commit being released is checked out, and
   `tagged-release.yml` accepts a `docker.yml` run only when it was a `push`
   or `workflow_dispatch`, so a fork PR whose branch is named after a release
   line cannot approve itself. `derive-release-version.sh` mints `vN.0.0` as
   the first tag of a line on its own. Do **not** reintroduce a literal
   branch name in either workflow.
5. **Carry the cut to the new line's branch.** `workflow_dispatch` runs read
   the workflow, the manifest and the scripts from the dispatched ref, so the
   new line's own copies of `.github/release-lines.yml`,
   `tagged-release.yml`, `promote-stable.yml` and `check-release-lines.sh`
   must have the change too — forward-merge (top-up) it, or land it there
   directly. Until then the new line's copy still refuses.
6. **Non-default lines release through the relay.** `schedule` and
   `workflow_run` triggers only fire from the repository's default branch, so
   the hourly backstop and the hourly `stable` promotion follow it. The
   default copy of `tagged-release.yml` carries a `relay` job: when
   `docker.yml` completes a `push`/`workflow_dispatch` build on another
   declared release line, it dispatches `tagged-release.yml --ref <line>`,
   and that line's own copy takes the backstop path (resolve the tip, require
   published images, compile fragments, derive, release). That is how `v6`
   releases on every merge without being the default branch. A build that
   was cancelled on a non-default line is picked up by its next completed
   build or by a manual dispatch from that branch; the schedule does not
   relay.
7. **Channels — `docker.yml` on both branches, landed together.** Each
   branch's copy names its own channels in the three `publish-image-tags.sh`
   calls (`<branch> <include-latest> <channels>`) and the matching
   `SIGN_LATEST_TAG` / `RELEASE_BRANCH` / `CHANNELS` env on the cosign
   signing steps. Current ownership: `v6` takes `candidate`, `v7` takes `edge`,
   and `v5` takes none (it dropped `:latest` with
   [#25615](https://github.com/hivecommons/hive/pull/25615), [#25245](https://github.com/hivecommons/hive/issues/25245)). Flipping one branch without the other leaves two
   lines retagging `candidate` and `:latest` on every merge. `stable` and
   `:latest` are promoted from the default branch only, and `candidate` is one
   repository-wide tag, so `promote-stable.yml` must not be dispatched from a
   line that does not own it. Cutting a line as a *release* line and moving the
   *channels* to it are separate decisions: `v6` was cut on 2026-11-07 keeping
   `edge` + `v6-latest`, then took `candidate` and the `stable`/`latest`
   promotion; `v5` stopped writing `candidate` with #23194 and `:latest` with
   #25615 (#25245).
8. **The first release consumes the whole `changelog.d/` backlog.** A new
   line's `## Unreleased` has never been emptied, so its first release
   compiles every fragment it has accumulated. Every one must pass
   `check-changelog-fragment.sh`: a single malformed fragment fails
   `compile-changelog.sh` and therefore the decide job, and no tag is cut.
9. **Docs.** Update [releases.md](releases.md#release-lines-and-the-per-line-semver-policy)
   §Release lines, [release-channels.md](release-channels.md) (which branch
   publishes which channel), the branch table in `CONTRIBUTING.md`, and the
   line policy in `ROADMAP.md`. The line-status tables in
   [roadmap.md](roadmap.md) ("Release status and operator action") and
   `ROADMAP.md` ("Release lines at a glance") are enforced on the default
   branch: `src/scripts/check-roadmap-lines.sh` (a job in
   docs-link-check.yml) fails until both tables carry a row for every
   `release_lines` entry and mark non-release lines as retired, and, in the
   roadmap.md operator table only, each channel word (`edge`, `candidate`,
   `stable`) appears only in the owning line's row — `ROADMAP.md`'s
   at-a-glance rows carry transitional channel detail, so the channel-word
   rule exempts them. Inside those two sections it also fails on a backticked
   `[v4, v5]`-style release allow-list claim that does not equal the
   manifest's `release_lines` set, so a stale allow-list quote is red too
   ([#26017](https://github.com/hivecommons/hive/issues/26017)).

## What it checks

- **Both YAML spellings.** `branches: [v2, v4]` (v2-ci.yml, v2-tests.yml) and
  the block sequence used by the Podman lanes and the contract gates. A checker
  that understood only block sequences would silently skip the two highest-value
  entries.
- **Every branch filter in a file**, not the first one — `push` and
  `pull_request` blocks drift apart independently.
- **Classification is mandatory.** A workflow with a branch filter that appears
  in neither `pinned` nor `unpinned` fails. The next pinned workflow somebody
  adds is the next #4339.
- **Deliberate wildcards stay deliberate.** `docker.yml` is declared `unpinned`
  and is not flagged — but if its `'**'` is ever narrowed to a fixed list, that
  *is* flagged, and asks for it to be reclassified.
- **Stale manifest entries.** An entry naming a workflow that no longer exists,
  or one that has lost its branch filter, fails. A guard checking a file with
  nothing left to check is green for no reason.
- **Lists that are not triggers.** Entries under `env_lists`, keyed
  `<workflow.yml> <ENV_NAME>`, are held to the same set as the pinned triggers.
  The value takes the same `[extra]` / `[-excluded]` grammar; `mk` and `dd` are
  declared extras on `LONG_LIVED` — standing experimental branches that are not
  release lines but that a hive can be assigned to, so they legitimately publish
  a tag. `v6` was an extra here too while it was the development line the
  `edge` channel is re-based on
  ([#7721](https://github.com/hivecommons/hive/issues/7721)) — published, but
  not yet a release line; since its cut it is a `release_lines` entry
  instead. The value is read in any of the spellings a workflow env can take
  (`"v2 v4"`, unquoted, or `[v2, v4]`), with trailing comments ignored.
- **That the env list is still there to check.** The variable must appear
  exactly once in the workflow. Zero occurrences means it was renamed or
  removed, so the entry asserts nothing; more than one means the guard cannot
  tell which is the policy. Both fail rather than checking whichever came first.
  Prose that merely mentions the name — `docker.yml` has a comment saying the
  set is "defined ONCE below (LONG_LIVED)", and the gate step reads
  `$LONG_LIVED` in shell — is not a definition and is not counted.

`pinned` values adjust the expected set per workflow: `[main]` is an extra
branch the workflow legitimately allows, `[-v2]` a release line it deliberately
does not cover. An exclusion has to be written down, which is the point — it
turns a silent gap into a line somebody has to justify.

## The guard is not subject to the bug it guards against

`release-line-guard.yml` triggers on `branches: ['**']`, and is itself listed
under `unpinned` in the manifest, so the guard checks that fact about itself on
every run. A branch-pinned guard against branch-pinned workflows would be #4339
one level up.

Its path filter (`.github/**`, the manifest, the two scripts) is safe in a way a
branch filter would not be: this invariant can only be broken by editing a
workflow, the manifest, or the checker. `docker.yml`'s `LONG_LIVED` lives in a
workflow file, so it is inside that filter too.

The workflow runs the self-test *before* the check, because a checker that has
quietly stopped detecting anything would otherwise pass the real check for the
wrong reason.

## The infra workflow sync ([#4616](https://github.com/hivecommons/hive/issues/4616))

`scorecard.yml` is not only pinned — it is also one of the files the automated
workflow sync from [kubestellar/infra](https://github.com/kubestellar/infra)
distributes to every repo in the org (`sync-workflows.yml`, pushing branch
`sync/workflows-from-infra`). The infra copy pins `push.branches: [ "main" ]`
only; it cannot know about this repository's release-line manifest. So every
sync used to arrive with this guard red:

```
FAIL: scorecard.yml:7 branches: has [main], expected [main,v4] — missing: v4
```

That red is the guard doing its job. Merging such a sync branch as-is would
have silently stopped OpenSSF Scorecard running on `v4` — a workflow that
stops *triggering* reports nothing, which is exactly the #4339 failure mode
this guard exists to catch. The same sync also reverts other deliberate local
hardening (immutable-SHA pins on the cross-repo reusable workflows back to
`@main`, `pull_request` → `pull_request_target` with `secrets: inherit`), which
this guard does not check — a red guard on a sync branch is a reason to review
the whole sync diff, not just the line the guard names.

The resolution ([#4616](https://github.com/hivecommons/hive/issues/4616),
recommendation 2): the sync tool supports per-repo exclusions in
kubestellar/infra `caller-workflows/workflow-exclusions.yml`, and hive's
`scorecard.yml` is excluded there
([kubestellar/infra#146](https://github.com/kubestellar/infra/pull/146); the
equivalent [kubestellar/infra#145](https://github.com/kubestellar/infra/pull/145)
was superseded by it). This
repo maintains `scorecard.yml` locally and bumps its pinned
`reusable-scorecard.yml` SHA deliberately.

If a `sync/workflows-from-infra` branch ever goes guard-red on `scorecard.yml`
again, the upstream exclusion has been lost — restore it in
kubestellar/infra's `workflow-exclusions.yml`. Do not merge the sync branch,
and do not widen this repo's manifest entry to make the guard pass.

## Open: should `v2` still be in these lists?

Deliberately **not** answered by this guard — it is a maintainer call about
release-line support, and the issue asks for it to be surfaced rather than
settled. What the guard surfaced on its first run is that the repository is not
currently consistent about it: mainline is `v4`, eight of the nine pinned
workflows still fire on `v2`, and the ninth — `scorecard.yml` — never has. That
gap is recorded as `-v2` in the manifest rather than quietly corrected, because
turning OpenSSF Scorecard on for a release line is a decision, not a side effect
of adding a CI guard.

Either resolution is one edit to `release_lines` plus the workflows, and the
guard proves the edit is complete. See the note at the bottom of
`.github/release-lines.yml`.

## Running it locally

```sh
src/scripts/check-release-lines.sh          # assert the repository is in sync
src/scripts/test-release-lines-guard.sh     # prove the checker still fails when it should
src/scripts/check-release-lines.sh --is-release-line v6   # may the release workflows serve v6? (exit 0 = yes)
```
