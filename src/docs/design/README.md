# Design documents

Longer-form design records for work that needed a written argument before it was
built: the problem, the constraint that shaped the answer, and the phases the
work was cut into. They are the reference record for a decision, not operator
documentation — the operator-facing page for a shipped feature lives in
[`src/docs/`](../README.md) and is the one to read first.

Unlike an [ADR](../adr/README.md), which is deliberately short and captures one
decision, a design document here carries the full reasoning and is **not
rewritten as later stages ship**. So each entry below states its status, and
that status is the thing to check before treating a page as current behaviour:

- **Shipped** — the described behaviour is live.
- **Partly shipped** — some phases landed; the page still describes work that
  does not exist yet, and says which.
- **Design only** — accepted plan, no implementation. Read it as intent.
- **Historical** — kept as an accurate record of something already decided;
  details reflect the era they were written in, on purpose.

## Records

- [Rossoctl components as opt-in runtime backends](rossoctl-backends.md) — **design only (v6); phase 1 implemented.** Keeps `crux.Runtime` as the boundary and Crux as the default, and lets a hive chain Crux through rossoctl's cortex proxy (`network.upstream_proxy.ca_file`) and, later, select a rossoctl-backed runtime that has passed the Crux platform contract's acceptance suite. Backend selection fails closed; moca's session durability against clear-on-kick is the main open gap.

