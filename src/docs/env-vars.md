# Environment variable reference

Use this reference after choosing **which process reads the variable**. Set
server variables in the deployment's environment/Secret configuration, not in
an agent terminal. Hosted owners ask the hub/deployment administrator for
environment changes; dashboard config controls are separate.

Unless a row explicitly describes per-request reads or live reload, arrange a
service restart after changing its launch environment. Some settings are
consumed only at boot or agent-session creation; a dashboard reload is not a
process restart. Never print token or private-key values while diagnosing them.

## Choose the right scope

| Your task / access | Start here |
|---|---|
| Operate the spoke or hub process (deployment admin) | [Core runtime](#core-hive-runtime), then [Hub/SaaS/backups](#hub-saas-alerts-and-backups) for hub-only values |
| Rotate dashboard access (deployment admin and affected clients) | [Token generation/rotation](#generating-and-rotating-hive_dashboard_token) and [precedence](#precedence-dashboardauth_token-dashboard_auth_token-hive_dashboard_token) |
| Change container/proxy behavior (deployment admin) | [Entrypoint/proxy knobs](#deployment-entrypoint-and-proxy-knobs); read the [credential-injection refusal](#proxy-credential-injection) before enabling it |
| Configure inference or CLI launch (operator/deployment admin) | [Inference/backends](#inference-cli-backends-and-agents), [launch controls](#backend-launch-controls), [Linear integration](#linear-agent-integration) |
| Configure Crux durable lanes or Hive's optional participant | [Crux durable lanes](#crux-durable-lanes): separate Crux server and Hive launch environments |
| Understand a value already present in an agent terminal | [Inside an agent session](#inside-an-agent-session): **Hive-injected metadata, not operator knobs** |
| Configure a local contributor/client command | [Contributor relay/helper scripts](#contributor-relay-and-top-level-helper-scripts) |
| Understand platform-provided metadata (cluster admin) | [Kubernetes/platform variables](#kubernetes-downward-api-and-platform-variables): normally injected by the platform |
| Look up a proposed integration | [Credly](#credly-badge-integration-proposed--not-implemented): **not implemented; setting these does nothing** |
| Maintain or audit the reference (developer) | [Keeping it current](#keeping-this-reference-current), not deployment instructions |

The same name may be passed from a server into a client or agent, but that does
not make its meaning global. Follow the row's scope and precedence. In
particular, `HIVE_DASHBOARD_COOKIE` is client-only and `HIVE_DASHBOARD_BIND`
belongs to the legacy Node dashboard, not the current Go listener.

**Vocabulary:** PAT = personal access token; JWT = JSON Web Token; OIDC =
OpenID Connect; JWKS = JSON Web Key Set (public verification keys); CSP =
Content Security Policy; SSRF = server-side request forgery (making a server
reach an unintended destination); OCI means Oracle Cloud Infrastructure in
object-storage settings and Open Container Initiative for image formats;
OTLP = OpenTelemetry Protocol.

**Provenance:** this reference is maintained from Go source, deployment
manifests and helper scripts. Code is authoritative. `hive.yaml` can expand
arbitrary `${NAME}` placeholders, but only the listed variables have built-in
behavior. [Maintenance limitations](#keeping-this-reference-current) still apply.

## Core `hive` runtime

| Variable | Required | Default | Purpose |
|---|---:|---|---|
| `HIVE_CONFIG` | No | `/etc/hive/hive.yaml` | Default config path used before the `--config` flag is parsed; an explicit `--config` outranks it, so `entrypoint.sh` also appends `--config "$HIVE_CONFIG"` to the launch argv when it is set ([#4973](https://github.com/hivecommons/hive/issues/4973)). The dashboard also uses it when reporting config provenance — which is why the two must not disagree. |
| `HIVE_MODE` | No | spoke/dashboard mode | Set to `hub` to run the hub server instead of the spoke dashboard. |
| `HIVE_HUB_PORT` | No | `3001` | Hub listen port when `HIVE_MODE=hub`. |
| `HIVE_RELAY_IMAGE` | No | set by the release workflow; unset in images built elsewhere | The small `hive-relays` image (`repo@sha256:` reference) the hive image was built with; read in `src/crux/kubejob/relays.go` for the `hive-relays` init container of Kubernetes sandbox Jobs ([#22883](https://github.com/hivecommons/hive/issues/22883)). Used only when `sandbox.job.relay_image` is unset and the reference's repository is the running hive image's plus `-relays`; otherwise the hive image itself supplies the relays. See [sandbox-isolation.md](sandbox-isolation.md). |
| `HIVE_TRACKER_CHECK_STUCK_AFTER` | No | `2h` | Go duration a required check may stay queued or in progress before the activity monitor calls it **stuck** instead of running (`ci_activity.checks_stuck`, the `CI stuck · …` caption and the *waiting on required checks stuck* blocker). Read on every tracker build; an unparsable or non-positive value falls back to the default. |
| `HIVE_SINGLETON_LOCK` | No | `/var/run/hive-metrics/hive.singleton.lock` when available, otherwise OS temp dir | Overrides the process singleton lock path. Set exactly `off` only for local development where duplicate processes are intentional. |
| `HIVE_GITHUB_TOKEN` | Required unless GitHub App auth is configured | none | Main PAT fallback for `github.token`; also used by fleet/stat fallback paths and some deployment manifests. Missing PAT scopes surface as request-time 403s — see [Required PAT scopes](github-app-setup.md#personal-access-token-pat-scopes). |
| `GH_APP_KEY_FILE` | No | configured `github.key_file`, then `/data/gh-app-key.pem` or `/secrets/gh-app-key.pem` in provisioned paths | GitHub App private-key file fallback. |
| `DASHBOARD_AUTH_TOKEN` | No | none | Dashboard shared-token **value** used by Kubernetes/provisioned deployments; read before `HIVE_DASHBOARD_TOKEN` when `dashboard.auth_token` is empty. Same format rules as `HIVE_DASHBOARD_TOKEN` — see [Generating and rotating `HIVE_DASHBOARD_TOKEN`](#generating-and-rotating-hive_dashboard_token). |
| `HIVE_DASHBOARD_TOKEN` | No | none | Dashboard/API shared-token fallback and default `hivectl --token-env` variable. See [Generating and rotating `HIVE_DASHBOARD_TOKEN`](#generating-and-rotating-hive_dashboard_token). |
| `HIVE_DASHBOARD_COOKIE` | No | none | **Client-side only** - read by `hivectl tui`, never by the server. Cookie header value (e.g. `hive_session=...`) carrying a per-user session, for hives that do not accept the shared token: hub-hosted ones, and spokes with an `authorized_users` allowlist. See [hivectl.md, Credentials](hivectl.md#credentials). |
| `HIVE_DASHBOARD_BIND` | No | `127.0.0.1` for the legacy `dashboard/server.js` | Legacy Node dashboard listen address. Leave unset for loopback-only binding; set `HIVE_DASHBOARD_BIND=0.0.0.0` only when an authenticated reverse proxy or equivalent network control protects the unauthenticated legacy control endpoints. |
| `HIVE_BUZZSAW_URL` | No | unset (panel off) | Base URL of a running [Buzzsaw](https://github.com/hivecommons/buzzsaw) `serve` (for example `http://127.0.0.1:8088`). Setting it turns on the read-only Buzzsaw CI panel in the Throughput section; unset, the panel shows a disabled message and makes no outbound call. Must be an http or https URL. See [Buzzsaw CI panel](buzzsaw-panel.md). |
| `HIVE_BUZZSAW_REPO` | No | `hivecommons/hive` | Repository the Buzzsaw panel reads, as `owner/name`. |
| `HIVE_BUZZSAW_BRANCH` | No | `v6` | Base branch passed to Buzzsaw so only PRs targeting it count. |
| `HIVE_BUZZSAW_REFRESH` | No | `10m` | Go duration between Buzzsaw refreshes (minimum `1m`; a smaller or invalid value keeps the default). A failed refresh waits one full interval before retrying. |
| `HIVE_AUTHORIZED_USERS` | No | none | Comma-separated direct-route dashboard allowlist, with optional `user:role` entries. Used when `dashboard.authorized_users` is empty. |
| `HIVE_SKINS_DIR` | No | `/data/skins` | Overrides the directory of the spoke's local skin library (RFC [#22969](https://github.com/hivecommons/hive/issues/22969)): the skin documents the owner imports through `POST /api/skins/import`, stored immutable per version. Point it at a scratch directory to test skin imports without touching the `/data` volume. |
| `HIVE_PROVISIONED_AT` | No | unset | RFC3339 timestamp the hub's provisioner stamps into the spoke (claim time, else creation time) when the hive is hub-provisioned. The dashboard derives the first-time reclaim countdown deadline from it plus the 24-hour setup window; unset means the hive was not hub-provisioned and no countdown renders. |
| `HIVE_RECLAIM_DEADLINE` | No | unset | RFC3339 timestamp that overrides the provisioned-at-plus-window deadline for the first-time reclaim countdown. Server-authoritative: the spoke renders the timer only from a valid value and never guesses a deadline client-side. |
| `HIVE_GITHUB_ETAG_CACHE_MAX_MB` | No | `github.etag_cache_max_mb`, else `128` | Memory cap, in MiB of gzip-compressed bodies, for the GitHub conditional-request (ETag / `304`) response cache shared by every GitHub client in the process. Wins over the YAML key; `1`–`2048`, `0` means the default. Raise it when **Debug → GitHub API budget → ETag cache** sits at the cap and the hit rate slides — evicted bodies turn free `304`s back into charged fetches. See [Conditional requests](github-app-setup.md#api-quota-conditional-requests-and-post-reset-pacing). |
| `HIVE_GITHUB_ETAG_CACHE_MAX_ENTRIES` | No | `github.etag_cache_max_entries`, else `8192` | Entry cap for the same cache, whatever the bodies' size. Wins over the YAML key; `0` means the default. |
| `HIVE_GITHUB_UNREACHABLE_THRESHOLD` | No | `github.unreachable_threshold`, else `3` | Consecutive failed governor ticks (about 2 minutes apart) on which GitHub cannot be reached or an installation token cannot be minted before the dashboard shows the "GitHub unreachable, scans paused" banner and `/api/status` carries `githubReachability`. Wins over the YAML key; values below `1` are ignored. |
| `HIVE_SELF_AUTHORIZATION_HOLD` | No | `github.self_authorization_hold` / `project.repo_policies[].self_authorization_hold`; when all are unset, default `true` through ACMM L5 and `false` at ACMM L6 (Autonomous) | Process-level override for the #5117 self-authorization hold. Set `false` to let this hive skip and release self-authorization holds for every repo while preserving unrelated human holds; set `true` to keep the hold enabled even at L6. |
| `HIVE_SELF_EXPERIMENTS_OPT_IN` | No | unset (off) | Opts this hive in to receiving hub-delivered Hive-self feature-flag assignments over heartbeat (`pkg/hub/spoke/self_experiment_flags.go`). Only the exact string `true` enables it; `1`, `yes`, `on` and any other value leave it off. Consent is local: the hub cannot opt a spoke in. Unsetting it withdraws the flags on the next heartbeat. Separate from the Experiment Lab/governor settings. |
| `HIVE_REPORTER_TRUST_HOLD` | No | `github.reporter_trust_hold` / `project.repo_policies[].reporter_trust_hold`; when all are unset, follows `project.issue_filter.reporter_trust.enabled` | Process-level override for the #9665 reporter-trust hold (a PR whose rationale traces to an issue from an untrusted reporter is held at every ACMM level). When set, the dashboard toggle and per-repo overrides are locked and say so. |
| `HIVE_REPO` | No | none | Bootstrap shortcut in `owner/repo` form; fills `project.org`, `project.repos`, and `project.primary_repo` if missing. |
| `HIVE_RELEASE_SENTINEL_ENABLED` | No | `release_sentinel.enabled` (default `false`) | Process-level override for the opt-in release sentinel ([#9585](https://github.com/hivecommons/hive/issues/9585)). `true`/`1`/`on`/`yes` turns it on and `false`/`0`/`off`/`no` turns it off regardless of config; any other value leaves the config in charge. See [release-sentinel.md](release-sentinel.md). |
| `HIVE_RELEASE_SENTINEL_RETAG_ENABLED` | No | `release_sentinel.retag_enabled` (default `false`) | Process-level override for the release sentinel's separate retag opt-in ([#9585](https://github.com/hivecommons/hive/issues/9585)): when on, the hive moves the `v<version>` tag to a merged, marked fix PR's merge commit with one leased, atomic tag push. Same values as `HIVE_RELEASE_SENTINEL_ENABLED`. It never turns retagging on while the sentinel itself is off. See [release-sentinel.md](release-sentinel.md#retag-after-merge). |
| `HIVE_SCANNER_BUSY_BRANCH_MINUTES` | No | `60` | Busy-branch window for the repair queues ([#18488](https://github.com/hivecommons/hive/issues/18488)). A red or conflicted PR the hive App did not open is listed as "suggest, do not push" instead of as a push target while its head is younger than this many minutes or a claim by another worker covers the PR or a linked issue; the agent posts the fix as one suggestion comment for the worker to apply as its own signed commit. Whole minutes; unset, unparsable or non-positive values keep `60`. |
| `HIVE_RELEASE_FEED_INTERVAL` | No | `governor.release_feeds.interval_s`, else `15m` | Poll interval of the release-feed watcher ([#18494](https://github.com/hivecommons/hive/issues/18494)) as a Go duration. An explicit `interval_s` wins over it; never below `1m`. Invalid or non-positive values fall back to `15m`. See [release-feeds.md](release-feeds.md). |
| `HIVE_RELEASE_FEED_COOLDOWN` | No | `governor.release_feeds.cooldown_s` / per-agent `cooldown_s`, else `1h` | Default minimum gap between two release-feed kicks of one agent, as a Go duration. The YAML keys win over it. See [release-feeds.md](release-feeds.md#cooldown). |
| `HIVE_ATTRIBUTED_CLOSED_PR_LOOKBACK` | No | `14d` | Bounds the per-repo closed-PR attribution scan that feeds dashboard outcome/rework metrics during PR enumeration. The scan lists closed PRs sorted by `updated_at` descending, stops when results are older than this window, and also stops after five pages so large repositories are never walked from history on every governor tick. Values accept Go durations such as `336h`, or day counts such as `14`/`14d`; invalid or non-positive values fall back to `14d`. Each scan's attributed PRs are also written to the attributed PR history (`/data/attributed-pr-history.json`), so a PR stays in the PRs-by-model and Most effective models windows after this scan stops listing it, and across restarts. |
| `HIVE_ATTRIBUTED_PR_BACKFILL_LOOKBACK` | No | `30d` | How far back, by PR creation, the one-time backfill of the attributed PR history walks each repo's closed PRs (newest first). It runs once per repo when the history is new, spends at most two list pages and five rework measurements per enumeration pass across all repos and only while the GitHub API budget is normal, resumes from its saved cursor after a restart, and makes no calls once complete. Until it finishes, windows that reach past the live scan's lookback report `closed_prs_partial`. Same value syntax as `HIVE_ATTRIBUTED_CLOSED_PR_LOOKBACK`. |
| `HIVE_LEVEL` | No | config/pack value | ACMM level bootstrap/override used by hosted flows and the entrypoint pack selection. |
| `HIVE_ID` | No | config or generated id | Stable hive/spoke identifier override; passed through to launched agents. |
| `HIVE_CLUSTER_ID` | No | config or hub-provisioned value | Hosted cluster identifier override. |
| `HIVE_HUB_URL` | No | `hub.url` from config | Hub URL override for spoke heartbeats/registration. On the hub it is also the last environment variable consulted in the hub public-origin chain (see `HIVE_HUB_PUBLIC_URL`). |
| `HIVE_MIRROR_HUB_URL` | No | unset (no mirror) | Base URL of a **second hub** that receives a report-only copy of every heartbeat the primary hub accepts ([#18060](https://github.com/hivecommons/hive/issues/18060), [#18148](https://github.com/hivecommons/hive/issues/18148); `pkg/hub/spoke/heartbeat_mirror.go`). Must be an absolute `http(s)` URL and must differ from the primary hub. The copy leaves out the dashboard token hash, the App and webhook key fingerprints, authentication error text, the signed-in user list and the activity digest. The mirror's response is never applied: config, credential, upgrade, restart, breaker, access-list and visibility fields from it are counted and ignored, and logged at most once per hour as `mirror_hub_response_ignored` (field names only). A mirror failure never affects the primary heartbeat, liveness or the hive. Status appears in `GET /api/health/deep` under `hub_heartbeat.mirror` (host only). Read per beat; no restart needed. |
| `HIVE_MIRROR_HUB_HEARTBEAT_KEY` | Required when `HIVE_MIRROR_HUB_URL` is set | none | Per-hive heartbeat key the **mirror** hub issued (its **Register your own hive** form, or an operator-minted key). Sent only to the mirror. The primary `HIVE_HEARTBEAT_KEY` is never offered to a mirror: with the URL set and this unset, nothing is sent and `hub_heartbeat.mirror.last_error` says so. Never logged. |
| `HIVE_MIRROR_HUB_HIVE_ID` | No | the primary `hive_id` | Overrides `hive_id` on the mirrored copy only, for a mirror hub that knows this hive under another id (for example its self-service `byo-<login>--<name>` id). |
| `HIVE_MIRROR_HUB_TIMEOUT` | No | `5s` | Timeout for one mirror POST, Go duration syntax. Deliberately shorter than the primary heartbeat budget; a slow mirror misses a beat rather than holding a goroutine. Invalid or non-positive values keep the default. |
| `HIVE_SHARED_AGENT_POOL_ENABLED` | No | `false` | Spoke opt-in for Hub-coordinated CLI session sharing. Requires an in-process runtime and a Hub link; each Hive keeps its own workspace, UID, credentials, and tmux session. Idle CLI sessions are terminated after turns to return the global slot. |
| `HIVE_SHARED_AGENT_POOL_MAX_SESSIONS` | No | `0` (disabled) | Hub-side maximum number of live CLI session leases. Set to `1` to serialize agent sessions across participating Hives. |
| `HIVE_SHARED_AGENT_POOL_MAX_PER_HIVE` | No | `0` (no per-tenant cap) | Hub-side maximum number of live CLI session leases a single Hive may hold. Set below `HIVE_SHARED_AGENT_POOL_MAX_SESSIONS` on multi-tenant hosts so one tenant cannot take every slot and renew them indefinitely. A Hive at its cap gets `409` without taking a FIFO position. |
| `HIVE_SHARED_AGENT_POOL_LEASE_SECONDS` | No | `90` | Hub-side lease expiry in seconds. Values below 30 or invalid values use the 90-second default. Spokes renew active leases every 20 seconds and tolerate transient renewal failures for 60 seconds after the last successful renewal before terminating the CLI session; a `404` (lease reclaimed by the Hub) terminates it immediately. |
| `HIVE_NPS_ENABLED` | No | `hub.nps_enabled`; when both are unset, on for hosted spokes (`hub.hive_type: hosted`) and off otherwise | Turns the dashboard NPS feedback prompt on or off. Accepts `1/true/yes/on` and `0/false/no/off`; other values are ignored. Responses are forwarded over the spoke's hub link or, for a standalone hive with a relay configured, to the NPS relay, never to anyone else. See [NPS feedback prompt](nps.md). |
| `HIVE_NPS_RELAY_URL` | No | `hub.nps_relay_url`; empty (relay disabled) | Base URL of the NPS relay for standalone hives (the hivecommons relay is `https://docs.hivecommons.dev/api/nps`). A spoke with NPS enabled and no hub link self-registers a generated Ed25519 key at `<url>/register` and POSTs signed responses here, with no token to configure; a hub pulls from `<url>/pending` and acks at `<url>/ack`. Must be `https` (plain `http` only to a loopback host). See [NPS feedback prompt](nps.md#standalone-hives-the-nps-relay). |
| `HIVE_NPS_RELAY_PULL_SECRET` | No | `hub.nps_relay_pull_secret`; empty | Secret, hub only. Authenticates the hub's periodic pull from the NPS relay. Without it (or without a relay URL) the hub does not pull. Never logged. |
| `HIVE_NPS_GA4_MEASUREMENT_ID` | No | empty (no GA4 tag) | GA4 measurement ID (`G-…`) for the hosted dashboard's NPS prompt. When set, the Go server and the proxy widen the CSP to allow `gtag.js` from the same source, so the two never disagree ([nps.md](nps.md)). |
| `HIVE_EFFECTIVE_MODELS_CONCENTRATION` | No | `0.8` | Share above which an effective-models row is flagged as resting on one contributor or one run configuration. Parsed as a float in `(0.5, 1]`; anything else falls back to `0.8` (`src/pkg/dashboard/effective_models_evidence.go`). |
| `HIVE_HUB_TASK_STATUS_PUSH` | No | `hub.task_status_push`, default `true` | Enable the separate spoke task-status push loop. Accepts `1/true/yes/on` or `0/false/no/off` (case-insensitive); empty/invalid values fall back to config. Read at startup; restart after changing. Core heartbeat and hub-managed upgrade/config delivery remain enabled. |
| `HIVE_HUB_TUNNEL_DISABLED` | No | unset | Hub only. Set to `1` to refuse spoke tunnels (`GET /api/tunnel`) and the `/h/<hive-id>/...` proxy. Read at startup. See [register-self-hosted-hive.md](register-self-hosted-hive.md). |
| `HIVE_HUB_TUNNEL_DASHBOARD_DOMAIN` | No | unset (off) | Hub only. Domain under which a tunnelled hive's dashboard is served, one host per hive: `https://<hive-id>.<domain>/`. Needs a wildcard DNS name and certificate pointing at the hub. Refused (logged, feature off) if it is an IP address, shares the hub's registrable domain, or would receive the hub session cookie. Read at startup. See [register-self-hosted-hive.md](register-self-hosted-hive.md). |
| `HIVE_HUB_TUNNEL_MAX_BYTES_PER_SEC` | No | unset (`8388608`, 8 MiB/s) | Hub only. Per-hive cap on tunnel traffic, applied to each direction separately, in bytes per second. Unset, `0` or non-numeric (logged as ignored) uses the default; a negative value turns the cap off (unlimited); a positive value below `4096` is raised to `4096`. Traffic over the cap is slowed, not dropped, and logged as a `tunnel_limited` audit event (at most one per interval per hive, with a running count). Read at startup. |
| `HIVE_HUB_TUNNEL_MAX_STREAMS` | No | unset (`64`) | Hub only. Per-hive cap on concurrent tunnelled requests. Unset, `0`, negative or non-numeric uses the default; there is no unlimited setting. Requests over the cap fail with a 502 and a `tunnel_limited` audit event. Read at startup. |
| `HIVE_HUB_PUBLIC_URL` | No | compiled fallback `https://hive.hivecommons.dev` (`defaultHubPublicURL`, `src/pkg/hub/saas_auth.go`) | Hub canonical public origin used to derive OAuth/OIDC callback URLs, hub Open Graph/notification links, same-origin checks, and the registrable-domain scope for hub SSO cookies (`HIVE_HUB_SESSION_COOKIE_DOMAIN` can narrow it). Public hub operators should set this to `https://hive.hivecommons.dev` for the cutover; leave the legacy value only while deliberately serving the redirect hostname. **Changing the registrable domain here signs users out of every first-party sibling product left on the old one** — the `hive_hub_user` cookie is scoped to this URL's registrable domain and a browser will not send it anywhere else. See [Moving a public hostname](hivecommons-migration.md#moving-a-public-hostname). |
| `HIVE_REGISTRY_ORIGIN` | No | `https://hive.hivecommons.dev` | Contributor side (`just contribute-setup`). Origin of the hub registry the recipe queries (`/api/saas/my-hives`, `/api/registry`). A tunnel relay URL the registry offers (`tunnelContributeUrl`) is trusted only on this origin, so a hub whose `HIVE_HUB_PUBLIC_URL` is not the default must be matched here (for example `export HIVE_REGISTRY_ORIGIN=https://hub.example.com`). Your GitHub token is sent to this origin, so set it only to a hub you trust. |
| `HIVE_HUB_SPOKE_DOMAIN` | No | compiled fallback `hive.hivecommons.dev` (`defaultHubSpokeDomain`, `src/pkg/hub/saas_auth.go`) | Parent domain used for hub-provisioned spoke ingress hostnames (for example `<hive-id>.<domain>`). Kept separate from `HIVE_HUB_PUBLIC_URL` because the wildcard spoke domain may differ from the hub's own hostname. |
| `HIVE_HUB_CUSTOMERS_TRUSTED_HIVES` | No | empty (no hive receives customer data) | Hub only. Comma-separated hive IDs of the project's own hives, the only hives inside the hub's customer-data trust domain. `POST /api/customers/match` answers every other hive with an empty match list, whatever its `customers.hub_import.enabled` says and whatever consent a person recorded for it. Invalid IDs are dropped; at most 100. Read per request. See [Customer profile sharing](hub-deployment.md#customer-profile-sharing). |
| `HIVE_HUB_CUSTOMER_STORE` | No | ignored | Hub only. **Retired ([#20150](https://github.com/hivecommons/hive/issues/20150)).** The hub CRM fields (name, organization, country, affiliation, Slack id, notes, the profile location and bio, the top-repo cache, the identities) and the customer consent records live in `/data/saas/colony.db`, the only hub customer store. Any value here, `json` and `shadow` included, is logged at boot and colony is used. A hub that ran on another mode imports and verifies every user on its first boot, then keeps `users.migrated` and `consents.migrated` copies (never deleted, scrubbed of deleted users); `hive colony export --format hive-hub-json` writes the JSON back out. A `colony.db` that is unreadable, from a newer release, or still locked after `HIVE_HUB_CUSTOMER_STORE_LOCK_WAIT` leaves the hub serving the user JSON with customer writes refused, and the file untouched. See [Hub CRM on the colony store](hub-deployment.md#hub-crm-on-the-colony-store). |
| `HIVE_HUB_CUSTOMER_STORE_LOCK_WAIT` | No | `2m` | Hub only. Go duration the hub keeps retrying, with doubling backoff, to open a `colony.db` another process has locked at boot, such as the old pod during a handover ([#20103](https://github.com/hivecommons/hive/issues/20103)). Each retry is logged; after the wait it falls back to `json`. `0` means one attempt. Invalid or negative values use the default with a warning. Read at boot. |
| `HIVE_HUB_CUSTOMERS_ORG_DOMAINS` | No | empty (no organization is derived from an email domain) | Hub only. Comma-separated `domain=Organization` pairs, for example `ibm.com=IBM,redhat.com=Red Hat`, naming the email domains that count as an organization's for the customer match answer ([#19306](https://github.com/hivecommons/hive/issues/19306)). A person with no organization on the hub whose email is on a listed domain, or a subdomain of one, is labeled with that organization (`email_domain`) for the hives they hold a grant on. Free-mail and code-host domains are refused even if listed; any unlisted domain is dropped. The email and the domain never cross. Read per request. See [Decision change](design/customers-hub-consent.md#decision-change-2026-11-19). |
| `HIVE_HUB_AFFILIATION_COLONY_GITDM` | No | `true` | Hub only. Matches each user's public github.com login against the public cncf/gitdm files, on the hub, for the admin Users table Affiliation (`colony:gitdm`). Sends nothing about anyone; emails are never used. Accepts `1/true/yes/on` and `0/false/no/off`; other values keep the default. Read per refresh. See [Hub affiliation from colony](telemetry.md#hub-affiliation-from-colony). |
| `HIVE_HUB_AFFILIATION_COLONY_GITDM_REFRESH` | No | `24h` | Hub only. How long a loaded gitdm snapshot is used before its files are revalidated (ETags). Go duration; values below `1h` or invalid use the default. |
| `HIVE_HUB_AFFILIATION_COLONY_DEVSTATS` | No | `false` | Hub only. Sends each user's public github.com login, and nothing else, to CNCF DevStats during the daily affiliation refresh, for their CNCF contribution count (`colony:devstats`). Listed in [telemetry.md](telemetry.md#hub-affiliation-from-colony). |
| `HIVE_HUB_AFFILIATION_COLONY_DEVSTATS_HOURLY_LIMIT` | No | `30` | Hub only. devstats lookups across all users in one hour. Values above `120` are capped; invalid or below `1` use the default. |
| `HIVE_HUB_LFX_INSIGHTS_ENABLED` | No | `false` | Hub only. Turns on LFX Insights as a source for the daily affiliation refresh ([#20878](https://github.com/hivecommons/hive/issues/20878)): contribution totals and roles from the contributor leaderboards of the listed projects, matched against the user's login on the hub, and the LF membership level of their organization. Inert without a token. Read per refresh. See [LFX Insights on the hub](telemetry.md#lfx-insights-on-the-hub). |
| `HIVE_HUB_LFX_INSIGHTS_TOKEN` | No | unset | Hub only. The LFX Insights API token (`lfi_` prefix), sent as a bearer token. Wins over `HIVE_HUB_LFX_INSIGHTS_TOKEN_FILE`. A secret: never logged. |
| `HIVE_HUB_LFX_INSIGHTS_TOKEN_FILE` | No | unset | Hub only. Path of a file holding the LFX Insights API token, such as a mounted Secret key. Read per refresh, so a rotated Secret needs no restart. An unreadable file pauses the source (stored facts are kept) and is logged once, naming the variable only. |
| `HIVE_HUB_LFX_INSIGHTS_PROJECTS` | No | empty | Hub only. Comma-separated LFX project slugs always read (at most 20), on top of the projects derived from the joined hives' public repos ([#20968](https://github.com/hivecommons/hive/issues/20968)). |
| `HIVE_HUB_LFX_INSIGHTS_EXCLUDE` | No | empty | Hub only. Comma-separated LFX project slugs never read, even when pinned or derived (at most 200). |
| `HIVE_HUB_LFX_INSIGHTS_AUTO_PROJECTS` | No | `true` | Hub only. Derives the LFX project list from the repos the joined hives manage, public github.com repos only, while the LFX source is on. `false` leaves the pins minus the exclusions. |
| `HIVE_HUB_LFX_INSIGHTS_PROJECT_MAP_TTL` | No | `24h` | Hub only. How often the LFX project listing is read to map repos to projects, and how long a derived project no hive matches any more is kept. Go duration from `1h`; above `168h` is capped. |
| `HIVE_HUB_LFX_INSIGHTS_LIST_MAX_PAGES` | No | `1000` | Hub only. Bound on the pages (100 projects each) of one walk of the LFX project listing. At most `5000`. The walk spans refresh passes and spends at most half the hourly limit in any hour, whatever this bound; a walk that hits it is logged and shown as a warning on the admin report ([#20989](https://github.com/hivecommons/hive/issues/20989)). |
| `HIVE_HUB_LFX_INSIGHTS_VERIFY_PER_PASS` | No | `50` | Hub only. GitHub repo visibility checks one LFX derivation pass makes for fleet repos with no verdict yet; a pass stops after 3 failed checks in a row (a rate limit or outage). At most `500`. |
| `HIVE_HUB_LFX_INSIGHTS_MAX_PROJECTS` | No | `40` | Hub only. Cap on the effective LFX project set: pins first, then derived projects by number of matching repos. At most `200`. |
| `HIVE_HUB_LFX_INSIGHTS_API_URL` | No | `https://api.insights.linuxfoundation.org` | Hub only. LFX Insights API base URL. Must be https with no query or fragment; anything else turns the source off (stored facts are kept). |
| `HIVE_HUB_LFX_INSIGHTS_HOURLY_LIMIT` | No | `200` | Hub only. LFX Insights requests in one hour. Values above `3600` are capped; invalid or below `1` use the default. |
| `HIVE_HUB_LFX_INSIGHTS_CACHE_TTL` | No | `24h` | Hub only. How long an LFX Insights answer is reused. Go duration from `5m`; above `168h` is capped. |
| `HIVE_HUB_LFX_INSIGHTS_TIMEOUT` | No | `20s` | Hub only. Timeout for one LFX Insights request. Go duration, at most `2m`. |
| `HIVE_HUB_LFX_INSIGHTS_MAX_PAGES` | No | `10` | Hub only. Contributor leaderboard pages (200 entries each) read per project. At most `50`. Keep projects times pages well under the hourly limit. |
| `HIVE_HUB_LFX_INSIGHTS_PER_LOGIN` | No | `false` | Hub only. Allows the per-GitHub-login route once LFX Insights ships one (linuxfoundation/insights#2573). That route sends each user's login to LFX, so it is a separate opt-in; until it is set, logins are matched on the hub only. |
| `HIVE_HUB_AFFILIATION_COLONY_TIMEOUT` | No | `2m` | Hub only. Time budget for one user's colony lookups, kept apart from the GitHub profile budget because the first gitdm load downloads every file. Go duration, at most `10m`. |
| `HIVE_HUB_KIOSK_CTA_URL` | No | `https://hive.hivecommons.dev/get-started` (`kioskcta.DefaultURL`, `src/pkg/webassets/kioskcta`) | Destination of the call-to-action badge the hub Fleet activity page shows bottom-right when loaded with `?kiosk=1` (the fleet Twitch stream). Rendered as text and as a QR code. |
| `HIVE_HUB_KIOSK_CTA_TEXT` | No | `🐝 Want this for your repos?` (`kioskcta.DefaultText`) | Copy line above the URL on that badge. |
| `HIVE_HUB_LEGACY_COOKIE_DOMAIN` | No | none | Optional transition-only hub SSO cookie domain to expire alongside the active cookie domain while accepting any carried `hive_hub_user` cookie value during a host migration. Writes still target the live session cookie domain (see `HIVE_HUB_SESSION_COOKIE_DOMAIN`); unset disables the extra legacy-domain cleanup. |
| `HIVE_HUB_SESSION_COOKIE_DOMAIN` | No | none (the registrable domain of `HIVE_HUB_PUBLIC_URL`) | Hub only. Narrows the `Domain` of the `hive_hub_user` session cookie so other services on the registrable domain do not receive it. For a hub at `hive.example.org`, `hive.example.org` keeps the cookie on the hub and its spokes at `<hive-id>.hive.example.org`. The value must be the hub host or a parent of it, and no wider than its registrable domain. A leading or trailing dot and uppercase are accepted. Any other value is ignored with one error log line, and the cookie is scoped to the hub host. A first-party sibling product outside the scope no longer receives the cookie and is signed out. If `HIVE_HUB_SPOKE_DOMAIN` is not equal to the value or under it, spokes do not receive the cookie, and the hub logs one warning per value pair. The hub also expires the copy that browsers still hold under the registrable domain. Read per request. |
| `HIVE_HUB_SECRET` | Required for spokes registered to a protected hub; optional for a standalone hub with `/data/saas/hub-secret.key` | `/data/saas/hub-secret.key` on the hub when present; no fallback for spoke heartbeat auth | Bearer secret for spoke heartbeats and hub/spoke SaaS APIs. Self-hosted (`byo-`) hives registered through self-service never receive it: they hold only their own `HIVE_HEARTBEAT_KEY`, and the hub never tries `HIVE_HUB_SECRET` or anything derived from it for a `byo-` ID. |
| `HIVE_HUB_SELFSERVICE_REGISTRATION` | No | off | Enables the self-service registration API (`/api/hub/selfservice/*`) that lets a signed-in user register a hive they run themselves under the reserved `byo-<login>--<name>` ID namespace, after proving `permissions.admin` on every listed repo with their own GitHub token ([#18060](https://github.com/hivecommons/hive/issues/18060)). Accepts `1/true/yes/on`. When off, every route but `GET /api/hub/selfservice/status` answers `404` and the status reports `enabled: false`. Read per request; no restart needed. |
| `HIVE_HUB_SKINS_URL` | No | `https://docs.hivecommons.dev/skins` | Hub only. Where the hub's `GET /skins*` redirect sends viewers (the skin marketplace storefront; RFC [#22969](https://github.com/hivecommons/hive/issues/22969), [#23048](https://github.com/hivecommons/hive/issues/23048)). Path and query are preserved, so a shared `/skins/<owner>/<slug>` link lands on that skin's page. Read per request. |
| `HIVE_HUB_CUSTOMERS_SHARE_ENABLED` | No | off | Enables the hub's signed-in profile-sharing page and API for per-person, per-hive consent. Accepts `1/true/yes/on`. With it on, a hive that turned on `customers.hub_import.enabled` receives a real name only if the person consented to share it with it and entered it themselves, plus a labeled public country and organization for people who hold a grant on it. See [Customer profile sharing](hub-deployment.md#customer-profile-sharing). |
| `HIVE_ASK_ENABLED` | No | on for a hosted hive, off otherwise | Switches Ask AI help (**Ask Hive**) on or off ([#19177](https://github.com/hivecommons/hive/issues/19177)). Accepts `1/true/yes/on` and `0/false/no/off`; `false` wins over the hosted-hive default and over `ask.enabled`. On the hub it defaults off. Inert until the Kapa values below are also set; a missing or unreadable value keeps it off with one warning that names no value. See [Ask AI help](hub-deployment.md#ask-ai-help). |
| `HIVE_ASK_MODE` | No | `hub` for a hosted hive, `off` otherwise | `off` (keeps Ask off, even on a hosted hive), `direct` (this process calls Kapa.ai with its own key) or `hub` (a hosted hive, or a self-hosted hive with `ask.enabled: true` and a hub link, uses the hub relay). The hub is always `direct` and ignores it. |
| `HIVE_ASK_KAPA_PROJECT_ID` | With Ask on in direct mode | none | Kapa.ai project id. Configuration only; never in the repo, never logged or returned by an API. |
| `HIVE_ASK_KAPA_INTEGRATION_ID` | With Ask on in direct mode | none | Kapa.ai HTTP API integration id. Configuration only; never logged or returned by an API. |
| `HIVE_ASK_KAPA_API_KEY_FILE` | With Ask on in direct mode | none | Path to the Kapa.ai API key file, under `/secrets` or `/data/secrets`, mounted from a Secret. A path elsewhere is never read. Secret. |
| `HIVE_ASK_SEND_SECTION_LABEL` | No | on | Whether the label of the dashboard section the person is in (from a closed list of our own ids) accompanies the question. |
| `HIVE_ASK_LIMIT_PERSON_PER_MINUTE` | No | `3` | Ask requests one person may make per minute. |
| `HIVE_ASK_LIMIT_PERSON_PER_HOUR` | No | `20` | Ask requests one person may make per hour. |
| `HIVE_ASK_LIMIT_HIVE_PER_HOUR` | No | `60` | Relayed Ask requests one hive may make per hour on the hub. |
| `HIVE_ASK_LIMIT_GLOBAL_PER_MINUTE` | No | `4` | Ask requests per minute across the whole process; capped at `10`, half the vendor's per-team limit of 20 a minute. |
| `HIVE_ASK_LIMIT_IN_FLIGHT` | No | `2` | Ask requests in flight at once across the process. |
| `HIVE_ASK_LIMIT_DAILY` | No | `500` | Ask requests per day across the process; when spent, the panel shows the docs link until the window resets. |
| `HIVE_ASK_RELAY_HIVES` | No | `hosted` | Hub only: which hives may use the Ask relay: `none`, `hosted`, or `registered` (also self-hosted hives registered with this hub; they opt in with `ask.enabled: true`, `ask.mode: hub`). |
| `HIVE_ASK_LIMIT_REGISTERED_HIVE_PER_HOUR` | No | `20` | Hub only: hourly relayed-question cap per registered self-hosted hive; never above `HIVE_ASK_LIMIT_HIVE_PER_HOUR`. |
| `HIVE_ASK_RELAY_DISABLED_HIVES` | No | none | Hub only: comma-separated hive ids the Ask relay refuses. |
| `HIVE_ASK_DISCORD_ENABLED` | No | off | Switches the Discord front-end for Ask on ([#22099](https://github.com/hivecommons/hive/issues/22099)); Ask itself must be on. Same values as `HIVE_ASK_ENABLED`; wins over `ask.discord.enabled`. See [Ask on Discord](ask-ai-help.md#ask-on-discord). |
| `HIVE_ASK_DISCORD_CHANNEL_IDS` | With the Discord front-end on | none | Comma-separated ids of the watched text or forum channels. |
| `HIVE_ASK_DISCORD_BOT_TOKEN_FILE` | No | `/data/secrets/ask_discord_bot_token` | Path of the bot token file, under `/secrets` or `/data/secrets`; read through the keystore, never logged. Secret. |
| `HIVE_ASK_DISCORD_ESCALATION_CHANNEL_ID` | No | none | Channel that gets a link to each question the docs did not answer. |
| `HIVE_ASK_DISCORD_CHANNEL_PER_HOUR` | No | `30` | Questions per watched channel per hour, its threads included. |
| `HIVE_INTAKE_DISCORD_ENABLED` | No | off | Switches the Discord transport of the inbound issue intake on ([#25186](https://github.com/hivecommons/hive/issues/25186)). Same values as `HIVE_ASK_DISCORD_ENABLED`; wins over `intake.discord.enabled`. See [Inbound issue intake](issue-intake.md). |
| `HIVE_INTAKE_DISCORD_OPERATORS` | With the intake on | none | Comma-separated Discord user ids allowed to file an issue. Empty keeps the intake off (fail closed). |
| `HIVE_INTAKE_DISCORD_BOT_TOKEN_FILE` | No | `/data/secrets/intake_discord_bot_token` | Path of the bot token file, under `/secrets` or `/data/secrets`; read through the keystore, never logged. Secret. |
| `HIVE_HUB_MAIL_TOKEN` | Only on a hub that routes mail from `hive-mx` | none | Bearer token `hive-mx` presents on `GET /api/mail/hosts` and `POST /api/mail/inbound` ([#18395](https://github.com/hivecommons/hive/issues/18395)); the same value as the `hive-mx` Secret. Unset: both endpoints answer `404`. Read per request. Secret. |
| `HIVE_HUB_MAIL_MAX_BODY_BYTES` | No | `50331648` | Largest delivery `POST /api/mail/inbound` accepts from a `hive-mx` that sends routing headers (48 MiB, this route only; [#18564](https://github.com/hivecommons/hive/issues/18564)). Without routing headers the cap stays 8 MiB. |
| `HIVE_HUB_MAIL_CHUNK_BYTES` | No | `786432` | Piece size when the hub relays a large mail-in delivery to the spoke (768 KiB, under the 1 MiB ingress default); clamped to 64 KiB to 8 MiB. |
| `HIVE_HUB_MAIL_SPOOL_DIR` | No | system temp directory | Where the hub keeps a delivery on disk while it relays it. |
| `HIVE_HUB_MAIL_REPLY_DKIM_KEY_FILE` | No | none (replies off) | Path of the mounted DKIM private key the hub signs confirmation replies with ([#18746](https://github.com/hivecommons/hive/issues/18746)): a PEM file, PKCS#8 or PKCS#1, RSA of at least 2048 bits (2048 recommended) or Ed25519. Replies are off while it is unset, missing or empty. The hub reads it only to sign a reply, checks on every delivery that it can be loaded (an unusable key sends nothing and uses up nothing), and never logs it. See [Replies to the sender](meetings.md#replies-to-the-sender-off-by-default). |
| `HIVE_HUB_MAIL_REPLY_FROM` | With the key | none | The one fixed `From` address replies are signed as, for example `hive@hive.<project domain>`. Its domain must carry the DKIM record. Mail from this address or its domain is never answered. |
| `HIVE_HUB_MAIL_REPLY_DKIM_SELECTOR` | With the key | none | DKIM selector of the key: the record is `<selector>._domainkey.<From domain>`. |
| `HIVE_HUB_MAIL_REPLY_HELO` | With the key | none | Fully qualified host name the hub introduces itself with when it delivers a reply (SMTP `EHLO`). It must be the name that carries the `v=spf1 a -all` record and that the sending IP's reverse DNS returns. Without it (or with a name that is not a fully qualified host) no reply is sent. |
| `HIVE_HUB_MAIL_REPLY_RELAY` | No | none (direct MX delivery) | Optional smarthost for confirmation replies, `<host>` or `<host>:<port>` (port `587` when omitted), so the mail leaves from one stable IP with reverse DNS and SPF. The hub still DKIM-signs the message, uses the null envelope sender and requires STARTTLS with a certificate that verifies for this host name; it never falls back to direct delivery. A value that is not a host name with an optional port builds no sender. See [Replies to the sender](meetings.md#replies-to-the-sender-off-by-default). |
| `HIVE_HUB_MAIL_REPLY_RELAY_AUTH_FILE` | No | none (no AUTH) | Path of a mounted file with the relay's SMTP AUTH credentials: user name on the first line, password on the second (at most 1 KiB). Needs `HIVE_HUB_MAIL_REPLY_RELAY`. Sent as AUTH PLAIN after STARTTLS only; read for each send, never logged. Credentials that cannot be read send nothing and use up nothing. |
| `HIVE_HUB_MAIL_REPLY_LEDGER_FILE` | No | `/data/saas/mail-reply-ledger.jsonl` | Reply ledger: ids, salted hashes and counts only, kept 8 days (no address, subject, Message-ID or body). It makes a retry or a restart unable to produce a second reply. |
| `HIVE_HUB_MAIL_REPLY_SENDER_PER_HOUR` | No | `10` | Most replies to one sender address in an hour. Past a limit the reply is dropped and counted; the mail is unaffected. |
| `HIVE_HUB_MAIL_REPLY_SENDER_PER_DAY` | No | `30` | Most replies to one sender address in 24 hours. |
| `HIVE_HUB_MAIL_REPLY_DOMAIN_PER_DAY` | No | `100` | Most replies to one sender domain in 24 hours. |
| `HIVE_HUB_MAIL_REPLY_HIVE_PER_DAY` | No | `200` | Most replies for one hive in 24 hours. |
| `HIVE_HUB_SELFSERVICE_MAX_PER_USER` | No | `5` | Maximum self-service hives one user may have registered at once; the next registration answers `429` until one is removed. |
| `HIVE_HUB_SELFSERVICE_MAX_REPOS` | No | `20` | Maximum repos one self-service registration may list ([#18642](https://github.com/hivecommons/hive/issues/18642)). Each listed repo costs one read-only GitHub ownership check, so values above `500` are clamped to `500`; a non-numeric or non-positive value falls back to `20`. Advertised by `GET /api/hub/v1` as `limits.max_repos`. Over the cap, `POST /api/hub/selfservice/hives` answers `400`; `POST /api/hub/v1/registrations` answers `413` with `limit: max_repos`. Read per request. Only meaningful while `HIVE_HUB_SELFSERVICE_REGISTRATION` is on. |
| `HIVE_HUB_PROOF_GITHUB_USER_TOKEN` | No | off | Offers the `github-user-token` ownership proof on the v1 registration create and `PATCH` routes ([#19238](https://github.com/hivecommons/hive/issues/19238)): the caller sends `X-Hive-Proof-Method: github-user-token` and `X-Hive-Proof-Token`, and the hub checks `permissions.admin` with that token for the request only (never stored or logged). Advertised by `GET /api/hub/v1` in `proof_methods` and `proof_method_details`. Accepts `1/true/yes/on`. Read per request. Only meaningful while `HIVE_HUB_SELFSERVICE_REGISTRATION` is on. |
| `HIVE_HUB_SELFSERVICE_KEY_GRACE` | No | off | Turns on key rotation with a grace window for self-service registrations ([#19235](https://github.com/hivecommons/hive/issues/19235)). While on, the old key keeps authenticating for `HIVE_HUB_SELFSERVICE_KEY_GRACE_WINDOW` after a rotation, and a rotation while a window is open keeps the old key and replaces the pending one. While off, rotation keeps the fixed 10 minute overlap. Accepts `1/true/yes/on`. Read per request. |
| `HIVE_HUB_SELFSERVICE_KEY_GRACE_WINDOW` | No | `1h` | How long the old key keeps working after a rotation while `HIVE_HUB_SELFSERVICE_KEY_GRACE` is on. Go duration syntax; an invalid or non-positive value falls back to `1h`, and values above `168h` are clamped to `168h`. Advertised by `GET /api/hub/v1` as `limits.key_rotation_overlap`. Read per request. |
| `HIVE_HUB_SELFSERVICE_EXPIRY` | No | `24h` | How long a self-service hive may go without an accepted heartbeat before the expiry sweep revokes its key and removes its registry entry (counted from the last accepted heartbeat, or from registration while there has been none). Reported by `GET /api/hub/selfservice/status` as `expiry`. Go duration syntax. |
| `HIVE_HUB_SELFSERVICE_SWEEP_INTERVAL` | No | `10m` | How often the self-service expiry sweep (`src/pkg/hub/selfservice_expiry.go`) runs. Each removal writes `audit: selfservice_hive_expired` (see [audit-log.md](audit-log.md)). Read at startup; restart after changing. Go duration syntax. |
| `HIVE_HUB_HEARTBEAT_PROTOCOL` | No | off | Heartbeat feature negotiation ([#19237](https://github.com/hivecommons/hive/issues/19237)). When on (`1/true/yes/on`), a heartbeat that carries `protocol: {version, features}` is answered with `protocol: {version, accepted, ignored}` (plus `unsupported_version` for a version below `1`). A heartbeat without `protocol` is answered exactly as before. Read per request. See [hub-deployment.md](hub-deployment.md#heartbeat-feature-negotiation). |
| `HIVE_HUB_PERMISSIONS_MANIFEST` | No | `/data/saas/app-permissions-manifest.json` | Path of the hub's desired-permissions manifest ([#22483](https://github.com/hivecommons/hive/issues/22483)). Re-read every minute; a refused file keeps the last good manifest. See [hub-deployment.md](hub-deployment.md#desired-permissions-manifest). |
| `HIVE_HUB_PERMISSIONS_REPORT_REPO` | No | `hivecommons/hive` | `owner/repo` the hub files its App permission fleet report in ([#22485](https://github.com/hivecommons/hive/issues/22485)): one issue per App slug, permission and manifest version when a recorded installation grant is below the manifest. An invalid value is logged and the default is used. Read on every publishing pass. See [hub-deployment.md](hub-deployment.md#desired-permissions-manifest). |
| `HIVE_HUB_AGENT_RESTART_PROBLEM_THRESHOLD` | No | `5` | Hosted hub threshold for surfacing agent restart storms on `/fleet`. When an agent reports at least this many restarts in the last 24 hours (or since the hub-side reset marker), the hive gets a restart problem chip and drift signal. |
| `HIVE_COVERAGE_BADGE_URL` | No | none (the flagship hivecommons/hive gist for org `hivecommons`/`kubestellar` only) | Where the ci-maintainer card's coverage percentage comes from. Either an `http(s)` URL to a shields-style JSON badge (`{"message":"85%"}`) or an SVG badge, or `repo://<ref>/<path>` to read the badge file from the hive's primary repo through the GitHub App client — the form to use for a private repo, e.g. `repo://badges/coverage.svg` for octocov's default layout. Unset on a non-flagship hive, the card shows 0. |
| `HIVE_BRANDING_CSS` | No | `<data>/branding/custom.css`, where `<data>` is the parent directory of the configured `data.agents_dir`, falling back to `/data` when that config field is empty — so the shipped default is `/data/branding/custom.css` | Absolute path of the operator override stylesheet the dashboard serves at `/branding/custom.css`. The index document links that URL only when the file exists and passes the guards at startup, so an un-branded hive never fetches it (creating or deleting the file needs a restart, like `branding.json`). The route is public — no session required — because a stylesheet must be loadable before authentication. Read **per request**, so an edit takes effect on reload without a restart. The read is guarded (#5854): the file must be a regular file owned by the hive uid or root, not group- or world-writable, at most 128 KiB, and a symlink must resolve inside its own directory — anything else is refused with a logged warning, because whoever can write this path injects CSS into the operator's dashboard. See [Branding a hive, What the code enforces](branding.md#what-the-code-enforces). |
| `HIVE_BRANDING_JSON` | No | `branding.json` in the same directory as the resolved `HIVE_BRANDING_CSS` — so `/data/branding/branding.json` by default, and it follows `HIVE_BRANDING_CSS` when that is overridden | Absolute path of the branding strings file (`product_name`, `tagline`, `mark`, `title`) baked into the served SPA document. Read **once at startup**, because the index carries a precomputed gzip body and strong ETag; editing it needs a restart. A missing or malformed file is a no-op (a parse failure is logged and ignored). Because the strings are substituted into the served bytes, they are inside the document CSP hashes are computed over — see [branding.md](branding.md#overriding-the-paths). The same ownership/mode/size/symlink guards as `HIVE_BRANDING_CSS` apply at startup (#5854). |
| `HIVE_BRANDING_ALLOW_UNSAFE_OWNER` | No | `false` | Waives **only** the ownership check on branding file reads (#5854), for deployments whose branding files legitimately cannot be owned by the hive uid or root. It never relaxes the group/world-writable refusal, the size cap, or the symlink containment check — those have no legitimate exception. Enable only when every writer of the branding path is trusted, since branding CSS renders in the operator's browser under a CSP that allows `img-src https:`. |
| `HIVE_WORK_DIR` | No | `/data/agents` | Agent manager working directory. |
| `HIVE_SHA` | No | build SHA | Passed to launched agents and used in hub upgrade/status paths. |
| `HIVE_ADVISORY_ISSUE` | No | none | Passed to launched agents so advisory findings can target a configured issue. |
| `HIVE_TTYD_PORT` | No | `7681` | Web terminal port used by the entrypoint and terminal proxy. |

| `HIVE_TTYD_TRANSPORT` | No | `socket` | The web terminal's transport, decided by the entrypoint and exported before the Go dashboard and the Node proxy start so all three processes agree: `socket` (ttyd listens on a Unix socket in a `0700` directory only the hive's own uid can traverse, no credential) or `tcp`. `HIVE_TTYD_BIND` set to anything forces TCP. |
| `HIVE_TTYD_BIND` | No | unset (socket mode) | Forces the web terminal's legacy TCP mode: ttyd binds this address on `HIVE_TTYD_PORT` with the basic-auth credential (`HIVE_TTYD_CREDENTIAL`, else `hive:<HIVE_DASHBOARD_TOKEN>`) instead of the default Unix socket. The Go and Node terminal proxies follow it. |
| `HIVE_TTYD_SOCKET` | No | `/var/run/hive/ttyd.sock` | The Unix socket ttyd listens on in socket mode; the Go dashboard's and the Node proxy's `/terminal` routes connect to it. The entrypoint falls back to TCP when the socket's directory cannot be made `0700` and writable. |
| `HIVE_TTYD_CREDENTIAL` | No | `hive:<HIVE_DASHBOARD_TOKEN>` when a token is set, else none | ttyd basic-auth credential (`user:pass`) the entrypoint starts the web terminal with. The dashboard's `/terminal` proxies (Go and Node) present it to ttyd on every forwarded request, so a browser the dashboard has already authenticated is never shown ttyd's own user/password dialog. Also read by `hivectl tui`'s remote attach ([#5644](https://github.com/hivecommons/hive/issues/5644)), which must present the same credential through the terminal proxy and derives the same default from `HIVE_DASHBOARD_TOKEN` — set it on the client only if the deployment overrode it on the server. |
| `HIVE_METRICS_ENABLED` | No | disabled | Registers Prometheus `/metrics` when set to `1`, `true`, `yes`, or `on`. Requires `HIVE_METRICS_TOKEN` — enabled-but-tokenless returns 403 ([#3804](https://github.com/hivecommons/hive/pull/3804)). See [monitoring.md](monitoring.md). |
| `HIVE_METRICS_TOKEN` | Yes when metrics enabled | none | Bearer token read by `pkg/dashboard/metrics_prometheus.go` for `/metrics` (`Authorization: Bearer ...`; Prometheus `bearer_token`). `/metrics` bypasses dashboard session auth, so this token is its only guard; enabled-but-tokenless fails closed and the cost/agent series are never served without it. In Kubernetes it is read from the dedicated `hive-metrics-token` Secret, not `hive-secrets`. See [monitoring.md](monitoring.md). |
| `HIVE_METRICS_FILE` | No | `/var/run/hive-metrics/contribute.json` | Contributor metrics JSON file override. |
| `HIVE_PUBLIC_KNOWLEDGE` | No | disabled | Env fallback for the anonymous, **read-only** MCP knowledge endpoint `POST /mcp/knowledge` (`1`, `true`, `yes`, or `on` — same spelling as `HIVE_METRICS_ENABLED`). The owner dashboard toggle in the Knowledge header and Settings → Knowledge takes precedence once saved; with no saved setting this remains the switch. Off → 404 even for authenticated callers, and 401 with the sign-in page for a caller who is not signed in. Resolved on each request so it can be closed without a pod roll. Only operational fact types (pattern, gotcha, regression, test_scaffold, integration, coverage_rule, general) are served; ideation/governance types, sources, and usage data never leave the hive. See [public-knowledge-mcp.md](public-knowledge-mcp.md) ([#10615](https://github.com/hivecommons/hive/issues/10615)). |
| `HIVE_PUBLIC_KNOWLEDGE_TAGS` | No | none (all public-type facts) | Env fallback comma-separated tag allow-list that further narrows what `/mcp/knowledge` serves to facts carrying at least one listed tag (case-insensitive). A saved dashboard tag list takes precedence. |
| `HIVE_COPILOT_INTEGRATION_ID` | No | compiled Copilot integration id | Overrides the integration id used by Copilot model discovery. |
| `HIVE_CONTRIBUTORS_DIR` | No | hub default | Contributor registry directory override. |
| `HIVE_CONTRIBUTOR_LOGIN_ALLOWLIST` | No | empty (no override) | Comma-separated, case-insensitive GitHub logins that the contribute registration guard (`isBotOrTestLogin` in `pkg/dashboard/contribute_profiles.go`) must accept even though their name carries a bot or test segment (for example `renovate-bot` or `alice-probe`). A matching login is never rejected at registration and is never moved to `contributors/quarantine/` at boot, so an operator can un-block a real account whose name trips the heuristic without a code change; a profile already quarantined under an allowlisted login is moved back into the live store, bytes unchanged, at the next restart unless a live profile for that login exists. A login whose only match is a bare `bot` segment (for example `alice-bot`) needs no entry when GitHub reports it as a `User` account, and a profile with `github_verified_at` set or completed tasks is never quarantined for its name. |
| `HIVE_CONTRIBUTE_SKIP_LABELS` | No | `blocked,tracking,epic,discussion,question,needs-decision,needs-triage` | Comma-separated, case-insensitive label patterns for issues that are not contributor work and must never be offered by the relay. Patterns use `path.Match`-style `*` globs; `blocked` is always unioned into the effective set even if omitted. Same setting as `hub.contribute_skip_labels`. |
| `HIVE_FEDERATION_REGISTRY_PATH` | No | `/data/federation/registry.json` | Federation registry path override. |
| `HIVE_RELAY_OPENED_PRS_PATH` | No | `/data/relay-opened-prs.jsonl` | Append-only record of the PRs the relay opened for a lane (reused and duplicate PRs excluded), so a PAT hive keeps treating its own PRs as the hive's after they age out of the 14-day audit window ([#20638](https://github.com/hivecommons/hive/issues/20638)). When the file is absent at startup it is seeded once from the whole audit trail. Keep it on the `/data` volume so it survives pod rolls. |
| `HIVE_WEBHOOK_SECRET` | No | none | HMAC secret for the spoke `/webhook` channel. |
| `GITHUB_WEBHOOK_SECRET` | No | `/data/saas/webhook-secret.key` when present (hub); `/data/github-webhook-secret.key` when present (spoke, written by Settings → Forge App → **Generate secret**) | GitHub App or org/repo webhook HMAC secret. The hub verifies `/api/github/webhook` with it; a self-hosted spoke verifies `/api/webhook/github` (direct or hub-relayed deliveries) with the same secret. When the variable is set it wins over the generated file and the dashboard's Generate button is disabled. See [Setting up webhooks](webhooks.md#setting-up-webhooks-owner-guide). A hosted spoke leaves it unset and verifies hub relays with its own per-hive relay key from the heartbeat; with neither, every delivery is rejected. |
| `HIVE_DASHBOARD_URL` | No | none | Base URL the `hive tui` client targets (`pkg/tui/client`). A bad value surfaces as a request error on the first call, not at startup. On the hub it is also consulted (fourth) in the hub public-origin chain (see `HIVE_HUB_PUBLIC_URL`). |
| `HIVE_CONVERGENCE_MODE` | No | `convergence.mode` in `hive.yaml`, else `shadow` | Process-level override of the convergence mode (`off`, `shadow`, `enforce`) so an operator can flip the mode without editing `hive.yaml`. An **unset** mode takes the default, `shadow`, which computes and records admission decisions without withholding any work. A **non-empty but unrecognised** value — a typo, or a mode this build does not know — still resolves to `off`. |
| `HIVE_RELEASE_LINE_LAG_MAX` | No | `5` | Alarm threshold for the release-line drift surface ([#6960](https://github.com/hivecommons/hive/issues/6960)): how many commits the hosted edge line (`v5`) may sit behind the stable default branch (`v4`) before the dashboard status flags the line as drifting (`releaseLineLag.exceeded`). An unset, empty, non-numeric, or negative value falls back to the default — it can never silently disable the alarm. An unknown lag (tips unresolved or the compare failed) is reported as `unknown`, never a healthy zero. |
| `HIVE_WATCHDOG_PAUSE` | No | unset (not paused) | Fleet-wide watchdog kill switch (`1`, `true`, `yes`, `on`). Read at every config resolve, so it takes effect without a restart. It can only ever REDUCE authority: it never turns a watchdog on and never promotes observe to heal. |
| `HIVE_FORK_PR_AUTOMATION` | No | unset (both actions follow `auto_merge.fork_prs.*`, default on) | Process-wide kill switch for [fork PR automation](fork-pr-automation.md): `0`, `false`, `off`, `no` or `disabled` (case-insensitive) turns off both the automatic `ok-to-test` label and the fork-head re-home. Any other value leaves the config in charge. |
| `HIVE_PLAN_CHILD_ROUTING` | No | unset (follows `planning.child_routing`, default on at ACMM L5+) | Emergency kill switch for the plan-child governor sweep ([#24362](https://github.com/hivecommons/hive/issues/24362)): `0`, `false`, `off` or `no` (case-insensitive) stops the eval-cycle sweep that copies approved, dependency-ready agent-suitable plan children from the architect's bead store into an eligible worker's store (`src/cmd/hive/plan_child_routing.go`). Read on every eval cycle, so it takes effect without a restart; any other value leaves the config in charge. |
| `HIVE_DELEGATION_CHAIN_ENABLED` | No | disabled | Enables delegation chain minting (`1`, `true`, `yes`, `on` — same spelling as `HIVE_METRICS_ENABLED`). Read on each call rather than cached, so disabling it on a misbehaving spoke does not require a pod roll. |
| `HIVE_ALLOW_PRIVATE_GIT_SOURCE` | No | `false` | Exact `true` opt-in read by `pkg/knowledge/gitsource.go` to allow knowledge Git sources whose host resolves to a private/internal address (self-hosted GitLab and similar). Off by default as SSRF protection. |
| `HIVE_SHARED_AGENT_HOME` | No | per-agent HOME | Escape hatch (`1`) restoring the legacy shared-HOME layout for agents. |
| `HIVE_COPILOT_CONFIG_TMP_MAX_AGE` | No | `1h` | Age (Go duration) a leftover Copilot CLI `config.json.tmp.*` save file must reach before the agent-launch sweep removes it from the shared and per-agent `~/.copilot` directories. Invalid or non-positive values fall back to the default. See [the Copilot login troubleshooting entry](troubleshooting.md#one-copilot-agent-stays-at-the-login-prompt-after-a-dashboard-login). |
| `HIVE_WORKSPACE_CLEANUP_ENABLED` | No | enabled | Set `0` to opt out of automatic agent workspace cleanup. |
| `HIVE_GITHUB_OWNER_TOKEN_FILE` | No | `/data/secrets/github-owner-token` | Where the spoke keeps the hive owner's GitHub token for write-tier reference repos (`src/pkg/github/owner_identity.go`, #18197): an owner-only JSON file written by the Settings consent flow, never by hand and never in `hive.yaml`. Move it only together with the secrets volume. |
| `HIVE_REMOTE_ITEMS_FILE` | No | `/data/turn/remote-items.json` | The tracker for issues and PRs the hive opened in write-tier reference repos (`src/pkg/remoteitems`, #18199): cursors per item and the feedback queued for an agent's next kick. |
| `HIVE_REFERENCE_REPOS_DERIVE_INTERVAL` | No | `10m` | How often the hive re-lists accepted request issues to derive `project.reference_repos` entries between config reloads (`src/cmd/hive/reference_repos_derive.go`, #18159). A closed request issue or a removed `triage/accepted` label drops the derived entry on the next pass. Go duration; unset, unparseable or non-positive values fall back to the default. |
| `HIVE_WORKSPACE_CLEANUP_INTERVAL` | No | `1h` | How often the workspace cleanup sweep runs (Go duration, e.g. `30m`). Unset, unparseable, or non-positive values fall back to the default. |
| `HIVE_WORKSPACE_CLEANUP_MAX_AGE` | No | `2h` | How old an entry under `/data/agents/*/` must be before the cleanup sweep removes it (Go duration, e.g. `6h`). Unset, unparseable, or non-positive values fall back to the default. |
| `HIVE_GITHUB_SECONDARY_DEFAULT_RETRY_AFTER` | No | `1m` | Backoff assumed for a GitHub secondary-limit 403 that carries no `Retry-After`. |
| `HIVE_GITHUB_SECONDARY_MAX_RETRY_AFTER` | No | `10m` | Upper bound on a secondary-limit `Retry-After` the pacer believes. |
| `HIVE_GITHUB_SECONDARY_CAUTION_TAIL` | No | `2m` | Paced tail after a secondary limit's backoff before full concurrency resumes. |
| `HIVE_GITHUB_SEARCH_MIN_GAP` | No | `2s` | Minimum spacing between GitHub `/search` requests (they run serially). `0` disables the spacing and its jitter. |
| `HIVE_GITHUB_LIST_MAX_CONCURRENCY` | No | `4` | Cap on concurrent in-flight repo issue/PR list reads. |
| `HIVE_GITHUB_MONITOR_LIST_MAX_QUEUE` | No | `30s` | How far ahead low-priority open PR / issue list reads may queue during a caution window before being shed. |
| `HIVE_METRICS_REPO_SPACING` | No | `1s` | Pause (plus jitter) between per-repo GitHub calls in the dashboard metrics collector. |
| `HIVE_DATA_JANITOR_ENABLED` | No | `true` | Turns the `/data` janitor (`src/pkg/datajanitor`, [#20927](https://github.com/hivecommons/hive/issues/20927)) on or off, overriding `data.janitor.enabled`. The session-state prunes keep running either way. See [data-janitor.md](data-janitor.md). |
| `HIVE_DATA_JANITOR_DRY_RUN` | No | `false` | When `true`, the janitor selects and reports what it would free on `/api/status` but deletes nothing. Overrides `data.janitor.dry_run`. |
| `HIVE_DATA_JANITOR_SIZE_GUARD_FILES` | No | `150000` | File count on `/data` that trips the janitor's file-count guard (immediate run with the emergency cache retention, dashboard banner, hub `data-volume-full` alert). `0` disables it. Overrides `data.janitor.size_guard_files`. |
| `HIVE_DATA_JANITOR_DELETE_BATCH_FILES` | No | `100` | The janitor sleeps `HIVE_DATA_JANITOR_DELETE_PAUSE_MS` after each batch of this many removed files, so a mass prune does not saturate CephFS. Overrides `data.janitor.delete_batch_files`. |
| `HIVE_DATA_JANITOR_DELETE_PAUSE_MS` | No | `200` | Pause between deletion batches, in milliseconds. `0` turns throttling off. Overrides `data.janitor.delete_pause_ms`. |
| `HIVE_FORGE_COUNT_CACHE_TTL` | No | `20m` | How long the dashboard metrics collector reuses its GitHub Search-API count queries (hive-attributed merged PRs / closed issues per repo for the Cost tiles, outreach PR counts) before re-asking (Go duration, e.g. `30m`). A failed refresh serves the last-good counts (marked stale), retries after 10 minutes and logs at most once per 15 minutes; refreshes are also deferred while the GitHub slow-start caution window is engaged. Unset, unparseable, or non-positive values fall back to the default. |
| `HIVE_CLASSIC_NOT_PROTECTED_TTL` | No | `15m` | How long a "Branch not protected" answer from the classic `branches/{branch}/protection/required_status_checks` endpoint (a branch with rulesets and no classic protection) is remembered per repo and branch across `ReadBranchRules` (merge lane, red-main sweep, dashboard merge-lane and ACMM views), native merge-queue observation, `RequiredStatusCheckPolicy` (automerge and merge gates), and classic conversation-resolution checks (`src/pkg/github/branch_rules.go`). Rulesets are still read every call, and a rules-read error is never treated as "nothing required". Classic protection added to such a branch is seen once this runs out (or immediately when a `branch_protection_rule` webhook arrives). Go duration or whole minutes; `0` turns it off; unset or unparseable falls back to the default. A 403 or other 404 from that endpoint is remembered separately for `HIVE_REQUIRED_CHECKS_FORBIDDEN_TTL` (default `1h`). |
| `HIVE_REQUIRED_CHECK_DRIFT_LOOKBACK` | No | `336h` | How far back a check context counts as published when `SweepRequiredCheckDrift` (`src/pkg/github/required_check_drift.go`) compares the contexts branch protection requires against the ones the repository's workflows actually produced. A required context nothing published in the window is drift, reported on the authenticated status payload's health summary as one `required_check_drift:<repo>` row per repo with the exact recommended change (the public `/api/health/deep` serves only the aggregate count). Defaults to 14 days so a weekly scheduled job still counts. Go duration or whole minutes; unset, unparseable or negative falls back to the default. |
| `HIVE_GITHUB_ETAG_CACHE_MAX_MB` | No | `64` | Byte bound, in MiB, of the process-wide GitHub conditional-request (ETag) cache that turns repeat `GET`s into free `304`s. It counts what the cache holds: bodies of 1 KiB or more are kept gzip-compressed (GitHub JSON shrinks about 7x), plus the remembered headers. Raise it when `/api/gh-rate-limits` shows `etag_cache.bytes` at `max_bytes` and `evictions` climbing, which means the hive's repeat reads no longer fit. Unset, non-numeric, or non-positive values fall back to the default. Read once at process start. |
| `HIVE_DOSSIER_CACHE_MAX_ENTRIES` | No | `512` | Caps each public dossier cache. Bounds username-spray memory while keeping normal contributor reuse hot. |
| `HIVE_CONTRIBUTOR_KNOWLEDGE_EXPORT_MAX_FACTS` | No | `80` | Caps the number of facts returned by the contributor knowledge export API. Unset, non-numeric, or non-positive values fall back to the default. |
| `HIVE_CONTRIBUTOR_WAITING_RETENTION_DAYS` | No | `90` | Days the hub keeps a contributor waiting-list record ([#25003](https://github.com/hivecommons/hive/issues/25003)), counted from its answer, or from its start while unanswered. Unset, non-numeric, or non-positive values fall back to the default. |
| `HIVE_PUBLIC_REPOS` | No | none | Comma-separated, case-insensitive allowlist of additional Gource project names the dashboard's public war-room view may render, beyond the always-allowed default (`hive`). |
| `DEEPGRAM_API_KEY` | No | none | The hive owner's own Deepgram API key for Inbox transcription with `inbox.transcription.provider: deepgram`, or `auto` when whisper and Gemini are unavailable ([inbox-transcription.md](inbox-transcription.md)). Read at run time; `inbox.transcription.api_key_env` names a different variable. Never stored in `hive.yaml`, never shown (the UI reports only key present / missing). |
| `HIVE_INBOX_TRANSCRIPTION_MAX_DURATION_MINUTES` | No | `120` | Overrides `inbox.transcription.max_duration_minutes`: longer recordings are skipped before upload. Non-numeric or non-positive values fall back to the config / default. |
| `HIVE_INBOX_TRANSCRIPTION_MAX_BYTES` | No | `524288000` | Overrides `inbox.transcription.max_bytes`: an audio download larger than this is cut and the item skipped as too large. |
| `HIVE_INBOX_TRANSCRIPTION_MONTHLY_BUDGET_MINUTES` | No | `600` | Overrides `inbox.transcription.monthly_budget_minutes`: audio minutes this hive may send per UTC month. |
| `HIVE_INBOX_UPLOADS_MAX_FILE_BYTES` | No | `26214400` | Overrides `inbox.uploads.max_file_bytes`: the largest text document a drop may add ([inbox-uploads.md](inbox-uploads.md)). Non-numeric or non-positive values fall back to the config / default. |
| `HIVE_INBOX_UPLOADS_QUOTA_BYTES` | No | `2147483648` | Overrides `inbox.uploads.quota_bytes`: everything stored under `connector-state/uploads` on this hive. |
| `HIVE_INBOX_UPLOADS_MAX_FILES_PER_DROP` | No | `20` | Overrides `inbox.uploads.max_files_per_drop`: files in one drop or one upload request. |
| `HIVE_INBOX_UPLOADS_DOCUMENT_RETENTION_DAYS` | No | `0` | Overrides `inbox.uploads.document_retention_days`: days after which a text document's original is deleted (its extracted text and item stay); unset or `0` keeps originals. |
| `HIVE_INBOX_UPLOADS_MEDIA_RETENTION_DAYS` | No | `5` | Overrides `inbox.uploads.media_retention_days`: days after which an audio or video upload's original is deleted. |
| `HIVE_PDF_SANDBOX` | No | `/usr/local/bin/hive-pdftext` | The sandbox that reads PDFs dropped onto the Inbox out of process ([inbox-uploads.md](inbox-uploads.md)). |
| `HIVE_PDF_RUN_AS` | No | `hive-transcribe` | The uid the PDF sandbox runs as through su-exec; `self` runs it as the hive's own uid (development only). |
| `HIVE_PDF_MEMORY_MB` | No | `1024` | Address-space limit (prlimit `--as`) of the PDF sandbox, in MiB. |
| `HIVE_INBOX_TRANSCRIPTION_DAILY_MAX_ITEMS` | No | `20` | Overrides `inbox.transcription.daily_max_items`: transcription runs per UTC day. |
| `HIVE_INBOX_TRANSCRIBE_CONCURRENCY` | No | `1` | How many Inbox transcriptions run at once (capped at 8); queued runs wait for a free slot. Keep `1` with whisper, which decodes on the hive's own CPU ([inbox-transcription.md](inbox-transcription.md)). |
| `GEMINI_API_KEY` / `GOOGLE_API_KEY` / `GOOGLE_GENAI_API_KEY` | No | none | The hive's own Gemini API key, read in this order. Gemini model discovery already uses it; Inbox transcription with `inbox.transcription.provider: gemini` (or `auto` when whisper is unavailable) sends recordings to the Gemini API with it, in the `x-goog-api-key` header. Never stored in `hive.yaml`, never shown ([inbox-transcription.md](inbox-transcription.md)). |
| `HIVE_WHISPER_MODEL_DIR` | No | `/data/models/whisper` | Where the built-in whisper provider keeps its ggml model (`ggml-<model>.bin`, mode 0644). Air-gapped hives pre-seed the file here; it is checked against its pinned size and SHA-256 before use ([inbox-transcription.md](inbox-transcription.md)). |
| `HIVE_WHISPER_MODEL_DOWNLOAD` | No | `true` | `false` stops the hive from downloading a missing whisper model (air-gapped hives); whisper then reports *not ready* until the file is pre-seeded. |
| `HIVE_WHISPER_MODEL_BASE_URL` | No | the pinned `huggingface.co/ggerganov/whisper.cpp` revision | HTTPS mirror the whisper model is downloaded from (`<url>/ggml-<model>.bin`). The pinned SHA-256 still applies. |
| `HIVE_WHISPER_SANDBOX` | No | `/usr/local/bin/hive-whisper` | Path of the hive-whisper sandbox launcher. |
| `HIVE_WHISPER_ENGINE_DIR` | No | `/opt/hive-whisper/bin` | Directory holding the bundled `whisper-cli` and LGPL `ffmpeg`. |
| `HIVE_WHISPER_RUN_AS` | No | `hive-transcribe` | User the sandbox runs as (through su-exec). `self` runs it as the hive's own uid: weaker isolation, for development hosts without su-exec or the sandbox user. |
| `HIVE_WHISPER_MEMORY_MB` | No | `3072` | Address-space limit (RLIMIT_AS) for each sandboxed engine process, in MiB. |
| `HIVE_ADMIN_MCP_ENABLE_WRITES` | No | off | Turns on the admin MCP endpoint's write tools when `admin_mcp.writes_enabled` is unset. An owner-set config value overrides it in both directions once set; the stdio `hive-admin-mcp` binary keeps its own variable. Never a secret. |
| `HIVE_ADMIN_MCP_PENDING_FILE` | No | `/data/admin-mcp-pending-confirmations.json` | Where pending admin MCP write confirmations are stored, so a restart keeps an unexpired confirmation. |
| `HIVE_MUTATION_STATE_DIR` | No | `/data/convergence/mutation` | Directory the mutation-wire keeps its per-key state under. |
| `HIVE_AGENT_CACHE_DIR` | No | `<nous root>/cache/deps` | Agent cache root that Nous dependency setup reuses, so a prepared dependency tree survives a relaunch. |
| `HIVE_PUSH_BRANCH_MIN_INTERVAL` | No | `10m` | Least time between two push-relay pushes to the same open PR branch (a Go duration). A second push inside the window is parked and goes out with the commits added meanwhile, so fix commits share one head and one CI run. `0` turns pacing off. Pushes that answer a failed required check or a review ask are never paced. |

## Crux durable lanes

The `HIVE_LANES_*` variables belong to the **Hive process** and are read at boot.
`CRUX_LANES_CONFIG` belongs to **`crux serve`**, not to Hive or an agent session.
The Hive participant uses the Crux HTTP API as an ordinary project principal;
it does not connect directly to NATS or inherit broker, agent-control or forge
permissions. See [Crux durable lanes](crux-lanes.md) for registry configuration,
project capabilities, deployment requirements and recovery.

| Variable | Required | Default | Purpose |
|---|---:|---|---|
| `CRUX_LANES_CONFIG` | No | none (durable lanes disabled) | Crux server's lane configuration file, used when `crux serve --lanes-config` is absent. An explicit flag takes precedence. Broker credentials and project tokens are referenced by environment variable name in that file, not embedded as secret values. |
| `CRUX_RUNS_CONFIG` | No | none (no contained-run backend; saved run records are still served) | Crux server's contained-run configuration file, used when `crux serve --runs-config` is absent. An explicit flag takes precedence. |
| `HIVE_LANES_ADDRESS` | No | none (participant disabled) | Opts the Hive process into a Crux API endpoint. This is the Crux server address, not the NATS broker URL. |
| `HIVE_LANES_LANE` | Yes when `HIVE_LANES_ADDRESS` is set | none | Registered lane ID for the Hive participant. Missing lane, group or token logs an explicit configuration error and leaves participation disabled. |
| `HIVE_LANES_GROUP` | Yes when `HIVE_LANES_ADDRESS` is set | none | Registered delivery-group ID for Hive's claim loop; the configured project must have that group's work capability. |
| `HIVE_LANES_TOKEN` | Yes when `HIVE_LANES_ADDRESS` is set | none | Secret bearer token bound to Hive's ordinary project principal in the Crux registry. Supply it through Hive's launch environment/secret configuration; never print it or use the agent-control/admin token as an implicit lane grant. |
| `HIVE_LANES_SNAPSHOT_PROJECTS` | No | none (no snapshot handler registered) | Comma-separated explicit publisher-project allowlist for read-only `hive-governor-snapshot-request-v1` work. Use subject-safe IDs without surrounding whitespace. Requests must contain `{}`; this does not mirror events, execute prompts/tools or grant forge writes. |
| `HIVE_SUBSTRATE_BRIDGE_PORT` | No | `8477` | Port the `crux substrate-bridge` subcommand listens on when `-listen` is not given. The Substrate actor template exports it from `sandbox.substrate.bridge_port`. Read in `src/crux/cli/substrate_bridge.go`; a value outside 1-65535 is rejected. |

| `HIVE_ADVISOR_ENDPOINT` | No | `http://127.0.0.1:18447` | Advise endpoint base URL carried to advised agents, the way `HIVE_JEV_ENDPOINT` carries the Jev endpoint. |

## Generating and rotating `HIVE_DASHBOARD_TOKEN`

`HIVE_DASHBOARD_TOKEN` (and the `dashboard.auth_token` config key it falls back
to) is an opaque shared secret. The server does **not** enforce any format:

- **Format**: any non-empty string is accepted. It is not parsed as a UUID,
  JWT, or hex value — it is compared byte-for-byte (in constant time) against
  the `Authorization: ******` value on each API request.
- **Validation**: there is no startup validation and no minimum-length or
  entropy check. A weak or predictable value is accepted silently, so the
  burden of picking a strong value is entirely on the operator.
- **What it protects**: on a self-hosted (non-direct-route) hive this token is
  the *only* API credential — it gates agent logs, kick controls, and config
  reads/writes, and it doubles as the server-to-server `X-Hive-Internal`
  credential used by the local proxy. Treat it like a root password for the
  hive. On direct-route or hub-proxied spokes identity is per-user and the
  shared token is server-to-server only.
- **Transport**: clients must send the shared token in the `Authorization`
  header (`Bearer <token>` or the raw token value for legacy API clients).
  `?token=` query-string credentials are rejected because URLs are routinely
  recorded in ingress/access logs, browser history, screenshots, and shared
  links. Browser terminal opens first POST to `/api/terminal/handoff` with the
  caller's normal Authorization header or session cookie, then navigate with a
  short-lived single-use `code` that cannot be replayed. If a new spoke returns
  `401` for an old `?token=` terminal/log URL, upgrade the hub or client that
  generated that link.
- **Empty value**: leaving it unset leaves the dashboard API unauthenticated
  (unless direct-route per-user authorization is configured). Never deploy an
  internet-reachable hive without it.

### Precedence: `dashboard.auth_token`, `DASHBOARD_AUTH_TOKEN`, `HIVE_DASHBOARD_TOKEN`

Three sources can supply the same one shared token. The first non-empty value
wins and the rest are ignored:

1. `dashboard.auth_token` in `hive.yaml` (note that the shipped manifests set it
   to the `${HIVE_DASHBOARD_TOKEN}` placeholder, which the config resolver
   expands — so in those deployments the env var is what actually supplies it).
2. `DASHBOARD_AUTH_TOKEN` environment variable.
3. `HIVE_DASHBOARD_TOKEN` environment variable.

**Both env vars hold the token *value*, not a Kubernetes Secret name.** In
`src/deploy/k8s/deployment.yaml` the *name* of the Secret is `hive-secrets`; the
env var is populated from a key inside it via `secretKeyRef`. Setting either var
to something like `hive-secrets` configures that literal string as your
dashboard password.

Because both resolve to the same field, setting them to *different* values is
never useful — the lower-precedence one is silently discarded, which is a common
source of "I rotated the token but the old one still works" confusion. Pick one
variable per deployment and rotate that one.

Generate a strong value with a CSPRNG; 32 bytes (256 bits) of entropy is
recommended:

```sh
openssl rand -hex 32
# or
head -c 32 /dev/urandom | base64 | tr -d '=+/'
```

Placeholders like `your-dashboard-auth-token` in deployment examples must be
replaced — any string "works", but a guessable token is a full-access
credential.

**Rotation**: the token is read at process start and compared per request, so
rotating is: update the env var / Kubernetes Secret / `config.env`, then
restart the container or pod. The old token stops being accepted as soon as
the process restarts with the new value; there is no separate session
invalidation step (browser device-flow sessions use their own cookies and are
unaffected). Update any `hivectl` environments and other API clients to the
new value at the same time.

## Deployment entrypoint and proxy knobs

| Variable | Required | Default | Purpose |
|---|---:|---|---|
| `HIVE_API_PORT` | No | `3002` | Internal Go API port used by `src/deploy/entrypoint.sh`. |
| `HIVE_PROXY_PORT` | No | `3001` | Node reverse-proxy/front-door port used by `src/deploy/entrypoint.sh`. |
| `HIVE_STATIC_DIR` | No | `/opt/hive/proxy/public` | Static asset directory for the Node proxy. |
| `HIVE_OUTPUT_LOG_DIR` | No | `/data/.hive/logs` | Directory (`0700`, files `0600`) where the hive keeps the `proxy`, `hive-output`, `litellm` and `requests` log sources read by the admin MCP `log_read` tool ([#11944](https://github.com/hivecommons/hive/issues/11944)); each keeps at most 5 files of 10 MiB and nothing older than 7 days. The `starts` and `crash` sources ([#11945](https://github.com/hivecommons/hive/issues/11945)) live here too: `starts.log` (newest 200 lines), one `start-<id>.json` per start still running or not yet judged, and at most 10 `crash-<UTC time>.log` files of 1 MiB. See [design/admin-mcp.md](design/admin-mcp.md#output-and-request-log-sources). |
| `HIVE_PROXY_EGRESS_MARK` | No | `0x1112` | Packet mark exempted from the MITM egress redirect. |
| `HIVE_PROXY_ADVISORY_OK` | No | `false` | Allows the spoke to start when the forced-proxy egress redirect cannot be installed (no `CAP_NET_ADMIN`/iptables). Enforcement becomes advisory-only — agents can bypass the proxy. Also gates whether the Go proxy trusts a self-asserted `Proxy-Authorization` header as agent identity when its UID map is unavailable (N7, #3841) — off by default, an unidentified caller is treated as `ADVISORY` (writes blocked) rather than whatever name it claims. See [security-model.md](security-model.md#5-network-and-credentials). |
| `HIVE_PROXY_ALLOW_PRIVATE_FORWARD` | No | `false` | Lifts the proxy's destination guard ([#14082](https://github.com/hivecommons/hive/issues/14082), [#16785](https://github.com/hivecommons/hive/pull/16785)). Off by default: a plain-HTTP (non-CONNECT) forward, a CONNECT to a host the proxy does not inspect, and a transparent-TLS passthrough are each dialled only when the resolved address is globally routable, so an agent cannot use the proxy to reach loopback services beside it, the link-local cloud metadata endpoint (`169.254.169.254`), RFC 1918/CGNAT cluster addresses or multicast, and the refusal is a `403` naming the class. Only the exact string `true` turns it on, and it lifts the guard for all three legs at once, for deployments that genuinely egress to a private network through the proxy (a LAN mirror on a native install); the proxy logs a boot-time warning when it is set. Loopback refusals stay at `DEBUG` and are not counted as violations, because agents are already handed `NO_PROXY` for loopback (#14076). The credential broker host and the agent's own http(s) MCP connection hosts are also in `NO_PROXY`, so they bypass the guard without lifting it (see `NO_PROXY` below). With the guard lifted, the inference translator also stops trusting the proxy UID (`dev`, 1001 on v5 pods): agents that run as the hive user without a per-agent UID are refused with `reason=proxy_uid_private_forward` ([#18061](https://github.com/hivecommons/hive/issues/18061), [#14448](https://github.com/hivecommons/hive/issues/14448)). |
| `HIVE_DATA_DIR` | No | `/data` | Directory on the hive volume where the sandbox GitHub read relay keeps `sandbox-read-relay-keys.json`: the sha256 digest, agent name and repository scope of each live Job key (mode 0600, never the key), so a hive restart does not revoke the keys of running Jobs ([#24623](https://github.com/hivecommons/hive/issues/24623)). |
| `HIVE_AGENT_PROSE_FILTER` | No | on | Rewrites em-dashes (and spaced en-dashes) in text an agent wrote itself: its GitHub and Linear writes through the egress proxy (JSON text fields only) and its HEAD commit message in the push broker. `false`, `0`, `off` or `no` turns it off. Text hive composes is always filtered. See [outbound-prose.md](outbound-prose.md) ([#19103](https://github.com/hivecommons/hive/issues/19103)). |
| `HIVE_AGENT_AI_ATTRIBUTION_FILTER` | No | on | Keeps AI tool attribution (a `Co-authored-by:` naming Claude, Copilot or another AI tool, or a "Generated with" footer, and on a commit a hive lane wrote itself a `Signed-off-by:` naming one) out of agent work: the egress proxy removes it from agent-written PR, issue and comment text and refuses an in-pod lane push whose commits carry it, the push broker removes it from the lane's outgoing commits (refusing only when it cannot rewrite them), and hive's PR, issue and comment relays drop it. Human co-authors are never touched, and a `Signed-off-by:` is removed or refused only in that lane-commit case (a squash message and a person's commit keep theirs). `false`, `0`, `off` or `no` turns it off, and also turns off the worker git hooks and the lent-push check. The squash message hive builds is always filtered. See [outbound-prose.md](outbound-prose.md#ai-tool-attribution) ([#20620](https://github.com/hivecommons/hive/issues/20620), [#26730](https://github.com/hivecommons/hive/issues/26730)). |
| `HIVE_AGENT_STRIP_AI_COAUTHORS` | No | off | Worker-side opt-in, read in the environment of a local worker (`bin/scanner-worker.sh`, `bin/reviewer-farm.sh`), a contributor container or a local-mode contributor. Off, a `Co-authored-by:` or `Assisted-by:` naming an AI tool and a "Generated with" footer pass untouched, as CONTRIBUTING.md welcomes them; only a `Signed-off-by:` naming a tool or a model is removed by the worker `commit-msg` hook and refused by its `pre-push` hook and the relay's lent fix push (in the contributor container, the pre-existing template hook from #26741 keeps removing tool co-authors from container commits whatever this switch says). `true`, `1`, `on` or `yes` makes those three steps treat the attribution lines the same way, starts a local worker's Claude Code with its attribution keys off, and seeds `includeCoAuthoredBy: false` for the Copilot CLI in the container. It does not change the hub's own filters (`HIVE_AGENT_AI_ATTRIBUTION_FILTER`). See [outbound-prose.md](outbound-prose.md#worker-git-hooks) ([#26730](https://github.com/hivecommons/hive/issues/26730)). |
| `HIVE_PROXY_INJECT_GH_AUTH` | No | unset (off on every hive, including hosted) | Exact `true` enables proxy-side App-token injection. **Requires GitHub App auth. Refuses startup (exit 19) with `HIVE_PROXY_ADVISORY_OK=true`.** Other spellings do not enable it. Read [behavior and exceptions](#proxy-credential-injection). |
| `HIVE_PROXY_LANE_GITHUB_TUNNEL` | No | unset (off) | Operator rollback for the person's-PR guard. The proxy normally terminates TLS for lanes and unidentified callers to `github.com` and verified registered GHE hosts, relaying requests with their original credentials and refusing pushes onto a person's PR branch. Other requests pass through and each connection closes after one request. A tunneled CONNECT to `:443` is checked for an inner ClientHello naming an intercepted GitHub host; malformed and IP-literal SNI are refused. HTTPS by address without SNI, SSH on `:443` to GitHub, GitLab and Bitbucket, and people's dashboard terminal sessions keep their tunnels. Exact `true` restores the unread tunnel for these guarded paths, including GHE, and logs a boot warning. |
| `HIVE_PROXY_GHE_HOSTS` | No | unset | JSON array of GitHub Enterprise hostnames to register with the proxy, for example `["github.example.com"]`. |
| `HIVE_PROXY_GHE_CA_BUNDLES` | No | unset | JSON object mapping registered GHE hostnames to PEM CA bundle paths readable by the proxy, for example `{"github.example.com":"/etc/hive/ghe-ca.pem"}`. The proxy checks each registered host's bundle and TLS handshake at startup; only a validated host is routed through the person's-PR guard. A host with a bundle that has not validated (unreachable, slow, unreadable or wrong CA) is denied to lanes and unidentified callers with a 403 naming this variable, and validation is retried in the background (see `HIVE_PROXY_GHE_RETRY_INITIAL`) until it succeeds, with no restart; the bundle file is re-read on each attempt. The hive's own control plane and `HIVE_PROXY_LANE_GITHUB_TUNNEL=true` keep the tunnel. A host with no bundle keeps its existing tunnel. State (`validated`, `pending`, `failed` plus last error) appears in gateway health as `ghe:<host>` while not validated, and each state change logs once. Bundles are scoped to their host, do not modify system trust, and do not enable credential injection. |
| `HIVE_PROXY_GHE_RETRY_INITIAL` | No | `5s` | First delay before retrying validation of an unvalidated GHE host. Go duration; doubles after each failure up to `HIVE_PROXY_GHE_RETRY_MAX`. |
| `HIVE_PROXY_GHE_RETRY_MAX` | No | `5m` | Upper bound on the GHE validation retry delay. Go duration. |
| `HIVE_UPSTREAM_PROXY_CA_FILE` | No | unset | PEM bundle added to the trust pool for TLS legs chained through the upstream proxy (`network.upstream_proxy.ca_file`), for example cortex's bridge CA. An unreadable or empty bundle is logged at boot and the whole upstream-proxy block is ignored, so egress goes direct. See [rossoctl-backends.md](design/rossoctl-backends.md). |
| `HIVE_MOCA_CONTROL_URL` | Only with the opt-in rossoctl backend registered from the environment | unset | moca control-plane endpoint (`http` or `https`, no credentials). The hive normally takes it from `rossoctl.control_url` in hive.yaml; a missing value fails closed at boot. See [rossoctl-backends.md](design/rossoctl-backends.md). |
| `HIVE_MOCA_HARNESS_URL` | Only with the opt-in rossoctl backend registered from the environment | unset | moca harness endpoint that runs each turn. Normally `rossoctl.harness_url` in hive.yaml. |
| `HIVE_MOCA_API_TOKEN` | Only with `rossoctl.enabled: true` | unset | moca control-plane API token. The variable name is configurable with `rossoctl.token_env`; the token is never stored in hive.yaml and never handed to an agent. |
| `HIVE_AUTHZ_SHADOW` | No | unset (off) | Parseable true value (`true`, `1`) turns on the authorization decision seam in shadow mode ([design](design/authorization-decision-point.md), RFC #18988 phase 0/1): the push broker's changed-files guard is re-evaluated by `authz.Decide` after it decides, one decision event per call is kept on a bounded in-memory stream and a difference from the guard is logged. It enforces nothing and changes no behaviour. Read once at first use, so a change needs a restart. |
| `HIVE_AUTHZ_SHADOW_BUFFER` | No | `1000` | Number of decision events the shadow stream keeps (oldest evicted first, evictions counted). Positive integer, capped at `10000`; anything else uses the default. Only read when `HIVE_AUTHZ_SHADOW` is on. |
| `HIVE_DEPLOYMENT_RUNTIME` | No | none (config `deployment.runtime` fallback; hub-registered Kubernetes hives are auto-detected) | Declares the deployment runtime (`kubernetes`, `podman-quadlet`, or `docker-compose`) so the dashboard can offer standalone upgrades. Unset/unrecognized means `unknown` and the upgrade button stays hidden. See [dashboard-standalone-upgrades.md](dashboard-standalone-upgrades.md). |
| `HIVE_DEPLOYMENT_PODMAN_MODE` | Only when runtime is `podman-quadlet` | none (config `deployment.podman_mode` fallback) | `rootless` (`systemctl --user`) or `rootful` (system manager). Without an explicit mode the Podman/Quadlet upgrade path stays disabled. |
| `HIVE_DASHBOARD_UPGRADE_HELPER` | No | config `deployment.upgrade_helper` fallback, then `/usr/local/libexec/hive-dashboard-upgrade-helper` | Absolute path to the standalone upgrade helper executable the dashboard invokes. Must be a regular, executable file at an absolute path or the upgrade button stays hidden. See [dashboard-standalone-upgrades.md](dashboard-standalone-upgrades.md). |
| `HIVE_GIT_BOT_EMAIL_DOMAIN` | No | `hive.kubestellar.io` | Domain of the bracket-free bot sign-off address `<slug>@<domain>`. With `github.app_signed_commits` on, the PR-request watcher re-addresses any `<slug>[bot]@users.noreply.github.com` `Signed-off-by` trailer it copies into the GitHub-signed commit to this form, because probot-dco rejects the bracketed local-part as a malformed email ([#6251](https://github.com/hivecommons/hive/issues/6251)); on v4 `src/deploy/entrypoint.sh` mints the agents' pane identity under the same domain ([#6276](https://github.com/hivecommons/hive/pull/6276)). A plain hostname only (`[A-Za-z0-9.-]`); anything else falls back to the default. |
| `HIVE_TMUX_HISTORY_LIMIT` | No | `50000` | tmux scrollback depth applied when an agent session is created (positive integer; the authoritative knob for terminal scrollback and full-log capture). |
| `HIVE_AGENT_RESOURCE_LIMITS` | No | on | Set `off` to stop giving each agent session its own memory and CPU limit ([#22206](https://github.com/hivecommons/hive/issues/22206)). When on, hive moves every agent's tmux pane into a cgroup v2 child of its own cgroup (`agent-<name>`, with hive itself in a `hive` leaf) carrying `memory.max`, `memory.high` (90%), `memory.swap.max` (25%) and `cpu.max`, and passes the same limits to Podman sandbox runs as `--memory`, `--memory-swap` and `--cpus`. If the cgroup is not writable (cgroup v1, read-only `/sys/fs/cgroup`) hive logs one WARN and agents run unlimited as before. |
| `HIVE_AGENT_MEMORY_MAX` | No | 3/4 of the hive's memory (its cgroup `memory.max`, else `MemTotal`) divided by half the agent count, at least 2 GiB | Per-agent memory limit: bytes, a `K`/`M`/`G`/`T` size such as `4G`, or `max` for none. |
| `HIVE_AGENT_CPU_MAX` | No | half the hive's CPUs, at least 1 | Per-agent CPU limit in cores (e.g. `2.5`), or `max` for none. |
| `HIVE_CUSTOMERS_ENABLED` | No | config `customers.enabled` (default on) | Turns the Customers section and its people store on or off; `false` opens no store, runs no sweep and hides the section, overriding config. Nothing the store holds leaves the hive. |
| `HIVE_CUSTOMERS_INFERENCE_ENABLED` | No | config `customers.inference.enabled` (default off) | Turns goal and satisfaction suggestions on or off, overriding config. Needs Customers on. When on, a customer's own issues, pull requests and approved mail are sent to the meetings model; every suggestion waits for a person to confirm, edit or reject it. |
| `HIVE_CUSTOMERS_AVATARS_ENABLED` | No | config `customers.avatars.enabled` (default on) | Turns GitHub pictures on the Customers list on or off, overriding config. On, the viewer's browser requests `https://avatars.githubusercontent.com/<login>` with no referrer for each person with a confirmed GitHub login; off, the list shows initials and makes no request to GitHub. |
| `HIVE_CUSTOMERS_HUB_IMPORT_ENABLED` | No | config `customers.hub_import.enabled` (default off) | Turns the Customers hub import on or off, overriding config. Needs Customers on and a hub registration. When on, the hive posts salted hashes of its confirmed customers' GitHub logins to the hub hourly and on accept; the hub answers with the real name a person entered there and consented to share with this hive, and with a grant holder's labeled public country and organization. See [customers-hub-consent](design/customers-hub-consent.md). |
| `HIVE_CUSTOMERS_PROFILE_FILL_ENABLED` | No | config `customers.profile_fill.enabled` (default off) | Turns the Customers profile fill on or off, overriding config. Needs Customers on; independent of the mention search. When on, the hive reads each confirmed customer's own public profile on the hive's forge (GitHub, GitHub Enterprise, GitLab or Gitea/Forgejo) by login, and a connected Linear workspace's member name by a confirmed email, and fills only empty fields (or fields an earlier fill wrote), never a value set by hand or from the hub. At most `customers.profile_fill.max_requests_per_hour` requests an hour (default 60); stands down while the GitHub quota is low and backs off on a rate limit. See [customers](design/customers.md#profile-fill). |
| `HIVE_CUSTOMERS_MENTION_SEARCH_ENABLED` | No | config `customers.mention_search.enabled` (default off) | Turns the accept-time GitHub mention search on or off, overriding config. Needs Customers on. When on, accepting a suggested GitHub login makes at most two GitHub search requests for that login, counted against the shared API budget. |
| `HIVE_CUSTOMERS_ENRICHMENT_ENABLED` | No | config `customers.enrichment.enabled` (default on) | Turns Customers enrichment (public affiliation and activity for confirmed customers) on or off, overriding config. Needs Customers on; each source has its own switch. `false` turns every source off. See [customers-enrichment](customers-enrichment.md). |
| `HIVE_WORKFLOW_TASKS_ENABLED` | No | config `workflow.tasks.enabled` (default off) | Turns executable task workflows on or off, overriding config. Off, no runner starts and the `hive-step-done` drop box is not created. See [task workflows design](design/task-workflows.md). |
| `HIVE_WORKFLOW_TASKS_MAX_CONCURRENT_STEPS` | No | config `workflow.tasks.max_concurrent_steps` (default 4, at most 64) | Hive-wide cap on task workflow steps running at once. |
| `HIVE_WORKFLOW_TASKS_DEFAULT_STEP_TIMEOUT` | No | config `workflow.tasks.default_step_timeout` (default `60m`) | Per-attempt timeout for a step that sets none (Go duration, at most 24h). |
| `HIVE_WORKFLOW_TASKS_REPORT_GRACE` | No | config `workflow.tasks.report_grace` (default `30s`) | How long after a step's agent turn ends the runner waits for its `hive-step-done` report before failing the attempt. |
| `HIVE_WORKFLOW_TASKS_SCHEDULES_ENABLED` | No | config `workflow.tasks.schedules_enabled` (default on) | Stops every task workflow cron schedule without editing specs when false. |
| `HIVE_WORKFLOW_TASKS_RETENTION_RUNS` | No | config `workflow.tasks.retention_runs` (default 50) | Finished runs kept per task workflow. |
| `HIVE_WORKFLOW_TASKS_RETENTION_DAYS` | No | config `workflow.tasks.retention_days` (default 30) | Finished task workflow runs older than this are pruned. |
| `HIVE_WORKFLOW_TASKS_TRIGGER_TOKENS_ENABLED` | No | config `workflow.tasks.trigger_tokens_enabled` (default on) | When false, scoped run-trigger tokens are refused and only the owner can start runs. |
| `HIVE_WORKFLOW_TASKS_MAX_ACTIVE_RUNS` | No | config `workflow.tasks.max_active_runs` (default 8, at most 256) | Hive-wide cap on task workflow runs active at once. A workflow never has more than one active run; a start past either limit is refused. |
| `HIVE_WORKFLOW_TASKS_NOTIFY_ENABLED` | No | config `workflow.tasks.notify.enabled` (default off) | Hive-wide switch for outbound task workflow run and step notifications. A workflow sends only while this is on, its `spec.notify.url` is set and it has a signing secret. See [Task workflow notifications](workflows/task-workflow-notifications.md). |
| `HIVE_TASK_WORKFLOWS_DATA_DIR` | No | config `data.workflows_dir`, then `/data` | Root under which task workflow definitions and runs are stored (in `task-workflows/`). |
| `HIVE_CUSTOMERS_ENRICHMENT_GITDM_ENABLED` | No | config `customers.enrichment.gitdm.enabled` (default on) | Turns the gitdm affiliation source on or off, overriding config. Requires enrichment on. It downloads the public cncf/gitdm files and matches on the hive; nothing about a person is sent. |
| `HIVE_CUSTOMERS_ENRICHMENT_GITDM_REFRESH_INTERVAL` | No | config `customers.enrichment.gitdm.refresh_interval`, then `24h` | How often the gitdm files are downloaded again, as a Go duration. Values below `1h` are raised to it; an unparsable value uses the default. |
| `HIVE_CUSTOMERS_ENRICHMENT_DEVSTATS_ENABLED` | No | config `customers.enrichment.devstats.enabled` (default: on only when a managed repo belongs to a CNCF project, off otherwise and while detection has not succeeded) | Turns the devstats activity source on or off, overriding config and CNCF-project detection. Requires enrichment on. When on, a confirmed customer's GitHub login (never an email) is sent to CNCF devstats; set `false` to make sure none is. See [CNCF-project detection](customers-enrichment.md#cncf-project-detection). |
| `HIVE_CUSTOMERS_ENRICHMENT_DEVSTATS_HOURLY_LIMIT` | No | config `customers.enrichment.devstats.hourly_limit`, then `30` | devstats lookups all people may make in one hour, capped at `120`. |
| `HIVE_CUSTOMERS_ENRICHMENT_CROWDDEV_ENABLED` | No | config `customers.enrichment.crowddev.enabled` (default off) | Turns the crowd.dev (LFX Insights) source on or off, overriding config. Inert without a token. |
| `HIVE_CUSTOMERS_ENRICHMENT_AUTO_ACCEPT` | No | config `customers.enrichment.auto_accept`, then `off` | The enrichment auto-accept policy: `off` (every provider value is a suggestion) or `gitdm_high` (a current gitdm affiliation matched by GitHub login fills an organization field that is empty or automatic; never a value set by hand or shared from the hub, and it stays dismissible). Off whenever gitdm is off; an unknown value means `off`. |
| `HIVE_CUSTOMERS_STORE` | No | ignored | **Retired ([#20150](https://github.com/hivecommons/hive/issues/20150)).** colony is the only Customers store: person records and enrichment live in `/data/customers/colony.db` and nothing writes `people.json` or `enrichment.json`. `json`, `shadow` or an unknown value here or in `customers.store` is logged at startup and colony is used; `colony` and `colony-only` are accepted and mean the same. A hive that ran on `json`, `shadow` or `colony` imports both files on its first start, verifies the copy, and renames them `*.migrated` (never deleted); `hive colony export --format hive-people-json` writes them back out. A `colony.db` that cannot be opened leaves the Customers section off and every file untouched. See [colony-customer-data-backend](design/colony-customer-data-backend.md#migration). |
| `HIVE_CUSTOMERS_ENRICHMENT_CROWDDEV_TOKEN` | No | unset | The crowd.dev API token, winning over the keystore-sealed token file. A secret. |
| `HIVE_CUSTOMERS_ENRICHMENT_CROWDDEV_TOKEN_FILE` | No | config `customers.enrichment.crowddev.token_file`, then `/data/secrets/customers_crowddev_token` | Where the keystore-sealed crowd.dev token lives. Settings writes it through `POST /api/customers/enrichment/settings`. |
| `HIVE_SESSIONS_ENABLED` | No | config `dashboard.sessions.enabled` (default on) | Turns the dashboard Inception (spek) sessions feature (interactive CLI terminals, `/api/sessions`) on or off; `false` hides it, overriding config. Limits: `HIVE_SESSIONS_MAX`, `HIVE_SESSIONS_MAX_PER_USER`, `HIVE_SESSIONS_IDLE_TTL_HOURS`. Workspace: `HIVE_SESSIONS_WORKSPACE_REPO` (the `org/repo` sessions open in, default `project.org/primary_repo`), `HIVE_SESSIONS_WORKSPACE_DIR` (root of the one shared clone per repo, `<dir>/<org>/<repo>`, and of each session's own git worktree of it, `<dir>/.sessions/<id>/<org>/<repo>` on branch `hive-session/<id>`; sessions share commits and branches but not uncommitted edits or `.spektacular/` state; default `/data/session-sandbox/workspace`), `HIVE_SESSIONS_GID` (the sessions-only group that shares the clone, default 20000). Inbox seeds: `HIVE_SESSIONS_SEED_MAX_BYTES` (cap on one item's enveloped text in `.hive/inbox/`, default 524288); see [Sessions API](api-reference/sessions.md). |
| `HIVE_SESSIONS_AUTOSTART` | No | config `dashboard.sessions.autostart` (default on) | Turns the session startup auto-answer on or off, overriding config: when a session starts the hive answers the vendor CLI's startup screens (first-run notice, trust for the session's folder, onboarding) so its first request runs unattended. It never answers a permission prompt or a login screen. `HIVE_SESSIONS_AUTOSTART_WINDOW_SEC` (default `90`) bounds how long it answers for after a start. See [Startup auto-answer](api-reference/sessions.md#startup-auto-answer). |
| `HIVE_SESSIONS_PUBLISH` | No | config `dashboard.sessions.publish` (default off) | Opts this hive in to publishing a session's work on its behalf, overriding config: pushing only the session's own `hive-session/<id>` branch (never forced) and filing issues only in the session's own workspace repository. The session itself still holds no hive credential. Unset or `false` keeps publishing off (#21597). |
| `HIVE_TTYD_HISTORY_LIMIT` | No | `50000` | Defense-in-depth history-limit raise applied at browser attach time; only affects panes created after attach. |
| `CRUX_SESSION_BACKEND` | No | `tmux` | What agent and dashboard sessions run on: `tmux`, or `libghostty` through `crux-tmux`, which takes tmux's command line ([differences](https://github.com/hivecommons/crux/blob/main/docs/crux-tmux.md)). Needs an image built with `--build-arg CRUX_TMUX_REF=<hivecommons/crux commit or tag>`; without `crux-tmux` sessions fail to start rather than fall back. End running sessions before changing it: both use the same sockets, and either refuses the other's. |
| `HIVE_TMUX_PANE_WIDTH` | No | `200` | Column count agent tmux sessions are created with. A detached tmux session defaults to 80 columns because no attached client supplies a size. |
| `HIVE_KICK_LOG_DIR` | No | `/data/logs/kicks` | Root directory per-kick log archives are written under. On the persistent volume so archives survive restarts, pod rolls, and image upgrades. |
| `HIVE_KICK_LOG_RETENTION` | No | `10` | Archived kick logs kept per agent. `0` disables archiving entirely. |
| `HIVE_KICK_LOG_MAX_BYTES` | No | `67108864` (64 MiB) | Per-agent total size cap across archived kick logs. |
| `HIVE_KICK_LOG_SOURCE` | No | `scrollback` | What kick logs (archives and the live full log) are built from ([#11762](https://github.com/hivecommons/hive/issues/11762)). `scrollback` is the tmux capture. `transcript` renders the backend CLI's own transcript (Copilot CLI `~/.copilot/session-state/<id>/events.jsonl`, Claude Code `~/.claude/projects/<cwd>/<session>.jsonl`, IBM Bob 2.x task messages in `~/.bob/db/bob.db`, read with `node:sqlite`) as plain text with every tool call, its full arguments and full output; `auto` does the same when the backend has a reader. A missing, stale or unparseable transcript falls back to the scrollback with one warning. An over-cap transcript keeps its head and tail around a `[… N bytes omitted …]` marker. Unknown values mean `scrollback`. When set, overrides the dashboard setting **Settings → Logging → Kick log source** (`governor.logging.kick_log_source`); leave it unset to let the dashboard control the source. |
| `HIVE_PR_FOLLOWUP_RESUME` | No | `turn.pr_follow_up.enabled` (default `false`; also a toggle under Settings > Features) | Process-level override for PR follow-up session resume ([#9583](https://github.com/hivecommons/hive/issues/9583)): `true` routes CI failures, changes-requested reviews, new review-bot threads and comments from people with write access on a PR this hive opened back into the CLI session that authored it while that session is still live, and adds the PR's handoff note to the agent's next fresh kick when it is not; `false` is the one-step rollback to the fix-before-new path. Wins over the dashboard toggle. See [PR follow-up session resume](design/pr-follow-up-resume.md). |
| `HIVE_PR_FOLLOWUP_MAX_AGE` | No | `turn.pr_follow_up.max_age`, then `24h` | How long after a PR opens its authoring session stays eligible for resume (Go duration). Invalid or non-positive values fall back to `24h`. |
| `HIVE_PR_FOLLOWUP_RETENTION` | No | `turn.pr_follow_up.retention`, then `336h` | How long a PR follow-up pointer and its handoff note are kept at all (Go duration). Pointers are deleted as soon as the PR merges or closes; this is the backstop for PRs whose end the hive never observes. Invalid or non-positive values fall back to `336h` (14 days). |
| `HIVE_PR_FOLLOWUP_RESUME_ID_MAX_AGE` | No | `turn.pr_follow_up.resume_id_max_age`, then `72h` | How long a backend-native resume id captured when the PR opened ([#9606](https://github.com/hivecommons/hive/issues/9606)) is still offered to a later session (Go duration). Past it, or once the transcript is gone, only the handoff note is handed on. Invalid or non-positive values fall back to `72h`. |
| `HIVE_PR_FOLLOWUP_DIR` | No | `/data/turn/pr-followups` | Directory the per-PR follow-up pointers (`pkg/turn` envelopes) are persisted under. On the persistent volume so pointers and queued follow-ups survive restarts. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | No | none | OTLP/HTTP exporter endpoint for traces and metrics (`github.*`, `forgestate.*`, `webhook.*`). Both stay disabled while unset; see `operator-reference.md` § OpenTelemetry. |
| `HIVE_WIKI_GIT_URL` | No | none | Optional wiki vault URL cloned into `/data/vaults/hive-wiki` on first boot. |
| `HIVE_PROMPT_SOURCE_MAX_BYTES` | No | `98304` (`promptsrc.DefaultMaxPromptBytes`, 96 KiB) | Size cap on a GitHub `prompt_source` kick template ([#12130](https://github.com/hivecommons/hive/issues/12130)). A body over the cap is **rejected whole, never truncated**: the kick falls back to the last successfully fetched copy, then the inline template chain, and logs `prompt from GitHub exceeds size cap; REJECTED whole` with repo, path, size and cap. Accepts a byte count or `KiB`/`MiB` suffix (`128KiB`); unparseable values keep the default. The largest shipped template is ~33 KiB, so the default leaves >2× headroom — raise it only for a real template that outgrows that. |

### Proxy credential injection

**Before enabling:** `HIVE_PROXY_INJECT_GH_AUTH=true` must not be combined with
`HIVE_PROXY_ADVISORY_OK=true`. The spoke refuses to start with exit code **19**:
advisory mode permits self-asserted agent identity, which could obtain another
agent's injected token. A PAT-only hive has no App token to inject.

**Accepted setting:** only exact lowercase `true` enables injection.
Unset is off; `false` explicitly records the opt-out on the pod spec.
`1`, `TRUE`, `yes` and every other spelling are off, logged at **ERROR** on
boot and shown as Security-tab coherence warnings because real tokens remain
in the agent cache.

**Pushes are inspected too.** With injection on, the proxy decrypts
`github.com` traffic, so it also reads in-pod `git push` bodies and applies the
push broker's sign-off rules to them
([#19297](https://github.com/hivecommons/hive/issues/19297)): a commit the lane
authored and committed must carry the lane's `Signed-off-by`, and a lane
sign-off on a commit someone else authored or committed is refused. It fails
closed, so a push whose body is over 64 MiB, whose pack cannot be parsed, or
that holds a commit object over 1 MiB is refused as well. Every refusal carries
the reason code `push_signoff` (see
[github-cli-compact.md](github-cli-compact.md)). This is a best-effort guard,
not the enforcement point: commits made through the REST or GraphQL APIs are
not inspected, Gitea and Forgejo hosts are not checked, and GitHub-side DCO
stays the hard gate. Without injection, in-pod pushes are tunnelled unread.

<details>
<summary>Token handling, verification and provisioning history</summary>

- Hive keeps tier-scoped App tokens in memory. The man-in-the-middle (MITM)
  proxy strips agent-supplied `Authorization` on GitHub hosts and attaches
  the real token for the Unix-user-ID (UID) identified agent.
- The readable token cache and derived `GH_TOKEN`/`GITHUB_TOKEN` contain only
  `hive-proxy-injected-<agent>`, an inert placeholder.
- **Exception:** Copilot CLI's `/copilot_internal/` authentication exchange
  keeps the agent's own credential.
- Check the boot log `proxy GitHub auth injection: on|off (<reason>)` and
  dashboard Security tab. Unset reports
  `off (opt-in: set HIVE_PROXY_INJECT_GH_AUTH=true)`.
- Current provisioning renders no value on newly created spokes. The brief
  hosted default-on behavior in #9597/#9625 was reverted by
  [#9586](https://github.com/hivecommons/hive/issues/9586).

Implementation background: [#1861](https://github.com/hivecommons/hive/issues/1861)
and [network/credential controls](security-model.md#5-network-and-credentials).

</details>

## Inference, CLI backends, and agents

| Variable | Required | Default | Purpose |
|---|---:|---|---|
| `HIVE_VLLM_ENDPOINT` | No | unset in code; hosted provisioning or an explicit deployment may set a cluster-reachable endpoint | Comma-separated vLLM endpoint list. Unset disables the built-in vLLM gateway route. |
| `HIVE_LLMD_ENDPOINT` | No | `http://hive-llm-d-epp.hive-inference.svc.cluster.local:8000` (code default; `src/deploy/k8s/deployment.yaml` sets the same value) | Comma-separated llm-d endpoint list. |
| `HIVE_LITELLM_ENDPOINT` | No | YAML `governor.litellm.endpoint`; unset means LiteLLM is unregistered unless `local_proxy` is true | Runtime LiteLLM base URL override. |
| `HIVE_VLLM_API_KEY` | No | none | Default bearer token for vLLM model discovery when no backend-specific `api_key_env` or file resolves. |
| `HIVE_LLMD_API_KEY` | No | none | Default bearer token for llm-d model discovery when no backend-specific `api_key_env` or file resolves. |
| `HIVE_LITELLM_API_KEY` | No | `/secrets/litellm_api_key` or `/data/secrets/litellm_api_key` may be used first | Default LiteLLM API key environment variable. |
| `HIVE_VLLM_MODELS` | No | static fallback aliases | Comma-separated vLLM model IDs used when discovery returns none. |
| `HIVE_LLMD_MODELS` | No | static fallback aliases | Comma-separated llm-d model IDs used when discovery returns none. |
| `HIVE_LITELLM_MODELS` | No | static fallback aliases | Comma-separated LiteLLM model IDs used when discovery returns none. |
| `HIVE_BOB_API_KEY` | Required only for Bob agents in pods unless a key file is mounted or saved on `/data` | `/secrets/bob_api_key` or `/data/secrets/bob_api_key` may be used first | Hive-side Bob API key source. The value is injected into Bob as `BOBSHELL_API_KEY`; Bob HTTP 401 / invalid-or-expired verification failures are surfaced as credential refresh / login-required problems. |
| `HIVE_BOB_API_URL` | No | `https://api.us-east.bob.ibm.com` | Bob key-test endpoint base URL override. |
| `HIVE_BOB_DANGEROUSLY_ALLOW_HOST_STATE` | No | unset | Set to `1` on the hive process to stop Hive adding the host-state commands (`sudo`, `rpm-ostree`, `bootc` and similar) to every Bob agent's denied commands; read in `src/crux/agent/bob_restrictions.go`. Also honored by `just contribute-hive bob local`, the Bob container entrypoint and `hive-bob-guard install` (`src/crux/bobguard`), where it skips the local deny-list. See [restricting a Bob agent](bob-agent-restrictions.md). |
| `HIVE_KIRO_API_KEY_FILE` | No | `/secrets/kiro_api_key` | Path (never the value) of the Kiro API key file that Hive reads when it launches a `pi` agent on a `kiro-api-key/*` model. The path must be under `/secrets` or `/data/secrets`. The file is read only when such an agent exists, and that agent does not launch if the file is missing or empty. See [Kiro on hosted pi agents](../../docs/backend-setup.md#kiro-on-hosted-pi-agents). |
| `BOBSHELL_API_KEY` | Required by Bob CLI when Hive injects or contributor mode uses Bob | none | API key name read by bobshell itself. |
| `COPILOT_GITHUB_TOKEN` | No | dashboard device-flow token file, if present | Copilot completion/model-discovery token and explicit agent injection. |
| `HIVE_CLAUDE_OAUTH_TOKEN` | No | none | Hive-side secret from `claude setup-token`; takes precedence over the secret file and dashboard sign-in for Claude agents. See [Claude setup-token](agent-configuration.md#claude-setup-token). |
| `HIVE_CLAUDE_OAUTH_TOKEN_FILE` | No | `/secrets/claude-oauth-token` | Path to a file containing the setup token, used when `HIVE_CLAUDE_OAUTH_TOKEN` is empty. Keep the file readable by Hive and restricted as a secret. |
| `ANTHROPIC_API_KEY` | Required by `cmd/apiproxy` to inject an upstream key; agent inference backends receive a synthetic value | none | Anthropic-compatible **upstream** API key. Never used to authenticate callers of `cmd/apiproxy`. |
| `PROXY_AUTH_TOKEN` | **Required** by `cmd/apiproxy`; the binary exits at startup when unset and the proxy handler returns `503` | none | **Client auth token** callers must present to `cmd/apiproxy` via `Authorization: Bearer` or `X-Api-Key`. Validated in constant time and stripped before the upstream request. Mandatory because an unauthenticated proxy would let any co-resident loopback caller spend the host `ANTHROPIC_API_KEY`. |
| `CONTEXT7_API_KEY` | No | none | Optional key for Context7 knowledge API integration. |
| `HIVE_KNOWLEDGE_PRIMER_MAX_AGE_DAYS` | No | `180` (the `knowledge.primer.max_age_days` default, which matches the confidence scoring's freshness bucket) | Knowledge-aging threshold override (#23961): an approved knowledge entry whose provenance (`verified_at:`, a source date, or the page's update time) is older than this many days is no longer injected into agent kicks as plain fact. It stays in the store, searchable, carried in kicks marked `(stale, last verified YYYY-MM-DD)` and ranked after fresh entries. Unparseable or non-positive values fall back to the configured value or the default. See [knowledge-curator.md](knowledge-curator.md#knowledge-aging-knowledgeprimermax_age_days). |
| `GOOSE_PROVIDER` | No | Goose CLI default | Provider passed through Goose backend/model resolution. |
| `GOOSE_MODEL` | No | Goose CLI default | Model passed through Goose backend/model resolution and contributor relay fallback. |
| `HIVE_EXPLAIN_MODE` | No | `off` | **Fallback** for the hive-wide default agent explain mode (`off`, `brief`, `full`) — see [agent-configuration.md](agent-configuration.md#explain-mode-debugging-agent-behaviour). `governor.explain_mode` in `hive.yaml` (Settings → Governor → General in the dashboard) takes precedence; this variable applies only when that is unset. Either way it applies only to agents that leave `explain_mode` unset; an agent with an explicit value, including `off`, keeps it. Hive also injects the *resolved* mode into every agent process under this same name. An unrecognized value resolves to `off`. |
| `JEV_API_KEY` | No | none (falls back to the connected OpenRouter gateway key) | Key the hive uses for Jev typed decisions on behalf of agents with `jev_mode: assist` (see [agent-configuration.md](agent-configuration.md#jev-typed-decisions-jev_mode)). The variable name is configurable via `jev.api_key_env`. Read only by the hive; never exported to agents. **Secret.** |
| `BD_DIR` | No | current directory | `bd` beads CLI data directory. |
| `BD_DASHBOARD_URL` | No | none | Dashboard URL used by `bd kb` integration. |
| `OPENAI_API_KEY` | No | none | OpenAI-compatible API key consulted by agent credential probing (`crux/agent/authprobe.go`) for Codex API-key mode, including `CODEX_HOME/auth.json` entries written under the same key. |
| `OPENAI_HOST` | No | Goose CLI default | OpenAI-compatible API host consumed by Goose and forwarded into contributor containers. |
| `OPENROUTER_API_KEY` | No | none | OpenRouter API key, forwarded into contributor containers so a Goose backend configured with `GOOSE_PROVIDER=openrouter` can authenticate. Also one of the per-model credential names the `pi` backend resolves (`bin/pi-backend.js`). |
| `OPENAI_BASE_PATH` | No | Goose CLI default | OpenAI-compatible API request path consumed by Goose and forwarded into contributor containers. |
| `CODEX_API_KEY` | No | none | API key read by `crux/agent/authprobe.go` for the Codex CLI backend; either this or `OPENAI_API_KEY` makes Codex API-key mode count as configured. |
| `HIVE_AGENT_TOKEN_REFRESH_INTERVAL` | No | `40m` | Go duration overriding the per-agent token refresh interval. Invalid or non-positive values fall back to the default. |
| `HIVE_CREDENTIAL_WATCHDOG_INTERVAL` | No | `5m` | Go duration overriding how often the credential watchdog verifies each in-use backend credential file. `0` does NOT disable the watchdog — disabling is intentionally not offered. |
| `HIVE_CLAUDE_CREDENTIAL_BRIDGE_INTERVAL` | No | `5s` | Go duration overriding how often the credential watchdog checks each per-UID claude agent's `~/.claude/.credentials.json` link for a token refresh that replaced it with a private file, and publishes that refresh to the shared login (see [Per-agent homes](agent-configuration.md)). One `lstat` per claude agent per tick. |
| `HIVE_PROVIDER_ERROR_BACKOFF_BASE` | No | `2m` | Go duration for the first inference-provider error backoff before another kick is allowed. Invalid or non-positive values fall back to the default. |
| `HIVE_PROVIDER_ERROR_BACKOFF_MAX` | No | `30m` | Go duration cap for exponential inference-provider error backoff. Invalid or non-positive values fall back to the default. |
| `HIVE_START_FAILURE_BLOCK_THRESHOLD` | No | `3` | Consecutive identical start failures (positive integer) before an agent is blocked from automatic relaunch (`crux/agent/start_failure.go`). Backoff is applied from the first failure regardless; invalid values fall back to the default. |
| `HIVE_INFERENCE_STREAM_PING_INTERVAL` | No | `10s` | Go duration between the Anthropic `ping` events the inference translator writes to the Claude CLI on a streamed request while nothing else is sent, so the CLI's idle watchdogs do not abort a request that waits in a gateway queue (`src/crux/proxy/anthropic_stream.go`). Read once; invalid or non-positive values fall back to the default with a warning. See [Streamed responses and the Claude CLI's idle timers](agent-configuration.md#streamed-responses-and-the-claude-clis-idle-timers). |
| `HIVE_INFERENCE_PASS_CONTEXT_WINDOW` | No | on | Set to `0`, `false`, `no` or `off` to stop the agent manager from exporting `CLAUDE_CODE_MAX_CONTEXT_TOKENS` to inference-routed Claude CLI sessions (`src/crux/agent/inference_context_window.go`). Read at each agent launch. See [Context window for inference-routed agents](agent-configuration.md#context-window-for-inference-routed-agents). |
| `HIVE_INFERENCE_AUTO_COMPACT_PERCENT` | No | unset (off) | Opt in inference-routed Claude CLI agents to compaction at an integer percentage `1`–`100` of `(effective window - 20000)` tokens. Invalid or unset values are ignored. An agent's `auto_compact_window_tokens` takes priority. The percentage requires a known exported context window, so it is unavailable when context-window passing is disabled or the model ID contains `claude`; discovery limitations also apply. See [Earlier auto-compaction](agent-configuration.md#earlier-auto-compaction-opt-in). |
| `HIVE_INFERENCE_TOOL_RESULT_MAX_BYTES` | No | `32768` (32 KiB) | Cap on one tool-result block of a proxy-built inference request (`governor.inference_resilience.tool_result_max_bytes`). Must be `1024`–`1048576` (1 MiB); anything else is ignored and the cap is reported as invalid by `Resolve` ([oversized tool results](agent-configuration.md#oversized-tool-results-cap-and-spill)). |
| `HIVE_WIRE_USAGE_LEDGER` | No | unset (off) | `1`/`true`/`yes`/`on` enables, `0`/`false`/`no`/`off` disables, overriding `tokens.wire_ledger.enabled` (ADR-0027 phases P1-P2, #21093, #21094). Enables an append-only, metadata-only per-request usage ledger at `<data.metrics_dir>/wire-usage/ledger.jsonl`; it records no prompt, header, URL or credential, changes no policy decision, and a write failure never affects the proxied request. With the ledger present, the token collector counts each request once from either the wire or its transcript; transcript-only totals stay byte-identical. Read once at boot. See [Wire usage ledger](operator-reference/runtime-and-quota.md#wire-usage-ledger-adr-0027-phase-p1) and [Merge and precedence](operator-reference/runtime-and-quota.md#merge-and-precedence-phase-p2-21094). |
| `HIVE_START_FAILURE_BACKOFF_LADDER` | No | `1m,5m,15m,30m` | Comma-separated positive Go durations pacing the **automatic** relaunch loop after start failures, indexed by consecutive-failure count and capped at the last entry. Any invalid entry discards the whole override. Explicit relaunches (a saved key, the dashboard restart button) clear the backoff outright. |
| `HIVE_COPILOT_SESSION_REFRESH_INTERVAL` | No | `10m` | Go duration overriding the Copilot session refresh interval. |
| `HIVE_COPILOT_SESSION_REFRESH_START_DELAY` | No | `30s` | Go duration overriding the delay before the first Copilot session refresh. |
| `HIVE_CLAUDE_DANGEROUSLY_ALLOW_HOST_STATE` | No | unset | Bypasses the Claude host-state isolation guard. As the name says, unsafe outside local development. |
| `HIVE_CONN_<NAME>_URL` | No | generated from agent connection config | Agent API connection URI variable when a connection omits `env_name`; `<NAME>` is the uppercased connection name with `-` replaced by `_`. |
| Custom connection auth env vars | No | none | If an agent API connection uses `auth.type: env`, Hive reads `auth.env_var` and injects that exact variable into the agent. |

## Linear agent integration

Part 2 of [RFC #4492](https://github.com/hivecommons/hive/issues/4492): the hive can join a Linear workspace as an agent (`actor=app` OAuth), receive `AgentSessionEvent` webhooks, and narrate work back as agent activities. Setup and verification steps live in [linear-agent.md](linear-agent.md).

| Variable | Required | Default | Purpose |
|---|---:|---|---|
| `LINEAR_API_KEY` | Yes for `work_source.type: linear` | none | Read-only Linear API key used by the Linear work-source adapter. Reference it from `hive.yaml` with `api_key: ${LINEAR_API_KEY}` rather than storing the secret directly. The same `${LINEAR_API_KEY}` form works when the work source is set from the dashboard: the reference is resolved from the hive's environment when the work source is built (an unset variable is a startup error), and only the reference is ever persisted. |
| `JIRA_API_TOKEN` / `JIRA_DATACENTER_PAT` | Yes for Jira Cloud, preferred for Jira Data Center | none | Secret referenced from `governor.work_source.jira.api_token`. Cloud sends it as the Basic-auth password with `email`; Data Center sends it as `Authorization: Bearer <PAT>`. |
| `JIRA_DATACENTER_PASSWORD` | Only for Jira Data Center basic auth | none | Secret referenced from `governor.work_source.jira.password` when a Data Center/Server instance cannot use PATs. Prefer PAT bearer auth when available. |
| `JIRA_DATACENTER_CA_BUNDLE` | No | none | Optional PEM CA bundle referenced from `governor.work_source.jira.ca_bundle`. Hive appends these roots to the system trust store for Jira Data Center/Server. |
| `JIRA_DATACENTER_CLIENT_CERT` | No | none | Optional PEM client certificate referenced from `governor.work_source.jira.client_cert` for Jira Data Center mTLS. Must be set with `JIRA_DATACENTER_CLIENT_KEY`. |
| `JIRA_DATACENTER_CLIENT_KEY` | No | none | Optional PEM private key referenced from `governor.work_source.jira.client_key` for Jira Data Center mTLS. Must be set with `JIRA_DATACENTER_CLIENT_CERT`. |
| `LINEAR_CLIENT_ID` | Yes for the Linear agent integration | none | OAuth client id of your Linear application (Linear → Settings → API → Applications). Without it the install endpoint returns 412 and the integration stays off. |
| `LINEAR_CLIENT_SECRET` | Yes for the Linear agent integration | none | OAuth ****** for the code exchange and token refresh. Secret — deliver via Kubernetes Secret / env, never config files. |
| `LINEAR_WEBHOOK_SECRET` | Yes for Linear webhooks | none | HMAC-SHA256 signing secret from the Linear app's webhook settings. The receiver **fails closed**: with this unset every delivery to `/api/linear/webhook` is rejected 401. |
| `LINEAR_AGENT_STORE` | No | `/data/linear-agent.json` | Path of the persisted install record (workspace identity + OAuth grant, mode 0600). Override for tests or non-container runs. |

Inside an **agent** session (set by the hive, never by the operator): ISSUES_ONLY+ agents receive `LINEAR_ACCESS_TOKEN` (the connected app's OAuth token, `Authorization: Bearer`) or, when no workspace is connected, `LINEAR_API_KEY` (the work-source key, bare `Authorization`). Advisory agents receive neither and have both stripped. See [linear-agent.md](linear-agent.md#github-issue-parity-agents-writing-to-linear).

## Meetings (Quorum)

Hive as a live meeting participant ([#18284](https://github.com/hivecommons/hive/issues/18284)). Each variable overrides the matching `meetings.*` key in `hive.yaml`; with `meetings.enabled` off nothing starts. The default consent notice is: "Hive has joined to take notes and help with research. It records this meeting's transcript. Type 'hive leave' to remove it." Other `QUORUM_*` variables set on hive (the contract's numeric limits, for example `QUORUM_CHAT_MAX_CHARS`, and Quorum's audio settings, for example `QUORUM_NOISE_SUPPRESSION`; see [Discord](meetings.md#discord)) pass through to the Quorum child unchanged. That passthrough is also how the [desktop companion](meetings.md#desktop-companion)'s text segments are turned on: `QUORUM_COMPANION_TEXT_SEGMENTS=true` set on the hive (Quorum v0.7.5 or later) makes the Quorum child accept transcribed utterances instead of PCM, and anything else leaves the route off.

| Variable | Required | Default | Purpose |
|---|---:|---|---|
| `HIVE_MEETINGS_ENABLED` | No | `meetings.enabled` (off) | Turns meetings on: hive starts the Quorum child and can join live meetings. Accepts `1/true/yes/on` and `0/false/no/off`. |
| `HIVE_MEETINGS_QUORUM_BINARY` | No | `/usr/local/lib/quorum/quorum.mjs` | Quorum bundle (run through `node` when it ends in `.mjs` or `.js`) or executable. Overrides `meetings.quorum.binary`. |
| `HIVE_MEETINGS_QUORUM_LISTEN` | No | `127.0.0.1:8765` | Loopback address Quorum listens on (passed as `QUORUM_LISTEN`). Non-loopback values are rejected. |
| `HIVE_MEETINGS_VEXA_URL` | Yes for Meet, Teams and Zoom | none | Vexa gateway base URL (passed as `QUORUM_VEXA_URL`). Overrides `meetings.vexa.url`. |
| `HIVE_MEETINGS_VEXA_API_KEY` | No | none | Vexa tenant key. Secret. Wins over the keystore-sealed secret file; prefer the file, which the dashboard writes. |
| `HIVE_MEETINGS_VEXA_API_KEY_FILE` | No | `/data/secrets/meetings_vexa_api_key` | Keystore-sealed secret file holding the Vexa tenant key. Overrides `meetings.vexa.api_key_file`. |
| `HIVE_MEETINGS_DISCORD_TOKEN` | No | none | Per-hive Discord bot token. Secret. Wins over the secret file. Without a token Discord is unavailable. |
| `HIVE_MEETINGS_DISCORD_TOKEN_FILE` | No | `/data/secrets/meetings_discord_token` | Keystore-sealed secret file holding the Discord bot token. Overrides `meetings.discord.token_file`. |
| `HIVE_MEETINGS_TRANSCRIBE_URL` | No | none | Shared transcription service for Discord audio (passed as `QUORUM_TRANSCRIBE_URL`). Overrides `meetings.transcribe_url`. In-cluster: `http://vexa-transcription.meetings.svc.cluster.local:8000`. |
| `HIVE_MEETINGS_TRANSCRIBE_TOKEN` | No | none | Transcription service token. Secret. Wins over the secret file. Hive passes it to Quorum as `QUORUM_TRANSCRIBE_TOKEN_FILE`; without it Discord audio is not transcribed. |
| `HIVE_MEETINGS_TRANSCRIBE_TOKEN_FILE` | No | `/data/secrets/meetings_transcribe_token` | Keystore-sealed secret file holding the transcription service token. Overrides `meetings.transcribe_token_file`. |
| `HIVE_MEETINGS_TRANSCRIBE_MODEL` | No | none | Model the transcription service is asked to use (passed as `QUORUM_TRANSCRIBE_MODEL`), for an OpenAI-compatible `meetings.transcribe_url` gateway in front of a local model. Overrides `meetings.transcribe_model`; empty keeps Quorum's own default. Read by Quorum releases after v0.7.5. |
| `HIVE_MEETINGS_TTS_URL` | No | none | Text-to-speech service Quorum speaks Discord replies with (passed as `QUORUM_TTS_URL`). Overrides `meetings.tts_url`. In-cluster on hive-oke: `http://vexa-tts.meetings.svc.cluster.local:8880`. |
| `HIVE_MEETINGS_TTS_TOKEN` | No | none | TTS service token. Secret. Wins over the secret file. Hive passes it to Quorum as `QUORUM_TTS_TOKEN_FILE`, with `QUORUM_TTS_VOICE` set to the persona's voice; without it Discord replies stay in chat. On hive-oke, copied by the operator from Secret `vexa-tts` in namespace `meetings`. |
| `HIVE_MEETINGS_TTS_TOKEN_FILE` | No | `/data/secrets/meetings_tts_token` | Keystore-sealed secret file holding the TTS service token. Overrides `meetings.tts_token_file`. |
| `HIVE_MEETINGS_TTS_MODEL` | No | none | Model the text-to-speech service is asked to use (passed as `QUORUM_TTS_MODEL`). Overrides `meetings.tts_model`; empty keeps Quorum's own default. Read by Quorum releases after v0.7.5. |
| `HIVE_MEETINGS_DOCS_KAPA_SITE_ID` | No | none | kapa.ai workspace (project) id whose docs answer the persona's documentation questions about the project. Overrides `meetings.docs_kapa.site_id`; with no site id the docs source is off. |
| `HIVE_MEETINGS_DOCS_KAPA_INTEGRATION_ID` | No | none | kapa.ai HTTP API integration id the persona's questions are attributed to. Overrides `meetings.docs_kapa.integration_id`; empty sends none. |
| `HIVE_MEETINGS_DOCS_KAPA_URL` | No | `https://api.kapa.ai` | Docs API base URL; any endpoint speaking the same chat request and answer works. Overrides `meetings.docs_kapa.url`. |
| `HIVE_MEETINGS_DOCS_KAPA_API_KEY` | No | none | kapa.ai API key. Secret. Wins over the keystore-sealed secret file; prefer the file, which the dashboard writes. |
| `HIVE_MEETINGS_DOCS_KAPA_API_KEY_FILE` | No | `/data/secrets/meetings_docs_kapa_api_key` | Keystore-sealed secret file holding the kapa.ai API key. Overrides `meetings.docs_kapa.api_key_file`. |
| `HIVE_MEETINGS_DELIVERY` | No | `chat` | Default delivery for meeting output. Only `chat` is supported. |
| `HIVE_MEETINGS_VOICE_ON_ADDRESS` | No | `true` | Lets hive speak when addressed by name in a meeting whose voice is enabled; otherwise it answers in chat. |
| `HIVE_MEETINGS_LISTENING_TONE` | No | `true` | Betty plays a short, soft chime when she heard her name in a spoken request and is about to answer. Set `false` to turn it off. |
| `HIVE_MEETINGS_BOT_NAME` | No | the persona's display name (`Betty Bee from the hive`), or `hive (notes)` with the persona off | Display name the meeting bot joins with. |
| `HIVE_MEETINGS_INVITE_POLICY` | No | `owner` | Who may send hive to a meeting. Only `owner` is supported. |
| `HIVE_MEETINGS_RESEARCH_POOL_SIZE` | No | `2` | Number of research agents (`research-1..N`). |
| `HIVE_MEETINGS_RESEARCH_PER_MEETING` | No | `5` | Research items one meeting may start before each further item needs dashboard approval. |
| `HIVE_MEETINGS_CHAT_POSTS_PER_MINUTE` | No | `6` | Cap on hive's chat posts into one meeting. |
| `HIVE_MEETINGS_LOBBY_TIMEOUT_S` | No | `600` | Seconds hive waits in a meeting lobby before leaving. |
| `HIVE_MEETINGS_RETENTION_DAYS` | No | `30` | Days an ended meeting's transcript is kept before it is purged. |
| `HIVE_MEETINGS_CONSENT_TEXT` | No | the notice above | Notice posted in the meeting chat on join, before anything else. At most 2000 characters. |
| `HIVE_MEETINGS_COMPANION_CONSENT` | No | none | Companion consent notice variant. Overrides `meetings.companion_consent`; empty is the default listening-only notice, `recording-fixture` the variant that also names recording retention and fixture use. |
| `HIVE_MEETINGS_DATA_DIR` | No | `/data/meetings` | Where meeting records and transcripts are stored. |
| `HIVE_MEETINGS_SCHEDULE_TICK_S` | No | `15` | Seconds between the meeting scheduler's checks for a Calendar meeting to join. |
| `HIVE_MEETINGS_SCHEDULE_LEAD_S` | No | `60` | Seconds before a scheduled meeting's start that hive joins it (`0` joins at the start). |
| `HIVE_MEETINGS_EMAIL_INVITES_ENABLED` | No | `true` | Accept calendar invites mailed to `hive@<host>` through hive-mx. Overrides `meetings.email.invites_enabled`. |
| `HIVE_MEETINGS_EMAIL_FILES_ENABLED` | No | `true` | Accept Markdown, office document, audio, video and image attachments and text bodies mailed to `hive@<host>` as Inbox items. Overrides `meetings.email.files_enabled`. |
| `HIVE_INBOX_EMAIL_MAX_BYTES` | No | `50331648` | Largest mail-in delivery a spoke assembles from relayed pieces (`POST /api/inbox/email/chunk`, 48 MiB). |
| `HIVE_MEETINGS_MAX_TOKENS_PER_MEETING` | No | `200000` | Per-meeting LLM token budget for Spektacular live mode. |
| `HIVE_MEETINGS_MAX_TOKENS_PER_HOUR` | No | `500000` | Hive-wide hourly token ceiling across meetings. |
| `HIVE_MEETINGS_MAX_TOKENS_PER_DAY` | No | `2000000` | Hive-wide daily token ceiling across meetings. |
| `HIVE_MEETINGS_MAX_INTENTS_PER_MEETING` | No | `500` | Per-meeting budget counted in Spek intents when Spek reports no token usage. |
| `HIVE_MEETINGS_PERSONA_ENABLED` | No | `true` | Turns the meeting attendee persona (Betty) on or off. Off restores the plain `hive (notes)` attendee. |
| `HIVE_MEETINGS_PERSONA_PRESET` | No | `betty` | Built-in persona the fields below start from. |
| `HIVE_MEETINGS_PERSONA_NAME` | No | `Betty` | Name the persona answers to and uses for itself. |
| `HIVE_MEETINGS_PERSONA_DISPLAY_NAME` | No | `Betty Bee from the hive` | Meeting display name; the default bot name. At most 64 characters. |
| `HIVE_MEETINGS_PERSONA_ALIASES` | No | `betty,betty bee,hive` | Comma-separated names that address the persona at the start or end of a line. |
| `HIVE_MEETINGS_PERSONA_PRONOUNS` | No | `she/her` | Kept for compatibility; the persona never states pronouns. |
| `HIVE_MEETINGS_PERSONA_LANGUAGE` | No | `en-US` | BCP-47 tag; replies use its language and regional conventions. |
| `HIVE_MEETINGS_PERSONA_VOICE` | No | `af_heart` | TTS voice id for spoken replies (a Kokoro voice id), passed to Quorum as `QUORUM_TTS_VOICE` and as `voice_id` on `meeting.join`. |
| `HIVE_MEETINGS_PERSONA_VOICE_TYPE` | No | `female` | `female`, `male` or `bot`; descriptive only. |
| `HIVE_MEETINGS_PERSONA_ACCENT` | No | `American` | Free text; descriptive only. |
| `HIVE_MEETINGS_PERSONA_INTRO_TEMPLATE` | No | the preset's intro | Intro posted when someone asks the persona to introduce itself. Placeholders `{name}`, `{display_name}`, `{pronouns}` (always empty), `{leave}`, `{accent}`, `{voice_type}`, `{language}`. |
| `HIVE_MEETINGS_PERSONA_LEAVE_PHRASES` | No | `betty leave,hive leave` | Comma-separated phrases that remove the persona from the meeting. |
| `HIVE_MEETINGS_PERSONA_HUMOR` | No | `light` | `light` (at most one light touch, never about a person) or `off`. |
| `HIVE_MEETINGS_PERSONA_ONE_ON_ONE` | No | `auto` | 1:1 mode: `auto` (detect from the meeting's participants), `always` or `never`. |
| `HIVE_MEETINGS_PERSONA_SEARXNG_URL` | No | none | SearXNG instance the persona searches the web with (`GET /search?format=json`, 1.2 s timeout, top 3 results as untrusted data). In-cluster on hive-oke: `http://searxng.meetings.svc.cluster.local:8080`. Empty means no web search. |
| `HIVE_MEETINGS_PERSONA_UNPROMPTED_PER_10M` | No | `2` | Unprompted (question-driven) answers per ten minutes. |
| `HIVE_MEETINGS_PERSONA_UNPROMPTED_MIN_GAP_S` | No | `90` | Minimum seconds between two unprompted answers. |
| `HIVE_MEETINGS_PERSONA_UNPROMPTED_PER_MEETING` | No | `12` | Unprompted answers per meeting. |
| `HIVE_MEETINGS_PERSONA_UNPROMPTED_ANSWER_WAIT_S` | No | `8` | Seconds the persona waits for a person to answer a room question first. |
| `HIVE_MEETINGS_PERSONA_UNPROMPTED_MIN_CONFIDENCE` | No | `0.75` | Model confidence (0 to 1) an unprompted answer needs. |
| `HIVE_MEETINGS_PERSONA_UNPROMPTED_QUEUE_DEPTH` | No | `3` | Room questions waiting for an answer at once. |
| `HIVE_MEETINGS_PERSONA_UNPROMPTED_STALE_S` | No | `60` | Seconds after which a waiting room question is dropped. |
| `HIVE_MEETINGS_PERSONA_WEATHER_SLOT_S` | No | `60` | Seconds a weather question that named no place waits for the city (`meetings.persona.weather_slot_s`). |
| `HIVE_MEETINGS_PERSONA_DESIGN_CONTEXT_TURNS` | No | `12` | Recent substantive turns a design request sees (`meetings.persona.design_context_turns`). |
| `HIVE_MEETINGS_PERSONA_DESIGN_THREAD_IDLE_S` | No | `180` | Seconds after a design turn that a follow-up still belongs to the design conversation (`meetings.persona.design_thread_idle_s`). |
| `HIVE_MEETINGS_PERSONA_GAPS_ENABLED` | No | `true` | Files unanswered meeting questions as GitHub issues; see [meetings.md](meetings.md#unanswered-questions) (`meetings.persona.gaps.enabled`). |
| `HIVE_MEETINGS_PERSONA_GAPS_MAX_ROWS` | No | `500` | Most gaps kept in `gaps.json` (`meetings.persona.gaps.max_rows`). |
| `HIVE_MEETINGS_PERSONA_GAPS_ISSUE_REPO` | No | meetings action default repo | `owner/repo` gap issues are filed in (`meetings.persona.gaps.issue_repo`). |
| `HIVE_MEETINGS_PERSONA_ACTIONS_ENABLED` | No | `true` | Lets people ask the persona in a meeting to draft issues, RFCs, Spek sessions and knowledge notes; every draft waits for approval in the dashboard. |
| `HIVE_MEETINGS_PERSONA_ACTIONS_TYPES` | No | `issue,rfc,spek,knowledge` | Comma-separated action types the persona may draft. |
| `HIVE_MEETINGS_PERSONA_ACTIONS_DEFAULT_REPO` | No | `inbox.spek.repo`, then `project.primary_repo` | `owner/repo` a draft targets when the request names no monitored repo. |
| `HIVE_MEETINGS_PERSONA_ACTIONS_AUTO_APPROVE_KNOWLEDGE` | No | `false` | Saves knowledge notes drafted in meetings without approval. Issues, RFCs and Spek sessions are never auto-approved. |
| `HIVE_MEETINGS_LLM_MODE` | No | `auto` | Model Spektacular live mode reasons with: `auto` (an Anthropic key if set, else the OpenAI-compatible endpoint), `openai`, `anthropic` or `none` (rules only). |
| `HIVE_MEETINGS_LLM_ENDPOINT` | No | `governor.litellm` endpoint | OpenAI-compatible base URL `hive meeting-llm` calls for Spek. |
| `HIVE_MEETINGS_LLM_MODEL` | No | `governor.litellm.default_model` | Model name for that endpoint. Without an endpoint and model, Spek runs on rules only. With only an Anthropic key it is the model the persona answers with through the Anthropic Messages API (default `claude-haiku-5-5`). |
| `HIVE_MEETINGS_LLM_API_KEY` | No | `governor.litellm` key | Key for that endpoint. Secret. Wins over the secret file. |
| `HIVE_MEETINGS_LLM_API_KEY_FILE` | No | `/data/secrets/meetings_llm_api_key` | Keystore-sealed key file for the meetings endpoint. |
| `HIVE_MEETINGS_ANTHROPIC_API_KEY` | No | none | Anthropic key; when set (mode `auto` or `anthropic`) Spek calls Anthropic directly and the persona answers through the Anthropic Messages API. Secret; passed only into the Spek child's environment and used in-process for the persona's calls. |
| `HIVE_MEETINGS_ANTHROPIC_API_KEY_FILE` | No | `/data/secrets/meetings_anthropic_api_key` | Keystore-sealed Anthropic key file. |
| `HIVE_MEETINGS_ANTHROPIC_MODEL` | No | Spektacular's default | Anthropic model override (`SPEK_MEETING_MODEL`). |
| `HIVE_MEETINGS_LLM_BACKEND_FALLBACK` | No | none | Second backend the persona answers with while the primary is rate-limited or its CLI fails. Any supported meetings backend or configured model gateway. |
| `HIVE_MEETINGS_LLM_RATE_LIMIT_COOLDOWN_S` | No | `300` | Seconds the primary backend is passed over after a rate-limit failure that named no reset time. |
| `HIVE_MEETINGS_LLM_TIMEOUT_MS` | No | `2500` | Per-call model timeout. |
| `HIVE_MEETINGS_LLM_MAX_IN_FLIGHT` | No | `4` | Concurrent model calls across all meetings. |
| `HIVE_MEETINGS_LLM_FAST_MODEL` | No | none | Faster model for short spoken answers (`meetings.llm.fast_model`). The endpoint must serve it; unset keeps every answer on the normal model. |
| `HIVE_MEETINGS_LLM_VOICE_MAX_TOKENS` | No | `160` | Reply token cap for a spoken answer (`meetings.llm.voice_max_tokens`), bounded by the two-sentence voice limits anyway. |
| `HIVE_MEETINGS_LLM_REASONING_EFFORT` | No | none | Overrides `meetings.llm.reasoning_effort`: the reasoning effort the meeting attendee's backend/model is launched with. Validated against the same catalog as agent efforts. |
| `HIVE_MEETING_LLM_REASONING_EFFORT` | No | none | Reasoning effort sent as `reasoning_effort` on the OpenAI-compatible meetings LLM path (`meetllm`); omitted from the request when unset. |

### Mail receiver (`hive-mx`)

`hive-mx` is the cluster's receive-only mail receiver ([#18395](https://github.com/hivecommons/hive/issues/18395)): it accepts mail only for `hive@<hive host>`, keeps calendar invites, mail-in files and text bodies, and proof codes, and posts them to the hub. It never sends mail, offers no AUTH and relays nothing. It reads only these variables; see [meetings.md](meetings.md#inviting-betty-by-email).

| Variable | Required | Default | Purpose |
|---|---:|---|---|
| `HIVE_MX_HUB_URL` | Yes | none | Hub base URL hive-mx fetches the host list from (`GET /api/mail/hosts`) and posts deliveries to (`POST /api/mail/inbound`). |
| `HIVE_MX_HUB_TOKEN_FILE` | No | `/var/run/secrets/hive-mx/token` | File holding the hub bearer token (a mounted Secret). Read on every call, so a rotated token needs no restart. |
| `HIVE_MX_LISTEN` | No | `:2525` | SMTP listen address. The Service maps port 25 to it, so the container runs as non-root. |
| `HIVE_MX_HEALTH_LISTEN` | No | `:8080` | `/healthz` and `/readyz` (ready once the first host list loaded). |
| `HIVE_MX_DOMAIN` | No | `mx.hive.hivecommons.dev` | Name hive-mx greets with. |
| `HIVE_MX_HOSTS_REFRESH_S` | No | `60` | Seconds between host list refreshes. A failed refresh keeps the last list. |
| `HIVE_MX_MAX_MESSAGE_BYTES` | No | `36700160` | SMTP SIZE limit (35 MiB: a 25 MB attachment after base64). |
| `HIVE_MX_MAX_RECIPIENTS` | No | `5` | Recipients per message. |
| `HIVE_MX_MAX_CONNECTIONS` | No | `100` | Concurrent SMTP connections. |
| `HIVE_MX_MAX_FILE_BYTES` | No | `26214400` | Largest decoded mail-in attachment (25 MiB). |
| `HIVE_MX_MAX_FILES_BYTES` | No | `31457280` | All decoded mail-in attachments of one message (30 MiB). |
| `HIVE_MX_MAX_FILES` | No | `10` | Mail-in attachments kept per message. |
| `HIVE_MX_MAX_MARKDOWN_BYTES` | No | `2097152` | Largest Markdown attachment (checked in memory; it has no magic number). |
| `HIVE_MX_MAX_BODY_BYTES` | No | `262144` | Text body kept as a note (256 KiB); a longer body is cut. |
| `HIVE_MX_SPOOL_DIR` | No | system temp directory | Where a message and its audio, video and image attachments are spooled while it is processed; mount a size-limited `emptyDir`. |
| `HIVE_MX_MAX_CONCURRENT_DATA` | No | `8` | Messages processed at once (`451` past it); with the SIZE limit it bounds the spool. |
| `HIVE_MX_HIVE_DAILY_BYTES` | No | `536870912` | Message bytes delivered per hive per 24 hours (512 MiB); past it the sender gets `452` and retries later. |
| `HIVE_MX_DELIVER_TIMEOUT_S` | No | `120` | Seconds hive-mx waits for the hub per recipient (a large delivery is relayed to the spoke in pieces meanwhile). |
| `HIVE_MX_IP_MESSAGES_PER_HOUR` | No | `60` | Messages per remote IP per hour (burst of a quarter of it). |
| `HIVE_MX_DOMAIN_MESSAGES_PER_HOUR` | No | `120` | Messages per sender (MAIL FROM) organizational domain per hour. |
| `HIVE_MX_TLS_CERT` | No | none | PEM certificate file; with `HIVE_MX_TLS_KEY` it turns on STARTTLS. Re-read when the file changes. Without it hive-mx accepts plain SMTP only. |
| `HIVE_MX_TLS_KEY` | No | none | PEM key for `HIVE_MX_TLS_CERT`. |

## Backend launch controls

| Variable | Required | Default | Purpose |
|---|---:|---|---|
| `HIVE_AGY_LAUNCH_MODE` | No | `headless` | Controls server-managed `agy` agents. The default headless shim leaves the tmux pane at a shell prompt and runs each kick as one `hive agy-turn` (agy stream-json on stdin, conversation resumed by id across kicks), avoiding the upstream interactive TUI CPU wake loop tracked in google-antigravity/antigravity-cli#945. Set to `interactive` (or `tui`) to opt back into the old attachable TUI launch. |
| `HIVE_OMP_APPROVAL_MODE` | No | `yolo` | Approval mode passed to `omp --approval-mode` (`always-ask` \| `write` \| `yolo`; any other value falls back to `yolo` with a warning) when the manager launches a server-managed `omp` agent. |
| `HIVE_OMP_DANGEROUSLY_RUN_UNCONFINED` | No | unset | Set to `1` to let `just contribute-hive omp local` launch omp on the host with no sandbox; omp has no verified local sandbox or deny-list, so local mode refuses without it. Container mode is the supported boundary. See [sandbox-isolation.md](sandbox-isolation.md). |
| `HIVE_OMP_HOST_NETWORK` | No | unset | Set to `1` (exactly; in the environment or `contributor.env`) to let `just contribute-hive omp` (container mode) give the container host networking when omp's primary model or, with prewalk enabled, its prewalk target is served on this host (a local model provider such as `ollama`, or a `models.yml` provider with a loopback `baseUrl`). It shares the host's network namespace: host loopback services and abstract UNIX sockets become reachable, the container can listen on host interfaces, and its traffic leaves from the host's address; see the omp row of [docs/backend-setup.md](../../docs/backend-setup.md). Ignored when both working models are hosted; krun mode refuses it when either is local; macOS podman machine keeps bridge networking. |

## Inside an agent session

Everything in this section is **set by the hive, never by the operator** - the
same convention as the Linear note above. The source of truth is
`agentEnvPairs` in `src/crux/agent/manager.go` (the Linear pairs are injected
alongside it by the same manager); this table is the contract that
agent policies, custom agent definitions, and helper scripts may rely on.
Variables marked **secret** are delivered via `tmux set-environment` only and
never appear on a command line, in `ps`, or in pane scrollback.

Always set:

| Variable | Value |
|---|---|
| `HIVE_AGENT` | The agent's name. |
| `HIVE_AGENT_DISPLAY_NAME` | The configured display name, falling back to the agent name. |
| `HIVE_BACKEND` | The effective CLI backend (config value or dashboard override). |
| `HIVE_MODEL` | The effective model (config value or dashboard override). |
| `HIVE_ACMM_LEVEL` | The project's ACMM level as a decimal integer. |
| `HIVE_AGENT_MODE` | The agent's effective operating mode (from `tools.mode` when set, otherwise the resolved mode). |
| `HIVE_EXPLAIN_MODE` | The **resolved** explain mode (`off`, `brief`, `full`) after hive-wide default inheritance - always exported, `off` included, so scripts can branch on it without re-deriving precedence. |
| `HTTP_PROXY`, `HTTPS_PROXY` | The local hive proxy (`http://127.0.0.1:<port>`) all non-loopback agent HTTP(S) traffic must traverse. |
| `NO_PROXY` | `127.0.0.1,localhost,::1`, plus the host of `OMP_AUTH_BROKER_URL` and one entry per http(s) MCP connection configured for the agent (`host:port` when the connection URI has an explicit port). These never traverse the hive proxy, on every backend. Hosts that are not a plain DNS name or IP literal, and link-local, metadata, multicast or unspecified addresses (including names that resolve to them), are skipped, logged, and stay behind the proxy. |
| `HIVE_PROXY_AGENT` | The agent's own name, so tooling (e.g. `hive-panes`) can identify and skip the calling agent. |
| `GIT_TERMINAL_PROMPT` | `0` - git never prompts for credentials. |
| `NODE_EXTRA_CA_CERTS`, `GIT_SSL_CAINFO` | Path of the proxy CA certificate. `SSL_CERT_FILE` is deliberately **not** set (it breaks Copilot API TLS). |

Set conditionally:

| Variable | When | Value |
|---|---|---|
| `HIVE_ID`, `HIVE_ADVISORY_ISSUE` | When set in the hive's own environment | Passed through unchanged. |
| `HIVE_SHA` | Always, unless the build commit is unknown | The hive's own `HIVE_SHA` when set; otherwise the binary's short build commit. |
| `HIVE_REPO`, `HIVE_REPOS` | When the project has an org and at least one repo | `org/primary-repo`, and the full comma-separated `org/repo` list. Policy templates target `gh issue create --repo "$HIVE_REPO"`. |
| `GH_HOST` | GHE spokes with a configured forge host | Forge hostname for the `gh` CLI; the gh wrapper pairs it with `GH_ENTERPRISE_TOKEN`. |
| `ANTHROPIC_BASE_URL`, `ANTHROPIC_API_KEY`, `CLAUDE_CODE_MAX_OUTPUT_TOKENS`, `DISABLE_TELEMETRY`, `DISABLE_ERROR_REPORTING`, `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC`, `CLAUDE_CODE_AUTO_MODE_SERVER=0` | Inference-routed backends only | Local inference-translate endpoint, a **synthetic** per-agent key (`sk-hive-<agent>` - not a real credential), an output-token cap every fronted model accepts, telemetry switched off at the source, and auto mode's server-side classifier check turned off (the OpenAI-format gateway behind the translator cannot return the `safeguard_results` verdict, and without the variable Claude Code stops on an interactive "this session isn't eligible" notice no unattended pane can answer). |
| `COPILOT_GITHUB_TOKEN` | When the hive holds a Copilot auth token | Copilot OAuth token (authenticates the AI model, not GitHub writes). **Secret.** |
| `GITHUB_TOKEN` | Only when App-authored PRs are enabled (`AppAuthoredPRs`), an App is configured, and the agent's mode can push | The per-agent tier-scoped App installation token, so the built-in GitHub MCP server writes as the App bot. Advisory agents have `GITHUB_TOKEN` deliberately stripped. **Secret.** |
| `LINEAR_ACCESS_TOKEN` / `LINEAR_API_KEY` | ISSUES_ONLY+ agents on Linear-connected hives | See the [Linear agent integration](#linear-agent-integration) note above. |
| `CLAUDE_CODE_OAUTH_TOKEN` | Claude backend with an operator token, or as a last resort when no credential file is readable | Hive injects the operator's setup token when configured, even if a credential file exists. Otherwise the fallback is the dashboard-obtained access token only when no credential file is readable. **Secret.** |
| `BOBSHELL_API_KEY`, `BOB_API_KEY`, `BOBSHELL_DEFAULT_AUTH_TYPE` | bob backend only | The resolved Bob API key for Bob 1.x / 2.x (**secret**) and the literal `api-key` auth-type selector (non-secret by design - see the #2228 relaunch note in code). |
| `HIVE_BOB_SESSION_LABEL` | bob backend only when `governor.bob.session_prefix` or `agents.<name>.bob.session_label` is set | The Bob session label also passed to Bob as `--instance-id`. A label only: `HIVE_AGENT` and all functional Hive identity are unchanged. See [agent-configuration.md](agent-configuration.md). |
| `HIVE_BOB_DISPLAY_NAME` | bob backend only | Legacy alias for the Bob session label, falling back to the agent name for older scripts. Prefer `HIVE_BOB_SESSION_LABEL` when present. |
| `KIRO_API_KEY` | pi backend on a `kiro-api-key/*` model only | The Kiro API key read from `HIVE_KIRO_API_KEY_FILE` (default `/secrets/kiro_api_key`) at launch (**secret**). |
| `BD_DIR` | When the agent has a configured `beads_dir` | Beads data directory for the `bd` CLI. |
| `HIVE_CAVEMAN_MODE` | When set in the agent's config | Passed through from `caveman_mode`. |
| `HIVE_JEV_MODE`, `HIVE_JEV_ENDPOINT` | Only when the agent's `jev_mode` is `assist` | The mode (`assist`) and the hive's loopback Jev decision endpoint (`http://127.0.0.1:18446`) that `hive jev decide` calls. The Jev API key itself is never exported — the hive attaches it server-side. |
| `HIVE_AGENT_TOKEN_CACHE` | Per-UID agents | Path of the agent's cached scoped GitHub token (see [hive-open-pr.md](hive-open-pr.md) and [troubleshooting.md](troubleshooting.md#hive_agent_token_cache-unset-no-read-credential-available)). |
| `HOME`, `XDG_DATA_HOME`, `XDG_STATE_HOME`, `DISABLE_AUTOUPDATER` | Per-UID agents | Per-agent home (#4596) and XDG data/state roots (#6238); `XDG_CONFIG_HOME` is deliberately **not** set (`~/.config` stays the shared credential/config bridge). The Claude CLI self-updater is disabled - the image pins the CLI version. |
| `CODEX_HOME` | codex backend only | Per-agent Codex state directory (pre-created by the manager; codex refuses to create it itself). |
| `HIVE_CONN_<NAME>_URL` and connection auth vars | Per configured `api` connection | See the connection rows in [Inference, CLI backends, and agents](#inference-cli-backends-and-agents). |

This table documents injected values, not operator knobs - setting any of these
in `hive.env` does not configure the hive, and several (the secrets above) are
overwritten or stripped per agent regardless. When `agentEnvPairs` gains,
renames, or removes an injection, update this section in the same PR, exactly
as the [Keeping this reference current](#keeping-this-reference-current)
section requires for lookups.

## Hub, SaaS, alerts, and backups

| Variable | Required | Default | Purpose |
|---|---:|---|---|
| `HIVE_HUB_OAUTH_CLIENT_ID` | Required to enable hub OAuth | none | Enables hub `/login` and OAuth callback routes. An OAuth App's or a GitHub App's client id; see [Linking a GitHub login to an OIDC sign-in](#linking-a-github-login-to-an-oidc-sign-in) for the GitHub App settings. |
| `HIVE_CONTRIBUTE_DISCONNECT_GRACE` | No | `5s` | Go duration the contribute hub waits after a contributor socket dies before booking the task as `abandoned_disconnect` (activity row + run-log row). A relay that reconnects and resumes the task — or finishes it — inside the window withdraws the booking; the short #2356 release cooldown is still booked immediately. `0` restores the pre-[#7838](https://github.com/hivecommons/hive/issues/7838) synchronous booking. |
| `HIVE_EVAL_JUDGE_MODEL` | No | none | Model the hub's blinded pairwise LLM-judge comparison runs on for head-to-head evals (#22359). Empty (the default) keeps the judge fully disabled. Same setting as `hub.eval_judge_model`; resolve via the settings UI, never the raw field. |
| `HIVE_EVAL_JUDGE_ENDPOINT` | No | none | OpenAI-compatible endpoint the judge calls. Read in `src/pkg/dashboard/eval_judge.go`; empty keeps the judge disabled even when a model is set. |
| `HIVE_EVAL_JUDGE_API_KEY` | No | none | API key for the judge endpoint. Read in `src/pkg/dashboard/eval_judge.go`; empty keeps the judge disabled even when a model is set. |
| `HIVE_EVAL_JUDGE_MAX_PER_DAY` | No | `0` | Caps how many judge comparisons the hub runs per UTC day when the judge is enabled (#22359); `0` disables judging even when a model is set, so enabling the judge always takes an explicit positive cap. Same setting as `hub.eval_judge_max_per_day`. |
| `HIVE_HUB_OAUTH_CLIENT_SECRET` | Required when hub OAuth is enabled | none | OAuth client secret used during callback token exchange. |
| `HIVE_HUB_SLACK_BOT_TOKEN` | No | none | Slack bot token for hub Slack notifications. |
| `HIVE_HOSTED_POD_NO_READY_THRESHOLD` | No | `15m` | Go duration (e.g. `30m`) a hosted hive may have no ready pod before the hub reports it red and sends an alert. See `fleet-health.md`. |
| `HIVE_HUB_ACCESS_HOLD_FOR` | No | `30m` | Go duration (`0s` to `24h`) an incomplete user-store scan holds every hive's access list before the hub delivers the list built from the readable records and alerts hub admins with the unreadable file names and how long the hold has lasted (`src/pkg/hub/access_list_hold.go`, [#25035](https://github.com/hivecommons/hive/issues/25035)). Measured in time, not scans, because every hive's heartbeat scans the store. An unreadable user-store directory never ends the hold (that list would revoke every member); past the bound the alert says the lists are still held. The alert clears on the next complete scan. |
| `HIVE_HUB_SKIN_STOREFRONT_ORIGIN` | No | `https://docs.hivecommons.dev` | Origin the skin marketplace's session and mutation routes allow with credentials (CORS), so the storefront at docs.hivecommons.dev can carry the hub's session cookie. Public catalogue reads answer any origin without credentials. |
| `HIVE_HUB_SKIN_BLOCKED_WORDS` | No | none | Comma-separated deny list screened at skin publish (RFC #22969 §12 trademark keywords): a skin whose id, name or description contains a listed word is refused with 422. |
| `HIVE_HUB_SKIN_PROMOTION_PAUSED` | No | unset (running) | Admin kill switch for the hourly skin soak-promotion job (edge → candidate → stable after 72 h with no new reports and no apply failures). The job keeps ticking while paused, so unpausing applies within the hour. |
| `HIVE_SKINS_DATA_DIR` | No | `data.skins_dir`, then `/data` | Durable root for marketplace-installed skins (RFC #22969 S-38); records live under `<dir>/skinmarketplace`, separate from the local skin library's `<dir>/skins`. Overrides `data.skins_dir`. |
| `HIVE_NTFY_SERVER` | No | none | ntfy server for hub auth-audit and hosted-pod-not-ready alerts. |
| `HIVE_NTFY_TOPIC` | No | none | ntfy topic for hub auth-audit and hosted-pod-not-ready alerts. |
| `HIVE_HUB_SLOT_DATA_STALE_BYTES` | No | `2147483648` (2 GiB) | An unclaimed pool slot whose reported `/data` holds more than this many bytes raises a `slot-data-stale` alert and is reset once idle (`src/pkg/hub/storage_hygiene.go`, [#20927](https://github.com/hivecommons/hive/issues/20927)). |
| `HIVE_HUB_SLOT_DATA_MAX_AGE` | No | `6h` | A slot is only judged on a `/data` size the spoke measured within this Go duration; older carried-forward reports are ignored. |
| `HIVE_HUB_SLOT_STORAGE_RESET_ENABLED` | No | `true` | Set `false` to report stale unclaimed slots without resetting them. Claimed (customer) hives are never reset either way. |
| `HIVE_HUB_SLOT_RESET_MIN_IDLE` | No | `24h` | Go duration a stale slot must sit unclaimed (since it was created or last assigned) before it is reset. |
| `HIVE_HUB_SLOT_STORAGE_INTERVAL` | No | `1h` | How often the hub's slot-storage lane runs (Go duration, minimum `1m`). |
| `HIVE_HUB_SLOT_RESETS_PER_RUN` | No | `1` | Maximum stale slots reset per cluster per pass (0 to 10), so the pool refills gradually. |
| `HIVE_BACKUP_KEY` | Yes for hub DR backups; optional for spoke backups | none | 64-character hex AES-256 key. For spoke backups it is now a **fallback**: owners set the key from Governor Config → Security → Backup (`governor.backup.key_file`), which takes precedence and needs no deployment access. With no key from any source, backup creation fails rather than writing plaintext. |
| `HIVE_BACKUP_BUCKET` | Required for OCI upload mode | none | OCI Object Storage bucket for hub backup archives. |
| `HIVE_BACKUP_DATA_DIR` | No | `/data` | Hub data directory used by `hive-backup`. |
| `HIVE_BACKUP_RETENTION` | No | `30` | Archive count per history for full-fleet, partial-spoke, and hub-only backups. |
| `HIVE_BACKUP_OCI_ENDPOINT` | No | OCI SDK default endpoint | OCI Object Storage endpoint override. |
| `HIVE_HUB_NAMESPACE` | No | current/default namespace | Hub namespace override for backup collection. |
| `HIVE_KUBECONFIG_DIR` | No | `/etc/hive/kubeconfigs` | Directory containing per-cluster kubeconfigs for remote spoke backup collection. |
| `HIVE_SPOKE_BACKUP_DATA_DIR` | No | `/data` | Spoke data directory for on-demand spoke backup. |
| `HIVE_NOUS_DATA_DIR` | No | `data.nous_dir`, then `/data/nous` | Durable root for Nous (Experiment Lab) state — governor ledger and principles, baseline snapshots, dashboard panel config. Overrides `data.nous_dir`. The spoke backup always captures `<data-dir>/nous`, so relocating the root outside `/data` takes it out of the owner backup. |
| `HIVE_NOUS_GATE_POLL_INTERVAL` | No | `nous.gate_poll_seconds`, then `15s` | Go duration between checks of `<nous_dir>/gates/pending.json` for a gate the experiment agent is waiting on (RFC #11585 part 3). Overrides `nous.gate_poll_seconds`; `GET /api/nous/gate-pending` also checks on demand. |
| `HIVE_NOUS_DISPATCHER` | No | `nous.dispatcher`, then `inline` | How Nous drives model calls: `inline` (in-process campaign loop via `bin/nous-runner.sh`) or `sdk` (legacy agent-SDK mode). The hive resolves it once and exports the result to agents with the `experimenter` role only; `bin/nous-runner.sh` reads it when `NOUS_AGENT` is not already set. Unknown values are ignored (RFC #11585 part 5). |
| `HIVE_NOUS_FETCH_ALLOWLIST` | No | `nous.fetch_allowlist`, then `github.com` | Comma-separated exact hostnames `hive nous-setup` may fetch pinned campaign dependencies from (RFC #11585 part 7). Overrides `nous.fetch_allowlist`; a blank value is ignored. The hive resolves it once and exports the result to agents with the `experimenter` role only, so the setup step in the agent pane enforces the operator's list; a value of just `,` is how an explicitly empty (deny-all) yaml list is exported. |
| `HIVE_NOUS_ARTIFACT_REPO` | No | `nous.artifact_repo.repo`, then unset (disabled) | `owner/name` of the optional GitHub artifact repository the hive mirrors finished Nous campaign folders to as PRs (RFC #11585 part 8). Unset or blank keeps the mirror off. The hive pushes with its own App identity; the destination must have the App installed with contents and pull-request write access. |
| `HIVE_NOUS_ARTIFACT_BRANCH` | No | `nous.artifact_repo.branch`, then the repository's default branch | Base branch the artifact PRs target. |
| `HIVE_NOUS_ARTIFACT_PATH` | No | `nous.artifact_repo.path`, then `campaigns` | Path prefix inside the artifact repository under which `<campaign-id>/` folders are written. Normalised to a clean relative path; `.` or empty means the repository root. |
| `HIVE_NOUS_ARTIFACT_SYNC_INTERVAL` | No | `nous.artifact_repo.sync_interval_seconds`, then `5m` | Go duration between mirror passes; values below `30s` are raised to `30s`. Each pass scans local disk and only calls GitHub for campaigns that are new or changed. |
| `HIVE_NOUS_ENGINE` | No | `agents.<name>.engine`, then `nous` | Set by the hive on `experimenter` agents only: the experimentation engine that agent runs. Not read from the hive's own environment. |
| `OCI_TENANCY_OCID` | Required for OCI FSS/Object Storage flows | none | OCI tenancy OCID. |
| `OCI_USER_OCID` | Required for OCI FSS/Object Storage flows | none | OCI user OCID. |
| `OCI_FINGERPRINT` | Required for OCI FSS/Object Storage flows | none | OCI API key fingerprint. |
| `OCI_PRIVATE_KEY` | Required for OCI FSS/Object Storage flows | none | OCI API private key PEM content. |
| `OCI_REGION` | Required for Object Storage backup | none | OCI Object Storage region. |
| `OCI_FSS_REGION` | Required for OCI FSS provisioning unless region is otherwise configured | none | OCI File Storage region. |
| `OCI_COMPARTMENT_ID` | Required for OCI FSS provisioning | none | OCI compartment OCID. |
| `OCI_AVAILABILITY_DOMAIN` | Required for OCI FSS provisioning | none | OCI availability domain. |
| `OCI_MOUNT_TARGET_ID` | Required for OCI FSS provisioning | none | OCI mount target OCID. |
| `OCI_EXPORT_SET_ID` | Required for OCI FSS provisioning | none | OCI export set OCID. |
| `HIVE_HUB_ADMIN_USERNAME` | No | `clubanderson` | Single root hub admin GitHub username when `HIVE_HUB_ADMINS` is unset. Root admins are configuration-managed and cannot be revoked from the UI. |
| `HIVE_HUB_ADMINS` | No | none | Comma-separated root hub admin identities (bare GitHub logins are treated as `github:<login>`). When set, this replaces `HIVE_HUB_ADMIN_USERNAME`. Root admins may grant or revoke additional hub admins from the dashboard; those UI grants are persisted in `/data/hub-admins.json` and do not become root admins. |
| `HIVE_HUB_GITHUB_APP_ID` | Recommended on hubs | none | GitHub App ID for hub-originated `api.github.com` reads. When this, `HIVE_HUB_GITHUB_INSTALLATION_ID`, and `HIVE_HUB_GITHUB_APP_KEY_FILE` are all set, the hub mints cached installation tokens and spends the App installation quota instead of an operator's personal quota. |
| `HIVE_HUB_GITHUB_INSTALLATION_ID` | Recommended on hubs | none | GitHub App installation ID paired with `HIVE_HUB_GITHUB_APP_ID` for hub reads. |
| `HIVE_HUB_GITHUB_APP_KEY_FILE` | Recommended on hubs | none | Path to the mounted GitHub App private key PEM used to mint the hub installation token. Mount it from a Kubernetes Secret and keep it readable only by the hub container. |
| `HIVE_HUB_GITHUB_TOKEN` | Legacy fallback | none | Legacy hub-side PAT for hub-originated `api.github.com` reads. The hub now tries the App installation token first, then this token, then anonymous reads. Remove this PAT after the three App env vars are set; a PAT shares the configured user's personal 5000 req/h bucket with their laptop `gh` and other tools. |
| `HIVE_HUB_RELEASE_TRACKING_DISABLED` | No | unset (tracking on) | `1`, `true` or `yes` turns off the hub's release tracking ([#19726](https://github.com/hivecommons/hive/issues/19726)): the branch-tip SHA poll against `api.github.com`, image-branch discovery against `ghcr.io` and the GitHub branch list, the release-channel resolver against `ghcr.io`, the stable-promotion status reads (workflow runs and tag generations), and the image-pulls snapshot from `github.com`. The dashboard then shows its "unknown" state for the latest-image and channel rows, no "behind" badge appears, and hub and spoke auto-upgrade have no target. The SHA poller's reconciliation lanes keep running. For hubs whose operator manages versions outside the hub and denies egress to GitHub and GHCR; see [network-requirements.md](network-requirements.md#hub-outbound-hosts). |
| `HIVE_HUB_MODE` | No | unset (hosted) | `self-hosted` (case-insensitive) marks a hub that provisions no hives and only serves self-registered spokes ([#20196](https://github.com/hivecommons/hive/issues/20196)). With no cluster registry file at `/data/saas/clusters.json`, a self-hosted hub uses an empty cluster registry instead of synthesizing the `OKE (default)` / `hive-oke` cluster, so Usage, Cluster Health and Scale Controls show no phantom cluster. A registry file that exists is loaded as before. The mode is reported to the dashboard as `hub_mode` (`hosted` or `self-hosted`) in the `/api/auth/user` payload. Unset or any other value keeps the hosted behaviour. |
| `HIVE_HUB_DISCORD_REQUESTS_WEBHOOK` | No | none | Secret Discord webhook URL for the hosted hub's request channel. When set, each new hosted-hive provision request posts one asynchronous message to Discord; unset is a no-op. In Kubernetes, add the key to the hub Secret (for the hosted service, `hive-hub-secrets` in the `hive-hub` namespace) and mount it as an env var on the `hive-hub` Deployment. |
| `HIVE_REACH_REPO_DIR` | No | none (GitHub compare API) | Local clone the reach ancestry check resolves against via `git merge-base --is-ancestor`. The hub image ships no clone, so the compare-API adapter is the default. |
| `HIVE_REACH_NEVER_RAN_DAYS` | No | `3` | Never-ran grace period in days (integer, > 0). Absent or invalid values fall back to the default. |
| `HIVE_PROVISION_WORKERS` | No | saved scale setting, else built-in default | Provision queue worker count. The saved dashboard scale setting takes precedence over this variable. |
| `HIVE_PROVISION_PER_CLUSTER` | No | saved scale setting, else built-in default | Maximum concurrent provisions per cluster. |
| `HIVE_KUBECTL_MAX_PER_CLUSTER` | No | saved scale setting, else built-in default | Maximum concurrent `kubectl` executions per cluster. |
| `HIVE_UPGRADE_WAVE_SIZE` | No | saved scale setting, else built-in default | Maximum number of hives on one cluster that may be mid-upgrade at once (default `4`). Auto-upgrades over the cap wait for a later poll cycle; a daily/weekly hive keeps its window open while it waits. |
| `HIVE_UPGRADE_SPREAD_MINUTES` | No | saved scale setting, else `120` | Width of the per-hive stagger for daily/weekly auto-upgrades ([#20919](https://github.com/hivecommons/hive/issues/20919)). Each hive starts at the 13:00 ET window plus a fixed offset derived from a hash of its hive id, so its start time is stable across hub restarts. Clamped so the start never leaves the window's calendar day. |
| `HIVE_UPGRADE_DEBOUNCE_SECONDS` | No | built-in default | Debounce window before an upgrade wave starts. |
| `HIVE_UPGRADE_MAX_HOLD_SECONDS` | No | built-in default | Maximum time an upgrade may be held before proceeding. |
| `HIVE_UPGRADE_COOLDOWN_SECONDS` | No | `21600` (6h) | Minimum interval between automatic upgrades of the same instant-mode hive; a newer target inside the cooldown is deferred and the newest one is applied once it expires. Negative disables. |
| `HIVE_UPGRADE_PREPULL` | No | off | Set to `on`/`true`/`yes`/`1` to pre-pull the target hive image onto each cluster's schedulable nodes before a daily or weekly upgrade window opens (#20920). One short-lived pull pod per node lacking the image is created in a hosted hive namespace and deleted once the node has the image, the pod finishes, or two hours pass. Needs pod get/list/create/delete and node get/list access on the cluster; a Failed pull pod is kept (not recreated) until the two hours pass; the lane is off, and existing pull pods are cleaned up, while spoke upgrades are paused; push-reported clusters are skipped. |
| `HIVE_UPGRADE_PREPULL_LEAD_MINUTES` | No | `120` | How many minutes before a scheduled upgrade window opens the pre-pull starts. Invalid or non-positive values use the default. |
| `HIVE_VANITY_REPAIR_SUCCESS_COOLDOWN` | No | `24h` | Go duration a hive is skipped by the heartbeat-kick vanity-URL repair after a **successful** repair (mint or drift-adopt). One of the [#5923](https://github.com/hivecommons/hive/issues/5923) guardrails (`pkg/hub/saas_provision.go`); the env overrides exist for emergency production tuning without a rebuild. Invalid or non-positive values fall back to the default. |
| `HIVE_VANITY_REPAIR_FAILURE_BACKOFF` | No | `1h` | Go duration the same repair path waits after a **failed** attempt before retrying a hive, preventing tight loops against unreachable clusters or an exhausted mint budget. |
| `HIVE_VANITY_MINT_BUDGET` | No | `20` | Fleet-wide cap (positive integer) on vanity-host certificate **mints** from the repair path per window — sized well under Let's Encrypt's 50 certificates / registered domain / 168h limit so the remainder stays reserved for claim-time provisioning. |
| `HIVE_VANITY_MINT_WINDOW` | No | `168h` | Go duration of the rolling window `HIVE_VANITY_MINT_BUDGET` is counted over. |
| `HIVE_IMAGE_BUILD_STALE_AFTER` | No | `90m` | Go duration a branch HEAD may stay non-ready (docker workflow queued/building, image not yet on GHCR) before the hub reports its `latest_sha_image_status` as `stale` on the dashboard (`pkg/hub/saas.go`). |
| `HIVE_FLEET_RUN_WAIT_AMBER_SECONDS` | No | `3600` | Seconds a run must wait on a human before its fleet-health verdict ambers. `fleet.run_wait_amber_seconds` overrides it; in both sources `0` (or anything unparseable/negative) means "unset, use the default" (`pkg/hub/health_verdict.go`). |
| `HIVE_HUB_UPGRADE_HISTORY_MAX` | No | `14` | Attempts and held windows the hub keeps per hive in `/data/saas/upgrade-history/<hive>.json`, so the upgrade history survives a restart (`pkg/hub/upgrade_history.go`). |
| `HIVE_ADVISORY_POST_RETRY_BACKOFF_S` | No | `3600` | Seconds the spoke pauses advisory digest writes after a `403 Resource not accessible by integration`, when `governor.advisory.post_retry_backoff_s` is unset. Negative disables the pause. |
| `HIVE_ADVISORY_PER_REPO` | No | `false` | When `governor.advisory.per_repo` is absent from `hive.yaml`, `true` gives every monitored repo its own Hive Advisory Report in addition to the one in the primary repo. An explicit `per_repo` (or the Settings toggle) wins. See [advisory.md](advisory.md#one-report-or-one-per-repo). |
| `HIVE_ADVISORY_ISSUE_AGING_AFTER` | No | `45m` | Age (Go duration) after which a hive's advisory digest is bucketed `aging` in hub fleet-row freshness reporting (`pkg/hub/advisory_issue_activity.go`). Must be set **below** `HIVE_ADVISORY_ISSUE_STALE_AFTER`: if stale ≤ aging, **both** thresholds silently revert to their defaults. |
| `HIVE_ADVISORY_ISSUE_STALE_AFTER` | No | `1h30m` | Age (Go duration) after which the same advisory-digest freshness struct is bucketed `stale` and drives the advisory-stale verdict. Same pairing rule as above: a value ≤ the aging threshold makes both revert to defaults. |
| `HIVE_HUB_PUBLIC_URL` | No | none (chain continues) | First variable in the hub public-origin chain used to build notification deep links and to match the hub domain suffix. Precedence: `HIVE_HUB_PUBLIC_URL` → `HIVE_PUBLIC_URL` → `HIVE_HUB_BASE_URL` → `HIVE_DASHBOARD_URL` → `HIVE_HUB_URL`, then the compiled-in canonical public origin (links) or the default cluster domain (suffix match). |
| `HIVE_PUBLIC_URL` | No | none (chain continues) | Second variable in the hub public-origin chain — see `HIVE_HUB_PUBLIC_URL` for the full precedence order. |
| `HIVE_HUB_BASE_URL` | No | none (chain continues) | Third variable in the hub public-origin chain — see `HIVE_HUB_PUBLIC_URL` for the full precedence order. |

### Secrets at rest (keystore)

The spoke seals every secret value it stores on the data volume — the
`/data/secrets/*` key files, the Copilot device-flow token and the
`github.token` value in `hive.yaml.runtime` — through a keystore provider
([#18214](https://github.com/hivecommons/hive/issues/18214); see
[security-model.md](security-model.md#5-network-and-credentials)). Key
material is resolved in the order listed; the first non-empty source is the
current generation and every other non-empty one is accepted for decryption
only, so moving from the heartbeat default to an explicit key, or a hub
rotation, never strands a sealed file.

| Variable | Required | Default | Purpose |
|---|---:|---|---|
| `HIVE_KEYSTORE_PROVIDER` | No | `env` | Which provider seals secrets: `env` (AES-256-GCM under a key derived from the variables below), `openbao` (OpenBao Transit, [#18216](https://github.com/hivecommons/hive/issues/18216)), or `none` (explicit plaintext). A name the binary does not know, or a provider that cannot be built, refuses boot rather than falling back to plaintext. |
| `HIVE_SECRETS_KEY_FILE` | No | none | Path to a file holding the key material for the `env` provider (at least 16 bytes). Wins over every other source. Mount it from a Kubernetes Secret or a Docker secret, never from the data volume. |
| `HIVE_SECRETS_KEY` | No | none | Key material for the `env` provider, inline. Used when no key file is set. |
| `HIVE_SECRETS_KEY_PREVIOUS` | No | none | Retired key material, decrypt-only. Set it beside the new key for one boot after a rotation; files sealed under the old generation are re-sealed under the new one as they are read, and the boot sweep covers the ones nothing reads. |
| `HIVE_HEARTBEAT_KEY_PREVIOUS` | No | none | The previous hub-provisioned heartbeat key, decrypt-only, for a spoke whose default key material changed with a hub master-key rotation. Only the secrets keystore reads it; it is decrypt-only when `HIVE_SECRETS_KEY` or `HIVE_HEARTBEAT_KEY` is set, and becomes the sealing key when neither is. The heartbeat bearer, SSO, session, terminal and invite checks do not, and the hub never sets it. See [hub-deployment.md](hub-deployment.md#master-rotation-and-spokes-that-hold-only-derived-keys). |
| `HIVE_OPENBAO_ADDR` | With `openbao` | none | OpenBao (or Vault-API compatible) server URL for the `openbao` provider, e.g. `https://openbao.openbao.svc:8200`. See [integrations/openbao.md](integrations/openbao.md). |
| `HIVE_OPENBAO_TOKEN` | One of token, token file or role | none | Client token for the `openbao` provider. Prefer the file or Kubernetes auth. |
| `HIVE_OPENBAO_TOKEN_FILE` | One of token, token file or role | none | File holding the client token (a mounted Secret). |
| `HIVE_OPENBAO_K8S_ROLE` | One of token, token file or role | none | Kubernetes auth role: the pod's projected ServiceAccount JWT is exchanged for a client token at `/v1/auth/<mount>/login`, renewed ahead of its lease and re-obtained when a renewal is refused. |
| `HIVE_OPENBAO_K8S_MOUNT` | No | `kubernetes` | Kubernetes auth mount. |
| `HIVE_OPENBAO_K8S_JWT_FILE` | No | `/var/run/secrets/kubernetes.io/serviceaccount/token` | Where the ServiceAccount JWT is read from. |
| `HIVE_OPENBAO_TRANSIT_MOUNT` | No | `transit` | Transit engine mount. |
| `HIVE_OPENBAO_KEY` | No | `hive-<hive id>` | Transit key name; created as `aes256-gcm96` when missing and the token may create it. |
| `HIVE_OPENBAO_NAMESPACE` | No | none | Sent as `X-Vault-Namespace` on every request. |
| `HIVE_OPENBAO_CA_FILE` | No | system roots | PEM bundle that verifies the server certificate. |
| `HIVE_OPENBAO_TIMEOUT` | No | `10s` | Per-request timeout (Go duration). |

With `env` selected (the default) and none of these set, the hub-provisioned
`HIVE_HEARTBEAT_KEY` is the key material, derived through HKDF with a
dedicated info string so the signing key itself never encrypts anything. A
self-hosted hive with no heartbeat key and no `HIVE_SECRETS_KEY` keeps storing
secrets in plaintext and logs one `WARN` at boot: there is nowhere outside the
data volume to put a generated key, and a key stored next to the data would
protect nothing.

### Spoke-side derived keys

A hub-hosted spoke is provisioned with only the derived sub-keys it needs and
never receives the master `HIVE_HUB_SECRET`. `HIVE_SESSION_KEY` is no longer
one of them (see its row). When one of these is unset, the
spoke derives the same domain-separated sub-key from `HIVE_HUB_SECRET`, so a
spoke still rolling on an older Deployment keeps working. Both sources yield the
identical key, so hub verification succeeds either way; a lookup fails closed
only when neither is configured.

| Variable | Required | Default | Purpose |
|---|---:|---|---|
| `HIVE_HEARTBEAT_KEY` | No | derived from `HIVE_HUB_SECRET` | Spoke heartbeat signing sub-key. For a self-service (`byo-`) hive this is the only key the spoke holds: the hub mints it at registration, shows it once, and stores only a hash. There is no derivation fallback for a `byo-` ID; rotate it from the dashboard if it is lost (see [hub-deployment.md](hub-deployment.md#self-service-registration)). |
| `HIVE_SESSION_KEY` | No | derived from `HIVE_HUB_SECRET` | Legacy. No longer provisioned: the hub's per-hive env reconcile sweep removes it from spoke Deployments (`pkg/hub/perhive_env_reconcile.go`, [#3234](https://github.com/hivecommons/hive/issues/3234)). Nothing signs or verifies with it. The Node proxy still reads it, or derives it from `HIVE_HUB_SECRET`, only as one of its two hub-hosted signals; the other is `HIVE_SESSION_PUBLIC_KEY`. |
| `HIVE_CUSTOMER_MATCH_KEY` | No | derived from `HIVE_HUB_SECRET` and `HIVE_ID` | Per-hive key the Customers hub import salts GitHub login hashes with (label `hive-customer-match-v1`). Never the heartbeat bearer. Without it and without `HIVE_HUB_SECRET` the import asks nothing. |
| `HIVE_INVITE_KEY` | No | derived from `HIVE_HUB_SECRET` | Per-hive contributor-invite signing key. Symmetric: the spoke both mints and verifies invite tokens with it. |
| `HIVE_TERMINAL_KEY` | No | self-derived per-hive from `HIVE_HUB_SECRET` + `HIVE_ID` | Per-hive terminal-assertion signing key. It never falls back to a fleet-uniform key. |
| `HIVE_SSO_PUBLIC_KEY` | No | none | Ed25519 **public** key a spoke verifies hub-minted SSO handoff tokens with. Holding only the public key, a spoke can verify but cannot mint. |
| `HIVE_SSO_PUBLIC_KEY_PREV` | No | none | Previous SSO public key, accepted during rotation so a spoke bridges a hub key change. |
| `HIVE_SSO_KEY` | No | none | Legacy symmetric SSO key, still read for one release so spokes on a pre-cutover Deployment keep working. |
| `HIVE_SESSION_PUBLIC_KEY` | No | none | Ed25519 **public** key (exactly 64 hex characters) the spoke's Node proxy (`src/proxy/server.js`) verifies hub-minted session cookies with. Set at provisioning and kept converged by the hub's per-hive env reconcile sweep (`pkg/hub/perhive_env_reconcile.go`) — do not hand-edit it on hosted spokes. It is also the proxy's hub-hosted signal: when it, `HIVE_SESSION_KEY` or `HIVE_HUB_SECRET` is set, the proxy treats the spoke as hosted and starts without `HIVE_DASHBOARD_TOKEN`. |
| `HIVE_SESSION_PUBLIC_KEY_PREV` | No | none | Previous-generation session public key, also accepted by the proxy so terminal sessions keep verifying while a hub key rotation's reconcile sweep walks the fleet (`pkg/hub/hub_pubkey_generations.go`). A deliberately separate variable — a `<hex>,<hex>` list in the primary would be silently truncated by Node and rejected by the Go verifier. Unset on an un-rotated fleet. |

### Hub login providers

`HIVE_HUB_OAUTH_CLIENT_ID`/`_CLIENT_SECRET` enable **GitHub** login. Additional human-login providers are OIDC-based and each is enabled by setting its client id ([#3664](https://github.com/hivecommons/hive/pull/3664)). Per provider `<P>` in `GOOGLE`, `IBMID`, `REDHAT`, `MICROSOFT`, `CUSTOM`:

| Variable | Required | Default | Purpose |
|---|---:|---|---|
| `HIVE_HUB_OIDC_<P>_CLIENT_ID` | Enables the provider | none | Provider is absent from the login picker until set. |
| `HIVE_HUB_OIDC_<P>_CLIENT_SECRET` | Yes when enabled | none | OIDC client secret. |
| `HIVE_HUB_OIDC_<P>_ISSUER` | Required for `IBMID` and `CUSTOM` | Google/Red Hat/Microsoft have built-in issuers | OIDC issuer URL (discovery + JWKS). |
| `HIVE_HUB_OIDC_<P>_SCOPES` | No | `openid email profile` | Space- or comma-separated scope override. |
| `HIVE_HUB_OIDC_<P>_DISPLAY` | No | provider name | Login button label override. |
| `HIVE_HUB_OIDC_<P>_SUBJECT_CLAIM` | No | `sub` (IBMid: `uid`) | Claim used as the stable subject. |
| `HIVE_HUB_OIDC_MICROSOFT_TENANT` | No | `organizations` | Entra tenant segment of the issuer URL. |
| `HIVE_HUB_OIDC_MICROSOFT_ALLOWED_TENANTS` | No | none | Restricts accepted Entra tenants. |

With two or more providers configured, `/login` renders a provider picker; with exactly one it redirects straight into it. A provider with a client id but missing/invalid issuer is **silently skipped** so it cannot take down login for the others — check the `hub login enabled providers=` startup log line when a button is missing.

#### Linking a GitHub login to an OIDC sign-in

A person signed in through an OIDC provider can link the GitHub login they control ([#19992](https://github.com/hivecommons/hive/issues/19992)). It needs `HIVE_HUB_OAUTH_CLIENT_ID`/`_CLIENT_SECRET`, because the person proves the GitHub side by completing GitHub OAuth from their own hub session: `POST /api/auth/github-link/start` (required form field `login`, which the GitHub account must match). The callback refuses the link when the signed-in hub identity changed since the start, when GitHub returns a different account, or when the login is already linked to another hub user.

**In the hub UI** ([#20467](https://github.com/hivecommons/hive/issues/20467)), the My Hives dashboard shows a GitHub link panel to a person signed in through an OIDC provider on a hub with GitHub OAuth configured. Unlinked, it asks for the GitHub login and has a **Link GitHub** button. Linked, it shows the login, the date it was proven and the date it lapses, with **Prove again** and **Unlink** buttons. From a week before the link lapses, and after it has lapsed, the panel shows a notice asking for a new proof. `GET /api/auth/github-link` returns the same state: `available`, `linkable`, and for a link `github_login`, `linked_at`, `lapses_at`, `lapse_soon` and `lapsed`. A refused callback answers a page that says why; when GitHub returns another account, the page names both the login you asked for and the one GitHub returned.

**A GitHub App works as the credential.** The link step uses GitHub's web flow (`login/oauth/authorize`, `login/oauth/access_token`) and `GET /user`, which a GitHub App's user authorization supports too, so `HIVE_HUB_OAUTH_CLIENT_ID`/`_CLIENT_SECRET` can be either an OAuth App's or a GitHub App's client id and secret. The expiring user token and refresh token a GitHub App returns are used once to read the login, then dropped. A GitHub App for this needs:

- one callback URL, `<hub>/api/auth/callback`;
- no repository, organization or account permissions (reading the signed-in user's login needs none);
- no webhook (clear **Active**);
- **Enable Device Flow** off;
- installable by **Any account** if people outside the App owner's account must authorize it. A user authorizes a GitHub App without installing it, so this setting may not be needed; this has not been verified.

The same client id and secret also serve GitHub sign-in to the hub, if that is enabled.

- Nobody else can create a link. A hub admin can only remove one (`POST /api/admin/users/github-link` with `action: unlink`), and the person can remove their own (`POST /api/auth/github-link/unlink`).
- The hub forwards a proven link to a spoke in the SSO handoff. The spoke uses it only for contributor features keyed by GitHub login (the contribute page, invites, label interests, dossier), so the person gets exactly the contributor access that login already has there.
- The link never changes the person's spoke role, and the merge engine never reads it. A linked owner's PRs count as owner-authored only when `dashboard.authorized_users` already lists that GitHub login as an owner.
- A spoke owner can revoke a link on that spoke with `POST /api/auth/github-link/revoke` and `{"identity": "<provider>:<subject>"}`. A later proof on the hub restores it.
- Link, unlink, refusals and revocations are audited (hub `audit: github ...` log lines; spoke `github_link_session`, `github_link_revoked`, `github_link_refused`).
- Which spokes use the link: a spoke the person opens from the hub through an SSO handoff (the hub mints an SSO token, the spoke turns it into its own session) uses it. A hub-proxied spoke reads the visitor from the hub's injected header, not an SSO session, and does not use the link yet.
- The `login` field is required, so GitHub cannot silently link whichever account the browser is signed in to. The state cookie has the `__Host-` prefix, so the link flow needs an HTTPS hub.
- A spoke honours a link on a session for 12 hours after the SSO handoff that attached it, and refuses a hub proof older than 90 days (a GitHub login can be renamed and re-registered), so an unlink on the hub reaches existing spoke sessions on their next handoff and a link must be proven again periodically.
- An admin using "View as user" never carries that user's link into an SSO handoff.
- Every spoke the person opens from the hub learns the link, because linking is the person's own request to use the GitHub login there.

## Kubernetes downward API and platform variables

| Variable | Required | Default | Purpose |
|---|---:|---|---|
| `POD_NAMESPACE` | No | `NAMESPACE`, then `default` | Preferred downward-API namespace value for dashboard/spoke identity. |
| `NAMESPACE` | No | `default` | Fallback namespace when `POD_NAMESPACE` is unset. |
| `KUBERNETES_SERVICE_HOST` | Set by Kubernetes | none | Used with `KUBERNETES_SERVICE_PORT` to detect in-cluster execution and build API URLs. |
| `KUBERNETES_SERVICE_PORT` | Set by Kubernetes | none | Kubernetes API service port. |
| `HOME` | Set by OS/container | none | Used to locate CLI credentials in several backend probes. |
| `PATH` | Set by OS/container | none | Used by helper tests and inherited by subprocesses. |

## Contributor relay and top-level helper scripts

| Variable | Required | Default | Purpose |
|---|---:|---|---|
| `HIVE_CLIENT_NAME` | No | `hivectl` | Name reported when `hivectl hives add` or `hivectl hives preset` registers a contributor. A non-empty `--client-name` takes precedence. |
| `HIVE_CLIENT_VERSION` | No | none (omitted) | Version reported with the client name on contributor registration. A non-empty `--client-version` takes precedence. |
| `HIVE_HUB` | Required after registration for contributor relay; `just` can discover/set it | `wss://hive.hivecommons.dev/contribute` (the `Justfile` default; the legacy `wss://hive.kubestellar.io/contribute` value is treated as unset and triggers the hive lookup) | Contributor WebSocket hub URL. Comma-separated values are supported with matching `HIVE_REGISTRATION_TOKEN` entries. |
| `HIVE_REGISTRATION_TOKEN` | Yes for contributor relay | none | Contributor registration token. Comma-separated values match `HIVE_HUB` by position. |
| `HIVE_REPO_SCOPE` | No | none (written by `hivectl`) | Per-hub repository scope projected into `contributor.env` by `hivectl` profiles, aligned with `HIVE_HUB` by position and separated by `,`; each entry is `*` (legacy profile, unrestricted), empty (no repositories), or that hub's canonical repository IDs joined by `;`. The value is single-quoted in the file; the relay's env-file parser strips the quotes. Split on `,` first, then `;`. See [hivectl](hivectl.md#hives--named-profiles-for-the-hives-you-contribute-to). |
| `HIVE_REPO_SCOPE_VERSION` | No | none (written by `hivectl`) | Monotonic counter incremented on every profile-store commit; lets the relay detect that `HIVE_REPO_SCOPE` changed. |
| `HIVE_COMMONS_STRATEGY` | No | `ranked` | Multi-hive routing strategy for The Commons. `ranked` keeps strict rank order and falls through only when a hive has no work; `spread` does rank-weighted rotation with periodic mixing; `neediest` scores subscribed hubs by `actionable_items` plus idle contributor capacity from `/api/contribute/status`. Read between tasks only. |
| `HIVE_COMMONS_SPREAD_MIX_EVERY` | No | `7` | In `spread`, choose randomly from the weighted rank cycle every N completed/failed tasks. `0` disables random mixing. |
| `HIVE_COMMONS_NEEDIEST_REFRESH_MS` | No | `60000` | In `neediest`, milliseconds between `/api/contribute/status` refreshes per subscribed hub. `0` disables the interval. |
| `HIVE_MAX_PARALLEL_FIXES` | No | `1` (clamped to 0–16) | Maximum fix-pr sessions beside the interactive pane; `0` disables parallel fixes and forces preempt mode. The launcher environment takes precedence over `~/.config/hive/contributor.env`; restart the relay after changing it. |
| `HIVE_FIX_PR_TIMEOUT_MS` | No | `7200000` (2h) | Milliseconds before a headless fix-pr child is killed and the task reported failed. Same precedence and file as `HIVE_MAX_PARALLEL_FIXES`. |
| `HIVE_MAX_NEW_TASKS` | No | none (unbounded) | Bounded batch ([#22785](https://github.com/hivecommons/hive/issues/22785)): positive integer cap on new (non fix-pr) tasks this relay run accepts. Once task N is assigned the relay asks only for fix-pr rework and exits once the PRs it opened or reworked are merged, closed, or labelled `stage/085`/`090`/`100`. A bounded run takes no eval tasks. See [Bounded batches](contributor-relay.md#bounded-batches). |
| `HIVE_CONTRIBUTOR_QUOTA_HIVE_RESERVES` | No | none | Per-hive quota reserve ([#24846](https://github.com/hivecommons/hive/issues/24846) H10): a JSON object of hive host or public URL to a percentage from 0 to 100, for example `{"hive.example":40}`. A task from that hive is held unless every window stays above the larger of this value and the normal reserve. It can only raise the reserve. A malformed value stops the relay at start. |
| `HIVE_QUOTA_POOL_MAX_CONCURRENT` | No | `1` | Shared quota pool concurrency ([#24846](https://github.com/hivecommons/hive/issues/24846) H10): how many relays on one pool may hold a task at once. `1` keeps the rule that any peer reservation holds the next task. A higher number admits tasks concurrently while the reading stays above the reserve. Positive whole number. |
| `HIVE_FIX_ONLY` | No | off | `1`/`true`/`yes`/`on` starts the relay in fix-only mode: no new work, fix-pr rework only. It exits once the reworked PRs clear or after `HIVE_BATCH_IDLE_TIMEOUT`. |
| `HIVE_BATCH_IDLE_TIMEOUT` | No | `60m` with `HIVE_FIX_ONLY`, otherwise none | Idle exit for a fix-only relay: `90m`, `6h`, `3600s`, `1d`, or a bare number of minutes; `0` disables. |
| `HIVE_BATCH_POLL_INTERVAL` | No | `5m` | How often an idle fix-only relay re-reads its PRs with the contributor's `gh` login (at least `1s`). |
| `HIVE_RELAY_PERMIT_FILE` | No | `relay-permit.json` beside the relay status file | Where the relay looks for a one-task permit written by `hivectl relay permit` ([#24846](https://github.com/hivecommons/hive/issues/24846) H21), which lets a run past `HIVE_MAX_NEW_TASKS` or `HIVE_FIX_ONLY` take one more new task. Leave it unset unless the status file was moved. |
| `HIVE_RELAY_INTAKE_FILE` | No | `relay-intake.json` beside the relay status file | Where the relay looks for a runtime no-new-tasks request written by `hivectl relay intake` ([#24846](https://github.com/hivecommons/hive/issues/24846) H9). The request stops the relay asking for, and declines, new tasks and rework for every hive or named hives, until it is lifted or the relay restarts. |
| `HIVE_RELAY_TASK_CONTROL_FILE` | No | `relay-task-control.json` beside the relay status file | Where the relay looks for a one-task request written by `hivectl relay task pause\|resume\|hand-back\|park\|unpark` ([#24846](https://github.com/hivecommons/hive/issues/24846) H13). Leave it unset unless the status file was moved. |
| `AGENT_BACKEND` | No | `claude` | Contributor/agent CLI backend selector. |
| `AGENT_MODEL` | No | backend default, or `GOOSE_MODEL` for Goose fallback | Contributor/agent model override. |
| `HIVE_MLX_PYTHON` | For optional MLX when `python3` is not its native environment | `python3` | Native Apple Silicon Python 3.10+ virtualenv executable containing MLX/MLX-LM; metadata-only preflight never initializes the GPU. [MLX setup](contributor-relay.md#apple-mlx-local-inference). |
| `HIVE_MLX_ENDPOINT` | No | `http://127.0.0.1:8080/v1` | Optional MLX setup/serve endpoint. Only literal loopback HTTP `/v1` URLs; no credentials, redirects or public hosts. Setup persists it in Pi's `mlx` provider. Docker Desktop host networking connects the relay container to the Mac. |
| `HIVE_MLX_CONTEXT_WINDOW` | No | `8192` | Pi model context metadata at explicit MLX setup; positive integer. Not a host-RAM limit. |
| `HIVE_MLX_MAX_TOKENS` | No | `2048` | Pi output metadata at explicit MLX setup; positive integer smaller than context. Not a host-RAM limit. |
| `CONTRIBUTOR_MODE` | No | `interactive` | Contributor relay mode: `interactive` uses tmux; `headless` uses one-shot CLI execution for supported backends. |
| `HIVE_SESSION` | No | backend name (`AGENT_BACKEND`) | Optional session label for running multiple relays concurrently under one GitHub account. The hub keys task leases, assignment cooldowns, failure streaks, and ownership fences on `ContributorID#session`, so distinctly labeled relays hold independent task slots; auth, trust tier, model admission, and rate-limit accounting stay per-account. Sanitized to `[A-Za-z0-9._-]`, max 32 bytes. Set to the empty string to opt out (bare per-account identity, the historical single-session behavior). See `src/docs/contributor-relay.md`, "Running multiple backends under one account". |
| `HIVE_CONTRIBUTOR_INSTANCE` | No | unset (default instance) | Names this relay's isolated instance for concurrent isolated relays ([#24315](https://github.com/hivecommons/hive/issues/24315)). It keys the local PID record: the default instance uses `contributor-relay.pid`, an instance `X` uses `contributor-relay.<X>.pid`. Two relays with the same instance share one record and the second is refused; distinct instances run side by side. Only the PID record is keyed this way — `relay-status.json`, `hubs-seen.json` and the token cache stay per config dir, so instances sharing one config dir overwrite each other's status snapshot; give each instance its own config dir when per-instance status matters. `just contribute-hive-instance <profile>` sets it. See `src/docs/contributor-relay.md`, "Concurrent isolated relays". |
| `HIVE_RELAY_PID_FILE` | No | per instance (see `HIVE_CONTRIBUTOR_INSTANCE`) | Explicit path of the relay's PID/state record. The local launcher sets it to the record its start guard checked. |
| `HIVE_LOCAL_RELAY_MAX_INSTANCES` | No | `32` | Upper bound on live isolated local relays in one contributor config dir. Past it the local start guard refuses loudly and names this variable; a value that is not a positive integer falls back to the default. |
| `HIVE_AGENT_ROLE` | No | empty string | Optional contributor role claim sent during relay authentication (for example `scanner`, `quality`, or `outreach`) so the hub can apply role-aware policy. Whitespace is trimmed. A configured hub refuses the relay at connect unless the role is in `hub.clanker_agent_roles` and the login holds a `hub.clanker_agent_grants` entry for it; see [clanker-hive-agent-roles.md](clanker-hive-agent-roles.md). A grant with no `max_runners` is not capped, and such relays are not metered by `hub.tier_limits`. |
| `HIVE_CONTRIBUTOR_QUOTA_POOL_ACCOUNT` | No | none | Account label attached to the published contributor quota reading (provider rotation, [#6987](https://github.com/hivecommons/hive/issues/6987)). Deliberately independent of whether rotation itself is enabled — see `src/docs/contributor-relay.md`. |
| `HIVE_CONTRIBUTOR_QUOTA_POOL_DIR` | No | per-install directory under the platform user config dir (`$XDG_CONFIG_HOME` honoured explicitly, then `os.UserConfigDir()`), joined with `hive/contributor-quota` | Overrides where the contributor quota reading is published and read from. An explicit value always overrides the derived default in both directions (publisher and relay); `bin/contributor-relay.js` must derive the identical default path or the two never see each other's writes. |
| `HIVE_CONTRIBUTOR_QUOTA_PUBLISH` | No | on | Opt-out for the standalone contributor quota publisher ([#10299](https://github.com/hivecommons/hive/issues/10299)). The contributor image entrypoint and `just contribute-hive <cli> local` start `hive-quota-publisher` alongside the relay, so an unattended contributor feeds its own quota guard with no custom reader and no local Hive server. Set to `0`, `false`, `off` or `no` to launch without it; the publisher also stands down by itself when the guard is `off`, when `HIVE_CONTRIBUTOR_QUOTA_READING_FILE`/`_JSON` already supplies readings, or when the backend is not a supported subscription backend. |
| `HIVE_CONTRIBUTOR_COPILOT_MONTHLY_ALLOWANCE` | No | unset | Included Copilot premium requests per calendar month for a `copilot` contributor. Unset or invalid: the quota publisher stands down and an unprovisioned relay holds as `quota_unmeasurable`. |
| `HIVE_CODEX_AUTO_USE_BANKED_RESET` | No | off | Contributor-local opt-in ([#10597](https://github.com/hivecommons/hive/issues/10597)). When true (`1`/`true`/`yes`/`on`), the contributor quota guard admits work below the weekly reserve (but above 0% weekly) while a fresh reading shows `reset_credits_available > 0`. Only the weekly reserve is relaxed: short-term windows, 0% weekly, manual pauses, and unknown/stale readings still hold. The relay itself redeems nothing. Read only from the local environment (hub prompts and assignments cannot enable it); an invalid value fails relay startup. With the codex backend it also starts the banked-reset redemption controller inside `hive-quota-publisher` ([#10598](https://github.com/hivecommons/hive/issues/10598), ADR-0022): at 0% weekly with a reset banked it redeems exactly one already-earned reset (idempotent, serialized per pool, re-read before resume) and never buys credits or upgrades plans. Not started when the publisher stands down (e.g. an external reading source is configured). |
| `HIVE_AGENT_SESSION` | No | `contributor` | tmux session name the interactive relay drives and prints in attach/restart commands. Distinct from `HIVE_SESSION`, which is the hub identity label. |
| `HIVE_ALLOW_LOCAL_GO_TEST` | No | unset | `1` lets a human run hive's own Go test binaries from a shell that carries an agent or relay marker (`HIVE_AGENT_SESSION`, `HIVE_AGENT_ID`, `HIVE_AGENT`, `HIVE_CONTRIBUTOR_MODE=true`); without it the test binaries that run scripts or tmux and the node tests that spawn processes refuse to start there. The in-pod `go` shim honours it the same way ([#24860](https://github.com/hivecommons/hive/issues/24860)). |
| `HIVE_CONTRIBUTOR_MODE` | No | unset | Exported as `true` by the contributor entrypoints (`bin/clanker-worker-entrypoint.sh`, `bin/producer-entrypoint.sh`) to mark a process as running inside a contributor relay's container. `hivectl mcp` reads it, with the agent markers, to refuse starting there: its tools are for a person's own session, not for a relay to inspect itself ([#27152](https://github.com/hivecommons/hive/issues/27152)). |
| `HIVE_AGENT_CWD` | No | relay process working directory | Directory the relay `cd`s into before relaunching the backend CLI in tmux. Contributor entrypoints set it to the neutral launch directory so recovery does not restart the CLI inside the hive checkout. |
| `HIVE_CONTRIBUTOR_USERNAME` | No | empty string | GitHub login for this contributor, exported by the contributor entrypoint after registration. The relay uses it to attribute detected PR URLs and skips authorship checks when it is unavailable. |
| `HIVE_GH_TOKEN_CACHE` | No | `/var/run/hive-metrics/contributor-gh-token.cache` when `/var/run/hive-metrics` exists, otherwise `/tmp/hive-gh-token.cache` | Owner-only file where the relay writes the task-scoped GitHub token delivered by the hub. The separate filename avoids clobbering the hub's full-privilege installation-token cache. |
| `HIVE_HEADLESS_STATUS_FILE` | No | `/tmp/contributor-headless-status.json` | Status file written by headless contributor relay. |
| `HIVE_TASK_FILE` | No | `/tmp/contributor-task.json` | Owner-only JSON snapshot of the current assigned task, with any task-scoped GitHub token stripped. A write failure is logged and does not abort the assignment. |
| `HIVE_WORKSPACE_DIR` | No | relay process working directory | Working directory for headless one-shot CLI subprocesses. Contributor entrypoints set it to the task workspace granted to the backend CLI. The relay also substitutes this literal path for every `$HIVE_WORKSPACE_DIR` in the hub's task prompt before typing it, on both the tmux and the headless path, so the agent's non-shell file tools — which do not expand shell variables — get a real path ([#7908](https://github.com/hivecommons/hive/issues/7908)). |
| `HIVE_REPO_TOOLCHAIN_TIMEOUT_MS` | No | `180000` (3 min) | Time box, in milliseconds, on the relay's `bin/repo-toolchain.sh` run that installs a repository's declared `.hive/tools` manifest into the container venv before the task prompt is typed ([#7925](https://github.com/hivecommons/hive/issues/7925)). Expiry kills the script and never fails the task: the relay logs it and the task proceeds on the baseline image alone, exactly as it does when the script is missing or errors. See [contributor-relay.md](contributor-relay.md), "Beyond the baseline, the repository declares what it needs". |
| `HIVE_REPO_TOOLCHAIN_PIP_TIMEOUT` | No | `120` | Timeout, in **seconds** (not milliseconds — this one wraps `timeout(1)`), that `bin/repo-toolchain.sh` puts on its single `python3 -m pip install -- …` call for the manifest's `pip` lines, when the `timeout` command is available. A timed-out install is logged (the usual cause is a container without egress) and the task proceeds without the declared tools. Keep it below the overall `HIVE_REPO_TOOLCHAIN_TIMEOUT_MS` budget or the relay's kill fires first. |
| `HIVE_REPO_TOOLCHAIN_MAX_PIP` | No | `32` | Cap on the number of `pip` requirement lines honoured from a `.hive/tools` manifest. A manifest declaring more than the cap installs **nothing** — the overflow is logged and the task runs on the baseline — rather than silently installing a prefix of the list. |
| `HIVE_HEADLESS_TASK_TIMEOUT_MS` | No | `HIVE_ABSOLUTE_TASK_DEADLINE_MS` (default `14400000`) | Hard wall-clock ceiling, in milliseconds, for one headless one-shot CLI invocation. When it expires the relay kills the child and reports the task failed instead of leaving the pod hung. |
| `HIVE_RELAY_MAX_OUTPUT_BYTES` | No | `16777216` (16 MiB) | Cap on the headless relay's in-memory capture of the one-shot CLI child's combined stdout/stderr, so a chatty CLI cannot grow the buffer without bound ([#7739](https://github.com/hivecommons/hive/issues/7739)). Only the **last** N bytes are kept — the tail is what matters for the audit trail, mirroring `TMUX_TAIL_LINES` on the interactive path — and when the cap trips, the reported output is prefixed with a `[relay: captured output truncated to the last N bytes]` notice before token redaction and tail/PR-URL extraction. Must be a positive integer; anything else silently falls back to the default. This bounds what the relay **holds**, not what it **sends**: the tail that travels in a `task_complete`/`task_failed` is separately clamped to fit the hub's 64 KiB WebSocket read limit ([#7932](https://github.com/hivecommons/hive/issues/7932)), so raising this cannot produce a frame the hub refuses. |
| `HIVE_ABSOLUTE_TASK_DEADLINE_MS` | No | `14400000` (4 h) | Un-re-armable wall-clock ceiling, in milliseconds, on total elapsed time from task assignment. It bounds pathological tasks that keep producing output forever and is reported as an `environment` failure when crossed. |
| `HIVE_PANE_STALL_TIMEOUT_MS` | No | `1200000` (20 min) | Interactive relay stall window, in milliseconds: if a task is considered working but the tmux pane stays byte-identical this long, the relay starts handing the task back as an environment failure. |
| `HIVE_PANE_STALL_CONFIRM_TICKS` | No | `2` | Number of consecutive progress ticks (minimum `1`) that must confirm a pane stall before the relay gives up. Each tick rechecks for completion or new output first. |
| `HIVE_CHROME_IDLE_GRACE_TICKS` | No | `3` | Number of consecutive idle-complete progress ticks (minimum `1`) the interactive relay waits before accepting an unverdicted completion as `chrome_idle`. New output resets the count. |
| `HIVE_HUMAN_PRESENCE_IDLE_MS` | No | `300000` (5 min) | tmux client idle-age threshold, in milliseconds, used to decide whether an attached client still counts as active human presence. Active presence suppresses automatic retry/nudge actions that could type over a person. |
| `HIVE_TMUX_COMMAND_TIMEOUT_MS` | No | `15000` | Timeout, in milliseconds, for tmux commands issued while stopping, relaunching, or inspecting the live CLI. |
| `HIVE_LIVE_CLI_FIRST_INTERRUPT_DELAY_MS` | No | `1000` | Delay, in milliseconds, after the first Ctrl-C sent while quitting a live CLI for task exit/recovery. |
| `HIVE_LIVE_CLI_SECOND_INTERRUPT_DELAY_MS` | No | `2000` | Delay, in milliseconds, after the second Ctrl-C sent while quitting a live CLI for task exit/recovery. |
| `HIVE_LIVE_CLI_SHELL_WAIT_TIMEOUT_MS` | No | `5000` | Timeout, in milliseconds, for waiting until the tmux pane returns to a shell before respawning it during live-CLI recovery. |
| `HIVE_LIVE_CLI_SHELL_WAIT_POLL_MS` | No | `250` | Poll interval, in milliseconds, while waiting for the tmux pane to return to a shell. |
| `HIVE_LIVE_CLI_RESPAWN_SETTLE_MS` | No | `500` | Delay, in milliseconds, after `tmux respawn-pane -k` before the relay rechecks shell readiness. |
| `HIVE_RELAY_SHUTDOWN_FLUSH_MS` | No | `5000` (5 s) | Longest the relay waits, on SIGTERM or Ctrl-C, for a finished task's `task_complete` or `task_failed` frame to be written before it exits. It applies only when such a frame is still being written; otherwise the relay exits at once. Keep it below the container runtime's stop timeout (10 s by default for docker and podman), which SIGKILLs the relay. |
| `HIVE_CLAUDE_PROJECTS_DIR` | No | `$HOME/.claude/projects` | Claude transcript directory used for best-effort model auto-detection. The relay reads only tail bytes needed to find the latest model field. |
| `HIVE_COPILOT_SESSIONS_DIR` | No | `$HOME/.copilot/session-state` | Copilot session-state directory used for best-effort model auto-detection. The relay reads only tail bytes needed to find the latest model field. |
| `HIVE_BOB_DIR` | No | `$HOME/.bob` | Bob CLI home directory used for best-effort model auto-detection from local transcript state. |
| `HIVE_OMP_AGENT_DIR` | No | `PI_CODING_AGENT_DIR`, then `$HOME/.omp/agent` | OMP agent directory used for model/advisor auto-detection; the relay reads `config.yml` and session sidecars under this directory when present. |
| `HIVE_OMP_BACKEND_SQLITE` | No | `node:sqlite` when available | Test-only knob for `bin/omp-backend.js`: set to `sqlite3` to force the `sqlite3` CLI path for reading `agent.db`. Leave unset in production. |
| `HIVE_RELAY_TEST_TIMING` | No | disabled | Test-only timing accelerator. Set exactly `1` to shorten the relay progress-report interval from `120000` ms to `100` ms. Production runs should leave it unset. |
| `HIVE_RELAY_TEST_MODE` | No | disabled | Test-only module mode. Set exactly `1` to export relay internals, skip opening a hub connection, make sleeps no-ops, and avoid exiting on unsupported headless backends. Production runs should leave it unset. |
| `HIVE_ENTRYPOINT_HOOK_DIR` | No | `/etc/hive/entrypoint.d` | Directory of `*.sh` hooks **sourced** by the contributor entrypoint after `contributor.env`/`backends.conf` load and before backend detection and the tmux launch — the extension seam for derived contributor images ([#2393](https://github.com/hivecommons/hive/issues/2393) item 4). Hooks can export env the agent inherits and override helpers like `backend_binary()`. See "Extending the contributor image" in `contributor-relay.md`. |
| `HIVE_PRE_AGENT_HOOK` | No | none | Shell snippet `eval`'d by the contributor entrypoint immediately after the `HIVE_ENTRYPOINT_HOOK_DIR` hooks, with the same ordering and override semantics. Runs verbatim with the entrypoint's privileges — treat its value as trusted code. |
| `HIVE_CONTRIBUTOR_IMAGE` | No | `ghcr.io/hivecommons/hive-contributor:candidate` | Image used by `just contribute-hive`. On the v6 branch the default is `:candidate`, the channel v6 publishes (`:edge` belongs to v7 and lags v6 between syncs, [#23985](https://github.com/hivecommons/hive/issues/23985)); `:latest` is moved only by stable promotion (v5 stopped writing it with [#25615](https://github.com/hivecommons/hive/pull/25615)), so it lags `:candidate` by the soak period and can lack the newest v6 entrypoint features such as the krun VM console ([#13248](https://github.com/hivecommons/hive/issues/13248)). |
| `HIVE_CONTRIBUTOR_IMAGE_STATE` | No | `${XDG_STATE_HOME:-$HOME/.local/state}/hive/contributor-images` | Per-user ownership ledger for the bounded contributor-image bookkeeping ([#21924](https://github.com/hivecommons/hive/issues/21924)): one image ID per line, read and written by `bin/hive-contributor-image.sh` and by the built-in `hivectl relay launch`, which ports that helper's ledger to Go. Set it to keep the ledger (and its directory) elsewhere; when neither it, `XDG_STATE_HOME` nor `HOME` yields a path, the bookkeeping is skipped. |
| `HIVE_CONTAINER_RUNTIME` | No | autodetect `docker` or `podman` | Container runtime override for contributor helpers. `just contribute-hive` also passes the runtime it resolved into the container, so the attach hints printed from inside it name the engine that actually launched it rather than assuming `docker` ([#5145](https://github.com/hivecommons/hive/issues/5145)). |
| `HIVE_CONTAINER_MEMORY` | No | `4g` | Memory limit of each contributor container, for example `6g` or `6144m`; `none` sets no limit. For one start, `hivectl relay start --memory 6g` sets the same values and wins over this variable. On Linux, `hivectl relay start --count` divides the free memory by the limit in force for that start — the `--memory` flag when given, else this variable — to decide how many copies fit; with `none`, and on other systems, that check is skipped. |
| `HIVE_BUDGET_REFRESH_SECONDS` | No | `60` | Read by `hivectl relay launch` for a relay with a monthly spending cap running under rootless Docker ([#27199](https://github.com/hivecommons/hive/issues/27199)): how often, in seconds, the launcher re-prices the relay's staged activity rows and rewrites the staged `budget-state.json` the container's cap check reads. `0` turns the refresh off, leaving the cap check at the spend recorded before launch; a failed refresh pass keeps the last state and retries on the next tick. |
| `HIVE_BUDGET_STATE` | No | none (written by `hivectl`) | Set by `hivectl relay launch` ([#27199](https://github.com/hivecommons/hive/issues/27199)) on the one-shot write helper that refreshes the staged `budget-state.json` under rootless Docker: it carries the refreshed budget state JSON (month, cap, spend, hold) so the helper's shell never has to quote it through argv. It holds no secret — the cap already reaches the container by env — and is not meant to be set by hand. |
| `HIVE_CONTAINER_NAME` | No | `hive-contributor` | Set by `just contribute-hive` on the container it starts. The contributor entrypoint and relay read it for their attach hints; unset means the relay is running in local mode, where the hint is a plain `tmux attach`. |
| `TZ` | No | the host's zone name when `just contribute-hive` can derive it, else the image default (`UTC`) | Set by `just contribute-hive` on the container it starts ([#25504](https://github.com/hivecommons/hive/issues/25504)): the host's zone — from `TZ` in the launch environment, else where `/etc/localtime` points — is passed as `-e TZ` when it is a plain zone name, so clocks the agent CLIs print match the host's. A value that is not a plain zone name (empty, path-like, `..`, or characters outside `A-Za-z0-9_+/-`) is dropped and the container keeps `UTC`. Hosted hive containers and compose-based launches set no `TZ`. |
| `HIVE_CONTAINER_OCI_RUNTIME` | No | unset (plain container) | Opt-in OCI runtime for the contributor container started by `just contribute-hive` / `just contribute-standby`, read from the environment or `contributor.env`. The only accepted value is `krun`, which runs the container in a libkrun microVM under rootless podman; `just contribute-hive <backend> krun` is equivalent ([#13249](https://github.com/hivecommons/hive/issues/13249)). Interactive sessions (for example `omp`) are reached through the VM console with `podman attach <container>` and left with Ctrl-P Ctrl-Q, because the krun handler refuses `podman exec` ([#12202](https://github.com/hivecommons/hive/issues/12202)); unsupported combinations are refused and the launch never falls back to a plain container. Kata is not supported because it does not run under podman. See "Hardened mode" in [contributor-relay.md](contributor-relay.md) ([#12199](https://github.com/hivecommons/hive/issues/12199)). |
| `HIVE_ISOLATION_CLASS` | No | unset | Set by `just contribute-hive` inside the container in krun mode (`microvm-krun`), together with the host's kernel release as `HIVE_TEAM_KERNEL_RELEASE`. The relay declares it to the hub as the display-only capability `isolation_class`; it is not meant to be set by hand ([#12200](https://github.com/hivecommons/hive/issues/12200)). |
| `HIVE_K8S_RUNTIME_CLASS` | No | unset (no `runtimeClassName`) | Read by `just contribute-k8s` from the environment or `contributor.env`: sets `runtimeClassName` on the contributor Deployment pod. The cluster must already provide the RuntimeClass; the recipe does not create it. Use the class names your cluster installs, for example `kata-qemu` or `kata-clh` for Kata Containers, or `gvisor`. A value that is not a valid DNS-1123 subdomain (lowercase letters, digits, `-` and `.`, starting and ending alphanumeric, at most 253 characters) is refused with a non-zero exit and no YAML on stdout. Unset or empty leaves the manifest unchanged. |
| `HIVE_K8S_ISOLATION` | No | unset (manifest unchanged) | Read by `just contribute-k8s`. `hardened` adds a non-root pod with no service-account token, no capabilities, a read-only root filesystem with scratch volumes, and a default-deny NetworkPolicy. Any other value is refused. See [clanker-isolation.md](clanker-isolation.md). |
| `HIVE_K8S_EGRESS_CIDRS` | No | unset (public addresses only) | Read by `just contribute-k8s` with `HIVE_K8S_ISOLATION=hardened` and by `just contribute-k8s-brokered`: comma-separated CIDR blocks that become the only external destinations of the generated NetworkPolicy. Unset, the policy allows public addresses on the worker's ports and blocks private, node and metadata addresses. |
| `HIVE_K8S_EGRESS_FQDN_POLICY` | No | unset (address rule) | Read by `just contribute-k8s` with `HIVE_K8S_ISOLATION=hardened` and by `just contribute-k8s-brokered`: `cilium` also emits a CiliumNetworkPolicy that names the hive (every hub of a comma-separated `HIVE_HUB`; with `HIVE_HUB` unset, the default public hive), model and GitHub hosts exactly, and the standard NetworkPolicy drops its address rule. Enforced only where Cilium is the network plugin; anywhere else egress fails closed. Mutually exclusive with `HIVE_K8S_EGRESS_CIDRS`. See [clanker-isolation.md](clanker-isolation.md) ([#26332](https://github.com/hivecommons/hive/issues/26332)). |
| `HIVE_K8S_EGRESS_FQDN_HOSTS` | No | unset | Read by `just contribute-k8s` with `HIVE_K8S_EGRESS_FQDN_POLICY=cilium`: extra comma-separated host names the model endpoint may need — for a backend that picks its provider's host from its own configuration (goose, cline), the provider host. |
| `HIVE_K8S_DNS_NAMESPACE` | No | `kube-system` | Namespace of cluster DNS in the generated NetworkPolicy. |
| `HIVE_K8S_READONLY_ROOT` | No | `1` | With the isolation option, `0` leaves the root filesystem writable and keeps every other restriction. |
| `HIVE_CLANKER_BROKER_URL` | No | unset (worker holds its own credentials) | Opt-in credential broker mode for the reviewer farm worker, the scanner worker (`bin/scanner-worker.sh`), `bin/hive-pr-read.sh` and `bin/hive-review-verdict.sh`: the base URL of `bin/clanker-broker.js`. The worker then holds no hive, GitHub or model credential, refuses to start if it finds one, and reaches all three through the broker. Set by `just contribute-k8s-brokered` on the task pod. See [clanker-isolation.md](clanker-isolation.md). |
| `HIVE_BROKER_PUSH_PREFIX` | With a scanner broker | none (required for `HIVE_BROKER_ROLE=scanner`, refused for any other role) | Read by `bin/clanker-broker.js`: the branch prefix a brokered scanner owns, ending in `/` (for example `clanker/`). The broker forwards a git push only when every ref it updates is a branch under it (no tag, no deletion), and a pull-request create only when its head is such a branch in the same repository. `just contribute-k8s-brokered` sets it from the same variable (default `clanker/`) when `HIVE_BROKERED_ROLE=scanner`. See [clanker-isolation.md](clanker-isolation.md). |
| `HIVE_BROKERED_ROLE` | No | `reviewer` | Read by `just contribute-k8s-brokered`: `reviewer` emits the brokered reviewer farm worker, `scanner` the brokered scanner worker and a broker with the push / pull-request allowlist. Each role has its own object names, so both can run in one namespace. |
| `HIVE_CLANKER_PUSH_PREFIX` | No | unset | Brokered scanner worker only: the broker's push prefix, told to the agent so it names its branch to match. Not enforcement: the broker holds its own `HIVE_BROKER_PUSH_PREFIX`. |
| `HIVE_BROKER_REPOS` | With the broker | none | Read by `bin/clanker-broker.js`: comma-separated `owner/name` or `owner/*` entries the brokered worker may read on GitHub and name in hive calls. Empty closes the GitHub and git routes. The other broker settings (`HIVE_BROKER_ROLE`, `HIVE_BROKER_HIVE_URL`, `HIVE_BROKER_MODEL_URL`, `HIVE_BROKER_MODEL_AUTH`, the three `HIVE_BROKER_*_FILE` credential paths, the listen address) and the generator's `HIVE_BROKERED_*` settings are listed in [clanker-isolation.md](clanker-isolation.md). |
| `HIVE_CLANKER_WORKER_KIND` | No | `lane` | Read by `bin/clanker-worker-k8s.sh` (`just clanker-worker-k8s`): `lane` emits the `clanker-<role>` worker Deployment for the role, `producer` the one-shot producer turn (`bin/producer-entrypoint.sh`) as a CronJob with the role's prompt ConfigMap. Any other value is refused. See [clanker-deploy-and-scale.md](clanker-deploy-and-scale.md). |
| `HIVE_CLANKER_WORKER_REPLICAS` | No | `1` | Read by `bin/clanker-worker-k8s.sh`: replica count of the lane Deployment. A worker holds one work item at a time, so this is the fleet size, bounded by the grant's `max_runners`; it must be a number written without leading zeros (`010` is refused, not read as 10) and is capped at `100`. The autoscaler can own the count of what the generator emits (it is then the ONE scaler: do not also point a KEDA `ScaledObject` or an HPA at these Deployments). |
| `HIVE_CLANKER_WORKER_SCHEDULE` | No | `*/10 * * * *` (every 10 minutes) | Read by `bin/clanker-worker-k8s.sh`: the producer CronJob schedule — a polling tick only, since the governor's cadence decides how often a turn really runs. Five cron fields (minutes hours day-of-month month day-of-week); the controller takes no macros and no time zone. |
| `HIVE_CLANKER_WORKER_IMAGE` | No | `ghcr.io/hivecommons/hive-contributor:v6-latest` | Read by `bin/clanker-worker-k8s.sh`: the worker image. It must ship the entry points the manifest names (`clanker-worker-entrypoint.sh`, which every emitted lane/farm pod runs in front of its worker loop, plus `reviewer-farm.sh`, `scanner-worker.sh`, `producer-entrypoint.sh`, `bin/lib/` and the policies) — the contributor image does. |
| `HIVE_CLANKER_WORKER_SECRET` | No | `clanker-secrets` | Read by `bin/clanker-worker-k8s.sh`: the lane Secret name, with keys `scanner-token` and `reviewer-token` (the GitHub token of the login the workers run as; both keys may hold the same value). Each pod projects only its own role's key. Checked as a DNS-1123 name. |
| `HIVE_CLANKER_PRODUCER_SECRET` | No | `clanker-producer-secrets` | Read by `bin/clanker-worker-k8s.sh`: the producer Secret name, with keys `reviewer-token`, `contributor.env` and `litellm.env` — the files `bin/producer-entrypoint.sh` copies from its secrets dir. Checked as a DNS-1123 name. |
| `HIVE_CLANKER_PRODUCER_REPOS` | With `HIVE_CLANKER_WORKER_KIND=producer` | none | Read by `bin/clanker-worker-k8s.sh`: comma-separated `owner/name` repositories, one the focus of each producer run, written into the CronJob as the producer entry point's own `HIVE_PRODUCER_REPOS`. Required for a producer and ignored for a lane worker. |
| `HIVE_KRUN_KVM_DEVICE` | No | `/dev/kvm` | Test-only knob: the device path the krun-mode preflight opens read-write instead of `/dev/kvm`, so the stubbed recipe test can exercise that check. Leave unset in production. |
| `HIVE_SKIP_VERSION_CHECK` | No | `false` | Skips `just` version freshness check when set to `true`. |
| `HIVE_SKIP_PULL` | No | `false` | Skips contributor image pull when set to `true`. |
| `HIVE_JUSTFILE` | No | none (the `Justfile` `just` finds from the working directory) | Set by `just contribute-tui` to the path of the `Justfile` it ran from. The TUI Hives overlay runs relay start and stop (`just contribute-hive-instance`, `just contribute-stop`) against that file and its directory, so relay launch works wherever the TUI was opened. `hivectl relay start` reads it too, to find the Justfile its supervisor launches the relay from, and passes it on to `hivectl relay supervise`. When it is unset and no `Justfile` resolves above the working directory, the supervisor launches the relay with hivectl's built-in checkout-free launcher instead ([#24866](https://github.com/hivecommons/hive/issues/24866)); an explicitly set but unusable value is an error. |
| `HIVECTL_RELAY_LAUNCHER` | No | unset (resolve a `Justfile`, else the built-in launcher) | Set to `builtin` by `hivectl relay start` when it resolved no Justfile, so the detached `hivectl relay supervise` runs the built-in checkout-free launcher (`hivectl relay launch`) instead of `just contribute-hive-instance`, whatever directory the supervisor finds itself in ([#24866](https://github.com/hivecommons/hive/issues/24866)). |
| `HIVE_LOCAL_MODEL_KEY` | Required for a Linux `--model-server` on loopback | none (set by the launcher from the variable `--model-server-key-env` names) | API key of a local model server, which the relay container and the Linux loopback gateway forwarder (`bin/lib/local-model-forwarder.js`, started by `just contribute-hive-instance` or the built-in `hivectl relay launch` in `src/pkg/hivectl/relay_model_forwarder.go`) receive by name only (`-e HIVE_LOCAL_MODEL_KEY`), never in argv. The forwarder accepts a connection only when its request carries this key as `Authorization: Bearer <key>` or `x-api-key: <key>`, and refuses to start without it (fail closed). Do not set it by hand; see [contributor-relay.md](contributor-relay.md). |
| `HIVE_RELAY_QUOTA_RESERVE_PCT` | No | unset (the relay's saved reserve) | Set by `hivectl relay start --quota-reserve N` for its supervisor. The launcher (`just contribute-hive-instance`, or the built-in `hivectl relay launch`) then writes `HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT=N` into this run's instance `contributor.env`, so the reserve applies to that run only. A value that is not a whole percentage from 0 to 100 stops the launch. |
| `HIVE_KEEP_CONTAINER` | No | remove failed contributor container | Keeps failed contributor containers for debugging when set to `true`. |
| `HIVE_OMP_CREDENTIAL_SYNC_SECONDS` | No | `300` | How often `just contribute-hive omp` (container mode) copies an OAuth credential the container's omp refreshed back into the host's `~/.omp/agent/agent.db` while the container runs; the same copy-back always runs once more when the container exits. An OAuth refresh token is single-use, so without this the host's copy is revoked by the container's first refresh ([#7922](https://github.com/hivecommons/hive/issues/7922)). Set `0` to sync only at exit. |
| `HIVE_AGY_PERSIST_AUTH` | No | unset (off) | Set to `1`, `true`, `yes` or `on` to persist an `agy` sign-in across bounded container runs in a container-only store at `${XDG_DATA_HOME:-~/.local/share}/hive/agy-auth` (outside `~/.config/hive`, which is mounted into the container), or at `.../hive/instances/<name>/agy-auth` when `HIVE_CONTRIBUTOR_INSTANCE` names the instance ([#23818](https://github.com/hivecommons/hive/issues/23818)). The store is only ever written from a credential an interactive login minted inside the container (`.gemini/antigravity-cli/antigravity-oauth-token`); the host's `~/.gemini` is never read or written. The save runs once, when the container exits cleanly (exit code 0), never on a timer while it is live and never after a failed run, and records a host-clock install time so a stale concurrent run cannot roll it back. Under the Justfile launcher this requires `node` on the host; the built-in `hivectl relay launch` runs the staging helper from the contributor image instead ([#24866](https://github.com/hivecommons/hive/issues/24866)). Under rootless Docker the staged file is handed back to the host user before the save; a runtime whose user-namespace remapping leaves it unreadable falls back to signed out with a warning. Off means every contained run starts signed out. |
| `HIVE_PROJECT_CONFIG` | No | `/etc/hive/hive-project.yaml` | Path read by `bin/hive-config.sh` for deterministic pipeline/project metadata. |
| `HIVE_PROJECT_YAML` | No | `/etc/hive/hive-project.yaml`, then first example found | Path read directly by pipeline stages, and by the `hive` binary for the one project-file key it consumes, `classification.review_bots` (see [review-bot-threads.md](review-bot-threads.md)). |
| `HIVE_RUNTIME_CONFIG` | No | `/etc/hive/hive-runtime.yaml` | Runtime overlay read by `bin/hive-config.sh`. |
| `HIVE_REPO_DIR` | No | `/tmp/hive` | Hive checkout path used by top-level deployment scripts. Must not be empty or `/`. |
| `HIVE_BIN` | No | `/usr/local/bin` | Directory containing helper binaries such as `gh-app-token.sh`. |
| `HIVE_REPOS` | Required by v1/top-level supervisor scripts if project config is absent | none | Space-separated repos for legacy/top-level script workflows. |
| `HIVE_BACKENDS` | No | `copilot` in bootstrap example | Backend list for legacy/top-level script setup. |
| `HIVE_MODEL_SERVICES` | No | none | Optional local model stack selector in legacy bootstrap scripts. |
| `HIVE_AUTO_INSTALL` | No | script default | Controls CLI auto-install in legacy bootstrap scripts. |
| `AGENT_SESSION_NAME` | No | `hive` in `config/agent.env.example` | tmux session name for legacy/top-level supervised agent scripts. |
| `AGENT_LOOP_PROMPT` | No | example executor prompt | Prompt sent by legacy/top-level supervisor scripts. |
| `AGENT_READY_MARKER` | No | configured in `agent.env` | TUI marker used by legacy/top-level supervisor readiness checks. |
| `AGENT_AUTO_APPROVE_PHRASE` | No | none | Legacy/top-level supervisor phrase used to auto-dismiss a known prompt. |
| `AGENT_LOG_FILE` | No | configured in `agent.env` | Legacy/top-level heartbeat/healthcheck log path. |
| `NTFY_TOPIC` | No | `hive` in `bin/kick-agents.sh`; blank disables `bin/notify.sh` | ntfy topic for top-level script notifications. |
| `NTFY_SERVER` | No | `https://ntfy.sh` | ntfy server for top-level script notifications. |
| `SLACK_WEBHOOK` | No | none | Slack incoming webhook for top-level script notifications. |
| `DISCORD_WEBHOOK` | No | none | Discord webhook for top-level script notifications. |

| `HIVE_CONTRIBUTOR_CONFIG_DIR` | No | `$HOME/.config/hive` | Isolated instance directory for relay management commands (`hivectl` profiles). Deliberately does not honour `XDG_CONFIG_HOME`. |
| `HIVE_RELAY_ACTIVITY_FILE` | No | `<profile dir>/relay-activity.jsonl` | Where the relay records terminal task attempts, so `hivectl` can report activity without the live process. |

## Issue triage

| Variable | Required | Default | Purpose |
|---|---|---|---|
| `HIVE_QUESTION_AUTOCLOSE` | No | unset (config `governor.question_autoclose.enabled`, default `false`) | Turns question auto-close on or off, overriding the config value when set to a boolean (`true`/`false`/`1`/`0`). See [labels-and-control-signals.md](labels-and-control-signals/glossary-and-operations.md#question-auto-close) ([#9584](https://github.com/hivecommons/hive/issues/9584)). |
| `HIVE_QUESTION_AUTOCLOSE_HOURS` | No | `4` (config `governor.question_autoclose.hours`) | Hours an answered question stays open for the author to react 👎 before Hive closes it as completed. Non-positive or non-numeric values are ignored. |

## Credly badge integration (proposed — not implemented)

> **No code reads these variables.** The Credly integration is a design
> ([Credly badges](credly-badges.md)); Hive ships only the contributor-card
> placeholder and the milestone mapping. There are no live Credly API calls,
> credentials, or badge issuance. Setting these today has **no effect**.

They are listed here so the central reference does not appear to contradict
`credly-badges.md`, and so the names are reserved. Treat the table as a design
record until the feature ships — at which point these rows move into the
sections above and gain real defaults.

| Variable | Required | Default | Purpose |
|---|---:|---|---|
| `HIVE_CREDLY_ORG_ID` | n/a — proposed | none | Credly issuing organization id. |
| `HIVE_CREDLY_API_TOKEN` | n/a — proposed | none | Credly Issuer API token. A live issuing credential when the feature ships: supply it by environment or secret reference only, never in `hive.yaml` and never committed. Until then, unset leaves the card in placeholder mode. |
| `HIVE_CREDLY_TEMPLATES` | n/a — proposed | none | JSON map of milestone id → Credly badge template id. |

## Keeping this reference current

The code is authoritative and this table is hand-maintained, so it drifts unless
PRs update it. **If your change adds, renames, or removes an environment
variable lookup, update this file in the same PR.**

A CI guard (`TestEnvVarsDocDocumentsOnlyRealVariables`, in
`src/pkg/config/env_vars_doc_parity_test.go`) enforces **one** direction of
this: every variable given a table row here must actually appear in the
implementation, so the reference cannot document something nothing reads. It is
one-directional on purpose — env var names reach `os.Getenv` through package
constants, config-resolved struct fields, injected `getenv` parameters, and
local wrapper helpers, so no static check can enumerate the full set of
variables the code reads.

A second guard (`TestEnvVarsDocDocumentsEveryLiteralLookup`, in the same file)
enforces the converse for the lookups it can see without guessing: a `HIVE_*`
name passed as a string literal to `os.Getenv` or `os.LookupEnv`, or bound to a
literal by a constant whose identifier contains `Env`, in non-test Go under
`src/`. **Adding such a lookup without adding a row here fails CI**, and the
error names the variable and the file that reads it; the fix is one table row.
Variables that already lacked a row when the guard landed are grandfathered in
`envVarsUndocumentedBaseline`
(`src/pkg/config/env_vars_doc_undocumented_baseline_test.go`), each with a
justification. That list only shrinks: the guard fails when a listed variable
gains a row or stops being read, so add the row and delete the entry in the same
PR, and never add a new lookup to it.

Lookups reached through indirection (struct fields, injected `getenv`
parameters, wrapper helpers) are not checked by either guard. Keeping this file
complete for those remains a human responsibility, which is what the rest of
this section is for.

What counts as a change that needs an entry:

- A new `os.Getenv` or `os.LookupEnv` call in `src/` — most live in
  `src/pkg/hub`, `src/pkg/dashboard`, `src/pkg/agent`, and `src/pkg/config`.
- A new variable referenced from a deployment manifest under `src/deploy/`, or
  from a top-level helper script in `bin/`.
- A change to an existing variable's default, or to whether it is required.

What each column means:

| Column | What to write |
|---|---|
| Variable | The exact name, in backticks. |
| Required | `No` for anything with a working default. Spell out the condition when it is conditional (see `HIVE_GITHUB_TOKEN`). |
| Default | The literal fallback value, or `none`. If the fallback is a lookup chain, describe the order — precedence is the part operators get wrong. |
| Purpose | What it controls and which component reads it. Link to a deeper section when the variable has real setup steps. |

Add the row to the section matching the component that reads the variable, and
run the searches below to confirm nothing else was missed.

One exception to "the code is authoritative": a **proposed** variable that no
code reads yet may be listed, but only in a section explicitly marked as such
(see [Credly badge integration](#credly-badge-integration-proposed--not-implemented)).
The marking is the whole point — an operator must never set a variable from this
file and have it silently do nothing. When the feature ships, move those rows
into the section for the component that reads them.

## Verification commands

The table above was cross-checked with these mechanical searches from the repository root:

```sh
rg 'os\.(Getenv|LookupEnv)\(' src --glob '*.go'
rg '\bHIVE_[A-Z0-9_]+\b|\bBD_DIR\b|\bGH_APP_KEY_FILE\b|\bAGENT_BACKEND\b' src bin config Justfile
rg '\b(ANTHROPIC|COPILOT|GOOSE|BOBSHELL|OCI|KUBERNETES|POD|NAMESPACE|DASHBOARD|PROXY|SLACK|DISCORD|NTFY)_[A-Z0-9_]+\b' src bin config Justfile
rg 'HIVE_[A-Z0-9_]+|BD_DIR|GH_APP_KEY_FILE|AGENT_BACKEND' src/deploy
```
