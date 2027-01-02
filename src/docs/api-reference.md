# Dashboard REST API reference

Pragmatic v1 endpoint index, with one page per area under [`api-reference/`](api-reference/) and full v6 route details below, compiled by hand from route registrations in `src/pkg/dashboard/*.go` and `src/pkg/hub/*.go` (tests excluded). There is no generator; update this page and the affected area page in the same change that adds or renames a route. Area-page counts describe those pages, not the full v6 inventory below. The reference lists method, path, coarse auth level, and one-line purpose. The Source column cites the file that registers the route (`pkg/<file>.go`, no line number, so adding a route moves no other row); `src/scripts/check-api-reference-citations.sh` checks that each cited file registers it. Long descriptions live in a `### <METHOD> <path>` section below the table, one sentence per line. Request/response schemas are intentionally not hand-written here; see the handler source for exact payloads and validation.

Auth levels are derived from dashboard middleware (`isPublicPath`, dashboard token/session auth, and the `/api/v1` GitHub-token wrapper) or from hub route wrappers such as `requireAuth` (rows marked `Hub auth`) and `requireAdmin` (rows marked `Hub admin`). Hub rows marked handler-specific have no dashboard middleware; check the named handler for bearer secrets, admin checks, or public behavior.

History point limits, timestamp cutoffs, incremental cost reads and ETag/304 behavior are documented in [Dashboard history reads](dashboard-history-api.md).

## Areas

| Area | Page | Routes |
|---|---|---|
| Health, status, events | [`api-reference/health-status-events.md`](api-reference/health-status-events.md) | 52 |
| Snapshots and style | [`api-reference/snapshots-and-style.md`](api-reference/snapshots-and-style.md) | 5 |
| Auth and external accounts | [`api-reference/auth.md`](api-reference/auth.md) | 26 |
| Configuration | [`api-reference/configuration.md`](api-reference/configuration.md) | 153 |
| Agents and controls | [`api-reference/agents-and-controls.md`](api-reference/agents-and-controls.md) | 36 |
| Packs and ACMM | [`api-reference/packs-and-acmm.md`](api-reference/packs-and-acmm.md) | 18 |
| Cost, tokens, telemetry | [`api-reference/cost-tokens-telemetry.md`](api-reference/cost-tokens-telemetry.md) | 16 |
| Knowledge | [`api-reference/knowledge.md`](api-reference/knowledge.md) | 56 |
| Contribute | [`api-reference/contribute.md`](api-reference/contribute.md) | 101 |
| Nous / strategy lab | [`api-reference/nous.md`](api-reference/nous.md) | 25 |
| Inception | [`api-reference/inception.md`](api-reference/inception.md) | 14 |
| Beads | [`api-reference/beads.md`](api-reference/beads.md) | 5 |
| Sessions | [`api-reference/sessions.md`](api-reference/sessions.md) | 8 |
| Customers | [`api-reference/customers.md`](api-reference/customers.md) | 13 |
| Dashboard miscellaneous | [`api-reference/dashboard-misc.md`](api-reference/dashboard-misc.md) | 60 |
| Hub SaaS | [`api-reference/hub-saas.md`](api-reference/hub-saas.md) | 104 |
| Hub server | [`api-reference/hub-server.md`](api-reference/hub-server.md) | 52 |

## Health, status, events

