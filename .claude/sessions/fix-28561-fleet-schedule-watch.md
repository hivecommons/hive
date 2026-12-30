# fix-28561-fleet-schedule-watch (#28561)

hivecommons/vexa's weekly `image-cve-scan` failed four Mondays in a row with
nothing reporting it (#28561). The issue proposed a `report` job inside vexa's
`quorum-image-cve-scan.yml`, but noted that job needs a cross-repo token and
an owner-chosen destination, because vexa has issues disabled. This PR lands
the reporting on the hive side instead: `.github/workflows/fleet-schedule-watch.yml`
runs daily, `.github/scripts/fleet-schedule-watch.py` pulls the watched
workflows' scheduled runs (public Actions data, no Actions scope needed) and
keeps ONE tracking issue per watched (repository, workflow) in this repository:
created on first failure, commented once per NEW failing run (hidden
`commented-run=<id>` marker in the body, so an unchanged failure only edits
the body silently), closed with a comment when a run succeeds again. Cancelled
and startup-failure runs change nothing — infrastructure is not a green scan
and must not close an unresolved failure.

- **Why pull, not push:** the contributor lane that landed this has no push
  access to hivecommons/vexa at all, and the pull model removes the open
  question the issue parked on (destination + cross-repo token): the
  workflow's own `GITHUB_TOKEN` files the issue where people already look,
  and the watched repository is never written to. Decision taken by hive.
- **Modelled on `static-model-freshness.yml`** (the closest existing pattern:
  scheduled workflow + Python script + hermetic test + one labelled tracking
  issue managed with `gh`): job-scoped `issues: write`, `persist-credentials:
  false`, SHA-pinned checkout, values interpolated through `env` (zizmor),
  selftest job on PRs touching the three files, `DRY_RUN=1` via
  `workflow_dispatch` input.
- Adding a watch is one `Watch(...)` entry in `WATCHES`; titles are the
  stable issue keys, so a target never gets two tracking issues.
- `gh api --input -` payloads carry an explicit `Content-Type:
  application/json` header: `--input` sends the body verbatim and GitHub
  answers a bare body with 415 on these endpoints.

Not run locally (AGENTS.md: CI is the verdict): the hermetic test suite
(`.github/scripts/test-fleet-schedule-watch.py` runs in the workflow's
selftest job), golangci-lint, zizmor. Ran: an AST syntax parse of both new
Python files and a YAML parse of the workflow (read-only checks, the
`gofmt -l` equivalent).
