# fork-pr automation sweep listing retry (#29269)

Selfreport `github_fetch_transient` (scope: fork-pr sweep fetch timeout): a
hive's fork-pr automation sweep failed 31 times in 10 minutes because the
open-PR listing (`GET /repos/weavster-dev/weavster/pulls?per_page=100&state=open`)
timed out awaiting headers on every tick, and the listing had no retry — one
transient transport timeout failed the pass (`fork-pr automation sweep failed`,
`pkg/github/automerge/automerge_sweep_loop.go`).

Fix: `listOpenPullRequests` now retries each page through
`listPullRequestsPageWithRetry` (in `automerge_sweep_listing_retry.go`, split
out of `automerge_sweep_loop.go` for the go-file-size ratchet) — two extra
attempts with doubling backoff
(250 ms base, shrunk in tests) when `hgithub.IsRetryableError` matches,
mirroring the open-PR guard's listing retry (hivecommons/hive#24857). A quota
refusal (`hgithub.RateLimitRetryDelay`) is not retried (the client's pacing
already backs off until the reset), neither is a spent
`context.DeadlineExceeded` (the caller's budget is gone). All lanes sharing
the listing (fork-pr sweep, legacy sweep lanes, approve-unhold) get the
retry; the closed-PR history walk and native-queue reconciliation list
through their own call sites and are untouched. The WARN wording, the
failure semantics and the `forkSweepFetchTimeout` classification are
unchanged: the retry only makes a single transient drop recover before any
of that engages.

Tests (`automerge_sweep_loop_test.go`): retry-until-success (3 calls),
exhausted retries still fail (1+2 calls), 429 not retried (1 call), spent
deadline not retried (0 retry pauses), and an end-to-end
`SweepForkPRAutomation` that rides out one 502 on the listing. The two
existing "list error is returned" table tests shrink the backoff. Doc row
`github_fetch_transient` in `src/docs/fleet-report.md` and the
`forkSweepFetchTimeout` classifier comment mention the retry. Changelog:
`changelog.d/fixed-29269-fork-pr-sweep-listing-retry.md`.
