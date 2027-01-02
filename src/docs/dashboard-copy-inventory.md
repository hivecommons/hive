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
twice.**
Each component section names the tests that hold its copy in place.
Keep component headings and standalone label lists in alphabetical order.
Put each new label on a separate source line.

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

### `applyStageTrackerCloseCapabilityWait`

- **Reaches** — Activity Monitor wait caption, actor why
- **Caption** — "Awaiting a close-capable worker"
- **Actor explanation** — "Close-only work is waiting for a worker with verified permission to close issues in this repository."
  Several workers checked: "%d workers were checked; none has permission to close issues in this repository".
- **Held by** — `TestCloseCapabilityWaitAndStageTrackerState`

### `decisionDCOBlocker` / `decisionDCOConsequence`

- **Reaches** — Details / menu hint
- **Before** — 39 / 17
- **After** — 29 / 8
- **Held by** — As for `decisionReauthorOption` consequence / disabled reason

### `decisionForHumanMerge` (question + blocker + 7 consequences)

- **Reaches** — chip popover, ⋯ menu hints
- **Before** — 293
- **After** — 169 (of which Details 27, consequences ≤ 12 each)
- **Held by** — `TestStageTrackerDecisionForHumanMerge`

### `decisionMergeNowOption` consequence

- **Reaches** — popover title, menu hint
- **Before** — 11
- **After** — 8
- **Held by** — As for `decisionForHumanMerge`

### `decisionReauthorOption` consequence / disabled reason

- **Reaches** — menu hint
- **Before** — 31 / 29
- **After** — 12 / 14
- **Held by** — `TestStageTrackerDecisionForHumanMerge/unsigned…`

### `delegatedHumanMergeOutcome` rationale

- **Reaches** — "Let hive decide" outcome
- **Before** — 43
- **After** — 11 + fix line
- **Held by** — `TestDelegatedDecisionReadyForHumanMergeAnswersWithMergeOptions`

### `HumanMergeReasonText` admitted prefix

- **Reaches** — same
- **Before** — 41
- **After** — 9
- **Held by** — `TestStageTrackerDecisionForHumanMerge/admitted…`

### `HumanMergeReasonText` composition (090 untrusted author)

- **Reaches** — chevron tip, row tooltip, feed
- **Before** — 43 + 24 ("Until then a maintainer merges — Approve & merge…")
- **After** — 11
- **Held by** — `TestStageTrackerHumanMergeSaysItOnce`

### Other `decisionFor*` delegate / retry / close / resolve consequences (10 strings)

- **Reaches** — ⋯ menu hints
- **Before** — 112
- **After** — 66
- **Held by** — word budget in `TestStageTrackerDecisionForHumanMerge`

### `stageTrackerApplyLiveHolderIdentity` `stage_actor.why` (new, `stage_tracker_live_holder.go`; a held 070/072 row's actor names the live holder, not the PR author, [#25986](https://github.com/hivecommons/hive/issues/25986))

