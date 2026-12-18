# Skill registry (`/data/skills/`)

The registry is the home for reusable, named instructions — repo conventions,
review patterns, "how we do X here" — that an agent loads by name instead of
having them pasted into every prompt. See
[ADR-0012](adr/0012-skill-registry.md) for why it exists.

Skills **are delivered to agents today** — the scheduler resolves and injects
them on every kick (`primeSkills`). Delivery is opt-in: skills reach an agent
**only when that agent declares them or the hive lists them in
`skills.default`**. Dropping files in `/data/skills/` makes them *available*;
it does not change any agent's behaviour until config names them (see
[Declaring skills on an agent](#declaring-skills-on-an-agent) and
[Default skills for every agent](#default-skills-for-every-agent)). With no
`skills.default` list, an agent with no `skills:` list is unaffected no matter
what the directory contains.

Skills are for *procedural* instructions the operator writes and versions. For
*factual* project knowledge retrieved per issue, use the
[knowledge vault](knowledge-curator.md) — the two are complementary and both
land in the same `${KNOWLEDGE}` block of the kick.

## Where files go

`/data/skills/`, inside the container — that is, in the mounted `/data`
volume. The path is `dataVolumePath + "/skills"`
(`src/pkg/dashboard/status_builder.go:46`).

The directory is **optional**. An absent directory reports "not configured"
rather than erroring, so nothing breaks if you never create it. The hive
creates it on the first skill saved from Settings → Skills.

## Editing skills from the dashboard

On a hub-hosted spoke the operator has no filesystem access to `/data`, so
**Settings → Skills** is the way to add a hive's own skills there. The tab
reads and writes `/data/skills` through the hive process:

- It lists every `*.md` with name, version, description, tags, size, and
  whether the loader will actually inject it. A file that would be skipped —
  unreadable, a symlink, malformed front matter, or an invalid name — is
  shown with its reason instead of silently disappearing from the count.
- **Create / edit** writes the file server-side and atomically (temp file in
  the same directory, then rename, mode `0644`). Names must match
  `^[a-z0-9][a-z0-9-]{0,63}$`; a body larger than the 8 KiB cap is refused
  with an error rather than saved and then dropped at kick time.
- **Delete** refuses while any agent or `skills.default` still names the
  skill, and lists the referencing agents, so a declaration is never left
  pointing at a missing file.
- **Assignments** sets `skills.default` and each agent's `agents.<name>.skills`
  through the same `hive.yaml` save path as every other setting, and is
  audited with the acting user like any other config write.

Everything the tab writes takes effect on the **next kick, with no restart**,
because the scheduler re-reads the directory and the config per kick.

A repository can also contribute skills from `skills/<name>.md` next to its
`AGENTS.md` (see [Declaring skills on an agent](#declaring-skills-on-an-agent)).
Those are resolved by name when an agent declares them, but they are not part
of the hive's own `/data/skills` registry and are not listed in this tab.

## File format

One skill per `*.md` file. Optional YAML front matter between `---` lines sets
the metadata; everything after it is the skill body.

```markdown
---
name: go-error-wrapping
version: 1.2.0
description: How this project wraps and inspects errors.
tags: [go, conventions]
---

Wrap with %w so callers can errors.Is/As. Never wrap a sentinel you expect a
caller to compare by identity.
```

| Field | Required | Default |
| --- | :---: | --- |
| `name` | no | the filename |
| `version` | no | `0.0.0` (`DefaultVersion`) |
| `description` | no | empty |
| `tags` | no | none — free-form metadata |

`version` is dotted numeric (`major.minor.patch`); **missing parts read as
zero**, so `1.2` is `1.2.0`. A non-empty version must match `^[0-9]+(\.[0-9]+){0,2}$`
(one to three numeric parts). A write through Settings is refused with a 422 and
the offending value; a hand-placed file with an invalid version is skipped and
listed with `invalid version "1.x": expected 1, 1.2 or 1.2.3`.

A file with no front matter is still a valid skill: the filename becomes the
name and the whole file becomes the body.

## Malformed files are tolerated, not fatal

`Registry.Load` skips a file it cannot read or whose front matter does not
parse, logs it, and continues with the rest. It returns the count it *did*
load, so one bad file never fails a kick or startup.

The skipped file is not silent in the dashboard: **Settings → Skills** lists
every `*.md` and marks a skipped one with the reason (unreadable, symlink,
malformed front matter, invalid name, invalid version). The Settings control in
the top bar also carries a warning count of skipped files, sourced from the same
`/api/status` poll, so a bad file is visible without opening the tab. A file the loader would skip is
deliberately not loaded with guessed defaults — a half-parsed file cannot
honor its own metadata, and pretending it loaded made a typo look like a
working skill that simply never injected.

## Declaring skills on an agent

An agent opts in by naming skills in its config. The name is the skill's
`name` (which defaults to the filename without `.md`), not the file path:

```yaml
agents:
  reviewer:
    skills:
      - go-error-wrapping
      - review-checklist
```

At each kick the scheduler loads `/data/skills/` and, when a checkout is
configured for the primary repo, parses that repo's `AGENTS.md` and adjacent
`skills/` directory. It resolves each declared name against the hive-wide
registry first and falls back to the repo-local definition when the registry
has no match, then prepends the rendered block to the agent's `${KNOWLEDGE}`
section (`src/pkg/scheduler/kick_priming.go`, `primeSkills`). Loading happens **per
kick, not once at startup**, so editing either source takes effect on the next
kick — no hive restart required.

The fallback reads a checkout root from `project.checkouts_dir` (or the guarded
`policies.local_dir` fallback described in [agents-md.md](agents-md.md)). On a
spoke with no checkout, Hive instead fetches `skills/<name>.md` from the primary
repo's default branch for each declared name the registry does not have, and
caches it under `/data/agentsmd-cache/<owner>/<repo>/skills/` (#20009):

- Only declared names are fetched, one conditional request per skill per
  15 minutes. A name that is not a plain file name is refused.
- A file deleted upstream is removed from the cache on the next refresh, so it
  leaves the prompt. A transient API failure keeps serving the cached copy.
- A file larger than the 8 KiB skills injection cap is not cached, because it
  could never be injected.
- Repo skill text is trusted the same way as `AGENTS.md`, since it comes from
  the same branch.

Repo `skills/` files load whether or not the repo has an `AGENTS.md`. A leading
YAML front-matter block in a skill file is stripped, as the registry strips it.
Only regular files are read: a committed symlink in `skills/`, or a `skills/`
directory that is itself a symlink, is refused so a repo cannot use `skills/`
to make Hive read a host file into a prompt. Only the flat `skills/<name>.md` layout loads;
`skills/<name>/SKILL.md` and `.claude/skills/` do not.

Only declared skills are injected. A skill sitting in the directory that no
agent and no `skills.default` entry names is never sent to anyone.

## Default skills for every agent

A skill that every agent needs, such as company context, goes in the
top-level `skills.default` list instead of on each agent:

```yaml
skills:
  default:
    - company-context
```

Each kick resolves the default skills first, then the agent's own skills (from
its `agent_spec` or `agents.<name>.skills`). A name in both lists is injected
once. Names resolve exactly like declared names: registry first, then the
repo-local fallback, and an unknown name is skipped.

The list is hive-wide, not stored on any agent. So an agent added later gets
the defaults with no extra config, including an agent a level pack creates on
an ACMM level raise (pack agents carry no `skills:` of their own). There is no
per-agent opt-out: an agent that must not get a skill needs that skill out of
`skills.default`.

Defaults count toward the same 8 KiB [size cap](#size-cap). They come first, so
when the cap is hit the agent's own skills are dropped before a default skill.
Keep default skills short.

## What happens when something is wrong

Every failure mode degrades the kick rather than blocking the agent:

| Situation | Result |
| --- | --- |
| agent declares no `skills:` and `skills.default` is empty | nothing injected |
| `/data/skills/` absent | repo-local matches still inject when a checkout is configured; otherwise nothing |
| repo checkout absent | registry matches still inject; repo-local fallback is unavailable |
| declared name matches neither source | that name skipped; the others still inject |
| *every* declared name unknown | nothing injected, logged at `warn` |
| malformed front matter in a file | that file skipped by `Load`, logged |

Each injection logs at `info` with the agent, registry directory, repo root, and
how many skills were injected, so "did this agent actually get its skills" is
answerable from the hive log.

## Size cap

A single kick may carry at most **8 KiB** of skill bodies
(`maxSkillsInjectionBytes`). The kick prompt shares a context budget with the
knowledge primer and the issue/PR lists, so an unbounded skill file could
otherwise crowd out the actual work queue.

Skills are kept in declaration order (`skills.default` first, then the
agent's own) until the next one would exceed the cap.
A skill that does not fit is **dropped whole, never truncated** — an agent
never receives half an instruction — and dropped names are logged at `warn`.
Smaller skills declared after an oversized one are still considered, so one
large file does not silently suppress everything behind it.

## Versions

When several files declare the same `name` with different `version` values,
the **highest version wins** for an agent skill reference.

## Discovering skills

The same registry used at kick time is exposed through hivectl:

```bash
hivectl agent specs list
hivectl agent specs search testing --limit 10
```

Both commands read `/data/skills/` from the local filesystem and return the
skill name, version, description, source, and tags. Use `--dir` to inspect a
different local registry, and use `--output json` or `--output yaml` for
scripts.

## BYO-agent specs

ADR-0012 also defines a small bring-your-own-agent spec that a configured agent
can reference with `agent_spec`:

```yaml
agents:
  reviewer:
    agent_spec: /data/agent-specs/reviewer
```

The reference may point to a YAML file or to a directory containing
`agent.yaml`, `agent.yml`, `agent-spec.yaml`, `agent-spec.yml`, `spec.yaml`, or
`spec.yml`. Hive loads it with `skillreg.LoadAgentSpec` when the agent launches
and applies its backend, model, mode, launch command, prompt, tools, and default
skills. See [Agent configuration](agent-configuration.md#byo-agent-specs) for
the full example.

## Package surface

| Function | What it does |
| --- | --- |
| `NewRegistry()` | empty registry |
| `Registry.Load(dir, logger)` | reads `*.md` from a directory, returns the count loaded |
| `Registry.Add(skill)` | adds one skill |
| `Registry.Get(name)` | looks up the newest loaded version for a name |
| `Registry.List()` | lists loaded skills for catalog UX |
| `Registry.Search(term)` | searches names, descriptions, and tags |
| `LoadAgentSpec(path)` | loads a BYO-agent YAML file or spec directory |
| `Registry.ResolveRequested(cfg, names)` | resolves names, preferring registry skills over an `AGENTS.md` inline fallback |
| `InjectionText(skills)` | renders resolved skills as the Markdown block injected into a kick |
| `SpecRepos` / `SpecServesRepo` | read a spec's repo scope; an unscoped spec serves every repo |

## Repo scope on a spec

A spec may name the repositories it serves:

```yaml
name: schema-reviewer
backend: claude-code
model: opus
repos: [console]
skills: [sql-migrations]
```

`AgentSpec` itself is **unchanged**. The scope is a separate optional interface
(`RepoScoped`), read through `SpecRepos`, because adding a sixth method to a
published Go interface breaks every existing third-party implementation at
compile time. A spec that does not implement it is hive-wide — which is what
every spec written before the key meant, and still means.

See [per-repo agents](per-repo-agents.md) for what a scope narrows and what
enforces it.

## Skill bundles (directory skills)

A skill can be a directory: `/data/skills/<name>/SKILL.md` with scripts and
references beside it, the layout Bob and other agents already use. The loader
reads `SKILL.md` (same optional front matter, unknown keys such as
`allowed-tools` are ignored) as the skill body, and the injected block adds a
`Bundle directory:` line naming where the scripts and references live. Flat
`<name>.md` skills are unchanged, and a flat file and a bundle of the same name
resolve like two versions of one skill.

Bundles are imported unmodified from git with `skills.sources`:

```yaml
skills:
  sync_interval: 30m        # default 30m, minimum 1m
  sources:
    - name: ace-skills      # lowercase letters, digits, dashes
      url: https://github.com/org/skills.git
      ref: main             # branch or tag; blank = remote default
      path: skills          # directory whose subdirectories are bundles
```

Every subdirectory of `path` that holds a `SKILL.md` is copied byte for byte
(file modes kept, so scripts stay executable) into `/data/skills/<dir>`, at boot
and then every `sync_interval`. A failed sync keeps the previous copy. The same
list is editable under **Settings → Skills → Skill bundle sources** (one line
per source: `name url [ref] [path]`). Name the bundle in `skills.default` or an
agent's `skills:` like any other skill. The 8 KiB body cap applies to
`SKILL.md`; the bundle's other files are not injected.

## Skills and knowledge in task workflow steps

Task workflow step kicks do not go through the kick templates, so they used to
carry only the step prompt. A step now receives, ahead of the framed prompt, in
this order: approved failure fixes (below), the skills its agent declares
(`skills.default` plus `agents.<name>.skills`) and the agent's scoped
knowledge, primed from the step's own text. The whole kick must stay within the
10,000 byte kick prompt limit: the step prompt is checked first as before, and
each added section is dropped whole when it does not fit in what remains, with a
warning in the hive log. Skills win over knowledge.

## Failure-resolution memory

A human records the fix for a failure once and the hive surfaces it the next
time a step prompt carries the same failure.

- `POST /api/knowledge/resolutions` with `failure` and `fix` stores a
  **pending** record keyed by the failure text normalized (lowercased, numbers,
  timestamps and long ids masked, so a different run id or duration still
  matches). `GET /api/knowledge/resolutions` lists records.
- `POST /api/knowledge/resolutions/{id}/approve` marks it approved by the
  calling user. Only approved records are ever added to a prompt, and
  re-recording a failure returns it to pending. Both calls need the owner role.
- A prompt that contains an approved failure signature gets a
  `Known fixes for this failure` section (fix and approver) ahead of the step
  prompt, within the byte room above. A retry prompt carries the failure when the
  workflow author renders the earlier step's reason or result into it.

Records are JSON files under `/data/knowledge/resolutions`. A Postgres or Chroma
backend is a deliberate non-goal for now: the file store has no new dependency,
survives restarts on the data volume, and the store type is the seam a
connector would implement if the record count outgrows a directory.

## Related

- [ADR-0012: skill registry](adr/0012-skill-registry.md) — the architecture
  decision. ADRs are decision records, not operator guides.
- [Knowledge curator](knowledge-curator.md) — the complementary mechanism for
  *factual* per-issue knowledge. Both it and the skill registry deliver into the
  same `${KNOWLEDGE}` block of the kick.
