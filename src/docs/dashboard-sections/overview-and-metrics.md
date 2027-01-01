# Dashboard sections explained — Overview, advisories, throughput and cost

Part of [Dashboard sections explained](../dashboard-sections.md); see that page for how each entry is organised and for the words used on it.

## Overview

How many issues and pull requests Hive is tracking right now, and how many of them it can work on.

**What it tells you.** The top row of tiles splits all your open work into a few piles. The two charts show the same work grouped by what it needs next. The small lines inside each tile show how the number moved over the last day or week.

**How the numbers are worked out.**

- **Total open issues** and **Total open PRs** count every open issue and every open pull request in the repositories you selected. Draft pull requests count too.
- When the ForgeState cache (`forgestate.enabled: true`) has finished its first full scan of a repository, the two totals are read from that cache instead of from the GitHub search API. The cache is kept current by webhook events and its own low-rate refresh, so the totals do not cost a `/search/issues` request on every status refresh. The actionable, held, blocked and outside parts still come from Hive's own classification; whatever the cache counts that the classification has not placed yet lands in Outside's **hold-adjacent/other** part, so the sum always matches the total.
- If GitHub rate-limits or fails the count request, the tiles keep the last good numbers and show **Counts stale since <time> — serving last-good** instead of dropping to zero. The status payload carries the same moment as `staleSince` (shared with the enumeration last-good marker), and each repository as `countsStale` / `countsStaleSince`.
- The two totals are the count of the items actually listed in the status snapshot (one canonical `openItems` set per refresh, built server-side from the enumeration or ForgeState cache items plus the last-good copy). The small `BP = issues/PRs` counter beside **Overview** in the left menu and the **Hive activity monitor** list and header are read from that same set; hover the counter to see the whole sum.
- **Board pressure (BP)** is the name for that pair: the open issues and PRs the configured repos put on this hive's board — total open issues over total open PRs, before any of them is sorted into actionable, held, blocked or outside. `BP = 19/4` means the sources hold 19 open issues and 4 open PRs for this hive.
  The pill keeps last-good counts and identifies them as stale in its tooltip. `BP = —/—` means counts are unavailable, not that the board is empty. The activity monitor still shows available rows, marks the counts stale, and includes `open_counts_stale_reason` in its `/api/stage-tracker` response.
