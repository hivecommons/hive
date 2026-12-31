# Policy and prompt templates

Hive kicks an agent by resolving a Markdown prompt template, substituting runtime variables, and typing the result into that agent's CLI session. This directory is the human-editable source mirror for the shipped policy templates. The Go binary embeds the copies under `src/pkg/policies/defaults/`; keep both locations in mind when changing defaults.

## Resolution order

For a scheduled kick, Hive uses the agent's configured `kick_template` when present. ACMM packs set that field explicitly in `src/pkg/config/packs/level-*.yaml`; for example L4 sets `scanner-issues.md` and `guide-issues.md`, L5 sets `*-holdgated.md`, and L6 sets `*-full.md`/`scanner-automerge.md`.

The scheduler resolves the template from the configured policies directory (`policies.local_dir` plus `policies.path`, commonly `/data/policies/examples/kubestellar/agents/`) and falls back to the embedded defaults in this package. A prompt source may also fetch Markdown from an allowlisted GitHub repository at kick time; if the fetch fails, Hive uses its last cached copy or the inline/baked template rather than sending an empty kick.

If an agent has no explicit template, Hive falls back by convention: first an agent-local `CLAUDE.md` style policy when present, then `<agent>.md`, then the embedded default for the role.

## Mode variants

Template suffixes mirror the ACMM interaction mode:

| Suffix | Mode | Meaning |
| --- | --- | --- |
| `-advisory` | `ADVISORY` | Analyze and write advisory beads; no GitHub writes. |
| `-issues` | `ISSUES_ONLY` | May open/update issues; no pull requests. |
| `-holdgated` | `ISSUES_AND_PRS` at L5 | May open issues and PRs; PRs are hold-gated for humans. |
| `-full` | `ISSUES_AND_PRS` outside L5 | May open issues and PRs without the L5 hold-gate wording. |
| `-automerge` | `ISSUES_PRS_MERGE` | Scanner may merge on green CI when policy allows. |
| `-nogithub` | advisory variant | Explicit no-GitHub policy used by supervisor packs. |

Examples in the current packs:

