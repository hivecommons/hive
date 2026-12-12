# Crux lives in `hivecommons/crux`

The Crux agent runtime (RFC
[#13536](https://github.com/hivecommons/hive/issues/13536), tracker
[#14138](https://github.com/hivecommons/hive/issues/14138)) is developed in
its own repository, [hivecommons/crux](https://github.com/hivecommons/crux),
as the Go module `github.com/hivecommons/crux`. Code review, CI, releases,
the `crux` binaries and the `ghcr.io/hivecommons/crux` image all happen
there. Hive is one consumer of that module.

This page keeps its old filename (`crux-publish.md`) so existing links still
land here.

## How hive consumes Crux

- `src/go.mod` requires `github.com/hivecommons/crux` as an ordinary
  dependency. There is no `replace` directive and no `src/go.work`; `src/` is
  a single module and `./...` covers all of it.
- Hive currently pins commit
  [`edfacc0cc351`](https://github.com/hivecommons/crux/commit/edfacc0cc351f50a62d753f4a6306062d56b6b4a)
  of `hivecommons/crux` (pseudo-version
  `v0.4.1-0.20261210150546-edfacc0cc351`). The `v0.4.0` tag predates packages
  hive now uses (`egressmark`, `prosefilter`, `claude/claudetest`); the pin
  moves to the next tagged release once that tag carries them.
- `src/cmd/crux`, hive's host binary for Crux, stays in this repository and
  builds from the root module.
- Docs in this repository cite Crux source as links into `hivecommons/crux`,
  for example
  [crux/agent/manager.go](https://github.com/hivecommons/crux/blob/main/agent/manager.go).

## Bumping Crux in hive

One PR in hive per bump:

```sh
cd src
go get github.com/hivecommons/crux@vX.Y.Z
go mod tidy
```

Commit `src/go.mod` and `src/go.sum` together, add a
`changelog.d/<category>-<slug>.md` fragment at the repository root that names
the new version and what it brings to hive, and let CI decide. If the new
version changes an API hive calls, the code changes go in the same PR.

## Where to file Crux issues and PRs

- A bug or feature request in the runtime itself (agent manager, inference,
  sandbox, egress proxy, tool approval, `crux serve`, the `crux` CLI): open
  an issue or PR in [hivecommons/crux](https://github.com/hivecommons/crux).
- A problem in how hive wires Crux in (`src/cmd/crux`, the hive host, config,
  the version hive pins): open it here in hivecommons/hive.
- When a hive fix needs a Crux change first, land the Crux PR, wait for a
  release, then bump hive as above and reference the Crux PR in the hive PR.

## History

Until 2026-12-07 Crux was the nested module `github.com/hivecommons/hive/crux`
at `src/crux`, joined to the root module by `src/go.work`. Hive was the source
of truth, and `.github/workflows/crux-sync.yml` ran
`src/scripts/crux-publish.sh` to copy `src/crux` into `hivecommons/crux` with
the module path rewritten; Go changes made directly in `hivecommons/crux` were
refused. `v0.4.0` was cut from hive v6's frozen `src/crux`, and from then on
the code is developed in `hivecommons/crux` and the publish pipeline is
retired (hivecommons/hive#17004). Earlier releases (`v0.1.0` onward) were
published by that sync.
