# Hub MCP

On v6, `POST /api/hub/mcp` on the **hub** lists hives, reports their
heartbeat health, reads the public registry, and forwards a small set of
writes to one hosted hive at a time. It uses the same stateless JSON-RPC 2.0 format as the
[admin MCP](admin-mcp.md#http-endpoint): one request per POST, a 64 KiB
request limit, and tool results in a text content block containing `data`.

Sign in to the hub and send its `hive_hub_user` session cookie. The POST
must include a same-origin `Origin` or `Referer`. Missing or invalid
sessions return 401. Spoke credentials and GitHub bearer tokens are not
accepted on this endpoint. The one other credential is a scoped read-only
Hub MCP token sent as `Authorization: Bearer hmt_...`; see [Tokens](#tokens).

Use `tools/list` to discover the read-only tools (`list_hives`,
`fleet_health`, `list_registry` and `contributor_trust_tiers`) and the two
write tools (`write_preview` and `write_confirm`, see [Writes](#writes)), or
call one directly:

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
- `agent_details`: per agent `name`, `state`, `backend`, `model` (omitted
  when the spoke did not report one), `enabled`, `paused`,
  `quota_exhausted` and `needs_login`.
- `providers`: per backend provider `provider`, `auth_state` and
  `availability_state`.
- `quota`: `budget_current_spend`, `budget_limit`, `budget_exhausted`
  (`null` when the spoke did not report them), `provider_limit_hive_wide`
  and `provider_limit_agents`.
- `disk`: the spoke's `/data` volume `bytes`, `capacity_bytes`, `percent`
  and `guard_tripped`, or `null` when not reported.

Values come only from what the spoke last reported over its heartbeat; the
hub does not contact the spoke or hold per-hive admin credentials. Spokes
report each agent's effective backend and model over the heartbeat;
reasoning effort is not reported, so those two are the routing signal
exposed. Free-text errors, URLs and
credential fields are never returned. Rows are ordered and paged like
`list_hives`.

## list_registry

```json
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_registry","arguments":{}}}
```

`list_registry` returns the hives the public registry (`GET /api/registry`)
already shows to anyone, hosted and self-hosted alike. Each row has `id`,
`name`, `hive_type`, `org`, `repos`, `version`, `online` and
`heartbeat_age_seconds`. Unlike `list_hives`, it never adds the caller's own
private hives. Being listed grants no access to a hive. Rows are ordered and
paged like `list_hives`.

## contributor_trust_tiers

```json
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"contributor_trust_tiers","arguments":{"login":"octocat"}}}
```

`contributor_trust_tiers` takes a `login` and returns one row per public hive
whose public leaderboard lists that contributor: `hive_id`, `hive_name` and
`trust_tier`. The login matches without regard to case. These are the same
tiers the public registry already publishes. Each hive sets its own tier; a
tier on one hive grants nothing on another, and this tool changes nothing.
Rows are ordered and paged like `list_hives`.

## Writes

The hub can forward a write to **one hosted hive per call**, through that
hive's own [admin MCP preview and confirm](admin-mcp.md#writes). The
operations are:

| Operation       | Does                                 | Arguments          |
| --------------- | ------------------------------------ | ------------------ |
| `agent.backend` | Set an agent's backend               | `agent`, `backend` |
| `agent.model`   | Set an agent's model                 | `agent`, `model`   |
| `agent.nudge`   | Kick an agent with a verbatim prompt | `agent`, `prompt`  |
| `agent.pause`   | Pause an agent's lane                | `agent`            |
| `agent.resume`  | Resume an agent's lane               | `agent`            |

The arguments are the admin MCP's own; see
[Registered operations](admin-mcp.md#registered-operations).

1. **`write_preview`** with `hive`, `operation` and `args`. Nothing changes.
   The answer is the hive's own preview with its `confirmation_id`, and
   `hive` set to the hive you named.
2. **`write_confirm`** with the same `hive` and the `confirmation_id`. The
   hub sends a confirm only for a `confirmation_id` it returned to you from a
   `write_preview` on that hive that has not expired or already run. It keeps
   these in memory, so after a hub restart you preview again.

```json
{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"write_preview","arguments":{"hive":"hosted-example","operation":"agent.pause","args":{"agent":"scanner"}}}}
{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"write_confirm","arguments":{"hive":"hosted-example","confirmation_id":"<id from the preview>"}}}
```

Who may write:

- **Your role on that hive, checked at both steps.** You need owner or
  read-write on the hive: its owner, or an unexpired grant. A hub session alone
  is not enough, a read grant is not enough, and hub admin is not a role on a
  hive. A grant removed after the preview refuses the confirm.
- **The hive decides too.** The hub sends the call to the hive's own
  `/api/admin/mcp` at `https://<hive>.<spoke domain>`, the same request your
  browser makes to that hive. The hive resolves your role again, refuses a
  confirmation previewed by someone else, checks its
  `admin_mcp.writes_enabled` switch again at confirm, and records the write in
  its own audit log as you.
- **No per-hive credential.** The hub forwards only your own hub session to
  the hive. It never reads, sends or stores a hive's dashboard token or any
  other per-hive credential, and it copies no response header back. Results
  pass through the same credential masking as admin MCP reads.

A refused write still answers with a result, carrying `hive`, `error` and
`message`:

| `error`                          | Meaning                                                                                       |
| -------------------------------- | --------------------------------------------------------------------------------------------- |
| `no_write_role`                  | You hold no owner or read-write role on that hive, or the hub has no hosted hive by that ID.  |
| `self_hosted_writes_unsupported` | The hive is self-hosted. Hub writes reach hosted hives only; use that hive's own admin MCP.   |
| `unknown_confirmation`           | The hub issued no unexpired `confirmation_id` with that value to you for that hive.           |
| `hive_refused`                   | The hive refused the call, for example because its writes are off; `message` says why.       |
| `hive_unreachable`               | The hub could not reach the hive.                                                             |
| `invalid_hive_response`          | The hive's answer could not be read.                                                          |

An operation outside the table above, or a `hive` that is not a single
lowercase DNS label, is an invalid-arguments error.

## Audit

The hub logs each POST's actor, tool or protocol operation, and outcome
without logging arguments or credentials. For `write_preview` and
`write_confirm` the record also names the `target` hive and the `operation`
(at confirm, the operation recorded at preview, whatever the outcome), and the outcome is `ok` or the `error` code above. The hive keeps its own
audit record of a confirmed write.

## Tokens

An agent that cannot hold a browser session can read one hive through a scoped
token. A token is read-only and covers a single hive.

- **Only the hive's owner can mint one.** That means a hosted hive's recorded
  owner, an unexpired owner grant on a hosted hive, or a self-service hive's
  owner. Hub admin and read-write roles are refused with 403.
- **Read-only, one hive.** `tools/list` shows no write tools, and `list_hives`
  and `fleet_health` return only that hive.
- **Checked on every call.** The minter must still own the hive. If they lose
  ownership, or are blocked, the token answers 401.
- **Short-lived.** 30 days by default, 90 at most (`days`). Each owner can hold
  20 live tokens.
- **Stored as a hash.** The raw token is shown once, at mint. Mint, use and
  revoke are audited by token ID.
- **Hub session only.** A token cannot mint, list or revoke tokens.

Manage tokens with a signed-in hub session (same-origin `Origin` or `Referer`):

| Request | Result |
|---|---|
| `POST /api/hub/mcp/tokens` with `{"hive":"<id>","days":30}` | 201 with `token`, `id`, `hive`, `expires_at`. `days` is optional. |
| `GET /api/hub/mcp/tokens` | Your live tokens (no secrets). |
| `DELETE /api/hub/mcp/tokens?id=<id>` | Revokes one of your tokens; 404 if none matches. |

The token store is one file on the hub's volume and assumes a single hub
replica. If the file is unreadable, minting and token calls fail instead of
discarding the stored tokens.
