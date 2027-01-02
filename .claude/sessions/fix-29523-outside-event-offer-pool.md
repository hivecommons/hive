# fix/29523-outside-event-offer-pool

Section 1 of hivecommons/hive#29523 (triage exclusion for outside-event blocks); section 5 was already shipped by merged PR #29531.

- The leak: a blocked verdict's relay parks the issue with the `blocked` label while it stays `stage/010-actionable` (the block parks the item, not the stage). The dashboard's contribute admission already skips `blocked` (default skip-label set), but the contributor MCP's own queues read only holds/needs-human/claimed/stage — so `list_tasks` kept offering and `claim_task` kept granting the item, one claim cycle per sweep (9 during the 2027-01-01 outage window).
- `contributorqueue.labelsOffer`/`offerable` now refuse the `blocked` label with a new `ErrBlocked` refusal (wired into `IsRefusal`, so the MCP renders it to the agent); `hivelitequeue.labelExclusion` returns `ExcludeBlocked` (needs-human still outranks it, it outranks claimed/stage), which also gates the spoke lease via `spokeOfferable`.
- The exclusion ends where the issue says it should: the hive's blocked sweep lifts `blocked` when the wait settles (outside-event recheck date, blocker closed, or a human), and the item returns to the pool then.
