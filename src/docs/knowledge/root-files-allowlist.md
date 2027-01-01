---
title: A new file at the repository root needs a .root-files-allowlist.txt line
type: gotcha
layer: project
state: approved
tags: [repo:hivecommons/hive, ci, governance, repo-root]
source: hivecommons/hive#29400
scope:
  paths: ['*', .root-files-allowlist.txt, .github/workflows/root-files-gate.yml, src/scripts/check-root-files.sh, .gitignore]
  labels: []
  lanes: []
---

A PR that adds a file directly at the repository root (dotfiles included) must add one line naming it in `.root-files-allowlist.txt`, or the `root-files-allowlist` check (`.github/workflows/root-files-gate.yml`, `src/scripts/check-root-files.sh`) fails CI naming the file. Deleting a root file takes its allowlist line too — a stale entry passes but prints the notice naming the line to remove.

The gate exists because local scratch (`.ci-log.txt`, `pr-body.txt`, `ci-watch.log`, `notes-docs.txt`, a stray binary, bytecode caches) kept being committed from dirty working trees, and every earlier guard covered only the filename of the day (#14543, #16771, #20017, #29400). Never silence it by deleting an allowlist entry you do not recognise — check `git log -- <file>` first; the entries are the recorded inventory of the root. Scratch shapes that keep recurring also belong in `.gitignore` (the `/pr-body.*`, `/*.log`, `/notes-*.txt` patterns), so a dirty `git add -A` cannot stage them in the first place.
