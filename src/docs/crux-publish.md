# Publishing Crux: the retired mirror of `src/crux`

> **Retired 2026-12-14 ([#23890](https://github.com/hivecommons/hive/issues/23890)).**
> [hivecommons/crux](https://github.com/hivecommons/crux) is now the source of
> truth for the Crux agent runtime. Crux development, review and releases
> happen there; see its `CONTRIBUTING.md`. Do not run the sync described
> below: it replaces the whole crux tree with this repository's `src/crux`,
> which has fallen behind, and would revert crux-side work.

This page records how the mirror worked before the cutover, because the
retired workflow and script still sit in this repository. The Go module at
`src/crux` (module `github.com/hivecommons/hive/crux`, RFC
[#13536](https://github.com/hivecommons/hive/issues/13536), tracker
[#14138](https://github.com/hivecommons/hive/issues/14138)) was developed here
and published to `hivecommons/crux` as a module-path-rewritten copy, so that
`go install github.com/hivecommons/crux/cmd/crux@latest`,
`brew install hivecommons/hive/crux` and `ghcr.io/hivecommons/crux` work
without a consumer pulling hive.

## What exists today

| Piece | Where | State |
|---|---|---|
| `.github/workflows/crux-sync.yml` | hive | Retired. `workflow_dispatch` only, kept so the emergency path stays auditable. It carries its own RETIRED banner. Do not re-enable automatic triggers. |
| `src/scripts/crux-publish.sh` | hive | Destructive against a live crux checkout: step 2 deletes everything except the preserved scaffolding and replaces it with `src/crux`. Not part of any routine. |
| `src/crux` | hive | Stale in-tree copy. New Crux work goes to `hivecommons/crux`, and hive v7 pins `github.com/hivecommons/crux` at the tip of its `main`, by commit (bumped by the v7 sync). |
| `ci`, `dco`, `mutation`, `nightly`, `release`, `ai-credit-check`, `ci-rerun-request` | hivecommons/crux | Live there. The `sync-guard` workflow no longer exists, so Go pull requests are accepted in crux. |
| `v6-drift` | hivecommons/crux | Reports how far hive's `src/crux` has diverged from crux; its daily report is the place to see the gap. |
| `crux-drift-report` | hive | Live. The hive-side mirror of crux's `v6-drift`: `src/scripts/check-crux-drift.sh` measures the same delta daily (advisory, never a gate) and comments the bounded report on one standing hive-side tracking issue. |

## How the mirror worked (historical)

- The workflow ran `crux-publish.sh` on every push to `v6` touching
  `src/crux/**`, rewrote `github.com/hivecommons/hive/crux` to
  `github.com/hivecommons/crux`, wrote `.hive-sync` (hive sha, ref, date),
  proved the tree built with `GOWORK=off go build ./... && go vet ./...`, and
  committed it fast-forward on top of `hivecommons/crux` `main`.
- A `crux/vX.Y.Z` tag on hive pushed `vX.Y.Z` to the already-synced commit
  whose tree matched; tag runs never moved `main`.
- A plain copy was used instead of `git subtree split`, which walks the whole
  history, and yields commits whose imports do not compile before the rewrite.
- `.git`, `.github/`, `.goreleaser.yaml`, `Dockerfile`, `Dockerfile.goreleaser`,
  `.dockerignore`, `LICENSE`, `README.md`, `.gitignore`, `.golangci.yml` and
  `runbooks` were preserved in `hivecommons/crux`; everything else was replaced.
- Publishing was from the `v6` line only ([#21302](https://github.com/hivecommons/hive/issues/21302)).
- The push used `CRUX_SYNC_TOKEN`, falling back to `TOPUP_PUSH_TOKEN`.

## Releasing now

Tag `hivecommons/crux` directly. Its `release` workflow builds the signed
binaries and the multi-arch image. Then bump `Formula/crux.rb` in
`hivecommons/homebrew-hive`. Hive picks the release up by bumping its pinned
`github.com/hivecommons/crux` version.
