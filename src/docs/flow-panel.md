# The Flow panel

The Flow panel is the first card of the dashboard's **Throughput** section.
It says whether work is flowing, and the one thing that matters now if it is not.
It works with nothing set, and nothing changes by itself until you switch on [Auto](#auto) ([#28692](https://github.com/hivecommons/hive/issues/28692)).

## What you see

- **Four numbers** in the order work goes, each with a line for the last 24 hours: **Producing** (issues opened in the last hour), **Open** (every open issue and change), **Working** (what the hive can move now) and **Merging** (changes merged in the last hour). Merging is coloured only when it is outside the target.
- Under **Open**, whether the queue grew: "▲ up 12 in the last hour". Its line has two sides: what came in (solid) and what left (dashed), per hour. The space between is orange while the queue grows and blue while it shrinks.
- **A track** under the four numbers, with dots on each step (see below).
- **One sentence** that says how things are, such as "On target. Nothing needs you." or "Review is the limit: 21 changes are in review, about 40 minutes each." When the limiting stage is measured, the sentence says how long a change usually takes there; when checks are the limit, it also says how a change's time in them divides between waiting for a runner and running, where Buzzsaw measures that, and otherwise how long a job waits for a runner. When the base branch is red and the hive knows the likely cause, the sentence names it: "Probably #123."
- Beside that sentence, and only for it, a button: **Start a fix**, shown while the base is red and no fix is under way ([#28743](https://github.com/hivecommons/hive/issues/28743)). It files or reuses the shared `[shared-ci]` tracking issue for the checks failing on the base, at most five checks a click, and kicks the agent that issue is routed to, the `ci-maintainer`. It never reverts or merges anything. It is the owner's: the endpoint refuses anybody else, and the button is hidden for one. A second click reuses the tracker the first filed; it files nothing twice. Which checks, since when and the fix under way are in Details.
- **How we know**: point at the sentence, or open Details, for the numbers behind it, the time they cover, the record they are from and when they were read.
- **Run producers less often** / **Run producers more often**, the advice's own button beside the sentence, only while the advice moves producers and no cool-down holds. One click applies the whole plan — every movable producer one step — and the sentence then says to wait for the effect. It is the owner's, like any change of how often a producer runs. What it did is in the change log in Details, and can be undone there. In **Auto** the button is not there: the hive applies the advice itself, and a note of what it did, with Undo in Details, stands in its place.
- **One switch**: **Off** says how things are and suggests nothing. It also turns off the auto-balancer, which uses the same setting. **Advise** also suggests what to change. **Auto** applies the advice itself, one step at a time, within bounds set in Details — and only while every watched repository runs at level 5 or 6; one held lower keeps the hive on Advise, and Details says so ([below](#auto)).
- **Request upgrade**, a button under the sentence, only when it is worth asking for one upgrade of the hive itself: the sentence names no other problem, merged fixes are not deployed, and the last upgrade is longer ago than the minimum interval. It asks the hive's own upgrade endpoint, and only the owner can press it.
- **Your turn**: what waits for you, with what the adjudicator recommends.
- **Producing opens into a list** of where producers work now, per repository. Click it again to close it. It is read-only: no switch, box or button in it changes a weight.
- **Details**, closed until you open it.

**Working is not Open.** Working is the middle number of the Throughput menu entry and the activity monitor's *Moving*: rows that are ready for a worker, claimed, in progress, in checks, in review or about to merge.
Open also has what is on hold, blocked, stuck or waiting for a person. It is the board pressure number, issues and changes together.
Working is counted by [the one rule](one-decision-rule.md)'s summary of the board; with the rule off there is no count, the number shows a dash, and the sentence and the advice hold rather than read none.

A "change" is a pull request or a merge request.
The panel reads the hive's own board and history, so it says the same on every [forge](forge-app-setup.md) and shows what the hive knows there.
The running build is about the hive itself, which is published in one place, so it does not depend on where the work is.

## Which sentence shows

The sentence names one problem, the first in this list that holds.

1. The base branch is failing its checks.
2. The hive has used up its requests to the forge. It goes on at 15:42Z.
3. The hive restarted less than 20 minutes ago, or is still reading the repositories.
4. An upgrade of the hive is being applied. It restarts when it lands, and the numbers settle within 20 minutes.
5. The one rule is off, so what is in work is not counted.
6. More items wait for you than the target allows.
7. Merges are under the target, and merging, review or checks hold the most work. The largest of the three is named. When the largest is work the hive itself calls ready that is not merging, the sentence says so: "Merging is the limit: 14 changes are approved but not merging."
8. There is too much in work.
9. There is too little in work.
10. Merges are under the target for another reason.
11. Merges are over the target.
12. On target. If a few items wait for you, it says how many.

The base branch counts as failing when a change in the primary repository fails only on checks that fail on the base too.
The hive does not know that on every forge. Where it does not, the sentence never shows.
The likely cause is the change that merged the commit the failing run settled at, read from the forge's own record of the commit; where the forge reports nothing for a commit, or no merged change carried it, the cause is left out and the sentence stops at the problem ([#28743](https://github.com/hivecommons/hive/issues/28743)).
The cause, the date and the fix are named as soon as the sweep has read them — the six hours the hive waits before it pauses new pull requests for a red main is a different clock, and it does not hold the sentence back.
Which checks fail on the base, since when the hive has seen one red, the likely cause and the fix under way are in Details; each part is left out where the hive does not know it, and the **Start a fix** button hides while a fix is under way — an open `[shared-ci]` tracking issue, a change labelled `fixes-main`, or the red-main fact's fix change.
While the sentence shows, Auto (step 3 of [#28692](https://github.com/hivecommons/hive/issues/28692)) holds its advice, as it does for every hold.

The forge request budget is what the forge allows the hive to ask in the current window; on GitHub it is the API rate limit ([#28747](https://github.com/hivecommons/hive/issues/28747)).
The sentence shows only when the budget is critical or nothing is left, and the advice holds until the window starts over — with no known end when the forge does not say when that is — so no cadence change is suggested until then.
A forge that reports no budget shows nothing about it.

While changes are ready but not merging and that is the largest hold, the panel does not advise running the producers more often: more work behind a merge path that does not take its turn is not what the flow needs.

## Your turn

The list is the one behind the "Your turn" badge of the activity monitor, so both show the same number. Longest waiting comes first.
Each says who opened it, why it asks, how long it has waited, and what the [adjudicator](clanker-hive-agent-roles.md) recommends for its current version.

- A row the adjudicator recommends approving has a checkbox. **Select all recommended** ticks those that carry no flag. **Approve** approves what is ticked, one after another, and each row shows its own result.
- A flag names something to look at first: a security finding, workflow files, protected files, `ADOPTERS`, a red-team change, or an author who is not trusted. You can tick such a row yourself. Nothing ticks it for you.
- **Decide** goes to the row in the activity monitor, where every other choice is. Its buttons work as before.
- An approval counts only for the version the adjudicator judged. After a new commit the tick goes and the hive refuses the approval. The tick also goes when a flag is added after you ticked.
- The adjudicator only recommends. Nothing is approved without your click, and what an approval leads to is the same as in the activity monitor.

A row carries the adjudicator's recorded recommendation for the version it judged when one stands, the same record the item's own row shows ([#28737](https://github.com/hivecommons/hive/issues/28737)); a record on another version is not shown.
**In [shadow mode](adjudicator-recommendations.md#shadow-mode), the default, no row has a checkbox.** The row says "The adjudicator would recommend: approve" and why, and you decide as before.
The hive's own adjudicator records recommendations on the items that ask a person too, through the review-request drop box, the same way it records a review; its record is the same one a worker's is ([which items it looks at](adjudicator-recommendations.md#which-items-it-looks-at)).
Rows with no record yet say "Waiting for the adjudicator".

The hive checks every approval of several itself: the item must be recommended for that version, whatever the page sent.
The facts that refuse an approval are the record's own, the same ones everywhere ([when the hive refuses an approval](adjudicator-recommendations.md#when-the-hive-refuses-an-approval)): a review that asks for changes, an unfinished review, checks that have not passed, an AI credit line in a commit, and the rest.
They turn "approve" into "needs the owner".
Each approval is in the audit log with who, the item, its head, the name of the press that covered it, and the adjudicator's reason.

## Where producers work now

Click **Producing** and a short list opens under the numbers; click it again and it closes ([#28989](https://github.com/hivecommons/hive/issues/28989)).
The card looks the same until then, and a refresh changes the list's texts only, never whether it is open.
It shows what `GET /api/producers/repo-weights` says ([#28991](https://github.com/hivecommons/hive/issues/28991)): the panel works out no share, reason or rank of its own.

- One line per repository, in the endpoint's order: the name, its share of the whole hive, and the endpoint's own reason for it. A repository with a share of 0 is listed too, with its reason, so it does not seem forgotten.
- The first five lines, then "and 4 more", which shows the rest.
- When what was really opened in the last hour differs from the aim, the line says both: "aims for 45%, 30% of the last hour's issues".
- It says when weighting is off — the shares are then what the weights would do — or not learned yet, in which case no share is shown. It never shows equal shares as if they had been worked out.
- With one repository there is nothing to compare, so Producing does not open.
- With no answer, the list says the hive has not said where producers work yet.
- With a repository chosen on the card, the list has that line only. Its share is still of the whole hive.
- A share between 0 and 1% reads "under 1%": the repository is held back, not paused.

Every figure's source is in the line's hover and under **How we know**, so it is also there on a phone and with a keyboard: the measure, the time it covers, the sample size, the record it is from, and when it was worked out.
A figure the endpoint gives no source for says "source not given"; the panel does not make one up.

## Show only a part

One row of choices narrows the whole card: the four numbers, their lines, the sentence, and the chart in Details.

| Choice | What it means |
|---|---|
| **Repo** | One repository. It is the same choice as the Repo of the Throughput section, so one changes the other |
| **Workflow** | The workflow the repository used when the reading was made. Shown when the hive uses more than one |
| **For** | *End users*: opened by a person Customers tags `end-user`, or a change that closes such an issue. *Internal*: everything else. Shown when the hive has work for end users |
| **Author** | *Hive*: opened by the hive's own agents. An issue goes by the origin its labels name, because an agent may use a person's account. *Contributors*: everybody else, but not another bot such as Renovate, which is in neither |

The choices narrow together, and the card says so: "Showing: buzzsaw, end users". **Show all** goes back.
Your choice is kept for your account, so it is there on another device too.

- **What is not known is said.** The hive can split the past only from the day its record began. Until then a number is a dash and its line says "Not enough history yet". The number of the whole hive never stands in for it. The merges and new issues of a repository are known from before.
- **Targets and advice are for the whole hive**, so a narrowed card shows none. Its sentence says which stage holds the most.
- **Your turn is never narrowed**, so no decision hides behind a choice.
- A repository or workflow the hive has no longer is left out, and the card says so.

The numbers and the [stages of Working](#the-track-and-the-stages-of-working) come from `GET /api/stage-tracker/flow`, which takes `repo`, `workflow`, `for` and `author`.

## What is usual

Each of the four figures says how it stands against its own last 30 days: "▲ 18% above usual", "▼ 12% below usual" or "▬ about usual".
Above usual is not bad by itself, so it has no colour.

- **Usual** is the average at the same time of day, the hour and the one on each side of it, without the last 24 hours. Against a plain average every night would read "below usual".
- Within 10% it is "about usual". Where the usual is under 5, percent say little, and it reads "3 more than usual".
- It needs 7 days of record (`usual_min_days`, [below](#the-track-and-the-stages-of-working)). Until then the place is empty, and Details says from when it is known.
- An hour nobody recorded is left out, not counted as 0.
- It follows the card's choices, and is worked out once an hour.

The dotted line in the small charts is the usual for each hour. Open has none, because its chart shows what came in and what left.
The hovers of **Open** and **Working** and the card's Details show the oldest item in work and the median age since opening.
Open counts every item, but both ages cover only the items in work.
The hover says how many it leaves out, including items on hold, blocked, stuck or waiting for a person.
A change linked to an issue counts from the issue's opening.

Each stop's hover and **How we know** show two ages for the items there now.
One counts from opening and the other from reaching the stop, leaving out time on hold.
Only known dates count towards a median.
An item already there when the hive first saw it can still be the oldest, with an “at least” time.

For each age, the hive takes the median of the matching items at the first reading of each hour.
It compares today's median with the average of those hourly medians at the same time of day, using the same 30-day window and minimum days as the figures.
Empty hours, missing dates and older readings with counts alone give no age sample.
The source gives the usual age in minutes, the hours and days that went into it, and when the hive worked it out.
Until enough days have been recorded the card says “Not enough history yet”.

Merging can be compared at once where the record of merges goes back far enough. The rest starts with the record below.

### The record behind it

The hive writes one file per day in `flow-record/` in its data directory, and keeps it for 35 days.
It says how many items stood at each stage each hour, when an item came and left, and how long it stood at a stage.
The hourly readings include the ages in seconds of the items in work, grouped with their counts and without item identifiers.
It also keeps when each issue was opened, which the 48 hours of `flow-history.json` forget.
A line names the repository, its workflow, whether it is for an end user, and whether the hive or a contributor wrote it, when the hive can tell.
It holds no names of people.
What happened while the hive did not look is not in it, and how long that was is noted.

## Details

**Where the open work stands, by hour** stacks the activity monitor's rows by stage for the last 24 hours.
A band that gets thicker is where work piles up.
Point at it, or use the arrow keys, to read the stage and count. **Show as a table** has the same numbers.

The hive reads the board every 15 minutes at most and keeps it for 48 hours, also across a restart (`flow-history.json`).
An item came in when it was not on the board before, and left when it is gone, so the two sides add up to the change in the open count.
An item that comes and goes between two readings is not counted.
An hour nobody recorded stays empty, and nothing is filled in afterwards.
Until there are two hours in a row, Open keeps the plain line of its count, and the chart in Details says "Not enough history yet".
While a scan of the repositories is not complete, no change is said, because items it did not read would look as if they had left.
Point at "up 12 in the last hour", or open Details, to see the two counts and where they are from.

Details has what the numbers are made of, what is left of the forge's requests and when they go on again (when the forge says when), the stage that limits the flow, the full advice with how often each producer would run, the running build against its target, the targets, and *The adjudicator*: the adjudicator's track record ([#28825](https://github.com/hivecommons/hive/issues/28825)) — how often people accepted its recommendations, the shadow-mode line, what waits for a recommendation and how long, tables by kind and by day, and the self-tuning switch with every change it made to itself ([#28821](https://github.com/hivecommons/hive/issues/28821)). That half is read-only: the panel never turns shadow mode off and never selects items.
While the base branch is red, Details also says which checks fail on it, since when the hive has seen one red, the likely cause and the fix under way ([#28743](https://github.com/hivecommons/hive/issues/28743)).

One line counts what is not moving, by reason, such as:

> Not moving: 9 ready but not merging, oldest 2 h. 4 conflicts. 2 failed checks. 1 AI credit line.

Each number opens the activity monitor on the rows behind it, up to 50 of them; a number can count more rows than it names.
These numbers are not action buttons: the hive's own paths fix every reason, so a number that stays up says one of those paths is failing.

| Reason | What it means | The hive's own path |
|---|---|---|
| Ready but not merging | The hive's own verdict is ready — not read from labels like `lgtm` or `approved` — and the change is still open after 15 minutes | Whatever merge path the repository uses |
| AI credit line | A commit credits an AI tool, so a check only a message rewrite clears fails | The fix lane rewrites the commit messages |
| Failed checks | A check fails on the head | Re-run, up to 3 times per head, then the fix lane |
| Conflicts | The head conflicts with, or is behind, its base | Update, up to 2 times per head, then the fix lane |
| Duplicate changes | Two changes for one issue | The sweep suggests; a person closes one |
| Parked after workers disconnected | The workers' loop guard parked the issue: workers left it without a pull request, the turns were spent and the hive asked you | A disconnect does not count as a failed attempt, so this watches that rule |

A row counts once, under the first reason that fits, in the order of the table.
A reason with 0 is not shown; with none, the line is not there.
A row on hold is paused on purpose, a finished row is done, and a row still being checked is not yet judged; none of them count.

An issue counts as a producer's when an account that is not a person opened it, or when a producer's turn named it.
"Not known yet" is an issue the hive has not read in full.
The average covers the last 24 hours until you press **Start the average now**.

The running build says how many commits behind it is, how many of them are fixes, and when the last upgrade landed, such as "Running build is 14 commits behind, 3 of them fixes. Last upgrade 5 h ago."
A fix is a merged change with a `fixed` or `security` changelog fragment, counted from the changelog gap between the running build and its target.
What is not known is said as unknown, never as up to date, and while upgrades are paused by the hub it says so.
The count is built in the background, so the first reading after a new target may say unknown.
The card measures against the same target, and with the same published-image rule, as the version chip at the top of the dashboard, so the two never disagree; a target whose image is not published yet counts as unknown, not as behind.

**Request upgrade** waits until the last upgrade that landed is at least six hours old — a fixed window the panel is built with, not a setting — because every restart makes the readings unreliable for about 20 minutes.
It is the panel's one suggestion: it never shows while the sentence names another problem, and pressing it asks `POST /api/self-upgrade`, the same endpoint the version menu's upgrade uses.

## Hour by hour

Details also has one entry for each of the last 24 hours, newest first ([#28750](https://github.com/hivecommons/hive/issues/28750)).
The hive writes it from the numbers the panel shows, at the first reading after the hour ends. No model writes it.

> 15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: review, 21 waiting. Changed: quality from 3h to 4h, by the owner.

- "Under the target" is said in those words when the hour merged less than `merges_per_hour_min`, and "over the target" when it merged more than `merges_per_hour_max`. An hour at or between the targets says "on target", and one with no merge target in force says neither.
- The merges are those inside the hour. The average and the open work are as the panel showed them when the entry was written. An hour whose only reading came from a board still stale or restoring says nothing about open work: the count is held rather than written as 0, as the panel holds its numbers for the same states.
- An hour in which the hive restarted says "The hive restarted." An hour in which the base branch failed its checks, or the forge request budget was used up (the API budget in critical mode), names that too, even if it cleared before the hour ended.
- Each hour is written once. The entries are kept in `/data/flow-history.json` for as long as the rest of the flow history (48 hours), so a restart neither loses nor repeats one.
- Every entry ends with the hour's changes from the record below, such as "Changed: quality from 3h to 4h, by the owner." Several changes are separated by semicolons, and an hour without one says "Nothing changed."

## What changed in the hour

Every change to a producer's cadence or to a flow target is written where the setting is saved, whoever made it: the owner in the cadence dialog or the Flow panel's targets, the hive when the owner applies a suggestion or the panel's advice (and the owner again when an entry of the change log below is undone), and drain mode pausing or restoring a producer.
Each record says what changed, from what to what, who changed it and when: "quality from 3h to 4h, by the owner", "scanner from 15m to 1h, by the hive", "scanner from 1h to pause, by drain mode".
A flow target says its own name and "none" for a value not set: "minimum merges per hour from none to 20, by the owner".
The records are kept in `/data/flow-history.json` with the rest of the flow history (48 hours) and serve the hourly entries above; each entry carries its hour's changes in its `changes` field.
A cadence template applied in bulk is not itemized — it moves every producer at once, and the audit line (`config_governor_cadence_template`) names it.

This record is the hourly summary's. The plans the panel's Apply moved, and their Undo, are [the change log](#the-change-log) below, kept separately for undo; the two name the same moves differently, and only this one feeds the hourly entries.

The entry can also be sent through the [notification channels](notifications.md#hourly-flow-summary) that are set up.
That is off by default, and set in **Settings → Notifications**, not on the card.

## Targets

You do not have to set any. An empty box uses the default it shows. Only the owner can change them.

| Key under `governor.flow_balance.targets` | Default |
|---|---|
| `merges_per_hour_min` | 20 |
| `merges_per_hour_max` | 30 |
| `in_work_max` | 3 hours of merges at the top of the range: 90 |
| `waiting_for_person_max` | 10 |

`in_work_max` bounds what is in work, because that is what producing less brings down.
An item on hold or blocked is open on purpose, so it does not count.
The default follows the merge range: at that rate everything in work merges within three hours, and more only waits longer.
The key `open_items_max` of the first version, which counted everything open, has no effect any more.

The defaults fit a busy hive.
On a small one, set a lower number of merges per hour, or the panel always says it is under target.
If you set only one end of the range and the default for the other contradicts it, the other end is open.

```yaml
governor:
  flow_balance:
    enabled: true                 # the switch: false is Off
    mode: auto                    # advise (the default) or auto
    targets:
      merges_per_hour_min: 2
      merges_per_hour_max: 5
      in_work_max: 15
    average_since: 2026-12-30T14:00:00Z
    bounds:                       # what Auto may change, with the defaults
      producers: [strategist, scanner]
      cadence_min_s: 1800
      cadence_max_s: 28800
      wait_after_change_s: 3600
      reviewers: false            # may Auto move reviewer capacity (off)
```

Once you set a target, [the auto-balancer](agent-configuration.md#the-deterministic-auto-balancer)'s own alert stays silent, so there is one adviser.

## Auto

**Auto** is the switch's third position ([#28692](https://github.com/hivecommons/hive/issues/28692), plan step 3): the hive applies the advice itself, where **Advise** waits for the owner's click. The rules are the same — `AdviseFlow` decides what to change, one step at a time — and every hold that stops the advice stops Auto with it: a restart, unread repositories, an upgrade being applied, Drain mode, a red base branch, a spent forge request budget, the one rule being off, and the cool-down after a change.

- **Auto is allowed at level 5 and 6 only.** Cadences are per hive, so the lowest level in force on any watched repository decides: one repository held at L4 keeps the whole hive on Advise. The switch keeps showing what you set, and Details says why Auto is held.
- **What Auto changes is bounded** (see the keys above): which producers it may move (empty is every one the advice names), the least and most time between turns it leaves in place (the ladder's own 30 minutes to 8 hours), and how long it waits after a change (the advice's own hour). A step that would leave the bounds is not taken; a plan the bounds clip to nothing changes nothing, and is tried again once you widen them. One step at a time is fixed, not a setting.
- **Every change Auto makes is recorded** in the change log as the *flow controller*, with what, from, to and why, and can be undone there like any other. It is audited (`flow_auto_apply`) and starts the cool-down, so Auto moves one step and then waits.
- A value you change by hand always wins: Auto never writes over it, and your change starts the cool-down for Auto as it does for the advice.
- Auto moves cadences, and reviewer capacity when you let it (below). It never approves, merges, labels, pauses the hub or changes autonomy, and it does not decide how many workers run or move the per-turn issue limit. The per-turn issue limit is not a bound waiting for a mover: the worker autoscaler already sets it ([#28779](https://github.com/hivecommons/hive/pull/28779)), and Auto does not.

### Reviewer capacity

With `governor.flow_balance.bounds.reviewers: true` (the *Reviewers may change too* box in the bounds; off by default) and the [reviewer autoscaler](review-swarm.md#reviewer-autoscale-reviewreviewersautoscale) on, Auto also moves the most reviewers the lane may run, one reviewer at a time:

- **One more** while review is the limit, changes wait for a reviewer (the autoscaler's backlog: every eligible reviewer busy, or no review slot free) and the lane already runs every reviewer its maximum allows, up to the fleet replica cap (`max_agent_replicas`, default 5).
- **One fewer** when no change waits, and only one Auto added: it never goes below the maximum you set.
- It writes `review.reviewers.autoscale.flow_added`, the reviewers Auto added above your `max`, never `max` itself. Setting `max` by hand clears what Auto added, so your value wins.
- The holds that stop the advice stop it too, but its wait is its own: after a move of reviewer capacity (or an undo of one) it waits the same time as after a change of how often a producer runs, while a producer's change does not hold it, nor it a producer's.
- Each move is recorded in the change log as the *flow controller* ("the most reviewers from 4 to 5"), audited as `flow_auto_reviewers` and undone there like any other; the undo is refused when the most reviewers changed since.

## The change log

Every applied plan is recorded: who asked for it, what moved (which producer in which governor mode, or the reviewer lane's maximum), from which value to which, and why the advice said to move it. The log is in Details, under the targets, newest first. It is kept for 30 days, but the board's answer carries only the last 7 days of it, so Details shows a week and no more; what is older stays stored, out of sight and without an Undo.

- Each entry has one **Undo**. Undo puts the from-values back, one click, and it is the owner's like the apply. It starts the cool-down too, as any change of how often a producer runs or of reviewer capacity does.
- Undo is refused when somebody changed a value since the apply, and the refusal says what the value is now: quietly putting back an older value would discard their change.
- An entry says who undid it. Nothing is undone twice.

The panel's button applies through `POST /api/flow-balance/apply` with the plan's `id`; `POST /api/flow-balance/undo` with an entry's `id` puts it back. Both are owner-only, audited (`flow_balance_apply`, `flow_balance_undo`) and refused with `409` when the id is stale — the hive no longer stands behind that plan, or a value moved since. The entries also ride the `changes` field of the `flow.control` block. Auto's own applies are audited as `flow_auto_apply` and recorded the same way, as the *flow controller*.

The panel saves its settings through `PUT /api/config/governor/flow-balance` with any of `enabled`, `mode`, `bounds`, `targets` and `average_since`. The mode carries the switch's whole position — the radio sends it alone — so `advise` and `auto` also switch the panel on and `off` switches it off.
Its numbers are the `flow.control` block of `GET /api/stage-tracker`, whose field-level shape is in [the API reference](api-reference/dashboard-misc.md).

## How the advice is made

The rules are one function, `AdviseFlow` in `src/pkg/autobalance/flow.go`. The first match decides.

| Situation | Advice |
|---|---|
| The hive started less than 20 minutes ago, or has not finished reading the repositories | Wait |
| An upgrade of the hive itself is being applied | Wait: the restart it causes is about to change the numbers |
| Drain mode is on | Wait |
| Changes in the primary repository fail only on checks that are red on the base branch too | Wait, and fix the base branch first |
| The hive has used up its requests to the forge | Wait until they reset |
| The one rule is off, so the work in progress is not counted | Wait |
| A cadence changed in the last hour, by anyone — in Auto, the wait the bounds set | Wait: the effect takes that long to show |
| Over the in-work or waiting target, but lower than an hour ago | Nothing: it is coming down |
| Over a target, and the producers opened nothing in the last hour | Nothing: slowing them would not help |
| Over a target, and people opened more of the new issues than the producers did | Nothing: slowing the producers would not help much |
| Over a target otherwise | Every producer one step less often |
| Under 45% of the in-work target, not rising, at most 5 issues ready, checks, review and merge queue together holding no more than an hour of the merge target, the waiting target not reached, and merges below their target | Every producer one step more often — but not while changes are ready but not merging and that is the largest hold |
| Anything else | Nothing. If merges are under target, it says so |

A step is one rung of 30m, 1h, 2h, 3h, 4h, 6h, 8h, in the governor mode in force.
A producer that is paused, continuous or on a schedule is never moved.
Neither is one that is disabled, on demand, or exempt from Drain mode.
With `governor.cadence_scope: per_repo` there is no single mode to move, so the panel names no producers.

To act on the advice, change the producers' cadences in **Settings → Governor**, press the advice's button, or switch on [Auto](#auto).

## What it does not do

The advice, the auto-balancer and Auto do not merge, approve, label, pause or change autonomy, and they do not decide how many workers run.
The [worker autoscaler](clanker-autoscaler.md) does that, and has its own merge target for the per-turn issue limit.
The [Your turn](#your-turn) list and the [Request upgrade](#details) button are the exceptions: **Approve** records the approvals you give it, **Request upgrade** asks for one upgrade of the hive itself, and nothing is approved or upgraded without your click.

## The track and the stages of Working

A thin track under the four figures has three steps: Producing to Open, Open to Working, Working to Merging.
The dots are a hint. The numbers and the sentences carry the facts, and pointing at a step says what it shows and where that is from.

| What you see | What it is |
|---|---|
| How many dots | Items an hour through the step, in the last hour. One dot for each 5, from 1 to 8, none at 0: issues opened, items that left the first stage, changes merged |
| How fast they go | The median time in the stage ahead: 3 seconds for a moment, 9 for a day. The first step goes by the first stage of Working, the middle one by its slowest, the last by its last |
| Dots stand close at the end | More came to that stage than left it in the last hour |
| A stopped square | An old item, at most three of them. The hover has the number |
| Dots stand still, evenly spaced | The time is not known, or your system asks for reduced motion |

Nothing else on the card moves.
The track is hidden on a phone and reads in forced colours.

Click **Working** and its stages open under the numbers; click it again and they close.
Each stage says how many items stand there now, how long an item usually stays, what is usual, and how long the oldest there has stood:
"CI 32 · about 40 minutes each · usual is 19 minutes · oldest 2 hours".

- **The stages** are the activity monitor's. With a repository or workflow chosen that has a workflow of its own, they are that workflow's columns.
- **The time** is the median of the stays that ended in the last 24 hours, and of what stands there longer than that. It needs three stays.
- **Usual** is the median of the 30 days before the last 24 hours. It needs 7 days of record; until then the list says from when it is known.
- **Time on hold, blocked or waiting for a person does not count**, and neither do the items that stand there for that.
- **The slowest stage** is ringed and named above the list. It is the one with the longest median, among those holding at least 3 items, so a full stage that moves fast is not called slow. Without times yet, the line names the stage holding the most and says that how long they take is not known.
- **An old item** is marked: it has stood more than 6 times the usual time there, and an hour or more. It is said beside a slow stage too, so it does not hide behind a busy one. What "Not moving" in Details counts already is not said again.
- **CI and Review of the repository Buzzsaw measures** take Buzzsaw's times when only that repository is chosen, because it reads the runs themselves.
- **The split of CI** — waiting for a runner and running — is in the words and the source of CI, for the repository Buzzsaw measures ([#28911](https://github.com/hivecommons/hive/issues/28911)). It is the time on the clock of each change Buzzsaw measured, so both numbers come off the same changes. The two parts need not sum to the whole: between attempts, with nothing queued and nothing running, time is neither, and the source says so. Where Buzzsaw does not report the split, the source keeps to how long a job waits for a runner; a change has many jobs, some side by side, so that wait is never taken off the time in CI.
- An item that stood there before the record began reads "oldest at least 3 hours".

The list follows the card's choices.
Where each figure is from is in the line's hover and under **How we know**: the measure, the time it covers, the sample size and the record.

You do not have to set anything. The rules can be changed in `hive.yaml`:

| Key under `governor.flow_balance.stages` | Default | What it is |
|---|---|---|
| `slow_min_items` | 3 | Items a stage holds before it can be the slowest |
| `old_times_usual` | 6 | An item is old past this many times the usual time |
| `old_min_minutes` | 60 | And not before it stood there this long |
| `usual_min_days` | 7 | Days of record before "usual" is said |
