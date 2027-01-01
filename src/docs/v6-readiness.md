# v6 readiness bar

This page was the v6 counterpart of the
[v5 GA readiness bar](v5-ga.md), written at line-open time instead of
being retrofitted later (the gap
[#5622](https://github.com/hivecommons/hive/issues/5622) had to close for v5):
it defined what the `v6` line must demonstrate before any build from `v6`
reaches an operator through a release channel. `v6` has since become exactly
that — a release line since 2026-11-07 (first tag `v6.0.0`) that publishes
`candidate` and owns the soak-gated `stable`/`latest` promotion after the
[#23260](https://github.com/hivecommons/hive/pull/23260) re-cut — so this page
is now the record of what the `stable` channel rests on, and the bar any new
v6 surface must meet before it counts as shipped.

**Where the bar landed (operator decision, 2026-11-14).** The line epic
([#7563](https://github.com/hivecommons/hive/issues/7563)) closed as completed
with every guard-invariant conformance row (section 2) checked, and these
live exercises passed with linked evidence in section 3: GitHub @-mention,
GitHub Actions trigger (comment relay), dashboard chat, operator admin MCP,
runs via chat, and the serialized merge lane. These section 3 round-trips
were **waived by the operator** — *"Not exercised live, closing anyway per
operator"*, in the words of the
[epic's closing comment](https://github.com/hivecommons/hive/issues/7563#issuecomment-6868458831):
Slack, Discord reconnect, Teams / Matrix / Telegram, Email escalation, and
Push / on-call — the comment's own list item was "Email reply-to-act",
renamed here for the outbound-only surface left after inbound reply-to-act
was descoped on
[#26030](https://github.com/hivecommons/hive/issues/26030). The same
decision closed the epic's own section 4
scope-discipline checkbox, which this page keeps as the standing rules in
[section 4](#4-scope-discipline). The GitHub Actions OIDC dispatch row was not
part of the waiver: it is still open, skipped as optional per
[#9700](https://github.com/hivecommons/hive/issues/9700). The
[v6 readiness live-exercise runbook](v6-readiness-runbook.md) remains the
procedure if anyone wants to run them, any gap found files as its own issue
rather than reopening the epic, and the waived round-trips and the OIDC
dispatch are scheduled in
[#28064](https://github.com/hivecommons/hive/issues/28064) now that `v6` is
the stable-owning line.

Status today: merges to `v6` retag the **`candidate`** channel (see
[release channels](release-channels.md) and the `v6) CHANNELS=candidate` case
row in `.github/workflows/docker.yml`); `stable` (and `latest`) is promoted
from the v6 candidate by the soak-gated promotion workflow, and `edge` is
published from `v7`.

## 1. Channel binding

`v6` retagged `edge` on every green merge while it was the development line.
Since the [#23260](https://github.com/hivecommons/hive/pull/23260) re-cut it
holds the **promotable** channel: every green merge retags `candidate`, and
`stable` (moving `latest` with it) is promoted from the v6 candidate after the
[soak policy](stable-soak-policy.md). The binding was earned when:

- [x] The **v5 GA bar's Release-train rows are green**
      ([#6016](https://github.com/hivecommons/hive/issues/6016) closed
      2026-09-21 with the channel re-base executed; post-hoc soak evidence
      [#8062](https://github.com/hivecommons/hive/issues/8062)). The #7577
      sequencing gate is retired
      ([#8171](https://github.com/hivecommons/hive/issues/8171)).
- [x] `v6` is a `release_lines` entry in `.github/release-lines.yml` (it was a
      CI/publish extra, not a `release_lines` entry, until the
      [#23260](https://github.com/hivecommons/hive/pull/23260) re-cut; the
      GA-cut checklist is in
      [`release-line-guard.md`](release-line-guard.md)) and the release-line
      guard is green on `v6`.
- [ ] Every **shipped surface** below has its guard-invariant conformance row
      and at least one live-exercise row checked with linked evidence.
      **Waived, not met — operator decision 2026-11-14**
      ([#7563](https://github.com/hivecommons/hive/issues/7563#issuecomment-6868458831)):
      the conformance rows are all checked, but the Slack, Discord reconnect,
      Teams / Matrix / Telegram, Email escalation and Push / on-call
      live-exercise rows were closed un-exercised ("Not exercised live,
      closing anyway per operator"). The waived round-trips are scheduled in
      [#28064](https://github.com/hivecommons/hive/issues/28064).

## 2. Guard-invariant conformance (per surface)

The line's single non-negotiable
([#7563](https://github.com/hivecommons/hive/issues/7563)): every
non-dashboard surface routes through the *same* authorization and safety
machinery — the dashboard role floor, the mode ladder and capabilities checked
at the proxy, `Converse` for replies, `ioscan` enforcement on all inbound
text, and canary/secret scrubbing on all outbound text. No surface grows its
own authz.

A surface's conformance row is checked only with a link to a test (or test
suite) that fails if that surface bypasses any of the five mechanisms:

| Surface | Shipped in | Conformance evidence |
| --- | --- | --- |
| GitHub @-mention triggers | #7582 / #7597 / #7623 | ✅ [`src/pkg/mention/conformance_v6_test.go`](../pkg/mention/conformance_v6_test.go) ([#8041](https://github.com/hivecommons/hive/issues/8041)) |
| GitHub Actions trigger (comment relay) | #8206 phase 1 | ✅ [`src/pkg/mention/conformance_v6_actions_test.go`](../pkg/mention/conformance_v6_actions_test.go) ([#8206](https://github.com/hivecommons/hive/issues/8206)) |
| GitHub Actions trigger (OIDC dispatch) | #8221 phase 2 | ✅ [`src/pkg/mention/conformance_v6_actions_oidc_test.go`](../pkg/mention/conformance_v6_actions_oidc_test.go) ([#8221](https://github.com/hivecommons/hive/issues/8221)) |
| Slack (Socket Mode) | #7585 | ✅ [`src/pkg/slack/conformance_v6_test.go`](../pkg/slack/conformance_v6_test.go) ([#8042](https://github.com/hivecommons/hive/issues/8042)) |
| Discord (spine port + reliability) | #7572 / #7586 | ✅ [`src/pkg/discord/conformance_v6_test.go`](../pkg/discord/conformance_v6_test.go) ([#8043](https://github.com/hivecommons/hive/issues/8043)) |
| Microsoft Teams | #7621 | ✅ [`src/pkg/msteams/conformance_v6_test.go`](../pkg/msteams/conformance_v6_test.go) ([#8044](https://github.com/hivecommons/hive/issues/8044)) |
| Matrix | #7617 | ✅ [`src/pkg/matrix/conformance_v6_test.go`](../pkg/matrix/conformance_v6_test.go) ([#8045](https://github.com/hivecommons/hive/issues/8045)) |
| Telegram | #7616 | ✅ [`src/pkg/telegram/conformance_v6_test.go`](../pkg/telegram/conformance_v6_test.go) ([#8046](https://github.com/hivecommons/hive/issues/8046)) |
| Dashboard chat | #8304 | ✅ [`src/pkg/dashchat/conformance_v6_test.go`](../pkg/dashchat/conformance_v6_test.go) (adapter), [`src/pkg/dashboard/chat_conformance_v6_test.go`](../pkg/dashboard/chat_conformance_v6_test.go) (surface: local intents, started-bot allowlist gate) ([dashboard chat](dashboard-chat.md), [#7563](https://github.com/hivecommons/hive/issues/7563), [#9136](https://github.com/hivecommons/hive/issues/9136)) |
| Operator admin MCP (endpoint + stdio) | #8697 phases 1–6 | ✅ [`src/pkg/dashboard/admin_mcp_test.go`](../pkg/dashboard/admin_mcp_test.go), [`src/pkg/adminmcp/adminmcp_test.go`](../pkg/adminmcp/adminmcp_test.go), [`src/cmd/hive-admin-mcp/main_test.go`](../cmd/hive-admin-mcp/main_test.go) ([design](design/admin-mcp.md), [#8697](https://github.com/hivecommons/hive/issues/8697)) |
| Email escalation (outbound only; reply-to-act descoped) | #7613 / #7618 / #26030 | ✅ [`src/pkg/escalate/conformance_v6_email_test.go`](../pkg/escalate/conformance_v6_email_test.go) ([#8047](https://github.com/hivecommons/hive/issues/8047)) |
| Push / on-call (ntfy / Pushover / PagerDuty) | #7613 / #7618 | ✅ [`src/pkg/escalate/conformance_v6_test.go`](../pkg/escalate/conformance_v6_test.go) ([#8048](https://github.com/hivecommons/hive/issues/8048)) |

**Egress-only surfaces.** A surface with no inbound path conforms to the four
inbound mechanisms (`ioscan`, `Converse`, the role floor, the mode ladder) by
*unreachability* rather than by a check. That counts as conformance only where
the unreachability is itself pinned, so the test must fail when the surface
stops being egress-only — not merely pass today. The push / on-call row works
this way: its test asserts outbound scrubbing behaviourally against all three
providers, and parses the surface package to fail if an inbound entry point
(an ntfy action handler, a PagerDuty webhook, a Pushover receipt callback) or
a state-reaching dependency appears. When one does, the guards have to be
wired and asserted for real before the row can go back to green.

Email is intentionally the same shape: outbound mail is shipped, while inbound
reply-to-act is descoped by the owner decision on
[#26030](https://github.com/hivecommons/hive/issues/26030)
([escalation-surfaces.md](design/escalation-surfaces.md)). Its egress-only
status is a property of the v6 product, not a pending phase. Its test therefore
pins the pieces an inbound path arrives in — a mail-reading dependency, a
poller or reply entry point, inbound fields on `EmailConfig`, or a sender
allowlist invented at the surface instead of derived from the role floor — and
fails on any of them appearing without `ioscan`. Reopening reply-to-act requires
a concrete authenticated design and positive tests for all four inbound
mechanisms.

## 3. Live exercise (per surface)

**Sequencing note.** Before scheduling a live-exercise attempt for a given
surface below, do a quick pass of that surface's open bug list and either fix
or explicitly accept (with a note in this row) any known bug that would
visibly break the specific exercise scenario described (for example, a
socket-lifecycle disconnect bug would directly break a "reconnect/backoff
observed" scenario). Conformance tests only prove guard-invariant wiring —
they do not exercise this kind of functional correctness — so bugs on an
otherwise-conformant surface are invisible to the checkmarks above and will
surface only when the live exercise is attempted, burning the attempt instead
of producing new readiness evidence
([#9245](https://github.com/hivecommons/hive/issues/9245)).

**Triage pass, 2026-12-29
([#28064](https://github.com/hivecommons/hive/issues/28064)).** The pass the
sequencing note requires has been run for all eight rows the catch-up tracker
schedules — Slack, Discord, Teams, Matrix, Telegram, Email escalation,
Push / on-call, and the GitHub Actions OIDC dispatch — by sweeping the open
issue list per surface (surface names, package paths, and the exercise
scenarios' own terms: socket mode, reconnect/backoff, notification parity,
reply-to-act, escalation delivery, OIDC dispatch). No open bug was found that
would visibly break any row's exercise scenario: the #9245-era backlog that
motivated the sequencing note is fully closed (#9138, #9141, #9142, #9157,
#9159, #9166, #9167, plus the mention-side #9135, #12982 and #12983), and no
new surface-specific bug has been filed since. The functional limits an
exerciser must know about are documented as runbook prerequisites rather than
as open bugs: the Discord message-content intent (#9141) and the Teams
five-newest-bot-posts reply window. The OIDC row's one non-bug prerequisite
stands: the spoke the 2026-10-19 comment-relay exercise ran against has no
`github.actions.oidc` configuration
([#9700](https://github.com/hivecommons/hive/issues/9700)), so scheduling
that row needs a hive with OIDC dispatch enabled and a matching `audience`
first.

Checked only with linked evidence of one real round-trip against a live hive —
not a unit test:

| Surface | Exercise definition | Evidence |
| --- | --- | --- |
| GitHub @-mention triggers | A human mentions the App on a real issue/PR; the kick runs; the 👀 ack and audit entries are linked. | ✅ Live exercise passed on a self-hosted v6 edge hive at `708a59d`: a maintainer mention on a sandbox issue was acked with 👀, audited as `agent_mention_kicked`, kicked with `source=mention:<node id>`, and answered on the thread; evidence on [#7563](https://github.com/hivecommons/hive/issues/7563#issuecomment-6236708574) and tracker row checked in the [#7563 v6 readiness bar section](https://github.com/hivecommons/hive/issues/7563). |
| GitHub Actions trigger (comment relay) | One manual `workflow_dispatch` of `hive-action-smoke` against a real issue; kick recorded with `source=action`; 👀 ack and audit are linked. | ✅ Live exercise passed 2026-10-19 on console's self-hosted v6 hive at `6dafe49`: manual `workflow_dispatch` of `hive-action-smoke` (transport=comment) relayed to a fresh issue, 👀 ack in 8 s, audited as `agent_mention_kicked` with `source=action`, reviewer reply linked, and same-attempt dedupe confirmed over poller cycles; evidence on [#7563](https://github.com/hivecommons/hive/issues/7563#issuecomment-6275715466) and tracker row checked in the [#7563 v6 readiness bar section](https://github.com/hivecommons/hive/issues/7563). The OIDC transport step was skipped as optional per [#9700](https://github.com/hivecommons/hive/issues/9700) (hub OIDC not configured for that spoke) — see the OIDC row below. |
| GitHub Actions trigger (OIDC dispatch) | One manual `workflow_dispatch` of `hive-action-smoke` with `transport=oidc` and `hive_url` set to the hive dashboard URL; kick recorded with `source=action, transport=oidc`; Actions receipt: one `workflow_dispatch` of `hive-action-smoke` returns a receipt; audit is linked. | ⬜ Un-exercised: the passing 2026-10-19 comment-relay exercise skipped the OIDC step as optional per [#9700](https://github.com/hivecommons/hive/issues/9700) (hub OIDC not configured for that spoke). Scheduled in [#28064](https://github.com/hivecommons/hive/issues/28064). |
| Slack | One command round-trip and one notification delivery over Socket Mode from a pull-only cluster. | ➖ **Waived 2026-11-14, un-exercised** — "Not exercised live, closing anyway per operator" ([#7563 closing comment](https://github.com/hivecommons/hive/issues/7563#issuecomment-6868458831)); merged code and a green conformance test only. [Runbook §Slack Socket Mode](v6-readiness-runbook.md#slack-socket-mode) remains the procedure; a gap found files as its own issue. Scheduled in [#28064](https://github.com/hivecommons/hive/issues/28064). |
| Discord | Reconnect/backoff observed across one induced disconnect; notification parity spot-checked. | ➖ **Waived 2026-11-14, un-exercised** — "Not exercised live, closing anyway per operator" ([#7563 closing comment](https://github.com/hivecommons/hive/issues/7563#issuecomment-6868458831)); merged code and a green conformance test only. [Runbook §Discord](v6-readiness-runbook.md#discord) remains the procedure; a gap found files as its own issue. Scheduled in [#28064](https://github.com/hivecommons/hive/issues/28064). |
| Teams / Matrix / Telegram | One command round-trip and one notification delivery each. | ➖ **Waived 2026-11-14, un-exercised** — "Not exercised live, closing anyway per operator" ([#7563 closing comment](https://github.com/hivecommons/hive/issues/7563#issuecomment-6868458831)); merged code and a green conformance test only. The [runbook](v6-readiness-runbook.md) sections for [Teams](v6-readiness-runbook.md#microsoft-teams), [Matrix](v6-readiness-runbook.md#matrix) and [Telegram](v6-readiness-runbook.md#telegram) remain the procedure; a gap found files as its own issue. Scheduled in [#28064](https://github.com/hivecommons/hive/issues/28064). |
| Dashboard chat | Conformance passes; one live round trip of `!status` from the panel is linked. | ✅ Live exercise passed on a self-hosted v6 edge spoke `d3c68d54f` (per-user session `onkar717:owner`, audit `chat.dashboard.message seq=36`); evidence on [#7563](https://github.com/hivecommons/hive/issues/7563#issuecomment-6174189077) and tracker row checked in the [#7563 v6 readiness bar section](https://github.com/hivecommons/hive/issues/7563). |
| Operator admin MCP | One endpoint client performs `tools/list`, one read, one write preview and one confirmed low-risk write against a live hive; one stdio client selects the same hive from a roster and performs one read; the linked evidence shows the confirmation text, result scrubbing, and dashboard audit/API outcome. | ✅ Live exercise passed on a self-hosted v6 edge hive at `708a59d`: endpoint `tools/list`, `settings_read` with scrub markers, `agent.pause` / `agent.resume` preview and confirm with dashboard audit entries, and stdio `select_hive` plus one read; evidence on [#7563](https://github.com/hivecommons/hive/issues/7563#issuecomment-6236709046) and tracker row checked in the [#7563 v6 readiness bar section](https://github.com/hivecommons/hive/issues/7563). Follow-ups: [#12796](https://github.com/hivecommons/hive/issues/12796) (audit attribution docs), [#12797](https://github.com/hivecommons/hive/issues/12797) (`agent.resume` preview omits the pause-ownership claim). |
| Inception via chat | Retired. The `!inception` chat command is a stub that points to the dashboard Sessions section; the `/api/inception/*` routes it drove answer 410 Gone (#18419, #18565). | ➖ Retired, no live exercise required. See [Inception](inception.md#retired-the-inception-api-watcher-and-brainstorm-inception-mode). |
| Runs via chat | One live run reaches a human gate and is approved from the chat spine; the next runs snapshot shows it advancing. | ✅ Live exercise passed with `just runs-e2e-v6` against `clubanderson/hive-runs-e2e#11`; evidence on [#8466](https://github.com/hivecommons/hive/issues/8466#issuecomment-5805851875) and tracker row checked in the [#7563 v6 readiness bar section](https://github.com/hivecommons/hive/issues/7563). |
| Email | One HUMAN DECISION NEEDED escalation delivered; confirm the notification links to the authenticated place to act. | ➖ **Waived 2026-11-14, un-exercised** — "Not exercised live, closing anyway per operator" ([#7563 closing comment](https://github.com/hivecommons/hive/issues/7563#issuecomment-6868458831)); merged code and a green conformance test only. Inbound reply-to-act was subsequently descoped on [#26030](https://github.com/hivecommons/hive/issues/26030), so no inbound reply exercise is part of this row. [Runbook §Email escalation](v6-readiness-runbook.md#email-escalation) remains the procedure for the outbound exercise; a gap found files as its own issue. Scheduled in [#28064](https://github.com/hivecommons/hive/issues/28064). |
| Push / on-call | One `requires_human` verdict pages a real device via at least one provider. | ➖ **Waived 2026-11-14, un-exercised** — "Not exercised live, closing anyway per operator" ([#7563 closing comment](https://github.com/hivecommons/hive/issues/7563#issuecomment-6868458831)); merged code and a green conformance test only. [Runbook §Push / on-call](v6-readiness-runbook.md#push--on-call) remains the procedure; a gap found files as its own issue. Scheduled in [#28064](https://github.com/hivecommons/hive/issues/28064). |
| Serialized merge lane (`merge_strategy: hive-serialized`, [#10884](https://github.com/hivecommons/hive/issues/10884)) | On a personal-account repo with no GitHub merge queue, following the [runbook](v6-readiness-runbook.md#evidence-template) evidence template: (1) strategy switch and ACMM Eval credit ("satisfied by Hive serialized merge lane"); (2) a single merge; (3) two PRs at once (ordering, and the behind PR is updated); (4) a hold refused at the front; (5) a failed required check at the front; (6) the front timeout; (7) a fork PR. | ✅ Live exercise passed on a self-hosted v6 edge hive at `ba77df2`, all seven steps on one build ([evidence](https://github.com/hivecommons/hive/issues/7563#issuecomment-6547007887); tracker row in the [#7563 v6 readiness bar section](https://github.com/hivecommons/hive/issues/7563)): (1) ACMM credit; (2) single merge; (3) two at once, with the behind PR updated by a merge of the tip; (4) a `hold` on the front PR left the front 1s later with "a hold label is present" and the next PR was promoted in the same second (failed at `dd406b3` as [#14934](https://github.com/hivecommons/hive/issues/14934)); (5) red at the front left on the first round after the check failed, and the next PR was promoted in the same second; (6) front timeout after 60m with the next PR promoted in the same transaction (natural timeouts; timeout code unchanged since `dd406b3`); (7) up-to-date fork merges, and a behind fork with `base_sync` off leaves the front at once with one comment, then rejoins and merges after the author merges the tip. **Not exercised:** `front-extend` at a short `merge_front_timeout`; the `base_sync`-on fork leg. **Found on the way:** a closed front PR holds the front until its timeout ([#16056](https://github.com/hivecommons/hive/pull/16056)); a front whose writes are contained holds it for the full timeout ([#16059](https://github.com/hivecommons/hive/pull/16059)). The `dd406b3` run ([evidence](https://github.com/hivecommons/hive/issues/7563#issuecomment-6470375751)) produced [#14934](https://github.com/hivecommons/hive/issues/14934)–[#14938](https://github.com/hivecommons/hive/issues/14938), all fixed in `ba77df2`; an earlier partial run at `f55b5fe66` produced [#10984](https://github.com/hivecommons/hive/issues/10984) (fixed by [#10985](https://github.com/hivecommons/hive/pull/10985)) and [#11023](https://github.com/hivecommons/hive/issues/11023) (fixed by [#11031](https://github.com/hivecommons/hive/pull/11031)). |

## Admin MCP readiness evidence

The operator admin MCP track is measured against the same bar as the other
v6 surfaces, with two transport-specific limits recorded in the design: the
endpoint administers only the hive serving it, while the stdio binary may keep
a roster but has exactly one active hive at a time
([design](design/admin-mcp.md), [#8697](https://github.com/hivecommons/hive/issues/8697)).

| Bar criterion | Admin MCP evidence |
| --- | --- |
| Dashboard role floor | The endpoint is mounted behind the dashboard authentication/role middleware, and `TestAdminMCPEndpointUsesDashboardAuthentication` rejects unauthenticated callers while accepting the dashboard token. `TestAdminMCPExecuteWriteForwardsJSONBodyAndAuth` proves confirmed writes re-enter the dashboard handlers as owner-authenticated requests. The stdio path sends only `Authorization` to the selected hive and never forges `X-Hive-User`, `X-Hive-Role`, or `X-Hive-Owner-Role-Verified` (`TestRosterActiveHiveOnly`, `TestWriteProviderPreviewConfirmUsesDashboardTokenOnly`). |
| Mode ladder and capability checks stay at the dashboard/API boundary | Admin MCP write tools build ordinary dashboard REST requests rather than duplicating authorization policy. Capability-changing operations carry explicit preview evidence: `TestFleetAutonomyLevelPreviewIncludesCapabilityDisclosure`, `TestAgentInteractionTierDefaultClearsMode`, and `TestFeatureSettingsPreviewDisclosesProtectionChanges`; `TestWriteConfirmPassesHiveRefusalBodyThrough` proves hive-side refusals are returned instead of being approximated by the MCP layer. |
| `Converse` / reply routing | Admin MCP is not a chat ingress or reply surface: it returns MCP JSON-RPC tool results to the operator's client and does not dispatch assistant replies into Hive conversations. If a future phase adds chat-style replies or notifications, this row must move back to unchecked until that path asserts `Converse` positively. |
| `ioscan` on inbound text | The track does not introduce a direct shell text path; text-bearing writes are previewed and confirmed, then forwarded to the existing dashboard endpoints. Phase 0 made the risky kick path enforce `ioscan` before this surface could expose it, while `TestAgentNudgePreviewRequiresVerbatimPrompt` keeps the operator confirmation verbatim and `TestFeatureSettingsPreviewDisclosesProtectionChanges` calls out changes to the scanner setting itself. |
| Outbound secret/canary scrubbing | `TestHandlerReadToolScrubsAndWraps` proves read results are wrapped and scrubbed before becoming MCP text. The stdio and endpoint transports share `pkg/adminmcp` envelopes and tool definitions (`TestSameToolAnswerMatchesHTTPAndStdioWrapper`), so the masking behaviour is common rather than transport-local. |
| Write safety contract | [#8823](https://github.com/hivecommons/hive/pull/8823) added opt-in writes, durable confirmations and one-shot confirm tokens (`TestWritePreviewDisabledByDefault`, `TestWriteConfirmationPersistsAndExecutesAfterRestart`); [#8829](https://github.com/hivecommons/hive/pull/8829), [#8828](https://github.com/hivecommons/hive/pull/8828), and [#8827](https://github.com/hivecommons/hive/pull/8827) registered the agent, fleet, repository, spend, contributor and ops writes with preview/request tests. |
| Live exercise | Complete. The endpoint and stdio smoke named in the live-exercise table above passed on a self-hosted v6 edge hive at `708a59d` ([evidence](https://github.com/hivecommons/hive/issues/7563#issuecomment-6236709046)). |

## 4. Scope discipline

- New v6 tracks enter by RFC that names them before implementation PRs open
  — the pattern the line epic
  ([#7563](https://github.com/hivecommons/hive/issues/7563), closed as
  completed 2026-11-14) used while it was the entry point. RFCs proposing
  v6-flavored work (for example
  [#7620](https://github.com/hivecommons/hive/issues/7620),
  [#7629](https://github.com/hivecommons/hive/issues/7629)) are measured
  against this bar: work that adds surfaces also adds its conformance and
  exercise rows here in the same PR.
- Changes to this bar go through a PR touching this file, so readiness is
  readable from one page instead of diffed from prose — the failure mode
  [#5622](https://github.com/hivecommons/hive/issues/5622) recorded for v5.

## Tracker checklist

The live tracker for the exercises still open is the catch-up tracker
[#28064](https://github.com/hivecommons/hive/issues/28064). The
[#7563 v6 epic](https://github.com/hivecommons/hive/issues/7563), section
**v6 readiness bar**, closed as completed on 2026-11-14 with the operator
decision recorded at the top of this page; do not reopen it — it remains the
archive for the rows that already passed. The round-trips waived at that
close, and the OIDC dispatch row, are scheduled in
[#28064](https://github.com/hivecommons/hive/issues/28064): post the filled
runbook evidence there, then tick the matching row in the tables above in a
PR so this page and the tracker stay in sync. Rows are checked only with
linked evidence (PR, workflow run, message screenshot/audit entry, pager
event), never on "merged", and a gap found during an exercise files as its
own issue.
