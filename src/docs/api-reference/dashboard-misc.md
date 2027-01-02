# Dashboard REST API reference — Dashboard miscellaneous

Part of the [Dashboard REST API reference](../api-reference.md); see that page for how auth levels and `pkg/<file>.go` source citations (file only, never a line number) are read and checked. Edit this file for routes in this area; run `src/scripts/check-api-reference-citations.sh` to check that each cited file registers its route. A description too long for a table row goes in a `### <METHOD> <path>` section below the table, one sentence per line, linked from the Purpose cell.


`GET /api/stage-tracker` adds independent PR `ci_activity`, `review_activity`
and `code_activity` observations, also copied to `linked_prs[]`. Each is
`{head, state, caption, detail?, actor?, source, observed_at?, since?, blocker?, url?, active?, checks_passed?, checks_total?, checks_failed?, checks_failing?, checks_pending?, checks_skipped?, checks_advisory?, checks_stuck?, stuck_since?, perspectives_done?, perspectives_total?, perspectives?, tide?}`.
These are display evidence, **not merge authorization**. An absent timestamp
means unknown freshness; a different head invalidates the observation.
`detail?` is the longer, plain-language sentence behind caption. `checks_failing?`
and `checks_pending?` are string lists of check names; `perspectives?` list
per-perspective verdicts on the head. `tide?` (on `ci_activity` only) is Prow's
Tide commit status on the head while it has not concluded success, as
`{state, conclusion?, description?, url?}`; it stays out of the check counts, and
the merge-gate row reads Tide's description and names a missing `lgtm` /
`approved` label from it ([#25635](https://github.com/hivecommons/hive/issues/25635)). `checks_stuck?` names the pending checks
that have been queued or in progress longer than `HIVE_TRACKER_CHECK_STUCK_AFTER`
(default `2h`) and `stuck_since?` is when the oldest of them started: such a
check is not running in any useful sense, and when every pending check is stuck
the caption reads `CI stuck · …` and `active` is false. A check of a confirmed
CI reporting stall (its Actions job finished while the check still reads
unfinished) joins `checks_stuck` at once, with no duration and without setting
`stuck_since` ([#29015](https://github.com/hivecommons/hive/issues/29015)): it is stuck however
long it has read pending, and the detail names the check and says who re-runs
its job.
`checks_skipped?` names the counted checks that finished as `skipped` or
`neutral` (a job left out by its own `if:` condition, such as a Pages deploy
that runs only on push): the merge gate does not block on them, so they count in
`checks_passed`, never in `checks_pending`, and are never called stuck.
`checks_advisory?` names the counted checks that finished red, cancelled or timed
out but never gate a merge (an advisory `continue-on-error` job such as the
mutation score, a report-only job, the browser suites). Where the base branch's
required checks are not known by name they count in `checks_passed`, never in
`checks_failed`: the head does not read red for them and no worker is sent to fix
them. On a base branch whose policy was read and requires no check by name, the
checks on the head are the whole of CI: `state` is `failing` (`CI red · …`) when
any other check is red, `passing` when all of them passed, `running` while one
still runs, and `unknown` only when no check was observed.

The response also carries `base_preparation[]`: the durable base-refresh FIFO per
repository and destination (`{repo, base_ref, observed_at, state, message?,
owner?, waiting[]}`, each ticket `{role, behind, since, head_sha, state, detail,
number, current_head?, pipeline?}` — ownership and backlog evidence, never merge
authorization). The field keeps its `base_preparation` name for compatibility;
the board renders it as one merge train — the front as *merge train · 1st of N ·
refreshing on the new base*, a waiting pull request as *merge train · k of n* —
never as a second queue with its own name.

Every row carries `simple`: `{stage, needs_decision, checking?, unread?, restored_from?, fact?, marker?, blocked?, why?,
approve?, send_back?, waits_for?, answer?, actions?, pr?, own?}`, its signals settled into one column name and one yes/no
decision (the Simple view draws only this). `checking` is true while
a fact the row relies on is past its age limit; `needs_decision` is then false and the row offers no decision buttons
([#27710](https://github.com/hivecommons/hive/issues/27710)). `unread` is true while the row is
as the previous process left it and this one has not read it again after a restart: the row
shows its stage alone and offers nothing. The response then carries top-level `restart`
`{at, unread}` (when this process restored the last listing, and how many rows it has not read
again), and the line above the table says the hive restarted and is reading the board again
([#27873](https://github.com/hivecommons/hive/issues/27873)). Both appear only when the saved
board has no row that is still current: otherwise the rows are served as they last were, and
the ones past a limit or not on the saved board carry `checking`
([#28006](https://github.com/hivecommons/hive/issues/28006)). `restored_from` is, on a row served as it last was, when the oldest fact it relies on was read; it goes when the row's own data arrives ([#28250](https://github.com/hivecommons/hive/issues/28250)). `own` is true on an issue riding `pr` when the
decision or the marker is the issue's own: its hold, or, when `pr` covers two or
more issues, its question or its blocker. `send_back` says the decision can be sent back with a note
(`decide:direction`). `waits_for` is the login of the one person the review's question names, for
three days after it was asked; the page asks that person and shows everybody else a grey
*Waiting for …*. It is absent on a row that carries an `answer`. `waiting_on_you` equals
`needs_decision`, except that an issue riding its pull request leaves the wait
to that pull request's row unless it is `own`. The top-level `consistency` is `{rows, resolved,
by_rule}`: how many rows not on hold carried contradicting signals, how many
contradictions, and the count per rule. Three rules cover facts that went out of
date, and each should be 0: `row-built-from-stale-fact`, `ask-on-stale-row` and
`closed-item-still-listed` (explained in the activity-monitor page). A PR row's `first_commit_at?` is when
its earliest commit was authored, once the stage pass has read its commits, and
`settings.view` is the default row view.

An open PR row, its `linked_prs[]` mirrors, the issue it is drawn under and every issue that is claimed or at *PR in progress* carry `work`: `{active, kind?,
login?, since?, idle?, last_push_at?, last_progress_at?, review?}`, whether somebody is
on the item now. `kind` is `hive`, `clanker` or `person`; `idle` is `nobody`, or
`no-push` when the named worker holds it without moving it. `review` is the same
answer for the *Review* column: `{active, kind?, login?, since?, idle?, finished?,
done?, total?, checks?, why?}`, whether somebody is reviewing the current head now.
Its `idle` is `no-reviewer` (with `login` when one was asked and has not started),
`red-check` (`checks` names them), `ci`, `person`, `decision` or `reviewed`;
`finished` with `done` of `total` says the review is complete, and `why` what it
still waits on.

A PR row whose review is complete and that is not in the merge queue carries
`merge_blocker`: `{kind, text, detail?}`, the one thing that holds it and what
clears it (kinds in the activity-monitor page); its `linked_prs[]` mirrors carry
the same. An issue row's `withheld` carries `pill`, the words the row draws;
it is omitted when the row already shows the reason.

Every open issue and PR row (and each `linked_prs[]` entry that mirrors a listed
PR) also carries `human_gate`: `{reasons, actions, ci?, answered?, answered_by?, answered_via?, waiting_on?}`.
`reasons` are the things a person is owed right now (`merge`, `review`, `decision`,
`sentinel`, `hold`; empty when nothing is); `actions` are the gate verbs that
would act on the row, in the one order every row draws them (`decide:queue-merge` or
`decide:merge-now`, `decide:approve`, `gate:confirm-sentinel`, `release`,
`gate:request-changes`, `decide:delegate`, `gate:decide`; no `decide:delegate`
while a sentinel alert is open, since it cannot clear one) — a verb absent from the list
has nothing to act on and is never drawn. `ci` is the head's check state the
verbs depend on — `green`, `red`, `inconclusive` (the checks reported no
verdict), `running`, or omitted when there is no evidence. A `red` or
`inconclusive` head offers no `decide:approve` and no merge (the row's
`decision_needed.options` drop them). Only a `red` head (a check actually
failing) relabels `decide:delegate` `Ask author to fix CI`: it posts one
instruction to make the named checks pass and nothing else. An `inconclusive`
head and a sentinel hold keep `Let hive decide`; on a `red` head a sentinel
hold's delegate option keeps the verb but its consequence still says CI is
red ([#24344](https://github.com/hivecommons/hive/issues/24344)). `answered` is true when the reviewer
asked for a person's sign-off on this head and the hive no longer parks the PR
on it, with `answered_by` the person who answered when one is known and
`answered_via` how: `review` (a GitHub Approve review on the head), `dashboard`
(a dashboard approval by `answered_by`) or `policy` (the owner-delegate policy;
no `answered_by`). Both are omitted when the row does not say. `waiting_on`
is `{kind, text, checks?}` on a PR with no reasons: what it actually waits on
(`conflict`, `author`, `fixing`, `checks-failing`, `checks-stuck`,
`checks-missing`, `ci-running`, `review-pending`, `merge-queue`). CI is classified against the resolved
required set when branch protection is known, otherwise against every check run
observed on the head (checks_total == 0 means no count could be made). Review
assignment comes from dispatch, current work additionally requires its actual
worker, and approval/findings require verified current-head review evidence.
Authors and claimants are not inferred reviewers.
`display_column` may be `30` (source repair or explicit owner/adoption wait)
or `50` (CI and re-review), without changing native stage identities, counts,
filters or routing. Consumers must not turn either display field into a gate.
The monitor renders CI and Review concurrently on one shared PR row; see
[Reading the tracks](../streaming-the-activity-monitor.md#reading-the-tracks).

Every open PR row (and each `linked_prs[]` entry) whose CURRENT head is still being
checked also carries `mid_flight`: `{kind, text, head?, park?}`, `kind` one of
`ci-running`, `review-in-progress`, `head-moved` (the CI / review on file belong to
an earlier head). While it is set the decision options that rest on the head
(`decide:delegate`, `decide:approve`, `decide:direction`) arrive in
`decision_needed.options` with `enabled: false` and the reason, the SPA draws
*Decide…*, *Approve as-is* and *Let hive decide* disabled, and
`POST …/decide-delegated` answers `no-effect` (rule `mid-flight`, nothing
written, `force` does not lift it); the preview, `POST …/decide-delegated/plan`,
gives the same answer. `park` is the plain reason the hive parked the
PR when a person was asked for a decision. The field is absent on a PR whose CI and
review are settled.

The response also carries `flow.control`, the Flow panel's block
([#28692](https://github.com/hivecommons/hive/issues/28692)): `enabled`
(false when the owner switched the advice off; `advice` is then absent),
`mode` (the switch as the owner set it: `off`, `advise` or `auto`; `auto`
applies the advice itself, plan step 3), `auto_held` (present when Auto is
set but held to Advise, because the lowest ACMM level in force on the
watched repositories is below 5: one sentence saying so), `auto_bounds`
(Auto's bounds in force, `governor.flow_balance.bounds` with the defaults
filled in: `producers`, `cadence_min_s`, `cadence_max_s` and
`wait_after_change_s`, and `reviewers`, whether Auto may move reviewer
capacity),
`say` (the sentence, with the record it is from; about a red base it is
two, naming the probable cause after the problem), `base_red` (what the
panel knows about the primary repository's red base branch beyond the
sentence, [#28743](https://github.com/hivecommons/hive/issues/28743):
`repo`, `checks` (the checks failing on the base), `since` (RFC3339, when
the oldest was first seen red), `suspect` and `suspect_url` (the likely
cause, `#123`, named as soon as the sweep has read it and left out where
the forge reports none), and `fix` (the fix under way: `issue` and
`issue_url` for an open `[shared-ci]` tracker, `pr` and `pr_url` for the
fix change; absent when none is, which is when the panel's **Start a fix**
button may show); the whole field is absent when the base is green),
`targets` and
`targets_in_force` (the owner's `governor.flow_balance` targets as set, and
with the defaults filled in), `by_producers`, `by_people` and `by_unknown`
(issues opened in the last hour, by who opened them), `stages` (the counts
behind the Working number), `not_moving` (what is finished or nearly
finished and does not move, by reason,
[#28745](https://github.com/hivecommons/hive/issues/28745)), `in_work`,
`open_series` (the open items sampled over the last day, oldest first),
`merged_recent` with `recent_minutes`, `merged_hour`, `merged_average` and
`average_since` (the merge counts, and the average since the owner's start
or the last 24 hours), `forge_budget` (what is left of the forge's requests
and when they reset; absent when the forge reports none,
[#28747](https://github.com/hivecommons/hive/issues/28747)), `advice` (the
plan the panel's one button applies, if any: its `state`, `line`, the
`changes` it would make, and the `id` the apply route wants — an id the
hive no longer stands behind is refused as stale), `changes` (the change
log, newest first: each applied plan with `who` asked, the `changes` as
made, `why`, and `undone` with `undone_by` once it was put back), `hours`
(the hourly summaries of the
last day, newest first, each entry with its `line` as written, the numbers
it came from and its `changes` — the cadence and flow-target changes saved
inside that hour, oldest first, each with its `line`, written where the
setting is saved,
[#28750](https://github.com/hivecommons/hive/issues/28750)), `your_turn`
(the rows that ask a person, longest waiting first) and `upgrade` — the
running build against
its target ([#28744](https://github.com/hivecommons/hive/issues/28744)):
`state` (one of `behind`, `up_to_date`, `unknown`, `paused`, `failed`, or
`upgrading` while a roll is under way), `commits_behind` and `fixes_behind`
(nil when not known: the panel says unknown, never up to date),
`last_upgrade_at` (RFC3339; empty when none is recorded) and `request`
(true when the panel's one **Request upgrade** button may show: the
sentence names no other problem, merged fixes are known to be undeployed,
and the last upgrade is longer ago than the minimum interval). See
[The Flow panel](../flow-panel.md).

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/audit` | Read-write role | Audit Log — `{"entries": [...]}` envelope, newest first, capped at 200; response shape and the serve-time `user_name` field in [audit-log.md](../audit-log.md#get-apiaudit) | `pkg/dashboard/api.go` |
| `GET` | `/api/watchdog/activity` | Read-write role | Watchdog activity readout for the Health tab (#7254): `watchdog-*` audit actions over `?days=` (default 30, clamped to 90) — total / taken / observed / `byAction`, a zero-filled per-day `daily` histogram, per-agent `agents` liveness, and the Observe → Heal `promotion` hint; see [agent-watchdog.md](../agent-watchdog.md#watchdog-activity-strip) | `pkg/dashboard/api.go` |
| `GET` | `/api/ioscan/classifier-outcomes` | Read-write role | Input classifier outcome counts for the Input Defense card (#20765): `ioscan_classifier` audit entries over `?hours=` (default 24, clamped to the audit log's 90 day retention; `400` for a non-positive value) as `total`, `scored` with `scoredByAction`, `skippedCallLimit` (`budget_exhausted`) with `skippedCallLimitWithheld`, `skippedDailyQuota` with `skippedDailyQuotaWithheld` (the skips withheld under fail-closed, from the entry's `fail_mode=closed`), `failed` with `failedClosed` and `failedByCause` (`timeout`, `http_<status>`, `invalid_reply`, `no_endpoint`, `pass_stopped`, `error`, or `unrecorded` for entries older than the `error=` field), and `other`; see [ioscan.md](../ioscan.md) | `pkg/dashboard/api_ioscan_classifier_outcomes.go` |
| `GET` | `/api/session-taint` | Owner only | Read-only view of the observe-only [session taint](../design/session-taint.md) store (#20799): `sessions` (agent and labels, each with `kind`, `origin` id, `source` and `first_seen`, most recently touched first), `recent` would-act decisions (oldest first), `would_act` counts per rule and the observer counters. No clear or release action. With `session_taint.enabled` off it answers `{"enabled":false,"status":"disabled",...}` with empty lists. Never carries credential, body or file content. Also `hivectl observe session-taint` | `pkg/dashboard/api_session_taint.go` |
| `GET` | `/api/ask/status` | Dashboard auth/session | Ask AI help status for the signed-in person (`enabled`, `text_version`, `disclosure`, `consented`, `docs_url`, `ai_label`); `404` unless `ask.enabled` is on and configured. See [Ask AI help](../ask-ai-help.md) | `pkg/dashboard/api.go` |
| `PUT` | `/api/ask/consent` | Dashboard auth/session | Confirm the Ask disclosure (`{text_version}`); `409` on an older text; `204` | `pkg/dashboard/api.go` |
| `DELETE` | `/api/ask/consent` | Dashboard auth/session | Withdraw Ask consent; `204` | `pkg/dashboard/api.go` |
| `POST` | `/api/ask` | Dashboard auth/session | Ask a docs-help question (`{question, section?, conversation?}`); always `200` with an `outcome`; direct mode calls Kapa.ai, hub mode the hub relay | `pkg/dashboard/api.go` |
| `GET` | `/ask-panel.js` | Dashboard auth/session | Ask AI help panel script, the shared component in `pkg/askai/web`; `404` while Ask is off | `pkg/dashboard/api.go` |
| `GET` | `/ask-panel.css` | Dashboard auth/session | Ask AI help panel stylesheet; `404` while Ask is off | `pkg/dashboard/api.go` |
| `GET` | `/ask` | Dashboard auth/session | Agent-first ask/canvas page; asks go to `POST /api/chat`, see [Agent-first GUI](../agent-first-gui.md) | `pkg/dashboard/api.go` |
| `POST` | `/api/presence` | Dashboard auth/session | Presence | `pkg/dashboard/api.go` |
| `POST` | `/api/upgrade/announce` | Owner role | Announce a pod roll before it happens ([#15788](https://github.com/hivecommons/hive/issues/15788)): body `{"target": "<sha|tag>", "source": "hub"|"operator", "reason": "..."}` (`version` is an alias of `target`; all fields optional). Marks `/api/status`/`/api/version` `upgradeProgress` as `state: pulling, phase: announced` with the target and publishes an SSE `upgrading` event so every open dashboard shows the upgrade animation; a SIGTERM afterwards (or with no announce at all) publishes `phase: restarting` from the same record. The hub sends the same announce through the heartbeat response (`upgrade_announce`) for hub-managed hives; an announce with no kill expires after 15 minutes. Returns `{ok, upgradeProgress}` | `pkg/dashboard/api.go` |
| `GET` | `/api/prompt-history` | Dashboard auth/session | Prompt History | `pkg/dashboard/api.go` |
| `POST` | `/api/self-upgrade` | Owner only | Self Upgrade | `pkg/dashboard/api.go` |
| `POST` | `/api/self-restart` | Owner only | Restart the hive on the image it already runs ([#21686](https://github.com/hivecommons/hive/issues/21686)). See [details](#post-apiself-restart). | `pkg/dashboard/deployment_restart.go` |
| `GET` | `/api/self-restart` | Owner only | Whether the dashboard can restart this hive, for the Version panel's **Restart hive** button: `{runtime, supported, reason, command, pending, result}`. `result` is the newest published host-bridge restart result (`{request, result, at}`) | `pkg/dashboard/deployment_restart.go` |
| `PUT` | `/api/upgrade-pause` | Owner only | Pause this hive's automatic upgrades for `{"minutes":N}` (1 to 10080); relayed to the hub with the spoke dashboard-token proof | `pkg/dashboard/api.go` |
| `DELETE` | `/api/upgrade-pause` | Owner only | End the pause; relayed the same way | `pkg/dashboard/api.go` |
| `GET` | `/api/backup/status` | Owner only | Backup Status — `available:false` with a reason when no encryption key is configured | `pkg/dashboard/api.go` |
| `POST` | `/api/backup` | Owner only | Backup Download — `412` when no encryption key is configured (never an unencrypted archive) | `pkg/dashboard/api.go` |
| `POST` | `/api/banner-dismissed` | Dashboard auth/session | `{id}`: a hub banner's dismissal is logged only. `hive-description`, the owner's "Describe this hive for contributors" banner, is kept under the caller's login in `/data/dashboard-dismissed-notices.json` and comes back as `description_reminder_dismissed` on `GET /api/onboarding/status`. 403 signed out or read-only, 500 when it cannot be stored | `pkg/dashboard/api.go` |
| `GET` | `/api/history` | Dashboard auth/session | History | `pkg/dashboard/api.go` |
| `GET` | `/api/timeline` | Dashboard auth/session | Timeline | `pkg/dashboard/api.go` |
| `GET` | `/api/lifecycle-timeline` | Dashboard auth/session | Issue→PR lifecycle journeys plus derived stage timeline. Each journey keeps the dense `stages` map and adds a backwards-compatible `details` object for expandable rows: chronological stages with durations, current-stage age, agent, classification attrs, issue/PR links, blocked reason, and kick/run identifiers when recorded. | `pkg/dashboard/api.go` |
| `GET` | `/api/pr-throughput` | Dashboard auth/session | Throughput: pull/merge requests and issues across tracked forges. Counts hive-created PRs/issues, hive/observed reviews, observed PR merges/closures, and issue closes over `?hours=N` (default 24, capped at audit retention; `hours=0` = all time from durable counters in `/data/pr-throughput-counters.json`) with optional exact case-insensitive `?repo=owner/name` and `?role=created\|reviewed\|merged` for the actor trend. The response keeps legacy `opened`/`merged`/`closed`, `merged_by_path`, `buckets`, velocity metrics, previous-window trends, top agents/repos/reasons, and `recorded_since`, and adds `by_actor` (`pr`/`issue` × `created`/`reviewed`/`merged`/`closed` × `hive`/`human`/`other`) plus `series` points (`t`, `hive`, `human`, `other`) for the selected role. | `pkg/dashboard/api.go` |
| `GET` | `/api/drill/funnel` | Dashboard auth/session | Native-outage verification drill funnel (#29504): the five numbers the 2027-01-01 outage audit measured over `?window=` (a Go duration, default `1h`, bounded 1m–24h) — claim lag (`kick_to_start`), claim→PR (`start_to_pr`) and PR→merge (`pr_to_merge`) as `{p50_h, p95_h, n}` from the lifecycle timeline, the review queue's priority-split depth, and the needs-decision park count off the memoised stage tracker. See [details](#get-apidrillfunnel) and the [drill runbook](../native-outage-drill.md). | `pkg/dashboard/api.go` |
| `GET` | `/api/work-flow` | Dashboard auth/session | Throughput's "Where the work went" chart: the issues opened in a window, sorted by source, by outcome and by the last stage reached. See [details](#get-apiwork-flow). | `pkg/dashboard/api_work_flow.go` |
| `GET` | `/api/work-flow/items` | Dashboard auth/session | The issues behind one band of that chart, newest first, at most 200 with the full `total`. The same query, plus `band` (`all`, `source:<key>`, `outcome:<key>`, `stage:<n>:waiting`, `stage:<n>:closed` or `stage:<n>:entered`) and an optional `source=<key>` that keeps one source's. | `pkg/dashboard/api_work_flow.go` |
| `GET` | `/api/ci-cost` | Dashboard auth/session | CI cost per repo (#22642, first slice). Requires `?repo=owner/name` See [details](#get-apici-cost). | `pkg/dashboard/api.go` |
| `GET` | `/api/buzzsaw/panel` | Dashboard auth/session | Buzzsaw CI panel (#24523): opt-in, read-only proxy over Buzzsaw's `serve` `GET /v1/panel`. Always `200`; `state` is `disabled` (`HIVE_BUZZSAW_URL` unset or invalid, no outbound call), `loading`, `ready` or `unreachable`, with `message`, `stale` (last refresh failed, last good `panel` kept), `fetched_at`, `refresh_seconds` and the pass-through `panel` document. One background refresh per `HIVE_BUZZSAW_REFRESH` interval (default 10 minutes), never in the request path. See [Buzzsaw CI panel](../buzzsaw-panel.md). | `pkg/dashboard/api.go` |
| `GET` | `/api/flow-charts` | Dashboard auth/session | The flow charts below "Where the work went" in Throughput, in one answer. Query `hours`, `from`, `to` and `repo` as for `/api/work-flow`. Each of `charts[]` has `columns`, `nodes` (a band: `id`, `column`, `label`, `tone`, `definition`) and `paths` (`nodes`, left to right, and a `value`). See [details](#get-apiflow-charts). | `pkg/dashboard/api_work_flow.go` |


| `GET` | `/api/convergence/soak` | Owner only | Convergence Soak Status | `pkg/dashboard/api.go` |
| `POST` | `/api/plan/from-issue` | Dashboard auth/session | Plan From Issue | `pkg/dashboard/api.go` |
| `GET` | `/api/plan/{epicID}` | Dashboard auth/session | Plan Tree | `pkg/dashboard/api.go` |
| `POST` | `/api/plan/{epicID}/approve` | Owner only | Plan Approve | `pkg/dashboard/api.go` |
| `POST` | `/api/plan/{epicID}/reject` | Owner only | Plan Reject | `pkg/dashboard/api.go` |
| `POST` | `/api/plan/{epicID}/child/{childID}` | Owner only | Plan Child Action | `pkg/dashboard/api.go` |
| `POST` | `/api/linear/agent/install` | Owner only | Linear Agent Install (OAuth start) | `pkg/dashboard/api_linear_agent.go` |
| `GET` | `/api/linear/agent/status` | Owner only | Linear Agent Status | `pkg/dashboard/api_linear_agent.go` |
| `POST` | `/api/linear/agent/disconnect` | Owner only | Linear Agent Disconnect | `pkg/dashboard/api_linear_agent.go` |
| `GET` | `/api/upstream-watch` | Owner only | Upstream-watch divergence: per watched fork the upstream followed, the watermark and last-run time, surfaced/ported/dismissed/skipped counts, and the recent upstream refs with their upstream URL, diff URL, fork issue number and state. Read-only — it reads the config and the watch state file, never GitHub. Also carries `interval`, `project_repos` and each repo's configured entry (`config`) for the editor, plus each repo's upstream-candidates list (`candidates`: open candidates, counts and recent checks; [#23142](https://github.com/hivecommons/hive/issues/23142)). | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/upstream-watch` | Owner only | Upstream Watch Config Update: edit `upstream_watch` from the Features tab. Body `{enabled?, interval?, repos?: {<repo>: {upstream?, sources?, branch?, pr_labels?, exclude_paths?, max_issues_per_run?, label?, start_from?, candidates?, candidates_since?} \| null}}` — absent keys are unchanged, `null` removes a repo, keys are stored as the bare repo name. Validated with the loader's rules before the config changes (400 on failure), then persisted and audited as `config_upstream_watch`. | `pkg/dashboard/api.go` |

| `GET` | `/api/hotspots` | Dashboard auth/session | Merge-hotspot advisor report (`?repo=owner/name` optional): files repeatedly touched by concurrent PRs over the last `governor.hotspot_window_days`, each with `prs` (distinct PRs), `pr_numbers`, `overlaps` (PR pairs open at the same time), `conflicts` (rebase conflicts blamed on the file), `lines`, `kind` (`code`/`doc`/`lock`/`generated`/`data`), `score`, `symbol_groups`, `recommendation` (`split-code`/`split-doc`/`split-source`/`report-only`/`none`), `reason`, `generated_from`, `source_files` (files under `generated_from`, when known), `issue_number`/`issue_url` of the modularize issue filed, `last_updated`; top-level `count`/`actionable`/`filed`. Derived from the merge train's own PR file lists and the rebase follow-through's conflict records — never lists PRs or files from GitHub. See [operator-reference.md § Merge-hotspot advisor](../operator-reference.md#merge-hotspot-advisor-governorhotspot_). | `pkg/dashboard/api.go` |
| `GET` | `/api/widget` | Dashboard auth/session | Widget | `pkg/dashboard/api.go` |
| `GET` | `/api/widget/skin` | Dashboard auth/session or widget token | Widget Skin: the resolved palette, fonts, feel metrics and panel list a desktop widget renders from (RFC #22969 S-51). With no `skin` parameter the response resolves the caller's effective selection in the dashboard's order (person, then `by_device.desktop`, then the hive selection, then the hive default), using the minting owner as the viewer for a widget token or Linux widget key; a pinned `<owner>/<slug>[@version]` freezes one. Every widget read response also carries the followed look's digest in `X-Hive-Skin-Digest`. `target` names the widget (`ubersicht`, `kde`, `gnome`); `panels` trims the panel list. Accepts the read-only widget token in `X-Hive-Widget-Token`, like `/api/widget/summary`. | `pkg/dashboard/api.go` |
| `GET` | `/api/widget/source/{name}` | Dashboard auth/session or widget token | Widget Source: one shipped Übersicht widget's current source plus its release digest, for the widget's own in-place update. Read-only and GET/HEAD only; `name` is a closed allowlist (`hive-status`, `activity`, `activity-detail`, `contributors`, `cost`, `customers`, `governor`), so an unknown name is a 404. The digest travels in `X-Hive-Widget-Version` and as the body's `hive-widget-version` marker; the serving build's time (unix seconds, from Go's embedded `vcs.time`, omitted when unknown) travels in `X-Hive-Widget-Built-At` and as the body's `WIDGET_BUILT_AT` line. The widget replaces itself only when the served build time is strictly newer than its recorded one, so an older hive cannot downgrade a newer install; it then carries its configuration block into the new source and atomically replaces its file. Accepts the read-only widget token in `X-Hive-Widget-Token`. | `pkg/dashboard/api.go` |
| `GET` | `/api/widget/export` | Owner only | Widget Export: a ready Übersicht widget source with this hive's origin, a freshly minted read-only widget token and the skin choice baked in (`skin=` pins, default follow; `panels=` trims; `per_panel=1` returns one widget per panel). Minting rotates the hive's single widget token. With `target=kde` or `target=gnome` it exports Linux desktop widgets instead: one named, individually revocable Linux widget key per selected widget (`widgets=`, `name=`; KDE also takes `opacity=` 40 to 100 in steps of 10, default 100, the card's default opacity; any other value is a 400), each with its package files and a single install command, or one widget's archive with `format=zip`; the macOS/iPhone token is not touched. | `pkg/dashboard/api.go` |
| `POST` | `/api/widget/export` | Owner only | Widget Export (POST): the same export and query parameters as the GET row, for the writes the dashboard's own export dialog makes — minting rotates the hive's single widget token, so the dialog asks first and sends a POST (#28844). | `pkg/dashboard/api.go` |
| `GET` | `/api/widget/keys` | Owner only | Linux Widget Keys: every named Linux widget key with its name, target, widget, creation and last-use time; never a key value. | `pkg/dashboard/api.go` |
| `DELETE` | `/api/widget/keys/{id}` | Owner only | Revoke one Linux widget key; every other Linux key and the macOS/iPhone widget token keep working. | `pkg/dashboard/api.go` |
| `GET` | `/api/pane/{agent}` | Dashboard auth/session | Pane | `pkg/dashboard/api.go` |
| `GET` | `/api/role` | Dashboard auth/session | Role | `pkg/dashboard/api.go` |
| `POST` | `/api/reset-restarts/{agent}` | Owner only | Reset Restarts | `pkg/dashboard/api.go` |
| `GET` | `/api/budget-ignore` | Dashboard auth/session | Budget Ignore Get | `pkg/dashboard/api.go` |
| `POST` | `/api/budget-ignore` | Owner only | Budget Ignore Set | `pkg/dashboard/api.go` |
| `GET` | `/api/summaries` | Dashboard auth/session | Summaries | `pkg/dashboard/api.go` |
| `GET` | `/api/news` | Dashboard auth/session | Newest Hive News edition that can be read, the list of every stored edition (newest first) and when the next one is due. `edition` is `null` before the first; `enabled: false` when `dashboard.news.enabled` is off. Reads stored files only. | `pkg/dashboard/hive_news.go` |
| `GET` | `/api/news/feed` | Dashboard auth/session | The Feed: one page of Hive News cards, newest first, across every stored edition, with what was merged or reported after the newest one on top. Query `limit` (default 12, at most 50) and `after` (the `next` value of the page before it; `400` for anything else). No `next` means the oldest card is on this page. `404` while `dashboard.news.enabled` is off. Reads the hive's own records only. | `pkg/dashboard/hive_news.go` |
| `GET` | `/api/news/search` | Dashboard auth/session | Search every stored Hive News edition. Query `q` is the words to find; optional `project` (a repository, `owner/name`) and `theme` (a theme key such as `fix`) narrow the results to stories of exactly that project and theme. Without a searchable word in `q` the results are empty, but `choices` is still filled: the projects and themes that occur in the stored editions, each as `value` (what to pass back) and `title`. Results are stories matching every query term across headline, summary, why-it-matters, item title, repository or number (`42` and `#42` both match item 42), newest edition first, at most 50 results; each result carries its edition date and story id so it opens the story in its edition. An edition that cannot be read is skipped, not searched. `404` while `dashboard.news.enabled` is off. | `pkg/dashboard/hive_news.go` |
| `GET` | `/api/news/{year}/{month}/{day}` | Dashboard auth/session | One day's edition. A stored edition never changes. Write the month and day with two digits (`/api/news/2026/01/05`): `/api/news/2026/1/5` answers `400`, as does a date that does not exist. `404` for a day without an edition or while `dashboard.news.enabled` is off. | `pkg/dashboard/hive_news.go` |
| `GET` | `/api/news/on-demand` | Dashboard auth/session | A Hive News edition for a window the reader picks: `hours=1..168`, or `from` and `to` as `YYYY-MM-DD` days in the hive's time zone. Marked `on_demand` and never stored. `record_short` is true when the window starts before the oldest merge on record (`record_since`). `404` while `dashboard.news.enabled` is off. | `pkg/dashboard/hive_news.go` |
| `GET` | `/api/news/{year}/{month}/{day}/image/{file}` | Dashboard auth/session | The hive's own copy of a picture from the work behind a story (hivecommons/hive#28915) or of an illustration made by an image model for a public story (hivecommons/hive#28916), served only when that day's edition lists it, with a type taken from its content. `404` otherwise. | `pkg/dashboard/hive_news.go` |
| `GET` | `/api/news/rfc` | Dashboard auth/session | Whether this reader may start an RFC from Hive News (`allowed`) and the managed, unpaused repositories it can be filed in (`repos`). Allowed for a signed-in owner or read-write user while `dashboard.sessions.publish` is on, the rule of a session publish; `allowed` is also false when every managed repository is paused, because `repos` is then empty. | `pkg/dashboard/hive_news_rfc.go` |
| `POST` | `/api/news/rfc/draft` | Owner or read-write; `dashboard.sessions.publish` on | Words an RFC draft from 1 to 20 stories and files nothing. Body `stories` (each `YYYY-MM-DD\|id`, or `start\|end\|made\|id` for an on-demand edition, where `made` is when that edition was made, so a request hours later still reads the window as the reader saw it) and an optional `repo`. A story from a private repository is left out and counted in `left_out`, unless `repo` is that repository or the code host says `repo` is private. `404` when a story is not in its edition any more, or Hive News is off. | `pkg/dashboard/hive_news_rfc.go` |
| `POST` | `/api/news/rfc` | Owner or read-write; `dashboard.sessions.publish` on | Files the RFC a person has read: `stories`, `repo`, `title` and `body`. Uses the publish step of a session on GitHub and the forge adapter elsewhere. `201` with `repo`, `number`, `url` and `existed` (an open issue with the same title was there, so nothing new was filed). `409` when the text names an item of a story that was left out, or the repository is paused. Audited as `hive_news_rfc`. | `pkg/dashboard/hive_news_rfc.go` |
| `GET` | `/api/stage-tracker` | Dashboard auth/session | Stage Tracker See [details](#get-apistage-tracker). | `pkg/dashboard/api.go` |
| `GET` | `/api/flow-worker-health` | Dashboard auth/session | One health line for workers and CI runners for the Flow panel's Details ([#28746](https://github.com/hivecommons/hive/issues/28746)): `line` ("Workers: 6 of 8 reviewers, 2 evicted for disk, 3 producers. CI queue: 12 waiting, oldest 14 min."), the `workers` roster counts, the `fleet_report` while a live autoscaler report covers the hive, the summed `ci_queue` from the published CI pressure signals (left out where the forge reports none), `waiting_without_workers`, and `limit` — the one sentence naming a stage whose work waits with no worker ("Review is the limit: 21 changes wait and no reviewer is running."), never a second one | `pkg/dashboard/api.go` |
| `GET` | `/api/producers/repo-weights` | Dashboard auth/session | How producers are spread over the repositories ([#28991](https://github.com/hivecommons/hive/issues/28991)): `state` (`off`, `learning` or `on`), `message`, `as_of`, `opened_window_minutes`, `issues_opened`, `settings` in force, and `repos[]`, highest share first, each with `state` (`measured`, `not_measured`, `paused`), `weight`, `share`, `held_back`, a one-line `reason`, `issues_opened` and `issues_opened_share` (what was really opened), `open_issues`, `workable_issues` (the ones agents can work on), and `inputs[]` with the source of every figure. `weight` and `share` are left out while learning. Makes no forge call | `pkg/dashboard/api.go` |
| `GET` | `/api/stage-tracker/flow` | Dashboard auth/session | The Flow card's numbers for `repo`, `workflow`, `for` (`end-user` or `internal`) and `author` (`hive` or `contributor`), each optional and combined ([#28911](https://github.com/hivecommons/hive/issues/28911)). See [details](#get-apistage-trackerflow). | `pkg/dashboard/api_work_flow.go` |
| `PUT` | `/api/stage-tracker/flow` | Dashboard auth/session | Save the caller's own choice (`repo`, `workflow`, `for`, `author`; empty is all) and answer as the `GET` does. The account comes from the request, never the body | `pkg/dashboard/api_work_flow.go` |
| `POST` | `/api/stage-tracker/flow/base-red/start-fix` | Owner only | The Flow card's **Start a fix** button for a red base branch ([#28743](https://github.com/hivecommons/hive/issues/28743)). See [details](#post-apistage-trackerflowbase-redstart-fix). | `pkg/dashboard/api_work_flow.go` |
| `GET` | `/api/merged-prs` | Dashboard auth/session | The merged ledger over a window, filtered See [details](#get-apimerged-prs). | `pkg/dashboard/merged_prs_api.go` |
| `GET` | `/api/matrix/lines` | Dashboard auth/session | Matrix Lines (deprecated name, see [Published-checkpoint regions](#published-checkpoint-regions)): serve bounded backlog of pushed lines behind dashboard.matrix with repo allowlist filtering. `max` counts only lines the repo allowlist admits, so a page is never emptied by filtered-out lines. A client paging with `max` should use the last returned line's `seq` as its next `since`, not the top-level `seq`, which is the source's latest sequence number and would skip lines still past the page. `more` is true only while another line the caller may see remains past the page; stop paging when it is false. | `pkg/dashboard/api.go` |
| `POST` | `/api/prs/{owner}/{repo}/{number}/queue-automerge` | Merger/owner role | Queue PRAuto Merge | `pkg/dashboard/api.go` |
| `GET` | `/api/inference/models/{backend}` | Dashboard auth/session | Inference Models | `pkg/dashboard/api.go` |
| `GET` | `/api/hive-id` | Dashboard auth/session | Hive IDGet | `pkg/dashboard/api.go` |
| `PUT` | `/api/hive-id` | Owner only | Hive IDSet | `pkg/dashboard/api.go` |
| `POST` | `/api/chat` | Dashboard auth/session | Chat | `pkg/dashboard/api.go` |
| `GET` | `/api/auth/token` | Public | Auth Token | `pkg/dashboard/api.go` |
| `POST` | `/api/auth/github-link/revoke` | Owner | Revoke GitHub Login Link (owner revokes an identity's hub-proven link; a body naming a login is refused, #19992) | `pkg/dashboard/api.go` |
| `GET` | `/api/v1/` | GitHub token | Contributor v1 API dispatcher | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/v1/` | GitHub token | Contributor v1 API dispatcher | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/docs` | Dashboard auth/session | APIDocs | `pkg/dashboard/api_contribute.go` |
| `GET` | `/leaderboard` | Public | Leaderboard Page | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/leaderboard` | Public | Leaderboard API | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/leaderboard/teams` | Public | Team Leaderboards | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/leaderboard/style` | Public | Leaderboard Style | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/leaderboard/battle-log` | Public | Scrubbed public Battle Log activity feed for leaderboard widgets. | `pkg/dashboard/battle_log.go` |
| `GET` | `/api/leaderboard/hive-of-week` | Public | Featured weekly project metadata, configured render URLs (empty when none), gource source URL, and embed snippets. | `pkg/dashboard/battle_log.go` |
| `GET` | `/api/leaderboard/gource-log` | Public | Gource custom log source for a project/week, derived from public hive event data. | `pkg/dashboard/battle_log.go` |
| `POST` | `/api/leaderboard/hive-of-week/archive` | Owner only | Archive the selected project's weekly gource source log into knowledge; stores source only, never rendered video. | `pkg/dashboard/battle_log.go` |
| `GET` | `/api/leaderboard/contributor/{username}` | Public | Contributor Profile | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/hives` | Dashboard auth/session | Hives List | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/hives/register` | Dashboard auth/session | Hives Register | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/hives/{id}/heartbeat` | Dashboard auth/session | Hives Heartbeat | `pkg/dashboard/api_contribute.go` |
| `DELETE` | `/api/hives/{id}` | Owner only | Hives Delete | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/hives/onboard` | Dashboard auth/session | Hives Onboard | `pkg/dashboard/api_contribute.go` |
| `GET` | `/sso` | Public | SSO | `pkg/dashboard/server.go` |

### Activity observation provenance

The CI snapshot retains real check/node IDs, head, App ID and transition times.
Its `required_checks` entries retain forge policy's context/App binding:
with `app_known: true`, `app_id: null` or `-1` is an observed any-App rule, not
permission to replace a pinned producer. `required_source` distinguishes actual protection/branch/rules
reads from config fallback; failed actual policy reads do not make the activity
track's `required_known` true. Context-name-only fallback cannot establish an
App binding and remains unknown, rather than treating missing detail as an
explicit any-App rule. Unordered or producer-unknown duplicates remain
ambiguous, never synthetic positional IDs.

For REST check-run snapshots, an absent required name also checks the actual
head's legacy commit statuses before claiming it is missing. Explicit any-App
rules collect statuses even when a check run exists: a check cannot hide a
same-name failing/pending status, or turn a failed status read green.
`statuses_known`
and `statuses_observed_at` distinguish a complete status read from denied,
partial or wrong-head reads; those remain unknown, not missing or passing.
Status observations retain `kind: "commit_status"` and actual IDs/URLs/times.
An unbound status cannot establish a pinned App's success. Canonical protection
facts keep their existing name-set contract; display ambiguity does not become
a new merge/DCO authorization rule.

Real check IDs order retries consistently, including queued runs with no start
time. Start time never changes the ordering rule depending on its comparison
partner. Conflicting equal-identity snapshots remain ambiguous for display;
canonical selection remains one observation per producer and does not let
missing IDs erase an observed blocker.
REST check-run and status pages must finish successfully; malformed or partial
collections cannot establish absence or passing CI.

Source repair activity is derived from the assigned actor's fresh
`codeWork` runtime observation plus current-round PR scope, not administrative
PR writes. Push and same-head retry observations do not inherit an old fixer,
owner or worker observation timestamp. Review completion uses the dispatch
ledger's own agent/review-head/decision receipt and aggregate participation;
another agent's same-perspective bundle verdict cannot settle that assignment.

### Published-checkpoint regions

`GET /api/matrix/lines?format=regions&since=<seq>&max=<lines>` selects whole
changed regions from the existing authorized sentinel observer. Authentication
and dashboard read permission are required, including in kiosk mode; responses
use `Cache-Control: no-store`. Disabled capture returns 404. An active cold
source returns 200 with an empty `regions` array and null `last_ingest_at`.

The response contains continuation `seq`, source high-water mark `latest`, policy
`epoch`, source label `Pushed PR`, stage `pushed-checkpoint`, `last_ingest_at`,
`next_ingest_in_s`, and `regions`. Each region has its own sequence, repo, actual
PR number and `pr_url`, head, path, stage, observed `at`, and ordered `lines`
(`op` is `+` or `-`, `line` is untrimmed text). Follow response `seq`, not
`latest`, until caught up. `max` is a line budget (1–500, default 200); the first
eligible region is always returned whole, even if larger than the budget.
Code buffers are bounded and memory-only, so this is not an audit history.
Clear retained browser code on epoch changes and failed/disabled/unauthorized
pulls. An empty response says nothing about work outside the admitted source.

This endpoint supplies the [Code activity reader](../dashboard.md#code-activity-reader);
see that section for presentation, compatibility, capture and access policies.

## Route details

Longer descriptions of the routes above, one sentence per line so branches that edit different sentences merge cleanly.

### POST /api/self-restart

Restart the hive on the image it already runs ([#21686](https://github.com/hivecommons/hive/issues/21686)).
On Podman/Quadlet it writes one `{"action":"restart","requester","requested_at"}` request (mode `0644`, no image field) for the host bridge, audits `hive_restart_requested` and returns `{"status":"accepted"}`; `409` with the host `systemctl` command when the request directory is not configured or the runtime is neither Podman/Quadlet nor Kubernetes.
`accepted` does not prove the host helper supports restart: [refresh it](../dashboard-standalone-upgrades.md#restart-requests) on existing installs.
On Kubernetes, after the self-upgrade RBAC precheck, it PATCHes its own `deployment/hive` setting only the `kubectl.kubernetes.io/restartedAt` pod template annotation and returns `{"status":"restarting"}`;
`409` with the precheck reason and `kubectl rollout restart deployment/hive -n <namespace>` when the precheck fails, or while an upgrade is in progress ([Kubernetes restart](../dashboard-standalone-upgrades.md#kubernetes-restart))


### GET /api/work-flow

Throughput's "Where the work went" chart: the issues opened in a window, sorted by source, by outcome and by the last stage reached.
Query `hours` (one of `dashboard.work_flow.windows_h`, default its first) or `from` and `to` (RFC3339 or `YYYY-MM-DD`, at most 180 days; issues opened at or after `from` and before `to`, and a date-only `to` takes that whole UTC day), `repo` (`owner/name`, repeatable, default all), `person` (`person:<login>`, `role:<agent role>`, `hive` or `end-users`;
repeatable, at most 20) with `as` (`filed`, `worked`, `merged`; repeatable, default all three), `rfc` (`owner/name#number`: only its sub-issues, directly or through other issues) and `compare=1` (adds the period before, read at the same age).
`people_options` and `rfc_options` list the choices with their counts.
`total`, the sum of `sources[].count` and the sum of `outcomes[].count` are always equal.
`from`, `to`, `as_of` and `complete` say what the hive's issue record really covers; `notes` lists its other limits.
Reads the hive's own records and makes no GitHub request.


### GET /api/drill/funnel

Native-outage verification drill funnel ([#29504](https://github.com/hivecommons/hive/issues/29504)): the five numbers the 2027-01-01 outage audit measured, over one caller-chosen window, so a drill's baseline read and drill-end read are a diff of the same shape.
Query `window` (a Go duration, default `1h`, the drill's own length; `400` outside 1m–24h or not a duration).
`spans` carries the latency half as `{p50_h, p95_h, n}` per span: `claim_lag` (kicked → claim, the `kick_to_start` SLA span), `start_to_pr` (claim → PR) and `pr_to_merge` (PR → merge), derived from the lifecycle timeline exactly as `/api/status`'s SLA windows derive theirs, so a drill figure and a board figure cannot disagree.
A span's sample count `n` is the journeys that closed it inside the window; a small `n` makes the p50 noise, and the [drill runbook](../native-outage-drill.md) says to widen the window rather than read tea leaves.
`review_queue` is the depth gauge (`total`, `high`, `normal`, `low`, the same split the queue's own history records), omitted when the review state is unreadable.
`needs_decision_parks` counts the stage tracker's `waiting_on_human` rows of kind `needs-decision`, omitted while the tracker has no payload yet.
No GitHub call is made; the readout never becomes a synchronous stage-tracker build (it reads the memoised payload).
Fresh PR→merge conversion is deliberately not restated here — `/api/pr-throughput` over the same window already computes `merge_ratio` and the median time to merge against the audit log, and the runbook reads both endpoints.


### GET /api/ci-cost

CI cost per repo (#22642, first slice).
Requires `?repo=owner/name`; `?hours=N` (default 24, capped at 168).
Reads the repo's workflow runs created in the window (one listing, at most 3 pages of 100, cached 10 minutes; `truncated` when the cap is hit) and reports `runs`,
`completed_runs`, run `wall_minutes`, `merged_prs` (hive-observed merges, as `/api/pr-throughput`), `wall_minutes_per_merged_pr`, `by_head_kind` (`change`,
`base_sync`, `retrigger`, `rerun`, `merge_group`, `schedule`, `other`: `runs` and `wall_minutes`), and `cancelled`/`superseded` counts and shares (superseded: a later run of the same workflow on the same branch at a different head).
Also reads the jobs of at most 20 completed runs spread over the window (one page of 100 jobs each, cached with the runs) and reports `job_sample`: `sampled_runs`,
`jobs`, `runner_minutes` (job start-to-completion, not billed minutes), `runner_minutes_per_run`, `estimated_runner_minutes` and `estimated_runner_minutes_per_merged_pr` (per-run mean scaled by completed runs),
and `queue_wait_p50_seconds`/`queue_wait_p90_seconds` (job created-to-started);
skipped jobs and runs whose jobs cannot be read are left out.
Reports `by_origin` (`runs` and `wall_minutes` by the run's triggering actor, else its actor: `hive_app` for this hive's App bot, `relay_contributor` for a login with a contributor profile on this hive, since a relay pushes under its contributor's own login, `bot` for other `[bot]`/Bot accounts, `person`, `unknown` when GitHub named no actor).
Counts a head as `retrigger` when its tree equals its first parent's tree, from a parent-tree read of at most 15 distinct heads that would otherwise count as a change (two git commit lookups each, spread over the window, cached with the runs); `retrigger_check` reports `heads`, `checked` and `empty`, and unread heads stay `change`.
Also reads merged PRs from one closed-PR listing (by last update, newest first, at most 2 pages of 100, stopping at the window start; cached with the runs) and reports `latency`: `merged_prs` (GitHub-reported merges in the window),
`open_to_merge_p50_hours`/`open_to_merge_p90_hours` (PR created-to-merged), `last_green_prs` and `last_green_to_merge_p50_minutes`/`last_green_to_merge_p90_minutes` (last green: the latest finish of the newest run of each workflow on the final head before the merge,
all passing, read from the runs listing;
PRs whose final head has no such run in the window are left out), and `truncated` when the PR cap is hit; `latency` is omitted when the PR listing fails (a later read retries it only once 5 minutes have passed since the last attempt, so a persistently failing listing is retried at most twice per fresh cache entry;
#27103).
`main_health` comes from the runs listing alone: `branch` (the default branch), `runs` (completed push runs on it), `red_minutes` and `red_share` (time at least one workflow's newest finished push run had failed, over the window;
state before the window is taken as green) and `pr_runs_during_red` (pull_request runs created while red); omitted when no push run on the default branch is in the window.
One cache fill costs at most 55 API calls.
Reports `merge_queue` (#22734) from the window's `merge_group` runs already listed (no extra API calls; omitted when there are none): `groups`, `prs` (from the `gh-readonly-queue/<base>/pr-<N>-<sha>` head branch),
`ejections` (PRs whose last group in the window had a run conclude `failure`, `timed_out`, `startup_failure`, `action_required` or `cancelled`), `requeued` (unsuccessful groups followed by a later group for the same PR),
`pending`, `ejection_share` (ejections over PRs whose last group finished) and `by_reason` (keyed by the group's most decisive conclusion, in that order: `ejections` and `workflows`,
ejections per workflow name that concluded with the reason).


### GET /api/flow-charts

The flow charts below "Where the work went" in Throughput, in one answer.
Query `hours`, `from`, `to` and `repo` as for `/api/work-flow`.
Each of `charts[]` has `columns`, `nodes` (a band: `id`, `column`, `label`, `tone`, `definition`) and `paths` (`nodes`, left to right, and a `value`); the size of a band is the sum of its paths.
`coverage[]` says for how much of the total something is known, `source` which records the chart is drawn from, and `notes` what they lack.
The first chart, `models`, is who and which model wrote each pull request, whether it needed rework, and what became of it; `stage-time` is the hours spent at each stage, `returns` each time a pull request came back, `exits` how work ended without a merge, and `people` when a person had to step in.
Charts of other tools follow, with `fixed` set because the query does not change them (see [Flow chart format](../flow-chart-format.md)).
Reads the hive's own records and the last answer of each tool, and makes no GitHub request.


### GET /api/stage-tracker

Stage Tracker: every open issue and pull request of the watched repos for the Hive activity monitor — actionable, held, claimed, in-progress, covered-by-PR,
filtered (`needs-*`), draft and exempt-labelled items alike, each with `stage`, `stage_since`, `labels`, `created_at`, `author_kind`, `modifiers`, `priority_reasons` on a priority item (`starred` by a user whose role counts under `hub.priority_items.star_roles`,
not necessarily the viewer;
`end_user`; `high_priority`; `unblocks`, a blocked item waits for it), the same reasons the role-work lanes order by, `private` (`true` on a row whose repository is outside the hive's public set — `HIVE_PUBLIC_REPOS` plus a public hive's own project repos, the same set the hub activity digest trusts;
mirrored onto the row's `linked_prs[]` and linked-issue entries — so a client knows which of the row's words belong to a private repository, [#28749](https://github.com/hivecommons/hive/issues/28749)),
(issues) `withheld` `{reason, filtered, short, pill, detail, until}` on an issue the admission ladder (contribute_offerability.go) refuses for every contributor right now — a live claim,
a covering PR, a tracker, a cooldown, a repository-level refusal — while the row's stage still reads as workable;
`reason` is the ladder's code, `filtered` the `task_unavailable.filtered` key a relay already prints for the same refusal, `short` the phrase the row's hover names ("Not handed out to agents: …"),
`pill` the words the row's withheld badge draws — what holds the issue, then what releases it — omitted when the row already shows the reason, above all when its covering PR is drawn on it ([#26485](https://github.com/hivecommons/hive/issues/26485));
`until` when the refusal is `owner_grace` — when the owner's first-pick window lapses, the issue's `created_at` plus `governor.claims.contributor_grace_s` (15m by default) as RFC3339 UTC, stamped server-side so a client renders the countdown without duplicating the configurable window; only `owner_grace` rows carry it ([#29462](https://github.com/hivecommons/hive/issues/29462));
absent on rows that already say why they are parked (a hold pill, an on-hold row, a needs-human gate, an enumeration bucket, an advisory note, a dependency refusal whose caption names its blockers),
`claimant: {kind: hive-agent|clanker|person, login, agent, hive, since, source: claim-ledger|claim-comment|assignee|kick-history|author|fix-queue}` naming who holds a claimed / in-progress issue or a PR under review or rework (absent when nobody is named;
mirrored onto `linked_prs[]`; `fix-queue` is the contributor whose relay holds the row's rework as a `fix-pr` task when that is not the PR's author, [#26249](https://github.com/hivecommons/hive/issues/26249);
while a live holder works a 070/072 PR, an `author` fallback or missing claimant is replaced by that holder with `source` `role-work-claim|worker-presence|live-roster` — see `live_holder` in [api-reference.md](../api-reference.md)),
(PRs) `sentinel_alert` / `sentinel_findings` / `sentinel_reason` when the sentinel flagged the PR, (PRs) `merge_blocker` `{kind, text, detail?}` on a PR whose review is complete and that is not in the merge queue — the one thing that holds it and what clears it (see above;
mirrored onto the issue's `linked_prs[]` entry), `decision_needed` on a row parked on a person (085 / 045 / 015, the needs-human pill; mirrored onto the issue's `linked_prs[]` entry): `{question, asked_by, since, blocker, blocker_reason, options: [{action, label, enabled, reason_if_disabled}]}` — the reviewer's own decision question when the verdict record has one,
the blocker in plain words, and the applicable actions under the row context menu's action ids (`decide:delegate` first), (PRs) `lineage` on the hive's copy of an adopted PR — `{kind: adopted|superseded|rebased-by-hive, from_number, from_url, from_author, from_author_kind, to_number, to_url, at, reason}`,
derived from the stage store's adoption record or the `hive/adopt-<n>` head branch, mirrored onto the issue's `linked_prs[]` entry;
absent on every other row — and (issues) `linked_prs`; items with no stage yet report stage `0` "Open"; `needs_human_why` `{source: filed-for-help|decision-pending|level-gate|hive-hold|needs-approval|triage|author|needs-human|issue-churn, reason}` on every row a person must move (with `needs_human: true`;
`filed_for_help` names the agent whose marker is in an unclaimed issue's body; `issue-churn` is an actionable issue the admission ladder withholds for `issue_churn` — several pull requests already merged or closed on it — so what is left is a maintainer's call,
the churn detail in `reason`, and the row's decision offers *Give it back to agents* beside Close, [#26501](https://github.com/hivecommons/hive/issues/26501));
`needs_human_labels` is the "a person must act" label set behind the monitor's Needs human facet (the same list as `/api/status.labelPresets[needs-human]`);
`recently_merged` lists the PRs (`repo`, `number`, `merged_at`) whose `pr_merged` audit entry is under 30 minutes old, so a client diffing two payloads can tell a merge from a close;
a PR in a conflict-aware merge train carries `merge_train` `{id, state, front, position, size, attempt, max_attempts, overlap_files, ahead, length, head_number, head_state, head_reason, head_since, eta_s, eta_at, eta_basis, late, stalled, stalled_s}` — `head_state` one of `needs-human` / `ci` / `soaking` / `ready` / `merging` / `fixing` / `unknown` with `head_reason` in plain words;
`eta_s` / `eta_at` the estimated wait for this member's own merge attempt (own remaining soak + each PR ahead's remaining soak or one sweep + the next sweep tick;
absent while the head waits on a person or CI), `eta_at` anchored to the member's first estimate at its position so a countdown survives polls, `eta_basis` its short reading ("2 ahead · head soaking 12m · next sweep in 40s"),
`late` once now has overrun the first estimate twice over, `stalled` / `stalled_s` once the head has sat longer than `governor.merge_train_stall_warn_s` ([#15395](https://github.com/hivecommons/hive/issues/15395));
a PR the queue holds because another open PR declares the same `Fixes #N` carries no `merge_train` and a `merge_gate` of `{state: "duplicate-of:<winner>", duplicate_of, duplicate_issue}` plus the `needs-decision` modifier (the queue keeps one PR per issue: green first, then the earlier-opened);
a PR GitHub reports conflicting on its own, or one under repair (stage/070, 071, 072, 074, 085, or a red required check), carries no `merge_train` and is not counted in any member's `size` / `length` — a repaired member the view dropped carries `left_train: {why: fixing|needs-author|returned-to-contributor|adopted-by-hive|needs-decision|checks-failing, note}` instead (mirrored onto the issue's `linked_prs[]` entry),
and a train left with one member reports no `merge_train` at all;
a PR short of the merge queue (below stage/080) the planner ordered rides no train either — it carries `overlap: {behind, with, files, note}` ("overlaps #15637 (sidebar.html,
index.html) — will queue behind it") and no `merge_train`, and counts in no member's `size` — the state slugs (`front`, `queued-behind`) are payload values only,
the SPA renders ordinal places ("Queued for merge · 1st of 2", with the train's tag when more than one train is on the page).
Served from a server-side cache rebuilt at most every `dashboard.stage_tracker.cache_ttl_s` (default `governor.eval_interval_s`) from the spoke's existing snapshot — a request never calls GitHub.
Carries `generated_at`, `source` (`cache` or `fresh`), `cache_ttl_s`, an `ETag` and `Cache-Control: private, max-age=<remaining>`; `If-None-Match` yields 304; honors `Accept-Encoding: gzip`, and a compressed answer carries a weak `W/`-prefixed `ETag` that `If-None-Match` still matches.
Each hit is recorded under REST caller `dashboard:stage-tracker` so `/api/gh-rate-limits` shows it charged nothing.
**Early head comparison** ([#26250](https://github.com/hivecommons/hive/issues/26250), `auto_merge.pr_overlap.*`): a PR row whose current head has been compared carries `head_overlap` with `head`,
`with[]` (`number`, `level` = `conflict` / `same-lines` / `same-file-unknown-lines` / `same-file`, `measured` saying whether the level is a trial merge's answer ([#26264](https://github.com/hivecommons/hive/issues/26264)) or an estimate,
the first `files` and `files_total`), `train` (`id`, `position`, `size`, `consolidation_candidate`;
absent for a PR that relates to no other), `rebase_after[]`, `may_rebase_after[]`, `forces_rebase_of[]`, `heads`, `sibling_rebases`, `first_head_at`, `truncated` and the one-line `note`;
the payload carries `head_overlap.repos[]` with `compared`, `pending`, `trains[]` (members in the order the tracker predicts, which picks nothing, with `ready`, `priority`, `heads`, `sibling_rebases`, `first_head_at`;
train totals; `consolidation`, whose `trial_merge` reads `clean` / `conflict` once the members were merged together on the local mirror and `not-run` until then) and `merged_in_train` / `merged_solo` (`merged`, `heads_per_pr`, `sibling_rebases`, `minutes_first_head_to_merge`).
Both are absent when the comparison is off; a row has none until its head's file list has been read.
See [hive-merge.md](../hive-merge.md#merge-trains-seen-early-every-open-head-compared).
A train member's `head_overlap` also carries `handout` ([#26263](https://github.com/hivecommons/hive/issues/26263)): `front`, `base_only`, `outside_waiting`, `waiting` (`merge_train_waits_for_front` or `merge_train_after_outside`; absent when the row is handed out as usual), `no_rebase`, `starved` and `note` ("merge train · worked after 3 pull requests outside trains").


### GET /api/stage-tracker/flow

Without a query it uses the caller's saved choice.
`options` has the workflows in use and whether any open item is for an end user, `gone` a saved choice the hive has no longer, `view` the numbers, absent when nothing is chosen, and `stages` the stages of Working with or without a choice: the count, median time, usual time and oldest item of each, what came and left in the last hour (null when not recorded), the wait for a runner and, where Buzzsaw reports it, the split of a change's time in checks into waiting for a runner and running (`ci_split`), which is slowest, one sentence and its source, and in `age` how old the items in work are.
`excluded` counts open items outside Working.
The list and each stop give the oldest and median opening times in `age`; the stop also gives `half_since` for the median start among `standing_count` known starts.
Their `age.usual` and `usual_standing` give the average of hourly medians in minutes, with hours, days and source, or a null value until known.
`usual` is the 30-day average of the four figures at this time of day, `value` null until it is known, with the last 24 hours of it in `series`.
A `null` number is not known.
404 for a repository the hive does not watch, 400 for another unknown value

### POST /api/stage-tracker/flow/base-red/start-fix

The Flow card's **Start a fix** button for a red base branch ([#28743](https://github.com/hivecommons/hive/issues/28743)): for each check the sentence names as failing on the primary repository's base, at most five checks a click, file or reuse the shared `[shared-ci]` tracking issue (no minimum of pull requests and no settling — the base's own red is the evidence; every gate the sweep keeps still holds, so an open tracker is reused, never duplicated, and a recently closed one is not re-filed), then kick the agent the issue is routed to (`ci-maintainer`; the message is built from the governor's own snapshot, never typed by the caller).
Never reverts or merges anything.
Answers `{ok, repo, issues: [{check, issue, issue_url, action (filed / updated / reused / not-filed), note}], agent, kicked, note, line}`; 403 for a caller who is not the owner, 409 when the base branch is not failing its checks or `shared_ci_issues.enabled` is `false`, 503 without a forge connection, 502 when no issue could be filed

### GET /api/merged-prs

The merged ledger over a window, filtered: `?since=` (RFC3339 or a duration such as `24h` or `7d`; default 24h, at most the ledger's 90 days), `repo`, `merged_by` (`hive`, `human` = any other login, or a login), `lane`, `author`, `exclude_author` (comma-separated), `approved` (`human` / `none`: the human approvals the hive recorded on the merged head), `limit` (1-500, default 50) and `offset`.
Answers `{since, until, counts: {total, by_hive, by_human, unknown}, matched, entries: [{repo, number, title, url, merged_at, merged_by, lane, issue, author, author_kind (agent / bot / human), approved_by, approvals_known, labels, linked_issues, folders}], next_offset, author_unknown, approvals_unknown, retention_days}`, newest first.
`counts` describe the window after `repo` and `lane`, before the merger, author and approval filters; an entry recorded before `author` / `approved_by` existed is left out of those filters and counted in `author_unknown` / `approvals_unknown`.
The Activity monitor's Merged list filters and the admin MCP's `merged_prs_read` read it; no GitHub call is made.
