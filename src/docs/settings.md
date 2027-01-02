# Dashboard settings explained

This page is the starting point for the dashboard's **Settings** tabs. It has one entry per tab: what the tab controls and which page explains it in depth.

Every setting on a Settings tab has a small **?** mark next to its name. Rest the pointer on it, or move to it with the Tab key, to see a short explanation of the setting. Click it, tap it, or press Enter on it to open the page that explains the setting in a new tab. When a setting has its own guide, the mark opens that guide; otherwise it opens this page at the tab's entry. Clicking a mark never changes the setting.

For the dashboard's other sections, see [Dashboard sections explained](dashboard-sections.md); to find a section or a tab by its on-screen name, see the [Dashboard UI map](dashboard-ui-map.md). If a key has no editable control, see [Editing `hive.yaml`](editing-hive-yaml.md) for file locations and reload behavior.

Each entry below names the dashboard path first. Where a setting also has a `hive.yaml` key, the key is the file-level equivalent for operators who manage hives by file. A setting with no dashboard control says so explicitly.

## Linking to a setting

`<dashboard>/#config/governor/<tab>` opens Settings on a tab. Add a search term as a third part, `<dashboard>/#config/governor/<tab>/<query>`, and Settings opens with the search box already holding `<query>`. A full YAML key narrows the results to that exact setting when it is indexed. For example, `#config/governor/Features/issues.close_on_merge` searches for that key.

`<dashboard>/#settings/<key>` opens the indexed setting directly, reveals its row and focuses its control. For example, `#settings/governor.trajectory.endpoint` opens the reviewer endpoint. Opening a search result also puts its field link in the address bar unless the page already has an unrelated anchor, such as `#section-agents`; that anchor is preserved instead.

### Triage: does this RFC already exist?

This check has no dashboard control yet; it is set in `hive.yaml` only. Many RFCs ask for something a setting already does. With `issues.rfc_existing_check.enabled: true` (default off), Hive checks each new open issue labelled `rfc`, `enhancement` or `kind/feature` against the Settings search index. It compares the issue title and body with each indexed setting's key, label, section and search text by keyword overlap. There is no model call. Hive then posts one comment carrying `<!-- hive:rfc-existing-coverage -->`. The comment lists the best matches. Each match links to Settings with the search set to its key (the link above, built from `dashboard.public_url`) and to a docs search for the key. Hive finds the marker before posting, so it never comments twice, including after a restart. The check only comments: it never adds labels, closes issues, or decides anything.

| Key | Default | Meaning |
|---|---|---|
| `issues.rfc_existing_check.enabled` | `false` | Turn the check on. |
| `issues.rfc_existing_check.post_when_nothing_found` | `false` | Also post a one-time "Nothing found" comment when no setting matches. |
| `issues.rfc_existing_check.labels` | `[rfc, enhancement, kind/feature]` | Labels that mark an issue as an RFC or feature request. Matching ignores case. |
| `issues.rfc_existing_check.max_matches` | `5` | Most settings listed in one comment. |
| `issues.rfc_existing_check.max_age` | `168h` | Skip issues opened longer ago than this, so turning the check on does not comment on the backlog. |

## General

