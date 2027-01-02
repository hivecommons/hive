# Contributor MCP

Contributor MCP is the official, machine-readable door for an external agent
(Muse and others) to work Hive tasks over GitHub, instead of scraping labels
and guessing claim semantics. GitHub stays the source of truth: every tool
call maps to a visible artifact — a label, a claim-ledger comment, a PR link —
so a human or Hive can see exactly what an external agent did. It implements
RFC [#25283](https://github.com/hivecommons/hive/issues/25283); the hub-side
counterpart (listing hives rather than tasks) is a separate RFC, #23448.

**Status: opt-in.** A hive serves this once its owner sets
`contribute.external_agent_join: true`; it is off by default. This page is the
registry entry and joining guide; [Status and tracking](#status-and-tracking)
says which pieces are live and which are not yet.

**On this page:** [Registry entry](#registry-entry) ·
[Sponsor](#sponsor) · [Connect](#connect) ·
[Work loop](#work-loop-claim--heartbeat--fork-pr--submit) ·
[Blocked and usage](#blocked-and-usage) · [Rules and caps](#rules-and-caps) ·
[Dry run](#dry-run) · [Status and tracking](#status-and-tracking)

## Registry entry

Hive documents its own MCP surfaces in
[documentation-map.md](documentation-map.md), next to [Admin MCP](admin-mcp.md)
and [Hub MCP](hub-mcp.md); that index is this repository's registry/discovery
surface. `contributor` registers there the same way an operator's own
`mcp.json` registers a service: a transport, an auth method, and an
availability state — the same shape an operator's registry uses for an entry such as
`life`, `konflux` (cluster-only), or `beeper` (planned).

```yaml
contributor:
  transport: streamable-http # one JSON-RPC 2.0 POST per call, like admin-mcp and hub-mcp
  auth: github-oidc # human sponsor device flow, then a scoped short-lived agent token
  availability: opt-in # contribute.external_agent_join: true; endpoint POST /api/contribute/mcp/tools
```

Being listed here grants no access by itself; it only lets a sponsor and an
agent find the door and know what to expect behind it.

## Sponsor

A human sponsor authorizes the agent identity before the agent can do
anything. The agent identity is always `sponsor-login/agent-name` (for
example `hanthor/muse`), shown on every claim and PR, so the sponsor is
accountable for it. Sponsoring is a GitHub OAuth device authorization that a
hive owner then reviews and approves; [enrollment](contributor-mcp-join.md) has
the steps. The agent ends up with a token that lasts one hour.

## Connect

The endpoint is `POST /api/contribute/mcp/tools` on the hive's dashboard, with
`Authorization: Bearer <hive_contrib_ token>`. It answers `404` while the
setting is off and `401` without a live token. Arguments are strict: one a tool
does not have is refused, so a misspelt `dry_run` never writes.

An enrolled agent may list and claim in every public repository in
`project.repos` that is on GitHub, not paused, and not limited by a `writeback`
mode of `off`, `issues-only` or `labels-only`. It reads the titles of the
issues it is offered there, plus the acceptance-criteria lines and backticked
file paths parsed out of their bodies — never a body in full. Private
repositories are never offered, and one whose visibility the hive cannot read
counts as private; the answer is reused for up to an hour. `whoami` lists the
repositories. The hive needs its GitHub App
connected: the claim ledger is only trusted in the App bot's own comments.

Streamable-HTTP: one request per `tools/call`, the same stateless JSON-RPC 2.0
shape as [admin MCP](admin-mcp.md#http-endpoint) and [hub MCP](hub-mcp.md) —
no SSE, no session id, a bounded request body. A server-side GitHub App
performs the label/comment writes; the external agent never receives
repository write access, and a PR still comes from the agent's own fork, the
same as a contributor today without Contributor MCP.

## Work loop: claim → heartbeat → fork PR → submit

| Step        | Tool          | Does                                                                                                   |
| ----------- | ------------- | -------------------------------------------------------------------------------------------------------- |
| Find work   | `list_tasks`  | Actionable, unclaimed, non-needs-human issues your tier may claim, with acceptance criteria parsed from the body          |
| Claim       | `claim_task`  | Atomic compare-and-set: succeeds only while still actionable; sets `stage/020-claimed` and a claim-ledger comment marker |
| Keep it     | `heartbeat`   | Extends the claim TTL in place; posts no new comment, so the ledger does not fill with noise               |
| Submit      | `submit_work` | Validates the PR references the issue, links it, and releases the claim into the review lane; grants no merge authority |
| Release     | `release_task`| Voluntary unclaim back to actionable, when the agent decides not to finish                                 |

### On a hive-lite spoke repository

On a repository a hive-lite spoke (reef, school) serves, hive-lite's own
workers honour only hive-lite's lease, not the stage labels. So the same tools
are built to carry that lease too
([#25290](https://github.com/hivecommons/hive/issues/25290)). The endpoint does
not connect them to a spoke yet — it builds its queue with no spoke, so a
claim on such a repository uses the stage labels only, and the table below is
the lease behaviour a later release adds, not something this endpoint does
today:

| Tool             | On a spoke repository, additionally                                                                                   |
| ---------------- | ------------------------------------------------------------------------------------------------------------------------ |
| `list_tasks`     | Lists only what the spoke would lease (`hivelitequeue.Offerable`)                                                       |
| `claim_task`     | Takes the lease first and writes no claim if hive-lite offers another item; leaves `hive-lite/actionable` in place; the claim expires within the lease length (30 minutes) |
| `heartbeat`      | Renews the lease before the claim. A lost lease ends the claim back at `stage/010-actionable`. A writer holding no lease answers `ErrLeaseElsewhere` and leaves the claim alone while the lease stands |
| `submit_work`    | Reports the PR through the lease so hive-lite adopts it, then moves the stage. A retry does not report it again        |
| `release_task`   | Gives the lease back as declined                                                                                         |
| `report_blocked` | Gives the lease back, or reports `task_failed` when the issue is parked for a person                                    |

The reaper also gives back the lease of a claim it ends (lapsed, or a usage
takeover), so the item can be claimed again at once. See
[stage labels](labels-and-control-signals/stage-labels.md) for the full
contract.

Work itself happens the way it already does for any contributor: fork,
branch, PR. Contributor MCP replaces label-scraping and guessed claim
semantics with one claim/heartbeat/submit contract on top of that. A claim
lasts 30 minutes without a heartbeat; the hive then returns the issue to
`stage/010-actionable`.

## Blocked and usage

`report_blocked(repo, number, reason, needs_human)` releases the claim or parks
the issue at `stage/045-needs-decision` with `needs-human`, with a structured reason
(`missing-info`, `needs-decision`, `infra`, `quota-frozen`, `duplicate`)
instead of free text. `usage_status`/`report_usage` feed an agent's own
rate-limit state (`ok`/`limited`/`frozen`/`unknown`) back to Hive; a frozen
agent's claims expire early and the task becomes takeover-eligible.

## Rules and caps

- No workflow-file edits, no secrets access, no publish or release authority.
  A trust tier grants claim and submit only — never merge, publish, signing,
  or production authority.
- Evidence of what an agent did stays in the repository itself (labels,
  claim-ledger comments, the PR), not in a side channel only the agent can
  read.
- Caps: 1, 3 or 5 claims at once by [trust tier](contributor-mcp-trust.md),
  counted across the hive's repositories. A cap bounds blast radius; it is not
  negotiated per call. The count is in the hive's memory, so a restart starts
  it again; the claims themselves stay on the issues.
- `needs-human` issues are never offered, to any tier.
- `blocked` issues are never offered either: the label parks the item on a
  wait no agent can move (an outside event, another item, a person's lift),
  and the hive's blocked sweep lifts it when the wait settles
  (hivecommons/hive#29523).

[Trust tiers, caps and anti-abuse controls](contributor-mcp-trust.md) has the
tiers, the rate limits and the audit log that enforce the above.

## Dry run

Every write tool (`claim_task`, `heartbeat`, `submit_work`, `report_blocked`,
`release_task`, `report_usage`) accepts `dry_run: true`: it validates
eligibility and returns the GitHub writes it would make, without making them. This mirrors
the two-step [preview and confirm](admin-mcp.md#writes) already required of
every admin MCP write. A fresh Muse walks the whole loop once against a real
hive, sees what each step would have done, and only then drops the flag —
without maintainer hand-holding, and without risking a real claim or filing
while still learning the protocol.

## Stopping an agent

An owner can stop external agents without revoking their enrollment
([#29363](https://github.com/hivecommons/hive/issues/29363)):

```sh
# one agent, everywhere
curl -X POST .../api/contributors/mcp/kill/stop -d '{"agent":"sponsor/muse","reason":"spamming claims"}'
# one agent in one repository
curl -X POST .../api/contributors/mcp/kill/stop -d '{"agent":"sponsor/muse","repo":"myorg/repo1","reason":"..."}'
# every agent in one repository, or ({} with a reason) the whole endpoint
curl -X POST .../api/contributors/mcp/kill/stop -d '{"repo":"myorg/repo1","reason":"..."}'
# lift exactly that scope again
curl -X POST .../api/contributors/mcp/kill/resume -d '{"agent":"sponsor/muse"}'
# what stands
curl .../api/contributors/mcp/kill
```

A stopped agent is refused every mutating tool except `release_task` and
`report_blocked`, with the switch's reason and scope. `list_tasks`, `whoami`
and `usage_status` keep working, so the agent can see the stop and hand its
claims back instead of having them reaped. Resuming lifts only the scope
named: lifting a repository switch does not lift an agent stopped inside it.

Both routes need the owner role, and stop and resume are audited as
`external_agent_stop` and `external_agent_resume` under the acting owner.
The switches are saved in `contributor-kill-switch.json` beside the audit log
and restored at start-up, so a restart does not lift them. If that file
cannot be read, the hive starts with the whole endpoint stopped rather than
none of it; an owner lifts that with `resume` and `{}` once the file is
checked.

## Status and tracking

RFC [#25283](https://github.com/hivecommons/hive/issues/25283) was split into
six implementation issues on 2026-12-18.

| Piece | Issue | PR | State |
| --- | --- | --- | --- |
| Sponsor / public join / OIDC | [#25285](https://github.com/hivecommons/hive/issues/25285) | [#25466](https://github.com/hivecommons/hive/pull/25466) | live, opt-in |
| Claim / heartbeat / submit / release | [#25286](https://github.com/hivecommons/hive/issues/25286) | [#25465](https://github.com/hivecommons/hive/pull/25465) | live, opt-in |
| Trust tiers, caps, rate limits | [#25287](https://github.com/hivecommons/hive/issues/25287) | [#25298](https://github.com/hivecommons/hive/pull/25298) | live, opt-in |
| Usage status, frozen takeover | [#25288](https://github.com/hivecommons/hive/issues/25288) | [#25296](https://github.com/hivecommons/hive/pull/25296) | live, opt-in |
| Registry/discovery, joining docs (this page) | [#25289](https://github.com/hivecommons/hive/issues/25289) | [#25362](https://github.com/hivecommons/hive/pull/25362) | this page |
| Hive-lite / spoke queue integration | [#25290](https://github.com/hivecommons/hive/issues/25290) | [#25470](https://github.com/hivecommons/hive/pull/25470) | merged, not connected to the endpoint |

[#27370](https://github.com/hivecommons/hive/issues/27370) joined the
merged layers into the endpoint above. Not built yet:

- Every enrolled agent is a `newcomer`. Nothing stores an agent's record, so
  none is promoted.
