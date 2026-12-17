# open-PR guard listing retry (#24857)

Selfreport `github_fetch_transient` (scope: open pr guard transport drop): a
hive's open-PR guard hit `read: connection reset by peer` while listing open
PRs (`listOpenPRsForSupersessionSweep` via `openPRIndexFor`), logged
`open-PR guard: could not list open PRs, admitting the claim on ledger
evidence alone` 7× in 10 min, and failed open for a full failure-cache window
(60 s) per drop.

Fix: `listOpenPRsForGuard` (src/pkg/github/open_pr_links.go) retries the
listing twice with doubling backoff (250 ms base, shrunk in tests) when
`isRetryableGitHubError` matches — the same transient set the delegated-plan
retry and the GraphQL PR batch path already use. A quota refusal
(`RateLimitRetryDelay`) and a spent deadline are not retried; the retries
share the caller's 45 s listing budget. Fail-open, the failure cache, the
WARN wording and the `openPRGuardTransportDrop`/`open_pr_guard_listing_failed`
classification are unchanged — the retry just makes a single dropped
connection recover before any of that engages.

Tests: retry-until-success (guard finds the linked PR, no WARN), exhausted
retries still fail open, 429 not retried, plain 403 not retried; the two
existing fail-open tests now shrink the backoff and count the retried
attempts. Doc row `open_pr_guard_listing_failed` in src/docs/fleet-report.md
mentions the retry. Changelog: changelog.d/fixed-24857-open-pr-guard-listing-retry.md.
