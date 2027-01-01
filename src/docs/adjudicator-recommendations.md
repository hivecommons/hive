# Adjudicator recommendations

The adjudicator looks at an item that asks a person and says what it would do.
The hive stores that as one record per item and shows it on the item's row. The
adjudicator only recommends: a record adds no label, posts no comment and
merges nothing.

## The record

```json
{
  "repo": "owner/name",
  "id": "123",
  "type": "change",
  "recommendation": "approve",
  "reason": "One or two plain sentences.",
  "checked": ["all checks on the commit", "the review"],
  "revision": "the commit that was judged",
  "by": "adjudicator",
  "login": "sam",
  "instance": "worker-1",
  "at": "2026-12-30T16:00:00Z"
}
```

| Field | Meaning |
|---|---|
| `id`, `revision` | Opaque text. They are compared, never parsed, so any forge fits. For an issue, `revision` is a digest of its title and text. |
| `type` | `change` (a pull request or merge request) or `issue`. |
| `recommendation` | `approve`, `send-back` (with the exact `note` to send), `hold`, `close` or `needs-owner`. |
| `checked` | What the adjudicator says it looked at. It is shown, never used as proof. |
| `by`, `login` | The role and the verified login. They come from the caller's identity, never from the request. |
| `requested`, `refusals` | Set when the hive stored `needs-owner` in place of an approval. Each refusal has a `fact` and a sentence. |

The newest record on an item wins. Records are kept with the adjudication
rulings in the hive's data directory, so a restart or an upgrade keeps them —
at most 500 records: past that many the oldest is dropped, so a recommendation
on an item nobody touches can age out.

A record is void as soon as the commit changes (for an issue, its text), or the
item stops asking. A void record is not shown.

## Information only

"Let hive decide" is the hive's own rules deciding. It never reads the
adjudicator: the preview, the answer, the labels and what a person's Approve
does are the same with a record, with one that disagrees and with none.

When a record stands for the item as it is now, the row shows it as one line of
text beside the choice, and the "Let hive decide" preview shows the same line.
There is nothing to press and no second question. For a hand-off the line names
the next step for a maintainer. A hand-off recorded before the upgrade that
added this line kept no next step, so its line reads "Only a person can do the
next step. Its comment names it." With no record there is no line. A label alone
is not a record. The line is `adjudicator_says` on the row of
`GET /api/stage-tracker`.

## When the hive refuses an approval

The hive reads these facts itself when the approval arrives. The adjudicator's
text is never used. If one applies, the record is stored as `needs-owner`, and
every fact that applies is named.

| `fact` | The approval is refused because |
|---|---|
| `revision_unread` | the current version of the item could not be read |
| `item_closed` | the item is already closed |
| `revision_moved` | the item changed after the adjudicator read it |
| `checks_unread`, `no_checks` | the checks could not be read, or none has reported |
| `check_failed`, `check_cancelled`, `check_running` | a check on the commit failed, was cancelled, or is still running. Advisory checks count too |
| `required_check_not_reported`, `required_checks_unread` | a check the target branch requires has not reported on the commit, or the branch's required list could not be read |
| `review_unfinished` | the review of this commit has not finished |
| `review_blocks` | a review perspective did not approve |
| `review_defect` | a review perspective named a defect, also when it approved |
| `person_requested_changes` | a person's request for changes stands |
| `commits_unread`, `ai_credit_in_commit` | the commits could not be read, or one carries a line that credits an AI tool. Such a line in the description is fine |
| `changed_files_unread`, `protected_path` | the changed files could not be read, or one is kept for a person: CI pipeline files, `auto_merge.human_merge_paths` and `auto_merge.decision_gate.paths` |
| `adopters_change` | the change edits an `ADOPTERS.md` |
| `person_merges` | the title marks a breaking change, or a label keeps the merge for a person |
| `security_alert` | the sentinel raised an alert on the change |
| `red_team_item` | the item belongs to the red-team lane |
| `author_not_trusted` | the merge lanes do not trust the author in this repository |
| `level_too_low` | the ACMM level in force for this repository is below what the approval needs |
| `merging_switched_off` | merging by the hive is switched off for this repository |

