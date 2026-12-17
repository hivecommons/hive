### Fixed

- Delegated decisions that cannot be carried out (capability gaps, adoption
  disabled, workflows permission missing) now return a distinguishable "stuck"
  job status instead of silently appearing as "done". The job status endpoint
  and operator action ledger record the plain-language reason.

- Items with stuck delegated decisions due to hive capability gaps no longer
  count as "your turn" human work. They are reclassified as health items
  ("Hive cannot act: <reason>") so the aggregate your-turn count is honest.

- The `/api/status` your-turn aggregate is now invalidated immediately when a
  delegated decision completes, so the count reflects the decision on the next
  read instead of surviving a stale snapshot.