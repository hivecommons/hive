# stage/040 recomputed from currently-open PRs (#25910)

Symptom (quorum-companion#153/#160/#185): issues sat at
`stage/040-covered-by-pr` with every covering PR merged, rendering as
"PR in progress" / "held back · several prs merged" indefinitely. 040 means
"an open PR covers this issue", but nothing recomputed it when the cover
closed: the cover facts the sweep derives from (the enumeration's claim
context, `withLedgerCover`'s ledger claim) are the claim ledger's word that
the PR is open, and the ledger can lag the forge indefinitely (a verdict
claim is only reconciled by the claim scan, which lists the repos it lists;
a merge between scans — or in a repo the scan never covers — stays "open"
in the ledger forever).

Fix (`src/pkg/github/issue_stage_cover_recompute.go`, wired into
`SyncIssueStageLabelsWith` after `withLedgerCover`): every 040 derivation is
recomputed from the PRs that are open NOW before the label is written or
kept —

- the issue's own repository's open-PR listing, indexed reference-inclusive
  (`openPRLinkIndex.byIssueAny`, new beside the guard's closing-only
  `byIssue`, same cached listing, so the steady state costs one listing per
  repo per sweep);
- a fresh read of the covering PR itself — cross-repo covers always, a
  same-repo one as the confirming read before the cover is called stale
  (a cached listing can never restage a PR that just opened);
- a cover that cannot be read fails closed: the stage stands, retried next
  pass.

When the last open covering PR closed or merged, the stale cover is
stripped from the row and it re-derives its stage from its own state
(010-actionable, 045 where a person owns the next move) — never closed.
Running on every 040 derivation (not only rows already wearing the label)
is what keeps the restage settled: a stale ledger claim re-derives 040 next
pass and only the per-pass recompute keeps the label at the restaged stage
instead of flapping 040 ↔ 010.

Safety conditions: `hive/keep-open` is exempt from the recompute and also
PINS a 040-wearing row at 040 when the derivation moved on (a hold/005 and
the stageless terminal states outrank the pin); held rows, the tracker
remainder rest (#22571), umbrella/tracker/spek-umbrella signals are exempt;
the whole sweep already sits behind `governor.labels.stage` (per-hive).
New `IssueStageResult.StaleCoversRestaged` counter counts restages.

Tests (`issue_stage_cover_recompute_test.go`): all-merged → restaged to 010,
nothing closed or commented; the restage settles (no flap, no second write);
one open cover (closing or `Refs`) beside merged ones stays 040; unreadable
answers keep 040; keep-open stays put both under a live claim and with the
claim gone; cross-repo merged cover restaged; exemption + pin tables. The
issueStageServer fake gained `pullTruth` (per-PR state overrides for
`GET /pulls/N` and cross-repo PR reads). Existing covered-row sweep tests
keep passing unchanged: their named covering PRs read open in the
confirming read.

Changelog: changelog.d/fixed-25910-stage-040-recompute.md.
