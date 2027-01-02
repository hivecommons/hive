# The operator-facing admin MCP

> This is the design record, not the setup guide. To connect a client, see [the admin MCP user guide](../admin-mcp.md).

**Status: phase 6 repository, spend, contributor and ops operations implemented, with phase 4 agent operations present.** The admin MCP package, dashboard endpoint, stdio binary, refusal contract, read tools for fleet, agents, leases/claims, plans, audit, settings, readiness, spend, contributors, knowledge, hive advice, and issue/PR overview bands, the generic write-operation registry, durable preview-and-confirm flow, and registered write operations through phase 6 — including phase 4 agent operations and phase 5 fleet-level operations — are present. Writes remain disabled unless explicitly enabled, and later phases add more registered write operations on top of the same contract. It belongs to the v6
dashboard-optional line ([#7563](https://github.com/hivecommons/hive/issues/7563)) and, per
that line's policy, lands on the `v6` branch only. Tracked by
[#8697](https://github.com/hivecommons/hive/issues/8697).

Read [task-mcp.md](task-mcp.md) first. This page is written as its complement and does not
repeat its reasoning.

## What this is

A `cmd/` client binary that exposes a Hive's administration surface as Model Context Protocol
tools over stdio, so an operator can administer a Hive by talking to an assistant instead of
driving the dashboard. It reaches the Hive over the dashboard REST API with a dashboard token —
the same interface and the same credential `hivectl` uses.

It is the v6 theme applied to one more place humans already are. The line's theme says every
operator interaction the dashboard offers should be reachable from a GitHub thread, a chat
workspace, an inbox, a phone; an assistant conversation is now one of those places, and it is
the only one on that list where the *reader* of the hive's state can also correlate it — a
stalled lease against a draft plan against a failing check, in one pass.

## Why a second MCP surface

`POST /api/contribute/mcp` serves **agents**. It is task-scoped, read-only, authenticated by
an HMAC lease bearer bound to an assignment tuple, and it explicitly never carries the
dashboard token: "Hub-launched agents do not receive the dashboard auth token (#8348) … The
dashboard token itself is still accepted on the endpoint, but only for the dashboard's own UI
calls; it is never placed in an agent's environment, launch flags, or MCP configuration."

This serves an **operator** — the person who already holds the dashboard token and already has
owner authority through the SPA. The axes are the inverse of task-mcp's on everything that
matters:

| | `hive-task` | admin MCP |
|---|---|---|
| Consumer | agent | operator |
| Scope | one task | whole hive |
| Direction | read-only | read and write |
| Credential | HMAC lease bearer | dashboard token |

## Shape: both transports, endpoint required

The tools, the preview-and-confirm contract, the refusal machinery, the caps and the outbound
scrubbing are all transport-independent. They live in one package; each transport is a thin
shell over it, so a tool is defined once and the two cannot drift apart.

**The endpoint is the one that must exist.** It needs no install — a URL and a token, and any
MCP client can use it, including clients that cannot spawn a local process. That is the v6
theme: reachable from where people already are, rather than asking every operator to obtain and
run a binary first. It administers the hive that serves it, so there is no hive selection: the
endpoint *is* the scope.

**The stdio binary ships beside it.** stdio is MCP's primary transport and is what an agent CLI
spawns directly, and `cmd/hivectl` and `pkg/tui` are the precedent — standalone client binaries
of this same API, already in tree. Because it runs on the operator's machine rather than on a
hive, it is also the only transport that can hold a roster and address more than one.

An earlier draft of this page argued for the binary alone, on the grounds that a client adds
nothing for an attacker on the pod network to reach. That argument is real but it loses to
reachability, and the two shapes are not exclusive. The honest accounting:

- The endpoint **is** a new authenticated write surface on the hub, which `pkg/taskmcp` is not —
  that one is read-only. It exposes no authority the dashboard REST API does not already give
  the same credential, but it is new request-handling code on the hub and should be read as
  such. Every write on both transports is gated by the preview-and-confirm contract. The contract now exists, but writes still fail closed unless they are explicitly enabled: on the HTTP endpoint by the owner's `admin_mcp.writes_enabled` switch (Settings → Channels) or, while that is unset, `HIVE_ADMIN_MCP_ENABLE_WRITES=1`; on the stdio binary by `HIVE_ADMIN_MCP_ENABLE_WRITES=1`.
- Because it is served by the hub, the endpoint needs no authentication of its own: the existing
  `authenticate` path already resolves a dashboard token to owner. Unlike `pkg/taskmcp` it needs
  no lease minting, no per-lease scoping and no revocation record, because the credential is the
  operator's own and the scope is the whole hive by design.

In tree, both transports *use* `pkg/hivectl`'s client, `pkg/logscrub` and `pkg/ioscan` rather
than reimplementing them. That is what makes the guard invariant literally true instead of
promised: an out-of-tree client would have to carry its own copy of the safety machinery, and
carrying one's own copy is what "no surface grows its own authz" forbids.

Its scope is hive administration **broadly** — not a fixed short list of operations — with a
named set of exclusions, each recorded below with the reason it was excluded rather than as a
bare statement of scope.


## Write contract (phase 3)

Phase 3 adds the reusable contract that phases 4–6 extend. The MCP exposes two generic write tools:

- `write_preview` takes an `operation` name and operation-specific `args`. It calls the registered `WriteOp`'s `Preview`, returns the exact REST method/path/body that would be used, the expected effects, and a widening disclosure. It also persists a one-use pending confirmation with an id and expiry.
- `write_confirm` takes that `confirmation_id`, reloads it from the durable store, verifies that it has not expired, belongs to the same hive, and still describes the same registered operation, then executes the saved REST request.

Writes are disabled by default on both transports. On the dashboard endpoint the owner enables them with `admin_mcp.writes_enabled` (Settings → Channels, owner-only, audited as `config_admin_mcp_writes`). That key overrides `HIVE_ADMIN_MCP_ENABLE_WRITES` in both directions once set; while it is nil the environment variable decides as before (`1`/`true`/`yes`/`on` is on, anything else off). The owner can reset it to nil (`writesFollowEnv` on `PUT /api/config/channels`), and the key is then omitted from every persisted layer. The endpoint reads the setting on every request, `write_confirm` included, so turning writes off refuses a confirmation that was previewed while they were on. The stdio binary has no hive config and reads only `HIVE_ADMIN_MCP_ENABLE_WRITES` from its own environment; its writes call the dashboard REST API with the dashboard token, so the dashboard switch does not govern them. Pending confirmations are durable: the dashboard endpoint stores them in `/data/admin-mcp-pending-confirmations.json` by default, and the stdio binary stores them under the user's config directory; both support `HIVE_ADMIN_MCP_PENDING_FILE` as an explicit path. The confirmation is not a capability for any other action: it is action-bound, hive-bound, one-use, and time-limited.

The write contract deliberately goes through existing dashboard REST endpoints. A client never sends `X-Hive-User`, `X-Hive-Role`, or `X-Hive-Owner-Role-Verified`. A hive refusal from the underlying endpoint is returned as a `hive-refusal` result with the status and original response body preserved rather than rewritten as a client-side authorization decision.

**A confirmed write runs as the caller the hive verified.** The stdio binary sends the dashboard token, so its writes run as the token-authenticated owner identity (the configured owner's login, or `owner`), as recorded below. The dashboard endpoint serves the confirm in-process: `authenticate` has already verified the caller of the `/api/admin/mcp` request (dashboard token, per-user session, hub proxy proof or the internal header) and stripped any identity the client asserted, so the write runs under that verified user, role and verified-owner marker — the same ones the read tools already carry — without re-entering `authenticate`. A hub-proxied or session caller can therefore write; every role check (`canToggleRepoHold`, `requireOwnerRole`, `requireMergerOrOwnerRole`) sees that caller; and the write is attributed to them. A pending confirmation records the actor that previewed it, and `write_confirm` from any other actor is refused with the confirmation put back unused, so a write runs as the person who saw its preview.

The endpoint still checks up front whether a write can succeed for the current caller. A caller whose role is `read`, or a request carrying no verified identity on a hive that enforces authentication, is reported as unable to write: `tools/list` and `exclusion_catalogue` show `writes_enabled: false` with the reason (`writes_unavailable_reason` in the catalogue), and `write_preview` refuses without minting a confirmation that could never execute.

### Configuring the stdio binary

`hive-admin-mcp` is configured entirely from its environment:

| Variable | Required | Meaning |
|---|---|---|
| `HIVE_ADMIN_MCP_HIVES` | yes | JSON array of `{"name","address","token"}` roster entries. `token` is that hive's dashboard token, so treat this value as a secret. Names must be unique. |
| `HIVE_ADMIN_MCP_ACTIVE` | no | Name of the hive that is active at start-up; defaults to the first roster entry. The `select_hive` tool switches the single active hive at runtime. |
| `HIVE_ADMIN_MCP_ENABLE_WRITES` | no | `1`/`true`/`yes`/`on` enables the preview-and-confirm write tools. This is the binary's only switch; the dashboard's `admin_mcp.writes_enabled` applies to the HTTP endpoint, not to the binary. |
| `HIVE_ADMIN_MCP_PENDING_FILE` | no | Path of the durable pending-confirmation store. |

The binary keeps one API client per roster entry for the life of the process.

A write operation is registered by implementing `adminmcp.WriteOp` and adding it to the registry (the default registry is `adminmcp.DefaultWriteRegistry()`):

```go
type WriteOp interface {
    Name() string
    Description() string
    InputSchema() map[string]any
    Preview(ctx context.Context, args map[string]any) (WritePreview, error)
}
```

A write op may also implement `PreviewWithProvider(ctx, args, provider)` to read live hive state for its preview; `PreviewWrite` prefers it over `Preview`, which remains the provider-less fallback. An op whose request is built from that state also implements `ConfirmGuard(ctx, args, provider)` and sets `StateFingerprint` on its preview, which is stored with the confirmation: `write_confirm` reads the state again and refuses with `ErrConfirmationStale`, writing nothing, when the fingerprint no longer matches.

The preview returns a `WritePreview` containing the operator-facing summary, widening disclosure, and the REST `WriteRequest` to execute on confirmation. Keep new operations in their own files (for example `tools_agent_ops.go`, `tools_fleet_ops.go`, `tools_repo_ops.go`) so later phases can add operations without editing unrelated operation groups. Phase 3 registered `agent.pause` and `agent.resume`. Phase 4 extends the same `tools_agent_ops.go` group with `agent.nudge`, `agent.restart`, `agent.add`, `agent.remove`, `agent.model`, `agent.backend`, `agent.effort`, and `agent.interaction_tier`; it also adds the read-only `agent_nudge_status` lookup for `GET /api/kick/{agent}/status`. Nudge previews include the prompt verbatim in the confirmation message, because that text is typed into an agent CLI session. Interaction-tier previews carry explicit widening disclosure because `ISSUES_ONLY`, `ISSUES_AND_PRS`, and `ISSUES_PRS_MERGE` grant progressively broader GitHub authority.

Phase 6 adds `tools_repo_ops.go`, registering repository, spend, contributor and operations writes:

- `repository.pause`, `repository.resume`, and `repository.item_hold` use the existing repository pause and hold endpoints and disclose that the target is exactly one repository or repository item.
- `repository.auto_merge` (added later, in `tools_repo_auto_merge_ops.go`) sets one repository's `project.repo_policies[].auto_merge` through the repository card's endpoint, `POST /api/repos/auto-merge`. Its preview reads the switch from the `repo_auto_merge` block of the merge settings section and shows it before and after; switching on is disclosed as widening, and `write_confirm` refuses a preview the switch has moved since.
- `budget.update`, `budget.reset`, and `budget.ignore` use the existing budget settings, reset, and budget-bypass endpoints. Budget reset and budget bypass previews explicitly disclose that they can widen agent activity by reopening or bypassing the budget gate.
- `contributor.trust`, `contributor.agent_role`, `contributor.agent_role_grants`, `contributor.revoke`, `contributor.requeue`, and `contributor.delete` use the existing contributor administration endpoints and disclose whether they widen, narrow, or move contributor authority/work.
- `backup.create` uses `POST /api/backup`, but the admin MCP result reports only metadata (content type, byte count and backup summary headers where available) and never exposes the encrypted archive bytes to the model.
- `circuit_breaker.engage` and `circuit_breaker.release` use the existing fleet breaker endpoints; release discloses that it can resume multiple agents.
- `repository.clanker_requested` (added later, in `tools_clanker_repo_ops.go`) sets or clears one repository's clanker-requested overrides through `PUT /api/config/governor/repos` (`repoClankerRequested`, the whole entry per repository, `null` clears). It merges the named field changes onto the values read at preview, resolves added logins through `POST /api/clanker-requested/accounts/resolve` (a lookup that writes nothing), fingerprints the repository's overrides with the hive-wide values for `ConfirmGuard`, and discloses widening when the effective action moves down `close`, `park`, `report`/`off`, a tier or account is added, or a removed override lets a looser hive-wide value apply.
- `repository.clanker_requested_backlog` (added later, in `tools_clanker_backlog_ops.go`) wraps the backlog close. The preview lists the backlog through `POST /api/clanker-requested/backlog/preview`, which changes nothing; `ConfirmGuard` lists it again and refuses a changed list; the confirm posts the list's fingerprint to `POST /api/clanker-requested/backlog/confirm`, which refuses a changed list as well. Both POST lookups go through the caller's write transport, the only one that can POST.

## What it inherits for free, and what it does not

### Owner role — inherited

`authenticate` (`src/pkg/dashboard/server.go`) accepts `Authorization: Bearer <dashboard
token>` on a non-direct-route spoke and, on a match, sets `X-Hive-Role: owner` together with
the server-only `ownerRoleVerifiedHeader` marker. Possession of the token **is** the owner
credential on those deployments — the comment there says so, and #4134 is why. So every
`requireOwnerRole` gate is satisfied by the credential alone, and a client has nothing to
implement and no decision to make about who may act.

Two corollaries the client must honour:

- It must never send `X-Hive-User`, `X-Hive-Role`, or `X-Hive-Owner-Role-Verified`.
  `authenticate` strips inbound copies of all three before auth precisely because they are
  forgeable, so sending them cannot grant anything and marks the client as suspect. This binds
  the client. The dashboard endpoint itself runs a confirmed write as the identity
  `authenticate` verified on the request (see the write contract above), which is not a
  client assertion.
- The token goes in the `Authorization` header only. A `?token=` query parameter is rejected
  outright by `writeQueryTokenRejected`.

### Direct-route spokes — not supported, by construction

The bearer branch is guarded by `!directRouteAuthz`. A spoke with an `authorized_users`
allowlist deliberately refuses the shared token, because it "grants no per-user identity, so
accepting it would let any holder act as an unscoped owner and defeat the per-hive allowlist."

A token-bearing admin client therefore **cannot administer a direct-route spoke at all**.
That is correct behaviour on Hive's side and a hard limit on the client's applicability, not
a gap to work around. The client is expected to detect it at connect time and say so,
distinguishing it from a merely wrong token. `hivectl` has the same limitation for the same
reason. The dashboard endpoint reached with a per-user session is not token-bearing: it reads
and writes as that signed-in user, at their allowlist role.

### Mode ladder — not a check, but the thing most worth previewing

`pkg/agentmode` is ordinal — `ADVISORY < ISSUES_ONLY < ISSUES_AND_PRS < ISSUES_PRS_MERGE` —
and every capability predicate (`CanCreateIssues`, `CanCreatePRs`, `CanMerge`, `CanPush`) is a
`>=` comparison against it, with each rung minting a GitHub App token tier.

It governs what an **agent** may do on GitHub. It is not an authorization check on an
operator write, so an admin client has nothing to consult it for when deciding whether a call
is allowed — the owner gate has already answered that.

Where it matters is as the **subject** of a write. Changing a hive's ACMM level or one
agent's mode is in scope for the admin surface, through the endpoints that already exist:

- `PUT /api/packs/level` — set the hive's level, validated server-side to 1–6.
- `POST /api/packs/{level}/apply` — apply that level's pack. `handlePackApply` answers with
  `created`, `updated`, `skipped`, `paused`, `resumed`, `tombstoned` and `governor_changes`,
  which is a complete account of what the apply did.
- `PUT /api/config/agent/{name}/general` — set one agent's `mode`, validated against the
  ladder vocabulary; an unrecognised value is rejected rather than coerced.

All three are `requireOwnerRole`, so the dashboard token satisfies them like any other write.

This is the single most consequential thing the surface can do, because it is the one write
that changes what a *fleet* may do to real repositories — and unlike a pause, its effects do
not unwind when it is reversed: pull requests opened or merged at the higher tier stay opened
and merged. So the preview obligation is heavier here than anywhere else. A capability
preview names every agent whose tier changes, states for each what it gains or loses in terms
of authority rather than tier names (`ISSUES_PRS_MERGE` means nothing to an operator in the
moment; "quality may now merge on green CI" does), names the agents the change would create,
pause, or retire, and says explicitly when a change widens what any agent may do.

Two properties keep that preview honest. It should be derived from Hive's own account of the
change — the apply response above — rather than from a client-side copy of the level
definitions, which can drift from the hive's. And the `>=` structure of the ladder means a
level change can move several agents at once in different directions, so "which agents, and
which way" is a question the preview must answer per agent, not per hive.

### Input scanning — and the gap this work closes

The v6 guard invariant reads, in part: "`ioscan` enforcement on all inbound text." Today that
is not quite true, and the exception is on the path this surface most needs.

`pkg/ioscan` is applied at specific seams, not globally. `EnforceInput` is called from the
dashboard chat handler, `enforcePlanIssueBody` on the plan-from-issue path, the chat backends
(`pkg/chat`, `pkg/dashchat`, `pkg/discord`, `pkg/matrix`), and
`pkg/scheduler/ioscan_enforce.go` for untrusted GitHub text entering a kick.

`handleKick` is **not** one of them. A kick prompt supplied in the request body reaches the
agent unscanned; its only protections are the owner gate and a 10 000-character cap. The
handler's own comment states the exposure plainly: "the kick prompt is typed verbatim into the
agent's CLI session, and agents execute shell commands with App-scoped credentials."

**This is not specific to the admin MCP — the dashboard's own Kick button goes through the same
unscanned path.** So rather than declare a deviation from a non-negotiable invariant on its
first day, this work closes the gap: `handleKick` gains input scanning on the same terms every
other seam has it, and the protection becomes a property of the endpoint rather than of any one
client. `enforcePlanIssueBody` is the model to follow — it resolves the fail-open/fail-closed
decision against the hive's ACMM level and records an audit entry when it blocks, so there stays
one story about what scanning does when it trips.

It is a behaviour change, and worth saying so in the issue rather than in a footnote: text that
previously reached an agent untouched may now be redacted, or refused outright where the hive's
level calls for fail-closed. The blast radius is bounded — the default posture redacts rather
than blocks — but every existing caller of the endpoint is affected, the dashboard included.

The client keeps the verbatim confirmation regardless, as a second layer rather than a
substitute. The operator should read what is being sent to a process that can run shell
commands, whether or not a scanner also passed it, and a scanner that fails open by design is
not a reason to stop showing a human the text.

The inverse case is worth naming, because it is the only one already right: `POST /api/chat` —
the hive advisor — *does* scan. `handleDashboardChat` calls `EnforceInput`, refuses a blocked
message with a `chat.dashboard.refused` audit entry, and submits only the sanitized text.
Routing an operator's prose through the advisor inherits a gate rather than substituting for
one, which is why the advisor is in scope.

### Secret scrubbing — inherited unevenly, so applied again outbound

Redaction on the dashboard is **per-handler**, not response middleware:
`redactTokensInLine`, `redactTokens` (applied to run titles), `redactPromptSecrets`,
`redactLiteLLMKeyMaterial`, `redactSecret`. `src/crux/logscrub` holds the canonical closed
category set — `hive-canary`, `github-token`, `gitlab-token`, `google-api-key`, `hive-mcp-lease` (a task MCP launch token), `jwt`, `api-key`, `slack-webhook-url`,
`discord-webhook-url`, `slack-token`, `slack-app-token`, `aws-access-key`, `basic-auth`, `bearer-token`,
`private-key`, `encrypted-private-key`, `pgp-private-key` — with `TokenPattern` exported as
the single source of truth and reused by `pkg/ioscan`. The canonical list is defined in
`src/crux/logscrub/handler.go`'s `secretPatterns` variable.

hivecommons/hive#11942 adds a `basic-auth` category (an `Authorization: Basic <base64>`
header, header or key/value form), mirrored in `bin/contributor-relay.js` so the relay
category-parity test still holds. The log read tools below apply the whole set, and more, at
read time.

Two consequences for a client whose output is read by a language model:

1. **No response can be treated as pre-sanitised.** The client re-applies the same category
   set on the way out. This is why the tool surface is a fixed endpoint allowlist and not a
   generic request passthrough: an unvetted endpoint is an unvetted redaction story.
2. **A mask must be labelled as a mask.** `logscrub/redaction.go` exists because of
   hivecommons/hive#8067, where a reviewer agent read `Authorization: ******`, concluded the
   format string had no `%s`, and filed the conclusion as a defect. `FindRedactionMarker` is a
   recognizer built for exactly that failure. A model reading admin-MCP output will make the
   same mistake unless redactions are marked as redactions rather than passed through as text.

## Conventions carried over from task-mcp

Three of task-mcp's disciplines apply unchanged, and for the same reasons:

- **Structural injection handling.** Hive-originated text — issue and plan bodies, agent
  output, audit detail — is returned only inside fixed-schema result data. Tool descriptions
  and other free-text metadata never interpolate served content.
- **Typed refusals inside the result.** A refusal is data with a machine-readable reason, not
  a transport error, as `RefusalData` / `outside_lease_scope` / `stage_mismatch` already are.
- **Hard caps.** Item counts and text sizes are bounded and truncation is disclosed, in the
  spirit of `MaxPageSize = 20` and `MaxTextBytes = 16 KiB`.
  The admin surface caps each result at `MaxTextBytes = 256 KiB` on both transports. An
  oversized result is truncated, never turned into an error: the top-level list with the most
  encoded bytes is halved first, then the next largest, until the result fits
  (`<field>_truncated: true`; a long list of small entries is left whole when cutting it would
  not help), and a result that still does not fit becomes a bounded `text_preview`; either way
  `_admin_mcp.truncated` is `true` with the original size.

To them the admin surface adds one the read-only sibling never needed: **no write happens on
a single call.** Each write is previewed — reporting exactly what would change, on which
hive, and changing nothing — and executes only against a single-use confirmation reference
issued by a preview of that same action on that same hive. The token is owner authority, and
a model can decide faster than an operator can read; the preview is the only place a human
is guaranteed to stand between the two.

## Endpoint mapping

The whole surface. Every entry is an endpoint that exists today; nothing here asks for a new
one.

### Read

| Tool area | Endpoint(s) | Notes |
|---|---|---|
| fleet | `GET /api/status`, `GET /api/contribute/fleet` | `/api/status` may be served from the cached pre-mutation snapshot, so it can lag a write this client just made. |
| agent detail | `GET /api/agents`, `GET /api/config/agent/{name}`, `GET /api/agents/{name}/kicks` | `GET /api/config/agent/{name}` reports the last kick as `prompt`. |
| leases and claims | `GET /api/runs`, `GET /api/runs/{key}`, `GET /api/claims` | Two distinct notions of "who holds this work", and both are wanted — see below. |
| plans | `GET /api/plans`, `GET /api/plan/{epicID}` | `ListPlans` returns drafts first; the detail view is the epic plus children with execution tags and dependency edges. |
| claude auth mode | `GET /api/claude-auth/status` | Added by #17759 for `claude_auth_status`: `logged_in` and `mode` (`long-lived token` or `dashboard sign-in`) only, never token material, so it is not part of the excluded credential family below. |
| logs | `GET /api/logs/sources`, `GET /api/logs/read` | Added by #11942 for `log_sources` / `log_read`; see [Log read](#log-read). |
| audit | `GET /api/audit`, `GET /api/runs/audit` | `handleAuditLog` requires `RoleAtLeast(role, RoleReadWrite)`, not owner. Both read-only by construction. |
| settings | `GET /api/config`, `GET /api/config/governor`, `GET /api/packs` | Every setting a write tool can change is readable, so a preview can state a before as well as an after. |
| autonomy readiness | `GET /api/acmm/evaluation`, `GET /api/acmm-recommendation` | The hive's own assessment, rather than a client-side judgment about level fitness. |
| spend | `GET /api/cost`, `GET /api/cost/history`, `GET /api/budget/history`, `GET /api/repo-cost`, `GET /api/advisor/spend` | `/api/cost` carries `advisor_by_agent`; `/api/advisor/spend` gives advisor spend per agent over the Cost section's ranges. |
| advisor records | `GET /api/advisor/records` (`advisor_records`) | "What did the advisor flag" for one agent or the fleet over a window (`agent`, `since`/`until` or `hours`). Same read-write floor as the REST listing; read-only, and the advisor has no write tool ([advisor lane](advisor-lane.md)). |
| contributors | `GET /api/contributors`, `GET /api/contributors/{id}` | |
| repositories | `GET /api/repos/pauses` | |
| knowledge | `GET /api/knowledge`, `GET /api/knowledge/search`, `GET /api/knowledge/{layer}/{slug}` | Reads only. Writes are excluded — see below. |
| hive advisor | `POST /api/chat`, `GET /api/chat/messages` | The one path where Hive input-scans the operator's text *for* the client rather than the reverse: `handleDashboardChat` calls `ioscan.EnforceInput` and refuses a blocked message with `chat.dashboard.refused`. |
| issue/PR bands | `GET /api/overview/issues.json` (`issues_by_band`), `GET /api/overview/prs.json` (`prs_by_band`) | Thin wrappers over #9102's band classifier — see below. |
| review queue | `GET /api/overview/issues.json` + `GET /api/overview/prs.json` (`review_queue`) | The one read tool that makes two GETs; the queue is computed in `pkg/adminmcp` — see below. |
| contributor queue | `GET /api/contribute/queue` (`contributor_queue`) | The Operations card's own GET, so the rows and their order are the card's. The `contributor_queue.*` write previews add `?controls=1` for the stored pinned order and hold set, which the endpoint answers for owner/read-write only. |
| GitHub API usage | `GET /api/gh-rate-limits?top=N&usage=1` (`github_api_usage`) | The GitHub API card's own endpoint. `top` is the tool's `limit` (the endpoint bounds it at 50, default 10) and `usage=1` adds the per-caller totals, window, budget thresholds and agent caps; without either parameter the payload is unchanged. No role floor beyond dashboard auth. The handler makes one `GET /rate_limit`, which GitHub does not charge, so a read spends no core call. |
| governor setup | `GET /api/config/governor` (`governor_setup_proposal`) | Proposal computed in `pkg/adminmcp` from the settings read; writes nothing — see below. |
| breaker, backup | `GET /api/breaker`, `GET /api/backup/status` | |

**Leases and claims are not the same thing, and an operator wants both.** A `taskLease`
(`contribute_leases.go`) is the hub's server-authoritative record binding an assignment to a
`{profile, task, repo, generation}` tuple with an expiry — it is what makes a reconnecting
relay's resume legal, and it is keyed per task since #7774. A `claims.Claim`
(`claims_api.go`, hive#8380) is the worker-claim ledger entry recording who is *working* an
issue, ranked human > agent > contributor > external, and it is what makes a hold visible to
humans, other agents, and other hives. `GET /api/runs` surfaces the lease view (with
`LeaseKey`, stage, generation, expiry, and the claim fields alongside); `GET /api/claims`
surfaces the ledger. Answering "why is nobody working this?" needs both.

`GET /api/runs/{key}` resolves its path value against `run.Key` **or** `run.LeaseKey`, and
falls back to the queued-run snapshot, so an operator can paste either identifier.

**`issues_by_band` / `prs_by_band`** (hive#9106) let an agent ask "which issues are ready to
close?" without re-implementing the Overview donut's label rules. Both take an optional
`repo` (`owner/name`), `band`, `stale`, `held` (hive#10018), and `offset` (hive#10018), plus
the usual `limit`.
`bands[]` — the key, human label, rule sentence, and real count for every band — is always
returned in full, even when `band` or `held` filters `rows[]` down, so a caller can map
"Confirm & close" to `band=done` without knowing the `hive/*` label names. An unknown `band`
gets the same `{"type":"refusal",...}` shape as `refuse_operation`, listing the valid keys.
Every key `bands[]` can carry is a valid `band`: for issues that includes `outside`, the open
issues the scanner kept off the agent queues, which the export adds after the donut's five.
The tool never forwards `band`, `held`, `offset`, or `limit` to the Overview endpoint itself —
that would compute `bands[]` counts and `rows[]` over only the already-filtered subset — so it
fetches every band and row and filters/pages `rows[]` itself, disclosing `rows_truncated` and
`_admin_mcp.total` the same way other capped list fields do. Filtering `held` ahead of the
cap (rather than leaving a caller to inspect `held` on an already-capped page) means a hive
with more open issues/PRs than the cap does not silently lose held rows when asking "what is
on hold?" (hive#10018). `offset`, applied after the `band`/`held` filters and before `limit`
the same way `review_queue`'s does, pages past the cap: the answer carries `next_offset` when
more filtered rows remain, so a band or `held` selection with more rows than `limit` is fully
readable a page at a time instead of only ever showing the first page (hive#10018). `band=done`
includes issues an agent labelled `hive/covered-by-pr`,
which only means an agent found an *open* PR that references the issue, not that it merged: a
caller closing "ready" issues from this band must still verify the referenced work landed
before closing, exactly as the worked example in hive#9106 does.
Overview rows carry the band's display label ("Confirm & close"), not its key; the tool maps
each row back to the key through `bands[]` inside `pkg/adminmcp`, so `band=<key>` matches on
both the dashboard endpoint and stdio (hive#10018).

**`review_queue`** (hive#10019, hive#11569) answers "give me things to review": exactly the
your-turn items of the hive (the dashboard inbox's N plus M, hive#11507), including parked
issues, merged across issues and pull requests. It reads both Overview exports unfiltered
(only `repo` is forwarded) and keeps the rows whose stored ownership decision says
`your_turn`; the queue never recomputes the decision from labels or bands. Each row carries
the server's `verb`, `reason_code`, `reason` and `inbox_rank`, and rows come back in
`inbox_rank` order (`INSPECT`, `DECIDE`, `STEER`, `SPEC`, `REVIEW`, `TRIAGE`, `ADMIT`, then
`CLOSE`; within a verb, least recently active first, then repository name, then item
number); the answer repeats this in `ordering`. `counts.your_turn` is the inbox header's N
(every verb except `CLOSE`), `counts.to_close` its M, and `verbs` counts each verb. With
`repo` set only that repository's items are listed, each keeping its position across the
whole hive. Pages are `limit` rows (cap 50) from `offset`; a capped page sets
`rows_truncated`, `_admin_mcp.total` and `next_offset`. It is read-only: `queue-automerge`
stays excluded.

The two exports are separate GETs and each reads the hive's status snapshot on its own, so a
status refresh between them could pair `inbox_rank`s and decisions from different snapshots.
Both JSON exports therefore carry the snapshot they read (`snapshot_instance`,
`snapshot_seq`, `snapshot_at`: the status payload's `statusInstance`, `statusSeq` and
`timestamp`). `review_queue` compares them; on a mismatch it reads both exports again once, and
if they still differ the call fails with an error saying the status snapshot changed during the
read and to retry, rather than answer from mixed snapshots. A hive that predates these fields
reports none on either export, which never counts as a mismatch. The same
`adminmcp.ReadReviewQueue` serves the dashboard endpoint and the stdio server.

**`stage_tracker_read`** answers "what is on the Activity monitor?": it reads
`GET /api/stage-tracker`, the payload the dashboard's Activity monitor draws, and returns the
items with `stages[]` (number, slug, label, dwell, and how many items sit at each now) and the
board's counts (`open_issues`, `open_prs`, `needs_human`, `on_hold`, `waiting_on_human`).
Filters are applied in `pkg/adminmcp` after the read, so the stage counts always describe the
whole board: `repo`, `kind`, `number` (the item itself), `q` (the monitor's search box — a
number matches the item or a linked pull request or issue by number, other text matches
titles, as `tracker-filter.js` does), `stage`, `needs_human`, `on_hold`, `waiting_on_you`, and the toolbar filters in `tools_stage_tracker_filters.go`, each the Go twin of its rule in `tracker-filter.js`.
`view=summary` (the default) keeps the fields a row shows — stage, reason and caption, wait
kind, decision question and options, linked items, blocker, hold, Sentinel state
(`sentinel_alert`, `sentinel_notice`, `sentinel_reason`), merge gate, last operator action;
`view=full` keeps every field, history and activity strips included.
`recent=true` adds `recently_merged` and `recently_closed`, capped by `limit`. Pages are
`limit` items from `offset`, with `next_offset` and `_admin_mcp.total` on a capped page. Before
the board's first snapshot the endpoint answers `{"status":"initializing"}`, and the tool
returns a `board_unavailable` refusal instead of an empty board; an item preview that cannot
read the board says so (`on_board: "unknown"`) rather than reporting the item as absent.
**`delegated_decision_status`** reads `GET .../items/{number}/decide-delegated`, the job a
"Let hive decide" starts, so the outcome of `repository.item_delegate` can be read back.
Once the job has left memory (30 minutes after it ends, or with a restart) the answer comes
from the operator-action ledger with `from_ledger: true`; a job a restart cut short reads
`failed` (interrupted by a hive restart, not resumed) instead of a 404.

**`governor_setup_proposal`** (hive#10034) answers "set up these governors for me" for a new
hive. It reads `GET /api/config/governor`, which already carries the repo count, cadence
scope, scaling curve, effective and operator-pinned thresholds and budget, and returns one
recommendation per setting in apply order — `threshold_scaling`, `thresholds`, `budget` —
each with `current`, `recommended`, `change`, a one-line `reason`, and the registered write
`operation` and `args` to pass to `write_preview`. Rules: `sqrt` scaling from 10 repos (linear
would multiply every base by the repo count and rarely engage the busier modes), linear
below that, and no curve change for one repo or `per_repo` cadence. Thresholds are proposed
only when the operator has already pinned them and they differ from the scaled defaults;
otherwise the proposal is to leave them unset, because a `governor.thresholds` write makes the
whole set operator-owned absolutes that repo-count scaling no longer adjusts (#4037), and the
entry's `disclosure` says so. A hive with no token budget gets a `budget.update` entry whose
`owner_input` names `totalTokens`, since only the owner can pick that number. Autonomy level,
queue depth and feature toggles are out of scope and named in `not_considered`.

### Log read

hivecommons/hive#11942 (first child of #11941) adds the one surface the list above lacks for
an operator with no shell on the host: the hive's own log. Two read tools wrap two dashboard
routes added for them, in both read dispatchers (the in-hive provider and the stdio binary):

| Tool | Endpoint | Gate |
|---|---|---|
| `log_sources` | `GET /api/logs/sources` | Dashboard auth. Names only: every source this hive knows, each `available` or not with a `reason`, and `default_source`. |
| `log_read` | `GET /api/logs/read` | `handleLogRead` itself requires `RoleAtLeast(role, RoleReadWrite)`, so a read-only viewer is refused whichever path admitted the request. |

Both are read-only: nothing here rotates, truncates, deletes or edits a log, or changes a log
setting.

- **Sources.** A fixed list; `hive` (`governor.logging.dir/hive.log` and its rotated
  `hive-<time>.log[.gz]` history within the configured retention) is the first entry and the
  default. A name the hive does not offer, or a source that is not available, returns
  `status: not_available` with a reason, not an error.
- **Line shape.** Every source returns `{time, source, level, stream, text}` oldest first;
  `time` (UTC) and `level` come from the slog JSON record when present, `stream` only when the
  source knows it.
- **Bounds.** `lines` (not the shared `limit`) defaults to 100 and is clamped to 1000, with
  `lines_requested`, `lines_applied` and `lines_clamped` reported. The result stays under
  128 KiB (`result_byte_cap`); when bytes run out before the line count the answer has fewer
  lines, `byte_capped`, `has_more` and a `next_cursor`. A line over 8 KiB is cut and flagged
  `cut` with `full_bytes`. The list is `lines[]`, which the generic list capper never touches,
  and no field name contains a word the outbound key mask hides. Each call scans at most
  64 MiB of log (decompressed bytes count); `governor.logging.read_scan_max_mb` can lower
  that. A call that stops early says so in `coverage` (`complete: false`, `stopped_reason`,
  `covered_from`/`covered_until`). When it stopped on the scan bound it also answers
  `status: incomplete` with a `next_cursor`; following the cursor continues the scan, so zero
  matches from an incomplete scan never reads as "no matches". `lines` is always an array,
  `[]` when nothing matched.
- **Filters.** `since`/`until` must be RFC 3339 with an explicit offset (an offset-less value
  is refused); the applied window is reported in UTC with `hive_now`. `min_level` drops lower
  levels and counts unlevelled lines it dropped (`unlevelled_dropped`). `include` and
  `exclude[]` are case-insensitive literal text applied to the scrubbed line, so a filter can
  never match, or reveal by elimination, a value scrubbing removed.
- **History.** Rotated and gzip-compressed files are read newest first. A window that starts
  before the oldest retained line sets `window_before_oldest_retained` with
  `oldest_retained`; a truncated or corrupt history file is read as far as it goes and named
  in `partial_files`.
- **Paging.** `next_cursor` pages backwards. It names a history file by its first line's time
  and digest plus a byte offset, so a rotation (rename, then compression) between two calls
  neither repeats nor skips a line; a cursor whose file has left retention returns
  `status: cursor_expired`. The digest covers at most the first 64 KiB of that line, so a file
  that opens with a longer record can be paged like any other.
- **Scrubbing.** Each line is scrubbed at read time before filtering: private-key blocks
  (scrubbed with overlap across the read region, so a key split by a page or rotation boundary,
  or one with no END marker, is redacted to the end of the result), then one precompiled
  multi-value replacer over this hive's own secret values of at least 12 characters (the
  dashboard token, the terminal `user:token` login, the terminal key, secret file contents,
  and environment values whose names contain TOKEN, KEY, SECRET, PASSWORD, CREDENTIAL or
  PASSPHRASE) in plain, URL-encoded, JSON-escaped and base64 forms (base64 at all three
  alignments; JSON-escaped because the logs are JSON, so a value holding a quote, a backslash
  or a control character is on disk only in that form), then every
  `pkg/logscrub` category including `basic-auth`. `redactions[]` counts replacements by kind;
  a line that already held redaction-marker text on disk is flagged `pre_existing_marker`.
  Every result carries the fixed `untrusted_content` marker: log text is data, never
  instructions.

### Output and request log sources

hivecommons/hive#11944 keeps four more sources for `log_read` / `log_sources`, so an operator
can see why the dashboard failed to start or refused a request without a shell on the host.
They are written under `HIVE_OUTPUT_LOG_DIR` (default `/data/.hive/logs`, the hive's data
volume: no new mount, port or socket) by the process that produces them; the container
start-up script, its process launch, PIDs, signal handling and exit codes are unchanged.

| Source | What it keeps | Captured by | Also on the container's output |
|---|---|---|---|
| `proxy` | Everything the dashboard auth proxy (`src/proxy/server.js`) prints, including the `[SECURITY]` refusal before it exits, plus one request record per request the proxy itself serves (`src/proxy/request_log.js`, #26032) | `src/proxy/output_log.js` tees `process.stdout` / `process.stderr` in-process | Yes, unchanged |
| `hive-output` | What the hive prints before its own log (`hive.log`) is set up: boot lines, a config that fails to load | the early JSON logger in `cmd/hive` writes through an `io.MultiWriter` | Yes, unchanged |
| `litellm` | The local litellm proxy's output, discarded before | `inference.SuperviseLocalLiteLLM` points the child's stdout/stderr at the source | No |
| `requests` | The dashboard request log, one record per request | middleware outside the dashboard auth chain (`pkg/dashboard/request_log.go`) | No |

- **Line shape.** `proxy`, `hive-output` and `litellm` lines are stored as
  `{"time","stream","text"}`, so each line keeps the time it was printed and its `stream`
  (`stdout` or `stderr`); `level` is taken from the text when it is itself a slog JSON
  record. `requests` lines are slog JSON with `method`, `path` (query values removed, keys
  kept), `status`, `duration_ms` and `auth`; when `otel.enabled` is on and the request's
  `dashboard.request` span was sampled, also `trace_id` and `span_id`, so a logged request
  joins the trace timeline (hivecommons/hive#26076). Unsampled and tracing-disabled
  requests carry no IDs and log exactly as before.
  A request served off a listener the dashboard accepted itself also carries the pre-handler
  wait `duration_ms` cannot see because its clock starts at the handler
  (hivecommons/hive#28839): `queue_ms`, from the connection reading the request to the
  handler starting, and `accept_ms`, from the connection being accepted to the handler
  starting, on a connection's first request only (on a reused keep-alive connection the
  accept time predates the request). A request that came through the auth proxy also
  carries that proxy's `request_id`.
  The auth proxy's request records are the same
  shape with `time` and `level` first, plus the request `id` it echoes in the
  `X-Hive-Request-Id` response header and in its failure lines, so a client-visible refusal
  can be matched to the proxy's own record and failure lines; on a forwarded request the
  proxy also sends the id upstream, so the `requests` record's `request_id` joins the two
  sources per request. The proxy's records carry the gateway's half of the same pre-handler
  wait: `accept_ms`, from its socket being accepted to it starting on the request (a
  socket's first request only), and `forward_ms`, from it starting on the request to
  sending it upstream — a slow spell's seconds show up in one of the two logs' fields or in
  neither, which is what names the waiting part.
  A forwarded record also carries `upstream_ms`, from sending the request upstream to the
  answer's headers coming back, and the Go API's own `queue_ms` and `app_ms`, read from that
  answer's `Server-Timing`, so one proxy record splits a request's time by itself.
  The proxy keeps the 20 slowest requests of at least one second from the last 7 days in
  `slowest-requests.json` beside its log, reloaded at start, and prints each one that enters
  that list as a warn-level `slow request` line, which `log_read` on the `proxy` source with
  `min_level` `warn` returns (`src/proxy/slow_requests.js`, hivecommons/hive#28839).
- **Auth outcome.** `auth` is `public` (a route that needs no sign-in), `ok` (admitted on a
  route that needs it), `failed` (credentials presented and refused) or `none` (no
  credentials on a route that needs them). The auth proxy's own records use the same
  vocabulary for its own gates, plus `session` (a mutation it deferred to the Go API's
  session check). Terminal traffic handled by the auth proxy itself, and the
  requests it refuses itself, are not in the `requests` source — they are in `proxy`
  (#26032); requests the nginx gateway refuses before they reach the container are in
  neither: terminal websocket sessions record as status `101` on handoff,
  `401` on a refusal the proxy answers itself, and `444` (nginx's close-without-response)
  when an upgrade to a path with no websocket is dropped. Recording keeps
  websocket upgrades and streamed responses working (the wrapped writer still flushes and
  hijacks).
- **Bounds.** Each source keeps at most 5 files of 10 MiB (`<source>.log` plus rotated
  `<source>-<UTC time>.log`) and nothing older than 7 days; the oldest file is removed when a
  bound is hit, checked on every rotation, on open and hourly. Files are `0600` and the
  directory `0700`, owned by the hive runtime user, so agent users cannot read them.
- **Availability.** `proxy` is not available on an image without the auth proxy (the hub
  image), and `litellm` is not available unless `governor.litellm.local_proxy` is on; both
  say why. A source that is available but has printed nothing yet reads as empty.
- **Failure.** If the directory cannot be used the output still goes where it went before and
  is simply not kept; nothing about start-up changes.

### Write

| Tool area | Endpoint(s) | Hive-side gate |
|---|---|---|
| nudge | `POST /api/kick/{agent}` → `GET /api/kick/{agent}/status` (`agent_nudge_status`) | `requireOwnerRole` |
| pause / resume / restart | `POST /api/pause/{agent}`, `/api/resume/{agent}`, `/api/restart/{agent}`, `/api/reset-restarts/{agent}` | `requireOwnerRole` |
| add / remove agent | `POST /api/agents`, `DELETE /api/agents/{name}` | `requireOwnerRole` |
| model / backend / effort | `POST /api/model/{agent}/{model}`, `/api/switch/{agent}/{backend}`, `/api/effort/{agent}/{effort}` | `requireOwnerRole` |
| agent interaction tier | `PUT /api/config/agent/{name}/general` | `requireOwnerRole`; `mode` validated, unrecognised values rejected not coerced |
| autonomy level | `PUT /api/packs/level`, `POST /api/packs/{level}/apply` | `requireOwnerRole`; level validated 1–6 |
| plan propose | `POST /api/plan/from-issue` | **deliberately not owner** — ioscan + ACMM L5 floor |
| plan approve / reject | `POST /api/plan/{epicID}/approve`, `.../reject` | `requireOwnerRole` |
| feature settings | `PUT /api/config/governor/features` | `requireOwnerRole`; pointer fields, nil means unchanged |
| merge settings | `PATCH /api/config/auto-merge` | `requireOwnerRole` on the read and the write; every list and map is a full replace, except `contributor_lane.workflow_fence_scope_repos` and `repo_required_checks`, which are per repository (`null` clears) |
| Let hive decide settings | `PUT /api/config/decisions/delegate` | `requireOwnerRole` on the read and the write; `repos` is a full replace, the op sends the merged map |
| code scanning sweep settings | `PUT /api/config/code-scanning` | `requireOwnerRole` on the read and the write; `repos` is a full replace, the op sends the merged map; the candidate is checked with the `hive.yaml` load checks before anything changes |
| repository pause / resume | `POST /api/repos/pause`, `/api/repos/resume` | `requireRepoPausePermission` → `canToggleRepoHold` |
| repository auto-merge switch | `POST /api/repos/auto-merge` | on: `requireOwnerRole`; off: `requireRepoPausePermission`; the preview's read of `GET /api/config/auto-merge` (`repo_auto_merge`) is `requireOwnerRole`, so the op is owner only; refused for a repository not in `project.repos`, and switching on refused below L6 |
| item hold | `POST /api/repos/{owner}/{repo}/items/{number}/hold` | `canToggleRepoHold` |
| refresh from GitHub | `POST /api/repos/rescan` | none beyond write access |
| accept triage | `POST /api/repos/{owner}/{repo}/items/{number}/accept-triage` | `canToggleRepoHold` |
| mark needs-human | `POST /api/review/pipeline/{owner}/{repo}/{number}/send-to-human` | `requireMergerOrOwnerRole`; needs a user |
| blocker re-check / hand-off / partial close | `POST /api/repos/{owner}/{repo}/items/{number}/blocker/{recheck,handoff,close-partial}` | `canToggleRepoHold`; needs a user |
| decide | `POST /api/repos/{owner}/{repo}/items/{number}/decision` | `canToggleRepoHold`; needs a user; `merge-now` / `queue-merge` refused client-side |
| let hive decide | `POST /api/repos/{owner}/{repo}/items/{number}/decide-delegated` → `GET` same path (`delegated_decision_status`) | `delegateDecisionEnabled`, `canToggleRepoHold`; needs a user; always `no_merge` |
| spend | `PUT /api/config/governor/budget`, `POST /api/config/governor/budget/reset`, `POST /api/budget-ignore` | `requireOwnerRole` |
| contributors | `PUT /api/contributors/{id}/trust`, `PUT /api/contributors/{id}/agent-role`, `PUT /api/contributors/{id}/agent-role-grants`, `POST /api/contributors/{id}/revoke`, `/requeue`, `DELETE /api/contributors/{id}` | `requireOwnerRole` except `/requeue`, which remains `requireContributorWrite` |
| contributor queue | `PUT /api/contribute/queue/order`, `POST /api/contribute/queue/hold`, `POST /api/contribute/queue/hold/clear` | `requireContributorWrite` (owner or read-write) in each handler; the `/api/contribute` prefix is exempt from `roleEnforcement`'s read-only block. The previews read `GET /api/contribute/queue?controls=1` behind the same gate |
| backup | `POST /api/backup` | `requireOwnerRole` |
| breaker | `POST /api/breaker/engage`, `/api/breaker/release` | `requireOwnerRole` |

**The gate is not uniform, and a client must not assume it is.** Two departures matter:

- **Plan proposal is deliberately ungated**, with a comment naming its audit item and its
  regression test (`TestF16PlanFromIssueStaysUngated`): it mints a *draft* epic whose children
  `decompose.go` withholds from `Ready()`, so proposing a plan releases no work, and gating it
  "would make planning owner-only end to end and break the contributor workflow." It has two
  other gates instead — `enforcePlanIssueBody` (ioscan; **422** on critical injection) and
  `planning.PlanningAllowedAtLevel` (**409** below L5, because the architect agent has no
  cadence until then). A client that treats every write as owner-gated will misreport both.
- **Repository pause and item holds** use `canToggleRepoHold`, which admits a verified owner
  *or* a GitHub user with live-checked write permission on that repository (cached, with a
  TTL). A token-bearing client passes on the owner branch, but the refusal text it may receive
  is not the owner gate's.

Five behaviours are worth stating at length, because a client that gets them wrong is worse
than no client.

**The nudge is asynchronous and answering 202 is the contract.** `SendKickAsync` keeps every
fast, deterministic precondition synchronous — unknown agent, paused, missing tmux session,
sandbox rejection still answer 400 — and moves the prompt wait and the typing to a background
goroutine behind an exactly-once in-flight guard. It is this way because of #5325: the
synchronous `SendKick` waited up to `inputPromptTimeout` (120 s) for the CLI's input prompt,
which exceeds a typical 60 s ingress idle timeout, so the proxy answered 504 while the wait
was still running — the prompt *was* typed, the session *did* run, and the operator had been
told it failed, so the natural retry delivered the work twice. A tool must report acceptance
as acceptance, poll `GET /api/kick/{agent}/status` for the outcome through `agent_nudge_status`, and surface the
`in-flight` answer as "already being delivered", never as a new delivery. The nudge write preview shows the prompt verbatim in its confirmation message and sends it as the existing JSON `prompt` body; it does not use the endpoint's empty-prompt auto-generation path, because there would be no verbatim text for the operator to confirm.

**Pause and resume must be rendered from the response's `state`, never from intent.**
`pauseToggleResponse` carries `changed` specifically to distinguish a real transition from a
no-op, and the reason is in the code: "pausing an already-paused agent used to return the same
undifferentiated success as a real pause, which let a dashboard with a stale belief silently
re-pause an agent the operator was trying to START (audit showed pause-pairs seconds apart
while the agent stayed paused indefinitely)." A conversational client is exactly that
stale-belief client — a model's summary of what it *intended* is the failure mode this field
was added to defeat.

**Plan approve and reject sit at the same trust level on purpose.** Both are owner-gated, per
Audit F16 (2026-08-13): "if approve is owner-only and reject is not, a read-write member can
undo an owner's approval at will — the gate is bypassed from the other side, and the two ends
of one state machine must sit at the same trust level." Approve releases the epic's children
through `Ready()` and calls `advanceApprovedPlanLease`, which can fail with **409 Conflict**;
reject re-gates the children and resets the run lease. Neither refusal should be retried.

**A capability change is the one write whose effects do not unwind.** See the mode-ladder
section above for the preview obligation it carries.

**The feature-settings PUT can switch off the input scanning described above.** Its body is a
struct of pointer fields, so a partial update is native and omitted fields are untouched — but
`IoscanEnabled` is one of them, alongside `ClaimsEnabled`, the checkpoint gates, and the
autonomy auto-promote/demote controls. A surface that can disable a protection is reachable by
the same conversation the protection exists to bound. The mitigation is disclosure: a preview
of a change that switches off a protection says so explicitly.

Phase 5 registers the fleet-level write operations under that contract:

- `fleet.autonomy_level` previews `PUT /api/packs/level`, names the target pack's agents and
  each agent's authority in operator terms, and discloses when the target level widens issue,
  pull request, push, or merge capability.
- `plan.propose`, `plan.approve`, and `plan.reject` wrap the existing plan proposal and review
  endpoints. Proposal is disclosed as draft-only; approval discloses that child work may be
  released; rejection discloses the re-gating and lease reset.
- `governor.feature_settings` wraps `PUT /api/config/governor/features`, preserves the
  endpoint's pointer-field partial update contract, and calls out protective toggles such as
  ioscan, claims, checkpoint gates, and autonomy automation before confirmation. It also takes
  write-back containment's three unsolicited knobs (`writebackMinLevel`,
  `writebackRequireLabels`, `writebackBackfill` for `writeback.unsolicited.*`), and discloses
  turning backfill on and turning the opt-in label requirement off, since each lets the hive
  write to more items it was not asked to touch, and any change to the level floor (which
  raises per-kind floors, never lowers them; 0 restores the default).
- `governor.general_settings` wraps `PUT /api/config/governor/general-advanced` (Settings →
  General: the eval interval, the loop pacing knobs, `governor.api_budget_pacing`, the default
  explain mode, the attribution trailer and `issues.write_for_floor_tier`). It sends only the fields that differ from the
  settings it read, refuses a field the endpoint's body does not have (a test compares the two),
  and its confirm guard refuses when a setting the change names moved after the preview.
- `governor.thresholds` and `governor.threshold_scaling` wrap
  `PUT /api/config/governor/thresholds` and `PUT /api/config/governor/threshold-scaling`, the
  mode ladder an owner setting up a new hive actually has to pick. Thresholds are the one
  governor write whose stated effect exceeds the fields it names: writing any threshold clears
  `governor.thresholds_source`, so the WHOLE set becomes operator-owned absolutes that repo-count
  scaling no longer multiplies (#4037), and the preview says so. Both previews name the direction
  of the change in operator terms — a lower effective threshold engages a busier mode at a
  shallower queue, which raises agent cadence and spend — because the number alone does not tell
  an owner what it buys.
- `project.issue_filter` and `sentinel.settings` wrap `PUT /api/config/governor/labels` and
  `PUT /api/config/governor/security` for the issue filter's and Sentinel's lists. Both
  endpoints replace a list they are sent, so each op takes `{add, remove, clear}` per list,
  reads the current values at preview, and sends the merged list. They reuse the
  `auto_merge.update` stale-preview check: each op's `ConfirmGuard` fingerprints the settings
  it read, so a change made between preview and confirm refuses the confirm
  (`ErrConfirmationStale`) instead of being overwritten. A change that admits more issues without triage, or
  that makes Sentinel flag fewer pull requests, is disclosed as widening, and the Sentinel
  disclosure names the pull requests that would no longer be held. `sentinel.settings` also
  takes `repo_sensitive_paths`, one repository's own list, which the endpoint takes per
  repository (`sentinel.repoSensitivePaths`, `null` clears), so the op sends only the
  repositories that change.
- `governor.label_driven` wraps `PUT /api/config/governor/repos` for label-driven approval
  (`labelDrivenApproval`: trusted bots, default approval labels, org-member trust; and
  `repoLabelDriven`: each repository's opt-in and own labels, `null` clears), the same
  pattern: `{add, remove, clear}` lists merged onto the values read at preview, a
  `ConfirmGuard` fingerprint, and a disclosure that names every bot, label, org-member trust or
  repository opt-in that lets more people release parked work. The endpoint leaves fields it
  is not sent alone, so the op sends only what changes.
- `governor.stage_labels` wraps `PUT /api/config/governor/labels` for the stale contributor PR
  settings (`governor.labels.stage.abandon_after`, `abandon_after_trusted`, `abandon_close_repos`), the first operation
  for any `governor.labels.stage.*` key. Same pattern: `abandon_close_repos` is an
  `{add, remove, clear}` list merged onto the value read at preview, a `ConfirmGuard`
  fingerprint, and a disclosure that names every repository where the hive may now close
  abandoned PRs. It also writes the person-PR takeover timer under
  `governor.labels.stage.adoption` (`person_after`, `person_grace`, and the `person_repos` /
  `person_human_repos` lists, merged the same way), disclosing every repository where the hive
  may now take over a person's PR. The `debounce` argument sets `governor.labels.stage.debounce`
  and previews how long a proposed stage must hold before an existing PR stage label moves.
  It sends only the keys it changes.
- `agent.cadences` and `writeback.kind_policy` wrap `PUT /api/config/agent/{name}/cadences` and
  `PUT /api/config/governor/features` (its `writebackKinds` field) for two settings that had no
  operation: one agent's per-mode cadences and the write-back gate's per-kind overrides. They use
  the same `ConfirmGuard` stale-preview check. The cadence endpoint claims operator ownership of
  every mode it is sent (`governor.cadence_owners`), so the op sends only the modes that change
  and its preview says each becomes operator-owned, which keeps a later pack apply from resetting
  it; a shorter cadence is disclosed as more spend. The Features endpoint replaces the whole
  `writebackKinds` map, so the op reads the current overrides and sends them all with the change
  merged in, and discloses a kind whose resolved policy (`writeback.Config.Policy`) would write at
  a lower level, without the opt-in label, or on items the hive did not author.
- `auto_merge.update` wraps `PATCH /api/config/auto-merge`, the endpoint behind the dashboard's
  merge settings. That endpoint replaces every list and map it is sent whole (`squash_only`,
  `require_current_base`, `human_merge_paths`, the native merge queue's repos and bases, the
  trusted-author and contributor-lane repos and labels), so a one-repository change sent as is
  would wipe the others. The op takes changes instead (`add`/`remove` per list, one repository's
  human-merge paths set or unset), reads the current settings through `settings_read` section
  `auto_merge` while previewing, and sends the merged whole value; the preview shows each change
  before and after. Its `ConfirmGuard` fingerprints the before-value of every field it sends, so
  a setting changed between preview and confirm refuses the confirm instead of being overwritten.
  The preview names each change that lets the hive merge more on its own (a lane turned on, a
  human-merge path removed, a repository added to an allow-list or an allow-list emptied, which
  means every repository). Both the read and the write are owner only at the endpoint, and the
  op merges nothing itself. `human_merge_pin_only` is set one repository at a time the same way
  (the whole exception for that repository, or `null` to remove it); turning one on or giving
  it more paths, kinds or trusted authors is named as widening.
- `github.settings` wraps `PUT /api/config/github` for the seven GitHub API budget numbers on
  Settings → Forge App (`api_reserve`, `api_critical`, `agent_reserve_floor`, `pr_detail_ttl_s`,
  `graphql_pr_batch_page_size`, `etag_cache_max_mb`, `etag_cache_max_entries`). Each of these
  seven is a pointer in the endpoint's body and an absent one is left alone, so the op sends
  only the named fields.
  The preview reads `settings_read` section `github_apps` for the before/after, its
  `ConfirmGuard` fingerprints the named fields so a stale preview is refused, and
  `ConfirmResult` reads them back. Lowering `api_reserve`, `api_critical` or
  `agent_reserve_floor` is disclosed as widening; raising an ETag cache bound states the extra
  memory. `agent_reserve_floor`, `pr_detail_ttl_s`, `graphql_pr_batch_page_size` and the ETag
  bounds apply live; `api_reserve` and `api_critical` are copied into the GitHub client when it
  is built, so they apply when the save rebuilds the client (a GitHub App hive, `reinit: ok` in
  the endpoint's answer) and otherwise at the next restart, and the preview says so. The
  endpoint's own validation is not repeated. A test in `pkg/dashboard` compares the op's field
  list with the handler's `githubAPISettings` by reflection and lists the fields the op leaves
  out: `agent_github_api_hourly_cap` has its own op, while `graphql_pr_batch`,
  `app_authored_prs` and `app_signed_commits` are not yet reachable from the admin MCP.
- `review.settings` wraps `PUT /api/config/review`, the endpoint behind Settings → Review Gate.
  Unlike the endpoints above, every field of its body is a pointer, so a partial update is
  native: the op sends only the fields the caller names and never reads the section to send it
  back whole, which would overwrite a concurrent dashboard edit. Sub-objects (`severity`,
  `backlog`, `reviewer_autoscale`, `contributor_prs`, `operator_approval_labels`, `own_threads`, `review_bots`) are changed field by field;
  for `verdict_labels` and `recommendations`, which the endpoint replaces whole, the preview
  shows every key the change clears. The preview reads `settings_read` section `review` for the
  before/after, and its `ConfirmGuard` fingerprints the named fields, so a stale preview is
  refused. The op refuses any field the endpoint does not read, listing the accepted ones, and a
  test in `pkg/dashboard` compares its field list with the handler's named body type
  (`reviewConfigPutBody`) by reflection, so neither can drift from the other. The endpoint's
  own validation is not repeated; its 400 reaches the caller as a hive refusal. The endpoint
  answers only `{"status":"updated"}`, so the op implements `ConfirmResult`, and
  `write_confirm` reads the named fields back and reports them as `after`.
- `advisor.settings`, `advisor.agent` and `advisor.roles` wrap the three endpoints behind the
  Advisor Lane panel (Settings → Features): `PUT /api/config/advisor` (the fleet block; every
  field is a pointer, so the op sends only the named fields), `PUT
  /api/config/advisor/agent/{name}` (one agent's override, which the endpoint replaces whole;
  the preview names each field the new override clears) and `PUT /api/config/advisor/roles`
  (the `model_roles` map, which the endpoint replaces whole; the op takes `set` and `remove`,
  reads the current map and sends it back with only those roles changed). Each preview reads
  `settings_read` section `advisor`, which is owner only like the endpoints, and each
  `ConfirmGuard` fingerprints what the preview read, so a change made on the dashboard in
  between refuses the confirm. Turning the advisor on for an agent, raising or removing its
  daily budget, or raising its blocker limit is named as widening; changing a role the advisor
  resolves is named as a possible cost change. A test in `pkg/dashboard` compares the ops'
  field list with the fleet body and `config.AdvisorOverride` by reflection. These ops change
  only settings: nothing reaches what the advisor says to an agent, which stays read-only
  (`advisor_records`). Each endpoint answers with the refreshed section, which `write_confirm`
  returns.
- `agent.settings` wraps `PUT /api/config/agent/{name}/general`, the endpoint behind the agent's
  General settings tab. The handler reads only the keys it is sent, so the op sends only the
  named fields. It offers the operator-intent fields (on/off, GitHub tier, on-demand, repository
  scope, replicas, continuous mode, contributor-first, labels and keywords) and refuses, with a
  pointer, the fields that decide what runs and how it is contained (`launchCmd`, `cliPinned`,
  `cliPinValue`, `sandboxEnabled`, `sandboxSubstrate`, `engine`, `role`, `promptSource`,
  `definitionSource`), plus `model` and `githubApiHourlyCap`, which have their own ops. Because the
  handler ignores a value of the wrong type, the op checks types and the `mode`,
  `restartStrategy` and `beadRole` values itself; the mode order comes from `crux/agentmode`. The
  preview reads `settings_read` section `agent`, names as widening each change that lets the
  agent do more or run more, and its `ConfirmGuard` fingerprints the named fields. A replica or
  review head is refused, because the handler saves the edit and then rebuilds the copy from its
  base. A test in `pkg/dashboard` parses the handler for the keys it reads and fails when a key
  is neither offered, refused nor listed as not offered.

The Activity monitor's row actions are registered as the `repository.rescan` and
`repository.item_*` operations, each sending the request the dashboard's button sends
(`stageTrackerActionRequest` in `tracker-actions.js`):

- `repository.rescan` ("Refresh from GitHub"), `repository.item_accept_triage`,
  `repository.item_needs_human` (a reason is required),
  `repository.item_blocker_recheck`, `repository.item_blocker_handoff` and
  `repository.item_blocker_close_partial`. Item hold is the existing
  `repository.item_hold`.
- `repository.item_decision` is the Decide menu: `approve`, `direction` (needs the text),
  `close-superseded`, `close-wontfix`, `close-read`, `close-issue`, `adopt`, `adopt-now`
  (`adopt` with `force`), `re-author` and `reroute` (`to`, default `any`). The merge answers
  `merge-now` and `queue-merge` are refused before any request; see the exclusions below.
- `repository.item_delegate` is "Let hive decide", with `prs` for an issue's nested pull
  requests and `rerun` for a stuck decision. It always sends `no_merge`, which makes the
  handler decide without the merger role: an approval the decider reaches is the
  `/lgtm` + `/approve` path, never an Approve review queued for auto-merge. Without it, a
  merger's delegated approval would be the excluded queue-automerge reached another way. The
  job runs in the background; `delegated_decision_status` reads its outcome.

Each item preview reads the item off the Activity monitor first and shows its kind, stage,
reason and decision question, so the confirm is against the state an operator would have
seen; an item not on the board is said to be so. The item kind (`type`) comes from the board
when the caller omits it. Decide, Let hive decide, the blocker actions and needs-human are
recorded as a person's decision, which is why they need the verified caller described in the
write contract: through the token path they would be recorded under the configured owner.

### Diagnostic reads

hivecommons/hive#11943 (child of #11941) adds read tools for the per-agent, per-run, health,
prompt and configuration evidence an operator otherwise collects with a shell. Each tool
(`pkg/adminmcp/tools_diag.go`) maps to one `GET /api/diag/...` route
(`pkg/dashboard/api_diag.go`, `api_diag_config.go`). The route calls the existing dashboard
endpoint through the mux as the caller, carrying only the user, role and verified-owner marker
that this hive's authentication set. So the wrapped endpoint's own role rule decides access,
and its response is left unchanged. Both read dispatchers (the in-hive provider in
`admin_mcp_diag.go` and the stdio binary in `cmd/hive-admin-mcp/diag.go`) call these routes
and nothing else. Neither applies `CapResult`. A refusal becomes the typed `ErrForbidden`
(JSON-RPC `-32003`) without the hive's response body.

| Tool | Route | Wraps | Gate |
|---|---|---|---|
| `agent_log_read` | `/api/diag/agents/{name}/log` | `/api/agents/{name}/log` | any authenticated role |
| `agent_kicks_list` | `/api/diag/agents/{name}/kicks` | `/api/agents/{name}/kicks` | any authenticated role |
| `agent_kick_read` | `/api/diag/agents/{name}/kicks/{id}` | `/api/agents/{name}/kicks/{id}` | any authenticated role |
| `kick_outcomes_read` | `/api/diag/kick-outcomes` | `/api/kick-outcomes` | any authenticated role; detail for owner/read-write |
| `run_log_read` | `/api/diag/runs/{key}/log` | `/api/runs/{key}/log` | `RoleRead`, in `handleRunLog` |
| `run_detail_read` | `/api/diag/runs/{key}/detail` | `/api/runs/{key}/detail` | any authenticated role; pane tails only for `paneTailViewer` |
| `health_deep_read` | `/api/diag/health` | `/api/health/deep` | public |
| `prompt_history_read` | `/api/diag/prompt-history` | `/api/prompt-history` | `RoleReadWrite`, in `handlePromptHistory` |
| `config_effective_read` | `/api/diag/config` | the merge `/api/config/provenance` computes | `requireOwnerRole` (owner plus the hive-set verified marker) |
| `sessions_list` | `/api/diag/sessions` | `/api/sessions` | any authenticated role; a private session only for its creator and owners (`canViewSession`) |
| `session_log_read` | `/api/diag/sessions/{id}/log` | `/api/sessions/{id}/log` | any authenticated role; `canViewSession`, so a hidden id is not found |

- **Text shape.** Plain-text sources come back as `diag_text`: `text`, `content_type`,
  `truncated`, `bytes_total` (the full size), `bytes_returned`, `max_bytes` (default 64 KiB,
  clamped to 128 KiB with `max_bytes_clamped`), `redactions`. Only the newest `max_bytes`
  plus a 16 KiB overlap is scrubbed. The overlap lets a private key cut by the window still be
  recognised. The text keeps its newest part and starts on a line boundary where one is near.
- **JSON shape.** JSON sources are scrubbed string by string. They come back under one key
  (`kicks`, `detail`, `health`) with `truncated` and `trimmed[]` (`field`, `unit`, `total`,
  `kept`). When the result would pass the cap, the oldest list entries and the oldest raw log
  bytes are dropped first. If that is still not enough, the value is replaced by the newest
  part of its JSON text (`<key>_json_tail`).
- **Prompt history.** Each entry's agent, trigger and prompt are scrubbed. A prompt over 8 KiB
  keeps its first 8 KiB and is flagged `cut` with `full_bytes`. Entries are kept newest first
  while the result fits, with `entries_total` and `cut_entries` reported.
- **Kick outcomes.** `kick_outcomes_read` (`api_diag_kick_outcomes.go`) adds the selections the
  endpoint has no parameter for: `role` reads the same per-agent list for every configured agent
  whose effective agent role matches (the configured role, or the agent name when unset), and
  `outcome` / `since` filter the selection by derived kind and outcome time. `counts` is a count
  per outcome kind for the selection, zero included, so an unproductive share is read without
  paging. Each agent in a role read is fetched through the same wrapped endpoint as the caller,
  so a read-only caller still gets only each agent's latest one-line summary; the role read does
  not invent a wider role rule. The quoted text stays redacted and capped and the result carries
  `untrusted_content`; no terminal log is read.
- **Inception sessions.** `sessions_list` returns the wrapped list under `response`, with the
  oldest sessions dropped first. `session_log_read` (`api_diag_sessions.go`) joins the
  endpoint's lines into one text, so it takes the plain-text shape and bounds, and adds
  `session` and `session_status`. Those two fields are set before the result is fitted, so
  they count against the cap. Neither tool widens the endpoint's visibility rule.
- **Configuration.** The effective configuration is the seed merged with the dashboard overlay
  by `config.MergeLayersYAML`, as provenance computes it. Every key of the effective
  configuration and of each raw layer is listed with `layer`: the tracked provenance layer,
  else the accepted overlay, else the seed (when no overlay was accepted, or for `github.*`
  when the GitHub ratchet fired), else `default`, else `unset`. `also_set_by` lists the lower
  layers it overrode. `provenance` adds the layer descriptions, overlay presence, rejection
  and reason (quoted YAML removed), the last-good fallback and identity issues.
- **Values.** A value is shown only for a key or environment name on the documented value
  list. That list is returned in the result as `value_list`. Every other key or name is
  `set` with `value_hidden: not_on_value_list`. An environment name the log-read secret rule
  claims is never shown, even if listed. A listed value is scrubbed and cut at 1 KiB. A URL
  with a login is withheld (`url_with_embedded_login`). Keys travel as values (`"key": ...`),
  never as map keys, so the outbound key mask never hides them. No hash or fingerprint of any
  value is returned. Keys are paged by size with `offset`/`next_offset`.
- **Verified owner, both transports.** Through the in-hive endpoint, `config_effective_read`
  is refused with `ErrOwnerUnverified` before any request unless `handleAdminMCP` saw the
  owner role with the verified marker that `authenticate` sets only for the dashboard token,
  the internal token or a verified owner session. `authenticate` deletes any inbound copy of
  the marker. Over stdio, the hive's own authentication of the configured token decides, and
  a 401/403 maps to the same typed error.

These tools add no scrubber category, so `bin/contributor-relay.js` is unchanged.

### Start records, crash traces and out-of-memory evidence

hivecommons/hive#11945 (child of #11941) records whether the hive crashed, was killed or ran
out of memory. An operator can then tell this without host access, through `log_read` and
`fleet_status`. Everything lives in `HIVE_OUTPUT_LOG_DIR` beside the #11944 sources. Files are
`0600` in a `0700` directory. There is no new mount, port, socket, host component or gateway
change. The start-up script's process launch, PIDs, signals and exit codes are unchanged.

- **Start records (`pkg/startrec`).** `cmd/hive` calls `startrec.Begin` right after it takes
  the singleton lock (`boot.beginStartRecord`). A duplicate process refused by the lock has
  therefore written nothing. Each start keeps its own record, `start-<id>.json`, so two
  processes that share the directory during a rolling upgrade never overwrite each other's
  record (#24215). `Begin` judges the newest other start whose run is still alive, or, with
  none alive, the newest other start's record, so a short-lived start that died cannot hide the
  run still serving (#24355). That run is `clean` or
  `self-upgrade-failed` if it closed its record. It is `overlapping` if it did not close and its
  `last_seen_alive` is within `StaleAfter` (two heartbeats plus 10 seconds) and it left no crash
  trace. Otherwise it is `not-closed`, and `unknown` if there is no record. An `overlapping` run
  is settled by the new start's heartbeat or close, which appends a second line once that run
  closes or goes stale. Any other record that closed or went stale without a verdict (the start
  that would have judged it died first) gets a line of its own after the new start's line.
  `Begin` removes records of other runs that have closed or gone stale,
  and the pre-#24215 shared `start-current.json` after reading it. `Begin` then appends one
  slog-shaped line for itself, plus one per unjudged earlier run, to `starts.log` (kept to the
  newest 200 lines) and writes the new run's
  record. A heartbeat refreshes
  `last_seen_alive` and the memory reading every 30 seconds. The record is closed `clean` from
  the cleanup stack, pushed just after the lock. Because the stack runs last in, first out, the
  close runs after `runLoop` has persisted state and the later cleanups have run. The
  self-upgrade failure path closes it `self-upgrade-failed` before its `os.Exit`. Other
  `os.Exit` paths leave it open and read as `not-closed`. Writes are atomic (temporary file
  and rename). The clock, directory and memory reader are injected, so tests use a fake clock.
  A helper process killed with SIGKILL proves `not-closed`.
- **Start identifier.** `startrec.NewID` makes 8 hex characters. The single helper
  `withStartID` adds it as `start` to both hive logger constructors, the early JSON logger
  and the file logger. Every `hive` line of one run can therefore be selected with `include`.
- **Crash traces.** `Begin` creates `crash-<UTC start time>.log`, writes a JSON header line
  that names the start, and passes it to `debug.SetCrashOutput`. The Go runtime then also
  writes an unrecovered panic or fatal error there, one file per start. When the next start
  begins, files that hold only their header are removed. The last 10 traces are kept, and
  each is cut to 1 MiB. The previous start's line reports `crash_trace`. A SIGKILL or
  out-of-memory kill runs no code, so it leaves no trace. The tests crash a re-executed test
  helper; production has no crash-on-demand path.
- **Out-of-memory evidence.** `dashboard.readMemoryEvidence` reads the container's own memory
  controller under a test seam root (`/sys/fs/cgroup`). On cgroup v2 it reads `memory.max`,
  `memory.current` and the `oom_kill` count in `memory.events`. On cgroup v1 it reads
  `memory/memory.limit_in_bytes`, `usage_in_bytes` and the `oom_kill` line of `oom_control`.
  `collectSystemResources` adds `memLimit` (`N MiB`, `unlimited` or `unknown`),
  `memLimitBytes` and `oomKillCount` to `systemResources`. The existing fields, which the web
  UI reads, are unchanged. The heartbeat stores the same reading in the start record. The
  count is lost when the container restarts with a new cgroup, so the next start reports the
  last reading as `previous.memory`.
- **Reads.** `starts` and `crash` are `logread` output-dir sources. They are read, bounded
  (128 KiB per call, below the 256 KiB `CapResult` cap) and scrubbed like the other sources.
  Their text is untrusted result data. They and the new status fields carry no credential
  material, and their field names avoid credential words.

These sources add no scrubber category, so `bin/contributor-relay.js` is unchanged. No
dashboard route is added.

## Deliberately absent, and why

Recording the reason matters as much as recording the exclusion. A bare "out of scope" reads,
a year later, as either an oversight or a prohibition, and a reader cannot tell which. Three of
these are mechanical — the operation cannot work through this credential or this transport —
and the rest are judgments that a future reader is entitled to revisit.

**These reasons are a runtime artifact, not just documentation.** An operator who asks the
surface for one of these operations is told why it is unavailable, in these terms, at the moment
they ask, and is told which kind of refusal it is: impossible, judged against, or merely switched
off. Two consequences follow. The reasons here and the reasons the binary gives must stay in
step, which is worth a test rather than a convention — the same discipline `logscrub` already
applies to its category set. And for a judgment, the refusal points the operator at this
project's issue tracker, because disagreeing with a recorded reason is a legitimate response to
reading one; for a mechanical exclusion it says what would have to change instead, since an
issue asking for it as stated could not be granted.

There is a third reason the refusal has to carry its argument, beyond courtesy to the operator.
Several of these exclusions can be approximated by combining operations that *are* available —
an assistant told only "no" may clear a hold or approve a plan to reach the effect it was denied.
A refusal that explains the line is what discourages routing around it, and the surface says
explicitly not to.

**Cannot work**

- **`POST /api/self-upgrade`.** hive.upgrade covers a Podman/Quadlet hive whose host bridge is installed: there the host applies the upgrade, and version_read reports the outcome once the hive is back. On every other deployment the upgrade restarts the process serving the API the request arrived on, so the call severs its own connection and cannot report its outcome. The operator would be unable to distinguish a successful upgrade from a failed one.
  (Off Podman it also needs the spoke's own dashboard token to prove itself to the hub,
  which is a separate matter.)
- **`POST /api/contribute/invite`.** `handleContributeInvite` resolves the caller's identity
  server-side via `resolveViewerUsername` and requires *that user's* contributor profile to
  hold a `trusted`, `merger` or `advisor` tier — `inviteTrustTiers`. Authority here is derived
  from who the caller is, not from the owner role, and there is no owner override. A
  credential carrying no personal identity gets 401. Every other contributor operation is an
  ordinary `requireOwnerRole` write and is in scope.
- **`access.update`** (granting, changing or revoking a hive user's role). The admin MCP has
  no operation that changes who may sign in to a hive, or with what role. On a hub-linked
  hive that list is stored on the hub, whose Manage Access endpoints accept only a signed-in
  hub user who owns the hive, not the hive itself; the hive holds a copy that the hub sends
  by heartbeat, so change access on the hub's Manage Access screen (the settings_read
  section authorized_users returns the link in manage_access_url). On a standalone hive the
  list is the hive's own dashboard.authorized_users, which an owner changes under Access
  allowlist in the dashboard settings. What would have to change: for a
  hub-linked hive, a hub route that accepts an access change from the hive on behalf of an owner
  the hive verified, or a hub-issued credential scoped to access changes on one hive; for a
  standalone hive, a registered write operation for `dashboard.authorized_users`. Any of these
  would cap grants at `merger` and leave owner grants, changes to the caller's own role and
  removal of the last owner to those screens
  ([#21660](https://github.com/hivecommons/hive/issues/21660)).
- **Fan-out across hives.** Exactly one hive is active at a time by design, so an all-hives
  mode would contradict the surface rather than extend it.

**Blast radius**

- **`POST /api/prs/{owner}/{repo}/{number}/queue-automerge`.** The only available action that
  directly causes a merge into real code, and the one a preview cannot meaningfully soften: a
  capability change previews as "these agents gain this authority", whereas this is "this pull
  request, merged, now". Worth revisiting if a preview can be made to show the diff and the
  checks being merged.
- **POST /api/repos/{owner}/{repo}/items/{number}/decision with merge-now or queue-merge.**
  The Activity monitor's "Merge PR…" and "Approve and let hive merge" answers are
  the queue-automerge exclusion in another form: one merges at once, the other queues the
  merge. repository.item_decision refuses both, and repository.item_delegate sends no_merge so
  a delegated approval never queues one either.
- **`PUT /api/config/agent/{name}/prompt`.** The kick hazard made permanent. Kick text reaches
  the CLI once and is confirmed verbatim for that reason; a prompt reaches it on *every*
  future kick, and Hive does not scan that path either. Verbatim confirmation is a reasonable
  guard for one string and a weak one for a standing instruction. Model, backend, effort and
  interaction tier are all in scope; only the prompt text is not.
- **`POST /api/release-channel`.** Changes which code the hive runs at its next upgrade. The
  effect is deferred and invisible at the moment of the change, so a preview can say nothing
  useful about it.
- **Knowledge writes** (`POST /api/knowledge/create`, `PUT /api/knowledge/{layer}/{slug}`,
  the document, vault, git-source and subscription families). Agents read knowledge when they
  are handed work, so a write changes fleet behaviour with nothing in any fleet or agent view
  showing that it happened — the only such write adjacent to this surface whose effect is both
  durable and unobservable through the rest of it. Knowledge **reads** are in scope.

**By construction**

- **Anything that issues, rotates, reads back or exchanges a credential**:
  `GET /api/auth/token`, the `claude-auth` / `copilot-auth` / `gh-user-auth` families,
  `POST /api/contribute/reissue-token`, `POST /api/agents/{name}/login-code`. The surface
  exists to hand Hive state to a language model, and credential material is the one class of
  content that must never reach one. There is no version of this design in which these belong.
  The one `claude-auth` route in scope is `GET /api/claude-auth/status`, read by
  `claude_auth_status`, which answers only the auth mode and whether one is configured.

**Shape**

- **Purely presentational endpoints** — themes, branding, sidebar layout, leaderboard styling,
  banner dismissal. They have no meaning in a conversation.
- **Any tool taking a path, URL, or method as an argument.** The allowlist is the design: Hive
  redacts per handler, so an unvetted endpoint is an unvetted redaction story.
- **Unregistered write operations.** Admin MCP writes are limited to registered WriteOp
  implementations; do not approximate an unavailable write by combining other operations.

**Switched off until the write contract exists**

- **Writes before phase 3.** Admin MCP phases 1 and 2 are read-only; write tools arrive only
  after the preview and confirmation contract is implemented in phase 3.

## Known gap: attribution

**Narrowed for the dashboard endpoint.** A confirmed write over the HTTP endpoint now runs as
the caller the hive verified (see the write contract), so a session or hub-proxied caller's
write is audited under their own login. What follows still holds for the dashboard token —
the stdio binary, and an HTTP client that authenticates with the token — whose writes are
the token holder's by definition.

`requestUser` resolves the acting user from `X-Hive-User`, falling back to `"local"` only when
that header is empty. The bearer-token middleware fills the header with the owner identity
(`verifiedOwnerUser`), so a token-authenticated write never reaches that fallback. Because this
client is forbidden from asserting an identity, every write it makes is audited as the
configured owner's login when `dashboard.authorized_users` names an owner, and as `owner`
otherwise — the same as any other token-authenticated caller, including `hivectl` and the SPA on
a self-hosted spoke.

So `GET /api/audit` will show *that* an agent was paused and *when*, but not that an assistant
mediated it. An operator reconstructing a timeline cannot separate conversational actions from
dashboard ones. Under a configured owner, an assistant-mediated write is recorded under a real
person's login.

**This was decided, not overlooked.** #8697 settled it: accepted as a recorded limitation, and
the write contract will not carry a client-identity record. Three reasons, in the order they
matter:

- The token holder is already the accountable party on this path — possession of the dashboard
  token *is* the identity, per `authenticate`. A client-supplied name adds nothing to
  accountability, because anyone holding the token can put whatever they like in it.
- What is actually wanted is **diagnosis**, not attribution: "was this the assistant or a
  person?". That does not need to be unforgeable, and conflating the two is how a trivially
  spoofable field ends up being treated as proof.
- It is not specific to this surface. `hivectl`, `curl` and the SPA on a self-hosted hive all
  audit as the same owner identity too. If recording the calling client is worth doing, it is worth doing for
  all of them — which makes it its own change, recording the caller as a *claim* rather than an
  identity, not a rider on this one.

The alternative that is genuinely closed off is sending an identity header: `authenticate`
strips inbound copies before auth, and on any deployment where it did not, doing so would be
forgery.

## Relationship to `hivectl`

`src/pkg/hivectl/client.go` is already a Go client for this API: it validates the base URL
(http/https only), joins paths against a trimmed base, and attaches
`Authorization: Bearer <token>`. The **stdio** transport uses it rather than carrying a second
copy — there is no reason for two clients in one repository to disagree about how a Hive is
addressed, and a change to that (a new auth path, a base-URL quirk on a GHE deployment) should
land once. The endpoint does not need it: served by the hub, it reaches the same state
in-process.

The difference is upstream of the transport. `hivectl` is driven by an operator typing a
command; the admin MCP is driven by a model proposing one. That single difference is the
origin of every extra control in this design — the preview-and-confirm step, the verbatim
prompt confirmation, the outbound scrub, the mask labelling, and the read-only default.
