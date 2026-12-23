# Hive operator reference

[Contents](../operator-reference.md)

## Agent Go toolchain shim

Container images install `bin/go-wrapper.sh` as `go` in the runtime Go toolchain
and keep the real compiler beside it as `go-real`. When `HIVE_AGENT` or
`HIVE_AGENT_ID` is set, the shim blocks `go test`, `go vet`, and `go tool vet`
inside the hive pod and points agents to CI instead, because those commands can
read or mutate live `/data` state and have killed agent sessions. Human
operators can debug inside the pod by setting `HIVE_ALLOW_LOCAL_GO_TEST=1`; all
other Go subcommands pass through unchanged. The image also ships pinned
`govulncheck` and `gosec` for the sec-check lane; both load packages through
`go list`, which the shim passes through, so they work in an agent pane.

## Abandoned contributor PRs

An abandoned PR is a contributor PR the hive adopts to finish, either **in
place** on the contributor's branch or by **supersession** into a hive PR.
Operator **Adopt now** / `adoption/supersede` takeovers count with reason
`operator_takeover`; automatic adoptions carry `offline` or `unresponsive`.
A relay disconnect or failed task alone is not a PR adoption.

The adoption recorder deduplicates by repository and original PR: adopting the
same PR again does not increment the count. If an in-place adoption is later
superseded, its existing record gains `adopted_into_pr` rather than counting
again. A zero `adopted_into_pr` means adoption in place. Records also carry the
original `repo`, `pr`, `reason`, and timestamp `at`.

The dashboard **Contributors** tile shows **Abandoned N** in muted red only for
nonzero counts. Hover for the five most recent adopted PRs, newest first, with
the superseding PR (or “in-place”), reason, and timestamp.
`/api/status.contributorPool` exposes the historical `abandoned` total and
`abandoned_by_login` counts (lowercase login keys), including offline and
revoked profiles. `/api/contributors` exposes the underlying per-profile
`abandoned` and `abandoned_prs` data. These counters are independent of
Completed/Failed task counts and do not change contributor trust tiers.

## Forgejo contributor identities

