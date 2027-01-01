# Dashboard REST API reference — Hub SaaS

Part of the [Dashboard REST API reference](../api-reference.md); see that page for how auth levels and `pkg/<file>.go` source citations (file only, never a line number) are read and checked. Edit this file for routes in this area; run `src/scripts/check-api-reference-citations.sh` to check that each cited file registers its route. A description too long for a table row goes in a `### <METHOD> <path>` section below the table, one sentence per line, linked from the Purpose cell.


| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/saas/my-hives` | Hub auth | My Hives. See [details](#get-apisaasmy-hives). | `pkg/hub/saas.go`, `pkg/hub/quadrant.go` |
| `GET` | `/api/hub/widget` | Hub auth | iPhone fleet widget ([#12148](https://github.com/hivecommons/hive/issues/12148)): every hive the caller can see (hub admins: all; others: hives they own or hold a role on; pool placeholders excluded), sorted by `act_issues + act_prs` descending. Per hive `id`, `project`, `url`, `online`, `acmm_level`, `issues`, `prs` (all open, from the heartbeat; 0 from spokes that do not report them), `act_issues`, `act_prs`, `agents_running`, `agents_total`, `last_heartbeat`; `totals` (`hives`, `online`, `need_you`, the same counts summed) and `history` (fleet `act_issues`/`act_prs` per 15-minute bucket, `t` in Unix seconds, at most 48 points). See [iOS widget](../ios-widget.md#fleet-widget-hub-mode) | `pkg/hub/saas.go` |
| `GET` | `/api/saas/usage` | Hub auth | Usage | `pkg/hub/saas.go` |
| `POST` | `/api/saas/hives` | Hub auth | Create Hive | `pkg/hub/saas.go` |
| `GET` | `/api/saas/hives/{id}/status` | Hub auth | Hive Status | `pkg/hub/saas.go` |
| `GET` | `/api/saas/hives/{id}/onboarding` | Hub auth (hive visible to the caller: owner, stored grant, or admin) | Getting-started gate, hub half (RFC [#22969](https://github.com/hivecommons/hive/issues/22969); the spoke gate landed with [#23061](https://github.com/hivecommons/hive/pull/23061)): proxies the spoke's `/api/onboarding/status` (`{done, steps:[{id, done, reason}]}`) so the My Hives page can show the setup path while the hive's forge app and model logins are not configured. The hub fetches the spoke's self-reported dashboard URL server-side (SSRF-guarded like the config proxy, no redirects, 10 s timeout) and vouches for the verified caller via `X-Hive-User`, the same vouching the auth-signin gateway does. `502` when the spoke is unreachable (the browser gate reads that as unknown and fails open); `no-store` | `pkg/hub/saas.go` |
| `POST` | `/api/saas/hives/{id}/pin-digest` | Hub auth (owner or admin) | Pin Digest - hold the spoke at an immutable image digest (`{"digest":"sha256:..."}` or `{"sha":"<short git SHA>"}`, optional `reason`) | `pkg/hub/digest_pin.go`, `pkg/hub/saas.go` |
| `POST` | `/api/saas/hives/{id}/unpin-digest` | Hub auth (owner or admin) | Unpin Digest - lift the pin and return to the tracked channel or branch tag | `pkg/hub/digest_pin.go`, `pkg/hub/saas.go` |
| `GET` | `/api/saas/hives/{id}/digest-pin` | Hub auth (owner or admin) | Digest Pin - the pin with provenance and whether the spoke reports running it | `pkg/hub/digest_pin.go`, `pkg/hub/saas.go` |
| `GET` | `/api/saas/hives/{id}/open` | Hub handler-specific | Open Hive. When the spoke answers 502/503/504 or has an upgrade in flight, serves the hub's branded waiting page (200) instead of redirecting; `?open_anyway=1` skips that gate. See [Opening a hive that is down or upgrading](../hosted-hive-upgrade-gate.md) | `pkg/hub/saas.go` |
| `GET` | `/api/saas/hives/{id}/open-status` | Hub handler-specific (same access check as `/open`) | Open gate status polled by the waiting page: `{ready, upgrading, targetVersion?}`; 401 signed out, 403 no access (identical for missing hives) | `pkg/hub/saas.go` |
| `DELETE` | `/api/saas/hives/{id}` | Hub auth (owner or admin) | Delete Hive | `pkg/hub/saas.go` |
| `POST` | `/api/saas/hives/{id}/upgrade` | Hub auth | Upgrade Hive - arms heartbeat delivery (`200 {"status":"upgrading"}`); a spoke already at its reachable target is a no-op `200 {"status":"current","current","target","channel","message"}`, not an error | `pkg/hub/saas.go` |
| `POST` | `/api/saas/hives/{id}/switch-branch` | Hub auth | Switch Branch | `pkg/hub/saas.go` |
| `PUT` | `/api/saas/hives/{id}/visibility` | Hub auth | Toggle Visibility: body `{is_public}`. Owner only (`403` otherwise). Also accepts a self-service `byo-` hive ID, where it sets the owner's choice on the self-service record | `pkg/hub/saas.go` |
| `PUT` | `/api/saas/hives/{id}/auto-upgrade` | Hub auth | Toggle Auto Upgrade | `pkg/hub/saas.go` |
| `POST` | `/api/saas/hives/{id}/upgrade-schedule/start` | Hub auth (owner or admin) | Start the open scheduled upgrade without bypassing rollout gates. Returns `409` if blocked, `403` if the caller is not the owner or a hub admin, `404` for an unknown hive. Body: `{"status","message"}`. | `pkg/hub/saas.go` |
| `PUT` | `/api/saas/hives/{id}/upgrade-schedule` | Hub auth (owner or admin) | Move today's unspent upgrade to a later Eastern time (`{"at":"YYYY-MM-DDTHH:MM"}`) without changing the recurring schedule. Returns `400` for an invalid or non-today `at`, `409` when no window is left to move today, `403` if the caller is not the owner or a hub admin, `404` for an unknown hive, `503` when Eastern time is unavailable. Body: `{"status","message"}`. | `pkg/hub/saas.go` |
| `DELETE` | `/api/saas/hives/{id}/upgrade-schedule` | Hub auth (owner or admin) | Clear the one-off time and restore the normal schedule. Returns `403` if the caller is not the owner or a hub admin, `404` for an unknown hive. Body: `{"status","message"}`. | `pkg/hub/saas.go` |
| `PUT` | `/api/saas/hives/{id}/upgrade-pause` | Hub auth (owner or admin), or the hive's own dashboard-token proof | Pause one hive's automatic upgrades for `{"minutes":N}` (1 to 10080). **Upgrade now** still works. Returns `400` for an invalid length, `409` when automatic upgrades are off, `403` if the caller is not the owner or a hub admin, `404` for an unknown hive. Body: `{"status","message"}`. | `pkg/hub/saas.go` |
| `DELETE` | `/api/saas/hives/{id}/upgrade-pause` | Hub auth (owner or admin), or the hive's own dashboard-token proof | End the pause. Returns `403` if the caller is not the owner or a hub admin, `404` for an unknown hive. Body: `{"status","message"}`. | `pkg/hub/saas.go` |
| `PUT` | `/api/saas/hives/{id}/name` | Hub auth | Rename Hive | `pkg/hub/saas.go` |
| `PUT` | `/api/saas/hives/{id}/charter` | Hub admin | Set the fleet-side charter override for one spoke ([#26148](https://github.com/hivecommons/hive/issues/26148), RFC #5691 slice 1). Body `{"charter":"..."}`: one line of plain text, at most 200 characters, no markup or links — `400` with the validator's reason otherwise, and `400` for a malformed body. `403` for a caller who is not a hub admin (the real, never impersonated, user). An empty value retires the charter (the fleet view shows none) rather than falling back to the spoke's own. Works for any registry row (hosted, BYO or self-service); `404` for an unknown hive. Returns `{ok, charter, charterSource}` | `pkg/hub/saas.go` |
| `DELETE` | `/api/saas/hives/{id}/charter` | Hub admin | Remove the charter override so the spoke's own `project.charter` stands again. `403`/`404` as for the PUT. Returns `{ok, charter, charterSource}` | `pkg/hub/saas.go` |
| `POST` | `/api/saas/hives/{id}/forge` | Hub auth | Switch Forge | `pkg/hub/saas.go` |
| `POST` | `/api/saas/hives/{id}/reset-app` | Hub auth | Reset App | `pkg/hub/saas.go` |
| `POST` | `/api/saas/hives/{id}/restart-spoke` | Hub auth | Restart Spoke | `pkg/hub/saas.go` |
| `POST` | `/api/saas/hives/{id}/breaker` | Hub auth | Pause / Resume Hive (fleet breaker) | `pkg/hub/saas.go` |
| `GET` | `/api/saas/hive-config/{hiveID}` | Hub auth | Proxy Hive Config | `pkg/hub/saas.go` |
| `GET` | `/api/saas/latest-sha` | Hub handler-specific | Latest SHA | `pkg/hub/saas.go` |
| `GET` | `/api/hub/release/stable-promotion` | Public | Stable Promotion State | `pkg/hub/saas.go` |
| `POST` | `/api/saas/hub/upgrade` | Hub handler-specific | Hub Self Upgrade | `pkg/hub/saas.go` |
| `PUT` | `/api/saas/hub/auto-upgrade` | Hub handler-specific | Hub Auto Upgrade | `pkg/hub/saas.go` |
| `PUT` | `/api/hub/release/stable-promotion` | Hub admin | Stable Promotion Toggle (audit-logged) | `pkg/hub/saas.go` |
| `GET` | `/api/saas/auth-check` | Hub handler-specific | Saa SAuth Check | `pkg/hub/saas.go` |
| `POST` | `/api/saas/user-token` | Hub auth | User Token | `pkg/hub/saas.go` |
| `GET` | `/api/saas/hives/{id}/access` | Hub auth | Access List | `pkg/hub/saas.go` |
| `GET` | `/api/saas/grantable-users` | Hub auth | Grantable Users | `pkg/hub/saas.go` |
| `POST` | `/api/saas/hives/{id}/access` | Hub auth | Access Add | `pkg/hub/saas.go` |
| `DELETE` | `/api/saas/hives/{id}/access/{username}` | Hub auth | Access Remove | `pkg/hub/saas.go` |
| `POST` | `/api/saas/hives/{id}/request-access` | Hub auth | Request Access | `pkg/hub/saas.go` |
| `GET` | `/api/saas/hives/{id}/requests` | Hub auth | Get Requests | `pkg/hub/saas.go` |
| `GET` | `/api/saas/hives/{id}/timeline` | Hub auth | Hive Timeline | `pkg/hub/saas.go` |
| `POST` | `/api/saas/hives/{id}/requests/{username}/approve` | Hub auth | Approve Request | `pkg/hub/saas.go` |
| `POST` | `/api/saas/hives/{id}/requests/{username}/deny` | Hub auth | Deny Request | `pkg/hub/saas.go` |
| `PUT` | `/api/saas/hives/{id}/approve-access/{username}` | Hub auth | Approve Access | `pkg/hub/saas.go` |
| `DELETE` | `/api/saas/hives/{id}/deny-access/{username}` | Hub auth | Deny Access | `pkg/hub/saas.go` |
| `GET` | `/api/saas/access-status` | Hub handler-specific | Access Status | `pkg/hub/saas.go` |
| `POST` | `/api/saas/request-provision` | Hub auth | Request Provision | `pkg/hub/saas.go` |
| `PUT` | `/api/saas/approve-provision/{username}` | Hub handler-specific | Approve Provision | `pkg/hub/saas.go` |
| `DELETE` | `/api/saas/deny-provision/{username}` | Hub handler-specific | Deny Provision | `pkg/hub/saas.go` |
| `GET` | `/api/saas/admin/available-placeholders` | Hub handler-specific | Available Placeholders | `pkg/hub/saas.go` |
| `GET` | `/api/saas/admin/users` | Hub handler-specific | Admin Users | `pkg/hub/saas.go` |

`GET /api/saas/admin/users` includes cached `affiliation`, `affiliation_source`, `affiliation_confidence` (only for a `colony:gitdm` or `colony:devstats` source), `cncf_contributions` (only while the hub devstats provider is on), `profile_bio`, `profile_location`, `public_activity`, `top_repo`, and `top_repo_url` fields for the Hub Admin Users **AFFILIATION** column. The cache identifies who a signup appears affiliated with from public GitHub/GHE footprint only, ranked as profile company, contributed-to repo owner/org (excluding the personal namespace), public org membership, then top-repo owner/independent fallback; bio/location are supporting tooltip context, and `public_activity` buckets recent public events as `quiet`, `active`, or `prolific`. Provider API refreshes are asynchronous and daily, so the table never blocks on GitHub/GHE and never requires Hive activity. Colony affiliation ([Hub affiliation from colony](../telemetry.md#hub-affiliation-from-colony)) ranks below an organization the user or an admin set on the hub (`affiliation_source` `user` or `admin`) and the GitHub/GHE profile company, and above the footprint heuristics.

| `PUT` | `/api/saas/admin/users/{username}` | Hub handler-specific | Admin Update User | `pkg/hub/saas.go` |
| `DELETE` | `/api/saas/admin/users/{username}` | Hub handler-specific | Admin Delete User | `pkg/hub/saas.go` |
| `POST` | `/api/saas/admin/impersonate/exit` | Hub handler-specific | Impersonate Exit | `pkg/hub/saas.go` |
| `POST` | `/api/saas/admin/impersonate/{username}` | Hub handler-specific | Impersonate Start | `pkg/hub/saas.go` |
| `GET` | `/api/saas/impersonation-status` | Hub auth | Impersonation Status | `pkg/hub/saas.go` |
| `POST` | `/api/saas/hives/{id}/assign` | Hub auth | Assign Hive | `pkg/hub/saas.go` |
| `POST` | `/api/saas/hives/{id}/reset-assignment` | Hub handler-specific | Reset Assignment | `pkg/hub/saas.go` |
| `GET` | `/api/saas/cluster-health` | Hub handler-specific | Cluster Health | `pkg/hub/saas.go` |
| `POST` | `/api/saas/admin/alert-ack` | Hub handler-specific | Alert Ack | `pkg/hub/saas.go` |
| `GET` | `/api/saas/admin/cluster-app-keys` | Hub handler-specific | Get Cluster App Keys | `pkg/hub/saas.go` |
| `PUT` | `/api/saas/admin/cluster-app-keys/{clusterID}` | Hub handler-specific | Put Cluster App Key | `pkg/hub/saas.go` |
| `POST` | `/api/saas/admin/hub-banner` | Hub handler-specific | Send Hub Banner | `pkg/hub/saas.go` |
| `DELETE` | `/api/saas/admin/hub-banner` | Hub handler-specific | Clear Hub Banner | `pkg/hub/saas.go` |
| `GET` | `/api/saas/admin/hub-banner` | Hub handler-specific | Get Hub Banner | `pkg/hub/saas.go` |
| `POST` | `/api/saas/slack/user/{username}` | Hub auth | Slack Message User | `pkg/hub/saas.go` |
| `POST` | `/api/saas/hives/{id}/slack` | Hub auth | Slack Message Hive Owner | `pkg/hub/saas.go` |
| `POST` | `/api/saas/admin/slack/broadcast` | Hub handler-specific | Slack Broadcast | `pkg/hub/saas.go` |
| `POST` | `/api/saas/admin/journey-snooze` | Hub handler-specific | Journey Snooze | `pkg/hub/saas.go` |
| `GET` | `/api/saas/admin/journey-status` | Hub handler-specific | Journey Status | `pkg/hub/saas.go` |
| `GET` | `/api/saas/me/country` | Hub auth | My Country Get | `pkg/hub/saas.go` |
| `PUT` | `/api/saas/me/country` | Hub auth | My Country Set (write blocked while impersonating) | `pkg/hub/saas.go` |
| `POST` | `/api/saas/lite/enroll` | Hub auth | Hive Lite Enroll | `pkg/hub/saas.go` |
| `PUT` | `/api/saas/hives/{id}/secondary-app` | Hub auth | Assign Secondary GitHub App | `pkg/hub/saas.go` |
| `POST` | `/api/saas/hives/{id}/agents/{agent}/restarts/reset` | Hub auth | Reset Agent Restart Counter | `pkg/hub/saas.go` |
| `GET` | `/api/saas/upgrade-pause` | Hub admin | Upgrade Kill-Switch State | `pkg/hub/saas.go` |
| `POST` | `/api/saas/upgrade-pause` | Hub admin | Upgrade Kill-Switch Toggle (audit-logged) | `pkg/hub/saas.go` |
| `GET` | `/api/saas/whoami` | Hub handler-specific | Session Identity (stable key + profile) | `pkg/hub/saas.go` |
| `GET` | `/api/saas/dibs/repos` | Hub handler-specific | Dibs Repo/Owner List (public, short shared cache) | `pkg/hub/saas.go` |
| `GET` | `/api/saas/hives/{id}/access-log` | Hub auth | Permission-Change Audit Log | `pkg/hub/saas.go` |
| `GET` | `/api/saas/admin/scale-settings` | Hub admin | Placeholder Pool Scale Settings Get | `pkg/hub/saas.go` |
| `POST` | `/api/saas/admin/scale-settings` | Hub admin | Placeholder Pool Scale Settings Set | `pkg/hub/saas.go` |
| `GET` | `/api/saas/admin/profile-share/counts` | Hub admin | Customers profile sharing: consent counts per hive (`hive_id`, `name`, `consents`, `awaiting_reconfirmation`). No person, field choice or value. `404` while `HIVE_HUB_CUSTOMERS_SHARE_ENABLED` is off | `pkg/hub/customer_consent.go` |
| `GET` | `/api/saas/admin/user-countries` | Hub admin | User Country Rollup | `pkg/hub/saas.go` |
| `GET` | `/api/saas/admin/auth-rollout` | Hub admin | Auth Rollout Readiness Summary | `pkg/hub/saas.go` |
| `GET` | `/api/saas/admin/notifications` | Hub admin | Hub Notifications Get | `pkg/hub/saas.go` |
| `PUT` | `/api/saas/admin/notifications` | Hub admin | Hub Notifications Update + hot reload | `pkg/hub/saas.go` |
| `GET` | `/api/saas/admin/key-generations` | Hub admin | Token-Crypto Key Generations | `pkg/hub/saas.go` |
| `POST` | `/api/saas/admin/rotate-master-key` | Hub admin | Rotate Token Master Key (double-call refused) | `pkg/hub/saas.go` |
| `GET` | `/api/saas/admin/advisory-diagnostics` | Hub admin | Fleet Advisory/App-State Diagnostics | `pkg/hub/saas.go` |
| `GET` | `/api/saas/admin/fleet-headroom` | Hub admin | Fleet Provider Headroom ([#26148](https://github.com/hivecommons/hive/issues/26148), RFC #5691 slice 2) See [details](#get-apisaasadminfleet-headroom). | `pkg/hub/saas.go` |
| `GET` | `/api/saas/admin/fleet-app-budget` | Hub admin | Fleet GitHub App Budget ([#26148](https://github.com/hivecommons/hive/issues/26148), RFC #5691 slice 3) See [details](#get-apisaasadminfleet-app-budget). | `pkg/hub/saas.go` |
| `POST` | `/api/route` | Hub admin | Route Recommendation ([#26148](https://github.com/hivecommons/hive/issues/26148), RFC #5691 slice 5) See [details](#post-apiroute). | `pkg/hub/saas.go` |
| `GET` | `/api/saas/admin/lfx-insights-projects` | Hub admin | Colony LFX Insights effective project set: `effective` slugs, and per project its `sources` (`pinned`, `derived`), the public fleet `repos` it was derived from, and why it was `dropped` (`excluded`, `over_cap`); plus the project map state (`fetched_at`, `next_fetch`, `ttl`, `pages`, `truncated`, the `walk` in progress, `last_error`), `fleet_skipped` counts per skip reason (never names) and `warnings` ([#20968](https://github.com/hivecommons/hive/issues/20968), [#20989](https://github.com/hivecommons/hive/issues/20989)) | `pkg/hub/saas.go` |
| `POST` | `/api/saas/hives/bulk` | Hub auth | Bulk Hive Action | `pkg/hub/saas_bulk.go` |
| `GET` | `/api/saas/build-contains` | Hub auth | Does each hive's running build contain a PR or commit ([#18915](https://github.com/hivecommons/hive/issues/18915)): `?q=<PR number or commit SHA>` returns `{query:{kind,pr?,commit?}, commit?, reason?, hives:[{id,name?,commit?,channel?,contains,reason?}]}` for the hives the caller can see in My Hives. `contains` is `yes`, `no` or `unknown`, computed from the hive's already-reported commit and repository ancestry: `yes` when the PR's merge commit (or the SHA) is the running commit or an ancestor, `no` when ancestry resolved and it is not (an unmerged PR is `no`), `unknown` (with `reason`) when the commit cannot be resolved or the lookup failed. Never a guess. `400` when `q` is neither a PR number nor a SHA. See [Build visibility](../release-channels.md) | `pkg/hub/build_contains.go` |
| `GET` | `/api/ask/status` | Hub auth | Browser session only (no bearer, no impersonation). Ask AI help status for the signed-in person: `enabled`, `text_version`, `disclosure`, `consented`, `docs_url`, `ai_label`. Registered only when `HIVE_ASK_ENABLED` is on and fully configured; otherwise `404`. Never returns the vendor key, project id or integration id. See [Ask AI help](../hub-deployment.md#ask-ai-help) | `pkg/hub/ask.go` |
| `PUT` | `/api/ask/consent` | Hub auth | Browser session only. Record the person's consent to the Ask disclosure: body `{text_version}`; `409` when the page showed an older text; `204` on success. One audit line, no text | `pkg/hub/ask.go` |
| `DELETE` | `/api/ask/consent` | Hub auth | Browser session only. Withdraw Ask consent; takes effect on the next request; `204` | `pkg/hub/ask.go` |
| `POST` | `/api/ask` | Hub auth | Browser session only. Ask a docs-help question: body `{question, section?, conversation?}` (`section` is an id from the closed list in `pkg/askai/sections.go`; `conversation` is the opaque handle from the previous answer). Always `200` with `{outcome, answer?, sources[]?, uncertain?, conversation?, retry_after_seconds?, message?, ai_generated, docs_url}`; `outcome` is one of `ok`, `no_cited_answer`, `refused_secret_shape`, `rate_limited`, `breaker_open`, `upstream_error`, `not_consented`, `invalid_question`. Only the question and the section label are sent to Kapa.ai | `pkg/hub/ask.go` |
| `GET` | `/api/ask/stats` | Hub admin | Ask cost view: counts by outcome, today's total against the daily budget, breaker state, effective limits. No per-person data | `pkg/hub/ask.go` |
| `GET` | `/ask-panel.js` | Hub handler-specific | Ask AI help panel script (`pkg/askai/web/ask-panel.js`), served only when Ask is on; `404` otherwise | `pkg/hub/ask.go` |
| `GET` | `/ask-panel.css` | Hub handler-specific | Ask AI help panel stylesheet, served only when Ask is on; `404` otherwise | `pkg/hub/ask.go` |
| `POST` | `/api/hub/ask/relay` | Per-hive heartbeat bearer | Ask AI help relay for hosted hives ([#19183](https://github.com/hivecommons/hive/issues/19183)): bearer plus `X-Hive-ID`; body `{question, section?, conversation?}` (no person field); answers the same result shape as `POST /api/ask` with `relay_disabled` for a hive that is not hosted, is listed in `HIVE_ASK_RELAY_DISABLED_HIVES`, or when `HIVE_ASK_RELAY_HIVES=none`. Charged against the hive's hourly quota and the hub-wide limits; conversation handles are bound to the hive. Registered only when Ask is on at the hub | `pkg/hub/ask.go` |

## Route details

Longer descriptions of the routes above, one sentence per line so branches that edit different sentences merge cleanly.

### GET /api/saas/my-hives

My Hives.
Each row carries `quadrant` and the payload carries `fleet_quadrant` ([#12458](https://github.com/hivecommons/hive/issues/12458)): `axes[]` of `{axis, score, scored, reason?, delta, nudge?, criteria[], measured, unmeasured, summary?, n?}` where each `criteria[]` entry is `{name, label, measured, value, display?, score, weight, how, good, reason?, n?}`;
every criterion maps to 0–100 on a fixed named curve, an axis is the weighted mean of its *measured* criteria only (an unmeasured criterion is listed with `reason` and excluded, never scored 0), `composite` averages the scored axes, and `fleet_quadrant` is the per-axis **median** across hives in view (`aggregate: "median"`, `n` hives) with each criterion's median value.
`delta` is the hive minus the fleet median.
Shape is additive over the earlier `axes[]{axis,score,scored,reason,delta,nudge}`/`composite`/`scored_axes` payload.
See [Fleet quadrant](../fleet-health.md#fleet-quadrant)


### GET /api/saas/admin/fleet-headroom

Fleet Provider Headroom ([#26148](https://github.com/hivecommons/hive/issues/26148), RFC #5691 slice 2): the spokes' heartbeat-reported provider capacity readings (RFC #5698 limit windows) aggregated by quota pool.
`{pools[], updated_at}`; each pool is `{provider, pool_key, pool_source, low_confidence, state, spokes[], binding_pace_pct_per_hour, binding_window}`.
`pool_key` is the operator-stated `pool_id` or the credential path the spoke's probe reads (`pool_source` `operator`/`credential`); provider-only grouping (no derivable identity) is marked `low_confidence`.
`state` is the worst across the pool's spokes of `ok`, `exhausted`, `stale`, `rate_limited`, `unauthenticated`, `unknown` — stale, unknown, unauthenticated, rate-limited and exhausted stay distinguishable; a reading whose `captured_at` is older than 30 minutes reads as `stale` (a spoke that stopped reporting keeps its last readings in the registry) and drops out of the pace.
Model-scoped limit windows are excluded from the state and from `binding_pace_pct_per_hour` (the minimum over account-wide windows of remaining-percent per hour-to-reset — the binding constraint a collapsed max would lose).
The hub aggregates what spokes reported and never calls a provider usage endpoint itself.
Per-spoke readings also ride each `/api/saas/my-hives` row the caller owns as `providerHeadroom` (owner/admin only; withheld from the public `/api/registry`)


### GET /api/saas/admin/fleet-app-budget

Fleet GitHub App Budget ([#26148](https://github.com/hivecommons/hive/issues/26148), RFC #5691 slice 3): the spokes' heartbeat-reported GitHub App installation rate-limit readings aggregated by App/installation ID.
`{installations[], updated_at}`; each installation is `{host, app_id, app_slug, installation_id, state, spokes[], min_remaining, reset_at, limit}`.
`state` is the worst across the installation's spokes of `ok`, `pressure` (remaining below a fifth of the hourly limit), `exhausted`, `stale`, `unknown`; a reading whose `captured_at` is older than 30 minutes reads as `stale` and does not feed `min_remaining`.
Installation IDs are forge-scoped, so the host is part of the key.
The hub aggregates what spokes reported — each spoke's reading is the passive core-bucket snapshot its REST transport keeps from response headers — and never mints an installation token or calls GitHub itself.
Each `/api/saas/my-hives` row the caller owns carries its spoke's reading as `githubAppBudget` (owner/admin only; withheld from the public `/api/registry`).
A spoke's first enumeration pass is staggered with jitter so a new spoke sharing an installation does not spend the budget in one burst (see docs/constellation-github-app-budget.md)


### POST /api/route

Route Recommendation ([#26148](https://github.com/hivecommons/hive/issues/26148), RFC #5691 slice 5): body `{github_host, org, repo, description?, allow_shared?}` (`repo` may be a bare name with `org`, an `owner/repo` path, or a URL).
Ranks the spokes on that GitHub host for the repo and answers `{target{github_host, repo}, status, recommended?, reason, claimed_by[], candidates[], recommendation_only, updated_at}`; each candidate is `{hive_id, name, charter, charter_source, score, eligible, reasons[]{signal, effect, detail}}` with signals `charter`, `org_coverage`, `repo_overlap`, `headroom`, `app_budget`, `freshness`.
`status` is `recommended` (one eligible spoke with a charter or org fit scores strictly highest), `unassigned` (no fit, a tie, or no spoke with a heartbeat in the last 30 minutes) or `refused` (another spoke already claims the repo and `allow_shared` is not set; the claimers are in `claimed_by`).
Recommendation-only: it reads a registry snapshot and never writes spoke config.
Admin-gated because the candidates carry the fleet-headroom and fleet-app-budget states (see docs/constellation-route-recommendations.md)
