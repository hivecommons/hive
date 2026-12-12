# Token-access audit log (`/var/run/hive-metrics/token-access.jsonl`)

The token-access log records each time an agent *used* a GitHub credential:
every `gh` CLI invocation through the wrapper and every git credential lookup
through the credential helper. It answers "which agent touched GitHub, when,
and with what command" - the question the general
[audit log](audit-log.md) (`/data/audit.jsonl`) does not, because that file
records dashboard/hive actions, not per-agent credential use.

Until now the only trace of this log in the docs was a single route row in the
[API reference](api-reference.md). This page defines its writers, schema,
lifecycle, and - just as important - what it does **not** capture.

## Writers and line schemas

One JSON object per line (JSONL), append-only. Two shell writers, each emitting
its own shape:

**`bin/gh-wrapper.sh`** - on every `gh` call by a hive agent (not in
contributor mode), after the per-agent scoped token gate passes:

```json
{"ts":"2026-09-08T13:10:37Z","agent":"guide","uid":1201,"op":"gh","cmd":"gh pr view 6347 --json title"}
```

**`bin/git-credential-hive.sh`** - on every credential `get` (i.e. every
clone, fetch, and push against the configured GitHub host):

```json
{"ts":"2026-09-08T13:10:41Z","agent":"guide","uid":1201,"op":"git-credential","host":"github.com"}
```

| Key | Present for | Meaning |
| --- | --- | --- |
| `ts` | both | RFC 3339 UTC timestamp. |
| `agent` | both | Agent name - `HIVE_AGENT` (gh) / `AGENT` (git); `"unknown"` when unset. |
| `uid` | both | Numeric UID of the writing process (`id -u`). |
| `op` | both | `"gh"` or `"git-credential"`. |
| `cmd` | `op:"gh"` only | The full command line, `"gh "` + all arguments verbatim, cut to fit the size bound below. |
| `cmd_bytes` | `op:"gh"`, truncated `cmd` only | The original byte length of `cmd` before it was cut. |
| `host` | `op:"git-credential"` only | The host git asked a credential for; `"unknown"` when git sent none. |