- **Reaches** — chevron actor hover, issue rows riding the PR
- **Before** — 3 ("@author must act", the author's wait on a row somebody else works)
- **After** — 6 ("@alice's scanner clanker is remediating it")
- **Held by** — `TestStageTrackerLiveHolderIsTheChevronIdentityNotTheAuthor`, `TestStageTrackerApplyLiveHolderIdentity`

### `stageTrackerCaption` 090

- **Reaches** — row caption, feed
- **Before** — 19
- **After** — 7
- **Held by** — `TestStageTrackerCaption…` cases in `stage_tracker_test.go`

### `stageTrackerHumanMergeReasonWords[breaking-change]` (new: chip `human merge`, caption *Ready for human merge (breaking change — owner merges)*)

- **Reaches** — chip, caption, chevron tip, `new.gates[]`
- **Before** — —
- **After** — 14
- **Held by** — `TestStageTrackerHumanMergeRequiredRow`

### `stageTrackerHumanMergeReasonWords` tips (9 codes, summed)

- **Reaches** — chip hover, 090 chevron tip
- **Before** — 227
- **After** — 101
- **Held by** — `TestStageTrackerHumanMergeReason`

### `StageTrackerLiveHolder.Name` / `stageTrackerLiveHolderDetail` (new, `stage_tracker_live_holder.go`; the live-holder hover on a held 070/072 row)

- **Reaches** — chevron tooltip, code-activity detail
- **Before** — —
- **After** — ≈ 15 ("Live holder: @alice's scanner clanker, role scanner, instance …, holding since … (evidence: role-work-claim).")
- **Held by** — `TestStageTrackerLiveHolderReadsRemediatingNotAuthorOwned` (no author-owned or waiting wording on a held row)

### `stageTrackerStageActor` 090 `Why` ("Next move: human — …")

- **Reaches** — chevron tip, row tooltip
- **Before** — 43 (echoed `HumanMergeReasonText`)
- **After** — 4
- **Held by** — `TestStageTrackerHumanMergeSaysItOnce` (no echo)

### `stageTrackerUntrustedAuthorFix` (new; the how-to-trust line, Details only)

- **Reaches** — Details
- **Before** — —
- **After** — 81
- **Held by** — As for `stageTrackerUntrustedAuthorWhy`

### `stageTrackerUntrustedAuthorWhy` (all 10 trust reasons, summed)

- **Reaches** — question, reason text, delegated outcome
- **Before** — 314
- **After** — 68
- **Held by** — `TestStageTrackerHumanMergeSaysItOnce` (no config keys, no jargon)

## SPA builders (`static-src/js`)

### Confirm: Approve and let hive merge (lead)

- **Reaches** — dialog
- **Before** — 62
- **After** — 49
- **Held by** — As for `stageTrackerDCOCaveat`

### Confirm: Merge PR…

- **Reaches** — dialog
- **Before** — 76
- **After** — 53
- **Held by** — As for `stageTrackerDCOCaveat`

### ⋯ menu hints (`stageTrackerLeadActions` → `ham-menu-hint`)

- **Reaches** — ⋯ menu
- **Before** — server consequences (11–31 each)
- **After** — server consequences (≤ 12 each)
- **Held by** — Go budget test

### Settings → Features → Auto-merge → "Merge only on current base" help (`renderGovFeatures`, `config-features.js`) and the Repos-tab override row / repo-card `current-base` chip ([#15335](https://github.com/hivecommons/hive/issues/15335))

- **Reaches** — settingHelpMark popover, checkbox label, chip hover
- **Before** — — (new)
- **After** — 56 (help), 5 (row label), 1 (chip)
- **Held by** — `TestCurrentBaseSettingsMarkupNodeGuard`

### `stageTrackerActorFaceLabel` (new, `tracker-row.js`; the chevron face's hover / accessible name) and the live-holder words of `STAGE_TRACKER_CLAIMANT_SOURCE`

- **Reaches** — chevron actor face `title`, chevron hover *Held by:* line
- **Before** — 3 ("Next move: clanker" on a face that showed the PR author)
- **After** — 4 ("Remediating: @alice's scanner clanker"); evidence in words ("role-work claim", "worker presence", "live roster")
- **Held by** — `stage_tracker_live_holder_face.test.js` via `TestStageTrackerLiveHolderFaceJS`

### `stageTrackerDCOCaveat`

- **Reaches** — confirm dialogs
- **Before** — 55
- **After** — 46
- **Held by** — `TestStageTrackerReauthor…` in `stage_tracker_row_actions_test.go`

### `stageTrackerDecisionPopHtml` (`tracker-actions.js`)

- **Reaches** — chip popover / chevron popover
- **Before** — question + blocker + N buttons + legend + meta + stage echo (≈ 384 on #15315)
- **After** — question + 1 button + "More ⋯" + meta (≤ 40), Details collapsed
- **Held by** — `TestStageTrackerDecisionPopoverContent` (≤ 40 visible words, no duplicate sentence, banned-jargon list, no `a.b.c` keys)

### `stageTrackerFlowHtml` / `stageTrackerFlowTip` (new, `tracker-flow.js`; [#28085](https://github.com/hivecommons/hive/issues/28085), [#28331](https://github.com/hivecommons/hive/issues/28331))

- **Reaches** — monitor title bar: *Produced N*,
  *Moving N*,
  *Merged N*,
  *Net ±N/h* with ▲ ▼ ▬, and their hovers; the Throughput menu badge
  *24/30/43 -* (`stageTrackerFlowBadge`) and its hover
- **Before** — —
- **After** — 8 on the bar; 1 badge; ≤ 45 per hover (what is counted, the window, the last values, and why when it needs attention)
- **Held by** — `stage_tracker_flow.test.js`

### `stageTrackerHealthHtml` (`tracker-health.js`), Go `askpolicy.Summarise`; `oneSectionHealthHtml` (Overview)

- **Reaches** — the line under the monitor's title bar, its hovers, and the same counts on Overview
- **Before** — *Moving 53 · Waiting for you 10 (security 2, choice 2, only you can do 1, still parked 5) · Waiting on something else 19 · Stuck 1 · Checking 2*
- **After** — *Moving 55 · Your turn 5 · Waiting on something else 24 · Stuck 1*, and its hovers:
  *Decisions that wait for you: security 2, choice 2, still parked on GitHub 1.*,
  *Includes: a step only you can take 1, parked on GitHub with no question for you 4.*,
  *Includes 2 the hive is checking again.* ([#28903](https://github.com/hivecommons/hive/issues/28903)) (11 on the line; ≤ 30 per hover)
- **Held by** — `stage_tracker_header_strip.test.js`

### `stageTrackerHolderPresenceHtml` (`tracker-words.js`) after the holder token; `stageTrackerOfflineAuthorCaption` + `stageTrackerWaitingOn` at stage None (Go)

- **Reaches** — lit chevron holder suffix, chevron hover, row caption
- **Before** — *PR in progress · @odttlnt's clanker 🤖* (no live state; a fork PR the gate kept label-less read as unclassified even when the engine held it at 085)
- **After** — *PR in progress · @odttlnt's clanker 🤖 · ■ offline 3h* (muted;
  *· ○ not registered* for a login with no profile here;
  nothing when online);
  caption "@odttlnt's clanker is offline 3h;
  a green PR is reviewed and merged without its author — hive adopts it only once it is returned (red CI, conflicts or review asks) and nothing is pushed for 15m";
  a suppressed-label 085 record keeps
  *Needs human decision*
- **Held by** — `TestStageTrackerHolderPresenceJS`, `TestStageTrackerUnclassifiedClankerPROfflineCaption`, `TestStageTrackerSuppressedDecisionRecordKeepsStage`

### `stageTrackerHumanGateHtml` + `stageTrackerHumanGateStatusText` / `stageTrackerHumanGateTip` / `stageTrackerHumanGateVerbs` (`tracker-human-gate.js`, [#17470](https://github.com/hivecommons/hive/issues/17470))

- **Reaches** — the one human-gate pill in the chip slot: status segment, its hover, the verb buttons, the `…` menu
- **Before** — three or four controls for one gate — *Needs human · review* chevron word (3) + `sentinel` chip (1) + `Approve ▸` (1) + `Let hive decide ▸` (3) — and no verb at all for a sentinel alert or a held 090
  (*Held · sentinel · confirm intent*, 4)
- **After** — one pill: always the one word *Needs human* (2; reasons ride `data-ham-gate-reasons`, hover and popover; a sentinel alert is the row's own
  *Sentinel* badge) + fixed verbs per reason (1–2 words each, ≤ 3 visible, the rest behind `…`);
  hover = one line per reason (`review: <question>`, `sentinel: <rule>`) plus a `finishing: …` line when the server's finisher is a person;
  *settling…* (1) after a verb runs
- **Held by** — `TestStageTrackerHumanGateRows`, `TestStageTrackerHumanGateWiring`, `TestStageTrackerSentinelLaneText`

### `stageTrackerLeadActionHtml` (`tracker-actions.js`)

- **Reaches** — the row header's inline lead button (chip slot)
- **Before** — — (the lead sat in the ⋯ menu only)
- **After** — the menu entry's label (1–4), its hint as the hover
- **Held by** — `TestStageTrackerLeadActionInline`, `TestStageTrackerMaintainerRowsHaveLeadAction`

### `stageTrackerLinkedPRProgress` (Go) + `stageTrackerEventText` / `stageTrackerNestedOpenPRs` (`tracker-motion.js`, `tracker-row-layout.js`) on an adoption pair ([#15495](https://github.com/hivecommons/hive/issues/15495))

- **Reaches** — issue row caption, feed line, inline lead button
- **Before** — *fell back to Covered by pr — Covered by PR #15537 — Review swarm requested; … ; PR #15508 — Hive adopted this PR … — changes requested* (48) and a
  *Let hive decide — all 2 PRs* lead on a row with nothing to decide
- **After** — *Covered by #15537 (adopted from @mendezr's #15508) — in CI / review* (11); the feed says
  *moved to* when an issue stops mirroring its PR; the pair counts as one open PR so no lead button
- **Held by** — `TestStageTrackerLinkedPRProgressCollapsesAdoptionPair`, `TestStageTrackerAdoptionPairIsOneOpenPR`, `TestStageTrackerEventTextUnmirroredCoveredByPR`

### `stageTrackerMenuCopyFirst` / `stageTrackerCopyByHand` (`tracker-row-copy.js`, [#28014](https://github.com/hivecommons/hive/issues/28014))

- **Reaches** — first entry of every row menu; the dialog shown when the browser does not allow copying
- **Before** — — (filtered out of the server's list)
- **After** — 2: *Copy link*, greyed with
  *No GitHub link* when there is none; toast
  *Link copied*; dialog
  *Link*, 14:
  *The browser did not allow copying. Select the text and copy it from here.*
- **Held by** — `stage_tracker_row_copy.test.js`

### `stageTrackerMenuReportLast` / `stageTrackerRowReportFacts` (`tracker-row-report.js`, [#28749](https://github.com/hivecommons/hive/issues/28749))

- **Reaches** — last entry of every row menu; the Report an Issue form it opens, prefilled with the row's facts
- **Before** — — (no report entry; the form opened empty)
- **After** — 3: *Report this row…*; the prefill one line per fact — item, stage, the sentence shown, state and reason, the actions offered, head, running build — each still a line reading
  *none* when the row had none, and a private repository's own words (title, sentence, reason token, failing check names, CI caption) left out
- **Held by** — `stage_tracker_row_report.test.js`

### `stageTrackerMergedText` (`tracker-merged.js`)

- **Reaches** — the merge rates on the *Merged* strip and their hovers
- **Before** — *23.0/hr*
- **After** — *23.0/hr now* and
  *26.4/hr 24h avg*
  (*0.8/hr 4h avg* on a hive with 4 hours of merges), and their hovers:
  *Merges per hour · trailing 60 min*,
  *Average merges per hour · past 24 hours* ([#28903](https://github.com/hivecommons/hive/issues/28903)) (2 and 3; ≤ 25 per hover)
- **Held by** — As for `stageTrackerHealthHtml` — same file

### `stageTrackerOpenTriageNeeded` → `stageTrackerSegments` / `stageTrackerHeadline` Open word (`tracker-row.js`, `tracker-words.js`)

- **Reaches** — Open chevron, chevron hover first word, row tooltip headline
- **Before** — *New · since 28m* on a reporter-trust hold; the ask lived only in the caption ([#15437](https://github.com/hivecommons/hive/issues/15437))
- **After** — *Triage needed · since 28m* (same word as the `needs-triage` chip / 015)
- **Held by** — `TestStageTrackerNewRowRendering`, `TestStageTracker_ReporterTrustHoldReadsTriageNeeded`

### `stageTrackerRowTabHtml` (`tracker-row-render.js`, [#25858](https://github.com/hivecommons/hive/pull/25858))

- **Reaches** — the row's left-edge tab: its `aria-label` and `title` hover
- **Before** — — (new; only the small ★ marked a starred row)
- **After** — 1–7: *Starred*,
  *End-user priority (filed by an end-user customer)*,
  *End-user priority and starred* — the glyph (★ / !) and the label never rest on colour alone
- **Held by** — `TestStageTrackerRowTabClasses`

### `stageTrackerRowToolsHtml` (`tracker-actions.js`), `hamStarToggle` (`tracker-filter.js`), `hamStarTellMoved` and `hamStarShow` (`tracker-star-show.js`) ([#28425](https://github.com/hivecommons/hive/issues/28425), [#28442](https://github.com/hivecommons/hive/issues/28442))

- **Reaches** — the star's hover and accessible name when it was not saved; the toasts about a starred row
- **Before** — — (new)
- **After** — *Star not saved on owner/repo#7: the reason. Press to try again.*;
  *owner/repo#7 moved to the top.*, or
  *owner/repo#7 moved to the top of its group.* with Group on, with
  **Show**;
  *owner/repo#7 is not in the list shown now.*;
  *Could not save the star on owner/repo#7: the reason*;
  *Could not take the star off owner/repo#7: the reason*
- **Held by** — `stage_tracker_stars.test.js`, `stage_tracker_sort_starred.test.js`

### `stageTrackerSayOnce` (new)

- **Reaches** — popover Details
- **Before** — —
- **After** — —
- **Held by** — As for `stageTrackerDecisionPopHtml`

### `stageTrackerSelectionTriage` (`tracker-actions.js`)

- **Reaches** — selection bar lead button / bulk ⋯ menu entry, summary toast
- **Before** — — (no bulk Accept triage; one row at a time)
- **After** — *Accept triage (4 selected)* /
  *Accept triage (2 of 4)* with the hint
  *skips the 2 not waiting on triage*; one toast
  *Accepted 4 issues*
- **Held by** — `TestStageTrackerBulkAcceptTriage`

### `stageTrackerStripItems` 090 chevron tip (`tracker-row-strip.js`)

- **Reaches** — chevron `title` / popover Details
- **Before** — word + reason + stage description + actor (≈ 70)
- **After** — word + reason + actor (≈ 20)
- **Held by** — `TestStageTrackerSentinelLane…` whyTip case

### `stageTrackerStripItems` holder token + `stageTrackerClaimantIconKind` (`tracker-row-strip.js`, `tracker-row.js`) on the PR in progress chevron ([#15541](https://github.com/hivecommons/hive/issues/15541))

- **Reaches** — lit chevron word, chevron hover
- **Before** — *PR in progress* (bare; the holder token only reached PRs from review on)
- **After** — *PR in progress · scanner ⬡*,
  *PR in progress · @odttlnt's clanker 🤖*,
  *PR in progress · @clubanderson 👤* — the same token and hover line as
  *Claimed ·*; the name ellipsizes before the one-line sub-row wraps; a detour word that already names them
  (*Returned to @bob's clanker*) does not repeat them
- **Held by** — `TestStageTrackerClaimantChevronJS`, `TestStageTrackerPRClaimant`, `TestStageTrackerClaimantStage`

### `stageTrackerTooltip` author line

- **Reaches** — row tooltip
- **Before** — `@x (author/clanker, inferred)`
- **After** — `@x (agent, inferred)`; duplicate lines dropped
- **Held by** — `TestStageTrackerRows`

### `stageTrackerTriageNeededCaption` (`stageTrackerCaption` 015, `stageTrackerNewState` hold text)

- **Reaches** — row caption, feed
- **Before** — 110 ("Actionable, but no maintainer has looked at it yet;
  waiting for triage — triage needed: carries needs triage": *triage* ×3 after the chevron word) / 84 ("New · waiting for a maintainer's triage (add `triage/accepted`);
  the hive's next pass in 7m")
- **After** — 31 ("Triage needed — accept or close"; the next-mover and next-pass narration stay on the chevron hover)
- **Held by** — `TestStageTracker_TriageNeededStage`, `TestStageTracker_ReporterTrustHoldReadsTriageNeeded`, `TestStageTrackerNewState`

### Toasts (`STAGE_TRACKER_ACTING_CAPTIONS`, acted labels)

- **Reaches** — toast
- **Before** — 2–4 each
- **After** — unchanged
- **Held by** — —


## Merge train settings (hivecommons/hive#16677)

These controls appear in **Settings → Auto-merge → Merge train**, immediately above Native GitHub merge queue (`renderGovFeatures`, `config-features.js`).
Each label includes its YAML hint and a help popover.

### Conflict-aware merge train

- **YAML key** — `auto_merge.merge_train.enabled`
- **Help text** — Default on. Runs one front per overlap group so PRs changing the same files merge in order. False restores independent per-PR evaluation.

### Rebase attempts per front

- **YAML key** — `auto_merge.merge_train.max_rebase_attempts`
- **Help text** — How many rebase-resolve requests one PR may make behind one front before it parks at stage/085 for a human decision. Default 2; 0 uses that default.

### Stall warning after

- **YAML key** — `governor.merge_train_stall_warn_s`
- **Help text** — Seconds without progress before the Activity Monitor chip reads "Merge queue · stalled". Default 3600 seconds; 0 disables the warning.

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

### Go: `prstage.MergeTrain.Sentence`, `stageTrackerMergeTrainFrontCaption`, `eta_basis`

- **Reaches** — gate reason, caption, hover
- **Before** — *front of the merge train (1st of 3)*,
  *Front of a merge train of N PRs*
- **After** — *1st in the merge queue; merges next (1st of 3)*,
  *1st in a merge queue of N PRs*
- **Held by** — `TestParseMergeTrainRejectsMalformed`

### "merge gate" in decision copy (`delegatedecision` glossary, ladder, dashboard decided/new/vocabulary)

- **Reaches** — glossary, ⋯ hints, PR comments
- **Before** — *the merge gate merges it once every check passes*
- **After** — *the merge queue merges it …*
- **Held by** — `TestStageTrackerDecisionGlossaryMirrorsGo`

### `STAGE_TRACKER_TRAIN_STATE_PHRASE` + `stageTrackerTrainStateChipHtml` (`tracker-words-core.js`)

- **Reaches** — member row stage area
- **Before** — the rail accent and a bare place were the row's only train signal
- **After** — a state chip beside the rail — *merge train · front* /
  *rebase possible* /
  *rebasing* /
  *rebase failed · needs a person* (error colour);
  visible text, no hover of its own;
  rows held out of the train (a duplicate, a claim conflict, an admitted candidate) render none — the gate pill and the overlap badge keep their words
- **Held by** — `TestMergeTrainStatePhraseTableIsComplete`, `stage_tracker_merge_train_state_label.test.js`

### `STAGE_TRACKER_TRAIN_STATE_WORD` (`tracker-words.js`)

- **Reaches** — chevron label, gate pill
- **Before** — `front` → *Next to merge*, `queued-behind` →
  *In merge queue*
- **After** — both *Queued for merge* (was
  *Merge queued*; one word with 080 and a recorded approval, #16653); the place tells them apart
- **Held by** — `TestStageTrackerMergeTrainStateSlugsNeverLeak`

### `stageTrackerAnchor` (`tracker-row-anchor.js`)

- **Reaches** — which column lights
- **Before** — a 1st-in-train head at 050/070 lit **CI / Review**
- **After** — every train state lights **Merge queue**
- **Held by** — `TestStageTrackerMergeTrainStatesLightMergeColumn`

### `stageTrackerHeaderHtml`

- **Reaches** — column header
- **Before** — *Merge gate*
- **After** — *Merge queue* led by the merge-sign icon (same icon as the chip and the 080 chevron)
- **Held by** — `TestStageTrackerHeader…`

### `stageTrackerLeftTrainNote` + `STAGE_TRACKER_LEFT_TRAIN_NOTE` (Go: `stageTrackerLeftTrainNote`, `left_train`)

- **Reaches** — row hover
- **Before** — *merge train · 2 PRs · 1st: #15405* over a row whose chevron read
  *Fixing* (hive's own #15405, a maintainer requested changes)
- **After** — the fixing row rides no train (no header, no ordinal, no rail); its hover ends *Merge train: left the merge train while being fixed; rejoins when green*; a train of one is no train
- **Held by** — `TestStageTrackerTrainTagOnTwoTrains`, `TestStageTrackerMergeTrainUnderRepairLeaves`

### `stageTrackerOrdinal`

- **Reaches** — chevron, hover, popover
- **Before** — —
- **After** — `1st 2nd 3rd 4th … 11th 12th 13th 21st 22nd 23rd`
- **Held by** — As for `stageTrackerLeftTrainNote` + `STAGE_TRACKER_LEFT_TRAIN_NOTE`

### `stageTrackerQueueMemberState` (`tracker-queue.js`)

- **Reaches** — Merge queue popover
- **Before** — *front of the queue*
- **After** — *merges next*
- **Held by** — `TestStageTrackerMergeQueuePopover`

### `stageTrackerTrainHeaderText` + `stageTrackerTrainIconHtml`

- **Reaches** — train header chip
- **Before** — `⛓ merge train · 2 PRs · front #15400`
- **After** — (inline-SVG merge sign, hover *Merge queue*) `merge train · 2 PRs · 1st: #15400`
- **Held by** — `TestStageTrackerMergeTrain`

### `stageTrackerTrainOrdinalOfN` + `stageTrackerTrainTagSuffix` / `stageTrackerTrainTagTip`

- **Reaches** — chevron label, gate pill, provisional suffix, chevron hover
- **Before** — *Merge queued · 1st* twice over on a page with two trains (owner: "how are there 2 'merge queued 1st'?")
- **After** — *Queued for merge · 1st of 2*; past one train on the page
  *· train main.go* (overlap basename, else the head `#N`) ends the word and the hover leads
  *Train of 2 PRs overlapping main.go; merges after #15567.*; one train → no tag
- **Held by** — `TestStageTrackerTrainTagOnTwoTrains`

### `stageTrackerTrainQueueTip`

- **Reaches** — chevron hover
- **Before** — *Behind #15253 … Estimated turn: ~25m.* /
  *Front of the merge queue*
- **After** — *2nd of 6 in the merge queue · behind #15253 · ETA ~25m.* /
  *1st of 6 in the merge queue · merges next · ETA ~4m.*;
  *· merge sweep running* lives here only (one label per chevron, #15416)
- **Held by** — As for `stageTrackerTrainStalledWord` + `STAGE_TRACKER_TRAIN_HEAD_STALL_WORD`

### `stageTrackerTrainStalledWord` + `STAGE_TRACKER_TRAIN_HEAD_STALL_WORD`

- **Reaches** — chevron label (stalled train), Merge queue popover
- **Before** — *Merge queue stalled · head #15425 waiting for a maintainer (untrusted author) 1h21m* — painted `--yellow` on the amber active chevron, so the row read as an
  **empty** chevron (#15529, #15530)
- **After** — rider: *Merge queue · stalled — waiting on #15425 (needs maintainer merge) · 1h21m*; head row:
  *Merge queue · stalled — needs maintainer merge · 1h21m*; the why comes from `head_state` (`needs-human` →
  *needs maintainer merge* /
  *needs a human decision*, `ci` →
  *waiting for CI*, `soaking` →
  *soak overran*, `ready` →
  *waiting for a merge sweep*, `merging` →
  *merge call in flight*, `fixing` →
  *being fixed by its author*, `unknown` →
  *head not in this view*); an unmapped `merge_train.state` falls back to its humanised name + place
  (*Waiting for front · 3rd*), never `''`; `.ham-seg.active .ham-queue-stalled` inherits the chevron's text colour
- **Held by** — `TestStageTrackerMergeTrainStateSlugsNeverLeak` (every state × stalled × head_state × place), `TestStageTrackerMergeTrainPayloadStates`

### `stageTrackerTrainWord`

- **Reaches** — chevron label
- **Before** — *In merge queue · 2 of 6* /
  *front* (leaked)
- **After** — *Queued for merge · 1st* /
  *· 2nd* /
  *· 3rd* … +
  *· ~4m* countdown
- **Held by** — `TestStageTrackerMergeTrainOrdinalWords`

### `stageTrackerUnderRepair` → `stageTrackerAnchor` (Go: `stageTrackerTrainUnderRepair` → `stageTrackerItemColumn`)

- **Reaches** — chevron column
- **Before** — *Fixing · @hivecommons-hive[bot]* lit in the
  **Merge queue** column over the caption
  *fell back to Fixing — … — conflicting* (hive's own #15574: the refused merge's `merge-failed` gate still promoted the column)
- **After** — the column follows the current state: under repair → CI / Review, whatever the stale gate or planner train says; the caption keeps the history
- **Held by** — `TestStageTrackerItemColumnRatchet`, `TestStageTrackerFixingAfterMergeFailedColumn`, `stage_tracker_fixing_column.test.js`

## Base refresh on the board: one term, merge train (hivecommons/hive#26259)

The owner's ruling: one term only — merge train. The scheduler's *preparation*
vocabulary is gone from everything a person reads (`TestOneTermMergeTrain` guards it); the base refresh is a step
the front of a merge train goes through, not a second queue with its own name.
Stored lane reasons (`base-refresh:*`), the payload field
`/api/stage-tracker.base_preparation` and Go identifiers keep their names and are
mapped at the display layer.

### Go `humanizeStageReason` (`stage_tracker_caption.go`)

- **Reaches** — row caption, feed
- **Before** — *waiting for admission to final base preparation* /
  *preparing the current base; …*
- **After** — *waiting for admission to the merge train* /
  *refreshing on the new base; …*
- **Held by** — `TestBasePreparationCaptionNeverAdvertisesReady`

### `stageTrackerMergeTrainLead` + `stageTrackerCombinedRowHtml` (`tracker-preparation.js`)

- **Reaches** — the header chip's lead word, and the combined change request under it
- **Before** — *Merge train · one at a time · 3 PRs · front #7* with trains off; the train pull request only a
  *combined CI run* link in the header
- **After** — *Merge queue · one at a time · 3 PRs · front #7* with trains off — no word the header says contains "train" — and with trains on the combined change request drawn as a row of its own,
  *Combined change request #90 · testing #7 + #8* (hivecommons/hive#28786)
- **Held by** — `stage_tracker_merge_train_mode.test.js`

### `stageTrackerMergeWaitingWords` (`tracker-preparation.js`)

- **Reaches** — the header chip above a base's line
- **Before** — *Merge train · one at a time · 7 PRs · front #45*
- **After** — *Merge queue · 7 PRs waiting to merge · 3 of 6 refreshing · 2 groups share files (2, 2)* with trains off,
  *… · 2 trains (2, 2)* with them on (hivecommons/hive#28786)
- **Held by** — `stage_tracker_merge_train_mode.test.js`

### Go `stageTrackerPreparation` (`stage_tracker_preparation.go`)

- **Reaches** — queue `message`, ticket `detail`
- **Before** — *Preparation unknown: …* /
  *No recorded preparation tickets* /
  *Head changed; current preparation unverified*
- **After** — *Merge train unknown: …* /
  *No recorded merge-train tickets* /
  *Head changed; current ticket not yet confirmed*
- **Held by** — `TestStageTrackerPreparationLifecycle`, `TestStageTrackerPreparationRendering`

### `stageTrackerPreparationCommentHtml`

- **Reaches** — row comment
- **Before** — *… · preparing base*
- **After** — *… · refreshing on the new base*
- **Held by** — As for `stageTrackerSimpleLabel` Merge queue hover line

### `stageTrackerPreparationHeaderHtml` (`tracker-preparation.js`)

- **Reaches** — train header chip
- **Before** — the retired name, *· 3 PRs · front: #45*
- **After** — *Merge queue · one at a time · 3 PRs · front: #45* with trains off,
  *Merge train · …* with them on (hivecommons/hive#28786)
- **Held by** — `stage_tracker_preparation_visual.test.js`

### `stageTrackerPreparationPlace`

- **Reaches** — header/node help, off-page member lines
- **Before** — *Preparing* /
  *Waiting 2nd for preparation* /
  *Waiting for preparation · position not yet confirmed*
- **After** — *merge train · 1st of 3 · refreshing on the new base* /
  *merge train · 3rd of 3* /
  *merge train · position not yet confirmed*, with the row's own place when it has one
  (*merge train · 3rd, position not yet confirmed*)
- **Held by** — As for `stageTrackerSimpleLabel` Merge queue hover line

### `stageTrackerPreparationPopHtml`

- **Reaches** — Merge queue popover
- **Before** — heading *Base preparation · repo → base*, foot
  *… not ready train seats …*
- **After** — heading *Merge train · repo → base*, foot
  *Persisted FIFO tickets of one merge train, not GitHub native queue membership*
- **Held by** — As for `stageTrackerPreparationWord` / `stageTrackerPreparationChipHtml`

### `stageTrackerPreparationWord` / `stageTrackerPreparationChipHtml` (`tracker-queue.js`)

- **Reaches** — fallback badge, Merge queue popover
- **Before** — *Preparing base* /
  *Waiting for preparation behind #7*
- **After** — *Merge train · refreshing on the new base* /
  *Merge train · waiting behind #7*
- **Held by** — `TestStageTrackerPreparationRendering`

### `stageTrackerQueueSync` summary

- **Reaches** — Merge queue chip (off-rail fallback)
- **Before** — *1 owner · 1 waiting · 1 unverified tickets* /
  *prep unknown*
- **After** — *1 front · 1 waiting · 1 tickets not yet confirmed* /
  *merge train unknown*
- **Held by** — As for `stageTrackerPreparationWord` / `stageTrackerPreparationChipHtml`

### `stageTrackerSimpleLabel` / `stageTrackerQuietLabel` seat line (`tracker-row-simple.js`, `tracker-health.js`)

- **Reaches** — the hover of a row that holds a place in line
- **Before** — *2nd in its merge train.*
- **After** — *2nd in the merge queue, behind #6.* — the place stays and names the front it waits behind (hivecommons/hive#28786)
- **Held by** — `stage_tracker_work_mark.test.js`, `stage_tracker_simple_view.test.js`

### `stageTrackerSimpleLabel` Merge queue hover line (`tracker-row-simple.js`)

- **Reaches** — the hover of a *Merge queue · 2nd* chevron, after its slot line
- **Before** — —
- **After** — *2nd, behind #5.* — the place names the front it waits behind, never the word "train" (hivecommons/hive#28786)
- **Held by** — `stage_tracker_work_mark.test.js`

## Merge train stacks on the Merge queue popover (hivecommons/hive#26342)

The stack's running totals lived only in the log; the popover now carries
them, one block per base, beside the trains (`stageTrackerQueuePopHtml`
draws them from `GET /api/stage-tracker`'s `merge_train_stacks`, which
projects the same durable ledgers the lanes write —
`stage_tracker_merge_train_stack.go`).

### `stageTrackerQueueSync` stack count (`tracker-queue.js`)

- **Reaches** — Merge queue chip, chip hover
- **Before** — —
- **After** — *2 · 1 stack* after the train-PR count,
  *0 · 1 stack* with no train (the separator is unconditional — without it the count glued to the train digits as
  *01 stack*); hover adds
  *· 1 base tested as a stack*; the chip stays visible with no train while a base is tested as a stack
- **Held by** — `TestStageTrackerMergeQueueChipNode` (the four-argument wiring; the count string itself has no test)

### `stageTrackerTrainStacksPopHtml` (`tracker-queue.js`)

- **Reaches** — Merge queue popover
- **Before** — — (log lines only)
- **After** — heading *(merge sign) repo → base · merge train stack · stacking off · checks: build, test · paused: why*; one row per ref
  *1. #42 · hive-train/main/9/1 · required checks passed, merges when the ones ahead have merged* /
  *waiting for required check build* /
  *required checks running*; foot
  *6 members merged in 4 CI cycles (1.5 per cycle;
  one at a time: 1) · 10 refs built · 3 wasted · 1 members ejected · 0 heads pushed to stacked pull requests (must stay 0;
  one at a time: at least one refresh head per merged pull request)*
- **Held by** — `TestStageTrackerMergeTrainStacksProjectsLedgerWithSettings`, `TestStageTrackerMergeTrainStacksOptedOutAndPaused`

## Contribute page model label (hivecommons/hive#25990)

The Contribute page's fleet card, run history and both Live Activity views
share one model formatter (`ccModelWithSource` in `contribute_landing.go`,
mirrored by the Go `modelSourceLabel`). For a LiteLLM or router alias with no
recorded upstream it used to print the lookup failure in red on every line.

### Alias `rits/zai-org/glm-5-3`, proxy refused the lookup

- **Before** — *rits/zai-org/glm-5-3 · real model unknown (their LiteLLM proxy refused the lookup)*, the reason in red
- **After** — *glm-5-3 · from alias rits/zai-org/glm-5-3*, the note muted; the cause and the contributor's fix in its tooltip
- **Held by** — `TestCCModelFromAlias_FeedLine`, `TestModelSourceLabel_AliasDerived`

### Alias that is a bare name

- **Before** — *glm-5-3 · real model unknown (…)*
- **After** — *glm-5-3 · from alias*
- **Held by** — As for Alias `rits/zai-org/glm-5-3`, proxy refused the lookup

### Alias the proxy spreads over several models

- **Before** — *alias · real model unknown (this alias spreads requests over several models)*, red
- **After** — unchanged
- **Held by** — As for Alias `rits/zai-org/glm-5-3`, proxy refused the lookup — same, `TestCCModelStatusReasonInRed`

### Alias with no final segment (ends in `/`)

- **Before** — *alias · real model unknown (…)*
- **After** — unchanged
- **Held by** — As for Alias `rits/zai-org/glm-5-3`, proxy refused the lookup

### Recorded or proxy-resolved upstream

- **Before** — *alias → upstream* /
  *upstream via LiteLLM*
- **After** — unchanged
- **Held by** — `TestCCModelWithSource_Behaviour`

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

### soak elapsed and the lane's pass is on it

- **Chevron** — **Mergeable · merging now** (⟳ spins)
- **Hover / caption** — *… Mergeable — merging now.*

### soak elapsed, waiting for the lane's next pass

- **Chevron** — **Soaking · complete**
- **Hover / caption** — *… soaked since 8:42 PM. Soak complete — merges on the next pass (next pass in 3m).* / caption
  *Admitted by the automerge lane; soak complete — merges on the next pass*

### soak running

- **Chevron** — **Soaking · 4m left** (counts down in place)
- **Hover / caption** — *Head abc1234 must sit 30 minutes without new commits before the hive merges it · 4m 10s left · soak ends 8:42 PM* / caption
  *Admitted by the automerge lane; soaking — 4m left*

### Go `mergeTrainHead…` reasons, `eta_basis`, `stageTrackerMergingCaption`, decided *Approved* text

- **Reaches** — gate reason, hover, caption
- **Before** — *merges on hive's next sweep*,
  *next sweep in 40s*,
  *the automerge sweep's merge call*
- **After** — *merges on hive's next pass*,
  *next pass in 40s*,
  *the automerge lane's merge call*
- **Held by** — `TestStageTrackerMergeTrainQueue…`

### `stageTrackerMergeGateInfoFor` (pass on a pre-admission row)

- **Reaches** — 060 detail + hover
- **Before** — *merge sweep running* /
  *hive's merge sweep is running on this PR now.*
- **After** — *checking now* /
  *hive is checking this PR now.*
- **Held by** — As for `stageTrackerNextPassWords`

### `stageTrackerNextPassWords` (new) + `stageTrackerGateCountdownSync`

- **Reaches** — 080 detail, soaking-without-clock detail, hovers
- **Before** — *next sweep in 42s* /
  *sweep due now* /
  *soak window complete*
- **After** — *next pass in 42s* /
  *pass due now* /
  *complete*
- **Held by** — `TestStageTrackerMergeGatePillNode`

### Go `stageTrackerSoakCaption` (new), `humanizeStageReason`

- **Reaches** — 095 caption
- **Before** — *…soak window is running — soaking, 0s left at the last sweep* (the lane's last read, never aged)
- **After** — *…soaking — 7m left* aged from the last read,
  *…soak complete — merges on the next pass* once it runs out
- **Held by** — `TestStageTrackerSnapshot…` (pr102)

Since [#28840](https://github.com/hivecommons/hive/issues/28840), the server preserves the soaking board's ETag by serializing the countdown-free caption:
*Admitted by the automerge lane; soaking*
The board uses the soak's end time to append:
*— Xm left*
The board derives the countdown with `stageTrackerSoakCaptionLive` in `tracker-words-stage.js`.
It updates the countdown on the 15 s cue tick with `stageTrackerSoakCaptionSync`, including when polls return HTTP 304.

### `stageTrackerSoakTick`

- **Reaches** — the same label between polls
- **Before** — detail only
- **After** — detail and, at 095, the word (*Soaking* →
  *Mergeable* when the pass was already on it)
- **Held by** — As for `stageTrackerSoakWords`

### `stageTrackerSoakWords` (`tracker-words.js`)

- **Reaches** — 095 chevron label + hover, 060/080 detail
- **Before** — *Soaking · ready — next sweep in 3m* /
  *ready — merge sweep running* /
  *ready — sweep due now*; 060/080
  *soaked — next sweep in 42s*
- **After** — *Soaking · complete* /
  **Mergeable · merging now**; 060/080
  *soak complete* /
  *soaked — merging now*
- **Held by** — `TestStageTrackerSoakNode`

### `stageTrackerTrainEtaDetail`, `STAGE_TRACKER_TRAIN_HEAD_STALL_WORD.ready`

- **Reaches** — queue chip, stalled train
- **Before** — *any sweep now*,
  *waiting for a merge sweep*
- **After** — *any moment now*,
  *waiting for the next merge pass*
- **Held by** — `TestStageTrackerMergeTrainQueueChip`

Left for a follow-up under the same issue: the ⋯ decision consequences and
`Next` sentences (*Hive's merge sweep merges it on its next pass…* in
`api_repo_item_decision.go`, `row_action_result.go`,
`delegated_decision_human_merge.go`) and `STAGE_TRACKER_MERGE_PATH_WORDS.sweep`
(*automerge sweep* as a merge
**path** name on merged rows).

## All labels dialog ([#27917](https://github.com/hivecommons/hive/issues/27917))

`js/tracker-label-dialog.js`. The title, the filter box placeholder, the count
(*52 labels · 0 selected*), **Clear** and the chip tooltips are unchanged.

### *Labels*

- **Where** — heading over the label chips
- **Held by** — As for *Stages*

### *Other*

- **Where** — name of the last group: labels with no shared prefix
- **Held by** — `labels_dialog.test.js`

### *Stages*

- **Where** — heading over **Your turn** and the stage chips
- **Held by** — `labels_dialog.test.js`

### the shared prefix (*kind*, *size*)

- **Where** — name of a group of two or more labels
- **Held by** — `labels_dialog.test.js`

## Hive notes, show then tuck

### `stageTrackerEventHtml` with auto-collapse on (`tracker-motion.js`)

- **Reaches** — the row's event line, open for 30 s then tucked into a ⬡-i button
- **Words** — the line itself unchanged; the button adds `aria-label` *Hive note* (2)
- **Held by** — `TestStageTrackerNoteTuckNode`

### `stageTrackerNoteTitle`

- **Reaches** — the button's tooltip
- **Words** — the line and its age: *Hive: moved to CI / Review · 2m ago* (≤ line + 3)
- **Held by** — As for `stageTrackerEventHtml` with auto-collapse on

### `stageTrackerNoteTuckSectionHtml` (`tracker-sound.js`)

- **Reaches** — ⚙ → Hive notes
- **Words** — title (2), hint (≈ 70), *Auto-collapse hive notes (default on)* (5)
- **Held by** — `TestStageTrackerNoteTuckWiring`

## Rows arriving and leaving (hivecommons/hive#25864)

### `stageTrackerRowSay` with `STAGE_TRACKER_ROW_SAY_GONE`

- **Reaches** — the same hidden word on a row held before it leaves the list
- **Words** — *removed* (1)
- **Held by** — As for `stageTrackerRowSay` with `STAGE_TRACKER_ROW_SAY_NEW`

### `stageTrackerRowSay` with `STAGE_TRACKER_ROW_SAY_NEW` (`tracker-motion.js`)

- **Reaches** — a visually hidden `.ham-row-say` word on a row that just arrived, removed when its flash ends; screen readers only, nothing visible
- **Words** — *new* (1)
- **Held by** — `TestStageTrackerRowMovementWiring`, `stage_tracker_row_movement.test.js`

## The Simple row view (hivecommons/hive#26567)

The Activity Monitor opens in a **Simple** view (a per-browser choice,
`hive.tracker.view`; hub default in ⚙ → Rows). A row is one lit chevron with
at most one short fact, one pill at most, and an age; the Detailed row sits
behind the details chevron at the end of the strip. The server settles the row
(`stageTrackerResolveRow` → the `simple` payload) and the renderer derives
nothing.

### Go `actionHistoryEntry` / `actionHistoryLabels` (`stage_tracker_action_history.go`), drawn by `stageTrackerRowHistoryHtml` (`tracker-row-history.js`)

- **Reaches** — the list behind the history icon beside a Simple row's age: one line per action a person took from the dashboard, oldest first (*Approved*,
  *Gave direction: …*,
  *Let hive decide: …*,
  *Closed as superseded by #41*,
  *Put on hold*,
  *Released claim*), with
  *N earlier actions not listed* above them past 10
- **Words** — 2 to 5, plus up to 80 characters of typed text
- **Held by** — `stage_tracker_action_history_test.go`, `stage_tracker_row_history.test.js`

### Go `blockedCycleSentence` (`stage_tracker_quiet_wait.go`)

- **Reaches** — the blocked line, in place of `github.BlockedSentence`, when the issue and what it waits for wait for each other: *Waiting for #12, which waits for this issue.
  Neither moves until one is unblocked.*
- **Words** — ≤ 14
- **Held by** — `TestStageTrackerQuietWaits` (*two issues that wait for each other…*)

### Go `buildFlowWorkerHealth` / `flowNoWorkerSentence` (`flow_worker_health.go`), served by `GET /api/flow-worker-health` for the Flow panel's Details

- **Reaches** — the one health line for workers and CI runners: *Workers: 6 reviewers, 3 producers. CI queue: 12 waiting, oldest 14 min.*, with a live worker fleet report
  *Workers: 6 of 8 reviewers, 2 evicted for disk, 3 producers.*, and the one sentence naming a stage whose work waits with no worker, never a second one:
  *Review is the limit: 21 changes wait and no reviewer is running.*
  A hive with no report, or a forge that reports no CI queue, leaves that half out rather than showing a 0.
  New (hivecommons/hive#28746)
- **Words** — 1 line, or the one limit sentence
- **Held by** — `TestFlowWorkerHealthLineFromKnownFacts`, `TestFlowWorkerHealthLineWithFleetReport`, `TestFlowWorkerHealthNoWorkersWithWorkWaiting` (`flow_worker_health_test.go`)

### Go `delegatedecision.CannotDecide` / `MoveForward` / `CloseVerified` (`pkg/delegatedecision/early_stage.go`, the asks in `pkg/dashboard/api_repo_item_decide_next_step.go`)

- **Reaches** — the hive's answer once it cannot decide, as the row's sentence and the one comment posted on the issue: *Waiting for #42 to be done* (the row's own blocked sentence),
  *Claim released: …*,
  *Unblocked: …*
- **Words** — one sentence (≤ 24 in the hive's own words)
- **Held by** — `TestNextStepDecideOutcomes`, `TestNextStepAnswerIsPostedOnce`, `TestNextStepAlreadyUnblocked` (a board lagging behind GitHub does not send the owner to undo a block already gone)

### `flow_chart_ci.go`, drawn by `static/flow-charts.js`

- **Reaches** — the *Where the CI minutes go* card in Throughput, with Buzzsaw enabled: the headline
  *7421 CI minutes in 24 hours, of which 1291 went to jobs that were cancelled, 17%.*, and
  *The filters above do not change this chart.* on every chart of another tool, whose own words follow `flow-chart-format.md`. New (hivecommons/hive#28383)
- **Words** — headline ≤ 16 + the caption
- **Held by** — `flow_charts.test.js`, `TestReadBuzzsawMinutes`

### Go `gateAskReview` / `gateAskQuestion` (`stage_tracker_next_step.go`), on the Simple pill

- **Reaches** — the ask that replaces the hold marker on a finished pull request held only by a gate label of the hive's own: its answer line *Waits for a maintainer's review.
  Anyone with write access may release it to merge.*
  /
  *Waits for an answer to the hive's comment. Anyone with write access may release it.*, its one button
  *Release*, and its `why` appending
  *Label: ready-for-review*
- **Words** — ≤ 15 + the label
- **Held by** — `gate_label_asks_test.go` (`TestAGateLabelAsksInsteadOfHolding`, `TestReadyForReviewDoesNotKeepWorkersOff`)

### Go `github.BlockedSentence` (`pkg/github/issue_blocked_sentence.go`)

- **Reaches** — why an issue is blocked: beside its marker, in its chevron's hover, and as the hive's answer: *Waiting for #194 to be done.* /
  *Waiting for #335, then #336.* /
  *Waiting until 5 Feb 2027.* /
  *Waiting for you: create the self-signed certificate.* /
  *Blocked, and nobody recorded why.*
- **Words** — ≤ 12; the quiet-wait entries replace or extend it on a blocked row
- **Held by** — `TestBlockedSentence`, `TestStageTrackerBlockedWhyOnRows`

### `hamView` / `stageTrackerSimpleSyncToolbar` / `stageTrackerSimpleSettingsHtml`

- **Reaches** — the toolbar's **Simple** /
  **Detailed** buttons, the sort words
  *Oldest first* (default) and
  *Most progressed first*, and ⚙ → Rows
  *Default view* (Simple / Detailed)
- **Words** — 1 each + 2
- **Held by** — the view choice by `stage_tracker_simple_view.test.js` (*Simple is the default; the browser choice wins over the hub default*); the settings markup itself has no test

### `hive-news.js` (`hiveNewsHTML`, `hiveNewsStoryHTML`) and `Build` (Go, `pkg/hivenews`)

- **Reaches** — the *Hive News* section:
  *300 changes finished in 17 projects*,
  a story's headline
  (*app: 3 problems fixed about “settings”*),
  its counts,
  *Why it matters*,
  *Generated from 490 items at …*,
  and the search box over every stored edition
  (*Search every edition…*,
  its result count,
  *No story in any edition matches.*,
  the narrowing lists
  *Project*,
  *All projects*,
  *Theme*,
  *All themes*,
  and their clear buttons
  *Clear project*,
  *Clear theme*,
  *No story matches in this project and theme.*).
  A story written by the hive's model is marked
  *written by an AI model*
  (hivecommons/hive#28898).
  New (hivecommons/hive#28901, search hivecommons/hive#28899, narrowing hivecommons/hive#28978)
- **Words** — one story ≤ 60 + the quoted titles
- **Held by** — `TestHiveNewsPage`, `TestBuildGroupsByTopicAndAcrossProjects`

### `hive-news-feed.js` (`hiveNewsCardHTML`, `HIVE_NEWS_FEED_SAY`) and `Feed` (Go, `pkg/hivenews`)

- **Reaches** — the Feed view of *Hive News*, new with hivecommons/hive#28914:
  the switch
  (*Newspaper*
  or
  *Feed*),
  a card's kind of work, project, state and time over its headline, summary and
  *Why it matters*,
  the bar
  (*3 new*),
  the model-written mark
  (*written by an AI model*,
  hivecommons/hive#28898),
  and the end of the list
  (*That is all the news there is.*).
- **Words** — one card ≤ 60 + the quoted titles
- **Held by** — `TestHiveNewsFeedPage`, `TestFeedPagesJoinWithoutGapOrRepeat`

### `hive-news-rfc.js` (`hiveNewsRFCControls`, `hiveNewsRFCDialog`) and `DraftRFC` (Go, `pkg/hivenews`)

- **Reaches** — a story and the bar under *Hive News*, new with hivecommons/hive#28900:
  *Start an RFC*,
  *Select*,
  *2 stories selected*,
  *Start an RFC from them*,
  *Clear*,
  the draft dialog
  (*Pick a repository*,
  *Publish*,
  *1 story from a private project is left out: …*,
  *Your changes were replaced, because the text may not name a private project there.*,
  *Your RFC is filed: …*,
  *An open issue with this title was there already, so no new one was filed: …*)
  and the headings of the drafted text.
- **Words** — the dialog's explanation ≤ 45
- **Held by** — `TestHiveNewsRFCPage`, `TestDraftRFC`

### Go `nextStepOwnerActions` (`stage_tracker_next_step.go`)

- **Reaches** — the owner's own buttons that stand in for *Let hive decide* once the hive answered:
  *Unblock*,
  *Put on hold*,
  *Release*,
  *Close*,
  *Approve*,
  *Say what is left*
- **Words** — 2 buttons (3 on an issue worked on before) · ≤ 4 each
- **Held by** — `TestStageTrackerSimpleActionWire` (the wire only; the labels ride `TestNextStepDecideOutcomes`)

### Go `permissionBlock.sentence` (`permission_block.go`)

- **Reaches** — the second line and the chevron's hover of a row that stands still on a missing permission: *Blocked: the hive is not allowed to re-run CI on acme/api (its GitHub App has read-only access to Actions there, and the repository has no re-run workflow).
  To unblock it, press Re-run on GitHub, or ...*
- **Words** — ≤ 60
- **Held by** — `TestARowThatNeedsARerunNamesThePermissionAndOffersIt`, `TestOtherPermissionBlocksNameThePermissionToo`

### `prtOverlapHtml` (`throughput.js`)

- **Reaches** — the measured line in Throughput: *Measured: overlapping and solo pull requests*, then per repository
  *overlapping: 361 PRs · 2.4 heads per PR · 7 sibling rebases · 41 min from first head to merge — solo: …*. It replaced the
  *PR overlap report* above the monitor, removed because the merge train header already says which pull requests travel together (hivecommons/hive#27841)
- **Words** — 6 + 1 line per repository
- **Held by** — `stage_tracker_head_overlap_chip.test.js` (*Throughput measures overlapping against solo pull requests, without a train or a front*)

### Go `simpleFactNeedsRerun`, `rerunOnGitHubLabel` (`stage_tracker_rerun_refused.go`)

- **Reaches** — a pull request that needs only a CI re-run the hive may not start: its chevron *CI · needs a re-run*, and its button
  *Re-run on GitHub* beside
  *Let hive decide*
- **Words** — 4; 3
- **Held by** — `stage_tracker_work_mark.test.js`, `TestARefusedRerunIsNotACodeDecision`

### Go `simpleSignOffQuestion` / `simpleOfflineQuestion` (`stage_tracker_consistency.go`)

- **Reaches** — the `why` behind a needs-decision row whose verdict recorded no question of its own
- **Words** — 7 / 10
- **Held by** — — (the resolver's paths run under `TestStageTrackerResolveRowCoversEveryState`; no test asserts the words)

### `STAGE_TRACKER_CLAIM_BACK` (`tracker-decision-mark.js`)

- **Reaches** — the hover of a row still claimed after a release: *Release was recorded but the claim came back.*
- **Words** — 9
- **Held by** — `stage_tracker_decision_mark.test.js` (*a released claim animates until the row leaves Claimed; a claim that came back is said*)

### `stageTrackerActionPayload` (`tracker-actions.js`)

- **Reaches** — the *Release claim* dialog:
  *Release the claim of sam (clanker), held for 3h, on #9 as ann? The issue becomes free for the next pass, and the claim ledger comment and the audit log record your reason. Reason*
- **Words** — ≤ 40
- **Held by** — no test pins the words

### `stageTrackerChevronFaceHtml` (`tracker-work-mark.js`)

- **Reaches** — the face on a Simple row's lit chevron at every stage, from `simple.actor`: whoever is on the row, or whom it waits for. Its badge is a robot for a *ClankeR worker*, a mast for a
  *contributor relay*, a person for a
  *person* or a session under their login, and the hive's mark for a
  *hive agent*. A row that waits for you shows your own face, or, when the page does not know your login, a person's mark reading
  *You (waiting for your decision)*

### `stageTrackerChevronHover` (`tracker-work-mark.js`)

- **Reaches** — every chevron's hover: the chevron's own text uncut, then a line per detail
- **Words** — the chevron's text
- **Held by** — `stage_tracker_work_mark.test.js` (*the hover starts with the full chevron text, with and without a work line*)

### `stageTrackerChevronShort` (`tracker-work-mark.js`)

- **Reaches** — what a chevron too narrow for *Open · blocked* shows: its qualifier alone,
  *Blocked*,
  *Hold*,
  *3/5*,
  *2nd*,
  *3h*;
  *PR in progress* is
  *PR*,
  *PR waiting* is
  *Waiting*,
  *CI · re-running a check* is
  *Re-running*; the Detailed row's longer ones are said shorter:
  *Fixing*,
  *Waiting*,
  *Released*,
  *Deciding*,
  *Held*,
  *Decide*,
  *Choose*,
  *Queued*
- **Words** — ≤ 2
- **Held by** — `stage_tracker_work_mark.test.js` (*a chevron too narrow for its words has a short form that keeps the qualifier*)

### `stageTrackerClaimLine` / `stageTrackerClaimFaceHtml` (`tracker-work-mark.js`)

- **Reaches** — the Claimed chevron: *Claimed · 3h* and the holder's face, the hover's second line
  *Claimed by sam (clanker) 3h ago. No pull request yet.*
- **Words** — ≤ 3; ≤ 12
- **Held by** — `stage_tracker_work_mark.test.js` (*a Claimed chevron shows who holds it, for how long, and whether they are on it*)

### `stageTrackerClaimReleaseAction` (`tracker-actions.js`)

- **Reaches** — ⋯ → *Release claim…* with
  *held by sam*; greyed:
  *Needs the owner role* /
  *Sign in with write access to this repo* /
  *The hive did not record this claim: take sam off the issue on GitHub* /
  *The hive did not record this claim: it ends when sam stops working on the issue*
- **Words** — 2
- **Held by** — As for `stageTrackerClaimLine` / `stageTrackerClaimFaceHtml` — same file (*Release claim is in the menu of a Claimed row, for those the endpoint lets*)

### Go `stageTrackerCoveredByUnstagedPR` (`stage_tracker_coverage.go`)

- **Reaches** — the caption of an issue whose pull requests are all merged: *No open PR covers this issue: the PRs that answered its listed items are merged, and nobody has said what is left*
- **Words** — ≤ 25
- **Held by** — `TestCoveredByUnstagedPRDoesNotClaimCoverage`

### Go `stageTrackerDecisionFact` (`stage_tracker_recorded_decision.go`)

- **Reaches** — the Simple row's one fact on an issue a person just acted on: what came of the newest decision, and the longer reason when the row still waits
- **Words** — *released to agents* (3),
  *decided, still held: <short>* (3 + the withheld short),
  *hive is deciding* (3),
  *decision not applied* (3),
  *owner must decide* (3),
  *owner must choose an option* (5)
- **Held by** — `TestDecidedRowReadsDifferently`

### `stageTrackerDecisionQuietText` (`tracker-decision-mark.js`)

- **Reaches** — the lit chevron's hover once a row action stopped animating on an unchanged row, both views
- **Words** — *Decision recorded 30m ago; the row has not moved yet* /
  *Action recorded 30m ago; the row has not changed yet* /
  *Your decision is needed: …* + the server's sentence
- **Held by** — `stage_tracker_decision_mark.test.js` (*it ends after the limit…*,
  *a choice left to the owner stops it…*)

### Go `stageTrackerNextStepStuck` (`stage_tracker_next_step.go`)

- **Reaches** — the `why` behind an early-stage issue row nobody is moving: *Waits for a maintainer to accept it*,
  *Parked until a person decides*,
  *Still waiting out its owner's grace*,
  *Its pull requests are merged, and nobody has said what is left*
- **Words** — ≤ 13; a blocked row's `why` is the blocked sentence plus its clause (see the quiet-wait entries)
- **Held by** — `TestStageTrackerNextStepStuck`

### Go `stageTrackerOpenChildrenWhy` (`stage_tracker_quiet_wait.go`)

- **Reaches** — the line of a parent or tracker blocked on its own open child issues, beside its marker and in its chevron's hover: *Waiting for its 12 open child issues (0 of 12 done).* /
  *Waiting for its last open child issue (18 of 19 done).*
- **Words** — ≤ 11
- **Held by** — `TestStageTrackerQuietWaits` (*a tracker with every child open…*,
  *a decomposed parent with one child left…*)

### `stageTrackerParkedWord` / `stageTrackerParkedLine` (`tracker-work-mark.js`)

- **Reaches** — the word a held or blocked row's lit chevron ends with, *· hold* /
  *· blocked*, and a held row's hover line:
  *On hold since Dec 20, 2026 by ann.* (with
  *: the reason* when one was given) /
  *On hold: a person parked this; the hive leaves it alone.*
- **Words** — 1; ≤ 12
- **Held by** — `stage_tracker_work_mark.test.js` (*a row on hold or blocked says so in its lit chevron, at any stage, with no work mark*)

### Go `stageTrackerPointAtAskingBlocker` (`stage_tracker_quiet_wait.go`)

- **Reaches** — the clause a quiet wait's line ends with when the item in front of it needs a decision: *#23 needs a decision first.*
- **Words** — ≤ 6
- **Held by** — `TestStageTrackerQuietWaits` (*what it waits for needs a decision…*)

### `stageTrackerPRGroupRowHtml` (`tracker-pr-group.js`)

- **Reaches** — the line over the issues one pull request fixes: *Pull request #26674 · fixes 10 issues*, and
  *· showing 3* when a filter hides some; the list's accessible name
  *10 issues fixed by pull request #26674*, or
  *3 of 10 issues fixed by pull request #26674* under a filter; the star's
  *An issue in this group is starred*
- **Words** — ≤ 9 + the title
- **Held by** — `stage_tracker_simple_view.test.js` (*issues fixed by one pull request are one heading with one strip, and a line each*)

### `stageTrackerPRIssueSlot` (`tracker-filter.js`), drawn by the Simple row head (`tracker-row-simple.js`)

- **Reaches** — what stands in place of the issue number when the issue a pull request closes is already closed: *closes #41, already closed*
- **Words** — 4
- **Held by** — `stage_tracker_work_mark.test.js` (*the issue of a pull request row: the one it closes first…*)

### `stageTrackerProvenanceIconHtml` / `stageTrackerProvenanceCardHtml` (`tracker-provenance.js`), filled by Go `itemProvenanceFor` (`api_repo_item_provenance.go`)

- **Reaches** — the provenance icon at the start of every row (*Where acme/api#7 came from*) and its card:
  *Opened by the hive's scanner agent, using …, 3 d ago (…).* /
  *Opened by ann.*, then
  *Who has been on this* with one line a person:
  *alice reviewed it for security 2 h ago (…). Commit abc1234. 3 actions in all.* /
  *worked on a fix* /
  *claimed it*, then
  *Attempts to fix it (2)* with one line a turn, newest first:
  *cyd with opus: pushed, still red on unit 30 min ago.*;
  *Loading…*,
  *Could not load this. Close it and open it again to retry.*,
  *Nothing is recorded for this item yet.* The
  *Opened by* sentence is also in the
  *Let hive decide* dialog
- **Words** — ≤ 14 a line
- **Held by** — `stage_tracker_provenance.test.js`, `api_repo_item_provenance_test.go`

### Go `stageTrackerResolveRow` → `StageTrackerSimple` (`stage_tracker_consistency.go`; the `simple` payload per row)

- **Reaches** — every Simple-row word below, via the chevron word, fact, marker and `why`
- **Words** — column name (≤ 3) + at most one fact: *conflicts*,
  *red*,
  *waits for merge train slot* (at
  *Merge queue*),
  *passed* (followed by a security icon, `simple.security`, when a security sign-off is what the row waits for; the icon also follows a review's count while the review has not passed),
  *changes requested*,
  *fix owed* (the review or a maintainer asked for changes on this head, [#28794](https://github.com/hivecommons/hive/issues/28794)),
  *fix pushed*,
  *stuck: needs you* (at
  *PR in progress*, only with `decisions.one_rule.mode: off`),
  *re-running a check*,
  *12/14* (1); the Simple chevron shows the fact only where `stageTrackerSimpleLabel` keeps it
- **Held by** — `TestStageTrackerResolveRow`, `TestStageTrackerResolveRowCoversEveryState`, `TestStageTrackerChevronSaysWhoIsNext`

### `stageTrackerRestartHtml` (`tracker-health.js`), Go `simpleWhyUnread` (`stage_tracker_freshness.go`)

- **Reaches** — the one line above the table, in place of the health counts, only when the saved board has no row still current (no usable file, or all of it past its limits): *The hive restarted at 03:36 and is reading the board again.*;
  a row not read since (its `unread`) shows its stage alone, and its hover says
  *As it was before the hive restarted.
  The hive is reading the board again.*
  While a saved row is current the board shows the previous process's rows with no notice, and a row past a limit or not on the saved board reads
  *checking* instead ([#28006](https://github.com/hivecommons/hive/issues/28006))
- **Words** — one line; the row's stage alone
- **Held by** — `stage_tracker_restart_notice.test.js` (*one notice takes the place of the counts while the board is unread*,
  *an unread row shows its stage only; a stale one still says checking*)

### Go `stageTrackerRowBlocked` (`stage_tracker_consistency.go`)

- **Reaches** — a row that lacks a permission: *Waiting for a permission only a maintainer can give.*
- **Words** — 9
- **Held by** — no test pins the words

### Go `stageTrackerSayOpenWait` + `stageTrackerBlockedLine` / `stageTrackerLikelyDoneLine` / `stageTrackerOnOfferLine` (`stage_tracker_open_wait.go`)

- **Reaches** — what an Open issue row nobody is asked about waits for, as the line under its title and the quiet chevron's hover (`stageTrackerQuietLabel`, `outcome.line`), said once — beside the *Blocked* marker on a blocked row, whose marker, fact and chevron word it also sets;
  the chevron gets no word for it beyond
  *blocked*:
  *Waiting until 29 Jun 2027: no owner for the enforcement phases.* (the date on record, read out of the marker or a worker's report) /
  *A worker says this issue is blocked: the test needs a real cluster.* / the blocked sentence's own shapes (see `github.BlockedSentence`) /
  *Merged #5 covers this. The hive is checking whether to close it.* /
  *Waiting: no worker is offered it: its owner has it first* /
  *On offer to workers for 3 h. 2 workers gave it back.*
- **Words** — ≤ 12 a shape, or the reason on record whole (the line is drawn whole, its #N as links)
- **Held by** — `TestAnOpenRowSaysWhatItWaitsFor`;
  `stage_tracker_simple_view.test.js` (*an Open issue nobody is asked about says what it waits for under its title;
  its chevron gets no new word*);
  `stage_tracker_work_mark.test.js`
  (*the quiet chevron says the same words from the same fields, one word at most*)

### `stageTrackerSimpleActiveHtml` (`tracker-row-simple.js`)

- **Reaches** — under the row's age, how long ago anything last happened on it: *2h ago* /
  *active*, with the tooltip
  *Last activity: 2h ago* /
  *Last activity: just now*; nothing where the server does not know
- **Words** — ≤ 2; ≤ 4
- **Held by** — As for `stageTrackerPRIssueSlot` — same file (*under the age stands how long ago anything happened…*)

### `stageTrackerSimpleAge`

- **Reaches** — the age at the row's end and its tooltip: *3d* +
  *issue opened 2026-12-20* /
  *PR first commit …* /
  *PR opened …*
- **Words** — 1 + ≤ 4
- **Held by** — `stage_tracker_simple_view.test.js` (*age: the issue, the first commit, or when the PR was opened*)

### `stageTrackerSimpleClip` (`STAGE_TRACKER_SIMPLE_WHY_MAX`)

- **Reaches** — the pill's tooltip, and the answer's visible text: the server's `why` or the hive's answer sentence, whitespace-collapsed, leading attribution stripped, clipped at 90 characters (the full answer sits in its tooltip)
- **Words** — ≤ 90 characters
- **Held by** — `stage_tracker_simple_view.test.js` (*a pill that asks comes with something to press…* asserts the stripped `why` in the tooltip `title`;
  *the row reads differently after Let hive decide* asserts the clipped answer)

### `stageTrackerSimpleDetailHtml`

- **Reaches** — the expander's own words: the `why` and *In this stage for 4m* above the unchanged Detailed row
- **Words** — ≤ why + 5
- **Held by** — `stage_tracker_simple_view.test.js` (*everything else is behind the expander*)

### `stageTrackerSimpleLabel` / `stageTrackerSimpleFactLine` (`tracker-row-simple.js`), `stageTrackerWorkFaceHtml` / `stageTrackerWorkSayHtml` (`tracker-work-mark.js`)

- **Reaches** — the Simple row's lit chevron: the stage and at most one qualifier, and its hover lines; every text is listed under [The lit chevron's words](#the-lit-chevrons-words)
- **Words** — ≤ 4; ≤ 8 per usual hover line, 23 and 8 for *checking*
- **Held by** — `stage_tracker_work_mark.test.js` (e.g. *PR in progress has exactly three texts, whatever the fact*,
  *a row waiting for its merge train slot reads "Merge queue · 2nd" on the Merge queue chevron*,
  *a worked PR or review shows the worker's face as Claimed shows its holder, and none when nobody is named*)

### `stageTrackerSimpleMarkerHtml` + `STAGE_TRACKER_SIMPLE_MARKERS` / `STAGE_TRACKER_SIMPLE_DECISION_WORD`

- **Reaches** — the row's only pill and its buttons, which come and go together: *On hold*,
  *Blocked* (plain markers, no buttons, on a PR, a later-stage row or an early-stage issue whose wait ends by itself; an early-stage blocked issue wears
  *You: decide* only when its wait is not healthy) /
  *You: decide* +
  *Approve and merge*
  (*Approve* on an issue; drawn only where approving moves the item) +
  *Let hive decide* (left out where the hive cannot decide, `simple.no_delegate`; no
  *Send back* button:
  *Give direction* is in the row menu), and one
  *Why you:* line, a template sentence of at most 90 characters (`stage_tracker_simple_why.go`). The row script still carries a
  *You: release the claim* branch, but the server no longer sends that ask — the hive releases a person's quiet claim itself at `governor.claims.no_evidence_release_s` — so the pill never draws / a grey
  *Waiting for sam* with no buttons, or, once the hive answered, the answer sentence in the button's place
- **Words** — 2 + 3 + 2 + 3, or 2 + the answer + 2 owner buttons, or 3 (*Waiting for sam*)
- **Held by** — As for `stageTrackerWorkLine` / `stageTrackerWorkMarkHtml` — same (*a pill that asks comes with something to press…*,
  *an early-stage row nobody is moving…*,
  *the row reads differently after Let hive decide*); `TestStageTrackerQuietWaits` pins the quiet
  *Blocked* marker and its one line; `TestPersonClaimNeverAsksToBeReleased` pins the ask's absence

### `stageTrackerSimpleRows` train header

- **Reaches** — one line above each run of merge-train members: *Merge queue · one at a time · 12 PRs · front #26031* with trains off,
  *Merge train · …* with them on (hivecommons/hive#28786), or, while the hive re-checks the first one,
  *Merge queue · one at a time · 2 PRs · #26031 re-checked before it merges · next #26040*
- **Words** — ≤ 8
- **Held by** — `stage_tracker_simple_view.test.js` (*a merge train is one header line over members with no pill*)

### `stageTrackerSimpleToastLine` + `STAGE_TRACKER_SIMPLE_OUTCOMES` / `STAGE_TRACKER_SIMPLE_SENTENCE_RE`

- **Reaches** — the toast after a button runs: one line *crux#299: approved*, the long text behind a
  *details* expander, never a status code; an early-stage answer is its own one-line toast, the answer sentence itself
  (*crux#299: Claim released: …*)
- **Words** — ≤ 8, or the answer's one sentence
- **Held by** — `stage_tracker_simple_view.test.js` (*toasts are one line and never a status code*)

### `stageTrackerSimpleWhyHtml` (`STAGE_TRACKER_SIMPLE_WHY_LINE_MAX`)

- **Reaches** — the one line under the title: *Why you: …* on a row that asks you, the server's `why` without its lead-in, clipped at 160 characters, the full text in its tooltip, the whole line in the skin's warning yellow (`--status-warn`, class `ham-simple-why-you`) with its links the same colour and underlined ([#28611](https://github.com/hivecommons/hive/issues/28611));
  the other lines below keep the plain text colour;
  the Open-wait line of the row below, drawn whole, on an Open row that asks nobody;
  and, on any row whose review checked a maintainer's requested changes, a line with the count
  (*2 of 2 requested changes done*), each point and its evidence on hover; and, on a row that asks you and has a record from the adjudicator, that record as one plain line with nothing to press
  (*The adjudicator has looked at this. Only a person can do the next step: …*), which the preview shows too
- **Words** — ≤ 160 characters; the adjudicator's line is as long as its record
- **Held by** — `TestStageTrackerSimpleRowSaysWhatItWants`; `TestAdjudicatorSaysOneLineOrNothing`

### `stageTrackerSimpleWords` + `STAGE_TRACKER_SIMPLE_COLUMNS` / `STAGE_TRACKER_SIMPLE_WORDS` (`tracker-row-simple.js`)

- **Reaches** — the Merge-queue chevron's words only: `stageTrackerSimpleLabel` calls it for that one branch, and every other stage's words, its *· hold* /
  *· 2/5* qualifiers and every hover sentence (a dropped fact, a re-running train member's place) are the `stageTrackerSimpleLabel` row's — the column or the merge-queue word that says more, plus at most one short fact
  (*Merge queue · 2nd*,
  *Soaking · 4m left*,
  a bare *Soaking* when the soak's time left is unknown and the soak is not over,
  *Merging*,
  *Merged*)
- **Words** — ≤ 3
- **Held by** — `stage_tracker_simple_view.test.js` (*a row that needs nothing…*,
  *the merge queue may carry one fact…*)

### Go `stageTrackerUnansweredAsk` (`stage_tracker_rule_ask.go`)

- **Reaches** — the hover of a row the rule would ask about while nobody can answer yet: *Waiting: your decision is being carried out* /
  *Waiting: its pull request asks you on its own row* /
  *Waiting: the hive asks you once this head can be decided* /
  *Waiting: <what is under way>; then the hive asks you*
- **Words** — ≤ 11, or what is under way + 6
- **Held by** — `TestAnAskNobodyCanAnswerYetIsNotAnAsk`

### Go `stageTrackerUnhealthyWaitWhy` (`stage_tracker_quiet_wait.go`)

- **Reaches** — the clause appended to the blocked sentence when a wait that names what it waits for still asks: *That pull request is merged and this issue is still blocked.* /
  *That pull request was closed without merging.* /
  *It has waited 15 days.*
- **Words** — the blocked sentence + ≤ 11
- **Held by** — `TestStageTrackerQuietWaits` (*the pull request it waits for merged…*,
  *a wait past the age limit…*)

### `stageTrackerWorkLine` / `stageTrackerWorkMarkHtml` (`tracker-work-mark.js`), with `work.next` and `work.moving` from Go `stageTrackerSetWorkNext` (`stage_tracker_work_next.go`)

- **Reaches** — the hover of the lit PR in progress and Review chevrons and of their mark, both views
- **Words** — one line: *Working on it now: sam (clanker), for 1h. Last push 27h ago.* /
  *Waiting for a worker: no one is working on this. Last push 27h ago.* /
  *Waiting on sam (clanker): held for 35h with no push.*;
  *Draft.* leads on a draft nobody works on. On a row that is moving,
  *Moving: checks are running on this head.*,
  *Moving: a review is running.* or
  *Moving: pushed 5m ago.* comes first. `work.next` adds a last sentence on PR in progress:
  *The hive takes it over in 3h if nothing is pushed.*,
  *The hive does not take it over.*,
  *The hive takes it over on its next sweep.* (past its time: due, not overdue),
  *The hive looks at it again in 10m.*,
  *A hive worker takes it in 25m.*,
  *It is on offer to workers now.*,
  *It is on offer to workers now and is handed out first.* (past the offer limit: the lane leads with it, and the miss is counted, not restated on the row) On Review:
  *Reviewing it now: sam (clanker), for 5m.* /
  *No reviewer is on this. Waiting for a free reviewer for 40m.* /
  *Reviewers will not take this head: check native-queue-policy is red.* /
  *Review is finished (5/5). Waiting on your decision.*
- **Held by** — `stage_tracker_work_mark.test.js` (*the lit PR in progress chevron names who is on it, or that nobody is*,
  *the lit Review chevron carries one of the same two marks*,
  *Simple: a draft shows its checks, and the hover says what happens next*); `TestWaitingRowSaysWhatHappensNextAndWhetherItMoves27710`

### `static/flow-charts.js` (`cardHtml`, `detailHtml`, `coverageText`) and the band names in `flow_chart_models.go`

- **Reaches** — the *Which model did the work, and what became of it* card in Throughput: the headline
  *210 of 268 pull requests have merged, 78%. 152 of them needed no rework.*, a caption that says what is counted, how much is known
  (*204 of 268 pull requests have a known model, 76%.*) and the source, and what a followed band spreads into. New (hivecommons/hive#28355)
- **Words** — headline ≤ 16 + the caption
- **Held by** — `flow_charts.test.js`, `TestBuildModelFlow`

### `static/flow-panel.js` (`view`, `notMoving`, `markup`, `targetsOf`, `boundsOf`, `boundsView`, `send`, `note`, `netWords`, `gapSvg`, `bandsSvg`, `bandWords`, `legendHtml`, `bandsTable`, `startFix`, `startFixShows`, `baseRedDetails`, `applyView`, `applyAdvice`, `changeView`, `drawChanges`, `undoChange`) and `SayFlow`, `AdviseFlow`, `BoundFlowChanges`, `AdviseFlowReviewers`, `FlowChangeLog` (Go, `pkg/autobalance`) and the apply and undo routes' refusals (`flow_apply.go`, `flow_auto_reviewers.go`)

The Flow card in Throughput shows four numbers, each with a small line.
Working is the Throughput menu chip's middle number.

- *Merging 24 per hour*
- *Open 201 items*
- *Producing 12 per hour*
- *Working 62 in work*

Each number says how it stands against its usual (`usualWords`), or nothing while that is not known:

- *▲ 18% above usual*
- *▼ 12% below usual*
- *▬ about usual*
- *▲ 3 more than usual* (where the usual is under 5)
- *Usual: 22, the average for 20:00 to 23:00 over the last 30 days, 28 days of data, from the hive's record of merges.
  Worked out Dec 30, 21:05.* (its hover, and a line in Details)
- *Not enough history yet to say what is usual for Producing, Open. It is known from Jan 7, 10:00.* (Details)
- *Age of the 62 in work, without 80 outside Working.* (the hovers of Open and Working, and Details)
- *This leaves out items on hold, blocked, stuck or waiting for a person.*
- *The oldest, change 7 of acme/console, is open 6 days.*
- *Median age since opening: 12 hours for 62 items, ▲ 20% above usual.*
- *Usual: 600 min, average of 82 hourly medians for 20:00 to 23:00 over the last 30 days, 28 days of data, from the hive's flow record.*
- *Not enough history yet for this median.*

Under the four numbers a thin track has three steps of dots (`trackSteps`, `dotsFor`, `dotSeconds`) and no words but its hovers:

- *12 issues opened in the last hour. One dot for each 5.*
- *11 items left Ready for a worker in the last hour, from the hive's flow record.*
- *24 changes merged in the last hour.*
- *Not known how many changes merged in the last hour.*
- *Slower dots, longer time: CI takes 40 minutes, the median of 36 stays in the last 24 hours, from the hive's flow record.*
- *They bunch because more came to CI than left it in the last hour, 30 and 12, from the hive's flow record.*
- *Stopped squares are old items, 2 now. Click Working to see where.*
- *The stopped square is an old item. Click Working to see where.* (for one)

A card narrowed by the choices draws its dots from the choice's own rates.
Working opens its stages (`stagesView`, with the sentence from Go `ViewFlowStages`), five or the workflow's own columns.

- *Ready for a worker 4 · time not known yet*
- *CI 32 · about 40 minutes each · usual is 19 minutes · oldest 2 hours ◎ slowest*
- *CI 32 · about 40 minutes each · usual is 19 minutes · oldest 2 hours · 25 minutes waiting for a runner, 9 minutes running* (where Buzzsaw reports the split)
- *Review 5 · about 12 minutes each · usual is 15 minutes · oldest at least 3 hours ■ one is old*

One sentence stands above them:

- *CI takes the longest: about 40 minutes each, 32 items there now, usual is 19 minutes.*
- *CI holds the most: 12 items. How long they take is not known yet.*
- *One item in Review has waited 3 hours, usual is 15 minutes.* (after either)
- *No stage holds enough items to be called slow.*
- *Reading the stages…*
- *The stages could not be read. The next refresh tries again.*

Where the figures are from is in each hover and under *How we know*:

- *Now: 32, the rows the hive can move, from the activity monitor.*
- *Time there: 40 minutes, the median of 36 stays in the last 24 hours, from the hive's flow record.*
- *A job in acme/console waits 12 minutes for a runner, the median of 840 jobs over 7 days, from Buzzsaw.*
- *In acme/console a change spends 34 minutes in checks: 25 minutes waiting for a runner and 9 minutes running, the medians of 212 changes over 7 days, from Buzzsaw. The two need not sum to the whole.*
- *A job's wait: median of 840 jobs in acme/console over 7 days, from Buzzsaw.*
- *The split of checks: 25 minutes waiting for a runner and 9 minutes running, of 34 in checks, medians of 212 changes in acme/console over 7 days, from Buzzsaw. Waiting and running need not sum to the whole.* (the sentence's)
- *It is change 3 of acme/docs, one of 14 items in Review, from the hive's flow record.*
- *Oldest there: change 12 of acme/console, opened 2 days ago.*
- *Oldest since opening: issue 9, open 4 days.*
- *Median time here now: 30 minutes for 30 items, ▼ 50% below usual.*
- *Median age since opening: 1 hour for 31 items, ▬ about usual.*
- *Time on hold, blocked or waiting for a person does not count.*
- *What is usual is known from Jan 7, 10:00.*

The card shows the switch *Off / Advise / Auto*, one sentence and, when the hive offers it,
a button beside the sentence:
*Start a fix* while the base branch is red (its words below),
*Run producers less often / Run producers more often* while the advice moves
producers and the hive stands behind the plan (its words below; in Auto the
button is away and a note of what Auto did stands there instead) or
*Request upgrade* (its words in The Flow card's upgrade words below).

- *An upgrade of the hive is being applied. It restarts when it lands, and the numbers settle within 20 minutes.*
- *Merging is the limit: 14 changes are approved but not merging.*
- *Merging is the limit: 14 changes are ready but not merged yet, about 5 minutes each.* (without the time while it is not known)
- *On target. Nothing needs you.*
- *Review is the limit: 21 changes are in review, about 40 minutes each.* (without the time while it is not known)
- *Checks are the limit: 32 changes wait for them, about 40 minutes each. A job in acme/console waits about 12 minutes for a runner.*
- *Checks are the limit: 32 changes wait for them, about 40 minutes each. In acme/console a change spends about 34 minutes in checks, about 25 minutes of it waiting for a runner.* (where Buzzsaw reports the split)
- *The base branch is failing its checks, so nothing can merge until that is fixed. Probably #123.* (the likely cause is left out where the hive does not know it, hivecommons/hive#28743)
- *The hive has used up its requests to the forge. It goes on at 15:42Z.*
- *The one rule is off, so what is in work is not counted.*

Under *Open*, in place of its line, whether the queue grew, and the chart of what came in against what left:

- *▲ up 12 in the last hour*
- *▼ down 8 in the last hour*
- *▬ the same as an hour ago*
- *Open items: 201 now, 189 an hour ago, from the hive's own readings of the board, one every 15 minutes. Read Dec 30, 21:05.* (its hover, and a line in Details)
- *Coming in and leaving per hour, last 9 hours.
  Latest recorded hour: 26 came in, 19 left.*
  (the chart's accessible name;
  the count runs from the first hour on record to the last, so it says 24 only once a full day is on record)
- *Solid line: came in. Dashed line: left. Filled between them: growing or shrinking.* (the chart's hover)

The sentence's hover and the first line of Details say:

- *How we know: 138 rows the hive can move now, from the activity monitor. The limit is 90. An hour ago it was 120. … Read Dec 30, 21:05.*
- *How we know: A change in the primary repository fails only checks that fail on its base branch too, from the check results the hive read last.
  The likely cause is the change that merged the commit the failing run settled at, from the forge's own record of the commit.
  Read Dec 30, 21:05.*
  (the base-branch sentence's, with a likely cause named;
  the second sentence is left out where the hive does not know it, hivecommons/hive#28743)

The rest of Details explains what the numbers are made of.

- *Forge requests: 1320 of 5000 left. They go on at …*
- *Failing on the base branch: build, lint.*
- *Red since Dec 30, 06:16.*
- *Likely cause: #123.*
- *Fix under way: tracking issue #77 and change #124.* (each line is left out where the hive does not know it, hivecommons/hive#28743)
- the running build against its target, its lines in The Flow card's upgrade words below
- *How often they would run: quality from 3h to 4h.*
- *Not moving: 9 ready but not merging, oldest 2 h. 4 conflicts. 2 failed checks. 1 AI credit line.* (each number opens the activity monitor on its rows)
- *What limits the flow: …*

Details also has *Where the open work stands, by hour*.
The bands stack the activity monitor's rows by stage, with the stage labels written inside them, the colour-chip legend under them, the spot box and *Show as a table*.

- *Open rows at each stage, by hour. Arrow keys: left and right change the hour, up and down the stage.* (the bands' accessible name)
- *Point at a band to see its stage and count. A band that gets thicker is where work piles up.* (the spot box's default sentence)
- *CI 49* (a stage's name and count written inside its band, when the band is tall enough)
- *19:30: CI 49, of 144 rows.*
- *19:30: not recorded.*
- *Not enough history yet. The hive records it from now on, every 15 minutes.* (while there is nothing to draw)
- *Hour* (the table's header)
- *not recorded* (the table's cell)

Details also has four target boxes, form notes and two validation messages.

- *An empty box uses the default it shows.*
- *Not saved: …*
- *Only the owner can change this.*
- *Saved. The numbers follow with the next refresh.*
- *Saving…*
- *The higher number of merges per hour is below the lower one.*
- *Use whole numbers from 0 to 10000. Empty means the default.*

Details also has, while the switch is on Auto, the bounds form and Auto's own lines, with the switch's Auto position carrying its own hover (hivecommons/hive#28692, plan step 3):

- *The hive applies the advice itself, one step at a time, within bounds. Only at level 5 and 6* (the switch's Auto position, its hover)
- *Auto is on: the hive applies the advice itself, one step at a time, within the bounds below.* (Details, unless Auto is held)
- *Auto is held to Advise: the lowest level in force on the watched repositories is 4, and Auto needs 5.* (Details and the answer's `auto_held`; the switch keeps the owner's choice)
- *Auto may move quality, scanner.* (Details, the producers the bounds name)
- *Auto may move every producer the advice names.* (Details, with none set)
- *Producers Auto may move* (the box's label)
- *The producers Auto may move, by name. Empty is every one the advice names* (its hover)
- *all* (its placeholder)
- *At least every* (a box's label, in minutes)
- *The least time between turns Auto leaves in place* (its hover)
- *at most every* (a box's label, in minutes)
- *The most time between turns Auto leaves in place* (its hover)
- *Wait after a change* (a box's label, in minutes)
- *How long Auto waits after a change before another* (its hover)
- *Save Auto’s bounds* (its button)
- *At least every must be a number of minutes from 1 to 1440.* (a validation message, its label leading it)
- *flow controller changed quality in busy from 3h to 4h, Dec 31, 10:00. Undo it in Details.* (the note where the advice's button was, from the change log's newest entry by the flow controller)
- *Reviewers may change too* (the reviewer-capacity box in the bounds, off by default)
- *Add a reviewer above the most the reviewers may run while review is the limit, and take it back when nothing waits. Off by default* (its hover)
- *It may also add a reviewer above the most the reviewers may run while review is the limit, and take it back when nothing waits.* (Details, after the producers line, with the box on)
- *flow controller changed the most reviewers from 4 to 5, Dec 31, 10:00. Undo it in Details.* (the note, and the change log's words, for a move of reviewer capacity)
- *Review is the limit: 3 changes wait for a reviewer and all 4 reviewers are running.* (the change log's why for one more reviewer, `AdviseFlowReviewers`)
- *No change waits for a reviewer, so one reviewer the hive added goes back.* (the change log's why for one fewer)
- *the most reviewers is 3 now, not 4, so somebody changed it since* (an undo refused, framed by the Not undone prefix)

The *Start a fix* button beside the sentence, while the base branch fails its checks and no fix is under way (hivecommons/hive#28743):

- *Start a fix* — files or reuses the shared tracking issue and kicks the agent it is routed to; the owner's click is the only one the endpoint accepts
- *Files the shared tracking issue for the failing checks and kicks the agent that fixes CI* (its hover)
- *Starting a fix…*
- *Tracking issue filed: #77. ci-maintainer was kicked.* (the endpoint's answer line beside the button)
- *Tracking issue filed for each of the checks: #77. ci-maintainer was kicked.* (with more than one check; the answer names the first issue only, and says why the agent was not kicked when it was not)
- *Tracking issue already open: #77. …* (the opening when the tracker was reused or brought up to date, also on a second click)
- *No tracking issue filed. …* (the opening when a gate refused every check)
- *filing [shared-ci] tracking issues is switched off (shared_ci_issues.enabled: false)* (the endpoint's refusal while the switch is off, shown beside the button)
- *the base branch is not failing its checks* (its refusal when the board it reads no longer names a red base, as when a refresh raced the click)
- *the forge is not connected* (its refusal when the forge cannot be asked)
- *the hive's configuration is unavailable* (its refusal when the hive cannot decide)
- *the tracking issue could not be filed; the hive's log says why* (its refusal when every check's lookup failed, so nothing could be filed)
- *the kick is queued until the hive has read the repositories once* (an ending in place of the agent kicked, with its siblings: no agent of the lane configured, the runtime or scheduler unavailable, or the kick not delivered and the hive's log saying why)

The advice's button beside the sentence, while the advice moves producers and
the hive stands behind the plan (hivecommons/hive#28692). It never shows beside
*Start a fix*: that sentence is about the base branch, and this one about the
work in progress. Nor does a narrowed card offer it: the plan it would apply is
the whole hive's. The owner's click is the only one the endpoint accepts:

- *Run producers less often / Run producers more often* — one click applies the whole plan, every movable producer one step, by the id the hive gave it; the words say which way the advice says to move
- *Changes how often the producers run, one step, as the advice says. It is recorded and can be undone* (its hover)
- *Changing how often producers run…*
- *Changed how often 3 producers run. Details says what, and it can be undone.* (the endpoint's answer line beside the button; producer runs with one)
- *no current suggestion* (its refusal, shown beside the button, when the hive has no plan: the advice went quiet and no balancer suggestion stands)
- *suggestion is stale* (its refusal, shown beside the button, when the id names no plan the hive stands behind any more, as when the advice changed since the answer was read; a stale one carries the current suggestion back)
- *suggestion has no cadence changes* (its refusal, shown beside the button, when every mode the plan named was removed since the board was built)

The change log in Details, under the targets (hivecommons/hive#28692), newest
first, one *Undo* an entry. The log is kept for 30 days, but the answer that
feeds Details carries only the last 7 days of it, so a week is what can appear:

- *Changes* (its title)
- *local changed quality in busy from 3h to 4h, Dec 31, 10:00.* (one entry: who asked, each producer in which governor mode, from which value to which, and when; someone when the hive does not say who, nothing when the entry names no change; the why the advice recorded rides along whole after the sentence)
- *Undone by local.* (an entry's ending once it was put back; without who it says only Undone.)
- *Undo* — puts the from-values back, one click; the owner's like the apply
- *Puts back what ran before. The hive refuses if somebody changed a value since* (its hover)
- *Putting back what ran before…* (on the card's status line)
- *Undone. The numbers follow with the next refresh.* (an Undo's answer, same line)
- *Not undone: this change was already undone* (a second click on an entry already put back, same line)
- *Not undone: no such change* (the entry is no longer in the log, same line)
- *Not undone: strategist runs 4h in busy now, not 2h, so somebody changed it since* (an Undo's refusal when a value moved since the apply, same line)
- *Not undone: busy no longer has a cadence for strategist, so somebody changed it since* (the same refusal when the mode lost the entry altogether)

Details also has *Hour by hour, newest first:* and one entry per hour from `SummarizeFlowHour`.
Each hour can also be sent as the notification *Hive: the last hour* ([#28750](https://github.com/hivecommons/hive/issues/28750)).
Settings → Notifications → *Hourly flow summary* decides when it is sent:

- *Off*
- *Every hour*
- *Only an hour under the merge target*

- *15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: review, 21 waiting.*
- *16:00 to 17:00 UTC: 31 merged, over the target of 30. Average 18.2 per hour.*
  (an hour over the upper target; *on target* says neither)
- *The base branch was failing its checks.* (added to an hour's entry when it applies)
- *The forge request budget was used up.* (same)
- *The hive restarted.* (same)
- *Changed: quality from 3h to 4h, by the owner.* (the end of every hour's entry; several changes are separated by semicolons)
- *Changed: scanner from 15m to 1h, by the hive; scanner from 1h to pause, by drain mode.* (an ending with several changes: a plan the owner applied says by the hive, an undo says by the owner, and drain mode pausing or restoring a producer says by drain mode)
- *Changed: minimum merges per hour from none to 20, by the owner.* (a flow target)
  (*none* for a value not set)
- *Nothing changed.* (the end of an hour's entry without a change)

Loading and failure messages:

- *Reading the numbers…*
- *Reading what the hive produces, works on and merges…* (from `throughput.js`)
- *The Flow panel could not be loaded. Reload the page to try again.*

It says *change* for a pull request or a merge request, so it reads the same on every forge.
New ([#28692](https://github.com/hivecommons/hive/issues/28692), [#28743](https://github.com/hivecommons/hive/issues/28743), [#28744](https://github.com/hivecommons/hive/issues/28744), [#28745](https://github.com/hivecommons/hive/issues/28745), [#28747](https://github.com/hivecommons/hive/issues/28747), [#28887](https://github.com/hivecommons/hive/issues/28887)).

- **Words** — 2 sentences; notes and refusals ≤ 12; one sentence an entry of the change log
- **Held by** — `flow_panel.test.js`, `pkg/autobalance/flow_say_test.go`, `flow_stages_test.go`, `flow_usual_test.go`, `flow_not_moving_test.go`, `flow_queue_test.go`, `pkg/autobalance/flow_hour_test.go`, `pkg/dashboard/flow_hour_summary_test.go`, `flow_balance_panel_test.go` (`startFix`, the button and the endpoint), `flow_apply_undo_test.go` (the advice's button, the change log and undo), `pkg/autobalance/flow_changes_test.go`

### The Flow card's upgrade words

The upgrade copy of the Flow card's section above (hivecommons/hive#28744):

- the sentence while an upgrade runs, fourth in the sentence's order:
  *An upgrade of the hive is being applied. It restarts when it lands, and the numbers settle within 20 minutes.*
- its source line:
  *An upgrade is under way, from the hive's own record of it: the marker the upgrade writes, the hub's report of the roll, or the panel's own request.*
- the button *Request upgrade*, with its tooltip:
  *Ask for one upgrade of the hive itself. It restarts when the upgrade lands*
- its notes:
  *Requesting the upgrade…*
  *Requested. The hive restarts when the upgrade lands, and the numbers settle within 20 minutes.*
  *Not requested: …*
- the running build against its target, one line per state, with unknown said as unknown and never as up to date:
  *Running build is 14 commits behind, 3 of them fixes. Last upgrade 5 h ago.*
  *Running build is 14 commits behind.*
  *Running build is up to date.*
  *Upgrades are paused by the hub.*
  *An upgrade of the hive is being applied.*
  *The last upgrade failed, so the running build is still behind. Last upgrade 5 h ago.*
  *How far the running build is behind is not known.*
- the ending every line but the one about an upgrade being applied carries, said as not known when nothing is recorded:
  *Last upgrade 5 h ago.*
  *Last upgrade is not known.*
### `static/flow-panel.js` (`reposView`, `figureWords`, `repoLine`), the list *Producing* opens

The heading is *Where producers work now*, with one line under it, from `GET /api/producers/repo-weights`:

- *Nothing was merged in the time looked at, so there is nothing to weigh by yet. …* (not learned yet: no share is shown)
- *Producers favour the repositories with room. Worked out at Dec 30, 15:10.* (the endpoint's own message)
- *Reading where producers work…*
- *The hive has not said where producers work yet.*
- *Weighting is off. Producers visit every repository in turn. The shares are what the weights would do. Worked out at …*

One line per repository — the name, its share, the endpoint's own reason — with each figure's source under it:

- *hivecommons/docs 45% · Has room: 3 items in flight.*
- *hivecommons/hive under 1% · Held back: 170 items in flight, about 14 hours of work at 12 merged an hour; checks take 34 minutes.*
- *hivecommons/hive aims for 45%, 30% of the last hour's issues · …* (when what was really opened differs from the aim)
- *median time a merged change spent in checks: 34 minutes over the last 24 hours, 57 samples. From Buzzsaw, worked out at …* (the source rule: measure, time covered, sample size, record, when)
- *How we know* (opens the sources)
- *The share is of the whole hive.* (with a repository chosen)
- *There is no line for docs.*
- *source not given* (a figure the endpoint gives no source for)

The rest:

- *and 4 more*
- *Show fewer* (the same button, once the rest is shown)
- *Issues opened in the last hour. Opens where producers work now, per repository* (the figure's hover)
- *Issues opened in the last hour. One repository is nothing to compare* (its hover then)

Read-only: nothing in the list changes a weight.
New ([#28989](https://github.com/hivecommons/hive/issues/28989)).

- **Words** — heading 5; lead ≤ 2 sentences; each line's source as long as the source rule needs
- **Held by** — `flow_panel.test.js`

### `static/flow-panel.js` (`drawFilters`, `filterWords`, `filtered`) and `SayFlowView` (Go, `pkg/autobalance`), the card narrowed

The four choices are Repo, Workflow, For and Author, each with a value for all of it:

- *All repos*
- *All workflows*
- *Everyone*
- *End users*
- *Internal*
- *Hive*
- *Contributors*

What is shown, beside the button that goes back:

- *Showing: buzzsaw, end users*
- *Not here any more: crux*
- *Not kept: the hive answered 403*
- *Show all*

The sentence, and what stands in for it:

- *CI holds the most: 22 of 31 items in work.*
- *Nothing is in work here now.*
- *Reading the numbers for buzzsaw…*
- *The numbers for buzzsaw could not be read. The next refresh tries again.*

Where the past is not known:

- *Not enough history yet* (in place of a line)
- *Not enough history yet for end users. The record that tells these apart began Dec 31, 03:00.*
- *2 more opened or merged in the last hour cannot be told apart, so they are in none of these numbers.*

The title of the list that no choice narrows:

- *Your turn (3), all repos*

- **Words** — 1 sentence; choices ≤ 2
- **Held by** — `flow_panel.test.js`, `flow_filter_test.go`, `pkg/autobalance/flow_filter_test.go`

### `static/flow-panel.js` (`adjView`, `adjHtml`, `adjRefresh`)

The adjudicator half of the Flow card's Details, titled *The adjudicator*
([#28825](https://github.com/hivecommons/hive/issues/28825)).
One sentence says whether bulk approval is safe to rely on.

- *Not enough decided recommendations yet: 7 of the 20 that say how often people agree.*
- *People accepted 18 of 24 decided recommendations: 75%.*
- *The adjudicator has no recommendations in the last 14 days yet.* (with none made in the window)

The shadow-mode line:

- *Shadow mode is off: a recommendation reads as the adjudicator's own. A person still decides.*
- *Shadow mode is on: the adjudicator recommends, nothing acts on it, and a person decides.*

The waiting line:

- *3 items wait for a recommendation now; the oldest has waited 12 minutes. The target is 5 minutes.*
- *No item waits for a recommendation now.*

Two tables. The first is captioned *By kind of item, last 14 days*; the second
is captioned *By day*. The first column of each table names its grouping, and
both then have the same six columns after it, one label per source line:

- *Kind* (the by-kind table's grouping column)
- *Day* (the by-day table's grouping column)
- *Made*
- *Accepted*
- *Overridden*
- *Agreement*
- *Refused by the fact check*
- *Minutes to recommend*

Cells that say more than a number:

- *2 (the author is not trusted 1, a check failed 1)* (refusals, with why)
- *21 m* (minutes to a recommendation)
- *75%* (agreement)
- *not enough yet* (agreement below 20 decided cases)

The self-tuning change log and freeze switch ride on the track record's tuning
object (#28821). The freeze switch says one of:

- *Self-tuning is frozen: nothing changes by itself.*
- *Self-tuning is in observe: it logs what it would change and changes nothing.*
- *Self-tuning is on: it moves one step at a time, and every change is listed below.*

The change log is captioned *Changes the adjudicator made to itself*, one
sentence per change:

- *change — Allow CI to run on this pull request?: from guessing to needs the owner, because people agreed in 9 of 20 decided cases (agreement at least 55%). Dec 30, 14:00.*
- *change — Allow CI to run on this pull request?: from needs the owner to guessing, because people agreed in 24 of 25 decided cases (agreement at least 90%), counted on the pool of its type and ask. Dec 30, 14:00. Put back Dec 31, 9:00.*

While it loads, and when the record could not be read:

- *Reading how the adjudicator does…*
- *The adjudicator's track record could not be read; the hive's log says why.*

No control in it: the panel never turns shadow mode off and never selects items.
New ([#28825](https://github.com/hivecommons/hive/issues/28825)).

- **Words** — 4 sentences + 2 tables of 7 columns, plus one sentence per self-tuning change
- **Held by** — `flow_panel.test.js`

### `static/flow-panel.js` (`turnView`, `untick`, `drawTurn`, `approveTicked`), the *Your turn* list

The recommendation on record, followed by its reason:

- *The adjudicator recommends: approve.*
- *The adjudicator would recommend: approve.* (shadow mode)
- *It asked to approve, and the hive refused: …*

A verdict on an escalated pull request, or nothing yet:

- *Adjudicator: needs the owner. It recommends closing this. Its comment says why.*
- *Adjudicator: needs the owner. Only a person can do the next step. Its comment names it.*
- *Adjudicator: needs the owner. Only a person can do the next step: …* (a hand-off whose record names the step, hivecommons/hive#28783)
- *Waiting for the adjudicator.*

The buttons:

- *Select all recommended*
- *Ticks what the adjudicator recommends and nothing flags* (its hover)
- *Approve 3*
- *Decide*
- *Go to this row in the activity monitor, where every choice is* (its hover)

About the author and the wait, in minutes, hours or days:

- *rita, not trusted · waiting 2 h*

The flags:

- *ADOPTERS*
- *Author not trusted*
- *Protected files*
- *Red team*
- *Security finding*
- *Workflow files*

What a row says about its approval:

- *Approved.*
- *Approving…*
- *Not approved: it is no longer on the board.*
- *Not approved: the adjudicator does not recommend approving this now.*
- *Not approved: the hive answered 500.*
- *Not approved: there are new commits since this was judged. Look at it again.*
- *Not selected any more: look at its flags again.*
- *Not selected any more: the recommendation changed.*
- *Not selected any more: there are new commits.*
- *Waiting…*

- **Words** — 1 sentence and the reason; results ≤ 15
- **Held by** — `flow_panel.test.js`, `flow_your_turn_test.go`

### `static/work-flow.js` (`headline`, `cohort`, `compared`, `coverage`, `detailHtml`, `itemsHtml`) and `workFlowOutcomes`, `workFlowNotes` (Go)

- **Reaches** — the *Where the work went* card in Throughput: the headline
  *31 of 64 issues opened in the last 7 days in hive and crux have merged, 48%.* or
  *The biggest stop is Review: …*, the caption with the cohort and its
  *As of*, the comparison line, a band's one-sentence meaning with its median time, the issues behind it
  (*Held in review, open for 43 h*), and what the records do not cover; with a contributor or RFC filter the headline adds
  *that Guide or alice had a part in* or
  *under RFC hive#24438*, and the pickers (`peopleHtml`, `rfcsHtml`) carry one line each on what counts. New (hivecommons/hive#28087, hivecommons/hive#28299)
- **Words** — headline ≤ 20 + caption 20 + the band's sentence
- **Held by** — `work_flow.test.js`, `TestWorkFlowReconciles`, `TestWorkFlowSaysWhatItDoesNotCover`

### the band names in `flow_chart_exits.go`, drawn by `static/flow-charts.js`

- **Reaches** — the *How work ended without a merge* card in Throughput: the headline
  *100 of 412 issues and pull requests that closed ended without a merge, 24%. Most often: duplicate, 31. A worker had given up on 16 of them.* New (hivecommons/hive#28374)
- **Words** — headline ≤ 28 + the caption
- **Held by** — `flow_charts.test.js`, `TestBuildExitsFlow`

### the band names in `flow_chart_people.go`, drawn by `static/flow-charts.js`

- **Reaches** — the *When a person had to step in* card in Throughput: the headline
  *People stepped in 169 times, on 143 issues and pull requests. Most often they merged it: 59.* New (hivecommons/hive#28378)
- **Words** — headline ≤ 18 + the caption
- **Held by** — `flow_charts.test.js`, `TestBuildPeopleFlow`

### the band names in `flow_chart_stages.go`, drawn by `static/flow-charts.js`

- **Reaches** — the *Where the time goes* and
  *What came back* cards in Throughput: the headline
  *Most time went to "Being fixed": 158 of 1019 hours, 16%. 40 stays, half of them shorter than 2 h.* or
  *85 of 236 pull requests came back at least once, 36%. Most often from …*, and the note on from when every stage change is kept. New (hivecommons/hive#28367)
- **Words** — headline ≤ 28 + the caption
- **Held by** — `flow_charts.test.js`, `TestBuildStageTimeFlow`, `TestBuildReturnsFlow`

### Go `unparkedIssueApproval` (`stage_tracker_consistency.go`)

- **Reaches** — the reply and row result when Approve lands on an issue that needs a person but wears no parking label
- **Words** — *go with the recommendation* (4)
- **Held by** — rides `handleUnparkedIssueDirection`, covered by `TestRepoItemDecisionDirectionOnUnparkedIssueIsRecorded` for a typed direction and by `TestApproveOnUnparkedIssueThatNeedsDecisionRecordsDirection` for the Approve fallback

### The lit chevron's words

The texts of `stageTrackerSimpleLabel` / `stageTrackerSimpleFactLine` and `stageTrackerWorkFaceHtml` / `stageTrackerWorkSayHtml`, one per line, so two pull requests that change different texts do not conflict.

The stage and at most one qualifier:

- *Actionable*
- *Actionable · hold*
- *CI · 13/30*
- *CI · checking* (`<Stage> · checking` in any column)
- *CI · re-running a check*
- *Claimed · 7m*
- *Claimed · quiet for 25m*
- *Claimed · stalled*
- *Claimed · starting*
- *Claimed · working · updated 4m ago*
- *Merge queue*
- *Merge queue · 2nd*
- *Merge queue · testing in batch*
- *Merge queue · waiting its turn*
- *Open*
- *Open · blocked*
- *Open · hold*
- *Open · tracker*
- *Open · umbrella*
- *Open · withheld from agents*
- *PR in progress*
- *PR in progress · 90/95* (a draft's checks)
- *PR in progress · fix owed*
- *PR in progress · stuck: needs you*
- *PR waiting*
- *PR waiting · worker takes it at 16:27*
- *PR · hold*
- *Review* (nothing is counted yet)
- *Review · 2/5*
- *Review · blocked*
- *Review · changes requested*
- *Review · filed for help*
- *Review · fix pushed*
- *Review · passed*
- *Security sign-off needed* (when the row waits for security sign-off, the security icon can also follow any Review label, including bare Review)

The fact it no longer shows is a hover line:

- *2nd in the merge queue, behind #6.* (hivecommons/hive#28786)
- *A check is red.*
- *A fix is owed.*
- *Draft.*
- else the fact as a sentence
- *The branch has conflicts.*
- *The decision is deferred.*
- *Waiting for a merge train slot.*

The *checking* hover adds:

- *A fact this row relies on is past its limit; the hive is reading it again. Nothing the row shows may be current.*
- *The hive is reading this row's facts again*

The worker's face on the chevron.
A screen reader hears one of these labels.

- *Moving: …*
- *Waiting: …*
- *Working: …*
