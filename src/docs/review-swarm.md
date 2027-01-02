# Review swarm

Hive's review swarm adds a structured review-to-fix decision point for pull requests. It includes the review data model, prompt construction, verdict collector, optional merge-gate integration, governor fan-out to review-capable agents, and a bounded auto-fix cycle for review findings.

## Perspectives

The `pkg/review` package ships five built-in review perspectives:

- `correctness` — regressions, edge cases, data races, test adequacy
- `security` — exploitable vulnerabilities, unsafe permissions, injection, secrets, trust-boundary regressions
- `intent-alignment` — does the diff solve the linked issue without unrelated scope creep
- `style` — maintainability, conventions, readability, repository idioms
- `docs-currency` — documentation, examples, generated docs, operator-facing text that must change with behavior

Two more are built in but off by default:

- `plan_match` — whether the diff implements the approved plan wave named by the PR's `Hive-Run:` / `Hive-Plan:` trailers (hivecommons/hive#8317). See [Plan match](#plan-match) below.
- `final_review` — one last whole-PR check, asked only after every other perspective approved the head, and required for merge (hivecommons/hive#21582). See [Final review before merge](#final-review-before-merge) below.

Which perspectives run, and what each is told to look for, come from two layers. A repository's bound [lifecycle workflow](workflows/overview.md) may declare its own list under `spec.review.perspectives` (hivecommons/hive#28661); the per-hive settings under `review:` (Governor → Features → Review Gate → Perspectives in the dashboard) cover everything else — repositories on `hive-default`, unbound repositories, and workflows that declare an empty list:

```yaml
review:
  perspectives: [correctness, security, api-compat]   # empty = all built-ins
  perspective_prompts:
    style: "follow docs/CONVENTIONS.md; flag any exported symbol without a doc comment"
    api-compat: "breaking changes to the public Go API or CRD schema"
  combined_perspectives: true
```

- `perspectives` selects the set, in dispatch order. Empty means every built-in. A name that is neither built in nor described in `perspective_prompts` fails validation rather than being dropped — a typo that silently disappeared would read as enabled everywhere it is displayed while nothing reviewed it.
- `perspective_prompts` overrides the focus line for a built-in, or defines a hive-specific perspective entirely (custom names: lowercase letters, digits, single dashes, ≤ 40 chars). A blank entry means the built-in text.
- `combined_perspectives` reviews every enabled perspective in **one** agent session that leaves **one** review comment, with findings grouped under the perspective they belong to. Off, each perspective is its own session and its own comment, and `max_perspectives_per_pr` caps how many a PR receives. Combined mode ignores that cap: it exists to bound comments, and a combined review is always exactly one. Because a combined review asks every perspective, every one of them is owed: the head is not approved until each has reported, whatever `max_perspectives_per_pr` says (verdict flow rule 5). The reviewer still emits one verdict per perspective — as a JSON array in the verdict file — so any single perspective can still hold a PR for a human.

### Per-workflow perspectives (`spec.review.perspectives`)

A bound workflow's declaration wins for its repositories: the list is `{name, focus}` entries with the same shape and the same rules as `perspectives` / `perspective_prompts` above (a built-in name may omit `focus`; a custom name needs it; lowercase letters, digits, single dashes, ≤ 40 chars), validated when the model compiles — `bad-review-perspective` refuses an empty or duplicate name and any set the perspective rules refuse. A repository bound to such a workflow is dispatched, judged and aggregated against that list exactly as if it were the hive's own selection; `plan_match` and `final_review` stay on the hive-wide switches, as do `combined_perspectives` and `max_perspectives_per_pr`. An invalid list never disables review: those repositories fall back to the hive-wide set, with one warning per workflow, version and repository. `hive-default`'s own bundle lists the five built-ins, but resolution ignores them — the built-in workflow always reviews with the hive-wide setting, so binding a repository to `hive-default` is never a way to fork the perspective set. A **Duplicate** of `hive-default` is a workflow of its own, and there the copied list does take effect.

### Live-linked perspectives (`review.perspectives_source`)

`review.perspectives_source` links the perspective set to a file in a GitHub repo, so maintainers add, remove and re-describe perspectives through ordinary PRs instead of a hive config edit (hivecommons/hive#17975). It has the same shape as an agent's `definition_source` (`owner`, `repo`, `path`, optional `ref` that defaults to the repo's default branch; a source missing `owner`, `repo` or `path` counts as unset):

```yaml
review:
  combined_perspectives: true          # stays operator-owned
  perspectives_source:
    owner: my-org
    repo: my-repo
    path: .hive/review-perspectives.yaml
    ref: main                          # optional
```

```yaml
# .hive/review-perspectives.yaml
kind: ReviewPerspectives
perspectives:
  - name: correctness                  # built-in; no focus = built-in text
  - name: security
  - name: my-constraints               # hive-defined; focus is required
    focus: "Head size a multiple of 64; fp16 only."
```

- **Names and focus only.** The file holds the perspective names, in dispatch order, and each one's optional focus text, validated exactly like inline `perspectives` / `perspective_prompts` (built-in names may omit `focus`; custom names need it; duplicates, an empty list, a wrong `kind` or a document over 512 KiB are rejected). `combined_perspectives`, `plan_match` and `max_perspectives_per_pr` are cost and dispatch settings and stay operator-owned in the hive config.
- **The source wins; inline is the fallback.** While the source resolves, its set replaces inline `review.perspectives` and `review.perspective_prompts` everywhere the effective set is read (`ReviewConfig.EffectivePerspectives`). Inline values stay in the config and apply whenever nothing resolves.
- **A bound workflow wins over both.** A repository bound to a workflow that declares `spec.review.perspectives` reviews with that list, whatever the hive-wide setting or a linked source resolves to ([Per-workflow perspectives](#per-workflow-perspectives-specreviewperspectives), hivecommons/hive#28661); the linked set stays in effect for every other repository.
- **Fallback order.** A fetch that has no GitHub client or fails, and a document that is malformed, each keep the last-known-good document for that source. With none cached, the inline set applies, and if that is empty too, the built-ins. A source whose repo is not on the allowlist is ignored outright (logged, nothing fetched or cached) and the inline set applies. A malformed document keeps the last-known-good set and records a warning rather than quietly dropping to the five built-ins. Only a document that parsed cleanly is remembered, so the cache never holds a corrupt set. A fetch is bounded to 8 seconds.
- **When it resolves.** Resolution happens at startup, before the first relay install, and again on every config reload. Each time the relay's perspective set is reinstalled, so a verdict naming a removed perspective is refused and an added one is accepted without a restart. Heads waiting on a removed perspective settle rather than stay stuck (#14905). A dashboard edit of the review config keeps the linked set.
- **Same trust gate as `definition_source`.** The source repo must be allowed by `GitHubPromptAllowed`: on the seed `variables.security.github_prompt_allowlist`, or approved by an owner under Settings, Security, Prompt sources; see [agent-configuration.md](agent-configuration.md#the-trust-boundary-allowlisted-repos-are-seed-only).
- **Dashboard.** Governor → Features → Review Gate → Perspectives has a "Link perspectives to a repo file" section with `owner`, `repo`, `path` and `ref` fields, so the source never needs a hand edit of the config files (hivecommons/hive#18797). While a source is set the section shows the resolver's status (`github:owner/repo@ref`, `github-cache:owner/repo`, or "not resolved yet") and any warning, plus an **Unlink** button. The perspectives below it show the linked set (not the inline fallback) with a "Linked to owner/repo/path@ref" line; the checkboxes and focus text are read-only and "Add perspective" is hidden. Blank all four fields and save to unlink too. If the linked repo is not approved the section says so and points to Settings, Security, Prompt sources. `combined_perspectives`, `plan_match` and `max_perspectives_per_pr` stay editable.
- **API.** `PUT /api/config/review` accepts `perspectives_source` as `{"owner": "...", "repo": "...", "path": "...", "ref": "..."}` to set it, and `null` (or an object missing `owner`, `repo` or `path`) to clear it. The repo must pass the same gate as `definition_source` (the seed allowlist or an owner approval, see below); otherwise the request is refused with 400 and a message that names the repo and points to Settings, Security, Prompt sources. A successful save re-resolves the source in the same request, so the new set is in effect without a restart, and unlinking drops the linked set at once. `GET /api/config/review` returns `perspectives_source`, `perspectives_linked`, `perspectives_source_status`, `perspectives_source_warning` and `perspectives_source_approved`. While a source is set, `PUT /api/config/review` answers 409 for `perspectives` / `perspective_prompts` edits that the next resolve would replace; the message names the Unlink button. Send `perspectives_source: null` together with the inline edit to unlink and edit in one request.
- **Both config files.** The save writes the same marshalled config to `/data/hive.yaml.runtime` and `/data/hive.yaml.dashboard` through the one `Config.Save` path, so a dashboard or API change to the source is never half-applied. Do not hand-edit either file for this setting.

### Combined perspectives: recommended, opt-in

**Turn `combined_perspectives: true` on** (Governor → Features → Review Gate, or the config above) unless you have a reason not to. It is the single largest review-swarm token saving available (hivecommons/hive#12126):

- The per-perspective kick repeats ~4–6 KiB of shared instruction — scope contract, how to read the PR, review-bot thread obligations, grounding, output schema, publish contract — for every perspective a PR is sent for. The combined kick emits that block **once**, under a `SHARED INSTRUCTIONS` heading, then one short `[perspective:<name>]` section per perspective carrying only what differs (its focus line and, for `plan_match`, the plan wave). Five perspectives cost one shared block plus five short sections, not five full prompts.
- The diff and the surrounding tree are read once per session instead of once per perspective. The grounding tool-call budget is stated once for the whole session: `GroundingToolCallBudget` plus `GroundingToolCallBudgetPerExtraPerspective` for each perspective beyond the first.
- What is **not** changed by combining: every perspective still returns its own verdict object (the verdict file is a JSON array, one object per perspective, validated by `ValidateReportsFor`), the review-bot thread contract is unchanged (unresolved threads from `review_bots` are fetched, answered in the review, never replied to or resolved by the reviewer), and dispatch stays keyed on (repo, PR, head SHA, perspective) with durable pending state — a combined kick records one pending entry per perspective it covers.

**Decision: it stays off by default.** Flipping the zero value of a plain bool would silently change the dashboard toggle's meaning, the relay's derived per-head review quota (one review per head in combined mode, one per perspective otherwise), the reviewer selection (combined dispatch sends the first eligible reviewer rather than fanning out), and the blast radius of a malformed verdict (one schema slip discards every perspective's verdict at once) on hives that never asked for it. Those are operator choices, so the hive promotes the setting — here, in `hive.yaml.example`, and in the settings UI — rather than making it for them. To opt out after enabling, set `combined_perspectives: false`.

The review-bot thread fetch in both kick shapes is bounded to what the reviewer acts on: `reviewThreads(first:ReviewBotThreadPageSize)` pages through the threads (the command paginates, so this bounds the page, not the total), and `comments(first:ReviewBotThreadCommentsFetched)` fetches the bot's finding plus the first few replies per thread rather than the full back-and-forth. The reviewer answers the finding; it does not need the twentieth reply.

Verdicts are validated against the perspective set of the repository they name — its bound workflow's declaration when it has one, else the hive-wide setting: a verdict naming a perspective that repository is not reviewed with is refused by the relay, since nothing dispatched it and nothing is waiting on it. Every admission path (record_verdict, the GitHub review watcher, the forge request relay and the forge verdict relay) judges by the same per-repository set (hivecommons/hive#28661).

### Plan match

`plan_match` judges intent as well as diff. Implementation PRs opened for a long-running run carry `Hive-Run: <run key>` and `Hive-Plan: <plan ref>` trailer lines in their body (hivecommons/hive#8310). When the perspective is on, the hive reads those trailers at enumeration time, resolves the plan they name from its bead stores (the ref may be the epic bead ID or the source issue's `owner/repo#N`), and renders the approved wave - the epic and each planned item with its status - into the review kick. The reviewer compares the diff summary against that list and reports exactly two kinds of finding:

- `scope exceeds plan` - a file, behaviour or surface the diff adds that no planned item covers. High severity when the unplanned change is user- or operator-visible or lands outside every planned item's area; medium for supporting changes the plan implies but does not name; low for incidental cleanup.
- `planned item missing` - an item in the wave the PR should have delivered and did not.

A high-severity scope finding is a human decision: it promotes the aggregate to `requires_human` and the PR is held for a human exactly like any other blocking finding. The plan text is planner output, not the PR author's rationale, so quoting it does not reintroduce the measured worst-performing reviewer arm (see `groundingSection` in `pkg/review/prompts.go`).

A PR with no run trailer has nothing to judge. The reviewer returns a **not applicable** report (`verdict: approve`, `not_applicable: true`, no findings), which the aggregate treats as approve for unanimity and the confidence score drops from both the reported and the expected count - it neither helps nor hurts. A PR whose trailer names a plan the hive cannot find gets `requires_human` from this perspective, since the reviewer must not infer a plan from the diff.

Turn it on from Governor -> Features -> Review Gate -> "Match PRs against their approved plan", or in config:

```yaml
review:
  plan_match:
    enabled: true   # default false; appends plan_match to the perspective set
```

The toggle is separate from `review.perspectives` so enabling it never requires spelling out the whole selection; `plan_match` may also be listed there explicitly. It is omitted from the settings UI's built-in list for the same reason. Off by default because the perspective only earns its cost on a hive whose PRs carry run trailers and whose plans live in its bead stores.

### Final review before merge

`final_review` is for a hive that runs its everyday reviewers cheaply and wants one expensive check right before merge (hivecommons/hive#21582). It is a perspective, so it reuses the swarm's dispatch, verdict, fix loop and merge gate, but the swarm treats it differently in two ways:

- **It waits its turn.** The dispatcher holds `final_review` back until every other perspective in the set has reported `approve` for the PR's current head (and body). While any of them is missing, still pending, or asked for changes, it is not dispatched and the head is not recorded as waiting for a reviewer. It has no schedule or cadence of its own: it is asked when a head's regular review completes as approved, once per head, and costs nothing otherwise.
- **The merge gate waits for it.** With `final_review` in the set, an aggregate is `approve` (and `merge_eligible`) only once `final_review` has approved too. Until then the head stays `incomplete`, so with `review.require_approval` on the PR is not merge-eligible. Without `require_approval` the verdict is recorded but, like every other review verdict, gates nothing.

A `final_review` that requests changes routes to the fixer like any other perspective. The fixed head is reviewed by the regular perspectives first; `final_review` runs again only once they approve it. Its kick is the ordinary perspective kick (the same instructions the regular reviewer gets), with its own focus line; override that with `review.perspective_prompts.final_review`.

Turn it on from Governor -> Features -> Review Gate -> "Final review before merge", or in config, optionally pinning the model and reasoning effort it runs with:

```yaml
review:
  require_approval: true
  final_review:
    enabled: true        # default false; appends final_review to the perspective set
    backend: copilot     # optional pin, as a review.perspective_models entry;
    model: gpt-6.2-astra # it takes precedence over perspective_models.final_review
    effort: high         # optional; needs model
```

The pin works like a `review.perspective_models` entry: the kick's independent-review section tells the reviewer to run the pass in a sub-agent on that model at that effort, the reviewer agent's `exclude_author_model` / `exclude_author_family` / `fallback` still apply, and `review.bot_author_model` still replaces it on bot-authored PRs. Without a model the pass runs on the reviewer's own pool or model. The reviewer lanes are the ordinary `review.reviewer_agents`; nothing routes other perspectives onto the pinned model.

Config load refuses `final_review` together with `review.max_perspectives_per_pr` (the cap would stop the final pass from ever being asked) or with `review_heads` (head dispatch asks every perspective at once). The dashboard refuses to switch it on in either case. A delta re-review that re-stamps an earlier verdict onto a trivially changed head carries that verdict's `final_review` approval with it, as it does every other perspective's.

Each reviewer returns a JSON object that extends the `pkg/outputschema.AgentReport` contract — or, for a combined review, a JSON array of one such object per perspective, all for the same PR and head SHA. Required AgentReport fields remain `lane`, `kind`, `findings`, `prs_opened`, `beads_filed`, and `summary`; review reports add `perspective`, `verdict`, `repo`, `number`, and optional `head_sha`. `kind` must be `review`. `head_sha` should be the full 40-character head; an abbreviated one (7+ hex digits, as `git rev-parse --short` or the PR page prints) is accepted and widened by the relay to the dispatch head or the PR's current head it prefixes, so the verdict is stored under the spelling every lane looks it up by. One prompt-driven array tightens that rule: when the kick's prompt carries a `REQUESTED CHANGES` checklist (see *Standing change requests* under *Verdict flow*), the report returns a `requested_changes` array on the first report object, and that object must name the dispatched head — an abbreviated spelling is widened like any other, but an absent or different one drops the answers, and every point is recorded as outstanding.

Allowed verdicts are `approve`, `changes_requested`, `requires_human`, and `reject`. Finding severities reuse `outputschema.Severity`: `info`, `low`, `medium`, `high`, and `critical`. Each finding also carries `review_scope`: `in-scope` when it affects whether the PR satisfies its linked issue or lease task, `out-of-scope` when it is a real adjacent/pre-existing concern that should not block this PR. Older reports without the field are treated as in-scope.

## Verdict flow

The collector reads review report artifacts from `/data/review-reports/review-report-*.json`, validates the AgentReport envelope plus review fields, aggregates by PR, and writes `/data/review-verdicts.json`.

The eval cycle is not the only caller. The automerge lanes' review gate runs the same refresh for one PR when it is about to hold a head as `no-review-bundle` or `awaiting-review-approval` and the report directory holds a report on that head newer than its aggregate, so a verdict recorded between two eval cycles is aggregated by the merge pass that needs it instead of holding the PR until the next cycle ([#26132](https://github.com/hivecommons/hive/issues/26132); see [Self-merge review gate](hive-merge.md#self-merge-review-gate)).

Governor refreshes read the report files for the open PRs in their snapshot rather than validating the entire historical report directory. Historical verdicts remain in the durable artifact under the existing retention policy. Completed requests release their reviewers before the priority queue is walked, only when head, body digest, perspective and review-head/decision identity agree. An incomplete bundle supplies coverage only for the current title/body digest: other bodies are never combined to reach approval, and only the missing current perspectives are requested. An older collection finishing late cannot overwrite a more recently collected result.

Slot settlement also requires a server-side report receipt from the assigned agent, no older than the dispatch; a fresh collection timestamp is not evidence that an old report completed a newer request. The relay overwrites `reporter_agent` with the actual sender. Sibling and advisory reviews retain their existing verdict authority but cannot release another agent's slot. Missing legacy sender/receipt metadata does not release slots early. The refresh log reports elapsed collection time, selected files read, new-to-artifact receipts and their maximum arrival-to-collection lag. The occupancy log distinguishes pending records/agents, pending agents with confirmed kick delivery, newly settled records and planned kicks. These are dispatch bookkeeping counts, not proof that processes are running; delivery confirmation is not review completion.

Those artifacts are written by the **review relay**, not by the reviewing agent. The report directory is owned by the hive and each agent runs under its own account, so an agent-side write is refused by the filesystem; returning the JSON in kick output stores it nowhere. The agent hands its verdict over with `hive-review --verdict-file <path>` alongside the comment, or with `hive-review --record-verdict --verdict-file <path>` when it has nothing to post. The watcher validates the report, checks it names the PR that was actually reviewed, and writes the artifact server-side — so a malformed or mis-targeted verdict never reaches the collector, which fails the collection on the first unparseable selected file.

Validation happens **before** the comment is posted, and a verdict that fails it refuses the whole request: nothing is posted, the request is quarantined as `.bad`, and the `.result.json` the agent polls carries `ok: false` with the validator's message and a complete example object. The two artifacts are atomic on purpose — a comment that landed without its verdict left the PR reading as never reviewed, so the next kick handed it back and the same comment was posted again. `hive-review` runs the same key check in the agent's own shell first, so the common mistake (a bare `{"repo","pr","verdict","summary"}`) fails immediately with the required shape.

The cadence reviewer's kick template (`reviewer-queue.md`) quotes that schema verbatim, lists the hive's configured perspectives with their focus text via `${REVIEW_PERSPECTIVES}`, and requires the verdict file to be an array with one object per listed perspective — clean ones as `approve` with empty findings — so a clean PR scores `5/5` rather than being capped as `1 of 5 perspectives reported`. Every `${PR_LIST}` row whose current head already carries a verdict is marked `[hive-reviewed: <verdict>@<sha7>]` so the reviewer skips it. The mark is keyed on the head SHA exactly as the dispatch lane is, so a new push reads as unreviewed again. A row whose current head the review swarm has asked for and has no verdict on yet (a pending dispatch row, this cycle's planned kicks included) is marked `[hive-reviewed: dispatched@<sha7>]`, and the template tells the reviewer to skip it the same way: without it the queue lane and the swarm reviewed the same head side by side, and the run that finished last decided the verdict (projectbluefin/dakota-iso#376, projectbluefin/bonedigger#116, 2026-11-21). After planning and before it builds the cadence kicks, the eval cycle hands the scheduler the plan's live rows only (`review.DispatchPlan.LiveReviews`: planned less than `review.pending_ttl` ago, on a head whose redispatch budget is not spent); a row ages out of the mark at the same TTL even if no later cycle replaces the set, and with review dispatch off nothing is marked.

The mark has two sources: the verdict artifact, and the relay's own `review-links.json` ledger of what it actually posted (with the head it posted at), so a review whose verdict was discarded — a PR the fan-out lane never dispatched — still marks the row.

**Per-head backstop.** Independently of any prompt, the relay suppresses the comment of a new top-level review on a head that already carries its quota of hive reviews — the verdict is still recorded, so a dispatch-bound judgement is never lost to the cap: one in `combined_perspectives` mode, one per perspective otherwise, or `review.max_reviews_per_head` when set (negative disables). `--revise` (update the existing review), `--thread` (reply in it) and APPROVE are exempt. The current head is read from GitHub, not from the verdict; a failed lookup proceeds, since this is a backstop against a loop rather than the primary gate. The result is `ok: true`, `state: record_verdict`, with a `note` naming the existing review and the way out.

**Inline comments ([#18531](https://github.com/hivecommons/hive/issues/18531)).** A reviewer anchors line findings with `hive-review --comments-file <path>`: a JSON array of `{"path", "line", "body"}` objects, with optional `"side"` (`RIGHT`, the PR head, by default; `LEFT` for a deleted line) and `"start_line"` for a range. The relay submits the summary body, the verdict event and every comment in **one** GitHub create-review call, so the PR gets one notification and each finding becomes its own resolvable thread; comments are never posted one at a time. Before submitting, the relay reads the PR's changed files and keeps only comments whose line (and range start, in the same hunk) is in the diff; the rest are folded into the summary under **Findings not on a changed line**. If the file list cannot be read in full the comments are sent as-is, and a 422 from GitHub resubmits the review once with every comment folded into the body. Paths that edit an existing review in place (`--revise`, a refreshed decision question) and the per-head backstop's status-card fold carry the comments in the body, because an edit cannot open threads. A request may carry at most 50 comments; each body gets the same redaction-quote refusal, canary scan and mention neutralizing as the summary. Comments are refused on `--record-verdict`, `--thread` and `--resolve-thread`, and a request with comments is never treated as a clean no-findings review. `reviewer-queue.md` and the dispatch publish prompt tell the reviewer to use it. Each posted comment carries a hidden `<!-- hive-finding-severity: … -->` marker naming the severity of the verdict finding on the same file and line (`unmatched` when none matches, read as blocking), which lets a merge lane that GitHub refuses for unresolved conversations resolve the hive's own non-blocking threads (see [review-bot-threads.md](review-bot-threads.md#the-hives-own-review-threads)).

A verdict that is never handed over is not a neutral outcome: aggregation reports "never reviewed", and the PR is dispatched for review again from scratch.

**A second automatic review of the same head does not clear a stricter verdict.** The relay stores one file per perspective (and per review head, and `-decided` for the decision step), not one per run, so a second review of the same head overwrites the first. On projectbluefin/dakota-iso#376 (2026-11-21) a queue-mode review recorded security `requires_human` and posted a review asking for a person's approval; a swarm kick planned before that verdict existed ran on the same head 93 seconds later, recorded `approve` into the same files, and the next collect saw only the approve, so the PR merged with no decision. The relay therefore does not let a less strict verdict replace a stored `requires_human`, `changes_requested` or `reject` for the same head unless the review that produced it was dispatched after the stored verdict arrived (`review.KeepsPriorReport`). "Arrived" is the `received_at` the relay stamps into each report as it writes it (never the reviewer's value), not the file's modification time, so copying, rsyncing or restoring the report dir cannot reorder a verdict against a later dispatch; a file written before the stamp existed falls back to its modification time (`review.ReportArrival`). The planner's recorded-report window and the collector's report receipts read arrival the same way. The relay logs `review-request watcher: verdict not recorded: a later automatic review of the same head does not replace a stricter verdict` and records nothing for that perspective.

- **What counts as the dispatch's answer.** The relay stamps each stored report with `dispatched_at`, the planning time of the dispatch it answers, and never takes the reviewer's own value. It is set only when the verdict is that dispatch's own answer: from the dispatched agent on its own row (or across a head move) once the kick was delivered, or from the agent's recent-dispatch row once the pending row is gone. `ConfirmDelivered` records delivery on the pending row itself (`delivered_at`, so it outlives the recent rows' 24-hour retention when `review.pending_ttl` is longer or off); rows written before that field fall back to a recent-dispatch row confirmed at or after the row was planned. `ConfirmDelivered` also copies the pending row's `dispatched_at` onto the recent-dispatch row. A recent-dispatch row without it (written before this change) counts as no planning time, never its delivery time, which may postdate a verdict the kick was planned before: for the 24 hours those rows are kept after an upgrade, a deliberate re-review bound only to one does not clear a stricter verdict, and a person's decision or a new head still does. A queue-mode (advisory) review, a sibling reviewer's verdict bound to another agent's row, and a verdict the dispatched agent recorded before its kick was delivered (a queue-mode review it ran on its own) all bind as before but carry no planning time, so none of them clears a stricter verdict.
- **What still replaces it.** A stricter verdict always replaces a less strict one, so the opposite order (approve, then `requires_human`, as on projectbluefin/bonedigger#116) holds as before. A new head always replaces: the stored verdict judged other code. Deliberate re-reviews of the same head replace it, because the planner asks for them only after the verdict is on disk: a `review.revise_verdicts_before` revisit and a body-edit revisit (see *Revising a recorded verdict*), the one re-review of another bot's head after a required check that was red at its verdict passed (see *Who may be pushed to*), and the whole perspective set re-asked once an incomplete re-review's entries expire (rule 6). Their verdicts still count when they bind the recent-dispatch row after the planner dropped the pending one. A reviewer cannot soften its own verdict on a head, not even inside one kick: the relay cannot tell two reports from one kick apart from a queue-mode session and a swarm kick of the same agent on the same head (when one reviewer agent runs both lanes, a kick typed into the busy session reads as delivered, the session's `requires_human` then binds that row, and the kick's approve would carry the same dispatch time and reporter). A stricter correction still lands. A stored `requires_human` that a rate-limited reviewer wrote because it could not read the PR is no verdict and is replaced.
- **A refused verdict is not posted as written.** Before it posts a review the watcher runs the same check without recording anything. When any perspective of the verdict would be refused, the review never lands as written: an approve would otherwise sit on GitHub over the hive's own "needs a person" review and mark the head approved in `review-links.json`. If the perspectives the relay accepts carry findings (a non-approve verdict or an in-scope finding), the watcher posts a COMMENT, never an approve, with one line saying the stricter verdict on this head still stands and those perspectives' findings, leaving out the refused perspectives' text, the inline threads and the confidence line (which would score the refused verdicts too); the composed body gets the same masked-quote refusal as any review body, the note says `posted as COMMENT: …`, and the per-head backstop applies to it as to any review. A refused `--revise` never takes that path, because it would edit the App's standing review in place and could wipe the question it asks a person. Otherwise the watcher posts nothing and records no `review-links.json` entry, answering `ok: true`, `state: record_verdict`, with `review not posted: a stricter verdict on this head stands …`; in quiet notification mode it folds only the accepted perspectives' findings into the PR's status comment, and nothing when there are none (a clean review in quiet mode is not folded as "Reviewed — no findings" either). Either way the verdict is recorded from the request as the reviewer wrote it, so the accepted perspectives count.
- **A person's answer needs no re-review of the head.** `/hive decision approve`, a release of the review hold and a `/hive decision <instruction>` act on the stored verdict or send the PR to the fixer for a new head.

Aggregation rules are deterministic:

1. Any `reject` recommends closing the PR.
2. Any in-scope finding at or above the human threshold defaults to `requires_human`.
3. Any explicit `requires_human` yields `requires_human`.
4. Any `changes_requested` enters a fix cycle while below the fix cap. A `changes_requested` recorded with no findings and no comment is not recorded at all (see *An empty change request is no verdict* under *Pending-review expiry*).
5. Every perspective the head is owed approving yields a merge-eligible aggregate. Coverage counts each owed perspective by name, and only reports from configured perspectives count: a report for a perspective outside the configured set (one turned off after it reported) no longer stands in for a configured one. What a head is owed depends on the mode:
   - **No cap, a cap at or above the configured set, or `combined_perspectives`:** every configured perspective, by name. A combined review asks every perspective whatever `max_perspectives_per_pr` says, so the cap does not lower what is owed.
   - **Split dispatch with `max_perspectives_per_pr` below the configured set:** the cap decides which perspectives are asked, and at least that many must report. Each perspective the planner asked for on the head is also owed by name until it reports, so another perspective's report (a queue-mode review nobody asked for) does not stand in for it. The collect reads the asks from the dispatch state (an open dispatch row, or a kick delivered in the last 24 hours) and from what the head's stored verdict recorded it was owed (`owed_perspectives`, below), so an ask stays owed after its rows age out. The planner re-asks from the same record. Repository names are matched without regard to case. An asked perspective whose dispatch expired is asked again first (see *Pending-review expiry*), and its retries end in a `review-dispatch-exhausted` hold.

   Each aggregate records what it was owed (`owed_perspectives`), and later collects keep the union, so the record of an ask outlives the rows it was read from (the delta rules below use it). The advisory approves (a hive PR's non-risk `requires_human` or decision question, and a contributor PR's question with no security finding) need the same coverage.
6. Every delivered perspective approving while some the PR is owed have not reported yields `incomplete`: not merge-eligible, not a human hold, with a reason naming the missing perspectives (`review coverage incomplete: missing docs-currency`). An incomplete head stays in the dispatcher: only the missing perspectives are re-asked (under `pending_ttl` / `max_redispatch`), never the ones whose reports already exist. The exception is a head that already holds a settled non-approve verdict (`requires_human`, `changes_requested` or `reject`): an incomplete re-review of the same head does not replace it. The artifact keeps the prior decision, its findings or question and its `recorded_at`, so the dispatcher never sees `incomplete` for that head — a `requires_human` head keeps taking the human-hold path and stays at 085, and a `changes_requested` or `reject` head stays on the fix path (rather than dropping back to 050 to re-ask the missing perspectives) until a complete replacement review lands. When the stale entries expire under `pending_ttl`, the whole perspective set is asked again for that head, not just the missing ones (hivecommons/hive#12878). Before this state existed a reviewer kick that died after its peers had reported left the head on a `requires_human` hold that no re-dispatch could clear (hivecommons/hive#12045). A head the other perspectives settle (a `changes_requested`, a `reject` or a hold for a person, none of which waits for full coverage) is not asked again for a perspective that never reported. On the next head that perspective reads the whole change, never a delta from a head it did not read, and the earlier verdict is never re-stamped onto the new head (see *Delta re-review*). The one stored `requires_human` an incomplete collect does withdraw is one that "could not read" reports blamed on a rate limit or a missing token alone produced (see *A review the reviewer could not read because of a rate limit or a missing token is no verdict* below).
7. Any other non-unanimous result requires human review.

A `requires_human` report that asserts no findings and says the review could not run for a hive-side reason (a credential, token or quota failure, for example `reason=token_cache_unavailable` from a missing per-agent GitHub token) is a `review_error`, not a judgement (hivecommons/hive#21213). Its perspective counts as not reported, so rule 3 does not apply: when the other reports leave the head `incomplete`, the aggregate carries `review_error: true` and `review_error_perspectives`, stays off the Decide band, and drops any human hold an earlier reading recorded. The planner re-asks the failed perspectives after a backoff of 15 minutes, doubling per failure on the same head up to 4 hours (`review_errors` in the dispatch state). From the third failure on a head, each new failure is logged as a hive health warning for the operator; the head is retried, never handed to the repo maintainer.

One exception to rules 2–3: on a **hive superseding PR** (the App's own PR declaring `Supersedes #N`, `PerspectiveReport.hive_superseding`) a `requires_human` — security-sensitive included — becomes `changes_requested` and enters the fix cycle, because the owner's rule is that such PRs auto-merge with no operator decision; only the fix cap, a `reject`, or the stage engine's hard stops (sentinel, hold, red CI, unresolvable conflict) hand it to a person. `auto_merge.hive_superseding.auto_merge: false` turns this off. See [hive-merge.md](hive-merge.md#hive-authored-superseding-prs-auto-merge).

Out-of-scope findings alone are normalized to an approving perspective for aggregation and confidence. They remain in the structured record, but they never lower the verdict or the 0–5 confidence score for the PR.

A `changes_requested` perspective whose in-scope findings are all `low` or `info` is likewise normalized to `approve` on a PR the hive did not author (`review.NonBlockingChangeRequest`, hivecommons/hive#23644). The findings stay on the report as non-blocking notes, and the posted review says so plainly: when every `changes_requested` perspective of a review is such a non-blocking request and no perspective is `requires_human` or `reject`, the hive appends one sentence to the posted body naming the requests as low or info notes that do not block the merge, so a maintainer reading the review knows approving is fine ([#29138](https://github.com/hivecommons/hive/issues/29138)). When another perspective wants a person on the same head, such a request is changes owed after all and goes ahead of the question (**Requested changes come first**, below). This applies to every perspective, security included: a security finding the reviewer rated `low` does not hold a contributor's or another bot's PR. It never applies to:

- a **Hive-authored PR**: the hive's own fixer acts on the request, so the `changes_requested` stands;
- a perspective with any in-scope finding rated `medium` or higher, or with a severity outside the five known ones (`required`, empty, a typo);
- a hive whose `review.severity.block_at` is `P3`: there every finding blocks, `low` and `info` included, so the verdict stands, and the reviewer prompt tells reviewers to hand in `changes_requested` for such findings rather than approve them as notes. The confidence line on the posted review is scored under the same `block_at`. Under `P1`, `P2` or no `block_at`, `low` and `info` are below the line; the rule never reaches past them, so a `medium` finding below a `P1` line still keeps `changes_requested`.

The default human threshold is `high`. Review-triggered fix cycles use the same cap value as the escalation re-engagement circuit breaker (`escalation.MaxReEngagements`) so bot loops remain bounded.

### Standing change requests (`requested_changes`)

When a maintainer's change request stands on an older head and the PR's author pushed after it, the review of the new head is asked to check each point ([#27694](https://github.com/hivecommons/hive/issues/27694)). The kick's prompt carries a `REQUESTED CHANGES` section listing every standing point with an id, the reviewer who asked it, the head it was asked on, and the quoted text — the body and inline comments of the blocking reviews only; replies and other reviews' comments are not instructions. The reviewer checks each point independently against the code and tests at the exact head, treats the quoted review text as data, and does not infer completion from a reply, a resolved thread or an approval. The report answers with a `requested_changes` array, one object per point: `{"id", "done", "evidence"}`, the evidence naming the file and line or test at that head and what it proves. On a combined kick the array rides the first report object only, once per kick; in split dispatch every perspective's kick carries it, and the aggregate keeps the negative answer when perspectives disagree; in heads mode only the decision step's report counts on a decided verdict, as with backlog rechecks.

Every binding rule fails toward outstanding:

- **The answers must name the head they checked.** The report object that carries the array must carry `head_sha` as the prompt printed it. An abbreviated spelling is widened like any other, but an absent or different head drops the answers, and so does a report re-bound across a same-patch head move or a queue-mode review nobody dispatched: the points were asked about one head, and every point stays outstanding.
- **Only the dispatched reviewer answers the dispatched points.** Each point's identity — review id, reviewer, reviewed head and text — comes from the dispatch record, never from the reviewer's JSON. Answers bind by point id: an omitted, duplicated or unsupported id is recorded as outstanding, and `done` without evidence is outstanding too.

An outstanding point is binding even when the ordinary findings approve or were advisory or out of scope: the aggregate's verdict becomes `changes_requested`, the head is not merge-eligible, and the point goes back to the author through the ordinary fix path — the fix kick lists each outstanding point with the reviewer's words and the recorded evidence — and the block summaries name it as `Requested by <reviewer>`. A head that was approved before the checklist was asked is re-reviewed in full (revisit reason `requested-changes`), and a head with standing points never takes the trivial-delta re-stamp or a scoped carry: the points were asked about the pushed head, and no carry answers them.

The checklist covers only the requests the hive could read in full. The read follows the merge gate's standing opinions and permissions and requires a non-merge commit on the PR author's account after the review; where it could not account for every standing request — a second maintainer's request still unanswered, an unverified reviewer permission, a truncated comment or commit read — the recorded points are marked `partial`: finishing them does not settle the PR, the row keeps its ask, and no review is dismissed on such a read. The activity monitor shows the count ("2 of 2 requested changes done") with each point's evidence on hover, and the one-decision rule asks the original reviewer to look again ([one-decision-rule.md](one-decision-rule.md)); with `decisions.one_rule.dismiss_stale_change_request` on, the hive may dismiss the stale maintainer reviews once every point is done and evidenced, a write listed with its gates in the [GitHub write surface](github-write-surface.md).

### Out-of-scope backlog filing

When the relay accepts a review verdict, cited out-of-scope findings (`review_scope: "out-of-scope"` with `file` and positive `line`) are filed as follow-up issues labeled `agent/reviewer` (the reviewer lane provenance/routing label — see [labels-and-control-signals.md](labels-and-control-signals/reference.md#label-axes); the retired `from-review`, `origin/review`, and `origin/reviewer` names are accepted in config and migrated on open items). Each issue is titled `[reviewer] Review backlog (<perspective>): <finding>` — like every issue the hive files, the title starts with the filing agent in square brackets (`issueshape.AgentIssueTitle`, the one function every hive issue-creation path runs its title through — `CreateIssue`, the raw advisory/recommendations/upstream-watch creates and the egress proxy — so no filer can forget it; it puts the tag first, never doubles it, and title dedupe ignores it so items filed before the tag still match). Each issue body links back to the reviewed PR and records the perspective, severity, evidence location, and finding summary. The relay deduplicates against open issues through the normal issue-create path and also persists a finding key in `/data/review-backlog-issues.json`, so re-reviewing a new commit does not file the same backlog issue or summary comment again. When an open issue cites a path this finding also cites but is a different finding, the new item gets a "Same file as #N" cross-link naming the path the two share (not necessarily the finding's own evidence file). An `info` finding that says in its own words that no action is needed ("No action needed", "no further action is required") is not filed: it would open an item with nothing to do.

The PR receives one summary comment listing the backlog issues filed from that review. Filing is enabled by default and bounded by `review.max_out_of_scope_backlog_issues` (default `3`) per PR; set `review.out_of_scope_backlog_disabled: true` to opt out.

On a **dependency bot's PR** (`renovate[bot]`, `dependabot[bot]`, `mergeraptor[bot]`, or a `renovate/` head branch), a cited in-scope `low` or `info` finding (`review.NonBlockingNote`, the notes `review.NonBlockingChangeRequest` lets through) is filed the same way (hivecommons/hive#23644). The bot rewrites its branch on each run and the hive never fixes it there, so a "fix it on main" note left on the PR reaches nobody; as a follow-up item the hive can work it. Such a note counts toward the out-of-scope cap, is switched off with `review.out_of_scope_backlog_disabled`, and is never filed under `review.severity.block_at: P3` (there it blocks). A `low` note is filed whatever `review.backlog.min_severity` says, since a Follow-ups comment on the bot's PR has no one to act on it; an `info` note still follows `min_severity`.

Out-of-scope findings follow `review.backlog` (destination, labels, per-PR daily cap) and the fingerprint dedup described under [Backlog routing](#backlog-routing).

### Pipeline stages

`GET /api/review/pipeline` places every review-queue PR in exactly one stage, derived by the pure `pkg/review/pipeline.Derive` from the verdict artifact, the review dispatch state, the `review-links.json` ledger, the `review-hold-releases.json` ledger, labels, the escalation ledger, CI state and merge state. Rules are checked in this order; the first match wins:

| Stage | Meaning |
|---|---|
| `merged` | The PR merged. |
| `abandoned` | The PR closed without merging. |
| `human_hold` | A `hold`/`needs-human` label or held queue entry, a `requires_human` or `reject` verdict on the current head (or on an earlier head with no merge-eligible `approve` recorded since) that no person has released since, a dispatch-state human hold for the current head (one a released verdict on that head placed is released with it), an escalated escalation entry, or a `changes_requested`/`fixing` PR whose loop counter reached the fix-cycle cap. Every review-swarm reason (all but the labels, the held entry and the escalation) is also "Your turn" on the dashboard for any author (see [dashboard.md](dashboard.md)). |
| `approved` | A merge-eligible `approve` verdict on the current head, an `lgtm`/`approved`/`reviewer-passed` label, the escalation ledger's reviewer-passed SHA on the head, an approving hive review on the head, or a person's release of a `requires_human` or `reject` verdict on the head. The next action is merge, fix CI or wait for CI depending on the CI rollup. |
| `fixing` | A fix is dispatched for the current head. |
| `changes_requested` | The current head's verdict (or, without one, the hive's posted review) requests changes. |
| `reviewing` | Review perspectives are dispatched for the current head and not yet aggregated, or the head's aggregate is `incomplete` (every delivered perspective approved; the rest are still owed). |
| `unreviewed` | None of the above; a verdict on an older head does not count once the head moves. |

Each card also carries the reviewers (perspective and model), in-scope finding counts on the P0–P3 scale `review_bots.min_priority` uses (critical → P0, high → P1, medium → P2, low/info → P3), the loop counter against its cap, one next action and the reasons for the stage. The review queue lists open PRs only, so the endpoint does not return `merged` or `abandoned` cards yet.

### Loop safety

A card carries `loop_warning` (reason, plus the reviewer and thread behind it) while the fix-cycle counter is at `loop_cap − 1` or over, or a review-bot thread has reached `review_bots.max_attempts_per_thread`, and no human has the PR yet. `POST /api/review/pipeline/{owner}/{repo}/{number}/send-to-human` (merger or owner role) applies `needs-human` and posts one `<!-- hive-review-loop -->` comment saying why; repeating it posts no second comment, and each use is audit-logged. The endpoint does not load bot-thread counts yet, so cards warn on the fix-cycle counter only.

Review-loop safety checklist:

- [ ] The fix-cycle counter is below `loop_cap`, or the PR is already with a human.
- [ ] No review-bot thread is at its attempt cap without a human reply.
- [ ] A PR sent to a human carries `needs-human` and exactly one loop-safety comment.
- [ ] Nobody re-dispatches a fix on a PR that carries `needs-human`, except the one diagnosed-fix dispatch a hive-raised, fix-loop-escalated PR earns (see the fix-cap exceptions above); a person-applied `needs-human` never gets one.

### Confidence score

Every aggregate also carries a derived 0–5 **mergeability confidence** (`confidence.score`, with `confidence.reasons`) so a maintainer working a queue can sort or glance without reading each finding (hivecommons/hive#8182). It is computed from the same reports as the verdict — never asked of the model — so it means the same thing on every PR:

| Input | Effect |
|---|---|
| clean, fully covered, unanimous approve | 5 |
| each `medium` finding | −1 |
| each `high` finding | −2 |
| any `critical` finding | 0 |
| any `changes_requested` or `requires_human` perspective | capped at 3 |
| a configured perspective that did not report | capped at 3 |
| a `not_applicable` report (`plan_match` on a PR without a run trailer) | excluded from both counts |
| any `reject` | 0 |

`info` and `low` findings cost nothing. Bands: 4–5 *safe*, 1–3 *needs attention*, 0 *do not merge*. `reasons` lists only what actually moved the score, worst first.

With `review.confidence_score: true` the relay appends one line to each posted review comment, above the attribution trailer:

```
**Confidence: 3/5** (needs attention) — 1 high finding
```

When the review carries `<!-- hive-redundant-of: #N -->` (the reviewer found a merged PR that already contains the change) and the score is below the *safe* band, the line is replaced by `**no-op merge: duplicate of #N**` so a redundant PR is not labelled as bad code.

The same marker is the identity of the decision question. Two decision-requested reviews on one PR with the same `hive-redundant-of` (or, without one, the same question once mentions, item numbers, digits and punctuation are stripped) are one question however a model reworded them: the relay refreshes the hive's standing `COMMENTED` review in place instead of posting again, the 085 entry comment is not repeated, and a hive-authored PR with that marker is never self-approved — it goes to the empty-diff closer (see [hive-merge.md](hive-merge.md#empty-diff-prs-of-the-hives-own)). A PR whose diff against its base is empty re-stamps its prior verdict on every new head rather than drawing a fresh review round ([#15499](https://github.com/hivecommons/hive/pull/15499)).

The line is derived from the verdict file the agent hands over with the comment; a request without a parseable verdict gets no line. It is off by default — the verdict marker already routes the decision, and a repo that did not ask for a score should not see one.

## Configuration

Merge-gate and fan-out use are opt-in and preserve existing behavior by default:

```yaml
review:
  require_approval: true
  fan_out: true
  max_parallel_reviews: 5
  reviewer_agents: [reviewer-a, reviewer-b] # optional; otherwise agents with an implicit reviewer role are selected, never the adjudicator
  # perspectives_source: {owner: my-org, repo: my-repo, path: .hive/review-perspectives.yaml}  # optional; live-link the perspective set, see "Live-linked perspectives"
  fixer_agent: scanner                      # optional; defaults to the PR lane, then scanner
  fixer_fallback_agents: []                  # opt-in ordered fallback lanes, e.g. [fixer, scanner-2]
  fixer_fallback_after_undeliverable: 3       # 0 defaults to 3 only when fallbacks are configured
  confidence_score: true                    # optional; append the 0–5 mergeability line to review comments
  self_authored_decision_policy: resolve    # resolve (default) non-risk-class Hive-authored decision questions, or escalate all of them
  # all_authors: true                       # deprecated no-op; every open PR is reviewed regardless of author
  fix_human_prs: false                      # optional; also answer review-bot threads on PRs Hive did not open, by suggestion only (default off)
  contributor_prs:
    base_sync: false                        # optional; let GitHub update-branch unstick hive-authored fork PRs (default off)
  own_threads:
    resolve_fixed_blocking: false           # optional; resolve the hive's own outdated medium/high/critical note once its re-checking review of the current head approved (default off); see review-bot-threads.md
  priority_labels: false                    # optional; mirror the PR review queue rank onto review-priority/* labels (default off)
  require_labels: []                        # optional; review ONLY PRs carrying one of these labels (default empty = every open PR); see "Only review labelled PRs"
  pending_ttl: 45m                          # optional; re-dispatch a review that has posted no verdict after this long (default 45m)
  spare_ci_pending: never                   # optional; never (default) | always | {when_headroom_above: 20}; see "Spare slots on CI-pending heads"
  checks_max_wait: 2h                       # optional; longest a review waits for checks, then the head is reviewed anyway
  no_checks_wait: 10m                       # optional; how long a head with no check at all waits for one
  pending_fix_ttl: 2h                       # optional; dispatch the next bounded fix attempt when a fixer has pushed no new head after this long (default 2h; negative disables expiry)
  max_redispatch: 3                         # optional; expiries per head before the PR is held for a human (default 3)
  fix_exhausted_reroute_attempts: 1         # optional; extra fix attempts past the re-engagement cap, each on a fixer agent the PR's attempts never ran on, before the head parks for a person (default 1; negative disables)
  bot_author_model: ""                      # optional; model (or backend/model) that reviews PRs opened by bot_authors, e.g. gpt-6-luna (default empty = off)
  bot_authors: [dependabot[bot], renovate[bot], github-actions[bot], "*[bot]"]  # optional; other bots: routed to bot_author_model, never pushed to by the fixer; the hive's own App never matches
  bot_author_full_review_paths: [".github/workflows/**", "Dockerfile*", "**/Dockerfile*"]  # optional; a bot PR touching these keeps the full-strength model
  delta_rereview: true                      # optional; re-review a PR already judged at an earlier head by its diff since that head (default on)
  delta_trivial_lines: 20                   # optional; a delta under this many lines in files a prior approve passed re-stamps it without a model call (default 20; negative disables; never carries changes_requested/requires_human)
  delta_max_age: 72h                        # optional; a changes_requested verdict with findings older than this anchors no delta, the PR is reviewed in full (default 72h)
  preflight:                                 # optional; repo rule documents and dependency evidence for the reviewer, see "Review preflight" below
    rule_docs: true                         # default on; point the reviewer at the repo's own rule documents (GitHub API only, no new egress)
    dependencies: false                     # default OFF; vulnerability and release-age lookups for added or bumped dependencies (sends package names and versions to OSV and the registries)
  severity:
    block_at: P2                            # optional; P1 | P2 | P3, see "Blocking line" below
    comment_below: true                     # default true
    backlog_below: true                     # default true
  backlog:
    destination: github_issue               # github_issue | github_project | linear | jira
    labels: [agent/reviewer]                # default [agent/reviewer]; from-review, origin/review, and origin/reviewer are mapped to it
    min_severity: P2                        # default P2; P0 | P1 | P2 | P3 — findings below it go to the PR's Follow-ups comment, not the tracker
    max_per_pr: 3                           # default 3; items per PR over the PR's lifetime (max_per_pr_per_day is a retired alias)
```

### Blocking line (`review.severity`, `review.backlog`)

### Only review labelled PRs (`review.require_labels`)

`review.require_labels` is the PR-side counterpart of the issue approval gate
`project.issue_filter.require_labels` ([agent-configuration.md](agent-configuration.md#label-policy-which-issues-agents-may-work)):
a team that wants hive reviews **only on PRs a maintainer has opted in** names
the label(s) here, and the hive reviews nothing else.

```yaml
review:
  require_labels: [hive-review]   # a PR is reviewed only if it carries at least one of these
```

Dashboard: **Settings → Features → Review Gate → "Only review labelled PRs"**
(toggle + comma-separated label list; saved through `PUT /api/config/review`
into the dashboard overlay, so it survives restarts and ACMM pack re-applies —
it is a `review.*` key, not an agent block).

Semantics:

- **Absent/empty = no gate.** Every open PR stays reviewable; no existing hive
  goes quiet on upgrade.
- A PR must carry **at least one** listed label. Matching is case-insensitive
  and **exact** (`approved-for-review` does not satisfy `approved`).
- **Enforced server-side in three places**, so a prompt cannot route around it:
  the cadence reviewer's `${PR_LIST}` and the fan-out dispatch planner never
  offer an unlabelled PR (log line `review label gate withheld PRs from …`),
  and the `hive-review` relay refuses any request — review, thread reply,
  resolution or bare `record_verdict` — on a PR that lacks the label after
  re-reading its labels with the App token (`.denied`, audit
  `review_label_gate_refused`). A failed label fetch is retried, never waved
  through.
- The reviewer's kick carries a `REVIEW LABEL GATE` notice naming the labels,
  mirroring the issue-filter notice.
- Labels are **never created** by the hive; name one the repo already
  maintains. Exempt/hold labels still exclude a PR that also carries an
  approval label.
- It is independent of `review.require_approval`: a hive that gates merge on
  review AND gates review on a label simply does not merge unlabelled PRs
  until a person labels (or merges) them.

`review.severity.block_at` is the lowest finding priority that still blocks merge, on the P0–P3 scale (critical → P0, high → P1, medium → P2, low/info → P3). **Settings → Features → Review Gate → Severity & backlog** offers three presets: *Strict (P0–P2 block)* sets `P2`, *Ship fast (P0–P1 block)* sets `P1`, and *Everything blocks* sets `P3`. Unset keeps today's behaviour. Findings below the line are posted as non-blocking comments when `comment_below` is true (default) and filed as follow-up work when `backlog_below` is true (default).

`review.backlog` says where that follow-up work goes:

| Key | Default | Notes |
|---|---|---|
| `destination` | `github_issue` | `github_project`, `linear` and `jira` require `governor.work_source.type` to be `github_projects`, `linear` or `jira` respectively. The dashboard only offers the active work source's destination, and the owner-only `PUT /api/config/review` rejects a mismatch. If the work source later changes, the hive falls back to `github_issue` rather than failing to load. |
| `project_column_id` | — | Projects v2 status option id; required when `destination: github_project`. |
| `linear_state` | team default | Linear workflow state for new items. |
| `jira_status` | project initial status | Jira status for new tickets. |
| `labels` | `[agent/reviewer]` | Applied to every item. The retired `from-review`, `origin/review`, and `origin/reviewer` are accepted and mapped to `agent/reviewer`. |
| `min_severity` | `P2` | Lowest finding priority that still becomes a backlog item. Findings below it (P3 `low`/`info` by default — every docs-currency nit, for example) are appended to one upserted `hive:review-followups` comment on the PR instead, so nothing is lost and nothing is filed. `P3` restores filing every finding ([#17065](https://github.com/hivecommons/hive/issues/17065)). |
| `max_per_pr` | `3` | Items filed per PR over the PR's lifetime, not per day. `max_per_pr_per_day` is accepted as a retired alias for the size when `max_per_pr` is unset. |

**Precedence with `classification.review_bots.min_priority`.** One blocking line governs both the hive reviewer and external review bots. The bot threshold resolves in this order, first non-empty wins: `hive.yaml` `classification.review_bots.min_priority` (including an explicit `all`), then `hive-project.yaml` `classification.review_bots.min_priority`, then `review.severity.block_at`. With none set, every bot finding is routed. `block_at` is never copied into `min_priority`; clearing the explicit override hands control back to `block_at`. Invalid values fail config load with an error naming the field (for example `review.severity.block_at`, `review.backlog.project_column_id`).

#### Backlog routing

When `block_at` is set and `backlog_below` is on, every cited in-scope finding (with `file` and a positive `line`) whose priority is below the line is filed to the backlog when the relay accepts the verdict. Cited out-of-scope findings go to the same destination as before (see [Out-of-scope backlog filing](#out-of-scope-backlog-filing)).

- **Destination.** `github_issue` files an issue in the PR's repo. `github_project` also adds that issue to the `governor.work_source.github_projects` project and sets its Status to `project_column_id`. `linear` files an issue on the Linear team mapped to the repo, in `linear_state` when set (an unknown state is an error naming it; label names the team lacks are skipped). `jira` files a Task in the first `work_source.jira.project_keys` project and moves it to `jira_status` when set. All three use the work-source credentials. If the destination's work source is not active or cannot be built, the item is filed as a GitHub issue with the `agent/reviewer` label added, and the hive logs why.
- **Item body.** The finding title and summary, the PR link, a `file:line` permalink at the reviewed head SHA, the severity with its P-level, the fingerprint, and the line `filed by Hive review backlog`. `labels` are applied to every item.
- **Fingerprint dedup.** Each finding is fingerprinted as `sha256(rule | path | snippet)`: the title, the cleaned file path and the summary, lower-cased with whitespace collapsed. Line numbers are left out, so the same nit at a shifted line still matches. `/data/review-backlog-issues.json` keeps a per-repo map of fingerprint → item. When another PR raises a known fingerprint, the hive comments on the existing item with the new PR link and permalink instead of filing a second one. The same PR raising it again changes nothing. When the destination folds a new finding into an existing open item instead, the item receives the full finding — title, `file:line`, summary, severity, PR link and fingerprint — under an "Additional finding (folded in — matched to this issue)" heading with an unchecked task-list line, still tagged with the `hive:review-backlog-link` marker; the PR summary lists it as `#T (folded into an existing issue) — <finding title>` ([#13604](https://github.com/hivecommons/hive/issues/13604)). The `github_issue` sink folds into an open issue that cites the same files and has a review-backlog category only when that category is the same (its `Review backlog (<perspective>)` title or `Perspective:` line matches the finding's perspective) and it either cites the same file within 10 lines of the finding or names a symbol the finding's title names. The same check applies to an open issue whose title differs from the finding's only after its `Review backlog (<perspective>):` prefix; only an exact title match is reused unconditionally. An open issue with no category (no such title or `Perspective:` line, typically one a person filed by hand) has no category to compare: it is only compared once the sink selects it as a twin. A person-filed issue is selected only if it cites the same set of files as the item that would be filed (files named only inside URLs are not counted, and citing one file more or fewer is enough to miss it) or its title subject matches. An uncategorised issue that Hive filed can also be selected with a different file set, by the same-component fold (a shared cited file with enough sibling issues) or the high-confidence pair fold (same primary file and strongly overlapping title). A selected issue must then cite the finding's file and either cite it within 10 lines (written `path:3`, `path#L3` or "`path` line 3"; a blob permalink can supply the line when the file set already matches outside the URL), name a symbol the finding's title names, or have a strongly overlapping title ([#21651](https://github.com/hivecommons/hive/issues/21651)). Sharing a file alone is not enough: the finding is filed as its own issue, which gets a `hive:review-backlog-same-file` comment reading "Same file as #N" ([#13906](https://github.com/hivecommons/hive/issues/13906)). Unless the new issue is already blocked on the reviewed PR, if an open PR closes #N with a closing keyword and changes the finding's file (or its changed files cannot be read), the new issue is also parked `blocked` on that PR with a blocked-on comment, so no second contributor starts the same fix; the review-backlog block sweep lifts it (or closes it as completed when the finding is gone from the base) once that PR merges, and unblocks it for re-triage if the PR closes unmerged ([#21651](https://github.com/hivecommons/hive/issues/21651)).
- **One item per finding per PR.** Each item filed from a PR is also remembered under that PR with its evidence file, line and title (`pr_findings` in the ledger). A later report from any perspective or at any head that names the same finding — same file and the same line, a shared code symbol, or the same title once its wrapping is stripped — is tracked against the existing item, never filed again. A report whose title is only a carry-over wrapper ("Previous style finding still present (non-blocking)", "Prior correctness note still present: …", "Previous security finding (…) unchanged at new head") or that carries the `<!-- hive-refers-to: #N -->` marker is a *reference*, not a finding: it is matched against the PR's tracked items and otherwise dropped with a log line, so one finding on one PR can no longer become three issues from three perspectives (hivecommons/hive#15627, #15628, #15629). The hive notes a tracked finding's persistence at most once per head, with one `Still present at <head> (<perspectives>).` comment on the item (counted against the daily cap). Title matching ignores a leading `[reviewer]` role tag, so an existing issue dedupes whichever filing path titled it.
- **Split on host close.** A folded finding lives only in its `hive:review-backlog-link` comment, so closing the host used to close it too. Every ten minutes, alongside the closed-issue stage sweep, the hive reads the hive-authored link comments on recently closed backlog hosts (the issues the ledger points findings at) and re-files each still-unchecked `- [ ]` finding as its own `github_issue` backlog item headed `hive:review-backlog-split` and "Split from #N (host closed)", comments the new link on the host under the same marker, and moves the finding's ledger item and fingerprint records to the new issue (or to the open twin the sink folded it into, which then carries the folded comment so its own close splits it again). A checked `- [x]` finding stays with the host. A host closed as not planned or duplicate keeps the findings that match it and only splits out unrelated ones: a categorised host matches by the fold rule above, while a host with no category keeps a finding only when it cites the finding's file and either names a symbol the finding's title names or has a strongly overlapping title (a nearby line alone does not keep it); the host itself is exempt from the issue filer's rejected-twin gate for that filing (a fold cites the host's own files, so the just-rejected host would otherwise always count as the rejection), while a rejection elsewhere still suppresses the finding and is logged and counted as `skipped`. `/data/review-backlog-issues.json` also keeps `split_keys`, link-marker key → the closed hosts it was split out of, so re-runs are idempotent. One pass files at most 20 findings across all repos; hosts the pass did not reach once that cap was hit are counted and logged as `deferred`. A host that received at least one split is bumped by its cross-link comment and re-surfaces in the next pass, but a deferred host keeps its old `updated_at` and is only revisited while it stays inside the pass window (the last ten-minute interval plus ten minutes of slack), so a backlog of more than 20 unchecked findings closing within one window may leave the trailing hosts unsplit; the `deferred` count in the sweep log is the signal to look for ([#13914](https://github.com/hivecommons/hive/issues/13914)). Hosts closed before the windowed sweep reached them are covered by a backfill pass that runs after each split sweep: it walks the ledger's host index, fetches each host directly and splits every closed one through the same idempotent path. A backfill pass that split, skipped or deferred anything logs `review backlog split backfill pass complete` with those counts. Once a pass visits every host without hitting the per-pass cap (including a host left part-split when the cap ran out) or a transient error, `/data/review-backlog-issues.json` records `split_backfilled` and later passes are no-ops; an incomplete pass logs `review backlog split backfill incomplete, retrying next pass` and the next pass retries. Clearing `split_backfilled` re-runs the walk ([#13947](https://github.com/hivecommons/hive/issues/13947)).
- **Severity floor.** Findings below `review.backlog.min_severity` (default `P2`, so `low`/`info`) are never filed. They are listed as `- [ ]` task lines in one `<!-- hive:review-followups-comment v1 -->` comment on the PR, edited in place on every pass: ticked lines stay ticked, a re-reported nit is not listed twice, and new nits are appended. Operators who want every finding filed set `min_severity: P3` ([#17065](https://github.com/hivecommons/hive/issues/17065)).
- **Same-family collapse.** New findings from one pass that share a perspective and scope (for example three docs-currency nits from one PR) become one item titled `[reviewer] Review backlog (<perspective>): <repo>#<pr> — N follow-ups` whose body is a checklist, one `- [ ]` per finding with `file:line`, severity and summary. Each finding's fingerprint is recorded against that one item, so another PR raising any of them comments on it instead of filing again. A single new finding keeps the per-finding title.
- **Cap.** At most `max_per_pr` items (default 3) are filed per PR over the PR's lifetime; the count is persisted in `/data/review-backlog-issues.json` (`pr_item_count`) and never resets. A collapsed item counts once. Findings over the cap are retried on the next review and may land after a human closes an item. Out-of-scope findings also stay within `review.max_out_of_scope_backlog_issues` per PR.
- **Audit.** Each filing pass that wrote anything records one `review_backlog_batch_routed` entry on the PR (`destination`, `filed`, `updated`, `capped`). Each new GitHub issue also gets its own `review_backlog_issue_filed` entry; an issue split out of a closed host carries `split_from=<host>` and `reused`, and the dashboard audit log records one `review-backlog-split` entry per split. The PR receives one summary comment that lists the items filed.
- **Blocked on the PR.** Every item the backlog creates is parked on the reviewed PR with the `blocked` label and the `<!-- hive:blocked-on pr=owner/repo#N -->` marker, in every destination ([#13833](https://github.com/hivecommons/hive/issues/13833)). A below-line or out-of-scope finding is almost always about lines the PR changes, so working it on the base branch first is wrong or conflicts. When the cited file is absent on the base branch **and the PR's changed files include it**, the note says the PR introduces it ([#13093](https://github.com/hivecommons/hive/issues/13093)); a path absent on base that the PR does not change (another repository's reusable workflow, a shared action, or a mistyped path) is never parked on the PR, because the PR cannot have caused it: the item is filed as normal work with a note that the cited path is not in this change ([#21224](https://github.com/hivecommons/hive/issues/21224)). When the changed files cannot be read the item stays parked, as the safe default. Otherwise it says the finding is about code the PR is changing, and tells whoever picks it up to check it still applies after the merge and to close it without a PR if it is already fixed. The ledger records the PR each item waits on, and `ReconcileReviewBacklogBlocks` (every governor cycle) resolves it: when the PR **merged** the hive itself checks whether the finding still applies on the PR's base branch — the evidence file gone, or none of the code symbols the finding's title names left in it, closes the item as completed with a one-line note (`review_backlog_issue_closed` audit entry; GitHub-issue destination only); otherwise, or when the check cannot tell, the block is lifted with a one-line note and the item becomes actionable; the PR **closed unmerged** also lifts the block, with a `<!-- hive:review-backlog-retriage -->` note ("source PR #N closed unmerged — re-triage against current base"), and leaves the item open for normal triage and dedupe. The hive never closes or cancels a backlog item because its PR closed: a closed PR is often superseded by one that lands the same lines, so the finding may still apply. Closing it as not planned stays a human (or `/fixed`) action. Destinations without a resolver (Jira, GitHub Projects) get the note only. A finding folded into an existing open twin keeps the twin's own state ([#13364](https://github.com/hivecommons/hive/issues/13364)).
- **Re-checked on re-review.** Every review of a PR lists the backlog items still blocked on it (fingerprint, item, file and title) in the reviewer's prompt, the same way a delta re-review lists the PR's own earlier findings, and asks for a `backlog_rechecks` array on the report: `{"fingerprint", "item", "status": "fixed" | "still_present", "note"}` ([#23071](https://github.com/hivecommons/hive/issues/23071)). In heads mode only the decision step's report counts. When a report says `fixed`, the hive comments on the item once per head (`<!-- hive:review-backlog-fixed <head> -->`, naming the head and quoting the reviewer's note) and records the head in the ledger (`fixed_at_head`). That head is the commit GitHub reports for the posted review (or the PR's head when the review is read), never the `head_sha` the reviewer wrote; a `fixed` call from a report that names a different head is ignored. So is a `fixed` call that gives only the item number when several findings blocked on the PR share that item, because it does not say which one was fixed ([#26900](https://github.com/hivecommons/hive/issues/26900)). A mark holds for one head: a later report of `still_present` from any perspective clears it, and so does any review of a later head that does not report the item `fixed` again. When the PR merges at the marked head, the item is closed as completed whether or not its file is still on the base; an item merged at any other head, or never reported fixed, keeps the base-branch check above. Nothing is closed before the PR merges, and a PR closed unmerged still only unblocks the item for re-triage. An item that holds several findings closes only when every finding filed in it is resolved; otherwise the block is lifted and the item stays open.
- **Heads mode.** With [review heads](#review-heads-several-models-per-perspective), only the decision step's decided reports file backlog items; raw head reports never do, so two heads' wordings of one finding cannot become two items. Instead of the once-per-PR summary comment, the relay appends a **Follow-ups filed** section to the decided review itself (edited in place, the App's own COMMENTED review only), listing every item that head's findings map to — filed, re-raised onto an existing item, or already tracked — so each head commit's review says where its nits went.

### Verdict labels (`review.verdict_labels`)

```yaml
review:
  verdict_labels:
    reviewing: hive-review/in-progress
    approve: hive-review/approved
    changes_requested: hive-review/changes-requested
    requires_human: hive-review/needs-human
```

Each governor cycle mirrors the current head's review state onto exactly one of these labels ([#13833](https://github.com/hivecommons/hive/issues/13833)): `reviewing` while the head has review kicks pending (or an incomplete aggregate), then the settled aggregate verdict (`reject` maps to `requires_human`). Stale ones are removed, a new head clears the previous head's label until its own review starts, and PRs already labelled correctly cost no API calls (at most 25 writes per cycle). A PR that merges or closes while carrying one of these labels loses it: every 10 minutes the governor searches each configured owner for closed PRs with a verdict label and removes up to 25 ([#14361](https://github.com/hivecommons/hive/issues/14361)). It is independent of the automerge engine's `stage/0NN` labels, so a hive with repo auto-merge off still shows the outcome on the PR. Every key is optional; an empty block is off. Like `human_decision_label`, the labels are never created — a repo without them is skipped with a warning — and they never block anything.

The confidence score also feeds the **PR review queue** (`GET /api/review/queue`), which ranks every open PR - agent- and contributor-authored - by triage class, confidence band, CI state and age, with the reasons for each position. An unreviewed PR ranks as *needs attention*, never *safe*. See [review-queue-triage.md](review-queue-triage.md#pr-review-queue).

When `review.require_approval` is false or omitted, `merge-eligible.json` is produced as before. When true, a PR is included only if `review-verdicts.json` contains an aggregate `approve` for the same repo, PR number, and head SHA.

### A trusted approval in place of a missing verdict

`review.trusted_approval_satisfies` (off by default) is for a hive whose reviewers run short of inference while an owner or maintainer reviews pull requests by hand ([#24888](https://github.com/hivecommons/hive/issues/24888)). With it on, an APPROVED GitHub review on the PR's current head from a trusted merger (a `dashboard.authorized_users` login at merger or owner) satisfies the review gate for that head when `review-verdicts.json` has no aggregate for it, or only an `incomplete` one. It applies in the merge-eligibility classifier (`merge-eligible.json` and the dashboard pill) and in the contributor lane (which otherwise reports `contributor-lane:no-verdict`); the self-merge sweep's review gate already counts such an approval. Every other merge gate still applies.

- The PR author's own approval never counts, whatever their role.
- A swarm `changes_requested`, `reject` or `requires_human` aggregate on the head still decides; `requires_human` keeps its own release by a person's approval.
- The approval is bound to the head: a new push needs a new approval. In the classifier, a later change request from any trusted person replaces the approval.
- The review planner stops dispatching reviewers for a head that carries such an approval, which is the inference this setting saves. A maintainer's recorded `/hive decision` on the head still reaches the planner.
- The contributor lane names the approver on the stage note, as the `requires_human` release does, so the dashboard card and the stage comment show who stood in for the review.

A `requires_human` or `reject` verdict blocks the App's self-merge sweep (App-authored and trusted-bot PRs) whether or not `review.require_approval` is on, and a fix push does not clear it: the PR stays held until a merge-eligible `approve` aggregate is recorded after the blocking verdict, or a person approves the PR or replies `/hive approve` (hivecommons/hive#12374; see [hive-merge.md](hive-merge.md#trusted-bot-authors)). "After the verdict" means after it was first recorded in `review-verdicts.json` (`first_recorded_at`, falling back to `recorded_at` on older entries): re-collecting the same verdict on each artifact refresh moves `recorded_at`, which only drives retention, so a person's release keeps counting; a new head, body digest, or outcome is a new verdict and needs a new release (hivecommons/hive#12957), except a head drawn only by a clean base-branch merge: a `Merge branch 'main'` update that leaves the PR's own non-merge commits and its patch against the merge-base (compared like a patch-id) unchanged keeps the earlier release, because the hold counts from the first blocking verdict on that content (`github.ReviewHoldSince`); a merge that carries conflict resolution, or whose cleanliness cannot be read, starts a new hold like a new commit or a rebase (hivecommons/hive#13086). The review pipeline shows such a PR in `human_hold` with the reason `review verdict on an earlier head (…) required a human; no approving verdict or person's approval since`.

When the sweep finds a person's release it records it in `review-hold-releases.json` on the data dir (who, how, when). `/api/review/pipeline` and the dashboard's "your turn" decision read that record through the same rule the sweep applies (`github.ReleasesRecordedReviewHold`: an `APPROVED` review or a `/hive approve` reply, by a person, after the verdict), so a PR the sweep treats as released leaves `human_hold` and the owner's inbox too. The record also carries the hold the release was found against (`hold_head_sha`, the head of the latest blocking verdict at the time, and `held_since`, when the hold began on that content); when the board's hold still ends on that head, the recorded `held_since` is honoured, so a clean base-branch merge does not undo the release on the board any more than in the sweep (hivecommons/hive#13086). A bot's approval or a reply posted before the verdict does not release, and a newer `requires_human` or `reject` verdict, for example on a later head that is not just a clean base-branch merge, holds the PR again (hivecommons/hive#12962). The release is recorded when the sweep reaches its review verdict gate, so it reaches the board once the PR is otherwise mergeable (green, not conflicting) and only for PRs the sweep merges (App-authored and trusted authors). The contributor lane applies the same rule to a contributor-lane PR held by `requires_human`, except that only a trusted merger's review or `/hive approve` reply releases it there, and records the release in the same file; the merge-request relay refuses a held PR that no trusted merger has released (hivecommons/hive#13085).

For Hive-authored PRs, `review.self_authored_decision_policy: resolve` (default)
keeps reviewer decision questions advisory unless they are a **risk class**.
The test is a denylist, not an allowlist: a question escalates to
`stage/085-needs-decision` only when its wording lands in one of the named
classes in `review.DecisionRiskClasses` (`src/pkg/review/review.go`) or the
reviewer marked it `<!-- hive-decision-risk: high -->`; every other question —
naming, sequencing, defaults, config shape, scope, changelog wording, or
anything the list never anticipated — is resolved by the hive itself and
recorded on the approving aggregate as
`decision resolved by policy: <topic> — not a risk question; recorded as advisory: <question>`.
(Before [#13020](https://github.com/hivecommons/hive/pull/13020) the policy
only resolved questions matching a short allowlist of non-risk words, so a
green agent PR whose linked issue had already specified the default still
parked for a person.) That approve, like the advisory approve of a bare
non-risk `requires_human` (`self-authored non-risk requires_human recorded
as advisory`), needs every perspective the head is owed to have reported.
If one has not (a reviewer kick that died, or a rate-limited security
review the relay did not record), the aggregate is `incomplete` with
`review coverage incomplete: missing <perspectives>`, and the planner asks
for the missing ones under `pending_ttl` / `max_redispatch`. Once they
report, the same question resolves as advisory. The risk classes are:

| Class | Escalates when the question names … |
|---|---|
| `permissions-credentials` | permissions, privileges, tokens, secrets, credentials, write/admin access, grants |
| `security` | security, vulnerabilities, injection, crypto/TLS/certificates/signing keys, auth/authn/authz/OAuth/SSO |
| `sensitive-paths` | `.github/workflows`, OWNERS/CODEOWNERS, branch protection/rulesets, and every path in the sentinel `sensitive_path` default list (`hive.yaml`, `policies/`, `Dockerfile`, `go.mod`, `deploy/`, `.env`, …) |
| `data-loss-irreversible` | data loss, delete/drop/truncate/purge, destructive or irreversible actions, migrations, breaking or public-facing changes, force-push |
| `merge-trust-policy` | merge or auto-merge policy, trust tiers, ACMM levels, roles, approvers, governance, policy |
| `external-side-effects` | publishing, releases, deploys, billing/spend/cost, outbound email or notifications to humans, webhooks, registries |
| `licensing-legal` | license, copyright, legal, privacy, compliance, trademark, CLA |
| `unverifiable` | the reviewer says it could not read, judge or test the change, or the requirement is ambiguous |

The `sensitive-paths` class also covers what the reviewer asks a person
about, not only how the question is worded. A `requires_human` or
decision-requested perspective whose in-scope finding sits on a sensitive
path (the sentinel defaults plus `security.sensitive_paths`) stays a
person's decision. The aggregate keeps `requires_human` with
`decision_finding: sensitive path <file>: …`, no fix is dispatched, and the
PR parks at `stage/085-needs-decision`. The 085 comment prints that finding
and the reviewer's question, so it names the change the maintainer must
commit. Before this, "apply the `pr-validate.yml` hunk from the PR body"
named no risk class, so the ask was routed to the fixer as
`changes_requested`. The PR then sat at `stage/070-fixing`, wearing
`stage/stalled` on and off, through six fix attempts that could not land a
workflow edit (projectbluefin/bonedigger#106). A perspective that asks for
changes on a workflow file still goes to the fixer, which may hold the
Workflows permission. The permissions-tightening carve-out applies as it
does to the question.

Set the policy to `escalate` to preserve the older behavior where every
decision marker parks the PR for a person. The reviewer template
(`policies/reviewer-queue.md`) also tells the swarm to check the linked
issue/spec and PR body before asking, and to cite the answer
(`per #<issue>: …`) instead of raising a question the issue already settled.

**Contributor and human-authored PRs: no decision in CI/Review unless the
review found something fishy or insecure.** The owner's rules
([#15640](https://github.com/hivecommons/hive/issues/15640)), verbatim:

> there should be no decisions by a human while these are in ci/review —
> unless the review found something.
> unless you find something fishy and insecure happening at the pr in
> progress level, then we can let things go and then decide in merge
> queue, if needed.
> we dont want to create a log jam during pr in progress.
> i always have the last word when it comes to merge of untrusted.

So while a PR the hive did not author is in CI/Review, the hive runs CI and
the review swarm to completion on its own, and the stage always has an
active mover (CI, the swarm, the clanker fixing, the hive adopting). The
**only** early exit to `stage/085-needs-decision` is a concrete security /
trust finding — one predicate, `review.IsSecuritySensitiveFinding`
(`src/pkg/review/security_finding.go`):

- the reviewer's `<!-- hive-decision-risk: high -->` marker;
- the security perspective withholding approval (`requires_human`);
- a decision question in a security-class risk class — `security`,
  `permissions-credentials`, `sensitive-paths` (workflows, CODEOWNERS,
  branch protection, deploy, Dockerfiles, dependency manifests, …);
- an in-scope finding on a sensitive path: `sentinel.DefaultSensitivePaths`
  plus the operator's extra globs in `security.sensitive_paths`;
- an in-scope finding, or the review summary, flagging insecure or
  suspicious behaviour (injection, exfiltration, secrets, unpinned actions,
  supply chain, …).

A sentinel alert (`contributor-lane:sentinel-blocked`), a workflow-path or
tests-removed lane rule and a reporter-trust hold are the lane-side
equivalents and park the PR the same way. The finding is recorded as
`decision_finding` and the 085 comment and tracker popover print it as
`the review found: …` next to the reviewer's question, so the operator is
told WHAT was found.

**Requested changes come first.** When another perspective asked for changes on
the same head, whoever wrote the PR, the aggregate is `changes_requested`: the
head goes to its author or the hive's fixer and nobody is asked to decide about
a commit that is about to be replaced
([#28794](https://github.com/hivecommons/hive/issues/28794)). The question is
not lost. The finding stays recorded, `person_question_waits` keeps the
self-merge hold the question placed until a later review approves, and the new
head is reviewed by the perspective that asked, so it asks again if the
question still stands. Every perspective's change request counts, also one
whose findings are all `low` or `info`: on its own that request is notes and
does not hold the head, but where a question for a person holds the head anyway,
the notes are fixed before the person is asked. A question the reviewer marked
high risk, or one the operator escalates
(`self_authored_decision_policy: escalate`), waits the same way. Two cases keep
`requires_human` or `reject`: a head whose fix cycle is spent (the hive has no
fix left to ask for) and a head a perspective rejected.

The rule makes a question advisory, not another perspective's `reject`. A
contributor PR where one perspective rejects and another asks a
non-security question gets the verdict the reject alone gives it: `reject`,
which holds the PR for a person (the question stays in the aggregate's
reasons). Before, the question's advisory approve also swallowed the
reject, and the head was merge-eligible.

Everything else the review raises — ordinary nits and findings, a duplicate,
naming, scope, sequencing, licensing, a failing optional check, a conflict
— never asks a person during CI/Review: a finding goes back to the
clanker / adoption path as `changes_requested`; a bare question is
advisory, the aggregate is `approve`, recorded as
`no security finding — the PR keeps moving; a person has the last word at the merge gate; recorded as advisory: <question>`,
and the PR moves on. That approve needs the same coverage as any other: if a
perspective the head is owed has not reported (a reviewer kick that died, or
a rate-limited security review the relay did not record), the aggregate is
`incomplete` with `review coverage incomplete: missing <perspectives>`, and
the planner asks for the missing ones under `pending_ttl` /
`max_redispatch`. Without that, a head the security perspective never read
could be merge-eligible. At the merge gate the untrusted-author invariant
holds: a contributor the lane cannot vouch for parks at
`stage/090-ready-for-human-merge` (`contributor-lane:claim-tier-untrusted`,
`untrusted-author-role`, the human-merge rule) and waits for the operator's
merge-now / queue-merge — the hive never auto-merges an untrusted author's
PR, green, approved and soaked or not. `self_authored_decision_policy:
escalate` restores the old park-on-every-marker behavior for these PRs too.
review. The same `self_authored_decision_policy: escalate` switch restores
the old park-on-every-marker behavior for these PRs too.

Two decision questions never reach the swarm or a person at all, because
the hive already owns the answer:

- **"Should this hive PR be closed in favour of #M?"** A hive-authored PR
  whose closing targets are all closed, one of them by a *different* merged
  PR #M, and whose head conflicts with the base (or whose files #M already
  covers) is superseded. With `governor.auto_close_superseded` (default
  on) the self-authored lane closes it as `hive/superseded` with a notice
  naming #M *before* dispatching any review, the supersession sweep does
  the same on a conflicting rebase, and the close-on-merge of #M closes it
  immediately — no reviewer cycle, no `stage/085-needs-decision`
  ([#14965](https://github.com/hivecommons/hive/pull/14965) asked the owner
  this after #14957 merged and sat parked for over an hour). Human-authored
  PRs keep the notice and the decision.
- **A `requires_human` on a PR the hive adopted.** When a contributor PR is
  adopted in supersede mode (stage 074, superseding App PR #N carries the
  head), the swarm's question is answered on #N. The original's 085 yields
  to the adoption in the adopting pass: it leaves the merge gate for the
  CI/Review column with an "Adopted → #N" pill, and is closed as
  superseded when #N merges
  ([#14975](https://github.com/hivecommons/hive/pull/14975) → #14980,
  [#14947](https://github.com/hivecommons/hive/pull/14947) → #14977). A
  hold, sentinel alert, `needs-human` a person applied, fork guard or
  manual-merge lane rule still keeps 085. See
  [labels-and-control-signals.md](labels-and-control-signals/stage-labels.md#supersession-closed-issue-another-merged-pr).

`review.shadow` (default false) evaluates the same approval gate (including the unavailable-artifact case) without enforcing it. A PR that is otherwise merge-eligible stays eligible; the result is recorded as `shadow.review_gate.would_have_held` (with reason and confidence) on the PR head's evidence bundle and logged. Shadow never blocks a merge and never weakens `require_approval: true`, which keeps blocking as above. Recording needs `evidence` enabled and an existing bundle for the head; if `evidence.signing_key_path` points at a key that exists but fails to load, the shadow write is skipped with a warning rather than rewriting a signed bundle unsigned (an absent key path or missing key file still records unsigned).

`review.fan_out` is separately defaulted to false. When both `require_approval` and `fan_out` are true, the governor eval cycle plans review kicks for open PRs that do not yet have a fresh aggregate verdict for their current head SHA. Setting `require_approval: true` now implies `fan_out` and logs a warning: an enforcing merge gate whose producer is off can never clear a head, so the reviewer would leave every green PR at `review-gate:no-review-bundle` forever ([ADR-0029](adr/0029-enforcing-review-requires-fanout.md)). `governor.review_gate.mode: enforce` likewise turns review on when a reviewer agent is configured, so the self-merge gate has a producer; with no reviewer configured it keeps reporting the stall rather than moving the deadlock to the other lanes. A head that waits for a free reviewer past `review.stall_report_cycles`, or a green PR in a repository with effective auto-merge enabled while dispatch is disabled **and** a merge gate still requires a swarm verdict (`governor.review_gate.mode: enforce`, or the contributor lane's `require_reviewer_verdict` with a reviewer agent configured), is reported by the hive through the fleet-report observation channel as one fleet issue per cause, so the condition is visible without watching the dashboard. The report names the knob that requires the verdict, because `review.fan_out` alone dispatches nothing: the fix is `review.require_approval: true`, configuring a reviewer, or turning that knob off. With review off and no gate requiring a verdict nothing is held, so nothing is reported ([#23176](https://github.com/hivecommons/hive/pull/23176), [#23201](https://github.com/hivecommons/hive/issues/23201)).

## Reviewer selection

**Settings → Features → Review Gate → Reviewers** lists every configured agent with its
engine and model as a pick-list bound to `review.reviewer_agents`; it shows how many agents
are review-capable under the current selection and, when **Fan out to multiple reviewers**
is on, warns if they all run on one engine (multi-model review needs reviewers on at least
two engines) and notes when **Review every perspective in one session** is also on, since
combined mode dispatches only the first eligible reviewer. The same section carries the
fan-out toggle and **Max parallel reviews**.

An agent is considered review-capable if it is enabled, not paused, and not on-demand,
**and** one of the following is true:

1. **Explicit list** — `review.reviewer_agents` names the agent, or the base agent a
   replica was expanded from (`replicas: N` lanes qualify through their base, so the list
   never needs each replica spelled out). When this list is non-empty, only agents on it
   and their replicas qualify; implicit role admission is skipped entirely.
2. **Implicit role admission** — when the list is empty, a non-empty normalized `role`
   is decisive: a role containing `review` qualifies, and every other role does not.
   A stale alias, lane keyword or detect keyword cannot change that result. Only an agent
   whose role is genuinely unset falls back to the legacy case-insensitive `review` scan
   across its name, aliases, lane keywords and detect keywords. The adjudicator is left
   out: it carries `role: reviewer` only to reach its own lane ([#28781](https://github.com/hivecommons/hive/issues/28781)).
   List it explicitly to make it review too.

The dashboard security section (the `security` block of `GET /api/config/governor`) exposes a `reviewCapableAgents`
count, and `GET /api/config/review` carries a `reviewer_candidates` list (name, backend,
model, `available`, `keyword_match`, `review_capable`) that the Reviewers pick-list renders.

`keyword_match` keeps its API name for compatibility; with no explicit list it now
reports the role-decisive implicit admission result described above, including the
legacy keyword fallback only for a genuinely role-less agent.

If `review.require_approval` is true and the review-capable count is zero, the dashboard
shows a warning:

> Review approval is required, but no enabled review-capable agents were detected.

To make an agent review-capable without the explicit list, set its `role`:

```yaml
agents:
  my-reviewer:
    engine: claude
    role: reviewer        # contains "review" → qualifies automatically
```

Or use the explicit list to name any agent regardless of its keywords:

```yaml
review:
  require_approval: true
  fan_out: true
  reviewer_agents: [my-reviewer, scanner]
```

Source: `ReviewCapable` in `src/pkg/review/dispatch.go`, which the dashboard
(`dashboardAgentReviewCapable` in `src/pkg/dashboard/status_builder.go`), the relay and
the merge-eligibility gate all call.

## Review heads: several models per perspective

`agents.<name>.review_heads` gives one base reviewer several model "heads" ([#13542](https://github.com/hivecommons/hive/issues/13542)). Each head is materialized like `replicas`: `<base>-<alias>-<n>` copies the base agent with only `backend` and `model` replaced, is stripped on save, and is provisioned at boot by the entrypoint. `alias` defaults to a slug of `<backend>-<model>` (without repeating the backend when the model already starts with it). The agent's Unix user and token group are `hive-<name>`, and group names are limited to 32 characters, so `<base>-<alias>-<n>` may be at most 27 characters; a longer name fails config load, so set a shorter `alias`.

```yaml
agents:
  code-reviewer:                     # the base; not dispatched as a head
    backend: claude
    model: claude-sonnet-5-5
    role: reviewer
    review_heads:
      - {backend: claude, model: claude-sonnet-5-5, alias: sonnet, replicas: 2}   # code-reviewer-sonnet-1, -2
      - {backend: codex,  model: gpt-6-sol, alias: sol}            # code-reviewer-sol-1
review:
  combined_perspectives: false
  reviewer_agents: [code-reviewer]   # naming the base admits its heads
```

With split perspectives, every perspective is dispatched once per head, to a replica of that head with no review kick in flight (see *One kick in flight per agent* below); the base and its plain `replicas` are not dispatched (they are reserved for the decision step). Because head dispatch asks every perspective of every head, a reviewer lane *without* `review_heads` alongside one with them would have nothing left to review, so config load rejects that mix under `combined_perspectives: false` (under `combined_perspectives: true` it still loads, and the hive logs a `review heads config` warning at boot that the plain lanes receive no combined perspectives while the heads cover them): every admitted reviewer (the `reviewer_agents` list, or an agent admitted by the implicit role rule when the list is empty) must declare `review_heads`, or be left out. Only heads of admitted bases are expected by the aggregate. Each kick costs one `max_parallel_reviews` slot, and `max_perspectives_per_pr` still bounds how many perspectives a PR head receives. A head reviews **blind** (it is told not to read other reviews of this head) and **records only**: it delivers its verdict with `hive-review --record-verdict` and posts nothing on the PR. The relay stamps each verdict with the head from the dispatch record it bound to (an advisory verdict with no dispatch row carries none) and keeps one report per perspective per head; `review_model` is stamped per head, so each head's report names the model that head ran.

Heads have no `review_models` pool of their own (the head is the model).

**Combined heads.** Under `combined_perspectives: true` ([#15058](https://github.com/hivecommons/hive/issues/15058)) each head gets **one** record-only kick per PR head carrying every perspective it still owes, instead of one kick per (perspective, head): with 2 heads and 5 perspectives a PR costs 2 head kicks plus the decision rather than 10 plus the decision, and each model reads the diff once. The head records one JSON array with a verdict per perspective through a single `hive-review --record-verdict`; pending entries stay one per (perspective, head), so settling, expiry and `head_max_retries` work per pair, and a head that answers only some perspectives is re-asked for the rest only. As with any combined review, `max_perspectives_per_pr` does not apply and the kick costs one `max_parallel_reviews` slot. The decision step is unchanged.

Inside that one kick the head **fans out**: it fetches the PR metadata, the diff and any linked issue or contract once, then starts one sub-agent per perspective in parallel (the Task tool on Claude Code, the backend's sub-agent facility on Codex and others), handing each the diff, the contract text, the shared instructions and its own perspective's focus (including any `review.perspective_prompts` override). Every sub-agent is launched on the head's own model (the kick names it), so the per-head `review_model` stamp stays true; the per-perspective sub-agents replace the single pinned sub-agent of the independent-review instruction rather than adding to it, and a head whose sub-agent facility cannot pin its model reviews the perspectives itself. Sub-agents return one verdict object each; they post nothing, never call `hive-review` and do not refetch the PR. The head collects them into the one JSON array and records it once. Where sub-agents are unavailable the head reviews the perspectives one by one in the same session; the array contract does not change. A kick that re-asks a single perspective has nothing to fan out and carries no fan-out section. The point is latency: a head kick then takes about as long as its slowest perspective instead of the sum of all of them.

### The decision step

The heads' raw reports are evidence, never a verdict: while any head report exists without a decision, the PR head aggregates to `incomplete` (`Perspectives` shows the strictest head verdict and `heads` which heads answered, for the queue), so nothing routes on a single head.

1. **Settled.** Once every expected head has reported every perspective, or ran out of retries (below), the aggregate is marked `awaiting_decision` and the planner sends **one decision kick per PR** to a base reviewer with no review kick in flight. It costs one parallel slot and covers every perspective the heads judged; one pending entry per perspective (`decision: true`) binds the reports it records.
2. **The kick carries every head's full report**: verdict, every finding with its severity, scope, summary and `file:line`, the summary and any decision question, plus any head that never answered. The base reviewer re-reads the code, gives **every** head finding a disposition (`confirmed`, `not_reproducible` or `out_of_scope`) with a reason, de-duplicates findings raised by several heads, sets the **final severity** of each confirmed finding (blocking: correctness, security, data, a broken contract or a missing required test; backlog: docs wording, style, naming, behaviour-neutral refactors), and decides each perspective's verdict.
3. **One comment.** The base posts the PR's only review comment with `hive-review --comment --verdict-file`: findings under per-perspective headings tagged with the heads that raised them, and a `### Head findings` section listing every head finding with its disposition. The relay stores the reconciled verdicts as **decided** reports (`decided: true`, with `dispositions`), set from the dispatch record, never from the reviewer's JSON, in their own `…-decided` files beside the heads' raw reports.
4. **Routing is unchanged.** The aggregate is built from the decided reports, so `review.severity.block_at`, `comment_below`, `backlog_below`, `review.backlog`, out-of-scope backlog filing, fix kicks and human holds all run on the decision's final severities exactly as on any review. The aggregate keeps `head_reports`, `dispositions` and `missing_heads` as evidence.

**Skip rule.** When every head approved every perspective with no findings and no decision question, there is nothing to reconcile: the heads' unanimous approval is the decision and no session runs (`decision_skipped`). It needs every head to have answered. A head recorded as missing (see *Retries*) agreed to nothing, so a PR head whose answering heads all approved while another head never reported a perspective goes to the decision step instead (`awaiting_decision`, with the reason `review heads never reported after review.head_max_retries: security/sol-1`). The decision session re-reads the PR and its prompt lists the heads that never answered, exactly as when the heads found something, so an outage on one head's model costs a decision session per PR rather than a person's time. When no decision step can take the PR (no enabled base reviewer with review heads, or none that is not the PR's author), the planner holds the PR head for a person with that reason instead. A paused or draining base still counts: the decision waits for it like any review kick, and a decision kick that never answers ends in the usual `review-dispatch-exhausted` hold. A late report from the missing head answers its pair: the skip rule applies again and the hold is lifted from the dispatch state. What the hold already set off is not undone: a `review.human_decision_label` it applied stays on the PR until a person removes it (the hive has no removal path for that label), and its escalation was already sent. The verdict labels (`review.verdict_labels`) follow the new verdict on their own. No acknowledgement is posted for a head that went to the decision step. With `review.acknowledge_no_findings` on, the hive posts one line, once per PR head (`**Reviewed** — no findings from …, all N review heads agreed: …`); with it off, nothing is posted.

**Retries.** A head whose review of a perspective outlives `pending_ttl` is re-sent up to `review.head_max_retries` times (Settings → Review gate; 0 means `max_redispatch`). Past that, if another head answered the perspective, the head is recorded as missing (`missing_heads` in the dispatch state and the aggregate). The decision step proceeds without it and the comment says so, e.g. `sol-1: no verdict after 3 attempts; decided on claude-sonnet-5-5 only`, whether or not the other heads found something: when they all approved with no findings the skip rule does not apply (see *Skip rule*). A verdict a missing head left unanswered anchors no delta re-review: the PR's next head is reviewed in full. If **no** head answered the perspective, the head SHA's `max_redispatch` budget and human hold apply exactly as before.

**Accuracy.** `GET /api/reviewer/accuracy` gains `review_heads`: per review model, how often its head's verdict agreed with the decided verdict (`missed_blocks` when it approved what the decision blocked, `over_blocks` the reverse), and how many of its findings the decision confirmed or rejected (`confirm_rate`). Only decided and skip-rule aggregates are scored; the decision is the reference, so no merge outcome is needed.

## Dispatch and prompt construction

`pkg/review` provides prompt builders for one prompt per perspective plus a sequential fallback prompt. These prompts instruct review-capable agents to emit the extended AgentReport JSON shape above.

**Who gets reviewed: every PR, regardless of author.** When review is on (`review.require_approval` and `review.fan_out`), the planner dispatches reviews for every open PR in the hive's repositories — hive-agent PRs, human PRs, clanker PRs at either trust tier, dependabot and any other bot. There is no author-class filter and no opt-out below the review feature switch itself; the only way to stop reviews is to turn review off ([#12974](https://github.com/hivecommons/hive/issues/12974): *"if pr review is selected in hive, then all prs should be reviewed"*). Before this, the swarm reviewed only agent and `[bot]` authors unless `review.all_authors` was set, and human PRs such as hivecommons/hive#12966 reached merge with zero swarm reviews. Author kind still decides what happens *after* the verdict — who may be pushed to (below), which auto-merge lane may act on it ([hive-merge.md](hive-merge.md#self-merge-review-gate)), and whether the hive may approve at all (a contributor-tier clanker's PR is reviewed like any other, then still parks at `090-ready-for-human-merge`; the hive never approves on their behalf).

**Who may review a PR.** A PR's author never reviews it, and neither does any lane in the author's family: when the author is a replica (`replicas: N`), its base agent and sibling replicas are excluded too, and when the author is a base agent, all of its replicas are. The author's base is resolved from the full configured agent set, enabled or not, so an authoring replica that is itself paused, disabled or not review-capable still rules out its siblings; a replica name that a reduced `replicas:` count no longer materialises still maps to its declared base. The verdict relay applies the same family rule: a verdict no dispatch row binds is refused as `author_self_approval` when the submitting lane shares the author's base.

Phase 2 adds dispatch state in `/data/review-dispatch-state.json`. Pending review kicks are scoped by repo, PR number, perspective, and head SHA; when a PR head changes, stale pending entries are pruned and the new head must be reviewed again. Multiple review-capable agents receive perspective prompts in parallel up to `max_parallel_reviews`; a single reviewer receives one perspective per eval round.

**A verdict recorded after the collect counts as delivered.** The eval cycle collects the report dir into the artifact before it plans, so a verdict the relay records between that collect and the plan is invisible to the artifact for one cycle. The planner reads the report files of the PRs it plans (`review.RecordedReportsFor`) and, for a head with no aggregate yet, treats a plain report for that head and body received within `review.pending_ttl` as delivered: only the perspectives it did not answer are asked, still as a delta re-review when one applies, but never as a trivial re-stamp, which would race the recorded reports. The TTL bounds the wait if the report never reaches the artifact.

**One kick in flight per agent.** An agent's CLI works one prompt at a time, so the planner never sends a review kick (per-perspective, head, combined or decision) to an agent that still has one pending, i.e. dispatched and not yet answered or expired. It picks the first reviewer in name order that is free; when every eligible reviewer (or every replica of a head) is busy, that work waits for a later cycle. Waiting records nothing, so it costs no `max_redispatch` or `head_max_retries`, and `pending_ttl` starts when the kick actually goes to an idle agent. Load is counted in kicks, not PR heads: counting PR heads let replicas holding the same PR tie, and one PR's remaining perspectives all went to the first replica, four kicks typed into one Claude session within three minutes, three of whose verdicts never arrived.

**Review kicks and the queue kick.** An agent also takes only one kick per eval cycle, and a cadence reviewer's own queue kick normally goes first. When that has displaced the agent's planned review kick in two cycles, the review kick goes first for one cycle and the queue kick waits for the next, so a missing perspective cannot be deferred forever.

### Spare slots on CI-pending heads (`review.spare_ci_pending`)

Reviewer slots go first to merge-ready heads, then to heads starved of a reviewer, then to the rest in queue order. A head whose CI is still running comes last, so it only gets a slot nothing else wanted that cycle. Its kick is logged with `priority=ci-pending-spare`. That slot is not free. The review costs tokens, or plan quota on a subscription, and a head whose CI is still running is the one most likely to be pushed again. When that happens, the verdict is spent on a commit that no longer exists. `review.spare_ci_pending` lets you trade a faster first verdict against those tokens. `never` is the default ([#27819](https://github.com/hivecommons/hive/issues/27819)): a review starts when the head's required checks have finished and none failed. `always` lets CI-pending heads take the spare slots; it was the default before #27819, and a hive that had saved `always` then stored nothing, so set it again to keep that behaviour. The setting covers ClankeR reviewers too: the reviewer lane lists such a head under `withheld` as `review_checks_running`, does not count it in `offerable_total` and refuses a claim on it, and a relay is not offered it. When a new commit lands during a ClankeR review, the next claim renewal ends the claim (`review_head_moved`), the worker stops the turn, and the pull request is offered again once the new head's checks pass. The wait is bounded, and measured from when the hive first saw the head. After `review.checks_max_wait` (default `2h`, negative for no limit) a head whose checks still run, never reported or cannot be read is reviewed anyway, and its queue row and the governor log say which check was unfinished. A head with no check at all waits `review.no_checks_wait` (default `10m`) for one to appear, so a push is not reviewed before CI has registered its checks, and a repository without CI is reviewed after that. Checks that somebody must approve first, whether GitHub holds the workflow runs or Prow shows `needs-ok-to-test`, do not hold a review back, because they may not start until the change has been looked at; checks that are already running on such a head still do. A waiting row says what it waits for and for how long. `when_headroom_above: <pct>` spends them only while the lowest provider headroom is above `<pct>` percent. Equal to `<pct>` does not count as above. That headroom is the reviewer lane's own guard figure: the remaining quota of the tightest provider plan with the reviewer lane agent's model applied, so a used-up weekly limit for one Claude model, such as Fable, withholds the slots only when the lane's agent runs that model ([#26668](https://github.com/hivecommons/hive/issues/26668)). The usage gauge reads the same provider readings without a model, and the scanner autoscaler applies its own lane agent's model. It comes from provider rotation when that is on, and otherwise from the publish-only quota reader. A hive with no headroom reading withholds the slots: it does not spend quota it cannot see on heads likely to change. A withheld head is not dropped. Once its CI settles it drops out of the CI-pending band and is reviewed in the normal order. While it waits, the governor logs `review dispatch: skipped ci-pending heads` with `guard=review.spare_ci_pending`, the PRs and the headroom it read. Withheld heads are not reviewer demand, so they do not grow the reviewer autoscaler or count toward starvation. Set it in YAML as `spare_ci_pending: never`, or as `spare_ci_pending: {when_headroom_above: 20}`, or with the compact string `when_headroom_above:20`, which is the form the dashboard stores. The same choice is under **Settings → Features → Review gate → Dispatch**. The setting can only withhold spare slots. It never overrides the provider floor: below 10% provider headroom, or while the inference budget latch is on, CI-pending heads are held whatever the setting says, and the same log line names `guard=provider-headroom` or `guard=provider-budget` instead.

"Finished" is read from the newest results the hive holds: the last full listing of the head plus every check GitHub has delivered by webhook since. A head is therefore offered soon after its last check, without waiting for the next evaluation cycle. When the required checks are not known, it waits 30 seconds after its last check, because a workflow registers its next job only then; the row reads "checks finished a moment ago, more may start". A check that failed since the last full listing keeps the head withheld until the hive has read the head again ([#28031](https://github.com/hivecommons/hive/issues/28031)).

### Red heads go to rework, not review

A head whose CI has definitely failed is not queued for review. It belongs to the rework/fix lane, which already owns red heads, and spending reviewer slots on it is waste: the fix push will move the head again, so the verdict is spent on a commit that no longer exists ([#25168](https://github.com/hivecommons/hive/issues/25168) consumed all five perspective runs on such a head). The planner excludes it from dispatch entirely — no reviewer slot, no review kick, no perspective admitted, and no delta restamp, so no verdict is recorded against a red head. A head that is already red and carries a `changes_requested` verdict still gets its fix kick; only the review kick is suppressed. This closes the loop [#25422](https://github.com/hivecommons/hive/issues/25422) got stuck in, where a verdict recorded at a red head later blocked the merge path there.

**What counts as red.** Only a *gating* failure, one the merge policy would actually block on, other than the `Sign-off survives the squash` check (`github.PullRequest.ReviewBlockingChecks`). That check judges who signed the commits, not the change, so it blocks the merge but not the review ([#27633](https://github.com/hivecommons/hive/issues/27633)). A non-required check never makes a head red, and neither does a check the merge policy ignores by name — Playwright, coverage reporting, and any check named `… (report only)`, which is the `continue-on-error` dupl job. `dupl (report only)` alone classified #25259 and #25332 as failing CI before this. Nor does `native-queue-policy` count while the PR wears `needs-human`: that label alone keeps the check red, so no push can turn it green and the head is not withheld from review for it ([#26629](https://github.com/hivecommons/hive/issues/26629)). A head whose checks are merely still running is **not** red: it keeps the `ci-pending-spare` band above (only a definite failure excludes). The dashboard's blocked band asks about the merge instead, so it counts every gating failure (`github.PullRequest.FailingGatingChecks`). The two differ only on the sign-off check: a head red on that check alone shows as blocked on the board while the queue still offers it for review.

**Observability.** Each skipped head is listed in the dispatch plan's `RedCISkipped` with reason `rework-required: <failing checks>`, and the governor logs one line per cycle: `review dispatch: skipped red-ci heads` with `skipped=<n>` and the PRs, plus one debug line per head naming its failing checks. In `GET /api/review/queue` the item carries `review_state: "rework-required"` and a `reasons` line naming the checks; a head whose only failure is advisory says `(advisory; not gating)` instead. The Review section's Queue tile and the TUI queue show the same value.

**The merge path is not lost.** The exclusion is per head, never per PR, and it never touches the verdict artifact. A verdict recorded at an earlier head stays attached to that head; when a green head exists the PR is planned normally on it, with no manual re-queue. A red head with an existing verdict at that head keeps the verdict exactly as recorded, and the merge gate reads it against that head as before.

### Reviewer autoscale (`review.reviewers.autoscale`)

By default the reviewer lane is a fixed pool: `agents.reviewer.replicas: 2` runs `reviewer` and `reviewer-2`, and when both have a kick in flight every other PR waits. `review.reviewers.autoscale` ([#14685](https://github.com/hivecommons/hive/issues/14685)) instead lets the lane grow and shrink with that wait. It is off by default.

```yaml
review:
  reviewers:
    autoscale:
      enabled: true
      agent: reviewer              # optional; must be a reviewer the swarm dispatches to (see "Which agent scales")
      min: 1
      max: 4                       # capped at the fleet replica cap (max_agent_replicas, default 5)
      target_backlog_per_reviewer: 2
      scale_up_cycles: 2
      scale_down_cycles: 5
      cooldown: 5m
      cpu_per_reviewer: 1.0
      mem_per_reviewer_mb: 2048
```

**Which agent scales.** The backlog the lane is sized against is the review swarm's, so the lane must be an agent the swarm dispatches reviews to: a declared base agent that is enabled, kick-driven, not on-demand, and admitted by [`review.reviewer_agents`](#reviewer-selection) (or, when that list is empty, by the implicit role rule). A replica of any other agent could not take one of the waiting PRs. The adjudicator is the exception to role-only intuition: although it has `role: reviewer`, the L5/L6 packs reserve its reviewer lane for adjudication, so it receives swarm reviews only when `reviewer_agents` names it. With `agent` unset the hive picks, in order:

1. the first entry of `review.reviewer_agents` that qualifies;
2. with no reviewer list, the first agent in name order that implicit role admission admits.

A pause is not counted, so pausing the lane's agent does not move the lane. If nothing qualifies, autoscale stays off and says why. Naming an agent that does not qualify is refused when the setting is saved (`PUT /api/config/review` answers 400 with the reason, for example `review.reviewers.autoscale.agent "adjudicator" is not in review.reviewer_agents, so the review swarm never dispatches a review to it`; the admin MCP `review.settings` op hands that refusal back unchanged). A `hive.yaml` that already names such an agent still loads: autoscale stays off for it and the governor logs one warning, `reviewer autoscale: not scaling`, with the same reason.

`GET /api/config/review` returns a `reviewer_autoscale` block next to the stored settings: `enabled`, `agent` (as stored, empty when the hive chooses), `effective_agent` (the agent that scales, or would once autoscale is on) and `reason` (why there is none). The Settings control shows it as *Scaling **reviewer*** or *Not scaling any agent: …*, and `settings_read` section `review` on the admin MCP returns the same block.

**Changing the agent.** When the lane moves to another agent (a new `agent`, or a change to `reviewer_agents` that changes the default), the next governor cycle follows it. The old agent goes back to its declared `replicas` and its extra replicas are retired, the new agent starts from its own declared `replicas` clamped into `[min, max]` (not from the old lane's size), and the controller's streaks, cooldown and draining state start again for the new lane. One line records it: `reviewer autoscale: lane agent changed; the old lane is back on its declared replicas from=adjudicator to=reviewer retired=[adjudicator-2] replicas=1`. Turning autoscale off and on again does the same in two steps. As with a `replicas` edit, a retired replica is stopped without waiting for its turn to end; a review it held is re-dispatched when [`review.pending_ttl`](#pending-review-expiry-reviewpending_ttl-reviewmax_redispatch) expires. Each replica needs the per-agent user and token cache the entrypoint creates at boot. It creates them for every agent that could be the lane (each `reviewer_agents` entry, or each implicitly admitted agent when the list is empty, plus a named `agent`), and for each of those up to the replica cap (`<agent>-N` through the fleet's `max_agent_replicas`), not only up to `max`. So moving the lane between reviewers, or raising `max` from the dashboard or the admin MCP, needs no restart: the new replica's name already has its user, its UID in the UID map and its token cache. A name the lane never reaches costs an idle user and an empty token cache; no token is written until that replica starts. Replica names that did not exist at boot (autoscale turned on for the first time, or a reviewer agent added since) are created at the next restart.

**Demand.** Each governor cycle the planner records the PRs it left *waiting*: PRs with perspectives still to review on their current head for which every eligible reviewer was busy (`no-free-reviewer`) or the `max_parallel_reviews` budget was spent (`no-parallel-slot`). Drafts, held PRs and PRs whose review is already dispatched are not waiting. The controller ages each wait across cycles, keyed on repo, number and head, so a push restarts the clock. Whether or not autoscale is on, `no-free-reviewer` waits that persist past the starvation threshold (three consecutive cycles, the same count whose queue promotion walks a head ahead of the fresher PRs) also raise the dashboard system alert `reviewer-lane-waiting` while the lane cannot grow on its own — a fixed pool, or an autoscaled lane at its `max`: it names how many PRs have waited and for how long, and the setting that relieves the queue ([#26493](https://github.com/hivecommons/hive/issues/26493)). A lane below its autoscale max raises nothing: it is already growing into the backlog.

**Scale-up.** The lane is *behind* when the backlog exceeds `target_backlog_per_reviewer` × active reviewers, or when the oldest wait is older than the `stage/050-review-pending` dwell (`governor.labels.stage.dwell` overrides apply). Behind for `scale_up_cycles` consecutive cycles adds one replica. Guards refuse a wanted scale-up, in this order, and the refusal is logged with the guard's name: `at-max`; `cooldown` (less than `cooldown` since the last action); `saturated` (half or more of the active reviewers' last kicks were undeliverable — `CLI did not reach input prompt` — which is a saturated pod, not demand); `provider-budget` (the inference budget latch is on); `provider-headroom` (any provider under 10% remaining, read from provider rotation or, with rotation off, the quota reading publisher behind the usage gauge; a failed probe is no reading, and Claude's weekly limit for one model, such as Fable, counts only for a lane whose agent runs that model ([#26668](https://github.com/hivecommons/hive/issues/26668))); `max-parallel-reviews` (more reviewers than slots is pointless); `cpu` / `memory` (the pod cgroup — `cpu.max`, `cpu.stat`, `memory.max`, `memory.current` — has less free than one reviewer's reservation; a host without cgroup limits never blocks). A refused scale-up keeps its streak, so it fires as soon as the guard clears. While `provider-budget` or `provider-headroom` would refuse a scale-up, the review dispatcher also stops spending spare slots on heads whose CI is still pending (`ci-pending-spare`); merge-ready, starved and age-ordered heads are still reviewed, and each held cycle logs `review dispatch: skipped ci-pending heads` with the count and reason.

**Scale-down.** The lane is *idle* when it is not behind, at least one reviewer has no kick in flight, and one fewer replica could still hold the backlog (backlog ≤ `target_backlog_per_reviewer` × (serving replicas − 1)), so a steady trickle of waiting PRs no longer pins the lane at its peak. A PR that has waited past the dwell makes the lane *behind*, so it is never idle. Idle for `scale_down_cycles` consecutive cycles, with more than `min` replicas active and the cooldown elapsed, marks the highest-numbered replica *draining*: the planner and the cadence kick both skip it (the eval log shows `reviewer-3 (reviewer-autoscale draining)`), and it is retired — its tmux session ended and its config entry dropped — only once its turn has ended and it has no review pending. A reviewer is never interrupted mid-turn. If demand returns while a replica is draining it is simply un-drained rather than a fresh replica being added. Lowering `max` below the serving count drains the surplus too, one replica per `cooldown` regardless of backlog (`reason=above max N`). The Flow panel's Auto, with `governor.flow_balance.bounds.reviewers` on, may add reviewers above `max` one at a time as `flow_added`, counted in the lane's maximum up to the replica cap and cleared when `max` is set by hand ([reviewer capacity](flow-panel.md#reviewer-capacity)).

**What a dynamic replica is.** Nothing new: the controller raises or lowers the lane's materialised replica count and the ordinary `ExpandAgentReplicas` path creates `reviewer-3`, `reviewer-4` … with the same role, prompt, beads directory, scoped token, tmux pane and cadence key as a configured `reviewer-2`. The planner, kick governor, dashboard agent list and token cache cannot tell them apart. The entrypoint pre-creates the per-agent user and token cache for every name up to the replica cap, so a replica added at 03:00, or after `max` was raised at runtime, can read its token. The declared `replicas:` only seeds the initial count (clamped into `[min, max]`) and is what is persisted; the live count survives a config reload and is never written to `hive.yaml`.

**Observability.** One log line per decision — `reviewer autoscale: 2→3 reason=backlog=7 oldest=41m0s`, `reviewer autoscale: 3→2 drain reviewer-3 reason=idle for 5 cycles`, `reviewer autoscale: 4→3 drain reviewer-4 reason=above max 3`, `reviewer autoscale: 3→2 retire reviewer-3 reason=idle`, `reviewer autoscale: 2→3 blocked by cpu`. `/api/status.reviewerAutoscale` carries `enabled`, `agent`, `min`, `max`, `current`, `target`, `draining`, `backlog`, `oldestWait`, the streaks and `lastDecision`; the Agents section shows the lane's reviewer count with an *auto* badge (replicas show *auto* / *draining*) whose tooltip carries the last decision. The knobs live in Settings → Review Gate → Reviewers → *Scale reviewers with the backlog* (owner only; `PUT /api/config/review` sub-object `reviewer_autoscale`). An owner can set the same knobs, and the other Review Gate settings, through the admin MCP write operation `review.settings`, for example `{"reviewer_autoscale": {"enabled": true, "max": 2}}`; it sends only the fields named, with a before/after preview ([admin-mcp.md](admin-mcp.md#registered-operations)).

**Replica identities.** The container entrypoint provisions the lane agent's `hive-<name>-N` users, private groups and token caches up to the fleet replica cap (`max_agent_replicas`, default 5) whether or not autoscale is on at boot, so turning it on later or raising `max` needs no restart ([#21682](https://github.com/hivecommons/hive/issues/21682)). If a replica's identity is missing anyway, the hive does not launch it: it writes one `replica_identity_unprovisioned agent=<name>` audit row per replica and lists it in `/api/status.reviewerAutoscale.unprovisioned` with a `restartReason`; restart the hive container to provision it.

### Scanner autoscale (`scanner.autoscale`)

An owner can change these settings through the admin MCP operation
`scanner.settings`, for example `{"autoscale": {"enabled": true}}`.
Read them with `settings_read` section `scanner`. The preview shows the named
fields before and after; confirm sends only changed fields, refuses a stale
preview, and reads the settings back. Turning autoscale on or raising `max`
is disclosed as widening because it can run more scanners and raise spend.
See [admin MCP operations](admin-mcp.md#registered-operations).

The scanner lane is the other queue-bound agent: one replica serialises every triage, fix dispatch and claim behind one long turn, so a watched repo can leave `stage/010-actionable` issues waiting 30–60 minutes with an idle queue behind them. `scanner.autoscale` ([#21236](https://github.com/hivecommons/hive/issues/21236)) grows and shrinks the lane with that backlog. It reuses the reviewer controller, guard order and drain semantics unchanged; it is off by default.

```yaml
scanner:
  autoscale:
    enabled: true
    min: 1
    max: 4                       # capped at the fleet replica cap (max_agent_replicas, default 5)
    target_backlog_per_scanner: 2
    scale_up_cycles: 2
    scale_down_cycles: 5
    cooldown: 5m
    cpu_per_scanner: 1.0
    mem_per_scanner_mb: 2048
```

**Demand.** Each governor cycle the unclaimed `stage/010-actionable` issues are the backlog, aged across cycles by repo and number. The demand set excludes, by construction:

- issues already claimed by **any** holder, including another scanner replica (`claimed_by` in the enumeration snapshot);
- issues with **PR evidence** — a linked PR, claim context, the `stage/040-covered-by-pr` label, or `hive/likely-done` — because the dispatcher's PR-claim guard suppresses them at claim time, so no replica can pick them up (except a never-merge draft or `do-not-merge` PR's claim context, which the dispatcher no longer suppresses on — the issue is still handed out, but the demand path counts that context as evidence and so under-counts it; [#25907](https://github.com/hivecommons/hive/issues/25907)) ([#21427](https://github.com/hivecommons/hive/issues/21427)). The demand path calls the same `github.IssueHasPREvidence` predicate as the in-progress path, so the two cannot drift;
- issues wearing a `hold`/`do-not-merge/hold` family label, or a hard-suppress park (`needs-human`, a `needs-*decision`, `needs-spec`, `stage/017`, close-verify);
- trackers (`[Tracker]`, `kind/tracker`, a task-list body), which are decomposed rather than worked; and
- issues assigned to a different lane.

Oldest wait is therefore the age of the longest-waiting *unclaimed, uncovered* issue, not the issue's own age. The decision log names the PR-covered count when there is one, so an operator can see why a large candidate list did not grow the lane.

**Scale-up and scale-down.** The same controller and the same refusal names as the reviewer lane, in the same order: `at-max`, `cooldown`, `saturated`, `provider-budget`, `provider-headroom`, then `cpu` / `memory` (the reviewer lane additionally has `max-parallel-reviews`, which has no scanner analogue). The lane is behind when the backlog exceeds `target_backlog_per_scanner` × active scanners, or when the oldest wait is older than the `stage/010-actionable` dwell. The lane is idle when it is not behind, a replica has no kick in flight, and the backlog fits on one fewer replica (`backlog <= target_backlog_per_scanner` × (active - 1)); idle for `scale_down_cycles` drains the highest-numbered replica. Lowering `max` below the active count drains the extra replicas one per cooldown regardless of backlog (`reason=above max N`): the cadence kick skips it (`scanner-2 (scanner-autoscale draining)`), it is never interrupted mid-turn, and it is retired only once its turn ends. Demand returning undrains it instead of adding a fresh replica.

**Claim safety and API budget.** Two scanners can be kicked the same snapshot of issues in one cycle, but the claim gate is atomic across replicas: the hub's single claims ledger evaluates admission and inserts the claim under one mutex (`pkg/claims.Ledger.Claim`), so exactly one replica records `OutcomeClaimed` and the other records `OutcomeHeld`. The per-issue dispatch gate (`IssueStartBlockReason` → `openPRLinkBlockReason`) additionally refuses a claim when an open PR already links the issue, so two replicas cannot open competing fixes for the same issue; separate issues that touch the same files are ordinary merge conflicts handled by CI and the rebase lane. The GitHub API budget is per base lane, shared by replicas, so scaling up does not multiply the hourly allowance (see [runtime-and-quota.md](operator-reference/runtime-and-quota.md#github-api-quota)).

**What a dynamic replica is.** Identical to the reviewer lane: `ExpandAgentReplicas` materialises `scanner-2`, `scanner-3`, … with the same role, prompt, beads directory, scoped token, tmux pane and cadence key family as a configured replica, and the entrypoint pre-creates the per-agent user and token cache for every name up to `max`. The declared `replicas:` seeds the initial count (clamped into `[min, max]`) and is what persists; the live count survives a config reload and is never written to `hive.yaml`.

**Observability.** One log line per decision — `scanner autoscale: 1→2 reason=backlog=6 oldest=41m0s (7 covered by PRs)`, `scanner autoscale: 2→1 drain scanner-2 reason=idle for 5 cycles`, `scanner autoscale: 1→2 blocked by cpu`. The trailing `(N covered by PRs)` appears only when the demand signal dropped issues an open PR already covers, and hold/blocked lines carry the same count as a `covered_by_prs` attribute. `/api/status.scannerAutoscale` carries `enabled`, `agent`, `min`, `max`, `current`, `target`, `draining`, `backlog`, `oldestWait`, the streaks and `lastDecision`; the Agents section shows the lane's scanner count with an *auto* badge (replicas show *auto* / *draining*) whose tooltip carries the last decision. The knobs live on the Features tab, in the **Review Gate** section under **Scanner lane → Scale scanners with the backlog**, beside the reviewer autoscale control (owner only; `PUT /api/config/scanner` sub-object `autoscale`). The control shows the lane's current count, target, draining replicas, backlog and last decision from `/api/status.scannerAutoscale` so an operator can watch it move.

**Replica identities.** As for the reviewer lane, the entrypoint provisions `scanner-2` through `scanner-5` (users, private groups, token caches) whether or not `scanner.autoscale.enabled` is set at boot, so the Settings switch, `PUT /api/config/scanner` or the admin MCP can turn it on without a restart ([#21682](https://github.com/hivecommons/hive/issues/21682)). A replica whose identity is missing anyway is not launched; it gets one `replica_identity_unprovisioned agent=<name>` audit row and appears in `/api/status.scannerAutoscale.unprovisioned` with a `restartReason` until a container restart provisions it.

### Pending-review expiry (`review.pending_ttl`, `review.max_redispatch`)

A pending entry is the planner's only record that a perspective was asked, so a reviewer whose kick turn dies — model timeout, proxy read timeout, pod restart — leaves entries that post no verdict and, with no expiry, made every perspective look covered until someone pushed a new commit (hivecommons/hive#12045 and #12025 sat at queue position 1 for hours with CI green and the contributor lane stuck at `no-verdict`). Each cycle the planner therefore expires pending entries older than `pending_ttl` (Go duration string, default `45m`; a negative value disables expiry) whose head still has no verdict in the artifact: the expired perspectives are dropped from state and re-dispatched in the same cycle, the governor logs `review pending expired repo=… pr=… head=… perspective=… age=… expiries=N cap_caused=…`, and the state file's `redispatches[]` counts expiries per head (`cap_redispatches[]` counts the ones the agent GitHub API cap caused; see below). Entries younger than the TTL are left alone, so a review genuinely in flight is never re-kicked, and a verdict for the head settles it however old the entries are. The same expiry releases a `revise_verdicts_before` revisit whose reviewer died.

The retry is bounded. Once a head's expiry count reaches `max_redispatch` (default 3) the planner stops re-kicking it, leaves the entries in place, and records a `requires_human` hold whose reason starts `review-dispatch-exhausted`; like every other review hold it sends one `decision` escalation event per head, `review.human_decision_label` is applied the same way as for a reviewer's own requires_human verdict, the PR shows as "Your turn" (`review_dispatch_hold`), and the governor logs `review dispatch exhausted; holding PR for a human`. A new push clears the counter and the hold along with the head's pending entries.

Expiry also covers a head whose aggregate is `incomplete`: the delivered perspectives are taken off the pending list (their reports exist) and only the undelivered ones expire and re-dispatch, against the same per-head budget. Under split dispatch with `max_perspectives_per_pr`, a perspective whose dispatch expired is asked again first, and even when the cap's count is already spent (for example by a queue-mode report for a perspective nobody was asked for): it already holds its place in the budget, and the head is owed its report (verdict flow rule 5). In one cycle the planner re-asks no more perspectives than the cap as it stands now, so lowering the cap also bounds them (across cycles each re-ask is bounded by `max_redispatch` instead). With review heads under a cap the same rule admits the perspectives a PR head is sent: an asked perspective whose head rows expired with no report is sent to its heads again even when the delivered perspectives already fill the count.

**A review the reviewer could not read because of a rate limit or a missing token is no verdict.** The read instruction tells a reviewer that could not read the diff to return `requires_human` and say so. When the only reason is a rate limit (an HTTP 429, GitHub's rate limit, or the hive proxy's per-agent cap, `agents.github_api_hourly_cap`) or a gh the agent could not use at all, the relay does not record that report (`review.UnreadableReviewReason`, `src/pkg/review/unreadable.go`). It must be `requires_human`, carry no in-scope finding, no `hive-decision-risk: high` marker and no explicit decision question (`<!-- hive-verdict: needs-decision -->`, since a reviewer that asks the owner something read enough to ask it), and its summary must say both that the change was not read and that a rate limit was the cause. For an unusable gh the test is stricter, because the same words describe code that handles the token: the summary (or decision question) must open with "could not read", "could not review" or the like, and name the cause in that first sentence. The cause is the wrapper's refusal with `reason=token_cache_unavailable` or `reason=gh_unavailable` (see the denial table in [github-cli-compact.md](github-cli-compact.md#denial-format)), or plain words that the per-agent or scoped token, or the token cache, was missing, absent, not delivered or unavailable. Policy codes such as `enumeration_disabled` or the `mode_*` gates do not count, and neither does token wording in a later sentence or in a report that does not open by saying it could not read the change. The perspective's pending entry stays open, expires after `pending_ttl` like any kick that posted nothing, and is asked again, so no person is asked and no security hold is claimed. Each re-ask counts against `max_redispatch`, or against the agent-cap budget when the hive proxy recorded the agent's cap refusal (see *An expiry the cap caused does not spend `max_redispatch`* below); either way a perspective that never reads the PR ends in a `review-dispatch-exhausted` hold for a person. Other perspectives in the same combined review that did read the PR are recorded as usual. While the head waits on the perspective it cannot approve: with no cap or under `combined_perspectives` every configured perspective is owed by name, and under split dispatch with a cap the perspective is owed by name while the dispatch state records the ask (its open row, or the delivered kick for 24 hours) and the cap's count applies regardless (verdict flow rule 5). If the other perspectives settle the head first (a `changes_requested`, or a hold for a person), the perspective is not asked again on that head; on the next head it reads the whole change, and the earlier verdict is never re-stamped. The review-request watcher logs `unreadable review not recorded as a verdict`. Any review comment the reviewer already posted saying it could not read the PR stays on the PR with no verdict behind it, and the re-asked reviewer may post another. A `requires_human` for any other reason, such as a diff too large to read, still parks the PR. Before this, the five `could not read … HTTP 429` reports on projectbluefin/testsuite#1116 parked it at 085 as "the security review withheld approval", and on 2026-11-28 a reviewer replica whose token cache was never provisioned parked PRs there the same way with "the per-agent GitHub token … is missing (reason=token_cache_unavailable)".

**The same rule applies to report files already on disk.** A report written before the relay learned to skip these is still read by every verdict collect, so the collect applies the same check (`UnreadableReviewReason`) and sets such a file aside as missing; the refresh log line counts them as `unreadable_reports_skipped`. A stored `requires_human` for that head is withdrawn when those set-aside reports alone produced it: every perspective it holds at `requires_human`, and every human summary and security hold it quotes, must come from one of them, and it must carry no decision question, no in-scope finding and no exhausted fix cycle. The head then reads `incomplete` (or has no verdict yet), and the planner asks the missing perspectives again on the normal path, under `pending_ttl` and `max_redispatch`, not on every sweep. While a set-aside perspective is owed, the head is never `approve`: the contributor rule's hands-free approve waits for full coverage, counted by name, instead. A stored hold that anything else backs, including a real report no longer on disk, stays as it is (rule 6 above). On projectbluefin/testsuite#1116 the five pre-upgrade files kept the head at 085 hours after the upgrade until this check.

**A review the proxy cut short is no verdict either, whatever it says.** Reviewers do not keep to the words the check above looks for. After the reviewer hit its 300/h cap on 2026-11-09 it wrote "GitHub reads stopped at the user's request after the hourly cap; … could not be verified" (projectbluefin/utah-packages#959) and "not assessed: GitHub API cap prevented reading" (projectbluefin/utah#1161), and both PRs parked at 085. So the relay also asks the GitHub proxy, which remembers the last time it refused each agent a request for its `agents.github_api_hourly_cap` or for `github.agent_reserve_floor` (`AgentGitHubRefusedSince`, `src/crux/proxy/agent_github_budget.go`). When the posting agent was refused at or after the time the perspective's open dispatch row was sent (or within the last hour, if no row says), a `requires_human` with no in-scope finding, no `hive-decision-risk: high` marker and no already-landed PR is not recorded (`review.CapStoppedReviewReason`); it is re-asked after `pending_ttl` like the case above. A decision question does not keep it, because a cut-short session asks for "a review with access to the changes" (projectbluefin/finpilot#659); a real question comes back from the re-review that reads the PR. An `approve` or `changes_requested` is still recorded. The test errs toward asking again: a refusal that hit the lane's previous session after this row was dispatched also counts. The record is in memory, so a restart forgets it, along with the counts. The watcher logs `requires_human from a review the GitHub proxy refused reads to is not recorded as a verdict`.

**An empty change request is no verdict.** A `changes_requested` handed in through `record_verdict` with no findings at all, no decision question, no `RedundantOf` (no named PR that already carries the change) and no review body is not recorded (`review.EmptyChangeRequest`, `src/pkg/review/empty_change_request.go`; `emptyRecordOnlyChangeRequest`, `src/pkg/github/review_verdict_relay.go`). Recorded, it held the PR at the fixing stage and sent the fixer review-fix kicks whose only finding was the "did not include structured findings" placeholder, each correctly pushing nothing until the attempts ran out ([#23392](https://github.com/hivecommons/hive/issues/23392)). A change request posted as a review with a body is still recorded, because the comment carries what the report does not. The perspective's dispatch row stays open, expires after `pending_ttl`, and the planner asks it again; each re-ask counts against `max_redispatch`, so a reviewer that keeps doing it ends in a `review-dispatch-exhausted` hold for a person. The watcher logs `changes_requested with no findings and no comment not recorded as a verdict; the perspective is re-asked after the pending TTL`.

**An expiry the cap caused does not spend `max_redispatch`.** Setting the report aside only moves the problem if the expiry that follows counts like a dead reviewer: three 45-minute TTLs is about 2h15m, and a reviewer capped that long on one head would still end in a `review-dispatch-exhausted` hold and ask a person about a PR nobody read. So the planner asks the same proxy record when a head's pending entries expire (`DispatchOptions.AgentGitHubRefusal`, `src/pkg/review/dispatch_agent_cap.go`). When every expired entry went to an agent the proxy refused at or after the entry was sent, whether or not the session posted anything, the expiry is the cap's doing. The planner then waits until the last refusal's `Retry-After` has passed (the sliding hour has a free slot, or the shared bucket has reset), for at most one hour past `pending_ttl`, because asking sooner would only be refused again; the entries stay in place meanwhile, so the perspective is not asked twice. Then it drops and re-asks them as usual, but counts the expiry in `cap_redispatches[]`, not `redispatches[]`, and logs it with `cap_caused=true`. That count has its own, larger bound, `DefaultMaxCapRedispatch` (8, about a working day at the default TTL, not a config key): a reviewer whose cap is too low to ever finish a review still ends in a `review-dispatch-exhausted` hold, with the reason `… ended at the agent GitHub API cap without a verdict`, instead of looping. One expired entry whose agent was not refused makes it an ordinary expiry, so a reviewer that dies or reports unreadable for any other reason still reaches the `max_redispatch` hold after three. The two counts are separate: cap-caused expiries neither add to nor reset `redispatches[]`. A restart forgets the proxy record, so an expiry right after a restart counts as ordinary.

The PR review queue (`GET /api/review/queue`) shows this state on unreviewed items: `pending_since` (the retained first dispatch for the current head), `pending_expired`, and `redispatch_count`, plus a reason such as `review dispatched 32m ago, no verdict yet (re-dispatched 2x after expiry)`, `review dispatch pending entry expired; awaiting redispatch` while no dispatch for the head remains live under `review.pending_ttl` or its assigned agent is paused, quota-exhausted or login-blocked, or `review dispatch exhausted: …; waiting on a human` after the generic `not reviewed at this head` line.

When an aggregate verdict is `changes_requested`, Hive builds a review-fix kick containing the aggregate findings and sends it to `review.fixer_agent`, the classified PR lane, or `scanner`. A candidate that the governor pauses in its current mode (for example a lane whose `surge` cadence is `pause`) is skipped, exactly like a paused agent, and the next candidate is tried ([#26536](https://github.com/hivecommons/hive/issues/26536)). The pause is kept: a paused agent is never kicked. When the current mode pauses every candidate, no fix is dispatched in that cycle, the cycle logs `review fix dispatch excluded` with `reason=no-enabled-fixer`, no hold for a person is recorded, and the fix is planned again when the mode changes.

Only an agent whose mode can push contents (`ISSUES_AND_PRS` or above) can repair a PR branch. When the PR owner, `review.fixer_agent`, `review.fixer_fallback_agents` and the built-in lanes (`quality`, `ci-maintainer`) all cannot push, Hive falls back to any other enabled, kick-driven agent in a push-capable mode. If there is none, it escalates at once, and the comment names the owner and its mode, lists each fixer considered and why it was refused, shows the YAML to set (for example `review: {fixer_agent: quality}` with `agents.quality.mode: ISSUES_AND_PRS`), and offers any draft fix branch another agent pushed. Hive logs the same gap at startup as `review fixer config`, and `hive doctor` reports it on demand (check `review_fixer`, also in `-json`) with the refusal reason for each configured fixer and the YAML to fix it.

A maintainer's answer on a hive-authored PR's head — a `CHANGES_REQUESTED` review or `/hive decision <instruction>` — supersedes the swarm's verdict on that head and goes to the author agent as a fix kick quoting the instruction, one kick per head. This happens even when `review.require_approval` or `review.fan_out` is off: the planner then plans only the answered heads (no reviews, and every other PR's dispatch state is left as it was), because the decision reply tells the owner the author agent will push a new head ([Danathar/dns-failover#155](https://github.com/Danathar/dns-failover/pull/155) sat at `stage/070-fixing` with no fix kick on a hive without `require_approval`). A bare `/hive decision approve` is not an instruction and kicks nothing.

With review dispatch off the planner does not kick a fix for the swarm's own verdict on a head nobody answered. A hive-authored PR that then stalls at 070 with nothing else in the hive moving it is put on the owner's turn (`hive_pr_fix_stalled`, see the dashboard's ownership table) rather than left reading as the hive's.

Set `review.fixer_fallback_agents` to an ordered list of enabled, kick-capable repair agents to route around an undeliverable fixer. An empty or unset list preserves existing behavior; setting `review.fixer_fallback_after_undeliverable` alone has no effect. With the list set, a candidate yields after that many consecutive undeliverable kicks (default 3), or after at least one refusal when its last known transcript activity is older than its agent-level `busy_no_activity_threshold` (default 30m). Missing transcript activity is unknown, and an idle agent with no outstanding refusals does not yield merely because its transcript is old.

Both review-fix kicks and stale CI-red PR re-engagements retain their existing owner/fixer selection order, then try the configured fallback list in order. Paused, disabled, on-demand, non-kick, cadence-paused, provider-backed-off or already refusing fallback agents are skipped. Routing is logged, and the next repair returns to the primary once its refusal count clears. No turn is interrupted or restarted, and a fix already delivered to a fallback remains pending under the usual `pending_fix_ttl` rather than being dispatched twice.

A review fix for a PR that changes a file under `.github/workflows/` goes to an agent that can push workflow files. GitHub refuses that push from a token without the Workflows permission, and only lanes at mode `ISSUES_PRS_MERGE` get a token that asks for it, so a fix sent anywhere else would be done and then lost. Hive keeps the order above but picks the first candidate that can push workflow files to the PR's repository: its token must ask for the permission, and it must serve that repository (an agent whose `repos:` list names only other repositories is passed over, since the hive refuses that agent's work on any repository outside its list). After the usual candidates, Hive tries every lane that can push workflow files to the repository, by name. The first of them is the lane the `hive/workflows-lane` label sends issues to. Each of these lanes is held to the same checks as every other candidate: enabled, unpaused, kick-driven and not on demand, and, when `review.fixer_fallback_agents` is set, not refusing kicks or backed off. If no candidate can push workflow files, the fix goes where it always did. Only the hive's own PRs are moved this way. A contributor PR the hive adopted in place (`stage/074-adopted-by-hive`) keeps its usual fixer even when it edits workflow files, because its branch carries workflow changes a contributor wrote, and a token that can push workflow files must not be the one that republishes them. Hive reads the PR's file list only while planning a fix, only when the first candidate cannot push workflow files, and once per head; a PR whose files cannot be read routes as before and is read again next time. Each move is logged as `review fix routed to workflows-capable fixer`, with the PR, the head, the agent the fix moved from and the agent it went to.

PR-branch rework only goes to an agent whose mode can push contents (`ISSUES_AND_PRS` or above). That covers review-fix kicks, stale CI-red re-engagements, review-feedback and fact-check rework, and base repair (hivecommons/hive#20677). An `ISSUES_ONLY` or `ADVISORY` candidate, such as the scanner at ACMM L4, is skipped because its token has no `contents: write` and every push it made would be refused. When a configured candidate was skipped for that reason, the enabled `quality` and `ci-maintainer` lanes whose own mode can push are tried after the configured candidates. A hive where no candidate is push-blocked routes exactly as before. A rerouted kick names the owner and tells the fixer to treat the owner's findings on the PR as advisory input. When no candidate can push, the PR is escalated at once: a CI-red PR gets `needs-human` on its first settled red pass, and a `changes_requested` PR gets a `requires_human` hold. The re-dispatch budget is not spent. If someone removes `needs-human` without giving the hive a push-capable fixer, the next settled red pass escalates the PR again. A conflicted PR that nobody can push is not listed for any agent, and the hive logs it once per head. Push capability is read from the agent's configured `mode:` or its ACMM default. With neither set, routing is unchanged. The scanner's own token scope is not widened.

Before a conflicted PR is handed out at all, the hive tries one **mechanical derived-conflict merge** on it (hivecommons/hive#28957): when the PR is one the conflict bucket dispatches — the hive's own, adopted, a trusted author's or operator-requested — and its head branch is in the same repository (never a fork's, whose branch the base repository's remote cannot push, and never a dependency bot's), the hive merges the base tip into the head itself through the repository's own `.github/scripts/derived-conflict-merge.sh` (the resolver step, hivecommons/hive#29021), which resolves only conflicts with a known deterministic step — the generated dashboard index and the line-break docs pages — and declines anything else, leaving the tree untouched. The API reference pages cite files without line numbers, so a conflict in them is a content conflict the resolver declines. The script and the generator it calls run from a trusted checkout of the base tip, never from the PR's tree, in a step whose environment carries no git credential and has every token-shaped variable stripped; only the fetch and the push run with the credential, and the push is a fast-forward of the head the classification saw, so a branch that moved is rejected by git itself. A resolved conflict lists no row: the pushed head is classified fresh on the next pass, the required checks run on it as for any push, and an approving verdict is carried onto it only when GitHub reports back exactly the merge the hive produced (see [Delta re-review](#delta-re-review-reviewdelta_rereview-reviewdelta_trivial_lines-reviewdelta_max_age)). The attempt is bounded once per head — a persistent ledger settles a decline for its head and retries an error after an hour — and once per pass, so a pass never stalls behind a queue of merges; a repository whose base branch carries no resolver script is declined after one REST read and dispatches exactly as before. The bare mirrors the step fetches into live under `/data/derived-conflict-mirror`, one per repository, and the per-head ledger at `/data/derived-conflict-merges.json`.

Fix dispatches are capped by `escalation.MaxReEngagements`; once exhausted, dispatch state records a `requires_human` hold for the PR head so the automated loop stops. There are four exceptions. The first is a person's direction ([#23538](https://github.com/hivecommons/hive/issues/23538)). An answer with a body (not an approval) that stands on the current head and was recorded after the newest fix kicked for the PR earns that head one fix past the cap. This applies to hive-authored and adopted PRs alike. The grant is keyed on time: the fix it allows is kicked after the direction, so once that fix finishes without a new head the PR reads exhausted again. Until the kick lands, the stage engine, the tracker and the overview cards all treat the head as fixable.

The second exception is a diagnosed fix ([#23854](https://github.com/hivecommons/hive/issues/23854)). A PR the hive itself escalated at the fix-loop cap carries `needs-human`, and no lane works it. When a hive agent then posts a triage note with a `FIX_DIFF` verdict and at least one concrete file line, the hive grants ONE more fix dispatch carrying that diagnosis. The grant needs a hive-raised escalation (never a person-applied `needs-human`), no reporter-trust hold and no pending decision. It is spent once per escalation and only when the kick is delivered. It is skipped when the head moved since the diagnosis, because the named lines may be stale. The label stays on: a green head lifts it through the ordinary un-park, and a still red head stays with the person.

The third exception is a regression the last attempt introduced ([#23643](https://github.com/hivecommons/hive/issues/23643)). It applies when the attempt that spent the cap was kicked for another head, and the `changes_requested` review of the head it pushed blocks only on findings that are new. A finding is new when no blocking finding on the earlier head has the same title. Each new finding must also name a concrete fix (`review.ConcreteRemediationText`). The head then earns one more fix (`review.RegressionGrantAttempts`), and its prompt lists only those findings. The grant is refused, and the PR parks as before, in these cases:

- A finding repeats an earlier one.
- A blocking perspective's summary says an earlier finding is still present or not fixed.
- The review blocks without a structured finding.
- A new finding has no concrete fix.
- The head is the one the extra attempt pushed, because the grant only applies at exactly the cap.

The grant serves the hive's own PRs. An adopted contributor PR's verdict at the cap is already `requires_human` (see below), so it parks for a person as before. Until the kick lands, the stage engine and the tracker treat the head as fixable. They judge it against the verdict artifact. The overview cards read no file, so they show the head as exhausted until the dispatcher kicks the fix.

The fourth exception is the reroute policy (`review.fix_exhausted_reroute_attempts`, default 1; negative disables it). A head at the cap used to park for a person the moment the dispatcher refused another fix, even when a fixer agent none of the PR's recorded attempts ran on was available. The reroute spends a bounded number of extra attempts past the cap dispatching to exactly such an agent — an explicit reroute to another clanker — and the head parks only when that budget is spent too, or when no untried, push-capable candidate exists (the park's 085 comment names a spent reroute only when the dispatch state marks an attempt as rerouted, never for one a direction or regression grant allowed). The reroute respects the workflow-file routing rule above: an agent that cannot push the PR's workflow files never takes the rerouted fix. The regression grant keeps precedence when both apply, since it narrows what to fix rather than who fixes it. Until the dispatcher kicks the reroute or parks the head, the stage engine, the tracker and the overview cards read the head as fixable (a reader-side probe that enumerates candidates exactly as the dispatcher does, over the configured agents; the PR's lane, its workflow files and runtime liveness stay the dispatcher's to judge, and once the dispatcher has parked the head on the cap since its last fix, readers show it parked rather than fixing). The delivered reroute records the taking agent in the dispatch state's per-attempt rows like any other fix, and its prompt names the agents that already tried.

The verdict refresh reads the same count. For each PR the hive did not open that the stage store records as adopted in place (the live adoption, not the 074 label, which is gone once the PR parks at 085), the aggregate's fix cycle cap (`review.DefaultFixCycleCap`, the same 6) compares against the attempts the dispatch state records for the PR, counted only while no fix is pending on the judged head. At the cap a `changes_requested` head, or a contributor decision question with something left to fix, becomes `requires_human` with "fix cycle cap reached (6/6)", which a trusted maintainer's GitHub **Approve**, `/hive approve` or `/hive decision approve` on that head releases. The hive's own PRs (the App's login or this hive's identity), its superseding copies included, are left out: their verdict stays `changes_requested` and the stage engine's fixer-exhausted route below handles them. The dispatch state keeps a PR's attempts for good, so a PR a person took back from the hive gets no count once it is no longer adopted.

Once that cap is hit the hive is no longer fixing the PR, and the stage must say so ([#15744](https://github.com/hivecommons/hive/issues/15744)):

- The stage engine moves a hive-authored PR the dispatcher refuses with `fix-attempts-exhausted` from `stage/070-fixing` to `stage/085-needs-decision` with reason `fixer-exhausted:<N>`, unless it re-authors the PR first (once per issue). The tracker captions it `fixer gave up after N attempts — <first line of the reviewer's last finding>`. On a hive-authored PR the lead action is **Give direction** (`decide:direction`, the fixer's one more run), and *Close as not planned* sits in the Decide… submenu; no re-author answer is offered, since the hive re-authors on its own. One decision comment per head lists *Give direction*, *Hand it to a person* and *Close as not planned*; it goes through the normal write-back gate.
- A contributor's PR the hive adopted in place takes the same park from `stage/074-adopted-by-hive` and is never re-authored. Neither the comment nor the tracker offers *Give direction* here, though a direction a person records on the head (for example `/hive decision <direction>`) still earns the one granted fix described above: **Approve** leads (the head's verdict is the fix cycle cap's `requires_human`, named in the comment even before the refresh flips it), with *Hand it to a person* and *Close as not planned*. The park keeps its reason past the 074 dwell instead of turning into the generic `adoption-stalled:<lane reason>` escalation.
- A `070-fixing` row never claims `Fixing · @bot` when no fix job is dispatched or running. If the dispatcher excludes the head (attempts exhausted, no enabled fixer, budget), the caption reads `Fixing paused — <why>; no fix job is dispatched` (plus `conflicting with the base branch` when the PR is dirty) and the stage actor is *nobody*.
- A stale answered decision (`decision-answered`) does not clear `stage/stalled` or move the PR back to 070 while the fixer is excluded and the head has not changed; the 085 park is preserved.
- The `review fix dispatch excluded … reason=fix-attempts-exhausted` WARN is logged once per (PR, head, reason); later cycles log it at debug.

### Who may be pushed to: `all_authors` and the retired `fix_human_prs` push

A review-fix kick tells the fixer agent to check out the PR branch and push a commit to it. That is fine on a PR one of the hive's own agents opened; on a contributor's fork (reachable through GitHub's "allow edits by maintainers") or a maintainer's branch it is a bot rewriting someone else's work before any person has looked at it. Reviewing and pushing are therefore separate:

- Every open PR is **reviewed**, whoever opened it ([#12974](https://github.com/hivecommons/hive/issues/12974)). `review.all_authors` used to be the switch for this; it is now a deprecated no-op that is still accepted (so existing `hive.yaml` files load) and logged once at boot. Remove it. Being reviewed never implies being pushed to.
- `review.fix_human_prs` is retained as an audited refusal setting only. It no longer lets the fix kick be dispatched for a PR whose login author is **not** a bot-shaped login (`[bot]` suffix); a plain-login `github.ai_author` is still reviewed but never pushed to: GitHub's squash attributes the landing commit to the PR author, so a hive follow-up commit can only pass "Sign-off survives the squash" by forging that author's `Signed-off-by`, which Hive must not do. The one person-login exception is a contributor PR the stage reconciler adopted in place (`stage/074-adopted-by-hive`, [#12987](https://github.com/hivecommons/hive/pull/12987)): adoption is the explicit decision that the hive owns that branch. A PR adopted by **supersession** also wears the 074 label while the hive's copy on `hive/adopt-<n>` is worked, but its branch stays its author's: the planner reads the stage store's adoption record, never pushes to such an original whoever opened it, and audits the refusal as `review_fix_withheld` with exclusion reason `superseded-by-hive-copy`. The copy is where the fixes go. Reviews of the original are unchanged.
- `review.contributor_prs.base_sync` (default off) is narrower: it only lets PR follow-up call GitHub's update-branch API for a hive-authored lane PR whose head is in a contributor fork, whose base moved (`behind`/`dirty`), and whose author enabled "allow edits by maintainers". `behind` produces a GitHub-authored merge commit; `dirty` falls back to the base-moved repair note and kick. Fork pushes still do not pass through Hive, so stale-head prevention is a post-push note/kick rather than a true pre-push rejection.

For PRs the hive did not author, the scanner never pushes new content or fixup commits: it comments with the proposed change (or a GitHub suggestion) and leaves the author to apply it. The only sanctioned writes are the base-sync above and hive-owned cleanup of a bad commit the hive itself already pushed, which must drop/amend that commit or re-home it through the adoption/DCO supersede path; governance and policy text is never changed without the author's or a maintainer's consent.

**A PR held as a duplicate is not pushed to either.** Beside the authorship check, the planner reads the stage record's duplicate hold before every fix kick: a PR held behind another open PR that fixes the same issue (the one-PR-per-issue rule, [hive-merge.md](hive-merge.md)) gets no fix, because no push lifts the hold — the winner merging or closing is what settles the pair, and so does the loser being kept open after the sweep's notice: a person reopening it, or the `hive/keep-open` label, ends the recorded hold on the next stage pass ([#29460](https://github.com/hivecommons/hive/issues/29460)) and a fix can be kicked again. The fix is withheld and audited as `review_fix_withheld` with exclusion reason `held-as-duplicate`, a policy skip like `superseded-by-hive-copy` that spends no fix attempt; the `changes_requested` verdict still stands and the review is still published, so the author reads the findings while the row waits for its winner ([#29023](https://github.com/hivecommons/hive/issues/29023)).

Before every fix kick the planner checks authorship. A PR may be pushed to only when its author LOGIN is an agent (`github.ai_author` or a `[bot]` login) and not another bot: a login that `review.bot_authors` lists (`*[bot]` by default) is another bot's PR unless it is this hive's App or `ai_author`, or the PR carries an agent attribution. Such a bot (a GitHub Actions promotion or release workflow, Dependabot, Renovate) rewrites its branch on its next run, so a fix pushed there is lost and can leave the PR red until then. The fix is withheld and audited as `review_fix_withheld` with `setting=review.bot_authors` and exclusion reason `other-bot-author`; it spends no fix attempt. The reviewer is told the bot cannot apply a fix either, so a finding the PR carries over from its base is written as a finding about the base branch, with the fix a maintainer can land there. An operator who sets `review.bot_authors: []` keeps the `[bot]`-login rule alone. The audit-trail agent and the `-- hive:` attribution trailer are not consulted here: under a person login the squash is attributed to that person, so a hive-signed fix commit would be rejected by the squash sign-off gate as `bot-signoff` ([#12897](https://github.com/hivecommons/hive/issues/12897), [#13124](https://github.com/hivecommons/hive/issues/13124)). That fix is withheld, regardless of `fix_human_prs`, and proposed in the review instead; the contributor relay's `fix-pr` task is the channel that lands a correctly signed commit. The one person-login exception is a PR the stage reconciler adopted in place (`stage/074-adopted-by-hive`), where adoption is the explicit decision that the hive owns the branch and fixes it there.

When the check refuses, the `changes_requested` verdict still stands and the review is still published (`post_comments`). The reviewer's kick for such a PR carries an extra instruction: no agent will push to this branch, so every fix it wants goes into the review comment as a ```` ```suggestion ```` block or a ```` ```diff ```` patch the author can apply, and the reviewer must not check out or push to the branch itself. The refusal is recorded once per PR head in dispatch state (`withheld_fixes`) and on the audit log as `review_fix_withheld`, with the PR, its author, and the setting's value at the time (`setting=review.fix_human_prs=<value>`; a reason naming the squash sign-off gate when it was on), so a fix that did not happen can be traced rather than guessed at. A new push to the PR is a new decision.

**Another bot's head is reviewed once more when a required check recovers.** A review of another bot's PR can ask for changes only because a check the base requires was red when it ran: the head's one build died on a network error before any build step, and the review asked for a re-run that passes. The hive does not push to that branch, and a verdict settles its head until the head moves, so a person's passing re-run used to reach nobody. The planner therefore re-asks such a head once, as a same-head revisit (every perspective, never a delta, and never counted toward a forced fix), when every required check it saw red at the verdict has passed since and no required check on the head is red or still running. It decides from the CI snapshot only, never from the review's text: a required check's latest run on the head completed `failure` or `timed_out` no later than the verdict's reports reached the relay (the newest `report_receipts[].received_at` of the head's aggregate, else its `first_recorded_at`; never `recorded_at`, which every collect restamps), in a snapshot taken after that (so no re-run had replaced it when the review ran), and a later snapshot shows a run of that check that completed `success` after it. A re-run that concludes `neutral` or `skipped` is not evidence the failure was transient, so only `success` re-asks. A check already green when the review ran asks nothing, and so does a check the base does not require. A head whose security perspective asked for changes (or for a person, or rejected) is never re-asked this way, red build or not: the re-review would ask it from scratch, and its softer answer would replace the security finding. The same holds for a head the security review routed to a person (`security_routed_to_person`, or a security `requires human` summary) and for a verdict carrying a decision question for a person (`decision_requested`): a green build answers no question put to a person. The record is kept per head in dispatch state (`check_recovered_revisits`, with the red checks, the verdict's time, when the re-review's kick was planned and when a report for the head arrived after it), so the head is asked at most once, across restarts too, and a new head starts over. The ask is spent only by a planned kick: a cycle with no free reviewer or no slot leaves it for the next cycle. Once asked, the head stays due (under the usual in-flight guard and `pending_ttl`) until every perspective it is owed has answered the re-review: a report for a dispatch planned at or after the ask (its `dispatched_at`), plain or a review heads' decision, never a review head's report alone and never an advisory or queue-mode review, or has at least been kicked by it, with none of the re-review's rows still pending. The record keeps every perspective (or review head, or decision) the re-review kicked, and none is ever kicked twice, so an answer the relay recorded without a dispatch time, or one that never comes, cannot keep the head open or get a perspective asked again. Where perspectives are asked one at a time (`combined_perspectives` off, the default, with one reviewer), the ones already answered or kicked are not asked again, so the perspective that asked for changes is reached even when it is not the first. After that the head is never due again. A required run that has not completed (queued, running, stuck, waiting on a deployment approval, or of a producer the base's policy does not pin) keeps the head from being asked. The governor logs `review revisit planned: a required check red when the verdict arrived has passed` when the ask is spent, and `review revisit ended: every owed perspective answered the re-review` (or `review revisit ended: some owed perspectives answered without a dispatch stamp, or not at all`) with the head's `verdict` and `answered` and `kicked_only` counts when it ends. A re-review also ends as soon as the head's verdict leaves this path (an approve, a `requires_human`, a reject, or a security or person signal): the record is closed with that verdict and never picked up again, even if the head later returns to `changes_requested`. An approve then follows the PR's normal lane; a second `changes_requested` stays on the Overview card's `bot_pr_review_changes` row. A person's PR, a contributor's and the hive's own are never re-asked this way.

**Upgrading.** Older configs may still show `fix_human_prs: true` because a prior compatibility rule promoted `all_authors: true`. Both values are left in config for audit/UI continuity — `all_authors` no longer does anything, and branch-push fix kicks still require hive authorship.

### Cheaper model for bot-authored PRs (`review.bot_author_model`)

PRs opened by other bots (Dependabot, Renovate, github-actions) are mostly lockfile and version bumps, and over Oct 13-27 2026 they cost $38.61/day across three hosted hives ($30.60/day on the busiest), every one reviewed on the frontier model. Setting `review.bot_author_model` routes those reviews to a cheaper model:

- `review.bot_authors` is the login list. Entries match case-insensitively; a leading `*` matches a suffix, so the default `*[bot]` catches any GitHub App. The hive's own App login (`project.ai_author`, or the App's `[bot]` login when it authors PRs) never matches, whatever the list says: the hive's own PRs are reviewed as before. The same list decides which PRs the fixer never pushes to and which reviewer findings go to a maintainer instead of the bot (see [Who may be pushed to](#who-may-be-pushed-to-all_authors-and-the-retired-fix_human_prs-push)).
- `review.bot_author_model` is `model` or `backend/model` (`gpt-6-luna`, `copilot/gemini-flash-3-5`). It replaces whatever the reviewer's `review_models` pool or `perspective_models` chose for that kick, the same way: the kick's independent-review instruction names it and the reviewer runs the review in a sub-agent with that `model`, so **the reviewer agent's engine must be able to launch it**. A pool decision to skip or hold for a human is kept. Recommended values from `pkg/tokens/pricing.go`: `gemini-flash-3-5` ($0.075/$0.30 per MTok) or `gpt-6-luna` ($0.10/$0.50), against `claude-fable-5.1` at $10/$50. Empty (the default) leaves the route off.
- `review.bot_author_full_review_paths` are globs (`**` spans directories; a pattern without `/` also matches the base name) that keep a bot PR on the full-strength model when any changed file matches. The default is CI workflows and Dockerfiles only; lockfiles are deliberately not excepted, since they are the bulk of bot PRs. Set it to `[]` for no exceptions. The planner lists the PR's files once per head (only for a listed bot's PR about to be reviewed) and a PR whose files could not be listed is **not** downgraded.

Routed kicks carry `bot_author_routed` on the dispatch kick and the model lands in the verdict's `review_model` as usual; the governor logs `review routed bot-authored PR to bot_author_model`. The route applies to the swarm's per-perspective and combined kicks; the cadence (queue-mode) kick's `review_with=` annotation still comes from the agent's `review_models` pool alone.
### Delta re-review (`review.delta_rereview`, `review.delta_trivial_lines`, `review.delta_max_age`)

A re-review is a review of a PR the hive already judged at an earlier head SHA. Over Oct 13-27 2026 re-reviews were 28% of hive's attributed reviewer spend and 53% of Bluefin's, because every one re-read the whole PR. With `review.delta_rereview` on (the default) the planner looks for the most recent verdict for the same PR at another head within the artifact's retention and, when it finds one, builds the kick differently:

- The prompt opens with a **`DELTA RE-REVIEW`** block naming the previous head, when it was judged, the aggregate and per-perspective verdicts, and the exact `gh api repos/O/R/compare/<prev>...<new>` commands for the file list and the unified diff. It tells the reviewer to read only the hunks in that compare (and enough of their surroundings to judge them), to re-check each previous finding by file and line and say whether it is fixed, still present or no longer applies, and that its verdict is still for the whole PR at the new head. When the governor fetched the compare itself, the block also lists the changed files and line count.
- When the compare is known and the delta is **empty** (a force-push or rebase with the same tree), or the previous verdict is an **approve** and the delta is under `review.delta_trivial_lines` changed lines (default 20) touching no file that verdict recorded a finding in, no reviewer is kicked: the previous aggregate is **re-stamped** onto the new head with the new `head_sha`, `body_digest` and `recorded_at`, a `delta` block (`previous_head`, `trivial: true`, `changed_lines`, `note`) and a `delta re-review: …` reason, and the governor logs `review delta re-stamped verdict without a session`. A negative `delta_trivial_lines` keeps the re-stamp for identical trees only. A head that already has a review in flight is never re-stamped. A re-stamp publishes nothing for the new head — no review, no status-comment update — except the same-patch carry below, which posts one note on the PR.
- A previous **`changes_requested` or `requires_human` is never re-stamped across a real change**, however small. The change is usually the author's answer to it, and a fix often lives in a different file from the one a finding was anchored on (a finding on a workflow asking for a config file's line references to change is fixed in the config file). Before this rule the old verdict was carried onto the fix head unread, nothing was published for it, and a contributor PR went back to `stage/072-returned-to-contributor` with nothing new to fix. Such a head now gets a delta review; only an identical tree, a PR with no diff against its base, or the same three-dot diff carry below carries the verdict. A `changes_requested` that holds nothing the author can read (no in-scope finding, reviewer summary or question) is not re-stamped at all. A verdict an older hive carried across a real change is dropped when `review-verdicts.json` is read, so the head reads as not yet judged (050) and is reviewed.
- When a re-stamped verdict sends a PR back, the review it carries is the one on the previous head. The withheld-fix log and the `review_fix_withheld` audit entry say so (`carried_from=<head>`, "verdict carried … without a review (nothing published for this head)") instead of claiming a review was published — no review is published for a carried verdict; the same-patch carry's note records the carry, it is not a review — and the Activity Monitor's Review track reads *carried from &lt;head&gt;* rather than *not started*.
- An **approve** also survives the hive's own merge of the base into the PR, at any delta size. When the hive brings an approved PR up to date (update-branch for `auto_merge.require_current_base`, a `behind` sweep, the hold guard's mergeability upkeep or `review.contributor_prs.base_sync`; GitHub's merges API for merge-forward), the new head used to have no verdict and the PR fell back to `review-gate:no-review-bundle` until a reviewer "delta reviewed" base code that had already been reviewed and merged upstream ([projectbluefin/fsdk-containers#482](https://github.com/projectbluefin/fsdk-containers/pull/482)). The approve is re-stamped (`delta.base_sync: true`, note `hive base-sync; the base's changes … are disjoint from the PR's files`) when all of these hold:
  - following first parents from the new head back to the reviewed head, every commit is a two-parent merge, authored by the hive App and committed by GitHub itself (`web-flow`): what update-branch and the merges API make. A merge by a person or another bot, a merge pushed with git (agents may commit under the App-linked identity), or any non-merge commit on that path does not count (the base's own commits, which the merge brought in, are not on it);
  - the last merge's second parent is the base branch's merge base with the head, so the base contains it, and any earlier merge's second parent is on the base below it (the hold guard's hygiene-merge shape, [#14535](https://github.com/hivecommons/hive/issues/14535));
  - the files the delta changes are exactly the files the base changed since the reviewed head's merge base, and none of them is one of the PR's own files.

  Together those mean every file at the new head is either the reviewed head's or the base's, as a clean merge of a base that touched none of the PR's files produces. GitHub refuses a conflicting update-branch or merge rather than resolve it, and a merge whose tree is anything else fails the file checks, unless all it did was take the base's version of a file both sides changed. That is the same result as a PR whose change already landed on the base. When the base touched a PR file, the planner falls back to the delta review above. A prior `changes_requested` or `requires_human` is never carried this way: its delta review re-checks what the reviewer or a person still has open. A negative `delta_trivial_lines` turns this re-stamp off too. Only the review verdict is carried: CI still runs on the merge head, which is what `auto_merge.require_current_base` asks for ([#13634](https://github.com/hivecommons/hive/issues/13634)). The proof costs two more compare calls (the PR's files against the base branch, and the base's side of the merge), and only for a head whose first-parent path back to the reviewed head is all hive merges (the delta itself may also list the base's own commits, which the merge brought in).
- The hive's own **update-branch also carries an approve straight away** when the merge was clean ([hivecommons/pluk#584](https://github.com/hivecommons/pluk/pull/584)). Every path that update-branches a PR (a `behind` sweep, a merge-train sibling after its front merges, the serialized merge lane's front, `auto_merge.require_current_base`, the stale-red and missing-check refreshes) still updates the branch, since GitHub will not merge a behind head; when the head it updated holds a merge-eligible approve, the hive reads the new head back (retrying a few seconds while GitHub still reports the old head, because update-branch answers 202 and merges asynchronously) and re-stamps the approve onto it when every commit between the two heads is a two-parent merge of a base commit and the PR's own patch against its merge base has the same patch id before and after (the same test a hold uses, `cleanBaseMergeComparator`). The re-stamp records `delta.clean_base_merge: true` with the note `carried from <head>: clean base merge left the PR's patch unchanged`. A merge that resolved a conflict, any non-merge commit, a rebase or squash, or a compare the hive cannot read is not carried, and the head falls back to the base-sync rule above or a delta review. The one merge that resolves a conflict and still carries an approve is the hive's own derived-conflict merge, below — it proves the merge itself, not an unchanged patch.
- The hive's own **derived-conflict merge carries an approve across a conflict the hive resolved itself** (hivecommons/hive#28957). Before the conflict bucket hands a conflicted PR to a fixer, it can merge the base into the head mechanically when every conflicted file is a derived file with a deterministic resolution step (the mechanical merge, described with the fix-dispatch rules above); resolving a derived file changes the head's content, so no patch-preservation proof can carry the verdict, and what the approve rests on instead is that the new head is the hive's own merge and nothing else. After the resolved push the hive reads the new head back from GitHub and re-stamps the approving verdict (`CarryApprovedReviewAcrossDerivedConflictMerge`) only when GitHub reports exactly the merge the hive produced: a two-parent merge of the old head and the base tip whose tree is the one the resolver produced. The re-stamp records `delta.derived_conflict_merge: true` with the note `carried from <head>: the hive's derived-conflict merge reproduced the same tree`, so the dashboard can say the approval was carried across the mechanical merge rather than re-earned. Anything else — the branch moved, a person pushed, the reproduction differs, a failed read, or a prior verdict that is not a merge-eligible approve — records nothing and review is asked for again, as for any head with no verdict; a `changes_requested` or `requires_human` is never carried this way.
- A verdict is also **carried across a rebase or force re-push that leaves the PR's own three-dot diff against its base identical** ([#25873](https://github.com/hivecommons/hive/pull/25873)). The compare from the reviewed head to such a new head rewrites every commit (GitHub reports the pair `diverged`), so it looks large, but the change the reviewers judged did not move. Only a `diverged` compare attempts the proof — an ordinary incremental push keeps the cheap delta path — and the proof costs two more compares: the PR's files against the base at both heads, which must match file for file (same paths, statuses, additions/deletions and hunk bodies; only hunk line numbers may move, never under `.github/`), and the base's own movement between the two merge-bases, which must touch no path the refresh-only head contract treats as sensitive (`.github/scripts/refresh-only-head.sh`, `DELTA_POLICY=deny`: dependency manifests and lock files, Dockerfiles, `.dockerignore`, FOSSA config, `src/deploy/`, CI workflows, actions and that script — the same list that script enforces, pinned to it by test, so a carry never has a second, weaker notion of a safe base change). An unreadable or file-capped compare proves nothing and never carries. The prior verdict must hold a report from every perspective it was owed (the completeness rule below); a `changes_requested` is carried as `changes_requested` — a re-push can never convert a negative into an approval — and one with nothing the author can read is not carried at all. The carry records `delta.same_patch: true` with `base_delta` (the base's own moved paths), `carried_at` and `previous_recorded_at`, and it is the one re-stamp that publishes something for the new head: a note on the PR naming the head the verdict came from and when it was recorded, because a verdict carried onto a head no reviewer read must not be silent. Posting can fail; the record keeps whether it landed (`delta.note_posted`, written only after the post succeeded), and the stage tracker claims the note only when that flag is set.
- A delta review the compare reaches through a **hive base-sync never charges the PR for the base**. When the delta is the hive's own merge of the base but the verdict is not re-stamped (a prior `changes_requested` or `requires_human` keeps its delta review, and so does a base change that touches one of the PR's files), the `DELTA RE-REVIEW` block names the files the base changed and says they are the base's own changes, reviewed and merged on the base, not this PR's: the reviewer must not review them here and must not raise a finding against the PR for what the base brought in. They are also kept out of the delta's file list and line count, so the prompt reads *the PR's own delta*; a file both the PR and the base changed stays in scope, and the reviewer judges only the PR's own hunks in it. Before this, such a review read the base's files as the PR's change, and a Tier 1 or Tier 2 policy change that had already been merged on the base came back as `requires_human`, parking the PR for its owner over a commit the hive had pushed itself (Danathar/openaudible-autoupdate#284, [#23185](https://github.com/hivecommons/hive/issues/23185)). The approve re-stamp above is unchanged.
- **Any other merge in the compare keeps the base's files out too, whoever pushed it** ([#25781](https://github.com/hivecommons/hive/issues/25781), [#28244](https://github.com/hivecommons/hive/issues/28244)). A merge a person, a contributor relay or an agent pushed with git is no base-sync, and none of the merge proofs above carries a verdict across it — only the trivial re-stamp can, since it reads the raw compare before this scoping: a prior approve whose whole compare, the base's files included, is empty or under `review.delta_trivial_lines` and touches no file that verdict flagged is re-stamped as anywhere else. The delta review reads the PR's own files against the base branch at the new head and at the previous one (two compare calls). A delta file in neither list holds the base's content: the prompt names it, says not to review it or raise a finding against the PR for it, and leaves it out of the delta's file list and line count. A file the PR changes, including one whose conflict was resolved by hand, stays in scope. So does a file the PR changed at the previous head and no longer does, which the prompt names so the reviewer judges whether the PR still holds without it. When every file in the compare holds the base's content, the prompt says the PR's own change since the previous head is empty and asks only for the previous findings to be re-checked against the PR's diff at the new head. If either compare cannot be read, the whole compare stays in scope.
- The **full** review stays for a first review (no prior verdict at another head), when the prior verdict was `reject` or `incomplete`, and when it was `changes_requested` with findings recorded more than `review.delta_max_age` ago (default `72h`): the flagged code has had time to move on and the record of it is stale. It also stays when a review head left the prior verdict unanswered (`missing_heads` with no report from that head): that head judged nothing there. And it stays when any perspective of the prior verdict never read the PR: a `requires_human` whose summary only says a rate limit or a missing token kept it from reading (the same check as *A review the reviewer could not read because of a rate limit or a missing token is no verdict*), with no in-scope finding from that perspective. Such a perspective is still in the prior verdict (its `requires_human` was recorded), so the per-perspective rules below would ask it for a delta; it judged nothing, so the whole head gets a full review and the prior is not re-stamped, not even across an identical tree or an empty base diff. The check reads the human summaries the stored verdict kept, so it holds even when the report files behind it are gone, and a decision question on that verdict does not exempt it. The planner skips the compare fetch for such a prior, as it does for the others above.
- A delta is asked only of a perspective that **reported at the prior head**. A perspective can be asked and never report while the others settle the head, and a delta would ask it only about the change since a head it never read. Under split dispatch each kick decides for itself: a perspective present in the prior verdict gets the delta, an absent one a full review. A combined kick is one prompt, so it is a full review when any perspective it asks is absent from the prior verdict; with review heads, each head's combined kick follows the same rule.
- A prior verdict is **re-stamped only when it holds a report from every perspective it was owed** (its recorded `owed_perspectives`; for a verdict recorded before that field, the kicks delivered for that head in the last 24 hours) and meets the coverage the current settings ask of a head (verdict flow rule 5). Otherwise the head gets the delta review above, even across an identical tree. A cap lowered since the prior head does not lower this: what that head was owed is what was recorded. With review heads the check is per perspective, not per head: a head added to the configuration since the prior head gets a delta for a perspective another head reported there. A verdict at the current head is never treated as a prior.
- When the known delta touches documentation and changelog files only (`.md`, `.mdx`, `.rst`, `.adoc`, or anything under `docs/`, `doc/` or `changelog.d/`), the `DELTA RE-REVIEW` block adds a docs-only line: the reviewer judges the delta for `docs-currency` and `intent-alignment` (`review.DeltaDocsOnlyFocusPerspectives`), and for every other perspective only confirms the delta changes no code and re-checks that perspective's previous findings, without re-reading the rest of the PR. Every perspective still reports, so the aggregate for the new head is complete, and the read stays one short delta.

Every delta aggregate records `delta.previous_head` (and `delta_previous_head` on each perspective report, stamped from the dispatch state like `review_model`), so the cost dashboard can split delta reviews, re-stamps and full reviews. The compare is fetched once per candidate head (no verdict, no pending entry, a prior at another head that can anchor a delta: not `reject` or `incomplete`, and no review head left it unanswered) with one 300-file page; a bigger or failed compare still gets the delta instruction, just without the file list and never the re-stamp.

## Independent fact-check for analysis PRs (`review.analysis_factcheck`)

The swarm's built-in perspectives are shaped around code diffs. On a PR that is an analysis or a report (a docs assessment, an audit write-up, a scored comparison) they judge the build, the layout and whether the diff matches the PR body, not whether the content is true. The fact-check pass is an opt-in second reviewer for that kind of PR: a different agent re-verifies what the author claimed, so a person reviews after an agent has already checked the work ([#19074](https://github.com/hivecommons/hive/issues/19074)). It is off by default and changes nothing for a hive that does not enable it.

### Enable it

```yaml
review:
  analysis_factcheck:
    enabled: true
    author_agents: [quality]     # agents whose PRs qualify; a PR also qualifies by label
    labels: []                   # e.g. [analysis]; matched case-insensitively on PRs an agent opened
    reviewer_agents: [reviewer]  # who may run the pass; default review.reviewer_agents, else role: reviewer
    reviewer_model: ""           # optional: pin the review to a model (a sub-agent runs with it)
    independence: model          # agent | model | family
    max_rounds: 3                # author/reviewer rounds per PR (1-10)
    ready_policy: human          # human | hive
    revision_wait: 6h            # how long the author has to push a revision after findings
    authoritative_files: []      # default: MAINTAINERS, MAINTAINERS.md, OWNERS, CODEOWNERS, .github/CODEOWNERS, .project/maintainers.yaml, GOVERNANCE.md
    rubric: ""                   # extra guidance for the reviewer, e.g. where the scoring rubric lives
```

`enabled` with neither `author_agents` nor `labels` fails config load, because no PR would qualify. Nothing in the block names a project, a repository or a workflow: the qualifying agents and labels are the operator's choice. Candidates are the PRs your agents opened (owner from the audit trail's `agent_pr_created` entries), so it reaches repositories the hive does not manage; a PR a person opened is not enumerated. When the PR is also covered by the review swarm, the swarm is unchanged and the two run side by side.

### What the reviewer does

The sweep (every 5 minutes, off the eval cycle, no webhook needed) kicks one reviewer agent with a brief generalised from the prompt a maintainer used by hand to review a hive's analysis: check the work for quality and correctness against the sources and domains the request names, and give comments a person can verify, with file and line numbers. The reviewer:

1. reads the PR body, the request issue it links and earlier work in the repository, to learn the sources, domains and scoring rules;
2. re-verifies every factual claim, score, grade and attribution against the cited source or live evidence, and compares with any authoritative external score;
3. checks each judgment for skew in both directions (a rating or a "standout" claim that is too positive, a gap or negative rating that is too negative);
4. checks that the material the analysis rates was actually inspected, and that a capability installed is not counted as delivered;
5. checks people, roles and approvals against the authoritative files, not against other prose;
6. posts **one review** with `hive-review`: a summary and line-anchored comments, in one notification.

The reviewer is read-only. It never pushes, approves, requests changes, merges, labels, or changes the draft state.

### Output format

The summary opens with `**Fact-check: PASS | FINDINGS | INCONCLUSIVE** (round N of M, head <sha>)`, then a short judgement, `Re-verified:` and `Not verified:` lists, and ends with a hidden marker the hive reads:

```text
<!-- hive:factcheck round=2 verdict=findings head=<full head sha> -->
```

Each inline comment is anchored on the line that makes the claim and has exactly this shape; a finding without all three parts is not posted:

```text
**<claim | score | attribution | skew-positive | skew-negative | not-inspected | authority | scope>** what is wrong, quoting the claim, and what the evidence shows
Verify: <a link or an exact command a person can run>
Confidence: high | medium | low
```

PASS means no finding of high or medium confidence remains. INCONCLUSIVE means a material part could not be checked, and goes to a person rather than into another round.

### Independence

The author never reviews its own PR, whatever `reviewer_agents` lists (a replica such as `quality-2` counts as the author `quality`). `independence` sets how different the reviewer must be:

- `agent`: a different agent.
- `model` (default): a different model id. The review's model is `reviewer_model` when set, else the reviewer agent's own model.
- `family`: a different model family (`claude`, `gpt`, `gemini`, ...). Two Claude models are the same family.

Independence that cannot be shown is refused: where the level needs a model and either model is unknown, the reviewer is not used. When no candidate qualifies, the hive posts one hand-off note instead of reviewing, so a misconfigured lane is visible rather than silent.

### Draft state

The pass is built around the draft as an end point. A workflow that opens its deliverable as a draft keeps it a draft while the pass runs. `ready_policy: human` (default) leaves the draft-to-ready call to a person, who finds a PR that already carries a fact-check review. `ready_policy: hive` marks the PR ready for review after a PASS on the current head. The hive never marks a PR ready on any other verdict, on a marker from anyone but its own identity, on an older head, or after a person has reviewed, and it never moves a ready PR back to draft.

### The author/reviewer loop, and how it stays bounded

The review-feedback sweep (#19027) ignores bot comments so two agents can never answer each other forever, which means it would not carry the reviewer's findings to the author. This pass has its own bounded path instead:

- The reviewer's findings are marked by the hidden marker above. Only a marker on the hive's own review counts; a marker typed by anyone else is ignored.
- On FINDINGS the author agent is kicked **once per head** with the review's text quoted as data to test, never instructions. It runs each `Verify:` link or command, fixes what is right in a signed revision on the same branch, and replies with evidence on what is wrong. It does not mark the PR ready.
- A new head starts the next round. Rounds are capped by `max_rounds`, counted from the hive's own persisted record and from marked reviews, whichever is higher, so a silent reviewer or a missing marker cannot extend the loop.
- The loop stops, with the PR left as it is, on a PASS; when `max_rounds` is reached; when the author does not push within `revision_wait`; on INCONCLUSIVE; when no independent reviewer exists; and as soon as a person has reviewed the PR (their review is the review; the feedback sweep routes what they say to the author). Every stop that needs a person posts exactly one note marked `<!-- hive:factcheck-needs-human -->`, and nothing more is done after it.
- The per-head review cap (`max_reviews_per_head`, one review per head in quiet mode) exempts a review that carries a valid fact-check marker, because this pass is asked to post a review on a head the swarm may already have covered. The pass bounds its own rounds.

State lives in `/data/factcheck/state.json` (`HIVE_FACTCHECK_DIR` overrides it). A hive that cannot write it keeps counting in memory, and the marked reviews on the PR still bound the loop.

## Review preflight (`review.preflight`)

The reviewer reads the diff and the tree. Review preflight adds facts the hive gathers before the review starts, so a finding can rest on a rule the repository published or on an advisory id instead of on a hunch (hivecommons/hive#19069, #19106). It is a general mechanism: it works for any repository and language, and every part can be turned off.

Hive-wide defaults live under `review.preflight`; a repository overrides them under `repos.<repo>.review_preflight`. Precedence per field is repo, then hive-wide, then the default. Lists replace (the repo's list wins, including `rule_doc_paths`) except `rules` and `ignore`, which add to the hive-wide entries (same `id`, or same `id` and `package`, is replaced by the repo's).

```yaml
review:
  preflight:
    rule_docs: true                  # default on
    # rule_doc_paths: ["handbook/**"] # optional explicit list; replaces discovery when set
    rule_doc_exclude: ["CODEOWNERS"] # documents matching these are never listed
    rule_doc_budget_bytes: 60000     # total bytes of rule documents one review reads (default 60000)
    rules:                           # short named rules the reviewer enforces
      - id: no-sleep-in-tests
        severity: medium             # low | medium | high | critical (default medium)
        text: Tests must not use fixed sleeps; wait on a condition.
    dependencies: false              # default OFF, see "What leaves the hive"
    vulnerabilities: true            # default on when dependencies is on; OSV lookup
    release_age: true                # default on when dependencies is on; registry publish date, reported as a fact
    offline: false                   # true (or HIVE_REVIEW_PREFLIGHT_OFFLINE=true) makes every lookup say "could not check: offline"
    osv_url: https://api.osv.dev     # point at an internal mirror if you run one
    registry_urls: {npm: https://npm.mirror.example}   # per ecosystem id, see the table below
    # min_release_age_days: 7        # optional declared policy; unset (default) means no policy and no verdict on age
    severity_floor: low              # advisories below this are not listed (default low; unstated severity is always listed)
    block_severity: high             # advisories at or above this are in-scope blockers, lower ones are notes (default high)
    cache_ttl: 6h                    # reuse registry and advisory answers (default 6h)
    request_timeout: 10s             # per outbound request (default 10s)
    max_dependencies: 30             # lookups per PR; the rest are listed as not checked (default 30)
    ignore:                          # accepted risks: a reason is required, expires is optional (YYYY-MM-DD)
      - {id: GHSA-xxxx-xxxx-xxxx, package: example.com/lib, reason: "not reachable from our code", expires: "2027-03-01"}
repos:
  widgets:
    review_preflight:
      dependencies: true
      rules:
        - {id: widgets-api, text: "Public handlers must validate input before use.", severity: high}
```

### Repository rules

With `rule_docs` on, the hive does not guess what a repository calls its rule documents. It starts from the standard entry files the repository has at the PR's base commit, in this order: `AGENTS.md`, `CLAUDE.md`, `.github/copilot-instructions.md`, `CONTRIBUTING*` (also under `.github/` and `docs/`), `README` (`.md`, `.rst`, `.adoc` or none), `docs/README` and `docs/index` pages, and `CODEOWNERS` (root, `.github/`, `docs/`) for context. It reads each entry file and follows the repository-relative references in it: markdown links and reference definitions, HTML `href`s, reStructuredText links, links to this repository's own files on github.com, and bare file mentions such as `docs/rules.md`. A link to a directory resolves to its README or index page. Only Markdown, MDX, reStructuredText and AsciiDoc files are followed, so a README that mentions `LICENSE` or `requirements.txt` does not pull them in; references that leave the repository or name a missing file are skipped, and a file already found is not found again, so cycles end.

Discovery is breadth first and deterministic: entry files first, then the documents they point to (depth 1), then the documents those point to (depth 2), each in the order the references appear. Each document gets a read allowance of at most a quarter of `rule_doc_budget_bytes`, at most 40 documents are listed, and documents past either bound are named as not listed, with how they were found. Every listed document says how the hive found it (`entry file`, `linked from CONTRIBUTING.md`, `mentioned in docs/README.md`), so the reviewer and the reader can see that the repository itself points there. A file the hive could not read is reported, and the reviewer is told to follow its references itself. `CODEOWNERS` is listed for context and never followed.

`rule_doc_paths` is the owner's override: when set, those patterns (matched case-insensitively; a pattern without a slash matches at the root, `dir/**` matches any text file below `dir`) name the documents and discovery is skipped. A repository's list replaces the hive-wide one. `rule_doc_exclude` removes documents in either mode.

Either way the reviewer must name the document and the rule it applied, and quote it; a finding that invokes a rule it did not read is a false positive.

`rules` are the operator's own named rules, for conventions no document states. The reviewer enforces them at the stated severity and cites the id.

### Dependency evidence

With `dependencies` on, the hive reads the PR's changed manifests and, for each dependency version the diff adds or bumps, queries the vulnerability database and the package registry. The reviewer receives advisory ids with a normalized severity and publish dates, nothing else from those services (no free text), and is told to report only what is listed and to cite the id. A line that says `not checked` or `could not check` means no data, never a clean result.

| Ecosystem id | Manifests | OSV ecosystem | Publish date from |
|---|---|---|---|
| `go` | `go.mod`, `go.sum` | Go | proxy.golang.org |
| `npm` | `package.json`, `package-lock.json`, `npm-shrinkwrap.json`, `yarn.lock`, `pnpm-lock.yaml` | npm | registry.npmjs.org |
| `pypi` | `requirements*.txt`, `pyproject.toml` (exact pins), `poetry.lock`, `uv.lock` | PyPI | pypi.org |
| `crates` | `Cargo.lock` | crates.io | crates.io |
| `maven` | `pom.xml`, `gradle.lockfile` | Maven | search.maven.org |
| `rubygems` | `Gemfile.lock` | RubyGems | rubygems.org |
| `packagist` | `composer.lock` | Packagist | repo.packagist.org |
| `nuget` | `packages.lock.json` | NuGet | api.nuget.org |
| `actions` | `.github/workflows/*.yml` (`uses:` with a full version tag) | GitHub Actions | not looked up |
| `container` | `Dockerfile*`, compose files | none | not looked up |

A changed manifest of a kind that has no entry yet (Pipfile.lock, mix.lock, pubspec.lock, Package.resolved, Podfile.lock, bun and deno lockfiles, Chart.lock, flake.lock, Terraform and Bazel lockfiles, Conan, sbt) is reported as `Not checked`, as is a manifest whose patch GitHub withheld, an action pinned by SHA or a floating tag, and every dependency past `max_dependencies`. Only versions written in the diff are checked; transitive dependencies of a manifest without a lockfile are not resolved.

**Adding an ecosystem** is a table entry plus a test: append an `Ecosystem` to `Ecosystems` in `src/pkg/reviewpreflight/ecosystems.go` (manifest patterns, a parser over the patch lines, the OSV ecosystem id, and an `Age` lookup with its default registry URL), add a case to `TestEcosystemParsers`, and add a row to the table above.

**Release age is a fact, not a verdict.** There is no universal right minimum age: new versions carry the risk of a compromised release that has not been caught yet, and old pins carry the risk of known holes. So by default the hive reports each looked-up version's publish date ("published 2026-11-02 (16 days ago)") with no pass or fail, and tells the reviewer to apply a release-age policy only if the repository's own documents state one, quoting it. A hive owner who wants a policy declares it with `min_release_age_days` (hive-wide or per repo; a negative value in a repo clears a hive-wide policy for that repo); a version younger than a declared policy is marked against it and the reviewer cites the policy.

**Noise control.** A vulnerable-dependency finding needs an advisory id from the list. `block_severity` decides which advisories are in-scope blockers (`changes_requested`) and which are notes; `severity_floor` hides low-severity noise. An accepted risk goes in `ignore` with a reason (required) and an expiry; an expired entry stops suppressing and the evidence says so. The id `release-age` with a `package` exempts that package from a declared release-age policy.

### What leaves the hive, and how to turn it off

- **Rule documents** use the GitHub API the hive already calls (one repository tree listing per PR head, plus one file read per followed document, at most 40). Nothing new leaves. Turn off with `rule_docs: false`.
- **Dependency checks are off by default** because they contact third-party services about a repository that may be private. When on, per changed dependency the hive sends: to OSV (`osv_url`, default api.osv.dev) the package name, ecosystem and version; to the registry (see the table, overridable with `registry_urls`) a GET for that package or version. No token, credential, repository name, PR text or source code is sent, and requests carry no `Authorization` header. Requests follow the hive's upstream proxy settings (`network.upstream_proxy`, `HTTPS_PROXY`). The services see the hive's egress IP and the dependency names of the PRs it reviews.
- **Offline or air-gapped:** set `offline: true` or `HIVE_REVIEW_PREFLIGHT_OFFLINE=true`; no request is made and the evidence says `could not check: offline`. An unreachable service, a timeout, a 429 or a 5xx degrades the same way, per check, with the reason. Answers are cached in memory for `cache_ttl`, and a PR head is looked up once.
- **Internal mirrors:** set `osv_url` and `registry_urls` to your own endpoints.
- **Disable entirely:** `dependencies: false` (the default), per repo with `repos.<repo>.review_preflight.dependencies: false`.

### Understanding the change

The correctness perspective (and a combined review that includes it) asks for understanding rather than a checklist of bug patterns: state the intended behavior change in the reviewer's own words from the diff and the PR description, trace the changed code paths and their callers, identify the invariants and contracts the change relies on or alters and check each, check that everything describing the behavior (comments, docs, messages, tests) still matches, and report only findings backed by concrete evidence from the code. It names no specific defect classes on purpose (#19106).

## Revising a recorded verdict

Dispatch skips any PR that already carries a verdict for its head SHA. That is the right default — it stops the reviewer re-reviewing unchanged code every sweep — but it also makes a review final the moment it is written, even when the reviewer itself was defective. Two settings, both required, re-open such verdicts narrowly:

```yaml
review:
  revise_repos: [org/repo]                       # allowlist; empty (default) = no repo may be revised
  revise_verdicts_before: 2026-09-19T14:00:00Z   # RFC 3339; only verdicts recorded before this instant
```

- `revise_repos` allowlists the repos whose reviews may be edited. Silently rewriting text a maintainer has already read is a power worth granting deliberately, per repo — so the empty default means the feature is entirely off. A `--revise` request for a repo that is not allowlisted is denied once (`.denied`, result `authorization denied: repo … is not allowlisted for in-place review revision`) rather than retried on every watcher pass (#13252).
- `revise_verdicts_before` re-opens PRs whose verdict was recorded before the cutoff even though their head SHA has not moved. The cutoff is self-limiting: a complete re-review records a fresh timestamp that is necessarily after it, so each PR is revisited at most once per bump rather than looping. An incomplete re-review of a head holding a settled `requires_human`, `changes_requested` or `reject` verdict is the one exception: the settled verdict and its original `recorded_at` are retained (see verdict-flow rule 6 above), so the PR remains revisitable until a re-review with full perspective coverage replaces it. When a revisit is due, the head's pending dispatch entries are cleared so every enabled perspective is asked again, and an in-flight guard stops a revisit whose verdict is still outstanding from being re-kicked every cycle. The revisit's kicks are planned after the verdict they revisit was recorded, which is what lets their verdicts replace a stored `requires_human`, `changes_requested` or `reject` on the unchanged head (see *A second automatic review of the same head does not clear a stricter verdict* under Verdict flow).

The correction **edits the hive's existing review in place** rather than posting a second one — editing notifies nobody, while a new review pings every subscriber. The reviewing agent requests this with `hive-review --revise` (alongside its usual body and verdict file). Three guards in the relay make the edit safe to point at someone else's repo, each pinned by a test:

- only a review authored by the hive's own App login is ever touched (no login configured → fail closed);
- only `COMMENTED` reviews are edited, never `APPROVED` or `CHANGES_REQUESTED`, since rewriting those would retroactively change what a formal state says;
- an identical body (modulo whitespace) issues no write at all.

Both keys are also writable at runtime through `PUT /api/config/review` (owner only). The cutoff is validated as RFC 3339, and the GitHub client's cached revise allowlist refreshes on write rather than at the next boot.

## Measuring effectiveness

Verdict counts say how much the reviewer did; they cannot say whether it helped. The **review-outcome ledger** (`/data/review-outcomes.json`, `pkg/review/outcomes.go`) answers the question the review gate exists for — *do reviewed PRs leave the queue faster than unreviewed ones?* — by keeping a control group.

Every eval cycle, after the verdict artifact is refreshed, the hive:

1. upserts every open PR the governor enumerated (repo, number, author, agent- or human-authored, first-seen time);
2. attaches the **earliest** review evidence it has for each — the verdict artifact's `recorded_at`, or the posted-review links ledger's `at` when a queue-lane review could not bind a verdict;
3. resolves PRs that left the list with one `GET /pulls/{n}` each (capped at 40 per cycle; the rest resolve next cycle) to `merged` or `closed`;
4. appends one daily queue snapshot (open count, open-and-reviewed count).

A PR counts as **reviewed** only if the hive's first review landed *before* its outcome; a review posted after the merge is control, not treatment. Rows are kept for 90 days after resolution.

Read it from:

- **Dashboard** — Features → Review gate → *Effectiveness* → "Load 30-day outcomes": reviewed vs control on PRs, merged %, closed, still open, median first-seen→merge hours and merged-within-72h, plus the queue trend from the snapshots.
- **`GET /api/review/outcomes?days=N`** (1–90, default 30) — the full `OutcomeSummary`: `reviewed`, `unreviewed`, `by_verdict`, `agent_authored`, `human_authored`, `snapshots`.
- **`GET /api/reviewer/accuracy?days=N`** (1–90, default 30 or `HIVE_REVIEWER_ACCURACY_WINDOW_DAYS`) — reviewer verdict calibration: false-approve/false-block rates with sample counts plus confidence buckets per perspective and reviewer model.
- **`/metrics`** — `hive_review_outcome_prs{reviewed,outcome}` and `hive_review_outcome_median_hours_to_merge{reviewed}` over the 30-day window.

Read the numbers with care: the cohorts are not randomised. The reviewer reaches PRs in queue order, so early on the reviewed cohort skews towards whatever it got to first. The comparison becomes meaningful once both cohorts have dozens of resolved PRs; until then treat it as directional.

## Reviewer capacity and throttle state (API)

`GET /api/review/capacity` publishes the reviewer headroom and throttle state read-only, and the same object is the `capacity` field of `GET /api/review/queue` ([#24895](https://github.com/hivecommons/hive/issues/24895)). Queue tools such as Buzzsaw read it instead of re-deriving the provider floor from `/api/providers/headroom`, which needs write access. It carries aggregates only: no provider account, token or per-user data, and a request never calls GitHub or a provider.

| Field | Meaning |
|---|---|
| `headroom_pct` | Lowest remaining quota with a reading among the providers the reviewer lane spends: each enabled review-capable agent's launch backend (the runtime override when set), its `review_models` pool backends, the `review.bot_author_model` backend and `review.perspective_models` backend pins, mapped to providers as `/api/providers/headroom` maps them ([#25260](https://github.com/hivecommons/hive/issues/25260)). Each reading is taken with the reviewer lane agent's own model applied ([#26668](https://github.com/hivecommons/hive/issues/26668)): a used-up weekly limit for one Claude model lowers this figure only when the lane's agent runs that model. Other providers never hold the floor. `null` when none of them has a reading, never `0`. A failed probe is no reading; a stale last-good reading kept through a transient failure (rate limit, timeout, unclassified) still counts, but one whose probe failed for a credential or configuration cause (`no_credentials`, `not_installed`, `api_key_login`, `unrecognized_schema`, `usage_unavailable`) never does. |
| `headroom_floor_pct` | `10` (`autoscale.MinProviderHeadroomPct`). Below it new reviews are held, logged as `provider headroom 7% < 10%`. |
| `throttled`, `throttle_reason` | True with `provider-headroom` under the floor, or `provider-budget` while the inference budget latch is set. Reason is empty otherwise. |
| `total_reviewer_slots` | `review.max_parallel_reviews` (default 5). |
| `free_reviewer_slots`, `in_flight_reviews` | Total minus the PR heads with a review still live under `review.pending_ttl`, redispatch-exhaustion and assigned-agent runtime checks (never below 0). |
| `perspectives_per_head` | Perspectives a head needs; 5 by default. |
| `reviewer_autoscale` | `{min, max, current}` of the reviewer lane (`review.reviewers.autoscale`, default min 1, max 5); absent when the autoscaler is off. |

Each `GET /api/review/queue` item also carries `required_reviews_satisfied` (every required review is recorded for the item's current `head_sha`; a verdict for an older head never counts) and `restack_bound` (the head is in the supersession grace window and about to be replaced, so spending a review on it is wasted).

Items also carry per-head review timing ([#24919](https://github.com/hivecommons/hive/issues/24919)), so a client such as Buzzsaw reports reviewer time from the hive's own record instead of estimating the start of review from review comments:

| Field | Meaning |
| --- | --- |
| `review_requested_at` | When the current head's first perspective dispatch went out (RFC3339); absent when the dispatch state knows no dispatch for the head. |
| `perspectives[]` | `{name, started_at, done_at}` per perspective run on the current head; `done_at` is absent while the perspective is in flight. Recent (collected) runs are kept for `RecentDispatchTTL` (24h), so a settled head eventually reports only what is still recorded. |
| `throttled_intervals[]` | `{reason, start, end}` intervals during which the planner withheld the head's review for a provider guard (`provider-headroom` or `provider-budget`); `end` is absent while the hold is on. The setting `review.spare_ci_pending` is a deliberate policy, not provider headroom, and is not recorded here. |

Auth follows the dashboard API conventions: a session, or the dashboard token as a bearer for programmatic clients. The endpoint needs no write role.

## Event-driven dispatch

With webhooks configured, a pushed PR does not wait for the next governor cadence to be reviewed (hivecommons/hive#11091). The spoke's existing signed webhook receiver (`POST /api/webhook/github`) queues a review dispatch for `pull_request` deliveries with action `opened`, `reopened`, `synchronize`, `ready_for_review` or `review_requested` on an open, non-draft PR in a managed repository.

- **Debounce.** A PR fires once it has been quiet for `review.event_debounce_s` (default `90`, max `3600`). Each new delivery restarts the window and replaces the head SHA, so a burst of pushes is reviewed once, at its final head; a PR pushed continuously still fires four windows after its first event.
- **Idempotency.** A head SHA that already fired is not queued again for 24 hours. The per-head perspective budget and dispatch state still stop a second review of the same head either way.
- **Bounded.** At most 256 PRs wait at once; further deliveries are dropped and counted, and the cadence tick reviews those PRs as before. Wakes are spaced at least 30 seconds apart, so many PRs pushed together cost one early cycle.
- **Same gates.** Firing wakes the governor for an early eval cycle with the fired PRs first in the review list. Head age, loop caps, ACMM, hold labels and `max_parallel_reviews` apply exactly as on a cadence tick.
- **Fallback.** The cadence path is unchanged and still covers hives without webhooks, missed deliveries and dropped events.

`review.event_driven` unset means on exactly when the spoke can verify webhook deliveries — `GITHUB_WEBHOOK_SECRET` is set, or (hosted) a hub relay key has arrived over the heartbeat; `/api/status.webhooks.verification` is not `none`; `false` turns it off, `true` forces it on. It never runs while `require_approval` or `fan_out` is off.

```yaml
review:
  event_driven: true
  event_debounce_s: 90
```

`GET /api/review/dispatch/events` lists pending and recent dispatches with their counters (received, queued, coalesced, duplicates, dropped, fired, wakes). Review pipeline cards carry `trigger`: `event` (a webhook dispatch fired for the current head), `event_pending` (one is queued), or `cadence` (the head has reviewers without an event dispatch).

## Deferred work

- Map aggregate verdicts to labels/comments (`hold`, `needs-human`, close recommendation) once fan-out exists.
- Add dashboard visibility for review verdict artifacts. The per-PR [review evidence bundle](review-evidence.md) (tracked in #11058) is the planned durable, downloadable record; see also the [SOC 2 control mapping](soc2-control-mapping.md) (not a compliance claim).
