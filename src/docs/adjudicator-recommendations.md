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
