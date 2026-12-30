# scanner/fix-28282-scanner-review-turn-readonly (#28282)

Second half of #27876 on the lane worker: a `bin/scanner-worker.sh` turn on a
`review_queue` row (a reviewer-lane role run on the lane worker — the lending —
or a hand-pinned `HIVE_SCANNER_REST_SOURCES` naming the source) no longer runs
with the worker's GitHub write login. It gets the same read-only review-turn
environment a reviewer farm turn gets, from the same library
(`bin/lib/review-turn-env.sh`, from #28275, now on the base).
A review row gets its own prompt (`build_review_prompt`: the reviewer-queue
policy and the farm's `hive-review-verdict.sh` delivery rules), not the fix
contract, and a broker-start failure removes the turn's token copy.

Pieces:
- `REVIEW_SOURCE="review_queue"` beside the other lane-source constants.
- `bin/lib/review-turn-env.sh` sourced unconditionally (functions only).
- `run_agent <prompt> [source] [repo]`: a review turn starts the read-only
  broker (or uses `HIVE_REVIEW_TURN_TOKEN_FILE`), then execs the agent inside a
  subshell that ran `review_turn_env`, with `AGENT_TURN_UNSET` narrowed to keep
  `HIVE_REVIEWER_TOKEN_FILE` (review_turn_env just set it to the read-only
  token or the broker key). The turn's exports add the claim/presence metadata
  the farm gives its turns (`HIVE_WORKER_ROLE`, `HIVE_WORKER_INSTANCE`,
  `HIVE_WORKER_PRESENCE_TTL`, `HIVE_LANE_CLAIM_INSTANCE`) so a delivered
  verdict carries the claim and the hub can refuse a stale holder's late one.
  Broker and token copy end with the turn; cleanup_worker also stops a broker
  a killed worker left behind.
- The launch itself was factored into `launch_agent` (one command shared by
  the fix and review paths so they cannot drift); fix turns keep the exact
  `env -u` strip list they had.
- Broker mode refuses a review row (the scanner broker's allowlist is the
  scanner's write routes, not a reviewer's read-only ones) — dead code today
  (broker mode serves role scanner only, whose lane never offers review rows),
  kept as a fail-closed guard.
- `one_cycle`: a worker whose lane IS the reviewer lane (`.lane ==
  "review_queue"`) asks `scanner_review_turn_check` (the farm's
  `review_turn_check`, on the scanner token names) once per process, before
  anything is claimed; a failure exits 78 with the library's reason. The
  review prompt gets `review_turn_prompt_note`, the same note the farm's
  read-only turns append.
- Tests (bin/scanner-worker.test.sh §27): 27a runs a lent review turn against
  a dedicated stub hive with a real broker — the turn is told neither the
  worker's token nor its path (only the broker key), reads the repository
  under review through the broker (write refused), and delivers its verdict
  through the REAL hive-review-verdict.sh; the broker ends with the turn.
  27b: a fix row on the same worker keeps the login (no broker, no rewritten
  HIVE_URL). 27c: an unusable read-only token refuses the worker (78) before
  any claim.
- Docs: "Run a scanner worker" section in clanker-hive-agent-roles.md, the
  HIVE_REVIEW_TURN_TOKEN_FILE row in env-vars.md, the worker's own header,
  changelog.d/security-28282-scanner-review-turn-readonly.md.

Decisions taken by hive: the start-time refusal keys on the lane kind
(`.lane == review_queue`), not on REST_SOURCES admitting the source — a
confined scanner worker's default is `*` and its lane never offers review
rows, so keying on the source list would refuse scanner workers that can
never see a review row; the per-row guard in run_agent covers any other path
a review row could arrive by (fail closed per turn). An older hive that sends
no `.lane` skips the start check and keeps the per-turn refusal. Local test
runs were not attempted (AGENTS.md: CI is the verdict); bash -n and
shellcheck show no new findings.
