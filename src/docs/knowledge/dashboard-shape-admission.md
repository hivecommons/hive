---
title: pkg/dashboard shape is pinned by an admission test — new features go in a subpackage
type: gotcha
layer: project
state: approved
tags: [repo:hivecommons/hive, dashboard, architecture, testing, ci]
source: hivecommons/hive#28368 (architect finding, 2026-12-29)
scope:
  paths: [src/pkg/dashboard/**]
  labels: []
  lanes: []
---

Before adding a field or method to `Server`, or a new non-test `.go` file directly in `src/pkg/dashboard/`, know that the package's non-test root-file count is also capped outright by the package-size ratchet (hivecommons/hive#29576): growth past the package's baseline entry fails CI with no admission entry. `shape_admission_test.go` in that package fails CI when any of the three counts grows past its admitted baseline (fields on `Server`, methods with a `Server` receiver, non-test `.go` files in the package root). Shrinking always passes.

Place new dashboard features in a subpackage of `pkg/dashboard` (the `skin/` and `theme/` pattern, or a sibling like `pkg/dashchat`) and wire it into `Server` through a small interface or extractor type. An intentional bump adds one file, `src/pkg/dashboard/testdata/shape_admission.d/<issue-or-pr>-<slug>.txt`, which makes the growth visible in review: one line per count (`fields +1`, `methods +1`, `root-files +1`), then the reason. Never edit the `baseline*` constants: every growing PR used to, so they all conflicted with each other. When a count drops, add an entry with a negative count in the same PR so the ratchet only tightens. This is the same admission-test posture as the ADR-0025 single-writer guard in `pkg/stageengine`. Since hivecommons/hive#29576 the package-size ratchet (`src/scripts/check-go-package-size-ratchet.sh`) caps `pkg/dashboard`'s non-test root-file count outright: growth past the package's baseline entry in `src/.go-package-size-ratchet.txt` is no longer admissible — a `root-files +N` entry passes both gates only while the count stays at or under that entry; `fields` and `methods` entries are unchanged.
