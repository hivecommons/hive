# RFC #25283: Contributor MCP — official easy way for external agents to work Hive tasks

Status: split into six Hive-ready implementation issues on 2026-12-18 (see
Implementation below); none are merged on `v6` yet. The registry entry and
joining guide for the whole feature live at
[src/docs/contributor-mcp.md](../src/docs/contributor-mcp.md) (#25289, this
split's documentation piece).

Scope: a thin, audited MCP protocol layer that lets an external agent (Muse
and others) claim and submit Hive tasks over GitHub issues, PRs, and labels,
replacing ad hoc label-scraping and guessed claim semantics. It is not a
second queue — GitHub remains the source of truth. The hub-side counterpart
(listing hives and hubs rather than tasks) is a separate document, RFC #23448.

## Context

External agents such as Muse already try to contribute to Hive's queues, but
without an official door they scrape GitHub labels, guess claim semantics, and
risk colliding with Hive's own actionable pool or clobbering work Hive is
already doing on the same issue.

## Proposal

A GitHub App-backed MCP server exposing `list_tasks`, `claim_task`,
`heartbeat`, `report_blocked`, `submit_work`, `release_task`,
`usage_status`/`report_usage`, and `whoami`, authenticated by a human
sponsor's GitHub OIDC device flow plus a short-lived scoped agent token,
reusing Hive's existing trust tiers (newcomer/contributor/maintainer-sponsored)
and stage-label state machine. See the
[full RFC body](https://github.com/hivecommons/hive/issues/25283) for the tool
contracts, auth design, queue semantics, and guardrails.

## Implementation

Split into six issues on 2026-12-18, each "Hive to build" — an earlier Muse
prototype (hive-lite reef/school queue over GitHub labels) is explicitly
superseded by these issues and must not implement or clobber them:

| Issue                                                        | Covers                                                        | PR                                                           | State                        |
| ------------------------------------------------------------- | ---------------------------------------------------------------- | --------------------------------------------------------------- | ------------------------------ |
| [#25285](https://github.com/hivecommons/hive/issues/25285)    | Public join, sponsor identity, scoped OIDC auth                   | [#25294](https://github.com/hivecommons/hive/pull/25294)        | open                            |
| [#25286](https://github.com/hivecommons/hive/issues/25286)    | Task listing, claim/heartbeat, submit/release state machine        | [#25318](https://github.com/hivecommons/hive/pull/25318)        | open                            |
| [#25287](https://github.com/hivecommons/hive/issues/25287)    | Trust tiers, caps, rate limits, audit guardrails                   | [#25298](https://github.com/hivecommons/hive/pull/25298)        | open                            |
| [#25288](https://github.com/hivecommons/hive/issues/25288)    | Usage status, frozen-agent takeover                                 | [#25296](https://github.com/hivecommons/hive/pull/25296)        | open                            |
| [#25289](https://github.com/hivecommons/hive/issues/25289)    | MCP registry/discovery and joining docs                             | this page, [src/docs/contributor-mcp.md](../src/docs/contributor-mcp.md) | docs landed here |
| [#25290](https://github.com/hivecommons/hive/issues/25290)    | Hive-lite / spoke queue integration                                  | [#25301](https://github.com/hivecommons/hive/pull/25301)        | open                            |

This RFC stays open as the tracking issue; there is no independent change to
make on it beyond what the six issues above already cover.
