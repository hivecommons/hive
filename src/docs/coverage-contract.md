# The hive-coverage contract

Any repository a hive manages can report test coverage to that hive's quality report by publishing one small file, `hive-coverage.json`. The contract is meant to let the quality-report collector read this file instead of parsing each repository's CI logs, so the report keeps working when a workflow changes and works for any hive deployment. What ships today is the file format, the builder and the reusable workflow; the collector-side read arrives later (see [Collector side](#collector-side)).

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

Once the collector is wired in, a published file is the first source it reads, ahead of the codecov and CI log fallbacks, and a file that fails validation will be treated as absent. `read_contract()` already implements that validation.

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

The per-repo coverage dashboard (#28738) itself ships the fallback half of that order — codecov totals, then CI job-log parsing — and does not read the contract yet; wiring `read_contract()` against the conventional branch's published files is the follow-up it leaves. Until the read lands, a repository is read only through those fallbacks, whatever branch it published to.

## Collector side

`hive-coverage.py` also holds `read_contract()`, which returns the validated document or `None`. The quality-report collector should call it for each repository in the hive's managed-repos list — reading `hive-coverage.json` from the conventional `hive-coverage` branch that `publish: true` maintains — and fall back to log-parsing where no contract is published. Wiring it into the per-repo report is the follow-up #28738 deliberately leaves open; it does not land with that change.
