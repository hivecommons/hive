# Head-to-head evaluation mode (`eval` tasks)

The contribute pipeline's observational data can never fully separate model
quality from task mix, contributor setup and timing. The evaluation mode
(hivecommons/hive#22316) settles those questions directly: a hub
occasionally gives the SAME issue to two or more configurations in a
sandbox, without opening real PRs, and compares the results.

Everything in this mode is **opt-in and default off**:

- The **operator** enables it per hive (`hub.contribute_eval_enabled` in
  hive.yaml, or the Settings > Hub tab on the dashboard).
- The **contributor** opts their relay in (`HIVE_EVAL_OPT_IN=1`), with a
  daily cap (`HIVE_EVAL_MAX_PER_DAY`, default 3).
- The **LLM judge** is a further opt-in (`hub.eval_judge_model` /
  `HIVE_EVAL_JUDGE_MODEL` plus a positive `hub.eval_judge_max_per_day` /
  `HIVE_EVAL_JUDGE_MAX_PER_DAY` and an `HIVE_EVAL_JUDGE_ENDPOINT`).

## The `eval` task type

An operator enqueues issues as evaluation entries:

```sh
curl -X POST https://<hub>/api/contribute/eval/tasks \
  -H 'X-Hive-Role: owner' -H 'X-Hive-Owner-Role-Verified: true' \
  -H 'Content-Type: application/json' \
  -d '{"tasks":[{"issue":"owner/name#123","base_sha":"<sha>",
       "wanted_configurations":2}]}'
```

- `base_sha` pins the tree every configuration starts from, so the
  comparison is fair. Empty means the hub resolves one with read-only
  calls: for an issue closed by a commit, the commit's first parent (the
  tree the fix was written against); otherwise the default branch head.
- `wanted_configurations` is how many distinct run configurations the
  entry collects before it retires (default 2, the smallest head-to-head).
- `GET /api/contribute/eval/tasks` lists the queue.

The hub dispatches an eval task only when ALL of these hold:

1. `hub.contribute_eval_enabled` is on.
2. The relay declared `eval: {opt_in: true, max_per_day: N}` in its
   `auth_response` capabilities (see below).
3. The relay still has daily eval budget (the hub counts its own
   dispatches over a rolling 24-hour window; the relay counts locally too,
   and both must agree).
4. No real task was assignable to that relay - eval is offered only from
   the selection path that already found no real work, so eval never takes
   priority over production.

An offered eval travels as its own `eval_assign` frame, never a
`task_assign`: it carries the eval id (as both `task_id` and `eval_id`),
the repo, the number and the pinned `base_sha`, and nothing else. Eval
tasks never claim, label or comment on the GitHub issue, and no credential
is minted or delivered for them.

## The relay side

Contributors opt in per relay:

```sh
export HIVE_EVAL_OPT_IN=1
export HIVE_EVAL_MAX_PER_DAY=3   # default 3
```

Without `HIVE_EVAL_OPT_IN` the relay declines every eval assignment
(`task_declined`, reason `eval_not_opted_in`). The daily counter is
persisted beside the relay state and survives restarts.

An eval run uses the relay's normal backend and setup, but sandboxed. The
block is enforced in layers, because prompt instructions are not
enforcement:

1. **No credentials.** The agent environment gets no `GH_TOKEN`,
   `GITHUB_TOKEN`, `GH_ENTERPRISE_TOKEN` or `GITHUB_PAT` for the duration
   of the eval run.
2. **`gh` shim.** A shim placed first on the agent's PATH refuses
   `gh pr create|comment|review|merge`, `gh issue comment|create`, and any
   `gh api` call with a non-GET method (including `graphql`). Read-only gh
   subcommands pass through to the real binary.
3. **Push blocks.** The eval worktree's push URL is set to an invalid URL
   and a `pre-push` hook exits non-zero, so `git push` fails twice over.
4. **No PR reporting.** The relay never sends `pr_url` for an eval task. If
   the agent output contains a PR URL anyway, the eval is reported failed
   with `failure_reason: eval_policy_violation` and `eval_violation: true`.

On finish, the relay runs the repo's test command on the patched tree
(`HIVE_EVAL_TEST_CMD` overrides the auto-detection), then sends an
`eval_result` frame:

```json
{
  "type": "eval_result",
  "task_id": "ev-1a2b3c4d5e6f7f8e",
  "eval_id": "ev-1a2b3c4d5e6f7f8e",
  "base_sha": "<pinned sha>",
  "result": "completed",
  "diff": "<bounded, token-redacted diff>",
  "tests": {"command": "npm test", "passed": 12, "failed": 0, "exit_code": 0},
  "duration_s": 431.2,
  "usage": {"executor": {"input_tokens": 120000, "output_tokens": 8000}}
}
```

`usage` is optional (it follows the per-role usage shape of #22315's relay
usage child; set `HIVE_EVAL_USAGE_JSON` to report it) and is always logged
locally so the contributor can see what evaluation costs them.

## Storage and scoring

Results are stored ONLY in a separate append-only log
(`eval-runs.jsonl` beside the task-run log). Eval rows never write
`TaskRunRecord`, never appear in run stats, and never enter the production
effective-models score. This separation is the family's central safety
property.

Scoring (`GET /api/contribute/eval-results`, authenticated viewers):

- `tests_passed`: from the relay-reported test run on the patched tree. A
  missing test report makes a pairwise comparison a TIE on this criterion,
  never a loss.
- `fix_similarity` (only when the entry has a merged fix): the mean of the
  changed-FILE Jaccard and the changed-LINE overlap between the eval diff
  and the merged fix's diff. The eval queue does not carry an enqueue-time
  fix snapshot yet, so scoring today is tests-only; the similarity rule
  applies as soon as the queue grows one.
- Pairwise outcome per entry, for each pair of configurations that ran it:
  tests first, then similarity; a similarity difference below 0.05 is a
  tie.

## Ratings and the head-to-head table

`GET /api/contribute/eval/ratings` and `GET /api/contribute/eval-head-to-head`
serve the same rows (one aggregation path, so the Operations page and the
dashboard governor panel cannot drift): per model x effort x run
configuration, the Bradley-Terry rating (MM iteration, ties as half wins,
normalized to a mean of 100), the 95% bootstrap interval (200 resamples
over eval entries, fixed seed), win/tie/loss counts, eval counts and pair
counts. Configurations with fewer than 5 compared pairs are listed but
unrated. Every response carries `source: "eval"`.

Both boxes that show this table — the Operations page card and the governor
panel tile — are hidden, and neither requests its results, while
`hub.contribute_eval_enabled` is off: with evaluation mode off no eval task
is ever handed out, so the table could only be empty. Recorded results are
kept and show again when the switch is turned back on; the Settings > Hub
switch stays visible either way.

## The optional LLM judge

`POST /api/contribute/eval-judge` (owner only) runs blinded pairwise
comparisons: both diffs, shuffled and labelled A/B with no model or
contributor names, plus the issue the entry names, sent to the hub's own
configured judge model. Judge outcomes are stored separately
(`eval-judge.jsonl`), displayed as their own "judge score" column in the
head-to-head table, and never merged into the automated win/tie/loss counts
or the Bradley-Terry rating. The judge runs only on the hub's configured
model, never a contributor's account, and makes no calls at all unless the
model, a positive daily cap and an endpoint are configured.
