# Dashboard REST API reference — Hub server

## Merged contributor leaderboard

`GET /api/hub/leaderboard` returns `{"leaderboard": [...]}`. Rows merge
contributors by `github_username` across public spokes, summing
`tasks_completed`, `tasks_failed`, and `abandoned`. The integer `abandoned`
field counts abandoned PRs; older spokes that omit it contribute zero, and
merged rows explicitly include `"abandoned": 0` when none are reported.
Both full heartbeats and lightweight task-status pushes carry this field.
Private hives, agent rows, and empty usernames are excluded. Contributors
with only abandoned PRs remain visible; rows with no counts and no activity
are omitted. The added count does not change ranking.

Each row may also carry `clanker_stats`, the clanker's MTTR and rework over
`all_time` and `last_30d` with sample sizes (see
[Clanker MTTR and rework](../operator-reference.md#clanker-mttr-and-rework)).
For a clanker on several public hives, counts and means are summed exactly;
a median combined from more than one hive is the `n`-weighted mean of the
per-hive medians, and the window is marked `"approximate": true`.


Part of the [Dashboard REST API reference](../api-reference.md); see that page for how auth levels and `pkg/<file>.go` source citations (file only, never a line number) are read and checked. Edit this file for routes in this area; run `src/scripts/check-api-reference-citations.sh` to check that each cited file registers its route. A description too long for a table row goes in a `### <METHOD> <path>` section below the table, one sentence per line, linked from the Purpose cell.


| Method | Path | Auth | Purpose | Source |
|---|---|---|---|---|
| `GET` | `/login` | Hub handler-specific | Login | `pkg/hub/oauth.go` |
| `GET` | `/login/{provider}` | Hub handler-specific | Per-Provider Login (github or OIDC provider) | `pkg/hub/oauth.go` |
| `GET` | `/api/auth/callback` | Hub handler-specific | OAuth Callback | `pkg/hub/oauth.go` |
| `GET` | `/api/auth/user` | Hub handler-specific | Auth User | `pkg/hub/oauth.go` |
| `POST` | `/api/auth/logout` | Hub handler-specific | Logout | `pkg/hub/oauth.go` |
| `GET` | `/api/auth/github-link` | Hub auth | GitHub Link Status (the caller's proven GitHub login link) | `pkg/hub/github_link.go` |
| `POST` | `/api/auth/github-link/start` | Hub auth | Start GitHub Link (OIDC sign-in proves a GitHub login through GitHub OAuth, #19992) | `pkg/hub/github_link.go` |
| `POST` | `/api/auth/github-link/unlink` | Hub auth | Unlink Own GitHub Login | `pkg/hub/github_link.go` |
| `POST` | `/api/admin/users/github-link` | Hub admin | Admin Unlink GitHub Login (unlink only; creating a link is refused) | `pkg/hub/github_link.go` |
| `GET` | `/api/openrouter/connect/start` | Hub auth | Hub Open Router Start | `pkg/hub/openrouter.go` |
| `GET` | `/api/openrouter/qr` | Hub auth | Hub Open Router QR | `pkg/hub/openrouter.go` |
| `GET` | `/api/openrouter/models` | Hub auth | Hub Open Router Models | `pkg/hub/openrouter.go` |
| `GET` | `/api/openrouter/credit` | Hub auth | Hub Open Router Credit | `pkg/hub/openrouter.go` |
| `GET` | `/openrouter/callback` | Hub handler-specific | Hub Open Router Callback | `pkg/hub/openrouter.go` |
| `GET` | `/dashboard` | Hub handler-specific | Dashboard | `pkg/hub/saas.go` |
| `GET` | `/access-denied` | Hub handler-specific | Access Denied | `pkg/hub/saas.go` |
| `GET` | `/api/hub/clusters` | Hub auth | List Clusters | `pkg/hub/saas.go` |
| `GET` | `/api/hub/image-pulls` | Hub auth | Per-Release Image Pull Series | `pkg/hub/saas.go` |
| `POST` | `/api/benchmarks/ingest` | Per-hive heartbeat bearer | Spoke push target for anonymized [benchmark records](../benchmarks.md): body `{hive_id, records[]}`; the hub recomputes the hive hash from the authenticated id, rejects records whose `source.hive_id` differs or that do not match the published schema (`401` bad bearer, `403` unregistered hive, `400` malformed), merges accepted records by id into `/data/benchmarks/<hash>/<YYYY-MM>.json` and returns `202 {accepted, rejected, files}` | `pkg/hub/benchmarks.go` |
| `GET` | `/api/hub/benchmarks` | Public | Benchmark publisher status: `last_ingest_at`, `last_publish_at`, `last_publish_files`, `last_error`, `pending_files`, `hive_count`, `record_count`, per-hive-hash `hives{}` counts and `last_contact{}` dates (last accepted batch or empty check-in); the hub commits pending month files hourly to `hivecommons/benchmarks` (`HIVE_BENCHMARKS_REPO`) via its App identity | `pkg/hub/benchmarks.go` |
| `GET` | `/api/reach` | Hub admin | PR Reach Report (?pr=NNN or ?recent=K) | `pkg/hub/saas.go` |
| `GET` | `/fleet` | Hub handler-specific | My-Hives Fleet Page (static; data via `/api/saas/my-hives`) | `pkg/hub/server.go` |
| `GET` | `/my-hives` | Hub handler-specific | 301 redirect to `/fleet` (query preserved) | `pkg/hub/server.go` |
| `GET` | `/activity` | Signed-in user | Fleet activity page ([#16063](https://github.com/hivecommons/hive/issues/16063)): read-only, data-free shell that polls `/api/hub/activity` every 15 s with `If-None-Match`. No session → `307` to `/login`; blocked user → `403`. Own Content-Security-Policy (scripts and styles from `'self'` only, `script-src-attr`/`style-src-attr` `'none'`), `Cache-Control: no-cache` + content `ETag`. See [Hub Fleet activity page](../hub-fleet-activity.md) | `pkg/hub/activity_page.go` |
| `GET` | `/activity/public` | Public | Public-safe Fleet activity page ([#15966](https://github.com/hivecommons/hive/issues/15966)): the same data-free shell as `/activity`, served without a session; on this path the page polls `/api/hub/activity/public` with `credentials: 'omit'`. Source of the `twitch.tv/hivecommonsfleet` broadcast. Same CSP and cache headers as `/activity`. See [Hub Fleet activity page](../hub-fleet-activity.md#public-safe-view) | `pkg/hub/activity_public.go` |
| `GET` | `/activity/assets/{name}` | Public | The shared tracker assets the Fleet activity page loads, byte-identical: the row asset (`pkg/webassets/trackerrow`, [#16062](https://github.com/hivecommons/hive/issues/16062)) and the `am.*` URL-view and display-playlist helpers (`pkg/webassets/trackerview`, [#16064](https://github.com/hivecommons/hive/issues/16064)); only names in `trackerrow.Files` or `trackerview.Files`, else `404`. `Cache-Control: no-cache` + content `ETag` | `pkg/hub/activity_page.go` |
| `POST` | `/api/shared-agent-pool/leases` | Hub handler-specific | Acquire or renew a shared CLI session lease | `pkg/hub/server.go` |
| `PUT` | `/api/shared-agent-pool/leases` | Hub handler-specific | Renew an active shared CLI session lease | `pkg/hub/server.go` |
| `DELETE` | `/api/shared-agent-pool/leases` | Hub handler-specific | Release a shared CLI session lease | `pkg/hub/server.go` |
| `POST` | `/api/heartbeat` | Hub handler-specific | Heartbeat. See [details](#post-apiheartbeat). | `pkg/hub/server.go` |
| `GET` | `/api/hub/permissions-manifest` | Per-hive heartbeat bearer + `X-Hive-ID` | The hub's desired-permissions manifest `{app_slug, version, permissions: [{name, level, feature, min_hive_version, rationale, since}]}` with `ETag` set to the version; `404` when none is configured ([#22483](https://github.com/hivecommons/hive/issues/22483)). Heartbeat responses carry `permissions_manifest_version` and, when the hub's recorded installation grant is below the manifest, `permission_recheck`. See [hub-deployment.md](../hub-deployment.md#desired-permissions-manifest). | `pkg/hub/server.go` |
| `POST` | `/api/task-status` | Hub handler-specific | Task Status | `pkg/hub/server.go` |
| `GET` | `/api/registry` | Hub handler-specific | Registry. Per-hive rows carry the spoke charter ([#26148](https://github.com/hivecommons/hive/issues/26148), RFC #5691 slice 1): `charter` (the effective scope statement), `charterSource` (`spoke` or `hub`), `charterSpoke` (the spoke-reported `project.charter`) and `charterOverride` (`{value, updated_at}` when a hub operator set an override; the `updated_by` provenance is admin-only and withheld here) | `pkg/hub/server.go` |
| `GET` | `/api/hub/leaderboard` | Hub handler-specific | Leaderboard | `pkg/hub/server.go` |
| `GET` | `/api/hub/stats` | Hub handler-specific | Stats | `pkg/hub/server.go` |
| `GET` | `/api/fleet-stats` | Hub handler-specific | Fleet Stats | `pkg/hub/server.go` |
| `GET` | `/api/hub/evidence` | Hub admin | Read-only cross-hive evidence drill-down from each spoke's stored heartbeat `evidence` summary ([#12116](https://github.com/hivecommons/hive/issues/12116)) See [details](#get-apihubevidence). | `pkg/hub/evidence.go` |
| `GET` | `/api/hub/evidence/report` | Hub admin | Plain-language report of the hub evidence view ([#12456](https://github.com/hivecommons/hive/issues/12456)), rendered server-side from the same `EvidenceView` as `/api/hub/evidence` so every figure reconciles with the modal; non-admins get `403`. Same `hours=` / `from=` / `to=` window and `hive=` / `level=` filter parameters. `format=md` (default, `text/markdown`) or `format=html` (standalone page, inline CSS, no scripts or external assets, hive names escaped); any other value → `400`. `download=1` sets `Content-Disposition: attachment; filename="hive-evidence-<hive|fleet>-<from>-<to>.md|html"`, otherwise inline. Sections: Summary (the generated findings), What we measured and why, The numbers, How to read these, What is not reported yet and why, Grade per section, footer link to `review-evidence.md`. `Cache-Control: no-store`. Read-only; never consulted by merge decisions | `pkg/hub/evidence_report.go` |
| `GET` | `/api/hub/activity` | Signed-in user | Read-only hub-wide activity view ([#15951](https://github.com/hivecommons/hive/issues/15951), RFC [#15861](https://github.com/hivecommons/hive/issues/15861)) merged from each spoke's heartbeat `activity` digest, held in hub memory only. See [details](#get-apihubactivity). | `pkg/hub/activity.go` |
| `GET` | `/api/hub/activity/public` | Public | Public-safe activity view ([#15966](https://github.com/hivecommons/hive/issues/15966)): the `/api/hub/activity` shape for anyone, never reading a cookie, token or `Authorization` header (credentials do not change the response). Only hives the registry lists as public on github.com, and only items and events not marked `private`; `totals`, per-hive `truncated` and `events_dropped`, hive owners and per-user grants are omitted. Same filters (`400` on an invalid one). The body is built at most once per 2 s per parsed filter and shared by every anonymous caller, so rows, `generated_at` and the `ETag` change at most every 2 s; query strings that parse to the default view share one entry. Toggling a hive's visibility drops the cache at once. `ETag` + `If-None-Match` → `304`; `Cache-Control: no-cache` | `pkg/hub/activity_public.go` |
| `GET` | `/api/hub/version` | Hub handler-specific | Hub Version | `pkg/hub/server.go` |
| `DELETE` | `/api/hub/registry/{id}` | Hub handler-specific | Registry Delete | `pkg/hub/server.go` |
| `GET` | `/api/hub/selfservice/status` | Hub auth | Self-service registration status: `{enabled, max_per_user, count, expiry}`; always answers so the dashboard can decide whether **Register your own hive** opens the form or the self-hosting guide ([#18060](https://github.com/hivecommons/hive/issues/18060)) | `pkg/hub/server.go` |
| `GET` | `/api/hub/selfservice/hives` | Hub auth | The caller's own self-service (`byo-`) hives: `{hives[]}` of `{id, owner, org, repos, dashboard_url, created_at, ownership_checked_at, last_accepted_heartbeat_at, online}`; never a key or a hash. `404` while `HIVE_HUB_SELFSERVICE_REGISTRATION` is off | `pkg/hub/server.go` |
| `POST` | `/api/hub/selfservice/hives` | Hub auth | Register a self-hosted hive See [details](#post-apihubselfservicehives). | `pkg/hub/server.go` |
| `GET` | `/api/hub/v1` | Public | Hub registration protocol v1 discovery ([#18642](https://github.com/hivecommons/hive/issues/18642)): `{protocol, version, base_path, operations[], patch_fields[], limits{max_repos, max_per_user, expiry, key_rotation_overlap}, proof_methods[], proof_method_details[{name, description, headers, scopes}]}`. Readable without signing in so a client learns the limits before it hits a `4xx`. `proof_methods` is `["hub-session-token"]` (ownership proven with the GitHub token stored at hub sign-in), plus `github-user-token` while `HIVE_HUB_PROOF_GITHUB_USER_TOKEN` is on (a token sent per request in `X-Hive-Proof-Token`, with the scopes listed in `proof_method_details`). `max_repos` is `HIVE_HUB_SELFSERVICE_MAX_REPOS`. `404` while `HIVE_HUB_SELFSERVICE_REGISTRATION` is off | `pkg/hub/selfservice_v1_api.go` |
| `POST` | `/api/hub/v1/registrations` | Hub auth | Register a self-hosted hive as a resource ([#18642](https://github.com/hivecommons/hive/issues/18642)) See [details](#post-apihubv1registrations). | `pkg/hub/selfservice_v1_api.go` |
| `GET` | `/api/hub/v1/registrations` | Hub auth | The caller's own registrations: `{registrations[]}`, each with its `etag` and `repo_proofs`; never a key or a hash | `pkg/hub/selfservice_v1_api.go` |
| `GET` | `/api/hub/v1/registrations/{id}` | Hub auth | One of the caller's registrations: `{registration}` with a strong `ETag` header; `If-None-Match` with the current ETag answers `304`. Another user's hive, a missing hive and a hub admin who does not own it all get `404`. The ETag comes from a revision counter that heartbeats do not bump, and reveals nothing about the key | `pkg/hub/selfservice_v1_api.go` |
| `PATCH` | `/api/hub/v1/registrations/{id}` | Hub auth | Owner only, by hub session (a registration key is not accepted here). See [details](#patch-apihubv1registrationsid). | `pkg/hub/selfservice_v1_api.go`, `pkg/hub/selfservice_v1_patch.go` |
| `POST` | `/api/hub/v1/registrations/{id}/keys` | Hub auth | Owner only: rotate the heartbeat key; the previous key keeps authenticating for the 10 minute overlap, or for `HIVE_HUB_SELFSERVICE_KEY_GRACE_WINDOW` while `HIVE_HUB_SELFSERVICE_KEY_GRACE` is on, in which case a rotation inside an open window keeps the old key and replaces the pending one ([#19235](https://github.com/hivecommons/hive/issues/19235)). `201 {id, key, hub_url, overlap, snippets}` (the legacy rotate answers `200`) with the new `ETag`; the raw key appears once. Optional `If-Match` (`412` when stale). A body asking for a grace window is refused with `400`: caller-chosen grace is a later rollout step | `pkg/hub/selfservice_v1_api.go` |
| `DELETE` | `/api/hub/v1/registrations/{id}` | Hub auth | Owner or hub admin: revoke the key and remove the registry entry. `200 {removed, id}`. Optional `If-Match` (`412` when stale, carrying the current `ETag`) | `pkg/hub/selfservice_v1_api.go` |
| `POST` | `/api/hub/selfservice/hives/{id}/rotate` | Hub auth | Owner only: mint a new heartbeat key for `{id}`; the previous key keeps authenticating for `overlap` (10 minutes, or the grace window while `HIVE_HUB_SELFSERVICE_KEY_GRACE` is on). `200 {id, key, hub_url, overlap, snippets}`, raw key once. Another user's hive, a missing hive and a hub admin who does not own it all get `404` | `pkg/hub/server.go` |
| `DELETE` | `/api/hub/selfservice/hives/{id}` | Hub auth | Owner or hub admin: revoke the key and remove the registry entry. `200 {removed, id}`; another user's hive is `404` | `pkg/hub/server.go` |
| `POST` | `/api/contribute/register` | Hub handler-specific | Contribute Proxy | `pkg/hub/server.go` |
| `GET` | `/api/contribute/status` | Hub handler-specific | Contribute Status | `pkg/hub/server.go` |
| `GET` | `/api/contribute/ws` | Hub handler-specific | Contribute WSProxy | `pkg/hub/server.go` |
| `POST` | `/api/github/webhook` | Hub handler-specific | GitHub Webhook | `pkg/hub/server.go` |
| `GET` | `/api/mail/hosts` | hive-mx bearer (`HIVE_HUB_MAIL_TOKEN`) | Hosts the mail receiver accepts `hive@<host>` for ([#18395](https://github.com/hivecommons/hive/issues/18395)): `{hosts[]}`, sorted, lower-case: every hosted hive's subdomain host, vanity URL host and reported dashboard URL host. A host claimed by two hives is left out. `401` bad token, `404` while `HIVE_HUB_MAIL_TOKEN` is unset. `Cache-Control: no-store` | `pkg/hub/mail_relay.go` |
| `POST` | `/api/mail/inbound` | hive-mx bearer (`HIVE_HUB_MAIL_TOKEN`) | One parsed mail delivery from hive-mx (`pkg/mailin/wire.Delivery`) See [details](#post-apimailinbound). | `pkg/hub/mail_relay.go` |
| `GET` | `/gh-setup` | Hub handler-specific | GitHub App Setup Router | `pkg/hub/server.go` |
| `GET` | `/learn` | Hub handler-specific | Static HTML page | `pkg/hub/server.go` |
| `GET` | `/get-started` | Hub handler-specific | Static HTML page | `pkg/hub/server.go` |
| `GET` | `/api/docs` | Hub handler-specific | Static HTML page | `pkg/hub/server.go` |
| `POST` | `/api/hub/mcp` | Hub session, or a scoped read-only `hmt_` bearer token | Hub MCP: stateless JSON-RPC 2.0 for hive inventory, fleet health, the public registry and (session only) confirmed writes. A token reads one hive and never writes; see [Hub MCP](../hub-mcp.md#tokens) | `pkg/hub/server.go` |
| `GET` | `/api/hub/mcp/tokens` | Hub session only | Lists the caller's live Hub MCP tokens (ID, hive, created, expiry; never the secret) | `pkg/hub/server.go` |
| `POST` | `/api/hub/mcp/tokens` | Hub session only, hive owner only | Mints a read-only token for one hive: body `{"hive":"<id>","days":30}` (`days` optional, default 30, max 90, 20 live tokens per owner). Returns `201` with `token`, `id`, `hive`, `expires_at`; the raw token is shown once | `pkg/hub/server.go` |
| `DELETE` | `/api/hub/mcp/tokens` | Hub session only | Revokes the caller's token named by `?id=`; `404` when none matches | `pkg/hub/server.go` |
| `GET` | `/api/reading-list` | Hub handler-specific | Reading List | `pkg/hub/server.go` |
| `GET` | `/reading` | Hub handler-specific | Static HTML page | `pkg/hub/server.go` |
| `GET` | `/cncf-reference-architecture` | Hub handler-specific | Static HTML page | `pkg/hub/server.go` |
| `GET` | `/cncf-reference-architecture/console` | Hub handler-specific | Static HTML page | `pkg/hub/server.go` |
| `GET` | `/cncf-reference-architecture/bluefin` | Hub handler-specific | Static HTML page | `pkg/hub/server.go` |
| `GET` | `/{$}` | Hub handler-specific | Static HTML page | `pkg/hub/server.go` |
| `GET` | `/og-card.png` | Hub handler-specific | OGCard | `pkg/hub/server.go` |
| `GET` | `/healthz` | Public | Hub liveness probe ([#26022](https://github.com/hivecommons/hive/issues/26022)): static — answers 200 `{"status":"ok"}` whenever the hub's HTTP server answers, and deliberately checks nothing, because a restart is the only remedy liveness has and none of the hub's failure modes is fixed by one. Unauthenticated like the spoke's public probe paths; the `hive-hub` Deployment's livenessProbe points here | `pkg/hub/probes.go` |
| `GET` | `/readyz` | Public | Hub readiness probe ([#26022](https://github.com/hivecommons/hive/issues/26022)): 200 with `{status, customer_store, registry_save_ok_at}` when the hub can do its job, 503 `{"status":"not_ready","reasons":[…]}` when it cannot — the colony customer store must be open (not json fallback mode), the registry save loop alive (it stamps a tick every 30 s) and its most recent save attempt successful, and the process not shutting down. The `hive-hub` Deployment's readinessProbe points here; see [Hub deployment](../hub-deployment.md#health-and-readiness-endpoints) | `pkg/hub/probes.go` |
| `GET` | `/` | Public | Static asset fallback (`http.FileServerFS` over the embedded `static/` tree) for any path no other route claims | `pkg/hub/server.go` |
| `GET` | `/skins/preview/{owner}/{slug}/{version}` | Public | Skin preview renderer ([#23045](https://github.com/hivecommons/hive/issues/23045), RFC [#22969](https://github.com/hivecommons/hive/issues/22969) S-36): a read-only fixture dashboard dressed in one skin, for the marketplace listing pages' iframes. `hive/<theme>` resolves a built-in (version `1.0.0`); any other owner/slug is a catalogue bundle, re-validated before rendering. Query: `surface=` (default the skin's first declared surface), `ff=` (base, phone, tablet, desktop, wide, tv; default base), `mode=` (light/dark; default the skin's native mode). Fixture data only, no scripts, CSP `default-src 'none'` with `frame-ancestors` limited to the hub and the docs storefront; yanked/hidden versions need a hub admin session. `ETag` + `If-None-Match` → `304`; built-ins revalidate, catalogue versions are `immutable`. `404` unknown skin or surface the skin does not cover, `400` unknown surface/ff/mode | `pkg/hub/skinpreview.go` |
| `POST` | `/skins/preview` | Public (rate-limited) | Render an arbitrary unsaved skin document (Skin Studio drafts) with the same fixture page as the GET lane: body = skin document (≤ 1 MiB), validated and dropped — nothing is stored, `Cache-Control: no-store`. `422` validation failure, `413` too large, `429` past 30 requests per minute per viewer | `pkg/hub/skinpreview.go` |
| `GET` | `/skins/preview/{owner}/{slug}/{version}/screen/{name}` | Public | One captured listing screenshot (`<ff>-<mode>.webp`, written by `src/scripts/skin-preview-shots.mjs` into the catalogue's `screens/` tree); `image/webp`, `immutable`; `404` unknown name or skin | `pkg/hub/skinpreview.go` |
| `GET` | `/api/skins/week` | Public | Skin of the Week ([#23053](https://github.com/hivecommons/hive/issues/23053), RFC #22969 S-50): `{skin: {id, version, name, description, author, dark, swatches, rating, installs, curated, preview, detail}}` — the admin pin (`skin-of-week.json` in the catalogue root, honored for a week) while fresh, else the catalogue's top Bayesian-rated listed skin with installs as the tie-break. `preview` is the `/skins/preview` URL, `detail` the storefront page. `{skin: null}` when the catalogue is empty | `pkg/hub/skinspotlight.go` |
| `GET` | `/api/skins/jam` | Public | Skin Jam banner state (RFC #22969 S-50): `{active, title, tagline, categories, url, endsAt}` from the admin-set `skin-jam.json` in the catalogue root, active only inside its window (zero `startsAt` = already started, zero `endsAt` = no scheduled end; a missing or malformed file = `{"active":false}`). `url` defaults to the storefront | `pkg/hub/skinspotlight.go` |
| `GET` | `/api/marketplace/workflows` | Public | Workflow-model marketplace index ([#17620](https://github.com/hivecommons/hive/issues/17620) phase 7): `{generatedAt, entries:[{name, version, hash, tier, description, source, states, columns, publishedAt, publishedBy, sourceSHA?, newerIngestAvailable}]}`. Strong `ETag` (sha256 of the body) + `Cache-Control: no-cache`; `If-None-Match` → `304`. Tiers: `built-in`, `curated`, `ingested-unreviewed`, `local-published`. `404` when `HIVE_HUB_MARKETPLACE_DISABLED` is set | `pkg/hub/marketplace.go` |
| `GET` | `/api/marketplace/workflows/{name}/{version}/bundle` | Public | One immutable signed bundle (`{apiVersion, model, profile, hash, createdAt, createdBy, tier}`), `Cache-Control: immutable`; `404` unknown, `400` malformed key | `pkg/hub/marketplace.go` |
| `POST` | `/api/marketplace/workflows` | Spoke heartbeat bearer + `X-Hive-ID`, or Hub admin session | Publish a bundle. Body = bundle (≤ 4 MiB); the hub re-verifies the hash and recompiles the model before storing. Publisher may assert tier `local`/`local-published` (normalised to `local-published`) or `ingested-unreviewed`; `curated`/`built-in` require a hub admin session (`403` otherwise). `201 {published, created:true, entry}`; identical republish `200 created:false`; different content under an existing `name@version` `409`; verification failure `422`; unknown hive `403`; no hub secret `503` | `pkg/hub/marketplace.go` |
| `POST` | `/api/marketplace/refresh` | Spoke heartbeat bearer + `X-Hive-ID`, or Hub admin session | On-demand ingest of the CNCF corpus (+ `HIVE_HUB_MARKETPLACE_EXTRA_REPOS`). Without `?repo=` starts a background run → `202 {accepted, repos}` (`409` when one is already running); `?repo=owner/name` runs that repository synchronously → `200 {accepted, repo, result}`. Spokes are rate-limited across all hives (one full run per hour, 10 `?repo=` runs per minute) → `429` + `Retry-After`; admins are not. `401` anonymous, `403` non-admin session or unknown hive | `pkg/hub/marketplace.go` |
| `GET` | `/api/marketplace/status` | Public; `?verbose=1` requires spoke heartbeat bearer + `X-Hive-ID` or Hub admin session | `{entries, byTier, etag, generatedAt, corpusRepos, trackedRepos, failingRepos, failing:[{repo, error, checkedAt}], pendingRepos, lastRefreshErrors, refreshing, schedule, lastRefresh, lastCheckedAt}` — last refresh summary (persisted across restarts), counts by tier and the failing repos with their fetch errors (no secrets). `?verbose=1` adds `pending:[repo]` (corpus repos never ingested) | `pkg/hub/marketplace.go` |
| `GET` | `/api/marketplace/skins` | Public | Skin marketplace catalogue (RFC [#22969](https://github.com/hivecommons/hive/issues/22969) S-33/S-34): `{skins:[{id, owner, slug, version, name, description, author, license, tags, surfaces, dark, formFactors, tier, channels, digest, remixOf, publishedAt, publishedBy, downloads, installs, active, rating, ratings, votes, reports, trending}], page, pages, total, sort, generatedAt}`. Sorts `top` (default; Bayesian mean `(10·m + Σstars)/(10 + n)` over the catalogue-wide prior), `trending` (14-day `(vote + 0.5·install + 0.1·download)·e^(−age/3d)`), `downloads`, `installs`, `new`, `featured`; filters `surface=`, `ff=`, `tag=`, `q=`, `channel=`; 24 per page via `page=`. Strong `ETag` on the signed index + `Cache-Control: no-cache`; `If-None-Match` → `304`. Yanked and hidden versions never list. CORS: any origin without credentials | `pkg/hub/skinmarket.go` |
| `GET` | `/api/marketplace/skins/session` | Hub session | Storefront session bootstrap: `{user, admin, csrf, votes: {skinId: ±1}, ratings: {skinId: stars}}`. The `csrf` token (an HMAC of the login with the session domain key) must ride every session mutation as `X-Hive-CSRF` alongside the Origin check, because the storefront at docs.hivecommons.dev is a different origin that legitimately carries the hub cookie. CORS: only the storefront origin, with credentials | `pkg/hub/skinmarket.go` |
| `GET` | `/api/marketplace/skins/review` | Hub admin | Moderation review queue (S-37): `{queue:[entry]}` — hidden skins, skins with reports and unreviewed community submissions, newest first | `pkg/hub/skinmarket.go` |
| `GET` | `/api/marketplace/skins/{owner}/{slug}` | Public | One skin's `{versions:[entry]}` (newest first), plus `rating`, `tier`, `remixOf` and `remixChildren[]` (skins whose `remix_of` points here). Yanked or hidden versions need a hub admin session | `pkg/hub/skinmarket.go` |
| `GET` | `/api/marketplace/skins/{owner}/{slug}/reviews` | Public | `{reviews:[{stars, review, at}]}` oldest first; one rating and optional 280-character review per account | `pkg/hub/skinmarket.go` |
| `GET` | `/api/marketplace/skins/{owner}/{slug}/{version}/bundle` | Public | One immutable signed `.hiveskin` bundle (canonical JSON with the digest set). `X-Hive-Skin-Signature` carries the detached Ed25519 signature over the exact bytes (verifies with the hub's SSO public key, domain `hive-skin-bundle-v1`), `X-Hive-Skin-Digest`/`-Channel`/`-Tier` the metadata. Download counted once per IP hash per day; `Cache-Control: immutable`; `404` unknown, yanked or hidden | `pkg/hub/skinmarket.go` |
| `POST` | `/api/marketplace/skins` | Hub session, or spoke heartbeat bearer + `X-Hive-ID` | Publish (S-33). Body = skin document (≤ 1 MiB); the hub sets the digest, validates the document, screens the blocked-word list (`HIVE_HUB_SKIN_BLOCKED_WORDS`) and signs the bundle. Session publishers must own the id prefix (their GitHub login); `hive/`, `me/` and `local/` are reserved. New versions start on channel `edge` at tier `community`. `201 {published, created:true, entry}`; identical republish `200 created:false`; different content under an existing `id@version` `409`; validation failure `422` | `pkg/hub/skinmarket.go` |
| `PUT` | `/api/marketplace/skins/{owner}/{slug}/rating` | Hub session + CSRF | Rate: body `{stars (1-5), review?}`; a later rating replaces the earlier one. `400` out-of-range stars or overlong review | `pkg/hub/skinmarket.go` |
| `PUT` | `/api/marketplace/skins/{owner}/{slug}/vote` | Hub session + CSRF | Vote up (one vote per account; the author may not vote for their own skin). Re-voting is a no-op | `pkg/hub/skinmarket.go` |
| `DELETE` | `/api/marketplace/skins/{owner}/{slug}/vote` | Hub session + CSRF | Remove the caller's vote | `pkg/hub/skinmarket.go` |
| `POST` | `/api/marketplace/skins/{owner}/{slug}/report` | Hub session + CSRF | File a moderation report `{version?, reason?}`. Three reports from distinct accounts hide the skin pending review (installs keep working with a warning); `{report, hidden}` | `pkg/hub/skinmarket.go` |
| `POST` | `/api/marketplace/skins/installs` | Spoke heartbeat bearer + `X-Hive-ID` | Batched usage report (S-34): `{installs:[{id, version}], active:[…], applies:[{id, version, ok, reason?}]}`. Installs count distinct hive ids; apply failures block channel promotion (S-35) | `pkg/hub/skinmarket.go` |
| `POST` | `/api/marketplace/skins/{owner}/{slug}/{version}/promote` | Author session or Hub admin | Move a version one channel up: `edge` → `candidate` (starts the 72-hour soak clock). `stable` is only reached by the hourly soak promotion job (`HIVE_HUB_SKIN_PROMOTION_PAUSED` pauses it) | `pkg/hub/skinmarket.go` |
| `POST` | `/api/marketplace/skins/{owner}/{slug}/{version}/yank` | Author session or Hub admin | Withdraw a version from new installs; existing installs keep working with a warning | `pkg/hub/skinmarket.go` |
| `POST` | `/api/marketplace/skins/{owner}/{slug}/{version}/moderate` | Hub admin | Moderation tool (S-37): body `{action}` = `approve` (clears hidden, curates), `feature`, `unlist`, `restore` or `yank` | `pkg/hub/skinmarket.go` |
| `POST` | `/api/marketplace/skins/{owner}/{slug}/takedown` | Hub admin | Hide every version of a skin | `pkg/hub/skinmarket.go` |
| `POST` | `/api/skins/mcp` | Public | The public, read-only skins MCP (RFC [#22969](https://github.com/hivecommons/hive/issues/22969) S-52) See [details](#post-apiskinsmcp). | `pkg/hub/skinmcp.go` |

For publish, rate, vote (including removing a vote), and report, the hub answers browser `OPTIONS` preflights from the exact origin in `HIVE_HUB_SKIN_STOREFRONT_ORIGIN` (default `https://docs.hivecommons.dev`). The preflight allows credentials and the `Content-Type` and `X-Hive-CSRF` headers. The write request needs the hub session cookie and the `X-Hive-CSRF` token from `GET /api/marketplace/skins/session`.

## Route details

Longer descriptions of the routes above, one sentence per line so branches that edit different sentences merge cleanly.

### POST /api/heartbeat

Heartbeat.
A request carrying `X-Hive-Activity-Update` is an activity-only update ([#15963](https://github.com/hivecommons/hive/issues/15963)): body `{"activity_update":{"hive_id","activity"}}`, the same per-hive bearer, accepted only for a hive already in the registry (`404` otherwise); it replaces the in-memory activity digest and nothing else, and the signed response carries `ok`, `activity_etag` and `activity_events_ack` (the highest activity event sequence number the hub holds for the hive, [#15964](https://github.com/hivecommons/hive/issues/15964)); full heartbeat responses carry it too.
A full heartbeat may carry `protocol: {version, features}`; while `HIVE_HUB_HEARTBEAT_PROTOCOL` is on the response answers with `protocol: {version, accepted, ignored, unsupported_version?}`, and a heartbeat without it is answered unchanged ([#19237](https://github.com/hivecommons/hive/issues/19237)).
A full heartbeat may carry `provider_headroom` ([#26148](https://github.com/hivecommons/hive/issues/26148), RFC #5691 slice 2): per-provider capacity readings as RFC #5698 limit windows (`{provider, pool_key, pool_source, available, limits[]{kind, percent_used, pct_remaining, resets_at, scope, duration_mins}, captured_at, stale, error_cause}`),
keyed by quota-pool identity (operator `pool_id`, else the credential path the spoke's probe reads, else provider-only).
Omission preserves the hub's stored readings; the hub aggregates them by pool at `GET /api/saas/admin/fleet-headroom` and withholds them from the public registry copy.
A full heartbeat may carry `github_app_budget` ([#26148](https://github.com/hivecommons/hive/issues/26148), RFC #5691 slice 3): the GitHub App installation rate-limit reading (`{app_id, app_slug, installation_id, installation_rate_limit_remaining, limit, reset_at, captured_at}`) from the spoke's passive core-bucket snapshot, reported only by a spoke that authenticates as an App installation.
Omission preserves the hub's stored reading; the hub aggregates by App/installation at `GET /api/saas/admin/fleet-app-budget` and withholds the reading from the public registry copy.
A full heartbeat may carry `image_digest` ([#26127](https://github.com/hivecommons/hive/issues/26127)): the registry digest of the image the spoke's pod actually runs (pod status `containerStatuses[].imageID`, read in-cluster with the spoke's own service account; empty on spokes too old to report it, without pod-read RBAC, or not in-cluster).
The hub validates the value as a closed `sha256:` shape — a truncated or hostile value is emptied and read as no-signal, never as drift — and uses it for digest-based switch settlement and the digest-verifiable channel verdict delivered back on the heartbeat policy (`channel_digest_verdict` `verified`/`drifted` plus `channel_digest_reason` when drifted, empty for every unknown state).
See [release-channels.md](../release-channels.md)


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


### GET /api/hub/activity

Read-only hub-wide activity view ([#15951](https://github.com/hivecommons/hive/issues/15951), RFC [#15861](https://github.com/hivecommons/hive/issues/15861)) merged from each spoke's heartbeat `activity` digest, held in hub memory only.
Authorization is per user and per hive before aggregation: hub admins see every registered hive; everyone else only hives they own or hold an unexpired grant for; anonymous → `401`.
Returns `hives[]` (`hive_id`, `name`, `status` `ok`/`stale`/`not_reporting`/`missing`, `reporting`, `stale` once the block is older than two heartbeats,
`last_heartbeat`, `received_at`, `generated_at`, `totals` — `items`, `by_stage`, `by_modifier`, counting private and truncated items too — `truncated` and `events_dropped`),
`items[]` (`hive_id`, `repo`, `n`, `kind`, `title`, `author_kind`, `stage`, `stage_n`, `since`, `mods`, `private`) ordered needs-human/needs-decision, stalled,
furthest stage, oldest, a response-level `truncated` (cap 2000), and `events[]` ([#15964](https://github.com/hivecommons/hive/issues/15964): `hive_id`,
`received_at`, `seq`, `type` `opened`/`stage`/`merged`, `repo`, `n`, `kind`, `title`, `from`, `stage`, `at`, `private`), oldest first, from a fleet-wide in-memory ring of at most 1,000 events,
none held longer than 24 hours (ageing out is not counted in `events_dropped`;
when full, the oldest event of the hive holding the most events is dropped, counted in that hive's `events_dropped`, so one hive cannot evict the others' events).
Events are filtered per user and per hive exactly like items, before aggregation, so an event for a hive the viewer cannot see is never delivered; `mod`/`author_kind` filters keep only events whose item is still on the hive's board.
A spoke block carries at most 200 events; drops are disclosed per hive as `events_dropped`.
New events change the `ETag`.
Each digest carries at most 100 items by default and never more than the 250-item hub ceiling; private-repository items appear only when the spoke opts in.
Filters: `hive`, `repo`, `stage`, `mod`, `author_kind`, `q` (title substring or `#<n>`), each ≤ 200 characters (else `400`).
`ETag` + `If-None-Match` → `304`; `Cache-Control: private, no-cache`, `Vary: Cookie, Authorization`.
No actions


### POST /api/hub/selfservice/hives

Register a self-hosted hive: body `{name, org, repos[], dashboard_url, is_public}`, where `is_public` is optional and omitted means public (send `false` to register a private listing); the ID is `byo-<github login>--<name>` (the double hyphen keeps IDs unambiguous, since logins contain hyphens but never `--`).
Proves `permissions.admin` on every `owner/name` repo with the caller's own stored GitHub token (`403` naming the refused repo, nothing stored); `400` invalid or reserved name, a login that contains `--` or starts or ends with `-`, bare-org or `.`/`..` repo, or non-`https`/private `dashboard_url`;
`409` ID already registered; `429` over `HIVE_HUB_SELFSERVICE_MAX_PER_USER` (enforced again under the store lock, so concurrent registrations cannot exceed it).
`201 {hive, key, hub_url, snippets{docker_compose, podman, kubernetes}}`: the raw key appears here once and only its hash is stored.
`404` while the flag is off


### POST /api/hub/v1/registrations

Register a self-hosted hive as a resource ([#18642](https://github.com/hivecommons/hive/issues/18642)): the same body, proof and refusals as `POST /api/hub/selfservice/hives` (including `429` over `HIVE_HUB_SELFSERVICE_MAX_PER_USER`),
except that a repo list over `HIVE_HUB_SELFSERVICE_MAX_REPOS` answers `413 {error, limit: "max_repos", max_repos}` instead of `400`, and `X-Hive-Proof-Method: github-user-token` picks the per-request token proof (`400` listing `proof_methods` when the hub does not offer it;
`403 {error, proof_method, reason, repo, required_scopes, granted_scopes}` when it fails).
`201 {registration, key, hub_url, snippets}` with `Location` and a strong `ETag` header; `registration` is the legacy view plus `etag` and `repo_proofs[{repo, checked_at}]` (when the owner's admin permission on each repo was last proven).
The raw key appears once.
`404` while `HIVE_HUB_SELFSERVICE_REGISTRATION` is off


### PATCH /api/hub/v1/registrations/{id}

Owner only, by hub session (a registration key is not accepted here; see the `sync-repos` row below): change `repos` and/or `dashboard_url` in place with the heartbeat key kept valid ([#18642](https://github.com/hivecommons/hive/issues/18642)).
Body: `repos` is a full list (replacement) or `{add[], remove[]}`; `dashboard_url` is an `https` URL or `""` to clear it.
`If-Match` is required: `428` when absent, `412` carrying the current `ETag` when stale (checked before any GitHub call and again under the store lock).
Only added repos are proven (`403` naming the first refused repo, nothing applied); kept repos keep their proof time and removed repos lose theirs.
Owners prove repos in `pending_proof` by adding them here.
`org`, the owner, the ID and the keys are not editable: a body naming `org` or any other field is `400`, as is a list that would leave no repo.
Over `HIVE_HUB_SELFSERVICE_MAX_REPOS` is `413 {error, limit: "max_repos", max_repos}`.
Removing a repo the registration does not list is ignored; an edit that changes nothing answers `200` with the current `ETag` and does not bump the revision.
`200 {registration}` with the new `ETag`; the key never appears.
`404` for a missing hive, another user's hive and a hub admin who does not own it; `404` while `HIVE_HUB_SELFSERVICE_REGISTRATION` is off


### POST /api/mail/inbound

One parsed mail delivery from hive-mx (`pkg/mailin/wire.Delivery`): JSON, or `multipart/form-data` for a large files delivery, routed by the `X-Hive-Mail-Delivery`, `X-Hive-Mail-Kind` and `X-Hive-Mail-Recipient` headers (at most 48 MiB, `HIVE_HUB_MAIL_MAX_BODY_BYTES`, this route only; without the headers, JSON of at most 8 MiB).
The body is spooled to disk, never held whole in memory.
The hub matches the recipient host to a hosted hive, signs the body byte for byte with that hive's relay key (`X-Hive-Relay-Timestamp`, `X-Hive-Relay-Signature-256` bound to `X-Hive-Relay-Delivery`) and forwards it to the spoke's `/api/meetings/invites`,
`/api/inbox/email`, `/api/meetings/calendar-emails/proof` or `/api/inbox/email/report` (a refusal report, [#18699](https://github.com/hivecommons/hive/issues/18699)) by `kind`,
behind the webhook relay's private-address guard and without following redirects.
A files delivery that is multipart or larger than one piece (`HIVE_HUB_MAIL_CHUNK_BYTES`, 768 KiB) goes to `/api/inbox/email/chunk` in signed pieces instead ([#18564](https://github.com/hivecommons/hive/issues/18564)).
Stores nothing once relayed; logs the delivery id only.
`202` delivered; `400` invalid delivery; `404` no such hive; `413` too large; `422` the spoke refused it (permanent); `502`/`503` hive not reachable yet or unavailable (hive-mx asks the sender to retry)


### POST /api/skins/mcp

The public, read-only skins MCP (RFC [#22969](https://github.com/hivecommons/hive/issues/22969) S-52): stateless JSON-RPC 2.0, one request per POST, no SSE, no session, notifications acknowledged, `GET` → `405` with `Allow: POST`, request bodies capped at 64 KiB, no credential read or accepted.
Four read-only tools over the marketplace catalogue above: `skins_catalogue` (list/search with `sort`, `surface`, `ff`, `tag`, `channel`, `q`, `page`),
`skins_detail` (`owner`, `slug`: versions, channels, tier, rating, remix tree, per-version digest and signature), `skins_reviews` (ratings and reviews) and `skins_get` (`owner`,
`slug`, `version`: the published document with its digest, channel and tier;
bundles over the 256 KiB text cap are refused with the HTTP URL to fetch instead).
Results are scrubbed, envelope-wrapped, marked `untrusted_content` (community-authored) and capped like the admin MCP's.
No write tools exist on this surface
