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

Before adding a field or method to `Server`, or a new non-test `.go` file directly in `src/pkg/dashboard/`, know that `shape_admission_test.go` in that package fails CI when any of the three counts grows past its checked-in baseline (fields on `Server`, methods with a `Server` receiver, non-test `.go` files in the package root). Shrinking always passes.

Place new dashboard features in a subpackage of `pkg/dashboard` (the `skin/` and `theme/` pattern, or a sibling like `pkg/dashchat`) and wire it into `Server` through a small interface or extractor type. An intentional bump must edit the `baseline*` constants in `shape_admission_test.go`, which makes the growth visible in review; when a count drops, lower the baseline in the same PR so the ratchet only tightens. This is the same admission-test posture as the ADR-0025 single-writer guard in `pkg/stageengine`.
