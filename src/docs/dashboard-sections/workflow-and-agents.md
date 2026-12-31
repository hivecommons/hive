# Dashboard sections explained — Projects, review, experiments and agents

Part of [Dashboard sections explained](../dashboard-sections.md); see that page for how each entry is organised and for the words used on it.

## Projects

One card per repository Hive looks after, listing its open issues and pull requests grouped by what each one needs next.

**What it tells you.** Each card is one repository. Its issues and pull requests are sorted into bands. A band is a display group named after what the item needs next.

**How the numbers are worked out.**

- The cards use the same bands as the Overview charts. See the Overview entry for each band's meaning.
- The small label above each repository name is its code hosting service. On GitHub it is the host, such as `github.com`, with `· Enterprise` on GitHub Enterprise. On GitLab or Gitea/Forgejo (`project.forge`) it names the service and its host, such as `🦊 GitLab · gitlab.example.com`. The card's links then go to that host. The badge in the section header names the same forge when every card is on it, and shows `N forges` when a `project.repo_policies[].forge` override puts cards on different forges. Each repository in `/api/status` carries this as `forge` (`github`, `gitlab` or `gitea`) and, for GitLab and Gitea, `forgeUrl`. See [Forges](../integrations/forges.md).
- Small pills on each item show signals, such as a hold, a failing check or no recent activity.
- A `🔗` pill on an issue means Hive has verified an open or merged pull request covers it. Hover it: "closes via PR #N" means merging the PR closes the issue; "covered by PR #N (partial)" means the PR says `Refs #N` and merging it does not close the issue. The pill comes from Hive's own PR-claim evidence, so it appears on every issue labelled `🐝 covered by PR` — including ones Hive has parked in the "covered by PR" group because an outside PR already fixes them — and never depends on GitHub having a closing link.
- A red pull-request pill means the sentinel flagged it for a possible security override, privilege escalation or codebase damage. Hive will not merge it until a maintainer reviews it and removes the sentinel label. Pull requests from trusted authors usually get a sentinel comment instead of the label, so they are usually not red.
- A `🛡 n/m` pill in the card header means at least one running agent role does not cover that repository: `n` of the `m` running roles do ([#28769](https://github.com/hivecommons/hive/issues/28769)). A role counts as running when it is enabled and not paused; each replica of a role counts separately. Hover the pill to see each missing role and the reason. The reason is `scope` when the role's own `agents.<name>.repos` list leaves the repository out, or when the role must have such a list and has none. Settings that only hold back writes (`open_prs:off`, `open_prs:workflow_only`, `auto_merge:off`) do not reduce coverage; the tooltip lists them as "writes held". No pill means every running role covers the repository, or no role is running. A paused repository shows only its **⏸ paused** pill, because no agent is handed work there. See [Pausing a repository](../repo-pause.md). `/api/status` carries the same data as `repos[].roleCoverage` and `repos[].coverageHeld`.
- A `🕘 producer overdue` (or `🕘 producer unvisited`) pill in the card header means no producer turn has visited that repository within its expected rotation ([#28769](https://github.com/hivecommons/hive/issues/28769)): the coverage pill says which roles are HANDED the repository, this one says a producer actually reached it. The expected rotation is a producer role's governor cadence times the number of repositories it covers, with one extra rotation of grace. Hover the pill for the last producer visit and the expected window. A repository that no running producer covers, or whose producers have no cadence, is never flagged — that is the coverage pill's question — and a hive whose producers report no visits at all flags nothing. Producer visits are recorded from producer-class roles' turn reports (the turn's focus repository and the issues and pull requests it opened). `/api/status` carries the same data as `repos[].lastProducerVisit`, `repos[].producerRotationSeconds` and `repos[].producerRotationOverdue`.
- A ☐ marker before an item's chip means it is your turn: Hive is stuck on a person and no agent will move it until you act. Hover or focus it for the verb and reason, or click it for a menu of what you can do. The verbs are `DECIDE`, `STEER`, `SPEC`, `REVIEW`, `TRIAGE`, `ADMIT`, `INSPECT` and `CLOSE`.
- The **Your turn** strip above the cards lists every your-turn item of the repositories shown, grouped by verb, with the reason and the same menu. Its header reads "Your turn · N", plus "· M to close" when items are waiting to be closed.
- The counter beside the Projects title reads "· N your turn · M to close" and matches the strip. It is hidden only when both numbers are zero.
- The band called **Parked** holds issues carrying a parking label. The band called **Gated** holds held pull requests and pull requests carrying a human-gate label such as `needs-human`. Both titles describe the item's state. Only the ☐ marker says it is your turn.
- Hold sources, the level table that decides whose turn it is at each autonomy level, and the safety net that surfaces forgotten items are described in [Dashboard](../dashboard.md#your-turn-decision).
- Each card ends with a collapsible **Filter** section. Press **🔎 Filter** in the Projects toolbar to open the facet bar: tick labels (every label present on the repo's open issues and pull requests is offered, with a live count), add free-text terms (`"rate limit"` matches as a phrase, unquoted words must all appear, `-term` excludes; matching is case-insensitive over title, number and labels), and narrow by type (issue / PR), state (claimed, unclaimed, parked, covered by PR) or author kind (hive / human / bot). Labels and terms match **any** by default; switch to **all** for AND. The section lists the matching items for that repo — number, title linked to GitHub, one pill per label, age, and the PR icon for pull requests — and is collapsed by default only while it is empty; its open/closed state is remembered per repo.
- The same selection applies to every card. Name it and press **Save** to keep it; saved filters appear as chips next to the built-in presets and can be renamed, updated or deleted inline (no browser dialogs). Presets cannot be deleted but can be hidden. **Needs human** is the default preset: issues and pull requests carrying the hard-suppress labels (`needs-direction`, `needs-decision`, `needs-spec`, `needs-human` — honouring `issue_filter.hard_suppress_labels` overrides), `needs-signal`, a hold label (`hold`, `on-hold`, `hold/review`, the hive's own hold label), `stage/071-needs-author` (a human author must act on their red or blocked PR), the sentinel alert label (`sentinel-alert` by default — a maintainer must review the flagged PR and remove the label before the hive merges it) or the reporter-trust awaiting label (`needs-triage` by default — a maintainer must triage before the hive may pick it up), sorted in that priority order so operator decisions come first. The label set comes from the server (`labelPresets[]` on `/api/status`), so it never drifts from the labels Hive itself parks on (ADR-0019). Saved filters, the active selection and hidden presets are stored in the browser's localStorage per hive (`hive-label-filters:<hiveId>`).
- Any saved filter or preset can be **pinned to the sidebar** (☆ Pin to sidebar in the facet bar). Pinned filters appear in a **Filters** group at the bottom of the left navigation, each with a live count of matching items across every project. Clicking one opens a **cross-repo view** in place of the project cards: one list of matching issues and pull requests grouped by repository (groups collapse and remember their state), with the facet bar on top so you can refine and re-save. **Needs human** is pinned by default; unpin it from the facet bar. Choosing any other sidebar entry, or **← Project cards**, returns to the cards. Pin state is stored with the saved filter.

**What it is good for.** Use it to act on single items. Open the legend above the cards to learn what each pill means.

**Example.** A card shows 3 issues under "Confirm & close". You check each one, and close those whose fix has landed.

**When it appears.** At autonomy level L2 and above. The autonomy level is how much Hive may do on its own, from L1 to L6.

**Settings that change it.**

- The repositories Hive watches are set in **Settings → Projects**.
- `project.forge` (or a repo's `project.repo_policies[].forge` / `forge_url` override) and the `gitlab:` or `gitea:` instance URL set the host label and links. See [Forges](../integrations/forges.md).
- The `dashboard.issue_bands` settings change the band rules.
- **Merge only on current base** ([#15335](https://github.com/hivecommons/hive/issues/15335)). A green `current-base` chip in the card header means the hive only merges a pull request there once its head contains the current base tip; a green head tested on an older base is updated with GitHub update-branch and merges when CI is green on the new head. The hive-wide default is the **Merge only on current base** switch under **Settings → Features → Auto-merge** (`auto_merge.require_current_base_default`, off by default; help text: "OFF by default. Before auto-merging in any lane, require the PR head to contain the current base tip; a green head tested on an older base is updated with GitHub update-branch and merges once CI is green on the new head. Costs one compare call per merge candidate. Per-repo overrides live on the repo card."). Each row under **Settings → Repos** carries the per-repo override — the **Merge only on current base** checkbox with an *inherits* marker, or an **inherit** button when the repo has its own value — written as `auto_merge.require_current_base` (on, also strict: a head the App cannot update is parked) or `auto_merge.skip_current_base` (off). `/api/status` carries the effective value per repository as `requireCurrentBase`.
- See [Repository card legend, issue bands, and PR bands](../dashboard.md#repository-card-legend-issue-bands-and-pr-bands).

## ACMM Eval

How ready your repositories are for Hive to work on them alone, scored against a published checklist.

**What it tells you.** ACMM is the checklist Hive uses to decide how much it may do on its own. This is called the autonomy level, from L1 to L6. This section scores your repositories against that checklist.

**How the numbers are worked out.**

- **Codebase Readiness** scores the repositories themselves, such as tests and documentation.
- **Operational Autonomy** scores how Hive is running.
- **Overall ACMM** is the level both scores support. **Criteria Passed** counts the checks that pass.
- With several repositories, a criterion passes if any repository passes it.
- A waived criterion is marked as waived, not as failed.
- A criterion marked **practice, not scored** is listed for reference and counts toward no level. Four L3 criteria that only a `.claude/` file could pass are marked this way, so L3 needs 3 of its 4 scored criteria.

**What it is good for.** Use it to find what stops you reaching a higher level. Click **Open Issue** on a failed criterion to file the work.

**Example.** Overall shows L3 because "has a contributing guide" fails. You add the guide and click **Re-evaluate**.

**When it appears.** Always.

**Settings that change it.**

- The level you choose with **Change level** changes the target.
- Waivers in a repository's `.acmm.yml` file mark criteria as waived.
- `governor.acmm.issue_tracker` decides where **Open Issue** files.
- See the [ACMM policy matrix](../acmm-policy-matrix.md).

## Approvals

Actions Hive wants to take that are waiting for you to approve or reject them.

**What it tells you.** Some actions need a person's yes before Hive does them. This section lists them.

**How the numbers are worked out.** The badge counts pending approvals. Each row is one request. Select rows, then choose **Approve selected** or **Reject selected**.

**What it is good for.** Check it whenever the badge shows a number. Hive waits until you decide.

**Example.** Hive asks to merge a pull request in a protected repository. You read it and approve it.

**When it appears.** Only when the approval desk is turned on. Only owners can read and decide approvals.

**Settings that change it.** `tool_approval.enabled` turns the section on. The rules under `tool_approval` decide which actions need approval.

## Audit Log

A searchable record of everything Hive has done, newest first. The collapsed “sensitive” badge opens a 24h sensitive-only view, matching the server-side risk count.

**What it tells you.** Every action Hive takes is written to the audit log. This section lets you read and search it.

**How the numbers are worked out.**

- The collapsed summary counts today's events.
- Its **sensitive** badge counts sensitive audit actions over the last 24 hours. Click it to expand the card, apply the visible **Sensitive only** filter, and scroll to the first matching row.
- The search box matches any of the words you type. Wrap text in slashes, like `/merge.*failed/`, to search with a pattern.
- The match count shows how many events match.

**What it is good for.** Use it to answer "what did Hive do, and when?". Save searches you use often with **Save**.

**Example.** You search `merged` and see that Hive merged 4 pull requests this morning.

**When it appears.** Always. People without enough access see an error instead of events.

**Settings that change it.** How long events are kept depends on the audit log settings. See the [Audit log guide](../audit-log.md).

## Review

Review Pipeline shows pull requests by stage first; Review Queue lists the same open pull requests in Hive's suggested review order.

## Review Pipeline

Each open PR in the stage the review pipeline derived for it (GET /api/review/pipeline), with reviewers, P0–P3 findings, the fix-loop counter and the next action.

When **Settings → Features → Review Gate → Only review labelled PRs** (`review.require_labels`) is on, PRs without one of the approval labels stay in the *unreviewed* stage until a maintainer labels them: the planner never dispatches them and the relay refuses reviews on them.

**What it tells you.** Each column is one stage of the review loop: unreviewed, reviewing, changes requested, fixing, waiting for a human, approved, merged and abandoned. Each card shows the pull request, who has reviewed it, how many findings were raised at each severity and what should happen next.

**How the numbers are worked out.** Hive reads the last review results it recorded for each pull request and places the card in a stage from those results alone. The collapsible Pipeline tile header shows how many pull requests are on the board. Nothing is fetched from GitHub when you open it.

**What it is good for.** See at a glance where review work is piling up, and which pull requests have gone round the review loop enough times that a person should step in.

**Example.** Three cards sit in "changes requested" and one has looped twice. The next action on that card says a person should look at it.

## Queue

Every open PR across the governed repos in one deterministic rank order (GET /api/review/queue), regardless of author type, with the reasons for each position.

**What it tells you.** It ranks open pull requests from all your repositories in one list, whoever wrote them.

**How the numbers are worked out.** Hive scores each pull request by its review priority and history, then sorts them. The collapsible Queue tile header shows how many are in the queue. The order is the same every time for the same data.

**What it is good for.** Review from the top when you have time. The reasons tell you why an item is high.

**Example.** The first pull request is small, its checks pass and it has waited 3 days. It is quick to review.

**When it appears.** Always. The Review section is empty when there are no open pull requests.

**Settings that change it.** The review settings in **Settings** change the loop cap, ranking rules and which repositories are included. See [Review queue triage](../review-queue-triage.md).

## Experiment Lab

An experimental planner that tries out code changes in your repositories and records what it learned.

**What it tells you.** The Experiment Lab (formerly the Strategy Lab) runs small experiments on your repositories' code. It lists each running experiment as a card — the same card list Inception uses — and a ledger of results. Mode (Observe, Suggest, Evolve) is shown by the buttons inside the card, not in the header. The lab is repo-only: there is no scope selector.

### Create an experiment

Use **+ New experiment**, not the ⚙ settings dialog. Enter a research question, an optional hypothesis and the repository scope. The new card appears immediately at **0 / 672**, with *collecting baseline* as its next step. No scope pills means hive-wide.

Scope choices come from ⚙ → *Repos experiments may target*. An empty allow-list offers every repository. The settings dialog contains lab-wide guardrails (trust ladder, output mode and labels, allow-list), never the research question.

### Edit, pause or archive

- **✎ Edit** opens the pre-filled *Edit experiment #N* dialog. Only one add/edit dialog opens at once, so it does not silently replace a draft.
- Changing only the hypothesis saves in place. Changing the question or scope asks *Restart experiment?*: the old baseline and proposals belong to the old version. The old card is archived, and a new card starts at **0 / 672**, labelled *v2 · restarted from #1*.
- **⏸ Pause** / **▶ Resume** controls the experiment. **🗄 Archive** moves it and its results to **Previous experiments**. These compact actions have tooltips; **Generate proposals** remains a labelled button.
- Running experiments may not share a repository or both be hive-wide. If the lab refuses an overlap, pause the other experiment or narrow the scope. Otherwise their interventions would confound each other's results.
- Narrowing the allow-list later does not rewrite existing scope. Those cards keep their scope and show a muted warning.

### Read progress and diagnose a ready card

Each question has its own card, scope pills, status and next-stage line: *collecting baseline*, *ready — generate proposals*, *proposals awaiting your review*, *running* or *concluded*.

The baseline bar **N / 672** measures observations, not completed code changes. At four snapshots an hour, 672 is about seven days; the adjacent ⓘ explains it. A new lab having **0 Principles** is normal: principles are durable lessons distilled from judged experiments.

In Suggest/Evolve mode, a ready card says *ready — the experiment loop is not running on this hive* when the external loop has written nothing for 24 evaluation cycles. Hive itself designs no proposals. Check [The experiment loop](../experiment-lab.md#the-experiment-loop), rather than waiting for the card to advance by itself.

### Observation reference

There is no lab-wide progress bar. The whole-Hive snapshot count is a total, not progress toward one experiment. The muted **Data collection** note under the cards shows *Observation history: N snapshots since <date>*, what each snapshot records, the cadence (four an hour) and retention (24 hours raw, then hourly buckets for 30 days).
**What it is good for.** Try it only if you want Hive to propose code changes on its own. You approve or stop each experiment.

**Example.** You add the experiment "Can we cut CI time by 20 %?" scoped to `acme/api`; its card reads 0 / 672 and *collecting baseline*. A week later it reads *ready — generate proposals*; you press the button, the lab proposes splitting a slow test package across two CI jobs, you approve it, and the ledger records the result. Meanwhile a second card, "Fewer flaky tests?", runs on `acme/web` — but a third one on `acme/api` is refused until you pause the first or narrow its scope.

**When it appears.** Only when the Experiment Lab setting is on and the autonomy level is L3 or above. The autonomy level is how much Hive may do on its own, from L1 to L6. Turning the setting on adds the **Experiment Lab (nous)** sidebar entry and section on the next status refresh, without a page reload (#12076); the toggle's helper text names the L3 requirement. The parenthetical is the codename of the planner behind it, the same way the Inception entry reads "Inception (spektacular)".

**Settings that change it.** `dashboard.experiment_lab: true` turns it on (`dashboard.strategy_lab` is a deprecated alias for one release). See [Experiment Lab](../experiment-lab.md).

## Inception (spek)

Named terminal sessions where a command-line AI agent runs inside Hive; everyone who can see a session watches it live, one person at a time holds the keyboard, and people with write access can join in.

**What it tells you.** A tab strip lists each session, grouped under headings you choose, with the CLI it runs and how many browsers are attached; a tab's tooltip names who holds the keyboard and who is watching, and the workspace (the hive's shared checkout of the project repo, with its spek skills) the session runs in. The tab strip holds sessions only: the **Campaigns** tab (the campaigns and Jam view carried over from the removed Inception wizard) was retired; start a session for new inception work and use [Runs](../runs.md) for Spektacular runs. The selected tab shows a live terminal; its header reads `keyboard: andy · watching: bob, carol` and offers **Take keyboard** or **Release keyboard**; a viewer without the keyboard sees `watching`. Ended sessions show their last output and a **Resume** button.

**How the numbers are worked out.** The attached count is the number of browsers currently attached to that terminal. Only the keyboard holder's terminal accepts typing (everyone else is attached read-only), so typing is attributed to the holder of record; the creator holds the keyboard first, owners and the creator can take it at any time, and another writer can take it once it is released or the holder has been idle for a minute. Text from the input bar under the terminal (Send, Send and run, Attach file) is **queued** and typed only when the CLI prompt is idle, so two people's sends never interleave; the button reads `Send · queued behind N`, the list under the bar shows whose turn it is with Cancel on your own items, and each delivery is attributed to whoever queued it in the audit log.

**What it is good for.** Use it to run a CLI agent without leaving the dashboard, hand a long task to a teammate by sharing a tab and passing them the keyboard, or let someone who logs in later follow along. People with the `read` role watch a shared session's live terminal read-only (and can read its scrollback) but never type, Send or upload. Only `owner` and `read-write` roles can start sessions, hold the keyboard, Send or upload.

**Copying out.** A plain drag in the terminal is the CLI's own selection and does not reach your clipboard: a session is never allowed to write to a viewer's clipboard. The hint under the terminal says what works: hold Shift (Option on macOS) while you drag, then press Ctrl+Shift+C (⌘C on macOS). For anything longer than a screen, such as a finished spec, **View as text** next to the hint opens the session's last 5000 lines of scrollback as plain text to select or copy whole. Every role that can see the session has both. See [Copying text out of the browser terminal](../troubleshooting.md#copying-text-out-of-the-browser-terminal).

**Voice notes.** In browsers with the Web Speech API (Chrome, Edge), people who can Send also see a **Voice** button in the input bar: click it, speak, and click again (or pause) to stop. The words appear live under the bar while you speak, and the final transcript is added to the Send text box for you to edit; nothing is sent until you press Send or Send and run. Transcription is done by your browser vendor's speech service (Chrome sends the audio to Google), not by Hive, and a one-line notice says so next to the button until you first use it. The dictation language follows your browser's language. Browsers without the API (for example Firefox) do not show the button. If the microphone permission is denied, nothing was heard, or the speech service is unreachable, a toast says so.

**From the Inbox.** **🔗 Share ▾ → Hive → spek…** on an Inbox item (or **Hive ▾ → spek…** on a selection) sends recordings into a new or running session: the hive writes each one to `.hive/inbox/` in the workspace, inside an untrusted-data envelope, queues a Send asking the CLI to start a spec from those files with the spek-new skill, and opens the session's tab. See [Inbox and voice sources](../inbox-voice-sources.md#from-recording-to-an-inception-spek-session).

**Starting up.** When a session starts, the pane header shows **Getting the CLI ready…** while the hive answers the vendor CLI's startup screens (first-run notice, trust for the session's folder, onboarding), then **Started**; whatever was queued for the session, such as Inbox items sent to spek, is delivered at that point with nobody at the keyboard. The hive never answers a tool or command permission prompt and never signs in: the header says **Needs sign-in**, or names the screen it stopped at, and leaves the terminal to you. See [Startup auto-answer](../api-reference/sessions.md#startup-auto-answer).

**Guidance and handoff.** A new session in the spek workspace gets one Send from the hive ahead of anything else, delivered once the CLI is at its prompt (with no ready prompt in time, for example with startup auto-answer off on a placeholder prompt, it is dropped). It asks the agent to walk you through three steps: the spec (spek-new skill), then the plan (spek-plan skill), then the handoff. It tells the agent not to implement the plan or change project code in the session unless you ask. The spec and plan are files under `.spektacular/` in the session's worktree, on its `hive-session/<id>` branch; the agent offers to commit them there. A session holds no hive GitHub credential, so it cannot push, file issues or open pull requests by itself: `spektacular publish <name> --dry-run` previews the RFC issue and its child issues, and filing them (`spektacular publish <name>`) or pushing needs your own login in the terminal (for example `gh auth login`). The guidance shows in the session's queue and can be cancelled there like any Send. Sessions without a workspace, and resumed sessions, get no guidance.

**Example.** You start a session named "fix flaky test" in the group "ci" with the Claude CLI, paste the failing log into the input bar and press Send and run. A teammate opens the same tab and watches.

**When it appears.** Whenever sessions are enabled on the hive, which is the default (`GET /api/sessions` reports `enabled: true`); with `dashboard.sessions.enabled: false` or `HIVE_SESSIONS_ENABLED=false` the section is hidden. Old `#inception-section` links open this section.

**Closing and deleting.** **Close session** ends a running session's CLI and keeps the session, ended, so it can be resumed. **Delete session** on an ended or failed session removes its record and files; work in its workspace stays on its branch of the shared checkout. Deleting can take a minute or more for a session with large caches, so it runs in the background: the tab shows **Deleting…** with a spinner and no controls, and closes by itself when the hive is done. If the delete fails, the tab comes back as it was with the reason and a **Retry delete** button. See [Deleting a session](../api-reference/sessions.md#deleting-a-session).

**Settings that change it.** Settings → Dashboard → **Inception (spek) sessions** (`dashboard.sessions.enabled`, default on) and the three limits beside it (`max_sessions`, `max_per_user`, `idle_ttl_hours`; 0 keeps the default). **Answer the CLI startup screens** (`dashboard.sessions.autostart`, default on) turns the startup auto-answer off or on. `HIVE_SESSIONS_ENABLED`, `HIVE_SESSIONS_AUTOSTART` and the matching `HIVE_SESSIONS_*` variables override the saved values. The terminal is drawn in the dashboard's terminal colours, so it matches the current theme. See [Inception](../inception.md) for the inception API it sits beside.

## Knowledge

The facts Hive has learned about your projects, where they came from, and how much Hive trusts each one.

**What it tells you.** Hive's workers keep notes about your projects as facts. This section lets you search, add, edit and remove them.

**How the numbers are worked out.**

- The summary counts all stored facts.
- Each fact has a confidence score. It rises when the fact is confirmed again and falls with time.
- Layers show where facts come from, such as one project or a shared source.

**What it is good for.** Check it when a worker keeps making the same mistake. Correct the wrong fact here.

## Inbox

Voice recordings and dictations waiting for you to file them as an RFC or keep as knowledge.

**What it tells you.** Every recording a voice source (Plaud, Wispr Flow) syncs is already a Knowledge fact. The Inbox lists the ones you have not triaged yet, with the source, date, length and a short excerpt.

**How the numbers are worked out.**

- The sidebar count and the summary count items with no destination yet and not marked "Knowledge only".
- Each item shows one pill per destination it was sent to: queued, running, filed (with a link) or failed.
- Auto-routing rules run once per new item after a sync; the first matching rule wins.
- The default RFC repository, dibs URL and rules can also be edited under Settings → Inbox. The **⚙ Auto-routing** dialog has two parts, Routing and Transcription; the config key of each setting is under **Config keys** at the end of its part.
- **＋ Add** takes files, a link or a **Quick note**: typed or dictated text that becomes an item like an uploaded markdown file ([Quick note](../inbox-uploads.md#quick-note)).
- Under the source chips, **Works today** and **Neural input (coming soon)** list input methods. They are not sources: a chip only shows a short explanation ([Input methods and the Inbox](../inbox-input-methods.md)).
- **Send to this inbox**, under the toolbar, is the hive's email address (`hive@<dashboard host>`) as a link that opens a new mail, with a **Copy** button: email or forward a recording, document or note to it and it lands here. Owner and read-write users see it. On a hive that mail cannot reach it says **Not set up yet** and links to the setup guide.
- **🗑 Delete** removes an item for good; tick several and use **Hive (n) ▾ → Delete…** to delete them together. The dialog says what goes: the file or recording this hive stores and its transcript record, or only the Inbox item for a synced source (which does not come back on the next sync) and for a meeting (its record stays in Meetings). The Knowledge copy is kept unless you tick the box. Owner and read-write users.
- **Ordering.** The list is newest first, always. Items with the same timestamp tie-break on the item's last real activity timestamp, then on `(source, id)`, so the order never depends on which source answered first. Every item carries a date: one the source never dated (a just-recorded note Plaud has not stamped yet, where the connector falls back to the file's created, then modified, time; a meeting record with no start time) is dated by the time this hive first listed it, labelled as an ingest time rather than a recording time, and sorts by that date among the others. That holds for every source, whether the item comes straight from the connector or from its synced fact. For a synced fact the ingest date is the fact's own `synthesized` time, or failing that the fact file's modification time on this hive, so it survives a restart but follows the file if the fact is rewritten; an item with neither is dated the first time this hive process lists it, held in memory, so a restart re-dates it. Within one process the date does not move with later refreshes. The list groups items under **Today**, **Yesterday**, then the date; an **Earlier** group appears only for a payload from an older hive that carries no usable timestamp at all.
- **Folders.** Owner and read-write users create, rename and delete folders in the left rail (**＋**, **⋯**). Each item sits in at most one folder; unfiled items are the Inbox. Deleting a folder returns its items to the Inbox and deletes nothing. Folder state is per login (one browser with several accounts never shares folders), stored as sidecar state next to the item state (`_inbox-folders.json`), never inside a fact. A read-only viewer sees folders and counts but no write controls.
- **Filing an item.** Drag it onto a folder in the rail (on a phone, press and hold to start the drag; a drag never blocks scrolling), or use the **Move to folder** action on the item, which opens the same list as an accessible menu, so filing never needs a pointer. The move is optimistic; a failure rolls it back and says so. The rail collapses per group and remembers that, per login.
- **Sorting.** The **Sort** control above the list offers Newest (the default), Oldest, Title and Source. Newest and Oldest are decided by the hive (`GET /api/inbox?sort=`), so the order a page loads is the order it keeps; Title and Source are re-ordered in the browser only. The choice is remembered per login.
- **Reading pane.** Click an item's title (or focus it and press Enter) to read it in the right pane: the full summary, transcript and highlights, the audio player (playback lands here while the item is open) and the item's actions. **Esc** or **✕** closes the pane; on a phone the pane takes over the screen. An older hive without folders still gets the list and reading pane, just no rail.
- A hive whose payload carries no folders (an older hive) renders the single implicit Inbox with no folder UI; the payload change is additive.
- **Who sees the Inbox at all.** Only the owner, mergers and read-write users. Every inbox route (the list included, which used to be open to every authenticated role) refuses read-only and view-only callers with a 403 that leaks nothing, and the section and its nav item are hidden for those roles through a role attribute no viewer preference can undo. A deep link shows an explicit "not available for your role" panel instead of a list.
- **Mail actions.** Opening an item marks it read; ☆ flags it. **🗄 Archive** moves an item out of the way, **🗑 Trash** holds items on their way out: restore returns either to the Inbox, and the permanent delete (with its dialog about what goes) only exists inside the Trash view. The rail counts Archive and Trash. Multi-select gains a **Mailbox** group in the bulk menu (move, mark read/unread, archive, trash), and shift-click selects a range. The Inbox is a reader and organizer: there is no compose or send surface.
- **Search.** The box above the list searches on the hive, so it spans every folder and not just the loaded page. Operators: `from:`, `subject:`, `has:attachment`, `is:unread`, `in:<folder>`, `before:`/`after:` (a date or RFC3339 timestamp), plus plain words and "quoted phrases".
- **Keyboard shortcuts**, Apple Mail's idiom: j/k or arrows move, Enter opens, e archives, # trashes, s flags, x selects, / searches, Esc closes the reading pane, and ? shows the list. They never fire while you are typing in a field.
- Items that carry a real thread id (an email thread) collapse into one conversation block; nothing groups items that have no thread id.

**What it is good for.** Record an idea on your recorder, then turn it into an RFC with child issues (🔗 Share → Hive → RFC…), send it to dibs (DIBS), or just keep it searchable (Knowledge) without leaving the dashboard. See [Inbox and voice sources](../inbox-voice-sources.md).

**Example.** A fact says tests run with `make test`, but your project uses `go test`. You edit the fact.

**When it appears.** Always.

**Settings that change it.** Knowledge sources, shared sources and imports are managed inside the section. See the [knowledge curator guide](../knowledge-curator.md).

## Search

Find past pull requests, issues, review records and findings across your projects by keyword, with a link to each one.

This section exists on the v6 line only.

**What it tells you.** Type words and press Enter. Hive searches its own index of review records, findings, safety-check hits, beads and learned facts for the projects this hive looks after, and lists what matches, best match first. Each result links to the pull request, issue or bead it came from.

**How the numbers are worked out.**

- The results come from `GET /api/search`, which reads this hive's local search index only. It never asks other hives.
- The chips above the results count matches by kind, project, review verdict and safety-check rule. Kind and project chips run the search again for just that value; verdict and rule chips narrow the results already shown. Click a chip again to clear it.
- A result marked **🛡 redacted** had text that looked like instructions planted for an AI. Hive hid that text; open the link to read the original.
- **Not searched** names projects whose index could not be read. A missing result for those projects does not mean nothing matches.
- On the **Projects** cards, a small **♥** badge next to the project name shows that project's health score out of 100 and whether it was reported. Rest the pointer on it to see each part of the score. The score is for reading only; Hive never uses it to decide anything.

**What it is good for.** Use it to find an old review, a repeated finding or every pull request a safety rule stopped.

**Example.** You search `flaky` and click the **sentinel** kind chip. You see the two pull requests where a safety check fired on a flaky-test change.

**When it appears.** On v6 only, when search is switched on and you are an owner or merger (the `merger` dashboard role). With search off, the section and the health badges stay hidden.

**Settings that change it.** `search.enabled` switches search on. See the `search` row in the [operator reference](../operator-reference.md).

## Contributors

The people who lend their computers or AI helpers to your projects, and how far Hive trusts each of them.

**What it tells you.** A contributor is a person who signed up to help. Some connect their own AI worker. This section lists them and their trust level.

**How the numbers are worked out.** The sidebar pill and the section header read **online/total**, for example `3/12`: how many registered contributors are online right now over how many have registered. *Online* means the contributor's relay sent a heartbeat within the presence window — `governor.labels.stage.presence_window`, 15 minutes by default. It is the same test the tracker uses when it says *waiting on @name (offline 13m)*, so the two never disagree. Hover the pill for *N online · M registered (heartbeat within 15m)*. The list puts online contributors first; each card's dot is green when online and grey when offline.

**What it is good for.** Use it to give trusted people more access, or remove access. Share the `/contribute` link to invite people.

**Example.** A contributor has fixed 10 issues cleanly. You raise their trust so they can take bigger tasks.

**When it appears.** At autonomy level L2 and above. The autonomy level is how much Hive may do on its own, from L1 to L6.

**Settings that change it.** Trust and roles are changed on each contributor card. See [Contributor trust and roles](../contributor-trust-and-roles.md).

## Diagnostics

Health checks for Hive itself, such as its connections, credentials and safety switches, to help you find out why something is not working.

**What it tells you.** Each tile checks one part of Hive. Examples are the code hosting connection, AI provider logins and safety switches that stop work after repeated failures.

**How the numbers are worked out.**

- Each tile reads the latest health data from the hive.
- A red or amber tile explains what failed and what to try.
- A **Platform** tile shows which code hosting service is connected and which optional services are on.
- **Quality stats** come from the checks your quality worker is set up to run.

**What it is good for.** Open it when something stops working. Fix the first red tile first.

**Example.** A tile says the AI provider login expired. You log in again from the worker's card.

**When it appears.** At autonomy level L3 and above. The autonomy level is how much Hive may do on its own, from L1 to L6.

**Settings that change it.** Provider credentials, code hosting settings and the quality worker's stats change the tiles. See [Dashboard route and health checks](../health-checks.md).

## Agent Logs

The raw text output of each worker, for following what it is doing line by line.

**What it tells you.** It would show a worker's output as it runs. A worker is one of Hive's AI agents.

**How the numbers are worked out.** This section has no numbers.

**What it is good for.** Today you cannot open it. Use the terminal or log links on each card in the Agents section instead.

**Example.** To read the scanner's output, open its card in Agents and choose its log link.

**When it appears.** Never, on both v5 and v6. The dashboard always hides it.

**Settings that change it.** No settings change this section. See [Agent logging](../agent-logging.md).

## Agents

Each worker Hive runs, what it is doing now, and buttons to pause, restart or configure it.

**What it tells you.** A worker is one of Hive's AI agents. Each card shows a worker's state, model, schedule and repositories. Under the state, a **Now:** line says which issue or pull request the worker is on, or that it is idle.

**How the numbers are worked out.**

- The header counts running workers and all workers.
- At autonomy level L6 the hive runs itself, so the Agents section starts collapsed. Its summary still counts the workers and shows how many need your attention, such as a worker that is signed out or stopped. Open or close the section once and Hive remembers your choice on that browser, whatever the level. With no choice made, the section opens again if the level drops below L6.
- In the left menu, **+ Add agent** and **+ Group** sit at the end of the Agents group and hide when you collapse it.
- A worker's state comes from the hive, for example running, idle, paused or needs login.
- A worker outside your autonomy level's usual set still shows when it is running or turned on.
- The **Now:** line is on every card, in the full and the compact layout, and in the worker's detail panel. The next part explains its words.

**The "Now:" line.** Hive starts a worker on a round of work, then the worker stops until Hive starts it again. The line shows the last issue or pull request the worker itself changed through the hive during its current round of work. These count:

- a comment it posted,
- a label it asked for,
- an issue it reserved, opened or closed,
- a pull request it opened, reviewed, closed or merged,
- a review it asked someone for.

These do not count:

- an issue that was only in the list of work Hive gave the worker,
- changes the hive makes on its own, such as the reservation comment and label it posts, labels it adds by itself, and the Governor's own approvals and merges,
- a branch push on its own, because it has no issue or pull request number. The pull request the worker then opens does count.

| The line says | What it means |
| --- | --- |
| `Now: console#123 — Fix the login redirect · 2 min ago` | The worker is working. The last item it changed this round is number 123 in the `console` repository, 2 minutes ago. The number links to the issue or pull request on GitHub. |
| `Now: console#123 · 2 min ago` | The same, but Hive does not have the item's title, so only the number shows. |
| `Now: acme/console#123 …` | The repository is written in full when Hive does not watch it, or when two watched repositories share the short name. |
| `just now`, `5 min ago`, `3 hours ago`, `2 days ago` | How long ago the worker last changed the item. Under a minute reads "just now". The time keeps counting up between updates, without a reload. |
| `Now: working — no issue or pull request yet · started 12 min ago` | The worker is working, but it has not changed any issue or pull request through the hive since this round started, 12 minutes ago. It may be reading its list of work, or writing code it has not pushed yet. It does not mean the worker is doing nothing. A long time here is a reason to open its log. |
| `Idle` | The round of work has ended. The worker waits until Hive starts it again. |
| `Idle · last: console#123, 40 min ago` | Idle. The last item it changed since the hive last started was `console#123`, 40 minutes ago. An item after "last:" is past work, not current work. |
| `Paused` | Someone paused the worker. No item is shown. |
| `Off` | The worker is switched off, or the Governor's current mode does not run it. No item is shown. |
| `Stopped — see the agent's log` | The worker's program is not running, and nobody paused it or switched it off. For example, it crashed or failed to start. Open its log to find out why. No item is shown. |
| `Not started yet` | The worker is starting, or Hive has not started it on any work since the hive came up. No item is shown. |
| Another word, such as `on demand` | The card's own state, repeated. No item is shown. |
| `reserved until 14:30` | Hive has reserved the item shown for this worker until 14:30. |
| `still reserved: console#7 until 14:30` | The worker holds a reservation on an issue other than the one shown, or holds one while it is idle. |
| `and 2 more` | The worker holds more reservations than the card has room for. The card shows the one that ends first. |
| `information may be out of date` | The dashboard missed three updates in a row, so the times stop counting. Check that the hive is running, then reload the page. |

More about the line:

- **It only sees what happens through the hive.** If a worker pushes with `git` directly, or runs a command outside the hive, the line does not see it. So "no issue or pull request yet" means "nothing seen through the hive yet", not "doing nothing".
- **A reservation is not proof the worker is still working.** Hive can reserve an issue for a worker so that others leave it alone. Hive calls this a claim. A reservation lasts until its end time, even after the worker has moved on. Hive renews it each time it starts the worker on that issue again. So "reserved until" and "still reserved" only say that the issue is held. What the worker is doing is the item after "Now:".
- **Reservation times** come from the hive's own record of reservations. The reservation comment on GitHub is not updated when Hive renews a reservation, so the dashboard can show a later time than the comment. Times are in your local time, with the date when it is not today. A reservation disappears from the line as soon as it ends.
- **Nothing from before is shown as current.** An item from an earlier round of work only appears after "last:". Hive keeps this record in memory only, so after the hive restarts no card shows an item until its worker changes one again.
- **Times use the hive's clock**, not your computer's. They are right even when your computer's clock is wrong, and they are never negative.
- **Updates.** The line updates with each worker update, every 10 seconds by default, so a change shows within about 15 seconds.
- **Privacy.** Titles come only from the issue and pull request lists the dashboard already shows you. If it shows you no repositories' issues, the line shows no item numbers either.

**The repeat-failure line.** When the repeat-failure check is on (`repeat_failure.enabled`, off by default), each card and detail panel has one more line under the blockers line. When the check is off the line is not shown at all. The check only watches: it never pauses or interrupts a worker.

| The line says | What it means |
| --- | --- |
| `repeat-failure check on` | Hive records this worker's shell commands and will note one that keeps failing the same way. |
| `repeat-failure check not available for this backend` | Hive cannot record this backend's shell commands yet, so repeated failures are not noticed. The [repeated-failure table](../backend-support-tiers.md#repeated-failure-check) says why and names the follow-up issue. |
| `repeat-failure check not receiving data` | The worker's current round of work ran shell commands, but no command record has arrived for `repeat_failure.no_data_after_s` (15 minutes by default). The backend may have changed how it runs commands. Reading and editing files alone do not count, and a command that is still running (a long build) does not start the wait. |
| ``Repeating failure: `gh pr view 123` failed 5 times in 10 min (exit 1)`` | The same command failed the same way at least `repeat_failure.threshold` times (5) within `repeat_failure.window_s` (10 minutes). It says `(failed)` instead of an exit number when the backend gives none, and `and 2 others` when more commands are repeating; the most recent one is shown. The note clears when that command succeeds or when its last failure is older than the window. Hive logs the note once, when it appears. Commands are shown with secrets removed. |

**The run line.** While a worker is working, a second line under **Now:** reads like `$0.42 · 38.1K tok · 4m 12s · tests ✓ · 3 files`. The same line is pinned in the worker's detail panel header. It is built only from figures Hive already keeps:

- **`$` and `tok`** are the estimated cost and tokens of *this* round of work: the worker's cumulative token count × public list price (the same basis as the Cost section), minus what it was when Hive started the round (the last kick). Hive remembers the starting point, so a page reload does not reset the figure. `$–` means the token collector has no figure for this worker yet.
- **Elapsed** counts from the start of the round.
- **`tests ✓` / `tests ✗` / `tests –`** is the last test-runner summary visible in the worker's terminal (`go test` `ok`/`FAIL`, pytest `N passed`/`N failed`, jest/vitest `Tests:` lines). `–` means no result line is visible.
- **`N files`** is the last `N files changed` git summary visible in the terminal; `–` means none is.
- It updates with each worker update and disappears when the round ends. The **spend (range)** row further down the card is unchanged: that is the worker's spend over the Cost section's timeframe, not this round's.

**What it is good for.** Use it to pause a worker, restart a stuck one, or change its settings. Fix any card that says it needs a login. Read the **Now:** lines to see what each worker is on without opening its log.

**The log buttons.** `📄 full log` opens the worker's whole log and `📋 log text` copies it; `🕘 past kicks` lists the logs of earlier rounds. For a normal worker this is the terminal it is typing in. For a worker that runs each round in a sandbox or a Kubernetes Job (its card says so), there is no terminal: the buttons show the output Hive captured from the sandbox when the last round ended, and `past kicks` holds the earlier rounds. Before such a worker's first round has ended the button says there is no archived run yet.

**Sandboxed worker's last run.** A sandboxed worker's card also carries a **last run** line: when it ran, how long it took, whether it succeeded, and the pull request it opened. If the worker's own report said the run failed, or the sandbox exited with an error, Hive keeps any commits the run made off GitHub and the line reads `no PR opened: <reason>` — for example `no PR opened: agent report status=failed: RPM install returned 401`. The same line appears when a configured publish preflight (`publish.verify`, for example a whole-suite `pytest --collect-only`) failed after the run: `no PR opened: verify failed (1/2): uv run pytest --collect-only -q (exit 2)`, with the command's output tail in the tooltip. The full reason is in the line's tooltip and in the full log's outcome block, where each verify command has its own `---- verify: … ----` section.

**Turning on Run in sandbox.** The **Run in sandbox** switch on a worker's General settings tab now asks where the sandbox settings come from before it saves: the hive-wide sandbox defaults (Governor → Security) when they name an image, or a copy of another worker that already runs in a sandbox. A copy leaves out that worker's own publish checks (`publish.verify`). If there are no usable defaults and no worker to copy from, the switch shows a red message saying what is missing and the save is refused, instead of leaving a worker that fails every round. When the switch takes effect, the worker's terminal session is stopped and it waits idle for its next sandboxed round. Turning the switch off keeps the settings for next time. See [Credential-free sandbox isolation](../sandbox-isolation.md#current-wiring).

**Example.** A card says "needs login". You click **Sign in Claude for all agents** and sign in again. That button is the one fleet-wide Claude sign-in, not a login for that card only, and it resumes every claude agent the login detector paused. If the card says **credential bridge broken (private stale file)** instead, the agent's link to the shared login was replaced by a private copy; the sign-in, the next credential-watchdog cycle or the agent's next restart re-links it. Another card says `Now: working — no issue or pull request yet · started 50 min ago`. That worker has changed nothing through the hive for 50 minutes, so you open its log to see what it is doing.

**When it appears.** Always.

**Settings that change it.**

- Each card's ⚙️ button opens its settings: schedule, model, tools and permissions. See [Agent configuration](../agent-configuration.md).
- `governor.claims.enabled` turns reservations on. When it is off, which is the default, the line shows nothing about reservations.
- `dashboard.agent_poll_interval_s` sets how often worker updates are sent. The default is 10 seconds.
- `repeat_failure.enabled` turns the repeat-failure line on; `threshold`, `window_s`, `no_data_after_s` and `exclude` tune it. See [Agent-runtime blocks](../operator-reference.md#agent-runtime-blocks-configagentruntimeconfig).
