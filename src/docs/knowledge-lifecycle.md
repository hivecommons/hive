# Knowledge lifecycle states

Every knowledge fact has a lifecycle `state` that decides whether it may reach
agents:

| State | Meaning | Reaches agents by default |
|---|---|---|
| `approved` | Current, curated knowledge | yes |
| `draft` | Proposed, not yet reviewed | no |
| `deprecated` | No longer valid | no |
| `superseded` | Replaced by another fact (`superseded_by`) | no |

## On-disk format

Vault and git-source facts carry the state in their YAML frontmatter:

```markdown
---
title: Old deploy flow
state: superseded
superseded_by: new-deploy-flow
---
```

The replacement fact records the reverse link as `supersedes: <slug>`.

Facts written before lifecycle states existed have no `state:` key and load as
`approved`, so existing vaults keep working unchanged. A fact with a
`superseded_by:` link, or a legacy `status: deprecated` / `status: superseded`
(for example a connector tombstone), loads as `superseded` / `deprecated`.
Remote wiki layers only carry a `status`, which is mapped the same way.

## Filtering

- **Kick primers** include approved facts only. Set
  `knowledge.PrimerConfig.IncludeStates` (`include_states`) to admit other
  states. An agent whose `knowledge.agent_scopes` entry lists `draft` is also
  primed with the drafts it (or the hive owner) authored, marked `(draft)`;
  see [Per-agent scopes](knowledge-toc.md#per-agent-scopes).
- **`GET /api/knowledge/search`** returns approved facts only unless the
  operator passes `include_states`, e.g. `include_states=deprecated,superseded`
  or `include_states=all`.
- **Public knowledge MCP** (`/mcp/knowledge`) only ever publishes approved
  facts.
- **`GET /api/knowledge/toc`** and **`GET /api/knowledge/entry/{id}`** apply
  the same default and `include_states` opt-in; see
  [Scoped knowledge table of contents](knowledge-toc.md).
- `GET /api/knowledge` (the dashboard inventory) applies the same default and
  `include_states` opt-in, and vault facts report their `state`. An owner can
  list exactly one set of states with `state`, e.g.
  `state=draft&tag=retro,review-feedback` lists retro lessons derived from
  human review that await approval (`hivectl knowledge list --state draft
  --tag review-feedback`). Asking for any state other than `approved` without
  the owner role is refused with 403. The dashboard Knowledge section shows
  the owner "N lessons awaiting approval" when such drafts exist.

## Changing a fact's state

`PUT /api/knowledge/{layer}/{slug}` accepts two lifecycle fields. When
`{layer}` names a local channel (vault), they rewrite the fact's frontmatter:

- `{"state": "deprecated"}` (or `draft` / `approved`) sets the state.
- `{"superseded_by": "new-slug"}` marks the fact `superseded`, records
  `superseded_by: new-slug` on it and `supersedes: <slug>` on the replacement.
  Both facts must be in the same channel.

On a remote wiki layer `state` is forwarded as the page `status`; supersession
links are only supported in local channels.

### Changing state over the API

Operators change an entry's state by id with an audited, owner-only call. The
channel does not need to be named:

```http
PUT /api/knowledge/entry/old-deploy-flow/state
{"state": "superseded", "superseded_by": "new-deploy-flow", "reason": "deploy flow rewritten"}
```

```bash
hivectl knowledge state old-deploy-flow deprecated --reason "deploy flow removed"
```

- `state` must be `draft`, `approved`, `deprecated` or `superseded`.
  `superseded` requires `superseded_by`, and `superseded_by` is only accepted
  with `superseded`. The replacement must be in the same local channel as the
  entry. Invalid input returns 400.
- An entry in a local channel (vault) has its frontmatter rewritten. The
  reserved automation channel (`bead-synth-wiki`) is not rewritten, except for
  a drained CLI-memory entry (`source: cli-memory`); see
  [Auto-memory drafts](#auto-memory-drafts).
- An entry held by a layer the API cannot rewrite (the bead synthesizer's
  `bead-synth-wiki` channel, a git source, a remote wiki layer) can still be
  retired: `deprecated` records the decision in the
  [retirement store](#retiring-entries-in-non-writable-layers) and `approved`
  restores it. Any other change to such an entry returns 404, and the message
  names the layer that holds it and its `source_layer`, for example
  `knowledge entry not found in a writable channel: "x" is held by the
  reserved automation channel "bead-synth-wiki" (source_layer
  vault:sha256:...)`. An id no layer holds returns 404 saying so.
- Approving an entry in a local channel also writes `verified_at: <now>` to
  its frontmatter: the owner's re-verification restarts its
  [age](#knowledge-aging).
- Every change writes an audit entry: `knowledge_set_state`, or
  `knowledge_supersede` for supersession, or `knowledge_retire` /
  `knowledge_restore` for the retirement store. The entry records the actor,
  the entry id and channel, the previous and new state, `superseded_by`, and
  the `reason` (whitespace collapsed, capped at 500 characters).
- The response returns the `channel`, `previous_state`, the new `state`,
  `superseded_by`, `retired` (true when the retirement store recorded the
  change) and the updated `fact`.

Restoring a fact to `approved` clears its `superseded_by` link. It then
reaches primers and the table of contents again.

### Retiring entries in non-writable layers

The retirement store keeps an owner's retire or restore decision by entry id,
in `/data/knowledge/retired-entries.json`, without touching the layer that
holds the entry ([#23961](https://github.com/hivecommons/hive/issues/23961)).
A retired id is `deprecated` in every layer: it leaves kick primers, the table
of contents, default search and the public MCP, and stays readable with
`include_states=deprecated`. Nothing is deleted. Because the bead
synthesizer's duplicate check still finds the entry, it does not synthesize
the claim again.

The hive ships the documented-stale entries of
[#23349](https://github.com/hivecommons/hive/issues/23349) as a retirement
seed (`src/pkg/knowledge/retired_seed.tsv`, listed with their replacements in
[knowledge-deprecations.md](knowledge-deprecations.md)), so they are retired
on the first start of a release that carries it, with no owner run. An owner
restore overrides a seeded id:

```bash
hivectl knowledge state no-pr-or-issue-templates-in-github approved --reason "still true here"
```

Restoring (or approving an entry that is not retired) records the time as the
entry's re-verification, which restarts its age.

## Knowledge aging

An approved entry is primed into kicks as fact only while it is younger than
`knowledge.primer.max_age_days` (default **365**, the age past which the
[confidence score](knowledge-confidence.md#formula) already lowers an entry;
env `HIVE_KNOWLEDGE_PRIMER_MAX_AGE_DAYS`; a negative value turns aging off).
The age is measured on the same clock as the confidence freshness bucket: the
entry's `verified_at:` frontmatter date when present, else its
`synthesized:` / `imported:` / `synced:` date, else the file (or git
last-commit) time. An entry with unknown freshness never ages.

An aged entry stays in the store and in search. The kick lists up to five of
the most relevant aged entries by id, title and last-verified date under
**Due for re-verification**, without their bodies, so the agent knows they
exist but does not take them as fact. To put one back into kicks, confirm it
and approve it again (`hivectl knowledge state <id> approved --reason ...`),
which stamps `verified_at`; for an entry in a non-writable layer the time is
kept in the retirement store. Pinned reviewer rules are not aged.

The bead synthesizer writes `verified_at:` as the bead's last update, the time
its claim was last observed true, so a fact synthesized today from an old bead
is not primed as fresh. The dashboard's Knowledge view counts approved
entries that no longer reach kicks as fact (aged or retired) in its **Stale**
stat.

## Auto-memory drafts

With `agents.cli_memory.drain_to_knowledge` on, each agent's coding-CLI memory
(Claude Code `MEMORY.md` and topic files, Codex `memories*/`, Gemini
`GEMINI.md`) is drained into `state: draft` entries in the `bead-synth-wiki`
vault ([#17033](https://github.com/hivecommons/hive/issues/17033)). Each entry
has `source: cli-memory` and the tags `cli-memory`, `agent:<name>`,
`cli:<name>`, `memhash:<sha256>` and, when the project path names one of the
agent's repos, `repo:<org>/<repo>`. The shared home's pre-isolation store is
drained once, on demand, with
[`hivectl knowledge drain-memory --legacy`](hivectl.md); those entries are
tagged `agent:shared`.

The text is agent-written and unreviewed: a model may have copied it from an
issue body or a fetched page. So an auto-memory draft never reaches an agent
([#17058](https://github.com/hivecommons/hive/issues/17058)):

- The kick primer and the knowledge advisor never prime it, even when the
  primer's `include_states` or the agent's `knowledge.agent_scopes` entry
  admits `draft`, and even when its author matches the kicked agent.
- An agent-identified read (`?agent=<name>` on `GET /api/knowledge/toc`,
  `GET /api/knowledge/entry/{id}` and `GET /api/knowledge/effective`) never
  returns it, whatever `include_states` the request names. The effective view
  lists it as excluded with reason `lifecycle`.
- The public knowledge MCP publishes approved facts only.
- The curator's scheduled auto-promotion never selects a page tagged
  `cli-memory`; it moves to a broader layer only through a manual promote.

Operator reads still show these drafts so they can be reviewed: pass
`include_states=draft` to `GET /api/knowledge/search` or
`GET /api/knowledge/toc` without `?agent=`.

### Reviewing them

In the dashboard's knowledge view, **🧠 Auto-memory drafts** in the sources
list shows every drained draft with the agents it was drained from. An owner
gets two actions per row, both backed by `PUT /api/knowledge/entry/{id}/state`
and audited:

- **Approve** sets `approved`. From the next kick on, the entry is primed for
  every agent whose scope includes it.
- **Discard** sets `deprecated`. It reaches no agent, and because the drain
  deduplicates by `memhash` across all states, the same memory is never drafted
  again. Deleting the file instead would let the next drain re-create it.

Outside the dashboard, list them with
`GET /api/knowledge/search?tag=cli-memory&include_states=draft` and change
their state from the CLI:

```bash
hivectl knowledge state cli-memory-1a2b3c4d5e6f7a8b approved --reason "verified"
hivectl knowledge state cli-memory-1a2b3c4d5e6f7a8b deprecated --reason "one-off"
```
