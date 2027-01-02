# Dashboard sections explained — Hive activity monitor, FAQ and runs

Part of [Dashboard sections explained](../dashboard-sections.md); see that page for how each entry is organised and for the words used on it.

## Hive activity monitor

A progress strip per open issue and pull request showing which step of the pipeline it is on and who must act next.

<details>
<summary>v6 activity-monitor controls and implementation details</summary>

Fed by `GET /api/stage-tracker`.
Every issue and pull request follows the same pipeline, named once in the column header above the list: `Open → Actionable (010) → Claimed (020) → PR in progress (030/040) → CI / Review (050) → Merge gate (060/080/095/100) → ✓ merged`.
The native stage label remains visible in the payload, but an issue the admission ladder withholds from workers is drawn in `Open · <reason>` rather than `Actionable` unless a more specific state already shows a live claim or covering pull request.
Each entry is a title line over a thin chevron strip.
Only the current step is coloured: it is filled amber and carries the step name in words;
once the PR is merged the final ✓ chevron is the lit one, in green.
Motion is reserved for what is running or needs a hand — the lit chevron falls into one of three buckets (`stageTrackerMotion()` in `index.html`): **static** (steady): Open, Open · hold (any hold label wins over every other signal), Actionable (010), Claimed (020), PR in progress / Covered by PR (030/040) by a human author, Merged, and any unrecognised stage;
**active** (gentle pulse): the hive is acting — 030/040 by a hive or clanker author, 050 review pending, 060 reviewed, 070 fixing, 074 adopted by hive, 080 merge gate, 095 pre-merge soak, 100 merge queue;
**needs-human** (slower amber→red breathe): a person must move — 015 triage needed, 045/085 needs decision, 071 needs author, 072 returned to contributor, 090 ready for a human merge, or a `stalled` / `blocked` / `needs-human` / `needs-decision` / `needs-triage` modifier on any stage.
Under `prefers-reduced-motion` nothing animates;
a needs-human step keeps a steady red tint so it still stands out.
Every other step is a low-contrast shape with a small grey glyph (circle, bolt, lock, branch, eye, shield, check) — passed steps a subtle neutral fill, steps ahead a faint outline.
Side stages are not extra steps: `070 Fixing` (the author's move;
the `needs-rebase` chip next to it says what is being fixed — the stage labeller always parks a needs-rebase PR at 070/071/072, never at CI / Review), `071 Needs author` (human-authored), `072 Returned to contributor` (clanker-authored) and `074 Adopted by hive` light *CI / Review* with their own name (an adopted PR stays on 074 through the hive's pushes going pending, green or red again, and moves on only when *Merge gate* takes it);
`085 Needs human decision` (PR-only) and `090 Ready for human merge` light *Merge gate* with their own name (the 085 tooltip says what must be decided);
an issue parked on a person wears `045 Needs human decision` and lights *Actionable* (the issue side) with that name — a pre-045 issue still wearing 085 is drawn the same way until the reconciler re-stages it;
an actionable issue no maintainer has looked at yet wears `015 Triage needed` (an untrusted or unknown author's issue carrying `needs-triage`, or one held in the reporter-trust gate's `reporter_triage` bucket;
an issue filed by one of the hive's own accounts or by an author the reporter-trust predicate trusts stays 010 with the label on, since a triage bot such as Prow labels every new issue, and its row shows no triage chip and no Accept triage question) and lights *Actionable* as "Triage needed" (a human's move) — so the Actionable column reads "Actionable", "Triage needed" or "Needs human decision", and the Open column is untouched.
An issue carrying a hold-class label (`hold`, `do-not-merge*`, `hive-pause/<id>`) is never parked: it sits at *Open* as "Open · hold" even beside `needs-human`, and the reconciler removes any 045 the hold caught it with ([#13012](https://github.com/hivecommons/hive/issues/13012)).
The lit chevron ends with an ink-coloured icon of whose move it is — person (human), robot (clanker) or hexagon (hive): the claim holder on Claimed, the PR author on PR in progress and Returned to contributor, hive on CI / Review, Adopted by hive and Ready for auto merge, a human on Needs human decision and Ready for human merge.
That icon is about the current step only.
The one **👤 Needs human** pill marks a row Hive cannot finish on its own (there is no separate *needs a person* chip): the your-turn decision (the one behind the Overview's *Your turn* tile and the Hive Advice card) says a person must act, now or at a gate further on such as an approving review branch protection requires or a hand merge, so the pill can show while the lit step is still Hive's move.
Its hover text gives the decision's verb and reason, and an issue riding one covering PR takes the PR's answer.
A row at `090 Ready for human merge` always says *why* a person and not the hive merges it (#14658): the lit word ends `· fenced files`, `· tests removed`, `· manual-merge policy`, `· branch protection`, `· merge method`, `· auto-merge off`, `· untrusted author`, `· unauthorized`, `· reviewer deferred` or `· policy` (payload `human_merge_reason`, a `prstage.HumanMergeReason*` code derived from the stage record's lane reason — no second store), the chevron tooltip leads with the one-sentence `human_merge_reason_text` ("It changes CI workflow / action files, the workflow boundary guard's rule files, or pinned workflow golden files, which hive never merges on its own …;
click Merge on GitHub"), the manual-merge word reads `Awaiting human merge · fenced files · approved by @login`, the search / needs-attention headline carries the same tail, and a PR nested under its issue mirrors `human_approver`, `manual_merge`, `human_merge_reason` and `human_merge_reason_text` onto its `linked_prs` entry so the sub-row says the same.
`040 Covered by PR` shares the *PR in progress* column with 030;
`060 Reviewed`, `080 Awaiting merge admission` and `100 Merge queue` all light *Merge gate* as "Ready for auto merge" (the chevron tooltip says "not yet admitted — <reason>" for 060/080 and "admitted, merging" for 100);
`095 Pre-merge soak` lights the same column as "Soaking" (hive's move;
tooltip "admitted, soaking — Xm left", headline "Pre-merge soak — Xm left" counted down in the page from the payload's `soak.until` / `merge_gate.soak_until` and re-derived on the 15 s cue tick while the poll answers 304, aged from the lane's last sweep), so an admitted PR inside its soak window is no longer drawn as merging;
the lane's soak clock is kept on the record also when a person's approval answered the review, whose stage reason (`reviewer-verdict:requires_human:human-approved@login`) then stands in place of `contributor-lane:soaking` ([#28611](https://github.com/hivecommons/hive/issues/28611));
the chevron's own tooltip names the exact stage.
Covering pull requests nest under their issue.
An issue with no PR yet draws the whole strip like any other row, lit at Open, Actionable or Claimed with the steps ahead faint.
Once exactly one PR covers it, issue and PR are a single entry: the issue's `#N title` on the left, `↳ [author icon] #PR title` under the *PR in progress* header on the same title line (the ↳ marks a PR drawn on its issue's row;
the PR link's tooltip says so — "linked PR, shown on its issue's row" — and, when two open issues list the same PR, every row but the lowest-numbered issue adds "also under #N"), and one continuous strip — Open, Actionable and Claimed passed, the PR's stage lighting the chevron from PR in progress through CI / Review, Merge gate and ✓;
the chip, tooltip and `since` are the PR's.
With two or more covering PRs the issue's own strip stops at Claimed — all passed, nothing on the issue line lit.
Directly beneath, tighter than the gap between entries, sits one indented sub-row per open covering PR, furthest along first: `[author icon] #N title` at the *PR in progress* column, then that PR's own strip from there on — `PR in progress → CI / Review → Merge gate → ✓` — with its own lit chevron, chip, tooltip and `since`.
So an issue with two PRs, one at 030, shows "PR in progress" lit on that sub-row, not on the issue.
A PR linked to an open issue in the list has no top-level row of its own;
a PR with no linked issue keeps a full-width row and shows the first steps as passed.
A PR whose only linked issue is already closed — a superseded PR whose body still says `Fixes #N` after an earlier PR fixed it — keeps its own row with the closed issue in the issue slot: `#N title` as a link, muted and struck through, followed by a small `closed` chip, so the pairing reads at a glance;
when the title cannot be resolved the slot says `#N (closed issue)` rather than a bare number (the title comes from the snapshot, or from one cached issue read the cycle makes once per issue — see [Linked issues](../dashboard.md#pr-review-and-link-signals)).
The *Pull requests* filter flattens the list — every PR as a top-level row;
*Issues* and *All* show the nested view.
Each row is named once on the left;
a covering PR appears under the *PR in progress* header as `[author icon] #N title`.
A pull request with no linked issue is named once: `[PR icon] [author icon] #N title` on the left over one continuous strip (first steps passed, its own step lit) and nothing in the *PR in progress* column, which is reserved for covering PRs — so a title never appears twice in a row.
Pull requests are never issues here: when a number arrives through both the issues feed and the pulls feed the PR record wins and the issue copy is dropped on the server (pairing is keyed by repository, kind and number), and the *Issues* filter never lists a PR.
The author icon is the one coloured legend: hive hexagon in blue, clanker robot in purple, human silhouette in teal (the `author/*` kind, inferred from the snapshot when the label is absent;
the login is in the `#N` link's tooltip).
The right-hand `since` column, in line with the chevron strip, is how long the item has been on its step (red when `stalled`).
A plain *Open* step — no stage label yet and not on hold — also carries that age in its own words, "Open · since 3d" ("since 14h" under two days), taken from the same `stage_since` instant the column draws (falling back to the time the item was opened, which the chevron tooltip then marks "(opened)");
past `STAGE_TRACKER_OPEN_STALE_DAYS` (2) the chevron takes a subtle red tint.
*Open · hold* never shows the age.
An Open item carrying the `blocked` label is drawn the same way as a hold — "Open · blocked" with a ⛔ glyph in the hold's yellow — but keeps the age ("Open · blocked · since 7h";
a stale blocked item is exactly what should stand out, [#14194](https://github.com/hivecommons/hive/issues/14194)) and its chevron tooltip says why: "blocked on owner/repo#N" when the payload names the blocker (`blocked_on`), else "carries the blocked label";
when an item is both held and blocked, hold wins — it is a human instruction.
A draft PR — the forge's draft bit, or prow's `do-not-merge/work-in-progress` label — reads "Draft · since 18h" in the Open cell with a ✎ glyph in the muted draft tint, never turns stale (the hive's review and merge lanes skip drafts, so the wait is the author's, not a stuck pipeline — except the hive's own stale draft, which either workflow can offer to a worker to finish or close once `hub.pr_wait_own_draft_idle` runs out, with `contribute.hive_authored_rework` enabled in detailed mode, hivecommons/hive#27329), and wears a muted `draft` chip whose tooltip says the lanes skip it until the author marks it ready;
a hold or blocked label still wins the cell, with `draft` folded into the chip's `+N` ([#14572](https://github.com/hivecommons/hive/issues/14572)).
At most one muted chip sits at the right end of the title line, directly over the strip's ✓ cap (on the last line when the title wraps;
a hairline above each entry and a hover tint over the whole entry keep chip and `since` unambiguously with their own row — [#14640](https://github.com/hivecommons/hive/issues/14640)): the most important health modifier (`stalled`, `regressed`, `hold`, `needs-triage` — shown as "triage needed" (amber) on an issue still carrying the `needs-triage` label before the claim (010, 017, 045;
at 015 the lit chevron already says so);
a `needs-triage` left on a claimed or later issue (020+) is stale, never shown as a chip or stage text, and reported instead as `stale_labels` in the payload with a muted *Stale label* line in the hover tooltip until the stage sweep removes it (hivecommons/hive#14586) —, `needs-rebase`, `blocked`, `draft`) with a `+N` for the rest.
Everything else — the reason sentence, who must act, nudges sent, the repository, all flags and the last stage hops — is in the hover tooltip on the item's `#N` link (on a nested sub-row, on its `#N` PR link).
Hover text in a row lives only on the `#N` link, the covering-PR link, the title and the lit chevron (its stage, and whose move it is);
passed and upcoming chevrons, the kind and author icons, chips and the `since` column have none.
Title lines wrap rather than push the strip out of alignment: the issue title stays before the *PR in progress* column (a clear gap always separates it from the PR entry, which starts at the column edge) and the PR title before the chip;
hovering a title shows the full text.
Rows are sorted furthest-along first by default — a covered issue ranks by its furthest-along PR — then, within a column, attention-first: rows a person must act on now (any shown pill — `stalled`, `unauthorized`, `needs rebase`, `needs human`, … — or a human-gated stage: 045, 071, 072, 085, 090) come first, plain rows next, and rows nobody should act on — `hold` (incl.
`do-not-merge/*`), `draft`, and a PR standing in for a closed issue — sink to the bottom of the column;
within a tier the longest on the step comes first, then repo and number.
Pills the server holds back until the merge gate (`deferred_modifiers`) never promote a row.
The same tiering orders the PR sub-rows under an issue, and the server pre-sorts `GET /api/stage-tracker` the same way (stage, tier, wait, repo, number) so chat `/prs` and the hub read the same order.
*Sort* also offers longest waiting (tier first, then wait), newest, number (no tiering) and **Hive end to end first** (rows Hive can finish on its own, then rows waiting on someone else such as a PR returned to its author, a person's draft, a hold, another bot's PR at 070 (the bot's next run replaces it) or a PR held at 050 / 060 by a red base branch or a shared-CI incident, then rows that need a person, each group furthest-along first);
the arrow beside it flips the column / age / repo / number keys but never the tier — attention stays on top in both directions, as its tooltip says ("Attention-first within each column;
arrow flips age order") — and reverses **Hive end to end first** whole, so reversed that sort puts the rows that need a person first.
Every open issue and pull request of the watched repositories is listed — actionable, held, claimed, in progress, covered by a PR, filtered by a `needs-*` label, reporter-triage, draft and exempt-labelled alike;
an item without a stage label or journal entry sits at *Open*, and one in a scanner bucket with no label yet is placed from the bucket (claimed → 020, in progress → 030, covered → 040).
Filters work on the cached payload in the browser and persist across reloads (the page number only with your place, [#27352](https://github.com/hivecommons/hive/issues/27352)): kind chips, *Repo*, a search box (`#number` / number / title substring, also matching a covering PR), *Since* (any;
opened over 1 hour / 1 day / 1 week — the item's own age from when it was opened, the default basis, so the window does not move when a stage-label rewrite changes `stage_since`;
in stage over 1 hour / 1 day — time in the current stage;
or past the stage's configured dwell — stalled items always qualify;
an item with no readable timestamp for the chosen basis is excluded), *Author* kind, *Needs attention* (anything with a drawn health modifier or on 071 / 072 / 085 / 090 — merge-gate pills held back before the gate do not count), and label chips built from every label present, each with its count: a **Your turn** facet first (attention-coloured;
it keeps the rows the server flagged `waiting_on_you` — the same set the topbar pill, the sidebar badge and the Overview tile count), then every `stage/NNN-*` label in numerical order, then all other labels alphabetically (case-insensitive).
When the row would overflow, the **+N more** button opens an in-app *All labels* dialog listing every label with counts, grouped by shared prefix, a type-to-filter box, the same toggles the chips use and a *Clear* button;
a label selected there is promoted into the visible row.
Chips of one family OR, families AND;
*Your turn* ANDs with the label chips.
*Clear filters* shows while anything is narrowed.
The list is paged — 25 / 50 / 100 rows, default 50 — with Prev / Next and "showing X–Y of N (M filtered out)" above and below;
the header count "N rows · M need attention" is for the filtered set, the **sidebar badge is the row count of the default view while Since reads *any*** (owner: the tracker counts rows, not items — a covering PR drawn on its issue's row is not a row of its own, and an issue with several PRs already has several;
a Since window is the one filter that moves the badge — it then reads the filtered rows the list draws), and both come from the same `stageTrackerCountsText()` call so they cannot disagree.
When rows sit below the payload's open issues + PRs, the "showing" line's tooltip and the badge's footnote say why — "2 PRs shown on their issue's row" — rather than printing a second total.the chevron's own tooltip names the exact stage.
Covering pull requests nest under their issue.
An issue with no PR yet draws the whole strip like any other row, lit at Open, Actionable or Claimed with the steps ahead faint.
Once exactly one PR covers it, issue and PR are a single entry: the issue's `#N title` on the left, `[author icon] #PR title` under the *PR in progress* header on the same title line, and one continuous strip — Open, Actionable and Claimed passed, the PR's stage lighting the chevron from PR in progress through CI / Review, Merge gate and ✓;
the chip, tooltip and `since` are the PR's.
With two or more covering PRs the issue's own strip stops at Claimed — all passed, nothing on the issue line lit.
Directly beneath, tighter than the gap between entries, sits one indented sub-row per open covering PR, furthest along first: `[author icon] #N title` at the *PR in progress* column, then that PR's own strip from there on — `PR in progress → CI / Review → Merge gate → ✓` — with its own lit chevron, chip, tooltip and `since`.
So an issue with two PRs, one at 030, shows "PR in progress" lit on that sub-row, not on the issue.
A PR linked to an open issue in the list has no top-level row of its own;
a PR with no linked issue keeps a full-width row and shows the first steps as passed.
The *Pull requests* filter flattens the list — every PR as a top-level row;
*Issues* and *All* show the nested view.
Each row is named once on the left;
a covering PR appears under the *PR in progress* header as `[author icon] #N title`.
A pull request with no linked issue is named once: `[PR icon] [author icon] #N title` on the left over one continuous strip (first steps passed, its own step lit) and nothing in the *PR in progress* column, which is reserved for covering PRs — so a title never appears twice in a row.
Pull requests are never issues here: when a number arrives through both the issues feed and the pulls feed the PR record wins and the issue copy is dropped on the server (pairing is keyed by repository, kind and number), and the *Issues* filter never lists a PR.
The author icon is the one coloured legend: hive hexagon in blue, clanker robot in purple, human silhouette in teal (the `author/*` kind, inferred from the snapshot when the label is absent;
the login is in the `#N` link's tooltip).
The right-hand `since` column, in line with the chevron strip, is how long the item has been on its step (red when `stalled`).
A draft PR — the forge's draft bit, or prow's `do-not-merge/work-in-progress` label — reads "Draft · since 18h" in the Open cell with a ✎ glyph in the muted draft tint, never turns stale (the hive's review and merge lanes skip drafts, so the wait is the author's, not a stuck pipeline — except the hive's own stale draft, which either workflow can offer to a worker to finish or close once `hub.pr_wait_own_draft_idle` runs out, with `contribute.hive_authored_rework` enabled in detailed mode, hivecommons/hive#27329), and wears a muted `draft` chip whose tooltip says the lanes skip it until the author marks it ready;
a hold or blocked label still wins the cell, with `draft` folded into the chip's `+N` ([#14572](https://github.com/hivecommons/hive/issues/14572)).
At most one muted chip sits at the right end of the title line, directly over the strip's ✓ cap (on the last line when the title wraps;
a hairline above each entry and a hover tint over the whole entry keep chip and `since` unambiguously with their own row — [#14640](https://github.com/hivecommons/hive/issues/14640)): the most important health modifier (`stalled`, `regressed`, `hold`, `needs-rebase`, `blocked`, `draft`) with a `+N` for the rest.
A `regressed` chip is red only when the row is parked on a person (a human-gate modifier or stage 045 / 071 / 072 / 085 / 090);
on a hive-driven stage with nothing waiting on a human it draws as a muted dashed `stage ↓` pill, yields the lead slot to any other modifier, keeps the row out of **Needs attention**, and its tooltip ends "the hive is handling it — no action needed;
clears on the next forward step".
The marker is set by a genuine backward hop (a lapsed claim 020 → 010, a 030 ↔ 020 flicker and a 040 → 010 after a partially-addressing merge are not regressions) and clears on the first forward hop;
see "The regressed marker" in `labels-and-control-signals.md`.
Everything else — the reason sentence, who must act, nudges sent, the repository, all flags and the last stage hops — is in the hover tooltip on the item's `#N` link (on a nested sub-row, on its `#N` PR link).
Hover text in a row lives only on the `#N` link, the covering-PR link, the title and the lit chevron (its stage, and whose move it is);
passed and upcoming chevrons, the kind and author icons, chips and the `since` column have none.
Title lines wrap rather than push the strip out of alignment: the issue title stays before the *PR in progress* column (a clear gap always separates it from the PR entry, which starts at the column edge) and the PR title before the chip;
hovering a title shows the full text.
Rows are sorted furthest-along first by default — a covered issue ranks by its furthest-along PR — then, within a column, attention-first: rows a person must act on now (any shown pill — `stalled`, `unauthorized`, `needs rebase`, `needs human`, … — or a human-gated stage: 045, 071, 072, 085, 090) come first, plain rows next, and rows nobody should act on — `hold` (incl.
`do-not-merge/*`), `draft`, and a PR standing in for a closed issue — sink to the bottom of the column;
within a tier the longest on the step comes first, then repo and number.
Pills the server holds back until the merge gate (`deferred_modifiers`) never promote a row.
The same tiering orders the PR sub-rows under an issue, and the server pre-sorts `GET /api/stage-tracker` the same way (stage, tier, wait, repo, number) so chat `/prs` and the hub read the same order.
*Sort* also offers longest waiting (tier first, then wait), newest, number (no tiering) and **Hive end to end first** (rows Hive can finish on its own, then rows waiting on someone else such as a PR returned to its author, a person's draft, a hold, another bot's PR at 070 (the bot's next run replaces it) or a PR held at 050 / 060 by a red base branch or a shared-CI incident, then rows that need a person, each group furthest-along first);
the arrow beside it flips the column / age / repo / number keys but never the tier — attention stays on top in both directions, as its tooltip says ("Attention-first within each column;
arrow flips age order") — and reverses **Hive end to end first** whole, so reversed that sort puts the rows that need a person first.
Every open issue and pull request of the watched repositories is listed — actionable, held, claimed, in progress, covered by a PR, filtered by a `needs-*` label, reporter-triage, draft and exempt-labelled alike;
an item without a stage label or journal entry sits at *Open*, and one in a scanner bucket with no label yet is placed from the bucket (claimed → 020, in progress → 030, covered → 040).
Filters work on the cached payload in the browser and persist across reloads (the page number only with your place, [#27352](https://github.com/hivecommons/hive/issues/27352)): kind chips, *Repo*, a search box (`#number` / number / title substring, also matching a covering PR), *Since* (any;
opened over 1 hour / 1 day / 1 week — the item's own age from when it was opened, the default basis, so the window does not move when a stage-label rewrite changes `stage_since`;
in stage over 1 hour / 1 day — time in the current stage;
or past the stage's configured dwell — stalled items always qualify;
an item with no readable timestamp for the chosen basis is excluded), *Author* kind, *Needs attention* (anything with a drawn health modifier or on 071 / 072 / 085 / 090 — merge-gate pills held back before the gate do not count), and label chips built from every label present, each with its count: a **Your turn** facet first (attention-coloured;
it keeps the rows the server flagged `waiting_on_you` — the same set the topbar pill, the sidebar badge and the Overview tile count), then every `stage/NNN-*` label in numerical order, then all other labels alphabetically (case-insensitive).
When the row would overflow, the **+N more** button opens an in-app *All labels* dialog listing every label with counts, grouped by shared prefix, a type-to-filter box, the same toggles the chips use and a *Clear* button;
a label selected there is promoted into the visible row.
Chips of one family OR, families AND;
*Your turn* ANDs with the label chips.
*Clear filters* shows while anything is narrowed.
The list is paged — 25 / 50 / 100 rows, default 50 — with Prev / Next and "showing X–Y of N (M filtered out)" above and below;
the header reads "N items (I issues / P PRs) · M need attention" — N, I and P are the whole list, the same `openItems` set the Overview tile and its left-menu counter print, so N always equals the tile's **Total open issues + Total open PRs**;
a "· X match filters" note follows while a filter is on.
The sidebar counter beside **Hive activity monitor** is that same N — written in the same render pass as the header, so the two cannot drift apart;
under a Since window it reads the filtered rows the list draws rather than the whole list;
how many need attention is the warn-coloured header suffix and the counter's hover tooltip (counted over every item, filters or not).
When covering pull requests are nested under their issue the "showing X–Y of R" line counts rows and adds "(P nested under their issues)" so R never reads as a different total.
The stage labels behind these rows are written by the central stage engine ([ADR-0025](../adr/0025-central-stage-engine.md)): its mode is changed under **Settings → Labels → Central stage engine mode** (`enforce` writes, `shadow` is paused and writes nothing) and its mode and anomaly counts are `/api/status.stageEngine`;
the operator notes are in [operator-reference.md](../operator-reference.md#central-stage-engine-rollout).
"updated Ns ago · cache" says how old the server-built payload is: the spoke rebuilds it at most every `dashboard.stage_tracker.cache_ttl_s` (default `governor.eval_interval_s`) from its existing snapshot and serves it with an `ETag`, so the browser's 30-second poll is a 304 and no request ever reaches GitHub (`/api/gh-rate-limits` lists the caller `dashboard:stage-tracker` with nothing charged).
See [Stage labels](../labels-and-control-signals/stage-labels.md#stage-labels-stagennn--the-pipeline-state-machine).
</details>
Human requirements have visible **Needs human: …** text inside the corresponding
row, with the actual PR number, requester and next mover when known. This is
separate from its pipeline stage: a covered issue can still read **PR in
progress** while a specific linked PR asks a person to act. Multiple-PR trees
identify the asking PR rather than placing its siblings on hold; a PR drawn
under another issue names that host. A missing reason explicitly says **Human
decision required; reason unavailable** and links to the item.

The person glyph is reserved for an exact-current requirement. Claim ownership
and ordinary author work instead have explicit **Claimed by** / **Next move**
context; **Let hive decide** can be an optional delegation action, not a status
indicator. These lines do not change stages, sorting, reference-versus-closing
links, merge-train styling, native queues, or live notes' tuck/reopen
controls. Cleared decisions and mismatching PR heads lose the requirement.
An operator's recorded approval is not a review verdict: current-head review
changes requested remain the visible blocker and keep the author/rework stage.
The tracker records the approval separately rather than claiming that the merge
queue will take the PR. Approval on an earlier head is historical, not permission
or current review proof for a new head.
When the PR's new head satisfies a recorded old-head author-push request, the
backend reconciles push/rework observations before building the row: its pill,
actor and caption return to pending CI/re-review instead of still asking for a
push. An independently evaluated author action on the new head remains visible.
If the head is known but its push time is not, no push age is invented.
When the current-head snapshot observes real checks running again without any
failing checks, an old CI-only push request becomes **checks pending · no new push
requested**. This is not a push or merge-readiness proof; independent review,
conflict and sign-off requirements still stand.
Adoption ownership policy is not a PR rejection: the chip distinguishes
**waiting on @author**, **maintainer-owned** and **contributor-managed** from an actual
**adoption blocked** capability. No adoption observation means no adoption chip.
A fork PR the hive declined to adopt at its head because it cannot push to the
fork's branch reads **fork: not adopted in place** (`blocked_by: fork-rehome-refused`),
and its text says it is not adopted in place, never that the hive adopts it in place on the
next sweep. An idle head the hive can move itself is taken over onto `hive/adopt-<n>`
(a base-repo branch and its own PR) instead of waiting on a person; one a guard holds
(a locked fork, a `.github/workflows/` change in its own diff, a sentinel alert, a hold
or `hive-pause/<id>` — a hold-class gate label `ready-for-review`/`decision-needed`
counting only when a person applied it, because the hive's own gate does not hold its
takeover ([#29441](https://github.com/hivecommons/hive/issues/29441)) — a reviewer
hand-off) keeps the human route with that guard named,
and **Adopt now** is shown disabled on a locked fork since it cannot take that head over either.
Operator admission never promises that outstanding review/CI findings are clear.
Human availability is unknown: agent heartbeats do not prove that a person is
online or offline. Observed push/comment and waiting timestamps remain action
history, not presence evidence or an implied relinquishment of ownership.
Explicit adoption actions/provenance remain visible; a returning human does not
silently revoke an adoption.

### First use: find the next action

1. Find an item by repository, number or title.
   Every open issue and PR in the watched repositories is represented, including held, draft, filtered, exempt and reporter-triage work;
   only standing meta issues (bot Dependency Dashboards and the Hive Advisory Report) are left off.
   Being visible does not make it actionable.
2. Read the lit step and the visible human/actor context beneath it.
   The word says where the work is;
   **Needs human** names the actual requirement, while **Next move** and **Claimed by** distinguish ordinary actor/claim ownership.
   Links and chevrons retain further detail.
3. Use **Your turn** to narrow the list to work the hive is waiting on you for, and **On hold** separately for work a maintainer deliberately paused. Neither filter grants permission to act.
4. Open **⋯** (or right-click / Shift+F10) for the actions allowed in that state. Read the confirmation and the result toast; a queued decision is not proof the PR merged.

**Example: one issue and its covering PR.**
If issue #12 has one open PR #18, **All** draws one combined row: #12 at the left and `↳ #18` at *PR in progress*.
Its lit step, modifier and `since` describe the PR.
The sidebar counts **one row**, although the payload contains two open items.
**Pull requests** shows #18 as a top-level row.
Clearing filters restores the default row count.

For terminology such as stage, lane, sentinel, adoption and ratchet, use the [reader glossary](../dashboard-glossary.md#terms).
For exact gates, see [Stage labels](../labels-and-control-signals/stage-labels.md#stage-labels-stagennn--the-pipeline-state-machine).

### Pipeline and actor reference

The column header names the shared route:

`Open → Actionable (010) → Claimed (020) → PR in progress (030/040) → CI / Review (050) → Merge queue (060/080/095/100) → merged`

**Sentinel alert.**
A pull request the suspicious-activity sentinel flagged — it wears the `sentinel-alert` label (`sentinel.label`), or the review evidence bundle for its current head records a trusted author's sentinel *notice* — carries `sentinel_alert: true` in the tracker payload (with `sentinel_findings` and a short `sentinel_reason` when the bundle has them);
a webhook label change flips it live.
Once a maintainer removes the label from a head the sentinel alerted on, the row is clear: the sweep re-applies the label only when new commits arrive, so blocking-alert findings left in that head's bundle no longer count.
The lit chevron never names the alert ([#17470](https://github.com/hivecommons/hive/issues/17470) — *Sentinel alert · needs human* is gone): in every lane at or past the merge gate (080, 090, 095, 100) the row shows the one danger-tinted **Sentinel** badge ahead of `needs rebase` / `regressed` / `stalled`, its hover the sentinel reason, so a maintainer reads the security implication before the stage mechanics;
before the gate the badge is held back with the other merge-gate pills (see *Pills before the merge gate*) while `sentinel_alert` stays truthful in the payload.
The tooltip reads "Sentinel flagged security-relevant changes at `<sha7>`: `<reason>`" (a generic description stands in when the bundle has no reason).
An issue carried by one flagged PR shows the lane text too, and a nested PR sub-row shows its own.
The *Decide…* dialogs for a flagged PR open with a ⚠ line per flagged PR naming the sentinel reason, and *Approve* is styled as a dangerous action.
A person's *Approve* through that dialog **is** the human review the alert asked for: it removes the `sentinel-alert` label when present and records a `sentinel_acknowledged` human action keyed to the head in the review evidence bundle, so a bundle-only alert (findings but no label — hivecommons/crux#30) clears too;
the payload then reads `sentinel_alert: false` with `sentinel_reason` suffixed `— acknowledged by @login`, the findings stay on record, and a new head starts over.
The delegated *Let hive decide* path never clears it.
Hovering the lit chevron of a parked row names the parking stage itself (`Needs human decision`), not the 080 column it rides on;
`Next move` follows the real stage (human at 085, hive at 080).
Lane text and chip update in place on refresh (keyed reconcile, no flash).

Side stages share a column rather than adding columns:

| Stage | Column / meaning |
| --- | --- |
| 015 Triage needed | Actionable; a human must triage. From `needs-triage` or the reporter-trust `reporter_triage` bucket, never merely the reporter's identity. |
| 018 Open for discussion | Actionable; an unclaimed `proposal` / `kind/design` issue whose remainder is a discussion, not agent work. The caption names the label (*Open for discussion (proposal); no agent work is queued — claim it to take it on*); a claim moves it to Claimed as usual ([#17150](https://github.com/hivecommons/hive/issues/17150)). |
| 045 Needs human decision | Actionable on an issue. A pre-045 issue still wearing 085 is drawn here until reconciliation. |
| 070 Fixing / 071 Needs author / 072 Returned to contributor | CI / Review: Hive repairs its own PR at 070; a human author acts at 071; a contributor agent gets its PR back at 072. `needs-rebase` explains a repair here, not at 050. |
| 074 Adopted by hive | CI / Review while the Hive repairs adopted work; pending, green or red pushes remain 074 until the merge gate takes it. |
| 085 Needs human decision / 090 Ready for human merge | A human gate is a pill on the PR's real stage, not a stage of its own ([#17327](https://github.com/hivecommons/hive/issues/17327), [#17453](https://github.com/hivecommons/hive/issues/17453)). A 085 PR whose head is short of merge-ready — checks running, red or unreported; the review verdict pending or asking for a person — lights **CI / Review** (the CI track while checks run or are not green, the Review track while its verdict is what waits), with an amber marker on the lit track and the one **👤 Needs human** gate pill carrying the question and the verbs (see *Settling a human gate*); PR in progress is passed, Merge queue empty. Only a 085 PR that is merge-ready (review approved, CI green on this head), queued or merging, and every 090, sits in the **Merge queue** column — read the decision or merge reason rather than assuming Hive will merge it. A 090 held by a sentinel alert or a `hold` label keeps its own column word with the amber marker; the row names the reason (the **Sentinel** badge, or `hold` in the gate pill) and Hive never merges it while the gate stands ([#17470](https://github.com/hivecommons/hive/issues/17470)). |
| 060 / 080 / 095 / 100 | Separate gate states; use the [merge-gate reference](#merge-queue-pills--legend) below for exact words and countdowns. |

The author legend is a blue Hive hexagon, purple contributor-agent robot or teal human silhouette.
The kind is `author/*`, inferred from the snapshot if its label is absent;
the link tooltip names the login.
On Claimed, the actor is the claim holder;
on PR in progress and Returned to contributor it is the author.
Hive owns review, adoption and auto-merge work;
a human owns a human decision or manual merge.
The payload's `stage_actor` is the authoritative actor (see [Who is on it](#who-is-on-it-actor-icons)).

At 090 the row explains why: `· fenced files`, `· tests removed`, `· manual-merge policy`, `· branch protection`, `· merge method`, `· auto-merge off`, `· untrusted author`, `· unauthorized`, `· reviewer deferred`, `· policy` or `· human merge` (a ⚠️-titled or `needs-owner-merge` PR — the caption reads *Ready for human merge (breaking change — owner merges)*, `human_merge_reason` is `breaking-change`, and hive never merges it, so **Approve and let hive merge** is greyed and **Merge PR…** leads) ([#14658](https://github.com/hivecommons/hive/issues/14658)).
`human_merge_reason` is a `prstage.HumanMergeReason*` code from the stage record's lane reason;
`human_merge_reason_text` supplies the sentence and next step.
For example, workflow-file changes require Merge on GitHub.
Manual-merge text can read *Awaiting human merge · fenced files · approved by @login*;
search and needs-attention text carry the same reason.
A nested PR mirrors `human_approver`, `manual_merge` and both reason fields on `linked_prs`.

### Pairing, rows and counts

A verified merge from the canonical merge ledger is terminal whether Hive, a maintainer or another bot performed it.
The last known root or linked PR model reaches **Merged** during the existing short terminal/pin window, even without an earlier queue observation.
The comment names the actual recorded merger;
an unknown actor stays unknown.
This does not invent an earlier queue/admission state or close a merely related issue.
A stale open refresh cannot undo a verified merge, and repeated delivery or later actor enrichment does not replay the merge or restart its window.
Terminal visibility does not re-enable closed-PR actions.

A failing external PR without a recorded Hive stage actor remains **Fix owed · author-owned** when its PR author is known, **Fix owed · owner recorded** for an observed claimant, or plain **Fix owed** otherwise (the red verdict itself is the CI chevron's word, never this lane's).
Its work activity is unknown;
missing internal worker evidence is not evidence that nobody is working.
Inline and nested rows use the PR author or claimant, not the related issue's filer or holder.
Explicit unclaimed Hive/bot routing and real CI failures remain unchanged.

- With no covering PR, an issue has a full strip lit at Open, Actionable or Claimed.
- With exactly one covering PR, issue and PR share one continuous strip; early issue steps are passed and the PR supplies the current stage, chip, tooltip and age.
- With several covering PRs, the issue's own strip stops at Claimed, with no current step lit. Indented PR sub-rows begin under *PR in progress*, each with its own stage and age, furthest along first.
- A linked PR is not also a top-level row while its listed issue is visible.
  **Pull requests** flattens PRs;
  **All** and **Issues** use pairing.
  A PR linked to several issues is drawn under its `display_issue` only;
  see [One row per PR](#one-row-per-pr).
- An unlinked PR keeps a full-width row with early steps passed. Its title appears once on the left; *PR in progress* is reserved for covering-PR titles.
- A PR whose linked issue is closed remains live work: its own full-width title and stage lead the row, with the closed issue reduced to a muted `closes #N · closed` chip.
  See [Closed issue, open PR](#closed-issue-open-pr) and [Linked issues](../dashboard.md#pr-review-and-link-signals) for title resolution.

The server keys items by repository, kind and number. A PR present in both issue and pull feeds wins over the issue copy; **Issues** never treats a PR as an issue.

**The canonical counter is default-view rows, not open items or indented sub-rows.**
`stageTrackerRowCount()` calls `stageTrackerVisible()` with the default filter;
a PR nested under a listed issue is not a separate counted row.
Several indented PRs still belong to their issue's top-level row.
The sidebar badge retains that default-view count whatever filter is set.
The payload carries the same number as `rows` (`stageTrackerRowIndices()` mirrors the default view server-side, and a node-driven test pins the two together), so a reader outside the SPA that shows the monitor's count — the activity-detail Übersicht widget's *queue* — prints `rows`, never the length of `items` ([#23622](https://github.com/hivecommons/hive/issues/23622)).

The header reports the filtered row count and how many need attention;
pagination says **showing X–Y of N (M filtered out)**, where N + M is always the number of rows the kind tab has with no other filter (every row on **All**, every open pull request on **Pull requests**).
`stageTrackerCountsText()` produces the header, badge and showing text together.
Where pairing reduces the count below open issues + PRs, its tooltip/footnote says **2 PRs shown on their issue's row**, rather than presenting a second competing total.
Filters that flatten PRs can change which rows appear;
do not add the badge to the payload's `open_issues` / `open_prs`.

**The counter beside the section name.**
The left-menu counter and the header lead (`37 rows (33 issues + 4 PRs on their own row) · 3 need attention`) count *rows* of the default view, not items: every open issue is a row;
a pull request is its own row only when it is not drawn under a listed issue.
The Overview counter (`33/13`) prints the same open set as issues/PRs, so the two differ by exactly the pull requests that share their issue's row (`9 PRs shown on their issue's row` in the tooltip).
The header and tooltip also name the PRs sharing issue rows.
Filters and the kind tabs narrow the list and the `showing X–Y of N` line, never the counter.
Standing meta issues — bot Dependency Dashboards and the Hive Advisory Report — are control panels, not pipeline work: they are never rows, label chips or needs-attention items, and the header's sum names them (`… · 2 bot dashboards or advisory reports not listed`);
they stay in the payload, so the Overview counter still counts them.

### Simple and Detailed rows

The **Simple** / **Detailed** buttons at the start of the toolbar choose how much a row says.
Simple is the default.
The choice is kept per browser (`hive.tracker.view`);
the ⚙ settings modal's **Rows** section sets the view a browser with no choice of its own opens in (`dashboard.stage_tracker.view`, `simple` or `detailed`).
Everything else on this page describes the Detailed row.

A Simple row is the issue and its pull request, the title, seven chevrons and an age:

- **One lit chevron**, named after its column, with at most one short qualifier;
  every other detail is a line of the chevron's hover, which opens with the chevron's own words.
  The whole set: *Open*, *Actionable*, *Claimed*, *CI*, *Review* and *Merge queue* alone or with *· hold* or *· blocked*;
  `<Stage> · checking` in any column, such as *CI · checking*;
  *Claimed · 7m* (the claim's age), or, where the row carries `work.claim`, what the holder has shown: *Claimed · starting*, *Claimed · working · updated 4m ago*, *Claimed · quiet for 25m*, *Claimed · stalled* (the holder's relay lost its heartbeat) ([#27658](https://github.com/hivecommons/hive/issues/27658));
  *PR in progress* (somebody is working;
  a draft adds its head's checks as a count, *PR in progress · 90/95*), *PR waiting* (nobody is), followed, where the row carries `simple.wait`, by what it waits for and until when: *PR waiting · worker takes it at 16:27*, *PR waiting · hive takes it over from sam* (the reader's local time, with the date when it is not today, [#27632](https://github.com/hivecommons/hive/issues/27632);
  no wait shows a time already past — a row the server still sends one for, without flagging it, reads *overdue since* that time as the reader's guard), *PR · hold* and *PR · blocked*;
  *CI · 13/30* (a queued pull request is back here while its checks run again after the hive merged its base in), *CI · re-running a check* (the hive re-runs a check that failed;
  nobody has to push);
  *Review · 2/5* (the review is running, or has got this far), *Review · passed* (every reviewer has answered and none asked for changes;
  it reads the same whether the row asks you, waits for someone else or is on its way to merge),
  *Review · changes requested* (the review's verdict asks for changes;
  until the hive has taken the verdicts together the row reads their count, *Review · 5/5*), *Review · fix pushed* (a change request stands and the author pushed since: its reviewer is asked to look again, unless `dismiss_stale_change_request` is on and the review found every requested point done;
  a read that could not account for every standing request — a second maintainer's request still unanswered — keeps the ask even then, and the row's count names only the points the hive could read in full), *PR in progress · stuck: needs you* (the hive has no move left on a head that is not through its review: red or conflicting with no worker offered it again, parked by a gate before its review ended, or left by a contributor who went offline;
  only with `decisions.one_rule.mode: off`: otherwise a pull request in progress never asks, and such a row says what the hive does next, or *stuck*, [#29211](https://github.com/hivecommons/hive/issues/29211)), *PR in progress · stuck* (a worker reported that it cannot do what is owed and nobody is offered it: the hover has the report, [#27998](https://github.com/hivecommons/hive/issues/27998);
  or, asking nothing, a row that `pr_wait` calls `stuck`, described below — a head between its retry rounds, or the hive's own draft past its idle limit — where the one rule would otherwise read it as moving or waiting outside;
  not while `decisions.one_rule.mode` is `off`), *PR in progress · fix owed* (the hive's review or a maintainer asked for changes on this head: that comes before any question about it, so the row asks nothing and waits for the next commit, [#28794](https://github.com/hivecommons/hive/issues/28794)) ([#27631](https://github.com/hivecommons/hive/issues/27631)), *Review · filed for help* (the PR's agent filed its issue for outside help, [#26992](https://github.com/hivecommons/hive/issues/26992));
  *Merge queue · 2nd*, *Merge queue · testing in batch* (a member of the batch an open merge train pull request is testing now: `simple.fact` is `testing in batch`, from the row's `train_batch`, [#27656](https://github.com/hivecommons/hive/issues/27656)), *Merge queue · waiting its turn* (every refresh slot of the base is in use and the row has no place in a train of two or more;
  its hover adds where it stands among the pull requests waiting for the slot and for how long, *4th for the refresh slot on v6 · waiting 23h.*, from the row's `preparation.position` and `preparation.since`), *Soaking · 4m left*, *Merging*, *Merged*.
  A pull request row that still reads *Merge queue* alone is counted as `merge-queue-without-fact` in `consistency.by_rule`.
  The base's line header counts everything that waits to merge on it, split into the trains its shared files form ([#28277](https://github.com/hivecommons/hive/issues/28277)): *Merge queue · 7 PRs waiting to merge · 3 of 6 refreshing · 2 groups share files (2, 2)* with merge trains off — the groups are pull requests that share files and merge one after another, no combined branch exists — or *… · 2 trains (2, 2)* with them on ([#28786](https://github.com/hivecommons/hive/issues/28786)), its hover listing each group's or train's shared files and the pull requests in none.
  With trains on and a batch under test the combined change request is drawn as a row of its own under the header, *Combined change request #90 · testing #7 + #8*, linked to the train pull request ([#28786](https://github.com/hivecommons/hive/issues/28786)).
  Where that payload is absent the header keeps the train's own form, counting the rows outside the train that wait for a slot on its base: *8 PRs · front #7 · 5 more waiting for a refresh slot*.
  What the server calls the row's fact (`simple.fact`: *draft*, *red*, *conflicts*, *fix owed*, *red, decision deferred*, *released to agents*, *owner must choose an option* and the like) is no longer on the chevron: the hover says it as a sentence (*A check is red.*, *The branch has conflicts.*, *A fix is owed.*, *Owner must choose an option.*)
  with the row's reason.
  *decided, still held: failure cooldown* reads *Open · withheld from agents* — *Open · hold* when a hold label holds it too — with the reason in the hover.
  A train member whose CI runs again reads *CI · 85/86*, and its hover says *2nd in the merge queue, behind #6.*
  — the place stays, and names the front it waits behind ([#28786](https://github.com/hivecommons/hive/issues/28786)).
  When signals disagree the first of these wins: a conflict (*PR in progress*);
  the hive re-running a failed check (*CI · re-running a check*, even while the last reading of it is still red), unless a worker is on the row, the review asked for changes, the row is parked on a decision or a deferred fix, or the re-run is for another head, which read *PR in progress*;
  a red check or a fix owed (*PR in progress*);
  CI running (*CI*);
  a review running or owed (*Review*);
  then *Merge queue*.
  *Merge queue* means nothing but its turn holds the merge: a blocked or held row, and one an old change request holds, reads *Review · passed*.
  A row still waiting for a base-refresh slot waits for its turn, so it stays at *Merge queue* (`simple.stage` is `Merge queue`, `simple.fact` is `waits for merge train slot`): it reads *Merge queue · 2nd* with its place in a train of two or more and *Merge queue · waiting its turn* without one, its hover says *Waiting for a merge train slot.*, and the *Merge queue* chip and the progress sort place it with the queue.
  With merge trains switched off (`auto_merge.merge_train.enabled: false`) that text is never produced: nothing runs the trains the wait names, so the row says what it actually waits for ([#28600](https://github.com/hivecommons/hive/issues/28600)).
- **What a *Merge queue* chevron says when more than one thing applies**: the first of these, on every row.

  | Order | The chevron | Why it comes here |
  | --- | --- | --- |
  | 1 | *Merging*, *Merged* | It is happening or done; nothing else matters |
  | 2 | *Merge queue · testing in batch* | Its checks run now, together with the others |
  | 3 | *Soaking · 4m left* | A wait with a known end, which being first in the train does not shorten. A soak whose time left the hive does not know reads *Soaking* alone; only once the soak clock is known to be over (`merge_gate.soak_over`) does the next line apply ([#28611](https://github.com/hivecommons/hive/issues/28611)) |
  | 4 | *Merge queue · 2nd* | The place in a train of two or more, in the header's order. A row that also waits for a refresh slot shows its place, since the place says when its turn comes |
  | 5 | *Merge queue · waiting its turn* | No place in a train, and every refresh slot of the base is in use |

- **An *Open* issue nobody is asked about says what it waits for** on the line under its title and in the hover ([#28304](https://github.com/hivecommons/hive/issues/28304)).
  *Merged #5 covers this. The hive is checking whether to close it.*
  *On offer to workers for 3 h. 2 workers gave it back.*
  *Waiting: no worker is offered it:* and the reason on record.
  A blocked one reads *Open · blocked*, with *Waiting until 29 Jun 2027:* and the reason, or the worker's own report.
- **A shield icon follows *Review · passed*, a review's count (*Review · 2/5*) and a bare *Review* while nothing is counted yet** when a security sign-off is what the row waits for: it reads *Security sign-off needed*.
  No merge is offered while the head is not ready, a draft included.
  When the review's own verdict is that a person decides, the row says that question, whole, with *High risk* when the reviewer marked it so.
- **Checking** (`simple.checking`) keeps the stage in its column.
  The lit chevron reads `<Stage> · checking` in the usual text colour, for example *CI · checking*.
  The hive shows it when it cannot refresh a fact past its age limit.
  The hover explains that the hive is reading the facts again.
  The row shows no decision pill or decision buttons until the facts are current.
  The health line counts these rows under **Moving**, and its hover says how many there are ([#27710](https://github.com/hivecommons/hive/issues/27710), [#28903](https://github.com/hivecommons/hive/issues/28903)).
  A pull request that conflicts with its base, or whose current head has a failed check (the sign-off check included), never reads `checking`: no check runs on it, and the row reads *PR in progress · conflicts* or names the failed check, with who acts.
  A stale reading of a check still running does not hide either.
  A row that has read `checking` for more than two hours reads *stuck* instead, and the hover names the reading the hive could not renew ([#28997](https://github.com/hivecommons/hive/issues/28997)).
  A row the hive has not read again since it restarted is shown as the previous process left it while its facts are within their limits;
  past them, or when it is not on the saved board, it is this `checking` row like any stale one ([below](#payload-freshness-and-stage-engine-reference), [#28006](https://github.com/hivecommons/hive/issues/28006)).
  Only without a usable saved board, or when none of its rows is current any more, does such a row carry `unread` instead: it shows its stage alone with no qualifier, and the one line above the table says why once ([#27873](https://github.com/hivecommons/hive/issues/27873)).
- **Claimed means somebody is working on it** ([#27807](https://github.com/hivecommons/hive/issues/27807)).
  A claim reads plain *Claimed* only with a sign of live work: a worker's session reporting on the issue, a comment, commit or pull request of the holder inside the no-evidence window, or a worker's relay session whose captured output is changing — or which reports `task_state: working` with its session transcript advancing — while its heartbeat stays fresh ([#29473](https://github.com/hivecommons/hive/issues/29473)).
  A claim just handed out, with no worker on it yet, reads *Claimed · waiting*, with the face of whoever it was handed to.
  One whose holder's relay renewed it and then lost its heartbeat reads *Claimed · stalled*: no live connection works the item, and the claim's own expiry and the liveness reaper take it back ([#29473](https://github.com/hivecommons/hive/issues/29473)).
  One whose window ran out stands at *Actionable · releasing* while the hive takes it back, and a stuck issue stands at *Actionable · stuck*.
  The payload says which in `simple.claim` (`waiting`, `stalled` or `releasing`).
- **A Claimed row somebody works on shows who holds it and for how long** in both views when the hive has current information: *Claimed · 3h* with the holder's face.
  Every stage shows the face of whoever is on the row or whom it waits for: yours when it waits for you, the hive's mark when the hive has the next move, and none when nobody is known;
  the badge on it says what they are: a robot for a ClankeR worker, a mast for a contributor's relay, a person for a person or a session under their login (the hive cannot tell those two apart), and the hive's mark for its own agent ([#27918](https://github.com/hivecommons/hive/issues/27918)).
  The time counts from when the claim was taken, so a renewal does not reset it.
  The hover reads *Claimed by sam (clanker) 3h ago.
  No pull request yet.*
  A held or blocked row keeps *· hold* / *· blocked* in place of the time.
  **Release claim…** is in the row's **⋯** menu of every Claimed row.
  A hive owner can use it, and a person on their own claim;
  for anybody else, and for a claim the hive did not record, it is greyed and says what is missing.
  It asks once, naming the holder and the time, and the row animates until it leaves Claimed.
  If the same claim is still there after half an hour the hover says *Release was recorded but the claim came back.*
- **The face at the start of an issue row is the person who opened the issue**, whoever has claimed it, and its hover says *Opened by*.
  The claimant's face is on the stage chevron only.
  An issue a bot opened keeps the issue icon.
- **On hold and blocked say so in the chevron**, in place of the column's own fact at any column while the row is current: *Open · hold*, *Review · hold*, *Open · blocked*.
  The same goes for the Detailed row, with one exception: a parent blocked on its own open child issues reads *Open · umbrella* — *Open · tracker* for a tracker — in the Simple view, while the Detailed row keeps `Tracking · 3/4` ([#27312](https://github.com/hivecommons/hive/issues/27312)).
  A held row's hover says who parked it, when, and the reason given with `/hive hold` (*On hold since Dec 20, 2026 by ann: the counts are read first.*).
  A pull request held only by a label of the hive's own (`ready-for-review`, `decision-needed`) is not *On hold*: it asks, with what it waits for and a **Release** button for anyone with write access, and `ready-for-review` does not keep workers off the fixes its review asks for ([#28341](https://github.com/hivecommons/hive/issues/28341)).
  A blocked row says why in one plain sentence, in the hover and beside its marker: *Waiting for #194 to be done.*, *Waiting for #335, then #336.*, *Waiting until 5 Feb 2027.*, *Waiting for you: create the self-signed certificate.*
  **Let hive decide** answers with the same sentence while the block stands.
  *Blocked, and nobody recorded why.*
  means the issue names nothing, or a pass could not read what it waits for and no reason was recorded;
  `consistency.by_rule` counts it as `blocked-without-reason`.
  To give a reason, name the issue in a `hive:blocked-on` marker, or write what it waits for in the marker's `reason`.
  Hover a linked number in that sentence (or reach it with the keyboard, or tap it) to see the linked item's own row in a small card, without leaving the row you are on ([#29213](https://github.com/hivecommons/hive/issues/29213)).
  A pull request drawn under its issue, or an issue its pull request closes, shows the row it is part of; an item with no row shows its title and state as far as the board knows them.
  With a mouse or the keyboard the number is still a link to the item; on a touch screen the link is inside the card. Escape, or moving away, closes the card.
  The card uses only what the board already loaded.
  A row that is both reads *hold*.
  Neither carries a work mark.
- **A narrow chevron keeps the word that matters.**
  When *Open · blocked* does not fit, the chevron reads *Blocked*: its place and the column header already name the stage.
  The same goes for *Hold*, *3/5*, *Passed*, *2nd*, a claim's *3h* and *Deciding* (*Hive deciding…*), in both views and at every width;
  *PR in progress* reads *PR*, *PR waiting* reads *Waiting*, and *CI · re-running a check* reads *Re-running*.
  A fact the chevron does not show (*Draft*, *Fix owed*, *Conflicts*) is never its short form in the Simple row;
  the Detailed row keeps *Fixing* and its other words.
- **The hover opens with the chevron's text at full length**, so words the strip left out can be read;
  who is on it and any other detail follow, a line each.
  An unlit chevron's hover is its column's name.
- **What the row wants from you** is its one orange pill, only when your answer is the thing the item waits for: *You: decide*.
  No pill means there is nothing for you to do.
  Every row that asks follows one grammar ([#27631](https://github.com/hivecommons/hive/issues/27631)): the pill, then **Approve and merge** on a pull request (the hive merges it once its checks pass;
  on a head the security check flagged, the same press also takes the alert label off and records your review of it) or **Approve** on an issue (only where the hive proposed something to approve: not on a worker's report that it is stuck), then **Let hive decide** (left out on a step only you can take).
  The first button drawn is the filled one.
  There is no **Send back** button: *Give direction*, the closes, *Hold* and *Adopt* are in the row menu, and the menu of a blocked issue that does not ask opens with *Unblock*.
  A pull request that is listed under one issue while that issue's row speaks for a different pull request has its pill and buttons on the row of the other issue it names.
  A pull request asks only at *Review · passed* (*Review · filed for help* is that state under its policy's name), *Review · fix pushed*, *Review* with the shield icon, whether a count stands (*Review · 2/5*) or nothing is counted yet (a security sign-off on a flagged head that is still parked before its review has passed, or on a hive with no reviewer;
  it offers no merge). *PR in progress* never asks, so a pill never stands beside a chevron that says work is in progress, waiting or running.
  The payload's `consistency.by_rule` counts what does not fit: `ask-outside-allowed-stage` (always zero), `approve-offered-not-mergeable`, `chevron-text-not-in-vocabulary`, `asking-row-off-grammar` (a reason that is missing or too long, a lead button that is not an approval), `needs-decision-but-nothing-to-press` (no row can draw the ask), and, for visibility and not as a fault, `stuck-needs-you`.
  A row whose review checked a maintainer's requested changes also carries a line such as *2 of 2 requested changes done*, with each point and its evidence on hover.
  One line under the title says why, always as one sentence of at most 90 characters from a fixed set (a reviewer's own question is shown whole instead), picked by what parked the row (`stage_tracker_simple_why.go`);
  the whole reason (a reviewer's prose, a worker's report) is the line's hover and is shown when the row is opened:

  | What parked the row | *Why you:* |
  | --- | --- |
  | The security check flagged the head, or the security perspective asked | *Security sign-off: the change touches `<path>` and N more.* / *Security sign-off: the review found nothing to change.* / *Security sign-off: a security flag stands, and the review is not finished.* |
  | Another review perspective asked | *The reviewer wants your sign-off on `<perspective>`.* / *The reviewer wants your sign-off.* |
  | Red checks no worker is offered again | *Workers could not get CI green: `<check>` and N more.* |
  | A conflict on a head parked on a person | *It conflicts with its base branch and nobody is offered the rebase.* |
  | A worker's report | *A worker could not finish this and left a note.* |
  | An issue that offers options | *The issue needs a choice between options.* |
  | An issue parked for direction | *The issue is parked for your direction.* |
  | A blocked issue | what it waits for, in the hive's own sentence (*Waiting for you: create the certificate.*) |
  | The issue the pull request closes is held, or the one it works on is parked | *The issue it closes is on hold: #N.* / *The issue it works on waits for a decision: #N.* |
  | `needs-human` | who put it on: *The hive's loop guard marked it needs-human: workers could not move it.* / *The hive's adjudicator handed it to a person.* / *One of the hive's agents marked it needs-human.* / *sam marked it needs-human.*, and *It is marked needs-human.* until the hive has read who ([#28265](https://github.com/hivecommons/hive/issues/28265)) |
  | The commit sign-off check (`hive-signoff-attribution`) | *The commit sign-off check needs your call.* |
  | A review with no usable verdict (`review-gate:*`) | *The review left no verdict the hive can use.* |
  | A filed-for-help park | *Its issue was filed for outside help.* |
  | A contributor-lane refusal | *The hive may not merge this one by itself.* |
  | The author has the trusted role but no write access on GitHub (`author-permission-missing`), or is outside the org (`fork-non-member`) | *sam has no write access to this repo: approve it to merge.* / *It comes from a fork and sam isn't a member of the org: approve it to merge.* |
  | A change request stands and the author pushed a fix | *A change request stands and the author pushed a fix: look again.* |
  | The contributor went offline | *The contributor is offline and nobody else will fix it.* |
  | A merged pull request replaced it / every part is done | *A merged pull request replaced this one.* / *Every part of it is done: close it?* |
  | An issue marked likely done, its one verification spent | *A merged pull request may have finished this — close it, or say what is left.* |
  | An issue the hive verified done but could not close (`hive/verify-close`, `hive/already-done`, `hive/covered-by-pr`) | *The hive verified this is done but could not close it — close it?* |
  | Anything else | the row's own question, or *Nothing says what this needs. It was parked as …* with the reason's name. A row with neither does not ask: it reads stuck |

  The whole *Why you:* line is drawn in the skin's warning yellow (`--status-warn`) so it stands out under the title, in dark mode, light mode and every skin; a link in it takes the same colour and keeps an underline.
  The other lines drawn under a title (what an open issue waits for, a wait for somebody else, a *Waiting for you* outcome, requested changes, the facts line under *Why you:*) keep the plain text colour ([#28611](https://github.com/hivecommons/hive/issues/28611)).
  A GitHub Approve review answers the review's question as a recorded `/hive decision approve` does: when the newest trusted review on the head approves it, was given after the verdict that asked, comes from the person the stage pass accepted as the head's approver, and no change request stands beside it, the row stops asking for that question — the security perspective's included — and the ownership pass no longer counts it as your turn; it waits for the hive with *@login approved this head on GitHub, which answers Hive's review; …*.
  That wait says the hive merges the pull request, so where no Hive lane merges it (a hand-merge verdict, an author no merge lane admits) the hand-merge decision still asks instead ([#28620](https://github.com/hivecommons/hive/pull/28620)).
  A new push, a later verdict that asks a person again, a standing sentinel flag and a breaking change still ask ([#28611](https://github.com/hivecommons/hive/issues/28611)).

  A head that cannot merge (it conflicts, a check is red, or its review asked for changes) never offers **Approve and merge**;
  it is in *PR in progress* and asks nothing.
  A pull request the loop guard parked on an earlier commit asks nothing while its new head is rebased, fixed, checked or reviewed.
  If the label is still on when that review is finished, it asks then ([#28265](https://github.com/hivecommons/hive/issues/28265)).
  When the review's question names one other person, the pill is a grey *Waiting for sam* with nothing to press;
  that person sees the ask, and so does everybody once three days have passed.
  A browser signed in without a GitHub login sees the ask too.
  The page does not know whether you may approve in that repository: GitHub or the hive refuses the action if you may not.
  The *Needs decision* chip and *Your turn* count both kinds.
  *On hold* is a plain marker with no buttons, and *Blocked* is too on a pull request, a later-stage row, or an early-stage issue whose wait ends by itself (next bullet);
  an early-stage blocked issue wears *You: decide* only when its wait is not healthy.
- **An issue nobody is moving asks too.**
  Open moves to Actionable, Actionable to Claimed, Claimed to PR in progress.
  When the row is current and an issue's next step is not being taken right now (it is blocked, parked, left out by a filter, a tracker, an undecided proposal, offered to nobody, or claimed for longer than the claimed stage's dwell with no open pull request) the row wears *You: decide* with **Let hive decide**, whatever the reason.
  A person's `hold` is left alone, and so is an issue that its own workflow closes after the next passing run: its next step is that run.
  **A wait that ends by itself does not ask either** ([#27312](https://github.com/hivecommons/hive/issues/27312)): an issue that waits for another open issue or pull request, for an outside event (the `outside-event` blocked marker), or for its own open child issues reads *Open · blocked* (*Open · umbrella* or *Open · tracker* for a tracker or a decomposed parent) with its one line (*Waiting for #554, then #562.*, *Waiting for its 12 open child issues (0 of 12 done).*)
  and no button, because the hive moves it when that is done.
  Such a wait asks only when it is not healthy: the pull request it waits for merged or closed and the block is still on, two issues wait for each other, the wait for an issue or pull request is older than 14 days (*It has waited 15 days.*), the wait for an outside event is older than 60 days (*Waiting for the vendor's release.
  It has waited 61 days.*), nothing recorded says what it waits for, or it waits for you (the `owner-action` marker, *Waiting for you: create the certificate.*).
  When the item it waits for needs a decision itself, its line says so (*#23 needs a decision first.*)
  and the question stays on that item's row.
  A worker's "blocked" report on an issue that already waits for an open issue or pull request, or for an outside event, asks nobody, for the same reason and up to the same age limits (14 and 60 days).
  A restart does not turn a quiet wait into an ask ([#27354](https://github.com/hivecommons/hive/issues/27354)): the enumeration reads what the issue waits for from GitHub on every pass, so a restart loses nothing, and a pass that cannot read it — a transient GitHub failure — keeps the reason the row's stage record held ([#29179](https://github.com/hivecommons/hive/issues/29179)).
  A claim a person took never asks to be released: the hive releases it itself after `governor.claims.no_evidence_release_s` (30 minutes) with no activity by the claimant ([Claimed is a short state](../simple-workflow.md#claimed-is-a-short-state)).
  The answer is one of two, with one comment on the issue: the hive moves it (lifts `blocked` once everything the issue names is done, releases a worker's stale claim, closes work it had verified as done, accepts a proposal that says what done means) and the lit chevron reads the stage it moved to, with what came of it (*Unblocked.*, *Claim released.*, *Closed.*, *Accepted.*)
  in its hover;
  or the row reads what you must do (*Waiting for #42 to be done.*)
  with your own moves, such as **Unblock** or **Put on hold**, in place of the button.
  **Let hive decide** comes back when something else holds the issue.
  In the dialog, a button that would only post that answer reads **Say this on the issue**.
  An issue you already decided does not ask again for the same reason: its chevron reads *Actionable*, with *Released to agents.*
  in its hover, or *Open · withheld from agents* — *Open · hold* when a hold label holds it too — with what still holds it in the hover.
  One that was worked on before also offers **Approve**, which hands it out as it is.
  An issue whose title or opening lines ask to grant, change or expose a credential or a security control is never moved this way.
  A mention or a `security` label is not enough.
- **Age**: how old the item is, not how long it has been in its stage.
  An issue counts from when it was opened, a pull request from its first commit (or from when it was opened, until the hive has read its commits).
  The tooltip says which.
  Under it, where the server knows, stands how long ago anything last happened on the row (the holder's last sign of life, the last push or the last progress): *2h ago*, or *active* for just now.
  Rows are sorted oldest first, with rows on hold at the end (starred rows come before both);
  members of a merge train stay together under one *Merge queue · one at a time · 12 PRs · front #26031* line with trains off, *Merge train · …* with them on ([#28786](https://github.com/hivecommons/hive/issues/28786)).
  The places on their chevrons run from 1st to the count in that line, and the front is the row marked 1st.
  A member whose CI runs again keeps its place, as it does in the train: its chevron reads *CI · 85/86* and its hover says *1st in the merge queue.*, and a member behind it *2nd in the merge queue, behind #6.*
  — the place stays and names the front it waits behind ([#28786](https://github.com/hivecommons/hive/issues/28786));
  one that merged, expired or is held is not counted and everyone behind it moves up.
- **Issues fixed by one pull request** are a group, drawn like a merge train: one line for the pull request (*Pull request #26674 · fixes 10 issues*, then its title) with the one chevron strip, its age and its buttons, and a short line under it for each issue: star, repository, base, number and title.
  An issue's line carries a marker or buttons only for something of its own: its own hold, its own question, or a blocker the pull request does not share (`simple.own`).
  A pull request with one issue, and an issue with none, keep the ordinary row.
  A group stands where its first issue would sort, one starred issue pins the whole group and shows a star on its line, and a page never splits a group, so a page can be a little short.
  In a merge train the group is one member and its issues sit one step further in.
  The Detailed view keeps a row per issue.
- The **chevron at the end of the strip** opens the row's details: why, the time in the current stage, and the whole Detailed row.
- The **history icon** beside the age appears only on a row somebody acted on from the dashboard.
  Hover it, focus it with the keyboard or tap it for the list of what people did, oldest first: when (your local time, and how long ago), who, and what in plain words (*Approved*, *Gave direction: keep the old flag*, *Let hive decide: …*, *Closed as superseded by #41*, *Put on hold*, *Released claim*).
  An issue's row also lists what was done to its pull requests, marked *on #N*.
  The row carries the 10 newest and counts the rest (*3 earlier actions not listed*).
  A row nobody acted on has no icon.
  Starring or following a row is not history, and neither is a `/hive` comment command but `/hive hold`, which the sweep records as the hold it applies with its reason ([#28341](https://github.com/hivecommons/hive/issues/28341)): the list is read from the dashboard's own per-item record of the buttons people pressed (`action_history` on the row, from the operator action ledger), which the other comment commands do not write to.
  The list opens over the page and never moves the row;
  Escape, scrolling or a click elsewhere closes it.
  The Detailed row, behind the chevron, keeps its own decision badge, which shows the newest action and how many there were.
- The **provenance icon**, a dot with a path leading away from it, is the first thing on the left of every row, in the Simple and the Detailed view, on issues, pull requests, nested pull requests and the lines of a pull request group.
  Hover it, focus it with the keyboard or tap it: a card says who opened the item, with which model when a hive agent recorded one, and who has been on it since, newest first, each with how long ago and your local time.
  An issue's card also has a part for each of its open pull requests, unless they have lines and icons of their own.
  These are the facts under *Who has been on this* in the [Let hive decide](#let-hive-decide) dialog, from the same source.
  What the hive does not know is left out.
  The card is read when you first open it, stays open and in place while the monitor refreshes, and closes on Escape, on scrolling, on a click elsewhere, or when the pointer leaves (a tap or keyboard focus keeps it open).
  The facts come from the hive's own records (review receipts, rework runs, the claim ledger and the board), so work it did not record is not listed.

Toasts are one line (*crux#299: approved*) with the rest behind **details**.

The server settles each row once, in `simple` (`stage`, `needs_decision`, `checking`, `unread`, `fact`, `marker`, `blocked`, `why`, `approve`, `send_back`, `waits_for`, `answer` and `actions` once the hive said it cannot decide, and on an issue the `pr` it speaks for, with `own` when the decision or marker is the issue's).
`waiting_on_you` and the *Your turn* list follow it, so a pull request that waits on a fix is not listed there, unless the hive gave up on the fix or its contributor went offline and [nobody else takes it over](../simple-workflow.md#a-pull-request-workers-cannot-move-is-retried-not-asked-about).
Nor is a pull request the adjudicator still has: it reads *Review · passed*, with *Waiting for the adjudicator (escalated 19:49Z);
your turn at 23:49Z if it doesn't act* in the hover of a finished review, and asks once that time is up.
The payload's `consistency` block counts the contradicting signals that were settled (`rows`, `resolved`, `by_rule`;
`early-stage-stuck-without-control` counts issues nobody is moving that offer nothing to press), and one INFO line per rebuild logs the same numbers.

Three counts in the same block cover facts that went out of date ([#27710](https://github.com/hivecommons/hive/issues/27710)). Each should be 0:

- `row-built-from-stale-fact`: rows that read *· checking*, because a fact they rely on is past its age limit.
  A row the saved board lists and this process has not read again breaks no rule: while part of the saved board is current it reads *· checking* like any stale one, and it is not counted here either — the consistency block is settled on the live build before the saved rows are drawn ([#28006](https://github.com/hivecommons/hive/issues/28006)).
  Only without a usable saved board, or when none of its rows is current any more, does such a row carry `unread` instead: the restart, not a stale fact, is why it offers nothing, and the line above the table says so once ([#27873](https://github.com/hivecommons/hive/issues/27873)).
- `ask-on-stale-row`: the rows among those that were about to ask for a decision. The hive withdraws the ask until the row is current.
- `closed-item-still-listed`: pull requests the snapshot still listed as open after the merge ledger recorded their merge. The hive drops them before it counts anything.

In the same block, `actionable-but-not-offered-or-asking` counts Actionable issues that no worker is offered and nobody is asked about. It should be 0.

`approved-but-still-parked` counts issues a person approved more than 10 minutes ago that still sit at the decision park the approval answered.
Such a row asks again instead of reading *Actionable, approved*: no worker is offered a parked issue.
An issue a worker parked again with a new question after the approval asks again too, and is not counted.

**What has the holder of a claimed issue shown?**
A claimed issue with no pull request carries `work.claim`, whether a worker's session or a person holds it ([a person's claim follows the same limit](../simple-workflow.md#claimed-is-a-short-state), and its row never asks to be released): `state` (`starting`: nothing seen yet;
`working`: the holder commented, committed or opened a pull request inside the no-evidence window, or the live relay session changed while its heartbeat stayed fresh — its captured output grew, or it reported `task_state: working` with its session transcript advancing (the heartbeat piggyback, [#29473](https://github.com/hivecommons/hive/issues/29473));
`quiet`: the window is over with nothing seen, while the holder's relay is still heartbeating;
`stalled`: the holder's relay renewed the claim and then lost its heartbeat — no live connection works the item any more, and the claim's own expiry and the liveness reaper take it back ([#29473](https://github.com/hivecommons/hive/issues/29473))), `started` (true once any of those was seen), `last_sign_at` and `last_sign` (the holder's newest sign of work the hive saw and what it was: `comment`, `commit`, `pull_request` or `push`), `last_report_at` (when the holder's relay last reported;
a relay reports on a timer, so this only says the session is connected), `last_session_activity_at` (the last output change or transcript write from a fresh relay session — the relay's own report, so it counts for at most 3 hours past the claim was taken), `release_at` (when the hive takes the claim back without a newer sign — the item's no-evidence window, `governor.claims.no_evidence_release_s` or `governor.claims.no_evidence_release_large_s` where its assigned task wears a large size label) and `text`.
The caption carries the same sentence in place of "work is about to start", for example *Claimed;
the holder is working: its last comment or commit the hive saw was 4m ago*.
Pull requests opened under the hive's own login that cross-reference the issue within the window count as a worker claim's pull-request output, while a bot comment still counts only as hive bookkeeping.
So does a task-lent pull request the duplicate-PR ledger records over the issue while its claim's holder works the item through the assigned task, whatever the bot authorship: the join is the assignment, and only a PR opened under the hive's own login after the claim was taken, and never one the hive's own client opened for its agents, is adopted ([#29473](https://github.com/hivecommons/hive/issues/29473)).
The hive reads a held issue for this every 5 minutes while the holder's session is on it, and for a person's claim as long as the claim stands.

`needs-decision-while-mechanical-fix-offered` counts pull requests that wait on a person's decision while workers are offered their red check or their conflict (simple workflow, `hub.simple_parked_fix`).
Such a row reads *PR in progress* or *PR waiting*, its hover says *A check is red.
The decision is deferred.*, and it asks nothing;
the payload names the job in `parked_fix` (`ci` or `rebase`).
The question is kept and the row asks it again once the head is green and up to date — unless the park is the hive's own and a green head answers the worker report underneath, in which case the hive takes its `needs-human` off and the pull request goes on without a person ([When a worker cannot act](../simple-workflow.md#when-a-worker-cannot-act)).
A conflict moves the row to its fixing stage first, where it is offered like any fixing pull request and is not counted here;
it re-parks with its question once the head is clean (hivecommons/hive#26482).
A security hand-off or an owner-only park is never drawn this way: it keeps asking.
See [Simple workflow](../simple-workflow.md#a-parked-pull-request-with-a-red-check-or-a-conflict).

**Who has a waiting pull request, and until when?**
A pull request that reads *PR waiting* (in progress, asking nobody, with nobody working on it) carries `pr_wait: {state, owner, for, deadline, then, overdue}`, and is always in one of six states (hivecommons/hive#27329, [#27710](https://github.com/hivecommons/hive/issues/27710)).
`offered`: a hive worker may take it now, or, for the hive's own draft, from `deadline` on (`hub.pr_wait_own_draft_idle`);
past its limit the row is handed out first — the lane carries it under the `offer_past_limit` priority reason, ahead of ordinary work with the starvation guard, whatever `hub.priority_items` says — and where no relay can be handed lane rework (the relay hand-out is on and none that can take rework is connected) it reads `stuck` with that reason instead.
`contributor-online` and `contributor-offline`: it waits for its author, and `deadline` is when the adoption clock runs out (`presence.adopt_at` where the adoption engine already runs one;
on a draft, the same `contributor_grace_online`, `adoption.after_offline` or `adoption.after_unregistered` counted from the draft's last update).
A head whose fix no worker may push waits for its author too: `for` says what they would have to do, and `deadline` is when the hive [carries it on](../simple-workflow.md#when-no-worker-may-push-the-fix-the-hive-carries-it-on) (`hub.pr_copy_after`).
`outside`: a bot's next run, or a step the hive already started, with `deadline` as the time the hive looks again (`hub.pr_wait_recheck`);
for a pull request a merged one replaced, the end of the grace window, when the hive closes it.
`hold`: a person held it, with no deadline.
`stuck`: the hive has no worker to hand this head to now — a head its workers keep failing on, between the rounds it is [offered again](../simple-workflow.md#a-pull-request-workers-cannot-move-is-retried-not-asked-about) (the hover says how often it failed and `then` says when the next round goes on;
where the retries are off, no takeover ends the wait), the hive's own draft past its idle limit whose worker turns are spent (offered again after the same pause where the retries are on, offered to no worker again on this head where they are off) or which a worker reported it cannot move (offered to no worker again on this head either way), a contributor's pull request whose adoption the engine holds (a maintainer-policy or fork hold), or a row on offer past its limit that no relay can be handed (a lane worker that polls the lane can still take it, and the offer returns when a relay connects);
it has no deadline, `for` carries the reason, and the row is counted **Stuck** (not while `decisions.one_rule.mode` is `off`).
A step still in flight on the hive's own draft past its idle limit reads `outside`, not overdue.
`then` says what the hive does at the deadline.
`pr-waiting-without-owner-or-deadline` in `consistency.by_rule` counts the rows in none of the six (`state` empty) and the rows still waiting more than 10 minutes past their deadline (`overdue`).
It must be zero;
a row counted here is one the hive should already have acted on.
Overdue is never a resting state ([#27710](https://github.com/hivecommons/hive/issues/27710)): a wait whose time has passed says the step that is due instead of the time — a takeover past its deadline reads that the hive takes it over on its next sweep, an offer past its limit reads that it is on offer now and is handed out first — and an `outside` recheck restates its time in the pass that reads it (the look runs in every pass), so no row rests on a time already past.
The one wait that may show a past time is the hive's own close of a replaced pull request, whose lateness the supersession sweep owns.
A contributor wait on a hive with adoption switched off has no deadline and is not counted.
The same holds for a contributor's draft where draft takeover is disabled by `hub.pr_wait_own_draft_idle: off` or, in detailed mode, `contribute.hive_authored_rework: false`, and for a person's or an owner's own pull request, which no automatic takeover touches (`then` says so) unless the repository opted into the [person takeover timer](https://github.com/hivecommons/hive/issues/19395), whose time it then names.
A pull request a repository workflow opened under an owner's login is not that owner's own ([#17450](https://github.com/hivecommons/hive/issues/17450)): the hive takes it over like a contributor's.

**What happens next, and is it moving?**
On a *PR in progress* row that asks nothing and is not on hold or blocked, `work.next` says what happens next and when, and the hover adds it as a sentence: *The hive takes it over in 3h if nothing is pushed.*, *The hive takes it over on its next sweep.*
(past its time: due, not overdue), *The hive looks at it again in 10m.*, *A hive worker takes it in 25m.*, *It is on offer to workers now and is handed out first.*
(past the offer limit: the lane leads with it, and the miss stays counted), *The hive does not take it over.*
A contributor's draft that a live session holds names its takeover time too.
`work.moving` is set on a row nobody holds whose checks or review are running on this head, or that was pushed in the last 2 hours: its Detailed row shows the dot, and in both views the hover opens *Moving: checks are running on this head.*
A draft's chevron stays *PR in progress* and shows the head's checks as a count (*PR in progress · 90/95*, `simple.checks`).

A pull request on which a worker found nothing to change, and whose checks all passed, is finished work: its caption reads *Nothing to change at this head, a worker reported;
every check on it passed, so it goes to review and then the merge gate*, the hive is its next mover and the Simple row reads *Review*.
A head held by a commit without its author's sign-off is the exception (hivecommons/hive#29175): green checks and a worker's "nothing to change" do not sign a commit off, so the caption keeps naming the unsigned commit and what its author does about it.
Before hivecommons/hive#27329 it read *waiting for a person to re-run or look at its CI* over a green head.

`awaits-operator-without-decision` counts rows whose own signals say the hive waits for an operator (the supersession sweep's record "held;
awaiting an operator decision", or a caption that says so) and that show neither *Needs decision* nor a hold.
It must be zero.
A pull request that a merged pull request replaced, and that the hive will not close on its own, always asks: the row asks for a decision with the question in plain words (*#N merged and closed the issue this pull request was for.
Close this one as replaced by #N?*)
and one button, **Close as superseded by #N**, whether it is a draft, red or conflicting;
`decision_needed` carries the same close as its lead option.
While a grace window counts down to the hive's own close the row asks nothing and its hover says when the hive closes it.
Before hivecommons/hive#27304 such a draft read *PR waiting* with nothing to press.

**What is it waiting for?**
The row says it as data, in `simple.wait`, `simple.wait_until` and `simple.wait_overdue`, which the server fills from `pr_wait` on every *PR waiting* row ([#27632](https://github.com/hivecommons/hive/issues/27632)).
`simple.wait` is a few words: *worker takes it*, *offered to a worker*, *hive takes it over from sam*, *hive re-runs its CI*, *CI is running again*, *dependabot's next run*, *hive closes it*, *on hold*, *stuck*, or *nobody has it* for a row in none of the six states;
it is never empty.
`simple.wait_until` is when that wait ends on its own, where the row names a time, and `simple.wait_overdue` says the time passed with the row still waiting;
a past time is never drawn as a promise — the row says the step that is due instead, and only the hive's own close of a replaced pull request shows a time that passed.
A bot's pull request that the simple workflow's lane offers to workers says so in its caption, its finisher reason and its hover, and no longer also says that the hive does not fix a bot's pull request.
The hover names the wait in full, from `work.waiting_for`: *Waiting for the author (sam) to mark this draft ready for review.*, *Waiting for sam's relay (online, 2 other pull requests also wait for it).*, *Waiting for sam's relay (offline, last seen 3h ago);
the hive takes it over in 1h30m if nothing is pushed.*, *Waiting for dependabot's next run: the hive does not push to a bot's pull request.*, *Waiting for the hive to close it in 5h, unless someone replies on it: #N merged and closed its issue.*
Where nothing recorded names it the hover keeps *Waiting for a worker: no one is working on this.*

**What did the hive just do by itself?**
A pull request row carries `auto_action: {kind, reason, text, checks, head, at, count, max}` for the newest step the hive took on the current head instead of asking a person.
`kind` is `rebase`, `ci-green`, `fix-lane`, `ci-rerun`, `takeover` (the hive offered a stuck pull request to another worker, or took it over) or `decided` (it took the step *Let hive decide* would have taken), `reason` is `auto-action:<kind>`, `text` is the sentence (*Hive: sent back to make CI green*, *Hive: re-ran CI*), and `checks` names the workflow runs of a `ci-rerun`.
`count` of `max` says how many send-backs the head has had before the owner is asked;
a re-run is bounded by GitHub's run attempt and carries neither.
The field is data only: no row draws it yet.

`ci-red-but-shown-past-pr` counts pull requests whose signals put them in *Review* or the *Merge queue* while a check on the same head is red: a worker's finding after its turns were spent, a park no fixer is offered, a hold.
The row never reads that way.
It reads *PR in progress* or *PR waiting* with the fact *red*, whatever the review said;
the verdict is kept for that head and the row reads it again once the head is green.
When such a row asks, because the workers' turns on the head are spent, the question opens with the red checks by name ("CI is red on this head (build-and-test, coverage and 3 more).
5 worker turns ended here without a new commit.
..."), and the comment the hive posts says the same.
On a base branch that requires no check by name the checks on the head are the whole of CI, so `ci_activity.state` is `failing` there, not `unknown`;
a merge policy's verdict (`tide`, `native-queue-policy`) and an advisory job that never gates a merge (listed in `ci_activity.checks_advisory`) do not make a head red (hivecommons/hive#27321).

**Is somebody on it?**
The lit *Claimed*, *PR in progress* and *Review* chevrons each answer it in both views.
In the Simple view, *· checking* takes precedence while the hive verifies the row.
A row on hold or blocked gives no work signal.
The Simple row's lit chevron looks the same on every row, whether or not somebody is on it ([#28323](https://github.com/hivecommons/hive/issues/28323)), and carries no dot, pause bars or other icon for it.
The face after its words says who is on it, or whom it waits for, with the badge of what they are, and the hover says which.
With nobody on it the chevron reads *PR waiting*, or, in Review, what the review did so far (*Review · 2/5*), never *waiting* ([#27631](https://github.com/hivecommons/hive/issues/27631)).
Only the chevron's words change: the stage is still *PR in progress* or *Review* in `simple.stage`, the filters, the sort order and the counts.
A screen reader hears *Working: …* or *Waiting: …* with the hover's line.
Where the server names nobody the chevron has no face.
The Detailed row carries a small still mark instead, always exactly one: a filled green dot or amber pause bars.
On *PR in progress* the dot means somebody is working on the item now: a live clanker or the hive's own agent holds the PR or the issue it closes, a contributor's relay is on its fix task, anybody holds a live claim in the claim ledger, or its human author pushed in the last 2 hours.
The pause bars mean nobody is, so a false "in progress" shows at a glance.
A row that is moving with nobody on it (`work.moving`) shows the dot too, and its hover opens with *Moving:* and why.
The chevron's hover opens with the chevron's words and then says it in one line: *Working on it now: sam (clanker), for 1h.*, *Waiting for a worker: no one is working on this.
Last push 27h ago.*, or *Waiting on sam (clanker): held for 35h with no push.*
for a worker that has moved nothing for 2 hours (`stageTrackerWorkIdleAfter`).
A draft says *Draft.*
first.
A reviewer does not count.
In the Detailed view a row whose CI or review is running lights that chevron instead of *PR in progress*;
a lit *CI* carries no mark.
The server decides (`work`, `stage_tracker_work.go`), and `consistency.by_rule` counts the non-draft rows nobody is on as `pr-in-progress-but-nobody-working`.

On *Claimed* the dot means the holder shows signs of work on the issue: a worker's heartbeat on it, or a comment or other activity since, or a claim taken, in the last 2 hours.
The pause bars (Detailed row) mean the claim is held and nothing has moved, which is how a stalled claim shows;
a person's claim is judged the same way here.
The Simple row's *Claimed* chevron says it in the hover.

On *Review* the dot means somebody is reviewing the pull request's current head now: a contributor's reviewer with a live review claim or heartbeat, the hive's own reviewer at work, or a person who left a review or a review comment on that head in the last 2 hours.
A review somebody has started on GitHub and not submitted cannot count: GitHub shows it to that person alone.
A claim on an earlier head does not count.
The hover says why nobody is: *No reviewer is on this.
Waiting for a free reviewer for 40m.*, *Reviewers will not take this head: check native-queue-policy is red.*, *Review is finished (5/5).
Waiting on your decision.*, *Review is finished (5/5).
Waiting for a merge train slot.*
(the Detailed row's hover only: the Simple row keeps that pull request at *Merge queue*, with the same sentence in that chevron's hover), *No reviewer is on this.
Reviewers start once CI reports.*, or, where this hive asks no reviewer, *No reviewer is on this.
A person must review it.*
A reviewer never makes *PR in progress* read as worked on.
The answer is `work.review`, and `consistency.by_rule` counts the rows at *Review* that ask no person and have no reviewer as `review-but-nobody-reviewing`.
`claimed-without-work-answer`, `pr-in-progress-without-work-answer` and `review-without-work-answer` count lit rows with no answer at all, and must be zero.

An issue whose listed items were all answered by merged pull requests, with none open, is not in progress, whatever its `stage/040` label says: it reads *Claimed* while somebody holds it, else *Actionable* with *You: decide*, because nobody has said what is left.

An issue the scanner lane withholds never reads *Triaged and eligible;
waiting for the scanner to pick it up*: it says *Withheld from agents* with what holds it and what releases it (a row that tells its own story, such as a paused one, says *Not on offer to workers* and why;
a covered row is not withheld — its *An open PR#N covers this issue* caption never promised a worker, so it keeps it).
`actionable-says-waiting-but-withheld` in the `consistency` block counts rows that break this.
When a worker says nothing is left of a [partly done issue](../simple-workflow.md#the-rest-of-a-partly-done-issue), the row shows that sentence in `answer`, with **Close** and **Say what is left** in `actions` — unless the hive closed the issue itself on that verified report (it does so in either workflow;
see [the simple workflow's account](../simple-workflow.md)), in which case the row leaves the ask and the close is on the issue.

### How you'll know it is your turn

A verified trusted-author security notice without the live blocking sentinel label is informational, not the reason a human must act.
Its tooltip says **Informational security notice (not a merge gate)**.
An independent reviewer decision retains its quoted question with reviewer provenance.
A login mentioned in that question is not an assignment or exclusive authority;
neither that suggestion nor the PR author's identity supplies a decision owner.
A real blocking sentinel label still names its security gate, even when a reviewer question also exists.

The hive often parks work on a person: a decision asked at **045** / **085**, a PR at **090** ready for a human merge, an approval the hive's GitHub App cannot give (`needs-human`, `unauthorized`), or a contributor who has gone offline past their grace so the operator is the fallback.
Those waits used to look like any other row ("PR in progress");
nothing added them up and nothing said so.
Four surfaces now read one server block, `/api/stage-tracker` → `your_turn` (`count`, `items[{repo, number, type, kind, since, who}]`;
also published under the compatible alias `waiting_on_human`, never a second computation), so a human wait is never silent:

- **Overview tile.** The hive-wide **Your turn** tile sits outside the repository-scoped equation. It shows the block's count and opens the same list as the pill, badge and chip.
- **Sidebar.**
  A second, orange badge on **Hive activity monitor** carries the Your turn count (the grey badge stays the row count).
  Its tooltip lists the five longest waits with what each needs and how long it has waited.
  Hidden at zero.
  Click the orange badge to open **Your turn**, or the monitor link to keep your current filters.
- **Topbar.**
  A **Your turn · N** pill sits beside **Health**, hidden at zero.
  Click it to land on the activity monitor with the **Your turn** filter applied;
  `?filter=waiting-on-you` on the dashboard URL does the same (for links from chat or a notification).
  The Overview tile, the sidebar badge and the activity monitor chip read the same count and open the same list ([#24141](https://github.com/hivecommons/hive/issues/24141)).
- **Toast.**
  When the count rises between two polls, one in-app toast says **N items need your decision — #15312, #15433 …** with a **Show** action that applies the filter.
  At most one toast per ten minutes;
  none in kiosk mode.

`kind` is one of `needs-decision` (045 / 085 or the `needs-decision` modifier), `ready-for-human-merge` (090), `approve-needed` (`needs-human` / `unauthorized`), `returned-to-contributor-offline` (071 / 072 once the author's grace has elapsed and their presence is offline or unknown;
`returned-to-contributor` when it has elapsed while the author is online — `who` is then the contributor, the operator being their fallback;
inside the grace the row waits on its author and is not counted unless the your-turn decision puts it on you), `triage` (015, waiting for a maintainer's triage), `other-human-wait` (any other row a person must move: an issue filed for help, a level-gate label, a hive hold, or a 071 / 072 PR inside the grace that the your-turn decision puts on you, such as a sentinel flag or a stale PR to close or take over).
`who` is `operator` for everything the signed-in operator / maintainers must do themselves.
Rows on **hold**, advisories, standing meta issues (a bot Dependency Dashboard or the Hive Advisory Report, the rows the monitor never draws), and decided rows are not counted: hold is the operator's own choice, an advisory asks for nothing, a Dependency Dashboard is a control panel even when a triage bot labelled it `needs-human`, and a decided row is the hive's to act on next.
A PR can still carry a human gate when it is nested under a listed issue;
an issue merely mirroring that PR's stage does not count it a second time.
The **Your turn** toolbar chip filters on `waiting_on_you` / `wait_kind`.
The sub-filters narrow by `wait_kind`: **Decisions** (`needs-decision`), **Triage** (`triage`), **Review & merge** (`ready-for-human-merge`, `re-review-requested`, `approve-needed`), and **Release to agent** (`returned-to-contributor`, `returned-to-contributor-offline`).
Other human waits remain under **All**.

The **Your turn** count is not the Overview card's **Needs a person** group.
The card group is the Overview's equation term — a partition of every open item that includes bands the tracker set does not use as wait kinds (Admit, Check if finished, Yours to close, Other reason, No rule matched) and excludes waits the tracker does count (a contributor offline past their grace is *Blocked* on the card).
The two are labelled differently on purpose;
the card group's rule says so, and only the tracker's `your_turn` set feeds the four surfaces above.

### Filters, sorting and pagination

Filters run on the cached browser payload and persist across reloads.
The page number is kept only with your place: a reload of the tab, including one Safari does by itself to free memory, returns to the row you were reading, or to the nearest one still listed;
when none of the remembered rows is on the page the reload lands on, the head of the monitor is shown and other pages are not searched;
the place itself — the remembered rows, their height on screen and the page number — is kept per tab in `sessionStorage` (`hive.tracker.place`) ([#27352](https://github.com/hivecommons/hive/issues/27352)).
Away from the monitor the same store keeps the page's scroll position and the section it is in, so any reload — the browser's own, a restart or a new version — lands where you were reading, in the same section at the same scroll position, held there until the page is populated or you scroll (a section your experience level or skin hides stays hidden, and the page returns to its stored distance from the top instead);
the stored place wins over the section in the address, which is the last section clicked in the sidebar ([#27645](https://github.com/hivecommons/hive/issues/27645)).
They choose among the rows and never add one (the line over a pull request group is a heading, like the merge train's, so a group counts its issues;
when a filter matches only some, only those are drawn and the line ends *· showing 3*): a pull request drawn on its issue's row is matched there, so a search for its number, its label or its author shows that row.
Different filters combine with AND, and every number on a chip is the rows it would show with the other filters as they are:

- **Stage chips**: *Open · Actionable · Claimed · PR in progress · CI · Review · Merge queue · Needs decision · On hold*, in both views.
  They read the stage the server resolved for the row (`simple`), the one a Simple row lights, not the raw `stage/NNN` label, which can lag.
  Every row is in exactly one: *On hold* first, then *Needs decision*, then its chevron.
  Two chips show both stages.
  A Detailed row draws more than one signal and can light another chevron;
  the chips still go by the resolved stage.
  An older saved filter or link that named a `stage/NNN` label uses the matching chip.

- Kind, **Repo**, **Author type** (a person, a contributor's clanker or the hive), **Filed by** (one login) and search (`#number`, number or title substring, including covering PRs).
  Each **Repo** option shows the rows it would draw under the other filters in force — `hivecommons/forager (12)`, `All repos (37)` — so a project's figure moves with the kind tabs, search, Since, Author, Decisions and the label / stage / Your turn chips, and holds still when the Repo filter itself is what changed;
  a repository with nothing matching still lists, at `(0)`.
- **Since**: any;
  opened in the last hour/day/week (the issue, or a pull request on its row, by the date it was opened);
  older than one hour/day/week (the age at the end of the row: an issue from when it was opened, a pull request from its first commit);
  in stage over one hour/day (time in the current stage);
  or past that stage's configured dwell.
  Stalled items always qualify.
  An item with no readable timestamp for the chosen basis is excluded.
- **Needs attention**: a row that needs your decision, has a drawn health modifier or is at a human-gated stage.
  The header counts the same rows.
  Deferred merge-gate pills do not qualify;
  a handled regression alone does not qualify.
- **Your turn**: only rows the server flagged `waiting_on_you` (see *How you'll know it is your turn* above), optionally narrowed by the sub-filters the chip shows: **All · Decisions · Triage · Review & merge · Release to agent**.
- **Decisions**: *Awaiting my decision* is a row that asks for a decision and has no earlier answer still being carried out; one whose answer failed or got stuck asks again.
- Label chips, described below, alphabetical and case-insensitive.
  Chips within one family OR;
  families AND.
  The **blocked** chip reads the row, not the raw GitHub label: it lists the rows that say *blocked*.
  An issue that keeps the label while its row shows *Claimed*, *CI* or *On hold* is not among them.
  The former 🙋 **Needs human** chip is retired;
  a stored filter or an old `am.needsHuman=1` link migrates to **Your turn**.

**+N more** opens *All labels*: a type-to-filter box with the count and **Clear** beside it, the stage chips under **Stages**, and every label with its count under **Labels**.
Labels that share a prefix (`kind/`, `size/`) are drawn as one group, alphabetical, and the rest come last under *Other*;
a long name is shortened and shows in full on hover.
Selected labels are promoted into the visible row.
**Clear filters** appears whenever the view is narrowed.

**On a phone** (the `.modal-sheet` tier: ≤640px wide, or a coarse pointer up to 820px) the toolbar and label chips are not drawn above the list.
The sticky bar carries a compact filter row instead — *All / PRs / Issues*, *⚠ Needs attention*, *👤 Your turn* (with its count) and **⋯ Filters** — beside the Merged pill, so the first row starts within about 100px of the section header.
Below 480px those chips wrap into two tap-height rows with the Merged odometer at the end of the second, so every facet and the full merged count stay on screen instead of scrolling sideways behind a ~100px window.
Below 480px those chips wrap into two tap-height rows with the Merged odometer at the end of the second, so every facet and the full merged count stay on screen instead of scrolling sideways behind a ~100px window.
**⋯ Filters** opens a full-screen sheet holding the complete toolbar (Repo, search, Since, Author, Decisions, Sort, Group, Per page, sound) and the label chips;
its badge counts the filters set in the sheet.
Filters apply as you change them and stay applied when the sheet closes (**Done**, ✕, Esc or the backdrop).
Beneath the compact bar, a sticky count line ("⚠ N in your turn · M need attention") toggles the *Your turn* filter;
it is drawn only while at least one row is in your turn or needs attention, so the sticky stack is bar → count line → rows.
**On a landscape phone** (coarse pointer, ≤1024px wide and ≤500px tall) the same compact bar is used, the column header is hidden so the sticky stack is the bar alone, and merge banners are capped to one with a *+N more* pill.
Desktop layout is unchanged.

Default sort is furthest along first;
covered issues rank by their furthest-along PR.
Within each column, attention rows precede plain rows, then held/draft rows and PRs standing for closed issues.
Within a tier, longest waiting comes first, then repository and number.
The same ordering applies to nested PRs and the server payload, so chat `/prs` and the hub agree on desktop — with one exception: a genuinely New row (000-new, carrying the payload `new` block) leads the browser board in both directions instead of sorting by its Open-column anchor (see the *New row* section below), while the server payload still orders strictly by stage, so chat `/prs` and any payload-order consumer list an unstaged PR last.
**Phones are the exception:** at phone widths the *Furthest along* and *Longest waiting* sorts make the attention tier the top-level group — every row that needs a person sits above the rest, ahead of the stage column, while held/draft rows still sink to the bottom — so the hub order on a phone differs from the payload;
*Newest* and *Number* are unchanged.
The `attentionFirst` filter field (default on) drives this and has no toolbar control yet.
`deferred_modifiers` never promote a row.

**Starred rows come first in every order.**
Rows you starred with ☆ lead the list, in the chosen order, and the rest follow in the same order.
It moves on the click, and it works with filters set.
A merge train, or the issues that share one pull request, moves as a whole when any member is starred.
A starred row on hold moves up too, ahead of every row that is not starred;
among the starred rows *Oldest first* and *Most progressed first* still put it last.
When the row leaves the screen on its way up, a toast says so and **Show** goes to it.
In the Detailed view, a page split by workflow model shows the starred rows' sections first.
A star that could not be saved shows as ⚠ on the row, with the reason in its hover; press it to try again.
The mark goes at the next refresh when the hive turns out to have the star.
Only your own stars count, not the other reasons a row wears the **priority** chip.
With **Group** on, starred rows lead inside their group.
The TV display, a shared screen, ignores stars.

**Most progressed first** in the Sort menu orders both views by the stage the row resolved to (the chevron the Simple view lights), latest first: Merge queue, Review, CI, PR in progress, Claimed, Actionable, Open.
Within a stage the oldest comes first, and in the merge queue the place in the train decides.
A merge train, or the pull requests queued for one base refresh, stays one block, front first, at its most progressed member.
The arrow flips it to least progressed first;
rows on hold are last either way.
The choice is kept per browser like the rest of the toolbar.

**Sort** also offers longest waiting (tier, then wait), newest and number (no tiers).
**Sort by a column:** click any column header — *Open*, *Actionable*, *Claimed*, *PR in progress*, *CI*, *Review*, *Merge queue*, or a bound workflow model's own column — or pick it under **Column** in the Sort menu.
Rows currently at that column come first (attention first, then longest on that step);
every other row follows in furthest-along order.
The first click sorts descending (↓, longest on step first);
clicking the same header again flips to ascending (↑, shortest first).
Clicking **since** sorts by longest waiting and toggles the same way.
The sorted header is bold with its arrow, and headers are keyboard-reachable (Enter/Space).
The arrow reverses column/age/repo/number keys, never attention tiers: “Attention-first within each column;
arrow flips age order.”
(the tooltip describes the desktop rule;
on a phone the tier leads the column).
Pages offer **25 / 50 / 100** rows (default 50) and **Prev / Next**, with counts above and below.

### Stage age, modifiers and motion

The right-hand `since` is time at the current stage, red when stalled.
Plain Open adds *Open · since 3d* (hours below two days), using `stage_since` or the item's opening time;
a fallback tooltip says “(opened)”.
Past `STAGE_TRACKER_OPEN_STALE_DAYS` (2), Open takes a subtle red tint.

A hold-class label (`hold`, `do-not-merge*`, `hive-pause/<id>`) wins over other signals: **Open · hold**, no age.
Held issues are not parked for decision;
reconciliation removes an existing 045 ([#13012](https://github.com/hivecommons/hive/issues/13012)).

An Open blocked item reads **Open · blocked · since 7h** with a yellow ⛔.
Unlike a hold, it retains age so a stale blocker stands out ([#14194](https://github.com/hivecommons/hive/issues/14194)).
The tooltip names `blocked_on`, or says “carries the blocked label”.
If held and blocked, hold wins.

A draft PR (GitHub draft bit or `do-not-merge/work-in-progress`) reads **Draft · since 18h**, with a muted ✎ and `draft` chip.
It never turns stale: review/merge lanes skip it until the author marks it ready.
Hold or blocked still wins, with draft in the chip's `+N` ([#14572](https://github.com/hivecommons/hive/issues/14572)).

An Open issue waiting on a maintainer's triage reads **Triage needed · since 28m** — the `needs-triage` chip, or a 000-new row the reporter-trust gate holds (`new.next_mover: maintainer`, triage gate *next*) before the awaiting label has landed;
the server stamps the `needs-triage` modifier on such a row so the chevron word, the chip and the inline **Accept triage** lead are the same as the label case ([#15437](https://github.com/hivecommons/hive/issues/15437) read *New · since 28m* with the ask only in the caption).
The caption is exactly **Triage needed — accept or close** on every held row (015 and 000-new alike — the 015 lane reason `triage needed: carries needs-triage` is not appended, so the row does not say *triage* three times);
the chevron hover keeps the next-mover / next-pass narration and the gate list.

At most one health chip sits over the strip's cap, with `+N` for the rest: `stalled`, `regressed`, `hold`, `needs-triage` (“triage needed”), `needs-rebase`, `blocked` or `draft`.
**needs rebase** shows only while GitHub's merge state for the current head agrees with the `needs-rebase` label: `dirty`, `behind`, or no answer yet.
Prow sets and clears that label, the hive writes neither;
once GitHub reports the head mergeable, a label that is still there draws no pill and moves to `stale_labels` ([#26485](https://github.com/hivecommons/hive/issues/26485)).
At 015 the chevron already names triage;
before claim, a lingering `needs-triage` can be a chip (010/017/045).
At 020+ it is stale and omitted from chip/stage text: `stale_labels` supplies a muted *Stale label* tooltip until the sweep removes it ([#14586](https://github.com/hivecommons/hive/issues/14586)).
The sweep removes it once;
if anything puts it back, the hive leaves it on that issue and the tooltip stays ([#18387](https://github.com/hivecommons/hive/issues/18387)).

A genuine backward hop sets `regressed`;
the first forward hop clears it.
Lapsed claims 020→010, 030↔020 flicker and 040→010 after a partial merge are not regressions.
A regression parked on a person is red.
Otherwise it is a muted dashed **stage reset** — **stage reset by push** when a new head caused the fall ([#17335](https://github.com/hivecommons/hive/issues/17335)) — yields to other modifiers and does not enter **Needs attention**: “the hive is handling it — no action needed;
clears on the next forward step.”
See [The regressed marker](../labels-and-control-signals/stage-labels.md#the-regressed-marker-when-it-is-set-when-it-clears).

The reason, actor, nudges, repository, flags and recent stage hops live on the `#N` tooltip (the PR link for a nested row).
Titles wrap before their column edges and show full text on hover.
Hairlines and whole-row hover keep the chip and age attached to the right row ([#14640](https://github.com/hivecommons/hive/issues/14640)).
Passed/upcoming chevrons, kind/author icons, chips and `since` have no separate hover text.

`stageTrackerMotion()` distinguishes steady, active and needs-human stages:

| Motion | Stages |
| --- | --- |
| Static | Open, held, 010, 020, human-authored 030/040, merged and unknown stages. |
| Active pulse | Hive/contributor-agent 030/040; 050, 060, 070, 074, 080, 095 and 100. |
| Needs-human breathe | 015, 045, 071, 072, 085, 090, or a displayed stalled/blocked/needs-human/needs-decision/needs-triage modifier. |

Reduced-motion preferences disable animation; needs-human remains steadily red. Icons do not rotate. Movement animation and the newer working cues have their own settings/reference below.

**On a phone** (≤640px, or a touch screen up to 820px) the eight chevrons do not fit a row, so each row shows a single **progress pill** in their place — `Step 7/8 · Merge queue · 2h`: the lit chevron's position counted as drawn (CI and Review are two steps;
a nested PR row counts only its own PR columns), its word and the time on step.
The pill takes the strip's colour: amber for a steady or working stage, green once merged, the amber→red needs-human tint when a person must move.
The sticky column header is hidden with the strip.
Tapping the pill opens the full chevron strip, the `since` age, the current-stage caption and the lit chevron's hover text in a full-screen sheet (✕, Esc or *Close*);
the strip scrolls sideways inside the sheet if it has to.
When a row moves between refreshes the pill flashes once instead of the chevron-to-chevron movement animation.
At 1280 and in phone landscape wider than 820px the strip is drawn exactly as before ([#17160](https://github.com/hivecommons/hive/issues/17160)).

Phone rows are laid out as **cards** of about 90px: ☐ and ⋯ sit in the card's top-right corner instead of the left gutter;
the head wraps its parts — kind icon, repo chip, `#ref` and a title clamped to two lines, then the covering PR on one line when an issue row names one (a PR-only row's PR text hangs beside its icon and chip), then any chips or lead action on a line of their own, which shortens the title to one line;
the pill follows, stopping short of the tools column;
the current-stage caption keeps its lead clause on one line.
The muted *no linked issue* placeholder is not drawn.
A row is two lines below 480px: the head (kind icon, repo chip, `#ref` and a one-line title that taps open in place) and one action line (progress pill, age, the gate's verbs and the kebab);
a row parked on a person keeps its one-line reason under them.
The claim and person chips and the event/current-stage captions live in the pill and kebab sheets on a phone, and the shared-PR connector line is not drawn.
A row is two lines below 480px: the head (kind icon, repo chip, `#ref` and a one-line title that taps open in place) and one action line (progress pill, age, the gate's verbs and the kebab);
a row parked on a person keeps its one-line reason under them.
The claim and person chips and the event/current-stage captions live in the pill and kebab sheets on a phone, and the shared-PR connector line is not drawn.
The pill sheet carries the full title, the full needs-human note and the full caption, so nothing a card clips is lost.
The density acceptance fixture at 390×844 must keep the median row at or under 96px with at least six rows per screen ([#17161](https://github.com/hivecommons/hive/issues/17161)).

### Payload freshness and stage-engine reference

The view is fed by `GET /api/stage-tracker`.
Without a stage or journal entry an item is in the Open column;
a not-yet-placed item can read **New** as described [below](#new-row-000-new-the-pre-stage-state).
Scanner buckets can place unlabeled claimed→020, in-progress→030 and covered→040 work.

**updated Ns ago** is the age of the data on screen.
When a read fails, or an answer cannot be drawn, the line reads **not updating: retrying · data from Ns ago** instead, with the reason in its hover;
the page asks again after 2, 4, 8 and then every 15 seconds, and at once when the event stream comes back.
After a restart on another build it reloads itself.
A row that cannot be drawn is shown plain (number, title, stage) and logged in the browser console;
the other rows are not held up by it.
After a reload the tab draws the board it kept for at most five minutes, until the first answer.
A list less than half as long as the one on screen, from a hive that is still starting, is held back for one minute.
While the hive restarts, the upgrade animation in the top bar runs, with the attempt count in its hover, and the page keeps what it shows.
It reloads once when another build is served.
A block with a Reload button appears only when the page could not load for five minutes, or its script cannot run.
The spoke rebuilds at most every `dashboard.stage_tracker.cache_ttl_s` (default `governor.eval_interval_s`) from its existing snapshot and sends an `ETag`.
The browser polls every 30 seconds;
unchanged data can return 304.
These requests do not reach GitHub (`/api/gh-rate-limits` records `dashboard:stage-tracker` with no charge).

**Row freshness** depends on when the hive last read each fact.
Under `dashboard.stage_tracker.freshness` the default limits are 15 minutes for the open state, labels and head (`open_state_m`), 10 for running CI (`ci_state_m`), 60 for a review still owed (`review_state_m`) and 30 for an active claim (`claim_state_m`).
A reading that comes with the listing (the open state, and running CI, an owed review or a claim the hive has no separate reading of) is never out of date before the next listing had time to replace it: the governor's interval, or the measured time between listings when that is longer (counted up to 30 minutes), plus 15 minutes for the listing itself.
Set a limit to `-1` to disable that age check.
A completed check or review stays valid for its head.
When a webhook prompts the hive to reread the item, that reading refreshes its open state, labels and head.

**After a restart** the monitor shows the board as it last was.
The hive saves it to its data volume (`/data/activity-monitor-board.json`) at most every 10 seconds (`dashboard.stage_tracker.board_save_interval_s`), with the time each fact was read.
The limits above apply to that true age, so after a short restart nearly every row shows its status at once.
A row that named a connected worker (one fixing or reviewing it, and the issue it closes or that waits for it) is not saved, because the new process has heard from no worker yet.
A row past a limit, or not on the saved board, reads "checking" and is read from GitHub again right away, 4 at a time (`dashboard.stage_tracker.restart_refresh_parallel`): the most urgent first.
The merge queue goes with the rows that wait for you, then Review, then CI, then the rest, and a read the hive's own budget guards hold back is asked for again.
This does not wait for the first listing, which takes minutes.
Each row is replaced on its own when its data arrives: a webhook, its own re-read, or its repository's part of the listing.
Until then it stays as restored, carries `restored_from`, and its hover says when it was last read, unless the row asks something, is held or is blocked ([#28250](https://github.com/hivecommons/hive/issues/28250)).
A pull request a listing names keeps its restored status until its checks are read, unless its head, title, labels or draft state changed.
An issue shows its pull request's state as soon as every open one of its pull requests was read, unless the issue asks something itself or its own facts are past their limit.
A press on a saved row's button is decided on what GitHub says then, and the hive itself acts on no saved row.
Without a usable saved board, or when all of it is past the limits, one line above the table in place of the health counts says "The hive restarted at HH:MM and is reading the board again.";
rows not read yet then carry `unread`, show their stage alone and offer no decision.
Agents show what the agent manager reports, independent of that first pass.

### Monitor controls and detailed reference

#### Pop out, full screen and display (⧉ / ⛶ / 📺 on the card header)

Three buttons sit beside the ⚙ gear on the card header for working with the monitor on its own ([#15829](https://github.com/hivecommons/hive/issues/15829)):

- **⧉ Pop out** opens the dashboard in a new browser window named `hive-activity-monitor` (1600×900 by default;
  drag it to another monitor).
  The window loads `?popout=1#section-activity-monitor-section`: no sidebar, topbar, notices, chat or other sections — just the tracker filling the viewport, with live updates, toasts, sounds, the Merged bee and the ⚙ settings all working.
  It uses the same saved sign-in as the main window, so there is no second login;
  its title is `Hive · Activity Monitor · <hive id>`;
  and reloading it keeps the layout because the flag lives in the URL.
  The small **⤶ Return to dashboard** pill brings the main window forward and closes the pop-out (a tab you opened by hand on that URL navigates back to the full dashboard instead).
  If the browser blocks the popup, a toast says so — allow pop-ups for the dashboard's origin and try again.
- **⛶ Full screen** puts the page into the browser's full-screen mode with the same tracker-only layout;
  the button reads **⛶ Exit full screen** while active, and **Esc** leaves as usual.
  With focus inside the monitor (or anywhere in a pop-out) the **f** key toggles it too;
  it is ignored while typing in a field or with a modifier held.
- **📺 Display** reloads the page with `?display=1` added (any other query, such as `am.*` or `theme`, is kept): the same tracker-only layout as a wall view for an attended screen ([#15925](https://github.com/hivecommons/hive/issues/15925)).
  The cursor stays and sound keeps your setting, but the row ⋯ and select tools, the right-click menu, the selection bar and the decision actions are hidden — a wall offers no actions.
  It is presentation only: it grants nothing, and the server still authorizes every request with your own sign-in.
  **Esc** (outside browser full screen) or **d** leaves;
  **d** with focus in the monitor also enters.
  Esc closes an open popover or dialog first (the merged and queue popovers, the settings and labels dialogs, any confirmation) and leaves only on a bare page, so a session-only `am.*` edit is never dropped by dismissing a popover.
  Display mode never requests full screen or a wake lock and never writes the theme or layout to local storage.
  With `?kiosk=1` present, kiosk wins and 📺 is hidden.

Neither mode changes any saved preference.
Kiosk mode (`?kiosk=1`, [Streaming the activity monitor](../streaming-the-activity-monitor.md)) is the unattended cousin of pop-out: same layout, no cursor, no controls.
It opens in *Most progressed first* unless the address names a sort (`am.sort`), and it does not change the filter saved in the browser.

#### URL views (`am.*`)

`am.*` query parameters describe a filter, so a link reproduces the same view in a fresh browser profile ([#15924](https://github.com/hivecommons/hive/issues/15924)): `am.kind` (`pr`/`issue`), `am.repo`, `am.q`, `am.stages` (comma-separated chip names, such as `Claimed,CI`), `am.labels` (comma-separated), `am.attention=1`, `am.age`, `am.author`, `am.acted`, `am.sort`, `am.col` (the column for `am.sort=column`: a stage number, `ci`, `review`, or `wf:<name>@<version>:<index>`), `am.dir` (`asc`) and `am.group` (`repo`).
For example `?am.kind=pr&am.repo=hivecommons/hive&am.group=repo`.
Unknown values fall back to the default.
When any `am.*` parameter is present it wins over the saved filter, and changes in that tab stay in the tab — nothing is written to local storage, so two screens on one profile cannot overwrite each other.
Without `am.*` the saved filter works as before.
Your turn stays on `?filter=waiting-on-you` (the URL keeps its historical name;
an old `am.needsHuman=1` link migrates to the Your turn filter, and `am.onHold=1` to the *On hold* chip).
A link describes a view;
it does not grant access.
Details: [Streaming the activity monitor](../streaming-the-activity-monitor.md#display-mode-and-url-views).

#### Filter chips (Your turn / stages / labels)

The label row under the toolbar starts with the **Your turn** chip (and its sub-filters, see above), the nine stage chips, then one chip per label the listed items carry (never a raw `stage/NNN` label).
**Your turn** keeps the rows the server flagged `waiting_on_you` — the same set the pill, the badge and the Overview tile count.
The former 🙋 **Needs human** chip, a close-but-different stage/modifier rule, is retired into it ([#24141](https://github.com/hivecommons/hive/issues/24141)).

**One state, one phrase.**
*Needs human* is the only wording for "blocked on a person, not on an agent", in the row badge, tooltips, these docs and the API.
Besides the stages and pills above, the server (not a label anyone applies) marks these rows from data the hive already holds, each with the reason in one short line (`needs_human_why: {source, reason}`, and `needs_human: true`):

| `source` | Row | Example reason |
|---|---|---|
| `blocked-on-owner` | A `blocked` issue whose blocker is a person's action (`<!-- hive:blocked-on kind=owner-action reason="..." -->`, which the contributor relay posts only for the reports that keep the `blocked` path — a hive-step ask, or one standing beside a pull request — since a checkable non-reference blocked verdict that names no PR or issue is now held instead: the relay writes the `hold` label and a held-wait note for it, [#29179](https://github.com/hivecommons/hive/issues/29179)); the blocked sweep keeps the label — unless the reason names one of the hive's own automatic steps (a re-run, an update from base, opening the PR for a pushed branch, a re-offer), which the sweep takes itself and lifts the block with a note ([#27719](https://github.com/hivecommons/hive/issues/27719)) | needs an owner action: grant the hub app contents:write on another repository |
| `ci-reporting-stalled` | A PR GitHub still shows with a blocking check unfinished after its Actions job finished, confirmed past the propagation grace on the row's head (the your-turn decision `ci_reporting_stalled`). The row keeps its CI-pending stage and shows the whole reason, rerun command included. On the hive's own (App-authored) PRs the hive asks for one re-run of that job itself and the PR is not in Your turn while that is pending — a person sees it only when the re-run cannot be made or did not help, or while CI pressure parks the repo ([#29015](https://github.com/hivecommons/hive/issues/29015)); on everybody else's PR the hive re-runs nothing. A new head or a verdict without the stall clears it | GitHub still shows check 'Runtime contract' running though its job finished (run 45586913599, attempt 1). Look at the run (link), then re-run that job: gh run rerun 45586913599 --job 139110732147 -R owner/repo. |
| `hive-fix-stalled` | A hive-authored PR stalled at 070 that nothing in the hive is moving (the your-turn decision `hive_pr_fix_stalled`). The row keeps 070; its next move is a person's instead of "the hive re-kicks it on its next cycle", and it is in Your turn. It clears on the first refresh after the stalled label goes (a new head, a comment, a review or a person's answer), CI starts, a fix is dispatched, a lane claims it or an agent picks it up; a new head drops it from the row at once. A stalled 070 hive PR whose red is deferred to an open `[shared-ci]` incident or to external CI is left out: it is not in Your turn, its finisher is elsewhere, and its next move is nobody's with the reason "Red because of shared-CI incident #N; it moves on once the incident closes" until the incident closes, or, for external CI, "Red on checks an agent traced to an upstream repository; it waits on the upstream fix, and a re-run of the check or a new head clears the deferral" until a push, a newly failing check or a re-run clears it (past the stale period such a PR keeps the stale safety net instead) | Stalled at 070 fixing, and nothing in the hive is moving it: request changes or reply `/hive decision <instruction>` to send it to its author agent, or fix, merge or close it yourself |
| `decision-pending` | A decision was requested and not answered (045 / 085, `needs-decision`, the `decision-needed` gate label) | the decision's own question |
| `level-gate` | A PR held for a maintainer by the ACMM level gate (the `ready-for-review` gate label) | held for a maintainer by the level gate; review it, then remove the label |
| `hive-hold` | A hold the hive placed itself (a hold a person set is their own pause and stays *On hold*) | the hold's own pill text |
| `needs-approval` | The hive bot lacks a permission, or a human must merge (`unauthorized`, 090) | needs approval: a maintainer merges it |
| `filed-for-help` | An actionable issue carrying `<!-- hive:filed-for-help <agent> -->` when `project.filed_for_help_release_after` is unset and no other eligible claimer (no contributor lane and no other issue-claiming agent) exists on the hive | filed by scanner without --claim, so scanner may not work on it, and no other agent in this hive takes issues like this — let scanner work on it, or set Release filed-for-help issues after (Settings → Labels) |
| `issue-churn` | An actionable issue the contributor queue withholds for `issue_churn` (several pull requests already merged or closed on it); the your-turn decision reads the same ladder refusal, so the row is the maintainer's turn and offers Close or Give it back to agents ([#26501](https://github.com/hivecommons/hive/issues/26501)) | the churn detail, e.g. *An issue with 3 merged and 1 closed PRs needs a maintainer to say what is left* |
| `triage`, `author`, `needs-human` | Triage needed (015), a PR waiting on its human author, the `needs-human` marker | waiting for a maintainer's triage |

When other eligible claimers exist (another issue-claiming agent, outside contributors, or `project.filed_for_help_release_after` configured), a `<!-- hive:filed-for-help <agent> -->` marker is **not** a human wait ([#21571](https://github.com/hivecommons/hive/issues/21571)): the filing agent will not be handed the issue back immediately, but other agents or contributors may claim it (see [hive-open-issue](../hive-open-issue.md)), so the row keeps no `needs_human` or `waiting_on_you` and its Actionable tooltip reads *filed by \<agent\>, which will not be handed it back;
other agents may claim it*.
With a release wait set it says when instead: *filed by \<agent\>;
other agents may claim it, and \<agent\> may too from \<time\>*, then that the wait has passed ([#24141](https://github.com/hivecommons/hive/issues/24141)).
When no release duration is set and no other eligible claimer exists on the hive ([#23540](https://github.com/hivecommons/hive/issues/23540)), the row surfaces as `needs_human_why.source = filed-for-help` with `waiting_on_you` so it reaches the owner's turn list instead of reading *waiting for the scanner to pick it up*.

Such a row opens the decision popover like any other person's wait ([#24141](https://github.com/hivecommons/hive/issues/24141)): why Hive is waiting, the filer's name from the marker, and **Let \<agent\> work on this** as the row's lead button when the filer's own lane could then claim the issue (it is not offered when it could not, since releasing would change nothing).
The action posts a note naming you on the issue and removes the marker;
the row drops its wait at once and the action shows in the row's history.
A PR the filer opened against such an issue, parked at 085 with a `filed-for-help:` reason, offers the same action for that issue;
the merge gate lets the PR through on its next pass.
That park exists only while someone else has taken the issue — a claim, an assignment, or another open pull request for it (a draft included) — so with no other taker the merge gates release the PR on their own without an owner's approve, and when GitHub cannot be read, nothing merges on that pass;
a pull request naming several such issues stays parked while any one of them is taken, and a hold or blocked label on a marked issue still parks it ([#26992](https://github.com/hivecommons/hive/issues/26992));
the claim Hive keeps for the parked PR itself, after a relay finished the issue with that PR, is not another taker;
a person's approve on the PR's current head also releases it ([#27011](https://github.com/hivecommons/hive/pull/27011));
while the park stands, the Simple view's lit chevron names it: *Review · filed for help*.
The ⋯ menu's **Release such issues after a wait…** opens Settings → Labels at **Release filed-for-help issues after**, the hive-wide alternative.
Selecting several such rows offers **Let filers work on these (N)** in the selection bar and the bulk ⋯ menu, only when every selected row offers its own release: one confirm lists each issue and its filer, then each row is released by its own request, as on one row ([#25437](https://github.com/hivecommons/hive/issues/25437)).

An Open issue in this state reads **Needs human** in the Open column (never *Open · since 4h*), its later stages are drawn as not applicable instead of a stalled strip, and the reason is the row's visible *Needs human: …* line.
An issue at 010 waiting on a person also reads **Needs human** on its lit chevron rather than **Actionable**.
A PR keeps its real stage chevron;
the reason line and the **Your turn** filter cover it.
Every such row is also on the Your turn list.

It is **not** `hold`, `stalled`, `blocked`, a handled regression, a `040` issue an open PR covers, or a PR the hive will merge itself — those are the hive's (or nobody's) to move.
**On hold** is the separate chip for rows a maintainer paused on purpose with a hold label;
a held row never counts as Needs human.
The payload's `needs_human` / `on_hold` totals and the page's filters use the server's ownership decision (`ownership.your_turn`) when present.
The Go fallback (`stageTrackerNeedsHuman`) also uses current-head CI and recorded answers to exclude work already carried by the hive or author.
The page's legacy stage/modifier fallback (`stageTrackerItemNeedsHuman`) can differ for rows without ownership.
An outstanding rework request, an unanswered review question, or a separate human gate retains its normal wait.
An owner-authored PR with its author's recorded approval decision waits for a second trusted account for up to three days, then returns to the operator's turn asking for one, since nothing notifies that account.
The opt-in delegate can default-approve a verified `requires_human` head after a recorded approval by someone other than the PR's author answers the review's question, subject to its other eligibility gates — never on a PR the owner authored, where the second trusted account's approval stays a person's.
The **Your turn** chip is a separate, server-decided set ([#15008](https://github.com/hivecommons/hive/issues/15008), [#24141](https://github.com/hivecommons/hive/issues/24141)).

Hover a chip for a one-line explanation. Label chips AND with the Your turn and stage chips.

#### Repo chip

Each row carries a small monospace chip before the number naming the repository it belongs to (`dibs #456`, `hive #13524`);
the chip is tinted per repository from a fixed palette so one repo always looks the same, the configured primary repo is shown muted, and the full `owner/repo` is in the tooltip.
Linked PR sub-rows carry the same chip.
Clicking a chip sets the **Repo** filter to that repository (click it again, or pick "All repos", to clear).

By default the chip appears only when the list spans more than one repository;
the ⚙ settings modal's **Repositories** section offers **Show repo chip: always / only when multiple repos / never** (stored under `hive.tracker.repochip`).

#### Group

The **Group** control next to **Sort** switches between **None** (one flat list, the default), **Repo** and **Contributor**.
Grouped by repo, rows sit under a sticky header per repository showing the `owner/repo`, its row count, how many of those rows need attention, and a mini distribution of rows across the pipeline columns;
the primary repo's group comes first, then groups by row count.
The chosen **Sort** still orders rows within each group.

A header's chevron collapses that group to its header alone;
collapsed groups are remembered across reloads (`hive.tracker.group.collapsed`), as is the Group choice itself (`hive.tracker.group`), which is also available in the settings modal.
Group headers are keyed by repo (by `@login` under **Contributor**) so a refresh keeps them in place while rows move, and a header leaves only after the last row in its group has played its exit animation.

Grouped by **Contributor**, rows sit under one header per person: a PR's author, an issue's covering PR author, else the issue's claim holder, else whoever filed it.
The header carries the person's `@login` and one muted chip with their row count, nothing else;
the breakdown is the header's hover card.

#### Per-person clanker counts

Hovering a person's icon (a PR's author icon, or the holder icon on a *Claimed* chevron) shows their counts without adding anything to the row: `@login's clanker — backend · model (agent name)` and two lines, *This week* (the trailing seven days) and *All on record*, each with issues filed, PRs opened, PRs merged and claims.
A person with no registered clanker (no contributor-hub registration and no clanker author or claim on their items) reads `@login — no registered clanker; their own counts`.
The card is the icon's native tooltip, so it uses the existing tooltip styling and never shifts the layout;
a person the payload has no entry for keeps the icon's previous hover text.

The counts are the `people` block of `GET /api/stage-tracker`, keyed by lower-case login and built with the rest of the payload from what the spoke already holds, so they cost no GitHub call: open issues and PRs by author, live claims by claim holder (a PR's own author is not counted again as its claimant), merges from the durable merged ledger by PR author, and the backend, model and agent from the newest of the person's open PRs that carries a `— hive:` attribution trailer.
*All on record* therefore means every open item and live claim plus the merged ledger's 90-day retention, not a person's whole GitHub history;
merged PRs count toward *PRs opened* only there, since the ledger does not record when they were opened.

#### Sounds

The 🔇/🔊 chip at the right end of the toolbar turns on two optional, browser-made sounds: a "bug zapper" that plays when a pull request already on the list merges while you have the page open (never on first load, never for issues, once per pull request, at most two zaps per refresh, silent while the tab is hidden), and a short bee-like buzz when an issue or pull request first appears on the list (never on first load, once per item, at most two buzzes per refresh, same hidden-tab rule).

Both are off by default and remembered per browser;
switching them on plays each sound once so you know what to listen for.
They fire for every repo the hive governs — there is no primary-repo scoping in the detection.
Browsers only let a page make sound after you have clicked or pressed a key on it, and that permission does not survive a reload — including the dashboard's own automatic reload when a new hive version is published.

If sound is on but the browser is still holding the audio engine back, the 🔊 chip turns amber (hover it for the reason) and, once per page load, a toast offers an **Enable sounds** button;
pressing it, or any click or key press on the page, releases the engine and the chip returns to normal.
A zap or buzz that fell in that window is skipped (the toast says so) rather than queued to burst out later.

#### Sound settings (⚙ on the card header)

The gear on the Hive activity monitor card opens an in-app settings modal with a **Play sounds** master toggle (the same preference as the toolbar chip), a **Volume** slider (0–100, applied to the built-in sounds and to your own files alike, remembered per browser), and one row per event — **Open sound** (a new issue or pull request appears) and **Merge sound** (a pull request merges).

Each row shows what currently plays ("Built-in (bee buzz)" / "Built-in (zapper)" or your file's name), a **▶ Play** preview (the button reads *Playing…* while the sound runs;
if the browser refuses to start audio, a toast says so rather than failing silently), a **Choose WAV…** picker that accepts `.wav` or any other audio your browser can decode (up to 4 MB;
larger files are refused with a toast), and **Reset to built-in**.

Uploaded files are kept in this browser only (IndexedDB) and decoded with the Web Audio API;
if a stored file cannot be decoded the built-in sound plays instead and the row says so.
**▶ Play both** auditions the merge sound followed by the open sound.
Previews start the browser's audio engine and schedule their sound inside the click itself (Safari only unlocks audio for work done synchronously in a user gesture) and otherwise wait for the engine to report it is running (about a second at most), so they work in Safari and on a page that has never made a sound;
an automatic zap or buzz on an engine the browser still holds back waits only briefly and otherwise skips rather than queueing up to burst out on your next click, and the next click or key press re-arms it.

#### Movement animation (⚙ on the card header)

When a refresh moves an item's lit chevron to a different column — forward (advance) or backward (regress) — the row plays a short, subtle three-beat sequence so the eye can see where it went: first the chevron it is *leaving* flashes the active highlight twice (two ~140 ms pulses with a short gap), then the chosen effect travels from that chevron to the new one, and finally the new chevron lands lit — the whole sequence takes about a second.

Pick the travel effect in the same settings modal, under **Movement animation** below the sound settings: **None**, **A Sliding puck** (a highlight glides from the old chevron to the new one and settles), **B Ripple** (each chevron between old and new lights in turn), **C Ghost crossfade** (the old highlight fades out while the new one fades in with a slight slide), **D Comet** (a streak with a bright head travels the strip and lands on the destination), **E Destination bump** (the destination chevron scales briefly with a fading direction arrow), or **F Colour wash** (default — a tinted sweep flows across the intermediate chevrons).

Each option has a *Preview* button that plays the full flash → move → land sequence on a sample row inside the dialog.
The choice is remembered per browser (`localStorage` key `hiveStageTrackerMotion`).
Items that stay put never move, and a row that only changes position because another row came or went does not animate either: rows are compared by identity (repository, kind and number), not by position.
A row that arrives fades in over `--ham-move-enter-ms` and takes one soft amber background flash that fades over `--ham-row-flash-ms` (900 ms, a single fade, never a strobe).
A row that leaves the list (merged, closed, or no longer on the board) is first held in place with a muted tint for `--ham-row-hold-ms` (600 ms) so it is seen going, then collapses and fades out over `--ham-move-exit-ms`;
a row that comes back during its hold replaces its held copy and is drawn as an arrival, never twice.
Each transition also carries a visually hidden word for screen readers (*new* or *removed*) for as long as the tint shows, so colour is never the only signal.
Nothing animates on first load, on a hidden tab, or when the view itself changes (a filter, sort, page or grouping change redraws at once), and at most twelve rows animate per refresh (a refresh that turns over more rows than that redraws at once).

The list is reconciled row by row on every refresh rather than rebuilt, so a move keeps playing while the hive keeps publishing.
When the operating system asks for reduced motion (`prefers-reduced-motion: reduce`), every style falls back to a single soft flash followed by a plain crossfade, regardless of the setting, and rows that arrive or leave do not animate at all: an arriving row shows a static amber tint for the flash span and then settles, and a departing row is held with its static muted tint for `--ham-row-hold-ms` and then removed without a collapse or fade.
**None** disables the flash, the effect, the row fades, the arrival flash and the departure hold entirely (rows appear and disappear at once).

Durations, the flash timing (`--ham-move-flash-ms`, `--ham-move-flash-gap-ms`, `--ham-move-flash-count`) and tints come from the `--ham-move-*` tokens in `tokens.css`;
the arrival flash and the departure hold are `--ham-row-flash-ms` and `--ham-row-hold-ms` in the same file (mirrored in the hub's copy and by `STAGE_TRACKER_ROW_FLASH_MS` / `STAGE_TRACKER_ROW_HOLD_MS` in `tracker-motion.js`).

#### Sentinel alert

A pull request the suspicious-activity sentinel flagged — it wears the `sentinel-alert` label (`sentinel.label`), or the review evidence bundle for its current head records sentinel findings — carries `sentinel_alert: true` in the tracker payload (with `sentinel_findings` and a short `sentinel_reason` when the bundle has them);
a webhook label change flips it live.
**A sentinel alert is a gate, not a stage** (owner decision 2026-11-08, [#17327](https://github.com/hivecommons/hive/issues/17327)): the column is the PR's real progress (CI, Review, or Merge queue once checks are green and the verdict approves) and the alert rides along as a pill.
The lit chevron never names the alert ([#17470](https://github.com/hivecommons/hive/issues/17470) — *Held · sentinel · confirm intent* and *Sentinel alert · needs human* are gone): a green, reviewed, flagged PR stands at `090` in the **Merge queue** column with its own column word and the amber `ham-human-gated` marker, never *Queued for merge*;
a PR still running CI lights CI the same way.
The row shows the alert as one danger-tinted **Sentinel** badge in its badge position, ahead of `needs rebase` / `regressed` / `stalled`, whether or not a gate pill renders;
the trusted-author notice is the same badge with an info tint, and screen readers hear *Sentinel notice*.
The alert is also a reason of the row's one **👤 Needs human** gate pill, which does not repeat the word while the badge is drawn;
its hover carries the sentinel reason and its verb is **Confirm safe** (**Let hive decide** is left off the pill while the alert is open — it only records the hive's view, and the row menu keeps it;
see *Settling a human gate*);
a `hold` / `do-not-merge*` label is the `hold` reason of the same pill, with the holder and reason from the hold data.
Before the merge gate the badge is held back with the other merge-gate pills (see *Pills before the merge gate*), and a gate pill that renders there names `sentinel` itself, while `sentinel_alert` stays truthful in the payload.

The tooltip reads "Sentinel flagged security-relevant changes at `<sha7>`: `<reason>`" (a generic description stands in when the bundle has no reason).
An issue carried by one flagged PR carries the gate pill too, and a nested PR sub-row carries its own.
The *Decide…* dialogs for a flagged PR open with a ⚠ line per flagged PR naming the sentinel reason, and *Approve* is styled as a dangerous action.

The payload also carries `sentinel_details`: one entry per finding with its `rule` (`sensitive_path`, `permission_escalation`, `ci_gate_weakening`, …), `summary`, the flagged `paths` (sorted, at most 10 per finding) and `more_paths` for any cut.
The *Let hive decide* dialog's ▼ Details and the **Sentinel** badge's tooltip list them under the sentinel line — `· sensitive_path: .github/workflows/release.yml (+N more)` — so the person can see *which* files tripped the sentinel, not just how many;
`/api/sentinel` serves the same `findings` per row, and the hive's "reviewed, intended" decision comment on a trusted author's flagged PR names the same files after the reason.
The findings come from the head's review evidence bundle or the sweep's own record;
nothing is re-fetched from GitHub.

**Confirm safe** on the gate pill is the alert's own answer: it posts the person's confirmation as a comment (`<!-- hive:sentinel-confirmed -->`, their words after it) and then removes the `sentinel-alert` label (`POST …/items/{number}/sentinel-confirm`, audited as `repo_item_sentinel_confirm`).
A person's *Approve* through the decision dialog **is** also the human review the alert asked for: it removes the `sentinel-alert` label when present and records a `sentinel_acknowledged` human action keyed to the head in the review evidence bundle, so a bundle-only alert (findings but no label — hivecommons/crux#30) clears too;
the payload then reads `sentinel_alert: false` with `sentinel_reason` suffixed `— acknowledged by @login`, the findings stay on record, and a new head starts over.

The delegated *Let hive decide* path never clears it.
Hovering the lit chevron of a parked row names the parking stage itself (`Needs human decision`) when it sits in the Merge queue column, and *· needs a person: <question>* on the lit CI / Review track (only on a row that wears no Needs human pill, since the pill already names the person) when the head is not merge-ready ([#17453](https://github.com/hivecommons/hive/issues/17453));
`Next move` follows the real stage (human at 085 and at a held 090, hive at 080).
A held row's stage never advances the merge: the lanes and the dashboard's one-click shortcuts check the gate itself, so a parked PR never merges unattended.
The gate pill and the chip update in place on refresh (keyed reconcile, no flash).

#### Settling a human gate

Every row a person must settle carries exactly **one** control for it ([#17470](https://github.com/hivecommons/hive/issues/17470);
owner, 2026-11-10: "I don't see a consistent way to settle each of these using the UI"): a segmented pill, `[👤 Needs human] [verb] [verb] [verb] [… more]`, in the row's pill strip.
The status segment's word never varies and its accessible name is always "Needs human".
*Why* — `review`, `decision`, `hold`, comma-separated when they stack — rides `data-ham-gate-reasons`, the hover (one line per reason, plus the finisher's line) and the decision popover;
a sentinel alert is named by the row's own **Sentinel** badge.
The segment carries the reviewer's question or the sentinel rule as its hover (and, when the row carries a decision, the decision popover on click;
the question also stays in the expander line).
The verbs are fixed per reason, so the same reason always offers the same answers;
stacked reasons union their verbs, de-duplicated, and every row draws them in one order whatever its reasons ([#26485](https://github.com/hivecommons/hive/issues/26485)): **Approve and let hive merge** / **Merge PR…**, **Approve**, **Confirm safe**, **Release hold**, **Request changes…**, **Let hive decide**, **Decide…**;
at most three are visible with the rest behind a `…` menu (the same popover pattern as the row's ⋯ menu);
on the stacked head (≤ 1100px) and the phone card the status folds to its icon and only the first verb stays inline, the rest behind the `…`, so the pill is one line and leaves the title its room.
"Needs human" is never a chevron word: the lit chevron is the row's real stage with the amber `ham-human-gated` outline as the bar's only cue.
`needs-human` and `needs-decision` never draw a chip at all — the one pill is their only rendering — and the `hold` chip steps aside when the pill renders;
the **Sentinel** badge, `↻ N` retry and the notes button stay separate.

| Reason | Set by | Verbs | What gets posted |
|---|---|---|---|
| `merge` | ready for human merge (090 or a manual-merge rule: `human_merge_reason` / `manual_merge`), with no sentinel alert, hold or question in front of it; on an issue row, its covering PR's | **Approve and let hive merge** (**Merge PR…** when the hive refuses to queue the PR) · **Request changes…** · **Let hive decide** · **Decide…** | The merge verbs post the server's own merge option for the row; the others as below. Where the hive cannot carry a direction to the author, Request changes… and Decide… are greyed with the reason. |
| `review` | the review verdict requires a human on this head (`review_activity.state: human_decision`) **and** the hive parks the PR on it (085 / `needs-decision` / ready for human merge) | **Approve** · **Request changes…** · **Let hive decide** | Approve posts `/lgtm` + `/approve` on the current head (`…/items/{n}/decision`, `approve`); Request changes opens a modal whose text is posted as `/hive decision <text>` (`decision: direction`), the author agent pushes a new head; Let hive decide records a `/hive decision` under the hive's policy. |
| `decision` | `stage/085-needs-decision` on a PR, `045` on an issue, or a `needs-decision` / `needs-human` modifier; `needs_human` alone only on a parked row; and, when none of those set it, the ownership fallback ([#26500](https://github.com/hivecommons/hive/issues/26500)): a row the your-turn decision marks `your_turn`, or one whose `decision_needed` already has an enabled option, keeps the reason — so at least the **Decide…** control — and a row that says a person is needed never renders control-less. A row whose ask has its own pill (an unauthorized step, a structured blocker, a nothing-to-change withhold whose wait names the hive's CI re-run) keeps that pill instead | **Approve as-is** (PR rows; *Approve* when stacked with `review`) · **Let hive decide** · **Decide…** | Decide opens a modal with the question pre-filled; the answer is posted as `/hive decision <text>`; Approve as-is is the GitHub approval of the head as it stands; Let hive decide as above. An issue with no PR offers Decide… and Let hive decide only. |
| `sentinel` | the `sentinel-alert` label or blocking findings on this head (`sentinel_alert`, not the trusted-author notice) | **Confirm safe** | Confirm safe comments `<!-- hive:sentinel-confirmed -->` with the person's words and removes the sentinel label (`POST …/items/{n}/sentinel-confirm`, audited `repo_item_sentinel_confirm`). **Let hive decide** is left off the pill while the alert is open: it only records the hive's view, and the approval it would give is deferred until a person clears the label. The row menu keeps it and says so. |
| `hold` | a `hold` / `do-not-merge*` label (`hold`, `modifiers: hold`) | **Release hold** · **Let hive decide** | Release hold removes the label (`POST …/items/{n}/hold`). For a PR, the request includes `{"held": false, "type": "pr", "head": "<displayed head SHA>"}`; a missing or changed head returns `409` while a hold label is present, so refresh and review before retrying. Issue releases do not require a head. Let hive decide as above. |

Every verb runs `runRowAction` — the row menu's own path: the in-app confirm or prompt modal (never a native dialog), the result toast saying what was posted, the acting row — and the pill reads **settling…** (dashed outline, verbs disabled) until the next snapshot re-renders the row.
A verb the viewer cannot run is greyed with the reason, never hidden — except the approval and the merges a red or inconclusive head must not offer at all.
The review verdict's own question is not a second reason: a `requires_human` verdict on a 085 PR reads `review` alone, with the **Sentinel** badge beside it when the sentinel also flags it.

**The pill and its verbs read one rule** ([#18769](https://github.com/hivecommons/hive/issues/18769)).
A row once showed a *Needs human · review* pill with **Approve**, **Request changes…** and **Let hive decide** while the click answered *nothing to act on — #18667 is not waiting on that decision*: the pill read the cached reviewer verdict for the head, the action read whether the hive had parked the PR on a person, and a verdict never changes for a head, so the pill outlived the approval that answered it.
Now both come from the same predicate, stated by the server per row as `human_gate` (`reasons`, `actions`, `answered`, `waiting_on`) and applied by the page to the rows it draws:

| Row state | Pill (hover names the reason) | Verbs offered |
|---|---|---|
| Parked at 085 on the reviewer's sign-off question | **Needs human** (review) | Approve · Request changes… · Let hive decide |
| Parked at 085 / 045, or wearing `needs-decision` | **Needs human** (decision) | Approve as-is (PR rows) · Let hive decide · Decide… |
| `needs-human` label on a PR the hive has not parked | **Needs human** (decision) | Decide… only |
| Sentinel alert on a PR that is not parked | **Needs human**, beside the **Sentinel** badge | Confirm safe only |
| Hold on a PR that is not parked | **Needs human** (hold) | Release hold only |
| Ready for human merge (090) | **Needs human** (merge) | Approve and let hive merge · Request changes… · Let hive decide · Decide… |
| Ready for human merge (090) with a sentinel alert or hold | reasons stacked as before | every verb of those reasons; no Let hive decide beside an open alert |
| CI red on the head (`human_gate.ci` `red`, a check actually failing) | the row's reasons as before | no **Approve as-is**, no merge; **Let hive decide** reads **Ask author to fix CI**, names the failing check, and posts one instruction to make the checks pass |
| CI inconclusive on the head (`human_gate.ci` `inconclusive`, no verdict) | the row's reasons as before | no **Approve as-is**, no merge; **Let hive decide** stays, because nothing is failing and there is nothing to repair |
| Sign-off question answered — a person approved the head, the PR left 085 | no gate pill; a passive **Approved by @login · waiting on …** pill (*No decision pending · waiting on …* when the lane recorded no approver) | none |
| Triage needed, or a human author's turn (`needs_human` with no park) | no gate pill; the row's lead (**Accept triage**, **Adopt**) | the lead only |

**Let hive decide**, **Approve** and **Approve as-is** are drawn only where the action has a decision to act on (a parked PR, an issue's one parked PR, an issue parked at 045, or an issue with several open PRs for *Let hive decide*);
a hold or sentinel pill on a row that is not parked keeps only its own answer.
The reviewer's `requires_human` verdict lights `review` only while the hive parks the PR on it;
afterwards the Review track reads *signed off* only when a GitHub Approve review on the head answered it, *approved by &lt;login&gt;*
for a dashboard approval, *answered by policy* when the owner-delegate policy answered it, and *decision answered* when the row does not say how;
never *needs owner sign-off*.
`human_gate.answered_via` (`review`, `dashboard`, `policy`) carries which.

When no decision is pending the row names what it actually waits on (`human_gate.waiting_on`), the first that applies: a merge conflict with the base;
the author's turn;
required checks failing (named);
required checks **stuck** (named);
required checks not reported (named);
CI running (*n/m*);
the review re-run on the new head;
the merge queue.
A required check that has been queued or in progress longer than `HIVE_TRACKER_CHECK_STUCK_AFTER` (default two hours — well past the slowest pipeline) is **stuck**, not running: the CI track reads *CI 67/69 · 'PR Type', 'PR Issue' stuck* (*13 running · 2 stuck (…)* while other checks still move), its hover says nothing finishes a stuck check on its own, and when every pending check is stuck the track stops pulsing.
A check of a confirmed CI reporting stall — its Actions job finished while the check still reads unfinished — is stuck at once, however long it has read pending: the hover names the check and says who re-runs its job, the hive on its own pull requests and a person on everybody else's ([#29015](https://github.com/hivecommons/hive/issues/29015)).
A check that finished as **skipped** or **neutral** (a deploy job whose own `if:` leaves it out on pull requests) is finished, not pending: the merge gate does not block on it, so it counts toward the passed tally (*CI 2/2 passed*) and is never called stuck;
its hover names it as skipped.
A verb clicked from a stale view — the row re-rendered between the paint and the click — answers *nothing to act on — #N is waiting on required checks stuck: PR Type, PR Issue* and the tracker re-reads the server at once so the row drops the verb.

**No approval on a head whose CI is red** (`human_gate.ci`).
A row reading *CI 73/77 · 4 failing* used to offer **Approve as-is** beside a vague **Let hive decide**, two answers that contradict the row and each other.
The head's CI now decides what the verbs are: `green` keeps the full set (Approve as-is, the merges, Let hive decide as the merge decision);
`red` and `inconclusive` (the checks reported no verdict) drop the approval and every merge.
Only `red` turns the delegate verb into **Ask author to fix CI**, the one thing *let hive decide* does there: it posts a single instruction to make the checks pass, naming the failing check, and nothing else.
A head whose checks all passed but whose required set the hive has not read reads `inconclusive`, so it is never a nudge: there is nothing for an author to fix.
A **sentinel hold** is a maintainer confirmation, so the person's answer is **Confirm safe** and the menu's delegate verb stays **Let hive decide** on any head;
on a red head its consequence and the confirm dialog still say CI is red and name the failing check ([#24344](https://github.com/hivecommons/hive/issues/24344)).
The same matrix narrows `decision_needed.options` (the popover, the `⋯` menu) and the activity-detail widget's letter affordances (`a` and `m` hidden, `l` reads the nudge only on a red head);
the widget row carries the state as `ci` and the alert as `sentinelAlert`.
A row parked for another reason (a decision, a quorum, a hold review) keeps the rest of its present verbs;
a `hold` row keeps **Release hold**.
CI that is merely `running` is not a failure: the mid-flight rule below disables the decision verbs with its own reason.

**No decision on a head that is still being checked** ([#18889](https://github.com/hivecommons/hive/issues/18889)).
A decision is a call on the head as it stands, so while the **current** head's CI is running (queued, running, or required checks not yet reported), its review is queued or in progress, or the CI / review on file belong to an earlier head (a push restarted both), the row carries `mid_flight` (`{kind, text, head, park?}`;
`kind` is `ci-running`, `review-in-progress` or `head-moved`).
Then **Decide…**, **Approve as-is**, **Let hive decide** and *Give direction…* stay on the pill and the menu but are **disabled with the reason** (*Waiting on CI running 2/5: the decision opens when CI and review finish on the current head*), and the pill says it in words (*waiting on CI running 2/5*).
A park recorded for an earlier head does not count: the old park's pill stays, nothing on it is live until the new head has been checked.
*Release hold*, *Confirm safe* and the close options are unaffected (a person may always close a PR).
Checks stuck far past a normal run do not hold the row (they will not finish on their own, and the person may have to act).
`park` is, when a person was asked for a decision, the plain reason the hive parked the PR (*it links no issue, so the hive cannot tell which claim it fulfils and does not trust its author yet*), so the row says why it is parked at all instead of a bare *decision*.

**Why a PR with no linked issue reads "Needs human" with the decision reason.**
`needs-decision` on a PR has three sources: the 085 stage itself (the lane parked it;
its reason is the lane reason, e.g. `contributor-lane:no-linked-issue`, a trust-family reason for a contributor PR whose claim the hive cannot match to an issue);
the `pr-needs-decision` label;
and, for a 085 PR whose chevron is its real stage (CI / Review) because its head is not merge-ready yet, the pill the tracker adds back so the ask stays visible (`stageTrackerApplyPersonActsOnPRPill`, [#17453](https://github.com/hivecommons/hive/issues/17453)).
None of them looks at the Prow label path: a repo without Prow gets the same park.
The ask is real, but it cannot be answered until CI and review finish, which is what `mid_flight` now says on the row.

A **secondary row of a shared PR** — an issue drawn under another listed issue's row because one PR closes both ([#17333](https://github.com/hivecommons/hive/issues/17333)) — never renders a gate pill or an amber chevron of its own;
its *decision pending on #N* chip is a link that scrolls to and focuses the row that carries the gate.

#### Unauthorized pill

A pull request the hive cannot move because its GitHub App lacks a permission for the next step — it wears `hive:unauthorized` ([#14589](https://github.com/hivecommons/hive/issues/14589));
first case: approving held `action_required` workflow runs needs `actions: write` — carries the `unauthorized` modifier in the tracker payload, drawn in the far-right pill column exactly like `stalled` / `hold` / `draft` but muted (dashed, `--text-muted`), never red: it is nothing wrong, just a step only a person may take.

It counts under **Needs attention**.
Before the merge gate only the held-workflow-runs step shows (see *Pills before the merge gate*).
Its tooltip (payload `unauthorized`) names the missing permission and the human step;
on the **Needs human decision** lane the caption reads **Awaiting human: approve workflow runs** (payload `unauthorized_step`, from the `unauthorized:<step>` stage reason) and the row lights its real stage — the CI / Review track, amber-marked — with the `unauthorized` pill carrying the step ([#16524](https://github.com/hivecommons/hive/issues/16524), [#17453](https://github.com/hivecommons/hive/issues/17453)).
The pill, label and payload fields clear themselves in the tick the step is no longer needed.

#### Merge train

**Early view of the trains.** Each PR row of `GET /api/stage-tracker` also
carries `head_overlap` once its head has been compared with the other open
heads (`auto_merge.pr_overlap.*`,
[#26250](https://github.com/hivecommons/hive/issues/26250)): the pull
requests it overlaps with and at which level — `conflict` where a trial
merge on the hive's local mirror measured it, each relation carrying
`measured` to say which levels are git's answer and which are estimates
([#26264](https://github.com/hivecommons/hive/issues/26264)) — the overlap
group those relations form, and which merge will force it to
rebase. A PR short of the merge queue wears a muted chip for it — **overlap
group · 3 PRs**, or **overlaps #12, #15** when no relation groups it
yet — whose hover is the server's one line ("overlaps #12, #15;
in an overlap group of 3 PRs; merging #12 will require this PR to
rebase"). A PR that already rides a merge train, or carries the planner's
overlap hint, keeps the queue's own words for the same collision
([#26260](https://github.com/hivecommons/hive/issues/26260)). A train
member's row also carries `head_overlap.handout`
([#26263](https://github.com/hivecommons/hive/issues/26263)): whether it is
the front, whether its base is its only problem (`base_only`), how many pull
requests outside trains wait (`outside_waiting`), why it is not handed out now
(`waiting`), `no_rebase`, `starved`, and the line to show (`note`). The
monitor does not draw the hand-out fields yet; they are in the payload.

Which pull requests travel together, and the files they share, are on the
merge train header and its hover. What overlaps cost, measured on the merged
pull requests, is a line in
[Throughput](overview-and-metrics.md#throughput). See
[hive-merge.md](../hive-merge.md#merge-trains-seen-early-every-open-head-compared).

**The base refresh is a step of the merge train, not a second queue.** Its
compact gold header and
original thin rail annotate actual train members without changing their
CI/review stages. Before pagination, complete issue/PR row units form a contiguous
block at the first train member's position: the recorded front is first,
then waiters in durable ticket FIFO. Nonmember units retain their relative order.
Related PRs stay with their issue; nested train members follow FIFO while
nonmember siblings retain their relative order. Explicit ticket positions remain
the authority when one issue contains non-adjacent tickets. Adjacent members share
one header and a continuous connector through expanded captions, row padding and
nested PR spacing. An unrelated row or child ends the rail rather than acquiring
misleading membership. A missing, closed or stale front is never synthesized as a
verified owner; recorded/unverified metadata remains explicit.
A lone ticket draws no header: one owner (or one waiter) holds the base refresh
alone, so its row comment carries the role and verification state and
the header's count and front only appear once two recorded tickets share the base.
A refreshed owner is the usual lone ticket — `update-branch` moves its head, so the
ticket reads *Recorded first for the base refresh · ticket issued for an earlier head ·
re-checked on <sha>* until it merges or is released; that is expected, not a dropped
batch. The row never says *preparation* or *unverified* — those are the scheduler's
words, kept in the data ([#17335](https://github.com/hivecommons/hive/issues/17335)).

When several approved PRs to the same base touch the same files, the automerge lanes merge them one at a time ([#15117](https://github.com/hivecommons/hive/issues/15117)).
On a base `auto_merge.train_pull_request` serves, the ready PRs of a lane are one train even when they share no file.
The tracker renders every train contiguously, in merge order, with a thin left rail linking the rows and a header chip `merge train · 4 PRs · 1st: #15074` led by the queue icon — the glyph is an inline-SVG merge sign — an up arrow with a lane curving in from the lower right, the W4-1 road sign (14px, currentColor, hover *Merge queue*;
[#17459](https://github.com/hivecommons/hive/issues/17459)), the same icon the **Merge queue** column header and its chevrons wear;
overlapping files are listed beside it.
Pill wording per state is the PR's place in the queue (the owner's words — `front` and `queued-behind` appear nowhere a person reads): the head reads "Queued for merge · 1st of 4 · ~13m" (its own soak left plus the next pass);
the others "Queued for merge · 2nd of 4 · ~4m", "Queued for merge · 3rd of 4", … (`1st 2nd 3rd 4th … 11th 12th 13th 21st`, always with the queue length, countdown to its turn);
when the page draws more than one train each queue word ends with its train's tag — "Queued for merge · 1st of 2 · train main.go" (the first overlapping file's basename, else the head `#N`) — and the hover leads *Train of 2 PRs overlapping main.go;
merges after #15567.*, so two "1st"s on one page tell apart (one train → no tag);
the header and every member row of a train share one rail accent (`.ham-train-k0…k3`, cycling in page order);
once the front merged and the hive is rebasing a conflicting sibling, "Rebasing · attempt 1/2";
when the loop guard (`auto_merge.merge_train.max_rebase_attempts`) is spent, "Needs human decision · rebase failed twice" at stage/085 with the decision option "Rebase, then merge as maintainer".
Beside the rail, each member row also wears a small state chip with its train state in plain words — `merge train · front`, `merge train · rebase possible`, `merge train · rebasing`, `merge train · rebase failed · needs a person` — from one phrase table keyed by `merge_train.state` (a state a person must resolve draws in the error colour);
the chip is visible text with no hover of its own, the queue pill's hover already lists the PRs ahead and the overlapping files.
Rows the lane holds out of the train — a duplicate, a claim conflict, an admitted candidate waiting for a seat — ride no rail and wear no state chip: the gate pill, the claim-conflict caption and the overlap badge already say those states in words.

The tooltip lists the PRs ahead and the overlapping files.
Waiting siblings are never red, never `needs human`;
a `needs-rebase` label on one is reported under `stale_labels`, the train repairs it.
Each item carries `merge_gate.state` (`queued-behind` / `rebasing` / `rebase-exhausted` / `front`, with an honest `reason` such as `behind #15074 in merge train (3rd of 4, overlapping files: stage_tracker.go, index.html)`) and `merge_train{id, state, front, position, size, attempt, max_attempts, overlap_files, ahead, members}`;
the id is `<base>#<front>` and `members` is the whole roster in merge order.

**The header counts the rows under it.**
A member drawn as a sub-row of its linked issue (`nested_under`) still sits in the train run — the issue row rides its open PR's train, in that PR's merge order, and wears the rail — so a train of three is three rows under one header whether or not its PRs have issues.
When the page does not carry every member, the header says where the rest are and names them — `merge train · 1 of 3 PRs here · 1st: #15425 · on another page: #15529 · hidden by the filter: #15530` (`not in this payload: #N` for one the server no longer lists) — never a bare "not in this view" (owner: *what does 'not in this view' mean?*)
and never `3 PRs` over one row (hive's v5#15425 did, with #15529 and #15530 drawn under their issues).
`size` / `members` count only the PRs in the merge queue in this payload, never the planner's wider grouping (hive's own header once read `2 of 9 PRs here · not in this view: 7 more` where the seven were PRs still at CI / Review).
The header's hover says the mechanics: the members touch the same files, so they merge one at a time in order, and each is rebased onto the base only after the PR ahead merges;
a member's own hover adds its slot, *Position: 3rd of 4 · after #15085 merges*.
No member on the page, no header.

**Who rides.**
A PR the lane leaves to a person is not a train member and never its head: an author below the lane's trust (`untrusted-author-role`, `contributor-lane:no-linked-issue`, …), the title/label human-merge rule, a human-merge path, a merge GitHub refused for review, and every other `human_merge_reason` code except the catch-all `policy`.
The lane's verdict is remembered per lane and head (`noteMergeTrainOutcome`) in the sweep memory every lane engine over the GitHub client shares, so the long-lived loop and the per-minute one-shot sweep plan the same train (projectbluefin utah-packages#1222 flipped between 080 and 090 while only one of them knew the verdict);
a new head starts clean.
A head the lane last saw unable to merge on its own (red required check, terminal hold, permanent refusal) stays a member but never fronts.

**PRs under repair leave the train.**
A PR somebody is fixing is not a train member either: the planner (`mergeTrainUnderRepair`) skips a PR at 070 fixing, 071 needs-author, 072 returned-to-contributor or 085 needs-decision (label or stage store), and the tracker (`stageTrackerTrainUnderRepair`) drops one whose stage says so (074 adopted-by-hive included) or whose `reason` is a red required check (`required-check-failing:` / `check-failing:` / `ci-red`) — hive's own #15405 once led a header as `merge train · 2 PRs · 1st: #15405` while its own chevron read *Fixing* (a maintainer had just requested changes).
The dropped row carries `left_train: {why, note}` and no `merge_train`: no ordinal, no rail, and its hover ends with the one muted line *Merge train: left the merge train while being fixed;
rejoins when green*.
The survivors close ranks — `size`, `position`, `front`, `ahead`, `members` are recomputed, and the next in line fronts when the front itself left — and a train left with one member is no train: no header, no ordinal, the 080 row back to *Green and approved;
waiting for the automerge lane to admit it*.
The exception is the `rebase-exhausted` tail at 085: the train put it there, and it stays so the person who rebases it sees where it merges.
Provisional members (050 / 060 with nothing red, [#15580](https://github.com/hivecommons/hive/issues/15580)) keep their slot.

**The train starts at 080.**
The merge train is a merge-queue concept: only PRs at 080 and beyond — green, approved, soaking or merging — ride one, and the header counts only them.
A PR the planner has ordered while it is still at CI / Review (050 / 060) rides no train (`stageTrackerBelowMergeQueue`): hive's own page once led `merge train · 2 PRs · 1st: #15637 — overlapping: sidebar.html, index.html` over #15637 and #15633 while both chevrons read *CI / Review*.
Such a row carries `overlap: {behind, with, files, note}` instead of `merge_train` — no rail, no ordinal, no header — and shows one muted badge **overlaps #15637** whose hover is the note, *Not in the merge queue yet: overlaps #15637 (sidebar.html, index.html) — will queue behind it* (the planner's own front reads *overlaps #15633 (…) — merges ahead of it once both are ready*).
The members that do ride close ranks around it, and a train left with one 080 member is no train.

**Queue position, countdown, stall** ([#15395](https://github.com/hivecommons/hive/issues/15395)).
The queued chip is its place in the queue and nothing else — **Queued for merge · 2nd of 6 · ~4m** — so it reads the same whether or not a merge sweep is evaluating it: the sweep is the spinning ⬡ glyph and a *Checking now…* line in the hover, never a change of words (one label per chevron), and no state slug (`queued-behind`, `front`) ever reaches the page.
The hover is the place sentence — *2nd of 6 in the merge queue · behind #15253 (soaking, 12m left) · ETA ~25m (2 ahead · head soaking 12m · next pass in 40s).
Hive merges one at a time, in order.*;
the head's reads *1st of 6 in the merge queue · merges next · ETA ~13m.*
— or, when the head is on a person or on CI, the blocker instead of a clock: *… behind #15253 (waiting for a maintainer (untrusted author)) · no estimate until #15253 moves.*
Every train state — the 1st included — lights the **Merge queue** column, whatever numeric stage the lane holds the head at (the train's facts are mirrored onto a head still at 050/060;
hive's own #15400 once lit CI / Review beside its 2nd-place sibling) — a head under repair is no member (below) and lights CI / Review.
The server adds to each member's `merge_train`: `length`, `head_number`, `head_state` (`needs-human` / `ci` / `soaking` / `ready` / `merging` / `fixing` / `unknown`), `head_reason` (plain words), `head_since`, `eta_s`, `eta_at`, `eta_basis`, `late`, `stalled`, `stalled_s`.

**One PR per issue** ([#15395](https://github.com/hivecommons/hive/issues/15395)).
Two open PRs declaring the same `Fixes #N` never both ride the queue (hive's own #15402 and #15407, both for #15396, once sat side by side as "waiting its turn").
Before the trains are grouped the sweep keeps one PR per closing issue, judging heads at the merge gate only ([#17439](https://github.com/hivecommons/hive/issues/17439)): a same-issue PR whose CI is still running or whose review is outstanding carries no hold yet — its row reads CI / Review like any other — and is held at the merge point if it gets there behind the issue's kept PR.
Once held, the hold lives on the PR's stage record and outlives the head ([#29023](https://github.com/hivecommons/hive/issues/29023)): a push no longer drops it, no repair worker is handed the PR while the winner stands, and the row's caption names the winner — *held · waits for #15402, which fixes the same issue* — whatever the latest reason says, so push and CI wording cannot hide what the row waits for.
The first PR at the merge point keeps the issue;
among several already at the gate a green head (not conflicting) beats a conflicting one and then the earlier-opened wins;
the pick then stands until the kept PR closes or is blocked for good, so a check that goes red mid-run never flips it.
The other PR, once at the gate, is held out of every train with the stage reason `merge-train:duplicate-of#<winner>:<issue>/0:0/0:`.
The held row's gate reads `duplicate-of:<winner>` (`merge_gate.duplicate_of`, `merge_gate.duplicate_issue`), its chip **Duplicate of #15402 · needs a pick** with no clock, it carries no `merge_train`, and it wears `needs-decision` so both PRs sit under their issue with the hold visible.
*Let hive decide* on either row takes the existing supersede path (rule `one-pr-per-issue`): on the held PR it closes it as superseded by the kept one with a credit comment, through the same write gate as every delegate close;
on the kept PR it releases it and names the duplicate the queue holds (or, if the kept PR has since gone red, only recommends the fix — the queue keeps its pick until the kept PR closes or is blocked for good).

- **Countdown to auto-merge.**
  `eta_s` is the member's own remaining soak, plus — for each PR ahead — its remaining soak or, with no clock of its own, one sweep (the lanes' floor cadence), plus the wait for the next sweep tick;
  `eta_basis` is the short reading ("2 ahead · head soaking 12m · next pass in 40s").
  The chip's `· ~4m` counts down in place from `eta_at` on the same tick as the soak clock, and `eta_at` is anchored server-side to the member's first estimate at its position (re-anchored only when a fresh estimate runs more than a sweep longer), so a poll re-render never resets it.
  Past the estimate it reads *any moment now*;
  past twice the first estimate `late` is set and the chip reads *running late* with the estimate kept in the hover.
  Always a `~`: an estimate, not a promise.
  A head on a person, on CI or being fixed — or a member that is itself a person's — carries no estimate and the blocker instead.
- **Merge queue popover.**
  The sticky bar's **Merge queue N** chip (led by the merge-sign icon) (hidden only with no train, no off-rail merge-train state and no base tested as a stack) opens a popover listing every train in merge order — ordinal, #, title, state in words, ETA — with the head's blocker on the front row;
  same pattern as the **Merged** popover (click outside / Escape closes).
  A repository opted into stack testing adds one block per base ([#26342](https://github.com/hivecommons/hive/issues/26342)): heading with the repository's required checks (and `paused: why`, or `stacking off` for a repository that turned the setting off — its totals stay), one row per ref being tested with its member and what its checks say, and the foot of running totals — members merged per CI cycle beside the one-at-a-time 1, refs built and wasted, members ejected, heads pushed to stacked pull requests (must stay 0;
  one at a time pays at least one refresh head per merged pull request).
  The chip's own count and hover carry the stack bases too (`2 · 1 stack`, hover `1 base tested as a stack`).
- **Who rides.**
  A PR GitHub reports conflicting (`mergeable: CONFLICTING` / `DIRTY`) on its own, or one at **072 Returned to contributor** (by label or by the hive's stage record), is neither a member nor counted in the queue's length and draws no train idle comment — hive's own #15307 once read `queued-behind#15424:4/6` while conflicting at 072.
  A conflicting PR rides only while the train itself is repairing it (its rebase was requested behind a merged head and the loop guard still has attempts).
- **Stall warning.**
  Once the head has sat in one stage longer than `governor.merge_train_stall_warn_s` (default 3600) and is not merging — a soaking head counts only once its own clock has overrun — every member's chip turns to **Merge queue · stalled — waiting on #15253 (waiting for CI) · 3h** (the head's own row: **Merge queue · stalled — waiting for CI · 3h**;
  an untrusted-author head reads *needs maintainer merge*), the popover marks the train, and the activity log records one `merge train stalled` line per train per hour.

#### Pills before the merge gate

Before the merge gate, the tracker defers general `sentinel`, `needs human` and `unauthorized` pills so they do not distract from work still in motion.
**Exception:** `unauthorized:approve-workflow-runs` appears immediately, because a person must approve the held run before CI can start.

The server splits markers by `ActionableNow` (`stageTrackerModifiers` in `stage_tracker_caption.go`). The payload puts drawn pills in `modifiers` and held-back pills in `deferred_modifiers`.

A deferred pill is simply absent — no chip, no breathing chevron, no **Needs attention** count — until the PR's stage reaches the merge-gate band (`stage/080` and later: 080, 085, 090, 095, 100, the same boundary adoption yields at), when it renders exactly as before and counts;
the row tooltip alone says "Pending at merge gate: sentinel, needs-human".
The merge-gate cell's own words (*Awaiting human merge* at 090, the merge-train stall wording) are unchanged — they only appear at the gate anyway.

Issues on their own stages (Open, 010, 020, 045) keep every pill: a `needs-human` there is a park the person owes now;
an issue riding its covering PR's stage follows the PR.
The GitHub labels are untouched — this is presentation and counting only.

| pill | class | when shown |
| --- | --- | --- |
| `hold` | actionable now | always, whether set by a person or Hive; release rules still depend on provenance |
| `draft` | actionable now | always (the author's move) |
| `stalled` | actionable now | always |
| `regressed` | actionable now | always; muted `stage reset` (`stage reset by push` after a new head) unless the row is parked on a person (see above) |
| `needs-rebase` | actionable now | while GitHub's merge state for the current head agrees with the label — `dirty`, `behind`, or no answer yet (see above); a head GitHub reports mergeable draws no pill and moves the label to `stale_labels`, and on a reviewed PR not in the merge queue the `conflict` blocker pill says it instead (below) |
| `blocked`, `triage needed`, `possible dupe` | actionable now | always |
| `unauthorized` — `unauthorized:approve-workflow-runs` | actionable now | always — the carve-out: held workflow runs mean CI cannot even start, and waiting for the gate would waste the whole CI / review cycle (rationguard#397 at 072) |
| `unauthorized` — any other step (merge, branch update, no step named) | merge gate | PR at stage/080 or later |
| `sentinel` (the trusted-author notice and the real `sentinel-alert` alike) | merge gate | PR at stage/080 or later; `sentinel_alert` itself stays truthful in the payload for the lane word and the Decide… preface |
| `needs human` (`needs-human` label) | merge gate | PR at stage/080 or later; always on an issue at its own stage |
| `needs human decision` (`needs-decision` labels on another stage) | merge gate | PR at stage/080 or later; always on an issue at its own stage |
| history decision badge (`last_operator_action`) | before the pills; the history mark + action count, neutral / amber (still at the same stage past the stuck window) / red (failed) / dotted (hive deciding) | always, once a row action was submitted from the dashboard; tooltip tells what you chose, when, and what the hive did next |

#### Returned to a contributor's hive (072)

`stage/071-needs-author` is a person's PR: a human-authored pull request sent back by a maintainer's CHANGES_REQUESTED review or by the review swarm.
The same verdict on a clanker-authored PR (`author/clanker`, or an author resolved to a contributor's hive agent) routes to `stage/072-returned-to-contributor`, whichever lane carried it.
The actor is the owning contributor, the caption reads `Returned to @thatguywob's hive — @clubanderson requested changes`, and the normal contributor nudge goes to that hive ([hivecommons/hive#15159](https://github.com/hivecommons/hive/pull/15159): a human's out-of-cycle review on a clanker PR parked it at 071 under a maintainer's name).

The 071/072 chevron names the routing — `Needs @sam`, `Returned to @thatguywob's hive` — and a sentinel finding on such a row is the row's **Sentinel** badge and a reason of the gate pill beside it (the hover of each carries the finding);
the chevron word never names it.
A trusted human's CHANGES_REQUESTED review on the current head *is* the human those parks (sentinel alert, `hold`, workflow-path) were waiting for: the PR routes to 071/072 and the sentinel pass does not re-assert 085 until a new head re-arms the alert.

A return placed by hand counts too: when a trusted maintainer swaps `stage/085` for `stage/071`/`stage/072` on the PR, the reconciler reads the label event once per head, records it as that maintainer's change request against the head, and keeps the stage.
The hive's own label events and untrusted actors are not honoured.

**Give direction** on a clanker PR is accepted as well — the direction is posted to the contributor's hive as a change request and the row moves to 072.
Only a person's PR, which no hive can carry direction to, still answers `409 the hive did not open this pull request`.

#### Adoption pill (072)

A nudged `author/clanker` pull request at `stage/072-returned-to-contributor` carries `adoption{author, due, blocked_by, since, nudges, author_online, author_registered, author_last_seen, author_maintainer, policy, action, release_action, author_clanker, pool_offered, lane_no_progress, pill, release_at, text}` — the nudge count and first-nudge time from the stage record, the author's live hub presence (the same lookup the contributor-offline adoption itself consults), and, when the adoption engine judged adoption due and held it, why (`blocked_by: author-is-maintainer`);
`release_action` (`decide:release-queue`) is set wherever `action` is, under the same offering gate, so the row's *Release to the fix queue* affordance never appears without Adopt's (hivecommons/hive#25040).
`author_clanker` says the author is a clanker identity;
`pool_offered` says an author-owned 072 row is offered to the shared clanker lane because its owner has no live relay here (or is a clanker identity), so the caption reads `released — any worker may take it, @clubanderson's own included` instead of claiming it waits on a person;
`pool_offered` is false while an open stack pull request carries the PR at its current head, because the lane withholds it ([#28122](https://github.com/hivecommons/hive/issues/28122));
while the owner's own live clanker has the item the row is live-held (see *Live holder* below): the adoption line is withdrawn with every other author-owned wait and the row reads `Remediating`, the holder named in the hover.
A hive owner's pull request that the owner's own worker opened carries `blocked_by: released-to-workers`, not `author-is-person`: the hive opens no copy of it because the worker lane carries the rework.
Its `pill` says who holds it and until when: `released · any worker may take it`, `held by <login>'s worker`, or `no worker on it · offered again in 2h` while a worker's nothing-to-change report still stands (`release_at` is that time), `only <login> can push` when only the author can push to the fork, or `not on offer yet` while the row is held back from other workers.
The pill steps aside when a person must act, and **Adopt now** stays in the row menu ([#26488](https://github.com/hivecommons/hive/issues/26488)).
When CI finished red on a pushed head of a row the lane offers, the row reads `CI failed: <check> · any worker may take it` in the PR column, whatever offered it — a worker's report lifting, the nudge clock or an operator's release;
a row a worker's report still holds keeps naming whose worker owes the fix.
An agent's deferral ends after `governor.labels.stage.contributor_grace_online` (default 2h) unless it waits on a shared-CI incident or says a maintainer may close the pull request;
the row says so, and names the item it waited on when that is not moving either.
A conflicting pull request whose rebase attempt no worker has yet reads `Rebase queued · attempt 1/2`.
An item an operator's Adopt queued reads `released — the shared clanker lane will take the rework (adoption queued by @you)` when the lane carries it, else the familiar `Adopting… (queued by @you; the hive opens its copy on the next stage pass)`.
When the shared lane has given up on the row's current head, `pool_offered` turns false and `lane_no_progress` carries the pill's own account of it: `2 clanker turns ended on this head without a push, so the shared lane stopped offering it; a person decides` (after `hub.clanker_lane_no_progress_cap` such turns, default 2), or `a clanker reported it cannot push to this branch, so the shared lane stopped offering this head; a person decides` when a worker released the head with `reason: not_writable` (a worker that cannot push states it as the `not_writable` release outcome, which withholds the head at once under `pr_no_work_needed` with the worker's own sentence instead) — the sentence is appended to `adoption.text`, so the row stops promising a pickup the lane would refuse and says the rework waits on a person;
the head is offered again when it moves (hivecommons/hive#25999).
The simple workflow's lane does not read this count: there the line reports the turns, and `pool_offered` can stay true beside it while the head is still offered to workers that did not report it ([#28233](https://github.com/hivecommons/hive/issues/28233)).
The row's caption says it in plain words instead of a bare "Returned to contributor": `waiting on @hanthor (maintainer, offline 26h) — adopt? With no answer, the hive adopts it in 10m` under `governor.labels.stage.adoption.maintainer_policy: ask` (`auto_adopt_at` is that time;
the countdown goes once an owner released or rerouted it), `waiting on @zoe (offline 40m, 2 nudges)` while the default `adopt` policy's clock runs, `… — not adopted: maintainer_policy is never` under `never` once due — before that, `never`'s countdown hedges with `… — hive adopts it in 3m unless a new head lands or the author maintains this repository` / `… — hive adopts it on the next sweep unless the author maintains this repository`, because the engine only reads the author's permission at the due moment (hivecommons/hive#15692) ([hivecommons/hive#14524](https://github.com/hivecommons/hive/pull/14524): the PR sat 26h at 072 with its author's hive gone and nothing on screen saying why).
The badge-cluster pill is amber only while no adopt offer is live: once either payload spelling offers adoption — the policy ask (`adoption.action` below) or the takeover clock (`takeover.adopt_now`, see [Adopt now / Reroute](#adopt-now--reroute-072-071)) — the waiting pill is replaced by the red **Adopt now** offer pill, which opens the Needs-human popover when the row carries one.

When `action` is `decide:adopt` the row also carries `decision_needed` (question "@hanthor maintains this repository and has been offline for 26h;
adopt the PR?", `blocker_reason: adoption:author-is-maintainer`, options Adopt now then Hold/Release), so the lit 072 chevron and the `Adopt now` pill open the Needs-human popover, and the row menu and the selection bar offer **Adopt now** — same action-id vocabulary as the other `decide:*` entries — which, after an in-app confirm, POSTs `{"decision":"adopt"}` to the item's decision endpoint: the hive posts an attributed note, sets `adoption/supersede` (the owner-delegate's request label) and the next sweep adopts the head on the existing adopt/supersede path;
the toast reads `adoption-queued`.
A row whose takeover clock has also run out offers adoption once, not twice: the policy ask and the takeover are two spellings of the same offer, so when the takeover's offer is live the policy duplicate is suppressed and the surviving **Adopt now** is the takeover's, which POSTs `{"decision":"adopt","force":true}` (see [Adopt now / Reroute](#adopt-now--reroute-072-071));
when the takeover's offer is not live (a disabled reason — adoption switched off, a hold, CI still running) or already spent, the policy ask's entry is the one that survives and still POSTs `{"decision":"adopt"}`.

Write access required; the action is absent when nothing is the owner's to decide.

#### Adopted → #N (074 / 085)

An adopted pull request names the hive's superseding copy in its detour word (`adopted_by`).
When that copy was closed without merging (hivecommons/hive#15052) the row does not fall back to *Needs human decision*: `adopted_by_state: "closed"` renders "Adopted → #N (closed) · recovering" while the hive opens a fresh copy from the same head, and the caption says so in plain words;
once the new copy is on record the word reads "Adopted → #M".

If two copies are closed within an hour the hive stops (`adopted_by_state: "closed-twice"`, park reason `adoption-child-closed-twice`): the row reads "Adopted → #N (closed twice) · needs a person" and the popover question asks you to reopen the last copy, give direction, or close the PR.
With close-first supersession (the default, hivecommons/hive#15135) the original is closed in the adopting pass and has **no row** while its copy is open — the copy is the one active PR for the issue, and the original's record is superseded (no chevron, no *Needs human decision*).

A superseded original keeps a muted, chevron-less sub-row under the issue while its superseder is open and listed (hivecommons/hive#15511 showed hive's #15574 *Queued for merge* and, beneath it, the still-open #15526 as a greyed line whose note "· Adopted → #15574 · superseded (hive re-authored with sign-off)" wrapped to two lines).
The note now reads **"superseded · hive adopted → #M"**, or **"superseded · closed · hive adopted → #M"** once the original is closed, and never wraps — the PR title ellipsizes first;
the hover carries the long form ("Hive re-authored this PR as #M with the same commits and sign-off.
This PR closes as superseded when #M merges."
/ "…This PR is closed as superseded.").
The tracker sets `superseded_by: M` on the original (omitted for an in-place adoption, cleared when the copy is closed / closed-twice / copy-failed so the original counts again) and `adopted_from.state` / `lineage.from_state` on the copy (`"open"` or `"closed"`).
A closed original is listed in this muted form only while #M is open and listed;
it leaves the tracker once #M merges or closes.
Agent-authored originals close in the adopting pass by policy (`governor.labels.stage.adoption.close_superseded`, default `on_adopt`), except one whose fix no worker may push, which [stays open until the copy merges](../simple-workflow.md#when-no-worker-may-push-the-fix-the-hive-carries-it-on);
a person's PR closes then only with the write-back opt-in label, else when the copy merges — see [hive-merge.md](../hive-merge.md).

A copy that then fails (closed unmerged, or red at two heads) reopens the original: `adopted_by_state: "copy-failed"` renders "Adopted → #N (copy failed) · reopened, needs a person" at 085 with the caption "The hive's copy #N failed;
this PR was reopened and needs a person".

#### Presence indicator on the waiting-on pill

Every PR row that waits on a named person — `stage/071-needs-author`, `stage/072-returned-to-contributor` (before and after the nudge), `stage/017-possibly-existing` on a PR — carries `presence{login, state: online|offline|unknown, kind: clanker|human, since, last_seen, next: wait|adopt, adopt_at}` ([hivecommons/hive#15051](https://github.com/hivecommons/hive/issues/15051)).
For a contributor agent, presence comes from the contributor hub's profile/relay heartbeat and uses the same adoption clock: a filled **dot** (`--cue-decision`, a soft breathe;
none under `prefers-reduced-motion`) for an online clanker, a filled **square** (`--status-error`) for an offline clanker, and a **hollow ring** when that clanker is not registered here.
These are agent states, never human availability.
A human author carries only the person glyph and `unknown`: "Waiting on @zoe (human) — human availability is unknown;
waiting for a human reply".
No agent heartbeat, elapsed response time or GitHub activity becomes a human online/offline indicator or an implied ownership transfer.

Shape, not colour alone, carries the state;
the indicator has its own `aria-label` ("@hanthor: clanker offline — hive will adopt at …").
A row with presence but no adoption line (071, a 072 not yet nudged, a human's PR) gets a muted `waiting on @login` pill carrying the indicator;
a nudged 072 row keeps its single adoption pill with the indicator inside it — amber while it only waits, the red **Adopt now** offer pill once either payload spelling offers adoption.
The Needs-human popover shows the same line under the question when the waiting person is named, a per-PR sub-row under an issue mirrors it, and the row tooltip adds a `Presence:` line.

It refreshes with the tracker like every other pill.

**An offline clanker's PR that has not been returned.**
A clanker-authored PR the engine has not classified yet (the chevron reads `PR in progress · @odttlnt's clanker`) carries the same agent `presence`, with `next: wait` and no `adopt_at` — the automatic clock runs only at 072.
When the clanker is offline (or not registered here) the chevron's holder gains a muted suffix with the state square: `PR in progress · @odttlnt's clanker · ■ offline 3h`, and the caption states the next automatic step: "@odttlnt's clanker is offline 3h;
a green PR is reviewed and merged without its author — hive adopts it only once it is returned (red CI, conflicts or review asks) and nothing is pushed for 15m" (`governor.labels.stage.adoption.after_offline`).
This automatic clanker projection does not infer a human's availability or an adoption request.
Explicit adoption actions and provenance are separate;
a returning human's activity does not silently undo an adoption.

A contributor PR whose `stage/*` labels the write-back gate kept off GitHub (no opt-in label, see [What hive writes to GitHub, and when](../operator-reference.md#what-hive-writes-to-github-and-when)) is tracked from the engine's record alone: the record carries `labels_suppressed` and the tracker trusts its stage (085 reads *Needs human decision*, not *PR in progress*) even though the item's labels say nothing.
Until this fix the tracker read the missing park label as a lifted park and dropped the record, so a dozen fork PRs parked at 085 for a human's decision sat under "PR in progress · @x's clanker" for hours while their clankers were offline.

#### Rework pickup on the waiting-on pill

**Rework pickup on the waiting-on pill.**
The same 071 / 072 rows also carry `rework{state: requested|acknowledged|in_progress|pushed, actor, requested_at, since, evidence: queued|claim|activity|commit, mode, ahead, head, owed_by, reasked}` — whether the person the row waits on has picked up the rework the hive (or a human reviewer) asked for ([hivecommons/hive#15280](https://github.com/hivecommons/hive/issues/15280): "waiting on @x" said who, never whether anything had happened since).
It is derived from data the tracker already holds, no extra GitHub calls: `requested_at` is the first nudge the contributor engine recorded on the current head (`stage/072`) or, before any nudge, when the row entered the stage (`stage/071` after a human's changes-requested review);
**pushed** when the PR's head is no longer the head the request named (`evidence: commit` — the stage engine routes the row back to `050` on its next sweep, the pill says `re-review pending` meanwhile);
**in_progress** when the author's clanker relay — or, after a Reroute, the target's — has taken the `fix-pr` task from the contributor fix queue (`evidence: claim`, `mode` spawn/preempt/boundary, `since` the dispatch);
**acknowledged** when the PR's `updated_at` moved after the request and after the hive's own nudge comment (`evidence: activity` — a reply, a review-thread answer, an edit;
reactions do not bump it, so an 👀 alone is not seen);
otherwise **requested**, with `evidence: queued` and `ahead` when the fix is enqueued on the clanker's hub queue but not yet dispatched.
The pill appends the state after the login — `waiting on @x · no response`, `· queued`, `· acknowledged`, `· working`, `· re-review pending` — and its tooltip (and the row tooltip's `Rework:` line) says since when: "rework requested 1 hour ago (13:32 UTC) · no response from @x yet", "@x acknowledged · activity on the PR 20 min ago", "@x's clanker picked up the rework 5 min ago (spawn)", "@x pushed a new head 1 min ago · re-review pending".
A state change at an unchanged stage writes the row's event line ("@x acknowledged the rework request", "@x's clanker picked up the rework", "@x pushed a new head — re-review pending").
The presence indicator stays;
a nested per-PR row under an issue mirrors the field.

**A pushed head the hive already answered is not held.**
`pushed` holds the row for its own lane (no shared-lane offer, no Adopt now, Reroute or Release) only while the hive's answer to that head is pending: CI running on it, or the re-review still owed.
When the stage engine has evaluated the pushed head and returned the PR to its author on that same head, the field keeps `state: pushed` (the push still answered the original ask) and adds `reasked: true`.
From then on `owed_by` is `author`, even when the CI reading is `unknown` because the hive has not seen which checks branch protection requires, and the hold is lifted: the rework is owed again, so the row is offered on the shared clanker lane and the takeover actions are available.
The hold also lifts when the row already says the author owes the next move on the pushed head (`owed_by: author`: red CI, review findings, or a conflict nobody is rebasing), whether or not `reasked` is set, because a review can land on the pushed head without the stage record re-entering.
A conflict the hive is rebasing stays the hive's move and stays held, but only while its rebase loop still has the head: once the loop gives up (`rebase.exhausted`, "Rebase failed · 2/2 — needs a person") it holds nothing ([hivecommons/hive#25969](https://github.com/hivecommons/hive/issues/25969)).
Without this a returned PR whose last push had already failed sat held as "a new head up" for as long as nobody pushed again ([hivecommons/hive#25960](https://github.com/hivecommons/hive/issues/25960)).

**Push detection requires a nudge baseline.**
The `pushed` state compares the current PR head with the stage record’s `NudgeHead`;
entering `071` alone records a time, not a head.
A `071` row that has never been nudged therefore cannot show `pushed` / `re-review pending` from a head change.
If the push moves `updated_at` past the activity threshold, the pill may instead say `acknowledged` (`evidence: activity`);
that signal does not distinguish a push from a comment or edit.
The stage engine still routes the new head to `050` on its next sweep.
This limitation affects the interim pickup signal, not re-review routing ([hivecommons/hive#15286](https://github.com/hivecommons/hive/issues/15286)).

#### Live holder (070/072)

While the role-work lane (a live claim, any role) or a worker-presence heartbeat reports a live holder for a `stage/070-fixing` or `stage/072-returned-to-contributor` PR, the row renders as being worked, never as waiting on its author ([#25460](https://github.com/hivecommons/hive/issues/25460): the row read *Waiting for…* while a scanner worked the item, and *Adopt now* stayed on offer over the live worker).
The chevron/state word is **Remediating**, followed by the holder's name and face (see *Whose face the row wears* below);
the holder's role, instance and evidence ride the detail/tooltip — `Live holder: @alice's scanner clanker, role scanner, instance …, holding since … (evidence: role-work-claim)` — and the payload carries `live_holder{login, role, instance, kind, state, source, since}`, `source` one of `role-work-claim` (a live role-work claim), `worker-presence` (a non-terminal heartbeat) or `live-roster` (the left menu's folded roster), in that order of preference.
Every author-owned wait is withdrawn at once: no `adoption` line, no `waiting on @author` chip, no presence indicator, no rework pickup, no deferral.
No takeover affordance is offered either — `takeover`, `adoptable` and the decision park's adopt options are cleared, so **Adopt now** and **Reroute** never appear over a live worker.
When the holder's claim is released or its presence expires (each store prunes its own), `live_holder` disappears and the author-owned wording and the affordances return together.
Presentation only: nothing here changes what the lane offers, claims or withholds, or the stage number.

**Whose face the row wears.**
A held row has two faces and they answer different questions ([#25986](https://github.com/hivecommons/hive/issues/25986): a PR authored by one login and remediated by a scanner under another still wore the author's avatar on its *Remediating* chevron).
The face beside the PR number is always the PR's **author** (`author` / `author_kind`);
a live holder never changes it.
The face at the end of the lit chevron is **whoever works the row**: while a live holder exists, `stage_actor` is `{kind: "clanker", login: <holder>, since: <hold start, else the stage entry>, why: "@alice's scanner clanker is remediating it"}` and `claimant` is `{kind: "clanker", login: <holder>, since, source: <live_holder.source>}`, so the chevron reads *Remediating · @alice's clanker*, draws the holder's avatar, names it on the face's hover and accessible name as *Remediating: @alice's scanner clanker*, and adds *Held by: @alice's clanker since 7m ago (role-work claim)* to the chevron hover (`worker-presence` reads *worker presence*, `live-roster` reads *live roster*).
Only the PR-author fallback claimant (`source: "author"`) or a missing one is replaced;
a recorded claim (`claim-ledger`, `claim-comment`, `assignee`, `kick-history`) is somebody's real claim and stays, with `stage_actor` still naming the live holder.
A holder with no login names nobody and both fields keep their earlier values.
Because issue rows inherit their covering PR's `stage_actor` and nested PR sub-rows mirror its `claimant`, they show the same holder.
The ask outlives the face: a held row that still needs a person keeps its Needs-human count, and its `human_attention` keeps that person as the owner with the specific ask the person's actor carried — the chevron wearing the worker's face never transfers the ask to the holder.
This holds on the PR and on an issue riding it alike: the stashed person rides the actor copy `stageTrackerResolveActors` makes onto a riding issue, so a covered issue that independently needs a person keeps that person as its ask's owner too.
When the holder goes away, both fields are the author-derived ones again on the next payload.

#### Adopt now / Reroute (072, 071)

Every `author/clanker` pull request waiting on its author's hive — `stage/072-returned-to-contributor` or `stage/071-needs-author`, not yet adopted — also carries `takeover{author, author_online, adopt_now, adopt_now_reason, reroute, reroute_reason, release, release_reason, clankers[], rerouted, forced_by, forced_at, fallback_at, grace_elapsed}` — unless a live holder holds the item, in which case the takeover block is withdrawn with the adoption line and no menu entry appears (see *Live holder* above) — and the ⋯ row menu (and the nested per-PR row under an issue) gains the operator actions beyond Hold / Re-evaluate / Mark needs-human / Open / Copy ([hivecommons/hive#15038](https://github.com/hivecommons/hive/pull/15038): "Returned to contributor · waiting on @Danathar" offered nothing to end the wait).
**Adopt now** (`decide:adopt-now`) carries the consequence line *closes the contributor's PR after hive opens its copy;
their commits + sign-off are preserved* under the label, asks an in-app confirm (don't-ask-again supported, keyed `hive.tracker.confirm.decide:adopt-now`;
the confirm adds "its hive is online right now" when it is) and POSTs `{"decision":"adopt","force":true}`: the hive posts an attributed `<!-- hive:adoption-requested by=<login> force=true -->` note, sets `adoption/supersede`, marks the stage record forced and nudges the sweep, which runs the existing supersede adoption at once — presence, the grace windows and `maintainer_policy` are all bypassed (`hold` still stops it;
the menu says *release the hold first*).

The persistent result toast reads `Adopted → #N (hive's copy), contributor PR will close when #N merges` when the sweep lands inside the handler's wait, else `Adoption forced: hive opens its copy on the pass now running`;
the audit entry is `repo_item_decision_adopt_now` with `action=adopt-now`.
**Reroute to another clanker** (`decide:reroute`) opens a submenu of the currently online registered contributor agents from the contributor fleet (`@login · hive · online 12m ago · 1 in hand` / `idle`, via `clankers[]` — the same facts as `/api/contribute/fleet`) plus *any available (N online)*;
in the Needs-human popover it is a required choice list.

The pick (after a confirm keyed `hive.tracker.confirm.decide:reroute`) POSTs `{"decision":"reroute","to":"<login>|any"}`: the hive enqueues the PR's follow-up work (the stage record's return reason — the failing check or the reviewer's requested changes — plus the operator's comment) on the target's contributor fix queue and dispatches it as a `fix-pr` `task_assign` interrupt, the same path the 072 nudge takes to the author's own relay;
the task's instruction says whose PR it is and that the target either pushes the fix (if the branch allows) or opens a replacement PR carrying the author's commits and sign-off.

The author is told by `<!-- hive:rerouted to=@X by=@op reason=… -->`, the row shows a `rerouted → @X` pill with a presence dot (green while the target's relay is on the hub), and the toast reads `Rerouted → @X (dispatched now, preempt)` / `(queued; N ahead)`.
If the target's relay has not taken the task within `governor.reroute.pickup_timeout` (default 30m) the hive falls back to Adopt now by itself: the queued item is withdrawn, the record marks the forced adoption, a `lapsed=true` note goes on the PR, a warning system alert and a `repo_item_reroute_fallback` audit entry are raised, and the sweep is nudged.

With no contributor agent online, the item is disabled with the reason *no clankers online — use Adopt now*.
Both actions appear in the Needs-human popover's options when the blocker is a waiting-on-contributor condition — once the nudge grace has elapsed and the engine is not adopting on its own, the row carries `decision_needed` (`blocker_reason: adoption:<why>`, options Adopt now, Reroute, Hold) — and **Let hive decide** picks Adopt now (`grace-elapsed-adopt-now`) when the grace has already run out.

**Release to the fix queue (any lane may take it)** (`decide:release-queue`, [hivecommons/hive#25040](https://github.com/hivecommons/hive/issues/25040)) is the takeover-free alternative to both: the operator asked for a way to let an item go *unclaimed* rather than have the hive take it over.
It POSTs `{"decision":"release-queue"}`, which clears the `adoption/supersede` request label, a queued Adopt now's forced mark and a pending reroute, then enqueues the PR on the global contributor fix queue as a holder-less item: no relay is addressed or interrupted, so any fix-capable relay (at its next task boundary, ahead of new issues), the hive lane, or a person may pick it up.
The author keeps the PR and their commits: the `fix-pr` prompt for whoever takes it says whose PR it is and to push to the branch when possible, else open a replacement PR carrying the author's commits and sign-off, the same carrying rule a reroute teaches, worded for unclaimed work.
An attributed `<!-- hive:released-to-queue by=<login> -->` note tells the author, the toast reads `released-to-queue`, and the audit entry is `repo_item_decision_release_queue`.
It is offered on the same surfaces as Adopt (the row's Adopt affordance `adoption.release_action`, the takeover block's `takeover.release` held by the same `stageTrackerAdoptOfferHeld` gate as Adopt now and Reroute, and the decision park's adopt option) so the two are never both hidden or both shown on a row where neither applies;
it stays on offer with a queued Adopt now or a pending reroute (taking it clears both), and unlike Reroute it needs nobody online.

**What became of a release** ([hivecommons/hive#26254](https://github.com/hivecommons/hive/issues/26254)).
The fix queue lives in memory, and a release used to be one queue item and one ledger line that read *done*: a relay that took the item and ended its run without pushing left the row reading *waiting for the hive to pick it up* for hours, and a hive restart dropped the item with the queue.
The release and its follow-through are now kept on the PR's stage record (`queue_release{head, by, at, reason, check, taken_by, taken_at, task, ended_at, outcome, why}` in the stage state file), and the row's `last_operator_action` for a release reads that record together with the live queue, never the clock alone:

| What is true | `state` | The row says (`progress`) | `human` |
| --- | --- | --- | --- |
| In the queue, nobody has taken it | `waiting`, `stuck` after the stuck window | `in the fix queue with N ahead; no relay has taken it yet` (plus `nobody connected can push to its branch` when that is so) | after the window: a relay takes it when it next asks for work, and what to press instead |
| Handed out once and returned to the queue (a refused push, a relay that declined it) | `waiting`, `stuck` after the window | `back in the fix queue with N ahead: @login's relay was handed it and returned it` | after the window: as above |
| A relay holds the fix-pr task | `executing` | `@login's relay took it from the fix queue and is working on it (N min so far)` | none |
| The relay's run ended and GitHub shows a commit from it | `addressed` | `@login's relay took it and pushed` | none |
| The relay's run ended and GitHub shows no commit from it | `stuck`, at once | `@login's relay took it and ended its run after N min; GitHub shows no commit from that run on the PR. Nothing is queued now` | **Adopt now** when the row offers it, else release it again or fix it on GitHub |
| The run ended and the push could not be confirmed | `stuck`, at once | the same, with `the hive could not confirm a push, and the PR's head has not moved` | as above |
| The task was handed out and never reported (the relay gave it up, or the hive restarted mid-run) | `stuck` | `@login's relay was handed it N min ago and that run ended without a report` | as above |
| The queue lost it before any relay took it (a restart) | `waiting`, `stuck` after the window | `the fix queue no longer holds it (the hive restarted before a relay took it); it rejoins the queue when the next relay asks for work` | after the window, as above |
| The queue dropped it because its reason cleared (head moved, conflict cleared, PR closed, carried by a stack, repository archived) | `addressed` | `left the fix queue before a relay took it: <why>` | none |
| A commit landed after the release | `addressed` | `a new commit landed on the PR after the release` | none |
| Released before the hive kept this record | `stuck` | `not in the fix queue now, and the hive has no record of what became of this release` | as above |

A `stuck` release that carries `human` keeps its one-line result on the row past the ten-minute window, until something changes, so the row never offers the same button again without saying why the last press produced nothing;
`progress_at` restarts the window for the other outcomes.
After a restart the hub puts a released PR no relay had taken back in the queue as the same released item at the next relay's `ready` (`restoreReleasedFix`): no requeue budget is spent and no push check is made, because a released item is offered to any fix-capable relay and its prompt says to open a replacement PR when the branch cannot be pushed.
A release a relay already took is not handed out a second time — not by the restart restore, and not by the ordinary rework requeue (`requeueLostReworkFor` skips it for every relay, whatever its push access);
a second press starts a fresh record.
A release older than 24 hours is not put back by itself: the row says the queue lost it and what to press.

Write access required.

#### Blocked pill

An issue wearing `blocked` because the hive parked it on a pull request — its body carries `<!-- hive:blocked-on pr=owner/repo#N -->` (the review backlog's spin-off issues, `hive-open-issue comment --blocked-on-pr`) — names that PR: the payload carries `blocked_on_pr: {repo, number, url, state}`, the pill reads `blocked on #N` and links to the PR, its tooltip says `Blocked on PR owner/repo#N (open) — lifts when it merges; re-triage if closed unmerged`, the caption reads `Blocked on PR #N — lifts when it merges` instead of `No stage recorded yet`, and the row's title and chevron tooltip carry the blocker too ([#14952](https://github.com/hivecommons/hive/issues/14952): #14863 showed a bare grey pill and "blocked · since 7h" with nothing to say what it waited on).

The state (`open`, `merged`, `closed`, or absent when nothing knows) comes only from what the hive already holds — the status snapshot's open PRs, the ForgeState cache, the recent-merge ring — never a GitHub call from the tracker build;
a merged or closed-unmerged blocker says so (`merged; the blocked sweep lifts the label next` / `closed unmerged; the blocked sweep re-triages it next`).
The server reads the marker from the issue body when it has one, else from the enumeration's `blocked on owner/repo#N` reason, so sidelined rows (which carry only the reason) name it too.

**Review notes fold under their PR.**
A `blocked` review-backlog issue (`Review backlog (<perspective>): …`, with or without the `[reviewer]` tag) whose source PR is still open is not a row of its own: the payload marks it `review_note_of: <PR>` and lists it in the PR's `review_notes`, and the tracker draws the PR row with one muted line — `3 review notes blocked on this PR · #15627, #15628, #15629`, each number a link — instead of three first-class rows.
When the source PR is not drawn in the current view (the Issues tab, or a PR outside the snapshot), the group collapses into its lowest-numbered note, which carries `+2 more review notes blocked on PR #N`.
The activity-monitor counter counts rows, so a group costs it one row, and the header's sum names the difference: `… · 4 review notes folded under their PR`;
the Overview counter still counts every issue.
A note whose PR has merged or closed is about to be lifted or re-triaged by the blocked sweep and stays a row (hivecommons/hive: 16 of 62 open items were such notes).

A `blocked` issue parked on another *issue* — its body or a comment carries `<!-- hive:blocked-on issue=owner/repo#N -->` (a contributor's `blocked` verdict), filtered `blocked on issue owner/repo#N` — names that issue too: the blocker joins `blocked_on` (`owner/repo#N`), the caption reads `Blocked on issue #N — lifts when it closes` (same repo) / `Blocked on issue owner/repo#N — lifts when it closes` instead of `No stage recorded yet`, and the row's actor is the issue.
There is no `blocked_on_pr` and no state for this form: the blocked sweep lifts the label once the issue closes, or once it recognizes that the named issue is the issue's own parent or child.
The server reads the marker from the body when it has one, else from the enumeration's reason, as for the PR form.

A `blocked` issue with neither marker (a human-applied label) keeps the bare pill.
`blocked_on` otherwise lists the open GitHub "blocked by" dependencies of a sequenced sub-issue ([#14765](https://github.com/hivecommons/hive/issues/14765));
when a row has both a dependency and a PR blocker, the chevron tooltip lists them together.

#### Blocked pill — capability gaps

**Blocked pill — capability gaps** ([#15099](https://github.com/hivecommons/hive/issues/15099), [#16804](https://github.com/hivecommons/hive/issues/16804)).
A workflows blocker distinguishes a missing App grant from a parking lane whose token cannot push workflow files.
When the App grants `workflows: write` and a capable lane serves the repository, the card offers a hand-off and enables *Let hive decide* to route the issue to that lane.
Otherwise it offers the applicable permission and human options.
Re-checking permissions alone does not release a workflows blocker;
the hand-off records the decision and clears the park.
Other capability blockers retain their existing re-check behavior.
Fork PRs keep the blocker because the App cannot push workflow files to a fork.
The un-park sweep also rechecks recorded blockers and routes eligible issues to the workflows lane.

#### New row (`000-new`, the pre-stage state)

Every open issue and pull request in `project.repos` is on the list from the moment GitHub reports it — there is no gap between "opened" and "the hive has an opinion about it" ([#15094](https://github.com/hivecommons/hive/issues/15094)).
The `issues.opened` / `pull_request.opened` webhook re-read inserts the item into the status payload straight away (`insertFrontendRepoItem`;
the governor side keeps the same row in its cached snapshot so a republish does not drop it), the per-item replay re-applies that insert after a governor republish, and the enumeration poll is the fallback for a missed delivery.

Until something places the item — a stage record, a `stage/*` label, a hold, a blocked marker, a bucket other than *reporter triage* / *unclassified*, or the hive marking an issue likely done (`hive/likely-done`, see below) — the row is anchored in the **Open** column with the lit chevron reading **New** (`ham-open-new`, blue ✦ rather than amber) — or **Triage needed** when the next mover is a maintainer, see above — and a caption that names who moves it next and when: `New · waiting for the stage-label pass (→ 010 actionable), then the scanner (next pass in 7m)` for an issue the reporter gate has already admitted, `Triage needed — accept or close` for a human contributor's issue the reporter-trust gate is still holding (the hover still names the label to add and the next pass) (the label names come from `issues.filter.reporter_trust.untrusted_require_labels`), and `New · waiting for the stage-label pass (→ 050 review pending)` for a pull request.
On a repo whose auto-merge is off (its `project.repo_policies[].auto_merge` switch, or the repo's level in force below ACMM L6, per `config.RepoAutoMergeEnabled`) no merge lane runs, so no stage-label pass ever places a pull request there:
the PR narration says so instead (`new.auto_merge_off`), never shows the next-pass countdown,
and ends at the human-merge gate *auto-merge is off for this repo (its auto-merge setting, or the repo's level in force is below ACMM L6) — a person merges it*,
with the governor's merge verdict quoted in the gates.
When that verdict is a hand merge (GitHub would take the merge;
only the switch holds it) the caption reads `New · auto-merge off — a person merges it`, the next mover is the maintainer and the row carries a decision whose lead is **Merge PR…** (**Approve and let hive merge** greyed, since no merge pass runs there);
otherwise it reads `New · not staged (auto-merge off) — waiting for CI and review; a person merges it` with the hive as next mover.
A person's or a contributor agent's pull request whose head the hive's review returned for changes reads `New · not staged (auto-merge off) · the hive's review asked for changes; waiting for the author to push` instead, with the author as next mover (`next_mover: author`, the row's actor the author's login).
Seen on projectbluefin/server#626, which read *next pass due now* for four days.

An *Open* row sorts **first**, not last: a genuinely New item is the newest thing on the board, not the furthest behind, so the `furthest` sort leads with it in both directions (`stageTrackerSortKey`'s `unplaced` flag, which only a row carrying the payload `new` block gets — a stage-0 row that is held, blocked, a draft, filtered or advisory has none, and keeps sinking by tier as always, so parked work does not flood the first page).
Its column anchor is the Open column (`0`), so with `furthest` **descending** it used to sink below every row that was already moving — several pages in, so the operator could neither scroll to it nor find it with the browser's in-page search ([#25848](https://github.com/hivecommons/hive/issues/25848)).
The anchor is still `0`, so the strip, the group distribution, the Open column and every stage-0 predicate read it as unplaced exactly as before: ordering and column are separate keys.
The "showing X–Y of N" line and the pager count every row, not the page, so a page never hides how many rows exist beyond it.

The *since* time is the item's `created_at`;
"next pass" names the pass whose move the caption is waiting on.
For a pull request that is the automerge lanes' stage pass, so it counts down to that pass's own next full sweep (`automerge.SweepState.NextFloorAt`, from the sweep state the status payload carries) — falling back to the governor's kick only before that clock has started (`NextFloorAt` still zero) — not to the governor's agent kick (`governor.nextKickAt`), which stages no PR and left the caption saying "next pass in 5m" for days on a PR no stage pass reached (hivecommons/hive#25848).
An issue keeps the governor's kick: the scanner, not the stage pass, is what moves an admitted issue next.
Either clock reads *due now* once it has passed, and the payload is otherwise unchanged.
The payload carries it all as `new{since, next_mover (maintainer|hive|author), next_mover_text, next_pass_at, next_pass_in_seconds, gates[], text, auto_merge_off}`;
the chevron tooltip lists the gates ahead — **triage** (the reporter gate: done when admitted, next when a triage label is still needed), **actionable** (the stage-label pass marks it 010), **claimed** (the scanner claims it, 020) — each marked ✓ done, → next or · later, and the row's actor icon reads *human* while the next mover is a maintainer, the PR author's own kind (*human* or *clanker*) while it is the author, and *hive* otherwise.

A row that already wears a hold, `blocked`, a draft marker or any stage record is never *New*;
neither is an issue at `015` once the stage-label pass has written it.
Nor is an issue the hive marked likely done (`hive/likely-done` without `hive/verified-open`): the stage engine leaves it without a stage on purpose while its merged pull request awaits confirmation, so no stage-label pass will place it.
A merged pull request to verify is not an ask ([#27810](https://github.com/hivecommons/hive/issues/27810)): while no agent claim on the issue postdates the covering merge — the verify-once kick (`cmd/hive/verifyonce.go`) has not made its one verification yet — the row stays in the **Open** column, reads `Likely done · the hive is verifying it against the merged pull request`, names the hive as its actor, carries no `new` block and asks nobody;
the verified result then closes the issue (`hive:verification verdict=complete`), re-offers it (`hive/verified-open`, which cancels likely-done) or parks it for the one-click close (`hive/verify-close`).
That lasts at most 24 hours from the merge: after it the row says *No agent has checked this since the pull request merged …* and asks with the same options.
Once the one verification was made and left no verdict, the row reads `Likely done · a merged PR awaits confirmation — close it, or say what is left`, names the maintainer as its actor, and carries a decision whose lead is **Close as completed** (one click, as a churn-withheld issue's row), with *Say what is left…* recording the maintainer's direction and **Let hive decide** offered beside them, so the ask the caption makes has its answer inline.
An issue the reporter-trust gate still holds keeps its **Triage needed** narration ([#26579](https://github.com/hivecommons/hive/issues/26579)).

An issue at `040-covered-by-pr` does not claim coverage by a pull request no lane can offer.
When every PR linked to it is itself stage-less — no ladder column, no lane, no owner — the caption names that PR and says it has no stage yet and nothing is working it, because coverage nobody is working is not coverage ([#25848](https://github.com/hivecommons/hive/issues/25848): three issues read "every listed item is covered" while their covering PRs sat at stage 0, unclaimed and with no worker-presence row).
Genuine coverage, and an issue with no linked PR to name, are untouched.

#### Advisory row (`triage/advisory`, dedupe checklists)

An issue that is a note for maintainers rather than work — one wearing `triage/advisory`, a dedupe-agent checklist (body opens with `<!-- hive:dedupe-checklist repo=… -->`) or any body whose verdict line reads `Decision required: no` — is an **advisory** ([#15381](https://github.com/hivecommons/hive/issues/15381) sat for hours as a plain *Open · since 3h*, indistinguishable from stalled work).
Its row keeps `kind: issue` and carries `advisory{kind: "advisory", source (label|dedupe-checklist|decision-no), empty, resolved, total, chip, caption}`;
the Open chevron reads the chip — **Advisory · read & close**, **Advisory · nothing found · safe to close** when the checklist's own counts are all zero, **Advisory · hive is working the items (k/N resolved)** when the body has `- [ ]` task lines and some are still open, or **Advisory · all items resolved · closing** once every line is ticked — muted (`ham-open-advisory`, ⓘ), with no *· since Nh* suffix and never the stale tint.
The caption matches the chip, the actor is a human with nothing waiting on them, the row is never *New*, never *stalled* or *sent back*, and it is excluded from **Needs human** and **Needs attention**.

An advisory is **never parked on a person** ([#15754](https://github.com/hivecommons/hive/issues/15754): #15734 sat at 045 *Needs human decision* while the hive itself had already resolved most of its checklist).
Whatever its verdict line or labels say, the tracker drops the 045 stage, the `needs-human` / `needs-decision` pills, the decision block and the blocker from an advisory row.
The checklist is the hive's own work: the close-on-merge backfill ticks each `- [ ] #N …` line as #N closes or merges (one body edit per sweep, idempotent), and once every line is ticked it comments *All N items resolved (#a closed, #b merged …) — closing this advisory.*
and closes the issue as *completed*.
A checklist still carrying open items expires after seven days.
`dedupe.advisory_autoclose: false` turns the sweep off.
The row menu leads with the optional **Close now**, which posts the existing `POST /api/repos/{owner}/{repo}/items/{number}/decision` with `decision: close-read`: a "Closed as read (advisory acknowledged) by @you from the Hive dashboard" comment, then the issue closes as *completed* (operator action `close-read` in the row's history);
on a checklist the hive is still working its hint reads *optional · hive is working k/N items;
close anyway*.
**Let hive decide** on an advisory plans `would: close` (rule `advisory-resolved`, closes as completed) once its items are resolved, or a no-write *Keep open;
hive is working k/N items* (rule `advisory-in-progress`) while they are not — and on an ordinary parked issue the default-approve plan reads *Approve the direction of #N and let the hive pick it up*, not the PR's merge-queue wording.

The enumeration computes the body-derived part (`RepoWorkIssue.advisory`) because sidelined `hive_advisory` rows do not carry the body.
Upstream, the issue-request relay refuses an agent's `issue-create` whose body is a dedupe checklist with no actionable finding (verdict `no`, zero near-duplicate pairs, zero resolved candidates, zero missing PR↔issue links, no `- [ ]` task lines): the agent's result file says why, the write audit records `agent_issue_empty_advisory_refused`, and a knowledge bead keeps the summary in the hive's own log — merge-order reminders and cross-links are notes, not issues.

#### Hive's own unblock is live

When the blocked sweep or the review-backlog block reconciler lifts `blocked` itself (the tracked PR merged or closed;
the `<!-- hive:unblocked -->` note), it takes the same path as an inbound label webhook: the tracker cache is dropped and the issue is queued for the targeted re-read (`ItemPatches` delivery `self:edit`), which patches the status row and the governor's cached snapshot at once.
A reconcile enumeration that was already listing when the unblock happened used to overwrite that patch with its pre-unblock copy, and the rows reverted to `blocked` until the next pass (~an hour on the hive's hive);
the governor now replays re-reads newer than the listing's start onto the pass's result before publishing it, so a row never moves backwards behind a read it has already made.

Close-terminal work is dispatched only to a worker whose effective repository permission can close issues.
When recent permission checks for the repository all failed, a close-terminal issue row reads **Awaiting a close-capable worker** and its actor line explains that no checked worker has that permission; a failed permission lookup is not counted as a checked denial.
The row becomes actionable again when a worker with close authority is observed.

#### Closed issue, open PR

A pull request whose `Fixes #N` issue has already closed (auto-closed by a bot, or closed by hand) while the PR is still open is live work, not a stale line: the row is anchored on the PR ([#14655](https://github.com/hivecommons/hive/issues/14655)).
The PR's own icon, number and title lead the row at full width, its stage drives the strip and its timestamps sort it — closing the issue is not a regression of the PR — and the closed issue shrinks to a muted `closes #N · closed` chip linking to it.

The chip names the closer when it can.
The server asks GitHub which *merged* pull request closed the issue (`closedByPullRequestsReferences`;
the hive's own merged ledger is the fallback) and the slot reads `closed by #N`, linking to that PR — the open PR on the row is then a follow-up or a duplicate, and merging it will not close anything.
An open PR whose body says `Fixes #N` is listed under the same GitHub relation but is never named: it has closed nothing.
When no merged closer is known the chip reads `closed · this PR unmerged`, with the hover spelling out that a person or another merged PR closed the issue;
it never reads as a bare `closed`, which looked like the issue had been closed before its fix merged (hive's #15422 under follow-up #15425, #15058 under #15431).
The hive itself closes an issue only after its PR has merged (see [Issues close only after the merge](../hive-merge.md#issues-close-only-after-the-merge)).

An issue closed as *not planned* adds an `issue closed (not planned)` chip so the reader can tell the PR may be moot.
At 090 such a row still counts under *Needs attention*: the human has a merge to click.
When the PR closes or merges too, the row leaves the list as before (a merged PR shows in *Recently merged* for its retention window).

#### Row gutter

Every issue and PR row (never a column or repo-group header) carries a left gutter with a select checkbox and a ⋯ actions button that is always present and always visible: dimmed at rest (`--ham-tool-rest-opacity`), at full emphasis on the row under the pointer or holding focus, on a selected row, and on every row while anything is selected or the context menu is open — the only animation is the hover fade (`--ham-tool-fade-ms`, ≤ 120 ms), and nothing about it depends on scrolling, row position or which rows the live refresh re-created.

#### Did I act on this? (the decision badge)

Every row action submitted from the dashboard — Approve, Give direction, Close as superseded, Close as won't-fix, Close issue, Let hive decide, Hold / Release hold, Accept triage, Mark needs-human — is written to a server-side ledger (`/data/operator-actions.json`, `operator_actions.go`;
newest 20 per item) as `{action, actor, at, note, target, outcome, detail, head_sha, stage}`, so the record survives reloads and shows in every browser.

The tracker row carries the newest one as `last_operator_action` (+ `operator_action_count`) and `GET /api/repos/{owner}/{repo}/items/{number}` returns the full list.
The row then wears a small **history badge** in the cap cell, before the state pills (`.ham-acted`): the clock-with-counter-clockwise-arrow mark the right-most column header also carries (hover: "History — decisions and actions on this item"), with the count of recorded actions beside it — never a ✓, which read as "done/passed" (owner, 2026-10-28).

A filled neutral pill once an action is recorded;
**amber** when the item is still at the same stage past the stuck window (`HIVE_OPERATOR_ACTION_STUCK_AFTER`, default 30 min — "acted, but nothing happened");
red when the action itself failed;
a dotted border while *Let hive decide* is still running.
Below it, the strip's cap chevron wears the same history mark in muted outline until the PR merges, when it becomes the green ✓.

The small spinner on the chevron's caption is a different cue: it shows an action was sent and keeps moving until the chevron does (see *A row you acted on keeps moving*), so it does not mean the request is still on the wire;
the badge appears once the server has recorded it.
Hover or focus (the badge is in the Tab order) opens an in-app tooltip — never a native `title` — written in plain words, no stage codes, in the order every cue on the row uses: **what it is waiting on → what you chose → what the hive did next**.

E.g.
`At Merge queue — waiting on CI.` / `You chose Approve · 15:55 (5 min ago) · done — released to the hive.` / `Then the hive moved it to Merged — a reviewer approved it · 1 min ago.` Once the item moves on, the badge stays and the first line reads `Addressed — now at <stage>`;
while stuck it reads `Still at <stage> 42 min after you asked — hive says: <reason>`.
Another operator's action is named (`@someone chose …`);
your note and "N earlier actions on this item" follow.
The **Decisions** select in the toolbar narrows the list: *Awaiting my decision* (parked on a person, no action recorded yet, or the last one failed), *I acted* (any badge), *Acted, still stuck* (amber badges only).

For the first ten minutes after an action the row also shows the result in one line under the strip (`.ham-row-result`, `stageTrackerRowResultHtml`), read from the same `last_operator_action` as the badge, so the answer stays on the row after the result toast has gone: `✓ Approve · done · waiting for the hive to pick it up`, `✓ Merge PR · done — now at Merged`, `Approve changed nothing — still in the way: waiting on merge gate`, `Approve failed — github 502`.
The text is green while the action went through, amber when something is still in the way and red when it failed.
The window runs from the newest fact — the click, or `progress_at` when the hive reports what became of the action later — and the tracker's 10 s clock removes the line once the ten minutes are up, and only the badge remains ([#25432](https://github.com/hivecommons/hive/issues/25432)).
One result outlives the window: a stuck release that names what to press keeps its line until something changes, so the row never offers the same button again with no reason (see *What became of a release*, [#26254](https://github.com/hivecommons/hive/issues/26254)).

#### Legend — the three cues a row may carry

The *state pill* says where the item is and what it is waiting on (`hold`, `needs human`, `stage reset` …).
The *working* cue on the lit chevron says Hive is doing something in that stage now;
its tooltip explains the work.
The *decision badge* (history mark with count) says a person acted here and what followed.
These are separate signals: a recorded decision does not mean the requested effect happened.

Plain words throughout — working / waiting on X / set back by Y / merged — nothing else blinks.

#### Chevron activation — the canonical rules

An *active* chevron is filled amber and carries words;
an inactive one is its icon alone (CI / Review: the ring, green when the last run on this head passed, red when it failed, neutral when not yet run), with the counts in its tooltip.
On every strip:

1. **Exactly one lit stage per row.**
   One chevron is active — the column where the item is or where it is stuck;
   later stages are shown dim, with a muted queued note when they are next ([#17335](https://github.com/hivecommons/hive/issues/17335): a push during review lit *CI 7/11 · 4 running* and *Review 5/5 · adjudicating* amber together).
2. **CI and Review resolve first.**
   A track is active only while it genuinely runs on the current head (a check-run in progress or queued, a ring not yet full;
   a reviewer running or queued).
   The CI count, its pending names and its motion cover tests only: Prow's `tide` merge-gate status (pending on every PR until it carries lgtm/approved and all presubmits are green), `enforce-guardrails` and the DCO sign-off context (`dco` / `DCO`) are merge gates, not checks, so a PR whose only pending context is `tide` reads *CI 18/18* and lights Review or the Merge queue — never *CI 18/19 · 'tide' running* (`github.IsMergeGateContext`;
   merge eligibility still enforces the gates).
   If either runs, the PR is waiting on it: the stage chevron (PR in progress, Merge queue …) renders settled-current — filled but still, icon only, its words in the tooltip — and nothing else is active.
   Settled-current is always the neutral fill: the Open column's draft, blocked, New and stale tints and the held-gate amber never repaint it, so the running track is the row's only coloured chevron ([#17461](https://github.com/hivecommons/hive/issues/17461): a draft PR with no stage yet read as a slate Open beside amber CI).
   A CI word is motion only when GitHub reports it: a check run whose status is not `completed`, or a non-merge-gate commit status still `pending`.
   A required check with no run on the head is settled (*hasn't reported*), never *running*, however many of its neighbours are green;
   at `060 reviewed` with every reported check concluded, **Review** is the lit chevron and CI is its blocker only when red.
   A CI snapshot that still claims a check running or queued after `dashboard.stage_tracker.ci_activity_stale_m` (default 10 minutes) is re-listed from GitHub on the next tracker build regardless of the batch cache, ETag or stage, so a listing taken while checks were starting cannot stay lit for hours ([#17508](https://github.com/hivecommons/hive/issues/17508): *CI 2/3 · running* eight hours after every check had passed).
3. **CI leads Review.**
   When both tracks would light at once — CI running while the review is queued, in progress or being re-adjudicated — CI is the lit chevron and Review is dim with a small note (*re-review queued* after a push, *review in progress*, *review queued*);
   its words stay in the tooltip, ending *… behind CI*.
   The stage chevron is the fallback: active only when no track is in motion.
   A head whose gating CI has **failed** is not queued for review at all: it belongs to the rework/fix lane, so no reviewer is spent on it until a green head exists.
   The PR review queue (`GET /api/review/queue`, the Review section's Queue tile) marks it `review_state: "rework-required"` and its `reasons` name the failing checks;
   a head whose only failure is advisory (a `continue-on-error` or "(report only)" check, Playwright, coverage) is still reviewed and its CI reason reads *(advisory;
   not gating)*.
   A head red only on `Sign-off survives the squash` is still reviewed too, though that check blocks its merge.
   See [review-swarm.md](../review-swarm.md#red-heads-go-to-rework-not-review).
4. **The PR in progress chevron speaks the PR's lifecycle** — draft, pushed, rebasing, *Needs remediation · unclaimed · next: scanner*, *Deferred · waiting on #N*, *Waiting for @author · fix owed* — never a CI or review verdict.
   *CI failing*, *CI 4/11 · 1 failing* and *changes requested* are the CI and Review chevrons' words;
   the PR in progress tooltip keeps the red reason as detail.
5. **A human gate is a pill, not a stage.**
   A PR parked at 085 for a person — a reviewer's question, a permission only a maintainer holds, a rerun to approve — with checks running, red or unreported, or its review verdict pending, is drawn at its real stage: CI (with motion while checks run) or Review is the one lit chevron, wearing an amber marker (`ham-human-gated`), and the ask is the one **👤 Needs human** gate pill in the row's pill strip (the question in its hover, the decision popover on click, the verbs beside it — see *Settling a human gate*);
   the lit track's tooltip ends *· needs a person: <question>*.
   It never lights a *Needs human · decision* chevron in the PR in progress column while CI and Review spin dim ([#17453](https://github.com/hivecommons/hive/issues/17453): #17442 did, with CI 3/9 running;
   #17416 read *Needs human · review* the same way).
   Only a merge-ready, queued or merging 085 is a Merge queue matter.
6. **The CI and Review tooltips state what the track waits on — never "activity unknown".**
   With no verdict and no reviewer in flight the spoke derives the Review statement from what it already knows, in this order: the PR is merged or closed (*Review · n/a (closed)*), it is a draft (*Review · draft, not requested*), CI on the head has not finished (*Review · waiting for CI*), CI is done and the PR was sent back for a fix, stages 070 to 072 (*Review · not started · a fix is owed first*: the next review is of the head that fix pushes), CI is done and nobody started (*Review · not started · hive reviewer next*, or *· needs reviewer* when the repo has no hive reviewer lane or the review swarm is off).
   Before that "nobody started" reading, a live external claim moves the row to *Review claimed · <holder>* (state `assigned`, source `review-lane-claim` for a role-work review-lane claim or `reviewer-presence` for a reviewer-farm presence heartbeat): only a claim whose worker still passes the live role, grant and trust gate counts, the lane claim wins over a heartbeat, and a settled verdict or an already-dispatched hive reviewer is never overridden.
   A 050 row reads *Review 0/5 · in progress* only on a hive that dispatches reviewers;
   with the swarm off it falls through to these statements.
   A settled verdict explains itself — *Changes requested by the hive reviewer: 1 perspective posted findings … · 12m ago · quality ✓ · security ✗: token logged* — and stays known as its observation ages.
   The one no-data wording, *Review · no data for head f269349 yet · refreshing* (CI: *CI · no checks observed for head … yet · refreshing*), appears only when the spoke has fetched nothing for the head, and names the next step.
   A head whose verdict a delta re-stamp carried from an earlier head without a review (identical tree, no diff against the base, a hive base-sync, a small change under an approve, or a rebase or re-push that left the PR's three-dot diff against its base identical;
   see [Delta re-review](../review-swarm.md#delta-re-review-reviewdelta_rereview-reviewdelta_trivial_lines-reviewdelta_max_age)) reads as that verdict with the head it came from, such as *Review findings · carried from 1a2b3c4 · awaiting author*, source `delta-restamp`, and a tooltip saying no reviewer ran on the commit and — except for the same-patch carry below, which posts one note — nothing was published for it.
   An approve the hive carried across its own clean merge of the base reads *Review approved · carried across a clean base merge*, source `clean-base-merge-carry`, and a tooltip naming both heads: *Approved on 0f27d51;
   carried across a clean base merge to f662a19.*
   A verdict carried across such a re-push keeps the *carried from &lt;head&gt;*
   caption with source `same-patch-carry`, and a tooltip saying the PR's diff against its base is identical at both heads, so the verdict still answers the commit and no reviewer read it — and, only when the record says the note landed (`delta.note_posted`), that a note recording the carry was posted on the PR;
   posting can fail, and the row never claims a note the PR does not carry.
   It no longer reads *not started · hive reviewer next* beside a full perspective count.
   `stage_tracker_read` returns the same `review_activity`.

On a red PR (CI failing or changes requested on the current head, or a 07x fix stage) the PR in progress word comes from pickup evidence:

| Word | State | Fill | When |
|---|---|---|---|
| *Remediating · @alice's guide clanker · 4m* | `remediating` | amber, pulsing | A live relay or presence row in the left menu's roster holds the fix-pr task for this PR (or a hive fix kick is running on it). The word names the holder by role, in the same words the left menu groups by, so the board chip and the panel row describe the same worker. A hive-agent kick with no clanker holder reads *Remediating · scanner · 4m*. On a 070/072 row the role-work lane or a worker-presence heartbeat reporting a live holder for the item reads *Remediating* as well, wearing the holder's face and name on its chevron (see *Live holder* above, *Whose face the row wears*). A live role-work lane claim on the row is pickup evidence the same way and reads *Remediating · @login's clanker*, naming the claim's holder (a reviewer-lane claim is a review in progress and is never read as remediation, source `role-work-lane`). |
| *Fix pushed f269349 · re-review pending* | `fix_pushed` | done-style, green word | A new head landed after the red signal; CI and the re-review on it are the open work. |
| *Deferred · waiting on #17345 +1* | `deferred` | amber, still | A hive agent deferred this head ([#17347](https://github.com/hivecommons/hive/issues/17347)): its comment on the PR said *Deferring …* / *Deferred …* / *Waiting on #N*. The word names the first successor issue or PR it named (`+N` for more; *Deferred · by scanner* when it named none); the tooltip leads with the deferral's own reason (its first sentence), then every successor and the first one's link. When the deferral says a maintainer may close the PR, the row's lead action is `[Close now]`. |
| *Waiting on shared CI · #17463* | `deferred` | amber, still | The deferral waits on a fleet-wide `[shared-ci]` incident ([#17500](https://github.com/hivecommons/hive/issues/17500)): the agent's comment carried the `<!-- hive-shared-ci-<N> -->` marker and the relay recorded the incident number (`incident` pair; `deferral.incident` / `deferral.incident_url` in the payload). The word links the incident issue; the tooltip reads *`mutation` is failing fleet-wide; tracked in #17463. Lifts automatically when that issue closes.* It never reads *Deferred · by scanner*: the incident, not the agent, is the why. |
| *Waiting for @author · fix owed · unclaimed* | `waiting_owner` | amber, still | The author owes the next head (071/072). The suffix names the live holder when a runner reports the fix (*· @alice's quality clanker*), and says *unclaimed* when nobody does. Never while a live holder holds a 070/072 item, which reads *Remediating* above. |
| *Needs remediation · unclaimed · next: scanner* | `unassigned` | amber-red, still | Nobody holds it now and the hive did not defer it, whether no pickup was ever recorded or the recorded claim/kick has no live runner behind it. A PR that closes listed issues names them beside the word — *Needs remediation · unclaimed · covers #25244, #25245 +1 · next: scanner* — so the operator reading a non-empty role-work lane can tell the work behind it is not on offer. |

The relay records a deferral as an `agent_pr_deferred` audit entry bound to the PR's head at the time.
A shared-CI deferral lifts without a person: once the incident issue closes, the shared-CI rerun sweep re-runs the PR's red workflow run (a run cut off by `timeout-minutes` is recorded as `cancelled` and counts as red) and comments *Shared-CI incident #N closed — re-running `<check>`* with the `<!-- hive-shared-ci-lifted-N -->` marker — or, when the incident closed through a merged build-file change and the PR is one of the hive's own, merges the base in instead and comments *… closed through a build-file change: merging the base … instead of re-running* — and never repeats for that PR and incident;
the fresh verdict then moves the row on.
A fix kick, claim or push for the same head *after* the deferral returns the row to *Remediating* / *Fix pushed*;
a new head clears the deferral, because the hive has to decide again.
The deferring agent's own comment, or a later note on the PR, is never read as pickup.

**An approved head never reads as waiting for a verdict.**
The stage reason on a row is a record: the merge lane wrote it the last time it evaluated the head, and it stays until the lane's next pass.
The Review track is read live.
So a 050 row whose reason is still `review-gate:no-review-bundle` or `review-gate:awaiting-review-approval` after the swarm approved the current head used to show `Review approved` 5/5 in the track and *Review swarm requested;
waiting for a verdict on the current head, review gate: no review bundle, waiting for a free reviewer for 7 cycles* in the caption ([#26132](https://github.com/hivecommons/hive/issues/26132)).
Such a row now reads **Approved 5/5 · the merge lane held this head before the verdict was recorded and re-reads it on its next pass**, with the automerge lane as its actor;
`reason` keeps the recorded token.
A head still under review, an approval on an earlier head, and the other review-gate outcomes (`changes-requested`, `review-dispatch-disabled`) keep the stage's words.

**Not handed out (the withheld pill).**
An issue the hive refuses to every contributor right now, while its stage still reads as workable, carries the reason in its `withheld` payload field.
The row draws `withheld.pill`, which says what holds the issue and what releases it: *an agent is working on it · free again when that session ends*, *claimed by @Karibhou · free again when they finish or release it*, *waiting for PR #152 to merge or close*, *held by an operator · release the hold to hand it out*.
There is no pill when the row already shows the reason: its covering PR is drawn on it, or it wears the tracker, umbrella or owner-only badge ([#26485](https://github.com/hivecommons/hive/issues/26485)).
The hover carries the full sentence plus the `task_unavailable.filtered` key the relay prints for the same refusal ("as the relay hears it: `claimed_by_pr`"), and the row hover adds a *Not handed out to agents: <why>* line.
A row that already tells its own story (a hold pill, a needs-human gate, an enumeration bucket, an advisory note, a dependency refusal whose caption names its blockers) keeps it;
PR rows never carry the field (a red unassigned PR names the issues it covers instead, above).
While the pill sits beside the caption, the caption itself no longer says *waiting for the scanner*: on a withheld row it reads *Withheld from agents — <what holds it> · <what releases it>* (the pill's wording, or the ladder's own sentence when the pill is empty), the chevron's actor names who moves it, and the next-move line says the same ([#26501](https://github.com/hivecommons/hive/issues/26501)).

**The owner's first pick (the grace timer chip).**
One withheld reason carries a clock: an issue filed by the owner, a maintainer or the hive is held back from contributor claims for its first-pick window (`governor.claims.contributor_grace_s`, 15m by default), and the row carries the deadline as `withheld.until` — its `created_at` plus the configured window, stamped by the server so no client duplicates the constant.
In both the Detailed strip and the Simple cards the lit chevron draws a timer chip beside the stage word: a clock glyph plus what is left of the window (*7m*, *due* once it has passed; the next refresh moves the row on), in the withheld pill's info tone — a fact about the queue's clock, not a call to act.
The chip's hover — and the chevron's own hover, anywhere on it — carries the sentence in the tracker's words: *Owner's first pick — filed by the owner 7m ago; workers are offered this at 14:35 (or immediately if a person adds `help wanted`)*, so a glance answers why no scanner is on a fresh row yet instead of reading the quiet window as idling ([#29462](https://github.com/hivecommons/hive/issues/29462)).
No other withheld reason carries a deadline or a chip; a row without an owner-grace refusal renders exactly as before.

**Why a reviewed PR is not merging (the blocker pill).**
Once the review of the current head is complete (approved, or every reviewer done and only a sign-off missing) and the PR is not in the merge queue, the row draws one pill from `merge_blocker` (`{kind, text, detail?}`, `stage_tracker_merge_blocker.go`): what holds it, then what clears it.
The first that applies wins:

| `kind` | Pill |
| --- | --- |
| `sentinel` | the **Sentinel** badge itself; before the merge gate, where that badge is deferred, *held by the sentinel alert · a person must press Confirm safe* |
| `hold` | *held by the hold label · release the hold to merge* |
| `needs-human` | *held by the needs-human label · remove it to merge* |
| `permission`, `blocked` | the *hive bot lacks permission* or *blocked on …* pill itself, or the same fact in words when another flag leads the row |
| `conflict` | *conflicts with main · rebase it to merge* (*· the hive rebases it* on a hive PR); replaces the *needs rebase* pill |
| `change-request` | *held by the change request from @x · they re-review or it is dismissed* |
| `sign-off` | *the review asks for a person's sign-off · approve it to merge* |
| `human-merge` | *a person must merge it: untrusted author · approve it and the hive merges* |
| `decision` | *waiting for a person's decision: …* |
| `merge-train`, checks, author, `waiting` | *waiting for its turn in the merge train*, *waiting on required checks failing: lint*, … |

A PR in the merge queue column (080, 095, 100) with nothing holding it wears no pill, and neither does one with an unfinished review.
A head that is still being checked says so on its **Needs human** pill instead, when it has one.

**Who produced the item.** A person or clanker glyph (with the relay session's name) shows who produced the item when that was recorded. When it was not, nothing is drawn.

**Priority item (the priority chip).**
A row the hive hands out before others (its `priority_reasons` payload field is not empty, see `hub.priority_items`) wears a small **priority** badge (`.ham-badge-priority`) beside the other header chips, and on the phone card's state line.
Its hover and accessible name list the reasons in plain words: *starred by a user whose stars count*, *filed by an end-user customer*, *carries a high-priority label*, *a blocked item waits for it*.
An end-user issue whose only reason is `end_user` keeps its **end user** badge and gets no second one.
The badge describes the offer order only: a held or withheld row keeps its own chip and its hold.

#### The row's lead action, inline

A row whose next move is yours does not hide its answer behind three dots.
Beside the chips on the right of the header (and on a nested PR sub-row's own header), the row renders its **lead action** as a real `<button class="ham-lead-act">` — `[Accept triage]` on *Triage needed* (000-new hold or 015), `[Merge now]` (or the server's lead answer) on *Ready for human merge*, `[Let hive decide]` on a duplicate's *Needs a pick* (on a human-gated row the lead folds into the gate pill — see *Settling a human gate*), `[Adopt…]` on a returned contributor PR whose adoption is due, `[Close as completed]` on an actionable issue the contributor queue withholds for `issue_churn` (the maintainer's move, with `[Give it back to agents]` beside it applying `hive: churn-triaged` from the row, [#26501](https://github.com/hivecommons/hive/issues/26501)), `[Close as completed]` on an issue the hive marked likely done (a merged PR awaits the maintainer's confirmation, [#26579](https://github.com/hivecommons/hive/issues/26579)), `[Close now]` on an advisory issue and on a *Deferred* PR whose deferral says a maintainer may close it (it closes the PR as won't-fix with an attributed note).
`stageTrackerLeadAction(item, ctx)` picks it from the same `stageTrackerRowActions(...)` list the ⋯ menu shows: the entry flagged `lead`, else the first *Decide…* option, else Adopt / Adopt now / *Let hive decide — all N PRs*;
one button only, everything else stays in ⋯.
A covered issue whose covering PR is drawn as its own tracker row — or, when the PR closes several listed issues, under another listed issue (`drawn_under`) — renders no button at all but a passive *decision pending on #N* chip (its tooltip names the lead and the row it lives on;
clicking it scrolls to that row), so the decision has one button, on the row that draws the PR.
The covered issue's caption reads *Covered by PR #N — waiting for a decision on the PR* rather than repeating the PR's question.
It carries the menu entry's id, its hint as the hover and its enable/disable reason: a viewer without write access sees it greyed with *Sign in with write access to this repo*, a non-merger sees a merge action greyed with the role reason, never hidden.
Clicking runs `runRowAction(action, row)` — the menu's own path, so the busy chevron, the acting caption, the toast and the history badge are the same.
A row the server marks as the maintainer's move (`actor: maintainer` or `new.next_mover: maintainer`) that yields no lead is a bug: a development host logs a console warning, and `TestStageTrackerMaintainerRowsHaveLeadAction` runs the real fixtures through the picker.

#### Row actions (right-click, ⋯, Shift+F10)

Right-clicking a row — or a nested PR sub-row — opens an in-app context menu of the actions that fit that item's current state;
the ⋯ button in the row's left gutter (every nested PR sub-row has its own gutter with its own checkbox and ⋯) opens the same menu for pointer-free use, and so do **Shift+F10** and the context-menu key while the row or anything in it has focus (every row is a tab stop).

**Copy link** is the first entry on every row.
It copies the GitHub address of the item the menu's header line names: from the ⋯ button that is the row's own item, and from a right-click on a number it is the issue or pull request that number links to, also on a row that shows both.
The rest of the menu acts on that same item.
For a closed issue that a pull request row only names, *Copy link* is the whole menu.
Where the browser does not allow copying, the link opens in a small dialog to copy by hand.

**Report this row…** is the last entry on every row of the board — a top-level row, a nested PR sub-row, a linked-issue badge — and never on an item the board only links to.
It opens the dashboard's *Report an Issue* form (see [feedback.md](../feedback.md)) with the row's facts already filled in: the item (`owner/repo#N`, kind, title, link), its stage (the column name and the `stage/NNN` label), the sentence the row shows, the state and reason behind the chevron, the labels of the actions the menu offered (a disabled one with its reason), the head the lane last evaluated and the running build on that head — on the phone tier the offered actions include the sheet's own entries.
Nothing is sent until you press **Submit** in that form; closing it sends nothing, and you can remove any fact before submitting.
A private repository's own words stay out of the prefill: the row's `private` flag — stamped by the server from the same public set the hub activity digest trusts, on the nested sub-rows a menu can act on too — makes the title and the sentence each read *left out (private repository)* and also leaves out the reason token, the failing check names and the CI caption (all three can quote that repository's own check and workflow names), while the ref, stage, state, offered actions, head and the running build's state and counts stay, because they are the hive's own vocabulary.
The person reporting adds what they expected the row to say, or to offer.

The menu is positioned at the pointer, clamped to the viewport, uses `menu` / `menuitem` roles, moves focus with ↑ ↓ Home End, opens the *Decide…* group with → and closes it with ←, and closes on Esc, Tab, click-away, scroll or resize, returning focus to the row.
Shift+right-click keeps the browser's own menu.
Entries, each shown only when it applies: **Decide…** on a row waiting on a person — a PR wearing the *Needs human decision* pill at 085 on the Merge queue column (the primary case: e.g. two competing `dibs` PRs), an issue row whose one nested PR is parked there (the menu reads *Decide PR #458…* and acts on that PR, since the issue's own stage is only mirrored from it), or an issue parked at 045.

**Progress and failure, for every action that writes** ([#15436](https://github.com/hivecommons/hive/issues/15436): Close (read), now **Close now**, on an advisory did nothing visible — the row is not a decision park, so the click mapped to no target and returned without a request, a dialog or a toast).
Close now acts on the advisory row itself;
any `decide:*` click whose target list comes up empty says so in a warning toast.
The moment a mutating action is sent — close-read, close-superseded, won't-fix, hold, approve, merge, decide — the clicked row's chevron takes the striped busy state with the verb as its caption (*Closing…*, *Holding…*, *Approving…*);
when the server answers that the item is closed or merged the caption turns terminal (*Closed · leaving list*, *Merged · leaving list*) and stays until the next tracker payload no longer lists the row.
The server guarantees that payload: an item whose newest operator-ledger action is a `close-*` that applied is dropped from the tracker for `HIVE_OPERATOR_CLOSED_GRACE` (default 15m) while GitHub's list catches up, so the row cannot be resurrected between the click and the close being visible.
A close on a repo the operator has paused is refused with a 200 `status: refused` result (*Close refused: repo paused — …*) and writes nothing.
A refused, failed (GitHub 4xx/5xx) or network-errored action restores the chevron at once, toasts the reason, and notes it on the row's history badge (red;
the hover's first line is the reason) until a newer server record replaces it — the ledger itself records refused and 5xx answers as `failed` with the one-line why.

**PR-scoped actions on nested PRs** ([#15009](https://github.com/hivecommons/hive/issues/15009): one issue, two PRs — [#15017](https://github.com/hivecommons/hive/pull/15017) *Ready for human merge · untrusted author* and [#15020](https://github.com/hivecommons/hive/pull/15020) *Needs human decision* — and no way to decide one without the other): every nested PR sub-row carries its own ⋯ menu, and its *Decide…* (Let hive decide, Approve, Close as superseded by…, Won't fix…, Give direction…), *Hold* / *Release hold* and the rest act on **that PR** — `runRowAction(action, row)` receives the PR's own row object (number, repo, head), never the parent issue's, and the needs-human popover opened from a sub-row's chevron does the same.

A PR waiting for a person to merge it (*Ready for human merge*, a `human_merge_reason` such as an untrusted author) counts as parked for this purpose.
When an issue has two or more open nested PRs the issue row's menu no longer offers a single *Decide…* that would silently pick one: it offers **Let hive decide — all N PRs** (hint *per PR*), which asks the server to decide each PR on its own (see [Let hive decide](#let-hive-decide));
the issue's own *Decide…* stays only when the issue itself is parked at 045.

*Close as superseded by…* on a nested PR with exactly one open sibling under the same issue pre-fills that sibling's number.
Within the general *Decide…* group, the first entry is *Let hive decide* (see [Let hive decide](#let-hive-decide) below): the hive decides as the owner's delegate and records it the way a person's decision is recorded.
For a PR: *Approve (/lgtm + /approve)* posts those two commands as comments attributed to you and records your approval against the PR's current head as the human answer the row was parked for — a `requires_human` / decision-requested reviewer verdict, the hive's own `needs-human` park (a supersession question, say), the `sentinel-alert` label and the evidence bundle's sentinel findings are all released by it (the response's `released` lists what was: `approval-recorded`, `needs-human`, `sentinel-label`, `sentinel-acknowledged`), the stage engine re-derives the stage on the spot and the tracker cache is dropped — and the sentinel sweep honours the release for that head, re-arming only on a new push — so the row leaves *Needs human decision* for 080 *Awaiting merge admission* on the next read;
the merge gate (and the auto-merge lanes, which honour the recorded approval on that head exactly as a trusted merger's GitHub Approve review) takes it from there;
this approval path neither submits a GitHub review as you nor merges immediately.
To merge, use the 090 **Approve and let hive merge** action (or the secondary **Merge PR…** for a direct merge).

On a Prow repo where the hive bot is not an approver, the first Approve posts the two commands and then waits a few seconds for Prow's answer;
when Prow rejects them ("restricted to collaborators" / "NOT APPROVED") the response carries `prow_rejected: true` and the toast reads *Approval of #N recorded in hive;
`/lgtm` + `/approve` posted, but Prow rejected them* instead of a plain "Approved".
Prow's reply stays on the PR, so a later Approve records the decision without posting the two comments again and says so (`commands_skipped: prow-rejects-bot-commands`, and the toast reads *Approval recorded;
`/lgtm` + `/approve` not posted*).
A new head carries no answer: pushing to the PR re-asks.
A person's approval is also checked the way Prow's own plugins would: the approver has write access, re-read at the check, is an OWNERS approver of every changed path and is not the pull request's author.
An approver Prow's rules do not count is told so plainly — the answer reads *Approval of #N recorded in the hive;
it changes nothing on GitHub: sam is not an OWNERS approver for src/a.go* — and the row keeps asking for a reviewer Prow's rules count.
Who approves a path is decided as Prow decides it (every OWNERS file from the path up to the root, `no_parent_owners`, `filters` by pattern, aliases), and a file the hive cannot read with certainty is neither read nor guessed at: the approval is recorded, the action is reported as not applied on GitHub, and the row asks to approve again — a failed action, not a plain refusal naming the approver.
OWNERS and OWNERS_ALIASES are read on the base branch, so a pull request that edits them does not decide who may approve it.
With `review.operator_approval_labels.label_write` on — the owner's confirmation that the hive may write Prow's labels itself, off by default — an approver the checks take also ends with `lgtm` and `approved` on the pull request (the toast names them), pinned to the head approved: a head that moved under the write takes them back off, and when they cannot be written the action is recorded as failed and the row asks again.
A delegated decision never writes them, nor does an approval of a pull request a merge train lands.

The delegated *Let hive decide* path still posts the comments only — it recommends and never clears a sentinel alert — *Close as superseded by…* (a picker listing the other open PRs in the repo, or type `#458` / `owner/repo#458` / a URL;
then an optional comment, then the sweep's labelled close), *Won't fix…* (a comment naming you, then a not-planned close) and *Give direction…* (your text is recorded as `/hive decision <text>` against the head, so the author agent pushes a new head;
on the hive's own PRs and a clanker's — stamped `author/clanker`, or unstamped and opened by a login that runs a registered relay whose contributor profile has proved it owns that login — the same set the row's *Send back with a note* and `/hive note` take, and the stalled-decision and untrusted-author dialogs grey *Send back for a new commit* on everything else, [#28341](https://github.com/hivecommons/hive/issues/28341);
a person's PR still answers 409).

For a parked issue, *Decide…* offers *Approve direction* (records the same `/hive approve` a maintainer would comment: the parking labels come off, `approved-direction` goes on, the stage engine logs the un-park and a reply comment names you;
nothing is merged), *Send back to the hive…* (`/hive decision <text>`), *Close as superseded by…* and *Close as won't-fix…*.
Separately, **Close issue…** appears on every open issue, whatever its stage, author, claim or hold, including a linked issue reached from a PR-only row's issue menu.
Its in-app confirmation names the repository, number and title and accepts an optional comment;
an attributed closing note is required.
It closes only that exact issue **as completed**, never its covering PR or sibling issues, and cannot fan out over a selection.
The same signed-in GitHub user / repository-write permission and mutation gates apply;
denied actions are greyed with a reason, and server refusals or errors are surfaced without hiding the issue or reporting it closed.
A selection mixing parked issues and parked PRs has Decide… greyed;
**Hold** or **Release hold** depending on the `hold` chip (the same `…/items/{number}/hold` toggle as the repository cards, and the same permission — owner, or a signed-in user with write access to the repo);
**Refresh from GitHub** (the hive-wide read-only rescan behind the Overview's refresh — a rescan already running is reported, not duplicated);
**Accept triage** (only on an issue the chevron calls *Triage needed* — stage 015, or the `needs-triage` chip on another stage — never on a PR;
the one-click form of a maintainer accepting triage on GitHub: adds the reporter-trust triage label, `triage/accepted` by default or the first of `issue_filter.reporter_trust.untrusted_require_labels`, removes the awaiting label `needs-triage` / `reporter_trust.awaiting_label` and a Hive-written `stage/015-triage-needed`;
the row re-reads *Actionable* with the 👤 gone at once, the reporter-trust gate admits the issue on its next poll and the stage engine records 015 → 010;
same permission as Hold, audited as `repo_item_accept_triage`, a no-op when already accepted);
**Mark needs-human…** (hidden once the chip is on;
merger or owner role, applies `needs-human` and a marker comment through the review pipeline's send-to-human endpoint);
**Open on GitHub**;
**Copy link**;
**Report this row…** (opens the *Report an Issue* form with the row's facts filled in — see above).

Entries you may not use are greyed with the reason in their tooltip, never hidden.
Confirmation and free-text input use the dashboard's own dialogs — no browser prompts.
Every action is an existing audited dashboard endpoint (the decision endpoint is `POST /api/repos/{owner}/{repo}/items/{number}/decision` and triage acceptance is `POST /api/repos/{owner}/{repo}/items/{number}/accept-triage`, see [api-reference.md](../api-reference.md));
none of them bypasses the hive's governance or merges anything.

#### Watch a PR (operator PR notices)

A PR row's ⋯ menu offers **Watch** to a viewer with read-write access and above;
once that operator watches the PR the same entry reads **Unwatch**.
Read-only viewers do not see it — the follow route is read-write and above, so the entry is hidden rather than greyed.
The action is this operator's own toggle, never the item's state: it posts `POST /api/pr-follow` with the row's `repo`, `number` and `watching`, which stores the follow against the caller's identity and records the change in the operator-action ledger as `watch` / `unwatch`.
The answer carries the shared row `result` (`action: watched | unwatched`, the PR as its target, one sentence on what happens next), so the toast and the row's acting caption behave like every other row action.
Nothing on GitHub is written: the notices are the hive's own.

A row this viewer watches wears a small eye badge (**watching**) beside the stage chip.
The badge is per operator: the SPA loads `GET /api/pr-follow` once for the signed-in viewer and refreshes it whenever the SSE `stage-tracker` frame carries a new `seq`, so another operator's watch never shows here and a change made from another tab or the admin MCP appears on the next publish.
Follows are deliberately not added to the shared `GET /api/stage-tracker` body — that payload is hive-wide, and a watch is not.
Which events a watch delivers, and on which channels, is the operator's own Settings → Notifications choice;
a watch only means those enabled events reach this operator for this PR until it merges or closes.
See [#25219](https://github.com/hivecommons/hive/issues/25219).

#### SHA-held issues

An issue held by the SHA-hold gate (`needs-sha`) is out of every agent lane, so its row used to read only "Open · since 11h".
It now wears the pill *Held: needs commit SHA* (hover: "Post a commit SHA in the issue, or waive this requirement.")
and the lit Open chevron carries the note *held: post a commit SHA* (#18866).
The row's ⋯ menu offers *Waive SHA requirement* to the roles that can release a `hold` (the verified owner role, or write permission on the repo;
greyed with the reason for anyone else).
Once waived the pill reads *SHA waived by <login>* and the menu item flips to *Restore SHA requirement*.
See `sha-waived` in the labels reference.
A `hold` keeps its own pill.

#### What a row tells you without a click (`tracker-cues`)

The owner's framing (2026-10-28): "Hive is doing the right things mostly;
we now need to keep the user informed of it — like a video game they can watch and see what happens easily."
Every row therefore reads, in this order, *where it is → whether work is happening on it → what it waits on → what just happened*, with at most three cue types drawing the eye and nothing else blinking.

**Where it is** is the lit chevron (the state pill).
**Working** — the chevron's icon turns slowly and the pill pulses only while a hive agent is actually on the item right now (the status payload's `agents[].lastAction` for the current round, matched to the row or to the PR shown on its row);
its tooltip then leads with *Working now: scout commented · 2m ago —* before the stage words.

A still chevron means **waiting**;
its tooltip already says where it stands and whose move it is (*Needs decision — … · Next move: human*).
**Acting** — from the moment you choose a row action the affected row (and the nested PR sub-row when the action targets it) draws faint stripes over its lit chevron and an *Approving… / Hive deciding… / Holding…* caption with a small spinner.
It stays until the lit chevron moves (an action that may not move the row, such as *Hold*, also ends on a new word, label or marker), stops at once on an error, and never lasts longer than 30 minutes;
the next paragraphs give the full rule.

**Event line** — one short plain sentence under the strip about the latest thing that happened to the row, from the difference between two tracker payloads (the poll / SSE refetch the tracker already makes;
no extra requests): *Hive: moved to CI / Review · 12s ago*, *Hive: fell back to Claimed — a reviewer requested changes* (a lower stage number reads as a fall only when the stage table's `falls_to` — the stage engine's regression rule — says so;
triage accepted 015 → 010, a decision made 085 → 080 or the author resuming 072 → 070 read *moved to*), *Hive: waiting on a person*, *Hive: hold released*, *You: approved*.

A row carries only its latest line.
**Show, then tuck** (owner, 2026-10-29: "show the hive comments when they are new for 30s.
then they should shrink to the left inside a hive-info icon … someone can click on the icon to expand the info for another 30s.
then it shrinks back again"): the line opens for 30 s (`STAGE_TRACKER_CAPTION_SHOW_MS`) from the moment it is written, then the text slides a few pixels left and fades (≈400 ms ease-in-out, a wipe from the right) into a small ⬡-i button (`.cue-event-ico`, `aria-label="Hive note"`) sitting where *Hive:* sat;
the line keeps one fixed height so the chevrons above never shift.
The button's tooltip holds the whole note and its age (*Hive: moved to CI / Review · 2m ago*) and is the only thing hover does;
a click (or Enter / Space) re-opens the line for another 30 s, a click while it is open tucks it at once (`aria-expanded` follows).
Each row has its own window but one shared timer fires the next tuck;
a hidden tab freezes every open window and gives the hidden time back on return, so a note is never spent unseen.
Tucked notes stay with the row until a newer line replaces them or the row leaves the payload (no 2-minute expiry).
Lines only arise from payload differences, so a freshly loaded page starts with no notes rather than a wall of open ones.
Under `prefers-reduced-motion: reduce` the toggle is instant.
⚙ → **Hive notes** → **Auto-collapse hive notes** (default on, `hive.tracker.notetuck`) turns this off: the line then stays open, lives two minutes and dims for its last third as before, with no button.
**Set back** — a row wearing `regressed` colours the line's lead red.
**Merged** — see *Merged (the chip, the ledger, the flight)* below.
The CSS class names are shared so the sibling Activity Monitor PRs (needs-human options, decision trail) compose on them: `cue-working`, `cue-acting`, `cue-event`, `cue-setback`, `cue-merged`, `cue-decision` (badge, sibling PR), `cue-spin` (the one spin keyframe), `cue-flight` / `ham-merged-count` (the glyph and the Merged chip);
the colour tokens `--cue-state`, `--cue-work`, `--cue-decision` on `.ham-row` are declared in the *Cue tokens* paragraph under [Let hive decide](#let-hive-decide) below.

Legend, in the operator's words: **working** (icon turns), **waiting on X** (still;
tooltip names X), **set back by Y** (red lead on the event line), **merged** (✓ glows, a bee rises to the Merged chip or off the top of the screen).
Under `prefers-reduced-motion: reduce` every cue animation stops;
the words stay.

#### Result toasts (`runRowAction`)

Every row action — *Let hive decide*, *Approve*, *Give direction*, *Close as superseded*, *Won't fix*, *Close issue*, *Approve direction*, *Send back to the hive*, *Accept triage*, *Hold* / *Release hold*, *Watch* / *Unwatch*, *Refresh from GitHub*, *Mark needs-human* — goes through one SPA helper, `runRowAction(action, row)`, which marks the row acting, sends the request, and renders a toast from the server's shared `result` object (additive on every endpoint's existing response: `{action, target: {repo, kind, number, url}, outcome, next, rule?, applied_at?}`, `action` one of `adopted | approved | recommended | closed | directed | refused | held | released | watched | unwatched | rescanned | triage-accepted | needs-human | noop-already-applied`).

**A row you acted on keeps moving until its chevron does.**
From the moment a row action is sent, the row's lit chevron shows moving stripes and the action's word, in the Simple and the Detailed view: *Hive deciding…* after *Let hive decide*, *Approving…* after *Approve* (`tracker-decision-mark.js`).
For a decision (`decide:*`, `gate:*`) they stay until another chevron lights, a later or an earlier one, or the row leaves the board;
new words in the same chevron do not end them.
An action that may not move the row, such as *Hold*, also ends when the chevron's words, a label or the marker change.
*Watch* and *Unwatch* change nothing on the row, so they animate only while the request runs;
*Refresh from GitHub* is not marked and its acting caption ends when the row changes or after three minutes.
A no-op on an action that is not a decision (a triage already accepted, a hold already on) stops the stripes too, and the hover says how long ago it was recorded.
The state survives refreshes, filters and a reload of the tab, and stops at once when the request fails;
a hive that is still deciding when the page stops asking has not failed, so the row keeps moving.
When the hive leaves the choice to a person, refuses, or reports no effect, it stops and the chevron's hover says what is owed: *Your decision is needed: …*.
After 30 minutes (`STAGE_TRACKER_DECISION_MARK_MAX_MS`) it stops and the hover says *Decision recorded 30m ago;
the row has not moved yet*.
Under `prefers-reduced-motion` the stripes are still.

The toast reads, in order, *what happened → on what → what happens next*: a headline naming the clicked row and, when it differs, the target (*Hive decided on acme/console#14938 → PR #14947: adopted (contributor offline)*), the outcome sentence, the ⚠ sentinel line when the head carries one, the *next* line (*The hive rebases and merges it unattended.*), an explicit ✕ and an *Open PR #14947 ↗* link.

An informational result (adopted, posted, held, a no-op) closes itself after **15 s** with the countdown bar described below — hover or focus pauses it, so following the *Open PR* link is never a race — and leaves earlier on ✕ or when the tracker reports the target row in a new stage, caption or chip set (or gone);
up to five such toasts stack for pending decisions.
A result that offers next actions (the stuck-decision options) is a prompt and stays until the operator answers.
A no-op says so plainly — a repeated *Let hive decide* repeats what was decided and when (*Approved at 12:01Z (a small, low-risk change on a green branch);
it is still taking effect*), other no-ops name theirs (*No change — …*);
the row keeps its acting state until it changes, because the earlier decision is still being carried out.
An error toast says what failed and why (*Hold failed on acme/console#7 — write permission required*) and is sticky but not tied to a row.

Every *timed* toast elsewhere in the dashboard (success / info / warning notices, an error given an explicit deadline, an in-flight toast resolved into its result) carries a 2 px countdown bar along its bottom edge, in the toast's severity colour at 40%, that drains from right to left over the toast's real lifetime.
Resting the pointer on the toast, or tabbing into it, holds both the bar and the dismiss timer where they are;
leaving lets them run on for exactly what was left.
Sticky toasts — errors, result toasts offering next actions, the login-URL copy surface — have no bar because they have no deadline.
The bar is decorative to assistive tech (`aria-hidden`) and stays visible under reduced motion, since a countdown is information rather than flourish.

Older hives that answer without `result` still get a toast built from the legacy fields.

#### Confirmations and "Don't ask again"

The skippable confirm dialogs — Approve (including a sentinel-flagged head: *⚠ Sentinel flagged security-relevant changes at 40a959b …*), Let hive decide, Close as superseded / won't-fix, Mark needs-human and the rest — carry a **Don't ask again for this action** box.
Ticking it and confirming stores `hive.tracker.confirm.<action>=skip` in this browser's `localStorage` (one key per action id, e.g. `hive.tracker.confirm.decide:delegate`);
later clicks on that action run at once.
**Close issue** is deliberately not skippable: every attempt confirms the exact repository, issue number and title before posting the optional comment and closing it.

Nothing the dialog would have said is lost: the result toast carries the same ⚠ sentinel line (it is per head, so skipping the confirm never skips the warning) and the one-line item summary.
Actions that need your text (*Give direction…*, *Send back…*, the superseder picker) always ask.
The ⚙ settings dialog's **Confirmations** section lists which actions are skipped and has one **Reset confirmations** button that turns them all back on.

#### Who is on it (actor icons)

The small icon after the lit pill's words names whose move the row is, and it comes from the payload — `stage_actor: {kind, login, since, why}`, derived server-side for every item and every nested PR — never from a guess on a login string.
`kind` is one of **hive** (⬡ honeycomb: a hive lane or agent acts next;
`login` is the agent when one is on it right now), **clanker** (robot head: a registered contributor agent must push), **human** (the person glyph the *Needs human decision* pill uses: the author, approver or a maintainer must act;
`login` names them when known), **bot** (cog: a non-hive automation account such as `github-actions[bot]` or renovate authored the PR;
the hive does not fix bot PRs, it waits for the bot's next run), or **none** (no icon: nobody is working on it — the pill's tooltip then reads *no one is working on this right now — <why>*).

`why` is a short sentence the tooltip appends after *Next move: <kind> @<login>*.
On *Needs human decision* (035 / 045) it says what is owed, not only that it is: *a human decision is owed — workflow path* — the lane reason in plain words (the same clause the row caption carries), else the decision's own question (`decision_needed.question`), else the bare phrase — so the 👤 marker never leaves the question unanswered.
The row hover says it once: when that why repeats the caption, the *Next move* line keeps only who moves;
the chevron hover, which has no caption line, carries the whole why.
(Older payloads without `stage_actor` on a human move fall back to the row's own reason: `human_merge_reason_text`, else `reason`.)
A `070` Fixing pill is only shown as **Fixing** when someone can fix it;
a bot-authored or unowned red PR reads its state in plain words instead — **Conflicting · bot PR**, **Red · nobody on it** — with the matching icon, so a row such as hivecommons/docs#500 (a nightly resync PR that conflicts with its base) no longer looks like active hive work.

Issues riding one covering PR take that PR's actor;
nested PR sub-rows carry their own.
While a live holder works a 070/072 PR the actor is the holder's, not the author's — the row's two faces and which one the holder takes are under *Live holder (070/072)* above (*Whose face the row wears*).

Every item whose next move is a person's also carries `stage_actor.human_reason`, one shared phrase of at most 40 characters that the lit chevron prints after its word: *PR in progress · #15759 needs a decision* on an issue riding a PR parked on a decision, *Needs human decision · workflow path* on the PR itself, *Ready for human merge · fenced files* at 090 (where the word already carries it, nothing is repeated).
The full question stays in the chevron's tooltip.
A test walks every stage, author kind and modifier and fails if a 👤 marker ships without a reason ([#15773](https://github.com/hivecommons/hive/issues/15773)).

#### Who holds it (claimant)

The icon says what kind of actor holds the row;
the `claimant` says *who*.
On a claimed or in-progress issue and on a PR from the moment it exists through its author's rework and adoption (any stage below the 080 merge gate — an unclassified or 030/040 PR lights **PR in progress** under its issue and names who is working it, [#15541](https://github.com/hivecommons/hive/issues/15541)), the payload carries `claimant: {kind, login, agent, hive, since, source}` and the lit chevron appends one short token after its word: a hive lane name (**Claimed · quality**), the lane and a short hive name when the claim came from another hive (**Claimed · quality@alchemy**, the `hosted-ibm-` prefix dropped), a contributor's connected hive (**Claimed · @bob's clanker**) or a person (**Claimed · @alice**).
`kind` is `hive-agent` (`agent` is the lane;
`hive` is set only when it is not this hive), `clanker` (`login` is the contributor the hive acts for — a registered contributor with a connected hive) or `person`;
`source` says where the identity was read: `claim-ledger` (the worker-claim ledger), `claim-comment` (the `hive:claim` marker, which carries the hive fingerprint), `assignee`, `kick-history` (the agent the status payload says is on it) or `author` (a PR's author or adopting agent;
a hive PR names the agent from its `-- hive:` attribution trailer, else its `agent/<lane>` label).
A PR row checks the worker ledger for a live claim on the PR itself before falling back to its author.
While a live holder works a 070/072 PR, an `author` fallback (or a missing claimant) is replaced by that holder, with `source` set to the holder's evidence: `role-work-claim`, `worker-presence` or `live-roster` (see *Live holder (070/072)*).
The chevron hover adds one line — *Held by: hive agent quality@hosted-ibm-alchemy since 3h ago (claim ledger)*.
When nothing names a holder the field is absent and nothing is added.
Nested covering-PR sub-rows carry their PR's `claimant`.
When the row's next mover is nobody (`stage_actor.kind: none`, the usual case for a PR still being worked), the chevron draws the holder's own kind icon in the actor slot — ⬡ hive agent, 🤖 clanker, 👤 person — so **PR in progress · scanner ⬡** reads exactly like **Claimed · scanner ⬡**;
the holder token truncates with an ellipsis before the one-line PR sub-row wraps, and a detour word that already names the holder (**Returned to @bob's clanker**) does not repeat them after the dot.

#### One row per PR

A pull request that closes several open issues (`Closes #A` and `Closes #B`) is drawn once, under the issue the server names in each linked entry's `drawn_under` (its `nested_under`, the lowest-numbered open issue it closes).
The other issues keep their own strip and show a compact **↳ #N · under #M** chip beside the title (tooltip: *PR #N covers this issue too;
its row is drawn under #M*) instead of a second identical sub-row, so hivecommons/hive#14921 appears once under #14910 and #14911 points at it.

Payloads without `drawn_under` draw as before.

The link reads both ways (hivecommons/hive#15806): the entry drawn under #A carries `also_closes` — the other listed open issues the PR closes (number, title, url) — and the PR's line wears a gray **also closes #B** pill beside the PR link, in the lineage-pill style (comma-separated for several, three numbers then **+N**, every number linking to its issue;
tooltip: *this PR also resolves #B (title)*).
The "↳ … under …" listing never carries it.

The issues one PR closes are one group of the list.
A secondary issue's row always sits right after its primary (#A, then #B — whatever the lead sort or a merge train would have put between them;
the group takes the primary's place in the order, several secondaries keep their lead order among themselves), indented as a child on a thin rail from the primary's pill to the last child's elbow.
Both rows are built from the primary's own listing of the PR — the secondary's copy is replaced by that object before the rows render — so the two chevron strips can never light different stages.
The **also closes** pill on the primary carries a caret (▾/▸) that folds and unfolds the secondaries' rows (the folded pill reads **+N**;
folded rows still count in the total), remembered per primary in `localStorage` under `hive.tracker.shared.collapsed`.
A secondary whose primary is not a row of the current list (filtered out, or on another page) stands alone exactly as before, with its **↳ #N · under #M** chip.

#### Produced, Moving, Merged, Net (the title bar)

The title bar carries four gauges after its buttons: three in the order work flows, then the net of what goes in and what comes out.
They are in the header, so a collapsed monitor shows them too.
Hover one for what it counts, the window and its last values;
a screen reader hears the same text.

- **Produced**: issues opened in the last hour in the watched repositories, open or closed since.
  An issue counts once, by GitHub's `created_at`.
  The hive learns of it from the published snapshot, a webhook's re-read or the closed sweep.
  On a repository that is not on GitHub, an issue opened and closed between two snapshots is missed: the sweep there reads merged pull requests only.
- **Moving**: `health.moving`, the number the health line prints as *Moving N*. It reads a dash when `decisions.one_rule.mode` is off, because the health line is then not counted.
- **Merged**: the entries of the merged ledger in the same hour, the source of the *Merged* chip's `X/hr`.
- **Net**: Produced minus Merged, as a signed rate per hour over the same window.
  `+4/h ▲` means the board is filling, `-11/h ▼` that it is draining, and `▬` that it is flat: at most 1 per hour either way.
  It compares issues opened with pull requests merged, so an issue closed without a pull request does not lower it.
  A dash when either number is not known.

The **Throughput** row of the left menu shows the same numbers as one badge, `produced/moving/merged` and the sign of Net:
`24/30/43 -` is draining, `43/30/24 +` is filling, and no sign is flat.
It changes with the gauges, whichever section is open, and stays hidden until the first payload.

Produced, Merged and Net draw 24 hourly points; Moving draws samples taken at least 15 minutes apart. A dash means the hive does not know the number yet, never zero.

One dot in the attention colour marks the gauge that is off, and its hover says why:

- on **Merged** when at least 10 rows were moving for the whole window and at most one pull request merged;
- on **Produced** when each of the last 3 hours opened more issues than it merged pull requests, with at least twice as many and at least 10 more in total.

As the section gets narrower the lines go first, then the words, and the numbers stay. On a phone the collapsed summary gives its place to the title.

`GET /api/stage-tracker` returns `flow{window_minutes, produced, merged, produced_series, moving_series, attention, sustained_hours}`.
The history is kept for 48 hours in `/data/flow-history.json`, beside the merged ledger, so the lines survive a restart.
Set the window with `dashboard.stage_tracker.flow_window_m` (default 60) and the hours with `dashboard.stage_tracker.flow_sustained_h` (default 3).

#### Merged (the chip, the ledger, the flight)

A thin bar at the top of the tracker — it stays pinned under the card header while the list scrolls, with the stage column header strip pinned just below it — carries the dashboard's bee glyph (the version card's bee, in a 28 px hit area;
the pill is no taller than the chips beside it) with **Merged** and the all-time count drawn as a **quiet odometer at rest, always** — one shallow inset track with a hairline border and faint dividers, a wheel per digit, tabular semibold digits at the chip's own type size, no thousands separator (#15543: the first drum's 18 px bevelled cells were "too big of font … the animation is perfect though" — the roll is unchanged) — every pull request the hive tracked that reached merged, *all time*, with *N today · N this week* beside it at the bar's usual size.
The number is the server's, not the tab's: the hive keeps a **merged ledger** at `/data/merged-ledger.json` (entries for 90 days, an all-time total that only grows, atomic writes, seeded on first boot from the audit log's `pr_merged` history with the PR throughput counter as the floor, then backfilled by the first closed sweep, which on such a boot asks GitHub for every PR closed in the last 30 days — merges by people and other bots the audit log never saw — instead of its usual one day;
so the ledger counts every merged PR in a configured GitHub repository, and its all-time number is expected to run above the hive-observed PR throughput counter it was seeded from) fed by the audit log's `pr_merged` lines — the hive's own merges on every path and the poller's observations of merges by people or other bots — and by webhook / closed-sweep snapshots of a PR GitHub reports merged, which carry the title and the merger's login within seconds.
A repository on another forge has no GitHub closed list;
its closed sweep reads the forge's recently merged pull requests instead (#25602) — Forgejo and GitLab, one page (50) of the most recently updated, best-effort on a backfill boot rather than the 30-day paged walk — so a busy forge's older merges may not be backfilled, while everything merged while the hive watches is recorded either way.

`GET /api/stage-tracker` returns it as `merged{today, total_7d, total_30d, all_time, recent[≤20], tz, day_start}`;
"today" rolls at midnight in the spoke's zone (`TZ`, else UTC) and the chip hydrates from it on the first render, so a reload, a new tab or a roll shows the same count (hivecommons/hive#15147 — the operator watched 4 become 0).
Within a tab the number never goes down;
a merge the tab just watched is added on top until the server's list carries it, and that list is also what settles a vanished row as *merged* rather than closed (alongside `recently_merged`), so a human's merge celebrates too.
A merge the tab watched is added to *today* only when it happened at or after `day_start` — the same rule the activity-detail widget applies with the `dayStart` it reads from `/api/widget/activity-detail` — so one witnessed before midnight stops counting toward today at the roll in both places, while it stays inside the rolling 7-day total.

**Click the chip** for a popover of the recent merges — number (linked), title, *by hive* / *by @login*, lane, time — and the 30-day total;
it is also where a merged row's trace lives once the row has left.
When a PR on the list merges its row does **not** simply vanish on the next refresh: it stays pinned for about 3.5 s, its ✓ cell glows amber, the event line reads *Hive: merged #14947 · by hive*, and — in the operator's words — "an animation originates from the item's row where the check mark is and flies up to the top of the browser border;
if the Merged pill is visible the animation stops there, if not we just see it go off the screen": a 🐝 (or **+1**, ⚙ → Merges → *Glyph*, `hive.tracker.celebrate_glyph`) rises out of the ✓ cell for ≈2 s on an ease-out with a slight arc, lands on the chip when the chip's box is inside the viewport (the count rolls up like a mileage odometer — each digit that rose slides up through the digits it passes over ≈0.9 s — with a soft scale-pop, and the merge zap, when sound is on, plays as it lands) or exits through the top edge otherwise (the count still rolls).

The roll belongs to a merge event, not to a number change (#25511): only a merge this tab saw — the same event set that flies the bee, plays the zap and raises the count — may roll the drum;
a change of the server's number alone (a ledger seed or history backfill on a boot, a repo whose rows are filtered out, a re-sort, a pagination change, a re-read of the same list) and the first draw after a page load set it at rest.
When the drum rolls, only the wheels whose digit changed roll (the rightmost always spins a full turn, carry wheels roll too);
the others keep their cell.
*N today · N this week* roll the same way, drawn plain;
a number that falls (today → 0 at midnight) and reduced motion swap instantly and the drum stays — the odometer look is the resting state, not an effect of the roll ("where is my odometer look and feel?", after #15409 had sized only the flying bee and drawn the roll as a 900 ms overlay over plain text).
The pill's width never changes mid-roll (the drum's cells set it).
The roll waits for the bee: while a glyph is in the air nothing on the drum moves — not the day/week line, not a total the server has already raised, not a merge over the flight cap — and the moment the last glyph lands (its `animationend`, or a timer at the flight's length when the event never fires) the drum rolls once to the final numbers and the zap plays;
several merges in one flight are one roll, not a queue (#15568: "the odometer should roll only after the bee animation finishes so it looks correlated").
It works at any scroll position (`position: fixed`, `pointer-events: none`).
At the same moment a **banner** appears at the bottom right — *✓ #15067 merged by 🐝 hive · 11/17 4:12 PM EST — fix: enable bulk delegation… (adopted, by hive)* — and stays until dismissed or for twice the configured `toast_info_s` (30 s at the default), draining a countdown bar along its bottom edge, stacked (newest at the bottom, at most five) when several merge together.
The date and time sit on the head line, where a long title cannot clip them;
they are the ledger's `merged_at` when it has the PR (otherwise when the tab noticed the merge), in the Display timezone and Time format chosen under Settings → Appearance.
A banner pushed out of the stack stops its countdown.
Each banner has **Show row** (scrolls to the row and glows it again;
once the row has left, says so and opens the list), **Open on GitHub** and **All merges**.
Merge detection survives a reload: the last observed PR states and the merges already announced are kept in `sessionStorage` (`hive.tracker.merge-session.v1`), so an open → merged transition that straddles a reload is still announced, and each merge is announced exactly once per tab.
A merge the tab never listed open — a PR opened and merged between two polls, one filtered out of the rows, or one merged while the tab was away — celebrates the same way when it enters the server's merged list freshly (merged at or after the tab's previous read);
before #25511 such merges were absorbed into the all-time count in silence, so toasts can now appear a little more often.

Several merges in one refresh stagger 200 ms apart with at most three glyphs in flight (the rest bump the count without flying);
a merged PR that is filtered out or on another page still counts and still gets its banner.
Under reduced motion nothing flies: the glyph fades in place, the count bumps, the row glows, the banners appear without sliding.
A PR drawn inline on its issue's row (the usual case — one covering PR, no sub-row) celebrates on that issue row: every row stamps the PR keys it draws (`data-ham-prs`) and the SPA remembers each PR's host row from the last payload, so the flight has somewhere to start from even when the merge also closes the issue.

The ⚙ dialog's **Merges** section has **Celebrate merges** (default on, `hive.tracker.celebrate`);
off, the row leaves as before and the zap plays at once.
**Test celebration** beside it closes the dialog, picks the first row currently in the viewport (scrolling one into view if none is) and plays one flight from it with a *(test)* banner — pop and zap, the count itself unchanged — so the effect can be checked without waiting for a merge;
under reduced motion it says so and only pops.

The row effect is reusable in the SPA as `celebrateRow(rowEl, {kind: 'merged' | 'closed-by-merge'})`.
Class names: `ham-sticky` (the pinned bar), `ham-merged-count` / `ham-merged-pop` (chip, popover), `ham-merged-ico` (the bee), `ham-merged-n` / `ham-merged-sub` (the counters;
each holds one `ham-odo` drum of `ham-odo-col` wheels — `ham-odo-roll` while one rolls — and `ham-odo-static` plates, with the value on `data-odo-value` and `aria-label`), `ham-merged-vel` (the merge velocity), `ham-merged-avg` (the average beside it), `ham-merged-proj` (the week/year projections), `ham-merged-spark` (the 24-hour velocity sparkline), `cue-flight` / `cue-flight-fade` (the glyph), `merge-banners` / `merge-banner`.

**Merge velocity, projections, and sparkline** — Beside the *N today · N this week* sub-line, the chip shows a **merge velocity** (`X.X/hr now`), its **24-hour average** (`X.X/hr 24h avg`), **projected merges per week** (`N/wk`) and **per year** (`N/yr`), and a **24-hour velocity sparkline**.
The rates come from the server's single `mergedLedgerVelocity` helper, over 60 minutes and over 24 hours, and the projections from the 60-minute one, so the dashboard chip, the activity-detail widget, and any other consumer agree by construction.

- **Velocity** (`velocity_per_hour`): merges in the last 60 minutes, divided by 1 hour.
  A quiet hive reads an honest `0.0/hr`;
  an older hive whose payload predates the field hides the rate entirely (never a fabricated number).
- **Average** (`average_per_hour`, `average_hours`): merges in the past 24 hours, divided by 24.
  Before the hive has recorded 24 hours of merges it covers the hours there are, rounded up to whole hours, and says so: `0.8/hr 4h avg`, with the reason in the tooltip.
  Nothing is extrapolated, and nothing is shown before the first merge ([#28903](https://github.com/hivecommons/hive/issues/28903)).
  Both rates keep a fixed width, so a new number moves nothing beside it.
  On a phone the average is in the chip's tooltip only.
- **Projections** (`merged_per_week`, `merged_per_year`): simple extrapolations — `week = velocity × 168`, `year = velocity × 8760`.
  They are labelled *projected* in the tooltip and `aria-label` with the basis: "Projected from the trailing 60 min merge rate" (the window is `velocityWindowMinutes`, never a hardcoded 60;
  the `aria-label` reads "Projected merges N/wk and N/yr" before the basis, so a screen reader hears what the numbers are).
  When velocity is absent (older hive) both projections are hidden;
  when velocity is a genuine zero they render `0/wk` and `0/yr` (the measured zero is an integer, the way the velocity keeps its `0.0/hr`).
  Formatting: one decimal under 10, rounded integers 10–999, thousands separators for 1000+ (so a hive at 2.0/hr shows ~17,520/yr with grouping).
- **Sparkline** (`velocity_series`): an hourly merges-per-hour series over the trailing 24 hours (24 buckets, newest last), built from the ledger entries.
  The series is real measurement — not a browser-sampled history.
  A live ledger always publishes it, so a quiet day renders an empty-but-present sparkline beside the measured `0.0/hr`;
  only an older hive whose payload predates the field omits it entirely.
  The sparkline uses the existing `.spark` vocabulary (`role="img"`, `aria-label` describing the series and its window).

On narrow widths (the `.ham-sticky` compact bar below ~480px) the projections and sparkline are hidden alongside the velocity and sub-line to keep the chip at a minimum 44px tap target without horizontal overflow at 360px.

#### Multi-select

The checkbox in a row's left gutter selects the row — and the checkbox in a nested PR sub-row's gutter selects that PR on its own, so one or more PRs under an issue can be picked without the issue or each other;
**Shift+click** selects the range from the last clicked row (sub-rows are in the range order right after their issue), **Cmd/Ctrl+click** toggles, **Cmd/Ctrl+Shift+click** adds a range to what is selected;
with a row focused, **Space** toggles it (Shift+Space extends).

Cmd/Ctrl- or Shift-clicking the row itself, away from its links, selects it too.
A selection bar appears above the list with the count, **Clear**, and the same actions for the whole selection — **Accept triage (N selected)** when every selected row is an issue waiting on a maintainer's triage (015 *Triage needed*, the `needs-triage` chip, or a 000-new reporter-trust hold): it leads the bar as the same `ham-lead-act` button a single row shows and heads the bulk ⋯ menu;
a mixed selection offers **Accept triage (k of N)** after *Decide…* with the hint *skips the N−k not waiting on triage*, and a selection with no such row does not offer it at all.
One click posts the per-item `…/items/{number}/accept-triage` endpoint once per eligible row, in order (PRs and already-triaged issues are skipped, never posted), each row showing the same busy chevron and *Accepting triage…* → *Actionable* transition as a single Accept triage, with one summary toast *Accepted N issues* (*Accepted k of N issues.
Failed: …* when any refused) — no new write path, the same gated label application as the row action;
*Decide…* (opens the group as a menu, *Let hive decide* first — each selected row gets its own delegated-decision job, see below), **Let hive decide (N selected)** (one click for the whole selection: one delegated-decision job per selected item, each nested PR sub-row by its own number, with one summary toast — "3 sent · 2 decided · 1 no-op", plus "· 1 failed" when any failed — and the per-action confirm / *Don't ask again* of *Let hive decide*), *Hold*, *Release hold*, *Refresh from GitHub*, *Mark needs-human…*, *Copy links* — each enabled only when it is valid for every selected row and otherwise greyed with the first reason ("Not applicable to acme/console#12", "Sign in with write access…").

Right-clicking a selected row acts on the whole selection.
Bulk actions run one request per row, in list order, under a progress toast ("Hold 2/5 — acme/console#12…");
the result toast lists each failure by row and the successes stand, after which the list and the status snapshot refresh (a hive-wide rescan is sent once per batch).
Selection is keyed on the row's item (repository, kind, number), not its node, so the live re-render keeps it;
a row that leaves the list — merged, closed, filtered or paged out — leaves the selection.

#### Needs-human popover

Every needs-human row opens one popover with the same fixed layout ([#24141](https://github.com/hivecommons/hive/issues/24141)): the row's ref and title;
**Why Hive is waiting**, one plain sentence (the server's `needs_human_why.reason`, so a filed-for-help, level-gate, hive-hold or 090 merge row explains itself even with no decision question);
**What you can do**, the main action first (the row's lead, then the next actions), followed by **Review on GitHub ↗** on a 090 row or **Open on GitHub ↗** elsewhere;
and a collapsed **Details** holding the stage, labels, markers, who asked and when, and the policy text.
**More ⋯** always closes the row of buttons: it opens the row's full menu, so every action stays reachable when the stacked head (≤ 1100px) folds the gate pill to its icon and a single verb.
The pill's status segment is the trigger wherever the row has a `needs_human_why`, not only where it has a `decision_needed.question`.

The marks are the same across the tracker: `↗` opens a GitHub page (you leave Hive), `…` opens a dialog or confirm in Hive first (such as *Close issue…*), and no suffix acts now in Hive.
`↗` also rides a row's `#N` links and the **Review on GitHub** / **Open on GitHub** menu entries.

The buttons run the row context menu's code path (`runRowAction`), so the same result toast and in-flight chevron apply.
The popover stays open while the pointer is over it or its trigger, pins on click or focus, and closes on Esc (focus returns to the trigger), click-away, scroll or resize.
The text comes from the tracker payload's `needs_human_why` (`source`, `reason`) and, when the row has one, `decision_needed` (`question`, `asked_by`, `since`, `blocker`, `blocker_reason`, `options[] {action, label, enabled, reason_if_disabled}`), whose `action` ids are the context menu's own (`decide:delegate`, `decide:approve`, …).

#### Hold pill with provenance

When the hive can say who set a row's `hold` label and why, the pill does not read a bare *hold*: it reads **Held by hive · reporter trust (issue #15017 by @Karibhou, contributor)** when the hive's own reporter-trust gate ([#9665](https://github.com/hivecommons/hive/issues/9665)) set it, **Held by hive** when the hive set it for another reason, or **Held by @login** when a person added the label;
a hold the hive cannot attribute keeps the plain *hold* word.

The hover text repeats the pill, says since when, and for a hive-set reporter-trust hold explains that the hive set it itself and that *Release hold* lifts it.
That same pill opens the needs-human decision popover: its question reads *The hive held this PR itself for reporter trust (issue #N by @X, contributor).
Release the hold, or keep it?*, **Release hold** leads the buttons (enabled), *Let hive decide* waits until the hold is released, and `blocker_reason` is `hold:hive`.

A person's hold names them in the blocker instead (*On hold (set by @login) — the hive does nothing until the hold is released.*).
The data rides the tracker payload as `hold {by, source, reason, since, issue, reporter, association, pill}` on the item and on each nested `linked_pr`;
`by` is `hive` or the login of the person whose label event set it, `source` is `reporter-trust` or `label`.
It comes from the stage-label pass, which reads the hive's `<!-- hive:reporter-trust-metadata -->` notice and the newest `hold` label event ([#15020](https://github.com/hivecommons/hive/pull/15020): a hive-authored PR sat 49 minutes as *hold +1 · Needs human decision* with no way to tell that the hive had held it two seconds after opening it).

A hive-authored PR never keeps a hive-set reporter-trust hold: the same pass releases it, so the pill is normally seen only on contributor PRs.

#### **Merge queue pills — legend**

Stages 080, 095 and 100 share the **Merge queue** column (the column was *Merge gate* until [#15395](https://github.com/hivecommons/hive/issues/15395);
ids, classes and JSON keys — `merge_gate`, `trackerColumnMergeGate` — keep the old name) (060 *reviewed* is pre-admission — it can still regress to 070 — so it lights **CI / Review** with the word *Review passed*), but they do not mean the same thing.
Use the stage word and live detail, not the presence of a working glyph, to judge merge progress ([#15073](https://github.com/hivecommons/hive/issues/15073)).

Every PR at the gate now carries `merge_gate: {state, reason, sweep_running, last_sweep_at, next_sweep_at, soak_until, soak_over}` in the payload (mirrored on the issue's nested `linked_prs`;
the countdown is worked out in the page from the end time, never shipped as seconds left — and the 095 caption ships without its countdown, the page appending the words from the same end time — so an unchanged board keeps its ETag, #28840;
the merge train's estimate `eta_s` / `eta_at` / `eta_basis`, the head reason's countdown words and `stalled_s` are still served but left out of the ETag hash the same way `generated_at` is, so a train riding a quiet board does not move it either), and the lit chevron reads one word per state, in pipeline order, with the live detail after a `·`:

Every state whose only remaining step is the merge itself reads the one word **Queued for merge** ([#16653](https://github.com/hivecommons/hive/issues/16653): three adjacent approved rows read *Ready for auto merge …*, *Approved · hive will…* and *Approved · merge queu…*).
What tells them apart is the short, actionable qualifier after the dot — *· next pass in 42s*, *· checking now*, *· soak 12m left*, *· 2nd of 6*, *· after CI*, *· needs rebase*, *· branch protection pending* — and nothing else comes before the dot.
The tooltip keeps the full explanation: who approved, when, which mechanism merges it, the ETA when known.
A recorded approval ([#15126](https://github.com/hivecommons/hive/issues/15126)) reads **Queued for merge · next pass** (Approve / Let hive decide) or **Queued for merge · after CI** (Approve and let hive merge while checks still run).
*Soaking*, *Merging*, *Rebasing*, *Needs human decision* and a *Merge failed* a person must fix stay their own words — they are not "waiting for the merge".

| stage | pill word | detail after `·` | glyph before the word (tooltip + `aria-label`) |
| --- | --- | --- | --- |
| 060 reviewed — drawn in the **CI / Review** column, not the merge gate | **Review passed** | the lane's own recorded reason, in the operator's words — *CI in progress* (`N check(s) still running`, `check-pending`), *checks unreadable* (`checks could not be read`), *soak 30m remaining* (pre-admission soak); *waiting for merge admission* when the payload carries no reason | 🕓 clock — *Review passed, not yet admitted to auto merge — CI still running (build-and-test). hive re-checks the gate on its next pass in 3m. A GitHub event on the PR (check run, review, push) triggers a pass sooner. Last checked 2m ago.* |
| 080 awaiting merge admission | **Queued for merge** | *next pass in 42s* (counts down in place; *pass due now* once past) | 🕓 clock — *Approved and green; waiting for hive's next merge pass — next pass in 42s. …* |
| 095 pre-merge soak | **Soaking** | *7m left* (counts down in place; *complete* once past — the row never says "0s left") | 🕓 clock — *Head abc1234 must sit 30 minutes without new commits before the hive merges it · 7m 10s left · soak ends 8:42 PM*; past the window *… soaked since 8:42 PM. Soak complete — merges on the next pass (next pass in 3m).* Caption *Admitted by the automerge lane; soaking — 7m left* — shipped as *…soaking* with no countdown in it, the page appending the time left from the soak's end (#28840) — / *… soak complete — merges on the next pass* ([#15575](https://github.com/hivecommons/hive/issues/15575)) |
| 095 soaked and the lane's pass is on it | **Mergeable** | *merging now* | ⟳ spinning — *… Mergeable — merging now.* |
| 060/080 while a pass is evaluating this PR | the stage's word | *checking now* | ⟳ (static) — *hive is checking this PR now.* Never the word *sweep* — the lane's internal name, not a state ([#15575](https://github.com/hivecommons/hive/issues/15575)) |
| 080 in a merge train (`merge_gate.state: queued-behind` / `front`) | **Queued for merge · 2nd of 6 · ~4m** / **Queued for merge · 1st of 6** (ordinal place of the queue length and countdown; **· train main.go** appended when more than one train is on the page; **Merge queue · stalled — waiting on #15253 (waiting for CI) · 3h** once stalled) | *~4m* (counts down to its estimated turn from `merge_train.eta_at`; *any moment now* once past; *running late* past twice the first estimate; nothing while the head is on a person or CI) — the words never change with the sweep | 🕓 clock, or ⟳ spinning while a sweep evaluates it — *Behind #15253 (soaking, 12m left) and 1 more. Hive merges one at a time, in order. Estimated turn: ~25m (2 ahead · head soaking 12m · next pass in 40s). Checking now… Last checked 12s ago.* |
| 100 merge queue | **Merging** | — | ⟳ (static) — *Admitted and soaked; hive is merging it now (GitHub merge queue / merge window).* |
| any stage while hive's merge call is in flight (`merge_gate.merging_since`, `merge_path`) | **Merging** | *merge call in flight*, then *merge landed* while the SPA holds the row | ⟳ (static) — *hive is merging it now (automerge sweep) — the merge call has been in flight since 3s ago.* |
| any stage after GitHub refused hive's merge call (`merge_gate.state: merge-failed`, `merge_failed`, `merge_failed_kind`, `merge_failed_text`, `merge_failed_at`) | **Merge failed** — or **Queued for merge** when the lane clears it on its own next pass (*· needs rebase* after the head moved, *· branch protection pending*) | the refusal translated to a short phrase — *not allowed*, *review required*, *merge method off*, or *retrying* while the sweep is on it; never GitHub's raw text | 🕓 clock — *hive tried to merge this (maintainer merge from the dashboard) 9s ago and GitHub refused — branch protection blocks it. The lane re-evaluates it on its next pass. Details: 405 Pull Request is not mergeable* |
| a queue/gate stage after the merge call drew *N of M required status checks are expected* (`merge_failed_kind: checks-pending`, `merge_failed_checks`) | **Queued for merge** | *after CI* (the check count rides the hover) | ⟳ while the sweep is on it, else 🕓 — *hive tried to merge this (automerge sweep) 1m ago before its required checks had reported — 4 required checks haven't finished. It merges once they pass.* |

A live merge call or actual queue-stage refusal lights the **Merge queue** column.
A premature merge call refused for pending PR-head checks does **not** admit a PR still at 050/060: it remains **CI / Review**, and the earlier refusal is retained as history rather than current CI proof.
A merge-train ticket does not change that placement;
forge-owned queue entries and synthetic candidate validation remain separate observations.
The chevron column follows the **current** state, never the highest stage the row once reached: a PR at 070 fixing, 071 needs-author, 072 returned-to-contributor, 074 adopted-by-hive or with a red required check lights **CI / Review** even while a stale `merge_gate` (`merge-failed` from the attempt that found the conflict) or a planner-ordered `merge_train` still rides on the record (hive's own #15574 read *Fixing · conflicting* under Merge queue with the caption *fell back to Fixing — … — conflicting*;
the maintainer: "why is this in merge queue if it is being fixed?").
The "fell back to …" caption keeps the history;
the column follows the fallback.
Go's `stageTrackerItemColumn` and the SPA's `stageTrackerAnchor` apply the same precedence;
the 085 decision park is the exception that rides no train yet stays at the gate, where the person decides.

A refusal is scoped to the head it failed on.
Once the PR head moves (merge-from-base, a new push) or the record falls back below 080 to wait on CI (`required-check-pending:*`) after the refusal, the chevron reads the live stage word (**CI running · build-and-test**, **Review pending**) and the refusal survives only in the hover — *merge attempt on previous head 92d4cef failed: branch protection* (`merge_gate.prior_head_merge_failed`, `prior_head_merge_failed_kind`, `prior_head_merge_failed_text`, `prior_head_merge_failed_at`, `prior_head_merge_failed_head`).
The chevron and the caption never disagree about whether a merge is failing now ([#15611](https://github.com/hivecommons/hive/issues/15611);
hive#15574 read "Merge failed · branch protection" over a caption waiting on CI for the new head).
| 110 | **Merged** (the ✓ cap) | — | — |

#### Merging is held for the toast's lifetime

Every merge path (sweep, dashboard *Approve and let hive merge* / *Merge PR…*, relay, forge) registers its attempt in `pkg/github` before the GitHub call and its outcome after.
The tracker reads this registry on each build: it shows 100 **Merging** with `merge_gate.merging_since` during the call, or **Merge failed** and the refusal reason.
This makes even a merge completed between 30-second polls visible ([#15245](https://github.com/hivecommons/hive/issues/15245)).

The SPA keeps a hold per PR from the first moment it saw *Merging* — or, for a merge it never saw coming, from the poll that reported it merged — and for `STAGE_TRACKER_MERGING_HOLD_MS` (= `STAGE_TRACKER_MERGE_BANNER_MS`, 30 s) the row stays on the board at 100 *Merging · merge landed* before it advances to ✓ and the banner, glyph flight and chip bump fire.
A refused merge drops the hold at once.

An **issue row** whose covering PR is at the gate reads the gate from that nested PR (`linked_prs[].merge_gate`), so the issue row and its PR sub-row always show the same word and detail;
the issue's own lane reason — *open PR #15090 covers it (PR at 060-reviewed)* — is never a gate reason and never appears in the pill (it did briefly after [#15084](https://github.com/hivecommons/hive/pull/15084), as a two-line clipped pill — [#15101](https://github.com/hivecommons/hive/issues/15101));
it leads the glyph's tooltip instead, as *Open PR #15090 covers it · its PR is review passed · waiting for merge admission — Review passed, …*.

No glyph on a chevron or pill rotates ([#15187](https://github.com/hivecommons/hive/issues/15187)): the ⟳ sweep glyph and the *working* glyph are static icons whose tooltips say what the hive is doing.
The glyph is drawn for **every** row on the gate, so two rows in the same state always look the same;
the ⬡ / 🤖 / 👤 icon *after* the word is whose move it is (`STAGE_TRACKER_ACTOR`), unchanged.

The *working* spin (an agent on the item right now) stays a separate cue and now also carries its sentence as tooltip and `aria-label` (*Working now: reviewer reviewed it · 2m ago*).
`next_sweep_at` comes from the automerge lanes' sweep clock (`automerge.SweepSnapshot()` — the next periodic floor pass, 5 min event-driven or the legacy 10 s tick);
webhook-named passes run sooner, which the tooltip says.
`last_sweep_at` is the stage record's `last_seen` (when a lane last evaluated the PR).

#### Every ask has its action (the lead entries)

The menu exposes the action the row is asking a person to take ([#15078](https://github.com/hivecommons/hive/issues/15078)).
Whenever a row — an issue row whose one nested PR is parked, or a PR sub-row — is in a state that asks a person for something, the ⋯ menu **leads** with the matching action(s), taken straight from the payload's `decision_needed.options`, each with its consequence as the hint;
the generic entries (*Decide…*, *Hold*, *Refresh from GitHub*, *Mark needs-human…*, *Open on GitHub*, *Copy link*, *Report this row…*) follow under a separator, and the needs-human popover shows the same options with the consequence under each button (`ham-decision-consequences`).

A Go table test (`TestStageTrackerNeedsHumanStatesCarryAnAction`) keeps every state `stageTrackerNeedsHuman` flags on a non-empty options list with at least one enabled action (or a disabled one whose `reason_if_disabled` is plain words), and renderer tests (`TestStageTrackerRowActionsLeadWithDecisionOptions`, `TestStageTrackerIssueRowWithNested090PRCarriesAllThree` — the issue row over its one nested 090 PR carries Approve and let hive merge, Merge PR… and Let hive decide) keep the menu leading with them.
*Let hive decide* is on every needs-human state: where the hive cannot act it says so in plain words through the no-effect toast instead of silently recording a decision.

State by state:

| State the pill shows | Lead actions in ⋯ and in the popover (consequence) |
|---|---|
| PR at 090 *Ready for human merge* | **Approve and let hive merge**, **Merge PR…**, then **Let hive decide**, followed by other applicable actions. Merger/owner role and confirmation required for merge actions. Read [the 090 action reference](#choose-an-action-at-090) before using a trust override or re-authoring. When the row also wears **needs rebase**, **Rebase, then merge as maintainer** takes the direct-merge slot (below). |
| PR at 085 *Needs human decision* | Let hive decide · Approve · Give direction · Close as superseded · Close as won't fix · Hold (unchanged). |
| PR at 085 or 090 that also wears **needs rebase** (behind or conflicting with its base) | **Rebase, then merge as maintainer** replaces *Merge PR…* — a plain merge would be a GitHub 405 — with the consequence *hive rebases #N onto base, waits for CI, then merges it with your approval on record; you'll get a toast when it lands or if the rebase conflicts*. The click records your approval first (/lgtm + /approve in your name), but only after checking the head: a head that is not the one the row showed is refused first, and the approval is pinned to the head just read, so a commit pushed in between refuses it; then it arms a follow-through and kicks the rebase (GitHub update-branch for the hive's own PR when it is merely behind; otherwise the fixer lane, which now owns a parked PR with an armed follow-through); the endpoint answers `202 rebase-queued` and the toast reads *rebase queued, merge to follow*. The row then reads **Rebasing → merge queued (approved by @you)** with the working cue, *Rebased → waiting for CI, then merge* once the head moves, and the normal merge-gate pills after that. On green the hive merges the rebased head with your approval attributed — only a head the hive itself produced counts as the rebase; a head someone else pushes after your click settles the action as *failed* (*the head moved after your approval*) with **Approve the new head & merge** · **Close as superseded** as the ways out, nothing merged. On a conflict (or CI red, or no rebase within 2 h) the action settles as *failed* with the conflicting files and two ways out — **Adopt into fresh branch** · **Close as superseded** — on the row's badge and in a note on the PR. The ledger's `last_operator_action.followed[]` carries each step (`approval-recorded` → `rebase-kicked` → `rebased` → `ci-green` → `merged`, or `failed`). ([#14822](https://github.com/hivecommons/hive/issues/14822)) |
| PR (hive-authored or a trusted author's) that is **conflicting** with its base | No click needed: the fixer lane rebases it on the hive's behalf (unless it is a merge-train member waiting its turn behind a front with `auto_merge.pr_overlap.outside_trains_first` on — then the train rebases it when it reaches the front, [#26263](https://github.com/hivecommons/hive/issues/26263)), and the gate pill reads **Rebase queued · attempt n/2** until a worker is handed the attempt, then **Rebasing · attempt n/2** (spinning) — each fixer push that GitHub still reports dirty is the next attempt. After two the hive stops: the pill reads **Rebase failed · 2/2 — needs a person** and the row's menu still offers *Adopt into fresh branch* / *Close as superseded*. A merely `behind` PR gets GitHub's update-branch from its merge lane even while it wears prow's stale needs-rebase label. **Approve** on such a PR records the approval and opens the rebase episode in your name — the toast reads *Approved — #N conflicts with base; hive will rebase it next pass (attempt 1/2)* with a **Rebase, then merge as maintainer** button, never "the merge gate takes it from here"; the *Approving…* cue stays until the lit chevron moves. ([#15103](https://github.com/hivecommons/hive/issues/15103)) |
| Issue at 045 *Needs decision* (direction) | Let hive decide · Give direction · Approve direction · Send back to the hive · Hold (unchanged). |
| Human-authored PR at 071 *Needs author* (or a legacy 072 pending reconciliation) | Let hive decide · Close as superseded · Close as won't fix · Hold — Hive never rewrites a person's PR, so the choice is wait or close. |
| Contributor-agent PR at 072 *Returned to contributor* (or legacy 071) | Adopt now / Reroute when the takeover rules allow them; see [Adopt now / Reroute](#adopt-now--reroute-072-071). Hive's own PRs use 070 Fixing, not this hand-back path. |
| `needs-human` label set by a person or the hive (any stage) | **Resolve — lift needs-human** (removes the label; on a PR also leaves the hive's /lgtm + /approve, on an issue a `/hive approve`) · Let hive decide · Hold. |
| `hive:unauthorized` | **Refresh from GitHub** (re-reads GitHub; the hive resumes and clears the label once you did the step on GitHub) · Let hive decide · Hold · Mark needs-human. |
| 015 *Triage needed* | Accept triage · Let hive decide · Hold · Mark needs-human. |
| Hold set by an operator | **Release hold** leads; the state's own options stay listed but disabled with *Release the hold first*. |
| Any other stage the hive leaves to a person | Refresh from GitHub · Let hive decide · Hold · Mark needs-human, with the question naming the stage. |

#### Choose an action at 090

These are different operations, not interchangeable approvals:

| Action | Effect and result |
| --- | --- |
| **Approve and let hive merge** (lead) | The default way a maintainer exercises their last word on an untrusted-author PR. Records your owner decision as an APPROVE review, admits the head (`admitted_by: operator-approval:<you>`) and adds the automerge label — on a Prow repository, Prow's `approved` label beside `lgtm`, since Tide needs both; the hive's auto-merge sweep merges it through its own App on the next tick once CI is green — soak and the self-merge ban still apply, and the merge comment names you. On a base the hive lands with [merge trains](../hive-merge.md#the-train-pull-request-one-pull-request-lands-a-train) it asks for a place in line first ([#28920](https://github.com/hivecommons/hive/issues/28920)): a PR it puts in line still gets its labels, as the record of the approval — the line's `lands-with-merge-train` label keeps them from merging anything — and a PR already in line gets the automerge label and not `approved` ([#27720](https://github.com/hivecommons/hive/issues/27720)); the PR lands with the next train, or alone once its wait for a partner (`partner_wait`) runs out. Every other PR is approved as before. Inline lead button: *Let hive merge*. Toast: *queued for merge — hive merges it on its next pass once CI is green*; badge: `queue-merge`. Refused with `409`, writing nothing, when a gating check on the head is already red — the DCO sign-off included — and the refusal names the check; checks still running do not refuse ([#25635](https://github.com/hivecommons/hive/issues/25635)). |
| **Merge PR…** (secondary) | Merges #N into its base now through Hive's identity, attributed to you in a PR comment, but only after re-reading the PR at click time. Nothing is merged and the refusal says why (`409`) when the head is not the one the row showed, when its checks could not be read, when no CI checks reported on it (an unbuilt head is not green), when a check failed (the DCO sign-off included), or when a check is still running. On a row that needs a rebase it reads *Rebase, then merge as maintainer*; the head check still applies there, so a stale row never approves and rebases a commit you did not see. Leads only when queueing is greyed (a breaking change hive never merges, or a head somebody already admitted). Audit: `repo_item_decision_merge`, `source: dashboard`. Toast: *merged*; badge: `merge-now`. |
| **Let hive decide** | At 090, does **not** run the delegation policy. It returns a no-effect explanation, such as *I can't merge this: author @Karibhou is untrusted on hotshot — …*, with the two approval actions and the 👥 Contributors remedy. |
| **Re-author as hive PR** | A separate, explicit choice when the commit check finds missing `Signed-off-by`: re-home commits on a signed-off Hive branch and open a superseding PR, not merge the original as-is. Disabled with a reason on a person's PR. |

Both merge actions require the **merger or owner** role and confirm first;
*Don't ask again* is supported.
**Give direction** is available only on Hive-authored PRs.
Close as superseded, Close as won't fix and Hold remain available when applicable.

Either approval overrides the trust gate **for that head** ([#15136](https://github.com/hivecommons/hive/issues/15136)).
The stage record gets `admitted_by: operator-approval:<you>`.
The contributor lane takes the head as-is after checks and soak;
adoption/supersession is refused while admission stands.
The row says *not adopted: a maintainer approved this head;
the hive merges it as-is*.
The 090 tooltip/popover names the approver and a second approval is disabled.

Missing sign-offs are disclosed **before** acting, in the blocker line and both approval confirmations: *2 of 3 commits have no Signed-off-by, so a required DCO check refuses the merge*.
Approval does not repair that check.
The separate re-author action and caveat are covered by `TestStageTrackerReauthorAndApprovalCaveats`.

#### "Untrusted author", in plain words

The 090 pill's tooltip says *why* the author is untrusted and *what would make them trusted*, per reason code.
For `contributor-lane:author-association` (hotshot#317), it explains that @login has neither a GitHub owner/member/collaborator association nor a trusted/merger tier in this Hive's contributor registry.
Hive will not merge their PR unattended.

To trust that author for unattended work, give them a trusted or merger tier under **👥 Contributors** (`auto_merge.contributor_lane.require_tiers`), or add them as a repository collaborator on GitHub.
Until then, a maintainer chooses **Approve and let hive merge** (hive merges on its next tick once CI is green, attributed to the maintainer) or **Merge PR…** from ⋯.

Other reason codes name their own remedy:

| Reason | Where to check |
| --- | --- |
| `untrusted-author-role` | Merger role under ⚙ Security / `dashboard.authorized_users`. |
| `author-permission-missing` | `auto_merge.trusted_authors.require_github_permission`. Approving the pull request releases it for that head; it is not shown when the contributor lane trusts the author ([#28162](https://github.com/hivecommons/hive/issues/28162)). |
| `fork-non-member` | The fork author's membership restriction described by the tooltip. |
| Claim-tier / no-claim / unverified-claim family | The tier under 👥 Contributors. |

Hive App PRs are never “untrusted” here: this lane's refusal names a human author. The popover uses the same explanation as the tooltip.

#### Cue tokens

The three cues of the legend above (state pill, working spin, decision badge) share one `tracker-cues` CSS block on `.ham-row`: `--cue-state` (what the row waits on — the pill and this popover), `--cue-work` (the hive is working right now — the chevron spin), `--cue-decision` (what people and the hive decided — the history badge).
Nothing else blinks;
motion stays in the 150–300 ms range.

### Let hive decide

#### What it is

*Let hive decide* is the first entry under *Decide…* on a row parked at *Needs human decision* (an issue at 045, a PR at 085, or an issue whose nested PR is parked there), and under *Decide…* in the selection bar for a bulk run.
It asks the hive to make the decision itself, as the owner's delegate, under the owner's standing operating rules — and to record it exactly as a human decision is recorded: a `/hive decision <text>` comment on the item (plus the queue approval on a PR head when the decision is to release the PR), the parking labels lifted, `triage/accepted` added where it applies, and the stage engine's un-park logged with the requesting operator named.
That recording contract is the parked-item one.
The same button also stands on its own in an unparked early-stage issue row nobody is moving (*An issue nobody is moving asks too*, under *Simple and Detailed rows*): there it is not a recorded decision — the hive posts one sentence on the issue, deliberately carrying no `/hive decision` line so the un-park sweep cannot act on it, moves the issue only as its standing rules already allow (lifting `blocked`, releasing a stale claim, closing verified work, accepting a proposal) and changes nothing else.

The item leaves 085/045 and proceeds without the owner.
The action is audited as `repo_item_decision_delegated` (or `repo_item_decision_delegated_failed`) and the **Decisions log** shows those rows with a *delegated* badge so delegated and human decisions can be told apart and counted.
A `security-read-only-scopes` release also writes `repo_item_decision_delegated_read_only_scopes`, naming the exact permission lines it let through.

#### How it runs

1. The preview opens at once as a skeleton: the title, the item, **Asking the hive…** and placeholder lines (still under *prefers-reduced-motion*).
   **Cancel** works straight away;
   **Let hive do that** stays disabled until the plan lands and fills the dialog.
   Until then the row's *Let hive decide* button and its caption read **Asking the hive…** too, and a second click (button, ⋯ entry or popover) opens nothing.
   If the plan fails, the dialog says so inline — no toast, no browser alert — and says *which* hive could not preview and *why*, in that hive's own words: the item is no longer open (merged or closed after the row loaded — refresh, nothing to decide;
   no Retry), GitHub rate-limits the hive (*Could not preview owner/repo#N: GitHub API rate limit for this hive is exhausted;
   resets at 17:32Z* — wait until then before **Retry**), GitHub failed a read the preview needs after the hive's own retries (how many, over how long — **Retry**), the hive has no GitHub client configured, or the hosted gateway answered 502/503 in the hive's place (restarting — retry in a few seconds).
   The last line always says that **Let hive do that** stays off until a preview loads: the hive never records a decision it could not preview (hivecommons/hive#16776, where every one of those read as a bare *hive unavailable*).
2. Read the one-time explanation and confirmation. **Don't ask again for this action** is optional; reset it in ⚙ → **Confirmations**.
3. The row reads **Hive deciding…** while the job runs.
4. Read the persistent result toast. It says what was decided and what happens next; it stays until the target row changes state.
5. If the result has not happened, use [When the decision doesn't take effect](#when-the-decision-doesnt-take-effect), rather than treating an approval as a completed merge.

Permission is the same as **Hold**: owner, or a signed-in user with repository write access. The recorded decision names the requesting user as the person who delegated it.

**Multiple PRs.**
An issue with two or more open nested PRs offers **Let hive decide — all N PRs**.
It never silently chooses one ([#15009](https://github.com/hivecommons/hive/issues/15009)).
Each PR has its own job and result toast;
the issue toast summarizes them.
For example: “Decided each of the 2 nested pull requests: #15017 approved (small low risk);
#15020 no change (already decided).”
The next-step summary can read “2 sent · 1 decided · 1 no-op.
Each PR's own toast says what happens next.”
A PR whose CI is running or whose review is incomplete on its current head is skipped, not decided ([#18889](https://github.com/hivecommons/hive/issues/18889)): it gets its own `no-effect` result (rule `mid-flight`, nothing written) and the issue toast words it “#15020 skipped (CI running 1/4)” and adds “· 1 skipped (CI or review still running)” to the summary;
the button itself says “skips N still running”, and is disabled with the reasons when every PR is in flight.
The aggregate fails only if every PR failed.
With one nested PR or none, the issue's own decision path is unchanged.

**Request/response reference.**

| Detail | Contract |
| --- | --- |
| Start | `POST /api/repos/{owner}/{repo}/items/{number}/decide-delegated`; body `type` (`issue` or `pr`), `reason`, `caption`, `sentinel_reason` carries the row's park explanation, and `chosen` — the preview dialog's button label — records the person's confirmation of the previewed decision, so a close of a person's own pull request is carried out only when the dialog previewed that close; the `prs` fan-out does not pass it on. |
| Multiple PRs | Send `"type": "issue"` and `"prs": [15017, 15020]`. Without that hint, the server reads `linked_prs`. Jobs are keyed per PR; `GET …/items/{pr}/decide-delegated` reads the individual job. |
| Already running | A second start answers 409 with the running job, rather than deciding twice. |
| Poll | `GET` the same job URL until `done` or `failed`. `done` with `result.action: "no-effect"` and rule `mid-flight` wrote nothing: CI or review is still running on the head. |
| Failed after the 202 | The hive leaves one comment on the item saying the decision did not finish, and why; the same when a hive restart interrupted it, or when an approval was recorded in the hive but not fully written to GitHub. |
| Result | `rule`, `action`, `target`, `outcome`, `next`. A multi-PR response adds `items`, each with `number`, `type`, `status`, `decision`, `notes`, `error`, `result`, and a summary `result.action: "decided-each"`. |
| Already applied | Nothing written. Inside the effect window the answer is `action: noop-already-applied`: *<Plain action> at <time> (<plain rule>); it is still taking effect*, with the expected effect and its deadline (an approval a person must merge says only *<Plain action> at <time> (<plain rule>)*). A decision that left the step to you answers `action: recommended` instead — *Hive cannot do this; you need to: <step>.* Past the deadline the answer is `action: no-effect` ([below](#when-the-decision-doesnt-take-effect)). |

A job gathers the item's title, body, labels, author and state;
PR mergeability and changed files;
whether it is Hive-authored;
the author's repository permission (trusted means write or above);
sentinel and park reasons.
It runs the policy through the same GitHub helpers as manual decisions.

A successful adoption toast can read *Hive decided on acme/console#14938 → PR #14947: adopted (contributor offline) — Adopted acme/console#14947 in supersede mode as #14977.
The hive rebases and merges it unattended.*
That describes the intended continuation;
the result/effect checks still apply.

#### The policy

The rules live in one place — `src/pkg/delegatedecision/policy.go` (`PolicyText`, the owner's words verbatim, including the contributor-adequacy rail adopted in #13998;
the Go rules beside it implement them) — so the dashboard, docs and any future LLM-backed decider share the same text.
In short: be decisive and, except for the safety rails, never ask the owner a question back;
pick the option that keeps work moving and is reversible.

**PRs:** prefer an adequate contributor PR over a hive duplicate (a mergeable, current competitor prompts a human comparison of issue coverage, checks and review approval;
keep the hive PR open and parked until adequacy is confirmed, rather than closing it solely on an issue reference;
an unmergeable contributor PR is superseded with credit);
approve small, necessary, low-risk changes (CI pins, read-only RBAC adds, warning text, workflow hygiene) once the sentinel finding is checked and explained;
a sentinel alert on a trusted author's PR is approved with a one-line "reviewed, intended" rationale;
a reporter-trust hold is cleared when the fixing PR is sound;
a contributor who has gone quiet is superseded now, not after a deadline (#13975).

**Issues:** dedupe aggressively (`Duplicate of #N`, cross-link overlaps);
secrets / PAT / org-permission items are owner-only — `needs-owner` + `hold` with one comment stating the exact owner action, and no more failure issues for that root cause;
flaky tests are quarantined with a retry and a deflake task rather than blocking;
CI hygiene gate proposals (actionlint, duplication ratchets, link-checker allowlists) are approved as ratchets (baseline;
fail only on increases;
warning-only briefly, then enforce);
design proposals with concrete acceptance criteria are accepted as proposed with explicit defaults;
a "review backlog" item is never auto-closed when its PR closes unmerged (drop the relation, comment, re-triage).

**Issues, judged the way the owner would** (the five parked issues he decided by hand; rules evaluated before `default-approve`, which stays the last fallback):

| shape | rule | what the hive does |
| --- | --- | --- |
| a fleet self-report (`<!-- hive:selfreport … -->` marker or `[selfreport]` title) whose class is an operator's to fix — `agent_login_required`, `inference_auth_failed`, `data_disk_pressure`, the GitHub App token / installation / coverage classes, proxy dial / TLS, `crux_runtime_unavailable`, model discovery, label provisioning, shared-CI rerun permission | `selfreport-operator-action` (verdict `operator-action`) | Not code work. One comment telling the owner(s) named in the report's table exactly what to do on *that* spoke ("@owner: re-authenticate the agent provider … on spoke-x"), `needs-owner` added, **no** `approved-direction`, no implementer, the `stage/045-needs-decision` park kept so the actionable set never sees it. It clears when the report stops recurring (or `/fixed`). Clicking *Let hive decide* again never re-posts the direction: the answer is *already decided at that time; waiting on the spoke owner: @owner …* (the #15021 loop). Code-defect classes (panics, repeated unclassified errors, stalls) stay on the implementer path. |
| a hive-filed proposal (`[quality]` / `[scanner]` / `[architect]` / `[strategist]` / `[outreach]` prefix, "Gate proposal", "RFC", or a `kind/design` / `kind/proposal` label) **with evidence** — an `incident #N`, breakage words (broke, regression, outage, uncompilable, blast radius), or a recurrence whose prior instances were each fixed one at a time ("fixed in #415", "Fixing PRs: #415, #417") | `proposal-approve-evidence` (verdict `approve`) | Approved as proposed; the rationale names the evidence ("it cites incident #15322", "the same class was already fixed one at a time in #415, #417"). |
| a hive-filed proposal **without** such evidence | `proposal-not-now` (verdict `not-now`) | Declined for now: a comment saying "no incident or recurrence justifies the cost yet; re-propose with evidence", then closed as not planned (the established declined-proposal path). Never applied to a person's proposal (those keep `default-approve`), never to the hive's own policy (`hive-policy` stays recommend-only). |
| an issue that asks its owner to choose between two or more options: lettered options as the *What to reply* notice reads them (`Option A:`, `**B.**`, `- C:`, `(a)`), or a numbered list whose lead-in line reads as a choice (`Pick one:`, "three competing mechanisms:", "options", "either") — in the body or the newest hive park comment ([projectbluefin/utah#920](https://github.com/projectbluefin/utah/issues/920)), else in a [worker's comment](../maintainer-commands.md#eligibility-rules) | `recommended-option` (verdict `approve`) when the same text recommends one of them ("Recommendation: option 2", "My recommendation is **B**") and the thread has not moved past it; `competing-options` (verdict `refused`) when it recommends none, an option has no text, or when a comment by a person with write access (`OWNER`, `MEMBER`, `COLLABORATOR`), posted after the park text the options and the recommendation were read from (anywhere in the thread for a worker's), offers different options, recommends another or advises against it ([#26502](https://github.com/hivecommons/hive/issues/26502)) | With a recommendation, the plan reads *Go with option 2: … — the option #N recommends — and let the hive build it*, and the recorded `/hive decision go with option 2: …` names the option, so the claiming agent builds that one. Without one, nothing is written: the plan reads *Hive cannot do this; you need to: say which option to build: 1, 2, 3* and offers **Give direction**. When a later write-access comment disagrees, the refusal is the same but the plan reads *Leave the choice to you: a later comment by @alice (write access) recommends option B, while the park text recommends option C*; **What hive saw** carries the disagreement as a ✗ **Recommendation conflict** fact — and, separately from any disagreement, a **Closed PRs** fact whenever the recommended option names same-repository PRs that are closed without merging (a merged PR is a direction that was followed). Checked before every other approving issue rule, so an issue with a choice is never approved as a bare "direction"; a numbered list of steps with no such lead-in is not read as options. |
| a change to the hive's own policy (for example an RFC to hold unacknowledged hive-filed proposals) | `hive-policy` (recommend-only) | Unchanged in shape, but the recommendation is a real sentence in the owner's terms — "approve `<title>` as proposed — proposals nobody has acknowledged should not be actionable; make it default-on for the lanes it names rather than opt-in; owner to confirm" — never "no special rule applies". |
| an issue the hive verified as done but did not close — the row asks *close it?* (`hive/verify-close`, or the ownership pass's `hive/already-done`, `hive/covered-by-pr` or `hive/likely-done` verdict, #26500) | `verified-done` (verdict `close`) | Closed as completed. The pending question is whether to close an issue the hive already verified as done, not which of its options to build, so options in the issue body are not answered; **Approve** on the row is the yes to the same question. The ask is recognised only while the issue still carries the label — a stale row whose label is already gone keeps Approve on the ordinary path. Reopen it if work remains. |
| an ask only a person can answer: the issue carries the `<!-- hive:human-only -->` marker or a `human-only` label (not `needs-human` alone, the ordinary park a decision lifts), or it is a governor follow-up (`origin/governor` + `follow-up`) quoting the security review's `security requires human: …` hand-off; on a PR, the security perspective's own report returned `requires_human` (the aggregate's `security_routed_to_person`, not the stamp every perspective gets on a decision question) | `person-only` (recommend-only, keeps the park) | Never `default-approve` or `default-release`: the item gets `needs-owner` and one comment, *owner action required: #N needs a person (…); read it yourself, then decide it or close it*, and stays at 045 / 085. The tracker row's decision says *Needs the owner* and greys out **Let hive decide**; the contributor relay is not offered the issue. The reviewer-question auto-decide (`governor.review.auto_decide_questions`) classifies such a head as a policy sign-off, so it no longer merges as-is and files the hand-off as follow-up work an agent claims and drops (#19229). A PR adopted in place keeps its own `adopted-security-finding` wording. One opt-in exception, for a PR the security review routed: `security-read-only-scopes`, next row. |
| a PR the security review routed to a person, whose entire diff is proved to be workflow `permissions:` lines with read-level additions, with `decisions.delegate.requires_human_default_approve.read_only_scopes` and that rule's own `enabled` both on (off by default, [#27328](https://github.com/hivecommons/hive/issues/27328)) | `security-read-only-scopes` (verdict `approve`) | Released like any approved PR, whether the sweep or a person's **Let hive decide** started the decision. Both need the same facts: security was the only perspective holding the head and every other one approved, nothing else is recorded against it, the author is trusted and is not the owner, checks and DCO pass, there is no sentinel alert, and the verdict has stood for the soak. The decision text and a separate audit row name the exact permission lines. If anything is missing the answer stays `person-only`. The full conditions are in [the setting's row](../operator-reference/sweeps-and-operations.md). |

Each decision names the rule that fired (`dedupe`, `owner-only`, `flaky-test`, `ci-ratchet`, `design-proposal`, `review-backlog`, `verified-done`, `selfreport-operator-action`, `proposal-approve-evidence`, `proposal-not-now`, `person-only`, `security-read-only-scopes`, `recommended-option`, `competing-options`, `default-approve`, `prefer-contributor`, `contributor-offline`, `sentinel-trusted`, `small-low-risk`, `reporter-trust`, `fix-then-merge`, `default-release`, `hive-policy`, `sentinel-untrusted`, `rail-hold`, `one-pr-per-issue`, `ci-pending`, `mid-flight`;
and, on an early-stage issue nobody is moving, `blocker-resolved`, `stale-claim-released`, `claim-already-done`, `open-proposal-accepted` and `owner-must-choose-<what holds it>`) in the comment and in the job's `decision.rule`.
On a **PR**, `owner-only` reads what the person is asked, not the PR's topic: the reviewer's question and the park reasons, or a title that leads with a grant verb (*Add org membership for bot*, *feat: rotate the release PAT*).
A code change whose title only names credentials or tokens (*fix: consistent redirect policy and credential stripping for http clients*, #19226) is a code-review decision and is no longer answered with *set or rotate the secret the item names*.
A review question that only names a token, secret or credential is a code decision unless it asks the owner to act (*can the owner add it?*)
— GITHUB_TOKEN and token scopes are subjects, not passing mentions, and park without an ask — and every other owner subject is always the owner's: RBAC, rotation, a PAT, branch protection and repository settings among others, the full list being the subject union in `src/pkg/delegatedecision/policy.go` ([#25414](https://github.com/hivecommons/hive/issues/25414), [#25422](https://github.com/hivecommons/hive/issues/25422)).
On an **issue**, the title matches as before, but a body line parks it owner-only only when it asks for the credential or permission work: a verb that sets, grants, rotates, removes or moves it, or a line saying it is missing or expired (*The release job needs a new secret*, *Remove the old DEPLOY_KEY secret*).
A body that names credentials in passing (*the bridge already holds the TTS credentials*) is not an ask (hivecommons/quorum#263).
The owner step the dialog names is a fixed sentence only where what it says is checked — the membership, token or secret appears in the item's title, question or park reasons, and the labels it says to remove are on the item;
otherwise the step is the item's own question in its own words, and the parking labels are named only once the item carries them ([#27810](https://github.com/hivecommons/hive/issues/27810)).

**Safety rails** (`ApplyRails`, applied after the policy and before anything is written): the delegate never merges a PR — it only records the approval the auto-merge engine already acts on per repository settings (a merger/owner requester's approval is written as the queue line the sweep parses;
anyone else's as `/lgtm` + `/approve` comments attributed to them);
it does not touch an item wearing `hold` (refused, nothing written — release the hold first if you want it decided);
it never grants org membership, secrets or permissions (those items get `needs-owner` + `hold` and the one owner-action comment, and keep their park);
and a question that is a policy or scope change to the hive itself (settings, governance docs, security posture — the `governance` label or those words in the park reason) is left parked: the delegate posts "hive recommends: …;
owner to confirm" and keeps 085.

A sentinel-flagged PR whose author lacks write access is likewise a recommendation only.
Because the sentinel sweep re-applies its label when a hive account removes it, a trusted-author sentinel approval posts the "reviewed, intended" comment and leaves the final queueing to the person who clears the label — the job's `notes` say so.

#### Audit marker

Every comment in which the delegate records a decision or recommendation ends with `<!-- hive:delegated-decision by=<hive-id> policy=owner-delegate -->` (and a visible "Decided by … as the owner's delegate under the owner-delegate policy (rule `…`)" line, or "Let hive decide, asked by … (rule `…`)" on an early-stage issue), so a delegated decision can always be told from a human one on GitHub, in the Decisions log, and in any later count.
Two other notes are not decisions, are never read back as one, and carry their own marker instead: the stalled follow-up (`<!-- hive:decision-stalled by=<hive-id> rule=<rule> -->`) and the note left when an accepted request did not finish (`<!-- hive:delegate-not-landed by=<hive-id> -->`).

#### Plain words, everywhere

Every rule, verdict and reason the delegate can show is rendered from one glossary (`src/pkg/delegatedecision/decision_glossary.go`, mirrored into the page as `STAGE_TRACKER_DECISION_GLOSSARY`;
see [Labels → Decision glossary](../labels-and-control-signals/glossary-and-operations.md#decision-glossary)): the toast says "adopted (the author's clanker hasn't been connected since the nudge)", never "(contributor-offline)";
the `/hive decision` comment carries a four-line block — **Hive decided** / **Why** / **What happens next** (with "expected within 30 min") / **If it doesn't happen** — above the attribution and the marker;
the needs-decision popover's blocker line uses the same words.

#### When the decision doesn't take effect

A recorded decision is expected to cause something — the park lifted, a merge, a close, a fresh hive-authored PR, a new commit — within `decisions.delegate.effect_timeout` (default **30m**).
Clicking *Let hive decide* again inside that window answers *<Plain action> at <time> (<plain rule>);
it is still taking effect* and *Expected by <deadline>: <effect>*;
a decision that left the step to you repeats that step instead — *Hive cannot do this;
you need to: <step>.*
— so an earlier recommendation never answers a later click with "no change".
Past the deadline the answer is `result.action: "no-effect"`: *Hive decided <plain action> at <time>, but it hasn't taken effect: <plain why>* (the time is rendered as local relative time — *at 11:40 today*, *yesterday 17:51* — never raw RFC 3339) — the why read from the lane reason and the PR's state (a reviewer asked for changes;
the hive's own decision comment was read as a change request, the [#14822](https://github.com/hivecommons/hive/pull/14822) case;
security-sensitive files need a maintainer;
conflicts;
red CI;
sign-off missing;
a hold;
the author is still online so adoption cannot start;
adoption is switched off) — and the toast carries the concrete next actions as buttons (`result.options`, the popover's option shape): **Approve and let hive merge** (the in-tracker lead action, when the operator has merge rights and the tracker exposes it;
otherwise a link to GitHub), **Re-run decision** (posts the same request with `"force": true`, skipping the dedup), **Close as superseded**, **Send back for a new commit**.

At the same time the hive posts one follow-up comment on the item — *Hive decided … but it hasn't taken effect / What should have happened / Why it hasn't / What you can do* — stamped `<!-- hive:decision-stalled … -->` so it is posted once and never read as a decision.
The exception is an approval on a PR whose repo's auto-merge is off (the repo's auto-merge setting, or the repo's level in force below ACMM L6 — `config.RepoAutoMergeEnabled`, the switch the merge sweep reads):
it waits for nothing from the hive, because a person merges it, so the repeat click says what was decided — *Approved at <time> (<plain rule>)* — and names that person's merge (*Merge it by hand on GitHub…*),
no follow-up is posted, and the row moves to 090 *Approved · auto-merge is off for this repo … — a person merges it* (`decided.human_merges`) instead of 080 *Queued for merge*, never timing out.
The dashboard's own `/hive decision` comments (the delegated marker) are never parsed as a reviewer's change request, whichever login they were posted under.

An issue a decision **released** never reaches the no-effect state: its question was answered, so there is nothing left to time out.
A repeat click on the released row is a no-op answered *the issue no longer waits on a decision;
hive recorded it* (nothing written, no follow-up posted), and the row itself stops asking — the decision is booked as the issue's standing direction the moment the reply is posted, so neither the "too many pull requests on one issue" hold, `hive/partially-addressed`, nor a board built from an enumeration older than the decision keeps the question up.
The direction stands until something newer raises the question again — a pull request opened after it, a later park, or a later verdict — and then the click is decided afresh rather than answered as a no-op.

**One post-decision state machine** (hive's own spoke, build dd412e4, 2026-10-28: three *Let hive decide* rows showed a green ✓, a *Hive is deciding…* spinner and the unchanged striped *Ready for human merge · untrusted author* pill at once — "is that celebration?
if so hive is no longer deciding?").
A row the operator has sent to the delegate is in exactly one of these states, and the ✓ badge, the pill, the chevron and the row's progress text are projected from the same record (`decided` on the tracker item: `action`, `verdict`, `rule`, `actor`, `at`, `effect`, `stage`, `acting`, `next_at`, `effect_timeout_s`, `superseded_by`, `human_merges`, and the pre-rendered `word` / `text` / `title`):

| state | what the row shows |
| --- | --- |
| **deciding** (request posted, no record yet) | the pill reads *Hive deciding…* with the working spin inside it; no badge. |
| **decided, effect pending** | the spinner goes; the ✓ **decision badge** appears at the right (tooltip *You chose Let hive decide · hive decided: adopt (supersede) · 17:51 UTC · hive chose adopt-supersede; next: adoption pass in 4m*). It is **not** a merge celebration — the celebration is the cue-merged glow, the token fly and the Merged counter, none of which run here. The pill names the recorded decision's effect, never the stale park: *Adopted · opening hive copy…*, *Approving…*, *Sending back…*, *Fixing · hive is addressing @hanthor's review*; the chevron moves out of 090/085 to where hive now is (080 *Awaiting merge gate* for adopt/approve, 070 *Fixing* for a direction). *Approving…* is only ever drawn for an `approve` verdict. |
| **effect landed** | the pill follows the live state (merge gate, *Adopted → #15123*, merged). |
| **effect timed out** (`decisions.delegate.effect_timeout`) | the no-effect state above, with its options. |

The toast and the decision trail lead with the outcome in one line — *Adopted — hive will rebase & merge it next pass (~4m)*;
*Adopted: hive opened #15123 with the same commits and will merge it;
#15029 will be closed as superseded* — details second, nothing repeated.

**Fast previews.**
Revealing a row's decision options — opening its decision popover or ⋯ menu, or hovering or focusing its *Let hive decide* button — prefetches the plan, and the click reuses that answer.
The server keeps each plan (at most 256 entries) keyed by repo, number, type, PR head and the request, so the prefetch and the click share one read of the item;
a recorded decision drops it.
A kept plan is served for as long as the board still shows the row in the state it was read in (head, labels, mergeability, CI, `updated_at`, the recorded stage reason), up to 5 minutes, so a row whose state is already on the board is previewed without a forge call;
once the board shows the row changed the plan is read again, and an item the board does not list keeps the earlier 45 s.
A plan that answers *nothing to decide yet* on a head still being checked is never kept either:
the board fingerprint does not see a review end, so the ask that follows CI or review finishing reads the item again instead of serving the mid-flight answer after it stopped being true ([#28091](https://github.com/hivecommons/hive/issues/28091)).
A cold preview reads the forge side by side (the issue and the PR together, then the author's activity, competing PRs, the merged-supersession lookup, the head's checks, the reviews, the changed files and the author's permission at once) instead of one round trip after another, and every request for the same row joins the one read in flight.
The competing pull requests come from the stage tracker rows the hive last published (up to 5 minutes old), so a preview does not wait for a tracker build.
The preview answers at `decisions.delegate.preview_budget` (default 3s): when GitHub refuses the read (its rate limit is used up, a 5xx) or the read is not finished by then, a click is answered **from the board**: the same rules run on the row's head, labels, mergeability and CI, the stage record, the review verdicts and the claims ledger, with no GitHub read of the item.
The caveat line of such a plan says **Built from the hive's board, because …** (with the time a rate limit resets), names what was not read, and the plan offers no merge button;
it is not kept, a read still under way goes on, and the decision reads the item live before it acts ([#26489](https://github.com/hivecommons/hive/issues/26489)).
For an item the board cannot preview the dialog keeps its skeleton, its loading line changes to **GitHub is answering slowly.
The hive is still reading…**, and the dashboard asks again (up to four times) until the plan lands or the inline error with **Retry** takes over.
A read that goes on after the budget and then *fails* is not answered “still reading” forever: the failure is kept for the item — for a quota refusal until its named wait lifts, otherwise for two minutes — and answers the asks that follow with its real reason (the reset time, the failed read) without re-reading the item, while the server logs the failed gather ([#27823](https://github.com/hivecommons/hive/issues/27823)).
A changed-files listing or an author-permission lookup that takes longer than 2s does not hold the preview: the plan comes back without it and its caveat line says **Not read in time: …**;
such a plan is not kept.
The changed files are the one exception: a reviewer's question is classified from them, so while a question is pending they are a required signal (read under the 15s required bound, and a listing that fails there fails the preview) and only an optional one otherwise.
The plan response carries `Server-Timing: decide_plan;desc="hit|miss|join|slow|board|remembered";dur=…` and the server logs one debug line with the plan's duration ([#15773](https://github.com/hivecommons/hive/issues/15773)).

**Preview before acting.**
*Let hive decide* no longer acts on the click.
The button turns busy and reads **Asking the hive…** (the row caption says the same) while it first calls `POST …/decide-delegated/plan`, a dry run with no side effects that answers `{would, title, summary, why, consequences[], ladder, mergeable_as_is, alternatives[], saw[], rule_plain, rationale, why_not[], clankers[], cannot, owner_action}` (`clankers` is computed per request, outside the plan cache, so the faces are refreshed within seconds), and shows one decision — built to be read in three seconds (operator feedback on hive's own spoke: the first version was "a wall of text" with a doubled *Hive would: Hive would:*, the PR named twice, three type sizes and a merge button on a head it had just called not mergeable):

- **A step the hive cannot take** is named as yours: the dialog reads *Hive cannot do this;
  you need to* and the step, and its button takes that step (*Close as stale*, *Give direction*, *Confirm safe*, *Open on GitHub*) in place of *Let hive do that*.
  Something only a person can do states the item's own question and reason — never a fixed sentence whose facts were not checked — and offers the four ways out ([#27810](https://github.com/hivecommons/hive/issues/27810)): **I will do it** records that on the item, and the row then reads *Waiting for you: you said you will do this* until another decision, a new head or a new stage;
  **Hand it to an agent with access** (issues only) lifts the `blocked`, `needs-human` or needs-decision park and leaves a note for the worker, and a person's `hold` stays;
  **Hold it**;
  **Close without it**.
  A step the hive may take is taken when you press the button, without asking again: a person's pull request whose issue a merged pull request already fixed is closed as superseded, naming that pull request and any files only the closed one changed.
  An earlier recommendation never answers a later click.
- **Title** *Let hive decide*, then one subject line — `hivecommons/hive#15332 · ci: run crux's Go file-size ratchet…` (a sentinel finding is plain text in Details, not a chip here).
- **Eyebrow** *Hive would* → **one verb-first sentence**: *Send #15332 back to its author with one instruction: make CI green, nothing else.*
  → one muted **Why** line (≤ 12 words: *CI is red.*)
  → **Then**, at most two short items (*Hive posts that instruction on #15332.
  · The author pushes a fix;
  the row updates when it lands.*).
- **Your options**: the item's question and every way to answer it, the one the hive recommends marked and followed by its evidence (`question`, `choices[]`).
  An issue that lists options of its own shows those;
  any other shows the dialog's answers.
  Nothing is marked where the hive recommends none.
- **A blocked row** offers no *Let hive decide* while what it waits for is on record and not done ([#27736](https://github.com/hivecommons/hive/issues/27736)): it could only answer that it is blocked.
  The row says who works on the blocker, since when nobody has, or that the blocker is on hold and stays there until a person releases it;
  after an hour without work it calls it stalled.
  A direct call is refused with the same sentence.
- **Who has been on this** (single-item plans only, omitted when `clankers` is empty): one face per contributor whose relay or resident reviewer the hive can prove touched the item, newest first, each with the role that acted;
  hovering a face names the contributor, their role and last action.
  A batch plan shows no faces.
  Under the faces one sentence says who opened the item, when the board lists it.
  The provenance icon on the row shows the same facts from the same source (`itemProvenanceFor`).
- **Details** (collapsed): the sentinel finding;
  **What hive saw** (`saw`), every fact the decision rules read — author, whether the contributor is connected, CI, conflicts, sign-off, review, Sentinel, and whatever else steered it — each marked ✓ (fine), ✗ (holds it back) or • (steers the decision), then the **Rule** that decided and its whole reason;
  *Why not the others* — each option the ladder ruled out above the one that decided, with the fact that ruled it out (*Approve as it is — conflicting, CI not green*;
  `why_not`, from `ladder.ruled_out`);
  and the one-line rails (*never merges, never touches held items, never grants secrets;
  the sentinel label stays with a person*).
- **Buttons**, right-aligned: **Cancel** · **Let hive do that** — or, on a single-item plan that carries `owner_action`, the owner step's own button in its place (above).
  A merge button appears only when the plan says `mergeable_as_is` — the ladder's *mergeable-as-is* rung, or (no ladder) a green, conflict-free, signed-off head — and is greyed with the reason when the operator lacks merge rights;
  the plan drops both merge alternatives otherwise, so the dialog cannot contradict itself.
  The button is **Approve and let hive merge** (`decide:queue-merge`);
  when the hive would approve anyway, that is the primary button under another name, so the one merge alternative left is **Merge PR…**.

The same renderer serves issue decisions and every PR verdict (adopt, approve, close as duplicate/superseded, send back, recommend only).
The visible text never uses hive's vocabulary (*park*, *audit marker*, *stage*, *ladder*, */hive decision*) and is ≤ 60 words for the #15332 case, which the node harness enforces.
Nothing is written until the operator picks, and the badge tooltip and the trail record which button was pressed (the request's `chosen`).

**Adoption pairs.**
When the delegate adopts in supersede mode and hive opens its copy, the tracker shows the pair explicitly rather than two unrelated PR sub-rows: the original is dimmed — *Adopted → #15123 · superseded (hive re-authored with sign-off)* — with no action chevron and no needs-human styling;
the new PR carries the single active chevron and a chip *↳ adopted from #15029 · you approved 17:51*;
the issue row's pill follows the new PR.
Once the original is closed it drops out of the open-PR projection, so it renders as one dimmed line from the adoption record — *#15029 <cached title> · closed · superseded by #15123* — with no chevron track;
never a blank numbered row.

**Lineage chip (where an adopted PR came from).**
Whenever a PR row is the hive's copy of a contributor PR it adopted — whether the operator decided it or the contributor lane adopted on its own after CI went red and the contributor's agent stayed silent — the PR number carries a compact chip, *adopted from @thatguywob's #15226 · 6h*, linked to the original;
the original author's kind (human / clanker / hive) is drawn as the usual author icon, never as a word.
Its hover says why in plain words: *Hive took this PR over after CI went red and @thatguywob's agent didn't respond.
Original commits kept.*
(other reasons: at a maintainer's request, DCO / sign-off / rebase / push re-home).
Issue #15198 once showed its covering PR #15308 as *Fixing* with nothing saying #15308 was adopted, so routing the fix to a hive agent read as the hive taking a clanker's PR for no reason.
The chip is drawn on a top-level PR row, on an issue row's single covering PR and on each sub-row;
a still-open original (close-first off) wears the reverse, *superseded by #15308 · 6h*.
Behind it is the optional `lineage` field of the payload — `{kind: adopted|superseded|rebased-by-hive, from_number, from_url, from_author, from_author_kind, to_number, to_url, at, reason}` — derived from the stage store's adoption record or the `hive/adopt-<n>` head branch, never a GitHub call;
the SPA helper `stageTrackerLineageClause(item)` yields the one clause *(adopted from #15226)* any caption or preview adds after the PR number (the *Let hive decide* preview and the row hover's *Covering PR* line already do).

**A decision wins over a stale label.**
Recording any decision (approve, direction, adopt, delegate-resolved) removes `needs-human` and the 045/085 *needs-decision* stage labels in the same write (`liftDelegatedParkLabels`;
`pr_decision_operator.go`), and the projection never places a row in 085 while a decision exists for the current head — the row sits where hive actually is, and the popover leads with *You chose Let hive decide · hive decided: fix then merge*, not with the stale ask.

**One vocabulary.**
Every operator-facing string — event lines, popovers, toasts, pills — uses the chevron's stage vocabulary through one shared mapping (`stage_tracker_vocabulary.go`;
`STAGE_TRACKER_STAGE_PHRASE` in the page): *its PR is review passed · waiting for merge admission*, never *PR at 060 reviewed* or *moved to stage/085-needs-decision*.
A guard test scans rendered event-line fixtures for raw stage codes and fails on any.

**Their clanker, not their hive.**
A contributor's agent is their **clanker**;
the glossary, toasts, adoption reasons and presence pills say *the author's clanker hasn't been connected since the nudge*, never "the author's hive" (a test asserts the glossary carries no such string).

#### Setting

`decisions.delegate.enabled` (default **true** — the same default as the other "let the hive do it" switches);
`decisions.delegate.repos.<owner/repo>.enabled` (or the bare repository name) overrides per repository.
`decisions.delegate.llm.enabled` (default **false**) adds the LLM step described below.
`decisions.delegate.effect_timeout` (default **30m**, a Go duration) is how long a recorded decision may go without its expected effect before a repeat click reports it as stuck.
When the delegate is off the menu entry stays visible but the endpoint answers 403 naming the setting.
An owner can change all of the block under Settings → Features → *Let hive decide*: the hive-wide switch, the LLM step and its model, the effect timeout (empty uses the default;
a value must be a duration above zero) and a per-repository table where each repository follows the hive-wide switch or is set on or off.
Saving a table edit sends every repository's override, the saved ones included, because `PUT /api/config/decisions/delegate` replaces the map it is sent.
The admin MCP operation `decisions.delegate_settings` changes the same settings;
the change applies without a restart.
The per-repository switch also gates the reviewer-question sweep (`governor.review.auto_decide_questions`), which runs this decision by itself on the hive's own pull requests.

See [operator-reference.md](../operator-reference.md).

#### Orphaned adoption

(Keep-open supersession, `close_first: false`;
a close-first original whose copy closed is reopened by the lane instead, see above.)
A PR the hive adopted in supersede mode whose hive copy was closed unmerged is not "already decided": the delegate detects the dead `superseded_by`, re-runs the adoption (a fresh copy from the same head, a new `hive:adopted` marker) and answers *applied* with "Re-adopting: hive's earlier copy #N was closed by mistake;
opening a fresh copy."
If copies were closed twice within an hour (`adoption-child-closed-twice`) it keeps the park and recommends a person decide rather than opening a third copy.

#### What this release decides mechanically

The decider is rules-first: the cases above that are mechanically decidable (dedupe, owner-only, flaky, CI ratchet, design proposal, review backlog, contributor-offline, sentinel-trusted, small-low-risk, reporter-trust, hive-policy) are decided from the item itself;
anything else falls to the reversible default (approve direction on an issue;
release a green hive PR;
ask for the fix first when the head is red or conflicting;
write nothing while its checks are still pending — rule `ci-pending`, so `default-release` and `small-low-risk` need a green head, not merely one without failures).
Competing-PR comparisons and adopt-supersede requests are implemented.
The same safety rails still decide whether the proposed action can run.

#### LLM step for the non-mechanical cases

With `decisions.delegate.llm.enabled: true` (default **false**), an item the rules leave at the reversible default (rule `default-approve` or `default-release`) is shown to one *owner-delegate decider* turn: the item, its comment thread, sentinel findings, linked issues/PRs, the repository's auto-merge setting, the author's association and reporter-trust state, its labels, and `PolicyText` verbatim.
The model answers with a structured `{verdict, text, rationale, actions[]}`;
the reply is rejected unless every verdict, action kind and label is in the delegate's closed set and fits the item (no `approve-review` on an issue, no action on a park-keeping verdict, …), and unless the actions carry the verdict out: an acting verdict must include its recording action (`comment-decision`, or `close-as-duplicate` for the close verdicts, plus `approve-review` / `adopt-supersede` where the verdict names them), `labels-remove` can never name `stage/085-needs-decision` (only the recording action lifts the park, with the comment and the marker), and `close-duplicate` closes the newer item in favour of an older one.

An accepted reply is recorded under rule `llm-delegate` and goes through the same safety rails and executor as a rule decision;
a model error or rejected reply keeps the reversible default and the job's `notes` say why.
Rules-first stays authoritative: every case a rule decides, and every item wearing `hold`, never reaches the model.
The call uses the governor reviewer endpoint (`governor.trajectory`, falling back to `governor.litellm`);
`decisions.delegate.llm.model` overrides the model.

**Which model path the turn takes.**
`governor.reviewer_backend` (default `auto`) picks it, and Settings → Features → *Let hive decide* shows the path in use and, when the turn cannot run, why (`llm_reviewer_path` and `llm_reviewer_reason` on `GET /api/config/decisions/delegate`, which the admin MCP `settings_read` and `decisions.delegate_settings` read too):

| `governor.reviewer_backend` | Path                                                                                                                 |
| --------------------------- | -------------------------------------------------------------------------------------------------------------------- |
| `auto` (default)            | The reviewer endpoint when one is configured, exactly as before. With none, the Claude CLI when Claude is signed in. |
| `http`                      | The reviewer endpoint only. With none configured the turn does not run; it never falls back to a CLI.                |
| `claude-cli`                | The Claude CLI on the hive's own Claude login, even when an endpoint is configured.                                  |

The Claude CLI path is for a hive that runs its agents on a Claude subscription and has no OpenAI-compatible endpoint.
The login is used only through the official `claude` CLI, never for raw API calls.
Because the prompt carries untrusted issue and comment text, the CLI runs with nothing it could act with: every built-in tool off (`--tools ""`), no MCP server (`--strict-mcp-config` with no config, plus `--disallowedTools "mcp__*"`), hooks off, one turn, no saved or resumed session, a fresh empty working directory and HOME that are deleted afterwards, and an environment holding only `PATH`, `HOME` and the Claude login (no GitHub or hive token).
The system prompt goes in through `--system-prompt-file` (a private file in that temporary tree) and the user prompt on stdin, so neither is on the command line and the untrusted user text cannot pose as instructions.
With per-agent UID isolation on, the CLI runs as its own user (`hive-hive-turn`, created by the entrypoint like the Spektacular hub executor's user), not as the hive.
At most two such CLIs run at once, each with the same 60-second limit and reply-size cap as the HTTP call.
The model is the same one the HTTP path would use (`decisions.delegate.llm.model`, else the reviewer model), and empty means the CLI's own default.
The dashboard's grounded chat answers (`chat.grounded_answers`) take the same path.
The other reviewer users (the trajectory and advisor lanes, intent alignment, the ioscan classifier's endpoint mode, Jam replies and the written-spec refinement) still need the HTTP endpoint, and their readiness says so.
The Copilot CLI is not offered: its prompt mode takes the prompt only as a command-line argument.


## Agent activity

One line per worker showing what it is doing now, how long since it last acted, and which issues it has reserved.

**What it tells you.**
A worker is one of Hive's AI agents.
This section puts every worker on one screen, one row each, so you can see what all of them are doing without opening each card.
Each row shows:

- **Agent:** the worker's name.
- **State:** the same word as on the worker's card, for example working, idle, paused or powered off.
- **Now:** the same "Now:" line as on the worker's card. It names the issue or pull request the worker is on, or says "Idle", "Paused", "Off", "Stopped" or "Not started yet".
- **Since last action:** how long ago the worker last commented on, labelled, opened, reviewed or merged an issue or pull request.
  A worker that is working but has not touched an issue or pull request yet shows how long ago it started instead.
- **Reserved:** every issue the worker has reserved, with the time each reservation ends. A reservation stops other workers picking the same issue. It is not proof the worker is still busy with it.

**Sorting.**
Click a column heading to sort the rows by it, or focus it and press Enter or Space.
Click the same heading again to reverse the order; a third click goes back to the left menu's order, which is also the order before you sort.
The active heading shows an arrow, and screen readers hear which column is sorted and in which direction.
**Since last action** sorts by the real time, so "9 min ago" comes before "2 h ago", and **Reserved** sorts by the reservation that ends soonest.
Rows that show "—" in the sorted column stay at the bottom in both directions, and rows with equal values keep the left menu's order.
The sort stays when the card redraws, applies to this card only, and is not remembered after a page reload.

**How the numbers are worked out.**

- The rows use the same information and the same wording as the worker cards in the **Agents** section, so a row and its card always agree.
- The header counts working workers and all workers.
- Times are measured on the hive's clock, so a wrong clock on your computer does not change them. They keep counting up between updates.
- Hive only sees what a worker does through Hive. Work done another way, such as a direct `git push`, does not show here.
- If the dashboard misses three updates in a row, the times stop showing and the **Now** line says "information may be out of date".
- Reservations show only when issue reservations are turned on.

**What it is good for.**
Look here to answer "what is everyone doing?"
at a glance.
A worker that has said "working — no issue or pull request yet" for a long time, or one that holds many reservations, is worth a look on its card: use that card's terminal/log links.
The separate **Agent Logs** section is not available.

**Example.** The row for `scanner` says "working", "Now: console#123 — Fix the login redirect · 2 min ago", "2 min ago", and "console#123 until 14:30". The `scanner` card says the same.

**When it appears.**
Always.
It lists the same workers as the **Agents** section, so you see only the workers you can already see there.
Issue and pull request titles appear only for projects the dashboard already shows you.
Like other sections, you can collapse it with its title, move it with its `⠿` grip, or hide it with the eye-off control on its row in the left menu.
The dashboard remembers these choices in this browser.

**Settings that change it.** None of its own. A worker's settings (its ⚙️ button on the card) change what it does, and so what its row shows.

## FAQ

Short answers to the questions people ask once a hive is running, each linking to the guide that explains it fully.

**What it tells you.**
It answers common questions about levels and `hold` labels, the Evidence card, release channels and upgrades, the Model Gateway, pausing, cost, the audit log and where to get help.
Every question is a collapsible row;
a filter box at the top hides rows that do not match what you type.

**How the numbers are worked out.** This section has no numbers. The collapsed summary counts the questions.

**What it is good for.** Read it when something on the dashboard surprises you. Each answer links to a fuller guide, and the footer says where to ask when the answer is missing.

**Example.** You wonder why Hive does not merge anything. The FAQ explains that merging starts at a higher level and that a `hold` label keeps a pull request out of every merge lane.

**When it appears.** Always, at every level.

**Settings that change it.** No settings change this section.

## Runs

Longer pieces of work Hive is carrying out in stages, and which ones are waiting for you.

This section exists on the v6 line only.

**What it tells you.** A run is one larger task that moves through stages, such as spec, plan and implement. Each card shows a run's stage and who it is waiting on.

**How the numbers are worked out.**

- The header counts active runs, runs blocked on a person, and recently finished runs.
- A run is finished when it has an outcome or waits on nobody.
- Owners can approve a run's next step from its card.

**What it is good for.** Check it for runs blocked on a person. Answer their questions or approve the next stage.

**Example.** The header reads `2 active · 1 blocked on human`. One run waits for you to approve its plan.

**When it appears.** On v6 only, always.

**Settings that change it.** Which workers can take staged work changes what appears. See [Runs](../runs.md).

## Platform

Which code hosting service Hive is connected to and which optional platform services are switched on.

This section exists on the v6 line only. On v5 the same facts are in the Diagnostics section.

**What it tells you.**
It shows the code hosting service, such as GitHub, GitLab or Gitea, and how many repositories Hive watches.
It also shows whether optional services, such as the token minting service, are on.

**How the numbers are worked out.** The repository count is the number of repositories Hive watches. The other tiles show on or off.

**What it is good for.** Check it after setup to confirm Hive is connected where you expect.

**Example.** It shows `GitHub · 3 repos` and "Mint on". Hive watches three GitHub repositories and the token service runs.

**When it appears.** On v6 only, when the hive reports platform data.

**Settings that change it.**
Your code hosting settings and optional service settings change it.
The code hosting service is `project.forge`;
a self-managed GitLab or a Gitea/Forgejo instance also shows its URL.
See [Forges](../integrations/forges.md).
