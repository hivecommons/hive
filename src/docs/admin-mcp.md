# Admin MCP

The admin MCP lets you run a hive by conversation from any MCP client, such as
Claude Code or omp. You can ask about fleet status, agents, leases, plans,
spend and audit history. When writes are switched on, you can also make
changes, such as pausing an agent, approving a plan or changing a budget. Every
write takes a two-step confirmation.

It is available on the `v6` line only.

To list hives across a hub, or to make a small set of writes on a hosted hive
from one hub session, use the [Hub MCP](hub-mcp.md).

**On this page:** [Quick start](#quick-start) ·
[Authentication](#authentication) · [Connect your client](#connect-your-client) ·
[HTTP endpoint](#http-endpoint) · [Stdio binary](#stdio-binary) ·
[Several hives](#several-hives) · [Tools](#tools) · [Writes](#writes) ·
[Troubleshooting](#troubleshooting)

## Two ways to connect

| Transport              | Where it runs                               | Use it when                                                                                                      |
| ---------------------- | ------------------------------------------- | ---------------------------------------------------------------------------------------------------------------- |
| **HTTP** (recommended) | `POST /api/admin/mcp` on the dashboard      | Your client accepts a plain JSON-RPC HTTP endpoint. Add one entry per hive.                                      |
| **Stdio**              | the `hive-admin-mcp` binary on your machine | Your client cannot use the HTTP endpoint, or you want one entry for several hives (`select_hive` is stdio-only). |

Use HTTP whenever your client supports it. The running hub serves the HTTP tool
catalogue, so it never drifts and there is nothing to rebuild after an upgrade.
The stdio binary has the catalogue compiled in, so you must re-extract or
rebuild it after each hub upgrade.

## Quick start

1. **Find out which credential your hive takes** (see [Authentication](#authentication)).
   A hive hosted by the hub takes **your GitHub token**, and you act as yourself.
   A self-hosted hive takes its **dashboard token**, which acts as the owner.
2. **Pick a transport** (HTTP if your client supports it) and paste the
   matching config from [Connect your client](#connect-your-client).
3. **Run one tool.** Ask the client to call `hive_status`. If you get a JSON
   status summary back, you are connected.

## Authentication

How the hive is deployed decides which credential works, not the client. The
endpoint accepts whatever the dashboard accepts:

| Your hive                                                             | Credential                                              | Header                                    | You act as                                           |
| --------------------------------------------------------------------- | ------------------------------------------------------- | ----------------------------------------- | ---------------------------------------------------- |
| Hosted by the hub (`https://<hive>.hive.hivecommons.dev`)             | Your GitHub token                                       | `Authorization: Bearer <GitHub token>`    | Yourself, at your role on that hive                  |
| Self-hosted, `dashboard.auth_token` set, no `authorized_users`        | The dashboard token                                     | `Authorization: Bearer <dashboard token>` | The owner (the configured owner's login, or `owner`) |
| Self-hosted spoke with an `authorized_users` allowlist (direct-route) | Your per-user session from `hivectl --server URL login` | `Cookie: hive_session=<session>`          | Yourself, at your allowlist role                     |

### Hosted by the hub: your GitHub token

- **How it is checked.** The hub asks GitHub who the token belongs to
  (`GET /user`, cached for five minutes). It lets you in only if your login has
  a role on that hive. It then passes your login and role to the hive, so your
  reads, your writes and the audit log are all yours.
- **Which token to use.** The token only proves who you are. Give the MCP a
  **fine-grained token with no repository permissions**
  (<https://github.com/settings/personal-access-tokens/new>), not your everyday
  `gh` login, which can usually push code.
- **Where to keep it.** Keep it in a file only you can read, and have the client
  read that file at connect time, so the token never sits in the client's
  config.
- `gh auth token` also works, but it sends that broader token to the hub on
  every connection.

### Self-hosted: the dashboard token

The dashboard token is `HIVE_DASHBOARD_TOKEN` or `dashboard.auth_token`. See
[Generating and rotating `HIVE_DASHBOARD_TOKEN`](env-vars.md#generating-and-rotating-hive_dashboard_token).

**The dashboard token is the owner credential.** Anyone holding it acts as the
hive's owner, with no personal identity. That is why a spoke with an allowlist
refuses it. Use it only on a self-hosted hive you run.

### Allowlist spokes: a per-user session

These spokes accept only a per-user session. Send it the same way
[`hivectl`](hivectl.md#credentials) does, as a `Cookie` header. This path is not
yet verified with an MCP client.

## Connect your client

Replace the addresses below with your own hive's or dashboard's.

### Claude Code

**Hosted by the hub.** Put the server in `~/.claude.json` or a project
`.mcp.json` with a `headersHelper`: a command Claude Code runs at connect time
to produce the headers. In this example the fine-grained token is kept in
`~/.config/hive/github-mcp-token` (mode `0600`):

```json
{
  "mcpServers": {
    "hive": {
      "type": "http",
      "url": "https://<hive>.hive.hivecommons.dev/api/admin/mcp",
      "headersHelper": "printf '{\"Authorization\":\"Bearer %s\"}' \"$(cat ~/.config/hive/github-mcp-token)\""
    }
  }
}
```

To use your `gh` login instead, replace the `cat …` with `gh auth token`.

**Self-hosted, with the dashboard token.** From the command line:

```bash
claude mcp add --transport http hive http://127.0.0.1:3001/api/admin/mcp \
  --header "Authorization: Bearer $HIVE_DASHBOARD_TOKEN"
```

Or in an MCP JSON config, such as a project `.mcp.json`:

```json
{
  "mcpServers": {
    "hive": {
      "type": "http",
      "url": "http://127.0.0.1:3001/api/admin/mcp",
      "headers": { "Authorization": "Bearer <dashboard token>" }
    }
  }
}
```

### omp

omp has its own config paths. It reads `~/.omp/agent/mcp.json` (user scope) or
`.omp/mcp.json` (one project), and reads a root `.mcp.json` only as a fallback.

Keep the token out of the file. Use either an environment variable, such as
`${HIVE_DASHBOARD_TOKEN}`, or a `!command` header value, which omp runs at
connect time.

**Hosted by the hub, with your GitHub token:**

```json
{
  "mcpServers": {
    "hive-admin": {
      "type": "http",
      "url": "https://<hive>.hive.hivecommons.dev/api/admin/mcp",
      "headers": { "Authorization": "!printf 'Bearer %s' \"$(cat ~/.config/hive/github-mcp-token)\"" }
    }
  }
}
```

**Self-hosted, with the dashboard token:**

```json
{
  "mcpServers": {
    "hive-admin": {
      "type": "http",
      "url": "http://127.0.0.1:3001/api/admin/mcp",
      "headers": { "Authorization": "Bearer ${HIVE_DASHBOARD_TOKEN}" }
    }
  }
}
```

Or read the token from a stdio roster file with a `!command`:

```json
"headers": { "Authorization": "!jq -r '\"Bearer \" + (.[] | select(.name==\"local\").token)' /path/to/hives.json" }
```

**Verified.** omp 18.8.9 works against the stateless endpoint: `hive_status`,
`issues_by_band` and `prs_by_band` all returned data.

- The hub answers `notifications/initialized` with `200` and
  `{"jsonrpc":"2.0","result":{}}` rather than a bare `202`, which omp accepts.
- `GET` returns `405`, and omp turns off its optional SSE listener without an
  error.

### Other HTTP clients

The endpoint is stateless (see [HTTP endpoint](#http-endpoint)). A strict
streamable-HTTP client that insists on SSE or a session id may refuse it. If you
have not checked your client, try HTTP first, and fall back to stdio if it is
refused.

### Stdio clients

First get the binary onto the host (see [Getting the binary](#getting-the-binary)).
Then:

```json
{
  "mcpServers": {
    "hive-admin": {
      "command": "/usr/local/bin/hive-admin-mcp",
      "env": {
        "HIVE_ADMIN_MCP_HIVES": "[{\"name\":\"prod\",\"address\":\"http://127.0.0.1:3001\",\"token\":\"<dashboard token>\"}]"
      }
    }
  }
}
```

The same with the Claude Code command line:

```bash
claude mcp add hive-admin \
  --env HIVE_ADMIN_MCP_HIVES='[{"name":"prod","address":"http://127.0.0.1:3001","token":"<dashboard token>"}]' \
  -- /usr/local/bin/hive-admin-mcp
```

## HTTP endpoint

`POST /api/admin/mcp` is always registered on v6. There is no flag to turn it
on.

- **Protocol:** stateless JSON-RPC 2.0. One request per POST, no SSE, no
  session id. `GET` returns 405.
- **Ping and notifications:** `ping` is answered with an empty result. A
  notification (any `notifications/...` method) is acknowledged with `200` and
  `{"jsonrpc":"2.0","result":{}}`, never with an error.
- **Size:** request bodies are capped at 64 KiB.
- **Credential:** as in [Authentication](#authentication). Send
  `Authorization: Bearer` with your GitHub token (hosted by the hub) or the
  dashboard token (self-hosted), or a `Cookie` session on an allowlist spoke. A
  `?token=` query parameter is rejected. A spoke with an `authorized_users`
  allowlist refuses the dashboard token.
- **Identity headers:** do not send `X-Hive-User`, `X-Hive-Role` or
  `X-Hive-Owner-Role-Verified`. The hive strips them; your identity comes only
  from the credential.

## Stdio binary

### Getting the binary

The image carries the binary at `/usr/local/share/hive/hive-admin-mcp`. There is
no separate release artifact today. Copy it out of the container:

```bash
podman create --name hive-admin-mcp-extract ghcr.io/hivecommons/hive:edge
podman cp hive-admin-mcp-extract:/usr/local/share/hive/hive-admin-mcp ~/.local/bin/hive-admin-mcp
podman rm hive-admin-mcp-extract
```

Use the image tag for the hive's own release line: `:edge` for v6 (today's v6
publishing channel), `:stable` once v6 is promoted to stable, and so on. The
binary warns when its build differs from the hub's, so matching lines keep them
agreeing on the protocol.

Or build it from a checkout of the `v6` branch:
`cd src && go build -o hive-admin-mcp ./cmd/hive-admin-mcp`.

### Keeping it current

The tool catalogue is compiled into the binary, so re-extract or rebuild it
after each hub upgrade. (HTTP has no such step.) Three places show which build
you have:

- `version_read` shows the binary's own `stdio_build` and a `skew` flag next to
  the hub build.
- `initialize` reports `serverInfo.version` as `<version>+<short sha>`.
- Over HTTP, `version_read` returns the last stdio build the hub saw
  (`last_seen_stdio_build`) and when (`last_seen_stdio_at`), alongside
  `hub_build`.

**How the hub records the stdio build.** The binary sends
`User-Agent: hive-admin-mcp/<version>+<short sha>` on every hub request (the
same value as `serverInfo.version`), instead of hivectl's `hivectl/0.1`.

- The hub records the build, and when it saw it, from that header on the REST
  paths the binary's read tools call (`GET /api/version`, `GET /api/status` and
  `GET /api/status/summary`) and on HTTP admin MCP read tool calls
  (`/api/admin/mcp`).
- Only a well-formed `hive-admin-mcp/<version>+<7–40 hex short sha|unknown>` of
  at most 64 bytes is recorded. Any other User-Agent (browsers, `curl`, the
  regular `hivectl` CLI's default `hivectl/0.1`) is ignored and never overwrites
  a recorded sighting.
- The dashboard shows it in the Version menu under **Stdio client**, next to the
  hub build, with a warning badge (`⚠ build skew`) when the short SHAs differ.

### Skew notice

The binary also tells the agent when it is out of step with the hub, so a stale
binary no longer fails tools with no hint.

- **When it checks:** at startup it fetches `/api/version` from the active hive
  (3-second timeout), and again whenever `select_hive` switches hives.
- **What it says:** when its short SHA differs from the hub's, it builds a
  one-line notice that names both SHAs and points here: re-extract or rebuild
  the binary as described in [Getting the binary](#getting-the-binary).
- **Where it appears:**
  - **`initialize`:** if skew is found at startup, the notice is sent as the
    server `instructions`, which MCP clients put into the agent's context.
    Instructions are fixed at `initialize`, so skew found after `select_hive`
    shows up only in errors.
  - **Tool errors:** the notice is added to errors the binary raises itself
    (`unsupported admin MCP read tool`, `unknown tool`) and to hub 404s on read
    tools. Other errors are not changed.
- **When it stays quiet:** there is no notice when either SHA is `unknown`, when
  the hub cannot be reached, or when the builds match. Errors are then exactly
  as before.

Binaries built before this notice existed cannot warn, so keep re-extracting or
rebuilding after each hub upgrade.

### Environment variables

| Variable                       | Required | Meaning                                                                                                                                                                                                    |
| ------------------------------ | -------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `HIVE_ADMIN_MCP_HIVES`         | Yes      | JSON array of `{"name","address","token"}`. All three fields are required and names must be unique. The binary exits with an error otherwise.                                                              |
| `HIVE_ADMIN_MCP_ACTIVE`        | No       | Name of the hive active at start. Defaults to the first entry; an unknown name is an error.                                                                                                                |
| `HIVE_ADMIN_MCP_ENABLE_WRITES` | No       | `1`, `true`, `yes` or `on` turns write tools on. Anything else leaves them off. On the stdio binary this is the only switch.                                                                               |
| `HIVE_ADMIN_MCP_PENDING_FILE`  | No       | Where pending write confirmations are stored. Default on stdio: `<user config dir>/hive/admin-mcp-pending-confirmations.json`. Default on the HTTP endpoint: `/data/admin-mcp-pending-confirmations.json`. |

The dashboard process also reads `HIVE_ADMIN_MCP_ENABLE_WRITES` and
`HIVE_ADMIN_MCP_PENDING_FILE` for the HTTP endpoint. There,
`HIVE_ADMIN_MCP_ENABLE_WRITES` is only the default: once the owner uses the
Settings → Channels switch (`admin_mcp.writes_enabled`), the switch decides. See
[Writes](#writes).

## Several hives

- **HTTP:** the endpoint is the scope. Add one client entry per hive.
- **Stdio:** one binary holds a roster of hives and acts on one active hive at a
  time. To switch, ask the assistant to call `select_hive` with a roster name.
  There is no fan-out across hives.

`select_hive` first checks the hive with `GET /api/status/summary`, and switches
only if that succeeds. If it fails, it tells you whether the host is
unreachable, the token is wrong, or the spoke refuses the shared token.

Pending write confirmations are bound to the hive name they were created on.
Confirming one while a different hive is active fails.

## Tools

Read tools take an optional `limit` (default 20, maximum 50). Text results are
capped at 256 KiB.

**Status and version**

| Tool                           | Returns                                                                                                                                          |
| ------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------ |
| `hive_status`                  | Hive status summary (includes reduced `governor.producer_hold` summary `{engaged, until, saved_count}` while Drain mode is engaged)              |
| `fleet_status`                 | Fleet state, including reduced `governor.producer_hold` summary `{engaged, until, saved_count}` while Drain mode is engaged, memory limit and out-of-memory kills (see note 1) |
| `version_read`                 | Running build from `/api/version` (see note 2)                                                                                                   |
| `claude_auth_status`           | Claude auth mode (`long-lived token` or `dashboard sign-in`); no token                                                                           |
| `autonomy_readiness`           | Autonomy readiness                                                                                                                               |
| `acmm_evaluation_read`          | Dashboard ACMM criteria by repository, with the evaluation timestamp, pass status and recommend/skip reasons; optional `repo` and `refresh` |
| `spend_read`                   | Spend and budget; with `hours` or `since`/`until`, tokens and $ per agent over that window (see [Spend by agent](#spend-by-agent-over-a-window)) |
| `launch_cost_read`             | Cost per issue and PR, as on the Cost card (see [Cost by work item](#cost-by-work-item)); optional `ref`, `offset`                               |
| `pr_models_read`               | PRs by model, as on the Governor card: outcomes, rework and effectiveness rank per model, or the verdict summary (see note 8); optional `window`, `view`                         |
| `contributor_model_stats_read` | Contributor run stats by model: runs, verified-PR share, failure rate; optional `days` (0-365, default 7)                                        |
| `effective_models_read`        | Operations → Most effective models: hive-agent or contributor PRs, coverage (see note 8); optional `window`, `filter`                            |
| `github_api_usage`             | GitHub API budget and who is spending it (see note 7); optional `limit`                                                                          |
| `budget_pace_read`             | Budget pace (actual against expected spend, projected exhaustion) and the pace offload recommendation; advice only, `acting` is always `false` (see [Budget pace offload](agent-configuration.md#budget-pace-offload)) |

**Agents, runs and plans**

| Tool                 | Returns                           |
| -------------------- | --------------------------------- |
| `agents_list`        | Agents                            |
| `runs_list`          | Runs                              |
| `leases_list`        | Leases                            |
| `claims_list`        | Issue claims                      |
| `plans_list`         | Plans                             |
| `contributors_list`  | Contributors                      |
| `agent_nudge_status` | Outcome of a nudge; needs `agent` |

**Issues, pull requests and the Activity monitor**

| Tool                        | Returns                                                                                                                                                                                                                     |
| --------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `issues_by_band`            | Issues grouped by band; optional `repo`, `band`, `card_band`, `card_group`, `stale`, `held`, `offset`; each row carries its Overview card fields (`card_*`); an issue churn row lists its pull requests in `card_churn_prs` |
| `prs_by_band`               | Pull requests grouped by band; optional `repo`, `band`, `card_band`, `card_group`, `stale`, `held`, `offset`; each row carries its Overview card fields (`card_*`)                                                          |
| `merged_prs_read`           | PRs this hive saw merge over a window, from the merged ledger (see [Merged pull requests](#merged-pull-requests)); optional `since`, `repo`, `merged_by`, `approved`, `offset`                                              |
| `stage_tracker_read`        | The Activity monitor (see note 3)                                                                                                                                                                                           |
| `delegated_decision_status` | Status and outcome of the latest "Let hive decide" on one item; needs `owner`, `repo`, `number`                                                                                                                             |
| `review_queue`              | The your-turn items (the dashboard inbox's N plus M), parked issues included, in `inbox_rank` order, each with its verb, reason code and reason; optional `repo`, `offset`                                                  |
| `contributor_queue`         | The contributor ready-work queue as the Operations card shows it (see note 6); optional `withheld`, `offset`                                                                                                                |

**Settings, knowledge and advice**

| Tool                      | Returns                                                                                                                                                                                                                 |
| ------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `settings_read`           | A dashboard Settings view, read through the endpoint the Settings page uses, as the caller; optional `section` (default `governor`) and `agent` for the per-agent sections. See [Settings sections](#settings-sections) |
| `knowledge_read`          | Knowledge entries                                                                                                                                                                                                       |
| `hive_advisor`            | Hive advice                                                                                                                                                                                                             |
| `advisor_records`         | Advisor records                                                                                                                                                                                                         |
| `governor_setup_proposal` | Proposed governor setup: each setting with a reason, and the write operation and args that apply it                                                                                                                     |
| `audit_log`               | Audit entries; optional `repo`, `number`, `action`, `since`, `contributor`, `sensitive`, which search every retained audit file before the cap (see [Audit filters and item history](#audit-filters-and-item-history))  |
| `item_history_read`       | Everything the hive recorded about one issue or PR, open or closed; needs `repo`, `number` (see [Item history](#item-history))                                                                                          |

**Skins**

| Tool             | Returns                                                                                                                                                                    |
| ---------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `skins_list`     | The skin catalogue through the public `GET /api/skins`: built-in and installed skins with swatches, digests, the hive's default look and the viewer-choice policy; optional `surface` |
| `skins_get`      | One full skin document (built-in `hive/<id>` or installed `owner/slug[@version]`) as canonical JSON with its digest, so it can be inspected, remixed or exported; needs `skin`; over HTTP only |
| `skins_validate` | Validates one skin document without storing it: coded plain-language problems with fixes, or ok plus the digest; needs `document` (see [Skins](#skins))                     |

**Logs**

| Tool          | Returns                                                                                     |
| ------------- | ------------------------------------------------------------------------------------------- |
| `log_sources` | The log sources this hive can read, each marked available or not with a reason (see note 4) |
| `log_read`    | The hive's own log, or another `log_sources` source (see note 5). Needs the read-write role |

**Feedback**

| Tool                      | Returns                                                                                     |
| ------------------------- | ------------------------------------------------------------------------------------------- |
| `feedback_report_prepare` | A prepared bug report or feature request, with nothing stored: the diagnostics values, the redacted report and a prefilled GitHub link (see [Feedback reports](#feedback-reports)) |

**Notes**

1. **`fleet_status`:** `systemResources` also carries the container's memory
   limit (`memLimit`, `unlimited` when none is set, with `memLimitBytes`) and
   out-of-memory kill count (`oomKillCount`). See
   [Start records, crash traces and out-of-memory evidence](#start-records-crash-traces-and-out-of-memory-evidence).
2. **`version_read`:** returns `hash` and `short` (the running commit),
   `branch`, `channel`, `commitsBehind` and `behind`.
   - Over stdio it also returns `stdio_build` (`version`, `sha`, `short`,
     `branch`) and `skew` (true when the stdio and hub short SHAs are both known
     and differ).
   - Over HTTP it also returns `last_seen_stdio_build` and `last_seen_stdio_at`
     alongside `hub_build`.
3. **`stage_tracker_read`:** returns the items with their stage, reason, what
   they wait on, decision question and options, linked pull requests and issues,
   blocker and hold, plus `stages[]` with a count per stage. An issue row whose
   last contributor relay ended with no pull request and no verdict carries
   `last_idle` (`text`, `reason`, `contributor`, `at`) while the completion
   cooldown that task booked is still running: the clause the dashboard row's
   tooltip shows. A PR row the Sentinel flagged carries `sentinel_alert` and
   `sentinel_reason`; `sentinel_notice` is also true when the finding is an
   informational notice for a trusted author (no alert label, not a merge
   gate), so a blocking alert and a notice can be told apart in both views.
   - Filters (all optional): `repo`, `kind`, `number`, `q` (the monitor's search
     box), `stage`, `needs_human`, `on_hold`, `waiting_on_you`, and the rest of
     the monitor's toolbar: `stages` (stage chips), `labels`, `author_kind`,
     `filed_by`, `needs_attention`, `starred` (your own stars), `your_turn`,
     `decisions` and `age` (Since).
     They test one item at a time: a pull request the monitor draws on its
     issue's row is an item of its own here.
   - `opened_since` keeps items opened since an RFC 3339 time or within a
     duration (`24h`, `7d`). `sort` is `furthest` (the default), `progress`,
     `waiting`, `newest`, `number`, `finisher` or `column` (with `column`), and
     `dir` reverses it. `sort: newest` with `opened_since: 24h` lists what is new.
   - `group` (`repo` or `contributor`) keeps each group's items together,
     largest group first, and adds `groups[]` with the count and the
     needs-attention count of each.
   - Each item has `created_at`, `first_commit_at` (pull requests) and
     `stage_chip`, the one stage chip it is in.
   - `view` is `summary` or `full`; `recent` adds the items merged or closed in
     the last 30 minutes (for a longer window, `merged_prs_read`); `offset`
     pages.
   - Before the monitor has built its first snapshot, it answers with a
     `board_unavailable` refusal rather than an empty board. Retry shortly.
4. **`log_sources`:** `hive` is the default. The others are `proxy`,
   `hive-output`, `litellm` and `requests` (see
   [design/admin-mcp.md](design/admin-mcp.md#output-and-request-log-sources)),
   and `starts` and `crash` (see
   [below](#start-records-crash-traces-and-out-of-memory-evidence)), and
   `contributor-console` (see
   [Contributor console diagnostics](#contributor-console-diagnostics)).
5. **`log_read`:** returns the newest matching lines, oldest first, scrubbed.
   - Optional: `source`, `lines` (default 100, max 1000), `since`/`until`
     (RFC 3339 with offset), `min_level`, `include`, `exclude`, `cursor`.
   - With `source: contributor-console`, also `contributor`, `instance`,
     `session` and `task`.
   - Not capped by `limit`. See
     [design/admin-mcp.md](design/admin-mcp.md#log-read).
6. **`contributor_queue`:** reads `GET /api/contribute/queue`, the request
   the Operations card (Contribute → Operations → Contributor Queue) makes,
   so its rows are the card's rows in the card's order: pinned issues first
   in pinned order, then the default order, held issues last with `held` and
   `held_reason`. Each row carries its `position`.
   - Anyone who can read the card can read this; the GET is public.
   - `withheld: true` adds `withheld[]`, the candidates the queue keeps out,
     each with the gate that refused it, and `withheld_total`. That list is
     bounded by the hive's own queue limit, not by `limit`.
   - `offset` pages the rows past `limit`, with `next_offset`.
   - If you have label interests on the hive, matching rows float to the
     front, as the card shows them to you.
   - To change the queue, see [Contributor queue](#contributor-queue).
7. **`github_api_usage`:** reads `GET /api/gh-rate-limits`, the endpoint
   behind the dashboard's GitHub API card: the core bucket, the API budget
   mode and its last day of conserve and critical stretches, the burn rate and
   when it runs the budget down, the calls that cost the most, the same hour
   summed per caller, the per-agent caps and the ETag cache.
   - It needs what the endpoint needs: a signed-in caller, with no role floor.
   - Reading it spends no core API call.
   - See [GitHub API usage](#github-api-usage) for how to read the answer.
8. **`pr_models_read`, `contributor_model_stats_read` and
   `effective_models_read`:** read the endpoints the dashboard reads for model
   effectiveness, and return their answer unchanged:
   - `GET /api/governor/pr-models` (Governor → PRs by model);
   - `GET /api/contribute/run-stats/models` (the contributor run stats by
     model);
   - `GET /api/contribute/effective-models` (Operations → Most effective
     models).

   Arguments:
   - `window` is `7d` (default), `30d` or `all`.
   - `days` is 0-365 (default 7), and 0 reads every recorded run.
   - `filter` (`pr_models_read`, both views, and `effective_models_read`) is `all` (default), `hive` or
     `contributor`, the panel's All work / Hive agents / Contributor relays
     chips:
     - `hive` keeps the PRs the hive's own agents opened, which have no
       contributor runs; `agent` keeps one of those agents;
     - `contributor` keeps only the PRs a verified contributor run produced.
   - `view` (`pr_models_read` only) is `detailed` (default, the full card
     payload) or `summary`: the verdict summary the Governor card shows by
     default, one row per model and setup with a Good / Mixed / Poor / Not
     enough data verdict, a one-line reason and at most five numbers. It
     depends on `window`, `filter` and `agent` only and is the same answer as the dashboard card
     and Operations > Most effective models (`docs/model-rankings.md`,
     "Verdicts"). `limit` and `offset` then page `rows`.

   Any other `window`, `days`, `filter` or `view` value is refused with its reason;
   the endpoints themselves would quietly use their default.

   Paging:
   - `limit` caps the per-model rows: `buckets`, `models`, or `insufficient`
     for `effective_models_read`, whose `ranked` list is short and always
     returned whole.
   - `offset` skips rows, so a list longer than the cap of 50 can be read
     page by page.
   - A cut answer says so in `_admin_mcp`, gives the full count as
     `<field>_total`, and gives `next_offset` when more rows follow.

   Other notes:
   - `effective_models_read` also returns `coverage`. It says how far back the
     hive's stored attributed PR history is complete (`closed_prs_since`) and
     whether PR or run history is partial for the window, so an `all` answer
     is not mistaken for lifetime totals.
   - None of them carries cost: `spend_read` has spend by model.

**Meta tools**

- `exclusion_catalogue` lists what the admin MCP will never do, and why.
- `refuse_operation` explains the refusal for a named operation.

Write tools (`write_preview`, `write_confirm`) are always listed. When writes
are off, or not available to the caller, their `metadata.preview.enabled` is
`false` with a note saying why, and a call is refused. On stdio, `select_hive`
is also available.

### Settings sections

`settings_read` reaches every view the Settings dialog shows.

- It takes a section name, never a path.
- Each section is the endpoint that Settings tab reads, so the answer matches
  the page for the same caller. A section that spans several blocks (PR
  notifications) nests each endpoint's answer under its block name and omits
  one the caller's role may not read. Most sections need a verified owner, as
  the tabs do.
- Secret values are never returned. Settings name the environment variable,
  file or header that supplies a secret, and the answer is scrubbed like every
  other read.
- It takes no `limit`. A section is returned whole, however many agents or
  entries it lists, bounded only by the 256 KiB text cap.

The sections:

- **Global settings:** `governor` (the default: modes, thresholds, labels,
  repos, budget, notifications, health, sensing, logging, security, features,
  hub, LiteLLM, watchdog, trajectory, classifier, release sentinel), `project`,
  `github_apps`, `authorized_users`, `dashboard`, `channels`, `escalation`,
  `auto_merge`, `review`, `scanner`, `convergence`, `sla`, `triggers`, `advisor`,
  `advisory`, `replan`, `decisions_delegate`, `code_scanning`,
  `question_autoclose`, `question_autoclose_schedule`,
  `fleet_report`, `work_source`, `project_observability`, `general_advanced`,
  `cadence_scope`, `threshold_scaling`, `backup`, `bob`, `inference_auth`,
  `gateways`, `backends`, `variables`, `write_surface`, `stat_sources`,
  `reference_repos`, `prompt_sources`, `review_feedback_rules`,
  `review_feedback_retry`, `parent_autoclose`, `skills` (the Settings → Skills
  registry: each `/data/skills` file with its parsed metadata and whether the
  loader accepts it, plus `skills.default` and each agent's skills).
- **Knowledge:** `knowledge_pipeline`, `knowledge_connectors`,
  `knowledge_connectors_status`, `knowledge_agent_scopes`, `knowledge_public`.
- **Panels the tabs load:** `producer_hold` (Drain mode state: `engaged`,
  `until`, `reason`, `saved_count`, `set_by`, `set_at`, `producers`, and
  `exempt`),
  `upstream_watch`, `linear_agent`,
  `compliance_status`, `classifier_stats`, `watchdog_activity`,
  `model_preference` (who is offered contributor work first: the groups, the
  waiting workers with their model and group, the items kept for one of them,
  and the last 50 hand-outs; group 1 is the most preferred, 0 is a model in no
  group).
- **PR notifications:** `pr_notifications` spans the three endpoints the
  panel reads and nests each answer: `events` (the hive-wide switch and
  tuning, owner only), `prefs` (your own per-event channels, repo, stage,
  author and author-kind filters, and the email digest) and `follows` (the PRs
  you watch). A part your role cannot read is omitted with `<key>_omitted`
  saying why, as the panel shows only the blocks that role may see.
- **One agent** (needs `agent`): `agent`, `agent_prompt`, `agent_variables`.
  Prompt history is `prompt_history_read`.

Not reachable:

- the raw configuration download and the full export, because they carry
  credentials (`config_effective_read` is the vetted view of the effective
  configuration and its provenance);
- an agent's export bundle (the `agent` and `agent_prompt` sections hold it);
- the GitHub webhook setup card, which probes the GitHub App's hook
  permissions live on every read (webhook verification and health are in
  `/api/status`);
- the theme and sidebar, which are purely presentational.

A test fails when the dashboard serves a new `GET /api/config` route that is
neither a section nor one of these exclusions.

Access (who may sign in, and with what role) is read-only in the admin MCP.
On a hub-linked hive it is changed on the hub's **Manage Access** screen, and
the `authorized_users` section says so in `managed_note` and links to it in
`manage_access_url`. A standalone hive returns neither; an owner changes its
`dashboard.authorized_users` under **Access allowlist** in the dashboard
settings. There is no write
operation for access: `exclusion_catalogue` lists `access.update` and says why,
and `refuse_operation` with `operation: "access.update"` returns the same reason.

### GitHub API usage

`github_api_usage` answers "why does this hive keep running out of GitHub API
calls?", "when will it run out at this pace?" and "did it run low in the last
day?". It returns what the dashboard shows on the GitHub API card, the top-bar
GitHub API chip and under Debug → GitHub API budget, plus the last hour summed
per caller.

The tool reads `GET /api/gh-rate-limits?usage=1`, the dashboard's own endpoint,
as the caller. That endpoint asks for a signed-in caller and nothing more, and
the tool adds no role floor of its own.

**It spends no core API call.** The hive makes one `GET /rate_limit`, which
GitHub does not charge to any bucket. Everything else in the answer is the
hive's own in-memory count of the requests it made in the last hour.

| Field                 | What it holds                                                                                                                                 |
| --------------------- | --------------------------------------------------------------------------------------------------------------------------------------------- |
| `core`                | The core REST bucket: `limit`, `remaining`, `reset`, `observed_at` (when the hive last saw that reading) and `reset_in_seconds`               |
| `api_budget`          | `mode`, `since`, `skipped_steps`, `recent` (the last day's stretches), and the `reserve`, `critical` and `agent_reserve_floor` thresholds     |
| `projection`          | The burn, and when it reaches each threshold before the reset (see **Reading the projection**). `null` with `projection_reason`               |
| `top_consumers`       | The most charged rows, one per caller, method and endpoint: `requests`, `charged`, `not_modified`, `rate_limited`, `last_status`, `last_seen` |
| `top_consumers_total` | How many such rows the hour holds. When it is more than `limit`, `top_consumers_truncated` is `true`                                          |
| `by_caller`           | The same hour summed per caller: `requests`, `charged`, `not_modified`, `rate_limited`. Never cut by `limit`                                  |
| `window_totals`       | The whole hour summed. `by_caller` adds up to it                                                                                              |
| `agent_caps`          | The fleet cap, and each agent's proxy cap, where the cap comes from, and its calls in the current hour                                        |
| `etag_cache`          | `hits`, `misses`, `entries`, and the fill level (`bytes`, `max_bytes`, `max_entries`, `evictions`)                                            |
| `graphql`, `search`   | The other two buckets: `limit`, `remaining`, `reset`                                                                                          |
| `window_seconds`      | How far back the counts look: `3600`, one hour                                                                                                |

`limit` (default 20, maximum 50) sets how many `top_consumers` rows come back.
It does not cut `by_caller` or `window_totals`.

**Reading the counts**

- `requests` is every request a caller made.
- `charged` is the requests GitHub billed: every answer except a `304` and
  `GET /rate_limit`. This is what spends the budget.
- `not_modified` is the conditional requests GitHub answered `304`. They are
  free. A caller with many requests and few charged is polling cheaply.
- `rate_limited` is the answers refused because a limit was used up.
- A row on `/graphql` is charged to the GraphQL bucket, not to core.

**Reading the callers**

- `agent:<name>` is an agent, going through the hive's GitHub proxy.
- `hive:<name>` is one of the hive's own sweeps or steps, such as
  `hive:eval_cycle`. See
  [the sweep names](operator-reference/sweeps-and-operations.md#github-api-budget-governor).
- Plain `hive` is what none of those names cover.

Start with `by_caller`. A caller that spreads its calls over many endpoints
can be small in `top_consumers` and still be the biggest spender.

**Reading the projection**

`projection` carries `core.remaining` forward at the current pace
([#23151](https://github.com/hivecommons/hive/issues/23151)):

- `burn_per_min` is the charged core calls per minute over `burn_span_s` (the
  last 10 minutes), from every caller that spends the hive's own bucket,
  `agent:*` proxy calls included. `basis` says so in words. Pacing's own
  `burn_per_min` leaves agent calls out, so the two can differ.
- `calls_to_conserve` and `calls_to_critical` are the calls left before
  `remaining` drops below `reserve` and `critical`.
- `conserve_at`, `critical_at` and `exhausted_at` are set only when the pace
  reaches that point **before** `core.reset`. `lasts_until_reset` is `true`
  when none of them does and calls are left.
- `top_burners` names up to five callers spending the most in the same span,
  each with `per_min`.

It works whether or not API budget pacing is on. While there is nothing to
project from (no rate-limit reading, a window that has already reset, or
under 5 minutes of recorded calls after a start), `projection` is `null` and
`projection_reason` says why.

`api_budget.recent` answers "did we run low in the last day?": one entry per
conserve or critical stretch in the last 24 hours, newest first, with
`entered`, `left` (`null` while it is still the mode), `duration_s` and
`remaining` when it began. It is held in memory, so it is empty after a
restart.

See [Burn rate and projected run-out](operator-reference/runtime-and-quota.md#burn-rate-and-projected-run-out).

**The budget modes**

| Mode       | When                                                    | What the hive does                                                                  |
| ---------- | ------------------------------------------------------- | ----------------------------------------------------------------------------------- |
| `normal`   | `core.remaining` is at or above `reserve` (default 800) | Everything runs                                                                     |
| `conserve` | `core.remaining` is below `reserve`                     | Skips the optional sweeps and slows the eval loop. Merging and unsticking still run |
| `critical` | `core.remaining` is below `critical` (default 250)      | Also skips the unstick steps, and slows the eval loop further                       |

- `skipped_steps` names what the last cycle left out.
- The hive leaves `conserve` or `critical` once `remaining` is 100 calls above
  the threshold, or when the bucket resets.
- Below `agent_reserve_floor` (default 400) the proxy refuses agent reads,
  whatever each agent's own cap says.

See [GitHub API quota](operator-reference/runtime-and-quota.md#github-api-quota)
for the caps and the floor, and
[GitHub API budget governor](operator-reference/sweeps-and-operations.md#github-api-budget-governor)
for the modes.

**An older hive.** A hive built before this tool answers with `usage_view`
`false`, its fixed ten `top_consumers`, and a `note` saying that `by_caller`,
`window_totals`, `agent_caps` and `window_seconds` are missing. A hive built
before the projection answers `projection: null` with a `projection_reason`
asking to upgrade it, and no `api_budget.recent`. Upgrade the hive for the
full answer.

### Cost by work item

`launch_cost_read` answers "which issues and PRs is the hive spending its
tokens on?". It returns the Cost card's **cost by work item** table, from
`GET /api/launch-cost` (#12128), as the caller.

The figures are inferred, not measured:
- Every governor and review-swarm kick records the work it was launched for.
- Token usage is joined against those kicks by time. Usage belongs to the
  agent's most recent launch, up to the ownership horizon.
- Spend that can't be placed lands in `unattributed` or `backend_unsupported`.
  Both are always present. A backend without per-message timing (Copilot,
  bob) cannot be placed at all.
- The answer carries the endpoint's `disclaimer` and `limitations`. It is not
  a bill.

What the answer holds:
- `by_ref` has one row per issue or PR, highest spend first:
  - `launches`: how many kicks named it;
  - `share_usd` and `share_tokens`: each launch split evenly across the items
    it named;
  - `launch_usd` and `launch_tokens`: the undivided upper bound;
  - `agents`, `head_shas`, and the first and last launch time.
- `limit` (default 20, at most 50) and `offset` page `by_ref`. The tool asks
  the endpoint for only the rows up to the page it returns. `by_ref_total` is
  the full count, and `next_offset` is given when more rows follow.
- `ref` (`owner/repo#123`) narrows the answer to one item. Only then does it
  also return `by_launch`, that item's launches, newest first and capped to
  `limit`. Without `ref`, `by_launch` (every kick in the window, which the
  Cost card does not list) is left out, and `_admin_mcp` says so.
- Totals (`total_usd`, `attributed_tokens`, `total_tokens`) and the two
  buckets always describe the whole window. `ref` narrows only the rows.

`spend_read` has spend by agent and by model, but not by work item.

### Spend by agent over a window

`spend_read` with no arguments reads `GET /api/cost`: the estimated all-time
totals by model and by agent, the daily rollup and the budget. With a window it
reads `GET /api/cost/agents` instead, the rows the Cost card's usage-by-sandbox
table shows for the same range (#18968):

- `hours` (1-720) looks back from now; `since` and `until` (RFC3339) bound the
  window instead. `since` and `hours` can't be combined, `until` must not be
  before `since`, and the window spans at most 720 hours. A bad window is
  refused with its reason before any request is made.
- Each row in `agents` is one agent, highest estimated `usd` first, with
  `input`, `output`, `cache_read`, `cache_create` and `total_tokens`, the first
  and last snapshot in the window and `samples`. `limit` caps the rows.
- The figures come from the 5-minute cost snapshots, which keep about 30 days.
  A window that starts before the oldest one answers `coverage: partial` with
  `data_since`, not zeros. An agent's token fields are `null` where its
  snapshots predate per-agent token recording.
- Everything is an estimate (token counts × list price), not billed spend.

### Merged pull requests

`merged_prs_read` reads `GET /api/merged-prs`, the merged ledger behind the
Activity monitor's Merged chip and list: every pull request the hive tracked
that reached merged, by the hive, a person or another bot. The ledger keeps 90
days. Before this tool, the MCP saw merges only through `stage_tracker_read`
with `recent`, which covers 30 minutes.

- **Window:** `since` is an RFC3339 time or a duration back from now (`24h`,
  `90m`, `7d`). The default is 24 hours, the most 90 days. A bad window is
  refused before any request is made.
- **Filters:**
  - `repo` (owner/name or the bare name) and `lane`;
  - `merged_by`: `hive`, `human` (any login other than the hive) or one login;
  - `author` and `exclude_author` (comma-separated logins);
  - `approved`: `human` or `none`.
- **Answer:** `entries`, newest first, each with `repo`, `number`, `title`,
  `url`, `merged_at`, `merged_by`, `lane`, `issue`, `author`, `author_kind`
  (`agent`, `bot` or `human`), `approved_by`, `approvals_known`, `labels`,
  `linked_issues` and `folders` (the top folders the PR changed; empty when the
  forge cannot list a change's files or the entry predates them). `counts`
  (`total`, `by_hive`, `by_human`, `unknown`) cover the window after `repo` and
  `lane`, before the other filters. `matched` counts what all the filters let
  through; `limit` (1-500, default 50) and `offset` page it, with
  `next_offset`.
- **What `approved_by` means:** the people whose approval the hive recorded on
  the merged head: a trusted merger whose Approve released a human gate, and an
  operator whose Approve admitted the head. Other Approve reviews are not
  recorded, because no merge path reads a PR's reviews. `approvals_known` is
  true when the hive read the Activity monitor's row for the PR at merge time.
  That row is the monitor's cached copy, so an approval given after its last
  refresh and before the merge is missed: treat `approved=none` as "no human
  approval the hive saw", not proof that nobody approved.
- **Older entries:** an entry recorded before `author` and `approved_by` existed
  has neither. An `author`, `exclude_author` or `approved` filter leaves it out
  and counts it in `author_unknown` or `approvals_unknown`, so nothing is
  guessed.

For example, `merged_by=hive`, `approved=none` and `exclude_author=<you>` list
what the hive merged on its own in the last day.

### Audit filters and item history

`audit_log` with no arguments reads the newest page of the in-memory audit
log, as before. With any of these arguments it asks `GET /api/audit` to search
every retained audit file (the current log and its rotated, compressed
backups) and filter **before** its 200-row cap. The tool's own `limit` then
applies to what comes back.

| Argument      | Matches                                                                               |
| ------------- | ------------------------------------------------------------------------------------- |
| `repo`        | `owner/name` or the bare name; the entry's typed repo or a `repo=` pair in its detail |
| `number`      | An issue or PR number; the entry's typed target or a `number=` pair in its detail     |
| `action`      | Action names, comma-separated; a trailing `*` matches a prefix (`pr_*`, `relay_*`, `notify_pr_*`) |
| `since`       | RFC3339, or a duration back from now (`24h`, `7d`); at most 90 days                   |
| `contributor` | The entry's user (a login, case-insensitive)                                          |
| `sensitive`   | `true`: sensitive actions only; without `since`, the last 24 hours                    |

A filtered answer adds:
- `matched`: how many entries matched;
- `truncated`;
- `scanned`: `files`, or `ring` on a hive without audit files.

The Audit Log section's filter row on the dashboard sends the same parameters.

Operator PR notices are audited as `notify_pr_sent` and `notify_pr_suppressed`,
so `action: "notify_pr_*"` lists every notice sent or held back with its reason
(`settle`, `dedupe`, `rate_limit`, `scope`, `channel_disabled`,
`delivery_unknown` or `send_failed`), plus the operator, channel, PR and
transition each row names.

### Item history

`item_history_read` takes `repo` (`owner/name`) and `number` and reads
`GET /api/audit/item`. It answers for any issue or PR, including one that has
left the Activity monitor:

- **`state`:** `open`, `merged`, `closed` or `unknown`.
- **`entries`:** every retained audit row naming the item, newest first. For a
  PR nested under an issue (`linked_issue`), the issue's rows are included too.
- **`merged`:** the merged-ledger entry: `merged_at`, `merged_by` (`hive` or a
  login), `lane` and `issue`.
- **`tracker`:** its Activity monitor row, while it is open.
- **`closed`:** the monitor's record, for 30 minutes after it closed.

The dashboard's item history dialog shows the same answer. It opens from an
audit row that names an item, from the filter row, and from the Merged list.

What the audit log records about a PR's life:

| Event                      | Recorded as                                                                                                                                       |
| -------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------- |
| An agent claims an issue   | `agent_issue_claimed`, on the issue (included through `linked_issue`)                                                                             |
| A contributor takes a task | `relay_task_assigned`, `relay_task_accepted`, then `relay_task_completed` (with the verified `pr_url`), on the task's issue or PR                 |
| A PR is opened             | `agent_pr_created` when the hive opened it for an agent; a contributor's PR shows as the `pr_url` of `relay_task_completed`                       |
| A review                   | `agent_pr_reviewed` (the hive's own review, with `state=`); `pr_review_observed` (a person or another bot), recorded once the PR merges or closes |
| A merge                    | `pr_merged` when the hive merged it; who merged it, the hive or a person, is in `merged`                                                          |
| A close by the hive        | `pr_closed` or `agent_issue_closed`                                                                                                               |

Not recorded today:
- **Fixes after a red check.** `agent_branch_pushed` has no issue or PR
  number, and a contributor's own pushes aren't audited. The `fix-pr` task
  itself is recorded either way: a push outside a `ready` writes its
  `relay_task_assigned` row like the `ready` answer does.
- **A person's merge.** It has no audit row; it appears only in `merged`.
- **A PR's link to its issue,** when the merged ledger and the monitor row both
  lack it. Then the issue's rows (an agent's claim) are not included; ask for
  the issue's history separately.

### Skins

The three skin read tools and the `skins.import`, `skins.delete` and
`skins.select` write operations cover the skin library (RFC #22969 S-52):

- **`skins_list`** pages the same catalogue the dashboard's skin switcher
  reads (`GET /api/skins`, public): every built-in skin plus the
  owner-imported library skins, each with id, version, swatches and digest,
  beside the hive's `default` look and the viewer-choice policy. `surface`
  filters to one surface (`spoke`, `hub`, `contributor`, `widget`);
  `offset` pages past the row cap.
- **`skins_get`** returns one full skin document — a built-in `hive/<id>`
  (a bare theme id works too, as `?skin=` accepts) or an installed
  `owner/slug[@version]`, unpinned resolving to the highest stored version —
  as canonical JSON with its digest, so what an agent reads is exactly what
  the digest is computed over and a saved file re-validates unchanged. There
  is deliberately no spoke HTTP endpoint that serves a full document (the
  public manifest serves metadata only), so this tool reads the library
  directly and the stdio binary cannot serve it: over stdio it answers
  "unsupported admin MCP read tool"; use the HTTP endpoint.
- **`skins_validate`** runs the same Validate the import endpoint runs, on a
  document passed as `arguments.document`, without storing anything. An
  invalid document is a normal answer (`valid: false`) carrying each
  problem's `code`, `field`, `message` and `fix`, not a tool error, so the
  agent can read the fixes and try again; a valid one answers with the
  `digest` it hashes to.
- The write operations follow the two-step contract onto the owner-only,
  audited library endpoints: `skins.import` (POST `/api/skins/import`,
  audited `skin_import`) validates the document at preview time and refuses
  one whose id and version is already stored with a different digest;
  `skins.delete` (DELETE `/api/skins/{owner}/{slug}/{version}`, audited
  `skin_delete`) needs a pinned version and names the safe built-in fallback
  when the version is the current default; `skins.select`
  (PUT `/api/config/dashboard/skin`, audited `config_dashboard_skin`) sets
  the hive-wide default — empty derives it from the theme keys,
  `local/overrides` is the operator palette — and a ref the catalogue does
  not list is refused at preview. A viewer's own choice still wins over the
  default.

The public hub serves a separate, read-only skins MCP at
`POST /api/skins/mcp` for browsing and verifying the marketplace catalogue
(see [hub-server.md](api-reference/hub-server.md)).

### What a read masks

Every read result is scrubbed in two ways.

- **By shape:** GitHub tokens, JWTs, bearer tokens, private keys and similar
  are replaced in any string, wherever they appear.
- **By key:** a value under a key that contains `token`, `secret`, `password`,
  `credential` or `authorization` is replaced by `[masked:...]`, unless it
  cannot hold a credential:
  - `true` or `false`, `null`, or an empty string, list or object;
  - a timestamp (`token_expires_at`);
  - a token count or rate (`totalTokens`, `tokens_per_coin`);
  - the self-authorization hold settings (`selfAuthorizationHold`,
    `repoSelfAuthorizationHold`), which are a merge policy and not a header.

The name of an environment variable under a key such as `token_env` is a
string like any other there, so it is masked too when it is set.

How to read the result:

- `[masked:token]` means a value is there and was withheld. An empty value
  means nothing is set.
- A list or object with content under such a key is masked whole (for example
  `credentialWarnings` when there are warnings); read it on the dashboard.
- The one exception is a token count block, an object under a count key such
  as `tokens`: it is read like any other object, and the keys inside it are
  judged by the same rules.

### Diagnostic reads

These read-only tools (#11943) show what an operator would otherwise need a
shell for.

- They work the same over HTTP and stdio.
- Each one wraps a dashboard endpoint and keeps that endpoint's role.
- Every result is scrubbed the way `log_read` lines are, stays under 128 KiB,
  and says what it cut. The shared `limit` does not apply.
- Results carry the `untrusted_content` marker.

| Tool                    | Wraps                                                | Required role                                       | Returns                                                                                                                                |
| ----------------------- | ---------------------------------------------------- | --------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------- |
| `agent_log_read`        | `GET /api/agents/{name}/log`                         | Any authenticated role                              | The agent's live terminal log: the newest `max_bytes` (default 64 KiB, max 128 KiB); needs `agent`, optional `explain` (`only`/`hide`) |
| `agent_kicks_list`      | `GET /api/agents/{name}/kicks`                       | Any authenticated role                              | The agent's archived kick logs, newest first; needs `agent`                                                                            |
| `agent_kick_read`       | `GET /api/agents/{name}/kicks/{id}`                  | Any authenticated role                              | One archived kick log, same bounds as `agent_log_read`; needs `agent`, `kick_id`                                                       |
| `kick_outcomes_read`    | `GET /api/kick-outcomes`                             | Any authenticated role; detail for owner/read-write | What each kick came to (see [Kick outcomes](#kick-outcomes)); optional `agent`, `role`, `outcome`, `since`                             |
| `run_log_read`          | `GET /api/runs/{key}/log`                            | Read                                                | A run's stage log, same bounds; needs `run`, optional `stage`, `gen`, `tail`                                                           |
| `run_detail_read`       | `GET /api/runs/{key}/detail`                         | Any authenticated role (pane tails need read-write) | A run's detail; the oldest events, stages, PRs and notes and the oldest raw log bytes are dropped first; needs `run`                   |
| `health_deep_read`      | `GET /api/health/deep`                               | None (public)                                       | The deep health check, whole                                                                                                           |
| `prompt_history_read`   | `GET /api/prompt-history`                            | Read-write                                          | Delivered prompts, newest first; each prompt cut at 8 KiB (`cut`, `full_bytes`); optional `agent`, `window_hours`                      |
| `config_effective_read` | `GET /api/diag/config` (as `/api/config/provenance`) | Owner, verified by the hive                         | Every configuration key and environment name, with the layer that set it; optional `offset`                                            |
| `sessions_list`         | `GET /api/sessions`                                  | Any authenticated role (private: owner or creator)  | The Inception (spek) sessions the caller may see: status, startup state, error, viewers; oldest dropped first                          |
| `session_log_read`      | `GET /api/sessions/{id}/log`                         | Any authenticated role (private: owner or creator)  | A session's terminal text (scrollback plus screen), same bounds; needs `session`, optional `lines`, `max_bytes`                        |

### Inception (spek) sessions

`sessions_list` and `session_log_read` (#23425) show what an Inception session
shows on the dashboard, so a stuck, failed or waiting session can be diagnosed
without opening the card.

- `sessions_list` wraps `GET /api/sessions` as the caller. Under `response.sessions`
  each session has its `id`, `name`, `vendor`, `creator`, `status` (`preparing`,
  `running`, `ended`, `failed`, `deleting`), `message`, `error`, `startup` (the
  screen a running session is stopped at, for example a login prompt), attached
  viewers, keyboard holder, workspace and input queue. The list is oldest first;
  when it passes the cap the oldest sessions are dropped and listed in `trimmed`.
- `session_log_read` takes a `session` id from that list and wraps
  `GET /api/sessions/{id}/log`: the tmux scrollback plus the visible screen, as
  text. `lines` sets how much scrollback is captured (default 1000, at most
  5000); `max_bytes` bounds the returned text like `agent_log_read`. The result
  also carries `session` and `session_status`.
- Visibility is the dashboard's: a private session is listed and readable only
  for its creator and owners, and an unknown or hidden id answers not found.
- Read-only. The tools never type into a session, change its keyboard holder or
  resume it. The text is untrusted terminal output, scrubbed of credentials,
  and the result carries `untrusted_content`.

### Kick outcomes

`kick_outcomes_read` (#23122) reports what a kick came to, without reading a
terminal transcript. It wraps `GET /api/kick-outcomes` as the caller, so that
endpoint's role rule applies: any authenticated role gets the one-line
summary, and only owner and read-write get the detail (trigger, start/end
times, PR, branch, sha, refusal code and the quoted stand-down/refusal text).
A read-only role keeps the one-line summary only.

- No filter: every agent's latest kick under `agents`, as `{kind, summary,
  at}`, exactly as the endpoint returns it.
- `agent`: that agent's last kicks (the endpoint's limit) under `kicks`,
  newest first, with the detail fields a read-only role may not see.
- `role`: the same per-agent list for every configured agent in that agent
  role (for example `reviewer` or `scanner`), under `agents[]`, so a
  fleet-wide pattern like “all reviewers end with no visible action” is one
  call. It is not combined with `agent`.
- Optional `outcome` (one of `opened_pr`, `pushed_commit`, `commented`,
  `recorded_beads`, `stood_down`, `refused`, `still_running`,
  `ended_no_visible_action`) and `since` (RFC3339, or a duration such as
  `24h` or `7d`) filter the selection. A role read lists only agents with a
  matching kick when a filter is set.
- `counts` holds a count per outcome kind for the selection (zero included),
  with `total` entries, so the share of unproductive kicks needs no paging.
- The quoted text is untrusted agent text: the endpoint stores it redacted
  and capped, the wrapper scrubs it again, and the result carries
  `untrusted_content`. No raw terminal text is returned.

**Plain-text logs** come back as `{text, content_type, truncated, bytes_total,
bytes_returned, max_bytes, redactions}`. The dashboard's own plain-text
responses are not changed.

**Refusals:** a refused read returns the typed forbidden error. The error never
includes the hive's response body.

**`config_effective_read`:**

- **Values shown:** only for the keys and names listed below, which are known
  not to hold secrets. Every other key or environment variable is shown only as
  set or not set. A listed value is still scrubbed, and a listed URL that holds
  a login is withheld.
- **Provenance:** the layer that set each key, any lower layers it overrode
  (`also_set_by`), a rejected overlay and its reason, the last-good fallback,
  and the GitHub ratchet.
- **Never returned:** the configuration file itself.
- **Owner check:** over HTTP, the hive must itself have authenticated the caller
  as owner, with the dashboard token or a verified owner session. An owner role
  claimed only in request headers is refused with the typed forbidden error
  `ErrOwnerUnverified`.

The keys and names whose values are shown:

- **Configuration keys:** `acmm_level`, `hive_id`, `project.org`,
  `project.name`, `project.repos[*]`, `project.primary_repo`,
  `project.ai_author`, `project.forge`, `hub.enabled`, `hub.url`,
  `hub.is_public`, `hub.hive_type`, `hub.auto_upgrade`, `hub.auto_upgrade_mode`,
  `github.app_id`, `github.installation_id`, `github.app_slug`,
  `github.api_url`, `github.base_url`, `governor.eval_interval_s`,
  `governor.logging.dir`, `governor.logging.level`,
  `governor.logging.max_size_mb`, `governor.logging.max_age_days`,
  `governor.logging.max_backups`, `governor.logging.compress`,
  `governor.logging.kick_log_source`, `governor.logging.read_scan_max_mb`,
  `agents.*.backend`, `agents.*.model`, `agents.*.enabled`, `agents.*.paused`,
  the API proxy's GitHub API hourly cap `agents.github_api_hourly_cap` and
  `agents.*.github_api_hourly_cap`, and the per-repository merge policy: `auto_merge.squash_only[*]`,
  `auto_merge.require_current_base[*]`, `auto_merge.human_merge_paths.*[*]`
  (the path globs listed under each `owner/repo`) and
  `auto_merge.human_merge_owner_approval[*]`. A `*` segment is one map key
  and `[*]` any list index.
- **Per-agent GitHub API caps:** the result also carries
  `agent_github_api_hourly_caps`, the API proxy's cap as this configuration
  resolves it: `fleet` and `fleet_set` for `agents.github_api_hourly_cap`,
  `agents` mapping each declared agent to the cap the proxy applies to it
  (`0` = no cap), and `overrides` naming the agents with their own value.
- **Environment names:** `HIVE_CONFIG`, `HIVE_ADMIN_MCP_ENABLE_WRITES`,
  `HIVE_ADMIN_MCP_PENDING_FILE`, `HOME`, `HOSTNAME`, `LANG`, `PATH`, `TZ`,
  `KUBERNETES_SERVICE_HOST`, `KUBERNETES_SERVICE_PORT`

See [design/admin-mcp.md](design/admin-mcp.md#diagnostic-reads).

### Contributor console diagnostics

The `contributor-console` source (#22612) holds the launcher and relay console
output contributors chose to share with this hive. Sharing is off by default
and is set per hive by the contributor. The contributor side (how to opt in,
what is captured and redaction limits) is in
[contributor-console-diagnostics.md](contributor-console-diagnostics.md).

- **Storage.** The hub keeps the lines in a store of its own under
  `/data/contributors/console-diagnostics`, not in the audit log. The store
  survives a hub restart.
- **Retention.** Lines are kept for 7 days or 16 MiB of text, whichever comes
  first. The oldest lines are dropped first.
- **Bounds.** Each contributor may add at most 600 lines or 256 KiB a minute.
  A line over 4 KiB is cut and marked `cut`.
- **Scrubbing.** Text is scrubbed when it arrives and again when it is read:
  credential shapes, credentials inside URLs, private keys and this hive's
  own secret values.
- **Access.** Reading it needs the read-write or owner role, as for every
  `log_read` source.

Each line carries `contributor`, `instance`, `session`, `relay_start`, `task`,
`generation`, `origin` (`launcher` or `relay`), `stream`, `seq`, the
contributor's `event_time` and the hub's `received_at`. Lines with
`kind: gap` stand where lines are missing, with `gap_reason` and `gap_count`.

How to tell an empty answer from a partial one:

| Field | Meaning |
|---|---|
| `status: incomplete` | The read stopped on its scan bound. Follow `next_cursor` |
| `status: cursor_expired` | Retention dropped lines the cursor pointed at. Start again without a cursor |
| `status: sharing_disabled` | No lines, and the selected contributor has sharing turned off |
| `status: unsupported_client` | No lines, and the contributor's relay cannot send console diagnostics |
| `retention_gap` | Older lines than these were dropped by retention |
| `gap_count` | Gap lines in this page: dropped, truncated, uncaptured, sequence or hub quota |
| `client_states` | The sharing state the hub last heard for each selected contributor instance |

The dashboard reads the same endpoint, `GET /api/logs/read`, with
`source=contributor-console`. It links to it from a contributor's run history
and from their Fleet entry. `format=text` shows the lines as text, and
`download=1` saves them as a file. `format=jsonl` keeps each line's fields.
A download starts with a header naming the hive, the selection, the filters
and whether the result is complete.

### Start records, crash traces and out-of-memory evidence

These tell an operator with no host shell whether the hive crashed, was killed
or ran out of memory (#11945). A hive whose process is down cannot be read
through the MCP at all; read the evidence once it is back.

**`starts` log source.** Read it with `log_read` and `source: starts`. Each hive
start writes one line, with its short identifier (`start`, 8 hex characters),
its start time, and how the previous run ended in `previous.verdict`:

| `previous.verdict`    | Meaning                                                                                                                                  |
| --------------------- | ---------------------------------------------------------------------------------------------------------------------------------------- |
| `clean`               | It finished shutting down.                                                                                                               |
| `not-closed`          | It stopped without finishing shutdown, for any reason: for example SIGKILL, the out-of-memory killer, a crash or a fatal start-up error. |
| `self-upgrade-failed` | It exited after a failed self-upgrade.                                                                                                   |
| `unknown`             | There is no record of a previous run.                                                                                                    |
| `overlapping`         | It was still running when this start began (its heartbeat was fresh and it had not closed), as during a rolling upgrade (#24215).        |

The line also gives:

- `previous.last_seen_alive`, refreshed about every 30 seconds;
- `previous.memory`, the last memory and out-of-memory reading taken before that
  run ended, so the count survives a container restart that resets it;
- `previous.crash_trace`, set when that run left a crash trace.

An `overlapping` line is `INFO`. The same start writes a second line once that
run closes (`clean`) or its heartbeat goes stale without a close (`not-closed`);
that line has `previous.overlapped` set. A rolling upgrade therefore reads
`overlapping` and then `clean`, and a run killed during the overlap still
reads `not-closed`.

Lines for `not-closed` and `self-upgrade-failed` are `WARN`, so
`min_level: warn` lists only the bad ends. A second hive process refused at
start-up records nothing. The newest 200 lines are kept.

**Start identifier in the hive log.** Every line of the `hive` source carries
`"start":"<identifier>"`. Use `include` with the identifier to read one run.

**`crash` log source.** When the hive process dies of an unrecovered panic or a
fatal Go runtime error, the runtime's trace is kept, one file per start. Each
file opens with a line naming its start; everything after that line is the
trace. The last 10 traces are kept, each cut to at most 1 MiB.

**A process killed by SIGKILL or the out-of-memory killer leaves no trace**,
because it runs no code on the way out. Its start then reads `not-closed`, with
no `crash_trace`.

**`fleet_status`.** `systemResources` gains two fields:

- `oomKillCount`: the out-of-memory kills counted by the container's memory
  controller (cgroup `memory.events`, or `memory.oom_control` on cgroup v1). A
  missing count means the controller does not report one.
- `memLimit`: a size such as `2048 MiB`, or `unlimited`, or `unknown` when no
  memory controller is readable.

The existing fields, which the web UI reads, are unchanged.

**Where the files live.** In `HIVE_OUTPUT_LOG_DIR` (default `/data/.hive/logs`).
They are `0600` in a `0700` directory owned by the hive's runtime user, so agent
users cannot read them. Nothing new is mounted, published or installed on the
host. The gateway and the container start-up script are unchanged.

### What still needs a host shell

Some evidence exists only outside the hive container, and the admin MCP cannot
read it. The table gives the closest in-container substitute.

| Host-only evidence                                                                                                                 | In-container substitute                                                                                                                                                                                     |
| ---------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Unit restart counts (`systemctl show hive -p NRestarts`, Quadlet)                                                                  | `starts`: one line per start, with how the run before it ended                                                                                                                                              |
| Container inspect (`podman inspect` / `docker inspect`: exit code, `OOMKilled`, restart count)                                     | `starts` (`not-closed`, `self-upgrade-failed`, `previous.memory`) and `fleet_status` `systemResources.oomKillCount` / `memLimit`                                                                            |
| Kubernetes describe and events (`kubectl describe pod`, `kubectl get events`: last termination reason, probe failures, scheduling) | `starts` for how each run ended, and `health_deep_read` for what the probes see. Scheduling and probe events have none                                                                                      |
| Node-level out-of-memory kills and evictions (kernel log, kubelet evictions)                                                       | `oomKillCount` counts kills inside the hive container only. A kill or eviction that ends the hive shows as `not-closed` in `starts`, with the last reading before it. Kills elsewhere on the node have none |
| SELinux denials (`ausearch -m avc`, the host audit log)                                                                            | None. The refused operation's error may appear in the `hive` source                                                                                                                                         |
| The gateway's own logs                                                                                                             | None. `requests` shows what reached the dashboard; requests the gateway refused are not in it                                                                                                               |
| The container start-up script's output                                                                                             | None for the script itself. `hive-output` keeps what the hive prints before its log is set up, and `proxy` keeps the auth proxy's output                                                                    |
| The web terminal server's output                                                                                                   | None. `agent_log_read` reads what the agent terminals show                                                                                                                                                  |

**The role gate does not limit dashboard-token holders.** Whoever holds the
dashboard token is the owner, and every read and write role check passes for an
owner. Treat the token as owner access to all of the evidence above.

## Writes

Writes are off until someone turns them on.

- **On the HTTP endpoint** (`/api/admin/mcp`), the hive's owner turns them on
  or off with **Allow admin MCP writes** on Settings → Channels. It is stored as
  `admin_mcp.writes_enabled`, applies on the next MCP call with no restart, and
  each change is recorded in the audit log as `config_admin_mcp_writes` with
  who made it and the old and new value. Only the owner can change it. Once
  used, the switch overrides `HIVE_ADMIN_MCP_ENABLE_WRITES` in both directions.
  Until then that variable on the hive process decides, as before: `1`, `true`,
  `yes` or `on` turns writes on, and anything else, or no variable, leaves them
  off. **Use environment default**, shown while the switch is in effect, clears
  it again so the variable (or the default, off) decides; the tab shows what
  that would give before you save, and the reset is audited the same way. A
  hosted hive's owner no longer needs the hub operator to set the variable.
- **On the stdio binary**, `HIVE_ADMIN_MCP_ENABLE_WRITES` in the binary's own
  environment is the only switch. It is a local process with no hive config,
  and its writes call the hive's REST endpoints with the dashboard token, so
  the dashboard switch does not apply to it.

Writes are also unavailable to a caller whose role on the hive is read-only,
whatever the switch says.

Every write takes two steps:

1. **`write_preview`** with `operation` and `args`. Nothing changes. You get a
   `confirmation_id`, an expiry, and a description of what would happen.
2. **`write_confirm`** with the `confirmation_id`. The confirmation is
   single-use and expires after 10 minutes. Only the caller who previewed a
   write can confirm it. The HTTP endpoint checks the writes switch again at
   this step, so a confirmation previewed before the owner turned writes off is
   refused. An operation built from the current settings (`auto_merge.update`)
   reads them again here and is refused if they changed after the preview.

### Who a write runs as

A confirmed write runs as you.

- **On the HTTP endpoint**, that is the identity the hive verified on your
  request: your login when you come through a dashboard session or the hub, at
  your role on that hive. The endpoint's own permission checks apply to you, and
  the audit log and any comment the write leaves name you.
- **Your own rights are the limit.** An operation can do no more than the same
  button on the dashboard would let you do. For example, approving a pull
  request or deciding an item needs write access to that repository, checked
  against your own GitHub permission: with read access the approve is refused
  and nothing is written. A read-only role on the hive cannot write at all.
- **With the dashboard token** (the stdio binary, or an HTTP client sending the
  dashboard token), writes are recorded as the configured owner's login when
  `dashboard.authorized_users` names an owner, and as `owner` otherwise.

The audit log cannot tell an assistant-mediated write from a dashboard action.

### Registered operations

| Area                         | Operations                                                                                                                                                                                                                              |
| ---------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Agents                       | `agent.pause`, `agent.resume`, `agent.nudge`, `agent.restart`, `agent.add`, `agent.remove`, `agent.model`, `agent.backend`, `agent.effort`, `agent.interaction_tier`, `agent.settings`, `agent.github_api_hourly_cap`, `agent.cadences` |
| GitHub                       | `github.agent_api_hourly_cap`, `github.settings`                                                                                                                                                                                        |
| Fleet                        | `fleet.autonomy_level`                                                                                                                                                                                                                  |
| Hive restart                 | `hive.restart` (owner only; current image, no upgrade) |
| Hive upgrade                 | `hive.upgrade` (owner only; Podman/Quadlet with the host bridge) |
| Upgrade pause                | `upgrade.pause`, `upgrade.resume` (owner only; automatic upgrades of this hive) |
| Skins                        | `skins.import`, `skins.delete`, `skins.select` (see [Skins](#skins)) |
| Plans                        | `plan.propose`, `plan.approve`, `plan.reject`                                                                                                                                                                                           |
| Governor                     | `governor.feature_settings`, `governor.general_settings`, `governor.producer_hold`, `governor.thresholds`, `governor.threshold_scaling`                                                                                                 |
| Issue filter                 | `project.issue_filter`                                                                                                                                                                                                                  |
| Project repositories and upstream watch | `project.repos`, `upstream_watch` |
| Sentinel                     | `sentinel.settings`                                                                                                                                                                                                                     |
| Label-driven approval        | `governor.label_driven`                                                                                                                                                                                                                 |
| Stage-label debounce and PR timers | `governor.stage_labels`, `project.filed_for_help_release` |
| Write-back                   | `writeback.kind_policy`                                                                                                                                                                                                                 |
| Merge settings               | `auto_merge.update`                                                                                                                                                                                                                     |
| Let hive decide              | `decisions.delegate_settings`                                                                                                                                                                                                           |
| Code scanning sweep          | `code_scanning.settings`                                                                                                                                                                                                                |
| Review settings              | `review.settings`                                                                                                                                                                                                                       |
| Scanner settings             | `scanner.settings`, `scanner.dedupe_findings` |
| Session publishing           | `sessions.publish` |
| Contributor page Forager section | `dashboard.forager_launch` |
| PR notifications             | `pr_events_set` (owner only), `pr_prefs_set`, `pr_follow_set` (see [Operator PR notifications](#operator-pr-notifications)) |
| Model effectiveness rank     | `dashboard.effective_models` |
| Advisor lane                 | `advisor.settings`, `advisor.agent`, `advisor.roles`                                                                                                                                                                                    |
| Repositories                 | `repository.pause`, `repository.resume`, `repository.auto_merge`, `repository.item_hold`                                                                                                                                                |
| ACMM gap issues              | `acmm.file_issues` (verified owner only; see [ACMM gap issues](#acmm-gap-issues)) |
| Clanker-requested policy     | `repository.clanker_requested`, `repository.clanker_requested_backlog` (see [Clanker-requested policy](#clanker-requested-policy)) |
| Activity monitor row actions | see below                                                                                                                                                                                                                               |
| Budget                       | `budget.update`, `budget.reset`, `budget.ignore`                                                                                                                                                                                        |
| Contributor queue            | `contributor_queue.order`, `contributor_queue.hold`, `contributor_queue.hold_clear`                                                                                                                                                     |
| Contributor admission        | `contribute.admission` (model filter and reasoning effort floor) |
| ClankeR role grants          | `contribute.clanker_grant` (one contributor's grant to run one hive agent role) |
| Contributors                 | `contributor.trust`, `contributor.agent_role`, `contributor.agent_role_grants`, `contributor.revoke`, `contributor.requeue`, `contributor.delete`                                                                                       |
| Backup                       | `backup.create` (the archive itself is not returned through MCP)                                                                                                                                                                        |
| Circuit breaker              | `circuit_breaker.engage`, `circuit_breaker.release`                                                                                                                                                                                     |
| Feedback reports             | `feedback.report` (see [Feedback reports](#feedback-reports))                                                                                                                                                                            |

`hive.restart` takes no arguments: preview with
`{"operation":"hive.restart","args":{}}`, then confirm the returned ID. The
preview reads `version_read` and names the Podman/Quadlet host bridge or
Kubernetes deployment restart patch. It warns that every running agent turn
is interrupted and that the operation merges, approves and closes nothing
itself. An unknown runtime, Docker Compose, or an unavailable Podman bridge
is refused rather than substituted with an upgrade.

Confirmation checks the deployment again, then calls the existing owner-only
`POST /api/self-restart`. Kubernetes RBAC and upgrade-in-progress checks remain
in that endpoint. Podman requires a host bridge helper with restart support;
an older helper rejects the request. The reply acknowledges a request, not a
completed restart, and the connection may close. Reconnect and check
`version_read.startedAt` for a new process start before retrying.

`hive.upgrade` takes no arguments and upgrades a Podman/Quadlet hive to the
newest image of the release channel it already follows, through the owner-only
`POST /api/self-upgrade` and the host bridge. It takes no image, version or
channel. The preview shows the running and target commits and is refused when
the hive is up to date, when the bridge is not installed, and on any other
deployment. The reply acknowledges a request, not a completed upgrade:
reconnect and read `version_read`, where `hash` is the running commit and
`manualUpgrade.state` is `started`, `done` or `failed`.

`upgrade.pause` takes `minutes` (1 to 10080, which is 7 days) and holds the
hive's automatic upgrades for that long; `upgrade.resume` takes no arguments
and ends the pause. Both go through the owner-only `/api/upgrade-pause`, which
relays to the hub with the hive's own dashboard token. The hub keeps the
pause, so it works only for hives the hub upgrades. **Upgrade now** still
works during a pause.

The two GitHub API cap operations change the API proxy's per-agent hourly
cap, the same settings as the dashboard's Forge App and agent General
controls:

- `agent.github_api_hourly_cap` takes `agent` and `cap`: a whole number, `0`
  for no cap, or `inherit` to follow the fleet default. Set it on a base
  agent; a replica or review head is refused, because it takes its base
  agent's cap.
- `github.agent_api_hourly_cap` takes `cap`: a whole number, `0` for no cap,
  or `default` to remove `agents.github_api_hourly_cap` so the default of 300
  applies.

The preview reads the current value first. Raising a cap, removing one, or
inheriting a higher fleet value is disclosed as widening, naming the App
installation's shared hourly bucket and the agent reserve floor
(`github.agent_reserve_floor`); lowering is not. When the current value cannot
be read, the preview says the change may be widening. See
[Changing the agent caps](operator-reference/runtime-and-quota.md#changing-the-agent-caps).

`github.settings` changes the other GitHub API budget settings on Settings →
Forge App through `PUT /api/config/github`, the same endpoint as that card's
Save button. It is owner only.

- **The fields** are `api_reserve`, `api_critical`, `agent_reserve_floor`,
  `pr_detail_ttl_s`, `graphql_pr_batch_page_size`, `etag_cache_max_mb` and
  `etag_cache_max_entries`, each a whole number. `0` restores the default.
  The fleet agent cap on the same card is `github.agent_api_hourly_cap`.
- **Pass only what changes,** for example `{"etag_cache_max_mb": 512}`. Only
  those fields are sent; the endpoint leaves every field it is not sent as it
  is, so a dashboard edit to another field is never overwritten. An unknown
  field or `null` is refused.
- **The preview shows each named field before and after,** read through
  `settings_read` section `github_apps`. A field already at the requested
  value is not sent.
- **Lowering a floor is widening.** A lower `api_reserve` or `api_critical`
  lets the hive keep its optional sweeps or unstick steps running until fewer
  calls are left, and a lower `agent_reserve_floor` lets agents keep reading
  through the API proxy deeper into the bucket the hive's own loops use. The
  preview names each one as widening. Raising one is not.
- **A bigger ETag cache uses more memory.** Raising `etag_cache_max_mb` says
  how many MB more the cache may hold; raising `etag_cache_max_entries` says
  how many more responses it may keep, still capped by `etag_cache_max_mb`.
  Lowering `pr_detail_ttl_s` or `graphql_pr_batch_page_size` is not widening,
  but the preview says it makes the hive spend more API calls.
- **Not every field applies at once.** `agent_reserve_floor`,
  `pr_detail_ttl_s`, `graphql_pr_batch_page_size` and the ETag cache bounds
  apply without a restart. `api_reserve` and `api_critical` are copied into
  the hive's GitHub client when it is built. A hive running as a GitHub App,
  with its key in place, rebuilds the client on this save and the new floors
  apply then; the write result shows `reinit: ok`. On a hive that uses a
  personal access token, or when the rebuild fails (`reinit: failed`, with
  `reinit_error`), they apply after the next restart. The preview says which.
- **The endpoint's checks are its own.** A value it refuses, such as
  `api_critical` not below `api_reserve` or an `etag_cache_max_mb` above 2048,
  comes back as its error, unchanged.
- **A stale preview is refused** when a named field changed after the
  preview. After the write, `write_confirm` reads the settings back and
  reports the named fields as the hive now holds them (`after`). The endpoint
  records a `config_github` audit entry naming you.

The three advisor operations change the same settings as the Advisor Lane
panel (Settings → Features), through the endpoints it saves with. Only the
hive's owner can preview or confirm them. An agent picks a change up at its
next launch.

- `advisor.settings` takes any of `enabled`, `model` (a model id, `@<role>`, or
  `""` for the trajectory reviewer's model), `instructions`,
  `daily_budget_tokens` (0 = no cap), `timeout_s`, `max_consecutive_blocks` and
  `backend` (`http`, `claude-cli` for the hive's Claude sign-in, `auto`, or
  `""` to follow `governor.reviewer_backend`). Only the named fields are sent.
- `advisor.agent` takes `agent` and `override`: an object with the same fields,
  which replaces the agent's override whole (`{"enabled": false}` opts the agent
  out), or `inherit` to clear it. The preview names each field the new override
  clears.
- `advisor.roles` takes `set` (role name to `{model, backend,
  reasoning_effort}`) and `remove` (role names). Roles not named keep their
  value. A role the advisor still names cannot be removed.

```json
{"operation": "advisor.settings", "args": {"enabled": true, "model": "@advisor", "daily_budget_tokens": 200000}}
{"operation": "advisor.agent", "args": {"agent": "scanner", "override": {"enabled": false}}}
{"operation": "advisor.roles", "args": {"set": {"advisor": {"model": "claude-haiku-5-5"}}}}
```

The preview reads the current advisor settings and shows each change before and
after. Turning the advisor on for an agent, raising or removing its daily
budget, raising its blocker limit, or moving its reviews onto the hive's Claude
sign-in (`backend: claude-cli`) is disclosed as widening. `write_confirm`
refuses if the advisor settings changed after the preview. None of these change
what the advisor says; `advisor_records` reads that.

`agent.settings` changes one agent's General settings, the same fields as the
General tab of the agent's settings on the dashboard, through the endpoint that
tab saves with (`PUT /api/config/agent/{name}/general`). Only the hive's owner
can confirm it: the endpoint refuses any other role. It takes `agent` and only
the fields that change; only those are sent, and every other field keeps its
value. For example, to turn the red-team agent off:

```json
{"operation": "agent.settings", "args": {"agent": "redteam", "enabled": false}}
```

- **Fields it takes:** `enabled`, `mode` (`ADVISORY`, `ISSUES_ONLY`,
  `ISSUES_AND_PRS`, `ISSUES_PRS_MERGE`, `NO_GITHUB`, or `""` for the ACMM
  level's default), `onDemand`, `repos` (the whole list; `[]` clears the scope),
  `includeRepos`, `replicas`, `staleTimeout`, `restartStrategy`, `clearOnKick`,
  `continuous`, `continuousBudgetPct`, `continuousCooldown`, `contributorFirst`,
  `contributorFirstGrace`, `kickTemplate`, `beadRole`, `displayName`,
  `description`, `emoji`, `color`, `sortOrder`, `aliases`, `laneKeywords`,
  `detectKeywords` and `bobSessionLabel`. A wrong type, an unknown field or
  `null` is refused; the endpoint checks ranges and names when you confirm.
- **Fields it refuses:** `launchCmd` (the command the hive runs), `cliPinned`
  and `cliPinValue` (which CLI binary runs), `sandboxEnabled` and
  `sandboxSubstrate` (the agent's isolation), `engine`, `role` (the agent's
  lane), `promptSource` and `definitionSource` (where its prompt or whole
  definition comes from). These decide what runs and how it is contained, so
  they stay on the dashboard, where the owner sees the whole agent. `model` is
  refused with a pointer to `agent.model`, and `githubApiHourlyCap` with a
  pointer to `agent.github_api_hourly_cap`.
- A replica or review head (such as `quality-2`) is refused: it takes its
  settings from its base agent, so change the base agent.

The preview reads the agent's settings (`settings_read` section `agent`) and
shows each named field before and after. It names as potential widening
turning the agent on, a higher GitHub tier (`mode`, in the order
`ADVISORY` < `ISSUES_ONLY` < `ISSUES_AND_PRS` < `ISSUES_PRS_MERGE`, or a move to
or from the ACMM default, whose tier it does not read), leaving on-demand, a
repository scope that gains a repository or is cleared (every repository),
`includeRepos` turned on, more replicas, continuous mode turned on or allowed
more budget or a shorter cooldown, and joining the contributor-first lane.
`write_confirm` refuses if any named field changed after the preview. The
endpoint records a `config_agent_general` audit entry naming you.

`project.repos` accepts `add` and `remove` lists. Its preview shows the
resulting list; confirmation checks GitHub App access for each addition before
saving. The primary repository cannot be removed without selecting another
primary first. Removing a repository also removes its upstream watch entry.

`upstream_watch` accepts `enabled`, `interval` (a duration such as `6h`), and
`repos`, a map of repository names to partial entries or `null` to remove an
entry. Entries accept `upstream`, `sources`, `branch`, `pr_labels`,
`exclude_paths`, `max_issues_per_run`, `label`, `start_from`, `candidates`,
and `candidates_since`. `sources` includes `releases`, `prs`, and the opt-in
`commits`; `branch` names the branch `commits` watches (blank = the upstream's
default branch). `candidates: true` labels the fork's merged hive fix PRs the
upstream still lacks `upstream-candidate`, and `candidates_since` is the
`YYYY-MM-DD` merge date that scan starts from; see
[Upstream candidates](upstream-watch.md#upstream-candidates). A repository must
already belong to the project.
Both operations require owner access, audit their saves, and refuse a
confirmation if the settings read by the preview have changed.

The issue filter and Sentinel operations change the same settings as
Settings → Labels and Settings → Security, through the endpoints those tabs
save with. Only the hive's owner can confirm them: the endpoint refuses any
other role.

- `project.issue_filter` changes `project.issue_filter`: `require_labels`, the
  `hard_suppress_labels` buckets (`needs_human`, `needs_direction`,
  `needs_decision`, `needs_spec`), and `reporter_trust` (`enabled`,
  `trusted_associations`, `trusted_logins`, `untrusted_require_labels`).
  `reporter_trust` also holds the hive-wide clanker-requested PR policy;
  see [The clanker-requested PR policy](#the-clanker-requested-pr-policy)
  below.
- `sentinel.settings` changes Sentinel's `sensitive_paths`,
  `disabled_behaviors`, `exempt_logins` and `trusted_authors_block`. A
  repository with its own list
  (`project.repo_policies[].sentinel_sensitive_paths`) keeps it when
  `sensitive_paths` changes: the preview names those repositories and the
  hive-wide globs their lists leave out. A per-repository list added or
  changed after the preview refuses the confirm.
- `sentinel.settings` also sets one repository's own list, with
  `repo_sensitive_paths`: `{"owner/repo": [every glob for it]}`. `[]` flags
  no path there, and `null` removes the repository's list so it uses the
  hive-wide list again. Only the repositories you name change; the
  hive-wide list does not. A blank or malformed glob, or a repository that
  is not in `project.repos`, is refused.

Each list takes a change, not a new list: `{"add": [...], "remove": [...]}`,
or `{"clear": true}` to empty it first. For example, to turn reporter trust on
and trust one more reporter:

```json
{"operation": "project.issue_filter",
 "args": {"reporter_trust": {"enabled": true, "trusted_logins": {"add": ["ext-maint"]}}}}
```

The preview reads the current settings, shows each list before and after, and
sends the merged list. Removing an entry that is not there is refused. If the
settings change between the preview and the confirm, the confirm is refused
and nothing is written; preview again. Emptying a list that has a default (a
hard-suppress bucket, `trusted_associations`, `untrusted_require_labels`,
`sensitive_paths`) puts the default back, and the preview shows it.

The preview says plainly when a change lets more through:

- **More issues admitted without triage:** `require_labels` cleared or given
  another label, reporter trust turned off, trusted logins, associations or
  triage labels added, or a hard-suppress label removed. Turning reporter
  trust on is not widening: it makes issues from untrusted reporters wait for
  a triage label.
- **More pull requests let through by the clanker-requested policy:** the
  hive-wide action moved down the order `close`, `park`, then `report`
  (`close` to `park`, `park` to `report`, `close` to `report`), the
  `clanker_requested` switch turned off, a tier added to
  `clanker_requested_approved_tiers`, an account added to
  `clanker_requested_approved_users`, a trusted association or trusted login
  added (the policy approves trusted reporters too), or the policy label
  renamed while the policy is on (pull requests still carrying the old label
  are no longer held). Moving the action up, turning the switch on, or
  removing a tier or account only tightens and is not flagged; neither is
  editing a notice or the addendum.
- **Fewer pull requests flagged by Sentinel:** sensitive paths removed, a
  behavior disabled, an exempt login added, or `trusted_authors_block` turned
  off. The preview names the pull requests that would no longer be held. For
  a repository's own list it names the globs per repository, for example
  `Sentinel stops flagging Justfile, **/requirements*.txt in org/a`.

On a hive managed by a hub, the issue filter preview also says the change may
be overwritten. If the hub's record for the hive carries an issue filter, the
next heartbeat replaces the whole filter with the hub's copy, and the hive
cannot tell from its side whether the record carries one.

Neither operation itself adds or removes a label, approves, or merges
anything. Turning reporter trust on does make later scans mark each held
issue as waiting for triage, with a label and a one-time comment.

### ACMM gap issues

Use `acmm_evaluation_read` to inspect the dashboard’s evaluation. `repo`
accepts `owner/name` or the repository name. `refresh: true` requests a new
evaluation subject to the same debounce and GitHub API budget as the dashboard.

To file the recommended gaps at levels 2 and 3, call `write_preview` with:

```json
{"operation":"acmm.file_issues","args":{"repo":"owner/name","all_recommended":true,"levels":[2,3]}}
```

Use `criterion_ids` instead of `all_recommended` to pick specific failing
criteria. Passed criteria are never filed; `all_recommended` also leaves out
criteria that Hive does not recommend. The preview lists creates, matching open
issues to reuse, and skips with reasons. New GitHub gap issues normally carry
`ai-fix-requested`, so review the preview before confirming: agents may start on
them immediately.

`write_confirm` uses the dashboard’s configured tracker and audit trail.
The result gives each issue’s number and URL or a per-criterion error. If a
criterion fails, preview again to retry; issues that remain open can be reused.
A created item that could not be given one of its labels (the `acmm` label
when it cannot be created, or `ai-fix-requested`) names it in `labels_missing`
rather than reporting a plain create: without `ai-fix-requested` the issue may
never reach the work queue, so add the label by hand.

### Feedback reports

A caller working with the hive over the admin MCP can prepare the same bug
report or feature request as the dashboard's **Report an Issue** form. There
are two steps, because a stored report is public: first see what it would
contain, then decide whether to share it.

**1. Prepare it.** `feedback_report_prepare` is a read tool. It stores nothing,
sends nothing to GitHub or the hub, and works with writes turned off.

```json
{"title":"Widget crashes when clicked","description":"Steps…","type":"bug"}
```

It takes `title` (≤ 200 characters), `description` (≤ 5000 characters), `type`
(`bug` or `feature`), and optionally `target` (`hive` for `hivecommons/hive`,
the default, or `docs` for `hivecommons/docs`), `include_diagnostics` (default
`true`) and `include_project_repos` (default `false`, adds each agent's project
org/repos). It returns:

- `diagnostics`: the hive-side values: version, commit, release channel, ACMM
  level, hive ID, hosted and hub-linked flags, agent count, and agents with
  backend, model and state. Browser-only fields (user agent, platform,
  language, screen and window size, page) are left out, not invented.
- `bundle_markdown`: the redacted report as text.
- `prefill_url`: a prefilled GitHub `issues/new` link that carries the report.
  Opening it sends the report to GitHub, so read the diagnostics first. You can
  stop here and submit the issue from that link.

**2. Store a bundle (optional).** `feedback.report` is a write operation. It
stores the report on the public `hive-feedback` branch and returns a link to
an issue that points to it.

```json
{"operation":"feedback.report","args":{"title":"Widget crashes when clicked","description":"Steps…","type":"bug","diagnostics":{"version":"…","agents":[]}}}
```

- **It carries only the diagnostics you send.** Pass the `diagnostics` object
  from step 1 after the person has seen it and agreed to share it. The preview
  shows those values again. The hive never adds values of its own: without the
  object the report has the title and description only, and
  `include_diagnostics: true` without it is refused. Project org/repos are in
  the object only if you asked for them in step 1.
- **Storing the bundle is the write.** Confirming asks the hive to store the
  report on the `hive-feedback` branch of the target repository with its GitHub
  App installation token (a hub-linked hive relays it to the hub), like the
  form. The writes switch, the read-write role check and preview-and-confirm
  apply. Nothing is stored before you confirm.
- **The hive never creates the issue.** The result carries `prefill_url`,
  `bundle_url` when the bundle was stored, and otherwise `warning` plus
  `bundle_markdown` to paste into the issue by hand. You open the link and
  submit the issue on GitHub as yourself; a verified login is attributed, and
  an unverified one is never `@`-mentioned.

### The clanker-requested PR policy

`project.issue_filter` reads and changes every hive-wide setting of the
clanker-requested PR policy, the same settings as the "Clanker-requested
PRs" controls on Settings → Labels. They go in the `reporter_trust` object:

| Argument                           | Takes                       | Meaning                                                                                                                                                  |
| ---------------------------------- | --------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `clanker_requested`                | `true` or `false`           | The hive-wide switch. Off, only repositories with their own action apply the policy.                                                                    |
| `clanker_requested_label`          | a label                     | The label the policy parks pull requests with. It cannot be empty.                                                                                      |
| `clanker_requested_addendum`       | text, at most 1000 bytes    | Appended to the policy's notices; `""` removes it.                                                                                                       |
| `clanker_requested_action`         | `park`, `close` or `report` | What the policy does with an unapproved author's pull request in repositories that inherit the hive-wide action. There is no hive-wide `off`: use the switch. |
| `clanker_requested_approved_tiers` | `{add, remove, clear}`      | Contributor tiers (`newcomer`, `contributor`, `trusted`, `merger`, `advisor`) whose verified members count as approved. Emptied, no tier approves anyone; it does not go back to the default `trusted`, `merger`, `advisor`. |
| `clanker_requested_approved_users` | `{add, remove, clear}`      | GitHub accounts approved whatever their association or tier, given by login.                                                                           |
| `clanker_requested_close_message`  | text, at most 4000 bytes    | The close notice; `""` restores the built-in notice.                                                                                                     |
| `clanker_requested_park_message`   | text, at most 4000 bytes    | The park notice; `""` restores the built-in notice.                                                                                                      |

The preview looks up each login added to `clanker_requested_approved_users`
for its GitHub account ID, through `POST /api/clanker-requested/accounts/resolve`,
and sends the ID with the login, so the account stays approved after it is
renamed. A login GitHub does not know is refused, and nothing is previewed.
Adding an account that is already in the list under another login changes
nothing. `remove` names the login the list shows.

For example, to close unapproved pull requests hive-wide and approve one more
account:

```json
{"operation": "project.issue_filter",
 "args": {"reporter_trust": {"clanker_requested": true,
                             "clanker_requested_action": "close",
                             "clanker_requested_approved_users": {"add": ["ext-maint"]}}}}
```

The preview states what the policy does after the change, and the confirm is
refused if any policy setting changed since the preview, including one the
change does not name. A repository with its own action or tier set keeps it;
the per-repository overrides are not changed here.

`governor.label_driven` changes label-driven approval, the settings on
Settings → Repos, through `PUT /api/config/governor/repos` (owner only):

- `trusted_bots` (`project.label_driven_trusted_bots`), the bot logins whose
  label additions count as a trusted triager's, and `approval_labels`
  (`project.label_driven_approval_labels`), the default approval labels. Both
  take `{add, remove, clear}`; `clear` puts the built-in default back
  (`kubestellar-prow[bot]`, `triage/accepted`) and the preview says so.
- `trust_org_members` (`project.label_driven_trust_org_members`), true or
  false.
- `repos`: `{"owner/repo": {"enabled": true, "approval_labels": {...}}}` opts
  a repository in and edits its own approval labels
  (`project.repo_policies[].label_driven`,
  `label_driven_approval_labels`); `null` or `"enabled": false` opts it out
  and drops its own labels. A repository not in `project.repos` is refused.

For example, to trust the bot a Prow deployment adds labels as:

```json
{"operation": "governor.label_driven",
 "args": {"trusted_bots": {"add": ["mergeraptor[bot]"]}}}
```

The preview calls a change widening when it lets more people or bots release
parked work: a bot or an approval label added, org members trusted, or a
repository opted in, each named. Adding `github-actions[bot]` also warns that
it is the shared identity of every workflow in the repository, including
workflows started by untrusted events. The supersede-park actors list
(`project.label_driven_supersede_park_actors`) is not offered: it has no
Settings control either. These keys are not hub-managed.

`governor.stage_labels` changes stage-label debounce and PR timers on
Settings → Labels, through `PUT /api/config/governor/labels` (owner only):

- `debounce` (`governor.labels.stage.debounce`), a Go duration such as
  `5m`, at most `1h`. A proposed stage must hold for this long before the
  hive moves an existing PR stage label. `"0"` or `""` turns debounce off.
- `abandon_after` (`governor.labels.stage.abandon_after`), a Go duration
  such as `168h`; `"0"` or `""` turns the idle clock off.
- `abandon_after_trusted` (`governor.labels.stage.abandon_after_trusted`), a
  Go duration of at least `abandon_after`: the idle time for a trusted
  contributor's PR (`role/trusted` with no maintainer signal); `"0"` or `""`
  never flags one. A value below `abandon_after` is refused.
- `abandon_close_repos` (`governor.labels.stage.abandon_close_repos`),
  `{add, remove, clear}`. A bare name is sent as `owner/repo`; a repository
  not in `project.repos` is refused.
- `person_after` (`governor.labels.stage.adoption.person_after`), a Go
  duration such as `24h`; `"0"` or `""` turns the person-PR takeover timer
  off.
- `person_grace` (`governor.labels.stage.adoption.person_grace`), a Go
  duration; `"0"` or `""` is the 24h default.
- `person_repos` and `person_human_repos`
  (`governor.labels.stage.adoption.person_repos` / `person_human_repos`),
  `{add, remove, clear}`, the same way as `abandon_close_repos`: where the
  timer applies to owners' agent-written PRs, and to `author/human` PRs.

For example, to flag contributor PRs idle for a week and let one repository
close them:

```json
{"operation": "governor.stage_labels",
 "args": {"abandon_after": "168h",
          "abandon_close_repos": {"add": ["testrepo"]}}}
```

The preview calls a change widening when it lets the hive close PRs it could
not close before: a repository added to `abandon_close_repos`, or a shorter
`abandon_after` or `abandon_after_trusted` (turning the trusted timer on
counts as shorter than never) where repositories are listed. Closing still needs ACMM L6, a
notice and a 24h grace with no activity (see
[sweeps-and-operations.md](operator-reference/sweeps-and-operations.md#abandoned-contributor-prs-abandon_after-abandon_close_repos)).
The timer keys are widening the same way: a repository added to
`person_repos` or `person_human_repos`, or a shorter `person_after` or
`person_grace` where repositories are listed, lets the hive take over a
person's PR it could not take over before (see
[stage-labels.md](labels-and-control-signals/stage-labels.md#a-persons-idle-pr-the-opt-in-takeover-timer)).

`project.filed_for_help_release` sets `project.filed_for_help_release_after`
through `PUT /api/config/governor/labels` (owner only): `release_after` is a
positive Go duration such as `24h`, `off`, or `""` to keep the filed-for-help
marker until a maintainer removes it.

`agent.cadences` and `writeback.kind_policy` change two more settings an
owner otherwise changes on the dashboard, through the endpoints those
controls save with. Only the hive's owner can confirm them: the endpoint
refuses any other role.

- `agent.cadences` sets one agent's cadence in one or more governor modes,
  through `PUT /api/config/agent/{name}/cadences` (the agent's Cadences
  settings). It takes `agent` and `modes`, an object with any of `surge`,
  `busy`, `quiet` and `idle`, each a duration such as `1h` or `90m`, `pause`,
  or `continuous` (case-insensitive; the agent takes another work prompt after
  each turn plus `continuous_cooldown`, bounded by `continuous_budget_pct`).
  The preview names `continuous` as widening (more spend), and setting a mode
  that is already continuous changes nothing. Modes you do not name keep their cadence. A mode the hive does not
  configure is refused, because the endpoint would skip it. Time-of-day and
  cron schedules are still set on the dashboard. Each mode it sets becomes
  operator-owned (`governor.cadence_owners`), as a dashboard edit does, so a
  later ACMM level change (`fleet.autonomy_level`) or pack apply no longer
  resets it to the pack default. The preview says so.
- `governor.feature_settings` also takes write-back containment's unsolicited
  knobs, the toggles above the per-kind table on Settings → Features:
  `writebackMinLevel` (`writeback.unsolicited.min_level`, 0 restores the default),
  `writebackRequireLabels` (`writeback.unsolicited.require_labels`) and
  `writebackBackfill` (`writeback.unsolicited.backfill`). Its preview names
  each one that lets the hive write to more items: backfill on, the opt-in
  label requirement off, or any level change.
- `governor.feature_settings` also takes `sharedCiRerunEnabled`
  (`shared_ci_rerun.enabled`, Settings → Features → Quality loops & release
  health → Shared-CI recovery). Turning it off stops the shared-CI rerun
  attempts and their notes, for example on a hive whose App has no Actions
  write; turning it on is named in the preview's widening disclosure.
- `governor.feature_settings` also takes `claimsNoEvidenceRelease`
  (`governor.claims.no_evidence_release_s`, Settings → Features → Work intake &
  issue lifecycle → Release after no work): a duration from `5m` to `24h`, blank
  for the default (30m), or `off`. A saved change applies at once, also to
  claims already held. The one limit bounds every claimant: a relay
  contributor, a hive agent and a person.
- `governor.feature_settings` also takes `claimsNoEvidenceReleaseLarge`
  (`governor.claims.no_evidence_release_large_s`, Settings → Features → Work
  intake & issue lifecycle → Large items: release after no work): a duration
  from `5m` to `24h`, blank to follow `no_evidence_release_s` (there is no
  `off` of its own). It is the no-evidence window for an issue whose assigned
  task wears a large size label (`size/l`, `size/xl`, `size/xxl`), whose work
  legitimately runs longer before its first visible output; the tracker row
  reads the same labels, so its caption and the release agree. It reaches only
  a relay contributor's claim held through an assigned task — a hive agent's
  and a person's claims keep `claimsNoEvidenceRelease`'s window. A saved change
  applies at once, also to claims already held.
- `governor.feature_settings` also takes `claimsIdleDraftRelease`
  (`governor.claims.idle_draft_release_s`): how long a person's own draft pull
  request keeps their claim on its issue with no push to it and no comment by
  them. A duration from `5m` to `24h`, blank for the default (60m), or `off`. A
  saved change applies at once, also to claims already held.
- `governor.feature_settings` also takes Ask Hive's `askEnabled` (`ask.enabled`)
  and `askMode` (`ask.mode`: `off`, `hub` or `direct`), the controls on
  Settings → Features → Ask Hive. Its preview names turning Ask on (`askEnabled: true`, or `askMode` `hub` or
  `direct` alone, which turns Ask on when `ask.enabled` is already saved true), which on a
  self-hosted hive with `hub.tunnel` on lets the hub ask as the owner's hub
  login over the tunnel in hub or direct mode (#25116), and choosing hub mode.
  Read the current state from `settings_read` section `governor`
  (`askEnabled`, `askMode`, `askEffective`, `askHubVouches`).
- `writeback.kind_policy` changes the write-back gate's per-kind overrides
  (`writeback.kinds.<kind>`: `min_level`, `require_label`,
  `unlabeled_min_level` and `own_only`), through
  `PUT /api/config/governor/features` (Settings → Features). `kinds` maps a
  kind to the fields to set, with `null` for a field dropping it, or to `null`
  to remove that kind's override. An unknown kind or field is refused. That
  endpoint replaces the whole override map it is sent, so the preview reads
  the current overrides and sends them all with the change merged in: kinds
  you do not name keep their override.

For example, to run the scanner hourly when the queue is busy or surging, and
to let the stale-red branch refresh reach pull requests without the opt-in
label at L6:

```json
{"operation": "agent.cadences",
 "args": {"agent": "scanner", "modes": {"surge": "1h", "busy": "1h"}}}
```

```json
{"operation": "writeback.kind_policy",
 "args": {"kinds": {"base_refresh": {"unlabeled_min_level": 6}}}}
```

The preview shows each mode or kind before and after. It names as widening a
cadence that gets shorter or becomes continuous ("scanner runs more often in
surge: more spend"),
and a kind that would write at a lower level, without the opt-in label, or on
items the hive did not author. If the agent's cadences or the overrides
change between the preview and the confirm, the confirm is refused; preview
again. Neither operation kicks an agent, labels, approves or merges anything
itself.

The dashboard's write-back kind table (Settings → Features → Write-back
containment) edits the same four fields. Saving there sends every kind's
override from the table, and a field nobody changed on the page is sent as
it was, so an override written by `writeback.kind_policy` survives a later
dashboard edit.

`auto_merge.update` changes merge settings, the same settings as the
dashboard's merge controls, through `PATCH /api/config/auto-merge`. It is owner
only.

- **Pass only what changes,** shaped like the endpoint's body, for example
  `{"squash_only": {"add": ["org/c"]}}` or
  `{"contributor_lane": {"repos": {"remove": ["org/a"]}}}`. A list takes `add`
  and `remove`. `human_merge_paths` takes `owner/repo` and every pattern that
  repository should hold; `null` or `[]` removes the repository.
  `human_merge_pin_only` takes `owner/repo` and that repository's whole
  pin-only exception, `{"enabled": true, "paths": [...], "kinds": [...],
  "trusted_authors": [...]}`; `null` removes it. An enabled exception needs
  `human_merge_paths` for the repository, set already or in the same change.
  `human_merge_owner_approval` is a list of `owner/repo` like `squash_only`;
  adding a repository is named as widening (a trusted merger's approval
  then lets the hive merge its human-merge paths).
  `kinds` takes the same list the dashboard offers (`action-sha`,
  `image-digest`, `version-pin`, `action-sha-ref`), and the schema says what
  each admits. `action-sha-ref` lets a bare `key: <40-hex>` line follow a
  `uses:` pin bumped in the same pull request; it needs `action-sha`, and the
  preview says so when an exception lists it without.
  `promotions` takes `owner/repo` and that repository's whole list of
  branch-promotion rules, `[{"source": "main", "target": "stable",
  "authors": ["github-actions[bot]"], "head_ref_prefix": "auto/promote-"}]`;
  `null` or `[]` removes the repository. The repository must be in
  `project.repos`. Each rule needs every field, a source different from its
  target and at least one author, and a target is named by one rule at most.
  An unknown field is refused.
- **One repository's workflow fence scope:**
  `{"contributor_lane": {"workflow_fence_scope_repos": {"org/a": "human_merge_paths"}}}`
  gives `org/a` its own scope (`project.repo_policies[].workflow_fence_scope`,
  `all` or `human_merge_paths`); `null` removes it so the repository uses the
  hive-wide `workflow_fence_scope` again. The endpoint takes this map per
  repository, so the preview sends only the repositories that change; the
  hive-wide scope is never changed. A hive too old to take it says so, and
  the preview is refused.
- **One repository's required checks:**
  `{"repo_required_checks": {"org/a": ["build-and-test"]}}` gives `org/a`
  its own non-empty check list. Send `null` for that repository to restore
  the hive-wide `required_checks`. The preview sends only changed repositories.
- **Re-running red optional CI runs:** `{"ci_rerun_enabled": true}` turns on
  `auto_merge.ci_rerun`. `ci_rerun_max_per_head` is the number of re-runs of
  one workflow run (0 is the default, 2), and
  `ci_rerun_required_check_report_grace` is a duration (`"0s"` turns the
  missing-check rule off). Turning the re-runs on, or allowing more of them, is
  named as widening. It also covers red runs on another bot's pull request.
  `{"ci_rerun_before_asking": false}` makes the hive ask the owner again for
  the steps it otherwise takes itself (re-running cut-off CI, sending a pull
  request back to be rebased or to get CI green); turning it back on is named
  as widening.
  `ci_rerun_request_workflow` (on by default) lets the hive ask the
  repository's `ci-rerun-request.yml` workflow for a re-run its App may not
  make. The preview does not check that the GitHub App has Actions
  write or that the repository has that workflow; the re-runs need one of them.
- **Entries you do not name are kept.** The endpoint replaces each list and
  map it is sent, so the preview reads the current settings and sends the
  merged whole value. It shows every change before and after.
- **A stale preview is refused.** `write_confirm` reads the settings again and
  refuses if any setting the change sends was changed after the preview.
  Preview again to build on the new value.
- **Widening is disclosed.** The preview says when a change lets the hive
  merge more on its own: turning on the trusted-author lane, removing a
  human-merge path, adding a repository to the native merge queue, emptying a
  repository allow-list (empty means every repository), and the like. Turning
  a pin-only exception on, or giving it more paths, kinds or trusted authors,
  is widening too, and the preview names what merges as a result, for example
  "pin bumps (action-sha) to .github/workflows/*.yml in org/a by renovate[bot]
  will merge without a hand merge". Removing any of those is not. A
  promotion rule is a new trust path, so adding one, or giving one an author
  or a shorter head ref prefix, is widening, and the preview says what then
  merges with no person: "promotions[org/a] adds a trust path, main to
  stable, opened by github-actions[bot] from auto/promote-*", and that trust
  carries over: the target inherits exactly the source's review guarantee
  (a pull request required, with the approvals and bypass actors its owner
  configured). The hive does not check classic `enforce_admins` or
  `bypass_pull_request_allowances` and cannot see ruleset bypass actors, so
  an admin or bypass actor who can push to the source without a pull request
  reaches the target too. For the commit-tree shape it does not review the
  promotion commit's author, message or trailers (`Signed-off-by`,
  `[skip ci]`); with the merge method that commit lands in the target's
  history as it is. Branch names are compared exactly (git refs are
  case-sensitive), logins case-insensitively. Removing a rule or an author is
  not widening. A
  repository whose fence scope becomes `human_merge_paths` (its own, or the
  hive-wide one after its own is removed) is named: "workflow edits outside
  human-merge paths in org/a merge without an owner Approve". The preview
  also reminds that a repository with no `human_merge_paths` entry keeps the
  full fence, and names the repositories in the change that have none. The
  hive-wide scope and the human-merge paths it read are part of the stale
  check.
- It never merges a pull request.

`repository.auto_merge` switches one repository's auto-merge on or off
(`project.repo_policies[].auto_merge`) through `POST /api/repos/auto-merge`,
the same endpoint as the auto-merge switch on the dashboard's repository card.
It is owner only.

- **It takes `repo` and `enabled`.** `repo` is `owner/repo` or the bare name
  of a repository in `project.repos`; any other repository is refused. The
  request is exactly what the card sends:
  `{"repo": "owner/repo", "enabled": true}`.
- **The preview shows the switch before and after.** It reads `settings_read`
  section `auto_merge`, whose `repo_auto_merge` block reports the hive's
  autonomy level and, for each project repository, the effective switch
  (`enabled`) and the stored override (`value`, absent when unset). A switch
  that is already as requested is refused with "nothing would change".
- **Switching on is widening:** "the hive may merge PRs in owner/repo once its
  own gates and GitHub's rules pass". The preview does not read the
  repository's GitHub branch protection or rulesets; whatever approvals they
  require still apply. Switching off is narrowing: every Hive merge path stops
  for that repository, and agents still open, review and hold pull requests
  there.
- **Switching off applies at each lane's next repository.** The merge relay,
  the proxy and every merge lane read the switch from the hive's running
  configuration, with no restart. Each lane checks it when it reaches a
  repository, so switching off stops each lane at the next repository it
  reaches; a lane already working through that repository's pull requests
  can finish them. Repositories on the serialized merge lane are checked
  again at the merge front.
- **Switching on applies in the governor's sweep once the save is published.**
  The governor's sweep runs on a copy of the configuration, and it treats a
  repository as on only while that copy and the running configuration both
  say on. The copy is taken again after every saved change (from the
  dashboard, the admin MCP or anything else in the hive), when a governor
  cycle starts and when a config file reload is applied. A save made while
  no governor cycle is running is in the copy before the write returns; one
  made during a cycle is in it by the end of that cycle, not at the next one.
  So the human-merge paths, trusted authors, required checks and other
  merge-policy settings saved before the switch arrive together with it, or
  earlier. Until then the engine loop's lanes may already merge there, and
  the governor's sweep skips the repository without staging its pull
  requests. Stage labels there still wait for every merge lane to report on
  a pull request, as they do in any repository the lanes evaluate.
- **Below autonomy level 6 nothing is offered.** Auto-merge is off for every
  repository there, the endpoint refuses to switch it on, and moving to level 6
  turns it on for every active repository, so switch a repository off after
  the move.
- **A stale preview is refused.** `write_confirm` reads the switch again and
  refuses if it changed after the preview, for example on the dashboard. After
  the write it reads the switch back and reports what the hive now holds.
- It never merges a pull request.

`decisions.delegate_settings` changes the "Let hive decide" settings
(`decisions.delegate`) through `PUT /api/config/decisions/delegate`, the same
endpoint as Settings → Features → *Let hive decide*. It is owner only.

- **Pass only what changes:** `enabled` (the hive-wide switch), `repos`
  (`{"owner/repo": true | false | null}`, where `null` drops that repository's
  override so it follows the hive-wide switch), `llm`
  (`{"enabled": true, "model": "provider/model"}`) and `effect_timeout` (for
  example `45m`, or empty for the default). An unknown field is refused.
- **Repositories you do not name are kept.** The endpoint replaces the
  override map it is sent, so the preview reads the current settings and sends
  the merged map. It shows every change before and after.
- **A stale preview is refused,** as for `auto_merge.update`.
- **What it opens is disclosed.** Turning the LLM step on sends an item's text
  (title, body, comments and linked items) to the configured model when the
  rules leave the item at the reversible default; the preview names the model
  and says when no reviewer endpoint is configured yet. Turning the delegate on
  for a repository lets Let hive decide act there, from the dashboard and
  `repository.item_delegate`, and lets the reviewer-question sweep use it on the
  hive's own pull requests.
- `llm.model` takes a model name only. A value that looks like an API key is
  refused; the model's key stays on the governor reviewer endpoint.
- It starts no decision and merges nothing. A delegated decision does what it
  did before.

`code_scanning.settings` changes the code scanning sweep settings
(`code_scanning`, [code-scanning.md](code-scanning.md)) through
`PUT /api/config/code-scanning`, the same endpoint as Settings → Features →
*Code scanning issues*. It is owner only. Read the settings first with
`settings_read` section `code_scanning`.

- **Pass only what changes:** `enabled` (the sweep on in every repository),
  `interval` (for example `30m`, at least `10m`, or empty for the default),
  `min_severity`, `include_tools` and `exclude_rules` (the whole list; `[]`
  clears it), `max_new_issues_per_run` and `repos`. An unknown field is
  refused.
- **`repos` takes one change per repository:**
  `{"owner/repo": {"enabled": true}}` sets only the fields it names,
  `"enabled": null` makes the repository follow the hive-wide switch and keeps
  its other overrides, and `{"owner/repo": null}` drops that repository's
  override whole.
- **Repositories you do not name are kept.** The endpoint replaces the
  override map it is sent, so the preview reads the current settings and sends
  the merged map. It shows every change before and after.
- **The preview checks the result as `hive.yaml` loading does,** with the same
  messages: a repository that is not in `project.repos`, an unknown severity,
  a malformed rule pattern, a negative cap or an interval under ten minutes is
  refused before a confirmation is issued.
- **A stale preview is refused,** as for `auto_merge.update`: `write_confirm`
  reads the code scanning settings again and refuses if any of them changed.
- **What it opens is disclosed.** The preview names the repositories the sweep
  is turned on for. There the hive reads open code scanning alerts and files
  grouped issues on its next pass.
- It starts no sweep pass and files nothing itself. The sweep opens issues
  only; it never opens a pull request or dismisses an alert.
- A repository whose name looks like a credential field to the confirmation
  store (it contains `token`, `secret`, `password`, `credential`,
  `authorization`, `apikey` or `header`, or ends in `key`) may be refused at
  the preview with "contains a confirmation value that cannot be stored",
  because the stored confirmation would mask it. Use the dashboard or the API
  for that repository.

`review.settings` changes the review settings (the `review` block, Settings →
Review Gate) through `PUT /api/config/review`, the same endpoint as the
dashboard's Review Gate controls. It is owner only.

- **Pass only what changes,** shaped like the endpoint's body, for example
  `{"reviewer_autoscale": {"enabled": true, "max": 2}}` or
  `{"severity": {"block_at": "P1"}, "require_approval": true}`. Only those
  fields are sent. Every other review setting keeps its value, including one
  changed on the dashboard after the preview: the op never reads the section
  and sends it back whole.
- **Sub-objects change field by field:** `reviewer_autoscale`, `severity`,
  `backlog`, `contributor_prs`, `operator_approval_labels`, `own_threads` and `review_bots`. A list (`reviewer_agents`,
  `perspectives`, `require_labels`, ...) and `perspective_prompts` are
  replaced by the value you give. `verdict_labels` and `recommendations` are
  replaced whole by the endpoint, so a key you leave out of them is cleared
  (`recommendations.labels` is kept); the preview shows each cleared key.
- **An unknown field is refused,** at the top level or inside a sub-object,
  and the refusal lists the accepted names, so a typo cannot silently change
  nothing. `null` is refused too, because the endpoint reads it as no change.
  The accepted fields are the endpoint's own: a test fails when the
  endpoint's body and the op's field list differ.
- **The preview shows each named field before and after,** read through
  `settings_read` section `review` (`review_bots.min_priority` from section
  `governor`). A field already at the requested value is not sent. Turning
  `require_approval` off, a less strict `severity.block_at`, turning
  `own_threads.resolve_fixed_blocking` on (see
  [review-bot-threads.md](review-bot-threads.md#resolve-fixed-blocking)),
  turning `operator_approval_labels.label_write` on (the hive then writes
  Prow's `lgtm` and `approved` labels itself on a person's dashboard
  approval, which Prow counts as approval — merge authority under the
  hive's account, [#27979](https://github.com/hivecommons/hive/issues/27979)),
  and turning `reviewer_autoscale` on or raising its `max` are disclosed as
  widening.
- **The endpoint's checks are its own.** A value it refuses, such as an
  autoscale `min` above `max` or an autoscale `agent` the review swarm does
  not dispatch to, comes back as its error, unchanged.
- **A stale preview is refused,** as for `auto_merge.update`, when a named
  field changed after the preview. After the write, `write_confirm` reads the
  settings back and reports the named fields as the hive now holds them
  (`after`), because the endpoint answers only `{"status":"updated"}`.
- The endpoint records a `config_review` audit entry naming you. The op
  merges, approves and closes nothing.

`scanner.settings` changes `scanner.autoscale` through the same owner-only
`PUT /api/config/scanner` endpoint as Settings → Review Gate → Scanner lane.

- Pass only the fields to change inside `autoscale`, for example
  `{"autoscale": {"enabled": true}}`. Accepted fields are `enabled`, `min`,
  `max`, `target_backlog_per_scanner`, `scale_up_cycles`, `scale_down_cycles`,
  `cooldown`, `cpu_per_scanner` and `mem_per_scanner_mb`.
- The preview reads `settings_read` section `scanner` and shows each change
  before and after. Fields already at the requested value are marked
  **No change** and not sent. Unnamed settings are never sent.
- Enabling autoscale or raising its `max` is disclosed as widening: the hive
  can run more scanners and spend more. A `max` of `0` means the default
  ceiling, `4`; the endpoint applies the fleet replica cap.
- `write_confirm` refuses if any named field changed after the preview,
  including a field that needed no change. After writing, it reads the
  section back and reports the named fields as the hive now holds them.
- Unknown fields are refused with the allowed names. The endpoint's owner
  and validation refusals, such as a minimum above the maximum, an invalid
  cooldown or both lanes scaling one agent, come back unchanged.
- The endpoint records a `config_scanner` audit entry naming you.
  This operation merges, approves and closes nothing itself.

`scanner.dedupe_findings` turns `scanner.act_on_dedupe_findings` on or off
through the same endpoint. Pass `{"enabled": true}` or `{"enabled": false}`;
no other scanner setting is sent. Turning it on is disclosed as widening,
because the [dedupe-action sweep](operator-reference/sweeps-and-operations.md#dedupe-action-sweep-dedupe_action)
may then close duplicates it has verified. The change applies on the sweep's
next pass, without a restart.

`sessions.publish` turns `dashboard.sessions.publish` on or off through the
same owner-only `PUT /api/config/dashboard` endpoint as Settings → Dashboard →
Publish specs from sessions. The switch is the owner opt-in for both the
session **Publish spec…** action and starting an RFC from Hive News (see
[Starting an RFC from Hive News](rfc-process.md#starting-an-rfc-from-hive-news)).

- Pass `{"enabled": true}` or `{"enabled": false}`. Only
  `{"sessions":{"publish":...}}` is sent; every other dashboard setting keeps
  its value. A request that matches the saved value is refused as no change.
- The preview reads `settings_read` section `dashboard` and shows the saved
  value before and after, the effective value after the write and its source
  (`sessions.publish_effective`, `sessions.publish_source`). When
  `HIVE_SESSIONS_PUBLISH` is set it decides: the preview says the saved change
  does not take effect until the variable is unset.
- Turning it on is disclosed as widening (the hive files a session's issues
  and pushes the session's own branch with its own GitHub credential, and a
  signed-in owner or read-write user can have it file an RFC started from
  Hive News in any managed repository that is not paused); with the variable
  deciding, as deferred widening. Turning it off removes both the
  **Publish spec…** action and starting an RFC from Hive News. Authorization
  is unchanged and the session never receives a credential.
- `write_confirm` refuses if the saved value, effective value or source
  changed after the preview, then reads back all three.
- The endpoint records a `config_dashboard_settings` audit entry naming you
  and `sessions.publish`. This operation publishes, merges, approves and
  closes nothing itself.

`dashboard.forager_launch` turns `dashboard.forager_launch` on or off through the
same owner-only `PUT /api/config/dashboard` endpoint as Settings → Dashboard →
Forager launch button on the contributor page.

- Pass `{"enabled": true}` or `{"enabled": false}`. Only `{"forager_launch":...}`
  is sent; every other dashboard setting keeps its value. A request that matches
  the saved value is refused as no change.
- On shows the alpha **Use Forager in your browser** section on the contributor
  page's Onboarding tab, above the terminal commands; off (the default) leaves the
  page exactly as it was. The link names only the hive, so it changes no access.
- Keep it off until a full Forager release with `forager-web` is published.
  Forager pre-releases now carry `forager-web`, but the installer skips
  pre-releases. The preview repeats this guidance.
- The preview reads `settings_read` section `dashboard` (`forager_launch`), the
  same value the dashboard shows. `write_confirm` refuses if it changed after the
  preview, then reads it back.
- The endpoint records a `config_dashboard_settings` audit entry naming you and
  `forager_launch`. This operation publishes, merges, approves and closes nothing
  itself.

`governor.general_settings` changes the governor settings on Settings →
General through `PUT /api/config/governor/general-advanced`, the endpoint that
tab saves through. It is owner only. Use it to set the eval interval, to
turn [API budget pacing](operator-reference/runtime-and-quota.md#api-budget-pacing)
on or off, or to turn
[`issues.write_for_floor_tier`](agent-configuration.md#writing-issues-for-the-weakest-model-contributors-use-issueswrite_for_floor_tier)
on or off, or to turn `project.plain_text_agent_footer` (agent footers
without the emoji) on or off, or to set or clear `project.description`, the
hive's one-line summary on a hub's listing.

- **Pass only what changes.** The fields are `eval_interval_s` (10 to 86400),
  `api_budget_pacing` (`true` or `false`), `eval_interval_max_s`,
  `eval_interval_webhook_s`, `webhook_wake_debounce_s`,
  `webhook_wake_min_gap_s`, `conserve_interval_multiplier`,
  `optional_sweep_every_n_cycles`, `provider_budget_probe_interval_s` (for
  these seven, `0` restores the default), `explain_mode` (`off`, `brief`,
  `full`, or empty to clear it), `attribution_trailer`,
  `description` (plain text, one line, at most 200 characters, no markup or
  links; empty clears it), `write_for_floor_tier` and
  `plain_text_agent_footer` (`true` or `false`;
  `settings_read` section `general_advanced` shows their current values, and
  section `project` also reports `plain_text_agent_footer`). An unknown field is refused,
  and the refusal lists the fields that are accepted.
- **Only the fields that differ are sent.** The preview reads the current
  settings and shows each change before and after. A field already at the
  requested value is listed as not sent; if nothing would change, the preview
  is refused.
- **A stale preview is refused.** `write_confirm` reads the settings again
  and refuses if a setting the change names moved after the preview.
- **What it opens is disclosed.** A shorter eval interval, a lower cap or
  multiplier, or turning pacing off lets the hive call GitHub more often, and
  the preview says so. Turning pacing on is not widening, and neither
  direction of `write_for_floor_tier` is: it changes how agents word the
  work items they file for contributors and adds a models marker and a
  missing-parts note to new ones; it never blocks or drops an issue and
  never changes who may take one. Turning it on, the preview also repeats
  the General tab's reminder that the resident agents that write issues
  should run stronger models than your contributors, with those agents and
  the backend and model each runs now (`write_for_floor_tier_writers` in
  `settings_read` section `general_advanced`). It states the facts only.
- The loop reads these settings every cycle, so a change applies from the
  next eval cycle without a restart; `write_for_floor_tier` applies from the
  next kick and the next issue request; `plain_text_agent_footer` applies to
  agent sessions launched after the change, and running sessions keep their
  footer until they restart. It kicks, merges and labels nothing.

```json
{"operation": "governor.general_settings", "args": {"api_budget_pacing": true}}
{"operation": "governor.general_settings", "args": {"eval_interval_s": 300}}
{"operation": "governor.general_settings", "args": {"write_for_floor_tier": true}}
{"operation": "governor.general_settings", "args": {"plain_text_agent_footer": true}}
```

`governor.producer_hold` engages, extends, or releases [Drain mode (producer hold)](agent-configuration.md#drain-mode-producer-hold) through `POST /api/producers/hold`, the same owner-only path the dashboard uses. Read the full Drain mode state at any time with `settings_read` section `producer_hold` (owner only; returns `engaged`, `until`, `reason`, `saved_count`, `set_by`, `set_at`, `producers`, and `exempt`, the roles Drain mode never holds from `governor.drain_exempt_roles`, `brainstorm` by default); `hive_status` and `fleet_status` include only the reduced summary `{engaged, until, saved_count}` under `governor.producer_hold` while a hold is engaged so owner-only metadata stays behind the owner gate.

- **`action` is required:** `"hold"` or `"release"`.
- **Duration (`action: "hold"` only):** pass `for_s` (seconds, e.g. `7200` for 2h or `28800` for 8h) or `until` (future RFC 3339 timestamp), never both; on a new hold, omitting both (or passing `for_s: 0`) creates an unbounded hold until released. Optional `reason` sets the note shown in the banner. `for_s`, `until`, and `reason` are refused with `action: "release"`.
- **Extending an engaged hold:** calling `action: "hold"` while Drain mode is already engaged sends `extend: true` and updates only supplied fields without overwriting the saved original cadences: omitting both `for_s` and `until` preserves the current deadline (pass `for_s: 0` to explicitly remove the deadline), and omitting `reason` preserves the existing reason (so a bare `{"action": "hold"}` on an engaged hold is a no-op).
- **Preview names affected producers:** `write_preview` reads `settings_read` section `producer_hold` and lists the producing agents that will be paused, kept paused, or restored.
- **Exact restore and audit:** `action: "release"` restores every saved `(mode, agent)` cadence byte-for-byte, and both actions write `producer_hold` / `producer_release` audit rows with `via=admin-mcp`.

```json
{"operation": "governor.producer_hold", "args": {"action": "hold", "for_s": 28800, "reason": "overnight drain"}}
{"operation": "governor.producer_hold", "args": {"action": "hold", "until": "2026-12-12T18:00:00Z"}}
{"operation": "governor.producer_hold", "args": {"action": "release"}}
```

### Clanker-requested policy

The [clanker-requested policy](contributor-relay.md#steering-outside-prs-to-the-relay-clanker_requested)
acts on PRs from authors the hive has not approved that did not come through
the contributor relay. Its settings, in brief:

- **Three actions**, hive-wide in
  `project.issue_filter.reporter_trust.clanker_requested_action`: `park` (the
  default: label, hold and one park notice), `close` (one close notice, then
  close) and `report` (no change on GitHub; a `clanker_requested_would_close`
  audit entry). The `clanker_requested` switch turns the hive-wide action on.
- **Per-repository overrides** in `project.repo_policies[]`: an action
  (`off`, `park`, `close` or `report`) that runs even while the hive-wide
  switch is off, a tier set that replaces the hive-wide one, extra approved
  accounts that only add, and notice overrides.
- **Approval sources and defaults.** Any one approves: a trusted association
  or trusted login, a verified, non-revoked contributor in an approved tier
  (default `trusted`, `merger`, `advisor`), or an approved account, matched on
  its account ID.
- **Exemptions.** The hive's App and identities, GitHub bot accounts and relay
  PRs are never parked, closed or reported. No repository setting removes
  them or association approval.
- **Editable notices.** Close and park notices, hive-wide and per repository,
  with the `{linked_issues}`, `{relay_setup_url}` and `{contribute_url}` placeholders and a
  4000-byte limit. No PR receives the same kind of notice twice.
- **Safety limit.** At most 60 automatic closes per repository per hour;
  beyond that the PR is parked and a `clanker_requested_safety_deferred` entry
  is written. Backlog closes and re-closes of an author's reopen do not count.
- **Backlog.** For a repository in `park` or `close`, an owner can close the
  PRs this policy parked after confirming the listed PRs; a changed list
  refuses the confirmation.

What the admin MCP can do with it today:

- **Read.** `settings_read` with section `governor` returns the hive-wide
  values under `reporterTrust` (`clankerRequested`, `clankerRequestedAction`,
  `clankerRequestedApprovedTiers`, `clankerRequestedApprovedUsers`, the
  notices and the built-in defaults) and each repository's `effective` and own
  `value` under `repoClankerRequested`.
- **Watch it work.** `audit_log` with `action: clanker_requested_*` and a
  `repo` lists every park, close, re-close, would-close, safety deferral,
  release and backlog run, with the author's login and account ID, the
  recorded reasons and the actor. The report-first rollout reads these: set
  one repository to `report`, read its `clanker_requested_would_close`
  entries, then switch it to `close`.
- **Write the hive-wide settings.** `project.issue_filter` changes every
  hive-wide `clanker_requested*` key in its `reporter_trust` object; see
  [The clanker-requested PR policy](#the-clanker-requested-pr-policy).
- **Write one repository's overrides.** `repository.clanker_requested`
  (below).
- **Close the parked backlog.** `repository.clanker_requested_backlog`
  (below).

`repository.clanker_requested` sets or clears one repository's overrides
through `PUT /api/config/governor/repos`, the save the repository rows on
**Settings → Repos** use (owner only). `repo` is `owner/repo`, or a bare name
in this hive's org; a repository outside `project.repos` is refused. Name only
the fields that change:

- `action` (`clanker_requested_action`): `close`, `park`, `report` or `off`.
- `approved_tiers` (`clanker_requested_approved_tiers`): the repository's
  whole tier set, which replaces the hive-wide set there. `[]` approves no
  tier in the repository, which differs from inheriting.
- `approved_users` (`clanker_requested_approved_users`): `{add, remove,
  clear}` of GitHub logins. These accounts add to the hive-wide list. The
  preview resolves each added login to its account ID, the lookup the
  dashboard's account editor uses, and refuses a login GitHub does not know.
  `remove` names one of the repository's own accounts by login.
- `close_message` and `park_message` (`clanker_requested_close_message`,
  `clanker_requested_park_message`): the repository's own notice, at most
  4000 bytes.
- `null` on `action`, `approved_tiers`, `close_message` or `park_message`
  removes that override so the hive-wide value applies, and `"clear": true`
  removes every override of the repository.

For example, to close unapproved PRs on one repository and approve one more
account there:

```json
{"operation": "repository.clanker_requested",
 "args": {"repo": "acme/widget", "action": "close", "approved_users": {"add": ["ext-maint"]}}}
```

The preview shows each override before and after and the policy in force
afterwards: the action, the tier set and every approved account. It calls a
change widening when any author is treated more leniently in the repository,
and names each way:

- the action moves down the order `close`, `park`, then `report` or `off`;
- a tier joins the tier set;
- an account joins the approved accounts;
- an override is removed and the hive-wide value that then applies is looser.
  While the hive-wide switch is off, removing the action override turns the
  policy off in that repository.

Removing a repository's own account, emptying its tier set or moving its
action up the order only tightens, and the preview says there is no widening.
If the repository's overrides or the hive-wide values change between the
preview and the confirm, the confirm is refused and nothing is written. The
save is audited as `config_governor_repos` with the clanker-requested values
before and after. The write itself closes, parks and labels nothing, and a
repository that moves to `close` or `report` acts only on PRs opened from then
on.

`repository.clanker_requested_backlog` closes the PRs the policy parked in one
repository, the **Close parked backlog…** dialog on **Settings → Repos**
(owner only). It takes only `repo`, and is offered only where the
repository's effective action is `park` or `close`. The preview lists every PR
it would close, with its author's login and account ID, through
`POST /api/clanker-requested/backlog/preview`, which changes nothing. The list
leaves out released PRs, relay and automation PRs, and PRs whose author is now
approved. At confirm, the op lists the backlog again and refuses the confirm
if the list changed. It then queues exactly the previewed PRs through
`POST /api/clanker-requested/backlog/confirm` with the list's fingerprint,
which the endpoint also refuses on a changed list. The hive closes them at most
10 per poll after any new PRs, re-checks each PR first, posts the close notice
on each, and records a `clanker_requested_backlog_run` audit entry that names
you. Backlog closes do not count toward the hourly safety limit.

```json
{"operation": "repository.clanker_requested_backlog", "args": {"repo": "acme/widget"}}
```

On a hive managed by a hub, upgrade the hub first. The hub's configuration
sync replaces the whole issue filter, and an older hub drops these settings on
its next re-save.

### Contributor queue

The three `contributor_queue.*` operations are the Operations card's queue
controls (Contribute → Operations → Contributor Queue). Each goes through the
endpoint the card uses, so it needs the owner or read-write role, as on the
card: the endpoint refuses anyone else, and a read-only caller is refused at
`write_preview`. Every change is recorded in the audit log, as a card change
is. None of them assigns, labels, approves or merges anything.

- `contributor_queue.order` sets the pinned order (`contribute_queue_order`)
  through `PUT /api/contribute/queue/order`. Pass exactly one of:
  - `order`: the whole pinned list, for example
    `{"order": ["acme/widgets#12", "acme/widgets#7"]}`. `[]` removes every pin.
  - `pin` with an optional `position`: one key inserted, or moved if it is
    already pinned, at that place in the pinned list. `position` counts from
    `0` (the default, the front); a number past the end puts it last.
  - `unpin`: one key removed from the pinned list.
- `contributor_queue.hold` holds or resumes one issue through
  `POST /api/contribute/queue/hold`. It takes `key`, `held` (`true` holds,
  `false` resumes) and, when holding, an optional `reason` of at most 200
  characters, shown in the card's on-hold badge. A held issue is never offered
  until it is resumed.
- `contributor_queue.hold_clear` resumes every held issue through
  `POST /api/contribute/queue/hold/clear`. It takes no arguments.

What the previews show and check:

- **Before and after.** The order endpoint replaces the whole list, so the
  preview reads the stored pinned list (including pins that are not in the
  queue now) and shows it before and after. `pin` and `unpin` edit that list,
  so you never retype the rest. The hold preview shows the issue's hold and
  reason before and after; the `hold_clear` preview lists every issue it will
  resume, with its reason.
- **Keys.** A key must be `owner/repo#number`. It must also be one the queue
  knows: a queue row, a withheld row, or a key already pinned or held. Any
  other key is refused in the preview and nothing is written.
- **Stale previews.** `write_confirm` reads the stored list again. For
  `contributor_queue.order`, the preview is stale when the pinned list is not
  exactly the one the preview showed, because someone saved another order in
  between and confirming would overwrite their edit unseen. For
  `contributor_queue.hold_clear`, it is stale when the hold set changed,
  because confirming would resume an issue the preview did not list. A stale
  confirm is refused and nothing is written; preview again. Issues entering or
  leaving the queue (work assigned, a cooldown ending) do not make a preview
  stale.
- **Widening.** Pinning changes only which admissible issue is offered first,
  so it is not widening. Resuming an issue is: it can be offered to
  contributors again once it passes admission.

The previews read the stored lists through
`GET /api/contribute/queue?controls=1`, which answers owner and read-write
only. A hive too old to answer it says so, and the preview is refused.

`contribute.clanker_grant` gives, changes or removes one contributor's grant to
run one hive agent role in a ClankeR (`hub.clanker_agent_grants`), through the
owner-only `PUT /api/config/governor/hub`. Pass `login`, `role` and `granted`.
`max_runners` caps that contributor's runners of the role (`0` means no cap;
leave it out to keep the current cap). If ClankeRs may not run the role yet,
pass `permit_role: true` to add it to `hub.clanker_agent_roles`. Removing a
grant disconnects that contributor's live runners of the role. To see the
current grants, use `settings_read` section `governor`.

`contribute.admission` changes the contributor model filter, model notice,
and reasoning effort floor (Governor → Hub) through the owner-only
`PUT /api/config/governor/hub` the dashboard uses.

- Pass only what changes: `allow_models` (the whole new list of model
  patterns; `[]` clears it), `reject_unknown_models`, `min_reasoning_effort`
  (a level on the effort ladder, or `""` for no floor), and
  `reject_unknown_effort`. Only changed fields are sent, as the
  `hub.contribute_*` keys.
- Use `accepted_model_names` to replace the readable names shown to
  contributors. Pass `[]` to return to the allowlist-derived notice. Use
  `model_request_url` to set an absolute HTTP or HTTPS request link, or
  pass `""` to restore the default link. Both settings affect the notice
  only.
- Use `model_preference` to replace the order in which models are offered
  work: one group per entry, the most preferred first, patterns separated by
  spaces. `[]` clears it. The preview lists which recent models fall in which
  group. It applies at the next hand-out and admits or rejects nobody. Read
  the result with `settings_read` section `model_preference`.
- The preview reads `settings_read` section `governor` and shows each field
  before and after. It says when a change has no effect: an allowlist with
  `reject_unknown_models` off rejects nobody. It lists display names that
  match no allowlist entry and entries that no name covers. It also warns
  when an enforced regex allowlist needs display names to tell contributors
  what is accepted.
- When the model filter changes, the preview lists which models contributor
  runs reported in the last 30 days would be admitted and which rejected, so
  a pattern that locks out working relays shows before it is confirmed.
- The filter applies at each relay's next connection; relays already
  connected are not disconnected.
- Clearing the allowlist, turning a reject switch off, adding a pattern or
  lowering the effort floor is disclosed as widening.
- `write_confirm` refuses if a named field changed after the preview, then
  reads the settings back.

### Per-contributor model exceptions

`contributor.model_exception` grants or replaces an exception for one
contributor. Pass their GitHub login or profile ID as `contributor_id` and
supply `models`, `min_reasoning_effort`, or both. Model patterns must name a
model. An effort of `none` waives the hive floor for the contributor. Grants
expire 14 days after confirmation by default. Set `expires_in_days` to a value
from 1 to 365, or set `no_expiry: true`. Use `note` to record the reason.

The preview shows the existing exception and the replacement, including its
expiry. It discloses widening and checks up to 100 of the contributor's
runs from the last 30 days for models the exception would admit past the
hive-wide model filter. It explains when model rejection is off or when
the filter already admits matching models.

`contributor.model_exception_clear` takes only `contributor_id` and restores
the hive-wide rules for that contributor's next connection. Both operations
require the owner role and use the same endpoint as the Governor’s Hub
panel. Confirmation refuses if the stored exception changed and reads back
the saved state after a successful write.

### Model effectiveness rank

`dashboard.effective_models` changes **Settings → Dashboard → Model effectiveness
rank** through the owner-only `PUT /api/config/dashboard`. Pass one or more of
`min_merged_prs` and `min_runs` (0–1000), `half_life_days` (0–365), or
`router_aliases` (an object of router alias to model). Only named fields are
saved. `router_aliases` replaces the whole list, so send the aliases to keep too;
`{}` clears it. Read the saved list with `settings_read` section `dashboard`.
Zero uses the environment or default for the minimums and
disables recency weighting for detailed ranking scores.

The preview shows the saved settings and verdict changes on the same data for
the 7-day, 30-day and all-time windows. A positive effective `min_runs` keeps
hive-agent-only rows unranked because they have no contributor runs. Changing
`half_life_days` affects detailed scores, not the Good/Mixed/Poor verdicts.
The preview shows the saved and proposed `router_aliases`, but does not project
the verdict changes they cause.
`write_confirm` refuses if the ranking settings changed after the preview,
then reads back the saved values.

### Activity monitor row actions

The Activity monitor's row actions:

| Operation                               | Button                                                                                                                     |
| --------------------------------------- | -------------------------------------------------------------------------------------------------------------------------- |
| `repository.rescan`                     | Refresh from GitHub                                                                                                            |
| `repository.item_accept_triage`         | Accept triage                                                                                                              |
| `repository.item_needs_human`           | Mark needs-human                                                                                                           |
| `repository.item_blocker_recheck`       | Re-check permissions                                                                                                       |
| `repository.item_blocker_handoff`       | Hand to workflows lane                                                                                                     |
| `repository.item_blocker_close_partial` | Mark partially-addressed and close                                                                                         |
| `repository.item_decision`              | Decide: approve, direction, close-superseded, close-wontfix, close-read, close-issue, adopt, adopt-now, re-author, reroute, release-queue |
| `repository.item_delegate`              | Let hive decide; read the outcome with `delegated_decision_status`                                                         |
| `repository.item_claim_release`         | Release claim (owner only): releases the claim someone else holds, with a reason; the preview names holder, kind, since    |

The merge answers are not available, and a delegated decision made here never
queues an auto-merge.

`repository.item_claim_release` sends the request `hivectl unclaim --force`
sends, `DELETE /api/claims/{owner}/{repo}/{number}` with `force` and your
reason. The endpoint refuses it from anyone but a hive owner. The release posts
the ledger line, removes the `hive/claimed-by-…` label and updates the stage as
the holder's own release does, and the audit log records `claim_release` with
you, the previous holder and the reason. `write_confirm` is refused if the
claim changed after the preview. `claims_list` with `owner`, `repo` and
`number` reads that one issue's claim.

### Operator PR notifications

The three operations behind Settings → Notifications → PR notifications send the
same requests the panel sends, so a confirmed change is the change the dashboard
would make, with the same role gate, validation and durable store
(`notifications.pr_events` is read with `settings_read` section
`pr_notifications`, above).

- **`pr_events_set`** changes the hive-wide switch and tuning through the
  owner-only `PUT /api/notifications/pr-events`: `enabled`,
  `settle_window_seconds` (0 is the 5m default, -1 sends at once),
  `burst_threshold` (0 is the default 5, -1 disables coalescing),
  `burst_period_seconds` (0 is the 2m default) and `allowed_channels` (empty
  allows every configured channel). The preview reads the current values and
  shows each before → after; `write_confirm` is refused if they changed after
  the preview. Saving enabled or disabled also regenerates the managed
  `dashboard-notify-pr-*` hooks, and the write is audited as `config_pr_events`.
- **`pr_prefs_set`** changes your own preferences through
  `PUT /api/notifications/pr-prefs`. `events` maps an event (`merged`,
  `closed`, `sent_back`, `stalled`, `needs_decision`,
  `ready_for_human_merge`) to the fields to change: `enabled`, `channels`
  (`{kind, name}` objects chosen from the hive's allowed channels), `repos`,
  `stages`, `authors`, `author_kinds` and `digest`. A named list replaces the
  stored one; an omitted field keeps its value, and every event you did not
  name keeps its own settings and its filters. The endpoint's store always
  addresses your own record, so nobody else's preferences can be changed. The
  preview reads your preferences and shows each event before → after;
  `write_confirm` is refused if they changed after the preview. Audited as
  `config_pr_prefs`.
- **`pr_follow_set`** watches or unwatches one PR for you with `watching` and
  `repo` + `number`, through the read-write `POST /api/pr-follow` the Activity
  monitor's Watch / Unwatch action sends. A watched PR notifies you for every
  event you enabled, through to merge or close, regardless of your filters. The
  preview reads your watch list and refuses a change already in effect;
  `write_confirm` is refused if the list changed after the preview. The change
  is recorded as your own operator action.

Every notice a hive sends or suppresses is audited as `notify_pr_sent` or
`notify_pr_suppressed` with its reason, so `audit_log` with
`action: "notify_pr_*"` answers why a notice did or did not arrive. None of
these operations writes to a pull request.

Anything not listed is refused. The assistant must not approximate it by
combining other operations.

## Troubleshooting

| Symptom                                                        | Cause and fix                                                                                                                                                                                                                                                                                                                                                                                                               |
| -------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| "confirmation was previewed by another caller"                 | Only the caller who ran `write_preview` can confirm it. Preview the write again yourself.                                                                                                                                                                                                                                                                                                                                   |
| A write is refused, or `metadata.preview.enabled` is `false`   | Read the note on the write tools, or the reason `exclusion_catalogue` returns. On the HTTP endpoint, ask the owner to turn on **Allow admin MCP writes** on Settings → Channels (it overrides `HIVE_ADMIN_MCP_ENABLE_WRITES` once used). On the stdio binary, set `HIVE_ADMIN_MCP_ENABLE_WRITES=1` in its environment. Otherwise the caller has a read-only role on this hive, or the request carries no verified identity. |
| `select_hive` fails: "unreachable host"                        | Check the address and network.                                                                                                                                                                                                                                                                                                                                                                                              |
| `select_hive` fails: "wrong dashboard token"                   | The roster token does not match that hive.                                                                                                                                                                                                                                                                                                                                                                                  |
| `select_hive` fails: "direct-route spoke refused shared token" | That spoke needs per-user access and cannot be administered with a token.                                                                                                                                                                                                                                                                                                                                                   |
| 401 or 403 from a hive hosted by the hub                       | The GitHub token is invalid or expired, or your login has no role on that hive. Check the token with `curl -sH "Authorization: Bearer <token>" https://api.github.com/user`, and ask the hive's owner for access.                                                                                                                                                                                                           |
| 405 on the HTTP endpoint                                       | You sent a GET; use POST.                                                                                                                                                                                                                                                                                                                                                                                                   |
| Confirmation expired, or wrong hive                            | Run `write_preview` again on the hive you want to change.                                                                                                                                                                                                                                                                                                                                                                   |

For the design record behind this feature, see
[`design/admin-mcp.md`](design/admin-mcp.md).
