---
title: pkg/github shape is pinned by an admission test — new subsystems go in a subpackage
type: gotcha
layer: project
state: approved
tags: [repo:hivecommons/hive, github, architecture, testing, ci]
source: hivecommons/hive#29107 (architect finding, 2026-12-31)
scope:
  paths: [src/pkg/github/**, src/cmd/hive/github_client_config.go]
  labels: []
  lanes: []
---

Before adding a field or `Set*` method to `Client`, or a new non-test `.go` file directly in `src/pkg/github/`, know that the package's non-test root-file count is also capped outright by the package-size ratchet (hivecommons/hive#29576): growth past the package's baseline entry fails CI with no admission entry. `shape_admission_test.go` in that package fails CI when any of the three counts grows past its admitted baseline (fields on `Client`, `Set*` methods with a `Client` receiver, non-test `.go` files in the package root). Shrinking always passes.

Place new GitHub-facing subsystems in a subpackage of `pkg/github` (the `automerge/` and `requestwatch/` pattern) and wire them into `Client` through a small interface or options struct instead of another `Set*` method in `cmd/hive/github_client_config.go`. An intentional bump adds one file, `src/pkg/github/testdata/shape_admission.d/<issue-or-pr>-<slug>.txt`, which makes the growth visible in review: one line per count (`fields +1`, `set-methods +1`, `root-files +1`), then the reason. Never edit the `baseline*` constants: every growing PR used to, so they all conflicted with each other. When a count drops, add an entry with a negative count in the same PR so the ratchet only tightens. This is the same admission-test posture as `pkg/dashboard`'s shape ratchet and the ADR-0025 single-writer guard in `pkg/stageengine`. Since hivecommons/hive#29576 the package-size ratchet (`src/scripts/check-go-package-size-ratchet.sh`) caps `pkg/github`'s non-test root-file count outright: growth past the package's baseline entry in `src/.go-package-size-ratchet.txt` is no longer admissible — a `root-files +N` entry passes both gates only while the count stays at or under that entry; `fields` and `set-methods` entries are unchanged.
