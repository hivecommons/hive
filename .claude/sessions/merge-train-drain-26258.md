# hive/merge-train-drain-26258

Implementation of hivecommons/hive#26258 (merge trains must drain), rules 1-7 scoped to the refresh queue and the train's front step:

- `preparationOwnerFrontYield` (automerge_base_preparation.go): the preparation owner yields at once when its head changed to one the recorded refresh does not explain (compare-verified via preparationCompleted), and when not green on its current head within `auto_merge.merge_train.front_green_within` (per-head clock, `HeadSince` on the ticket). A yielded front re-queues as `NotReady`, keeps its FIFO place, blocks nobody, and returns when its lane re-admits it ready (flag cleared on verified re-admission; observation retains the ticket through pending CI).
- Rule 3: `mergeTrainAfterFrontMerge` refreshes only the incoming front (Siblings()[0]); dirty siblings keep their bounded rebase (conflict repair is the only way they ever merge — dropping it would trip mergeTrainConflictOutsider). Rule 6: per-base in-flight refresh ledger capped by `max_concurrent_refreshes` (default 1), entries clear on merge or with the front-green window. Rule 4: seat tenure re-ranks on `rerank_interval`.
- Rule 5: `behindOnlyByDisjointBaseDelta` in currentBaseGate behind the default-off `skip_disjoint_refresh`, bounded to 10 base commits, refused for build/dependency deltas and where GitHub requires up-to-date or the repo is strict-listed.
- New settings wired config → MergeTrainPolicy (cmd/hive/main.go, main_sweeps.go) with defaults 45m / 1h / 1 / off; config Validate rejects unparsable durations.
- Tests: automerge_merge_train_drain_test.go (measured case 1 owner + 18 waiters, front-green window, drain guarantee via trySweepSelfAuthoredPR, returns-when-ready, incoming-front-only refresh, refresh turn cap, seat rerank, disjoint-delta skip table); config tests for defaults + validation.

Gotchas found while tracing: the readiness-first pass (preparationMayPass) lets a disjoint ready successor overtake a pending-but-completed owner, so front-green tests must use overlapping files; the selection loop only selects the admitting PR, so a yield triggered by waiter N's gate fronts the first selectable waiter in FIFO order, not necessarily N.

go test is blocked in the pod, so CI is the check.
