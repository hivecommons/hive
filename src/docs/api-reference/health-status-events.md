# Dashboard REST API reference — Health, status, events

## Issue request watcher counter

`GET /api/status` includes `requestWatcher.consolidated`, the number of
findings folded into existing issues since process start. A re-file that
reuses an existing fold without posting a comment does not increment the
counter. `requestWatcher` is omitted when no GitHub client is configured.
The count covers every fold in the process, whichever GitHub client the
request relay is running the watcher on.

## Consolidator counters

`GET /api/status` includes a `consolidator` block with durable counts for
each consolidator mechanism. Unlike `requestWatcher.consolidated`, these
counts persist in `/data/consolidator-counters.json` and survive restarts
and audit log rotation, so a zero means nothing happened, not that the
process just started.

| Field | Counts audit rows of action | Meaning |
|---|---|---|
| `bundles_grouped` | `consolidator_bundle_grouped` | Work bundling grouped a root's children into one work package (`decision=grouped`), or late children joined a held bundle (`decision=joined`). |
| `bundles_skipped` | `consolidator_bundle_skipped` | Work bundling kept a family's children separate (`decision=root_blocked` or `decision=directive_separate`). |
| `stack_carried` | `consolidator_stack_carried` | Stack recognition first saw a PR carried by an open stack PR (`carrier`, `via`). |
| `stack_released` | `consolidator_stack_released` | A PR recorded as carried is no longer carried by that stack PR. |
| `issues_folded` | `agent_issue_folded` | A finding folded into an open twin issue. |
| `since` | | The oldest event counted; absent while nothing has been counted. |
| `durable` | | `false` when there is no `/data` volume: the counts then cover this process only. |

Bundling decisions and stack transitions repeat on every kick and
enumeration, so each row carries an `event_key` that identifies the decision
or transition. A row whose `event_key` was already counted is neither counted
nor written again, including on the first pass after a restart. A child
joining or leaving a bundle changes the key and records a new row.
On first boot with this feature, the counters are seeded once from the
existing audit files. List the rows with, for example,
`/api/audit?action=consolidator_bundle_grouped`. The `consolidator` block is
omitted when the dashboard has no audit log.

## Contributor round-robin

