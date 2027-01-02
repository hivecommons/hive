# When the hive asks a person

The hive takes an issue from filing to merge by itself. It asks a person for a
decision in five cases and no other, shows three more things as a plain
"Waiting for you" line, and does everything else itself. This page is the rule,
where it lives in the code, its settings, and what changed for the dashboard
and the comment commands.

The rule is one package, `pkg/askpolicy`. Nothing else in the hive may conclude
that a person is asked. One exception is wired in behind a setting: the
forge-neutral verdict evaluator `stageengine.Evaluate`
([hivecommons/hive#28656](https://github.com/hivecommons/hive/issues/28656))
also concludes asks, and with `decisions.board_verdict: evaluate`
([hivecommons/hive#28657](https://github.com/hivecommons/hive/issues/28657))
the board and the decision endpoint read its verdict — the ask, the buttons,
the hold, readiness and the row's words — instead of the answers this page's
rule gives the row pipeline. Its disagreements with this rule were listed for
the owner in
`src/pkg/stageengine/testdata/evaluate_differences.txt` — the ask halves
compared over the PR golden corpus, an issue precedence matrix and scripted
scenarios, each on the same facts Evaluate read — and the owner settled each
one before the wiring; the row words the verdict gives are pinned by their
own goldens
(`src/pkg/workflowmodel/conformance/testdata/rows/row-verdicts.golden`).

## The five decisions

| kind | when |
|---|---|
| `pr-security` | A security flag stands on a pull request: the Sentinel flag (its blocking label; an informational notice on a trusted author's pull request is not one) or the sensitive-path decision gate, once the review has passed on the current head; or the hive's own security review perspective returning "requires a person" on a head that is otherwise ready. The row shows the reviewer's own question, whole, with "High risk" when the reviewer marked it so. Also a pull request whose changed files or reviews the hive could not read at all, so it cannot tell whether the change is security-relevant. |
| `pr-untrusted-author` | The author is an outside contributor and the pull request is otherwise ready: its review finished with no change request, CI is green, it merges cleanly, it is signed off. An author without write access is this case, unless a merge lane trusts them (a registry tier the contributor lane accepts): the board asks the lanes' own rule, so a trusted author's pull request that only waits its turn asks nothing. A trust hold on the person behind the work (the reporter-trust hold, a self-authorization hold) is this case too and asks as soon as it stands. Once a person approved the head, it is not asked again. |
| `issue-triage` | The issue's triage has not been accepted. |
| `issue-choice` | The hive proposed options or a recommendation and a choice is owed. A decision that policy reserves to a maintainer (a sign-off waiver, branch protection, repository governance) arrives as a proposal with a recommendation, never as a bare "a person must decide". |
| `pr-hive-may-not-merge` | The pull request is ready and is of a kind the hive may not merge by itself. The row reads "Ready: the hive may not merge this kind" and offers the merge — except `level-gate`, which asks what it waits for with a **Release** button instead (see its bullet below, [#28341](https://github.com/hivecommons/hive/issues/28341)). |

The kinds the hive may not merge by itself are a fixed list: `workflow-files`,
`tests-removed`, `manual-merge-policy`, `branch-protection`, `merge-method`,
`auto-merge-off`, `breaking-change`, `policy`, `human-merge-path`,
`forward-merge`, `adopters-file`, `level-gate`.

The last three are stated from what holds the pull request back. None of them
opens or closes a merge gate:

- `forward-merge`: a same-repository forward-merge branch that only a
  maintainer's merge commit can land, or whose sign-off check is red (no fix
  lane may rewrite the commits it carries, so the red sign-off is not sent
  back).
- `adopters-file`: the self-satisfy lane left an ADOPTERS-file change to a
  person on a repository where Tide gates the merge. The record covers that
  head only, and the ask ends once both approval labels are on.
- `level-gate`: the level gate's hold is the only hold on a head that is
  otherwise ready. A head that is not ready goes on with what it still needs:
  the label stops the merge, not the work.

`auto-merge-off` is also stated from the repository itself, not only from a
lane's reason: the board reads the level in force for the repository and its
auto-merge switch, and below the level where the hive merges no merge lane
runs to give a reason. A ready pull request there asks for its merge by name
— "a person merges it", with why — instead of joining a merge queue that
never takes it. Once a person approved the head, it is not asked again.

A review that ends on a question for the owner (a policy call the author
cannot answer: the reviewer's decision question) is the choice case on a pull
request. The row's reason is the question itself, with logins written without
an at sign. It is never turned into a change request, and "Let hive decide"
never relays it to the author. The dialog shows the question with its options
and offers "Answer the question"; an answer is marked as recommended only
when the question itself names one (hivecommons/hive#27736).

A pull request asks only when nothing mechanical is left on it, with these
exceptions, all deliberate:

- **A security flag where no review is coming.** A flag waits for the review
  like any other ask. On a hive with no reviewer it asks once the head is
  otherwise ready. It does not wait for the base branch to stand still.
- **A trust hold on the person behind the work.** Nothing is worked on until
  the owner admits them.

- **CI that cannot start.** GitHub holds the workflow run until a maintainer
  allows it. For an outside contributor the hive never allows it itself,
  because the run executes the contributor's code. For a trusted author, or a
  trusted bot on a branch of the repository itself, the hive allows it, once
  per head, unless the pull request changes a workflow file or a sensitive
  path, or GitHub refuses. Where the hive does not, the row reads `CI · held`
  and asks "Allow CI to run on this pull request?" with the author, the files
  and one button, "Allow CI to run"; approving allows the run only, and
  the row asks again as the ordinary `pr-untrusted-author` case when the head
  is ready. This is the one case that asks twice.
- **A push after a maintainer's change request.** The reviewer checks the
  standing review's points against the new head and records each point,
  whether it is done, and the evidence in the review verdict. The row shows
  the count, for example "2 of 2 requested changes done". The count covers
  only the requests the hive could read in full: where the read could not
  account for every standing request — a second maintainer's request still
  unanswered — the row keeps its ask even with every recorded point done, and
  the hive does not dismiss reviews on such a read. An outstanding point goes
  back to the author through the normal fix path. A ready outside
  contributor's PR still asks for the ordinary outside-contributor decision.

  For the hive's own PRs and maintainers with the merger role and repository
  write access, the default is "Review, fix pushed" and the original reviewer
  is asked to look again. With dismissal enabled, the hive can clear the stale
  reviews after every point is done. It rereads the standing reviews, checks
  the current head and author, and records the reason on GitHub and in the
  audit log. GitHub's merge rules still apply.

### Requested changes come first

A pull request whose current head owes changes asks nobody to decide,
whatever else stands on it
([#28794](https://github.com/hivecommons/hive/issues/28794)). The changes are
owed when a review perspective of the hive, or a person whose review blocks the
merge, asked for them on the current commit. A perspective's request counts even
when its findings are all rated low, if the row would otherwise ask a person. The rule is one function,
`askpolicy.Facts.FixOwed`; the row's column, its buttons, its reason, the
"Your turn" count and the decision endpoint all read it.

- The row reads `PR in progress · fix owed` and says who owes the fix: the
  author, or the hive's fixer. The usual send-back and takeover clock run.
- An open security or trust question is not dropped. The next commit is reviewed
  again, and the question is asked once that review has passed.
- A person's own "request changes" review is that person's answer to an open
  question.
- A new commit clears the request and goes back to review.
- The self-merge hold of an open question stays in place the whole time.

A blocking review whose commit the forge does not name counts as made on the
current one, so it stays owed until its reviewer withdraws it or approves, or
the stage engine has seen the push that answered it.

Rows no worker can move keep saying so: a hold, `needs-human`, a pull request
the adjudicator has, a worker's report that it cannot do it, and a fix cycle
that is spent.

### Parks lifted at their source

Under `enforce` the stage engine no longer derives `stage/085-needs-decision`
for two reasons the rule asks nobody about:

- A pull request whose linked issue waits on a decision stays at
  `stage/050-review-pending`, or `stage/060-reviewed` once approved, with the
  issue in the reason. The question is asked on the issue. The linked-issue gate
  still keeps every lane and the merge relay from merging it.
- A head the merge queue keeps rejecting goes to the author's fixing stage, as
  red CI does. The lanes and the merge relay hold it until the slow retry, a new
  head, a new base tip or an approval.

A linked issue's hold, and every reason the pull request has of its own for a
person, park it as before. Under `report` and `off` nothing changes.

In every mode, a pull request that has something to fix is not parked over a
question about what it changes. A reviewer's change request sends it to its
fixing stage, and so does red CI. Where the base branch requires no check by
name, every red check counts. The question is asked once a new commit has passed
review. A person's hold, a trust hold and a linked issue's hold still come first.

### Still parked

The other lane reasons that derived `stage/085-needs-decision` before still do,
in every mode. What the rule does settle is what the row says: a pull request
whose issue waits on a person waits on that issue, one whose issue is on hold
waits for that issue (it is not on hold itself; the hover names the issue),
and a head that owes a review verdict is an unfinished review, the
hive's own work.

When a trusted author's pull request is stopped by its linked issue and also
owes a security decision (a sensitive path, the Sentinel flag), the lane
reports the security decision, so the parked issue does not hide the ask.

Where the rule says nobody is asked and GitHub still parks the item, the row
says what is true of it
([#29211](https://github.com/hivecommons/hive/issues/29211)):

- **A pull request in progress, or one whose review has not passed,** asks
  nothing, whatever parks it. It says what the hive does next.
- **A pull request whose review is finished, an issue at
  `stage/045-needs-decision`, or a parked issue a worker left an open question
  on,** keeps the question it was parked with. An approval can leave a parked
  issue at an earlier stage, so the worker's report counts there too — unless
  the note names its next step ("…; recommended: …"), which is no choice for a
  person: that park is the hive's to clear
  ([#26111](https://github.com/hivecommons/hive/issues/26111)). Its
  outcome reads `parked`, and the hover says "Still parked on GitHub (<reason>).
  Once the park is lifted: <the next step>". A reason the rule does not know
  lands here, so an unknown reason on a finished pull request fails towards
  asking.
- **Any other parked issue** is stuck: no lane will move it and there is no
  question to answer. It is counted under **Stuck**, and its menu still lets the
  owner act.

These rows are counted under the consistency rule `ask-outside-the-rule`.

### The hive's own open pull request comes first

Before an issue is parked on a choice, handed to the adjudicator or called
stuck, the park gate looks for the hive's own open pull request that closes the
issue. When there is one, drafts included, the issue is not parked: it moves on
that pull request, and an agent that asked for a decision is told to continue
there. The park goes ahead as before when:

- the ask is triage, a plain "Waiting for you", or any ask on a pull request;
- the agent's question is on a risk only a person may take, or on a step only
  the owner can do;
- the pull request only mentions the issue (`Refs #N`), is somebody else's, is
  stalled, or carries a person's hold or a `do-not-merge` label;
- the open pull requests could not be read.

Like every refusal it takes effect with `mode: enforce`; `report` audits it.

Opening a pull request makes the same check whatever the mode is. The hive's
own draft that closes the same issue, and its own pull request on the same
issue with overlapping files that is waiting on the owner's answer, take the
new work instead of a second pull request.

## Waiting for you

Shown as "Waiting for you: <what>", with no decide pill and no "Let hive
decide":

- a contributor asked the owner a direct question;
- a security finding is held for private reporting that the hive cannot file;
- something only a person can physically do: a secret, a certificate, a real
  call, a submission to an outside service that forbids automation.

Two of these waits hold a pull request that would otherwise read as moving. They
are also on the list of what waits on a person, with no button to approve:

- the merge gate holds it on a failed or cancelled run of an optional workflow
  (`ci-failed-run:`, [#29193](https://github.com/hivecommons/hive/issues/29193));
- a security flag keeps the hive from updating or taking over a fork
  ([#29176](https://github.com/hivecommons/hive/issues/29176)).

"I will do it" in the dialog of such a step puts the item in this state too:
the row reads "Waiting for you: you said you will do this" until another
decision, a new head or a new stage.

"Let hive decide" does not send an issue round. Where the policy would only
take the decision it took before, and the issue came back without a pull
request of its own merging, nothing is decided again: the press answers
"Nothing changed", with why workers stopped, and the row becomes "Waiting for
you" with that reason. Once a pull request did part of the work the same
decision may be taken a second time, never a third. A direction of your own
starts afresh.

## Never an ask

For each of these the hive takes the next automatic step. The steps are a
closed set: `rerun-ci`, `rebase`, `ask-author`, `send-to-fix-lane`, `adopt`,
`redispatch`, `release-claim`, `extend-claim`, `open-pr-from-branch`,
`recheck-dependency`, `check-requested-changes`, `propose-choice`,
`close-superseded`, `retry-read`, `merge`, `dispatch`, `wait`,
`escalate-to-adjudicator`.

| situation | what the hive does |
|---|---|
| Red, cancelled or flaky CI; a worker reporting that the head needs no change | Re-runs the checks, then sends the pull request to its fix lane (its own) or tells the author and takes it over on the normal clock (anybody else's). |
| A merge conflict or a stale base | Updates the branch, then the same fix order. |
| A sign-off the author can fix | The fix order. |
| A maintainer's change request | Waits for the author under the takeover clock. |
| A review perspective other than security asking for a person, with no question for the owner | Treated as changes requested and sent back with that perspective's reason. |
| A lapsed or silent claim | Released at its limit; kept while its holder shows signs of work. |
| A worker's branch with no pull request | Finished work: the hive opens the pull request. Never an offer to close. |
| A blocked dependency | Waits, naming what it waits for. Past 14 days on a blocker, or 60 on an outside event, the hive re-checks the dependency. |
| An idle or superseded draft, a failing bot pull request | The fix order, or closed as superseded. |

### One CI failure on several pull requests

The hive counts open pull requests in each repository by failing check and
error signature. Each group must reach the threshold on its own (three by
default, `limits.shared_ci_failure_min_prs`). If two pull requests fail
`test` with one error and a third fails `test` with another, neither group
reaches three.

The signature is the check's first failure message in the annotations,
lower-cased and with each run of digits replaced by `#`. A pull request with
no readable error counts with the check's largest group. If none has a
readable error, the hive counts by check name alone. A head that goes green
or is pushed leaves the count at once.

When every red check on a pull request has a shared failure, the row reads
"waiting for the CI fix" and names the check. Once the failure is tracked, it
also names the `[shared-ci]` tracker and its fix pull request ("build (#12,
fix in #15)"). The hive skips the fix lane,
the stuck count and any ask for that pull request. A pull request with a red
check of its own still needs a fix.

A check red on the base branch counts the same way with a single pull
request: the base itself proves the failure is shared, so the hive files one
`[shared-ci]` tracker for it (after the same 30-minute settle) and the pull
request's wait reads that its base branch is red, naming that tracker.

The tracker is the one fix task. Checks that fail on the same pull requests
share one, and a different error in the same check gets its own after the first
closes. When the fix closes the tracker, or its check passes on the base again,
the hive re-runs the failed jobs on the waiting pull requests, a few per pass.
If the fix changed the build files, the hive updates its own pull requests from
their base instead. See
[shared-CI tracking issues](operator-reference/sweeps-and-operations.md#shared-ci-tracking-issues-shared_ci_issues)
and the
[rerun sweep](operator-reference/sweeps-and-operations.md#shared-ci-rerun-sweep-shared_ci_rerun).

### Stuck

When every step that applies has reached its bound, the item is handed to the
hive's adjudicator, and after that it is **stuck**.

The adjudicator rules only on the hive's own pull requests. Under `enforce`
that hand-off is recorded with `hive/adjudicating` and nobody is told. The
record is dropped when the ruling lifts `needs-human`. It becomes `hive/stuck`
when a ruling leaves the item where it is, or when none arrives within four
hours. An item no adjudicator can rule on is stuck at once. While handed off,
the row reads as the hive's own work, not as parked.

Stuck is the hive's own failure, not a question:

- the chevron reads "<stage> · stuck"; the hover says
  "Stuck: <what stood in the way> (tried re-ran CI 3 times, sent it to be
  fixed, handed it to the adjudicator)"; there is no decide pill, no lead
  button and no "Let hive decide", since the hive has no further step;
- it is counted apart, on the health line and beside the "Your turn" count;
- the owner is told once per item (a dashboard alert and the configured
  notification), so it is never silent; the `hive/stuck` label is the record
  that he was told, so a restart does not tell him again;
- the row's menu still lets the owner open it and act.

News from outside the hive also ends it. In `enforce` mode the hive checks
stuck items on the issue un-park sweep, and a person's comment, or a push to
the pull request that is not the hive's own, made after the item got stuck
takes off `hive/stuck` and the hive's park label, so the lanes pick the item
up again (audit line `one_rule_stuck_lifted`). Nothing is lifted when a person
applied `hive/stuck` or the park label, when a person has since given a `/hive`
command (the command decides), or while a security flag or an unsettled
supersession holds the pull request. A `hold` is never removed.

A stale draft of the hive's own whose turns are spent (with the
[retries](simple-workflow.md#a-pull-request-workers-cannot-move-is-retried-not-asked-about)
on, offered to workers again after a pause; with them off, offered to no worker
again on this head), one that a worker reported it cannot move (offered to no
worker again on this head either way), and a waiting contributor pull request whose adoption the
engine holds, also read stuck, with that reason, without going through the
adjudicator. This is only how
the row reads
([hivecommons/hive#27710](https://github.com/hivecommons/hive/issues/27710)):
no `hive/stuck` label and no notification. It is counted as **Stuck** and ends
when someone pushes to the draft or closes it.

## On GitHub

| label | meaning |
|---|---|
| `stage/085-needs-decision` | The record that a pull request asks. |
| `stage/045-needs-decision` | The record that an issue asks. |
| `sentinel-alert` | The security check's flag. |
| `needs-human` | No longer written by the hive as a question. A person may add it: it is that person's hold. The hive writes it only together with `hive/stuck` or `hive/adjudicating`, as the signal that takes the item out of the lanes. |
| `hive/adjudicating` | A pull request handed to the adjudicator, which has not ruled yet. Not the stuck state: nobody is told. |
| `hive/stuck` | The stuck state. Lifted together with the label that parks the item (an approval, a decision, the row's menu), or by a push or a person's comment made since. |

A label that parks an item on a person is written only through the park gate
(`github.Client.ParkForPerson`). A write that did not go through it is dropped
and audited (`one_rule_park_label_dropped`).

## The health line

At the top of the activity monitor:

`Moving 74 · Your turn 4 · Waiting on something else 11 · Stuck 2 · 3 PRs failing for over 6 h`

Each count but the last filters the table, and every row is in one count
([#28903](https://github.com/hivecommons/hive/issues/28903)). The failing
count is the exception: it is not a filter, and a pull request workers have
been failing on for longer than the longest retry pause
([#28269](https://github.com/hivecommons/hive/issues/28269)) is in another
count too:

- **Moving**: the hive is taking a step, or the row is in a queue that ends by
  itself. A row whose facts the hive is checking again counts here; the row
  itself says "checking", and the hover says how many there are.
- **Your turn**: the decisions that wait for you. The number is the length of
  the one list behind the "Your turn" button, the menu badge and the Flow card,
  and pressing it is pressing that button. The hover splits it by kind. Two
  issues that share one pull request's question are one decision.
- **Waiting on something else**: a blocker, an outside event, a step only you
  can take outside the hive, or an item still parked on GitHub that asks
  nothing. None of these rows has a question to answer. The hover names the last
  two.
- **Stuck**: the hive ran out of steps.
- **3 PRs failing for over 6 h**: pull requests workers have been failing on
  for longer than the longest pause between two rounds of retries. Each is in
  another count too, and this one does not filter the table.

A row on hold is in no count. Only a non-zero "Stuck" is coloured.

## What a row says

A row that needs nothing from the owner gives him nothing to read.

| chevron | when |
|---|---|
| `Open`, `Actionable`, `Claimed`, `PR in progress`, `CI`, `Review`, `Merge queue` | The stage alone, for anything moving normally. A pull request not yet in CI or review is "PR in progress"; there is no "PR waiting" or "Review waiting". |
| `CI · 53/78`, `Review · 3/5`, `PR in progress · 90/95` | A progress count, where one is counted. A draft stays at "PR in progress" and shows its head's checks there. |
| `· hold` | A person put this item on hold: its own `hold` label. A pull request never reads "hold" because the issue it closes is held or blocked; it waits for that issue, and the hover names it. |
| `· blocked` | It waits on something named. On a pull request, for a step only the owner can take, which the second line says. |
| `Review · passed` | Every reviewer has answered and none asked for changes, whether or not the row asks, and also when a reviewer says a person decides. A security icon follows when a security sign-off is what it waits for. |
| `Review · changes requested` | One of the review's perspectives asked for changes on this head. While the hive has not taken the verdicts together yet the row keeps the words; once they are taken and the verdict asks for changes, the row moves to `PR in progress · fix owed` and asks nobody ([#28794](https://github.com/hivecommons/hive/issues/28794)). Any other reads their count, `Review · 5/5`. |
| `Review · n/5`, or bare `Review`, with a security icon | A security flag asks for the sign-off once the review has passed on this head — on a hive with no reviewer, once nothing else is owed — and not before ([#28794](https://github.com/hivecommons/hive/issues/28794)); while nothing is counted yet the row reads bare `Review`. No merge is offered. |
| `· stuck` | The stuck state. A stuck issue stands at `Actionable`, never at `Claimed`. |
| `Claimed` | The holder commented, committed or opened a pull request inside the no-output window, the holder's relay session is writing output while its heartbeat stays fresh, or a person claimed it. |
| `Open · blocked` | It waits on an item it names that is still open, read from GitHub at every listing and before every claim, not remembered ([#29179](https://github.com/hivecommons/hive/issues/29179)); the label alone keeps no worker off, whoever put it on — to keep workers off an issue whatever it waits on, use `hold`. The line says until when or for what: the marker's date and reason, or the worker's own report. |
| `Open` | Nobody is on it and nobody is asked. The line under the title, and the hover, say what it waits for: the merged pull request that covers it while the hive checks whether to close it, *Waiting: no worker is offered it:* and the reason, or how long it has been on offer and how many workers gave it back. |
| `Claimed · waiting` | Handed out, and no worker has shown up on it yet. |
| `Claimed · starting` | Its worker's session is connected and has shown no comment, commit or pull request yet, and its output is not changing; a heads-down session that is writing reads plain `Claimed`. |
| `Claimed · quiet` | The same, for longer than `governor.claims.quiet_after_fraction` (default one third) of the item's no-output window (`governor.claims.no_evidence_release_s`, or `governor.claims.no_evidence_release_large_s` where its assigned task wears a large size label). The holder's relay is still heartbeating; a session that reports `task_state: working` while its transcript keeps advancing reads plain `Claimed` ([#29473](https://github.com/hivecommons/hive/issues/29473)). |
| `Claimed · stalled` | The holder's relay renewed the claim and then lost its heartbeat — no live connection works the item any more. The claim's own expiry and the liveness reaper take it back; nothing is asked and nobody waits on it ([#29473](https://github.com/hivecommons/hive/issues/29473)). |
| `Actionable · releasing` | A claim that showed no work inside its window; the hive is taking it back. |
| `PR in progress · fixing` | A worker is on it. |
| `PR in progress · conflicts`, `· draft`, `· fix owed`, `· waiting` | Nobody is on it: it conflicts with its base; its author has not marked it ready; a red check or requested changes need a fix; nothing is known to be owed. The first that applies is shown. A draft whose checks are counted shows the count in place of `draft`. |
| `PR in progress · stuck` | Something is owed and no worker is offered it, because one reported that it cannot do it. It comes before the words in the row above, except on a draft, which reads `· draft`. The hover has the report. |
| `· checking` | A pull request whose checks on the current head are not known: missing, stale or another head's. Never "passed", and never on a draft: it waits for its author whatever its checks say. |
| `CI · held` | GitHub holds the workflow runs until the hive or a maintainer allows them. No check is on its way. |

"Passed" and an approval need positive knowledge that the checks on the pull
request's current head are green: the required checks passed, or, where no
required set is known, every check that reported passed and none is red or
pending. A repository with no CI has nothing left to pass: where the hive read
the base branch's policy and it requires no check, and read the head and found
no check run and no commit status on it, the row reads as if CI were green.
Checks that are running read `CI` with their count. Checks that are
missing, stale or another head's read `checking` and the row offers no
approval. A row an earlier derivation resolved to "Review, passed" against
this is counted (`passed-without-green-ci`, expected to be zero) and corrected
in the same pass, in `report` mode too (`passed_needs_green_ci`). An ask the
rule makes ahead of readiness (a security flag, a trust hold) stays, and
the chevron says how far the review has got until the review has passed.

A reason to act and its buttons appear together or not at all. While the head is
still being tested or reviewed, or an answer is being carried out, the row says
what it waits for and asks nothing. A fact the hive has not read is "checking":
never "passed", and never a question. The hive asks a person to look at
something it could not read only when the read has failed for 30 minutes.

When a pull request needs nothing but a re-run of its checks and GitHub does not
let the hive start one, no worker is offered it. The row stands in the CI stage
as "CI · needs a re-run", with **Re-run on GitHub**, which opens the failed run,
and **Let hive decide**, which asks for the re-run once more. The dashboard does
not press Re-run for you: its sign-in only proves who you are and holds no GitHub
write access. When the same check fails again after a re-run, the failure is
real: the pull request goes back to a worker as red on that check, and nobody is
asked for another re-run.

A row that stands still because the hive lacks a permission says which one, on
which repository and what ends it, on its second line and in its chevron's
hover: "Blocked: the hive is not allowed to re-run CI on acme/api (its GitHub App
has read-only access to Actions there, and the repository has no re-run
workflow). To unblock it, press Re-run on GitHub, add
.github/workflows/ci-rerun-request.yml to its default branch, or grant the App
Actions write." Held CI runs, a merge that changes workflow files, the hive's own
required check and a fork the hive may not push to are worded the same way
(`permission_block.go`).

The hover of a claim says who holds it, how long ago the holder last showed
anything (or "none yet") and when the hive takes it back. The hover of a pull
request in progress says what it owes, who has it or who it is offered to, and
when the hive takes it over.

Every chevron label, its suffix included, is drawn in the one standard text
colour of its state (lit or not). Meaning comes from the word, never from a
colour: no chevron is styled by its fact or suffix.

No clock time, no name and no reason is printed on the chevron. What the row
waits for, who has it and what happens next are sentences on the chevron's
hover, from the same answer the row is drawn from. The second line under the
title ("Why you: ...", "Waiting for you: ...") appears only on a row that asks
one of the five decisions or shows a plain wait.

A time the hive names is a promise it keeps or restates in the pass in which
the time passes, and overdue is never a resting state: a step whose time has
passed either runs — a takeover past its deadline reads that the hive takes it
over on its next sweep, a bot's or in-flight recheck restates its time in the
pass that reads it, an offer past its limit is handed out first so the next
worker that frees up takes it — or the row is stuck with the reason no worker
can take it, which an offer past its limit that no relay can be handed reads
as (a lane worker that polls the lane can still take it).
No row shows a time already past as a promise; a row that would is counted
(`wait-deadline-in-the-past`, expected to be zero), and the one wait that may
show a past time is the hive's own close of a replaced pull request, whose
lateness the supersession sweep owns. A draft whose idle limit ran out and that
the lane still does not offer now says what holds it and when the hive looks
again.

Only a draft the hive's own App opened is offered to a worker once it rests. A
draft under a person's login (an owner's account, a maintainer's relay) is its
author's: it waits for the author. Another contributor's relay draft follows the
takeover clock; no takeover runs by itself on a person's own draft, or on one
under an owner's or authorized user's login, so its row names no time (except
where the repository opted into the person takeover timer). A hive draft the
lane is not offering to a worker on this head reads "stuck", with the lane's
reason — where its turns are spent and the
[retries](simple-workflow.md#a-pull-request-workers-cannot-move-is-retried-not-asked-about)
are on, only until the pause ends and it is offered again; so does a row on
offer past its limit that no relay can be handed, with that reason.

The hive withholds the decision and its buttons when it cannot refresh a fact
within its [age limit](dashboard-sections/activity-monitor.md#payload-freshness-and-stage-engine-reference).
After a restart, a row is shown as it last was, with its decision, while the
saved facts it relies on are within those limits; past them it offers no
decision until the hive has read it again. When no row can be shown that way,
the one line above the table says the hive restarted and is reading the board
again. If the merge
ledger records a merge newer than the last reading of the pull request, the
hive drops that row on the first check. A later webhook confirming a reopen
keeps the row ([#27710](https://github.com/hivecommons/hive/issues/27710),
[#27873](https://github.com/hivecommons/hive/issues/27873)).

## What a person can do to a row

| row | buttons (only on a row that asks) | menu (every row; a blocked issue's opens with Unblock) |
|---|---|---|
| Pull request | Approve and merge, Let hive decide | Send back with a note, Close, Hold |
| Issue | Approve, Let hive decide | Send back with a note, Close, Hold |
| Issue wearing `blocked` | Approve, Let hive decide | Unblock (the approval, which takes the label off), Send back with a note, Close, Hold |

### Deprecated row actions

The dashboard no longer offers these. The API and the admin tools accept them
for one more release.

| action | use instead |
|---|---|
| `decide:delegate-all`, `decide:delegate:rerun` | Let hive decide |
| `gate:confirm-sentinel`, `decide:queue-merge` and `decide:merge-now` as separate choices | Approve and merge |
| `gate:request-changes`, `gate:decide` | Send back with a note; the chooser on Approve |
| `decide:close-read`, `decide:close-deferred`, `blocker:close-partial` | Close |
| `decide:adopt`, `decide:adopt-now`, `decide:reroute`, `decide:release-queue`, `decide:release-filed-for-help`, `decide:give-back-to-agents`, `wf-dispatch`, `blocker:handoff`, `blocker:patch`, `blocker:wait`, `blocker:recheck`, `retry` | Nothing: the hive chooses who works on an item and when |
| `claim:release` | Nothing: a quiet claim is released at its limit |
| `needs-human`, `sha-waive`, `sha-restore` | Hold; Approve |
| `open:filed-for-help-setting` | The setting itself |

### Comment commands

The hive's help notices list `/hive approve`, `/hive decision <option>` (where
options exist), `/hive note <text>`, `/hive close` and `/hive hold`. The
parsers for the last three are tracked in hivecommons/hive#27697; until they
land the older commands (`/hive decision <text>`, `/hive done`, `/fixed`,
`/close`) keep working and are deprecated.

## Settings

All under `decisions.one_rule` in `hive.yaml`. Unset, each has its default.

| setting | default | meaning |
|---|---|---|
| `mode` | `report` | `report`: nothing on GitHub is refused or rewritten; every park the rule would refuse is audited (`one_rule_park_would_refuse`). The rows already say what the rule says, in `report` as in `enforce`: an ask has its pill, its buttons and its sentence, a row the rule does not ask about has none, and an item GitHub still parks keeps its ask until the park is lifted. `enforce`: the rule decides. `off`: the rule is not consulted. The default is `report` so a first deploy shows what would change before anything does. |
| `security_review_asks` | `true` | The security review perspective's "requires a person" is a security flag. Off, it is sent back like any other perspective's. |
| `send_back_non_security_verdict` | `true` | A perspective other than security asking for a person is sent back as changes requested. |
| `passed_needs_green_ci` | `true` | A row reads "Review, passed" and offers an approval only when the checks on the pull request's current head are known to be green. Running checks read CI; missing, stale or another head's checks read "checking". Applies in `report` mode too, since it corrects a row that says something untrue. A head the hive read and found no CI on, in a repository that requires none, counts as green. Where the branch policy cannot be read and nothing reports, the row stays "checking": set it to `false` there. |
| `dismiss_stale_change_request` | `false` | In `enforce` mode, allow dismissal of a stale maintainer review on a trusted author's PR after a complete, evidenced check. The review label and writeback gates also apply. |
| `upgrade_sweep` | `dry-run` | `dry-run`, `on` or `off`. See below. |
| `limits.rerun_ci` | `3` | Re-runs of failed checks per head. |
| `limits.rebase` | `2` | Branch updates per head. |
| `limits.fix_rounds` | `3` | Times one pull request is sent to the fix lane. |
| `limits.redispatch` | `2` | Times one issue is offered to a worker again. |
| `limits.shared_ci_failure_min_prs` | `3` | Minimum open pull requests in one repository that must fail the same check with the same error signature for the hive to wait on a shared fix. Unread errors count with the check's largest group. |
| `limits.blocker_wait` | `336h` | How long an item waits on a blocker before the dependency is re-checked. |
| `limits.outside_event_wait` | `1440h` | The same for an event outside the tracker. |

## The board and the decision endpoint read the one verdict

`decisions.board_verdict` in `hive.yaml` (not under `one_rule`) picks the
answer the activity monitor's board and the decision endpoint show
([#28657](https://github.com/hivecommons/hive/issues/28657)):

| setting | default | meaning |
|---|---|---|
| `decisions.board_verdict` | `legacy` | `legacy`: the answers the row pipeline works out today. `evaluate`: the ask, the buttons, the hold, readiness and the row's words come from the one forge-neutral verdict (`stageengine.Evaluate`, [#28656](https://github.com/hivecommons/hive/issues/28656)); the row carries it (`simple.verdict`), the "Let hive decide" dialog and the approval gates read the same answer, and the page renders it and works nothing out: each of the verdict's buttons runs the action the row menu already runs for its verb (Merge the merge, Request changes the direction, Close the close, Hold the hold or its release). A verdict in which the evaluator abstains is no answer: the row, its pill and the approval gate keep the legacy answer. The setting is the roll back: set it to `legacy` and the board is the old answer again. |

With `evaluate` on, a row whose verdict the ACMM cap changed names the level
in force for the repository ("a person merges it because this repository is
at L5", [#28678](https://github.com/hivecommons/hive/issues/28678)), and the
verdict's forge-neutral words ("change request") are shown with the
repository's forge's own noun. The evaluator's own words never name a forge.

A row the verdict does not ask about and does not hold keeps the presentation
the row pipeline settled — the review track's progress above all: its
perspective counts, its reviewing and passed states, its merge-admission
captions — because that presentation is the row's own telemetry, read from
the activities, and nothing else may move. The verdict still rides on the row
(`simple.verdict`) for the "Let hive decide" dialog and the approval gates,
and answers readiness. Only where the pipeline asked and the verdict does not
(one of the disagreements the owner settled before the wiring) do the
verdict's answer words replace the ask.

The same line covers a row that speaks for another item: an issue's row
carrying its pull request's ask and track is that pull request's
presentation, and stands as built — the verdict for the issue is not the
verdict for the row it shows. Such a row carries no verdict of its own
(`simple.verdict` stays unset), so the "Let hive decide" dialog and the
approval gates on it keep the legacy answer, as an abstaining verdict
keeps; the pull request's own row carries the verdict when it is on the
board. A row the verdict asks keeps the column the
pipeline's ask grammar settled when the pipeline asked too (triage asks at
Open, a held CI run at CI), and carries neither a park nor an answer the
pipeline left on it. And a wait the hive itself chose — a freeze window, a
shared CI incident — renders as motion with its reason, never as a blocked
marker: the deriver and the deferral lane word both as waits.

The old answer's code stays until the new answer has run on the owner's
hive; the copies in the page follow it out then.

## The worker lanes read the one verdict

`decisions.worker_verdict` in `hive.yaml` picks the answer the worker lanes
read for whether an issue is offered to a contributor, and to whom
([#28659](https://github.com/hivecommons/hive/issues/28659)). Every surface
that offers an issue to a contributor reads it: the websocket listing, the
websocket task selector that hands a relay its task, the Operations
ready-work queue, the role-work lanes, the claim check, the stale-claim
takeover and the board's withheld rows. The fix queue reads it for the pull
requests it holds (below), and the hive's own kicks read it too: the
scheduler's implementing kicks and the workflow hand-outs (below).

| setting | default | meaning |
|---|---|---|
| `decisions.worker_verdict` | `legacy` | `legacy`: the admission ladder alone, as before; no verdict is computed for the lanes. `report`: the ladder's answer stands, and each issue the one verdict would offer differently is logged (`worker verdict disagrees with the admission ladder`) once per change, so the offered sets of the old and the new answer can be compared on every pass before switching. `evaluate`: an issue the verdict hands to nobody, or to another worker, is withheld (`worker_verdict`, "The workflow's verdict does not hand it to a contributor"). The setting is the roll back. |

The verdict names a bound workflow's own agent profile when the workflow
hands the issue's state to it (its `dispatch`), so a contributor's machine is
no longer offered an issue the workflow gave to its own agent. hive-default
hands no state to a profile, so its answer does not change. The verdict is
read from the board's last build; an issue the board has no row for, whose
verdict abstains, or whose build is older than 15 minutes keeps the ladder's
answer. The ladder's transient gates (cooldowns, live holds, leases) still
withhold an issue the verdict would offer, and what only the asking worker
can settle (its capabilities, its repository scope, its quota) stays at the
claim. The setting is independent of `decisions.board_verdict`: with the
board on `legacy` a row's own verdict fields stay as built, but the board's
withheld rows carry the `worker_verdict` reason exactly as the lane's rows
do.

### The fix queue

The fix queue reads the verdict of each queued pull request's own board row.
A queued fix is the queue's to hand out when the verdict hands the pull
request to a fixing worker the queue serves: the hive's fixer, for a pull
request the hive opened, or the contributor whose pull request it is. Under
`evaluate`, a queued fix the verdict gives to anyone else (a bound workflow's
own agent profile, the reviewer, the rebase, the person who wrote the pull
request) or to nobody is withheld on the three surfaces that hand out fixes:
the relay hand-out, the role-work lane's fix-queue rows (`worker_verdict`)
and the claim that reads them. The fix stays queued, so it is handed out as
soon as a later build's verdict agrees, and the relay takes ordinary work
meanwhile. Under `report` the queue's answer stands and each disagreement is
logged once per change, with the item named `fix-queue <repo>#<number>`.

The queue's answer stands in every mode when the verdict is no answer: it
abstained, the board has no row for the pull request, the build is older
than 15 minutes, or the build is older than the item's entry into the queue
(the queue has seen a failure or a change request the build has not). A
queued fix that carries the author's recorded direction, or that a person
rerouted to a relay, is left alone too: either is a person's answer the
verdict does not carry.

### The hive's own kicks

The scheduler's implementing kicks (those of an agent that may open pull
requests) and the workflow dispatch pass's hand-outs read the same verdict
from the board's last build. Under `evaluate`, an implementing kick leaves
out an issue the verdict hands to someone other than a contributor (a bound
workflow's own agent profile, the closer) or to nobody, and the dispatch
pass does not hand an item to a workflow profile the verdict does not give
it to: the board, reading the item's full facts, holds it, asks a person
about it, or hands it to another worker. The item stays where it is, so a
later pass picks it up as soon as the verdict agrees. Under `report` the
kick goes ahead and each disagreement is logged once per change, with the
item named `kick <repo>#<number>` or `workflow-handoff <repo>#<number>`.
A kick that cannot open pull requests keeps every issue: it is not the
verdict's contributor.

The kick's answer stands in every mode when the verdict is no answer: it
abstained, the board has no row for the item, the build is older than 15
minutes, or the build is older than the item's last change as the kick saw
it. The owner's "Send to <profile>" path is a person's answer and does not
read the verdict.

The owner's acceptance condition for this step — scenarios in the
conformance suite for who is offered an item and who is refused, for every
shipped workflow, naming the ACMM level and the opener the way
[#28679](https://github.com/hivecommons/hive/issues/28679)'s scenario table
does — is delivered: `TestWorkerOfferScenariosAtEveryLevelAndOpener`
(`src/pkg/workflowmodel/conformance/offer_scenarios_test.go`) runs them at
every level and for every opener the table names, so an engine change that
moves who is offered an item, or who is refused, fails there. Switching the
answer the lanes read remains the owner's step: the offered-set comparison
the `report` mode logs runs on the owner's hive first, then
`decisions.worker_verdict: evaluate` takes it.

## The upgrade sweep

Before this rule the hive wrote `needs-human` for dozens of reasons. At start
the sweep lists every open item that still wears it and decides (once per data
directory when it runs for real):

- **kept** when a person applied the label (read from the label's own event;
  an item whose events cannot be read is kept), when the item asks one of the
  five decisions or waits for something only the owner can do, or when the
  label is what keeps a pull request out of the merge lanes (a security flag,
  an unsettled supersession, the stuck or hand-off record);
- **kept** when a person steered the item with a `/hive` command: a park the
  hive's account made on a person's command is that person's;
- **released** otherwise: the hive's own label is lifted and the lanes take
  the item up again. An item that really cannot be moved comes back as stuck.

A listing does not show a pull request's CI, review or author trust, so the
sweep reads them before it asks the rule about one. It also **keeps** a pull
request when:

- it carries a hold, `do-not-merge` or the decision-needed label, or the
  hive's notice of a reporter-trust or self-authorization hold;
- its author is not one the hive trusts;
- the hive's review left it to a person;
- the pull request, its reviews, its checks or the hive's verdicts cannot be
  read.

It also counts a person's standing change request and what a merge lane
already recorded for the current head, such as a kind the hive may not merge.
A released pull request that is ready and asks nothing can be merged by the
lanes, which keep their own gates.

Every item is written to `one-rule-upgrade-sweep.json` in the data directory
with its verdict, who applied the label, and what the rule says the item is
doing instead; each release is also one audit line
(`one_rule_upgrade_sweep`). Issues and pull requests are marked done
separately, so a hive that swept its issues before pull requests could be
swept still sweeps those once.

The default is `upgrade_sweep: dry-run`: the sweep writes the same report and
audit lines with the verdict `would-release` and changes nothing on GitHub. It
leaves no marker, so setting `upgrade_sweep: on` after reading the report runs
the sweep for real at the next start. With `mode: report` the sweep is a dry
run whatever this setting says.

## For contributors: adding something that waits on a person

Do not add a label. State what you know as `askpolicy.Facts`, call
`github.Client.ParkForPerson` (or `github.WithParkIntent` when the write goes
through a forge wrapper), and write only when it admits. If the rule does not
admit it, the item is the hive's to move: take the step the returned outcome
names. Two tests hold this: `TestOnlyTheParkGateWritesParkLabels` fails on a
park label written without the gate, and
`TestPersonStageReasonsAreKnownToTheOneRule` fails on a lane reason the rule
has no meaning for.
