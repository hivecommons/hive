# CI runner labels, and why a fork must be able to run this repository's CI

Most of this repository's heavy CI runs on a self-hosted fleet labelled
`[self-hosted, hive]` (#5850–#5868). Those labels only exist in
`hivecommons`, and until #6083 they were written into `runs-on:` directly.

## What that cost a fork

A fork inherits the workflows and not the fleet, so 24 `runs-on:` declarations
across 12 workflows asked for a runner that repository does not have. The
result is not a failure — it is worse than one:

- **The jobs never start.** They sit in `queued` indefinitely. A red X is a bug
  report; a job that never runs reports nothing, and the pull request simply
  never reaches a conclusion.
- **They wedge the workflow.** A queued run holds its workflow's concurrency
  group, so the next push's run of the same workflow queues behind it.
  `cancel-in-progress` does not clear it, because the blocker was never *in
  progress*.
- **They cannot be cancelled.** There is no runner to deliver the cancellation
  to. Measured: `POST /actions/runs/<id>/cancel` returned `202 Accepted` and the
  run was still `queued` 22 minutes later. Short of deleting the run, the wedge
  is permanent.

Measured on a fork of `v4`: one pull request produced 26 workflow runs, **14 of
which were still `queued` an hour later**, having never started.

## How it works now

The label set is a repository (or organisation) **variable**, and every
expression falls back to a GitHub-hosted runner when it is unset:

```yaml
runs-on: ${{ fromJSON(vars.HIVE_RUNNER_LABELS || '["ubuntu-latest"]') }}
```

Jobs that additionally keep untrusted pull-request code off the fleet keep the
guard they already had, and only the label source changes:

```yaml
runs-on: ${{ (github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository)
             && fromJSON(vars.HIVE_RUNNER_LABELS || '["ubuntu-latest"]') || 'ubuntu-latest' }}
```

**The fallback goes inside `fromJSON`'s argument, deliberately.** The obvious
alternative —

```yaml
runs-on: ${{ vars.HIVE_RUNNER_LABELS && fromJSON(vars.HIVE_RUNNER_LABELS) || 'ubuntu-latest' }}
```

— only works if GitHub short-circuits `&&` before evaluating
`fromJSON('')`, which would otherwise be an error rather than a fallback. That
is true today and is not something to rest fleet-wide CI on. Written as above,
`fromJSON` is handed valid JSON whether or not the variable is set.

`src/deploy/test_runner_labels_portable.sh` enforces both halves: no `runs-on:`
may name the fleet directly, and no use of the variable may omit the inner
fallback.

## For `hivecommons` — one variable, set once

> **This must be set for the fleet to keep being used.** With
> `HIVE_RUNNER_LABELS` unset, every job that used to run on the fleet runs on
> `ubuntu-latest` instead. Nothing breaks silently — the jobs run, and run
> green or red on their merits — but the heavy lanes lose the fleet's
> resources until the variable exists.

```sh
# Organisation-wide (preferred: one setting covers every repo in the org)
gh variable set HIVE_RUNNER_LABELS --org hivecommons --body '["self-hosted","hive"]'

# Or per repository
gh variable set HIVE_RUNNER_LABELS --repo hivecommons/hive --body '["self-hosted","hive"]'

# Confirm
gh variable list --repo hivecommons/hive | grep HIVE_RUNNER_LABELS
```

The value is a JSON array of labels, exactly what `runs-on:` accepts.

## For a fork — nothing to do

Set nothing and CI runs on GitHub-hosted runners. If your fork *does* have its
own fleet, set `HIVE_RUNNER_LABELS` to its labels and the same workflows will
use it.

## Splitting runs between two runner pools

A job names one runner scale set, so a queue on one pool never drains into
another by itself. The heavy workflows (`v2-tests.yml`, `v2-ci.yml`,
`docker.yml`, `go-security-analysis.yml`, `coverage-hourly.yml`,
`dashboard-mobile-shots.yml`) therefore pick a pool per run:

| Variable | Meaning |
| --- | --- |
| `HIVE_RUNNER_LABELS_OKE` | labels of the second pool; empty sends everything to the primary pool |
| `HIVE_RUNNER_OKE_SHARE` | percent of runs on the second pool, 0 to 100 in steps of 10, default 0 |

The last digit of the run id decides, so all jobs of a run land on one pool.
Set the share in proportion to what each pool can hold, not to its queue. Only
new runs use a changed share:

```sh
src/deploy/ci-runners/oke/set-share.sh 30
```

The share does not limit how many runners start: `maxRunners` on the scale set
does, and it is what protects other services on shared nodes. A fork sets
neither variable and still gets `ubuntu-latest`.

`src/deploy/test_runner_labels_portable.sh` fails when a job of these workflows
bypasses the split. The arm64 lane is exempt.

## The coverage job has its own runner set

The `coverage` job of `coverage-hourly.yml` runs the whole race-enabled suite in
one pass, and the dashboard package alone uses over 14 GiB. The shared runner
sets stop a job at 16 GiB, so GitHub reported "the self-hosted runner lost
communication with the server" (#28509). `HIVE_COVERAGE_RUNNER_LABELS` sends
this one job to a runner set with a 32 GiB limit:

```sh
gh variable set HIVE_COVERAGE_RUNNER_LABELS --repo hivecommons/hive --body '["hive-runners-oke-coverage"]'
```

Set it only while that runner set is online, or the job queues forever. Delete
the variable to go back to the shared pools. See
`src/deploy/ci-runners/oke/README.md` for the runner set itself.

## Light jobs do not wait behind heavy ones

Gates such as `native-queue-policy`, `changelog-fragment-guard` and
`Sign-off survives the squash` run for seconds, but on the heavy pool they
waited about 8 minutes for a runner (median, 2026-12-30), and several run again
on every label change. They use their own variable, which defaults to a
GitHub-hosted runner:

```yaml
runs-on: ${{ fromJSON(vars.HIVE_LIGHT_RUNNER_LABELS || '["ubuntu-latest"]') }}
```

Leave `HIVE_LIGHT_RUNNER_LABELS` unset to run them on `ubuntu-latest`. To send
them to a pool instead, set it to that pool's labels, for example
`["hive-runners-lke"]`; deleting the variable undoes it. Workflows that also
read `HIVE_HOSTED_TO_POOL` need their switch listed there before this variable
applies to them. The variable is only read where its expression is reached:
fork pull requests keep the fork guard's `ubuntu-latest` fallback, and the
switch-gated workflows consult it only on same-repository pull requests — on
push and schedule events the expression's trailing fallback picks the runner.

A job is light if it finishes in under two minutes and does not build or test
Go, run a browser or containers, or need tools from the pool image. To move one:

```sh
python3 src/deploy/ci-runners/apply-light-routing.py .github/workflows/<file>.yml:<job>
```

`src/deploy/test_runner_labels_portable.sh` lists the jobs that stay on the
heavy pool, with the reason. A new job there fails the test until it is moved
or added to the list.

## What still runs on GitHub-hosted runners, and why

The current runner image has the Go/Node toolchains and a Docker daemon, so
gh-free Docker, coverage, license and shell-test lanes can use the same
fork-safe fleet expression as the rest of CI. This includes `docker.yml`'s
`gate`, amd64 image build legs, arm64 image build legs via QEMU, and manifest
`merge*` jobs, the remaining `v2-ci.yml` Docker smoke job,
`coverage-hourly.yml`, `dco-post-merge.yml`, `fossa.yml` and
`notice-autofix.yml`.

A few jobs are still pinned to `ubuntu-latest` on purpose:

- Jobs that invoke the `gh` CLI (`tagged-release.yml`, `promote-stable.yml` —
  its `promote-stable.sh` failed with `gh: command not found` on the fleet and
  stalled the `stable` channel, #10042 — `prune-ghcr*.yml`,
  issue/PR command workflows, refs/cache/changelog/docs reminders,
  `gh-aw-compile.yml`, `ci-infra-*.yml`, `hive-of-the-week.yml` and similar)
  stay hosted until the self-hosted image includes `gh` and that image is
  rolled out to the pool.
- `v2-ci.yml` `overlayfs-exec-guard` needs the hosted VM's systemd-managed
  containerd service and overlayfs snapshotter.
- `suid-contract.yml` runtime jobs stay hosted: their capability-removal
  assertions rely on hosted Docker's runtime isolation; the self-hosted DIND
  path leaves those checks vacuous.
- `podman-rootless-lane.yml`, `podman-rootful-lane.yml` and
  `quadlet-gate.yml` require the hosted runner's Podman/rootless stack or the
  pinned Podman container workflow they explicitly assert.
- `formal-verify.yml` installs Spin at runtime; the self-hosted image does not
  carry the formal-verification toolchain yet.
- `ci-runner-image.yml` builds the image the pool runs on, so it remains hosted
  to avoid a chicken-and-egg dependency on the image being rebuilt.
- `ci-runner-canary.yml` keeps its watchdog and reporter hosted by design:
  those jobs diagnose the self-hosted pool and must not depend on it.
- `cli-pin-bump.yml` stays hosted because its smoke path still depends on the
  hosted image contract and `gh` CLI.

When moving a Go job to the fleet, set `cache: false` on `actions/setup-go` and
`skip-cache: true` on `golangci-lint-action`: the runners mount a persistent
`GOCACHE`/`GOMODCACHE`, and the actions' post-step cache save would otherwise
tar that multi-GB shared cache on every run (#8762).

`docker.yml` arm64 image builds run on the amd64 LKE pool with
`docker/setup-qemu-action`, while each Dockerfile's Go builder stage runs on
`$BUILDPLATFORM` and cross-compiles static Go binaries for `$TARGETARCH`.
Only runtime package-install layers and the tmux build run under emulation.
Set `HIVE_ARM64_RUNNER` to a JSON `runs-on` value such as
`["ubuntu-24.04-arm"]` only as an explicit hosted-runner fallback.

## Clearing runs already wedged

This change stops new wedges; it does not clear existing ones, because a run
queued for a label nothing carries cannot be cancelled. Delete the run:

```sh
gh api -X DELETE repos/<owner>/<repo>/actions/runs/<run_id>
```

Check for stuck runs first, so you delete only what is actually wedged:

```sh
gh run list --repo <owner>/<repo> --status queued --limit 50 \
  --json databaseId,workflowName,createdAt,status
```

## Still open

A job that can never be scheduled queues rather than failing, upstream
included — a **fleet outage looks exactly like a missing fleet**. #6083
suggests a short-timeout preflight job on a GitHub-hosted runner that asserts
the fleet is reachable, turning that into a legible red X. That is not done
here: it needs a decision about whether every workflow pays for such a job, and
guessing at the shape is worse than raising it.


## Finding flaky tests in recent CI

Use `src/scripts/ci-flake-tally.sh` when the v5 test workflow is red and you need to separate repeat Go test failures from build or infrastructure noise. The script unsets `GITHUB_TOKEN`, scans recent `v2-tests.yml` runs, fetches failed job logs, strips the GitHub log timestamp prefix, and ranks failing `--- FAIL:` tests and `FAIL github.com/...` packages by distinct workflow run count; failed runs with no test failure marker are listed separately as build/infra failures.

```sh
bash src/scripts/ci-flake-tally.sh -n 40
```

Flake policy: the Go test shards rerun failing tests automatically with gotestsum (2 retries, up to 5 failing tests per shard). Any rerun is surfaced in the job summary, emitted as a warning annotation, uploaded as a `flaky-tests-*` artifact, and tracked with a deduplicated `ci-flake` issue from v5/v6 push runs and the scheduled run, even when another shard of that run ended red (a test that failed every rerun is a failure, not a flake). A red scheduled run files a `ci-failure` issue that lists the failing tests from the shard logs and flags a likely flake when another `v2-tests.yml` run on the same commit passed. A rerun is not a pass: fix the flaky test rather than treating the green shard as resolved.
