---
title: Every package above the shape floor is pinned by one repo-wide admission ratchet
type: gotcha
layer: project
state: approved
tags: [repo:hivecommons/hive, architecture, testing, ci]
source: hivecommons/hive#29366 (architect finding, 2027-01-01)
scope:
  paths: [src/cmd/**, src/pkg/**, src/internal/**]
  labels: []
  lanes: []
---

`src/internal/testutil/package_shape_ratchet_test.go` walks every package of the root Go module and gates each one that has more than 50 non-test `.go` files in its root, or a type with more than 50 methods (pkg/hub's `HubServer`, pkg/config's `Config`, cmd/hive's `boot`, pkg/github/automerge's `Engine`, …). For a gated package it fails CI when `root-files`, `<Type>.methods` or `<Type>.fields` grows past the sum of the entry files in that package's own `testdata/shape_admission.d/`; shrinking always passes. There are no baseline constants: each package's first entry is `29366-baseline.txt`, and it is never edited.

Put new behaviour in a subpackage, reached through a small interface, rather than another root file or another method on the everything-type. An intentional bump adds one file, `src/<pkg>/testdata/shape_admission.d/<issue-or-pr>-<slug>.txt`: one line per count (`root-files +1`, `HubServer.methods +2`), then the reason. A package that newly crosses the floor fails with the exact baseline entry to add, so admitting its shape is a review-visible step instead of an accident. When a count drops, add an entry with a negative count so the ratchet only tightens. pkg/dashboard and pkg/github keep their own `shape_admission_test.go` (different counts, same entry directory) and are skipped by the walker; the nested Crux module is out of scope.

Since hivecommons/hive#29576 the package-size ratchet (`src/scripts/check-go-package-size-ratchet.sh`, baseline `src/.go-package-size-ratchet.txt`) caps the five packages already over 200 non-test root files — `pkg/dashboard`, `pkg/github`, `cmd/hive`, `pkg/hub`, `pkg/config` — so for those five a `root-files +N` entry no longer admits growth: that count may only go down, and only an entry with a negative `root-files` count passes both gates. Method and field counts, and the root files of every package under the cap, keep the entry path above.
