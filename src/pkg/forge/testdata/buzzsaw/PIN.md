# Pinned copy of the buzzsaw merge queue contract and conformance suite

Source: https://github.com/hivecommons/buzzsaw
Commit: 9d24274b7b3622148ba66739ee4bd1c0952b4501 (main after #82 and #83; the next buzzsaw tag after v0.4.0 replaces this commit as the pin)

| Here | Upstream |
| --- | --- |
| `forge/forge.go` | `internal/mergeq/forge/forge.go` |
| `fake/fake.go`, `fake/support.go` | `internal/mergeq/fake/` |
| `forgetest/forgetest.go` | `internal/mergeq/forgetest/forgetest.go` |

The files are verbatim except the import paths, which point at this directory.
Do not edit them here: change buzzsaw, then re-copy and bump the commit above.

Why a copy: buzzsaw's suite lives under `internal/` and targets Go 1.24, Hive
targets Go 1.26, so a shared module costs more than it saves today (decision in
buzzsaw `docs/design-merge-queue.md` section 3).

Why `testdata/`: the directory is skipped by `./...`, so the pinned packages
are not scored by the per-package coverage floor; they are built only as
imports of `queue_conformance_test.go` and `queue_conformance_hosts_test.go`
in `pkg/forge`, which run the suite against the GitHub, GitLab, Gitea and
Forgejo `QueueForge` adapters on every Hive `go test ./pkg/forge`.
