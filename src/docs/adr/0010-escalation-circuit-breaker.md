# ADR-0010: Escalation circuit breaker for CI fix loops

Status: Accepted (retroactive)

**Current authority:** the forge's `needs-human` label, not a local ledger
entry, determines whether a PR is escalated. The ledger tracks evidence and
retry budgets; [label authority](#treat-the-forge-label-as-authoritative)
below gives the exact reset rules.

**Counter terms:** a **head SHA** identifies the latest commit; the **head
tree** is its file-content snapshot, so an empty commit is not a new fix.
**Settled CI** has finished checks, not pending ones. A **re-engagement** is a
delivered retry prompt. A human-authored **control PR** supplies independent
evidence when deciding whether failures are shared across the repository.

## Context

Hive agents can repair their own failing PRs, but an unbounded retry loop can
keep re-dispatching blind fixes without surfacing the root CI error. The
escalation package records the incident that forced this boundary: a console
test split kept `main` red for days while scanner fix PRs missed the one-line
failure in shard logs ([escalation package](../../pkg/escalation/escalation.go)).

## Decision

### Count distinct failures

Track red PRs in a persistent ledger keyed by `repo#number`. Each sweep records
distinct failing head SHAs, retains the last CI excerpt, clears history when a
PR goes green, and marks escalation once the threshold is crossed. The default
threshold is three distinct red SHAs. When escalation fires, Hive posts a comment
headed "Fix loop escalated — human attention needed", includes failing checks
and raw failure evidence when available, and applies the `needs-human` label so
future fix dispatch skips the PR. When an agent left a note on the escalated
head, the comment quotes the latest one above the check annotations.

### Bound retries on an unchanged head

For unchanged red heads, track staleness separately and cap re-engagements at
`MaxReEngagements` (six) per current SHA. A branch that moves resets the
re-engagement counter; a permanently red, never-moving branch is not nudged
forever.

A re-engagement is a DELIVERED kick, not a counter increment: the reaper and
the merge watcher resolve the PR's owning agent (falling back to
`review.fixer_agent`, then `scanner`, when the owner is paused or unreachable),
send it a targeted FIX-BEFORE-NEW kick for that one PR, and charge the budget
only once the kick is accepted. Spacing is at least the staleness window and at
least the owner's slowest cadence, so six attempts cannot be spent inside one
cadence window. The staleness clock starts when CI SETTLES — a head red on one
check while others are still running is not yet stuck. The escalation comment
quotes the number of kicks actually delivered.

### Re-run, do not re-dispatch, a transient-triaged head

A fix kick cannot repair an infrastructure failure. When every failing check
run on a hive-authored PR's head carries an agent's `hive-ci-transient` triage
marker, the eval cycle re-runs that head's failed jobs once
(`rerun-failed-jobs`, through the write-back gate as `ci_rerun`), and the
reaper and merge watcher send no fix kick and charge no budget while that
re-run is owed. Only markers in the hive's own comments count, because a
marker now causes a write: a comment from anyone else cannot spend Actions
minutes or pause the fix loop. (A hive that cannot name any of its own
accounts, meaning no App login, `ai_author` or bot login configured and `/user`
unreachable, falls back to reading every comment, as the other
hive-authorship checks do.) The cycle that re-runs a head's jobs sends
it no fix kick either: the reaper, which runs next on the same snapshot,
skips the PRs just re-run. The re-run gives the checks new run ids, so the markers go
stale on their own: a head still red afterwards is back in the ordinary loop
above. When GitHub forbids the App to re-run the jobs, the hive asks the
repository's `ci-rerun-request.yml` workflow for it, up to three times. Only when
that cannot be asked either, or does not answer, is no fix kick sent and
the next settled sweep escalates the PR to a person with `needs-human`, without
waiting for the attempt budget. The re-run is recorded per head in the ledger; a person or the reviewer
lane returning an escalated PR to the lane allows one more. Before this,
projectbluefin/common#1647 spent all six kicks on one head whose agent had
answered each one with "infrastructure, not this change".

