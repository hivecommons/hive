# Fixed: Stale "needs human" rows in Activity Monitor

The Activity Monitor (GET /api/stage-tracker) and its "Needs human" chip
could list pull requests and issues that were already closed or merged on
GitHub. The tracker built its rows from the enumeration snapshot without
re-checking each item's `State` field, so a PR merged between enumeration
cycles still appeared as actionable work — the chip count was inflated and
the decision endpoint refused the item with `"outcome":"failed","detail":"... is not open"`.

Now `addPR` in `stage_tracker_build.go` filters out any PR whose
`github.PullRequest.State` is `"closed"` (covering both merged and
closed-unmerged PRs) before it becomes a tracker row. Issues were already
filtered by `addIssue`. The RecentlyMerged and RecentlyClosed side lists
still capture these items for the "merged" / "closed" toasts, so history
is not hidden — only the human-facing work set is cleaned.

Tests: `TestStaleClosedAndMergedItemsExcludedFromTracker` asserts that a
merged PR, a closed-unmerged PR, and a closed issue are absent from the
tracker's items, needs-human count, and open totals, while open items
remain.
