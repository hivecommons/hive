---
title: Fixing src/docs file:line citation drift
type: pattern
layer: project
state: approved
tags: [repo:hivecommons/hive, docs, citations, ci]
source: AGENTS.md (moved 2026-11-07, hivecommons/hive#17047)
scope:
  paths: [src/docs/**, src/pkg/hub/**, src/pkg/dashboard/**, src/scripts/check-docs-citations.py, src/scripts/check-api-reference-citations.sh]
  labels: [kind/documentation, documentation]
  lanes: []
---

Do not hand-edit `src/docs` file:line citations (including `src/docs/api-reference.md` and `src/docs/api-reference/*.md`).

When CI's citation guard reports drift, run `python3 src/scripts/check-docs-citations.py --fix` first. The API reference pages cite files without line numbers, so `check-api-reference-citations.sh` has nothing to re-anchor: fix a DRIFT, LINENO or LONGROW report by hand. It re-anchors other `.go` citations by their backticked Go declaration anchor. When a citation has a single anchor with no top-level declaration, it also places a struct field that exactly one line declares, or a qualified name or call such as `r.fleet.Restart(ctx, name)` that exactly one line contains outside a comment. It also places a bare name that exactly one line calls outside a comment, or — when several lines call it — the only call within ten lines of the cited range, which is what re-anchors call-site citations against a pinned external module's port drift (#28430). Fall back to a manual edit only for citations it still reports as `DRIFT` / `UNRESOLVED`, and run it only when CI tells you citations drifted.

The required `changelog-fragment-guard` check runs the guard (non-fix) when a PR edits a hub or dashboard `server.go` or their `static/` pages, so the PR that causes drift goes red.