- [The advisor lane](advisor-lane.md) — **design only (v6).** A second, independently chosen
  model that reviews each turn a hub-launched agent finishes and can object before the agent
  takes its next step, on Claude Code, OMP, Copilot CLI and Codex CLI — the four backends that
  expose a synchronous turn-end hook. Hive owns the evaluator, the severity vocabulary (aside,
  concern, blocker) and the record; each backend gets a thin adapter projected at launch, never
  an edit to the operator's own harness config. Read it for how the lane differs from trajectory
  review (at the turn, speaks to the agent, cannot pause it), what it inherits (the trajectory
  lane's endpoint resolution and fail-open posture, the per-agent home, the dashboard's gates)
  and the one thing it must not add (a credential in the agent's session). Also introduces a
  minimal `model_roles` map so "the advisor model" is named once, with migration of the four
  existing second-model fields recorded as deliberately absent.
- [The operator-facing admin MCP](admin-mcp.md) — **partly shipped (v6 phase 3).** The complement to
  [task-mcp.md](task-mcp.md): hive administration exposed as Model Context Protocol tools for an
  operator's assistant — phase 1 ships the MCP endpoint on the dashboard mux, a stdio `cmd/` binary beside
  it, one transport-agnostic tool package, and the runtime refusal contract; phase 3 adds the reusable write contract and pause/resume operations, with later phases adding more writes. Authenticated by the dashboard
  token through the existing `authenticate` path, so unlike the task-scoped surface it needs no
  lease minting, per-lease scoping or revocation record of its own. Read it for what a token-bearing admin client inherits from Hive's gates and
  what it does not: owner role comes free with the bearer token (#4134), the mode ladder is not a
  check on an operator write but is the *subject* of the surface's most consequential one, and
  per-handler redaction means no response may be treated as pre-sanitised. Its most useful
  section for anyone touching these handlers is the reminder that **the gate is not uniform** —
  plan proposal is deliberately ungated (F16, `TestF16PlanFromIssueStaysUngated`) behind an
  ioscan and an L5 floor instead, and repo pause/holds run through `canToggleRepoHold` rather
  than the owner gate. It also records the one gap in the v6 guard invariant and closes it:
  `handleKick` scans nothing today, for **any** caller including the dashboard's own Kick button,
  so this work adds `ioscan` there rather than declaring a deviation. Carries the full
  endpoint-to-tool mapping, the lease-versus-claim distinction, the endpoint behaviours a client
  must not get wrong (202-plus-poll kicks per #5325, pause/resume `state` per the stale-belief
  incident, symmetric owner gating on plan approve/reject per Audit F16, the pointer-field
  features PUT that can disable ioscan itself, and the ACMM level change whose effects do not
  unwind when reversed), a rationale for **every** excluded endpoint — three of them mechanically
  impossible rather than merely unwise, including why `POST /api/contribute/invite` cannot work
  from a role-derived credential at all — and the one real gap it does not close: writes audit as
  `local`, so an assistant-mediated action is indistinguishable from a dashboard one.
- [Customers: a profile per person and a customer graph](customers.md) -
  **design only / proposed; build in progress.** RFC
  [#18742](https://github.com/hivecommons/hive/issues/18742): a Customers
  section under Collaborate, one profile per person built from what the hive
  already holds, a read-only GraphQL endpoint over people and artefacts, and
  goals and a satisfaction signal that Hive infers with evidence and a person
  confirms. Records the customer versus suggested line, identity resolution,
  retention by reference, forget with tombstones, the role rules, the bounded
  agent context block, and the position on personal data of people who never
  signed up. Nothing leaves the hive.

- [Colony as the customer-data backend](colony-customer-data-backend.md) -
  **design only / proposed; phase 1 built.** Tracking issue
  [#19851](https://github.com/hivecommons/hive/issues/19851): hivecommons/colony
  grows an embedded store package (one schema for person, identities, facts
  with source, confidence and rank, consent and tombstones) that the hub and
  every spoke embed, not a service. Records the hub and own-hive trust domain
  enforced on the hub by hive ID, the field mapping from the hub SaaSUser
  record and spoke people.json, the precedence user > admin > hub-shared >
  enrichment, the import, shadow and rollback migration, the provider
  defaults (hub gitdm on, devstats off), the privacy table per flow, and how
  customer data can shape a hive's issue priorities and roadmap without
  leaving the hive.

- [Customers: opt-in, consent-first import of hub-held person fields](customers-hub-consent.md) -
  **design only / decided.** Issue
  [#19088](https://github.com/hivecommons/hive/issues/19088): the person
  consents, per hive, on a hub page, and a per-person, per-hive consent record
  is built before any spoke code. Only values the person entered themselves
  (user provenance) can reach a hive's Customers profile, never admin-entered or
  inferred ones; hub notes, email, Slack id and affiliation are never imported;
  email affiliation stays spoke-local in v1. Records the consent record, the
  match-by-hash wire shape that cannot tell a hive who exists on the hub,
  revocation with a clearing reply, the privacy and audit rules, and four
  phases, hub consent page and record first.

- [Customers: signal audit and using customer data to shape managed repos](customers-signal-audit.md) -
  **design only.** Issue
  [#19866](https://github.com/hivecommons/hive/issues/19866): a cited table of
  every signal Customers collects on the hub and on a spoke and whether it
  works (dead `reviewed`, `merged` and chat edges; country broken for lack of a
  source), why no flag shows on the project hive, and proposals for using the
  data in ranking, triage and advisory reports. Records the trust rule (the hub
  and the project hive are one domain; other spokes use local data only), the
  prerequisites, and the privacy constraints: scorers see tiers, never
  identities, and public output carries counts only.

- [Dashboard Ask AI help: an optional, isolated "Ask" panel](dashboard-ask-ai-help.md) -
  **design only / proposed.** Issue
  [#19177](https://github.com/hivecommons/hive/issues/19177): compares a
  server-side call to the vendor's Chat API, a sandboxed frame and the public
  docs widget on the authenticated origin, and recommends the server-side call
  (no third-party code on the page, no CSP change, key held in a Secret, the
  hub as the relay for hosted hives). Records exactly what leaves the
  deployment (the question text and a closed section label), per-person consent
  with an owner or operator switch, the `ask:` config keys, the docs-link
  fallback, rate and cost limits against the vendor's shared per-team limit,
  audit lines without content, accessibility, which docs the vendor must ingest,
  and five phases, hub first.

- [Meeting recordings in the Inbox: Zoom and Microsoft Teams](meeting-recordings.md) -
  **Zoom shipped; Teams scaffold shipped, live verification blocked on tenant
  consent.** Zoom cloud recordings (user-level OAuth with the hosted paste
  flow, or Server-to-Server) and Teams recordings/transcripts (Graph
  application permissions) become one fact per recorded meeting and Inbox
  items next to Plaud, sharing a VTT renderer and the audio endpoint; records
  the auth model per platform, polling over webhooks, the fact shape, the
  Teams playback gap and the privacy posture.

- [Betty on Zoom without a Zoom app: dial-in, desktop companion, live stream](meetings-without-a-zoom-app.md) -
  **design only.** #18596: Zoom now refuses web-client meeting bots and
  reserves its Meeting SDK for human use, so this page compares the ways
  Betty can still take part without a Zoom app, RTMS or any bot-detection
  evasion: phone dial-in (paid host, about $1.10 per meeting-hour, spoken
  consent only), a desktop companion that streams the user's own call audio
  to their hive (free account, attestation as the consent gate, per-user
  revocable token), and Zoom's RTMP live stream (paid, listen-only).
  Recommends the companion, macOS first, and records its streaming contract,
  distribution plan and prototype PR set.

- [Email to Inbox: a per-hive inbound address](email-inbox.md) - **design only /
  proposed.** Gives every hive a unique, unguessable inbound address
  (`<uid>@inbox.<hub domain>`, plus-addressing as routing tags) whose mail lands
  as an Inbox item and is triaged like Plaud recordings today. Recommends a
  hub-owned inbound domain fed by a provider webhook and relayed to the spoke
  over the existing signed webhook-relay channel, with a heartbeat pull for
  push-reported spokes, and records the fail-closed guard set (provider
  DKIM/DMARC verdicts, allowlist, caps, ioscan, audit). Nothing is built.

- [Crux: the agent runtime boundary](crux.md) — **Stage 1 shipped (v5); Stage 2 blocked on `pkg/config`.** RFC [#13536](https://github.com/hivecommons/hive/issues/13536): names the agent runtime inside Hive (`pkg/agent` and its ring) as Crux, lists what stays in Hive, records the staged plan (in-repo boundary → nested module → `crux serve`) and the naming decision. Inbound and outbound ratchets in `src/internal/testutil/crux_*_ratchet_test.go`, the tmux funnel, `crux.Runtime`, Crux-owned value types, CI path filters and the `crux` CLI are live; the nested module waits on an agent-runtime config leaf (the doc lists the measured outbound edges and prerequisites).

- [Draining CLI auto-memory into draft knowledge](cli-memory-drain.md) — **Partly shipped** (phase 1: manager-side drain, dedup tags, spool, draft create path; phase 3: review flow, draft exclusion, legacy drain; phase 2, the Claude Code `SessionEnd` hook, is open). #17033: turns each coding CLI's hidden memory store (Claude Code `projects/*/memory`, Codex `memories`, Gemini `GEMINI.md`) into `draft` knowledge facts tagged `cli-memory` and `agent:<name>`. Claude Code drains through a `SessionEnd` hook; the others drain on the manager side at kick time, before `clear_on_kick`. Decides content-hash dedup across agents, an ingest-only drain with the existing curator as the only promoter, and untrusted-content handling (never primed while draft). Implementation is split into three child issues.

- [Crux: generic tool policy for the MITM proxy](crux-tool-policy.md) — **Design only (proposed).** #14228, child of #14138: a shared operation vocabulary with per-forge adapters, a `relay(<command>)` verdict, deny-by-default for unrecognised operations, and the proxy's evaluation pipeline written down once. It also covers migrating behind a parity test and treating #14211 as the first non-GitHub adapter.

- [One authorization point: decision seam, decision events and scoped credentials](authorization-decision-point.md) - **Partly shipped** (phase 1 types and a shadow-mode evaluator for one gate, the push broker's changed-files guard, off by default and enforcing nothing; the rest is proposed). RFC #18988: inventories today's write-side authorization decisions (proxy mode table and deny rules, push broker checks, relay authorizers, tool-approval CEL rules, mint and installation tokens, audit) with file:line citations, shows where they disagree, and proposes one evaluation seam, CEL narrowing rules for operators, one decision event per decision, fail-closed semantics per effect, and a five-phase shadow-first migration with named parity tests.

- [PR follow-up session resume](pr-follow-up-resume.md) - **shipped (v5, default off).** #9583: ties each agent-opened PR to the CLI session that authored it (a `pkg/turn` envelope per PR) and feeds CI failures, changes-requested reviews, new review-bot threads and comments from people with write access back into that session without `/clear` while it is still live. When the session is gone (a restart or the next regular kick), the follow-up takes the fix-before-new path and the agent's next kick carries a compact handoff note of the PR's original reasoning. Pointers are pruned on merge or close; a live-review soak is the remaining follow-up.

- [Achievement system 2.0](achievements-2.md) — **shipped (v5).** Spektacular-ready spec for #8832: teamwork-first Solo/Dual/Fireteam/Raid tiers, local-model achievements, the “local always wins” mastery tier, dark-pattern guardrails, anti-gaming rules, data sources, and shipped dossier/leaderboard rollout.

- [Task workflows: executable DAGs of agent steps](task-workflows.md) - **shipped.** Operator reference: [DAG workflows](../workflows/dag-workflows.md). Tracking issue [#20642](https://github.com/hivecommons/hive/issues/20642): a `TaskWorkflow` kind in the workflow API group whose steps are agent kicks ordered by `depends_on`, with retries, timeouts, agent pools, a concurrency cap, completion reported through `hive-step-done` over the request-file pattern, manual, cron and scoped-token triggers, an optional signed outbound notification, and a runs dashboard. Off by default behind `workflow.tasks.enabled`.

- [External workflow admission](external-workflow-admission.md) - **Gate 0 decided; Gate 1 pilot shipped (v5, default off).** Records the #8201 Gate 0 selection for #8302 (option 2, one bounded report-only Flue generation workflow through the existing contributor protocol, the source-to-guarantee matrix, native Flue receipt probe, conformance split) and the #8361 Gate 1 pilot: the engine-neutral `pkg/extwork` binding, the Flue adapter and deterministic fixture, the side-effect inventory, operational status and recovery, and the local-versus-binding comparison, and the OMP workbench as the second host behind the same adapter (#8361 step 9, answering #6899: relay-channel frames, accept before context, progress events, receipt binding, confinement note). Publication remains deferred.

- [Mobile checkpoint payload](mobile-checkpoint.md) — **shipped (v5).** The
  single server-owned `RunCheckpointPayload` behind `GET /api/runs/{key}/checkpoint`
  that mobile, chat, push and PWA checkpoint prompts render instead of rebuilding
  run state per surface (`src/pkg/dashboard/api_runs_checkpoint.go`).

- [Headroom library boundary](headroom-library.md) — **shipped (v5).** The
  `rotation.HeadroomSource` seam ([#8753](https://github.com/hivecommons/hive/issues/8753))
  that lets the provider headroom probers live in the standalone `ccleft`
  library while `pkg/rotation` keeps the Hive-facing reading types
  (`src/pkg/rotation/ccleft.go`).

- [Run artifacts](run-artifacts.md) — **shipped (v5).** How long-running runs
  keep review state in the existing plan and lease artifacts with no new store,
  CRD, DSL, or GitHub credential path: multi-repo wave annotations and the wave
  barrier ([#8388](https://github.com/hivecommons/hive/pull/8388)),
  deterministic offline finding identity
  ([#8396](https://github.com/hivecommons/hive/pull/8396)), the receipt-chain
  provenance guard that refuses a kick on a stale plan
  ([#8402](https://github.com/hivecommons/hive/pull/8402)), and the
  informational `Hive-Run`/`Hive-Plan`/`Hive-Spec` commit trailers the
  dashboard trace resolves
  ([#8389](https://github.com/hivecommons/hive/pull/8389)). The operator page
  for the stage runner itself is
  [`src/docs/spektacular.md`](../spektacular.md).

- [Escalation surfaces: email and push](escalation-surfaces.md) — **partly
  shipped (v6).** Track 6 of the v6 epic (#7563): a severity-routed
  `pkg/escalate` fan-out feeding SMTP mail (immediate escalations + daily
  digest) and push/on-call sinks (ntfy, Pushover, PagerDuty). The outbound
  half landed on `v6` in
  [#7618](https://github.com/hivecommons/hive/pull/7618). Inbound reply-to-act
  is descoped by [#26030](https://github.com/hivecommons/hive/issues/26030);
  email and push are notify-only unless a concrete authenticated design
  reopens it.

- [Slack integration on the chat spine](slack-integration.md) — **shipped
  (v6).** Track 3 of the v6 epic (#7563): Socket Mode transport as a pure
  `chat.Backend`, mrkdwn translation at `Send`, fail-closed allowlist kept in
  the spine. The backend landed on `v6` in
  [#7585](https://github.com/hivecommons/hive/pull/7585), on the spine from
  [#7572](https://github.com/hivecommons/hive/pull/7572); the Events API
  accelerator is on demand, not scheduled, for a concrete operator request
  that has a public HTTPS endpoint and a slash-command or faster-ingress need.

- [Session taint: remembering what an agent has read](session-taint.md) - **design only / proposed.** RFC [#18987](https://github.com/hivecommons/hive/issues/18987): a Hive-owned, session-level record of what an agent has observed (secret-shaped tool results, private-repository reads, the kick's own private target) and a small deterministic rule set that holds or denies later pushes, comments and PRs against it. Records the threat model, what exists today with file citations, source and sink coverage per path, fail-closed behaviour, the false-positive budget and observe-only exit criteria, an off-by-default phased rollout, what the design cannot catch, and the open questions.

- [Gate-integrity invariants for agent lanes](gate-integrity-invariants.md) — **design only / proposed.** Names the write-gate invariants for agent lanes: no history rewrites on branches a lane did not create, no agent sign-off on other authors' commits, and ACMM demotion for gate manipulation.
- [Standby contributors: protocol, configuration, state machine, and the suspend rule](standby-contributors.md)
  — **shipped (v6).** The design gate (S0) for
  [RFC #7629](../../../docs/rfc-7629-standby-contributors.md) on the v6 line: a
  lane paused for budget offers its queue to approved standby contributors,
  behind a per-lane model floor. Specifies the four additive standby messages
  gated on a `standby_v1` capability token, the per-lane `standby:` block and
  hive-wide approved list, the lane and contributor-configuration state machines
  with an owner per transition, matching and the suspend rule as pure functions
  in a new `pkg/standby`, and the test plan each of S1 to S8 must satisfy. Its
  load-bearing rule is that the floor has **no write API** — readable
  everywhere, writable only in `hive.yaml` — so no surface can nudge an owner
  toward lowering it. Answers the RFC's four open questions as recommendations,
  and reuses `holdguard`'s commit-author drift for "reworked by a human first".
  All phases have since landed on `v6` — config floor, matcher, manual
  dispatch, outcome ledger and suspend rule, item-tier matching across
  [#8083](https://github.com/hivecommons/hive/pull/8083)–[#8163](https://github.com/hivecommons/hive/pull/8163),
  automatic dispatch (S8) in [#8633](https://github.com/hivecommons/hive/pull/8633) —
  and the RFC closed 2026-09-24 on the live-hive runbook evidence S8 was gated
  on. Automatic dispatch stays opt-in per lane and off by default.
- [Capability-aware contributor task assignment: the hub/relay decision boundary](capability-aware-assignment-boundary.md) — **parked** (2026-12-22, #26067; RFC #6825 closed with its decisions unsettled). Grounds RFC #6825 in the `v5` contributor protocol: the hub owns selection while the relay owns launch and veto, capability matching fails closed the way the quota guard's `unknown ⇒ HOLD` does, mixed-version behaviour reuses the #6954 `relay_capabilities`/`DeclaresCapability` matrix, and the #6541 in-flight quota park is resolved toward a first-class capacity verdict rather than `task_failed`/`environment`. Self-declared capability stays input, never authority. Leaves the tier vocabulary, evidence source, and lease-accounting for the park path as open questions for maintainers.
- [Automatic repo ACMM onboarding reconciler](repo-acmm-onboarding.md) — **declined** (RFC #6235 closed; #6111 on hold).
  Design for per-repo ACMM targets, gap-to-work reconciliation, explicit
  `agent-actionable` / `needs-human` / `waived` classification, and the
  anti-gaming controls required before agents generate onboarding PRs. Credits
  RFC #6235 and relates it to #6111, #6264, and #6208.

- [Hub master secret rotation](master-key-rotation.md) — **partly shipped.** Why
  every signing value on the platform (heartbeat bearer, session cookie, session
  and SSO Ed25519 seeds, impersonate, terminal, invite keys) is a pure function
  of one master with no generation marker, which makes rotation a fleet-wide
  flag day, and the generations design that ends it. The foundational
  generations code and the session-cookie domain have landed
  (`src/pkg/hub/hub_generations*.go`, `hub_cookie_generations.go`); the
  remaining per-domain adoptions listed under "Follow-on PRs" are still pending.
- [Wrapped master delivery to push-reported spokes](master-delivery-wrapped.md) —
  **design only**. Read it after master-key-rotation.md: rotation is complete on
  the hub and delivers nothing to the two thirds of the fleet on push-reported
  clusters, which the hub cannot write to by design. Records Option D — the spoke
  generates a keypair, publishes the public half over its own outbound heartbeat,
  and the hub seals each new master to it — and why Options A and B were
  rejected. Earlier unwired wrapkey primitives were removed as dead code in
  [#5697](https://github.com/hivecommons/hive/pull/5697), so no sealing
  primitive or spoke-side wrapping-key lifecycle is currently implemented.
- [PR reach telemetry](pr-reach-telemetry.md) — **partly shipped.** The design
  behind attributing merged code to what is actually running, and the anchoring
  rule that governs it: **merged ≠ deployed ≠ running**, so reach must attribute
  to the commit executing in the binary, never to the merge or publish event.
  Phase 1 (version-stamped spans, `hive.component` attribute) and phase 2a
  (per-component reach counters) have landed; phases 2b (#3994) and 2c (#3995)
  are pending, and this is the page to read before implementing them. Its
  `v2/pkg/...` path examples are **deliberately historical** — PRs merged before
  the `v2/` → `src/` rename report those paths from the forge API forever, and
  the component mapper still handles both eras (`src/pkg/reach/mapping.go`).
- [Sourcing token metering from ccusage behind a tokens.Source seam](token-metering-ccusage.md) — **accepted; implementation tracked in [#26111](https://github.com/hivecommons/hive/issues/26111).**
  Design for replacing most hand-written token parsing with a pinned offline
  ccusage subprocess behind a `tokens.Source` seam, while preserving Hive's
  attribution layer, native-versus-estimated cost labeling, and Bob coverage.
  Credits RFC #6234 and incorporates the v5 #6142 scanner cleanup.
- [Knowledge system and the ACMM developer journey](knowledge-system.md) —
  **partly shipped.** The layered llm-wiki knowledge base — layers,
  subscriptions, the pre-seeded deployment vault, and the extraction/promotion
  APIs — as the mechanism for making Hive useful from ACMM Level 1 upward. The
  wiki layers, the seed vault, and programmatic extraction are live; the
  `scheduler.RunCurator(schedule)` wiring this document plans is **not
  implemented**, so `knowledge.curator.schedule` is accepted and defaulted but
  read by nothing. See [Knowledge curator](../knowledge-curator.md) for the
  programmatic path that does work today.

- [The Tool-Approval Desk](tool-approval-desk.md) — **shipped (vertical
  slice), default-off.** RFC [#4000](https://github.com/hivecommons/hive/issues/4000):
  one decision point every approval-shaped request resolves through, replacing
  four independently-grown gates with one testable function, keyed on the
  hive's ACMM level, with operator policy expressed as data and an auditable
  record of *why* each action was allowed or blocked.

- [RFC: re-entrant conversation-as-state agent turn model](reentrant-turn-model.md)
  — **design only / proposed (RFC [#4002](https://github.com/hivecommons/hive/issues/4002)).**
  The original RFC text: moving agent runtime state out of persistent
  tmux-hosted CLI processes into serialized, re-entrant turn state. Read the
  staged follow-ups — the state inventory below, the turn-model spike, and the
  handoff evaluation — for what has actually been investigated since.

- [Agent state inventory — where in-process suspended state lives today](agent-state-inventory.md)
  — **historical (stage 1 of RFC #4002).** Docs-only inventory of the state
  suspended inside agent processes and tmux memory buffers, verified
  symbol-by-symbol against `v5` at the time of writing; the first step of the
  maintainer-agreed sequence inventory → journaled prototype → handoff
  evaluation.

- [The agent turn model and where in-process state lives](agent-turn-model.md) —
  **spike / investigation, steps 1 and 2 complete.** A cited map of how hive
  drives an agent turn today and which state does not survive restart, plus an
  isolated `pkg/turn` prototype: serialized conversation and operation state,
  a re-entrant structured `Step`, atomic scrubbed persistence, and a replay
  test that kills a contribute-shaped turn at every operation boundary. It is
  not wired to the tmux loop or contributor relay, and takes no production
  decision. Read it before steps 3-4, particularly for the unresolved fork:
  backend-specific resume envelopes versus an API-shaped backend hive owns.

- [Evaluating a handoff path for the re-entrant turn model](agent-turn-handoff.md)
  — **spike / investigation, no decision taken.** Step 3 of the same RFC. Its
  finding is that hive built handoff's two hard mechanisms twice: as of #6056
  `pkg/convergence/mutation` (#4255) is wired around the runtime
  external-effect boundary, while `pkg/turn` remains a second journal,
  and nothing imports either. No single store has all three properties handoff
  needs — atomic claim, cross-process serialization, corruption-resistant
  persist — and the three partial implementations each hold a different two.
  Recommends **no queue, and not yet**, with ordered prerequisites, and narrows
  the beads-checkpointing challenge to the one variable still undecided.

- [Copilot per-repo cost capture at the MITM proxy](copilot-cost-capture.md) —
  **investigation, no decision taken.** Phase 4 of epic #4836, which asked
  whether Copilot token usage can be captured per request with repo context and
  timestamps at the proxy. Its answer is a recommendation **against** building
  phase 4 as scoped: per-request usage is available and already captured
  (`src/crux/proxy/github_proxy_copilot.go:236`), but per-request repo context is not
  available at the proxy in any form, and the nearest substitute — a "last
  `api.github.com` repo seen" from `ExtractRepo` — is an inference from read
  traffic, weaker than the audited `repo=` events phase 3 already joins against.
  Read it for the one separable finding that is worth doing: the proxy has the
  timestamps and `InferenceSink` discards them, so persisting per-request usage
  with its timestamp would move Copilot from "structurally impossible" to
  phase 3's existing join, in `pkg/tokens` only and off the request path.
- [GitHub @-mention triggers](github-mention-triggers.md) — **shipped (v6), all three phases.**
  The first inbound GitHub trigger: a human summons an agent by mentioning the
  App on an issue or PR, mirroring the Linear agent-session path
  (`pkg/linearagent`) that already exists. Poll-first transport so it works on
  push-reported spokes, a mention grammar with `ask <agent>` routing under the
  `linear.session_agent` resolution rule, a kick built like the Linear
  responder's, replies through `Converse` on the existing watcher write path
  with no new outbound surface, and seven guards each mapped to a mechanism
  that already has a runtime (dashboard role list, `review_bots` loop list,
  an App-reply-counted per-thread cap, ioscan input enforcement). Records the #5591 lesson: the
  channel type ships with its runtime or not at all. Credits RFC #7483. Phases
  1–3 landed on `v6` in [#7582](https://github.com/hivecommons/hive/pull/7582),
  [#7597](https://github.com/hivecommons/hive/pull/7597), and
  [#7623](https://github.com/hivecommons/hive/pull/7623); the maintainer
  questions the page raised are all answered there.
- [Discord reaction-consensus issue promotion](discord-issue-promotion.md) — **proposed.**
  Design for turning Discord community reaction consensus into the same
  approval label that `project.issue_filter.require_labels` already uses, while
  keeping the bot credential-free and having Hive perform the audited,
  server-side allowlisted label write. Credits RFC #6239 and records the
  Discord intents/partials trap before implementation.

- [Nous → Spek: the winning experiment as a `spek-new` source](nous-spek-source.md)
  — **proposed / design only, no Hive change.** #17020: what the external Nous
  framework leaves on disk for a winning candidate (`best_found.json`,
  `meta_findings.json` `deployment_recommendation`, findings, bundle
  `code_changes`), what Hive reads of it (two files at boot, a ledger
  vocabulary the framework's rows don't share), and what `spek-new` accepts (a
  `sources[].uri`). Proposes a straw-man artifact and publishing it as a GitHub
  issue so `spek-new` can start from the link, and lists the questions the Nous
  team has to answer.

- [`hive tui` — a terminal dashboard for Hive](tui.md) — **shipped (v1).** The
  design record for the k9s-style terminal client tracked in #4907: scope, the
  fixed architecture decisions, the default 2x2 pane layout, the keybinding
  table, and the golden-file testing convention. Every v1 sub-issue has landed;
  [`src/docs/hivectl.md`](../hivectl.md#tui--live-terminal-dashboard) is the
  operator reference for what actually shipped and the one to read first — this
  page is read afterward, for the reasoning and the two corrections it carries
  against the sub-issue bodies: their `v2/...` paths are pre-#3996 spellings
  that map to `src/pkg/tui/...`, and `dashboard/openapi.json` — which the epic
  names as the contract for every client task — originally published 32 of the
  dashboard's 298 routes and no write operations at all, closed by #5023.
- [Agent host confinement on the default (unconfined) launch path](agent-host-confinement.md)
  — **investigation, no decision taken.** #4918: an agent doing correct,
  benign work on an assigned third-party repo ran that repo's own test suite,
  which reached the operator's real bootloader via `rpm-ostree kargs`, stopped
  only by polkit. Maps the default tmux launch path
  (`src/crux/agent/manager.go`, `bin/agent-launch.sh`) against the three
  deployment modes (hub pod, containerized `contribute-hive`, `contribute-hive
  ... local`) and establishes precisely what #4938's merged host-state denylist
  covers — the reported command family, on the `Bash` tool surface, by bare
  command word — and what it leaves open: absolute-path/wrapper invocation,
  unlisted polkit-reachable actions, non-`Bash` tool surfaces, and plain
  filesystem writes outside any denied command. Surveys confinement options
  (Podman sandbox, bwrap/systemd-run, seccomp, dedicated low-privilege UID, a
  disposable VM) with real costs, and recommends closing the existing Podman
  sandbox's double opt-in gate (`src/pkg/config/agent_config.go`) for
  `contribute-hive` once its CI coverage gap is closed, keeping the denylist as
  the floor elsewhere.

## Adding a document here

Add the page, then add a line above saying what a reader gets from it **and its
status**. A design document that outlives its implementation is normal and fine;
a design document a reader mistakes for current behaviour is not, which is what
the status is for.

Pages in this directory are reached through this index rather than through
[`src/docs/documentation-map.md`](../documentation-map.md) directly, the same delegation
[`adr/`](../adr/README.md) uses. That is also why the docs-index reminder
workflow does not flag them: it is scoped to the top level of `src/docs/` on
purpose, so a directory with its own README never trips it.
