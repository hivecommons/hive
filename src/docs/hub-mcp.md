# Hub MCP

On v6, `POST /api/hub/mcp` on the **hub** lists hives and reports their
heartbeat health; it does not operate on a spoke. It uses the same stateless JSON-RPC 2.0 format as the
[admin MCP](admin-mcp.md#http-endpoint): one request per POST, a 64 KiB
request limit, and tool results in a text content block containing `data`.

Sign in to the hub and send its `hive_hub_user` session cookie. The POST
must include a same-origin `Origin` or `Referer`. Missing or invalid
sessions return 401. Spoke credentials and GitHub bearer tokens are not
accepted on this endpoint.

Use `tools/list` to discover the two read-only tools, `list_hives` and
`fleet_health`, or call one directly:

```json
{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_hives","arguments":{}}}
```

The list includes public registry hives and private hives the caller is
already authorized to see as an owner, including the caller's own BYO
registrations. Each row has `id`, `name`, `hive_type`, `online`, and
`heartbeat_age_seconds` (`null` if no usable heartbeat is known). Online
means the hub received a heartbeat within five minutes. The result is
ordered by hive ID; pass `next_offset` back as `arguments.offset` when
present. No credential fields are returned.

## fleet_health

```json
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"fleet_health","arguments":{}}}
```

`fleet_health` returns one row per hive the caller owns: hosted hives the
caller created or holds an unexpired owner grant on (hub admins see every
hosted hive), and the caller's own BYO registrations. This is the same
owner-only boundary as the hive status endpoint. Public hives and read or
read-write grants are not enough, and other hives are omitted.

Each row has `id`, `name`, `hive_type`, `online`,
`heartbeat_age_seconds`, `version`, and:

- `agents`: counts of `running`, `stopped`, `paused`, `quota_exhausted`
  and `needs_login` agents.
- `agent_details`: per agent `name`, `state`, `backend`, `enabled`,
  `paused`, `quota_exhausted` and `needs_login`.
- `providers`: per backend provider `provider`, `auth_state` and
  `availability_state`.
- `quota`: `budget_current_spend`, `budget_limit`, `budget_exhausted`
  (`null` when the spoke did not report them), `provider_limit_hive_wide`
  and `provider_limit_agents`.
- `disk`: the spoke's `/data` volume `bytes`, `capacity_bytes`, `percent`
  and `guard_tripped`, or `null` when not reported.

Values come only from what the spoke last reported over its heartbeat; the
hub does not contact the spoke or hold per-hive admin credentials. Spokes
do not report a model ladder over the heartbeat yet, so the per-agent
`backend` is the only model routing signal. Free-text errors, URLs and
credential fields are never returned. Rows are ordered and paged like
`list_hives`.

## Audit

The hub logs each POST's actor, tool or protocol operation, and outcome
without logging arguments or credentials.
