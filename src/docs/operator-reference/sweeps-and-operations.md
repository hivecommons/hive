# Hive operator reference

[Contents](../operator-reference.md)

## Supersession sweep (`supersession_sweep`)

The supersession sweep (`src/pkg/github/pr_supersession_sweep.go`) looks for
open PRs whose claimed issue is already closed by a *different* merged PR. It
keeps one `<!-- hive:pr-supersession-sweep -->` notice per PR, edited in place.

- **Which issues count.** When the PR closes issues with a closing keyword
  (`Fixes`/`Closes`/`Resolves #N`), only those are candidates; a bare
  `Part of #N` / `Refs #N` reference is context and a closed parent reached
  that way never supersedes a PR. Only a PR with no closing keyword at all
  falls back to its branch-name issue and bare references. If **any**
  candidate issue is still open the PR is live work and the sweep leaves it
  alone — no notice, no label, no close (#12349: #12322, `Fixes` open
  #12117 and `Part of` closed #12080, was escalated to `needs-human`).
  A branch name carries only a number, so a `Refs`/`Part of` reference to
  that number in any repository (`fix/common-1688` with
  `Refs owner/common#1688`) means the branch is about that issue, and the
  PR claims nothing in its own repository by branch name.
  A dependency bot's branch (a `renovate/` head ref, or a Renovate,
  Dependabot or mergeraptor author) never claims an issue by branch name:
  Renovate and Dependabot name branches after the version they bump, so
  `renovate/registry.fedoraproject.org-fedora-43` is Fedora 43, not issue
  43, and the sweep no longer calls such a bump superseded by the PR that
  closed that issue (projectbluefin/utah#1494). A closing keyword in the bot's own
  PR text still counts.
- **A claim on an issue that does not exist is skipped.** When GitHub
  answers 404 or 410 for a claimed issue, the sweep logs `supersession
  sweep: skipped PR whose claimed issue does not exist` and moves on to the
  next PR. Any other error (rate limit, outage) still ends the pass, which
  the next pass retries.
- **A follow-up is not a duplicate.** A PR that was opened *after* the
  merged PR landed, and whose own title or body names that merged PR (`#M`,
  `owner/repo#M` or its pull request URL), was written knowing the issue was
  already closed: it reverts, extends or finishes the merged change. That
  merged PR does not supersede it, whatever the PR's wording about the closed
  issue reads as (a body saying `the pin PR is #300 (it closed issue #299)`
  parses as a closing claim on that issue). Both halves are required: a PR opened
  before the merge that names it was a competing fix, and a PR opened after
  the merge that does not name it lost the race without knowing; both are
  still superseded. The same answer reaches the dashboard's
  close-superseded decision and the pre-review and close-on-merge auto-close.
- **The closer must really close the issue.** When GitHub links no merged PR
  to the closed issue, the sweep looks up the PR behind the closing commit.
  That PR counts only if its title, its body or the commit message closes the
  issue outside code. A commit that merely quotes `Fixes #N` in backticks
  also closes the issue on GitHub, but its PR supersedes nothing.
- **Hive-authored PRs** are closed immediately at ACMM L6 when every file they
  touch was also touched by the merged PR. When they touch files the merged
  PR did not, the hive resolves the overlap itself instead of asking a person
  (`pr_supersession_resolve.go`): if the head is behind the base it requests
  GitHub's update-branch (`branch_update` effect) and waits for the new head;
  once the head is current it re-reads the files, and either closes the PR
  (nothing left, or only files the merged PR already changed) or rewrites the
  body's `Closes #N` to `Refs #N (closed by #M; this PR adds <files>)`, stamps
  `<!-- hive:supersession-resolved issue=N closer=M -->`, edits the notice and
  lets the PR continue in its lane. A refused update (conflict) is noted once
  per head and left to the fix lane. The hive's own earlier `needs-human` is
  released when it takes the resolution over; one a person applied is
  honoured and the PR is left alone. Below the repository's L6 level in force
  — a hive below L6, or a repository held below L6 by
  `project.repo_policies[].acmm_level` (#28676) — the PR is escalated instead.
- **Escalation goes through the stage engine.** Whenever the sweep hands a
  PR to a person (contributor PR with files the merged PR did not touch, or a
  hive PR whose repository's level in force is below L6) it adds `needs-human` *and* submits a `Parked` fact, so
  the PR lands at `stage/085-needs-decision` in the same pass — never a bare
  `needs-human` beside an active lane stage (#13782 wore
  `stage/050-review-pending` + `needs-human` until the next auto-merge tick).
  Only a closing claim (`Closes #N`) parks a contributor PR; a PR that merely
  references the closed issue (`Refs #N`, `Part of #N`, a branch name) gets
  the notice with the files named and no park. The sweep's own `needs-human`
  clears with its cause: when the supersession it announced no longer holds
  (issue reopened, claim rewritten, link downgraded to a reference) it takes
  the label off again (`supersession-sweep-released-needs-human`); a person's
  `needs-human` stays (hivecommons/hive#14155).
  The notice names the files the merged PR did not touch. Once the notice is
  on the PR, the sweep re-escalates only when the notice changes (a different
  merged PR or reason); clearing the label for an unchanged notice sticks.
- **A draft is swept like any other PR.** A hold label (`hold`,
  `do-not-merge/hold`, a configured hold label) or an exempt label stops the
  sweep from writing on a superseded PR; the detection is still recorded and
  the activity monitor row asks the operator, with **Close as superseded by
  #N** as its lead action. `do-not-merge/work-in-progress` is not such a
  hold: prow puts it on every draft, and it says the PR must not merge, not
  that it must stay open after a merged PR closed its issue. Before
  hivecommons/hive#27304 it counted as one, so a superseded draft got no
  notice and no close and waited for an operator who was never asked. Now it
  gets the notice like any other PR; whether the hive then closes it or a
  person decides follows `supersession_sweep.close_contributor_prs` below.
- **Human-authored PRs** get the notice and are surfaced to operators in the
  dashboard Review Queue and inbox (below); they are never closed automatically
  unless `supersession_sweep.close_contributor_prs` is set (and the repo is at L6).
  One exception: a registered relay's PR that the hive held as a duplicate of
  the PR that then merged is closed under the same guards when
  `supersession_sweep.close_held_duplicate_prs` (below) is set
  (hivecommons/hive#29023).
  With it set, the sweep closes the PR, a draft included, only when **all** of these hold: every
  file it touches was also touched by the merged PR; it is
  `size/XS`–`size/M` (or under 100 changed lines when unlabeled);
  the author has no unresolved review threads; review threads could be read;
  and `grace_period` has passed since the notice announced the window with no
  human (author or maintainer) comment or review comment after the notice. Any
  doubt keeps the PR open and rewrites the notice to say why.
- A closed PR gets the `hive/superseded` label and one
  `<!-- hive:pr-supersession-autoclose -->` comment naming the merged PR and
  its merge time, with "reopen if that's wrong". Reopening and commenting
  keeps it open on the next pass.
- **A reopened PR that is no longer superseded loses the close mark.** When
  the sweep finds an open PR wearing `hive/superseded` that it does not find
  superseded (its body was corrected, the issue was reopened, it turned out
  to be a follow-up), it rewrites its own notice in place to say the PR is
  open again and not superseded (keeping the issue and merged-PR lines of
  the earlier notice) and removes the label, in one pass
  (`supersession-sweep-cleared-superseded`). The sweep's notice is the
  attribution: a `hive/superseded` with no sweep notice beside it came from
  another close (adoption, re-author, duplicate-fix) and is left to that
  path. A held PR, a paused repository and a contributor's PR the write-back
  gate refuses keep the mark. A reopened PR the sweep still finds
  superseded is handled as before.
- Every human-authored PR the sweep detects as superseded — whether or not
  automatic closure is on — is tagged `superseded` in the dashboard Review
  Queue with a link to the merged PR, and the inbox recommends **CLOSE**
  (reason code `superseded_recommended_close`). A PR that also touches files
  the merged PR did not is shown as **REVIEW** instead (reason code
  `superseded_extra_files_review`, Review Queue reason
  `superseded_extra_files`), naming the extra files and recommending keep
  open; the sweep records which case it found as `reason=subset` or
  `reason=extra-files` (with `extra_files=`) in its audit detail. When auto-close is active the
  entry also shows when the grace window ends; otherwise there is no
  countdown. An owner can **Close now** (same comment, label and close as the
  sweep) or **Keep open**, which adds `hive/keep-open`; the sweep never
  auto-closes a PR with that label.

| Key | Default | Meaning |
|---|---|---|
| `supersession_sweep.close_contributor_prs` | `false` | Allows closing superseded human-authored PRs after the grace window. Off: they get the notice and a Review Queue close/keep-open decision, but are never closed automatically. On, at ACMM L6, it also covers drafts and other PRs wearing `do-not-merge/work-in-progress`, which the sweep skipped before hivecommons/hive#27304; a hold label or another exempt label still keeps the PR open for a person. |
| `supersession_sweep.close_held_duplicate_prs` | `false` | Allows closing a registered relay's PR the hive held as a duplicate of the PR that then merged, after the grace window, under the same guards as `close_contributor_prs` (every file touched by the winner, size gate, ACMM L6, write-back gate, keep-open label) but without that key (hivecommons/hive#29023). Off: the held duplicate gets the notice and a Review Queue close/keep-open decision like any contributor PR. |
| `supersession_sweep.grace_period` | `24h` (`DefaultSupersessionGracePeriod`) when 0/unset | How long a human-authored PR stays open after the grace-window notice. Changing it rewrites the notice and restarts the window. |

## Stage labels (`governor.labels.stage`)

The hive owns one ordered `stage/NNN-*` label per open issue/PR
(`010-actionable` … `100-merge-queue`), a `role/*` admission-tier label and
an `author/*` authorship label (`human` / `clanker` / `hive`; names under
`governor.labels.author`) on PRs, and a red `stage/stalled` marker when nobody
but the hive has touched an item for the stage's dwell — never while checks
run or the reviewer verdict is pending, those are waits on the hive and
surface as a `hive_held` count on the review queue instead;
`label:stage/stalled` across repos is everything a person has walked away
from. Backward stage moves are a one-line comment and the review queue's
transition history (the `stage/regressed` label is retired, #12534). Default
on; `governor.labels.stage.enabled: false` stops the reconciler,
`governor.labels.stage.dwell.<slug>` re-times a stage's stalled threshold,
`governor.labels.stage.stalled.require_quiet: false` measures the dwell from
stage entry instead of last activity (Settings → Labels). When a clanker
PR enters
`stage/072-returned-to-contributor` the hive keeps one nudge comment per PR
and reason class, edited in place for a new head or changed reason (re-nudged
once after `governor.labels.stage.contributor_nudge.renudge_interval`,
default = `auto_merge.nudge_repeat_after`, 72h; cap 2 per reason) and, for a contributor whose relay heartbeat is
within `governor.labels.stage.presence_window` (default 15m), pushes a `fix-pr`
interrupt to their relay session, bounded by the fix budget:
`contribute.max_parallel_fixes` caps the fix sub-sessions each relay
connection may hold (a contributor running several relays can hold that many
on each), while `contribute.min_focus_window` stays per contributor.
`governor.labels.stage.contributor_nudge.enabled: false` turns the nudge and
the relay task off. The nudge and the adoption below apply to `author/clanker`
PRs only; human- and hive-authored PRs just wait at 072. A red PR whose author
is unavailable is adopted (`governor.labels.stage.adoption.enabled`, default
on) — judged against live hub presence each sweep: relay offline for
`governor.labels.stage.adoption.after_offline` (default 15m) since its last
heartbeat, no contributor profile here for `adoption.after_unregistered`
(default 2h) since the first nudge, or online but silent for
`contributor_grace_online` (default 2h; `contributor_grace_offline`, 15m, when
the hub reports no presence). `hold`/`do-not-merge` blocks adoption, and so
does a `needs-human` or other `do-not-merge/*` label **a person applied**
(whoever applied it last on the pull request; the hive's own `needs-human`
parks and prow's `do-not-merge/work-in-progress` draft mirror do not —
hivecommons/hive#27407). The
author's repository role does not: clanker PRs are adoptable on disconnect
regardless of the owner's repo role
(`governor.labels.stage.adoption.maintainer_policy`, default `adopt`; owner
decision on hivecommons/hive#14524 — the PR a contributor's clanker opened is the
hive's to stand in for when that hive disconnects, maintainer or not).
`ask` holds a maintainer's PR for an owner: the activity monitor row says
"waiting on @author (maintainer, offline 26h) — adopt?" and offers **Adopt now**
(decision API `adopt`, which sets `adoption/supersede` for the next sweep; on a
row whose takeover clock has also run out, the one **Adopt now** offered is the
takeover's below, `adopt` + `force: true`, when that offer is live — switched
off or already spent, the ask's own `adopt` entry is the one that survives),
and adopts it when the question goes unanswered for as long as the author was
given (hivecommons/hive#27329; `adoption.ask_wait` sets a separate wait, and `"0"`
waits for an answer while the author's relay is connected, and an offline or push-held relay still gets `adoption.after_offline` from the question or its last heartbeat, hivecommons/hive#29304; a connected relay that pushes nothing and whose author says nothing on the PR still gets the idle wait `adoption.ask_idle` from the question or that word, hivecommons/hive#29407; one comment per head on the PR names the time; a release to the fix queue or a reroute
stops that, and `hold` stops it only while the label is on);
`never` keeps the earlier hands-off rule and releases any existing adoption
of a maintainer's head. Human-authored PRs stay unadopted under all three.
Dashboard: Settings → Labels → "When the PR author maintains the
repository". Whatever the policy and the clocks say, the row's ⋯ menu on a
072 / 071 clanker PR offers the operator **Adopt now**
(decision API `adopt` + `force: true`: supersede adoption on the next nudged
sweep, bypassing presence, grace, `maintainer_policy` and an earlier
Approve's admission; `hold` still stops it, and so does a `needs-human` or
`do-not-merge/*` label a person applied; marker `hive:adopted
reason=operator-forced by=@login`; the row shows *adopting… (queued)* and
drops the action until the copy opens — see *Adopt now always wins over an
earlier Approve* in [App self-merge sweep](README.md#app-self-merge-sweep-auto_merge)) and
**Reroute to another clanker** (decision API `reroute` + `to: <login>|any`:
the follow-up work goes to an online contributor clanker's fix queue as a
`fix-pr` interrupt — the same mechanism as the 072 nudge — with a
`hive:rerouted` note on the PR), and **Release to the fix queue**
(decision API `release-queue`, hivecommons/hive#25040): the takeover-free
alternative, which clears the adoption request, a queued Adopt now and a
pending reroute, then enqueues the PR as a holder-less fix-queue item any
relay, hive lane or person may pick up — the author keeps the PR and their
commits, and, unlike Reroute, it needs nobody online. The release and what
became of it are kept on the PR's stage record (hivecommons/hive#26254): a
hive restart puts a released PR no relay had taken back in the queue at the
next relay's `ready`, and the row says whether the item is still queued, a
relay is working it, or a relay's run ended without a commit (then it says
so at once and points at Adopt now or a second release; see
[What became of a release](../dashboard-sections/activity-monitor.md#hive-activity-monitor)).
A rerouted task the
target relay has not
taken within `governor.reroute.pickup_timeout` (default `30m`) falls back to
Adopt now by itself, with a system alert and a `repo_item_reroute_fallback`
audit entry; with no clanker online the Reroute item is disabled ("no
clankers online — use Adopt now"). All three are also options in the
Needs-human popover once the nudge grace has elapsed, and "Let hive decide"
picks Adopt now then (hivecommons/hive#15038;
[dashboard-sections.md](../dashboard-sections/activity-monitor.md#hive-activity-monitor)).
The one exception is a row a live worker holds (a role-work claim, a
worker-presence heartbeat or the live roster): it reads `Remediating`, shows
no waiting-on pill and offers no Adopt now until the holder lapses, and the
stall-fallback sweep still honours an adoption queued before the holder
appeared (hivecommons/hive#25903). While
the row waits at 071 / 072 its waiting-on pill also says whether the rework
has been picked up — `· no response`, `· queued` (on the clanker's fix queue,
N ahead), `· acknowledged` (activity on the PR after the request),
`· working` (the clanker relay took the `fix-pr` task), `· re-review pending`
(a new head, routed back to 050 on the next sweep) — from the stage record,
the PR list and the fix queue the tracker already holds, with no extra
GitHub calls (hivecommons/hive#15280). Push detection needs the head saved
by a nudge: a never-nudged 071 row has only a stage-entry time, so a push
cannot produce `· re-review pending` and may appear as `· acknowledged`
from PR activity instead. The stage engine still routes the new head to
050 on its next sweep (hivecommons/hive#15286). Every PR row in the CI /
Review column also carries push progress (hivecommons/hive#15784): the
stage record keeps `waiting_push_since`, `last_push_at` and `last_push_sha`,
booked from the `pull_request` synchronize / `push` webhook re-read and, as
a fallback, from the head change the next enumerate sees. While a 071 / 072
row waits the pill ends with the wait's age (`waiting on 👤 @user to push ·
38m`), muted-amber once past `dashboard.stage_tracker.waiting_push_stale_h`
(default `4`; `0` keeps the default, negative disables the tone). Once a
push lands and CI / the re-review for that head still run, the chevron
returns to the column's own word — stage only, the 👤 clears because the
ball is back with the hive — and the gray pill names the push: `@user
pushed abc1234 · 2m` (links to the commit), `adopted from @x's #N · pushed
2m ago` on an adopted row, `pushed abc1234 · 2m` on a plain CI / Review
row; the hive line reads `push seen 2m ago → CI/re-review queued`. A pushed
human-authored 071 / 072 row asks nothing of a person until the hive has
looked at the new head: no "Needs @author" decision, not counted as needs-
human (hivecommons/hive#16021). When the new head is red again and the
sweep returns it to 071 within one pass, the record keeps the original ask
and the push that answered it (`rework_asked_at`, `rework_pushed_head`,
`rework_pushed_at`), so the chip reads `· re-review pending` dated from the
push rather than `· no response` for a fresh ask on the very head the
author just pushed; a review verdict on that head is a fresh ask. When the
PR allows maintainer edits (`adoption.in_place`, default on) the hive adopts
it in place: `stage/074-adopted-by-hive`, the PR's own branch filed in
`ci-failing.json` as the hive's (`adopted: true`) for the scanner's red-PR
fix-first kick. On a later head change, forgeable git names/emails never keep
ownership: the hive follows the head only when GitHub links the commit to the
App bot (the stage store only remembers SHAs that already passed that
check); otherwise it hands the PR back as a contributor push
(`governor.labels.stage.adoption.strict_attribution`, default on; first deploys
without any repo evidence log and keep adoption) — unless an App bot or a
person with write or higher on the repository, not the author, pushed it:
that is a maintainer takeover and the adoption stands, with no nudge to the
author. Push-capable App-authored
agents use the App bot noreply email (keyed by the bot's GitHub user id, not
the App id) for git commits so fixer pushes normally carry that GitHub linkage while their commit name/sign-off still names the
lane. Once the hive's in-place head is green, reviewer-approved, DCO-clean
and soaked, the contributor lane merges it under the hive's own authority
(`contributor-lane:adopted-by-hive`) — the original author's trust tier is
not consulted, because the hive owns an adopted head
(`governor.labels.stage.adoption.auto_merge`, default on; `false` leaves an
untrusted contributor's adopted PR waiting for a maintainer `/lgtm`). If the hive cannot push in place, it
pushes `hive/adopt-<n>` at the contributor head, opens a superseding App PR
that preserves the author's commits, and — in the same pass — **closes the
original** with one note naming the copy and why ("Superseded by hive:
re-authored as #M … This PR is closed; if #M fails, hive reopens it."),
labelled `hive/superseded`, so one issue never shows two active PRs
(`governor.labels.stage.adoption.supersede.close_first`, default on;
hivecommons/hive#15135). A contributor head that **conflicts with the base**
(`needs-rebase` / `conflicting`) is first replayed onto `hive/adopt-<n>`
(a merge of the base); when that replay itself conflicts the copy still
opens, on the hive's own branch, and the fixer's rebase-resolve episode
takes it (`requested_by: adoption`, the same two-attempt guard as the
merge-train, hivecommons/hive#15104) — the row reads "Adopting · fixer
resolving conflicts". If both attempts fail the copy parks at `stage/085`
with `rebase-failed-twice` and the original (when still open) with
`adoption-stalled:rebase-failed-twice`; the Needs-human popover offers
**Adopt into fresh branch** / **Close as superseded**. A plain conflict
never hands a PR back to a contributor who cannot act (hivecommons/hive#15307):
an earlier attempt that opened nothing is re-admitted once the clanker has
stayed offline or unregistered for `governor.labels.stage.adoption.offline_grace`
(default 30m) since the attempt or its last heartbeat. (Without a fixer
wired the replay conflict is still terminal for the head: one note,
`supersede-conflict`.) If the copy is closed unmerged or its required
checks are red at two heads, the hive reopens the original, removes
`hive/superseded`, and parks it at `stage/085` with `adoption-copy-failed`
("needs a person"); at most one reopen per original per 24h. The note,
label, close and reopen are unsolicited writes on a contributor's PR, so each
first asks the write-back gate as kind `contributor_adopt` (L6 + opt-in label
by default; see [the write-back table](#what-hive-writes-to-github-and-when)):
refused, the original is not closed and stays open on the keep-open path
until the copy merges, and a due reopen waits for the next poll. A clanker-
or hive-authored original is exempt from the opt-in label: with
`governor.labels.stage.adoption.close_superseded: on_adopt` (the default;
`on_merge` keeps it open until the copy merges) the gate admits its close
as `superseded-agent-pr` once the copy carries its commits and sign-off, so
an agent's PR never lingers open beside hive's copy
(hivecommons/hive#15526). The exception is an original whose fix no worker may
push: it stays open until the copy merges
([simple-workflow.md](../simple-workflow.md#when-no-worker-may-push-the-fix-the-hive-carries-it-on)) (a pause
lifting lands it; a policy change after the close is warned in the log and
leaves the PR closed until a person reopens it). `close_first:
false` keeps the earlier behaviour: the original moves to 074 and closes
only once the superseder merges. Whether that rework reaches each agent is visible per row
on Operations → Connected contributor agents: the relay's parallel capacity
on the card's setup line (`max parallel N · spawn|preempt`, or *not
advertised*), one item per in-flight task in the card's "Now" block tagged
**NEW** / **REWORK** with its full title and its stage in words, and a
*⚠ N pull requests waiting for fixes → Rework queue* line (a count and a pointer to the Rework queue card; the PRs are not listed on the contributor card), with why it is held on a muted line
below, when the contributor has
`stage/072` PRs the hub has not handed them (`parallel_capacity`,
`in_flight[]`, `fix_queue_depth`, `pending_rework` on `/api/contribute/fleet`;
see [contributor-relay.md](../contributor-relay.md#what-the-operator-sees-operations--connected-contributor-agents)). The retired `🐝 covered by PR`,
`claimed` and `hive/in-progress` labels are removed from open items on the
first cycle after upgrade. Full table, state diagram and migration note:
[labels-and-control-signals.md](../labels-and-control-signals/stage-labels.md#stage-labels-stagennn--the-pipeline-state-machine).

### Abandoned contributor PRs (`abandon_after`, `abandon_close_repos`)

With `governor.labels.stage.abandon_after` set (off by default), the stage
pass runs an idle clock on contributor PRs (not maintainers': owners,
`OWNER` / `MEMBER` / `COLLABORATOR` authors, trusted bots) parked at
`071-needs-author` or at
an `adoption-stalled:` `085`. Past the threshold with no outside activity it
flags the PR abandoned. The stage, the label and the recorded reason stay as
they are. The flag shows as "abandoned Nd: <blocker>", puts the PR in the
inbox's `CLOSE` group (`abandoned_recommended_close`), and gives the delegate
a recommend-only rule (`abandoned-stale`). A trusted contributor's PR
(`role/trusted` with no maintainer signal) is never flagged unless
`governor.labels.stage.abandon_after_trusted` is set; then it follows the
same path on that longer threshold. Details:
[stage-labels.md](../labels-and-control-signals/stage-labels.md#abandoned-contributor-prs-the-idle-clock).

Closing is a separate, per-repository opt-in. It mirrors
`supersession_sweep.close_contributor_prs` (#11431):

- only for repositories listed in `governor.labels.stage.abandon_close_repos`,
  and only at ACMM L6 (the repository's effective level);
- one warning notice (`<!-- hive:stage-abandoned-notice -->`) saying the PR
  will be closed as stale unless someone comments or pushes;
- a 24-hour grace from the notice (the supersession sweep's default grace);
- before closing, one more read of comments and reviews. A comment or
  review by anyone but the hive, or a push it did not make, since the
  notice keeps the PR open and clears the flag;
- never a maintainer's PR, which the clock never flags;
- never with a hold label or `hive/keep-open` on the PR. Either one added
  after the notice cancels the countdown; once it is removed, a fresh
  notice and a full grace are needed;
- the close comment (`<!-- hive:stage-abandoned-close -->`) says "Reopen if
  that's wrong".

Both writes pass the write-back gate as `supersession_notice` /
`supersession_close`. The issue an abandoned PR covers is never released or
re-implemented by the hive. It stays locked and is withheld as
`covering_pr_stalled` until a person closes or takes over the PR.

| Key | Default | Meaning |
|---|---|---|
| `governor.labels.stage.abandon_after` | unset (off) | Idle time after which a parked contributor PR is flagged abandoned. `0` or empty is off. |
| `governor.labels.stage.abandon_after_trusted` | unset (never) | Idle time, at least `abandon_after`, after which a trusted contributor's parked PR is flagged abandoned. Needs `abandon_after`. `0` or empty never flags one. |
| `governor.labels.stage.abandon_close_repos` | empty | Repositories that close abandoned contributor PRs after a notice and a 24h grace, at ACMM L6 only. |

### Central stage engine rollout

Every stage label is derived by one `pkg/stageengine` reconciler behind
one writer ([ADR-0025](../adr/0025-central-stage-engine.md)), built once per
process and shared by the issue and PR sweeps. The rollout switch is
`governor.labels.stage.engine.mode` (Settings → Labels → *Central stage
engine mode*, or `hive.yaml`); the sweeps re-read it before each pass, so
a change takes effect on the next sweep without a restart, and the hive
logs one `WARN stage engine: mode changed` per transition.

| mode | behaviour |
|---|---|
| `enforce` (default) | engine's derivation is written; out-of-order transitions are counted as anomalies |
| `shadow` | pause — the engine derives and counts but writes nothing; every `stage/*` label stays exactly as found |

An unset mode is `enforce`. The pre-rollout value `off` (legacy
pass-through) is rejected at config load since the sweeps' own derivation
path was retired (plan PR-F); set `shadow` to pause stage writes instead.
Watch `/api/status.stageEngine` (`mode`, `derivations`, `anomalies`,
`healed`), `hive_stage_transition_anomaly_total{kind,from,to}` and
`hive_stage_duplicate_pills_healed_total{kind}` on `/metrics`; an anomaly
pair not explained by a documented event (merge, close, human label edit)
is a deriver or transition-table fix, never a reason to leave `enforce`.

The remaining series are `hive_stage_derivations_total{kind,stage}` and
`hive_stage_writer_writes_total{kind,op}`.

## Shared-CI rerun sweep (`shared_ci_rerun`)

When a fix lane defers a red PR to a `[shared-ci] <check> failing across
<owner/repo>` incident it stamps `<!-- hive-shared-ci-<n> -->` on the PR
(see [labels and control signals](../labels-and-control-signals.md)). Nothing on
the PR changes when the incident's fix lands, so the PR stays red until
someone re-runs it. The shared-CI rerun sweep
(`src/pkg/github/shared_ci_rerun.go`) closes that gap every ~15 minutes:

- It lists `[shared-ci]` issues closed in the last 72h in each watched repo,
  ignoring ones closed as "not planned".
- It also treats an **open** incident as over once the incident's check has
  completed green on a base branch tip after the incident was filed. The hive
  never closes a tracker itself, and an outside outage that ends on its own
  (projectbluefin/utah#1336: codeberg.org stopped resolving) otherwise left
  every PR red until a person closed the issue. The green times come from the
  base-red gate's own reads of the base tip (no extra listing), so the open
  incidents are listed only for a repo where such a green run was seen. A PR
  counts the open incident as over only when the check passed on **its own**
  base. The tracker stays open; closing it is still a person's step.
- With no incident over, it makes no other calls.
- For each open PR whose newest shared-CI marker names one of those incidents,
  or that the incident's tracker body lists (the hive tracker's "Open pull
  requests failing it" line, or an agent's "Affected PRs:" line; only a
  tracker one of the hive's own accounts wrote, since anyone can open an
  issue under that title), it re-runs
  the failed jobs (`POST .../actions/runs/{id}/rerun-failed-jobs`)
  of the newest run per workflow on the PR head when that run concluded
  `failure` or `timed_out`, using the hive's App/daemon credential. A newest
  run that concluded `cancelled` — how a job cut off by its `timeout-minutes`
  is recorded, the shape of the `mutation` incident #17463 — is red too and
  is re-run whole (`POST .../actions/runs/{id}/rerun`), since it has no
  "failed" job for the other endpoint (hivecommons/hive#17500). It pushes
  nothing to any other author's branch, so it applies to every author,
  Renovate, Dependabot and contributor branches at
  `stage/072-returned-to-contributor` included; PRs with a hold or
  `do-not-merge` label are skipped. A PR whose newest
  marker names an incident that is not over is still deferred there and is
  left alone.
- When the closed incident was closed by a merged pull request whose changed
  files own CI — a workflow, a Dockerfile, or the Go module manifest, the
  same rule the base-red gate uses — a re-run cannot pick the fix up: a
  re-run reuses the merge ref the failed run already computed. A pull
  request one of the hive's own accounts authored is therefore updated from
  its base instead (`update-branch`, pinned to the evaluated head, through
  the same write-back-gated base refresh as the stale-red sweep), and the
  comment says the base was merged in. Other authors' branches are only
  re-run. A refusal (write-back gate, conflict, branch already current)
  falls back to the re-run. If reading the base tip, comparing commits or
  updating the branch returns an error, the sweep leaves the incident
  pending and checks the PR again on the next pass. A PR whose base update
  must wait, because it is a layer of a GitHub native stack or a member of an
  open merge train, is skipped and stays pending; the pass goes on to the
  other PRs. An open tracker that
  recovered with no closing pull request is re-run only.
- It then posts one comment, *Shared-CI incident #N closed — re-running
  `<check>`* (for an open incident: *#N (still open; `<check>` has passed on
  the base branch since it was filed) is over*; for a base update: *…
  closed through a build-file change: merging the base … instead of
  re-running*), carrying `<!-- hive-shared-ci-rerun-<n> -->` and
  `<!-- hive-shared-ci-lifted-<n> -->`; either marker keeps the PR to one
  recovery action per incident. A PR with nothing red on its
  head gets no comment. At most 10 PRs are re-run or updated per pass; each
  re-run is logged as `shared-ci rerun repo=… pr=… incident=#…` (a base
  update as `shared-ci rerun: base merged in for a build-file fix`) and
  audited as `shared-ci-rerun`.
- Until that comment lands, the PR still counts as deferred to the incident
  for up to 30 minutes after the close: the head is red only because the
  failed jobs have not run again yet, so the stage pass does not hand it
  back to its author (072) and the kick builders do not list it for repair
  in that window. A "not planned" close gets no re-run and releases the PR
  at once. Once the rerun comment is on the PR its deferral is lifted even
  while the incident stays open: the re-run happened after the base
  recovered, so a red that survives it is the PR's own.
- It is an unstick step (`shared_ci_rerun` in `api_budget.unstick_steps`): it
  keeps running in `conserve` and is shed only in `critical`.

| Key | Default | Meaning |
|---|---|---|
| `shared_ci_rerun.enabled` | `true` (unset) | Set `false` to stop re-running or base-updating PRs when a `[shared-ci]` incident closes or its check passes on the base again. Settings → Features → Quality loops & release health → **Shared-CI recovery**, or the admin MCP `governor.feature_settings` field `sharedCiRerunEnabled`. |

## Shared-CI tracking issues (`shared_ci_issues`)

The `[shared-ci] <check> failing across <owner/repo>` incident issue is what
the red-main breaker, the PR-request refusal, the kick builders and the rerun
sweep above all key on. Agents file it when they triage a red PR with
`hive-baseline-check.sh`, but when no agent picks one of the red PRs up (they
are all contributor or bot PRs, or forks the hive may only comment on),
nothing is filed and the same red check can sit on a dozen PRs for a day. The
shared-CI issue sweep (`src/pkg/github/shared_ci_issues.go`) files it from the
governor's own snapshot every ~15 minutes:

- It groups open PRs (held ones included) by repository, failing check and
  error signature. It skips fork-publication guard checks, which fail on
  every fork PR by design. It also skips a check whose failure annotation says
  the red is that PR's own: `PR state, not a CI failure` (held, draft, head or
  base moved) or `not a shared CI incident` (a provider verdict), the two
  phrases `hive-baseline-check.sh` excuses. A credit line in the PR's own
  commit messages is skipped the same way and needs no annotation
  (hivecommons/hive#29016): the AI credit check fails only for that, and a
  squash sign-off check failing on it is read from the branch's commits
  during CI enrichment (`ai_credit_line_checks`), so however many PRs fail
  it, no `[shared-ci]` issue is opened or joined for it. The dashboard's
  shared-CI wait skips the same checks.
- For each check, the largest group must reach `min_prs` (default 3, the same
  threshold the baseline helper uses). The signature is the check's first
  failure message in the annotations, lower-cased and with each run of
  digits replaced by `#`. Messages that differ only in shard numbers, counts
  or line numbers share a signature. The tracker lists only the PRs with
  the most common signature and those whose error the hive could not read.
  Those unread errors count toward the threshold for that group. If no PR
  has a readable error, the sweep counts by check name alone.
- A required check that trips the red-main breaker (`red_main_threshold`)
  qualifies even with no red PR. The sweep matches by check name and lists
  every PR failing that check, whatever error it prints. So does a check
  that is red on the PRs' base branch (`BaseRedChecks`), with one red PR
  enough: the base's own red run proves the failure is shared
  (hivecommons/hive#27774). The tracker body says the base branch is red
  only when a run of the check there was read (the tip rule's
  `base_red_run_checks`); the signature and derived rules mark a check base
  red without reading any run, and for those the body says no run was read
  instead (hivecommons/hive#29016).
- A PR cluster must last 30 minutes before an issue is filed, so a burst of
  runner errors that clears on the next run files nothing. A red-main check
  is filed at once: the breaker already waited.
- When several checks fail on the same pull requests, one outage is one
  incident: a cluster whose failing PRs overlap the PR list of an open
  `[shared-ci]` issue in the same repo (read from the body line `Open pull
  requests failing it`) is folded into that issue and files nothing. A
  red-main check is never folded.
- When no open `[shared-ci]` issue names the check or covers its PRs, it files
  one under that exact title, labelled `agent/ci-maintainer` and `kind/bug` with origin
  `governor`. The body names the check, the first 200 failing PRs, whether
  the check is red on the base branch, and up to ten distinct lines from
  the failing runs' annotations. For a larger cluster the body gives the
  count of additional PRs. The rerun sweep can also find those PRs through
  their own deferral markers. A new red-main issue is recorded as the
  breaker's tracking issue straight away.
- An open incident it filed (body marker `<!-- hive-shared-ci-tracker -->`)
  is edited in place when the PR list or the evidence changes; edits do not
  notify, and an unchanged failure costs no write. An incident an agent or a
  person filed is left alone: it has already reached the triage queue.
- It never comments on the PRs, never stamps the `<!-- hive-shared-ci-<n> -->`
  deferral marker and never closes the issue. Close it once the cause is
  repaired; a PR that closes it counts as a fix for a red default branch.
- Each pass also remembers, in memory only, the open trackers it owns and
  the pull requests their bodies list. The red-PR enrichment reads that
  memory: a red PR with no deferral marker whose every failing check is
  covered by an owned tracker that lists it is held on that tracker exactly
  as a marker would hold it, through the same open / awaiting-rerun /
  rerun-stamped rules — so the PRs a tracker lists stay out of the repair
  lists and the tracker stays the one fix task, without waiting for an
  agent to stamp markers (few ever were). A failing check a credit line in
  the PR's own commit messages causes never counts as covered: only a
  rewrite of them, by whoever owns the branch, clears it, so the PR stays
  with its author and its row names that person (hivecommons/hive#29016).
  A check the pass folded into an
  owned tracker (above) is covered by it too, for the listed PRs that share
  that check's failure. A PR that closes the tracker (the
  fix itself) is never held on it, and an incident an agent or a person
  filed still holds PRs through the marker only, since anyone can open an
  issue with that title. The memory is not persisted: after a restart the
  next sweep pass (~15 minutes) rebuilds it. Setting
  `shared_ci_issues.enabled: false` stops the filing at once but the hold
  only with the next start: the toggle stops the sweep, and nothing clears
  what the last pass remembered, so the pull requests a remembered tracker
  lists stay held until the process restarts or the tracker closes.
- A row waiting on a shared CI failure names what tracks the fix: the
  `[shared-ci]` tracker the head is deferred to, and the fix pull request
  when the tracker's row carries an open one ("waiting for the CI fix: the
  same check fails on several pull requests: build (#12, fix in #15)").
- After an incident for the same check and the same error closes it waits
  24 hours before filing again (7 days after a "not planned" close). The
  tracker records its error's signature in a hidden body marker, and a
  different error in the same check files at once. If either side has no
  recorded signature, the wait applies whatever the error: a tracker filed
  before signatures were recorded or by someone else, a red-main or base-red
  tracker, or PRs whose error the hive could not read.
- It reads nothing per PR. Only a repository with a shared failure costs
  calls: one open-issue listing per pass, one closed-issue listing before a
  filing, and the write itself. At most 5 writes per pass. Every write goes
  through the write-back gate as `issue_file` and is audited as
  `shared-ci-issue-filed` or `shared-ci-issue-updated`.

The Flow panel's **Start a fix** button is a third way a tracker comes to
exist (hivecommons/hive#28743): the owner's click on a red base branch files
or reuses the tracker for the checks failing on the primary repository's
base, at most five checks a click, through the same path as the sweep with
every gate above (an open tracker reused, a foreign incident left alone, the
wait after a close, the write-back gate) — but with no `min_prs` minimum and
no 30-minute settling, since the base's own red is the evidence and the click
is a person's deliberate ask. It then kicks the `ci-maintainer` agent the
issue is routed to. It files nothing while `shared_ci_issues.enabled` is
`false`.

| Key | Default | Meaning |
|---|---|---|
| `shared_ci_issues.enabled` | `true` (unset) | Set `false` to stop filing `[shared-ci]` tracking issues, from the sweep and from the Flow panel's Start a fix button (`POST /api/stage-tracker/flow/base-red/start-fix` answers 409). |
| `shared_ci_issues.min_prs` | `3` (unset) | Minimum open PRs in one repository failing the same check with the same error signature. Unread errors count with the check's largest group. The red-main breaker and a check red on the base branch bypass this threshold. The sweep treats `1` as `2`. |

## Stale-red base refresh (`stale_red_base_refresh`)

A PR that went red on a check its base branch also broke stays red after the
base is fixed: re-running the check reuses the old merge ref, so only a new
head picks the fix up. On projectbluefin/actions#544 `pytest` failed on a
baseline pin that main fixed in #734; the PR sat red and behind for six hours
until a person pressed "Update branch", and `pytest` then passed. The
automerge lanes already refresh PRs the hive adopted (stage 074); the eval
cycle's stale-red base refresh (`src/cmd/hive/stale_red_base_refresh.go`,
`src/pkg/github/stale_red_base_refresh.go`) covers every other open PR, also
in repositories with auto-merge off:

- A candidate is red on named checks with CI settled, not deferred to an open
  `[shared-ci]` incident, not red on the base too, and behind its base. Every
  check that failed on its head must have completed green on the current base
  tip; a check the base never runs, or has not finished yet, does not count.
  No guess is made about which files a check depends on.
- `needs-human` is no hold for this pass, and the red it causes itself is left
  out: `native-queue-policy` refuses a PR with that label before it reads any
  evidence. It is left out only when the label is on and the check's own message
  says the PR is held by label `needs-human` and by no other label
  ([#28170](https://github.com/hivecommons/hive/issues/28170)). Red for any other
  reason (a failed provider, a draft, another label), or with a message the hive
  could not read, it counts like every other check. The audit line says when it
  was left out. Which branches may be updated does not depend on it, and a
  dependency bot's PR is judged as before.
- A PR is skipped when every required check passed and only non-required
  checks are red (skip reason `only-non-required-checks-red`): GitHub does not
  block its merge, and a base merge cannot clear an advisory check that judges
  the PR's own diff, so an update would only restart CI and review. Every
  required check must have completed with success, neutral or skipped; a
  required check that timed out, was cancelled, failed to start or is still
  pending is not a pass, and such a PR is handled as before. When the required
  set is unknown, empty or not fully reported on the head, any failing check
  counts. A dependency bot's branch keeps its rebase request as before.
- It merges the base in with `update-branch`, pinned to the evaluated head
  (the same merge commit the "Update branch" button makes). It posts nothing.
- It skips drafts, held and exempt PRs, fork PRs with "allow edits by
  maintainers" off, PRs at
  `stage/074-adopted-by-hive` (the adoption recovery owns them) and fork PRs
  whose every failing check is a fork guard (skip reason `fork-guard`): such a
  check is green on the base only because the base is not a fork, and the
  maintainer's run that turns it green proves one exact head, which a merge
  of the base would discard (projectbluefin/utah-packages#1258 was merged
  over this way). One exception: once GitHub's merge queue has rejected the PR
  over failed checks, the base is merged into its head while no
  `workflow_dispatch` run on that head has passed or is still going, so that
  the maintainer's next run is on the current base. Repositories
  in `auto_merge.require_current_base` are left to the front of the
  automerge merge train.
- It never updates a dependency bot's branch (a `renovate/*` head or a
  dependency-bot author): Renovate stops rebasing a branch once another
  identity has committed to it, and with `rebaseWhen: "conflicted"` it does
  not rebase a branch that is merely behind either, so such a PR used to stay
  red for good (projectbluefin/actions#775: `pytest` red on the head, green on
  main for two days, 33 hours at 070). Where the pass would update the
  branch, it asks the bot to rebase instead, through the dependency-bot
  sweep's own request (write-back kind `bot_rebase_request`: it ticks
  Renovate's rebase/retry box), at most once per (PR, head, base tip). It
  also asks once per head for a failing check the base tip never runs (a
  PR-only check, projectbluefin/utah#1471), when that check's failing run is
  older than `governor.dependency_bot_rebase_after_s` (4 hours) and the base
  tip was committed after the run; a later base move on the same head asks
  nothing. The bot's rebase is a new head, so every check runs again on the
  current base.
  - Each new head would allow a new request, so the pass also keeps the last
    request per PR (`dependency-bot-conflicts-stale-red.json`). When the
    bot's next head fails any of the same checks again, the bump breaks
    them: the pass does not ask again, whatever the base does, and the
    dependency-bot sweep's red-CI hand-off runs on its usual 4-hour grace
    (on a PR already parked by that hand-off, see below, the PR keeps its
    label and comment and no new hand-off is posted).
    A different failing check, or a red head after a green one (a green head
    clears the note), may be asked about once more. A bump that breaks a
    check therefore costs one extra CI run.
  - It never asks when the branch carries a commit that is neither the bot's
    nor a merge, or when the commit list cannot be read: the bot's
    regeneration would drop that commit. Such a PR is left to the sweep's
    hand-offs.
  - Whether `bot_rebase_request` would allow the request is decided before
    the base tip is read, without an API call, so a hive where the gate
    refuses spends nothing on bot PRs (a debug log line says so).
  - These requests count against the same caps, are logged as
    `stale-red refresh: asked dependency bot to rebase` and audited as
    `stale-red-base-refresh` with `action=bot_rebase_request`. Dependabot is
    never asked (it refuses commands from apps): its branch is skipped as
    before. Bot PRs labelled `needs-human`, `hold` or `do-not-merge`, or at
    074, are skipped, with one exception: a `needs-human` that the
    dependency-bot sweep's own red-CI hand-off added (red on the same head
    for 4 hours) is no barrier once every failing check is green on the base
    tip, because the bot's rebase is the fresh run that hand-off asks a
    person for. The sweep's ledger (`dependency-bot-conflicts.json`) must
    show that hand-off (reason `red-ci`) for the current head with the label
    added by the sweep; otherwise the label still blocks. Right before the
    request the pass reads the PR's label events once, and asks only when
    the newest `needs-human` event is the App's own `labeled`: a person who
    took the label off and put it back means no request on that head, and a
    failed read means no request on that pass (the next pass reads again). A `needs-human` a person added, one from any other
    hand-off, or one recorded for an older head blocks as before, and the
    PR-only trigger never applies to such a PR. Such a PR is asked at most
    once per head, whatever the base does next (the request is in the
    ledger, so a restart does not ask again). The sweep skips a PR labelled
    `needs-human`, so the `stale-red-bot-did-not-rebase` hand-off below
    never comes for it: it keeps the red-CI hand-off's label and comment,
    and no new hand-off is posted. The label comes off when CI is green;
    when the bot's new head is red again the label stays and the record
    names the old head, so it is not asked again.
  The request is recorded in `dependency-bot-conflicts-rebase.json`; if the
  head has neither moved nor gone green one window later, the dependency-bot
  sweep hands a PR without `needs-human` to a person (one comment plus `needs-human`, reason
  `stale-red-bot-did-not-rebase`), and takes that label off once the head
  moves or CI is green. See
  [the dependency-bot sweep](README.md) for the rest of that hand-off.
- PRs at `stage/072-returned-to-contributor` are candidates. The update only
  happens when the base fixed every failing check, so the red is the base's,
  and the 072 nudge asked the contributor to fix something nobody tells them
  to merge in: projectbluefin/actions#765 and #766 stayed red at 072 for ten
  hours after main fixed their checks, until a person pressed "Update
  branch". The update is pinned to the evaluated head, so a push from the
  contributor (or their hive) wins.
- Each update goes through the write-back gate as `base_refresh`: allowed on
  hive-authored PRs, and on other PRs at L6 with the opt-in label by default.
  `writeback.kinds.base_refresh.unlabeled_min_level: 6` lets it reach every
  PR at L6.
- A pass runs at most every 5 minutes and makes at most 2 updates per
  repository and 6 in all. A (PR, head, base tip) it has settled is not tried
  again until the head or the base moves. A conflict, an already-current
  branch or a GitHub refusal (fork not editable, a workflow file the App may
  not push) is logged and left for a person. Each update is logged as
  `stale-red base refresh` and audited as `stale-red-base-refresh`, and the
  stuck-PR reaper does not kick a fixer for that PR in the same cycle.
- It is an unstick step (`stale_red_base_refresh` in
  `api_budget.unstick_steps`): it keeps running in `conserve` and is shed only
  in `critical` and on cached-snapshot cycles.

## Missing-check base refresh (`missing_check_base_refresh`)

When a repository makes a new check required, a PR that was already open
never gets that check: its head predates the workflow, so nothing reports it,
and the merge gate skips the PR as `required-check-missing:<check>` every
cycle. A missing check is not a failure, so the stale-red base refresh never
touches such a PR, and a re-run or a close and reopen reuses the PR's old
merge ref. Only a new head picks the workflow up from the current base. On
projectbluefin/testsuite#1245 `dashboard-build` became required while the PR
was open; it waited about 29 hours until a person pressed "Update branch",
and the check started within seconds on the new head. The eval cycle's
missing-check base refresh (`src/cmd/hive/missing_check_base_refresh.go`,
`src/pkg/github/missing_check_base_refresh.go`) runs right after the
stale-red base refresh and works the same way:

- A candidate has a required check with no check run and no commit status at
  all on its head, in any state. Its other checks are settled and green, and
  it is not conflicting. A check that is queued or running on the head is
  slow, not missing, and is left alone.
- There must be evidence that the check runs today: a run in any state on
  the base tip, or on another open PR's head against the same base. The hive
  does not read workflow files. A check nothing reports anywhere is left
  alone.
- It merges the base in with `update-branch`, pinned to the evaluated head,
  only when the head is behind the base tip. It posts nothing.
- It skips drafts, held and exempt PRs, PRs parked on a decision
  (`stage/085-needs-decision`), PRs waiting on workflow approval (GitHub
  holds the head's runs; an update would only make a new head whose runs
  are held again, as on projectbluefin/server#686), fork PRs
  with "allow edits by maintainers" off, dependency-bot branches (the bot
  rebases them), and PRs at `stage/072-returned-to-contributor` or
  `stage/074-adopted-by-hive`. Repositories in
  `auto_merge.require_current_base` are left to the front of the
  automerge merge train.
- It uses the same write-back kind (`base_refresh`), interval and caps as the
  stale-red base refresh, with its own count: at most every 5 minutes, at
  most 2 updates per repository and 6 in all per pass.
- A PR is updated at most once per head and base tip, and at most once per
  set of missing checks: one update marks every check missing at the time,
  so a PR missing twelve checks is updated once, not twelve times. If the new
  head still does not run them (a path filter, or a PR whose pushes do not
  trigger workflows, see
  [#11877](https://github.com/hivecommons/hive/issues/11877)), the hive does
  not update it again for them when the base moves; a check that becomes
  required later still gets its one update. These records are in memory, so
  a restart allows one more update. Each update is logged as
  `missing-check base refresh` and audited as `missing-check-base-refresh`.
- It is an unstick step (`missing_check_base_refresh` in
  `api_budget.unstick_steps`), shed with the stale-red base refresh. A
  candidate costs one read of its base tip (shared by every PR on that base
  in the pass), one compare and one update.

## Open-PR dispatch guard and duplicate-fix sweep (`scanner`)

An issue whose fix is already open must not be dispatched again
([#14799](https://github.com/hivecommons/hive/issues/14799)). The claim
ledger the admission gates read is refreshed by the eval cycle, so a PR a
person opened by hand between scans was invisible to the `/contribute` relay
lane and the scanner, and the issue was handed out a second time; the two
same-issue PRs then landed at `stage/085-needs-decision` for the owner to pick
between. Two mechanisms close that gap
(`src/pkg/github/open_pr_links.go`, `src/pkg/github/pr_duplicate_fix_sweep.go`):

- **Pre-dispatch guard.** Before any automated producer claims an issue —
  the central `IssueClaimBlockReason` gate, the ledger admission check, the
  issue-request watcher and the `/contribute` relay lane — the hive lists
  the repo's open PRs (once per repo per sweep, cached for a minute) and
  parses each title/body with the claim ledger's closing-keyword grammar
  (`Fixes|Closes|Resolves #N`; a `Refs #N` is not a fix). When an open PR
  links the issue (a draft or `do-not-merge` PR is not counted, so it
  neither skips the claim nor keeps the label; hivecommons/hive#25907),
  the claim is skipped, the issue is labelled
  `has-open-pr` (created on first use; never re-added), the refusal is
  logged as `claim skipped: open PR already linked` with the PR number, URL
  and author, and the tracker's withheld list shows *An open pull request
  already links this issue (claim skipped)* with the PR as evidence
  (reason `open_pr_linked`). The label comes off once the PR is gone: the
  issue stage-label sweep asks the same listing for every open issue
  wearing it and, when the listing succeeds and no open PR links the issue
  any more (the PR merged, closed, turned draft or was marked do-not-merge), removes it in the same write as the
  stage, with no comment. A failed listing keeps it, and with the guard off
  the sweep leaves it alone. The hive removes it once per linking PR: if it
  comes back while still no PR links the issue, another writer owns it and
  the hive logs that once and leaves it. A failed listing fails **open**: the
  ledger-backed guards still apply, and a flaky listing must not stall every
  claim. The gate also refuses an issue the confirming read says is already
  **closed** (`issue closed`), so an issue closed between enumerations is
  never dispatched from the cached snapshot.
- **Webhook claim linking.** A `pull_request` delivery (opened, reopened,
  edited, synchronize, ready-for-review, draft, closed) is parsed with the
  same closing-keyword and branch-name grammar and written into the claim
  ledger the moment it lands
  ([#14814](https://github.com/hivecommons/hive/issues/14814);
  `src/pkg/github/webhook_pr_claims.go`): an open PR's claims are recorded
  (and the cached actionable snapshot re-filtered, so the hub's own agents
  stop seeing the issue too), a PR edited to stop naming an issue or closed
  without merging releases it, and a merged PR's claims become merged
  claims. Before this the link was only made on the full reconcile pass —
  about an hour apart on a busy spoke — and an owner PR opened with
  `Fixes #N` in between left #N offerable for that long; the `/contribute`
  lane handed [#14765](https://github.com/hivecommons/hive/issues/14765) out
  nine minutes after #14772 (Fixes #14765) opened. The receiver's response
  lists the issues as `claimed_issues`, the governor logs `webhook PR claims
  applied to claim ledger` with the PR, state and counts, and the open-PR
  listing cache for the repo is invalidated so the pre-dispatch guard
  re-lists on its next call. An `issues` closed delivery (or a PR merged
  with a closing keyword, which GitHub delivers as the issue's own close)
  already evicts the issue from the status snapshot the lane offers from.
  The same open delivery also **preempts a fixer already at work**
  ([#15469](https://github.com/hivecommons/hive/issues/15469)): the
  `/contribute` hub releases every in-flight contributor task on the
  covered issue whose session is not the PR's own author, unless the PR is a contributor relay's own, opened with the hive's app token (which
  preempts nothing), and hands the session other work, exactly as a
  claim takeover does (reason `preempted: open PR #N by @login already
  covers this issue`). A pull request a hive owner opened by hand — its
  body carries no hive agent marker — releases every session on the
  covered issue, the owner's own login included
  ([#25982](https://github.com/hivecommons/hive/issues/25982)): on a
  hive whose Clanker agents run under the owner's login the PR and the
  agent session share one login, and the author exemption read the
  owner's PR as the session's own, so the session stayed on the issue
  and opened a second PR for it. Before this
  the ledger stopped *offering* the issue but never told the contributor
  it had dispatched nine seconds after the issue was filed, so that
  fixer finished and opened a second PR
  ([#15473](https://github.com/hivecommons/hive/pull/15473)) for an issue
  the owner's PR ([#15470](https://github.com/hivecommons/hive/pull/15470))
  already covered.
- **Duplicate-fix sweep.** Every ~15 minutes (an unstick step, alongside the
  supersession sweep) the hive looks for an open issue two or more open PRs
  close and resolves each base line deterministically — PRs on different
  base branches never compete, because the same fix on two release lines is
  the release process, not a duplicate. The **most ready PR wins**: merge
  labels, then an approving review on the head by a reviewer with a standing
  relationship to the repository (an approval anyone can leave without
  write access does not count), then green checks, then a green, mergeable
  and freshly updated head, then the older PR, then the more complete diff
  as a capped tie-break between same-aged PRs only — the raw diff size is a
  signal anyone can manufacture by padding, so it never overrides age
  ([#26367](https://github.com/hivecommons/hive/issues/26367)). Every other
  hive-authored PR on the line
  receives one comment — `Superseded by #<keeper> (fix for #<issue>).
  Closing as duplicate.` — is labelled `hive/superseded` and closed, with the
  reason `duplicate-of:<keeper>` in the log and the `duplicate-fix-closed`
  audit entry. A losing PR a person authored (`author/human`) is never
  closed: it gets the comment, with a request to close it or say why both
  should land, and stays open at its current stage
  (`duplicate-fix-commented`). A losing PR by a **relay contributor
  registered on this hive** (the login has a contributor profile — the
  hive's own fixer under its contributor account) is read as the hive's
  own for the write-back gate, so the notice is never suppressed as
  unsolicited, but it is likewise left open with one comment
  (`Superseded by #<keeper> … held out of the merge queue and returned to
  its author`) rather than closed: the merge train holds it as
  `duplicate-of#<keeper>` and the stage engine parks it at
  `stage/072-returned-to-contributor` (071 for a person, 070 for the App's
  own) with the tracker pill *Duplicate of #keeper · needs a pick* — never
  "Approved; waiting its turn" — and the 07x pass neither nudges nor adopts
  it ([#15469](https://github.com/hivecommons/hive/issues/15469): a relay
  login with no `author/*` label yet read as a person, the L4 gate refused
  the notice, and both PRs rode the merge train). That hold is no longer
  only the winner rule's same-lane pick: the
  settlement binds the merge train's same-issue claim gate too, so a pair
  the lanes split (the hive's PR in the self lane, the relay's or a
  person's in another) is not parked `claim-conflict` at 085 for a person
  to re-decide — the keeper the notice named is admitted and the loser is
  held out as the sweep's duplicate behind it whatever its gate readiness.
  A loser kept open after the notice — a person reopened it, or it wears
  `hive/keep-open` — is no longer the sweep's duplicate: the notice
  settles nothing for the merge queue or the fix dispatch, and a
  duplicate hold already recorded behind that keeper clears on the next
  stage pass, taking the remembered settlement with it so the same head
  is not held again — unless the lane's own reason still names the PR
  that keeper's duplicate (`merge-train:duplicate-of`), where the train
  itself re-asserts the hold as its own pick
  ([#29460](https://github.com/hivecommons/hive/issues/29460)). The
  07x interrupt guard reads the notice directly (once per head,
  its remembered keeper re-checked against the keeper's live state each
  pass so a settlement voided by its keeper closing lifts on an unchanged
  head) when the loser's lane reason still names an older state such as
  `check-failing`, which would otherwise nudge its relay into a fix
  session that keeps pushing heads to a superseded PR (hivecommons/pluk#714,
  [#26367](https://github.com/hivecommons/hive/issues/26367)). Only when the keeper is **red or stale**
  (no update for 24h — possible when its merge labels or head approval
  outweighed the loser's green on the readiness pick) **and** the losing PR
  is green does the hive ask the
  owner: the losing PR is parked `needs-human` → `stage/085-needs-decision`
  with a comment naming both PRs and the check states
  (`duplicate-fix-escalated`). That park clears with its cause: once the
  keeper PR the notice named closes or merges, the pick it asked for is
  answered on the forge and the supersession release lifts the hive's own
  `needs-human` (with `hive/supersession-pending`) on a later pass, exactly
  as it does for its own escalation
  ([#25966](https://github.com/hivecommons/hive/issues/25966)). A settlement
  is also **sticky**: a PR the sweep's own notice already settled behind
  another member of the line is demoted from keeper candidacy exactly like
  one that still owes an announced close
  ([#29523](https://github.com/hivecommons/hive/issues/29523)), because the
  readiness pick re-runs every pass on signals that flap — green checks,
  mergeability — and a settled loser that won a later pick would flip the
  settlement and leave each of the pair held behind the other. When that
  has already happened — a mutual hold, each of two or more PRs on the
  line carrying a notice naming another — the sweep no longer parks the
  pair for a person: it arbitrates the hold even when another eligible PR
  has no superseded notice. Announced close retries run before arbitration.
  The vehicle is the
  member with the fewest surviving mutation mutants at its latest head
  (only when every member carries a usable mutation-report count at that
  head — a missing, stale or incomplete report orders nothing, because
  untested is not clean), then the newest head, then the earliest-opened
  PR, the rule the owner applied by hand on 2027-01-01
  ([#29427](https://github.com/hivecommons/hive/pull/29427) over
  [#29416](https://github.com/hivecommons/hive/pull/29416), 3 vs 6
  surviving mutants). The vehicle's notice is rewritten in place to a
  released flavour that names no keeper — so the settlement read stops
  holding it and the PR returns to its normal path — and a cycle member
  whose notice named another loser is re-pointed at the vehicle. Each
  rewrite is one `duplicate-fix-arbitrated` audit row, passes the same
  write-back gate the fresh notice does, and only runs when the hive can
  name its own accounts and every notice in the cycle is verifiably one
  of them: a forged marker must not steer the release. A maintainer
  overrides the pick the existing way — parking either PR with a hold
  label keeps the sweep off both. A closed issue is left to the supersession
  sweep, held / `do-not-merge` PRs are skipped (either one is also kept out
  of keeper candidacy: the pair is not settled around a PR the operator may
  still reject), a PR already carrying one of the sweep's own
  `<!-- hive:duplicate-fix -->` notices is never re-commented (the
  sweep edits the notice in place when it releases or re-points a cycle
  member, or when a previously released vehicle loses a later pick), and at most 10 writes are made per pass. A notice that
  announced a close the later writes failed to finish is retried on later
  sweeps until it lands —
  with the same write-back gate the announcement itself passed — unless a
  person reopened the PR after the announcement, the keeper the notice
  named is no longer open, or the author has since been re-attributed as a
  person's or a relay's; a PR that still owes such a close is never picked
  as keeper. Only a notice one of the hive's own accounts posted is read
  back: anyone can type the marker, and a forged one neither suppresses the
  sweep nor directs a close (a hive that cannot name its own accounts
  cannot verify a notice's author, so it leaves an announced close
  unfinished rather than act on one). A losing PR that also closes an
  issue the keeper does not is not a duplicate either: closing it would drop
  the only fix for that other issue, so the sweep leaves it completely
  alone — no comment, no label, no close — and logs one line for the pair;
  two PRs that close exactly the same issues resolve exactly as above
  ([#26308](https://github.com/hivecommons/hive/issues/26308): on
  hivecommons/quorum, the later of two same-issue PRs was also the only fix
  for a second issue, and closing it as a duplicate left that issue with
  no fix). A stage-074 **adoption pair** is
  not a duplicate: the App PR whose body says `Supersedes #<original>`
  carries the original's commits and closes it when it merges, so neither
  side of the pair is closed as a duplicate of the other
  ([#14977](https://github.com/hivecommons/hive/pull/14977), the adoptee of
  #14947, was closed this way before the exemption).

| Key | Default | Meaning |
|---|---|---|
| `scanner.skip_issues_with_open_pr` | `true` (unset) | Set `false` to turn off both the pre-dispatch guard and the duplicate-fix sweep; the claim ledger alone then decides, as before. |
| `scanner.act_on_dedupe_findings` | `false` (unset) | Opt-in ([#26376](https://github.com/hivecommons/hive/issues/26376)). Lets the hive act on the dedupe agent's verified duplicate findings instead of leaving every row a recommendation: the `dedupe_action` sweep reads each open `hive:dedupe-checklist` the hive's own App wrote and re-verifies each fixed-format "close as superseded by" row itself before performing the write — pull-request rows through the duplicate-fix sweep's own close-or-hold path (same author rules: a person's PR is commented on, never closed), issue rows only on issues the hive's App filed, never one with a claim, an open pull request, a hold label, or a comment by a person newer than the checklist. Every write is one audit row (`dedupe-action-*`) and at most 10 are made per pass; a row that does not parse or fails verification is left for a person, as before. |
| `governor.max_open_hive_prs` | `0` (unset, off) | Backpressure on filing ([#21371](https://github.com/hivecommons/hive/issues/21371)). While the open hive-authored PR count is at or above this value, the governor withholds the cadence kicks of non-reviewer agents; reviewer-lane, fix and workflow hand-off kicks still go out, and withheld kicks resume once merges bring the count under the limit. |
| `governor.auto_close_superseded` | `true` (unset) | At ACMM L6, a **hive-authored** PR whose closing targets are all closed, one of them by a different merged PR, and whose head conflicts with the base (or whose files are a subset of that PR's) is closed by the hive itself as superseded — `hive/superseded`, one notice naming the superseding PR — in the self-authored auto-merge lane (before any review cycle), the supersession sweep, and close-on-merge of the superseding PR. Human-authored PRs are never auto-closed. Set `false` to report the refusal once and leave the PR for a person, as before ([#14965](https://github.com/hivecommons/hive/pull/14965)). See [labels-and-control-signals.md § Supersession](../labels-and-control-signals/stage-labels.md#supersession-closed-issue-another-merged-pr). |
| `governor.review.auto_decide_questions` | `true` (unset) | A review perspective that ends with a **question** rather than a finding used to park the PR at 085 "Needs human decision" on its wording alone. The dashboard now classifies the ask. **Policy sign-off** stays a person's: the PR edits `.github/workflows/*` or `.github/actions/*`, regardless of PR origin; touches OWNERS / CODEOWNERS / SECURITY / rulesets / secrets / key material; adds or removes `auto_merge`, `human_merge_paths` or `self_authored_decision_policy` config; or the ask names an owner-only guard (sentinel, GitHub/App permissions, unauthorized, tokens / secrets / credentials, branch protection). **Scope / follow-up question** — "should we also…", "merge ahead of…", "apply X from the PR body", "confirm Y is acceptable" — on a hive-authored (or hive-adopted) PR with CI green and no unresolved finding on the head runs the existing *Let hive decide* pipeline with the hive as requester: an approve verdict admits the PR to the merge queue and files the question as a `follow-up: …` issue linked to the PR; a direction verdict routes the fixer (070); an owner-only or recommend-only verdict keeps the 085 park with the hive's recommendation on the row ("needs your sign-off"). At most one auto-decide per head (a new push asks again), one INFO line `reviewer question auto-decided` per run, and `review_questions_autodecided_1h` on `/api/status`. Set `false` to park every reviewer question for a person, as before. |
| `decisions.delegate.requires_human_default_approve` | `enabled: false` (unset, off) | Opt-in ([#22003](https://github.com/hivecommons/hive/issues/22003)). Extends the owner-delegate default-approve to a PR parked at 085 on the review swarm's `requires_human` verdict when nothing is left for a person to answer. The same sweep as `governor.review.auto_decide_questions` runs *Let hive decide* with the hive as requester only when ALL hold: the review on the current head has no findings, no backed decision finding, no `changes_requested`/`reject` perspective and no open question — a decision question or a note phrased as a question counts as answered once the recorded approval of a person other than the pull request's author stands on the head after the verdict that asked it ([#25370](https://github.com/hivecommons/hive/issues/25370)); the pull request is not the owner's own: an owner-authored PR always stays a person's, question or no question, because GitHub refuses the owner's own Approve review and the delegate default-approving would stand in as the second trusted account with no second human involved, so the ownership pass waits on a person instead ([#25460](https://github.com/hivecommons/hive/pull/25460)); the author is `role/trusted`; checks are green; DCO passes (`dco`); the head has no live sentinel alert; the security review did not route it to a person; no review note is a provenance or licence call; and the verdict has stood for `soak` (default `1h`), or `sensitive_soak` (default `4h`, never shorter than `soak`) when the head changes a sentinel or `security.sensitive_paths` path. A re-review restarts the soak and a new push asks again. Each run is recorded like other delegated decisions: a *Let hive decide* operator action with note `auto: verified requires_human ...`, the once-per-head marker (class `requires-human-verified`) and one INFO line `requires_human default-approved by delegate`; heads kept for a person log the reason at DEBUG. `decisions.delegate.enabled` / `repos.<owner/repo>.enabled` still gate it. Unset or `false` keeps every `requires_human` verdict waiting for a person, as before. |
| `decisions.delegate.requires_human_default_approve.read_only_scopes` | `false` (unset, off) | Opt-in ([#27328](https://github.com/hivecommons/hive/issues/27328)), and it extends the rule above, so that rule must be on too (`enabled: true`). Releases the one head the rule above always refused: a PR the **security review routed to a person**. The hive releases it itself only when ALL hold: the security perspective was the only one that returned `requires_human` — every other perspective the head was owed reported and approved, with no in-scope finding, no open question and no provenance or licence call; and the entire diff is proved to be workflow `permissions:` lines in modified `.github/workflows/*.yml|yaml` files whose additions are at level `read` — never `write`, never `id-token`, no added shorthand header (`read-all`), no trigger, no new `uses:` action, no `secrets.*` reference, no other changed file of any kind (so the pull request cannot have edited a workflow-permissions allowlist test alongside the grant; a workflow added, deleted or renamed disqualifies). The proof is code: it checks the changed lines, then parses each workflow at the merge base and at the head, and everything outside the `permissions:` blocks must be identical. The workflow may only be triggered by `push`, `pull_request`, `merge_group`, `schedule`, `workflow_dispatch` or `release`. Anything the parser cannot read or prove is not released. The head must also pass the rule's own gates — a `role/trusted` (or hive) author who is not the hive owner, green checks, DCO, no live sentinel alert, and the soak (`sensitive_soak` by default, since a workflow path is sensitive). Each release is one delegated decision (rule `security-read-only-scopes`, marker class `requires-human-read-only-scopes`) whose text and dedicated audit row (`repo_item_decision_delegated_read_only_scopes`) name the exact permission lines added. Unset or `false` keeps every security hand-off waiting for a person, as before. |

## Dedupe-action sweep (`dedupe_action`)

The dedupe agent's policy forbids it to close, label or comment on anything:
it writes one consolidation checklist per repository, and its findings wait
for a person — also when they are mechanical. With
`scanner.act_on_dedupe_findings` on (off by default,
[#26376](https://github.com/hivecommons/hive/issues/26376)), a 30-minute
sweep reads each open `hive:dedupe-checklist` **the hive's own App wrote**
(checklists by anyone else — a person, another bot — are ignored, as is a
checklist a person already closed) and acts on the one row kind the policy
defines a fixed grammar for: the "close as superseded by" task line. The
agent's judgement is never trusted; only its row format is. Each row is
re-verified before anything is written:

- A **pull-request row** (`- [ ] PR #N — close as superseded by PR #M`)
  acts only when both PRs are open on the same base branch and #N adds
  nothing #M does not have — every file #N touches is touched by #M with a
  byte-identical patch, with an unreadable (withheld) patch failing closed.
  The pair then goes through the duplicate-fix sweep's own resolution path
  with the same author rules, which covers twins that name no common issue
  — pairs that sweep cannot find by itself, because it pairs PRs by the
  issue they close. A person's PR is commented on and left open; a red or
  stale survivor facing a green duplicate is parked for the owner, and that
  park lifts when the survivor closes, exactly as the same-issue flavour
  does.
- An **issue row** (`- [ ] #N — close as superseded by #M`) acts only on
  issues **the hive's App filed** — a person's or another bot's issue is
  never closed — and leaves the row for a person when #N has a claim (an
  assignee, `hive/claimed-by-human`, or a ledger claim), an open pull
  request links it, it carries a hold label, or a person commented on it
  after the checklist was filed. When every guard holds, #N is closed as
  *not planned* with one comment (tagged `<!-- hive:dedupe-action-close -->`)
  linking the survivor; an issue the hive closed and a person reopened is
  never closed again.

Everything else — every other row shape, every row whose verification
fails — stays a recommendation for a person. Each write (and each
write-back gate suppression) is one `dedupe-action-*` audit row, and at
most 10 writes happen per pass. When the sweep closes an item, the
close-on-merge backfill ticks the checklist's task line and eventually
closes the checklist itself, as it already does for rows a person worked.

## What hive writes to GitHub, and when

Besides the writes an agent asks for through the relay (see
[github-write-surface.md](../github-write-surface.md)), the hive writes to GitHub
on its own schedule. Every such *unsolicited* write — a comment, label,
review, issue edit or close on an item hive did not open and nobody opted in
on — passes through one gate, `writeback.Allowed(repo, item, kind)` in
`pkg/writeback`, before it reaches the GitHub client. The gate never blocks
hive's own PRs and issues, replies to explicit `/hive …` commands, work the
operator started from the dashboard, or agent kicks on items already
labelled for hive — with one exception: a repo under an operator pause
([repo-pause.md](../repo-pause.md)) refuses **every** kind, own items included,
with reason `repo-paused`. The pause also silences the advisory digest
(`advisory digest skipped: repo paused`, once per update interval), which is
not a gate kind but a write all the same. Below the gate the sweeps still *scan*: sentinel findings
appear in **Security → Suspicious Activity → Sentinel findings** and
`/api/sentinel`, hold-gate mergeability notices become dashboard-only, and
PR stage tracking continues from internal state with no `stage/*` label on
the foreign PR.

The gate is per write-back *kind*. Each kind has a minimum ACMM level and
whether the review opt-in label (`review.require_labels`, default
`hive-review`) is required on the PR; both are overridable per kind under
`writeback.kinds.<kind>.{min_level, require_label, unlabeled_min_level, own_only}`.
`unlabeled_min_level` is the level from which the kind also writes on an
item without the opt-in label; `own_only` keeps it to hive-authored items.
An owner changes all four in the per-kind matrix under Settings → Features
(columns *Min level*, *Opt-in label*, *Without label*, *Hive-authored only*;
saving keeps every field nobody changed on the page), or with the admin MCP
operation `writeback.kind_policy`, which keeps the overrides of kinds it
does not name ([admin-mcp.md](../admin-mcp.md#registered-operations)).
The rationale for each default is the same question: does the hive have, at
that level, the power the write-back exists to govern?

| Path (code) | Trigger | What it writes | Target set | Gate kind → default |
| --- | --- | --- | --- | --- |
| Sentinel sweep + webhook (`pkg/github/sentinel_sweep.go`, `pkg/sentinel`) | 15-min reconcile; `pull_request` webhook | `<!-- hive-sentinel -->` "maintainer review required" comment + `sentinel-alert` label | every open PR in `project.repos`, human or bot | `sentinel` → L5 with opt-in label, L6 without; below: dashboard/API finding only |
| Hold guard (`cmd/hive/main_helpers.go` hold-drift, `maintainHeldPRMergeability`) | each governor eval | "⚠️ Hold-gate mergeability" / drift comment, re-applied `hold` label, **branch push** merging base | every `hold`-labelled PR, incl. human prow-held ones; the base-merge push and conflict notice skip dependency-bot branches (`renovate/*` head, or a Renovate/Dependabot/Mergeraptor author), which the bot rebases itself, and a `dirty` contributor PR (`author/clanker`, not parked with `needs-human` / `do-not-merge*`), which the stage route returns to its contributor (072, nudge and fix queue) instead | `hold_gate_notice` → hive-authored PRs only, L≥4; never foreign PRs |
| Stage labeler (`pkg/github/stage_labeler.go`, `stage_writer.go`, `pkg/stagelabels`) | stage engine reconcile | `stage/NNN-*` add/remove, `hive:stage-needs-decision` comment, role/author labels | every tracked PR and issue | `stage_label`, `needs_decision_comment` → L5 + opt-in label on foreign PRs; issue stage labels follow the issue filter, not this gate |
| Workflow follow-up actions (`pkg/stageengine/reconciler.go`, journal in `pkg/stagelabels/workflow_followups.go`, adapter `pkg/github/workflow_followups.go`) | stage engine reconcile, and the out-of-cycle stage facts wire (`cmd/hive/github_client_stage_facts_wire.go`) | a bound model's bookkeeping follow-ups: `add-label` / `remove-label` on model-owned labels, comments, assignments — each journalled in the stage store before the write, once per model-state visit; a write that fails is journalled with its error and retried on a later pass, one the gate refuses is journalled `held` and logged, not run; `workflow.follow_up_actions: false` (or one workflow's `workflow.per_workflow.<name>.follow_up_actions`) journals and logs without writing | every tracked PR and issue whose bound model declares the bookkeeping effect | `stage_label` for label actions, `gate_comment` for comments, `claim_comment` for assignments — the same kinds, levels and defaults as the stage labeler, gate-comment and claim rows above |
| Supersession sweep (`pr_supersession_sweep.go`, `_autoclose.go`, `_resolve.go`) | hourly sweep | supersession notice comment, `hive/superseded` close, `needs-human` label | contributor PRs overlapping a hive PR | `supersession_notice` → L5 + label; `supersession_close` → L6 + label |
| Duplicate-fix sweep (`pr_duplicate_fix_sweep.go`, `pr_duplicate_fix_arbitration.go`, `open_pr_links.go`) | hourly sweep | `hive:duplicate-fix` comment, edited in place when mutual-hold arbitration releases or re-points it, `has-open-pr` label, `hive/superseded` close | PR pairs fixing one issue | `duplicate_fix_notice` → L5 + label |
| Reporter-trust reconcile (`pr_reporter_trust.go`, `reporter_trust_wait.go`) | PR watcher | hold comment + `needs-human` | PRs tracing to issues from untrusted reporters | `reporter_trust_hold` → L5 + label. Held issues read **Triage needed** in the Activity Monitor from the moment the gate holds them and carry `needs-triage` (`reporter_trust.awaiting_label`) once the wait notice is posted. |
| PR↔issue linker (`pr_issue_link.go`, `pr_contributor_link.go`, `linked_prs.go`) | PR watcher | "covered by PR" label on the issue, link comments | issues referenced by any PR | `covered_by_pr_label` → L5 + label |
| Verdict / decision labels (`pr_decision_operator.go`, `human_decision_label.go`, `legacy_decision_labels.go`, `contribute_verdict_settle.go`) | review verdicts, dashboard decisions | `hive:verdict-*`, decision labels | reviewed PRs | `verdict_label` → L3 + label; dashboard-triggered decisions are solicited |
| Contributor adopt / nudge / bot takeover (`automerge/automerge_contributor_*.go`, `automerge_bot_takeover.go`) | auto-merge sweep | adopt comment, update-branch push, workflow approval, nudge comments | contributor PRs in the contributor lane | `contributor_adopt` → L6 + label. The one `maintainer_policy: ask` question per head is solicited by that setting and does not ask this gate |
| Adoption close-first (`automerge/automerge_adoption_close_first.go`) | auto-merge sweep, when a supersede adoption opens the hive's copy; close-first poll | close-first note, `hive/superseded` label and close on the original; reopen, copy-failed note and label removal when the copy fails | the contributor's original PR | `contributor_adopt` → L6 + label (an agent-authored original closes without the label, `adoption.close_superseded: on_adopt`); refused by policy: the original stays open until the copy merges, as does one whose fix no worker may push ([simple-workflow.md](../simple-workflow.md#when-no-worker-may-push-the-fix-the-hive-carries-it-on)); held by the content layer (burst, duplicate, rate cap): the close is retried on a later copy poll while the copy is open and the original has gained no commits the copy lacks and no hold label; and a due reopen waits for the next poll |
| Claims (`prclaims.go`, `claimed_by_label.go`, `cmd/hive/claimswire.go`, `claimescalation.go`) | claim ledger changes | `claimed-by:*` labels, claim/escalation comments | claimed issues | `claim_comment` → L4 + label (hive-claimed issues are own items) |
| Issue close / task-list / decomposed parents (`issue_close.go`, `task_list_sweep.go`, `decomposed_parents.go`, `close_on_merge.go`, `tracking_issue.go`) | merges, sweeps | close, body edits (checkbox ticks), `Refs` rewrites | issues linked from hive PRs | `issue_close`, `parent_issue_edit` → L5 + label; hive-filed issues are own items |
| Gate comments (`pkg/scheduler/clarity_gate.go`, `prior_art_gate.go`, `triage.go`, `verdict_blocker.go`, `pr_blocked_depends_on.go`, `issue_recheck_soak.go`) | scheduler intake | clarity/prior-art/triage questions, `blocked` labels | issues admitted by the issue filter | `gate_comment` → L5 + label; items carrying the intake label are opted in |
| Blocked repair (`pkg/github/issue_blocked.go`) | blocked sweep (every 5 min) and the blocked reconcile after each stage-label sync | `needs-human` added, `blocked` removed, one `<!-- hive:unblocked -->` note asking a maintainer to name the dependency or re-queue the issue; when the blocked verdict named an open issue or PR the write-back gate refused to record as `gate_comment` (an issue a person filed, without the opt-in label), that blocker is recorded instead — a native "blocked by" link for an issue, one `<!-- hive:blocked-on pr=owner/repo#N -->` marker comment for a PR, `blocked` kept — and nobody is asked (a restart loses the memory of a refused blocker; a closed, unreadable, or parent/child-related one still asks) | open issues whose `blocked` the hive's own bot applied and that name nothing they wait on (no blocked-on marker, deadline, ops-tracking marker or native "blocked by" link; not a review-backlog item) | `blocked_repair` → L1, no opt-in label and no backfill guard, because the hive already wrote the label being repaired; a pause, `per_repo.mode` `off` / `issues-only` / `labels-only` and a raised `min_level` still refuse it. Refused: the issue keeps `blocked` and the hold is logged once per issue and reason |
| Park re-check (`pkg/github/issue_park_recheck.go`) | hard-suppress reconcile cadence (`issues.hard_suppress_reconcile_interval`, default 30m) | one `<!-- hive:park-recheck -->` note listing the work a decision park waits on that has since merged or closed, edited in place as more moves; never a label change | open issues at the needs-decision label | `needs_decision_comment` → L5 + opt-in label. On a park the hive applied itself (every label parking the issue on a person is the hive's: the label event the park is dated from and the newest `labeled` event of each hard-suppress label on the issue were made by the hive's own accounts, as when a contributor relay parks an issue; a park resting on a person's `needs-spec` or re-added park label is not): L5, no opt-in label and no backfill guard, because the hive's label is already on the issue, and the note lists only changes the park text names or pull requests merged in the project's own repositories; a pause, `per_repo.mode` `off` / `issues-only` / `labels-only`, `own_only` and a raised `min_level` still refuse it. Refused: no note, and the hold is logged once per issue and reason (`park re-check note held by writeback gate`) |
| Welcome / outreach (`pkg/gfi`, `gfi_forge.go`, `pr_clanker_requested.go`) | good-first-issue selection | welcome comment, `good first issue` label | issues hive advertises | `welcome_comment` → L5 with label, L6 without |
| Issue filing (`pkg/upstreamwatch/github_filer.go`, `advisory.go`, scanner/deps/regression agents, `dedupe_advisory_close.go`) | agents, advisory digest, upstream watch | **new** issues hive authors, pinned advisory issue + comments | `project.repos` | `issue_file` → L3, no label (this is what listing a repo opts in to; `per_repo.mode: issues-only` keeps only this) |
| Code scanning sweep (`pkg/github/code_scanning.go`, `pkg/codescanning`) | hourly sweep (`code_scanning`, opt-in per repo) | **new** grouped issues from code scanning alerts, alert-table body edits, one closing comment + close when every alert is fixed or dismissed | the hive's own `hive/code-scanning` issues in repos with `code_scanning` on | `issue_file` → L3, no label (own items); see [code-scanning.md](../code-scanning.md) |
| Shared-CI tracking issues (`shared_ci_issues.go`) | 15-min sweep (`shared_ci_issues`) | **new** `[shared-ci] <check> failing across <owner/repo>` issue, body edits of its own issue | repos where one check's largest error group reaches `shared_ci_issues.min_prs` open PRs, or the check trips the red-main breaker or is red on the PRs' base branch | `issue_file` → L3, no label (own items) |
| Shared-CI rerun (`shared_ci_rerun.go`) | CI failure watcher | `rerun-failed-jobs`, `hive-shared-ci-rerun-<n>` comment; **branch push** (`update-branch` merge of the base) instead of the re-run on a hive-authored PR behind its base when the incident closed through a merged build-file fix, falling back to the re-run when refused | PRs deferred to or listed by a `[shared-ci]` incident that closed or whose check passed on their base again | `ci_rerun` → L6 + label; the branch push takes `base_refresh` → hive-authored PRs only |
| Transient-CI rerun (`transient_ci_rerun.go`) | eval cycle, before the stuck-PR reaper | `rerun-failed-jobs`, once per head, no comment | hive-authored and `auto_merge.trusted_bot_authors` red PRs whose every failing run, required or optional, carries `hive-ci-transient` (a contributor PR with the same triage is re-run from its stage-072 nudge instead, once per head; see [stage labels](../labels-and-control-signals/stage-labels.md)) | `ci_rerun` (own items: allowed unless the repo is paused, off or issues-only; trusted-bot PRs: L6 + label, or `writeback.kinds.ci_rerun.unlabeled_min_level`; a refused re-run hands the bot PR to a person with the reason; when GitHub forbids the App to re-run jobs, the repository's `ci-rerun-request.yml` workflow is asked up to three times; a hive-authored PR goes to a person with `needs-human` only when that cannot be asked or does not answer, and no fix kick is sent) |
| Stale-red base refresh (`cmd/hive/stale_red_base_refresh.go`, `pkg/github/stale_red_base_refresh.go`) | eval cycle, before the stuck-PR reaper, at most every 5 min | **branch push** (`update-branch` merge of the base), once per head and base tip, no comment | red PRs behind their base whose every failing check is green on the base tip, or fork PRs red only on fork guards that the merge queue last removed over failed checks and whose head has no passed or active `workflow_dispatch` run (never 072 or with a sentinel alert), not skipped when every required check passed and only non-required checks are red (bot branches excepted), 072 included; not drafts, held, non-editable forks or 074. A dependency bot's branch is never updated: the bot is asked to rebase instead (next row's `bot_rebase_request`), once per head and base tip, or once per head for a PR-only check that failed over 4h before a base move; not again when the bot's next head fails the same checks, nor over someone else's commit; never Dependabot | `base_refresh` → hive-authored PRs, else L6 + label |
| Missing-check base refresh (`cmd/hive/missing_check_base_refresh.go`, `pkg/github/missing_check_base_refresh.go`) | eval cycle, after the stale-red base refresh, at most every 5 min | **branch push** (`update-branch` merge of the base), once per head and base tip and once per set of missing checks, no comment | PRs behind their base, otherwise green, whose head has no run at all for a required check that runs on the base tip or another open PR; not drafts, held, parked, waiting on workflow approval, non-editable forks, dependency-bot branches, 072 or 074 | `base_refresh` → hive-authored PRs, else L6 + label |
| Dependency-bot rebase request (`cmd/hive/dependency_bot_rebase_request.go`, `pkg/github/dependency_bot_rebase.go`) | governor eval, in the dependency-bot hand-off sweep | ticks Renovate's rebase/retry checkbox (only that line of the PR description changes); once per head, no other comment. Never asks Dependabot, which refuses commands from apps: a stranded Dependabot PR is handed to a person at once | dependency-bot PRs behind or conflicting with their base past `governor.dependency_bot_rebase_after_s` (4h) whose bot stopped rebasing them; never a branch carrying someone else's non-merge commit. The stale-red base refresh also asks through it for a red bot branch (row above), and a head unmoved and still red one window later is handed to a person. A bot head the merge queue rejected for being behind its base (the native-queue lanes' mark, also after a restart) is asked about at once, without the window and whether GitHub says `behind` or `blocked` ([native-merge-queue.md](../native-merge-queue.md#a-dependency-bots-rejected-behind-head)) | `bot_rebase_request` → L6 + label; refused: the PR is handed to a person instead (see [README](README.md)) |
| Dependency-bot adoption request (`cmd/hive/dependency_bot_adopt.go`) | governor eval, in the dependency-bot hand-off sweep, where the red-CI hand-off would fire; only with `auto_merge.dependency_bot_adopt.enabled` (default off) | `adoption/supersede` label (the dashboard Adopt decision's label); once per head, no comment | red dependency-bot PRs by a `trusted_bot_authors` bot whose head the review swarm marked `changes_requested`; never held, human-merge-labelled or `human_merge_paths` PRs, or with stage adoption off | `contributor_adopt` → L6 + label; refused: the PR gets the usual person hand-off |
| Dependency-bot red-CI issue (`cmd/hive/dependency_bot_red_issue.go`, `pkg/github/dependency_bot_red_issues.go`) | governor eval, in the dependency-bot hand-off sweep, where the red-CI hand-off fires and adoption did not apply, or once for a newer red head of a PR its own earlier hand-off parked; only with `auto_merge.dependency_bot_red_issue.enabled` (default off); at most 3 PRs evaluated per pass, never holding a hand-off | **new** issue asking for the repository change a red bump needs, once per PR and failing check set (first-line marker in the body); one note on that issue when the PR merges, closes or goes green; the hand-off comment gains a line naming it | red dependency-bot PRs whose failure never passed on the head and reproduced in-suite (on a head containing the base tip, a failing re-run after an earlier failing attempt finished, or the transient re-run failed again) or across heads (the same checks failed, never passing, on the previous head, and the newer head contains a base commit the previous head lacks, on which every failing check passed), on checks no other open PR fails, every one concluding `success` on the base tip in a run newer than the failure, with failure-level error annotations; also once for the newer red head of a PR still parked by its own earlier hand-off, or again for the hand-off's head after a temporary answer (at most 3 attempts per head; a lasting 4xx is final), only while its needs-human is the App's own (issue only); never a red or unknown base, an in-suite head behind a passing base, a pending bot rebase, an open `[shared-ci]` incident, or a transient, external or shared-CI triage | `issue_file` → L3, no label (own items); checked before any read; refused: the hand-off posts without an issue |
| Prow merge-gate self-satisfaction (`automerge/automerge_self_satisfy.go`) | auto-merge sweep | `lgtm` + `approved` labels only (never a merge; Tide merges) | green, clean, soaked, non-draft PRs by `author/hive`, `role/trusted` or an author a merge lane has admitted for that head (its per-PR admission, or the lane author rule's trust), whose rule answer is ready (`askpolicy.MergeReady`, the same decision the row shows) on the default branch; no `do-not-merge/*`, `hold`, `needs-human`, 045/085, WIP, ADOPTERS or llm-d; a head with one of the two labels gets the other; on a base the hive lands with trains a ready one is put in line for a train instead — it waits out the open train when it cannot merge beside it, and is labelled as usual when it can or when its `partner_wait` has run out | `self_satisfy_approval` → L6 |
| Level hold, self-authorization & reporter-trust releases (`pr_level_hold.go`, `automerge/self_authorization_release.go`, `reporter_trust_release.go`) | PR watcher | `hold` label add/remove | agent PRs | own items (hive-authored) — not gated |
| Migrations & retirements (`hive_hold_migration.go`, `hive_id_label_retire.go`, `claimed_by_human_migration.go`, `origin_labels.go`) | boot, one-shot | label renames | items carrying hive labels | opted in by carrying hive labels |

Paths not yet routed through the gate are counted by the ratchet
(`pkg/writeback/testdata/direct-writes-baseline.txt`): a test fails on any
new direct `CreateComment` / `AddLabels` / `CreateReview` / `Edit` call
outside `pkg/writeback`, and every migration lowers the baseline.

### Configuration

```yaml
writeback:
  unsolicited:
    min_level: 5          # raises every per-kind floor; never lowers one
    require_labels: true  # foreign PRs also need review.require_labels (fallback hive-review)
    backfill: false       # never touch items that predate first_seen / first write access
  per_repo:
    torch-spyre/torch-spyre: { mode: issues-only }   # off | issues-only | labels-only | full
  kinds:
    sentinel: { min_level: 5, require_label: true, unlabeled_min_level: 6 }
  dedupe:                 # content-aware suppression, see below
    enabled: true
    same_item_ttl: 24h
    burst_items: 2
    burst_window: 60s
    hourly_cap: 60
```

Everything is editable under **⚙ → Features → Autonomy & ACMM → Write-back
containment**, which also shows the per-kind matrix, a counter of suppressed
writes in the last 24 h with a drill-down (`GET /api/writeback/suppressed`),
and the backfill banner. `/api/status` carries the same state under
`writeback`. The per-repo mode is also set from each repo's Projects card.

### Backfill guard

The gate persists `first_seen` per repo in `/data/metrics/writeback.json`
(`HIVE_WRITEBACK_STATE_PATH`), and records the moment a repo first answers
2xx after 403/404s as `writable_at`. A 2xx with no 403/404 before it does
not set `writable_at`: the repo was writable all along, so `first_seen` alone
is the cut-off (a `writable_at` an older hive stamped that way is cleared at
startup, logged as `writeback: cleared writable_at …`). Items created before
the later of the two are never written to unsolicited while
`backfill: false`. The sweep logs one line — `writeback: skipped N
pre-existing items on <repo> (backfill off)` — and the dashboard shows
"hive can now write to `<repo>`; N existing PRs were left untouched —
enable backfill to process them".

The guard keeps the hive from *starting* to write on old items. Three
writes on an item the hive has already written to are upkeep of its own
state, so the guard does not apply to them: the blocked repair of a
`blocked` the hive applied (`hive-applied-block`), the park re-check note on
a park the hive applied (`hive-applied-park`), and a stage-label move on a PR
whose `stage/*` labels the hive applied (`hive-applied-stage`). For the last,
the stage labeler reads the PR's timeline once the guard would hold the
write (and again when its stage labels change, or after 30 minutes): every
`stage/*` label it carries must have been applied last by one of the hive's
own accounts. A stage label a person applied, or a PR with none, stays under
the guard. Only the guard is lifted: the opt-in label, the level, a pause,
the repo mode and `own_only` still decide the write as they would for a
newer PR. Such a write is not counted among the pre-existing items left
untouched.

A fourth write is let through for a different reason: the CI re-run a worker
asked for (`worker-requested-rerun`,
[#27632](https://github.com/hivecommons/hive/issues/27632)). The hive handed
the pull request to a worker, the worker reported its head as needing no
change, and the worker may not re-run a job. The re-run restarts jobs that
already ran and writes nothing on the pull request, so neither the guard nor
the opt-in label applies to it. The `ci_rerun` level, a pause, the repo mode
and `own_only` still decide.

### Duplicate-write suppression

Policy decides whether a kind may write to an item; the content layer under
`writeback.dedupe` decides whether *this* write is worth making. It applies
only to comment kinds whose body the caller handed the gate as the preview
(`sentinel`, `needs_decision_comment`, `supersession_notice`,
`person_takeover_notice`,
`duplicate_fix_notice`, `reporter_trust_hold`, `contributor_adopt`,
`claim_comment`, `gate_comment`, `welcome_comment`, `blocked_repair`);
`Allowed()` without a preview — labels, closes, hold-gate upkeep, task-list
edits — stays policy-only. Three checks run after the policy gate allows a
write:

| Check | Key | Suppression reason | Default |
|---|---|---|---|
| Same item | `(repo, item, kind, hash)` of the body with `<!-- hive:… -->` marker arguments, SHAs, RFC 3339 timestamps, durations and whitespace normalised away | `duplicate` — "identical `<kind>` already written to #N at `<time>`" | `same_item_ttl: 24h` |
| Burst across items | `(repo, kind, hash)` of the body additionally stripped of `#N` references, `@mentions` and digits | `burst` — "same `<kind>` already sent to #A within 60s; held to avoid a notification burst"; one INFO log line per burst | `burst_items: 2`, `burst_window: 60s` |
| Hourly cap | `(repo, kind)` writes in the last hour | `rate-capped` | `hourly_cap: 60` (negative disables) |

Holds are suppressions, not a queue: nothing is replayed later, the next
sweep simply asks again. Merge-path kinds are exempt from the hourly cap
(`hold_gate_notice`, `verdict_label`, `needs_decision_comment`,
`contributor_adopt`, `ci_rerun`, `issue_close`, `supersession_close`,
`issue_file` and every label kind; `writeback.RateCapExemptKinds`). The
hash table is persisted beside the repo records in `writeback.json` so a
restart does not re-fire a notice, pruned by TTL and bounded to 5000
same-item entries. Suppressions appear in the drill-down with the reasons
above, and `/api/status` → `writeback.dedupe` carries the settings plus the
last-hour counters `dedupe_same_item`, `dedupe_burst` and `rate_capped`.
`enabled: false` turns the layer off.

### Notification mode (`github.notifications.mode`)

**Why:** every issue comment and every review the hive posts emails the PR
author and everyone watching the repository. Editing an existing comment or
review notifies nobody. Measured on one busy PR, the hive posted eight
comments and three reviews in two hours — a 071 note per new head (each
@-mentioning the author), a "stage regressed" note for a check that had
merely gone back to pending after a push, a "stalled" note for a PR that
was simply queued in the merge train, a duplicate-PR redirect, and three
"**Reviewed** — no findings" reviews. Multiplied over thirty open PRs that
is dozens of emails an hour saying nothing the Activity Monitor, the
evidence bundle and the stage labels did not already say.

```yaml
github:
  notifications:
    mode: quiet   # quiet (default) | normal
```

`quiet` (the default) changes how the hive delivers its own PR bookkeeping,
not what it records:

- **One status comment per PR, edited in place.** The stage-stalled and
  stage-regressed notes, the trusted-human 071 note and the duplicate-PR
  redirect are sections of a single comment marked `<!-- hive:status -->`.
  The comment is created the first time a note is due and PATCHed for every
  later note; only the creation sends email. The auto-merge note ("merged by
  Hive trusted-author auto-merge …" or "merged by Hive on behalf of …") is
  the card's `auto-merge` section too, with its @-mentions neutralised, so
  a merge no longer emails the author and every watcher; in `normal` it is
  still its own comment. The review Follow-ups checklist (findings held
  below `review.backlog.min_severity`) is the card's collapsible
  `review-followups` section, ticks kept across passes (a PR that already
  has the old Follow-ups comment keeps editing that one), and a 090
  ready-for-human-merge entry whose only objection is the author's trust
  tier is the card's `stage-ready` line (hivecommons/hive#18606). A merge
  that waits on a specific step from a person (every 085 needs-decision
  entry, and a held or manual-merge 090) still posts a comment of its own.
  The trusted-human 071 section is dropped from the card once the PR
  leaves `stage/071-needs-author`, whatever stage it moved to, so the card
  never says the PR is held at 071 next to a later stage's line.
  On the issue side the stage note naming the covering PR
  (`issue-pr-link`) is a section of the issue's card in quiet mode too.
- **No "no findings" reviews.** A reviewer whose whole body is the clean
  acknowledgement — or whose body says it has no findings while its verdict
  report approves with an empty findings list, as the plain `reviewer`
  lanes narrate ("Read the tree at … Looks correct to me. No findings.") —
  has its verdict recorded through the relay and the evidence bundle, and
  no GitHub review is submitted (the reviewer prompts also stop asking for
  the line, whatever `review.acknowledge_no_findings` says). The verdict
  and the reviewer's notes land in the status comment as a
  `review-findings:<agent>` section instead. A body that asks for a
  decision, carries a hive marker, or rides a non-approving verdict is a
  real review and still posts. Only perspectives with findings post, and a
  head carries at most one hive review: a later perspective's findings for
  the same head are folded into the status comment instead of becoming a
  second review.
- **@-mentions once per cause.** The 071 note mentions the author the first
  time a cause class appears (conflict, red CI, changes requested) and is
  silent for further heads with the same cause; a new cause mentions again.

Independently of the mode, a check going back to pending after a push is
no longer reported as a stage regression, and a PR the hive itself is
holding — queued behind the merge-train front, being rebased by the train,
or waiting on a base refresh — is never marked stalled.

The status comment also carries, in quiet mode, the notes the hive used to
post on issues and merged PRs as comments of their own:

- the post-merge **evidence pointer** (`<!-- hive-review-evidence -->`), as
  an `Evidence:` section — the bundle is stored server-side and linked from
  the Activity Monitor;
- the **unblocked** note (`<!-- hive:unblocked -->`) on an issue whose
  blocking PR settled; it is also idempotent per cause in either mode (a
  second sweep that sees the same issue and the same settled PR posts
  nothing), and is skipped altogether when the same merge is closing the
  issue;
- the **review backlog summary** (`<!-- hive:review-backlog-summary -->`);
- a contributor's **claim marker** (`<!-- hive:claim … -->`) posted by the
  contribute hub — claim readers scan every hive comment body for the
  marker, so the section is as authoritative as the comment was;
- the sentinel's **informational notice** for a trusted author's PR (no
  label, merge not blocked), as a `sentinel` section stamped
  `<!-- hive-sentinel-notice <head> -->`. A sentinel **hold**
  (`sentinel-alert` label, maintainer review required) is never folded: it
  always posts its own `<!-- hive-sentinel -->` comment (hivecommons/hive#18453);
- an agent's relayed **status notes**: `hive/awaiting-ci: …`, `Parking on
  stage/045-needs-decision: …` and `Already fixed …`. Any other relayed
  comment — a finding, a triage verdict with evidence, a question — is still
  posted as a comment.

Closing an issue leaves exactly one closing comment: when the issue-stage
lane has already said `Fixed by #N` the close-on-merge sweep closes without
repeating it, and vice versa.

The client counts what it did and logs one INFO line an hour,
`github notifications created=N edited=M suppressed=K` (cumulative since
start: comments created, comments edited in place, notes folded or found
already present), so the effect of the mode can be charted from the logs.

`normal` restores the previous behaviour: every note is its own comment,
every perspective's verdict its own review, every new head its own mention.

Three issue-side comments are edited in place in either mode, because a
re-post never carried information the previous comment lacked:

- **Needs-decision entry** (`<!-- hive:stage-needs-decision -->` and the
  other stage entry markers): a PR that re-enters the stage after a decision
  cycle has its existing entry comment rewritten, with an `Updated <ts>`
  line, instead of receiving a new one. Only the hive's own comment is
  reused; a stranger's comment carrying the marker is ignored.
  When the PR leaves `stage/085-needs-decision` the hive edits that comment
  once more to say it is superseded and name the stage the PR is at now
  (for example `stage/090-ready-for-human-merge`), so it no longer asks for
  a decision that is not pending.
- **Sentinel alert** (`<!-- hive-sentinel --> <head>`): a new push rewrites
  the hive's existing sentinel comment for the new head rather than
  stamping the PR again. The label is what blocks; one explanation per PR
  is enough. A hive that cannot verify its own account (no App login and
  no resolvable identity) still posts a fresh comment rather than edit a
  comment the PR author may have forged.
- **Claim ledger** (`github.notifications.claim_ledger`, default `true`):
  see below.

### Claim ledger (`github.notifications.claim_ledger`)

**Why:** every `hive:claim` and `hive:release` the fleet posted was a new
comment, and a relaunch or lease revocation appends a release+claim pair
each time. Over 48 hours that was 334 comments — a quarter of everything
the hive wrote — on issues whose holder, as far as a reader cared, had not
changed.

```yaml
github:
  notifications:
    claim_ledger: true   # default; false restores one comment per claim/release
```

With the ledger on, an issue carries **one** claim comment marked
`<!-- hive:issue-claim-ledger -->` that is PATCHed on every transition. It
shows the current state — the same `hive:claim` / `hive:release` /
`hive:preempt` machine marker and text the separate comments carried — and
a collapsed `Claim history` list of the last 8 transitions (timestamp,
agent, kind, release reason). The first claim on an issue creates the
comment; later claims, takeovers and releases edit it, and only the
creation sends email.

The ledger is written so that every reader of the old comments keeps
working without change: it carries exactly one machine marker, for the
current state, so `issueclaim.Latest` (claim recovery after a restart, the
`claimed-by` label sweep, the contributor lane's "is it free" check and the
dashboard's claims view) reads the ledger the way it read the newest
separate comment. A legacy claim comment on the same issue is superseded
by the ledger's later `at=` the same way a later comment superseded it.

A human is still told, in a fresh comment, the two things only a new
comment can tell them: that an agent took over an issue they held, and
that they displaced an agent (so they know to drop the `claimed-by` label
when done). Everything else goes into the ledger.

`github.notifications.shadow: true` (default off) adds would-notify
instrumentation without changing any write: every new comment, review,
review request and @-mention is classified by producer and class, repeats of
the same condition are counted as would-suppress, and the counters are
exported on `/metrics`. See [GitHub writes: inventory and shadow
mode](../notifications.md#github-writes-inventory-and-shadow-mode-githubnotificationsshadow)
for the write-site inventory and how to compare baseline windows.

`github.notifications.attention_pilot: true` (default off) opts the hive in
to the attention pilot: routine issue notes fold into the issue's single
`hive:status` card, and a newly required action is still announced by
exactly one notifying write. See [Attention pilot and the issue status
card](../notifications.md#attention-pilot-and-the-issue-status-card-githubnotificationsattention_pilot).

## Suspicious-activity alerts (`sentinel`)

The sentinel evaluates open PRs in the watched repos — human, bot, or agent —
and, when a PR matches one of the behaviors below, posts one
`<!-- hive-sentinel -->` comment per head SHA listing the matched rules and
paths (`pkg/sentinel`, `pkg/github/sentinel_sweep.go`). Since
[#13379](https://github.com/hivecommons/hive/issues/13379) it runs in two
ways. A verified `pull_request` `opened`/`synchronize`/`reopened` webhook
evaluates that one PR at once, reading only the PR and its changed files
(`SweepSentinelPR`); deliveries for the same PR coalesce while one is
pending. The full sweep (`SweepSentinel`) is the reconcile cadence: every
`github.SentinelReconcileInterval` (15 minutes) it enumerates open PRs from
the ForgeState cache when `forgestate.enabled` is on (registered at boot by
`cmd/hive/forgestate_boot.go`; with the cache off it lists the repo as
before), skips every head it has already
evaluated with no GitHub call, reads the remaining candidates once each, and
so bounds how long a PR whose delivery was lost sits unevaluated. The log
line `sentinel sweep complete` carries `cached_repos`/`listed_repos`. Both
paths share one option set and the detection, comment and label logic. For untrusted authors, it also adds the
alert label. The label is a hard hold: while present, Hive will not submit an
APPROVE review, apply LGTM/approval labels, or merge the PR through any
auto-merge lane (dashboard queue, self-authored App sweep, trusted bot authors,
or trusted authors). Trusted authors (the Hive App, configured trusted bots and
owner/trusted-author allow-list entries) default to an informational notice and
audit/dashboard finding only; no alert label is added unless the operator opts
into blocking them. In `github.notifications.mode: quiet` (the default) that
informational notice is a `sentinel` section of the PR's `hive:status` card,
edited in place, rather than a comment; an alert that needs a maintainer always
gets its own comment ([#18453](https://github.com/hivecommons/hive/issues/18453)). A maintainer who removes the label keeps the PR clear until
the author pushes again: the sweep reads the clearance back from the alert
comment it left for that head (alert comment present, label absent), so it
survives a hub restart or a second replica and nothing else needs to be posted.
A dashboard **Approve** is the same clearance for the head it names: the hive
takes the label off as its own account, so the `unlabeled` event alone is not
read as a human clearance; the `/lgtm` + `/approve` comments the approval
posted carry a `hive:pr-approval head=<sha>` marker, and the sweep reads that
as the release for exactly that head (rewriting its alert comment to say so),
so it does not re-apply the label the owner just released (dibs#510). A later
push re-arms it.

| Behavior | Fires when |
|---|---|
| `sensitive_path` | Any changed file matches a sensitive-path glob. Two path kinds are read hunk by hunk ([#22233](https://github.com/hivecommons/hive/issues/22233)): a modified `package.json` whose changed lines are all plain entries in the top-level `scripts` block, none a lifecycle hook (`preinstall`, `install`, `postinstall`, `prepare`, `prepublish`, ...) and none fetching, installing or running remote content (`curl`, `wget`, `\| sh`, a URL or git spec, `npm install`, ...), does not fire; a dependencies, devDependencies, peerDependencies, optionalDependencies, overrides, resolutions or any other field change does. A modified `.github/workflows/*.yml` whose changed lines all sit under `jobs` (steps, `run` scripts, `if`, `needs`, timeouts) does not fire, and neither do YAML comment lines (outside a risky block, without a `${{` expression) or `concurrency` blocks, top-level or `jobs.<id>.concurrency`, holding only `group` and `cancel-in-progress` and no `secrets`, `$(`, backtick or URL ([#23064](https://github.com/hivecommons/hive/issues/23064)); a hunk touching `permissions`, `secrets`, `on:` triggers, `uses`/`with`, `runs-on`, `container`, `services`, `environment`, `env`, `GITHUB_ENV`/`GITHUB_PATH` or network egress does. Anything the classifier cannot read confidently stays path-granular: an added, removed or renamed file, a binary or missing patch, a truncated hunk, a hunk whose enclosing block is not visible, or any other file kind. The behavior rules below still read the same lines. |
| `owner_self_nomination` | The PR author adds their own login to an OWNERS/CODEOWNERS/MAINTAINERS file. |
| `permission_escalation` | A workflow/CI file widens `permissions:` (`write-all`, `contents: write`, `id-token: write`, …), or a role/RBAC manifest grants `*`/cluster-admin. |
| `secret_exposure` | Added lines look like credentials (PEM blocks, AWS/GitHub/Slack tokens, `password=`), or a workflow echoes/uploads `secrets.*`. |
| `ci_gate_weakening` | Added `continue-on-error`, removed a required-check/branch-protection line, deleted a workflow or test job, added `--no-verify`/`skip ci`. |
| `test_removal` | Tests are deleted or heavily reduced while production code is not. |
| `security_policy_edit` | SECURITY.md, GOVERNANCE.md, `.github/rulesets/**`, dependabot/codeql config, or Hive's own policy/proxy rules change. |
| `remote_code_execution` | Added `curl … \| sh`, `wget … \| bash`, `eval $(curl …)`, base64-decoded execution, or an unpinned third-party action in a workflow. |

| Key | Default | Meaning |
|---|---|---|
| `sentinel.enabled` | **on** when unset | `false` disables the sweep entirely. |
| `sentinel.label` | `sentinel-alert` | Label added to untrusted flagged PRs (created red if missing). Neutral on purpose: it means "look closely", not "malicious". This configured label is also added to Hive's hold/exclude set and blocks Hive approval plus every auto-merge lane until a human removes it. |
| `sentinel.trusted_authors_block` | `false` | When `false`, trusted author findings are notice-only: audit/dashboard record, no label, no approval/merge block. The notice is the `sentinel` section of the PR's `hive:status` card in `github.notifications.mode: quiet` (the default) and its own comment in `normal` mode. Set `true` to add the blocking label and post the alert comment for trusted authors too. A PR the hive opens to supersede an adopted contributor PR (body line `Supersedes #N (…; original commits by @login preserved).`) is judged by the adopted PR's author, not by the App: its code is that author's, so an untrusted author's flagged head gets the label on the App's PR too. A maintainer who removed the label from the adopted PR at the same head is not asked again; any later head is judged afresh. |
| `sentinel.sensitive_paths` | shipped defaults (`sentinel.DefaultSensitivePaths`) | Glob list (same syntax as `intent.guardrail_path_patterns`; `**` crosses directories) that **replaces** the defaults when set. Defaults cover OWNERS/CODEOWNERS/MAINTAINERS, SECURITY.md, GOVERNANCE.md, `.github/workflows/**`, actions, dependabot, codeql, rulesets, CI config, Makefile/Justfile, pre-commit hooks, `policies/**`, `hive.yaml*`, `gh-wrapper*`, proxy rules, Dockerfiles, `install.sh`, dependency manifests and lockfiles, release workflows, `.env*`/key material, `deploy/**`, Terraform, Helm/k8s manifests. |
| `project.repo_policies[].sentinel_sensitive_paths` | unset = `sentinel.sensitive_paths` | One repository's own sensitive-path list. It replaces the hive-wide list for that repository's pull requests only, stricter or looser, and a change to `sentinel.sensitive_paths` does not reach it. `[]` matches nothing. Set in hive.yaml, in Settings → Security (**Sensitive files per repository**) or with the admin MCP `sentinel.settings` `repo_sensitive_paths`; clearing it returns the repository to the hive-wide list. Like any Sentinel setting, it applies to heads Sentinel evaluates after the change. |
| `sentinel.disabled_behaviors` | empty | Rule names from the table above to switch off. Unknown names are rejected. |
| `sentinel.exempt_logins` | empty | GitHub logins never flagged (e.g. a release bot). Use sparingly. |
| `sentinel.repos` | empty = all watched repos | Optional `owner/repo` allow-list. |
| `sentinel.max_actions` | `20` | Caps label/comment/remediation actions per pass. |
| `sentinel.refinements` | empty | Maintainer-confirmed rule refinements from the release-feedback loop ([#22246](https://github.com/hivecommons/hive/issues/22246), [#22247](https://github.com/hivecommons/hive/issues/22247)): `{path, shape}` pairs, written by the Security tab's Confirm button and revertable there or here. A confirmed refinement stops `sensitive_path` firing on that exact path when the change's normalized shape matches (today: `package.json scripts-only`, `workflow non-permission hunks`); behavior rules are never refined. |
| `sentinel.auto_refine.enabled` | `false` | Opt-in automatic refinement ([#22248](https://github.com/hivecommons/hive/issues/22248)): once maintainers have released holds of the same `{path, shape}` at `min_releases` distinct heads, the pair is refined without a per-pair confirmation. Off means nothing is refined automatically and no journaled automatic refinement applies. |
| `sentinel.auto_refine.min_releases` | `3` | N: releases at **distinct heads** required. Re-releasing one head counts once. At least `2`. |
| `sentinel.auto_refine.max_shapes` | `5` | Hard cap on how many `{path, shape}` pairs auto-refinement may suppress at once; pairs past it wait for a maintainer's confirmation. Never above `20`. |

**Branch-promotion pull requests.** Where the promotion merge lane runs
(the self-authored sweep: `auto_merge.self_authored` on, at its ACMM level),
a pull request an `auto_merge.promotions` rule names (its base is the rule's
`target`, its author one of the rule's `authors`, its head ref starts with
`head_ref_prefix`, and its head branch is in the same repository) is checked
against GitHub when `sensitive_path` fires. The pull request is read again
after its files were listed, and a head that moved keeps every finding. Its
`source` branch must take changes only through a pull request (classic
protection requiring pull request reviews without force pushes, or an
active ruleset `pull_request` rule), its head commit's tree must equal the
current tip tree of `source`, and the head must be that tip or one of its
ancestors, or a single commit on the live `target` tip. When that holds, `sensitive_path` alone is not
raised again: the log line reads `sentinel: promotion of already-reviewed
content, tree == main at <sha>`, and a `promotion_decision` audit entry
(`decision=sentinel-exempt`) records the head, source tip and tree. Every
other behavior still applies (`permission_escalation`,
`remote_code_execution`, `ci_gate_weakening`, `secret_exposure`,
`security_policy_edit`, `test_removal`, `owner_self_nomination`): the source
may carry such content without the sentinel having judged it, and the
target is often the more privileged branch. An exempted head is not
remembered as evaluated, so every pass checks it again. A `source` that only
moved on keeps the exemption while the tip the head matched is still on it
(one compare); a removed rule, a retarget, a `source` that no longer
requires pull requests, or a rewritten `source` is flagged. A
tree that differs, a head with a commit the source lacks, an unprotected
source, or any read error leaves every finding in place. An alert label
already on the pull request is never removed by the hive: only a person
clears it. Where the lane does not run, nothing is exempted, so a person who
merges the promotion by hand sees every finding. The check costs one to
three REST calls plus the pull request re-read, and only for a pull request
a rule names on which `sensitive_path` fired. See
[hive-merge.md](../hive-merge.md#branch-promotion-pull-requests) for the
merge side.

Owners edit all of this from **Settings → Security → Suspicious Activity**;
the dashboard writes the owner-only `/api/config/governor/security` overlay.
Every alert is also written to the dashboard audit log as `sentinel-alert`,
and, when `evidence.enabled` is on, recorded under `sentinel` in the flagged
head's [review evidence bundle](../review-evidence.md).

**Release feedback** ([#22233](https://github.com/hivecommons/hive/issues/22233),
[#22246](https://github.com/hivecommons/hive/issues/22246),
[#22247](https://github.com/hivecommons/hive/issues/22247)). When a
maintainer releases a hold as reviewed-benign (removes the label after
review, or approves the head from the dashboard), the sweep records the
flagged path together with the normalized shape of its change (for example
`package.json scripts-only` or `workflow non-permission hunks`), the head
SHA and the releasing maintainer, next to the sentinel audit trail; the
corpus opens with the two releases cited in #22233 and persists across
restarts. Recording changes no alert decision. The Security tab groups the
records into proposed refinements ("do not alert on `<shape>` under
`<path>`") with their supporting releases; **Confirm** writes the pair to
`sentinel.refinements` (the alert stops for exactly that path and shape;
**Revert** removes the refinement, while the hunk-aware rule above still
applies on its own), **Dismiss** remembers the decision for those
releases. Behavior-class detections (credential paths, privilege
escalation, secret exposure, remote code execution) are never recorded and
never offered; nothing is refined without a maintainer's confirmation
unless `sentinel.auto_refine` is on.

**Auto-refinement** ([#22248](https://github.com/hivecommons/hive/issues/22248),
opt-in, default off). With `sentinel.auto_refine.enabled: true`, a pair
whose recorded releases span `min_releases` (default 3) distinct head SHAs
is refined automatically after the release that completes the count, up to
`max_shapes` (default 5, ceiling 20) active automatic refinements. Pairs a
maintainer dismissed or already confirmed are never auto-refined, and a
release whose hold also carried a behavior-class finding never counts.
Every automatic refinement is audited as `sentinel-auto-refine` with its
supporting releases and journaled next to the release records; the
Security tab lists the journal and its **Revert** restores the alert from
the next sweep. A reverted pair needs `min_releases` new releases at
distinct heads before it is refined again. Turning the setting off stops
every automatic refinement from applying immediately.

The sentinel judges the PR's **current head** (hivecommons/hive#19262,
`pkg/github/sentinel_head_scope.go`). Each new head is evaluated on its own
files, even on a PR that already carries the label:

- **Finding on the new head:** the label stays and the hive's sentinel
  comment is rewritten as the alert for that head.
- **Clean new head:** if the hive added the label for an earlier head's
  finding (its own alert comment names an earlier head and the newest label
  event is the hive's own, made no later than that comment), the label is
  removed, the comment is rewritten to say the current head is clean with
  the earlier alert kept in a collapsed block, a quiet-mode `sentinel` card
  section is rewritten for the current head, and the audit log records
  `sentinel-alert-cleared`. A label a person added, directly or through the
  dashboard after the alert, is never removed, and neither is any label when
  the hive cannot name its own accounts.
- **Unchanged head:** skipped, as before.

The dashboard's sentinel state follows the live label plus the findings
recorded for the current head, so it clears with the label. Earlier heads'
findings stay in `/api/sentinel` for audit.

On the dashboard's Projects cards, every open PR that carries the configured
sentinel label is drawn as a red pill (status chip and main pill), taking
precedence over the held, needs-human and merge colours, and the pill legend
has a matching entry. The red clears on the next status refresh after a
maintainer removes the label. Trusted-author PRs that only received a sentinel
comment are not red.

## Image provenance and tags

Pre-built images are published by [`.github/workflows/docker.yml`](../../../.github/workflows/docker.yml) to `ghcr.io/hivecommons/hive` (plus `hive-contributor` and `hive-hub`) and nowhere else. The old `ghcr.io/kubestellar/*` packages are no longer mirrored and stopped updating on 2026-12-01; a spoke still pinned to them must be repointed at `ghcr.io/hivecommons/*`.

A build of a release line publishes, in one multi-architecture manifest operation:

- `ghcr.io/hivecommons/hive:<line>-latest` — the rolling tag for the current HEAD of that branch: `v4-latest` on `v4`, `v5-latest` on `v5`, `v6-latest` on `v6`;
- `ghcr.io/hivecommons/hive:<git-short-sha>` — immutable per-commit tags;
- that line's moving **release channel**, if it owns one — `v6` merge builds own `:candidate`, and `v7` merge builds own `:edge`; `v5` merge builds publish **no** channel, only `v5-latest` and short-SHA tags (they stopped retagging `:candidate` with [#23194](https://github.com/hivecommons/hive/pull/23194) and writing `:latest` with [#25615](https://github.com/hivecommons/hive/pull/25615)); `v4` is a maintenance line and publishes **no** channel, only `v4-latest` and short-SHA tags ([#7721](https://github.com/hivecommons/hive/issues/7721) Phase 1). Channels are retags of the same digest; see [release-channels.md](../release-channels.md).

> **`:latest` follows the `v6` `stable` digest.** The stable-promotion workflow moves `:stable` and `:latest` (hive, hive-contributor, hive-hub) together by digest, and it reconciles `:latest` even when `:stable` already carries that digest, so a stale `:latest` is repaired on the next hourly pass. No line's `docker.yml` writes `:latest` since [#25615](https://github.com/hivecommons/hive/pull/25615) ([#25245](https://github.com/hivecommons/hive/issues/25245)); `hive-mx:latest` is no longer written by anything (promotion does not move it) and stays frozen at its last v5 build. For production, still prefer a named channel (`stable`) or a digest over `:latest`.

Channel ownership is deliberately **per-line**: without the split, every merge to one line would silently re-point another line's channel back onto its own build minutes after a deliberate promotion (`src/scripts/publish-image-tags.sh`). Two consequences follow that are easy to get backwards:

- `:stable` is **not** published by a branch build at all. The separate stable-promotion workflow advances it (and `:latest`) by digest to the newest `v6` build that crossed the 24-hour line, after the [soak gate](../stable-soak-policy.md) passes.
- `:edge` rides `v7` (v6+crux), so it is an **active-development build of the next line**, not a fresher `:stable`. It is the newest build, not the most proven one.

PR and short-lived branch builds compile the image as a CI gate, but only the long-lived release lines (`v4`, `v5`, and `v6`) push tags. Before tagging, the workflow verifies its SHA is still branch HEAD, so a stale queued build cannot move a rolling tag backward.

> **Note:** `v2-latest` was the rolling tag of the retired `v2` branch. Do not use it for new deployments — prefer `stable` for production, or pin a digest. (`src/docker-compose.yaml` was bumped off it in #4206; standalone image references now come from one source of truth, [`src/deploy/standalone-images.sh`](../../deploy/standalone-images.sh).)

### One source of truth for standalone assets

Standalone deployment assets do not carry their own image references. They take
them from [`src/deploy/standalone-images.sh`](../../deploy/standalone-images.sh),
which names the Hive, gateway, and auto-update-profile images in fully
qualified form. Change a reference there rather than in an individual asset.

Fully qualified is deliberate: `podman auto-update` refuses a short name, and
Podman's Quadlet generator warns on one, so a reference that resolves through
the host's `unqualified-search-registries` is not portable across the two
runtimes. Docker may still spell the same image without the `docker.io/`
prefix — the contract test compares the normalized forms, so the two spellings
are equal as long as they name the same image. Digest pins are carried through
unchanged and are checked for as well.

[`src/deploy/test_standalone_image_refs.sh`](../../deploy/test_standalone_image_refs.sh)
runs in CI and fails the build when an asset stops agreeing with that file,
when a digest pin is dropped, or when the retired `v2-latest` tag reappears. It
already covers the Podman asset paths, so drift detection switches on by itself
when those assets land.

### Choosing a tag

- **Production:** `stable`, or pin a digest for full reproducibility.
- **Following mainline:** `v4-latest`.
- **Reproducing an incident:** the `<git-short-sha>` tag from the workflow run.

### Verify and pin a digest

```bash
docker buildx imagetools inspect ghcr.io/hivecommons/hive:stable
docker pull ghcr.io/hivecommons/hive@sha256:<digest>
```

In Compose, replace the tag with the digest form:

```yaml
services:
  hive:
    image: ghcr.io/hivecommons/hive@sha256:<digest>
```

To relate an image to source, compare the `<git-short-sha>` tag published by the same workflow with commits on `v4`, or inspect the Docker workflow run for the commit SHA that produced the digest.

## Scheduled-upgrade progress and history

A hub-instructed upgrade is a short state machine, and both dashboards expose it as data so a window that does not roll is never silent ([#14856](https://github.com/hivecommons/hive/issues/14856)). The hub derives it per hive on `/api/saas/my-hives` (`upgradeState`, `upgradeHistory`), and the spoke derives the same vocabulary locally on `/api/status.upgradeProgress` from its drain latch, self-upgrade marker, last landed outcome and the hub's heartbeat policy (`upgrade_policy.next_window_at`, `upgrade_policy.upgrade_history`).

| State | Meaning | Extra fields |
| --- | --- | --- |
| `scheduled` | Nothing in flight. | `nextWindowAt` — the hive's own daily/weekly slot (always, even on `stable`, where `nextUpdateAt` is the channel's promotion ETA instead). |
| `draining` | The spoke received the instruction and is waiting for kicked agent turns to end. | `drainDeadline`, `drainRemainingS`, `agentsInTurn[]` (`agent`, `elapsedS`), `agentsTotal`; `detail` reads `2/5 agents in turn: reviewer 38m, scanner 12m — proceeds in 40m`. |
| `pulling` | Instruction delivered; the spoke acknowledged it, or (older build) may be draining without reporting it. | `reason` qualifies a silent spoke or a Deployment-patch fallback. |
| `rolling` | No heartbeat since the instruction — the pod is restarting onto the target. | |
| `verifying` | The spoke is back and reports the target commit; the hub has not yet closed the attempt. | |
| `done` | The most recent attempt landed (shown for 24 h, then `scheduled`). | `endedAt` |
| `missed` | The attempt or window did not land. | `reason`: drain lapsed, hub restarted, spoke unreachable, image pull failed, abandoned after N attempts, or the schedule gate's hold reason while the window is still open. |

**Drain window.** When the instruction arrives mid-turn the spoke holds the restart for up to `hub.upgrade_drain_timeout_s` (default 45 min) and reports what it is waiting on every heartbeat (`upgrade_drain.turns`). The hub's orphan sweep leaves a draining spoke alone for that window plus a 20-minute grace; the countdown both dashboards show is anchored on the last heartbeat that carried the report.

**History.** The hub persists the last `HIVE_HUB_UPGRADE_HISTORY_MAX` (default 14) attempts and held windows per hive under `/data/saas/upgrade-history/<hive>.json`, so they survive a hub restart. Each row carries `target`, `from`, `trigger` (`scheduled` / `instant` / `manual` / `observed` / `window`), `startedAt`, `endedAt`, `outcome` (`done` / `missed`) and `reason`, plus `startedBy`, the hub user who requested a `manual` upgrade or started a scheduled one early. A daily window the gate held records exactly one `window` row per calendar day (ET), updated in place if the hold reason changes; a window that fired records the attempt instead. Deleting a hive drops its history.

**Where it shows.** On the hub, the hive card's Version cell gains a pill for the `draining`, `pulling`, `rolling`, `verifying` and `missed` states — `Draining · 14m left`, with the agents still in turn (`2/5 agents in turn: reviewer 38m, scanner 12m`) or a missed window's reason in the pill's hover title so the Version column stays narrow — and a `history` badge whose tooltip lists the recent attempts (it turns red and counts the misses when any are present); a quiet `scheduled` row renders as before. On the spoke, `/api/version` carries the same `upgradeProgress` and `upgradeHistory`, and the operator dashboard's version menu shows a **Progress** row with the pill and an **Upgrade history** list; the header chip adds a `Draining 14m` / `Missed window` pill while either state holds.

**Upgrade now (interrupt turns).** While a hive is `draining` or `missed`, its owner sees an *Upgrade now (interrupt turns)* action on the hub card. It is the ordinary upgrade request — `POST /api/saas/hives/{id}/upgrade?interrupt=1`, same owner/admin check as every other hub mutation — with an interrupt flag the hub audit-logs (`audit: hosted hive upgrade requested … interrupt_turns=true`), records on the hive timeline, and hands to the spoke on the next heartbeat (`upgrade_interrupt: true` beside `upgrade_to`). The spoke then skips the drain and restarts at once; the agents listed as in-turn are cut and their owners must re-run those turns. The request is held in hub memory for 2 hours and cleared when the upgrade closes, so a stale interrupt never cuts a later upgrade's turns; a hub restart drops it (the spoke falls back to draining). While it is armed the card shows `interrupt requested` instead of the action.

## Governor cadence and budget

- Agent cadences are evaluated from persisted state: the last-kick map lives in `/data/hive-state.json` and is honored across pod restarts — a Deployment roll does **not** re-kick every cadenced agent at boot ([#3817](https://github.com/hivecommons/hive/pull/3817)). A fresh install (no persisted state) still kicks every cadenced agent on the first eval. There is no global default interval; a zero/absent interval means the agent is never cadence-kicked.
- Continuous mode is a generic per-mode cadence value for any configured agent: set a mode cell to `continuous`, optionally with `continuous_cooldown` (default `60s`) and `continuous_budget_pct` (default `80`); `scanner` is only a common first user, not a special case. The legacy `agents.<name>.continuous: true` bool remains a shorthand for every non-QUIET mode. Continuous uses the agent manager's existing turn-end signal — the CLI is back at its input prompt and no work marker is active — to schedule `nextKick = ended_at + cooldown`; the run loop wakes on that time (at most one early eval per 30s, backing off 1m→15m while the eval cycle keeps skipping a due agent for a dashboard pause, first-scan deferral, provider-budget gate, or upgrade drain) instead of waiting for the next cadence eval tick, and status exposes `lastKickEnd` / `idleSince` for the gap. Enabling continuous on an idle agent, including entering a mode whose cadence is `continuous`, schedules its first continuous kick after one cooldown; entering a mode where the agent is not continuous clears pending continuous kicks and status reports `continuousBlocked: "not_in_mode"`. It supersedes interval cadence while active, but only after an observed session end or idle enablement. It never types into a busy session and still respects `enabled: false`, operator/fleet-breaker pause, governor-mode `pause`/`off` (including QUIET), on-demand, non-kick channels, provider rate-limit/quota backoff, budget/provider holds, and upgrade/restart holds. The continuous budget guard stops re-kicks once the current token-budget window reaches `continuous_budget_pct` of `governor.budget.total_tokens`; normal cadence resumes until the window falls below the threshold or resets. Failed deliveries back off exponentially (capped) and `/api/status` exposes `continuous`, `continuousModes`, `continuousBlocked`, any `continuousBackoff`, and per-agent `continuousKicks` / `continuousTokens` counters. If a kicked turn never reports an end (missed pane turn-end signal), `continuous_turn_ceiling` (default `45m`, `-1` disables) presumes it over, logs `continuous turn never reported an end`, and re-arms after the cooldown rather than idling until a pod restart; a non-zero `presumedTurnEnds` in status means turn-end detection is missing for that agent. Operators set per-mode `Continuous` values in the agent settings **Cadences** form; the Governor cadence table is read-only and shows an `∞ continuous` chip in each continuous mode cell.
- **No-progress kicks escalate instead of backing off forever** ([#22337](https://github.com/hivecommons/hive/issues/22337)). The governor's delivery backoff is capped at 30 minutes, but a model that answers the *same* prompt against the *same* head with the *same* non-progressing outcome used to be re-kicked at that cap indefinitely. The governor now keeps a bounded per-agent ring of `(prompt hash, head SHA, outcome kind)` and, after `governor.kick_no_progress.escalate_after` identical non-progressing outcomes in a row (default `3`), labels each item the stuck kick named `needs-human` with one comment naming the repeated key and outcome, and withholds an identical kick until the prompt or head changes. A new head (a PR push), a new prompt, or a progressing outcome resets the run, and a later run can escalate again. The knob defaults on; `enabled: false` (or a negative `escalate_after`) turns it off. The ring and its parked keys are held in memory, so a hive restart forgets them and a resumed loop escalates once more. The prompt hash strips the scheduler's random canary header, so two otherwise-identical kicks compare equal.
- Manual dashboard/API kicks that rely on Hive's generated work list wait for the first governor scan after boot. Until that scan populates the scheduler snapshot, `POST /api/kick/{agent}` returns `202` with `status: "deferred"` and Hive delivers one deduplicated kick for that agent as soon as the first scan completes.
- Kick-visibility conditions surfaced on the dashboard include `copilot-question-form`, which means the Copilot CLI asked an unattached human for clarification; Hive dismisses that form with Escape and retries delivery instead of dropping the kick.
- The governor token budget uses a rolling window of `governor.budget.period_days` (default 7 days), with a soft warning at `governor.budget.critical_pct` (default 90%). When spend reaches the limit, kicks are suppressed for all agents except those explicitly budget-exempt.
- Bob coin budgets are configured under the same governor budget window. The coin conversion comes from your Bob account/team; the values below are illustrative only (they are not Hive's built-in defaults and not public Bob pricing guidance) — always set them to the conversion your Bob team gives you:

```yaml
governor:
  budget:
    usd: 25.00                    # optional period cap in Bob-equivalent USD
    coins:
      bob:
        tokens_per_coin: 1000000  # illustrative only; use the conversion your Bob team gives you
        usd_per_coin: 1.00        # illustrative only; use the conversion your Bob team gives you
        label: "BC"
        budget: 50                # optional period cap in Bob coins
```

  `HIVE_BOB_TOKENS_PER_COIN`, `HIVE_BOB_USD_PER_COIN`, `HIVE_BOB_COIN_BUDGET`, and `HIVE_BOB_USD_BUDGET` override those values at runtime. `budget.usd` and `budget.coins.bob.budget` are first-class caps: set either or both. When both are positive, the governor trips on whichever cap is exhausted first and surfaces the exhausted unit. The Cost panel shows Bob coins alongside the configured USD equivalent so operators can enter and compare either unit. Coin conversion values are account-specific; always confirm the conversion with your Bob team rather than relying on Hive's built-in fallback values.
- **Where Bob coin figures come from** ([#27968](https://github.com/hivecommons/hive/issues/27968)). Bob 2.x stores no token counts, so Hive reads the Bobcoins it records per task in each agent's `~/.bob/db/bob.db` and uses them for the agent card, the Cost panel and the coin budget; `tokens_per_coin` applies only to Bob 1.x sessions. Only tasks created after the hive first looked are counted, so an upgrade does not add old spend to the open budget window, and a task leaves the total 30 days after its last update.

### Kick size and the list caps

Every kick is typed into the agent's terminal after a `/clear`, so the whole prompt is paid for — in model input tokens and in delivery time (about 400 runes/s, so roughly 2.5 s per KiB) — on every cadence tick. `governor.kick_limits.max_issues` / `max_prs` are the only knobs that change that size without editing a policy, which makes it tempting to lower them. The numbers below ([#12133](https://github.com/hivecommons/hive/issues/12133)) show why the shipped defaults stay at `100` / `50`.

**Where the bytes go.** Measured with `go test ./pkg/scheduler -run TestKickSizeMeasurement -v` (an ACMM L6 `scanner` in `ISSUES_PRS_MERGE` on the shipped `scanner-automerge.md`, three authorised repos, 70-character titles, merge-eligible and CI-failing lists scaled with the backlog — 100 and 20 at the 302-PR row):

| Open issues / PRs | Caps | Kick size | Of which lists |
|---|---|---|---|
| 0 / 0 | 100 / 50 | 32.9 KiB | — (policy, seams, overlays, repos) |
| 10 / 5 | 100 / 50 | 35.8 KiB | 2.9 KiB |
| 25 / 10 | 100 / 50 | 38.8 KiB | 5.9 KiB |
| 40 / 20 | 100 / 50 | 43.1 KiB | 10.2 KiB |
| 60 / 30 | 100 / 50 | 47.7 KiB | 14.8 KiB |
| 100 / 50 | 100 / 50 | 56.8 KiB | 23.9 KiB |
| 302 / 302 (the [#7368](https://github.com/hivecommons/hive/issues/7368) backlog) | 100 / 50 | 63.4 KiB | 30.5 KiB (issues 11.5, PRs 6.9, merge-eligible 4.8, CI-failing ≈ 7) |
| 302 / 302 | 40 / 20 | 47.0 KiB | 14.1 KiB |

The fixed cost — the policy text and the mandatory seams — is 32.9 KiB: 52 % of the worst-case kick and ~85 % of a typical one. Lowering the caps to `40` / `20` saves nothing until a repo set has more than 40 open issues or 20 open PRs, and at most ~16 KiB (≈ 40 s of typing) at the 302-PR extreme. It would also make the merge-eligible list drain a 100-PR automerge queue in five kicks instead of two, which at a 10-minute cadence is the starvation the caps were sized against ([`docs/scale-envelope.md`](../scale-envelope.md)). The lever that actually moves kick size is the policy itself, not the list caps.

**Watch it rather than guess.** Each rendered kick logs one line:

```
level=INFO msg="kick rendered" agent=scanner repo="" kick_bytes=58123 issues_total=137 issues_listed=100 prs_total=61 prs_listed=50 max_issues=100 max_prs=50
```

`kick_bytes` is the prompt as typed (canary preamble included). When `issues_listed` / `prs_listed` sit well below the caps on every kick, lowering them changes nothing; when `*_total` is persistently far above `*_listed`, the backlog — not the cap — is the problem, and the overflow marker in the prompt already tells the agent the list is partial. Per-agent kicks share the same global caps; set them under **Settings → Repos → Kick prompt list caps** or in `governor.kick_limits`, with `0` meaning unlimited.

**The knowledge share of a kick.** Next to `kick rendered`, each kick that was primed logs one knowledge line ([#17049](https://github.com/hivecommons/hive/issues/17049)):

```
level=INFO msg="knowledge: injected 3900 bytes from 7 entries (skipped 3 for cap)" agent=developer injected_bytes=3900 entries=7 skipped_for_cap=3 cap_bytes=4096 primed=true agents_md_bytes=1980 skills_bytes=0
```

`injected_bytes` / `entries` are the rendered `# Relevant Knowledge` block; `skipped_for_cap` counts relevant facts dropped whole because they did not fit `knowledge.primer.max_bytes` (`cap_bytes`); `agents_md_bytes` and `skills_bytes` are the repository `AGENTS.md` block and the requested-skills block that share the kick. A zero line (`primed=true`, 0 entries) means priming ran and found nothing relevant — the signal that the store lacks entries for that lane's work. The line is not emitted when knowledge is disabled or there was nothing to prime, so a hive without a knowledge store does not log a zero on every kick. Read it against `src/docs/knowledge-entries.md` when deciding whether a fact belongs in `AGENTS.md` (paid on every kick) or in a scoped entry (paid only when it matches).

A contributor's role guidance (a role-delegated task, or donated standby work) is primed from its one assigned issue, and the same `knowledge: injected` line names only the role. So that render also logs where its knowledge came from:

```
level=INFO msg="role guidance knowledge: primed from issue projectbluefin/docs#12 (query=\"sidebar anchor links broken\", hits=3)" agent=scanner repo=projectbluefin/docs number=12 source=issue query="sidebar anchor links broken" hits=3 entries=3 skipped_for_cap=0 injected_bytes=812
```

`query` is the whole search: the issue's labels, its complexity tier when set, and the words of its title (never its body or its repository). `hits` is how many entries matched before the byte cap. When nothing is primed, the line says why, with `source=none`: the issue gave no title or labels to search on, or no entry matched the query. There is no fallback to general entries, so a guidance section that looks off-topic was primed from the issue; read its `query` to see which words picked those entries.

**Maintainer notes in the kick.** When a maintainer has left [notes](../dashboard.md#maintainer-notes) on an item the kick lists, the scheduler appends one `# Maintainer notes` section — a `## owner/repo#N` block per noted item, newest note first, each capped at 1 KiB with "… and N more note(s) on the dashboard" when the rest did not fit. The notes come from the spoke's `/data/maintainer-notes.jsonl`, never from GitHub, and the section is omitted entirely when no listed item has any, so an unused feature costs no bytes.

### What consumes tokens while agents are paused

Pausing agents (including the navbar fleet breaker) does not take the Hive instance down: the dashboard, governor scans, GitHub polling, token scanners, repo-cost collectors, telemetry/heartbeats, and provider-headroom probes can keep running. Those components should not make model calls by themselves. Model usage is expected from agent sessions reached through governor/manual/CEL/resume kicks; those kick paths share the same pause and budget gates. Knowledge priming reads configured knowledge stores and attaches facts to kicks; it does not independently call the model while every agent is paused. Provider-budget probes are the exception by design: after a provider spend-limit rebuff, Hive may release one kick after `governor.provider_budget.probe_interval_s` to test recovery.
- The Governor dashboard **PRs by model** panel includes rework evidence for 7d/30d/all windows: first-pass merge rate, average/worst review rounds, fix attempts, follow-up commits after first review, human change requests, median time to merge, and a top-10 **Most reworked PRs** list. The data is served by `/api/governor/pr-models` from the same cached PR snapshot as the model outcome counts.
- The **provider** spending limit is a separate signal from the token budget above ([#4294](https://github.com/hivecommons/hive/issues/4294)): the token budget counts what the hive spends, while this is the inference gateway refusing to spend more money — a LiteLLM key past its daily dollar cap, a project out of quota, an account out of credit. It is detected from the gateway's own error body (never from a bare 429, which stays on the ordinary retry path), raises an error-level dashboard alert naming the limit that was hit, and withholds every agent kick while it is in force. It does **not** pause agents: pause state stays a human decision.
### GitHub API budget governor

Spoke GitHub App installations share one core REST bucket across the scan loop and all agent-requested writes. Hive now derives an API budget mode from the observed core rate-limit window:

| Mode | Condition | Default behavior |
| --- | --- | --- |
| `normal` | `remaining >= github.api_reserve` | Full eval fan-out. Optional sweeps run every `governor.optional_sweep_every_n_cycles` cycles (default `1`). |
| `conserve` | `remaining < github.api_reserve` (default `800`) | Critical paths and unstick steps (escalation, SHA hold, supersession sweep, shared-CI rerun, stale-red base refresh) continue; optional advisory/recommendation/duplicate/review-thread/collector enrichment sweeps are skipped. Eval interval is multiplied by `governor.conserve_interval_multiplier` (default `2`). |
| `critical` | `remaining < github.api_critical` (default `250`) | Same shedding as conserve plus the unstick steps, with the eval interval stretched by `4x`. |

Mode exits use hysteresis: Hive leaves conserve/critical only after quota rises above the threshold plus 100 calls or after the reset time passes. The effective interval is capped by `governor.eval_interval_max_s` (default `1800`). `/api/status` and `/api/gh-rate-limits` expose `api_budget` with the mode, remaining/limit/reset, mode `since`, `skipped_steps`, `unstick_steps` and `enrichment_steps`; the dashboard shows an API budget pill beside the GitHub rate-limit display.

A sweep worker the budget mode sheds logs `governor sweep skipped for the GitHub API budget` (with `sweep`, `class` and `mode`) once per job per mode, not on every tick, and `governor sweep resumed after the GitHub API budget skip` (with `skipped_s`) when that job next runs.

Both floors are on Settings → Forge App, and the admin MCP operation `github.settings` changes them too; its preview names a lower floor as widening ([admin MCP guide](../admin-mcp.md#registered-operations)). A changed floor applies when the hive rebuilds its GitHub client: a hive running as a GitHub App does that on the save (`reinit: ok` in the answer), and any other hive applies it at the next restart.

**The modes react late; pacing acts early.** These modes start when few calls are left. To spread the hive's calls over the whole window instead, turn on `governor.api_budget_pacing` (off by default): it lengthens the eval and sweep intervals as soon as the current rate would use up the budget before the reset, and never shortens them. See [API budget pacing](runtime-and-quota.md#api-budget-pacing).

**After a restart the periodic sweeps start one at a time.** Each sweep checks the budget mode when it starts a pass. After a restart every in-memory cache is empty. If all the sweeps started in the same second, each would list every repo in full, and all of them would decide against the same budget reading. On 2026-11-06 a hosted hive with 20 repos used up its 7000-request hourly limit about five minutes after a restart. Now the merge sweep runs at once. The other sweeps make their first pass at evenly spaced points over the first five minutes, in a fixed order. A sweep with a short interval never waits longer than that interval. So a later sweep sees the budget mode the earlier passes left behind, and it can get free `304` answers for lists an earlier sweep already fetched. After the first pass, each sweep keeps its own interval.

**The code scanning sweep runs only in a normal budget.** It is an optional sweep (`code_scanning`, opt-in per repo, hourly by default), so the scheduler skips it in `conserve` and `critical`, and the sweep checks the mode again before each repository. Its alert and issue listings carry no time filter, so an unchanged list is a free `304`. See [Code scanning issues](../code-scanning.md#github-api-budget).

**Historical PR accounting waits for a normal budget.** The worker that reads each recently merged or closed PR's merger and reviews (for the throughput and review counts) runs only in `normal` mode. In `conserve` and `critical` it makes no GitHub calls; its queue is kept and drained once the budget is back to `normal`. The hive logs `historical PR enrichment paused for GitHub API budget` once when it pauses and `historical PR enrichment resumed` once when it starts again. This matters most after a restart: the 72-hour settle replay queues every recent merged or closed PR again. Every replayed PR still runs through the accounting as before, but the merger and reviews of a PR whose listing has not changed since they were read are answered from `/data/pr-terminal-enrichment.json` instead of GitHub; the rest cost about two calls each. The batch log line's `from_record` counts those answers. If the file is missing or unreadable, every replayed PR is read from GitHub again, as before.

**Sweeps that read "everything since a time" round that time down to the hour.** A free `304` answer needs the request URL to match the one the hive fetched before, query string included. The un-park sweep's comment reads (comments from the last seven days), the closed-issue stage sweep and the review backlog split (issues closed since the last pass), the shared-CI rerun sweep (incidents closed in its lookback) and the same-component check when an agent files an issue all used to build that time from the current clock, so the URL changed on every pass and every pass was charged in full. Now the time sent to GitHub is rounded down to the hour, so every pass in the same hour asks for the same URL. The window only gets wider, by less than an hour, and each sweep still filters on its exact cutoff, so nothing is missed and no old command is answered again.

**`/api/gh-rate-limits` names the sweep behind each call.** In `top_consumers`, the calls a periodic sweep makes are listed as `hive:<sweep name>` (for example `hive:issue_unpark` or `hive:closed_issue_stage`), the governor cycle's calls as `hive:eval_cycle` (its issue listing as `hive:enumerate_actionable`), the state cache's as `hive:forgestate`, the dashboard metrics as `hive:metrics_collector` (the per-repo coverage scan's workflow-run, job and job-log reads as `hive:metrics_per_repo_coverage`), and the calls made while serving a dashboard request as `hive:dashboard_api`. A call that a sweep already tags more narrowly keeps that name. Plain `hive` is now only what none of these cover.

- Recovery from a provider spending limit is automatic, via a probe. Withholding kicks also withholds the inference calls that would reveal the provider is serving again, so the hive suppresses only while the last refusal is recent and then lets a single kick through to test the gateway; the probe re-arms suppression the moment it is released, so at most one probe run flies per interval. A still-clipped key refuses the probe and suppression resumes for another interval; once the provider's window resets the probe succeeds, normal kicking resumes with no operator action, and a one-time recovery notification is sent (the entering notification is likewise sent once per clip, not once per cycle). Tune with `governor.provider_budget.probe_interval_s` (default 1800 — 30 minutes):

```yaml
governor:
  provider_budget:
    probe_interval_s: 1800
```

  Lower it to resume sooner after a reset at the cost of a rebuffed run per probe; raise it to waste less while noticing later.
- An agent whose **own** provider refuses it for quota — for example GitHub Copilot's "You have exceeded your monthly quota", which never passes through the hive's inference gateway — is held per agent ([#18112](https://github.com/hivecommons/hive/issues/18112)). Every backend reports the pane's quota message as the agent's `QuotaExhausted` flag; while it is set, the governor withholds that agent's kicks, including review-swarm review and fix kicks, so a held reviewer is not sent review work that would only expire. Once per `governor.provider_budget.probe_interval_s` (the same setting as above) one kick is let through as a probe, and the interval restarts only when that probe is actually delivered; a failed or deferred probe is retried on the next cycle. When the pane stops showing the quota message the flag clears and the agent's kicks flow normally from the next cycle. One agent out of quota never holds another, and manual kicks from the dashboard are not held. The dashboard alert reads `provider quota exhausted — N agent(s) out of provider quota; their kicks are held and retried every 30m`, and the log shows `provider quota exhausted: withholding agent kicks` with the withheld and probed agents.

## Merge-hotspot advisor (`governor.hotspot_*`)

The hive already predicts PR file overlap for the merge train. The advisor reuses that evidence — the train's per-PR file lists and the conflicts it hands to the rebase resolver, plus the rebase follow-through's conflict records — to find files that concurrent PRs keep colliding on, and files one modularize issue per hotspot for the ci-maintainer lane. It never lists PRs or files from GitHub itself; its only reads are the hotspot file's current content (size and top-level symbols) and the state of issues it filed earlier.

- A file is a **hotspot** when, over the rolling window, at least `hotspot_min_prs` distinct PRs touched it and at least `hotspot_min_overlaps` pairs of them were open at the same time. Score = concurrent pairs × a size weight (1 / 1.25 / 1.5 / 2 at 800 / 1500 / 4000 lines) + 2 × attributed conflicts. Hunk-level "same region" weighting is not available from the train's records and is skipped.
- **Don't splinter.** A split is only recommended for code when the file has at least `hotspot_min_lines` lines **and** two or more top-level symbol groups (Go: funcs and types via `go/ast`, methods grouped under their receiver; JS/TS/Python: top-level declarations; Markdown: `##` headings). The proposal targets at most 4 files of at least 150 lines, no behaviour change, exported API unchanged, tests move with the code.
- **By kind.** Docs (`*.md`, `*.rst`, `*.txt`) are reported but only recommended for a by-section split above 1500 lines (the `docs/api-reference/<area>.md` pattern). Generated files (`// Code generated … DO NOT EDIT`, `*.pb.go`, the dashboard SPA under `pkg/dashboard/static/` → `static-src/`) point at their source — unless that source tree is already split into more than 4 files, in which case they are report-only (regeneration makes the output touch every source change). Lock and data files are report-only.
- **One issue per file.** Title `[ci-maintainer] refactor: <path> is a merge hotspot — split into <N> units` (the tag names the same agent as the label, as every hive-filed issue title does), labels `agent/ci-maintainer` + `kind/cleanup`, origin `governor`, body marker `<!-- hive:hotspot file=<path> -->`, evidence table, the top-level units, a concrete split proposal and the don't-splinter rule. While that issue is open no second one is filed; after it closes the file waits `hotspot_refile_days` before it can be filed again. **Capped.** At most `hotspot_max_open` modularize issues are open per repo at once (an issue that already has a PR still counts) and at most `hotspot_max_per_pass` are filed per advisor pass; the highest-ranked uncapped hotspot is filed when a slot frees, and the advisor logs one INFO line per pass when the cap holds it back. Issues go through the writeback gate as `issue_file` (a paused repo or `writeback.per_repo[<repo>].mode: off` stops them) and are skipped when the GitHub budget governor is skipping optional sweeps.
- **Where to look.** `GET /api/hotspots` (or `hivectl governor hotspots [--repo owner/name]`) lists every hotspot with its recommendation and issue; `/api/status` carries `hotspots: {count, actionable, filed}`. State lives in `/data/hotspots.json`; the analysis runs at most hourly in the eval cycle, the intake on every merge-train sweep. A PR the train has not seen for two hours has its interval closed at its last sighting.

| Key | Default | Meaning |
|---|---|---|
| `governor.hotspot_enabled` | `true` | Set `false` to keep the report and `/api/hotspots` but never file an issue. |
| `governor.hotspot_window_days` | `7` | Rolling window of merged and open PRs considered. |
| `governor.hotspot_min_prs` | `6` | Distinct PRs touching a file in the window before it is reported. |
| `governor.hotspot_min_overlaps` | `3` | Concurrent PR pairs on the file before it is reported. |
| `governor.hotspot_min_lines` | `800` | Smallest code file a split is recommended for. |
| `governor.hotspot_refile_days` | `30` | Wait after a modularize issue closes before the same file may be filed again. |
| `governor.hotspot_max_open` | `2` | Most modularize issues open at once per repo; no new one is filed until one closes. |
| `governor.hotspot_max_per_pass` | `1` | Most modularize issues filed in one advisor pass. |

## Delivery SLA

The **Throughput** section of the dashboard carries a **Delivery SLA** block
(below the merged/opened metric tiles; moved there from the Overview) that
answers "how long does it take this hive to turn an issue into a merged PR?"
without spending any GitHub API quota. Everything is derived from the
lifecycle timeline the hive already keeps ([#11841](https://github.com/hivecommons/hive/issues/11841)
follow-on): the issue's `created_at` retained when it is enumerated, the
`classified` stage, the `started` entry written with the `stage/030-pr-in-progress`
label (formerly `hive/in-progress`), the `pr_opened` entry recorded when a hive PR that `Fixes`/`Closes` the
issue is opened, and the merge observed by the PR watcher, the close-on-merge
ledger or the audit stream, fanned out to every issue the PR linked.

Per repo and fleet-wide, five spans are aggregated over rolling 7-day and
30-day windows as `{p50_h, p95_h, n}` (nearest-rank percentiles, hours):

| Span | From → to |
|---|---|
| `open_to_triage` | issue created → classified |
| `triage_to_start` | classified → `stage/030-pr-in-progress` (`started`) |
| `start_to_pr` | `started` → linked PR opened |
| `pr_to_merge` | linked PR opened → merged |
| `open_to_merge` | issue created → merged |

A journey enters a window by the timestamp of the span's *end* event, so a
PR merged today counts in today's `pr_to_merge` even if it was opened last
month.

In the dashboard the three headline tiles (start → PR, PR → merge,
open → merge) sit under the Throughput merged/opened metrics and follow its
repository filter; they show the 7-day percentiles for every period pill
except `all`, which switches to the 30-day window. **Repos ▾** expands a
per-repo table and the stale list, and the collapsed Throughput summary line
appends the open → merge p50 and the stale in-progress count.

**History.** Daily buckets (`day`, p50 of `start_to_pr`, `pr_to_merge` and
`open_to_merge`, plus `n_started`, `n_pr`, `n_merged`) for the last 30 days
are persisted to `/data/sla-history.json` (written atomically, pruned to
30 days, throttled to one write a minute and flushed on shutdown). Restarting the hive or evicting old
journeys from the timeline never shrinks a stored day, so the Throughput
sparklines always have 30 days behind them. A corrupt file is moved aside
as `sla-history.json.corrupt` and history restarts from the live timeline.

**Stale in-progress.** Issues that have carried `stage/030-pr-in-progress` (formerly `hive/in-progress`) for longer
than the agent claim TTL (`claims.agent_ttl_s`, default 2h) with no linked
PR are listed as `stale_in_progress` with their start time, age and agent.
The badge in the Delivery SLA header counts them and links to each issue; it is the first
place to look when an agent claimed work and went quiet.

**Targets.** Each span's p50 is coloured green at or under its target,
yellow up to 1.5× the target and red beyond. Targets are hours in
`hive.yaml` and can also be set from **Settings → Thresholds → Delivery SLA
targets** (`PUT /api/config/sla`), applying on the next status poll:

```yaml
sla:
  targets:
    start_to_pr_h: 4      # started → linked PR opened
    pr_to_merge_h: 24     # PR opened → merged
    open_to_merge_h: 72   # issue created → merged
```

`0` or an omitted key means the default. Values above one year are
rejected.

**Reading the panel.** The three tiles show the current-window p50, `n`,
p95 and target with a 30-day sparkline of daily p50s; `7d`/`30d` toggles
the window. **Repos ▾** expands a per-repo table (start→PR p50/p95,
PR→merge p50/p95, merged in 7d, 30-day open→merge sparkline) and the
stale-issue list. The same numbers are in `GET /api/status` under `sla`
(fleet) and `repos[].sla`; see [api-reference.md](../api-reference.md).

## Stack-carried PR recognition (`consolidator.stack_prs`)

The consolidator's inbound half (hivecommons/hive#22620): each repository
enumeration recognizes which open PRs an open stack PR carries - the stack
head containing the constituent's head SHA (compare API, cached per stack
head, bounded per sweep), a `Carries: #N` / `Stack: #N` body line on the
stack PR, or the stack PR's own `Depends-on:` naming its constituents - and
exposes the predicate (`Client.StackCarriedIn`) the governor's carried-PR
skip rules and the runner-shutdown CI re-run read. Recognition is read-only
GitHub traffic and needs no convention when the stack literally contains
the constituents' commits; the body lines cover stacks assembled by
rebase or cherry-pick, where the SHAs differ.

| Key | Default | Meaning |
|---|---|---|
| `consolidator.stack_prs.enabled` | `true` (unset) | Set `false` to stop recognizing stack-carried PRs (debug only: the detection is read-only). Settings → Features → Work intake & issue lifecycle → **Stack-carried PR recognition**, or the admin MCP `governor.feature_settings` field `consolidatorStackPRsEnabled`. |
