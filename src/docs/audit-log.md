# Audit log format (`/data/audit.jsonl`)

The audit log is the accountability record for actions a hive takes: who did
what, when, and to which agent. Several docs reference it — the
[watchdog](agent-watchdog.md) records observed restarts here, [hooks](hooks.md)
record firing failures here, and the
[security self-assessment](security-self-assessment.md) names it as the
attribution substrate — but until now none of them defined its shape.

This page defines it, so a consumer can parse the file without reading Go.

A related but distinct record (which agent used a GitHub credential, and with
what `gh` command) lives in the
[token-access audit log](token-access-log.md), not here.

## Format

### Historical PR observations and dispatch

The closed-PR settle scan still lists current claims and records claim/churn
history synchronously. A listing failure remains non-authoritative; deferred
accounting never means a claim is clear. Only historical merge actor lookup,
terminal audit/timeline observations, and terminal review reads run in the
client's single lifecycle-bound accounting worker.

The worker coalesces pending work by repository/PR and attempts at most eight
observations per batch, with a ten-second cancellable API budget and a
ten-second wake cadence. Failed work retains exponential retry backoff rather
than being silently discarded. These are accounting bounds, not a promise
that an uninterruptible filesystem sink finishes within ten seconds. A slow
sink occupies the accounting worker, not the claim evaluation call stack.
The `historical PR enrichment batch` log reports processed, failed, deferred,
duration, budget, and limit.

Pending accounting is in memory; after a restart or client credential rebuild
the existing 72-hour terminal settle scan replays recent observations.
This does not extend that historical
recovery window or make the accounting queue an ownership authority.
The replay still runs every sink for every replayed PR, exactly as before;
only its GitHub reads are saved. The worker records what each PR's
enrichment read (the merger and the reviews) in
`/data/pr-terminal-enrichment.json`, keyed by repository and PR, with the
terminal state, its time, the PR's `updated_at` and a fingerprint of the rest
of the listing. When a read would go to GitHub because the in-memory caches
are cold, as they are after a restart, and the PR's listing still matches its
entry, the entry answers instead. Within a running process the in-memory
caches answer, as before. Only successful reads are recorded, so an unknown
merger or a failed review listing is read again. A PR reopened and closed
again, updated since (a review after the merge) or listed differently is read
again too. The `historical PR enrichment batch` log line counts the answers
as `from_record`. Entries older than the settle window are pruned, and an
unchanged record is not rewritten. A missing, unreadable, oversized or
other-version file means every replayed PR is read from GitHub, as before.
The budget pause still covers the whole batch, because the sinks can make
calls of their own.
Timeline first sightings and corrected precious metadata still wait for atomic
persistence. Identical replay does not increment counts or rewrite the file;
dirty state after a failed save is retried. Atomic writers are serialized, but
disk I/O no longer holds the journey reader mutex, and an older snapshot cannot
acknowledge a concurrent unsaved update. New precious writers may still wait
for an earlier disk writer, preserving their durability rather than reporting
false completion.

One JSON object per line (JSONL), append-only. Written by
`pkg/dashboard/audit.go`.

```json
{"ts":"2026-08-27T14:31:02Z","user":"clubanderson","action":"config_governor_save","detail":"level=4","agent":""}
```

## Fields

