# Task-scoped MCP

Hive serves the Phase 1 task MCP endpoint on the dashboard mux at `POST /api/contribute/mcp`, under the existing contributor API prefix. The transport is streamable HTTP JSON-RPC 2.0 and is read-only.

Phase 1 was for hub-launched agents only. Hive injects the endpoint through agent `connections` as the `hive-task` MCP server so existing `connectionMCPFlags` launch handling can pass it to supported CLIs. Today the only supported CLI is Claude Code: a launch on any other backend is not given the server. Agents on an inference backend or a configured model gateway run the claude CLI, so they have it too.

Scope resolution accepts `task_id`, `repo`, and `number` from the `X-Hive-Task-ID` header, tool arguments, then URL query parameters in that order. The per-launch `hive-task` URI carries those query parameters plus a per-launch `token` (see "Hub-launched scoping" below); it never carries the dashboard auth token. Dashboard lookup first checks active contributor relay connections for backward compatibility, then falls through to the agent manager's active hub-launched agents. The active-launch entry supplies the agent, repo, launch generation, and started-at timestamp; until the manager has a stable issue/bead id for a launch, Hive derives the task id deterministically as `<agent>:<repo>#<number>:<generation>`.

Hub-launched kick prompts include one short pointer for the agents that have the server: call `context_bundle` on `hive-task` first instead of re-reading the issue/PR and CI from scratch. An agent gets the pointer only when both of these hold:

- It launches as Claude Code (see above). The scheduler asks the agent runtime which backend the agent launches on, so an agent that provider rotation moved to another backend is judged by the backend it runs on, not the one in its config.
- The hive can mint the launch token the endpoint requires, which needs a dashboard token (see "Hub-launched scoping"). Without one the endpoint refuses every agent call.

Every other agent keeps the old prompt text: an agent on any other backend, and every agent on a hive without a dashboard token.

This is the **agent-facing** MCP surface. An operator-facing admin MCP — hive-wide,
read/write, authenticated with the dashboard token, served both as its own endpoint and as a
stdio `cmd/` binary — is designed separately in [admin-mcp.md](admin-mcp.md). Do not extend this
endpoint to serve operators: the two have opposite scope, direction, credential and consumer,
and the operator surface deliberately adds no authenticated write path to the hub.

The tools are:

- `task_context()` for the scoped assignment, labels, lease age, hold and level gates, standby tier/lane policy, and PR-template policy slots.
- `related_work()` returns cache-backed open or recently merged issues and pull requests in the scoped repo when they cite the leased issue, overlap known changed-file metadata, or are tagged as duplicate-sweep candidates. The default recency window is `hub.task_mcp_related_work_recency_days` with the built-in default from `config.DefaultTaskMCPRelatedWorkRecencyDays`.
- `ci_health()` returns per-check cache-backed health from the dashboard snapshot: default-branch state, open-PR failure counts, last-green SHA slots, and cache staleness. The checks listed are the ones required for the task's repository (its `auto_merge.repos` override when it has one, otherwise the global `auto_merge.required_checks`), plus any check failing on its open PRs. Prow/tide approval waits such as missing `lgtm` or `approve` are normalized to `pending`, not failing.
- `context_bundle()` for backends that prefer one call. Without arguments it returns the Phase 1 trio (`task_context`, `related_work`, `ci_health`) byte-for-byte compatible with existing callers. Phase 3 adds an optional `include: [...]` argument so callers can opt in to `repo_conventions`, `dependencies`, `history`, and `knowledge` without increasing the default response cap.

Prompt-injection handling is structural: issue and PR text is only returned inside a fixed-schema `data` field. Tool descriptions and other free-text metadata never interpolate served GitHub text. Answers are scoped to the active task repo, capped, paginated, and read from Hive state/caches only; request handling must not call GitHub.

## Phase 2: lease-scoped remote contributors

Remote contributor relays can opt in with `task_mcp.remote_enabled: true`. When a task is assigned, the hub mints an HMAC-signed lease bearer bound to the assignment tuple: task id, contributor session identity, repository, issue/PR number, and the run stage present on the lease at mint time. Unstaged leases leave the token stage empty. The lease token is stored by hash next to the task lease, along with the minted stage, so releasing, expiring, yanking, completing, or failing the task revokes MCP access with the same lifecycle as task ownership.

The token is minted once and never re-sent, so its lifetime follows the task lease instead of a clock of its own. The lease starts with a 30-minute window and every accepted `task_progress` renews it; the token is accepted for as long as that lease record is unexpired and still holds this token's id and hash, which is what keeps the task MCP reachable for a task that runs longer than one window. The token's own `expires_at` is only a hard upper bound, 24 hours after assignment (`config.DefaultTaskMCPLaunchTokenTTL`, the value hub-launched tokens default to; `task_mcp.launch_token_ttl` does not change it for lease tokens). Past that bound the token is refused even while the lease is still being renewed; before it the token is refused as soon as the lease is released, expires unrenewed, is recorded again, or has a newer token minted for it. A lease token therefore never outlives its lease. A task still running at the bound keeps its lease but loses its task MCP; the reference relay ends a task after `HIVE_ABSOLUTE_TASK_DEADLINE_MS` (4 hours by default), so only a relay set to work one task for more than a day reaches it. The `mcp.expires_at` a relay receives in `task_assign` (below) is this upper bound, not the end of the current lease window: it does not move when the lease is renewed, and the token can stop working before it.

