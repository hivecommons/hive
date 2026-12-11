# Working alongside a hive: guidance for non-Hive agents

Hive is not usually the only agent in a repository. Maintainers also run
interactive sessions - Claude Code, Codex, Copilot, or similar - and those
sessions can unintentionally starve or block the hive they mean to help.
This page is for those sessions, and for the humans directing them. It is
also suitable to copy, in whole or in short form, into a Hive-connected
repository's `AGENTS.md`; note that Hive itself reads that file and
prepends it to kick prompts (see [AGENTS.md repo instructions](agents-md.md)),
so scope the text to agents that are not Hive, as below.

For the label machinery these rules rest on, see
[Hive labels and control signals](labels-and-control-signals.md) and its
[reference](labels-and-control-signals/reference.md).

## The failure mode

A hive claims issues labelled `stage/010-actionable` +
`approved-direction`, implements them, and lands PRs through its own
pipeline (stage labels track progress: 020 claimed → 030 PR in progress →
040 covered by PR → … → merge). An interactive session that runs a
parallel pipeline - claiming the same issues, opening many PRs at once —
does three kinds of damage:

- It removes work from the hive's claimable pool. An issue covered by an
  open PR sits at `stage/040-covered-by-pr` and leaves the pool whatever
  state that PR is in: red, conflicting, or abandoned.
- It floods the shared CI queue the hive needs to land anything, so both
  pipelines slow down and cancellations start looking like failures.
- It leaves review threads and conflicts behind that block merges,
  including the hive's green PRs.

In one deployment this was measured directly: a parallel PR wave left 25
issues covered by 24 interactive-session PRs (most red only from CI
cancellations, several conflicting) while the hive landed a small
fraction of the open PRs; another repository accumulated 65 open PRs and
needed a consolidation PR folding 40 of them into a single CI run. The
hive was not short of labelled work - it was clogged downstream.

## Rules for agents that are not Hive

- **Don't claim Hive's pool.** Do not implement an issue carrying
  `stage/010-actionable` + `approved-direction`, and do not open a PR that
  covers one, unless a maintainer explicitly directs you to. Skip
  anything with a live `hive:claim` comment, `stage/020-claimed`, or
  `stage/030-pr-in-progress` - Hive is already on it. The same applies to
  the contributor skip signals: an assignee, `claimed`,
  `hive/in-progress`, or `hive/claimed-by-*`.
- **Shape issues instead of writing PRs.** The highest-value work for a
  non-Hive agent is a Hive-ready issue: problem, evidence (file paths,
  logs, links), scope boundaries, and an acceptance checklist an agent
  can verify without asking questions. Record decisions in the issue
  body - an unrecorded decision is a stalled issue. If a decision is
  needed before work can start, park the issue with
  `stage/045-needs-decision` rather than leaving it in the actionable
  pool; a human un-parks it with `/hive approve` or
  `/hive decision <text>`.
- **Never approve your own work.** `approved-direction` is a human
  signal; it releases Hive to implement. Do not add it (or
  `stage/010-actionable` as a promotion) to issues you filed. File the
  issue well-shaped and let a human promote it, unless a maintainer has
  told you to promote it.
- **A PR that covers an issue locks Hive out of it.** While your PR is
  open, the issue sits at `stage/040-covered-by-pr` and Hive cannot take
  it - even if your PR is red, conflicting, or abandoned. If you open a
  PR, you own landing it promptly. If you can't, close it and release the
  issue back to the pool; a closed PR with a pointer comment costs Hive
  nothing, a stale open PR costs it the whole issue.
- **Resolve review threads promptly.** Required conversation resolution
  blocks merges - including Hive's green PRs. If you opened a thread,
  resolve it when addressed; if you are reviewing, don't leave threads
  dangling on work you are not actively shepherding.
- **Be CI-light.** CI capacity is shared and is often the fleet's
  bottleneck. Never re-run a full suite to check whether it is green —
  read job conclusions first; a cancelled job is not a failed job. Don't
  update branches or push no-op commits that fan out duplicate workflow
  runs. Batch related changes so one CI run covers them; consolidate
  rather than opening many small PRs against the same code.
- **Label honestly.** Epics and decision gates are not implementable
  work: keep them out of the actionable pool (`epic` is never-claim;
  `stage/045-needs-decision` parks an issue for a maintainer ruling).
  Don't strip Hive's `stage/*`, `agent/*`, or `hive/*` labels to make
  room for your own work.
- **Security-sensitive work stays human-gated.** Auth, crypto,
  canonicalisation, account-recovery, and sec-check findings: shape the
  issue, flag the risk, and stop. No auto-merge, no implementation PR
  without explicit human direction. Each repository should name its own
  security-gated areas in its copy of these rules.

## Putting this in a repository

There is no org-level propagation for `AGENTS.md`: each repository's
agents - and Hive's kick injection - read that repository's own file.
Keep one canonical copy (for example in your org-defaults repository),
paste a short version into each Hive-connected repository's `AGENTS.md`
referencing the canonical copy, and update the copies when the canonical
text changes. Keep the per-repository copy short enough that drift stays
manageable, and land the copies one repository at a time rather than as
a wave - the CI-light rule applies to rolling out this guidance too.
