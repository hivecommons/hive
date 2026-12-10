---
title: src/ is one Go module; Crux is the github.com/hivecommons/crux dependency
type: reference
layer: project
state: approved
tags: [repo:hivecommons/hive, go, crux, modules]
source: AGENTS.md (moved 2026-11-07, hivecommons/hive#17047; rewritten for hivecommons/hive#17004)
scope:
  paths: [src/**/*.go, src/go.mod, src/go.sum]
  labels: [area/core, area/scheduler]
  lanes: []
---

`src/` is a single Go module (`src/go.mod`). There is no `src/go.work` and no `src/crux/` any more: the Crux agent runtime (packages `crux`, `crux/agent`, `crux/inference`, …) is the ordinary dependency `github.com/hivecommons/crux`, required in `src/go.mod` with no `replace`. From `src/`, `./...` is everything hive builds and tests.

A change to Crux itself goes to [hivecommons/crux](https://github.com/hivecommons/crux) as its own PR. Hive picks it up with a version bump: `go get github.com/hivecommons/crux@vX.Y.Z && go mod tidy` in `src/`. `src/cmd/crux` (hive's host binary for Crux) stays in this repository. Background: `src/docs/crux-publish.md` and `src/docs/design/crux.md`.