`task_assign` now has an optional `mcp` block:

```json
{
  "mcp": {
    "url": "https://hive.example/api/contribute/mcp",
    "token": "hive_mcp_v1.…",
    "expires_at": "2026-09-22T15:00:00Z"
  }
}
```

`mcp.url` is always an address of the assigning hive itself, because the relay sends the lease bearer to it. It is `dashboard.public_url` when that is set, otherwise the `hub.dashboard_url` of a hive whose hub link is on (`hub.enabled: true`). `hub.url` names the hosted hub the hive reports to, not the hive itself, and has a default on every hive, so it is never used. A `hub.dashboard_url` left on a hive whose hub link is off is ignored as stale. A hive with no address left sends no `mcp` block and mints no lease bearer: the contributor works the task without the task MCP, and the hive logs `task_assign carries no mcp block` at info level for each such task. Set `dashboard.public_url` to an origin contributors can reach to hand the task MCP out.

The relay writes that block as the standard `mcpServers` JSON shape (`hive_task`) in its contributor config directory and as `.mcp.json` in the launched agent working directory. The token is not written to the debug task file. Existing dashboard/contribute authorization still works; the lease bearer is an additional remote credential and is accepted only while the server-side lease record still matches its id, hash, task, repo, contributor identity, stage, and expiry.

All tools resolve scope from the lease when a lease bearer is used. A request for another task, repository, or number returns a typed refusal inside the fixed-schema `data` field instead of serving cross-task content, and the hub logs the lease id, tool, and requested repo. A staged token is valid only while the live lease remains in the same stage; once a run advances or resets, using the older stage's token returns `stage_mismatch` and records an audit entry. Unstaged lease tokens keep the previous cross-task-only behavior. Calls are rate-limited per lease; `task_mcp.lease_rate_limit_per_minute` defaults to `config.DefaultTaskMCPLeaseRateLimitPerMinute`.

## Hub-launched scoping

