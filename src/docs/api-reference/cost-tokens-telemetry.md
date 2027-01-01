# Dashboard REST API reference — Cost, tokens, telemetry

Part of the [Dashboard REST API reference](../api-reference.md); see that page for how auth levels and `pkg/<file>.go` source citations (file only, never a line number) are read and checked. Edit this file for routes in this area; run `src/scripts/check-api-reference-citations.sh` to check that each cited file registers its route. A description too long for a table row goes in a `### <METHOD> <path>` section below the table, one sentence per line, linked from the Purpose cell.


| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/api/trends` | Dashboard auth/session | Trends | `pkg/dashboard/api.go` |
| `GET` | `/api/token-access` | Dashboard auth/session | Token Access | `pkg/dashboard/api.go` |
| `GET` | `/api/tokens` | Dashboard auth/session | Tokens | `pkg/dashboard/api.go` |
| `GET` | `/api/cost` | Dashboard auth/session | Cost See [details](#get-apicost). | `pkg/dashboard/api.go` |
| `GET` | `/api/cost/reconcile` | Dashboard auth/session | ADR-0027 P4 read-only wire-versus-transcript reconciliation report (#21096). Per agent and per model: `agent`, `backend` (the route an observation recorded, or `mixed` when the wire and transcript sides named different backends), `model`, `wire_tokens`, `transcript_tokens`, `delta_tokens` (wire minus transcript), the same three as list-price costs, `wire_requests`, `transcript_sessions`, `winners` per source and `buckets` per reason (`wire_only_no_transcript`, `transcript_only_no_wire`, `reconciled_request_id`, `window_overlap_transcript_wins`, `duplicate_request_id_dropped`, `unattributed`), plus `billing_basis: unknown`, `cost_basis: list_price_estimate` and `unknown_price_models`; an absent measurement is `null`, never zero. Diagnostic only: changes no total, gates nothing. 404 unless `tokens.wire_ledger.enabled` is on and the ledger exists | `pkg/dashboard/api.go` |
| `GET` | `/api/cost/source-diff` | Dashboard auth/session | Report-only ccusage parallel-run diff (#26111 stage 3): `mode`, `ccusage_version`, `covered_backends`, `report_only` and `generated_at_ms`, plus `backends[]`. Each row includes `backend` and `current` totals. Failed rows add only `error`. Successful rows include `ccusage` totals, `delta_total` and any `by_agent[]` / `by_model[]` differences (`key`, `current`, `ccusage`, `delta`). Successful Copilot rows also include a `note` explaining the inputs. `tree_runs[]` says per backend which session trees ccusage read: `trees`, `trees_scanned`, `trees_failed`, `trees_not_finished`, `runs_as_owner`, `runs_network_isolated`, `complete`, `incomplete_reason` and `failures[]` (`tree`, `reason`, `detail`). Totals and budget input stay those of mode `current`. 404 unless `tokens.source.mode` is `ccusage` or `hybrid` and one parallel run has completed | `pkg/dashboard/api.go` |
| `GET` | `/api/repo-activity` | Dashboard auth/session | Per-repo audited activity | `pkg/dashboard/api.go` |
| `GET` | `/api/repo-cost` | Dashboard auth/session | Per-repo estimated token cost (interval join, cached), with `unattributed`, `backend_unsupported` and `wire_only` (agent-level wire usage, no PR attribution) buckets | `pkg/dashboard/api.go` |
| `GET` | `/api/launch-cost` | Dashboard auth/session | Per-issue / PR / head-SHA estimated token cost from kick launch attribution (cached; `?ref=owner/repo#N` narrows) | `pkg/dashboard/api.go` |
| `GET` | `/api/launch-cost/history` | Dashboard auth/session | Daily per-ref rollup of launch attribution (`daily_rollup[]`: `day`, `by_ref[]` with `ref`, `kind`, `launches`, `share_usd`), kept ~2 years on the `/data` PVC so cost per PR can be measured past the `/api/launch-cost` window | `pkg/dashboard/api.go` |
| `GET` | `/api/cost/history` | Dashboard auth/session | Cost History | `pkg/dashboard/api.go` |
| `GET` | `/api/cost/agents` | Dashboard auth/session | Cost by agent over a window: each agent's `input`, `output`, `cache_read`, `cache_create` and `total_tokens` plus estimated `usd`, highest spend first, with `first_sample`, `last_sample`, `samples` and a per-agent `coverage`. Window `?since=&until=` (RFC3339) or `?hours=N` (1-720), the advisor endpoints' parameters; none means the last 24 hours. From the 5-minute cost snapshots (~30 days): a window that starts before the oldest one answers `coverage: partial` with `data_since` rather than zeros, and token fields are `null` for an agent whose snapshots predate per-agent token recording. The Cost card's usage-by-sandbox table, the agent cards' spend chips and the admin MCP `spend_read` (with `hours` or `since`/`until`) read it (#18968) | `pkg/dashboard/api.go` |
| `GET` | `/api/trend/history` | Dashboard auth/session | Trend History; honors `Accept-Encoding: gzip` | `pkg/dashboard/api.go` |
| `GET` | `/api/timeseries` | Dashboard auth/session | Time Series | `pkg/dashboard/api.go` |
| `GET` | `/api/providers/headroom` | Write access (owner, merger, read-write) | Last stored per-provider usage readings (`providers[]` with `limits[]`, `captured_at`, `stale`, `probe_error_cause`, `plan_type` when a provider reports one, and for Claude `extra_usage` when reported: `enabled`, `used_minor`, `limit_minor`, `exponent`, `currency`, `spend_limit_reached`, each left out when unknown), from provider rotation or the default publish-only reading, plus `used_by`: per provider, the enabled agents whose backend spends its plan; serving it never triggers a new measurement. Feeds the Overview usage gauge and the rotation settings table | `pkg/dashboard/api.go` |
| `GET` | `/api/budget/history` | Dashboard auth/session | Budget History | `pkg/dashboard/api.go` |

## Route details

Longer descriptions of the routes above, one sentence per line so branches that edit different sentences merge cleanly.

### GET /api/cost

Cost; `merged_prs` / `closed_issues` come from the webhook-incremented ForgeState counters reconciled hourly against search, with `count_stale`, `count_stale_since` and `count_source` (`forgestate` / `search`) when last-good counts are being served (#13376),
`count_partial` when only some configured repos have an attributed baseline yet, and `count_error` naming why the latest attributed refresh failed or was partial (the reconcile asks GitHub about a budgeted slice of repos per pass so a many-repo hive stays inside search's rate limit);
`daily_rollup` lists per-UTC-day estimated spend (`day`, `cost_usd`, `input_tokens`, `output_tokens`, `samples`) kept for ~2 years so the Cost chart can reach past the 30-day snapshot ring;
`recording` reports `agent_models`, `unrecorded_models`, `recent_models`, `last_priced_growth_at`, `last_agent_model_growth_at`, `stale_after_ms` and `stale` so the card can flag stale live usage recording (#13485);
every `estimated.by_model[]` row carries `canonical_model` (`modelfamily.Canonical` of its `name`, the id PRs-by-model and run stats group by), while spend stays one row per raw model because prices are per raw model (#18718)
