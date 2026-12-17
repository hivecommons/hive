---
title: hivecommons/forager — check every hivectl call against the real hivectl, not the PR's test stand-in
type: gotcha
layer: project
state: approved
tags: [repo:hivecommons/forager, hivectl, review, testing, forager]
source: https://github.com/hivecommons/hive/issues/24804
scope:
  paths: [crates/forager-core/src/hive/**, src-tauri/src/service/**, src-tauri/src/setup/**]
  labels: []
  lanes: []
---

Check each hivectl command, flag and JSON field against hivecommons/hive `src/pkg/hivectl/` or a released hivectl; a call it rejects, or a stand-in that answers otherwise, is a blocker.

hivectl's commands, flags and JSON output are defined in hivecommons/hive
under `src/pkg/hivectl/commands/` and `src/pkg/hivectl/`. Before approving a
Forager change that calls hivectl, check every command, flag and field it uses
against that source, or run a released hivectl binary (the release image ships
one at `/usr/local/share/hive/hivectl`) in an empty home directory.

- A test stand-in for hivectl must answer as hivectl does, including its
  errors and exit codes: `hivectl hives list -o json` with no profiles exits 1
  with "no hives configured yet", it does not print `[]`. A test that passes
  only because the stand-in answers differently is a blocker.
- hivectl prints the JSON object itself, with no `{"success", "data"}`
  envelope; `version -o json` starts `{"schema":"hive.version/v1",…}` and
  `capabilities -o json` has a top-level `features` list of dotted names such
  as `ai_login.claude`.
- Positional arguments and aliases matter: `relay status` requires the relay
  name, and `hive` is an alias of `hives`, so `hivectl hive capabilities <hive>`
  prints help instead of failing.
- Commands that Forager's `docs/hive-changes/*.md` propose but hivectl does
  not have yet may be coded against, but the PR must say they do not exist
  yet, and the code must fail safe without them.

Found on hivecommons/forager#59 and #68, whose reviews checked the calls only
against the PR's own stand-in.
