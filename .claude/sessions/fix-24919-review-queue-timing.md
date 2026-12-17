# fix/review-queue-timestamps (#24919)

Expose start-of-review timestamps and provider-headroom throttle intervals on `GET /api/review/queue`, per PR head SHA, so Buzzsaw stops estimating review start from the first hive review comment (`estimate` label).

## What changed

- `pkg/review/dispatch.go`: `DispatchState` gains `Throttles []ReviewThrottleRecord` (`review_throttles` in the durable state file). `reconcileThrottles` folds each cycle's `SpareCIPendingHeld` into per-head intervals — a head held again extends its open interval, a head no longer held closes it at the last cycle it stood — called from `PlanDispatch` beside `reconcileWaits`, pruned by `pruneState` like every other per-head record. Only the provider guard reasons record (`provider-headroom`, `provider-budget`); `review.spare_ci_pending` is owner policy, not headroom, and does not. Closed intervals are capped at 64 per head.
- `pkg/github/review_queue.go`: `ReviewQueueEntry` gains `review_requested_at` (earliest dispatch recorded for the head: pending rows, recent rows, and the verdict artifact's `report_receipts`, which outlive `RecentDispatchTTL`), `perspectives[]` `{name, started_at, done_at}` (pending rows have no `done_at`; a re-dispatched perspective spans first dispatch to last settlement), and `throttled_intervals[]` `{start, end, reason}` (the open hold leaves `end` absent).
- `src/docs/api-reference.md` + `agents-and-controls.md`: the `/api/review/queue` row documents the fields.

## Notes for review

- Per-head provider-headroom withholding exists only on the CI-pending-spare path (`spareCIPendingGuard`); when the floor is down for other bands the planner still spends the reviewers it has, so those heads carry no throttle intervals. That is the complete per-head signal the planner produces today.
- The reconcile runs at the end of `PlanDispatch`, so an open interval stays open while review fan-out is off — the same freeze `Waits` already has.
- The dashboard handler needed no change: it already passes `Verdicts` and `Dispatch` into `BuildReviewQueue`, and `reviewQueueItem` embeds the entry, so the new JSON fields flow through.
