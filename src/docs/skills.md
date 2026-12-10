# Skill registry (`/data/skills/`)

The registry is the home for reusable, named instructions — repo conventions,
review patterns, "how we do X here" — that an agent loads by name instead of
having them pasted into every prompt. See
[ADR-0012](adr/0012-skill-registry.md) for why it exists.

Skills **are delivered to agents today** — the scheduler resolves and injects
them on every kick (`PrimeSkills`). Delivery is opt-in: skills reach an agent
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
volume. The path is `scheduler.SkillsRegistryDir`
(`src/pkg/scheduler/kick_priming.go:227`), which the dashboard reads and writes too.

The directory is **optional**. An absent directory reports "not configured"
rather than erroring, so nothing breaks if you never create it.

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
zero**, so `1.2` is `1.2.0`.

A file with no front matter is still a valid skill: the filename becomes the
name and the whole file becomes the body.

## Malformed files are tolerated, not rejected

`Registry.Load` skips a file it cannot read and continues
(`src/crux/skillreg/skillreg.go:191`). It returns the count it *did* load.
A file whose front matter does not parse is **not** skipped: it loads under
its file name with version `0.0.0`, its body is the text after the front
matter, and the parse error is logged. A later file with the same name and
version replaces an earlier one (files load in name order).

This matters for an operator: **a typo in one skill's front matter does not
fail startup and does not produce a loud error** — the skill silently loses
its name, version, description and tags. `GET /api/skills` (below) reports each
file's `loaded` flag, a `skipReason` for a file the loader drops, and
`warnings` for malformed front matter or a body over the injection cap.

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
section (`src/pkg/scheduler/kick_priming.go`, `PrimeSkills`). Loading happens **per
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
| malformed front matter in a file | loaded under its file name with defaults, logged |

Each injection logs at `info` with the agent, registry directory, repo root, and
how many skills were injected, so "did this agent actually get its skills" is
answerable from the hive log.

## Size cap

A single kick may carry at most **8 KiB** of skill bodies
(`MaxSkillsInjectionBytes`). The kick prompt shares a context budget with the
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

## Managing skills from the dashboard

The dashboard serves the registry directory over three routes (#22801), the
server side of Settings → Skills:

- `GET /api/skills` lists every `*.md` file with its parsed name, version,
  description, tags, body and size, plus `loaded`, `skipReason` and
  `warnings`, exactly as `Registry.Load` treats it.
- `PUT /api/skills/{name}` creates or replaces `<name>.md` with
  `{version, description, tags, body}`. The name must match
  `^[a-z0-9][a-z0-9-]{0,63}$` and becomes the front-matter `name`. A body over
  the 8 KiB injection cap is refused (413), since it could never be injected.
  The file is written through a temp file and a rename, mode `0644`. A target
  that is a symlink or not a regular file is refused (409).
- `DELETE /api/skills/{name}` removes `<name>.md`. A skill that
  `skills.default` or any `agents.<name>.skills` still names is refused with
  409 and a `references` list naming each entry; remove those first.

Writes are owner only and audited as `skill_write` / `skill_delete` with the
acting user. A saved skill applies on the next kick with no restart, because
each kick reloads the registry.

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

## Related

- [ADR-0012: skill registry](adr/0012-skill-registry.md) — the architecture
  decision. ADRs are decision records, not operator guides.
- [Knowledge curator](knowledge-curator.md) — the complementary mechanism for
  *factual* per-issue knowledge. Both it and the skill registry deliver into the
  same `${KNOWLEDGE}` block of the kick.