- **Why the two left-menu counters differ.** The **Overview** counter prints that set as *items*: `33/13` is 33 open issues and 13 open pull requests. The **Hive activity monitor** counter prints the same set as *rows*: every open issue is a row, and a pull request gets its own row only when it is not drawn under a listed issue (one with no linked issue, or whose issue is closed or not listed). So `37` beside the activity monitor is `33 issues + 4 PRs on their own row`, with the other 9 PRs shown on their issue's row. Hover either counter: the Overview tooltip names its two halves and says how the activity-monitor counter is made; the activity-monitor tooltip and the list header spell out the sum (`37 rows (33 issues + 4 PRs on their own row) · 3 need attention · 9 PRs shown on their issue's row`). Neither number is wrong; they are two views of one population.
- When a repository reports more open items than the snapshot can list (for example a cache total that has run ahead of the item list), the extra are never added to the totals; a small **+N not yet listed** badge beside the tiles names them until the next refresh lists them.
- After a restart Hive serves the snapshot it saved on disk; it is marked stale (**Counts stale since** badge) until the first fresh enumeration lands, so a pre-restart number is never shown as current.
- Without the card, each total is written as a sum, for example `10 = 2 actionable + 3 your turn + 1 waiting on someone else + 1 held + 3 outside`. Every open item counts in exactly one part, so the parts always add up to the total.
- **The Overview card.** When the status carries the Overview card (`overview_card`, described under *The card's bands* below), the six term tiles count its groups and the total tiles read `62 needs a person · 32 waiting · 0 hive has it · 27 outside` (PRs add `blocked`; `held` shows only above zero). Without the card (an older server) the tiles use the equation described in the bullets below.
- Every term tile has an ⓘ mark. It names the tile's rule in plain words and lists its bands with counts. Each row has its band's colour and its rule on hover; a row that combines issues and PRs with different rules names both. Bands at zero are left out, except **Queued for agents**, which always shows. **No rule matched (hive bug)** is listed in the Needs a person ⓘ whenever it is above zero. A band that exists on both donuts is one row, for example `Human placed on hold (2 issues, 2 PRs)`.
- The card's **Needs a person** group can be larger than the Your turn list in Projects (the inbox); the **Needs a person** tile's ⓘ lists the group's bands and says by how many, for example `Includes 32 the hive holds for a person that are not in the inbox.`
- The separate **Your turn** tile ([#24141](https://github.com/hivecommons/hive/issues/24141)) reads the stage tracker's hive-wide `your_turn` set, independent of the Overview's repository selection. It matches the topbar pill, sidebar badge and activity monitor chip and opens the same list. The equation uses the selected repositories' **Needs a person** group (`card_group=your-turn`), a different set that includes bands such as Admit, Check if finished, Yours to close and No rule matched. The inbox in Projects keeps the name Your turn.
- With the card, the Actionable now tile is named **Hive has it** and counts only what the hive moves on its own: Queued for agents, Agents are working it, and Will merge on its own.
- Without the card, **Your turn** counts every item Hive is stuck on a person for: no agent will move it until someone acts. It is the same set the Your turn list in Projects shows, including the items to close. Parked issues (`needs-decision`, `needs-direction`, `needs-spec`, `needs-human`) count here, not in Outside.
- Without the card, **Waiting on someone else** counts items gated on someone other than you: a hold a person or the dashboard pause placed, a Hive pull request still inside the adjudicator's wait, an issue waiting for its reporter, and an issue an open pull request covers.
- Without the card, **Held** counts the other items with a hold label. A hold label, such as `hold` or `on-hold`, parks an item on purpose.
- Without the card, **Blocked** counts pull requests with a blocked verdict, a merge conflict or failing checks.
- Without the card, **Outside** counts open items that Hive's filters kept off its work list, and draft pull requests. Hover its ⓘ mark to see why each item was kept out. The reasons are labels such as `needs-direction`, `needs-decision` or `needs-spec` on items that are not your turn, and exempt labels. Others are reporter triage, your project issue filter, standing advisory issues and bot dependency dashboards.
- Without the card, **Actionable now** counts what is left: items Hive could work on now. It no longer includes the items that are your turn, such as unacknowledged agent proposals.
- **Test coverage** appears at the end of the row when `HIVE_COVERAGE_BADGE_URL` is configured and readable. It shows the primary repository's current coverage and goal, using the same reading as the quality agent. When the badge itself reports `unknown` or `stale` (no fresh coverage measurement), the tile stays and shows that word instead of a percentage, so a lost measurement is visible rather than the tile silently disappearing (#28644).
- **Quality coverage by repo** appears under the charts and KPI row whenever the quality agent reports per-repo rows, including rows that only say a repository has no coverage reporting. It shows one tile per repository this hive watches — the `project.repos` list, not a fixed org list, so every hive deployment reports its own watched projects. Each tile shows that repository's latest measured coverage against the quality floor — 85% by default, configurable with `HIVE_PER_REPO_COVERAGE_TARGET` (green at or above it, amber within 5 points below, red further below) — the date the figure was measured, and a progress bar. The primary repository's row reuses the same badge measurement as the **Test coverage** tile (`HIVE_COVERAGE_BADGE_URL`), so the two can never disagree; every other row comes from the repository's own reporting: the `hive-coverage.json` contract it publishes to the conventional `hive-coverage` branch ([#28675](https://github.com/hivecommons/hive/issues/28675)) first, then codecov where it uploads there, otherwise the coverage statement its latest green CI run prints in its job logs. A repository nothing could read shows an em dash and "no coverage reporting" with the reason on hover — never a guessed number — which is how a stalled badge pipeline ([#28644](https://github.com/hivecommons/hive/issues/28644)) shows up as one honest row instead of blanking the card. Tiles order weakest-measured first, unmeasured last, and a figure measured more than 14 days ago is marked "stale" while keeping its value and date.
- The last part of Outside is **hold-adjacent/other**. It is whatever is left after every named reason is counted. Hive cannot say more about these items.
- The Outside tile exists on the v5 line only. On v6 the same items are part of the totals but have no tile of their own.
- Without the card, **Issues by band** plots every open issue the decision places in a slice. The slices are Your turn, To close, Waiting on someone else, Unclaimed and Claimed. The repository cards keep the Needs triage, Parked and Confirm & close bands; the charts do not. A band is a display group named after what the item needs next. The orange chip names the label that put an issue there, with one word per label: HUMAN (`needs-human`), DIRECTION (`needs-direction`), DECISION (`needs-decision`), SPEC (`needs-spec`), REPORTER (`needs-reporter-confirmation`), BLOCKED (`blocked`), DISCUSSING (`2-discussing`), EPIC (`Epic`) and UNTRIAGED (`needs-triage`). An issue in the Parked band and an issue Hive has parked show the same word for the same label. When an issue has more than one of these labels, the chip uses the first one in that list and the others show as glyphs. Clicking a chip, on a card or in the legend, filters to every issue with that chip. Issues Hive has parked with `needs-human`, `needs-decision`, `needs-direction` or `needs-spec` count toward the "need human review" total in the section header. REPORTER issues are not counted there. The grey FILTERED chip is only for issues skipped by the project issue filter or an exempt label.
- Without the card, Your turn plots the items that are your turn, except the ones to close, which are the To close slice. Waiting on someone else is as above. Unclaimed means nobody is assigned. Claimed means a person or a Hive worker took it.
- Without the card, **PRs by band** plots every open and held pull request in one slice: Your turn, To close, Waiting on someone else, Merge-eligible, Blocked, In review, Open or Draft.
- Merge-eligible means the pull request passed every check Hive uses before merging and Hive will merge it; an auto-merge label next to a blocked or outstanding verdict does not count. Blocked means a failed check, a merge conflict, or a blocking review verdict.
- With the Overview card, both charts plot the card's bands instead. The legend has two parts. **Needs a person** lists that group's bands (what a person needs to do, such as Decide or Review), then a bold Needs a person total, then **No rule matched (hive bug)** with a muted "should be 0" note, marked as a warning when it is above 0: it is a hive bug, not a to-do, so it sits after the total, which still counts it. **Status** lists everything else, where there is nothing for a person to do: **Waiting on someone else**, **Blocked** and **Hive has it** are bold subtotal rows with their bands indented under them, and a bold Status total ends the list. A band at zero stays in the legend, dimmed, except Queued for agents and No rule matched (hive bug); a subtotal row never dims; Held is hidden at zero, and so are the Needs a person rows Inspect a sentinel flag, Approve, Merge by hand, Triage, Admit and Other reason. The PR chart also plots the drafts Hive sidelines.
- Hover any slice or legend row in a chart to see its exact rule (the card's subtitle says "hover a band for its rule"). With the card, a legend row's hover text then says where its items are and what several of them share, one line each: **Where** names every repo with its count, largest first (`Where: api 8, cli 2, docs 2, core 1, web 1`; the owner is left out when every repo on the chart has the same one); when two or more pull requests in the row fail the same check, or have the same number of approvals while GitHub still requires a review, a line says so (`5 fail the same check: e2e`, `6 have 1 approval; GitHub still requires a review`). A required review can be a code owner's, so the line does not say how many more approvals are needed. These lines come only from each row's repo, its failing checks and GitHub's review facts, never from reason text, and are left out when there is nothing to say. A subtotal row reads the items of its bands. Each slice's ⬇ link exports the rows it counts; with the card, each band row exports `?card_band=<band>` and each subtotal row `?card_group=<tile>`. The Needs a person total exports `?card_group=your-turn`, and the Status total exports every other group. Clicking a legend row filters Projects to the tile that counts it; the Status total is not a tile, so clicking it does nothing.
- With the card, the tiles' trend lines use their own samples, so the lines start empty after an upgrade and fill as samples arrive; a sample of the older equation never draws into a card tile.
- Each chart also has a grey **Outside** slice for the open items in no band: what your filters kept off the work list, and draft pull requests. Its hover shows the same reasons as the Outside tile. With it, each chart adds up to its Total open tile, for all repositories or for the ones you picked. The slice is left out when it would be 0. Click it to filter Projects the way the Outside tile does.
- The trend lines come from samples the hive takes on each status refresh, roughly every few minutes. Samples are kept for about 30 days and thinned to 96 points.
- Your browser also keeps its own samples. When you filter by repository, only the browser's samples are used.

**Numbers that look like they should match but do not.**

- The charts plot more than Actionable now (Hive has it with the card): they include the items that are your turn and the ones waiting on someone else, each in its own slice. So an issue chart can total 8 while the tile shows 1 issue.
- Without the card, the charts leave out the open items that are neither your turn nor waiting on someone else and that the scanner filtered out; those only count as Outside. With the card, both charts plot every listed open item, Not work and Draft included; only the count-only remainder (items counted but not listed) is in Outside without a slice.

**The card's bands (served data).** The server also places every open issue and pull request in exactly one *card band*, read only from what the hive already decided, so the card can show who has the next move. It changes no decision: the inbox, the Your turn list and every existing field keep their values.

- Each band belongs to one of six groups, and each group is one tile: **Needs a person** (key `your-turn`: Inspect a sentinel flag, Decide, Approve, Merge by hand, Review, Triage, Admit, Other reason, Check if finished, Yours to close, No rule matched (hive bug)), **Waiting on someone else** (Covered by a PR, Waiting on another item, Human placed on hold, Reporter to confirm the fix), **Held**, **Blocked** (Author to update the PR, Dependency bot to rebase), **Hive has it** (Queued for agents, Agents are working it, Will merge on its own) and **Outside** (Not work, Draft). The **Needs a person** group is the exception on the tile row: its tile wears the one name **Your turn** and the tracker's `your_turn` count (see the tile bullets above), while the legend, the equation and the Projects filter keep the group's own name.
- The six tiles add up to the two totals. An item listed twice (for example an issue a contributor claim keeps actionable, or the hive's own stale draft) counts once. Outside also counts the *remainder*: items a source counted but the scanner has not placed yet (for example the issues of a paused repository, or an issue opened since the last refresh), and sidelined pull requests that are not drafts.
- **Needs a person** is split by what a person has to do. An item the hive's your-turn decision holds for a person takes its row from that decision's verb: a sentinel flag is **Inspect a sentinel flag**; a decision, direction or spec park is **Decide**; a pull request waiting on a person's approval is **Approve** (including one parked at `stage/085-needs-decision` only because GitHub refused the hive's merge for that missing approval, `merge-refused:review-required`), and one the hive does not merge is **Merge by hand** (both pull requests only); a pull request the hive's review holds for a human decision (reason code `review_requires_human`, "Hive's review needs a human decision") is **Decide**, because a person answers its question: an approving review or a `/hive approve` reply releases it, and on a pull request Hive opened a `/hive decision <text>` reply or a changes-requested review answers it too; any other review is **Review**; an agent's unacknowledged proposal is **Triage**; an untrusted reporter or an issue the issue filter keeps off the queue is **Admit**, except an untrusted reporter's design proposal (`stage/018-open-for-discussion`), which is **Decide**, and an untrusted reporter's issue whose newest comment by a person is a maintainer's (not a slash command, younger than the stale period, and no `approved-direction` yet), which is not your turn but **Waiting on another item**, its reason naming who it waits on; a recommended close is **Yours to close**. Issue churn is the one exception to the verb: such an issue is the your-turn decision's too (`issue_churn`, [#26501](https://github.com/hivecommons/hive/issues/26501)), but it keeps the card's **Check if finished** row below, which names the pull requests behind the guard — only when no churn verdict is stashed does the decision's plain **Decide** row stand. The items only the card holds for a person are placed the same way: the owner's release step, a needs-decision verdict and a decision skip label are Decide; a possible duplicate and a `needs-triage` skip label are Triage; an issue several merged or abandoned pull requests have not settled is **Check if finished** (issues only): the hive does not claim the work is done, so a person checks, then closes it if it is done or adds the label `hive: churn-triaged` so agents keep going (nothing reads a comment); otherwise it lapses about 14 days after a scan last saw its pull requests; a parked issue with no decision yet takes its park's row. A pull request that is your turn for a reason the list does not name, such as a red base branch, a shared CI incident, nobody left to fix it, or a dependency-bot pull request still red after the hand-off time, is **Other reason** (key `your-turn-other`): the reason is known but has no band of its own, and the export's `card_reason` names it. A bot's pull request labelled `needs-human` (reason code `person_pr_needs_human`) is Other reason too when its CI is red or it has merge conflicts: there is nothing to review yet, so ask the bot to rebase it (tick its rebase box), close it, or fix it by hand. A green one stays on Review. The rows always add up to the tile: the split changes the breakdown only, never the Your turn count, the inbox or any decision.
- A hive-authored pull request at `stage/070-fixing` that also wears `stage/stalled`, which nothing in the hive is moving (no failing required check, no check still running, no conflict, no claim or task lease, no agent busy on it, no fix pending for the head in a dispatch state that was read), is **Decide** (reason code `hive_pr_fix_stalled`), and it is in the inbox. Before, such a row read **Agents are working it** with "The hive's fixer is on it". The stuck-PR reaper acts only on a failing required check; with `review.require_approval` or `review.fan_out` off the review planner kicks a fix only for a head a maintainer answered; and where `auto_merge.required_checks` is not declared the author agent is shown the advisory-red PR in every kick but may decline it. The `card_reason` says what moves it: request changes or reply `/hive decision <instruction>` so the author agent gets a fix kick, or fix, merge or close it yourself, and, with a red advisory check and no declared required set, declare `auto_merge.required_checks`. Display only; the row clears once `stage/stalled` goes, CI starts, a fix is dispatched or an agent picks it up. A stalled 070 hive PR whose red is deferred to an open `[shared-ci]` incident or to external CI is left out of this rule: it is on **Waiting on another item** (`wait:shared_ci`, the `card_reason` naming the incident as #N, or `wait:external_ci`), A shared-CI wait ends when the incident closes: the shared-CI rerun sweep then re-runs the failed jobs (or, on a hive-authored PR whose incident closed through a merged build-file fix, merges the base in instead) unless the incident was closed as not planned, and a re-run or new head that fails again brings it back to `hive_pr_fix_stalled`. An external-CI wait ends on a push, a newly failing check or a re-run; past the stale period the PR falls back to the stale safety net instead.
- A contributor-lane pull request whose merge verdict carries a confirmed CI reporting stall (reason code `ci_reporting_stalled`; the verdict's structured `ci_reporting_stall`: the lane refused the merge relay because GitHub still shows a required check unfinished after its Actions job finished, past the propagation grace, on the head the verdict judged) is **Other reason**, and it is in the inbox: nothing re-runs the job on another author's pull request, so a person looks at the run and re-runs that one job; on the hive's own (App-authored) pull requests the hive asks for one re-run of the job itself and the ask reaches a person only when that cannot be made or did not help ([#29015](https://github.com/hivecommons/hive/issues/29015)). The `card_reason` names the check, the run and the attempt, links the run, and gives the `gh run rerun <run> --job <job> -R <owner/repo>` command. The decision reads only the structured observation, never reason text. It applies only where nothing else made the PR your turn (a hand merge keeps Merge by hand). Any pull request whose CI reads pending gets the same ask unless its head conflicts with its base. The stage stays CI-pending and no gate changes. `ci-reporting-unverified` (an API refusal) and a mismatch still inside the grace stay where they were, and the row clears by itself on the first refresh whose verdict no longer reports the stall.
- Another bot's pull request whose current head the hive's review returned for changes, and whose fix the review dispatcher withheld because that bot owns the branch (reason code `bot_pr_review_changes`), is **Other reason**: there is nothing to review, and the hive will not push fixes to it, so the repository's maintainers close it or wait for the bot's next version. It sits there at any stage, 070 and 071 included, so the card's bot-rebase rows never speak for it. When a required check failed on that head the row is `bot_pr_review_rerun` instead, also **Other reason**: a person re-runs the check first, and closes the PR only if the failure is the change's. While a required check on that head is still queued or running it is not your turn, unless the check has been pending past the CI track's stuck threshold or waits on a deployment approval. When a required check that was red when the review's verdict reached the relay has passed since, and no required check is red or running, the hive reviews the head once more on its own: an approve takes the PR off the list into its normal lane, and a second `changes_requested` keeps the `bot_pr_review_changes` row (there is no third review of that head).
- Another bot's pull request that only a person merges (for example one labelled `needs-owner-merge`), which the stage pass parked at `stage/085-needs-decision` for its current head because only checks the base branch does not require failed (stage reason `bot-author:optional-red:<check>`), is **Decide**. It needs a person to merge it, the merge-request relay refuses a PR with any failed check, and the hive won't fix a bot's branch, so a person merges it by hand if the failure is acceptable, re-runs or fixes the check, or closes or holds the update. The your-turn decision is `bot_pr_optional_red` and names the check. The row and the card follow that stage decision, never the raw CI facts: a bot's pull request the lanes merge on their own past a red optional check is not a person's. The stage pass vetted the author before it wrote the reason, so a trusted bot or a machine user's login gets the row too; the dashboard only leaves out the hive's own and contributor agents' PRs, drafts, holds, conflicts and a required check reported red. When the label still reads 070 or 071 while the record is that park, the card's reason code is `stage:070:bot_optional_red` or `stage:071:bot_optional_red`, not `bot_no_rebase`, whose rebase advice does not fit. A red required check and a conflict keep their bot-rebase rows.
- A pull request the stage pass parked at `stage/085-needs-decision` because GitHub holds the workflow runs on its head for a maintainer's approval (stage reason `workflow-approval-required:held-runs:<ids>`) is **Decide**, with the your-turn decision `workflow_runs_held`: its reason names the held runs and asks a maintainer to review the change and click Approve and run (or approve it on the Activity monitor), or close it. When the stage pass re-parks such a PR after the dashboard's last full refresh, the webhook patch that carries the label re-decides it, so the card never shows it under No rule matched (`unexplained:stage_085_not_your_turn`) in between ([#22870](https://github.com/hivecommons/hive/issues/22870)).
- A pull request with no stage whose current head the hive's review returned for changes (the merge verdict's `review_changes_requested`) is **Author to update the PR** when a person or a contributor agent opened it (`flags:no_stage:review_changes`), not Agents are working it. On a repository whose auto-merge is off, its Activity monitor narration names the author as the next mover instead of the hive.
- An owner-authored pull request whose `requires_human` question has the author's own recorded approval decision is **Waiting on another item** (`wait:review_second_approver`): GitHub refuses the author's own approval, so another trusted account's Approve review or `/hive approve` reply lifts the hold. After three days without one it is **Decide** again. A `needs-human` fork pull request the hive once declined to re-home, whose fork now allows maintainer edits, is **Agents are working it** (`wait:fork_rehome_takeover`): the hive supersedes it with its own pull request. It stays a person's turn while the hive would refuse that takeover, such as a review that hands the head to a person ([#25370](https://github.com/hivecommons/hive/issues/25370), [#25366](https://github.com/hivecommons/hive/issues/25366)). A `ready-for-review` or `decision-needed` gate that the stage record attributes to the hive itself does not refuse the takeover; the same gate applied by a person, or one the record cannot attribute to the hive, still keeps the item on a person's turn. The hive's own gate still parks the row while the engine takes the fork over through it (the ownership pass reads the hold-class label before the fork-rehome wait), so the item reads **Decide** until the takeover's copy pull request closes the original.
- The **Agents are working it** row of the Hive has it tile carries `waits` sub-rows that say what each pull request in it waits on, read from its `card_reason_code`: **Not staged yet** (`flags:no_stage:new`, `flags:no_stage:open`), **Waiting for a hive review** (`stage:050:review`, `stage:060:review`), **Waiting on checks** (the same review rows when a required check has not reported, is pending or is failing, from the row's required-check facts or its merge verdict), **The hive is fixing it** (070 fixing, 074 adopted, a takeover, including a fork the hive supersedes (`wait:fork_rehome_takeover`), the adjudicator, the hive's own blocked PR) and **An agent holds it** (claims; issues land here). Each sub-row has its count and `oldest_wait_seconds` (since the stage record's entry, else the pull request's creation when it has no stage, else its last update). While reviewer autoscale is on, the review sub-row carries `reviewers`: `current`, `max`, `target`, `at_max`, `backlog` and `oldest_wait` from the reviewer autoscaler. At max with a long oldest wait is the sign to raise the reviewer max; a big count with a short oldest wait is a fresh wave, such as dependency-bot PRs, and needs nothing ([#22710](https://github.com/hivecommons/hive/issues/22710)). Display only: the band, its count and every tile are unchanged.
- A `stage/090-ready-for-human-merge` pull request that nothing made your turn is placed by its merge state. When GitHub reports it not mergeable for a cause its author fixes (a conflict, or a red check the base branch is known to require) it is **Author to update the PR** (`stage:090:not_mergeable`). When its merge verdict or GitHub's mergeability was not read on this refresh (no verdict, an `unknown` one, or mergeability unknown, for example while GitHub reads fail on a secondary rate limit or after a restart) it is **Other reason** (`stage:090:merge_state_unread`), not No rule matched: nothing yet says whether a person merges it or its author updates it first, and the next refresh that reads it places it. In a repository whose auto-merge is off such a pull request stays **Merge by hand**, because an unknown verdict there is a hand merge too. A 090 pull request whose merge state was read and whose only blocker is CI still pending (`blocked — CI pending`, for example after a restart) is **Other reason** (`stage:090:ci_pending`), not No rule matched: there is nothing to fix and the next refresh places it when the checks report; in a repository whose auto-merge is off that verdict is a hand merge too ([#22582](https://github.com/hivecommons/hive/issues/22582)). Only a 090 pull request whose merge state was read and that no rule explains is No rule matched ([#22405](https://github.com/hivecommons/hive/issues/22405)).
- The card's Needs a person tile can be larger than the inbox. It also counts items the hive holds for a person that the inbox does not list yet, for example an issue `needs-triage` keeps away from agents, or one several merged pull requests have not settled. The status block counts them as `your_turn_not_in_inbox`.
- A pull request or issue in a repository paused from the dashboard that would otherwise be No rule matched is **Human placed on hold** (`wait:repo_paused`): the hive writes nothing to a paused repository, so a stage label there can outlive what it was waiting for. A row that already has another band keeps it ([#27846](https://github.com/hivecommons/hive/issues/27846)).
- **No rule matched (hive bug)** (key `unexplained`) means no rule explains what happens next for the item. It is a hive bug and should be 0; report it. It counts in Needs a person only so a person sees it, and the legend lists it after the Needs a person total. It differs from **Other reason**, where a person is needed for a known reason that has no band of its own.
- Issues the contributor queue holds back are placed by the reason it gave on the last status refresh, so a brand-new issue is placed by its labels for one refresh.
- The status payload carries the block as `overview_card` (band specs, groups, tiles with their breakdowns, the remainder and the not-in-inbox count), and each row carries `card_band`, `card_group` and `card_reason_code`. The exports and the `issues_by_band` / `prs_by_band` MCP tools add `card_reason`, a sentence in plain words, and accept `card_band` and `card_group` filters; an export's `card_remainder` is 0 when it filters rows. The Needs a person rows' band keys are `inspect`, `decide`, `approve`, `merge-by-hand`, `review`, `triage`, `admit`, `your-turn-other`, `check-finished` (issues only), `to-close` and `unexplained`; `card_group=your-turn` returns all of them. The old `card_band=your-turn` filter still works and returns what it did before the split: the action rows, every Needs a person row except `to-close` and `unexplained` (so it includes `check-finished`). It can be combined with other `card_band` values. The trend history samples each tile as `overviewCard*`.
- An issue the contributor queue withholds because several pull requests have not settled it (Check if finished, reason code `verdict:issue_churn`) names those pull requests. Its `card_reason` lists their numbers, merged first, then closed without merging, at most five per list before "and N more", for example "3 PRs merged (#1236, #1240, #1251) and it is still open; close it if it is done, or add hive: churn-triaged to give it back to agents." A pull request in another repository is written `owner/repo#N`. The issue export and `issues_by_band` add `card_churn_prs`, every one of them with `repo`, `number`, `state` (`merged`, or `closed` for closed without merging) and `url`, plus `title` and `merged_at` when the merged ledger lists that merge; it is empty on every other row. The status row carries the same list with `repo`, `number` and `state` only, and only on such a row, so the frames stay small, and the repository card folds the pull requests under the issue pill as links ("PRs on this issue: 2 merged, 1 closed unmerged"). The list comes from the claim ledger's churn history the guard already keeps (pull requests stay in it for 14 days after a scan last saw them); titles and merge times come from the merged ledger the server already holds, so nothing calls GitHub. A closed-unmerged pull request has no title or date: nothing the server keeps records them. Nothing about the band, the inbox or any decision changes.

