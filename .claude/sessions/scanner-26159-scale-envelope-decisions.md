# Session: scanner/26159-scale-envelope-decisions

Branch: `scanner/26159-scale-envelope-decisions` (base `v6`) — hivecommons/hive#26159.

## What this PR does

Docs-only change to `src/docs/scale-envelope.md`, recording both decisions the
issue carries:

1. **Cap-tunability policy (decision 1): accepted** as proposed on the page —
   truncating / load-shedding caps are operator-tunable with a ceiling
   (`MaxKickListCap = 500` pattern); fail-closed caps stay hardcoded and
   narrowly scoped. The "inconsistency" section became "The cap-tunability
   policy (decided)", naming what acceptance commits (per-cap audit items land
   as their own PRs with a ceiling + changelog entry; no fail-closed cap
   becomes tunable under the policy). The lane-snapshot bounds from #26061
   (`clankerLaneSnapshotTTL` 5 s, `clankerLaneSnapshotMaxStale` 30 s) were
   added to the inventory table.
2. **Enumeration cost vs rate limits (decision 2): measured and published** in
   a new section. Board shape 368 open issues + 328 open PRs across the 16
   watched repos (counted via GitHub REST on 2026-12-22); 34 list requests per
   full enumeration pass; 4–12 passes/hour at the default cadence (≈140–410
   req/hour); budget 15,000 core REST req/hour (read from `GET /rate_limit` on
   a GitHub App token of the hive's class); enumeration ≈1–3% of budget. Lane
   snapshot builds bounded at 720/hour/role, with the grace-read term scaling
   on young-issue inflow flagged as the one to watch. "The envelope today"
   rows updated: the >300-PR region now carries the 2026-12-22 production
   evidence (#26060/#26061, #26024/#26028), the enumeration row points at the
   measurement.

Also updated the enumeration section for `forgestate.enabled` (the per-pass
listing disappears; reconcile is the only full list) and refreshed drifted
citations in the sections touched (fetchIssues/fetchPRs now at client.go:2675 /
3090 with the list loops in issue_dependencies.go / forgestate_reader.go).

## Notes for a rework

- The follow-on audit (making the hardcoded truncating/load-shedding caps
  tunable, each with a ceiling + changelog entry) is deliberately NOT in this
  PR: the issue scopes it as follow-on work, one PR per cap.
- The hosted hive's own token consumption could not be read (dashboard
  `/api/gh-rate-limits` needs an interactive session); the budget figure is
  the token-class budget measured via `GET /rate_limit`, stated as such.
- Citation-guard safe: all new `file:line` citations are on lines without
  anchor cue words; verified ranges against the tree at e150e9eaf.