Hub-launched agents do not receive the dashboard auth token (#8348). The boot hands the agent manager the bare endpoint URL, always on the local dashboard port (`http://localhost:<dashboard.port>`) because agents run beside the dashboard, and a minter; at every launch the manager asks the minter for a lease token bound to that launch's scope - the deterministic task id (which embeds the launch generation), the repository, and the agent name as the identity - and appends it as the `token` query parameter of the `hive-task` URI. The token is signed with the same secret the remote-contributor lease tokens use and expires after `task_mcp.launch_token_ttl` (default `config.DefaultTaskMCPLaunchTokenTTL`).

The endpoint accepts a launch token only while the agent manager still reports that exact launch as active, so no separate revocation record is needed: when the launch ends or the agent relaunches under a new generation, the token stops matching and is refused. Scope resolves from the token's claims exactly as for remote leases - a call for another task, repository, or number gets the same typed `outside_lease_scope` refusal, and calls are rate-limited per token. The dashboard token itself is still accepted on the endpoint, but only for the dashboard's own UI calls; it is never placed in an agent's environment, launch flags, or MCP configuration.

## Phase 3 tools

Phase 3 keeps the same read-only, cache/state-only invariant: request handling does not call GitHub. All served issue, pull request, and knowledge text remains inside fixed-schema `data` fields.

| Tool | Scope | Data schema | Notes |
| --- | --- | --- | --- |
| `repo_conventions(repo)` | Active task repo only | `{repo, source, conventions:[{slug, layer, source, data:{title, body}}]}` | Reads per-repo knowledge-store facts of kind `conventions`, chosen by type or tag rather than by their text; see [Knowledge matching and bodies](#knowledge-matching-and-bodies). Missing data returns `source: "none"` and an empty list. Defaults may be derived at knowledge-index time from cached `AGENTS.md` and `.github/CODEOWNERS`; human-authored knowledge facts override derived entries. This deliberately does **not** read `hive.yaml`, because multiple spokes can serve one repository while `hive.yaml` is per-spoke. |
| `dependencies(task_id)` | Active task bead/issue only | `{task_id, blocked_by:[{id,title}], blocks:[{id,title}], suggested_plan:[{id,title}]}` | Reads bead `depends_on` edges plus the approved/draft plan children carried in bead metadata. Results are capped by `hub.task_mcp_dependencies_limit` / `config.DefaultTaskMCPDependenciesLimit`. |
| `history(repo, path?, number?)` | Active task repo only | `{items:[{kind, repo, number, state, url, updated_at, merged_at, reasons, files, data:{title, body}}]}` | Returns recent merged PRs or closed issues from existing dashboard caches when they touch the same files or cite the issue thread. It uses the related-work recency window and is capped by `hub.task_mcp_history_limit` / `config.DefaultTaskMCPHistoryLimit`. |
| `knowledge(query)` | Active task repo only | `{items:[{repo, slug, layer, confidence, tags, data:{title, body}}]}` | Performs read-only knowledge-store search and filters results to the leased task repo; see [Knowledge matching and bodies](#knowledge-matching-and-bodies). Upstream lease narrowing supplies the repo set; this tool only consumes the snapshot scope. Results are capped by `hub.task_mcp_knowledge_limit` / `config.DefaultTaskMCPKnowledgeLimit`. |

`context_bundle({include:[...]})` accepts any tool names from the table. Omitting `include` preserves the Phase 1 trio; specifying it requests exactly those bundle slots.

### Knowledge matching and bodies

`knowledge` and `repo_conventions` serve a fact only when it is approved and tagged `repo:<owner/name>` for exactly the task's repository. That rule runs before the result limit.

- **Query.** With a `query`, the knowledge store's own search decides what is relevant: its hits for the repository are results, so a query can be several words and can match text anywhere in a page. A fact whose title, first 200 characters or tags contain the query text itself is a result too, and those come first: the store scores a page as a whole and caps its hits per store, so it can miss a long page that says a word once. Without a `query` the tool lists the repository's facts.
- **Conventions.** `repo_conventions` picks a fact by its type (`conventions`) or by a `kind:conventions` or `conventions` tag, never by the words in it, and its limit counts convention facts only.
- **Bodies.** Both tools return the complete body of a fact, read by slug, instead of the 200-character snippet a listing carries. `knowledge` cuts a body longer than `taskmcp.MaxTextBytes` (16 KiB) on a character boundary and ends it with `[... truncated by hive: knowledge body is N bytes, cap is 16384 ...]`.
- **Same slug in two stores.** A slug can exist in more than one knowledge store, so the page read for the body must pass the same rules as the listed fact: approved, this repository and, for `repo_conventions`, still a convention. When it does not, the listed fact is served with the snippet instead.


## Token-delta measurement

Phase 1 measures the token delta on `context_bundle()`, not on each individual tool. For one real lane over a week, record the assignment prompt tokens before the measured hub-launched kick-prompt pointer above and after replacing stuffed context with that pointer. Compare the median per-task prompt-token count and keep the lane, backend, model, and date range with the measurement so Phase 2 can judge whether remote-contributor wiring is worth the added lease-auth surface.

The per-agent flag `agents.<name>.task_mcp.drop_stuffed_context: true` enables the replacement only for an agent that gets the pointer (see above). For any other agent the flag is ignored and the lists stay complete, because that agent has no server to read the missing context from. With the flag active, `${ISSUE_LIST}`, `${PR_LIST}`, and `${MERGE_ELIGIBLE}` keep their caps but render as `repo#N` refs only, and the pointer tells agents that `context_bundle` / `related_work` is the source of truth for titles, labels, age, annotations, and related context. Scheduler kick logs include `full_bytes` and `elided_bytes`; record the post-change week-long lane measurement in this section once one lane has run with the flag enabled.

### First live measurement (2026-09-22)

Spoke `hive-hosted-hosted-kubestellar-console-4vkt` (kubestellar/console, 6 repos), image `edge` @ `ecba67e`, backend `copilot`. Kick prompts were read back from `GET /api/config/agent/{name}` (`prompt` = last kick) and the bundle from a live `tools/call context_bundle`. Bytes/4 is used as the token estimate.

| Item | Bytes | ≈ tokens |
|---|---|---|
| `## Task context MCP` pointer (additive, every hub kick) | 215 | 54 |
| `context_bundle` result for `quality:kubestellar/console#0:1` (task_context + related_work + ci_health) | 845 | 169 |
| Stuffed `ACTIONABLE ISSUES` + `ACTIONABLE PRs` + `MERGE-ELIGIBLE` in the scanner kick (0 issues, 1 PR, 0 eligible) | ≈190 | ≈48 |
| One stuffed PR line / one stuffed issue line | 152 / ≈100 | 38 / ≈25 |
| Whole scanner kick / whole sec-check kick | 12168 / 10185 | 3042 / 2546 |

Reading: today the pointer is **additive** (`addTaskMCPPointer` appends; `${ISSUE_LIST}`/`${PR_LIST}` still render), so on a quiet spoke the delta is negative (+54 tokens per kick, +169 per bundle call, against ≈48 tokens of stuffed lists). The stuffed lists only break even against pointer+bundle at roughly 6–9 queue lines, and only once the stuffed sections are actually dropped when a task MCP URL is set. That conditional-drop is the follow-up (#8261); the MCP path itself is verified end-to-end (tools/list 200, scoped bundle, refusal for non-matching generations, all seven tools answering).

This spoke ran `copilot`. When it was measured the pointer was added to every hub kick; it is now sent only to agents that have the `hive-task` connection (see above), so a `copilot` agent's kick no longer carries those 215 bytes.
