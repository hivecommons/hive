# Activity monitor copy inventory

Every string builder whose output an operator can read on an activity
monitor row, hover, chip popover, ⋯ menu, toast or feed line — with the
words it produced before and after [#15394](https://github.com/hivecommons/hive/issues/15394)
("this is WAY too much information … use easy to understand language and
much much less text").

Counts are the words the builder can emit for one row (the longest branch
where a builder has several), not the source size. The budget every hover
now meets: **one sentence of state, ≤ 40 visible words, one recommended
action, everything technical behind one collapsed Details, nothing said
twice.** The tests that hold the line are named in the last column.

## The reference case: hive#15315, chip "Ready for human merge · untrusted author"

| Surface part | Before (words) | After (words) |
|---|---:|---:|
| Question (`decisionForHumanMerge`) | 72 | 14 |
| Blocker (`decisionDCOBlocker` / hold) | 15 | 0 (folded into Details) |
| Action buttons | 7 buttons · 20 | 1 primary + "More ⋯" · 4 |
| Bulleted legend (`consequences`) | 120 | 0 (each line is now the ⋯ menu item's hint) |
| "Asked by the hive · 7 hours ago" | 7 | 7 |
| Stage line echo (`data-ham-tip`: caption + reason + "Next move") | 150 | 0 visible (deduplicated; what is new sits in Details) |
| Details (collapsed) | — | 27 |
| **Visible total** | **≈ 384** | **≈ 29** |

The new hover, verbatim (title line omitted):

> **Ready to merge. Hive won't merge it alone — @odttlnt isn't a trusted author yet.**
> [ Let hive merge ] [ More ⋯ ]
> Asked by the hive · 7 hours ago
> Details ▸ *Hive never merges this on its own;
> a maintainer merges here or on GitHub.
> To trust @odttlnt: add them as a merger under ⚙ Security → Authorized users.
> · Ready for human merge · untrusted author · Next move: human — a maintainer merges it*

## Server-side builders (Go, `src/pkg/dashboard`)

| Builder | Reaches | Before | After | Held by |
|---|---|---:|---:|---|
| `stageTrackerUntrustedAuthorWhy` (all 10 trust reasons, summed) | question, reason text, delegated outcome | 314 | 68 | `TestStageTrackerHumanMergeSaysItOnce` (no config keys, no jargon) |
| `stageTrackerUntrustedAuthorFix` (new; the how-to-trust line, Details only) | Details | — | 81 | same |
| `stageTrackerHumanMergeReasonWords` tips (9 codes, summed) | chip hover, 090 chevron tip | 227 | 101 | `TestStageTrackerHumanMergeReason` |
| `stageTrackerHumanMergeReasonWords[breaking-change]` (new: chip `human merge`, caption *Ready for human merge (breaking change — owner merges)*) | chip, caption, chevron tip, `new.gates[]` | — | 14 | `TestStageTrackerHumanMergeRequiredRow` |
| `HumanMergeReasonText` composition (090 untrusted author) | chevron tip, row tooltip, feed | 43 + 24 ("Until then a maintainer merges — Approve & merge…") | 11 | `TestStageTrackerHumanMergeSaysItOnce` |
| `HumanMergeReasonText` admitted prefix | same | 41 | 9 | `TestStageTrackerDecisionForHumanMerge/admitted…` |
| `stageTrackerCaption` 090 | row caption, feed | 19 | 7 | `TestStageTrackerCaption…` cases in `stage_tracker_test.go` |
| `stageTrackerStageActor` 090 `Why` ("Next move: human — …") | chevron tip, row tooltip | 43 (echoed `HumanMergeReasonText`) | 4 | `TestStageTrackerHumanMergeSaysItOnce` (no echo) |
| `decisionForHumanMerge` (question + blocker + 7 consequences) | chip popover, ⋯ menu hints | 293 | 169 (of which Details 27, consequences ≤ 12 each) | `TestStageTrackerDecisionForHumanMerge` |
| `decisionMergeNowOption` consequence | popover title, menu hint | 11 | 8 | same |
| `decisionReauthorOption` consequence / disabled reason | menu hint | 31 / 29 | 12 / 14 | `TestStageTrackerDecisionForHumanMerge/unsigned…` |
| `decisionDCOBlocker` / `decisionDCOConsequence` | Details / menu hint | 39 / 17 | 29 / 8 | same |
| Other `decisionFor*` delegate / retry / close / resolve consequences (10 strings) | ⋯ menu hints | 112 | 66 | word budget in `TestStageTrackerDecisionForHumanMerge` |
| `delegatedHumanMergeOutcome` rationale | "Let hive decide" outcome | 43 | 11 + fix line | `TestDelegatedDecisionReadyForHumanMergeAnswersWithMergeOptions` |
| `StageTrackerLiveHolder.Name` / `stageTrackerLiveHolderDetail` (new, `stage_tracker_live_holder.go`; the live-holder hover on a held 070/072 row) | chevron tooltip, code-activity detail | — | ≈ 15 ("Live holder: @alice's scanner clanker, role scanner, instance …, holding since … (evidence: role-work-claim).") | `TestStageTrackerLiveHolderReadsRemediatingNotAuthorOwned` (no author-owned or waiting wording on a held row) |
| `stageTrackerApplyLiveHolderIdentity` `stage_actor.why` (new, `stage_tracker_live_holder.go`; a held 070/072 row's actor names the live holder, not the PR author, [#25986](https://github.com/hivecommons/hive/issues/25986)) | chevron actor hover, issue rows riding the PR | 3 ("@author must act", the author's wait on a row somebody else works) | 6 ("@alice's scanner clanker is remediating it") | `TestStageTrackerLiveHolderIsTheChevronIdentityNotTheAuthor`, `TestStageTrackerApplyLiveHolderIdentity` |

## SPA builders (`static-src/js`)

| Builder | Reaches | Before | After | Held by |
|---|---|---:|---:|---|
| `stageTrackerMenuCopyFirst` / `stageTrackerCopyByHand` (`tracker-row-copy.js`, [#28014](https://github.com/hivecommons/hive/issues/28014)) | first entry of every row menu; the dialog shown when the browser does not allow copying | — (filtered out of the server's list) | 2: *Copy link*, greyed with *No GitHub link* when there is none; toast *Link copied*; dialog *Link*, 14: *The browser did not allow copying. Select the text and copy it from here.* | `stage_tracker_row_copy.test.js` |
| `stageTrackerMenuReportLast` / `stageTrackerRowReportFacts` (`tracker-row-report.js`, [#28749](https://github.com/hivecommons/hive/issues/28749)) | last entry of every row menu; the Report an Issue form it opens, prefilled with the row's facts | — (no report entry; the form opened empty) | 3: *Report this row…*; the prefill one line per fact — item, stage, the sentence shown, state and reason, the actions offered, head, running build — each still a line reading *none* when the row had none, and a private repository's own words (title, sentence, reason token, failing check names, CI caption) left out | `stage_tracker_row_report.test.js` |
| `stageTrackerDecisionPopHtml` (`tracker-actions.js`) | chip popover / chevron popover | question + blocker + N buttons + legend + meta + stage echo (≈ 384 on #15315) | question + 1 button + "More ⋯" + meta (≤ 40), Details collapsed | `TestStageTrackerDecisionPopoverContent` (≤ 40 visible words, no duplicate sentence, banned-jargon list, no `a.b.c` keys) |
| `stageTrackerSayOnce` (new) | popover Details | — | — | same |
| `stageTrackerStripItems` 090 chevron tip (`tracker-row-strip.js`) | chevron `title` / popover Details | word + reason + stage description + actor (≈ 70) | word + reason + actor (≈ 20) | `TestStageTrackerSentinelLane…` whyTip case |
| `stageTrackerActorFaceLabel` (new, `tracker-row.js`; the chevron face's hover / accessible name) and the live-holder words of `STAGE_TRACKER_CLAIMANT_SOURCE` | chevron actor face `title`, chevron hover *Held by:* line | 3 ("Next move: clanker" on a face that showed the PR author) | 4 ("Remediating: @alice's scanner clanker"); evidence in words ("role-work claim", "worker presence", "live roster") | `stage_tracker_live_holder_face.test.js` via `TestStageTrackerLiveHolderFaceJS` |
| `stageTrackerTooltip` author line | row tooltip | `@x (author/clanker, inferred)` | `@x (agent, inferred)`; duplicate lines dropped | `TestStageTrackerRows` |
| `stageTrackerDCOCaveat` | confirm dialogs | 55 | 46 | `TestStageTrackerReauthor…` in `stage_tracker_row_actions_test.go` |
| Confirm: Approve and let hive merge (lead) | dialog | 62 | 49 | same |
| Confirm: Merge PR… | dialog | 76 | 53 | same |
| ⋯ menu hints (`stageTrackerLeadActions` → `ham-menu-hint`) | ⋯ menu | server consequences (11–31 each) | server consequences (≤ 12 each) | Go budget test |
| `stageTrackerOpenTriageNeeded` → `stageTrackerSegments` / `stageTrackerHeadline` Open word (`tracker-row.js`, `tracker-words.js`) | Open chevron, chevron hover first word, row tooltip headline | *New · since 28m* on a reporter-trust hold; the ask lived only in the caption ([#15437](https://github.com/hivecommons/hive/issues/15437)) | *Triage needed · since 28m* (same word as the `needs-triage` chip / 015) | `TestStageTrackerNewRowRendering`, `TestStageTracker_ReporterTrustHoldReadsTriageNeeded` |
| `stageTrackerTriageNeededCaption` (`stageTrackerCaption` 015, `stageTrackerNewState` hold text) | row caption, feed | 110 ("Actionable, but no maintainer has looked at it yet; waiting for triage — triage needed: carries needs triage": *triage* ×3 after the chevron word) / 84 ("New · waiting for a maintainer's triage (add `triage/accepted`); the hive's next pass in 7m") | 31 ("Triage needed — accept or close"; the next-mover and next-pass narration stay on the chevron hover) | `TestStageTracker_TriageNeededStage`, `TestStageTracker_ReporterTrustHoldReadsTriageNeeded`, `TestStageTrackerNewState` |
| `stageTrackerLeadActionHtml` (`tracker-actions.js`) | the row header's inline lead button (chip slot) | — (the lead sat in the ⋯ menu only) | the menu entry's label (1–4), its hint as the hover | `TestStageTrackerLeadActionInline`, `TestStageTrackerMaintainerRowsHaveLeadAction` |
| Toasts (`STAGE_TRACKER_ACTING_CAPTIONS`, acted labels) | toast | 2–4 each | unchanged | — |
| `stageTrackerHumanGateHtml` + `stageTrackerHumanGateStatusText` / `stageTrackerHumanGateTip` / `stageTrackerHumanGateVerbs` (`tracker-human-gate.js`, [#17470](https://github.com/hivecommons/hive/issues/17470)) | the one human-gate pill in the chip slot: status segment, its hover, the verb buttons, the `…` menu | three or four controls for one gate — *Needs human · review* chevron word (3) + `sentinel` chip (1) + `Approve ▸` (1) + `Let hive decide ▸` (3) — and no verb at all for a sentinel alert or a held 090 (*Held · sentinel · confirm intent*, 4) | one pill: always the one word *Needs human* (2; reasons ride `data-ham-gate-reasons`, hover and popover; a sentinel alert is the row's own *Sentinel* badge) + fixed verbs per reason (1–2 words each, ≤ 3 visible, the rest behind `…`); hover = one line per reason (`review: <question>`, `sentinel: <rule>`) plus a `finishing: …` line when the server's finisher is a person; *settling…* (1) after a verb runs | `TestStageTrackerHumanGateRows`, `TestStageTrackerHumanGateWiring`, `TestStageTrackerSentinelLaneText` |
| `stageTrackerStripItems` holder token + `stageTrackerClaimantIconKind` (`tracker-row-strip.js`, `tracker-row.js`) on the PR in progress chevron ([#15541](https://github.com/hivecommons/hive/issues/15541)) | lit chevron word, chevron hover | *PR in progress* (bare; the holder token only reached PRs from review on) | *PR in progress · scanner ⬡*, *PR in progress · @odttlnt's clanker 🤖*, *PR in progress · @clubanderson 👤* — the same token and hover line as *Claimed ·*; the name ellipsizes before the one-line sub-row wraps; a detour word that already names them (*Returned to @bob's clanker*) does not repeat them | `TestStageTrackerClaimantChevronJS`, `TestStageTrackerPRClaimant`, `TestStageTrackerClaimantStage` |
| `stageTrackerHolderPresenceHtml` (`tracker-words.js`) after the holder token; `stageTrackerOfflineAuthorCaption` + `stageTrackerWaitingOn` at stage None (Go) | lit chevron holder suffix, chevron hover, row caption | *PR in progress · @odttlnt's clanker 🤖* (no live state; a fork PR the gate kept label-less read as unclassified even when the engine held it at 085) | *PR in progress · @odttlnt's clanker 🤖 · ■ offline 3h* (muted; *· ○ not registered* for a login with no profile here; nothing when online); caption "@odttlnt's clanker is offline 3h; a green PR is reviewed and merged without its author — hive adopts it only once it is returned (red CI, conflicts or review asks) and nothing is pushed for 15m"; a suppressed-label 085 record keeps *Needs human decision* | `TestStageTrackerHolderPresenceJS`, `TestStageTrackerUnclassifiedClankerPROfflineCaption`, `TestStageTrackerSuppressedDecisionRecordKeepsStage` |
| `stageTrackerLinkedPRProgress` (Go) + `stageTrackerEventText` / `stageTrackerNestedOpenPRs` (`tracker-motion.js`, `tracker-row-layout.js`) on an adoption pair ([#15495](https://github.com/hivecommons/hive/issues/15495)) | issue row caption, feed line, inline lead button | *fell back to Covered by pr — Covered by PR #15537 — Review swarm requested; … ; PR #15508 — Hive adopted this PR … — changes requested* (48) and a *Let hive decide — all 2 PRs* lead on a row with nothing to decide | *Covered by #15537 (adopted from @mendezr's #15508) — in CI / review* (11); the feed says *moved to* when an issue stops mirroring its PR; the pair counts as one open PR so no lead button | `TestStageTrackerLinkedPRProgressCollapsesAdoptionPair`, `TestStageTrackerAdoptionPairIsOneOpenPR`, `TestStageTrackerEventTextUnmirroredCoveredByPR` |
| `stageTrackerHealthHtml` (`tracker-health.js`), Go `askpolicy.Summarise`; `oneSectionHealthHtml` (Overview) | the line under the monitor's title bar, its hovers, and the same counts on Overview | *Moving 53 · Waiting for you 10 (security 2, choice 2, only you can do 1, still parked 5) · Waiting on something else 19 · Stuck 1 · Checking 2* | *Moving 55 · Your turn 5 · Waiting on something else 24 · Stuck 1*, and its hovers: *Decisions that wait for you: security 2, choice 2, still parked on GitHub 1.*, *Includes: a step only you can take 1, parked on GitHub with no question for you 4.*, *Includes 2 the hive is checking again.* ([#28903](https://github.com/hivecommons/hive/issues/28903)) (11 on the line; ≤ 30 per hover) | `stage_tracker_header_strip.test.js` |
| `stageTrackerMergedText` (`tracker-merged.js`) | the merge rates on the *Merged* strip and their hovers | *23.0/hr* | *23.0/hr now* and *26.4/hr 24h avg* (*0.8/hr 4h avg* on a hive with 4 hours of merges), and their hovers: *Merges per hour · trailing 60 min*, *Average merges per hour · past 24 hours* ([#28903](https://github.com/hivecommons/hive/issues/28903)) (2 and 3; ≤ 25 per hover) | same file |
| `stageTrackerFlowHtml` / `stageTrackerFlowTip` (new, `tracker-flow.js`; [#28085](https://github.com/hivecommons/hive/issues/28085), [#28331](https://github.com/hivecommons/hive/issues/28331)) | monitor title bar: *Produced N*, *Moving N*, *Merged N*, *Net ±N/h* with ▲ ▼ ▬, and their hovers; the Throughput menu badge *24/30/43 -* (`stageTrackerFlowBadge`) and its hover | — | 8 on the bar; 1 badge; ≤ 45 per hover (what is counted, the window, the last values, and why when it needs attention) | `stage_tracker_flow.test.js` |
| `stageTrackerSelectionTriage` (`tracker-actions.js`) | selection bar lead button / bulk ⋯ menu entry, summary toast | — (no bulk Accept triage; one row at a time) | *Accept triage (4 selected)* / *Accept triage (2 of 4)* with the hint *skips the 2 not waiting on triage*; one toast *Accepted 4 issues* | `TestStageTrackerBulkAcceptTriage` |
| Settings → Features → Auto-merge → "Merge only on current base" help (`renderGovFeatures`, `config-features.js`) and the Repos-tab override row / repo-card `current-base` chip ([#15335](https://github.com/hivecommons/hive/issues/15335)) | settingHelpMark popover, checkbox label, chip hover | — (new) | 56 (help), 5 (row label), 1 (chip) | `TestCurrentBaseSettingsMarkupNodeGuard` |
| `stageTrackerRowTabHtml` (`tracker-row-render.js`, [#25858](https://github.com/hivecommons/hive/pull/25858)) | the row's left-edge tab: its `aria-label` and `title` hover | — (new; only the small ★ marked a starred row) | 1–7: *Starred*, *End-user priority (filed by an end-user customer)*, *End-user priority and starred* — the glyph (★ / !) and the label never rest on colour alone | `TestStageTrackerRowTabClasses` |
| `stageTrackerRowToolsHtml` (`tracker-actions.js`), `hamStarToggle` (`tracker-filter.js`), `hamStarTellMoved` and `hamStarShow` (`tracker-star-show.js`) ([#28425](https://github.com/hivecommons/hive/issues/28425), [#28442](https://github.com/hivecommons/hive/issues/28442)) | the star's hover and accessible name when it was not saved; the toasts about a starred row | — (new) | *Star not saved on owner/repo#7: the reason. Press to try again.*; *owner/repo#7 moved to the top.*, or *owner/repo#7 moved to the top of its group.* with Group on, with **Show**; *owner/repo#7 is not in the list shown now.*; *Could not save the star on owner/repo#7: the reason*; *Could not take the star off owner/repo#7: the reason* | `stage_tracker_stars.test.js`, `stage_tracker_sort_starred.test.js` |


## Merge train settings (hivecommons/hive#16677)

These controls appear in **Settings → Auto-merge → Merge train**, immediately above Native GitHub merge queue (`renderGovFeatures`, `config-features.js`).
Each label includes its YAML hint and a help popover.

| Label | YAML key | Help text |
|---|---|---|
| Conflict-aware merge train | `auto_merge.merge_train.enabled` | Default on. Runs one front per overlap group so PRs changing the same files merge in order. False restores independent per-PR evaluation. |
| Rebase attempts per front | `auto_merge.merge_train.max_rebase_attempts` | How many rebase-resolve requests one PR may make behind one front before it parks at stage/085 for a human decision. Default 2; 0 uses that default. |
| Stall warning after | `governor.merge_train_stall_warn_s` | Seconds without progress before the Activity Monitor chip reads "Merge queue · stalled". Default 3600 seconds; 0 disables the warning. |

`TestMergeTrainSettingsMarkup` holds the labels, help popovers, YAML hints and placement; `TestMergeTrainSettingsPatchRoundTrip` holds the saved values and audit actions.

## Totals

| | Before | After |
|---|---:|---:|
| Server builders above (sum of longest branches) | ≈ 1,350 | ≈ 620 (of which ≈ 110 only ever shown inside Details) |
| #15315 hover, visible | ≈ 384 | ≈ 29 |

## Left as-is (follow-up)

- Merge-gate (080/095/100) chip details in `stageTrackerMergeGateInfo` are
  live clocks ("next pass in 42s", "soak 12m left"), short already. The
  word *sweep* left them in hivecommons/hive#15575 (see *Soaking rows*
  below); *soak* stays — it is the state, not the mechanism.
- The stage descriptions in `stagelabels.Table` are shared with the labels
  and the docs and were not shortened; the 090 chevron tip simply stopped
  appending them.

## Merge queue (hivecommons/hive#15395)

The owner read the train's slugs on the page — "front", "queued-behind" —
and asked what they meant. Every place the train's position appears now
uses the same words, and no user-facing train string carries either slug
(`TestStageTrackerMergeTrainOrdinalWords` and the Go `Sentence` test fail
on one). The column itself is **Merge queue** (was *Merge gate*; ids,
classes and JSON keys — `merge_gate`, `trackerColumnMergeGate` — keep the
old name).

| Builder | Reaches | Before | After | Held by |
|---|---|---|---|---|
| `STAGE_TRACKER_TRAIN_STATE_WORD` (`tracker-words.js`) | chevron label, gate pill | `front` → *Next to merge*, `queued-behind` → *In merge queue* | both *Queued for merge* (was *Merge queued*; one word with 080 and a recorded approval, #16653); the place tells them apart | `TestStageTrackerMergeTrainStateSlugsNeverLeak` |
| `stageTrackerTrainWord` | chevron label | *In merge queue · 2 of 6* / *front* (leaked) | *Queued for merge · 1st* / *· 2nd* / *· 3rd* … + *· ~4m* countdown | `TestStageTrackerMergeTrainOrdinalWords` |
| `stageTrackerTrainOrdinalOfN` + `stageTrackerTrainTagSuffix` / `stageTrackerTrainTagTip` | chevron label, gate pill, provisional suffix, chevron hover | *Merge queued · 1st* twice over on a page with two trains (owner: "how are there 2 'merge queued 1st'?") | *Queued for merge · 1st of 2*; past one train on the page *· train main.go* (overlap basename, else the head `#N`) ends the word and the hover leads *Train of 2 PRs overlapping main.go; merges after #15567.*; one train → no tag | `TestStageTrackerTrainTagOnTwoTrains` |
| `stageTrackerUnderRepair` → `stageTrackerAnchor` (Go: `stageTrackerTrainUnderRepair` → `stageTrackerItemColumn`) | chevron column | *Fixing · @hivecommons-hive[bot]* lit in the **Merge queue** column over the caption *fell back to Fixing — … — conflicting* (hive's own #15574: the refused merge's `merge-failed` gate still promoted the column) | the column follows the current state: under repair → CI / Review, whatever the stale gate or planner train says; the caption keeps the history | `TestStageTrackerItemColumnRatchet`, `TestStageTrackerFixingAfterMergeFailedColumn`, `stage_tracker_fixing_column.test.js` |
| `stageTrackerLeftTrainNote` + `STAGE_TRACKER_LEFT_TRAIN_NOTE` (Go: `stageTrackerLeftTrainNote`, `left_train`) | row hover | *merge train · 2 PRs · 1st: #15405* over a row whose chevron read *Fixing* (hive's own #15405, a maintainer requested changes) | the fixing row rides no train (no header, no ordinal, no rail); its hover ends *Merge train: left the merge train while being fixed; rejoins when green*; a train of one is no train | `TestStageTrackerTrainTagOnTwoTrains`, `TestStageTrackerMergeTrainUnderRepairLeaves` |
| `stageTrackerOrdinal` | chevron, hover, popover | — | `1st 2nd 3rd 4th … 11th 12th 13th 21st 22nd 23rd` | same |
| `stageTrackerTrainStalledWord` + `STAGE_TRACKER_TRAIN_HEAD_STALL_WORD` | chevron label (stalled train), Merge queue popover | *Merge queue stalled · head #15425 waiting for a maintainer (untrusted author) 1h21m* — painted `--yellow` on the amber active chevron, so the row read as an **empty** chevron (#15529, #15530) | rider: *Merge queue · stalled — waiting on #15425 (needs maintainer merge) · 1h21m*; head row: *Merge queue · stalled — needs maintainer merge · 1h21m*; the why comes from `head_state` (`needs-human` → *needs maintainer merge* / *needs a human decision*, `ci` → *waiting for CI*, `soaking` → *soak overran*, `ready` → *waiting for a merge sweep*, `merging` → *merge call in flight*, `fixing` → *being fixed by its author*, `unknown` → *head not in this view*); an unmapped `merge_train.state` falls back to its humanised name + place (*Waiting for front · 3rd*), never `''`; `.ham-seg.active .ham-queue-stalled` inherits the chevron's text colour | `TestStageTrackerMergeTrainStateSlugsNeverLeak` (every state × stalled × head_state × place), `TestStageTrackerMergeTrainPayloadStates` |
| `stageTrackerTrainQueueTip` | chevron hover | *Behind #15253 … Estimated turn: ~25m.* / *Front of the merge queue* | *2nd of 6 in the merge queue · behind #15253 · ETA ~25m.* / *1st of 6 in the merge queue · merges next · ETA ~4m.*; *· merge sweep running* lives here only (one label per chevron, #15416) | same |
| `stageTrackerTrainHeaderText` + `stageTrackerTrainIconHtml` | train header chip | `⛓ merge train · 2 PRs · front #15400` | (inline-SVG merge sign, hover *Merge queue*) `merge train · 2 PRs · 1st: #15400` | `TestStageTrackerMergeTrain` |
| `STAGE_TRACKER_TRAIN_STATE_PHRASE` + `stageTrackerTrainStateChipHtml` (`tracker-words-core.js`) | member row stage area | the rail accent and a bare place were the row's only train signal | a state chip beside the rail — *merge train · front* / *rebase possible* / *rebasing* / *rebase failed · needs a person* (error colour); visible text, no hover of its own; rows held out of the train (a duplicate, a claim conflict, an admitted candidate) render none — the gate pill and the overlap badge keep their words | `TestMergeTrainStatePhraseTableIsComplete`, `stage_tracker_merge_train_state_label.test.js` |
| `stageTrackerQueueMemberState` (`tracker-queue.js`) | Merge queue popover | *front of the queue* | *merges next* | `TestStageTrackerMergeQueuePopover` |
| `stageTrackerAnchor` (`tracker-row-anchor.js`) | which column lights | a 1st-in-train head at 050/070 lit **CI / Review** | every train state lights **Merge queue** | `TestStageTrackerMergeTrainStatesLightMergeColumn` |
| `stageTrackerHeaderHtml` | column header | *Merge gate* | *Merge queue* led by the merge-sign icon (same icon as the chip and the 080 chevron) | `TestStageTrackerHeader…` |
| Go: `prstage.MergeTrain.Sentence`, `stageTrackerMergeTrainFrontCaption`, `eta_basis` | gate reason, caption, hover | *front of the merge train (1st of 3)*, *Front of a merge train of N PRs* | *1st in the merge queue; merges next (1st of 3)*, *1st in a merge queue of N PRs* | `TestParseMergeTrainRejectsMalformed` |
| "merge gate" in decision copy (`delegatedecision` glossary, ladder, dashboard decided/new/vocabulary) | glossary, ⋯ hints, PR comments | *the merge gate merges it once every check passes* | *the merge queue merges it …* | `TestStageTrackerDecisionGlossaryMirrorsGo` |

## Base refresh on the board: one term, merge train (hivecommons/hive#26259)

The owner's ruling: one term only — merge train. The scheduler's *preparation*
vocabulary is gone from everything a person reads (`TestOneTermMergeTrain` guards it); the base refresh is a step
the front of a merge train goes through, not a second queue with its own name.
Stored lane reasons (`base-refresh:*`), the payload field
`/api/stage-tracker.base_preparation` and Go identifiers keep their names and are
mapped at the display layer.

| Builder | Reaches | Before | After | Held by |
|---|---|---|---|---|
| `stageTrackerPreparationHeaderHtml` (`tracker-preparation.js`) | train header chip | the retired name, *· 3 PRs · front: #45* | *Merge queue · one at a time · 3 PRs · front: #45* with trains off, *Merge train · …* with them on (hivecommons/hive#28786) | `stage_tracker_preparation_visual.test.js` |
| `stageTrackerMergeWaitingWords` (`tracker-preparation.js`) | the header chip above a base's line | *Merge train · one at a time · 7 PRs · front #45* | *Merge queue · 7 PRs waiting to merge · 3 of 6 refreshing · 2 groups share files (2, 2)* with trains off, *… · 2 trains (2, 2)* with them on (hivecommons/hive#28786) | `stage_tracker_merge_train_mode.test.js` |
| `stageTrackerMergeTrainLead` + `stageTrackerCombinedRowHtml` (`tracker-preparation.js`) | the header chip's lead word, and the combined change request under it | *Merge train · one at a time · 3 PRs · front #7* with trains off; the train pull request only a *combined CI run* link in the header | *Merge queue · one at a time · 3 PRs · front #7* with trains off — no word the header says contains "train" — and with trains on the combined change request drawn as a row of its own, *Combined change request #90 · testing #7 + #8* (hivecommons/hive#28786) | `stage_tracker_merge_train_mode.test.js` |
| `stageTrackerSimpleLabel` / `stageTrackerQuietLabel` seat line (`tracker-row-simple.js`, `tracker-health.js`) | the hover of a row that holds a place in line | *2nd in its merge train.* | *2nd in the merge queue, behind #6.* — the place stays and names the front it waits behind (hivecommons/hive#28786) | `stage_tracker_work_mark.test.js`, `stage_tracker_simple_view.test.js` |
| `stageTrackerSimpleLabel` Merge queue hover line (`tracker-row-simple.js`) | the hover of a *Merge queue · 2nd* chevron, after its slot line | — | *2nd, behind #5.* — the place names the front it waits behind, never the word "train" (hivecommons/hive#28786) | `stage_tracker_work_mark.test.js` |
| `stageTrackerPreparationPlace` | header/node help, off-page member lines | *Preparing* / *Waiting 2nd for preparation* / *Waiting for preparation · position not yet confirmed* | *merge train · 1st of 3 · refreshing on the new base* / *merge train · 3rd of 3* / *merge train · position not yet confirmed*, with the row's own place when it has one (*merge train · 3rd, position not yet confirmed*) | same |
| `stageTrackerPreparationCommentHtml` | row comment | *… · preparing base* | *… · refreshing on the new base* | same |
| `stageTrackerPreparationWord` / `stageTrackerPreparationChipHtml` (`tracker-queue.js`) | fallback badge, Merge queue popover | *Preparing base* / *Waiting for preparation behind #7* | *Merge train · refreshing on the new base* / *Merge train · waiting behind #7* | `TestStageTrackerPreparationRendering` |
| `stageTrackerPreparationPopHtml` | Merge queue popover | heading *Base preparation · repo → base*, foot *… not ready train seats …* | heading *Merge train · repo → base*, foot *Persisted FIFO tickets of one merge train, not GitHub native queue membership* | same |
| `stageTrackerQueueSync` summary | Merge queue chip (off-rail fallback) | *1 owner · 1 waiting · 1 unverified tickets* / *prep unknown* | *1 front · 1 waiting · 1 tickets not yet confirmed* / *merge train unknown* | same |
| Go `humanizeStageReason` (`stage_tracker_caption.go`) | row caption, feed | *waiting for admission to final base preparation* / *preparing the current base; …* | *waiting for admission to the merge train* / *refreshing on the new base; …* | `TestBasePreparationCaptionNeverAdvertisesReady` |
| Go `stageTrackerPreparation` (`stage_tracker_preparation.go`) | queue `message`, ticket `detail` | *Preparation unknown: …* / *No recorded preparation tickets* / *Head changed; current preparation unverified* | *Merge train unknown: …* / *No recorded merge-train tickets* / *Head changed; current ticket not yet confirmed* | `TestStageTrackerPreparationLifecycle`, `TestStageTrackerPreparationRendering` |

## Merge train stacks on the Merge queue popover (hivecommons/hive#26342)

The stack's running totals lived only in the log; the popover now carries
them, one block per base, beside the trains (`stageTrackerQueuePopHtml`
draws them from `GET /api/stage-tracker`'s `merge_train_stacks`, which
projects the same durable ledgers the lanes write —
`stage_tracker_merge_train_stack.go`).

| Builder | Reaches | Before | After | Held by |
|---|---|---|---|---|
| `stageTrackerTrainStacksPopHtml` (`tracker-queue.js`) | Merge queue popover | — (log lines only) | heading *(merge sign) repo → base · merge train stack · stacking off · checks: build, test · paused: why*; one row per ref *1. #42 · hive-train/main/9/1 · required checks passed, merges when the ones ahead have merged* / *waiting for required check build* / *required checks running*; foot *6 members merged in 4 CI cycles (1.5 per cycle; one at a time: 1) · 10 refs built · 3 wasted · 1 members ejected · 0 heads pushed to stacked pull requests (must stay 0; one at a time: at least one refresh head per merged pull request)* | `TestStageTrackerMergeTrainStacksProjectsLedgerWithSettings`, `TestStageTrackerMergeTrainStacksOptedOutAndPaused` |
| `stageTrackerQueueSync` stack count (`tracker-queue.js`) | Merge queue chip, chip hover | — | *2 · 1 stack* after the train-PR count, *0 · 1 stack* with no train (the separator is unconditional — without it the count glued to the train digits as *01 stack*); hover adds *· 1 base tested as a stack*; the chip stays visible with no train while a base is tested as a stack | `TestStageTrackerMergeQueueChipNode` (the four-argument wiring; the count string itself has no test) |

## Contribute page model label (hivecommons/hive#25990)

The Contribute page's fleet card, run history and both Live Activity views
share one model formatter (`ccModelWithSource` in `contribute_landing.go`,
mirrored by the Go `modelSourceLabel`). For a LiteLLM or router alias with no
recorded upstream it used to print the lookup failure in red on every line.

| Case | Before | After | Held by |
|---|---|---|---|
| Alias `rits/zai-org/glm-5-3`, proxy refused the lookup | *rits/zai-org/glm-5-3 · real model unknown (their LiteLLM proxy refused the lookup)*, the reason in red | *glm-5-3 · from alias rits/zai-org/glm-5-3*, the note muted; the cause and the contributor's fix in its tooltip | `TestCCModelFromAlias_FeedLine`, `TestModelSourceLabel_AliasDerived` |
| Alias that is a bare name | *glm-5-3 · real model unknown (…)* | *glm-5-3 · from alias* | same |
| Alias the proxy spreads over several models | *alias · real model unknown (this alias spreads requests over several models)*, red | unchanged | same, `TestCCModelStatusReasonInRed` |
| Alias with no final segment (ends in `/`) | *alias · real model unknown (…)* | unchanged | same |
| Recorded or proxy-resolved upstream | *alias → upstream* / *upstream via LiteLLM* | unchanged | `TestCCModelWithSource_Behaviour` |

"from alias" is a display word. It is never stored as a model source and the
name beside it is never stored as the resolved model, so rankings and
admission read the same values as before
(`TestAliasDerivedNameNeverCountsAsObserved`).

## Soaking rows (hivecommons/hive#15575)

The owner read a soaking row as **🕓 Soaking · ready — merge sweep…**
(truncated) with the caption *…the pre-merge soak window is running —
soaking, 0s left at the last sweep*. "Merge sweep" is the lane's internal
name for its pass, not a state the reader cares about, and "0s left" on a
row still called *soaking* was the lane's last read, not the time now. The
three states, in the owner's words:

| State | Chevron | Hover / caption |
|---|---|---|
| soak running | **Soaking · 4m left** (counts down in place) | *Head abc1234 must sit 30 minutes without new commits before the hive merges it · 4m 10s left · soak ends 8:42 PM* / caption *Admitted by the automerge lane; soaking — 4m left* |
| soak elapsed, waiting for the lane's next pass | **Soaking · complete** | *… soaked since 8:42 PM. Soak complete — merges on the next pass (next pass in 3m).* / caption *Admitted by the automerge lane; soak complete — merges on the next pass* |
| soak elapsed and the lane's pass is on it | **Mergeable · merging now** (⟳ spins) | *… Mergeable — merging now.* |

Since [#28840](https://github.com/hivecommons/hive/issues/28840) the caption's countdown is the page's, not the payload's: the server serializes the countdown-free sentence (*Admitted by the automerge lane;
soaking*) so a soaking board keeps its ETag, and the board appends *— Xm left* from the soak's end time (`stageTrackerSoakCaptionLive`, `tracker-words-stage.js`), re-deriving it on the 15 s cue tick (`stageTrackerSoakCaptionSync`) so the words keep moving while the poll answers 304 and no payload arrives.
The displayed copy is the sentence above, unchanged.

| Builder | Reaches | Before | After | Held by |
|---|---|---|---|---|
| `stageTrackerSoakWords` (`tracker-words.js`) | 095 chevron label + hover, 060/080 detail | *Soaking · ready — next sweep in 3m* / *ready — merge sweep running* / *ready — sweep due now*; 060/080 *soaked — next sweep in 42s* | *Soaking · complete* / **Mergeable · merging now**; 060/080 *soak complete* / *soaked — merging now* | `TestStageTrackerSoakNode` |
| `stageTrackerSoakTick` | the same label between polls | detail only | detail and, at 095, the word (*Soaking* → *Mergeable* when the pass was already on it) | same |
| `stageTrackerNextPassWords` (new) + `stageTrackerGateCountdownSync` | 080 detail, soaking-without-clock detail, hovers | *next sweep in 42s* / *sweep due now* / *soak window complete* | *next pass in 42s* / *pass due now* / *complete* | `TestStageTrackerMergeGatePillNode` |
| `stageTrackerMergeGateInfoFor` (pass on a pre-admission row) | 060 detail + hover | *merge sweep running* / *hive's merge sweep is running on this PR now.* | *checking now* / *hive is checking this PR now.* | same |
| `stageTrackerTrainEtaDetail`, `STAGE_TRACKER_TRAIN_HEAD_STALL_WORD.ready` | queue chip, stalled train | *any sweep now*, *waiting for a merge sweep* | *any moment now*, *waiting for the next merge pass* | `TestStageTrackerMergeTrainQueueChip` |
| Go `stageTrackerSoakCaption` (new), `humanizeStageReason` | 095 caption | *…soak window is running — soaking, 0s left at the last sweep* (the lane's last read, never aged) | *…soaking — 7m left* aged from the last read, *…soak complete — merges on the next pass* once it runs out (since #28840 the payload ships *…soaking* and the page appends the countdown) | `TestStageTrackerSnapshot…` (pr102) |
| Go `mergeTrainHead…` reasons, `eta_basis`, `stageTrackerMergingCaption`, decided *Approved* text | gate reason, hover, caption | *merges on hive's next sweep*, *next sweep in 40s*, *the automerge sweep's merge call* | *merges on hive's next pass*, *next pass in 40s*, *the automerge lane's merge call* | `TestStageTrackerMergeTrainQueue…` |

Left for a follow-up under the same issue: the ⋯ decision consequences and
`Next` sentences (*Hive's merge sweep merges it on its next pass…* in
`api_repo_item_decision.go`, `row_action_result.go`,
`delegated_decision_human_merge.go`) and `STAGE_TRACKER_MERGE_PATH_WORDS.sweep`
(*automerge sweep* as a merge **path** name on merged rows).

## All labels dialog ([#27917](https://github.com/hivecommons/hive/issues/27917))

`js/tracker-label-dialog.js`. The title, the filter box placeholder, the count
(*52 labels · 0 selected*), **Clear** and the chip tooltips are unchanged.

| Words | Where | Held by |
|---|---|---|
| *Stages* | heading over **Your turn** and the stage chips | `labels_dialog.test.js` |
| *Labels* | heading over the label chips | same |
| the shared prefix (*kind*, *size*) | name of a group of two or more labels | `labels_dialog.test.js` |
| *Other* | name of the last group: labels with no shared prefix | `labels_dialog.test.js` |

## Hive notes, show then tuck

| Builder | Reaches | Words | Held by |
|---|---|---:|---|
| `stageTrackerEventHtml` with auto-collapse on (`tracker-motion.js`) | the row's event line, open for 30 s then tucked into a ⬡-i button | the line itself unchanged; the button adds `aria-label` *Hive note* (2) | `TestStageTrackerNoteTuckNode` |
| `stageTrackerNoteTitle` | the button's tooltip | the line and its age: *Hive: moved to CI / Review · 2m ago* (≤ line + 3) | same |
| `stageTrackerNoteTuckSectionHtml` (`tracker-sound.js`) | ⚙ → Hive notes | title (2), hint (≈ 70), *Auto-collapse hive notes (default on)* (5) | `TestStageTrackerNoteTuckWiring` |

## Rows arriving and leaving (hivecommons/hive#25864)

| Builder | Reaches | Words | Held by |
|---|---|---:|---|
| `stageTrackerRowSay` with `STAGE_TRACKER_ROW_SAY_NEW` (`tracker-motion.js`) | a visually hidden `.ham-row-say` word on a row that just arrived, removed when its flash ends; screen readers only, nothing visible | *new* (1) | `TestStageTrackerRowMovementWiring`, `stage_tracker_row_movement.test.js` |
| `stageTrackerRowSay` with `STAGE_TRACKER_ROW_SAY_GONE` | the same hidden word on a row held before it leaves the list | *removed* (1) | same |

## The Simple row view (hivecommons/hive#26567)

The Activity Monitor opens in a **Simple** view (a per-browser choice,
`hive.tracker.view`; hub default in ⚙ → Rows). A row is one lit chevron with
at most one short fact, one pill at most, and an age; the Detailed row sits
behind the details chevron at the end of the strip. The server settles the row
(`stageTrackerResolveRow` → the `simple` payload) and the renderer derives
nothing.

| Builder | Reaches | Words | Held by |
|---|---|---:|---|
| Go `stageTrackerResolveRow` → `StageTrackerSimple` (`stage_tracker_consistency.go`; the `simple` payload per row) | every Simple-row word below, via the chevron word, fact, marker and `why` | column name (≤ 3) + at most one fact: *conflicts*, *red*, *waits for merge train slot* (at *Merge queue*), *passed* (followed by a security icon, `simple.security`, when a security sign-off is what the row waits for; the icon also follows a review's count while the review has not passed), *changes requested*, *fix owed* (the review or a maintainer asked for changes on this head, [#28794](https://github.com/hivecommons/hive/issues/28794)), *fix pushed*, *stuck: needs you* (at *PR in progress*: the one state outside a finished review that asks), *re-running a check*, *12/14* (1); the Simple chevron shows the fact only where `stageTrackerSimpleLabel` keeps it | `TestStageTrackerResolveRow`, `TestStageTrackerResolveRowCoversEveryState`, `TestStageTrackerChevronSaysWhoIsNext` |
| Go `simpleSignOffQuestion` / `simpleOfflineQuestion` (same file) | the `why` behind a needs-decision row whose verdict recorded no question of its own | 7 / 10 | — (the resolver's paths run under `TestStageTrackerResolveRowCoversEveryState`; no test asserts the words) |
| Go `unparkedIssueApproval` (`stage_tracker_consistency.go`) | the reply and row result when Approve lands on an issue that needs a person but wears no parking label | *go with the recommendation* (4) | rides `handleUnparkedIssueDirection`, covered by `TestRepoItemDecisionDirectionOnUnparkedIssueIsRecorded` for a typed direction and by `TestApproveOnUnparkedIssueThatNeedsDecisionRecordsDirection` for the Approve fallback |
| Go `stageTrackerDecisionFact` (`stage_tracker_recorded_decision.go`) | the Simple row's one fact on an issue a person just acted on: what came of the newest decision, and the longer reason when the row still waits | *released to agents* (3), *decided, still held: <short>* (3 + the withheld short), *hive is deciding* (3), *decision not applied* (3), *owner must decide* (3), *owner must choose an option* (5) | `TestDecidedRowReadsDifferently` |
| `stageTrackerSimpleWords` + `STAGE_TRACKER_SIMPLE_COLUMNS` / `STAGE_TRACKER_SIMPLE_WORDS` (`tracker-row-simple.js`) | the Merge-queue chevron's words only: `stageTrackerSimpleLabel` calls it for that one branch, and every other stage's words, its *· hold* / *· 2/5* qualifiers and every hover sentence (a dropped fact, a re-running train member's place) are the `stageTrackerSimpleLabel` row's — the column or the merge-queue word that says more, plus at most one short fact (*Merge queue · 2nd*, *Soaking · 4m left*, *Merging*, *Merged*) | ≤ 3 | `stage_tracker_simple_view.test.js` (*a row that needs nothing…*, *the merge queue may carry one fact…*) |
| `stageTrackerDecisionQuietText` (`tracker-decision-mark.js`) | the lit chevron's hover once a row action stopped animating on an unchanged row, both views | *Decision recorded 30m ago; the row has not moved yet* / *Action recorded 30m ago; the row has not changed yet* / *Your decision is needed: …* + the server's sentence | `stage_tracker_decision_mark.test.js` (*it ends after the limit…*, *a choice left to the owner stops it…*) |
| `stageTrackerWorkLine` / `stageTrackerWorkMarkHtml` (`tracker-work-mark.js`), with `work.next` and `work.moving` from Go `stageTrackerSetWorkNext` (`stage_tracker_work_next.go`) | the hover of the lit PR in progress and Review chevrons and of their mark, both views | one line: *Working on it now: sam (clanker), for 1h. Last push 27h ago.* / *Waiting for a worker: no one is working on this. Last push 27h ago.* / *Waiting on sam (clanker): held for 35h with no push.*; *Draft.* leads on a draft nobody works on. On a row that is moving, *Moving: checks are running on this head.*, *Moving: a review is running.* or *Moving: pushed 5m ago.* comes first. `work.next` adds a last sentence on PR in progress: *The hive takes it over in 3h if nothing is pushed.*, *The hive does not take it over.*, *The hive takes it over on its next sweep.* (past its time: due, not overdue), *The hive looks at it again in 10m.*, *A hive worker takes it in 25m.*, *It is on offer to workers now.*, *It is on offer to workers now and is handed out first.* (past the offer limit: the lane leads with it, and the miss is counted, not restated on the row) On Review: *Reviewing it now: sam (clanker), for 5m.* / *No reviewer is on this. Waiting for a free reviewer for 40m.* / *Reviewers will not take this head: check native-queue-policy is red.* / *Review is finished (5/5). Waiting on your decision.* | `stage_tracker_work_mark.test.js` (*the lit PR in progress chevron names who is on it, or that nobody is*, *the lit Review chevron carries one of the same two marks*, *Simple: a draft shows its checks, and the hover says what happens next*); `TestWaitingRowSaysWhatHappensNextAndWhetherItMoves27710` |
| `stageTrackerSimpleMarkerHtml` + `STAGE_TRACKER_SIMPLE_MARKERS` / `STAGE_TRACKER_SIMPLE_DECISION_WORD` | the row's only pill and its buttons, which come and go together: *On hold*, *Blocked* (plain markers, no buttons, on a PR, a later-stage row or an early-stage issue whose wait ends by itself; an early-stage blocked issue wears *You: decide* only when its wait is not healthy) / *You: decide* + *Approve and merge* (*Approve* on an issue; drawn only where approving moves the item) + *Let hive decide* (left out where the hive cannot decide, `simple.no_delegate`; no *Send back* button: *Give direction* is in the row menu), and one *Why you:* line, a template sentence of at most 90 characters (`stage_tracker_simple_why.go`). The row script still carries a *You: release the claim* branch, but the server no longer sends that ask — the hive releases a person's quiet claim itself at `governor.claims.no_evidence_release_s` — so the pill never draws / a grey *Waiting for sam* with no buttons, or, once the hive answered, the answer sentence in the button's place | 2 + 3 + 2 + 3, or 2 + the answer + 2 owner buttons, or 3 (*Waiting for sam*) | same (*a pill that asks comes with something to press…*, *an early-stage row nobody is moving…*, *the row reads differently after Let hive decide*); `TestStageTrackerQuietWaits` pins the quiet *Blocked* marker and its one line; `TestPersonClaimNeverAsksToBeReleased` pins the ask's absence |
| Go `stageTrackerNextStepStuck` (`stage_tracker_next_step.go`) | the `why` behind an early-stage issue row nobody is moving: *Waits for a maintainer to accept it*, *Parked until a person decides*, *Still waiting out its owner's grace*, *Its pull requests are merged, and nobody has said what is left* | ≤ 13; a blocked row's `why` is the blocked sentence plus its clause (rows below) | `TestStageTrackerNextStepStuck` |
| Go `delegatedecision.CannotDecide` / `MoveForward` / `CloseVerified` (`pkg/delegatedecision/early_stage.go`, the asks in `pkg/dashboard/api_repo_item_decide_next_step.go`) | the hive's answer once it cannot decide, as the row's sentence and the one comment posted on the issue: *Waiting for #42 to be done* (the row's own blocked sentence), *Claim released: …*, *Unblocked: …* | one sentence (≤ 24 in the hive's own words) | `TestNextStepDecideOutcomes`, `TestNextStepAnswerIsPostedOnce`, `TestNextStepAlreadyUnblocked` (a board lagging behind GitHub does not send the owner to undo a block already gone) |
| Go `nextStepOwnerActions` (`stage_tracker_next_step.go`) | the owner's own buttons that stand in for *Let hive decide* once the hive answered: *Unblock*, *Put on hold*, *Release*, *Close*, *Approve*, *Say what is left* | 2 buttons (3 on an issue worked on before) · ≤ 4 each | `TestStageTrackerSimpleActionWire` (the wire only; the labels ride `TestNextStepDecideOutcomes`) |
| Go `stageTrackerCoveredByUnstagedPR` (`stage_tracker_coverage.go`) | the caption of an issue whose pull requests are all merged: *No open PR covers this issue: the PRs that answered its listed items are merged, and nobody has said what is left* | ≤ 25 | `TestCoveredByUnstagedPRDoesNotClaimCoverage` |
| Go `stageTrackerRowBlocked` (`stage_tracker_consistency.go`) | a row that lacks a permission: *Waiting for a permission only a maintainer can give.* | 9 | no test pins the words |
| Go `github.BlockedSentence` (`pkg/github/issue_blocked_sentence.go`) | why an issue is blocked: beside its marker, in its chevron's hover, and as the hive's answer: *Waiting for #194 to be done.* / *Waiting for #335, then #336.* / *Waiting until 5 Feb 2027.* / *Waiting for you: create the self-signed certificate.* / *Blocked, and nobody recorded why.* | ≤ 12; the quiet-wait rows below replace or extend it on a blocked row | `TestBlockedSentence`, `TestStageTrackerBlockedWhyOnRows` |
| Go `stageTrackerOpenChildrenWhy` (`stage_tracker_quiet_wait.go`) | the line of a parent or tracker blocked on its own open child issues, beside its marker and in its chevron's hover: *Waiting for its 12 open child issues (0 of 12 done).* / *Waiting for its last open child issue (18 of 19 done).* | ≤ 11 | `TestStageTrackerQuietWaits` (*a tracker with every child open…*, *a decomposed parent with one child left…*) |
| Go `blockedCycleSentence` (same file) | the blocked line, in place of `github.BlockedSentence`, when the issue and what it waits for wait for each other: *Waiting for #12, which waits for this issue. Neither moves until one is unblocked.* | ≤ 14 | `TestStageTrackerQuietWaits` (*two issues that wait for each other…*) |
| Go `stageTrackerUnhealthyWaitWhy` (same file) | the clause appended to the blocked sentence when a wait that names what it waits for still asks: *That pull request is merged and this issue is still blocked.* / *That pull request was closed without merging.* / *It has waited 15 days.* | the blocked sentence + ≤ 11 | `TestStageTrackerQuietWaits` (*the pull request it waits for merged…*, *a wait past the age limit…*) |
| Go `stageTrackerPointAtAskingBlocker` (same file) | the clause a quiet wait's line ends with when the item in front of it needs a decision: *#23 needs a decision first.* | ≤ 6 | `TestStageTrackerQuietWaits` (*what it waits for needs a decision…*) |
| `stageTrackerSimpleLabel` / `stageTrackerSimpleFactLine` (`tracker-row-simple.js`), `stageTrackerWorkFaceHtml` / `stageTrackerWorkSayHtml` (`tracker-work-mark.js`) | the Simple row's lit chevron: the stage and at most one qualifier, and its hover lines; every text is listed under [The lit chevron's words](#the-lit-chevrons-words) | ≤ 4; ≤ 8 per usual hover line, 23 and 8 for *checking* | `stage_tracker_work_mark.test.js` (e.g. *PR in progress has exactly three texts, whatever the fact*, *a row waiting for its merge train slot reads "Merge queue · 2nd" on the Merge queue chevron*, *a worked PR or review shows the worker's face as Claimed shows its holder, and none when nobody is named*) |
| Go `stageTrackerUnansweredAsk` (`stage_tracker_rule_ask.go`) | the hover of a row the rule would ask about while nobody can answer yet: *Waiting: your decision is being carried out* / *Waiting: its pull request asks you on its own row* / *Waiting: the hive asks you once this head can be decided* / *Waiting: <what is under way>; then the hive asks you* | ≤ 11, or what is under way + 6 | `TestAnAskNobodyCanAnswerYetIsNotAnAsk` |
| Go `permissionBlock.sentence` (`permission_block.go`) | the second line and the chevron's hover of a row that stands still on a missing permission: *Blocked: the hive is not allowed to re-run CI on acme/api (its GitHub App has read-only access to Actions there, and the repository has no re-run workflow). To unblock it, press Re-run on GitHub, or ...* | ≤ 60 | `TestARowThatNeedsARerunNamesThePermissionAndOffersIt`, `TestOtherPermissionBlocksNameThePermissionToo` |
| Go `simpleFactNeedsRerun`, `rerunOnGitHubLabel` (`stage_tracker_rerun_refused.go`) | a pull request that needs only a CI re-run the hive may not start: its chevron *CI · needs a re-run*, and its button *Re-run on GitHub* beside *Let hive decide* | 4; 3 | `stage_tracker_work_mark.test.js`, `TestARefusedRerunIsNotACodeDecision` |
| `stageTrackerPRIssueSlot` (`tracker-filter.js`), drawn by the Simple row head (`tracker-row-simple.js`) | what stands in place of the issue number when the issue a pull request closes is already closed: *closes #41, already closed* | 4 | `stage_tracker_work_mark.test.js` (*the issue of a pull request row: the one it closes first…*) |
| `stageTrackerSimpleActiveHtml` (`tracker-row-simple.js`) | under the row's age, how long ago anything last happened on it: *2h ago* / *active*, with the tooltip *Last activity: 2h ago* / *Last activity: just now*; nothing where the server does not know | ≤ 2; ≤ 4 | same file (*under the age stands how long ago anything happened…*) |
| `stageTrackerRestartHtml` (`tracker-health.js`), Go `simpleWhyUnread` (`stage_tracker_freshness.go`) | the one line above the table, in place of the health counts, only when the saved board has no row still current (no usable file, or all of it past its limits): *The hive restarted at 03:36 and is reading the board again.*; a row not read since (its `unread`) shows its stage alone, and its hover says *As it was before the hive restarted. The hive is reading the board again.* While a saved row is current the board shows the previous process's rows with no notice, and a row past a limit or not on the saved board reads *checking* instead ([#28006](https://github.com/hivecommons/hive/issues/28006)) | one line; the row's stage alone | `stage_tracker_restart_notice.test.js` (*one notice takes the place of the counts while the board is unread*, *an unread row shows its stage only; a stale one still says checking*) |
| `stageTrackerChevronShort` (`tracker-work-mark.js`) | what a chevron too narrow for *Open · blocked* shows: its qualifier alone, *Blocked*, *Hold*, *3/5*, *2nd*, *3h*; *PR in progress* is *PR*, *PR waiting* is *Waiting*, *CI · re-running a check* is *Re-running*; the Detailed row's longer ones are said shorter: *Fixing*, *Waiting*, *Released*, *Deciding*, *Held*, *Decide*, *Choose*, *Queued* | ≤ 2 | `stage_tracker_work_mark.test.js` (*a chevron too narrow for its words has a short form that keeps the qualifier*) |
| `stageTrackerClaimLine` / `stageTrackerClaimFaceHtml` (`tracker-work-mark.js`) | the Claimed chevron: *Claimed · 3h* and the holder's face, the hover's second line *Claimed by sam (clanker) 3h ago. No pull request yet.* | ≤ 3; ≤ 12 | `stage_tracker_work_mark.test.js` (*a Claimed chevron shows who holds it, for how long, and whether they are on it*) |
| `stageTrackerChevronFaceHtml` (`tracker-work-mark.js`) | the face on a Simple row's lit chevron at every stage, from `simple.actor`: whoever is on the row, or whom it waits for. Its badge is a robot for a *ClankeR worker*, a mast for a *contributor relay*, a person for a *person* or a session under their login, and the hive's mark for a *hive agent*. A row that waits for you shows your own face, or, when the page does not know your login, a person's mark reading *You (waiting for your decision)* |
| `stageTrackerClaimReleaseAction` (`tracker-actions.js`) | ⋯ → *Release claim…* with *held by sam*; greyed: *Needs the owner role* / *Sign in with write access to this repo* / *The hive did not record this claim: take sam off the issue on GitHub* / *The hive did not record this claim: it ends when sam stops working on the issue* | 2 | same file (*Release claim is in the menu of a Claimed row, for those the endpoint lets*) |
| `stageTrackerActionPayload` (`tracker-actions.js`) | the *Release claim* dialog: *Release the claim of sam (clanker), held for 3h, on #9 as ann? The issue becomes free for the next pass, and the claim ledger comment and the audit log record your reason. Reason* | ≤ 40 | no test pins the words |
| `STAGE_TRACKER_CLAIM_BACK` (`tracker-decision-mark.js`) | the hover of a row still claimed after a release: *Release was recorded but the claim came back.* | 9 | `stage_tracker_decision_mark.test.js` (*a released claim animates until the row leaves Claimed; a claim that came back is said*) |
| `stageTrackerParkedWord` / `stageTrackerParkedLine` (`tracker-work-mark.js`) | the word a held or blocked row's lit chevron ends with, *· hold* / *· blocked*, and a held row's hover line: *On hold since Dec 20, 2026 by ann.* (with *: the reason* when one was given) / *On hold: a person parked this; the hive leaves it alone.* | 1; ≤ 12 | `stage_tracker_work_mark.test.js` (*a row on hold or blocked says so in its lit chevron, at any stage, with no work mark*) |
| Go `gateAskReview` / `gateAskQuestion` (`stage_tracker_next_step.go`), on the Simple pill | the ask that replaces the hold marker on a finished pull request held only by a gate label of the hive's own: its answer line *Waits for a maintainer's review. Anyone with write access may release it to merge.* / *Waits for an answer to the hive's comment. Anyone with write access may release it.*, its one button *Release*, and its `why` appending *Label: ready-for-review* | ≤ 15 + the label | `gate_label_asks_test.go` (`TestAGateLabelAsksInsteadOfHolding`, `TestReadyForReviewDoesNotKeepWorkersOff`) |
| `stageTrackerChevronHover` (`tracker-work-mark.js`) | every chevron's hover: the chevron's own text uncut, then a line per detail | the chevron's text | same file (*the hover starts with the full chevron text, with and without a work line*) |
| Go `actionHistoryEntry` / `actionHistoryLabels` (`stage_tracker_action_history.go`), drawn by `stageTrackerRowHistoryHtml` (`tracker-row-history.js`) | the list behind the history icon beside a Simple row's age: one line per action a person took from the dashboard, oldest first (*Approved*, *Gave direction: …*, *Let hive decide: …*, *Closed as superseded by #41*, *Put on hold*, *Released claim*), with *N earlier actions not listed* above them past 10 | 2 to 5, plus up to 80 characters of typed text | `stage_tracker_action_history_test.go`, `stage_tracker_row_history.test.js` |
| `stageTrackerProvenanceIconHtml` / `stageTrackerProvenanceCardHtml` (`tracker-provenance.js`), filled by Go `itemProvenanceFor` (`api_repo_item_provenance.go`) | the provenance icon at the start of every row (*Where acme/api#7 came from*) and its card: *Opened by the hive's scanner agent, using …, 3 d ago (…).* / *Opened by ann.*, then *Who has been on this* with one line a person: *alice reviewed it for security 2 h ago (…). Commit abc1234. 3 actions in all.* / *worked on a fix* / *claimed it*; *Loading…*, *Could not load this. Close it and open it again to retry.*, *Nothing is recorded for this item yet.* The *Opened by* sentence is also in the *Let hive decide* dialog | ≤ 14 a line | `stage_tracker_provenance.test.js`, `api_repo_item_provenance_test.go` |
| `stageTrackerSimpleWhyHtml` (`STAGE_TRACKER_SIMPLE_WHY_LINE_MAX`) | the one line under the title: *Why you: …* on a row that asks you, the server's `why` without its lead-in, clipped at 160 characters, the full text in its tooltip; the Open-wait line of the row below, drawn whole, on an Open row that asks nobody; and, on any row whose review checked a maintainer's requested changes, a line with the count (*2 of 2 requested changes done*), each point and its evidence on hover | ≤ 160 characters | `TestStageTrackerSimpleRowSaysWhatItWants` |
| Go `stageTrackerSayOpenWait` + `stageTrackerBlockedLine` / `stageTrackerLikelyDoneLine` / `stageTrackerOnOfferLine` (`stage_tracker_open_wait.go`) | what an Open issue row nobody is asked about waits for, as the line under its title and the quiet chevron's hover (`stageTrackerQuietLabel`, `outcome.line`), said once — beside the *Blocked* marker on a blocked row, whose marker, fact and chevron word it also sets; the chevron gets no word for it beyond *blocked*: *Waiting until 29 Jun 2027: no owner for the enforcement phases.* (the date on record, read out of the marker or a worker's report) / *A worker says this issue is blocked: the test needs a real cluster.* / the blocked sentence's own shapes (rows above) / *Merged #5 covers this. The hive is checking whether to close it.* / *Waiting: no worker is offered it: its owner has it first* / *On offer to workers for 3 h. 2 workers gave it back.* | ≤ 12 a shape, or the reason on record whole (the line is drawn whole, its #N as links) | `TestAnOpenRowSaysWhatItWaitsFor`; `stage_tracker_simple_view.test.js` (*an Open issue nobody is asked about says what it waits for under its title; its chevron gets no new word*); `stage_tracker_work_mark.test.js` (*the quiet chevron says the same words from the same fields, one word at most*) |
| `stageTrackerSimpleClip` (`STAGE_TRACKER_SIMPLE_WHY_MAX`) | the pill's tooltip, and the answer's visible text: the server's `why` or the hive's answer sentence, whitespace-collapsed, leading attribution stripped, clipped at 90 characters (the full answer sits in its tooltip) | ≤ 90 characters | same (*a pill that asks comes with something to press…* asserts the stripped `why` in the tooltip `title`; *the row reads differently after Let hive decide* asserts the clipped answer) |
| `stageTrackerSimpleAge` | the age at the row's end and its tooltip: *3d* + *issue opened 2026-12-20* / *PR first commit …* / *PR opened …* | 1 + ≤ 4 | same (*age: the issue, the first commit, or when the PR was opened*) |
| `stageTrackerSimpleRows` train header | one line above each run of merge-train members: *Merge queue · one at a time · 12 PRs · front #26031* with trains off, *Merge train · …* with them on (hivecommons/hive#28786), or, while the hive re-checks the first one, *Merge queue · one at a time · 2 PRs · #26031 re-checked before it merges · next #26040* | ≤ 8 | same (*a merge train is one header line over members with no pill*) |
| Go `buildFlowWorkerHealth` / `flowNoWorkerSentence` (`flow_worker_health.go`), served by `GET /api/flow-worker-health` for the Flow panel's Details | the one health line for workers and CI runners: *Workers: 6 reviewers, 3 producers. CI queue: 12 waiting, oldest 14 min.*, with a live worker fleet report *Workers: 6 of 8 reviewers, 2 evicted for disk, 3 producers.*, and the one sentence naming a stage whose work waits with no worker, never a second one: *Review is the limit: 21 changes wait and no reviewer is running.* A hive with no report, or a forge that reports no CI queue, leaves that half out rather than showing a 0. New (hivecommons/hive#28746) | 1 line, or the one limit sentence | `TestFlowWorkerHealthLineFromKnownFacts`, `TestFlowWorkerHealthLineWithFleetReport`, `TestFlowWorkerHealthNoWorkersWithWorkWaiting` (`flow_worker_health_test.go`) |
| `prtOverlapHtml` (`throughput.js`) | the measured line in Throughput: *Measured: overlapping and solo pull requests*, then per repository *overlapping: 361 PRs · 2.4 heads per PR · 7 sibling rebases · 41 min from first head to merge — solo: …*. It replaced the *PR overlap report* above the monitor, removed because the merge train header already says which pull requests travel together (hivecommons/hive#27841) | 6 + 1 line per repository | `stage_tracker_head_overlap_chip.test.js` (*Throughput measures overlapping against solo pull requests, without a train or a front*) |
| `static/flow-panel.js` (`view`, `notMoving`, `markup`, `targetsOf`, `send`, `note`, `netWords`, `gapSvg`, `bandsSvg`, `bandWords`, `legendHtml`, `bandsTable`) and `SayFlow`, `AdviseFlow` (Go, `pkg/autobalance`) | the *Flow* card in Throughput: four numbers with one small line each (*Producing 12 per hour*, *Open 201 items*, *Working 62 in work*, *Merging 24 per hour*; Working is the Throughput menu chip's middle number), one sentence (*On target. Nothing needs you.*) and the switch *Off / Advise*. Under *Open*: *▲ up 12 in the last hour*, or *Not enough history yet* in place of its line, and the chart of what came in against what left. The sentence's hover and the first line of *Details* say *How we know: 138 rows the hive can move now, from the activity monitor. The limit is 90. An hour ago it was 120. … Read Dec 30, 21:05.* Under *Details*: what the numbers are made of, *Forge requests: 1320 of 5000 left. They go on at …*, *Not moving: 9 ready but not merging, oldest 2 h. 4 conflicts. 2 failed checks. 1 AI credit line.* (each number opens the monitor on its rows), *Where the open work stands, by hour* with its bands, its in-band stage labels and colour-chip legend, the spot box under them and *Show as a table*, *What limits the flow: …*, *How often they would run: quality from 3h to 4h.*, the four target boxes. While it loads: *Reading the numbers…*, and from `throughput.js` *Reading what the hive produces, works on and merges…* and the failure line *The Flow panel could not be loaded. Reload the page to try again.* It says *change* for a pull request or a merge request, so it reads the same on every forge. The sentence's other shapes, the queue history's and the form's texts are listed under [The Flow panel's words](#the-flow-panels-words). New ([#28692](https://github.com/hivecommons/hive/issues/28692), [#28745](https://github.com/hivecommons/hive/issues/28745), [#28747](https://github.com/hivecommons/hive/issues/28747), [#28887](https://github.com/hivecommons/hive/issues/28887)) | 2 sentences; notes and refusals ≤ 12 | `flow_panel.test.js`, `pkg/autobalance/flow_say_test.go`, `flow_not_moving_test.go`, `flow_queue_test.go` |
| `static/work-flow.js` (`headline`, `cohort`, `compared`, `coverage`, `detailHtml`, `itemsHtml`) and `workFlowOutcomes`, `workFlowNotes` (Go) | the *Where the work went* card in Throughput: the headline *31 of 64 issues opened in the last 7 days in hive and crux have merged, 48%.* or *The biggest stop is Review: …*, the caption with the cohort and its *As of*, the comparison line, a band's one-sentence meaning with its median time, the issues behind it (*Held in review, open for 43 h*), and what the records do not cover; with a contributor or RFC filter the headline adds *that Guide or alice had a part in* or *under RFC hive#24438*, and the pickers (`peopleHtml`, `rfcsHtml`) carry one line each on what counts. New (hivecommons/hive#28087, hivecommons/hive#28299) | headline ≤ 20 + caption 20 + the band's sentence | `work_flow.test.js`, `TestWorkFlowReconciles`, `TestWorkFlowSaysWhatItDoesNotCover` |
| `stageTrackerPRGroupRowHtml` (`tracker-pr-group.js`) | the line over the issues one pull request fixes: *Pull request #26674 · fixes 10 issues*, and *· showing 3* when a filter hides some; the list's accessible name *10 issues fixed by pull request #26674*, or *3 of 10 issues fixed by pull request #26674* under a filter; the star's *An issue in this group is starred* | ≤ 9 + the title | `stage_tracker_simple_view.test.js` (*issues fixed by one pull request are one heading with one strip, and a line each*) |
| `static/flow-charts.js` (`cardHtml`, `detailHtml`, `coverageText`) and the band names in `flow_chart_models.go` | the *Which model did the work, and what became of it* card in Throughput: the headline *210 of 268 pull requests have merged, 78%. 152 of them needed no rework.*, a caption that says what is counted, how much is known (*204 of 268 pull requests have a known model, 76%.*) and the source, and what a followed band spreads into. New (hivecommons/hive#28355) | headline ≤ 16 + the caption | `flow_charts.test.js`, `TestBuildModelFlow` |
| the band names in `flow_chart_stages.go`, drawn by `static/flow-charts.js` | the *Where the time goes* and *What came back* cards in Throughput: the headline *Most time went to "Being fixed": 158 of 1019 hours, 16%. 40 stays, half of them shorter than 2 h.* or *85 of 236 pull requests came back at least once, 36%. Most often from …*, and the note on from when every stage change is kept. New (hivecommons/hive#28367) | headline ≤ 28 + the caption | `flow_charts.test.js`, `TestBuildStageTimeFlow`, `TestBuildReturnsFlow` |
| the band names in `flow_chart_exits.go`, drawn by `static/flow-charts.js` | the *How work ended without a merge* card in Throughput: the headline *100 of 412 issues and pull requests that closed ended without a merge, 24%. Most often: duplicate, 31. A worker had given up on 16 of them.* New (hivecommons/hive#28374) | headline ≤ 28 + the caption | `flow_charts.test.js`, `TestBuildExitsFlow` |
| the band names in `flow_chart_people.go`, drawn by `static/flow-charts.js` | the *When a person had to step in* card in Throughput: the headline *People stepped in 169 times, on 143 issues and pull requests. Most often they merged it: 59.* New (hivecommons/hive#28378) | headline ≤ 18 + the caption | `flow_charts.test.js`, `TestBuildPeopleFlow` |
| `flow_chart_ci.go`, drawn by `static/flow-charts.js` | the *Where the CI minutes go* card in Throughput, with Buzzsaw enabled: the headline *7421 CI minutes in 24 hours, of which 1291 went to jobs that were cancelled, 17%.*, and *The filters above do not change this chart.* on every chart of another tool, whose own words follow `flow-chart-format.md`. New (hivecommons/hive#28383) | headline ≤ 16 + the caption | `flow_charts.test.js`, `TestReadBuzzsawMinutes` |
| `stageTrackerSimpleToastLine` + `STAGE_TRACKER_SIMPLE_OUTCOMES` / `STAGE_TRACKER_SIMPLE_SENTENCE_RE` | the toast after a button runs: one line *crux#299: approved*, the long text behind a *details* expander, never a status code; an early-stage answer is its own one-line toast, the answer sentence itself (*crux#299: Claim released: …*) | ≤ 8, or the answer's one sentence | same (*toasts are one line and never a status code*) |
| `hamView` / `stageTrackerSimpleSyncToolbar` / `stageTrackerSimpleSettingsHtml` | the toolbar's **Simple** / **Detailed** buttons, the sort words *Oldest first* (default) and *Most progressed first*, and ⚙ → Rows *Default view* (Simple / Detailed) | 1 each + 2 | the view choice by the same test (*Simple is the default; the browser choice wins over the hub default*); the settings markup itself has no test |
| `stageTrackerSimpleDetailHtml` | the expander's own words: the `why` and *In this stage for 4m* above the unchanged Detailed row | ≤ why + 5 | same (*everything else is behind the expander*) |

### The lit chevron's words

The texts of `stageTrackerSimpleLabel` / `stageTrackerSimpleFactLine` and `stageTrackerWorkFaceHtml` / `stageTrackerWorkSayHtml`, one per line, so two pull requests that change different texts do not conflict.

The stage and at most one qualifier:

- *Open*
- *Open · hold*
- *Open · blocked*
- *Actionable*
- *Actionable · hold*
- *Claimed · 7m*
- *Claimed · starting*
- *Claimed · working · updated 4m ago*
- *Claimed · quiet for 25m*
- *PR in progress*
- *PR in progress · 90/95* (a draft's checks)
- *PR waiting*
- *PR waiting · worker takes it at 16:27*
- *PR · hold*
- *CI · 13/30*
- *CI · checking* (`<Stage> · checking` in any column)
- *CI · re-running a check*
- *Review* (nothing is counted yet)
- *Review · 2/5*
- *Review · passed*
- a security icon after any of them, also a bare *Review* while nothing is counted yet, *Security sign-off needed*, when a security sign-off is what the row waits for
- *Review · changes requested*
- *Review · fix pushed*
- *PR in progress · fix owed*
- *PR in progress · stuck: needs you*
- *Review · filed for help*
- *Review · blocked*
- *Merge queue*
- *Merge queue · 2nd*
- *Merge queue · testing in batch*
- *Merge queue · waiting its turn*

The fact it no longer shows is a hover line:

- *A check is red.*
- *The branch has conflicts.*
- *A fix is owed.*
- *Draft.*
- *The decision is deferred.*
- *Waiting for a merge train slot.*
- *2nd in the merge queue, behind #6.* (hivecommons/hive#28786)
- else the fact as a sentence

The *checking* hover adds:

- *A fact this row relies on is past its limit; the hive is reading it again. Nothing the row shows may be current.*
- *The hive is reading this row's facts again*

The worker's face on the chevron.
A screen reader hears *Working: …* / *Moving: …* / *Waiting: …*.

### The Flow panel's words

The Flow panel's texts that its inventory row cannot hold, one per line, so two pull requests that change different texts do not conflict. It began with the queue history (hivecommons/hive#28887).

The one sentence, from which the panel shows one:

- *On target. Nothing needs you.*
- *Review is the limit: 21 changes are in review.*
- *Merging is the limit: 14 changes are approved but not merging.*
- *The one rule is off, so what is in work is not counted.*
- *The hive has used up its requests to the forge. It goes on at 15:42Z.*

Under *Open*, beside *▲ up 12 in the last hour*:

- *▼ down 8 in the last hour*
- *▬ the same as an hour ago*
- *Coming in and leaving per hour, last 24 hours. Latest recorded hour: 26 came in, 19 left.* (the chart's accessible name)
- *Solid line: came in. Dashed line: left. Filled between them: growing or shrinking.* (the chart's hover)

Under *Details*, around *Where the open work stands, by hour*:

- *Open rows at each stage, by hour. Arrow keys: left and right change the hour, up and down the stage.* (the bands' accessible name)
- *Point at a band to see its stage and count. A band that gets thicker is where work piles up.* (the spot box's default sentence)
- *CI 49* (a stage's name and count written inside its band, when the band is tall enough)
- the stage names beside their colour chips (the legend under the bands)
- *19:30: CI 49, of 144 rows.*
- *19:30: not recorded.*
- *Not enough history yet. The hive records it from now on, every 15 minutes.* (while there is nothing to draw)
- *Hour* (the table's header)
- *not recorded* (the table's cell)

The four target boxes' form note, with its two refusals:

- *Saving…*
- *Saved. The numbers follow with the next refresh.*
- *Not saved: …*
- *An empty box uses the default it shows.*
- *Only the owner can change this.*
- *Use whole numbers from 0 to 10000. Empty means the default.*
- *The higher number of merges per hour is below the lower one.*