Each event is size bounded (#23387). The wrapper cuts a `cmd` longer than
6144 bytes, and the hive ingester reads spool files up to 64 KiB and cuts
`cmd` again so every log line fits 8 KiB (`tokenAccessMaxEventBytes`). A cut
`cmd` keeps the command and its leading arguments and ends in
` ...[truncated]`, with `cmd_bytes` holding the original length. Only a spool
file over 64 KiB, or an event still over 8 KiB without its `cmd`, is dropped.

`cmd` is recorded **verbatim and unredacted** - it includes `--title`,
`--body`, repo names, and anything else the agent passed on the command line.
That is why the read API below is owner-gated. It is also why nothing secret
may ever be passed to `gh` as an argument.

## Reading it: `GET /api/token-access`

`handleTokenAccess` (`pkg/dashboard/api.go`) serves the log to the dashboard:

- **Owner role required** (#3936, CWE-284). The log enumerates the hive's
  entire GitHub operation history including full `gh` arguments, so it is
  gated at owner, consistent with config download and self-upgrade.
- **Last 100 lines only** (`tokenAccessMaxEntries`). The file itself is
  append-only and unrotated; the API is a tail, not a query surface.
- Each line is passed through as raw JSON (`{"entries":[...]}`); a malformed
  line is passed through malformed. Parse defensively.
- If the file is unreadable the response is
  `{"entries":[],"error":"no audit log"}` - indistinguishable in the
  `entries` field from a hive that has done nothing. Check `error`.

## Lifecycle and permissions

The log lives in `/var/run/hive-metrics`, which is deliberately `0755
dev:node` and **not agent-writable** (#4044: its `agent-tokens/` subdirectory
holds the bot-identity file the gh-wrapper author gate trusts, and the same
no-agent-writes rule covers the parent). Agents therefore cannot create the
file; the container entrypoint (`src/deploy/entrypoint.sh`) pre-creates it as
`dev:node 0664` (#6106) so that only this one file in the directory accepts
agent appends.

Both writers append inside a `{ ...; } 2>/dev/null || true` group, so a failed
append is **silent by design** (#4043/#6106 - an audit append must never break
or noise up a `gh` call or a git fetch). Consequences:

- On a hive whose entrypoint predates the pre-creation fix (#6106), every
  append fails silently and the log is empty forever. **An empty log is not
  evidence of no GitHub activity.**
- `/var/run/hive-metrics` is not a volume in the standard deployments (it is
  neither on `/data` nor a tmpfs mount): the log lives in the container's
  writable layer, nothing rotates or truncates it, and it is lost whenever the
  container is recreated (image upgrade, pod reschedule). Treat it as a
  recent-activity window, not an archive. The durable accountability record is
  [`/data/audit.jsonl`](audit-log.md).

## Contributor-side counterpart: relay `command` rows

Contributor-mode `gh` calls are not written here (see below). On a
contributor's own machine the relay can record them instead, in its **local**
`~/.config/hive/relay-activity.jsonl`, when the hive's audit level is
`commands` or `reasoning`
([contributor-relay.md](contributor-relay.md#local-audit-levels-hivectl-hives-audit),
[#13456](https://github.com/hivecommons/hive/issues/13456)). Those rows reuse
this log's `ts`/`op`/`cmd` keys so the two can be read with the same tools, and
add the fields a contributor needs to reconstruct a task:

```json
{"v":2,"level":"commands","event":"command","ts":"2026-10-01T10:01:00.000Z","task_id":"1234","task_gen":1,"op":"git","cmd":"git push origin HEAD","cwd":".","exit":0,"duration_ms":812,"pid":4242,"capture":"shim","remote":"origin","refspec":"HEAD"}
```

Unlike this log, `cmd` there is **redacted before the row is built**
(`--token`, `Authorization:` headers, `GH_TOKEN=`, `x-access-token:` URLs and
the relay's secret patterns become `[redacted]`), the real exit status is
recorded, and nothing leaves the machine. They are written by a `gh`/`git`
`PATH` shim that the relay prepends only to the environment of the CLI it
launches.

## Hash chain

Since [#19439](https://github.com/hivecommons/hive/issues/19439) the hive
seals every row it ingests with the same hash chain as
[`/data/audit.jsonl`](audit-log.md#hash-chain): each row gains `seq`,
`prev_hash` and `row_hash` (SHA-256 over the row's RFC 8785 canonical JSON,
`row_hash` removed). Rows are written in that canonical form, so key order
in the file is sorted. Chain fields an agent puts in its own event are
overwritten; an agent cannot choose its place in the chain.

- Rows from before the upgrade carry no chain fields and are reported as
  legacy rows. The first row the hive ingests afterwards starts the chain
  (`seq` 1, no `prev_hash`) and is its genesis checkpoint.
- The hive reads the head from the file once per process and then keeps it in
  memory. If the file is rewritten while the hive runs, the next row still
  links to the head the hive remembers, so the rewrite shows up as a break.
- The log is lost when the container is recreated (see below); the chain then
  starts again at `seq` 1 on the new file.

Verify it with:

```sh
hive audit-verify --token-access [--json]
```

Exit status: 0 intact, 1 problems found, 2 the log could not be read. Unlike
the audit log, the hub holds no copy of this chain's head yet, so a cut-off
tail or a fully rebuilt chain is not visible to the verifier.

## What it does NOT capture

- **Contributor-mode `gh` calls** - the gh-wrapper append runs only on the
  non-contributor branch; see the relay `command` rows above.
- **Anything that bypasses the wrappers** - direct `curl` to the GitHub API,
  MCP GitHub tools, or a raw `gh` binary invoked outside the wrapper `PATH`
  shim writes no line here.
- **Whether the call succeeded** - a line means the credential was handed out
  / the command was launched, not that GitHub accepted it.
- **git-over-ssh** - the credential helper answers only for `https`.

Use it to attribute *which agent* drove observed GitHub traffic and when; do
not use it as a complete or durable ledger of GitHub effects. For those, use
GitHub's own audit surfaces and `/data/audit.jsonl`.
