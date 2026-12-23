---
title: src/crux is frozen on v6 — make Crux changes in hivecommons/crux
type: decision
layer: project
state: approved
tags: [repo:hivecommons/hive, crux, governance, contributing]
source: hivecommons/crux#255 (option B, decided 2026-12-23)
scope:
  paths: [src/crux/**, .github/workflows/crux-port-reminder.yml, src/docs/crux-publish.md]
  labels: []
  lanes: []
---

`src/crux` on v6 is frozen: do not change it in a v6 pull request. Crux is developed in the hivecommons/crux repository (module `github.com/hivecommons/crux`); open the change there against `main` and rework the v6 PR so it no longer touches `src/crux/**`. The rewrite is the one the retired mirror applied: path `src/crux/<path>` maps to the crux repository root, import `github.com/hivecommons/hive/crux` becomes `github.com/hivecommons/crux` (see `src/scripts/crux-publish.sh`).

Back-ports into v6's `src/crux` happen only by recorded exception, logged in hivecommons/crux's CONTRIBUTING.md ("Recorded back-port exceptions"); a back-port PR names its exception entry. hive v7 consumes the external module directly, so a change landed in crux reaches v7 through the pin bump — there is no port step left to run.

Decided on hivecommons/crux#255 (option B) on 2026-12-23. The advisory reminder on `.github/workflows/crux-port-reminder.yml` fires on v6 PRs that touch `src/crux`. The frozen copy is not deleted: v6 still builds, tests and ships `./crux/...` from this tree until the release line moves to the external module (the option A follow-up #255 names).
