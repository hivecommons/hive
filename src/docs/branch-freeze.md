# Feature-frozen release lines

Stop agent feature work on **one branch** of a repository while security and
critical fixes keep flowing.

A repository near a release declares a feature freeze on a release line: from
that point the line takes security and critical fixes only, and feature work
belongs on the open development line. The repository's own CI enforces that
on every PR that exists — on hivecommons/hive, the `V5_FEATURE_FREEZE`
repository variable arms the `v5-freeze-gate` workflow, a required check that
fails any PR into `v5` carrying none of the exempt labels
([v4-freeze-runbook](v4-freeze-runbook.md), [#26399](https://github.com/hivecommons/hive/issues/26399)).
This page is the hive-side half of the same declaration: it keeps the fleet
from *producing* those PRs in the first place, so the CI gate is a backstop
rather than the primary defence.

## The problem it closes

At the v4 freeze the agent lanes landed six non-critical commits on the
frozen line within 48 hours
([#7693](https://github.com/hivecommons/hive/issues/7693)). The gate caught
them, but each one arrived as a failed required check and a PR parked
`needs-human` — work done on the wrong line, then parked for a person to
dispose of. The runbook's answer was "retarget the fleet the same day", an
operator step with no mechanism behind it. `frozen_branches` is that
mechanism.

## Declaring it

```yaml
project:
  repo_policies:
    - repo: owner/name
      frozen_branches: [v5]
```

The entry is the hive-side half of the repository's freeze declaration:
record it when the repository declares the freeze (sets its variable, marks
its gate required) and remove it when the freeze lifts. Nothing else to
re-wire — the setting is read live, so a config reload is enough.

## What it enforces, and where

| Layer | Effect while frozen |
| --- | --- |
| **PR relay** (`hive-open-pr`) | A request whose base is the frozen branch is refused before the PR exists, unless one of the issues it references carries an exempt label. The refusal tells the agent to re-cut the branch onto the repository's open line — the same rule the CI gate enforces, delivered before the work is published rather than after. |
| **Dispatched task prompts** | A task whose resolved base is the frozen branch (from a `[v5]` title, a `Target: v5` body declaration or a validated `wrong_base` override) and whose issue is not exempt is steered to the open line: the hive's own build branch for the hive's own repository, otherwise the repository's own target rules. |
| **Kicks** | Every issue list carries a `BRANCH FREEZE` notice naming the frozen lines, the exempt labels and where feature work belongs instead, so an agent meets the freeze before doing the work, not as a refusal afterwards. |

## What is exempt

An issue carrying any of these labels admits its fix onto the frozen branch —
the same set the repository's own freeze gate accepts:

- `security`
- `agent/security`
- `priority/critical-urgent`
- `<branch>-freeze-exempt` (for `v5`: `v5-freeze-exempt`) — the label a
  maintainer applies to admit one otherwise-ordinary fix

A PR request that references no issue at all cannot show an exemption and is
refused, exactly as the CI gate would refuse it.

## What it deliberately does not stop

- **Security and critical fixes.** They are the point of the freeze; the
  exempt labels exist so they keep flowing.
- **Reads.** Enumeration, dashboards and reviews are untouched.
- **Other branches.** Only the listed lines are frozen; work on the open line
  proceeds normally.
- **Human PRs.** The hive-side gate governs what the hive's own lanes and
  relayed contributors open. A person pushing a branch and opening a PR by
  hand meets the repository's CI gate, which remains the authoritative
  enforcement for everyone.

## Lifting it

Remove the `frozen_branches` entry (and, repository-side, unset the freeze
variable). Both halves re-arm independently, so a frozen branch listed in
config with the variable unset steers the fleet but changes nothing on
GitHub, and vice versa — which is why the two should be recorded and lifted
together.