`hive forge contributor-identity` manages `forgejo.integration.contributor_identities`
([#21072](https://github.com/hivecommons/hive/issues/21072)). Forgejo has no API
that creates an authorized integration, so create the user and the
one-repository integration with `forgejo admin user create` and
`forgejo admin user create-authorized-integration` first, then run the command
where the hive runs (it needs the config, the signing key and the Forgejo
token):

```sh
hive forge contributor-identity set -contributor alice -login alice-forgejo \
  -repo my-org/my-repo -audience <audience>   # validate, then write the config
hive forge contributor-identity check          # re-run the hub's checks
hive forge contributor-identity remove -contributor alice -repo my-org/my-repo
```

`set` mints a credential for the audience and runs the same `GET /user`
identity, one-repository and no-other-repository-push checks the hub runs; it
writes the config only when they pass. It never prints or stores the token,
and it does not edit the config for `check` (read-only) or until `set` is
given an audience. `remove` drops the mapping; revoke the integration in
Forgejo separately. To rotate, create a new integration, `set` its audience,
then delete the old integration. See
[Per-contributor Forgejo identities](../forge-app-setup.md#per-contributor-forgejo-identities).

A mapped per-contributor login now counts for claim and assignment, because it
names one person ([#21125](https://github.com/hivecommons/hive/issues/21125)).
It never counts for approvals, `lgtm`, automerge release or close-on-merge
trust, including on its own authored PR. The shared `contributor_login` stays
ignored for claims, exactly as before.

## Clanker MTTR and rework

Two stats describe how ClankeR (Contributor Relay) clankers finish their work
([#20604](https://github.com/hivecommons/hive/issues/20604)).

**MTTR** is the median time from the clanker's grab of an issue to the merge of
the PR it opened for that issue.

- The **grab** is the hub's task assignment of the issue to that clanker (the
  moment the `relay_task_assigned` audit row records). When the clanker was
  assigned the same issue more than once, the earliest assignment within the 30
  days before its PR was reported counts; with none recorded, the assignment
  of the task that shipped the PR counts.
- **Re-assignment:** when an issue moves from one clanker to another, the clanker
  whose PR merged gets the credit, measured from its own grab. The first
  clanker's grab never starts the second clanker's clock, and the first
  clanker's own PR (if any) counts for it only as closed.
- Only **merged** PRs count toward MTTR. A PR closed without merging, or one the
  hive adopted (see [Abandoned contributor PRs](#abandoned-contributor-prs)),
  is counted as `closed` and never enters the median.

**Rework** counts the times a clanker pushed again to its PR because of a
kickback:

- a **CI rework** is a new head pushed after a check finished red on the previous
  head (a red only on the base branch, a fork guard, or a shared-CI incident
  does not count);
- a **review rework** is a new head pushed while a review sent the PR back: a
  person's change request, or the review swarm's `changes_requested` verdict;
- one push that answers both counts once, as review;
- a kickback counts once: a GitHub change request keeps standing across pushes
  until the reviewer re-reviews, so after the first push that answers it, later
  pushes count only for a red CI on their previous head, until a new kickback is
  raised (a change request or a swarm verdict against the current head). A
  kickback withdrawn without a push is not counted;
- a head the hive pushed itself (an update-branch merge of the base on any
  path: the merge lane, the PR follow-up base sync, supersession, an operator
  merge request; or an in-place adoption push) is a **rebase**, never a rework.
  A red CI or a kickback that stood before the rebase still counts against the
  clanker's next push, until the rebased head's own CI is seen green (a stage
  pass that stops on a reason unrelated to CI leaves it unknown and keeps the
  owed red);
- a push nobody asked for (the clanker iterating on its own) is not a rework.

Each PR carries its CI and review rework counts. Per clanker, the stats give
the median and the mean reworks per merged PR, the mean for CI and for review,
and the CI and review totals.

**Windows.** Every stat is reported for all-time and for the last 30 days (by
the PR's merge or close time), each with its sample size `n` (`n` for MTTR,
`rework_n` for rework). When `n` is under 5 the value is still shown, with a
"low sample" hint (`low_sample` / `rework_low_sample`).

**Where it shows.**

- `GET /api/leaderboard` (public): each contributor row carries
  `clanker_stats` with the `all_time` and `last_30d` windows and `rework_since`.
  Aggregates only, absent until the clanker has a resolved PR. The dashboard
  Leaderboard shows MTTR and Rework columns.
- The public contribute page (`/contribute/leaderboard`, the **Rankings**
  table) shows **MTTR** and **Rework** columns after Abandoned, read from the
  same public `clanker_stats`. MTTR is the 30-day median time to merge (for
  example `3h 20m` or `2.1d`); Rework is the 30-day mean reworks per merged
  PR whose pushes were tracked (PRs from before `rework_since` are left out). The tooltip carries the all-time value, the CI and review split, and
  each window's `n`. Under 5 the value shows with a "low sample" hint; no data
  shows `—`; a window whose merged PRs predate rework tracking shows `—` with
  "Rework counted since <date>". Below 1100px wide the row reflows and MTTR and
  Rework take their own line, so the table never scrolls sideways on a phone.
  No per-PR detail appears there.
- `GET /api/contributors` (dashboard auth): a top-level `clanker_stats` object
  keyed by lowercase login, each with the same windows plus `prs`, the 20 most
  recent PRs (`repo`, `pr`, `issue`, `state`, `grabbed_at`, `resolved_at`,
  `mttr_s`, `rework_tracked`, `rework_ci`, `rework_review`). The Contributors
  tile shows the MTTR and rework per PR, with the recent PRs in the tooltip.
- The spoke heartbeat carries each contributor row's `clanker_stats` to the hub;
  `GET /api/hub/leaderboard` and the hub page show MTTR and Rework columns.

Per-PR rows stay on the authenticated contributors list, as `abandoned_prs` do;
nothing beyond public PR numbers and timings is recorded.

**Where the events come from.** The ledger at
`/data/contributors/clanker-resolution.json` joins events the hive already
records: the task assignment (grab), the verified PR on `task_complete` (the
task-run log's `pr_url`), the stage pass's observation of each PR head with its
CI and review state, the hive's own update-branch calls, the merged ledger
(merge), the audit log's `pr_closed` (close), and the abandoned recorder
(adoption).

**Backfill.** On the first boot with the ledger, the hive backfills from what it
still has: completed runs with a verified PR in the task-run log (and its one
rotated file), grabs from `relay_task_assigned` audit rows, merges from the
merged ledger, closes from `pr_closed` audit rows, and adoptions from the
contributor profiles. The audit log and the merged ledger keep 90 days, so
backfilled MTTR reaches back at most that far; a backfilled PR whose outcome is
unknown and that was reported more than 90 days ago is skipped. Rework is not
recoverable from history (no record kept the head sequence), so backfilled PRs
count toward MTTR only (`rework_tracked: false`) and rework is counted from the
ledger's creation, reported as `rework_since`.

A PR whose merge or adoption was recorded before the clanker reported it (a
slow relay, a fast merge) is settled when it is linked.

## Minimum required configuration

Most of `hive.yaml.example` is optional. The smallest config the hive will start
with (enforced by `Config.Validate`) is:

- **`project.org`** — the GitHub org the hive works on. Startup crash-loops with
  `project.org is required` if missing.
- **at least one repo** under `project.repos` (bare repo name; the org is
  `project.org`).
- **GitHub credentials** — one of `github.token`, `github.app_id` (App auth), or
  `github.forge`. Missing all three fails with
  `github.token, github.app_id or github.forge is required`.
- **at least one agent** under `agents:` (a bare `name: { backend, model }` is
  enough; defaults fill in the rest — see [agent-configuration.md](../agent-configuration.md)).

Everything else — `governor` cadences, `knowledge`, `notifications`,
`dashboard.auth_token`, gateways, `hub` — is optional and has working defaults.
A minimal `hive.yaml`:

```yaml
project:
  org: my-org
  repos: [my-repo]
github:
  token: ${HIVE_GITHUB_TOKEN}
  pr_detail_ttl_s: 1800
agents:
  scanner:
    backend: copilot
    model: claude-sonnet-4-6
```

## GitHub API quota — who is spending it?

Every hive exposes `GET /api/gh-rate-limits` behind dashboard auth. The payload
contains GitHub's core/search/GraphQL rate-limit windows, ETag cache counters
and fill level (`etag_cache.hits/misses/entries/bytes/max_bytes/max_entries`),
and a one-hour REST top-consumer list grouped by caller, method, and normalized
endpoint. `?top=N` sets the length of that list (default 10, at most 50), and
`?usage=1` adds the same hour summed per caller (`by_caller`). The admin MCP's
`github_api_usage` tool reads that view; see
[GitHub API usage](../admin-mcp.md#github-api-usage). Operators can collect a
hosted fleet view with:

```bash
make quota-report
# or:
bash src/scripts/gh-quota-report.sh --context hive-oke --top 3
```

For a single dashboard, use `--local <url> --token <dashboard-token>`; for saved
fixtures or CI-free formatting checks, use `--from-file <json>`. The command
prints one row per spoke plus the hub when available. The hub endpoint may lag a
spoke rollout; a 404 or other unavailable hub response is reported as
`endpoint-missing` without hiding spoke data. If none of the mounted/configured
dashboard-token candidates authenticates, the row reports `auth-required`; the
script does not forge `X-Hive-User` for localhost because the dashboard
middleware strips unproved identity headers unless the hub proxy proof is valid.

Interpret the top-consumer columns this way:

- `charged` counts REST requests that consumed core quota in the last hour.
- `not_modified` counts conditional `GET` requests answered from GitHub as
  `304 Not Modified` and replayed by Hive's ETag cache; these are useful signal
  but did not spend quota.
- `requests` is `charged + not_modified` plus any other observed responses.
- Any `rate_limited` entry, or any spoke below 10% remaining core quota, makes
  the script exit non-zero so it can be used as a smoke check.
- `etag_cache` counts free revalidations (`hits`) against charged fetches
  (`misses`). `bytes` is what the cache holds against its bound `max_bytes`,
  and `evictions` counts entries the bounds pushed out before anyone asked for
  them again. `bytes` at `max_bytes` with `evictions` climbing means the
  hive's repeat reads no longer fit and are being charged in full; raise
  `HIVE_GITHUB_ETAG_CACHE_MAX_MB` (see [env-vars.md](../env-vars.md)).

The known hot endpoint in hosted fleets is
`/repos/{owner}/{repo}/pulls/{number}`. It should be watched first when charged
usage climbs, because repeated PR detail refreshes can dominate the one-hour
window even when list endpoints are mostly free ETag revalidations.

Hosted spokes authenticate as their GitHub App installation and normally show a
5,000 requests/hour `core.limit` (`app/token` in the report). A 60/hour limit is
anonymous and means credentials were not applied. The hub must use the App or
installation identity too; do not configure a personal access token on the hub,
because one operator's PAT would become a shared fleet bottleneck and audit
liability.

Before reference, captured 2026-10-08 from the hosted fleet:

| Metric | Value |
|---|---:|
| Total charged REST requests/hour | 12995 |
| Hub endpoint | `endpoint-missing` |
| Top fleet consumer | `hive GET /repos/{owner}/{repo}/pulls/{number} 4259/9505` |
| Second fleet consumer | `hive GET /repos/{owner}/{repo}/issues/{number}/comments 1819/3298` |
| Third fleet consumer | `hive:enrich_pr_ci GET /repos/{owner}/{repo}/pulls/{number} 1157/2325` |

## OpenTelemetry: GitHub API spend and cache freshness

Hive emits OpenTelemetry spans and metrics for every GitHub call, the governor
eval cycle, the ForgeState cache, and each request the dashboard serves
([#13380](https://github.com/hivecommons/hive/issues/13380),
Phase 3 of [#13373](https://github.com/hivecommons/hive/issues/13373),
[#26076](https://github.com/hivecommons/hive/issues/26076)). Both
signals share one switch and are **off by default**; nothing is exported and
no behaviour changes until an endpoint is configured.

| Setting | Effect |
|---|---|
| `otel.enabled: true` (alias `tracing.enabled`) | Turns the pipeline on. Without an endpoint it stays a no-op. |
| `otel.endpoint` | OTLP/HTTP collector URL. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Standard OTel env var; used when `otel.endpoint` is empty. Traces and metrics go to the same collector. |
| `otel.headers`, `otel.service_name`, `otel.insecure` | Exporter headers, `service.name` resource attribute, plaintext HTTP. |

Spans:

| Span | Where | Attributes |
|---|---|---|
| `github.request` | Outermost layer of the GitHub HTTP transport chain (one per REST/GraphQL call, including ETag replays and pacer refusals) | `http.request.method`, `http.response.status_code`, `github.endpoint` (templated path, e.g. `/repos/{owner}/{repo}/pulls/{number}`; no ids), `github.repo`, `hive.caller` (REST caller tag, `unknown` when untagged), `hive.pacing_class` (`high` / `normal` / `low`), `github.cache_hit` (304 / ETag-cache served), `github.ratelimit.remaining`, `github.ratelimit.bucket` (`core`, `search`, `graphql`, …), `github.shed` (request refused by the pacer) |
| `governor.eval_cycle` | One per governor eval cycle | `hive.id`, `hive.acmm_level` |
| `governor.enumerate_actionable` | child of `eval_cycle` | items found |
| `governor.stage_labels` | child of `eval_cycle` | `hive.stage_labels.items`, `hive.stage_labels.writes` |
| `governor.kick` | child of `eval_cycle` | `hive.kicks.assembled`, `hive.kicks.review_delivered`; `agent.kick` children per dispatched agent |
| `governor.automerge` | Sibling of `eval_cycle` (the sweep runs on its own cadence) | `hive.automerge.seen`, `hive.automerge.merged`, `hive.automerge.skipped` |
| `dashboard.request` | One per request the dashboard serves, while the request log is open (`pkg/dashboard/request_log.go`) | `http.request.method`, `url.path` (query excluded), `http.response.status_code`, `hive.component` (`dashboard`); error status on 5xx. Any span started while serving (GitHub REST calls, governor work) parents to it |

GitHub calls made inside those spans attach as `github.request` children, so a
trace answers "which stage of which cycle spent the quota".

Metrics (OTLP, exported on the SDK's periodic reader):

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `github.requests` | counter | `caller`, `endpoint`, `status` | Every GitHub call; `status` is the HTTP code, `shed`, or `error`. |
| `github.ratelimit.remaining` | gauge | `bucket` | Last `X-RateLimit-Remaining` seen per bucket (unauthenticated 60/hour buckets are ignored). |
| `github.secondary_limit_hits` | counter | — | 403/429 responses GitHub flagged as secondary/abuse limits. |
| `forgestate.staleness_s` | observable gauge | `repo` | Seconds since each cached repo was last reconciled or patched. |
| `forgestate.drift` | counter | `repo`, `kind` (`issue`, `pr`) | Entries the reconcile pass found differing between cache and API. |
| `webhook.event_to_patch_ms` | histogram | `repo`, `writer` (`forgestate`, `cache_invalidate`) | Latency from webhook receipt to the cache patch being applied. |

Adaptive reconcile: `forgestate.reconcile_interval_s` is the base cadence. The
store stretches it from the latest `core` bucket observation
(`forgestate.AdaptiveInterval`): below 20% remaining → 2×, below 10% → 4×,
below 5% → 8×. Webhook patches keep the cache fresh in the meantime, and the
interval snaps back once the window resets. When a hive has not yet seen a
rate-limit header the base interval is used unchanged.

## Configuration blocks

Top-level YAML keys accepted by `config.Config`. Where a key has a dashboard control, the row names that Settings path first and the key is the file-level equivalent. A key with no row-level path has no dashboard control yet and is set in `hive.yaml`; see [Dashboard settings explained](../settings.md) for the control-by-control guide.

| Block | Purpose | Notes |
|---|---|---|
| `project` | Managed GitHub org, repos, primary repo, AI author. | Required for normal operation. |
| `project.agent_issue_decision_policy` | `resolve`. | `resolve` keeps Hive-authored issues from parking at `stage/045-needs-decision` for non-risk engineering questions (sequencing, naming, numbering, config shape, scope, approach A vs B); agents record `Decision taken by hive: …` and the relay downgrades to `stage/010-actionable`. The gate applies to the `issue`, `comment --needs-decision` and `label` paths alike; a typed `--step-kind` owner step always parks. `escalate` parks every Hive-authored `--needs-decision` request. Risk parks still require `Risk: <category>`. |
| `project.agent_issue_decision_policy` | `resolve`. | `resolve` keeps Hive-authored issues from parking at `stage/045-needs-decision` for non-risk engineering questions (sequencing, naming, numbering, config shape, scope, approach A vs B); agents record `Decision taken by hive: …` and the relay downgrades to `stage/010-actionable`. `escalate` parks every Hive-authored `--needs-decision` request. Risk parks still require `Risk: <category>`. Exception: a create whose Summary asks a maintainer or owner to decide, confirm or accept [always parks](../hive-open-issue.md#a-summary-line-that-asks-a-maintainer-parks-without-the-flag). |
| `project.filed_for_help_release_after` | empty. | Empty keeps an issue an agent filed without `--claim` refused to that agent until a maintainer releases it (the activity monitor's **Let \<agent\> work on this**, or removing the `hive:filed-for-help` marker by hand). A duration (`24h`) admits the filer's own claim once the issue is that old; `off` writes no marker, so self-filed issues are the filer's at once ([#23105](https://github.com/hivecommons/hive/issues/23105)). |
| `project.description` | empty. | One-line, plain-text summary of what the hive works on ([#24543](https://github.com/hivecommons/hive/issues/24543)): at most 200 characters, no line breaks, markup (`<`, `>`, backticks, `](`) or links (`://`, `www.`); config load refuses anything else. Served as `description` on `GET /api/contribute/status`; send it on the hub's `POST /api/hives/register` or heartbeat and the hub lists it on `GET /api/hives`. |
| `policies` | Optional git/local policy prompt source. | Hot-reloaded when configured. |
| `agents` | Agent definitions and behavior metadata. | Per-agent overlays may also live under `data.agents_dir`. Pause or resume an agent with **⏸ pause** / **▶ resume** on its card on the **Agents** page (the control for `agents.<name>.paused`), or edit the agent's tabs under **Settings → Agents**. |
| `governor` | Cadences, labels, sensing, health, budgets, inference gateways, trajectory review. | See notable fields below. Labels are edited on **Settings → Labels** (see [Label policy](../agent-configuration.md#label-policy-which-issues-agents-may-work)), budgets on **Settings → Budget**, thresholds on **Settings → Thresholds**, sensing on **Settings → Sensing** and logging on **Settings → Logging**. |
| `github` | PAT or GitHub App credentials and forge URLs. | Use one auth method. |
| `classifier` | Keyword or optional Jev smart classifier for lane routing, haiku/sonnet/opus tier selection, and triage. | Defaults to keyword-only with no network calls. See [Jev smart classifier](../jev-smart-classifier.md). |
| `notifications` | ntfy, Slack, and Discord webhooks. | All optional; see [notifications.md](../notifications.md). |
| `notifications.discord.rfc_channel_id` | empty (off). | Discord channel that receives RFC lifecycle notices (RFC issue opened, closed, or taken off hold and, in rich mode, RFC documents proposed or merged as pull requests) through `notifications.discord.bot_token`. Env override `HIVE_DISCORD_RFC_CHANNEL_ID`; see [RFC lifecycle notices](../notifications.md#rfc-lifecycle-notices-discord-bot). |
| `notifications.discord.rfc_format` | empty (= `line`). | RFC notice format: `line` or `card` (rich mode). `card` posts the transition text plus a Discord summary-card embed (with `rfc_threads: true` the post is plain text, no embed); malformed bodies fall back to the line, and a Discord 429 is retried (bounded) before the post counts as an error. Unknown values fail validation. See [rich mode](../notifications.md#rich-mode-the-designated-announcer-and-private-repositories). |
| `notifications.discord.rfc_threads` | `false`. | Rich mode: one Discord thread per RFC. |
| `notifications.discord.rfc_announcer` | `false`. | This hive is the designated announcer for `rfc_channel_id`; rich mode posts nothing without it. |
| `notifications.discord.rfc_backlink_comment` | `false`. | Parsed only; a later change comments the thread link on the RFC. |
| `notifications.discord.rfc_include_private` | `false`. | Authorizes posting RFCs from private repositories. Without it, private repos and repos whose visibility cannot be resolved are not posted, in every mode. |
| `dashboard` | Web UI port, snapshots, auth token, frame allowlist, authorized users. | `auth_token` can come from `HIVE_DASHBOARD_TOKEN`. |
| `skills.default` | Registry skills every agent gets on every kick, before its own `skills:`. | Default empty. Hive-wide, so agents a level pack adds later get them too. See [skills.md](../skills.md#default-skills-for-every-agent). |
| `agent_sandbox` | Podman-rootless sandbox launcher for hub/pod agents (`pkg/sandbox`). | Opt-in and **two-gate**: this block's own `enabled: true` sandboxes nothing by itself — each agent also needs `sandbox.enabled: true` under `agents.<name>`. The dashboard's Security tab writes only this global flag, so enabling it there alone can leave every agent unconfined — but the tab now shows this: `security.sandboxWarnings` in `GET /api/config/governor` carries `config.AgentSandboxGateWarnings`'s diagnosis (also logged at WARN at boot/reload), rendered both in the page's coherence-warnings box and inline under the toggle, naming the still-unconfined agents and the fixing key (#4918). See [sandbox-isolation.md](../sandbox-isolation.md) and the [getting-started confinement section](../getting-started.md#where-agents-actually-run-read-this-before-l3). |
| `repeat_failure` | Monitor-only check that notices an agent repeating the same failing shell command ([#14550](https://github.com/hivecommons/hive/issues/14550)). | **Off by default** (`enabled: false`); while off Hive collects no command records and adds nothing to an agent's environment or home. `threshold` (5) failures of the same command with the same result within `window_s` (600) raise a note; `no_data_after_s` (900) is the "not receiving data" safeguard; `exclude` (default `gh pr checks`, `gh run watch`) lists command prefixes that fail by design while waiting. Raw command records live in a per-agent file (`~/.hive/repeat-failure/records.jsonl`, directory 0700, file 0600) that Hive collects at least every 30 s by renaming it first, scrubs with the log scrubber and deletes; only scrubbed text is kept. While on, backends that run commands in a fresh bash get `BASH_ENV` (a Hive-owned script in that directory, chaining any existing `BASH_ENV`) and `SHELL=/bin/bash` at launch, which moves bob from dash to bash; see [the shell route](../agent-configuration.md#repeat-failure-check-the-shell-route-repeat_failure). Turning it off removes the script at the next launch. While on, each agent's dashboard row shows the check state (on, not available for this backend, not receiving data) and the repeating-failure note; see [Agents](../dashboard-sections/workflow-and-agents.md#agents) and the [repeated-failure table](../backend-support-tiers.md#repeated-failure-check). Never pauses an agent. |
| `data` | Metrics, logs, session, agent overlay and Nous (`data.nous_dir`) directories. | Defaults are `/data/...` in containers. |
| `nous` | Nous (Experiment Lab) runtime knobs: gate poll interval, dispatcher, dependency fetch allowlist. | Durable Nous state is under `data.nous_dir`, not here. |
| `knowledge` | Wiki layers, vaults, git/document sources, connectors (`knowledge.connectors`, see [knowledge-connectors.md](../knowledge-connectors.md)), primer, curator, bead synthesizer. | Disabled unless `enabled: true`. |
| `hub` | Hub/spoke hosted-hive metadata. | Usually provisioner-owned. |
| `hive_id` | Stable spoke identifier. | Usually provisioner-owned. |
| `acmm_level` | Current ACMM pack level. | May be set by hub/dashboard. |
| `quality` | Optional quality-lane capabilities. | `formal: true` enables agent-authored Spin models only at ACMM L5/L6; see [Formal verification](../formal-verification.md). |
| `runs` | Long-running run settings: `runs.external.flue`, the report-only external-execution binding pilot, and `runs.external.omp`, the OMP workbench host behind the same adapter. | Both default OFF and independent. `enabled: true` with no `mode` runs in `shadow` (persists admissions, observes, never starts external work); `mode: report-only` dispatches. Flue dispatches to a runtime at `endpoint` pinned to `workflow_version` and needs a build with the `extwork_flue` tag; OMP offers work over the contributor relay to a workbench peer declaring `ext-exec/omp` whose declared version matches `workflow_version`, and needs the `extwork_omp` tag. Neither host receives a repository credential, dashboard token, or publication tool; OMP (tier T3) is additionally refused any write-capable stage. See [External workflow admission](../design/external-workflow-admission.md). |
| `auto_merge` | The App self-merge sweep: whether and how the Forge App merges its **own** CI-green PRs. | Default ON, but inert below `acmm_level: 6`. See [App self-merge sweep](#app-self-merge-sweep-auto_merge) below. |
| `issues.close_on_merge` | `true`. | When a PR merges that was authored by Hive or a trusted author, or that Hive itself merged (the merge actor is the configured Hive identity, resolved from `merged_by` or a PR detail lookup when cached metadata omits it; [#15148](https://github.com/hivecommons/hive/issues/15148)), and closing keywords or Hive claim metadata show it fixed an open issue, Hive comments `Fixed by #<pr> (merged <sha>). Closing. Reply /reopen if the problem persists.` and closes the issue as `completed`. Claim metadata alone (a branch named after the issue, a claim-ledger row or a covered-by-PR comment) is not enough when the PR names the issue only with a non-closing reference such as `Refs #N` (result `skipped`, reason `refs_only`) or claims to close a different issue and names no closing keyword for this one (reason `closes_other_issue`, [#25335](https://github.com/hivecommons/hive/issues/25335)); see [Close-on-merge](../hive-merge.md). Issues labelled `needs-reporter-confirmation`, `epic`, or `needs-human` stay open: Hive comments that the fix merged, adds `hive/likely-done`, and waits for `/fixed` or more instructions. Both comments carry `<!-- hive-close-on-merge -->`, Hive's already-handled marker: an issue with that comment is never closed on merge again, so `/reopen` after a Hive close sticks. An issue reopened after the PR merged stays open even when GitHub's closing keyword, not Hive, closed it: before closing, Hive reads the issue timeline since that PR's merge, and a `reopened` event by anyone but Hive (including `github-actions[bot]` from `/reopen`) skips the close and posts one comment carrying `<!-- hive-reopened-after-merge pr=<pr> -->`, so later sweeps skip that PR without rereading the timeline. The marker is per PR: a different PR that merges after the reopen can still close the issue. If the timeline cannot be read, Hive leaves the issue open and retries on the next sweep. An issue that has an open sub-issue (GitHub's `sub_issues_summary` on the issue Hive already reads, so no extra request) gets none of this: no `Fixed by` comment, no awaiting-confirmation comment, no `hive/likely-done` and no close; the result is `skipped` with reason `open_sub_issues`, the issue stage sweep's own merged-PR close skips such a parent too, and the parent closes through the [decomposed-parents sweep](../labels-and-control-signals/stage-labels.md#decomposed-parents--closed-by-their-children-never-stalled) once every sub-issue is closed. On the default branch GitHub itself closes an issue named by a closing keyword the moment the PR merges, which Hive cannot prevent. |
| Issue↔PR link safeguard | Always on with issue stage and claim-label sweeps. | GitHub shows its issue-list PR icon only when a default-branch PR body contains a closing keyword. When Hive sees a Hive-authored default-branch PR covering an issue and the PR body does not say the issue stays open, Hive appends `Fixes #N` to that PR body. Existing Hive-authored default-branch PRs that used `Refs #N` but are recorded by Hive stage/claim metadata as the implementation PR are retrofitted once with the same closer and `<!-- hive:issue-link-fixed -->`; human-authored PR bodies are never edited. If the body says `Part of #N` or otherwise leaves the issue open, Hive does not add a closer; it posts one stage-entry comment on the issue with the PR link and explains that GitHub will not show the icon without a closing keyword. Non-default-branch PRs get the same issue comment. |
| `issues.close_on_merge_backfill_interval` | `1h`. | How often Hive scans open issues carrying Hive PR-linkage signals (`stage/040-covered-by-pr` or the retired `🐝 covered by PR`, `hive/likely-done`, claim/covered comments, or timeline PR references) and applies the same close-on-merge policy to PRs that merged before the current process saw them. |
| `issues.close_on_merge_interval` | `10m`. | How often the close-on-merge **ledger sweep** walks every merged-PR claim in the duplicate-PR claim ledger. Passes in between (every governor eval cycle and manual rescan) only look at claims whose PR merged since the last full walk, so a fresh merge still closes its issue on the next pass without re-reading the whole ledger ([#11778](https://github.com/hivecommons/hive/issues/11778)). Both the ledger sweep and the backfill pause while the GitHub API budget mode is not `normal`; Hive logs one line on each pause and resume. Env override: `HIVE_CLOSE_ON_MERGE_INTERVAL` (Go duration). |
| `dedupe.advisory_autoclose` | `true`. | The close-on-merge backfill works the dedupe agent's advisory checklists itself ([#15754](https://github.com/hivecommons/hive/issues/15754)): for every open hive-authored issue whose body opens with `<!-- hive:dedupe-checklist repo=… -->` it ticks each `- [ ] #N …` task line whose #N is closed or merged (one body edit per sweep, idempotent) and, once every line is ticked, comments `All N items resolved (#a closed, #b merged …) — closing this advisory.` and closes the issue as `completed`. A checklist with open items expires after seven days. The Activity Monitor never parks an advisory at 045 regardless. `false` leaves checklists untouched (they still expire). Env/dashboard: yaml-only. |
| `issues.close_on_merge_recheck` | `24h`. | How long a merged-PR claim keeps its settled close-on-merge verdict before the ledger sweep re-verifies it against the API. Once a sweep reaches a final verdict for a claim — issue closed, already closed, Hive marker present, awaiting confirmation, untrusted author, reopened by a person, open sub-issues (`open_sub_issues`), or PR not merged — it stamps `close_on_merge_settled_at` on the claim and later sweeps skip the claim with no API call until this window elapses. Transient failures (issue, timeline or comment reads/writes that errored) never settle and retry on the next sweep as before. The marker follows the claim while the same PR claims the issue and resets when a different PR takes it over. Env override: `HIVE_CLOSE_ON_MERGE_RECHECK` (Go duration). |
| `issues.reporter_confirmation` | `false`. | Legacy opt-in switch for hives that want every human-filed bug-family issue to wait for reporter verification before close. Leave false for the default close-on-merge policy; add `hive: needs-confirmation` to an individual issue when only that issue needs the gate. `hive: reporter-confirmed` and `hive: close-on-merge` remain accepted legacy bypasses. |
| `issues.sha_hold_trusted_label` | `needs-sha`. | Label the SHA-hold sweep applies to an outside reporter's `kind/bug` without a commit SHA. The label keeps the issue out of agent work until it is removed. Owners and maintainers (author association in `project.issue_filter.reporter_trust.trusted_associations`, default OWNER/MEMBER/COLLABORATOR), the hive's own accounts, issues whose body names concrete repo file paths (self-attested, never checked to exist: a reporter can write one to skip the gate), and issues carrying `sha-waived` are exempt and never get it (#18866). Set to `hold` to restore the hard hold for every reporter. |
| `issues.lift_hive_hard_suppress` | `true`. | Runs the hard-suppress reconcile (#12002). Only labels whose newest event is a `labeled` by the App bot qualify; `hold` also needs the `<!-- hive:sha-hold -->` notice. When a `blocked` issue names PR or issue blockers, all must settle. Only a markerless `blocked` or SHA `hold` can lift because a cross-referencing PR in one of the hive's repos, authored by the App bot or `project.ai_author`, merged after the label was applied. A markerless `blocked` can also lift when all its native blockers close. Hive posts one `<!-- hive:hard-suppress-lifted -->` note. Skipped with the other unstick steps when the API budget is critical. |
| `issues.hard_suppress_reconcile_interval` | `30m`. | Minimum time between hard-suppress reconcile passes. |
| `issues.rfc_existing_check.enabled` | `false`. | Triage existing-coverage check (#13575): new open issues labelled `rfc`, `enhancement` or `kind/feature` get one comment that lists the existing settings that may already cover the request. Each setting links to Settings with the search set to its key. The comment carries `<!-- hive:rfc-existing-coverage -->` and is never posted twice. The check never labels or closes issues. Tuning keys are `post_when_nothing_found`, `labels`, `max_matches` and `max_age`; see [Triage: does this RFC already exist?](../settings.md#triage-does-this-rfc-already-exist). |
| `issues.write_for_floor_tier` | `false`. | Write the work items agents file for contributors so the weakest model contributors use can finish them on the first try. The filing kicks get, in `${WRITING_GUIDE}`, the models contributors ran in task mode in the last 30 days (backend, model and effort, cleaned, with run counts, verified-PR rate and failure rate; at most 10, most runs first, with up to 3 places kept for models under 5 runs, which read `too few to judge`), or a request to write for a small, weak model when there were no runs or the list is not available, plus a writing checklist that is always required: the rates can only ask for more detail, never less. The issue relay includes a `hive:written-for-models` marker on each new work item plus a short "Missing for a weaker model" note when it lacks file references, tests or an out-of-scope section. The relay always files the issue; nothing is refused. It changes how issues are written, never who may take one. Settings → General, which also lists the resident issue-writing agents and their models, or the admin MCP `governor.general_settings`. See [Writing issues for the weakest model contributors use](../agent-configuration.md#writing-issues-for-the-weakest-model-contributors-use-issueswrite_for_floor_tier). |
| `runs.triage.prior_art.enabled` | `true`. | Prior-art gate (#13575): before any agent claims a feature / RFC / epic issue, the scheduler searches knowledge beads, the Settings index, merged PRs (12 months), closed issues, docs and code for the issue's key terms, plus past review verdicts, findings, sentinel hits and beads from the portfolio search index when `search.enabled` is set (#14639). A human-filed issue whose best finding reaches `runs.triage.prior_art.threshold` (default `70`) is parked at `stage/017-possible-existing` with one `<!-- hive:prior-art-gate -->` comment quoting up to `max_findings` (default `5`) findings and the two replies (`/hive decision proceed — <gap>` / `/hive decision exists`); a clanker-filed one is parked the same way and closed `already-exists` after `bot_close_ttl` (default `72h`) with no reply; a hive-filed one is never parked (findings note only). `kinds` (default `feature, rfc, epic, enhancement`) picks the gated kinds; `max_parks_per_cycle` (default `5`) bounds one cycle. See [Prior-art gate](../spektacular.md#prior-art-gate). |
| `contribute.help_links` | Defaults to Hive contributor docs, the Hive issue tracker, and the Twitch live stream. | Up to 5 `{label, url}` links shown on `/contribute` Onboarding, Operations, and printed once by relays on connect. URLs must be absolute `http://` or `https://`; labels are plain text and length-capped. Prefer the Hive Commons Discord redirect (`https://hivecommons.dev/discord`) over channel URLs for contributors who may not already be server members. |
| `contribute.max_parallel_fixes` | `2`. | Ceiling on how many stage-072 `fix-pr` sub-sessions one relay connection may run beside its primary session ([#12436](https://github.com/hivecommons/hive/issues/12436)). The cap is per relay connection, so a contributor running several relays can hold that many on each ([#25905](https://github.com/hivecommons/hive/issues/25905)). The relay advertises its own count (`max_parallel_fixes`, from `HIVE_MAX_PARALLEL_FIXES`); the hub clamps it to this. A relay that advertises no `parallel_sessions` always has capacity 1 (preempt mode). Fixes beyond capacity queue server-side and are served before new work. Settings → Hub → Fix budget. |
| `contribute.max_relay_connections` | `50`. | Cap on contributor relay WebSockets the hub holds at once, counting sockets still authenticating as well as authenticated ones, so it also bounds unauthenticated sockets (audit F9). A dial past it is refused with `503 too many WebSocket connections (cap N, contribute.max_relay_connections)`. Raise it before a growing relay fleet (or a relay autoscaler) reaches it. `0`/unset uses `50`; values above `1000` are clamped to `1000`. Read on every dial, so a change applies to the next connection. The shutdown drain stays bounded by its 2s budget whatever the cap. YAML only ([#26297](https://github.com/hivecommons/hive/issues/26297)). |
| `contribute.min_focus_window` | `30m`. | Preempt mode only: after a preempted primary task resumes, the hub does not preempt that contributor again until it has run uninterrupted for this long. Settings → Hub → Fix budget. |
| `contribute.relay_lane_rework` | `true`. | An idle relay that holds an issue-lane role (the scanner, for one) is handed the PR rework its lane offers (`source: rework_author_owned` on `GET /api/contribute/role-work`) before it is answered `no_matching_work` ([#26249](https://github.com/hivecommons/hive/issues/26249)). The row is put in the fix queue and handed out as an ordinary `fix-pr` task, so push access, the one-fixer rule against lane claims, holds and the PR's live state are all checked as for any queued fix. `false` leaves that rework to workers polling the REST lane. Edited in `hive.yaml`. |
| `contribute.rework_takeover` | `true`. | Whether that rework may go to a relay of a login other than the PR author's. On: any contributor's relay that holds the role and can deliver the fix (it can push the PR's branch with its own login, or `hub.contribute_fix_lent_push` lends the task a key) may take it, and the board names that contributor as the holder. Off: lane rework is handed only to the author's own relays. It does not change which PRs the lane offers (this hive's owners' PRs only) and does not change `hub.contribute_fix_lent_push`. Edited in `hive.yaml`. |
| `contribute.rework_author_first_window` | `10m`. | First refusal for the author: while one of the author's own relays is online, a PR returned less than this long ago is kept for them; after it, or when no relay of the author is online, any relay that may take it is handed it. Go duration. Only read when `contribute.rework_takeover` is on. Edited in `hive.yaml`. |
| `contribute.rework_requeue_max` | `3`. | How many times one PR head is put back in the fix queue after its delivery was lost (a hub restart, a revoked dispatch, a relay that dropped). Was a constant. Edited in `hive.yaml`. |
| `contribute.rework_requeue_interval` | `15m`. | The least time between two hand-outs of one PR head, for lost-delivery requeues and lane hand-outs alike; it also keeps a PR whose fix just finished out of the queue until the stage pass has seen the push. Go duration. Was a constant. Edited in `hive.yaml`. |
| `contribute.relay_rework_max_handouts` | `6`. | How many hand-outs one PR head gets in all, lost-delivery requeues and lane hand-outs to relays together, before relays leave it alone until the head moves (the idle answer then counts it as `rework_handouts_spent`). Never below `contribute.rework_requeue_max`. Edited in `hive.yaml`. |
| `contribute.hive_authored_rework` | `true`. | The pull requests this hive opened itself that wait in rework (`stage/070-fixing` and `stage/072-returned-to-contributor`: conflicting, a red check, changes requested) are offered to scanner workers, as `rework_author_owned` rows with `hive_authored: true` on `GET /api/contribute/role-work` and as `fix-pr` tasks to idle relays, instead of waiting for the one resident fixer ([#26253](https://github.com/hivecommons/hive/issues/26253)). Any contributor's scanner that holds the role and can push the branch may take one, whoever opened the PR. One worker per pull request: the resident fixer yields to a worker that holds the PR, and a PR the fixer is working is withheld. `false` restores the lane to this hive's owners' 072 rows and switches the fixer's half of the one-fixer rule off. It lends no credential and does not change `hub.contribute_fix_lent_push`. Edited in `hive.yaml`. |
| `contribute.rework_base_only_last` | `true`. | Inside one priority class, rework whose only problem is its base (a conflict or `needs-rebase`, no red check, no changes requested) is offered after rework with a defect of its own, so a worker is not spent on a rebase the next sibling merge undoes. Priority items still lead. With `auto_merge.pr_overlap.outside_trains_first` on (the default) a merge-train member of that kind that is not the front of its train is not offered at all until its turn, whatever this key says. `false` orders rework by age alone. Edited in `hive.yaml`. |
| `contribute.contributor_round_robin` | `true`. | New work (an unclaimed actionable issue, or PR rework nobody holds) is dealt in turn to the contributors (GitHub logins) that have an idle, eligible worker asking for it, on the relay path and on `POST /api/contribute/role-work/claim` alike, instead of going to whichever worker asks first ([#26265](https://github.com/hivecommons/hive/issues/26265)). An item that is another contributor's turn is reserved for it (at most one per idle worker of that contributor) and the asker takes its next candidate. Eligibility and the order of the items are not changed. Off: first to ask wins, as before. See [New work is shared round-robin across contributors](../clanker-hive-agent-roles.md#new-work-is-shared-round-robin-across-contributors). Edited in `hive.yaml`. |
| `contribute.round_robin_turn_pass_after` | `90s`. | The turn bound: an item reserved for the contributor whose turn it is stays reserved for at most this long, and a worker counts as idle and waiting for this long after it last asked. After it the turn passes on and the item is anybody's. Go duration, never below `10s`. Keep it above the workers' poll interval. Edited in `hive.yaml`. |
| `contribute.round_robin_continuity_window` | Unset: the value of `contribute.rework_author_first_window` (`10m`). | How long, from the moment a PR came back for rework, that rework is kept for the contributor who opened the PR or last worked it, while that contributor has an idle worker asking; after it the rework is shared in turn. Go duration. Edited in `hive.yaml`. |
| `variables` | Trusted variable resolver definitions. | Env-only substitution works without this block. |
| `classification` | Go-consumed subset of `hive-project.yaml`'s `classification:` block — today only `review_bots`, the external review-bot logins whose inline threads on hive-authored PRs the hive addresses and resolves itself. | Off unless `review_bots.logins` names a bot. The same key in `hive-project.yaml` is read when `hive.yaml` has none. See [review-bot-threads.md](../review-bot-threads.md). |
| `claims` | The worker-claim ledger ([#8380](https://github.com/hivecommons/hive/issues/8380)): who is on an issue right now, ranked human > agent > contributor > external, so a person can take an issue over from a hive agent or a relay contributor and the displaced holder is told to stop. | Default ON. `enabled: false` turns recording, enforcement and `/api/claims` off. `human_ttl_s` 4h, `agent_ttl_s` 2h, `contributor_ttl_s` 30m, `max_ttl_s` 24h; the owner can also set these four from **Governor Config → Features → Work intake & issue lifecycle → Issue claims** (a value of 0 or *Reset to default* uses the default; human, agent and contributor may not exceed the max), and a saved change applies without a restart to claims made or renewed afterwards while existing claims keep their expiry ([#10981](https://github.com/hivecommons/hive/issues/10981)); `comment: false` / `label: false` suppress the GitHub issue comment / `stage/020-claimed` label mirror (`label: false` also suppresses the `stage/030-pr-in-progress` start label an agent claim mirrors — formerly `claimed` / `hive/in-progress`, [#11841](https://github.com/hivecommons/hive/issues/11841)). A governor kick only *lists* the issues it names (30-minute hold, no comment, not a claim); the agent claim, with its comment, is recorded on the agent's first start signal on an issue — its own `hive-open-issue claim` request, a `hive-open-pr` request naming it, or a comment with an explicit start statement (`<!-- hive:start -->`, "starting now", an opening "Starting …" / "Implementing …"; see the [recognized forms](../hive-open-issue.md#comment)); a report-only comment (triage, verification, gate check, status), an explicit deferral ([#12387](https://github.com/hivecommons/hive/issues/12387)) or escalation, and any `label` request record no claim. `never_claim_labels` (default `[epic]`, case-insensitive; `[]` turns it off) names umbrella/tracking labels no automated producer may claim and no claim ever stages `stage/020`/`stage/030`; the same admission gate also refuses issues parked on a person (`stage/045-needs-decision`, `needs-spec`, …), `needs-human` and held issues. `escalate_after_claims` (default `2`, negative turns it off) counts those claims only: once one agent's last that-many claims on a free issue were followed by no linked PR, referencing commit, label or assignee change and no close/reopen, the issue is withheld from every kick, labelled `needs-human` and given one comment listing the claims, instead of being claimed again. A `hive/likely-done` issue an agent already started on after the merged PR (its verification) is withheld from kicks until a person comments, labels, assigns, closes or reopens it, so it is verified once rather than every cycle ([#10527](https://github.com/hivecommons/hive/issues/10527)). `contributor_grace_s` (default `900` = 15m; negative turns it off) withholds an issue filed by an owner, maintainer or this hive from the contributor lane for that long after it is filed, unless a person adds `help wanted` ([#18898](https://github.com/hivecommons/hive/issues/18898); yaml-only, see the [relay doc](../contributor-relay.md)). `reclaim_cooldown_s` (default `21600` = 6h; negative turns it off) keeps a relay contributor session off an issue it released without shipping — task failed, abandoned, or its lease revoked — while other contributors may retry at once after the short global failure cooldown; before it, a relay whose environment could not run a task took the same issue back every ten minutes, flapping its claim ([#13093](https://github.com/hivecommons/hive/issues/13093)). A relay's *disconnect* release (after the [#7838](https://github.com/hivecommons/hive/issues/7838) grace window), a revoked lease and a lease that aged out unresumed each release the issue claim on GitHub too — release marker posted, claim labels removed — so hive agents may claim the issue on the next cycle; `liveness_grace_s` (default `300` = 5m; negative turns it off) is how long a contributor claim may stand with nobody working it — **no live contributor connection for its holder**, or no holder session at all — before the hub's claim liveness reaper releases it through that same release path — the disconnect release needs the connection it tears down, so a relay killed with its socket, or a restarted spoke or hub, would otherwise leave the issue parked as `Claimed · @x's clanker`; a claim is released once its holder has been absent past the liveness grace or connected but not working the item past the shorter 2-minute idle grace, and a claim with no holder session (a legacy write, or one rebuilt from the forge marker or an assignment) is released once nobody has worked the item for that grace — a live relay task on the item or a live role-work lane claim counts as someone working it ([#26272](https://github.com/hivecommons/hive/issues/26272)); human and PR-held claims are never reaped, and a claim renewed inside the window restarts it, while a hive agent's claim is reaped once the runtime reports that agent stopped, failed or no longer defined for that long (no socket backs an agent claim; running, idle-between-kicks and paused all count as still there, and a lookup that cannot answer is not a verdict); `contributor_flap_threshold` (default `3`; negative turns it off) disconnect releases of one issue inside `contributor_flap_window_s` (default `7200` = 2h) put the issue in *contributor cool-off* for `contributor_flap_cooloff_s` (default `21600` = 6h): withheld from every contributor, immediately eligible for hive agents, work detail `contributor cool-off: N drops in W`; and `contributor_starvation_s` (default `14400` = 4h; negative turns it off) is how long contributor claims may keep hive agents off an issue with no PR before the claim becomes advisory and a hive agent may claim it anyway ([#13579](https://github.com/hivecommons/hive/issues/13579)). An issue labelled `blocked` (the review backlog's parking for a finding whose file exists only on an unmerged PR, or `hive-open-issue comment --blocked-on-pr`) is refused by the same admission gate until the tracked PR merges or closes. Driven from `hivectl claim` — see [hivectl.md](../hivectl.md#claim--unclaim--claims--issue-claims). |
| `removed_agents` | Persistent tombstones for deleted agents. | Dashboard/overlay-owned; do not seed casually. |
| `good_first_issue` | Hive-curated `good first issue` advertising: a 15-minute sweep scores open, unclaimed issues and gives the few that qualify GitHub's `good first issue` + `help wanted` labels and one welcome comment pointing at this hive's contributor relay. Not a hold — a hive agent starting the issue removes the label. | Default ON; `enabled: false` opts out. Silent until `dashboard.public_url` (or a hub-assigned dashboard URL) exists. See [Hive-curated good first issues](../good-first-issue.md). |
| `code_scanning` | Code scanning issues: an hourly sweep reads a repository's open GitHub code scanning alerts (CodeQL, OSSF Scorecard, Trivy, …) and files them as grouped `[governor] Code scanning: …` issues sized for one PR, at most `max_new_issues_per_run` (default `5`) per repo per pass, and keeps them in step: rows marked fixed/dismissed, issues closed when every alert is gone, never reopened. Keys: `enabled`, `interval` (`1h`), `min_severity` (`high`), `include_tools`, `exclude_rules` (adds to the default OSSF Scorecard repo-posture list; `!<rule>` re-includes), `max_new_issues_per_run`, and `repos.<repo>.*` overrides. | Default OFF; turn on per repo with `code_scanning.repos.<repo>.enabled: true`, or without editing `hive.yaml` from Settings → Features → **Code scanning issues**, `PUT /api/config/code-scanning` or the admin MCP `code_scanning.settings` operation (owner only, applied without a restart). Needs the App permission **Code scanning alerts: Read-only** (`security_events`); without it the dashboard shows a notice and the repo is retried every six hours. See [Code scanning issues](../code-scanning.md). |
| `decisions.delegate` | "Let hive decide": the activity monitor's Decide… › *Let hive decide* action has the hive decide an issue or PR parked at *Needs human decision* itself, as the owner's delegate under the owner-delegate policy, recording it as a human decision would be (`/hive decision`, park lifted, queue approval on a PR) with an audit marker. | Default ON (`enabled: true`); `enabled: false` hides the action hive-wide; `repos.<owner/repo>.enabled` overrides per repository. `llm.enabled` (default OFF) consults the owner-delegate decider model for items the rules leave at the reversible default, on the governor reviewer endpoint, or through the Claude CLI on a hive with no endpoint (`governor.reviewer_backend`); `llm.model` overrides the model. `effect_timeout` (default `30m`) is how long a recorded decision may go without its expected effect before a repeat click answers "decided, but it hasn't taken effect" with the plain reason and the next actions, and the hive posts one follow-up comment. `preview_budget` (default `3s`, `hive.yaml` only) is how long the *Let hive decide* preview waits for the forge before it answers "still reading" and the dashboard asks again, joining the one read in flight. Rails and policy in [Dashboard sections → Let hive decide](../dashboard-sections/activity-monitor.md#let-hive-decide). |
| `chat.grounded_answers` | Hive Chat grounded answers: a chat message that is not a bare command (`/agents stuck`, `/prs waiting on review`, "which agent completed last?") is answered by one read-only model turn over a capped snapshot of the hive state the dashboard already holds (agents, open PRs, actionable issues, decisions, governor, alerts, version), citing the items used or saying it does not have the data. Chat never takes actions on this path; every attempt is audited as `chat_grounded_answer`. | Default ON (`enabled: true`); `enabled: false` makes scoped questions answer with the command's usage instead. `model` overrides the governor reviewer model for the turn. See [Hive Chat](../dashboard.md#hive-chat). |
| `chat.config_assist` | Hive Chat config assist ([RFC #19788](../../../docs/rfc-19788-hive-chat-config-assist.md)): a verified owner's config-shaped chat message ("switch the reviewer to opus") gets one model turn that proposes a single agent config change as a card, which the owner applies or opens in the agent config dialog. A proposal may instead set one hive-wide field, `governor.explain_mode` or `backends.deny` ([#23516](https://github.com/hivecommons/hive/issues/23516)); its card lists the agents the change affects and applies through the governor or backends settings endpoint. `backends.allow` and every other hive-wide field are refused. The model never writes; every proposal, apply and undo is audited. | Default OFF (`enabled` must be set to `true`). `model` overrides the model for the proposal turn; empty falls back to `chat.grounded_answers.model`, then the governor reviewer model. Owner-only Settings panel under Features, Chat, Config assist (`GET`/`PUT /api/config/chat/config-assist`, audited as `config_chat_assist`). |
| `customers` | Customers: one profile per person built from what the hive already holds, kept in `/data/customers/people.json` (0600) with a rebuildable edge index in `/data/graph/customers.db`. Dashboard users and people added by hand are customers; anyone else is only a suggestion until accepted. Nothing it stores leaves the hive. Design: [customers](../design/customers.md). | Default ON (`enabled: true`); `enabled: false` (or `HIVE_CUSTOMERS_ENABLED=false`) opens no store, runs no sweep and hides the section. |
| `customers.inference` | Goal and satisfaction suggestions (see `customers`): the hive reads a customer's own issues, pull requests and approved mail, asks the model configured for meetings for candidate goals and a satisfaction level with the evidence behind each, and files them as suggestions for a person to confirm, edit or reject. A confirmed or manual value is never overwritten. | Default OFF (`enabled: false`) because it sends that text to the model; `enabled: true` (or `HIVE_CUSTOMERS_INFERENCE_ENABLED=true`) turns it on. Needs `customers.enabled` and a meetings model (OpenAI-compatible or Anthropic); budget about 40,000 tokens a day. |
| `customers.avatars` | GitHub pictures on the Customers list. The viewer's browser requests `https://avatars.githubusercontent.com/<login>` (no referrer) for each person with a confirmed GitHub login on screen; nobody known only by email is looked up anywhere, and the hive neither proxies nor stores pictures. See [customers](../design/customers.md). | Default ON (`enabled: true`); `enabled: false` (or `HIVE_CUSTOMERS_AVATARS_ENABLED=false`, or Settings, Features) shows initials and makes no request to GitHub. |
| `customers.hub_import` | Import of the real name, organization and country a confirmed customer entered on the hub and consented to share with this hive. The hive posts salted hashes of confirmed customers' GitHub logins (never a suggestion, never plaintext) hourly and on accept. A hub value shows "from the hub", outranks the GitHub profile and never overwrites a value set by hand; a withdrawal or three days without confirmation clears it. See [customers-hub-consent](../design/customers-hub-consent.md). | Default OFF; `enabled: true` (or `HIVE_CUSTOMERS_HUB_IMPORT_ENABLED=true`, or Settings, Features) also needs a hub registration. |
| `customers.profile_fill` | Fills a confirmed customer's empty real name, organization and location from their own public profile on the hive's forge (GitHub, GitHub Enterprise, GitLab, Gitea/Forgejo; by login) and the connected Linear workspace (member name only; by a confirmed email), and derives the country from the location. Never a suggestion, never over a value set by hand or from the hub; each field records its source (`github_profile`, `ghe_profile`, `gitlab_profile`, `gitea_profile`, `linear_profile`), login and fetch time, shown in the dashboard tooltip. Backfills existing customers (including dashboard users) a few per pass after it is turned on, refreshes weekly, runs on accept and on "Refresh from profiles". See [customers](../design/customers.md#profile-fill). | Default OFF (new periodic network lookups about people); `enabled: true` (or `HIVE_CUSTOMERS_PROFILE_FILL_ENABLED=true`, or Settings, Features) turns it on. `max_requests_per_hour` (default 60, at most 300) bounds all lookups; a pass runs every 15 minutes, looks up at most 20 people, stands down while the GitHub API budget is below normal, the secondary-limit caution window is engaged or the core bucket is low, and backs off 15 minutes to 6 hours after a rate-limit refusal. Independent of `customers.mention_search`. |
| `customers.mention_search` | Step E of Customers: when an owner accepts a suggested GitHub login, the hive makes one budgeted GitHub search (issues and pull requests that mention the login, and ones the login commented on, in the hive's own repositories) so the new profile starts with history beyond what the hive already holds. The results become `mentioned_in` and `commented_on` edges. Never run by the discovery sweep, and never for an email address. | Default OFF (`enabled: false`) because it sends the login to GitHub and spends shared API quota; `enabled: true` (or `HIVE_CUSTOMERS_MENTION_SEARCH_ENABLED=true`) turns it on. Needs `customers.enabled`. `max_requests_per_hour` (default 10, at most 60) bounds all accepts together; each accept spends at most 2 requests and keeps at most 60 results. It stands down while the API budget is below normal or the secondary-limit caution window is engaged. |
| `customers.enrichment` | Public affiliation (gitdm, crowd.dev) and activity (devstats) for confirmed customers, through the hivecommons/colony resolver. An affiliation is only ever a suggestion to accept or dismiss and never overwrites a manual or hub value; Forget erases enrichment. gitdm downloads public files and sends nothing about a person; devstats and crowd.dev send the GitHub login only. See [customers-enrichment](../customers-enrichment.md). | With Customers on, the master switch and gitdm default ON; devstats defaults ON only on a CNCF-project hive (a managed repo belongs to a CNCF project, per the public devstats repo list) and OFF otherwise; crowd.dev defaults OFF. An explicit `enabled: true` or `false` (hive.yaml, the `HIVE_CUSTOMERS_ENRICHMENT_*` env vars, or Settings, Features) always wins. `gitdm.refresh_interval` default `24h` (at least `1h`); `devstats.hourly_limit` default 30 (at most 120); the crowd.dev token is keystore-sealed at `crowddev.token_file`. |
| `governor.first_timer_welcome` | First-time contributor welcome: when a human whose GitHub `author_association` is `FIRST_TIME_CONTRIBUTOR`/`FIRST_TIMER` opens a PR, post one comment (per author per repo, marker `<!-- hive:first-timer-welcome -->`) that thanks them and invites them to run their own hive — profile, leaderboard, trust-tier progression, offline review-fix/rebase handling. Bots, `author/clanker`/`author/hive` PRs, drafts and known relay contributors are skipped. | Default ON; `enabled: false` opts out; `template_path` overrides the text. Silent without a public dashboard URL. See [Welcoming first-time contributors](../good-first-issue.md#welcoming-first-time-contributors). |
| `sla` | Delivery SLA targets (`sla.targets.start_to_pr_h`, `pr_to_merge_h`, `open_to_merge_h`, hours; defaults 4 / 24 / 72) the dashboard's Throughput section colours its Delivery SLA spans against. | Metrics are derived from the lifecycle timeline; no extra GitHub calls. Also editable from **Settings → Thresholds**. See [Delivery SLA](sweeps-and-operations.md#delivery-sla). |
| `sentinel` | Suspicious-activity alerts: flags open PRs (any author) that touch sensitive files or look like security overrides, privilege escalation, or codebase damage. | Default ON; observe-and-alert only. See [Suspicious-activity alerts](sweeps-and-operations.md#suspicious-activity-alerts-sentinel). |
| `search` | Portfolio search indexer (`search.enabled`, `max_index_bytes_per_repo` default 32 MiB, `max_memory_bytes` default 256 MiB, `retention` in months, default 24). Every 30 minutes it incrementally indexes review evidence bundles (verdicts, findings, sentinel hits), complexity snapshots, beads and knowledge facts into `/data/search`. | Default OFF: no goroutine and no `/data/search` directory. Text is scrubbed with `logscrub` before indexing; no ingest during the startup budget; documents are private (local-only) unless a repo is known public. Each rebuild also recomputes a report-only per-repo health score (`GET /api/repos/{owner}/{repo}/health`) from local review evidence, weighted by `search.health.weights.<component>` (defaults: `ci_pass_rate` 20, `time_to_merge` 15, `revert_followup_rate` 20, `review_verdict_mix` 10, `stale_issue_ratio` 10, `signoff_rate` 10, `dependency_freshness` 10, `security_doc_rot` 5); components with too little local data are `not_reported`, and the score is never read by ACMM, merge decisions or Governor priority. Only the first four components are computed today: `stale_issue_ratio`, `signoff_rate`, `dependency_freshness` and `security_doc_rot` are always `not_reported` because no local signal source is wired yet, so `search.health.stale_after` (default `60d`) and `search.health.security_doc_max_age` (default `365d`) are accepted but currently have no effect. The dashboard's [Search](../dashboard-sections/workflow-and-agents.md#search) section and the health badge on each Projects card read these two endpoints and stay hidden while search is off. YAML-only. |

### Agent-runtime blocks (`config.AgentRuntimeConfig`)

The keys the agent runtime owns — the part of Hive being carved out as **Crux** ([#13536](https://github.com/hivecommons/hive/issues/13536)) — are grouped in Go into two structs that `config.Config` and `config.GovernorConfig` embed with `yaml:",inline"`. The grouping is a code-organisation boundary only: every key keeps the position it has always had in `hive.yaml`, so no file needs to change and a `Save()` writes the same shape back.

| Struct | Embedded in | YAML keys (unchanged position) |
|---|---|---|
| `AgentRuntimeConfig` (`crux/config/agent_config.go`, aliased by `pkg/config`) | `Config` | `agents` (including the `agents.github_api_hourly_cap` scalar and the `agents.session_recycle` and `agents.cli_memory` blocks), `backends`, `providers`, `tool_approval`, `agent_sandbox`, `turn`, `repeat_failure`, `skills` |
| `AgentRuntimeGovernorConfig` (`crux/config/agent_config.go`, aliased by `pkg/config`) | `GovernorConfig` | `governor.watchdog`, `governor.litellm`, `governor.vllm`, `governor.llm-d`, `governor.bob`, `governor.trajectory`, `governor.kick_limits`, `governor.gateways`, `governor.rotation`, `governor.provider_budget` |

Go callers keep reading `cfg.Agents`, `cfg.Governor.Gateways` and so on through field promotion; only composite literals name the embedded struct (`config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: …}}`). `pkg/config/testdata/agent_runtime_golden.{yaml,json}` pins the parse of a representative file so the boundary cannot drift the schema.

## Notable fields

| Field | Default / behavior | Operator note |
|---|---|---|
| `data.nous_dir` | `/data/nous`. `HIVE_NOUS_DATA_DIR` overrides. | Durable root for all Nous (Experiment Lab) state: `governor/ledger.json`, `governor/principles.json`, `snapshots/`, `panel-config.json`, `gates/` (pending gate, owner decision, history). Legacy `/var/run/nous/governor` files are copied forward at boot when newer. Everything but `snapshots/` is in the owner spoke backup. See [experiment-lab.md](../experiment-lab.md#state-and-storage). |
| `nous.gate_poll_seconds` | `15` seconds. `HIVE_NOUS_GATE_POLL_INTERVAL` (Go duration, e.g. `30s`) overrides. | How often the hive looks for a new `<nous_dir>/gates/pending.json` written by the experiment agent, mirrors it into `GET /api/nous/gate-pending` and pings the owner once per gate. `GET /api/nous/gate-pending` also checks on demand, so this bounds only the ping latency. See [experiment-lab.md](../experiment-lab.md#gate-protocol). Editable under **Settings → Features → Nous / Experiment Lab**. |
| `nous.dispatcher` | `inline`. `HIVE_NOUS_DISPATCHER` overrides. Valid: `inline`, `sdk`. | How Nous drives model calls (RFC #11585 part 5). `inline` runs the campaign loop in-process through `bin/nous-runner.sh`; `sdk` is the legacy agent-SDK mode and stays selectable. Configs written before this key existed resolve to `inline`; a `NOUS_AGENT` already exported in the agent's own environment still wins inside the runner. An unknown yaml value fails validation; an unknown env value is ignored. See [experiment-lab.md](../experiment-lab.md#experimenter-role-and-engine-contract). Editable under **Settings → Features → Nous / Experiment Lab**. |
| `nous.fetch_allowlist` | `[github.com]`. `HIVE_NOUS_FETCH_ALLOWLIST` (comma-separated) overrides. | Exact lowercase DNS hostnames `hive nous-setup` may fetch pinned campaign dependencies from (RFC #11585 part 7). No wildcards, schemes, ports or IP literals — the same shape as `runs.spektacular.recheck.egress_allowlist`; an entry of another shape fails validation. An explicitly empty list denies every fetch; absent means the default. The hive exports the resolved list to `experimenter` agents so the setup step inside the agent pane enforces it. See [experiment-lab.md](../experiment-lab.md#pinned-campaign-dependencies). Editable under **Settings → Features → Nous / Experiment Lab** (saving an empty field writes the deny-all empty list). |
| `nous.artifact_repo` | Unset (mirror disabled). `repo` (`owner/name`), optional `branch` (default: the repository's default branch), `path` (default `campaigns`), `sync_interval_seconds` (default `300`, minimum `30`). `HIVE_NOUS_ARTIFACT_REPO` / `_BRANCH` / `_PATH` / `_SYNC_INTERVAL` override. | Optional GitHub artifact repository (RFC #11585 part 8). When set, the hive mirrors each finished campaign folder under `data.nous_dir` to that repository as a PR, using its own App identity (never the agent, never the owner token), with a filename denylist, secret scrubbing, size caps, exponential backoff and a skip whenever the API budget governor is not `normal`. A public destination is warned about, not blocked. Status under `GET /api/nous/status` → `artifact_repo`; owner `POST /api/nous/artifacts/sync` forces a pass. See [experiment-lab.md](../experiment-lab.md#optional-github-artifact-repository). Editable under **Settings → Features → Nous / Experiment Lab**. |
| `nous.observations` | `enabled: false`, `max_per_week: 5` (minimum `1`). | Opt-in filing of hive-state detector findings through the hub self-report relay. When enabled the detectors run once per eval cycle after the snapshot is recorded; at most `max_per_week` new observations are filed per rolling 7 days (ledger `observations-budget.json` under `data.nous_dir`, survives restarts), drops over budget are logged, and nothing is filed while a self-upgrade is draining. See [experiment-lab.md](../experiment-lab.md#filing-observations). Editable under **Settings → Features → Nous / Experiment Lab**. |
| `agents.<name>.engine` | `nous` for an agent whose `role` is `experimenter`; empty (and rejected if set) for every other role. Valid: `nous`. | Which experimentation engine (`pkg/nousengine`) an experimenter runs. Nothing else reads the field, so setting it on a strategist or scanner is a load-time error rather than a silent no-op. Editable in the agent dialog (General → Experiment engine). |
| `github.pr_detail_ttl_s` | `1800` seconds. `HIVE_GITHUB_PR_DETAIL_TTL` overrides for tests/experiments. | Reuses `GET /pulls/{number}` detail responses while the cheap PR list still reports the same `head.sha` and `updated_at`, and GitHub has resolved `mergeable_state`. |
| `github.etag_cache_max_mb` | `128` MiB. `HIVE_GITHUB_ETAG_CACHE_MAX_MB` overrides the file. Settings → Forge App → **ETag cache size (MB)**; applies without a restart. | Memory cap for the conditional-request (ETag / `304 Not Modified`) response cache every GitHub client in the process shares. Bodies are stored gzip-compressed, so a MiB holds several MiB of JSON. A cache that fills before its entries are revalidated evicts bodies other pollers are about to re-request, and those become charged fetches again — a 16-repo hive filled the former 64 MiB cap within hours and its hourly REST usage crept from ~2.6k back toward the installation limit. `GET /api/gh-rate-limits` → `etag_cache.bytes` / `max_bytes` and the **ETag cache** row under Debug → GitHub API budget show the fill level. `1`–`2048`; `0` restores the default. |
| `github.etag_cache_max_entries` | `8192`. `HIVE_GITHUB_ETAG_CACHE_MAX_ENTRIES` overrides the file. Settings → Forge App → **ETag cache entries**; applies without a restart. | Entry cap for the same cache, whichever bound is hit first evicts least-recently-used bodies. `0` restores the default. |
| `github.graphql_pr_batch` | `true` | Uses one paginated GraphQL query per repository scan to populate the PR detail cache and CI rollup cache, replacing most per-PR `GET /pulls/{number}` and `check-runs` reads. Set `false` to return to the REST-only scan path. |
| `github.graphql_pr_batch_page_size` | `50` | Page size for the GraphQL `pullRequests(first:)` batch. Values above GitHub's `100` maximum are rejected. |
| `github.app_signed_commits` | Unset (off). App-authenticated hives only; PAT-authenticated hives ignore it. Settings → Forge App → **Re-author agent PRs as GitHub-signed commits** (Owner role). | Opt-in for repositories whose ruleset requires signed commits (`required_signatures`). Agents commit with plain `git` in their pane and cannot sign, so without it every agent PR is unmergeable there however many approvals it has. With it on, the PR-request watcher re-authors the head branch before the PR opens as one commit created through the GraphQL `createCommitOnBranch` mutation with the App installation token — same tree, the agents' messages and DCO trailers as the message — which GitHub signs and shows as **Verified**, authored by `<app_slug>[bot]`. A reconcile pass (at most once a minute) re-signs the hive's own unsigned follow-up pushes on open App-authored PRs the same way. Falls back to the plain unsigned push (PR still opens; `signed_skipped` in the request's `.result.json` and a WARN in the hive log) for changes the mutation cannot express (executable bits, symlinks, submodule pointers), more than 20 MiB of content or 300 files, a head that moved mid-rewrite, or a head that already has an open PR. A person's commit or a merge commit in the range stops the reconcile with one `hive:signed-commits-blocked` comment. See [github-app-setup.md](../github-app-setup.md#signed-commits-on-agent-prs-app_signed_commits). |
| `governor.logging.kick_log_source` | `scrollback`. Also `transcript` or `auto`; unknown values mean `scrollback`. `HIVE_KICK_LOG_SOURCE` (when set to a valid value) wins over this key. | What per-kick logs (archives and the live full log) are built from: the tmux scrollback, the backend CLI's own transcript (Copilot CLI, Claude Code), or the transcript when a reader exists else the scrollback. Editable under **Settings → Logging → Kick log source**; applies to the next kick without a restart, and each log's header `source:` line (and the kick history page) shows which was used. See [agent-logging.md](../agent-logging.md#per-kick-log-history). |
| `governor.logging.read_scan_max_mb` | Unset: `64` MiB per read. | Lowers how many megabytes of log (counting decompressed bytes of compressed history) one `GET /api/logs/read` / admin MCP `log_read` call may scan; it can only lower the built-in 64 MiB bound, never raise it. A read that reaches the bound stops early, says so in `coverage` (`complete: false`, `stopped_reason`) and returns a `next_cursor` that resumes where it stopped. See [design/admin-mcp.md](../design/admin-mcp.md#log-read). |
| `governor.labels.automerge` | Defaults to `lgtm`. | Label applied when a merger/owner queues a PR for Hive auto-merge-on-green. With Prow's commit binding (prow-github-actions v3), Hive binds `lgtm` by also setting the `prow/lgtm` commit status (needs the App's `statuses: write` permission), and a queue-merge also applies Prow's `approved` label so Tide sees both labels it needs ([#25635](https://github.com/hivecommons/hive/issues/25635)); alternatively choose a distinct label such as `hive/auto-merge`. Distinct from the [App self-merge sweep](#app-self-merge-sweep-auto_merge), which needs no label and no human queuer. |
| `project.draft_first` | `false`. | Draft-first PRs ([#22937](https://github.com/hivecommons/hive/issues/22937)), hive-wide default. On an opted-in repo `hive-open-pr` (and the sandbox path) opens the agent's PR as a **draft** with a hidden `<!-- hive:draft-first -->` body marker, the kick tells the agent so, and relay contributors are asked to open theirs with `gh pr create --draft`. The hive marks a marked App draft ready for review (GraphQL `markPullRequestReadyForReview`) once its head has not moved for `project.draft_first_settle`, and the hub marks a contributor's draft ready when it verifies the task's `task_complete`, so the repository's full PR suite runs once on the finished head instead of on every intermediate push. It never marks a PR someone already moved between draft and ready, a person's draft, or an App draft without the marker. Drafts stay out of the merge, repair and review lanes until ready (`ready_for_review` dispatches the review); a draft-first draft ages for the stale-draft list from its last update, and is still offered as a stack prerequisite. Repos whose workflows do not skip drafts still gain: follow-up pushes happen before the PR is ready. Off is byte-identical: no draft, no marker, no prompt change. |
| `project.draft_first_settle` | `15m`. | How long a draft-first PR's head must stay unchanged before the hive marks it ready (a Go duration, `1m` to `24h`; anything else fails config load). The window restarts on every push and after a restart. |
| `project.repo_policies[].auto_merge` | effective `false` below L6; unset = `true` at L6 | Per-repo off switch. Switching to L6 turns this on for every active repo; owners can toggle repos afterward. `false` lets Hive open PRs for that repo but blocks all Hive merge paths (`hive-merge`, App self-authored sweep, and proxy-visible direct REST/GraphQL merge attempts). The dashboard repo-card switch persists this key and takes effect without restart; the admin MCP `repository.auto_merge` operation (owner only) sets it through the same endpoint. Switching off stops each merge lane at the next repository it reaches; a lane already working through that repository's pull requests can finish them. Switching on takes effect in the governor's sweep once the save is published to it, together with the other merge-policy settings saved from the dashboard or the admin MCP before it: when the save returns, or, if a governor cycle is running, by the end of that cycle. Every other setting the sweeps read (merge policy, sentinel and the rest) reaches them the same way. This needs the save to write the config file: a hive whose config has no file path (a development setup only) still sees the change in the governor's sweep at the next cycle. |
| `project.repo_policies[].label_driven` | Off (unset) for every repo. | Opt-in for repos whose maintainers accept and park issues with labels and their own bots (for example `needs-triage` → `triage/accepted`). On such a repo the un-park sweep posts no "What to reply" notice and never removes `needs-human`, `needs-decision` or `needs-direction` on a `/hive` comment alone; instead a trusted triager applying an approval label releases the issue and counts as human sign-off — see [Label-driven approval](#label-driven-approval). Editable from the dashboard: Settings → Repos → per-repo "Label-driven approvals (Prow-style)" (write or owner role), or the admin MCP `governor.label_driven` `repos` (owner only). Details in [maintainer-commands.md](../maintainer-commands.md#label-driven-repositories). |
| `project.repo_policies[].label_driven_approval_labels` | Unset: inherits `project.label_driven_approval_labels`. | Per-repo approval-label list; only read when `label_driven` is set. Editable from the dashboard sub-row of the repo's label-driven toggle, or the admin MCP `governor.label_driven` `repos` (owner only). |
| `project.repo_policies[].release_on_approve` | Off (unset) for every repo. | Opt in to the hub App creating the exact tag and GitHub Release from an eligible maintainer's `/hive approve` on a typed `kind=release` owner step. Immediately before creating it, Hive verifies target ancestry, tag absence, required checks, and any configured version source. Success posts the release URL, audits the write, and clears Hive's parking labels; refusal leaves the issue parked. Agents remain unable to run `gh release create`. |
| `project.repo_policies[].release_version_source` | Unset (version-file check disabled). | Optional repository-relative text file, for example `VERSION`, read at the proposed release target. Its trimmed value must match the proposed tag; a single leading `v` is ignored on either value. Invalid paths, unreadable content, and mismatches refuse the release while leaving the issue parked. Only used with `release_on_approve: true`. |
| `project.repo_policies[].review_event` | `comment` (also what unset means). | How the review relay posts a blocking swarm verdict on this repo ([#20137](https://github.com/hivecommons/hive/issues/20137)). `comment` keeps today's behaviour: a blocking swarm verdict is posted as a COMMENT, and PRs the hive did not open stay COMMENT-only. `request_changes` posts a recorded (dispatched, or reviewer-role) `changes_requested` or `reject` verdict on the PR's current head as a GitHub **Request changes** review pinned to that commit, on any author's PR (`request-changes` is accepted as the same value). With the reviewer App identity installed the change request is the reviewer App's. The relay dismisses its own change request when a later verdict on a newer head from the same perspectives does not block, and the automerge sweep dismisses it when a trusted merger (`merger` or `owner` in `dashboard.authorized_users`) approves the current head, on every opted-in repo, whether or not `auto_merge` or any automerge lane is on. Each dismissal is audited as `pr_review_dismissed`. The hive never posts APPROVE because of this setting. Any other value fails config load. See [github-write-surface.md](../github-write-surface.md). |
| `project.repo_policies[].draft_first` | Unset: inherits `project.draft_first`. | Per-repo override of `project.draft_first`, either way. |
| `project.repo_policies[].companion_repos` | Unset (no companions). | List of sibling repositories (`name` in the project org, or `org/name`) that this repo's tooling expects checked out beside it under the agent workspace root — for example a docs/website repo a spec tool registers at `<workspace>/<org>/<sibling>/…`. Contributor task prompts and resident-agent kicks carry a shallow-clone plan for each companion at `<workspace root>/<org>/<sibling>` (`$HIVE_WORKSPACE_DIR` for contributor agents, `$HOME/workspace` for resident agents), and agents are told that a tool reporting one of those paths missing means *clone it*, never park the issue. Self-references and malformed entries are dropped. See [running-at-level-6.md](../running-at-level-6.md#needless-parks). |
| `project.repo_policies[].max_open_held_prs` | Unset (no cap) for every repo. | Per-repo cap on open hive PRs still waiting on a human ([#13645](https://github.com/hivecommons/hive/issues/13645)). `0` means the default of `12`; a positive number is the cap. At the cap `hive-open-pr` refuses new PRs in that repo and PR-opening agents are told "repo at capacity: review or close existing PRs first". Needs GitHub App auth: under a PAT the cap cannot be enforced and the governor warns once ([#13739](https://github.com/hivecommons/hive/issues/13739)). See [Open held PR cap](v6-controls.md#open-held-pr-cap-max_open_held_prs).
| `project.repo_policies[].ignore_paths` | Unset, or an empty list: every path in the repo is in scope (the default, and byte-identical to the hive before this key existed). | Gitignore-style globs for paths that are **out of scope in this repository** even though the repository is watched ([#21574](https://github.com/hivecommons/hive/issues/21574)) — for a Flux GitOps monorepo that also holds personal app manifests, for example. Lanes skip ignored paths when listing files and building context (rule-document discovery and prior-art search), do not file an issue whose every cited path is ignored, and refuse a `hive-open-pr` request whose whole diff is ignored. Review is never narrowed ([#22244](https://github.com/hivecommons/hive/issues/22244)): a mixed PR's reviewer snapshot lists every changed file, with ignored ones marked `path_ignored`, and the dependency preflight checks the whole diff. A PR that also touches an in-scope path is allowed, so the list never changes an agent's claim or merge eligibility for real work. Syntax: a bare name matches at any depth, a pattern containing `/` is relative to the repo root, a leading `/` anchors a bare name, a trailing `/` names a directory, `*`/`?` do not cross `/`, and `**` does. Negation (`!pattern`) is not supported and is rejected. Safeguards: `.github/**` and root metadata (`README*`, `LICENSE*`, `SECURITY*`, `CODEOWNERS`, `CONTRIBUTING*`, `GOVERNANCE*`, `OWNERS`, `.gitignore`, `.gitattributes`, …) are never ignored, and a pattern that would match the whole tree (`**`, `*`, `/`, `**/*`, …) or one that matches a protected path is refused at config load and at save. Each distinct skipped set is logged once, naming the paths. Edit it in Settings → Repos → per-repo **Ignore paths** (`POST /api/repos/ignore-paths`, owner or repo write, audited as `repo_ignore_paths`), or in `hive.yaml`. See [settings.md](../settings.md#ignore-paths-per-repo).
| `project.repo_policies[].sentinel_sensitive_paths` | Unset: inherits `sentinel.sensitive_paths`. | This repository's own Sentinel sensitive-path list. It replaces the hive-wide list for this repository's pull requests only, so it can be stricter or looser, and a later change to `sentinel.sensitive_paths` does not reach it. An explicit empty list (`[]`) matches nothing, as the hive-wide key does. A blank pattern is rejected when the config loads. Set it in hive.yaml, in Settings → Security → Suspicious Activity → **Sensitive files per repository**, through `PUT /api/config/governor/security` (`sentinel.repoSensitivePaths`, owner only, audited), or with the admin MCP `sentinel.settings` `repo_sensitive_paths`; a blank or malformed glob is refused there, and clearing it returns the repository to the hive-wide list. Settings and the `sentinel.settings` preview name every repository with its own list. See [Suspicious-activity alerts](sweeps-and-operations.md#suspicious-activity-alerts-sentinel). |
| `project.repo_policies[].workflow_fence_scope` | Unset: inherits `auto_merge.contributor_lane.workflow_fence_scope`. | This repository's own contributor-lane workflow fence scope, `all` or `human_merge_paths`. It can be stricter or looser than the hive-wide value, and a later change to the hive-wide value does not reach it. `human_merge_paths` still keeps the full fence when the repository has no `auto_merge.human_merge_paths` entry. Any other value is rejected when the config loads. Set it in hive.yaml, in Settings → Features → Auto Merge → **Workflow fence scope per repository**, through `PUT /api/config/auto-merge` (`contributor_lane.workflow_fence_scope_repos`, owner only, audited), or with the admin MCP `auto_merge.update`; clearing it returns the repository to the hive-wide scope. `settings_read` section `auto_merge` returns the overrides as `contributor_lane.workflow_fence_scope_repos`. See [hive-merge.md](../hive-merge.md#contributor-lane-auto-merge). |
| `project.reference_repos` | Unset (none). | Repos **outside** the project the hive may *study* without managing them ([#18015](https://github.com/hivecommons/hive/issues/18015)) — the rare case of a hive whose deliverable is *about* another project, e.g. a CNCF TechDocs hive (authorized repo `cncf/techdocs`) assessing `hivecommons/docs`. Each entry is `owner/name` (bare names are rejected, as is any repo also in `project.repos`). Default tier is **read-only**: agents may `git clone`/fetch them unauthenticated over HTTPS and issue GitHub REST/GraphQL GETs; the proxy strips the hive's App token from every request to them and refuses every non-GET with a message naming `reference_repos`. The kick lists them under `📚 REFERENCE REPOS` so an authorized-repo item whose deliverables name one is treated as in scope (not out-of-scope/critical), and agents are told findings go in the deliverable inside the authorized repo, never as issues or PRs on the reference repo. The dashboard shows each as a minimal card with a `reference · <tier>` chip — no stats, no ACMM, no work items. The owner can add, change and remove entries in Settings → Repos → Reference repos (`PUT /api/config/reference-repos`, [#18136](https://github.com/hivecommons/hive/issues/18136)); a save is refused with the loader's or boot's own message — including a write entry with no usable credential — and otherwise takes effect without a restart. Private reference repos are not readable (reads are unauthenticated). Example: <br>`project:`<br>`  repos: [techdocs]`<br>`  reference_repos:`<br>`    - hivecommons/docs`<br>`    - hivecommons/hivecommons.github.io`<br>`    - {repo: hivecommons/hive, write: [issues, prs]}` |
| `project.reference_repos[].write` | Unset (read-only). | Per-entry write opt-in, any of `issues`, `prs`. The **only** writes it unlocks on that repo: open an issue; open a PR / push a topic branch; comment on an issue or PR the hive itself opened. Never: merge, push to the default branch, labels or assignees on others' items, reviews, closing others' issues — the proxy refuses those deterministically (`reference_repo` in the violations log). The write is sent with a credential GitHub honours for *that* repo, never the hive's own installation token: per `project.remote_write_identity` (below), the hive's App bot where the repo's owner installed the App themselves (a token minted on that installation, scoped to the one repo and the opted-in permissions), else the hive owner's connected GitHub account, or a `write_token_file` on a hand-written entry. Boot refuses (exit code 22) a hand-written write-mode entry with neither; a derived entry (below) is served read-only instead. Direct POSTs are used here, not the `hive-open-pr`/`hive-open-issue` relays, which only act on `project.repos`; a lane under `write_surface.enforce` therefore cannot write to a reference repo. |
| `project.reference_repos[].write_token_file` | Unset. | Path to a file holding a token (a maintainer PAT or fine-grained token) authorized for that repo; read on every use so a rotation needs no restart. Only meaningful with `write` on a hand-written entry; never consulted for a derived entry. Its `GET /user` login is what the proxy treats as "own item" for comments. File-only: the Settings editor shows a path the file set and keeps it across saves, but refuses to add or change one, since the path names a file on the hive host and a hosted hive's owner has no host access. |
| `project.remote_write_identity` | `bot` (also what a missing key means). | Whose name a write-tier reference repo's issues, PRs and comments carry ([#18516](https://github.com/hivecommons/hive/issues/18516)). `bot`: the hive's GitHub App bot on a granted repo whose owner installed the App themselves, else the owner's connected account, else read-only. `bot_only`: the App bot or read-only, never the owner's token. `owner`: the owner's connected account everywhere. Never widens a grant; an App installation alone grants nothing. Owner-only in Settings → Repos → Reference repos (*Post on other projects as*, `PUT /api/config/reference-repos/write-identity`); a value that would leave a hand-written write entry without a credential is refused. See [Whose name the writes carry](../agent-configuration.md#whose-name-the-writes-carry-projectremote_write_identity). |
| Derived `project.reference_repos` entries | Derived at boot, on every config reload and every `HIVE_REFERENCE_REPOS_DERIVE_INTERVAL` (default `10m`). | Write-tier (`issues+prs`) entries the hive builds from an open request issue in an authorized repo that carries `triage/accepted` applied by a person with write access to that repo, when the repo's bound workflow model declares `intake.referenceRepoFields` ([#18139](https://github.com/hivecommons/hive/issues/18139)). A label applied by a bot or App account grants nothing. Hand-written entries win on the same repo; a repo in `project.repos` is never derived; the credential follows `project.remote_write_identity`, with a read-only fallback and one marked comment on the request issue when there is none. Closing the issue or removing the label drops the entry on the next pass. Never written to the overlay or runtime config: `Config.Save` strips them. Not editable in Settings (`409` on an edit). See [Reference repos derived from an accepted request](../agent-configuration.md#reference-repos-derived-from-an-accepted-request). |
| `intake.referenceRepoFields` (workflow model, `spec.intake`) | Unset on every model except `cncf-techdocs-assessment@curated-2026.11.2` and later. | Rendered issue-form headings (the `### <label>` lines in a request issue body, not field ids) whose values name repositories in scope. A model without this list derives no reference repos, so a hive bound to `curated-2026.11.1` must rebind to 11.2 or later. Setting it changes the model's spec hash. See [workflow-models.md](../design/workflow-models.md#intake-hook-reference-repos-from-a-request-issue). |
| `intake.outOfScopeFields` (workflow model, `spec.intake`) | Unset. | Headings whose repositories are excluded even when also named under an in-scope heading. Only read when `referenceRepoFields` is set. |
| `HIVE_REFERENCE_REPOS_DERIVE_INTERVAL` | `10m`. Go duration; unset, unparseable or non-positive falls back to the default. | How often the hive re-lists accepted request issues between config reloads. Unchanged issues (same `updated_at`) cost no timeline or permission read; at most 50 labelled issues per repo per pass. |
| `referenceRepos[].derived_from`, `credential_state`, `credential_reason` (`/api/status` JSON) | Absent on hand-written entries. | `derived_from` is the request issue as `owner/repo#N`. `credential_state` is `write-tier` (installation found), `read-only` (no installation on the org; `credential_reason` names it) or `unresolved` (installation discovery failed on this pass; served read-only, nobody notified). These fields are `yaml:"-"` and never appear in a config file. |
| `project.label_driven_approval_labels` | `["triage/accepted"]` | Labels whose trusted addition approves an issue on every label-driven repo without its own list. Ignored by repos without `label_driven: true`. Dashboard: Settings → Repos → "Default approval labels"; admin MCP: `governor.label_driven` `approval_labels` (owner only). |
| `project.label_driven_trust_org_members` | `true` | Whether a public member of the repo's owning org who applies an approval label is trusted (Prow's own rule). Dashboard: Settings → Repos → "trust public org members"; admin MCP: `governor.label_driven` `trust_org_members` (owner only). |
| `project.label_driven_trusted_bots` | `["kubestellar-prow[bot]"]` | Bot logins whose label additions count as a trusted triager (Prow command bots relaying `/triage accepted`). `github-actions[bot]` is not in the default because it is the shared identity of every workflow in the repo, including ones triggered by untrusted events; operators whose Prow emulation runs as `github-actions[bot]` must add it explicitly per deployment. Dashboard: Settings → Repos → "Trusted bots"; admin MCP: `governor.label_driven` `trusted_bots` (owner only). |
| `project.label_driven_supersede_park_actors` | `[]` (off) | Automation logins (for example a lifecycle bot running as `github-actions[bot]`) whose park labels a later trusted acceptance supersedes on label-driven repos: Hive removes the label, says so in the release comment, and releases the issue ([#13605](https://github.com/hivecommons/hive/issues/13605)). Park labels added by people, by unlisted bots, or by a listed bot after the acceptance still block; `hold` is never superseded. Per-repo override: `project.repo_policies[].label_driven_supersede_park_actors`. |
| `config.refuse_gate_regression` | `false` | Safety-gate regression guard ([#16438](https://github.com/hivecommons/hive/issues/16438)). At boot the hive compares the effective config against any previous runtime overlay still on the PVC (`/data/hive.yaml.runtime`, an operator's `hive.yaml.runtime.bak`, `/data/hive.yaml.dashboard`) for `review.require_labels`, `project.issue_filter.require_labels`, `project.paused_repos` and `writeback.per_repo` modes. A gate the overlay carried that the effective config lacks or loosens — typically a boot from the ConfigMap seed after the overlay was moved aside — is logged once per gate as `WARN safety gate dropped: <gate> (was <value>) — effective config has <value>`, listed in `/api/status` under `config.gate_regressions`, and shown as a banner at the top of Settings. `true` makes it fatal: the hive exits (code 21) with the gates named instead of running with weaker gates. Set it in the overlay itself; the ConfigMap seed is the file the regression usually comes from. Legacy `/data/hive.yaml.bak` is not consulted — it is frozen at the rename and would warn forever about gates removed on purpose. |
| `auto_merge.allow_unprotected_base` | Deprecated no-op. | Accepted so older configs keep loading. `hive-merge` now merges into any protected or unprotected branch the App can write, subject to the CI-evidence gate and GitHub's own merge rules. |
| `auto_merge.no_ci_ok` | Empty by default. | Explicit repo list whose zero-CI merge-request verdict may pass; failing or pending CI evidence is still enforced. |
| `auto_merge.human_merge_pin_only` | Unset (off); enforced by the automerge sweep lanes and `/approve` (#16266), and by the `hive-merge` relay (#16265), which additionally requires the requested head SHA to match the PR head before and after fetching files. | Per-repo schema for `enabled`, `paths`, `kinds` (`action-sha`, `image-digest`, `version-pin`, `action-sha-ref`) and `trusted_authors`. Enabled entries require all three lists. The sweep does not refuse or label (`needs-owner-merge`) a PR on its human-merge-path matches when its author is in `trusted_authors`, whose complete diff (every changed file, guarded or not) is pin replacements, whose every commit is authored by a `trusted_authors` login with a GitHub-verified signature, and whose every new action SHA resolves in its upstream action repository (the `# vN` tag points at it, or it is on the default branch; #16399). When the gate labelled an earlier head, the stage-label pass checks the current head the same way and, once it qualifies, removes the hive's own `needs-owner-merge` and posts one `<!-- hive:human-merge-path-lift <sha> -->` notice (write-back kind `human_merge_path_release`). It never lifts the head the gate's first notice names, or a head that already has a lift notice: when the lane's gate fails a lifted head and puts the label back, that head keeps it, and a later head that qualifies is lifted again (on every hive: only the gate and its boot migration write this label as the App, and agents cannot set it through the label relay). A head the gate re-labelled before any lift notice named it can be judged and lifted once. It never removes a label a person set, removed or re-added at any point, never removes a `hold`, and keeps the label while another hold source keeps the PR. Owners set it per repository from **Settings → Features → Auto-merge** or with the admin MCP operation `auto_merge.update`; an enabled entry is refused for a repository with no `human_merge_paths`. See [hive-merge.md](../hive-merge.md) for grammar, restrictions and outstanding integration/deployment requirements (#16242). |
| `auto_merge.human_merge_paths` | Unset (off). | Per-repo map of `owner/repo` to glob patterns (same syntax as `intent.guardrail_path_patterns`) for paths a person must merge (except in a repository listed in `auto_merge.human_merge_owner_approval`). Applies to every merge lane (App self-merge, trusted-author, label-queued, merge-request relay) whatever the intent tier; a matching PR is held with one comment, and an incomplete changed-file list fails closed. The hive lifts its own hold once a later head touches none of the paths. Details in the sweep key table below. |
| `auto_merge.human_merge_owner_approval` | `[]` (off) | List of `owner/repo`. In a listed repository a trusted merger's approval of the current head (Approve review, `/hive decision approve` alone or followed by a reason, or `/hive approve` posted after the head was seen) releases the hive's own human-merge-path `needs-owner-merge` label; every other gate still applies. The PR author's own approval never counts, and never hides another trusted merger's approval of the same head. See [hive-merge.md](../hive-merge.md#owner-approval-releases-the-human-merge-path-hold). |
| `auto_merge.promotions` | Unset (off). | Per-repo map of `owner/repo` to branch-promotion rules, each `{source, target, authors, head_ref_prefix}` (for example `source: main`, `target: stable`, `authors: [github-actions[bot]]`, `head_ref_prefix: auto/promote-`). Applies only where the self-authored sweep runs (`auto_merge.self_authored` on, at its ACMM level, with an App login). A pull request into `target`, opened by one of `authors` (exact login) from a same-repository head ref starting with `head_ref_prefix`, matches when `source` takes changes only through a pull request (classic protection requiring pull request reviews without force pushes, which needs the App's administration read, or an active ruleset `pull_request` rule; any number of approvals), the head commit's tree is, read live from GitHub, exactly the current tip tree of `source`, and the head is either the `source` tip (or an ancestor of it) or a single commit on the live `target` tip. It is then not flagged `sensitive_path` by the sentinel (every other rule still applies) and is merged by the self-authored sweep's `promotion` lane with no linked issue and no author tier, once GitHub's test merge onto the live target tip carries that same tree. Trust carries over: `target` inherits exactly `source`'s review guarantee, with the approvals and bypass actors its owner configured. The hive does not check classic `enforce_admins` or `bypass_pull_request_allowances` and cannot see ruleset bypass actors, so an admin or bypass actor who can push to `source` without a pull request reaches `target` too; for the commit-tree shape it does not review the promotion commit's author, message or trailers (`Signed-off-by`, `[skip ci]`), which land in `target`'s history as they are with the merge method. Required checks on `target`, holds, `needs-owner-merge`, `human_merge_paths`, the review verdict hold, the intent gate, `squash_only` and the expected head SHA still apply. The hive never updates a branch any rule names, lane or no lane: `require_current_base` is replaced by the test-merge check, and a target that requires up-to-date branches, a serialized repository, or a test merge that differs hands the promotion back to a person (shown as a hand merge). The author is not trusted for anything else and no label is a trust signal. Validation: `source` and `target` differ, at least one author, no empty field, one rule per `target`; the dashboard and admin MCP also require the repository to be in `project.repos`, and a rule for a repository that later leaves it is ignored, not a load error. Dashboard: Settings → Features → Auto-merge → **Branch promotions that merge without a person**; admin MCP `auto_merge.update` `promotions`. See [hive-merge.md](../hive-merge.md#branch-promotion-pull-requests). |
| `auto_merge.decision_gate` | On, with the shipped credential paths and `sentinel: true`. | Holds a PR for a person's decision on its exact head before any automerge lane (App self-merge, trusted bot, trusted author, contributor) merges it, whoever the author is. It applies when the PR touches one of `paths` (default: credential, secret, keystore, auth, token-minting, push-broker and egress-rule globs such as `**/*credential*`, `**/keystore/**`, `**/auth/**`, `**/pushbroker/**`, `**/proxy/rules*`) or wears the sentinel alert label while `sentinel` is on, including on a trusted author's PR. A decision is a trusted merger's APPROVED review on the head, the dashboard's Approve, or `/hive decision approve`; a push drops it. The tracker parks the PR at 085. An incomplete changed-file list fails closed. `paths: []` matches nothing; `enabled: false` turns the gate off. `do-not-merge/*`, `hold` and the decision-needed label still block whatever is decided. |
| `auto_merge.human_merge_title_prefixes` | `["⚠️", "⚠"]` | Title prefixes (after trimming) that mark a PR as a breaking change a person must merge. Every auto-merge lane and the merge train skip the PR; the tracker parks it at 090 *Ready for human merge · human merge*. Set to `[]` to disable. |
| `auto_merge.human_merge_labels` | `["needs-owner-merge"]` | Labels (case-insensitive) that mark a PR a person must merge; same effect as the title prefixes. Set to `[]` to disable. |
| `forgestate.enabled` | `false` | Runs the per-repo ForgeState cache ([#13373](https://github.com/hivecommons/hive/issues/13373)) and switches the automerge sweep lanes (self-authored, trusted-author, contributor lane) to it: no `/pulls` list per 10 s tick, passes triggered by `check_suite`/`check_run`/`status`/`pull_request_review`/`pull_request` webhooks for the affected PR plus a 5-minute floor pass, and a 60 s freshness-bounded read-through before every merge; a stale snapshot never merges ([#13377](https://github.com/hivecommons/hive/issues/13377)). `forgestate.reconcile_interval_s` (900), `freshness_bound_s` (60), `drift_threshold` (0.05) and `search_budget` (20) tune the cache. |
| `evidence.enabled` | On by default. | The review relay writes one [review evidence bundle](../review-evidence.md) per PR head to `/data/evidence/<owner>/<repo>/<number>/<head>.json` when it records a verdict or posts a review; the sentinel sweep adds its findings to the flagged head's bundle; and every merge path adds the head's CI check-run summary, the human approvals and label changes, and the merge event. Owners and mergers read bundles through `GET /api/review/evidence` and `GET /api/review/evidence/list` (see the [API reference](../api-reference.md)). Set `false` to stop writing new bundles; existing ones are left in place. |
| `evidence.signing_key_file` | Unset (bundles unsigned). | Path to an Ed25519 private key (32-byte seed or 64-byte key, hex or base64). When set and readable, bundles are signed. Dashboard/API readers require a valid signature under its public half and fail closed when the configured key is unavailable; unsigned mode verifies only the bundle content hash. Writers still record `"signed": false` when the key is empty, absent or unusable and log a warning for an unusable key, so an evidence write failure never blocks review or merge work. Keep the key off shared hosts. |
| `evidence.complexity.enabled` | On by default (when `evidence.enabled` is on). | Once a month, for each managed repo, the hive downloads the default-branch tarball through the GitHub App and writes one Go cyclomatic-complexity snapshot to `/data/evidence/<owner>/<repo>/complexity/<YYYY-MM>.json` (see [Monthly complexity snapshot](../review-evidence.md#monthly-complexity-snapshot-report-only)). Report-only: it never affects merge eligibility. Cheap by design — one archive download and an AST pass per repo per month, no module downloads and no compile. An existing month is never rewritten; the hive re-checks hourly and retries a failed repo on the next check. The last 24 months are kept per repo. Set `false` to stop writing snapshots; existing ones stay. |
| `benchmarks.publish` | **On by default.** | Hourly, the spoke converts review evidence bundles into anonymized per-PR benchmark records (salted hive hash, agent/harness/model/sandbox runtime/task kind/outcome/review quality — never the hive id, PR numbers, SHAs, prompts, diffs, logins or costs) and pushes them to the hub, which commits them hourly to [hivecommons/benchmarks](https://github.com/hivecommons/benchmarks) for <https://hivecommons.dev/benchmarks/>. `GET /api/benchmarks/export?since=` serves the same records to the owner. Set `false` to opt out: export returns nothing and the push stops. See [Benchmarks](../benchmarks.md). |
| `benchmarks.repo_consent` | On by default. | Adds `task.repo` / `source.org` to records **only for repositories GitHub reports as public** (visibility checked through the App client, cached 24h, unknown ⇒ private). Private repos are never named. Set `false` to anonymize public repos too. |
| `evidence.complexity.static_analysis` | `false`. | Also run `go vet` and (when installed) `staticcheck` on the snapshot checkout and record finding counts per tool. Off by default because it compiles each repo and downloads its modules, which is not cheap on a spoke with many or large repos. It also covers the per-PR delta. On PR heads (forks included) the analyzers run with an allowlisted environment and an empty `HOME`, but this is not a sandbox: they run as hive's user on the host with its Go caches, and the PR's `go.mod` chooses which modules are downloaded and can `replace` them with host paths. |
| `evidence.complexity.refactor_beads` | `false`. | When a new monthly snapshot is written, diff it against the repo's previous one and file a refactor bead on the `quality` lane for each function in the snapshot's top-10 hotspot list that is over the threshold and whose cyclomatic complexity rose, and each static-analysis tool whose warning count rose. Functions ranked below the top 10 are not checked. At most one open bead per file (or per tool), and none is refiled for the same file (or tool) and snapshot pair after its bead is closed or archived; highest priority first (complexity x recent PR churn x size of the rise), and at most `evidence.complexity.refactor_beads_weekly_cap` beads (default `3`) per repo per rolling week. The filer runs once per repo per month, so the cap is in effect per snapshot: regressions over it are dropped, not retried, and come back only if they rise again in a later snapshot. Each bead carries the snapshot evidence and a do-no-harm acceptance contract. Needs a `quality` agent; without one nothing is filed. |
| `review.all_authors` | Deprecated no-op; accepted and logged once. | Every open PR is reviewed regardless of author — hive agent, human, clanker, dependabot or any other bot — whenever review is on (`require_approval` and `fan_out`); there is no author-class opt-out below that switch ([#12974](https://github.com/hivecommons/hive/issues/12974)). The knob used to be required for human PRs. It never lets an agent push to those PRs (see the next row). Remove it from `hive.yaml`. |
| `review.fix_human_prs` | Retained for compatibility; treated as push-disabled. | No longer lets review-fix kicks push commits onto PRs whose login author is not a bot-shaped (`[bot]`) login, even when the PR is hive-attributed ([#13124](https://github.com/hivecommons/hive/issues/13124)); the one person-login exception is a contributor PR the stage reconciler adopted in place (`stage/074-adopted-by-hive`; an original the hive superseded with a copy wears the same label but is never pushed to). A `changes_requested` verdict on such a PR stops at the published review, with the proposed fix as a suggestion or patch block in the comment, and the refusal is audited as `review_fix_withheld` with the setting's actual value. When the setting is on, the review-thread reconciler still answers review-bot threads on those PRs, by suggestion only, never by checkout or push ([#12897](https://github.com/hivecommons/hive/issues/12897)). Existing configs may still store `true` for UI/audit continuity, but DCO squash attribution means Hive cannot add a compliant follow-up commit without forging the PR author's sign-off. See [review-swarm.md](../review-swarm.md#who-may-be-pushed-to-all_authors-and-the-retired-fix_human_prs-push). |
| `review.severity.block_at` | Unset; owner-only. | Lowest finding priority that blocks merge: `P1` (ship fast, P0–P1 block), `P2` (strict, P0–P2 block) or `P3` (everything blocks). Also drives `classification.review_bots.min_priority` when that key is not set in `hive.yaml` or `hive-project.yaml`. Any other value fails load naming the field. Features -> Review gate -> Severity & backlog. See [review-swarm.md](../review-swarm.md#blocking-line-reviewseverity-reviewbacklog). |
| `review.severity.comment_below` / `backlog_below` | `true` / `true`; owner-only. | Whether findings below the blocking line are posted as non-blocking comments and filed to `review.backlog`. |
| `review.backlog.destination` | `github_issue`; owner-only. | `github_issue`, `github_project`, `linear` or `jira`. The last three need the matching `governor.work_source.type` (`github_projects`, `linear`, `jira`); on a mismatch the hive falls back to `github_issue`. Destination fields: `project_column_id` (required for `github_project`), `linear_state`, `jira_status`. |
| `review.backlog.labels` / `max_per_pr` | `[agent/reviewer]` / `3`; owner-only. `from-review`, `origin/review`, and `origin/reviewer` are accepted and mapped to `agent/reviewer`. | Labels on every backlog item and the per-PR lifetime cap on items filed (negative fails load; 0 = default; `max_per_pr_per_day` is a retired alias for the size). New findings from one pass sharing a perspective collapse into one checklist item. Reviewer is an agent lane, so `agent/reviewer` is the routing/ownership/provenance label. Non-lane hive issue filers continue to use `origin/selfreport`, `origin/governor`, `origin/dashboard`, `origin/forge`, or `origin/convergence`; the one-time startup migration (`/data/origin-label-migration-v4.done`) removes redundant lane-origin labels and backfills only non-lane origins. |
| `review.analysis_factcheck.*` | Off by default (`enabled: false`); `independence: model`, `max_rounds: 3`, `ready_policy: human`, `revision_wait: 6h`; yaml-only. Enabling it needs `author_agents` or `labels`, or config load fails. | Independent fact-check pass for analysis and report PRs ([#19074](https://github.com/hivecommons/hive/issues/19074)): a reviewer agent that is not the author re-verifies claims, scores and attributions against their sources, checks skew in both directions, and posts one review with line-anchored `Verify:` comments. The PR stays a draft; `ready_policy: hive` marks it ready after a pass. Rounds are bounded by `max_rounds`, and findings reach the author through a marked, bounded path of their own. See [review-swarm.md](../review-swarm.md#independent-fact-check-for-analysis-prs-reviewanalysis_factcheck). |
| `review.backlog.min_severity` | `P2`; owner-only. `P0`–`P3`; invalid fails load. | Lowest finding priority that is filed as a backlog item. Findings below it (P3 `low`/`info` by default, every docs-currency nit included) go to one upserted `hive:review-followups` comment on the PR instead. `P3` files every finding, as before [#17065](https://github.com/hivecommons/hive/issues/17065). |
| `review.reviewers.autoscale.*` | `enabled: false`; when on: `min: 1`, `max: 4` (≤ the replicas cap 5), `target_backlog_per_reviewer: 2`, `scale_up_cycles: 2`, `scale_down_cycles: 5`, `cooldown: 5m`, `cpu_per_reviewer: 1.0`, `mem_per_reviewer_mb: 2048`, `agent` unset (the first `review.reviewer_agents` entry the swarm dispatches to, else with no list the first agent the `review` keyword scan admits; a named agent must be one the swarm dispatches to, or the save is refused); owner-only. | Sizes the reviewer lane to its backlog ([#14685](https://github.com/hivecommons/hive/issues/14685)): adds a `reviewer-N` replica after `scale_up_cycles` cycles with more PRs waiting for a free reviewer than `target_backlog_per_reviewer` per reviewer (or a wait older than the review-pending stage dwell), drains the top replica after `scale_down_cycles` idle cycles and retires it only when its turn ends. Scale-ups are refused by named guards (`at-max`, `cooldown`, `saturated` kicks, `provider-budget`, `provider-headroom`, `max-parallel-reviews`, cgroup `cpu` / `memory`). Decisions log as `reviewer autoscale: 2→3 reason=…`; state is in `/api/status.reviewerAutoscale`. See [review-swarm.md](../review-swarm.md#reviewer-autoscale-reviewreviewersautoscale). |
| `scanner.autoscale.*` | `enabled: false`; when on: `min: 1`, `max: 4` (≤ the replicas cap 5), `target_backlog_per_scanner: 2`, `scale_up_cycles: 2`, `scale_down_cycles: 5`, `cooldown: 5m`, `cpu_per_scanner: 1.0`, `mem_per_scanner_mb: 2048`; owner-only. | Sizes the scanner lane to its unclaimed `stage/010-actionable` backlog ([#21236](https://github.com/hivecommons/hive/issues/21236)), reusing the reviewer controller, guard order and drain semantics. Settings → Features → Review Gate → **Scanner lane → Scale scanners with the backlog** (owner only; `PUT /api/config/scanner` sub-object `autoscale`) shows the lane's current/target/draining state and last decision from `/api/status.scannerAutoscale`. Decisions log as `scanner autoscale: 1→2 reason=…`. See [review-swarm.md](../review-swarm.md#scanner-autoscale-scannerautoscale). |
| `review.contributor_prs.base_sync` | Off by default; owner-only. | Lets PR follow-up use GitHub's update-branch API on hive-authored lane PRs whose head is in a contributor fork, whose `mergeable_state` is `behind`/`dirty`, and whose author enabled "allow edits by maintainers". `behind` PRs get a GitHub-authored merge commit; `dirty`/422 falls back to the `hive-base-moved` repair note and kick. This requires an agent/proxy mode with `ISSUES_PRS_MERGE` because `PUT /pulls/{n}/update-branch` is merge-scoped. It does not rewrite history and does not add a human/bot-authored DCO commit; the repository's "Sign-off survives the squash" check examines the PR's own commits, not GitHub's update-branch merge commit. It also gates serialized-lane fork base syncs; when off, a behind fork PR leaves the lane front. |
| `review.own_threads.resolve_fixed_blocking` | Off by default; owner-only. | On a base that requires conversation resolution, the hive also resolves its own review note marked `medium`, `high` or `critical` once GitHub marks the thread outdated, nobody but the hive and the PR's author replied, and the hive's review of the current head, asked for after the thread's last comment, approved. While on, every review prompt also asks the reviewer to re-check the hive's open blocking notes and not to approve while one still stands; only a review asked for while it was on counts, so after turning it on or after a restart a note waits for a new review. `security`, `unmatched` and unmarked notes are never resolved this way. Settings → Review Gate, or the admin MCP `review.settings` op (`{"own_threads": {"resolve_fixed_blocking": true}}`). See [review-bot-threads.md](../review-bot-threads.md#resolve-fixed-blocking). |
| `review.trusted_approval_satisfies` | Off by default; owner-settable from Settings → Review Gate and the admin MCP `review.settings` write ([#25031](https://github.com/hivecommons/hive/issues/25031)). | With `review.require_approval` on, a trusted merger's (`dashboard.authorized_users`, merger or owner) APPROVED review on a PR's current head stands in for the review swarm's verdict when the swarm has none for that head yet, or only an incomplete one, in the merge-eligibility classifier and the contributor lane; every other merge gate (CI, soak, DCO, holds, the native queue, the release hold) still applies, and the review planner stops asking reviewers about that head. The PR author's own approval never counts, a swarm `changes_requested`, `reject` or `requires_human` on the head still decides, and a new push needs a new approval. For a hive whose reviewers run short of inference while a maintainer reviews by hand ([#24888](https://github.com/hivecommons/hive/issues/24888)). See [review-swarm.md](../review-swarm.md#a-trusted-approval-in-place-of-a-missing-verdict). |
| `governor.advisory.per_repo` | `false`. `HIVE_ADVISORY_PER_REPO` overrides the default when the key is unset. | Settings, Governor, Advisory: "Advisory report in every repo". Off: one Hive Advisory Report in the primary repo covers all repos. On: each monitored repo also gets its own report, created once and never reopened after a human closes it. Turning it off stops updating those reports without closing them. See [advisory.md](../advisory.md#one-report-or-one-per-repo). |
| `governor.advisory.post_retry_backoff_s` | `3600` seconds. `HIVE_ADVISORY_POST_RETRY_BACKOFF_S` overrides the default when the key is unset; a negative value disables the pause. | How long the advisory digest write is paused after GitHub refuses it with `403 Resource not accessible by integration`. That refusal is structural (foreign-authored comment, repo dropped from the installation, or repo transferred to another owner), so per-cycle retries only burn API quota. The failed edit first falls back to creating a fresh App-authored comment; if the create is refused too, the error is recorded for the hub health row — naming the new `owner/repo` when the repository has moved — and attempts pause for this window. See [advisory.md](../advisory.md#when-the-write-is-refused). |
| `governor.advisory.digest_min_interval` | `1h`; Go duration. Empty restores the default, `0` disables the floor. | **Settings → Advisory → Rewrite floor for a changed digest.** The one `hive:advisory-digest` comment on the pinned advisory issue is edited in place at most this often when its material content changed (live queue counts in the Advice block drift every eval cycle). An unchanged digest never writes. The baseline is the comment's own last-edit time on GitHub, so a governor restart does not repost inside the window. |
| `governor.merge_train_stall_warn_s` | `3600` seconds; `0` disables | **Settings → Auto-merge → Merge train → Stall warning after.** How long the head of a merge train may sit in one stage before the Activity Monitor reads the train **stalled** — the queued chip turns to "Merge queue · stalled — waiting on #15253 (waiting for CI) · 3h", the Merge queue popover marks the train, and the activity log records one `merge train stalled` line per train per hour naming the head, its state and how long. A soaking head is on its clock, not stalled, until that clock itself overruns the window ([#15395](https://github.com/hivecommons/hive/issues/15395)). |
| `governor.trajectory.enabled` | Defaults to enabled. | The lane no-ops until a reviewer endpoint and model resolve from `governor.trajectory` or `governor.litellm`. |
| `governor.reviewer_backend` | `auto`; `auto`, `http` or `claude-cli`, anything else fails load. hive.yaml only. | How the one-shot reviewer turns (Let hive decide's model step and grounded chat answers) reach a model. `auto` uses the reviewer endpoint (`governor.trajectory`, then `governor.litellm`) when one resolves and otherwise the Claude CLI when Claude is signed in; `http` never falls back; `claude-cli` always uses the CLI. The CLI runs with every tool, MCP server and hook off, in an empty temporary directory and HOME, with the prompt on stdin and no GitHub or hive token, as its own user under UID isolation. Settings → Features → *Let hive decide* shows the path in use. The advisor lane follows this setting too unless `advisor.backend` (fleet, or per agent) says otherwise. The trajectory lane, intent alignment, Jam replies and the written-spec refinement still need the endpoint. See [Dashboard sections → Let hive decide](../dashboard-sections/activity-monitor.md#let-hive-decide). |
| `governor.rotation.fallback_ladder` / `fallback_hold_s` | Empty / `3600` seconds. Needs `governor.rotation.enabled: true`. | Ordered `{backend, model}` targets tried, before an idle agent is stranded, when its provider is exhausted and no probed provider has headroom ([#21342](https://github.com/hivecommons/hive/issues/21342)). An empty `model` clears the agent's model override. A target needs no `providers` entry or headroom probe, and the `high_volume_cadence_s` guard is not applied to ladder targets. An agent already on the ladder only steps further down; when the ladder is spent it is put back on its own backend and paused. Its own backend and model overrides are restored once `fallback_hold_s` has passed since it left them, that provider is no longer exhausted, and it has not been observed exhausted within the last `fallback_hold_s`. Restore is not guaranteed across a restart: the backend and model overrides are persisted and replayed, but the record of the ladder move is held in memory only, so an agent on a ladder target at restart stays there until you change its overrides back yourself. |
| `governor.rotation.auth_failover` | `enabled: false`; `grace_s` `600`; `recovery_cooldown_s` `1800`. | Per-agent approved routes, `agents.<name>: [{backend, model}]`, for when a provider needs a new login ([#21110](https://github.com/hivecommons/hive/issues/21110)). It is validated at boot but **does not switch any agent yet**. When enabled, it needs at least one agent; each listed agent must exist and have at least one route, and every route needs a `backend` that differs from the agent's configured one. It is independent of `governor.rotation.enabled`. |
| `governor.kick_no_progress` | `enabled: true`, `escalate_after: 3`. | The no-progress kick ledger ([#22337](https://github.com/hivecommons/hive/issues/22337)). The governor keys each delivered kick on `(prompt hash, head SHA)` — the prompt hash strips the random canary header, and the head is known for review/fix kicks — and records each turn-end outcome. When the same key produces the same non-progressing outcome (`no-op` or `question`; a progressing outcome or any change to the prompt or head resets the run) `escalate_after` times in a row, the agent's item is labelled `needs-human` and gets ONE comment naming the key and the outcome, and an identical kick is withheld until the key changes. `enabled: false` or a negative `escalate_after` disables the ledger. The ring and its parked keys are in memory: a restart forgets them, and a loop that resumes escalates once more. |
| `governor.kick_limits.max_issues` / `max_prs` | `100` / `50` | Caps on every issue list and every PR list (actionable, stale drafts, merge-eligible, CI-failing) rendered into a kick prompt; a cut list ends with an explicit "… and N more" line. An absent key or a negative value means the default; an explicit `0` opts out of the cap entirely (`KickListUnlimited` — every item is listed), and anything above `500` is pinned to `500`. Editable without touching this file under **Settings → Repos → Kick prompt list caps**. Truncation drops the *newest, lowest-priority* items: issues are listed oldest first, and PRs in review-priority order (fixes, then refactors/docs, then tests, oldest first within each class), so lowering a cap never hides the most urgent work. Raise `max_prs` only if your agents actually work more than 50 PRs per turn; the tail of a long list costs tokens and delivery time on every kick without changing behaviour (#7368). |
| `project.agents_md_max_bytes` | `32768` (or env `HIVE_AGENTS_MD_MAX_BYTES`); clamped to `2048`..`262144`. `repos.<repo>.agents_md_max_bytes` overrides it per repo. | Caps the repo `AGENTS.md` block prepended to a kick. Whole sections (split at `#`/`##` headings; each resolved skill is its own unit) are kept or dropped, never clipped mid-rule; when any are dropped the kick carries a one-line `⚠️ AGENTS.md exceeded N bytes; … — read AGENTS.md …` warning naming them and the scheduler logs it. See [agents-md.md](../agents-md.md#size-cap-whole-sections-visible-warning). |
| `repos.<repo>.parent_autoclose` | `true` (default), `epics_too`, `trackers_too` or `false` | Decomposed-parent auto-close policy for the repo: `true` closes a parent when every child is closed except `epic`/`hold`-labelled issues; `epics_too` also closes those; `trackers_too` does that and also closes tracker/umbrella issues with no sub-issues once everything they reference is finished; `false` never closes a parent. A parent a person reopened after a hive auto-close is never re-closed under any value. Editable in Settings, Repos tab, Parent auto-close (owner only; applies without a restart). See [stage-labels.md](../labels-and-control-signals/stage-labels.md#decomposed-parents--closed-by-their-children-never-stalled). |
| `project.style` | unset (built-in text applies) | Hive-wide **house style**: a short how-to-change rule list prepended to every kick on every backend, directly under the header. A managed repo's root `HIVE_STYLE.md` (read from `project.checkouts_dir`) overrides it; precedence repo > hive > built-in. Inline text wins over `project.style_file`. See [house-style.md](../house-style.md). |
| `project.style_file` | unset | Path on the hive host holding the hive-wide house style; used when `project.style` is empty. |
| `project.style_max_bytes` | `4096`; values under `512` are raised to `512`. | Caps each house-style candidate. An oversize candidate is skipped whole (not clipped) and the next source applies; the skip is audited as `house_style_skip`. The repo file is also run through ioscan at the issue-body policy and refused whole on a block. |
| `dashboard.snapshot_frame_ancestors` | Empty list means CSP `frame-ancestors 'none'`. | Entries must be exact `https://` origins; paths, wildcards, credentials, query, and fragments are rejected. |
| `dashboard.authorized_users` | Empty means no per-user direct-route allowlist. | Entries can be `user` or `user:role`; roles are `read`, `read-write`, `merger`, `owner`. |
| `notifications.discord.allowed_users` / `notifications.slack.allowed_users` | Empty means chat commands are disabled for that surface. | Entries can be `id` or `id:role`; roles are `read`, `read-write`, `merger`, `owner`. For backwards compatibility, entry #0 without a suffix is `owner`; later bare entries are `read`. IDs match the way `dashboard.authorized_users` does — case-insensitively, with a `github:` prefix optional on either side — and the first entry for an ID wins. |
| `github.mentions.*` | Disabled unless `github.mentions.enabled: true`. | Polls GitHub issue/PR comments for `@<app bot>` summons. Summoners must hold `read-write` (or `min_role`) in `dashboard.authorized_users` or be listed in `summoners`; agents opt in with both `kick` and `mention` channels plus `converse: true` so #5591's dormant-channel guard still fails fast. |
| `dashboard.public_url` | Empty means OAuth redirect URIs (Linear agent install, OpenRouter funding) fall back to `hub.dashboard_url`, then the request's forwarded/`Host` origin. | Set to this dashboard's externally reachable origin (`https://hive.example.com`, no path/query) on a standalone hive whose callback is published on a different hostname or whose ingress rewrites `Host`. Must be an absolute `http(s)://` origin; a trailing slash is trimmed and anything else fails config load. See [linear-agent.md](../linear-agent.md#setup). With `task_mcp.remote_enabled` it is also the address remote contributors are given for the task MCP; a hive with neither this nor a hub-assigned `hub.dashboard_url` hands out none ([task-mcp.md](../design/task-mcp.md#phase-2-lease-scoped-remote-contributors)). |
| `dashboard.experiment_lab` | Off by default. | Hides the Experiment Lab (formerly Strategy Lab) while that surface is being reworked. Set `dashboard.experiment_lab: true` to show the Experiment Lab section, sidebar nav entry, and Nous status controls. |
| `dashboard.subscription_gauge_header` | Off by default. | Also shows the write-tier usage fuel gauge as a chip in the dashboard header on every page, with the needle on the limit closest to empty across the providers the agents use. The gauge is on the Overview by default whenever the agents spend a measured plan (Claude, Copilot and others) and needs no setting; this key only adds the header chip. Display only: it reads the existing usage readings and changes nothing about measurement or rotation. See [Usage gauge](../dashboard.md#usage-gauge). |
| `dashboard.attribute_label_actions` | On by default. | When the dashboard changes labels for a person — hold added or released, triage accepted, `needs-human` or the sentinel label lifted by an approval — GitHub records the Hive App as the actor. With this on, the hive also leaves one comment per item and kind (hidden `<!-- hive:dashboard-actor kind=… -->` marker) naming the signed-in dashboard user, edited in place on the next action instead of repeated. The audit-log entry is written either way. Set `false` to stop the comments ([#19852](https://github.com/hivecommons/hive/issues/19852)). |
| `dashboard.strategy_lab` | Off by default. **Deprecated** alias of `dashboard.experiment_lab`, kept for one release (#11695). | `true` still enables the Experiment Lab and logs a one-line deprecation at config load; the value is folded into `dashboard.experiment_lab` so the next config save writes the documented key. |
| `dashboard.matrix` | Off by default (`enabled: false`, `repos: []`, `exclude_paths: []`). **Experimental.** | Code activity source; see [Code activity reader](../dashboard.md#code-activity-reader) for presentation, compatibility, capture and access policies. When active, pushed lines from allow-listed repos are served to authenticated read-role viewers via `GET /api/matrix/lines?since=&max=` (bounded backlog, `Cache-Control: no-store`; `404` when inactive) and `/api/events` emits a content-free `code-lines` nudge (`{"seq":N}`, ≤1/s) telling browsers to pull. `repos` is an explicit exact `owner/name` allowlist (no wildcards, URLs or bare names) and an empty list captures nothing, so `enabled: true` alone stays inactive. `exclude_paths` adds non-empty path globs to the built-in deny-list. There is no `authors` or `private_repos` key: authors are fixed and private repos are always excluded. |
| `hub.contribute_announcement` | Empty/off by default. | Operator notice for contributors. Set from Governor → Hub or `/contribute` Management (owner/read-write): `text` is server-sanitised plain text capped at 500 characters and rendered only through text-safe sinks (empty clears), `level` is `info`/`warning`, `expires_at` is optional RFC3339, and the server rotates `id` whenever text changes so dismissed Operations/Profile banners reappear. The hive manages `set_by`, the GitHub login of the person who last changed the text; do not edit it by hand. Active notices show on `/contribute` Operations/Profile, above the Onboarding command block, and in connected relay terminals. |
| `hub.contribute_repo_filters` | Empty map means repos inherit the hive-wide contributor title, author, and label filters exactly as before. | Optional full `owner/repo` keys that narrow one repository's `/contribute` queue without widening the hive. Hive-wide skip labels and hive-wide filters always run first; a repo filter can only add deny matches or require an allow-mode title/author/label match for that repo. Edit from `/contribute` → Management → Repos for Contribute → Filters or Governor → Hub. Operations lists configured overrides and withheld diagnostics name repo matches, e.g. `Repo filter label "2-discussing" denied for projectbluefin/common`. |
| `hub.rework_accept_window_s` | `60`; accepted range `15`–`600`, `0` turns the claims rework call off. | How long a claim holder has to renew or re-claim an item whose PR failed CI or had changes requested before the hub releases the claim (see [contributor-relay.md](../contributor-relay.md)). It also sets the grace after which an unleased fix-queue dispatch stops holding the takeover gates (Adopt now, Reroute, Release to the fix queue); with `0` that grace falls back to the 15-minute lease TTL instead of 60s. |
| `hub.priority_items` | On by default: `stars: true` with `star_roles: [owner]`, `end_user_issues: true`, `min_label_priority: high`, `labels: [priority/high]`, `ordinary_after: 3`. | Which items the issue and reviewer role-work lanes hand out first: an item starred by a user whose dashboard role counts, an issue an end-user customer opened, or an item carrying a high-priority label (`labels`, plus every label `governor.labels.priority` maps at or above `min_label_priority`; `off` takes none from the mapping). It changes order only, never what a worker may take. `ordinary_after` is the starvation guard: one ordinary item is listed after that many priority items (`0` lists every priority item first). `enabled: false` turns the rule off. See [Priority items](../clanker-hive-agent-roles.md#priority-items-what-is-handed-out-first). |
| `hub.contribute_wall_enabled` | Off by default. | Opts the hive into the public contributor wall on `/contribute` Operations. The Management tab and Governor Hub settings mirror this switch. When off, the panel is hidden and write endpoints refuse posts. |
| `hub.contribute_wall_retention_days` | `0` means the dashboard default (90 days). | Bounds wall posts stored on the hub data volume next to contributor profiles. Older posts are pruned on load/write; use a positive number to change the retention window. |
| `hub.nps_enabled` | Unset means on for hosted spokes (`hub.hive_type: hosted`) and off for every other install. `HIVE_NPS_ENABLED` overrides it. | Enables the dashboard NPS feedback prompt, whose responses are forwarded to the hub over the spoke's authenticated hub link, without the user's identity, and are visible only to hub admins. A hive with no hub link sends nothing unless a relay is configured (below). See [nps.md](../nps.md). |
| `hub.nps_relay_url` | Empty (relay disabled). `HIVE_NPS_RELAY_URL` overrides it. | Base URL of the NPS relay. A standalone spoke (NPS enabled, no hub link) self-registers a generated key there and posts signed responses to it (no token to configure); a hub pulls them from it. `https` only, except `http` to a loopback host. See [nps.md](../nps.md#standalone-hives-the-nps-relay). |
| `hub.nps_relay_pull_secret` | Empty. `HIVE_NPS_RELAY_PULL_SECRET` overrides it. | Secret, hub only. The credential the hub uses to pull and ack relay entries. Prefer the env var. |
| `hub.nps_timing` | Unset (or `0` per field) keeps the default: `min_sessions: 2`, `second_session_engagement_seconds: 300`, `returning_engagement_seconds: 60`, `reprompt_days: 30`, `dismiss_retry_days: 7`, `max_dismissals: 3`. | Overrides the NPS prompt's eligibility timing. Out-of-range values (negative, or above 100 sessions / 86400 seconds / 365 days / 100 dismissals) fail validation. See [nps.md](../nps.md#tuning-the-timing). |
| `hub.nps_detractor_issues` | `enabled: false` | With `enabled: true` and `repo: owner/name`, a user who scores the hive 1 can tick a consent box to have this hive's App open a public issue from their feedback (at least 20 characters, mentions neutralized, no user identity, 1 per user and 3 per hive per 24h). `enabled: true` without a valid repo fails validation. See [nps.md](../nps.md#public-issue-for-detractors-optional-off-by-default). |
| `hub.snapshot_url` | Empty (unset): no snapshot URL is advertised in the hub heartbeat. | Public URL of this hive's snapshot page, sent to the hub in the heartbeat (normally written by hosted-hive provisioning). Must be an absolute `http(s)://` URL with an optional path; credentials are rejected and a trailing slash is trimmed. A non-`http(s)` scheme, missing host, or credentials fails config load and is a `400` from `PUT /api/config/governor/hub` (nothing from that save is applied). Query strings and fragments are also a `400` from the dashboard, but at config load a legacy value carrying one is preserved verbatim (no trailing-slash trimming) with a startup warning so existing hives keep booting; remove the suffix before editing the field through the dashboard. |
| `knowledge.connectors[]` | Empty (no connectors). | Scheduled sync of external knowledge into vault facts; types `git`, `document`, `github-wiki`, `confluence`, `notion`. Credentials only via `auth.env` / `auth.file` (inline secrets fail validation). Facts land in `/data/knowledge/connectors/<layer>`; status at `GET /api/knowledge/connectors`, owner-only `POST /api/knowledge/connectors/{name}/sync`. See [knowledge-connectors.md](../knowledge-connectors.md). |
| `knowledge.connectors[].scope` (`confluence`) | `deployment` auto-detects Cloud for `*.atlassian.net`; `max_pages` `2000`; `full_sync_every` `10`. | `base_url` plus `spaces` and/or `root_page_ids`; Cloud needs `email` (Basic auth with the API token), Data Center uses the token as a bearer PAT. Give the account read-only space permission. |
| `knowledge.connectors[].scope` (`notion`) | All pages shared with the integration; `max_pages` `2000`; `full_sync_every` `10`. | Optional `root_page_ids` / `database_ids`; `include_archived` fetches bodies of archived pages. Pages must be shared with the internal integration (••• → Connections). Requests are spaced 350 ms apart. |
| `knowledge.publish` | Unset (`connector` empty): publishing off. | One-way mirror of curator-promoted facts into one connector target: `connector` (a `knowledge.connectors` name whose type can publish), `layers` (`project`/`org`/`community`; personal is never published), `root`, optional `include_types`, `dry_run`, `propose_via`. Facts are read from each layer's `knowledge.layers[].path`. Started at boot (a bad connector logs `knowledge publish mirror disabled` and leaves publishing off); state in `/data/knowledge/connector-state/_publish`. Status in the `publish` object of `GET /api/knowledge/connectors`; owner-only `POST /api/knowledge/publish/sync`. See [knowledge-connectors.md](../knowledge-connectors.md#publish-mirror). |
| `knowledge.bead_synthesizer.publish` | Off (`enabled: false`). | Publishes synthesized facts into a repository through one PR on `hive/bead-synth-knowledge`: `enabled`, `repo` (empty = `project.primary_repo`), `path` (default `docs/knowledge/`; `.hive/knowledge/` is the alternative; relative, no `..`), `base_branch` (empty = repo default branch), `mode` (`pr` default or `commit`), `cadence` (`per_run` default or `daily`). ACMM L<=4 hives publish via PR only; `commit` is warned about and still opens a PR. See [knowledge-curator.md](../knowledge-curator.md#repository-publish-knowledgebead_synthesizerpublish). |
| `knowledge.advisor` | Off (`false`). | Mid-task knowledge advisor (#17052): on each poll tick, when a running agent's pane shows work in a scope (directory prefix or `gh pr`/`issue`/`run` family) that was not on screen at kick time, matching knowledge entries the kick did not already carry are typed into the session as one `📚 Knowledge:` line each. `advisor_max_per_kick` (default `3`) caps lines per kick; `advisor_exclude_agents` lists agent or replica-family names to skip. Never typed during a tool call, after the turn ends, or while a human is attached. A `crux serve` sidecar runtime gets it only with `knowledge.sidecar_advise` on. Each delivery lands in prompt history with trigger `knowledge-advisor`. See [knowledge-curator.md](../knowledge-curator.md#mid-task-knowledge-advisor-knowledgeadvisor). |
| `knowledge.sidecar_advise` | Off (`false`). | Serve the mid-task knowledge advisor to a sidecar-mode runtime (#17157) over `POST /v1/knowledge/advise` on the runtime-callback endpoint, behind the same bearer token as the other `/v1/*` callbacks. Needs `knowledge.enabled` and `knowledge.advisor`. Off, the route answers `404 not_configured`, the hive does not advertise the `knowledge_advise` capability, and a sidecar runtime runs without the advisor as before. The hive runs the same adviser chain it runs in-process, so `advisor_llm` ranking and its budgets apply; no model setting or credential is sent to the runtime. Settings, Knowledge toggle; applies without a restart. See [agent-knowledge-and-memory.md](../agent-knowledge-and-memory.md#sidecar-runtimes-knowledgesidecar_advise). |
| `variables.security.*` | Deny by default. | `allow_exec`, `allow_http`, and GitHub prompt-source allowlists are honored only from the trusted seed, not dashboard overlays. |
| `agents.<name>.prompt_source` (size cap) | 96 KiB (`promptsrc.DefaultMaxPromptBytes`); `HIVE_PROMPT_SOURCE_MAX_BYTES` overrides it. | A fetched kick template over the cap is **rejected whole, not truncated** ([#12130](https://github.com/hivecommons/hive/issues/12130)): the kick uses the last successfully fetched copy if there is one, otherwise the ordinary `kick_template` → pack → convention → embedded-default chain, and the scheduler logs `prompt from GitHub exceeds size cap; REJECTED whole (not truncated), falling back` with `repo`, `path`, `size_bytes` and `cap_bytes`. Saving an agent whose source is over the cap fails in the dashboard with the same sizes rather than baking a cut-off policy. A half-policy is a policy with its closing rules missing; no remote policy is the safer failure. Every shipped template fits with >2× headroom (`TestShippedTemplatesFitUnderCap`). |
| `data.claude_sessions_dir` | `/data/home/.claude/projects` | Where the dashboard reads Claude Code session JSONL for per-agent token/cost accounting. When it has the canonical `<home>/.claude/projects` shape the scan also covers every per-agent `<home>/agents/*/.claude/projects` ([#17031](https://github.com/hivecommons/hive/issues/17031)); `data.bob_sessions_dir` and `data.copilot_sessions_dir` behave the same way. Point it at the agents' real session directory if you relocate `HOME`. The `.claude` tree is also where Claude Code keeps its persistent auto-memory; see [agent-knowledge-and-memory.md](../agent-knowledge-and-memory.md) for which per-agent home paths are fleet-shared and what `clear_on_kick` does and does not clear. |
| `data.copilot_sessions_dir` | `/data/home/.copilot/session-state` | Same, for the Copilot CLI backend's session state. |

### Label-driven approval

Opt-in per repository (`project.repo_policies[].label_driven: true`,
hivecommons/hive#11313). With it unset nothing below applies and the hive
behaves exactly as before. With it set:

- The un-park sweep treats a trusted addition of an approval label (default
  `triage/accepted`) like `/hive approve`: it removes the park labels Hive
  itself added (`needs-human`, `needs-decision`, `needs-direction`) and adds
  `approved-direction`, without requiring a `/hive` comment. Park labels a
  person added, and `hold` / `do-not-merge`, are left alone and keep the issue
  parked; Hive posts one "accepted, but still held by …" note per acceptance.
  A park label added by a lifecycle bot listed in
  `label_driven_supersede_park_actors` before the acceptance is removed too
  ([#13605](https://github.com/hivecommons/hive/issues/13605)); the list is
  empty by default.
- `pr_self_authorization` counts that label as human sign-off, the same way it
  counts `approved-direction`.
- `/hive approve`, `/hive decision` and `/hive done` on such a repo may also be issued by
  collaborators with the GitHub **triage** role (read via `role_name`, so
  custom roles based on triage count too); elsewhere write+ is still required.

**Who is trusted to apply the label.** Only the actor of the *latest*
`labeled` timeline event for that label is checked, in this order: a bot in
`label_driven_trusted_bots` (default `kubestellar-prow[bot]` only); a collaborator whose `role_name` is `triage`,
`write`, `maintain` or `admin`; a public member of the owning org when
`label_driven_trust_org_members` is on. Any other actor, a label Hive applied
itself, or a timeline that cannot be read → not approved (fail closed, logged
once). Removing and re-adding the label re-evaluates the newest event only.

**Webhook.** An `issues` `labeled`/`unlabeled` webhook marks the issue dirty so
the next sweep runs within ~30 s instead of the 5-minute poll; polling remains
the fallback. This dirty-mark, and the check that once-only reply markers were
authored by the hive's own identity, apply to every repo and are the only
behaviour changes for repos that did not opt in.

### GitHub PR-request creation

The PR-request watcher opens the requested PR after its safety gates pass. It no
longer runs hub-side changelog, DCO, docs, or Go-test preflights and has no
hub-side PR preflight configuration. CI is the sole verdict for repository rules;
agents fix red checks on the open PR and push follow-up commits so the failure
and repair stay visible in CI history.

### Issue-request quarantine (`issue-requests/*.failed`)

The issue-request watcher (the `hive-open-issue` relay) classifies each failure
before deciding whether to retry. Permanent errors — a `--repo` that is not
`owner/name`, a documentation placeholder such as `owner/repo`, a repo outside
the hive's primary + fleet set, GitHub `404`/`410`/`422`/`401`, or a `403`
that is not a rate limit — are quarantined on the first tick. Transient errors
(`5xx`, network, rate limits, an effect-ledger entry left *Unknown*) back off
exponentially; an *Unknown* ledger entry is reconciled against the repo's open
issues and expired after one hour if the lookup keeps failing, and a `kind:
issue` create is given up after 3 consecutive reconciliation failures or 8
consecutive identical errors rather than the general 24-hour horizon.

When a request is given up the watcher renames it
`/var/run/hive-metrics/issue-requests/<agent>-<nonce>.json.failed`, writes
`<agent>-<nonce>.result.json` with `ok: false` and the final `error`, and logs
one `ERROR` — `issue-request watcher: request cannot succeed, quarantined as
.failed` — naming the path, agent, repo and reason. Malformed requests land as
`.bad`, authorization refusals as `.denied`. Delete a `.failed` file once
understood, or rename it back to `.json` to retry after fixing the cause. A
pile of `.failed` files from one agent with `repo: owner/repo` means that
agent is smoke-testing the relay live: point it at `hive-open-issue --dry-run`.
See [hive-open-issue.md](../hive-open-issue.md#retries-and-what-happens-when-a-request-cant-be-fulfilled).

For runtime precedence and provenance, see [config-layering.md](../config-layering.md).

## App self-merge sweep (`auto_merge`)

Three different mechanisms merge PRs automatically, and they share the word
"automerge" without sharing much configuration:

- **The human queue** — a merger/owner applies the `governor.labels.automerge`
  label (default `lgtm`) and Hive squash-merges the PR once CI is green. A
  human decision starts it. See
  [contributor-trust-and-roles.md](../contributor-trust-and-roles.md).
- **The App self-merge sweep** (`SweepSelfAuthoredAutoMerges`,
  `src/pkg/github/automerge/automerge_sweep.go`) — a background loop that merges the
  App's **own** open PRs with no human queue-approval at all. This is what the
  top-level `auto_merge:` block controls.
- **The merge-request watcher** (`hive-merge`) — agents request merges through
  a result-file protocol and the watcher verifies CI evidence itself before
  merging. It reads `auto_merge.no_ci_ok` for repos with no CI by design; the
  older `allow_unprotected_base` key is now accepted but ignored. See
  [hive-merge.md](../hive-merge.md).

The self-merge sweep exists because Prow structurally forbids self-approval: a
PR the Forge App itself opens can never collect the `lgtm`+`approved` labels
tide requires, since nobody but the App authored it and the App cannot review
its own work. The sweep merges such PRs directly over the GitHub REST API
(squash), bypassing tide entirely.

Neither the self-merge sweep nor the trusted-bot lane needs Prow's `lgtm` /
`approved` labels: `tide` is a status GitHub reports but branch protection does
not require, so the sweep merges once the **required** contexts are green.

**Held and never-started required checks.** A required context can be missing
from a PR head for reasons polling cannot cure. When the head was pushed by
`github-actions[bot]` (for example a GITHUB_TOKEN autofix commit onto a
Dependabot branch), GitHub may create the `pull_request` runs and hold them
for approval (`action_required`) under the repository or organization workflow
approval policy; the required contexts never appear and the PR sits at
`required-check-missing:<ctx>` or `required-check-pending:<ctx>` indefinitely
(hivecommons/hive#11552). The primary cure is the gated-run approval sweep
(`governor.ci.auto_approve_workflows`, default `true`,
hivecommons/hive#16603): once per PR head it approves the held `pull_request`
runs with the App token (`POST /actions/runs/{id}/approve`) when the PR author
or triggering actor is Dependabot/Renovate (`auto_approve_workflow_actors`) or
the App itself, or a verified owner or merger admitted that head from the
dashboard. That path needs the App's **Actions: Read and write** grant; with
only Read the call `403`s, the hive records one `permission_error` per head in
`/api/status` `workflow_approvals`, and the CI caption reads `CI waiting ·
needs workflow approval on GitHub`. For the App self-merge, trusted-bot, and
registry-trusted clanker lanes only, the automerge sweep additionally inspects
the head's workflow runs when a required check is missing or pending, as the
fallback when the approval sweep is off or refused:

- held runs whose head repository is the base repository cause Hive to post one
  `/ok-to-test` issue comment per head and report `workflow-approval-required:<ctx>`.
  The repository-local, self-contained `.github/workflows/hive-ok-to-test.yml`
  listens for that comment and approves the held runs with the repository
  `GITHUB_TOKEN` (not the Hive App token). It references no reusable workflow,
  so it also works under "allow select actions" policies and on GHES.
  This fallback needs no Prow and no Hive App Actions-write permission; it
  never reaches fork heads.
- if the held runs remain `action_required` after the grace period, Hive reports
  `workflow-approval-required:missing-workflow:<ctx>` so the attention panel and
  stage entry name the likely missing workflow, and the 085 entry comment
  carries the full workflow rendered for that hive's own App login. Render it
  with `hivectl ok-to-test-template` (`--app-login <app>[bot]` to override the
  login read from `/api/config`) or copy `src/docs/templates/hive-ok-to-test.yml`.
- a head with **no** `pull_request` runs at all that is older than 30 minutes is
  reported as `required-check-never-started:<ctx>`: GitHub never scheduled the
  workflows (seen on hivecommons/hive#11553), and only a new push, a
  close/reopen, or a person's `@dependabot rebase` will create them.
- a Dependabot head whose last commit `github-actions[bot]` pushed (a
  `GITHUB_TOKEN` autofix) and whose required check never ran is reported as
  `required-check-never-ran-autofix:<ctx>` once the head is older than 30
  minutes. GitHub does not start workflows for that push, and Dependabot
  refuses every comment command a GitHub App posts
  (dependabot/dependabot-core#9147), so Hive posts nothing to Dependabot and
  hands the PR to a person (below), whose comment asks someone with push
  access to comment `@dependabot recreate`, push to the branch, or close and
  reopen the PR. `required-check-never-ran:<ctx>` is the github-actions[bot]
  PR whose one bot takeover did not replace it.
- `workflow-approval-required:<ctx>` (and its `missing-workflow` form),
  `required-check-never-started:<ctx>`, `required-check-never-ran:<ctx>` and
  `required-check-never-ran-autofix:<ctx>`
  are logged once per PR head as `automerge hold`; later ticks only count the
  PR in the skip stats instead of emitting `automerge skip` every tick. On a
  dependency-bot PR (Renovate, Dependabot, mergeraptor) the same first report
  also hands the PR to a person: one comment naming the check and the action
  (approve the held runs and add the `hive-ok-to-test` workflow, re-push or
  close and reopen, comment `@dependabot recreate`, or merge by hand) plus
  `needs-human`, so it shows as your turn. A plain `workflow-approval-required:<ctx>` is not handed off while
  the repository workflow may still approve the runs; only the
  `missing-workflow` form after the grace is. The label comes off when the
  head changes or the PR closes.
- Dependency-bot PRs stay out of the fix loop. The governor's dependency-bot
  sweep hands them to a person the same way when a required check stays red on
  the same head for 4 hours (the comment asks for a re-run instead when every
  failing run carries a `hive-ci-transient` triage marker), or when the PR conflicts with its base for 24
  hours (at once for a Renovate PR whose config rebases never). A PR from
  `auto_merge.trusted_bot_authors` whose failing runs all carry that marker
  first gets the hive's one re-run of the head (write-back kind `ci_rerun`,
  the same re-run hive PRs get): the red-CI hand-off waits while that re-run
  is owed or running, and then says either that the re-run failed again or
  that it was not allowed (with the write-back gate's reason). `ci_rerun`
  needs the opt-in label on a bot PR unless
  `writeback.kinds.ci_rerun.unlabeled_min_level` is set; a refused re-run
  still reaches a person after the 4 hours. It skips PRs
  already labelled `needs-human`, `hold` or `do-not-merge`, comments once per
  head and reason, and removes only the `needs-human` label it added once CI
  is green, the conflict is gone or the PR closes (#11558, #12379).
  With `auto_merge.dependency_bot_adopt.enabled` on (default off), a red
  trusted-bot PR whose head the review swarm marked `changes_requested` is
  given to the hive's adoption path instead of a person: the sweep adds
  `adoption/supersede` once per head (write-back kind `contributor_adopt`) and
  posts no hand-off for that head. Every other case keeps the hand-off; see
  [hive-merge.md](../hive-merge.md#dependency-bot-prs-that-need-a-code-change).
  With `auto_merge.dependency_bot_red_issue.enabled` on (default off), a
  red-CI hand-off whose failing required checks no other open PR fails for
  the same cause (both PRs without the repository's secrets, or the same
  failure-level annotation message, warnings and generic lines aside; with
  no message on one side, the two failed jobs' logs sharing an error line
  or either having none, compared in memory only; a check name alone is not
  enough) and all pass on the base tip in runs that started after the
  failure also files one
  issue in the repository (write-back kind `issue_file`) asking for the
  repository change the bump needs, and the hand-off names it, when the
  failure reproduced one of two ways: in-suite (on a head that contains the
  base tip, a failing re-run after an earlier failing attempt finished, or
  the transient re-run failed again) or across heads (the same checks failed,
  with no passing run, on the PR's previous head, and this newer head fails
  them again; it may be behind the tip, but it contains a base commit the
  previous head lacks, and every failing check passed on that very commit). A PR still parked by its own hand-off for an earlier head is judged
  once for its newer red head, and a hand-off head whose filer answer was
  only temporary (budget, a 5xx, 429 or rate limit) is retried, at most 3
  attempts per head; either gets the issue only, and only while the
  `needs-human` label events still show the App's own label. Any other 4xx
  is final. The issue quotes failure annotations only, never a job's log;
  for a job that left only the exit code it names the job and failed steps
  and points at the job's log. An open issue a member (not the PR's author)
  filed about the PR since it opened is named instead of filing another,
  until it closes with the PR still red. At most 3 PRs per pass
  are checked; no hand-off waits for the filer. One issue per PR and failing
  check set; see
  [hive-merge.md](../hive-merge.md#repository-issues-for-red-dependency-bot-prs).
- A dependency bot stops rebasing a branch once someone else has committed to
  it (a person's "Update branch", a stray merge-forward), and the hive never
  base-syncs a bot's branch, so such a PR could sit behind its base forever.
  The same sweep now watches for that. A dependency-bot PR (Renovate,
  Dependabot, mergeraptor, or any `renovate/*` head) that has been behind or
  conflicting for `governor.dependency_bot_rebase_after_s` (default `14400`,
  4 hours; yaml-only) is **stranded** when its head commit is not the bot's,
  or its Renovate config rebases never. A bot-authored head that is merely
  behind is left to the bot. For a stranded PR the hive asks the bot to
  rebase through the bot's own mechanism, once per head: it ticks Renovate's
  rebase/retry checkbox (only that line of the description changes; a box
  already ticked is left alone). Dependabot is never asked: it refuses every
  comment command a GitHub App posts ("only users with push access can use
  that command", dependabot/dependabot-core#9147), so where the hive would
  have asked, a stranded Dependabot PR is handed to a person at once, and the
  comment asks someone with push access to comment `@dependabot recreate`
  (Dependabot refuses `@dependabot rebase` on a branch someone else edited).
  If the head has not moved one window after a Renovate request, the PR is handed to a person
  (one comment plus `needs-human`, reason "dependency bot will not rebase
  this branch"); the request is never repeated on that head, and a new head
  starts over. The hive never asks when the branch carries someone else's
  non-merge commit, because the bot's regeneration would drop it; that PR is
  handed to a person at the window instead. The request is gated as write-back
  kind `bot_rebase_request` (default L6 with the opt-in label, like
  `base_refresh`; `writeback.kinds.bot_rebase_request.unlabeled_min_level: 6`
  lets it reach every bot PR at L6). When the kind refuses, the hive only
  reports: a log line, and the person hand-off for a stranded PR that is
  behind once the window passes; a conflicting one keeps the 24-hour conflict
  hand-off above. While a request is due or pending on a conflicting PR, the
  conflict hand-off waits, so the PR never gets the request and a person's
  comment at once. First-seen and requested heads persist across restarts in
  `dependency-bot-conflicts-rebase.json` beside the conflict ledger.
- The stale-red base refresh asks through the same request for a red bot
  branch the base has fixed (see
  [sweeps-and-operations.md](sweeps-and-operations.md#stale-red-base-refresh-stale_red_base_refresh)),
  and records it in the same file. That request holds this sweep's other
  hand-offs for one window (GitHub need not call the PR behind). If the head
  has neither moved nor gone green by then, the PR is handed to a person
  (one comment plus `needs-human`, reason `stale-red-bot-did-not-rebase`);
  the label comes off once the head moves or CI is green. When the bot did
  rebase and its new head fails the same checks again, nothing holds the
  new head: the red-CI hand-off above runs on its usual grace, unless the PR
  still carries that hand-off's `needs-human` (below). The red-CI
  hand-off's own `needs-human` does not stop that request: once every
  failing check is green on the base tip, the stale-red pass asks the bot to
  rebase a PR this sweep labelled for red CI on its current head (proved by
  this sweep's record and by the newest `needs-human` label event being
  the App's), at most once per head. Such a PR keeps its label and comment,
  and no new hand-off is posted: this sweep skips a PR labelled
  `needs-human`, so neither the `stale-red-bot-did-not-rebase` hand-off nor
  a second red-CI hand-off comes. Any other `needs-human` still blocks the
  request.
- fork heads, sentinel-alert PRs, and human-authored lanes are never touched; a
  first-time contributor's held run is still a person's decision — with two
  exceptions that reach fork heads: the gated-run approval sweep
  (`governor.ci.auto_approve_workflows`, default `true`) approves a head's
  `pull_request` runs once when a verified owner or merger admitted that head
  from the dashboard or the PR author / triggering actor is the App or in
  `governor.ci.auto_approve_workflow_actors`
  ([runtime-and-quota.md](runtime-and-quota.md), hivecommons/hive#16603); and a
  contributor-lane PR whose author the **contributor registry**
  admitted at a `require_tiers` tier has its held runs approved once per head
  by the App (`auto_merge.contributor_lane.approve_held_runs_for_registry_trusted`,
  default `true`). Both need Actions: Read and write. The operator already trusts
  that author to merge, so holding their CI is pure drag (hivecommons/docs#481).

Per-repo `project.repo_policies[].auto_merge: false` is stronger than the
hive-wide L6 setting: the merge relay refuses the repo, the self-authored sweep
skips it before listing/merging, and the proxy returns 403 for direct
REST/GraphQL merge attempts that name the repo. Existing hold labels (including
`hive-pause/<hive-id>`) remain in place because disabled repos are never
advanced into the merge path.

| Key | Default | Meaning |
|---|---|---|
| `auto_merge.self_authored` | **on** when unset | The only off switch. `false` disables the sweep and App-authored PRs fall back to fully manual merges. |
| `auto_merge.max_merges` | `3` (`DefaultAutoMergeSweepMaxMerges`) when 0/unset | Caps merges per sweep pass. |
| `auto_merge.min_head_age` | `3m` | Minimum PR head age before automerge trusts an unknown required-check set. A fresh head pushed more recently than this waits with `pending: head pushed ... ago (< min_head_age)` unless `auto_merge.required_checks` is declared and every required check is complete and successful. Head age is measured from the head commit's committer date (never earlier than the PR's creation), not the PR's `updated_at`, so label and comment activity — including the hive's own — does not restart it. When GitHub's head time is ahead of the host clock (clock skew), age is measured from when the hive first observed the head instead, so the hold lasts one window and then clears (`pending: head time ahead of host clock; head first seen ... ago (< min_head_age)`). |
| `auto_merge.nudge_repeat_after` | `72h` | How long a contributor nudge's condition must persist before the hive nudges once more. Nudges are one comment per PR and reason class, edited in place for a new head or changed reason; after this interval with the same condition the comment is re-posted once (cap 2 per reason), then never again. `governor.labels.stage.contributor_nudge.renudge_interval`, when set, overrides it. |
| `governor.labels.stage.contributor_nudge.ci_failure_cooldown` | `6h` | CI-failure nudges are keyed on the failing-check set: the same set red on a new head, or a check joining the set on the same head, edits the PR's one nudge comment. A *different* set on a new head inside this window is folded into that comment too (count unchanged); after it the hive counts a fresh nudge. |
| `governor.labels.stage.debounce` | unset (off) | Stage-label debounce ([#22942](https://github.com/hivecommons/hive/issues/22942)). A Go duration, at most `1h` (longer YAML values read as `1h`). When set, the stage engine writes a PR's stage-label **move** only once the stage it wants has held for this long, so a PR that bounces between two stages (`070-fixing` → `050-review-pending` on a push, back to `070-fixing` when CI is red again minutes later) does not restart the repository's `pull_request: types: [labeled, unlabeled]` workflows on every bounce. A bounce that comes back to the labelled stage inside the window writes nothing. The stage record moves at once, so lanes, dwell and stall timing are unchanged; only the label lags. Terminal moves, a move into `stage/100-merge-queue`, a move away from `stage/080-awaiting-merge-admission`, `stage/095-pre-merge-soak` or `stage/100-merge-queue` (those labels say the hive approved the head, and must not stay on an unreviewed head), a PR's first stage label and issues are never held. Role, author-kind, `stage/stalled`, DCO, merge-method and model labels are written as before; while a stage move is held, only the stage label waits. Unset or `0` writes moves immediately. Dashboard: Settings → Labels; admin MCP: `governor.stage_labels` (`debounce`). |
| `governor.labels.stage.abandon_after` | unset (off) | The stale contributor PR idle clock. A contributor PR (never a maintainer's: an owner in `dashboard.authorized_users`, an `OWNER` / `MEMBER` / `COLLABORATOR` author or a trusted bot; a trusted contributor's PR uses `abandon_after_trusted`) parked at `071-needs-author` or at an `adoption-stalled:` `085-needs-decision` with no outside activity (a head push the hive did not make, a new comment or review by a person; label, CI and verdict changes do not count) for this long is flagged abandoned: same stage and label, the row reads `abandoned Nd: <blocker>`, the inbox groups it as `CLOSE` (`abandoned_recommended_close`), the delegate recommends close-or-take-over (`abandoned-stale`, recommend-only), and an issue it locks is withheld as `covering_pr_stalled` instead of `open_pr_claim` / `open_pr_linked` (still locked). `0` or empty is off. Dashboard: Settings → Labels; admin MCP: `governor.stage_labels`. See [stage-labels.md](../labels-and-control-signals/stage-labels.md#abandoned-contributor-prs-the-idle-clock). |
| `governor.labels.stage.abandon_after_trusted` | unset (never flags) | The same idle clock for a trusted contributor's PR: an author trusted only through `role/trusted` (the contributor registry or a claim), with no maintainer signal. Past this idle time the PR is flagged, and in an `abandon_close_repos` repository warned and closed, like any contributor PR; its row says "(trusted contributor timer)". Works only while `abandon_after` is set and is never shorter than it (a shorter save is refused; a shorter YAML value reads as `abandon_after`). `0` or empty never flags such a PR. Dashboard: Settings → Labels; admin MCP: `governor.stage_labels`. |
| `governor.labels.stage.abandon_close_repos` | empty (never closes) | Per-repo opt-in, ACMM L6 only, needs `abandon_after`. In a listed repository the hive posts one notice on an abandoned contributor PR, waits 24h, and closes it with a "Reopen if that's wrong" comment, but only if nobody but the hive acted since the notice and the PR has no hold label and no `hive/keep-open` label. Dashboard: Settings → Labels (multi-select); admin MCP: `governor.stage_labels`. |
| `governor.labels.stage.adoption.person_after` | `7d` | Timer for a person's PR (`author/human`, or a hive owner's agent-written PR) waiting at `071` / `072` in a repository listed below, ACMM L6 only. Idle this long (the `abandon_after` idle clock) after being sent back for a merge conflict, a failed check or a review bot's change request (never a person's change request), it gets one notice; after `person_grace` with no push, comment, review, `hold`, `do-not-merge`, `needs-human` or `hive/keep-open`, the hive takes it over through the Adopt now path (adoption reason `person-timer`). "Let hive decide" still never adopts a person's PR. An explicit `0` turns the timer off. Dashboard: Settings → Labels; admin MCP: `governor.stage_labels`. See [stage-labels.md](../labels-and-control-signals/stage-labels.md#a-persons-idle-pr-the-opt-in-takeover-timer). |
| `governor.labels.stage.adoption.person_grace` | `24h` (`DefaultPersonTakeoverGrace`) | Wait between the takeover notice and the takeover. `0`, empty or invalid reads as `24h`. |
| `governor.labels.stage.adoption.person_repos` / `person_human_repos` | empty (applies nowhere) | Repositories (`owner/repo` or bare name) where the timer applies to owners' agent-written PRs / to hand-written `author/human` PRs. Two separate switches. Dashboard: Settings → Labels (multi-selects); admin MCP: `governor.stage_labels`. |
| `auto_merge.required_checks` | unset | Default operator-declared status-check contexts / check-run names (e.g. `["build-gate"]`) that the sweep's green gate requires on repos without a per-repo override. See below. |
| `auto_merge.repos.<repo>.required_checks` | inherits default | Per-repo override for heterogeneous hives. `<repo>` may be the bare name from `project.repos` or `owner/repo`; an explicit empty list declares that GitHub has no required contexts, while Hive still requires positive CI evidence from at least one real successful check-run before merge. |
| `auto_merge.allow_unprotected_base` | deprecated no-op | Accepted for compatibility only. [`hive-merge`](../hive-merge.md) no longer refuses solely because a base branch has no GitHub branch protection; it may merge into any branch the App can write after positive CI evidence. |
| `auto_merge.no_ci_ok` | unset (refuse) | **Merge-request watcher key, not a sweep key.** Per-repo opt-in that downgrades only the "unverified" CI verdict (zero statuses, check runs, and workflow runs) to green, for adopted repos with no CI by design. Red and pending verdicts are never downgraded (#6281). See [hive-merge.md](../hive-merge.md). |
| `auto_merge.queue_on_approve_and_unhold` | empty (off) | Per-repo opt-in, ACMM L5 only (#13629). When one trusted merger both submits an Approve review on an agent PR's current head and removes its level `hold`, the queued sweep queues the PR through the same path as the dashboard's queue-auto-merge button. Nothing else counts as consent; the self-merge floor (L6), head-SHA re-check, hold guard and Sentinel are unchanged. See [hive-merge.md](../hive-merge.md#one-human-step-at-l5-approve-and-unhold). |
| `auto_merge.squash_only` | unset (no repo) | Repo list (`owner/repo`) whose branch policy forbids merge commits. Elsewhere, a `role/trusted` PR (or one whose current head a trusted merger approved) whose head mixes the contributor's commits with App-linked, App-signed ones (the hive's own in-place adoption fixes), every commit self-signed, is labelled `merge-method/merge` and merged with a merge commit instead of parking at `stage/085` as `adoption-stalled:hive-signoff-attribution`; a listed repo keeps squash-only policy and re-homes an in-place adoption to an App-authored superseder instead (#13975). |
| `auto_merge.human_merge_paths` | unset | Per-repo map of `owner/repo` to glob patterns (same syntax as `intent.guardrail_path_patterns`) for paths a person must merge (except in a repository listed in `auto_merge.human_merge_owner_approval`), e.g. `Danathar/goodreads-mcp: [".claude/settings.json", ".claude/hooks/**"]`. Every App merge path honors it: the automerge sweep lanes (App self-merge, trusted-author, label-queued) and the agent merge-request relay refuse a PR that touches a listed path on every head, add the `needs-owner-merge` label, and post one `<!-- hive-human-merge-path -->` comment naming the path(s); a person must merge it. The label is not a hold (it was `hold` before, which froze the PR's fixer): agents still repair CI, refresh the base, review the PR and answer a trusted maintainer's *changes requested* review, which also survives the hive's own merge of the base into the branch. It is the default `auto_merge.human_merge_labels` label, so the lanes skip the PR early and the stage routes it to 090; the name is fixed, and dropping it from that list only drops the early skip. A boot migration swaps a `hold` the rule applied before for the label, once, when every `hold` event is the App's (on a hive without a `hive_id`, exactly one App application) and nothing else holds the PR, or lifts it when the current head no longer touches a listed path. The sweep lanes and GitHub relay skip the refusal only for a PR admitted by `auto_merge.human_merge_pin_only` (#16266, #16265); the relay also requires the exact requested head before and after fetching files. If the changed-file list cannot be fetched completely for a configured repo, the merge is withheld (#11038, #11039). The label follows the PR's current head: when a later head touches none of the listed paths (a dependency bot moved the file to another PR, a contributor dropped the change), the stage-label pass removes the hive's own `needs-owner-merge` and posts one `<!-- hive:human-merge-path-lift <sha> -->` notice for that head, and the merge lanes take the PR from there. The same happens when a later head still touches a listed path but qualifies for the repository's `auto_merge.human_merge_pin_only` exception, which the lanes would otherwise never check again on a labelled PR. It never removes a label a person set, never removes a `hold`, and keeps the label while a second hold source keeps the PR (a person's `hold`, reporter trust, level gate, holdguard, a pause); the route then no longer says the PR changes a human-merge path. The lift is write-back kind `human_merge_path_release` (default L5 with the opt-in label, like `needs_decision_comment`). |
| `auto_merge.human_merge_owner_approval` | `[]` (off) | List of `owner/repo`. In a listed repository a trusted merger's approval of the current head (Approve review, `/hive decision approve` alone or followed by a reason, or `/hive approve` posted after the head was seen) releases the hive's own human-merge-path `needs-owner-merge` label; every other gate still applies. The PR author's own approval never counts, and never hides another trusted merger's approval of the same head. See [hive-merge.md](../hive-merge.md#owner-approval-releases-the-human-merge-path-hold). |
| `auto_merge.promotions` | Unset (off). | Per-repo map of `owner/repo` to branch-promotion rules, each `{source, target, authors, head_ref_prefix}` (for example `source: main`, `target: stable`, `authors: [github-actions[bot]]`, `head_ref_prefix: auto/promote-`). Applies only where the self-authored sweep runs (`auto_merge.self_authored` on, at its ACMM level, with an App login). A pull request into `target`, opened by one of `authors` (exact login) from a same-repository head ref starting with `head_ref_prefix`, matches when `source` takes changes only through a pull request (classic protection requiring pull request reviews without force pushes, which needs the App's administration read, or an active ruleset `pull_request` rule; any number of approvals), the head commit's tree is, read live from GitHub, exactly the current tip tree of `source`, and the head is either the `source` tip (or an ancestor of it) or a single commit on the live `target` tip. It is then not flagged `sensitive_path` by the sentinel (every other rule still applies) and is merged by the self-authored sweep's `promotion` lane with no linked issue and no author tier, once GitHub's test merge onto the live target tip carries that same tree. Trust carries over: `target` inherits exactly `source`'s review guarantee, with the approvals and bypass actors its owner configured. The hive does not check classic `enforce_admins` or `bypass_pull_request_allowances` and cannot see ruleset bypass actors, so an admin or bypass actor who can push to `source` without a pull request reaches `target` too; for the commit-tree shape it does not review the promotion commit's author, message or trailers (`Signed-off-by`, `[skip ci]`), which land in `target`'s history as they are with the merge method. Required checks on `target`, holds, `needs-owner-merge`, `human_merge_paths`, the review verdict hold, the intent gate, `squash_only` and the expected head SHA still apply. The hive never updates a branch any rule names, lane or no lane: `require_current_base` is replaced by the test-merge check, and a target that requires up-to-date branches, a serialized repository, or a test merge that differs hands the promotion back to a person (shown as a hand merge). The author is not trusted for anything else and no label is a trust signal. Validation: `source` and `target` differ, at least one author, no empty field, one rule per `target`; the dashboard and admin MCP also require the repository to be in `project.repos`, and a rule for a repository that later leaves it is ignored, not a load error. Dashboard: Settings → Features → Auto-merge → **Branch promotions that merge without a person**; admin MCP `auto_merge.update` `promotions`. See [hive-merge.md](../hive-merge.md#branch-promotion-pull-requests). |
| `auto_merge.human_merge_title_prefixes` | `["⚠️", "⚠"]` | PR-title prefixes that mean "breaking change — owner merges" (U+26A0 with or without the VS16 selector by default, matched after trimming leading whitespace). One shared predicate, `automerge.RequiresHumanMerge(pr)`, runs where each lane computes eligibility — App self-merge, label-queued, trusted-author and contributor lanes, plus the refetch before a merge — so a matching PR is never merged by hive and never fronts a merge train, however green and however approved. The PR parks at stage 090 *Ready for human merge* with the `human merge` chip and reason *breaking change — owner merges*; the owner merges it with **Approve & merge as maintainer** or on GitHub. Hive posts one writeback-gated comment saying it will wait for a human. Set to `[]` to turn the title rule off. Added after a ⚠️-titled PR was auto-merged by the trusted-author lane while its owner was still deciding whether to ship it. |
| `auto_merge.human_merge_labels` | `["needs-owner-merge"]` | Labels (case-insensitive, trimmed) that carry the same "a person merges this" meaning as the title prefixes above; either match is enough. Set to `[]` to turn the label rule off. |
| `auto_merge.require_current_base` | unset | Repo list (`owner/repo`) with an explicit **on** override for the current-base merge gate (Settings → Repos → "Merge only on current base"). On a gated repo the App self-merge, trusted-author and contributor lanes only merge a head that contains the current base tip. A green head tested against an older base is updated with GitHub update-branch (a merge commit; no author commit is rewritten) and merges once CI is green on the new head, so a semantic conflict with work merged since turns that PR red instead of breaking the base ([#13634](https://github.com/hivecommons/hive/issues/13634), [#15335](https://github.com/hivecommons/hive/issues/15335)). Costs one compare call per merge candidate. Listing a repo here is also **strict**: a behind head the App cannot update (fork without maintainer edits, branch protection or a missing `contents: write`) is parked (`fork-not-editable` / `update-branch`) rather than merged as tested. Wins over `skip_current_base` and over the default. A dependency bot's branch (`renovate/*` head ref, or a Renovate, Dependabot or Mergeraptor author) is never updated: on a listed repo, or when GitHub itself reports it `behind`, it holds as `behind` until the bot rebases it; a repo gated only by the default merges it as tested (projectbluefin/utah#1097). On v6, a base that refused a direct merge as merge-queue-only (`merge-queue-required`) in the last 24 hours is not updated: GitHub's queue tests base plus PR itself; the PR stays at `100-merge-queue` for a person to enqueue (projectbluefin/finpilot#599). |
| `auto_merge.require_current_base_default` | `false` | Hive-wide default of the current-base gate for repos in neither `require_current_base` nor `skip_current_base` (Settings → Features → Auto-merge → "Merge only on current base"). **Off** by default: the merge train already update-branches overlapping siblings, so the gate is being soaked per repo (hive's own hive first, via `require_current_base`) before any hive turns it on everywhere. When `true`, a behind head the App cannot update merges as it was tested, with one WARN per PR (`automerge current-base gate: … merging as tested`), so fork-heavy repos are not parked wholesale. |
| `auto_merge.skip_current_base` | unset | Repo list (`owner/repo`) with an explicit **off** override for the current-base gate (Settings → Repos → "Merge only on current base" unchecked): a green head there merges even if the base has moved, whatever `require_current_base_default` says. An explicit `require_current_base` entry wins over this list. |
| `auto_merge.merge_forward_trusted_human` | unset (off) | Repo list (`owner/repo`) where a `role/trusted` + `author/human` PR on a same-repo branch that GitHub reports as conflicting (`dirty`) gets the base merged into its head as one App-authored, signed-off merge commit via the GitHub merges API (no human commit is rewritten), then merges once CI is green on the new head. A real conflict pushes nothing and posts one `<!-- hive:merge-forward-conflict head=… -->` note naming the files both sides changed. Fork heads and dependency-bot branches (`renovate/*` head ref, or a Renovate, Dependabot or Mergeraptor author) are never written. Attempted once per head (#13636). |
| `auto_merge.branch_updates.max_per_repo_per_sweep` | `5`; `0` uses the default | How many branch updates (GitHub's update-branch, each of which starts a full CI run on the new head) one automerge lane may make in one repository in one sweep. Counted per repository, in the self-authored, trusted-author and contributor lanes; before [#26219](https://github.com/hivecommons/hive/issues/26219) it was a fixed 5 shared by every repository in a self-authored sweep, and the other two lanes had none. A pull request past the budget waits at stage/100 with lane reason `behind-update-budget-exhausted` and is retried on the next sweep. |
| `auto_merge.branch_updates.merge_ready_only_on_strict_base` | `true` | On a base branch that requires up-to-date branches only one pull request can merge per base tip, so every update beyond the next one to merge is a CI run that is paid again after each merge ([#26219](https://github.com/hivecommons/hive/issues/26219)). With this on, a repository where GitHub reports a pull request `behind` (which it does only for such a base) is handled like one listed in `auto_merge.require_current_base`: a behind pull request is updated only once it is approved and green on its current head, one per base at a time through [the merge train's base refresh](../hive-merge.md#base-refresh-on-the-merge-train-one-refresh-owner-no-ready-work-blockade), and the rest wait in the order they became ready, the longest-open first among those that were already waiting — `base-refresh:queued-behind#N` behind a pull request they share a build-affecting file with, and `base-refresh:github-requires-current-branch` when they overlap no other train, because GitHub itself allows one pull request to refresh per base tip ([#26258](https://github.com/hivecommons/hive/issues/26258)). A behind pull request that is still in review, returned to its author or red is not updated. A ready successor never passes the head being refreshed there, and a changelog-only base move still refreshes (GitHub refuses the stale head either way). The repository stays under the rule for one hour from the `behind` answer that last noted it (while under the rule the lanes no longer ask, so later answers do not extend it; the next `behind` answer after it runs out re-notes the repository within the same evaluation). The rule outranks `auto_merge.skip_current_base`: GitHub itself refuses the stale head, so a repository opted out of the current-base gate by list is still gated once one of its pull requests is reported `behind`. `false` restores the earlier behaviour: every behind pull request a lane may update is updated, within the budget above. |
| `auto_merge.merge_train.enabled` | `true` | **Settings → Auto-merge → Merge train → Conflict-aware merge train.** Conflict-aware merge train in every automerge lane (hive, trusted-author, contributor) ([#15117](https://github.com/hivecommons/hive/issues/15117)). Each sweep groups the open approved / mergeable-pending PRs of one repo+base by overlapping changed files (`GET /pulls/{n}/files`, cached per head SHA) and lets ONE front per group merge — ordered readiness first: a head the lane last saw at the merge gate (green, approved, soaking or waiting on a sweep) leads, one it has not evaluated since its push comes next, one still at CI / Review trails, then clean-mergeable before behind, then oldest; recomputed every pass, so a member that turns green moves up and one that turns red moves back — while the others wait at stage/080 with lane reason `merge-train:queued-behind#<front>:<pos>/<size>:…` (tracker pill "In merge queue · 3 of 4 · ~4m", never a human stage, never `needs-rebase` as a human flag). The moment the front merges, of the siblings whose branch is merely `behind` only the incoming front — the next seat in the order — gets `PUT /pulls/{n}/update-branch` (an approved sibling too: GitHub will not merge a behind head, and a merge-eligible approve is carried across the clean base merge the update makes, so the sibling is not sent back to review; see [Delta re-review](../review-swarm.md#delta-re-review-reviewdelta_rereview-reviewdelta_trivial_lines-reviewdelta_max_age)), so a member further back gets one new head when it fronts instead of one per merge ahead of it; on a current-base-gated repository the update is skipped and the separate [merge-train base refresh](../hive-merge.md#base-refresh-on-the-merge-train-one-refresh-owner-no-ready-work-blockade) owner refreshes the next admitted head; a `dirty` one is still handed to the fixer's rebase-resolve episode (`requested_by: merge-train`, the shared two-attempt guard of [#15104](https://github.com/hivecommons/hive/pull/15104); the fixer router still requires a head the hive can push to, so a fork without maintainer edits stays on the plain `conflicting` path for a person). A dependency bot's branch (`renovate/*` head ref, or a Renovate, Dependabot or Mergeraptor author) gets neither — behind or dirty, sibling or front, the bot rebases it itself (projectbluefin/utah#1097). A head the lane last saw blocked on its own (red required check, terminal hold, permanent merge refusal) never fronts, and a group whose best member is blocked imposes no ordering (fail-open) — nobody waits behind a PR that is not moving. One INFO line `merge train` per order change, not per cycle. The queue carries one PR per issue: when two open PRs declare the same `Fixes #N`, the sweep keeps one and holds the other with lane reason `merge-train:duplicate-of#<winner>:<issue>/0:0/0:` (tracker pill "Duplicate of #15402 · needs a pick"; *Let hive decide* supersedes, [#15395](https://github.com/hivecommons/hive/issues/15395)). That pick sees one lane; when the two claimants sit in different lanes (the hive's own PR and a trusted human's PR for one issue) every lane holds its candidate with lane reason `merge-train:claim-conflict#<other>:<issue>/0:0/0:` and the log line `same-issue claim conflict undecided: #A vs #B`, so neither is admitted until a decision is recorded on one head or the other PR closes — the PR parks at 085, the chevron reads "held · duplicate of #B · needs decision", and the row's options name the concrete PRs; the hive recommends and never picks ([#15810](https://github.com/hivecommons/hive/issues/15810)). Both rules hold only heads at the merge gate ([#17439](https://github.com/hivecommons/hive/issues/17439)): a same-issue PR still running CI or awaiting review is evaluated as usual (its row reads CI / Review) and is held at the merge point only if it gets there; the first PR at the merge point keeps the issue (among several already at the gate: green first, then the earlier-opened), and the pick stands until that PR closes or is blocked for good — a check going red mid-run does not flip it. `false` restores independent per-PR evaluation. A PR GitHub reports conflicting on its own, or one at stage/072 returned-to-contributor (label or stage record), is never a member nor counted in the train's size and draws no train idle comment; a conflicting PR rides only while the train itself is repairing it (its rebase requested behind a merged front, loop guard not spent) ([#15395](https://github.com/hivecommons/hive/issues/15395)). |
| `auto_merge.merge_train.max_rebase_attempts` | `2`; `0` uses the default | **Settings → Auto-merge → Merge train → Rebase attempts per front.** Loop guard: how many rebase-resolve requests the train makes for one PR behind one front. Past it the PR moves to stage/085 with the pill "Needs human decision · rebase failed twice" and the decision option "Rebase, then merge as maintainer". |
| `auto_merge.merge_train.front_green_within` | `45m`; Go duration, must be positive. hive.yaml only. | How long the front of a merge train may hold a base's refresh slot without merging, counted from taking the slot or from its latest refresh ([#26258](https://github.com/hivecommons/hive/issues/26258)). Past it the front yields to the next ready member (`merge train front yielded` in the log, `reason=not-merged-within-front-green-window`). The same duration is how long a front that yielded stands behind the other ready members while its head is unchanged. The default is one full CI run on the hives that reported the issue (30 to 44 minutes) plus margin; set it above your own CI time. |
| `auto_merge.merge_train.front_max_passes` | `3`; `0` is no limit, negative fails load. hive.yaml only. | How many ready pull requests outside a merge train may merge, in a row, past that train's front while the front is green on its refresh ([#26258](https://github.com/hivecommons/hive/issues/26258)). Each one moves the base and costs the front another refresh and CI run; the front keeps its slot and its place, and past the limit it merges first. Members of the front's own train always wait for it. |
| `auto_merge.merge_train.max_concurrent_refreshes` | `1`; `0` uses the default, negative fails load. hive.yaml only. | How many merge-train fronts with disjoint files may refresh side by side on one base ([#26258](https://github.com/hivecommons/hive/issues/26258)). Applies only where GitHub itself does not require up-to-date branches; where it does, the cap is 1. With `skip_disjoint_refresh` off, raising it buys no merges: a front refreshed beside another is behind again once the other merges and pays a second CI run, so the base still merges one pull request per CI cycle. Leave it at `1` unless `skip_disjoint_refresh` is on. A pull request that waits for a slot held by a train it is not in reads `base-refresh:refresh-slots-in-use`. |
| `auto_merge.merge_train.requeue_turns_per_pass` | `5`; `0` is off, negative fails load. hive.yaml only. | How many of the hive's own pull requests whose recorded front has merged or closed one lane pass over a repository evaluates again, by priority class and then oldest first ([#26371](https://github.com/hivecommons/hive/issues/26371)). Without it they wait for the self-authored lane's next full pass, which can be 20 to 35 minutes away. |
| `auto_merge.merge_train.refreshed_seat_window` | `30m`; Go duration, must be positive. hive.yaml only. | How long a merge-train seat follows a head the hive itself refreshed while CI runs on the refresh ([#26252](https://github.com/hivecommons/hive/issues/26252)). Past it the member leaves the train with the reason the lane found. |
| `auto_merge.merge_train.skip_disjoint_refresh` | `false`. hive.yaml only. | Treats a behind head as current when the base gained only commits that touch no file the pull request changes, so it merges as tested instead of paying a CI run for a refresh ([#26258](https://github.com/hivecommons/hive/issues/26258)). Never where GitHub requires up-to-date branches or the repository is listed in `auto_merge.require_current_base`, never past 10 base commits, never when the base delta touches a build or dependency file. An opt-in, off by default, and the owner's decision. The risk: pull requests that touch different files can still break each other (a changed interface, a package or dependency coupling that file names do not show); the pull request then merges on a base it was not tested against and the break shows only in CI on the base after the merge. |
| `auto_merge.merge_train.stack.repos[].repo` | unset: off everywhere. hive.yaml only. | Opts one `owner/repo` in to testing its ready merge-train members together on throwaway refs, so more than one can merge per CI run and none gets a new head ([#26315](https://github.com/hivecommons/hive/issues/26315)). Applies only on a base under the hive's own current-base rule; where GitHub requires up-to-date branches it does nothing. The repository's workflows must run on `hive-train/**` first: [Merge train tested as a stack](../hive-merge.md#merge-train-tested-as-a-stack). |
| `auto_merge.merge_train.stack.repos[].required_checks[]` | required for each repository. hive.yaml only. | The check names that must all conclude `success` on a ref before its member may merge. A skipped, cancelled or absent check is not a pass. A check left out of this list is not verified on the merge result. |
| `auto_merge.merge_train.stack.repos[].depth` | the hive-wide `depth`. hive.yaml only. | Depth for this repository. |
| `auto_merge.merge_train.stack.depth` | `3`; `0` uses the default, negative fails load. hive.yaml only. | How many members are tested at once. A failure at position j wastes the CI runs of the members behind it. |
| `auto_merge.merge_train.stack.max_per_repo` | `1`; `0` uses the default, negative fails load. hive.yaml only. | How many bases of one repository may have a stack at the same time. A pull request on another base is refreshed on its own turn meanwhile. |
| `auto_merge.merge_train.stack.rerun_failed` | `false`. hive.yaml only. | Tests a failed ref once more before its member goes back to its author. |
| `auto_merge.merge_train.stack.proof_timeout` | `90m`; Go duration, must be positive. hive.yaml only. | How long a ref may wait for its required checks. Past it the base goes back to one refresh at a time for six hours and a WARN names the check. Set it above your longest CI run plus queueing. |
| `auto_merge.merge_train.stack.check_every` | `3m`; Go duration, must be positive. hive.yaml only. | How often the base and the unfinished refs are read. Lower is faster and spends more GitHub API calls. |
| `auto_merge.pr_overlap.enabled` | `true` | Early comparison of every open pull-request head with every other ([#26250](https://github.com/hivecommons/hive/issues/26250)). Each automerge lane pass reports every pull request it lists and reads the file list (`GET /pulls/{n}/files`, the read the merge train already makes and shares) of a head it has not compared yet; the comparison is in memory and costs no API call per pair. The result is `head_overlap` on `GET /api/stage-tracker`. The comparison itself changes no merge gate and no review gate, but the hand-out order is built on it: `auto_merge.pr_overlap.outside_trains_first` (default on) orders and withholds rework by these trains. `false` records nothing, reads nothing for the comparison, removes `head_overlap` from the payload and turns `outside_trains_first` off with it. State: `/data/pr-overlap.json`. See [hive-merge.md](../hive-merge.md#merge-trains-seen-early-every-open-head-compared). |
| `auto_merge.pr_overlap.max_file_reads_per_pass` | `10`; `0` uses the default | How many file-list reads one automerge lane pass may spend in one repository on heads not yet compared. A head past the budget is read on a later pass, so a repository with 100 open pull requests is compared after ten passes and costs one read per push after that. A head the merge train already read costs no read and no budget. |
| `auto_merge.pr_overlap.adjacent_lines` | `3`; `0` requires the hunks to touch | How many lines may lie between two pull requests' hunks in one file for them still to count as changing the same lines (`same-lines`, the level that predicts a rebase). |
| `auto_merge.pr_overlap.group_by` | `lines` | Which relations put two pull requests in one early merge train: `lines` groups the pull requests expected to force each other to rebase (`same-lines` and `same-file-unknown-lines`); `files` also groups pull requests that change different parts of one file, the rule the merge lane applies once pull requests are merge-ready. Any other value fails config validation. |
| `auto_merge.pr_overlap.consolidation_min_file_share_pct` | `50`; `0` uses the default; at most `100` | The share of a train's files that at least two members must change before a train whose members all have one kind of author is reported as a consolidation candidate (`consolidation.reasons` contains `same-author-kind-and-files`). A train whose members all close the same issue is a candidate whatever the share (`same-issue`). The signal is for a person: the hive never consolidates, closes or retargets a pull request because of it. |
| `auto_merge.pr_overlap.outside_trains_first` | `true`; needs `auto_merge.pr_overlap.enabled` | Hand-out mode ([#26263](https://github.com/hivecommons/hive/issues/26263)): pull requests in no merge train are handed out before train members, so work that no later merge can undo is done first and the trains are worked when nothing else waits. Priority items (starred by a counted user, opened by a listed end user, high-priority label) keep their place whether or not they are in a train. Of a train only the front is offered for rework whose only cause is its base (behind or conflicting, no failing check of its own, no changes requested); a waiting member is on the lane's `withheld` list with reason `merge_train_waits_for_front` until it is the front. Two kinds of waiting member are exempt and offered anyway: a priority item, and a member past `train_member_max_wait_minutes`; when its base is its only problem it carries no `merge_train_no_rebase`, because the rebase is the work. A waiting member with a defect of its own is still offered, marked `merge_train_no_rebase`. Applies to the role-work lanes (rework and review order) and the relay's fix selection. `false` hands out as before. |
| `auto_merge.pr_overlap.outside_trains_threshold` | `0` | Train members are put after the other items only while more than this many pull requests outside trains are ready to merge or up for rework in the same repository. `0` means the trains are worked as soon as nothing outside them is waiting. |
| `auto_merge.pr_overlap.train_member_max_wait_minutes` | `240`; `0` uses the default | The longest a train member is put after the others or withheld for its turn, counted from when it entered its current stage (from when the hive first saw it in a train, when it has no stage record). Past it the member is handed out like a pull request outside trains, and its row says so. |
| `auto_merge.native_merge_queue.enabled` | `false` | Opt-in: once the lane's gates pass, enqueue the PR into GitHub's native merge queue (App auth only) instead of merging directly, and withdraw only Hive's own entries when the PR loses eligibility ([#15198](https://github.com/hivecommons/hive/issues/15198)). Off keeps the pre-queue behaviour everywhere, including the `merge-queue-required` park. See [native-merge-queue.md](../native-merge-queue.md). |
| `auto_merge.native_merge_queue.repos` | unset (every watched repo once enabled) | `owner/repo` allow-list for the hand-off, matched case-insensitively. |
| `auto_merge.native_merge_queue.skip_current_base_gate` | `false` | Explicitly lets a queue-enabled base bypass the `auto_merge.require_current_base` gate and the `behind` update-branch, because the merge group re-tests the merged result and a pushed head drops the PR from the queue. Off keeps both gates in force on queue bases. |
| `auto_merge.pr_gate.mode` | `off` | Lets the hive publish the PR-contents merge gate as commit statuses on the exact PR head, for repositories whose required `verify PR contents` check comes from a `pull_request_target` workflow. `off` posts nothing. `shadow` posts only `verify PR contents (hive)` and logs a comparison with the workflow result. `enforce` posts the real `verify PR contents`, `PR Type` and `PR Issue` statuses once the grant check confirms the write grant (runs as `shadow` until then, posts nothing while the grant is missing). Needs the Hive App Commit statuses read and write grant; see [GitHub App setup](../github-app-setup.md#pr-contents-gate-posted-by-the-hive). |
| `auto_merge.pr_gate.repos` | empty | Explicit repository scope (`owner/repo`) for `auto_merge.pr_gate.mode`. Empty means no repository: a mode other than `off` without a listed repository is rejected at load. |
| `auto_merge.native_merge_queue.probe_ttl` | `30m` | How long one base branch's `isMergeQueueEnabled` GraphQL answer is cached before re-reading. |
| `auto_merge.queue_aware_base_sync` | `shadow` | Queue-aware base sync (#22645): `off` keeps today's behaviour, `shadow` only logs and counts each base sync of a BEHIND pull request that a queue-gated base (a `merge_queue` rule whose required checks all run on `merge_group`) would make unnecessary, with an estimated runner-minute cost, and `enforce` skips that sync. The probe reads the branch rules and the newest merge group, independently of `native_merge_queue.enabled`, and caches per base for `native_merge_queue.probe_ttl`. |
| `auto_merge.hive_superseding.auto_merge` | `true` | Owner rule: a PR the hive App itself opened to supersede another PR (`Supersedes #N` in its body — takeover, close-first adoption, re-author) auto-merges with no operator decision. A reviewer `requires_human`, security-sensitive included, is routed to the fixer as `changes_requested` instead of parking at `stage/085`; the head merges through the hive-authored lane once CI and review are clean. The only stops are an unacknowledged sentinel finding, a hold, exhausted fix attempts (CI still red / base still conflicting), or a conflict the hive already failed to rebase twice — each named in the 085 caption as `hive-superseder-hard-stop:<reason>`. `false` restores the old park. See [hive-merge.md](../hive-merge.md#hive-authored-superseding-prs-auto-merge). |
| `auto_merge.squash_only` | unset (no repo) | Repo list (`owner/repo`) whose branch policy forbids merge commits. Elsewhere, a `role/trusted` PR whose head mixes the contributor's commits with App-linked, App-signed ones (the hive's own in-place adoption fixes), every commit self-signed, is labelled `merge-method/merge` and merged with a merge commit instead of parking at `stage/085` as `adoption-stalled:hive-signoff-attribution`; a listed repo keeps squash-only policy and re-homes an in-place adoption to an App-authored superseder instead (#13975). |
| `auto_merge.credit_issue_authors` | `true` | Append `Co-authored-by: <login> <id+login@users.noreply.github.com>` for the human authors of the issues a PR closes (`Fixes|Closes|Resolves #N`) to the squash (or merge) commit message on every hive-performed merge, so reporters land on the contributor graph when an external clanker fixed their issue. Bots, the PR author and logins already credited on the branch are skipped; the logins are recorded as `issue_authors=` on the merge audit entry and in review evidence. One cached `GET /issues/{n}` per newly referenced issue. `false` leaves GitHub's default squash message untouched (#14581) but does not suppress the commit-author credit: every hive squash also names the branch's human commit authors independently of this flag ([hive-merge.md](../hive-merge.md#issue-author-credit-at-merge-time)). |
| `auto_merge.trusted_bot_skip_review` | `true` | The review swarm's verdict is advisory for PRs authored by a `trusted_bot_authors` login: a `requires_human` / `changes_requested` verdict is recorded but never holds the merge or routes the PR to "needs a person" — the lane's safety is the repo's CI. Set `false` to make bot PRs obey the swarm like the App's own. See [hive-merge.md](../hive-merge.md#trusted-bot-authors). |
| `auto_merge.bot_takeover.enabled` | `true` | When `github-actions[bot]` is in `auto_merge.trusted_bot_authors`, re-author its same-repo PRs whose required `pull_request` checks can never run (the bot opened them with a workflow `GITHUB_TOKEN`). After the head is older than both `min_head_age` and 30 minutes with no `pull_request` run, the App pushes the same change as one signed-off commit to `hive/takeover-<n>`, opens a PR with the original title/body plus `Supersedes #<n>`, comments `Superseded by #N` on the bot PR and closes it. One attempt per bot head SHA. See [hive-merge.md](../hive-merge.md#github-actionsbot-pr-takeover). |
| `auto_merge.dependency_bot_adopt.enabled` | `false` | **Settings → Features → Auto-merge → "Adopt red dependency-bot PRs that need a code change"**; admin MCP `auto_merge.update` field `dependency_bot_adopt_enabled`. When a Renovate/Dependabot/mergeraptor PR whose bot is in `auto_merge.trusted_bot_authors` reaches the dependency-bot red-CI hand-off (red on the same head for 4 hours, after the hive's one transient re-run if owed) and the review swarm's own verdict on that exact head is `changes_requested`, the sweep adds `adoption/supersede` (what the dashboard's Adopt decision adds) instead of handing the PR to a person, once per bot head. The adoption path copies it to `hive/adopt-<n>` and the fix loop repairs the copy. Kept for a person: no `changes_requested` verdict on the head, a hold or human-merge label/title, a head touching `auto_merge.human_merge_paths` (pin-only exception honored), stage adoption off, or `contributor_adopt` refused by the write-back gate. A failed label write falls back to the hand-off on the next pass. See [hive-merge.md](../hive-merge.md#dependency-bot-prs-that-need-a-code-change). |
| `auto_merge.dependency_bot_red_issue.enabled` | `false` | **Settings → Features → Auto-merge → "File a repository issue for red dependency-bot PRs whose checks pass on the base"**; admin MCP `auto_merge.update` field `dependency_bot_red_issue_enabled` (not widening: it merges nothing). Applies to any dependency-bot PR (Renovate, Dependabot, mergeraptor) in a GitHub repository; the bot need not be a trusted bot author. When its red-CI hand-off fires and adoption did not take the head, the sweep files one issue in that repository only when: the hive can name its own accounts and the `issue_file` gate admits it (checked before any read); at most 5 failing required checks, none failing on another open PR in the snapshot and none named by an open `[shared-ci]` incident; every failing check's newest run on the base tip concluded `success` (not skipped or neutral) after the head's failing run started; no run of the check passed on the head; and the failure reproduced one of two ways: in-suite (the head already contains that tip, and within one check suite of the head a failing attempt started after an earlier failing attempt finished, or the hive's transient re-run failed again) or across heads (the same checks failed on the PR's previous head, whoever pushed the newer one, with no passing run there and no transient, external, shared-CI or base-red triage; the newer head contains a base commit, its merge base with the tip, that the previous head lacks; and every failing check passed on that merge base itself, so a pass only on a tip the head is behind proves nothing); and the newest failing runs left failure-level error annotations beyond the exit code. At most 3 PRs per pass are checked; every other hand-off posts at once without an issue, and no hand-off waits. The issue links the PR and its failing runs (forge host only), quotes the errors, and asks for a repository fix rather than an edit to the bot's branch, saying what then has to happen on the PR for that bot. One issue per PR and failing check set, found again by a first-line body marker after a restart; an open marker issue the hive did not write, or a same-title issue the create reused that the hive did not write, is neither linked nor filed beside. A head behind a passing base gets no in-suite issue (Renovate may be asked to rebase by the stale-red pass; a person asks Dependabot). A PR still parked by its own red-CI hand-off for an earlier head is judged once for its newer red head (or retried for the hand-off's own head after a temporary refusal: the per-pass budget, a 5xx, a 429 or a rate-limited 403; at most 3 attempts per head, the budget not counted; any other 4xx is final), only while its needs-human label events still show the App's own label (read after the cheap checks, inside the budget), and gets the issue only, with no new PR comment. The hand-off and `needs-human` are unchanged apart from a line naming the issue; one note goes on the issue when the PR merges, closes or goes green, and the issue is never closed by the hive. See [hive-merge.md](../hive-merge.md#repository-issues-for-red-dependency-bot-prs) for the limitations. |
| `auto_merge.trusted_authors.enabled` | `false` | Enables the opt-in human-authored PR tier: Hive may merge a green PR only when the author already holds the required hive role and, by default, GitHub push/maintain/admin permission on that repo. |
| `auto_merge.trusted_authors.repos` | empty = all watched repos | Optional repo allow-list for the trusted-author tier. The dashboard renders this as a watched-repo multi-select; selecting nothing preserves the all-repos default. |
| `auto_merge.trusted_authors.require_role` | `merger` | Minimum `dashboard.authorized_users` role the PR author must hold (`merger` or `owner`). |
| `auto_merge.trusted_authors.require_github_permission` | `true` | Also require GitHub to report author write access; API errors fail closed. Fork PRs still need this check even if the setting is false. |
| `auto_merge.trusted_authors.exclude_labels` | `hold`, `do-not-merge`, `needs-human`, `needs-e2e` | Labels that keep a PR out of trusted-author auto-merge. `blocked` is refused by every merge lane whatever this list says (it is not a setting). |
| `auto_merge.contributor_lane.enabled` | `true` | Enables the contributor-lane tier: Hive merges a green, soaked, reviewer-approved PR whose author holds a `require_tiers` tier in the contributor registry (`registry_tiers_sufficient`), or whose linked issue carries this hive's App-authored `hive:claim kind=contributor` marker naming the PR author with a `tier=` in `require_tiers` and `verified=true`. Grants unattended merge only to contributors an operator granted such a tier and whose GitHub login was proven; set `false` to make every contributor PR wait for a human `/lgtm` + `/approve`. See [hive-merge.md](../hive-merge.md#contributor-lane-auto-merge). |
| `auto_merge.contributor_lane.soak_minutes` | `30` | How long the current head must stay green before the tier merges it; a new push restarts the soak. `0`/unset means the default (30); the shortest real soak is `1`. Also editable from the Activity Monitor's ⚙ → Toasts & timing ("Pre-merge soak"), which writes through `PUT /api/config/auto-merge`; the lane re-reads it on every pass, so a running soak follows the new window. |
| `auto_merge.contributor_lane.require_reviewer_verdict` | `true` | Require an approving aggregate reviewer verdict or the lane's trusted-human release for the current head. Independently of this key, a hive with no reviewer agent never merges through the tier (`contributor-lane:no-reviewer`). With the key on and the review swarm off (`review.require_approval` or `review.fan_out` unset), no verdict is ever requested, so an unreviewed head parks at 085 as `contributor-lane:review-off` rather than waiting at 050. In-place adopted PRs use this contributor-lane `RequireReviewerVerdict`, not the governor's `mergeReviewGate`; superseding App-authored PRs use the normal self-authored gate. |
| `auto_merge.contributor_lane.require_tiers` | `trusted`, `merger` | Contributor trust tiers whose verified claims the tier may merge. Only operator-granted tiers (`trusted`, `merger`, `advisor`) are accepted; `newcomer` and `contributor` are rejected at validation. |
| `auto_merge.contributor_lane.registry_tiers_sufficient` | `true` | Admit a PR whose author's contributor-registry profile carries a `require_tiers` tier without a linked issue or `hive:claim` marker (logged as `contributor-lane:registry-trusted`). All other gates still apply. `false` requires the claim marker for every contributor. |
| `auto_merge.contributor_lane.auto_promotion_scope` | `hive` | Where the clean-merged-PR ratchet (`auto_merge.contributor_tier.auto_promote_after_merged`) counts an author's merges: `hive` counts across every repository the hive manages (one `search/issues` query finds the repos holding the author's merges; the PR's own repo is always walked first), `repo` counts only the PR's repository. Revert and sentinel-alert evidence blocks promotion in either scope. |
| `auto_merge.contributor_tier.auto_promote_after_merged` | `5` | Clean merged PRs (no revert, no sentinel label, not undone by a later merged revert) after which the contributor lane treats an author as `trusted` without an operator grant, unless the registry marks them `revoked`. Negative disables the ratchet. |
| `auto_merge.contributor_lane.approve_held_runs_for_registry_trusted` | `true` | When the registry path admitted the PR author and the lane stops at `required-check-missing:<ctx>` (or at `ci-unverified` with every `pull_request` run on the head held), approve the head's `action_required` workflow runs once per hive process (`POST /repos/{owner}/{repo}/actions/runs/{id}/approve`; only fork `pull_request` runs and Actions-bot runs, the ones GitHub accepts; a 403 is not retried until the head changes or the App gains Actions write), post one `hive:contributor-held-runs-approved` audit comment and log `contributor-lane approved held runs`. Never acts for claim-marker, auto-promoted or association admissions, sentinel/exclude-labelled PRs, or diffs touching `.github/workflows/**`. Needs the App's **Actions: Read and write** permission. See [hive-merge.md](../hive-merge.md#contributor-lane-auto-merge). |
| `auto_merge.contributor_lane.owner_approval_releases_workflow_fence` | `true` | A hive owner / trusted merger's explicit approval on the **current** head — a GitHub `APPROVED` review on that commit, or a `/hive decision approve` (typed on the PR by the merger, alone or followed by a reason, or from the dashboard) bound to it — releases the contributor lane's `contributor-lane:workflow-path` fence (never for a head that also removes tests, which stays `contributor-lane:tests-removed`), so the lane merges a PR editing `.github/workflows/**` / `.github/actions/**` itself once CI, soak and the other gates are clear. On a repository whose hive auto-merge is off the hive never merges, so the audit comment says a person merges it instead ([projectbluefin/actions#752](https://github.com/projectbluefin/actions/pull/752)). The same approval answers a `requires_human` reviewer verdict on that head (a typed one is recorded as the decision, logging `typed approval recorded as the answer to the reviewer's requires_human question`); `/hive approve` answers the verdict but never releases the fence, so on the owner's own PR, where GitHub refuses the self-review, `/hive decision approve` is the one command for both ([Danathar/zfs-aurora-complex#254](https://github.com/Danathar/zfs-aurora-complex/pull/254)). Logs `workflow-path fence released by owner approval`, leaves one `hive:workflow-approval` audit comment per head, which says whether the verdict is answered; approval on an older head does not count, except across the hive's own base refresh: when only GitHub-verified App merges of the base branch (at most five) separate the approved head from the current one and the PR's three-dot diff is unchanged, the approval carries over and the lane logs `workflow-path fence approval carried over hive base refresh`. Any contributor push re-arms the fence. An unmarked approval binds to the PR `updated_at` pinned on the hive's first sweep of the head, not to the push, so one typed between the push and that sweep is judged stale and must be typed again ([#14754](https://github.com/hivecommons/hive/issues/14754)). Needs the App's **Workflows: Read and write**; without it the merge is refused, the PR is marked `hive:unauthorized` (`merge-workflow-path`) and parks at 090 for a person's click. `false` keeps every workflow-path PR a person's merge ([#14664](https://github.com/hivecommons/hive/issues/14664)). A head that also touches `auto_merge.human_merge_paths` is a person's merge either way: the human-merge-path rule refuses it after the approval, so the stage never asks for one and parks the reviewed, green, soaked head at 090 under the human-merge-path reason (a PR the pin-only exception might admit keeps the ask). See [hive-merge.md](../hive-merge.md#contributor-lane-auto-merge). |
| `auto_merge.contributor_lane.workflow_fence_scope` | `all` | Which CI workflow / action edits trip the `contributor-lane:workflow-path` fence. `all` fences every edit under `.github/workflows/**` or `.github/actions/**`. `human_merge_paths` fences only a workflow / action file that also matches the repository's `auto_merge.human_merge_paths` (the human-merge hold's matcher), so routine workflow edits go through review, CI and soak without an owner's approval. Fails closed: a repository with no `human_merge_paths` entry keeps the full fence, a renamed workflow / action file always trips it, and a head GitHub refused to merge for want of the App's **Workflows: Read and write** is marked `hive:unauthorized` (`merge-workflow-path`) and stays fenced. The tests-removed fence, Sentinel, the human-merge hold, the held-run approval guard (never for any workflow edit) and adoption's refusal to publish workflow edits upstream are unchanged. Sentinel's default `sensitive_path` list still labels such PRs `sentinel-alert`. Any other value is rejected on save and read as `all`. Owner-only through `PUT /api/config/auto-merge`; Settings → Features → Auto Merge → Contributor-lane auto-merge → **Workflow fence scope**. A repository can set its own value with `project.repo_policies[].workflow_fence_scope`. See [hive-merge.md](../hive-merge.md#contributor-lane-auto-merge). |
| `auto_merge.contributor_lane.repos` | empty = all watched repos | Optional repo allow-list for the contributor-lane tier (bare name or `owner/repo`). |
| `auto_merge.contributor_lane.exclude_labels` | `hold`, `do-not-merge`, `needs-human`, `blocked`, `needs-rebase`, `needs-e2e` | Labels that keep a PR out of contributor-lane auto-merge (`do-not-merge/*` always excluded; `blocked` is refused by every merge lane whatever this list says, and reads `label:blocked`). |
| `auto_merge.ci_rerun.enabled` | `false`. hive.yaml only. | Opt-in. Re-run red CI through the Actions API on a head nobody will push to: a head a worker released as `no_work_needed` ([#26368](https://github.com/hivecommons/hive/issues/26368)), and an optional run that timed out, with any `stale` run on the same head ([#26370](https://github.com/hivecommons/hive/issues/26370)). Never a cancelled run: GitHub does not say whether a person cancelled it, so once only cancelled runs are left the pull request is parked at 085 as `ci-rerun-cancelled:<workflow>`. Needs Actions write on the App; without it the pull request is parked as `unauthorized:rerun-ci`. Never pushes. |
| `auto_merge.ci_rerun.max_per_head` | `2`; `0` uses the default, negative fails load. hive.yaml only. | Re-runs of one workflow run on a head, counted by GitHub's run attempt (a person's re-run counts). Past it the pull request is parked at 085 as `ci-rerun-exhausted:<workflow>`. |
| `auto_merge.ci_rerun.required_check_report_grace` | `60m`; Go duration, `0` is off. hive.yaml only. | How long after the hive first saw an approved head a required check may stay unreported, with every run on the head finished, before the pull request is parked at 085 as `required-check-never-reported:<check>` ([#26370](https://github.com/hivecommons/hive/issues/26370)). Works with `ci_rerun.enabled` off. |
| `auto_merge.ci_awareness.enabled` | `true` | Every automerge lane (contributor, self-authored and trusted-bot, queued, trusted-author, the serialized lane's final authorize, the native merge queue enqueue, the merge-request relay and the Prow self-satisfy pass) checks **every** GitHub Actions workflow run on the PR head at its merge step, not only the required checks: it holds while any run on the head SHA, or on the head branch since the push, is queued, waiting or in progress, whatever its event (`ci-in-flight:<workflows>`), and while the latest run of any workflow on the head failed (`ci-failed-run:<workflow>=<conclusion>`). A listing GitHub refuses fails closed (`ci-runs-unreadable`); under rate-limit caution a cold read is deferred (`ci-awareness-deferred`). `false` restores required-checks-only gating. See [hive-merge.md](../hive-merge.md#ci-aware-merge-gate). |
| `auto_merge.ci_awareness.block_on_failed_runs` | `true` | Hold the merge while the latest run of any workflow on the head concluded `failure`, `cancelled`, `timed_out` or `startup_failure` (a `pull_request_target` run GitHub's default block refused is not counted). A later green run of the same workflow on the same head clears it. |
| `auto_merge.ci_awareness.lookback_runs` | `50` | Completed runs per repository the adaptive soak learns run times from (max 100). A workflow that ran on the head but is not in that window is read by workflow ID (at most 3 per evaluation). Cached 6h. |
| `auto_merge.ci_awareness.percentile` | `90` | Run-time percentile taken as a workflow's typical duration (successful and failed runs; cancelled and skipped runs are cut short and not sampled). |
| `auto_merge.ci_awareness.margin_minutes` | `10` | Added to the slowest relevant workflow's typical duration. The contributor lane's soak is `max(contributor_lane.soak_minutes, slowest + margin)`; relevant workflows are those that ran on the head (any event) and those that normally run for pull requests. The merge comment and the relay refusal name the workflow ("windows-e2e-nightly typically takes 94m (p90 of 12 runs) + 10m margin"). |
| `auto_merge.ci_awareness.max_soak_minutes` | `360` | Caps the adaptive soak. It never shortens `contributor_lane.soak_minutes`. |
| `auto_merge.ci_awareness.max_advisory_hold_minutes` | `30` | How long an **advisory** in-flight run may hold a merge: one whose workflow produced checks on the head but none in the repository's required set (`auto_merge.required_checks`, per-repository override included — branch protection is not read for this). Past the bound the gate proceeds on the required checks and logs the release once; the reason and the stage caption say `ci-in-flight:<workflow> (advisory, held 12m/30m)`. A run in the required set holds without bound. Where no required set is declared every run keeps the unbounded hold and `ignore_workflows` is the configured advisory list. See [hive-merge.md](../hive-merge.md#ci-aware-merge-gate). |
| `auto_merge.ci_awareness.ignore_workflows` | empty | Workflow names or file names (`labeler.yml`) the gate neither waits for nor blocks on, case-insensitive. |
| `auto_merge.ci_awareness.hold_labels` | `needs-e2e` | Labels that hold a PR at every lane's merge step (`merge-hold:label:<label>`, stage 085). An explicit empty list holds on none. |
| `auto_merge.ci_awareness.hold_title_markers` | `do not merge`, `do-not-merge` | Title phrases, matched case-insensitively anywhere in the title, that hold a PR at every lane's merge step (`merge-hold:title:<marker>`, stage 085), so `[DO NOT MERGE]` holds. An explicit empty list holds on none. |

Owners can edit `auto_merge.trusted_authors.*`, `auto_merge.contributor_lane.*`,
`auto_merge.require_current_base`, `auto_merge.squash_only`,
`auto_merge.human_merge_paths` and `auto_merge.human_merge_pin_only` from
**Settings → Features → Auto-merge** (the last four under **Per-repository
merge policy**, picking from `project.repos` and saving each value as
`owner/repo`; a repo outside `project.repos` is refused). The dashboard writes the same
owner-only `/api/config/auto-merge` overlay as the other auto-merge controls, so
hosted spoke changes survive restarts without editing `hive.yaml`.

### Human-merge pin-only rollout

**Availability:** the automerge sweep lanes and `/approve` (#16266) and the
GitHub relay (#16265) enforce the exception. Minimum
supported version: the first deployed v5 release containing the schema/classifier
(#16262), relay (#16265), sweep (#16266), and hold-release admission integration
(#16269; wired into the stage-label pass for a later qualifying head). No
released version is established here; do not assume an existing
`candidate`, `latest`, or `stable` tag contains all four. Record the actual image
digest/version and live positive/negative evidence in projectbluefin/utah#1082
before enabling that rollout.

The additive configuration (schema #16262; enforced by the automerge sweep lanes
and `/approve` per #16266, and the GitHub relay per #16265) is:

```yaml
auto_merge:
  human_merge_paths:
    projectbluefin/utah: [".github/workflows/**", "Containerfile"]
  human_merge_pin_only:
    projectbluefin/utah:
      enabled: true
      paths: [".github/workflows/*.yml", "Containerfile"]
      kinds: [action-sha, image-digest, version-pin]
      trusted_authors: [approved-maintenance-login] # replace with approved identities
```

| Field | Default / contract |
| --- | --- |
| Repository key | Case-insensitive `owner/repo`; configure each consumer separately. |
| `enabled` | Absent/false preserves the existing human-merge-path gate. |
| `paths` | Explicit allowed paths within the protected path matches, not a replacement for `human_merge_paths`. Required when enabled. |
| `kinds` | Explicit subset of `action-sha`, `image-digest`, `version-pin`, `action-sha-ref`; unknown kinds rejected. Required when enabled. An `action-sha` pin is admitted only when the upstream repo's `tags/<version comment>` (annotated tags dereferenced) points at the new SHA, or, without a comment, the SHA is an ancestor of the upstream default branch; any lookup failure holds. A change of major version (`# v4` → `# v7` on an action or companion line, `1.2.3` → `2.0.0` on a `version-pin` line, up or down) is never a pin and holds the PR; the same major version (`# v4` → `# v4.2.0`) still is. A short note after the version comment (`# v2.90.7 (just)`, `# v1 # zizmor: ignore[...]`; at most 80 printable ASCII characters, no backtick or `$`) is allowed when it is identical on the old and the new line, and is not part of the version the tag check reads. `action-sha-ref` is described below the table. |
| `trusted_authors` | Explicit author allowlist; required when enabled. Matched against the PR author login and against the author login of every commit behind the head; each commit must also be committed by GitHub (`web-flow`) or by a trusted login and carry a GitHub-verified signature, since GitHub verifies the committer, not the author (web-flow-committed bot commits qualify; human authors must commit and sign as themselves). Not permission to trust arbitrary bot-looking logins. |

**The `action-sha-ref` kind.** A workflow often passes the commit it pins a
reusable workflow at on as an input, so a dependency bump changes a bare
`key: <40-hex>` line next to the `uses:` line, sometimes in another workflow
file too:

```yaml
    uses: some-org/shared/.github/workflows/test.yml@<sha> # v1
    with:
      test_ref: <sha> # v1
```

`action-sha-ref` lets such a line through. It is off unless listed, and it
admits nothing by itself: the line must carry exactly the old and the new
commit of a `uses:` pin that `action-sha` accepts in the same pull request
(in any file the exception covers), with the key unchanged. So list it
together with `action-sha`, for example `kinds: [action-sha, action-sha-ref]`;
listed without `action-sha` it has no effect, and every bare SHA line is
refused. A bare SHA line with no matching `uses:` bump keeps the whole pull
request a person's merge. The commit is the `uses:` pin's own, so the
upstream check on that pin covers it and nothing more is looked up. The full
rule is in [hive-merge.md](../hive-merge.md), under "Bare SHA lines that
follow a `uses:` pin".

**Setting it.** On a build that has the editor, owners set the exception from
**Settings → Features → Auto-merge → Pin bumps that skip the hand merge**, one
row per repository that has paths a person must merge: on/off, the paths, the
kinds and the trusted authors. The same value goes through `PUT`/`PATCH
/api/config/auto-merge` as `human_merge_pin_only` (the whole map, like
`human_merge_paths`; `{}` clears it) or through the admin MCP operation
`auto_merge.update`, which changes one repository and keeps the others. The
endpoint checks it with the same rules `hive.yaml` loads under and refuses an
enabled entry it adds or changes for a repository with no `human_merge_paths`,
where the exception would never apply. It saves to the dashboard overlay and
applies at once, with no restart: the sweep lanes and `/approve` read it on
every evaluation, and the write refreshes the merge-request relay's copy. A
change that cannot be saved is rolled back.

On an older build, edit the controller's active `hive.yaml` seed, not the
consumer image repo. The config file watcher loads the seed plus dashboard
overlay after a debounced file change and logs `config reloaded from file`; a
rejected reload logs `config reload failed` and does not install the change.
See [config layering](../config-layering.md) for seed/overlay precedence.

Qualification requires a complete exact-head diff and trusted author, not just
SHA-shaped text. The exception never bypasses native required checks or producer
bindings, strict freshness, current review, substantive objections, unrelated
holds, or configured soak. Mixed logic/permissions/credential/trust-boundary
changes remain a person's merge. A candidate such as projectbluefin/utah#1068
must qualify again on its then-current head.

Path holds carry the legacy marker plus an exact-head attribution marker only
for newly applied holds. The shared release API fails closed on human-applied
or re-added holds, legacy/edited/ambiguous markers, or missing label timeline.
It only accepts one App-applied hold event immediately before the App notice;
older hold cycles are conservatively retained. Admission integration must call
it only after qualification, re-read labels, and keep all other gates. This is
not a manual hold-removal runbook or evidence that automatic release is already
wired in the running controller.

**When a lane leaves the merge to a person (`stage/090-ready-for-human-merge`).**
A PR no lane vouches for — an untrusted author (`contributor-lane:author-association`,
`untrusted-author-role`, `author-permission-missing`, `fork-non-member`, the
claim-tier family), workflow files, a manual-merge path — parks at 090 with a
*Ready for human merge* pill whose tooltip names the reason and the fix in plain
words (the config key and where in ⚙ / 👥 it is set). The Activity Monitor's ⋯
menu and needs-human popover lead with the two actions that do what the pill
asks ([#15078](https://github.com/hivecommons/hive/issues/15078)), both
`POST /api/repos/{owner}/{repo}/items/{n}/decision` and both limited to a
verified owner or an authorized user with the `merger` role:

| Decision | What it does | Audit / ledger |
|---|---|---|
| `merge-now` — *Merge PR…* (secondary; *Approve and let hive merge* leads) | Re-reads the PR at click time, then comments that @you merged it from the dashboard and merges it at once through the hive's GitHub App (`MergePRVia`, audit path `dashboard`), pinned to the head it read. Refused when the PR is merged or closed, or when you are its author, and answer `409` without writing anything when the head is not the one the row showed (the row sends it as the body's `head`) or moved between the two reads; when its checks could not be read; when no CI checks reported on the head (a head with no check runs and no statuses is not green, so a push that starts no workflow refuses); when a check failed, naming it; or when `n` checks are still running. The DCO sign-off is one of those checks: a red or pending `DCO`/`dco` context refuses like any other, even though the dashboard's CI tally reports it apart. On a repository opted into `auto_merge.merge_train.stack`, the merge train's last tested-tree check runs here too, as the last thing before the merge call: a merge whose result is not the tested tree is refused with the stack's reason ([#26341](https://github.com/hivecommons/hive/issues/26341)), and the operator's audited change-request override is unchanged. | `repo_item_decision_merge`; `last_operator_action.action: merge-now`; toast *merged*. |
| `merge-now` on a PR whose `mergeable_state` is `dirty` or `behind` — *Rebase, then merge as maintainer* | Never a GitHub 405. A head that is not the one the row showed is refused with `409` before anything is recorded — the rebase path is not exempt from the click-time head check — and the approval itself is pinned to the head just read, so a commit pushed between that read and the approval refuses it instead of being rebased and merged unseen. Records your approval first (/lgtm + /approve naming you), arms a rebase-then-merge follow-through (`/data/rebase-merge-followups.json`), kicks the rebase (update-branch on the hive's own PR when only behind; otherwise the fixer lane, which owns a parked PR with an armed follow-through), and answers `202 rebase-queued`. A 2-minute ticker then reads the PR: `mergeable_state: clean` on the rebased head → merges it with your approval attributed; still `dirty` after 2 h, CI red, or no rebase within the deadline → `failed` with the conflicting files and the options *Adopt into fresh branch* / *Close as superseded* (also left as a note on the PR). Refused on a fork whose author has not allowed maintainer edits (`head-not-pushable`). The approval is bound to the head you read: a new head on a contributor's PR counts as the rebase only when GitHub says the hive committed it — update-branch under the App (author resolved to the App bot on a commit GitHub reports as *verified*) or a committer GitHub resolves to the App bot; a committer matched by the pane identity email domain alone, with no GitHub login resolved, also needs GitHub to report the commit as *verified*, and the author counts only when GitHub resolves it to the App bot and reports the commit as *verified* — GitHub derives the author login from a free-text email anyone can set ([#15182](https://github.com/hivecommons/hive/issues/15182), [#15421](https://github.com/hivecommons/hive/issues/15421)). **Operational prerequisite:** the fixer's own rebase of a contributor PR is a plain unsigned git commit (the push broker sets `commit.gpgsign=false`, and the signed-commit reconciler only re-signs PRs the App bot authored), so on a `dirty` contributor PR the follow-through settles `failed` (`foreign-head`) unless the fixer host signs its pushes with a key GitHub verifies against a pane-domain address; *Approve the new head & merge* on the fixer's head is the way out until then. A head anyone else pushes after your click settles the follow-through as `failed` (`foreign-head`) with nothing merged, a note on the PR, and *Approve the new head & merge* / *Close as superseded* as the ways out. | `repo_item_decision_merge` with `status: rebase-queued`; `last_operator_action.action: merge-now`, outcome `pending` → `applied` / `failed`, `followed[]` steps `approval-recorded`, `rebase-kicked`, `rebased`, `ci-green`, `merged` / `failed`; row `rebase_merge.state`; toast *rebase queued, merge to follow*. |
| `queue-merge` — *Approve and let hive merge* (lead) | Admits the head (`admitted_by: operator-approval:<you>`), leaves an `APPROVED` review in your name with a note, adds the automerge label (on a Prow repository, whose merge label is `lgtm`, Prow's `approved` label beside it: Tide needs both before it merges), and leaves the merge to the hive's auto-merge sweep, which merges through its own App on the next tick once CI is green and the head has soaked. On an untrusted author's PR that admission is the one thing that lets the trusted-author lane merge it: the lane's `untrusted-author-role` skip yields to the recorded approval for that exact head, and the merge comment names you (*merged by Hive on behalf of @you …*). Refused on your own PR, and refused with `409`, writing nothing, when a gating check on the head is already red — the DCO sign-off included — naming the check; checks still running do not refuse, the sweep waits for them ([#25635](https://github.com/hivecommons/hive/issues/25635)). | `repo_item_decision_queue_merge`; `last_operator_action.action: queue-merge`; toast *approved — hive will merge on the next tick once CI is green*. |

**An open change request stops every approval and merge
([#20067](https://github.com/hivecommons/hive/issues/20067)).** While a
reviewer with write access or above has `CHANGES_REQUESTED` as their latest
review, the hive does not approve the PR, does not add `lgtm` or `approved`,
does not queue it and does not merge it: not the auto-merge sweep, the merge
train or GitHub's merge queue, the review swarm's approval, the agents' label
relay, *Let hive decide*, or any ACMM level including L6. Forgejo merges and
approval labels are gated the same way. The forge's own rules decide
"open": only the reviewer's latest `APPROVED` / `CHANGES_REQUESTED` /
`DISMISSED` review counts (a comment does not clear it), a change request on
an older head still counts, and the block lifts when that reviewer approves
or the review is dismissed. A change request from someone without write
access does not block. A review read that fails refuses (the gate fails
closed) and the next pass retries. Each gated attempt is audited as
`changes-requested-gate` with `outcome=blocked|overridden|unreadable`,
`action=`, `path=`, `reviewers=` and `review_ids=`.

`approve`, `merge-now` and `queue-merge` from the dashboard first answer
409 (`status: changes-requested`, `needs_override_reason: true`) naming each
open change request. The dashboard then asks you for a reason; resending the
decision with `override_reason` and `override_review_ids` (the change
requests it showed) records an override for exactly those change requests
(audited as `repo_item_decision_changes_requested_override` with the reason,
and again as `outcome=overridden` by each path it lets through). A change
request posted since the 409 answers 409 again, and an override lapses after
24 hours or a hive restart. The agents' label relay and the review swarm's
approval never honour an override. The hive's own earlier change request
does not block its own approval, which supersedes it on GitHub.

**Approve is the trust override for that head
([#15136](https://github.com/hivecommons/hive/issues/15136)).** Before, an
owner's Approve on an untrusted-author PR was reduced to the `/lgtm` +
`/approve` comments and the contributor lane's claim-tier rule then
adopt-superseded the PR the owner had just approved. Now every Approve
variant — `approve`, `queue-merge`, `merge-now` — writes
`admitted_by: operator-approval:<login>` (with `admitted_head`,
`admitted_at`) on the PR's stage record before touching GitHub, and the
response and audit detail carry `admitted_by`. While that admission stands
for the head: the contributor lane admits the author for that head
(`contributor-lane:operator-approval`; the merge comment names who
admitted it), **no adoption or supersede is permitted** — a due adoption
records `adopt_blocked_by: operator-admission` and the row reads *not
adopted: a maintainer approved this head; the hive merges it as-is* — and
the hive merges as-is after checks and soak (or at once for `merge-now`).
A new push drops the admission and the row asks again. A
`/hive decision approve` comment by a trusted merger is the same admission;
the engine derives it from the recorded approval and writes it back. An
explicit **Adopt** / **Re-author** from the dashboard is the person choosing
re-authoring and is not refused.

**Approve means "approved to proceed", not "merge this exact head whatever
happens".** The merge-as-is hold applies only while the head *is* mergeable
as-is. When the lane cannot land the approved head unchanged — the fork is
not editable by the App and sits behind the base (`fork-not-editable`),
it conflicts (`conflicting` / `not-mergeable` / `needs-rebase`), or a
commit lacks `Signed-off-by` (`dco-missing`) — the admission does not
block adoption: the hive adopts (re-authors the commits on a hive-owned
branch) and **carries the approval to its copy** (a decision approval
recorded on the copy's head; the copy's body says *Approval carried over:
@you approved #N at head …*). Logged as `a person admitted this head but
the hive cannot merge it as-is; adopting and carrying the approval`. Before
this, an approved fork PR that fell behind `v5` deadlocked: every cycle
refused adoption (*not adopted: a maintainer approved this head; the hive
merges it as-is*) while the merge itself failed on `fork-not-editable`.

**Adopt now always wins over an earlier Approve.** Recording the forced
adoption clears the `operator-admission` blocker at once, and the adoption
engine bypasses admission, presence, grace and `maintainer_policy` on its
next pass. The response is honest about timing: `status: adopted-now` with
the copy's number when the nudged pass opened it within the handler's wait,
else `status: adoption-queued` (*Adopting… (queued): the hive opens its copy
on its next stage pass*). Either way the row is in its acted state the
moment you click — `adoption.queued_by` / `takeover.forced_by` on the
payload, chip *adopting… (queued)*, caption *Adopting… (queued by @you …)*,
no *not adopted* blocker, **Adopt now** gone from the ⋯ menu and the
popover, no decision popover asking again — until the sweep lands and the
row reads *Adopted → #N*.

| You | Head mergeable as-is | Head not mergeable as-is (fork not editable + behind, conflicting, DCO missing) |
|---|---|---|
| **Approve** | admitted; hive merges it unchanged after checks and soak; no adoption | hive adopts (supersede), approval carried to the copy |
| **Adopt** / **Re-author** | hive adopts on the next pass (grace and policy still apply to a plain Adopt) | same |
| **Adopt now** (`force: true`) | hive adopts on the next pass regardless of an earlier Approve, presence, grace, policy; row acted at once | same |

| Decision | What it does | Audit / ledger |
|---|---|---|
| `re-author` — *Re-author as hive PR* | Offered as its own lead action on a 090 PR whose head cannot merge as-is — the stage record's commit check counted commits without a `Signed-off-by` (`dco_unsigned` / `dco_total` on the row). The popover and both Approve confirms say so **before** acting (*2 of 3 commits have no Signed-off-by, so a required DCO check refuses the merge*); approving never re-authors by itself. Re-author posts its own note and the `adoption/supersede` request label; the hive re-homes the commits on a hive-owned, signed-off branch and opens a superseding PR. Disabled with the reason on a person's PR (the hive does not re-author a human's PR — ask them to `git commit -s --amend`). | `repo_item_decision_adopt` with `decision=re-author`; `last_operator_action.action: re-author`; toast *adopted*. |

*Let hive decide* on a PR parked at 090 only for its author's trust takes the
decision instead of answering that it cannot merge
([#15173](https://github.com/hivecommons/hive/issues/15173)):

| PR head | Hive decides | ✓ hover |
|---|---|---|
| review passed (no reviewing / changes-requested / requires-human `review.verdict_labels` label), CI green, mergeable | approve — the same path as *Approve and let hive merge* (needs the `merger` role): admits the head (`admitted_by: operator-approval:<you>`), approves it and adds the automerge label (with Prow's `approved` beside `lgtm` on a Prow repository); no adoption, and the sweep merges the PR under its own number after soak | *hive decided: approve · review passed, CI green* |
| CI red | adopt in supersede mode | *hive decided: adopt · CI red* |
| conflicting | adopt in supersede mode to rebase | *hive decided: adopt · conflicting, needs rebase* |
| review not passed | adopt in supersede mode | *hive decided: adopt · review not passed* |

A sentinel alert, your own PR, a writer without the `merger` role on a good
head, adoption turned off, or any other 090 reason keep the plain-words
no-effect answer with the two merge buttons.


Two related repairs ride with the rebase-then-merge action
([#14822](https://github.com/hivecommons/hive/issues/14822)). The fixer
router now classifies a conflicting (`mergeable_state: dirty`) PR *before*
skipping rows parked at 085 *Needs human decision*, and a PR with an armed
follow-through is routed as pushable (like an in-place adoption), so a
parked PR that falls behind its base is no longer owned by no lane. And on
each unpark sweep the hive dismisses, with an Info log line
`dismissed self-inflicted changes_requested: source comment is hive's own /hive decision`,
any recorded changes-requested whose source comment is the hive's own
delegated `/hive decision` — the self-inflicted verdict the guard in
[#15063](https://github.com/hivecommons/hive/pull/15063) now prevents but
which older records still carried.

**Autonomous rebase-resolve** ([#15103](https://github.com/hivecommons/hive/issues/15103)).
No merge lane ever rebased a conflicting PR: the self and trusted-author
lanes stopped at `label:needs-rebase` before reaching the update-branch call,
and the fixer router only listed hive-authored or adopted PRs as rebase
work — so a PR the operator opened under their own identity through a
session agent sat `dirty` with nobody kicked to fix it. Now:

- **`behind` (clean update):** prow's `needs-rebase` label no longer blocks
  the self or trusted-author lane when GitHub says `mergeable_state: behind`
  — the lane's update-branch runs and clears the label.
- **`dirty` (real conflict):** the fixer router lists a trusted author's PR
  (`auto_merge.trusted_authors` enabled, repo allowed, author at the required
  role, head pushable, no exclude label, not a dependency-bot branch —
  `renovate/*` head ref or a Renovate, Dependabot or Mergeraptor author, which
  the bot rebases itself) as rebase work alongside the hive's
  own and adopted PRs. The kick says
  *rebase-resolve (attempt n/2): `gh pr checkout`, `git rebase origin/<base>`,
  resolve, re-run build and tests, `git push --force-with-lease` to the PR's
  OWN branch; do not open a new PR*. Loop guard: `/data/rebase-attempts.json`
  counts distinct dirty heads per PR — the first dirty head is attempt 1, a
  fixer push that is still dirty is attempt 2, a third dirty head is
  exhausted: the router stops listing the PR (Warn log
  `rebase attempts exhausted; leaving the conflict to a person`) and the row's
  gate pill reads **Rebase failed · 2/2 — needs a person**. While it runs the
  pill reads **Rebasing · attempt n/2** with the working cue; the episode
  clears as soon as the PR is no longer conflicting. The row payload carries
  `rebase: {attempt, max, exhausted, head, text}`.
- **Approve on a PR that is behind or conflicting** no longer promises that
  "the merge queue takes it from here" (the gate skips `conflicting` for
  good). The approval is recorded, the rebase episode opens in your name
  (`requested_by`, which admits the PR to the fixer router whoever opened it,
  as long as the hive can push to it; a hive-authored PR that is merely
  `behind` gets update-branch on the spot), the toast reads *Approved — #N
  conflicts with base; hive will rebase it next pass (attempt 1/2)* with a
  **Rebase, then merge as maintainer** button, the response carries
  `rebase: {attempt, max, …}`, and the row's *Approving…* cue clears as soon
  as the decision records.
- **Rebase, then merge as maintainer** uses the same task: a rebased head that
  is still dirty goes back to *Rebasing* (step `still-conflicting`, the 2 h
  rebase clock restarting) while attempts remain, and settles *failed* with
  the conflicting files once the guard is exhausted.

Neither widens who the lanes trust: to stop a contributor's PRs parking at 090
give them the `trusted` / `merger` tier under 👥 Contributors
(`auto_merge.contributor_lane.require_tiers`), add them as a repository
collaborator, or list them under `dashboard.authorized_users` with the
`merger` role.

Actionable merge failures surface as dashboard system alerts, deduplicated by
repo+reason and cleared by the next successful merge in that repo. Alerts name
the operator action: grant/install the App with Contents and Pull requests write,
approve fork PR workflow runs or relax the repo's fork-workflow approval
setting, adjust review/ruleset bypass or approve the PR, make a missing
required check report, or enable/use an allowed merge method. Conflicts go back
to the agent fix loop, and rate limits do not alert.

**The ACMM gate.** `self_authored: true` (or unset) is necessary but not
sufficient: the sweep only starts when the hive's `acmm_level` is **6 or
higher** (`config.SelfMergeMinACMMLevel`). An unset `acmm_level` fails closed
— a hive never gets self-merge by accident; the boot log records
`self-authored auto-merge sweep disabled: acmm_level below minimum (or
auto_merge.self_authored is off)` when either condition blocks it. This
matches the [ACMM policy matrix](../acmm-policy-matrix.md): below L6 all agent
PRs are hold-gated and nothing merges its own work. Runtime ACMM level changes
that cross this gate restart the request relay generation, so the sweep starts
or stops without a pod restart. Promotion into L6 does not release existing
level-applied holds; use `release_level_holds: true` on `PUT /api/packs/level`
for a deliberate one-off release, otherwise a human must remove `hold`. The
dashboard's L6 promotion notice lists the currently held App-authored PRs and
the watched repositories' auto-merge toggles; it is informational only.

**Eligibility per PR.** The sweep only ever considers open, non-draft PRs
authored by the App bot login itself (re-verified per PR, not just at listing
time — it never touches anyone else's PRs), that GitHub reports mergeable, and
whose head commit is green on the required checks. The head SHA is re-fetched
and re-verified at the merge step, so a push between evaluation and merge is
never squashed unchecked.

**Why `required_checks` exists.** Asking GitHub which checks a branch actually
requires (`GetRequiredStatusChecks`) needs the `administration:read` scope,
which the Hive GitHub App does not hold. Without a config-declared list the
sweep falls back to that API, then to the branch and ruleset payloads, and
finally to the operator-declared list. When the actual set is unknown, Hive
relies on GitHub's merge endpoint for required-check enforcement while ignoring
known metadata contexts and requiring real CI evidence locally. Declaring the
branch's real required set removes ambiguity. On hives that watch multiple
repositories, keep `auto_merge.required_checks` only as a default and put
repo-specific gates under `auto_merge.repos`:

```yaml
auto_merge:
  required_checks: [build-gate]   # default for repos without an override
  repos:
    console:
      required_checks: [build-gate]
    console-marketplace:
      required_checks: [static-validation, card-quality-gate, validate]
    homebrew-tap:
      required_checks: [brew-ci gate, unit tests + drift check]
    docs:
      required_checks: []
```

Repo keys may be bare names from `project.repos` or fully qualified
`owner/repo` names. If the configured list names a check that has never
reported on the PR head and GitHub's branch-protection/branch/ruleset fallback
chain returns a known actual set that does not include it, Hive logs a once per
repo warning (`automerge required_checks override does not match repo
protection`) and uses the actual set. If the actual set is unknown, Hive keeps
waiting on the configured list rather than silently weakening the gate.

When the branch reports no required checks (nothing is enforced server-side, so
a completed failing check-run or status on the head still blocks), or when the
required-check source remains unknown after the protection/branch/ruleset/config chain, Hive does not
let metadata-only contexts wedge trusted-author or self-authored merges. Known
merge/deploy metadata such as Prow `tide`, probot `DCO` when the lowercase prow
`dco` context has succeeded, and the existing ignorable allowlist are ignored
for the local status gate; when the source is unknown the merge endpoint still
enforces any server-side branch rule. Hive still fails closed with `ci-unverified` unless at least one
real, non-meta check-run has succeeded on the head SHA, so an unprotected branch
with only tide/DCO and no CI does not merge. The sweep logs the carve-out once
per PR as `automerge ignoring meta contexts on unprotected base`.
Completed failures are only deferred to the merge endpoint when the required
set is genuinely unknown; a known-empty set means GitHub enforces nothing, so
any completed non-meta, non-ignorable CI failure blocks locally with
`check-failure` / `status-failure` (#11489).

When `required_checks` is unset and GitHub's branch-protection API is not
available, the sweep also waits for every non-meta, non-ignorable PR-context
check-run name expected for the PR to appear on the new head. The reference is
the PR's previously evaluated head when known, otherwise the head SHA of the
most recently merged PR into the same base branch; base-branch commits are not
used because they include push-only workflows. Check-runs whose
`pull_requests` list is empty are excluded from the expected set. This avoids
the short post-push window where fast checks have passed but slower PR
workflows have not created check-runs yet, while `min_head_age` remains the
backstop when no PR-context reference is available.

**Rate-limit behavior.** The sweep ticks every 10 seconds on hives with ≤4
configured repos. Above that, the interval scales so the sweep's list+candidate
calls stay within 25% of the App's hourly REST allowance — a 45-repo hive on a
fixed 10s tick used to exceed the whole allowance on list calls alone and
starve every other GitHub caller, including the agents.