| JSON key | Go field | Always present | Meaning |
| --- | --- | :---: | --- |
| `ts` | `Timestamp` | yes | RFC 3339 UTC timestamp of the action. |
| `user` | `User` | yes | Who performed it. May be a pseudo-user — see below. |
| `action` | `Action` | yes | The action name, e.g. `config_governor_save`, `pr_merged`, `hook_failed`. |
| `detail` | `Detail` | no (`omitempty`) | Free-form `k=v` pairs joined by `, `. See the parsing note. |
| `agent` | `Agent` | no (`omitempty`) | The agent the action concerns, when it concerns one. |
| `repo` | `Repo` | no (`omitempty`) | Repository a hive-mediated GitHub write went to. Set on write entries since [#9587](https://github.com/hivecommons/hive/issues/9587); see [GitHub write surface](github-write-surface.md). |
| `target` | `Target` | no (`omitempty`) | Issue or PR number that write went to, when it has one. |
| `seq` | `Seq` | on chained rows | Position in the hash chain: 1 for the chain's first row, then +1 per row. See [Hash chain](#hash-chain). |
| `prev_hash` | `PrevHash` | on chained rows after the first | `row_hash` of the row before. |
| `row_hash` | `RowHash` | on chained rows | Hex SHA-256 over this row's RFC 8785 canonical JSON with `row_hash` removed. |
| `user_name` | `UserName` | **API responses only** (`omitempty`) | Display name for an opaque OIDC actor key. Stamped at serve time by `GET /api/audit` — **never written to the file or the ring**. See below. |
| `sensitive` | `Sensitive` | **API responses only** (`omitempty`) | `true` when the entry's action is in the dashboard sensitive-action vocabulary used by the collapsed Audit Log risk count. Stamped at serve time by `GET /api/audit` — **never written to the file or the ring**. |

Optional fields are omitted entirely rather than emitted empty, so **a consumer
must treat a missing `detail`, `agent`, `repo`, `target`, `user_name`, or `sensitive` as
absent, not as an empty string**.

### `user_name` exists only on the API surface

When `user` is an opaque OIDC identity key, `handleAuditLog` attaches the
hub-delivered display name as `user_name` on the copies it serves. The on-disk
`audit.jsonl` and the in-memory ring keep only the raw key, so history survives
display-name changes. Consequences:

- A parser of the **file** will never see `user_name`; a consumer of the
  **API** may. Do not treat its absence in the file as data loss.
- `user_name` is cosmetic. Correlate entries by `user` (the stable key), never
  by `user_name`.

## Hash chain

Since [#19439](https://github.com/hivecommons/hive/issues/19439) every row
written to the file is chained to the one before it, so anyone with write
access to `/data` can no longer edit, drop, insert or reorder rows without
leaving a trace. The format is implemented in `pkg/auditchain`:

- `row_hash` is the lowercase hex SHA-256 of the row's
  [RFC 8785](https://www.rfc-editor.org/rfc/rfc8785) (JCS) canonical JSON,
  computed over the parsed row with `row_hash` removed. It covers every field,
  `seq` and `prev_hash` included. Because it is computed over the parsed
  object, field order and JSON escaping in the file do not matter.
- `prev_hash` is the previous row's `row_hash`; `seq` is the previous row's
  `seq` + 1. The chain runs across lumberjack rotation: the first row of the
  current file links to the last row of the newest backup.
- The first boot that finds no chained row on disk (the upgrade that adds the
  chain, or a fresh volume) writes an `audit_chain_genesis` row (`user`
  `system`, `seq` 1, no `prev_hash`). Older rows stay as they are and are
  reported as legacy rows, outside the chain. A later boot resumes from the
  newest chained row and writes no new genesis row.
- A hive with no `/data` volume keeps only the in-memory ring and writes no
  chain fields.

The same three fields appear on rows served by `GET /api/audit`.

### Verifying

```sh
hive audit-verify [--json] [path]   # path defaults to /data/audit.jsonl
```

It reads the file and its rotated backups oldest first and reports edited rows
(`row_hash` mismatch), removed, inserted or reordered rows (`prev_hash` or
`seq` does not follow), unchained rows inside the chain, a chain that starts
again from scratch, and malformed lines. Exit status: 0 intact, 1 problems
found, 2 the log could not be read. When retention has deleted the oldest
backup, the oldest remaining row links to a hash that is no longer on disk;
the verifier reports it as the `anchor` and takes it on trust.

### What the hub holds

A chain on its own cannot show that its newest rows were cut off, or that
someone rewrote the whole file with a fresh chain. So each heartbeat carries
`audit_chain_seq` and `audit_chain_head` (the newest row's `seq` and
`row_hash`), and the hub keeps them on the hive's registry entry
(`auditChainSeq`, `auditChainHead`). When a heartbeat reports a lower `seq`
than the hub holds, or the same `seq` with a different hash, the hub records
an `audit_chain_regressed` event on the hive's timeline. A replaced `/data`
volume shows up the same way, which is right: the history the hub saw is gone.
To check a spoke against the hub, compare `hive audit-verify`'s head with the
registry entry: the spoke's head must be at or after the hub's `seq`, and
equal to it when no row has been written since the last beat.

The [token-access audit log](token-access-log.md#hash-chain) uses the same
chain (`hive audit-verify --token-access`), without a hub copy of its head.
Not yet chained: the approvals journal.

## Parsing `detail`

`detail` is a flat string of `key=value` pairs joined by `, ` — not a nested
object. It is built by `InvocationMeta.AuditDetail` from a generic pair list, so
**the keys present vary by action** and there is no typed accessor.

```
repo=hivecommons/hive, number=4911, agent=guide, backend=copilot
```

Consequences worth knowing before you build on it:

- **Prefer the typed `repo` field.** Entries for hive-mediated GitHub writes
  carry `repo` (and `target`) as first-class fields since #9587, and keep the
  `repo=` pair in `detail` too. Entries written before that, and entries from
  audit sites that are not GitHub writes, have the pair only, so fall back to
  parsing `detail` when the field is absent.
- **Do not assume a key exists.** Match on the key you need and skip lines that
  lack it, rather than positionally.
- **Values are not escaped.** A value containing `, ` or `=` will parse
  ambiguously. In practice values are repo names, numbers, and enum-like
  strings, but a parser should be defensive.

### Merge-settings saves (`config_auto_merge`)

Every save of the merge settings (`PATCH`/`PUT /api/config/auto-merge`, which
the admin MCP's merge-settings writes also go through) writes one
`config_auto_merge` entry with `section=auto_merge`. When the save changed a
merge-policy field, the detail also names it:

```
section=auto_merge, human_merge_paths=acme/api; acme/docs, required_checks=*
```

- `human_merge_paths=` and `human_merge_pin_only=` list the `owner/repo` keys
  whose entry was added, changed or removed, separated by `; `.
- `required_checks=*` means the hive-wide `auto_merge.required_checks` list
  changed.
- `train_pull_request=` lists the `auto_merge.train_pull_request` keys whose
  value changed, for example `enabled; bases`.
- `ci_rerun=` lists the `auto_merge.ci_rerun` keys whose value in effect
  changed, for example `enabled; max_per_head`.

The values themselves are not logged, only which ones changed. A save that
leaves every policy field as it was keeps the plain `section=auto_merge`
detail. The scheduler reads these keys to show agents who last changed each
repo's merge policy and when (the kick's `MERGE POLICY` section; see
[hive-merge.md](hive-merge.md)). Saves written before these keys existed, and
hand edits to `hive.yaml`, have no per-field record.
## Tunnel egress rows

Every uninspected egress connection the proxy opens writes one row with action
`proxy_tunnel_egress` (hivecommons/hive#21080): a CONNECT it tunnelled (rather
than TLS-intercepted) and a plain-HTTP request it forwarded. Inspected GitHub
traffic does not produce these rows; its requests are audited through the
actions above.

The row is **observation only**. It never refuses, delays or changes a
connection, and a failed or slow audit write is logged locally and otherwise
ignored. There is no configuration to enable or disable it.

`detail` carries the metadata, in this key order:

```
outcome=allowed, bytes_down=54, bytes_up=21, end=2026-12-02T10:00:01.123Z, host=example.com, kind=connect, port=443, resolved_ip=93.184.216.34, start=2026-12-02T10:00:00.456Z
```

- `kind` is `connect` or `plain_http`, or `transparent_tls` for a redirected
  `:443` passthrough the opt-in operator egress policy refused.
- `outcome` is `allowed` or `refused`; a refused row records the destination
  the agent asked for even though nothing was sent.
- `policy` appears only on a row the opt-in operator egress policy
  (`network.tunnel_egress`, hivecommons/hive#21081) refused: `denylist` when a
  `deny` pattern matched, `not_allowlisted` when an `allow` list did not match.
  It sorts between `kind` and `port`. A hive without that policy never writes
  it, and the destination guard's own refusals do not carry it. See
  [security-model.md](security-model.md).
- `host` and `port` are what the agent named; `resolved_ip` is the address the
  proxy actually dialled, which differs when a name resolved.
- `bytes_up` and `bytes_down` are payload bytes counted as they streamed past,
  never buffered: client-to-upstream and upstream-to-client respectively.
- `start` and `end` are RFC 3339 UTC timestamps; the row's own `ts` is `start`.

No URL path or query string, header, body or credential is recorded. `agent`
is the identified caller, or empty when the caller could not be attributed.

## Pseudo-users

`user` is not always a person. The values `""`, `system`, `local`, and `unknown`
are pseudo-users written by automated paths. They are recorded in the file like
any other entry — the distinction only affects the dashboard's "last action by
user" display, which skips them.

Do not treat a pseudo-user entry as less authoritative; a `system` entry is
still a real recorded action.

One `system` writer worth knowing by name: CLI model discovery (#7384). When a
backend's live model probe fails — or degrades to a catalog that is not the
one the CLI uses — the dashboard writes `model_discovery_failed` with
`backend=…, platform=<os/arch>, fallback=…, degraded=…, served=…, error=<the
probe's own message>` — plus `state=credential_missing, recovery=<operator
action>` when the failure is copilot's runtime `Not authenticated` refusal
(#12947), naming the dashboard Copilot Login that clears it — and
`model_discovery_recovered` (with `previous=` the failure it recovered from)
once a clean probe answers again. Entries are written on transitions only,
never per 30 s probe, and the ordinary not-configured fallbacks (no credential
found, no helper installed) are not failures and write nothing. The `Not
authenticated` case is different: the helper ran and refused, so it does write
a `model_discovery_failed` entry (with `state=`/`recovery=`) even though no
fleet self-report is filed for it (see `fleet-report.md`). Before this
existed, a spoke served a wrong catalog for two days and the only record was a
server log line.

A restart is not a discovery failure. Until the first probe after boot
answers, `GET /api/config/backends` serves the last catalog the hive
discovered within the last 24 hours (or the static list when it has none)
with `refreshing: true` and no `discovery` block. The model picker labels it
`(cached CLI catalog, 12m ago, refreshing)` or `(refreshing)` and asks again
over the next minute, so the label clears without a page reload. Nothing is
audited or self-reported for that state. Only a probe that actually fails
writes `model_discovery_failed`, and only then does the picker say
`refresh failing`.

## Contributor relay rows

The hub records the [contributor relay](contributor-relay.md)'s lifecycle in
this same file (hivecommons/hive#13441); there is no separate file, store or
endpoint. The rows are written from frames the hub already receives, so an
unmodified relay needs no change. Unlike the rows above, the principal is the
**contributor**, not a dashboard user: `user` is the contributor's GitHub login
(within the pseudo-user contract above — a consumer that expects an OIDC actor
key must accept a login here), `agent` is the contributor session identity
(`<contributor id>` or `<contributor id>#<session>`), and task rows carry the
task's `repo` and issue/PR `target`.

| Action | Written when | `detail` keys |
| --- | --- | --- |
| `relay_connected` | The socket authenticated (`auth_ok` sent) | `backend`, `model`, `tier`, `relay_version` |
| `relay_rejected` | A recognised contributor was refused at auth | `reason` (`revoked`, `model_not_accepted`, `model_not_reported`, `effort_below_floor`, `role_claim_rejected`). Model and effort refusals also carry `model`, `backend`, `session`, `effort` (effort refusals only), and `count` with `window_seconds`: repeats from one contributor, session, model and backend are folded into one row per minute |
| `relay_disconnected` | The socket closed | `reason` (`client`, `heartbeat_timeout`, `server_shutdown`, `revoked`), `uptime_s`, `tasks` |
| `relay_task_assigned` | A `task_assign` frame was sent | `task`, `generation`, `kind`, `mcp` |
| `relay_task_accepted` | The relay's first `task_accepted` for the task it holds | `task` |
| `relay_task_declined` | The relay declined an offered task in its preflight | `task`, `reason` |
| `relay_token_minted` | An installation token was issued **or re-minted** for a task and sent to the relay (assignment, mid-task refresh, resume, lent push key) | `task`, `expires_at`, `installation`, `scopes`, `token_repo_scope` (the `hub.contribute_token_repo_scope` mode the mint ran under — the assignment-time pin, so a refresh after a config flip still records the scope actually minted; `task` for a lent rework push key, which is never widened), `token_repo_count` (how many repositories the scope mode resolved for the mint — exactly what a GitHub token covers; under `all_managed` the resolved set is the managed set intersected with the relay's acknowledged repository scope, plus the task's own repository; a Forgejo mint stays per-repository, so under `task_and_fix_repo` the count can exceed the credential's reach) |
| `relay_mcp_lease_issued` / `relay_mcp_lease_revoked` | Reserved for the task-MCP lease lifecycle; nothing writes these today. The hub does issue a task-MCP lease: with `task_mcp.remote_enabled` on and a public address (`dashboard.public_url`, or `hub.dashboard_url` on a hub), `task_assign` carries an `mcp` block with a lease token, and the token is revoked with the task lease. Neither step writes an audit row yet | `task`, `expires_at` |
| `relay_task_completed` | `task_complete` was accepted for the held task | `task`, `pr_url` (only a PR the hub verified), `verdict`, `duration_s`, `model` as the relay reported it |
| `relay_fix_task_finished` | A `task_complete` settled a `fix-pr` task (proactive or `ready`-selected) and freed its fix slot. It records a finished fix attempt only: it is not proof that CI passed or the PR merged, and it books no reward or success count | `task`, `kind` (`fix-pr`), `prs` (space-separated `owner/repo#n`), `backend`, `model`, `duration_s` |
| `relay_task_failed` | `task_failed` was accepted for the held task | `task`, `class` (the normalised failure kind: `environment`, `task` or `unspecified`), `duration_s` |
| `relay_task_revoked` | The hub took a task back: operator requeue or yank, or a resume refused by the admission gate | `task`, `reason` |
| `relay_task_abandoned` | The task ended with no terminal frame: lease expired, or the socket dropped and the task was not re-adopted within the disconnect grace | `task`, `last_progress_at` (lease expiry only) |
| `relay_task_attested` | The terminal frame carried the contributor's **opt-in** audit attestation (`hivectl hives set <name> --share-audit`; the relay-side flag lands with the v6 follow-up to [#13458](https://github.com/hivecommons/hive/issues/13458) — until then no relay sends `audit_share` and the hub is simply ready for it); never written without that consent | `task`, `level` (shared level, after clamping), `capture_level`, `local_ref` (the contributor's local record key), `rows` (rows accepted), `commands` (command rows stored), `stored` (`<login>/<task>.jsonl` under `/data/contrib-audit/`, only at `commands`+), `dropped` (rows above the shared level or malformed), `clamped` (share exceeded capture) |

Things to know when you query them:

- **Never a token.** `relay_token_minted` records when the credential was sent,
  how long it lives and the installation it came from — `installation` is the
  join key to GitHub's installation-token audit — but never the token itself.
  Together with the task's terminal row it bounds the window in which a given
  contributor could have written to GitHub.
- **Sensitive.** `relay_token_minted` and `relay_task_revoked` are in the
  sensitive-action vocabulary, so they count toward `sensitive_24h` and carry
  `sensitive: true`. `relay_connected` is not: it fires on every reconnect.
- **Not audited.** `task_progress`, heartbeat and `ping`/`pong` frames are
  telemetry, not actions; they would evict operator actions from the 500-entry
  ring. A connection that never identifies a contributor (missing or invalid
  registration token) writes no row either.
- **No remote address.** `relay_connected` omits the peer address; the reverse
  proxy's access log has it.
- **Volume.** Expect roughly 6–10 rows per contributor task, plus one
  `relay_token_minted` per mid-task refresh on tasks that run past the token
  refresh period.
- **Shared command rows live outside this file.** When a contributor shares
  at `commands` or `reasoning`, the hub writes one `relay_task_attested` row
  here. The command rows themselves go to
  `/data/contrib-audit/<login>/<task>.jsonl` (file 0600, directory 0700; login
  and task id lowercased, with anything outside `[a-z0-9._-]` replaced), so a
  chatty task cannot evict operator actions from the 500-entry ring.
  `reason`/`reason_source` are kept only at `reasoning`. Each file is bounded by
  the relay's 64 KiB frame limit, and a repeated attestation for the same task
  replaces it. Retention uses this log's max-age knob (90 days, see below):
  older per-task files are pruned when the next attestation is stored, at most
  once an hour.

## Hub self-service registration lines

The hub does not write `audit.jsonl`; its accountability record is the
`audit: <action>` lines in the hub server log (the same place `access
granted`, `hub admin granted` and `registry entry removed` land). The
self-service registration API ([#18060](https://github.com/hivecommons/hive/issues/18060),
`pkg/hub/selfservice_api.go`) writes one line per decision. `user` is the hub
login of the caller; `hive` is the `byo-` ID the request named or would have
produced (empty when the name never became an ID). No line ever carries a key,
a key hash, the master secret or the user's GitHub token.

| Action | Written when | Keys |
| --- | --- | --- |
| `selfservice_hive_registered` | A registration passed every check and the key was minted | `user`, `hive`, `repos` (count), `org` |
| `selfservice_hive_updated` | The owner changed `repos` and/or `dashboard_url` with `PATCH /api/hub/v1/registrations/{id}`; the heartbeat key is untouched. A request that changes nothing writes no line | `user`, `hive`, `repos_added` (count), `repos_removed` (count), `dashboard_changed`, `revision` |
| `selfservice_hive_rotated` | The owner rotated the heartbeat key | `user`, `hive`, `overlap` (how long the previous key keeps authenticating), `grace` (`HIVE_HUB_SELFSERVICE_KEY_GRACE` on), `replaced_pending` (a rotation inside an open grace window replaced the pending key and kept the old one), `old_key_expires_at` (RFC 3339). Never a key or a hash |
| `selfservice_hive_revoked` | The owner or a hub admin revoked the hive; the registry entry is removed in the same request and `registry entry removed` follows | `user`, `hive`, `owner`, `by_admin` |
| `selfservice_hive_expired` | The expiry sweep (`pkg/hub/selfservice_expiry.go`, every `HIVE_HUB_SELFSERVICE_SWEEP_INTERVAL`) removed a hive that went longer than `HIVE_HUB_SELFSERVICE_EXPIRY` without an accepted heartbeat; the key is revoked and `registry entry removed` (with `by=selfservice-expiry-sweep`) follows | `id`, `owner`, `last_heartbeat` (RFC 3339, or `never` when no heartbeat was ever accepted), `expiry` |
| `selfservice_hive_refused` | A registration was turned away and nothing was stored | `user`, `hive`, `reason` (`invalid_name`, `invalid_login`, `reserved_prefix`, `duplicate_id`, `invalid_repos`, `invalid_dashboard_url`, `invalid_update` (a `PATCH` body the hub refused), `per_user_cap` with `max_per_user`, `no_github_token`, `no_github_login`, `not_repo_admin` with `repo`, `ownership_check_error` with `repo`, `proof_token_refused` (a failed `github-user-token` proof) with `proof_method`, `proof_reason` and `repo` when one repo failed) |
| `selfservice_ownership_proven` | A v1 create or `PATCH` proved ownership with the `github-user-token` method; the token itself is never logged | `user`, `hive`, `proof_method`, `repos` (count) |

## Rotation and retention

Rotation is handled by lumberjack:

| Setting | Value |
| --- | --- |
| Max size before rotation | 5 MB |
| Backups kept | 3 |
| Max age | 90 days |
| Compression | yes (rotated backups are `.gz`) |

**Rotation is size-triggered, so the effective lookback is a function of event
rate, not calendar time.** A busy hive rotates through its three backups in
well under 90 days; a quiet one may hold the full window. Any analysis over the
audit log should report the window it actually covered rather than assuming 90
days.

Reads that need history beyond the current file must walk the rotated and `.gz`
backups. `OutputActionsSince` does this, with a decompression cap that bounds a
malicious or corrupt `.gz` — see [security](security.md).

### Spill files during a rolling update

A hosted spoke rolls with `maxSurge: 1`, so two pods briefly share the
ReadWriteMany `/data`. NFSv3 cannot make two writers' appends to one file safe,
so only the pod holding `/data/audit-writer.lease` (renewed every 10s, stale
after 90s, released on shutdown) appends to `audit.jsonl`. The other pod writes
to `/data/audit-spill-<pod>-<start>.jsonl` and touches it on every 10s renewal
tick while it is alive; a pod that cannot write the lease file spills too
rather than appending to `audit.jsonl` unleased. The lease holder appends spill
entries to `audit.jsonl` and deletes the spill once it takes over (its own
spill) or once another pod's spill has not been touched for 90s (that pod has
released the lease or died). A spill file that lingers is therefore unmerged
audit data, not garbage — `grep /data/audit*.jsonl` covers both, and the
readers that walk rotated backups already include it (#13046). Merged entries
keep their original `ts`, so `audit.jsonl` is not strictly time-ordered across
a rollout. Merged entries are written to the file only, not to the new pod's
in-memory list, so verify a rollout's entries in `/data/audit*.jsonl` rather
than in `GET /api/audit` (they appear there after the next restart).

The 90s TTL assumes the NFS client caches file attributes and directory
entries for at most 60s — the Linux default `acregmax`/`acdirmax` — so a pod
never sees a lease or spill timestamp older than the TTL while its owner is
still renewing it (#13072). Mounting `/data` with `noac`, or with `actimeo` at
or below 60, keeps that assumption; raising the attribute cache above 60s can
let two pods append to `audit.jsonl` for up to one renewal interval.

## `GET /api/audit`

The dashboard serves recent entries at `GET /api/audit`
(`pkg/dashboard/audit.go`, `handleAuditLog`):

- **Auth**: requires at least the read-write dashboard role; lesser roles get
  `403`.
- **Shape**: a JSON object `{"entries": [...]}` — the entries are wrapped in an
  envelope, not served as a bare array. Entries include a serve-time
  `sensitive: true` flag when their action uses the same sensitive predicate as
  the collapsed dashboard count.
- **Ordering**: newest first.
- **Cap**: at most 200 entries (`auditMaxEntries`), which is *smaller* than the
  500-entry in-memory ring — the API never returns the whole ring, let alone
  the whole file.
- **Sensitive filter**: `?sensitive=1` returns sensitive entries from the same
  24-hour window as `sensitive_24h`, scanning the in-memory ring so an entry
  older than the default 200-row page can still be found.
- **Contributor filter**: `?contributor=<login>` returns only entries whose
  `user` is that GitHub login (case-insensitive) — the principal of the
  [contributor relay rows](#contributor-relay-rows) above. It scans the
  in-memory ring like `?sensitive=1`, keeps the same 200-entry cap and the same
  role gate, and combines with `?sensitive=1` (both filters apply). The
  summary fields (`histogram`, `sensitive_24h`, `today`, `last`) still cover
  the whole ring. The contribute page's Operations **Your assignments** card
  reads the caller's own `relay_*` rows through it, and the Audit Log's
  `relay_` chip narrows the loaded page to `relay_*` actions.
- **Enrichment**: `user_name` is stamped here, on served copies only (see
  above).

### Filtering the whole retained log

`?repo=`, `?number=`, `?action=` and `?since=` search **every retained audit
file**, not the ring: the current `audit.jsonl` and its rotated and compressed
backups, the same sources the activity collector reads
(`pkg/dashboard/audit_query.go`). The filters apply before the 200-entry cap,
so the cap never hides a match a narrower query would have shown.

- `repo`: `owner/name` or the bare name. It matches the typed `repo` field or a
  `repo=` pair in `detail`, so entries written before the typed field existed
  still match.
- `number`: an issue or PR number. It matches the typed `target` or a
  `number=` pair in `detail`.
- `action`: one or more action names, comma-separated. A trailing `*` matches
  a prefix (`pr_*`, `relay_*`).
- `since`: RFC3339, or a duration back from now (`24h`, `7d`), at most 90 days.
  A malformed value answers `400`.
- `contributor` and `sensitive` combine with them on the same pass. With
  `sensitive` and no `since`, the window stays the last 24 hours.

A filtered answer adds `matched` (how many entries matched before the cap),
`truncated` and `scanned` (`files`, or `ring` on a hive with no audit files,
such as a local run). The Audit Log section's filter row sends the same
parameters, and the admin MCP's `audit_log` tool takes them as arguments.

A scan reads every retained file, decompressing the rotated ones, so it runs
only when asked. While `repo`, `number`, `action` or `since` is set, the Audit
Log section skips its 30-second refresh, and the query runs again when a filter
changes. The MCP tools and the item history panel scan once per call.

## `GET /api/audit/item`

`GET /api/audit/item?repo=owner/name&number=N` answers everything the hive
recorded about one issue or PR, open or closed. It has the same read-write
role gate. The answer has these fields:

- `state`:
  - `open`: the item is on the Activity monitor.
  - `merged`: the item is in the merged ledger.
  - `closed`: the hive closed it, or it left the monitor closed in the last 30
    minutes.
  - `unknown`: none of the above.
- `entries`: every retained audit row naming this repository and number,
  newest first. When the PR was nested under an issue (`linked_issue`), the
  issue's rows are included too, because an agent's claim is recorded on the
  issue. Each row's `target` says which item it is about.
- `merged`: the merged-ledger entry: `merged_at`, `merged_by` (`hive` or a
  login), `lane` and `issue`.
- `tracker`: the Activity monitor row, while the item is open.
- `closed`: the monitor's recently-closed record.

The dashboard's item history dialog reads it. The dialog opens from an audit
row that names an item, from the filter row once repo and number are set, and
from the Activity monitor's Merged list. The admin MCP's `item_history_read`
reads the same endpoint.

What the audit log records about a PR's life is listed in
[admin-mcp.md](admin-mcp.md#item-history).

## In-memory ring vs the file

The dashboard also keeps the most recent 500 entries in memory
(`auditRingCap`) for fast display. On restart the ring is **rebuilt from the
current `audit.jsonl`** — the last 500 entries of the current file only;
rotated backups are not walked (`loadFromDiskPath`). The file is the durable
record.

Consumers that need completeness must read the file (including rotated
backups), not the API surface backed by the ring.

## Related

- [Agent self-healing watchdog](agent-watchdog.md) — writes
  `watchdog-restart-observed` entries in observe mode
- [Hooks](hooks.md) — writes `hook_failed` entries when an action's sink is
  unwired
- [Security self-assessment](security-self-assessment.md) — how the audit log
  functions as the attribution substrate