A head is also not re-engaged while the PR is parked at
`stage/085-needs-decision` **and** an agent's own note on that head said it
cannot be fixed without that decision (`Entry.DecisionBlockedSHA`,
[#22265]). A person's reply that lifts the park clears the mark, and a new
head never matches it, so dispatch resumes either way. A parked red PR with
no such note is still repaired.

[#22265]: https://github.com/hivecommons/hive/issues/22265

### Exclude independently confirmed shared failures

Shared CI breakage is not a fix attempt. A check is shared only when it fails
on every conclusive open PR in the repository and the evidence includes an
independent human-authored control. A green PR disproves a repository-wide
outage; pending PRs provide no evidence either way. This keeps multiple agent
PRs carrying the same defect from suppressing each other's escalation while
holding genuine base-branch or runner incidents after the first independent
confirmation. Shared failures consume no attempt, staleness, or re-engagement
budget. Attempts are counted per head TREE, so an empty `ci: retrigger` commit
does not consume one. An escalation is un-parked automatically —
`needs-human` removed, ledger reset, one comment saying why — when the head
goes green or when the shared breakage it escalated over clears.

An escalation the hive raised itself (the ledger records that when it posts
the escalation comment) is also un-parked on a head red only on optional
checks, when all of these hold:

- the required set the hive resolved for the base branch (rulesets, classic
  branch protection, or a declared `auto_merge.required_checks`) is known and
  non-empty, none of the failing checks is in it, every check in it completed
  on the head with success, neutral or skipped, and no check is still running;
- GitHub reports the PR mergeable, with `mergeable_state` `unstable`
  (mergeable, only checks it does not require failing);
- the PR carries neither `reviewer-recommend-close` nor `reviewer-handoff`,
  the reviewer verdicts that leave `needs-human` in place on purpose;
- the newest `needs-human` label event on the PR is the hive App's own
  `labeled`. This is one read of the PR's issue events, made only when every
  other condition holds; a read error holds the un-park for that pass, and a
  label a person put back last is theirs from then on and is never lifted.

Such a head draws no re-dispatch from the stuck-red reaper and counts no
attempt. The PR merges through the lane, which gates on the same resolved set.
Where `auto_merge.required_checks` is declared, the merge-eligible classifier
also files it as merge-eligible. In a repository with no declared set that
classifier (which reads the declared set only) still lists the PR as CI
failing, so its owner may still get a FIX-BEFORE-NEW nudge for the optional
red check, exactly as when a person removes the label. The PR follow-up router
may likewise send the owner one CI-failure follow-up for that head, as it does
for any settled red head that is not escalated.
Without this lift the label stayed on a PR GitHub would merge as it stands
until a person removed it (Danathar/tududi#658). A `needs-human` a person
applied, or one the ledger only observed, keeps waiting for a fully green head
or a person. If the hive's own label never landed (the label call failed) and
the head qualifies, the ledger returns the PR to the automated lane without
adding the label at all.

### Hand off after one reviewer pass

A PR escalating for the SECOND time — after the reviewer lane ([#5480]) already
repaired or de-escalated it once — gets a structured hand-off note instead of
the generic body. The ledger stamps the head SHA the reviewer left on the branch
and when its verdict was reconciled, and keeps both across the reset that
reconciliation performs, so the comment can say what was already tried, that the
attempt count is measured from the reviewer's pass, and that no further
automated pass is coming. One reviewer pass per PR is the whole ladder: without
the note, nothing distinguished that terminal hand-off from a first escalation
except the label set.

[#5480]: https://github.com/hivecommons/hive/issues/5480

### Treat the forge label as authoritative

The `needs-human` label on the forge, not the ledger, is the authoritative
record that a PR has been escalated. The ledger is a cache of it: a PR that
wears the label reads as escalated even to an empty ledger (so the evidence
comment is never posted twice, whatever happens to `/data`), and a PR whose
confirmed label a human removes is un-parked with a fresh budget. A pass that
cannot conclude CI state (checks running, or the check-run fetch failed — both
surface as `pending`) leaves the ledger untouched; only a conclusive green
clears history. Entries are pruned 24h after their PR stops being enumerated,
not on the first pass that misses it.

Dependency bots (`renovate[bot]`, `dependabot[bot]`, `mergeraptor[bot]`) are
not agent authors: their red PRs are not fix loops to break.

## Consequences

The fleet stops spending cycles on fix loops that are not converging and gives a
human the evidence needed to unblock the PR. The ledger is deterministic and
language-agnostic: it keys on CI state, head SHAs, and elapsed time; the one
agent input is a fixer's note reporting a decision blocker on a 085-parked
head, which only pauses re-dispatch on that head. The trade-off is that some
recoverable failures will require
manual label removal after the cap, and stale/failure detection depends on the
quality of CI observations and excerpts available during enumeration.