Deep health's `checks.agents.<name>` reports `fail` and a `detail` when the
watchdog's latest observation is `no-session` or consecutive kick delivery
failures reach `dashboard.kick_failure_threshold` (default 3). A delivered
kick clears the failure streak; the post-restart hold is ignored. Paused and
disabled agents remain skipped. The same verdict reaches the hub health
summary and the `health_deep_read` diagnostic tool.

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/version` | Dashboard auth/session | Build/version metadata See [details](#get-apiversion). | `pkg/dashboard/api.go` |
| `GET` | `/api/version/release-notes` | Dashboard auth/session | Changelog gap between two revisions: `?from=<sha>&to=<channel-branch-tag-or-sha>` returns `{from:{sha,version?}, to:{sha,ref,version?}, sections:[{version,date,categories:{added,changed,fixed,security,deprecated}}], unreleased?, truncated, source, error?}` — the `CHANGELOG.md` release sections present at `to` and absent at `from`, newest first, plus (when `to` is not a release tag) the `changelog.d/` fragments new at `to` under an `Unreleased (in this build)` section. Fetch failures return `source: "unavailable"` with `error` rather than an error status; results are cached per (from, to) for an hour ([#11065](https://github.com/hivecommons/hive/issues/11065)) | `pkg/dashboard/api.go` |
| `POST` | `/api/release-channel` | Owner only | Hosted spoke self-service release-channel selector; relays `stable`/`candidate`/`edge` to the hub's existing switch-branch endpoint with the spoke dashboard-token proof, and reports the requested channel as pending until the Deployment image lands | `pkg/dashboard/api.go` |
| `GET` | `/api/health` | Public | Basic health probe. See [details](#get-apihealth). | `pkg/dashboard/server.go` |
| `GET` | `/api/health/deep` | Public | Deep health probe See [details](#get-apihealthdeep). | `pkg/dashboard/server.go` |
| `GET` | `/api/canvas/health` | Dashboard auth/session | Agent canvas health components (#23416 phase 1): read-only projection of the status snapshot onto the closed catalog (`stat` cards, "Agents needing attention" `table`), led by a "Needs attention" `text` card and a `link` to the control panel when agents are stopped (not held by schedule), need login, or are paused (#23502); `503` with no snapshot | `pkg/dashboard/api.go` |
| `GET` | `/api/canvas/ci` | Dashboard auth/session | Agent canvas CI components (#23503): `?hours=N` (default 24, capped at 168, as `/api/ci-cost`); for each managed repo reads the same cached workflow-runs listing `/api/ci-cost` serves and returns a `stat` of total CI runs in the window and a "CI runs by repo" `table` (`Repo`, `Runs`, `Completed`; busiest first, ties by name, capped at 50 rows), plus a `text` card naming repos whose runs could not be read; `503` when the hive manages no repos, `502` when no repo's runs could be read | `pkg/dashboard/api.go` |
| `GET` | `/api/livez` | Public | Kubernetes liveness probe | `pkg/dashboard/server.go` |
| `GET` | `/metrics` | Registered only when `HIVE_METRICS_ENABLED`; requires `Authorization: ****** (403 if the token is unset) | Prometheus metrics | `pkg/dashboard/server.go` |
| `GET` | `/api/status` | Dashboard auth/session | Dashboard aggregate status See [details](#get-apistatus). | `pkg/dashboard/server.go` |
| `GET` | `/api/status/summary` | Dashboard auth/session | Compact agent/governor/budget status summary for pollers, with the hive-wide `yourTurn` root-cause counts the phone widget reads (#13646); honors `Accept-Encoding: gzip` | `pkg/dashboard/server.go` |
| `GET` | `/api/clankers/roster` | Dashboard auth/session | The live Clanker roster behind the sidebar's **All agents** rows See [details](#get-apiclankersroster). | `pkg/dashboard/server.go` |
| `GET` | `/api/clankers/scale-history` | Dashboard auth/session | How many workers each agent had over the last 24 hours, behind the sparkline on the sidebar's **All agents** rows: `{v, start, step_s, agents:[{role, login, n:[…], busy:[…], change?:{at, from, to}}]}`. `n` and `busy` hold one value per five-minute bucket (288, oldest first, the last one still open), `start` is the first bucket's Unix time and `-1` means nothing was recorded. `busy` counts the workers that were neither idle nor connecting; `role` is empty for sessions that declared none; `change` is the newest change of the count. `Cache-Control: no-store` | `pkg/dashboard/api_work_flow.go` |
| `GET` | `/api/onboarding/status` | Dashboard auth/session (signed-in; 401 without an identity) | Getting-started gate state ([#22979](https://github.com/hivecommons/hive/issues/22979), RFC [#22969](https://github.com/hivecommons/hive/issues/22969)): `{done, steps: [{id, done, reason}]}` with the default required steps in order, `github-app` (the Forge App is installed and the forge is reachable; operator-side credential failures and permission problems report not done with the reason) and `logins` (at least one agent's model provider has confirmed credentials and no login prompt); `reason` is one plain line. Derived server-side from the status snapshot, never calling the forge, and the same object rides every status stream frame (`/api/events`) and `/api/status` as `onboarding`, so a client sees a step finish without polling. Presentation only: no other API is refused while steps are open | `pkg/dashboard/server.go` |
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

## Snapshots and style

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/style` | Public | Sanitized custom dashboard CSS | `pkg/dashboard/api.go` |
| `GET` | `/branding/custom.css` | Public | Operator branding stylesheet override, read per request, linked only when present at startup (see [branding](branding.md)) | `pkg/dashboard/server.go` |
| `GET` | `/api/snapshot/frame-ancestors` | Public | Snapshot framing allowlist | `pkg/dashboard/api.go` |
| `GET` | `/api/snapshot` | Public | Snapshot data | `pkg/dashboard/api.go` |
| `GET` | `/snapshot` | Public | Public read-only snapshot page | `pkg/dashboard/api.go` |

## Auth and external accounts

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/gh-auth` | Dashboard auth/session | GitHub Auth | `pkg/dashboard/api.go` |
| `GET` | `/api/gh-rate-limits` | Dashboard auth/session | GitHub Rate Limits: the core, GraphQL and search buckets, the API budget `mode` with its `recent` conserve and critical stretches (last 24h), `top_consumers` and the ETag cache. `projection` is the charged core burn per minute over the last 10 minutes, `agent:*` proxy calls included, with `calls_to_conserve` / `calls_to_critical`, the `conserve_at` / `critical_at` / `exhausted_at` reached before the reset or `lasts_until_reset`, and `top_burners`; `null` with `projection_reason` while there is too little history ([#23151](https://github.com/hivecommons/hive/issues/23151)). `?top=N` sets the `top_consumers` rows and `?usage=1` adds the per-caller hour; see [Burn rate and projected run-out](operator-reference/runtime-and-quota.md#burn-rate-and-projected-run-out) | `pkg/dashboard/api.go` |
| `GET` | `/api/security-advisories` | Dashboard auth/session | Security advisory counts for the account menu: per-state totals (`open` = triage + draft, `published`, `closed`) and a per-repo breakdown, read from GitHub at most every 15 minutes. Counts only, never advisory fields; `known: false` with a `reason` when the hive cannot see every advisory ([#24076](https://github.com/hivecommons/hive/issues/24076)) | `pkg/dashboard/api.go` |
| `GET` | `/api/gh-user-auth/status` | Public | GitHub User Auth Status | `pkg/dashboard/api.go` |
| `POST` | `/api/gh-user-auth/start` | Public | GitHub User Auth Start | `pkg/dashboard/api.go` |
| `POST` | `/api/gh-user-auth/poll` | Public | GitHub User Auth Poll | `pkg/dashboard/api.go` |
| `POST` | `/api/gh-user-auth/logout` | Public | GitHub User Auth Logout | `pkg/dashboard/api.go` |
| `GET` | `/api/gh-user-auth/session` | Public | GitHub User Auth Session | `pkg/dashboard/api.go` |
| `GET` | `/api/claude-auth/status` | Dashboard auth/session | Claude Auth Status: `logged_in` and `mode` (`long-lived token` or `dashboard sign-in`), never token material. Wrapped by the admin MCP `claude_auth_status` tool | `pkg/dashboard/claude_auth.go` |
| `POST` | `/api/claude-auth/start` | Dashboard auth/session | Claude Auth Start | `pkg/dashboard/claude_auth.go` |
| `POST` | `/api/claude-auth/exchange` | Dashboard auth/session | Claude Auth Exchange | `pkg/dashboard/claude_auth.go` |
| `POST` | `/api/claude-auth/logout` | Dashboard auth/session | Claude Auth Logout | `pkg/dashboard/claude_auth.go` |
| `GET` | `/api/copilot-auth/status` | Dashboard auth/session | Copilot Auth Status | `pkg/dashboard/copilot_auth.go` |
| `POST` | `/api/copilot-auth/start` | Owner only | Copilot Auth Start | `pkg/dashboard/copilot_auth.go` |
| `POST` | `/api/copilot-auth/logout` | Owner only | Copilot Auth Logout | `pkg/dashboard/copilot_auth.go` |
| `GET` | `/api/openrouter/connect/start` | Dashboard auth/session | Open Router Start | `pkg/dashboard/openrouter.go` |
| `GET` | `/api/openrouter/qr` | Dashboard auth/session | Open Router QR | `pkg/dashboard/openrouter.go` |
| `GET` | `/api/openrouter/models` | Dashboard auth/session | Open Router Models | `pkg/dashboard/openrouter.go` |
| `GET` | `/api/openrouter/credit` | Dashboard auth/session | Open Router Credit | `pkg/dashboard/openrouter.go` |
| `GET` | `/openrouter/callback` | Public | Open Router Callback | `pkg/dashboard/openrouter.go` |
| `POST` | `/api/github-app/recheck` | Dashboard auth/session | GitHub App Recheck | `pkg/dashboard/server.go` |
| `POST` | `/api/github-app/install-clicked` | Dashboard auth/session | GitHub App Install Clicked | `pkg/dashboard/server.go` |
| `GET` | `/gh-setup` | Public | GitHub App Setup Callback | `pkg/dashboard/server.go` |
| `GET` | `/api/github-owner-identity` | Owner only | The hive owner's GitHub identity for remote repos ([#18197](https://github.com/hivecommons/hive/issues/18197)): `connected`, `login`, `scope`, `connected_at`, `usable`, `reason`, `verified_at`, `scope_required` (`public_repo`), `private_repos_supported` (false) and `file` (the token file path on the spoke). Never the token | `pkg/dashboard/api.go` |
| `POST` | `/api/github-owner-identity/start` | Owner only | Start the consent: a GitHub device flow with the spoke's `oauth_client_id` asking for `public_repo`, separate from the scope-free login flow. Returns `user_code`, `verification_uri`, `expires_in`, `interval`, `scope` and the `flow_id` the poll must present. 502 when GitHub refused the device-code request | `pkg/dashboard/api.go` |
| `POST` | `/api/github-owner-identity/poll` | Owner only | Poll the consent with `{"flow_id"}`: `status` `pending` / `slow_down` (poll again), `complete` (with `login` and the identity) or `error`. On completion the granted scope must cover `public_repo`, the token must validate and the account must be the logged-in owner's; the identity is then stored on the spoke (`/data/secrets/github-owner-token`, `HIVE_GITHUB_OWNER_TOKEN_FILE` overrides) and the reference-repo policies re-resolve. 400 without a live flow or with the wrong `flow_id`; audited as `github_owner_identity_connected` / `_rejected` | `pkg/dashboard/api.go` |
| `DELETE` | `/api/github-owner-identity` | Owner only | Disconnect: removes the token file, drops every write-tier reference repo to read-only on the next pass, returns the previous `login` and a `note` that GitHub-side revocation is done under Settings → Applications on github.com; audited as `github_owner_identity_disconnected` | `pkg/dashboard/api.go` |

## Configuration

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/themes` | Dashboard auth/session | Embedded dashboard/contributor theme catalog with swatches for Settings → Appearance; `?scope=contributor` filters profile themes | `pkg/dashboard/api.go` |
| `GET` | `/api/theme.css` | Dashboard auth/session | Effective dashboard theme stylesheet with strong ETag / 304 support; `?theme=<id>` previews an embedded preset; `?scope=contributor` emits contributor token aliases and layers hive custom CSS | `pkg/dashboard/api.go` |
| `GET` | `/api/config` | Dashboard auth/session | Config | `pkg/dashboard/api.go` |
| `GET` | `/api/config/dashboard/theme` | Owner only | Dashboard theme selection, overrides, effective theme, and built-in catalog | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/dashboard/theme` | Owner only | Persist `dashboard.theme` and `dashboard.theme_overrides` with validation, CSS/background guardrails, and audit logging | `pkg/dashboard/api.go` |
| `GET` | `/api/config/download` | Owner only | Config Download | `pkg/dashboard/api.go` |
| `GET` | `/api/config/sla` | Owner only | Delivery SLA targets: `{targets:{start_to_pr_h,pr_to_merge_h,open_to_merge_h}, effective_targets:{...}, defaults:{...}}`, hours, from `sla.targets` in `hive.yaml` with defaults 4/24/72 | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/sla` | Owner only | Replace `sla.targets` (`{targets:{start_to_pr_h,pr_to_merge_h,open_to_merge_h}}`; each 0 (default) to 8760, validated before anything is persisted); the Throughput Delivery SLA panel recolours on the next status poll | `pkg/dashboard/api.go` |
| `GET` | `/api/skins` | Public | Skin catalogue: built-in skins (each theme preset as `hive/<id>@1.0.0`), installed library skins and saved skin documents, with swatches, surfaces, digest and validity, plus the hive `default` look, the `safe` skin, the `viewer_choice`/`allowed_sources` policy and the resolved selection/effective CSS and per-device layouts for the caller and `?device=`; `?surface=spoke\|contributor` filters built-ins (ADR-0102, #23000) | `pkg/dashboard/api.go` |
| `GET` | `/api/skin.css` | Public | Compiled skin CSS with ETag / 304: no `?skin=` is the current look (same bytes as `/api/theme.css`), `?skin=off` is safe mode, `?skin=hive/<id>[@version]` or a bare theme id serves a built-in; `?surface=` refuses a skin that does not apply there | `pkg/dashboard/api.go` |
| `GET` | `/api/skin/layout` | Public | Compiled skin layout snapshot (RFC #22969 S-17): merges a skin's `spec.layouts` base and form-factor blocks for `?surface=` and `?ff=` into the layout snapshot the dashboard applies (section order, collapsed, hidden, spans, regions, widget chart preferences) plus the skin identity and the `dashboard.skins.lock_layout` policy; no `?skin=` is the hive default, `?skin=off` is safe mode, and a look-only skin compiles to the identity snapshot (template order, nothing moved) | `pkg/dashboard/api.go` |
| `POST` | `/api/skins/import` | Verified owner only | Import one skin document (JSON, at most 1 MiB) into the local library at `/data/skins`; validated with coded plain-language problems (400), reserved owners `hive/`, `local/`, `me/` refused, a stored id+version is immutable (same digest 200 idempotent, different digest 409); audited as `skin_import` (RFC #22969 S-07) | `pkg/dashboard/api_skin.go`, `pkg/dashboard/api.go` |
| `GET` | `/api/skins/{owner}/{slug}/{version}` | Public | Installed skin manifest (metadata + digest, never the spec) | `pkg/dashboard/api_skin.go`, `pkg/dashboard/api.go` |
| `DELETE` | `/api/skins/{owner}/{slug}/{version}` | Verified owner only | Delete one pinned version from the local library; audited as `skin_delete` | `pkg/dashboard/api_skin.go`, `pkg/dashboard/api.go` |
| `GET` | `/api/config/dashboard/skin` | Owner only | Default skin (`dashboard.skin`, else the skin the theme keys map onto), the `dashboard.skins` policy, the `dashboard.onboarding` gate policy, and the acceptable skin ids | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/dashboard/skin` | Owner only | Set the default skin (empty, `local/overrides`, a built-in `hive/<id>[@1.0.0]` or an installed `<owner>/<slug>[@version]`) and optionally replace the `dashboard.skins` / `dashboard.onboarding` policy blocks; a built-in or palette skin syncs the `dashboard.theme` alias, and using the theme API hands the default back to the theme keys; audited as `config_dashboard_skin` (RFC #22969 S-05) | `pkg/dashboard/api.go` |
| `POST` | `/api/skins` | Dashboard auth/session | Validate, digest and save a skin document in `dashboard.skins.documents`; `select` also chooses it for the caller; refuses invalid documents with coded problems and reserves the `hive/` owner for built-ins | `pkg/dashboard/api_skins.go` |
| `POST` | `/api/skins/preview` | Dashboard auth/session | Validate a pasted or file-loaded skin without saving; returns coded problems, canonical JSON, digest, generated CSS and per-device layouts | `pkg/dashboard/api_skins.go` |
| `PUT` | `/api/skins/selection` | Dashboard auth/session (owner for `scope=hive`) | Persist a one-click choice per person, per device or as the hive default; a saved skin or a built-in id | `pkg/dashboard/api_skins.go` |
| `GET` | `/api/skins/schema` | Dashboard auth/session | Generated JSON Schema for a skin document | `pkg/dashboard/api_skins.go` |
| `GET` | `/api/skins/authoring` | Dashboard auth/session | Bounded prompt contract, schema and limits for agent-assisted authoring | `pkg/dashboard/api_skins.go` |
| `GET` | `/api/skins/document?id=<skin-id>` | Dashboard auth/session | One saved or built-in skin document for editing or duplicating | `pkg/dashboard/api_skins.go` |
| `DELETE` | `/api/skins/document?id=<skin-id>` | Owner only | Remove a saved skin and clear every selection that named it | `pkg/dashboard/api_skins.go` |
| `POST` | `/api/skins/palette` | Owner only | Extract a dominant palette from an uploaded PNG/JPEG/GIF screenshot or mood board (multipart `image` field, byte- and pixel-bounded, stdlib decoders only) and map it onto skin colour tokens; returns the palette, the mapped tokens and a validating starter document for Skin Studio | `pkg/dashboard/api_skins_import.go`, `pkg/dashboard/api_skins.go` |
| `POST` | `/api/skins/dtcg` | Owner only | Import a W3C Design Tokens (DTCG) JSON file (Figma variables, Tokens Studio, Penpot) into skin colour, type and spacing tokens, reporting matched and skipped source tokens | `pkg/dashboard/api_skins_import.go`, `pkg/dashboard/api_skins.go` |
| `GET` | `/api/config/export` | Owner only | Redacted JSON export of the effective config, layer files, side files, and provenance | `pkg/dashboard/api_config_export.go`, `pkg/dashboard/api.go` |
| `GET` | `/api/config/provenance` | Owner only | Config Provenance | `pkg/dashboard/api.go` |
| `GET` | `/api/config/variables` | Dashboard auth/session | Variables List | `pkg/dashboard/api.go` |
| `GET` | `/api/config/authorized-users` | Dashboard auth/session | Authorized Users List | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/variables/{name}` | Owner only | Variable Upsert | `pkg/dashboard/api.go` |
| `DELETE` | `/api/config/variables/{name}` | Owner only | Variable Delete | `pkg/dashboard/api.go` |

| `GET` | `/api/config/agent/{name}` | Dashboard auth/session | Agent Config Get | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/agent/{name}/general` | Owner only | Agent Config General. Wrapped by the admin MCP `agent.settings` operation | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/agent/{name}/cadences` | Owner only | Agent Config Cadences; each mode sent becomes operator-owned (`governor.cadence_owners`). Wrapped by the admin MCP `agent.cadences` operation | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/agent/{name}/models` | Owner only | Agent Config Models | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/agent/{name}/pipeline` | Owner only | Agent Config Pipeline | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/agent/{name}/hooks` | Owner only | Agent Config Hooks | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/agent/{name}/restrictions` | Owner only | Agent Config Restrictions | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/agent/{name}/stats` | Owner only | Agent Config Stats | `pkg/dashboard/api.go` |
| `GET` | `/api/config/agent/{name}/prompt` | Dashboard auth/session | Agent Prompt | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/agent/{name}/prompt` | Owner only | Agent Prompt Save | `pkg/dashboard/api.go` |
| `GET` | `/api/config/agent/{name}/export` | Dashboard auth/session | Agent Export | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/agent/{name}/channels` | Owner only | Agent Config Channels | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/agent/{name}/tools` | Owner only | Agent Config Tools | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/agent/{name}/connections` | Owner only | Agent Config Connections | `pkg/dashboard/api.go` |
| `GET` | `/api/config/agent/{name}/variables` | Dashboard auth/session | Per-agent Variables tab: the agent's own `${VAR}` definitions plus the hive-level ones it inherits (each flagged `overridden` when the agent redefines it) and the seed-only exec/http gate flags. Never returns values — only name, type, scope and a non-secret source hint | `pkg/dashboard/api_variables.go` |
| `PUT` | `/api/config/agent/{name}/variables/{var}` | Owner only | Create or update one per-agent variable (`static`/`env` only; `script`/`http` are 403 and seed-only; scope `template` or `both`; secret-looking static values rejected). Persisted on the agent entry; overrides a same-named hive-level variable in this agent's kick prompt | `pkg/dashboard/api_variables.go` |
| `DELETE` | `/api/config/agent/{name}/variables/{var}` | Owner only | Delete one per-agent variable (404 for inherited hive-level variables — delete those via `/api/config/variables/{name}`) | `pkg/dashboard/api_variables.go` |
| `GET` | `/api/config/stat-sources` | Dashboard auth/session | Stat Sources | `pkg/dashboard/api.go` |
| `GET` | `/api/config/governor` | Dashboard auth/session | Governor Config Get; honors `Accept-Encoding: gzip` | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/sensing` | Owner only | Governor Sensing | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/thresholds` | Owner only | Governor Thresholds | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/labels` | Owner only | Governor Labels | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/budget` | Owner only | Governor Budget | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/notifications` | Owner only | Governor Notifications | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/health` | Owner only | Governor Health | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/logging` | Owner only | Governor Logging | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/attribution` | Owner only | Governor Attribution | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/hub` | Owner only | Governor Hub | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/litellm` | Owner only | Governor Lite LLM | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/trajectory` | Owner only | Governor Trajectory | `pkg/dashboard/api.go` |
| `GET` | `/api/config/governor/backup` | Owner only | Backup Key Status (presence + safe source label; never the key value) | `pkg/dashboard/backup_key.go`, `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/backup` | Owner only | Backup Key Set (64-hex AES-256 key; stored 0600, path-only in `hive.yaml`) | `pkg/dashboard/backup_key.go`, `pkg/dashboard/api.go` |
| `DELETE` | `/api/config/governor/backup` | Owner only | Backup Key Clear (backups are refused again) | `pkg/dashboard/backup_key.go`, `pkg/dashboard/api.go` |
| `GET` | `/api/config/governor/bob` | Dashboard auth/session | Governor Bob Status | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/bob` | Owner only | Governor Bob Key | `pkg/dashboard/api.go` |
| `DELETE` | `/api/config/governor/bob` | Owner only | Governor Bob Key Clear | `pkg/dashboard/api.go` |

| `GET` | `/api/config/governor/cadence-scope` | Owner only | Governor Cadence Scope Get (`aggregate` or `per_repo`) | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/cadence-scope` | Owner only | Governor Cadence Scope Set (`cadenceScope`/`cadence_scope`: `aggregate`, `per_repo`, or empty for default) | `pkg/dashboard/api.go` |
| `POST` | `/api/config/governor/bob/test` | Dashboard auth/session | Governor Bob Key Test | `pkg/dashboard/api.go` |
| `POST` | `/api/config/governor/litellm/test` | Dashboard auth/session | Governor Lite LLMTest | `pkg/dashboard/api.go` |
| `GET` | `/api/config/governor/gateways` | Dashboard auth/session | Governor Gateways List | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/gateways` | Owner only | Governor Gateways Upsert | `pkg/dashboard/api.go` |
| `DELETE` | `/api/config/governor/gateways/{name}` | Owner only | Governor Gateways Delete | `pkg/dashboard/api.go` |
| `POST` | `/api/config/governor/gateways/{name}/test` | Dashboard auth/session | Governor Gateways Test | `pkg/dashboard/api.go` |
| `POST` | `/api/config/governor/gateways/discover` | Owner only | Governor Gateways Discover | `pkg/dashboard/api.go` |
| `POST` | `/api/config/governor/agents` | Owner only | Governor Add Agent | `pkg/dashboard/api.go` |
| `DELETE` | `/api/config/governor/agents/{name}` | Owner only | Governor Remove Agent | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/repos` | Owner only | Governor Repos | `pkg/dashboard/api.go` |
| `POST` | `/api/config/governor/repos/check-access` | Dashboard auth/session | Governor Repo Check Access | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/github` | Owner only | Config GitHub | `pkg/dashboard/api.go` |
| `GET` | `/api/config/github/forge-apps` | Dashboard auth/session | Config GitHub Forge Apps | `pkg/dashboard/api.go` |
| `GET` | `/api/config/sidebar` | Dashboard auth/session | Sidebar Get | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/sidebar` | Dashboard auth/session | Sidebar Set | `pkg/dashboard/api.go` |
| `GET` | `/api/config/backends` | Dashboard auth/session | Backends | `pkg/dashboard/api.go` |
| `GET` | `/api/compliance/status` | Merger or owner | Evaluated compliance controls for the frameworks in `compliance.frameworks` (`compliance.Report`, JSON): per control `meets`/`deviates`/`off`/`not_covered` with current vs recommended value per mapped setting, a summary, and the non-certification disclaimer — see [Compliance](compliance.md) ([#11078](https://github.com/hivecommons/hive/issues/11078)) | `pkg/dashboard/api.go` |
| `GET` | `/api/compliance/posture` | Merger or owner | Posture-check catalogue, effective interval / window / history retention, and the latest run (`compliance.PostureRun`: schedule/manual trigger, `triggered_by` identity, and per-check `pass`/`fail`/`skip`/`error`, detail, control ids, evidence refs); `?since=` (RFC 3339, `YYYY-MM-DD` or a look-back such as `168h`) adds every run since then, oldest first, capped at 1000 — see [Compliance](compliance.md#posture-checks-catalogue) ([#11079](https://github.com/hivecommons/hive/issues/11079)) | `pkg/dashboard/api.go` |
| `POST` | `/api/compliance/posture/run` | Merger or owner | Run the posture checks now, attributed to the authenticated user, and record the pass in the history; audited as `compliance_posture_run`; `409` when no framework is selected or a pass is already running ([#11079](https://github.com/hivecommons/hive/issues/11079)) | `pkg/dashboard/api.go` |
| `GET` | `/api/compliance/posture/history` | Owner only | Posture history for `?since=`/`?until=` (default the last 30 days) as one series per check: points (`at`, `status`), status counts, `last_fail_at` and the latest result with detail and evidence refs; at most the 1000 most recent runs — see [Compliance](compliance.md#evidence-exports-and-attestations) ([#11081](https://github.com/hivecommons/hive/issues/11081)) | `pkg/dashboard/api.go` |
| `GET` | `/api/compliance/export` | Owner only | Evidence download for `?since=`/`?until=`: `kind=controls` (`json`/`md`), `posture` (`json`/`csv`), `audit` (`json`), `config` (redacted effective config + sha256, `json`), `attestations` (`json`/`csv`) or `bundle` (`json`). Every format includes source, period, generator, selected profile versions, attesters, retention and a per-section SHA-256 manifest; audited as `compliance_export` with the SHA-256 of the delivered bytes ([#11081](https://github.com/hivecommons/hive/issues/11081), [#13582](https://github.com/hivecommons/hive/issues/13582)) | `pkg/dashboard/api.go` |
| `GET` | `/api/compliance/attestations` | Owner only | Owner attestations, newest first (`?framework=` filters) ([#11081](https://github.com/hivecommons/hive/issues/11081)) | `pkg/dashboard/api.go` |
| `POST` | `/api/compliance/attestations` | Owner only | Record `{"framework", "reviewed_on", "note"}` for the signed-in owner; audited as `compliance_attestation`; `201` with the attestation, `400` for an unknown framework, a bad or future date, or a note over 2000 characters ([#11081](https://github.com/hivecommons/hive/issues/11081)) | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/compliance` | Owner only | Settings → Compliance framework picker: `{"frameworks": [...]}` sets `compliance.frameworks` (empty list deselects all, absent key leaves it unchanged; unknown/duplicate ids are a `400` before any change); audited as `config_compliance`; returns the re-evaluated `compliance.Report` ([#11080](https://github.com/hivecommons/hive/issues/11080)) | `pkg/dashboard/api.go` |

| `GET` | `/api/config/governor/threshold-scaling` | Owner only | Governor Threshold Scaling Get | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/threshold-scaling` | Owner only | Governor Threshold Scaling Set | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/coverage-target` | Owner only | Governor Coverage Target | `pkg/dashboard/api.go` |
| `POST` | `/api/config/governor/budget/reset` | Owner only | Governor Budget Reset | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/watchdog` | Owner only | Governor Watchdog | `pkg/dashboard/api.go` |
| `GET` | `/api/config/escalation` | Owner only | Escalation Config Get | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/escalation` | Owner only | Escalation Config Set | `pkg/dashboard/api.go` |
| `GET` | `/api/config/write-surface` | Owner only | Lane write allowlist (`write_surface.allowlist`, [#9587](https://github.com/hivecommons/hive/issues/9587)): `allowlist`, `ops`, `warnings` | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/write-surface` | Owner only | Replace the lane write allowlist; `{"allowlist": {}}` clears it; unknown operation or bad lane name is a 400 with nothing changed | `pkg/dashboard/api.go` |
| `GET` | `/api/config/review` | Dashboard auth/session | Review Config Get | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/review` | Owner only | Review Config Set | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/features` | Owner only | Governor Features; `writebackKinds` replaces the whole `writeback.kinds` map (a kind sent as `null` or `{}` is dropped). Wrapped by the admin MCP `governor.feature_settings` and `writeback.kind_policy` operations | `pkg/dashboard/api.go` |
| `GET` | `/api/config/governor/general-advanced` | Owner only | Settings → General governor settings: `eval_interval_s`, the loop pacing knobs with `loop_defaults`, `explain_mode`, `attribution_trailer`, `write_for_floor_tier` (`issues.write_for_floor_tier`), `write_for_floor_tier_writers` (the issue-writing agents with their backend and model), `description` (`project.description`), `api_budget_pacing` (`governor.api_budget_pacing`) and `api_budget_pacing_state` `{enabled, active, factor, effective_interval_s, burn_per_min, reason}`, what the loop is doing with it | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/general-advanced` | Owner only | Change those settings; every field is optional and an absent one is left alone. `api_budget_pacing` (boolean) turns GitHub API budget pacing on or off from the next eval cycle; `write_for_floor_tier` (boolean) turns `issues.write_for_floor_tier` on or off from the next kick and relay request; `description` (string) sets `project.description` ([#24616](https://github.com/hivecommons/hive/issues/24616)), `400` with `config.ValidateHiveDescription`'s reason when it has markup, a link, more than one line or more than 200 characters, and empty clears it. Returns the GET payload | `pkg/dashboard/api.go` |
| `GET` | `/api/config/auto-merge` | Owner only | Auto-Merge Config Get | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/auto-merge` | Owner only | Auto-Merge Config Set See [details](#put-apiconfigauto-merge). | `pkg/dashboard/api.go` |
| `GET` | `/api/config/convergence` | Owner only | Convergence Config Get | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/convergence` | Owner only | Convergence Config Set | `pkg/dashboard/api.go` |
| `GET` | `/api/config/governor/advisory` | Owner only | Governor Advisory Get | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/advisory` | Owner only | Governor Advisory Set | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/flow-balance` | Owner only | Flow panel settings: `{enabled?, mode?, bounds?, targets?, average_since?}` — `mode` one of `off`, `advise`, `auto`; `bounds` Auto's (`producers`, `cadence_min_s`, `cadence_max_s`, `wait_after_change_s`, `reviewers`) ([The Flow panel](flow-panel.md)) | `pkg/dashboard/api_governor_boost.go` |
| `PUT` | `/api/config/governor/producer-repo-weighting` | Owner only | How producers favour repositories with room: `{enabled?, free_hours?, held_hours?, held_weight_percent?, min_in_flight?, window_hours?, full_list_roles?}` ([Agent configuration](agent-configuration.md)) | `pkg/dashboard/api.go` |
| `GET` | `/api/config/governor/replan` | Owner only | Governor Replan Get | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/replan` | Owner only | Governor Replan Set | `pkg/dashboard/api.go` |
| `GET` | `/api/config/decisions/delegate` | Owner only | "Let hive decide" settings (`decisions.delegate`) with defaults resolved See [details](#get-apiconfigdecisionsdelegate). | `pkg/dashboard/api_config_decisions_delegate.go` |
| `PUT` | `/api/config/decisions/delegate` | Owner only | Change `decisions.delegate`: `enabled`, `repos` (the full override map when sent; an entry with `enabled: null` is dropped; a new key must be in `project.repos`), `llm.enabled`, `llm.model` (a model name; a key-like value is refused) and `effect_timeout`. Unknown fields and invalid values are 400 with nothing changed. Saved, audited as `config_decisions_delegate` with the actor and each change before and after, and applied without a restart. Starts no decision and merges nothing | `pkg/dashboard/api_config_decisions_delegate.go` |
| `GET` | `/api/config/tokens/source` | Owner only | Token-metering source settings (`tokens.source`) with defaults resolved: `mode` (unset = `current`), `modes`, `ccusage` (`path`, `version`, `backends`, `parallel_diff`, `timeout_seconds`, `timeout_seconds_effective`, `max_output_mib`, `max_output_mib_effective`), `bundled_path`, `bundled_version`, `covered_backends`, `parallel_run_active` (whether the running token collector has the report-only parallel run on now) and `report_only` (always true: no mode changes a total) | `pkg/dashboard/api_config_tokens_source.go` |
| `PUT` | `/api/config/tokens/source` | Owner only | Change `tokens.source`: `mode` (`current`, `ccusage` or `hybrid`), `backends` and `parallel_diff` (each the full list when sent; every backend must be one the pinned ccusage can read, and `parallel_diff` must be within `backends`), `timeout_seconds` and `max_output_mib` (0 = default). The binary path and version are not accepted: switching the mode on fills in the bundled binary when the block names none. Unknown fields (named in the error) and invalid values are 400 with nothing changed; a hive with no writable config is 409. Validated, applied to the running token collector without a restart, saved, and audited as `config_tokens_source` with the actor and each change before and after. Changes no total and no budget input | `pkg/dashboard/api_config_tokens_source.go` |
| `GET` | `/api/config/code-scanning` | Owner only | Code scanning sweep settings (`code_scanning`, [code-scanning.md](code-scanning.md)): the block as set (`enabled`, `interval`, `min_severity`, `include_tools`) See [details](#get-apiconfigcode-scanning). | `pkg/dashboard/api_config_code_scanning.go` |
| `PUT` | `/api/config/code-scanning` | Owner only | Change `code_scanning`: `enabled`, `interval` (a duration, empty for the default), `min_severity`, `include_tools` and `exclude_rules` (the whole list; `[]` clears), `max_new_issues_per_run` and `repos` (the full override map when sent: an entry is dropped only when it sets nothing, an entry with `enabled: null` and other fields keeps them and follows the top-level switch, `{}` clears every override). The result is checked as `hive.yaml` is on load, with the same messages; unknown fields and invalid values are 400 with nothing changed. Saved, audited as `config_code_scanning` with one entry per changed key and its value before and after, and used by the sweep from its next pass without a restart. Starts no sweep pass and makes no GitHub call. Wrapped by the admin MCP `code_scanning.settings` operation | `pkg/dashboard/api_config_code_scanning.go` |
| `GET` | `/api/config/governor/work-source` | Owner only | Governor Work Source Get (Jira secrets/TLS fields reported as set/unset only) | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/work-source` | Owner only | Governor Work Source Set (including Jira Data Center TLS settings) | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/security` | Owner only | Governor Security; `sentinel.repoSensitivePaths` (`{owner/repo: [globs] or null}`) sets or clears single repositories' own Sentinel list (`project.repo_policies[].sentinel_sensitive_paths`; `[]` flags no path, `null` returns to the hive-wide list) and leaves repositories it does not name, and the hive-wide `sensitivePaths`, unchanged; a blank or malformed glob or a repository outside `project.repos` is a 400 with nothing changed, and a change is audited per repository | `pkg/dashboard/api.go` |
| `GET` | `/api/config/governor/project-observability` | Owner only | Governor Project Observability Get | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/project-observability` | Owner only | Governor Project Observability Set | `pkg/dashboard/api.go` |
| `GET` | `/api/config/governor/inference-auth` | Owner only | Governor Inference Auth Get | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/governor/inference-auth` | Owner only | Governor Inference Auth Set | `pkg/dashboard/api.go` |
| `GET` | `/api/advisor/records` | Read-write role | Advisor Records — query `?agent=` (filter by agent), `?since=`/`?until=` (RFC3339, either omitted), or `?hours=` (lookback 1..720, alternative to since), optional `?limit=` (capped at 200 by default); returns `{records: [], active?, active_reason?}` where active/reason appear only when filtered to one agent. Records are scrubbed at the boundary. Response shape in [api_advisor.go](../pkg/dashboard/api_advisor.go) | `pkg/dashboard/api.go` |
| `GET` | `/api/advisor/spend` | Dashboard auth/session | Advisor Spend — per-agent advisor spend over one window, alongside (not folded into) the agent's own spend. Query presets `?range=hourly|daily|weekly|monthly` (Cost section timeframes) or custom `?since=`/`?until=` (RFC3339) or `?hours=` (lookback 1..720); optionally filter `?agent=`. Returns `{range, since?, until?, total_cost_usd, agents:[]}` where range is the preset or "custom". Response shape in [api_advisor.go](../pkg/dashboard/api_advisor.go) | `pkg/dashboard/api.go` |
| `GET` | `/api/config/advisor` | Owner only | Advisor Config Get (fleet block, model roles map, and per-agent overrides; includes effective `fleet.enabled` boolean from IsEnabled()) | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/advisor` | Owner only | Advisor Config Set (fleet-wide settings; only fields present in body change) | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/advisor/roles` | Owner only | Advisor Model Roles Set (replaces named model_roles map; roles in use cannot be removed) | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/advisor/agent/{name}` | Owner only | Advisor Agent Override Set (set or clear one agent's override; null/empty clears it) | `pkg/dashboard/api.go` |
| `GET` | `/api/config/channels` | Owner only | Settings → Channels payload (GitHub mention/Actions triggers, chat bots, escalation sinks, read-only dashboard chat status, admin MCP status with the effective `writesEnabled` and its `writesSource` (`config`, `env` or `default`), mention-eligible agents); secrets masked | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/channels` | Owner only | Partial update of the same surfaces, plus `adminMcp.writesEnabled` (the `admin_mcp.writes_enabled` switch, which overrides `HIVE_ADMIN_MCP_ENABLE_WRITES` once set) or `adminMcp.writesFollowEnv: true` (clears it so the env or the default decides; sending both is a 400); a change is audited as `config_admin_mcp_writes`; validated against a copy so a 400 applies nothing; masked echo keeps a secret, empty clears it; hot-reloads mention poller and escalation sinks | `pkg/dashboard/api.go` |
| `GET` | `/api/config/news` | Owner only | Hive News settings: the effective `dashboard.news` values (`enabled`, `publishAt`, `windowH`, `showHighlights`, `showThemes`, `showProjects`, `imageModelEnabled`, `imageModel`, `imageModelSpendLimitUsd`), plus the read-only `imageModelGateway` (the gateway in use), `imageModelCostEach` (the estimated cost of one picture made by an image model) and `imageModelEndpointReady` (an image endpoint is configured). | `pkg/dashboard/hive_news.go` |
| `PUT` | `/api/config/news` | Owner only | Saves any of the same pointer fields without a restart; `imageModelGateway`, `imageModelCostEach` and `imageModelEndpointReady` are read-only, and the gateway is set only through `dashboard.news.image_model_gateway` in `hive.yaml`. The image spending limit is validated to $0.01–$100; an invalid value changes nothing. `409` when the hive has no writable config. Audited as `config_news`. | `pkg/dashboard/hive_news.go` |

## Agents and controls

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|

| `POST` | `/api/kick/{agent}` | Owner only | Kick — asynchronous; answers `202` once queued (see below) | `pkg/dashboard/api.go` |
| `GET` | `/api/kick/{agent}/status` | Dashboard auth/session | Outcome of the most recent kick | `pkg/dashboard/api.go` |
| `POST` | `/api/switch/{agent}/{backend}` | Owner only | Switch | `pkg/dashboard/api.go` |
| `POST` | `/api/model/{agent}/{model}` | Owner only | Model Set | `pkg/dashboard/api.go` |
| `POST` | `/api/effort/{agent}/{effort}` | Owner only | Set launch-only reasoning effort after validating against the agent's live backend (including runtime override); persists config/agent overlay, restarts the session, and `default` clears the stored effort | `pkg/dashboard/api.go` |
| `POST` | `/api/pause/{agent}` | Owner only | Pause | `pkg/dashboard/api.go` |
| `POST` | `/api/resume/{agent}` | Owner only | Resume | `pkg/dashboard/api.go` |
| `GET` | `/api/agent-state/{agent}` | Dashboard auth/session | Agent State | `pkg/dashboard/api.go` |
| `GET` | `/api/breaker` | Dashboard auth/session | Breaker State | `pkg/dashboard/api.go` |
| `POST` | `/api/breaker/engage` | Owner only | Breaker Engage | `pkg/dashboard/api.go` |
| `POST` | `/api/breaker/release` | Owner only | Breaker Release | `pkg/dashboard/api.go` |
| `POST` | `/api/pin/{agent}/{dimension}` | Owner only | Pin | `pkg/dashboard/api.go` |
| `POST` | `/api/unpin/{agent}/{dimension}` | Owner only | Unpin | `pkg/dashboard/api.go` |
| `POST` | `/api/restart/{agent}` | Owner only | Restart | `pkg/dashboard/api.go` |
| `GET` | `/api/model-advisor` | Dashboard auth/session | Model Advisor | `pkg/dashboard/api.go` |
| `GET` | `/api/governor/pr-models` | Dashboard auth/session | Agent-authored PR distribution by normalized attribution model/backend for `window=7d`, `30d`, or `all`, including per-model rework stats and the top 10 most-reworked PRs. The per-effort ranking honours `effort_source=measured` (default: observed and explicit_override runs only), `all` (combined, with inferred rows marked via `inferred_runs`/`unknown_runs`), or a single provenance value ([#22390](https://github.com/hivecommons/hive/issues/22390)) | `pkg/dashboard/api.go` |
| `GET` | `/api/reviewer/accuracy` | Dashboard auth/session | Reviewer verdict calibration for the configured window: false-approve/false-block rates and confidence buckets per perspective and reviewer model | `pkg/dashboard/api.go` |
| `GET` | `/api/review/queue` | Dashboard auth/session | PR review queue: every open PR (agent and contributor, actionable and held) ranked by triage class, confidence band, CI state and age, with per-PR `reasons` See [details](#get-apireviewqueue). | `pkg/dashboard/api.go` |
| `POST` | `/api/review/queue/{owner}/{repo}/{number}/superseded/close` | Owner only | Close a superseded PR now (grace window or not): posts the close comment, adds `hive/superseded`, closes it | `pkg/dashboard/api.go` |
| `POST` | `/api/review/queue/{owner}/{repo}/{number}/superseded/keep-open` | Owner only | Keep a superseded PR open: adds `hive/keep-open`, which the supersession sweep never auto-closes | `pkg/dashboard/api.go` |
| `GET` | `/api/review/pipeline` | Dashboard auth/session | Review pipeline: one card per review-queue PR placed in its stage (`unreviewed`, `reviewing`, `changes_requested`, `fixing`, `human_hold`, `approved`, `merged`, `abandoned`) with `since`, `reviewers`, P0–P3 `severity` counts, `loop_count`/`loop_cap`, `next_action` and `reasons`; filtered by `repo` and `stage`, paged with `limit` (1-200, default 50) and `offset` | `pkg/dashboard/api.go` |
| `GET` | `/api/review/dispatch/events` | Dashboard auth/session | Webhook review dispatch queue: `enabled`, `webhooks_configured`, `debounce_s`, `pending` (soonest first) and `recent` (newest first) dispatches with repo, number, head SHA, action, timestamps and coalesced count, plus `stats` counters; in memory, never calls GitHub | `pkg/dashboard/api_review_event_dispatch.go` |
| `GET` | `/api/review/evidence` | Merger or owner | [Review evidence bundle](review-evidence.md) for one PR head. Query `repo` (`owner/name`), `number`, optional `head` (full SHA or unique prefix of at least 7 characters; `409` when ambiguous; default is the newest head), `format=json\|zip` (default `json`) and `download=1` for an attachment. `json` returns the bundle bytes exactly as sealed (verdicts, posted reviews, policy, CI check runs, sentinel findings, human actions, merge event, `hash`, optional `signature`); `zip` adds `verdicts.json`, `review-links.json` and a `manifest.json` of SHA-256s plus the signing public key when readable. `400` for a bad `repo`/`number`; `404` with `status: "expired"`/`expired: true` when retention removed a bundle Hive can prove existed, otherwise `status: "not_found"` | `pkg/dashboard/api.go` |
| `GET` | `/api/review/evidence/list` | Merger or owner | Every retained evidence bundle id and head for one PR (`repo`, `number`), oldest first, with the newest marked latest; `400` for a bad `repo`/`number` | `pkg/dashboard/api.go` |
| `GET` | `/api/search` | Merger or owner | Portfolio search over this spoke's local index (no hub fan-out). See [details](#get-apisearch). | `pkg/dashboard/api.go` |
| `GET` | `/api/evidence/write-counters` | Merger or owner | Durable attempted vs blocked agent GitHub write counters ([#12069](https://github.com/hivecommons/hive/issues/12069)): `totals` by intent tier (ACMM mode) with `blocked_by_reason`, and `weeks` keyed by the UTC Monday of each ISO week with per-tier and per-reason counts. Persisted across restarts; observation only, never gates a write or merge. Empty `totals`/`weeks` before anything is recorded | `pkg/dashboard/api.go` |
| `GET` | `/api/evidence/summary` | Dashboard auth/session | Read-only aggregate over `/data/evidence` bundles (schema v1) plus reviewer accuracy. See [details](#get-apievidencesummary). | `pkg/dashboard/api.go` |
| `POST` | `/api/evidence/pr-author/{owner}/{repo}/{number}` | The pull request's GitHub author, or a verified owner | Body `{agent, backend, model, effort}`; `backend` and `model` are required, `agent` defaults to `local`. Records in the audit log (`pr_author_recorded`, `source=declared`) which model wrote a pull request the hive did not launch, so the model statistics count it. 403 for anyone else, 502 when GitHub cannot be read ([#28260](https://github.com/hivecommons/hive/issues/28260)) | `pkg/dashboard/pr_author_record.go` |
| `GET` | `/api/work-flow` | Dashboard auth/session | Throughput's "Where the work went" chart: the issues opened in a window, sorted by source, by outcome and by the last stage reached. See [details](#get-apiwork-flow). | `pkg/dashboard/api_work_flow.go` |
| `GET` | `/api/work-flow/items` | Dashboard auth/session | The issues behind one band of that chart, newest first, at most 200 with the full `total`. The same query, plus `band` (`all`, `source:<key>`, `outcome:<key>`, `stage:<n>:waiting`, `stage:<n>:closed` or `stage:<n>:entered`) and an optional `source=<key>` that keeps one source's. | `pkg/dashboard/api_work_flow.go` |
| `GET` | `/api/repos/{owner}/{repo}/health` | Dashboard auth/session | Report-only repo health score from the search index (`search.enabled`; `503` when off, `404` until the repo has indexed review evidence, `400` for a bad owner/repo). Recomputed on every index rebuild. Returns `score` (0–100, or `null` when no component is reported), `status`, `window_days` (90), `min_n` (10, the hub `minEvidenceN` rule), `computed_at` and `components[]` in order `ci_pass_rate`, `time_to_merge`, `revert_followup_rate`, `review_verdict_mix`, `stale_issue_ratio`, `signoff_rate`, `dependency_freshness`, `security_doc_rot`, each `{name, status, score (0–1), weight, contribution, n, inputs, reason}`. A component with `n` below `min_n` or without local data is `not_reported` (never zero) and the remaining weights are renormalised; weights and ages come from `search.health`. Spoke-only; never an ACMM input and never read by merge decisions or Governor priority. | `pkg/dashboard/api.go` |
| `GET` | `/api/agents` | Dashboard auth/session | Agents List | `pkg/dashboard/api.go` |
| `GET` | `/api/flow-charts` | Dashboard auth/session | The flow charts below "Where the work went" in Throughput, in one answer. See [details](#get-apiflow-charts). | `pkg/dashboard/api_work_flow.go` |
| `POST` | `/api/agents` | Owner only | Agent Create | `pkg/dashboard/api.go` |
| `POST` | `/api/agents/import` | Owner only | Agent Import | `pkg/dashboard/api.go` |
| `DELETE` | `/api/agents/{name}` | Owner only | Agent Delete | `pkg/dashboard/api.go` |

| `GET` | `/api/agents/{name}/log` | Dashboard auth/session | Agent Full Log | `pkg/dashboard/api.go` |
| `GET` | `/api/agents/{name}/terminal-urls` | Dashboard auth/session | Agent Terminal URLs | `pkg/dashboard/api.go` |
| `GET` | `/api/agents/{name}/kicks` | Dashboard auth/session | Agent Kick Log List | `pkg/dashboard/api.go` |
| `GET` | `/api/agents/{name}/kicks/{id}` | Dashboard auth/session | Agent Kick Log Get | `pkg/dashboard/api.go` |
| `GET` | `/agents/{name}/kicks` | Dashboard auth/session | Agent Kick History Page (HTML) | `pkg/dashboard/api.go` |
| `POST` | `/api/agents/{name}/login-code` | Owner only | Agent Login Code | `pkg/dashboard/api.go` |

### Kick is asynchronous

`POST /api/kick/{agent}` queues the message and returns immediately with `202`; it is not a delivery confirmation.

Delivery has to wait for the agent's CLI to present its input prompt, which is bounded by `inputPromptTimeout` (120s). Doing that wait on the request path made the handler outlive a typical 60s ingress idle timeout, so a proxy answered `504` for kicks that had in fact succeeded — the prompt was typed, the agent ran the session, and the operator was told it failed (kubestellar/hive#5325). Retrying a false failure delivered the prompt twice.

The contract is now:

- **`400`** — a genuine, deterministic precondition failure evaluated inline: unknown agent, paused, stopped, no tmux session, sandbox kick rejected, prompt over 10000 chars.
- **`422`** — operator-supplied prompt rejected by ioscan for critical injection while its effective fail mode is closed (explicit `fail_mode: closed`, or the ACMM L5/L6 default when unset).
- **`202` with `status: "deferred"`** — an auto-generated manual kick was requested before the first governor scan populated the actionable-work snapshot. The kick is deduplicated per agent and delivered after that scan finishes.
- **`202` with `status: "queued"`** — accepted; a background delivery started.
- **`202` with `status: "in-flight"`** — a delivery for this agent was already running, so this call was deduplicated. Delivery is exactly-once per agent, which is what makes an operator's retry harmless.

Read the result from `GET /api/kick/{agent}/status`, which returns `status` of `unknown`, `in-flight`, `delivered`, or `failed`, plus a `pending` boolean. While `pending` is true the outcome is **indeterminate** — the prompt may still be delivered — and clients must not render it as a failure. A CLI that never reaches its input prompt within `inputPromptTimeout` settles as `failed` with a reason.

A kick reaches a ClankeR of the same role too: the moment the manager accepts the delivery for queuing, the role's next turn is made due, so a scheduled run or a lane worker takes it on its next ask even if the cadence would hold it. The note is taken before the delivery itself settles, so a kick that later settles `failed` has still made the turn due. One kick is one turn, it expires after an hour if nobody asks, and Drain mode still wins ([#28317](https://github.com/hivecommons/hive/issues/28317)).

## Packs and ACMM

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/packs` | Dashboard auth/session | Packs List | `pkg/dashboard/api.go` |
| `POST` | `/api/packs/{level}/apply` | Owner only | Pack Apply | `pkg/dashboard/api.go` |
| `PUT` | `/api/packs/level` | Owner only | Set the ACMM level. Body `{"level": N}` persists and applies the pack; optional `{"release_level_holds": true}` performs a deliberate one-off release of Hive App level-applied `hold` labels for the transition. Level holds are otherwise never auto-released. When the change makes the L6 self-authored merge sweep eligible, the success body adds `self_merge_sweep_active`, `level_changed_at`, `level_holds_pending: [{repo, number, title, url, agent}]`, and `repos: [{repo, auto_merge}]` so the dashboard can show the owner an informational notice and repo toggles. | `pkg/dashboard/api.go` |
| `POST` | `/api/repos/rescan` | Dashboard auth/session | Start a re-enumeration of watched repositories' open issues/PRs for the dashboard Projects cards. Answers `202` immediately (the counts are the previous scan's) and runs the scan in the background; read the outcome from `GET`. `200` only when debounced. The scan is read-only with respect to agents/governor actions, collapses concurrent requests, and debounces repeated presses for 30 seconds (`repoRescanDebounce`) so the button cannot hammer GitHub | `pkg/dashboard/api.go`, `pkg/dashboard/api_repos_rescan.go` |
| `GET` | `/api/repos/rescan` | Dashboard auth/session | Report the latest rescan without starting one: `in-progress` while the background scan runs, `rescanned`/`failed` once it settles, `idle` before the first request. The dashboard polls it after `POST` answers 202 | `pkg/dashboard/api.go`, `pkg/dashboard/api_repos_rescan.go` |
| `POST` | `/api/repos/pause` | Owner | Quiet ONE repository without stopping the hive: agents stop writing to it and stop being handed work on it, while it keeps its dashboard card and ACMM eval. Body `{"repo": "...", "reason": "..."}` — the repo travels in the body because a `project.repos` entry may be an explicit cross-org `owner/name`. Records who/when/why; `changed: false` marks a no-op re-pause and leaves the original provenance intact; `persisted: false` means the pause is in force but could not be written to config. Rejects a repo outside `project.repos`. See [per-repo agent pause](repo-pause.md) | `pkg/dashboard/api_repo_pause.go`, `pkg/dashboard/api.go` |
| `POST` | `/api/repos/resume` | Owner | Lift a repository's pause. Unlike pause, does not require the repo to be in `project.repos`, so a pause left behind by a removed repo can still be cleared. A repo GitHub reports as archived stays paused whatever this lifts: the answer is `status: "paused"` with a `warning` — `<repo> stays paused: repository is archived on GitHub; it resumes by itself when unarchived` — instead of a resume it cannot deliver, while `changed` says only whether the operator's own entry was lifted; the pause is observed state that comes off by itself once the repo is unarchived. See [per-repo agent pause](repo-pause.md#archived-repositories) | `pkg/dashboard/api_repo_pause.go`, `pkg/dashboard/api.go` |
| `GET` | `/api/repos/pauses` | Dashboard auth/session | Every repo pause with its provenance. Read-only — the same state is already on the repository cards | `pkg/dashboard/api_repo_pause.go`, `pkg/dashboard/api.go` |


| `GET` | `/api/repos/{owner}/{repo}/hold-permission` | Dashboard auth/session | Reports whether the signed-in user can toggle hold chips for a repository card. Owners are allowed; otherwise the server checks GitHub `repos/{owner}/{repo}/collaborators/{user}/permission` and briefly caches the effective permission | `pkg/dashboard/api.go`, `pkg/dashboard/api_repo_hold.go` |
| `GET` | `/api/repos/{owner}/{repo}/items/{number}` | Dashboard session | Per-item detail for the activity monitor's decision badge: `{repo, number, stage, stage_slug, operator_actions[], operator_action_count, last_operator_action}`. See [details](#get-apireposownerrepoitemsnumber). | `pkg/dashboard/api.go`, `pkg/dashboard/operator_actions.go` |
| `GET` | `/api/repos/{owner}/{repo}/items/{number}/provenance` | Dashboard session | Where an item came from, for the activity monitor's provenance icon: `{opened, clankers[]}`. `opened` is `{by, kind, agent, model, at}` from the board's row; `clankers[]` is everyone the hive recorded working on it, newest first (`login`, `contributorId`, `initials`, `role`, `action` = `reviewed`/`fixed`/`claimed`, `head`, `at`, `count`). Fields that are not known are absent. The *Let hive decide* plan carries the same two fields from the same function. No GitHub request. | `pkg/dashboard/api.go` |
| `POST` | `/api/repos/{owner}/{repo}/items/{number}/hold` | Owner or repo write/maintain/admin | Add or remove a dashboard hold chip for an issue or PR. Body `{"held": true}` adds the hive's exact-match canonical `hive-pause/<hive-id>` label; `{"held": false}` removes exactly the labels causing the hold (`hive-pause/<hive-id>` and/or generic hold labels) and never removes `hive/<hive-id>` provenance. Every toggle writes an audit-log entry; the #8851 upgrade migration writes `/data/hive-hold-migration-<hive-id>.json` with audit-backed, provenance-only, and ambiguous legacy `hive/<hive-id>` classifications. | `pkg/dashboard/api.go`, `pkg/dashboard/api_repo_hold.go` |
| `POST` | `/api/repos/{owner}/{repo}/items/{number}/decision` | Owner or repo write/maintain/admin, signed-in GitHub user | Record an operator decision from the activity monitor's row menu / selection bar. See [details](#post-apireposownerrepoitemsnumberdecision). | `pkg/dashboard/api.go`, `pkg/dashboard/api_repo_item_decision.go` |
| `POST` / `GET` | `/api/repos/{owner}/{repo}/items/{number}/decide-delegated` | Same as `…/hold` (owner or repo write), signed-in GitHub user; `decisions.delegate.enabled` (403 when off) | *Let hive decide* See [details](#post--get-apireposownerrepoitemsnumberdecide-delegated). | `pkg/dashboard/api.go`, `pkg/dashboard/api_repo_item_decide_delegated.go` |
| `POST` | `/api/repos/{owner}/{repo}/items/{number}/accept-triage` | Owner or repo write/maintain/admin | Accept triage on an issue from the activity monitor's row menu — what a maintainer accepting triage on GitHub does by hand See [details](#post-apireposownerrepoitemsnumberaccept-triage). | `pkg/dashboard/api.go`, `pkg/dashboard/api_repo_item_accept_triage.go` |
| `GET` | `/api/acmm/evaluation` | Dashboard auth/session | ACMMEvaluation — combined codebase + operational result, cached server-side for 1 hour (`acmmEvalTTL`). `?refresh=1` (the dashboard's "🔄 Re-evaluate" button, #5877) bypasses the hourly TTL but is debounced server-side: requests within 1 minute of the last evaluation (`acmmRefreshDebounce`) still serve the cache, since a full refresh costs up to ~29 GitHub GetContents calls per repo. The response's `last_evaluated_at` timestamp reports when the cached evaluation was computed. When the cache has expired (or `?refresh=1` asks) while the GitHub API budget is conserve or critical, the pass is skipped with no GitHub calls: the last result is served with `stale: true` and `stale_reason`, or, before any pass has run, an empty result with `error` set to the same reason | `pkg/dashboard/api.go`, `pkg/dashboard/api_acmm_eval.go` |
| `POST` | `/api/acmm/issue` | Owner only | ACMMCreate Issue — files on GitHub or, with `governor.acmm.issue_tracker: work_source` / body `tracker: "work_source"` on a Linear-sourced hive, on Linear; response `tracker` says which. See [ACMM policy matrix](acmm-policy-matrix.md#where-acmm-gap-issues-are-filed) | `pkg/dashboard/api.go` |
| `GET` | `/api/acmm-recommendation` | Dashboard auth/session | Advisory level-up recommendation (`acmmadvisor.Recommendation`, JSON): never changes the applied level — see [ACMM advisor](acmm-advisor.md) | `pkg/dashboard/api.go` |
| `GET` | `/api/hive-advice` | Dashboard auth/session | Weekly owner advice (`hiveadvisor.Result`, JSON) shared with the advisory digest: recommendations with `items`, `links` (Overview export paths) and `bands`, and on the needs-human advice `why` (plain-language reasons with counts) and `help`; `bands[]` rule text; `counts` naming the governor actionable queue vs. the Overview total. Which recommendations show is frozen for 7 days; their numbers refresh every call — see [Owner advice](advisory.md#owner-advice) | `pkg/dashboard/api.go`, `pkg/dashboard/api_hive_advice.go` |
| `POST` | `/api/repos/{owner}/{repo}/issues/{number}/release` | Owner or repo write/maintain/admin | Execute the typed `kind=release` owner step the hub proposed on a parked issue, with the same live preconditions as `/hive approve` ([#12635](https://github.com/hivecommons/hive/issues/12635)). Tag and target are resolved from the trusted owner-step, never from the request. Returns 503 when the GitHub client or config is unavailable; 409 when the repository is `label_driven` (the same refusal `/hive approve` gets there), when `release_on_approve` is off, or when a live precondition fails (`error` carries the refusal reason, which is also posted on the issue); 502 when the release write itself fails. Success returns `{ok, repo, number, tag, url, minStatusSeq}` plus `warning` if the follow-up issue comment failed after the release was created. | `pkg/dashboard/api.go`, `pkg/dashboard/api_issue_release.go` |

## Cost, tokens, telemetry

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/trends` | Dashboard auth/session | Trends | `pkg/dashboard/api.go` |
| `GET` | `/api/token-access` | Dashboard auth/session | Token Access | `pkg/dashboard/api.go` |
| `GET` | `/api/tokens` | Dashboard auth/session | Tokens | `pkg/dashboard/api.go` |
| `GET` | `/api/cost` | Dashboard auth/session | Cost See [details](#get-apicost). | `pkg/dashboard/api.go` |
| `GET` | `/api/repo-activity` | Dashboard auth/session | Per-repo audited activity | `pkg/dashboard/api.go` |
| `GET` | `/api/repo-cost` | Dashboard auth/session | Per-repo estimated token cost (interval join, cached) | `pkg/dashboard/api.go` |
| `GET` | `/api/launch-cost` | Dashboard auth/session | Per-issue / PR / head-SHA estimated token cost from kick launch attribution (cached; `?ref=owner/repo#N` narrows) | `pkg/dashboard/api.go` |
| `GET` | `/api/launch-cost/history` | Dashboard auth/session | Daily per-ref rollup of launch attribution (`daily_rollup[]`: `day`, `by_ref[]` with `ref`, `kind`, `launches`, `share_usd`), kept ~2 years on the `/data` PVC so cost per PR can be measured past the `/api/launch-cost` window | `pkg/dashboard/api.go` |
| `GET` | `/api/cost/history` | Dashboard auth/session | Cost History | `pkg/dashboard/api.go` |
| `GET` | `/api/cost/agents` | Dashboard auth/session | Cost by agent over a window: each agent's `input`, `output`, `cache_read`, `cache_create` and `total_tokens` plus estimated `usd`, highest spend first, with `first_sample`, `last_sample`, `samples` and a per-agent `coverage`. Window `?since=&until=` (RFC3339) or `?hours=N` (1-720), the advisor endpoints' parameters; none means the last 24 hours. From the 5-minute cost snapshots (~30 days): a window that starts before the oldest one answers `coverage: partial` with `data_since` rather than zeros, and token fields are `null` for an agent whose snapshots predate per-agent token recording. The Cost card's usage-by-sandbox table, the agent cards' spend chips and the admin MCP `spend_read` (with `hours` or `since`/`until`) read it (#18968) | `pkg/dashboard/api.go` |
| `GET` | `/api/cost/source-diff` | Dashboard auth/session | Report-only ccusage parallel-run diff (#26111 stage 3): `mode`, `ccusage_version`, `covered_backends`, `report_only` and `generated_at_ms`, plus `backends[]`. Each row includes `backend` and `current` totals. Failed rows add only `error`. Successful rows include `ccusage` totals, `delta_total` and any `by_agent[]` / `by_model[]` differences (`key`, `current`, `ccusage`, `delta`). Successful Copilot rows also include a `note` explaining the inputs. `tree_runs[]` says per backend which session trees ccusage read: `trees`, `trees_scanned`, `trees_failed`, `trees_not_finished`, `runs_as_owner`, `runs_network_isolated`, `complete`, `incomplete_reason` and `failures[]` (`tree`, `reason`, `detail`). Totals and budget input stay those of mode `current`. 404 unless `tokens.source.mode` is `ccusage` or `hybrid` and one parallel run has completed | `pkg/dashboard/api.go` |
| `GET` | `/api/trend/history` | Dashboard auth/session | Trend History; entries recorded since #13646 carry `yourTurnRootIssues` and `yourTurnRootPrs`; honors `Accept-Encoding: gzip` | `pkg/dashboard/api.go` |
| `GET` | `/api/timeseries` | Dashboard auth/session | Time Series | `pkg/dashboard/api.go` |
| `GET` | `/api/providers/headroom` | Dashboard auth/session | Providers Headroom | `pkg/dashboard/api.go` |
| `GET` | `/api/budget/history` | Dashboard auth/session | Budget History | `pkg/dashboard/api.go` |

## Knowledge

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/knowledge` | Dashboard auth/session | Paginated knowledge facts: `type` filter, `tag` (comma-separated; a fact must carry every tag), `state` (comma-separated lifecycle states or `all`; only facts in those states are listed, and any state other than `approved` requires a verified owner and returns 403 otherwise), `limit` (default 50, max 200; invalid/non-positive values use the default), `offset` (default 0). Returns `enabled`, `facts`, `count` (this page), `total`, `limit`, `offset`, `has_more`; ordered by layer then slug. Offsets are not snapshot cursors: concurrent edits may shift pages. | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/export` | Dashboard auth/session | Knowledge Export | `pkg/dashboard/api.go` |
| `POST` | `/mcp/knowledge` | Public (read-only) when the dashboard setting or `HIVE_PUBLIC_KNOWLEDGE` is on; otherwise 404 to a signed-in caller and 401 to one who is not | Public Knowledge MCP endpoint — `initialize`, `tools/list`, `tools/call` for `knowledge_search`/`knowledge_toc`/`knowledge_get`/`knowledge_export` ([docs](public-knowledge-mcp.md)) | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/search` | Dashboard auth/session | Knowledge Search | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/toc` | Dashboard auth/session | Scoped knowledge table of contents: capped, body-free entries (`id`, `title`, `type`, `layer`, `repo`, `tags`, `status`, `confidence`, `updated`, `size_bytes`, `source`) plus `total`/`returned`/`truncated`. Query: `layers`, `repos`, `types`, `tags` (comma-separated), `limit` (default 50, max 200), `include_states` (operator opt-in for `draft`/`deprecated`/`superseded`/`all`), `format=prompt` with `max_chars` for a bounded markdown rendering, `agent` to apply that agent's `knowledge.agent_scopes` entry (the other parameters can only narrow it). Approved knowledge only by default ([docs](knowledge-toc.md)) | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/effective` | Dashboard auth/session | Effective knowledge for one agent (`agent` required): the agent's `knowledge.agent_scopes` entry (unrestricted when it has none) intersected with the request scope (approved only unless `include_states` is set). Returns `scope` (resolved scope applied, with `configured`), `included` TOC entries, `excluded` entries each with a `reason` (`lifecycle`, `layer`, `repo`, `type` or `tag` — first failing check, in that order), `included_total`/`excluded_total`/`included_returned`/`excluded_returned` and `truncated`; `limit` caps each list (default 50, max 200) ([docs](knowledge-toc.md#effective-knowledge)) | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/entry/{id}` | Dashboard auth/session | Full read of one knowledge entry: `markdown` (front-matter plus body) and the fact. Takes the same scope, `include_states` and `agent` query as the table of contents and returns 404 for an entry outside it ([docs](knowledge-toc.md)) | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/public` | Dashboard auth/session | Public Knowledge MCP sharing status (`enabled`, `tags`, `source`, endpoint URL) | `pkg/dashboard/api.go` |
| `PUT` | `/api/knowledge/public` | Owner only | Persist public Knowledge MCP sharing setting; overrides env vars until changed | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/health` | Dashboard auth/session | Knowledge Health | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/stats` | Dashboard auth/session | Knowledge Stats | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/graph` | Dashboard auth/session | Knowledge Graph | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/fact-history` | Dashboard auth/session | Fact History | `pkg/dashboard/api.go` |
| `POST` | `/api/knowledge/create` | Dashboard auth/session | Knowledge Create | `pkg/dashboard/api.go` |
| `POST` | `/api/knowledge/import` | Dashboard auth/session | Knowledge Import | `pkg/dashboard/api.go` |
| `POST` | `/api/knowledge/promote` | Dashboard auth/session | Knowledge Promote | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/subscriptions` | Dashboard auth/session | Knowledge Subs List | `pkg/dashboard/api.go` |
| `POST` | `/api/knowledge/subscriptions` | Dashboard auth/session | Knowledge Subs Add | `pkg/dashboard/api.go` |
| `DELETE` | `/api/knowledge/subscriptions` | Dashboard auth/session | Knowledge Subs Remove | `pkg/dashboard/api.go` |
| `PUT` | `/api/knowledge/{layer}/{slug}` | Dashboard auth/session | Knowledge Update | `pkg/dashboard/api.go` |
| `DELETE` | `/api/knowledge/{layer}/{slug}` | Dashboard auth/session | Knowledge Delete | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/{layer}` | Dashboard auth/session | Knowledge Layer | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/{layer}/{slug}` | Dashboard auth/session | Knowledge Fact | `pkg/dashboard/api.go` |
| `PUT` | `/api/knowledge/enabled` | Owner only | Knowledge Toggle | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/bead-synthesizer` | Dashboard auth/session | Bead Synth Status | `pkg/dashboard/api.go` |
| `PUT` | `/api/knowledge/bead-synthesizer/enabled` | Owner only | Bead Synth Toggle | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/vaults` | Dashboard auth/session | Vaults List | `pkg/dashboard/api.go` |
| `POST` | `/api/knowledge/vaults` | Owner only | Vaults Connect | `pkg/dashboard/api.go` |
| `DELETE` | `/api/knowledge/vaults` | Dashboard auth/session | Vaults Disconnect | `pkg/dashboard/api.go` |
| `POST` | `/api/knowledge/vaults/reindex` | Dashboard auth/session | Vaults Reindex | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/vaults/{name}/facts` | Dashboard auth/session | Vault Facts | `pkg/dashboard/api.go` |
| `GET` | `/api/config/knowledge/connectors` | Dashboard auth/session | Knowledge connectors config (name, type, layer, scope, env/file auth reference) and registered types | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/knowledge/connectors` | Owner only | Replace `knowledge.connectors` after validation; inline secrets rejected | `pkg/dashboard/api.go` |
| `GET` | `/api/config/knowledge/connectors/status` | Dashboard auth/session | Per-connector status pill, last sync, pages/facts, last error, `running` and the live `progress` block (phase, items_done/items_total, current item, started_at; see [knowledge-connectors.md](knowledge-connectors.md#api)), plus the `publish` mirror status | `pkg/dashboard/api.go` |
| `POST` | `/api/config/knowledge/connectors/validate` | Owner only | Dry-run validate one connector entry (no network) | `pkg/dashboard/api.go` |
| `POST` | `/api/config/knowledge/connectors/{name}/sync` | Owner only | Start an immediate background sync of one connector | `pkg/dashboard/api.go` |
| `GET` | `/api/config/knowledge/agent-scopes` | Dashboard auth/session | Per-agent knowledge scopes (`knowledge.agent_scopes`: layers, repos, types, tags, include_states) ([docs](knowledge-toc.md#per-agent-scopes)) | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/knowledge/agent-scopes` | Owner only | Replace `knowledge.agent_scopes` after validating layer and state names; persisted and audited as `config_knowledge_agent_scopes` | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/git-sources` | Dashboard auth/session | Git Sources List | `pkg/dashboard/api.go` |
| `POST` | `/api/knowledge/git-sources` | Owner only | Git Sources Connect | `pkg/dashboard/api.go` |
| `DELETE` | `/api/knowledge/git-sources` | Owner only | Git Sources Disconnect | `pkg/dashboard/api.go` |
| `PUT` | `/api/knowledge/git-sources` | Owner only | Git Sources Update | `pkg/dashboard/api.go` |
| `POST` | `/api/knowledge/obsidian/sync` | Dashboard auth/session | Obsidian Sync | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/documents` | Dashboard auth/session | Documents List | `pkg/dashboard/api.go` |
| `POST` | `/api/knowledge/documents` | Dashboard auth/session | Documents Import | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/documents/{slug}` | Dashboard auth/session | Document Get | `pkg/dashboard/api.go` |
| `DELETE` | `/api/knowledge/documents/{slug}` | Dashboard auth/session | Document Delete | `pkg/dashboard/api.go` |
| `POST` | `/api/knowledge/documents/{slug}/reimport` | Dashboard auth/session | Document Reimport | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/context7/search` | Dashboard auth/session | Context7 Search | `pkg/dashboard/api.go` |
| `POST` | `/api/knowledge/cleanup-orphans` | Dashboard auth/session | Cleanup Orphans | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/channels` | Dashboard auth/session | Knowledge Channels List | `pkg/dashboard/api.go` |
| `POST` | `/api/knowledge/channels` | Dashboard auth/session | Knowledge Channel Create | `pkg/dashboard/api.go` |
| `GET` | `/api/config/knowledge/pipeline` | Owner only | Scalar bead synthesizer, curator, code map and primer settings, plus the read-only engine, vault paths and primer merge strategy ([docs](settings.md#knowledge)) | `pkg/dashboard/api.go` |
| `PUT` | `/api/config/knowledge/pipeline` | Owner only | Update those settings after `config.ValidateKnowledgePipeline`; 0 or empty restores the default; the bead synthesizer switch applies at once, the rest after a restart; audited as `config_knowledge_pipeline` | `pkg/dashboard/api.go` |
| `GET` | `/api/knowledge/connectors` | Dashboard auth/session | Knowledge connector statuses, each with a live `progress` block while a sync runs, and publish mirror status (`{"connectors": [...], "publish": {...}\|null}`, see [knowledge-connectors.md](knowledge-connectors.md)) | `pkg/dashboard/api_knowledge_connectors.go` |
| `POST` | `/api/knowledge/connectors/{name}/sync` | Owner only | Start one connector sync now (202; 404 unknown, 409 running) | `pkg/dashboard/api_knowledge_connectors.go` |
| `POST` | `/api/knowledge/publish/sync` | Owner only | Run a publish mirror batch now (202 with publish status; 503 mirror not running, 409 batch in progress) | `pkg/dashboard/api_knowledge_connectors.go` |

## Contribute

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/contribute` | Public | Contribute Landing | `pkg/dashboard/api_contribute.go` |
| `GET` | `/contribute/{tab}` | Public | Contribute Landing | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/ws` | Public | s.contribute Hub.Handle WS | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/register` | Public | Contribute Register | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/invite` | Public | Contribute Invite | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/reissue-token` | Public | Contribute Reissue Token | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/status` | Public | Contribute Status; includes `description`, this hive's `project.description` (`""` when unset), to send to a hub's register/heartbeat with `actionable_items` | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/repositories` | Public | Contribution-eligible repositories for a contributor `repo_scope`: `{repositories:[{id,forge,host,full_name}],generated_at}`, the monitored repos minus `hub.disabled_repos`; `id` is `{forge}/{host}/{owner}/{name}` lower-cased ([#12805](https://github.com/hivecommons/hive/issues/12805)) | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/activity` | Public | Contribute Activity | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/fleet` | Public | Contribute Fleet; honors `Accept-Encoding: gzip`; `Cache-Control: private`, so a shared cache never serves one viewer's role-filtered copy to another | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/relay-peers` | Public | Connected relay peers for Settings > Extensions: `{peers:[{name, capabilities}]}`, one row per connection with the contributor's public name (GitHub username, else contributor id) and declared relay capabilities — the small projection of the fleet the tab hydrates instead of the full snapshot ([#28841](https://github.com/hivecommons/hive/issues/28841)) | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/events` | Public | Contribute Events (SSE). Every frame carries a monotonic `seq`; a connection whose channel filled gets a `gap` frame naming how many events it missed, so a long-lived client can tell "nothing happened" from "I missed events" ([#6218](https://github.com/hivecommons/hive/issues/6218)) | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/queue` | Public | Contribute Queue | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/opportunistic` | Public | Contribute Opportunistic | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/role-trust` | Public path; caller identity resolved server-side | Preflight for a local Clanker runner: `{role, allowed, reason, github_username, trust_tier}`. `allowed` is true only when the role is in `hub.clanker_agent_roles`, the identity holds an explicit grant in `hub.clanker_agent_grants`, and the tier is at or above the role floor. Unknown identity or unconfigured role answers 200 with `allowed:false` and a reason | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/review-queue` | GitHub identity plus the explicit Clanker grant for the reviewer role (401 anonymous, 403 ungranted) | The gated ranked PR review queue for a local reviewer worker; re-checks the reviewer grant on every call | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/role-work` | Public path; Clanker gate (`hub.clanker_agent_roles`, `hub.clanker_agent_grants` and the role's trust floor) | Items the named role's work lane offers, each with its claim state See [details](#get-apicontributerole-work). | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/role-work/claim` | Public path; same Clanker gate | Take or renew one lane item for the caller. See [details](#post-apicontributerole-workclaim). | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/role-work/renew` | Public path; same Clanker gate | Extend the caller's own claim expiry by `claim_ttl_s` seconds (the answer carries the live value); another holder's claim is refused by name. When the claimed item has closed or merged the answer is 409 `status:"item_gone"` and the claim is released by that answer with reason `item_gone` in the release audit ([#25952](https://github.com/hivecommons/hive/issues/25952)): the item counts as gone only when the last enumeration ran after the claim was taken, is not a restored or last-good copy for the item's repository, lists something open, does not list the item, and the role's lane no longer carries it either - an item that is still enumerated (a judged head, a pushed head still in CI), or whose lane could not be read, keeps renewing. Takes the same optional `instance` field as the claim, scoped to that worker's own claim | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/role-work/release` | Public path; same Clanker gate | Release the caller's claim; takes the same optional `instance` field as the claim, scoped to that worker's own claim. See [details](#post-apicontributerole-workrelease). | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/role-work/recommendation` | Public path; same Clanker gate, and the role must work the `adjudication_queue` lane at ACMM level 5 or above | Record the adjudicator's recommendation on an item that asks a person: `{role, instance?, repo, id, type: change\|issue, recommendation: approve\|send-back\|hold\|close\|needs-owner, reason, note?, checked?, revision}`. Nothing is written to the forge. An `approve` that the facts the hive reads itself do not support is stored as `needs-owner`, with `requested` and one entry in `refusals` per fact. 409 `not_asking` when the item asks nobody, 503 with `Retry-After` when the stage tracker cannot be read or the record cannot be saved. `GET /api/stage-tracker` shows the record as `recommendation`. See [Adjudicator recommendations](adjudicator-recommendations.md) ([#28737](https://github.com/hivecommons/hive/issues/28737)). | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/role-work/facts` | Public path; same Clanker gate, and the role must work the `adjudication_queue` lane | What the hive reads from the forge right now about an item that asks a person (`role`, `repo`, `id`): `{facts, refusals}`, where `refusals` is what would refuse an approval. 409 `not_asking` for any other item. See [Adjudicator recommendations](adjudicator-recommendations.md) ([#28793](https://github.com/hivecommons/hive/issues/28793)). | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/adjudicator/track-record` | Dashboard auth/session | How often people agree with the adjudicator, per day and per kind of item (`days`, 1 to 90, default 14), and how many items wait for it. See [The track record](adjudicator-recommendations.md#the-track-record) ([#28793](https://github.com/hivecommons/hive/issues/28793)). | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/worker-fleet-report` | Public path; server-verified GitHub identity; each reported role passes the same Clanker gate as `worker-presence` (the hive owner, or a login holding a grant for the role) | The worker autoscaler's report for the Flow panel's health line ([#28746](https://github.com/hivecommons/hive/issues/28746)): per role `wanted`, `ready` and the last hour's `evictions` (`count`, `reason`), with a `ttl_s` lifetime (default 600, clamped to 60-3600). Display only; replaces the previous report whole; rows the caller may not report are dropped and named in `dropped_roles`, and a caller who may report none is refused 403. An expired report is dropped, never quoted | `pkg/dashboard/api.go` |
| `GET` | `/api/adjudicator/standing-rules` | Owner role | The owner's standing-rules page ([#28824](https://github.com/hivecommons/hive/issues/28824)): the effective `hub.adjudicator_self_tuning` mode (`off`/`observe`/`on`, default `observe`), every rule with its state (`proposed`, `accepted`, `declined`, `removed`, `stopped`) and evidence, the `candidates` the bounds support next, `decisions_recorded`, and `store_notice` (empty unless the store file was damaged: it is then set aside as a backup and the store starts empty). The hive never adopts a rule by itself; a rule's answer is a recommendation only. | `pkg/dashboard/standing_rules.go` |
| `POST` | `/api/adjudicator/standing-rules/{id}/accept` | Owner role | Records the owner's acceptance of a proposed standing rule ([#28824](https://github.com/hivecommons/hive/issues/28824)); audited as `standing_rule_accept`. 404 for an unknown id, 409 when the rule is not proposed. | `pkg/dashboard/standing_rules.go` |
| `POST` | `/api/adjudicator/standing-rules/{id}/decline` | Owner role | Records the owner's refusal of a proposed standing rule; the kind then stays out for sixty days ([#28824](https://github.com/hivecommons/hive/issues/28824)); audited as `standing_rule_decline`. 404 for an unknown id, 409 when the rule is not proposed. | `pkg/dashboard/standing_rules.go` |
| `POST` | `/api/adjudicator/standing-rules/{id}/remove` | Owner role | Takes an accepted standing rule off with one call; the kind then stays out for sixty days ([#28824](https://github.com/hivecommons/hive/issues/28824)); audited as `standing_rule_remove`. 404 for an unknown id, 409 when the rule is not accepted. | `pkg/dashboard/standing_rules.go` |
| `POST` | `/api/contribute/clanker-grant` | Owner only (403 otherwise) | The All agents inspector's actions on a not-authorized Clanker row: `{login, role, action}` with action `authorize` (writes the missing `hub.clanker_agent_roles`/`hub.clanker_agent_grants` entry through the same validate-and-save path the governor hub settings use) or `block` (removes the login's grant for the role and closes its live connections with the reason). Both take effect immediately; the response is `{ok:true, status:"updated"}` and the client re-reads the hub | `pkg/dashboard/api.go` |
| `POST` | `/api/contribute/review-verdict` | Server-resolved GitHub identity (dashboard session or a GitHub token validated against the API) plus a grant in `review.external_verdicts` covering the login and repository | Record one outside reviewer's structured verdict for one perspective, or an array with one verdict per perspective, at the PR's current head. See [details](#post-apicontributereview-verdict). | `pkg/dashboard/api_external_review_verdict.go`, `pkg/dashboard/api.go` |
| `GET` | `/api/contribute/review-verdict` | Server-resolved GitHub identity, the same check the POST applies (401 anonymous); read-only capability probe that reads and records nothing | `{ok, post_comment}`: the protocol options the verdict route honours. `post_comment:true` means the route accepts `post_comment:false` on the POST and posts the aggregated comment when coverage completes, so `bin/hive-review-verdict.sh --progressive` can deliver a perspective set one call at a time; a hive that does not answer it makes the client fall back to its single combined submission | `pkg/dashboard/api_external_review_verdict.go`, `pkg/dashboard/api.go` |
| `GET` | `/api/contribute/limits` | Public | Contribute Limits | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/metrics` | Public | Contribute Metrics | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/me` | Public path; caller identity resolved server-side (401 anonymous; a signed-in caller with no profile on this hive gets 200 with `has_profile:false` and no counters, [#12111](https://github.com/hivecommons/hive/issues/12111)) | The caller's OWN contribution stats — issues worked (24h and all-time), completions that produced a verified PR (24h and all-time, [#7894](https://github.com/hivecommons/hive/issues/7894)), and failures. No username parameter, so it only ever answers for its caller ([#6543](https://github.com/hivecommons/hive/issues/6543)) | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/contributor` | Public | Contribution figures for one registered GitHub login (`?username=`), same builder as `/api/contribute/me` minus viewer-private fields (`announcement_dismissed_id`, `eligible_for_trusted`); adds `no_pr_split`. An unknown login gets 200 with `has_profile:false`; a missing username gets 400 | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/run-stats/models` | Public | Per-model run evidence for the contributor wall: runs, verified-PR share, and failure rate over the selected window. | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/wall` | Public | Contributor wall posts when the hive-wide wall switch is enabled; anonymous readers see visible posts, authors can still see their own hidden posts. | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/wall` | Signed-in contributor | Create a 500-character plain-text wall post or one-level reply, with optional `model`, `backend`, and `repo` tags. Returns 401 anonymous, 403 when disabled/revoked/muted, and 429 when rate-limited. | `pkg/dashboard/api_contribute.go` |
| `DELETE` | `/api/contribute/wall/{id}` | Post author | Author deletes their own wall post; action is audit logged. | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/wall/{id}/hide` | Owner/read-write | Hide a wall post from public readers while leaving it visible to the author; action is audit logged and pushed over `/api/contribute/events`. | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/wall/{id}/flag` | Signed-in contributor | Flag a wall post for Management review; action is audit logged. | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/triage` | Public | Contribute Triage | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/rework` | Public | Contribute Rework Queue | `pkg/dashboard/api_contribute.go` |
| `PUT` | `/api/contribute/queue/order` | Public | Contribute Queue Order | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/queue/hold` | Public | Contribute Queue Hold | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/queue/hold/clear` | Public | Contribute Queue Hold Clear | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/interests` | Public | Contribute Interests | `pkg/dashboard/api_contribute.go` |
| `PUT` | `/api/contribute/interests` | Public | Contribute Interests | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contributors` | Dashboard auth/session | Contributors List; honors `Accept-Encoding: gzip` | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contributors/{id}` | Dashboard auth/session | Contributor Get | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contributors/{id}/wall-mute` | Owner only | Mute or unmute a contributor from posting to the contributor wall; action is audit logged. | `pkg/dashboard/api_contribute.go` |
| `PUT` | `/api/contributors/{id}/trust` | Owner only | Contributor Trust | `pkg/dashboard/api_contribute.go` |
| `PUT` | `/api/contributors/{id}/agent-role` | Owner only | Contributor Agent Role | `pkg/dashboard/api_contribute.go` |
| `PUT` | `/api/contributors/{id}/agent-role-grants` | Owner only | Contributor Agent Role Grants | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contributors/{id}/revoke` | Owner only | Contributor Revoke | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contributors/{id}/requeue` | Dashboard auth/session | Contributor Requeue | `pkg/dashboard/api_contribute.go` |
| `DELETE` | `/api/contributors/{id}` | Owner only | Contributor Delete | `pkg/dashboard/api_contribute.go` |
| `GET` | `/contribute/dossier/{username}` | Public | Contributor Dossier Page (HTML) | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/run-stats` | Public | Contribute Run Stats. Each backend row carries `no_result`: the subset of `completed` runs that produced nothing (no verified PR, no no-work-family verdict) ([#24003](https://github.com/hivecommons/hive/issues/24003)) | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/runs` | Public | Contributor run history: newest-first issue and rework runs share one `days` window and `limit`. Rework rows have `kind: "fix-pr"`, `fix_prs`, and `fix_push` (`pushed`, `not_pushed`, `refused` when GitHub denied the relay's push and the run is `outcome: "blocked"`, or omitted when unknown; a `refused` row is outside the push rate, [#24966](https://github.com/hivecommons/hive/issues/24966)). Older rework was not recorded. An issue run that produced nothing carries `no_result: true` and keeps `outcome: "completed"` ([#24003](https://github.com/hivecommons/hive/issues/24003)). `pane_tail` is only available to owner/read-write viewers. | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/decisions` | Owner/read-write | Contribute Hub Decisions | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/dossier` | Public | Contribute Dossier Get | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/dossier` | Public | Contribute Dossier Update | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/leaderboard/contributor/{username}/heraldry` | Public | Contributor Heraldry | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/cards/player/{asset}` | Public | OpenAPI alias for a cacheable contributor social-card SVG (`asset` is `<github-login>.svg`). | `pkg/dashboard/social_cards.go` |
| `GET` | `/api/cards/achievement/{login}/{asset}` | Public | OpenAPI alias for a cacheable attained-achievement SVG (`asset` is `<achievement-id>.svg`). | `pkg/dashboard/social_cards.go` |
| `GET` | `/api/cards/leaderboard/{asset}` | Public | OpenAPI alias for a cacheable leaderboard-summary SVG (`contributors.svg`, `teams.svg`, or `swarm.svg`). | `pkg/dashboard/social_cards.go` |
| `GET` | `/cards/player/{asset}` | Public | Cacheable 1200×630 SVG social card for one public contributor profile. | `pkg/dashboard/social_cards.go` |
| `GET` | `/cards/achievement/{login}/{asset}` | Public | Cacheable SVG achievement-unlocked card for an attained Achievement System 2.0 badge. | `pkg/dashboard/social_cards.go` |
| `GET` | `/cards/leaderboard/{asset}` | Public | Cacheable SVG summary card for `contributors`, `teams`, or `swarm`. | `pkg/dashboard/social_cards.go` |
| `GET` | `/share/player/{login}` | Public | Share landing page with Open Graph/Twitter metadata for a contributor card and link to the public dossier. | `pkg/dashboard/social_cards.go` |
| `GET` | `/share/achievement/{login}/{achievementID}` | Public | Share landing page with metadata for an unlocked achievement card and link to the public dossier. | `pkg/dashboard/social_cards.go` |
| `GET` | `/share/leaderboard/{board}` | Public | Share landing page with metadata for a public leaderboard card and link to live standings. | `pkg/dashboard/social_cards.go` |
| `PUT` | `/api/contribute/help-links` | Owner/read-write | Contribute Help Links | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/contribute/operators/message` | Public path; caller identity resolved server-side (401 anonymous, 403 without a profile) | Returns only the signed-in contributor's unacknowledged operator messages; no username/body field can select another recipient ([#8461](https://github.com/hivecommons/hive/issues/8461)). | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/operators/message` | Owner/read-write | Sends a sanitized, length-capped one-to-one operator note to a contributor profile, persists it until acknowledgement, and pushes it to matching live relay sockets only ([#8461](https://github.com/hivecommons/hive/issues/8461)). | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/contribute/operators/message/ack` | Public path; caller identity resolved server-side | Acknowledges the signed-in contributor's own message, optionally recording a short sanitized reply for operators. | `pkg/dashboard/api_contribute.go` |

### Issue claims (hivecommons/hive#8380)

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/claims` | Dashboard auth | Every live worker claim (`{enabled, claims:[…]}`); `enabled:false` when `claims.enabled: false`. While a rework call is open the payload also carries `rework_offers` (one row per call: `repo`, `issue`, `holder`, `holder_id` and `head` when known, `kind`, `pr`, `reason`, `offered_at`, `seconds_left`, `accepted`), and `rework_unclaimed_total` once the rule has released a claim; both are omitted when empty | `pkg/dashboard/claims_api.go` |
| `GET` | `/api/claims/{owner}/{repo}/{number}` | Dashboard auth | `{held, claim}` for one issue, plus `rework_offer` while a rework call is open on it | `pkg/dashboard/claims_api.go` |
| `POST` | `/api/claims/{owner}/{repo}/{number}` | Signed-in / hub-proxied / GitHub-token caller claims as a **human** under their login; a verified owner token claims as the owner | Body `{force, ttl_s, session}`. 200 with `outcome` `claimed`/`renewed`/`taken_over`; 409 with `outcome` `held` (same rank, retry with `force`) or `refused` (higher rank holds it) and a `hint` | `pkg/dashboard/claims_api.go` |
| `DELETE` | `/api/claims/{owner}/{repo}/{number}` | Same identity rules | Body `{force, reason}`. Releases your claim or a lower-ranked holder's; `force` with a verified owner role releases regardless of holder | `pkg/dashboard/claims_api.go` |

### `/api/v1` contributor subpaths

`handleAPIv1` dispatches authenticated contributor API calls below `/api/v1`.
Every request must carry a GitHub personal access token in the `Authorization`
header, using either the `Bearer <token>` scheme (hosted clients) or the
legacy `token <token>` scheme (what `gh auth token` and older hive CLIs
send). Both are accepted; the legacy scheme is retained for backward
compatibility. Credentials in the query string (`?token=`) are NOT supported
and are rejected, because query strings land in ingress and access logs. The
same rule applies to the shared dashboard owner token: send it in the
`Authorization` header, not in URLs. Dashboard terminal links use
`/api/terminal/handoff` to mint a ≤60-second single-use `code` for the browser
navigation instead of putting the owner token in the terminal URL.

Authorization: every `/api/v1` path except `/api/v1/me` additionally requires
the caller to be in the hive's authorized-users allowlist (any role), and
returns `403` otherwise — contributor, activity and knowledge data are
hive-private, not world-readable. `/api/v1/me` is exempt because it only
returns the caller's own profile. Client-supplied `X-Hive-User`, `X-Hive-Role`
and owner-verified headers are stripped at the top of the handler; identity is
always resolved server-side from the validated token.

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET`/`POST` | `/api/v1/status` | GitHub token + allowlist | Contributor status summary | `pkg/dashboard/api_contribute.go` |
| `GET`/`POST` | `/api/v1/queue` | GitHub token + allowlist | Paginated ready-work listing (`?limit=<int>&offset=<int>`) over the actionable/offerable backlog | `pkg/dashboard/api_contribute.go` |
| `GET`/`POST` | `/api/v1/activity` | GitHub token + allowlist | Contributor activity feed | `pkg/dashboard/api_contribute.go` |
| `GET`/`POST` | `/api/v1/contributors` | GitHub token + allowlist | Contributor list | `pkg/dashboard/api_contribute.go` |
| `GET`/`POST` | `/api/v1/knowledge` | GitHub token + allowlist | Knowledge export | `pkg/dashboard/api_contribute.go` |
| `GET`/`POST` | `/api/v1/me` | GitHub token (self-scoped, no allowlist) | Current contributor profile | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/v1/contributor/me/waiting` | Contributor registration token (not a GitHub token) | What is waiting on the calling contributor, schema `hive.contributor.waiting/v1`. Open items by default, oldest start first; `?include_answered=1&since=<RFC 3339>` adds answered history. Scoped to the token's contributor; the summary is a fixed phrase, never issue text. Answered records are kept 90 days (`HIVE_CONTRIBUTOR_WAITING_RETENTION_DAYS`) ([#25003](https://github.com/hivecommons/hive/issues/25003)) | `pkg/dashboard/contribute_waiting.go`, `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/v1/prs/{owner}/{repo}/{number}/queue-automerge` | GitHub token + merger/owner role (POST only; GET returns 405) | Queue PR auto-merge using the validated actor and current PR head | `pkg/dashboard/api_contribute.go` |
## Nous / Experiment Lab

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/nous/status` | Dashboard auth/session | Nous Status — includes `experimentLoop` (`dir`, `lastWriteAt`, `running`, `idleAfterSeconds`): whether the external experiment loop, the only producer of proposals, has written under `/var/run/nous/governor` within 24 evaluation cycles; ready cards then carry `experimentLoopIdle` ([#12541](https://github.com/hivecommons/hive/issues/12541)) | `pkg/dashboard/api.go` |
| `GET` | `/api/nous/ledger` | Dashboard auth/session | Nous Ledger | `pkg/dashboard/api.go` |
| `GET` | `/api/nous/principles` | Dashboard auth/session | Nous Principles | `pkg/dashboard/api.go` |
| `POST` | `/api/nous/approve` | Owner only | Nous Approve | `pkg/dashboard/api.go` |
| `POST` | `/api/nous/abort` | Owner only | Nous Abort: stops the experiment — pauses the active campaign (the lab stops observing it, its scope is released until it is resumed) and answers a pending gate with `abort`; the response says which of the two happened (`paused`, `gateAborted`). It does not withdraw a repo change the experiment agent already opened (#28844). | `pkg/dashboard/api.go` |
| `PUT` | `/api/nous/mode` | Owner only | Nous Mode | `pkg/dashboard/api.go` |
| `PUT` | `/api/nous/scope` | Owner only | Nous Scope | `pkg/dashboard/api.go` |
| `GET` | `/api/nous/phase` | Dashboard auth/session | Nous Phase | `pkg/dashboard/api.go` |
| `PUT` | `/api/nous/gate-decision` | Owner only | Nous Gate Decision | `pkg/dashboard/api.go` |
| `GET` | `/api/nous/gate-pending` | Dashboard auth/session | Nous Gate Pending | `pkg/dashboard/api.go` |
| `POST` | `/api/nous/gate-respond` | Owner only | Nous Gate Respond | `pkg/dashboard/api.go` |
| `GET` | `/api/nous/gate-response` | Dashboard auth/session | Nous Gate Response | `pkg/dashboard/api.go` |
| `GET` | `/api/nous/config` | Dashboard auth/session | Nous Config Get | `pkg/dashboard/api.go` |
| `PUT` | `/api/nous/config/goals` | Owner only | Nous Config Goals — legacy; the dashboard no longer exposes the research question in the ⚙ dialog, use `PATCH /api/nous/campaigns/{id}` | `pkg/dashboard/api.go` |
| `PUT` | `/api/nous/config/repos` | Owner only | Nous Config Repos — the allow-list of repos experiments may target (empty = any) | `pkg/dashboard/api.go` |
| `PUT` | `/api/nous/config/output` | Owner only | Nous Config Output | `pkg/dashboard/api.go` |
| `PUT` | `/api/nous/config/fast-fail` | Owner only | Nous Config Fast Fail | `pkg/dashboard/api.go` |
| `PUT` | `/api/nous/config/schedule` | Owner only | Nous Config Schedule | `pkg/dashboard/api.go` |
| `PUT` | `/api/nous/config/controllables` | Owner only | Nous Config Controllables | `pkg/dashboard/api.go` |
| `PUT` | `/api/nous/config/principles` | Owner only | Nous Config Principles | `pkg/dashboard/api.go` |
| `DELETE` | `/api/nous/principles/{id}` | Owner only | Nous Delete Principle | `pkg/dashboard/api.go` |
| `POST` | `/api/nous/campaign/start` | Owner only | Nous Campaign Start — archives the active campaign and starts a new experiment whose baseline restarts at 0 ([#12501](https://github.com/hivecommons/hive/issues/12501)) | `pkg/dashboard/api.go` |
| `GET` | `/api/nous/campaigns` | Any | Nous Campaigns List — every experiment with its per-campaign baseline, scope, results and stage ([#12532](https://github.com/hivecommons/hive/issues/12532)) | `pkg/dashboard/api.go` |
| `POST` | `/api/nous/campaigns` | Owner only | Nous Campaigns Create — starts an experiment alongside the running ones; 409 `scope_conflict` when a running experiment shares a repo target or both are hive-wide ([#12532](https://github.com/hivecommons/hive/issues/12532)) | `pkg/dashboard/api.go` |
| `PATCH` | `/api/nous/campaigns/{id}` | Owner only | Nous Campaign Patch — pause / resume / archive, or edit question, hypothesis and scope. Hypothesis/tag edits save in place (`status: "updated"`); a changed question or repo set needs `restart: true` (else 409 `restart_required`) and archives the campaign as version N while creating version N+1 with `restartedFrom` (`status: "restarted", campaign, archived`); resume, scope widening and restarts re-run the conflict guard ([#12532](https://github.com/hivecommons/hive/issues/12532)) | `pkg/dashboard/api.go` |
| `POST` | `/api/nous/promote` | Owner only | Nous Promote (manual verdict promotion to an issue or Spektacular run; see [experiment-lab.md](experiment-lab.md#verdict-card-and-manual-promote)) | `pkg/dashboard/api.go` |
| `POST` | `/api/nous/artifacts/sync` | Owner only | Nous Artifact Sync | `pkg/dashboard/api.go` |
| `POST` | `/api/nous/reset` | Owner only | Nous Reset (wipe baseline snapshots, learned knowledge or everything; see [experiment-lab.md](experiment-lab.md#resetting-data)) | `pkg/dashboard/api.go` |

## Inception

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `POST` | `/api/inception/start` | Owner only | Inception Start | `pkg/dashboard/api.go` |
| `POST` | `/api/inception/scan` | Owner only | Inception Scan | `pkg/dashboard/api.go` |
| `GET` | `/api/inception/state` | Dashboard auth/session | Inception State | `pkg/dashboard/api.go` |
| `POST` | `/api/inception/questions` | Owner only | Inception Set Questions | `pkg/dashboard/api.go` |
| `POST` | `/api/inception/answer` | Owner only | Inception Answer | `pkg/dashboard/api.go` |
| `POST` | `/api/inception/facts` | Owner only | Inception Record Facts | `pkg/dashboard/api.go` |
| `GET` | `/api/inception/scaffold` | Dashboard auth/session | Inception Scaffold | `pkg/dashboard/api.go` |
| `POST` | `/api/inception/approve` | Owner only | Inception Approve | `pkg/dashboard/api.go` |
| `POST` | `/api/inception/reset` | Owner only | Inception Reset | `pkg/dashboard/api.go` |
| `GET` | `/api/inception/ideation-facts` | Dashboard auth/session | Inception Ideation Facts | `pkg/dashboard/api.go` |
| `GET` | `/api/inception/download` | Dashboard auth/session | Inception Download | `pkg/dashboard/api.go` |
| `GET` | `/api/inception/has-files` | Dashboard auth/session | Inception Has Files | `pkg/dashboard/api.go` |
| `PUT` | `/api/inception/wiki-name` | Owner only | Inception Rename Wiki | `pkg/dashboard/api.go` |
| `POST` | `/api/inception/import` | Owner only | Inception Import | `pkg/dashboard/api.go` |

## Beads

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/beads` | Dashboard auth/session | Beads List | `pkg/dashboard/api.go` |
| `GET` | `/api/beads/{agent}` | Dashboard auth/session | Beads List | `pkg/dashboard/api.go` |
| `POST` | `/api/beads/{agent}` | Owner only | Beads Create | `pkg/dashboard/api.go` |
| `POST` | `/api/beads/reset` | Owner only | Beads Reset | `pkg/dashboard/api.go` |
| `POST` | `/api/beads/reset/{agent}` | Owner only | Beads Reset Agent | `pkg/dashboard/api.go` |

## Sessions

8 routes — see [api-reference/sessions.md](api-reference/sessions.md).

## Customers

13 routes — see [api-reference/customers.md](api-reference/customers.md).

## Dashboard miscellaneous

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/audit` | Read-write role | Audit Log — `{"entries": [...]}` envelope, newest first, capped at 200; `repo`, `number`, `action`, `since` (with `contributor`, `sensitive`) search every retained audit file before the cap ([filters](audit-log.md#filtering-the-whole-retained-log)); response shape and the serve-time `user_name` field in [audit-log.md](audit-log.md#get-apiaudit) | `pkg/dashboard/api.go` |
| `GET` | `/api/audit/item` | Read-write role | One issue or PR's hive history, open or closed: audit entries, merged-ledger entry, Activity monitor row; `repo`, `number` required ([audit-log.md](audit-log.md#get-apiaudititem)) | `pkg/dashboard/api.go` |
| `GET` | `/api/watchdog/activity` | Read-write role | Watchdog activity readout for the Health tab (#7254): `watchdog-*` audit actions over `?days=` (default 30, clamped to 90) — total / taken / observed / `byAction`, a zero-filled per-day `daily` histogram, per-agent `agents` liveness, and the Observe → Heal `promotion` hint; see [agent-watchdog.md](agent-watchdog.md#watchdog-activity-strip) | `pkg/dashboard/api.go` |
| `GET` | `/ask` | Dashboard auth/session | Agent-first ask/canvas page; asks go to `POST /api/chat`, see [Agent-first GUI](agent-first-gui.md) | `pkg/dashboard/api.go` |
| `POST` | `/api/presence` | Dashboard auth/session | Presence | `pkg/dashboard/api.go` |
| `GET` | `/api/prompt-history` | Dashboard auth/session | Prompt History | `pkg/dashboard/api.go` |
| `POST` | `/api/self-upgrade` | Owner only | Self Upgrade | `pkg/dashboard/api.go` |
| `GET` | `/api/backup/status` | Owner only | Backup Status — `available:false` with a reason when no encryption key is configured | `pkg/dashboard/api.go` |
| `POST` | `/api/backup` | Owner only | Backup Download — `412` when no encryption key is configured (never an unencrypted archive) | `pkg/dashboard/api.go` |
| `POST` | `/api/banner-dismissed` | Dashboard auth/session | `{id}`: a hub banner's dismissal is logged only. `hive-description`, the owner's "Describe this hive for contributors" banner, is kept under the caller's login in `/data/dashboard-dismissed-notices.json` and comes back as `description_reminder_dismissed` on `GET /api/onboarding/status`. 403 signed out or read-only, 500 when it cannot be stored | `pkg/dashboard/api.go` |
| `GET` | `/api/history` | Dashboard auth/session | History | `pkg/dashboard/api.go` |
| `GET` | `/api/timeline` | Dashboard auth/session | Timeline | `pkg/dashboard/api.go` |
| `GET` | `/api/lifecycle-timeline` | Dashboard auth/session | Issue→PR lifecycle journeys plus derived stage timeline. Each journey keeps the dense `stages` map and adds a backwards-compatible `details` object for expandable rows: chronological stages with durations, current-stage age, agent, classification attrs, issue/PR links, blocked reason, and kick/run identifiers when recorded. | `pkg/dashboard/api.go` |
| `GET` | `/api/pr-throughput` | Dashboard auth/session | Throughput: pull/merge requests and issues across tracked forges. Counts hive-created PRs/issues, hive/observed reviews, observed PR merges/closures, and issue closes over `?hours=N` (default 24, capped at audit retention; `hours=0` = all time from durable counters in `/data/pr-throughput-counters.json`) with optional exact case-insensitive `?repo=owner/name` and `?role=created\|reviewed\|merged` for the actor trend. The response keeps legacy `opened`/`merged`/`closed`, `merged_by_path`, `buckets`, velocity metrics, previous-window trends, top agents/repos/reasons, and `recorded_since`, and adds `by_actor` (`pr`/`issue` × `created`/`reviewed`/`merged`/`closed` × `hive`/`human`/`other`) plus `series` points (`t`, `hive`, `human`, `other`) for the selected role. | `pkg/dashboard/api.go` |
| `GET` | `/api/drill/funnel` | Dashboard auth/session | Native-outage verification drill funnel (#29504): the five numbers the 2027-01-01 outage audit measured over `?window=` (a Go duration, default `1h`, bounded 1m–24h) — claim lag (`kick_to_start`), claim→PR (`start_to_pr`) and PR→merge (`pr_to_merge`) as `{p50_h, p95_h, n}` from the lifecycle timeline, the review queue's priority-split depth, and the needs-decision park count off the memoised stage tracker. See [details](#get-apidrillfunnel) and the [drill runbook](native-outage-drill.md). | `pkg/dashboard/api.go` |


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

| `GET` | `/api/widget` | Dashboard auth/session | Widget | `pkg/dashboard/api.go` |
| `GET` | `/api/widget/skin` | Dashboard auth/session or widget token | Widget Skin: the resolved palette, fonts, feel metrics and panel list a desktop widget renders from (RFC #22969 S-51). With no `skin` parameter the response resolves the caller's effective selection in the dashboard's order (person, then `by_device.desktop`, then the hive selection, then the hive default), using the minting owner as the viewer for a widget token or Linux widget key; a pinned `<owner>/<slug>[@version]` freezes one. Every widget read response also carries the followed look's digest in `X-Hive-Skin-Digest`. `target` names the widget (`ubersicht`, `kde`, `gnome`); `panels` trims the panel list. Accepts the read-only widget token in `X-Hive-Widget-Token`, like `/api/widget/summary`. | `pkg/dashboard/api.go` |
| `GET` | `/api/widget/source/{name}` | Dashboard auth/session or widget token | Widget Source: one shipped Übersicht widget's current source plus its release digest, for the widget's own in-place update. Read-only and GET/HEAD only; `name` is a closed allowlist (`hive-status`, `activity`, `activity-detail`, `contributors`, `cost`, `customers`, `governor`), so an unknown name is a 404. The digest travels in `X-Hive-Widget-Version` and as the body's `hive-widget-version` marker; the widget carries its configuration block into the new source and atomically replaces its file. Accepts the read-only widget token in `X-Hive-Widget-Token`. | `pkg/dashboard/api.go` |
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
| `POST` | `/api/prs/{owner}/{repo}/{number}/queue-automerge` | Merger/owner role | Queue PRAuto Merge | `pkg/dashboard/api.go` |
| `GET` | `/api/inference/models/{backend}` | Dashboard auth/session | Inference Models | `pkg/dashboard/api.go` |
| `GET` | `/api/hive-id` | Dashboard auth/session | Hive IDGet | `pkg/dashboard/api.go` |
| `PUT` | `/api/hive-id` | Owner only | Hive IDSet | `pkg/dashboard/api.go` |
| `POST` | `/api/chat` | Dashboard auth/session | Chat. JSON body `{"query": "<text>", "history": [...]}`; `message` is accepted as an alias for `query` (`query` wins when both are set). A missing or blank field returns 400 `query is required`. `!`-prefixed commands go to the chat spine (`{"accepted":true,"seq":N}`, read-write); the `!inception` command is a retired stub that answers with a pointer to the dashboard Sessions section and does not call the retired `/api/inception/*` routes, and unprefixed replies are not interpreted as inception answers. | `pkg/dashboard/api.go` |
| `GET` | `/api/auth/token` | Public | Auth Token | `pkg/dashboard/api.go` |
| `GET` | `/api/v1/` | GitHub token | Contributor v1 API dispatcher | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/v1/` | GitHub token | Contributor v1 API dispatcher | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/docs` | Dashboard auth/session | APIDocs | `pkg/dashboard/api_contribute.go` |
| `GET` | `/leaderboard` | Public | Leaderboard Page | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/leaderboard` | Public | Leaderboard API | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/leaderboard/teams` | Public | Team Leaderboards | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/leaderboard/style` | Public | Leaderboard Style | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/logs/sources` | Dashboard auth/session | Log sources (#11942): every source name this hive knows (`hive`, the default, plus `proxy`, `hive-output`, `litellm` and `requests` from #11944, `starts` and `crash` from #11945, and `contributor-console` from #22612), each marked `available` or not with a `reason`; names only, no log text. Wrapped by the admin MCP `log_sources` tool; see [design/admin-mcp.md](design/admin-mcp.md#log-read) | `pkg/dashboard/api_logs.go` |
| `GET` | `/api/logs/read` | Read-write role (checked by the handler) | Log read (#11942) See [details](#get-apilogsread). | `pkg/dashboard/api_logs.go` |
| `GET` | `/api/diag/agents/{name}/log` | Dashboard auth/session (role of the wrapped endpoint) | Diagnostic read (#11943): wraps `GET /api/agents/{name}/log` as `{text, content_type, truncated, bytes_total, ...}` — the newest `?max_bytes=` of the scrubbed log (default 64 KiB, at most 128 KiB, clamping reported); `?explain=` passed through. Wrapped by the admin MCP `agent_log_read` tool; see [admin-mcp.md](admin-mcp.md#diagnostic-reads) | `pkg/dashboard/api_diag.go` |
| `GET` | `/api/diag/agents/{name}/kicks` | Dashboard auth/session (role of the wrapped endpoint) | Diagnostic read (#11943): wraps `GET /api/agents/{name}/kicks`, scrubbed, newest first, oldest entries dropped (and reported in `trimmed`) to stay under 128 KiB. Wrapped by `agent_kicks_list`; see [admin-mcp.md](admin-mcp.md#diagnostic-reads) | `pkg/dashboard/api_diag.go` |
| `GET` | `/api/diag/agents/{name}/kicks/{id}` | Dashboard auth/session (role of the wrapped endpoint) | Diagnostic read (#11943): wraps `GET /api/agents/{name}/kicks/{id}` in the same text shape and bounds as the agent log. Wrapped by `agent_kick_read`; see [admin-mcp.md](admin-mcp.md#diagnostic-reads) | `pkg/dashboard/api_diag.go` |
| `GET` | `/api/diag/runs/{key}/log` | Read role (checked by the wrapped endpoint) | Diagnostic read (#11943): wraps `GET /api/runs/{key}/log` in the same text shape and bounds; `?stage=&gen=&tail=` passed through. Wrapped by `run_log_read`; see [admin-mcp.md](admin-mcp.md#diagnostic-reads) | `pkg/dashboard/api_diag.go` |
| `GET` | `/api/diag/runs/{key}/detail` | Dashboard auth/session (pane tails need read-write, as in the wrapped endpoint) | Diagnostic read (#11943): wraps `GET /api/runs/{key}/detail`, scrubbed; `raw_log` keeps its newest bytes and events/stages/prs/notes their newest entries to stay under 128 KiB, reported in `trimmed`. Wrapped by `run_detail_read`; see [admin-mcp.md](admin-mcp.md#diagnostic-reads) | `pkg/dashboard/api_diag.go` |
| `GET` | `/api/diag/health` | Public (as `/api/health/deep`) | Diagnostic read (#11943): wraps `GET /api/health/deep`, scrubbed and returned whole. Wrapped by `health_deep_read`; see [admin-mcp.md](admin-mcp.md#diagnostic-reads) | `pkg/dashboard/api_diag.go` |
| `GET` | `/api/diag/kick-outcomes` | Dashboard auth/session; detail for owner and read-write (as `/api/kick-outcomes`) | Diagnostic read (#23122): wraps `GET /api/kick-outcomes`, scrubbed and bounded. No filter: every agent's latest kick (`agents`) as `{kind, summary, at}`. `?agent=`: that agent's last kicks (`kicks`) with trigger, start/end times, PR/branch/sha, `refusal_code` and the quoted `quote`; a read-only session gets only the latest summary. `?role=`: the same per-agent lists for every configured agent in one agent role, under `agents[]`. `?outcome=` and `?since=` (RFC3339 or a duration such as `24h`/`7d`) filter the selection; `counts` holds a count per outcome kind (zero included) and `total` the selected entries. Wrapped by `kick_outcomes_read`; see [admin-mcp.md](admin-mcp.md#kick-outcomes) | `pkg/dashboard/api_diag.go` |
| `GET` | `/api/diag/sessions` | Dashboard auth/session (a private session only for its creator and owners, as `/api/sessions`) | Diagnostic read (#23425): wraps `GET /api/sessions`, scrubbed; the wrapped JSON comes back under `response`, oldest sessions dropped (and reported in `trimmed`) to stay under 128 KiB. Wrapped by `sessions_list`; see [admin-mcp.md](admin-mcp.md#inception-spek-sessions) | `pkg/dashboard/api_diag.go` |
| `GET` | `/api/diag/sessions/{id}/log` | Dashboard auth/session (`canViewSession`, as `/api/sessions/{id}/log`) | Diagnostic read (#23425): wraps `GET /api/sessions/{id}/log` as `{text, content_type, truncated, bytes_total, ..., session, session_status}` — the newest `?max_bytes=` of the scrubbed scrollback and visible screen (default 64 KiB, at most 128 KiB); `?lines=` is passed through. Wrapped by `session_log_read`; see [admin-mcp.md](admin-mcp.md#inception-spek-sessions) | `pkg/dashboard/api_diag.go` |
| `GET` | `/api/diag/prompt-history` | Read-write role (checked by the wrapped endpoint) | Diagnostic read (#11943): wraps `GET /api/prompt-history` (`?agent=&windowHours=` passed through); every entry scrubbed, each prompt cut at 8 KiB (`cut`, `full_bytes`), newest entries kept within 128 KiB with `truncated` and `entries_total`. Wrapped by `prompt_history_read`; see [admin-mcp.md](admin-mcp.md#diagnostic-reads) | `pkg/dashboard/api_diag.go` |
| `GET` | `/api/diag/config` | Owner only, verified by this hive (dashboard token or verified owner session) | Diagnostic read (#11943): the effective configuration as `GET /api/config/provenance` computes it — every key and environment name with the layer that set it (`also_set_by` for overridden layers, rejected overlay and last-good fallback in `provenance`); values only for keys and names on the documented `value_list`, all others set/not set; shown values scrubbed; the file itself never returned; `?offset=` pages keys. `agent_github_api_hourly_caps` gives the API proxy's GitHub API hourly cap as the configuration resolves it: `fleet`, `fleet_set`, `agents` (declared agent → effective cap; 0 = no cap) and `overrides` (agents with their own value). Wrapped by `config_effective_read`; see [admin-mcp.md](admin-mcp.md#diagnostic-reads) | `pkg/dashboard/api_diag.go` |
| `GET` | `/api/leaderboard/battle-log` | Public | Scrubbed public Battle Log activity feed for leaderboard widgets. | `pkg/dashboard/battle_log.go` |
| `GET` | `/api/leaderboard/hive-of-week` | Public | Featured weekly project metadata, configured render URLs (empty when none), gource source URL, and embed snippets. | `pkg/dashboard/battle_log.go` |
| `GET` | `/api/leaderboard/gource-log` | Public | Gource custom log source for a project/week, derived from public hive event data. | `pkg/dashboard/battle_log.go` |
| `POST` | `/api/leaderboard/hive-of-week/archive` | Owner only | Archive the selected project's weekly gource source log into knowledge; stores source only, never rendered video. | `pkg/dashboard/battle_log.go` |
| `GET` | `/api/leaderboard/contributor/{username}` | Public | Contributor Profile | `pkg/dashboard/api_contribute.go` |
| `GET` | `/api/hives` | Dashboard auth/session | Hives List: `{hives: [...]}`, one entry per registered hive (`id`, `project_name`, `org`, `hub_url`, `dashboard_url`, counts, `registered_at`, `last_heartbeat`). Optional, additive ([#24543](https://github.com/hivecommons/hive/issues/24543)): `description`, the owner's plain-text summary (at most 200 characters, no markup or links; display as text only), absent when the hive sent none; `open_work: {count, as_of}`, the number of tasks the hive last reported it would offer a contributor and when the hub received it, absent when no figure arrived in the last hour. No repository or issue names are listed. | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/hives/register` | Dashboard auth/session | Hives Register: `project_name`, `org`, `hub_url` required; `dashboard_url` and `description` optional. A `description` longer than 200 characters, spanning lines, or carrying markup or a link is refused with `400`; re-registering replaces it. | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/hives/{id}/heartbeat` | Dashboard auth/session | Hives Heartbeat: `active_contributors`, `active_contributor_names`, `active_agents`, `actionable_items`, `description`. A sent `actionable_items` (the hive's own `/api/contribute/status` value) sets the listing's `open_work` with `as_of` now; a sent `description` replaces the stored one when valid and is ignored otherwise. | `pkg/dashboard/api_contribute.go` |
| `DELETE` | `/api/hives/{id}` | Owner only | Hives Delete | `pkg/dashboard/api_contribute.go` |
| `POST` | `/api/hives/onboard` | Dashboard auth/session | Hives Onboard | `pkg/dashboard/api_contribute.go` |
| `GET` | `/sso` | Public | SSO | `pkg/dashboard/server.go` |
## Hub SaaS

104 routes — see [api-reference/hub-saas.md](api-reference/hub-saas.md).

## Hub server

| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/login` | Hub handler-specific | Login | `pkg/hub/oauth.go` |
| `GET` | `/login/{provider}` | Hub handler-specific | Per-Provider Login (github or OIDC provider) | `pkg/hub/oauth.go` |
| `GET` | `/api/auth/callback` | Hub handler-specific | OAuth Callback | `pkg/hub/oauth.go` |
| `GET` | `/api/auth/user` | Hub handler-specific | Auth User | `pkg/hub/oauth.go` |
| `POST` | `/api/auth/logout` | Hub handler-specific | Logout | `pkg/hub/oauth.go` |
| `GET` | `/api/openrouter/connect/start` | Hub auth | Hub Open Router Start | `pkg/hub/openrouter.go` |
| `GET` | `/api/openrouter/qr` | Hub auth | Hub Open Router QR | `pkg/hub/openrouter.go` |
| `GET` | `/api/openrouter/models` | Hub auth | Hub Open Router Models | `pkg/hub/openrouter.go` |
| `GET` | `/api/openrouter/credit` | Hub auth | Hub Open Router Credit | `pkg/hub/openrouter.go` |
| `GET` | `/openrouter/callback` | Hub handler-specific | Hub Open Router Callback | `pkg/hub/openrouter.go` |
| `GET` | `/dashboard` | Hub handler-specific | Dashboard | `pkg/hub/saas.go` |
| `GET` | `/access-denied` | Hub handler-specific | Access Denied | `pkg/hub/saas.go` |
| `GET` | `/api/hub/clusters` | Hub auth | List Clusters | `pkg/hub/saas.go` |
| `GET` | `/api/hub/image-pulls` | Hub auth | Per-Release Image Pull Series | `pkg/hub/saas.go` |
| `GET` | `/api/reach` | Hub admin | PR Reach Report (?pr=NNN or ?recent=K) | `pkg/hub/saas.go` |
| `GET` | `/api/saas/admin/fleet-headroom` | Hub admin | Fleet Provider Headroom ([#26148](https://github.com/hivecommons/hive/issues/26148), RFC #5691 slice 2): heartbeat-reported provider capacity readings aggregated by quota pool, with the binding unscoped window's pace; readings older than 30 minutes read as `stale` and drop out of the pace | `pkg/hub/saas.go` |
| `GET` | `/api/saas/admin/fleet-app-budget` | Hub admin | Fleet GitHub App Budget ([#26148](https://github.com/hivecommons/hive/issues/26148), RFC #5691 slice 3): heartbeat-reported GitHub App installation rate-limit readings aggregated by App/installation ID, keyed by forge host; below a fifth of the hourly limit reads as `pressure`, and readings older than 30 minutes read as `stale` | `pkg/hub/saas.go` |
| `POST` | `/api/route` | Hub admin | Route Recommendation ([#26148](https://github.com/hivecommons/hive/issues/26148), RFC #5691 slice 5): ranks the spokes for `{github_host, org, repo}` by charter match, org coverage, repo overlap, headroom, App budget pressure and heartbeat freshness; `status` is `recommended`, `unassigned` or `refused` (repo already claimed and `allow_shared` not set). Recommendation-only: never writes spoke config | `pkg/hub/saas.go` |
| `GET` | `/metrics` | Registered only when `HIVE_METRICS_ENABLED`; requires the `HIVE_METRICS_TOKEN` bearer token (403 if the token is unset) | Prometheus request, tunnel-failure and connection metrics of the hub | `pkg/hub/metrics_prometheus.go` |
| `GET` | `/fleet` | Hub handler-specific | My-Hives Fleet Page (static; data via `/api/saas/my-hives`) | `pkg/hub/server.go` |
| `GET` | `/my-hives` | Hub handler-specific | 301 redirect to `/fleet` (query preserved) | `pkg/hub/server.go` |
| `POST` | `/api/shared-agent-pool/leases` | Hub handler-specific | Acquire or renew a shared CLI session lease | `pkg/hub/server.go` |
| `PUT` | `/api/shared-agent-pool/leases` | Hub handler-specific | Renew an active shared CLI session lease | `pkg/hub/server.go` |
| `DELETE` | `/api/shared-agent-pool/leases` | Hub handler-specific | Release a shared CLI session lease | `pkg/hub/server.go` |
| `POST` | `/api/heartbeat` | Hub handler-specific | Heartbeat | `pkg/hub/server.go` |
| `POST` | `/api/task-status` | Hub handler-specific | Task Status | `pkg/hub/server.go` |
| `GET` | `/api/registry` | Hub handler-specific | Registry. Per-hive rows carry the spoke charter ([#26148](https://github.com/hivecommons/hive/issues/26148), RFC #5691 slice 1): `charter` (the effective scope statement), `charterSource` (`spoke` or `hub`), `charterSpoke` (the spoke-reported `project.charter`) and `charterOverride` (`{value, updated_at}` when a hub operator set an override; the `updated_by` provenance is admin-only and withheld here) | `pkg/hub/server.go` |
| `GET` | `/api/hub/leaderboard` | Hub handler-specific | Leaderboard | `pkg/hub/server.go` |
| `GET` | `/api/hub/stats` | Hub handler-specific | Stats | `pkg/hub/server.go` |
| `GET` | `/api/fleet-stats` | Hub handler-specific | Fleet Stats | `pkg/hub/server.go` |
| `GET` | `/api/hub/evidence` | Hub admin | Read-only cross-hive evidence drill-down from each spoke's stored heartbeat `evidence` summary ([#12116](https://github.com/hivecommons/hive/issues/12116)) See [details](#get-apihubevidence). | `pkg/hub/evidence.go` |
| `GET` | `/api/hub/evidence/report` | Hub admin | Plain-language report of the hub evidence view ([#12456](https://github.com/hivecommons/hive/issues/12456)), rendered server-side from the same `EvidenceView` as `/api/hub/evidence` so every figure reconciles with the modal; non-admins get `403`. Same `hours=` / `from=` / `to=` window and `hive=` / `level=` filter parameters. `format=md` (default, `text/markdown`) or `format=html` (standalone page, inline CSS, no scripts or external assets, hive names escaped); any other value → `400`. `download=1` sets `Content-Disposition: attachment; filename="hive-evidence-<hive|fleet>-<from>-<to>.md|html"`, otherwise inline. Sections: Summary (the generated findings), What we measured and why, The numbers, How to read these, What is not reported yet and why, Grade per section, footer link to `review-evidence.md`. `Cache-Control: no-store`. Read-only; never consulted by merge decisions | `pkg/hub/evidence_report.go` |
| `GET` | `/api/hub/version` | Hub handler-specific | Hub Version | `pkg/hub/server.go` |
| `DELETE` | `/api/hub/registry/{id}` | Hub handler-specific | Registry Delete | `pkg/hub/server.go` |
| `POST` | `/api/contribute/register` | Hub handler-specific | Contribute Proxy | `pkg/hub/server.go` |
| `GET` | `/api/contribute/status` | Hub handler-specific | Contribute Status | `pkg/hub/server.go` |
| `GET` | `/api/contribute/ws` | Hub handler-specific | Contribute WSProxy | `pkg/hub/server.go` |
| `POST` | `/api/github/webhook` | Hub handler-specific | GitHub Webhook | `pkg/hub/server.go` |
| `GET` | `/gh-setup` | Hub handler-specific | GitHub App Setup Router | `pkg/hub/server.go` |
| `GET` | `/learn` | Hub handler-specific | Static HTML page | `pkg/hub/server.go` |
| `GET` | `/get-started` | Hub handler-specific | Static HTML page | `pkg/hub/server.go` |
| `GET` | `/api/docs` | Hub handler-specific | Static HTML page | `pkg/hub/server.go` |
| `GET` | `/api/reading-list` | Hub handler-specific | Reading List | `pkg/hub/server.go` |
| `GET` | `/reading` | Hub handler-specific | Static HTML page | `pkg/hub/server.go` |
| `GET` | `/cncf-reference-architecture` | Hub handler-specific | Static HTML page | `pkg/hub/server.go` |
| `GET` | `/cncf-reference-architecture/console` | Hub handler-specific | Static HTML page | `pkg/hub/server.go` |
| `GET` | `/cncf-reference-architecture/bluefin` | Hub handler-specific | Static HTML page | `pkg/hub/server.go` |
| `GET` | `/{$}` | Hub handler-specific | Static HTML page | `pkg/hub/server.go` |
| `GET` | `/og-card.png` | Hub handler-specific | OGCard | `pkg/hub/server.go` |
| `GET` | `/healthz` | Public | Hub liveness probe ([#26022](https://github.com/hivecommons/hive/issues/26022)): static — answers 200 `{"status":"ok"}` whenever the hub's HTTP server answers, and deliberately checks nothing, because a restart is the only remedy liveness has and none of the hub's failure modes is fixed by one. Unauthenticated like the spoke's public probe paths; the `hive-hub` Deployment's livenessProbe points here | `pkg/hub/probes.go` |
| `GET` | `/readyz` | Public | Hub readiness probe ([#26022](https://github.com/hivecommons/hive/issues/26022)): 200 with `{status, customer_store, registry_save_ok_at}` when the hub can do its job, 503 `{"status":"not_ready","reasons":[…]}` when it cannot — the colony customer store must be open (not json fallback mode), the registry save loop alive (it stamps a tick every 30 s) and its most recent save attempt successful, and the process not shutting down. The `hive-hub` Deployment's readinessProbe points here; see [Hub deployment](hub-deployment.md#health-and-readiness-endpoints) | `pkg/hub/probes.go` |
| `GET` | `/` | Public | Static asset fallback (`http.FileServerFS` over the embedded `static/` tree) for any path no other route claims | `pkg/hub/server.go` |

## Route details

Longer descriptions of the routes above, one sentence per line so branches that edit different sentences merge cleanly.

### GET /api/version

Build/version metadata; includes `upgradeMarker` (`target`, `current`, `attempts`, `maxAttempts`, `failed`, `requestedAt`, `lastError`) while a self-upgrade is in flight or has failed ([#6765](https://github.com/hivecommons/hive/issues/6765)),
the hub-delivered `upgradePolicy` (`hub_managed`, `spoke_managed`, `schedule`, `schedule_hour`, `schedule_timezone`, `schedule_weekday`, `paused`, `branch`,
`channel`, `target_sha`, `target_resolved`, `armed_target`, `channel_digest_verdict`, `channel_digest_reason`, and `next_update_at` — the hub's RFC3339 ETA for the next promotion into the `stable` channel,
omitted when unknown ([#10256](https://github.com/hivecommons/hive/issues/10256)), and `cooldown_seconds` / `next_eligible_at` — the per-hive minimum interval between automatic upgrades and when the hive may next auto-upgrade (RFC3339, present only while inside that minimum; an instant hive's cooldown or an interval hive's own minimum, [#28744](https://github.com/hivecommons/hive/issues/28744))) when available, and an `autoUpdate` object (`enabled`, `state` — one of `disabled`/`up_to_date`/`behind`/`retrying`/`failed`/`unknown` — `healthy`,
`period`, `targetBranch`, `targetCommit`, `currentCommit`, `commitsBehind`, `lastAttemptAt`, `lastError`, `detail`, and `nextUpdateAt` — the hub's RFC3339 ETA for the next update,
omitted when unknown, disabled or paused ([#10257](https://github.com/hivecommons/hive/issues/10257))) that never reports a failed or unknown update as healthy ([#6962](https://github.com/hivecommons/hive/issues/6962),
[#6963](https://github.com/hivecommons/hive/issues/6963));
also `hub_build` (the hub's short SHA) and, once a stdio `hive-admin-mcp` client has called `/api/version`, `/api/status` or `/api/status/summary` with its `hive-admin-mcp/<version>+<short>` User-Agent, `last_seen_stdio_build` and `last_seen_stdio_at` (RFC3339) so the dashboard can flag build skew ([#12318](https://github.com/hivecommons/hive/issues/12318))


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
the `config_drift` check (`status` warn, or unknown when the persisted config could not be read) also reports only the aggregate — how many live settings diverge from the persisted layers a restart would boot from ([#29523](https://github.com/hivecommons/hive/issues/29523)) — while the per-field `config_drift:<field>` rows naming both values and the winning layer ride the authenticated status payload's health summary instead.


### GET /api/status

Dashboard aggregate status; `labelPresets[]` (`{key,label,description,labels[],states[]}`) lists the built-in label-filter presets for the Projects cards, led by `needs-human` whose `labels[]` are the effective hard-suppress labels plus `needs-signal`, the hold labels, `stage/071-needs-author` and the reporter-trust awaiting label (#12172);
`deepHealth.checks` includes `review_verdict_grants` while `review.external_verdicts` is enabled with no reviewer-role grant at all, or with any reviewer-role grant that leaves managed repositories uncovered even when another grant covers them; the detail names all-managed repositories when no reviewer-role grant exists, otherwise the drifting grants with their uncovered repositories, and the `@managed` fix;
accepts `?fields=a,b` for top-level selection and `?omit=repos` to drop heavy sections, and honors `Accept-Encoding: gzip`; `agents[]` includes busy-pane visibility fields (`kicksUndeliverable`, `busySince`, `lastTranscriptActivity`, `condition`, `conditionMessage`) when a Working pane cannot accept kicks;
`sla` (fleet) and `repos[].sla` (per repo) carry the Delivery SLA block derived from the lifecycle timeline with no extra GitHub calls: `windows.{7d,30d}.{open_to_triage,triage_to_start,start_to_pr,pr_to_merge,open_to_merge}` as `{p50_h,p95_h,n}` (hours,
nearest-rank), `history[]` of up to 30 daily buckets `{day,start_to_pr_p50,pr_to_merge_p50,open_to_merge_p50,n_started,n_pr,n_merged}` persisted under `/data/sla-history.json`,
`stale_in_progress[]` (`{number,repo,started_at,age_h,agent}` — issues carrying `hive/in-progress` longer than the agent claim TTL with no linked PR), `stale_count`,
`merged_7d`, `claim_ttl_s` and, on the fleet block, the effective `targets` (`start_to_pr_h`, `pr_to_merge_h`, `open_to_merge_h`);
`repos[].roleCoverage[]` (`{role,covered,setting}`) says for each running agent role (enabled, not paused) whether it covers the repository, and `setting` names why when it does not: `paused` (the repository is paused) or `scope` (the role's own repo scope leaves it out); `repos[].coverageHeld[]` lists the settings that hold back writes without removing coverage (`open_prs:off`, `open_prs:workflow_only`, `auto_merge:off`); `repos[].lastProducerVisit` (RFC3339, the last producer visit a producer-class role's turn report recorded for the repository, absent when none is), `repos[].producerRotationSeconds` (the expected rotation window in seconds — a producer role's cadence interval times the repositories it covers, the widest window of the producer roles covering the repository — absent when no running producer role with an interval cadence covers it) and `repos[].producerRotationOverdue` (true once no producer has visited the repository within that window, one extra rotation of grace included, or it was never visited while the hive's producers visit other repositories; a paused repository and a hive whose producers report no visits at all are never flagged); each field is absent when empty ([#28769](https://github.com/hivecommons/hive/issues/28769));
`staleSince` and `repos[].countsStale` / `countsStaleSince` mark totals served from last-good figures — the previous enumeration (#13382) or the ForgeState cache's last-good counts (#13376);
every your-turn issue and PR row carries the critical path (#13646): `waits_on[]` (`{kind,ref}`, kind one of `pr`, `issue`, `external`, `base-check` (ref = the check red on the base branch), `approval`, `merge`;
ref `#N` in the same repository or `owner/repo#N`), `unblocks` (transitive count of your-turn items waiting on it, cycle-guarded), `may_conflict_with[]` (PR numbers of the same repository sharing a closing issue or a known changed file;
never an edge), `action` (`merge`, `release-hold`, `rebase`, `rerun` or `approve`), `action_ref`, `root_cause` and `blocker` (the root cause it collapses under);
`repos[].yourTurn` has `issues`, `prs` (your turn, `CLOSE` excluded), `root_issues`, `root_prs`, `root_cause_count`, `order[]` (`{kind,repo,number}` by unblocks then age), `groups[]` (`{blocker,blocker_title,dependents[]}`) and `main_red` (`{check,since,fix,fix_your_turn}`);
the top-level `yourTurn` sums the counts; `api_budget_pacing` `{enabled, active, factor, effective_interval_s, burn_per_min, reason}` is the API budget pacing state (`governor.api_budget_pacing`), and `evalIntervalS` is the loop interval after pacing;
`clankerAgents[]` are the live Clanker role instances and `clankerTaskAgents[]` the live task-driven sessions (connections with no role), the same rows `GET /api/clankers/roster` serves as `agents` and `task_agents`, also carried by the fast agent-status frame;
`laneHealth[]` ([#29294](https://github.com/hivecommons/hive/issues/29294), widened in [#29386](https://github.com/hivecommons/hive/issues/29386)) is the per-lane health verdict, one row per configured, enabled agent lane sorted by lane: `{lane, state, reason, since, failover, parity, nativeInFlight, standbyInFlight, detail}` — `state` is `healthy` or `degraded` (the lane's unavailability guards, the inference budget latch, provider headroom below the autoscale floor, or its native fleet down, fired for two consecutive published status cycles; two clean cycles recover it), `reason` names the guard (`provider-budget` or `provider-headroom`, the autoscale controller's vocabulary, or `agents-down` for the fleet) and is absent while healthy, `since` (RFC3339) is when the lane entered its state, `failover` is true when a degraded lane's `standby` block is enabled and opted into `failover_on_degraded`, so its queued work is offered to standby contributors, `parity` is true when a healthy lane's `standby` block is enabled and opted into `parity`, so its queued work is shared with standby contributors load-balanced against the native side, `nativeInFlight` / `standbyInFlight` are the lane's native/clanker split (native agents mid-turn, replicas included, vs standby tasks held), and `detail` is the sentence the Governor board's lane-health tile renders; the array is absent when the hive has no configured agents.


### GET /api/clankers/roster

The live Clanker roster behind the sidebar's **All agents** rows: `{ok, generated_at, count, mismatches, task_count, task_agents:[…], groups:[{role, login, count}], agents:[...]}`.
Built at request time from the websocket hub's connections and dispatched tasks (relay rows), the presence table (external rows) and the lane claim ledger, which decides what an external instance holds; it reads no status snapshot, waits on no status lock, builds no tracker and calls no forge, so it stays fast while `/api/status` is slow.
Work the hive's own ledgers know and no connection or heartbeat shows is a row too: an open scheduled turn (one item, `kind` `turn`, `source` `turn`, no number, and as `repo` the repository the turn focuses on when its worker names one) and a lane claim whose worker sends no heartbeat.
Each row carries `state` (`working`, `producing`, `remediating`, `reviewing`, `delivering`, `claiming`, `idle`, `connecting`), `lastSeen`, and per item `since`, `url`, `headSha`, `source` (`dispatch`, `ledger`, `presence`, `turn`) and, for an external row, `claimState` (`live` / `none`), `claimedAt`, `claimExpiresAt`, `claimHolder`.
When a heartbeat and the ledger disagree the ledger's item is shown and the row's `mismatch` says how.
`count` and `groups` are counted from `agents`.
`task_agents` lists the live task-driven sessions: relay connections that declared no role, are signed in and have a current heartbeat.
Its rows have the shape of an `agents` row with an empty `role`, plus `cliBackend` and `relayVersion` when the relay reported them; `task_count` is counted from `task_agents`, and neither is included in `count` or `groups`.
Both lists are read in one pass over the hub's connections, so a connection is never in both.
The pool's `by_role["task-driven"]` counts every connection with no role, including one whose heartbeat has stopped or that never signed in, so it can be larger than `task_count`.
The status payload's `clankerAgents` carries the same rows as `agents`, and its `clankerTaskAgents` the same rows as `task_agents`.
`Cache-Control: no-store`


### PUT /api/config/auto-merge

Auto-Merge Config Set; `human_merge_pin_only` replaces the whole pin-only map (`{}` clears it), and an invalid entry is a 400 with nothing changed; `human_merge_owner_approval` replaces the list of repositories where a trusted merger's approval of the head releases the human-merge-path `needs-owner-merge` label (`[]` clears it;
a repository outside `project.repos` is a 400 with nothing changed); `contributor_lane.workflow_fence_scope_repos` (`{owner/repo: "all", "human_merge_paths" or null}`) sets or clears single repositories' own workflow fence scope (`project.repo_policies[].workflow_fence_scope`) and leaves repositories it does not name, and the hive-wide scope, unchanged;
a repository outside `project.repos` or another value is a 400 with nothing changed, and a change is audited per repository; `train_pull_request` (`enabled`,
`repos`, `bases`, `batch_size`, `max_builds`, `proof_ttl`, `check_every`, `member_wait`, `partner_wait`, `only_when_faster`, `single_merge_time`, `min_saving`) sets the train pull request, a key left out stays unchanged, and an out-of-range value,
a repository outside `project.repos` or a base the native merge queue serves is a 400 with nothing changed


### GET /api/config/decisions/delegate

"Let hive decide" settings (`decisions.delegate`) with defaults resolved: `enabled` (unset = on), `enabled_set`, `repos` (`{owner/repo: {enabled}}`), `llm` (`{enabled, model, model_masked}`;
unset = off), `llm_reviewer_ready`, `llm_reviewer_path` (`http`, `claude-cli` or `none`, picked by `governor.reviewer_backend`), `llm_reviewer_reason` (why the decider turn cannot run;
empty when ready) and `llm_model_effective` (the decider turn's model; empty on `claude-cli` means the CLI's default; the endpoint and its key are never returned), `effect_timeout`, `effect_timeout_effective`, `preview_budget_effective` (how long the *Let hive decide* preview waits for the forge;
past it a click on an item the board lists is answered from the board, and "still reading" remains only for items the board cannot preview; `decisions.delegate.preview_budget`, default 3s), `project_repos`.
A stored `llm.model` that looks like a key is masked


### GET /api/config/code-scanning

Code scanning sweep settings (`code_scanning`, [code-scanning.md](code-scanning.md)): the block as set (`enabled`, `interval`, `min_severity`, `include_tools`,
`exclude_rules`, `max_new_issues_per_run`) and resolved (`interval_effective`, `interval_default`, `min_severity_effective`, `min_severity_default`, `severities`,
`exclude_rules_default` (the built-in list), `exclude_rules_effective`, `max_new_issues_per_run_effective`, `max_new_issues_per_run_default`), `repos` (`{repo: {enabled, min_severity, include_tools, exclude_rules, max_new_issues_per_run}}`,
keyed as in `hive.yaml`), `org`, and `project_repos[]`: for each `project.repos` entry `repo`, `enabled` (whether the sweep runs there), `enabled_from` (`repo` or `default`) and `alerts_access` with `alerts_access_detail` and `checked_at`.
`alerts_access` is what the last sweep pass recorded, never a new GitHub call: `readable`, `missing_permission`, `not_enabled`, `error`, `not_checked` (on, but no pass has reached it) or `off`


### GET /api/review/queue

PR review queue: every open PR (agent and contributor, actionable and held) ranked by triage class, confidence band, CI state and age, with per-PR `reasons`;
unreviewed items carry `pending_since` and `redispatch_count` from the review dispatch state plus `pending_expired: true` when the retained row is no longer live under `review.pending_ttl`, exhaustion rules or assigned-agent runtime state; an expired or blocked row uses a reason such as `review dispatch pending entry expired; awaiting redispatch` instead of claiming an in-flight review, while `pending_since` remains as ledger history; a reviewed item whose current head still owes perspectives (every perspective that reported approved, the set is short) carries `review_incomplete: true`, which `reviewed` alone cannot show because one recorded perspective sets it;
each entry carries `stage` `{stage, reason, entered_at, last_activity_at, quiet_for, stalled, waiting_on_hive, past_dwell, history[]}` from the stage-label store (`stalled`/`past_dwell` follow `governor.labels.stage.dwell` and `stalled.require_quiet`;
`history[]` is `{from, to, at, reason, regressed}`, newest last, capped at 8) and the top-level `hive_held` counts PRs past their stage dwell while waiting on the hive (`waiting_on_hive` and `past_dwell` both true);
each entry also carries the per-head review timing fields `review_requested_at` (earliest perspective dispatch for the current head), `perspectives[]` `{name, started_at, done_at}` (per-perspective dispatch and collection times;
`done_at` absent while in flight, recent runs kept 24h) and `throttled_intervals[]` `{reason, start, end}` (intervals review was withheld for provider headroom;
`end` absent while the hold is on), all absent when the dispatch state knows nothing for the head; each entry's head is the freshest the hive knows ([#25983](https://github.com/hivecommons/hive/issues/25983)): a PR the stage engine re-headed from a push it recorded after the enumeration snapshot serves that head (its CI reads pending and a line in `reasons` says so),
so a verdict for an older head never settles it, and `snapshot_at` (per entry and top level) with `head_known_at` (when the hive last confirmed the head: the snapshot's time,
or the time of the push the stage engine booked for a re-headed row) say how old the row's evidence is;
paged with `limit` (1-200, default 50) and `offset`


### GET /api/drill/funnel

Native-outage verification drill funnel ([#29504](https://github.com/hivecommons/hive/issues/29504)): the five numbers the 2027-01-01 outage audit measured, over one caller-chosen window, so a drill's baseline read and drill-end read are a diff of the same shape.
Query `window` (a Go duration, default `1h`, the drill's own length; `400` outside 1m–24h or not a duration).
`spans` carries the latency half as `{p50_h, p95_h, n}` per span: `claim_lag` (kicked → claim, the `kick_to_start` SLA span), `start_to_pr` (claim → PR) and `pr_to_merge` (PR → merge), derived from the lifecycle timeline exactly as `/api/status`'s SLA windows derive theirs, so a drill figure and a board figure cannot disagree.
A span's sample count `n` is the journeys that closed it inside the window; a small `n` makes the p50 noise, and the [drill runbook](native-outage-drill.md) says to widen the window rather than read tea leaves.
`review_queue` is the depth gauge (`total`, `high`, `normal`, `low`, the same split the queue's own history records), omitted when the review state is unreadable.
`needs_decision_parks` counts the stage tracker's `waiting_on_human` rows of kind `needs-decision`, omitted while the tracker has no payload yet.
No GitHub call is made; the readout never becomes a synchronous stage-tracker build (it reads the memoised payload).
Fresh PR→merge conversion is deliberately not restated here — `/api/pr-throughput` over the same window already computes `merge_ratio` and the median time to merge against the audit log, and the runbook reads both endpoints.


### GET /api/search

Portfolio search over this spoke's local index (no hub fan-out).
Query `q` (full text), `kind` and `repo` (`owner/name`; both repeatable or comma-separated), `from` (inclusive) and `to` (exclusive; a `YYYY-MM-DD` date covers that day) as RFC 3339 or `YYYY-MM-DD`, and `limit` (1–100, default 20);
`probe=1` runs no query and is not audited, answering `204` when the index is ready and `200` `{"available":false}` when `search.enabled` is off (the quiet answer the dashboard's per-load availability check reads;
queries themselves still `404`).
Returns `total`, highlighted `hits` (snippet plus byte `spans`) and `facets` by `kind`, `repo`, `verdict` and `sentinel.rule`; `coverage` names repos whose index could not be read.
Hit text passes through ioscan, so injected text appears only as a visible redaction marker (`redacted: true`).
The query string, actor and role are audited as `search_query`; result bodies are not.
`404` unless `search.enabled`; `400` for bad parameters and for the reserved `semantic=true`; `503` while the index is not yet available


### GET /api/evidence/summary

Read-only aggregate over `/data/evidence` bundles (schema v1) plus reviewer accuracy.
Query `hours` (default 24, capped like `/api/pr-throughput`; `0` = all time) or a custom `from`/`to` range (RFC3339 or `YYYY-MM-DD`, date-only `to` inclusive, `to` defaults to now; `400` when `to` precedes `from`, the span exceeds 3 × 366 days, or `to` is given without `from`; the response echoes `from`/`to`), `repo` (`owner/name`) and `author_kind=human\|agent\|bot`; `400` for a bad value.
A PR falls in the window by its open time (earliest bundle `created_at` or `merge.opened_at`), never by when a bundle was written; all bundles of a PR are folded so the newest supplies verdicts and the merge / `reverted_by` / backfilled close come from whichever record knows them.
Returns `available_windows` (`{"24","168","720","all"}` → PR count under the same filters), `outcomes_by_author_kind` (merged/closed/open; `closed` comes from backfilled records,
`reverted_14d` is null until bundles record it), `reviewer_calibration` buckets per perspective, `reviewer_accuracy_by_model` split by author kind (blocks split into `enforced_blocks` / `advisory_blocks` by `policy.require_approval`;
advisory blocks that preceded a merge are `dissent_before_merge`, not false blocks), `sentinel_hits_per_week`, `shadow_gate` (`n`, `would_have_held`, `would_have_blocked`,
and per gate `review_gate` / `intent` the evaluated `n` with `held` / `passed` outcomes `{n, merged, closed, open, reverted}`, plus `review_gate_by_lane` `{merge_eligible, self_merge}`),
`write_counters` (per intent tier `{attempted, blocked, blocked_by_reason}` from the proxy write counter file;
omitted when absent or unreadable), `write_activity` (blocked ÷ every agent write in the window: `total_writes`, `blocked`, `direct` `{recorded, since, partial_coverage, attempted, blocked, by_tier, blocked_by_reason}` from the proxy's weekly counter buckets under `/data/hive-metrics/write-counters.json`,
`mediated` `{n, refused, by_action}` from the audit log), `claim_vs_verdict` (per ISO week of agent-authored PRs: `n`, `claimed`, `ci_captured`, `ci_not_green`,
`verdict_not_approve`, `both`;
records with empty CI are excluded from the CI column and disclosed under `missing.records_empty_ci`), `ci_recovery` (`policy` `{self_authored_automerge, required_checks}`,
`n`, `at_claim` `{green, red, pending, none}`, `red` `{n, recovered_merged, green_open, abandoned, pending, outcome_unknown, enriched, not_enriched, median_pushes_to_green, median_hours_to_green, same_head_recovered}`,
`gate` `{merged_n, with_checks, green, green_from_bundles, non_required_red, required_unknown, breaches, breach_prs[], suspected, suspected_prs[], pending, unknown, green_to_merge_n, median_green_to_merge_hours}` over every merged PR by GitHub-confirmed state of the *required* checks on the merged head,
as the merge gate judges (`breach_prs[]` carry `red`, `merged_by`;
a red non-required check is disclosed, not a breach; a red review-time snapshot, a required check with no run, or a red read without a resolvable required set is only suspected),
and `convergence` `{n, passes {"1","2","3","4+","never"}, settled, in_flight, unknown, median_passes, from_github, from_bundles, by_week[]}` over agent PRs by CI passes to first green,
from the durable `/data/hive-metrics/ci-recovery.json` GitHub check-run trail rollup), `work_balance` (per ISO week: `n`, `opened` by actor kind `{human, agent, bot}`,
`closed`, `prs_opened`, `prs_merged`, `prs_closed`, `queue_issues`, `queue_prs`, `issue_source` `github|audit`, `throttled`) with `work_balance_sources` (`issues_github_since`,
`issues_fetched_at`, `issues_known`, `audit_only_weeks`, `issue_series_weeks`, `queue_samples`, `queue_retention_days`;
issues from the durable GitHub rollup `/data/hive-metrics/issue-activity.json` for weeks at or after `issues_github_since` and, for earlier weeks, from the backfilled issue series `<evidence-root>/<owner>/<repo>/issues/<YYYY-Www>.json` written by the issue backfill ([#12527](https://github.com/hivecommons/hive/pull/12527)) when its coverage spans the requested portion of the week (`issue_series_weeks` counts the repo-weeks it supplied),
else the audit log (`audit_only_weeks`), PRs from folded bundles, queue depth from governor snapshots;
`missing.issues_human_opens_unobserved` is true while no GitHub rollup exists unless the issue series covers every row, and whenever any row fell back to the audit log,
`missing.throttle_windows_unavailable` discloses that no governor throttle windows are reported), `intent_counters` (per intent tier `{attempted, blocked}` from `/data/hive-metrics/intent-counters.json` — evaluations and the subset the intent gate would have blocked with enforcement on,
[#12362](https://github.com/hivecommons/hive/issues/12362);
omitted when absent or unreadable), `complexity_by_repo` (per managed repo the newest 12 monthly complexity snapshots, oldest first, each `{month, ref, captured_at, files, functions, mean_cyclomatic, median_cyclomatic, p90_cyclomatic, max_cyclomatic, functions_over_threshold, threshold, static_warnings, static_warnings_by_tool}`;
omitted when no repo has a snapshot), the `/api/reviewer/accuracy` summary, and `n` plus `missing` counts (unknown-model verdicts, empty CI, unreadable records).
Never consulted by merge decisions.


### GET /api/work-flow

Throughput's "Where the work went" chart: the issues opened in a window, sorted by source, by outcome and by the last stage reached.
Query `hours` (one of `dashboard.work_flow.windows_h`, default its first) or `from` and `to` (RFC3339 or `YYYY-MM-DD`, at most 180 days; issues opened at or after `from` and before `to`, and a date-only `to` takes that whole UTC day), `repo` (`owner/name`, repeatable, default all), `person` (`person:<login>`, `role:<agent role>`, `hive` or `end-users`;
repeatable, at most 20) with `as` (`filed`, `worked`, `merged`; repeatable, default all three), `rfc` (`owner/name#number`: only its sub-issues, directly or through other issues) and `compare=1` (adds the period before, read at the same age).
`people_options` and `rfc_options` list the choices with their counts.
`total`, the sum of `sources[].count` and the sum of `outcomes[].count` are always equal.
`from`, `to`, `as_of` and `complete` say what the hive's issue record really covers; `notes` lists its other limits.
Reads the hive's own records and makes no GitHub request.


### GET /api/flow-charts

The flow charts below "Where the work went" in Throughput, in one answer.
Query `hours`, `from`, `to` and `repo` as for `/api/work-flow`.
Each of `charts[]` has `columns`, `nodes` (a band: `id`, `column`, `label`, `tone`, `definition`) and `paths` (`nodes`, left to right, and a `value`); the size of a band is the sum of its paths.
`coverage[]` says for how much of the total something is known, `source` which records the chart is drawn from, and `notes` what they lack.
The first chart, `models`, is who and which model wrote each pull request, whether it needed rework, and what became of it; `stage-time` is the hours spent at each stage, `returns` each time a pull request came back, `exits` how work ended without a merge, and `people` when a person had to step in.
Charts of other tools follow, with `fixed` set because the query does not change them (see [Flow chart format](flow-chart-format.md)).
Reads the hive's own records and the last answer of each tool, and makes no GitHub request.


### GET /api/repos/{owner}/{repo}/items/{number}

Per-item detail for the activity monitor's decision badge: `{repo, number, stage, stage_slug, operator_actions[], operator_action_count, last_operator_action}`.
`operator_actions[]` is the server-side ledger of every row action submitted from the dashboard (hold/release, decision, decide-delegated, send-to-human, accept-triage — recorded by `recordOperatorAction` around those routes) as `{action, actor, at, note, target, outcome: pending|applied|no-op|failed, detail, head_sha, stage, job_id}` (`job_id` is the let-hive-decide job a record is for);
`last_operator_action` adds the derived `state` (`waiting|addressed|stuck|pending|failed|executing`), `stuck_after_seconds` and `followed[]` (the stage hops after the action).
For an applied `release-queue` the state is read from the fix queue and the release's own record instead of the clock (hivecommons/hive#26254): `waiting` while it is queued,
`executing` while a relay works it, `stuck` at once when the relay's run ended without a commit, without a report, or with a push GitHub could not confirm,
`addressed` when a commit landed or the queue dropped the item because its reason cleared;
`progress` says which in words, `progress_at` is when that happened and `human` is what to press.
The same `last_operator_action` / `operator_action_count` ride every stage-tracker row and linked PR.
Persisted in `/data/operator-actions.json`; `HIVE_OPERATOR_ACTION_STUCK_AFTER` (default `30m`) sets the stuck window.


### POST /api/repos/{owner}/{repo}/items/{number}/decision

Record an operator decision from the activity monitor's row menu / selection bar.
The body is read strictly: a field the endpoint does not know (`dry_run`, say; there is no rehearsal mode) is `400` naming the field, with nothing done.
Body `{"decision": "approve"|"direction"|"close-superseded"|"close-wontfix", "comment": "…", "type": "issue"|"pr", "head": "<displayed head SHA>", "bulk": "<one press of the Flow panel's Approve button>", "superseded_by": "#458"}`.
On an issue parked at 045, `approve`/`direction` act exactly as a maintainer's `/hive approve` / `/hive decision <text>` comment would (labels, `approved-direction`, stage-engine Unparked fact, reply comment naming the operator).
A `direction` on an open issue that is **not** parked is recorded as well (`status: "direction-recorded"`): `approved-direction` is applied and one reply records the text, no parking label comes off, and the issue is offered to an agent with that direction until a pull request opened after it covers the issue ([#25980](https://github.com/hivecommons/hive/issues/25980));
a direction the hive will not act on (the issue is closed, or carries a hold label) answers 200 with `status: "refused"` and the reason in `result.outcome`;
an `approve` on an issue that is not parked is recorded the same way as a direction ("go with the recommendation", `status: "direction-recorded"`) whenever the board's row for the issue carries the needs-decision marker,
and still answers 409 on an issue no row asks about — unless the row's pending question is whether to close an issue the hive verified as done (the issue still carries `hive/verify-close`,
`hive/already-done`, `hive/covered-by-pr` or `hive/likely-done`, read live from GitHub, so a stale row whose label is already gone keeps the ordinary path): there `approve` is the yes to that question and closes the issue as completed,
exactly as `close-issue` does.
On a PR parked at 085 (`type: "pr"`), `approve` posts the `/lgtm` and `/approve` commands as two comments attributed to the operator, records the approval against the head as the human answer to a `requires_human` / decision-requested verdict (the lanes and the stage engine honour it like a trusted merger's Approve review),
lifts `needs-human`, clears the sentinel label and acknowledges the bundle's sentinel findings for that head, re-derives the stage and drops the tracker cache — the response adds `released` (`approval-recorded`,
`needs-human`, `sentinel-label`, `sentinel-acknowledged`) and `stage`;
the merge gate decides from there (no review as the operator, no merge) — and `direction` records the text as a human change request against the head — the `/hive decision` fix lane — on a hive-authored PR,
and on a clanker's PR (stamped `author/clanker`, or unstamped and opened by a login that runs a registered relay whose contributor profile has proved it owns that login),
where it is sent back to the author's own hive ([#28341](https://github.com/hivecommons/hive/issues/28341));
409 otherwise.
`approve` given with `head` pins the approval to that revision: a pull request whose head is no longer the one the row showed is refused `409`, writing nothing.
`bulk` ([#28692](https://github.com/hivecommons/hive/issues/28692)) names one press of the Flow panel's [Approve button](flow-panel.md#your-turn), which covers several items at once: it takes pull requests only, each with its `head` (`400` otherwise), and — because the page selects the rows — the server asks the board again, so every item must still be one the adjudicator recommends approving, at the revision it judged (`409` otherwise, writing nothing).
The close variants post a comment naming the operator (and the superseding PR when `superseded_by` is given) and close the item as not planned.
Never merges.
Every decision writes an audit-log entry (`repo_item_decision_*`).


### POST / GET /api/repos/{owner}/{repo}/items/{number}/decide-delegated

*Let hive decide*: enqueue a delegated-decision job in which the hive decides the parked item itself as the owner's delegate under `pkg/delegatedecision.PolicyText` and records it as a human decision (`/hive decision` comment with the `<!-- hive:delegated-decision … -->` marker, park labels off, `triage/accepted`, queue approval on a PR head).
On an early-stage issue nobody is moving (Open, Actionable or Claimed, and its next step is not being taken), the same job answers that instead (`pkg/dashboard/api_repo_item_decide_next_step.go`): the hive moves the issue — lifts `blocked` once everything the issue names is done,
releases a worker's stale claim, closes work it had already verified done, accepts a proposal that says what done means — or posts one sentence saying what the owner must do (`owner-must-choose-*` rule,
one comment, nothing else changed);
an issue that asks to grant, change or expose a credential or a security control is never moved; one that only mentions them is.
Body `{"type": "issue"|"pr", "reason", "caption", "sentinel_reason", "chosen"}` — a non-empty `chosen` (the preview dialog's button label) records the person's confirmation of the previewed decision,
so a close a person's own pull request otherwise only gets as a recommendation (its issue already fixed by a merged pull request) is carried out when the dialog had previewed that close (`… · previewed close-superseded`).
It covers that one item: a decision on an issue that fans out to its pull requests (`prs`) does not pass it on.
`POST` answers 202 with the job (`{id, status: "running"|"done"|"failed", decision: {verdict, rule, text, rationale, actions, keeps_park}, notes, error}`); `done` means the job ended, not that something was written: a pull request whose CI or review is unfinished ends `done` with `result.action: "no-effect"` and rule `mid-flight`.
A job that fails after the 202, or whose approval was recorded in the hive but not fully written to GitHub, also leaves one comment on the item with the reason (`<!-- hive:delegate-not-landed … -->`);
409 with the running job while one is in flight; `GET` reads it, from memory while this process holds the job and otherwise from the operator-action ledger (`from_ledger: true`;
status, requester, start, verdict and rule, with the outcome's words in `notes` or `error`), so the last result outlives the 30-minute in-memory eviction and a restart.
A job still running when the hive restarts is never resumed: the next process marks its ledger record `failed` (*interrupted by a hive restart before it finished, and not resumed …*) with a `repo_item_decision_delegated_failed` audit entry, and the operator asks again.
Rails: never merges, refuses items wearing `hold`, never grants secrets/permissions (`needs-owner` + `hold` instead), recommends only on hive policy/governance questions (keeps 085).
Audited as `repo_item_decision_delegated[_failed]`; a `security-read-only-scopes` release adds `repo_item_decision_delegated_read_only_scopes` with the exact permission lines.
See [dashboard-sections.md](dashboard-sections.md#let-hive-decide).


### POST /api/repos/{owner}/{repo}/items/{number}/accept-triage

Accept triage on an issue from the activity monitor's row menu — what a maintainer accepting triage on GitHub does by hand: adds the reporter-trust triage label (`triage/accepted`, or the first of `issue_filter.reporter_trust.untrusted_require_labels`;
the label is created in the repo if missing) and removes the awaiting label (`needs-triage` / `reporter_trust.awaiting_label`) and a Hive-written `stage/015-triage-needed`.
Empty body.
Returns `{ok, repo, number, acceptLabel, added, removed, alreadyAccepted, minStatusSeq}`; an issue already carrying the accept label with nothing left to remove is a no-op (`alreadyAccepted: true`, no write, no audit). 404 for a pull request or an unknown item.
The status snapshot's labels are patched so the next reconcile reads 010 Actionable before the engine's own 015 → 010 derivation.
Every write is audited as `repo_item_accept_triage` under the dashboard user.


### GET /api/cost

Cost; `merged_prs` / `closed_issues` come from the webhook-incremented ForgeState counters reconciled hourly against search, with `count_stale`, `count_stale_since` and `count_source` (`forgestate` / `search`) when last-good counts are being served (#13376),
`count_partial` when only some configured repos have an attributed baseline yet, and `count_error` naming why the latest attributed refresh failed or was partial (the reconcile asks GitHub about a budgeted slice of repos per pass so a many-repo hive stays inside search's rate limit);
`daily_rollup` lists per-UTC-day estimated spend (`day`, `cost_usd`, `input_tokens`, `output_tokens`, `samples`) kept for ~2 years so the Cost chart can reach past the 30-day snapshot ring;
`recording` reports `agent_models`, `unrecorded_models`, `recent_models`, `last_priced_growth_at`, `last_agent_model_growth_at`, `stale_after_ms` and `stale` so the card can flag stale live usage recording (#13485)


### GET /api/contribute/role-work

Items the named role's work lane offers, each with its claim state: the review queue for `reviewer` (only the heads a reviewer can still claim: a head with a settled aggregate verdict for its current head is withheld with reason `review_settled`,
as is one whose configured perspectives all have a verdict on file before the aggregate is collected, while an unreviewed head or one whose aggregate is still being collected is offered;
the queue applies the webhook re-reads made since the last evaluation cycle, so a pull request that was opened, pushed to or marked ready is offered without waiting for the next full listing ([#28079](https://github.com/hivecommons/hive/issues/28079))),
open PRs with failing or unstable checks for `ci-maintainer` (the hive's own held PRs included; a held PR a person opened and a forward-merge sync branch are left off, [#29094](https://github.com/hivecommons/hive/issues/29094)) (`ci_queue`, carrying repo, number, head SHA, failing check names, run ids,
a checks log link, author, labels, stage, `held`, and the hive fixer's queue position when it has queued its own fix;
a red the hive triaged as unrepairable or already holds a pending fix on, a held person's PR and a forward-merge sync head are left off the lane; the page carries `snapshot_stale` and the snapshot timestamps when it was built from a last-good or restored snapshot), and lane-filtered actionable issues for an issue role.
An issue role's lane also carries the board's stage-070 fixing PRs (`fix_review`/`fix_conflict`/`fix_ci`; the hive's own PRs are excluded — the rework path carries those,
`contribute.hive_authored_rework`), which add `fix_reason`, `failing_reason`, `review_summary`, `failing_checks`, `conflicting`, `from_fork`, `branch_writable` and `priority_label` and whose withheld rows use the separate `fixing_*` vocabulary rather than the issue ladder's codes — except a head a fixer reported nothing to push on or superseded,
which is withheld under the fix queue's own `pr_no_work_needed`/`pr_superseded` until its head moves ([#25979](https://github.com/hivecommons/hive/issues/25979)) — and,
for `scanner` only, claimed-stage issues whose claim lapsed (`stale_claim`), which add `failing_reason` and `priority_label` alone and whose withheld rows keep the issue ladder's codes (an umbrella,
an owner-only issue, a tracker, a cooldown, an operator `#queue-hold` park, a remembered live-gate refusal, an in-flight hold, a person's claim (`human_claim`),
a merged or open covering pull request, issue churn, a dependency block, a workflow label, an owner-grace window or a contribute filter among them — the ladder's step-5 and filter gates,
which the takeover applies on the board row).
On the issue lane `items` is what the dispatcher would hand a connection with no narrower gates of its own; author-owned PRs returned to a contributor at `stage/072` join it as `source: rework_author_owned` (withheld as `owner_working` while the owner's own live clanker has the item,
`in_flight` while a just-pushed head is still in CI/re-review, its lane already holds the rework, or a hold is on it, as `no_progress` once `hub.clanker_lane_no_progress_cap` clanker turns ended on its head without a push (or one released with `reason: not_writable`;
a worker that cannot push the branch states it as the `not_writable` outcome, which withholds the head at once under `pr_no_work_needed` instead), until the head moves;
close-terminal issue rows are also caller-specific: when the caller lacks a server-verified permission to close issues in that repository, the row moves from `items` to `withheld` with reason `close_permission`; `offerable_total` excludes that row while `lane_total`, `actionable_total` and `total` keep their lane-wide counts.
under the simple workflow, while the author's own relay is connected and the head's turns are not spent, a `not_writable` outcome takes the row from the logins that reported it only, moving it to their `withheld` with `filtered: rework_cannot_push` ([#28233](https://github.com/hivecommons/hive/issues/28233)));
Those author-owned rework rows are served by this REST lane and its claim endpoint, and, with `contribute.relay_lane_rework` on (the default), by the websocket task selector too: an idle relay that holds the role is handed a row it may fix as a `fix-pr` task once it has neither a queued fix nor an admissible issue,
under the same one-fixer rule as a lane claim, so a row is never held by a relay and a lane worker at once ([#26249](https://github.com/hivecommons/hive/issues/26249)). withheld items (a claim by another holder,
an open covering PR, a tracker, a cooldown, an operator queue hold, a repository-level refusal) move to `withheld` with `reason`/`filtered`/`short`/`detail`,
the dispatcher's connection-level gates (repo scope, push holds, an active stacking plan's hold) are not counted, and `offerable_total`/`actionable_total`/`lane_total` name the depths,
a pull request an open stack pull request carries at its current head is withheld as `in_flight` whichever source listed it, fixing rows included, and its claim is refused `not_in_lane` ([#28122](https://github.com/hivecommons/hive/issues/28122)) (every board-actionable issue is in `items` or `withheld`;
`actionable_total` leaves out the fix-queue and author-owned rework pull requests `items` also offers, with `human_claim`/`blocked`/`needs_human`/`meta_tracker`/`partially_addressed`/`role_mismatch`/`settled_after_push` among the named reasons).
With `decisions.worker_verdict: evaluate`, a row carries `reason: worker_verdict` and `filtered: excluded` when the workflow verdict gives the issue to nobody or to another worker; a fix-queue pull request row carries the same reason when the verdict gives it to neither the hive's fixer nor its contributor. The display tag is `Not a contributor's`.
`claim_ttl_s` reports the live claim lifetime (`hub.clanker_lane_claim_ttl_s`, default 60s, floor 15s) so a worker renews at a third of it.
A row carries `claimed_by`, `claimed_since` (when the holder took it) and `claim_expires_at` whenever the durable claim ledger holds a record for it: a future expiry is a real holder,
a past expiry a stale record that is takeable and is pruned by the next claim, renew or release of any item, so a worker can tell the two apart without attempting a claim ([#25906](https://github.com/hivecommons/hive/issues/25906)).
An issue lane page is cut from a snapshot of the role's lane that is built at most once every 5 seconds and shared by every caller; `lane_snapshot_at` says when it was built,
`claimed_by`/`claim_expires_at`, `capacity` and the page limit are still read per request, a snapshot up to 30 seconds old is served while its rebuild runs,
and a listing with no snapshot to serve answers 503 with `Retry-After` ([#26060](https://github.com/hivecommons/hive/issues/26060)).
On the `reviewer` lane each offered row also carries `author`, and a head with a review-swarm dispatch still live under `review.pending_ttl` (`pending_since` present and `pending_expired` false on the review queue, with the assigned agent still able to work) is withheld as `in_flight` and refused `not_in_lane` by the claim; an expired retained row or one assigned to a paused, quota-exhausted or login-blocked agent does not withhold it, so `offerable_total` counts only heads a reviewer worker will take ([#25953](https://github.com/hivecommons/hive/issues/25953)).
On the `adjudication_queue` lane (`role=adjudicator`) `items` is the escalated half of the in-pod adjudicator's work — pull requests that are escalated, hive-authored and carry none of `reviewer-passed`, `reviewer-recommend-close` or `reviewer-handoff`, oldest first; its kick also hands it the items that ask a person, which only the `your_turn` source below serves — and `offerable_total` is the adjudication demand count;
the lane is dormant below the level gate and the listing is empty with the reason (see [Run an adjudicator](clanker-hive-agent-roles.md#run-an-adjudicator)).
A worker that names the source `your_turn` in `sources` is also offered the board's rows that ask a person — issues and changes, any author — each with `item_id`, `item_type`, `revision` and `ask`, once per revision and only once its checks and review are done, withheld under `recommended_at_revision`, `checks_running`, `review_running`, `no_answer_at_revision` or `in_pod_adjudicator` (a kick handed the item to the hive's own adjudicator, which holds it for its hold window unless a kick-failover release ended it early — a lane opted into `standby.kick_failover` ends the hold for the delivery that created it once that delivery's turn is classified over);
`wait=<seconds>`, 25 at most, holds an empty listing open until an item starts asking ([#28793](https://github.com/hivecommons/hive/issues/28793), see [Adjudicator recommendations](adjudicator-recommendations.md)).
`limit` defaults to 50 and caps at 200.
A role with no work lane is refused 409 with the reason ([#25060](https://github.com/hivecommons/hive/issues/25060)) The `reviewer` listing reuses the parsed verdict and dispatch files until they change on disk,
as the claim does ([#26188](https://github.com/hivecommons/hive/issues/26188)) On the issue lanes and the `reviewer` lane every row that is a priority item carries `priority: true` and `priority_reasons` (`starred`,
`end_user`, `high_priority`, `unblocks`) and is listed first, each class in its earlier order, with one ordinary row after every `hub.priority_items.ordinary_after` priority rows,
and the page is cut after that ordering.
The one exception that does not follow `hub.priority_items`: an author-owned rework row on offer past `hub.pr_wait_offer_limit` has `offer_past_limit` added to its `priority_reasons` and is listed first even with `hub.priority_items` disabled; the `ci_queue` lane stamps neither field.
The mark never moves a withheld item into `items` ([#26224](https://github.com/hivecommons/hive/issues/26224))


### POST /api/contribute/role-work/claim

Take or renew one lane item for the caller.
The optional `instance` field (1-64 characters of letters, digits, dots, underscores or dashes, anything else 400) names one worker process of the caller's login: the claim holder becomes `login#instance`,
so many workers sharing one login serialize — a second worker's claim of the same item is a 409 `held` naming the holder, never a renewal, while the owning worker's re-claim renews. 409 names the current holder when another worker holds it,
and an item outside the role's lane is refused.
A claim on a stage-070 fixing row is exclusive per pull request across every lane that offers it — the issue lanes and the CI queue alike, since both can hand out the same red 070 PR — so a claim arriving on another lane answers `held` naming the holder too.
A granted claim on an issue the hive took back from an idle draft carries `released_drafts` (their numbers) and `released_drafts_note` (how to start from them) ([#28005](https://github.com/hivecommons/hive/issues/28005)).
On the reviewer lane an item the lane withholds from the caller (a settled head, a head with a swarm review in flight, a PR out of a review stage, a head with a failed gating check, the caller's own PR, a repository outside the caller's verdict grant) is refused `not_in_lane` with `withheld_reason` naming the code its `withheld` row carries.
On an issue lane a claim on an issue is decided by the admission ladder the listing uses, run at claim time, plus up to two live forge reads: an issue the listing would withhold (a person's claim (`human_claim`),
whatever login holds the claim or opened the covering pull request, an open pull request covers it (`open_pr_claim`, `open_pr_linked`, `covering_pr_stalled`),
a tracker, a cooldown, an operator hold, a lease in flight, ...) is refused `not_in_lane` with `withheld_reason` and the `withheld` row, and an issue a relay is working from task selection is refused 409 `held` with `held_by` naming the relay;
the holder's own re-claim is never judged ([#26157](https://github.com/hivecommons/hive/issues/26157)).
The first live read asks whether an open pull request already closes the issue, or a hold or a lost triage label stops it (`open_pr_linked` or `live_gate`; a failed read admits).
The second follows only when the first admits and the hive's claim ledger records an open draft or do-not-merge pull request of the same repository for the issue,
and applies the relay hand-out's unfinished-draft rule: a draft another worker is finishing, an ended hive task's unfinished draft, a contributor fork's draft the hive may still take over,
or a pull request that cannot be read is refused `not_in_lane` with `withheld_reason` `live_gate` (a repository on another forge has no draft to read).
The listing does not apply this rule and the refusal is not remembered, so a relay can still be handed the draft ([#27863](https://github.com/hivecommons/hive/issues/27863)).
A claim on a `stale_claim` row runs the same two reads and answers a plain `not_in_lane`.
A pull request on an issue role's lane whose head the lane has given up on — its clanker turns ended without a push past `hub.clanker_lane_no_progress_cap`, or a worker released it with `reason: not_writable` — is likewise refused `not_in_lane` with `withheld_reason` `no_progress` until the head moves ([#25999](https://github.com/hivecommons/hive/issues/25999)).
A pull request on an issue role's lane whose only known defect is a conflict is read on GitHub before it is handed out, and refused `not_in_lane` with `withheld_reason` `conflict_cleared` when the conflict is gone;
a failed read, or a mergeability GitHub is still computing, admits, and a row already held on that lane (a renewal included) is not re-checked ([#28105](https://github.com/hivecommons/hive/issues/28105)).
A login that released a pull request with `outcome` `not_writable` is refused that head while it is still offered to others (see the listing above): `not_in_lane` with `withheld_reason` `rework_cannot_push` ([#28233](https://github.com/hivecommons/hive/issues/28233)).
The claim lasts `claim_ttl_s` seconds without renewal.
A claim whose holder stops renewing can also end before its TTL: once the claim's last renewal is older than the presence window and the holder has no live presence (for a `login#instance` holder, that instance's own worker-presence row or a row naming the item as being worked;
for a bare login, a relay heartbeat or any row of the login for the role), the lane listing and the cleanup tick release it with reason `holder_not_live` ([#25724](https://github.com/hivecommons/hive/issues/25724)).
Renewing is itself proof of life, so a holder that keeps renewing is never released this way, and with the default TTL (shorter than the presence window) the TTL alone ends a dead holder's claim.
A hive that restarted judges no holder absent until the process has been up for the longer of `hub.clanker_lane_holder_boot_grace_s` seconds (default 300) and a whole presence window (15 minutes at the defaults), because presence is in memory and empty after a restart while claims are read back from the ledger, and a holder that heartbeats at its normal cadence must have had time to be seen.
An item whose holders keep vanishing is backed off: from the second consecutive `holder_not_live` release its claim answers 409 `backing_off` with `not_before` and `attempts` (1 minute, doubling to a 15 minute cap; a holder's own release clears the count).
A claim is also released, with reason `item_gone`, when its item closed or merged ([#25952](https://github.com/hivecommons/hive/issues/25952)).
The registry is a durable ledger (`clanker-lane-claims.json` in the hive's contributors data directory, re-read under a file lock on every claim, renew and release),
so a claim survives a hive restart and every process sharing that directory refuses the same holders ([#25906](https://github.com/hivecommons/hive/issues/25906)). 429 `status:"at_cap"` with `running`,
`max_runners` and a reason when the caller is over capacity: the relay's advertised fan-out bounds ONE worker instance, and a grant's `max_runners` bounds the login's whole fleet of instances together (both counted and taken under one lock,
so racing claims cannot exceed either);
renewing an item the caller already holds is never refused On the `reviewer` lane a claim builds only the one queue entry it asks about, from the same inputs as the listing (the last enumeration with the webhook re-reads since, the verdict artifact, the dispatch state, the stage store), so it never waits for a rebuild of the whole review queue;
an item another worker holds is answered `held` from the claim store before the lane is read, so that answer can precede a `not_in_lane` the lane would also give.
Every claim time the hive serialises (`claimed_at`, `expires_at`, `claimed_since`, `claim_expires_at`) is UTC with a `Z` suffix ([#26188](https://github.com/hivecommons/hive/issues/26188))


### POST /api/contribute/role-work/release

Release the caller's claim; takes the same optional `instance` field as the claim, scoped to that worker's own claim.
On an issue role's lane a release that ends a turn without a pushed head (`outcome` `completed` or `failed`, or `reason` `no_head`; an `abandoned` release counts nothing) counts against the head the claim was taken at: after `hub.clanker_lane_no_progress_cap` such turns (default 2),
or one release with `reason: not_writable`, the head is withheld from the lane as `no_progress` until it moves, and the answer carries `no_progress_turns`,
`no_progress_head` and `no_progress_withheld` ([#25999](https://github.com/hivecommons/hive/issues/25999)).
The result itself is recorded where the hive already records it for the role: `/api/contribute/review-verdict` for the reviewer lane, the fix the claimant pushes to the PR head with its own login for the `ci_queue` lane, the forge for an issue lane.
On an issue lane's pull request, `outcome` `superseded` (with `superseded_by`) `no_work_needed` or `not_writable` (with `reason`) is acted on, as are `no_work_needed` and `blocked` on an issue: the hive verifies a superseded report and closes its own PR or asks the owner once, withholds that head from the fix lanes until it moves (a `not_writable` report can withhold it from its reporters only;
see the claim above; a head whose commit messages must be rewritten is withheld from everybody), and answers what it did under `no_work` (see [Clanker hive agent roles](clanker-hive-agent-roles.md)).
A `no_work_needed` on an issue whose `reason` is the worker's own failure (claim not live, push rejected, pull request not opened) is booked as an idle turn and answered with `"no_work": {"outcome":"idle"}` (the top-level `outcome` still echoes `no_work_needed`): the issue is not withheld as done and that report does not ask the owner ([#27695](https://github.com/hivecommons/hive/issues/27695)).
A `no_work_needed` on a pull request claimed for its conflict alone, once GitHub shows that conflict gone, is not recorded and asks nobody: it is answered with `"no_work": {"outcome":"no_work_needed","withheld":false,"resolution":"conflict_cleared"}` plus `head_sha`, unless another defect is known or checks on that head were cut off ([#28105](https://github.com/hivecommons/hive/issues/28105)).
A `blocked` report on an issue whose named blocker cannot be waited on — the issue itself, its own fix pull request, or a closed, missing or cyclic blocker — is not recorded as a verdict and asks nobody: it is answered with `"no_work": {"outcome":"blocked","withheld":false,"refused":true,"reason":"…"}` naming what to report instead (the top-level `outcome` still echoes `blocked`), nothing is written on the issue and no verdict withholds it, so it stays workable; the report is booked as an idle turn, so the row is not instantly re-offered to the same phrasing. A reason that also names a person's or owner's action keeps the ordinary owner-question routing instead ([#29179](https://github.com/hivecommons/hive/issues/29179)). A report whose reason names nothing the hive can check at all — no item, person, date, outside event, ask or hive step — is refused the same way and answered as an idle turn with the refusal in its note.
On the `adjudication_queue` lane an `outcome` of `repair`, `de-escalate`, `recommend-close` or `hand-off` (with `reason`, and `next_step` for a hand-off) is the adjudicator's verdict: the hive records it on the pull request before freeing the claim.
See [Run an adjudicator](clanker-hive-agent-roles.md#run-an-adjudicator).


### POST /api/contribute/review-verdict

Record one outside reviewer's structured verdict for one perspective, or an array with one verdict per perspective, at the PR's current head.
The body carries the reviewer-farm worker's optional `role` and `instance`.
A head has one delivering instance per login, the first instance whose verdict is admitted for it: while that instance is still on the item (it holds the live claim or its heartbeat names the pull request) every other instance of the SAME login is refused 409 with `status:"stale_holder"` and a `reason` naming it.
With no delivering instance on the item, an instance is admitted when no other instance of its login holds the live claim, or when one does but its own heartbeat names the pull request (its claim lapsed under a live worker, so its finished review is not discarded); an instance with no claim and no heartbeat on the item is the dead worker of a takeover and is refused.
The check runs after the verdict grant and never names another contributor's holder ([#26188](https://github.com/hivecommons/hive/issues/26188)).
Applies the resident checks (head match, no self-review, a head whose gating CI is red is refused as `red_ci` with 409 because the review swarm leaves it to the rework lane and a verdict there would be bound to a commit the fix lane is replacing,
except `native-queue-policy` while the PR wears `needs-human`, which that label alone keeps red so it is not a failure a fix push could turn green ([#26629](https://github.com/hivecommons/hive/issues/26629)),
one verdict per PR/head/perspective, and the hourly limits: per reviewer login, `review.external_verdicts.reviewer_limit_per_hour`, default 30, raised for a login whose `hub.clanker_agent_grants` reviewer entry sets `max_runners` to `max_runners` x perspectives x `review.external_verdicts.reviews_per_runner_per_hour`,
default 6;
per PR, the larger of `review.external_verdicts.pr_limit_per_hour`, default 10, and perspectives x `review.external_verdicts.pr_reviews_per_hour`, default 3;
each verdict in an array costs one admission, an array is admitted whole or not at all, and a 429 `rate_limited` carries a `Retry-After` header and the same seconds in `retry_after_s`, the wait after which the same payload can be redelivered;
the shipped `bin/hive-review-verdict.sh` does not act on it yet and exits non-zero on a 429), posts a `COMMENT` review only, and records through the same path a resident verdict uses.
An array posts ONE review for its new perspectives and skips the perspectives a verdict at that head already recorded, naming the recorded set in `perspectives` and the skipped set in `skipped`;
an array whose perspectives are all already recorded is refused as `duplicate`, except that when the head's coverage is complete and the head's one aggregated comment has not been posted, the repeat answers 200 `comment_recovered` and posts that still-owed comment, whether or not the repeat sets `post_comment:false`.
Each report's optional `review_model` names the model that wrote it: it is self-reported, recorded and shown in the posted comment, and decides nothing. A missing name, or text that is not a plain model id of at most 128 characters (an ARN, a URL, a path), is recorded as `unknown`; it does not refuse the verdict and is never filled in with the hive's own reviewer model ([#29378](https://github.com/hivecommons/hive/issues/29378)).
The optional `post_comment` (default true) set to `false` records the perspective and posts nothing, answering `comment_deferred`; the submission that completes coverage posts the ONE aggregated comment.
A head whose full coverage was recorded without this route's posted marker (resident reviewers, or a hive from before the marker) can receive one extra aggregated comment on a later repeat.
The limits are a backstop against a runaway client, not a review budget, so raise them for an owner-run Clanker fleet: at the default a five-perspective hive completes at most 30 / 5 = 6 fully reviewed PRs per hour, and the reviewer limit must be at least the number of configured perspectives.
A 429 `reason` names the field to raise.
Refusals map to 403, 409, 422, 429 or 502 with `ok`, `status` and `reason` Submissions are serialised per pull request head, not across the hive: verdicts for different heads never wait on each other, two for the same head stay ordered and the second is refused `duplicate`.
Each forge call on the route has its own deadline (8s for the pull request and CI reads, 10s for the review post, 15s for the record), a submission that waits more than 5s behind another on its head answers `503` `status:"overloaded"` with `Retry-After` and `retry_after_s` and records nothing,
the rate-limit admission is handed back when a submission leaves nothing behind (a failed post, a refusal found after admission), and every `5xx` is logged once on the hive with the route,
reason, login and instance ([#26188](https://github.com/hivecommons/hive/issues/26188))


### GET /api/stage-tracker

Stage Tracker: every open issue and pull request of the watched repos for the Hive activity monitor — actionable, held, claimed, in-progress, covered-by-PR, filtered (`needs-*`), draft and exempt-labelled items alike, each with `stage`, `stage_since`, `labels`, `created_at`, `author_kind`, `modifiers`, `priority_reasons` on a priority item (`starred` by a user whose role counts under `hub.priority_items.star_roles`, not necessarily the viewer;
`end_user`;
`high_priority`; `unblocks`, a blocked item waits for it), the same reasons the role-work lanes order by, (issues) `withheld` `{reason, filtered, short, pill, detail, until}` on an issue the admission ladder (contribute_offerability.go) refuses for every contributor right now — a live claim, a covering PR, a tracker, a cooldown, a repository-level refusal — while the row's stage still reads as workable;
`reason` is the ladder's code, `filtered` the `task_unavailable.filtered` key a relay already prints for the same refusal, `short` the phrase the row's hover names ("Not handed out to agents: …"), `pill` the words the row's withheld badge draws — what holds the issue, then what releases it — omitted when the row already shows the reason, above all when its covering PR is drawn on it ([#26485](https://github.com/hivecommons/hive/issues/26485)); `until` when the refusal is `owner_grace` — when the owner's first-pick window lapses, the issue's `created_at` plus `governor.claims.contributor_grace_s` (15m by default) as RFC3339 UTC, stamped server-side so a client renders the countdown without duplicating the configurable window; only `owner_grace` rows carry it ([#29462](https://github.com/hivecommons/hive/issues/29462)); absent on rows that already say why they are parked (a hold pill, an on-hold row, a needs-human gate, an enumeration bucket, an advisory note, a dependency refusal whose caption names its blockers), (PRs) `sentinel_alert` / `sentinel_findings` / `sentinel_reason` when the sentinel flagged the PR, (PRs) `merge_blocker` `{kind, text, detail?}` on a PR whose review is complete and that is not in the merge queue — the one thing that holds it and what clears it (kinds in [dashboard-sections/activity-monitor.md](dashboard-sections/activity-monitor.md); mirrored onto the issue's `linked_prs[]` entry), `finisher` / `finisher_verb` / `finisher_reason` (who can finish the item, from the your-turn decision: `hive`, `person` when it is the operator's turn, `elsewhere` when it waits on someone else (a hold, a covering PR, a reporter, an open blocker, its author on a returned PR or a person's draft, another bot's PR at 070 (the bot's next run replaces it), a PR held at 050 / 060 by a red base branch or a shared-CI incident, or an unheld PR whose stage reason is a machine wait in flight (a running check, the hive's own review gate, a red check a fixer lane serves, a change request on the hive's own PR), which keeps its reason code and text, an owner-authored PR whose answered review question now waits on a second trusted account's approval (`review_second_approver`), or a fork PR the hive's own supersede now takes over (`fork_rehome_takeover`)), absent when the snapshot has no decision; also on each `linked_prs` entry), (PRs) `live_holder` `{login, role, instance, kind, state, source, since}` on a 070/072 pull request the role-work lane or a worker-presence heartbeat reports a live holder for (`source` `role-work-claim` / `worker-presence` / `live-roster`, in that order of preference): while set the row reads `Remediating` naming the holder as its chevron identity — `stage_actor` and an `author`-fallback (or missing) `claimant` become the holder, so the chevron token, the actor face's hover and the *Held by* line name them, while the face beside the PR number stays the author's and a row that still needs a person keeps that person as its `human_attention` owner — carries no author-owned wait (no `adoption`, `presence`, `rework`, `deferral`), and offers no takeover (`takeover` and `adoptable` cleared, adopt options stripped from `decision_needed`); it is absent once the holder's claim is released or its presence expires, and the author-owned wording returns, `decision_needed` on a row parked on a person (085 / 045 / 015, the needs-human pill; mirrored onto the issue's `linked_prs[]` entry): `{question, asked_by, since, blocker, blocker_reason, options: [{action, label, enabled, reason_if_disabled}]}` — the reviewer's own decision question when the verdict record has one, the blocker in plain words, and the applicable actions under the row context menu's action ids (`decide:delegate` first), `recommendation` on a row that asks a person and carries a standing adjudicator's record — the record as stored (`repo`, `id`, `type`, `revision`, `recommendation`, `reason`, `note`, `checked`, `by`, `login`, `instance`, `at`), plus `requested` and `refusals` when an approval was refused — by the hive's own check when the record arrived, or by the board's re-check when the row is read (the stored record itself keeps what was stored); absent when the item carries no standing record, or the record is void because the item's revision moved or it stopped asking ([Adjudicator recommendations](adjudicator-recommendations.md), [#28737](https://github.com/hivecommons/hive/issues/28737)), `adjudicator_says` on a row that asks a person — what the adjudicator recorded about this version of the item, or the lane's verdict on an escalated pull request, as one plain line of text beside the choice (a hand-off names the next step for a maintainer); the "Let hive decide" preview shows the same line; information only: nothing that decides reads it, so the preview, the answer, the labels and what a person's Approve does are the same with a record, with one that disagrees and with none; absent when there is no line to say ([Adjudicator recommendations](adjudicator-recommendations.md), [#28783](https://github.com/hivecommons/hive/issues/28783)), and (issues) `linked_prs`; items with no stage yet report stage `0` "Open";
`needs_human_labels` is the "a person must act" label set behind the monitor's Needs human facet (the same list as `/api/status.labelPresets[needs-human]`).
Standing meta issues (bot Dependency Dashboards and the Hive Advisory Report) are in `items` with `bucket` `dependency_dashboard` / `hive_advisory`, so `open_issues` equals the Overview tile, but the monitor never draws them as rows;
`recently_merged` lists the PRs (`repo`, `number`, `merged_at`) whose `pr_merged` audit entry is under 30 minutes old, so a client diffing two payloads can tell a merge from a close;
`merged` is the durable merged ledger's summary — `{today, total_7d, total_30d, all_time, recent: [≤20 × {repo, number, title, url, merged_at, merged_by (`hive` or a login), lane, issue}], tz, day_start}`, `today` rolling at midnight in the spoke's zone — behind the monitor's Merged chip.
Served from a server-side cache rebuilt at most every `dashboard.stage_tracker.cache_ttl_s` (default `governor.eval_interval_s`) from the spoke's existing snapshot — a request never calls GitHub.
Carries `generated_at`, `source` (`cache` or `fresh`), `cache_ttl_s`, an `ETag` and `Cache-Control: private, max-age=<remaining>`;
`If-None-Match` yields 304; honors `Accept-Encoding: gzip`, and a compressed answer carries a weak `W/`-prefixed `ETag` that `If-None-Match` still matches.
Each hit is recorded under REST caller `dashboard:stage-tracker` so `/api/gh-rate-limits` shows it charged nothing.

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

### GET /api/logs/read

Log read (#11942): the newest matching lines of the hive's own log and its rotated, compressed history, or of another source (#11944: auth proxy output, early hive output, litellm output, dashboard request log), oldest first, as `{time, source, level, stream, text}`;
`?source=&lines=&since=&until=&min_level=&include=&exclude=&cursor=`.
Default 100 lines, at most 1000, 128 KiB per result, 8 KiB per line;
`since`/`until` need an explicit offset; scrubbed at read time with redactions counted;
`coverage`, `next_cursor`, `status` `incomplete` (stopped on the scan bound; follow `next_cursor`) / `not_available` / `cursor_expired`.
`source=contributor-console` (#22612) adds `contributor=&instance=&session=&task=`, the `sharing_disabled` / `unsupported_client` statuses, `retention_gap` and gap lines, and serves the dashboard view (`format=text`) and download (`download=1`, `format=text` or `jsonl`, with a header, `Cache-Control: no-store`) from the same read.
Wrapped by the admin MCP `log_read` tool; see [design/admin-mcp.md](design/admin-mcp.md#log-read)

### GET /api/hub/evidence

Read-only cross-hive evidence drill-down from each spoke's stored heartbeat `evidence` summary ([#12116](https://github.com/hivecommons/hive/issues/12116)); non-admins get `403`.
Returns `spokes`, `reporting`, pooled `calibration` (bucket 0–5 → `{n, bad, rate, lo, hi}`; the hub view folds the six buckets into four reviewer-confidence ranges), `findings[]` (the plain-language *What this says* sentences, generated from the same fields;
[#12456](https://github.com/hivecommons/hive/issues/12456)), `by_acmm_level` (`level`, `hives`, `merged_90d`, `revert_rate`, and `time_to_merge` — `median_of_hive_medians_s`, `hives`, `n` — the median of the level's per-hive median time-to-merge, omitted when no hive at the level reports one;
[#12464](https://github.com/hivecommons/hive/issues/12464)), `family_false_approve_rate` (`same`/`cross`/`mixed`, hives classed by their reviewer vs author family sets),
fleet `record_coverage` (merged PRs with an evidence record over `prs_merged_90d`), fleet panels ([#12370](https://github.com/hivecommons/hive/issues/12370)) `outcomes_by_author_kind[]` (`kind`,
`hives`, `n`, `merged`, `reverted`, `merge_rate`, `revert_rate`), `write_counters[]` (`tier`, `hives`, `attempted`, `blocked`, `block_rate`) and `shadow_gate` (`review_gate` / `intent` → `held` / `passed` outcomes with `revert_rate`),
each omitted while no spoke reports it and repeated per `by_acmm_level[]` row, and per hive `hives[]` with `acmm_level`, `prs_merged_90d`, `record_coverage`,
`family_mix`, false-approve / false-block / revert rates, families, a calibration series the raw `counts` behind them (including `by_author_kind`) so the drill-down can re-pool a hive / ACMM-level selection client-side,
and `criteria[]`: the per-axis criteria table derived hub-side from the quadrant criteria (`axis`, `label`, `scored`, `criteria[]` with `name`, `label`,
`status` `met`/`unmet`/`not_reported`, `display`/`score` when measured, `reason` otherwise;
offline, evidence-less or unscored hives are `not_reported`, never `unmet`; [#12463](https://github.com/hivecommons/hive/issues/12463)).
Every rate is `{n, rate, lo, hi}` with a 95% Wilson interval; `rate`/`lo`/`hi` are null when `n` < 10.
Window selection ([RFC #12062](https://github.com/hivecommons/hive/issues/12062)): `?hours=24|168|720` pools each hive's matching heartbeat `windows` block instead of its 90-day block (any other or absent `hours` → 90 days);
`?from=YYYY-MM-DD|RFC3339[&to=…]` (date-only `to` is inclusive, `to` defaults to now, `to` ≥ `from`, span ≤ 366 days, else `400`) is served from the smallest reported window that reaches back to `from` and flagged `window.approximate`.
The response carries `window` (`hours`, `key`, `label`, `from`, `to`, `approximate`, `coverage_available` — `record_coverage` is only computed for the 90-day window because `prs_merged_90d` is a 90-day count), `window_unreported` and per-hive `window_unreported` for hives whose spoke predates per-window reporting.
`?hive=<id>[,<id>…]` (repeatable) and `?level=<n>` restrict the registry server-side to those hives / that ACMM level before pooling.
Hub admins open it from the Fleet quadrant card or its **🔬 Evidence** button ([#12117](https://github.com/hivecommons/hive/issues/12117)), pick a window (24h / 7d / 30d / 90d / custom), filter it by hive and ACMM level and read each section's ⓘ explainer;
the per-hive author-kind revert counts behind the *Revert rate by author kind* panel are `hives[].counts.by_author_kind` ([#12326](https://github.com/hivecommons/hive/issues/12326)).
Never consulted by merge decisions