**What it is good for.** Look here first each day. A growing Actionable now (Hive has it with the card) means Hive has work to do. A growing Your turn means people are the bottleneck; with the card, the **Needs a person** legend and its tile's ⓘ break down what they must do. Click an equation tile to filter Projects to the items it counts, or the separate **Your turn** tile to open the activity monitor's Your turn list. Then add the missing decision, remove a stale label, or close finished issues.

**Example.** Without the card, the tile reads `10 = 2 actionable + 1 your turn + 7 outside`. Hive can work on 2 issues. One waits on you. Seven were kept out by your filters. Hover the ⓘ mark on Outside to see that 2 are bot dependency dashboards. Those are expected and need no action.

**When it appears.** Always. The Overview section cannot be hidden.

**Settings that change it.**

- `dashboard.issue_bands.waiting_labels` and `dashboard.issue_bands.done_labels` decide which labels put issues in "Parked" and "Confirm & close".
- `dashboard.issue_bands.stale_days` decides when an item counts as having had no activity for too long.
- `project.issue_filter.require_labels`, `project.issue_filter.hard_suppress_labels`, `project.issue_filter.reporter_trust` and `governor.labels.exempt` decide what counts as Outside. Change them in **Settings → Labels**.
- The chart type and trend window are saved in your browser only.
- `HIVE_COVERAGE_BADGE_URL` turns on the Test coverage tile by giving Hive the coverage badge that the quality agent already reads.