`GET /api/status` includes `contributorRotation` beside `clankerAgents` when
the hive has a config ([#26265](https://github.com/hivecommons/hive/issues/26265)):
`enabled` (`contribute.contributor_round_robin`), `turnPassAfterS`,
`continuityWindowS` and `lanes[]`. Each lane has `role` (empty for relays that
hold no role), `turn` (the contributor whose turn it is; absent when no
contributor has an idle worker that no reservation speaks for) and
`contributors[]`: `login`, `given` (new items handed to it in turn),
`continued` (rework handed to it as the pull request's own contributor, which
spends no turn), `passed` (turns it did not take: a reserved item its worker
declined, or one that lapsed at the bound), `inFlight` (its runners on the
role that report an item now, the same rows `clankerAgents` lists),
`idleWorkers` (its workers that asked within the bound and were given
nothing), `reserved` (items kept for it right now), `turn` (boolean) and
`lastGivenAt` (RFC3339). Stamped at serve time; with the setting off, `lanes`
is empty.

## Fixer authority counters

`GET /api/status` includes `fixerAuthority`
([#28120](https://github.com/hivecommons/hive/issues/28120)): `mode`
(`contribute.fixer_authority`), `total`, and `disagreements[]`, one entry for
each `caller`, `answer` (`authority_held` or `caller_held`) and `source` with
its `count` since the hive started. The values are explained in
[One answer for every caller](../clanker-hive-agent-roles.md#one-answer-for-every-caller).

## Contributor pool counters

`GET /api/status` includes `contributorPool.abandoned`, the sum of persisted
abandoned-PR counters across all registered profiles, and
`contributorPool.abandoned_by_login`, an object keyed by lowercase GitHub login.
Offline and revoked contributors remain included; zero-count logins are present.
An empty registry returns `abandoned: 0` and `abandoned_by_login: {}`. These are
historical adoption counts, not failed tasks or disconnected task runs.
`GET /api/contributors` provides each profile's `abandoned` and `abandoned_prs`
records (`repo`, `pr`, `adopted_into_pr`, `reason`, `at`). The Contributors tile
shows a nonzero count with the five most recent records in its tooltip.
See [Abandoned contributor PRs](../operator-reference.md#abandoned-contributor-prs)
for counting semantics.
`GET /api/contributors` also lists, in each profile's `repo_push_holds`, the
repositories that contributor is not offered tasks from right now because
their agent could not push to their fork (`repo`, `reason`, `count`, `held_at`,
`until`, and `pr_number` when the hold covers one PR rather than the whole
repository, [#24966](https://github.com/hivecommons/hive/issues/24966)). A hold
belongs to the contributor account, so every relay session of that contributor
shares it. The field is absent when there is no active hold.
See
[Held: that repository, for that contributor](../contributor-relay.md#a-blocked-verdict-is-held-for-the-full-cooldown-and-marked-on-the-issue).
`quota_holds` on the same profiles lists the holds that keep a contributor from
being offered any task because their provider account is out of quota, one per
relay session (`reason`, `count`, `held_at`, `until`, `reset_stated` when
`until` is the reset time the provider gave, and `session` when the relay named
one). The field is
absent when there is no active hold. See
[The hub holds a contributor whose provider is out of quota](../contributor-relay.md#the-hub-holds-a-contributor-whose-provider-is-out-of-quota).
`credential_problem` on the same profiles is the latest `blocked` report that
contributor's agent made about its own tooling or GitHub token (`repo`,
`number`, `reason`, `at`): the hub kept the issue queued for other
contributors and shows the failure here instead. It is kept in memory for 72
hours or until the contributor's next verified pull request, and is absent
otherwise.

`GET /api/contributors` also carries `clanker_stats`, keyed by lowercase login:
each clanker's MTTR and rework over `all_time` and `last_30d` with sample
sizes, plus `prs`, its 20 most recent PRs with per-PR rework counts. See
[Clanker MTTR and rework](../operator-reference.md#clanker-mttr-and-rework).

## Endpoints

Part of the [Dashboard REST API reference](../api-reference.md); see that page for how auth levels and `pkg/<file>.go` source citations (file only, never a line number) are read and checked. Edit this file for routes in this area; run `src/scripts/check-api-reference-citations.sh` to check that each cited file registers its route. A description too long for a table row goes in a `### <METHOD> <path>` section below the table, one sentence per line, linked from the Purpose cell.


| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/version` | Dashboard auth/session | Build/version metadata See [details](#get-apiversion). | `pkg/dashboard/api.go` |
| `GET` | `/api/version/release-notes` | Dashboard auth/session | Changelog gap between two revisions: `?from=<sha>&to=<channel-branch-tag-or-sha>` returns `{from:{sha,version?}, to:{sha,ref,version?}, sections:[{version,date,categories:{added,changed,fixed,security,deprecated}}], unreleased?, truncated, source, error?}` — the `CHANGELOG.md` release sections present at `to` and absent at `from`, newest first, plus (when `to` is not a release tag) the `changelog.d/` fragments new at `to` under an `Unreleased (in this build)` section. Fetch failures return `source: "unavailable"` with `error` rather than an error status; results are cached per (from, to) for an hour ([#11065](https://github.com/hivecommons/hive/issues/11065)) | `pkg/dashboard/api.go` |
| `GET` | `/api/version/contains` | Dashboard auth/session | Does the running build contain a PR or commit ([#18915](https://github.com/hivecommons/hive/issues/18915)): `?q=<PR number or commit SHA>` returns `{query, commit?, running?, channel?, contains, reason?}`. `contains` is `yes`, `no` or `unknown`, computed from the commit this hive reports running (`hash` on `/api/version`) and repository ancestry; `unknown` (with `reason`) when the commit cannot be resolved, the lookup failed or the hive has no GitHub access, never a guess. An unmerged PR is `no`. `400` when `q` is neither a PR number nor a SHA | `pkg/dashboard/api_version_contains.go` |
| `POST` | `/api/release-channel` | Owner only | Hosted spoke self-service release-channel selector; relays `stable`/`candidate`/`edge` to the hub's existing switch-branch endpoint with the spoke dashboard-token proof, and reports the requested channel as pending until the Deployment image lands | `pkg/dashboard/api.go` |
| `GET` | `/api/health` | Public | Basic health probe. See [details](#get-apihealth). | `pkg/dashboard/server.go` |
| `GET` | `/api/health/deep` | Public | Deep health probe See [details](#get-apihealthdeep). | `pkg/dashboard/server.go` |
| `GET` | `/api/canvas/health` | Dashboard auth/session | Agent canvas health components (#23416 phase 1): read-only projection of the status snapshot onto the closed catalog (`stat` cards, "Agents needing attention" `table`), led by a "Needs attention" `text` card and a `link` to the control panel when agents are stopped (not held by schedule), need login, or are paused (#23502); `503` with no snapshot | `pkg/dashboard/api.go` |
| `GET` | `/api/canvas/ci` | Dashboard auth/session | Agent canvas CI components (#23503): `?hours=N` (default 24, capped at 168, as `/api/ci-cost`); for each managed repo reads the same cached workflow-runs listing `/api/ci-cost` serves and returns a `stat` of total CI runs in the window and a "CI runs by repo" `table` (`Repo`, `Runs`, `Completed`; busiest first, ties by name, capped at 50 rows), plus a `text` card naming repos whose runs could not be read; `503` when the hive manages no repos, `502` when no repo's runs could be read | `pkg/dashboard/api.go` |
| `GET` | `/api/livez` | Public | Kubernetes liveness probe | `pkg/dashboard/server.go` |
| `GET` | `/.well-known/openid-configuration` | Public only while `forgejo.integration.serve_key_list` is on; otherwise 404 to a signed-in caller and 401 to one who is not | Discovery document of the spoke-served Forgejo integration key list: `issuer`, `jwks_uri`, signing algorithms. GET only, rate limited per client address ([docs](../forge-app-setup.md#let-the-spoke-serve-the-key-list)) | `pkg/dashboard/server.go` |
| `GET` | `/jwks.json` | Public only while `forgejo.integration.serve_key_list` is on; otherwise 404 to a signed-in caller and 401 to one who is not | Forgejo integration key list (JWKS) from `key_file` and `previous_key_files`, public keys only. GET only, rate limited per client address ([docs](../forge-app-setup.md#let-the-spoke-serve-the-key-list)) | `pkg/dashboard/server.go` |
| `GET` | `/metrics` | Registered only when `HIVE_METRICS_ENABLED`; requires `Authorization: ****** (403 if the token is unset) | Prometheus metrics | `pkg/dashboard/server.go` |
| `GET` | `/api/status` | Dashboard auth/session | Dashboard aggregate status See [details](#get-apistatus). | `pkg/dashboard/server.go` |
| `GET` | `/api/status/summary` | Dashboard auth/session | Compact agent/governor/budget status summary for pollers; honors `Accept-Encoding: gzip` | `pkg/dashboard/server.go` |
| `GET` | `/api/clankers/roster` | Dashboard auth/session | The live Clanker roster behind the sidebar's **All agents** rows See [details](#get-apiclankersroster). | `pkg/dashboard/server.go` |
| `GET` | `/api/clankers/scale-history` | Dashboard auth/session | How many workers each agent had over the last 24 hours, behind the sparkline on the sidebar's **All agents** rows: `{v, start, step_s, agents:[{role, login, n:[…], busy:[…], change?:{at, from, to}}]}`. `n` and `busy` hold one value per five-minute bucket (288, oldest first, the last one still open), `start` is the first bucket's Unix time and `-1` means nothing was recorded. `busy` counts the workers that were neither idle nor connecting; `role` is empty for sessions that declared none; `change` is the newest change of the count. `Cache-Control: no-store` | `pkg/dashboard/api_work_flow.go` |
| `GET` | `/api/onboarding/status` | Dashboard auth/session (signed-in; 401 without an identity) | Getting-started gate state ([#22979](https://github.com/hivecommons/hive/issues/22979), RFC [#22969](https://github.com/hivecommons/hive/issues/22969)): `{done, steps: [{id, done, reason}]}` with the default required steps in order, `github-app` (the Forge App is installed and the forge is reachable; operator-side credential failures and permission problems report not done with the reason) and `logins` (at least one agent shows no login prompt and is either running or has credentials the auth probe confirmed); `reason` is one plain line. Derived server-side from the status snapshot, never calling the forge, and the same object rides every status stream frame (`/api/events`) and `/api/status` as `onboarding`, so a client sees a step finish without polling. Presentation only: no other API is refused while steps are open | `pkg/dashboard/server.go` |
| `GET`/`PUT` | `/api/experience/tier` | Dashboard auth/session (every role, for its own account) | The view level the signed-in account chose ([#28959](https://github.com/hivecommons/hive/issues/28959)): `{account, tier}`, where `tier` is `beginner`, `intermediate`, `advanced` or empty when it never chose one, and `account` is false on a hive without sign-in. `PUT {tier}` saves it in `/data/dashboard-view-levels.json`. It is presentation only and never changes a permission. | `pkg/dashboard/viewlevel/handlers.go`, `pkg/dashboard/server.go` |
| `GET` | `/api/overview/issues.csv` | Dashboard auth/session | Cached Overview issue-band export as browser-compatible CSV; filters `band`, `slice`, `card_band`, `card_group`, `repo`/`repos`, `stale`, and `held` are ANDed. | `pkg/dashboard/server.go` |
| `GET` | `/api/overview/issues.json` | Dashboard auth/session | Cached Overview issue-band export as typed JSON with `bands[]`, `card_bands[]`, `card_groups[]` and `card_remainder` metadata and row fields matching the CSV columns. | `pkg/dashboard/server.go` |
| `GET` | `/api/overview/prs.csv` | Dashboard auth/session | Cached Overview PR-band export as browser-compatible CSV; filters `band`, `slice`, `card_band`, `card_group`, `repo`/`repos`, `stale`, and `held` are ANDed. | `pkg/dashboard/server.go` |
| `GET` | `/api/overview/prs.json` | Dashboard auth/session | Cached Overview PR-band export as typed JSON with `bands[]`, `card_bands[]`, `card_groups[]` and `card_remainder` metadata and row fields matching the CSV columns. | `pkg/dashboard/server.go` |
| `GET` | `/api/events` | Dashboard auth/session | Server-sent event stream | `pkg/dashboard/server.go` |
| `GET` | `/api/swarm` | Dashboard auth/session | Current swarm status: display name, duration, active repo, expiry, persisted prep metrics when available, and idle-unlock fields. | `pkg/dashboard/swarm.go` |
| `POST` | `/api/swarm` | Owner only | Start a 24h repo swarm for a configured repo, returning 409 when another swarm is active and 423 when a previous swarm keeps the next swarm locked until enough agents are idle unless body `{"repo":"owner/name","force":true}` is used; saves the active record before repo prep, persists prep metrics, and announces the start to Discord when configured. | `pkg/dashboard/swarm.go` |
| `DELETE` | `/api/swarm` | Owner only | End the active swarm, score issues closed and PRs merged in the window, append it to history, and announce the result to Discord when configured. | `pkg/dashboard/swarm.go` |
| `GET` | `/api/swarm/history` | Dashboard auth/session | Completed swarm history, aggregate repo leaderboard, and top player records. | `pkg/dashboard/swarm.go` |
| `GET` | `/api/swarm/players` | Dashboard auth/session | Per-player swarm records and earned achievement catalog. | `pkg/dashboard/swarm.go` |
| `GET` | `/api/swarm/themes` | Dashboard auth/session | Default and per-repo swarm theme configuration. | `pkg/dashboard/swarm.go` |
| `PUT` | `/api/swarm/themes` | Owner only | Set a per-repo swarm theme (`event_name`, `call_to_arms`, `leaderboard_title`). | `pkg/dashboard/swarm.go` |
| `PATCH` | `/api/swarm/objectives` | Owner only | Update the active swarm SDLC objective checklist completion state. | `pkg/dashboard/swarm.go` |
| `GET` | `/api/leaderboard/swarm` | Public | Stable public JSON record of swarm history, leaderboard, top players, and achievements. | `pkg/dashboard/swarm.go` |
| `GET` | `/api/runs` | Dashboard auth/session | Active staged runs projected from task leases, plans, and lifecycle timeline. Returns an array of `Run` objects: canonical `key` (`owner/repo#number`), current-stage `lease_key`, `title`, `repo` (`owner/repo`), `stage`, `gen`, `stage_started_at`, `waiting_on` (`agent`, `remote`, `human`, `ci`, `none`), `waiting_since`, `assignee`, `last_receipt`, `plan_epic_id`, and `stages[]` (`name`, `status`, `gen`, `receipt`). | `pkg/dashboard/api.go` |
| `GET` | `/api/runs/audit` | Owner only | Read-only cross-repo audit query over existing retained artifacts. Query `repo`, canonical `run` (`owner/repo#number`), RFC3339 `since`/`until`, `kind`, `limit` (default 100, max 500), and `page_token`. Returns `{items,next_page_token,retention}`; each item has `source` (`audit_log`, `timeline`, `lease_receipt`, `plan_epic`), `kind`, `run`, `repo`, `at`, `actor`, `artifact_id`, `attrs`, or an explicit `kind=expired,status=expired,state=Unknown` marker when requested history may have aged out. | `pkg/dashboard/api.go` |
| `POST` | `/api/runs/audit` | Owner only | Activate the convergence audit campaign over a scope directory. Body `{"campaign_key":"audit-campaign","scope_dir":"/data/convergence/audit/scope","store":"audit","generation":1,"run_key":"","run_url":""}`; `scope_dir` defaults to `/data/convergence/audit/scope`, `store` defaults to `audit`, `auditor`, `scanner`, `supervisor`, then the first configured bead store. Runs inspection even when `publication.enabled` is false, but then skips the publisher and returns `publication_skipped:true` with reason `publication.disabled`. | `pkg/dashboard/api.go` |
| `GET` | `/api/runs/{key}/checkpoint` | Dashboard auth/session | Compact mobile/chat checkpoint review payload for a held run. Returns `run_key`, `stage`, lease `gen`, `repo`, `title`, capped plain-text `summary`, approve/reject `decisions`, dashboard deep link, `lease_gen` staleness fence, and verified-owner approver rule. | `pkg/dashboard/api.go` |
| `POST` | `/api/runs/{key}/checkpoint` | Owner only | Resolve a compact checkpoint decision. Body `{"action":"approve"|"reject","gen":<lease generation>}`; refuses stale generations with 409 and non-owner callers with 403 before mutating the plan. | `pkg/dashboard/api.go` |
| `GET` | `/api/runs/{key}` | Dashboard auth/session | One run by URL-escaped canonical run key (`owner/repo%23number`); early lease-shaped keys (`repo!run-key:stage`) and queued Wavefront run-stage keys (`owner/repo!graph:node`) are also accepted. Includes timeline-derived stage history in the same `Run` shape as `/api/runs` when a lease/timeline exists. History entries that came from an owner reset carry the owner's `reason`. When the key belongs to a wired convergence campaign, the detail response also includes an optional `burndown` block with `source`, `satisfied`, `remaining`, `unknown`, and `scope`; the list endpoint omits this block. | `pkg/dashboard/api.go` |
| `POST` | `/api/runs/{key}/reset` | Owner only | Move a run's lease back to an earlier stage (for example `implement` to `plan` after a rejected plan). Body `{"to": "<stage>", "reason": "<why>"}`, both required. Mints a new generation so the relay holding the old one can no longer resume, persists before answering, and records the reason on the agent audit sink, the lifecycle timeline, and the `stage_completed` hook payload (`attrs.reset = "true"`). Returns `{ok, key, stage_from, stage, gen, reason}`. 400 for the same or a later stage or a missing reason, 404 when no live staged lease holds the key, 409 when the lease expired, 500 when the registry could not be written. | `pkg/dashboard/api.go` |
| `GET` | `/api/runs/{key}/trace` | Dashboard auth/session | Resolve `Hive-Run`, `Hive-Plan`, and `Hive-Spec` commit trailers for `?sha=...`, returning the linked plan section, spek clause, approval audit record, rationale audit entries, and typed no-linkage results when trailers are missing. | `pkg/dashboard/api.go` |

## Route details

Longer descriptions of the routes above, one sentence per line so branches that edit different sentences merge cleanly.

### GET /api/version

Build/version metadata; includes `upgradeMarker` (`target`, `current`, `attempts`, `maxAttempts`, `failed`, `requestedAt`, `lastError`) while a self-upgrade is in flight or has failed ([#6765](https://github.com/hivecommons/hive/issues/6765)),
the hub-delivered `upgradePolicy` (`hub_managed`, `spoke_managed`, `schedule`, `schedule_hour`, `schedule_timezone`, `schedule_weekday`, `paused`, `branch`,
`channel`, `target_sha`, `target_resolved`, `armed_target`, `channel_digest_verdict`, `channel_digest_reason`, `next_update_at` — the hub's RFC3339 ETA for the next promotion into the `stable` channel,
omitted when unknown ([#10256](https://github.com/hivecommons/hive/issues/10256)), and `cooldown_seconds` / `next_eligible_at` — the per-hive minimum interval between automatic upgrades and when the hive may next auto-upgrade (RFC3339, present only while inside that minimum; an instant hive's cooldown or an interval hive's own minimum, [#28744](https://github.com/hivecommons/hive/issues/28744))) when available, and an `autoUpdate` object (`enabled`, `state` — one of `disabled`/`up_to_date`/`behind`/`retrying`/`failed`/`unknown` — `healthy`,
`period`, `targetBranch`, `targetCommit`, `currentCommit`, `commitsBehind`, `lastAttemptAt`, `lastError`, `detail`, and `nextUpdateAt` — the hub's RFC3339 ETA for the next update,
omitted when unknown, disabled or paused ([#10257](https://github.com/hivecommons/hive/issues/10257))) that never reports a failed or unknown update as healthy ([#6962](https://github.com/hivecommons/hive/issues/6962),
[#6963](https://github.com/hivecommons/hive/issues/6963)).
Also `startedAt` (RFC3339 process start — changes on every pod roll even when the build does not, so the dashboard can say "Restarted" vs "Upgraded") and, until the first status is published, `startupPhase`/`startupPhaseLabel` (the boot phase a fresh pod is in) ([#15788](https://github.com/hivecommons/hive/issues/15788))


### GET /api/health

Basic health probe.
Two blocks say what the hive's GitHub writes are waiting on, when they are slow ([#26208](https://github.com/hivecommons/hive/issues/26208)).
`github_pacing` is the request pacer: `mode` (`normal`, or `cautious` while request starts are spaced), and in `cautious` mode `reason` (`primary`, `secondary` or `cold-start`: the limit that engaged the window), `caution_until` (the window ends then by itself), `queue_eta_ms` (how long a call made now would wait for its slot) and `gap_ms` (the minimum spacing between request starts).
`mutation_ledger` (present once the mutation boundary is wired) is the claim ledger every external write goes through: `entries` (`-1` when the ledger is busy and the count was not read),
`waiters` (calls queued on it right now), `last_call_ms` and `max_call_ms` (wait included), `reloads` (re-reads forced by another writer), `pruned`, `epoch_floor`,
and `slow` (the last call took 5 seconds or longer).
Both hold counts and durations only


### GET /api/health/deep

Deep health probe; the `webhooks` check (`status`, `detail`, `mode`, `mode_reason_code`, `verification`, `rejected_1h`) warns when deliveries arrive but cannot be used — no `GITHUB_WEBHOOK_SECRET` and no hub relay key,
signature mismatch, undecodable payload, or a hub-relayed delivery rejected for `relay_signature_invalid`, `relay_timestamp_stale`, `relay_delivery_replayed` or `relay_delivery_missing` — and never changes the overall verdict;
`verification` (`github-signed`, `relay (hub-signed)`, `none`) says how deliveries are authenticated; the `required_check_drift` check (`status` warn, or unknown when nothing could be evaluated,
`detail`) reports only the aggregate of the required-check drift sweep — how many managed repos require a check context no workflow publishes and how many could not be evaluated — because the endpoint is public,
while the per-repo `required_check_drift:<repo>` rows with the exact required/published pairs and recommendations ride the authenticated status payload's health summary instead;
the `config_drift` check (`status` warn, or unknown when the persisted config could not be read) also reports only the aggregate — how many live settings diverge from the persisted layers a restart would boot from ([#29523](https://github.com/hivecommons/hive/issues/29523)) — while the per-field `config_drift:<field>` rows naming the live value and, when a persisted layer carries the field, the persisted value and the winning layer, plus a bare `config_drift` row with status `unknown` when the last pass could not read the persisted config, ride the authenticated status payload's health summary instead.


### GET /api/status

Dashboard aggregate status; `labelPresets[]` (`{key,label,description,labels[],states[]}`) lists the built-in label-filter presets for the Projects cards, led by `needs-human` whose `labels[]` are the effective hard-suppress labels plus `needs-signal`, the hold labels, `stage/071-needs-author` and the reporter-trust awaiting label (#12172);
`deepHealth.checks` includes `review_verdict_grants` while `review.external_verdicts` is enabled with no reviewer-role grant at all, or with any reviewer-role grant that leaves managed repositories uncovered even when another grant covers them; the detail names all-managed repositories when no reviewer-role grant exists, otherwise the drifting grants with their uncovered repositories, and the `@managed` fix;
accepts `?fields=a,b` for top-level selection and `?omit=repos` to drop heavy sections, and honors `Accept-Encoding: gzip`; `agents[]` includes busy-pane visibility fields (`kicksUndeliverable`, `busySince`, `lastTranscriptActivity`, `condition`, `conditionMessage`) when a Working pane cannot accept kicks;
a working agent also carries `agents[].run` — the live per-run line (#14576): `{since, elapsedS, costUSD, tokens, priced, tests, filesChanged}`, the estimated spend/tokens since the kick was delivered (`lastKickAt`, falling back to `busySince`) (delta of the token collector's per-agent cumulative figure;
`priced:false` when the agent has none yet), the last visible test-runner result (`pass`/`fail`/empty) and the last `N files changed` git summary (`-1` when none) parsed from the captured pane;
top-level `fleetRun` `{running, hourUSD, hourPriced, dayUSD, weekUSD, monthUSD, windowsPriced}` is the governor strip's rotating `running N · $X this hour / today / this week / this month` figure (#15614) — the hour is the rise since the top of the clock hour,
the wider windows are the daily cost ledger summed from 00:00 UTC today, Monday 00:00 UTC (ISO week) and the 1st 00:00 UTC plus the rise since the ledger's last snapshot,
`windowsPriced:false` when there is no ledger yet;
`sla` (fleet) and `repos[].sla` (per repo) carry the Delivery SLA block derived from the lifecycle timeline with no extra GitHub calls: `windows.{7d,30d}.{open_to_triage,kick_to_start,triage_to_start,start_to_pr,pr_to_merge,open_to_merge}` as `{p50_h,p95_h,n}` (hours,
nearest-rank; `kick_to_start` is the claim lag, kicked → claim, [#29504](https://github.com/hivecommons/hive/issues/29504)), `history[]` of up to 30 daily buckets `{day,start_to_pr_p50,pr_to_merge_p50,open_to_merge_p50,n_started,n_pr,n_merged}` persisted under `/data/sla-history.json`,
`stale_in_progress[]` (`{number,repo,started_at,age_h,agent}` — issues carrying `hive/in-progress` longer than the agent claim TTL with no linked PR), `stale_count`,
`merged_7d`, `claim_ttl_s` and, on the fleet block, the effective `targets` (`start_to_pr_h`, `pr_to_merge_h`, `open_to_merge_h`);
`repos[].roleCoverage[]` (`{role,covered,setting}`) says for each running agent role (enabled, not paused) whether it covers the repository, and `setting` names why when it does not: `paused` (the repository is paused) or `scope` (the role's own repo scope leaves it out); `repos[].coverageHeld[]` lists the settings that hold back writes without removing coverage (`open_prs:off`, `open_prs:workflow_only`, `auto_merge:off`); `repos[].lastProducerVisit` (RFC3339, the last producer visit a producer-class role's turn report recorded for the repository, absent when none is), `repos[].producerRotationSeconds` (the expected rotation window in seconds — a producer role's cadence interval times the repositories it covers, the widest window of the producer roles covering the repository — absent when no running producer role with an interval cadence covers it) and `repos[].producerRotationOverdue` (true once no producer has visited the repository within that window, one extra rotation of grace included, or it was never visited while the hive's producers visit other repositories; a paused repository and a hive whose producers report no visits at all are never flagged); each field is absent when empty ([#28769](https://github.com/hivecommons/hive/issues/28769));
`staleSince` and `repos[].countsStale` / `countsStaleSince` mark totals served from last-good figures — the previous enumeration (#13382) or the ForgeState cache's last-good counts (#13376);
`ci_failure_signals` `{count, last, kicks, unmatched}` is the webhook CI-failure signal store — distinct red (repo, head, check) signals retained, the most recent one `{repo, number, head_sha, check, conclusion, details_url, agent, at}`, webhook-triggered kicks/nudges since boot, and failure deliveries whose head matched no open PR;
`workflow_approvals` `{approved, denied, permission_errors, last}` counts the hive's approvals of GitHub-gated workflow runs since boot (#16603) — runs approved, runs refused by the trust policy (once per head), `403`/`404` refusals for want of `actions: write`, and the most recent decision `{repo, number, head, run_id, outcome, at}`;
`code_scanning` `{enabled, repos[], notices[]}` is the code scanning sweep's picture, absent while the sweep is off everywhere — per repo `{repo, security_url, checked_at, open_alerts, by_severity{critical,high,medium,low,note}, qualifying, below_threshold, excluded, tracked, tracked_closed, untracked, open_issues, filed, updated, closed, truncated, notice, notice_kind, error}`,
where `tracked` is open alerts listed on an open hive issue and `notice_kind` is `missing_permission` (the App lacks Code scanning alerts: Read) or `not_enabled` (see `docs/code-scanning.md`);
`hotspots` `{count, actionable, filed}` is the merge-hotspot advisor's one-line summary (files at/above the thresholds, those with a split recommendation, those with a modularize issue filed), absent when the advisor is not wired — details on `GET /api/hotspots`;
`writeback.dedupe` `{enabled, dedupe_same_item, dedupe_burst, rate_capped, hourly_cap, burst_items, burst_window_s, same_item_ttl_s}` is the write-back gate's content layer — the effective `writeback.dedupe.*` settings and the last-hour counts of writes held as `duplicate`, `burst` and `rate-capped` (each also listed under `GET /api/writeback/suppressed`);
`referenceRepos[]` `{full, tier, reference_tier}` lists `project.reference_repos` apart from `repos[]` — `reference_tier` is `read-only`, `issues`, `prs` or `issues+prs` (`tier` is the same value, kept for older clients) and an entry carries no ACMM, work-item or pause fields, since a reference repo is studied, not worked (#18021);
`config.gate_regressions[]` `{gate, previous, effective, source}` is the boot-time safety-gate regression list (#16438) — gates a previous runtime overlay on the PVC carried that the running config lacks or loosens (`review.require_labels`, `project.issue_filter.require_labels`, `project.paused_repos[<repo>]`, `writeback.per_repo[<repo>].mode`), empty on a healthy boot;
`config.drift[]` `{field, live, persisted, layer, path, also_set_by}` is the config-drift reconcile's verdict ([#29523](https://github.com/hivecommons/hive/issues/29523)) — live settings that differ from what the persisted layers (the boot-input config and the dashboard overlay) say a restart would run with. A row where a persisted layer carries the field names the winning value, the layer that carries it and the lower layers that also set it; the stripped-key direction — a live value no persisted layer carries, the shape a past overlay write that stripped the key leaves — carries only `live` (`persisted` and `path` absent, `layer` empty) and means a restart would silently run the default. `config.drift_unknown` is set when the last pass could not read the persisted config (never clean), and both are absent on a clean pass — the rows also ride `deepHealth.checks` as `config_drift:<field>` warns, and the Governor board renders them as its config-drift tile;
`ghRateLimits.agent_caps` `{fleet_cap, fleet_cap_set, window_s, agents: [{agent, cap, source: agent|base_agent|fleet, base_agent, calls}]}` is the GitHub API budget panel's per-agent proxy cap (0 = no cap) and the calls the proxy counted against it in the current sliding hour (`calls` is null for an uncapped agent, which the proxy does not count);
`api_budget_pacing` `{enabled, active, factor, effective_interval_s, burn_per_min, reason}` is the API budget pacing state (`governor.api_budget_pacing`), and `evalIntervalS` is the loop interval after pacing;
`merge_trains` ([#26263](https://github.com/hivecommons/hive/issues/26263)) repeats the effective hand-out mode as `enabled`, `threshold` and `max_wait_minutes` and lists per repository `trains`, `in_trains`, `outside_trains`, `uncompared`, `outside_waiting`, `withheld` and `deferred`, as of the last stage-tracker build (`generated_at`);
absent until one ran with the head comparison on. `perRepoCoverage` is the Overview's per-repo quality-coverage map (#28738): an object keyed by repo name — one row per watched repo, the keys spelled as `project.repos` spells them (a bare name, or `owner/name`), plus the primary repo under its bare name — `{coverage, target, lastMeasured, source, status, reason}`;
`coverage` is omitted when nothing could be read (that row carries `status` `unknown` and the `reason`, and the UI renders "no coverage reporting" rather than a guessed figure), `target` is the floor the tile's green/amber/red states are judged against (`HIVE_PER_REPO_COVERAGE_TARGET`, default 85), `lastMeasured` is RFC3339 and empty for the primary repo whose badge carries no timestamp, `source` is where the figure came from (the coverage badge, `hive-coverage.json from the hive-coverage branch (<tool>)` — the contract a repo publishes itself, tried first — `codecov.io`, or the CI run's URL), and `status` flips to `stale` once the figure ages past the 14-day freshness window; the primary repo's row reuses the same badge measurement `overviewCoverage` serves, so the two cannot disagree.
`laneHealth[]` ([#29294](https://github.com/hivecommons/hive/issues/29294), widened in [#29386](https://github.com/hivecommons/hive/issues/29386)) is the per-lane health verdict, one row per configured, enabled agent lane sorted by lane: `{lane, state, reason, since, failover, parity, nativeInFlight, standbyInFlight, detail}` — `state` is `healthy` or `degraded` (the lane's unavailability guards, the inference budget latch, provider headroom below the autoscale floor, or its native fleet down, fired for two consecutive published status cycles; two clean cycles recover it), `reason` names the guard (`provider-budget` or `provider-headroom`, the autoscale controller's vocabulary, or `agents-down` for the fleet) and is absent while healthy, `since` (RFC3339) is when the lane entered its state, `failover` is true when a degraded lane's `standby` block is enabled and opted into `failover_on_degraded`, so its queued work is offered to standby contributors, `parity` is true when a healthy lane's `standby` block is enabled and opted into `parity`, so its queued work is shared with standby contributors load-balanced against the native side, `nativeInFlight` / `standbyInFlight` are the lane's native/clanker split (native agents mid-turn, replicas included, vs standby tasks held), and `detail` is the sentence the Governor board's lane-health tile renders; the array is absent when the hive has no configured agents.


### GET /api/clankers/roster

The live Clanker roster behind the sidebar's **All agents** rows: `{ok, generated_at, count, mismatches, task_count, task_agents:[…], groups:[{role, login, count}], agents:[...]}`.
Built at request time from the websocket hub's connections and dispatched tasks (relay rows), the presence table (external rows) and the lane claim ledger, which decides what an external instance holds; it reads no status snapshot, waits on no status lock, builds no tracker and calls no forge, so it stays fast while `/api/status` is slow.
Work the hive's own ledgers know and no connection or heartbeat shows is a row too: an open scheduled turn (one item, `kind` `turn`, `source` `turn`, no number, and as `repo` the repository the turn focuses on when its worker names one) and a lane claim whose worker sends no heartbeat.
Each row carries `state` (`working`, `producing`, `remediating`, `reviewing`, `delivering`, `claiming`, `idle`, `connecting`), `lastSeen`, and per item `since`, `url`, `headSha`, `source` (`dispatch`, `ledger`, `presence`, `turn`) and, for an external row, `claimState` (`live` / `none`), `claimedAt`, `claimExpiresAt`, `claimHolder`.
When a heartbeat and the ledger disagree the ledger's item is shown and the row's `mismatch` says how.
`count` and `groups` are counted from `agents`.
The status payload's `clankerAgents` carries the same rows.
`Cache-Control: no-store`
