The "Let hive decide" delegate verb is now offered on every needs-human
row, including fork PRs and PRs with closed linked issues. Previously a
red CI head relabeled the delegate to "Ask author to fix CI" even on
rows where the question was not a merge decision (review parks, ready-
for-human-merge with a lane rule). The offerings invariant (Refs #24311,
#24406, #24389) now holds: any needs-human row in a repo with a decision
rule offers "Let hive decide"; the CI state is explained in the blocker,
not by replacing the verb. Rows that genuinely cannot delegate (owner-only
issues) carry a disabled verb with its reason.