## Governor

How busy Hive thinks your projects are right now, and how often it wakes its workers as a result.

**What it tells you.** The Governor is the part of Hive that decides how often each worker runs. A worker is one of Hive's AI agents. This section shows the Governor's current mode, the work it is counting, its budget, and its schedule for each worker.

**How the numbers are worked out.**

- The **mode** is one of idle, quiet, busy or surge. Each mode runs workers more often than the one before it.
- The Governor picks a mode by comparing the amount of actionable work with three thresholds. Actionable work is work Hive could do now, with nothing waiting on a person.
- The **actionable issues** and **actionable PRs** tiles use the status's actionable count (`actionableNow`), the same count as the Overview's Actionable now tile when the server sends no Overview card. With the card that tile is Hive has it and counts only what the hive moves on its own, so it can be smaller.
- The **hold** list names every held item. Held means someone parked it with a hold label.
- The compact strip at the top of the Agents view and the Governor grid also show **running** — how many workers are mid-round right now, and the fleet's estimated spend, which rotates through four windows every ~4 seconds: `3 · $1.20 this hour` → `$9.80 today` → `$41 this week` → `$130 this month`. The worker count stays fixed; only the amount and window phrase crossfade, the tile reserves the width of its widest phrase so nothing shifts or wraps, the rotation pauses while you hover (the hover lists all four values) or while the tab is hidden, and it swaps instantly when your system asks for reduced motion. The hour figure is the rise in the cumulative estimate since the top of the hour; today / this week / this month are the cost ledger summed from 00:00 UTC today, Monday 00:00 UTC (ISO week) and the 1st of the month 00:00 UTC, plus the rise since the ledger's last reading. `$–` means the hive has not yet taken a reading for that window.
- The **cadence table** shows, for each worker, how often it runs in each mode. Continuous means it runs again as soon as it finishes.
- The **budget** shows how much of the AI spending allowance for the current period has been used.
- The **next kick** estimate follows the eval tick, which is longer while GitHub webhooks are trusted (`/api/status.webhooks.mode` reads `webhook`) and drops back to `governor.eval_interval_s` when they degrade (`polling`). How that decision is made is in [webhooks.md](../webhooks.md#fallback-when-webhooks-degrade).

**What it is good for.** Check it when Hive seems too slow or too busy. If the mode stays idle while work piles up, check the thresholds. If one worker never runs, check its row in the cadence table.

**Example.** The mode reads `busy` and the gauge shows 12 actionable items. The busy threshold is 10 and the surge threshold is 20. Hive will run its workers at the busy pace until the count drops below 10.

**When it appears.** At autonomy level L2 and above. The autonomy level is how much Hive may do on its own, from L1 to L6.

**Settings that change it.**

- The ⚙️ button opens the Governor settings: workers, thresholds, budget, notifications and health checks.
- The mode thresholds live in `governor.modes`. Choosing an autonomy level writes default thresholds there.
- The budget lives in `governor.budget`.

## PRs by model

Which AI models wrote the pull requests Hive opened, how well each model's work landed, and how the models rank against each other.

**What it tells you.** This part of the Governor section compares the AI models your workers use. It shows how many pull requests each model wrote, how they ended, and a rank that favours models with a long, clean record over models with a short, lucky one.

**How the numbers are worked out.**

- Each row is one model. Model ids are normalised so one model gets one row: a provider prefix (`openai-codex/gpt-6.1-sol`), a `:variant` suffix (`gpt-5.6-sol:high`) and a dash between version digits (`claude-opus-5-5`) are folded into `gpt-6.1-sol`, `gpt-5.6-sol` and `claude-opus-5.5`. The backends that drove the model appear as chips under its name; hover the row to see the raw ids and how many pull requests each contributed.
- The row's tooltip also splits the model by backend and by effort, the reasoning effort recorded with the PR's author in the hive's audit log, or in the PR's `-- hive:` signature line when the log has no record (`effort=high`; **unknown** when neither has one). Each backend line and each effort line shows its pull requests (merged, open, closed without merging), how many merged first pass, and the average review rounds and fix attempts of its merged pull requests, so you can see whether one harness or effort level needed more fixing. The API returns these as the extra fields on `sources[]` and as `efforts[]` on each model.
- The bar splits a model's pull requests into merged, still open, and closed without merging.
- A closed pull request that another pull request in the same repository carries forward with `Supersedes #N` is **moved**, not closed: the original and its replacement count as one pull request, credited to the original's model and contributor with the replacement's outcome (a chain A → B → C takes C's). A merged chain is never first pass, and its time to merge runs from the original opening. The replacement is not counted as a pull request of its own model. A replacement that is a new implementation says `Replaces #N` instead, and both are then counted on their own.
- Hover a row to see why its closed pull requests were closed: **superseded** (it carries the `hive/superseded` label, or another pull request says `Supersedes #N` for it, but that replacement is not in view), **duplicate** (it has a `duplicate` label), or **other** (abandoned or rejected). Only **other** says something about the model. The three always add up to the closed count; the row also lists how many were **moved**, which are not in it. The API returns them as `closed_unmerged_reasons` (with `moved`) on each bucket of `/api/governor/pr-models`.
- **Merged** is the number of merged pull requests in the window.
- **1st pass** is the share of merged pull requests that merged without a review-requested fix round and without a commit written after it was ready for review. Work done while it was a draft, merges from the base branch and the changelog commits of github-actions do not count.
- **PR runs** is the share of recorded task runs (from the contributor run log) that ended with a verified pull request.
- **Fail** is the share of recorded task runs that failed: crashed, timed out, or exited non-zero.
- **No ship** is the share of recorded task runs that completed but opened no pull request.
- **Runs** is the number of recorded task runs the three run columns rest on; a dash means none were recorded.
- **Rank** orders models by a score that combines those columns and penalises small samples: `score = Wilson 95% lower bound(1st-pass merged ÷ merged) × (1 − Wilson 95% upper bound of Fail) × (1 − Wilson 95% upper bound of No ship)`. The Wilson lower bound is the pessimistic end of the confidence interval for the first-pass rate, so 5 of 5 (lower bound 0.57) scores below 21 of 22 (0.78) and well below 203 of 313 (0.60 after the bound, but with no failures). The run factors are pessimistic the same way: 0 failures in 3 runs gives a factor of 0.44, while 2 failures in 100 runs gives 0.93, so a few clean runs cannot lift a model above one with a long record. A model with no recorded runs keeps its first-pass bound as the score.
- A model gets a rank only after it has at least 5 merged pull requests in the window (and, when an operator sets one, a minimum number of runs). With fewer, the sample is too small to compare and the row is listed without a rank.
- **split by effort** gives each model and reasoning effort its own row (`claude-opus-5.5` with a `high` chip, and again with `medium`), for every backend. Each row has its own numbers and its own rank under the same minimum sample, and its run columns count only the runs recorded at that effort. Effort values are shown exactly as recorded; **unknown** means none was recorded. The choice is remembered in your browser. The API returns each pair's rank and figures as `effectiveness` on each entry of `efforts[]`.
- Rows whose pull requests carry no model id are shown last, muted, as **unattributed**. They are counted but never ranked.
- You can show the last 7 days, the last 30 days, or all time. You can sort by rank or by count.
- You can also sort by a column: click a column name in the table header (Model, Merged, 1st pass, PR runs, Fail, No ship, or PRs · share). The first click puts the highest values first (Model sorts A to Z); clicking it again reverses the order. A ▾ or ▴ marks the column in use. When you sort by PR runs, Fail or No ship, rows with no recorded runs (a dash in those columns) go last, whichever way the column runs. Unattributed rows always go last. Choosing rank or count again ends the column sort.
- The rework table under the model rows follows **split by effort**, showing per-effort rework when enabled, and marks rows without a rank as **unranked**. It sorts by any column: click a header, and click it again to reverse. It keeps its own sort, separate from the controls for the model rows, and the choice is remembered in your browser. Review rounds and fix attempts sort by the average, then the worst value. Rows with sample 0 show — for first pass and the averages and stay last in either direction.
- Hover a row to see where its pull requests went and how its work is trending. **By repository** lists each repository (`owner/repo`, so a short configured name and the full name count as one), with its pull requests, merged count, first-pass rate and average fix attempts. **Weekly trend** lists one line per week (weeks start Monday, UTC, by the date the pull request was opened), oldest first, with the same figures; weeks with no pull requests are left out. The weekly lines appear for the 30-day and all-time views only, since 7 days is a single week. First-pass rate and fix attempts count merged pull requests only, as the row does. The API returns these as `repos[]` and `weeks[]` on each bucket of `GET /api/governor/pr-models`.

**What it is good for.** Use it when choosing which model a worker should use. A model with a low first-pass rate or a high failure rate costs more review and retry time; the rank already weighs both.

**Example.** Model A has 40 merged pull requests, 28 of them first pass, and 2 failed runs out of 100. Model B has 5 merged pull requests, all first pass, and 51 failed runs out of 100. A scores about 0.51 and B about 0.22, so A ranks higher even though B shows 100% first pass.

**When it appears.** Inside the Governor section, so at autonomy level L2 and above.

**Settings that change it.** Settings > Dashboard > **Model effectiveness rank** sets the minimum sample: minimum merged pull requests (`dashboard.effective_models.min_merged_prs`, default 5) and minimum runs (`dashboard.effective_models.min_runs`, default 0, no minimum). A saved value of 0 falls back to `HIVE_CONTRIBUTE_EFFECTIVE_MODELS_MIN_PRS` and `HIVE_CONTRIBUTE_EFFECTIVE_MODELS_MIN_RUNS`. Hive-agent pull requests never have contributor runs, so a minimum number of runs leaves their rows unranked. The same minimums apply to Operations > Most effective models.

## Advisory

Reports, advice and suggestions Hive has written about your projects and about how it is running.

**What it tells you.** This section groups five smaller sections: Advisory Digest, Hive Advice, Fleet Report Preview, Ready to level up? and Lifecycle Timeline. Each has its own entry below.

**How the numbers are worked out.** This section has no numbers of its own. Its collapsed summary repeats a count from one of the sections inside it.

**What it is good for.** Open it about once a week to read what Hive suggests. Collapse it when you do not need it.

**Example.** The collapsed title reads `2 advice items this week`. Open it and read Hive Advice first.

**When it appears.** At autonomy level L2 and above. The autonomy level is how much Hive may do on its own, from L1 to L6. Some sections inside it hide themselves when they are empty.

**Settings that change it.** Settings under `governor.advisory` change how often the findings are refreshed.

## Advisory Digest

The open findings Hive's workers have written down, such as bugs, ideas and advice, grouped by who wrote them.

**What it tells you.** Hive's workers record what they notice as findings. A worker is one of Hive's AI agents. The digest lists every open finding of type advisory, bug or feature.

**How the numbers are worked out.**

- The total is the number of open findings.
- Each worker's count is the number of open findings it wrote.
- Internal notes, such as tasks and decisions, are left out on purpose.

**What it is good for.** Read it to see problems your workers noticed but did not fix. Turn useful findings into issues, and close findings that no longer apply.

**Example.** The digest shows 3 findings from the scanner. One says a test is flaky. You open an issue for it.

**When it appears.** Inside Advisory, so at autonomy level L2 and above. When there are no findings it says so.

**Settings that change it.** Settings under `governor.advisory` change how often findings are refreshed and when old ones are marked stale. See the [Advisory digest guide](../advisory.md).

## Hive Advice

A few things Hive recommends you do to keep work moving on your projects, picked once a week.

**What it tells you.** Hive checks its own counters and your open work, then lists a few concrete steps. Hive keeps the same list for a week so it does not jump around, and picks a new one sooner if its mode changes. The numbers inside it update every few minutes.

**How the numbers are worked out.**

- Some rules depend on the Governor's mode, such as "give idle workers a schedule".
- Other rules read the Overview's bands. A band is a display group named after what an item needs next.
- For example, Hive advises clearing blocked pull requests when they pass a set share of all open pull requests.
- Two count tiles show the Governor's count and the Overview chart's count. They can differ, because the chart includes items that wait on a person.

**What it is good for.** Work through it once a week. Each recommendation lists the first few items it is about and links to the full list.

**Example.** The advice says "41 of 70 blocked pull requests fail one check — fix the check first". Fixing that check unblocks most of them.

**When it appears.** Inside Advisory, so at autonomy level L2 and above. It is hidden when there is nothing to recommend.

**Settings that change it.** The thresholds under `governor.advisory` change when each rule fires. See [Owner advice](../advisory.md#owner-advice).

## Fleet Report Preview

Problems Hive has noticed in itself that it would report to the Hive maintainers, and problems that have since gone away.

**What it tells you.** Hive can report its own faults to the people who build Hive. This section shows what it would report, and which earlier problems have cleared.

**How the numbers are worked out.**

- Each report row names the problem, how serious it is, and how often it happened.
- A recovered row means the problem stopped. It carries no details.
- The badge says "dry-run preview" when Hive is only showing reports, not sending them.

**What it is good for.** Read it before you allow Hive to send reports, so you know exactly what would leave your hive.

**Example.** One row says a check failed 5 times in an hour. A day later it shows as recovered.

**When it appears.** Inside Advisory, so at autonomy level L2 and above. It is hidden when there are no reports and no recoveries.

**Settings that change it.** `governor.fleet_report.file_upstream` decides whether reports are sent. The default, `false`, only previews them. See [Fleet self-reporting](../fleet-report.md).

## Ready to level up?

Whether Hive thinks you could safely let it do more on its own, and what still has to be true first.

**What it tells you.** Hive's autonomy level is how much it may do on its own, from L1 (watch only) to L6 (works and merges on its own). Hive calls it the ACMM level. This section says whether to move up a level or stay.

**How the numbers are worked out.**

- Hive compares live signals, such as how often its pull requests merge cleanly, with the conditions for the next level.
- Met conditions get a tick. Unmet conditions say what is missing.
- Each repository can show its own suggested level. You can pin a repository so it keeps its level.

**What it is good for.** Check it when you are thinking about giving Hive more freedom. Fix the unmet conditions first.

**Example.** It says "stay at L4" because only 60% of pull requests merged without rework. The next level needs 80%.

**When it appears.** Inside Advisory, so at autonomy level L2 and above. It is hidden when there is no recommendation yet.

**Settings that change it.** The current autonomy level and the per-repository pins change it. See the [level-up advisor guide](../acmm-advisor.md).

## Lifecycle Timeline

A timeline of recent pull requests, from when they were opened to when they were merged or got stuck.

**What it tells you.** Each row follows one piece of work through its steps. The tiles above count how many are in flight, merged or blocked.

**How the numbers are worked out.**

- **In flight** counts pull requests still moving. **Merged** counts those that landed. **Blocked** counts those that stopped.
- The section shows up to 50 rows at first. Use "Expand more" to see older rows.
- Rows with no events are left out.

**What it is good for.** Use it to see where work gets stuck. A long gap before review means reviews are slow.

**Example.** A row shows a pull request opened 3 hours ago, reviewed after 2 hours, and still waiting for checks.

**When it appears.** Inside Advisory, so at autonomy level L2 and above. With no recent events it says so instead of hiding.

**Settings that change it.** No settings change this section.

## Throughput

How many pull requests were opened, merged and closed over a chosen time window, and who did the work.

**What it tells you.** It shows the flow of pull requests and issues through your projects. It splits the work between Hive, people and other bots.

**How the numbers are worked out.**

- **Opened** counts pull requests Hive's workers created. **Merged** counts pull requests seen merging. **Closed** counts pull requests closed without merging.
- **Time to merge** shows the middle value and the slowest 10% of merges.
- **Hive vs human** is Hive's share of the work, leaving out work with no known author.
- The default window is 24 hours. You can choose from 1 hour up to all time, and filter by repository.
- **Measured: overlapping and solo pull requests** compares the pull requests merged in the last 14 days that changed the same code as another open one with the rest: pushed commits (heads) per pull request, sibling rebases (new heads after one changing the same lines merged), and minutes from the first head to the merge. It follows the repository filter, not the window.

**Flow.** The first card shows what the hive produces, works on and merges, against targets you can set, and says when the producers should run more or less often. It also says how far the running build is behind its target and, when merged fixes are not deployed, offers the **Request upgrade** button; while the base branch is red it offers the **Start a fix** button beside that sentence instead ([#28743](https://github.com/hivecommons/hive/issues/28743)). Its **Your turn** list says what waits for you and what the adjudicator recommends. See [The Flow panel](../flow-panel.md).

**Where the work went.** The next card follows the issues opened in a chosen time to where each stands now. On the left is who opened them: each agent role, Hive's own self-reports, maintainers, outside contributors. On the right is what became of them: merged, still in flight, held in review, stuck on red CI, in need of a person, or closed without a merge and why. Every issue is counted once, so both sides add up to the same total.

![Where the work went, with made-up numbers](../images/throughput/where-the-work-went.png)

- **Day**, **Week** and **Month** end when Hive last read the issue record, which the caption states. **Custom** takes a from and a to date, both included, in UTC, up to 180 days.
- **All repos** opens a list to pick one or several repositories.
- **Everyone** opens a list to pick one or several people, agent roles, the hive itself or **End users** (everybody tagged that way in Customers; their logins are not listed). The chart then shows the issues they filed, worked on or merged, and you can switch each of the three off. Worked on means that they opened a pull request for the issue. The hive has kept these names since 14 days before this version first ran, and the card says so when you look further back.
- **All RFCs** opens a list to follow one RFC. The chart then shows every issue that is a sub-issue of it, directly or through other issues. An issue that was split has a band of its own, and its parts are counted beside it. Hive uses GitHub's sub-issue link, the parent marker in an issue that Hive split, and its own record of splits. An issue that only mentions the RFC is not counted. **Show the whole RFC** widens the time to all of its issues, up to 180 days.

![The chart for two people, with made-up numbers](../images/throughput/where-the-work-went-people.png)

- **By stage** shows the same issues moving from Open to Merged, and how many stopped at each step.
- Click a source on the left to follow only its issues. The box over the chart says what you follow; the chart itself stays where it is. Click any other band to list its issues with their age and state, and to show the open ones in the Activity monitor. Click again, or press Escape, to let go.
- **Compare** adds the change against the period before. The earlier issues are read as they stood at the same age, because a week-old issue has had more time to merge than a new one. Hive does not know what an open issue waited for back then, so the open bands show no change of their own.
- **Copy link** copies the address of the chart with its filters. **Download SVG** saves the picture with counts and category names only: it counts repositories and people and names neither them nor the RFC.
- Up to five issues are listed instead of drawn. On a narrow screen the same numbers are a list of bars, and **Show as a table** lists them all.

The chart is drawn from records on disk, so it is there right after a restart. The card says so when those records do not reach back to the start of the chosen time. Hive reads the issue record from GitHub once an hour, with up to 42 days of history the first time. On a very busy repository one read does not reach that far, so Hive goes on in the background, a few pages every 5 minutes. Older records may not say who filed an issue or why it closed: those issues have bands of their own until the background read has completed them. The link from an issue to its pull requests and stages is kept from 14 days before the first reading on.

**Which model did the work, and what became of it.** The next card follows pull requests instead of issues, for the same time and repositories. From left to right: who opened it (an agent role, a worker, a person), which model wrote it, whether it needed rework, and where it stands now. **Reworked** means that a review asked for changes or that somebody pushed a fix after it opened.

![Which model did the work, with made-up numbers](../images/throughput/flow-models.png)

- Click a band to follow it through the chart. The box above the chart then says how its pull requests spread over the other columns, for example how many of one model's merged without rework.
- The card says for how many pull requests the model and the role are known. The others stay in the chart as **Model not known** and **Workers, role not named**. Work from local sessions has no known model until Hive records it.
- **Closed without a merge** can mean given up or turned down. Hive does not record which.

**Where the time goes.** The hours that claimed issues and open pull requests spent at each stage, and what came next. The widest band is the slowest stage. Click it to read how long one stay there usually is. The time an issue waits before somebody claims it is left out, because it would hide everything else.

![Where the time goes, with made-up numbers](../images/throughput/flow-stage-time.png)

**What came back.** Every time a pull request fell back to an earlier stage or into a fix: from where, to where, and whether that pull request had come back before.

![What came back, with made-up numbers](../images/throughput/flow-returns.png)

- Hive keeps every stage change since the version that added these charts, for `dashboard.work_flow.stage_history_days` (90 by default). From before that it has only the last 8 of each item that was still in the pipeline. The card says so, because the numbers for that time are too low.
- Hive has one stage for running checks and for waiting for a reviewer, so the chart cannot tell the two apart.
- An item that had not moved for 31 days before the chosen time is not in either chart. Look for those in the Activity monitor.

**How work ended without a merge.** Every issue and pull request that closed in the chosen time without a merge: how far it got, whether a worker had given up on it or Hive had taken it over, and why it ended. An issue closed as done without a pull request is not counted as lost.

![How work ended without a merge, with made-up numbers](../images/throughput/flow-exits.png)

- A pull request that somebody turned down shows as **No reason on record**, because GitHub has no reason for a closed pull request.
- An issue and its pull request are two items, so both can appear.

**When a person had to step in.** Every action of a person on an issue or pull request: where it stood, what the person did, and where it is now. It counts the buttons of this dashboard and merges under a person's account, and names nobody. Use it to see at which stage the hive needs people most.

![When a person had to step in, with made-up numbers](../images/throughput/flow-people.png)

- Hive does not keep what it had asked, so a security question and a simple choice cannot be told apart. **Cleared a security alert** counts only alerts that somebody confirmed as safe here.
- Reviews and comments on GitHub are not counted.
- Steps the hive took by itself, such as a question it decided on its own, are not a person stepping in and are not counted.
- Hive keeps the newest 20 actions of each item, so an item people acted on more often than that is undercounted. The card says so.

**Where the CI minutes go.** With [Buzzsaw](../buzzsaw-panel.md) enabled, the last card shows the CI minutes of the last 24 hours by workflow and job, and how many went to jobs that were cancelled. Other tools can add charts in the same way, see [Flow chart format](../flow-chart-format.md). The filters above do not change these charts, and each says when its numbers were read.

![Where the CI minutes go, with made-up numbers](../images/throughput/flow-ci-minutes.png)

**What it is good for.** Watch it over a week. If merged stays well below opened, work is piling up in review.

**Example.** In 24 hours, 12 pull requests opened and 9 merged. The median time to merge is 2 hours. Review is keeping up.

**When it appears.** Always. On v5 and v6 it is a top-level section of its own.

**While the hive starts.** The section is there as soon as the page is. Until the hive answers it shows the last pull request counts this browser had for the same window, repository and role, marked *as of* with their time, if they are at most a week old. Without any it says that the counts are being read. The other cards come one by one, each with its own message when its data is late, and the section on screen does not wait behind the page's other requests ([#28340](https://github.com/hivecommons/hive/issues/28340)).

**Settings that change it.** The window, repository and role controls are in the section. `dashboard.work_flow.windows_h` sets the windows the **Where the work went** card offers. How far back data goes depends on how long the audit log keeps events. See [Throughput](../dashboard.md#throughput).

## Tokens

How much text the AI models read and wrote for Hive recently, broken down by model and by worker.

**What it tells you.** AI models are billed by tokens, which are small pieces of text. This section shows how many tokens Hive used and who used them.

**How the numbers are worked out.**

- The section adds up tokens from every recorded session in the window, which is 24 hours by default.
- It splits them into input, output and cached tokens, and by model and worker.
- The burn rate is tokens per hour.

**What it is good for.** Look here when costs jump. A worker with a much higher burn than the others may be stuck in a loop.

**Example.** The section shows 2 million tokens in 24 hours, and one worker used half of them. You check that worker's recent runs.

**When it appears.** At autonomy level L3 and above. The autonomy level is how much Hive may do on its own, from L1 to L6.

**Settings that change it.** No settings change this section. Which models and providers you configure changes what it can record. See [Token tracking](../token-tracking.md).

## Cost

What Hive's use of AI models would cost at public per-token list prices; an estimate, not a bill.

Read this as a **list-price estimate, not a bill**. Copilot and Claude subscription seats and self-hosted inference are not billed per token, so actual spend can be much lower.

### Read the cost card

1. Read **Estimated spend at list price — since <date> · tokens × public per-token price · not a bill**. This is the accumulated estimate for the recorded history.
2. Compare **Cost / closed issue** and **cost / merged PR**. Both divide that same estimate by a different count; do not add them together.
3. Check **counts as of <time>** before drawing conclusions. A stale or partial count means the denominator is incomplete, not that no work happened.
4. Choose a chart range to compare recent usage. **Spend in selected range** covers that window; it is not the all-history headline.
5. To investigate a jump, compare workers and models in **Tokens**, then inspect the worker's recent runs.

**Example.** If the estimate since the displayed date is $40 and the attributed count is 80 merged PRs for the same period, the tile is about $0.50 per PR. A monthly chart selection does not change that all-history division.

**When it appears.** Always.

**Settings that change it.** Configured models and their prices affect the estimate. Gateway credentials add the gateway's reported spending. See [Token tracking](../token-tracking.md).

### Headline, live summary and usage tables

The card keeps history even when the live token store resets. The “of which” line and usage tables cover only the current live summary; they need not equal the accumulated headline.

The headline date is the oldest per-day total the hive holds (or the oldest snapshot when there are none), so it does not creep forward as the 30-day ring evicts old snapshots; the merged-PR and closed-issue counts behind the two tiles are counted from that same instant. Hover the figure, the "est." badge or the **?** mark for the full explanation: Copilot and Claude subscription seats and self-hosted inference are not billed per token, so real spend can be far lower than the estimate.

Beneath it, **of which $X is in the live token summary since the last reset on <date>** says how much of the headline comes from the session files currently on disk. That summary starts over when the hive is rebuilt or its token store is cleared; spend recorded before each reset stays in the headline, which is why the two figures differ. (Older builds called this the "current lineage".)

The **usage by model** and **usage by sandbox** tables are built from the live token summary only (their window tag says so), so their totals match the "of which" line, not the headline.

**Wire-only rows.** With the wire usage ledger on (`tokens.wire_ledger.enabled`), an agent the proxy measured on the wire but whose transcript Hive cannot read shows in **usage by sandbox** and **cost per session** with the label **agent-level, no PR attribution**. Its spend is in the totals, but there is no per-message timing to tie it to a repo or pull request, so **cost by repo** lists it on a separate **wire-only** row rather than on a repo row or under **unattributed**, and **cost by work item** never places it on an issue or PR. On `/api/cost` these rows carry `measure_source: "wire"` and `pr_attribution: "none"`; agents with a transcript carry `pr_attribution: "inferred"`. See [Token tracking](../token-tracking.md#dashboard-and-api) and [ADR-0027](../adr/0027-hybrid-wire-and-transcript-cost-accounting.md#5-coverage-limits-stated-plainly).

When your AI gateway reports its own spending, that figure appears too.

### Chart ranges and controls

Choose a range, then use the **−/+ stepper** to change its size:

| Range | Initial window and bars | Stepper bounds |
| --- | --- | --- |
| **hourly** | Current clock hour and the 23 before it; one bar per hour (**24 h**). | 6–72 hours, in steps of 6. |
| **daily** | Last 14 calendar days including today; one bar per day (**14 d**). | 7–60 days, in steps of 7. |
| **weekly** | Current Monday→Sunday week and the four before it; one bar per week (**5 wk**). | 2–26 weeks, one at a time. |
| **monthly** | Current calendar month and the four before it; one bar per month (**5 mo**). | 2–24 months, one at a time. |
| **custom** | Your start/end; hour bars up to two days, day bars beyond. | No stepper; bounds are explicit. |

Boundaries follow your browser's clock. Daily labels use weekdays for seven or fewer days, then month/day. Weekly labels name the Monday; monthly labels name the month. Future portions of the current week/month are not recorded spend.

The chips are disabled at the bounds, work from the keyboard, and the chosen size is remembered per range in this browser. Custom has no stepper — its bounds are explicit.

**Spend in selected range** adds up the bars of that same window, and **run-rate** divides it by the part of the window that has elapsed so far — per hour for hourly bars, per day otherwise. Switching the range or stepping the window changes the chart and both figures together.

### Count freshness and API reference

**Cost / closed issue** and **cost / merged PR** (in that order, after the headline total) each divide the *same* headline total by one count — they are two views of one figure, not two costs to add, and the card says so under the tiles. Each label spells out the division (**total ÷ N PRs merged by hive since <date>**) and when the count was last confirmed (**counts as of <time>**).

With no cost or no count, they show a dash.

The merged and closed counts behind those two figures are kept by Hive itself: every `pull_request closed` (merged) and `issues closed` webhook event for the hive's own author adds one, and once an hour (`forgestate.CountsReconcileInterval`) the counts are re-read from GitHub search and overwritten so drift from missed events is corrected. Search is no longer queried on every 5-minute collection.

When the hourly check is rate-limited or fails, the last good counts stay in use. The label reads **counts stale since <time> (GitHub rate-limited)** and the tooltip gives the reason, even when no cached count exists.

Large Hives reconcile a few repositories per pass to stay within GitHub's search limit. While some are waiting, the label reads **partial: N of M repos counted**, rather than a dash or an unrelated fallback. The merged-by-Hive counter is used only when no attributed count has ever been produced.

| `/api/cost` field | Meaning |
| --- | --- |
| `count_stale_since` | When the current stale period began. |
| `count_updated_at` | Last successful count read. |
| `count_source` | `forgestate` or `search`. |
| `count_error` | Why the count could not be refreshed. |
| `count_partial` | The attributed count still covers only part of the repositories. |

### Accounting reference: resets and restored counters

**Headline history.** The accumulated estimate includes per-day totals older than the 30-day snapshot ring, plus positive increases of the recorded cumulative dollar estimate inside the ring. If the ring is the whole history, its first value is the opening balance. Resets do not subtract already recorded spending; the tooltip lists resets so spending on both sides can be understood.

The restore test omits an abnormally large increase only when it regains old ground: it must land at or below an earlier peak and close at least 80% of the gap to it (`COST_RESTORE_GAP_FRACTION`). A normal-sized increase counts, and a new high counts however large. “Abnormally large” means above both 20× the median ordinary increase and $500; with too little baseline data, no such size exclusion is made.

**Chart and per-day totals.** These use positive token increments, priced by model, rather than subtracting the first counter from the last. A counter can fall when sessions disappear or the token store resets; clamping a net decrease to zero would hide real work.

Restore-shaped chart steps use the same size threshold, with a gap allowance: an otherwise oversized step is retained if it fits within 20× average spend rate × elapsed gap. This protects real accrual across a sampling gap. The collector runs server-side, so simply not opening the dashboard does not cause a gap. A discarded step loses its tokens too; it cannot leave a day with huge tokens and $0.

Chart increments are spread over their accrual interval rather than charged only to the moment the scanner observes a transcript flush. This is an allocation of observed usage, not proof of exactly when each token was consumed.

**How tokens become dollars in the chart.** Each model's $/token comes from the newest snapshot that still lists that model, so a model that stopped running weeks ago is still priced when its historical tokens are summed. The headline uses recorded dollars directly. The two share an increase-based history model, not an assurance of identical values for different windows or pricing inputs.

### History retention and incomplete recording

**How far back the data goes.** The hive takes a cost snapshot every 5 minutes on its own (a server-side timer, not the browser — the history has no holes on days nobody opened the dashboard), keeps about 30 days of them, and folds each completed day (UTC) into a per-day total that is kept for about two years (`daily_rollup` on `/api/cost`, persisted in `/data/cost-daily-rollup.json`).

Bars inside the last 30 days are built from the snapshots; older bars use the per-day totals, so a wide weekly or monthly window still shows real spend. A bar that neither source reaches — earlier than the first recorded data point — is drawn as a dim hatched placeholder rather than a $0 bar, and the summary adds **history starts <date>** so you know where the real data begins.

The per-day totals start accruing the day the hive first runs this version, so on an upgraded hive they reach back only as far as the snapshots that were present then.

When the running agents' configured models have recorded no usage for more than 24 hours, a warning above the headline names those models and when they last recorded anything, and the run-rate is suffixed **(recording incomplete)** — the figures then reflect only the models still being recorded (`recording` on `/api/cost`).

## Hive News

A daily newspaper about your projects: what was finished, what is being worked on, why it matters, and every past day to read again.

**What it tells you.** A busy hive finishes more work in a day than a person can follow. This section reads like a newspaper, so you can catch up in a minute:

- **The top** says how much was finished, of what kind, and in how many projects.
- **The lead story and the highlights** are the biggest things that happened. One busy project cannot fill them.
- **A section for each kind of work**: changes you may need to act on, safety, new features, problems and fixes, guides and docs, tests and checks, upkeep, new versions, other work.
- **Project by project** lists every project with its stories, and names the projects without news.
- **Past editions** opens any earlier day by year, month and day.

Each story has a headline, a short summary, a line that says what this kind of work is for, and a list of the issues and pull requests behind it. A pull request is one proposed change to a project; it is *finished* when it is merged, which means it became part of the project.

**Two ways to read.** The switch at the top changes the view, and this browser remembers which one you picked.

- **Newspaper** is the front page described above, one day at a time.
- **Feed** is one long list of cards, newest first, across all days. Older cards load as you scroll, down to the oldest edition, where the list says it has ended. A story is one card. An item that is not part of a named story is a card of its own. What was finished or reported after the newest edition is already here, on top.

Going to another section and back, or a reload of the page, returns to the card you were at.
The Feed does not move by itself. New cards wait behind a bar that says, for example, **3 new**, until you click it. An item is not shown again as its own card right after a story told it. On a keyboard, Page Down and Page Up go from card to card, and Control+End leaves the list.

**How the numbers are worked out.**

- An edition covers 24 hours and comes out once a day, at 06:00 in the hive's time zone unless you change it. A few minutes pass first, so the last merges are counted. On the day the clocks change it covers 23 or 25 hours, so nothing is missed or told twice.
- *Finished* counts pull requests merged in that time. *Being worked on* counts open pull requests that changed in that time. *Reported* counts issues opened in that time that are still open.
- The figures come from the hive's own records, the same ones the Hive activity monitor uses. Every item is in exactly one story. The hive groups the work in this order:
  1. Issues and pull requests of one project linked to the same issue are one story, whatever kind of work each is.
  2. Then, within a project and a kind of work, two or more items with the same label. Labels that only say where an item is in review, or how big it is, do not count.
  3. Then two or more merged pull requests that changed files in the same folder. The hive reads which files a merged pull request changed once, from the code host, while an edition is collected, and keeps the top folders with the merge; opening the page asks the code host for nothing. A code host that cannot list the files is grouped by labels and titles only.
  4. Then the words three or more titles share.
- The hive's model can write the words of a story: its headline, its summary and its why-it-matters line are written again from the items behind it. The model never decides what a story covers, which items are in it, or any figure; a reply that names an item, a number or a repository the story does not hold is thrown away, and the story keeps the plain words the hive wrote itself. Such a story is marked **written by an AI model** in the Newspaper and in the Feed, and the model works to a token budget the owner sets for each day (`dashboard.news.model_daily_tokens`).
- The page does not say that something got better, faster or worse. Nothing here measures that, and such a claim needs a source you can check. A comparison the model writes is kept only when the story records the measurement it rests on, shown as the **How we know** line.
- A change that three or more projects got with the same title is told as one story.
- The line under the date says how many items the edition was made from, when, and which hours it covers.
- An edition is never changed after it is out. If the newest file is damaged, the page opens the one before it, and the list of past editions says which day cannot be read. If the hive was off when one was due, it makes the missed days when it is back, up to 7. Those leave out what was still open, because that was not recorded, and say so.

**A time of your own.** Pick the last 6 hours, the last 24 hours, the last 7 days, or a from and a to date. The page shows an edition for that time, marked **On demand**. It is made for you: it is not added to the past editions and changes none of them. If the time starts before the oldest merge the hive has on record, the page says so.

**Pictures.** While preparing an edition for publication, the hive can keep one picture per story from its issues or pull requests. It reads their descriptions from GitHub and downloads eligible attachments over HTTPS from GitHub's attachment and storage hosts without sending credentials with the download. It accepts PNG, JPEG, GIF and WebP files within the owner's limits and saves copies alongside the edition.

The Newspaper and Feed load those copies from the hive. An on-demand edition can reuse saved pictures from matching items. Opening any of these views makes no request to GitHub for pictures. Stories without a saved attachment, including stories in older editions, still have a drawing made from the project's initials, a sign for the kind of work, and a small bar showing how much is finished, being worked on and reported. Section headings use the same signs. A before and after chart appears with a **How we know** line only when the story records both values and their source.

**Pictures made by a machine.** The owner can also turn on pictures made by an image model, off by default because it sends story text to a model. While it is on, a public story that has no saved attachment can get an illustration made from its headline and summary. A story from a project that is not known to be public is never sent, and neither are customer records or meetings, which are never part of an edition. Every such picture is labelled **Picture made by a machine**, with the model that made it, next to the picture and in the words a screen reader reads. The owner sets a spending limit per edition; when the limit is reached, or a picture cannot be made, the story keeps its drawing and the edition still comes out on time. A made picture is stored with its edition and is never made again, and turning the setting off stops new pictures while published editions keep theirs.

**Private projects.** A story from a project that is not known to be public is marked **🔒 private**. Such a story never mixes in public projects, and every edition records which projects it used. A picture from a private project can be collected only for a private story. Saved copies are available to the same dashboard readers as the editions that list them. While preparing an edition, the hive can ask the code host which files a merged pull request changed and, on GitHub, read issue and pull request descriptions and download attachments as described above. The model that writes the words of the stories is the hive's meetings model, and the titles it is given come from public projects only: a private story keeps the plain words the hive wrote itself, unless the owner turns `dashboard.news.model_writes_private` on.

**Search.** One box above the Newspaper and the Feed reaches every stored edition, not just the day on the page. A story matches when every word of your query appears somewhere in it: the headline, the summary, the why-it-matters line, an item's title, its project or its number (`42` and `#42` both find item 42). Results are listed newest edition first, and each one opens the story inside its edition, in the Newspaper view. Work that is on the Feed but not yet in an edition is found once the next edition is out. An edition whose file cannot be read is skipped, not searched, so one damaged file cannot blank the memory.

**Narrow the results.** After a search, two lists let you keep only the stories of one **Project**, of one **Theme** (the kind of work, such as problems fixed), or both. They offer only projects and themes that occur in the stored editions, so a choice can still find nothing for the words you typed. **Clear project** and **Clear theme** each undo one choice and leave the other. The results change in place, and the edition or Feed below them is not reloaded.

**Start an RFC.** An RFC is a written proposal that people discuss before any code is written. Press **Start an RFC** on a story, or tick **Select** on several, also of different days, and press **Start an RFC from them** in the bar at the bottom. In the Feed, cards that tell a story have the same controls; a card about one item does not. The hive opens a draft with a title, the problem, what was already done, what is still open, a link to every issue and pull request, and the editions the stories came from. Read it, write your proposal, pick the repository and press **Publish**. Nothing is filed before that, and **Cancel** files nothing.

A story from a private project is left out when other people may be able to read the repository you picked, and the draft says so. It is kept when the repository is the story's own, or when the code host says the repository is private. The hive also refuses to file text that still names an issue or pull request from a story it left out.

You see these controls when you are signed in as the owner or with read-write access, and the owner has turned on `dashboard.sessions.publish`, the same setting that lets an Inception session publish. It is off by default. The RFC is filed by the hive with a note that says who asked, on every code host the hive supports.

**What it is good for.** Read it in the morning to see what changed while you were away, go back to a day to see when something was finished, or search the whole archive to find the day a change landed.

**When it appears.** From ACMM level 2, on the v6 line. Anyone who can open the dashboard can read it. Editions need the hive's data volume, because they are kept there under `/data/hive-news/`, one file per day. The hive does not remove old editions, so the folder grows by one file a day; delete the files of days you no longer need.

**Settings that change it.** The owner has a settings button on the section: on or off, publishing time, how many hours an edition covers, and whether highlights, themes and projects are shown. A save needs no restart. The same settings are `dashboard.news.enabled`, `publish_at`, `window_h`, `show_highlights`, `show_themes` and `show_projects`. The picture settings under `dashboard.news` default to five saved pictures per edition (`images_per_edition`), 2 MiB per picture (`image_max_mb`), and 256 MiB across all saved pictures (`images_total_mb`). Set `images_per_edition` to `-1` to turn off new picture downloads. The model settings are `model_daily_tokens`, the model's token budget for one day (default 20000; set it negative and every story keeps the plain words the hive wrote itself, and nothing is sent to any model), and `model_writes_private`, which lets the model write the words of private stories too (default false). The settings dialog also has a **Pictures made by an image model** fieldset: the switch, the model and the spending limit per edition, saved as `dashboard.news.image_model_enabled`, `image_model` and `image_model_spend_limit_usd` (the model is `gpt-image-1` unless you name another; the limit is $0.01 to $100, and one picture is estimated at $0.04). The gateway the image requests are routed to, `dashboard.news.image_model_gateway`, is set only in `hive.yaml`; the dialog shows which one is in use. While the news is off only the owner sees the section. See [`dashboard`](../operator-reference/runtime-and-quota.md) in the operator reference.
