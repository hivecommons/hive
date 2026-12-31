# The hive-coverage contract

Any repository a hive manages can report test coverage to that hive's quality report by publishing one small file, `hive-coverage.json`. The contract is meant to let the quality-report collector read this file instead of parsing each repository's CI logs, so the report keeps working when a workflow changes and works for any hive deployment. What ships today is the file format, the builder and the reusable workflow; the collector and dashboard wiring arrive later (see [Collector side](#collector-side)).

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
| `tool` | Name of the native tool that measured it. Intended for the dashboard to show as the source once it reads the contract. |
| `timestamp` | RFC 3339 time of the measurement. The collector will use it for freshness. |

Once the collector is wired in, a repository that does not publish the file will show as having no coverage reporting, and a file that fails validation will be treated as absent. `read_contract()` already implements that validation.

## Publishing it

Add one job to a CI workflow in the managed repository:

```yaml
jobs:
  coverage:
    uses: hivecommons/hive/.github/workflows/coverage-report.yml@v6
    with:
      ecosystem: go   # go, js, python, rust, java, or custom
```

The workflow runs the ecosystem's native tool, converts the result with [`hive-coverage.py`](../../.github/scripts/hive-coverage.py) and uploads the `hive-coverage` artifact. Set `publish-branch` to also publish the file to a branch at a stable path. Publishing runs in a separate `publish` job that alone holds `contents: write` (the caller must grant it), so the command that measures coverage runs with read access only. The publish step force-pushes a single-file orphan commit, replacing that branch wholesale, so use a dedicated branch: it refuses the repository's default branch, release-style names such as `main`, `v6`, `1.2` or `release/*` (in any case), any branch with protection rules, and any branch that is the head of an open pull request, so the force-push cannot land on a branch people work on. A branch that exists but whose state cannot be read — or whose existence the probe cannot establish — refuses the publish rather than guessing. The scripts come from the same commit as the workflow, so a caller that pins the workflow by SHA gets pinned scripts. `working-directory` sets where the command and report path resolve.

| Ecosystem | Default command | Report read |
|---|---|---|
| `go` | `go test -coverprofile` | `hive-cov.out`, Go cover profile, statement basis |
| `js` | `vitest run --coverage` | `hive-cov/lcov.info`, line basis |
| `python` | `pytest --cov` | `hive-cov.xml`, Cobertura, line basis |
| `rust` | `cargo llvm-cov --lcov` | `hive-cov.info`, line basis |
| `java` | `mvn verify jacoco:report` | `target/site/jacoco/jacoco.xml`, line basis |
| `custom` | none: pass `report-path` and `report-format` | `go`, `lcov`, `cobertura` or `jacoco` |

Override the command with the `command` input when a repository needs a different invocation. An override must still write the report path in the table above (the table's commands are abbreviated; for example `vitest run --coverage` needs the lcov reporter writing `hive-cov/lcov.info`), or the job fails with a message naming the report it could not find. A repository that already produces a report can instead run `python3 hive-coverage.py build --format lcov --input lcov.info --tool mytool --out hive-coverage.json`, and check any file with `hive-coverage.py validate`.

## Collector side

`hive-coverage.py` also holds `read_contract()`, which returns the validated document or `None`. The quality-report collector should call it for each repository in the hive's managed-repos list and fall back to log-parsing where no contract is published. Wiring it into the per-repo report lands with the per-repo coverage dashboard change.
