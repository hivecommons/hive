# Simple workflow

`hub.workflow_mode: simple` makes the hive follow five rules from issue to merge. The default is `detailed`, which keeps every hold its own setting describes.

Stages: Open, Actionable, Claimed, PR in progress, CI, Review, Merge. Two side states: Needs decision and On hold.

## The five rules

1. Every item that is not on hold and does not need a decision is being worked on or is on offer to all workers. Only a live claim keeps an item from workers, and claims expire.
2. CI red: the pull request goes back to PR in progress, on offer. CI green: it goes to Review.
3. Review approves: merge. Review asks for changes: PR in progress, on offer. Review has a question for the owner, or a sentinel flag: Needs decision.
4. Needs decision: the owner approves, sends the item back, or keeps it. Let hive decide does the same on the owner's behalf.
5. On hold: only a person puts an item there, with the `hold` label.

## Turn it on

Send this as an owner. It applies at once, without a restart:

```http
PUT /api/config/governor/hub
{"workflow_mode": "simple"}
```

Send `"detailed"` to go back. Simple mode does not change any other setting, so the old values apply again.

## What simple mode switches off

| Hold | In simple mode |
|---|---|
| The author's clanker is online, the author is not an owner, or the pull request waits at `stage/071-needs-author` | Any worker may take the fix |
| The author's first refusal, `contribute.rework_takeover: false`, another contributor's turn | Off |
| `contribute.rework_requeue_interval` and `contribute.relay_rework_max_handouts` on lane rework | Off; the loop guard below replaces them |
| A pushed head that is red or has changes requested | On offer |
| A conflicting pull request, at any stage | On offer |
| "Nothing to push" and "superseded" reports, a head deferred to an incident | On offer; the turn is counted |
| A waiting member of a merge train | On offer |
| Completion, no-pull-request, failure and reclaim cooldowns, and no-work-needed verdicts on issues | Off; the turn is counted |
| An open dependency | On offer |
| An umbrella issue with no open sub-issue | On offer |
| The stall budget (needs-human after repeated cycles) | Off; the cycle count stays on the row |
| The backoff after a worker vanished | Off |

## The one loop guard

Five worker turns in a row with no new commit send an item to Needs decision. The hive adds `needs-human` and one comment with the reason "workers could not move this". A new commit starts the count over, and so does sending the item back. A hand-out that is dropped before a worker gets it, because the conflict is already gone, is not a turn.

An issue counts the turns that ended without a pull request. A worker that says an issue is blocked, or needs a decision, sends it there at once.

## What still keeps an item back

- **The push credential.** A worker needs push access, its own or a key lent by `hub.contribute_fix_lent_push`. Nobody is handed an outside contributor's fork; the hive's adoption carries those.
- **Work the hive itself has in hand:** its fixer on the head, a rebase it was handed, or a maintainer's rebase-then-merge.
- **A decision for the owner.** An issue that several pull requests already merged or closed on (`issue_churn`) asks the owner to close it or give it back.
- **Drafts**, and an issue flagged as a tracker or with open sub-issues, whose sub-issues are the work.
- **A `blocked` label** on an issue, or on an issue an approved pull request links.
- **The first minutes of an owner's new issue** (`governor.claims.contributor_grace_s`, 15 minutes). A negative value in `hive.yaml` turns it off.

## Risks to know

- A pull request nobody can fix costs up to five turns before it asks the owner.
- One contributor's worker may push to another contributor's branch in the same repository.
- Rebasing every train member at once makes some rebases go stale when a sibling merges.
- A relay that loses its connection past its claim may find another worker on the same issue.