- `guide-issues.md` is the L4 guide policy: documentation issues are allowed, PRs are not.
- `scanner-issues.md` is the L4 scanner policy: issue filing only.
- `dedupe-issues.md` is the L5/L6 `dedupe` lane: a daily sweep over every open issue and PR that files and then updates in place one consolidation checklist issue per repository (hivecommons/hive#11582); it never closes or edits anyone else's items.
- `redteam-holdgated.md` is the opt-in L5/L6 `redteam` lane (hivecommons/hive#17420), at both levels: it plays a malicious contributor, follows its earlier findings until they are fixed, and rotates over eleven attack surfaces, adding measured cases to the `ioscan` red-team corpus in PRs held for a person and never posting attack text anywhere else. Its `redteam-ratchet` section must match `src/deploy/clanker-producer/prompts/redteam.md`, the Clanker producer's copy.
- `sec-check-full.md` and `sec-check-holdgated.md` start every session with `hive-cve-sweep` (`bin/cve-sweep.py`), which checks every authorized repository against the OSV database. Their `cve-sweep` section must match `src/deploy/clanker-producer/prompts/sec-check.md`, the Clanker producer's copy.
- `supervisor-nogithub.md` is the supervisor policy from L2 through L6; it keeps orchestration separate from GitHub mutation.
- `brainstorm-advisory.md` is the only brainstorm template referenced by v4. It is ideation only: the inception workflow it used to drive was retired in favour of Inception (spek) sessions. `brainstorm-inception.md` is mentioned only by stale documentation from the retired v2 line, so operators should not create or rely on that filename unless they also set `kick_template` to it.

## Customizing prompts

Use one of these supported paths:

1. **Policy checkout** — set `policies.repo`, `policies.path`, and `policies.local_dir` in `hive.yaml`. Put files with the same names as the pack templates in that directory. Hive polls the checkout and the next kick picks up changes.
2. **Per-agent override** — set `agents.<name>.kick_template` to a filename in the policy checkout/defaults.
3. **Dashboard or `hivectl`** — use the agent prompt editor or `hivectl agent prompt set <agent> --file policy.md`; writes land in the server's writable policy directory.
4. **Portable agent definition** — import an `AgentDefinition` with `spec.promptTemplate`; Hive stores a baked copy and can keep selected safe fields linked to an allowlisted source.

Do not put secrets in policy Markdown. Prompts are shown in logs, dashboard history, and agent panes.

### Crediting the issue author on agent-written commits

Every shipped policy that opens PRs tells its agent that "attribution belongs ONLY in the issue or PR body and the DCO commit trailer". A `Co-authored-by:` trailer is a commit trailer, so it belongs there — and when an agent's PR resolves an issue a human filed, that trailer is what records the filer as a contributor rather than leaving them with a closed issue ([#6588](https://github.com/hivecommons/hive/issues/6588)).

The shipped templates do **not** instruct this yet; a prompt change reaches every hive that has not overridden its policies, so it is a fleet-visible decision rather than a docs edit. If you are customising prompts for your own hive and want it, `src/scripts/issue-coauthor.sh` produces the trailer from the issue number:

```
src/scripts/issue-coauthor.sh --amend <issue-number>
```

It emits nothing when there is nobody to credit (a bot filed the issue, or the committer did), and fails rather than emitting a half-right line — so an agent that runs it unconditionally after `git commit -s` cannot produce a malformed trailer. See [Crediting issue authors](../../CONTRIBUTING.md#crediting-issue-authors) for why the address form matters and why co-authorship never substitutes for sign-off.

### Debugging an agent: do not edit out "Output Rules — Terse Mode"

Every shipped policy carries a terse-mode block telling the agent to act rather than narrate, and it is load-bearing: without it, weak models answer a kick with a plan for a human to run instead of running it. Deleting it to find out why an agent misbehaved is a fleet-visible prompt change that trades one debugging problem for a worse one.

Use `explain_mode` instead — a per-agent option that has the agent emit `EXPLAIN:` lines giving its reason for each tool call, alongside the work rather than in place of it, with no policy edit and no redeploy. See [Explain mode](../docs/agent-configuration.md#explain-mode-debugging-agent-behaviour).

## Variables

Kick templates reference variables as `${NAME}`. The scheduler replaces the built-in variables below on every scheduled kick; an unknown `${NAME}` is left literal. Operator-defined variables from the top-level `variables:` config block are resolved by the same engine, but built-ins win on name conflicts.

The complete built-in scheduler set in v4 is:

| Variable | Runtime value | Notes |
| --- | --- | --- |
| `${AGENT_NAME}` | Configured agent key receiving the kick, such as `scanner` or `scanner-2`. | Replicas use the materialized name. |
| `${AGENT_DISPLAY_NAME}` | `agents.<name>.display_name` when set; otherwise the agent key. | Dashboard label. |
| `${TIMESTAMP}` | Local wall-clock time formatted like `1/2 3:04 PM MST`. | Generated at kick render time. |
| `${QUEUE_ISSUES}` | Count of actionable issues in the current GitHub scan. | From `ActionableResult.Issues.Count`. |
| `${QUEUE_PRS}` | Count of actionable pull requests in the current GitHub scan. | From `ActionableResult.PRs.Count`. |
| `${QUEUE_HOLD}` | Count of hold-gated items. | From `ActionableResult.Hold.Total`. |
| `${SLA_VIOLATIONS}` | Count of actionable issues past the configured SLA. | From `ActionableResult.Issues.SLAViolations`. |
| `${ISSUE_LIST}` | Formatted issue list for the agent's lane. | `scanner` sees all passed issues; other agents get lane-filtered issues. |
| `${PR_LIST}` | Formatted pull-request list. | Empty/none formatting comes from the scheduler formatter. |
| `${AUTHORIZED_REPOS}` | Repository authorization section for the configured project repos and GitHub host. | Built by the scheduler. |
| `${GH_AUTH}` | GitHub App/CLI authentication instructions for the agent. | Templates/policies decide whether using GitHub writes is allowed; supervisor no-GitHub policies should not rely on this fragment. |
| `${IN_FLIGHT}` | Note listing work items withheld from `${ISSUE_LIST}` because an active session (Linear agent session) is already working them. | Empty when nothing is held. Appended after resolution when a template omits it. |
| `${WORK_TRACKER}` | Work-tracker guidance when `governor.work_source.type` is not GitHub (today: Linear — identity format, auth, filing issues, PR linking, hold labels), rendered from the work-source config. | Empty for GitHub-sourced hives. If a template omits it, the scheduler appends the section after resolution so no policy can leave a Linear-sourced agent with GitHub-only instructions. |
| `${PROJECT_ORG}` | `project.org`. | GitHub organization/owner. |
| `${PROJECT_NAME}` | `project.name`. | May be empty if not configured. |
| `${PROJECT_PRIMARY_REPO}` | Primary repo as `org/repo`. | Combines `project.org` and `project.primary_repo`. |
| `${PROJECT_AI_AUTHOR}` | Effective AI author username. | Uses config defaulting from `EffectiveAIAuthor()`. |
| `${PROJECT_REPOS_LIST}` | Comma-separated `project.repos`. | Plain repo names as configured. |
| `${PROJECT_HOMEBREW_REPO}` | `<project.org>/homebrew-tap`. | Convenience repo name. |
| `${HIVE_REPO}` | `<project.org>/hive`. | Convenience repo name. |
| `${HIVE_ID}` | `hive_id`. | May be empty for standalone configs. |
| `${AGENT_LIST}` | Formatted enabled-agent list. | Same value as `${ENABLED_AGENTS}`. |
| `${ENABLED_AGENTS}` | Formatted enabled-agent list. | Alias of `${AGENT_LIST}`. |
| `${AGENT_ROLES}` | Formatted role/metadata summary for configured agents. | Built from current config. |
| `${KNOWLEDGE}` | Knowledge priming section for relevant issues. | Populated by configured knowledge layers; otherwise renders the scheduler's empty/none text. |
| `${INCEPTION_IDEA}` | Deprecated: the inception workflow was retired. | Always empty; kept for one release so custom templates still render. |
| `${INCEPTION_PHASE}` | Deprecated. | Always empty. |
| `${INCEPTION_MODE}` | Deprecated. | Always empty. |
| `${INCEPTION_ANSWERS}` | Deprecated. | Always empty. |
| `${INCEPTION_SLUG}` | Deprecated. | Always empty. |
| `${INCEPTION_REPO_URL}` | Deprecated. | Always empty. |
| `${MERGE_ELIGIBLE}` | Formatted merge-eligible PR list from `/var/run/hive-metrics/merge-eligible.json`. | Renders `(none)` when the file is absent, invalid, or empty. |
| `${CI_FAILING}` | Formatted failing-CI PR list from `/var/run/hive-metrics/ci-failing.json`. Held red PRs (`hold` label) are counted but not listed here: a held PR is repaired only by the agent that opened it, via the FIX-BEFORE-NEW block the scheduler prepends to that agent's kick, which marks it `held for human review — fix CI, do not remove the hold, do not merge or rebase the base into it` ([#7438](https://github.com/hivecommons/hive/issues/7438)). A held PR a person opened (`person_authored`, not adopted) is never listed there: `hold` keeps the fix lane off it ([#29094](https://github.com/hivecommons/hive/issues/29094)). Red PRs already deferred to a still-open shared-CI incident (`deferred_incident`) are listed under a separate `DEFERRED TO OPEN SHARED-CI INCIDENTS` heading with no repair instructions, and the FIX-BEFORE-NEW block omits them ([#10528](https://github.com/hivecommons/hive/issues/10528)). Red PRs whose every failing check was triaged as failing upstream at the current head (`deferred_external`) are listed the same way under `DEFERRED AS FAILING UPSTREAM` ([#11609](https://github.com/hivecommons/hive/issues/11609)). Forward-merge sync branches (`sync/v5-to-v6` and its namespaced or `topup/` variants, per `github.IsForwardMergeHead`) are never listed for repair — not here, not in the FIX-BEFORE-NEW block, not in a webhook CI-failure kick, not in an escalation re-engagement or diagnosed-fix kick, not in the Clanker CI role-work lane — because their workflow and a maintainer carry them ([#29094](https://github.com/hivecommons/hive/issues/29094)). | Renders `(none)` when the file is absent, invalid, or empty. |

Dashboard prompt previews substitute only the config-only subset that does not require a live GitHub scan: `${AGENT_NAME}`, `${AGENT_DISPLAY_NAME}`, `${PROJECT_NAME}`, `${PROJECT_ORG}`, `${PROJECT_PRIMARY_REPO}`, `${PROJECT_AI_AUTHOR}`, `${PROJECT_REPOS_LIST}`, `${HIVE_REPO}`, and `${HIVE_ID}`. Live-only variables such as `${ISSUE_LIST}`, `${PR_LIST}`, `${QUEUE_ISSUES}`, `${KNOWLEDGE}`, `${MERGE_ELIGIBLE}`, and `${CI_FAILING}` are resolved when the scheduler sends an actual kick.

### Custom variables

Custom variables are declared under `variables.defs` in `hive.yaml` and use the same `${NAME}` syntax. Names must match letters/digits/underscore and not start with a digit. `static` and `env` variables can be managed from the dashboard; `script` and `http` variables are seed/GitOps-only and require their corresponding security gates. Scope controls where a custom variable resolves: `template`, `config`, or `both`. Unresolved custom variables remain literal, matching built-in unknown-variable behavior.

An agent can also declare its own `variables:` map (same entry shape as `variables.defs`) for substitutions that differ per agent — a per-repo path, a per-lane goal — without duplicating its prompt template. Per-agent variables are merged over the hive-level `variables.defs` when that agent's kick prompt (and its dashboard preview) is built; the agent wins on a name clash, and every other agent keeps the hive-level value. Only `static` and `env` are allowed per agent and the scope must be `template` or `both`; `script`/`http` and `variables.security` stay hive-level and seed-only, so an agent entry (which the dashboard overlay can write) can never introduce a resolver that runs commands or reaches the network. Owners manage them from the agent editor's **Variables** tab, which also lists the inherited hive-level variables read-only.

```yaml
variables:
  defs:
    DEPLOY_ENV: { type: static, value: production }
agents:
  scanner:
    variables:
      DEPLOY_ENV: { type: static, value: staging }   # scanner sees "staging"
      REPO_PATH:  { type: env, env: SCANNER_REPO_PATH }
```

## Operator checklist

- Match the template to the agent's `mode`; do not give an advisory agent a hold-gated template and expect GitHub writes to work.
- Keep `stale_timeout` longer than the longest cadence in the selected ACMM pack.
- Prefer replacing a shipped filename in a policy checkout over editing embedded files; embedded defaults change only when Hive is rebuilt.
- After changing prompts, kick the agent once and inspect the prompt history or pane output to verify the expected file was used.
