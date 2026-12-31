# The hive-coverage contract

Any repository a hive manages can report test coverage to that hive's quality report by publishing one small file, `hive-coverage.json`. The contract lets the quality-report collector read this file instead of parsing each repository's CI logs, so the report keeps working when a workflow changes and works for any hive deployment. The file format, the builder, the reusable workflow and the collector-side read are all shipped.

## The file

```json
{
  "version": 1,
  "percent": 82.4,
  "basis": "statement",
  "tool": "go test -cover",
  "timestamp": "2026-12-30T12:00:00Z"
}
```

| Field | Meaning |
|---|---|
| `version` | Always `1`. |
| `percent` | Number from 0 to 100. |
| `basis` | `line`, `statement` or `branch`: what `percent` counts. |
| `tool` | Name of the native tool that measured it. The dashboard shows it beside the contract in the row's source. |
| `timestamp` | RFC 3339 time of the measurement. The collector uses it for freshness. |

A published file is the first source the collector reads, ahead of the codecov and CI log fallbacks, and a file that fails validation is treated as absent.

## Publishing it

Add one job to a CI workflow in the managed repository:

```yaml
jobs:
  coverage:
    uses: hivecommons/hive/.github/workflows/coverage-report.yml@v6
    with:
      ecosystem: go   # go, js, python, rust, java, or custom
      publish: true   # publish hive-coverage.json to the conventional hive-coverage branch
```

The workflow runs the ecosystem's native tool, converts the result with [`hive-coverage.py`](../../.github/scripts/hive-coverage.py) and uploads the `hive-coverage` artifact. Set `publish: true` to also publish the file to the conventional `hive-coverage` branch — the stable, known path the quality-report collector reads, so a repository that adopts it needs no per-repo configuration on the hive side. `publish-branch` publishes to a different branch instead when a repository needs one, but a custom name is not discoverable by the convention: the hive then reads that repository only through its fallbacks. Publishing runs in a separate `publish` job that alone holds `contents: write` (the caller must grant it), so the command that measures coverage runs with read access only. The publish step force-pushes a single-file orphan commit, replacing that branch wholesale, so use a dedicated branch: it refuses the repository's default branch, release-style names such as `main`, `v6`, `1.2` or `release/*` (in any case), a branch that has protection rules, and the head branch of an open change request. The scripts come from the same commit as the workflow, so a caller that pins the workflow by SHA gets pinned scripts. `working-directory` sets where the command and report path resolve.

| Ecosystem | Default command | Report read |
|---|---|---|
| `go` | `go test -coverprofile` | `hive-cov.out`, Go cover profile, statement basis |
| `js` | `vitest run --coverage` | `hive-cov/lcov.info`, line basis |
| `python` | `pytest --cov` | `hive-cov.xml`, Cobertura, line basis |
| `rust` | `cargo llvm-cov --lcov` | `hive-cov.info`, line basis |
| `java` | `mvn verify jacoco:report` | `target/site/jacoco/jacoco.xml`, line basis |
| `custom` | none: pass `report-path` and `report-format` | `go`, `lcov`, `cobertura` or `jacoco` |

Override the command with the `command` input when a repository needs a different invocation. An override must still write the report path in the table above (the table's commands are abbreviated; for example `vitest run --coverage` needs the lcov reporter writing `hive-cov/lcov.info`), or the job fails with a message naming the report it could not find. A repository that already produces a report can instead run `python3 hive-coverage.py build --format lcov --input lcov.info --tool mytool --out hive-coverage.json`, and check any file with `hive-coverage.py validate`.

The per-repo coverage dashboard (#28738) ships the fallback half of that order — codecov totals, then CI job-log parsing — and the contract read ahead of both lands with the collector wiring below.

## Collector side

The quality-report collector (`src/pkg/dashboard/per_repo_coverage.go`) reads the contract for each repository in the hive's managed-repos list: `hive-coverage.json` from the conventional `hive-coverage` branch that `publish: true` maintains, tried first, with codecov totals and then CI job-log parsing as the fallbacks for repositories that publish no contract. The validation is the Go twin of `read_contract()` in `hive-coverage.py` — version 1, `percent` from 0 to 100, a known `basis`, a non-empty `tool`, an RFC 3339 `timestamp`; a file that fails any rule is treated as absent, and unknown fields are tolerated so the contract can grow. The row's source names the contract and the tool that measured it (`hive-coverage.json from the hive-coverage branch (go test -cover)`), and `timestamp` drives the last-measured date and staleness. A repository that publishes to a custom `publish-branch` is not read through the contract — the convention is the only discoverable path — so it is measured by the fallbacks. The primary repo keeps its badge measurement, so its per-repo row and the Overview's coverage tile can never disagree.