Hive-wide basics: the hive ID, the ACMM maturity level, how often the governor evaluates the hive, the fleet-wide default for explain mode, whether agent-created PRs and issues carry an attribution trailer, and whether agent footers are written as plain text without the emoji (`project.plain_text_agent_footer`; new agent sessions pick it up at launch, no restart). **Write contributor issues for the weakest model contributors use** turns on [`issues.write_for_floor_tier`](agent-configuration.md#writing-issues-for-the-weakest-model-contributors-use-issueswrite_for_floor_tier) (default off): the agents that file work items for contributors are shown the models contributors ran in the last 30 days, with run counts and rates, and asked to write each issue so the weakest of them can finish it on the first try, and the issue relay adds a marker naming those models to each new work item and a short note when it lacks file references, tests or an out-of-scope section. The relay always files the issue. It changes how issues are written, never who may take one. Under the switch, whether it is on or off, a reminder says the resident agents that write issues should run stronger models than your contributors and lists those agents with the backend and model each runs now. The **Eval loop pacing** block sets the eval-interval cap, the webhook-healthy interval, the conserve-mode multiplier, how often optional sweeps run and the provider spend-limit probe interval; a saved change applies from the next eval cycle. It also shows, read-only, whether the mode thresholds are pack-seeded or operator-owned.

- ACMM levels and the agents each level runs: [ACMM levels](agent-configuration.md#acmm-levels-agent-rosters-as-packs).
- Explain mode: [Explain mode](agent-configuration.md#explain-mode-debugging-agent-behaviour).
- Every configuration block and notable field: [Hive operator reference](operator-reference.md#configuration-blocks).

## Thresholds

**Settings → Thresholds** sets the issue and PR counts that move the governor between modes, and how those thresholds scale as the hive manages more repos (`governor.modes.*.threshold`). See [Governor mode thresholds](governor-thresholds.md).

## Labels

Which labels hold, require, or route work, the label the merger queue applies to queue a PR for auto-merge (applies after a restart), the reporter-trust rules for outside PRs, and when a contributor PR stuck at 071 or an adoption-stalled 085 counts as abandoned (`governor.labels.stage.abandon_after`, and `abandon_after_trusted`, a longer threshold for trusted contributors) and in which repositories the hive may close it (`abandon_close_repos`, ACMM L6 only; see [Abandoned contributor PRs](labels-and-control-signals/stage-labels.md#abandoned-contributor-prs-the-idle-clock)), and the opt-in timer that lets the hive take over a person's idle, sent-back PR in the repositories you list (`governor.labels.stage.adoption.person_after`, `person_grace`, `person_repos`, `person_human_repos`, ACMM L6 only; see [A person's idle PR](labels-and-control-signals/stage-labels.md#a-persons-idle-pr-the-opt-in-takeover-timer)). See [Labels and control signals](labels-and-control-signals.md) and [Label policy](agent-configuration.md#label-policy-which-issues-agents-may-work).

## Repos

Each repository row shows **Depends-on after merge**: the base-branch workflows that must succeed before a dependent PR is released. Set `repos.<key>.dependencies.wait_for_base_checks` in `hive.yaml`; the default is an empty list. See the [Depends-on hold and configuration example](labels-and-control-signals/reference.md#blocked).

**Settings → Repos** lists the repos the hive manages. **Kick prompt list caps** on the same tab sets how many issues and PRs are listed in one kick (`governor.kick_limits`); see the `governor.kick_limits` row of the [notable fields](operator-reference.md#notable-fields).

To quiet one repository without stopping the hive, open **Projects** and use the repository card's **⏸ pause** button (owner role only); **▶ resume** on the same card brings it back. A pause writes `project.paused_repos` and records who paused the repo, when and why. The file-level equivalent is the `project.paused_repos` list in `hive.yaml`; see [Per-repo agent pause](repo-pause.md).

To add a repository to an existing hive, open its dashboard and choose
**Settings → Repos**, or use the gear on **Projects**. Enter `org/repo` or the
GitHub URL for the hive's forge and choose **+ Add**. If the GitHub App needs
access, follow **Manage App access**, then choose **Re-check & add**. Choose
**Save & close** to apply the monitored list. Adding a repository from a
different organization migrates the hive to that organization. To request
a *new* hosted hive instead, use
[Request a hosted hive for a repo](hosted-hub.md#2-request-a-hosted-hive-for-a-repo).

The same tab has a **Parent auto-close** card (owner only, `repos.<key>.parent_autoclose`): per monitored repo, choose "Close finished parents (default)", "Also close epics and holds", "Also close trackers whose work is done" or "Never auto-close parents". It shows the effective value for each repo, applies on save without a restart, and is audited. A parent a person reopened is never re-closed, and issues marked as tracking issues are never auto-closed. See [stage-labels](labels-and-control-signals/stage-labels.md#decomposed-parents--closed-by-their-children-never-stalled). When the hive will not close a finished parent by itself, the Activity Monitor row asks "All N child issues are closed. Close this tracker?" with **Close as completed** first. The row does not ask while a worker holds the parent, a pull request for it is in progress, or an open pull request covers it; the question returns when that work ends. A parent carrying the `consolidate` marker, which the hive does not close on the general all-children-closed rule, is closed when a merged pull request closed every child.

### Open PRs per repo

Each repo row has an **open PRs** select (`project.repo_policies[].open_prs`). The repo card on **Projects** has the same select next to its **auto-merge** switch. It works at every ACMM level, and a change saves at once, without **Save & close**.

| Mode | YAML | What agents may do in the repo |
|---|---|---|
| **On** (default) | unset, or `on` | Open pull requests as usual. |
| **Workflow only** | `workflow_only` | Open a pull request only for a workflow hand-off (`workflow.dispatch`) the hive delivered to that agent. The agent's own cadence work, such as coverage gaps and test hardening, may analyse and file issues but opens no PR. |
| **Off** | `off` | Analyse, comment and file issues. No agent opens a pull request. |

```yaml
project:
  repo_policies:
    - repo: docs
      open_prs: workflow_only
```

- `project.open_prs: false` (env `PROJECT_OPEN_PRS`) still wins: every repo is then off, whatever its own mode.
- The mode is enforced where agent PRs open, not only in the prompt: the `hive-open-pr` relay, the forge relay for non-GitHub repos, the sandbox PR path and the sidecar callback all refuse a PR the mode forbids. The request result says why, and the refusal is audited as `agent_write_refused` with `gate=open-prs`.
- For **Workflow only**, the hive decides whether a PR comes from a workflow hand-off by its own records of the hand-off kicks it planned and delivered, never by the PR's title, body or branch name:
  - A `hive-open-pr` request must name the handed-off issue (`--issues <n>`, which the hand-off kick tells the agent to pass). The hand-off must have gone to that agent for that repo within the last 8 hours, and must not yet be settled (its deliverable has not shown up, and it was not marked as not started). A request that names no issue, or another issue, is refused, so the same agent's cadence PRs stay off.
  - A sandboxed kick may push and open its PR only when its kick text is exactly a hand-off kick the hive planned for that agent and repo.
  - A hand-off of a pull-request item (rather than an issue) cannot open a new PR through `hive-open-pr` in a **Workflow only** repo.
- The sidecar callback is served by the hive process, so it sees those records too: a create that names an agent holding a live planned hand-off for the repo is allowed in a **Workflow only** repo, and any other create is refused.
- Who can trigger a hand-off matters: a hand-off is planned when an item enters a workflow state, so anyone who can move items into that state can cause the hive to hand work to the profile's agent.
- Each kick tells the agent about a limited repo: "PRs are off for `<repo>`" or "only workflow hand-off PRs".
- A workflow profile that opens a PR resolves to no agent in an **Off** repo.
- Narrowing the mode needs repo write or the owner role. Widening it needs a verified owner, as for switching auto-merge back on. Switching back to **On** is stored as `open_prs: on`, so it also outranks a seed `hive.yaml` that says otherwise.
- Pushing more commits to a PR that is already open is not opening a PR, and the mode does not stop it.

### Ignore paths per repo

Each repo row also has an **Ignore paths** box (`project.repo_policies[].ignore_paths`, [#21574](https://github.com/hivecommons/hive/issues/21574)). It lists, one gitignore-style pattern per line, paths the hive treats as out of scope in that repository even though the repository is watched. The default is empty, and an empty box means every path is in scope; nothing changes for a repo that does not set it. Out of scope means lanes skip working on those paths; it never hides a file from review. A PR that also touches an in-scope path is reviewed in full, with its ignored-path files marked `path_ignored` in the reviewer's snapshot so the reviewer knows the lanes skipped them ([#22244](https://github.com/hivecommons/hive/issues/22244)).

```yaml
project:
  repo_policies:
    - repo: org/flux
      ignore_paths:
        - clusters/*/apps/personal-*/**   # operator's side projects
        - apps/sandbox/**
```

What the list does:

- **Listing and context.** Ignored paths are dropped from the review-preflight rule-document tree, the prior-art code index, and the kick's per-repo out-of-scope block, so a lane does not read or cite them.
- **Issues.** A finding whose *only* cited paths are ignored is not filed. A finding citing no files, or any single in-scope file, is filed as before.
- **PRs.** `hive-open-pr` refuses a request whose entire diff is ignored, naming the paths. A PR that also touches an in-scope path opens normally, so the list never changes an agent's claim or merge eligibility for real work. An unreadable diff is not a refusal.
- **Review.** The list never narrows review ([#22244](https://github.com/hivecommons/hive/issues/22244)): a mixed PR's reviewer snapshot lists every changed file, with ignored ones marked `path_ignored`, and the dependency preflight checks the whole diff, so a file under an ignored glob cannot reach merge unseen.
- **Agents** are told in their kick that the paths are out of scope: do not scan, refactor, or file issues or PRs about them. The one exception is reviewing a pull request: a changed file under these paths is still part of the PR and must be reviewed.

Syntax and safeguards:

| Pattern | Matches |
|---|---|
| `personal-*` | that name at any depth, and everything below a directory match |
| `apps/sandbox/**` | the path relative to the repo root; `**` crosses directories |
| `/vendor` | only the root `vendor` (a leading `/` anchors) |
| `generated/` | a directory and everything below it |
| `src/file?.go` | `?` is one character; `*` and `?` never cross `/` |

- `.github/**` and root metadata (`README*`, `LICENSE*`, `SECURITY*`, `CODEOWNERS`, `CONTRIBUTING*`, `GOVERNANCE*`, `OWNERS`, `.gitignore`, `.gitattributes`, …) are **never** ignored, whatever the pattern says.
- Overbroad patterns (`**`, `*`, `/`, `**/*`, …) and negation (`!pattern`) are refused at load and at save, with an error naming the entry.
- The first time a pattern skips a path in a repo, the hive logs one line (`repo path ignore list: pattern is skipping out-of-scope paths`) naming the repo, the pattern and that first path. Later hits on the same pattern are not logged, so the line does not repeat per file or per kick; it appears again only after a restart.

Sparse checkout (opt-in, [#22190](https://github.com/hivecommons/hive/issues/22190)): the `sparse_checkout_ignore_paths` key on a repo policy row makes agent checkouts of that repo leave the ignored paths out of the working tree, so agents spend no tokens reading them. The default is off (unset or `false`).

```yaml
project:
  repo_policies:
    - repo: org/flux
      ignore_paths:
        - apps/sandbox/**
      sparse_checkout_ignore_paths: true
```

With the key on:

- The checkout uses non-cone sparse-checkout patterns: everything, minus one exclusion per ignore path, plus re-includes for `.github/` and the root metadata above, so the checkout and the ignore list agree on what is in scope. The ignore paths are the full list every other consumer uses: `ignore_paths` plus the repo's committed `.hiveignore` (below), so a repo with only a `.hiveignore` gets a sparse checkout too. The key itself must still be set on the repo row; a `.hiveignore` alone does not turn sparse checkout on.
- `ci-maintainer` and any test lane (a lane whose name or role contains the word `test`, `tests` or `tester`) always keep a full checkout, because CI and test runs may need the whole tree. A checkout made for no named agent stays full too.
- Review checkouts always stay full ([#22388](https://github.com/hivecommons/hive/issues/22388)): a kick that checks out a pull request head to review it gets the whole tree, because a changed file under an ignored path is still part of the PR and must be reviewed.
- A repo with no ignore paths, or with a list that fails validation, keeps a full checkout whatever the key says.

A change saves at once and applies on the next listing or kick, without a restart.

A repository can also commit a `.hiveignore` file at its root ([#22189](https://github.com/hivecommons/hive/issues/22189)). The hive reads it from the default branch, using the same syntax as above: one gitignore-style pattern per line, with blank lines and `#` comments skipped. Its patterns are added to `ignore_paths` as a union, so neither source can remove the other's entries. Each line goes through the same validation as the config list; an invalid line is logged and skipped, and the rest of the file still applies. The read is cached for 10 minutes, so a commit to the file takes effect within that window. A missing or empty file, or one that cannot be read, adds nothing, and only `ignore_paths` applies. The repo row lists the file's patterns under the **Ignore paths** box as read-only; change them by committing to the file.

## Budget

**Settings → Budget** sets the token budget and its rolling period, optional dollar and coin caps, the percentage at which the governor enters budget-critical mode, per-agent exemptions, and the model lock that stops automatic model downgrades. See [Governor cadence and budget](operator-reference.md#governor-cadence-and-budget) and [Token collection and usage tracking](token-tracking.md).

## Notifications

The one-way ntfy, Discord, and Slack webhook destinations, which hive events are sent to them, the Discord hub webhooks, and the GitHub activity feed. See [Notifications](notifications.md#configuration). Two-way chat bots live on the Channels tab.

The tab also carries **Operator PR notices** (`notifications.pr_events`, off by default), the settings panel for operator notices about pull request progress (see [PR events](notifications.md#pr-events)). It has four parts:

- **Hive-wide settings (owner only).** The on/off switch for the whole hive, the settle window in seconds (a stage must hold that long before its notice goes out; `-1` sends immediately), the burst threshold and burst period (how many notices one channel may receive in the window before the rest are summarised; `-1` disables coalescing), and the allowed channels. Operators may only choose from the allowed channels, and none checked means every configured channel is allowed. Saving writes `notifications.pr_events` and re-syncs the managed `dashboard-notify-pr-*` hooks. Everyone else sees a note that the owner controls these values.
- **My PR notifications (read-write and above).** One row per event — PR merged, PR closed without merging, PR sent back, PR stalled, PR needs a decision, PR ready for a human merge — with its own channel checkboxes, an email-digest opt-in, and comma-separated repo (`owner/repo`), stage, and author-login filters plus author-kind checkboxes (person, clanker, hive). **Copy to all events** copies one row's channels, filters and digest choice to every other row without changing which events are enabled. The list reads **no filters = only PRs I watch**: a PR you watch always notifies you for the events you enable, while an unwatched PR notifies you only when it matches a filter. Saving is per-operator (`PUT /api/notifications/pr-prefs`); the record is always the caller's own, and saving the settings the API just returned sends back the same values.
- **Watched PRs.** The PRs you follow, as `owner/repo#number`, each with **Unwatch** (read-write and above). Watching and unwatching use `/api/pr-follow`.
- **Recent PR notices.** The newest `notify_pr_sent` and `notify_pr_suppressed` rows from the audit log (last seven days), showing the PR, event, channel, and whether the notice was sent or suppressed and with which reason (`settle`, `dedupe`, `rate_limit`, `scope`, `channel_disabled`, `delivery_unknown`, `send_failed`). The list needs the read-write role because the audit API does.

## Channels

Every inbound surface that can start or steer agent work from outside the dashboard, grouped by surface. Saves go through the owner-only `PUT /api/config/channels` endpoint, which validates the whole body against a copy of the live config and applies nothing on a 400. Secrets are write-only: a configured field shows a masked value, leaving it untouched keeps the stored secret, and saving an empty value clears it.

- **GitHub @-mentions** — `github.mentions.*`: enable, poll interval (Go duration or seconds, at most 24h), default agent, summoner logins (validated as GitHub logins), minimum dashboard role, ack reaction, per-user/per-repo/per-thread limits, and optional webhook acceleration. Below the fields the tab lists which agents are currently mention-eligible (enabled, converse on, a `mention` channel, governor-kicked) and deep-links every agent name to its own Channels tab, where the per-agent `channels` list is edited. Saving hot-reloads the mention poller.
- **GitHub Actions trigger** — `github.actions.*`: enable, allowed commands (a closed vocabulary: `status`, `review`, `kick`), allow-apply, source label, trusted comment authors, the author→login identity map, and OIDC dispatch (audience, JWKS URL, max skew). See [GitHub Actions trigger](github-actions-trigger.md#hive-configuration). Hot-reloads with the mention runtime.
- **Chat surfaces** — the two-way Discord bot (`notifications.discord.bot_token`, `channel_id`, `allowed_users`) and the Slack, Matrix, Telegram and Microsoft Teams bots (`notifications.<surface>.*`). An enabled bot must carry its credentials or the save is rejected. Bots connect at startup, so these apply after a restart.
- **Dashboard chat** — read-only status. The chat panel has no server-side settings of their own; who may post comes from `dashboard.authorized_users` on the Security tab and each agent's converse flag. See [Dashboard chat](dashboard-chat.md).
- **Escalation & on-call** — `escalation.email.*` (SMTP host/port/credentials, from, recipients, digest recipients and time) and `escalation.push.*` (minimum severity, ntfy, Pushover, PagerDuty). Saving rebuilds the escalation dispatcher's sinks. The breaker thresholds stay on the Health tab.
- **Admin MCP** — status of the `/api/admin/mcp` endpoint, which is always registered, and the owner's **Allow admin MCP writes** switch (`admin_mcp.writes_enabled`). The switch turns the endpoint's write tools on or off with no restart, and turning it off refuses pending confirmations. Once used it overrides `HIVE_ADMIN_MCP_ENABLE_WRITES` in both directions; until then that variable on the hive process decides, and the tab says which one is in effect. **Use environment default** (shown while the switch is in effect) clears the key so the variable, or the default (off), decides again. Each change is audited as `config_admin_mcp_writes`. The stdio `hive-admin-mcp` binary is not affected; it keeps its own variable. See [Admin MCP](admin-mcp.md#writes).

## Health

**Settings → Health** holds the escalation breaker, which hands an agent's work to a human after a set number of consecutive red attempts, and the agent self-healing watchdog. See [Agent Self-Healing Watchdog](agent-watchdog.md#configuration).

## Sensing

**Settings → Sensing** sets how long a rate-limit alert stays active and how long an agent is paused after a rate limit is detected. The rate-limit graph patterns (`governor.sensing.login_patterns`, `gh_rate_patterns` and `cli_exclude_patterns`) have no dashboard control; set them in `hive.yaml`.

## Logging

**Settings → Logging** controls when rolling log files rotate, how long rotated files are kept, the log level and whether rotated files are compressed. The log directory is read-only at runtime and has no dashboard control: change `governor.logging.dir` in `hive.yaml`.

## Security and Access

**Settings → Security** holds input/output scanning, the agent sandbox runner, and suspicious-activity alerts. See [ioscan](ioscan.md), [Credential-free sandbox isolation](sandbox-isolation.md), [Suspicious-activity alerts](operator-reference.md#suspicious-activity-alerts-sentinel), and the [Security Model](security-model.md).

On the same tab, "Advanced sandbox: default image and Job settings", then "Job scheduling, resources, preflight, setup and GitHub read relay", holds the hive-wide Kubernetes Job defaults: node selector, resource limits and requests (including device resources such as `ibm.com/spyre_pf`), tolerations, image pull secret names, schedule timeout, the node preflight commands and timeouts (`agent_sandbox.preflight`), the workspace setup step (`agent_sandbox.setup`: setup commands and health checks run in the checked-out workspace after the preflight and before the agent, and their two timeouts), and the GitHub read relay (`agent_sandbox.job.github_read_proxy`, on by default once a listen address and endpoint are set; uncheck it to opt out; applied when hive restarts). Maps take one `key=value` per line and tolerations one taint per line. See [Setting up a sandbox from the dashboard](sandbox-isolation.md#setting-up-a-sandbox-from-the-dashboard).

## Features

**Settings → Features** holds optional capabilities, each off or inert until you turn it on. Where a feature has its own guide, its **?** mark opens that guide:

- Retro loop: [Retro lane](retro-lane.md).
- Formal verification: [Formal verification](formal-verification.md).
- Audit publication: [Audit campaign](audit-campaign.md#publication).
- Token mint: [Token mint](token-mint.md).
- Spek stage runner: [Spektacular](spektacular.md).
- Auto-merge: [App self-merge sweep](operator-reference.md#app-self-merge-sweep-auto_merge), [Trusted bot authors](hive-merge.md#trusted-bot-authors), [Trusted-author auto-merge](hive-merge.md#trusted-author-auto-merge), and the per-repository merge policy (`auto_merge.require_current_base`, `auto_merge.squash_only`, `auto_merge.human_merge_paths`, `auto_merge.human_merge_pin_only`, `auto_merge.human_merge_owner_approval`), and [branch promotions](hive-merge.md#branch-promotion-pull-requests) (`auto_merge.promotions`; the target inherits the source's review guarantee, and admins or bypass actors who can push to the source without a pull request reach the target too).
- Review gate: [Review swarm](review-swarm.md#configuration), [Blocking line and backlog](review-swarm.md#blocking-line-reviewseverity-reviewbacklog), [external review bot threads](review-bot-threads.md), [reviewer autoscale](review-swarm.md#reviewer-autoscale-reviewreviewersautoscale), and [scanner autoscale](review-swarm.md#scanner-autoscale-scannerautoscale) (Review Gate → Reviewers *Scale reviewers with the backlog*, and Review Gate → Scanner lane *Scale scanners with the backlog*; owner only).
- Trajectory review: [Trajectory-Review Lane](trajectory-review.md#configuration).
- Reviewer-stated rules: [Reviewer-stated rules from review feedback](review-feedback-rules.md#settings). A card under Review (owner only, `review_feedback.rules.*`) turns capture on or off, picks whose rules are recorded at once, adds phrases that count, and switches built-in signals off; each control shows its default and where the current value comes from.
- Linear agent: [Linear agent integration](linear-agent.md).
- Upstream watch: [Upstream watch](upstream-watch.md#configuration).
- Chat config assist: [Hive Chat](dashboard.md#hive-chat). A card under Chat (owner only, `chat.config_assist.*`) turns on model-proposed, owner-confirmed config changes in Hive Chat (off by default) and picks the model for the proposal turn; an empty model falls back to `chat.grounded_answers.model`, then the reviewer model. Other roles see an owner-only note instead of the controls.
- Ask Hive: [Ask AI help](ask-ai-help.md). On by default on a hosted hive (hub mode), off by default on a self-hosted hive; switching it off saves `ask.enabled: false`.

The other features on this tab (OpenTelemetry export, external execution, auto-plan, issue claims, PR follow-up, long-running runs, provider rotation, merge recommendations, convergence rollout, stall replan, and question auto-close) are explained by their **?** tooltips, and their configuration keys are listed in the [Hive operator reference](operator-reference.md#configuration-blocks).

## Knowledge

**Settings → Knowledge** sets whether the public read-only knowledge MCP endpoint is on, the knowledge pipeline, and the external knowledge connectors. The **Knowledge pipeline** block opens with the **Mid-task advisor for sidecar runtimes** switch (`knowledge.sidecar_advise`, off by default, applies at once, needs `knowledge.advisor` set in `hive.yaml`; see [Sidecar runtimes](agent-knowledge-and-memory.md#sidecar-runtimes-knowledgesidecar_advise)), then sets the bead synthesizer (schedule, target layer, minimum confidence, per-cycle fact and GitHub API caps, bead retention), scheduled curator promotion (schedule, threshold, source and target layers), repository code maps (schedule, layer, size cap) and the kick primer's fact and byte caps. Turning the bead synthesizer on or off applies at once; the other pipeline settings apply after a restart, and 0 or empty restores the default. The engine, the vault paths and the primer merge strategy are shown read-only because they are set in `hive.yaml`. The repositories to map (`knowledge.code_maps.repos`) and the primer priority list (`knowledge.primer.priority`) have no dashboard control; set them in `hive.yaml`. See [Knowledge curator](knowledge-curator.md) and [Knowledge connectors](knowledge-connectors.md).

## Meeting attendee

**Settings → Meeting attendee** sets the persona hive attends meetings as (Betty by default): pick a preset or edit its name, display name, aliases, pronouns, voice type, language, accent, Kokoro voice, humor and intro (with a live preview and a **Play sample** button; clicking a preset card also plays that persona's introduction in its own voice, see [Hearing a preset](meetings.md#hearing-a-preset)), set how often she answers room questions unprompted, and see the address people invite her with. Owner or read-write. Changes apply after a restart. See [Meeting attendee settings](meetings.md#meeting-attendee-settings).

## Advisory

**Settings → Advisory** sets how many advisory findings are shown, how often they refresh, and when a finding counts as stale. See [Advisory](advisory.md) and [Advisory staleness](advisory-staleness.md).

## Work Source

**Settings → Work Source** sets where Hive reads its work from (GitHub Issues, GitHub Projects, Linear, or Jira) and each source's credentials and filters. See [Work sources](work-sources.md).

## Hub

**Settings → Hub** holds the link between this hive and its hub: hub registration, public listing, heartbeat identifiers, automatic updates, public snapshots, and the contributor queue that relays draw work from.

- Hub registration: [Registering spokes to your hub](hub-deployment.md#registering-spokes-to-your-hub).
- Heartbeat identifiers: [Withholding heartbeat identifiers](telemetry.md#withholding-heartbeat-identifiers).
- Snapshots: [Public snapshots](snapshots.md).
- Contributors: [ClankeR contributor relay](contributor-relay.md) and [Contributor trust tiers and delegated agent roles](contributor-trust-and-roles.md).

The **Hub settings** block at the bottom of the tab sets explicit task acceptance, the already-done label and hold, contributor wall retention, the contributor announcement (text, level, expiry), the snapshot rebuild interval, the self-upgrade drain timeout, the task-status push loop, the NPS prompt, the priority items (`hub.priority_items`: the three switches, the roles whose stars count, the label rules and the starvation guard), the rework push-key lending (`hub.contribute_fix_lent_push` and its lowest tier) and the per-task push-token mint scope (`hub.contribute_token_repo_scope`: `task`, `task_and_fix_repo` or `all_managed`, applying to the next assignment; `all_managed` is intersected with each relay's acknowledged repository scope, so a narrowed relay is never handed more than it acknowledged). They save with the rest of the tab; 0 or empty restores the default. The priority items differ in two places: an emptied list restores the default, and the starvation guard box takes 0 as a real value (every priority item first) while an emptied box changes nothing. The upgrade drain timeout and task-status push apply after a restart. While a self-upgrade is draining, the spoke reports the kicks it is waiting on and the time left in every heartbeat, so the hub holds the upgrade instead of abandoning it as orphaned; the hub timeline and stuck-upgrade alert show the drain. The cluster ID and hive type are shown read-only because hub provisioning writes them, as are the deprecated `contribute_already_done_unverified_hold_days` and `contribute_close_already_done` keys and the announcement ID the dashboard mints. The hub-only provision-request Discord webhook and NPS relay pull secret are write-only: the tab shows only whether each is set.

## Model Gateways

**Settings → Model Gateways** lists the OpenAI-compatible gateways (LiteLLM, OpenRouter, vLLM, and others) agents send inference through, and their keys. See [Configure model gateways and keys](hosted-hub.md#configure-model-gateways-and-keys).

## Appearance

**Menu view** at the top of the tab is your own view level (Beginner, Intermediate, Advanced): how many sections the left menu and the dashboard show you. It applies at once and is kept with your account, so every browser you sign in with shows the same menu.

**Settings → Appearance** sets the dashboard's look, stored under `dashboard.theme_overrides`: a background image (URL, opacity, position, size, attachment), the UI and monospace fonts, CSS token overrides, light-mode token overrides and custom CSS. See [Appearance themes](dashboard.md#appearance-themes).

## Skins

**Settings → Skins** (RFC #22969, moved from Appearance) is the look layer's
tab: the **Gallery** (every built-in, installed and saved skin, with hover
preview and one-click apply), per-device **Layouts**, the owner-only **Policy**
(`viewer_choice`, `allowed_sources`, `min_tier`, `channel`, `auto_update`) and
**Advanced** (library import, export, saved document management, the authoring
contract) sections. Non-owners see the Gallery alone. A `?skin=<ref>` URL
parameter tries a skin on for one tab; the try-on bar's **Copy skin link**
shares that URL, and the topbar palette button stays the one-click switcher.

The same tab carries **Skin Studio** (RFC #22969): a no-code editor for a whole skin document. It edits colours, fonts, density, corners, shadows, motion, text scale, section order and hidden sections per device, widget choices and chart style, with live phone and desktop previews. Save, duplicate, reset and export produce a validated `.hiveskin.json`; every change is checked server side and any problem is shown as a stable code with one plain sentence and a suggested fix. **Author with your own agent** hands a bounded prompt contract to Bob, Claude, Copilot or Antigravity and accepts the JSON back by paste or file; Hive validates it, shows a diff against the saved skin and applies it only on confirmation. No network service is contacted. The topbar palette button is the one-click switcher; a choice follows the person across devices, and a per-device choice is available from Studio.

## Agents

**Settings → Agents** lists the managed agents (click a name to open that agent's settings tabs, described under [Agent: General](#agent-general) and below) and the **Backend placement policy**, which restricts the CLI or inference backends agents may use. Deny wins over allow, and an empty allow list permits every supported backend. To pause or resume an agent, use the **⏸ pause** / **▶ resume** button on its card on the **Agents** page; that is the dashboard control for `agents.<name>.paused`. See [Agent Configuration](agent-configuration.md).

## Workflows

**Settings → Workflows** holds the workflow library: the workflows this hive can run for its repos. Each control's **?** tooltip explains it.

## Inbox

**Settings → Inbox** holds the settings for the [Inbox](dashboard-sections.md#inbox) section. See [Input methods and the Inbox](inbox-input-methods.md) and [Inbox and voice sources](inbox-voice-sources.md).

## Project Observability

**Settings → Project Observability** sets targets for the managed project's telemetry and operations agents. Platforms are referenced by name only (an endpoint environment variable and a credential secret reference); literal URLs, tokens and API keys are refused. Hive's own OpenTelemetry export is set elsewhere. See [How to opt in](telemetry.md#how-to-opt-in-governorproject_observability).

## Meetings

**Settings → Meetings** holds the connections Hive uses to join meetings: the Vexa tenant key and, for Discord, the bot token and the transcription and speech tokens. The tab shows only whether each secret is set. See [Meetings](meetings.md).

## Forge App

**Settings → Forge App** shows the GitHub App (or other forge app) this hive authenticates as, the per-app key files it holds, and the GitHub API budget. See [GitHub App setup](github-app-setup.md) and [GitHub API budget governor](operator-reference/sweeps-and-operations.md#github-api-budget-governor).

## Bob

**Settings → Bob** holds the hive-wide API key for the IBM Bob CLI backend (agents that use bob cannot start without it) and the Bob session prefix. See [Tagging Bob sessions for Bobalytics](backend-support-tiers.md#tagging-bob-sessions-for-bobalytics).

## Variables

**Settings → Variables** holds named variables that agents' prompt templates can use: each has a name, a type, a scope, and a value or an environment variable, with an optional default.

## Dashboard

**Settings → Dashboard** holds the settings for the dashboard itself (`dashboard.*`): its port and agent poll interval, the Experiment Lab, whether the header also shows the usage gauge, hub-proxied auth, GitHub sign-in, Sessions, the dashboard auth token, the access allowlist, and the issue bands.

**GitHub sign-in** (`dashboard.github_sign_in`, on by default) offers the "Sign in with GitHub" device flow on the login page. Turn it off on a hive whose people all sign in through the hub: the login page then shows a "Sign in through the hub" link instead, `/api/gh-user-auth/start` and `/api/gh-user-auth/poll` refuse, and `hivectl login` to this hive stops working. The change applies without a restart. The link points at `dashboard.hub_sign_in_url`, else the `HIVE_HUB_URL` environment variable, else `hub.url`, and needs `hive_id`; the toggle shows the link it will use. When the hive cannot build one, the toggle is disabled and the server refuses to save it off, because the login page would then offer no way to sign in and lock everyone out, the owner included.

**Inception (spek) sessions** (`dashboard.sessions.enabled`, on by default) turns on the [Inception (spek)](dashboard-sections.md#inception-spek) section, named shared CLI-agent terminals inside the dashboard that open in the hive's shared spek workspace, which replaced the removed Inception wizard. Set it to false to hide the section. The `HIVE_SESSIONS_ENABLED` environment variable, when set, overrides the switch, and the dialog says so. Beside it are the three limits, `dashboard.sessions.max_sessions`, `dashboard.sessions.max_per_user` and `dashboard.sessions.idle_ttl_hours`; 0 keeps the built-in default (12, 4 and 72), and `HIVE_SESSIONS_MAX`, `HIVE_SESSIONS_MAX_PER_USER` and `HIVE_SESSIONS_IDLE_TTL_HOURS` override them. **Answer the CLI startup screens** (`dashboard.sessions.autostart`, on by default) lets the hive take a starting session's CLI through its startup screens (first-run notice, trust for the session's folder, onboarding) to its input prompt, so the first request runs without a person; it never answers a permission prompt and never signs in, and `HIVE_SESSIONS_AUTOSTART` overrides the switch. **Session publish** (`dashboard.sessions.publish`, off by default, set in hive.yaml) opts the hive in to publishing a session's work on its behalf: only the session's own `hive-session/<id>` branch, never forced, and only issues in the session's own workspace repository, for the session's owner or a read-write user who may use it; the session itself still holds no hive credential, and `HIVE_SESSIONS_PUBLISH` overrides the switch. The same switch also lets a signed-in owner or read-write user start an RFC from Hive News, filed in any managed repository that is not paused (see [Starting an RFC from Hive News](rfc-process.md#starting-an-rfc-from-hive-news)). The dashboard publish action is narrower: only the session's creator may use it (see [Publishing from a session](api-reference/sessions.md#publishing-from-a-session)). See the [Sessions API](api-reference/sessions.md).

**Publish specs from sessions** (`dashboard.sessions.publish`, off by default) is the owner's opt-in for the Inception (spek) **Publish spec…** action. On, the creator of a session can ask the hive to file that session's RFC and child issues in the session's own workspace repository, and push only the session's own `hive-session/<id>` branch (never forced), with the hive's GitHub credential. The session itself never receives a credential, and who may publish and where is unchanged (see [Publishing from a session](api-reference/sessions.md#publishing-from-a-session)). The switch also covers [starting an RFC from Hive News](rfc-process.md#starting-an-rfc-from-hive-news): a signed-in owner or read-write user picks one story or several and files the RFC in any managed repository that is not paused. Only an owner can change it; the change is audited as `config_dashboard_settings` with `sessions.publish` and applies to the next publish without a restart. The switch shows the saved value and the note beside it the effective value and its source. When `HIVE_SESSIONS_PUBLISH` is set it decides, the note says so, and a saved value takes effect only once the variable is unset. The admin MCP changes it with `sessions.publish`.

**Model effectiveness rank** sets the minimum sample before Governor > PRs by model and Operations > Most effective models rank a model, or a model at one reasoning effort: `dashboard.effective_models.min_merged_prs` (default 5) and `dashboard.effective_models.min_runs` (default 0, no minimum). A row under either minimum is listed under "Not enough data yet". 0 keeps the default, and `HIVE_CONTRIBUTE_EFFECTIVE_MODELS_MIN_PRS` and `HIVE_CONTRIBUTE_EFFECTIVE_MODELS_MIN_RUNS` set the default when no value is saved. Hive-agent pull requests never have contributor runs, so a minimum number of runs leaves their rows unranked.

**Forager launch button on the contributor page (alpha)** (`dashboard.forager_launch`, off by default) adds the alpha **Use Forager in your browser** section to the Onboarding tab of `/contribute`: a **Launch in browser** button that opens an installed Forager at this hive, and the steps to install Forager; the terminal commands stay below it under **Or use a terminal**. The link names only the hive and joins, agrees to and starts nothing. Off, for new hives and for hives that update, the contributor page is unchanged. Only an owner can change it, here or with the admin MCP operation `dashboard.forager_launch`; both read and write the same saved value, the change is audited as `config_dashboard_settings` with `forager_launch`, and the page follows on its next load without a restart. **Do not turn it on yet.** Forager's install command, `curl -fsSL https://raw.githubusercontent.com/hivecommons/forager/main/scripts/install.sh | bash`, uses the latest full Forager release and skips pre-releases. Forager pre-releases now carry `forager-web`, but the installer cannot install it until a full release with `forager-web` is published. See [the contributor relay guide](contributor-relay.md#admin-configuring-the-queue-governor-config--hub).

**Also show the usage gauge in the header** (`dashboard.subscription_gauge_header`, off by default) adds a small fuel-dial chip to the header on every page, showing how much is left in the limit closest to running out across the plans the hive's agents spend (Claude, Copilot and others). The full gauge, with a row per provider, is on the Overview by default for write-tier viewers (the owner, merger and read-write) and can be hidden there from the Overview settings. Both show the measurements hive already makes; only write-tier viewers see them; and they show the providers' plans, not the hive's token budget. See [Usage gauge](dashboard.md#usage-gauge).

## Compliance

**Settings → Compliance** shows how your configuration maps to SOC 2, FedRAMP, and ISO 27001 controls. See [The Settings → Compliance tab](compliance.md#the-settings--compliance-tab).

## Agent: General

Open **Settings → Agents**, click the agent's name, then choose **General** to set one agent's identity, engine, model, and behaviour: name, role, kick template, operating mode, sandbox, CLI pin, caveman, Jev, and explain modes, and the repos and keywords it works on. See [Agent Configuration](agent-configuration.md#anatomy-of-an-agent).

"Sandbox settings: image, runtime and Job" also has the agent's own Job scheduling (node selector, resource limits and requests, tolerations, image pull secrets, schedule timeout) and "Node preflight" with an override switch: off inherits `agent_sandbox.preflight`, on uses this agent's list, and an empty list turns preflight off for it. "Workspace setup" works the same way with "Use this agent's own setup" (`sandbox.setup`; empty lists turn it off). "In effect for this agent" shows each resolved value, including the preflight and the setup step, and whether it comes from this agent or from `agent_sandbox` defaults, and warns when the agent's own Job block hides hive-wide scheduling fields. See [Setting up a sandbox from the dashboard](sandbox-isolation.md#setting-up-a-sandbox-from-the-dashboard).

## Agent: Pipeline

Open **Settings → Agents**, click the agent's name, then choose **Pipeline** to see the deterministic pre-kick pipeline stages that run for this agent before the model is invoked. Turn a stage off to skip it for this agent. Each stage's **?** tooltip explains the stage. See [Agent Configuration](agent-configuration.md).

## Agent: Hooks

Open **Settings → Agents**, click the agent's name, then choose **Hooks** to set the shell scripts the agent runs before each governor kick (pre-kick) and after it finishes and returns to idle (post-idle). Pre-kick scripts run in order. These per-agent scripts are separate from the hive-wide [state-triggered hooks](hooks.md).
