# The hive-coverage contract

Any repository a hive manages can report test coverage to that hive's quality report by publishing one small file, `hive-coverage.json`. The collector reads this file instead of parsing each repository's CI logs, so the report keeps working when a workflow changes and works for any hive deployment.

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
| `tool` | Name of the native tool that measured it. The dashboard shows this as the source. |
| `timestamp` | RFC 3339 time of the measurement. The collector uses it for freshness. |

A repository that does not publish the file shows as "no coverage reporting". A file that fails validation is treated as absent.

## Publishing it

Add one job to a CI workflow in the managed repository:

```yaml
jobs:
  coverage:
    uses: hivecommons/hive/.github/workflows/coverage-report.yml@v6
    with:
      ecosystem: go   # go, js, python, rust, java, or custom
```

The workflow runs the ecosystem's native tool, converts the result with [`hive-coverage.py`](../../.github/scripts/hive-coverage.py) and uploads the `hive-coverage` artifact. Set `publish-branch` to also publish the file to a branch at a stable path (the caller then needs `contents: write`).

| Ecosystem | Default command | Report read |
|---|---|---|
| `go` | `go test -coverprofile` | Go cover profile, statement basis |
| `js` | `vitest run --coverage` | `lcov.info`, line basis |
| `python` | `pytest --cov` | Cobertura XML, line basis |
| `rust` | `cargo llvm-cov --lcov` | `lcov.info`, line basis |
| `java` | `mvn verify jacoco:report` | JaCoCo XML, line basis |
| `custom` | none: pass `report-path` and `report-format` | `go`, `lcov`, `cobertura` or `jacoco` |

Override the command with the `command` input when a repository needs a different invocation. A repository that already produces a report can instead run `python3 hive-coverage.py build --format lcov --input lcov.info --tool mytool --out hive-coverage.json`, and check any file with `hive-coverage.py validate`.

## Collector side

`hive-coverage.py` also holds `read_contract()`, which returns the validated document or `None`. The quality-report collector should call it for each repository in the hive's managed-repos list and fall back to log-parsing where no contract is published. Wiring it into the per-repo report lands with the per-repo coverage dashboard change.
