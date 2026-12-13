# Hub MCP

On v6, `POST /api/hub/mcp` on the **hub** lists hives; it does not operate
on a spoke. It uses the same stateless JSON-RPC 2.0 format as the
[admin MCP](admin-mcp.md#http-endpoint): one request per POST, a 64 KiB
request limit, and tool results in a text content block containing `data`.

Sign in to the hub and send its `hive_hub_user` session cookie. The POST
must include a same-origin `Origin` or `Referer`. Missing or invalid
sessions return 401. Spoke credentials and GitHub bearer tokens are not
accepted on this endpoint.

Use `tools/list` to discover the single read-only tool, or call it directly:

```json
{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_hives","arguments":{}}}
```

The list includes public registry hives and private hives the caller is
already authorized to see as an owner, including the caller's own BYO
registrations. Each row has `id`, `name`, `hive_type`, `online`, and
`heartbeat_age_seconds` (`null` if no usable heartbeat is known). Online
means the hub received a heartbeat within five minutes. The result is
ordered by hive ID; pass `next_offset` back as `arguments.offset` when
present. No credential fields are returned. The hub logs each POST's
actor, tool or protocol operation, and outcome without logging arguments
or credentials.