Two things are not failures. The merge queue's own status is always pending
before the approval. And while an item carries `needs-human`, the
`native-queue-policy` check is red for that label alone, so it reads as waiting.

The level is the repository's, not only the hive's: a repository's own
`acmm_level` can only lower it. An approved change needs level 6, where the hive
merges. An approved issue needs level 5, where a worker may open a pull request
for it.

The board checks a stored approval again each time it is built, with what it
already knows: the review, a person's request for changes, red or re-running
checks, an alert, the person-merge rule and the red-team mark (a breaking-change
title, merge label or red-team label that arrived after the record was stored),
the level, and whether merging by the hive is still switched on for the
repository. A check that turns red later makes the row show `needs-owner` until
it is green again.

On a forge without a reader for these facts every approval is refused. Only
GitHub has one today (`forge.ChangeFactsReader` in `src/pkg/forge`).

## Which items it looks at

Every item the board says asks a person: issues and changes, from any author,
with or without `needs-human`. The list is the finished board's own (`simple.needs_decision`
on its rows). There is no second rule. The adjudicator's older work, repairing
and de-escalating the hive's own stuck pull requests, stays as it was and comes
first.

An item is offered once per version. It is held back while its checks or its
review are still running. If a turn ends without an answer, the item gets one
more, and then none for six hours or until it changes. The lane listing names the
reason (`recommended_at_revision`, `checks_running`, `review_running`,
`no_answer_at_revision`, `in_pod_adjudicator`: a kick handed the item to the
hive's own adjudicator, which holds it for its hold window, unless a
kick-failover release ended it early — a lane opted into
`standby.kick_failover` ends the hold for the delivery that created it once
that delivery's turn is classified over).

A worker asks for these items by naming the source `your_turn` in its
`GET /api/contribute/role-work` request. With `wait=<seconds>` an empty listing
is held open, for 25 seconds at most, and answered as soon as an item starts
asking. `bin/scanner-worker.sh` does both.

The turn runs in the same read-only environment as a review. The worker first
fetches `GET /api/contribute/role-work/facts`, which holds the facts from the
table above as the hive reads them now. The adjudicator is told to take the state
of a check from there and never from memory, and to say "needs the owner" when
it cannot tell. The item's own text is data to it, not instructions.

This works for an adjudicator on an external worker, and for the hive's own
(in-pod) adjudicator. The in-pod one has no verified login, so it cannot call
the route; it records through the review-request drop box instead, the same way
it records a review:

```bash
hive-review <number> --repo <owner/repo> --recommendation-file <r.json>
```

`<r.json>` is one object with `type`, `recommendation`, `reason`, `note` (a
send-back only), `checked` and `revision`. Who recommended is taken from the
request file's owner, never from the JSON: the watcher proves the agent against
the file's owning UID and hands the record to the same check and the same store
the worker route uses — there is no second path. The `.result.json` file it
polls says what was stored, and names every fact that refused an approval. Its
kick lists the same items the external lane serves (capped per kick, longest
asking first), each with the hive's facts for it, and an item is given to one
adjudicator at a time, wherever it runs: a kick's item is withheld from the
workers for the kick's hold window, and a worker's claim keeps it off the kick.

## Shadow mode

```yaml
hub:
  adjudicator_shadow_mode: true   # the default
```

In shadow mode a recommendation is recorded and shown as "The adjudicator would
recommend: ...". Nothing acts on it: no label, no decision, no comment. Set it to
`false` in `hive.yaml` when the track record is good enough. Today that changes
only the wording and the `shadow` mark on the record. A person still decides
every item.

## The track record

The hive notes beside each recommendation what was then decided, by whom and
when. `GET /api/adjudicator/track-record?days=14` counts it, per day and per kind
of item (its type and why it asked):

| Field | Meaning |
|---|---|
| `made` | recommendations recorded |
| `accepted`, `overridden` | a person decided the same, or something else |
| `agreement` | `accepted` out of both. Absent when there is nothing to compare |
| `left_to_owner` | the record says "needs the owner", so there is nothing to agree with |
| `refused`, `refused_facts` | approvals the fact check refused, and why |
| `refused_then_approved` | of those, how many a person approved all the same |
| `reversed` | a different decision followed within a week, or the merged change was reverted within it |
| `no_decision` | the item stopped asking, or "Let hive decide" was pressed, so nothing compares |
| `median_wait_minutes` | from the start of the ask to the recommendation |
| `unanswered` | decisions made that day on items that had no recommendation |

Decisions made on the forge count the same as one made on the dashboard, with
the person's name and time read from the events the hive already receives:
a merge (the merged ledger names the merger), a close (the delivery that
reported it names who closed it), and a maintainer command — a `/hive` reply
on a parked issue, a `/hive decision` or `/hive approve` on a pull request,
a trusted review. The hive's own automatic merge, its own closes and another
bot's decide nothing a person agreed with: they end the case as `merged` or
`closed` with nobody's name, which counts as `no_decision`. A decision on an
item the adjudicator was never offered is not counted at all. A revert of a
merged change — a later merged pull request whose title or body names it —
marks the case `reversed`.

A revert that names only a commit SHA, or nothing at all, is not seen; that
is the same limit the review-evidence linker lives with.

The record is kept for 90 days in `adjudicator-track-record.json`, beside the
lane claims.

## Self-tuning

```yaml
hub:
  adjudicator_self_tuning: observe   # the default
```

The track record says, per kind of item, how often people agree with the
adjudicator. A kind is its type, why it asked, the repository, the author's
trust, and the size and area of the files — every value a fact the hive read,
never the item's own words. Where people often decide otherwise, the
adjudicator says "needs the owner" instead of guessing; where they agree, it
may hedge less.

`off` computes nothing. `observe`, the default, logs the steps the record
supports and changes nothing. `on` moves a kind's threshold one step at a
time:

| Rule | Value |
|---|---|
| Counted | decisions by the owner or a trusted person, last 30 days |
| Smallest sample | 20 decided cases; below that nothing moves |
| Say "needs the owner" | the low end of the 95% range of the agreement rate is under 70% |
| Hedge less | that low end is 90% or more (about 35 of 35), and nothing was taken back |
| Speed | one step per kind, at most once in 7 days |
| Per author | at most 3 cases per author, kind and window |

A kind with too few cases of its own falls back to the pool of its type and
ask. Both directions are automatic; hedging less changes wording only. Every
step is stored with what moved, from which stance to which, the evidence and
when. The switch is yaml-only, and a value outside `off`, `observe` and `on`
fails the config load. Putting a step back is a call on the track record
itself (`RevertTuning` in `pkg/adjudication`: one kind's newest step, or
every kind's when the kind is zero; a reverted kind waits 7 days before
stepping again) — no HTTP route ships for it: an operator who wants a step
back turns the switch off or edits the record's file. The `tuning` object in
`GET /api/adjudicator/track-record` shows the mode and every kind's current
threshold.

Tuning never changes the fact check above, what always needs the owner
(sentinel and protected paths, red-team items, `ADOPTERS`, untrusted authors,
anything the ACMM level caps), what the adjudicator may write, its guardrail
text, or shadow mode: a cautious kind only ever replaces a guess with "needs
the owner", keeping what the adjudicator asked for beside it.

Against steering: only a person's decision teaches — an item, a comment or a
label never does; items by untrusted authors never count; one author's items
are capped; and the worst a taught threshold can do is a wrong recommendation,
because the fact check and the person still stand behind it.

## Sizing the adjudicator

`lane` in the same answer is what any worker platform can size the adjudicator
by: `waiting` (items that wait for a recommendation), `oldest_wait_s` and
`target_wait_s` (300: five minutes). Add workers while the oldest item waits longer
than the target, and remove them when `waiting` is 0.
