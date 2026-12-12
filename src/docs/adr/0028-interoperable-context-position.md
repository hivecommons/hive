# ADR-0028: Position on interoperable context

## Status

Proposed — a documentation and vocabulary decision only. No behavior changes.

## Context

On 2026-12-07, Notion announced an **Interoperable Context** working group with
OpenAI, Microsoft and NVIDIA ([interoperable-context.org](https://interoperable-context.org/letter)).
The letter's problem statement: AI tools churn, so a person "needs to be able
to choose new tools without losing the context we've built." Signatories commit
to adopting and extending existing standards where they exist, and to
co-developing new ones where none do.

The letter introduces **no new specification**. It endorses four existing
efforts — MCP, AGENTS.md, Agent Skills and Agent Plugins — and draws an
explicit boundary: "Not all data needs to be interoperable." Conversation
histories, memories, personalization and internal platform state may stay
private. The scope it does claim is shared, durable context: knowledge bases
multiple agents can use, reusable skills/instructions/plugins, and artifacts
one agent creates and another consumes.

Hive operators will increasingly be asked "is your hive interoperable?" The
question deserves a written answer that says what Hive already does, what it
deliberately does not do, and what would have to change for the answer to
change. This record is that answer, in the same register as
[the Symphony alignment review](../../../docs/design/symphony-spec-alignment.md):
map, don't chase, and never claim conformance that has not been earned.

## Decision

**Hive adopts the term "interoperable context" and the letter's public/private
boundary as vocabulary for describing its existing design. Hive does not join
the working group and ships no new format in response to the letter.**

Three concrete positions:

1. **The letter's boundary already holds in the knowledge layer.**
   [`LayerType`](../../pkg/knowledge/types.go) is personal/project/org/community
   with a `Precedence()` order and a per-layer `Shared` flag and `URL`. Personal
   is the "memories and personalization stay private" bucket. A shared
   project/org/community layer that carries a `URL` is a portable,
   cross-hive context surface today — the letter's "shared knowledge base
   usable by multiple agents" is shipped, not planned.

2. **The `cli-memory` draft gate is Hive's precondition for any inbound
   context.** Interoperable context means ingesting other agents' output.
   [`IsAutoMemoryDraft`](../../pkg/knowledge/auto_memory.go) already hard-excludes
   unreviewed agent-written facts from the kick primer, the advisor and
   agent-identified reads until an operator approves them. Any future import of
   a foreign context bundle must pass the same gate; Hive does not accept
   machine-authored context as trusted input because its author is another
   agent.

3. **The missing artifact is a portable context and spec bundle — build it
   only when a real schema lands.** Knowledge today exports only as a
   full-graph dump ([`GraphStore.ExportJSON`](../../pkg/knowledge/graphstore.go)).
   There is no per-layer or per-fact bundle in an open format, no import of a
   foreign bundle, and no portable spec artifact from Inception (spek)
   sessions. These are real gaps against the letter's direction, but writing a
   format ahead of any normative external schema would invent a standard nobody
   else implements — the same mistake the Symphony review declined to make.

**Re-evaluation trigger:** normative output from the working group — a
published schema, a repository, or a second wave of signatories with
implementation commitments. Until then this ADR records the position and no
work is scheduled against it.

## What Hive already implements, for the record

- **AGENTS.md** — parsed in [`src/crux/agentsmd`](https://github.com/hivecommons/crux/blob/main/agentsmd/agentsmd.go)
  with two extensions the bare convention lacks: YAML front-matter with a
  `skills:` list, and `## Skill: <name>` inline sections plus
  `skills/<name>.md` files, with nested closest-wins resolution, a byte-capped
  injection and operator-visible truncation status
  ([`InjectionStatus`](https://github.com/hivecommons/crux/blob/main/agentsmd/status.go)).
- **Agent Skills / Agent Plugins analogue** — the skill registry
  ([`src/crux/skillreg`](https://github.com/hivecommons/crux/blob/main/skillreg/skillreg.go)) is a named,
  versioned, shareable skill registry with an explicit bring-your-own-agent
  contract (ADR-0012).
- **MCP, both directions** — Hive consumes Context7 documentation through an
  MCP docs server ([`context7.go`](../../pkg/knowledge/context7.go)) and
  exposes its own admin MCP server (`src/cmd/hive/hive-admin-mcp`).

## Non-goals

- No membership in the working group; no membership commitment is made on the
  project's behalf.
- No conformance badge or certification claim of any kind.
- No change to session formats, export surfaces or knowledge behavior. This
  ADR changes documentation only.
