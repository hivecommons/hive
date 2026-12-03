# RFC #21276: Intelligent, adaptive, cost-aware model routing

Status: proposal, exploratory, open for maintainer discussion, not accepted
Target: Hive v5 (design only; no implementation is authorized by this page)
Scope: how Hive picks the model, harness (backend) and reasoning effort for a unit of work
Refs: [#21276](https://github.com/hivecommons/hive/issues/21276), [#5698](https://github.com/hivecommons/hive/issues/5698), [#6825](https://github.com/hivecommons/hive/issues/6825), [#3958](https://github.com/hivecommons/hive/issues/3958), [#14625](https://github.com/hivecommons/hive/issues/14625), [#8487](https://github.com/hivecommons/hive/issues/8487), [#2322](https://github.com/hivecommons/hive/issues/2322), [#7629](https://github.com/hivecommons/hive/issues/7629), [#9638](https://github.com/hivecommons/hive/issues/9638)
Related designs: [RFC #5698](rfc-5698-backend-capacity-model-inventory-placement.md), [RFC #6825](rfc-6825-capability-aware-contributor-task-assignment.md), [RFC #17054](rfc-17054-llm-ranked-knowledge-advisor.md)

> **This page is a discussion document, not an adopted design.** It asks
> whether Hive should pick models, harnesses and reasoning effort per unit of
> work, and if so, how. It does not assume the answer is yes. The decision
> belongs on the RFC issue, following the [RFC process](../src/docs/rfc-process.md).
> Nothing here has shipped, and nothing here authorizes agents to create
> implementation issues. Section [13](#13-maintainer-discussion-points)
> lists the questions maintainers need to settle first.
>
> **How to read the evidence.** Each claim is marked as one of:
>
> - **Fact**: verified in Hive source or docs at v5
>   [`bb4a03bd8`](https://github.com/hivecommons/hive/tree/bb4a03bd887e60519fbebadce6398c5ee05afaec),
>   or in upstream source at the commit named.
> - **Assumption**: believed true but not verified here.
> - **Hypothesis**: something to test.
> - **Proposal**: a design suggestion for discussion.
> - **Open question**: something maintainers have to decide.
>
> Source links are pinned to that commit, so line numbers do not drift. All
> configuration keys and interfaces on this page are **illustrative proposals**,
> not existing settings.

## Contents

1. [Executive summary](#1-executive-summary)
2. [Motivation and problem statement](#2-motivation-and-problem-statement)
3. [Goals and non-goals](#3-goals-and-non-goals)
4. [Prior art](#4-prior-art)
5. [Licensing and intellectual property](#5-licensing-and-intellectual-property)
6. [Current state of Hive](#6-current-state-of-hive)
7. [Architectural alternatives](#7-architectural-alternatives)
8. [Proposed direction](#8-proposed-direction)
9. [Routing granularity and persistent sessions](#9-routing-granularity-and-persistent-sessions)
10. [Cost, outcomes, and learning](#10-cost-outcomes-and-learning)
11. [Security and governance](#11-security-and-governance)
12. [Operations, observability, and maintenance](#12-operations-observability-and-maintenance)
13. [Maintainer discussion points](#13-maintainer-discussion-points)
14. [Incremental implementation options](#14-incremental-implementation-options)
15. [Evaluation and success criteria](#15-evaluation-and-success-criteria)
16. [Risks and disadvantages](#16-risks-and-disadvantages)
17. [Unresolved questions](#17-unresolved-questions)
18. [References](#18-references)

## 1. Executive summary

Today an operator picks a backend, model and reasoning effort for each Hive
agent, and every unit of work that agent does runs with that choice. Hive
already changes that choice in a few narrow, rule-based cases:

- provider rotation when quota runs out;
- authentication failover;
- review-model pools that exclude the author's model;
- a cheaper review model for bot-authored PRs;
- inference-gateway placement for ACMM pack agents.

Hive also records per-model outcomes (PRs by model, rework stats, review
accuracy by author family) and estimates cost per agent and per launch.

Several open-source projects route work across models inside a single harness.
Of the five this RFC was asked to study:

- [opencode-model-router](https://github.com/marco-jardim/opencode-model-router)
  is the most developed. It has a deterministic classifier, a Beta-posterior
  success scoreboard fed only by verified outcomes, an expected-cascade-cost
  rule, and a `static → shadow → advise → enforce` rollout. It is
  **GPL-3.0-only**, so its code cannot enter Hive.
- [pi-smart-router](https://github.com/beettlle/pi-smart-router) states MIT in
  `package.json` but ships no LICENSE file.
- The other three are MIT.

None of them route across harnesses, which is the problem Hive actually has.

**Proposed direction, for discussion:**

1. Do not build a new subsystem yet.
2. First add the measurements needed to tell whether routing would help: a
   single work-attempt record and per-class outcome reports with confidence
   intervals.
3. Then add a small, internal, deterministic **route advisor** behind a narrow
   interface. It runs in shadow mode and only produces logged recommendations.
4. Only after measured evidence, let it act. Start with low-risk work at kick
   and delegation boundaries, never mid-session, and only within a candidate
   set that the operator approved.

Any implementation would be independent and Apache-2.0, built from published
concepts, with no upstream code ported. Fleet-wide learning, ML classifiers,
and third-party routing plugins are out of scope for any first phase.

Maintainers might reasonably decide **not** to do this:

- The signal is noisy.
- Hive's main costs are subscription quotas rather than metered tokens.
- The governance surface is large.
- A per-role static configuration, plus the existing review routes, may
  already capture most of the benefit.

[Section 16](#16-risks-and-disadvantages) argues that case.

## 2. Motivation and problem statement

### What operators pay for

**Fact.** Hive operators spend money and quota on agents that do very
different work:

- triaging an issue;
- bumping a lockfile;
- fixing a flaky test;
- reviewing a security-sensitive PR;
- designing a protocol change.

Today the model, backend and effort are agent settings
([`AgentConfig.Backend`, `.Model`, `.ReasoningEffort`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/crux/config/agent_config.go#L133-L148)).
Every kick an agent receives uses its configured choice, whatever the task.

**Fact.** Hive has already hit the cost of this in one place. The reviewer-cost
analysis in [#14625](https://github.com/hivecommons/hive/issues/14625) found
that bot-authored PRs (Dependabot, Renovate) cost **$38.61/day across three
hives**, all reviewed on a frontier model. The fix was a rule-based route,
`review.bot_authors` / `review.bot_author_model`
([`pkg/review/bot_route.go`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/review/bot_route.go#L142)),
not a general router.

**Fact.** [#2322](https://github.com/hivecommons/hive/issues/2322) recorded
that the Governor UI advertised "downgrading models to stay within budget"
when no such behavior existed. The only budget actuator is kick suppression.
The issue was closed after the claim was corrected, not by adding downgrading.
At least one user expected this capability.

### Where a fixed model can be wrong

**Hypothesis.** A fixed per-agent model is likely wrong in both directions for
some work:

- **Too strong:** it wastes quota or money on mechanical tasks.
- **Too weak:** it wastes review cycles, CI runs and maintainer attention on
  tasks the model cannot do. Hive's PR rework stats exist because operators
  wanted to see this
  ([#8487](https://github.com/hivecommons/hive/issues/8487)).

**Hypothesis.** The cost that matters is the **expected total cost of a
verified completion**, not the price of one attempt. That total includes:

- retries;
- review rounds;
- CI;
- human intervention;
- the cost of a regression that ships.

A cheaper model that needs three attempts and a human rescue is more expensive
than a frontier model that succeeds once.

### The problem this RFC addresses

Hive has no principled, auditable, governance-safe way to answer this
question for a unit of work:

> Which approved (harness, model, effort) is likely to complete this work
> acceptably at the lowest expected total cost, given current quota?

Hive also has no way to know whether answering it automatically would be
better than the operator's static choice.

## 3. Goals and non-goals

### Goals (proposal)

- **G1.** Decide whether adaptive routing belongs in Hive at all, and on what
  evidence.
- **G2.** If it does, define a design that:
  - is subordinate to governance;
  - is opt-in and auditable;
  - can be disabled in one step;
  - changes nothing for existing deployments by default.
- **G3.** Reuse what exists rather than duplicate it:
  - rotation and headroom;
  - the [RFC #5698](rfc-5698-backend-capacity-model-inventory-placement.md)
    placement contracts;
  - review-model pools;
  - the classifier;
  - PRs-by-model;
  - cost attribution;
  - the audit log.
- **G4.** Measure before acting: baseline telemetry, then shadow mode, then
  bounded enforcement.
- **G5.** Stay vendor-neutral. No model names or generations belong in the
  architecture.
- **G6.** Stay Apache-2.0-clean, with no proprietary routing service and no
  commercial intermediary.

### Non-goals (proposal)

- Per-inference-request routing inside a running harness session. That is the
  harness's job; see [section 9](#9-routing-granularity-and-persistent-sessions).
- Changing permissions, ACMM level, trust tier, or any gate as a result of a
  model choice.
- Automatically adopting public benchmark rankings into policy. This matches
  [RFC #5698](rfc-5698-backend-capacity-model-inventory-placement.md)'s
  non-goal.
- Fleet-wide or cross-hive learning in any initial phase.
- ML classifiers, embeddings, or bandits in any initial phase.
- Third-party routing plugins in any initial phase.
- Replacing the operator's configuration. A router, if any, chooses only among
  candidates the operator approved.

## 4. Prior art

Each project was cloned and read at the commit named below; file paths cited
are in that project's tree. Licenses were read from each repository's LICENSE
file and package manifest on 2026-12-03. Star counts and activity drift and
are omitted on purpose.

### 4.1 Projects requested for review

| Project | License (verified) | Lang / size | Hook point | Granularity | Method | Learns |
|---|---|---|---|---|---|---|
| [marco-jardim/opencode-model-router](https://github.com/marco-jardim/opencode-model-router) @ `bcabce1` | **GPL-3.0-only** (`package.json:25`; stock GPLv3 LICENSE) | TypeScript, ~129k LOC src, ~259k LOC tests | OpenCode plugin hooks (`chat.params`, `tool.execute.before/after`, `experimental.chat.system.transform`) | Per delegated subagent dispatch; tier plus effort variant | Prompt-injected tier protocol by default; opt-in rules classifier, Beta posterior, expected-cascade-cost, margin rule | Only in opt-in `shadow`/`advise`/`enforce` modes |
| [beettlle/pi-smart-router](https://github.com/beettlle/pi-smart-router) @ `2c87b78` | MIT stated in `package.json` and README; **no LICENSE file**; GitHub reports none | TypeScript, ~29k LOC src | pi virtual model `smart-router/auto` | Per request, with session pinning | Multi-stage pipeline: keyword triage, ONNX embeddings, expected cost with quota decay, logistic P(success), cache-breakeven pin rule | Offline-trained; neutral below 30 samples |
| [Marble-GP/opencode-adaptive-fusion](https://github.com/Marble-GP/opencode-adaptive-fusion) @ `9cfa487` | MIT | TypeScript, one 6.8k-line file | `experimental.model.resolve`, `http.request/response` | Per session or request, with provider-chain rescue | Keyword classification, benchmark-seeded Beta priors with a staleness rule, ε-greedy | Online; tests mirror the code instead of importing it; no CI |
| [CoresoftHQ/pi-litellm-autorouter](https://github.com/CoresoftHQ/pi-litellm-autorouter) @ `830ef2c` | MIT (a declared port of LiteLLM's MIT auto-router) | TypeScript, ~6k LOC | pi virtual model `autorouter/tiered` | Once per prompt, held for the run | Regex/keyword complexity scorer, override ladder, optional Thompson-sampling bandit with upstream constants marked "UNVALIDATED" | Optional |
| [sdananjay/omp-task-router](https://github.com/sdananjay/omp-task-router) @ `59ddb82` | MIT | TypeScript, ~800 LOC | OMP `before_subagent_spawn` | Per delegated task | One cheap-model LLM call classifies into three tiers; fail-open; respects an explicit model | No |

**opencode-model-router in detail.** This was the primary subject. All points
below are **facts** from its source and docs at `bcabce1`.

- **The default is prompt engineering, not routing.** `routing.engine`
  defaults to `static`. In that mode the plugin injects a compact protocol
  into the orchestrator's system prompt, and the orchestrating LLM chooses
  `@fast`/`@medium`/`@heavy` itself. The README's "routes every coding task
  automatically" describes that LLM's compliance, not deterministic
  enforcement.
- **The opt-in engine** (`docs/ROUTING_ENGINE.md`) has four modes: `static`,
  `shadow` (log only), `advise` (hint only) and `enforce` (rewrite the
  dispatch). Its parts:
  - **Classifier.** A pure rules classifier (`src/routing/classify/rules.ts`)
    produces class, risk, scope, needs and confidence. A model classifier is
    consulted only below 0.7 confidence, and it can only narrow the result.
  - **Privacy gate.** Text containing credential-like content never reaches a
    model classifier.
  - **Scoreboard.** A Beta posterior per *(class × agent × model#variant)*,
    fed only by *verified* outcomes. It decays with a 14-day half-life and
    caps at 50 effective samples (`src/routing/outcomes/beta.ts`).
  - **Decision kernel.** An expected-cascade-cost recurrence
    `C(k) = c_k + tax_k + (1 − p_k)·[d·C(next) + (1 − d)·U]`, where `U` is a
    give-up cost that depends on risk (`src/routing/engine/kernel.ts`).
  - **Switch rule.** It requires a 20% margin, confidence ≥ 0.7, at least 5
    effective outcomes before switching *down*, and a tier floor. It never
    switches down on high-risk work without failure detection, and never
    reroutes a pinned dispatch or a resume.
  - **Units.** Costs are compared in USD only when every candidate is priced;
    otherwise all are compared in relative ratios. Unpriced is not free.
- **Limitations its own docs admit:**
  - In tier mode it never explores, so cheaper rungs can stay untested.
  - The rules classifier "is conservative, not clever".
  - Its dogfood numbers are "evidence of behaviour, not a benchmark".
  - Its quoted savings are simulations.
  - It does not route on remaining quota.
- **Size.** It is a very large surface (~130k LOC), and most of it is executor
  and verification machinery rather than routing.

### 4.2 Additional projects found

| Project | License | Relevance |
|---|---|---|
| [weave-os/router](https://github.com/weave-os/router) @ `8469245` | Apache-2.0, **Go** | A per-request proxy, closest to Hive in language. ML sidecar for classification; deterministic Go selection; subscription-seat routing that prefers observed headroom and breaks ties by earliest quota reset; session pins; effort as part of the served identity. Self-hosting needs Docker and Postgres. Its docs record an incident where a misconfigured roster sent ~20% of turns to maximum-tier models, which is why it now validates the roster fail-loud at boot. |
| [lm-sys/RouteLLM](https://github.com/lm-sys/RouteLLM) | Apache-2.0 | Binary strong/weak router trained on chat preference data with a calibrated threshold. Dormant since 2024-08. Chat preferences are not agentic coding outcomes. |
| [BerriAI/litellm](https://github.com/BerriAI/litellm) `router_strategy/` | MIT outside `enterprise/` | Complexity (regex), LLM and capability classifiers, an adaptive bandit, budget limiter, session affinity. Hive already integrates LiteLLM as an inference gateway (`src/crux/config/litellm_route.go`). |
| [musistudio/claude-code-router](https://github.com/musistudio/claude-code-router) | MIT | A local gateway for several coding CLIs with an ordered, first-match policy engine and user route scripts. Rule-based; no learning. |
| [aurelio-labs/semantic-router](https://github.com/aurelio-labs/semantic-router), [vllm-project/semantic-router](https://github.com/vllm-project/semantic-router) | MIT, Apache-2.0 | Embedding-based intent routing. General purpose, not cost-aware model selection. |
| [withmartian/routerbench](https://github.com/withmartian/routerbench) | MIT | Evaluation harness and dataset for routers. |
| Martian, NotDiamond hosted API, OpenRouter `auto` | Proprietary services | Noted only. Excluded by this RFC's requirement for local operation. |

### 4.3 Research literature

| Paper | arXiv | Idea | Claim (from its abstract) |
|---|---|---|---|
| FrugalGPT | [2305.05176](https://arxiv.org/abs/2305.05176) | Cascade: try a cheap model, escalate when a scorer rejects | Up to 98% cost reduction matching the best single model |
| AutoMix | [2310.12963](https://arxiv.org/abs/2310.12963) | Self-verification plus a POMDP router | Over 50% cost reduction for comparable performance |
| Hybrid LLM | [2404.14618](https://arxiv.org/abs/2404.14618) | Pre-generation difficulty router with a tunable quality target | Up to 40% fewer large-model calls with no quality drop |
| RouteLLM | [2406.18665](https://arxiv.org/abs/2406.18665) | Routers learned from preference data | Over 2× cost reduction in some cases |
| RouterBench | [2403.12031](https://arxiv.org/abs/2403.12031) | Benchmark dataset of 405k+ inference outcomes | Standard evaluation framework |
| RouterDC | [2409.19886](https://arxiv.org/abs/2409.19886) | Dual contrastive learning router | Modest gains over prior routers |

**Interpretation.** These results come from single-turn QA and chat
benchmarks. Hive's unit of work is a multi-step agentic task with tools, CI,
human review and delayed outcomes. None of the headline savings should be
assumed to transfer.

### 4.4 Concepts and where they apply

| Concept | Source(s) | Applies to Hive? |
|---|---|---|
| Route at delegation or task boundaries, not per request; pin for the run | opencode-model-router, omp-task-router, pi-litellm-autorouter, Weave session pins | **Yes.** It fits Hive's kick and subagent boundaries and keeps prompt caches. |
| Deterministic rules classifier first; a model classifier only below confidence and only to narrow | opencode-model-router, LiteLLM complexity router | **Yes**, as a concept. Hive already has `pkg/classify`. |
| Per-(class, harness, model, effort) success scoreboard fed only by verified outcomes, with decay and sample caps | opencode-model-router | **Yes**, as a statistic. "Verified" needs a Hive definition; see [§10](#10-cost-outcomes-and-learning). |
| Expected cost of completion including escalation and give-up cost | opencode-model-router, pi-smart-router, FrugalGPT | **Yes**, as a model. Units must stay separate (USD, quota share, local time). |
| Evidence-gated downward switches; floors; never down on high risk | opencode-model-router | **Yes.** It maps onto RFC #5698 tier floors. |
| `static → shadow → advise → enforce` rollout with a decision log | opencode-model-router | **Yes.** It is the most transferable operational idea. |
| Quota as an opportunity cost; prefer seats with headroom and early reset | pi-smart-router, Weave | **Yes.** Hive's binding constraint is often a subscription window ([#3958](https://github.com/hivecommons/hive/issues/3958)). |
| Cache-breakeven rule for switching | pi-smart-router | **Partly.** Relevant only if Hive ever switches inside a session, which this RFC advises against. |
| Privacy gate before any external classifier | opencode-model-router | **Yes**, if a model classifier is ever used. |
| Prompt-injected routing protocol; virtual-model hooks; HTTP-level rewrites | opencode-model-router, pi-*, adaptive-fusion | **No.** These are specific to one harness. Hive does use a prompt-level instruction for review delegation today; see [§6.3](#63-model-selection-pinning-and-switching). |
| Benchmark-seeded priors | adaptive-fusion | **Cautiously.** Only as labelled, non-authoritative priors, consistent with RFC #5698 and #6825. |

## 5. Licensing and intellectual property

This section is prominent on purpose. It separates **facts** from
**interpretations** and from **questions for counsel**. Nothing here is legal
advice.

### 5.1 Facts about Hive

- Hive is licensed **Apache-2.0**
  ([`LICENSE`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/LICENSE);
  `security-insights.yml`).
- Hive's README and `GOVERNANCE.md` describe Hive Commons as a **CNCF Sandbox
  project** ([cncf/sandbox#516](https://github.com/cncf/sandbox/issues/516)).
  `src/docs/cncf-sandbox-onboarding.md` records that the vote passed and the
  contribution agreement was signed.
- Contributions require a **DCO sign-off**; there is no per-contributor CLA
  (`CONTRIBUTING.md`).
- `NOTICE` is generated by CI from Go module licenses. CI rejects GPL, AGPL,
  SSPL and other forbidden licenses in the Go dependency graph
  (`src/scripts/validate-generated-notice.sh`). That gate lets LGPL and MPL
  through.
- **Inconsistency.** The copyright line in `LICENSE` reads "The KubeStellar
  Authors", but the README reads "The Linux Foundation and Hive contributors".
  This RFC does not resolve it; it is listed for counsel.

### 5.2 Facts about CNCF policy

- [CNCF charter §11](https://github.com/cncf/foundation/blob/main/charter.md):
  - Inbound and outbound code is Apache-2.0.
  - Documentation is CC-BY-4.0.
  - The Governing Board can grant exceptions.
- The [CNCF allowed third-party license policy](https://github.com/cncf/foundation/blob/main/policies-guidance/allowed-third-party-license-policy.md)
  auto-approves Apache-2.0, MIT, BSD, ISC and similar permissive licenses,
  subject to its conditions. GPL, LGPL, AGPL and MPL are **not** on the list.
  Anything else needs a license exception, requested through the
  `cncf/foundation` exception process.

### 5.3 Facts about upstream licenses and compatibility

| Upstream | License | Can its code enter Hive? |
|---|---|---|
| opencode-model-router | GPL-3.0-only | **No.** GPLv3 code cannot be relicensed into an Apache-2.0 work. Compatibility runs one way: Apache-2.0 code can go into GPLv3 works ([FSF license list](https://www.gnu.org/licenses/license-list.html#apache2)). The ASF classes GPL as "Category X" for its own projects ([ASF resolved.html](https://www.apache.org/legal/resolved.html)). The license is also outside the CNCF allowlist. |
| pi-smart-router | MIT stated in the manifest; no LICENSE file | **Not without clarification.** The grant is declared but the license text is missing. Ask the author before relying on it. |
| opencode-adaptive-fusion, pi-litellm-autorouter, omp-task-router, claude-code-router, semantic-router, RouterBench | MIT | Permissive and allowlisted. Copying would still need attribution and NOTICE handling, and the other allowlist conditions apply. |
| LiteLLM | MIT outside `enterprise/` | MIT parts yes; the `enterprise/` directory no. |
| RouteLLM, Weave router, vLLM semantic-router | Apache-2.0 | Compatible, with Apache-2.0 §4 notice obligations. |

### 5.4 Interpretations (widely held, not certified)

- **Ideas versus code.** US copyright protects expression, not ideas, methods
  or algorithms ([17 U.S.C. §102(b)](https://www.law.cornell.edu/uscode/text/17/102)).
  Beta posteriors, expected-cost cascades, shadow modes and evidence gates are
  published concepts, and they predate these projects in the literature cited
  in [§4.3](#43-research-literature).
- **Translation is derivative.** A TypeScript-to-Go translation that keeps
  structure, decomposition, naming, prompt text or configuration schemas is
  very likely a derivative work (17 U.S.C. §101 lists "translation"). That
  would carry the GPL.
- **Independent implementation is the conventional low-risk path.** Implement
  from published papers and from a short behavioral spec written in Hive's
  own words. Do not copy prompt text, constants tables or config schemas from
  GPL sources.
- **Agent-assisted rewrites count as porting.** Hive is agent-driven. An agent
  that reads GPL source and then "rewrites" it in Go raises the same
  provenance questions as a human doing so. The DCO sign-off still rests on a
  human, who would be certifying something they cannot verify.
- **Separate components.** An optional component in a separate process is
  usually treated as a separate work under the FSF's "mere aggregation" view.
  This depends on Hive not linking it, not sharing internal data structures
  with it, and talking over a narrow interface such as exec, a socket or
  HTTP. If Hive *distributed* such a component, the GPL would apply to that
  component, and CNCF would likely need to be consulted.
- **Patents are a separate question.** Independent implementation does not by
  itself avoid patents.

### 5.5 Options for maintainers

| Option | Risk | Notes |
|---|---|---|
| A. Independent implementation from published concepts (papers, Hive-authored spec) | Lowest | **Recommended default (proposal).** Consistent with CNCF §11. Contributors working on it should not copy from GPL sources. |
| B. Formal clean-room process: one person writes a spec from the GPL code, a second who has not read it implements | Low, high process cost | Only worth it if maintainers want close behavioral parity with opencode-model-router, which this RFC does not recommend. |
| C. Ask upstream to dual-license or relicense (for example Apache-2.0 or MIT) | Depends | Needs every copyright holder's consent in writing. opencode-model-router's history appears to be mostly one author, but that is an **assumption** pending a contributor audit. |
| D. Collaborate upstream on a shared, permissively licensed spec or test corpus (for example routing-decision fixtures) | Low | It benefits both sides without moving code. |
| E. Optional, separately distributed component that Hive invokes over a generic interface (an exec or HTTP "route advisor" contract) | Moderate | Hive would ship only the Apache-2.0 interface and never bundle the component. Whether CNCF needs a §11(c) review is a question for counsel. |
| F. Depend on a permissive external project (for example a LiteLLM gateway the operator already runs) | Low to moderate | Respects the allowlist if the component is fetched rather than vendored. It still widens the attack and maintenance surface; see [§7](#7-architectural-alternatives). |

### 5.6 Attribution and provenance (proposal)

If maintainers accept any implementation work, these would apply:

- Implementing PRs state which published sources informed the design, and
  that no GPL source code was copied or translated.
- If anything permissive is ever vendored, follow the CNCF allowlist rules
  (third-party folder or build-time fetch) and update NOTICE.
- If maintainers want certainty, ask CNCF / Linux Foundation legal before
  Phase 3 ([§14](#14-incremental-implementation-options)). The route is the
  `cncf/foundation` issue templates or CNCF staff via the onboarding tracker.

### 5.7 Questions for counsel

1. Does an agent-assisted Go implementation of the same *design* as a GPL
   TypeScript project need a documented clean-room process, or is an
   independent spec from public papers enough?
2. Would an optional, separately distributed GPL route advisor that Hive
   invokes over HTTP or exec need a CNCF §11(c) exception if Hive's
   documentation references it? What if Hive's container images include it?
3. Which copyright statement is authoritative for Hive (`LICENSE` versus the
   README)?
4. Is there patent exposure for specific routing methods, such as
   cascade-cost recurrences or subscription-seat ranking?

## 6. Current state of Hive

Everything in this section is **fact** at
[`bb4a03bd8`](https://github.com/hivecommons/hive/tree/bb4a03bd887e60519fbebadce6398c5ee05afaec)
unless marked otherwise. Paths are relative to `src/`.

### 6.1 Governor and scheduling

- The governor schedules kicks by fleet mode and per-agent cadence
  ([`governor.go` `AgentCadence`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/governor/governor.go#L25)).
  The scheduler builds kick content.
- The governor's budget is a spend window. Exhaustion **suppresses kicks**; it
  does not pick cheaper models
  ([`BudgetInfo`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/governor/governor.go#L92),
  which includes `ByModel`; [#2322](https://github.com/hivecommons/hive/issues/2322)).
- `src/docs/token-tracking.md` ("Launch attribution") states that the governor
  window budget is the single *enforced* budget. Launch-cost and model cards
  are for visibility only.

### 6.2 Agent lifecycle and sessions

- Agents are long-lived CLI sessions managed by `crux/agent.Manager`. Sessions
  can resume
  ([`backend_resume.go`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/crux/agent/backend_resume.go)),
  and user sessions get dedicated worktrees. `pkg/sessionprune` handles
  retention of CLI session state.
- **Changing an agent's backend or model restarts it.** `src/docs/agent-configuration.md`
  (bulk models section) says "an agent whose backend or model changed is
  restarted, so a kick in flight is interrupted rather than finished on the
  old backend."
- This is the main architectural constraint on routing granularity. Model is
  an *agent* property, so switching per unit of work by rewriting agent
  config would cost a restart and a lost session context each time.

### 6.3 Model selection, pinning, and switching

| Mechanism | Where | What it does |
|---|---|---|
| Per-agent backend/model/effort | [`agent_config.go#L133-L148`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/crux/config/agent_config.go#L133-L148) | Static operator choice; empty effort means the backend's default. |
| Effort resolution per backend | [`ResolveReasoningEffort`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/crux/config/reasoning_effort.go#L61) | Maps the configured effort onto each harness's own syntax (flag, model suffix, or none). |
| Model pins | [`PinModel`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/crux/agent/manager_routing.go#L315), [`SetModelOverride`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/crux/agent/manager_routing.go#L354) | The code comment says "A pin blocks the governor's auto-selection, never a user's explicit switch." Changes are audited (`AuditAgentModelSet`). |
| Atomic backend+model edit | `PUT /api/config/agent/{name}/models` (`src/docs/agent-configuration.md`) | Validates then applies; restarts the agent. |
| Provider rotation | [`runRotationCheck`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/cmd/hive/main_sweeps.go#L903), [`NextBackendForCadence`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/rotation/rotation.go#L2157) | Opt-in (`governor.rotation.enabled`). Moves an **idle** agent off an exhausted backend to the backend with the most headroom. `RotationConfig.AgentTiers` ([L678](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/crux/config/agent_config.go#L678)) exists, but on v5 the tier lookup is a placeholder: `NextBackendForCadence` discards it (`_ = m.tierOf(agentName)`, [rotation.go#L2214](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/rotation/rotation.go#L2214)), so **same-tier rotation is intended, not enforced**. Tier-aware selection is a prerequisite for routing floors. Pauses ("strands") the agent if nothing has headroom, and never touches an operator pause ([#3958](https://github.com/hivecommons/hive/issues/3958)). |
| Auth failover | [`AuthFailoverConfig`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/crux/config/agent_config.go#L707) | Opt-in; only to operator-approved routes; grace and recovery cooldown. |
| Review-model pools and independence | [`ReviewModelChoice`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/review/independent.go#L48), [`chooseReviewModel`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/review/independent.go#L67); `src/docs/agent-configuration.md` "Reviewer independence" | **Per-kick model choice already exists for reviews.** The planner picks a model from an ordered pool, excluding the author's model (`exclude_author_model`, default true) or model family (`exclude_author_family`, using `pkg/modelfamily`). The choice reaches the agent as a kick instruction to *delegate* the review ("Run this review with `<backend>/<model>`: do not review it yourself"). The instruction sets only the subagent's `model` argument inside the agent's own harness. It does **not** dispatch to another CLI harness, and nothing verifies which backend actually served the review. |
| Bot-author review route | [`applyBotAuthorRoute`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/review/bot_route.go#L142) | Rule-based cheaper model for bot-authored PRs, unless the PR touches operator-listed full-review paths. It respects pool skip and requires-human decisions ([#14625](https://github.com/hivecommons/hive/issues/14625)). |
| Gateway placement for ACMM pack agents | `src/docs/agent-configuration.md` ([#14678](https://github.com/hivecommons/hive/issues/14678)) | Pack-owned agents follow the operator's inference gateway under stated majority rules. Operator-owned backends are never moved. |
| Copilot `auto` model | `pkg/dashboard/cli_models.go` ([#20922](https://github.com/hivecommons/hive/issues/20922)) | Passes routing to the Copilot CLI's own Fusion routing. This is a precedent for **delegating** routing to the harness. |
| Classifier tier and model hint | [`classifyTier`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/classify/classifier.go#L279), [`tierToModel`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/classify/classifier.go#L305) | Keyword and label heuristics produce Simple, Medium or Complex. `tierToModel` maps these to **hardcoded vendor names** (`haiku`/`sonnet`/`opus`). The hint is shown in kick prompts (`pkg/scheduler/lane_messages.go`) and recorded in the timeline (`pkg/scheduler/scheduler.go`). Nothing enforces it. |

**Technical debt relevant to this RFC.** `classify.tierToModel` violates this
RFC's vendor-neutrality goal and duplicates what a capability-tier map would
do. **Open question:** whether any routing work should retire it, replace it
with operator-defined tier names, or leave it as an informational hint.

### 6.4 Backends, catalogs, and capacity

- Supported backends are listed in `crux/config` (`CLIBackends`,
  `InferenceBackends`, `SupportedBackends`, re-exported by
  `pkg/config/crux_aliases.go`). They include Claude Code, Codex, Copilot CLI,
  OpenCode, OMP, Agy, Goose, Aider and inference gateways.
  `src/docs/backend-support-tiers.md` defines *support* tiers, which are not
  capability tiers.
- **Capacity.** `pkg/rotation` has provider probers, normalized
  [`LimitWindow`/`Headroom`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/rotation/rotation.go#L70-L139)
  readings, fail-open semantics where "couldn't probe" is not "exhausted", and
  `GET /api/providers/headroom`.
- **[RFC #5698](rfc-5698-backend-capacity-model-inventory-placement.md)** is an
  *accepted design*. Its later phases are not all built:
  - shared authoritative inventory;
  - opt-in placement;
  - pacing history;
  - model-rung actuators.
- **[RFC #6825](rfc-6825-capability-aware-contributor-task-assignment.md)**
  (contributor capability matching) is an *open proposal* whose own text says
  nothing has shipped.

### 6.5 Roles and work classification

- Lanes and roles include scanner, architect, ci-maintainer, reviewer,
  sec-check, outreach and others. Rosters vary by ACMM level and deployment
  (`src/docs/acmm-policy-matrix.md`).
- `pkg/classify` assigns a lane and a complexity tier from titles, labels and
  keywords. Its inputs (titles and labels) can be influenced by anyone who
  files an issue; see [§11](#11-security-and-governance).

### 6.6 Telemetry, cost, and outcomes

| Signal | Where | Gaps for routing |
|---|---|---|
| Token usage per session (model, backend, agent, input/output, cache read/write) | [`tokens.SessionEntry`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/tokens/collector.go#L15); `src/docs/token-tracking.md` | Reasoning tokens are not a separate dimension across providers. Coverage varies by backend. |
| Estimated and native cost | [`/api/cost` `costResponse`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/dashboard/cost.go#L59) | List-price estimates are not invoices. Subscription and local inference have no common billing basis. Unpriced tokens are excluded, so totals are floors. |
| Launch attribution (agent, trigger, repo, refs) | [`tokens.LaunchRecord`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/tokens/launch.go#L98) | A bounded temporal join, not provider-attested. Records do not carry model, effort or task class. |
| Kick outcomes (turn kind, refusal, PR, push) | [`kickoutcome.Record`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/kickoutcome/kickoutcome.go#L83) | No model, effort or task-class fields. |
| PRs by model, with rework (review rounds, fix attempts, first-pass merge, human change requests) and run-level verified-PR and failure rates | [`aggregateGovernorPRModels`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/dashboard/api_governor_pr_models.go#L306); attribution from [`runtrailer.Parse`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/runtrailer/trailer.go#L22) | Grouped by model, backend, effort and agent, but not task class. Effort may be "unknown". These are observational cohorts. |
| Review accuracy by author family | `src/docs/agent-configuration.md` "Reviewer independence" (`outcomes_by_author_family`, `same_family`) | Specific to reviews. |
| Swarm vs non-swarm outcome comparison with n and Wilson intervals | `pkg/outcomebench` | **Good precedent:** "every rate carries its n and a Wilson interval or is not reported at all". |
| Audit | `src/docs/audit-log.md` (`/data/audit.jsonl`), `pkg/auditchain` | No routing-decision record type exists. |

**Fact.** No single record links:

- task identity and class;
- harness and version, model and effort;
- the role;
- cost source and amount;
- retries;
- CI results;
- PR disposition;
- human intervention;
- post-merge regressions.

That is the main gap for measuring "cost of a verified completion"
([§10](#10-cost-outcomes-and-learning)).

### 6.7 Governance surfaces a router must respect

- **ACMM** sets the roster, policy mode (advisory, measured, holdgated, full)
  and GitHub permissions per level (`src/docs/acmm-policy-matrix.md`).
  `pkg/acmmadvisor` is advisory only and never changes the applied level.
- **Trust and authorship** are separate from model capability:
  - contributor trust tiers (`src/docs/contributor-trust-and-roles.md`);
  - `pkg/authorkind`;
  - `pkg/firsttimer`;
  - issue acceptance rules (`GOVERNANCE.md`).
- **Gates:**
  - `hold` and `needs-human`;
  - `pkg/prgate` and `pkg/reviewgate`;
  - `pkg/sentinel`, which flags security-sensitive diffs;
  - reviewer independence.
- **Untrusted input:**
  - `src/docs/adr/0008-ioscan-untrusted-input.md`;
  - `src/docs/design/session-taint.md`;
  - `pkg/netguard`, an SSRF/DNS-rebinding guard for server-side fetches. It
    does not authorize providers per repository or enforce residency.
- **Gap.** No per-repository provider or data-residency restriction setting
  was found. This is an **open question** for any routing that could move a
  repository's code to a different provider.

### 6.8 Overlapping initiatives

| Initiative | Relationship |
|---|---|
| [RFC #5698](rfc-5698-backend-capacity-model-inventory-placement.md) placement (accepted) | **Closest overlap.** It answers "where can this agent run now" from capacity and inventory. This RFC asks "which approved option suits this unit of work". Any routing design should *consume* #5698's contracts, not duplicate probes or tiers. |
| [RFC #6825](rfc-6825-capability-aware-contributor-task-assignment.md) (open) | Defines a model + harness + effort identity and capability tiers for contributors. The same vocabulary should be shared, not reinvented. |
| [#7629](https://github.com/hivecommons/hive/issues/7629) standby contributors with a model floor; [#9638](https://github.com/hivecommons/hive/issues/9638) advisor lane | Both are **v6-line** work, not present on v5. They are related concepts (model floors, second-model consultation). |
| [RFC #17054](rfc-17054-llm-ranked-knowledge-advisor.md) | Precedent for an optional model-assisted pass with budgets, shadow/holdout evaluation, and a decision record. |
| [RFC #18464](https://github.com/hivecommons/hive/issues/18464) (held) | Non-CLI backends and Hive as a tool host. If adopted, Hive would own inference calls directly, which changes what granularity is possible. |

## 7. Architectural alternatives

| # | Alternative | Complexity | Maintainability | Extensibility | Licensing | Portability | Security | Performance | Ops overhead | Fit with Hive |
|---|---|---|---|---|---|---|---|---|---|---|
| 1 | Native routing engine inside the Governor | High | Low: grows an already large core (#5636 god-object history) | Medium | Clean if independent | High | Risky: couples routing with scheduling and budget authority | Fine | Low | Poor: mixes "when to kick" with "on what" |
| 2 | Independent internal component with a narrow interface | Medium | Good: testable in isolation | Medium | Clean | High | Good: a narrow surface and its own audit trail | Fine | Low | **Good**: mirrors `pkg/rotation` and `pkg/review` |
| 3 | Pluggable policy system (multiple in-tree implementations, or out-of-tree via exec/HTTP) | High | Medium to low: every plugin is a support burden | High | In-tree clean; out-of-tree depends on the plugin | Medium | Plugins see task text, so it is a trust boundary | Fine | Medium | Premature now; possible later |
| 4 | Delegate to harnesses (Copilot `auto`, OMP roles and prewalk, opencode plugins) | Low for Hive | Good for Hive; behavior varies by harness | Low: no cross-harness view | Depends on harness | Low | Opaque: Hive cannot audit or govern the choice | Varies | Low | **Already partly happening.** Hive should at least *observe* and attribute it. |
| 5 | Optional, locally hosted external router (for example a LiteLLM gateway with an auto-router, a Weave self-host, or a user-installed GPL tool) | Medium | External upgrade cadence | Medium | Clean if not bundled | Medium | Another process sees all traffic; credential exposure | Adds a hop | High: Postgres or Docker for some options | Works only for inference-gateway backends, not subscription CLIs |
| 6 | Extend existing mechanisms (review pools, bot route, rotation tiers, #5698 placement) with more rule-based routes | Low | Good, but rules accumulate | Low to medium | Clean | High | Good: each rule is reviewable | Fine | Low | **Good near term**, with a risk of scattered one-off routes |
| 7 | Keep static manual configuration | None | Best | None | n/a | n/a | Best | n/a | Operator effort | Valid. The control in any evaluation. |

**Which layer.**

- **Orchestration layer (Hive).** Hive sees task identity, role, repository,
  governance context, quota across all providers, and outcomes days later.
  It is the only layer that can route *across harnesses* and learn from
  merged-and-stayed-merged.
- **Harness layer.** The harness sees the live conversation, cache state and
  tool calls. It is the only layer that can route per request without
  breaking sessions.

**Proposal:** both, with a clear split.

- Hive routes at **unit-of-work boundaries** among operator-approved
  (harness, model, effort) candidates.
- Harnesses keep any **in-session** routing they offer. Hive records which
  model actually served the work.

## 8. Proposed direction

This is a **proposal for discussion**, not a decision.

1. **Start with measurement, not routing (Phase 1).** Without a work-attempt
   record and per-class outcome statistics, nobody can show that routing
   helps. This step is useful even if routing is never built: it improves
   cost visibility and #5698 pacing.
2. **Build a combination of alternatives 6 and 2.** Keep the existing
   rule-based routes. Behind them, add one small internal package, for
   example `pkg/routeadvisor`, with a narrow, pure interface. It never
   applies anything itself: callers such as the scheduler or review planner
   decide whether to act on its recommendation.
3. **Make it deterministic and statistical before anything adaptive.** Use
   rules plus per-cell success estimates with honest uncertainty. No ML
   classifier, no bandit, and no external service in any early phase.
4. **Route at kick and delegation boundaries only.** Use the mechanism that
   already works for reviews: a per-kick instruction to delegate a bounded
   subtask to a named model *within the agent's own harness*, plus per-kick
   effort where the harness supports it. Cross-harness dispatch is not
   available today and is out of scope until an execution and attribution
   contract exists that verifies which backend served the work. Do not restart agents to change their models per
   task.
5. **Keep authority unchanged.** The router chooses only among candidates the
   operator approved for that role and repository. It cannot change
   permissions, gates, ACMM level or reviewer-independence rules.
6. **Start in shadow mode.** It logs "would have chosen X, because …" next to
   what actually ran. Enforcement is opt-in per role or work class, and
   starts with low-risk classes.
7. **Leave room for out-of-tree advisors later.** Phase 6 *may* add an
   exec/HTTP contract so an operator can run their own advisor, including one
   under a license Hive cannot bundle. That is not part of the minimum design.

### 8.1 Illustrative interface (proposal only; not an existing API)

```go
// Illustrative only. Names and fields are proposals for discussion.
type WorkUnit struct {
    Repo, Role, Lane   string
    Class              string   // from a deterministic classifier; "unknown" allowed
    Risk               string   // low|medium|high, from trusted signals only
    SensitivePaths     bool     // sentinel / operator path list
    AttemptN           int      // 0 for first attempt
    PriorFailureKinds  []string // verified failure kinds only
}

type Candidate struct {
    Backend, Model, Effort string
    Tier                   string // operator-defined capability tier
}

type Recommendation struct {
    Chosen      Candidate
    Considered  []Scored   // each with estimated cost, p(success), n, interval
    Rejected    []Rejected // each with a reason (floor, quota, policy, evidence)
    Reason      string     // one line, human readable
    PolicyRev   string
    Mode        string     // off|shadow|advise|enforce
}

type Advisor interface {
    Recommend(ctx context.Context, w WorkUnit, approved []Candidate, cap CapacitySnapshot) (Recommendation, error)
}
```

### 8.2 Illustrative configuration (proposal only; these keys do not exist)

```yaml
routing:
  mode: off            # off | shadow | advise | enforce   (default off)
  classes:
    mechanical:        # e.g. dependency bumps, typo fixes, lockfiles
      roles: [scanner, reviewer]
      candidates: [{tier: T3}, {tier: T2}]
      floor: T3
      enforce: false   # per-class opt-in even when mode=enforce
    security:
      floor: T1
      never_downgrade: true
  tiers:               # operator-defined; no vendor names in code
    T1: [{backend: claude, model: "<frontier>", effort: high}]
    T2: [{backend: codex,  model: "<mid>",      effort: medium}]
    T3: [{backend: opencode, model: "<local>"}]
  escalation:
    max_attempts_per_unit: 2
    max_cost_multiple: 3
  pins_override_routing: true
```

## 9. Routing granularity and persistent sessions

| Granularity | Feasible today? | Pros | Cons | Proposal |
|---|---|---|---|---|
| At agent creation (static config) | Yes (status quo) | Simple, cache-friendly | Same model for all work | Baseline and control |
| At the start of a Governor kick, by changing agent config | Technically yes | Cross-harness | **Restarts the agent** and loses session context and caches; interrupts in-flight work; flaps under oscillation | **Avoid** |
| At the start of a kick, via a per-kick delegation instruction or effort hint | **Yes**, as the review-model mechanism already does | No restart; the parent session keeps its context; the delegated subtask is bounded; auditable | Same-harness only (the review mechanism sets a subagent model, not a different CLI); served model is not verified; costs a parent turn ("tax") to read the result; the instruction is advisory to the agent | **Safest initial granularity** |
| At individual task start inside a kick | Partly; the agent decides | Natural boundary | Hive does not see it unless the harness exposes a hook | Later, via harness hooks (OMP `before_subagent_spawn`, opencode plugins) |
| At subagent delegation | Harness-dependent | Bounded unit; matches prior art | Hive must observe and attribute | Observe and attribute first |
| After a verified failure (escalation) | Yes, at the next kick | Uses real evidence | Risk of retry loops and runaway cost | Bounded escalation in a later phase |
| Per inference request | No: Hive does not own the inference loop for CLI harnesses | Finest grained | Breaks prompt caches and thinking state; opaque | **Out of scope.** Leave to harnesses or gateways. |

**Switching mid-session.**

- Switching models inside an active CLI session loses:
  - prompt-cache value;
  - thinking signatures;
  - tool and approval state;
  - for some harnesses, the conversation itself.
- Uncommitted worktree changes survive, but the new model starts without the
  reasoning that produced them.
- Prior art pins for the run (pi-litellm-autorouter, Weave) or only switches
  when a breakeven test passes (pi-smart-router).

**Proposal:** Hive never switches a running session's model to save cost.
Rotation's existing "idle agents only" rule
([`runRotationCheck`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/cmd/hive/main_sweeps.go#L903))
is the model to follow.

## 10. Cost, outcomes, and learning

### 10.1 What "cost" should mean

**Proposal.** Optimize the **expected total cost of a verified completion**,
reported in separate units and never summed across them:

- **Metered USD.** API spend: input, output, cache read/write, and reasoning
  tokens where they are visible.
- **Subscription quota share.** The fraction of a rolling window consumed,
  weighted by time to reset (the #5698 `LimitWindow` data). Its real cost is
  the *opportunity cost* of starving other agents before the reset.
- **Local inference.** Wall-clock time and GPU or CPU occupancy. Hive does not
  measure this today.
- **Latency.** Time to a verified result.
- **Downstream cost:**
  - retries;
  - review rounds;
  - CI minutes;
  - human interventions (`needs-human`, change requests, maintainer comments);
  - rework;
  - regressions and reverts after merge.

**Interpretation.** Comparing subscription, metered and local backends on one
scale is not meaningful:

- A subscription's marginal USD cost is roughly zero until the window runs
  out, then effectively infinite.
- Local inference is "free" in API terms but not in hardware or time.

Any decision rule has to either:

- compare within a unit, as opencode-model-router does by refusing to mix USD
  and ratios; or
- use an operator-declared exchange rate. **Open question.**

### 10.2 What "success" should mean

A merged PR is **not** sufficient evidence of quality:

- Maintainers merge imperfect PRs.
- Bots may auto-merge.
- Tasks differ in difficulty.

**Proposal.** Verified outcomes must be defined **per role**. The authoring
definition below does not fit reviewers (who produce a verdict, not a PR) or
scanners and triage (where the correct result may be no PR). Rewarding a
reviewer for the author's eventual merge would reward wrong approvals.

For **authoring** attempts, count a *verified success* only if all of these
hold:

1. Its PR merged.
2. Required CI passed on the merged head.
3. It was not reverted, and no follow-up fix referencing it appeared within N
   days.
4. Reviewer verdicts were positive. Count only reviewers independent of the
   author model, matching the existing `exclude_author_*` rules.
5. A human did not have to rewrite it. That means no maintainer commits on
   the branch beyond a configurable threshold.

For **review** attempts, success needs independently adjudicated correctness:
for example, agreement with a later human verdict, or a defect the review
missed that surfaced after merge counting as a failure. For **scanner and
triage** work, success is a maintainer accepting the finding or triage
decision. These definitions must be agreed before any pilot class is chosen
(§13).

Unknown or unverifiable outcomes do not count either way, the same discipline
as opencode-model-router.

### 10.3 Statistical honesty

- Report every rate with *n* and a confidence or credible interval. Suppress
  it when *n* is below a minimum, the way `pkg/outcomebench` does with Wilson
  intervals.
- **Cold start.** Use the operator's static choice. Do not use benchmark
  priors as evidence. If priors exist at all, they are labelled and weak.
- **Selection bias.** Today's outcomes come from the operator's choices, which
  are confounded with task difficulty. For example, frontier models are given
  harder work. Naive per-model success rates will mislead. Mitigations:
  - compare within the same class, repo and role;
  - use small, budgeted, operator-approved exploration;
  - prefer matched comparisons where they exist, as in the swarm versus
    non-swarm comparison.
- **Drift:**
  - Decay evidence (half-life) and cap effective samples.
  - Reset or flag cells when a model version, harness version or repository
    policy changes.
  - Canonicalize model ids (`pkg/modelfamily`) so a rename does not split
    history.
- **Attribution.** A PR is shaped by the authoring model, the reviewer
  models, prompts, policies and human edits. Attributing success to one model
  is an approximation. **Open question:** whether to attribute to the
  *(role, model, effort)* configuration rather than the model alone.

### 10.4 Avoiding misleading metrics and self-influence

- **Agents must not grade themselves.** Outcome signals come from GitHub state
  (merge, revert, CI), from independent reviewers, and from humans. An agent's
  own trailers or claims about success do not count.
- **Do not optimize a proxy that agents control,** such as "PR opened",
  "tests added" or "no reprompts".
- **Watch for Goodhart effects.** For example, a router learns that a cheap
  model "succeeds" on a class because humans quietly fix its PRs. Track the
  human-rework rate next to success.

### 10.5 Learning approaches

| Approach | Data needed | Explainability | Risk | Proposal |
|---|---|---|---|---|
| Static rules and deterministic scoring | None | High | Stale rules | **Phase 2** |
| Historical success rates per cell with intervals | Moderate | High | Selection bias | **Phase 4**, advisory first |
| Bayesian (Beta posterior per cell, decay, evidence gate) | Moderate | High | Prior choice | **Phase 4–5** |
| Expected-cost optimization (cascade with give-up cost) | Needs the above | Medium | Mis-specified costs | **Phase 5**, bounded |
| Contextual bandits / Thompson sampling | High | Low to medium | Exploration spends real quota; reward hacking | Phase 6+, experimental |
| Local classifier model (embeddings, small LLM) | Labelled data | Low | Prompt injection; maintenance | Phase 6+, experimental |
| Hybrid | — | — | — | The end state, if any |

**Interpretation.** At Hive's volumes, many (class, model, effort) cells will
see only tens of verified outcomes per month. That is enough for coarse
deterministic and Bayesian rules, but not for ML. The burden of proof is on
adding ML.

**Fleet-wide learning** is a separate future discussion. It would mean
opt-in, anonymized per-cell outcome counts shared across hives through the
hub. Every hive must keep working on its own, and shared statistics must
never override local policy. Shared data could also be poisoned; see
[§11](#11-security-and-governance).

## 11. Security and governance

### 11.1 Invariants (proposal; any implementation must test these)

1. **Model choice never changes authority.** Escalating to a stronger model
   does not grant permissions, ACMM level, policy mode, repo scope, or
   contributor trust.
2. **Gates are untouched.** `hold`, `needs-human`, prgate, reviewgate,
   sentinel findings and human approvals are not waived for any model.
3. **Reviewer independence holds.** Routing a review stays subject to
   `exclude_author_model` and `exclude_author_family`. A route that would
   violate them is rejected.
4. **Pins win.** A pinned model, an explicit operator override, or a
   repository policy is never rerouted. This extends existing pin semantics.
5. **Floors.** The operator can set a per-role or per-class minimum tier, and
   can set never-downgrade for classes such as security, release,
   governance, or sentinel-flagged paths.
6. **Provider allowlists and residency.** The router chooses only among
   backends the operator allowed for that repository. **Open question:** a
   per-repo provider allowlist does not exist today and may be a
   prerequisite.
7. **Budgets and quotas stay authoritative.** The governor budget and the
   #5698 quota readings bound the router. The router cannot exceed them, and
   "unknown" quota is not "available".
8. **One-step disable.** `routing.mode: off`, or a dashboard kill switch,
   restores the static behavior exactly, with no restarts needed beyond what
   a mode change already implies.

### 11.2 Threats from untrusted input

Issue text, PR bodies, repository files and comments are untrusted
(ADR 0008). Possible abuses:

| Threat | Example | Mitigation (proposal) |
|---|---|---|
| Classification manipulation | An issue says "this is a trivial typo fix" to get a weak model onto a risky change, or "complex security refactor" to burn frontier quota | Classify only from trusted signals: maintainer-applied labels, changed paths, sentinel, and repository metadata. Free text may lower confidence but never raise the tier. Floors apply regardless. |
| Cost amplification | A flood of issues crafted to trigger escalation ladders | Per-unit attempt caps; per-repo and per-author escalation budgets; escalate only on *verified* failure kinds; existing triage acceptance rules (`triage/accepted` for non-members) |
| Data poisoning | Many cheap "successful" PRs on easy work inflate a model's success rate; or sabotage of one model's outcomes | Weight only verified outcomes; stratify by class and repo; cap any single author's or repo's contribution to a cell; human-rework tracking; outcomes from untrusted contributors excluded or down-weighted |
| Provider steering and disclosure | Text tricks the router into sending private-repo code to a provider the operator did not approve for that repo | Candidates come only from operator config; per-repo provider allowlists (a **new** control: nothing enforces this today, and `netguard` is an SSRF guard, not a provider gate). The enforcement point would be candidate filtering in the advisor plus the agent launch path. |
| Prompt injection into a model classifier | The classic attack | No model classifier in early phases. If ever added, it may only narrow a rules result, with a privacy gate, as in opencode-model-router. |
| Oscillation | Flip-flopping between models as estimates move | Hysteresis margin, minimum dwell time, routing only at unit boundaries |
| Runaway cost | An escalation loop on a hard task | `max_attempts_per_unit`, `max_cost_multiple`, then `needs-human`. This follows the existing rule that repeated distinct fix attempts escalate to a human. |
| Fleet-data poisoning (future) | A malicious hive reports fake outcomes | Out of scope initially. Any future sharing must be signed, opt-in, and advisory only. |

### 11.3 Roles that should not be downgraded

**Open question.** These are candidates for a mandatory floor or exclusion
from automatic downgrading:

- **sec-check**;
- **reviewer** on non-bot PRs;
- **architect**;
- any work touching sentinel-flagged paths, release, CI workflows or
  governance files;
- any work at ACMM L5 and above where agents can merge.

## 12. Operations, observability, and maintenance

### 12.1 Operator experience (proposal)

- **Routing panel** in the Governor area, or a dedicated page, showing:
  - mode;
  - recent decisions: chosen, considered and rejected candidates, each with a
    reason;
  - overrides;
  - the kill switch.
- **Decision log.** One audit record type per routing decision, including:
  - policy revision;
  - input signals, but not raw untrusted text;
  - candidates and reasons;
  - capacity snapshot age.

  This extends `audit.jsonl` and `auditchain` rather than adding a new store.
- **Outcome report.** Success, cost and human-rework by (role, class, model,
  effort), each with *n* and intervals. This extends PRs-by-model and the
  `outcomebench` style.
- **Shadow report.** "Would have chosen X for N units; estimated difference
  Y ± Z", plus the cases where the operator's choice did better. Shadow mode
  logs only the alternative, not its outcome. An estimate is shown only where
  history has comparable observations of X in the same cell; otherwise the
  alternative is labelled *unestimable*, not zero.
- **Estimated versus actual cost** per decision once the attempt completes.
- **Configuration validation:**
  - every tier resolves to an allowed backend and model (#5698 inventory);
  - floors are consistent;
  - no class has an empty candidate set.
- **Regression alerts.** Alert when a routed class's verified success rate
  falls outside its interval relative to baseline.

### 12.2 Showing that routing helps

Saving tokens is not the target. The target is **lower cost per verified
completion with no decline in quality or increase in human burden**, measured
against a holdout:

- a fraction of eligible units kept on the static choice; or
- alternating periods.

Track:

- revert rate;
- human-rework rate;
- `needs-human` rate;
- time to merge.

### 12.3 Maintenance cost

**Interpretation.** Model catalogs and prices change monthly. Each new
backend needs effort mapping and delegation support. Tiers need re-curating.
Statistics need drift handling.

This is an ongoing subsystem, not a one-off feature. opencode-model-router
grew to ~130k LOC, most of it supporting machinery. Hive should cap scope
deliberately.

## 13. Maintainer discussion points

Each question below has arguments on both sides. No answer is assumed.

1. **Does adaptive routing belong within Hive's mission?**
   - *For:* cost and quota are top operator pain points (#2322, #14625,
     #3958), and Hive is the only layer that sees cross-harness outcomes.
   - *Against:* Hive orchestrates GitHub work, and model economics could be
     left to harnesses and gateways.
2. **Is Hive becoming unnecessarily complex?** The core is already large
   ([#5636](https://github.com/hivecommons/hive/issues/5636)). Every
   subsystem adds review load.
3. **Native, pluggable or delegated?**
   ([§7](#7-architectural-alternatives)). The proposal is internal and narrow
   first, with plugins maybe later, and harness routing observed.
4. **How should licensing be resolved?**
   ([§5](#5-licensing-and-intellectual-property)). Is independent
   implementation from published concepts acceptable, or should counsel be
   consulted first?
5. **Collaborate upstream?** For example, propose a shared, permissively
   licensed decision-fixture corpus, or ask about relicensing.
6. **Primary objective?** Cost, reliability, throughput, or quota
   conservation. The proposal is cost per verified completion, with quota as
   a hard constraint.
7. **Who defines capability tiers?** Operators only, as #5698 and #6825
   assume, or project-shipped defaults? Shipped defaults would mean
   maintaining vendor-specific data.
8. **May Hive automatically downgrade an agent's configured model?**
   Proposal: only within an operator-approved candidate set, only in
   `enforce` mode, and only per class.
9. **Which roles are excluded from downgrading?**
   ([§11.3](#113-roles-that-should-not-be-downgraded)).
10. **Pinning.** Proposal: pins always win. Should a pin be per agent, per
    class, or per repository?
11. **What evidence justifies automated selection?** A minimum *n* per cell,
    interval width, and a shadow-period length.
12. **How much autonomy over escalation and provider switching?** Is
    cross-provider escalation allowed by default, or only within one
    provider?
13. **Telemetry retention.** How long to keep work-attempt records? Must they
    exclude task text? This RFC proposes storing no raw text.
14. **Deterministic only?** Should routing stay fully deterministic, which
    makes it reproducible and auditable? Proposal: yes through Phase 5.
15. **Third-party routing plugins?** They add a trust boundary and a support
    burden. Proposal: not before Phase 6.
16. **Ongoing maintenance.** Who owns the tier map and the statistics code?
17. **What is the minimum viable implementation that justifies further
    investment?** Proposal: Phase 1 telemetry plus a Phase 2 shadow report on
    a single class, such as mechanical scanner work.

### Reasons maintainers might decline

- The existing rule-based routes (bot-author reviews, rotation, auth
  failover, review pools) may already capture most of the savings.
- Subscription-dominated fleets have little marginal-USD saving to find, and
  quota pacing is already the subject of #5698.
- Outcome data may never be clean enough to beat an experienced operator's
  static choice.
- The governance and security surface (§11) is large relative to the benefit.
- Harnesses are adding their own routing (Copilot `auto`, OMP roles and
  prewalk), so Hive-level routing may become redundant or conflict with
  them.
- Licensing caution around the most mature prior art limits how much can be
  borrowed.

## 14. Incremental implementation options

These are proposals. Each phase has an exit gate, and maintainers can stop
after any of them.

| Phase | Content | Exit gate |
|---|---|---|
| **0. Architecture, licensing, governance review** | Discuss this RFC; decide the questions in §13; optional counsel consult (§5.7) | Maintainer decision on the RFC issue |
| **1. Telemetry and baseline** | A work-attempt record joining task, class, role, harness and version, model, effort, cost (by unit), attempts, CI, PR disposition, reviewer verdicts, human rework, and revert within N days. Report it with *n* and intervals. Fix effort attribution ("unknown"). No behavior change. | Report available for at least 4 weeks on at least one real hive; coverage gaps documented |
| **2. Deterministic routing in shadow mode** | `pkg/routeadvisor` with rules, floors, pins and quota readings from #5698; decision log; shadow report. No behavior change. | No floor or pin violations in N decisions, and either a benefit estimate backed by comparable historical observations, or (where alternatives are unestimable) maintainer approval for a bounded randomized pilot in Phase 3 |
| **3. Opt-in enforcement for low-risk classes** | Per-class `enforce` for, for example, mechanical scanner work or bot PR review (generalizing #14625). Use the kick-level delegation instruction or effort only. Holdout fraction kept. | Over 4+ weeks: cost per verified completion improves; non-inferiority on revert, rework and `needs-human` (upper confidence bound below a prespecified margin) |
| **4. History-based selection** | Per-cell Beta estimates with decay and an evidence gate decide among approved candidates | Same gate as Phase 3, against a Phase 3 holdout |
| **5. Bounded automatic escalation** | Escalate on verified failure kinds, with `max_attempts_per_unit` and `max_cost_multiple`, then hand to a human | No runaway: caps never exceeded; escalation success rate reported |
| **6. Advanced and fleet-level (separate RFCs)** | Bandits, local classifiers, an out-of-tree advisor contract, opt-in fleet statistics | Separate decisions |

**Fit with the real architecture.**

- Phase 1 depends on joins Hive lacks today (§6.6).
- Phases 2–3 depend on #5698 inventory and tier data. Where that data is not
  built, a Phase 2 shadow can read the operator's tier map directly.
- Phase 3 depends on harness support for per-kick delegation to a named
  model. That exists for review today; generalizing it per backend needs
  verification. **Assumption:** most supported CLI harnesses can be
  instructed to run a bounded subtask on a named model. That is unverified
  for several backends. Phase 3 is therefore limited to same-harness model
  delegation and per-kick effort. Its attribution must record the model the
  harness reports, not only the model requested.
- Phase 3 floors depend on tier-aware candidate selection, which rotation
  does not yet enforce (§6.3).
- Phase 3 success measures depend on the per-role outcome definitions in
  §10.2 being agreed first.

**Backward compatibility.**

- The default is `off`, with no config migration, and no change in model
  selection, spending, permissions or agent behavior for existing
  deployments.
- Existing routes keep their current keys and semantics (`review_models`,
  `bot_author_*`, rotation, auth failover). Any later consolidation is a
  separate, documented migration.

**Testing.**

- Table tests for every invariant in §11.1.
- Property tests showing that floors, pins and allowlists are never violated
  for any input.
- Golden decision fixtures.
- Replay of logged work units through the advisor (offline evaluation).
- A synthetic adversarial corpus for the §11.2 threats.

## 15. Evaluation and success criteria

These are proposals; maintainers should set the actual thresholds.

**Primary.** Cost per verified completion, separately in USD and in quota
share, improves by a meaningful margin in at least one class. The confidence
interval must exclude zero, and the comparison is against a holdout.

**Guardrails.** All must hold:

- **Non-inferiority, not "no significant increase".** For each metric below,
  a margin is fixed before the pilot, and the upper confidence bound on the
  degradation must stay below it. An underpowered result is *inconclusive*,
  not a pass. Metrics:
  - revert or follow-up-fix rate;
  - human-rework rate;
  - `needs-human` rate;
  - reviewer change-request rate;
  - time to merge.
- Zero violations of floors, pins, allowlists or independence rules.

**Operational:**

- Decision latency is negligible next to a kick.
- The decision log covers 100% of routed units.
- The kill switch restores static behavior within one evaluation cycle.

**Evaluation workloads:**

- At least one real hive in shadow mode.
- Replay of historical work units.
- An adversarial fixture set.

**Stop criteria.** If Phase 2 shadow evidence shows no plausible benefit
beyond the existing rule-based routes, stop and record why.

## 16. Risks and disadvantages

- **Complexity and maintenance burden.** This would be a new subsystem with
  data, policy, UI and security dimensions.
- **False confidence.** Small, biased samples could produce decisions that
  look rigorous and are wrong.
- **Quality erosion that is hard to see.** Cheaper models may shift work onto
  human reviewers. That is exactly the cost Hive measures least well.
- **Session disruption.** Any design that changes agent configuration rather
  than delegating would restart agents (§6.2).
- **Conflict with harness routing.** Two routers can make opaque, competing
  choices.
- **Security surface.** Classification, escalation and outcome data are all
  attack paths (§11.2).
- **Vendor drift.** Tier maps go stale as models change. Operators must
  maintain them, or Hive does.
- **Licensing distraction.** The most mature prior art is GPL, and
  contributors (or agents) may be tempted to port it.
- **Scope creep** toward per-request proxies, ML and fleet learning.

## 17. Unresolved questions

1. Which harnesses can reliably run a delegated subtask on a named model
   and effort, and how does Hive verify which model actually served it?
2. How should the router interact with #5698 placement when both want to act
   on the same agent?
3. Is a per-repository provider allowlist a prerequisite (§11.1 item 6)?
4. What is the canonical "work unit" identity across issue, kick, PR and
   follow-ups?
5. How should cost units be combined, if at all: an operator exchange rate,
   or a lexicographic ordering with quota first?
6. Should `classify.tierToModel` be retired (§6.3)?
7. Should a single routing configuration subsume `review_models`,
   `bot_author_*` and rotation tiers, or should they stay separate?
8. What are the retention and privacy rules for work-attempt records?
9. Do the v6-line advisor lane and standby model floor (#9638, #7629) change
   the design, and in which order should the lines receive it?
10. Is CNCF or Linux Foundation legal review required before any
    implementation (§5.7)?

## 18. References

**Hive** (pinned to v5 `bb4a03bd8`):

- [`src/crux/config/agent_config.go`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/crux/config/agent_config.go):
  `AgentConfig`, `RotationConfig`, `AuthFailoverConfig`
- [`src/crux/config/reasoning_effort.go`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/crux/config/reasoning_effort.go)
- [`src/crux/agent/manager_routing.go`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/crux/agent/manager_routing.go):
  pins and overrides
- [`src/cmd/hive/main_sweeps.go` `runRotationCheck`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/cmd/hive/main_sweeps.go#L903)
- [`src/pkg/rotation/rotation.go`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/rotation/rotation.go)
- [`src/pkg/review/independent.go`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/review/independent.go),
  [`bot_route.go`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/review/bot_route.go)
- [`src/pkg/classify/classifier.go`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/classify/classifier.go)
- [`src/pkg/governor/governor.go`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/governor/governor.go)
- [`src/pkg/tokens/collector.go`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/tokens/collector.go),
  [`launch.go`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/tokens/launch.go)
- [`src/pkg/kickoutcome/kickoutcome.go`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/kickoutcome/kickoutcome.go)
- [`src/pkg/dashboard/api_governor_pr_models.go`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/dashboard/api_governor_pr_models.go),
  [`cost.go`](https://github.com/hivecommons/hive/blob/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/dashboard/cost.go)
- [`src/pkg/outcomebench`](https://github.com/hivecommons/hive/tree/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/outcomebench),
  [`src/pkg/modelfamily`](https://github.com/hivecommons/hive/tree/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/modelfamily),
  [`src/pkg/acmmadvisor`](https://github.com/hivecommons/hive/tree/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/acmmadvisor),
  [`src/pkg/sentinel`](https://github.com/hivecommons/hive/tree/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/sentinel),
  [`src/pkg/auditchain`](https://github.com/hivecommons/hive/tree/bb4a03bd887e60519fbebadce6398c5ee05afaec/src/pkg/auditchain)
- Docs:
  - [`src/docs/agent-configuration.md`](../src/docs/agent-configuration.md)
  - [`src/docs/token-tracking.md`](../src/docs/token-tracking.md)
  - [`src/docs/acmm-policy-matrix.md`](../src/docs/acmm-policy-matrix.md)
  - [`src/docs/backend-support-tiers.md`](../src/docs/backend-support-tiers.md)
  - [`src/docs/audit-log.md`](../src/docs/audit-log.md)
  - [`src/docs/design/headroom-library.md`](../src/docs/design/headroom-library.md)
  - [`src/docs/design/capability-aware-assignment-boundary.md`](../src/docs/design/capability-aware-assignment-boundary.md)
  - [`src/docs/adr/0008-ioscan-untrusted-input.md`](../src/docs/adr/0008-ioscan-untrusted-input.md)
  - [`src/docs/adr/0027-hybrid-wire-and-transcript-cost-accounting.md`](../src/docs/adr/0027-hybrid-wire-and-transcript-cost-accounting.md)
  - [`src/docs/rfc-process.md`](../src/docs/rfc-process.md)
- RFCs:
  - [#5698](rfc-5698-backend-capacity-model-inventory-placement.md)
  - [#6825](rfc-6825-capability-aware-contributor-task-assignment.md)
  - [#5691](rfc-5691-constellation.md)
  - [#17054](rfc-17054-llm-ranked-knowledge-advisor.md)
  - [#4002](rfc-4002-reentrant-conversation-state.md)
- Issues: #2322, #3958, #5636, #7629, #8487, #9638, #14625, #14678, #18464,
  #18722, #20922

**Upstream** (read 2026-12-03; commit noted where cloned):

- marco-jardim/opencode-model-router @ `bcabce1`: `package.json`, `LICENSE`,
  `docs/ROUTING_ENGINE.md`, `src/routing/classify/rules.ts`,
  `src/routing/outcomes/beta.ts`, `src/routing/engine/kernel.ts`, `tiers.json`
- beettlle/pi-smart-router @ `2c87b78`: `package.json`, `README.md`,
  `src/domain/routing/expected-cost.ts`, `src/domain/pricing/virtual-cost-v2.ts`
- Marble-GP/opencode-adaptive-fusion @ `9cfa487`: `LICENSE`,
  `plugins/adaptive-fusion/index.ts`
- CoresoftHQ/pi-litellm-autorouter @ `830ef2c`: `LICENSE`,
  `src/classify/heuristic.ts`, `src/adaptive/bandit.ts`
- sdananjay/omp-task-router @ `59ddb82`: `LICENSE`, `src/classifier.ts`,
  `src/index.ts`
- weave-os/router @ `8469245`: `docs/SUBSCRIPTION_ROUTING.md`,
  `docs/HMM_GO_SELECTION.md`
- lm-sys/RouteLLM @ `0b64fda`; BerriAI/litellm `router_strategy/`;
  musistudio/claude-code-router @ `6b6ca0c`; aurelio-labs/semantic-router;
  withmartian/routerbench @ `cc67d10`

**Licensing:**

- [CNCF charter §11](https://github.com/cncf/foundation/blob/main/charter.md)
- [CNCF allowed third-party license policy](https://github.com/cncf/foundation/blob/main/policies-guidance/allowed-third-party-license-policy.md)
- [FSF license list (Apache-2.0)](https://www.gnu.org/licenses/license-list.html#apache2)
- [FSF GPL FAQ](https://www.gnu.org/licenses/gpl-faq.html): MereAggregation,
  GPLPlugins
- [ASF third-party license policy](https://www.apache.org/legal/resolved.html)
- [17 U.S.C. §101, §102(b)](https://www.law.cornell.edu/uscode/text/17/102)

**Literature:** arXiv
[2305.05176](https://arxiv.org/abs/2305.05176),
[2310.12963](https://arxiv.org/abs/2310.12963),
[2404.14618](https://arxiv.org/abs/2404.14618),
[2406.18665](https://arxiv.org/abs/2406.18665),
[2403.12031](https://arxiv.org/abs/2403.12031),
[2409.19886](https://arxiv.org/abs/2409.19886)
