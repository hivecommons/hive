---
title: Two hot docs pages keep one sentence per source line
type: pattern
layer: project
state: approved
tags: [repo:hivecommons/hive, docs, merge-conflicts, ci]
source: hivecommons/hive#28177
scope:
  paths: [src/docs/dashboard-sections/activity-monitor.md, src/docs/dashboard-copy-inventory.md, .github/scripts/docs-line-breaks.py]
  labels: []
  lanes: []
---

`src/docs/dashboard-sections/activity-monitor.md` and `src/docs/dashboard-copy-inventory.md` are edited by many pull requests at once. Write one sentence per line there: git merges by line, so a paragraph on one line makes edits of different sentences conflict.

When a merge stops on one of them, run `python3 .github/scripts/docs-line-breaks.py --merge` from the repository root before resolving by hand. It breaks the lines of all three versions, merges them again and stages each page that merges cleanly. `--fix` breaks lines the docs check reports.

In the copy inventory, use component headings and put each emphasized label on its own source line.
Keep standalone label lists in alphabetical order so additions at different points can merge independently.
The line-breaks guard reserves tables in this inventory for the word-count summaries.
